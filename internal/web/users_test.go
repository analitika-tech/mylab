package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The platform roles of the users' tests: userReaderRole allows seeing the
// users, and userManagerRole changing them too.
const (
	userReaderRole  = "user-reader"
	userManagerRole = "user-manager"
)

// usersPlatformRoles are the platform roles of the users' tests, in the
// order that they were created, which a user's form offers.
var usersPlatformRoles = []string{"admin", "project-creator", userReaderRole, userManagerRole}

// usersNavCurrent is the HTML of the Users link of the side navigation,
// while it's current.
const usersNavCurrent = `<a href="/admin/users" class="sidenav-link" aria-current="page">`

// withUsersLab adds the users of the members' tests to api, which has the
// fake's admin and member, with the platform roles userReaderRole, which
// Mia holds, and userManagerRole, which Olive holds. Mo owns Genomics too,
// which Mia and Olive don't see. It returns Lab and Genomics.
func withUsersLab(api *fakeAPI) (lab, genomics *fakeProject) {
	lab = withMembersLab(api)
	api.addRole(userReaderRole, "platform", []string{"users.read"})
	api.addRole(userManagerRole, "platform", []string{"users.read", "users.manage"})
	setPlatformRolesOf(api, managerEmail, userReaderRole)
	setPlatformRolesOf(api, ownerEmail, userManagerRole)
	return lab, api.addProject("Genomics", map[string][]string{memberEmail: {"owner"}})
}

// setPlatformRolesOf makes the platform roles named names the only ones
// that api's user with email holds.
func setPlatformRolesOf(api *fakeAPI, email string, names ...string) {
	api.mu.Lock()
	defer api.mu.Unlock()
	api.users[email] = api.users[email].withRoleNames(names)
}

// userOf returns api's user with email.
func userOf(api *fakeAPI, email string) fakeUser {
	api.mu.Lock()
	defer api.mu.Unlock()
	return api.users[email]
}

// userURL returns the path of the page of the user with email, and
// userCall that of the user in the API.
func userURL(email string) string  { return usersPath + "/" + fakeUserID(email) }
func userCall(email string) string { return "/users/" + fakeUserID(email) }

// userSwitch returns the HTML of the list of users' status switch, with the
// link labeled current current.
func userSwitch(current string) string {
	return switchHTML(current, [][2]string{
		{"All", "/admin/users"}, {"Active", "/admin/users?status=active"},
		{"Disabled", "/admin/users?status=disabled"}, {"Removed", "/admin/users?status=removed"},
	})
}

// userChanges counts the UI's calls that change the user with email.
func userChanges(api *fakeAPI, email string) int {
	call := userCall(email)
	return len(callsOf(api, http.MethodPatch, call)) + len(callsOf(api, http.MethodDelete, call)) +
		len(callsOf(api, http.MethodPut, call+"/platform-roles")) + len(callsOf(api, http.MethodDelete, call+"/sessions"))
}

// userCalls counts the UI's calls of user administration: to /users, and
// below it.
func userCalls(api *fakeAPI) int {
	api.mu.Lock()
	defer api.mu.Unlock()
	n := 0
	for _, c := range api.calls {
		if c.path == apiPath+"/users" || strings.HasPrefix(c.path, apiPath+"/users/") {
			n++
		}
	}
	return n
}

// checkNoUserForms checks that rec's page has none of the forms that change
// the user with email, nor the link to the form that removes them.
func checkNoUserForms(t *testing.T, name string, rec *httptest.ResponseRecorder, email string) {
	t.Helper()
	for _, html := range []string{`<form method="post" action="` + userURL(email), `href="` + userURL(email) + `/remove"`} {
		if strings.Contains(rec.Body.String(), html) {
			t.Errorf("%s: the page contains %s, want no way to change the user", name, html)
		}
	}
}

func TestUsersSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	b := newBrowser(t, Config{}, api, nil)
	page := userURL(memberEmail)
	for _, target := range []string{usersPath, usersPath + "?status=active", page, page + "/remove"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for _, target := range []string{page, page + "/platform-roles", page + "/sessions/revoke", page + "/remove"} {
		checkRedirect(t, "POST "+target+", signed out", b.postValues(target, url.Values{"status": {userDisabled}, "confirm": {memberEmail}}), "/sign-in")
	}
	if n := userCalls(api); n > 0 {
		t.Errorf("the requests of a browser that's signed out: %d calls of user administration, want none", n)
	}
}

func TestUserList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	link := func(email, name string) string {
		return `<a href="` + userURL(email) + `" class="link">` + name + `</a> `
	}
	ada := listedMember{link(adminEmail, adminName) + youTag, adminEmail, []string{"admin"}, "text-success", "Active"}
	dee := listedMember{link(disabledEmail, disabledEmail), disabledEmail, nil, "text-warning", "Disabled"}
	mo := listedMember{link(memberEmail, memberName), memberEmail, nil, "text-success", "Active"}
	mia := listedMember{link(managerEmail, managerName), managerEmail, []string{userReaderRole}, "text-success", "Active"}
	olive := listedMember{link(ownerEmail, ownerName), ownerEmail, []string{userManagerRole}, "text-success", "Active"}
	rex := listedMember{link(removedEmail, removedName), removedEmail, nil, "text-muted", "Removed"}

	// An admin sees every user, removed ones included, in the API's order,
	// that of their IDs, which the page reads over its pages: each with
	// their platform roles, or "—", and a link to their page; and the
	// switch of the statuses, with All current.
	n := len(callsOf(api, http.MethodGet, "/users"))
	rec := admin.get(usersPath)
	checkPage(t, "GET /admin/users", rec, http.StatusOK,
		"Everyone who has an account, removed users included, with their platform roles. Choose a user to see their roles in projects, or to change or remove them.")
	checkHTML(t, "GET /admin/users", rec,
		`<title>Users · mylab</title>`, `<h1 class="text-heading-04">Users</h1>`, inviteUserLink, adminNavTitle, usersNavCurrent,
		userSwitch("All"), `<th scope="col" class="min-w-48">Name</th>`, `<th scope="col">Platform roles</th>`)
	if q := queriesOf(api, "/users", n); len(q) != 3 || slices.ContainsFunc(q, func(q string) bool { return strings.Contains(q, "status") }) {
		t.Errorf("GET /admin/users: the queries %q, want 3, for its 6 users, 2 a page, without a status", q)
	}
	checkMemberRows(t, "GET /admin/users", rec, []listedMember{ada, dee, mo, mia, olive, rex})

	// The switch shows the users of a status, and the API filters them.
	for _, tc := range []struct {
		status, label string
		want          []listedMember
	}{
		{userActive, "Active", []listedMember{ada, mo, mia, olive}},
		{userDisabled, "Disabled", []listedMember{dee}},
		{userRemoved, "Removed", []listedMember{rex}},
	} {
		target := usersPath + "?status=" + tc.status
		n := len(callsOf(api, http.MethodGet, "/users"))
		rec := admin.get(target)
		checkPage(t, "GET "+target, rec, http.StatusOK)
		checkHTML(t, "GET "+target, rec, userSwitch(tc.label), usersNavCurrent, `<input type="hidden" name="next" value="`+target+`">`)
		if q := queriesOf(api, "/users", n); len(q) == 0 || !strings.HasPrefix(q[0], "status="+tc.status+"&") {
			t.Errorf("GET %s: the queries %q, want the status %s", target, q, tc.status)
		}
		checkMemberRows(t, "GET "+target, rec, tc.want)
	}

	// Any other status is every user's.
	rec = admin.get(usersPath + "?status=bogus")
	checkHTML(t, "GET /admin/users?status=bogus", rec, userSwitch("All"))
	checkMemberRows(t, "GET /admin/users?status=bogus", rec, []listedMember{ada, dee, mo, mia, olive, rex})

	// An empty list says so, for its status: the viewer is active, so only
	// the lists of disabled and removed users can be empty.
	none := signedInAs(t, newFakeAPI().withAdmin(), adminEmail)
	for target, text := range map[string]string{
		usersPath + "?status=disabled": "No users are disabled.",
		usersPath + "?status=removed":  "No users have been removed.",
	} {
		rec := none.get(target)
		checkPage(t, "GET "+target+", without such users", rec, http.StatusOK, text)
		if strings.Contains(rec.Body.String(), "<table") {
			t.Errorf("GET %s, without such users: a table, want none", target)
		}
	}

	// Mia, who may see the users, but neither change nor invite them, sees
	// the list without Invite user, and the side navigation's Users, but
	// not Invites or Roles.
	rec = signedInAs(t, api, managerEmail).get(usersPath)
	checkPage(t, "GET /admin/users, as Mia", rec, http.StatusOK)
	checkHTML(t, "GET /admin/users, as Mia", rec,
		`<p class="text-muted">Everyone who has an account, removed users included, with their platform roles. Choose a user to see their roles in projects.</p>`,
		adminNavTitle, usersNavCurrent, `<td class="wrap-anywhere">`+link(managerEmail, managerName)+youTag+`</td>`)
	for _, html := range []string{inviteUserLink, `href="/admin/invites"`, `href="/admin/roles"`} {
		if strings.Contains(rec.Body.String(), html) {
			t.Errorf("GET /admin/users, as Mia: the page contains %s, want none", html)
		}
	}

	// A member may not: the page says what it takes, and their side
	// navigation has no Users. Nor may they see a user's page.
	member := signedInAs(t, api, memberEmail)
	n = userCalls(api)
	for _, target := range []string{usersPath, userURL(adminEmail)} {
		rec := member.get(target)
		checkPage(t, "GET "+target+", as a member", rec, http.StatusForbidden, "Not allowed", usersNotAllowed)
		if strings.Contains(rec.Body.String(), `href="/admin/users"`) {
			t.Errorf("GET %s, as a member: Users in the side navigation, want it only for those who may see the users", target)
		}
	}
	if n := userCalls(api) - n; n > 0 {
		t.Errorf("GET the users' pages, as a member: %d calls of user administration, want none", n)
	}
	checkHTML(t, "GET /, as an admin", admin.get("/"), `<a href="/admin/users" class="sidenav-link">`)

	// The API fails: the page says so.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/users"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET /admin/users, failing", fails.get(usersPath), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestUserPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, genomics := withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := userURL(memberEmail)

	// An admin sees what the user is, and the projects in which they hold
	// roles, each a link, with those roles; then the forms that change the
	// user, which check their platform roles, among the platform roles.
	rec := admin.get(page)
	checkPage(t, "GET a user", rec, http.StatusOK,
		"The projects in which the user holds roles.",
		"What the user may do on the platform, besides their roles in projects, is what these roles allow. Changes apply from their next request.",
		"Signing the user out ends every session of theirs, in each browser and client. They can still sign in again.",
		"Disabling the user signs them out everywhere, and keeps them from signing in until they're enabled again. Their roles stay.",
		removeUserIntro)
	checkHTML(t, "GET a user", rec,
		`<title>Mo Member · mylab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">Mo Member</h1>`,
		`<p class="max-w-2xl text-muted wrap-anywhere">member@lab.test</p>`,
		`<dt class="label">Email</dt><dd class="text-body-compact-01 wrap-anywhere">member@lab.test</dd>`,
		`</svg> Active</span></dd>`,
		`<dt class="label">Platform roles</dt><dd class="text-body-compact-01">—</dd>`,
		`<dt class="label">Signs in with</dt><dd class="text-body-compact-01">Sign-in link</dd>`,
		`<dt class="label">Created (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<dt class="label">Last sign-in (UTC)</dt><dd class="font-mono text-code-02">—</dd>`,
		`<dt class="label">ID</dt><dd class="font-mono text-code-02 wrap-anywhere">u-member@lab.test</dd>`,
		`<tbody><tr><td class="wrap-anywhere"><a href="/projects/`+genomics.id+`" class="link">Genomics</a></td><td><span class="flex flex-wrap gap-1"><span class="tag">owner</span></span></td></tr>`+
			`<tr><td class="wrap-anywhere"><a href="/projects/`+lab.id+`" class="link">Lab</a></td><td><span class="flex flex-wrap gap-1"><span class="tag">maintainer</span><span class="tag">viewer</span></span></td></tr></tbody>`,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		displayNamePrefix+`Mo Member"`,
		`<form method="post" action="`+page+`/platform-roles" class="panel space-y-8 p-4">`,
		`<form method="post" action="`+page+`/sessions/revoke"><button type="submit" class="btn btn-danger-ghost">Sign out everywhere</button></form>`,
		`<form method="post" action="`+page+`"><input type="hidden" name="status" value="disabled"> <button type="submit" class="btn btn-danger-ghost">Disable user</button></form>`,
		`<a href="`+page+`/remove" class="btn btn-danger-ghost">Remove user</a>`,
		usersNavCurrent)
	checkRoleBoxes(t, api, "GET a user", rec, usersPlatformRoles, nil)

	// Their own page tells the viewer that they can't disable or remove
	// themselves, but they may sign themselves out everywhere.
	rec = admin.get(userURL(adminEmail))
	checkPage(t, "GET the admin's own page", rec, http.StatusOK,
		"This is you. You can't disable or remove yourself: another user who may change you can.",
		"What you may do on the platform, besides your roles in projects, is what these roles allow. Changes apply from your next request.",
		"Signing out everywhere ends every session of yours, this browser's included: you sign in again after it.",
		"The user holds no role in a project.")
	checkHTML(t, "GET the admin's own page", rec,
		`<title>Ada Admin · mylab</title>`, `<dt class="label">Signs in with</dt><dd class="text-body-compact-01">Password or sign-in link</dd>`,
		`<dt class="label">Last sign-in (UTC)</dt><dd class="font-mono text-code-02"><time datetime="`)
	checkRoleBoxes(t, api, "GET the admin's own page", rec, usersPlatformRoles, []string{"admin"})
	for _, html := range []string{`name="status"`, `href="` + userURL(adminEmail) + `/remove"`} {
		if strings.Contains(rec.Body.String(), html) {
			t.Errorf("GET the admin's own page: the page contains %s, want no way to disable or remove themselves", html)
		}
	}

	// A disabled user has Enable user, a primary button, in place of
	// Disable user, and no Sign out everywhere. A user without a display
	// name goes by their email.
	rec = admin.get(userURL(disabledEmail))
	checkPage(t, "GET a disabled user", rec, http.StatusOK,
		"Enabling the user lets them sign in again. Their roles are as they were, but the sign-in links that they had don't work any more.")
	checkHTML(t, "GET a disabled user", rec,
		`<title>dee@lab.test · mylab</title>`, `<h1 class="text-heading-04 wrap-anywhere">dee@lab.test</h1></div>`,
		`<form method="post" action="`+userURL(disabledEmail)+`"><input type="hidden" name="status" value="active"> <button type="submit" class="btn btn-primary">Enable user</button></form>`,
		displayNamePrefix+`"`)
	if strings.Contains(rec.Body.String(), "Sign out everywhere") {
		t.Error("GET a disabled user: Sign out everywhere, want it only for active users")
	}

	// A removed user's page says so, without forms, nor the call of the
	// roles that they take.
	roleCalls := len(callsOf(api, http.MethodGet, "/roles"))
	rec = admin.get(userURL(removedEmail))
	checkPage(t, "GET a removed user", rec, http.StatusOK, "The user was removed.",
		"A removed user can't sign in, and holds no roles. Their email address is free for a new invite, which makes a new user.")
	checkHTML(t, "GET a removed user", rec, `<div role="status" class="notice notice-info">`,
		`<dt class="label">Signs in with</dt><dd class="text-body-compact-01">—</dd>`)
	checkNoUserForms(t, "GET a removed user", rec, removedEmail)
	if n := len(callsOf(api, http.MethodGet, "/roles")) - roleCalls; n != 0 {
		t.Errorf("GET a removed user: %d calls of the roles, want none", n)
	}

	// Mia, who may see the users, but not change them, sees the page
	// without forms, and only the projects that she sees herself.
	rec = signedInAs(t, api, managerEmail).get(page)
	checkPage(t, "GET a user, as Mia", rec, http.StatusOK, "The projects in which the user holds roles, of those that you see.")
	checkHTML(t, "GET a user, as Mia", rec, `<a href="/projects/`+lab.id+`" class="link">Lab</a>`, usersNavCurrent)
	checkNoUserForms(t, "GET a user, as Mia", rec, memberEmail)
	if strings.Contains(rec.Body.String(), "Genomics") {
		t.Error("GET a user, as Mia: Genomics, which Mia doesn't see")
	}

	// Olive, who may change users, may change Mo, but not an admin: she
	// lacks some of admin's permissions, which the page says, without
	// forms.
	olive := signedInAs(t, api, ownerEmail)
	rec = olive.get(page)
	checkPage(t, "GET a user, as Olive", rec, http.StatusOK, "The projects in which the user holds roles, of those that you see.")
	checkRoleBoxes(t, api, "GET a user, as Olive", rec, usersPlatformRoles, nil)
	checkHTML(t, "GET a user, as Olive", rec, `<a href="`+page+`/remove" class="btn btn-danger-ghost">Remove user</a>`)
	rec = olive.get(userURL(adminEmail))
	checkPage(t, "GET an admin, as Olive", rec, http.StatusOK, "You can't change this user.",
		"Changing a user requires every permission of their platform roles, and you lack some of those of the role admin.",
		"The user holds no role in a project that you see.")
	checkHTML(t, "GET an admin, as Olive", rec, `<div role="status" class="notice notice-info">`)
	checkNoUserForms(t, "GET an admin, as Olive", rec, adminEmail)
	setPlatformRolesOf(api, memberEmail, "admin", "project-creator")
	checkPage(t, "GET an admin and project-creator, as Olive", olive.get(page), http.StatusOK,
		"Changing a user requires every permission of their platform roles, and you lack some of those of the roles admin and project-creator.")
	setPlatformRolesOf(api, memberEmail)

	// A user who doesn't exist has no page, and the API's failure, to read
	// the user or the roles, is the error page.
	checkPage(t, "GET a user who doesn't exist", admin.get(userURL("nobody@lab.test")), http.StatusNotFound, "Page not found", "The user doesn't exist.")
	for _, path := range []string{userCall(memberEmail), "/roles"} {
		fails := newBrowser(t, Config{}, failing(api, http.MethodGet, path), nil)
		fails.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "GET a user when "+path+" fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
	}
}

func TestUpdateUser(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := userURL(memberEmail)
	call := userCall(memberEmail)

	// A display name: the API gets it alone, and the user's page shows it,
	// and says that it's saved. A viewer may rename themselves too.
	checkRedirect(t, "POST a display name", admin.postValues(page, url.Values{"display_name": {"Mo Renamed"}}), page)
	if got, want := lastBodyOf(t, api, http.MethodPatch, call), map[string]string{"display_name": `"Mo Renamed"`}; !maps.Equal(got, want) {
		t.Errorf("POST a display name: the API got %v, want %v", got, want)
	}
	rec := admin.get(page)
	checkPage(t, "GET the user after it", rec, http.StatusOK, "Profile saved.")
	checkHTML(t, "GET the user after it", rec, `<h1 class="text-heading-04 wrap-anywhere">Mo Renamed</h1>`, displayNamePrefix+`Mo Renamed"`)
	checkRedirect(t, "POST the admin's own display name", admin.postValues(userURL(adminEmail), url.Values{"display_name": {"Ada Renamed"}}), userURL(adminEmail))
	if got := userOf(api, adminEmail).displayName; got != "Ada Renamed" {
		t.Errorf("POST the admin's own display name: it's %q", got)
	}

	// A name that the API refuses keeps what was typed, and says what's
	// wrong with it.
	for _, tc := range []struct{ name, value, err string }{
		{"an empty name", " ", "Display name is empty."},
		{"a name that's too long", strings.Repeat("n", 101), "Display name is longer than 100 characters."},
	} {
		name := "POST " + tc.name
		rec := admin.postValues(page, url.Values{"display_name": {tc.value}})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "Profile not saved.", "Fix the error below and try again.", tc.err)
		checkHTML(t, name, rec, displayNamePrefix+tc.value+`"`, `<p id="display-name-error" class="error">`)
	}
	if got := userOf(api, memberEmail).displayName; got != "Mo Renamed" {
		t.Errorf("the names that the API refused changed the user's to %q", got)
	}

	// Disabling a user ends their sessions, so that their browser goes to
	// sign in, and their page then has Enable user; enabling them lets them
	// sign in again.
	mo := signedInAs(t, api, memberEmail)
	checkRedirect(t, "POST disable", admin.postValues(page, url.Values{"status": {userDisabled}}), page)
	if got, want := lastBodyOf(t, api, http.MethodPatch, call), map[string]string{"status": `"disabled"`}; !maps.Equal(got, want) {
		t.Errorf("POST disable: the API got %v, want %v", got, want)
	}
	rec = admin.get(page)
	checkPage(t, "GET the user after it", rec, http.StatusOK, "User disabled.", "They're signed out everywhere, and can't sign in until they're enabled again.")
	checkHTML(t, "GET the user after it", rec, `<button type="submit" class="btn btn-primary">Enable user</button>`)
	checkRedirect(t, "GET / as the user after it", mo.get("/"), "/sign-in?next=%2F")
	checkRedirect(t, "POST enable", admin.postValues(page, url.Values{"status": {userActive}}), page)
	if got, want := lastBodyOf(t, api, http.MethodPatch, call), map[string]string{"status": `"active"`}; !maps.Equal(got, want) {
		t.Errorf("POST enable: the API got %v, want %v", got, want)
	}
	checkPage(t, "GET the user after it", admin.get(page), http.StatusOK, "User enabled.", "They can sign in again.")
	if got := userOf(api, memberEmail).state; got != "" {
		t.Errorf("POST enable: the user is %q, want active", got)
	}

	// The viewer's own page has no Disable user, but a post that disables
	// them anyway gets the API's refusal at the top of the page: that of
	// the last admin, and then, with another admin, that of their own
	// account.
	self := userURL(adminEmail)
	rec = admin.postValues(self, url.Values{"status": {userDisabled}})
	checkPage(t, "POST disable the last admin, themselves", rec, http.StatusConflict,
		"User not disabled.", "The change would leave no active admin: make another user an admin first.")
	checkHTML(t, "POST disable the last admin, themselves", rec, `<title>Ada Renamed · mylab</title>`, `<div role="alert" class="notice notice-error">`)
	setPlatformRolesOf(api, memberEmail, "admin")
	checkPage(t, "POST disable themselves", admin.postValues(self, url.Values{"status": {userDisabled}}), http.StatusConflict,
		"User not disabled.", "Users can't disable or remove themselves: another user who may change them can.")
	setPlatformRolesOf(api, memberEmail)

	// Olive may not change an admin: the API's refusal shows above the
	// notice that says why, on the page without forms.
	olive := signedInAs(t, api, ownerEmail)
	rec = olive.postValues(self, url.Values{"status": {userDisabled}})
	checkPage(t, "POST disable an admin, as Olive", rec, http.StatusForbidden, "User not disabled.",
		"Changing a user who holds the role admin requires every permission that it holds, and you lack some of them.",
		"You can't change this user.")
	checkNoUserForms(t, "POST disable an admin, as Olive", rec, adminEmail)
	checkPage(t, "GET / as the admin after it", admin.get("/"), http.StatusOK)

	// A removed user can't change: the API's refusal shows above the
	// notice that says so.
	rec = admin.postValues(userURL(removedEmail), url.Values{"display_name": {"Rex Again"}})
	checkPage(t, "POST a removed user's display name", rec, http.StatusConflict, "Profile not saved.", "The user was removed.",
		"A removed user can't sign in, and holds no roles.")
	checkNoUserForms(t, "POST a removed user's display name", rec, removedEmail)

	// Changing a user requires users.manage, which Mia lacks, and a user
	// who doesn't exist has no page.
	n := userChanges(api, memberEmail)
	checkPage(t, "POST a display name, as Mia", signedInAs(t, api, managerEmail).postValues(page, url.Values{"display_name": {"Mia's Mo"}}),
		http.StatusForbidden, "Not allowed", manageUsersNotAllowed)
	if userChanges(api, memberEmail) != n {
		t.Error("POST a display name, as Mia: a call to change the user, want none")
	}
	checkPage(t, "POST a user who doesn't exist", admin.postValues(userURL("nobody@lab.test"), url.Values{"status": {userDisabled}}),
		http.StatusNotFound, "Page not found", "The user doesn't exist.")

	// A change elsewhere that the API refuses the post for: a user who was
	// removed, or whose roles changed, gets a notice on the form; a user
	// who's gone, or a permission that the viewer lost, the error page;
	// and any other failure the API's notice on the form.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
		form   bool
	}{
		{"the user was removed", refusing(api, http.MethodPatch, call, http.StatusConflict, "user_removed", "the user was removed"),
			http.StatusConflict, []string{"Profile not saved.", "The user was removed."}, true},
		{"the user's roles changed", refusing(api, http.MethodPatch, call, http.StatusForbidden, "escalation_denied",
			"granting or revoking a role requires every permission that it holds, and the caller lacks some of those of admin"),
			http.StatusForbidden, []string{"Profile not saved.", "Granting or revoking a role requires every permission that it holds, and the caller lacks some of those of admin."}, true},
		{"the user is gone", refusing(api, http.MethodPatch, call, http.StatusNotFound, "user_not_found", "the user doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The user doesn't exist."}, false},
		{"the viewer lost users.manage", refusing(api, http.MethodPatch, call, http.StatusForbidden, "permission_denied", "the operation requires the permission users.manage"),
			http.StatusForbidden, []string{"Not allowed", "The operation requires the permission users.manage."}, false},
		{"the API fails", failing(api, http.MethodPatch, call), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}, true},
	} {
		name := "POST a display name when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.postValues(page, url.Values{"display_name": {"Mo Again"}})
		checkPage(t, name, rec, tc.status, tc.texts...)
		if form := strings.Contains(rec.Body.String(), displayNamePrefix+`Mo Again"`); form != tc.form {
			t.Errorf("%s: the form, with what was typed, shows: %t, want %t", name, form, tc.form)
		}
	}
	if got := userOf(api, memberEmail).displayName; got != "Mo Renamed" {
		t.Errorf("the posts that failed changed the user's name to %q", got)
	}
}

func TestSetUserRoles(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := userURL(memberEmail)
	target := page + "/platform-roles"
	call := userCall(memberEmail) + "/platform-roles"

	// The API gets the roles that the form checked, each once, and the
	// user's page says that they're saved. None takes every platform role
	// away.
	creator, reader := api.roleNamed("project-creator").id, api.roleNamed(userReaderRole).id
	checkRedirect(t, "POST platform roles", admin.postValues(target, url.Values{"role_ids": {reader, creator, reader}}), page)
	if got, want := lastBodyOf(t, api, http.MethodPut, call), map[string]string{"role_ids": `["` + reader + `","` + creator + `"]`}; !maps.Equal(got, want) {
		t.Errorf("POST platform roles: the API got %v, want %v", got, want)
	}
	rec := admin.get(page)
	checkPage(t, "GET the user after it", rec, http.StatusOK, "Platform roles saved.")
	checkRoleBoxes(t, api, "GET the user after it", rec, usersPlatformRoles, []string{"project-creator", userReaderRole})
	checkRedirect(t, "POST no platform roles", admin.postValues(target, url.Values{}), page)
	if got, want := lastBodyOf(t, api, http.MethodPut, call), map[string]string{"role_ids": `[]`}; !maps.Equal(got, want) {
		t.Errorf("POST no platform roles: the API got %v, want %v", got, want)
	}
	if names := userOf(api, memberEmail).roleNames(); len(names) > 0 {
		t.Errorf("POST no platform roles: the user holds %v", names)
	}

	// A form that the API refuses keeps what it checked, and says what's
	// wrong.
	ids := make([]string, maxPlatformRoles+1)
	for i := range ids {
		ids[i] = "role-x" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name    string
		values  url.Values
		status  int
		texts   []string
		checked []string
	}{
		{"more than 100 roles", url.Values{"role_ids": ids}, http.StatusUnprocessableEntity,
			[]string{"Platform roles not saved.", "Fix the error below and try again.", "Choose at most 100 roles."}, nil},
		{"a role that no longer exists", url.Values{"role_ids": {reader, "role-gone"}}, http.StatusNotFound,
			[]string{"Platform roles not saved.", "A role that you chose no longer exists. Choose from the roles below and try again."}, []string{userReaderRole}},
		{"a project role", rolesForm(api, "viewer"), http.StatusUnprocessableEntity,
			[]string{"Platform roles not saved.", "A role that you chose isn't a platform role. Choose from the roles below and try again."}, nil},
	} {
		name := "POST " + tc.name
		rec := admin.postValues(target, tc.values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkRoleBoxes(t, api, name, rec, usersPlatformRoles, tc.checked)
		checkHTML(t, name, rec, `<div role="alert" class="notice notice-error">`, `<form method="post" action="`+target+`" class="panel space-y-8 p-4">`)
	}
	checkHTML(t, "POST more than 100 roles", admin.postValues(target, url.Values{"role_ids": ids}),
		`<fieldset class="min-w-0" aria-describedby="roles-error">`, `<p id="roles-error" class="error flex items-start gap-2">`)

	// Olive may grant or revoke only the roles whose permissions she
	// holds: user-reader's, but not admin's or project-creator's.
	olive := signedInAs(t, api, ownerEmail)
	for _, tc := range []struct {
		name, message string
		roles         []string
	}{
		{"granting admin", "Granting or revoking the role admin requires every permission that it holds, and you lack some of them.", []string{"admin"}},
		{"granting admin and project-creator",
			"Granting or revoking the roles admin and project-creator requires every permission that they hold, and you lack some of them.",
			[]string{"admin", "project-creator"}},
	} {
		name := "POST platform roles, " + tc.name + " as Olive"
		rec := olive.postValues(target, rolesForm(api, tc.roles...))
		checkPage(t, name, rec, http.StatusForbidden, "Platform roles not saved.", tc.message)
		checkRoleBoxes(t, api, name, rec, usersPlatformRoles, tc.roles)
	}
	checkRedirect(t, "POST platform roles, granting user-reader as Olive", olive.postValues(target, rolesForm(api, userReaderRole)), page)
	if names := userOf(api, memberEmail).roleNames(); !slices.Equal(names, []string{userReaderRole}) {
		t.Errorf("POST platform roles, granting user-reader as Olive: the user holds %v", names)
	}

	// The last admin may not lose admin.
	self := userURL(adminEmail)
	rec = admin.postValues(self+"/platform-roles", rolesForm(api, userReaderRole))
	checkPage(t, "POST the last admin's platform roles, without admin", rec, http.StatusConflict,
		"Platform roles not saved.", "The change would leave no active admin: make another user an admin first.")
	checkRoleBoxes(t, api, "POST the last admin's platform roles, without admin", rec, usersPlatformRoles, []string{userReaderRole})

	// A viewer who changes their own roles goes back to their page, or
	// home, should the roles no longer let them see the users.
	checkRedirect(t, "POST the admin's own platform roles", admin.postValues(self+"/platform-roles", rolesForm(api, "admin", userReaderRole)), self)
	checkRedirect(t, "POST Olive's own platform roles, without user-manager", olive.postValues(userURL(ownerEmail)+"/platform-roles", url.Values{}), "/")
	checkPage(t, "GET / as Olive after it", olive.get("/"), http.StatusOK, "Platform roles saved.", "Your roles no longer let you see the users.")
	setPlatformRolesOf(api, ownerEmail, userManagerRole)

	// Setting platform roles requires users.manage, which Mia lacks.
	n := userChanges(api, memberEmail)
	checkPage(t, "POST platform roles, as Mia", signedInAs(t, api, managerEmail).postValues(target, rolesForm(api, userReaderRole)),
		http.StatusForbidden, "Not allowed", manageUsersNotAllowed)
	if userChanges(api, memberEmail) != n {
		t.Error("POST platform roles, as Mia: a call to change the user, want none")
	}

	// A change elsewhere that the API refuses the post for: a user who was
	// removed gets a notice on the form; a user who's gone the error page;
	// and any other failure the API's notice on the form.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the user was removed", refusing(api, http.MethodPut, call, http.StatusConflict, "user_removed", "the user was removed"),
			http.StatusConflict, []string{"Platform roles not saved.", "The user was removed."}},
		{"the user is gone", refusing(api, http.MethodPut, call, http.StatusNotFound, "user_not_found", "the user doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The user doesn't exist."}},
		{"the API fails", failing(api, http.MethodPut, call), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST platform roles when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.postValues(target, rolesForm(api, "project-creator"))
		checkPage(t, name, rec, tc.status, tc.texts...)
		if form := strings.Contains(rec.Body.String(), `<form method="post" action="`+target+`"`); form != (tc.status != http.StatusNotFound) {
			t.Errorf("%s: the form shows: %t", name, form)
		}
	}
	if names := userOf(api, memberEmail).roleNames(); !slices.Equal(names, []string{userReaderRole}) {
		t.Errorf("the posts that failed changed the user's platform roles to %v", names)
	}
}

func TestSignOutUser(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := userURL(memberEmail)
	target := page + "/sessions/revoke"

	// Signing a user out ends each of their sessions, so that their
	// browsers go to sign in; they stay active.
	mo, moToo := signedInAs(t, api, memberEmail), signedInAs(t, api, memberEmail)
	checkRedirect(t, "POST sign out", admin.post(target, nil), page)
	if n := len(callsOf(api, http.MethodDelete, userCall(memberEmail)+"/sessions")); n != 1 {
		t.Errorf("POST sign out: %d calls to revoke the user's sessions, want 1", n)
	}
	checkPage(t, "GET the user after it", admin.get(page), http.StatusOK, "User signed out everywhere.", "Every session of theirs has ended.")
	for _, b := range []*browser{mo, moToo} {
		checkRedirect(t, "GET / as the user after it", b.get("/"), "/sign-in?next=%2F")
	}
	if got := userOf(api, memberEmail).state; got != "" {
		t.Errorf("POST sign out: the user is %q, want active", got)
	}

	// Olive may not sign an admin out: the API's refusal shows above the
	// notice that says why.
	rec := signedInAs(t, api, ownerEmail).post(userURL(adminEmail)+"/sessions/revoke", nil)
	checkPage(t, "POST sign out an admin, as Olive", rec, http.StatusForbidden, "User not signed out.",
		"Changing a user who holds the role admin requires every permission that it holds, and you lack some of them.",
		"You can't change this user.")
	checkPage(t, "GET / as the admin after it", admin.get("/"), http.StatusOK)

	// Signing a user out requires users.manage, which Mia lacks, and a
	// user who doesn't exist has no sessions to end.
	n := userChanges(api, memberEmail)
	checkPage(t, "POST sign out, as Mia", signedInAs(t, api, managerEmail).post(target, nil), http.StatusForbidden, "Not allowed", manageUsersNotAllowed)
	if userChanges(api, memberEmail) != n {
		t.Error("POST sign out, as Mia: a call to revoke the user's sessions, want none")
	}
	checkPage(t, "POST sign out a user who doesn't exist", admin.post(userURL("nobody@lab.test")+"/sessions/revoke", nil),
		http.StatusNotFound, "Page not found", "The user doesn't exist.")

	// The API's failure is a notice on the user's page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, userCall(memberEmail)+"/sessions"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(target, nil)
	checkPage(t, "POST sign out when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST sign out when the API fails", rec, `<form method="post" action="`+target+`">`)

	// A viewer who signs themselves out everywhere goes to sign in, since
	// the session of their browser ended too.
	checkRedirect(t, "POST sign out themselves", admin.post(userURL(adminEmail)+"/sessions/revoke", nil), "/sign-in")
	if _, ok := admin.cookies[sessionCookie]; ok {
		t.Error("POST sign out themselves: the session's cookie stays, want it deleted")
	}
	checkPage(t, "GET /sign-in after it", admin.get("/sign-in"), http.StatusOK,
		"You're signed out everywhere.", "Every session of yours has ended, this browser's too.")
}

func TestRemoveUser(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withUsersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := userURL(managerEmail)
	target := page + "/remove"

	// The form shows whom it removes, with their roles, and asks for their
	// email address, typed in.
	rec := admin.get(target)
	checkPage(t, "GET remove", rec, http.StatusOK, removeUserIntro)
	checkHTML(t, "GET remove", rec,
		`<title>Remove user · mylab</title>`,
		`<h1 class="text-heading-04">Remove user</h1>`,
		`<form method="post" action="`+target+`" class="panel space-y-8 p-4">`,
		`<dl><dt class="label">User</dt><dd class="text-body-compact-01 wrap-anywhere">Mia Manager</dd><dd class="helper">mia@lab.test</dd></dl>`,
		`<dl><dt class="label">Platform roles</dt><dd class="text-body-compact-01 wrap-anywhere">user-reader</dd></dl>`,
		`<dl><dt class="label">Projects</dt><dd class="text-body-compact-01 wrap-anywhere">Lab</dd></dl>`,
		`<label for="confirm" class="label">Type “mia@lab.test” to confirm</label>`,
		confirmFieldPrefix+`" class="field" autocomplete="off" required>`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a> <button type="submit" class="btn btn-danger-ghost">Remove user</button>`,
		usersNavCurrent)

	// Another address keeps what was typed, and says so, without calling
	// the API.
	rec = admin.postValues(target, url.Values{"confirm": {memberEmail}})
	checkPage(t, "POST remove, with another email address", rec, http.StatusUnprocessableEntity,
		"User not removed.", "Fix the error below and try again.", "That isn't the user's email address.")
	checkHTML(t, "POST remove, with another email address", rec,
		confirmFieldPrefix+memberEmail+`" class="field" autocomplete="off" required aria-invalid="true" aria-describedby="confirm-error">`)
	if n := userChanges(api, managerEmail); n > 0 {
		t.Errorf("POST remove, with another email address: %d calls to change the user, want none", n)
	}

	// The address may differ in case, and have spaces around it. Removing
	// the user ends their sessions, and takes away their roles; the list
	// says so.
	mia := signedInAs(t, api, managerEmail)
	checkRedirect(t, "POST remove", admin.postValues(target, url.Values{"confirm": {" MIA@lab.test "}}), usersPath)
	if n := len(callsOf(api, http.MethodDelete, userCall(managerEmail))); n != 1 {
		t.Errorf("POST remove: %d calls to remove the user, want 1", n)
	}
	checkPage(t, "GET the users after it", admin.get(usersPath), http.StatusOK,
		"User removed.", "They can no longer sign in, and their email address is free for a new invite.")
	if u := userOf(api, managerEmail); u.state != userRemoved || len(u.roleNames()) > 0 || len(lab.roles[managerEmail]) > 0 {
		t.Errorf("POST remove: the user is %q, with the platform roles %v, and %v in Lab; want removed, without roles",
			u.state, u.roleNames(), lab.roles[managerEmail])
	}
	checkRedirect(t, "GET / as the user after it", mia.get("/"), "/sign-in?next=%2F")

	// Who can't be removed has a notice in place of the form, which a post
	// gets too, without calling the API: the viewer, a removed user, and,
	// for Olive, an admin.
	olive := signedInAs(t, api, ownerEmail)
	for _, tc := range []struct {
		name   string
		b      *browser
		email  string
		status int
		texts  []string
	}{
		{"the viewer", admin, adminEmail, http.StatusConflict, []string{"You can't remove yourself.", "Another user who may change you can."}},
		{"a removed user", admin, removedEmail, http.StatusConflict, []string{"The user was removed.", "A removed user can't sign in, and holds no roles."}},
		{"an admin, as Olive", olive, adminEmail, http.StatusForbidden, []string{
			"You can't change this user.", "Changing a user requires every permission of their platform roles, and you lack some of those of the role admin.",
		}},
	} {
		target := userURL(tc.email) + "/remove"
		n := userChanges(api, tc.email)
		for method, rec := range map[string]*httptest.ResponseRecorder{
			"GET":  tc.b.get(target),
			"POST": tc.b.postValues(target, url.Values{"confirm": {tc.email}}),
		} {
			name := method + " remove " + tc.name
			status := http.StatusOK
			if method == "POST" {
				status = tc.status
			}
			checkPage(t, name, rec, status, tc.texts...)
			checkHTML(t, name, rec, `<div role="status" class="notice notice-info">`)
			if strings.Contains(rec.Body.String(), `<form method="post" action="`+target+`"`) {
				t.Errorf("%s: the form, want the notice in its place", name)
			}
		}
		if userChanges(api, tc.email) != n {
			t.Errorf("POST remove %s: a call to change the user, want none", tc.name)
		}
	}

	// The last owner of a project can't be removed: the notice names the
	// projects, or, when the viewer sees none of them, says what the API
	// does.
	oliveRemove := userURL(ownerEmail) + "/remove"
	rec = admin.postValues(oliveRemove, url.Values{"confirm": {ownerEmail}})
	checkPage(t, "POST remove the last owner of Lab", rec, http.StatusConflict, "User not removed.",
		"The user is the last owner of the project Lab. Make another member its owner first, or delete the project.")
	checkHTML(t, "POST remove the last owner of Lab", rec, `<form method="post" action="`+oliveRemove+`"`, confirmFieldPrefix+ownerEmail+`"`)
	api.addProject("Proteomics", map[string][]string{ownerEmail: {"owner"}})
	checkPage(t, "POST remove the last owner of Lab and Proteomics", admin.postValues(oliveRemove, url.Values{"confirm": {ownerEmail}}), http.StatusConflict,
		"The user is the last owner of the projects Lab and Proteomics. Make another member the owner of each first, or delete them.")
	moRemove := userURL(memberEmail) + "/remove"
	checkHTML(t, "GET remove Mo, as Olive", olive.get(moRemove),
		`<dl><dt class="label">Projects</dt><dd class="text-body-compact-01 wrap-anywhere">Lab</dd><dd class="helper">Only the projects that you see.</dd></dl>`)
	checkPage(t, "POST remove the last owner of Genomics, as Olive", olive.postValues(moRemove, url.Values{"confirm": {memberEmail}}), http.StatusConflict,
		"User not removed.", "The change would leave the project without an owner: make another user an owner first.")

	// Removing a user requires users.manage, which a member lacks, and a
	// user who doesn't exist has no form.
	mo := signedInAs(t, api, memberEmail)
	n := userChanges(api, disabledEmail)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"GET":  mo.get(userURL(disabledEmail) + "/remove"),
		"POST": mo.postValues(userURL(disabledEmail)+"/remove", url.Values{"confirm": {disabledEmail}}),
	} {
		checkPage(t, name+" remove, as a member", rec, http.StatusForbidden, "Not allowed", manageUsersNotAllowed)
	}
	if userChanges(api, disabledEmail) != n {
		t.Error("POST remove, as a member: a call to change the user, want none")
	}
	checkPage(t, "GET remove a user who doesn't exist", admin.get(userURL("nobody@lab.test")+"/remove"), http.StatusNotFound, "Page not found", "The user doesn't exist.")

	// A change elsewhere that the API refuses the post for: a user who was
	// removed already, or whose roles changed, and the last admin, get a
	// notice on the form; a user who's gone, or a permission that the
	// viewer lost, the error page; and any other failure the API's notice
	// on the form.
	call := userCall(disabledEmail)
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
		form   bool
	}{
		{"the user was removed", refusing(api, http.MethodDelete, call, http.StatusConflict, "user_removed", "the user was removed"),
			http.StatusConflict, []string{"User not removed.", "The user was removed."}, true},
		{"the user's roles changed", refusing(api, http.MethodDelete, call, http.StatusForbidden, "escalation_denied",
			"granting or revoking a role requires every permission that it holds, and the caller lacks some of those of admin"),
			http.StatusForbidden, []string{"User not removed.", "Granting or revoking a role requires every permission that it holds, and the caller lacks some of those of admin."}, true},
		{"the user is the last admin", refusing(api, http.MethodDelete, call, http.StatusConflict, "last_admin",
			"the change would leave no active admin: make another user an admin first"),
			http.StatusConflict, []string{"User not removed.", "The change would leave no active admin: make another user an admin first."}, true},
		{"the user is gone", refusing(api, http.MethodDelete, call, http.StatusNotFound, "user_not_found", "the user doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The user doesn't exist."}, false},
		{"the viewer lost users.manage", refusing(api, http.MethodDelete, call, http.StatusForbidden, "permission_denied", "the operation requires the permission users.manage"),
			http.StatusForbidden, []string{"Not allowed", "The operation requires the permission users.manage."}, false},
		{"the API fails", failing(api, http.MethodDelete, call), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}, true},
	} {
		name := "POST remove when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.postValues(userURL(disabledEmail)+"/remove", url.Values{"confirm": {disabledEmail}})
		checkPage(t, name, rec, tc.status, tc.texts...)
		if form := strings.Contains(rec.Body.String(), confirmFieldPrefix+disabledEmail+`"`); form != tc.form {
			t.Errorf("%s: the form, with what was typed, shows: %t, want %t", name, form, tc.form)
		}
	}
	if got := userOf(api, disabledEmail).state; got != userDisabled {
		t.Errorf("the posts that failed changed the disabled user to %q", got)
	}
}
