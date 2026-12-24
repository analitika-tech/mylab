package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The users of the commands lab: a commander, who may run commands on the
// servers, and read the servers and the variables; and an operator, who
// may read the servers only.
const (
	commanderEmail = "commander@lab.test"
	commander      = "commander"
)

// withCommandsLab returns the lab, with two servers, vm-1 and vm-2, the
// variables TOKEN, secret, and REGION, which the platform has too, and the
// platform's SMTP_HOST; the commander's and the operator's roles, and the
// member as a maintainer, who may change the project but not its members.
func withCommandsLab(api *fakeAPI) (lab *fakeProject, vm1, vm2 *fakeServer) {
	api.addUser(commanderEmail, "Cora Commander", "")
	api.addUser(operatorEmail, "Otto Operator", "")
	api.addRole(commander, "project", []string{"project.read", "servers.read", "servers.exec", "variables.read", "members.read"})
	api.addRole(operator, "project", []string{"project.read", "servers.read"})
	lab = api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, commanderEmail: {commander}, operatorEmail: {operator},
	})
	key := api.addSSHKey(lab, "lab", "ed25519")
	api.addHost("10.0.0.11", "vm-1", "ssh-ed25519")
	api.addHost("10.0.0.12", "vm-2", "ssh-ed25519")
	vm1 = api.addServer(lab, "vm-1", "10.0.0.11", key)
	vm2 = api.addServer(lab, "vm-2", "10.0.0.12", key)
	api.addVariable(lab, "TOKEN", "s3cret-value", true)
	api.addVariable(lab, "REGION", "eu-1", false)
	api.addVariable(api.platform, "REGION", "eu-0", false)
	api.addVariable(api.platform, "SMTP_HOST", "smtp.lab.test", false)
	return lab, vm1, vm2
}

// commandsURL returns the path of the lab's server commands.
func commandsURL(p *fakeProject) string { return "/projects/" + p.id + "/server-commands" }

// postCommand posts form to the lab's server commands, as the form's
// script does, accepting a stream, from the UI's own page.
func (b *browser) postCommand(p *fakeProject, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	req := postForm(b.t, commandsURL(p), form)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Origin", "http://example.com")
	return b.do(req)
}

// eventsNamed returns the data of rec's events named name, in order.
func eventsNamed(rec *httptest.ResponseRecorder, name string) []string {
	var data []string
	for _, block := range streamEvents(rec) {
		var event, lines []string
		for line := range strings.SplitSeq(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				event = append(event, strings.TrimPrefix(line, "event: "))
			case strings.HasPrefix(line, "data: "):
				lines = append(lines, strings.TrimPrefix(line, "data: "))
			}
		}
		if len(event) == 1 && event[0] == name {
			data = append(data, strings.Join(lines, "\n"))
		}
	}
	return data
}

func TestServerCommandsNavigation(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, _ := withCommandsLab(api)

	// A holder of servers.exec has Server commands after Servers, and
	// each server's row has Run a command.
	rec := signedInAs(t, api, commanderEmail).get("/projects/" + lab.id + "/servers")
	checkPage(t, "GET the servers, as the commander", rec, http.StatusOK)
	body := rec.Body.String()
	servers, commands := strings.Index(body, ` Servers</a>`), strings.Index(body, ` Server commands</a>`)
	if servers < 0 || commands < servers {
		t.Errorf("GET the servers, as the commander: Server commands isn't after Servers in the side navigation")
	}
	checkHTML(t, "GET the servers, as the commander", rec,
		`<a href="`+commandsURL(lab)+`?server_id=`+vm1.id+`" class="btn btn-sm btn-ghost">Run a command<span class="sr-only"> on vm-1</span></a>`)

	// An operator has neither, and the form is the 403 page.
	operatorB := signedInAs(t, api, operatorEmail)
	rec = operatorB.get("/projects/" + lab.id + "/servers")
	if b := rec.Body.String(); strings.Contains(b, "Server commands") || strings.Contains(b, "Run a command") {
		t.Errorf("GET the servers, as the operator: the page links to the server commands")
	}
	for _, path := range []string{commandsURL(lab), commandsURL(lab) + "/history"} {
		rec = operatorB.get(path)
		checkPage(t, "GET "+path+", as the operator", rec, http.StatusForbidden, "Not allowed", serverCommandsNotAllowed)
	}
	rec = operatorB.postCommand(lab, url.Values{"command": {"id -u"}, "all": {"true"}})
	checkPage(t, "POST a command, as the operator", rec, http.StatusForbidden, serverCommandsNotAllowed)
	if calls := api.callsTo("/projects/" + lab.id + "/server-execs"); len(calls) != 0 {
		t.Errorf("the operator's pages called the commands: %v", calls)
	}
}

func TestServerCommandForm(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2 := withCommandsLab(api)
	b := signedInAs(t, api, commanderEmail)

	// The servers, with All, the command, Run as root, on, and the time
	// limit; the variables that ${NAME} may use, a secret's without its
	// value, and the platform's that the project doesn't override; and
	// the page's script, whose status says that it needs it.
	rec := b.get(commandsURL(lab) + "?server_id=" + vm2.id)
	checkPage(t, "GET the form", rec, http.StatusOK, "Server commands")
	checkHTML(t, "GET the form", rec,
		`<a href="`+commandsURL(lab)+`" class="sidenav-link" aria-current="page">`,
		`<input id="server-all" name="all" value="true" type="checkbox" class="peer checkbox" aria-describedby="server-all-hint">`,
		`<input id="server-`+vm1.id+`" name="server_id" value="`+vm1.id+`" type="checkbox" class="peer checkbox" aria-describedby="server-`+vm1.id+`-hint">`,
		`<input id="server-`+vm2.id+`" name="server_id" value="`+vm2.id+`" type="checkbox" class="peer checkbox" checked aria-describedby="server-`+vm2.id+`-hint">`,
		`<p id="server-`+vm1.id+`-hint" class="helper">root@10.0.0.11:22</p>`, "and isn't kept",
		`<textarea id="command" name="command" rows="4" class="field font-mono text-code-02" spellcheck="false" autocapitalize="none" required`,
		`<input id="root" name="root" value="true" type="checkbox" class="peer checkbox" checked aria-describedby="root-hint">`,
		`inputmode="numeric"`, `<code class="font-mono text-code-02 wrap-anywhere">${TOKEN}</code> <span class="tag tag-sm">Secret</span>`,
		`<code class="font-mono text-code-02 wrap-anywhere">${SMTP_HOST}</code> <span class="tag tag-sm">Platform</span>`,
		`<p class="helper" role="status" data-status>Running a command needs the page's script.</p>`,
		`src="`+staticPath("server-command.js")+`"`, `<dialog class="dialog" aria-labelledby="confirm-title" data-confirm>`,
		`<a href="`+commandsURL(lab)+`/history" class="btn btn-secondary">History</a>`)
	if body := rec.Body.String(); strings.Contains(body, "s3cret-value") || strings.Count(body, "${REGION}") != 1 {
		t.Errorf("GET the form: a secret's value, or REGION not once:\n%s", body)
	}

	// Off: the form says so, and can't be sent.
	api.mu.Lock()
	lab.serverExec = serverExecOff
	api.mu.Unlock()
	rec = b.get(commandsURL(lab))
	checkPage(t, "GET the form, off", rec, http.StatusOK, "Commands are off.")
	checkHTML(t, "GET the form, off", rec, `<fieldset class="space-y-8" disabled>`,
		`<button type="submit" class="btn btn-primary" data-run disabled>Run</button>`)

	// Reads: Run as root is off, and can't be turned on.
	api.mu.Lock()
	lab.serverExec = serverExecReads
	api.mu.Unlock()
	rec = b.get(commandsURL(lab))
	checkHTML(t, "GET the form, reads", rec,
		`<input id="root" name="root" value="true" type="checkbox" class="peer checkbox" disabled aria-describedby="root-hint">`,
		"allow commands only as each server&#39;s SSH user")
	if strings.Contains(rec.Body.String(), "Commands are off.") || strings.Contains(rec.Body.String(), "<fieldset class=\"space-y-8\" disabled>") {
		t.Error("GET the form, reads: the form is disabled")
	}

	// Without servers.read nor variables.read, the form says why it
	// lists neither, and can still run on all the servers.
	api.addRole("runner", "project", []string{"project.read", "servers.exec"})
	api.mu.Lock()
	lab.serverExec = ""
	lab.roles[operatorEmail] = []string{"runner"}
	api.mu.Unlock()
	rec = signedInAs(t, api, operatorEmail).get(commandsURL(lab))
	checkPage(t, "GET the form, as a runner", rec, http.StatusOK, "requires the permission servers.read",
		"requires the permission variables.read")
	if strings.Contains(rec.Body.String(), `name="server_id"`) {
		t.Error("GET the form, as a runner: it lists the servers")
	}
}

func TestRunServerCommand(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2 := withCommandsLab(api)
	b := signedInAs(t, api, commanderEmail)

	// The command, its servers, in the form's order, as root, with its
	// time limit, goes to the API with the browser's Origin; its stream
	// comes back as the page's events, each a fragment, with the API's
	// IDs: the servers, each line after its server's name, in its color,
	// and escaped, each result, then the end.
	rec := b.postCommand(lab, url.Values{"command": {"echo <b>hi</b> ${TOKEN} ${REGION}"}, "server_id": {vm2.id, vm1.id},
		"root": {"true"}, "timeout_seconds": {" 60 "}})
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("POST a command: %d %s\n%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	calls := api.callsTo("/projects/" + lab.id + "/server-execs")
	if len(calls) != 1 || calls[0].method != http.MethodPost || calls[0].header.Get("Origin") != "http://example.com" ||
		calls[0].header.Get("Accept") != "text/event-stream" {
		t.Fatalf("POST a command: the calls %v", calls)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(calls[0].body), &sent); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"command": "echo <b>hi</b> ${TOKEN} ${REGION}", "server_ids": []any{vm2.id, vm1.id}, "timeout_seconds": float64(60)}
	if len(sent) != len(want) || sent["command"] != want["command"] || sent["timeout_seconds"] != want["timeout_seconds"] ||
		!slices.Equal(sent["server_ids"].([]any), want["server_ids"].([]any)) {
		t.Errorf("POST a command: the body %v, want %v", sent, want)
	}
	started := eventsNamed(rec, execStartedEvent)
	if len(started) != 1 || !strings.Contains(started[0], `data-state="running"`) ||
		!strings.Contains(started[0], `data-results-path="`+commandsURL(lab)+`/exec-`) ||
		!strings.Contains(started[0], `<tr data-server-row="`+vm1.id+`"><td class="font-mono text-code-02 font-semibold wrap-anywhere text-accent">vm-1</td>`) ||
		!strings.Contains(started[0], `<tr data-server-row="`+vm2.id+`"><td class="font-mono text-code-02 font-semibold wrap-anywhere text-info">vm-2</td>`) ||
		!strings.Contains(started[0], "Running on 2 servers.") {
		t.Errorf("POST a command: the started events %q", started)
	}
	lines := eventsNamed(rec, execOutputEvent)
	if len(lines) != 2 || !strings.Contains(lines[0], `data-server="`+vm1.id+`"><span class="font-semibold text-accent">vm-1</span>`) ||
		!strings.Contains(lines[0], "&lt;b&gt;hi&lt;/b&gt; [masked:TOKEN] value-of-REGION") || strings.Contains(lines[0], "<b>") {
		t.Errorf("POST a command: the lines %q", lines)
	}
	results := eventsNamed(rec, execResultEvent)
	if len(results) != 2 || !strings.HasPrefix(results[0], `<tr data-server-row="`+vm1.id+`">`) || !strings.Contains(results[0], "Exit code 0") {
		t.Errorf("POST a command: the results %q", results)
	}
	ended := eventsNamed(rec, execEndedEvent)
	if len(ended) != 1 || !strings.Contains(ended[0], `data-state="ended"`) || !strings.Contains(ended[0], "Every server&#39;s command ended on its own.") {
		t.Errorf("POST a command: the ended events %q", ended)
	}
	if !strings.Contains(rec.Body.String(), "id: 1\nevent: "+execStartedEvent) {
		t.Errorf("POST a command: the events don't have the API's IDs:\n%s", rec.Body)
	}

	// All, as the SSH user, without a time limit, sends all and no_root;
	// a line of stderr is err's, and an exit code that isn't 0 failed.
	rec = b.postCommand(lab, url.Values{"command": {"err oops"}, "all": {"true"}, "server_id": {vm1.id, vm2.id}})
	calls = api.callsTo("/projects/" + lab.id + "/server-execs")
	if got := calls[len(calls)-1].body; got != `{"command":"err oops","all":true,"no_root":true}` {
		t.Errorf("POST all, as the SSH user: the body %s", got)
	}
	if lines := eventsNamed(rec, execOutputEvent); len(lines) != 2 || !strings.Contains(lines[0], `<span class="text-warning">err</span>`) {
		t.Errorf("POST all, as the SSH user: the lines %q", lines)
	}
	rec = b.postCommand(lab, url.Values{"command": {"fail 3"}, "server_id": {vm1.id}, "root": {"true"}})
	if results := eventsNamed(rec, execResultEvent); len(results) != 1 || !strings.Contains(results[0], "Exit code 3") ||
		!strings.Contains(results[0], "text-danger") {
		t.Errorf("POST fail 3: the results %q", results)
	}
}

func TestRunServerCommandRefused(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, _ := withCommandsLab(api)
	b := signedInAs(t, api, commanderEmail)
	execs := "/projects/" + lab.id + "/server-execs"

	for _, tc := range []struct {
		name    string
		setting string
		form    url.Values
		want    string
		called  bool
	}{
		{"off", serverExecOff, url.Values{"command": {"id -u"}, "all": {"true"}},
			"The project&#39;s server_exec setting is off: no command runs on its servers, until an owner changes it.", true},
		{"reads, as root", serverExecReads, url.Values{"command": {"id -u"}, "all": {"true"}, "root": {"true"}},
			"The project&#39;s server_exec setting is reads", true},
		{"no servers", "", url.Values{"command": {"id -u"}}, "Give the servers to run the command on, or all.", true},
		{"a missing variable", "", url.Values{"command": {"echo ${NOPE}"}, "server_id": {vm1.id}},
			"The variables that the command references aren&#39;t set: NOPE.", true},
		{"a time limit that isn't one", "", url.Values{"command": {"id -u"}, "all": {"true"}, "timeout_seconds": {"5m"}},
			"Time limit must be a number of seconds, from 1 to 3600.", false},
	} {
		api.mu.Lock()
		lab.serverExec = tc.setting
		api.mu.Unlock()
		before := len(api.callsTo(execs))
		rec := b.postCommand(lab, tc.form)
		refused := eventsNamed(rec, execRefusedEvent)
		if rec.Code != http.StatusOK || len(refused) != 1 || !strings.Contains(refused[0], "Command not run.") ||
			!strings.Contains(refused[0], tc.want) || len(streamEvents(rec)) != 1 {
			t.Errorf("POST %s: %d, the events %q, want one refusal with %q", tc.name, rec.Code, streamEvents(rec), tc.want)
		}
		if called := len(api.callsTo(execs)) > before; called != tc.called {
			t.Errorf("POST %s: called the API %v, want %v", tc.name, called, tc.called)
		}
	}

	// A post without the script, which doesn't accept a stream, renders
	// the form again, filled in, with a notice.
	api.mu.Lock()
	lab.serverExec = ""
	api.mu.Unlock()
	rec := b.post(commandsURL(lab), map[string]string{"command": "uptime", "server_id": vm1.id})
	checkPage(t, "POST without the script", rec, http.StatusBadRequest, "Command not run.", "let the page run scripts")
	checkHTML(t, "POST without the script", rec, ">\nuptime</textarea>",
		`<input id="server-`+vm1.id+`" name="server_id" value="`+vm1.id+`" type="checkbox" class="peer checkbox" checked`)

	// A post from another site is refused before the UI's route, and so
	// is a stream that the API refuses for its Origin.
	req := postForm(t, commandsURL(lab), url.Values{"command": {"id -u"}, "all": {"true"}})
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	before := len(api.callsTo(execs))
	if rec := b.do(req); rec.Code != http.StatusForbidden {
		t.Errorf("POST from another site: %d, want 403", rec.Code)
	}
	req = postForm(t, commandsURL(lab), url.Values{"command": {"id -u"}, "all": {"true"}})
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Del("Sec-Fetch-Site")
	req.Header.Set("Origin", "http://evil.example")
	if rec := b.do(req); rec.Code != http.StatusForbidden {
		t.Errorf("POST with another Origin: %d, want 403", rec.Code)
	}
	if after := len(api.callsTo(execs)); after != before {
		t.Errorf("the posts from another site called the API %d times", after-before)
	}

	// An ended session ends the stream for good, which loads the page.
	api.mu.Lock()
	signedOut := b.cookies[sessionCookie]
	api.mu.Unlock()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == apiPath+execs {
			writeUnauthenticated(w)
			return
		}
		api.ServeHTTP(w, r)
	})
	ended := newBrowser(t, Config{}, h, nil)
	ended.cookies[sessionCookie] = signedOut
	rec = ended.postCommand(lab, url.Values{"command": {"id -u"}, "all": {"true"}})
	if got := eventsNamed(rec, liveEnded); len(got) != 1 || got[0] != sessionEnded {
		t.Errorf("POST with an ended session: the events %q", streamEvents(rec))
	}
}

// flushRecorder is a ResponseRecorder that's safe to read while the
// handler writes, and that says when its body first holds a text.
type flushRecorder struct {
	*httptest.ResponseRecorder
	mu   sync.Mutex
	want string
	seen chan struct{}
	once sync.Once
}

func (r *flushRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, err := r.ResponseRecorder.Write(b)
	if strings.Contains(r.Body.String(), r.want) {
		r.once.Do(func() { close(r.seen) })
	}
	return n, err
}

func (r *flushRecorder) Flush() {}

func TestStopServerCommand(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2 := withCommandsLab(api)
	b := signedInAs(t, api, commanderEmail)

	// Stop ends the browser's request, which ends the API's stream, and
	// cancels the command on each server; its results then show that.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := postForm(t, commandsURL(lab), url.Values{"command": {"sleep 60"}, "server_id": {vm1.id, vm2.id}, "root": {"true"}})
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cookie", sessionCookie+"="+b.cookies[sessionCookie])
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), want: "sleeping", seen: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.h.ServeHTTP(rec, req)
	}()
	select {
	case <-rec.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the command's line never came")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream didn't end with the request")
	}
	api.mu.Lock()
	e := lab.execs[len(lab.execs)-1]
	reason := e.endReason
	api.mu.Unlock()
	if reason != "client_closed" {
		t.Errorf("Stop: the command ended with %q, want client_closed", reason)
	}
	rec2 := b.get(commandsURL(lab) + "/" + e.id + "/results")
	checkPage(t, "GET the results", rec2, http.StatusOK, "Stopped", "Cancelled", "by Stop or by leaving the page")
	checkHTML(t, "GET the results", rec2, `data-state="ended"`)
	if strings.Contains(rec2.Body.String(), "<html") {
		t.Error("GET the results: it's a page, not a fragment")
	}
}

func TestServerCommandHistory(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2 := withCommandsLab(api)
	mine := api.addExec(lab, commanderEmail, "df -h /\nuptime", fakeCreated, vm1, vm2)
	theirs := api.addExec(lab, adminEmail, "id -u", fakeCreated.Add(time.Hour), vm2)
	history := commandsURL(lab) + "/history"

	// The commander sees their own, with Run again, and no user filter.
	b := signedInAs(t, api, commanderEmail)
	rec := b.get(history)
	checkPage(t, "GET the history, as the commander", rec, http.StatusOK, "Your commands on the project")
	checkHTML(t, "GET the history, as the commander", rec,
		`<a href="`+commandsURL(lab)+`/`+mine.id+`" class="link font-mono text-code-02">df -h / …</a>`,
		`<a href="`+commandsURL(lab)+`?again=`+mine.id+`" class="btn btn-sm btn-ghost">Run again`, "2 exit code 0",
		`<option value="`+vm1.id+`">vm-1</option>`)
	if rows := tableRows(rec); len(rows) != 1 || strings.Contains(rec.Body.String(), `name="user_id"`) {
		t.Errorf("GET the history, as the commander: rows %q", rows)
	}
	if q := api.callsTo("/projects/" + lab.id + "/server-execs"); q[len(q)-1].query != "limit=50" {
		t.Errorf("GET the history: the query %q", q[len(q)-1].query)
	}
	rec = b.get(history + "?server_id=" + vm1.id)
	if q := api.callsTo("/projects/" + lab.id + "/server-execs"); q[len(q)-1].query != "limit=50&server_id="+vm1.id {
		t.Errorf("GET the history by server: the query %q", q[len(q)-1].query)
	}
	checkHTML(t, "GET the history by server", rec, `<option value="`+vm1.id+`" selected>vm-1</option>`, ">Clear</a>")

	// Another's command is the 404 page, and their own is its record.
	rec = b.get(commandsURL(lab) + "/" + theirs.id)
	checkPage(t, "GET another's command", rec, http.StatusNotFound)
	rec = b.get(commandsURL(lab) + "/" + mine.id)
	checkPage(t, "GET the commander's command", rec, http.StatusOK, "Server command", "You", "300 seconds", "3s",
		"root", "Finished")
	checkHTML(t, "GET the commander's command", rec, "df -h /\nuptime</pre>",
		`<a href="`+commandsURL(lab)+`?again=`+mine.id+`" class="btn btn-primary">Run again</a>`)

	// A holder of members.manage sees everyone's, with who ran each.
	rec = signedInAs(t, api, adminEmail).get(history)
	checkPage(t, "GET the history, as the admin", rec, http.StatusOK, "Everyone's commands")
	checkHTML(t, "GET the history, as the admin", rec, `<option value="`+fakeUserID(commanderEmail)+`">Cora Commander</option>`)
	if rows := tableRows(rec); len(rows) != 2 || !strings.Contains(rows[0], "You") || !strings.Contains(rows[1], "Cora Commander") {
		t.Errorf("GET the history, as the admin: rows %q", rows)
	}

	// Run again fills the form in: the servers, the command, as root,
	// and the time limit.
	rec = b.get(commandsURL(lab) + "?again=" + mine.id)
	checkHTML(t, "GET Run again", rec, ">\ndf -h /\nuptime</textarea>", `value="300"`,
		`<input id="server-`+vm1.id+`" name="server_id" value="`+vm1.id+`" type="checkbox" class="peer checkbox" checked`,
		`<input id="server-`+vm2.id+`" name="server_id" value="`+vm2.id+`" type="checkbox" class="peer checkbox" checked`,
		`<input id="root" name="root" value="true" type="checkbox" class="peer checkbox" checked`)
	rec = b.get(commandsURL(lab) + "?again=" + theirs.id)
	checkHTML(t, "GET Run again of another's", rec, "The command can&#39;t be filled in.")
}

func TestServerExecSetting(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _ := withCommandsLab(api)
	settings := "/projects/" + lab.id + "/settings"

	// A holder of members.manage has the setting's radio buttons, and
	// changes it with the name and the description.
	admin := signedInAs(t, api, adminEmail)
	rec := admin.get(settings)
	checkHTML(t, "GET the settings, as the admin", rec, `<legend class="label mb-0">Server commands</legend>`,
		`id="server_exec-on" name="server_exec" value="on"`, `checked`)
	rec = admin.post(settings, map[string]string{"name": "Lab", "description": "", "server_exec": serverExecOff})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the settings, as the admin: %d\n%s", rec.Code, rec.Body)
	}
	calls := api.callsTo("/projects/" + lab.id)
	if got := calls[len(calls)-1].body; got != `{"name":"Lab","description":"","server_exec":"off"}` {
		t.Errorf("POST the settings, as the admin: the body %s", got)
	}

	// A maintainer sees it as it is, and their post doesn't send it.
	member := signedInAs(t, api, memberEmail)
	rec = member.get(settings)
	checkPage(t, "GET the settings, as a maintainer", rec, http.StatusOK, "Only someone who holds members.manage")
	checkHTML(t, "GET the settings, as a maintainer", rec,
		`<dt class="label">Server commands</dt><dd class="text-body-compact-01 wrap-anywhere">Off</dd>`)
	if strings.Contains(rec.Body.String(), `name="server_exec"`) {
		t.Error("GET the settings, as a maintainer: the setting's radio buttons")
	}
	rec = member.post(settings, map[string]string{"name": "Lab", "description": "", "server_exec": serverExecOn})
	calls = api.callsTo("/projects/" + lab.id)
	if got := calls[len(calls)-1].body; rec.Code != http.StatusSeeOther || got != `{"name":"Lab","description":""}` {
		t.Errorf("POST the settings, as a maintainer: %d, the body %s", rec.Code, got)
	}
}
