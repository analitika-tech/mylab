package compose

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/docker/cli/cli/compose/loader"
	"github.com/docker/cli/cli/compose/template"
	composetypes "github.com/docker/cli/cli/compose/types"
	"go.yaml.in/yaml/v4"
)

// The kinds of the objects that a deploy creates (DEP-04).
const (
	KindConfig = "config"
	KindSecret = "secret"
)

// ObjectID names an object of the file: its kind, and its key in configs
// or secrets.
type ObjectID struct {
	Kind string
	Key  string
}

// Object is a config with content, or a secret with environment, which a
// deploy creates as a Swarm object (DEP-04).
type Object struct {
	ObjectID
	// Content is a config's content, as written: the deploy interpolates
	// it.
	Content string
	// Variable is the name of the variable whose value a secret is.
	Variable string
}

// Objects returns the configs with content and the secrets with
// environment of a file that passes the validation, configs first, each
// in the order of the file.
func Objects(content string) ([]Object, error) {
	root, err := parse(content)
	if err != nil {
		return nil, err
	}
	var out []Object
	for _, e := range entries(child(root, "configs")) {
		if c := child(e[1], "content"); c != nil && c.Kind == yaml.ScalarNode {
			out = append(out, Object{ObjectID: ObjectID{Kind: KindConfig, Key: e[0].Value}, Content: c.Value})
		}
	}
	for _, e := range entries(child(root, "secrets")) {
		if v := child(e[1], "environment"); v != nil && v.Kind == yaml.ScalarNode {
			out = append(out, Object{ObjectID: ObjectID{Kind: KindSecret, Key: e[0].Value}, Variable: v.Value})
		}
	}
	return out, nil
}

// parse returns the root mapping of a file.
func parse(content string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the file isn't a YAML mapping")
	}
	return doc.Content[0], nil
}

// Rewrite returns the file with the definition of each object that names
// has replaced with {name: <its name>, external: true}, which docker stack
// deploy uses as it is. Nothing else changes: the file is encoded again,
// with its comments, and an alias to an anchor that the replaced
// definitions held becomes a copy of what it named.
func Rewrite(content string, names map[ObjectID]string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return "", err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("the file isn't a YAML mapping")
	}
	root := doc.Content[0]
	removed := map[*yaml.Node]bool{}
	for _, section := range []struct{ name, kind string }{{"configs", KindConfig}, {"secrets", KindSecret}} {
		m := resolve(child(root, section.name))
		if m == nil || m.Kind != yaml.MappingNode {
			continue
		}
		for _, e := range entries(m) {
			name, ok := names[ObjectID{Kind: section.kind, Key: e[0].Value}]
			if !ok {
				continue
			}
			replace(m, e[0].Value, external(name), removed)
		}
	}
	inlineAliases(&doc, removed)
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", fmt.Errorf("compose: encode the rewritten file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("compose: encode the rewritten file: %w", err)
	}
	return b.String(), nil
}

// external returns the definition of an object that exists: its name, and
// external: true.
func external(name string) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "external"},
		{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
	}}
}

// replace sets the key's value in the mapping m: its own key's, or, when
// a merge key merges the key in, a key of m's own, which takes precedence.
// What the replaced value held goes into removed.
func replace(m *yaml.Node, key string, value *yaml.Node, removed map[*yaml.Node]bool) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key && !isMerge(m.Content[i]) {
			mark(m.Content[i+1], removed)
			m.Content[i+1] = value
			return
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

// mark adds n and the nodes under it to removed.
func mark(n *yaml.Node, removed map[*yaml.Node]bool) {
	if n == nil || removed[n] {
		return
	}
	removed[n] = true
	for _, c := range n.Content {
		mark(c, removed)
	}
}

// inlineAliases replaces each alias under n to a removed anchor with a
// copy of what it named.
func inlineAliases(n *yaml.Node, removed map[*yaml.Node]bool) {
	for i, c := range n.Content {
		if c.Kind == yaml.AliasNode && removed[c.Alias] {
			n.Content[i] = deepCopy(c.Alias)
			c = n.Content[i]
		}
		inlineAliases(c, removed)
	}
}

// deepCopy copies a node and the nodes under it, without its anchor.
func deepCopy(n *yaml.Node) *yaml.Node {
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = deepCopy(child)
	}
	return &c
}

// Load loads the file with docker/cli's loader, as docker stack deploy
// would with the environment, without the master's extensions: a config's
// content and a secret's environment become a file that isn't read, and a
// service's env_file goes.
func Load(content string, env map[string]string) (*composetypes.Config, error) {
	dict, err := loader.ParseYAML([]byte(content))
	if err != nil {
		return nil, err
	}
	return loadDict(dict, env)
}

// loadDict loads a parsed file, as Load does. It takes the extensions out
// of dict.
func loadDict(dict map[string]any, env map[string]string) (*composetypes.Config, error) {
	stripExtensions(dict)
	// HOME, which no reference may use, lets the loader expand ~.
	e := map[string]string{"HOME": "/nonexistent"}
	for k, v := range env {
		e[k] = v
	}
	return loader.Load(composetypes.ConfigDetails{
		WorkingDir:  "/nonexistent",
		ConfigFiles: []composetypes.ConfigFile{{Filename: "docker-compose.yml", Config: dict}},
		Environment: e,
	})
}

// Interpolate interpolates s with docker/cli's template rules, as docker
// stack deploy interpolates the file's values: lookup returns a
// variable's value, or false when there's none, and a default then applies.
func Interpolate(s string, lookup func(name string) (string, bool)) (string, error) {
	return template.Substitute(s, lookup)
}
