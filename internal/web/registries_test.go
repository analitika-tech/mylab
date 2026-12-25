package web

import (
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The users of the registries' tests, besides the fake's admin, who holds
// no role in Lab, but may do anything in it, and its member, who maintains
// it, and the viewer of the SSH keys' tests, neither of whom sees its
// registries: one who holds registryReader, a custom project role that sees
// the registries, and tests the saved ones, but changes nothing; one who
// holds registryEditor, which changes them too, but neither adds nor
// deletes one; and one who holds registryAdder, which adds them, testing
// their credentials first, but changes none.
const (
	registryReaderEmail = "rhea@lab.test"
	registryEditorEmail = "ezra@lab.test"
	registryAdderEmail  = "abby@lab.test"
	registryReader      = "registry-reader"
	registryEditor      = "registry-editor"
	registryAdder       = "registry-adder"
)

// The hints under the password fields of the registries' forms that answer
// a post with a password, which no page shows: Add registry's, and a
// registry's page's.
const (
	typeAgainHint    = "Type the password again: no page shows one, not even the one that you just typed."
	typeNewAgainHint = "Type the new password again, if you're changing it: no page shows one, not even the one that you just typed."
)

// The starts of the notices of the registries' pages, by their kinds.
const (
	successNotice = `<div role="status" class="notice notice-success">`
	warningNotice = `<div role="alert" class="notice notice-warning">`
	errorNotice   = `<div role="alert" class="notice notice-error">`
)

// clearText is what the notice of a test of an http:// registry that got
// the credentials adds.
const clearText = "The URL is http://, so the credentials went over the network in the clear."

// withRegistriesLab adds the users of the registries' tests, and their
// roles, to api, which has the fake's admin and member, and returns Lab, a
// project without registries.
func withRegistriesLab(api *fakeAPI) *fakeProject {
	api.addUser(viewerEmail, "Vic Viewer", "")
	api.addUser(registryReaderEmail, "Rhea Reader", "")
	api.addUser(registryEditorEmail, "Ezra Editor", "")
	api.addUser(registryAdderEmail, "Abby Adder", "")
	api.addRole(registryReader, "project", []string{"project.read", "registries.read"})
	api.addRole(registryEditor, "project", []string{"project.read", "registries.read", "registries.update"})
	api.addRole(registryAdder, "project", []string{"project.read", "registries.read", "registries.create"})
	return api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, viewerEmail: {"viewer"}, registryReaderEmail: {registryReader},
		registryEditorEmail: {registryEditor}, registryAdderEmail: {registryAdder},
	})
}

func registriesURL(p *fakeProject) string { return "/projects/" + p.id + "/registries" }
func registryURL(p *fakeProject, g *fakeRegistry) string {
	return registriesURL(p) + "/" + g.id
}

// apiRegistryCall returns the path, in the API, of g, a registry of p.
func apiRegistryCall(p *fakeProject, g *fakeRegistry) string { return apiRegistryPath(p.id, g.id) }

// registriesNavCurrent is the side navigation's Registries link, current.
func registriesNavCurrent(p *fakeProject) string {
	return `<a href="` + registriesURL(p) + `" class="sidenav-link" aria-current="page">`
}

// registryNameInput returns the HTML of the name field of a registry's
// form, whose value is value, up to rest, its last attributes, such as
// `required aria-describedby="name-hint">`, or the start of them.
func registryNameInput(value, rest string) string {
	return nameFieldPrefix + html.EscapeString(value) + `" class="field" autocomplete="off" ` + rest
}

// passwordInput returns the HTML of the password field of a registry's
// form, which is always empty, up to rest, its last attributes.
func passwordInput(rest string) string {
	return `<input id="password" name="password" type="password" value="" class="field" autocomplete="new-password" ` + rest
}

// registryTestCode returns the HTML of code, a registry's test's, as its
// notice shows it, after its message.
func registryTestCode(code string) string {
	return `<span class="whitespace-nowrap">Code:</span> <span class="font-mono text-code-01 wrap-anywhere">` + code + `</span>`
}

// checkNoPassword fails the test if rec's page shows password, which no
// page may, not even the form that posted it.
func checkNoPassword(t *testing.T, name string, rec *httptest.ResponseRecorder, password string) {
	t.Helper()
	if strings.Contains(rec.Body.String(), password) {
		t.Errorf("%s: the page shows the password", name)
	}
}

func TestRegistriesSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	g := api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	b := newBrowser(t, Config{}, api, nil)
	page := registryURL(lab, g)
	for _, target := range []string{registriesURL(lab), registriesURL(lab) + "/new", page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	values := map[string]string{"name": "ghcr", "url": "ghcr.io", "username": "deploy-bot", "password": fakeGHCRToken}
	withTest := maps.Clone(values)
	withTest["test"] = ""
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"Test credentials": b.post(registriesURL(lab), withTest),
		"Add registry":     b.post(registriesURL(lab), values),
		"a registry":       b.post(page, values),
		"test":             b.post(page+"/test", nil),
		"delete":           b.post(page+"/delete", nil),
	} {
		checkRedirect(t, "POST "+name+", signed out", rec, "/sign-in")
	}
	calls := 0
	for _, path := range []string{
		apiRegistriesPath(lab.id), apiRegistriesPath(lab.id) + "/test", apiRegistryCall(lab, g), apiRegistryCall(lab, g) + "/test",
	} {
		calls += len(api.callsTo(path))
	}
	if calls > 0 || len(lab.registries) != 1 || lab.registries[0].name != "lab" {
		t.Errorf("the requests of a browser that's signed out: %d calls of the registries, and %d registries; want none, and lab", calls, len(lab.registries))
	}
}

func TestRegistryList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := registriesURL(lab)
	addLink := `<a href="` + list + `/new" class="btn btn-primary">Add registry</a>`

	// Without registries, the list says so, and what to do for those who
	// may add one.
	rec := admin.get(list)
	checkPage(t, "GET the registries, without any", rec, http.StatusOK,
		"The project has no registries yet. Add one for each private registry that the project's deploys pull images from.")
	checkHTML(t, "GET the registries, without any", rec,
		"The container registries that the project's deploys sign in to, to pull images. "+
			"The master keeps their passwords encrypted, and no page shows one.",
		`<title>Registries · Lab · myLab</title>`, `<h1 class="text-heading-04">Registries</h1>`, addLink, registriesNavCurrent(lab))
	if strings.Contains(rec.Body.String(), "<table") {
		t.Error("GET the registries, without any: a table, want none")
	}

	// The list follows the API's pages, and keeps its order, that of the
	// registries' IDs. Each registry's name links to its page, and one
	// whose URL is http:// says that it's insecure. No page shows a
	// password.
	registries := []*fakeRegistry{
		api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword),
		api.addRegistry(lab, "GitHub & co", "ghcr.io/example-org", "deploy-bot", fakeGHCRToken),
		api.addRegistry(lab, "hub", "docker.io", "lab", "hub-5e1d"),
	}
	calls := len(api.callsTo(apiRegistriesPath(lab.id)))
	rec = admin.get(list)
	checkPage(t, "GET the registries", rec, http.StatusOK)
	if n := len(api.callsTo(apiRegistriesPath(lab.id))) - calls; n != 2 {
		t.Errorf("GET the registries: %d calls of the list, want 2, for its 3 registries, 2 a page", n)
	}
	checkHTML(t, "GET the registries", rec,
		`<th scope="col" class="min-w-48">Name</th>`, `<th scope="col" class="min-w-48">URL</th>`,
		`<th scope="col">Username</th>`, `<th scope="col">Connection</th>`)
	want := []struct{ url, username, status, label string }{
		{"http://registry:5000", "lab", "text-warning", "Insecure"},
		{"https://ghcr.io/example-org", "deploy-bot", "text-success", "Encrypted"},
		{"https://docker.io", "lab", "text-success", "Encrypted"},
	}
	for _, b := range []*browser{admin, signedInAs(t, api, registryReaderEmail)} {
		rec := b.get(list)
		rows := tableRows(rec)
		if len(rows) != len(registries) {
			t.Fatalf("GET the registries: %d rows, want %d", len(rows), len(registries))
		}
		for i, g := range registries {
			for _, w := range []string{
				`<td class="wrap-anywhere"><a href="` + registryURL(lab, g) + `" class="link">` + html.EscapeString(g.name) + `</a></td>`,
				`<td class="font-mono text-code-02 wrap-anywhere">` + want[i].url + `</td>`,
				`<td class="font-mono text-code-02 wrap-anywhere">` + want[i].username + `</td>`,
				want[i].status, want[i].label + `</span></td>`,
			} {
				if !strings.Contains(rows[i], w) {
					t.Errorf("GET the registries: registry %d doesn't contain %s", i+1, w)
				}
			}
			checkNoPassword(t, "GET the registries", rec, g.password)
		}
	}

	// Adding a registry requires registries.create: a reader and an editor
	// get no Add registry, and the list of a project without registries
	// only says that it has none.
	for _, email := range []string{registryReaderEmail, registryEditorEmail} {
		rec := signedInAs(t, api, email).get(list)
		checkHTML(t, "GET the registries, as "+email, rec, registriesNavCurrent(lab))
		if strings.Contains(rec.Body.String(), addLink) {
			t.Errorf("GET the registries, as %s: Add registry, want it only for those who may add one", email)
		}
	}
	checkHTML(t, "GET the registries, as a registry adder", signedInAs(t, api, registryAdderEmail).get(list), addLink)
	empty := api.addProject("Empty", map[string][]string{registryReaderEmail: {registryReader}})
	rec = signedInAs(t, api, registryReaderEmail).get(registriesURL(empty))
	checkPage(t, "GET the registries of a project without any, as a registry reader", rec, http.StatusOK, "The project has no registries yet.")
	if strings.Contains(rec.Body.String(), "Add one") {
		t.Error("GET the registries of a project without any, as a registry reader: it says to add one")
	}

	// Seeing the registries requires registries.read, which a maintainer
	// and a viewer lack: they get no Registries link, and the 403 page says
	// what the list takes. A project that the user doesn't see is the 404
	// page.
	for _, email := range []string{memberEmail, viewerEmail} {
		u := signedInAs(t, api, email)
		checkPage(t, "GET the registries, as "+email, u.get(list), http.StatusForbidden, "Not allowed", registriesNotAllowed)
		if strings.Contains(u.get("/projects/"+lab.id).Body.String(), `href="`+list+`"`) {
			t.Errorf("GET the project, as %s: a Registries link, want none", email)
		}
	}
	for _, email := range []string{adminEmail, registryReaderEmail} {
		if !strings.Contains(signedInAs(t, api, email).get("/projects/"+lab.id).Body.String(), `<a href="`+list+`" class="sidenav-link">`) {
			t.Errorf("GET the project, as %s: no Registries link", email)
		}
	}
	hidden := api.addProject("Hidden", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET the registries of a project that the user doesn't see", signedInAs(t, api, registryReaderEmail).get(registriesURL(hidden)),
		http.StatusNotFound, "Page not found", "The project doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiRegistriesPath(lab.id)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET the registries when the API fails", fails.get(list), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestAddRegistry(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	admin := signedInAs(t, api, adminEmail)
	list, form := registriesURL(lab), registriesURL(lab)+"/new"
	testCall := apiRegistriesPath(lab.id) + "/test"
	formStart := busyFormStart() + `<form method="post" action="` + list + `" class="panel space-y-8 p-4">`

	// The form asks for the registry's name, description, URL, username
	// and password, and posts to the list with one of its two buttons:
	// Test credentials, the first, which Enter presses too, or Add
	// registry.
	rec := admin.get(form)
	checkPage(t, "GET Add registry", rec, http.StatusOK,
		"Up to 100 characters, unique in the project.",
		"The registry's host, with its port if it has one, and a path if you like, such as ghcr.io/example-org. "+
			"Without a scheme, it's https://; http:// sends the credentials in the clear.",
		"The user that the master signs in to the registry as.",
		"The password, or an access token, that the master signs in with. It's stored encrypted, and no page shows it.")
	checkHTML(t, "GET Add registry", rec,
		"Test credentials signs in to the registry with them, and saves nothing. Add registry saves the registry, without a test.",
		`<title>Add registry · Lab · myLab</title>`,
		`<h1 class="text-heading-04">Add registry</h1>`,
		formStart,
		registryNameInput("", `required aria-describedby="name-hint">`),
		descriptionPrefix+"</textarea>",
		serverInput("url", "url", "", `inputmode="url" required aria-describedby="url-hint">`),
		serverInput("username", "username", "", `required aria-describedby="username-hint">`),
		`<label for="password" class="label">Password</label>`,
		passwordInput(`required aria-describedby="password-hint">`),
		`<div class="flex flex-wrap gap-px"><button type="submit" name="test" class="btn btn-secondary" data-busy="Testing…">Test credentials</button> `+
			`<button type="submit" class="btn btn-primary" data-busy="Adding…">Add registry</button></div></form>`,
		themeBackTo(form),
		registriesNavCurrent(lab))

	// Test credentials signs in to the registry with the form's
	// credentials, and answers the form again, with how the test went, and
	// its code, above it. The form keeps what was posted, but the
	// password, which no page shows, and nothing is saved. The credentials
	// of the lab's registry, which is http://, went in the clear: its
	// success is a warning.
	values := map[string]string{
		"test": "", "name": "lab", "description": "The dev lab registry.", "url": "http://" + fakeLabRegistry, "username": "lab", "password": fakeLabPassword,
	}
	rec = admin.post(list, values)
	wantBody := map[string]string{"url": `"http://registry:5000"`, "username": `"lab"`, "password": `"` + fakeLabPassword + `"`}
	if got := lastBodyOf(t, api, http.MethodPost, testCall); !maps.Equal(got, wantBody) {
		t.Errorf("POST Test credentials: the API got %v, want %v", got, wantBody)
	}
	checkPage(t, "POST Test credentials", rec, http.StatusOK, "Credentials accepted.",
		"The registry at registry:5000 accepted the credentials. "+clearText, typeAgainHint)
	checkHTML(t, "POST Test credentials", rec,
		`<title>Add registry · Lab · myLab</title>`,
		warningNotice,
		registryTestCode(registryTestOK),
		formStart,
		registryNameInput("lab", `required aria-describedby="name-hint">`),
		descriptionPrefix+"The dev lab registry.</textarea>",
		serverInput("url", "url", "http://"+fakeLabRegistry, `inputmode="url" required aria-describedby="url-hint">`),
		serverInput("username", "username", "lab", `required aria-describedby="username-hint">`),
		passwordInput(`required aria-describedby="password-hint">`),
		themeBackTo(form),
		registriesNavCurrent(lab))
	checkNoPassword(t, "POST Test credentials", rec, fakeLabPassword)
	if n := len(callsOf(api, http.MethodPost, apiRegistriesPath(lab.id))); n != 0 || len(lab.registries) != 0 {
		t.Errorf("POST Test credentials: %d calls to add a registry, and %d registries; want none", n, len(lab.registries))
	}

	// Each outcome of a test has its title, and says what to check should
	// the test have failed, with its code. The credentials of an http://
	// registry that answered them went over the network in the clear; a
	// test that failed before it sent them says nothing of it.
	checkCredentials := "Check the username, and the password or access token."
	checkReach := "Check the URL's host and port, and that the master can reach the registry."
	for _, tc := range []struct {
		name, url, username, password string
		notice, code                  string
		texts                         []string
		clear                         bool
	}{
		{"credentials that ghcr.io accepts", "ghcr.io/example-org", "deploy-bot", fakeGHCRToken, successNotice, registryTestOK,
			[]string{"Credentials accepted.", "The registry at ghcr.io accepted the credentials."}, false},
		{"a password that the lab's registry refuses", "http://" + fakeLabRegistry, "lab", "not-the-5e1d", errorNotice, registryTestAuthFailed,
			[]string{"Credentials refused.", "The registry at registry:5000 refused the credentials. " + checkCredentials + " " + clearText}, true},
		{"a token that ghcr.io refuses", "ghcr.io", "deploy-bot", "ghp_notTheOne", errorNotice, registryTestAuthFailed,
			[]string{"Credentials refused.", "The registry at ghcr.io refused the credentials. " + checkCredentials}, false},
		{"a host that doesn't resolve", "registry.lab.test", "lab", fakeLabPassword, errorNotice, registryTestUnreachable,
			[]string{"Registry unreachable.", "The host of the registry at registry.lab.test doesn't resolve. " + checkReach}, false},
		{"http:// to a registry that serves https:// only", "http://ghcr.io", "deploy-bot", fakeGHCRToken, errorNotice, registryTestUnreachable,
			[]string{"Registry unreachable.", "The registry at ghcr.io refused the connection: nothing listens on the port. " + checkReach}, false},
		{"https:// to a registry that serves http:// only", fakeLabRegistry, "lab", fakeLabPassword, errorNotice, registryTestTLSError,
			[]string{"TLS handshake failed.", "The registry at registry:5000 didn't answer with TLS: it may serve http:// only. " +
				"Check the registry's certificate. A registry that serves only http:// needs a URL that starts with http://."}, false},
		{"a registry that doesn't answer", fakeSlowAddress, "lab", fakeLabPassword, errorNotice, registryTestTimeout,
			[]string{"Registry timed out.", "The test didn't finish within 10s: the registry at slow.lab.test didn't answer in time. " +
				"Check the URL's host and port, and that no firewall drops the master's connections."}, false},
		{"localhost", "http://localhost:5000", "lab", fakeLabPassword, errorNotice, registryTestAddressNotAllowed,
			[]string{"Address not allowed.", "The registry at localhost:5000 is at an address that tests don't connect to: " +
				"a loopback, link-local, multicast or unspecified address, one of 0.0.0.0/8, or a cloud's metadata service. " +
				"Give the registry's address on the network, such as its host name, rather than localhost."}, false},
	} {
		name := "POST Test credentials with " + tc.name
		rec := admin.post(list, map[string]string{"test": "", "name": "", "description": "", "url": tc.url, "username": tc.username, "password": tc.password})
		checkPage(t, name, rec, http.StatusOK, append(tc.texts, typeAgainHint)...)
		checkHTML(t, name, rec, tc.notice, registryTestCode(tc.code), formStart,
			serverInput("url", "url", tc.url, `inputmode="url" required aria-describedby="url-hint">`),
			serverInput("username", "username", tc.username, `required aria-describedby="username-hint">`),
			passwordInput(`required aria-describedby="password-hint">`))
		checkNoPassword(t, name, rec, tc.password)
		if got := contains(rec, clearText); got != tc.clear {
			t.Errorf("%s: it says that the credentials went in the clear: %t, want %t", name, got, tc.clear)
		}
	}

	// The fields that the API refuses say what's wrong, under them.
	for _, tc := range []struct {
		name, url, username, password string
		texts, html                   []string
	}{
		{"an empty URL", " ", "lab", fakeLabPassword,
			[]string{"Credentials not tested.", "Fix the error below and try again.", "URL is empty."},
			[]string{serverInput("url", "url", " ", `inputmode="url" required aria-invalid="true" aria-describedby="url-error">`),
				`<p id="url-error" class="error">URL is empty.</p>`}},
		{"a URL with another scheme", "ftp://" + fakeLabRegistry, "lab", fakeLabPassword,
			[]string{"Credentials not tested.", "URL has a scheme other than https:// and http://."},
			[]string{`<p id="url-error" class="error">URL has a scheme other than https:// and http://.</p>`}},
		{"a username with a colon", "http://" + fakeLabRegistry, "lab:ops", fakeLabPassword,
			[]string{"Credentials not tested.", "Username has a colon, which basic authentication can't send in a username."},
			[]string{serverInput("username", "username", "lab:ops", `required aria-invalid="true" aria-describedby="username-error">`)}},
		{"an empty password", "http://" + fakeLabRegistry, "lab", "",
			[]string{"Credentials not tested.", "Password is empty."},
			[]string{passwordInput(`required aria-invalid="true" aria-describedby="password-error">`),
				`<p id="password-error" class="error">Password is empty.</p>`}},
		{"an empty URL, username and password", "", "", "",
			[]string{"Credentials not tested.", "Fix the errors below and try again.", "URL is empty.", "Username is empty.", "Password is empty."}, nil},
	} {
		name := "POST Test credentials with " + tc.name
		rec := admin.post(list, map[string]string{"test": "", "name": "lab", "description": "", "url": tc.url, "username": tc.username, "password": tc.password})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, tc.texts...)
		checkHTML(t, name, rec, append([]string{`<title>Add registry · Lab · myLab</title>`, errorNotice, formStart}, tc.html...)...)
	}

	// Any other failure of the test gets its notice, above the form, and a
	// 429 the API's Retry-After. A permission that the user lost, or a
	// project that's gone, is the error page.
	values = map[string]string{"test": "", "name": "ghcr", "description": "", "url": "ghcr.io", "username": "deploy-bot", "password": fakeGHCRToken}
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the API fails", failing(api, http.MethodPost, testCall), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
		{"the API limits the tests", limiting(api, http.MethodPost, testCall, 42), http.StatusTooManyRequests,
			[]string{"Too many attempts.", "Try again in 42 seconds."}},
		{"the user lost registries.create", refusing(api, http.MethodPost, testCall, http.StatusForbidden, "permission_denied",
			"the operation requires the permission registries.create"), http.StatusForbidden,
			[]string{"Not allowed", "The operation requires the permission registries.create."}},
		{"the project is gone", refusing(api, http.MethodPost, testCall, http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		name := "POST Test credentials when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.post(list, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		if tc.status == http.StatusInternalServerError || tc.status == http.StatusTooManyRequests {
			checkHTML(t, name, rec, formStart, serverInput("url", "url", "ghcr.io", "inputmode"), passwordInput("required"))
			checkPage(t, name, rec, tc.status, typeAgainHint)
		}
		checkNoPassword(t, name, rec, fakeGHCRToken)
		retryAfter := ""
		if tc.status == http.StatusTooManyRequests {
			retryAfter = "42"
		}
		if got := rec.Header().Get("Retry-After"); got != retryAfter {
			t.Errorf("%s: Retry-After %q, want %q", name, got, retryAfter)
		}
	}

	// Adding a registry, and so testing credentials, requires
	// registries.create, which a reader, an editor, a maintainer and a
	// viewer lack: the 403 page says so, and the API isn't asked to test
	// them.
	tests := len(callsOf(api, http.MethodPost, testCall))
	for _, email := range []string{registryReaderEmail, registryEditorEmail, memberEmail, viewerEmail} {
		u := signedInAs(t, api, email)
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"GET Add registry":      u.get(form),
			"POST Test credentials": u.post(list, values),
		} {
			checkPage(t, name+", as "+email, rec, http.StatusForbidden, "Not allowed", addRegistryNotAllowed)
		}
	}
	if n := len(callsOf(api, http.MethodPost, testCall)) - tests; n != 0 {
		t.Errorf("POST Test credentials, as those who may not add registries: %d tests, want none", n)
	}
	adder := signedInAs(t, api, registryAdderEmail)
	checkPage(t, "GET Add registry, as a registry adder", adder.get(form), http.StatusOK)
	checkPage(t, "POST Test credentials, as a registry adder", adder.post(list, values), http.StatusOK, "Credentials accepted.")
}

func TestCreateRegistry(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := registriesURL(lab)
	createCall := apiRegistriesPath(lab.id)
	formStart := busyFormStart() + `<form method="post" action="` + list + `" class="panel space-y-8 p-4">`

	// Add registry adds the registry without a test, and goes to its page,
	// which says that it was added, once. The API gets the form, with the
	// description's line breaks as LF.
	rec := admin.post(list, map[string]string{
		"name": "lab", "description": "The dev lab.\r\nOn the lab network.", "url": "http://" + fakeLabRegistry, "username": "lab", "password": fakeLabPassword,
	})
	if len(lab.registries) != 1 {
		t.Fatalf("POST Add registry: %d registries, want 1", len(lab.registries))
	}
	g := lab.registries[0]
	page := registryURL(lab, g)
	checkRedirect(t, "POST Add registry", rec, page)
	want := map[string]string{
		"name": `"lab"`, "description": `"The dev lab.\nOn the lab network."`, "url": `"http://registry:5000"`,
		"username": `"lab"`, "password": `"` + fakeLabPassword + `"`,
	}
	if got := lastBodyOf(t, api, http.MethodPost, createCall); !maps.Equal(got, want) {
		t.Errorf("POST Add registry: the API got %v, want %v", got, want)
	}
	if n := len(api.callsTo(createCall + "/test")); n != 0 {
		t.Errorf("POST Add registry: %d tests, want none", n)
	}
	if g.url != "http://registry:5000" || g.host != fakeLabRegistry || g.username != "lab" || g.password != fakeLabPassword ||
		g.description != "The dev lab.\nOn the lab network." {
		t.Errorf("POST Add registry: the registry %q, at %s, as %s", g.description, g.url, g.username)
	}
	rec = admin.get(page)
	checkPage(t, "GET the registry after it", rec, http.StatusOK, "Registry added.")
	checkHTML(t, "GET the registry after it", rec, successNotice, `<h1 class="text-heading-04 wrap-anywhere">lab</h1>`,
		`<dt class="label">Password</dt><dd class="text-body-compact-01">Set</dd>`)
	checkNoPassword(t, "GET the registry after it", rec, fakeLabPassword)
	if contains(admin.get(page), "Registry added.") {
		t.Error("GET the registry again: it says again that it was added")
	}

	// A form that the API refuses keeps what was posted, but the password,
	// and says what's wrong, under the fields.
	base := map[string]string{"name": "ghcr", "description": "", "url": "ghcr.io", "username": "deploy-bot", "password": fakeGHCRToken}
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		texts   []string
		html    []string
	}{
		{"a name that's taken", map[string]string{"name": "lab"}, http.StatusConflict,
			[]string{"Registry not added.", "Fix the error below and try again.", "Name is taken."},
			[]string{registryNameInput("lab", `required aria-invalid="true" aria-describedby="name-error">`), `<p id="name-error" class="error">Name is taken.</p>`}},
		{"a host that's taken", map[string]string{"url": "http://" + fakeLabRegistry + "/mirror"}, http.StatusConflict,
			[]string{"Registry not added.", "Fix the error below and try again.", "URL has a host that another registry of the project has."},
			[]string{serverInput("url", "url", "http://"+fakeLabRegistry+"/mirror", `inputmode="url" required aria-invalid="true" aria-describedby="url-error">`)}},
		{"an empty name", map[string]string{"name": " "}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "Fix the error below and try again.", "Name is empty."}, nil},
		{"a URL with another scheme", map[string]string{"url": "ftp://ghcr.io"}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "URL has a scheme other than https:// and http://."}, nil},
		{"a username with a colon", map[string]string{"username": "deploy:bot"}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "Username has a colon, which basic authentication can't send in a username."}, nil},
		{"an empty password", map[string]string{"password": ""}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "Password is empty."},
			[]string{passwordInput(`required aria-invalid="true" aria-describedby="password-error">`)}},
		{"a description that's too long", map[string]string{"description": strings.Repeat("a", 10001)}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "Description is longer than 10000 characters."}, nil},
		{"an empty URL and username", map[string]string{"url": "", "username": ""}, http.StatusUnprocessableEntity,
			[]string{"Registry not added.", "Fix the errors below and try again.", "URL is empty.", "Username is empty."}, nil},
		{"a name that the API fails", map[string]string{"name": brokenName}, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}, nil},
	} {
		name := "POST Add registry with " + tc.name
		values := maps.Clone(base)
		maps.Copy(values, tc.changes)
		rec := admin.post(list, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec, append([]string{
			`<title>Add registry · Lab · myLab</title>`, errorNotice, formStart,
			registryNameInput(values["name"], "required"),
			"\n" + values["description"] + "</textarea>",
			serverInput("url", "url", values["url"], "inputmode"),
			serverInput("username", "username", values["username"], "required"),
			passwordInput("required"),
			themeBackTo(list + "/new"),
		}, tc.html...)...)
		checkNoPassword(t, name, rec, fakeGHCRToken)
		if values["password"] != "" && !contains(rec, typeAgainHint) {
			t.Errorf("%s: no hint to type the password again", name)
		}
		if len(lab.registries) != 1 {
			t.Errorf("%s: %d registries, want 1", name, len(lab.registries))
		}
	}

	// Adding a registry requires registries.create: the 403 page says so,
	// and the API isn't asked to add one. A permission that the user lost,
	// or a project that's gone, is the error page.
	posts := len(callsOf(api, http.MethodPost, createCall))
	for _, email := range []string{registryReaderEmail, registryEditorEmail, memberEmail} {
		checkPage(t, "POST Add registry, as "+email, signedInAs(t, api, email).post(list, base), http.StatusForbidden, "Not allowed", addRegistryNotAllowed)
	}
	if n := len(callsOf(api, http.MethodPost, createCall)) - posts; n != 0 {
		t.Errorf("POST Add registry, as those who may not add registries: %d calls to add one, want none", n)
	}
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the user lost registries.create", refusing(api, http.MethodPost, createCall, http.StatusForbidden, "permission_denied",
			"the operation requires the permission registries.create"), http.StatusForbidden,
			[]string{"Not allowed", "The operation requires the permission registries.create."}},
		{"the project is gone", refusing(api, http.MethodPost, createCall, http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "POST Add registry when "+tc.name, b.post(list, base), tc.status, tc.texts...)
	}

	// A registry adder may add one.
	rec = signedInAs(t, api, registryAdderEmail).post(list, base)
	if len(lab.registries) != 2 {
		t.Fatalf("POST Add registry, as a registry adder: %d registries, want 2", len(lab.registries))
	}
	checkRedirect(t, "POST Add registry, as a registry adder", rec, registryURL(lab, lab.registries[1]))
}

func TestRegistryPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	g := api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	g.description = "The dev lab registry."
	page := registryURL(lab, g)
	admin := signedInAs(t, api, adminEmail)

	// The page shows the registry, without its password, but whether it
	// has one, and Test registry; and, for those who may, the form of the
	// registry, whose password is a new one, and the way to delete it.
	rec := admin.get(page)
	checkPage(t, "GET a registry", rec, http.StatusOK, deleteRegistryWarning,
		"Its URL is http://, so the credentials go over the network in the clear: fit only for a registry on a network that the master trusts.",
		"Up to 100 characters, unique in the project.",
		"Leave it empty to keep the stored one. A change of the URL's host or port, or of its scheme to http://, needs it again.")
	checkHTML(t, "GET a registry", rec,
		"The project's deploys sign in to the registry with its credentials. "+
			"Test registry signs in with them now, to check that the registry still accepts them.",
		`<title>lab · Lab · myLab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">lab</h1>`,
		busyFormStart()+`<form method="post" action="`+page+`/test">`+
			`<button type="submit" class="btn btn-primary" data-busy="Testing…">Test registry</button></form></busy-form>`,
		`<dt class="label">URL</dt><dd class="font-mono text-code-02 wrap-anywhere">http://registry:5000</dd>`,
		`<dt class="label">Host</dt><dd class="font-mono text-code-02 wrap-anywhere">registry:5000</dd>`,
		`<dt class="label">Connection</dt><dd class="text-body-compact-01"><span class="status">`,
		` Insecure</span></dd><dd class="helper">`,
		`<dt class="label">Username</dt><dd class="font-mono text-code-02 wrap-anywhere">lab</dd>`,
		`<dt class="label">Password</dt><dd class="text-body-compact-01">Set</dd>`+
			`<dd class="helper">The master keeps it encrypted, and no page shows it.</dd>`,
		`<dt class="label">ID</dt><dd class="font-mono text-code-02 wrap-anywhere">`+g.id+`</dd>`,
		`<dt class="label">Created (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<dt class="label">Updated (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<h2 class="text-heading-03">Edit registry</h2>`,
		"Saving doesn't test the registry: Test registry does, once it's saved.",
		busyFormStart()+`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		registryNameInput("lab", `required aria-describedby="name-hint">`),
		descriptionPrefix+"The dev lab registry.</textarea>",
		serverInput("url", "url", "http://"+fakeLabRegistry, `inputmode="url" required aria-describedby="url-hint">`),
		serverInput("username", "username", "lab", `required aria-describedby="username-hint">`),
		`<label for="password" class="label">New password</label>`,
		passwordInput(`aria-describedby="password-hint">`),
		`<button type="submit" class="btn btn-primary" data-busy="Saving…">Save</button>`,
		`<h2 class="text-heading-03">Delete registry</h2>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete registry</a>`,
		themeBackTo(page),
		registriesNavCurrent(lab))
	checkNoPassword(t, "GET a registry", rec, fakeLabPassword)
	if strings.Contains(rec.Body.String(), `<dt class="label">Description</dt>`) {
		t.Error("GET a registry: the description beside its form, want it only in the form")
	}

	// A reader sees the registry, with its description, and tests it, but
	// changes nothing.
	rec = signedInAs(t, api, registryReaderEmail).get(page)
	checkPage(t, "GET a registry, as a registry reader", rec, http.StatusOK)
	checkHTML(t, "GET a registry, as a registry reader", rec,
		`<dt class="label">Description</dt><dd class="text-body-01 whitespace-pre-wrap wrap-anywhere">The dev lab registry.</dd>`,
		`<form method="post" action="`+page+`/test">`,
		`<dt class="label">Password</dt><dd class="text-body-compact-01">Set</dd>`)
	for _, s := range []string{`<form method="post" action="` + page + `"`, `href="` + page + `/delete"`, "Edit registry", `id="password"`} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a registry, as a registry reader: the page contains %s, want it only for those who may", s)
		}
	}

	// An editor gets the form, and no way to delete the registry.
	rec = signedInAs(t, api, registryEditorEmail).get(page)
	checkHTML(t, "GET a registry, as a registry editor", rec, `<form method="post" action="`+page+`" class="panel space-y-8 p-4">`)
	if strings.Contains(rec.Body.String(), `href="`+page+`/delete"`) {
		t.Error("GET a registry, as a registry editor: the way to delete it, want it only for those who may")
	}

	// A registry over https:// sends its credentials encrypted, and one
	// without a password says so.
	ghcr := api.addRegistry(lab, "ghcr", "ghcr.io/example-org", "deploy-bot", "")
	rec = admin.get(registryURL(lab, ghcr))
	checkPage(t, "GET a registry over https://", rec, http.StatusOK, "Its URL is https://, so the credentials go over the network encrypted.")
	checkHTML(t, "GET a registry over https://", rec,
		`<dt class="label">URL</dt><dd class="font-mono text-code-02 wrap-anywhere">https://ghcr.io/example-org</dd>`,
		`<dt class="label">Host</dt><dd class="font-mono text-code-02 wrap-anywhere">ghcr.io</dd>`,
		` Encrypted</span></dd><dd class="helper">`,
		`<dt class="label">Password</dt><dd class="text-body-compact-01">Not set</dd>`)

	// Seeing a registry requires registries.read. A registry that doesn't
	// exist, or that's another project's, is the 404 page.
	for _, email := range []string{memberEmail, viewerEmail} {
		checkPage(t, "GET a registry, as "+email, signedInAs(t, api, email).get(page), http.StatusForbidden, "Not allowed", registriesNotAllowed)
	}
	other := api.addProject("Other", nil)
	theirs := api.addRegistry(other, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	for name, target := range map[string]string{
		"a registry that doesn't exist":  registriesURL(lab) + "/reg-gone",
		"another project's registry":     registriesURL(lab) + "/" + theirs.id,
		"a registry's page under a typo": registriesURL(lab) + "x/" + g.id,
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found")
	}
	checkPage(t, "GET a registry that doesn't exist", admin.get(registriesURL(lab)+"/reg-gone"), http.StatusNotFound, "The registry doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiRegistryCall(lab, g)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET a registry when the API fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestSaveRegistry(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	g := api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	api.addRegistry(lab, "ghcr", "ghcr.io", "deploy-bot", fakeGHCRToken)
	admin := signedInAs(t, api, adminEmail)
	page := registryURL(lab, g)
	call := apiRegistryCall(lab, g)
	formStart := busyFormStart() + `<form method="post" action="` + page + `" class="panel space-y-8 p-4">`
	mirror := "http://" + fakeLabRegistry + "/mirror"

	// form returns what the registry's form posts, filled with the
	// registry as it is, without a new password, with changes.
	form := func(changes map[string]string) map[string]string {
		values := map[string]string{"name": g.name, "description": g.description, "url": g.url, "username": g.username, "password": ""}
		maps.Copy(values, changes)
		return values
	}

	// The API gets the whole form, with the description's line breaks as
	// LF, but no password, which the form hasn't: the registry keeps its
	// stored one, as it may for a change of the URL's path. The page says
	// that the registry is saved.
	rec := admin.post(page, form(map[string]string{"name": "dev-lab", "description": "The dev lab.\r\nOn the lab network.", "url": mirror}))
	checkRedirect(t, "POST a registry", rec, page)
	want := map[string]string{
		"name": `"dev-lab"`, "description": `"The dev lab.\nOn the lab network."`, "url": `"` + mirror + `"`, "username": `"lab"`,
	}
	if got := lastBodyOf(t, api, http.MethodPatch, call); !maps.Equal(got, want) {
		t.Errorf("POST a registry: the API got %v, want %v", got, want)
	}
	if g.name != "dev-lab" || g.description != "The dev lab.\nOn the lab network." || g.url != mirror || g.password != fakeLabPassword {
		t.Errorf("POST a registry: the registry %q, %q, at %s", g.name, g.description, g.url)
	}
	rec = admin.get(page)
	checkPage(t, "GET the registry after it", rec, http.StatusOK, "Registry saved.")
	checkHTML(t, "GET the registry after it", rec,
		successNotice,
		`<h1 class="text-heading-04 wrap-anywhere">dev-lab</h1>`,
		descriptionPrefix+"The dev lab.\nOn the lab network.</textarea>",
		`<dt class="label">URL</dt><dd class="font-mono text-code-02 wrap-anywhere">`+mirror+`</dd>`)

	// A new password replaces the stored one.
	rotated := "lab-registry-secret-rotated"
	checkRedirect(t, "POST a registry with a new password", admin.post(page, form(map[string]string{"password": rotated})), page)
	if got := lastBodyOf(t, api, http.MethodPatch, call)["password"]; got != `"`+rotated+`"` || g.password != rotated {
		t.Errorf("POST a registry with a new password: the API got the password %s, and the registry has %q", got, g.password)
	}

	// A change of the URL's host, or of its scheme to http://, needs the
	// password again, as the API says, under the password's field; one of
	// its scheme to https:// doesn't.
	needed := "New password is required when the URL's host, or its scheme to http://, changes."
	before := *g
	rec = admin.post(page, form(map[string]string{"url": "http://registry.lab.test:5000"}))
	checkPage(t, "POST a registry with another host, without a password", rec, http.StatusUnprocessableEntity,
		"Registry not saved.", "Fix the error below and try again.", needed)
	checkHTML(t, "POST a registry with another host, without a password", rec,
		`<title>dev-lab · Lab · myLab</title>`, errorNotice, formStart,
		serverInput("url", "url", "http://registry.lab.test:5000", `inputmode="url" required aria-describedby="url-hint">`),
		passwordInput(`aria-invalid="true" aria-describedby="password-error">`),
		`<p id="password-error" class="error">`+html.EscapeString(needed)+`</p>`,
		themeBackTo(page))
	if *g != before {
		t.Error("POST a registry with another host, without a password: the registry changed")
	}
	secure := "https://" + fakeLabRegistry + "/mirror"
	checkRedirect(t, "POST a registry with https://, without a password", admin.post(page, form(map[string]string{"url": secure})), page)
	if g.url != secure || g.password != rotated {
		t.Errorf("POST a registry with https://, without a password: the registry is at %s, with the password %q", g.url, g.password)
	}
	checkHTML(t, "GET the registry after it", admin.get(page), ` Encrypted</span></dd>`)
	rec = admin.post(page, form(map[string]string{"url": mirror}))
	checkPage(t, "POST a registry with http://, without a password", rec, http.StatusUnprocessableEntity, "Registry not saved.", needed)
	checkRedirect(t, "POST a registry with http://, with a password",
		admin.post(page, form(map[string]string{"url": mirror, "password": fakeLabPassword})), page)
	if g.url != mirror || g.password != fakeLabPassword {
		t.Errorf("POST a registry with http://, with a password: the registry is at %s, with the password %q", g.url, g.password)
	}

	// A form that the API refuses keeps what was posted, but the password,
	// and says what's wrong, beside the registry as it is.
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		texts   []string
	}{
		{"a name that's taken", map[string]string{"name": "ghcr"}, http.StatusConflict,
			[]string{"Registry not saved.", "Fix the error below and try again.", "Name is taken."}},
		{"a host that's taken", map[string]string{"url": "https://ghcr.io/mirror", "password": fakeGHCRToken}, http.StatusConflict,
			[]string{"Registry not saved.", "Fix the error below and try again.", "URL has a host that another registry of the project has.", typeNewAgainHint}},
		{"an empty name", map[string]string{"name": ""}, http.StatusUnprocessableEntity,
			[]string{"Registry not saved.", "Name is empty."}},
		{"a URL with another scheme", map[string]string{"url": "ftp://" + fakeLabRegistry}, http.StatusUnprocessableEntity,
			[]string{"Registry not saved.", "URL has a scheme other than https:// and http://."}},
		{"an empty username", map[string]string{"username": ""}, http.StatusUnprocessableEntity,
			[]string{"Registry not saved.", "Username is empty."}},
		{"a password that's too long", map[string]string{"password": strings.Repeat("p", 4097)}, http.StatusUnprocessableEntity,
			[]string{"Registry not saved.", "New password is longer than 4096 bytes."}},
		{"a name and a username that aren't ones", map[string]string{"name": " ", "username": "lab:ops"}, http.StatusUnprocessableEntity,
			[]string{"Registry not saved.", "Fix the errors below and try again.", "Name is empty.",
				"Username has a colon, which basic authentication can't send in a username."}},
		{"a name that the API fails", map[string]string{"name": brokenName}, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST a registry with " + tc.name
		values := form(tc.changes)
		before := *g
		rec := admin.post(page, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<title>dev-lab · Lab · myLab</title>`, errorNotice, formStart,
			registryNameInput(values["name"], "required"),
			serverInput("url", "url", values["url"], "inputmode"),
			serverInput("username", "username", values["username"], "required"),
			passwordInput(""),
			`<dt class="label">URL</dt><dd class="font-mono text-code-02 wrap-anywhere">`+mirror+`</dd>`,
			themeBackTo(page))
		if values["password"] != "" {
			checkNoPassword(t, name, rec, values["password"])
		}
		if *g != before {
			t.Errorf("%s: the registry changed", name)
		}
	}

	// An editor may change a registry.
	checkRedirect(t, "POST a registry, as a registry editor",
		signedInAs(t, api, registryEditorEmail).post(page, form(map[string]string{"description": "Edited."})), page)
	want = map[string]string{"name": `"dev-lab"`, "description": `"Edited."`, "url": `"` + mirror + `"`, "username": `"lab"`}
	if got := lastBodyOf(t, api, http.MethodPatch, call); !maps.Equal(got, want) {
		t.Errorf("POST a registry, as a registry editor: the API got %v, want %v", got, want)
	}

	// Changing a registry requires registries.update, which a reader and
	// an adder lack. A registry that doesn't exist, or that's gone by the
	// time of the post, is the 404 page, and a permission that the user
	// lost the 403 page.
	patches := len(callsOf(api, http.MethodPatch, call))
	for _, email := range []string{registryReaderEmail, registryAdderEmail} {
		checkPage(t, "POST a registry, as "+email, signedInAs(t, api, email).post(page, form(nil)),
			http.StatusForbidden, "Not allowed", updateRegistryNotAllowed)
	}
	if n := len(callsOf(api, http.MethodPatch, call)) - patches; n != 0 {
		t.Errorf("POST a registry, as those who may not change it: %d calls to change it, want none", n)
	}
	checkPage(t, "POST a registry that doesn't exist", admin.post(registriesURL(lab)+"/reg-gone", form(nil)),
		http.StatusNotFound, "Page not found", "The registry doesn't exist.")
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"that's gone", refusing(api, http.MethodPatch, call, http.StatusNotFound, "registry_not_found", "the registry doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The registry doesn't exist."}},
		{"whose user lost registries.update", refusing(api, http.MethodPatch, call, http.StatusForbidden, "permission_denied",
			"the operation requires the permission registries.update"), http.StatusForbidden,
			[]string{"Not allowed", "The operation requires the permission registries.update."}},
	} {
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "POST a registry "+tc.name, b.post(page, form(nil)), tc.status, tc.texts...)
	}
}

func TestTestRegistry(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	g := api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	ghcr := api.addRegistry(lab, "ghcr", "ghcr.io", "deploy-bot", fakeGHCRToken)
	page := registryURL(lab, g)
	test := page + "/test"
	testCall := apiRegistryCall(lab, g) + "/test"

	// Everyone who sees the registry may test its stored credentials: its
	// page says how it went, with the test's code, once. The lab's
	// registry is http://, so its credentials went in the clear: its
	// success is a warning.
	for _, email := range []string{adminEmail, registryReaderEmail} {
		b := signedInAs(t, api, email)
		checkRedirect(t, "POST test, as "+email, b.post(test, nil), page)
		rec := b.get(page)
		checkPage(t, "GET the registry after it, as "+email, rec, http.StatusOK, "Credentials accepted.",
			"The registry at registry:5000 accepted the credentials. "+clearText)
		checkHTML(t, "GET the registry after it, as "+email, rec, warningNotice, registryTestCode(registryTestOK))
		if contains(b.get(page), "Credentials accepted.") {
			t.Errorf("GET the registry again, as %s: it says again how the test went", email)
		}
	}
	if n := len(callsOf(api, http.MethodPost, testCall)); n != 2 {
		t.Errorf("POST test: %d tests, want 2", n)
	}

	// The success of a registry over https:// is one.
	admin := signedInAs(t, api, adminEmail)
	ghcrPage := registryURL(lab, ghcr)
	checkRedirect(t, "POST test of ghcr", admin.post(ghcrPage+"/test", nil), ghcrPage)
	rec := admin.get(ghcrPage)
	checkPage(t, "GET ghcr after it", rec, http.StatusOK, "Credentials accepted.", "The registry at ghcr.io accepted the credentials.")
	checkHTML(t, "GET ghcr after it", rec, successNotice, registryTestCode(registryTestOK))
	if contains(rec, clearText) {
		t.Error("GET ghcr after it: it says that the credentials went in the clear")
	}

	// A test that fails says why, and what to check.
	g.password = "stale-5e1d"
	checkRedirect(t, "POST test of a registry whose password is stale", admin.post(test, nil), page)
	rec = admin.get(page)
	checkPage(t, "GET the registry after it", rec, http.StatusOK, "Credentials refused.",
		"The registry at registry:5000 refused the credentials. Check the username, and the password or access token. "+clearText)
	checkHTML(t, "GET the registry after it", rec, errorNotice, registryTestCode(registryTestAuthFailed))
	g.password = fakeLabPassword

	// A test that the API limits answers the registry's page, with the
	// API's Retry-After; any other failure, its notice there too.
	limited := newBrowser(t, Config{}, limiting(api, http.MethodPost, testCall, 42), nil)
	limited.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = limited.post(test, nil)
	checkPage(t, "POST test, too often", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.")
	checkHTML(t, "POST test, too often", rec,
		`<title>lab · Lab · myLab</title>`, `<div class="max-w-2xl">`+warningNotice, `<form method="post" action="`+test+`">`, themeBackTo(page))
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("POST test, too often: Retry-After %q, want 42", got)
	}
	fails := newBrowser(t, Config{}, failing(api, http.MethodPost, testCall), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(test, nil)
	checkPage(t, "POST test when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST test when the API fails", rec, `<h1 class="text-heading-04 wrap-anywhere">lab</h1>`, `<div class="max-w-2xl">`+errorNotice)

	// Seeing a registry, and so testing it, requires registries.read. A
	// registry that doesn't exist is the 404 page, and a permission that
	// the user lost the 403 page.
	tests := len(callsOf(api, http.MethodPost, testCall))
	for _, email := range []string{memberEmail, viewerEmail} {
		checkPage(t, "POST test, as "+email, signedInAs(t, api, email).post(test, nil), http.StatusForbidden, "Not allowed", registriesNotAllowed)
	}
	if n := len(callsOf(api, http.MethodPost, testCall)) - tests; n != 0 {
		t.Errorf("POST test, as those who don't see registries: %d tests, want none", n)
	}
	checkPage(t, "POST test of a registry that doesn't exist", admin.post(registriesURL(lab)+"/reg-gone/test", nil),
		http.StatusNotFound, "Page not found", "The registry doesn't exist.")
	lost := newBrowser(t, Config{}, refusing(api, http.MethodPost, testCall, http.StatusForbidden, "permission_denied",
		"the operation requires the permission registries.read"), nil)
	lost.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST test when the user lost registries.read", lost.post(test, nil), http.StatusForbidden,
		"Not allowed", "The operation requires the permission registries.read.")
}

func TestDeleteRegistry(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	g := api.addRegistry(lab, "lab", "http://"+fakeLabRegistry, "lab", fakeLabPassword)
	admin := signedInAs(t, api, adminEmail)
	page := registryURL(lab, g)
	target := page + "/delete"
	call := apiRegistryCall(lab, g)

	rec := admin.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK, deleteRegistryWarning)
	checkHTML(t, "GET delete", rec,
		`<title>Delete registry · Lab · myLab</title>`,
		`<h1 class="text-heading-04">Delete registry</h1>`,
		busyFormStart()+`<form method="post" action="`+target+`" class="panel space-y-8 p-4">`,
		`<dt class="label">Registry</dt><dd class="text-body-compact-01 wrap-anywhere">lab</dd><dd class="helper">http://registry:5000, as lab</dd>`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost" data-busy="Deleting…">Delete registry</button>`,
		themeBackTo(target),
		registriesNavCurrent(lab))

	// Deleting a registry requires registries.delete, which a reader, an
	// editor and an adder lack.
	for _, email := range []string{registryReaderEmail, registryEditorEmail, registryAdderEmail} {
		u := signedInAs(t, api, email)
		for name, rec := range map[string]*httptest.ResponseRecorder{"GET": u.get(target), "POST": u.post(target, nil)} {
			checkPage(t, name+" delete, as "+email, rec, http.StatusForbidden, "Not allowed", deleteRegistryNotAllowed)
		}
	}

	// A failure gets its notice, on the form; a permission that the user
	// lost is the 403 page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, call), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(target, nil)
	checkPage(t, "POST delete when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST delete when the API fails", rec,
		`<title>Delete registry · Lab · myLab</title>`, errorNotice, `<form method="post" action="`+target+`" class="panel space-y-8 p-4">`)
	lost := newBrowser(t, Config{}, refusing(api, http.MethodDelete, call, http.StatusForbidden, "permission_denied",
		"the operation requires the permission registries.delete"), nil)
	lost.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST delete when the user lost registries.delete", lost.post(target, nil), http.StatusForbidden,
		"Not allowed", "The operation requires the permission registries.delete.")
	if n := len(callsOf(api, http.MethodDelete, call)); n != 0 || len(lab.registries) != 1 {
		t.Errorf("the posts that failed: %d calls to delete the registry, and %d registries; want none, and 1", n, len(lab.registries))
	}

	// Once deleted, the registry is gone from the list, which says so, and
	// its page is the 404 page.
	checkRedirect(t, "POST delete", admin.post(target, nil), registriesURL(lab))
	if n := len(callsOf(api, http.MethodDelete, call)); n != 1 || len(lab.registries) != 0 {
		t.Errorf("POST delete: %d calls to delete it, and %d registries left; want 1 and none", n, len(lab.registries))
	}
	checkPage(t, "GET the registries after it", admin.get(registriesURL(lab)), http.StatusOK, "Registry deleted.", "The project has no registries yet.")
	checkPage(t, "GET the registry's page after it", admin.get(page), http.StatusNotFound, "Page not found", "The registry doesn't exist.")
	checkPage(t, "POST delete it again", admin.post(target, nil), http.StatusNotFound, "Page not found")
}

// TestRegistryTestNotice checks the notices of the tests that the fake
// doesn't answer: an unexpected answer, codes that the UI doesn't know, a
// test that failed with ok's code, and one without a message.
func TestRegistryTestNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  apiRegistryTest
		want alert
	}{
		{"an unexpected answer, over http://", apiRegistryTest{Code: registryTestUnexpectedResponse, Insecure: true,
			Message: "the registry at registry:5000 answered /v2/ with the HTTP status 404, where a registry answers 200 or 401"},
			alert{kind: noticeError, title: "Unexpected answer.", code: registryTestUnexpectedResponse,
				message: "The registry at registry:5000 answered /v2/ with the HTTP status 404, where a registry answers 200 or 401. " +
					"Check that the URL is a container registry's, which answers /v2/."}},
		{"a failure with a code that the UI doesn't know", apiRegistryTest{Code: "quota_exceeded", Message: "the registry at ghcr.io is over its quota"},
			alert{kind: noticeError, title: "Credentials not accepted.", message: "The registry at ghcr.io is over its quota.", code: "quota_exceeded"}},
		{"a failure with ok's code", apiRegistryTest{Code: registryTestOK, Message: "the registry at ghcr.io answered without a token"},
			alert{kind: noticeError, title: "Credentials not accepted.", message: "The registry at ghcr.io answered without a token.", code: registryTestOK}},
		{"a success with a code that the UI doesn't know, over http://", apiRegistryTest{OK: true, Code: "ok_anonymous", Insecure: true,
			Message: "the registry at registry:5000 lets anyone pull"},
			alert{kind: noticeWarning, title: "Credentials accepted.", code: "ok_anonymous",
				message: "The registry at registry:5000 lets anyone pull. " + clearText}},
		{"a refusal without a message", apiRegistryTest{Code: registryTestAuthFailed},
			alert{kind: noticeError, title: "Credentials refused.", message: "Check the username, and the password or access token.", code: registryTestAuthFailed}},
	} {
		if got := tested(tc.res); got != tc.want {
			t.Errorf("the notice of %s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestRegistryLifecycle is the issue's acceptance, against the fake: add
// the dev lab's registry, as the user lab, testing its credentials first,
// test it once it's saved, and delete it, posting what the pages' forms
// post.
func TestRegistryLifecycle(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withRegistriesLab(api)
	b := signedInAs(t, api, adminEmail)
	list := registriesURL(lab)
	values := map[string]string{"name": "lab", "description": "", "url": "http://" + fakeLabRegistry, "username": "lab", "password": fakeLabPassword}

	withTest := maps.Clone(values)
	withTest["test"] = ""
	rec := b.post(list, withTest)
	checkPage(t, "POST Test credentials", rec, http.StatusOK, "Credentials accepted.")
	checkHTML(t, "POST Test credentials", rec, registryTestCode(registryTestOK))
	rec = b.post(list, values)
	if len(lab.registries) != 1 {
		t.Fatalf("POST Add registry: %d registries, want 1", len(lab.registries))
	}
	g := lab.registries[0]
	page := registryURL(lab, g)
	checkRedirect(t, "POST Add registry", rec, page)
	checkPage(t, "GET the registry", b.get(page), http.StatusOK, "Registry added.")
	checkHTML(t, "GET the registries", b.get(list), "Insecure</span></td>")

	checkRedirect(t, "POST test", b.post(page+"/test", nil), page)
	rec = b.get(page)
	checkPage(t, "GET the registry after it", rec, http.StatusOK, "Credentials accepted.", "The registry at registry:5000 accepted the credentials.")
	checkHTML(t, "GET the registry after it", rec, registryTestCode(registryTestOK))
	checkNoPassword(t, "GET the registry after it", rec, fakeLabPassword)

	checkRedirect(t, "POST delete", b.post(page+"/delete", nil), list)
	checkPage(t, "GET the registries after it", b.get(list), http.StatusOK, "Registry deleted.", "The project has no registries yet.")
	if len(lab.registries) != 0 {
		t.Errorf("POST delete: %d registries, want none", len(lab.registries))
	}
}
