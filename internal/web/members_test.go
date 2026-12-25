package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The users of the members' tests, besides the fake's admin and its
// member: Lab's owner; a member who's disabled, and one who was removed;
// and one who manages Lab's members, with managerRole, a custom project
// role that allows that, but none of the other permissions of the seeded
// roles.
const (
	ownerEmail    = "olive@lab.test"
	ownerName     = "Olive Owner"
	disabledEmail = "dee@lab.test"
	removedEmail  = "rex@lab.test"
	removedName   = "Rex Removed"
	managerEmail  = "mia@lab.test"
	managerName   = "Mia Manager"
	managerRole   = "member-manager"
)

// labRoles are the project roles of the members' tests, in the order that
// they were created, which a member's form offers.
var labRoles = []string{"owner", "maintainer", "viewer", managerRole}

// withMembersLab adds the users of the members' tests, and managerRole, to
// api, which has the fake's admin and member, and returns Lab, a project in
// which the admin holds no role: Olive owns it; Mo maintains it and views
// it; Dee and Rex view it; and Mia manages its members.
func withMembersLab(api *fakeAPI) *fakeProject {
	api.addUser(ownerEmail, ownerName, "")
	api.addUser(disabledEmail, "", userDisabled)
	api.addUser(removedEmail, removedName, userRemoved)
	api.addUser(managerEmail, managerName, "")
	api.addRole(managerRole, "project", []string{"project.read", "members.read", "members.manage"})
	return api.addProject("Lab", map[string][]string{
		ownerEmail: {"owner"}, memberEmail: {"maintainer", "viewer"}, disabledEmail: {"viewer"}, removedEmail: {"viewer"},
		managerEmail: {managerRole},
	})
}

// membersURL returns the path of the list of p's members, and memberURL
// that of the page of p's member with email.
func membersURL(p *fakeProject) string { return "/projects/" + p.id + "/members" }
func memberURL(p *fakeProject, email string) string {
	return membersURL(p) + "/" + fakeUserID(email)
}

// memberCall returns the path, in the API, of p's member with email.
func memberCall(p *fakeProject, email string) string {
	return apiMembersPath(p.id) + "/" + fakeUserID(email)
}

// membersNavCurrent returns the HTML of the Members link of the side
// navigation of p's pages, while it's current.
func membersNavCurrent(p *fakeProject) string {
	return `<a href="` + membersURL(p) + `" class="sidenav-link" aria-current="page">`
}

// youTag is the tag of the viewer's own row of the list of members.
const youTag = `<span class="tag tag-sm">You</span>`

// listedMember is a member as the list of members shows them, or a user
// as the list of users does: the HTML of the cell of their name, their
// email, their roles, which are "—" for none, and the color and the label
// of their status.
type listedMember struct {
	nameCell, email string
	roles           []string
	color, status   string
}

// checkMemberRows checks that rec's list of members, or of users, which
// has the same columns, has a row for each of want, in order.
func checkMemberRows(t *testing.T, name string, rec *httptest.ResponseRecorder, want []listedMember) {
	t.Helper()
	rows := tableRows(rec)
	if len(rows) != len(want) {
		t.Errorf("%s: %d rows, want %d", name, len(rows), len(want))
		return
	}
	for i, m := range want {
		roles := `<td>—</td>`
		if len(m.roles) > 0 {
			roles = `<td><span class="flex flex-wrap gap-1"><span class="tag">` + strings.Join(m.roles, `</span><span class="tag">`) + `</span></span></td>`
		}
		for _, cell := range []string{
			`<td class="wrap-anywhere">` + m.nameCell + `</td><td class="wrap-anywhere">` + m.email + `</td>`,
			roles,
			`class="size-4 ` + m.color + `"`,
			`</svg> ` + m.status + `</span></td>`,
		} {
			if !strings.Contains(rows[i], cell) {
				t.Errorf("%s: row %d is %s, want it to contain %s", name, i+1, rows[i], cell)
			}
		}
	}
}

// roleBox matches the checkbox of a role in a member's form: its value,
// the role's ID, and " checked" if it's checked.
var roleBox = regexp.MustCompile(`<input id="role-[^"]+" name="role_ids" value="([^"]+)" type="checkbox" class="peer checkbox"( checked)?`)

// checkRoleBoxes checks that rec's member form has a checkbox for each of
// the roles named all, in order, and that those named checked are checked.
func checkRoleBoxes(t *testing.T, api *fakeAPI, name string, rec *httptest.ResponseRecorder, all, checked []string) {
	t.Helper()
	var gotAll, gotChecked []string
	for _, m := range roleBox.FindAllStringSubmatch(rec.Body.String(), -1) {
		role := m[1]
		if i := slices.IndexFunc(api.roles, func(r *fakeRole) bool { return r.id == m[1] }); i >= 0 {
			role = api.roles[i].name
		}
		gotAll = append(gotAll, role)
		if m[2] != "" {
			gotChecked = append(gotChecked, role)
		}
	}
	if !slices.Equal(gotAll, all) || !slices.Equal(gotChecked, checked) {
		t.Errorf("%s: the roles %v, with %v checked; want %v, with %v checked", name, gotAll, gotChecked, all, checked)
	}
}

// rolesForm returns the values of a member's form that checks the roles
// named names.
func rolesForm(api *fakeAPI, names ...string) url.Values {
	ids := []string{}
	for _, name := range names {
		ids = append(ids, api.roleNamed(name).id)
	}
	return url.Values{"role_ids": ids}
}

// refusing returns api, but for its calls of method to path, which get a
// problem of status, code and detail, as when a change elsewhere races
// with the UI's.
func refusing(api http.Handler, method, path string, status int, code, detail string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == method && r.URL.Path == apiPath+path {
			writeProblem(w, status, code, detail)
			return
		}
		api.ServeHTTP(w, r)
	})
}

// changesOf counts the UI's calls that change the member of p with email.
func changesOf(api *fakeAPI, p *fakeProject, email string) int {
	return len(callsOf(api, http.MethodPut, memberCall(p, email))) + len(callsOf(api, http.MethodDelete, memberCall(p, email)))
}

func TestMembersSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withMembersLab(api)
	b := newBrowser(t, Config{}, api, nil)
	page := memberURL(lab, memberEmail)
	for _, target := range []string{membersURL(lab), page, page + "/remove"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for _, target := range []string{page, page + "/remove"} {
		checkRedirect(t, "POST "+target+", signed out", b.postValues(target, rolesForm(api, "owner")), "/sign-in")
	}
	if n := changesOf(api, lab, memberEmail); n > 0 || !slices.Equal(lab.roles[memberEmail], []string{"maintainer", "viewer"}) {
		t.Errorf("the posts of a browser that's signed out: %d calls to change the member, who holds %v; want none", n, lab.roles[memberEmail])
	}
}

func TestMemberList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withMembersLab(api)
	list := membersURL(lab)
	link := func(email, name string) string {
		return `<a href="` + memberURL(lab, email) + `" class="link">` + name + `</a> `
	}

	// An admin holds no role in the project, but manages its members, so
	// each name links to the member's page. The list follows the API's
	// pages, and keeps its order, that of the user IDs.
	calls := len(api.callsTo(apiMembersPath(lab.id)))
	rec := signedInAs(t, api, adminEmail).get(list)
	checkPage(t, "GET the members, as an admin", rec, http.StatusOK,
		"The users who hold a role in the project, and so may see it. Choose one to change their roles or to remove them.")
	checkHTML(t, "GET the members, as an admin", rec,
		`<title>Members · Lab · mylab</title>`, `<h1 class="text-heading-04">Members</h1>`,
		`<th scope="col" class="min-w-48">Name</th>`, `<th scope="col" class="min-w-48">Email</th>`, membersNavCurrent(lab))
	if n := len(api.callsTo(apiMembersPath(lab.id))) - calls; n != 3 {
		t.Errorf("GET the members: %d calls of the list, want 3, for its 5 members, 2 a page", n)
	}
	checkMemberRows(t, "GET the members, as an admin", rec, []listedMember{
		{link(disabledEmail, disabledEmail), disabledEmail, []string{"viewer"}, "text-warning", "Disabled"},
		{link(memberEmail, memberName), memberEmail, []string{"maintainer", "viewer"}, "text-success", "Active"},
		{link(managerEmail, managerName), managerEmail, []string{managerRole}, "text-success", "Active"},
		{link(ownerEmail, ownerName), ownerEmail, []string{"owner"}, "text-success", "Active"},
		{link(removedEmail, removedName), removedEmail, []string{"viewer"}, "text-muted", "Removed"},
	})

	// The owner's own row says so.
	rec = signedInAs(t, api, ownerEmail).get(list)
	checkHTML(t, "GET the members, as the owner", rec,
		`<td class="wrap-anywhere">`+link(ownerEmail, ownerName)+youTag+`</td>`)

	// A maintainer sees the members, but may not change them: no name
	// links to a page.
	rec = signedInAs(t, api, memberEmail).get(list)
	checkPage(t, "GET the members, as a maintainer", rec, http.StatusOK)
	checkHTML(t, "GET the members, as a maintainer", rec,
		`<p class="text-muted">The users who hold a role in the project, and so may see it.</p>`, membersNavCurrent(lab))
	checkMemberRows(t, "GET the members, as a maintainer", rec, []listedMember{
		{disabledEmail + " ", disabledEmail, []string{"viewer"}, "text-warning", "Disabled"},
		{memberName + " " + youTag, memberEmail, []string{"maintainer", "viewer"}, "text-success", "Active"},
		{managerName + " ", managerEmail, []string{managerRole}, "text-success", "Active"},
		{ownerName + " ", ownerEmail, []string{"owner"}, "text-success", "Active"},
		{removedName + " ", removedEmail, []string{"viewer"}, "text-muted", "Removed"},
	})
	if strings.Contains(rec.Body.String(), `href="`+list+`/`) {
		t.Error("GET the members, as a maintainer: a link to a member's page, want none")
	}

	// A project in which no one holds a role, which only an admin sees,
	// says so.
	empty := api.addProject("Empty", nil)
	rec = signedInAs(t, api, adminEmail).get(membersURL(empty))
	checkPage(t, "GET the members of a project without any", rec, http.StatusOK, "No one holds a role in the project.")
	if strings.Contains(rec.Body.String(), "<table") {
		t.Error("GET the members of a project without any: a table, want none")
	}

	// Seeing the members requires members.read, which a project role
	// may lack: its holders get no Members link, and the 403 page says
	// what the list takes. A project that the viewer doesn't see is the
	// 404 page.
	api.addRole("guest", "project", []string{"project.read"})
	guarded := api.addProject("Guarded", map[string][]string{memberEmail: {"guest"}})
	rec = signedInAs(t, api, memberEmail).get(membersURL(guarded))
	checkPage(t, "GET the members, as a guest", rec, http.StatusForbidden, "Not allowed", membersNotAllowed)
	if strings.Contains(rec.Body.String(), `href="`+membersURL(guarded)+`"`) {
		t.Error("GET the members, as a guest: a Members link, want none")
	}
	hidden := api.addProject("Hidden", map[string][]string{ownerEmail: {"owner"}})
	checkPage(t, "GET the members of a project that the viewer doesn't see", signedInAs(t, api, memberEmail).get(membersURL(hidden)),
		http.StatusNotFound, "Page not found", "The project doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiMembersPath(lab.id)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET the members when the API fails", fails.get(list), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestMemberPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withMembersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := memberURL(lab, memberEmail)

	// The form checks the member's roles, among the project roles, each
	// with its description: a platform role isn't one to offer.
	rec := admin.get(page)
	checkPage(t, "GET a member", rec, http.StatusOK,
		"What the member may do in the project is what their roles allow. Changes apply from their next request.",
		"Maintains a project: every project permission except deleting the project and managing its members.",
		"Removing the member revokes every role that they hold in the project, and with them their access to it. Their account stays.")
	checkHTML(t, "GET a member", rec,
		`<title>Mo Member · Lab · mylab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">Mo Member</h1>`,
		`<p class="max-w-2xl text-muted wrap-anywhere">member@lab.test</p>`,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		`<fieldset class="min-w-0" aria-describedby="roles-hint"><legend class="label mb-0">Roles</legend>`,
		`<button type="submit" class="btn btn-primary">Save</button>`,
		`<h2 class="text-heading-03">Remove member</h2>`,
		`<a href="`+page+`/remove" class="btn btn-danger-ghost">Remove member</a>`,
		membersNavCurrent(lab))
	checkRoleBoxes(t, api, "GET a member", rec, labRoles, []string{"maintainer", "viewer"})
	if calls := callsOf(api, http.MethodGet, "/roles"); len(calls) == 0 || !strings.HasPrefix(calls[len(calls)-1].query, "scope=project&") {
		t.Errorf("GET a member: the roles' calls %v, want the last to ask for the project roles", calls)
	}

	// The roles of a member who isn't active can't change: the page says
	// why, and shows them, without a form. A member without a display
	// name goes by their email.
	roleCalls := len(callsOf(api, http.MethodGet, "/roles"))
	for _, tc := range []struct {
		email, title string
		texts        []string
	}{
		{disabledEmail, disabledEmail, []string{
			"The member is disabled.", "Their roles can't change until an admin enables them again. They can still be removed from the project.",
		}},
		{removedEmail, removedName, []string{"The member was removed.", "Their roles can't change, but they can still be removed from the project."}},
	} {
		name := "GET a member who's " + tc.texts[0]
		rec := admin.get(memberURL(lab, tc.email))
		checkPage(t, name, rec, http.StatusOK, tc.texts...)
		checkHTML(t, name, rec,
			`<title>`+tc.title+` · Lab · mylab</title>`,
			`<h1 class="text-heading-04 wrap-anywhere">`+tc.title+`</h1>`,
			`<div role="status" class="notice notice-info">`,
			`<div class="panel p-4"><dl><dt class="label">Roles</dt><dd class="text-body-compact-01 wrap-anywhere">viewer</dd></dl></div>`,
			`<a href="`+memberURL(lab, tc.email)+`/remove" class="btn btn-danger-ghost">Remove member</a>`)
		if strings.Contains(rec.Body.String(), "<form method=\"post\" action=\""+memberURL(lab, tc.email)+"\"") {
			t.Errorf("%s: the form of their roles, want none", name)
		}
	}
	if !strings.Contains(admin.get(memberURL(lab, removedEmail)).Body.String(), `<p class="max-w-2xl text-muted wrap-anywhere">`+removedEmail+`</p>`) {
		t.Error("GET a member who was removed: no email under their name")
	}
	if strings.Contains(admin.get(memberURL(lab, disabledEmail)).Body.String(), `<p class="max-w-2xl text-muted wrap-anywhere">`) {
		t.Error("GET a member without a display name: their email under it, want it only as their name")
	}
	if n := len(callsOf(api, http.MethodGet, "/roles")) - roleCalls; n != 0 {
		t.Errorf("GET the members who aren't active: %d calls of the roles, want none", n)
	}

	// Their own page tells a member that it's theirs, and that they'd
	// leave the project; an admin still sees it after that.
	rec = signedInAs(t, api, ownerEmail).get(memberURL(lab, ownerEmail))
	checkPage(t, "GET the owner's own page", rec, http.StatusOK,
		"What you may do in the project is what your roles allow. Changes apply from your next request.",
		"Leaving revokes every role that you hold in the project, and with them your access to it.")
	checkHTML(t, "GET the owner's own page", rec, `<h2 class="text-heading-03">Leave project</h2>`,
		`<a href="`+memberURL(lab, ownerEmail)+`/remove" class="btn btn-danger-ghost">Leave project</a>`)
	checkRoleBoxes(t, api, "GET the owner's own page", rec, labRoles, []string{"owner"})
	mine := api.addProject("Mine", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET an admin's own page", admin.get(memberURL(mine, adminEmail)), http.StatusOK,
		"Leaving revokes every role that you hold in the project. As an admin, you still see it.")

	// Changing the members requires members.manage, which a maintainer
	// lacks. A user who isn't a member has no page.
	checkPage(t, "GET a member, as a maintainer", signedInAs(t, api, memberEmail).get(memberURL(lab, ownerEmail)),
		http.StatusForbidden, "Not allowed", manageMembersNotAllowed)
	for name, target := range map[string]string{
		"a user who isn't a member": memberURL(lab, adminEmail),
		"a user who doesn't exist":  memberURL(lab, "nobody@lab.test"),
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found")
	}

	// The API's failure, to list the members or the roles, is the error
	// page.
	for _, path := range []string{apiMembersPath(lab.id), "/roles"} {
		fails := newBrowser(t, Config{}, failing(api, http.MethodGet, path), nil)
		fails.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "GET a member when "+path+" fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
	}
}

func TestSaveMember(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withMembersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := memberURL(lab, memberEmail)
	call := memberCall(lab, memberEmail)

	// The API gets the roles that the form checked, each once, and the
	// list says that they're saved.
	owner, viewer := api.roleNamed("owner").id, api.roleNamed("viewer").id
	checkRedirect(t, "POST a member", admin.postValues(page, url.Values{"role_ids": {viewer, owner, viewer}}), membersURL(lab))
	if got, want := lastBodyOf(t, api, http.MethodPut, call), map[string]string{"role_ids": `["` + viewer + `","` + owner + `"]`}; !maps.Equal(got, want) {
		t.Errorf("POST a member: the API got %v, want %v", got, want)
	}
	checkPage(t, "GET the members after it", admin.get(membersURL(lab)), http.StatusOK, "Roles saved.")
	if !slices.Equal(lab.roles[memberEmail], []string{"owner", "viewer"}) {
		t.Errorf("POST a member: they hold %v, want [owner viewer]", lab.roles[memberEmail])
	}
	lab.roles[memberEmail] = []string{"maintainer", "viewer"}

	// A form that the API refuses keeps what it checked, and says what's
	// wrong.
	ids := make([]string, maxMemberRoles+1)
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
		{"no roles", url.Values{}, http.StatusUnprocessableEntity,
			[]string{"Roles not saved.", "Fix the error below and try again.", "Choose at least one role, or remove the member below."}, nil},
		{"more than 100 roles", url.Values{"role_ids": ids}, http.StatusUnprocessableEntity,
			[]string{"Roles not saved.", "Fix the error below and try again.", "Choose at most 100 roles."}, nil},
		{"a role that no longer exists", url.Values{"role_ids": {viewer, "role-gone"}}, http.StatusNotFound,
			[]string{"Roles not saved.", "A role that you chose no longer exists. Choose from the roles below and try again."}, []string{"viewer"}},
		{"a platform role", rolesForm(api, "admin"), http.StatusUnprocessableEntity,
			[]string{"Roles not saved.", "The role isn't a project role."}, nil},
		{"the last owner's role", nil, http.StatusConflict,
			[]string{"Roles not saved.", "The change would leave the project without an owner: make another user an owner first."}, []string{"maintainer"}},
	} {
		name := "POST a member with " + tc.name
		target, values := page, tc.values
		if values == nil {
			// Olive is the project's only owner.
			target, values = memberURL(lab, ownerEmail), rolesForm(api, "maintainer")
		}
		rec := admin.postValues(target, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkRoleBoxes(t, api, name, rec, labRoles, tc.checked)
		checkHTML(t, name, rec, `<div role="alert" class="notice notice-error">`, `<form method="post" action="`+target+`" class="panel space-y-8 p-4">`)
	}
	rec := admin.postValues(page, url.Values{})
	checkHTML(t, "POST a member with no roles", rec, `<fieldset class="min-w-0" aria-describedby="roles-error">`, `<p id="roles-error" class="error flex items-start gap-2">`)
	if !slices.Equal(lab.roles[memberEmail], []string{"maintainer", "viewer"}) || !slices.Equal(lab.roles[ownerEmail], []string{"owner"}) {
		t.Errorf("the posts that failed changed the members: Mo holds %v, and Olive %v", lab.roles[memberEmail], lab.roles[ownerEmail])
	}

	// A member may grant or revoke only the roles whose permissions they
	// hold: Mia, who manages the members, holds those of member-manager,
	// but lacks some of those of maintainer and owner.
	mia := signedInAs(t, api, managerEmail)
	for _, tc := range []struct {
		name, message string
		values        url.Values
	}{
		{"granting owner", "Granting or revoking the role owner requires every permission that it holds, and you lack some of them.",
			rolesForm(api, "owner", "maintainer", "viewer")},
		{"swapping maintainer for owner", "Granting or revoking the roles maintainer and owner requires every permission that they hold, and you lack some of them.",
			rolesForm(api, "owner", "viewer")},
	} {
		name := "POST a member, " + tc.name + " as a member manager"
		rec := mia.postValues(page, tc.values)
		checkPage(t, name, rec, http.StatusForbidden, "Roles not saved.", tc.message)
		checkHTML(t, name, rec, `<title>Mo Member · Lab · mylab</title>`)
	}
	checkRedirect(t, "POST a member, granting member-manager as a member manager",
		mia.postValues(page, rolesForm(api, "maintainer", "viewer", managerRole)), membersURL(lab))
	if !slices.Equal(lab.roles[memberEmail], []string{"maintainer", managerRole, "viewer"}) {
		t.Errorf("POST a member, granting member-manager: they hold %v", lab.roles[memberEmail])
	}
	lab.roles[memberEmail] = []string{"maintainer", "viewer"}

	// A member who changes their own roles goes to the overview, which
	// shows them, and their own form says how to leave instead.
	olive := signedInAs(t, api, ownerEmail)
	checkRedirect(t, "POST the owner's own roles", olive.postValues(memberURL(lab, ownerEmail), rolesForm(api, "owner", "viewer")), "/projects/"+lab.id)
	checkPage(t, "GET the overview after it", olive.get("/projects/"+lab.id), http.StatusOK, "Roles saved.")
	checkPage(t, "POST the owner's own roles, with none", olive.postValues(memberURL(lab, ownerEmail), url.Values{}),
		http.StatusUnprocessableEntity, "Choose at least one role, or leave the project below.")

	// The roles of a member who isn't active can't change: the page says
	// so again, without asking the API. Nor may a maintainer change them.
	puts := len(callsOf(api, http.MethodPut, memberCall(lab, disabledEmail)))
	rec = admin.postValues(memberURL(lab, disabledEmail), rolesForm(api, "maintainer"))
	checkPage(t, "POST a disabled member", rec, http.StatusConflict, "The member is disabled.")
	if n := len(callsOf(api, http.MethodPut, memberCall(lab, disabledEmail))) - puts; n != 0 {
		t.Errorf("POST a disabled member: %d calls to change them, want none", n)
	}
	checkPage(t, "POST a member, as a maintainer", signedInAs(t, api, memberEmail).postValues(memberURL(lab, ownerEmail), rolesForm(api, "viewer")),
		http.StatusForbidden, "Not allowed", manageMembersNotAllowed)
	checkPage(t, "POST a user who isn't a member", admin.postValues(memberURL(lab, adminEmail), rolesForm(api, "viewer")),
		http.StatusNotFound, "Page not found")
	if len(lab.roles[adminEmail]) > 0 || !slices.Equal(lab.roles[ownerEmail], []string{"owner", "viewer"}) {
		t.Errorf("the posts that were refused changed the members: the admin holds %v, and Olive %v", lab.roles[adminEmail], lab.roles[ownerEmail])
	}

	// A change elsewhere that the API refuses the post for: a user who's
	// gone, or not active, gets a notice on the form; a project that's
	// gone, or a permission that the viewer lost, the error page; and
	// any other failure the API's notice on the form.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the user is gone", refusing(api, http.MethodPut, call, http.StatusNotFound, "user_not_found", "the user doesn't exist"),
			http.StatusNotFound, []string{"Roles not saved.", "The user doesn't exist."}},
		{"the user was disabled", refusing(api, http.MethodPut, call, http.StatusConflict, "user_not_active", "the user isn't active: enable them first"),
			http.StatusConflict, []string{"Roles not saved.", "The user isn't active: enable them first."}},
		{"the project is gone", refusing(api, http.MethodPut, call, http.StatusNotFound, "project_not_found", "the project doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
		{"the viewer lost members.manage", refusing(api, http.MethodPut, call, http.StatusForbidden, "permission_denied", "the operation requires the permission members.manage"),
			http.StatusForbidden, []string{"Not allowed", "The operation requires the permission members.manage."}},
		{"the API fails", failing(api, http.MethodPut, call), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST a member when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.postValues(page, rolesForm(api, "viewer"))
		checkPage(t, name, rec, tc.status, tc.texts...)
		if form := strings.Contains(rec.Body.String(), `<form method="post" action="`+page+`"`); form != (tc.texts[0] != "Page not found" && tc.texts[0] != "Not allowed") {
			t.Errorf("%s: the form shows: %t", name, form)
		}
	}
}

func TestRemoveMember(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withMembersLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := memberURL(lab, memberEmail)
	target := page + "/remove"

	rec := admin.get(target)
	checkPage(t, "GET remove", rec, http.StatusOK,
		"Removing the member revokes every role that they hold in the project, and with them their access to it. Their account stays.")
	checkHTML(t, "GET remove", rec,
		`<title>Remove member · Lab · mylab</title>`,
		`<h1 class="text-heading-04">Remove member</h1>`,
		`<form method="post" action="`+target+`" class="panel space-y-8 p-4">`,
		`<dt class="label">Member</dt><dd class="text-body-compact-01 wrap-anywhere">Mo Member</dd><dd class="helper">member@lab.test</dd>`,
		`<dt class="label">Roles</dt><dd class="text-body-compact-01 wrap-anywhere">maintainer, viewer</dd></dl>`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost">Remove member</button>`,
		membersNavCurrent(lab))

	// Mia, who manages the members, lacks some of maintainer's
	// permissions, so may not revoke it; an admin may.
	rec = signedInAs(t, api, managerEmail).post(target, nil)
	checkPage(t, "POST remove, as a member manager", rec, http.StatusForbidden,
		"Member not removed.", "Revoking the role maintainer requires every permission that it holds, and you lack some of them.")
	checkHTML(t, "POST remove, as a member manager", rec, `<form method="post" action="`+target+`"`)
	checkRedirect(t, "POST remove", admin.post(target, nil), membersURL(lab))
	if n := len(callsOf(api, http.MethodDelete, memberCall(lab, memberEmail))); n != 2 {
		t.Errorf("POST remove: %d calls to remove the member, want 2", n)
	}
	checkPage(t, "GET the members after it", admin.get(membersURL(lab)), http.StatusOK, "Member removed.")
	if roles, ok := lab.roles[memberEmail]; ok {
		t.Errorf("POST remove: the member still holds %v", roles)
	}
	checkPage(t, "GET the member's page after it", admin.get(page), http.StatusNotFound, "Page not found")

	// A member who isn't active can be removed too, but the project's
	// last owner can't.
	checkRedirect(t, "POST remove a disabled member", admin.post(memberURL(lab, disabledEmail)+"/remove", nil), membersURL(lab))
	rec = admin.post(memberURL(lab, ownerEmail)+"/remove", nil)
	checkPage(t, "POST remove the last owner", rec, http.StatusConflict,
		"Member not removed.", "The change would leave the project without an owner: make another user an owner first.")

	// A member leaves a project on their own page's form, once another
	// user owns it, and goes to their projects.
	olive := signedInAs(t, api, ownerEmail)
	leave := memberURL(lab, ownerEmail) + "/remove"
	rec = olive.get(leave)
	checkPage(t, "GET leave", rec, http.StatusOK, "Leaving revokes every role that you hold in the project, and with them your access to it.")
	checkHTML(t, "GET leave", rec, `<title>Leave project · Lab · mylab</title>`, `<h1 class="text-heading-04">Leave project</h1>`,
		`<button type="submit" class="btn btn-danger-ghost">Leave project</button>`)
	checkPage(t, "POST leave, as the last owner", olive.post(leave, nil), http.StatusConflict,
		"You're still a member.", "The change would leave the project without an owner: make another user an owner first.")
	lab.roles[managerEmail] = []string{"owner"}
	checkRedirect(t, "POST leave", olive.post(leave, nil), "/")
	checkPage(t, "GET / after it", olive.get("/"), http.StatusOK, "You left the project.")
	checkPage(t, "GET the project after it", olive.get("/projects/"+lab.id), http.StatusNotFound, "Page not found")

	// Removing a member requires members.manage, which a viewer lacks,
	// and a user who isn't a member has no form.
	vic := api.addProject("Vic", map[string][]string{memberEmail: {"viewer"}, ownerEmail: {"owner"}})
	mo := signedInAs(t, api, memberEmail)
	for _, b := range []func(string) *httptest.ResponseRecorder{mo.get, func(target string) *httptest.ResponseRecorder { return mo.post(target, nil) }} {
		checkPage(t, "remove, as a viewer", b(memberURL(vic, ownerEmail)+"/remove"), http.StatusForbidden, "Not allowed", manageMembersNotAllowed)
	}
	checkPage(t, "GET remove a user who isn't a member", admin.get(memberURL(lab, adminEmail)+"/remove"), http.StatusNotFound, "Page not found")
	if changesOf(api, vic, ownerEmail) > 0 || len(callsOf(api, http.MethodDelete, memberCall(lab, adminEmail))) > 0 {
		t.Error("the posts that were refused called the API to remove a member")
	}

	// A change elsewhere that the API refuses the post for: a member who
	// left already gets a notice on the form; a permission that the
	// viewer lost, the error page; and any other failure the API's notice
	// on the form.
	call := memberCall(lab, removedEmail)
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the member left", refusing(api, http.MethodDelete, call, http.StatusNotFound, "member_not_found", "the user holds no role in the project"),
			http.StatusNotFound, []string{"Member not removed.", "The user holds no role in the project."}},
		{"the viewer lost members.manage", refusing(api, http.MethodDelete, call, http.StatusForbidden, "permission_denied", "the operation requires the permission members.manage"),
			http.StatusForbidden, []string{"Not allowed", "The operation requires the permission members.manage."}},
		{"the API fails", failing(api, http.MethodDelete, call), http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST remove when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.post(memberURL(lab, removedEmail)+"/remove", nil)
		checkPage(t, name, rec, tc.status, tc.texts...)
	}
	if !slices.Equal(lab.roles[removedEmail], []string{"viewer"}) {
		t.Errorf("the posts that failed changed Rex's roles to %v", lab.roles[removedEmail])
	}
}
