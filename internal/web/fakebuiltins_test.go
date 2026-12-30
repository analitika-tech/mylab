package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// fakeBuiltin is a built-in playbook of fakeAPI.
type fakeBuiltin struct {
	key, name, description string
	// cluster is the cluster type of the projects that may run it, or ""
	// for any.
	cluster string
	content string
	params  []fakeParam
	// extra are the permissions that a run needs besides
	// playbook_runs.execute.
	extra []string
	// forms says that it forms the cluster, whose runs never target a
	// database server.
	forms bool
	// typed are its parameters as the API shows them, in JSON, in place of
	// params: of the typed parameters (RUN-11).
	typed string
}

// fakeParam is a parameter of a fakeBuiltin: its default is nil for one
// that's required.
type fakeParam struct {
	name, typ, description string
	def                    any
	// clusters are the types of the projects that have it, or none for
	// every type.
	clusters []string
}

// fakeBuiltins are the fake's built-in playbooks, in the order of their
// keys: k3s cluster, of Kubernetes projects, Swarm cluster, as the
// master's, Tune, which takes an int and a required string, and needs
// servers.update, and Worker install, as the master's, which needs
// join_tokens.manage.
var fakeBuiltins = []fakeBuiltin{
	{
		key: "k3s-cluster", name: "k3s cluster", description: "Forms the project's Kubernetes cluster with k3s.", cluster: "kubernetes",
		content: "- hosts: all\n  tasks: []\n", forms: true,
	},
	{
		key: "swarm-cluster", name: "Swarm cluster", description: "Forms the project's <Docker Swarm>.", cluster: "swarm",
		content: "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n",
		params:  []fakeParam{{name: "install_docker", typ: "bool", def: true, description: "Whether to install Docker Engine."}},
		forms:   true,
	},
	{
		key: "pg", name: "Postgres", description: "A PostgreSQL server.", content: "- hosts: all\n  tasks: []\n",
		typed: `[
			{"name": "databases", "type": "list", "required": true, "default": null, "description": "The databases.",
			 "items": {"name": "", "type": "object", "required": true, "default": null, "description": "", "fields": [
			   {"name": "name", "type": "string", "required": true, "default": null, "description": "Its name."},
			   {"name": "password", "type": "secret", "required": true, "default": null, "description": "Its owner's password."},
			   {"name": "max_db_connections", "type": "int", "required": false, "default": 10, "description": "Its connections."}]}},
			{"name": "backup", "type": "object", "required": true, "default": null, "description": "The backups.", "fields": [
			   {"name": "repo", "type": "enum", "required": true, "default": null, "description": "Where.", "values": ["s3", "posix", "none"]},
			   {"name": "cipher_pass", "type": "secret", "required": true, "default": null, "description": "The key.",
			    "when": {"field": "repo", "values": ["s3", "posix"]}},
			   {"name": "path", "type": "string", "required": false, "default": "/var/lib/pgbackrest", "description": "The directory.",
			    "when": {"field": "repo", "values": ["posix"]}}]},
			{"name": "notify", "type": "object", "required": false, "default": null, "description": "Optional.", "fields": [
			   {"name": "token", "type": "secret", "required": true, "default": null, "description": "The token."}]},
			{"name": "ssh_from", "type": "list", "required": false, "default": [], "description": "Where SSH comes from.",
			 "items": {"name": "", "type": "string", "required": true, "default": null, "description": "", "format": "ipv4_cidr_or_any"}},
			{"name": "pg_settings", "type": "map", "required": false, "default": {}, "description": "Settings.",
			 "items": {"name": "", "type": "string", "required": true, "default": null, "description": ""}},
			{"name": "upgrade", "type": "bool", "required": false, "default": false, "description": "Upgrades."}]`,
	},
	{
		key: "tune", name: "Tune", description: "Tunes the kernel.", content: "- hosts: all\n  tasks: []\n",
		params: []fakeParam{
			{name: "swappiness", typ: "int", def: 10, description: "The kernel's vm.swappiness."},
			{name: "profile", typ: "string", description: "The tuned profile: throughput or latency."},
		},
		extra: []string{"servers.update"},
	},
	{
		key: "worker-install", name: "Worker install", description: "Installs or upgrades the myLab worker on the project's servers.",
		content: "- hosts: all\n  tasks: []\n",
		params: []fakeParam{
			{name: "reregister", typ: "bool", def: false, description: "Whether to register every server's worker again."},
			{name: "manage_containers", typ: "bool", def: true, clusters: []string{typeBareMetal},
				description: "It adds the worker's user to the group docker, which amounts to root on the server."},
		},
		extra: []string{"join_tokens.manage"},
	},
}

// json returns b as the API shows a built-in, with its content if detail.
func (b fakeBuiltin) json(detail bool) map[string]any {
	params := []any{}
	for _, p := range b.params {
		params = append(params, map[string]any{"name": p.name, "type": p.typ, "default": p.def, "required": p.def == nil,
			"description": p.description, "cluster_types": append([]string{}, p.clusters...)})
	}
	if b.typed != "" {
		_ = json.Unmarshal([]byte(b.typed), &params)
	}
	var cluster any
	if b.cluster != "" {
		cluster = b.cluster
	}
	extra := b.extra
	if extra == nil {
		extra = []string{}
	}
	j := map[string]any{
		"key": b.key, "name": b.name, "description": b.description, "cluster_type": cluster, "forms_cluster": b.forms,
		"content_hash": hashOf(b.content), "parameters": params, "extra_permissions": extra,
	}
	if detail {
		j["content"] = b.content
	}
	return j
}

// builtinNamed returns the fake's built-in with key, or false.
func builtinNamed(key string) (fakeBuiltin, bool) {
	i := slices.IndexFunc(fakeBuiltins, func(b fakeBuiltin) bool { return b.key == key })
	if i < 0 {
		return fakeBuiltin{}, false
	}
	return fakeBuiltins[i], true
}

// serveBuiltins answers GET /builtin-playbooks, in one page, and GET
// /builtin-playbooks/{key}, for any signed-in user.
func serveBuiltins(w http.ResponseWriter, r *http.Request, key string) {
	if r.Method != http.MethodGet {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	if key == "" {
		items := []map[string]any{}
		for _, b := range fakeBuiltins {
			items = append(items, b.json(false))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
		return
	}
	b, ok := builtinNamed(key)
	if !ok {
		writeProblem(w, http.StatusNotFound, "builtin_playbook_not_found", "the built-in playbook doesn't exist")
		return
	}
	writeJSON(w, http.StatusOK, b.json(true))
}

// typedArguments checks the extra vars of a run of a typed built-in, pg, as
// the API does, only so far as the tests need: a database named Bad is
// refused at its name, and a secret reference to MISSING is
// secret_reference_invalid at its place.
func typedArguments(w http.ResponseWriter, given map[string]any) bool {
	dbs, _ := given["databases"].([]any)
	var bad, missing []fieldProblem
	for i, d := range dbs {
		db, _ := d.(map[string]any)
		at := "body.extra_vars.databases[" + strconv.Itoa(i) + "]"
		if db["name"] == "Bad" {
			bad = append(bad, fieldProblem{Location: at + ".name", Message: "doesn't match ^[a-z][a-z0-9_]{0,62}$"})
		}
		if db["password"] == "MISSING" {
			missing = append(missing, fieldProblem{Location: at + ".password",
				Message: "names MISSING, which neither the project nor the platform has"})
		}
	}
	switch {
	case bad != nil:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", bad...)
		return false
	case missing != nil:
		writeProblem(w, http.StatusUnprocessableEntity, "secret_reference_invalid",
			"the parameters reference variables that don't exist, or aren't secret", missing...)
		return false
	}
	return true
}

// builtinArguments checks the extra vars of a run of b, as the API does:
// each must be a parameter, of its type, and Tune's profile throughput or
// latency; a required one that's missing is an error too. It answers the
// first problem, and reports whether there was none.
func builtinArguments(w http.ResponseWriter, b fakeBuiltin, given map[string]any) bool {
	if b.typed != "" {
		return typedArguments(w, given)
	}
	var unknown, invalid []fieldProblem
	for name, v := range given {
		i := slices.IndexFunc(b.params, func(p fakeParam) bool { return p.name == name })
		if i < 0 {
			unknown = append(unknown, fieldProblem{Location: "body.extra_vars." + name, Message: "isn't a parameter of " + b.key})
			continue
		}
		p := b.params[i]
		ok := false
		switch p.typ {
		case "bool":
			_, ok = v.(bool)
		case "int":
			n, isNumber := v.(float64)
			ok = isNumber && n == float64(int(n))
		case "string":
			s, isString := v.(string)
			ok = isString && (p.name != "profile" || s == "throughput" || s == "latency")
		}
		if !ok {
			invalid = append(invalid, fieldProblem{Location: "body.extra_vars." + name, Message: "isn't a valid " + p.typ})
		}
	}
	for _, p := range b.params {
		if _, ok := given[p.name]; !ok && p.def == nil {
			invalid = append(invalid, fieldProblem{Location: "body.extra_vars." + p.name, Message: "is required"})
		}
	}
	switch {
	case unknown != nil:
		writeProblem(w, http.StatusUnprocessableEntity, "unknown_parameter",
			"the extra vars of a built-in playbook's run are its parameters, and nothing else", unknown...)
		return false
	case invalid != nil:
		slices.SortFunc(invalid, func(a, b fieldProblem) int { return strings.Compare(a.Location, b.Location) })
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", invalid...)
		return false
	}
	return true
}
