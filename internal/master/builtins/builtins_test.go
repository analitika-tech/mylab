package builtins_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The master's built-ins load, each passes the validation of playbooks
// (RES-05), and swarm-cluster is one of them.
func TestDefault(t *testing.T) {
	r := builtins.Default()
	list := r.List()
	if len(list) == 0 {
		t.Fatal("the master has no built-in")
	}
	for _, b := range list {
		if res := playbooks.Validate(b.Content); !res.Valid() {
			t.Errorf("%s doesn't pass the validation: %+v", b.Key, res.Errors)
		}
		if len(b.ContentHash) != 64 || b.Name == "" || b.Description == "" {
			t.Errorf("%s is incomplete: %+v", b.Key, b)
		}
	}
	sc, err := r.Get("swarm-cluster")
	if err != nil || sc.ClusterType != "swarm" || len(sc.Parameters) != 2 || sc.Parameters[0].Name != "install_docker" ||
		sc.Parameters[0].Default != true || sc.Parameters[1].Name != "reset_failed_joins" || sc.Parameters[1].Default != false ||
		sc.Parameters[1].Type != builtins.TypeBool || sc.Parameters[1].Description == "" || len(sc.ExtraPermissions) != 0 {
		t.Errorf("swarm-cluster is %+v, %v", sc, err)
	}
	if _, err := r.Get("nope"); !errors.Is(err, builtins.ErrNotFound) {
		t.Errorf("Get of an unknown key = %v, want ErrNotFound", err)
	}
}

// Every task of swarm-cluster that handles a join token hides what it
// does from the output, so that no token reaches it.
func TestSwarmClusterHidesTokens(t *testing.T) {
	sc, err := builtins.Default().Get("swarm-cluster")
	if err != nil {
		t.Fatal(err)
	}
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(sc.Content), &plays); err != nil {
		t.Fatal(err)
	}
	var found int
	for _, play := range plays {
		tasks, _ := play["tasks"].([]any)
		for _, task := range tasks {
			m, _ := task.(map[string]any)
			raw, _ := json.Marshal(m)
			if strings.Contains(string(raw), "join-token") || strings.Contains(string(raw), "join_tokens") {
				found++
				if m["no_log"] != true {
					t.Errorf("the task %q handles a join token, without no_log: true", m["name"])
				}
			}
		}
	}
	if found != 2 {
		t.Errorf("%d tasks handle join tokens, want 2: reading them, and joining", found)
	}

	// The network check comes before the swarm changes, and the failure of
	// a join says Docker's error without the token (RUN-06).
	var names []string
	var joinFailed map[string]any
	for _, play := range plays {
		names = append(names, fmt.Sprint(play["name"]))
		tasks, _ := play["tasks"].([]any)
		for _, task := range tasks {
			if m, _ := task.(map[string]any); m["name"] == "Say why the join failed" {
				joinFailed = m
			}
		}
	}
	if want := []string{"Prepare the hosts", "Check the swarm", "Check the network", "Form the swarm",
		"Give the workers Docker"}; !slices.Equal(names, want) {
		t.Errorf("the plays are %q, want %q", names, want)
	}
	raw, _ := json.Marshal(joinFailed)
	if !strings.Contains(string(raw), `regex_replace('SWMTKN-[A-Za-z0-9-]+', '[token]')`) || joinFailed["no_log"] != nil ||
		strings.Contains(string(raw), "join_tokens") {
		t.Errorf("the task that says why a join failed is %s", raw)
	}
}

// files is a file system of playbooks for New.
var files = fstest.MapFS{
	"ping.yml":  {Data: []byte("- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n")},
	"local.yml": {Data: []byte("- hosts: localhost\n  tasks: []\n")},
}

// New refuses a built-in that isn't well formed.
func TestNewRefuses(t *testing.T) {
	ok := builtins.Builtin{Key: "ping", File: "ping.yml"}
	for _, tt := range []struct {
		name string
		defs []builtins.Builtin
	}{
		{"a key with capitals", []builtins.Builtin{{Key: "Ping", File: "ping.yml"}}},
		{"a key that's taken", []builtins.Builtin{ok, ok}},
		{"a missing file", []builtins.Builtin{{Key: "gone", File: "gone.yml"}}},
		{"a playbook that the validation refuses", []builtins.Builtin{{Key: "local", File: "local.yml"}}},
		{"a parameter's invalid name", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "Bad-Name", Type: builtins.TypeBool, Default: true}}}}},
		{"a default of another type", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "n", Type: builtins.TypeInt, Default: "3"}}}}},
		{"an unknown type", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "n", Type: "float", Default: 1.5}}}}},
		{"a platform permission", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			ExtraPermissions: []rbac.Permission{rbac.UsersManage}}}},
		{"an enum without values", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "e", Type: builtins.TypeEnum, Default: "a"}}}}},
		{"a default that isn't one of the values", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "e", Type: builtins.TypeEnum, Values: []string{"a"}, Default: "b"}}}}},
		{"an object without fields", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "o", Type: builtins.TypeObject}}}}},
		{"a list without items", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "l", Type: builtins.TypeList, Default: []any{}}}}}},
		{"a list's item with a name", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "l", Type: builtins.TypeList, Items: &builtins.Parameter{Name: "x", Type: builtins.TypeInt}}}}}},
		{"a secret with a default", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "s", Type: builtins.TypeSecret, Default: "DB_PASSWORD"}}}}},
		{"an optional parameter with a default", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "s", Type: builtins.TypeString, Optional: true, Default: "x"}}}}},
		{"a pattern without anchors", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "s", Type: builtins.TypeString, Pattern: "[a-z]+", Optional: true}}}}},
		{"an unknown format", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "s", Type: builtins.TypeString, Format: "email", Optional: true}}}}},
		{"a condition on a field that isn't an enum before it", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "o", Type: builtins.TypeObject, Fields: []builtins.Parameter{
				{Name: "path", Type: builtins.TypeString, Optional: true, When: &builtins.When{Field: "repo", Values: []string{"posix"}}},
				{Name: "repo", Type: builtins.TypeEnum, Values: []string{"posix"}},
			}}}}}},
		{"a field twice", []builtins.Builtin{{Key: "ping", File: "ping.yml",
			Parameters: []builtins.Parameter{{Name: "o", Type: builtins.TypeObject, Fields: []builtins.Parameter{
				{Name: "a", Type: builtins.TypeBool, Default: true}, {Name: "a", Type: builtins.TypeBool, Default: true},
			}}}}}},
	} {
		if _, err := builtins.New(files, tt.defs...); err == nil {
			t.Errorf("New with %s succeeded", tt.name)
		}
	}
	r, err := builtins.New(files, builtins.Builtin{Key: "ping", File: "ping.yml",
		ExtraPermissions: []rbac.Permission{rbac.JoinTokensManage}})
	if err != nil || len(r.List()) != 1 || r.List()[0].Content == "" {
		t.Errorf("New with a valid built-in = %v", err)
	}
}

// decode decodes JSON as a run's extra vars are: with json.Number.
func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A run's extra vars are the built-in's parameters, of their types, and
// the others have their defaults.
func TestArguments(t *testing.T) {
	decode := func(s string) map[string]any { return decode(t, s) }
	b := builtins.Builtin{Key: "demo", Parameters: []builtins.Parameter{
		{Name: "install", Type: builtins.TypeBool, Default: true},
		{Name: "channel", Type: builtins.TypeString, Default: "stable"},
		{Name: "retries", Type: builtins.TypeInt, Default: 3},
	}}
	args, err := b.Arguments(nil)
	if want := map[string]any{"install": true, "channel": "stable", "retries": 3}; err != nil || !reflect.DeepEqual(args.Values, want) {
		t.Errorf("the defaults are %v, %v; want %v", args, err, want)
	}
	args, err = b.Arguments(decode(`{"install": false, "retries": 5}`))
	if want := map[string]any{"install": false, "channel": "stable", "retries": 5}; err != nil || !reflect.DeepEqual(args.Values, want) {
		t.Errorf("the arguments are %v, %v; want %v", args, err, want)
	}
	_, err = b.Arguments(decode(`{"install": "yes", "other": 1, "odd key": 2, "retries": 1.5}`))
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != builtins.CodeUnknownParameter || len(e.Details) != 2 ||
		e.Details[0].Location != `body.extra_vars["odd key"]` || e.Details[1].Location != "body.extra_vars.other" {
		t.Errorf("unknown parameters = %v, want unknown_parameter about odd key and other", err)
	}
	_, err = b.Arguments(decode(`{"install": "yes", "retries": 1.5}`))
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != "validation_failed" || len(e.Details) != 2 ||
		e.Details[0].Message != "isn't a boolean" || e.Details[1].Message != "isn't an integer" {
		t.Errorf("parameters of other types = %v", err)
	}
}

// tasks returns every task of the playbook, those of blocks included.
func tasks(t *testing.T, content string) []map[string]any {
	t.Helper()
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(content), &plays); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	var walk func(list []any)
	walk = func(list []any) {
		for _, task := range list {
			m, _ := task.(map[string]any)
			if block, ok := m["block"].([]any); ok {
				walk(block)
				rescue, _ := m["rescue"].([]any)
				walk(rescue)
				continue
			}
			out = append(out, m)
		}
	}
	for _, play := range plays {
		list, _ := play["tasks"].([]any)
		walk(list)
	}
	return out
}

// worker-install's tasks that use the join token hide what they do: the
// checksum's request, the download and the registration.
func TestWorkerInstallHidesToken(t *testing.T) {
	wi, err := builtins.Default().Get(builtins.WorkerInstallKey)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, task := range tasks(t, wi.Content) {
		raw, _ := json.Marshal(task)
		if strings.Contains(string(raw), "mylab_join_token") {
			found = append(found, task["name"].(string))
			if task["no_log"] != true {
				t.Errorf("the task %q uses the join token, without no_log: true", task["name"])
			}
		}
	}
	if len(found) != 3 {
		t.Errorf("the tasks %q use the join token, want 3: the checksum, the download and the registration", found)
	}
	if wi.ClusterType != "" || len(wi.ExtraPermissions) != 1 || wi.ExtraPermissions[0] != rbac.JoinTokensManage ||
		len(wi.Parameters) != 2 || wi.Parameters[0].Name != "reregister" || wi.Parameters[0].Default != false {
		t.Errorf("worker-install is %+v", wi)
	}
	// The access to Docker is a bare-metal project's alone, on by default.
	if p := wi.Parameters[1]; p.Name != builtins.ManageContainersParameter || p.Default != true ||
		!slices.Equal(p.ClusterTypes, []projects.ClusterType{projects.BareMetal}) {
		t.Errorf("worker-install's second parameter is %+v", p)
	}
	for ct, want := range map[projects.ClusterType]int{projects.BareMetal: 2, projects.Swarm: 1, projects.Kubernetes: 1, projects.Database: 1} {
		if got := wi.ForProject(ct).Parameters; len(got) != want {
			t.Errorf("a %s project's worker-install has the parameters %+v", ct, got)
		}
	}
}

// k3s-cluster's tasks that read or write the join token, or the worker's
// token, hide what they do; the one that shows a failed join's error
// replaces the token in it (K8S-02).
func TestK3sClusterHidesTokens(t *testing.T) {
	kc, err := builtins.Default().Get(builtins.K3sClusterKey)
	if err != nil {
		t.Fatal(err)
	}
	var hidden []string
	for _, task := range tasks(t, kc.Content) {
		raw, _ := json.Marshal(task)
		// Reading the join token's file, not looking for it.
		_, slurp := task["ansible.builtin.slurp"]
		handles := slurp && strings.Contains(string(raw), "/var/lib/rancher/k3s/server/token")
		for _, s := range []string{"k3s_token_file.content", "worker_token.stdout", "{.data.token}"} {
			handles = handles || strings.Contains(string(raw), s)
		}
		name, _ := task["name"].(string)
		switch {
		case !handles:
		case strings.Contains(string(raw), "'[token]'"):
			if task["no_log"] == true {
				t.Errorf("the task %q shows a failed join's error, which no_log would hide", name)
			}
		case task["no_log"] != true:
			t.Errorf("the task %q handles a token, without no_log: true", name)
		default:
			hidden = append(hidden, name)
		}
	}
	if len(hidden) != 4 {
		t.Errorf("the tasks %q hide a token, want 4: reading the join token, writing it, reading the worker's, and "+
			"its kubeconfig", hidden)
	}
	if kc.ClusterType != "kubernetes" || len(kc.Parameters) != 2 || kc.Parameters[0].Name != "k3s_version" ||
		kc.Parameters[0].Default != builtins.K3sVersion || kc.Parameters[1].Name != "rotate_worker_credentials" ||
		kc.Parameters[1].Default != false || len(kc.ExtraPermissions) != 0 {
		t.Errorf("k3s-cluster is %+v", kc)
	}
}

// The systemd unit that worker-install installs is
// packaging/systemd/mylab-worker.service, byte for byte.
func TestWorkerInstallUnit(t *testing.T) {
	want, err := os.ReadFile("../../../packaging/systemd/mylab-worker.service")
	if err != nil {
		t.Fatal(err)
	}
	wi, _ := builtins.Default().Get(builtins.WorkerInstallKey)
	var got string
	for _, task := range tasks(t, wi.Content) {
		if c, ok := task["ansible.builtin.copy"].(map[string]any); ok && c["dest"] == "/etc/systemd/system/mylab-worker.service" {
			got, _ = c["content"].(string)
		}
	}
	if got != string(want) {
		t.Errorf("the unit in worker-install.yml differs from packaging/systemd/mylab-worker.service:\n%s", got)
	}
}

// notLiteral is what a string that Ansible would template is refused with.
const notLiteral = "holds {{, {% or {#, or starts with #jinja2:: a parameter is taken as it is, and a secret goes in " +
	"a variable, which a secret reference names"

// typedBuiltin has parameters of every type, as postgres-server's are.
func typedBuiltin() builtins.Builtin {
	one := 1
	return builtins.Builtin{Key: "db", Parameters: []builtins.Parameter{
		{Name: "databases", Type: builtins.TypeList, MaxItems: 3, Items: &builtins.Parameter{Type: builtins.TypeObject, Fields: []builtins.Parameter{
			{Name: "name", Type: builtins.TypeString, Pattern: "^[a-z][a-z0-9_]{0,62}$"},
			{Name: "password", Type: builtins.TypeSecret},
			{Name: "max_db_connections", Type: builtins.TypeInt, Default: 10, Min: &one},
		}}},
		{Name: "clients", Type: builtins.TypeList, Default: []any{}, Items: &builtins.Parameter{Type: builtins.TypeObject,
			Fields: []builtins.Parameter{
				{Name: "name", Type: builtins.TypeString},
				{Name: "address", Type: builtins.TypeString, Format: builtins.FormatIPv4CIDR},
			}}},
		{Name: "backup", Type: builtins.TypeObject, Fields: []builtins.Parameter{
			{Name: "repo", Type: builtins.TypeEnum, Values: []string{"s3", "posix", "none"}},
			{Name: "cipher_pass", Type: builtins.TypeSecret, MinLength: 20, When: &builtins.When{Field: "repo", Values: []string{"s3", "posix"}}},
			{Name: "path", Type: builtins.TypeString, Default: "/var/lib/pgbackrest", When: &builtins.When{Field: "repo", Values: []string{"posix"}}},
		}},
		{Name: "notify", Type: builtins.TypeObject, Optional: true, Fields: []builtins.Parameter{
			{Name: "url", Type: builtins.TypeString, Format: builtins.FormatHTTPSURL},
		}},
		{Name: "listen_interface", Type: builtins.TypeString, Optional: true},
		{Name: "ssh_from", Type: builtins.TypeList, Default: []any{}, Items: &builtins.Parameter{Type: builtins.TypeString,
			Format: builtins.FormatIPv4CIDROrAny}},
		{Name: "pg_settings", Type: builtins.TypeMap, Default: map[string]any{}, KeyPattern: "^[a-z_][a-z0-9_.]*$",
			Items: &builtins.Parameter{Type: builtins.TypeString, Text: true}},
	}, Check: func(args map[string]any) []apperr.Detail {
		if args["listen_interface"] == "lo" {
			return []apperr.Detail{{Location: "body.extra_vars.listen_interface", Message: "is the loopback"}}
		}
		return nil
	}}
}

// The typed parameters: each value of its type, the defaults of objects'
// fields, an optional parameter left out, a field whose condition doesn't
// hold left out too, and secret references, by name or as references to
// mylab_vars, which all become references to mylab_vars.
func TestTypedArguments(t *testing.T) {
	if _, err := builtins.New(files, builtins.Builtin{Key: "db", File: "ping.yml", Parameters: typedBuiltin().Parameters}); err != nil {
		t.Fatalf("New with typed parameters = %v", err)
	}
	args, err := typedBuiltin().Arguments(decode(t, `{
		"databases": [{"name": "app", "password": "APP_PASSWORD"},
		              {"name": "kc", "password": "{{ mylab_vars.KC_PASSWORD }}", "max_db_connections": 20}],
		"backup": {"repo": "posix", "cipher_pass": "{{mylab_vars['CIPHER']}}"},
		"ssh_from": ["any", "10.0.0.0/24"],
		"pg_settings": {"work_mem": "16MB", "random_page_cost": 1.1, "jit": false}}`))
	if err != nil {
		t.Fatal(err)
	}
	// ref is a reference to a variable, by its name, which holds no secret.
	ref := func(name string) string { return "{{ mylab_vars." + name + " }}" }
	want := map[string]any{
		"databases": []any{
			map[string]any{"name": "app", "password": ref("APP_PASSWORD"), "max_db_connections": 10},
			map[string]any{"name": "kc", "password": ref("KC_PASSWORD"), "max_db_connections": 20},
		},
		"clients":     []any{},
		"backup":      map[string]any{"repo": "posix", "cipher_pass": ref("CIPHER"), "path": "/var/lib/pgbackrest"},
		"ssh_from":    []any{"any", "10.0.0.0/24"},
		"pg_settings": map[string]any{"work_mem": "16MB", "random_page_cost": "1.1", "jit": "false"},
	}
	if !reflect.DeepEqual(args.Values, want) {
		t.Errorf("the arguments are\n%#v\nwant\n%#v", args.Values, want)
	}
	wantRefs := []builtins.SecretRef{
		{Location: "body.extra_vars.backup.cipher_pass", Name: "CIPHER", MinLength: 20},
		{Location: "body.extra_vars.databases[0].password", Name: "APP_PASSWORD"},
		{Location: "body.extra_vars.databases[1].password", Name: "KC_PASSWORD"},
	}
	slices.SortFunc(args.Secrets, func(a, b builtins.SecretRef) int { return strings.Compare(a.Location, b.Location) })
	if !reflect.DeepEqual(args.Secrets, wantRefs) {
		t.Errorf("the secret references are %+v, want %+v", args.Secrets, wantRefs)
	}

	// With none, the backup's path doesn't apply, and isn't there.
	args, err = typedBuiltin().Arguments(decode(t, `{"databases": [], "backup": {"repo": "none"}}`))
	if b, _ := args.Values["backup"].(map[string]any); err != nil || !reflect.DeepEqual(b, map[string]any{"repo": "none"}) {
		t.Errorf("a backup of none is %v, %v", args.Values["backup"], err)
	}
}

// Each problem of typed parameters is refused at its location: a value of
// another type, a field that isn't one, a required one that's missing, one
// whose condition doesn't hold, a pattern or a format that isn't matched,
// text that Ansible would template, and what the built-in's Check finds,
// once the types hold.
func TestTypedArgumentsRefused(t *testing.T) {
	for _, tt := range []struct {
		name, vars, code string
		details          []string
	}{
		{"an unknown field", `{"databases": [{"name": "app", "password": "P", "owner": "x"}], "backup": {"repo": "none", "s3": {}}}`,
			builtins.CodeUnknownParameter, []string{"body.extra_vars.backup.s3: isn't a field of backup",
				"body.extra_vars.databases[0].owner: isn't a field of databases[0]"}},
		{"values of other types", `{"databases": {"name": "app"}, "backup": {"repo": "tape"}, "ssh_from": "any", "notify": []}`,
			"validation_failed", []string{"body.extra_vars.databases: isn't a list", "body.extra_vars.backup.repo: isn't one of s3, posix, none",
				"body.extra_vars.notify: isn't an object", "body.extra_vars.ssh_from: isn't a list"}},
		{"missing ones", `{"databases": [{"name": "app"}], "backup": {"repo": "s3"}}`,
			"validation_failed", []string{"body.extra_vars.databases[0].password: is required",
				"body.extra_vars.backup.cipher_pass: is required"}},
		{"a field whose condition doesn't hold", `{"databases": [], "backup": {"repo": "none", "path": "/srv/b"}}`,
			"validation_failed", []string{"body.extra_vars.backup.path: applies only when repo is posix"}},
		{"patterns and formats", `{"databases": [{"name": "App", "password": "lower", "max_db_connections": 0}],
			"clients": [{"name": "a", "address": "10.0.0.300"}, {"name": "b", "address": "10.0.0.1/33"}],
			"backup": {"repo": "none"}, "notify": {"url": "http://hooks.example.com"},
			"ssh_from": ["any", "fd00::1"], "pg_settings": {"Bad-Name": "1"}}`,
			"validation_failed", []string{
				"body.extra_vars.databases[0].name: doesn't match ^[a-z][a-z0-9_]{0,62}$",
				"body.extra_vars.databases[0].password: isn't a variable's name, such as DB_PASSWORD, nor {{ mylab_vars.DB_PASSWORD }}",
				"body.extra_vars.databases[0].max_db_connections: is less than 1",
				"body.extra_vars.clients[0].address: isn't an IPv4 address, or an IPv4 network with its prefix, such as 10.0.0.0/24",
				"body.extra_vars.clients[1].address: isn't an IPv4 address, or an IPv4 network with its prefix, such as 10.0.0.0/24",
				"body.extra_vars.notify.url: isn't an https:// URL",
				"body.extra_vars.ssh_from[1]: isn't an IPv4 address, an IPv4 network with its prefix, such as 10.0.0.0/24, or any",
				`body.extra_vars.pg_settings["Bad-Name"]: isn't a name that matches ^[a-z_][a-z0-9_.]*$`,
			}},
		{"templates", `{"databases": [], "backup": {"repo": "none"}, "listen_interface": "{{ lookup('pipe', 'id') }}",
			"pg_settings": {"x": "{% raw %}", "y": "#jinja2:variable_start_string:'<<'", "{#k#}": "1"}}`, "validation_failed", []string{
			"body.extra_vars.listen_interface: " + notLiteral,
			"body.extra_vars.pg_settings.x: " + notLiteral,
			"body.extra_vars.pg_settings.y: " + notLiteral,
			`body.extra_vars.pg_settings["{#k#}"]: holds {{, {% or {#, a control character, or starts with #jinja2:: a name is taken as it is`,
		}},
		{"control characters", `{"databases": [{"name": "app", "password": "A"}], "backup": {"repo": "none"},
			"listen_interface": "eth0\ttab", "pg_settings": {"a": "x\ny", "b": "z\u007f", "c\nd": "1"}}`, "validation_failed", []string{
			"body.extra_vars.listen_interface: holds a control character, such as a line break or a tab",
			"body.extra_vars.pg_settings.a: holds a control character, such as a line break or a tab",
			"body.extra_vars.pg_settings.b: holds a control character, such as a line break or a tab",
			`body.extra_vars.pg_settings["c\nd"]: holds {{, {% or {#, a control character, or starts with #jinja2:: a name is taken as it is`,
		}},
		{"too many", `{"databases": [{"name":"a","password":"A"},{"name":"b","password":"B"},{"name":"c","password":"C"},{"name":"d","password":"D"}],
			"backup": {"repo": "none"}}`, "validation_failed", []string{"body.extra_vars.databases: has more than 3 items"}},
		{"the built-in's check", `{"databases": [], "backup": {"repo": "none"}, "listen_interface": "lo"}`,
			"validation_failed", []string{"body.extra_vars.listen_interface: is the loopback"}},
	} {
		_, err := typedBuiltin().Arguments(decode(t, tt.vars))
		e, ok := errors.AsType[*apperr.Error](err)
		if !ok || e.Code != tt.code {
			t.Errorf("%s = %v, want %s", tt.name, err, tt.code)
			continue
		}
		var got []string
		for _, d := range e.Details {
			got = append(got, d.Location+": "+d.Message)
		}
		slices.Sort(got)
		want := slices.Sorted(slices.Values(tt.details))
		if !slices.Equal(got, want) {
			t.Errorf("%s: the details are\n%q\nwant\n%q", tt.name, got, want)
		}
	}
}
