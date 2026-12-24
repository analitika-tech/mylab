// Package compose validates the Compose files of stack revisions (DESIGN
// §10, P14, P15, DEP-02): with docker/cli's Compose loader, schema and
// interpolation, pinned to the CLI that the servers run, so that what
// passes here doesn't fail docker stack deploy for a schema reason; and
// with the master's own rules, each error at its line and column. It never
// changes the content: a missing command stays missing.
//
// The master's extensions, configs.<key>.content and
// secrets.<key>.environment, which docker/cli's loader doesn't know, are
// taken out of the loader's copy.
package compose

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/cli/cli/compose/loader"
	"go.yaml.in/yaml/v4"
)

// The usages of variable references.
const (
	UsageInterpolation = "interpolation"
	UsageSecret        = "secret"
	UsageConfig        = "config"
)

// Problem is an error or a warning of the report, at its position: line
// and column count from 1, and are 0 when it has none.
type Problem struct {
	Location string
	Message  string
	Line     int
	Column   int
}

// Reference is a variable that the file references, and how.
type Reference struct {
	Name  string
	Usage string
	// Required is false for a reference with a default, ${NAME:-x} or
	// ${NAME-x}, which a missing variable doesn't fail.
	Required bool
}

// Report is what the validation found.
type Report struct {
	Valid    bool
	Errors   []Problem
	Warnings []Problem
	// Services and Images are the file's services, and their images, in
	// the order of the file.
	Services []string
	Images   []string
	// References are the variables that the file references, by name and
	// usage, and Missing the names of those that are required and that
	// neither the project nor the platform has, sorted.
	References []Reference
	Missing    []string
}

// Options say what the validation knows besides the content.
type Options struct {
	// StackName, when set, checks the lengths of the names that Swarm
	// derives from it.
	StackName string
	// Kinds returns, of the names, those of the project's and the platform's
	// variables, each with whether it's secret. Nil knows no variable.
	Kinds func(names []string) (map[string]bool, error)
}

// Swarm's limits on the names that a stack's deploy creates.
const (
	maxServiceName = 63
	maxObjectName  = 64
	// objectSuffix is the length of the suffix of a config's or a
	// secret's name, an ID or a hash (DEP-04).
	objectSuffix = 12
)

var (
	// serviceName is the form of a service's name.
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9](?:[-_]*[a-zA-Z0-9]+)*$`)
	// variableName is the form of a variable's name (DESIGN §10).
	variableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	// reference is docker/cli's interpolation pattern, which its template
	// package doesn't export: $$ is an escape, $NAME and ${NAME} are
	// references, with :-, -, :? or ? and what follows.
	reference = regexp.MustCompile(`\$(?i:(?P<escaped>\$)|(?P<named>[_a-z][_a-z0-9]*(?::?[-?][^}]*)?)|{(?P<braced>[_a-z][_a-z0-9]*(?::?[-?][^}]*)?)}|(?P<invalid>))`)
	// interpolated are the top-level sections that docker/cli
	// interpolates.
	interpolated = []string{"services", "networks", "volumes", "secrets", "configs"}
)

// reserved reports whether a variable's name is reserved (DESIGN §10).
func reserved(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "SHELL":
		return true
	}
	return strings.HasPrefix(name, "MYLAB_") || strings.HasPrefix(name, "DOCKER_")
}

// validation is the state of one validation.
type validation struct {
	opts   Options
	report Report
	// refs are the references found, at their nodes.
	refs []foundRef
}

// foundRef is a reference at its node.
type foundRef struct {
	Reference
	location string
	node     *yaml.Node
}

func (v *validation) fail(location string, n *yaml.Node, format string, args ...any) {
	v.report.Errors = append(v.report.Errors, at(location, n, fmt.Sprintf(format, args...)))
}

func (v *validation) warn(location string, n *yaml.Node, format string, args ...any) {
	v.report.Warnings = append(v.report.Warnings, at(location, n, fmt.Sprintf(format, args...)))
}

func at(location string, n *yaml.Node, message string) Problem {
	p := Problem{Location: location, Message: message}
	if n != nil {
		p.Line, p.Column = n.Line, n.Column
	}
	return p
}

// Validate validates the content of a revision.
func Validate(content string, opts Options) (Report, error) {
	v := &validation{opts: opts}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		v.report.Errors = append(v.report.Errors, yamlError(err))
		return v.done()
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		v.fail("", &doc, "the file isn't a YAML mapping")
		return v.done()
	}
	root := doc.Content[0]
	services := child(root, "services")
	if services == nil || services.Kind != yaml.MappingNode || len(services.Content) == 0 {
		v.fail("services", cmp.Or(services, root), "the file has no services: give services a mapping of at least one")
		return v.done()
	}
	v.checkServices(services)
	v.checkObjects(root, "configs")
	v.checkObjects(root, "secrets")
	v.collectReferences(root)
	if err := v.checkReferences(); err != nil {
		return Report{}, err
	}
	v.load(content, root)
	return v.done()
}

// done finishes the report.
func (v *validation) done() (Report, error) {
	v.report.Valid = len(v.report.Errors) == 0
	return v.report, nil
}

// yamlError returns the problem of a YAML that doesn't parse, with its
// line when the parser says.
func yamlError(err error) Problem {
	p := Problem{Message: "the file isn't valid YAML: " + err.Error()}
	if m := regexp.MustCompile(`line (\d+)`).FindStringSubmatch(err.Error()); m != nil {
		p.Line, _ = strconv.Atoi(m[1])
		p.Column = 1
	}
	return p
}

// child returns the value of the key in the mapping, or nil.
func child(m *yaml.Node, key string) *yaml.Node {
	_, value := pair(m, key)
	return value
}

// pair returns the key's node and its value in the mapping, or nils. It
// follows an alias to its anchor, and merge keys (<<) to the mappings that
// they merge, after the mapping's own keys, as YAML does.
func pair(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	m = resolve(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key && !isMerge(m.Content[i]) {
			return m.Content[i], resolve(m.Content[i+1])
		}
	}
	for _, src := range merged(m) {
		if k, v := pair(src, key); k != nil {
			return k, v
		}
	}
	return nil, nil
}

// isMerge reports whether a mapping's key is a merge key.
func isMerge(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "!!merge" || k.Tag == "")
}

// merged returns the mappings that a mapping's merge keys merge into it.
func merged(m *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if !isMerge(m.Content[i]) {
			continue
		}
		switch v := resolve(m.Content[i+1]); v.Kind {
		case yaml.MappingNode:
			out = append(out, v)
		case yaml.SequenceNode:
			for _, item := range v.Content {
				out = append(out, resolve(item))
			}
		}
	}
	return out
}

// resolve follows an alias to its anchor.
func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// entries returns a mapping's keys and values, in order, and then those
// that its merge keys merge and it doesn't have itself.
func entries(m *yaml.Node) [][2]*yaml.Node {
	m = resolve(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	var out [][2]*yaml.Node
	seen := map[string]bool{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if isMerge(m.Content[i]) {
			continue
		}
		seen[m.Content[i].Value] = true
		out = append(out, [2]*yaml.Node{m.Content[i], resolve(m.Content[i+1])})
	}
	for _, src := range merged(m) {
		for _, e := range entries(src) {
			if !seen[e[0].Value] {
				seen[e[0].Value] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// checkServices applies the master's rules to each service.
func (v *validation) checkServices(services *yaml.Node) {
	for _, e := range entries(services) {
		key, svc := e[0], e[1]
		name, loc := key.Value, "services."+key.Value
		v.report.Services = append(v.report.Services, name)
		if !serviceName.MatchString(name) {
			v.fail(loc, key, "the service name %q isn't letters and digits, separated by hyphens or underscores", name)
		}
		if v.opts.StackName != "" {
			if full := v.opts.StackName + "_" + name; len(full) > maxServiceName {
				v.fail(loc, key, "the service's name in Swarm, %s, is %d characters, more than Swarm's limit of %d: "+
					"with the stack %s, a service's name is at most %d characters", full, len(full), maxServiceName,
					v.opts.StackName, maxServiceName-len(v.opts.StackName)-1)
			}
		}
		image := child(svc, "image")
		switch {
		case image != nil && image.Kind == yaml.ScalarNode && image.Value != "":
			v.report.Images = append(v.report.Images, image.Value)
		case child(svc, "build") != nil:
		default:
			v.fail(loc, key, "the service has no image: the workers pull it, and build nothing")
		}
		if k, _ := pair(svc, "build"); k != nil {
			v.fail(loc+".build", k, "the servers build nothing: build and push the image, then set image")
		}
		if k, _ := pair(svc, "env_file"); k != nil {
			v.fail(loc+".env_file", k, "the worker has no project directory: use environment: with variables")
		}
		v.checkVolumes(loc, child(svc, "volumes"))
	}
}

// checkVolumes refuses the bind mounts of relative paths.
func (v *validation) checkVolumes(loc string, volumes *yaml.Node) {
	volumes = resolve(volumes)
	if volumes == nil || volumes.Kind != yaml.SequenceNode {
		return
	}
	for i, item := range volumes.Content {
		item = resolve(item)
		var source string
		node := item
		switch item.Kind {
		case yaml.ScalarNode:
			source, _, _ = strings.Cut(item.Value, ":")
		case yaml.MappingNode:
			if t := child(item, "type"); t == nil || t.Value != "bind" {
				continue
			}
			if s := child(item, "source"); s != nil {
				source, node = s.Value, s
			}
		}
		if relative(source) {
			v.fail(loc+".volumes."+strconv.Itoa(i), node, "the bind mount's source, %s, is relative: the worker has no "+
				"project directory; use a named volume or an absolute path", source)
		}
	}
}

// relative reports whether a volume's source is a relative path.
func relative(source string) bool {
	return source == "." || source == ".." || strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") ||
		strings.HasPrefix(source, "~")
}

// checkObjects applies the master's rules to the configs, or the secrets.
func (v *validation) checkObjects(root *yaml.Node, section string) {
	isConfig := section == "configs"
	for _, e := range entries(child(root, section)) {
		key, obj := e[0], e[1]
		loc := section + "." + key.Value
		if v.opts.StackName != "" {
			if longest := maxObjectName - objectSuffix - len(v.opts.StackName) - 2; len(key.Value) > longest {
				v.fail(loc, key, "the key %q is too long for Swarm's limit of %d characters on the names of configs and "+
					"secrets, which are <stack>_<key>_ and 12 more: with the stack %s, a key is at most %d characters",
					key.Value, maxObjectName, v.opts.StackName, max(longest, 0))
			}
		}
		if k, _ := pair(obj, "file"); k != nil {
			v.fail(loc+".file", k, "the worker has no files: use content: for configs and environment: for secrets")
			continue
		}
		content, contentNode := pair(obj, "content")
		env, envValue := pair(obj, "environment")
		external, _ := pair(obj, "external")
		switch {
		case isConfig && env != nil:
			v.fail(loc+".environment", env, "a config's source is content:, or external: true; a secret variable "+
				"reaches a stack only as a secret: secrets: {key: {environment: NAME}}")
		case !isConfig && content != nil:
			v.fail(loc+".content", content, "a secret's value comes from a variable: environment: NAME")
		case isConfig && content == nil && external == nil:
			v.fail(loc, key, "the config has no source: give it content:, or external: true")
		case !isConfig && env == nil && external == nil:
			v.fail(loc, key, "the secret has no source: give it environment: NAME, a variable, or external: true")
		}
		if contentNode != nil && contentNode.Kind != yaml.ScalarNode {
			v.fail(loc+".content", contentNode, "the config's content isn't a string")
		}
		if !isConfig && envValue != nil {
			if envValue.Kind != yaml.ScalarNode || !variableName.MatchString(envValue.Value) {
				v.fail(loc+".environment", envValue, "the secret's environment isn't a variable's name, such as "+
					"DB_PASSWORD: upper-case letters, digits and underscores")
			} else {
				v.refs = append(v.refs, foundRef{
					Reference: Reference{Name: envValue.Value, Usage: UsageSecret, Required: true},
					location:  loc + ".environment", node: envValue,
				})
			}
		}
	}
}

// collectReferences collects the variable references of the values of the
// sections that docker/cli interpolates, and of the configs' content.
func (v *validation) collectReferences(root *yaml.Node) {
	for _, section := range interpolated {
		for _, e := range entries(child(root, section)) {
			loc := section + "." + e[0].Value
			if section == "configs" {
				for _, f := range entries(e[1]) {
					usage := UsageInterpolation
					if f[0].Value == "content" {
						usage = UsageConfig
					}
					v.walk(loc+"."+f[0].Value, f[1], usage)
				}
				continue
			}
			if section == "secrets" {
				for _, f := range entries(e[1]) {
					if f[0].Value != "environment" {
						v.walk(loc+"."+f[0].Value, f[1], UsageInterpolation)
					}
				}
				continue
			}
			v.walk(loc, e[1], UsageInterpolation)
		}
	}
}

// walk collects the references of every scalar value under n: keys aren't
// interpolated.
func (v *validation) walk(loc string, n *yaml.Node, usage string) {
	n = resolve(n)
	if n == nil {
		return
	}
	switch n.Kind {
	case yaml.ScalarNode:
		for _, m := range reference.FindAllStringSubmatch(n.Value, -1) {
			if m[1] != "" || m[4] == "" && m[2] == "" && m[3] == "" {
				// An escape, or an invalid reference, which the loader
				// reports.
				continue
			}
			expr := cmp.Or(m[2], m[3])
			name, required := expr, true
			if i := strings.IndexAny(expr, ":-?"); i >= 0 {
				name = expr[:i]
				op := expr[i:]
				required = strings.HasPrefix(op, "?") || strings.HasPrefix(op, ":?")
			}
			v.refs = append(v.refs, foundRef{Reference: Reference{Name: name, Usage: usage, Required: required}, location: loc, node: n})
		}
	case yaml.MappingNode:
		for _, e := range entries(n) {
			v.walk(loc+"."+e[0].Value, e[1], usage)
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			v.walk(loc+"."+strconv.Itoa(i), item, usage)
		}
	}
}

// checkReferences reports the references: reserved names and secret
// variables where they can't be are errors, and the required references to
// variables that neither the project nor the platform has warnings.
func (v *validation) checkReferences() error {
	var names []string
	for _, r := range v.refs {
		names = append(names, r.Name)
	}
	kinds := map[string]bool{}
	if v.opts.Kinds != nil && len(names) > 0 {
		var err error
		if kinds, err = v.opts.Kinds(names); err != nil {
			return err
		}
	}
	type key struct{ name, usage string }
	seen := map[key]int{}
	missing := map[string]bool{}
	for _, r := range v.refs {
		secret, exists := kinds[r.Name]
		switch {
		case reserved(r.Name):
			v.fail(r.location, r.node, "%s is a reserved name, which no variable has (DESIGN §10)", r.Name)
		case secret && r.Usage != UsageSecret:
			v.fail(r.location, r.node, "%s is a secret variable, which can't be interpolated into the file or a config: "+
				"pass it as a Swarm secret, secrets: {%s: {environment: %s}}, and give the service secrets: [%s]",
				r.Name, strings.ToLower(r.Name), r.Name, strings.ToLower(r.Name))
		case !exists && r.Required:
			if !missing[r.Name] {
				v.warn(r.location, r.node, "neither the project nor the platform has the variable %s: deploying fails until one does", r.Name)
			}
			missing[r.Name] = true
		}
		k := key{r.Name, r.Usage}
		if i, ok := seen[k]; ok {
			v.report.References[i].Required = v.report.References[i].Required || r.Required
			continue
		}
		seen[k] = len(v.report.References)
		v.report.References = append(v.report.References, r.Reference)
	}
	for name := range missing {
		v.report.Missing = append(v.report.Missing, name)
	}
	slices.Sort(v.report.Missing)
	slices.SortFunc(v.report.References, func(a, b Reference) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Usage, b.Usage))
	})
	return nil
}

// load runs docker/cli's loader, schema and interpolation on a copy of the
// file without the master's extensions, and reports its error at its
// path's node, and its unsupported and deprecated properties as warnings.
func (v *validation) load(content string, root *yaml.Node) {
	dict, err := loader.ParseYAML([]byte(content))
	if err != nil {
		v.report.Errors = append(v.report.Errors, Problem{Message: "the file isn't valid YAML: " + err.Error()})
		return
	}
	// The variables' values are unknown here: each referenced one is a
	// placeholder, a number, which most fields take.
	env := map[string]string{}
	for _, r := range v.refs {
		if r.Usage == UsageInterpolation {
			env[r.Name] = "1"
		}
	}
	if _, err := loadDict(dict, env); err != nil {
		v.loaderError(root, err)
	}
	for _, prop := range loader.GetUnsupportedProperties(dict) {
		if prop == "build" {
			// An error already.
			continue
		}
		v.propertyWarnings(root, prop, "docker stack deploy ignores "+prop)
	}
	deprecated := loader.GetDeprecatedProperties(dict)
	for _, prop := range slices.Sorted(func(yield func(string) bool) {
		for k := range deprecated {
			if !yield(k) {
				return
			}
		}
	}) {
		v.propertyWarnings(root, prop, "docker stack deploy ignores "+prop+": "+deprecated[prop])
	}
}

// propertyWarnings warns at each service that has the property.
func (v *validation) propertyWarnings(root *yaml.Node, prop, message string) {
	for _, e := range entries(child(root, "services")) {
		if k, _ := pair(e[1], prop); k != nil {
			v.warn("services."+e[0].Value+"."+prop, k, "%s", message)
		}
	}
}

// stripExtensions takes the master's extensions out of the loader's copy:
// a config's content and a secret's environment become a file, which the
// loader doesn't read. A service's env_file goes too: the loader would
// read it, and it's an error of the master's rules already.
func stripExtensions(dict map[string]any) {
	services, _ := dict["services"].(map[string]any)
	for _, svc := range services {
		if m, ok := svc.(map[string]any); ok {
			delete(m, "env_file")
		}
	}
	for _, section := range []string{"configs", "secrets"} {
		objs, _ := dict[section].(map[string]any)
		for _, o := range objs {
			obj, ok := o.(map[string]any)
			if !ok {
				continue
			}
			_, hasContent := obj["content"]
			_, hasEnv := obj["environment"]
			delete(obj, "content")
			delete(obj, "environment")
			if hasContent || hasEnv {
				obj["file"] = "/dev/null"
			}
		}
	}
}

// pathError is the start of a loader's error that names its path.
var pathError = regexp.MustCompile(`^(?:invalid interpolation format for )?([A-Za-z0-9_.\-]+)(?::| )`)

// loaderError reports the loader's error, at the node of the path that it
// names, when it names one.
func (v *validation) loaderError(root *yaml.Node, err error) {
	msg := err.Error()
	var forbidden *loader.ForbiddenPropertiesError
	if errors.As(err, &forbidden) {
		msg = "docker stack deploy doesn't support " + msg
	}
	p := Problem{Message: msg}
	// A path starts with a key of the file, such as services.
	if m := pathError.FindStringSubmatch(msg); m != nil {
		path := strings.Split(m[1], ".")
		if k, _ := pair(root, path[0]); k != nil {
			if n := lookup(root, path); n != nil {
				p = at(m[1], n, msg)
			}
		}
	}
	v.report.Errors = append(v.report.Errors, p)
}

// lookup returns the node at the path: each segment a key of a mapping,
// whose keys may hold dots, or an index of a sequence; or the deepest node
// that the path reaches.
func lookup(n *yaml.Node, path []string) *yaml.Node {
	n = resolve(n)
	for len(path) > 0 {
		switch n.Kind {
		case yaml.MappingNode:
			found := false
			// The longest key that the path's next segments make.
			for k := len(path); k >= 1 && !found; k-- {
				key := strings.Join(path[:k], ".")
				if kn, vn := pair(n, key); kn != nil {
					if k == len(path) && (vn == nil || vn.Kind == yaml.ScalarNode) {
						return vn
					}
					n, path, found = vn, path[k:], true
				}
			}
			if !found {
				return n
			}
		case yaml.SequenceNode:
			i, err := strconv.Atoi(path[0])
			if err != nil || i < 0 || i >= len(n.Content) {
				return n
			}
			n, path = resolve(n.Content[i]), path[1:]
		default:
			return n
		}
	}
	return n
}
