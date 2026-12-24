package labctl

import (
	"strings"
	"testing"
)

// builtin-playbook get lists a built-in's parameters with their types: an
// object's fields and a list's items' fields indented below it, each
// required, with its default, or optional, with what bounds it, and an
// object's field with its condition (RUN-11).
func TestBuiltinParameters(t *testing.T) {
	m := newFakeMaster(t)
	m.json("GET /builtin-playbooks/db", `{"key": "db", "name": "DB", "cluster_type": null, "description": "A server.",
		"extra_permissions": [], "content": "- hosts: all\n", "parameters": [
		{"name": "databases", "type": "list", "required": true, "default": null, "description": "The databases.", "max_items": 50,
		 "items": {"name": "", "type": "object", "required": true, "default": null, "description": "", "fields": [
		   {"name": "name", "type": "string", "required": true, "default": null, "description": "Its name.", "pattern": "^[a-z]+$"},
		   {"name": "password", "type": "secret", "required": true, "default": null, "description": "Its owner's password.", "charset": "printable"},
		   {"name": "max_db_connections", "type": "int", "required": false, "default": 10, "description": "", "minimum": 1, "maximum": 10000}]}},
		{"name": "backup", "type": "object", "required": true, "default": null, "description": "The backups.", "fields": [
		   {"name": "repo", "type": "enum", "required": true, "default": null, "description": "", "values": ["s3", "posix", "none"]},
		   {"name": "path", "type": "string", "required": false, "default": "/var/lib/pgbackrest", "description": "",
		    "when": {"field": "repo", "values": ["posix"]}}]},
		{"name": "ssh_from", "type": "list", "required": false, "default": [], "description": "", "items":
		   {"name": "", "type": "string", "required": true, "default": null, "description": "", "format": "ipv4_cidr_or_any"}},
		{"name": "notify", "type": "object", "required": false, "default": null, "description": "Optional.", "fields": [
		   {"name": "token", "type": "secret", "required": true, "default": null, "description": ""}]}]}`)
	u := loggedIn(t, m)
	if code := u.run("builtin-playbook", "get", "db"); code != 0 {
		t.Fatalf("builtin-playbook get = %d: %s", code, u.err.String())
	}
	for _, want := range []string{
		"Parameters:\n",
		"  databases: list of objects, required, at most 50. The databases.\n",
		"    name: string, required, matching ^[a-z]+$. Its name.\n",
		"    password: a secret variable's name, required, a value of printable ASCII without spaces. Its owner's password.\n",
		"    max_db_connections: int, 10 by default, from 1 to 10000\n",
		"  backup: object, required. The backups.\n",
		"    repo: one of s3, posix, none, required\n",
		"    path: string, /var/lib/pgbackrest by default, when repo is posix\n",
		"  ssh_from: list of strings (ipv4_cidr_or_any), [] by default\n",
		"  notify: object, optional. Optional.\n",
		"    token: a secret variable's name, required\n",
		"Content:",
	} {
		if !strings.Contains(u.out.String(), want) {
			t.Errorf("builtin-playbook get doesn't print %q:\n%s", want, u.out.String())
		}
	}
}
