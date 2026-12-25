package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// deployerEmail holds deployer, a custom role that reads and updates
// stacks, without deploying them, removing them or reading deployments.
const (
	deployerEmail = "dana@lab.test"
	deployer      = "stack-editor"
)

func deploymentURL(p *fakeProject, id string) string {
	return "/projects/" + p.id + "/deployments/" + id
}

// withDeploymentsLab is withStacksLab, with the stack editor.
func withDeploymentsLab(api *fakeAPI) (*fakeProject, *fakeStack) {
	lab, hello := withStacksLab(api)
	api.addUser(deployerEmail, "Dana Editor", "")
	api.addRole(deployer, "project", []string{"project.read", "stacks.read", "stacks.update"})
	lab.roles[deployerEmail] = []string{deployer}
	return lab, hello
}

// postedJSON returns the body of the last call of method to path that api
// got, decoded, with the call.
func postedJSON(t *testing.T, api *fakeAPI, method, path string) (map[string]any, fakeCall) {
	t.Helper()
	calls := callsOf(api, method, path)
	if len(calls) == 0 {
		t.Fatalf("%s %s: no call", method, path)
	}
	call := calls[len(calls)-1]
	var body map[string]any
	_ = json.Unmarshal([]byte(call.body), &body)
	return body, call
}

func TestDeployStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)

	// The stack's page has its deployment's section: never deployed, and
	// the form that deploys revision 1, with its key, once.
	rec := admin.get(page)
	checkPage(t, "GET the stack", rec, http.StatusOK, "The stack has never been deployed.", "Deploy revision 1")
	checkHTML(t, "GET the stack", rec, `<a href="`+page+`/deployments" class="link">All deployments</a>`,
		`<form method="post" action="`+page+`/deploy" class="panel space-y-4 p-4"><input type="hidden" name="idempotency_key" value="`,
		`<input type="hidden" name="expected_revision" value="1">`, `data-busy="Deploying…"`)
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))

	// Deploy sends the key, and the revision, and goes to the deployment.
	rec = admin.postValues(page+"/deploy", url.Values{"idempotency_key": {key}, "expected_revision": {"1"}})
	if len(lab.deployments) != 1 {
		t.Fatalf("POST Deploy: %d deployments, want 1", len(lab.deployments))
	}
	d := lab.deployments[0]
	checkRedirect(t, "POST Deploy", rec, deploymentURL(lab, d.id))
	body, call := postedJSON(t, api, http.MethodPost, deploymentsAPIPath(lab.id, hello.id))
	if call.header.Get("Idempotency-Key") != key || body["expected_revision"] != float64(1) {
		t.Errorf("POST Deploy: the API got %s, with the key %q", call.body, call.header.Get("Idempotency-Key"))
	}
	checkPage(t, "GET the deployment", admin.get(deploymentURL(lab, d.id)), http.StatusOK, "Deployment started.", "Deploy of revision 1.")

	// The same post again is the same deployment.
	checkRedirect(t, "POST Deploy again", admin.postValues(page+"/deploy", url.Values{"idempotency_key": {key}, "expected_revision": {"1"}}),
		deploymentURL(lab, d.id))
	if len(lab.deployments) != 1 {
		t.Errorf("POST Deploy again: %d deployments, want 1", len(lab.deployments))
	}

	// The page shows the latest deployment; another, while it's queued,
	// links to it.
	rec = admin.get(page)
	checkPage(t, "GET the stack while it deploys", rec, http.StatusOK, "Latest deployment", "Queued")
	checkHTML(t, "GET the stack while it deploys", rec, `<a href="`+deploymentURL(lab, d.id)+`" class="link">Deploy of revision 1</a>`)
	// A user who may deploy, but not cancel, can't replace it (DEP-10).
	api.addUser("deployer@lab.test", "Deployer", "")
	api.addRole("deployer", "project", []string{"project.read", "stacks.read", "deployments.read", "deployments.create"})
	api.mu.Lock()
	lab.roles["deployer@lab.test"] = []string{"deployer"}
	api.mu.Unlock()
	other := newBrowser(t, Config{}, api, nil)
	other.cookies[sessionCookie] = api.signIn("deployer@lab.test")
	rec = other.postValues(page+"/deploy", url.Values{"idempotency_key": {"other"}, "expected_revision": {"1"}})
	checkPage(t, "POST Deploy while one is queued", rec, http.StatusConflict, "Not deployed.", "A deployment of the stack is queued or running")
	checkHTML(t, "POST Deploy while one is queued", rec, `<a href="`+deploymentURL(lab, d.id)+`" class="link">See the deployment in progress</a>`,
		`name="idempotency_key" value="other"`)

	// Once it has succeeded, the same revision redeploys.
	d.status = runSucceeded
	checkPage(t, "GET the stack once deployed", admin.get(page), http.StatusOK, "Redeploy revision 1", "Succeeded")

	// A revision saved since the page loaded: the form says so, links to
	// the comparison, and deploys the latest from then on.
	hello.addRevision(helloV2, "", "api", 0)
	rec = admin.postValues(page+"/deploy", url.Values{"idempotency_key": {"stale"}, "expected_revision": {"1"}})
	checkPage(t, "POST Deploy of a stale revision", rec, http.StatusConflict, "Not deployed.", "Another revision was saved since the page loaded",
		"Deploy revision 2")
	checkHTML(t, "POST Deploy of a stale revision", rec,
		`<a href="`+page+`/revisions/1" class="link">Compare the revision that you meant to deploy with the latest</a>`,
		`<input type="hidden" name="expected_revision" value="2">`)

	// No manager connected: nothing is created.
	lab.clusterDown = true
	rec = admin.postValues(page+"/deploy", url.Values{"idempotency_key": {"down"}, "expected_revision": {"2"}})
	checkPage(t, "POST Deploy without a manager", rec, http.StatusServiceUnavailable, "No manager of the project", "Nothing was saved.")
	lab.clusterDown = false

	// A variable that the file requires and the project lacks, with the
	// way to create it.
	hello.addRevision(helloV2+"      TARGET: ${TARGET}\n", "", "api", 0)
	rec = admin.postValues(page+"/deploy", url.Values{"idempotency_key": {"missing"}, "expected_revision": {"3"}})
	checkPage(t, "POST Deploy without a variable", rec, http.StatusUnprocessableEntity, "The Compose file requires variables that neither the project nor the platform has", "Missing variables")
	checkHTML(t, "POST Deploy without a variable", rec, `<a href="/projects/`+lab.id+`/variables/new?name=TARGET" class="link">Create variable`)
	if len(lab.deployments) != 1 {
		t.Errorf("POST Deploy refused: %d deployments, want 1", len(lab.deployments))
	}

	// The stack editor sees neither the section nor the form, and may not
	// deploy, without a call.
	e := signedInAs(t, api, deployerEmail)
	if body := e.get(page).Body.String(); strings.Contains(body, "Deploy revision") || strings.Contains(body, "All deployments") ||
		strings.Contains(body, "Remove from the cluster") {
		t.Error("GET the stack, as the editor: the deployment's section, or Remove, want neither")
	}
	calls := len(callsOf(api, http.MethodPost, deploymentsAPIPath(lab.id, hello.id)))
	checkPage(t, "POST Deploy, as the editor", e.postValues(page+"/deploy", url.Values{}), http.StatusForbidden, deployNotAllowed)
	if len(callsOf(api, http.MethodPost, deploymentsAPIPath(lab.id, hello.id))) != calls {
		t.Error("POST Deploy, as the editor: a call of the API, want none")
	}
}

func TestDeploymentPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	wk := api.addWorker(lab, lab.servers[0], nil)
	failed := api.addDeployment(lab, hello, actionDeploy, runFailed, wk.id, "[mylab] deploying <hello>\n",
		"[mylab] failed: worker_disconnected: the worker disconnected: the outcome is unknown\n")
	page := deploymentURL(lab, failed.id)
	admin := signedInAs(t, api, adminEmail)

	// A deployment that has finished shows its status, why it failed, its
	// worker, what it is, and its output, without a stream.
	rec := admin.get(page)
	checkPage(t, "GET a failed deployment", rec, http.StatusOK, "Deploy of revision 1.", "Why it failed",
		"The worker disconnected: the outcome is unknown.", "[mylab] deploying <hello>\n")
	checkHTML(t, "GET a failed deployment", rec, `<title>Deployment of hello · Lab · mylab</title>`,
		`<a href="`+stacksURL(lab)+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+stackURL(lab, hello)+`" class="link font-mono">hello</a>`,
		`<section id="deployment-status" sse-swap="deployment,finished" aria-live="polite" class="panel max-w-2xl p-4">`,
		`<span class="font-mono text-code-01 text-muted">worker_disconnected</span>`, ">42s</dd>",
		`<a href="/projects/`+lab.id+`/workers/`+wk.id+`" class="link">vm-1</a>`,
		`<a href="`+stackURL(lab, hello)+`/revisions/1" class="link">Revision 1</a>`,
		`<li class="tag font-mono">GREETING v2</li>`, `>15m 0s</dd>`,
		`<a href="`+page+`/output.txt" class="link" download>Download as text</a>`, `<copy-button for="deployment-output"`)
	for _, unwanted := range []string{"sse-connect", "htmx.min.js", "Cancel deployment"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("GET a failed deployment: the page has %s, want none", unwanted)
		}
	}

	// An active one follows its status and its output, and has Cancel.
	active := api.addDeployment(lab, hello, actionDeploy, runRunning, wk.id, "[mylab] deploying\n")
	rec = admin.get(deploymentURL(lab, active.id))
	checkHTML(t, "GET an active deployment", rec, `<script src="`+staticPath("vendor/htmx.min.js")+`" defer></script>`,
		`<div hx-ext="sse" sse-connect="`+deploymentURL(lab, active.id)+`/events" sse-close="finished">`,
		`<div hidden hx-trigger="sse:reset" hx-get="`+deploymentURL(lab, active.id)+`/status" hx-target="#deployment-status" hx-swap="outerHTML"></div>`,
		`<div hx-ext="sse" sse-connect="`+deploymentURL(lab, active.id)+`/output" sse-close="done">`,
		`<pre id="deployment-output" sse-swap="output" hx-swap="beforeend"`,
		`<form method="post" action="`+deploymentURL(lab, active.id)+`/cancel"><button type="submit" class="btn btn-danger-ghost">Cancel deployment</button></form>`)

	// The output downloads as text, and the status renders alone.
	rec = admin.get(page + "/output.txt")
	if rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), "the outcome is unknown\n") ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="deployment-`+failed.id+`.txt"` {
		t.Errorf("GET the output as text: %d, %q, %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Disposition"))
	}
	rec = admin.get(page + "/status")
	if body := rec.Body.String(); !strings.HasPrefix(body, `<section id="deployment-status"`) || strings.Contains(body, "<html") ||
		!strings.Contains(body, "worker_disconnected") {
		t.Errorf("GET the deployment's status: %.80s, want the status's section alone, with why it failed", body)
	}

	// A deployment that doesn't exist is the 404 page; the editor may not
	// read deployments.
	checkPage(t, "GET a deployment that doesn't exist", admin.get(deploymentURL(lab, "dep-nope")), http.StatusNotFound, "Page not found")
	checkPage(t, "GET a deployment, as the editor", signedInAs(t, api, deployerEmail).get(page), http.StatusForbidden, deploymentsNotAllowed)
}

func TestCancelDeployment(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	active := api.addDeployment(lab, hello, actionDeploy, runRunning, "")
	admin := signedInAs(t, api, adminEmail)
	page := deploymentURL(lab, active.id)

	checkRedirect(t, "POST Cancel deployment", admin.post(page+"/cancel", nil), page)
	if active.status != runCancelled {
		t.Errorf("POST Cancel deployment: it's %s, want cancelled", active.status)
	}
	checkPage(t, "GET the deployment after it", admin.get(page), http.StatusOK, "Deployment cancelled.", "Cancelled")
	checkRedirect(t, "POST Cancel deployment again", admin.post(page+"/cancel", nil), page)
	checkPage(t, "GET the deployment after it", admin.get(page), http.StatusOK, "The deployment has finished.")

	// The stack reader may not cancel, without a call.
	calls := len(callsOf(api, http.MethodPost, deploymentAPIPath(lab.id, active.id)+"/cancel"))
	checkPage(t, "POST Cancel deployment, as a reader", signedInAs(t, api, stackReaderEmail).post(page+"/cancel", nil),
		http.StatusForbidden, cancelDeploymentNotAllowed)
	if len(callsOf(api, http.MethodPost, deploymentAPIPath(lab.id, active.id)+"/cancel")) != calls {
		t.Error("POST Cancel deployment, as a reader: a call of the API, want none")
	}
}

func TestDeploymentStreams(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	wk := api.addWorker(lab, lab.servers[0], nil)
	done := api.addDeployment(lab, hello, actionDeploy, runFailed, wk.id, "Creating <web>\n", "[mylab] failed: timeout: the deploy took longer than 15m\n")
	other := api.addDeployment(lab, hello, actionDeploy, runSucceeded, wk.id)
	token := api.signIn(adminEmail)

	// The output replays, escaped, and ends.
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = token
	events := streamEvents(b.getStream(deploymentURL(lab, done.id)+"/output", nil))
	want := []string{
		"id: 1\nevent: output\ndata: <span>Creating &lt;web&gt;\ndata: </span>",
		"id: 2\nevent: output\ndata: <span>[mylab] failed: timeout: the deploy took longer than 15m\ndata: </span>",
		"id: 2\nevent: done\ndata: end",
	}
	if strings.Join(events, "|") != strings.Join(want, "|") {
		t.Errorf("GET the output's stream: the events\n%q\nwant\n%q", events, want)
	}

	// The status follows the project's deployments' events, of which it
	// sends only the deployment's, with its worker, and why it failed once
	// it has, after a reset, which fetches what the page may have missed.
	depJSON := func(d *fakeDeployment) string {
		b, _ := json.Marshal(map[string]any{"project_id": lab.id, "resource": d.json()})
		return string(b)
	}
	running := *done
	running.status, running.finished = runRunning, nil
	h := streamingEvents(api, func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("project_id") != lab.id || q.Get("type") != "deployment." {
			t.Errorf("GET the deployment's events: the API got the query %v", q)
		}
		startFakeStream(w)
		writeFrame(w, "id: e1-1\nevent: deployment.updated\ndata: "+depJSON(other)+"\n\n")
		writeFrame(w, "id: e1-2\nevent: deployment.updated\ndata: "+depJSON(&running)+"\n\n")
		writeFrame(w, "id: e1-3\nevent: deployment.updated\ndata: "+depJSON(done)+"\n\n")
	})
	b = newBrowser(t, Config{}, h, nil)
	b.cookies[sessionCookie] = token
	events = streamEvents(b.getStream(deploymentURL(lab, done.id)+"/events", nil))
	if len(events) != 3 || events[0] != "event: reset\ndata: fresh" || !strings.HasPrefix(events[1], "id: e1-2\nevent: deployment\n") ||
		!strings.HasPrefix(events[2], "id: e1-3\nevent: finished\n") || !strings.Contains(events[1], "Running") ||
		!strings.Contains(events[1], ">vm-1</a>") || !strings.Contains(events[2], "The deploy took longer than 15m.") {
		t.Errorf("GET the deployment's events: %q, want a reset, then it running, then failed, with why", events)
	}

	// The editor, who may not read deployments, gets the stream's end.
	b = newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(deployerEmail)
	if events := streamEvents(b.getStream(deploymentURL(lab, done.id)+"/output", nil)); len(events) != 1 || events[0] != "event: ended\ndata: not_allowed" {
		t.Errorf("GET the output's stream, as the editor: %q, want ended", events)
	}
}

func TestDeploymentList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := stackURL(lab, hello) + "/deployments"
	checkPage(t, "GET the deployments of a new stack", admin.get(list), http.StatusOK, "The stack has never been deployed.")

	first := api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	api.addDeployment(lab, hello, actionDeploy, runFailed, "")
	removal := api.addDeployment(lab, hello, actionRemove, runSucceeded, "")

	// Newest first, two a page in the fake, each linking to its page.
	rec := admin.get(list)
	checkPage(t, "GET the deployments", rec, http.StatusOK, "Deployments of")
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[0], `<a href="`+deploymentURL(lab, removal.id)+`" class="link">Removal from the cluster</a>`) ||
		!strings.Contains(rows[1], "Deploy of revision 1") || !strings.Contains(rows[1], "Failed") || !strings.Contains(rows[0], ">42s</td>") {
		t.Errorf("GET the deployments: %q, want the removal, then the failed deploy", rows)
	}
	next := html.UnescapeString(between(rec.Body.String(), `<a href="`+list+`?`, `" class="btn btn-secondary">Next page</a>`))
	if rows := tableRows(admin.get(list + "?" + next)); len(rows) != 1 || !strings.Contains(rows[0], first.id) {
		t.Errorf("GET the next page: %q, want the first deploy", rows)
	}

	// The filters go to the API.
	rows = tableRows(admin.get(list + "?status=succeeded&action=deploy"))
	if len(rows) != 1 || !strings.Contains(rows[0], first.id) {
		t.Errorf("GET the succeeded deploys: %q, want the first", rows)
	}
	if calls := callsOf(api, http.MethodGet, deploymentsAPIPath(lab.id, hello.id)); !strings.Contains(calls[len(calls)-1].query, "action=deploy") {
		t.Errorf("GET the succeeded deploys: the API got %q", calls[len(calls)-1].query)
	}
	checkPage(t, "GET the cancelled", admin.get(list+"?status=cancelled"), http.StatusOK, "No deployments match the filters.")
	checkPage(t, "GET the deployments, as the editor", signedInAs(t, api, deployerEmail).get(list), http.StatusForbidden, deploymentsNotAllowed)
}

func TestRestoreAndDeploy(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	hello.addRevision(helloV2, "", "api", 0)
	admin := signedInAs(t, api, adminEmail)
	page := stackURL(lab, hello) + "/revisions/1"

	rec := admin.get(page)
	checkPage(t, "GET revision 1", rec, http.StatusOK, "Restore and deploy saves it and deploys it", "Restore and deploy")
	checkHTML(t, "GET revision 1", rec, `<button type="submit" name="deploy" value="true" class="btn btn-secondary" data-busy="Deploying…">Restore and deploy</button>`)
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))

	// No manager: neither the revision nor the deployment.
	lab.clusterDown = true
	rec = admin.postValues(page+"/restore", url.Values{"idempotency_key": {key}, "deploy": {"true"}, "description": {"Back"}})
	checkPage(t, "POST Restore and deploy without a manager", rec, http.StatusServiceUnavailable, "Not restored, and not deployed.")
	checkHTML(t, "POST Restore and deploy without a manager", rec, `name="idempotency_key" value="`+key+`"`, `value="Back"`)
	if len(hello.revisions) != 2 || len(lab.deployments) != 0 {
		t.Errorf("POST Restore and deploy without a manager: %d revisions, %d deployments", len(hello.revisions), len(lab.deployments))
	}
	lab.clusterDown = false

	// Both, then the deployment's page.
	rec = admin.postValues(page+"/restore", url.Values{"idempotency_key": {key}, "deploy": {"true"}, "description": {"Back"}})
	if len(hello.revisions) != 3 || len(lab.deployments) != 1 || lab.deployments[0].revision != 3 {
		t.Fatalf("POST Restore and deploy: %d revisions, %d deployments", len(hello.revisions), len(lab.deployments))
	}
	checkRedirect(t, "POST Restore and deploy", rec, deploymentURL(lab, lab.deployments[0].id))
	body, call := postedJSON(t, api, http.MethodPost, revisionAPIPath(lab.id, hello.id, 1)+"/restore")
	if body["deploy"] != true || body["description"] != "Back" || call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Restore and deploy: the API got %s", call.body)
	}
	checkPage(t, "GET the deployment", admin.get(deploymentURL(lab, lab.deployments[0].id)), http.StatusOK,
		"Revision 1 restored, and deploying.", "Its Compose file is revision 3 now, which this deployment applies.")

	// The editor restores, without deploying.
	e := signedInAs(t, api, deployerEmail)
	if strings.Contains(e.get(stackURL(lab, hello)+"/revisions/2").Body.String(), "Restore and deploy") {
		t.Error("GET revision 2, as the editor: Restore and deploy, want none")
	}
	checkPage(t, "POST Restore and deploy, as the editor", e.postValues(stackURL(lab, hello)+"/revisions/2/restore", url.Values{"deploy": {"true"}}),
		http.StatusForbidden, deployNotAllowed)
	checkRedirect(t, "POST Restore, as the editor", e.postValues(stackURL(lab, hello)+"/revisions/2/restore", url.Values{}), stackURL(lab, hello))
	if len(hello.revisions) != 4 || len(lab.deployments) != 1 {
		t.Errorf("POST Restore, as the editor: %d revisions, %d deployments", len(hello.revisions), len(lab.deployments))
	}
}

// After a failed deploy of the latest revision, the stack's page offers
// Restore revision M and deploy in place of the deploy, when the project's
// inventory suggests restoring revision M, the last that deployed (#254):
// one restore with deploy, to the deployment. It offers the deploy, as
// before, when the inventory suggests no restore, as when M has job
// services, or can't be read; and once a revision is saved after the failed
// one, without asking the inventory, as it doesn't for those who may not
// restore.
func TestRestoreAfterFailedDeploy(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	hello.addRevision(helloV2, "", "api", 0)
	failed := api.addDeployment(lab, hello, actionDeploy, runFailed, "", "[mylab] failed: deploy_failed: no such image\n")
	page := stackURL(lab, hello)
	failure := func(command string) []map[string]any {
		return []map[string]any{{
			"code": "deployment_failed", "message": "Revision 2 failed to deploy; revision 1 is the last that deployed.",
			"resource": map[string]any{"type": "stack", "id": hello.id, "name": "hello"}, "command": command,
			"permission": "stacks.update",
		}}
	}
	restore := "labctl revision restore hello 1 --deploy --follow --project " + lab.id
	lab.attention = failure(restore)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(page)
	checkPage(t, "GET the stack after a failed deploy", rec, http.StatusOK, "Deploy of revision 2", "Failed",
		"Revision 2 failed to deploy; revision 1 is the last that deployed.",
		"A deploy takes the latest revision, so it would try revision 2 again. The restore saves revision 1's Compose file as "+
			"revision 3, the latest, and deploys it: both, or neither.", "Restore revision 1 and deploy")
	checkHTML(t, "GET the stack after a failed deploy", rec,
		`<form method="post" action="`+page+`/revisions/1/restore" class="panel space-y-4 p-4"><input type="hidden" name="idempotency_key" value="`,
		`<input type="hidden" name="deploy" value="true">`,
		`<button type="submit" class="btn btn-primary" data-busy="Deploying…">Restore revision 1 and deploy</button>`,
		`<a href="`+page+`/revisions/1" class="link">Compare revision 1 with the latest</a>`)
	if body := rec.Body.String(); strings.Contains(body, "Redeploy revision 2") || strings.Contains(body, "Applies revision 2, the latest") {
		t.Error("GET the stack after a failed deploy: the deploy of revision 2, want the restore in its place")
	}
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))

	// The inventory suggests no restore, as when revision 1 has job
	// services; or can't be read: the deploy, as before.
	lab.attention = failure("labctl deployment output " + failed.id + " --project " + lab.id)
	checkPage(t, "GET the stack without a restore", admin.get(page), http.StatusOK, "Redeploy revision 2")
	lab.attention = nil
	rec = admin.get(page)
	checkPage(t, "GET the stack without an inventory", rec, http.StatusOK, "Redeploy revision 2")
	if contains(rec, "Restore revision") {
		t.Error("GET the stack without an inventory: Restore revision, want none")
	}
	lab.attention = failure(restore)

	// A stack that git manages: a restore pauses its auto-deploy.
	hello.managed = true
	checkPage(t, "GET the stack that git manages", admin.get(page), http.StatusOK, "Restore revision 1 and deploy",
		"Git manages the stack: a restore pauses its binding's auto-deploy for it")
	hello.managed = false

	// Neither the stack editor, who may not deploy, nor a deployer, who
	// may not change the stack, gets the restore; the page doesn't read
	// the inventory for them.
	api.addUser("deployer@lab.test", "Deployer", "")
	api.addRole("deployer", "project", []string{"project.read", "stacks.read", "deployments.read", "deployments.create"})
	api.mu.Lock()
	lab.roles["deployer@lab.test"] = []string{"deployer"}
	reads := lab.inventoryReads
	api.mu.Unlock()
	if contains(signedInAs(t, api, deployerEmail).get(page), "Restore revision") {
		t.Error("GET the stack, as the editor: Restore revision, want none")
	}
	checkPage(t, "GET the stack, as a deployer", signedInAs(t, api, "deployer@lab.test").get(page), http.StatusOK, "Redeploy revision 2")
	if lab.inventoryReads != reads {
		t.Errorf("GET the stack, as the editor and a deployer: %d reads of the inventory, want none", lab.inventoryReads-reads)
	}

	// The restore: revision 3, with revision 1's file, and its deployment,
	// in one request.
	rec = admin.postValues(page+"/revisions/1/restore", url.Values{"idempotency_key": {key}, "deploy": {"true"}})
	if len(hello.revisions) != 3 || hello.revisions[2].restoredFrom != 1 || len(lab.deployments) != 3 || lab.deployments[2].revision != 3 {
		t.Fatalf("POST Restore revision 1 and deploy: %d revisions, %d deployments", len(hello.revisions), len(lab.deployments))
	}
	checkRedirect(t, "POST Restore revision 1 and deploy", rec, deploymentURL(lab, lab.deployments[2].id))
	body, call := postedJSON(t, api, http.MethodPost, revisionAPIPath(lab.id, hello.id, 1)+"/restore")
	if body["deploy"] != true || call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Restore revision 1 and deploy: the API got %s, with the key %q", call.body, call.header.Get("Idempotency-Key"))
	}

	// Once it has failed too, the inventory's word is the page's.
	lab.deployments[2].status = runFailed
	lab.attention = failure("labctl revision restore hello 1 --deploy --follow --project " + lab.id)
	checkPage(t, "GET the stack after revision 3 failed", admin.get(page), http.StatusOK,
		"Revision 3 failed to deploy; revision 1 is the last that deployed.", "saves revision 1's Compose file as revision 4")

	// A revision saved after the failed one: the deploy, without asking
	// the inventory.
	hello.addRevision(helloCompose+"# fixed\n", "", "api", 0)
	reads = lab.inventoryReads
	rec = admin.get(page)
	checkPage(t, "GET the stack after a new revision", rec, http.StatusOK, "Deploy revision 4")
	if contains(rec, "Restore revision") || lab.inventoryReads != reads {
		t.Errorf("GET the stack after a new revision: Restore revision, or %d reads of the inventory", lab.inventoryReads-reads)
	}
}

// After a failed deploy, the stack's page has Deploy revision N again
// under its Restore revision M and deploy (UI-59), for a failure that was
// transient: a secondary button of the stack's deploy form, with its own
// key and the revision that it expects, which deploys the failed revision
// again and saves none. A refusal shows the page again, with both and the
// same key. Neither the stack editor, who may not deploy, nor a deployer,
// who may not restore and has the deploy's form, gets it.
func TestRetryAfterFailedDeploy(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	hello.addRevision(helloV2, "", "api", 0)
	api.addDeployment(lab, hello, actionDeploy, runFailed, "", "[mylab] failed: deploy_failed: no such image\n")
	page := stackURL(lab, hello)
	lab.attention = []map[string]any{{
		"code": "deployment_failed", "message": "Revision 2 failed to deploy; revision 1 is the last that deployed.",
		"resource": map[string]any{"type": "stack", "id": hello.id, "name": "hello"},
		"command":  "labctl revision restore hello 1 --deploy --follow --project " + lab.id, "permission": "stacks.update",
	}}
	admin := signedInAs(t, api, adminEmail)
	retryForm := `<form method="post" action="` + page + `/deploy" class="space-y-2"><input type="hidden" name="idempotency_key" value="`

	rec := admin.get(page)
	checkPage(t, "GET the stack after a failed deploy", rec, http.StatusOK,
		"Revision 2 failed to deploy; revision 1 is the last that deployed.", "Restore revision 1 and deploy",
		"If the failure was transient, as when the registry was down or a node was busy, deploy revision 2 again instead: it saves no revision.")
	checkHTML(t, "GET the stack after a failed deploy", rec, retryForm, `<input type="hidden" name="expected_revision" value="2">`,
		`<button type="submit" class="btn btn-ghost" data-busy="Deploying…">Deploy revision 2 again</button>`)
	body := rec.Body.String()
	if strings.Index(body, "Restore revision 1 and deploy") > strings.Index(body, "Deploy revision 2 again") {
		t.Error("GET the stack after a failed deploy: the retry before the restore, want it under the restore")
	}
	key := html.UnescapeString(between(body, retryForm, `"`))
	restoreKey := html.UnescapeString(between(body, `/revisions/1/restore" class="panel space-y-4 p-4"><input type="hidden" name="idempotency_key" value="`, `"`))
	if key == "" || key == restoreKey {
		t.Errorf("GET the stack after a failed deploy: the retry's key %q, the restore's %q, want two keys", key, restoreKey)
	}
	retry := url.Values{"idempotency_key": {key}, "expected_revision": {"2"}}

	// No manager: the page again, with the restore, the retry and its key.
	lab.clusterDown = true
	rec = admin.postValues(page+"/deploy", retry)
	checkPage(t, "POST Deploy revision 2 again without a manager", rec, http.StatusServiceUnavailable, "Not deployed.",
		"No manager of the project's cluster is connected", "Restore revision 1 and deploy", "Deploy revision 2 again")
	checkHTML(t, "POST Deploy revision 2 again without a manager", rec, retryForm+key+`"`)
	if len(lab.deployments) != 2 || len(hello.revisions) != 2 {
		t.Errorf("POST Deploy revision 2 again without a manager: %d deployments, %d revisions", len(lab.deployments), len(hello.revisions))
	}
	lab.clusterDown = false

	// Neither the stack editor nor a deployer gets it.
	api.addUser("deployer@lab.test", "Deployer", "")
	api.addRole("deployer", "project", []string{"project.read", "stacks.read", "deployments.read", "deployments.create"})
	api.mu.Lock()
	lab.roles["deployer@lab.test"] = []string{"deployer"}
	api.mu.Unlock()
	if rec := signedInAs(t, api, deployerEmail).get(page); contains(rec, "Deploy revision 2 again") || contains(rec, "eploy revision 2") {
		t.Error("GET the stack, as the editor: a deploy, want none")
	}
	rec = signedInAs(t, api, "deployer@lab.test").get(page)
	checkPage(t, "GET the stack, as a deployer", rec, http.StatusOK, "Redeploy revision 2")
	if contains(rec, "Deploy revision 2 again") {
		t.Error("GET the stack, as a deployer: Deploy revision 2 again, want the deploy's form alone")
	}

	// The retry: a deploy of revision 2, with the form's key, which saves
	// no revision.
	rec = admin.postValues(page+"/deploy", retry)
	if len(lab.deployments) != 3 || lab.deployments[2].revision != 2 || len(hello.revisions) != 2 {
		t.Fatalf("POST Deploy revision 2 again: %d deployments, %d revisions", len(lab.deployments), len(hello.revisions))
	}
	checkRedirect(t, "POST Deploy revision 2 again", rec, deploymentURL(lab, lab.deployments[2].id))
	sent, call := postedJSON(t, api, http.MethodPost, deploymentsAPIPath(lab.id, hello.id))
	if sent["expected_revision"] != float64(2) || call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Deploy revision 2 again: the API got %s, with the key %q", call.body, call.header.Get("Idempotency-Key"))
	}
	checkPage(t, "GET the deployment", admin.get(deploymentURL(lab, lab.deployments[2].id)), http.StatusOK,
		"Deployment started.", "Deploy of revision 2.")
}

func TestRemoveStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	admin := signedInAs(t, api, adminEmail)
	page := stackURL(lab, hello)

	// The stack's page has the way to remove it, apart from deleting it.
	rec := admin.get(page)
	checkHTML(t, "GET the stack", rec, `<h2 id="stack-remove" class="text-heading-03">Remove from the cluster</h2>`,
		`<a href="`+page+`/remove" class="btn btn-danger-ghost">Remove from the cluster</a>`)

	// Deleting it first says to remove it, and links there.
	rec = admin.postValues(page+"/delete", url.Values{})
	checkPage(t, "POST Delete stack, deployed", rec, http.StatusConflict, "remove it from the cluster first")
	checkHTML(t, "POST Delete stack, deployed", rec, `<a href="`+page+`/remove" class="link">Remove the stack from the cluster</a>`)

	// The form asks for the name; a wrong one is refused under the field,
	// and creates nothing.
	rec = admin.get(page + "/remove")
	checkPage(t, "GET Remove", rec, http.StatusOK, "Its volumes stay", "Forget the stack: its cluster is gone")
	checkHTML(t, "GET Remove", rec, `<title>Remove from the cluster · Lab · mylab</title>`, `name="confirm"`)
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))
	rec = admin.postValues(page+"/remove", url.Values{"idempotency_key": {key}, "confirm": {"helo"}})
	checkPage(t, "POST Remove with a wrong name", rec, http.StatusUnprocessableEntity, "Not removed.", "That isn")
	checkHTML(t, "POST Remove with a wrong name", rec, `value="helo"`, `aria-invalid="true"`)
	if len(lab.deployments) != 1 {
		t.Errorf("POST Remove with a wrong name: %d deployments, want 1", len(lab.deployments))
	}

	// No manager: removing says to forget instead.
	lab.clusterDown = true
	rec = admin.postValues(page+"/remove", url.Values{"idempotency_key": {key}, "confirm": {"hello"}})
	checkPage(t, "POST Remove without a manager", rec, http.StatusServiceUnavailable, "forget the stack instead")

	// Forgetting needs no manager.
	rec = admin.postValues(page+"/remove", url.Values{"idempotency_key": {key}, "confirm": {"hello"}, "forget": {"true"}})
	if len(lab.deployments) != 2 {
		t.Fatalf("POST Forget: %d deployments, want 2", len(lab.deployments))
	}
	forgotten := lab.deployments[1]
	checkRedirect(t, "POST Forget", rec, deploymentURL(lab, forgotten.id))
	body, call := postedJSON(t, api, http.MethodPost, stackAPIPath(lab.id, hello.id)+"/undeploy")
	if body["confirm"] != "hello" || body["forget"] != true || call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Forget: the API got %s", call.body)
	}
	rec = admin.get(deploymentURL(lab, forgotten.id))
	checkPage(t, "GET the removal", rec, http.StatusOK, "Stack forgotten.", "Removal from the cluster", "Succeeded", "nothing was removed from the cluster")
	checkHTML(t, "GET the removal", rec, `<title>Removal of hello · Lab · mylab</title>`)
	if strings.Contains(rec.Body.String(), "Variables used") {
		t.Error("GET the removal: Variables used, want none")
	}

	// Then the stack deletes; the editor may not remove it.
	checkRedirect(t, "POST Delete stack, removed", admin.postValues(page+"/delete", url.Values{}), stacksURL(lab))
	checkPage(t, "GET Remove, as the editor", signedInAs(t, api, deployerEmail).get(page+"/remove"), http.StatusForbidden, removeStackNotAllowed)
}

// TestDeploymentsFlow is the issue's flow: deploy a stack, follow its
// output, redeploy, and cancel; restore and deploy an older revision; and
// remove the stack from the cluster with its name typed in.
func TestDeploymentsFlow(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withDeploymentsLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := stackURL(lab, hello)
	deploy := func(name string) *fakeDeployment {
		t.Helper()
		key := html.UnescapeString(between(admin.get(page).Body.String(), `name="idempotency_key" value="`, `"`))
		expected := between(admin.get(page).Body.String(), `name="expected_revision" value="`, `"`)
		n := len(lab.deployments)
		rec := admin.postValues(page+"/deploy", url.Values{"idempotency_key": {key}, "expected_revision": {expected}})
		if len(lab.deployments) != n+1 {
			t.Fatalf("%s: %d deployments, want %d", name, len(lab.deployments), n+1)
		}
		d := lab.deployments[n]
		checkRedirect(t, name, rec, deploymentURL(lab, d.id))
		return d
	}

	// Deploy, and follow the output, which stays readable once it ends.
	first := deploy("POST Deploy")
	first.chunks = append(first.chunks, "Creating service hello_web\n")
	rec := admin.get(deploymentURL(lab, first.id))
	checkHTML(t, "GET the deployment", rec, `sse-connect="`+deploymentURL(lab, first.id)+`/output"`)
	first.status = runSucceeded
	checkPage(t, "GET the deployment once done", admin.get(deploymentURL(lab, first.id)), http.StatusOK, "Creating service hello_web")

	// Redeploy, then cancel it.
	second := deploy("POST Redeploy")
	if second.revision != 1 {
		t.Errorf("POST Redeploy: revision %d, want 1", second.revision)
	}
	checkRedirect(t, "POST Cancel", admin.post(deploymentURL(lab, second.id)+"/cancel", nil), deploymentURL(lab, second.id))
	if second.status != runCancelled {
		t.Errorf("POST Cancel: %s, want cancelled", second.status)
	}

	// A new revision, then restore and deploy the older one.
	admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {helloV2}})
	key := html.UnescapeString(between(admin.get(page+"/revisions/1").Body.String(), `name="idempotency_key" value="`, `"`))
	admin.postValues(page+"/revisions/1/restore", url.Values{"idempotency_key": {key}, "deploy": {"true"}})
	if d := lab.deployments[len(lab.deployments)-1]; d.revision != 3 || hello.latest().restoredFrom != 1 {
		t.Errorf("POST Restore and deploy: deployment of revision %d, latest restored from %d", d.revision, hello.latest().restoredFrom)
	}
	lab.deployments[len(lab.deployments)-1].status = runSucceeded

	// Remove it, once its name is typed in.
	key = html.UnescapeString(between(admin.get(page+"/remove").Body.String(), `name="idempotency_key" value="`, `"`))
	checkPage(t, "POST Remove, wrong", admin.postValues(page+"/remove", url.Values{"idempotency_key": {key}, "confirm": {"Hello"}}),
		http.StatusUnprocessableEntity, "Not removed.")
	rec = admin.postValues(page+"/remove", url.Values{"idempotency_key": {key}, "confirm": {"hello"}})
	removal := lab.deployments[len(lab.deployments)-1]
	if removal.action != actionRemove {
		t.Fatalf("POST Remove: the latest is a %s", removal.action)
	}
	checkRedirect(t, "POST Remove", rec, deploymentURL(lab, removal.id))
	checkPage(t, "GET the removal", admin.get(deploymentURL(lab, removal.id)), http.StatusOK, "Removal started.", "Cancel removal")
}
