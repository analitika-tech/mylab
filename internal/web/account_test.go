package web

import (
	"encoding/base64"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// utcTime returns the minute of a date, in UTC.
func utcTime(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

// checkHTML checks that rec's page has each of snippets, which are HTML.
func checkHTML(t *testing.T, name string, rec *httptest.ResponseRecorder, snippets ...string) {
	t.Helper()
	for _, s := range snippets {
		if !strings.Contains(rec.Body.String(), s) {
			t.Errorf("%s: the page doesn't contain %s", name, s)
		}
	}
}

// tableRows returns the rows of the body of rec's table, as HTML.
func tableRows(rec *httptest.ResponseRecorder) []string {
	_, body, _ := strings.Cut(rec.Body.String(), "<tbody>")
	body, _, _ = strings.Cut(body, "</tbody>")
	return strings.Split(body, "<tr>")[1:]
}

// The HTML of the fields of the account page, with their values.
const (
	themeBackToAccount = `<input type="hidden" name="next" value="/account">`
	headerNamePrefix   = `<span class="max-w-32 truncate max-sm:sr-only md:max-w-64">`
	displayNamePrefix  = `<input id="display-name" name="display_name" type="text" value="`
)

func TestAccountSignedOut(t *testing.T) {
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	checkRedirect(t, "GET /account, signed out", b.get("/account"), "/sign-in?next=%2Faccount")
	for _, target := range []string{"/account/profile", "/account/password", "/account/sessions/sess-0001/revoke"} {
		checkRedirect(t, "POST "+target+", signed out", b.post(target, nil), "/sign-in")
	}
}

func TestAccountPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	member := api.signIn(memberEmail)
	invite := api.signInWith(adminEmail, "invite", utcTime(2026, 11, 6, 7, 5), utcTime(2026, 12, 3, 22, 50))
	link := api.signInWith(adminEmail, "sign_in_link", utcTime(2026, 11, 20, 8, 15), utcTime(2026, 12, 4, 17, 40))
	current := api.signIn(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = current

	rec := b.get("/account")
	checkPage(t, "GET /account", rec, http.StatusOK, adminEmail)
	checkHTML(t, "GET /account", rec,
		`<h1 class="text-heading-04">Account</h1>`,
		// templ writes a template's own text as it is.
		"Your email address can't change.",
		displayNamePrefix+adminName+`"`,
		`<form method="post" action="/account/password"`,
		`<input type="email" autocomplete="username" value="`+adminEmail+`" hidden>`,
		themeBackToAccount)

	// The sessions are the admin's, in the API's order, each with its
	// times and its Revoke button, which screen readers tell apart.
	srOnly := func(text string) string { return `Revoke<span class="sr-only">` + html.EscapeString(text) + `</span>` }
	revoke := func(token string) string { return `action="/account/sessions/` + api.sessionID(token) + `/revoke"` }
	rows := tableRows(rec)
	want := [][]string{
		{
			">Invite", `<time datetime="2026-11-06T07:05:00Z">2026-11-06 07:05</time>`,
			`<time datetime="2026-12-03T22:50:00Z">2026-12-03 22:50</time>`,
			// It ends 30 days after it started, before it would idle out.
			`<time datetime="2026-12-06T07:05:00Z">2026-12-06 07:05</time>`,
			revoke(invite), srOnly(" the session created 2026-11-06 07:05 UTC"),
		},
		{
			">Sign-in link", `<time datetime="2026-11-20T08:15:00Z">2026-11-20 08:15</time>`,
			`<time datetime="2026-12-04T17:40:00Z">2026-12-04 17:40</time>`,
			// It ends 7 days after it was last seen, unless it's used.
			`<time datetime="2026-12-11T17:40:00Z">2026-12-11 17:40</time>`,
			revoke(link), srOnly(" the session created 2026-11-20 08:15 UTC"),
		},
		{">Password", `<span class="tag">This browser</span>`, revoke(current), srOnly(" this browser's session")},
	}
	if len(rows) != len(want) {
		t.Fatalf("GET /account: %d sessions, want the admin's %d", len(rows), len(want))
	}
	for i, snippets := range want {
		for _, s := range snippets {
			if !strings.Contains(rows[i], s) {
				t.Errorf("GET /account: session %d doesn't contain %s", i+1, s)
			}
		}
		if mine := i == len(want)-1; strings.Contains(rows[i], "This browser") != mine {
			t.Errorf("GET /account: session %d is this browser's %t, want %t", i+1, !mine, mine)
		}
	}

	// The page reads every page of the list: the API's first, of 2, and
	// the next after its cursor, which is the last.
	cursor := base64.RawURLEncoding.EncodeToString([]byte(api.sessionID(link)))
	var queries []string
	for _, c := range api.callsTo("/me/sessions") {
		queries = append(queries, c.query)
	}
	if got, want := strings.Join(queries, " "), "limit=200 cursor="+cursor+"&limit=200"; got != want {
		t.Errorf("GET /account: the sessions' queries %q, want %q", got, want)
	}

	// A member has no password, so no password form.
	mb := newBrowser(t, Config{}, api, nil)
	mb.cookies[sessionCookie] = member
	rec = mb.get("/account")
	checkPage(t, "GET /account, as a member", rec, http.StatusOK, memberEmail)
	checkHTML(t, "GET /account, as a member", rec, displayNamePrefix+memberName+`"`)
	if strings.Contains(rec.Body.String(), `action="/account/password"`) {
		t.Error("GET /account, as a member: a password form, want none for a user without a password")
	}
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], `<span class="tag">This browser</span>`) {
		t.Errorf("GET /account, as a member: sessions %q, want only this browser's", rows)
	}
}

func TestAccountProfile(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)

	// The API trims the name.
	checkRedirect(t, "POST /account/profile", b.post("/account/profile", map[string]string{"display_name": " Grace Hopper "}), "/account")
	rec := b.get("/account")
	checkPage(t, "GET /account after it", rec, http.StatusOK, "Profile saved.")
	checkHTML(t, "GET /account after it", rec, headerNamePrefix+"Grace Hopper</span>", displayNamePrefix+`Grace Hopper"`)

	long := strings.Repeat("ab", 51)
	for _, tc := range []struct {
		name, displayName string
		status            int
		texts             []string
	}{
		{"an empty name", " ", http.StatusUnprocessableEntity, []string{"Profile not saved.", "Fix the error below and try again.", "Display name is empty."}},
		{"a name that's too long", long, http.StatusUnprocessableEntity, []string{"Profile not saved.", "Display name is longer than 100 characters."}},
		{"a name that the API fails", brokenName, http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST /account/profile with " + tc.name
		rec := b.post("/account/profile", map[string]string{"display_name": tc.displayName})
		checkPage(t, name, rec, tc.status, tc.texts...)
		// The form keeps the name that was posted, while the header shows
		// the user's, and the theme switch comes back to the page.
		checkHTML(t, name, rec, displayNamePrefix+html.EscapeString(tc.displayName)+`"`, headerNamePrefix+"Grace Hopper</span>", themeBackToAccount)
	}
}

func TestAccountPassword(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	other := api.signIn(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)

	const newPassword = "a brand new password"
	for _, tc := range []struct {
		name                   string
		current, next, confirm string
		// called is whether the page calls the API, and err the error under
		// the field.
		called bool
		err    string
	}{
		{"a confirmation that doesn't match", adminPassword, newPassword, newPassword + "!", false,
			"Confirm new password doesn't match the new password."},
		{"a wrong current password", "not the password at all", newPassword, newPassword, true,
			"Current password is wrong, or your account is locked: after 5 wrong passwords, it's locked for 15 minutes."},
		{"a short new password", adminPassword, "too short", "too short", true,
			"New password must be at least 12 characters long."},
	} {
		name := "POST /account/password with " + tc.name
		calls := len(api.callsTo("/me/password"))
		rec := b.post("/account/password", map[string]string{"current_password": tc.current, "new_password": tc.next, "confirm_password": tc.confirm})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "Password not changed.", "Fix the error below and try again.", tc.err)
		checkHTML(t, name, rec, themeBackToAccount)
		if called := len(api.callsTo("/me/password")) > calls; called != tc.called {
			t.Errorf("%s: called the API %t, want %t", name, called, tc.called)
		}
		for _, secret := range []string{tc.current, tc.next, tc.confirm} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("%s: the page shows the password %q, which was posted", name, secret)
			}
		}
	}

	rec := b.post("/account/password", map[string]string{"current_password": adminPassword, "new_password": newPassword, "confirm_password": newPassword})
	checkRedirect(t, "POST /account/password", rec, "/account")
	checkPage(t, "GET /account after it", b.get("/account"), http.StatusOK, "Password changed.", "Your other sessions are signed out.")
	if api.sessionID(other) != "" {
		t.Error("POST /account/password: the admin's other session goes on, want it ended")
	}

	// A member, who has no password, has no form to post.
	mb := newBrowser(t, Config{}, api, nil)
	mb.cookies[sessionCookie] = api.signIn(memberEmail)
	calls := len(api.callsTo("/me/password"))
	rec = mb.post("/account/password", map[string]string{"current_password": "x", "new_password": newPassword, "confirm_password": newPassword})
	checkRedirect(t, "POST /account/password, as a member", rec, "/account")
	checkPage(t, "GET /account after it", mb.get("/account"), http.StatusOK, "Password not changed.", "You have no password: you sign in with links.")
	if len(api.callsTo("/me/password")) != calls {
		t.Error("POST /account/password, as a member: the page called the API, want no call")
	}
}

func TestAccountRevoke(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	member := api.signIn(memberEmail)
	other := api.signInWith(adminEmail, "sign_in_link", utcTime(2026, 11, 20, 8, 15), utcTime(2026, 12, 4, 17, 40))
	current := api.signIn(adminEmail)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = current

	otherID, memberID := api.sessionID(other), api.sessionID(member)
	target := "/account/sessions/" + otherID + "/revoke"
	checkRedirect(t, "POST "+target, b.post(target, nil), "/account")
	rec := b.get("/account")
	checkPage(t, "GET /account after it", rec, http.StatusOK, "Session revoked.")
	if api.sessionID(other) != "" || strings.Contains(rec.Body.String(), target) {
		t.Errorf("POST %s: the session goes on, want it revoked and gone from the list", target)
	}

	// A session that has ended is gone already, as another user's is to
	// the API.
	for name, id := range map[string]string{"a revoked session": otherID, "another user's session": memberID} {
		checkRedirect(t, "revoking "+name, b.post("/account/sessions/"+id+"/revoke", nil), "/account")
		checkPage(t, "GET /account after it", b.get("/account"), http.StatusOK, "That session has already ended.")
	}
	if api.sessionID(member) == "" {
		t.Error("revoking another user's session: it ended, want it kept")
	}

	// A failure shows above the sessions.
	rec = b.post("/account/sessions/"+brokenSessionID+"/revoke", nil)
	checkPage(t, "a revoke that the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "a revoke that the API fails", rec, themeBackToAccount)

	// Revoking this browser's session signs it out.
	target = "/account/sessions/" + api.sessionID(current) + "/revoke"
	checkRedirect(t, "revoking this browser's session", b.post(target, nil), "/sign-in")
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("revoking this browser's session: the session cookie stays, want it deleted")
	}
	if api.sessionID(current) != "" {
		t.Error("revoking this browser's session: it goes on, want it revoked")
	}
	checkPage(t, "GET /sign-in after it", b.get("/sign-in"), http.StatusOK, "You're signed out.", "You revoked this browser's session.")
}
