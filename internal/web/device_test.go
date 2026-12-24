package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// deviceCode is the user code of the tests' device login, and
// deviceCodePath its page.
const (
	deviceCode     = "BDKF-XQTM"
	deviceCodePath = "/device?code=BDKF-XQTM"
)

// labctlLogin is the device login of a labctl.
var labctlLogin = fakeDeviceLogin{clientName: "labctl on build-01", ip: "198.51.100.7", userAgent: "labctl/0.1.0 (linux/arm64)"}

// deviceCalls returns the calls that the UI made to decide on device logins.
func deviceCalls(api *fakeAPI) int {
	return len(api.callsTo("/auth/device-logins/approve")) + len(api.callsTo("/auth/device-logins/deny"))
}

// The form asks for the code, and gets the login's page, which shows who asks
// to sign in, and as whom, and approves nothing by itself.
func TestDeviceRequestPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	login := api.addDeviceLogin(deviceCode, labctlLogin)
	login.created = utcTime(2026, 12, 10, 8, 15)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)

	rec := b.get("/device")
	checkPage(t, "GET /device", rec, http.StatusOK, "Device login")
	checkHTML(t, "GET /device", rec, `<form method="get" action="/device"`, `<input id="code" name="code" type="text" value=""`)
	if n := len(api.callsTo("/auth/device-logins/preview")); n != 0 {
		t.Errorf("GET /device: %d previews, want none without a code", n)
	}

	// As people type it.
	for _, target := range []string{deviceCodePath, "/device?code=+bdkf+xqtm+"} {
		rec = b.get(target)
		checkPage(t, "GET "+target, rec, http.StatusOK, deviceCode, "labctl on build-01", "labctl/0.1.0 (linux/arm64)", "198.51.100.7",
			adminName+" ("+adminEmail+")")
		checkHTML(t, "GET "+target, rec,
			"Approve this only if you just started it yourself, and the code is the one in your terminal. The client will be able to do everything that you can do.",
			"What the client says about itself. Nothing checks it.",
			`<time datetime="2026-12-10T08:15:00Z"`,
			`<form method="post" action="/device/approve"`,
			`<input type="hidden" name="code" value="`+deviceCode+`">`,
			`<button type="submit" formaction="/device/deny" class="btn btn-secondary">Deny</button>`)
	}
	if n := deviceCalls(api); n != 0 || login.status != "pending" {
		t.Errorf("getting the page made %d decisions, and the login is %s", n, login.status)
	}

	// Neither does a post from another site.
	req := postForm(t, "/device/approve", map[string][]string{"code": {deviceCode}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = b.do(req)
	if rec.Code != http.StatusForbidden || login.status != "pending" {
		t.Errorf("a post from another site: status %d, and the login is %s", rec.Code, login.status)
	}
}

// Approving and denying say what happens next, once, and an approval links to
// the sessions, where the client's shows with its name.
func TestDecideDevice(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)

	login := api.addDeviceLogin(deviceCode, labctlLogin)
	checkRedirect(t, "POST /device/approve", b.post("/device/approve", map[string]string{"code": deviceCode}), "/device")
	if login.status != "approved" || login.by != adminEmail {
		t.Errorf("the login is %s by %s, want approved by the admin", login.status, login.by)
	}
	rec := b.get("/device")
	checkPage(t, "GET /device after approving", rec, http.StatusOK, "Login approved.", "You can go back to your terminal")
	checkHTML(t, "GET /device after approving", rec, `<a href="/account#sessions" class="link">your sessions</a>`)
	if strings.Contains(rec.Body.String(), `name="code"`) {
		t.Error("GET /device after approving: the form, want only what comes next")
	}
	rec = b.get("/device")
	checkHTML(t, "GET /device again", rec, `name="code"`)
	if contains(rec, "Login approved.") {
		t.Error("GET /device again: the page shows the decision again, want it once")
	}

	client := api.redeemDevice(login)
	rec = b.get("/account")
	checkHTML(t, "GET /account", rec, `<section id="sessions"`)
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[1], "Device login") || !strings.Contains(rows[1], ">labctl on build-01</bdi>") ||
		!strings.Contains(rows[1], "the session of labctl on build-01, created ") || strings.Contains(rows[0], "<bdi") {
		t.Errorf("GET /account: the sessions are %q, want the client's, with its name", rows)
	}
	checkRedirect(t, "revoking it", b.post("/account/sessions/"+api.sessionID(client)+"/revoke", nil), "/account")
	if api.sessionID(client) != "" {
		t.Error("the client's session is still there once it's revoked")
	}

	login = api.addDeviceLogin("CCCC-DDDD", labctlLogin)
	checkRedirect(t, "POST /device/deny", b.post("/device/deny", map[string]string{"code": "CCCC-DDDD"}), "/device")
	if login.status != "denied" {
		t.Errorf("the login is %s, want denied", login.status)
	}
	rec = b.get("/device")
	checkPage(t, "GET /device after denying", rec, http.StatusOK, "Login denied.", "The client gets no session.")
	if strings.Contains(rec.Body.String(), `name="code"`) || strings.Contains(rec.Body.String(), "/account#sessions") {
		t.Error("GET /device after denying: the form or the sessions, want neither")
	}
}

// A code that's unknown, expired or decided on already shows the form again,
// filled in, with what to do next, on the login's page and for a decision.
func TestDeviceCodeFails(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	expired := api.addDeviceLogin("CCCC-CCCC", labctlLogin)
	expired.expired = true
	approved := api.addDeviceLogin("DDDD-DDDD", labctlLogin)
	approved.status = "approved"

	checkFails := func(name, code string, rec *httptest.ResponseRecorder, status int, texts ...string) {
		t.Helper()
		checkPage(t, name, rec, status, texts...)
		checkHTML(t, name, rec, `<form method="get" action="/device"`, `name="code" type="text" value="`+html.EscapeString(code)+`"`,
			`<input type="hidden" name="next" value="`+html.EscapeString(deviceRequestPath(code))+`">`)
		if strings.Contains(rec.Body.String(), "/device/approve") {
			t.Errorf("%s: the page has Approve", name)
		}
	}
	for _, code := range []string{"ZZZZ-ZZZZ", "CCCC-CCCC", "DDDD-DDDD", `"><script>alert(1)</script>`} {
		form := map[string]string{"code": code}
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"GET /device with " + code:          b.get(deviceRequestPath(code)),
			"POST /device/approve with " + code: b.post("/device/approve", form),
			"POST /device/deny with " + code:    b.post("/device/deny", form),
		} {
			checkFails(name, code, rec, http.StatusNotFound, "This code doesn't work.", "Run labctl login again")
		}
	}
	rec := b.get(deviceRequestPath(limitedCode))
	checkFails("a code over the rate limit", limitedCode, rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.")
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("a code over the rate limit: Retry-After %q, want 42", got)
	}
	checkFails("a code that the API fails", brokenCode, b.get(deviceRequestPath(brokenCode)), http.StatusInternalServerError,
		"Something went wrong.", "req-internal")
}

// What a client says about itself is plain text, cut to a sensible length.
func TestDeviceClientText(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	const script = `<script>alert(1)</script>`
	login := api.addDeviceLogin(deviceCode, fakeDeviceLogin{
		clientName: script + strings.Repeat("n", 200), userAgent: `"><img src=x>` + strings.Repeat("u", 500),
	})
	rec := b.get(deviceCodePath)
	checkPage(t, "a client with a long name", rec, http.StatusOK, script+strings.Repeat("n", maxClientName-len(script))+"…")
	body := rec.Body.String()
	for _, s := range []string{script, "<img", strings.Repeat("n", maxClientName), strings.Repeat("u", maxUserAgent)} {
		if strings.Contains(body, s) {
			t.Errorf("a client with a long name: the page contains %.40s", s)
		}
	}
	b.post("/device/approve", map[string]string{"code": deviceCode})
	api.redeemDevice(login)
	if body := b.get("/account").Body.String(); strings.Contains(body, script) || strings.Contains(body, strings.Repeat("n", maxClientName)) {
		t.Error("GET /account: the client's name isn't escaped, or isn't cut")
	}

	// Nor can it turn the text around.
	api.addDeviceLogin("DDDD-DDDD", fakeDeviceLogin{userAgent: "lab\u202ectl\x07"})
	checkHTML(t, "a client that turns its text around", b.get("/device?code=DDDD-DDDD"), "<bdi>lab\ufffdctl\ufffd</bdi>")

	// A client says nothing about itself.
	api.addDeviceLogin("CCCC-CCCC", fakeDeviceLogin{})
	checkHTML(t, "a client without a name", b.get("/device?code=CCCC-CCCC"), "<bdi>—</bdi>")
}

// A browser that isn't signed in signs in first, and comes back to the login:
// with its password, with an emailed link, whose page has no next, and after
// a decision's post too. Then it forgets the login.
func TestDeviceSignsInFirst(t *testing.T) {
	const toSignIn = "/sign-in?next=%2Fdevice%3Fcode%3DBDKF-XQTM"
	for name, signIn := range map[string]func(b *browser, api *fakeAPI) *httptest.ResponseRecorder{
		"with a password": func(b *browser, _ *fakeAPI) *httptest.ResponseRecorder {
			return b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword, "next": deviceCodePath})
		},
		"with a password, from the page that a link's request goes to": func(b *browser, _ *fakeAPI) *httptest.ResponseRecorder {
			return b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword, "next": "/"})
		},
		"with a link": func(b *browser, api *fakeAPI) *httptest.ResponseRecorder {
			checkRedirect(t, "POST /sign-in/link", b.post("/sign-in/link", map[string]string{"email": adminEmail}), "/sign-in")
			checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "Check your email.", "Open it in this browser")
			return b.post("/sign-in/redeem", map[string]string{"token": api.linkFor(adminEmail), "next": "/"})
		},
	} {
		api := newFakeAPI().withAdmin()
		login := api.addDeviceLogin(deviceCode, labctlLogin)
		b := newBrowser(t, Config{}, api, nil)
		checkRedirect(t, "GET /device?code=, signed out", b.get(deviceCodePath), toSignIn)
		if got := b.cookies[deviceRequestCookie]; got != deviceCodePath {
			t.Errorf("%s: the browser remembers %q, want %q", name, got, deviceCodePath)
		}
		checkRedirect(t, "signing in "+name, signIn(b, api), deviceCodePath)
		if got, ok := b.cookies[deviceRequestCookie]; ok {
			t.Errorf("%s: the browser still remembers %q once it's signed in", name, got)
		}
		checkPage(t, "the login's page, signed in "+name, b.get(deviceCodePath), http.StatusOK, "labctl on build-01")
		if login.status != "pending" {
			t.Errorf("%s: the login is %s, want it to wait for a click", name, login.status)
		}
	}

	// The page that asks for a code, and a decision whose session ended.
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	checkRedirect(t, "GET /device, signed out", b.get("/device"), "/sign-in?next=%2Fdevice")
	if got := b.cookies[deviceRequestCookie]; got != "/device" {
		t.Errorf("GET /device, signed out: the browser remembers %q", got)
	}
	b.cookies[sessionCookie] = "mls_revoked"
	checkRedirect(t, "POST /device/approve with an ended session", b.post("/device/approve", map[string]string{"code": deviceCode}), toSignIn)
	if _, ok := b.cookies[sessionCookie]; ok || b.cookies[deviceRequestCookie] != deviceCodePath {
		t.Errorf("POST /device/approve with an ended session: the cookies are %v", b.cookies)
	}
	checkPage(t, "GET /sign-in after it", b.get(toSignIn), http.StatusOK, "Your session has ended.")
	if n := deviceCalls(api); n != 0 {
		t.Errorf("%d decisions, want none without a session", n)
	}

	// A sign-in with a next of its own goes there, and the others home.
	rec := b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword, "next": "/account"})
	checkRedirect(t, "a sign-in with another next", rec, "/account")
	if _, ok := b.cookies[deviceRequestCookie]; ok {
		t.Error("a sign-in with another next: the browser still remembers the login")
	}
	b = newBrowser(t, Config{}, api, nil)
	checkRedirect(t, "a sign-in without a login", b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword}), "/")
}

// The cookie that remembers a login holds only its page, for 15 minutes, with
// the attributes of the UI's cookies. A value that isn't a login's page sends
// the browser nowhere.
func TestDeviceRequestCookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		name, attrs := deviceRequestCookie, "; HttpOnly; SameSite=Lax"
		if secure {
			name, attrs = "__Host-"+deviceRequestCookie, "; HttpOnly; Secure; SameSite=Lax"
		}
		b := newBrowser(t, Config{SecureCookies: secure}, newFakeAPI().withAdmin(), nil)
		want := regexp.MustCompile(`^` + regexp.QuoteMeta(name+"="+deviceCodePath+"; Path=/; Max-Age=900"+attrs) + `$`)
		if got := b.get(deviceCodePath).Header().Values("Set-Cookie"); len(got) != 1 || !want.MatchString(got[0]) {
			t.Errorf("secure %t: Set-Cookie %q, want %s", secure, got, want)
		}
		// A code that's no code isn't remembered.
		long := "/device?code=" + strings.Repeat("B", maxRememberedCode+1)
		if got := b.get(long).Header().Values("Set-Cookie"); len(got) != 0 {
			t.Errorf("secure %t: a long code sets %q", secure, got)
		}
	}
	for _, value := range []string{
		"//evil.example/device", "https://evil.example/device", `/\evil.example`, "/account", "/devices", "/device/approve", "",
	} {
		b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
		b.cookies[deviceRequestCookie] = value
		rec := b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword})
		checkRedirect(t, "a sign-in that remembers "+value, rec, "/")
	}
}
