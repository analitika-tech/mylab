//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"
)

// rbacFiles are testdata/roles.yaml and testdata/permissions.yaml, which
// the permission matrix's expectations come from.
type rbacFiles struct {
	Roles       map[string]roleSpec       `yaml:"roles"`
	Permissions map[string]permissionSpec `yaml:"permissions"`
}

// roleSpec is a role of roles.yaml.
type roleSpec struct {
	Scope string `yaml:"scope"`
	Kind  string `yaml:"kind"`
	// Permissions is a list, or "all": every permission of the scope.
	Permissions yaml.Node `yaml:"permissions"`
	all         bool
	list        []string
}

// command is a labctl call of permissions.yaml.
type command struct {
	Labctl []string `yaml:"labctl"`
	Stdin  string   `yaml:"stdin"`
	Exit   int      `yaml:"exit"`
	// Save takes fields of the -o json answer as placeholders, by name.
	Save map[string]string `yaml:"save"`
}

// permissionSpec is a permission of permissions.yaml, and its action.
type permissionSpec struct {
	Scope        string            `yaml:"scope"`
	Labctl       []string          `yaml:"labctl"`
	Exit         int               `yaml:"exit"`
	Web          string            `yaml:"web"`
	Needs        []string          `yaml:"needs"`
	RefusedBy    map[string]string `yaml:"refused_by"`
	Stdin        string            `yaml:"stdin"`
	Setup        []command         `yaml:"setup"`
	AfterSuccess []command         `yaml:"after_success"`
	AfterRefusal []command         `yaml:"after_refusal"`
	Hook         string            `yaml:"hook"`
	// Also are more actions of the permission, each checked as the
	// permission's own, of its scope: such as a Kubernetes project's form
	// of a Swarm project's command (K8S-08).
	Also []permissionSpec `yaml:"also"`
}

func loadRBACFiles(t *testing.T) rbacFiles {
	t.Helper()
	var f rbacFiles
	for _, name := range []string{"roles.yaml", "permissions.yaml"} {
		b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: the suite's own testdata.
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(b, &f); err != nil {
			t.Fatalf("testdata/%s: %v", name, err)
		}
	}
	for name, r := range f.Roles {
		switch {
		case r.Permissions.Kind == yaml.ScalarNode && r.Permissions.Value == "all":
			r.all = true
		case r.Permissions.Kind == yaml.SequenceNode:
			if err := r.Permissions.Decode(&r.list); err != nil {
				t.Fatalf("testdata/roles.yaml: %s: %v", name, err)
			}
		default:
			t.Fatalf("testdata/roles.yaml: %s: permissions must be a list, or all", name)
		}
		if r.Scope != "project" && r.Scope != "platform" {
			t.Fatalf("testdata/roles.yaml: %s: the scope %q", name, r.Scope)
		}
		for _, p := range r.list {
			if f.Permissions[p].Scope != r.Scope {
				t.Fatalf("testdata/roles.yaml: %s holds %s, which permissions.yaml doesn't map as a %s permission", name, p, r.Scope)
			}
		}
		f.Roles[name] = r
	}
	for name, p := range f.Permissions {
		if p.Scope != "project" && p.Scope != "platform" {
			t.Fatalf("testdata/permissions.yaml: %s: the scope %q", name, p.Scope)
		}
		if (len(p.Labctl) > 0) == (p.Web != "") {
			t.Fatalf("testdata/permissions.yaml: %s: want labctl or web", name)
		}
	}
	return f
}

// permissionNames returns the permissions that permissions.yaml maps, in
// order.
func (f rbacFiles) permissionNames() []string {
	var out []string
	for name := range f.Permissions {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// scopePermissions returns the permissions of a scope, in order.
func (f rbacFiles) scopePermissions(scope string) []string {
	var out []string
	for name, p := range f.Permissions {
		if p.Scope == scope {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// sortedPermissions returns the role's permissions, in order. A role of all
// has none here: permissionsOf computes them.
func (r roleSpec) sortedPermissions() []string { return sorted(r.list) }

// permissionsOf returns what a role holds, as roles.yaml says.
func (f rbacFiles) permissionsOf(role string) []string {
	r := f.Roles[role]
	if r.all {
		return f.scopePermissions(r.Scope)
	}
	return r.sortedPermissions()
}

// holds reports whether a role holds a permission, as roles.yaml says.
func (f rbacFiles) holds(role, permission string) bool {
	return slices.Contains(f.permissionsOf(role), permission)
}
