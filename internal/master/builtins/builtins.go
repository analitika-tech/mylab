// Package builtins is the master's built-in playbooks (DESIGN §11, P17):
// playbooks that come with the master, such as swarm-cluster, which forms a
// project's Docker Swarm, and which projects run through the normal run API
// (RUN-02), by their keys.
//
// A built-in declares its cluster type, if it's for one, its parameters,
// which are the only extra vars that its runs take, the permissions that
// its runs need besides playbook_runs.execute, and two optional hooks:
// Prepare, before the run starts, and Verify, once its playbook has
// succeeded. The files are in playbooks/builtin, which the master embeds.
// Built-ins are kept per cluster type, so that a Kubernetes one can follow
// the Swarm one (§11).
package builtins

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/playbooks/builtin"
)

// The types of parameters (RUN-04, RUN-11): bool, string and int, and the
// typed ones that compose them.
const (
	TypeBool   = "bool"
	TypeString = "string"
	TypeInt    = "int"
	// TypeEnum is a string, one of Values.
	TypeEnum = "enum"
	// TypeSecret is a reference to a secret variable, the project's or the
	// platform's, by its name: the run resolves it and masks it, and its
	// value is never in the parameters.
	TypeSecret = "secret"
	// TypeObject is an object of Fields.
	TypeObject = "object"
	// TypeList is a list of Items.
	TypeList = "list"
	// TypeMap is an object whose names are KeyPattern's, each of Items.
	TypeMap = "map"
)

// Types are the types of parameters.
var Types = []string{TypeBool, TypeString, TypeInt, TypeEnum, TypeSecret, TypeObject, TypeList, TypeMap}

// Parameter is a parameter of a built-in: an extra var that its runs may
// set, of its type, and that has its default otherwise; or a field of an
// object parameter, or the type of a list's or a map's items.
type Parameter struct {
	// Name is the extra var's name, a variable name of Ansible's, or the
	// field's; an item's has none.
	Name string
	// Type is one of Types.
	Type string
	// Default is the value when a run doesn't set it, of the type: a bool,
	// a string, an int, a []any or a map[string]any. Without one, a run
	// must set it, unless it's Optional.
	Default     any
	Description string
	// Optional lets a run leave out a parameter without a default: the
	// run's extra vars then leave it out too, and the playbook decides.
	Optional bool
	// ClusterTypes are the types of the projects whose runs have the
	// parameter, every type's when there are none: a run in another type's
	// project may not set it, and doesn't get it (ForProject). A built-in's
	// own parameters alone may have them.
	ClusterTypes []projects.ClusterType
	// Values are an enum's.
	Values []string
	// Fields are an object's, in order.
	Fields []Parameter
	// Items is the type of a list's or a map's items.
	Items *Parameter
	// Pattern is a regular expression that a string matches whole, and
	// Format one of the formats, such as FormatIPv4CIDR.
	Pattern string
	Format  string
	// KeyPattern is one that a map's names match.
	KeyPattern string
	// Min and Max bound an int.
	Min, Max *int
	// MaxLength bounds a string, in bytes, 1024 when it's 0. MinLength is
	// the fewest characters of a secret's value, without the white space
	// around it, which the run checks once it has resolved it.
	MinLength, MaxLength int
	// MaxItems bounds a list or a map, when it isn't 0.
	MaxItems int
	// Charset is what a secret's value, resolved, must be of, such as
	// CharsetLine for one written into a file of settings, which the run
	// checks with MinLength, or "" for anything.
	Charset string
	// Text takes a number or a boolean for a string, as its text.
	Text bool
	// When makes an object's field apply only when another field of the
	// object, an enum before it, has one of the values: otherwise, a run
	// may not set it, and it's left out.
	When *When
}

// When is the condition of an object's field: its Field, an enum, has one
// of the Values.
type When struct {
	Field  string
	Values []string
}

// Required reports whether a run must set the parameter: it has no
// default, and isn't optional.
func (p Parameter) Required() bool { return p.Default == nil && !p.Optional }

// InProject reports whether a run in a project of the type has the
// parameter.
func (p Parameter) InProject(t projects.ClusterType) bool {
	return len(p.ClusterTypes) == 0 || slices.Contains(p.ClusterTypes, t)
}

// Input is what the hooks of a built-in get about its run.
type Input struct {
	RunID     string
	ProjectID string
	// Targets are the servers of the run's inventory, every server of the
	// project, with their pending host keys.
	Targets []servers.Target
	// ServerIDs are those that the run targets.
	ServerIDs []string
	// Check is set for a run in check mode, which changes nothing.
	Check bool
	// Timeout is how long the run may take (WRK-06).
	Timeout time.Duration
}

// Preparation is what a built-in's Prepare returns.
type Preparation struct {
	// ExtraVars are extra vars that the run gets besides its parameters,
	// which may have any name, those that start with mylab_ too: each is a
	// bool, a string, an int, nil, a []any or a map[string]any of those.
	ExtraVars map[string]any
	// Mask are values that the run's output masks, besides the project's
	// mask set, such as a token that the run hands to its servers.
	Mask []redact.Secret
	// Cleanup, when set, runs once the run has ended, whatever its status,
	// or once its creation failed. It must be quick, and handle its own
	// errors.
	Cleanup func()
	// Created, when set, runs in the transaction that creates the run,
	// through q, once the run's row exists, such as to store a join token
	// that references the run (WRK-06). An error rolls the creation back.
	Created func(ctx context.Context, q *queries.Queries) error
}

// Builtin is a built-in playbook.
type Builtin struct {
	// Key names the built-in in the API, such as swarm-cluster.
	Key         string
	Name        string
	Description string
	// ClusterType is the cluster type of the projects whose runs it's for,
	// or "" for every project.
	ClusterType projects.ClusterType
	// FormsCluster is set for a built-in that forms, joins or upgrades the
	// project's cluster's nodes, which a connected cluster's never are
	// (K8S-11): a connected project's run of it is refused. Its runs target
	// the cluster's servers alone, never a database server (RES-09).
	FormsCluster bool
	// File is the playbook's file in playbooks/builtin, and Content and
	// ContentHash its content and the content's SHA-256, in lower-case
	// hex, which New reads.
	File        string
	Content     string
	ContentHash string
	Parameters  []Parameter
	// ExtraPermissions are the project permissions that a run of the
	// built-in needs besides playbook_runs.execute.
	ExtraPermissions []rbac.Permission
	// Prepare, when set, runs once a run of the built-in has passed its
	// checks, before the run is created: what it returns goes to the run.
	// An error refuses the run.
	Prepare func(ctx context.Context, in Input) (Preparation, error)
	// Verify, when set, runs once the playbook of a run has exited with 0,
	// and may write lines to the run's output. An error fails the run with
	// verification_failed. ctx is done when the run is cancelled.
	Verify func(ctx context.Context, in Input, out io.Writer) error
	// Check, when set, checks what the types can't, such as names that
	// must be unique, once the arguments are of their types: each problem
	// at its location, such as body.extra_vars.databases[1].name.
	Check func(args map[string]any) []apperr.Detail
}

// ForProject returns the built-in with the parameters that a run in a
// project of the type has.
func (b Builtin) ForProject(t projects.ClusterType) Builtin {
	b.Parameters = slices.DeleteFunc(slices.Clone(b.Parameters), func(p Parameter) bool { return !p.InProject(t) })
	return b
}

// The errors about built-ins.
var (
	// ErrNotFound is a key that no built-in has.
	ErrNotFound = apperr.New(apperr.NotFound, "builtin_playbook_not_found", "the built-in playbook doesn't exist")
)

// CodeUnknownParameter is the code of extra vars of a run of a built-in
// that aren't its parameters.
const CodeUnknownParameter = "unknown_parameter"

// Registry is the built-ins, by their keys. It's immutable, and safe for
// concurrent use.
type Registry struct {
	list []Builtin
}

// keyPattern is the form of a built-in's key.
var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// parameterName is the form of a parameter's name: an extra var's.
var parameterName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// New returns the registry of the built-ins, whose content it reads from
// files by their File. It returns an error when a key isn't of the form
// [a-z][a-z0-9-]* or is taken, when a file is missing, or doesn't pass the
// validation of playbooks (RES-05), when a parameter's name or type is
// invalid, or its default isn't of its type, and when an extra permission
// isn't a project permission of the catalog.
func New(files interface{ ReadFile(string) ([]byte, error) }, defs ...Builtin) (*Registry, error) {
	r := &Registry{}
	for _, b := range defs {
		if !keyPattern.MatchString(b.Key) {
			return nil, fmt.Errorf("builtins: the key %q isn't of the form [a-z][a-z0-9-]*", b.Key)
		}
		if slices.ContainsFunc(r.list, func(o Builtin) bool { return o.Key == b.Key }) {
			return nil, fmt.Errorf("builtins: the key %s is taken", b.Key)
		}
		content, err := files.ReadFile(b.File)
		if err != nil {
			return nil, fmt.Errorf("builtins: %s: %w", b.Key, err)
		}
		b.Content = string(content)
		sum := sha256.Sum256(content)
		b.ContentHash = hex.EncodeToString(sum[:])
		if err := playbooks.Validate(b.Content).Err(); err != nil {
			return nil, fmt.Errorf("builtins: %s: %s doesn't pass the validation: %w", b.Key, b.File, err)
		}
		for _, p := range b.Parameters {
			if err := checkParameter(p, nil, true); err != nil {
				return nil, fmt.Errorf("builtins: %s: the parameter %q: %w", b.Key, p.Name, err)
			}
		}
		for _, perm := range b.ExtraPermissions {
			if def, ok := rbac.Lookup(perm); !ok || def.Scope != rbac.ScopeProject {
				return nil, fmt.Errorf("builtins: %s: %q isn't a project permission of the catalog", b.Key, perm)
			}
		}
		r.list = append(r.list, b)
	}
	slices.SortFunc(r.list, func(a, b Builtin) int { return cmp.Compare(a.Key, b.Key) })
	return r, nil
}

// Default returns the registry of the master's built-ins, from
// playbooks/builtin: swarm-cluster and k3s-cluster, without their
// verifications of the workers, worker-install, which isn't set up: its
// runs are refused, and postgres-server, without its check of Docker. It
// panics when one is invalid, which a test catches.
func Default() *Registry {
	return Master(WorkerInstallConfig{}, ClusterConfig{})
}

// Master returns the registry of the master's built-ins, with worker-install
// set up with wi, and the built-ins that form a cluster, swarm-cluster and
// k3s-cluster (K8S-02), and postgres-server (RUN-11), with cc. It panics
// when one is invalid, which a test catches.
func Master(wi WorkerInstallConfig, cc ClusterConfig) *Registry {
	r, err := New(builtin.Files, SwarmCluster(cc), K3sCluster(cc), WorkerInstall(wi), PostgresServer(cc))
	if err != nil {
		panic(err)
	}
	return r
}

// List returns the built-ins, in the order of their keys.
func (r *Registry) List() []Builtin {
	return slices.Clone(r.list)
}

// Get returns the built-in with the key, or ErrNotFound.
func (r *Registry) Get(key string) (Builtin, error) {
	i := slices.IndexFunc(r.list, func(b Builtin) bool { return b.Key == key })
	if i < 0 {
		return Builtin{}, ErrNotFound
	}
	return r.list[i], nil
}

// Arguments returns the arguments of a run of the built-in, from given, its
// extra vars, decoded with json.Decoder.UseNumber: each parameter's value,
// of its type, or its default, and the secret references among them, each
// of which becomes {{ mylab_vars.NAME }} in the values. A name that isn't a
// parameter's, or an object's field's, is a CodeUnknownParameter error, and
// a value that isn't of its type, a required one that's missing, or what
// the built-in's Check finds, a validation error, each at its location,
// such as body.extra_vars.databases[1].name. Strings are taken as they
// are: one that holds {{, {% or {# is refused.
func (b Builtin) Arguments(given map[string]any) (Args, error) {
	st := typing{builtin: b.Key}
	values := st.object(b.Parameters, given, "body.extra_vars")
	if st.unknown == nil && st.invalid == nil && b.Check != nil {
		st.invalid = b.Check(values)
	}
	switch {
	case st.unknown != nil:
		return Args{}, apperr.New(apperr.Validation, CodeUnknownParameter,
			"the extra vars of a built-in playbook's run are its parameters, and nothing else").
			WithDetails(st.unknown...)
	case st.invalid != nil:
		return Args{}, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
			WithDetails(st.invalid...)
	}
	return Args{Values: values, Secrets: st.secrets}, nil
}

// checkParameter returns what's wrong with a parameter's definition, of an
// object whose fields are siblings, or of the built-in's, top.
func checkParameter(p Parameter, siblings []Parameter, named bool) error {
	switch {
	case named && !parameterName.MatchString(p.Name):
		return fmt.Errorf("the name %q is invalid", p.Name)
	case !named && p.Name != "":
		return errors.New("an item has a name")
	case !slices.Contains(Types, p.Type):
		return fmt.Errorf("the type %q isn't one of %s", p.Type, strings.Join(Types, ", "))
	case p.Type == TypeEnum && len(p.Values) == 0:
		return errors.New("an enum has no values")
	case p.Type == TypeObject && len(p.Fields) == 0:
		return errors.New("an object has no fields")
	case (p.Type == TypeList || p.Type == TypeMap) == (p.Items == nil):
		return errors.New("a list or a map has its items' type, and nothing else does")
	case p.Format != "" && formats[p.Format] == "":
		return fmt.Errorf("the format %q is unknown", p.Format)
	case p.Charset != "" && (charsets[p.Charset] == "" || p.Type != TypeSecret):
		return fmt.Errorf("the character set %q is unknown, or of another type than a secret", p.Charset)
	case p.Optional && p.Default != nil:
		return errors.New("it's optional, and has a default")
	}
	for _, re := range []string{p.Pattern, p.KeyPattern} {
		if re == "" {
			continue
		}
		if _, err := regexp.Compile(re); err != nil || !strings.HasPrefix(re, "^") || !strings.HasSuffix(re, "$") {
			return fmt.Errorf("the pattern %q isn't a regular expression from ^ to $", re)
		}
	}
	if w := p.When; w != nil {
		i := slices.IndexFunc(siblings, func(o Parameter) bool { return o.Name == w.Field })
		if i < 0 || siblings[i].Type != TypeEnum || len(w.Values) == 0 {
			return fmt.Errorf("its condition names %q, which isn't an enum before it", w.Field)
		}
	}
	for i, f := range p.Fields {
		if slices.ContainsFunc(p.Fields[:i], func(o Parameter) bool { return o.Name == f.Name }) {
			return fmt.Errorf("the field %q is there twice", f.Name)
		}
		if err := checkParameter(f, p.Fields[:i], true); err != nil {
			return fmt.Errorf("the field %q: %w", f.Name, err)
		}
	}
	if p.Items != nil {
		if err := checkParameter(*p.Items, nil, false); err != nil {
			return fmt.Errorf("its items: %w", err)
		}
	}
	if p.Default != nil {
		var st typing
		st.value(p, jsonValue(p.Default), "default")
		if len(st.invalid) > 0 || len(st.unknown) > 0 || len(st.secrets) > 0 {
			return fmt.Errorf("its default isn't of its type: %v", append(st.invalid, st.unknown...))
		}
	}
	return nil
}

// jsonValue returns v, a default, as encoding/json decodes it with
// UseNumber: an int as a json.Number.
func jsonValue(v any) any {
	switch x := v.(type) {
	case int:
		return json.Number(strconv.Itoa(x))
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = jsonValue(e)
		}
		return out
	}
	return v
}
