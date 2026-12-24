package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// workerReaderEmail holds workerReader, a custom role that reads workers,
// and nothing else of them.
const (
	workerReaderEmail = "wanda@lab.test"
	workerReader      = "worker-reader"
)

func workersURL(p *fakeProject) string { return "/projects/" + p.id + "/workers" }

// withWorkersList is withWorkersLab, with vm-1's worker a manager, vm-2's
// connected, vm-2's earlier one, revoked as replaced, and the worker
// reader.
func withWorkersList(api *fakeAPI) (lab *fakeProject, vm1, vm2, old *fakeWorker) {
	lab, srv1, vm1 := withWorkersLab(api)
	vm1.manager = true
	srv2 := lab.servers[1]
	old = api.addWorker(lab, srv2, nil)
	old.revoked, old.connected, old.reason = fakeCreated.Add(time.Hour), false, "replaced"
	vm2 = api.addWorker(lab, srv2, nil)
	_ = srv1
	api.addUser(workerReaderEmail, "Wanda Worker", "")
	api.addRole(workerReader, "project", []string{"project.read", "workers.read"})
	lab.roles[workerReaderEmail] = []string{workerReader}
	return lab, vm1, vm2, old
}

func TestWorkerList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2, old := withWorkersList(api)
	list := workersURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// The list has the active workers, each with its server, which links
	// to its page, its connection, its version and its place in the
	// swarm; with Install workers and Join tokens for an admin.
	rec := admin.get(list)
	checkPage(t, "GET the workers", rec, http.StatusOK, "Connected", "0.1.0", "Manager", "Worker node")
	checkHTML(t, "GET the workers", rec, `<title>Workers · Lab · myLab</title>`,
		`<a href="`+list+`/`+vm1.id+`" class="link">vm-1</a>`, `<a href="`+list+`/`+vm2.id+`" class="link">vm-2</a>`,
		`<a href="`+list+`/install" class="btn btn-primary">Install workers</a>`,
		`<a href="/projects/`+lab.id+`/join-tokens" class="btn btn-secondary">Join tokens</a>`,
		`<option value="active" selected>Active</option>`, `<a href="`+list+`" class="sidenav-link" aria-current="page">`)
	if rows := tableRows(rec); len(rows) != 2 || strings.Contains(rec.Body.String(), old.id) {
		t.Errorf("GET the workers: %d rows, want the 2 active ones, without the revoked one", len(rows))
	}

	// The filters: revoked, any, and a server's, which the API gets.
	rec = admin.get(list + "?status=revoked")
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], "Revoked") || !strings.Contains(rows[0], old.id) {
		t.Errorf("GET the revoked workers: %q, want the revoked one", rows)
	}
	rec = admin.get(list + "?status=any")
	next := html.UnescapeString(between(rec.Body.String(), `<a href="`+list+`?`, `" class="btn btn-secondary">Next page</a>`))
	if rows := tableRows(rec); len(rows) != 2 || !strings.Contains(next, "cursor=") || !strings.Contains(next, "status=any") {
		t.Fatalf("GET any workers: %d rows, and the next page %q; want a page of 2, and the next with the filter", len(rows), next)
	}
	rec = admin.get(list + "?" + next)
	checkHTML(t, "GET any workers' next page", rec, `<a href="`+list+`?status=any" class="btn btn-secondary">First page</a>`)
	if rows := tableRows(rec); len(rows) != 1 {
		t.Errorf("GET any workers' next page: %d rows, want 1", len(rows))
	}
	rec = admin.get(list + "?status=any&server_id=" + lab.servers[1].id)
	if rows := tableRows(rec); len(rows) != 2 {
		t.Errorf("GET the workers of vm-2: %d rows, want 2", len(rows))
	}
	checkHTML(t, "GET the workers of vm-2", rec, `<option value="`+lab.servers[1].id+`" selected>vm-2</option>`,
		`<a href="`+list+`" class="btn btn-ghost">Clear</a>`)
	calls := callsOf(api, http.MethodGet, workersAPIPath(lab.id))
	if q := calls[len(calls)-1].query; strings.Contains(q, "status=") || !strings.Contains(q, "server_id="+lab.servers[1].id) {
		t.Errorf("GET the workers of vm-2: the API got %q, want the server and no status", q)
	}
	if q := callsOf(api, http.MethodGet, workersAPIPath(lab.id))[0].query; !strings.Contains(q, "status=active") {
		t.Errorf("GET the workers: the API got %q, want the active ones", q)
	}

	// A reader sees the list, without Install workers or Join tokens, and
	// without the servers' filter; a member without workers.read gets the
	// 403 page, without a call.
	rec = signedInAs(t, api, workerReaderEmail).get(list)
	checkPage(t, "GET the workers, as a reader", rec, http.StatusOK, "vm-1")
	if body := rec.Body.String(); strings.Contains(body, "Install workers") || strings.Contains(body, "Join tokens") || strings.Contains(body, `id="server_id"`) {
		t.Error("GET the workers, as a reader: Install workers, Join tokens or the servers' filter, want none")
	}
	before := len(callsOf(api, http.MethodGet, workersAPIPath(lab.id)))
	checkPage(t, "GET the workers, as a member", signedInAs(t, api, memberEmail).get(list), http.StatusForbidden, workersNotAllowed)
	if len(callsOf(api, http.MethodGet, workersAPIPath(lab.id))) != before {
		t.Error("GET the workers, as a member: a call of the API, want none")
	}
}

// A worker on a host without Docker (WRK-08) says "No container runtime"
// where the engine's version is, in the list and on its page, and its
// vitals have no containers, without saying that they're unavailable.
func TestWorkerWithoutDocker(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, _, vm2, _ := withWorkersList(api)
	vm2.noDocker = true
	report := fakeVitals(fakeCreated, 3*time.Second, 12.5, gib(16))
	delete(report, "containers")
	report["filesystems"] = report["filesystems"].([]map[string]any)[:1]
	api.setVitals(vm2, report)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(workersURL(lab))
	var row string
	for _, r := range tableRows(rec) {
		if strings.Contains(r, vm2.id) {
			row = r
		}
	}
	if !strings.Contains(row, "No container runtime") {
		t.Errorf("GET the workers: vm-2's row is %q, want No container runtime", row)
	}
	rec = admin.get(workerURL(lab, vm2))
	checkPage(t, "GET a worker without Docker", rec, http.StatusOK, "No container runtime",
		"once Docker is installed, which swarm-cluster does")
	if strings.Contains(rec.Body.String(), "Engine ") {
		t.Error("GET a worker without Docker: an engine's version, want none")
	}
	body := admin.getHTMX(workerURL(lab, vm2) + "/vitals").Body.String()
	if strings.Contains(body, "Containers") || strings.Contains(body, "/var/lib/docker") || !strings.Contains(body, "Uptime") {
		t.Errorf("the vitals of a host without Docker show containers or Docker's data root, or no uptime:\n%s", body)
	}
}

func TestWorkerFactsAndRevoke(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, vm1, vm2, old := withWorkersList(api)
	admin := signedInAs(t, api, adminEmail)
	page := workerURL(lab, vm1)
	form := page + "/revoke"

	// A connected worker's page has what it says of its Docker engine and
	// swarm, and Revoke worker, for an admin; a reader's has no Revoke.
	rec := admin.get(page)
	checkPage(t, "GET the worker", rec, http.StatusOK, "Engine 29.1.2", "CLI 29.1.1", "Manager", "Node node-"+vm1.id, "Revoke worker")
	checkHTML(t, "GET the worker", rec, `<a href="`+form+`" class="btn btn-danger-ghost">Revoke worker</a>`)
	if strings.Contains(signedInAs(t, api, workerReaderEmail).get(page).Body.String(), "Revoke worker") {
		t.Error("GET the worker, as a reader: Revoke worker, want it only with workers.manage")
	}
	checkPage(t, "GET a replaced worker", admin.get(workerURL(lab, old)), http.StatusOK,
		"Revoked", "Replaced by a new registration of its server.", "A revoked worker reports no vitals.")
	vm2.connected = false
	checkPage(t, "GET a worker that isn't connected", admin.get(workerURL(lab, vm2)), http.StatusOK,
		"Not connected", "Unknown while it")

	// Revoking asks to confirm first, then revokes it, which disconnects
	// it, and goes back to its page.
	rec = admin.get(form)
	checkPage(t, "GET Revoke worker", rec, http.StatusOK, "The master disconnects the worker", "vm-1.lab")
	checkHTML(t, "GET Revoke worker", rec, `<form method="post" action="`+form+`"`)
	if len(callsOf(api, http.MethodDelete, workerAPIPath(lab.id, vm1.id))) != 0 {
		t.Error("GET Revoke worker: a call that revokes it, want none")
	}
	checkRedirect(t, "POST Revoke worker", admin.postValues(form, url.Values{}), page)
	if len(callsOf(api, http.MethodDelete, workerAPIPath(lab.id, vm1.id))) != 1 || vm1.revoked.IsZero() || vm1.connected {
		t.Error("POST Revoke worker: the worker isn't revoked and disconnected")
	}
	rec = admin.get(page)
	checkPage(t, "GET the worker after revoking it", rec, http.StatusOK, "Worker revoked.", "Revoked by hand.", "A revoked worker reports no vitals.")
	if strings.Contains(rec.Body.String(), form) {
		t.Error("GET the worker after revoking it: Revoke worker, want none")
	}
	checkPage(t, "GET Revoke worker of a revoked one", admin.get(form), http.StatusOK, "revoked already.")

	// A reader gets the 403 page, without a call.
	r := signedInAs(t, api, workerReaderEmail)
	vm2form := workerURL(lab, vm2) + "/revoke"
	checkPage(t, "GET Revoke worker, as a reader", r.get(vm2form), http.StatusForbidden, workersManageNotAllowed)
	checkPage(t, "POST Revoke worker, as a reader", r.postValues(vm2form, url.Values{}), http.StatusForbidden, workersManageNotAllowed)
	if len(callsOf(api, http.MethodDelete, workerAPIPath(lab.id, vm2.id))) != 0 {
		t.Error("Revoke worker, as a reader: a call of the API, want none")
	}
}

func TestInstallWorkers(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _, _ := withWorkersList(api)
	install := workersURL(lab) + "/install"
	admin := newBrowser(t, Config{WorkerURL: "http://master:8080/"}, api, nil)
	admin.cookies[sessionCookie] = api.signIn(adminEmail)

	// The page has worker-install's form, with the servers, its parameter
	// and what it needs, and the manual way: each platform's download,
	// with its SHA-256, and each server's command, with the worker URL,
	// insecure over HTTP, and the token on stdin.
	_, amd := fakeBinary("linux", "amd64")
	_, arm := fakeBinary("linux", "arm64")
	rec := admin.get(install)
	checkPage(t, "GET Install workers", rec, http.StatusOK, "Install workers", "The manual way", amd, arm,
		"read -rs JOIN && printf '%s\\n' \"$JOIN\" | runuser -u mylab-worker -- mylab-worker register",
		"--master-url http://master:8080 --server-id "+lab.servers[0].id+" --allow-insecure")
	checkHTML(t, "GET Install workers", rec, `<title>Install workers · Lab · myLab</title>`,
		`<form method="post" action="`+install+`" class="panel space-y-8 p-4">`,
		`<input id="param-reregister" name="param-reregister" value="true" type="checkbox" class="peer checkbox"`,
		`<li class="tag font-mono wrap-anywhere">playbook_runs.execute</li><li class="tag font-mono wrap-anywhere">join_tokens.manage</li>`,
		`<a href="`+workersURL(lab)+`/downloads/linux/amd64" class="btn btn-sm btn-ghost" download>`,
		`<span id="sha256-linux-arm64" class="font-mono text-code-01 break-all">`+arm+`</span>`, `<copy-button for="register-1"`,
		`<a href="`+workersURL(lab)+`" class="btn btn-secondary">Cancel</a>`)

	// Starting it sends worker-install, with the servers and the
	// parameter, and goes to the run's output.
	key := between(rec.Body.String(), `name="idempotency_key" value="`, `"`)
	rec = admin.postValues(install, url.Values{
		"idempotency_key": {key}, "mode": {"run"}, "server_id": {lab.servers[0].id}, "param-reregister": {"true"},
	})
	checkRedirect(t, "POST Install workers", rec, runURL(lab, lab.runs[len(lab.runs)-1].id))
	calls := callsOf(api, http.MethodPost, runsAPIPath(lab.id))
	var body map[string]any
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
	if vars, _ := body["extra_vars"].(map[string]any); body["builtin"] != workerInstallKey || vars["reregister"] != true {
		t.Errorf("POST Install workers: the API got %s", calls[len(calls)-1].body)
	}

	// A post that fails shows Install workers again.
	rec = admin.postValues(install, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"run"}, "timeout": {"lots"}})
	checkPage(t, "POST Install workers with a bad timeout", rec, http.StatusUnprocessableEntity, "Run not started.", "The manual way")
	checkHTML(t, "POST Install workers with a bad timeout", rec, `<title>Install workers · Lab · myLab</title>`)

	// Without the binaries, the manual way says why.
	api.noBinaries = true
	checkPage(t, "GET Install workers without binaries", admin.get(install), http.StatusOK,
		"The master has no worker binaries.", "The master's worker binaries are unavailable.")
	api.noBinaries = false

	// A user without join_tokens.manage gets the 403 page, which names it.
	checkPage(t, "GET Install workers, as a starter", signedInAs(t, api, runStarterEmail).get(install), http.StatusForbidden,
		"Running Worker install requires the permission join_tokens.manage.")
	checkPage(t, "GET Install workers, as a reader", signedInAs(t, api, workerReaderEmail).get(install), http.StatusForbidden, startRunNotAllowed)
}

func TestWorkerDownload(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _, _ := withWorkersList(api)
	admin := signedInAs(t, api, adminEmail)
	downloads := workersURL(lab) + "/downloads/"

	// The download is the API's binary, named mylab-worker, as its
	// checksum's line names it, with the checksum.
	rec := admin.get(downloads + "linux/arm64")
	b, sum := fakeBinary("linux", "arm64")
	h := rec.Header()
	if rec.Code != http.StatusOK || rec.Body.String() != string(b) || h.Get("Content-Type") != "application/octet-stream" ||
		h.Get("Content-Disposition") != `attachment; filename="mylab-worker"` || h.Get("X-Checksum-Sha256") != sum {
		t.Errorf("GET the arm64 worker: %d %v, %q", rec.Code, h, rec.Body.String())
	}

	// Another platform is the 404 page, without a call; a master without
	// binaries is the API's 503.
	before := len(api.calls)
	checkPage(t, "GET the windows worker", admin.get(downloads+"windows/amd64"), http.StatusNotFound, "Page not found")
	for _, c := range api.calls[before:] {
		if strings.Contains(c.path, "/worker/downloads") {
			t.Error("GET the windows worker: a call of the API, want none")
		}
	}
	api.noBinaries = true
	checkPage(t, "GET the worker without binaries", admin.get(downloads+"linux/amd64"), http.StatusServiceUnavailable)
}
