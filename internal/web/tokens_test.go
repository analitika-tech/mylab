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

// patBody is the body of a POST /me/tokens that the UI sent.
type patBody struct {
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
	ProjectIDs  []string  `json:"project_ids"`
	ExpiresAt   time.Time `json:"expires_at"`
	// Raw has the body's keys, to tell a missing project_ids from null.
	Raw map[string]json.RawMessage `json:"-"`
}

// lastPATBody returns the body of the last POST /me/tokens that api got,
// or fails the test.
func lastPATBody(t *testing.T, api *fakeAPI) patBody {
	t.Helper()
	var body patBody
	for _, c := range api.callsTo("/me/tokens") {
		if c.method == http.MethodPost {
			body = patBody{}
			if err := json.Unmarshal([]byte(c.body), &body); err != nil {
				t.Fatalf("POST /me/tokens: body %q: %v", c.body, err)
			}
			_ = json.Unmarshal([]byte(c.body), &body.Raw)
		}
	}
	if body.Name == "" {
		t.Fatal("POST /me/tokens: no call")
	}
	return body
}

// postTokenCalls counts the POST /me/tokens that api got.
func postTokenCalls(api *fakeAPI) int {
	n := 0
	for _, c := range api.callsTo("/me/tokens") {
		if c.method == http.MethodPost {
			n++
		}
	}
	return n
}

// rowsIn returns the rows of the body of the first table in page, as HTML.
func rowsIn(page string) []string {
	_, body, _ := strings.Cut(page, "<tbody>")
	body, _, _ = strings.Cut(body, "</tbody>")
	return strings.Split(body, "<tr")[1:]
}

func TestTokensSignedOut(t *testing.T) {
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	checkRedirect(t, "GET /account/tokens/new, signed out", b.get("/account/tokens/new"), "/sign-in?next=%2Faccount%2Ftokens%2Fnew")
	for _, target := range []string{"/account/tokens/new", "/account/tokens/pat-1/revoke", "/admin/users/u-member@lab.test/tokens/pat-1/revoke"} {
		checkRedirect(t, "POST "+target+", signed out", b.post(target, nil), "/sign-in")
	}
}

// TestAccountTokens checks the account page's Tokens section: the user's
// tokens, in the API's order, each with its status, permissions, projects,
// expiry and last use, and Revoke for the active ones alone.
func TestAccountTokens(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop := api.addProject("shop", map[string][]string{memberEmail: {"owner"}})
	now := time.Now().UTC()
	ci := api.withPAT(memberEmail, fakePAT{
		name: "ci", permissions: []string{"servers.read", "workers.read"}, projectIDs: []string{shop.id, "gone-project"},
		expires: utcTime(2027, 3, 1, 0, 0), lastUsed: utcTime(2026, 12, 16, 9, 30), lastIP: "203.0.113.7",
	})
	api.withPAT(memberEmail, fakePAT{name: "old", permissions: []string{"servers.read"}, projectIDs: []string{shop.id}, expires: now.Add(-time.Hour)})
	api.withPAT(memberEmail, fakePAT{
		name: "<b>leaked</b>", permissions: []string{"servers.read"}, projectIDs: []string{shop.id}, expires: utcTime(2027, 3, 1, 0, 0),
		revoked: now.Add(-time.Hour), reason: "revoked_by_admin", revokedBy: adminEmail,
	})
	api.withPAT(adminEmail, fakePAT{name: "admins", permissions: []string{"users.read"}, expires: utcTime(2027, 3, 1, 0, 0)})
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)

	rec := b.get("/account")
	checkPage(t, "GET /account", rec, http.StatusOK, "Personal access tokens")
	checkHTML(t, "GET /account", rec, `<section id="tokens"`, `<a href="/account/tokens/new" class="btn btn-primary">Create token</a>`,
		`href="/docs/current/account/tokens"`)
	_, section, _ := strings.Cut(rec.Body.String(), `<section id="tokens"`)
	if strings.Contains(section, "admins") {
		t.Error("GET /account: the admin's token, want only the member's")
	}
	rows := rowsIn(section)
	want := [][]string{
		{
			"<bdi>ci</bdi>", "Active", "2 permissions", "<li class=\"font-mono text-code-02 wrap-anywhere\">servers.read</li>",
			// A project that the user no longer sees shows its ID.
			"shop, gone-project", `<time datetime="2027-03-01T00:00:00Z">`, `<time datetime="2026-12-16T09:30:00Z">`, "203.0.113.7",
			`href="/account/tokens/` + ci.id + `/revoke"`, `Revoke<span class="sr-only"> the token ci</span>`,
		},
		{"<bdi>old</bdi>", `class="text-muted"`, "Expired", "1 permission", ">shop<", "Never"},
		{html.EscapeString("<b>leaked</b>"), `class="text-muted"`, "Revoked by an admin"},
	}
	if len(rows) != len(want) {
		t.Fatalf("GET /account: %d tokens, want the member's %d", len(rows), len(want))
	}
	for i, snippets := range want {
		for _, s := range snippets {
			if !strings.Contains(rows[i], s) {
				t.Errorf("GET /account: token %d doesn't contain %s", i+1, s)
			}
		}
		if active := i == 0; strings.Contains(rows[i], "Revoke<") != active {
			t.Errorf("GET /account: token %d has Revoke %t, want %t", i+1, !active, active)
		}
	}

	// No tokens: the section says so.
	empty := newFakeAPI().withAdmin()
	eb := newBrowser(t, Config{}, empty, nil)
	eb.cookies[sessionCookie] = empty.signIn(adminEmail)
	checkPage(t, "GET /account without tokens", eb.get("/account"), http.StatusOK, "You have no tokens.")
	if n := len(empty.callsTo("/projects")); n != 0 {
		t.Errorf("GET /account without tokens limited to projects: %d calls of /projects, want none", n)
	}
}

// TestNewTokenForm checks Create token's form: the projects first, then the
// presets, and only the project permissions that the user holds in every
// checked project, which Show their permissions offers again, as a GET.
func TestNewTokenForm(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop := api.addProject("shop", map[string][]string{memberEmail: {"maintainer"}})
	api.addProject("other", nil)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)

	// The member sees shop alone, which is checked, with its permissions.
	rec := b.get("/account/tokens/new")
	checkPage(t, "GET /account/tokens/new", rec, http.StatusOK, "Create token")
	checkHTML(t, "GET /account/tokens/new", rec,
		`<form method="post" action="/account/tokens/new"`,
		`<input id="token-name" name="name" type="text" value="" class="field" autocomplete="off" required`,
		`<option value="90" selected>90 days</option>`, `<option value="date">On a date</option>`,
		`id="token-expires-on" name="expires_on" type="date"`,
		`value="`+shop.id+`" type="checkbox" class="peer checkbox" checked`, `<bdi class="wrap-anywhere">shop</bdi>`,
		`<button type="submit" formmethod="get" formaction="/account/tokens/new" formnovalidate`,
		// The preset says what it holds, and the checked ones are the
		// default.
		`value="provisioning"`, "Preset: provisioning", "join_tokens.manage, playbook_runs.execute",
		`value="custom" type="radio" class="peer radio" checked`,
		// The maintainer's permissions in shop, by group.
		`value="playbook_runs.execute"`, `value="git_bindings.manage"`)
	for _, absent := range []string{`value="servers.create"`, `value="users.read"`, `value="projects.create"`, ">other<"} {
		if strings.Contains(rec.Body.String(), absent) {
			t.Errorf("GET /account/tokens/new: the form has %s, which the member doesn't hold in shop, or see", absent)
		}
	}

	// Two projects: none checked offers no permission; one offers its
	// own; both offer what the member holds in each of them. The query
	// keeps the form's other values.
	docs := api.addProject("docs", map[string][]string{memberEmail: {"viewer"}})
	api.project(shop.id).roles[memberEmail] = []string{"owner"}
	rec = b.get("/account/tokens/new")
	checkPage(t, "GET with two projects", rec, http.StatusOK)
	checkHTML(t, "GET with two projects", rec, "Check the token's projects, then choose Show their permissions.")
	if strings.Contains(rec.Body.String(), `name="permissions"`) {
		t.Error("GET with two projects, none checked: permissions, want none")
	}
	rec = b.get("/account/tokens/new?name=ci&project_ids=" + shop.id)
	checkHTML(t, "GET with shop checked", rec, `value="servers.create"`, `name="name" type="text" value="ci"`)
	rec = b.get("/account/tokens/new?project_ids=" + shop.id + "&project_ids=" + docs.id + "&permissions=project.read")
	checkHTML(t, "GET with both checked", rec, `value="project.read" type="checkbox" class="peer checkbox" checked`, `value="members.read"`)
	if strings.Contains(rec.Body.String(), `value="servers.create"`) {
		t.Error("GET with both checked: servers.create, which the member doesn't hold in docs")
	}

	// An admin holds every project permission, and never a platform one
	// for a token; no call of /me/permissions per project.
	ab := newBrowser(t, Config{}, api, nil)
	ab.cookies[sessionCookie] = api.signIn(adminEmail)
	n := len(api.callsTo("/me/permissions"))
	rec = ab.get("/account/tokens/new?project_ids=" + shop.id)
	checkHTML(t, "GET /account/tokens/new as the admin", rec, `value="servers.create"`, ">other<")
	for _, absent := range []string{`value="users.read"`, `value="projects.create"`} {
		if strings.Contains(rec.Body.String(), absent) {
			t.Errorf("GET /account/tokens/new as the admin: %s, a platform permission", absent)
		}
	}
	if got := len(api.callsTo("/me/permissions")) - n; got != 1 {
		t.Errorf("GET /account/tokens/new as the admin: %d calls of /me/permissions, want the viewer's 1", got)
	}
}

// TestCreateToken checks Create token's post: the API's body, the token
// shown once from a sealed cookie, never in a URL, and the form's errors.
func TestCreateToken(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop := api.addProject("shop", map[string][]string{memberEmail: {"owner"}})
	b := newBrowser(t, Config{PublicURL: "https://lab.example.com"}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)

	// The preset, limited to shop, for 90 days.
	before := time.Now()
	rec := b.postValues("/account/tokens/new", url.Values{
		"name": {"ci"}, "expires": {"90"}, "preset": {"provisioning"}, "permissions": {"project.read"}, "project_ids": {shop.id},
	})
	checkRedirect(t, "POST /account/tokens/new", rec, "/account#tokens")
	body := lastPATBody(t, api)
	if got := strings.Join(body.Permissions, " "); got != "join_tokens.manage playbook_runs.execute playbook_runs.read servers.create servers.read servers.update ssh_keys.read workers.read" {
		t.Errorf("POST /account/tokens/new: permissions %q, want the preset's, without the checked ones", got)
	}
	if got := strings.Join(body.ProjectIDs, " "); got != shop.id {
		t.Errorf("POST /account/tokens/new: project_ids %q, want shop's", got)
	}
	if d := body.ExpiresAt.Sub(before); d < 90*24*time.Hour-time.Minute || d > 90*24*time.Hour+time.Minute {
		t.Errorf("POST /account/tokens/new: expires_at %v, want 90 days from now", body.ExpiresAt)
	}
	token := api.pats[len(api.pats)-1].token
	cookie := b.cookies[newPATCookie]
	if cookie == "" || strings.Contains(cookie, token) || strings.Contains(rec.Header().Get("Location"), "mlp_") {
		t.Fatalf("POST /account/tokens/new: cookie %q, Location %q; want the token sealed in the cookie only", cookie, rec.Header().Get("Location"))
	}
	if sc := rec.Header().Get("Set-Cookie"); !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "Max-Age=60") {
		t.Errorf("POST /account/tokens/new: Set-Cookie %q, want HttpOnly, for a minute", sc)
	}

	// The account page shows it once, with a copy button and how to use
	// it, and deletes the cookie.
	rec = b.get("/account")
	checkPage(t, "GET /account after creating", rec, http.StatusOK, "Token created.", "no page shows it again")
	checkHTML(t, "GET /account after creating", rec, `<dd id="new-pat" class="font-mono text-code-02 break-all">`+token+`</dd>`,
		`<copy-button`, "export MYLAB_URL=https://lab.example.com MYLAB_TOKEN=&lt;the token&gt;",
		"labctl login https://lab.example.com --token-file -")
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET /account after creating: Cache-Control %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if _, ok := b.cookies[newPATCookie]; ok {
		t.Error("GET /account after creating: the cookie stays, want it deleted")
	}
	if strings.Contains(b.get("/account").Body.String(), token) {
		t.Error("GET /account again: the token, want it shown once")
	}

	// Another user's browser, or a cookie that this process didn't seal,
	// shows nothing.
	ab := newBrowser(t, Config{}, api, nil)
	ab.cookies[sessionCookie] = api.signIn(adminEmail)
	ab.cookies[newPATCookie] = cookie
	if strings.Contains(ab.get("/account").Body.String(), "Token created.") {
		t.Error("GET /account as another user with the member's cookie: a token, want none")
	}
	b.cookies[newPATCookie] = "forged"
	if strings.Contains(b.get("/account").Body.String(), "Token created.") {
		t.Error("GET /account with a forged cookie: a token, want none")
	}

	// On a date, with the checked permissions: the day at 00:00 UTC.
	day := time.Now().UTC().AddDate(0, 2, 0).Format(time.DateOnly)
	checkRedirect(t, "POST on a date", b.postValues("/account/tokens/new", url.Values{
		"name": {"reader"}, "expires": {"date"}, "expires_on": {day}, "preset": {"custom"},
		"permissions": {"servers.read", "stacks.read"}, "project_ids": {shop.id},
	}), "/account#tokens")
	body = lastPATBody(t, api)
	if strings.Join(body.ProjectIDs, " ") != shop.id || strings.Join(body.Permissions, " ") != "servers.read stacks.read" ||
		body.ExpiresAt.Format(time.RFC3339) != day+"T00:00:00Z" {
		t.Errorf("POST on a date: %+v, want shop, the checked permissions, and %s at 00:00 UTC", body, day)
	}
}

// TestCreateTokenFails checks what Create token's form says when what was
// posted can't be sent, and when the API refuses it.
func TestCreateTokenFails(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop := api.addProject("shop", map[string][]string{memberEmail: {"maintainer"}})
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	base := func(changes url.Values) url.Values {
		v := url.Values{"name": {"ci"}, "expires": {"30"}, "preset": {"custom"}, "permissions": {"project.read"}, "project_ids": {shop.id}}
		for k, vals := range changes {
			v[k] = vals
		}
		return v
	}

	// What the form checks itself, without calling the API.
	for _, tc := range []struct {
		name    string
		changes url.Values
		want    string
	}{
		{"no permission", url.Values{"permissions": nil}, "Check at least one permission, or choose a preset."},
		{"no project", url.Values{"project_ids": nil}, "Check at least one project: a token works only in its projects."},
		{"a bad date", url.Values{"expires": {"date"}, "expires_on": {"soon"}}, "Expiry date must be a date"},
		{"an unknown expiry", url.Values{"expires": {"forever"}}, "Choose when the token expires."},
		{"an unknown preset", url.Values{"preset": {"everything"}}, "Choose a preset, or the permissions checked below."},
	} {
		n := postTokenCalls(api)
		rec := b.postValues("/account/tokens/new", base(tc.changes))
		checkPage(t, "POST "+tc.name, rec, http.StatusUnprocessableEntity, "Token not created.", tc.want)
		if postTokenCalls(api) != n {
			t.Errorf("POST %s: a call of the API, want none", tc.name)
		}
		// The form keeps what was posted.
		checkHTML(t, "POST "+tc.name, rec, `name="name" type="text" value="ci"`)
	}

	// What the API refuses.
	api.withPAT(memberEmail, fakePAT{name: "taken", permissions: []string{"project.read"}, expires: time.Now().Add(48 * time.Hour)})
	for _, tc := range []struct {
		name    string
		changes url.Values
		status  int
		want    string
	}{
		{"a taken name", url.Values{"name": {"taken"}}, http.StatusConflict, "One of your active tokens has this name"},
		{"a permission not held", url.Values{"permissions": {"project.read", "servers.create"}}, http.StatusUnprocessableEntity,
			"You don&#39;t hold these permissions in each of the token&#39;s projects now: servers.create."},
		{"a platform permission", url.Values{"permissions": {"project.read", "users.read"}}, http.StatusUnprocessableEntity,
			"A token holds project permissions alone, and these aren&#39;t: users.read."},
		{"a preset not held", url.Values{"preset": {"provisioning"}}, http.StatusUnprocessableEntity, "join_tokens.manage"},
		{"a project not seen", url.Values{"project_ids": {"other"}}, http.StatusUnprocessableEntity,
			"you don&#39;t see some of the checked ones any more"},
		{"a date too far", url.Values{"expires": {"date"}, "expires_on": {"2099-01-01"}}, http.StatusUnprocessableEntity,
			"Expiry date must be 1 to 366 days from now."},
		{"a server error", url.Values{"name": {brokenName}}, http.StatusInternalServerError, `name="name" type="text"`},
	} {
		rec := b.postValues("/account/tokens/new", base(tc.changes))
		checkPage(t, "POST "+tc.name, rec, tc.status)
		checkHTML(t, "POST "+tc.name, rec, tc.want)
	}
	_ = shop

	// The 51st active token.
	for i := range fakePATLimit - 1 {
		api.withPAT(memberEmail, fakePAT{name: "t" + string(rune('a'+i%26)) + string(rune('a'+i/26)), permissions: []string{"project.read"},
			expires: time.Now().Add(48 * time.Hour)})
	}
	checkPage(t, "POST a 51st token", b.postValues("/account/tokens/new", base(url.Values{"name": {"one-more"}})),
		http.StatusUnprocessableEntity, "You have 50 active tokens, the most that a user may have: revoke one first.")
}

// TestRevokeMyToken checks Revoke's page and post for the user's own
// token.
func TestRevokeMyToken(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop := api.addProject("shop", map[string][]string{memberEmail: {"owner"}})
	ci := api.withPAT(memberEmail, fakePAT{
		name: "ci", permissions: []string{"servers.read", "workers.read"}, projectIDs: []string{shop.id},
		expires: utcTime(2027, 3, 1, 0, 0),
	})
	old := api.withPAT(memberEmail, fakePAT{name: "old", permissions: []string{"servers.read"}, projectIDs: []string{shop.id}, expires: time.Now().Add(-time.Hour)})
	admins := api.withPAT(adminEmail, fakePAT{name: "admins", permissions: []string{"users.read"}, expires: utcTime(2027, 3, 1, 0, 0)})
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)

	rec := b.get("/account/tokens/" + ci.id + "/revoke")
	checkPage(t, "GET the revoke form", rec, http.StatusOK, "Revoke token", "servers.read, workers.read", "shop",
		"2027-03-01 00:00 UTC", "Never")
	checkHTML(t, "GET the revoke form", rec, "It can't be undone", `<form method="post" action="/account/tokens/`+ci.id+`/revoke"`,
		`<a href="/account#tokens" class="btn btn-secondary">Cancel</a>`)

	// Another user's token is a 404, and an ended one goes back with a
	// notice.
	checkPage(t, "GET the admin's token's revoke form", b.get("/account/tokens/"+admins.id+"/revoke"), http.StatusNotFound)
	checkRedirect(t, "GET an expired token's revoke form", b.get("/account/tokens/"+old.id+"/revoke"), "/account#tokens")
	checkPage(t, "GET /account after it", b.get("/account"), http.StatusOK, "That token has ended already.")

	checkRedirect(t, "POST the revoke form", b.post("/account/tokens/"+ci.id+"/revoke", nil), "/account#tokens")
	if p := api.pat(ci.id); p.reason != "revoked_by_user" {
		t.Errorf("POST the revoke form: the token's reason %q, want revoked_by_user", p.reason)
	}
	checkPage(t, "GET /account after revoking", b.get("/account"), http.StatusOK, "Token revoked.")
	checkRedirect(t, "POST the revoke form again", b.post("/account/tokens/"+ci.id+"/revoke", nil), "/account#tokens")
	checkPage(t, "GET /account after revoking again", b.get("/account"), http.StatusOK, "That token has ended already.")
}

// TestUserTokens checks the Tokens section of a user's page, and Revoke's
// page and post there: users.read lists them, and users.manage, under the
// escalation rule, revokes them.
func TestUserTokens(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	api.addRole("user-reader", "platform", []string{"users.read"})
	api.addRole("user-manager", "platform", []string{"users.read", "users.manage"})
	api.users["reader@lab.test"] = fakeUser{displayName: "Rea Reader", platformRoles: []string{"user-reader"}}
	api.users["manager@lab.test"] = fakeUser{displayName: "Man Manager", platformRoles: []string{"user-manager"}}
	ci := api.withPAT(memberEmail, fakePAT{name: "ci", permissions: []string{"servers.read"}, expires: utcTime(2027, 3, 1, 0, 0)})
	adminTok := api.withPAT(adminEmail, fakePAT{name: "admins", permissions: []string{"users.read"}, expires: utcTime(2027, 3, 1, 0, 0)})
	memberPage := "/admin/users/" + fakeUserID(memberEmail)
	revokePath := memberPage + "/tokens/" + ci.id + "/revoke"

	browserOf := func(email string) *browser {
		b := newBrowser(t, Config{}, api, nil)
		b.cookies[sessionCookie] = api.signIn(email)
		return b
	}

	// A reader sees the tokens, without Revoke.
	reader := browserOf("reader@lab.test")
	rec := reader.get(memberPage)
	checkPage(t, "GET the member's page as a reader", rec, http.StatusOK, "Personal access tokens")
	checkHTML(t, "GET the member's page as a reader", rec, "<bdi>ci</bdi>")
	if strings.Contains(rec.Body.String(), revokePath) {
		t.Error("GET the member's page as a reader: Revoke, want none without users.manage")
	}
	checkPage(t, "POST revoke as a reader", reader.post(revokePath, nil), http.StatusForbidden, "users.manage")
	for _, c := range api.callsTo("/users/" + fakeUserID(memberEmail) + "/tokens/" + ci.id) {
		if c.method == http.MethodDelete {
			t.Error("POST revoke as a reader: a DELETE of the token, want none without users.manage")
		}
	}

	// A manager revokes the member's, and not the admin's: the escalation
	// rule.
	manager := browserOf("manager@lab.test")
	checkHTML(t, "GET the member's page as a manager", manager.get(memberPage), `href="`+revokePath+`"`)
	rec = manager.get("/admin/users/" + fakeUserID(adminEmail))
	if strings.Contains(rec.Body.String(), "/tokens/"+adminTok.id+"/revoke") {
		t.Error("GET the admin's page as a manager: Revoke, want none under the escalation rule")
	}
	checkPage(t, "GET the admin's token's revoke form as a manager",
		manager.get("/admin/users/"+fakeUserID(adminEmail)+"/tokens/"+adminTok.id+"/revoke"), http.StatusForbidden)

	rec = manager.get(revokePath)
	checkPage(t, "GET the revoke form as a manager", rec, http.StatusOK, "Revoke token", "Mo Member", "servers.read")
	checkHTML(t, "GET the revoke form as a manager", rec, `<a href="`+memberPage+`#tokens" class="btn btn-secondary">Cancel</a>`)
	checkPage(t, "GET an unknown token's revoke form", manager.get(memberPage+"/tokens/pat-0/revoke"), http.StatusNotFound)

	checkRedirect(t, "POST revoke as a manager", manager.post(revokePath, nil), memberPage+"#tokens")
	if p := api.pat(ci.id); p.reason != "revoked_by_admin" || p.revokedBy != "manager@lab.test" {
		t.Errorf("POST revoke as a manager: reason %q by %q, want revoked_by_admin by the manager", p.reason, p.revokedBy)
	}
	rec = manager.get(memberPage)
	checkPage(t, "GET the member's page after it", rec, http.StatusOK, "Token revoked.", "Revoked by an admin")
	if strings.Contains(rec.Body.String(), revokePath) {
		t.Error("GET the member's page after revoking: Revoke, want none for a revoked token")
	}
}
