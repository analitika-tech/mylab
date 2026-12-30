package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"html"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// The HTML of the projects' pages: the start of their fields, up to their
// values, and the list's Create project.
const (
	nameFieldPrefix    = `<input id="name" name="name" type="text" value="`
	descriptionPrefix  = `<textarea id="description" name="description" rows="4" class="field" aria-describedby="description-hint">` + "\n"
	confirmFieldPrefix = `<input id="confirm" name="confirm" type="text" value="`
	createProjectLink  = `<a href="/projects/new" class="btn btn-primary">Create project</a>`
	switcherHTML       = `<details class="sidenav-switcher">`
)

// signedInAs returns a browser of the UI, which calls api, with a session
// of the user with email.
func signedInAs(t *testing.T, api *fakeAPI, email string) *browser {
	t.Helper()
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(email)
	return b
}

// failing returns api, but for its calls of method to path, which get a
// 500.
func failing(api http.Handler, method, path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == method && r.URL.Path == apiPath+path {
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		api.ServeHTTP(w, r)
	})
}

// lastBody returns the body of the UI's last call to path, as JSON fields.
func lastBody(t *testing.T, api *fakeAPI, path string) map[string]string {
	t.Helper()
	calls := api.callsTo(path)
	if len(calls) == 0 {
		t.Fatalf("no call to %s", path)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(calls[len(calls)-1].body), &body); err != nil {
		t.Fatalf("the body of the call to %s: %v", path, err)
	}
	return body
}

func TestProjectsSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	b := newBrowser(t, Config{}, api, nil)
	pages := []string{"/projects/" + lab.id, "/projects/" + lab.id + "/settings", "/projects/" + lab.id + "/settings/delete"}
	for _, target := range append(pages, "/projects/new") {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for _, target := range append(pages[1:], "/projects/new") {
		checkRedirect(t, "POST "+target+", signed out", b.post(target, map[string]string{"name": "X", "confirm": "Lab"}), "/sign-in")
	}

	// A session that has ended goes to sign in again, and its cookie goes.
	b.cookies[sessionCookie] = "mls_ended"
	checkRedirect(t, "GET a project's page, with an ended session", b.get(pages[0]), "/sign-in?next="+url.QueryEscape(pages[0]))
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("GET a project's page, with an ended session: the session cookie stays, want it deleted")
	}
	if api.project(lab.id) == nil || len(api.projects) != 1 {
		t.Errorf("the posts of a browser that isn't signed in changed the projects: %d, want the 1", len(api.projects))
	}
}

func TestProjectList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	admin := signedInAs(t, api, adminEmail)
	member := signedInAs(t, api, memberEmail)

	// Without projects, the list says so, and how to get one.
	rec := admin.get("/")
	checkPage(t, "GET /, as an admin, without projects", rec, http.StatusOK,
		"Every project on the platform. As an admin, you act as an owner in each one.", "There are no projects yet.")
	checkHTML(t, "GET /, as an admin, without projects", rec, createProjectLink, `<h1 class="text-heading-04">Projects</h1>`)
	rec = member.get("/")
	checkPage(t, "GET /, as a member, without projects", rec, http.StatusOK,
		"The projects that you're a member of.", "You aren't a member of any project yet. Ask a project's owner to add you.")
	if strings.Contains(rec.Body.String(), `href="/projects/new"`) {
		t.Error("GET /, as a member: Create project, want it only for those who may create projects")
	}
	creators := newFakeAPI().withCreator()
	rec = signedInAs(t, creators, memberEmail).get("/")
	checkPage(t, "GET /, as a project-creator, without projects", rec, http.StatusOK,
		"You aren't a member of any project yet. Create one, or ask a project's owner to add you.")
	checkHTML(t, "GET /, as a project-creator, without projects", rec, createProjectLink)

	// An admin sees every project, in the API's order, which the page
	// reads over its pages; a member, those that they're in.
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	staging := api.addProject("Staging & QA", map[string][]string{memberEmail: {"viewer"}})
	prod := api.addProject("Production", map[string][]string{adminEmail: {"owner"}, memberEmail: {"maintainer"}})
	calls := len(api.callsTo("/projects"))
	rec = admin.get("/")
	checkPage(t, "GET /, as an admin", rec, http.StatusOK)
	row := func(p *fakeProject) []string {
		return []string{
			`<a href="/projects/` + p.id + `" class="link">` + html.EscapeString(p.name) + `</a>`,
			">Docker Swarm<", `<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`,
		}
	}
	for name, tc := range map[string]struct {
		b    *browser
		want []*fakeProject
	}{
		"an admin": {admin, []*fakeProject{lab, staging, prod}},
		"a member": {member, []*fakeProject{staging, prod}},
	} {
		rows := tableRows(tc.b.get("/"))
		if len(rows) != len(tc.want) {
			t.Errorf("GET /, as %s: %d projects, want %d", name, len(rows), len(tc.want))
			continue
		}
		for i, p := range tc.want {
			for _, s := range row(p) {
				if !strings.Contains(rows[i], s) {
					t.Errorf("GET /, as %s: project %d doesn't contain %s", name, i+1, s)
				}
			}
		}
	}
	cursor := base64.RawURLEncoding.EncodeToString([]byte(staging.id))
	var queries []string
	for _, c := range api.callsTo("/projects")[calls:][:2] {
		queries = append(queries, c.query)
	}
	if got, want := strings.Join(queries, " "), "limit=200 cursor="+cursor+"&limit=200"; got != want {
		t.Errorf("GET /, as an admin: the projects' queries %q, want %q", got, want)
	}

	// A list that the API fails is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/projects"), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET / when the list fails", fails.get("/"), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

// The home page is the list of projects (UI-45), and /projects, where it
// was, sends the browser there.
func TestProjectsMovedHome(t *testing.T) {
	api := newFakeAPI().withMember()
	b := signedInAs(t, api, memberEmail)
	rec := b.get("/projects")
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/" {
		t.Errorf("GET /projects: %d to %q, want 301 to /", rec.Code, rec.Header().Get("Location"))
	}
	checkRedirect(t, "GET /projects, signed out", newBrowser(t, Config{}, api, nil).get("/projects"),
		"/sign-in?next="+url.QueryEscape("/projects"))
	checkHTML(t, "GET /", b.get("/"), `<title>Projects · myLab</title>`, `<h1 class="text-heading-04">Projects</h1>`)
}

// Above the list of projects, the bar of the viewer's alerts counts what
// fires, by severity, and what's pending, of the projects whose alerts
// they may read, without those that their silences match, as the
// navigation's count does, and links to /alerts (UI-45). Without any,
// there's no bar.
func TestHomeAlertsBar(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	other := api.addProject("Other", map[string][]string{adminEmail: {"owner"}})
	member := signedInAs(t, api, memberEmail)
	if strings.Contains(member.get("/").Body.String(), "alert-summary-title") {
		t.Error("GET / without alerts: the alerts bar")
	}

	now := time.Now()
	api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", now)
	api.addAlert(lab.id, "cpu", "warning", "firing", "shop_cpu", now)
	api.addAlert(lab.id, "memory", "warning", "pending", "shop_db", now)
	api.addAlert(lab.id, "service_down", "critical", "resolved", "shop_old", now.Add(-time.Hour))
	silenced := api.addAlert(lab.id, "disk", "critical", "firing", "shop_disk", now)
	api.addAlert(other.id, "service_down", "critical", "firing", "secret_web", now)
	checkRedirect(t, "silence an alert", member.post("/alerts/"+silenced.id+"/silence", map[string]string{"for": "always", "next": "/"}), "/")

	rec := member.get("/")
	checkPage(t, "GET / with alerts", rec, http.StatusOK, "2 firing: 1 critical, 1 warning", "1 pending")
	checkInOrder(t, "GET / with alerts", rec,
		`<h1 class="text-heading-04">Projects</h1>`,
		`<section class="panel flex max-w-2xl flex-wrap items-center gap-x-4 gap-y-2 p-4" aria-labelledby="alert-summary-title"><h2 id="alert-summary-title" class="text-heading-compact-02">Alerts</h2>`,
		`<a href="/alerts" class="link ml-auto">View the alerts</a>`,
		`<table class="table">`)
	// The navigation's count counts the same firing alerts.
	checkHTML(t, "GET / with alerts", rec, `<span class="sr-only">2 alerts firing</span>`)
	var q url.Values
	for _, c := range api.callsTo("/alerts") {
		if cq, _ := url.ParseQuery(c.query); cq.Get("since") != "" {
			q = cq
		}
	}
	if q.Get("silenced") != "hide" || q.Has("project_id") || q.Has("state") {
		t.Errorf("GET /: the alerts' query %v, want every project's, without the silenced", q)
	}

	// An admin's counts every project's.
	checkPage(t, "GET / as an admin", signedInAs(t, api, adminEmail).get("/"), http.StatusOK,
		"4 firing: 3 critical, 1 warning", "1 pending")

	// A bar that the API fails is left out, and the list still shows.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/alerts"), nil)
	fails.cookies[sessionCookie] = api.signIn(memberEmail)
	rec = fails.get("/")
	checkPage(t, "GET / when the alerts fail", rec, http.StatusOK, "Lab")
	if strings.Contains(rec.Body.String(), "alert-summary-title") {
		t.Error("GET / when the alerts fail: the alerts bar")
	}
}

// The platform's side navigation has three sections (UI-45), each left out
// when it has no link that the viewer may see: Operations, Administration
// and Documentation.
func TestPlatformNavSections(t *testing.T) {
	api := newFakeAPI().withAdmin().withCreator()
	link := func(href string) string { return `<a href="` + href + `" class="sidenav-link"` }
	for _, tc := range []struct {
		name  string
		b     *browser
		want  []string
		never []string
	}{
		{"an admin", signedInAs(t, api, adminEmail), []string{
			`<p id="nav-operations" class="sidenav-title">Operations</p>`,
			link("/"), link("/alerts"), link("/admin/variables"), link("/admin/playbooks"), link("/admin/git"),
			`<p id="nav-administration" class="sidenav-title">Administration</p>`,
			link("/admin/users"), link("/admin/invites"), link("/admin/roles"), link("/admin/audit-log"),
			`<p id="nav-documentation" class="sidenav-title">Documentation</p>`,
			link("/docs"), link("/cli"),
		}, nil},
		{"a project creator", signedInAs(t, api, memberEmail), []string{
			`<p id="nav-operations" class="sidenav-title">Operations</p>`, link("/"), link("/alerts"),
			`<p id="nav-documentation" class="sidenav-title">Documentation</p>`, link("/docs"), link("/cli"),
		}, []string{"nav-administration", "/admin/"}},
	} {
		rec := tc.b.get("/cli")
		checkInOrder(t, "GET /cli as "+tc.name, rec, tc.want...)
		for _, s := range tc.never {
			if strings.Contains(rec.Body.String(), s) {
				t.Errorf("GET /cli as %s: the navigation has %s", tc.name, s)
			}
		}
	}
	members := newFakeAPI().withMember()
	rec := signedInAs(t, members, memberEmail).get("/cli")
	checkInOrder(t, "GET /cli as a member without a platform role", rec,
		`<p id="nav-operations" class="sidenav-title">Operations</p>`, link("/"), link("/alerts"),
		`<p id="nav-documentation" class="sidenav-title">Documentation</p>`, link("/docs"), `<a href="/cli" class="sidenav-link" aria-current="page">`)
	if strings.Contains(rec.Body.String(), "nav-administration") || strings.Contains(rec.Body.String(), "/admin/") {
		t.Error("GET /cli as a member without a platform role: Administration")
	}
}

func TestCreateProject(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	b := signedInAs(t, api, adminEmail)

	rec := b.get("/projects/new")
	checkPage(t, "GET //new", rec, http.StatusOK,
		"Docker Swarm", "Kubernetes", "The project type can't change once the project exists.", "Optional. Up to 10,000 characters.")
	checkHTML(t, "GET //new", rec,
		`<title>Create project · myLab</title>`,
		`<form method="post" action="/projects/new"`,
		nameFieldPrefix+`" class="field" autocomplete="off" required aria-describedby="name-hint">`,
		descriptionPrefix+"</textarea>",
		`<a href="/" class="btn btn-secondary">Cancel</a>`,
		// The cluster type is radio buttons (UI-37), each with a line on
		// what it means, Docker Swarm checked.
		`<fieldset id="cluster_type" class="min-w-0" aria-describedby="cluster_type-hint"><legend class="label mb-0">Project type</legend>`,
		`<input id="cluster_type-swarm" name="cluster_type" value="swarm" type="radio" class="peer radio" checked aria-describedby="cluster_type-swarm-hint">`,
		`<input id="cluster_type-kubernetes" name="cluster_type" value="kubernetes" type="radio" class="peer radio" aria-describedby="cluster_type-kubernetes-hint">`,
		`<label for="cluster_type-kubernetes" class="flex min-h-5 cursor-pointer items-center text-body-compact-01">Kubernetes</label>`,
		`Deploys resources, files of Kubernetes objects, into the project&#39;s namespaces, on a cluster that k3s-cluster `+
			`forms with k3s on the project&#39;s servers.`,
		// Projects stays current in the side navigation.
		`<a href="/" class="sidenav-link" aria-current="page">`)
	checkHTML(t, "GET //new, the types without a cluster (P44)", rec,
		`<input id="cluster_type-bare-metal" name="cluster_type" value="bare-metal" type="radio" class="peer radio" aria-describedby="cluster_type-bare-metal-hint">`,
		`<input id="cluster_type-database" name="cluster_type" value="database" type="radio" class="peer radio" aria-describedby="cluster_type-database-hint">`)
	// k3s is how k3s-cluster forms a cluster, not the type's name.
	if strings.Contains(rec.Body.String(), "(k3s)") {
		t.Error("GET //new: a cluster type's label names k3s")
	}

	// The project is a Docker Swarm one, whose description has the line
	// breaks of the browser's post as LF. The API trims its name, and
	// makes the admin its owner.
	rec = b.post("/projects/new", map[string]string{"name": " Lab ", "description": "Three VMs.\r\nOne manager."})
	if len(api.projects) != 1 {
		t.Fatalf("POST /projects/new: %d projects, want 1", len(api.projects))
	}
	lab := api.projects[0]
	checkRedirect(t, "POST /projects/new", rec, "/projects/"+lab.id)
	want := map[string]string{"name": " Lab ", "description": "Three VMs.\nOne manager.", "cluster_type": "swarm"}
	if got := lastBody(t, api, "/projects"); !maps.Equal(got, want) {
		t.Errorf("POST /projects/new: the API got %v, want %v", got, want)
	}
	if lab.name != "Lab" || !slices.Equal(lab.roles[adminEmail], []string{"owner"}) {
		t.Errorf("POST /projects/new: the project %q, with the roles %v, want Lab, with the admin its owner", lab.name, lab.roles)
	}
	checkPage(t, "GET the project after it", b.get("/projects/"+lab.id), http.StatusOK, "Project created.", "Three VMs.\nOne manager.")

	// A description of 10,000 characters of 4 bytes each, which the
	// browser posts as 120,000 bytes, fits.
	long := strings.Repeat("😀", 10000)
	if rec := b.post("/projects/new", map[string]string{"name": "Long", "description": long}); rec.Code != http.StatusSeeOther {
		t.Errorf("POST /projects/new with the longest description: status %d, want %d", rec.Code, http.StatusSeeOther)
	}

	for _, tc := range []struct {
		name              string
		project, describe string
		status            int
		texts             []string
	}{
		{"an empty name", " ", "Kept.", http.StatusUnprocessableEntity,
			[]string{"Project not created.", "Fix the error below and try again.", "Name is empty."}},
		{"a name that's too long", strings.Repeat("ab", 51), "", http.StatusUnprocessableEntity,
			[]string{"Project not created.", "Name is longer than 100 characters."}},
		{"a description that's too long", "Lab", long + "!", http.StatusUnprocessableEntity,
			[]string{"Project not created.", "Description is longer than 10000 characters."}},
		{"a name that the API fails", brokenName, "Kept.", http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST /projects/new with " + tc.name
		count := len(api.projects)
		rec := b.post("/projects/new", map[string]string{"name": tc.project, "description": tc.describe})
		checkPage(t, name, rec, tc.status, tc.texts...)
		// The form keeps what was posted, and the theme switch comes back
		// to it.
		checkHTML(t, name, rec,
			nameFieldPrefix+html.EscapeString(tc.project)+`"`,
			"\n"+html.EscapeString(tc.describe)+"</textarea>",
			`<input type="hidden" name="next" value="/projects/new">`)
		if len(api.projects) != count {
			t.Errorf("%s: a project was created", name)
		}
	}

	// A member may not create projects: the page says what it takes, and
	// the API refuses the post.
	mb := signedInAs(t, api, memberEmail)
	checkPage(t, "GET //new, as a member", mb.get("/projects/new"), http.StatusForbidden, "Not allowed", createNotAllowed)
	checkPage(t, "POST /projects/new, as a member", mb.post("/projects/new", map[string]string{"name": "Mine"}), http.StatusForbidden,
		"Not allowed", "The operation requires the permission projects.create.", "req-permission_denied")
}

func TestProjectOverview(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	lab.description = "Three VMs.\nOne manager."
	lab.updated = utcTime(2026, 4, 2, 18, 5)
	other := api.addProject("Other <one>", map[string][]string{memberEmail: {"owner"}})
	hidden := api.addProject("Hidden", nil)
	overview := "/projects/" + lab.id
	switcherLink := func(p *fakeProject) string {
		return `<a href="/projects/` + p.id + `" class="sidenav-link pl-8"><span class="min-w-0 wrap-anywhere">` + html.EscapeString(p.name) + `</span></a>`
	}

	// An admin holds no role in the project, but acts as its owner.
	rec := signedInAs(t, api, adminEmail).get(overview)
	checkPage(t, "GET the overview, as an admin", rec, http.StatusOK, lab.description, "Docker Swarm", lab.id)
	checkHTML(t, "GET the overview, as an admin", rec,
		`<dd class="helper">You're an admin, so you act as an owner in every project.</dd>`,
		`<title>Overview · Lab · myLab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">Lab</h1>`,
		`<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`,
		`<time datetime="2026-04-02T18:05:00Z">2026-04-02 18:05</time>`,
		// The project's side navigation, under the switcher, which leads
		// to the admin's other projects, and to all of them.
		switcherHTML,
		`<span class="block truncate text-heading-compact-01 text-fg">Lab</span>`,
		switcherLink(other), switcherLink(hidden),
		`<a href="/" class="sidenav-link pl-8">All projects</a>`,
		`<a href="`+overview+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+overview+`/settings" class="sidenav-link">`)
	if strings.Contains(rec.Body.String(), switcherLink(lab)) || strings.Contains(rec.Body.String(), `<span class="tag">`) {
		t.Error("GET the overview, as an admin: the switcher leads to the project, or the admin has a role in it")
	}

	// A viewer sees their role, and neither Settings nor the projects
	// that they aren't in.
	mb := signedInAs(t, api, memberEmail)
	rec = mb.get(overview)
	checkPage(t, "GET the overview, as a viewer", rec, http.StatusOK, lab.description)
	checkHTML(t, "GET the overview, as a viewer", rec, `<span class="tag">viewer</span>`, switcherLink(other))
	for _, unwanted := range []string{overview + "/settings", switcherLink(hidden), "You're an admin"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("GET the overview, as a viewer: the page has %s", unwanted)
		}
	}

	// A project that the member doesn't see is as one that doesn't exist.
	for name, target := range map[string]string{
		"a project that the member isn't in": "/projects/" + hidden.id,
		"a project that doesn't exist":       "/projects/proj-nope",
		"its settings":                       "/projects/proj-nope/settings",
		"an ID with a slash":                 "/projects/a%2Fb",
	} {
		rec := mb.get(target)
		checkPage(t, "GET "+name, rec, http.StatusNotFound, "Page not found", "The project doesn't exist.", "req-project_not_found")
		if strings.Contains(rec.Body.String(), switcherHTML) {
			t.Errorf("GET %s: a project's side navigation, want the platform's", name)
		}
	}

	// Should the list of projects fail, the switcher has only All
	// projects, and the page still shows.
	var logs bytes.Buffer
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, "/projects"), slog.New(slog.NewTextHandler(&logs, nil)))
	fails.cookies[sessionCookie] = api.signIn(memberEmail)
	rec = fails.get(overview)
	checkPage(t, "GET the overview when the list fails", rec, http.StatusOK, lab.description)
	checkHTML(t, "GET the overview when the list fails", rec, switcherHTML, `<a href="/" class="sidenav-link pl-8">All projects</a>`)
	if strings.Contains(rec.Body.String(), switcherLink(other)) || !strings.Contains(logs.String(), "project switcher") {
		t.Errorf("GET the overview when the list fails: the switcher has other projects, or the log doesn't say why it hasn't:\n%s", logs.String())
	}
}

func TestProjectSettings(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"maintainer"}})
	lab.description = "Old."
	settings := "/projects/" + lab.id + "/settings"
	b := signedInAs(t, api, adminEmail)

	rec := b.get(settings)
	checkPage(t, "GET settings", rec, http.StatusOK, "The project type can't change once the project exists.")
	checkHTML(t, "GET settings", rec,
		`<title>Settings · Lab · myLab</title>`,
		`<form method="post" action="`+settings+`"`,
		nameFieldPrefix+`Lab"`, descriptionPrefix+"Old.</textarea>",
		`<a href="`+settings+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+settings+`/delete" class="btn btn-danger-ghost">Delete project</a>`)

	// The API gets the name and the description, with LF line breaks, and
	// no cluster type, which can't change.
	checkRedirect(t, "POST settings", b.post(settings, map[string]string{"name": "Lab 2", "description": "New,\r\nwith lines."}), settings)
	want := map[string]string{"name": "Lab 2", "description": "New,\nwith lines."}
	if got := lastBody(t, api, "/projects/"+lab.id); !maps.Equal(got, want) {
		t.Errorf("POST settings: the API got %v, want %v", got, want)
	}
	rec = b.get(settings)
	checkPage(t, "GET settings after it", rec, http.StatusOK, "Project saved.")
	checkHTML(t, "GET settings after it", rec, `<title>Settings · Lab 2 · myLab</title>`, nameFieldPrefix+`Lab 2"`)

	for _, tc := range []struct {
		name, project string
		status        int
		texts         []string
	}{
		{"an empty name", "", http.StatusUnprocessableEntity, []string{"Project not saved.", "Fix the error below and try again.", "Name is empty."}},
		{"a name that the API fails", brokenName, http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST settings with " + tc.name
		rec := b.post(settings, map[string]string{"name": tc.project, "description": "Kept."})
		checkPage(t, name, rec, tc.status, tc.texts...)
		// The form keeps what was posted, while the frame shows the
		// project's name, and the theme switch comes back to the page.
		checkHTML(t, name, rec,
			nameFieldPrefix+html.EscapeString(tc.project)+`"`, "\nKept.</textarea>",
			`<title>Settings · Lab 2 · myLab</title>`,
			`<input type="hidden" name="next" value="`+settings+`">`)
	}
	if lab.name != "Lab 2" {
		t.Errorf("the posts that failed renamed the project %q", lab.name)
	}

	// A maintainer may change the project, but not delete it.
	mb := signedInAs(t, api, memberEmail)
	rec = mb.get(settings)
	checkPage(t, "GET settings, as a maintainer", rec, http.StatusOK)
	checkHTML(t, "GET settings, as a maintainer", rec, nameFieldPrefix+`Lab 2"`)
	if strings.Contains(rec.Body.String(), settings+"/delete") {
		t.Error("GET settings, as a maintainer: Delete project, want it only for those who may delete it")
	}

	// A viewer may do neither: the page says what it takes, in the
	// project's frame, and the API refuses the post.
	lab.roles[memberEmail] = []string{"viewer"}
	rec = mb.get(settings)
	checkPage(t, "GET settings, as a viewer", rec, http.StatusForbidden, "Not allowed", settingsNotAllowed)
	checkHTML(t, "GET settings, as a viewer", rec, switcherHTML, `<title>Not allowed · Lab 2 · myLab</title>`)
	rec = mb.post(settings, map[string]string{"name": "Mine", "description": ""})
	checkPage(t, "POST settings, as a viewer", rec, http.StatusForbidden, "Not allowed", "The operation requires the permission project.update.")
	if lab.name != "Lab 2" {
		t.Errorf("POST settings, as a viewer: the project is %q, want it unchanged", lab.name)
	}
}

func TestDeleteProject(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject(`R&D "lab" #1`, map[string][]string{adminEmail: {"owner"}, memberEmail: {"maintainer"}})
	target := "/projects/" + lab.id + "/settings/delete"
	settings := "/projects/" + lab.id + "/settings"
	b := signedInAs(t, api, adminEmail)

	rec := b.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK, "Type “"+lab.name+"” to confirm")
	checkHTML(t, "GET delete", rec,
		"It can't be undone.",
		`<form method="post" action="`+target+`"`,
		confirmFieldPrefix+`" class="field" autocomplete="off" required>`,
		`<a href="`+settings+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost">Delete project</button>`,
		`<a href="`+settings+`" class="sidenav-link" aria-current="page">`)

	// A confirmation that isn't the project's name keeps it.
	for name, confirm := range map[string]string{"another name": "Lab", "the name in another case": `r&d "LAB" #1`} {
		rec := b.post(target, map[string]string{"confirm": confirm})
		checkPage(t, "POST delete with "+name, rec, http.StatusUnprocessableEntity,
			"Project not deleted.", "Fix the error below and try again.", "That isn't the project's current name.")
		checkHTML(t, "POST delete with "+name, rec, confirmFieldPrefix+html.EscapeString(confirm)+`"`, `aria-describedby="confirm-error"`)
	}
	// So does a delete guard, which says why.
	lab.guarded = true
	rec = b.post(target, map[string]string{"confirm": lab.name})
	checkPage(t, "POST delete while a run is active", rec, http.StatusConflict, "Project not deleted.", "A run is active in the project: wait for it to end.")
	lab.guarded = false
	// And a maintainer can't delete it: the page says what it takes, and
	// the API refuses the post.
	mb := signedInAs(t, api, memberEmail)
	checkPage(t, "GET delete, as a maintainer", mb.get(target), http.StatusForbidden, "Not allowed", deleteNotAllowed)
	checkPage(t, "POST delete, as a maintainer", mb.post(target, map[string]string{"confirm": lab.name}), http.StatusForbidden,
		"Not allowed", "The operation requires the permission project.delete.")
	if api.project(lab.id) == nil {
		t.Fatal("the posts that failed deleted the project")
	}

	// The name, which the page trims, deletes it.
	checkRedirect(t, "POST delete", b.post(target, map[string]string{"confirm": " " + lab.name + "\t"}), "/")
	if api.project(lab.id) != nil {
		t.Fatal("POST delete: the project stays")
	}
	calls := api.callsTo("/projects/" + lab.id)
	last := calls[len(calls)-1]
	if q, _ := url.ParseQuery(last.query); last.method != http.MethodDelete || q.Get("confirm") != lab.name {
		t.Errorf("POST delete: the API got %s ?%s, want DELETE with the confirmation %q", last.method, last.query, lab.name)
	}
	checkPage(t, "GET / after it", b.get("/"), http.StatusOK, "Project deleted.", "There are no projects yet.")
	checkPage(t, "GET the project after it", b.get("/projects/"+lab.id), http.StatusNotFound, "Page not found")
}
