package store_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/store"
)

// 00021_service_webhooks.sql rebuilds stack_deployments to change its
// checks: the deployments and their output stay as they were, the foreign
// keys are on again, and the new checks hold.
func TestServiceWebhooksMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 20); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string, args ...any) error {
		_, err := write.ExecContext(ctx, query, args...)
		return err
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
		`INSERT INTO stacks (id, project_id, name, created_at, created_by, updated_at, updated_by)
		 VALUES ('s1', 'p1', 'hello', 1, 'u1', 1, 'u1')`,
		`INSERT INTO stack_deployments (id, project_id, stack_id, action, status, trigger, timeout_seconds, created_at,
		 created_by, started_at, finished_at) VALUES ('d1', 'p1', 's1', 'remove', 'succeeded', 'api', 60, 1, 'u1', 2, 3)`,
		`INSERT INTO deployment_output (project_id, deployment_id, seq, text) VALUES ('p1', 'd1', 1, 'removed')`,
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", strings.Fields(q)[2], err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var on int
	if err := write.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
		t.Errorf("foreign_keys = %d, %v after the migration", on, err)
	}
	var action, text string
	var service sql.NullString
	if err := write.QueryRowContext(ctx, `SELECT d.action, d.service_name, o.text FROM stack_deployments AS d
		JOIN deployment_output AS o ON o.project_id = d.project_id AND o.deployment_id = d.id WHERE d.id = 'd1'`).
		Scan(&action, &service, &text); err != nil || action != "remove" || service.Valid || text != "removed" {
		t.Errorf("the deployment is %s %v %q, %v", action, service, text, err)
	}

	// A refresh names its service, and a webhook's has no creator.
	refresh := `INSERT INTO stack_deployments (id, project_id, stack_id, action, service_name, status, trigger,
		timeout_seconds, created_at, created_by) VALUES (?, 'p1', 's1', ?, ?, 'succeeded', ?, 60, 1, ?)`
	for _, c := range []struct {
		id, action string
		service    any
		trigger    string
		by         any
		ok         bool
	}{
		{"r1", "refresh", "hello_web", "webhook", nil, true},
		{"r2", "refresh", "hello_web", "api", "u1", true},
		{"r3", "refresh", nil, "api", "u1", false},
		{"r4", "remove", "hello_web", "api", "u1", false},
		{"r5", "refresh", "hello_web", "webhook", "u1", false},
		{"r6", "refresh", "hello_web", "api", nil, false},
		{"r7", "remove", nil, "webhook", nil, false},
	} {
		err := exec(strings.Replace(refresh, "'succeeded'", "'queued'", 1)+"", c.id, c.action, c.service, c.trigger, c.by)
		if c.ok != (err == nil) {
			t.Errorf("%s %s %v by %v: %v", c.action, c.trigger, c.service, c.by, err)
		}
		if err == nil {
			if err := exec(`DELETE FROM stack_deployments WHERE id = ?`, c.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The cascade of the output still works.
	if err := exec(`DELETE FROM stack_deployments WHERE id = 'd1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM deployment_output`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d chunks of output are left, %v", n, err)
	}
}

// 00022_platform_playbooks.sql adds the platform playbook to the runs: the
// runs, their output and the join tokens that name them stay as they were,
// and a run references one of the three kinds of playbooks at most.
func TestPlatformPlaybooksMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 21); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string, args ...any) error {
		_, err := write.ExecContext(ctx, query, args...)
		return err
	}
	hash := strings.Repeat("a", 64)
	const run = `INSERT INTO playbook_runs (id, project_id, playbook_id, builtin_key, playbook_name, playbook_content,
		playbook_content_hash, mode, status, server_ids, timeout_seconds, created_at, created_by, started_at, finished_at)
		VALUES (?, 'p1', ?, ?, 'P', '- hosts: all', ?, 'run', 'succeeded', '[]', 60, 1, 'u1', 2, 3)`
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`, nil},
		{`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		  VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`, nil},
		{`INSERT INTO playbooks (id, project_id, name, content, content_hash, created_at, created_by, updated_at, updated_by)
		  VALUES ('pb1', 'p1', 'P', '- hosts: all', ?, 1, 'u1', 1, 'u1')`, []any{hash}},
		{run, []any{"saved", "pb1", nil, hash}},
		{run, []any{"builtin", nil, "swarm-cluster", hash}},
		{run, []any{"deleted", nil, nil, hash}},
		{`INSERT INTO playbook_run_output (project_id, run_id, seq, text) SELECT 'p1', id, 1, 'output of ' || id FROM playbook_runs`, nil},
		{`INSERT INTO join_tokens (id, project_id, token_hash, expires_at, playbook_run_id, created_at, created_by)
		  VALUES ('t1', 'p1', ?, 9, 'builtin', 1, 'u1')`, []any{hash}},
	} {
		if err := exec(q.query, q.args...); err != nil {
			t.Fatalf("%.60s: %v", q.query, err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// read returns a line for each run: its references and its output.
	read := func() []string {
		t.Helper()
		rows, err := write.QueryContext(ctx, `SELECT concat_ws(' ', r.id, coalesce(r.playbook_id, '-'),
			coalesce(r.platform_playbook_id, '-'), coalesce(r.builtin_key, '-'), o.text)
			FROM playbook_runs AS r LEFT JOIN playbook_run_output AS o ON o.project_id = r.project_id AND o.run_id = r.id
			ORDER BY r.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return lines
	}
	old := []string{
		"builtin - - swarm-cluster output of builtin", "deleted - - - output of deleted", "saved pb1 - - output of saved",
	}
	if got := read(); !slices.Equal(got, old) {
		t.Errorf("the runs are %q after the migration, want %q", got, old)
	}
	var runID string
	if err := write.QueryRowContext(ctx, `SELECT playbook_run_id FROM join_tokens`).Scan(&runID); err != nil || runID != "builtin" {
		t.Errorf("the join token's run is %q, %v after the migration", runID, err)
	}

	// A run references at most one playbook, of any kind, which exists.
	err = exec(`INSERT INTO platform_playbooks (id, name, content, content_hash, created_at, created_by, updated_at, updated_by)
		VALUES ('pp1', 'P', '- hosts: localhost', ?, 1, 'u1', 1, 'u1')`, hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		playbook, platform, builtin any
		ok                          bool
	}{
		{nil, "pp1", nil, true},
		{"pb1", nil, nil, true},
		{nil, nil, "swarm-cluster", true},
		{"pb1", "pp1", nil, false},
		{nil, "pp1", "swarm-cluster", false},
		{"pb1", nil, "swarm-cluster", false},
		{"pb1", "pp1", "swarm-cluster", false},
		{nil, "pp2", nil, false},
	} {
		err := exec(`UPDATE playbook_runs SET playbook_id = ?, platform_playbook_id = ?, builtin_key = ? WHERE id = 'deleted'`,
			c.playbook, c.platform, c.builtin)
		if c.ok != (err == nil) {
			t.Errorf("a run of %v, %v and %v: %v", c.playbook, c.platform, c.builtin, err)
		}
	}

	// Deleting a platform playbook clears its runs' reference, and keeps
	// the runs, with their output.
	for _, q := range []string{
		`UPDATE playbook_runs SET playbook_id = NULL, platform_playbook_id = 'pp1', builtin_key = NULL WHERE id = 'deleted'`,
		`DELETE FROM platform_playbooks WHERE id = 'pp1'`,
	} {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); !slices.Equal(got, old) {
		t.Errorf("the runs are %q once the platform playbook is deleted, want %q", got, old)
	}
}

// 00023_platform_variables.sql says of every variable that a run or a
// deployment has used so far that it was the project's. Nothing else of the
// records changes.
func TestPlatformVariablesMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 22); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	const used = `[{"name":"Z","version":2,"secret":false},{"name":"A","version":1,"secret":true},{"name":"M","version":10,"secret":false}]`
	hash := strings.Repeat("a", 64)
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`, nil},
		{`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		  VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`, nil},
		{`INSERT INTO playbook_runs (id, project_id, playbook_name, playbook_content, playbook_content_hash, mode, status,
		  server_ids, variables_used, timeout_seconds, created_at, created_by, started_at, finished_at)
		  SELECT id, 'p1', 'P', '- hosts: all', ?, 'run', 'succeeded', '[]', used, 60, 1, 'u1', 2, 3
		  FROM (SELECT 'some' AS id, ? AS used UNION ALL SELECT 'none', '[]')`, []any{hash, used}},
		{`INSERT INTO stacks (id, project_id, name, created_at, created_by, updated_at, updated_by)
		  VALUES ('s1', 'p1', 'hello', 1, 'u1', 1, 'u1')`, nil},
		{`INSERT INTO stack_deployments (id, project_id, stack_id, action, status, trigger, variables_used, timeout_seconds,
		  created_at, created_by, started_at, finished_at)
		  SELECT id, 'p1', 's1', 'remove', 'succeeded', 'api', used, 60, 1, 'u1', 2, 3
		  FROM (SELECT 'some' AS id, ? AS used UNION ALL SELECT 'none', '[]')`, []any{used}},
	} {
		if _, err := write.ExecContext(ctx, q.query, q.args...); err != nil {
			t.Fatalf("%.60s: %v", q.query, err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const want = `[{"name":"Z","version":2,"secret":false,"scope":"project"},{"name":"A","version":1,"secret":true,` +
		`"scope":"project"},{"name":"M","version":10,"secret":false,"scope":"project"}]`
	for _, table := range []string{"playbook_runs", "stack_deployments"} {
		for id, want := range map[string]string{"some": want, "none": "[]"} {
			var got string
			err := write.QueryRowContext(ctx, "SELECT variables_used FROM "+table+" WHERE id = ?", id).Scan(&got)
			if err != nil || got != want {
				t.Errorf("the variables of %s in %s are %s, %v, want %s", id, table, got, err, want)
			}
		}
	}
}

// 00024_device_logins.sql rebuilds sessions to add a method and the client's
// name: the sessions stay as they were, with their tokens' hashes, live or
// revoked, and the checks and the cascade of the table hold.
func TestDeviceLoginsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 23); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string, args ...any) error {
		_, err := write.ExecContext(ctx, query, args...)
		return err
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO sessions (id, user_id, token_hash, method, created_at, last_seen_at, expires_at, revoked_at,
		 revoked_reason, ip, user_agent) VALUES
		 ('s1', 'u1', 'h1', 'password', 1, 2, 3, NULL, NULL, '192.0.2.1', 'curl'),
		 ('s2', 'u1', 'h2', 'sign_in_link', 4, 5, 6, 7, 'signed_out', NULL, NULL),
		 ('s3', 'u1', 'h3', 'invite', 8, 9, 10, NULL, NULL, '::1', NULL)`,
	} {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// read returns a line for each session: every column that it had.
	read := func() []string {
		t.Helper()
		rows, err := write.QueryContext(ctx, `SELECT concat_ws(' ', id, user_id, token_hash, method, created_at, last_seen_at,
			expires_at, coalesce(revoked_at, '-'), coalesce(revoked_reason, '-'), coalesce(ip, '-'), coalesce(user_agent, '-'))
			FROM sessions ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return lines
	}
	before := read()
	if len(before) != 3 {
		t.Fatalf("the sessions are %q before the migration", before)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if after := read(); !slices.Equal(after, before) {
		t.Errorf("the sessions are %q after the migration, want %q", after, before)
	}
	var named, indexes int
	if err := write.QueryRowContext(ctx, `SELECT (SELECT count(client_name) FROM sessions),
		(SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'sessions' AND name = 'sessions_user')`).
		Scan(&named, &indexes); err != nil || named != 0 || indexes != 1 {
		t.Errorf("%d sessions have a client's name, and %d indexes by user, %v", named, indexes, err)
	}

	// Only a device login's session has a client's name.
	for _, c := range []struct {
		id, method string
		client     any
		ok         bool
	}{
		{"n1", "device", "labctl", true},
		{"n2", "device", nil, true},
		{"n3", "password", nil, true},
		{"n4", "password", "labctl", false},
		{"n5", "token", nil, false},
	} {
		err := exec(`INSERT INTO sessions (id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at)
			VALUES (?, 'u1', ?, ?, ?, 1, 1, 1)`, c.id, c.id, c.method, c.client)
		if c.ok != (err == nil) {
			t.Errorf("a session of %s by %v: %v", c.method, c.client, err)
		}
	}
	if err := exec(`INSERT INTO sessions (id, user_id, token_hash, method, created_at, last_seen_at, expires_at)
		VALUES ('n6', 'u1', 'h1', 'password', 1, 1, 1)`); err == nil {
		t.Error("two sessions have the same token's hash")
	}
	if err := exec(`DELETE FROM users WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	if left := read(); len(left) != 0 {
		t.Errorf("the sessions %q outlive their user", left)
	}
}

// 00033_seeded_role_permissions.sql gives the seeded roles of a database
// seeded before DEP-07 and K8S-04 to K8S-06 the permissions that their
// definitions gained, each while the role still holds its Swarm
// counterpart (RBAC-08): a role that an admin trimmed keeps that choice,
// and a custom role is left alone.
func TestSeededRolePermissionsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 32); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	// The seeded roles as RBAC-01 seeded them, but an operator without
	// stacks.read and a maintainer without stacks.undeploy, which an admin
	// took away; and a custom role with every Swarm counterpart.
	viewer := []string{"project.read", "members.read", "ssh_keys.read", "servers.read", "registries.read",
		"variables.read", "playbooks.read", "playbook_runs.read", "workers.read", "stacks.read", "deployments.read",
		"monitoring.read"}
	operator := append(slices.DeleteFunc(slices.Clone(viewer), func(p string) bool { return p == "stacks.read" }),
		"logs.read", "playbook_runs.execute", "playbook_runs.cancel", "deployments.create", "deployments.cancel",
		"container_sessions.create")
	maintainer := append(slices.Clone(viewer), "members.read", "stacks.create", "stacks.update", "stacks.delete",
		"deployments.create", "deployments.cancel", "logs.read")
	maintainer = slices.Compact(slices.Sorted(slices.Values(maintainer)))
	custom := []string{"monitoring.read", "stacks.read", "stacks.create", "deployments.create"}
	roles := map[string]struct {
		kind  string
		perms []string
	}{
		"viewer": {"seeded", viewer}, "operator": {"seeded", operator}, "maintainer": {"seeded", maintainer},
		"custom": {"custom", custom},
	}
	for name, r := range roles {
		if _, err := write.ExecContext(ctx, `INSERT INTO roles (id, name, description, scope, kind, created_at, updated_at)
			VALUES (?, ?, '', 'project', ?, 1, 1)`, "r-"+name, name, r.kind); err != nil {
			t.Fatal(err)
		}
		for _, p := range r.perms {
			if _, err := write.ExecContext(ctx, `INSERT INTO role_permissions (role_id, permission) VALUES (?, ?)`,
				"r-"+name, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Up to RBAC-08's migration alone: later ones, such as ALR-01's, give
	// permissions of their own.
	if err := db.MigrateTo(ctx, 33); err != nil {
		t.Fatal(err)
	}
	added := func(role string) string {
		t.Helper()
		rows, err := write.QueryContext(ctx, `SELECT permission FROM role_permissions WHERE role_id = ? ORDER BY permission`,
			"r-"+role)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(roles[role].perms, p) {
				out = append(out, p)
			}
		}
		return strings.Join(out, " ")
	}
	for role, want := range map[string]string{
		"viewer":   "namespaces.read resources.read",
		"operator": "namespaces.read",
		"maintainer": "namespaces.manage namespaces.read resources.create resources.delete resources.read " +
			"resources.update webhooks.manage",
		"custom": "",
	} {
		if got := added(role); got != want {
			t.Errorf("the migration gave %s %q, want %q", role, got, want)
		}
	}
}

// 00034_server_execs.sql gives servers.exec to the seeded maintainer of a
// database that was seeded before, when it may still create playbooks and
// run them, and to no other role; and every project's server_exec is on.
func TestServerExecsMigration(t *testing.T) {
	for _, tt := range []struct {
		name        string
		maintainer  []string
		wantGranted bool
	}{
		{"as seeded", []string{"project.read", "playbooks.create", "playbook_runs.execute"}, true},
		{"without runs", []string{"project.read", "playbooks.create"}, false},
		{"without playbooks", []string{"project.read", "playbook_runs.execute"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := db.MigrateTo(ctx, 33); err != nil {
				t.Fatal(err)
			}
			write, _ := db.Conns()
			queries := []string{
				`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
				`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
				 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
				`INSERT INTO roles (id, name, description, scope, kind, created_at, updated_at)
				 VALUES ('r1', 'maintainer', 'M', 'project', 'seeded', 1, 1)`,
				`INSERT INTO roles (id, name, description, scope, kind, created_at, updated_at)
				 VALUES ('r2', 'deployer', 'D', 'project', 'custom', 1, 1)`,
				`INSERT INTO role_permissions (role_id, permission) VALUES ('r2', 'playbooks.create'), ('r2', 'playbook_runs.execute')`,
			}
			for _, p := range tt.maintainer {
				queries = append(queries, `INSERT INTO role_permissions (role_id, permission) VALUES ('r1', '`+p+`')`)
			}
			for _, q := range queries {
				if _, err := write.ExecContext(ctx, q); err != nil {
					t.Fatalf("%s: %v", strings.Fields(q)[2], err)
				}
			}
			if _, err := db.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			has := func(role string) bool {
				var n int
				if err := write.QueryRowContext(ctx, `SELECT count(*) FROM role_permissions WHERE role_id = ? AND permission = 'servers.exec'`,
					role).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n == 1
			}
			if has("r1") != tt.wantGranted {
				t.Errorf("the maintainer has servers.exec: %v, want %v", has("r1"), tt.wantGranted)
			}
			if has("r2") {
				t.Error("a custom role got servers.exec")
			}
			var setting string
			if err := write.QueryRowContext(ctx, `SELECT server_exec FROM projects WHERE id = 'p1'`).Scan(&setting); err != nil || setting != "on" {
				t.Errorf("the project's server_exec = %q, %v", setting, err)
			}
		})
	}
}

// 00035_alerts.sql gives alerts.read to the seeded viewer, operator and
// maintainer of a database seeded before ALR-01, each while it holds
// monitoring.read: a role that an admin trimmed of it keeps that choice,
// and a custom role is left alone.
func TestAlertsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 34); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	roles := map[string]struct{ kind, perms string }{
		"viewer":     {"seeded", "project.read monitoring.read"},
		"operator":   {"seeded", "project.read logs.read"},
		"maintainer": {"seeded", "project.read monitoring.read stacks.create"},
		"custom":     {"custom", "project.read monitoring.read"},
	}
	for name, r := range roles {
		if _, err := write.ExecContext(ctx, `INSERT INTO roles (id, name, description, scope, kind, created_at, updated_at)
			VALUES (?, ?, '', 'project', ?, 1, 1)`, "r-"+name, name, r.kind); err != nil {
			t.Fatal(err)
		}
		for _, p := range strings.Fields(r.perms) {
			if _, err := write.ExecContext(ctx, `INSERT INTO role_permissions (role_id, permission) VALUES (?, ?)`,
				"r-"+name, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.MigrateTo(ctx, 35); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]bool{"viewer": true, "operator": false, "maintainer": true, "custom": false} {
		var n int
		if err := write.QueryRowContext(ctx, `SELECT count(*) FROM role_permissions WHERE role_id = ? AND permission = 'alerts.read'`,
			"r-"+role).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != want {
			t.Errorf("after the migration, %s holds alerts.read %d times, want it %v", role, n, want)
		}
	}
}

// 00039_restarts.sql rebuilds stack_deployments for the action restart
// (DEP-12): the deployments, their workloads and their output stay as they
// were, the foreign keys are on again, and a restart names its service or
// its workload, as a refresh does, and is never a webhook's.
func TestRestartsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 38); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string, args ...any) error {
		_, err := write.ExecContext(ctx, query, args...)
		return err
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
		`INSERT INTO stacks (id, project_id, name, created_at, created_by, updated_at, updated_by)
		 VALUES ('s1', 'p1', 'hello', 1, 'u1', 1, 'u1')`,
		`INSERT INTO resources (id, project_id, name, created_at, created_by, updated_at, updated_by)
		 VALUES ('r1', 'p1', 'shop', 1, 'u1', 1, 'u1')`,
		`INSERT INTO stack_deployments (id, project_id, stack_id, action, service_name, status, trigger, timeout_seconds,
		 created_at, started_at, finished_at) VALUES ('d1', 'p1', 's1', 'refresh', 'hello_web', 'succeeded', 'webhook', 60, 1,
		 2, 3)`,
		`INSERT INTO stack_deployments (id, project_id, resource_id, action, workload_namespace, workload_kind,
		 workload_name, status, trigger, timeout_seconds, created_at, created_by, started_at, finished_at)
		 VALUES ('d2', 'p1', 'r1', 'refresh', 'shop', 'deployment', 'web', 'failed', 'cli', 60, 1, 'u1', 2, 3)`,
		`INSERT INTO deployment_output (project_id, deployment_id, seq, text) VALUES ('p1', 'd1', 1, 'refreshed')`,
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", strings.Fields(q)[2], err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var on int
	if err := write.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
		t.Errorf("foreign_keys = %d, %v after the migration", on, err)
	}
	var service, text string
	if err := write.QueryRowContext(ctx, `SELECT d.service_name, o.text FROM stack_deployments AS d
		JOIN deployment_output AS o ON o.project_id = d.project_id AND o.deployment_id = d.id WHERE d.id = 'd1'`).
		Scan(&service, &text); err != nil || service != "hello_web" || text != "refreshed" {
		t.Errorf("the stack's refresh is %q %q, %v", service, text, err)
	}
	var ns, kind, name string
	if err := write.QueryRowContext(ctx, `SELECT workload_namespace, workload_kind, workload_name FROM stack_deployments
		WHERE id = 'd2'`).Scan(&ns, &kind, &name); err != nil || ns != "shop" || kind != "deployment" || name != "web" {
		t.Errorf("the workload's refresh names %s %s %s, %v", ns, kind, name, err)
	}

	// A restart names its service or its workload, and has a user as its
	// creator.
	stack := `INSERT INTO stack_deployments (id, project_id, stack_id, action, service_name, status, trigger,
		timeout_seconds, created_at, created_by) VALUES (?, 'p1', 's1', ?, ?, 'queued', ?, 60, 1, ?)`
	resource := `INSERT INTO stack_deployments (id, project_id, resource_id, action, workload_namespace, workload_kind,
		workload_name, status, trigger, timeout_seconds, created_at, created_by)
		VALUES (?, 'p1', 'r1', ?, 'shop', 'deployment', ?, 'queued', 'api', 60, 1, 'u1')`
	for _, c := range []struct {
		query, id, action string
		target            any
		trigger           string
		by                any
		ok                bool
	}{
		{stack, "x1", "restart", "hello_web", "api", "u1", true},
		{stack, "x2", "restart", nil, "api", "u1", false},
		{stack, "x3", "restart", "hello_web", "webhook", nil, false},
		{stack, "x4", "remove", "hello_web", "api", "u1", false},
		{resource, "x5", "restart", "web", "", nil, true},
		{resource, "x6", "restart", nil, "", nil, false},
		{resource, "x7", "deploy", "web", "", nil, false},
	} {
		args := []any{c.id, c.action, c.target}
		if c.query == stack {
			args = append(args, c.trigger, c.by)
		}
		err := exec(c.query, args...)
		if c.ok != (err == nil) {
			t.Errorf("%s %s of %v by %v: %v", c.id, c.action, c.target, c.by, err)
		}
		if err == nil {
			if err := exec(`DELETE FROM stack_deployments WHERE id = ?`, c.id); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// 00041_company_docs.sql makes the bindings of the docs and of the projects
// that synced before DOC-03 read their folders again, and leaves those of
// the platform's playbooks as they were.
func TestCompanyDocsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 40); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string, args ...any) error {
		_, err := write.ExecContext(ctx, query, args...)
		return err
	}
	sha := strings.Repeat("a", 40)
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
		`INSERT INTO git_repositories (id, name, url, branch, auth, webhook_secret, poll_interval_seconds, last_commit,
		 created_at, created_by, updated_at, updated_by)
		 VALUES ('r1', 'infra', 'https://forge/infra.git', 'main', 'none', x'00', 0, '` + sha + `', 1, 'u1', 1, 'u1'),
		        ('r2', 'plays', 'https://forge/plays.git', 'main', 'none', x'00', 0, '` + sha + `', 1, 'u1', 1, 'u1')`,
		`INSERT INTO git_bindings (id, repository_id, kind, project_id, path, user_id, status, last_commit, last_synced_at,
		 created_at, updated_at)
		 VALUES ('b1', 'r1', 'platform_docs', NULL, 'docs/', 'u1', 'ok', '` + sha + `', 2, 1, 2),
		        ('b2', 'r1', 'project', 'p1', 'projects/p/', 'u1', 'ok', '` + sha + `', 2, 1, 2),
		        ('b3', 'r2', 'platform_playbooks', NULL, 'playbooks/', 'u1', 'ok', '` + sha + `', 2, 1, 2)`,
		`INSERT INTO git_binding_files (binding_id, path, hash, size, commit_id, changed_at)
		 VALUES ('b1', 'docs/README.md', '` + sha + `', 1, '` + sha + `', 2),
		        ('b2', 'projects/p/docs/README.md', '` + sha + `', 1, '` + sha + `', 2),
		        ('b3', 'playbooks/a.yml', '` + sha + `', 1, '` + sha + `', 2)`,
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", strings.Fields(q)[2], err)
		}
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := write.QueryContext(ctx, `SELECT b.id, b.last_commit IS NULL, (SELECT count(*) FROM git_binding_files AS f
		WHERE f.binding_id = b.id), r.sync_trigger FROM git_bindings AS b JOIN git_repositories AS r ON r.id = b.repository_id
		ORDER BY b.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id string
		var forgotten bool
		var files int
		var trigger sql.NullString
		if err := rows.Scan(&id, &forgotten, &files, &trigger); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %v %d %s", id, forgotten, files, trigger.String))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"b1 true 0 binding", "b2 true 0 binding", "b3 false 1 "}
	if !slices.Equal(got, want) {
		t.Errorf("after the migration: %q, want %q", got, want)
	}
}

// 00046_note_dates.sql gives the notes their dates, with none for the notes
// that were, and rebuilds alert_notification_queue so that it takes a
// platform alert's change, whose project_id is empty (NOTE-02): the queued changes
// stay as they were, and its other checks hold.
func TestNoteDatesMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 45); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO notes (id, title, created_at, created_by, updated_at, updated_by) VALUES ('n1', 'Rotate', 1, 'u1', 1, 'u1')`,
		`INSERT INTO alerts (id, project_id, rule, severity, target_type, target_id, target_name, state, summary, started_at,
			fired_at) VALUES ('a1', 'p1', 'disk', 'warning', 'server', 's1', 'vm-1', 'firing', 'Disk', 1, 1)`,
		`INSERT INTO alert_notifications (id, user_id, channel, min_severity, on_fired, on_resolved, created_at)
			VALUES ('r1', 'u1', 'email', 'warning', 1, 1, 1)`,
		`INSERT INTO alert_notification_queue (id, notification_id, user_id, channel, alert_id, project_id, change, alert,
			queued_at, next_attempt_at) VALUES ('q1', 'r1', 'u1', 'email', 'a1', 'p1', 'firing', '{}', 5, 5)`,
	} {
		if _, err := write.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateTo(ctx, 46); err != nil {
		t.Fatal(err)
	}
	var alert int
	var leads string
	var due sql.NullInt64
	if err := write.QueryRowContext(ctx, `SELECT due_at, alert, leads FROM notes WHERE id = 'n1'`).Scan(&due, &alert, &leads); err != nil ||
		due.Valid || alert != 0 || leads != "[]" {
		t.Errorf("the note's date is %v, %d, %s, %v", due, alert, leads, err)
	}
	var project string
	var queued int
	if err := write.QueryRowContext(ctx, `SELECT project_id, queued_at FROM alert_notification_queue WHERE id = 'q1'`).
		Scan(&project, &queued); err != nil || project != "p1" || queued != 5 {
		t.Errorf("the queued change is %s, %d, %v", project, queued, err)
	}
	var fk int
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Errorf("the foreign key check found %d, %v", fk, err)
	}
	for q, ok := range map[string]bool{
		`INSERT INTO alert_notification_queue (id, notification_id, user_id, channel, alert_id, project_id, change, alert,
			queued_at, next_attempt_at) VALUES ('q2', 'r1', 'u1', 'email', 'a1', '', 'firing', '{}', 6, 6)`: true,
		`INSERT INTO alert_notification_queue (id, notification_id, user_id, channel, alert_id, project_id, change, alert,
			queued_at, next_attempt_at) VALUES ('q3', 'r1', 'u1', 'email', 'a1', 'p1', 'pending', '{}', 6, 6)`: false,
		`INSERT INTO notes (id, title, alert, leads, created_at, created_by, updated_at, updated_by)
			VALUES ('n2', 'x', 1, '[86400]', 1, 'u1', 1, 'u1')`: false,
		`INSERT INTO notes (id, title, due_at, alert, leads, created_at, created_by, updated_at, updated_by)
			VALUES ('n3', 'x', 9, 1, '[]', 1, 'u1', 1, 'u1')`: false,
		`INSERT INTO notes (id, title, repeat_every, created_at, created_by, updated_at, updated_by)
			VALUES ('n4', 'x', '12mo', 1, 'u1', 1, 'u1')`: false,
		`INSERT INTO notes (id, title, due_at, alert, leads, repeat_every, created_at, created_by, updated_at, updated_by)
			VALUES ('n5', 'x', 9, 1, '[86400]', '12mo', 1, 'u1', 1, 'u1')`: true,
	} {
		if _, err := write.ExecContext(ctx, q); (err == nil) != ok {
			t.Errorf("%s: %v, want it to succeed: %v", q, err, ok)
		}
	}
}

// 00052_database_servers.sql rebuilds servers, whose cluster_role takes
// database (RES-09): the servers stay as they were, the tables that
// reference them still do, and another role is still refused.
func TestDatabaseServersMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 51); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	server := func(id, name, role string) string {
		return `INSERT INTO servers (id, project_id, name, address, port, ssh_user, ssh_key_id, cluster_role, host_key_type,
			host_key, host_key_fingerprint, created_at, created_by, updated_at, updated_by)
			VALUES ('` + id + `', 'p1', '` + name + `', '10.0.0.1', 22, 'root', 'k1', '` + role + `', 'ssh-ed25519', 'AAAA` + id +
			`', 'SHA256:` + id + `', 1, 'u1', 1, 'u1')`
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
		`INSERT INTO ssh_keys (id, project_id, name, key_type, public_key, fingerprint, private_key, created_at, created_by,
			updated_at, updated_by) VALUES ('k1', 'p1', 'deploy', 'ssh-ed25519', 'ssh-ed25519 AAAA', 'SHA256:k', x'00', 1, 'u1', 1, 'u1')`,
		server("s1", "vm-1", "manager"),
		`INSERT INTO workers (id, project_id, credential_hash, status, server_id, hostname, os, arch, worker_version,
			registered_at) VALUES ('w1', 'p1', '` + strings.Repeat("a", 64) + `', 'active', 's1', 'vm-1', 'linux', 'amd64', '1.0.0', 1)`,
	} {
		if _, err := write.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := write.ExecContext(ctx, server("s2", "pg", "database")); err == nil {
		t.Fatal("before the migration, a database server is stored")
	}
	if err := db.MigrateTo(ctx, 52); err != nil {
		t.Fatal(err)
	}
	var name, role, fingerprint string
	if err := write.QueryRowContext(ctx, `SELECT name, cluster_role, host_key_fingerprint FROM servers WHERE id = 's1'`).
		Scan(&name, &role, &fingerprint); err != nil || name != "vm-1" || role != "manager" || fingerprint != "SHA256:s1" {
		t.Errorf("the server is %s, %s, %s, %v", name, role, fingerprint, err)
	}
	var fk int
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Errorf("the foreign key check found %d, %v", fk, err)
	}
	for _, tc := range []struct {
		q  string
		ok bool
	}{
		{server("s2", "pg", "database"), true},
		{server("s3", "x", "none"), false},
		// The name is taken in the project, as before.
		{server("s4", "pg", "worker"), false},
	} {
		if _, err := write.ExecContext(ctx, tc.q); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want it to succeed: %v", tc.q, err, tc.ok)
		}
	}
	// The workers still reference the servers: deleting one detaches its
	// revoked worker, as before, and an active worker can't lose its
	// server.
	if _, err := write.ExecContext(ctx, `DELETE FROM servers WHERE id = 's1'`); err == nil {
		t.Error("a server with an active worker is deleted")
	}
	for _, q := range []string{
		`UPDATE workers SET status = 'revoked', revoked_at = 2, revoked_reason = 'server_deleted' WHERE id = 'w1'`,
		`DELETE FROM servers WHERE id = 's1'`,
	} {
		if _, err := write.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var serverID sql.NullString
	if err := write.QueryRowContext(ctx, `SELECT server_id FROM workers WHERE id = 'w1'`).Scan(&serverID); err != nil || serverID.Valid {
		t.Errorf("the deleted server's worker has the server %v, %v", serverID, err)
	}
}

// 00055_project_types.sql rebuilds projects to change its check: the
// projects, their settings and what references them stay, the foreign keys
// are on again, and the new types are stored, always formed.
func TestProjectTypesMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 54); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	project := func(id, clusterType, source string) string {
		return fmt.Sprintf(`INSERT INTO projects (id, name, description, cluster_type, created_at, created_by, updated_at,
			updated_by, cluster_source, server_exec, cluster_kinds)
			VALUES ('%s', 'P', 'D', '%s', 1, 'u1', 2, 'u1', '%s', 'reads', '["x/Y"]')`, id, clusterType, source)
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		project("p1", "swarm", "formed"), project("p2", "kubernetes", "connected"),
		`INSERT INTO stacks (id, project_id, name, created_at, created_by, updated_at, updated_by)
		 VALUES ('s1', 'p1', 'hello', 1, 'u1', 1, 'u1')`,
	} {
		if _, err := write.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := write.ExecContext(ctx, project("p3", "bare-metal", "formed")); err == nil {
		t.Fatal("before the migration, a bare-metal project is stored")
	}
	if err := db.MigrateTo(ctx, 55); err != nil {
		t.Fatal(err)
	}
	var on, violations, stacks int
	if err := write.QueryRowContext(ctx, `SELECT (SELECT foreign_keys FROM pragma_foreign_keys),
		(SELECT count(*) FROM pragma_foreign_key_check), (SELECT count(*) FROM stacks)`).Scan(&on, &violations, &stacks); err != nil ||
		on != 1 || violations != 0 || stacks != 1 {
		t.Errorf("foreign_keys = %d, %d violations, %d stacks, %v", on, violations, stacks, err)
	}
	for id, want := range map[string]string{"p1": "swarm formed", "p2": "kubernetes connected"} {
		var got string
		if err := write.QueryRowContext(ctx, `SELECT cluster_type || ' ' || cluster_source FROM projects
			WHERE id = ? AND name = 'P' AND description = 'D' AND server_exec = 'reads' AND cluster_kinds = '["x/Y"]'
			AND created_at = 1 AND updated_at = 2`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s is %q, %v, want %s", id, got, err, want)
		}
	}
	for _, tc := range []struct {
		q  string
		ok bool
	}{
		{project("p3", "bare-metal", "formed"), true},
		{project("p4", "database", "formed"), true},
		{project("p5", "nomad", "formed"), false},
		{project("p6", "bare-metal", "connected"), false},
		{project("p7", "database", "connected"), false},
		{project("p8", "swarm", "connected"), false},
		// What a project owns still goes with it.
		{`DELETE FROM projects WHERE id = 'p1'`, true},
	} {
		if _, err := write.ExecContext(ctx, tc.q); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want it to succeed: %v", tc.q, err, tc.ok)
		}
	}
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM stacks`).Scan(&stacks); err != nil || stacks != 0 {
		t.Errorf("the deleted project left %d stacks, %v", stacks, err)
	}
}

// TestServerContainerSessionsMigration checks that
// 00057_server_container_sessions.sql, which rebuilds container_sessions,
// keeps every session with its columns and its indexes, and that a session
// is a task's, a pod's or a server's container's, never two of them.
func TestServerContainerSessionsMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 56); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string) error {
		_, err := write.ExecContext(ctx, query)
		return err
	}
	row := func(id, target string) string {
		return `INSERT INTO container_sessions (id, project_id, user_id, service_id, service_name, task_id, node_id, container_id,
			namespace, pod, container, program, tty, status, started_at)
			VALUES ('` + id + `', 'p1', 'u1', ` + target + `, '/bin/sh', 1, 'active', 1)`
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO projects (id, name, cluster_type, created_at, created_by, updated_at, updated_by)
		 VALUES ('p1', 'P', 'swarm', 1, 'u1', 1, 'u1')`,
		row("swarm", `'svc', 'web', 't1', 'n1', 'c1', NULL, NULL, NULL`),
		row("kube", `NULL, NULL, NULL, NULL, NULL, 'shop', 'web-1', 'web'`),
	} {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		var all string
		if err := write.QueryRowContext(ctx, `SELECT group_concat(concat_ws('|', id, project_id, user_id, coalesce(service_id, '-'),
			coalesce(service_name, '-'), coalesce(task_id, '-'), coalesce(node_id, '-'), coalesce(container_id, '-'),
			coalesce(namespace, '-'), coalesce(pod, '-'), coalesce(container, '-'), program, tty, status, started_at), ';')
			FROM (SELECT * FROM container_sessions ORDER BY id)`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := read()
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if after := read(); after != before {
		t.Errorf("the sessions are %s after the migration, want %s", after, before)
	}
	var n int
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index'
		AND name LIKE 'container_sessions_%'`).Scan(&n); err != nil || n != 6 {
		t.Errorf("container_sessions has %d indexes, %v, want 6", n, err)
	}
	for _, tc := range []struct {
		id, target string
		ok         bool
	}{
		{"server", `NULL, NULL, NULL, NULL, 'c1', NULL, NULL, 'shop-web-1'`, true},
		{"nameless", `NULL, NULL, NULL, NULL, 'c1', NULL, NULL, NULL`, false},
		{"without an ID", `NULL, NULL, NULL, NULL, NULL, NULL, NULL, 'shop-web-1'`, false},
		{"of a task too", `'svc', 'web', 't1', 'n1', 'c1', NULL, NULL, 'web'`, false},
		{"of a pod too", `NULL, NULL, NULL, NULL, 'c1', 'shop', 'web-1', 'web'`, false},
	} {
		if err := exec(row(tc.id, tc.target)); (err == nil) != tc.ok {
			t.Errorf("a session %s = %v, want it to succeed: %v", tc.id, err, tc.ok)
		}
	}
}

// TestOIDCMigration checks that 00056_oidc.sql, which rebuilds sessions,
// keeps every session with its columns, its index and its references, and
// that a session has a provider only with the method oidc.
func TestOIDCMigration(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.MigrateTo(ctx, 55); err != nil {
		t.Fatal(err)
	}
	write, _ := db.Conns()
	exec := func(query string) error {
		_, err := write.ExecContext(ctx, query)
		return err
	}
	for _, q := range []string{
		`INSERT INTO users (id, email, display_name, status, created_at) VALUES ('u1', 'a@lab.test', 'A', 'active', 1)`,
		`INSERT INTO sessions (id, user_id, token_hash, method, client_name, created_at, last_seen_at, expires_at, revoked_at,
		 revoked_reason, ip, user_agent, mfa_verified_at) VALUES
		 ('s1', 'u1', 'h1', 'password', NULL, 1, 2, 3, NULL, NULL, '192.0.2.1', 'curl', 1),
		 ('s2', 'u1', 'h2', 'device', 'labctl', 4, 5, 6, 7, 'signed_out', NULL, NULL, NULL)`,
	} {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		var all string
		if err := write.QueryRowContext(ctx, `SELECT group_concat(concat_ws('|', id, user_id, token_hash, method,
			coalesce(client_name, '-'), created_at, last_seen_at, expires_at, coalesce(revoked_at, '-'), coalesce(revoked_reason, '-'),
			coalesce(ip, '-'), coalesce(user_agent, '-'), coalesce(mfa_verified_at, '-')), ';') FROM (SELECT * FROM sessions ORDER BY id)`).
			Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := read()
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if after := read(); after != before {
		t.Errorf("the sessions are %s after the migration, want %s", after, before)
	}
	var n int
	if err := write.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'sessions_user'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions_user: %d, %v, want it", n, err)
	}
	insert := func(id, method, provider string) string {
		return `INSERT INTO sessions (id, user_id, token_hash, method, created_at, last_seen_at, expires_at, provider_id, provider_name)
			VALUES ('` + id + `', 'u1', 'h` + id + `', '` + method + `', 1, 1, 1, ` + provider + `)`
	}
	for _, tc := range []struct {
		q  string
		ok bool
	}{
		{insert("s3", "oidc", "'p1', 'SSO'"), true},
		{insert("s4", "oidc", "NULL, NULL"), false},
		{insert("s5", "oidc", "'p1', NULL"), false},
		{insert("s6", "password", "'p1', 'SSO'"), false},
		{insert("s7", "saml", "NULL, NULL"), false},
		{`UPDATE sessions SET approved_provider_id = 'p1' WHERE id = 's2'`, true},
		{`UPDATE sessions SET approved_provider_id = 'p1' WHERE id = 's1'`, false},
	} {
		if err := exec(tc.q); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want it to succeed: %v", tc.q, err, tc.ok)
		}
	}
}
