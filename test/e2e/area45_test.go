//go:build e2e

package e2e

import (
	"context"
	"strings"
	"testing"
	"time"
)

// shExit runs a command in a service of the environment, with stdin, and
// returns its output and its exit code, whatever it is.
func (s *suite) shExit(t *testing.T, service string, stdin []byte, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, errOut, code, err := s.compose(ctx, stdin, append([]string{"exec", "-T", service}, args...)...)
	if err != nil {
		t.Fatalf("%s: %s: %v", service, strings.Join(args, " "), err)
	}
	return out, errOut, code
}

// pgParams are postgres-server's parameters of area 45, as a project keeps
// them in a file: the client's address, and the secrets by their
// variables' names, one as a reference to mylab_vars.
const pgParams = `databases:
  - name: app
    password: PG_APP_PASSWORD
    max_db_connections: 5
clients:
  - name: client
    address: %CLIENT%
tls_names:
  - vm-7.e2e.test
backup:
  repo: posix
  cipher_pass: "{{ mylab_vars.PG_CIPHER }}"
  retention_days: 7
`

// areaPostgresServer: the built-in postgres-server (RUN-11) on vm-7, a
// database server without Docker, in a database project of its own (P44): its typed
// parameters, refused before any run when they're wrong, a dry run on the
// new server, the run, and a second one that changes nothing; PgBouncer's
// TLS, which a client verifies, and which refuses a connection without TLS,
// or from an address that isn't a client; a posix backup; and no secret's
// value in the run's record or its output.
func areaPostgresServer(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	pg := []string{"--project", "e2e-pg"}
	as := func(u *user, want int, args ...string) result {
		t.Helper()
		return s.lab2(t, u, want, append(args, pg...)...)
	}

	s.trustSuiteCA(t, 7)
	p := s.labObj(t, admin, "project", "create", "e2e-pg", "--cluster-type", "database",
		"--description", "The end-to-end suite's PostgreSQL server")
	s.setID("project", "e2e-pg", p.str("id"))
	key := s.labObj(t, admin, append([]string{"ssh-key", "create", "e2e-pg", "--generate"}, pg...)...).str("public_key")
	s.authorize(t, 7, key)
	s.labObj(t, admin, append([]string{"server", "create", "vm-7", "--address", s.vmAddress(t, 7), "--ssh-user", "root",
		"--ssh-key", "e2e-pg", "--cluster-role", "database", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 7)}, pg...)...)
	for name, role := range map[*user]string{operator: "operator", viewer: "viewer"} {
		s.lab(t, admin, append([]string{"member", "set", name.Email, "--role", role}, pg...)...)
	}
	mustContain(t, "worker-install's output on vm-7", as(admin, 0, "run", "worker-install", "--builtin", "--follow").stdout,
		"vm-7: connected, worker "+s.cfg.version)

	// Its parameters, with their types.
	b := s.labObj(t, admin, "builtin-playbook", "get", "postgres-server")
	ps := toObjs(b.get("parameters"))
	mustEqual(t, "postgres-server's databases", find(ps, "name", "databases").str("type"), "list")
	mustEqual(t, "postgres-server's backup's repo", find(toObjs(find(ps, "name", "backup").get("fields")), "name", "repo").str("type"), "enum")
	mustContain(t, "builtin-playbook get postgres-server", s.lab(t, admin, "builtin-playbook", "get", "postgres-server"),
		"    password: a secret variable's name, required, a value of printable ASCII without spaces.")

	// The secrets, as variables.
	password, cipher := newSecret(t), newSecret(t)
	s.secret("PG_APP_PASSWORD's value", password)
	s.secret("PG_CIPHER's value", cipher)
	for name, value := range map[string]string{"PG_APP_PASSWORD": password, "PG_CIPHER": cipher} {
		s.run(t, call{user: admin, args: append([]string{"variable", "create", name, "--secret", "--value-file", "-"}, pg...),
			stdin: []byte(value + "\n")})
	}
	s.run(t, call{user: admin, args: append([]string{"variable", "create", "PG_PLAIN", "--value-file", "-"}, pg...),
		stdin: []byte("not a secret\n")})

	client := strings.Fields(s.sh(t, "client", "hostname", "-i"))[0]
	params := strings.ReplaceAll(pgParams, "%CLIENT%", client)
	run := func(u *user, want int, code, vars string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: u, want: want, code: code, stdin: []byte(vars),
			args: append(append([]string{"run", "postgres-server", "--builtin", "--server", "vm-7", "--extra-vars-file", "-"}, args...), pg...)})
	}

	// Refused before any run: a parameter of another type, a field that
	// isn't one, a reference to a variable that doesn't exist or isn't
	// secret, and the viewer, who may not run playbooks.
	res := run(admin, 3, "validation_failed", "databases: app\nclients: []\nbackup: {repo: none}\n")
	mustContain(t, "a parameter of another type", res.stderr, "extra_vars.databases: isn't a list")
	res = run(admin, 3, "unknown_parameter", strings.Replace(params, "    max_db_connections: 5", "    max_db_connections: 5\n    owner: root", 1))
	mustContain(t, "an unknown field", res.stderr, "extra_vars.databases[0].owner: isn't a field of databases[0]")
	res = run(admin, 3, "secret_reference_invalid", strings.Replace(params, "PG_APP_PASSWORD", "PG_MISSING", 1))
	mustContain(t, "a missing variable", res.stderr, "names PG_MISSING, which neither the project nor the platform has")
	res = run(admin, 3, "secret_reference_invalid", strings.Replace(params, "PG_APP_PASSWORD", "PG_PLAIN", 1))
	mustContain(t, "a variable that isn't secret", res.stderr, "names PG_PLAIN, which isn't secret")
	// A secret that goes into a file of settings is one line: a line break
	// would add a line to pgBackRest's file.
	lines := newSecret(t) + "\nrepo2-type=s3"
	s.secret("PG_CIPHER_LINES's value", lines)
	s.run(t, call{user: admin, args: append([]string{"variable", "create", "PG_CIPHER_LINES", "--secret", "--value-file", "-"}, pg...),
		stdin: []byte(lines + "\n")})
	res = run(admin, 3, "validation_failed", strings.Replace(params, "PG_CIPHER", "PG_CIPHER_LINES", 1))
	mustContain(t, "a secret of two lines", res.stderr, "names PG_CIPHER_LINES, whose value isn't one line, without a control character")
	if strings.Contains(res.stderr, "repo2-type") {
		t.Error("the refusal says the secret's value")
	}
	run(viewer, 3, "permission_denied", params)
	// It runs on a database server: e2e's manager isn't one.
	res = s.run(t, call{user: admin, want: 3, code: "database_server_required",
		stdin: []byte("databases: []\nclients: []\nbackup: {repo: none}\n"),
		args:  []string{"run", "postgres-server", "--builtin", "--server", "vm-1", "--extra-vars-file", "-", "--project", "e2e"}})
	mustContain(t, "postgres-server on vm-1", res.stderr, "vm-1 isn't a database server")
	if runs := s.labObj(t, admin, append([]string{"playbook-run", "list"}, pg...)...).items(); len(runs) != 1 {
		t.Fatalf("e2e-pg's runs are %v, want worker-install's alone", runs)
	}

	// A dry run on the new server works to the end; the run; and a second
	// run that changes nothing.
	res = run(operator, 0, "", params, "--check", "--follow")
	mustContain(t, "postgres-server's dry run", res.stdout, "PLAY RECAP", "A dry run: nothing was read.")
	res = run(operator, 0, "", params, "--follow")
	mustContain(t, "postgres-server's run", res.stdout, "PgBouncer on "+s.vmAddress(t, 7)+":6432", "Verification: OK",
		"-----BEGIN CERTIFICATE-----", "Databases: app.", "Backups: pgBackRest, posix, kept 7 days.")
	m := runStarted.FindStringSubmatch(res.stderr)
	if m == nil {
		t.Fatalf("labctl run named no run: %s", res.stderr)
	}
	res = run(operator, 0, "", params, "--follow")
	if !recapUnchanged("vm-7").MatchString(res.stdout) {
		t.Errorf("postgres-server's second run changed something:\n%s", res.stdout)
	}

	// No secret's value in the run's record, nor in its output.
	record := s.lab(t, operator, append([]string{"playbook-run", "get", m[1], "-o", "json"}, pg...)...)
	output := s.lab(t, operator, append([]string{"playbook-run", "output", m[1]}, pg...)...)
	for _, v := range []string{password, cipher} {
		if strings.Contains(record+output, v) {
			t.Error("the run's record or its output has a secret's value")
		}
	}
	mustContain(t, "the run's variables", record, `"PG_APP_PASSWORD"`, `"PG_CIPHER"`)

	// The client verifies PgBouncer's certificate against the CA that the
	// run made, and signs in as the database's owner; without TLS, it's
	// refused; and vm-1, which isn't a client, doesn't reach the port.
	ca := s.vm(t, 7, "cat", "/etc/pgbouncer/tls/ca.crt")
	s.shIn(t, "client", []byte(ca), "sh", "-c", "cat > /tmp/e2e-pg-ca.crt")
	dsn := "host=" + s.vmAddress(t, 7) + " port=6432 dbname=app user=app connect_timeout=10"
	psql := func(dsn string) (string, string, int) {
		return s.shExit(t, "client", []byte(password+"\n"), "sh", "-c",
			`read -r PGPASSWORD && export PGPASSWORD && psql "$0" -XAtc 'SELECT current_user'`, dsn)
	}
	out, errOut, code := psql(dsn + " sslmode=verify-full sslrootcert=/tmp/e2e-pg-ca.crt")
	if code != 0 || strings.TrimSpace(out) != "app" {
		t.Errorf("psql with verify-full: exit %d: %s%s", code, out, errOut)
	}
	if _, errOut, code := psql(dsn + " sslmode=disable"); code == 0 || !strings.Contains(errOut, "SSL required") {
		t.Errorf("psql without TLS: exit %d: %s", code, errOut)
	}
	if _, _, code := s.shExit(t, "vm-1", nil, "timeout", "5", "bash", "-c", "</dev/tcp/"+s.vmAddress(t, 7)+"/6432"); code == 0 {
		t.Error("vm-1, which isn't a client, reaches PgBouncer's port")
	}

	// The posix repository has a full backup, as pgBackRest says.
	info := s.vm(t, 7, "runuser", "-u", "postgres", "--", "pgbackrest", "--stanza=main", "info")
	mustContain(t, "pgbackrest info", info, "status: ok", "full backup:")

	as(admin, 0, "server", "delete", "vm-7")
	as(admin, 0, "project", "delete", "e2e-pg", "--confirm", "e2e-pg")
}
