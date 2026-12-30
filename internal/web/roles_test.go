package web

import (
	"encoding/json"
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

// The HTML of the roles' pages: the list's Create role, and the side
// navigation's Administration section, with Roles current.
const (
	createRoleLink  = `<a href="/admin/roles/new" class="btn btn-primary">Create role</a>`
	adminNavTitle   = `<p id="nav-administration" class="sidenav-title">Administration</p>`
	rolesNavCurrent = `<a href="/admin/roles" class="sidenav-link" aria-current="page">`
)

// The permissions of the fake's catalog that a role's form has a checkbox
// for, in order: every project permission, and every platform one but
// roles.manage, which only the built-in admin role holds.
var (
	projectBoxes = []string{
		"project.read", "project.update", "project.delete", "members.read", "members.manage", "audit.read",
		"ssh_keys.read", "ssh_keys.create", "ssh_keys.update", "ssh_keys.delete",
		"servers.read", "servers.create", "servers.update", "servers.delete", "servers.exec",
		"registries.read", "registries.create", "registries.update", "registries.delete",
		"variables.read", "variables.read_values", "variables.create", "variables.update", "variables.delete",
		"playbooks.read", "playbooks.create", "playbooks.update", "playbooks.delete",
		"playbook_runs.read", "playbook_runs.execute", "playbook_runs.cancel", "jobs.read", "jobs.manage", "join_tokens.manage", "workers.read", "workers.manage",
		"stacks.read", "stacks.create", "stacks.update", "stacks.delete", "stacks.undeploy",
		"deployments.read", "deployments.create", "deployments.cancel", "monitoring.read", "logs.read",
		"container_sessions.create", "container_sessions.manage", "webhooks.manage",
		"namespaces.read", "namespaces.manage",
		"resources.read", "resources.create", "resources.update", "resources.delete", "resources.undeploy",
		"alerts.read", "alerts.checks.manage", "git_bindings.manage", "notes.read", "notes.manage",
	}
	platformBoxes = []string{"projects.create", "users.read", "users.invite", "users.manage", "roles.read", "audit.read_all",
		"platform_notes.read", "platform_notes.manage", "settings.read"}
)

// postValues posts values, whose fields may repeat, as a role's
// permissions do, to target.
func (b *browser) postValues(target string, values url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.do(postForm(b.t, target, values))
}

// roleValues returns the values of a role's form: its name, its
// description, and the permissions that it checks.
func roleValues(name, description string, perms ...string) url.Values {
	return url.Values{"name": {name}, "description": {description}, "permissions": perms}
}

// permissionBox matches the checkbox of a permission in a role's form: its
// value, and " checked" if it's checked.
var permissionBox = regexp.MustCompile(`<input id="permission-[^"]+" name="permissions" value="([^"]+)" type="checkbox" class="peer checkbox"( checked)?`)

// checkCheckboxes checks that rec's role form has a checkbox for each
// permission of all, in order, and that those of checked are checked.
func checkCheckboxes(t *testing.T, name string, rec *httptest.ResponseRecorder, all, checked []string) {
	t.Helper()
	var gotAll, gotChecked []string
	for _, m := range permissionBox.FindAllStringSubmatch(rec.Body.String(), -1) {
		gotAll = append(gotAll, m[1])
		if m[2] != "" {
			gotChecked = append(gotChecked, m[1])
		}
	}
	if !slices.Equal(gotAll, all) || !slices.Equal(gotChecked, checked) {
		t.Errorf("%s: the checkboxes %v, with %v checked; want %v, with %v checked", name, gotAll, gotChecked, all, checked)
	}
}

// shownPermission matches the name of a permission, as a role's page shows
// it.
var shownPermission = regexp.MustCompile(`<span class="font-mono text-code-02 wrap-anywhere">([^<]+)</span>`)

// shownPermissions returns the names of the permissions that rec's page
// shows, in order.
func shownPermissions(rec *httptest.ResponseRecorder) []string {
	var names []string
	for _, m := range shownPermission.FindAllStringSubmatch(rec.Body.String(), -1) {
		names = append(names, m[1])
	}
	return names
}

// callsOf returns the UI's calls of method to path.
func callsOf(api *fakeAPI, method, path string) []fakeCall {
	var calls []fakeCall
	for _, c := range api.callsTo(path) {
		if c.method == method {
			calls = append(calls, c)
		}
	}
	return calls
}

// lastBodyOf returns the body of the UI's last call of method to path, as
// the JSON of each of its fields, which tells an empty list from null, and
// a field that's missing from either.
func lastBodyOf(t *testing.T, api *fakeAPI, method, path string) map[string]string {
	t.Helper()
	calls := callsOf(api, method, path)
	if len(calls) == 0 {
		t.Fatalf("no call of %s to %s", method, path)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(calls[len(calls)-1].body), &body); err != nil {
		t.Fatalf("the body of the call of %s to %s: %v", method, path, err)
	}
	fields := map[string]string{}
	for name, value := range body {
		fields[name] = string(value)
	}
	return fields
}

func TestRolesSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{}, api, nil)
	role := rolePath(api.roleNamed("viewer").id)
	for _, target := range []string{"/admin/roles", "/admin/roles/new", "/admin/roles/new?scope=platform", role, role + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for _, target := range []string{"/admin/roles/new", role, role + "/delete"} {
		checkRedirect(t, "POST "+target+", signed out", b.postValues(target, roleValues("deployer", "", "project.read")), "/sign-in")
	}
	if len(api.roles) != 5 || api.roleNamed("viewer") == nil || api.roleNamed("deployer") != nil {
		t.Errorf("the posts of a browser that isn't signed in changed the roles: %d, want the 5", len(api.roles))
	}
}

func TestRoleList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	admin := signedInAs(t, api, adminEmail)

	// An admin sees every role, of both scopes, in the API's order, which
	// the page reads over its pages, and may create one.
	calls := len(api.callsTo("/roles"))
	rec := admin.get("/admin/roles")
	checkPage(t, "GET /admin/roles, as an admin", rec, http.StatusOK)
	checkHTML(t, "GET /admin/roles, as an admin", rec,
		// The text of a page's template is its HTML.
		"A role is a set of permissions. Platform roles apply on the whole platform, and project roles in the projects that they're granted in.",
		`<title>Roles · myLab</title>`, `<h1 class="text-heading-04">Roles</h1>`, createRoleLink, adminNavTitle, rolesNavCurrent,
		`<th scope="col" class="min-w-48">Name</th>`)
	if n := len(api.callsTo("/roles")) - calls; n != 3 {
		t.Errorf("GET /admin/roles: %d calls of the list, want 3, for its 6 roles, 2 a page", n)
	}
	want := [][]string{
		{"admin", "Platform", "Built-in", "14"},
		{"project-creator", "Platform", "Default", "1"},
		{"owner", "Project", "Built-in", "61"},
		{"maintainer", "Project", "Default", "7"},
		{"viewer", "Project", "Default", "2"},
		{readerRole, "Platform", "Custom", "1"},
	}
	rows := tableRows(rec)
	if len(rows) != len(want) {
		t.Fatalf("GET /admin/roles: %d roles, want %d", len(rows), len(want))
	}
	for i, w := range want {
		cells := []string{
			`<td class="wrap-anywhere"><a href="` + rolePath(api.roleNamed(w[0]).id) + `" class="link">` + w[0] + `</a></td>`,
			`<td class="whitespace-nowrap">` + w[1] + `</td><td class="whitespace-nowrap">` + w[2] + `</td><td class="whitespace-nowrap">` + w[3] + `</td>`,
		}
		for _, cell := range cells {
			if !strings.Contains(rows[i], cell) {
				t.Errorf("GET /admin/roles: role %d doesn't contain %s", i+1, cell)
			}
		}
	}

	// The holder of roles.read alone sees them, without Create role.
	rec = signedInAs(t, api, readerEmail).get("/admin/roles")
	checkPage(t, "GET /admin/roles, as a reader", rec, http.StatusOK)
	checkHTML(t, "GET /admin/roles, as a reader", rec, adminNavTitle, rolesNavCurrent)
	if strings.Contains(rec.Body.String(), `href="/admin/roles/new"`) || len(tableRows(rec)) != len(want) {
		t.Errorf("GET /admin/roles, as a reader: Create role, or %d roles, want the %d without it", len(tableRows(rec)), len(want))
	}

	// A member may not see them: the page says what it takes, and the side
	// navigation has no Administration section, there or on their other
	// pages.
	member := signedInAs(t, api, memberEmail)
	rec = member.get("/admin/roles")
	checkPage(t, "GET /admin/roles, as a member", rec, http.StatusForbidden, "Not allowed", rolesNotAllowed)
	for name, rec := range map[string]*httptest.ResponseRecorder{"/admin/roles": rec, "/": member.get("/")} {
		if strings.Contains(rec.Body.String(), "Administration") || strings.Contains(rec.Body.String(), `href="/admin/roles"`) {
			t.Errorf("GET %s, as a member: the Administration section, want it only for those who may see the roles", name)
		}
	}
	checkHTML(t, "GET /, as an admin", admin.get("/"), adminNavTitle, `<a href="/admin/roles" class="sidenav-link">`)

	// A list that the API fails is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/roles"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET /admin/roles when the list fails", fails.get("/admin/roles"), http.StatusInternalServerError,
		"Something went wrong", "req-internal")
}

func TestNewRoleForm(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	b := signedInAs(t, api, adminEmail)

	// A project role is the default, and holds project.read until the
	// form says otherwise.
	for _, target := range []string{"/admin/roles/new", "/admin/roles/new?scope=project", "/admin/roles/new?scope=nonsense"} {
		rec := b.get(target)
		name := "GET " + target
		checkPage(t, name, rec, http.StatusOK,
			"What the role allows in the project that it's granted in. Sensitive permissions are root-equivalent or destructive: no other permission implies them, and their denials are audited.",
			"Optional. Up to 1,000 characters.", "See the project. Every project role includes it.",
			"A project role is granted in one project; a platform role on the whole platform. The scope can't change once the role exists. Switching it clears the form.")
		checkHTML(t, name, rec,
			"Once the role exists, it can be granted: a platform role to users, and a project role to a project's members.",
			`<p id="scope-label" class="label">Scope</p>`,
			`<div role="group" aria-labelledby="scope-label" aria-describedby="scope-hint" class="switch">`,
			`<title>Create role · myLab</title>`,
			`<form method="post" action="/admin/roles/new?scope=project"`,
			`<a href="/admin/roles/new?scope=project" class="flex-1" aria-current="page">Project</a>`,
			`<a href="/admin/roles/new?scope=platform" class="flex-1">Platform</a>`,
			nameFieldPrefix+`" class="field" autocomplete="off" required aria-describedby="name-hint">`,
			descriptionPrefix+"</textarea>",
			`<fieldset class="min-w-0" aria-describedby="permissions-hint">`,
			`<legend class="text-heading-compact-01">SSH keys</legend>`,
			`<legend class="text-heading-compact-01">Playbook runs</legend>`,
			`<legend class="text-heading-compact-01">Audit log</legend>`,
			`<span class="font-mono text-code-02 wrap-anywhere">project.delete</span> <span class="tag tag-sm">Sensitive</span>`,
			`<a href="/admin/roles" class="btn btn-secondary">Cancel</a>`,
			`<button type="submit" class="btn btn-primary">Create role</button>`,
			rolesNavCurrent)
		checkCheckboxes(t, name, rec, projectBoxes, []string{"project.read"})
	}

	// A platform role holds nothing until the form says so, and may hold
	// none of roles.manage, platform_playbooks.manage,
	// platform_variables.manage and settings.manage, the last three the
	// only platform permissions that are sensitive, which the form shows
	// without a checkbox.
	rec := b.get("/admin/roles/new?scope=platform")
	checkPage(t, "GET the platform's form", rec, http.StatusOK,
		"What the role allows on the whole platform.", "Create, update and delete roles. Only the built-in admin role holds it.")
	checkHTML(t, "GET the platform's form", rec,
		`<form method="post" action="/admin/roles/new?scope=platform"`,
		`<a href="/admin/roles/new?scope=project" class="flex-1">Project</a>`,
		`<a href="/admin/roles/new?scope=platform" class="flex-1" aria-current="page">Platform</a>`,
		`<span class="font-mono text-code-02 wrap-anywhere">roles.manage</span>`,
		`<input type="hidden" name="next" value="/admin/roles/new?scope=platform">`)
	checkCheckboxes(t, "GET the platform's form", rec, platformBoxes, nil)
	if n := strings.Count(rec.Body.String(), "Sensitive"); n != 3 {
		t.Errorf("GET the platform's form: %d Sensitive tags, want 3", n)
	}
	for _, name := range []string{"platform_playbooks.manage", "platform_variables.manage"} {
		checkHTML(t, "GET the platform's form", rec,
			`<span class="font-mono text-code-02 wrap-anywhere">`+name+`</span> <span class="tag tag-sm">Sensitive</span>`)
	}

	// Only an admin may create a role: the page says what it takes.
	for name, email := range map[string]string{"a reader": readerEmail, "a member": memberEmail} {
		checkPage(t, "GET /admin/roles/new, as "+name, signedInAs(t, api, email).get("/admin/roles/new"), http.StatusForbidden,
			"Not allowed", createRoleNotAllowed)
	}

	// A catalog that the API fails is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/permissions"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET /admin/roles/new when the catalog fails", fails.get("/admin/roles/new"), http.StatusInternalServerError,
		"Something went wrong", "req-internal")
}

func TestCreateRole(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	b := signedInAs(t, api, adminEmail)

	// A project role: the API gets the scope of the form's ?scope=, the
	// permissions in the form's order, each once, and the description with
	// the line breaks of the browser's post as LF.
	rec := b.postValues("/admin/roles/new?scope=project",
		roleValues("deployer", "Deploys.\r\nNightly.", "project.read", "ssh_keys.read", "playbook_runs.execute", "ssh_keys.read"))
	deployer := api.roleNamed("deployer")
	if deployer == nil {
		t.Fatalf("POST /admin/roles/new: no role deployer; status %d", rec.Code)
	}
	checkRedirect(t, "POST /admin/roles/new", rec, rolePath(deployer.id))
	want := map[string]string{
		"name": `"deployer"`, "description": `"Deploys.\nNightly."`, "scope": `"project"`,
		"permissions": `["project.read","ssh_keys.read","playbook_runs.execute"]`,
	}
	if got := lastBodyOf(t, api, http.MethodPost, "/roles"); !maps.Equal(got, want) {
		t.Errorf("POST /admin/roles/new: the API got %v, want %v", got, want)
	}
	rec = b.get(rolePath(deployer.id))
	checkPage(t, "GET the role after it", rec, http.StatusOK, "Role created.", "Custom", "An admin created it.")
	checkHTML(t, "GET the role after it", rec, nameFieldPrefix+`deployer"`, descriptionPrefix+"Deploys.\nNightly.</textarea>")
	checkCheckboxes(t, "GET the role after it", rec, projectBoxes, []string{"project.read", "ssh_keys.read", "playbook_runs.execute"})

	// A platform role, whose description is the longest, 1,000
	// characters of 4 bytes each.
	long := strings.Repeat("😀", maxRoleDescription)
	rec = b.postValues("/admin/roles/new?scope=platform", roleValues("auditor", long, "users.read", "audit.read_all"))
	if auditor := api.roleNamed("auditor"); auditor == nil || auditor.scope != "platform" || auditor.description != long {
		t.Fatalf("POST the platform's form: the role %+v, want auditor, a platform role, with the longest description; status %d", auditor, rec.Code)
	}
	checkRedirect(t, "POST the platform's form", rec, rolePath(api.roleNamed("auditor").id))
	if got := lastBodyOf(t, api, http.MethodPost, "/roles")["scope"]; got != `"platform"` {
		t.Errorf("POST the platform's form: the API got the scope %s, want platform", got)
	}

	count := len(api.roles)
	for _, tc := range []struct {
		name, target string
		values       url.Values
		status       int
		texts        []string
		// checked are the permissions that the form keeps checked, and
		// html what else it has.
		checked []string
		html    []string
	}{
		{"no permissions", "/admin/roles/new?scope=platform", roleValues("empty", "Kept."), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "Fix the error below and try again.", "Choose at least one permission."}, nil,
			[]string{
				`<fieldset class="min-w-0" aria-describedby="permissions-error">`,
				`<p id="permissions-error" class="error flex items-start gap-2">`,
			}},
		{"a project role without project.read", "/admin/roles/new", roleValues("reader-2", "Kept.", "members.read"), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "Fix the error below and try again.", "A project role must hold project.read."}, []string{"members.read"},
			[]string{`<fieldset class="min-w-0" aria-describedby="permissions-error">`}},
		{"every field at fault", "/admin/roles/new", roleValues("Bad Name", long+"!"), http.StatusUnprocessableEntity,
			[]string{
				"Role not created.", "Fix the errors below and try again.",
				"Name must be 2 to 63 lowercase letters, digits and hyphens, starting with a letter.",
				"Description must be at most 1,000 characters.", "Choose at least one permission.",
			}, nil,
			[]string{`aria-invalid="true" aria-describedby="name-error"`, `aria-invalid="true" aria-describedby="description-error"`}},
		{"a description with a control character", "/admin/roles/new", roleValues("beeper", "Kept.\a", "project.read"), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "Fix the error below and try again.", "Description has a control character other than a tab or a line break."},
			[]string{"project.read"}, nil},
		{"a name that's taken", "/admin/roles/new", roleValues("viewer", "Kept.", "project.read"), http.StatusConflict,
			[]string{"Role not created.", "Fix the error below and try again.", "Name is taken."}, []string{"project.read"}, nil},
		// The form can't post the API's other refusals, which a crafted post
		// can: the notice says why.
		{"roles.manage", "/admin/roles/new?scope=platform", roleValues("manager", "Kept.", "roles.read", "roles.manage"), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "A permission is restricted to the built-in admin role."}, []string{"roles.read"}, nil},
		{"a platform permission", "/admin/roles/new", roleValues("mixed", "Kept.", "project.read", "users.read"), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "A permission isn't of the role's scope."}, []string{"project.read"}, nil},
		{"a permission that isn't in the catalog", "/admin/roles/new", roleValues("unknown", "Kept.", "project.read", "nope.read"), http.StatusUnprocessableEntity,
			[]string{"Role not created.", "A permission isn't in the catalog."}, []string{"project.read"}, nil},
	} {
		name := "POST /admin/roles/new with " + tc.name
		rec := b.postValues(tc.target, tc.values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		// The form keeps what was posted, of the scope that it posted.
		scope, boxes := scopeProject, projectBoxes
		if strings.HasSuffix(tc.target, "?scope=platform") {
			scope, boxes = scopePlatform, platformBoxes
		}
		checkHTML(t, name, rec, append(tc.html,
			nameFieldPrefix+tc.values.Get("name")+`"`, "\n"+tc.values.Get("description")+"</textarea>",
			`<form method="post" action="`+newRolePath(scope)+`"`)...)
		checkCheckboxes(t, name, rec, boxes, tc.checked)
		if len(api.roles) != count {
			t.Errorf("%s: a role was created", name)
		}
	}
	if got := lastBodyOf(t, api, http.MethodPost, "/roles")["permissions"]; got != `["project.read","nope.read"]` {
		t.Errorf("the last POST: the API got the permissions %s", got)
	}
	// The API gets an empty list, not null, for no permissions.
	for _, c := range callsOf(api, http.MethodPost, "/roles") {
		if strings.Contains(c.body, `"permissions":null`) {
			t.Errorf("POST /admin/roles/new: the API got %s, want a list of permissions", c.body)
		}
	}

	// An error that isn't the form's is the API's notice, and the form
	// keeps what was posted.
	fails := newBrowser(t, Config{}, failing(api, http.MethodPost, "/roles"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.postValues("/admin/roles/new", roleValues("broken", "Kept.", "project.read", "audit.read"))
	checkPage(t, "POST /admin/roles/new when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkCheckboxes(t, "POST /admin/roles/new when the API fails", rec, projectBoxes, []string{"project.read", "audit.read"})

	// Only an admin may create a role: the API refuses the others' posts.
	for name, email := range map[string]string{"a reader": readerEmail, "a member": memberEmail} {
		rec := signedInAs(t, api, email).postValues("/admin/roles/new", roleValues("mine", "", "project.read"))
		checkPage(t, "POST /admin/roles/new, as "+name, rec, http.StatusForbidden,
			"Not allowed", "The operation requires the permission roles.manage.", "req-permission_denied")
	}
	if len(api.roles) != count {
		t.Errorf("the posts that failed created %d roles", len(api.roles)-count)
	}
}

func TestShowRole(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	admin := signedInAs(t, api, adminEmail)
	maintainer := api.roleNamed("maintainer")
	page := rolePath(maintainer.id)

	// An admin gets the form of a role that isn't built in, with the
	// permissions that it holds checked.
	rec := admin.get(page)
	checkPage(t, "GET a default role", rec, http.StatusOK,
		"Changes apply at once to everyone who holds the role.",
		"The scope can't change once the role exists.",
		"The master created it at its first startup, and admins may change or delete it.")
	checkHTML(t, "GET a default role", rec,
		"Only a role that no one holds, and that no pending invite gives, can be deleted. It can't be undone.",
		`<title>maintainer · myLab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">maintainer</h1>`,
		`<form method="post" action="`+page+`"`,
		`<dd class="text-body-compact-01 wrap-anywhere">Project</dd>`,
		`<dd class="text-body-compact-01 wrap-anywhere">Default</dd>`,
		nameFieldPrefix+`maintainer"`,
		descriptionPrefix+maintainer.description+"</textarea>",
		`<button type="submit" class="btn btn-primary">Save</button>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete role</a>`,
		rolesNavCurrent)
	checkCheckboxes(t, "GET a default role", rec, projectBoxes, fakeProjectPermissions["maintainer"])
	if strings.Contains(rec.Body.String(), `aria-labelledby="scope-label"`) {
		t.Error("GET a default role: the scope switch, want the scope as it is")
	}

	// A built-in role can't change: the page shows what it is and holds,
	// all of its scope's permissions.
	for _, tc := range []struct {
		name  string
		texts []string
		perms []string
	}{
		{"owner", []string{"Owns a project: every project permission.", "It holds all 61 project permissions."}, projectBoxes},
		{"admin", []string{"It holds all 14 platform permissions."}, fakeAdminPermissions},
	} {
		role := api.roleNamed(tc.name)
		name := "GET the built-in " + tc.name
		rec := admin.get(rolePath(role.id))
		checkPage(t, name, rec, http.StatusOK, append(tc.texts,
			"A built-in role can't be changed or deleted.",
			"It comes with the master and holds every permission of its scope, new ones too.")...)
		checkHTML(t, name, rec,
			`<dt class="label">Created (UTC)</dt>`,
			`<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`,
			`<dd class="font-mono text-code-02 wrap-anywhere">`+role.id+`</dd>`,
			rolesNavCurrent)
		if got := shownPermissions(rec); !slices.Equal(got, tc.perms) {
			t.Errorf("%s: the permissions %v, want %v", name, got, tc.perms)
		}
		for _, unwanted := range []string{`<form method="post" action="` + rolePath(role.id), "/delete", `type="checkbox"`} {
			if strings.Contains(rec.Body.String(), unwanted) {
				t.Errorf("%s: the page has %s, want none of the form", name, unwanted)
			}
		}
	}
	checkHTML(t, "GET the built-in owner", admin.get(rolePath(api.roleNamed("owner").id)),
		`<h3 class="text-heading-compact-01">SSH keys</h3>`,
		`<span class="font-mono text-code-02 wrap-anywhere">playbook_runs.execute</span> <span class="tag tag-sm">Sensitive</span>`)

	// The holder of roles.read alone sees what a role holds, of its
	// scope's permissions, and that changing it isn't theirs to do.
	rec = signedInAs(t, api, readerEmail).get(page)
	checkPage(t, "GET a role, as a reader", rec, http.StatusOK,
		"Changing roles requires the permission roles.manage, which only the admin role holds.",
		"It holds 7 of the 61 project permissions.", maintainer.description,
		"The master created it at its first startup, and admins may change or delete it.")
	if got := shownPermissions(rec); !slices.Equal(got, fakeProjectPermissions["maintainer"]) {
		t.Errorf("GET a role, as a reader: the permissions %v, want %v", got, fakeProjectPermissions["maintainer"])
	}
	if strings.Contains(rec.Body.String(), `<form method="post" action="`+page) || strings.Contains(rec.Body.String(), page+"/delete") {
		t.Error("GET a role, as a reader: the role's form, or Delete role, want neither")
	}
	// A role without a description shows a dash.
	checkHTML(t, "GET a role without a description, as a reader", signedInAs(t, api, readerEmail).get(rolePath(api.roleNamed(readerRole).id)),
		`<dd class="text-body-01 whitespace-pre-wrap wrap-anywhere">—</dd>`, `<dd class="text-body-compact-01">Custom</dd>`)

	// A member may not see it.
	checkPage(t, "GET a role, as a member", signedInAs(t, api, memberEmail).get(page), http.StatusForbidden, "Not allowed", rolesNotAllowed)

	// A role that doesn't exist is the 404 page.
	for name, target := range map[string]string{
		"a role that doesn't exist": "/admin/roles/role-nope",
		"an ID with a slash":        "/admin/roles/a%2Fb",
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found")
	}
	checkPage(t, "GET a role that doesn't exist", admin.get("/admin/roles/role-nope"), http.StatusNotFound,
		"The role doesn't exist.", "req-role_not_found")

	// A catalog that the API fails is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/permissions"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET a role when the catalog fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestUpdateRole(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	b := signedInAs(t, api, adminEmail)
	maintainer := api.roleNamed("maintainer")
	page := rolePath(maintainer.id)
	call := "/roles/" + maintainer.id

	// The API gets the name, the description, with LF line breaks, and the
	// permissions, and no scope, which can't change.
	rec := b.postValues(page, roleValues("maintainer-2", "New,\r\nwith lines.", "project.read", "members.read", "members.read"))
	checkRedirect(t, "POST a role", rec, page)
	want := map[string]string{"name": `"maintainer-2"`, "description": `"New,\nwith lines."`, "permissions": `["project.read","members.read"]`}
	if got := lastBodyOf(t, api, http.MethodPut, call); !maps.Equal(got, want) {
		t.Errorf("POST a role: the API got %v, want %v", got, want)
	}
	rec = b.get(page)
	checkPage(t, "GET the role after it", rec, http.StatusOK, "Role saved.")
	checkHTML(t, "GET the role after it", rec, `<title>maintainer-2 · myLab</title>`, nameFieldPrefix+`maintainer-2"`,
		descriptionPrefix+"New,\nwith lines.</textarea>")
	checkCheckboxes(t, "GET the role after it", rec, projectBoxes, []string{"project.read", "members.read"})

	for _, tc := range []struct {
		name   string
		values url.Values
		status int
		texts  []string
	}{
		{"an empty name", roleValues("", "Kept.", "project.read"), http.StatusUnprocessableEntity,
			[]string{"Role not saved.", "Fix the error below and try again.", "Name must be 2 to 63 lowercase letters, digits and hyphens, starting with a letter."}},
		{"a name that's taken", roleValues("viewer", "Kept.", "project.read"), http.StatusConflict,
			[]string{"Role not saved.", "Fix the error below and try again.", "Name is taken."}},
		{"no permissions", roleValues("maintainer-3", "Kept."), http.StatusUnprocessableEntity,
			[]string{"Role not saved.", "Choose at least one permission."}},
		{"no project.read", roleValues("maintainer-3", "Kept.", "audit.read"), http.StatusUnprocessableEntity,
			[]string{"Role not saved.", "A project role must hold project.read."}},
	} {
		name := "POST a role with " + tc.name
		rec := b.postValues(page, tc.values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		// The form keeps what was posted, while the title and the heading
		// show the role's name, and the theme switch comes back to the
		// page.
		checkHTML(t, name, rec,
			nameFieldPrefix+tc.values.Get("name")+`"`, "\nKept.</textarea>",
			`<title>maintainer-2 · myLab</title>`, `<h1 class="text-heading-04 wrap-anywhere">maintainer-2</h1>`,
			`<dd class="text-body-compact-01 wrap-anywhere">Default</dd>`,
			`<input type="hidden" name="next" value="`+page+`">`)
		checkCheckboxes(t, name, rec, projectBoxes, tc.values["permissions"])
	}
	if maintainer.name != "maintainer-2" || !slices.Equal(maintainer.permissions, []string{"project.read", "members.read"}) {
		t.Errorf("the posts that failed changed the role: %s, with %v", maintainer.name, maintainer.permissions)
	}

	// A built-in role can't change: the page says so, without asking the
	// API.
	owner := api.roleNamed("owner")
	rec = b.postValues(rolePath(owner.id), roleValues("owner", "", "project.read"))
	checkPage(t, "POST the built-in owner", rec, http.StatusForbidden, "Not allowed", builtinRoleNotAllowed)
	if calls := callsOf(api, http.MethodPut, "/roles/"+owner.id); len(calls) > 0 {
		t.Errorf("POST the built-in owner: %d calls to replace it, want none", len(calls))
	}

	// Nor may a reader or a member change a role: every signed-in user may
	// read the roles, so the API refuses the change itself. A role that
	// doesn't exist is the 404 page.
	puts := len(callsOf(api, http.MethodPut, call))
	for name, email := range map[string]string{"a reader": readerEmail, "a member": memberEmail} {
		checkPage(t, "POST a role, as "+name, signedInAs(t, api, email).postValues(page, roleValues("mine", "", "project.read")),
			http.StatusForbidden, "Not allowed", "The operation requires the permission roles.manage.")
	}
	if n := len(callsOf(api, http.MethodPut, call)) - puts; n != 2 || maintainer.name != "maintainer-2" {
		t.Errorf("the posts of a reader and a member: %d calls to replace the role, and it's %s; want 2, which the API refuses", n, maintainer.name)
	}
	checkPage(t, "POST a role that doesn't exist", b.postValues("/admin/roles/role-nope", roleValues("x-role", "", "project.read")),
		http.StatusNotFound, "Page not found", "The role doesn't exist.")

	// An error that isn't the form's is the API's notice.
	fails := newBrowser(t, Config{}, failing(api, http.MethodPut, call), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.postValues(page, roleValues("maintainer-4", "", "project.read"))
	checkPage(t, "POST a role when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST a role when the API fails", rec, nameFieldPrefix+`maintainer-4"`)
}

func TestDeleteRole(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	b := signedInAs(t, api, adminEmail)
	viewer := api.roleNamed("viewer")
	target := rolePath(viewer.id) + "/delete"

	rec := b.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK, "A default project role, with 2 permissions.")
	checkHTML(t, "GET delete", rec,
		"Only a role that no one holds, and that no pending invite gives, can be deleted. It can't be undone.",
		`<title>Delete role · myLab</title>`,
		`<form method="post" action="`+target+`"`,
		`<dd class="text-body-compact-01 wrap-anywhere">viewer</dd>`,
		`<a href="`+rolePath(viewer.id)+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost">Delete role</button>`,
		rolesNavCurrent)

	// A role that's held, or that a pending invite gives, stays, and the
	// page says what to do first.
	api.addProject("Lab", map[string][]string{adminEmail: {"owner"}, memberEmail: {"viewer"}, "x@lab.test": {"viewer", "maintainer"}})
	staging := api.addProject("Staging", map[string][]string{memberEmail: {"viewer"}})
	for _, tc := range []struct {
		name  string
		setup func()
		want  string
	}{
		{"held by members", func() {}, "It's held by 3 project members. Remove it from them first."},
		{"held, and given by an invite", func() {
			delete(staging.roles, memberEmail)
			viewer.invites = 1
		}, "It's held by 2 project members, and 1 pending invite gives it. Remove it from them and revoke the invite first."},
	} {
		tc.setup()
		name := "POST delete of a role " + tc.name
		rec := b.post(target, nil)
		checkPage(t, name, rec, http.StatusConflict, "Role not deleted.", tc.want)
		checkHTML(t, name, rec, `<form method="post" action="`+target+`"`)
	}
	reader := api.roleNamed(readerRole)
	reader.invites = 2
	checkPage(t, "POST delete of a platform role", b.post(rolePath(reader.id)+"/delete", nil), http.StatusConflict,
		"Role not deleted.", "It's held by 1 user on the platform, and 2 pending invites give it. Remove it from them and revoke the invites first.")
	if api.roleNamed("viewer") == nil || api.roleNamed(readerRole) == nil {
		t.Fatal("the posts that failed deleted a role")
	}

	// Another conflict says why.
	conflicts := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			writeProblem(w, http.StatusConflict, "role_locked", "the role is locked")
			return
		}
		api.ServeHTTP(w, r)
	})
	locked := newBrowser(t, Config{}, conflicts, nil)
	locked.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST delete of a role that's locked", locked.post(target, nil), http.StatusConflict, "Role not deleted.", "The role is locked.")

	// A built-in role can't be deleted: the page says so, without asking
	// the API.
	owner := api.roleNamed("owner")
	checkPage(t, "GET delete of the built-in owner", b.get(rolePath(owner.id)+"/delete"), http.StatusForbidden, "Not allowed", builtinRoleNotAllowed)
	checkPage(t, "POST delete of the built-in owner", b.post(rolePath(owner.id)+"/delete", nil), http.StatusForbidden, "Not allowed", builtinRoleNotAllowed)
	if calls := callsOf(api, http.MethodDelete, "/roles/"+owner.id); len(calls) > 0 {
		t.Errorf("POST delete of the built-in owner: %d calls to delete it, want none", len(calls))
	}

	// Only an admin may delete a role: the page says what it takes, and the
	// API refuses the post.
	rb := signedInAs(t, api, readerEmail)
	checkPage(t, "GET delete, as a reader", rb.get(target), http.StatusForbidden, "Not allowed", deleteRoleNotAllowed)
	checkPage(t, "POST delete, as a reader", rb.post(target, nil), http.StatusForbidden, "Not allowed", "The operation requires the permission roles.manage.")
	checkPage(t, "GET delete, as a member", signedInAs(t, api, memberEmail).get(target), http.StatusForbidden, "Not allowed", deleteRoleNotAllowed)

	// An error that isn't a conflict is the API's notice.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, "/roles/"+viewer.id), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(target, nil)
	checkPage(t, "POST delete when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST delete when the API fails", rec, `<form method="post" action="`+target+`"`)

	// Once nothing grants it, it goes.
	for _, p := range api.projects {
		for email, roles := range p.roles {
			p.roles[email] = slices.DeleteFunc(roles, func(r string) bool { return r == "viewer" })
		}
	}
	viewer.invites = 0
	checkRedirect(t, "POST delete", b.post(target, nil), "/admin/roles")
	if api.roleNamed("viewer") != nil {
		t.Fatal("POST delete: the role stays")
	}
	rec = b.get("/admin/roles")
	checkPage(t, "GET /admin/roles after it", rec, http.StatusOK, "Role deleted.")
	if strings.Contains(rec.Body.String(), rolePath(viewer.id)) {
		t.Error("GET /admin/roles after it: the role is listed")
	}
	checkPage(t, "GET delete after it", b.get(target), http.StatusNotFound, "Page not found", "The role doesn't exist.")
	checkPage(t, "POST delete after it", b.post(target, nil), http.StatusNotFound, "Page not found", "The role doesn't exist.")
}

func TestRoleInUse(t *testing.T) {
	const detail = "the role is granted by 1 platform bindings and 2 project bindings, and given by 1 pending invites: revoke them first"
	counts := func(platform, project, invites int) []fieldProblem {
		return []fieldProblem{
			{Location: "platform_bindings", Message: strconv.Itoa(platform)},
			{Location: "project_bindings", Message: strconv.Itoa(project)},
			{Location: "pending_invites", Message: strconv.Itoa(invites)},
		}
	}
	for _, tc := range []struct {
		name   string
		fields []fieldProblem
		want   string
	}{
		{"every count", counts(1, 2, 1),
			"It's held by 1 user on the platform and by 2 project members, and 1 pending invite gives it. Remove it from them and revoke the invite first."},
		{"users", counts(2, 0, 0), "It's held by 2 users on the platform. Remove it from them first."},
		{"a member", counts(0, 1, 0), "It's held by 1 project member. Remove it from them first."},
		{"invites", counts(0, 0, 3), "3 pending invites give it. Revoke the invites first."},
		{"an invite", counts(0, 0, 1), "1 pending invite gives it. Revoke the invite first."},
		{"no counts", nil, sentence(detail)},
		{"counts of nothing", counts(0, 0, 0), sentence(detail)},
		{"a count that isn't a number", []fieldProblem{{Location: "platform_bindings", Message: "many"}}, sentence(detail)},
	} {
		err := &apiError{status: http.StatusConflict, code: "role_in_use", detail: detail, fields: tc.fields}
		if got := roleInUse(err); got != tc.want {
			t.Errorf("roleInUse of %s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRoleTexts(t *testing.T) {
	for name, want := range map[string]string{
		"project": "Project", "projects": "Projects", "playbook_runs": "Playbook runs", "container_sessions": "Container sessions",
		"ssh_keys": "SSH keys", "audit": "Audit log",
	} {
		if got := groupLabel(name); got != want {
			t.Errorf("groupLabel(%q) = %q, want %q", name, got, want)
		}
	}
	for _, tc := range []struct {
		role apiRole
		want string
	}{
		{apiRole{Scope: scopeProject, Kind: kindSeeded, Permissions: make([]string, 12)}, "A default project role, with 12 permissions."},
		{apiRole{Scope: scopePlatform, Kind: kindCustom, Permissions: make([]string, 1)}, "A custom platform role, with 1 permission."},
		{apiRole{Scope: scopePlatform, Kind: kindBuiltin, Permissions: make([]string, 7)}, "A built-in platform role, with 7 permissions."},
	} {
		if got := tc.role.summary(); got != tc.want {
			t.Errorf("the summary of a %s %s role: %q, want %q", tc.role.Kind, tc.role.Scope, got, tc.want)
		}
	}
	if got := plural(0, "user", "users"); got != "0 users" {
		t.Errorf("plural(0) = %q, want 0 users", got)
	}

	// The permissions of a post are each once, in its order, and a list,
	// even an empty one, as the API wants.
	if got, want := postedPermissions(url.Values{"permissions": {"b.read", "a.read", "b.read"}}), []string{"b.read", "a.read"}; !slices.Equal(got, want) {
		t.Errorf("postedPermissions: %v, want %v", got, want)
	}
	if got, _ := json.Marshal(postedPermissions(url.Values{})); string(got) != "[]" {
		t.Errorf("postedPermissions of a post without any: %s, want []", got)
	}
}
