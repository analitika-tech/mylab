package web

import (
	"bytes"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// contains reports whether rec's page shows text, which it escapes as
// templ does.
func contains(rec *httptest.ResponseRecorder, text string) bool {
	return strings.Contains(rec.Body.String(), html.EscapeString(text))
}

// checkRedirect checks that rec is a 303 to location.
func checkRedirect(t *testing.T, name string, rec *httptest.ResponseRecorder, location string) {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Errorf("%s: status %d, want %d", name, rec.Code, http.StatusSeeOther)
	}
	if got := rec.Header().Get("Location"); got != location {
		t.Errorf("%s: Location %q, want %q", name, got, location)
	}
}

// checkPage checks that rec is a page with status, which shows each of
// texts.
func checkPage(t *testing.T, name string, rec *httptest.ResponseRecorder, status int, texts ...string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("%s: status %d, want %d", name, rec.Code, status)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("%s: Content-Type %q, want an HTML page", name, got)
	}
	for _, text := range texts {
		if !contains(rec, text) {
			t.Errorf("%s: the page doesn't show %q", name, text)
		}
	}
}

func TestRedirects(t *testing.T) {
	for _, tc := range []struct {
		name     string
		admin    bool
		target   string
		location string
	}{
		{"home, signed out", true, "/", "/sign-in?next=%2F"},
		{"home with a query, signed out", true, "/?a=1&b=2", "/sign-in?next=%2F%3Fa%3D1%26b%3D2"},
		{"sign-in, while setup is open", false, "/sign-in", "/setup"},
		{"sign-in with next, while setup is open", false, "/sign-in?next=%2F", "/setup"},
		{"setup, once it's closed", true, "/setup", "/sign-in"},
	} {
		api := newFakeAPI()
		if tc.admin {
			api.withAdmin()
		}
		b := newBrowser(t, Config{}, api, nil)
		checkRedirect(t, tc.name, b.get(tc.target), tc.location)
	}
}

func TestSignedOutPages(t *testing.T) {
	b := newBrowser(t, Config{Development: true}, newFakeAPI().withAdmin(), nil)
	rec := b.get("/sign-in?next=%2Fstyleguide")
	checkPage(t, "GET /sign-in", rec, http.StatusOK, "With your password", "With a link by email")
	body := rec.Body.String()
	for _, html := range []string{
		// The sign-in and the redeem forms send the browser to next.
		`<input type="hidden" name="next" value="/styleguide">`,
		`<fragment-token hidden><form method="post" action="/sign-in/redeem">`,
		`<script type="module" src="` + staticPath("fragment-token.js") + `"></script>`,
		// The theme switch comes back to the same page.
		`<input type="hidden" name="next" value="/sign-in?next=%2Fstyleguide">`,
	} {
		if !strings.Contains(body, html) {
			t.Errorf("GET /sign-in: the page doesn't contain %s", html)
		}
	}
	// A browser that isn't signed in gets no side navigation, and no
	// Sign out.
	for _, html := range []string{`<nav`, `action="/sign-out"`} {
		if strings.Contains(body, html) {
			t.Errorf("GET /sign-in: the page contains %s, want none", html)
		}
	}

	b = newBrowser(t, Config{}, newFakeAPI(), nil)
	checkPage(t, "GET /setup", b.get("/setup"), http.StatusOK, "Set up myLab", "Setup token")
}

func TestSetup(t *testing.T) {
	api := newFakeAPI()
	b := newBrowser(t, Config{}, api, nil)
	rec := b.post("/setup", map[string]string{
		// Pasted, with spaces around it.
		"setup_token":  " " + fakeSetupToken + "\n",
		"email":        adminEmail,
		"display_name": adminName,
		"password":     adminPassword,
	})
	checkRedirect(t, "POST /setup", rec, "/")
	if _, ok := b.cookies[sessionCookie]; !ok {
		t.Fatal("POST /setup: no session cookie, want the admin signed in")
	}
	rec = b.get("/")
	checkPage(t, "GET / after setup", rec, http.StatusOK, adminName, "Setup is done.", "Sign out")
	if contains(b.get("/"), "Setup is done.") {
		t.Error("GET / again: the page shows the flash again, want it once")
	}
	checkRedirect(t, "GET /setup after setup", b.get("/setup"), "/sign-in")
}

func TestSetupFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		form   map[string]string
		admin  bool
		status int
		texts  []string
	}{
		{
			"a wrong setup token",
			map[string]string{"setup_token": "wrong-token", "email": "x@lab.test", "display_name": "Xena", "password": adminPassword},
			false, http.StatusUnprocessableEntity,
			[]string{"Admin not created.", "Fix the error below and try again.", "The setup token is wrong.", `value="x@lab.test"`, `value="Xena"`},
		},
		{
			"invalid fields",
			map[string]string{"setup_token": fakeSetupToken, "email": "nope", "display_name": " ", "password": "short-pass"},
			false, http.StatusUnprocessableEntity,
			[]string{
				"Fix the errors below and try again.", "Email isn't an email address, such as ann@example.com.",
				"Display name is empty.", "Password must be at least 12 characters long.", `value="nope"`,
			},
		},
	} {
		b := newBrowser(t, Config{}, newFakeAPI(), nil)
		rec := b.post("/setup", tc.form)
		body := rec.Body.String()
		checkPage(t, tc.name, rec, tc.status)
		for _, text := range tc.texts {
			if !strings.Contains(body, text) && !contains(rec, text) {
				t.Errorf("%s: the page doesn't show %q", tc.name, text)
			}
		}
		// The secrets never come back in the page.
		for _, secret := range []string{tc.form["setup_token"], tc.form["password"]} {
			if strings.Contains(body, secret) {
				t.Errorf("%s: the page contains %q, want the secrets left out", tc.name, secret)
			}
		}
		if _, ok := b.cookies[sessionCookie]; ok {
			t.Errorf("%s: a session cookie, want none", tc.name)
		}
	}

	// Once there's an admin, a post goes to sign in.
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	rec := b.post("/setup", map[string]string{"setup_token": fakeSetupToken, "email": "x@lab.test", "display_name": "X", "password": adminPassword})
	checkRedirect(t, "POST /setup once it's closed", rec, "/sign-in")
	checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "There's an admin already: sign in.")
}

func TestSignIn(t *testing.T) {
	for next, want := range map[string]string{
		"/styleguide?x=1": "/styleguide?x=1",
		"":                "/",
		// Another site.
		"//evil.example/": "/",
	} {
		api := newFakeAPI().withAdmin()
		b := newBrowser(t, Config{}, api, nil)
		rec := b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword, "next": next})
		checkRedirect(t, "POST /sign-in with next "+next, rec, want)
		if b.cookies[sessionCookie] == "" {
			t.Errorf("POST /sign-in with next %s: no session cookie", next)
		}
	}
}

// TestSignInFails checks that every reason a password is refused gets the
// same message, so the page doesn't tell who has an account, and that the
// form keeps the email but never the password.
func TestSignInFails(t *testing.T) {
	var pages []string
	for _, email := range []string{adminEmail, "nobody@lab.test"} {
		b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
		rec := b.post("/sign-in", map[string]string{"email": email, "password": "wrong password!", "next": "/styleguide"})
		name := "a wrong password for " + email
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "Not signed in.", "Check the email address and the password, and try again.")
		body := rec.Body.String()
		if !strings.Contains(body, `value="`+email+`"`) {
			t.Errorf("%s: the form doesn't keep the email", name)
		}
		if strings.Contains(body, "wrong password!") {
			t.Errorf("%s: the page contains the password", name)
		}
		if !strings.Contains(body, `<input type="hidden" name="next" value="/styleguide">`) {
			t.Errorf("%s: the form loses next", name)
		}
		if _, ok := b.cookies[sessionCookie]; ok {
			t.Errorf("%s: a session cookie, want none", name)
		}
		pages = append(pages, strings.ReplaceAll(body, email, "EMAIL"))
	}
	if pages[0] != pages[1] {
		t.Error("a wrong password and an unknown email get different pages, want the same")
	}

	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	rec := b.post("/sign-in", map[string]string{"email": limitedEmail, "password": "x"})
	checkPage(t, "a sign-in over the rate limit", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.")
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("a sign-in over the rate limit: Retry-After %q, want 42", got)
	}
	rec = b.post("/sign-in", map[string]string{"email": brokenEmail, "password": "x"})
	checkPage(t, "a sign-in that the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
}

func TestSessionCookie(t *testing.T) {
	const thirtyDays = 30 * 24 * 60 * 60
	for _, secure := range []bool{false, true} {
		name, attrs := sessionCookie, "; HttpOnly; SameSite=Lax"
		if secure {
			name, attrs = "__Host-"+sessionCookie, "; HttpOnly; Secure; SameSite=Lax"
		}
		b := newBrowser(t, Config{SecureCookies: secure}, newFakeAPI().withAdmin(), nil)
		rec := b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword})
		re := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `=mls_session\d+; Path=/; Max-Age=(\d+)` + regexp.QuoteMeta(attrs) + `$`)
		var m []string
		for _, sc := range rec.Header().Values("Set-Cookie") {
			if strings.HasPrefix(sc, name+"=") {
				m = re.FindStringSubmatch(sc)
				if m == nil {
					t.Errorf("secure %t: Set-Cookie %q, want %s", secure, sc, re)
				}
			}
		}
		if m == nil {
			t.Errorf("secure %t: no session cookie %s", secure, name)
			continue
		}
		// It expires with the session, 30 days from now.
		if maxAge, _ := strconv.Atoi(m[1]); maxAge < thirtyDays-60 || maxAge > thirtyDays {
			t.Errorf("secure %t: Max-Age %d, want about %d", secure, maxAge, thirtyDays)
		}
		checkPage(t, "GET / with the cookie", b.get("/"), http.StatusOK, adminName)

		// The flash's cookie has the same attributes, and lasts a minute.
		rec = b.post("/sign-out", nil)
		flash := regexp.MustCompile(`^` + regexp.QuoteMeta(strings.TrimSuffix(name, sessionCookie)+flashCookie) +
			`=[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+; Path=/; Max-Age=60` + regexp.QuoteMeta(attrs) + `$`)
		found := false
		for _, sc := range rec.Header().Values("Set-Cookie") {
			found = found || flash.MatchString(sc)
		}
		if !found {
			t.Errorf("secure %t: sign-out's Set-Cookie %q, want a flash that matches %s", secure, rec.Header().Values("Set-Cookie"), flash)
		}
	}
}

func TestSessionEnded(t *testing.T) {
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	b.cookies[sessionCookie] = "mls_revoked"
	rec := b.get("/?x=1")
	checkRedirect(t, "GET / with an ended session", rec, "/sign-in?next=%2F%3Fx%3D1")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("GET / with an ended session: the session cookie stays, want it deleted")
	}
	checkPage(t, "GET /sign-in after it", b.get("/sign-in?next=%2F%3Fx%3D1"), http.StatusOK, "Your session has ended.")
	if rec := b.get("/sign-in"); contains(rec, "Your session has ended.") {
		t.Error("GET /sign-in again: the page shows the flash again, want it once")
	}

	// A page for anyone renders as for a browser that isn't signed in, and
	// the cookie goes.
	b.cookies[sessionCookie] = "mls_revoked"
	rec = b.get("/no-such-page")
	checkPage(t, "GET /no-such-page with an ended session", rec, http.StatusNotFound, "Page not found")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("GET /no-such-page with an ended session: the session cookie stays, want it deleted")
	}
}

func TestSignOut(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	token := api.signIn(adminEmail)
	b.cookies[sessionCookie] = token
	checkRedirect(t, "POST /sign-out", b.post("/sign-out", nil), "/sign-in")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("POST /sign-out: the session cookie stays, want it deleted")
	}
	calls := api.callsTo("/auth/sign-out")
	if len(calls) != 1 || calls[0].header.Get("Authorization") != "Bearer "+token {
		t.Errorf("POST /sign-out: the API's sign-out got %d calls, want 1 with the session's token", len(calls))
	}
	checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "You're signed out.")

	// The old cookie no longer signs anyone in.
	b.cookies[sessionCookie] = token
	checkRedirect(t, "GET / with the signed-out session", b.get("/"), "/sign-in?next=%2F")

	// Signing out again, with the session gone, still deletes the cookie.
	b.cookies[sessionCookie] = token
	checkRedirect(t, "POST /sign-out again", b.post("/sign-out", nil), "/sign-in")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("POST /sign-out again: the session cookie stays, want it deleted")
	}
	checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "You're signed out.")

	// When the API can't end the session, the cookie still goes, and the
	// page says so.
	failing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPath+"/auth/sign-out" {
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		api.ServeHTTP(w, r)
	})
	b = newBrowser(t, Config{}, failing, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	checkRedirect(t, "POST /sign-out that the API fails", b.post("/sign-out", nil), "/sign-in")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("POST /sign-out that the API fails: the session cookie stays, want it deleted")
	}
	checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "You're signed out of this browser.", "req-internal")
}

func TestSignInLink(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	// A user's address and any other get the same answer.
	for _, email := range []string{adminEmail, "nobody@lab.test"} {
		checkRedirect(t, "POST /sign-in/link for "+email, b.post("/sign-in/link", map[string]string{"email": email}), "/sign-in")
		checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "Check your email.", "If "+email+" is an active user's address")
	}
	rec := b.post("/sign-in/link", map[string]string{"email": "nope"})
	checkPage(t, "POST /sign-in/link for an invalid address", rec, http.StatusUnprocessableEntity,
		"Link not sent.", "Email isn't an email address, such as ann@example.com.")

	token := api.linkFor(adminEmail)
	if token == "" {
		t.Fatal("the API has no sign-in link for the admin")
	}
	rec = b.post("/sign-in/redeem", map[string]string{"token": token, "next": "/styleguide"})
	checkRedirect(t, "POST /sign-in/redeem", rec, "/styleguide")
	if b.cookies[sessionCookie] == "" {
		t.Error("POST /sign-in/redeem: no session cookie")
	}

	// A link works once.
	b = newBrowser(t, Config{}, api, nil)
	rec = b.post("/sign-in/redeem", map[string]string{"token": token, "next": "/styleguide"})
	checkPage(t, "POST /sign-in/redeem with a used link", rec, http.StatusUnprocessableEntity, "This sign-in link doesn't work.")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("POST /sign-in/redeem with a used link: a session cookie, want none")
	}
	// The page that the failed post renders comes back to GET /sign-in.
	if !strings.Contains(rec.Body.String(), `<input type="hidden" name="next" value="/sign-in?next=%2Fstyleguide">`) {
		t.Error("POST /sign-in/redeem with a used link: the theme switch doesn't come back to /sign-in")
	}
}

// TestSecretsStayOutOfLogs checks that the UI logs the API's failures
// without the tokens and the passwords that the calls carried.
func TestSecretsStayOutOfLogs(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), log)
	rec := b.post("/sign-in/redeem", map[string]string{"token": "mll_broken"})
	checkPage(t, "a redeem that the API fails", rec, http.StatusInternalServerError, "req-internal")
	rec = b.post("/sign-in", map[string]string{"email": brokenEmail, "password": "hunter2 hunter2"})
	checkPage(t, "a sign-in that the API fails", rec, http.StatusInternalServerError, "req-internal")
	if logs.Len() == 0 {
		t.Fatal("the UI logged nothing, want the API's failures")
	}
	for _, secret := range []string{"mll_broken", "hunter2"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log contains %q:\n%s", secret, logs.String())
		}
	}
}

func TestSignedInPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{Development: true}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	rec := b.get("/")
	checkPage(t, "GET /", rec, http.StatusOK, adminName)
	body := rec.Body.String()
	for _, html := range []string{
		`<title>Projects · myLab</title>`,
		`<nav aria-label="Main" class="sidenav">`,
		`<a href="/" class="sidenav-link" aria-current="page">`,
		`<a href="/styleguide" class="sidenav-link">`,
		`<p id="nav-development" class="sidenav-title">Development</p>`,
		`<a href="/account" class="shell-action min-w-0 gap-2">`,
		`<form method="post" action="/sign-out">`,
	} {
		if !strings.Contains(body, html) {
			t.Errorf("GET /: the page doesn't contain %s", html)
		}
	}
	rec = b.get("/styleguide")
	if !strings.Contains(rec.Body.String(), `<a href="/styleguide" class="sidenav-link" aria-current="page">`) {
		t.Error("GET /styleguide: its link isn't current")
	}
	// The inlined app.css has the attribute too, in selectors, and so has
	// the styleguide's scope switch, whose links aren't the side
	// navigation's.
	if n := strings.Count(rec.Body.String(), `class="sidenav-link" aria-current="page">`); n != 1 {
		t.Errorf("GET /styleguide: %d current links in the side navigation, want 1", n)
	}
}

func TestNav(t *testing.T) {
	proj := apiProject{ID: "proj-1", Name: "Lab"}
	may := func(perms ...string) myPermissions {
		return myPermissions{Project: &projectPermissions{ProjectID: proj.ID, Permissions: perms}}
	}
	for _, tc := range []struct {
		name string
		// sections returns the sections, which nav marks.
		sections func() []navSection
		// links is how many links the sections have, without the
		// Development section's.
		links int
		// current are the paths of pages, and the href of their current
		// link, if any.
		current map[string]string
	}{
		{"a member's platform", func() []navSection { return platformNav(myPermissions{}, nil) }, 5, map[string]string{
			"/notes":            "/notes",
			"/notes/x":          "/notes",
			"/cli":              "/cli",
			"/clix":             "",
			"/docs":             "/docs",
			"/docs/current/":    "/docs",
			"/":                 "/",
			"/alerts":           "/alerts",
			"/alerts/a-1":       "/alerts",
			"/alerts/table":     "/alerts",
			"/alertsx":          "",
			"/projects/new":     "/",
			"/projects/proj-1":  "/",
			"/projects":         "/",
			"/projectsx":        "",
			"/styleguide":       "/styleguide",
			"/styleguide/x":     "/styleguide",
			"/styleguidex":      "",
			"/no-such-page":     "",
			"/sign-in?next=":    "",
			"/account/sessions": "",
			"/admin/roles":      "",
		}},
		{"the platform of a holder of roles.read", func() []navSection {
			return platformNav(myPermissions{Platform: []string{"roles.read"}}, nil)
		}, 6, map[string]string{
			"/":                          "/",
			"/admin/roles":               "/admin/roles",
			"/admin/roles/new":           "/admin/roles",
			"/admin/roles/role-1":        "/admin/roles",
			"/admin/roles/role-1/delete": "/admin/roles",
			"/admin/rolesx":              "",
			"/admin":                     "",
			"/styleguide":                "/styleguide",
		}},
		{"the platform of a holder of users.invite", func() []navSection {
			return platformNav(myPermissions{Platform: []string{"users.invite"}}, nil)
		}, 6, map[string]string{
			"/":                           "/",
			"/admin/invites":              "/admin/invites",
			"/admin/invites/new":          "/admin/invites",
			"/admin/invites/inv-1/resend": "/admin/invites",
			"/admin/invites/inv-1/revoke": "/admin/invites",
			"/admin/invitesx":             "",
			"/admin/roles":                "",
		}},
		{"the platform of a holder of users.read", func() []navSection {
			return platformNav(myPermissions{Platform: []string{"users.read"}}, nil)
		}, 6, map[string]string{
			"/":                                "/",
			"/admin/users":                     "/admin/users",
			"/admin/users/u-1":                 "/admin/users",
			"/admin/users/u-1/platform-roles":  "/admin/users",
			"/admin/users/u-1/sessions/revoke": "/admin/users",
			"/admin/users/u-1/remove":          "/admin/users",
			"/admin/usersx":                    "",
			"/admin/invites":                   "",
			"/account":                         "",
		}},
		{"the platform of a holder of audit.read_all", func() []navSection {
			return platformNav(myPermissions{Platform: []string{"audit.read_all"}}, nil)
		}, 6, map[string]string{
			"/":                          "/",
			"/admin/audit-log":           "/admin/audit-log",
			"/admin/audit-logx":          "",
			"/projects/proj-1/audit-log": "/",
			"/admin/roles":               "",
		}},
		{"an admin's platform", func() []navSection { return platformNav(myPermissions{Platform: fakeAdminPermissions}, nil) }, 14, map[string]string{
			"/admin/sso":             "/admin/sso",
			"/admin/sso/new":         "/admin/sso",
			"/admin/notes":           "/admin/notes",
			"/admin/notes/note-1":    "/admin/notes",
			"/notes":                 "/notes",
			"/admin/git":             "/admin/git",
			"/admin/git/new":         "/admin/git",
			"/admin/git/repo-1/sync": "/admin/git",
			"/admin/gitx":            "",
			"/":                      "/",
			"/admin/users":           "/admin/users",
			"/admin/users/u-1":       "/admin/users",
			"/admin/invites":         "/admin/invites",
			"/admin/invites/new":     "/admin/invites",
			"/admin/roles":           "/admin/roles",
			"/admin/roles/new":       "/admin/roles",
			"/admin/variables":       "/admin/variables",
			"/admin/variables/X":     "/admin/variables",
			"/admin/playbooks":       "/admin/playbooks",
			"/admin/playbooks/x":     "/admin/playbooks",
			"/admin/audit-log":       "/admin/audit-log",
			"/accept-invite":         "",
		}},
		{"an owner's project", func() []navSection {
			return projectNav(proj, may("project.read", "project.update", "project.delete", "members.read", "members.manage", "audit.read",
				"ssh_keys.read", "servers.read", "registries.read", "variables.read", "playbooks.read", "playbook_runs.read"))
		}, 12, map[string]string{
			"/projects/proj-1":                          "/projects/proj-1",
			"/projects/proj-1/x":                        "/projects/proj-1",
			"/projects/proj-1/inventory":                "/projects/proj-1/inventory",
			"/projects/proj-1/inventoryx":               "/projects/proj-1",
			"/projects/proj-1/docs":                     "/projects/proj-1/docs/",
			"/projects/proj-1/docs/":                    "/projects/proj-1/docs/",
			"/projects/proj-1/docs/runbooks/restore":    "/projects/proj-1/docs/",
			"/projects/proj-1/docsx":                    "/projects/proj-1",
			"/projects/proj-1/members":                  "/projects/proj-1/members",
			"/projects/proj-1/members/u-1":              "/projects/proj-1/members",
			"/projects/proj-1/members/u-1/remove":       "/projects/proj-1/members",
			"/projects/proj-1/membersx":                 "/projects/proj-1",
			"/projects/proj-1/ssh-keys":                 "/projects/proj-1/ssh-keys",
			"/projects/proj-1/ssh-keys/new":             "/projects/proj-1/ssh-keys",
			"/projects/proj-1/ssh-keys/key-1":           "/projects/proj-1/ssh-keys",
			"/projects/proj-1/ssh-keys/key-1/delete":    "/projects/proj-1/ssh-keys",
			"/projects/proj-1/ssh-keysx":                "/projects/proj-1",
			"/projects/proj-1/servers":                  "/projects/proj-1/servers",
			"/projects/proj-1/servers/new":              "/projects/proj-1/servers",
			"/projects/proj-1/servers/probe":            "/projects/proj-1/servers",
			"/projects/proj-1/servers/srv-1":            "/projects/proj-1/servers",
			"/projects/proj-1/servers/srv-1/delete":     "/projects/proj-1/servers",
			"/projects/proj-1/serversx":                 "/projects/proj-1",
			"/projects/proj-1/registries":               "/projects/proj-1/registries",
			"/projects/proj-1/registries/new":           "/projects/proj-1/registries",
			"/projects/proj-1/registries/reg-1":         "/projects/proj-1/registries",
			"/projects/proj-1/registries/reg-1/test":    "/projects/proj-1/registries",
			"/projects/proj-1/registries/reg-1/delete":  "/projects/proj-1/registries",
			"/projects/proj-1/registriesx":              "/projects/proj-1",
			"/projects/proj-1/variables":                "/projects/proj-1/variables",
			"/projects/proj-1/variables/new":            "/projects/proj-1/variables",
			"/projects/proj-1/variables/DB_HOST":        "/projects/proj-1/variables",
			"/projects/proj-1/variables/DB_HOST/delete": "/projects/proj-1/variables",
			"/projects/proj-1/variablesx":               "/projects/proj-1",
			"/projects/proj-1/playbooks":                "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/new":            "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/validate":       "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/pb-1":           "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/pb-1/delete":    "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooksx":               "/projects/proj-1",
			"/projects/proj-1/playbooks/pb-1/run":       "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/builtin":        "/projects/proj-1/playbooks",
			"/projects/proj-1/playbooks/builtin/x/run":  "/projects/proj-1/playbooks",
			"/projects/proj-1/runs":                     "/projects/proj-1/runs",
			"/projects/proj-1/runs/run-1":               "/projects/proj-1/runs",
			"/projects/proj-1/runs/run-1/output.txt":    "/projects/proj-1/runs",
			"/projects/proj-1/runsx":                    "/projects/proj-1",
			"/projects/proj-1/audit-log":                "/projects/proj-1/audit-log",
			"/projects/proj-1/settings":                 "/projects/proj-1/settings",
			"/projects/proj-1/settings/delete":          "/projects/proj-1/settings",
			"/projects/proj-1/settings/git":             "/projects/proj-1/settings",
			"/projects/proj-1x":                         "",
			"/":                                         "",
			"/styleguide":                               "/styleguide",
		}},
		{"a project that the viewer may only delete", func() []navSection { return projectNav(proj, may("project.read", "project.delete")) }, 4, map[string]string{
			"/projects/proj-1/settings": "/projects/proj-1/settings",
			"/projects/proj-1/members":  "/projects/proj-1",
		}},
		{"a project whose git binding the viewer manages", func() []navSection { return projectNav(proj, may("project.read", "git_bindings.manage")) }, 4, map[string]string{
			"/projects/proj-1/settings/git":        "/projects/proj-1/settings",
			"/projects/proj-1/settings/git/delete": "/projects/proj-1/settings",
			"/projects/proj-1/docs/":               "/projects/proj-1/docs/",
		}},
		{"a viewer's project", func() []navSection { return projectNav(proj, may("project.read", "members.read")) }, 4, map[string]string{
			"/projects/proj-1":            "/projects/proj-1",
			"/projects/proj-1/members":    "/projects/proj-1/members",
			"/projects/proj-1/ssh-keys":   "/projects/proj-1",
			"/projects/proj-1/servers":    "/projects/proj-1",
			"/projects/proj-1/registries": "/projects/proj-1",
			"/projects/proj-1/variables":  "/projects/proj-1",
			"/projects/proj-1/settings":   "/projects/proj-1",
		}},
		{"a project whose members the viewer may not see", func() []navSection { return projectNav(proj, may("project.read")) }, 3, map[string]string{
			"/projects/proj-1":         "/projects/proj-1",
			"/projects/proj-1/members": "/projects/proj-1",
		}},
	} {
		for _, dev := range []bool{false, true} {
			s := &server{cfg: Config{Development: dev}}
			for path, want := range tc.current {
				var current []string
				links := 0
				for _, sec := range s.nav(path, tc.sections()) {
					for _, item := range sec.items {
						links++
						if item.current {
							current = append(current, item.href)
						}
					}
				}
				if !dev && want == "/styleguide" {
					want = ""
				}
				if got := strings.Join(current, " "); got != want {
					t.Errorf("%s, development %t, path %s: current %q, want %q", tc.name, dev, path, got, want)
				}
				wantLinks := tc.links
				if dev {
					wantLinks++
				}
				if links != wantLinks {
					t.Errorf("%s, development %t: %d links, want %d", tc.name, dev, links, wantLinks)
				}
			}
		}
	}
}

// TestNavSections checks the sections of a project's side navigation, by
// their titles, with their links: those that a viewer may use, and no
// section without links.
func TestNavSections(t *testing.T) {
	proj := apiProject{ID: "proj-1", Name: "Lab"}
	for _, tc := range []struct {
		name  string
		perms []string
		want  []string
	}{
		{"an owner", []string{"project.read", "project.update", "project.delete", "members.read", "audit.read",
			"ssh_keys.read", "servers.read", "registries.read", "variables.read", "playbooks.read"}, []string{
			": Overview, Inventory, Docs", "Provisioning: SSH keys, Servers, Registries, Variables, Playbooks",
			"Administration: Members, Audit log, Settings",
		}},
		{"a reader of playbooks", []string{"project.read", "playbooks.read"}, []string{": Overview, Inventory, Docs", "Provisioning: Playbooks"}},
		{"a reader of runs", []string{"project.read", "playbooks.read", "playbook_runs.read"}, []string{": Overview, Inventory, Docs", "Provisioning: Playbooks, Runs"}},
		{"a manager of workers", []string{"project.read", "playbook_runs.read", "workers.read", "join_tokens.manage"},
			[]string{": Overview, Inventory, Docs", "Provisioning: Runs, Workers, Join tokens"}},
		{"a reader of workers", []string{"project.read", "workers.read"}, []string{": Overview, Inventory, Docs", "Provisioning: Workers"}},
		{"a reader of stacks", []string{"project.read", "stacks.read"}, []string{": Overview, Inventory, Docs", "Deployments: Stacks"}},
		{"a monitor", []string{"project.read", "stacks.read", "monitoring.read"}, []string{": Overview, Inventory, Docs", "Deployments: Stacks", "Monitoring: Cluster"}},
		{"a viewer", []string{"project.read", "members.read"}, []string{": Overview, Inventory, Docs", "Administration: Members"}},
		{"a project's reader", []string{"project.read"}, []string{": Overview, Inventory, Docs"}},
		{"a manager of the git binding", []string{"project.read", "git_bindings.manage"}, []string{": Overview, Inventory, Docs", "Administration: Settings"}},
	} {
		var got []string
		for _, sec := range projectNav(proj, myPermissions{Project: &projectPermissions{ProjectID: proj.ID, Permissions: tc.perms}}) {
			var labels []string
			for _, item := range sec.items {
				labels = append(labels, item.label)
			}
			got = append(got, sec.title+": "+strings.Join(labels, ", "))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: the sections are %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFlash(t *testing.T) {
	b := newBrowser(t, Config{Development: true}, newFakeAPI().withAdmin(), nil)
	b.post("/sign-out", nil)
	value := b.cookies[flashCookie]
	if value == "" {
		t.Fatal("POST /sign-out: no flash")
	}
	data, sig, _ := strings.Cut(value, ".")
	other := newBrowser(t, Config{Development: true}, newFakeAPI().withAdmin(), nil)
	other.post("/sign-out", nil)
	for name, cookie := range map[string]string{
		"a changed flash":          data[:len(data)-2] + "xx." + sig,
		"another process's flash":  other.cookies[flashCookie],
		"a flash with a signature": data + ".",
		"a flash without a dot":    data,
	} {
		b.cookies[flashCookie] = cookie
		rec := b.get("/styleguide")
		if contains(rec, "You're signed out.") {
			t.Errorf("%s: the page shows it", name)
		}
		if _, ok := b.cookies[flashCookie]; ok {
			t.Errorf("%s: its cookie stays, want it deleted", name)
		}
	}
	b.cookies[flashCookie] = value
	checkPage(t, "a flash", b.get("/styleguide"), http.StatusOK, "You're signed out.")
}

func TestFailurePage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	failing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPath+"/me/permissions" {
			writeProblem(w, http.StatusServiceUnavailable, "unavailable", "the database is unavailable")
			return
		}
		api.ServeHTTP(w, r)
	})
	b := newBrowser(t, Config{}, failing, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	rec := b.get("/")
	checkPage(t, "GET / when the API fails", rec, http.StatusServiceUnavailable, "Something went wrong", "req-unavailable")
	if _, ok := b.cookies[sessionCookie]; !ok {
		t.Error("GET / when the API fails: the session cookie went, want it kept")
	}
}

func TestAPIClient(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	token := api.signIn(adminEmail)
	b.cookies[sessionCookie] = token
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:4242"
	req.Header.Set("User-Agent", "test-browser/1.0")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Request-ID", "browser-request")
	checkPage(t, "GET /", b.do(req), http.StatusOK)
	calls := api.callsTo("/me")
	if len(calls) != 1 {
		t.Fatalf("GET /: %d calls to /me, want 1", len(calls))
	}
	c := calls[0]
	if c.method != http.MethodGet || c.remoteAddr != req.RemoteAddr {
		t.Errorf("GET /: the API got %s from %s, want GET from %s", c.method, c.remoteAddr, req.RemoteAddr)
	}
	for header, want := range map[string]string{
		"Authorization":   "Bearer " + token,
		"Accept":          "application/json",
		"User-Agent":      "test-browser/1.0",
		"X-Forwarded-For": "203.0.113.9",
		"X-Request-ID":    "browser-request",
		// Only the browser's cookies carry the session, never the API's
		// calls.
		"Cookie": "",
	} {
		if got := c.header.Get(header); got != want {
			t.Errorf("GET /: the API got %s %q, want %q", header, got, want)
		}
	}

	// The calls of a browser that isn't signed in carry no token.
	b = newBrowser(t, Config{}, api, nil)
	b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword})
	calls = api.callsTo("/auth/password")
	if len(calls) != 1 {
		t.Fatalf("POST /sign-in: %d calls to /auth/password, want 1", len(calls))
	}
	if got := calls[0].header.Get("Authorization"); got != "" {
		t.Errorf("POST /sign-in: the API got Authorization %q, want none", got)
	}
	if got := calls[0].header.Get("Content-Type"); got != "application/json" {
		t.Errorf("POST /sign-in: the API got Content-Type %q, want application/json", got)
	}
}

// TestAPIAborts checks that an answer that the API aborts is an error of
// the call, rather than the abort of the browser's request.
func TestAPIAborts(t *testing.T) {
	c := &apiClient{
		h:    http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }),
		from: httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil),
	}
	if err := c.call(http.MethodGet, "/me", nil, nil); !errors.Is(err, errAborted) {
		t.Errorf("call: %v, want errAborted", err)
	}
}

func TestRetryIn(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                            "later",
		time.Second:                  "in 1 second",
		1500 * time.Millisecond:      "in 2 seconds",
		42 * time.Second:             "in 42 seconds",
		119 * time.Second:            "in 119 seconds",
		120 * time.Second:            "in 2 minutes",
		121 * time.Second:            "in 3 minutes",
		2 * time.Hour:                "in 120 minutes",
		2*time.Hour + time.Second:    "in 3 hours",
		4*time.Hour + 48*time.Minute: "in 5 hours",
	} {
		if got := retryIn(d); got != want {
			t.Errorf("retryIn(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestSentence(t *testing.T) {
	for phrase, want := range map[string]string{
		"":                           "",
		"is empty":                   "Is empty.",
		" the setup token is wrong ": "The setup token is wrong.",
		"done.":                      "Done.",
		"ünicode":                    "Ünicode.",
		// A name written in lowercase stays as named, as a whole word.
		"metrics-server doesn't answer: timeout": "metrics-server doesn't answer: timeout.",
		"metrics-server's figures are missing":   "metrics-server's figures are missing.",
		"metrics-server":                         "metrics-server.",
		"metrics-servers are many":               "Metrics-servers are many.",
		"metrics are missing":                    "Metrics are missing.",
	} {
		if got := sentence(phrase); got != want {
			t.Errorf("sentence(%q) = %q, want %q", phrase, got, want)
		}
	}
}
