package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The HTML of the invites' pages: the list's Invite user, and the side
// navigation's Invites, while it's current.
const (
	inviteUserLink    = `<a href="/admin/invites/new" class="btn btn-primary">Invite user</a>`
	invitesNavCurrent = `<a href="/admin/invites" class="sidenav-link" aria-current="page">`
)

// inviterRole is the custom platform role of the invites' tests, which
// allows users.invite only.
const inviterRole = "inviter"

// withInvitesLab adds the users of the members' tests to api, which has the
// fake's admin and member, and makes Mia, who manages Lab's members, an
// inviter, who views Genomics too, whose members she may not manage. It
// returns Lab and Genomics.
func withInvitesLab(api *fakeAPI) (lab, genomics *fakeProject) {
	lab = withMembersLab(api)
	api.addRole(inviterRole, "platform", []string{"users.invite"})
	api.mu.Lock()
	u := api.users[managerEmail]
	u.platformRoles = []string{inviterRole}
	api.users[managerEmail] = u
	api.mu.Unlock()
	return lab, api.addProject("Genomics", map[string][]string{managerEmail: {"viewer"}})
}

// sentRecently returns a time, an hour ago, to the minute, at which an
// invite whose link still works was sent.
func sentRecently() time.Time {
	return time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
}

// grantValue returns what the checkbox of a grant of the invite form
// posts, from its label: a platform role's name, "admin", or a project
// role's name in a project's, "owner in Lab".
func grantValue(t *testing.T, api *fakeAPI, label string) string {
	t.Helper()
	name, project, inProject := strings.Cut(label, " in ")
	role := api.roleNamed(name)
	if role == nil {
		t.Fatalf("no role named %s", name)
	}
	if !inProject {
		return role.id
	}
	for _, p := range api.projects {
		if p.name == project {
			return p.id + ":" + role.id
		}
	}
	t.Fatalf("no project named %s", project)
	return ""
}

// inviteValues returns the values of the invite form that invites email
// with the grants labeled grants, as grantValue labels them.
func inviteValues(t *testing.T, api *fakeAPI, email string, grants ...string) url.Values {
	t.Helper()
	values := url.Values{"email": {email}}
	for _, g := range grants {
		values.Add("grants", grantValue(t, api, g))
	}
	return values
}

// rolesIn returns the labels of the grants of each project role in
// the project named project, in the order of the roles.
func rolesIn(project string) []string {
	var labels []string
	for _, role := range labRoles {
		labels = append(labels, role+" in "+project)
	}
	return labels
}

// grantBox matches the checkbox of a grant in the invite form: its id, its
// value, and " checked" if it's checked.
var grantBox = regexp.MustCompile(`<input id="([^"]+)" name="grants" value="([^"]+)" type="checkbox" class="peer checkbox"( checked)?`)

// checkGrantBoxes checks that rec's invite form has a checkbox for each of
// the grants labeled all, in order, as grantValue labels them, each with
// the id of its value, and that those of checked are checked.
func checkGrantBoxes(t *testing.T, api *fakeAPI, name string, rec *httptest.ResponseRecorder, all, checked []string) {
	t.Helper()
	labels := map[string]string{}
	for _, g := range all {
		labels[grantValue(t, api, g)] = g
	}
	var gotAll, gotChecked []string
	for _, m := range grantBox.FindAllStringSubmatch(rec.Body.String(), -1) {
		label, ok := labels[m[2]]
		if !ok {
			label = m[2]
		}
		if want := "role-" + strings.ReplaceAll(m[2], ":", "-"); m[1] != want {
			t.Errorf("%s: the checkbox of %s has the id %s, want %s", name, label, m[1], want)
		}
		gotAll = append(gotAll, label)
		if m[3] != "" {
			gotChecked = append(gotChecked, label)
		}
	}
	if !slices.Equal(gotAll, all) || !slices.Equal(gotChecked, checked) {
		t.Errorf("%s: the grants %v, with %v checked; want %v, with %v checked", name, gotAll, gotChecked, all, checked)
	}
}

// listedInvite is an invite as the list of invites shows it: its email,
// the tags of its roles, its status, when it was sent, and when its link
// expires, or expired, or "—", and whether its row has Resend and Revoke.
type listedInvite struct {
	email   string
	roles   []string
	status  status
	label   string
	expires time.Time
	actions bool
}

// timeCell returns the HTML of the cell of the list of invites that shows
// t, or "—" for the zero time.
func timeCell(t time.Time) string {
	if t.IsZero() {
		return `<td class="font-mono text-code-02 whitespace-nowrap">—</td>`
	}
	return `<td class="font-mono text-code-02 whitespace-nowrap"><time datetime="` + t.Format(time.RFC3339) + `">` + formatTime(t) + `</time></td>`
}

// checkInviteRows checks that rec's list of invites has a row for each of
// want, in order.
func checkInviteRows(t *testing.T, name string, rec *httptest.ResponseRecorder, want []listedInvite) {
	t.Helper()
	rows := tableRows(rec)
	if len(rows) != len(want) {
		t.Errorf("%s: %d invites, want %d", name, len(rows), len(want))
		return
	}
	for i, inv := range want {
		roles := `<td>—</td>`
		if len(inv.roles) > 0 {
			roles = `<td><span class="flex flex-wrap gap-1"><span class="tag">` + strings.Join(inv.roles, `</span><span class="tag">`) + `</span></span></td>`
		}
		for _, cell := range []string{
			`<td class="wrap-anywhere">` + inv.email + `</td>` + roles,
			`class="size-4 ` + inv.status.class + `"`,
			`</svg> ` + inv.label + `</span></td>` + timeCell(inv.expires),
		} {
			if !strings.Contains(rows[i], cell) {
				t.Errorf("%s: row %d is %s, want it to contain %s", name, i+1, rows[i], cell)
			}
		}
		if got := strings.Contains(rows[i], "Revoke<span"); got != inv.actions {
			t.Errorf("%s: row %d has Resend and Revoke: %t, want %t", name, i+1, got, inv.actions)
		}
	}
}

// statusSwitch returns the HTML of the list of invites' status switch,
// with the link labeled current current.
func statusSwitch(current string) string {
	return switchHTML(current, [][2]string{
		{"All", "/admin/invites"}, {"Pending", "/admin/invites?status=pending"}, {"Accepted", "/admin/invites?status=accepted"},
		{"Expired", "/admin/invites?status=expired"}, {"Revoked", "/admin/invites?status=revoked"},
	})
}

// switchHTML returns the HTML of a list's status switch, whose links are
// links, by label and href, with the link labeled current current.
func switchHTML(current string, links [][2]string) string {
	html := `<div role="group" aria-label="Status" class="switch w-fit max-w-full overflow-x-auto">`
	for _, l := range links {
		html += `<a href="` + strings.ReplaceAll(l[1], "&", "&amp;") + `" class="px-2 sm:px-4"`
		if l[0] == current {
			html += ` aria-current="page"`
		}
		html += `>` + l[0] + `</a>`
	}
	return html + `</div>`
}

// queriesOf returns the queries of the UI's calls to GET path, such as
// /invites, after the first n.
func queriesOf(api *fakeAPI, path string, n int) []string {
	var queries []string
	for _, c := range callsOf(api, http.MethodGet, path)[n:] {
		queries = append(queries, c.query)
	}
	return queries
}

func TestInviteList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, genomics := withInvitesLab(api)
	sent := sentRecently()
	api.addInvite("ann@lab.test", adminEmail, sent,
		fakeGrant{project: lab.id, role: "owner"}, fakeGrant{role: "admin"}, fakeGrant{project: genomics.id, role: "viewer"})
	api.addInvite("bea@lab.test", adminEmail, fakeCreated, fakeGrant{project: lab.id, role: "viewer"}).status = "accepted"
	cy := api.addInvite("cy@lab.test", adminEmail, fakeCreated, fakeGrant{project: lab.id, role: "viewer"})
	api.addInvite("dan@lab.test", managerEmail, sent, fakeGrant{project: lab.id, role: "viewer"}).status = "revoked"
	api.addInvite("eve@lab.test", managerEmail, sent, fakeGrant{project: lab.id, role: "viewer"})
	ann := listedInvite{"ann@lab.test", []string{"admin", "viewer in Genomics", "owner in Lab"}, statusPending, "Pending", sent.Add(fakeInviteTTL), true}
	bea := listedInvite{"bea@lab.test", nil, statusSuccess, "Accepted", time.Time{}, false}
	cyRow := listedInvite{"cy@lab.test", nil, statusWarning, "Expired", cy.expires, false}
	dan := listedInvite{"dan@lab.test", nil, statusInactive, "Revoked", time.Time{}, false}
	eve := listedInvite{"eve@lab.test", []string{"viewer in Lab"}, statusPending, "Pending", sent.Add(fakeInviteTTL), true}
	admin := signedInAs(t, api, adminEmail)

	// An admin sees every invite, in the API's order, which the page reads
	// over its pages: the roles of a pending invite, platform roles first,
	// and when its link expires; and the switch of the statuses, with All
	// current.
	n := len(callsOf(api, http.MethodGet, "/invites"))
	rec := admin.get("/admin/invites")
	checkPage(t, "GET /admin/invites", rec, http.StatusOK)
	checkHTML(t, "GET /admin/invites", rec,
		"An invite emails a link that creates the user, with the roles that the invite grants. The link works once, for 7 days. Resending a pending invite emails a new link, which replaces the old one. Once an invite has expired, invite the address again.",
		`<title>Invites · myLab</title>`, `<h1 class="text-heading-04">Invites</h1>`, inviteUserLink, adminNavTitle, invitesNavCurrent,
		statusSwitch("All"), `<th scope="col" class="min-w-48">Email</th>`, `<th scope="col">Expires (UTC)</th>`)
	if q := queriesOf(api, "/invites", n); len(q) != 3 || slices.ContainsFunc(q, func(q string) bool { return strings.Contains(q, "status") }) {
		t.Errorf("GET /admin/invites: the queries %q, want 3, for its 5 invites, 2 a page, without a status", q)
	}
	checkInviteRows(t, "GET /admin/invites", rec, []listedInvite{ann, bea, cyRow, dan, eve})

	// The switch shows the invites of a status, and the API filters them.
	for _, tc := range []struct {
		status, label string
		want          []listedInvite
	}{
		{"pending", "Pending", []listedInvite{ann, eve}},
		{"accepted", "Accepted", []listedInvite{bea}},
		{"expired", "Expired", []listedInvite{cyRow}},
		{"revoked", "Revoked", []listedInvite{dan}},
	} {
		name := "GET /admin/invites?status=" + tc.status
		n := len(callsOf(api, http.MethodGet, "/invites"))
		rec := admin.get("/admin/invites?status=" + tc.status)
		checkPage(t, name, rec, http.StatusOK)
		checkHTML(t, name, rec, statusSwitch(tc.label), invitesNavCurrent, `<input type="hidden" name="next" value="/admin/invites?status=`+tc.status+`">`)
		if q := queriesOf(api, "/invites", n); len(q) == 0 || !strings.HasPrefix(q[0], "status="+tc.status+"&") {
			t.Errorf("%s: the queries %q, want the status %s", name, q, tc.status)
		}
		checkInviteRows(t, name, rec, tc.want)
	}

	// Any other status is every invite's.
	rec = admin.get("/admin/invites?status=bogus")
	checkHTML(t, "GET /admin/invites?status=bogus", rec, statusSwitch("All"))
	checkInviteRows(t, "GET /admin/invites?status=bogus", rec, []listedInvite{ann, bea, cyRow, dan, eve})

	// An empty list says so, for its status.
	none := signedInAs(t, newFakeAPI().withAdmin(), adminEmail)
	for target, text := range map[string]string{
		"/admin/invites":                 "No one has been invited yet.",
		"/admin/invites?status=pending":  "No invites are pending.",
		"/admin/invites?status=accepted": "No invites have been accepted.",
		"/admin/invites?status=expired":  "No invites have expired.",
		"/admin/invites?status=revoked":  "No invites have been revoked.",
	} {
		rec := none.get(target)
		checkPage(t, "GET "+target+", without invites", rec, http.StatusOK, text)
		if strings.Contains(rec.Body.String(), "<table") {
			t.Errorf("GET %s, without invites: a table, want none", target)
		}
	}

	// Mia, who may invite, sees the invites too, and the side navigation's
	// Invites, but not Roles, which she may not see.
	rec = signedInAs(t, api, managerEmail).get("/admin/invites")
	checkPage(t, "GET /admin/invites, as Mia", rec, http.StatusOK)
	checkHTML(t, "GET /admin/invites, as Mia", rec, adminNavTitle, invitesNavCurrent, inviteUserLink)
	if strings.Contains(rec.Body.String(), `href="/admin/roles"`) {
		t.Error("GET /admin/invites, as Mia: Roles, want only Invites in the Administration section")
	}

	// A member may not: the page says what it takes, and their side
	// navigation has no Invites.
	member := signedInAs(t, api, memberEmail)
	n = len(callsOf(api, http.MethodGet, "/invites"))
	for _, target := range []string{"/admin/invites", "/admin/invites/new"} {
		rec := member.get(target)
		checkPage(t, "GET "+target+", as a member", rec, http.StatusForbidden, "Not allowed", invitesNotAllowed)
		if strings.Contains(rec.Body.String(), `href="/admin/invites"`) {
			t.Errorf("GET %s, as a member: Invites in the side navigation, want it only for those who may invite", target)
		}
	}
	if q := queriesOf(api, "/invites", n); len(q) > 0 {
		t.Errorf("GET /admin/invites, as a member: the calls %q of the invites, want none", q)
	}
	checkHTML(t, "GET /, as an admin", admin.get("/"), `<a href="/admin/invites" class="sidenav-link">`)

	// The API fails: the page says so.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/invites"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET /admin/invites, failing", fails.get("/admin/invites"), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestNewInvite(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, genomics := withInvitesLab(api)
	platform := []string{"admin", "project-creator", inviterRole}

	// An admin may grant every platform role, and every project role in
	// every project, without the page asking what they may do in each.
	n := len(api.callsTo("/me/permissions"))
	rec := signedInAs(t, api, adminEmail).get("/admin/invites/new")
	checkPage(t, "GET /admin/invites/new", rec, http.StatusOK)
	checkHTML(t, "GET /admin/invites/new", rec,
		`<title>Invite user · myLab</title>`, `<h1 class="text-heading-04">Invite user</h1>`, invitesNavCurrent,
		`<form method="post" action="/admin/invites/new" class="panel space-y-8 p-4">`,
		`<input id="email" name="email" type="email" value="" class="field" autocomplete="off" required>`,
		`<fieldset class="min-w-0" aria-describedby="roles-hint"><legend class="label mb-0">Roles</legend> <p id="roles-hint" class="helper">`+inviteRolesHint+`</p>`,
		`<legend class="text-heading-compact-01">Platform</legend>`,
		`<legend class="text-heading-compact-01 wrap-anywhere">Lab</legend><div class="mt-3 flex flex-wrap gap-x-6 gap-y-3">`,
		`<legend class="text-heading-compact-01 wrap-anywhere">Genomics</legend>`,
		// A platform role's hint is its description; a project role's
		// checkbox has none.
		`aria-describedby="role-role-0001-hint">`, `<p id="role-role-0001-hint" class="helper">Administers the platform: every platform permission, and owner of every project.</p>`,
		`<input id="role-`+lab.id+`-role-0003" name="grants" value="`+lab.id+`:role-0003" type="checkbox" class="peer checkbox">`,
		`<a href="/admin/invites" class="btn btn-secondary">Cancel</a> <button type="submit" class="btn btn-primary">Send invite</button>`)
	checkGrantBoxes(t, api, "GET /admin/invites/new", rec, slices.Concat(platform, rolesIn("Lab"), rolesIn("Genomics")), nil)
	for _, c := range api.callsTo("/me/permissions")[n:] {
		if strings.Contains(c.query, "project_id") {
			t.Errorf("GET /admin/invites/new: the call of /me/permissions?%s, want none for a project", c.query)
		}
	}

	// Mia may grant roles only in Lab, whose members she manages, which the
	// page asks of each project that she sees.
	n = len(api.callsTo("/me/permissions"))
	rec = signedInAs(t, api, managerEmail).get("/admin/invites/new")
	checkPage(t, "GET /admin/invites/new, as Mia", rec, http.StatusOK)
	checkGrantBoxes(t, api, "GET /admin/invites/new, as Mia", rec, slices.Concat(platform, rolesIn("Lab")), nil)
	var asked []string
	for _, c := range api.callsTo("/me/permissions")[n:] {
		if id, ok := strings.CutPrefix(c.query, "project_id="); ok {
			asked = append(asked, id)
		}
	}
	if !slices.Equal(asked, []string{lab.id, genomics.id}) {
		t.Errorf("GET /admin/invites/new, as Mia: asked for her permissions in %v, want %v", asked, []string{lab.id, genomics.id})
	}

	// The API fails: the page says so.
	for _, path := range []string{"/roles", "/projects"} {
		fails := newBrowser(t, Config{}, failing(api, http.MethodGet, path), nil)
		fails.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "GET /admin/invites/new, failing "+path, fails.get("/admin/invites/new"), http.StatusInternalServerError,
			"Something went wrong", "req-internal")
	}
}

func TestCreateInvite(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withInvitesLab(api)
	api.addInvite("pending@lab.test", adminEmail, sentRecently(), fakeGrant{project: lab.id, role: "viewer"})
	platform := []string{"admin", "project-creator", inviterRole}
	adminGrants := slices.Concat(platform, rolesIn("Lab"), rolesIn("Genomics"))
	admin := signedInAs(t, api, adminEmail)

	// An admin invites an address, trimmed, with a platform role and a role
	// in a project, each once, in the form's order. The browser goes to the
	// list, which says that the invite's on its way.
	values := inviteValues(t, api, " new@lab.test ", "admin", "owner in Lab", "admin")
	rec := admin.postValues("/admin/invites/new", values)
	checkRedirect(t, "POST /admin/invites/new", rec, "/admin/invites")
	body := lastBodyOf(t, api, http.MethodPost, "/invites")
	if want := `[{"role_id":"role-0001"},{"project_id":"` + lab.id + `","role_id":"role-0003"}]`; body["email"] != `"new@lab.test"` || body["grants"] != want || len(body) != 2 {
		t.Errorf("POST /admin/invites/new: the body %v, want the email new@lab.test, and the grants %s", body, want)
	}
	rec = admin.get("/admin/invites")
	checkPage(t, "GET /admin/invites, after an invite", rec, http.StatusOK,
		"Invite sent.", "An email with its link is on its way to new@lab.test. The link works once, for 7 days.")
	if rows := tableRows(rec); len(rows) != 2 || !strings.Contains(rows[1], "new@lab.test") {
		t.Errorf("GET /admin/invites, after an invite: the rows %v, want the new invite last", rows)
	}

	// What the API refuses, the form says, with what was posted: an error
	// for each field at fault, or else a notice.
	many := url.Values{"email": {"many@lab.test"}}
	for i := range 101 {
		many.Add("grants", "proj-x:role-"+strconv.Itoa(i))
	}
	for _, tc := range []struct {
		name string
		// as is the email of the viewer.
		as     string
		api    http.Handler
		values url.Values
		status int
		texts  []string
		// email and roles are the errors of the fields, or "".
		email, roles string
		// grants are the grants that the viewer may choose, and checked
		// those that are checked.
		grants, checked []string
	}{
		{
			name: "no roles", as: adminEmail, values: inviteValues(t, api, "ann@lab.test"), status: http.StatusUnprocessableEntity,
			texts: []string{"Invite not sent.", "Fix the error below and try again."},
			roles: "Choose at least one role: a platform role, or a role in a project.", grants: adminGrants,
		},
		{
			name: "an address that isn't one, and no roles", as: adminEmail, values: inviteValues(t, api, "ann"), status: http.StatusUnprocessableEntity,
			texts: []string{"Invite not sent.", "Fix the errors below and try again."},
			email: "Email isn't an email address, such as ann@example.com.",
			roles: "Choose at least one role: a platform role, or a role in a project.", grants: adminGrants,
		},
		{
			name: "too many roles", as: adminEmail, values: many, status: http.StatusUnprocessableEntity,
			texts: []string{"Invite not sent.", "Fix the error below and try again."}, roles: "Choose at most 100 roles.", grants: adminGrants,
		},
		{
			name: "a user's address", as: adminEmail, values: inviteValues(t, api, memberEmail, "viewer in Genomics"), status: http.StatusConflict,
			texts: []string{"Invite not sent.", "Fix the error below and try again."},
			email: "A user has this email address already.", grants: adminGrants, checked: []string{"viewer in Genomics"},
		},
		{
			name: "an address with a pending invite", as: adminEmail, values: inviteValues(t, api, "pending@lab.test", "admin"), status: http.StatusConflict,
			texts: []string{"Invite not sent.", "Fix the error below and try again."},
			email: "This address has a pending invite already. Resend it, from the list of invites, instead.", grants: adminGrants, checked: []string{"admin"},
		},
		{
			name: "roles that Mia may not grant", as: managerEmail, values: inviteValues(t, api, "ann@lab.test", "admin", "maintainer in Lab", "viewer in Lab"),
			status: http.StatusForbidden,
			texts: []string{
				"Invite not sent.",
				"Granting the roles admin and maintainer requires every permission that they hold, and you lack some of them.",
			},
			grants: slices.Concat(platform, rolesIn("Lab")), checked: []string{"admin", "maintainer in Lab", "viewer in Lab"},
		},
		{
			name: "a role that no longer exists", as: adminEmail, values: url.Values{"email": {"ann@lab.test"}, "grants": {"role-9999"}}, status: http.StatusNotFound,
			texts:  []string{"Invite not sent.", "A role that you chose no longer exists. Choose from the roles below and try again."},
			grants: adminGrants,
		},
		{
			name: "a project that Mia doesn't see", as: managerEmail, values: url.Values{"email": {"ann@lab.test"}, "grants": {"proj-9999:role-0005"}},
			status: http.StatusNotFound,
			texts: []string{
				"Invite not sent.",
				"A project that you chose no longer exists, or you no longer see it. Choose from the projects below and try again.",
			},
			grants: slices.Concat(platform, rolesIn("Lab")),
		},
		{
			name: "a platform role in a project", as: adminEmail, values: url.Values{"email": {"ann@lab.test"}, "grants": {lab.id + ":role-0001"}},
			status: http.StatusUnprocessableEntity,
			texts:  []string{"Something went wrong.", "A platform grant needs a platform role, and a project grant a project role.", "req-role_scope_mismatch"},
			grants: adminGrants,
		},
		{
			name: "the API fails", as: adminEmail, values: inviteValues(t, api, brokenEmail, "admin"), status: http.StatusInternalServerError,
			texts: []string{"Something went wrong.", "req-internal"}, grants: adminGrants, checked: []string{"admin"},
		},
		{
			name: "too many invites", as: adminEmail,
			api:    refusing(api, http.MethodPost, "/invites", http.StatusTooManyRequests, "rate_limited", "too many requests: try again later"),
			values: inviteValues(t, api, "ann@lab.test", "admin"), status: http.StatusTooManyRequests,
			texts: []string{"Too many attempts.", "Try again later."}, grants: adminGrants, checked: []string{"admin"},
		},
	} {
		h := tc.api
		if h == nil {
			h = api
		}
		b := newBrowser(t, Config{}, h, nil)
		b.cookies[sessionCookie] = api.signIn(tc.as)
		rec := b.postValues("/admin/invites/new", tc.values)
		checkPage(t, tc.name, rec, tc.status, tc.texts...)
		checkHTML(t, tc.name, rec, `<input id="email" name="email" type="email" value="`+strings.TrimSpace(tc.values.Get("email"))+`"`, invitesNavCurrent)
		for field, err := range map[string]string{"email": tc.email, "roles": tc.roles} {
			if got := strings.Contains(rec.Body.String(), `id="`+field+`-error"`); got != (err != "") {
				t.Errorf("%s: the %s's error: %t, want %t", tc.name, field, got, err != "")
			}
			if err != "" && !contains(rec, err) {
				t.Errorf("%s: the page doesn't show the %s's error %q", tc.name, field, err)
			}
		}
		if tc.roles != "" {
			checkHTML(t, tc.name, rec, `<fieldset class="min-w-0" aria-describedby="roles-error">`)
		}
		checkGrantBoxes(t, api, tc.name, rec, tc.grants, tc.checked)
	}
	if n := len(api.invites); n != 2 {
		t.Errorf("after the refused invites: %d invites, want 2", n)
	}

	// A project whose members Mia no longer manages, and a viewer who may
	// no longer invite, can't be helped with the form: the page says
	// what's needed.
	mia := signedInAs(t, api, managerEmail)
	checkPage(t, "a project whose members Mia may not manage", mia.postValues("/admin/invites/new", inviteValues(t, api, "ann@lab.test", "viewer in Genomics")),
		http.StatusForbidden, "Not allowed", "The operation requires the permission members.manage.")
	n := len(callsOf(api, http.MethodPost, "/invites"))
	checkPage(t, "POST /admin/invites/new, as a member", signedInAs(t, api, memberEmail).postValues("/admin/invites/new", inviteValues(t, api, "ann@lab.test", "admin")),
		http.StatusForbidden, "Not allowed", invitesNotAllowed)
	if len(callsOf(api, http.MethodPost, "/invites")) != n {
		t.Error("POST /admin/invites/new, as a member: a call of the API, want none")
	}
}

func TestChangeInvite(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withInvitesLab(api)
	ann := api.addInvite("ann@lab.test", adminEmail, sentRecently(), fakeGrant{project: lab.id, role: "viewer"})
	cy := api.addInvite("cy@lab.test", adminEmail, fakeCreated, fakeGrant{project: lab.id, role: "viewer"})
	eve := api.addInvite("eve@lab.test", managerEmail, sentRecently(), fakeGrant{project: lab.id, role: "viewer"})
	admin := signedInAs(t, api, adminEmail)
	resend, revoke := "/admin/invites/"+ann.id+"/resend", "/admin/invites/"+ann.id+"/revoke"

	// The rows of pending invites have Resend and Revoke, named for screen
	// readers by the invite's address, which post the list's status.
	rec := admin.get("/admin/invites?status=pending")
	checkHTML(t, "GET /admin/invites?status=pending", rec,
		`<td class="py-0 text-right whitespace-nowrap"><div class="flex justify-end"><form method="post" action="`+resend+`">`+
			`<input type="hidden" name="status" value="pending"><button type="submit" class="btn btn-sm btn-ghost">Resend<span class="sr-only"> the invite to ann@lab.test</span></button></form>`+
			`<form method="post" action="`+revoke+`"><input type="hidden" name="status" value="pending">`+
			`<button type="submit" class="btn btn-sm btn-danger-ghost">Revoke<span class="sr-only"> the invite to ann@lab.test</span></button></form></div></td>`)
	checkHTML(t, "GET /admin/invites", admin.get("/admin/invites"), `<form method="post" action="`+resend+`"><button type="submit"`)

	// Resend emails a new link, which replaces the old one, and the browser
	// goes back to the list, with its status.
	token := ann.token
	checkRedirect(t, "resend", admin.post(resend, map[string]string{"status": "pending"}), "/admin/invites?status=pending")
	if ann.token == token || ann.resent != 1 {
		t.Errorf("resend: the token %s, resent %d times, want a new token, resent once", ann.token, ann.resent)
	}
	checkPage(t, "the list, after resend", admin.get("/admin/invites?status=pending"), http.StatusOK,
		"Invite resent.", "Its new link works for 7 days. The link of the earlier email no longer works.")

	// Once the API's limit is reached, the list says when to try again.
	for range fakeMaxResends - 1 {
		admin.post(resend, nil)
	}
	rec = admin.post(resend, map[string]string{"status": "pending"})
	checkPage(t, "resend, too often", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 5 hours.")
	checkHTML(t, "resend, too often", rec, invitesNavCurrent, statusSwitch("Pending"), `<input type="hidden" name="next" value="/admin/invites?status=pending">`)
	checkInviteRows(t, "resend, too often", rec, []listedInvite{
		{"ann@lab.test", []string{"viewer in Lab"}, statusPending, "Pending", ann.expires, true},
		{"eve@lab.test", []string{"viewer in Lab"}, statusPending, "Pending", eve.expires, true},
	})
	if got := rec.Header().Get("Retry-After"); got != "17280" {
		t.Errorf("resend, too often: Retry-After %q, want 17280", got)
	}

	// Revoke: the link no longer works.
	checkRedirect(t, "revoke", admin.post(revoke, nil), "/admin/invites")
	if c := callsOf(api, http.MethodDelete, "/invites/"+ann.id); len(c) != 1 || ann.status != "revoked" {
		t.Errorf("revoke: %d calls of DELETE, and the status %s, want 1, and revoked", len(c), ann.status)
	}
	checkPage(t, "the list, after revoke", admin.get("/admin/invites"), http.StatusOK, "Invite revoked.", "Its link no longer works.")

	// An invite that's no longer pending, as another admin's change, or its
	// link's expiry, may have made it, or that's gone, can't change: the
	// list says so.
	for _, target := range []string{revoke, resend, "/admin/invites/" + cy.id + "/resend", "/admin/invites/inv-9999/revoke"} {
		checkRedirect(t, target, admin.post(target, map[string]string{"status": "expired"}), "/admin/invites?status=expired")
		checkPage(t, "the list, after "+target, admin.get("/admin/invites?status=expired"), http.StatusOK,
			"That invite is no longer pending.", "It's been accepted or revoked, or it has expired, so it can't be resent or revoked.")
	}

	// A status that the list doesn't have sends the browser to every
	// invite.
	checkRedirect(t, "resend, with another status", admin.post("/admin/invites/"+eve.id+"/resend", map[string]string{"status": "/evil"}), "/admin/invites")

	// The API fails: the list says so, at the list's path.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, "/invites/"+eve.id), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post("/admin/invites/"+eve.id+"/revoke", nil)
	checkPage(t, "revoke, failing", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "revoke, failing", rec, statusSwitch("All"), `<input type="hidden" name="next" value="/admin/invites">`)
	if eve.status != "pending" {
		t.Errorf("revoke, failing: the status %s, want pending", eve.status)
	}

	// A member may not.
	member := signedInAs(t, api, memberEmail)
	n := len(api.calls)
	for _, target := range []string{"/admin/invites/" + eve.id + "/resend", "/admin/invites/" + eve.id + "/revoke"} {
		checkPage(t, target+", as a member", member.post(target, nil), http.StatusForbidden, "Not allowed", invitesNotAllowed)
	}
	for _, c := range api.calls[n:] {
		if strings.HasPrefix(c.path, apiPath+"/invites") {
			t.Errorf("POST, as a member: the call of %s %s, want none of the invites", c.method, c.path)
		}
	}
}

func TestAcceptInvite(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withInvitesLab(api)
	sent := sentRecently()
	ann := api.addInvite("ann@lab.test", adminEmail, sent, fakeGrant{project: lab.id, role: "viewer"}, fakeGrant{role: "project-creator"})
	guest := newBrowser(t, Config{}, api, nil)

	// The link of the invite's email opens a page whose script posts the
	// link's token.
	rec := guest.get("/accept-invite")
	checkPage(t, "GET /accept-invite", rec, http.StatusOK, "To accept an invite, open the link in its email.", "Opening your invite…")
	checkHTML(t, "GET /accept-invite", rec, `<title>Accept invite · myLab</title>`, `<h1 class="text-heading-04">Accept invite</h1>`,
		`<fragment-token hidden><form method="post" action="/accept-invite"><input type="hidden" name="token"> <input type="hidden" name="next" value="/">`)

	// The post shows the invite: who sent it, to which address, with which
	// roles, until when, with the form that accepts it, which has the
	// token.
	rec = guest.post("/accept-invite", map[string]string{"token": ann.token, "next": "/"})
	checkPage(t, "POST /accept-invite", rec, http.StatusOK,
		adminName+" invited you to myLab. Accepting creates your user, with the roles below, and signs you in.")
	checkHTML(t, "POST /accept-invite", rec,
		`<form method="post" action="/accept-invite/accept" class="panel space-y-8 p-4"><input type="hidden" name="token" value="`+ann.token+`">`,
		`<dt class="label">Email</dt><dd class="text-body-compact-01 wrap-anywhere">ann@lab.test</dd>`,
		`<dt class="label">Roles</dt><dd><span class="flex flex-wrap gap-1"><span class="tag">project-creator</span><span class="tag">viewer in Lab</span></span></dd>`,
		`<dt class="label">Expires (UTC)</dt><dd class="font-mono text-code-02"><time datetime="`+ann.expires.Format(time.RFC3339)+`">`+formatTime(ann.expires)+`</time></dd>`,
		`<input id="display-name" name="display_name" type="text" value="" class="field" autocomplete="name" required aria-describedby="display-name-hint">`,
		`<button type="submit" class="btn btn-primary">Accept invite</button>`,
		`<input type="hidden" name="next" value="/accept-invite">`,
		// A link that's pasted into the address bar, which changes only the
		// fragment, opens its invite too.
		`<fragment-token hidden><form method="post" action="/accept-invite">`)
	for _, text := range []string{"signed in as", "/sign-in/link"} {
		if strings.Contains(rec.Body.String(), text) {
			t.Errorf("POST /accept-invite: the page has %s, want it only on others", text)
		}
	}

	// A signed-in user learns that accepting signs them out.
	member := signedInAs(t, api, memberEmail)
	checkPage(t, "POST /accept-invite, signed in", member.post("/accept-invite", map[string]string{"token": ann.token}), http.StatusOK,
		"You're signed in as member@lab.test.", "Accepting the invite signs you out, and in as its new user.")

	// A link that doesn't work says so, and offers a sign-in link instead,
	// for whoever accepted it.
	for name, token := range map[string]string{"a link that doesn't work": "mli_nope", "no token": ""} {
		rec := guest.post("/accept-invite", map[string]string{"token": token})
		checkPage(t, name, rec, http.StatusUnprocessableEntity, "This invite link doesn't work.", "Sign in with a link by email",
			"Get an email with a link that signs you in. It works once, for 15 minutes.")
		checkHTML(t, name, rec, `<form method="post" action="/sign-in/link" class="panel space-y-8 p-4">`,
			`<input id="link-email" name="email" type="email" value="" class="field" autocomplete="email" required>`,
			`<button type="submit" class="btn btn-primary">Email me a link</button>`,
			`<fragment-token hidden><form method="post" action="/accept-invite">`)
		for _, text := range []string{"/accept-invite/accept", "open the link in its email"} {
			if strings.Contains(rec.Body.String(), text) {
				t.Errorf("%s: the page has %s", name, text)
			}
		}
	}

	// Too many tries, or the API's failure: the page says so.
	rec = guest.post("/accept-invite", map[string]string{"token": limitedInvite})
	checkPage(t, "POST /accept-invite, too often", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.",
		"To accept an invite, open the link in its email.")
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("POST /accept-invite, too often: Retry-After %q, want 42", got)
	}
	checkPage(t, "POST /accept-invite, failing", guest.post("/accept-invite", map[string]string{"token": brokenInvite}), http.StatusInternalServerError,
		"Something went wrong.", "req-internal")

	// Accepting takes a display name: the form shows the invite again, with
	// the error.
	rec = guest.post("/accept-invite/accept", map[string]string{"token": ann.token, "display_name": " "})
	checkPage(t, "accept, without a name", rec, http.StatusUnprocessableEntity, "Invite not accepted.", "Fix the error below and try again.",
		"Display name is empty.", adminName+" invited you to myLab.")
	checkHTML(t, "accept, without a name", rec, `<input type="hidden" name="token" value="`+ann.token+`">`, `name="display_name" type="text" value=" "`)
	if ann.status != "pending" {
		t.Errorf("accept, without a name: the status %s, want pending", ann.status)
	}

	// Accepting creates the user, who holds the invite's roles, and signs
	// them in, and sends the browser home, which says how to sign in next
	// time.
	rec = guest.post("/accept-invite/accept", map[string]string{"token": ann.token, "display_name": "Ann Invitee"})
	checkRedirect(t, "accept", rec, "/")
	if s := api.sessions[guest.cookies[sessionCookie]]; s == nil || s.email != "ann@lab.test" || s.method != "invite" {
		t.Errorf("accept: the session %+v, want Ann's, of the method invite", s)
	}
	if u := api.users["ann@lab.test"]; u.displayName != "Ann Invitee" || !u.creator || !slices.Equal(lab.roles["ann@lab.test"], []string{"viewer"}) {
		t.Errorf("accept: the user %+v, with the roles %v in Lab, want Ann Invitee, a project-creator, and a viewer of Lab", u, lab.roles["ann@lab.test"])
	}
	checkPage(t, "GET /, after accept", guest.get("/"), http.StatusOK, "Invite accepted.", "You're signed in. Next time, sign in with a link by email.")

	// The link works once.
	checkPage(t, "accept, again", newBrowser(t, Config{}, api, nil).post("/accept-invite/accept", map[string]string{"token": ann.token, "display_name": "Ann"}),
		http.StatusUnprocessableEntity, "This invite link doesn't work.", "Sign in with a link by email")

	// An address that's a user's by now: the page offers a sign-in link.
	bo := api.addInvite("bo@lab.test", adminEmail, sent, fakeGrant{project: lab.id, role: "viewer"})
	api.addUser("bo@lab.test", "Bo", "")
	rec = newBrowser(t, Config{}, api, nil).post("/accept-invite/accept", map[string]string{"token": bo.token, "display_name": "Bo"})
	checkPage(t, "accept, as a user", rec, http.StatusConflict, "You have an account already.", "Sign in with a link by email")
	if bo.status != "pending" {
		t.Errorf("accept, as a user: the status %s, want pending", bo.status)
	}

	// A signed-in user who accepts is signed out, and in as the new user.
	// Mia no longer manages Lab's members, so the new user doesn't hold
	// the roles in Lab that she granted, and the notice says so.
	cy := api.addInvite("cy@lab.test", managerEmail, sent,
		fakeGrant{role: inviterRole}, fakeGrant{project: lab.id, role: "viewer"}, fakeGrant{project: lab.id, role: managerRole})
	lab.roles[managerEmail] = []string{"viewer"}
	old := member.cookies[sessionCookie]
	checkRedirect(t, "accept, signed in", member.post("/accept-invite/accept", map[string]string{"token": cy.token, "display_name": "Cy"}), "/")
	if _, ok := api.sessions[old]; ok || member.cookies[sessionCookie] == old {
		t.Error("accept, signed in: the old session goes on, want it ended, and the browser in the new one")
	}
	checkPage(t, "GET /, after accept, without some roles", member.get("/"), http.StatusOK,
		"Invite accepted, without some of its roles.",
		"You're signed in, but whoever invited you can no longer grant member-manager in the project Lab and viewer in the project Lab, so you don't hold them. Next time, sign in with a link by email.")
	if u := api.users["cy@lab.test"]; !slices.Equal(u.platformRoles, []string{inviterRole}) || len(lab.roles["cy@lab.test"]) > 0 {
		t.Errorf("accept, without some roles: the user %+v, with the roles %v in Lab, want an inviter only", u, lab.roles["cy@lab.test"])
	}

	// The API fails: the form shows the invite again, with the notice.
	dee := api.addInvite("dee2@lab.test", adminEmail, sent, fakeGrant{project: lab.id, role: "viewer"})
	rec = newBrowser(t, Config{}, failing(api, http.MethodPost, "/invites/accept"), nil).
		post("/accept-invite/accept", map[string]string{"token": dee.token, "display_name": "Dee"})
	checkPage(t, "accept, failing", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal", adminName+" invited you to myLab.")
	checkHTML(t, "accept, failing", rec, `name="display_name" type="text" value="Dee"`, `<input type="hidden" name="next" value="/accept-invite">`)
}

func TestAcceptedNotice(t *testing.T) {
	grant := func(role, project string) inviteGrant {
		if project == "" {
			return inviteGrant{RoleName: role}
		}
		return inviteGrant{RoleName: role, ProjectName: &project}
	}
	const next = " Next time, sign in with a link by email."
	for _, tc := range []struct {
		dropped []inviteGrant
		kind    noticeKind
		title   string
		message string
	}{
		{nil, noticeSuccess, "Invite accepted.", "You're signed in." + next},
		{
			[]inviteGrant{grant("admin", "")}, noticeWarning, "Invite accepted, without some of its roles.",
			"You're signed in, but whoever invited you can no longer grant admin on the platform, so you don't hold it." + next,
		},
		{
			[]inviteGrant{grant("admin", ""), grant("owner", "Lab"), grant("viewer", "Genomics")}, noticeWarning, "Invite accepted, without some of its roles.",
			"You're signed in, but whoever invited you can no longer grant admin on the platform, owner in the project Lab and viewer in the project Genomics, so you don't hold them." + next,
		},
		{
			[]inviteGrant{grant("admin", ""), grant("owner", "Lab"), grant("viewer", "Genomics"), grant("viewer", "Lab")}, noticeWarning,
			"Invite accepted, without some of its roles.",
			"You're signed in, but whoever invited you can no longer grant admin on the platform, owner in the project Lab and 2 more, so you don't hold them." + next,
		},
	} {
		got := acceptedNotice(tc.dropped, false)
		if got.kind != tc.kind || got.title != tc.title || got.message != tc.message {
			t.Errorf("acceptedNotice of %d grants: %s %q %q, want %s %q %q", len(tc.dropped), got.kind.name, got.title, got.message, tc.kind.name, tc.title, tc.message)
		}
	}
}
