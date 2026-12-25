package web

import (
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The users of the servers' tests, besides the fake's admin, who holds no
// role in Lab, but may do anything in it, and its member, who maintains
// it, and the viewer of the SSH keys' tests, neither of whom sees its
// servers: one who holds serverReader, a custom project role that sees the
// servers, and pings them, but changes nothing, and doesn't see the
// project's SSH keys; one who holds serverEditor, which changes them too,
// still without the keys; one who holds serverAdder, which adds them, and
// sees the keys, but may not add one; and one who holds keylessAdder,
// which adds them, but doesn't see the keys, which adding one takes.
const (
	serverReaderEmail = "ora@lab.test"
	serverEditorEmail = "uma@lab.test"
	serverAdderEmail  = "ada@lab.test"
	keylessAdderEmail = "kai@lab.test"
	serverReader      = "server-reader"
	serverEditor      = "server-editor"
	serverAdder       = "server-adder"
	keylessAdder      = "keyless-adder"
)

// The addresses of the hosts of the servers' tests: vm-1 and vm-2, at
// their addresses in the dev lab, and vm-3, at a DNS name.
const (
	vm1Address = "10.213.0.11"
	vm2Address = "10.213.0.12"
	vm3Address = "vm-3.lab.test"
)

// withServersLab adds the users of the servers' tests, their roles, and
// the hosts at vm1Address, vm2Address and vm3Address, to api, which has the
// fake's admin and member, and returns Lab, a project without servers, and
// its SSH key, deploy. vm-1 has an Ed25519 host key; vm-2 an ECDSA one, on
// P-256, and a host name in capitals; and vm-3 an RSA one, and no host
// name, for which hostname prints "(none)".
func withServersLab(api *fakeAPI) (*fakeProject, *fakeSSHKey) {
	api.addUser(viewerEmail, "Vic Viewer", "")
	api.addUser(serverReaderEmail, "Ora Reader", "")
	api.addUser(serverEditorEmail, "Uma Editor", "")
	api.addUser(serverAdderEmail, "Ada Adder", "")
	api.addUser(keylessAdderEmail, "Kai Adder", "")
	api.addRole(serverReader, "project", []string{"project.read", "servers.read"})
	api.addRole(serverEditor, "project", []string{"project.read", "servers.read", "servers.update"})
	api.addRole(serverAdder, "project", []string{"project.read", "ssh_keys.read", "servers.read", "servers.create"})
	api.addRole(keylessAdder, "project", []string{"project.read", "servers.read", "servers.create"})
	api.addHost(vm1Address, "vm-1.lab.test", keyTypeEd25519)
	api.addHost(vm2Address, "VM-2", keyTypeECDSAP256)
	api.addHost(vm3Address, "(none)", keyTypeRSA)
	lab := api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, viewerEmail: {"viewer"}, serverReaderEmail: {serverReader},
		serverEditorEmail: {serverEditor}, serverAdderEmail: {serverAdder}, keylessAdderEmail: {keylessAdder},
	})
	return lab, api.addSSHKey(lab, "deploy", keyTypeEd25519)
}

func serversURL(p *fakeProject) string { return "/projects/" + p.id + "/servers" }
func serverURL(p *fakeProject, s *fakeServer) string {
	return serversURL(p) + "/" + s.id
}

// apiServerCall returns the path, in the API, of s, a server of p.
func apiServerCall(p *fakeProject, s *fakeServer) string { return apiServerPath(p.id, s.id) }

// stepOneURL returns the path of step 1 of Add server in p, filled with
// address, port, user and the SSH key with keyID, as step 2's Back has it.
func stepOneURL(p *fakeProject, address, port, user, keyID string) string {
	return serversURL(p) + "/new?" + url.Values{
		"address": {address}, "port": {port}, "ssh_user": {user}, "ssh_key_id": {keyID},
	}.Encode()
}

// serversNavCurrent is the side navigation's Servers link, current.
func serversNavCurrent(p *fakeProject) string {
	return `<a href="` + serversURL(p) + `" class="sidenav-link" aria-current="page">`
}

// themeBackTo is the theme switch's field that sends the browser back to
// target.
func themeBackTo(target string) string {
	return `<input type="hidden" name="next" value="` + html.EscapeString(target) + `">`
}

// busyFormStart is the start of a busy-form element, with its script.
func busyFormStart() string {
	return `<script type="module" src="` + staticPath("busy-form.js") + `"></script><busy-form class="block">`
}

// serverInput returns the HTML of the text field of a server's form with
// id and name, whose value is value, up to rest, its last attributes, such
// as `required aria-describedby="address-hint">`, or the start of them.
func serverInput(id, name, value, rest string) string {
	return `<input id="` + id + `" name="` + name + `" type="text" value="` + html.EscapeString(value) +
		`" class="field" autocomplete="off" autocapitalize="none" spellcheck="false" ` + rest
}

// hiddenInputPattern is a hidden field of a form, with its name and value.
var hiddenInputPattern = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)

// hiddenFields returns the hidden fields of the form of rec's page that
// posts to action, as the browser posts them.
func hiddenFields(t *testing.T, rec *httptest.ResponseRecorder, action string) map[string]string {
	t.Helper()
	_, form, ok := strings.Cut(rec.Body.String(), `<form method="post" action="`+html.EscapeString(action)+`"`)
	if !ok {
		t.Fatalf("the page has no form that posts to %s", action)
	}
	form, _, _ = strings.Cut(form, "</form>")
	fields := map[string]string{}
	for _, m := range hiddenInputPattern.FindAllStringSubmatch(form, -1) {
		fields[html.UnescapeString(m[1])] = html.UnescapeString(m[2])
	}
	return fields
}

// limiting returns api, but for its calls of method to path, which get a
// 429 that says to try again in seconds.
func limiting(api http.Handler, method, path string, seconds int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == method && r.URL.Path == apiPath+path {
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
			return
		}
		api.ServeHTTP(w, r)
	})
}

func TestServersSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	b := newBrowser(t, Config{}, api, nil)
	page := serverURL(lab, srv)
	for _, target := range []string{serversURL(lab), serversURL(lab) + "/new", page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	values := map[string]string{"name": "vm-2", "address": vm2Address, "ssh_user": "root", "ssh_key_id": key.id, "fingerprint": srv.fingerprint}
	for _, target := range []string{serversURL(lab) + "/probe", serversURL(lab), page, page + "/ping", page + "/host-key/accept", page + "/delete"} {
		checkRedirect(t, "POST "+target+", signed out", b.post(target, values), "/sign-in")
	}
	calls := 0
	for _, path := range []string{
		apiServersPath(lab.id), apiServersPath(lab.id) + "/probe",
		apiServerCall(lab, srv), apiServerCall(lab, srv) + "/ping", apiServerCall(lab, srv) + "/host-key/accept",
	} {
		calls += len(api.callsTo(path))
	}
	if calls > 0 || len(lab.servers) != 1 || lab.servers[0].name != "vm-1" {
		t.Errorf("the requests of a browser that's signed out: %d calls of the servers, and %d servers; want none, and vm-1", calls, len(lab.servers))
	}
}

func TestServerList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := serversURL(lab)
	addLink := `<a href="` + list + `/new" class="btn btn-primary">Add server</a>`

	// Without servers, the list says so, and what to do for those who may
	// add one.
	rec := admin.get(list)
	checkPage(t, "GET the servers, without any", rec, http.StatusOK,
		"The project has no servers yet. Add one once its ~/.ssh/authorized_keys has the public key of one of the project's SSH keys.")
	checkHTML(t, "GET the servers, without any", rec,
		"The hosts that the master manages over SSH. Each has its host key pinned: the master refuses a server that presents another one, "+
			"until someone checks the new key and accepts it.",
		`<title>Servers · Lab · myLab</title>`, `<h1 class="text-heading-04">Servers</h1>`, addLink, serversNavCurrent(lab))
	if strings.Contains(rec.Body.String(), "<table") {
		t.Error("GET the servers, without any: a table, want none")
	}

	// The list follows the API's pages, and keeps its order, that of the
	// servers' IDs. Each server's name links to its page, and a server
	// that presented another host key than the pinned one says so.
	servers := []*fakeServer{
		api.addServer(lab, "vm-1", vm1Address, key),
		api.addServer(lab, "vm-2", vm2Address, key),
		api.addServer(lab, "vm-3", vm3Address, key),
	}
	servers[1].port, servers[1].sshUser, servers[1].clusterRole = 2222, "deploy", clusterRoleManager
	servers[2].address, servers[2].clusterRole = "fd00:213::13", clusterRoleDatabase
	servers[2].pending = &fakePendingKey{keyType: keyTypeRSA, fingerprint: fakeFingerprint("vm-3, made anew"), seen: fakeSeen}
	calls := len(api.callsTo(apiServersPath(lab.id)))
	rec = admin.get(list)
	checkPage(t, "GET the servers", rec, http.StatusOK)
	if n := len(api.callsTo(apiServersPath(lab.id))) - calls; n != 2 {
		t.Errorf("GET the servers: %d calls of the list, want 2, for its 3 servers, 2 a page", n)
	}
	checkHTML(t, "GET the servers", rec,
		`<th scope="col" class="min-w-48">Name</th>`, `<th scope="col" class="min-w-48">Address</th>`, `<th scope="col">User</th>`,
		`<th scope="col">Cluster role</th>`, `<th scope="col">Host key</th>`)
	want := []struct{ address, user, role, status, label string }{
		{"10.213.0.11:22", "root", "Worker", "text-success", "Pinned"},
		{"10.213.0.12:2222", "deploy", "Manager", "text-success", "Pinned"},
		{"[fd00:213::13]:22", "root", "Database", "text-warning", "Changed"},
	}
	for _, b := range []*browser{admin, signedInAs(t, api, serverReaderEmail)} {
		rows := tableRows(b.get(list))
		if len(rows) != len(servers) {
			t.Fatalf("GET the servers: %d rows, want %d", len(rows), len(servers))
		}
		for i, s := range servers {
			for _, w := range []string{
				`<td class="wrap-anywhere"><a href="` + serverURL(lab, s) + `" class="link">` + s.name + `</a></td>`,
				`<td class="font-mono text-code-02 wrap-anywhere">` + want[i].address + `</td>`,
				`<td class="font-mono text-code-02 wrap-anywhere">` + want[i].user + `</td>`,
				`<td class="whitespace-nowrap">` + want[i].role + `</td>`,
				want[i].status, want[i].label + `</span></td>`,
			} {
				if !strings.Contains(rows[i], w) {
					t.Errorf("GET the servers: server %d doesn't contain %s", i+1, w)
				}
			}
		}
	}

	// Adding a server requires servers.create, and ssh_keys.read, for the
	// form's SSH keys: a reader, and an adder who can't see the keys, get
	// no Add server, and the list of a project without servers only says
	// that it has none.
	for _, email := range []string{serverReaderEmail, keylessAdderEmail} {
		rec := signedInAs(t, api, email).get(list)
		checkHTML(t, "GET the servers, as "+email, rec, serversNavCurrent(lab))
		if strings.Contains(rec.Body.String(), addLink) {
			t.Errorf("GET the servers, as %s: Add server, want it only for those who may add one", email)
		}
	}
	checkHTML(t, "GET the servers, as a server adder", signedInAs(t, api, serverAdderEmail).get(list), addLink)
	empty := api.addProject("Empty", map[string][]string{serverReaderEmail: {serverReader}})
	rec = signedInAs(t, api, serverReaderEmail).get(serversURL(empty))
	checkPage(t, "GET the servers of a project without any, as a server reader", rec, http.StatusOK, "The project has no servers yet.")
	if strings.Contains(rec.Body.String(), "Add one") {
		t.Error("GET the servers of a project without any, as a server reader: it says to add one")
	}

	// Seeing the servers requires servers.read, which a maintainer and a
	// viewer lack: they get no Servers link, and the 403 page says what
	// the list takes. A project that the user doesn't see is the 404 page.
	for _, email := range []string{memberEmail, viewerEmail} {
		u := signedInAs(t, api, email)
		checkPage(t, "GET the servers, as "+email, u.get(list), http.StatusForbidden, "Not allowed", serversNotAllowed)
		if strings.Contains(u.get("/projects/"+lab.id).Body.String(), `href="`+list+`"`) {
			t.Errorf("GET the project, as %s: a Servers link, want none", email)
		}
	}
	for _, email := range []string{adminEmail, serverReaderEmail} {
		if !strings.Contains(signedInAs(t, api, email).get("/projects/"+lab.id).Body.String(), `<a href="`+list+`" class="sidenav-link">`) {
			t.Errorf("GET the project, as %s: no Servers link", email)
		}
	}
	hidden := api.addProject("Hidden", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET the servers of a project that the user doesn't see", signedInAs(t, api, serverReaderEmail).get(serversURL(hidden)),
		http.StatusNotFound, "Page not found", "The project doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiServersPath(lab.id)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET the servers when the API fails", fails.get(list), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestAddServer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	backup := api.addSSHKey(lab, "backup", keyTypeRSA)
	admin := signedInAs(t, api, adminEmail)
	form, probe, create := serversURL(lab)+"/new", serversURL(lab)+"/probe", serversURL(lab)
	probeCall := apiServersPath(lab.id) + "/probe"

	// Step 1 asks how the master reaches the server, with the port 22,
	// and the project's SSH keys to choose from.
	rec := admin.get(form)
	checkPage(t, "GET Add server", rec, http.StatusOK,
		"An IP address, or a DNS name that the master can resolve, without a scheme or a port.",
		"The server's SSH port: 22, unless its SSH listens on another one.",
		"The user that the master signs in as, such as root. Its ~/.ssh/authorized_keys on the server needs the SSH key's public key.",
		"The project's SSH key that the master signs in with.")
	checkHTML(t, "GET Add server", rec,
		"Step 1 of 2. The master connects to the server, signs in as the user with the SSH key, and runs hostname && uname -m. "+
			"It saves nothing yet: next, you check the host key that the server presented.",
		`<title>Add server · Lab · myLab</title>`,
		`<h1 class="text-heading-04">Add server</h1>`,
		busyFormStart()+`<form method="post" action="`+probe+`" class="panel space-y-8 p-4">`,
		serverInput("address", "address", "", `required aria-describedby="address-hint">`),
		serverInput("port", "port", "22", `inputmode="numeric" aria-describedby="port-hint">`),
		serverInput("ssh-user", "ssh_user", "", `required aria-describedby="ssh-user-hint">`),
		`<select id="ssh-key" name="ssh_key_id" class="field" aria-describedby="ssh-key-hint">`,
		`<option value="`+key.id+`">deploy</option>`, `<option value="`+backup.id+`">backup</option>`,
		`<a href="`+serversURL(lab)+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-primary" data-busy="Probing…">Probe server</button>`,
		themeBackTo(form),
		serversNavCurrent(lab))

	// Step 2's Back fills it in, from the query.
	filled := stepOneURL(lab, vm2Address, "2222", "deploy", backup.id)
	rec = admin.get(filled)
	checkPage(t, "GET Add server, filled in", rec, http.StatusOK)
	checkHTML(t, "GET Add server, filled in", rec,
		serverInput("address", "address", vm2Address, "required"),
		serverInput("port", "port", "2222", "inputmode"),
		serverInput("ssh-user", "ssh_user", "deploy", "required"),
		`<option value="`+backup.id+`" selected>backup</option>`,
		themeBackTo(filled))

	// A project without SSH keys gets the way to add one instead, for
	// those who may, and a probe of it changes nothing.
	bare := api.addProject("Bare", map[string][]string{serverAdderEmail: {serverAdder}})
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"GET":        admin.get(serversURL(bare) + "/new"),
		"POST probe": admin.post(serversURL(bare)+"/probe", map[string]string{"address": vm1Address, "ssh_user": "root", "ssh_key_id": key.id}),
	} {
		name += " Add server of a project without SSH keys"
		checkPage(t, name, rec, http.StatusOK, "No SSH keys.")
		checkHTML(t, name, rec,
			"The master signs in to a server with one of the project's SSH keys, and the project has none yet. "+
				"Add one, then add its public key to the server's ~/.ssh/authorized_keys.",
			`<a href="`+html.EscapeString(sshKeysURL(bare)+"/new?source=generate")+`" class="btn btn-primary">Add SSH key</a>`,
			themeBackTo(serversURL(bare)+"/new"))
		if strings.Contains(rec.Body.String(), `<form method="post" action="`+serversURL(bare)+`/probe"`) {
			t.Errorf("%s: the form, want none", name)
		}
	}
	if n := len(callsOf(api, http.MethodPost, apiServersPath(bare.id)+"/probe")); n != 0 {
		t.Errorf("POST probe of a project without SSH keys: %d probes, want none", n)
	}
	rec = signedInAs(t, api, serverAdderEmail).get(serversURL(bare) + "/new")
	checkHTML(t, "GET Add server of a project without SSH keys, as a server adder", rec,
		"The master signs in to a server with one of the project's SSH keys, and the project has none yet. Someone who may add SSH keys has to add one first.")
	if strings.Contains(rec.Body.String(), "Add SSH key</a>") {
		t.Error("GET Add server of a project without SSH keys, as a server adder: Add SSH key, want it only for those who may add one")
	}

	// A probe that reaches the server answers step 2: the host key that the
	// server presented, and the command that prints its fingerprint on the
	// server, each with a button that copies it, and what else the probe
	// found. The suggested name is the host name's first label. The probe
	// saves nothing, and the form posts the connection, and what the probe
	// found, in hidden fields; Back goes to step 1, filled in.
	fp := api.hosts[vm1Address].fingerprint
	rec = admin.post(probe, map[string]string{"address": " " + vm1Address + " ", "port": " ", "ssh_user": " root ", "ssh_key_id": key.id})
	wantBody := map[string]string{"address": `"` + vm1Address + `"`, "port": "22", "ssh_user": `"root"`, "ssh_key_id": `"` + key.id + `"`}
	if got := lastBodyOf(t, api, http.MethodPost, probeCall); !maps.Equal(got, wantBody) {
		t.Errorf("POST probe: the API got %v, want %v", got, wantBody)
	}
	back := stepOneURL(lab, vm1Address, "22", "root", key.id)
	checkPage(t, "POST probe", rec, http.StatusOK,
		"1 to 63 lowercase letters, digits and hyphens, unique in the project: the server's host name in Ansible inventories.",
		"The server's role in the project's Docker Swarm cluster, which applies the next time the cluster playbook runs; "+
			"or Database, a database server, in no cluster, which the cluster playbook never targets.")
	checkHTML(t, "POST probe", rec,
		"Step 2 of 2. The master reached the server. Check that the host key is the server's: run the command below on the server, "+
			"from its console or a session that you trust, and compare the fingerprint that it prints. "+
			"Adding the server pins the key, and the master then refuses the server should it present another one.",
		`<title>Add server · Lab · myLab</title>`,
		`<dt class="label">Host key fingerprint (SHA-256)</dt><dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+fp+`</dd>`,
		`<copy-button for="host-key"`,
		`<dt class="label">Command that prints it on the server</dt>`+
			`<dd id="check-command" class="font-mono text-code-02 wrap-anywhere">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</dd>`,
		`<copy-button for="check-command"`,
		`<dt class="label">Host key type</dt><dd class="text-body-compact-01">Ed25519</dd>`,
		`<dt class="label">Latency</dt><dd class="text-body-compact-01">12 ms</dd>`,
		`<dt class="label">Host name</dt><dd class="font-mono text-code-02 wrap-anywhere">vm-1.lab.test</dd>`,
		`<dt class="label">Architecture</dt><dd class="font-mono text-code-02 wrap-anywhere">x86_64</dd>`,
		`<dt class="label">Address</dt><dd class="font-mono text-code-02 wrap-anywhere">10.213.0.11:22</dd>`,
		`<dt class="label">User</dt><dd class="font-mono text-code-02 wrap-anywhere">root</dd>`,
		`<dt class="label">SSH key</dt><dd class="text-body-compact-01 wrap-anywhere">deploy</dd>`,
		busyFormStart()+`<form method="post" action="`+create+`" class="panel space-y-8 p-4">`,
		serverInput("name", "name", "vm-1", `required aria-describedby="name-hint">`),
		descriptionPrefix+"</textarea>",
		`<select id="cluster-role" name="cluster_role" class="field" aria-describedby="cluster-role-hint">`,
		`<option value="worker" selected>Worker</option>`, `<option value="manager">Manager</option>`,
		`<option value="database">Database: a database server, in no cluster</option>`,
		`<a href="`+html.EscapeString(back)+`" class="btn btn-secondary">Back</a>`,
		`<button type="submit" class="btn btn-primary" data-busy="Adding…">Add server</button>`,
		themeBackTo(back),
		serversNavCurrent(lab))
	wantHidden := map[string]string{
		"address": vm1Address, "port": "22", "ssh_user": "root", "ssh_key_id": key.id,
		"hostname": "vm-1.lab.test", "arch": "x86_64", "host_key_type": keyTypeEd25519, "host_key_fingerprint": fp, "latency_ms": "12",
	}
	if got := hiddenFields(t, rec, create); !maps.Equal(got, wantHidden) {
		t.Errorf("POST probe: step 2 posts %v, want %v", got, wantHidden)
	}
	if len(lab.servers) != 0 {
		t.Errorf("POST probe: %d servers, want none", len(lab.servers))
	}
	rec = admin.get(back)
	checkHTML(t, "GET Back", rec,
		serverInput("address", "address", vm1Address, "required"),
		serverInput("port", "port", "22", "inputmode"),
		serverInput("ssh-user", "ssh_user", "root", "required"),
		`<option value="`+key.id+`" selected>deploy</option>`)

	// The suggested name is in lower case, and there's none for a host
	// name whose first label isn't a name. The command prints the
	// fingerprint of the key of the type that the server presented.
	for _, tc := range []struct{ address, hostname, name, keyType, file string }{
		{vm2Address, "VM-2", "vm-2", "ECDSA, P-256", "ssh_host_ecdsa_key.pub"},
		{vm3Address, "(none)", "", "RSA", "ssh_host_rsa_key.pub"},
	} {
		name := "POST probe of " + tc.address
		rec := admin.post(probe, map[string]string{"address": tc.address, "port": "22", "ssh_user": "root", "ssh_key_id": backup.id})
		checkPage(t, name, rec, http.StatusOK)
		checkHTML(t, name, rec,
			`<dt class="label">Host name</dt><dd class="font-mono text-code-02 wrap-anywhere">`+tc.hostname+`</dd>`,
			serverInput("name", "name", tc.name, "required"),
			`<dt class="label">Host key type</dt><dd class="text-body-compact-01">`+tc.keyType+`</dd>`,
			`<dd id="check-command" class="font-mono text-code-02 wrap-anywhere">ssh-keygen -lf /etc/ssh/`+tc.file+`</dd>`,
			`<dt class="label">SSH key</dt><dd class="text-body-compact-01 wrap-anywhere">backup</dd>`)
	}

	// A probe that fails answers step 1 again, as it was posted, with what
	// failed, and what to check.
	api.addHost("10.213.0.14", "vm-4", keyTypeEd25519).commandFails = true
	for _, tc := range []struct {
		name, address, port, user string
		texts                     []string
	}{
		{"an address that doesn't resolve", "10.213.0.99", "22", "root", []string{"Server unreachable.",
			"The address doesn't resolve. Check the address and the port, and that the master can reach the server."}},
		{"a port that nothing listens on", vm1Address, "2222", "root", []string{"Server unreachable.",
			"The server refused the connection: nothing listens on the port. Check the address and the port, and that the master can reach the server."}},
		{"a server that doesn't answer", fakeSlowAddress, "22", "root", []string{"Server timed out.",
			"The server didn't accept the connection within 10s. " +
				"Check the address and the port, and that no firewall drops the master's connections."}},
		{"a user that may not sign in", vm1Address, "22", "deploy", []string{"Sign-in refused.",
			"The server refused the SSH key for the user deploy. " +
				"Check the user, and that its ~/.ssh/authorized_keys on the server has the SSH key's public key."}},
		{"a command that fails", "10.213.0.14", "22", "root", []string{"Command failed.",
			"The command exited with status 127: sh: 1: uname: not found. The master signed in, " +
				"but hostname && uname -m didn't print the server's host name and architecture: check the user's shell on the server."}},
	} {
		name := "POST probe of " + tc.name
		rec := admin.post(probe, map[string]string{"address": tc.address, "port": tc.port, "ssh_user": tc.user, "ssh_key_id": key.id})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, tc.texts...)
		checkHTML(t, name, rec,
			`<div role="alert" class="notice notice-error">`,
			`<form method="post" action="`+probe+`" class="panel space-y-8 p-4">`,
			serverInput("address", "address", tc.address, "required"),
			serverInput("port", "port", tc.port, "inputmode"),
			serverInput("ssh-user", "ssh_user", tc.user, "required"),
			`<option value="`+key.id+`" selected>deploy</option>`,
			themeBackTo(stepOneURL(lab, tc.address, tc.port, tc.user, key.id)))
	}

	// A port that isn't one gets its error, without a probe.
	probes := len(callsOf(api, http.MethodPost, probeCall))
	for _, port := range []string{"ssh", "0", "65536", "22.5"} {
		name := "POST probe with the port " + port
		rec := admin.post(probe, map[string]string{"address": vm1Address, "port": port, "ssh_user": "root", "ssh_key_id": key.id})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "Server not added.", "Fix the error below and try again.", portError)
		checkHTML(t, name, rec,
			serverInput("port", "port", port, `inputmode="numeric" aria-invalid="true" aria-describedby="port-error">`),
			`<p id="port-error" class="error">`+portError+`</p>`)
	}
	if n := len(callsOf(api, http.MethodPost, probeCall)) - probes; n != 0 {
		t.Errorf("POST probe with ports that aren't ones: %d probes, want none", n)
	}

	// The fields that the API refuses say what's wrong, under them.
	for _, tc := range []struct {
		name, address, user, keyID string
		html, err                  string
	}{
		{"an empty address", " ", "root", key.id,
			`required aria-invalid="true" aria-describedby="address-error">`,
			"Address must be an IP address, or a DNS name of up to 253 characters, without a scheme or a port."},
		{"an address with a scheme", "ssh://" + vm1Address, "root", key.id,
			`required aria-invalid="true" aria-describedby="address-error">`,
			"Address isn't an IP address or a DNS name of up to 253 characters, without a scheme or a port."},
		{"a user that isn't one", vm1Address, "Root", key.id,
			`<p id="ssh-user-error" class="error">`,
			"User must be a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -."},
		{"an SSH key that isn't the project's", vm1Address, "root", "key-gone",
			`<select id="ssh-key" name="ssh_key_id" class="field" aria-invalid="true" aria-describedby="ssh-key-error">`,
			"Choose one of the project's SSH keys."},
	} {
		name := "POST probe with " + tc.name
		rec := admin.post(probe, map[string]string{"address": tc.address, "port": "22", "ssh_user": tc.user, "ssh_key_id": tc.keyID})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "Server not added.", "Fix the error below and try again.", tc.err)
		checkHTML(t, name, rec, `<form method="post" action="`+probe+`" class="panel space-y-8 p-4">`, tc.html)
	}

	// Any other failure gets its notice, on step 1. A permission that the
	// user lost, or a project that's gone, is the error page.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the API fails", failing(api, http.MethodPost, probeCall), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
		{"the API limits the probes", limiting(api, http.MethodPost, probeCall, 42), http.StatusTooManyRequests,
			[]string{"Too many attempts.", "Try again in 42 seconds."}},
		{"the user lost servers.create", refusing(api, http.MethodPost, probeCall, http.StatusForbidden, "permission_denied",
			"the operation requires the permission servers.create"), http.StatusForbidden, []string{"Not allowed", "The operation requires the permission servers.create."}},
		{"the project is gone", refusing(api, http.MethodPost, probeCall, http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		name := "POST probe when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.post(probe, map[string]string{"address": vm1Address, "port": "22", "ssh_user": "root", "ssh_key_id": key.id})
		checkPage(t, name, rec, tc.status, tc.texts...)
		if tc.status == http.StatusInternalServerError || tc.status == http.StatusTooManyRequests {
			checkHTML(t, name, rec, `<form method="post" action="`+probe+`" class="panel space-y-8 p-4">`, serverInput("address", "address", vm1Address, "required"))
		}
		retryAfter := ""
		if tc.status == http.StatusTooManyRequests {
			retryAfter = "42"
		}
		if got := rec.Header().Get("Retry-After"); got != retryAfter {
			t.Errorf("%s: Retry-After %q, want %q", name, got, retryAfter)
		}
	}

	// Adding a server requires servers.create, which a reader and a
	// maintainer lack, and ssh_keys.read, for the form's SSH keys: the
	// 403 page says which, and the API isn't asked to probe.
	probes = len(callsOf(api, http.MethodPost, probeCall))
	for _, tc := range []struct{ email, message string }{
		{serverReaderEmail, addServerNotAllowed},
		{memberEmail, addServerNotAllowed},
		{keylessAdderEmail, addServerNeedsKeys},
	} {
		u := signedInAs(t, api, tc.email)
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"GET Add server": u.get(form),
			"POST probe":     u.post(probe, map[string]string{"address": vm1Address, "port": "22", "ssh_user": "root", "ssh_key_id": key.id}),
		} {
			checkPage(t, name+", as "+tc.email, rec, http.StatusForbidden, "Not allowed", tc.message)
		}
	}
	if n := len(callsOf(api, http.MethodPost, probeCall)) - probes; n != 0 {
		t.Errorf("POST probe, as those who may not add servers: %d probes, want none", n)
	}
	checkPage(t, "GET Add server, as a server adder", signedInAs(t, api, serverAdderEmail).get(form), http.StatusOK)
}

func TestCreateServer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	admin := signedInAs(t, api, adminEmail)
	probe, create := serversURL(lab)+"/probe", serversURL(lab)
	createCall := apiServersPath(lab.id)

	// confirm probes the server at address, as step 1 does, and returns
	// what step 2's form posts: what the probe found, in its hidden
	// fields, and name, and an empty description, for a worker.
	confirm := func(address, name string) map[string]string {
		t.Helper()
		rec := admin.post(probe, map[string]string{"address": address, "port": "22", "ssh_user": "root", "ssh_key_id": key.id})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST probe of %s: status %d, want %d", address, rec.Code, http.StatusOK)
		}
		values := hiddenFields(t, rec, create)
		values["name"], values["description"], values["cluster_role"] = name, "", clusterRoleWorker
		return values
	}

	// Adding the server pins the host key that its user checked, and goes
	// to its page, which says so, once.
	values := confirm(vm1Address, "vm-1")
	values["description"], values["cluster_role"] = "The first VM.\r\nIn the dev lab.", clusterRoleManager
	rec := admin.post(create, values)
	if len(lab.servers) != 1 {
		t.Fatalf("POST Add server: %d servers, want 1", len(lab.servers))
	}
	srv := lab.servers[0]
	checkRedirect(t, "POST Add server", rec, serverURL(lab, srv))
	fp := api.hosts[vm1Address].fingerprint
	want := map[string]string{
		"name": `"vm-1"`, "description": `"The first VM.\nIn the dev lab."`, "address": `"` + vm1Address + `"`, "port": "22",
		"ssh_user": `"root"`, "ssh_key_id": `"` + key.id + `"`, "cluster_role": `"manager"`, "expected_host_key_fingerprint": `"` + fp + `"`,
	}
	if got := lastBodyOf(t, api, http.MethodPost, createCall); !maps.Equal(got, want) {
		t.Errorf("POST Add server: the API got %v, want %v", got, want)
	}
	if srv.fingerprint != fp || srv.clusterRole != clusterRoleManager || srv.description != "The first VM.\nIn the dev lab." {
		t.Errorf("POST Add server: the server has the host key %s, the role %s and the description %q", srv.fingerprint, srv.clusterRole, srv.description)
	}
	rec = admin.get(serverURL(lab, srv))
	checkPage(t, "GET the server after it", rec, http.StatusOK,
		"Server added.", "The master pinned its host key, and refuses the server should it present another one.")
	checkHTML(t, "GET the server after it", rec, `<div role="status" class="notice notice-success">`, `<h1 class="text-heading-04 wrap-anywhere">vm-1</h1>`)
	if contains(admin.get(serverURL(lab, srv)), "Server added.") {
		t.Error("GET the server again: it says again that it was added")
	}

	// What fails for the connection answers step 1, filled with it, to
	// probe the server again: an SSH key that's gone since the probe; a
	// probe that fails now; a server that presents another host key than
	// the one that the user checked; another server's host; and a port
	// that isn't one, which the UI checks itself.
	h2 := api.hosts[vm2Address]
	for _, tc := range []struct {
		name   string
		change func(values map[string]string)
		undo   func()
		status int
		notice string
		texts  []string
	}{
		{"an SSH key that's gone", func(values map[string]string) { values["ssh_key_id"] = "key-gone" }, nil,
			http.StatusUnprocessableEntity, "notice-error",
			[]string{"Server not added.", "Fix the error below and try again.", "Choose one of the project's SSH keys."}},
		{"a probe that fails", func(map[string]string) { h2.users = nil }, func() { h2.users = []string{"root"} },
			http.StatusUnprocessableEntity, "notice-error",
			[]string{"Sign-in refused.", "The server refused the SSH key for the user root. " +
				"Check the user, and that its ~/.ssh/authorized_keys on the server has the SSH key's public key."}},
		{"another host key", func(map[string]string) { h2.rekey() }, nil,
			http.StatusUnprocessableEntity, "notice-warning",
			[]string{"Host key changed.", "The server presented another host key than the one that you checked, so the master didn't add it. " +
				"Probe the server again, and check the new key's fingerprint on the server."}},
		{"another server's host", func(values map[string]string) {
			for name, value := range confirm(vm1Address, "vm-1b") {
				values[name] = value
			}
		}, nil,
			http.StatusConflict, "notice-error",
			[]string{"Server not added.",
				"The host is already registered: another server has its host key pinned, and a host can be one server, in one project, at most."}},
		{"a port that isn't one", func(values map[string]string) { values["port"] = "x" }, nil,
			http.StatusUnprocessableEntity, "notice-error",
			[]string{"Server not added.", "Fix the error below and try again.", portError}},
	} {
		name := "POST Add server with " + tc.name
		values := confirm(vm2Address, "vm-2")
		tc.change(values)
		rec := admin.post(create, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<title>Add server · Lab · myLab</title>`,
			`<div role="alert" class="notice `+tc.notice+`">`,
			`<form method="post" action="`+probe+`" class="panel space-y-8 p-4">`,
			serverInput("address", "address", values["address"], "required"),
			serverInput("port", "port", values["port"], "inputmode"),
			serverInput("ssh-user", "ssh_user", "root", "required"),
			themeBackTo(stepOneURL(lab, values["address"], values["port"], "root", values["ssh_key_id"])))
		if len(lab.servers) != 1 {
			t.Errorf("%s: %d servers, want 1", name, len(lab.servers))
		}
		if tc.undo != nil {
			tc.undo()
		}
	}

	// What fails for what the server is answers step 2 again, with what
	// the probe found, and what was posted, and says what's wrong.
	for _, tc := range []struct {
		name, serverName, description, role string
		status                              int
		texts                               []string
	}{
		{"a name that's taken", "vm-1", "Kept.", clusterRoleWorker, http.StatusConflict,
			[]string{"Server not added.", "Fix the error below and try again.", "Name is taken."}},
		{"a name that isn't one", "VM_2", "Kept.", clusterRoleWorker, http.StatusUnprocessableEntity,
			[]string{"Server not added.", "Fix the error below and try again.",
				"Name must be 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last."}},
		{"a description that's too long", "vm-2", strings.Repeat("a", 10001), clusterRoleWorker, http.StatusUnprocessableEntity,
			[]string{"Server not added.", "Description must be at most 10,000 characters."}},
		{"a cluster role that isn't one", "vm-2", "Kept.", "leader", http.StatusUnprocessableEntity,
			[]string{"Server not added.", "Choose a cluster role."}},
		{"a name and a cluster role that aren't ones", "-vm-2", "Kept.", "leader", http.StatusUnprocessableEntity,
			[]string{"Server not added.", "Fix the errors below and try again.",
				"Name must be 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last.", "Choose a cluster role."}},
		{"a name that the API fails", brokenName, "Kept.", clusterRoleWorker, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST Add server with " + tc.name
		values := confirm(vm2Address, tc.serverName)
		values["description"], values["cluster_role"] = tc.description, tc.role
		rec := admin.post(create, values)
		back := stepOneURL(lab, vm2Address, "22", "root", key.id)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<title>Add server · Lab · myLab</title>`,
			`<div role="alert" class="notice notice-error">`,
			`<dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+h2.fingerprint+`</dd>`,
			busyFormStart()+`<form method="post" action="`+create+`" class="panel space-y-8 p-4">`,
			serverInput("name", "name", tc.serverName, "required"),
			"\n"+tc.description+"</textarea>",
			`<a href="`+html.EscapeString(back)+`" class="btn btn-secondary">Back</a>`,
			themeBackTo(back))
		got := hiddenFields(t, rec, create)
		for _, field := range []string{"address", "port", "ssh_user", "ssh_key_id", "hostname", "arch", "host_key_type", "host_key_fingerprint", "latency_ms"} {
			if got[field] != values[field] {
				t.Errorf("%s: step 2 posts the %s %q, want %q", name, field, got[field], values[field])
			}
		}
		if len(lab.servers) != 1 {
			t.Errorf("%s: %d servers, want 1", name, len(lab.servers))
		}
	}
	rec = admin.post(create, confirm(vm2Address, "vm-1"))
	checkHTML(t, "POST Add server with a name that's taken", rec,
		serverInput("name", "name", "vm-1", `required aria-invalid="true" aria-describedby="name-error">`),
		`<p id="name-error" class="error">Name is taken.</p>`)

	// Adding a server requires servers.create and ssh_keys.read: the 403
	// page says which, and the API isn't asked to add one. A permission
	// that the user lost, or a project that's gone, is the error page.
	values = confirm(vm2Address, "vm-2")
	posts := len(callsOf(api, http.MethodPost, createCall))
	for _, tc := range []struct{ email, message string }{
		{serverReaderEmail, addServerNotAllowed},
		{keylessAdderEmail, addServerNeedsKeys},
	} {
		checkPage(t, "POST Add server, as "+tc.email, signedInAs(t, api, tc.email).post(create, values), http.StatusForbidden, "Not allowed", tc.message)
	}
	if n := len(callsOf(api, http.MethodPost, createCall)) - posts; n != 0 {
		t.Errorf("POST Add server, as those who may not add servers: %d calls to add one, want none", n)
	}
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the user lost servers.create", refusing(api, http.MethodPost, createCall, http.StatusForbidden, "permission_denied",
			"the operation requires the permission servers.create"), http.StatusForbidden, []string{"Not allowed", "The operation requires the permission servers.create."}},
		{"the project is gone", refusing(api, http.MethodPost, createCall, http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "POST Add server when "+tc.name, b.post(create, values), tc.status, tc.texts...)
	}

	// A server adder may add one.
	rec = signedInAs(t, api, serverAdderEmail).post(create, values)
	if len(lab.servers) != 2 {
		t.Fatalf("POST Add server, as a server adder: %d servers, want 2", len(lab.servers))
	}
	checkRedirect(t, "POST Add server, as a server adder", rec, serverURL(lab, lab.servers[1]))
}

func TestServerPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	api.addSSHKey(lab, "backup", keyTypeRSA)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	srv.description = "The first VM."
	page := serverURL(lab, srv)
	pinned := srv.fingerprint

	// The page shows the server, with its host key and ID, each with a
	// button that copies it, and Ping server; and, for those who may, the
	// form of the server, and the way to delete it.
	rec := signedInAs(t, api, adminEmail).get(page)
	checkPage(t, "GET a server", rec, http.StatusOK, deleteServerWarning,
		"1 to 63 lowercase letters, digits and hyphens, unique in the project: the server's host name in Ansible inventories.",
		"The project's SSH key that the master signs in with.")
	checkHTML(t, "GET a server", rec,
		"The master manages the server over SSH, and refuses it should it present another host key than the pinned one. "+
			"Ping server checks that the master can still sign in.",
		`<title>vm-1 · Lab · myLab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">vm-1</h1>`,
		busyFormStart()+`<form method="post" action="`+page+`/ping">`+
			`<button type="submit" class="btn btn-primary" data-busy="Pinging…">Ping server</button></form></busy-form>`,
		`<dt class="label">Address</dt><dd class="font-mono text-code-02 wrap-anywhere">10.213.0.11:22</dd>`,
		`<dt class="label">User</dt><dd class="font-mono text-code-02 wrap-anywhere">root</dd>`,
		`<dt class="label">SSH key</dt><dd class="text-body-compact-01 wrap-anywhere"><a href="`+sshKeyURL(lab, key)+`" class="link">deploy</a></dd>`,
		`<dt class="label">Cluster role</dt><dd class="text-body-compact-01">Worker</dd>`,
		`<dt class="label">Host key fingerprint (SHA-256)</dt><dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+pinned+`</dd>`,
		`<copy-button for="host-key"`,
		`<dt class="label">Host key type</dt><dd class="text-body-compact-01">Ed25519</dd>`,
		`<dt class="label">ID</dt><dd id="server-id" class="font-mono text-code-02 wrap-anywhere">`+srv.id+`</dd>`,
		`<copy-button for="server-id"`,
		`<dt class="label">Created (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<dt class="label">Updated (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<h2 class="text-heading-03">Edit server</h2>`,
		"A change of the address, the port, the user or the SSH key probes the server before it's saved. "+
			"After a change of the address or the port, the master pins the host key that the server presents there: check its fingerprint on the server then.",
		busyFormStart()+`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		serverInput("name", "name", "vm-1", "required"),
		"\nThe first VM.</textarea>",
		`<option value="worker" selected>Worker</option>`,
		serverInput("address", "address", vm1Address, "required"),
		serverInput("port", "port", "22", "inputmode"),
		serverInput("ssh-user", "ssh_user", "root", "required"),
		`<option value="`+key.id+`" selected>deploy</option>`,
		`<button type="submit" class="btn btn-primary" data-busy="Saving…">Save</button>`,
		`<h2 class="text-heading-03">Delete server</h2>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete server</a>`,
		themeBackTo(page),
		serversNavCurrent(lab))
	for _, s := range []string{`<dt class="label">Description</dt>`, `id="new-host-key"`, "Accept new host key"} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a server: the page contains %s", s)
		}
	}

	// A reader sees the server, with its description, and its SSH key's
	// ID, since they can't see the project's keys, and pings it, but
	// changes nothing.
	rec = signedInAs(t, api, serverReaderEmail).get(page)
	checkPage(t, "GET a server, as a server reader", rec, http.StatusOK, pinned)
	checkHTML(t, "GET a server, as a server reader", rec,
		`<dt class="label">Description</dt><dd class="text-body-01 whitespace-pre-wrap wrap-anywhere">The first VM.</dd>`,
		`<dt class="label">SSH key</dt><dd class="font-mono text-code-02 wrap-anywhere">`+key.id+`</dd>`,
		`<form method="post" action="`+page+`/ping">`,
		`<copy-button for="host-key"`, `<copy-button for="server-id"`)
	for _, s := range []string{`<form method="post" action="` + page + `"`, `href="` + page + `/delete"`, "Edit server"} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a server, as a server reader: the page contains %s, want it only for those who may", s)
		}
	}

	// An editor gets the form, with the server's SSH key, which they can't
	// change without seeing the project's keys, and no way to delete it.
	rec = signedInAs(t, api, serverEditorEmail).get(page)
	checkHTML(t, "GET a server, as a server editor", rec,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		`<dl><dt class="label">SSH key</dt><dd class="text-body-compact-01 wrap-anywhere">`+key.id+`</dd>`+
			`<dd class="helper">Choosing another key requires the permission ssh_keys.read.</dd></dl>`,
		`<input type="hidden" name="ssh_key_id" value="`+key.id+`">`)
	for _, s := range []string{`<select id="ssh-key"`, `href="` + page + `/delete"`} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a server, as a server editor: the page contains %s", s)
		}
	}

	// A server that presented another host key shows it beside the pinned
	// one, with when the master first saw it, and the command that prints
	// it on the server; and, for those who may change the server, the way
	// to accept it, which posts the fingerprint that the page shows.
	h := api.hosts[vm1Address]
	h.rekey()
	srv.pending = &fakePendingKey{keyType: keyTypeEd25519, fingerprint: h.fingerprint, seen: fakeSeen}
	acceptForm := busyFormStart() + `<form method="post" action="` + page + `/host-key/accept">` +
		`<input type="hidden" name="fingerprint" value="` + h.fingerprint + `"> ` +
		`<button type="submit" class="btn btn-primary" data-busy="Accepting…">Accept new host key</button></form>`
	for _, email := range []string{adminEmail, serverEditorEmail} {
		rec := signedInAs(t, api, email).get(page)
		name := "GET a server with a new host key, as " + email
		checkPage(t, name, rec, http.StatusOK, "Host key changed.")
		checkHTML(t, name, rec,
			`<h2 class="sr-only">New host key</h2>`,
			`<div role="alert" class="notice notice-warning">`,
			"The server presented another host key than the pinned one, so the master refuses to connect to it. "+
				"That's expected after the server is reinstalled, or its host keys are made anew; otherwise, it may be an attack. "+
				"Check the new key's fingerprint on the server, with the command below, before anyone accepts it.",
			`<dt class="label">Pinned host key</dt><dd class="text-body-compact-01">Ed25519</dd>`+
				`<dd class="mt-1 font-mono text-code-02 wrap-anywhere">`+pinned+`</dd>`,
			`<dt class="label">New host key, seen 2026-03-15 07:41 UTC</dt><dd class="text-body-compact-01">Ed25519</dd>`+
				`<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`,
			`<copy-button for="new-host-key"`,
			`<dt class="label">Command that prints the new key's fingerprint on the server</dt>`+
				`<dd id="check-command" class="font-mono text-code-02 wrap-anywhere">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</dd>`,
			acceptForm)
	}
	rec = signedInAs(t, api, serverReaderEmail).get(page)
	checkHTML(t, "GET a server with a new host key, as a server reader", rec,
		`<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`,
		`<p class="helper">Accepting the new key requires the permission servers.update.</p>`)
	if strings.Contains(rec.Body.String(), `action="`+page+`/host-key/accept"`) {
		t.Error("GET a server with a new host key, as a server reader: the way to accept it, want it only for those who may")
	}

	// Seeing a server requires servers.read. A server that doesn't exist,
	// or that's another project's, is the 404 page.
	for _, email := range []string{memberEmail, viewerEmail} {
		checkPage(t, "GET a server, as "+email, signedInAs(t, api, email).get(page), http.StatusForbidden, "Not allowed", serversNotAllowed)
	}
	other := api.addProject("Other", nil)
	theirs := api.addServer(other, "vm-2", vm2Address, key)
	admin := signedInAs(t, api, adminEmail)
	for name, target := range map[string]string{
		"a server that doesn't exist":  serversURL(lab) + "/srv-gone",
		"another project's server":     serversURL(lab) + "/" + theirs.id,
		"a server's page under a typo": serversURL(lab) + "x/" + srv.id,
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found")
	}
	checkPage(t, "GET a server that doesn't exist", admin.get(serversURL(lab)+"/srv-gone"), http.StatusNotFound, "The server doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiServerCall(lab, srv)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET a server when the API fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestSaveServer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	backup := api.addSSHKey(lab, "backup", keyTypeRSA)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	api.addServer(lab, "vm-2", vm2Address, key)
	admin := signedInAs(t, api, adminEmail)
	page := serverURL(lab, srv)
	call := apiServerCall(lab, srv)
	h := api.hosts[vm1Address]

	// form returns what the server's form posts, filled with the server
	// as it is, with changes.
	form := func(changes map[string]string) map[string]string {
		values := map[string]string{
			"name": srv.name, "description": srv.description, "cluster_role": srv.clusterRole,
			"address": srv.address, "port": strconv.Itoa(srv.port), "ssh_user": srv.sshUser, "ssh_key_id": srv.sshKeyID,
		}
		maps.Copy(values, changes)
		return values
	}

	// The API gets the whole form, with the description's line breaks as
	// LF, and no fingerprint, and the page says that the server is saved.
	rec := admin.post(page, form(map[string]string{
		"name": "web-1", "description": "Serves the web.\r\nBehind the proxy.", "cluster_role": clusterRoleManager,
	}))
	checkRedirect(t, "POST a server", rec, page)
	want := map[string]string{
		"name": `"web-1"`, "description": `"Serves the web.\nBehind the proxy."`, "address": `"` + vm1Address + `"`, "port": "22",
		"ssh_user": `"root"`, "ssh_key_id": `"` + key.id + `"`, "cluster_role": `"manager"`,
	}
	if got := lastBodyOf(t, api, http.MethodPatch, call); !maps.Equal(got, want) {
		t.Errorf("POST a server: the API got %v, want %v", got, want)
	}
	if srv.name != "web-1" || srv.description != "Serves the web.\nBehind the proxy." || srv.clusterRole != clusterRoleManager {
		t.Errorf("POST a server: the server %q, %q, %q", srv.name, srv.description, srv.clusterRole)
	}
	rec = admin.get(page)
	checkPage(t, "GET the server after it", rec, http.StatusOK, "Server saved.", "Serves the web.\nBehind the proxy.")
	checkHTML(t, "GET the server after it", rec, `<h1 class="text-heading-04 wrap-anywhere">web-1</h1>`, `<option value="manager" selected>Manager</option>`)

	// A database server, in no cluster (RES-09).
	checkRedirect(t, "POST a server as a database server", admin.post(page, form(map[string]string{"cluster_role": clusterRoleDatabase})), page)
	if got := lastBodyOf(t, api, http.MethodPatch, call)["cluster_role"]; got != `"database"` || srv.clusterRole != clusterRoleDatabase {
		t.Errorf("POST a server as a database server: the API got the role %s, and the server has %s", got, srv.clusterRole)
	}
	checkHTML(t, "GET the database server", admin.get(page), `<dt class="label">Cluster role</dt><dd class="text-body-compact-01">Database</dd>`,
		`<option value="database" selected>Database: a database server, in no cluster</option>`)
	srv.clusterRole = clusterRoleManager

	// A change of the user, or of the SSH key, probes the server with its
	// pinned host key.
	h.users = append(h.users, "deploy")
	checkRedirect(t, "POST a server with another user and SSH key", admin.post(page, form(map[string]string{"ssh_user": "deploy", "ssh_key_id": backup.id})), page)
	if srv.sshUser != "deploy" || srv.sshKeyID != backup.id {
		t.Errorf("POST a server with another user and SSH key: the server signs in as %s with %s", srv.sshUser, srv.sshKeyID)
	}

	// One whose server presents another host key isn't saved: the page
	// shows the new key, beside the pinned one, to check and accept, and
	// the form keeps what was posted.
	pinned := srv.fingerprint
	h.rekey()
	rec = admin.post(page, form(map[string]string{"ssh_user": "root"}))
	checkPage(t, "POST a server whose host key changed", rec, http.StatusUnprocessableEntity,
		saveHostKeyChanged.title, saveHostKeyChanged.message, "Host key changed.")
	if contains(rec, hostKeyChangedMessage) {
		t.Errorf("POST a server whose host key changed: the notice above the form repeats the warning above it")
	}
	checkHTML(t, "POST a server whose host key changed", rec,
		`<div role="alert" class="notice notice-warning">`,
		`<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`,
		`<form method="post" action="`+page+`/host-key/accept">`,
		serverInput("ssh-user", "ssh_user", "root", "required"),
		themeBackTo(page))
	if srv.sshUser != "deploy" || srv.fingerprint != pinned || srv.pending == nil {
		t.Errorf("POST a server whose host key changed: the server signs in as %s, with the host key %s, and the pending one %v", srv.sshUser, srv.fingerprint, srv.pending)
	}

	// Once the new key is accepted, the change goes through.
	checkRedirect(t, "POST accept", admin.post(page+"/host-key/accept", map[string]string{"fingerprint": h.fingerprint}), page)
	checkRedirect(t, "POST the server again", admin.post(page, form(map[string]string{"ssh_user": "root"})), page)
	if srv.sshUser != "root" || srv.fingerprint != h.fingerprint {
		t.Errorf("POST the server again: the server signs in as %s, with the host key %s", srv.sshUser, srv.fingerprint)
	}

	// A change of the address, or the port, probes the server there, and
	// pins the host key that it presents.
	h4 := api.addHost("10.213.0.14", "vm-4", keyTypeECDSAP384)
	checkRedirect(t, "POST a server with another address", admin.post(page, form(map[string]string{"address": "10.213.0.14"})), page)
	if _, ok := lastBodyOf(t, api, http.MethodPatch, call)["expected_host_key_fingerprint"]; ok {
		t.Error("POST a server with another address: the API got a fingerprint, want none")
	}
	if srv.address != "10.213.0.14" || srv.fingerprint != h4.fingerprint || srv.keyType != keyTypeECDSAP384 {
		t.Errorf("POST a server with another address: the server is at %s, with the host key %s %s", srv.address, srv.keyType, srv.fingerprint)
	}
	checkHTML(t, "GET the server after it", admin.get(page),
		`<dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+h4.fingerprint+`</dd>`,
		`<dt class="label">Host key type</dt><dd class="text-body-compact-01">ECDSA, P-384</dd>`)

	// A form that the API refuses keeps what was posted, and says what's
	// wrong, beside the server's details.
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		texts   []string
	}{
		{"a name that's taken", map[string]string{"name": "vm-2"}, http.StatusConflict,
			[]string{"Server not saved.", "Fix the error below and try again.", "Name is taken."}},
		{"a name that isn't one", map[string]string{"name": "Web_1"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Name must be 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last."}},
		{"an address with a scheme", map[string]string{"address": "ssh://10.213.0.15"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Address isn't an IP address or a DNS name of up to 253 characters, without a scheme or a port."}},
		{"a port that isn't one", map[string]string{"port": "0"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Fix the error below and try again.", portError}},
		{"a user that isn't one", map[string]string{"ssh_user": "Root"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "User must be a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -."}},
		{"an SSH key that isn't the project's", map[string]string{"ssh_key_id": "key-gone"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Fix the error below and try again.", "Choose one of the project's SSH keys."}},
		{"a cluster role that isn't one", map[string]string{"cluster_role": "leader"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Choose a cluster role."}},
		{"a name and a user that aren't ones", map[string]string{"name": "Web_1", "ssh_user": "Root"}, http.StatusUnprocessableEntity,
			[]string{"Server not saved.", "Fix the errors below and try again.",
				"Name must be 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last.",
				"User must be a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -."}},
		{"an address that doesn't resolve", map[string]string{"address": "10.213.0.99"}, http.StatusUnprocessableEntity,
			[]string{"Server unreachable.", "The address doesn't resolve. Check the address and the port, and that the master can reach the server."}},
		{"another server's host", map[string]string{"address": vm2Address}, http.StatusConflict,
			[]string{"Server not saved.",
				"The host is already registered: another server has its host key pinned, and a host can be one server, in one project, at most."}},
		{"a name that the API fails", map[string]string{"name": brokenName}, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST a server with " + tc.name
		values := form(tc.changes)
		before := *srv
		rec := admin.post(page, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<title>web-1 · Lab · myLab</title>`,
			`<div role="alert" class="notice notice-error">`,
			`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
			serverInput("name", "name", values["name"], "required"),
			serverInput("address", "address", values["address"], "required"),
			serverInput("port", "port", values["port"], "inputmode"),
			serverInput("ssh-user", "ssh_user", values["ssh_user"], "required"),
			`<dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+h4.fingerprint+`</dd>`,
			themeBackTo(page))
		if srv.name != before.name || srv.address != before.address || srv.sshUser != before.sshUser ||
			srv.sshKeyID != before.sshKeyID || srv.clusterRole != before.clusterRole || srv.fingerprint != before.fingerprint {
			t.Errorf("%s: the server changed", name)
		}
	}
	patches := len(callsOf(api, http.MethodPatch, call))
	admin.post(page, form(map[string]string{"port": "65536"}))
	if n := len(callsOf(api, http.MethodPatch, call)) - patches; n != 0 {
		t.Errorf("POST a server with a port that isn't one: %d calls to change it, want none", n)
	}

	// A change that the API refuses, as one that raced with another, says
	// why.
	raced := newBrowser(t, Config{}, refusing(api, http.MethodPatch, call, http.StatusConflict, "server_changed",
		"the server's connection or host key changed during the update: try again"), nil)
	raced.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST a server that changed meanwhile", raced.post(page, form(map[string]string{"address": vm1Address})), http.StatusConflict,
		"Server not saved.", "The server's connection or host key changed during the update: try again.")

	// An editor, who can't see the project's SSH keys, keeps the server's.
	checkRedirect(t, "POST a server, as a server editor",
		signedInAs(t, api, serverEditorEmail).post(page, form(map[string]string{"description": "Edited."})), page)
	if got := lastBodyOf(t, api, http.MethodPatch, call); got["ssh_key_id"] != `"`+backup.id+`"` || got["description"] != `"Edited."` {
		t.Errorf("POST a server, as a server editor: the API got %v", got)
	}

	// Changing a server requires servers.update, which a reader lacks. A
	// server that doesn't exist, or that's gone by the time of the post,
	// is the 404 page.
	patches = len(callsOf(api, http.MethodPatch, call))
	checkPage(t, "POST a server, as a server reader", signedInAs(t, api, serverReaderEmail).post(page, form(nil)),
		http.StatusForbidden, "Not allowed", updateServerNotAllowed)
	if n := len(callsOf(api, http.MethodPatch, call)) - patches; n != 0 {
		t.Errorf("POST a server, as a server reader: %d calls to change it, want none", n)
	}
	checkPage(t, "POST a server that doesn't exist", admin.post(serversURL(lab)+"/srv-gone", form(nil)),
		http.StatusNotFound, "Page not found", "The server doesn't exist.")
	gone := newBrowser(t, Config{}, refusing(api, http.MethodPatch, call, http.StatusNotFound, "server_not_found", "the server doesn't exist"), nil)
	gone.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST a server that's gone", gone.post(page, form(nil)), http.StatusNotFound, "Page not found", "The server doesn't exist.")
}

func TestPingServer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	page := serverURL(lab, srv)
	ping := page + "/ping"
	pingCall := apiServerCall(lab, srv) + "/ping"
	h := api.hosts[vm1Address]

	// Everyone who sees the server may ping it: its page says how it
	// went, once.
	for _, email := range []string{adminEmail, serverReaderEmail} {
		b := signedInAs(t, api, email)
		checkRedirect(t, "POST ping, as "+email, b.post(ping, nil), page)
		rec := b.get(page)
		checkPage(t, "GET the server after it, as "+email, rec, http.StatusOK, "Server reached.", "vm-1.lab.test (x86_64) answered in 12 ms.")
		checkHTML(t, "GET the server after it, as "+email, rec, `<div role="status" class="notice notice-success">`)
		if contains(b.get(page), "Server reached.") {
			t.Errorf("GET the server again, as %s: it says again that the server was reached", email)
		}
	}
	if n := len(callsOf(api, http.MethodPost, pingCall)); n != 2 {
		t.Errorf("POST ping: %d pings, want 2", n)
	}

	// A ping that fails says why, and what to check.
	admin := signedInAs(t, api, adminEmail)
	h.users = nil
	checkRedirect(t, "POST ping of a server that refuses the user", admin.post(ping, nil), page)
	rec := admin.get(page)
	checkPage(t, "GET the server after it", rec, http.StatusOK, "Sign-in refused.",
		"The server refused the SSH key for the user root. Check the user, and that its ~/.ssh/authorized_keys on the server has the SSH key's public key.")
	checkHTML(t, "GET the server after it", rec, `<div role="alert" class="notice notice-error">`)
	h.users = []string{"root"}

	// A server that presents another host key has it as its new one, which
	// its page shows, beside the pinned one.
	pinned := srv.fingerprint
	h.rekey()
	checkRedirect(t, "POST ping of a server with a new host key", admin.post(ping, nil), page)
	rec = admin.get(page)
	checkPage(t, "GET the server after it", rec, http.StatusOK, pingHostKeyChanged.title, pingHostKeyChanged.message, "Host key changed.")
	if contains(rec, hostKeyChangedMessage) {
		t.Errorf("GET the server after it: the flash repeats the warning below it")
	}
	checkHTML(t, "GET the server after it", rec,
		`<div role="alert" class="notice notice-warning">`,
		`<dd class="mt-1 font-mono text-code-02 wrap-anywhere">`+pinned+`</dd>`,
		`<dt class="label">New host key, seen 2026-03-15 07:41 UTC</dt>`,
		`<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`)
	if srv.fingerprint != pinned || srv.pending == nil || srv.pending.fingerprint != h.fingerprint {
		t.Errorf("POST ping of a server with a new host key: the server has the host key %s, and the pending one %v", srv.fingerprint, srv.pending)
	}

	// A ping that the API limits answers the server's page, with the
	// API's Retry-After; any other failure, its notice there too.
	limited := newBrowser(t, Config{}, limiting(api, http.MethodPost, pingCall, 42), nil)
	limited.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = limited.post(ping, nil)
	checkPage(t, "POST ping, too often", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.")
	checkHTML(t, "POST ping, too often", rec, `<title>vm-1 · Lab · myLab</title>`, `<form method="post" action="`+ping+`">`, themeBackTo(page))
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("POST ping, too often: Retry-After %q, want 42", got)
	}
	fails := newBrowser(t, Config{}, failing(api, http.MethodPost, pingCall), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(ping, nil)
	checkPage(t, "POST ping when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST ping when the API fails", rec, `<h1 class="text-heading-04 wrap-anywhere">vm-1</h1>`)

	// Seeing a server, and so pinging it, requires servers.read. A server
	// that doesn't exist is the 404 page.
	pings := len(callsOf(api, http.MethodPost, pingCall))
	for _, email := range []string{memberEmail, viewerEmail} {
		checkPage(t, "POST ping, as "+email, signedInAs(t, api, email).post(ping, nil), http.StatusForbidden, "Not allowed", serversNotAllowed)
	}
	if n := len(callsOf(api, http.MethodPost, pingCall)) - pings; n != 0 {
		t.Errorf("POST ping, as those who don't see servers: %d pings, want none", n)
	}
	checkPage(t, "POST ping of a server that doesn't exist", admin.post(serversURL(lab)+"/srv-gone/ping", nil),
		http.StatusNotFound, "Page not found", "The server doesn't exist.")
}

func TestAcceptHostKey(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	page := serverURL(lab, srv)
	accept := page + "/host-key/accept"
	acceptCall := apiServerCall(lab, srv) + "/host-key/accept"
	h := api.hosts[vm1Address]
	pinned := h.fingerprint
	admin := signedInAs(t, api, adminEmail)

	// A server without a new host key has none to accept.
	rec := admin.post(accept, map[string]string{"fingerprint": pinned})
	checkPage(t, "POST accept without a new host key", rec, http.StatusConflict, "Host key not accepted.",
		"The server has no new host key to accept anymore: someone accepted it, or changed the server's address or port.")
	checkHTML(t, "POST accept without a new host key", rec,
		`<title>vm-1 · Lab · myLab</title>`, `<div role="alert" class="notice notice-error">`, themeBackTo(page))

	// A key that changed again since the page showed it isn't accepted:
	// the page shows the newest one, to check.
	h.rekey()
	checkRedirect(t, "POST ping", admin.post(page+"/ping", nil), page)
	shown := hiddenFields(t, admin.get(page), accept)
	h.rekey()
	checkRedirect(t, "POST ping again", admin.post(page+"/ping", nil), page)
	rec = admin.post(accept, shown)
	checkPage(t, "POST accept of a key that changed again", rec, http.StatusUnprocessableEntity, "Host key not accepted.",
		"The server presented yet another host key since the page showed the new one. Check this one's fingerprint on the server.")
	checkHTML(t, "POST accept of a key that changed again", rec,
		`<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`,
		`<input type="hidden" name="fingerprint" value="`+h.fingerprint+`">`)
	if srv.fingerprint != pinned {
		t.Errorf("POST accept of a key that changed again: the server has the host key %s, want %s", srv.fingerprint, pinned)
	}

	// Accepting the key pins it: the master accepts only it from then on.
	checkRedirect(t, "POST accept", admin.post(accept, hiddenFields(t, admin.get(page), accept)), page)
	if got, want := lastBodyOf(t, api, http.MethodPost, acceptCall), map[string]string{"fingerprint": `"` + h.fingerprint + `"`}; !maps.Equal(got, want) {
		t.Errorf("POST accept: the API got %v, want %v", got, want)
	}
	if srv.fingerprint != h.fingerprint || srv.pending != nil {
		t.Errorf("POST accept: the server has the host key %s, and the pending one %v", srv.fingerprint, srv.pending)
	}
	rec = admin.get(page)
	checkPage(t, "GET the server after it", rec, http.StatusOK, "Host key accepted.", "The master accepts only the new key from now on.")
	checkHTML(t, "GET the server after it", rec, `<dd id="host-key" class="font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`)
	if strings.Contains(rec.Body.String(), `id="new-host-key"`) {
		t.Error("GET the server after it: a new host key, want none")
	}

	// A key that another server has pinned isn't accepted, as the API
	// says; an editor may accept a key.
	other := api.addServer(lab, "vm-2", vm2Address, key)
	api.hosts[vm2Address].fingerprint = h.fingerprint
	editor := signedInAs(t, api, serverEditorEmail)
	otherPage := serverURL(lab, other)
	checkRedirect(t, "POST ping of vm-2", editor.post(otherPage+"/ping", nil), otherPage)
	rec = editor.post(otherPage+"/host-key/accept", map[string]string{"fingerprint": h.fingerprint})
	checkPage(t, "POST accept of another server's key", rec, http.StatusConflict, "Host key not accepted.",
		"The host is already registered: another server has its host key pinned, and a host can be one server, in one project, at most.")
	checkHTML(t, "POST accept of another server's key", rec,
		`<title>vm-2 · Lab · myLab</title>`, `<dd id="new-host-key" class="mt-1 font-mono text-code-02 wrap-anywhere">`+h.fingerprint+`</dd>`)

	// Accepting a key requires servers.update, which a reader lacks.
	otherCall := apiServerCall(lab, other) + "/host-key/accept"
	accepts := len(callsOf(api, http.MethodPost, otherCall))
	rec = signedInAs(t, api, serverReaderEmail).post(otherPage+"/host-key/accept", map[string]string{"fingerprint": h.fingerprint})
	checkPage(t, "POST accept, as a server reader", rec, http.StatusForbidden, "Not allowed", acceptHostKeyNotAllowed)
	if n := len(callsOf(api, http.MethodPost, otherCall)) - accepts; n != 0 {
		t.Errorf("POST accept, as a server reader: %d calls to accept the key, want none", n)
	}

	// Any other failure gets its notice, on the server's page. A server
	// that doesn't exist is the 404 page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodPost, acceptCall), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(accept, map[string]string{"fingerprint": h.fingerprint})
	checkPage(t, "POST accept when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST accept when the API fails", rec, `<h1 class="text-heading-04 wrap-anywhere">vm-1</h1>`)
	checkPage(t, "POST accept of a server that doesn't exist",
		admin.post(serversURL(lab)+"/srv-gone/host-key/accept", map[string]string{"fingerprint": h.fingerprint}),
		http.StatusNotFound, "Page not found", "The server doesn't exist.")
}

func TestDeleteServer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	srv := api.addServer(lab, "vm-1", vm1Address, key)
	admin := signedInAs(t, api, adminEmail)
	page := serverURL(lab, srv)
	target := page + "/delete"
	call := apiServerCall(lab, srv)

	rec := admin.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK, deleteServerWarning)
	checkHTML(t, "GET delete", rec,
		`<title>Delete server · Lab · myLab</title>`,
		`<h1 class="text-heading-04">Delete server</h1>`,
		busyFormStart()+`<form method="post" action="`+target+`" class="panel space-y-8 p-4">`,
		`<dt class="label">Server</dt><dd class="text-body-compact-01 wrap-anywhere">vm-1</dd><dd class="helper">root@10.213.0.11:22</dd>`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost" data-busy="Deleting…">Delete server</button>`,
		serversNavCurrent(lab))

	// Deleting a server requires servers.delete, which a reader and an
	// editor lack.
	for _, email := range []string{serverReaderEmail, serverEditorEmail} {
		u := signedInAs(t, api, email)
		for name, rec := range map[string]*httptest.ResponseRecorder{"GET": u.get(target), "POST": u.post(target, nil)} {
			checkPage(t, name+" delete, as "+email, rec, http.StatusForbidden, "Not allowed", deleteServerNotAllowed)
		}
	}

	// A failure gets its notice, on the form.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, call), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(target, nil)
	checkPage(t, "POST delete when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST delete when the API fails", rec, `<form method="post" action="`+target+`" class="panel space-y-8 p-4">`)
	if len(lab.servers) != 1 {
		t.Errorf("the posts that failed deleted the server: %d servers, want 1", len(lab.servers))
	}

	// Once deleted, the server is gone from the list, which says so, and
	// its page is the 404 page.
	checkRedirect(t, "POST delete", admin.post(target, nil), serversURL(lab))
	if n := len(callsOf(api, http.MethodDelete, call)); n != 1 || len(lab.servers) != 0 {
		t.Errorf("POST delete: %d calls to delete it, and %d servers left; want 1 and none", n, len(lab.servers))
	}
	checkPage(t, "GET the servers after it", admin.get(serversURL(lab)), http.StatusOK, "Server deleted.", "The project has no servers yet.")
	checkPage(t, "GET the server's page after it", admin.get(page), http.StatusNotFound, "Page not found", "The server doesn't exist.")
	checkPage(t, "POST delete it again", admin.post(target, nil), http.StatusNotFound, "Page not found")
}

// TestServerLifecycle is the issue's acceptance, against the fake: add
// vm-1, ping it, and accept its new host key once its host keys are made
// anew, posting what the pages' forms post.
func TestServerLifecycle(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, key := withServersLab(api)
	b := signedInAs(t, api, adminEmail)
	h := api.hosts[vm1Address]

	rec := b.post(serversURL(lab)+"/probe", map[string]string{"address": vm1Address, "port": "22", "ssh_user": "root", "ssh_key_id": key.id})
	checkPage(t, "POST probe", rec, http.StatusOK, h.fingerprint)
	values := hiddenFields(t, rec, serversURL(lab))
	values["name"], values["description"], values["cluster_role"] = "vm-1", "", clusterRoleManager
	rec = b.post(serversURL(lab), values)
	if len(lab.servers) != 1 {
		t.Fatalf("POST Add server: %d servers, want 1", len(lab.servers))
	}
	srv := lab.servers[0]
	page := serverURL(lab, srv)
	checkRedirect(t, "POST Add server", rec, page)
	checkPage(t, "GET the server", b.get(page), http.StatusOK, "Server added.", h.fingerprint)

	checkRedirect(t, "POST ping", b.post(page+"/ping", nil), page)
	checkPage(t, "GET the server after it", b.get(page), http.StatusOK, "Server reached.", "vm-1.lab.test (x86_64) answered in 12 ms.")

	h.rekey()
	checkRedirect(t, "POST ping after the host keys are made anew", b.post(page+"/ping", nil), page)
	rec = b.get(page)
	checkPage(t, "GET the server after it", rec, http.StatusOK, "Host key changed.", h.fingerprint)
	checkHTML(t, "GET the servers after it", b.get(serversURL(lab)), "Changed</span></td>")
	checkRedirect(t, "POST accept", b.post(page+"/host-key/accept", hiddenFields(t, rec, page+"/host-key/accept")), page)
	checkPage(t, "GET the server after it", b.get(page), http.StatusOK, "Host key accepted.")

	checkRedirect(t, "POST ping after it", b.post(page+"/ping", nil), page)
	checkPage(t, "GET the server after it", b.get(page), http.StatusOK, "Server reached.")
	checkHTML(t, "GET the servers after it", b.get(serversURL(lab)), "Pinned</span></td>")
	if srv.fingerprint != h.fingerprint || srv.pending != nil {
		t.Errorf("the server has the host key %s, and the pending one %v; want %s, and none", srv.fingerprint, srv.pending, h.fingerprint)
	}
}
