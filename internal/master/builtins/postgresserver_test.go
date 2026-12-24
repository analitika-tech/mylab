package builtins_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/servers"
)

// yamlVars returns YAML as a run's extra vars, decoded from JSON with
// json.Number, as labctl's --extra-vars-file sends it.
func yamlVars(t *testing.T, text []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := yaml.Unmarshal(text, &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, string(b))
}

// postgresServer returns the master's postgres-server.
func postgresServer(t *testing.T) builtins.Builtin {
	t.Helper()
	b, err := builtins.Default().Get(builtins.PostgresServerKey)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A project's parameters file, with its secrets as references to mylab_vars,
// is postgres-server's arguments as it is: those references are its secret
// references, and the defaults fill in the rest, those whose condition
// doesn't hold left out.
func TestPostgresServerVars(t *testing.T) {
	b := postgresServer(t)
	text, err := os.ReadFile("testdata/postgres-server.yaml")
	if err != nil {
		t.Fatal(err)
	}
	args, err := b.Arguments(yamlVars(t, text))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range args.Secrets {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	if want := []string{"APP_DB_PASSWORD", "PGBACKREST_CIPHER_PASS", "PGBACKREST_S3_KEY",
		"PGBACKREST_S3_KEY_SECRET", "SHOP_DB_PASSWORD", "WIKI_DB_PASSWORD"}; !slices.Equal(names, want) {
		t.Errorf("the secret references are %v, want %v", names, want)
	}
	backup, _ := args.Values["backup"].(map[string]any)
	s3, _ := backup["s3"].(map[string]any)
	if backup["cipher_pass"] != "{{ mylab_vars.PGBACKREST_CIPHER_PASS }}" || backup["retention_days"] != 30 ||
		backup["path"] != nil || s3["uri_style"] != "path" || s3["key"] != "{{ mylab_vars.PGBACKREST_S3_KEY }}" {
		t.Errorf("the backup is %v", backup)
	}
	if args.Values["listen_interface"] != "ens3" || args.Values["pgbouncer_port"] != 6432 ||
		args.Values["pg_major"] != 17 || args.Values["upgrade"] != false {
		t.Errorf("the arguments are %v", args.Values)
	}
	for _, ref := range args.Secrets {
		if ref.Name == "PGBACKREST_CIPHER_PASS" && (ref.MinLength != 20 || ref.Location != "body.extra_vars.backup.cipher_pass") {
			t.Errorf("the cipher's reference is %+v", ref)
		}
	}
}

// What postgres-server's playbook asserted, the master checks before the
// run: unique names, none reserved, the connections within PostgreSQL's,
// the settings that the playbook owns, and PgBouncer's port.
func TestPostgresServerChecks(t *testing.T) {
	b := postgresServer(t)
	_, err := b.Arguments(decode(t, `{
		"databases": [{"name": "app", "password": "A", "max_db_connections": 50},
		              {"name": "app", "password": "B", "max_db_connections": 45},
		              {"name": "postgres", "password": "C"}],
		"clients": [{"name": "web", "address": "10.0.0.1"}, {"name": "web", "address": "10.0.0.2"}],
		"backup": {"repo": "none"},
		"pg_settings": {"work_mem": "16MB", "listen_addresses": "*", "pgaudit.log": "none", "myapp.note": "ends with \\"},
		"pgbouncer_port": 5432}`))
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Code != "validation_failed" {
		t.Fatalf("the checks = %v", err)
	}
	var got []string
	for _, d := range e.Details {
		got = append(got, d.Location+": "+d.Message)
	}
	want := []string{
		"body.extra_vars.databases[1].name: is another database's",
		"body.extra_vars.databases[2].name: is reserved: postgres, pgbouncer, pgbouncer_auth, monitoring, template0 and template1 are",
		"body.extra_vars.databases: have 105 connections together, which pg_max_connections, 100, leaves 90 of",
		"body.extra_vars.clients[1].name: is another client's",
		"body.extra_vars.pg_settings.listen_addresses: is set by the playbook itself",
		`body.extra_vars.pg_settings["myapp.note"]: holds a backslash, which PostgreSQL's settings file reads as an escape`,
		`body.extra_vars.pg_settings["pgaudit.log"]: is set by the playbook itself`,
		"body.extra_vars.pgbouncer_port: is PostgreSQL's own port",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the problems are\n%q\nwant\n%q", got, want)
	}
	// An s3 repository needs its bucket and its key, and a posix one no s3.
	_, err = b.Arguments(decode(t, `{"databases": [], "clients": [], "backup": {"repo": "s3", "cipher_pass": "C"}}`))
	if e, ok := errors.AsType[*apperr.Error](err); !ok || len(e.Details) != 1 || e.Details[0].Location != "body.extra_vars.backup.s3" {
		t.Errorf("an s3 repository without s3 = %v", err)
	}
	_, err = b.Arguments(decode(t, `{"databases": [], "clients": [], "backup": {"repo": "posix", "cipher_pass": "C", "s3": {}}}`))
	if e, ok := errors.AsType[*apperr.Error](err); !ok || len(e.Details) != 1 ||
		e.Details[0].Message != "applies only when repo is s3" {
		t.Errorf("a posix repository with s3 = %v", err)
	}
}

// A run of postgres-server targets one server, a database server, whose
// worker, when it's connected, has no Docker.
func TestPostgresServerTargets(t *testing.T) {
	targets := []servers.Target{
		{ID: "s1", Name: "vm-1", ClusterRole: servers.ClusterRoleManager},
		{ID: "s7", Name: "pg-1", ClusterRole: servers.ClusterRoleDatabase},
	}
	worker := builtins.ServerWorker{}
	b := builtins.PostgresServer(builtins.ClusterConfig{
		Worker: func(context.Context, string, string) (builtins.ServerWorker, error) { return worker, nil },
	})
	prepare := func(ids ...string) error {
		_, err := b.Prepare(t.Context(), builtins.Input{ProjectID: "p", Targets: targets, ServerIDs: ids})
		return err
	}
	for _, tt := range []struct {
		name   string
		ids    []string
		worker builtins.ServerWorker
		code   string
	}{
		{"two servers", []string{"s1", "s7"}, builtins.ServerWorker{}, builtins.CodeOneServer},
		{"a manager", []string{"s1"}, builtins.ServerWorker{}, builtins.CodeDatabaseServerRequired},
		{"Docker", []string{"s7"}, builtins.ServerWorker{Registered: true, Connected: true, Docker: "ready"}, builtins.CodeServerHasDocker},
		{"Docker that the worker can't use", []string{"s7"},
			builtins.ServerWorker{Registered: true, Connected: true, Docker: "unreachable"}, builtins.CodeServerHasDocker},
		{"no Docker", []string{"s7"}, builtins.ServerWorker{Registered: true, Connected: true, Docker: "absent"}, ""},
		{"no worker", []string{"s7"}, builtins.ServerWorker{}, ""},
	} {
		worker = tt.worker
		err := prepare(tt.ids...)
		if tt.code == "" {
			if err != nil {
				t.Errorf("%s = %v", tt.name, err)
			}
			continue
		}
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != tt.code || e.Kind != apperr.Validation {
			t.Errorf("%s = %v, want %s", tt.name, err, tt.code)
		}
	}
}

// The playbook's check of Docker counts Docker's own chains, DOCKER and
// DOCKER-*, and its table docker-bridges, netavark's and CNI's, and not the
// rules of Docker's embedded DNS, DOCKER_OUTPUT, DOCKER_POSTROUTING or the
// table docker-dns, which a server that is itself a container on a Docker
// network has. The check runs with iptables, nft and systemctl stubbed.
func TestPostgresServerDockerCheck(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(postgresServer(t).Content), &plays); err != nil {
		t.Fatal(err)
	}
	var check string
	tasks, _ := plays[0]["tasks"].([]any)
	for _, task := range tasks {
		if m, _ := task.(map[string]any); m["name"] == "Read whether Docker, or another container runtime, is there" {
			check, _ = m["ansible.builtin.shell"].(string)
		}
	}
	if check == "" {
		t.Fatal("postgres-server has no task that reads whether Docker is there")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"iptables":  "#!/bin/sh\nif [ \"$1\" = -t ]; then cat \"$STUBS/nat\"; else cat \"$STUBS/filter\"; fi\n",
		"nft":       "#!/bin/sh\ncat \"$STUBS/tables\"\n",
		"systemctl": "#!/bin/sh\nexit 3\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil { //nolint:gosec // G306: the test's own stubs, which it runs.
			t.Fatal(err)
		}
	}
	const dns = "Chain DOCKER_OUTPUT (1 references)\ntarget prot opt source destination\n" +
		"DNAT tcp -- 0.0.0.0/0 127.0.0.11 tcp dpt:53 to:127.0.0.11:40731\n\nChain DOCKER_POSTROUTING (1 references)\n"
	for _, tt := range []struct {
		name, filter, nat, tables, want string
	}{
		{"a container on a Docker network, with k3s's kube-proxy", "Chain INPUT (policy ACCEPT)\nChain KUBE-FIREWALL (2 references)\n",
			"Chain OUTPUT (policy ACCEPT)\n" + dns, "table ip docker-dns\ntable ip filter\n", ""},
		{"Docker", "Chain INPUT (policy ACCEPT)\nChain DOCKER (1 references)\nChain DOCKER-FORWARD (1 references)\n" +
			"Chain DOCKER-ISOLATION-STAGE-1 (1 references)\nChain DOCKER-USER (1 references)\n",
			"Chain DOCKER (2 references)\n" + dns, "table ip docker-bridges\ntable ip6 docker-bridges\n",
			"iptables:DOCKER DOCKER-FORWARD DOCKER-ISOLATION-STAGE-1 DOCKER-USER " +
				"nftables:table ip docker-bridges table ip6 docker-bridges"},
		{"podman and k3s", "Chain NETAVARK_FORWARD (1 references)\n", "Chain CNI-HOSTPORT-DNAT (2 references)\n",
			"table inet netavark\n", "iptables:CNI-HOSTPORT-DNAT NETAVARK_FORWARD nftables:table inet netavark"},
	} {
		for name, content := range map[string]string{"filter": tt.filter, "nat": tt.nat, "tables": tt.tables} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(sh, "-c", check) //nolint:gosec,noctx // G204: the system's sh, with the playbook's check.
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "STUBS=" + dir, "LC_ALL=C"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: the check = %v", tt.name, err)
		}
		// What the machine that runs the test has itself is left out.
		got := slices.DeleteFunc(strings.Fields(string(out)), func(f string) bool {
			return f == "dockerd" || f == "/usr/bin/dockerd" || f == "/snap/bin/docker"
		})
		if strings.Join(got, " ") != tt.want {
			t.Errorf("%s: the check found %q, want %q", tt.name, strings.Join(got, " "), tt.want)
		}
	}
}

// secretPaths returns the paths of the parameters of the type secret, below
// prefix, such as backup.s3.key, and databases[].password, and of the
// objects and the lists that hold them, their parents.
func secretPaths(params []builtins.Parameter, prefix string) (leaves, parents []string) {
	for _, p := range params {
		path := prefix + p.Name
		var l, ps []string
		switch {
		case p.Type == builtins.TypeSecret:
			l = []string{path}
		case p.Type == builtins.TypeObject:
			l, ps = secretPaths(p.Fields, path+".")
		case p.Items != nil && p.Items.Type == builtins.TypeObject:
			l, ps = secretPaths(p.Items.Fields, path+"[].")
		}
		if len(l) > 0 && p.Type != builtins.TypeSecret {
			ps = append(ps, path)
		}
		leaves, parents = append(leaves, l...), append(parents, ps...)
	}
	return leaves, parents
}

// jinjaExpr matches what Jinja evaluates in a string: {{ … }} and {% … %}.
var jinjaExpr = regexp.MustCompile(`\{\{(.*?)\}\}|\{%(.*?)%\}`)

// expressions returns what Jinja evaluates in a task: the templates of its
// strings, and its conditions, which are expressions as they are, but for
// its name.
func expressions(v any, key string, out *[]string) {
	switch x := v.(type) {
	case string:
		if key == "name" {
			return
		}
		if key == "when" || key == "that" || key == "changed_when" || key == "failed_when" || key == "until" {
			*out = append(*out, x)
			return
		}
		for _, m := range jinjaExpr.FindAllStringSubmatch(x, -1) {
			*out = append(*out, m[1]+m[2])
		}
	case []any:
		for _, e := range x {
			expressions(e, key, out)
		}
	case map[string]any:
		for k, e := range x {
			expressions(e, k, out)
		}
	}
}

// Every task of postgres-server that uses a secret, which the parameters of
// the type secret say, or an object or a list that holds one, whole, hides
// what it does: no_log, or an assert that's quiet, whose message names no
// secret. The playbook names the backup bk too, and a database of the list
// item or db. And it uses ansible.builtin alone.
func TestPostgresServerPlaybook(t *testing.T) {
	b := postgresServer(t)
	if strings.Contains(b.Content, "community.") || strings.Contains(b.Content, "ansible.posix.") {
		t.Error("postgres-server uses a collection's module")
	}
	leaves, parents := secretPaths(b.Parameters, "")
	slices.Sort(leaves)
	if want := []string{"backup.cipher_pass", "backup.s3.key", "backup.s3.key_secret", "databases[].password"}; !slices.Equal(leaves, want) {
		t.Fatalf("the secrets are %v, want %v", leaves, want)
	}
	// How the playbook names each parameter's root.
	names := map[string]string{"backup": `(bk|backup)`, "databases[]": `(item|db)`, "databases": `databases`}
	pattern := func(path string, whole bool) *regexp.Regexp {
		root, rest, _ := strings.Cut(path, ".")
		if strings.HasPrefix(path, "databases[]") {
			root, rest = "databases[]", strings.TrimPrefix(strings.TrimPrefix(path, "databases[]"), ".")
		}
		re := `\b` + names[root]
		if rest != "" {
			re += `\.` + regexp.QuoteMeta(rest)
		}
		if whole {
			// Used whole: not a field of it, nor one of the projections that
			// leave its secrets out, nor a loop over it.
			return regexp.MustCompile(re + `(\s*$|\s*[^\s.\[\w|]|\s*\|\s*(to_json|to_yaml|string|list|join|first|last|items|dict2items))`)
		}
		return regexp.MustCompile(re + `([^\w]|$)`)
	}
	var secretRes, wholeRes []*regexp.Regexp
	for _, l := range leaves {
		secretRes = append(secretRes, pattern(l, false))
	}
	for _, p := range parents {
		wholeRes = append(wholeRes, pattern(p, true))
	}
	// A template's loop's header binds its variable, item or db, whose
	// fields are checked where they're used.
	loopHeader := regexp.MustCompile(`^\s*for \w+ in \w+\s*$`)
	uses := func(exprs []string) string {
		for _, e := range exprs {
			if loopHeader.MatchString(e) {
				continue
			}
			for _, re := range append(slices.Clone(secretRes), wholeRes...) {
				if re.MatchString(e) {
					return e
				}
			}
		}
		return ""
	}
	var walk func(list []any)
	checked := 0
	walk = func(list []any) {
		for _, task := range list {
			m, _ := task.(map[string]any)
			for _, k := range []string{"block", "rescue", "always"} {
				if sub, ok := m[k].([]any); ok {
					walk(sub)
				}
			}
			if _, ok := m["block"]; ok {
				continue
			}
			var exprs []string
			expressions(m, "", &exprs)
			used := uses(exprs)
			if used == "" || m["no_log"] == true {
				continue
			}
			checked++
			// A loop over an object or a list that holds a secret prints
			// each item whole when a task of it fails, an assert's too,
			// whatever its label.
			var loop []string
			expressions(m["loop"], "loop", &loop)
			if l := uses(loop); l != "" {
				t.Errorf("the task %q loops over %q, which holds a secret, without no_log", m["name"], l)
				continue
			}
			assert, _ := m["ansible.builtin.assert"].(map[string]any)
			var msg []string
			if assert != nil {
				expressions(assert["fail_msg"], "fail_msg", &msg)
				if label, ok := m["loop_control"].(map[string]any); ok {
					expressions(label, "label", &msg)
				} else if m["loop"] != nil {
					msg = append(msg, "item")
				}
			}
			if assert == nil || assert["quiet"] != true || uses(msg) != "" {
				t.Errorf("the task %q uses a secret, %q, without no_log, and isn't a quiet assert that names none", m["name"], used)
			}
		}
	}
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(b.Content), &plays); err != nil {
		t.Fatal(err)
	}
	for _, play := range plays {
		list, _ := play["tasks"].([]any)
		walk(list)
	}
	if checked < 2 {
		t.Errorf("%d quiet asserts use secrets, want the checks of the secrets, at least 2", checked)
	}
}
