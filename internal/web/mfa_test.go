package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

var challengeField = regexp.MustCompile(`name="challenge_token" value="(mlc_[a-z0-9]+)"`)

// challengeOf returns the second step's token that the code page carries.
func challengeOf(t *testing.T, body string) string {
	t.Helper()
	m := challengeField.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the page has no second step's token:\n%s", body)
	}
	return m[1]
}

// withMFA gives the user with email MFA.
func (f *fakeAPI) withMFA(email string) *fakeAPI {
	u := f.users[email]
	u.mfa = true
	f.users[email] = u
	f.newRecoveryCodes(email)
	return f
}

// The sign-in asks for the code of a user with MFA, keeps its second step's
// token out of URLs, asks again after a wrong code, and signs in with the
// right one, or with a recovery code (UI-47).
func TestSignInWithCode(t *testing.T) {
	api := newFakeAPI().withAdmin().withMFA(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	rec := b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword, "next": "/styleguide"})
	checkPage(t, "the password of a user with MFA", rec, http.StatusOK, "type the code that your authenticator app shows",
		"Use a recovery code")
	checkHTML(t, "the code page", rec, `autocomplete="one-time-code"`, `inputmode="numeric"`)
	if b.cookies[sessionCookie] != "" {
		t.Error("the password alone started a session")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the code page's Cache-Control is %q, want no-store", got)
	}
	ch := challengeOf(t, rec.Body.String())

	rec = b.post("/sign-in/mfa", map[string]string{"challenge_token": ch, "code": "111111", "next": "/styleguide"})
	checkPage(t, "a wrong code", rec, http.StatusUnprocessableEntity, "That code didn't work.")
	if challengeOf(t, rec.Body.String()) != ch {
		t.Error("the code page after a wrong code lost the second step")
	}
	checkRedirect(t, "the right code", b.post("/sign-in/mfa", map[string]string{"challenge_token": ch, "code": fakeMFACode, "next": "/styleguide"}), "/styleguide")
	if b.cookies[sessionCookie] == "" {
		t.Error("the right code started no session")
	}

	// A recovery code, after a link.
	b = newBrowser(t, Config{}, api, nil)
	api.links["mll_mfa"] = adminEmail
	rec = b.post("/sign-in/redeem", map[string]string{"token": "mll_mfa", "next": "/"})
	ch = challengeOf(t, rec.Body.String())
	code := api.mfa.codes[adminEmail][0]
	checkRedirect(t, "a recovery code", b.post("/sign-in/mfa", map[string]string{"challenge_token": ch, "recovery_code": strings.ToUpper(code)}), "/")
}

// A second step that ended, or a locked one, goes back to sign in, saying
// why.
func TestSignInWithCodeFails(t *testing.T) {
	api := newFakeAPI().withAdmin().withMFA(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	checkPage(t, "an ended second step", b.post("/sign-in/mfa", map[string]string{"challenge_token": "mlc_gone", "code": fakeMFACode}),
		http.StatusUnprocessableEntity, "Sign in again.", "With your password")
	ch := challengeOf(t, b.post("/sign-in", map[string]string{"email": adminEmail, "password": adminPassword}).Body.String())
	rec := b.post("/sign-in/mfa", map[string]string{"challenge_token": ch, "code": fakeLockingCode})
	checkPage(t, "a locked second step", rec, http.StatusTooManyRequests, "Too many wrong codes.", "locked for 15 minutes")
	if rec.Header().Get("Retry-After") != "900" {
		t.Errorf("the locked second step's Retry-After is %q", rec.Header().Get("Retry-After"))
	}
}

// The account page sets MFA up: the QR code and the key, a wrong code, the
// right one, and the recovery codes, shown once; then it makes new ones,
// and turns MFA off (UI-47).
func TestAccountMFA(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	rec := b.get("/account")
	checkPage(t, "the account page without MFA", rec, http.StatusOK, "Two-factor authentication", "Set up an authenticator")
	checkHTML(t, "the account page without MFA", rec, `action="/account/mfa/setup"`)

	rec = b.post("/account/mfa/setup", nil)
	checkPage(t, "the set-up", rec, http.StatusOK, "JBSW Y3DP EHPK 3PXP")
	checkHTML(t, "the set-up", rec, "<svg", `aria-label="QR code of the authenticator's secret"`, `autocomplete="one-time-code"`)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the set-up page may be cached")
	}
	rec = b.post("/account/mfa/confirm", map[string]string{"code": "111111", "secret": fakeMFASecret, "otpauth_uri": "otpauth://totp/my-lab:x?secret=" + fakeMFASecret})
	checkPage(t, "a wrong code", rec, http.StatusUnprocessableEntity, "MFA isn't on yet.", "The code is wrong.")
	checkHTML(t, "a wrong code", rec, "<svg")

	checkRedirect(t, "the right code", b.post("/account/mfa/confirm", map[string]string{"code": fakeMFACode}), "/account/mfa/recovery-codes")
	codes := api.mfa.codes[adminEmail]
	rec = b.get("/account/mfa/recovery-codes")
	checkPage(t, "the recovery codes", rec, http.StatusOK, "shown only this once", codes[0], codes[9], "saved them")
	checkHTML(t, "the recovery codes", rec, `download="mylab-recovery-codes.txt"`)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the recovery codes' page may be cached")
	}
	checkRedirect(t, "the recovery codes a second time", b.get("/account/mfa/recovery-codes"), "/account#mfa")

	checkPage(t, "the account page with MFA", b.get("/account"), http.StatusOK, "New recovery codes", "Turn off MFA")
	checkPage(t, "new codes with a wrong code", b.post("/account/mfa/recovery-codes", map[string]string{"code": "111111"}),
		http.StatusUnprocessableEntity, "No new recovery codes.", "The code is wrong")
	checkRedirect(t, "new codes", b.post("/account/mfa/recovery-codes", map[string]string{"code": fakeMFACode}), "/account/mfa/recovery-codes")
	checkPage(t, "the new codes", b.get("/account/mfa/recovery-codes"), http.StatusOK, api.mfa.codes[adminEmail][0])
	checkPage(t, "turning off, locked", b.post("/account/mfa/disable", map[string]string{"code": fakeLockingCode}),
		http.StatusTooManyRequests, "locked for 15 minutes")
	checkRedirect(t, "turning off with a recovery code", b.post("/account/mfa/disable", map[string]string{"code": api.mfa.codes[adminEmail][1]}), "/account#mfa")
	if api.users[adminEmail].mfa {
		t.Error("MFA is still on")
	}
}

// When mylab requires MFA, a user without it lands on the MFA page from
// every page, and may sign out (UI-47).
func TestMFARequired(t *testing.T) {
	api := newFakeAPI().withAdmin()
	api.mfa.required = true
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	for _, path := range []string{"/", "/account", "/admin/users", "/device"} {
		checkRedirect(t, "GET "+path+" before enrolling", b.get(path), "/account/mfa")
	}
	checkPage(t, "the MFA page", b.get("/account/mfa"), http.StatusOK, "mylab requires two-factor authentication.", "Set up an authenticator")
	checkHTML(t, "the set-up", b.post("/account/mfa/setup", nil), "<svg")
	checkRedirect(t, "confirming", b.post("/account/mfa/confirm", map[string]string{"code": fakeMFACode}), "/account/mfa/recovery-codes")
	if rec := b.get("/account"); rec.Code != http.StatusOK {
		t.Errorf("the account page after enrolling: %d", rec.Code)
	}
	checkRedirect(t, "signing out", b.post("/sign-out", nil), "/sign-in")
}

// An admin resets a user's MFA from the user's page, once the box is
// checked; never their own (UI-47).
func TestResetUserMFA(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withMFA(memberEmail).withMFA(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	member := "/admin/users/" + fakeUserID(memberEmail)
	checkPage(t, "a user with MFA", b.get(member), http.StatusOK, "Reset MFA", "them who asks")
	if contains(b.get("/admin/users/"+fakeUserID(adminEmail)), "Reset MFA") {
		t.Error("the admin's own page offers to reset their MFA")
	}
	checkPage(t, "a reset without the box", b.post(member+"/mfa/reset", nil), http.StatusUnprocessableEntity, "MFA not reset.", "Check the box")
	checkRedirect(t, "a reset", b.post(member+"/mfa/reset", map[string]string{"confirm": "yes"}), member)
	if api.users[memberEmail].mfa {
		t.Error("the member's MFA is still on")
	}
	checkPage(t, "the member's page after the reset", b.get(member), http.StatusOK, "MFA reset.")
}

// With MFA required, an unenrolled viewer goes to /account/mfa from a
// project's pages and partials too, an htmx request by HX-Redirect; and an
// API's mfa_enrollment_required that the UI didn't foresee does the same.
// (From the review of UI-47.)
func TestProjectPagesBeforeEnrolling(t *testing.T) {
	api := newFakeAPI().withAdmin()
	api.mfa.required = true
	p := api.addProject("demo", map[string][]string{adminEmail: {"owner"}})
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	for _, path := range []string{"/projects/" + p.id, "/projects/" + p.id + "/servers", "/projects/" + p.id + "/alerts/table"} {
		checkRedirect(t, "GET "+path+" before enrolling", b.get(path), "/account/mfa")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/projects/"+p.id+"/alerts/table", nil)
	req.Header.Set("HX-Request", "true")
	rec := b.do(req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/account/mfa" {
		t.Errorf("an htmx request before enrolling: %d, HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
}

// The recovery codes' cookie shows them only to the user whose they are,
// and only within 60 seconds.
func TestRecoveryCodesCookieBound(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	api := newFakeAPI().withAdmin().withMember()
	h := Handler(Config{API: api, Now: func() time.Time { return clock() }}, slog.New(slog.DiscardHandler))
	admin := &browser{t: t, h: h, cookies: map[string]string{sessionCookie: api.signIn(adminEmail)}}
	member := &browser{t: t, h: h, cookies: map[string]string{sessionCookie: api.signIn(memberEmail)}}

	enroll := func() string {
		admin.post("/account/mfa/setup", nil)
		checkRedirect(t, "confirming", admin.post("/account/mfa/confirm", map[string]string{"code": fakeMFACode}), "/account/mfa/recovery-codes")
		for name, value := range admin.cookies {
			if strings.HasSuffix(name, newRecoveryCodesCookie) {
				return value
			}
		}
		t.Fatal("no cookie of the recovery codes")
		return ""
	}
	cookie := enroll()
	name := sessionCookieName(admin, newRecoveryCodesCookie)
	member.cookies[name] = cookie
	checkRedirect(t, "another user's recovery codes", member.get("/account/mfa/recovery-codes"), "/account#mfa")
	admin.cookies[name] = cookie
	checkPage(t, "the user's own, within 60 s", admin.get("/account/mfa/recovery-codes"), http.StatusOK, "shown only this once")

	now = now.Add(61 * time.Second)
	admin.cookies[name] = cookie
	checkRedirect(t, "recovery codes after 61 s", admin.get("/account/mfa/recovery-codes"), "/account#mfa")
}

// sessionCookieName returns the name of b's cookie that ends with name.
func sessionCookieName(b *browser, name string) string {
	for n := range b.cookies {
		if strings.HasSuffix(n, name) {
			return n
		}
	}
	return name
}
