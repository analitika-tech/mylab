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

// withBareMetal is a bare-metal project with three servers: vm-1 with a
// Compose project's two containers and a stopped one of none, vm-2, whose
// worker may not use Docker, and vm-3, without containers.
func withBareMetal(api *fakeAPI) *fakeProject {
	p := api.addProject("Hosts", map[string][]string{adminEmail: {"owner"}, monitorEmail: {monitor}, operatorEmail: {operator}})
	p.clusterType = typeBareMetal
	api.addUser(monitorEmail, "Mona Monitor", "")
	api.addRole(monitor, "project", []string{"project.read", "monitoring.read"})
	api.addUser(operatorEmail, "Otto Operator", "")
	api.addRole(operator, "project", []string{"project.read", "logs.read", "container_sessions.create"})
	key := api.addSSHKey(p, "deploy", "ssh-ed25519")
	for i, name := range []string{"vm-1", "vm-2", "vm-3"} {
		address := "192.0.2.4" + string(rune('1'+i))
		api.addHost(address, name, "ssh-ed25519")
		api.addServer(p, name, address, key)
	}
	started, ended := fakeCreated, fakeCreated.Add(time.Hour)
	p.containers = []*fakeContainer{
		{id: strings.Repeat("a", 64), name: "shop-db-1", image: "postgres:17", server: p.servers[0], project: "shop", service: "db",
			state: "running", health: "healthy", restarts: new(0), started: &started,
			ports: []map[string]any{{"host_ip": "", "host_port": 0, "container_port": 5432, "protocol": "tcp"}},
			logs:  fakeService{logs: []fakeLogLine{{fakeCreated, "stdout", "<b>ready</b>"}}}},
		{id: strings.Repeat("b", 64), name: "shop-web-1", image: "<i>nginx</i>:1", server: p.servers[0], project: "shop", service: "web",
			state: "running", health: "unhealthy", restarts: new(4), started: &started,
			ports: []map[string]any{{"host_ip": "::", "host_port": 8080, "container_port": 80, "protocol": "tcp"}}},
		{id: strings.Repeat("c", 64), name: "old", image: "alpine:3", server: p.servers[0], state: "exited", exitCode: new(137),
			started: &started, finished: &ended},
	}
	p.containerErrors = map[string]string{p.servers[1].id: "docker_access_off"}
	return p
}

func containersURL(p *fakeProject) string { return "/projects/" + p.id + "/containers" }

func containerURL(p *fakeProject, c *fakeContainer, rest string) string {
	return containersURL(p) + "/" + c.server.id + "/" + c.id + rest
}

// The Containers page groups the containers by server and Compose project,
// and gives a server that can't say what it runs a notice, never an empty
// list.
func TestContainersPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := withBareMetal(api)
	admin := signedInAs(t, api, adminEmail)
	db, web, old := p.containers[0], p.containers[1], p.containers[2]

	rec := admin.get(containersURL(p))
	checkPage(t, "GET the containers", rec, http.StatusOK, "create, start, stop or delete them",
		"shop-db-1", "Service db, ", "postgres:17", "Healthy", "5432/tcp", "3h 0m", "Unhealthy", "[::]:8080->80/tcp", "<i>nginx</i>:1",
		"No Compose project", "Exited with code 137", "myLab doesn't manage the containers of vm-2.", "run worker-install on it", "docker_access_off")
	checkHTML(t, "GET the containers", rec, `<a href="`+containerURL(p, db, "/logs")+`"`, `<a href="`+containerURL(p, db, "/restart")+`"`,
		`<a href="`+containerURL(p, web, "/terminal")+`"`, `<a href="`+containerURL(p, old, "/logs")+`"`,
		`<a href="/projects/`+p.id+`/workers/install" class="link">Install workers</a>`, `<option value="shop">shop</option>`)
	body := rec.Body.String()
	for _, rest := range []string{"/restart", "/terminal"} {
		if strings.Contains(body, containerURL(p, old, rest)) {
			t.Errorf("GET the containers: the stopped one has %s", rest)
		}
	}

	// The filters are the API's, and links.
	rec = admin.get(containersURL(p) + "?" + url.Values{"compose_project": {"-"}, "state": {"exited"}}.Encode())
	checkHTML(t, "GET the containers, filtered", rec, `<option value="-" selected>None</option>`, `<option value="exited" selected>Exited</option>`)
	if body := rec.Body.String(); !strings.Contains(body, "alpine:3") || strings.Contains(body, "postgres:17") {
		t.Error("GET the containers, filtered: not the stopped one alone")
	}
	checkPage(t, "GET the containers of no match", admin.get(containersURL(p)+"?state=dead"), http.StatusOK, "No containers match the filters.")
	checkPage(t, "GET a server's containers", admin.get(containersURL(p)+"?server_id="+p.servers[2].id), http.StatusOK, "The server has no containers.")

	// A server that can't answer is never one without containers.
	rec = admin.get(containersURL(p) + "?server_id=" + p.servers[1].id)
	checkPage(t, "GET vm-2's containers", rec, http.StatusOK, "myLab doesn't manage the containers of vm-2.")
	if body := rec.Body.String(); strings.Contains(body, "no containers") || strings.Contains(body, "Observed") {
		t.Error("GET vm-2's containers: it says that there are none")
	}
	p.containerErrors[p.servers[2].id] = "docker_unavailable"
	checkPage(t, "GET vm-3's containers", admin.get(containersURL(p)+"?server_id="+p.servers[2].id), http.StatusOK,
		"vm-3 can't say which containers it has.", "check that it runs", "docker_unavailable")

	// The pages.
	p.guarded = true
	checkHTML(t, "GET the first page", admin.get(containersURL(p)+"?compose_project=shop"), `?compose_project=shop&amp;cursor=page-2" class="btn btn-secondary">More containers</a>`)
	checkHTML(t, "GET the second page", admin.get(containersURL(p)+"?compose_project=shop&cursor=page-2"), `?compose_project=shop" class="btn btn-secondary">First containers</a>`)

	// A server's page has its own.
	rec = admin.get("/projects/" + p.id + "/servers/" + p.servers[1].id)
	checkPage(t, "GET vm-2", rec, http.StatusOK, "Containers", "myLab doesn't manage the containers of vm-2.")
	if strings.Contains(rec.Body.String(), "postgres:17") {
		t.Error("GET vm-2: it has vm-1's containers")
	}

	// What a viewer may not do isn't offered.
	rec = signedInAs(t, api, monitorEmail).get(containersURL(p))
	checkPage(t, "GET the containers, as the monitor", rec, http.StatusOK, "shop-db-1")
	for _, rest := range []string{"/logs", "/restart", "/terminal"} {
		if strings.Contains(rec.Body.String(), rest+`"`) {
			t.Errorf("GET the containers, as the monitor: it offers %s", rest)
		}
	}
	checkPage(t, "GET the containers, as the operator", signedInAs(t, api, operatorEmail).get(containersURL(p)), http.StatusForbidden, containersNotAllowed)

	p.servers = nil
	checkPage(t, "GET the containers without servers", admin.get(containersURL(p)), http.StatusOK, "The project has no servers yet.")
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET a Swarm project's containers", admin.get(containersURL(lab)), http.StatusNotFound, "Page not found")
}

func TestRestartContainer(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := withBareMetal(api)
	admin := signedInAs(t, api, adminEmail)
	db, old := p.containers[0], p.containers[2]
	page := containerURL(p, db, "/restart")

	rec := admin.get(page)
	checkPage(t, "GET Restart", rec, http.StatusOK, "Restart container", "shop-db-1", "vm-1", "What it serves is down meanwhile.")
	checkHTML(t, "GET Restart", rec, `<form method="post" action="`+page+`"`)
	if db.restarted != 0 {
		t.Fatal("GET Restart restarted the container")
	}
	checkRedirect(t, "POST Restart", admin.post(page, nil), containersURL(p))
	if db.restarted != 1 {
		t.Errorf("POST Restart: %d restarts, want 1", db.restarted)
	}
	checkPage(t, "GET the containers after", admin.get(containersURL(p)), http.StatusOK, "Container restarted.")

	db.restartFail = "docker_error"
	checkPage(t, "POST Restart that Docker refuses", admin.post(page, nil), http.StatusConflict, "Not restarted.", "the port is taken", "docker_error")
	rec = admin.get(containerURL(p, old, "/restart"))
	checkPage(t, "GET a stopped one's Restart", rec, http.StatusOK, "The container doesn't run.")
	if strings.Contains(rec.Body.String(), `<form method="post" action="`+containersURL(p)) {
		t.Error("GET a stopped one's Restart: it offers the restart")
	}
	checkRedirect(t, "GET Restart of one that's gone", admin.get(containersURL(p)+"/"+db.server.id+"/"+strings.Repeat("d", 64)+"/restart"), containersURL(p))
	p.containerErrors[db.server.id] = "worker_disconnected"
	checkPage(t, "POST Restart on a server that's away", admin.post(page, nil), http.StatusServiceUnavailable, "Not restarted.", "worker_disconnected")

	for _, email := range []string{monitorEmail, operatorEmail} {
		b := signedInAs(t, api, email)
		checkPage(t, "GET Restart, as "+email, b.get(page), http.StatusForbidden, containerRestartNotAllowed)
		checkPage(t, "POST Restart, as "+email, b.post(page, nil), http.StatusForbidden, containerRestartNotAllowed)
	}
}

func TestContainerLogs(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := withBareMetal(api)
	admin := signedInAs(t, api, adminEmail)
	db := p.containers[0]
	page := containerURL(p, db, "/logs")

	rec := admin.get(page)
	checkPage(t, "GET the logs", rec, http.StatusOK, "Logs of", "shop-db-1", "The output of the container")
	checkHTML(t, "GET the logs", rec, `sse-connect="`+page+`/events?follow=true&amp;tail=200"`, `<a href="`+page+`/download?tail=200" class="link" download>`,
		`<form method="get" action="`+page+`"`, `<a href="`+containersURL(p)+`" class="link">Containers</a>`)
	rec = admin.get(page + "/download")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<b>ready</b>") ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("GET the download: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	checkPage(t, "GET an invalid download", admin.get(page+"/download?tail=lots"), http.StatusUnprocessableEntity, "Logs not shown.")
	checkPage(t, "GET the logs, as the monitor", signedInAs(t, api, monitorEmail).get(page), http.StatusForbidden, containerLogsNotAllowed)
	checkHTML(t, "GET the logs, as the operator", signedInAs(t, api, operatorEmail).get(page), `Logs of aaaaaaaaaaaa ·`)

	events := func() []string {
		t.Helper()
		b := newBrowser(t, Config{}, api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		return streamEvents(b.getStream(page+"/events?follow=false", nil))
	}
	if got := events(); len(got) != 2 || !strings.Contains(got[0], "&lt;b&gt;ready&lt;/b&gt;") {
		t.Errorf("the stream: %q", got)
	}
	p.containerErrors[db.server.id] = "docker_unavailable"
	if got := events(); len(got) != 1 || !strings.Contains(html.UnescapeString(got[0]), "The server's Docker doesn't answer") {
		t.Errorf("the stream of a server whose Docker is down: %q", got)
	}
}

func TestContainerTerminal(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := withBareMetal(api)
	admin := signedInAs(t, api, adminEmail)
	db, old := p.containers[0], p.containers[2]
	page := containerURL(p, db, "/terminal")

	rec := admin.get(page)
	checkPage(t, "GET the terminal", rec, http.StatusOK, "Terminal in", "shop-db-1", "vm-1")
	checkHTML(t, "GET the terminal", rec, `socket="`+page+`/session"`, `<a href="`+containersURL(p)+`" class="link">`)
	checkPage(t, "GET the terminal, as the monitor", signedInAs(t, api, monitorEmail).get(page), http.StatusForbidden, terminalNotAllowed)

	srv := terminalServer(t, api)
	token := api.signIn(operatorEmail)
	tc := openTerminal(t, srv, page+"/session", token)
	tc.next()
	tc.input("exit 0\r")
	tc.expectEnd("exit 0", "exited", "The process exited with code 0.")
	rec = admin.get("/projects/" + p.id + "/container-sessions")
	checkPage(t, "GET the sessions", rec, http.StatusOK, "Otto Operator", "shop-db-1", "aaaaaaaaaaaa")

	for name, tt := range map[string]struct{ path, text string }{
		"a stopped container": {containerURL(p, old, "/terminal"), "The container isn't running"},
		"one that's gone":     {containersURL(p) + "/" + db.server.id + "/" + strings.Repeat("d", 64) + "/terminal", "Its server no longer has it"},
		"without access":      {containersURL(p) + "/" + p.servers[1].id + "/" + db.id + "/terminal", "run worker-install on it"},
	} {
		conn, err := dialTerminal(t, srv, tt.path+"/session", token, srv.URL)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		conn.expectEnd(name, "error", tt.text)
	}
}

// The checkbox that lets myLab manage the servers' containers is a
// bare-metal project's alone, on by default, and off when it's unchecked.
func TestInstallWorkersManagesContainers(t *testing.T) {
	api := newFakeAPI().withAdmin()
	p := withBareMetal(api)
	admin := signedInAs(t, api, adminEmail)
	install := "/projects/" + p.id + "/workers/install"

	rec := admin.get(install)
	checkPage(t, "GET Install workers", rec, http.StatusOK, "Let myLab manage this server's containers",
		"which amounts to root on the server", dockerAccessStep)
	checkHTML(t, "GET Install workers", rec, `<input id="param-manage_containers" name="param-manage_containers" value="true" type="checkbox" class="peer checkbox"`)
	if strings.Contains(rec.Body.String(), "--groups docker mylab-worker\ninstall") {
		t.Error("GET Install workers: the manual way always gives access to Docker")
	}
	for _, tt := range []struct {
		form url.Values
		want bool
	}{{url.Values{"param-manage_containers": {"true"}}, true}, {url.Values{}, false}} {
		tt.form.Set("idempotency_key", newIdempotencyKey())
		tt.form.Set("mode", "run")
		admin.postValues(install, tt.form)
		calls := callsOf(api, http.MethodPost, runsAPIPath(p.id))
		var body struct {
			ExtraVars map[string]any `json:"extra_vars"`
		}
		_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
		if got := body.ExtraVars["manage_containers"]; got != tt.want {
			t.Errorf("POST Install workers with %v: manage_containers %v, want %v", tt.form, got, tt.want)
		}
	}

	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	for _, path := range []string{"/workers/install", "/playbooks/builtin/worker-install", "/playbooks/builtin/worker-install/run"} {
		body := admin.get("/projects/" + lab.id + path).Body.String()
		if strings.Contains(body, "manage_containers") || !strings.Contains(body, "reregister") {
			t.Errorf("GET %s of a Swarm project: it has manage_containers, or lacks reregister", path)
		}
	}
}
