// Package builtin holds the files of the built-in playbooks (DESIGN §3,
// RUN-04), embedded into the master, which runs them through the normal
// run API (P17). Package builtins defines them.
package builtin

import "embed"

// Files are the built-in playbooks, by file name, such as
// swarm-cluster.yml.
//
//go:embed *.yml
var Files embed.FS
