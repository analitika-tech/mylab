// Package tokenpresets holds the presets of the personal access tokens'
// permissions (LATER-01): names for lists of permissions of the catalog,
// which labctl and the web UI offer, and expand themselves, since the API
// takes the permissions. One list, so that a preset means the same in both.
package tokenpresets

import "slices"

// Preset is a name for a list of permissions.
type Preset struct {
	// Name is what labctl's --preset and the web UI call it.
	Name string
	// Description says what a token of the preset may do.
	Description string
	// Permissions are its permissions of the catalog, sorted.
	Permissions []string
}

// presets are the presets, sorted by name.
var presets = []Preset{
	{
		Name: "provisioning",
		Description: "Create VMs with a platform playbook such as create-vm, add them as servers, install their " +
			"workers and form their cluster, as a CI job does",
		Permissions: []string{
			"join_tokens.manage",
			"playbook_runs.execute",
			"playbook_runs.read",
			"servers.create",
			"servers.read",
			"servers.update",
			"ssh_keys.read",
			"workers.read",
		},
	},
}

// All returns the presets, sorted by name.
func All() []Preset {
	out := make([]Preset, len(presets))
	for i, p := range presets {
		out[i] = p
		out[i].Permissions = slices.Clone(p.Permissions)
	}
	return out
}

// Lookup returns the preset with the name.
func Lookup(name string) (Preset, bool) {
	for _, p := range All() {
		if p.Name == name {
			return p, true
		}
	}
	return Preset{}, false
}

// Names returns the presets' names, sorted.
func Names() []string {
	names := make([]string, len(presets))
	for i, p := range presets {
		names[i] = p.Name
	}
	return names
}
