package web

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The users of the runs' tests, besides the fake's admin, who may do
// anything in Lab, and its member, who maintains it, and may start runs
// but not read them, in the fake: one who holds runReader, a custom role
// that reads runs, and one who holds runStarter, which reads playbooks and
// starts runs, without reading servers or cancelling runs.
const (
	runReaderEmail  = "rita@lab.test"
	runStarterEmail = "stan@lab.test"
	runReader       = "run-reader"
	runStarter      = "run-starter"
)

// withRunsLab adds the users of the runs' tests, and their roles, to api,
// which has the fake's admin and member, and returns Lab, with two servers,
// and Greet, a playbook that references GREETING, which Lab has, and
// TARGET, which it doesn't, and Ping, which references none.
func withRunsLab(api *fakeAPI) (lab *fakeProject, greet, ping *fakePlaybook, srv1, srv2 *fakeServer) {
	api.addUser(runReaderEmail, "Rita Reader", "")
	api.addUser(runStarterEmail, "Stan Starter", "")
	api.addRole(runReader, "project", []string{"project.read", "playbook_runs.read"})
	api.addRole(runStarter, "project", []string{"project.read", "playbooks.read", "playbook_runs.execute", "playbook_runs.read"})
	lab = api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, runReaderEmail: {runReader}, runStarterEmail: {runStarter},
	})
	key := api.addSSHKey(lab, "lab", "ed25519")
	api.addHost("10.0.0.11", "vm-1", "ssh-ed25519")
	api.addHost("10.0.0.12", "vm-2", "ssh-ed25519")
	srv1 = api.addServer(lab, "vm-1", "10.0.0.11", key)
	srv2 = api.addServer(lab, "vm-2", "10.0.0.12", key)
	api.addVariable(lab, "GREETING", "Hello", false)
	greet = api.addPlaybook(lab, "Greet", greetPlaybook)
	ping = api.addPlaybook(lab, "Ping", pingPlaybook)
	return lab, greet, ping, srv1, srv2
}

func runsURL(p *fakeProject) string           { return "/projects/" + p.id + "/runs" }
func runURL(p *fakeProject, id string) string { return runsURL(p) + "/" + id }

func TestRunList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, greet, ping, _, _ := withRunsLab(api)
	list := runsURL(lab)

	rec := signedInAs(t, api, adminEmail).get(list)
	checkPage(t, "GET the runs, without any", rec, http.StatusOK, "The project has no playbook runs yet. Start one from a playbook's page.")
	checkHTML(t, "GET the runs, without any", rec, `<title>Runs · Lab · myLab</title>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`)

	// The list follows next_cursor a page at a time, newest first, with
	// each run's playbook, which links to the run, its mode, its status
	// and how long it took.
	first := api.addRun(lab, ping, modeCheck, runSucceeded, "ok\n")
	second := api.addRun(lab, greet, modeRun, runFailed, "failed\n")
	third := api.addRun(lab, ping, modeRun, runRunning, "running\n")
	reader := signedInAs(t, api, runReaderEmail)
	rec = reader.get(list)
	checkPage(t, "GET the runs", rec, http.StatusOK)
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[0], runURL(lab, third.id)) || !strings.Contains(rows[1], runURL(lab, second.id)) {
		t.Fatalf("GET the runs: rows %d, want the two newest, newest first", len(rows))
	}
	for i, want := range [][]string{
		{">Ping</a>", "<td class=\"whitespace-nowrap\">Apply</td>", "Running", "<td class=\"font-mono text-code-02 whitespace-nowrap\">—</td>"},
		{">Greet</a>", "Failed", ">2m 5s</td>"},
	} {
		for _, h := range want {
			if !strings.Contains(rows[i], h) {
				t.Errorf("GET the runs: row %d doesn't contain %s", i, h)
			}
		}
	}
	older := html.EscapeString(list + "?" + url.Values{"cursor": {encodeCursor(second.id)}}.Encode())
	checkHTML(t, "GET the runs", rec, `<a href="`+older+`" class="btn btn-secondary">Older runs</a>`)
	rec = reader.get(list + "?cursor=" + url.QueryEscape(encodeCursor(second.id)))
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], runURL(lab, first.id)) || !strings.Contains(rows[0], "Dry run") {
		t.Errorf("GET the runs' second page: %d rows, want the oldest run", len(rows))
	}
	checkHTML(t, "GET the runs' second page", rec, `<a href="`+list+`" class="btn btn-secondary">Newest runs</a>`)

	// The filters are a GET form, whose query the API gets; a status that
	// isn't one is left out. The reader, who may not read playbooks, has
	// no playbook filter.
	rec = signedInAs(t, api, adminEmail).get(list + "?status=failed&playbook_id=" + greet.id + "&nope=1")
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], runURL(lab, second.id)) {
		t.Errorf("GET the failed runs of Greet: %d rows, want Greet's failed run", len(rows))
	}
	checkHTML(t, "GET the failed runs of Greet", rec, `<form method="get" action="`+list+`"`,
		`<option value="failed" selected>Failed</option>`, `<option value="`+greet.id+`" selected>Greet</option>`,
		`<a href="`+list+`" class="btn btn-ghost">Clear</a>`)
	calls := callsOf(api, http.MethodGet, runsAPIPath(lab.id))
	q, _ := url.ParseQuery(calls[len(calls)-1].query)
	if q.Get("status") != "failed" || q.Get("playbook_id") != greet.id || q.Has("nope") || q.Get("limit") != "50" {
		t.Errorf("GET the failed runs of Greet: the API got %v", q)
	}
	rec = signedInAs(t, api, adminEmail).get(list + "?status=bogus")
	checkPage(t, "GET the runs with a status that isn't one", rec, http.StatusOK)
	if len(tableRows(rec)) != 2 {
		t.Error("GET the runs with a status that isn't one: want it left out")
	}
	if strings.Contains(reader.get(list).Body.String(), `id="playbook_id"`) {
		t.Error("GET the runs, as a reader: a playbook filter, want none without playbooks.read")
	}

	// The member may not read runs.
	checkPage(t, "GET the runs, as a member", signedInAs(t, api, memberEmail).get(list), http.StatusForbidden, runsNotAllowed)
}

// encodeCursor returns the fake's cursor after the item whose key is key.
func encodeCursor(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

func TestStartRun(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, greet, ping, srv1, srv2 := withRunsLab(api)
	admin := signedInAs(t, api, adminEmail)
	form := "/projects/" + lab.id + "/playbooks/" + ping.id + "/run"

	// The form picks the mode, a dry run at first, the servers, none
	// checked, which targets every one, the extra vars and the timeout,
	// and has a fresh idempotency key. It's a busy form.
	rec := admin.get(form)
	checkPage(t, "GET Run Ping", rec, http.StatusOK, "None checked targets every server of the project.")
	checkHTML(t, "GET Run Ping", rec, `<title>Run Ping · Lab · myLab</title>`, busyFormStart(),
		`<option value="check" selected>Dry run: check, and show what would change</option>`,
		`<input id="server-`+srv1.id+`" name="server_id" value="`+srv1.id+`" type="checkbox" class="peer checkbox" aria-describedby="server-`+srv1.id+`-hint">`,
		`root@10.0.0.11:22`, `<button type="submit" class="btn btn-primary" data-busy="Starting…">Start run</button>`)
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)
	if len(key) != 32 {
		t.Fatalf("GET Run Ping: the idempotency key %q, want 32 hex digits", key)
	}

	// Starting sends the API the form, with the key, and goes to the run's
	// page. Sending the post again starts no other run.
	values := url.Values{
		"idempotency_key": {key}, "mode": {"run"}, "server_id": {srv2.id}, "extra_vars": {`{"app_version": "1.2"}`}, "timeout": {"5"},
	}
	rec = admin.postValues(form, values)
	if len(lab.runs) != 1 {
		t.Fatalf("POST Run Ping: %d runs, want 1", len(lab.runs))
	}
	run := lab.runs[0]
	checkRedirect(t, "POST Run Ping", rec, runURL(lab, run.id))
	call := callsOf(api, http.MethodPost, runsAPIPath(lab.id))[0]
	if call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Run Ping: the API got the Idempotency-Key %q, want %q", call.header.Get("Idempotency-Key"), key)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(call.body), &body)
	if body["playbook_id"] != ping.id || body["mode"] != "run" || body["timeout_seconds"] != float64(300) ||
		len(body["server_ids"].([]any)) != 1 || body["extra_vars"].(map[string]any)["app_version"] != "1.2" {
		t.Errorf("POST Run Ping: the API got %s", call.body)
	}
	checkRedirect(t, "POST Run Ping again", admin.postValues(form, values), runURL(lab, run.id))
	if len(lab.runs) != 1 {
		t.Errorf("POST Run Ping again: %d runs, want the one", len(lab.runs))
	}

	// A run in progress is named, with its link.
	values.Set("idempotency_key", newIdempotencyKey())
	rec = admin.postValues(form, values)
	checkPage(t, "POST Run Ping, with a run in progress", rec, http.StatusConflict, "Run not started.",
		"This playbook has a run queued or running in the project: wait for it to finish, or cancel it.")
	checkHTML(t, "POST Run Ping, with a run in progress", rec, `<a href="`+runURL(lab, run.id)+`" class="link">See the run in progress</a>`,
		`<option value="run" selected>`, `{&#34;app_version&#34;: &#34;1.2&#34;}`, `name="idempotency_key" value="`+values.Get("idempotency_key")+`"`)
	run.status = runSucceeded

	// A missing variable is named, with the way to create it.
	rec = admin.postValues("/projects/"+lab.id+"/playbooks/"+greet.id+"/run", url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}})
	checkPage(t, "POST Run Greet", rec, http.StatusUnprocessableEntity, "Run not started.",
		"The playbook or the extra vars reference variables that neither the project nor the platform has: "+
			"create them, then start the run again.")
	checkHTML(t, "POST Run Greet", rec, `<span class="font-mono text-code-02 wrap-anywhere">TARGET</span>`,
		`<a href="/projects/`+lab.id+`/variables/new?name=TARGET" class="link">Create variable<span class="sr-only"> TARGET</span></a>`)

	// What the form can't send, and what the API refuses, show under the
	// fields, without a run.
	for _, tc := range []struct {
		name   string
		values url.Values
		status int
		html   string
	}{
		{"extra vars that aren't an object", url.Values{"extra_vars": {"[1]"}}, http.StatusUnprocessableEntity,
			`<p id="extra_vars-error" class="error">Extra vars must be a JSON object, such as {&#34;app_version&#34;: &#34;1.2&#34;}.</p>`},
		{"a timeout that isn't minutes", url.Values{"timeout": {"soon"}}, http.StatusUnprocessableEntity,
			`<p id="timeout-error" class="error">Timeout must be a whole number of minutes, 1 at least.</p>`},
		{"a reserved extra var", url.Values{"extra_vars": {`{"mylab_x": 1}`}}, http.StatusUnprocessableEntity,
			`<p id="extra_vars-error" class="error">Extra vars: mylab_x is reserved: mylab_vars and mylab_* are the master&#39;s, and ansible_* are Ansible&#39;s own.</p>`},
		{"a templated extra var", url.Values{"extra_vars": {`{"x": "{{ 1 + 1 }}"}`}}, http.StatusUnprocessableEntity,
			`<p id="extra_vars-error" class="error">Extra vars: x holds {{, {% or {#, or starts with #jinja2:.</p>`},
		{"a server that's gone", url.Values{"server_id": {"srv-gone"}}, http.StatusUnprocessableEntity,
			`<p class="error">A server that the form listed is no longer the project&#39;s: choose the servers again.</p>`},
	} {
		tc.values.Set("idempotency_key", newIdempotencyKey())
		runs := len(lab.runs)
		rec := admin.postValues(form, tc.values)
		checkPage(t, "POST Run Ping with "+tc.name, rec, tc.status, "Run not started.")
		checkHTML(t, "POST Run Ping with "+tc.name, rec, tc.html)
		if len(lab.runs) != runs {
			t.Errorf("POST Run Ping with %s: a run started", tc.name)
		}
	}

	// The starter, who may not read servers, gets no checkboxes, and the
	// run targets every server. The reader may not start runs, without a
	// call.
	rec = signedInAs(t, api, runStarterEmail).get(form)
	checkPage(t, "GET Run Ping, as a starter", rec, http.StatusOK,
		"The run targets every server of the project. Choosing servers requires the permission servers.read.")
	for _, email := range []string{runReaderEmail} {
		b := signedInAs(t, api, email)
		calls := len(callsOf(api, http.MethodPost, runsAPIPath(lab.id)))
		checkPage(t, "GET Run Ping, as "+email, b.get(form), http.StatusForbidden, startRunNotAllowed)
		checkPage(t, "POST Run Ping, as "+email, b.postValues(form, url.Values{"mode": {"check"}}), http.StatusForbidden, startRunNotAllowed)
		if len(callsOf(api, http.MethodPost, runsAPIPath(lab.id))) != calls {
			t.Errorf("Run Ping, as %s: a call of the API, want none", email)
		}
	}
}

// between returns the text of s between start and end, or "".
func between(s, start, end string) string {
	_, after, ok := strings.Cut(s, start)
	if !ok {
		return ""
	}
	text, _, _ := strings.Cut(after, end)
	return text
}

func TestRunPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, srv1, _ := withRunsLab(api)
	done := api.addRun(lab, ping, modeRun, runFailed, "PLAY [all]\n", "fatal: <boom>\n")
	done.serverIDs = []string{srv1.id, "srv-gone"}
	done.extraVarKeys = []string{"app_version"}
	page := runURL(lab, done.id)

	// A run that has finished shows its status, what it is, and its output,
	// without a stream, and the content that it ran, read-only.
	rec := signedInAs(t, api, adminEmail).get(page)
	checkPage(t, "GET a finished run", rec, http.StatusOK, "Run of Ping", "Apply of Ping, version 1.",
		"Ansible-playbook exited with 2.", "PLAY [all]\nfatal: <boom>\n")
	checkHTML(t, "GET a finished run", rec, `<section id="run-status" sse-swap="run,finished" aria-live="polite" class="panel max-w-2xl p-4">`,
		"Failed", `<dd class="font-mono text-code-02">2</dd>`, ">2m 5s</dd>", `<li class="tag wrap-anywhere">vm-1</li>`,
		`<li class="tag wrap-anywhere">srv-gone</li>`, `<li class="tag font-mono wrap-anywhere">app_version</li>`,
		`<a href="/projects/`+lab.id+`/playbooks/`+ping.id+`" class="link">Ping, version 1</a>`,
		`<a href="`+page+`/output.txt" class="link" download>Download as text</a>`, `<copy-button for="run-output"`,
		`readonly`, `<code-editor kind="playbook" document="run-`+done.id+`" class="block">`)
	for _, unwanted := range []string{"sse-connect", "htmx.min.js", "Cancel run"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("GET a finished run: the page has %s, want none", unwanted)
		}
	}

	// An active run's page follows its status and its output, and has
	// Cancel for those who may cancel it.
	active := api.addRun(lab, ping, modeCheck, runRunning, "PLAY [all]\n")
	rec = signedInAs(t, api, adminEmail).get(runURL(lab, active.id))
	checkHTML(t, "GET an active run", rec, `<script src="`+staticPath("vendor/htmx.min.js")+`" defer></script>`,
		`<div hx-ext="sse" sse-connect="`+runURL(lab, active.id)+`/events" sse-close="finished">`,
		`<div hidden hx-trigger="sse:reset" hx-get="`+runURL(lab, active.id)+`/status" hx-target="#run-status" hx-swap="outerHTML"></div>`,
		`<div hx-ext="sse" sse-connect="`+runURL(lab, active.id)+`/output" sse-close="done">`,
		`<pre id="run-output" sse-swap="output" hx-swap="beforeend"`,
		`<form method="post" action="`+runURL(lab, active.id)+`/cancel"><button type="submit" class="btn btn-danger-ghost">Cancel run</button></form>`)
	if strings.Contains(signedInAs(t, api, runReaderEmail).get(runURL(lab, active.id)).Body.String(), "Cancel run") {
		t.Error("GET an active run, as a reader: Cancel run, want none without playbook_runs.cancel")
	}

	// The output downloads as text, and the status renders alone, for a
	// reset.
	b := signedInAs(t, api, runReaderEmail)
	rec = b.get(page + "/output.txt")
	if rec.Code != http.StatusOK || rec.Body.String() != "PLAY [all]\nfatal: <boom>\n" ||
		rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="run-`+done.id+`.txt"` {
		t.Errorf("GET the output as text: %d, %q, %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Disposition"))
	}
	rec = b.get(page + "/status")
	if body := rec.Body.String(); !strings.HasPrefix(body, `<section id="run-status"`) || strings.Contains(body, "<html") {
		t.Errorf("GET the run's status: %.80s, want the status's section alone", body)
	}

	// A run that doesn't exist is the 404 page; the member may not read
	// runs.
	checkPage(t, "GET a run that doesn't exist", b.get(runURL(lab, "run-nope")), http.StatusNotFound, "Page not found")
	checkPage(t, "GET a run, as a member", signedInAs(t, api, memberEmail).get(page), http.StatusForbidden, runsNotAllowed)
}

func TestCancelRun(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, _, _ := withRunsLab(api)
	active := api.addRun(lab, ping, modeRun, runRunning)
	admin := signedInAs(t, api, adminEmail)
	page := runURL(lab, active.id)

	checkRedirect(t, "POST Cancel run", admin.post(page+"/cancel", nil), page)
	if active.status != runCancelled {
		t.Errorf("POST Cancel run: the run is %s, want cancelled", active.status)
	}
	checkPage(t, "GET the run after it", admin.get(page), http.StatusOK, "Run cancelled.", "Cancelled")

	// A run that has finished says so.
	checkRedirect(t, "POST Cancel run again", admin.post(page+"/cancel", nil), page)
	checkPage(t, "GET the run after it", admin.get(page), http.StatusOK, "The run has finished.", "There's nothing to cancel.")

	// The reader may not cancel, without a call.
	calls := len(callsOf(api, http.MethodPost, runAPIPath(lab.id, active.id)+"/cancel"))
	checkPage(t, "POST Cancel run, as a reader", signedInAs(t, api, runReaderEmail).post(page+"/cancel", nil), http.StatusForbidden, cancelRunNotAllowed)
	if len(callsOf(api, http.MethodPost, runAPIPath(lab.id, active.id)+"/cancel")) != calls {
		t.Error("POST Cancel run, as a reader: a call of the API, want none")
	}
}

func TestRunStreams(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, greet, ping, _, _ := withRunsLab(api)
	done := api.addRun(lab, ping, modeRun, runSucceeded, "PLAY [all]\n", "ok: <vm-1>\n")
	other := api.addRun(lab, greet, modeRun, runSucceeded)
	token := api.signIn(adminEmail)

	// The output replays as chunks, each escaped, with the API's IDs, and
	// resumes after Last-Event-ID; its end closes the page's stream.
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = token
	rec := b.getStream(runURL(lab, done.id)+"/output", nil)
	events := streamEvents(rec)
	want := []string{
		"id: 1\nevent: output\ndata: <span>PLAY [all]\ndata: </span>",
		"id: 2\nevent: output\ndata: <span>ok: &lt;vm-1&gt;\ndata: </span>",
		"id: 2\nevent: done\ndata: end",
	}
	if strings.Join(events, "|") != strings.Join(want, "|") {
		t.Errorf("GET the output's stream: the events\n%q\nwant\n%q", events, want)
	}
	events = streamEvents(b.getStream(runURL(lab, done.id)+"/output", map[string]string{"Last-Event-ID": "1"}))
	if len(events) != 2 || !strings.HasPrefix(events[0], "id: 2\n") {
		t.Errorf("GET the output's stream after 1: %q, want chunk 2, then the end", events)
	}

	// The status follows the events of the project's runs, of which it
	// sends only the run's: as run while it's active, and as finished
	// once it has finished. A stream that the browser opens starts with a
	// reset, which fetches the status that the page may have missed; one
	// that it resumes doesn't.
	runJSON := func(r *fakeRun) string {
		b, _ := json.Marshal(map[string]any{"project_id": lab.id, "resource": r.json(false)})
		return string(b)
	}
	running := *done
	running.status, running.finished, running.exitCode = runRunning, nil, nil
	h := streamingEvents(api, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("project_id") != lab.id || q.Get("type") != "playbook_run." {
			t.Errorf("GET the run's events: the API got the query %v", q)
		}
		startFakeStream(w)
		writeFrame(w, "id: e1-1\nevent: playbook_run.updated\ndata: "+runJSON(other)+"\n\n")
		writeFrame(w, "id: e1-2\nevent: playbook_run.updated\ndata: "+runJSON(&running)+"\n\n")
		writeFrame(w, "id: e1-3\nevent: playbook_run.updated\ndata: "+runJSON(done)+"\n\n")
	})
	b = newBrowser(t, Config{}, h, nil)
	b.cookies[sessionCookie] = token
	events = streamEvents(b.getStream(runURL(lab, done.id)+"/events", nil))
	if len(events) != 3 || events[0] != "event: reset\ndata: fresh" || !strings.HasPrefix(events[1], "id: e1-2\nevent: run\n") ||
		!strings.HasPrefix(events[2], "id: e1-3\nevent: finished\n") || !strings.Contains(events[1], "Running") || !strings.Contains(events[2], "Succeeded") {
		t.Errorf("GET the run's events: %q, want a reset, then the run running, then finished", events)
	}
	if events := streamEvents(b.getStream(runURL(lab, done.id)+"/events", map[string]string{"Last-Event-ID": "e1-1"})); len(events) != 2 {
		t.Errorf("GET the run's events after e1-1: %q, want the two, without a reset", events)
	}

	// Those who may not read runs get the end of the stream, at once.
	b = newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	if events := streamEvents(b.getStream(runURL(lab, done.id)+"/output", nil)); len(events) != 1 || events[0] != "event: ended\ndata: not_allowed" {
		t.Errorf("GET the output's stream, as a member: %q, want ended", events)
	}
}

// TestRunsFlow is the issue's flow: start a run of a playbook, see its
// output, and download it; and cancel a long run.
func TestRunsFlow(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, srv1, _ := withRunsLab(api)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(playbookURL(lab, ping.id))
	checkHTML(t, "GET Ping", rec, `<a href="/projects/`+lab.id+`/playbooks/`+ping.id+`/run" class="btn btn-primary">Run playbook</a>`,
		`<a href="`+runsURL(lab)+`?playbook_id=`+ping.id+`" class="btn btn-secondary">Runs</a>`)
	form := "/projects/" + lab.id + "/playbooks/" + ping.id + "/run"
	key := between(admin.get(form).Body.String(), `name="idempotency_key" value="`, `"`)
	rec = admin.postValues(form, url.Values{"idempotency_key": {key}, "mode": {"run"}, "server_id": {srv1.id}})
	run := lab.runs[0]
	checkRedirect(t, "start", rec, runURL(lab, run.id))
	checkPage(t, "the run's page", admin.get(runURL(lab, run.id)), http.StatusOK, "Run started.", "Apply of Ping.", "Queued")

	run.status, run.chunks = runSucceeded, []string{"ok: [vm-1]\n"}
	checkPage(t, "the run's page, once it has finished", admin.get(runURL(lab, run.id)), http.StatusOK, "ok: [vm-1]")
	if body := admin.get(runURL(lab, run.id) + "/output.txt").Body.String(); body != "ok: [vm-1]\n" {
		t.Errorf("the download: %q", body)
	}

	long := api.addRun(lab, ping, modeRun, runRunning)
	checkRedirect(t, "cancel", admin.post(runURL(lab, long.id)+"/cancel", nil), runURL(lab, long.id))
	if long.status != runCancelled {
		t.Errorf("cancel: %s, want cancelled", long.status)
	}
}
