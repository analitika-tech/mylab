package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// tunerEmail holds tuner, a custom role that runs playbooks and changes
// servers, which Tune needs too, besides the runs tests' users.
const (
	tunerEmail = "tia@lab.test"
	tuner      = "tuner"
)

func builtinsURL(p *fakeProject) string            { return "/projects/" + p.id + "/playbooks/builtin" }
func builtinURL(p *fakeProject, key string) string { return builtinsURL(p) + "/" + key }

// withBuiltinsLab is withRunsLab, with the tuner.
func withBuiltinsLab(api *fakeAPI) (*fakeProject, *fakeServer) {
	lab, _, _, srv1, _ := withRunsLab(api)
	api.addUser(tunerEmail, "Tia Tuner", "")
	api.addRole(tuner, "project", []string{"project.read", "playbook_runs.execute", "playbook_runs.read", "servers.read", "servers.update"})
	lab.roles[tunerEmail] = []string{tuner}
	return lab, srv1
}

func TestBuiltinList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withBuiltinsLab(api)

	// The catalog shows each built-in's name, which links to its page, its
	// description, its cluster type and its content's hash, to any member,
	// and the playbooks' list links to it.
	for _, email := range []string{adminEmail, runReaderEmail} {
		rec := signedInAs(t, api, email).get(builtinsURL(lab))
		checkPage(t, "GET the built-ins, as "+email, rec, http.StatusOK, "Forms the project's <Docker Swarm>.", "Tunes the kernel.")
		checkHTML(t, "GET the built-ins, as "+email, rec, `<title>Built-in playbooks · Lab · mylab</title>`,
			`<a href="`+builtinURL(lab, "swarm-cluster")+`" class="link">Swarm cluster</a>`,
			`<dd class="text-body-compact-01">Docker Swarm</dd>`, `<dd class="text-body-compact-01">Any</dd>`,
			hashOf(fakeBuiltins[0].content))
		if strings.Contains(rec.Body.String(), "<Docker Swarm>") {
			t.Errorf("GET the built-ins, as %s: a description isn't escaped", email)
		}
	}
	checkHTML(t, "GET the playbooks", signedInAs(t, api, adminEmail).get(playbooksURL(lab)),
		`<a href="`+builtinsURL(lab)+`" class="btn btn-secondary">Built-in playbooks</a>`)
}

func TestBuiltinPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withBuiltinsLab(api)
	page := builtinURL(lab, "tune")
	run := `<a href="` + page + `/run" class="btn btn-primary">Run playbook</a>`

	// The page shows the built-in, its parameters, with their types and
	// defaults, Required for one without, the permissions that a run
	// needs, and its content, read-only in the code editor.
	rec := signedInAs(t, api, adminEmail).get(page)
	checkPage(t, "GET Tune", rec, http.StatusOK, "Tunes the kernel.", "The kernel's vm.swappiness.")
	checkHTML(t, "GET Tune", rec, `<h1 class="text-heading-04 wrap-anywhere">Tune</h1>`, run,
		`<a href="`+runsURL(lab)+`?builtin_key=tune" class="btn btn-secondary">Runs</a>`,
		`<td class="font-mono text-code-02 wrap-anywhere">swappiness</td><td class="font-mono text-code-02 wrap-anywhere">int</td><td class="font-mono text-code-02 wrap-anywhere">10</td>`,
		`<td class="font-mono text-code-02 wrap-anywhere">profile</td><td class="font-mono text-code-02 wrap-anywhere">string</td><td class="font-mono text-code-02 wrap-anywhere">Required</td>`,
		`<li class="tag font-mono wrap-anywhere">playbook_runs.execute</li><li class="tag font-mono wrap-anywhere">servers.update</li>`,
		`<code-editor kind="playbook" document="builtin-tune" class="block">`, `readonly`, `<copy-button for="builtin-hash"`,
		`<a href="/projects/`+lab.id+`/playbooks" class="sidenav-link" aria-current="page">`)

	// Run playbook shows only to those who hold every permission that a
	// run needs.
	for email, want := range map[string]bool{tunerEmail: true, runStarterEmail: false, runReaderEmail: false} {
		if got := strings.Contains(signedInAs(t, api, email).get(page).Body.String(), run); got != want {
			t.Errorf("GET Tune, as %s: Run playbook %t, want %t", email, got, want)
		}
	}
	checkPage(t, "GET a built-in that doesn't exist", signedInAs(t, api, adminEmail).get(builtinURL(lab, "nope")),
		http.StatusNotFound, "Page not found")

	// The route of a playbook's forms takes delete and run, and nothing
	// else.
	ping := lab.playbooks[1]
	admin := signedInAs(t, api, adminEmail)
	checkPage(t, "GET a playbook's delete form", admin.get(playbookURL(lab, ping.id)+"/delete"), http.StatusOK, "Delete playbook")
	checkPage(t, "GET a playbook's run form", admin.get(playbookURL(lab, ping.id)+"/run"), http.StatusOK, "Run Ping")
	checkPage(t, "GET a playbook's other action", admin.get(playbookURL(lab, ping.id)+"/nope"), http.StatusNotFound, "Page not found")
}

func TestStartBuiltinRun(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, srv1 := withBuiltinsLab(api)
	form := builtinURL(lab, "tune") + "/run"
	swarm := builtinURL(lab, "swarm-cluster") + "/run"
	b := signedInAs(t, api, tunerEmail)

	// The form has a field for each parameter, of its type, with its
	// default, and says which are required, and what a run needs.
	rec := b.get(form)
	checkPage(t, "GET Run Tune", rec, http.StatusOK, "A run of it needs these permissions in the project, which you hold:",
		"Required. The tuned profile: throughput or latency.")
	checkHTML(t, "GET Run Tune", rec, `<legend class="label">Parameters</legend>`,
		`<li class="tag font-mono wrap-anywhere">playbook_runs.execute</li><li class="tag font-mono wrap-anywhere">servers.update</li>`,
		`<input id="param-swappiness" name="param-swappiness" type="text" value="10" class="field" autocomplete="off" autocapitalize="none" spellcheck="false" inputmode="numeric"`,
		`<input id="param-profile" name="param-profile" type="text" value="" class="field" autocomplete="off" autocapitalize="none" spellcheck="false" required`,
		`<a href="`+builtinURL(lab, "tune")+`" class="btn btn-secondary">Cancel</a>`)
	if strings.Contains(rec.Body.String(), `id="extra_vars"`) {
		t.Error("GET Run Tune: extra vars, want the parameters instead")
	}
	checkHTML(t, "GET Run Swarm cluster", signedInAs(t, api, adminEmail).get(swarm),
		`<input id="param-install_docker" name="param-install_docker" value="true" type="checkbox" class="peer checkbox" checked`)

	// What the form can't send shows under its field, without a call; what
	// the API refuses too.
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)
	starts := func() int { return len(callsOf(api, http.MethodPost, runsAPIPath(lab.id))) }
	for _, tc := range []struct {
		name   string
		values url.Values
		calls  int
		html   string
	}{
		{"a swappiness that isn't a number", url.Values{"param-swappiness": {"lots"}, "param-profile": {"latency"}}, 0,
			`<p id="param-swappiness-error" class="error">swappiness must be a whole number.</p>`},
		{"no profile", url.Values{"param-swappiness": {"10"}, "param-profile": {""}}, 0,
			`<p id="param-profile-error" class="error">profile is required.</p>`},
		{"a profile that isn't one", url.Values{"param-swappiness": {"10"}, "param-profile": {"fast"}}, 1,
			`<p id="param-profile-error" class="error">Profile isn&#39;t a valid string.</p>`},
	} {
		tc.values.Set("idempotency_key", key)
		tc.values.Set("mode", "check")
		before := starts()
		rec := b.postValues(form, tc.values)
		checkPage(t, "POST Run Tune with "+tc.name, rec, http.StatusUnprocessableEntity, "Run not started.", "Fix the error below and try again.")
		checkHTML(t, "POST Run Tune with "+tc.name, rec, tc.html)
		if got := starts() - before; got != tc.calls {
			t.Errorf("POST Run Tune with %s: %d calls of the API, want %d", tc.name, got, tc.calls)
		}
	}

	// Starting sends the built-in's key, with the parameters as its extra
	// vars, each of its type, and goes to the run's page.
	rec = b.postValues(form, url.Values{
		"idempotency_key": {key}, "mode": {"run"}, "server_id": {srv1.id}, "param-swappiness": {"5"}, "param-profile": {"latency"},
	})
	if len(lab.runs) != 1 {
		t.Fatalf("POST Run Tune: %d runs, want 1", len(lab.runs))
	}
	checkRedirect(t, "POST Run Tune", rec, runURL(lab, lab.runs[0].id))
	calls := callsOf(api, http.MethodPost, runsAPIPath(lab.id))
	var body map[string]any
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
	vars, _ := body["extra_vars"].(map[string]any)
	if body["builtin"] != "tune" || body["playbook_id"] != nil || vars["swappiness"] != float64(5) || vars["profile"] != "latency" {
		t.Errorf("POST Run Tune: the API got %s", calls[len(calls)-1].body)
	}
	lab.runs[0].status = runSucceeded

	// A checkbox that's left unchecked sends false.
	rec = signedInAs(t, api, adminEmail).postValues(swarm, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}})
	checkRedirect(t, "POST Run Swarm cluster", rec, runURL(lab, lab.runs[1].id))
	calls = callsOf(api, http.MethodPost, runsAPIPath(lab.id))
	if !strings.Contains(calls[len(calls)-1].body, `"extra_vars":{"install_docker":false}`) || !strings.Contains(calls[len(calls)-1].body, `"builtin":"swarm-cluster"`) {
		t.Errorf("POST Run Swarm cluster, unchecked: the API got %s", calls[len(calls)-1].body)
	}

	// Its runs show in the list of runs, by their key.
	rec = signedInAs(t, api, adminEmail).get(runsURL(lab) + "?builtin_key=tune")
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], ">Tune</a> <span class=\"tag\">Built-in</span>") {
		t.Errorf("GET the runs of Tune: %d rows, want Tune's run, tagged Built-in", len(rows))
	}
	checkHTML(t, "GET the runs of Tune", rec, `<option value="tune" selected>Tune</option>`)

	// A user without an extra permission that a run needs gets the 403
	// page, which names it, without a call; so does one without
	// playbook_runs.execute.
	before := starts()
	for _, tc := range []struct{ email, message string }{
		{runStarterEmail, "Running Tune requires the permission servers.update."},
		{runReaderEmail, startRunNotAllowed},
	} {
		sb := signedInAs(t, api, tc.email)
		checkPage(t, "GET Run Tune, as "+tc.email, sb.get(form), http.StatusForbidden, tc.message)
		checkPage(t, "POST Run Tune, as "+tc.email, sb.postValues(form, url.Values{"param-profile": {"latency"}}), http.StatusForbidden, tc.message)
	}
	if starts() != before {
		t.Error("Run Tune, without its permissions: a call of the API, want none")
	}
	if !strings.Contains(html.UnescapeString(signedInAs(t, api, runStarterEmail).get(swarm).Body.String()), "Run Swarm cluster") {
		t.Error("GET Run Swarm cluster, as a starter: want the form, which needs no extra permission")
	}

	// A database server is in no cluster (RES-09): Swarm cluster's form
	// leaves it out, and Tune's lists it. Should it become one after the
	// form was shown, the API's refusal says so.
	api.addHost("10.0.0.13", "db-1", "ssh-ed25519")
	db := api.addServer(lab, "db-1", "10.0.0.13", lab.sshKeys[0])
	db.clusterRole = clusterRoleDatabase
	admin := signedInAs(t, api, adminEmail)
	rec = admin.get(swarm)
	checkPage(t, "GET Run Swarm cluster with a database server", rec, http.StatusOK,
		"None checked targets every server of the cluster. A database server is in no cluster, and never one.")
	if strings.Contains(rec.Body.String(), `id="server-`+db.id+`"`) || !strings.Contains(rec.Body.String(), `id="server-`+srv1.id+`"`) {
		t.Error("GET Run Swarm cluster: want vm-1 and vm-2 to choose from, and not db-1")
	}
	checkHTML(t, "GET Run Tune with a database server", admin.get(form), `id="server-`+db.id+`"`)
	rec = admin.postValues(swarm, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}, "server_id": {db.id}})
	checkPage(t, "POST Run Swarm cluster on a database server", rec, http.StatusUnprocessableEntity, "Run not started.",
		"Swarm-cluster forms the project's cluster, and never targets a database server, which is in no cluster: leave it out.",
		"A server that the form listed is a database server now, in no cluster: choose the servers again.")
}

// A built-in's typed parameters (RUN-11): a list's rows, which Add and
// Remove change without a call; an object's fields, one shown only while
// its condition holds, and left out when it doesn't; a select of the secret
// variables' names, never their values; text areas for a list of strings
// and a map; and the API's errors under the fields that they're about.
func TestStartTypedRun(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withBuiltinsLab(api)
	api.addVariable(lab, "APP_PASSWORD", "app-password-correct-horse", true)
	api.addVariable(lab, "PLAIN", "not a secret", false)
	api.addPlatformVariable("CIPHER", "cipher-battery-staple-1234", true)
	form := builtinURL(lab, "pg") + "/run"
	admin := signedInAs(t, api, adminEmail)
	starts := func() int { return len(callsOf(api, http.MethodPost, runsAPIPath(lab.id))) }

	rec := admin.get(form)
	checkPage(t, "GET Run Postgres", rec, http.StatusOK, "None yet.", "The databases.", "Where SSH comes from. One a line.",
		"Settings. One a line, as name = value.")
	checkHTML(t, "GET Run Postgres", rec, `<fieldset class="group space-y-6">`,
		`<button type="submit" name="param-op" value="add:databases" formnovalidate class="btn btn-ghost btn-sm">Add database</button>`,
		`<input id="param-backup-repo-posix" name="param-backup.repo" value="posix" type="radio" class="peer radio"`,
		`<div class="min-w-0 hidden group-has-[#param-backup-repo-s3:checked]:block group-has-[#param-backup-repo-posix:checked]:block">`,
		`<select id="param-backup.cipher_pass" name="param-backup.cipher_pass" class="field"`,
		`<option value="APP_PASSWORD">APP_PASSWORD</option><option value="CIPHER">CIPHER</option>`,
		`<textarea id="param-ssh_from" name="param-ssh_from"`, `<textarea id="param-pg_settings" name="param-pg_settings"`,
		`<input id="param-backup.path" name="param-backup.path" type="text" value="/var/lib/pgbackrest"`)
	for _, gone := range []string{"PLAIN", "app-password-correct-horse", "cipher-battery-staple-1234"} {
		if strings.Contains(rec.Body.String(), gone) {
			t.Errorf("GET Run Postgres shows %s", gone)
		}
	}
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)

	// Add database adds a row, twice, and Remove takes the first out: the
	// second becomes the first. None calls the API.
	values := url.Values{"idempotency_key": {key}, "mode": {"check"}, "param-backup.repo": {"none"}}
	values.Set("param-op", "add:databases")
	rec = admin.postValues(form, values)
	checkPage(t, "POST Add database", rec, http.StatusOK, "Database 1")
	checkHTML(t, "POST Add database", rec, `<input id="param-databases.0.name" name="param-databases.0.name" type="text" value=""`,
		`<input id="param-databases.0.max_db_connections" name="param-databases.0.max_db_connections" type="text" value="10"`,
		`<button type="submit" name="param-op" value="remove:databases.0" formnovalidate class="btn btn-danger-ghost btn-sm">Remove</button>`,
		`<input id="param-backup-repo-none" name="param-backup.repo" value="none" type="radio" class="peer radio" checked`)
	values.Set("param-databases.0.name", "first")
	values.Set("param-databases.0.password", "APP_PASSWORD")
	values.Set("param-databases.0.max_db_connections", "10")
	rec = admin.postValues(form, values)
	checkHTML(t, "POST Add database again", rec, `<input id="param-databases.1.name" name="param-databases.1.name" type="text" value=""`,
		`<input id="param-databases.0.name" name="param-databases.0.name" type="text" value="first"`)
	values.Set("param-databases.1.name", "second")
	values.Set("param-databases.1.max_db_connections", "5")
	values.Set("param-op", "remove:databases.0")
	rec = admin.postValues(form, values)
	checkHTML(t, "POST Remove", rec, `<input id="param-databases.0.name" name="param-databases.0.name" type="text" value="second"`,
		`<input id="param-databases.0.max_db_connections" name="param-databases.0.max_db_connections" type="text" value="5"`)
	if strings.Contains(rec.Body.String(), `param-databases.1.`) || strings.Contains(rec.Body.String(), `value="first"`) {
		t.Error("POST Remove: the first row is still there")
	}
	if starts() != 0 {
		t.Errorf("Add and Remove called the API %d times", starts())
	}

	// Starting sends the parameters of their types: the fields whose
	// condition holds, the empty ones left out, the lines of a list and a
	// map, and the secret variables' names.
	post := url.Values{"idempotency_key": {key}, "mode": {"check"},
		"param-databases.0.name": {"app"}, "param-databases.0.password": {"APP_PASSWORD"}, "param-databases.0.max_db_connections": {""},
		"param-backup.repo": {"posix"}, "param-backup.cipher_pass": {"CIPHER"}, "param-backup.path": {"/srv/backups"},
		"param-notify.token": {""}, "param-ssh_from": {"any\r\n10.0.0.0/24\r\n"},
		"param-pg_settings": {"work_mem = 16MB\r\nrandom_page_cost=1.1"}}
	rec = admin.postValues(form, post)
	if len(lab.runs) != 1 {
		t.Fatalf("POST Run Postgres: %d runs: %s", len(lab.runs), rec.Body.String())
	}
	calls := callsOf(api, http.MethodPost, runsAPIPath(lab.id))
	var body struct {
		ExtraVars map[string]any `json:"extra_vars"`
	}
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
	want := map[string]any{
		"databases": []any{map[string]any{"name": "app", "password": "APP_PASSWORD"}},
		"backup":    map[string]any{"repo": "posix", "cipher_pass": "CIPHER", "path": "/srv/backups"},
		"ssh_from":  []any{"any", "10.0.0.0/24"}, "pg_settings": map[string]any{"work_mem": "16MB", "random_page_cost": "1.1"},
		"upgrade": false,
	}
	if !reflect.DeepEqual(body.ExtraVars, want) {
		t.Errorf("POST Run Postgres: the extra vars are\n%v\nwant\n%v", body.ExtraVars, want)
	}
	lab.runs[0].status = runSucceeded

	// With none, the cipher and the path don't apply, and aren't sent.
	post.Set("param-backup.repo", "none")
	post.Set("idempotency_key", newIdempotencyKey())
	admin.postValues(form, post)
	calls = callsOf(api, http.MethodPost, runsAPIPath(lab.id))
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
	if b, _ := body.ExtraVars["backup"].(map[string]any); !reflect.DeepEqual(b, map[string]any{"repo": "none"}) {
		t.Errorf("POST Run Postgres with none: the backup is %v", body.ExtraVars["backup"])
	}
	lab.runs[len(lab.runs)-1].status = runSucceeded

	// The API's errors show under their fields.
	post.Set("idempotency_key", newIdempotencyKey())
	post.Set("param-databases.0.name", "Bad")
	rec = admin.postValues(form, post)
	checkPage(t, "POST Run Postgres with a bad name", rec, http.StatusUnprocessableEntity, "Run not started.",
		"Fix the error below and try again.")
	checkHTML(t, "POST Run Postgres with a bad name", rec,
		`<p id="param-databases.0.name-error" class="error">Name doesn&#39;t match ^[a-z][a-z0-9_]{0,62}$.</p>`)
	post.Set("param-databases.0.name", "app")
	post.Set("param-databases.0.password", "MISSING")
	rec = admin.postValues(form, post)
	checkPage(t, "POST Run Postgres with a missing secret", rec, http.StatusUnprocessableEntity, "Fix the error below and try again.")
	checkHTML(t, "POST Run Postgres with a missing secret", rec,
		`<option value="MISSING" selected>MISSING</option>`,
		`<p id="param-databases.0.password-error" class="error">Password names MISSING, which neither the project nor the platform has.</p>`)

	// A viewer who may not list the variables names a secret variable in a
	// text field.
	rec = signedInAs(t, api, runStarterEmail).get(form)
	checkHTML(t, "GET Run Postgres, as a starter", rec,
		`<input id="param-backup.cipher_pass" name="param-backup.cipher_pass" type="text" value=""`)
	checkPage(t, "GET Run Postgres, as a starter", rec, http.StatusOK, "A secret variable's name, such as DB_PASSWORD: never a value.")
}
