package web

import (
	"encoding/json"
	"html"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The platform playbooks of the tests: one that runs on the master alone, and
// references TOKEN and GREETING, and one that runs there and on every server.
const (
	masterPlaybook = "- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n" +
		"        msg: \"{{ mylab_vars.TOKEN }} {{ mylab_vars.GREETING }}\"\n"
	bothPlaybook = "- hosts: localhost\n  tasks: []\n- hosts: all\n  tasks: []\n"
)

// adminPlaybooksNavCurrent is the platform's side navigation's Playbooks
// link, current.
const adminPlaybooksNavCurrent = `<a href="/admin/playbooks" class="sidenav-link" aria-current="page">`

func platformURL(p *fakeProject, id string) string { return playbooksURL(p) + "/platform/" + id }

// Only a holder of platform_playbooks.manage manages the platform's
// playbooks: the others get the 403 page, without a call to the API, and no
// link in the side navigation.
func TestPlatformPlaybooksNotAllowed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	pb := api.addPlatformPlaybook("Create a VM", masterPlaybook)
	page := adminPlaybookPath(pb.id)
	out := newBrowser(t, Config{}, api, nil)
	for _, target := range []string{adminPlaybooksPath, newAdminPlaybookPath, page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", out.get(target), "/sign-in?next="+url.QueryEscape(target))
		for _, email := range []string{memberEmail, readerEmail} {
			rec := signedInAs(t, api, email).get(target)
			checkPage(t, "GET "+target+", as "+email, rec, http.StatusForbidden, "Not allowed", managePlatformPlaybooksNotAllowed)
			if strings.Contains(rec.Body.String(), `href="/admin/playbooks"`) {
				t.Errorf("GET %s, as %s: the side navigation links to the playbooks", target, email)
			}
		}
	}
	values := map[string]string{"name": "x", "content": pingPlaybook}
	for _, target := range []string{newAdminPlaybookPath, newAdminPlaybookPath + "?validate=true", page, page + "?validate=true", page + "/delete"} {
		checkRedirect(t, "POST "+target+", signed out", out.post(target, values), "/sign-in")
		checkPage(t, "POST "+target+", as a member", signedInAs(t, api, memberEmail).post(target, values), http.StatusForbidden,
			managePlatformPlaybooksNotAllowed)
	}
	for _, call := range api.calls {
		if strings.Contains(call.path, platformPlaybooksAPIPath) {
			t.Errorf("without platform_playbooks.manage: the call %s %s, want none", call.method, call.path)
		}
	}
	if len(api.platform.playbooks) != 1 || pb.content != masterPlaybook {
		t.Error("without platform_playbooks.manage: the playbooks changed")
	}
}

func TestPlatformPlaybookList(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	rec := admin.get(adminPlaybooksPath)
	checkPage(t, "GET the playbooks, without any", rec, http.StatusOK, "The platform has no playbooks yet. Create one to share it with every project.")
	checkHTML(t, "GET the playbooks, without any", rec, `<title>Playbooks · myLab</title>`, adminPlaybooksNavCurrent,
		`<a href="/admin/playbooks/new" class="btn btn-primary">Create playbook</a>`)
	checkInOrder(t, "GET the playbooks, without any", rec, `<a href="/admin/variables" class="sidenav-link">`, adminPlaybooksNavCurrent,
		`<a href="/admin/git" class="sidenav-link">`, `<a href="/admin/roles" class="sidenav-link">`)

	// The list follows the API's pages, with each playbook's name, which
	// links to its page, its version, and when it last changed.
	var pbs []*fakePlaybook
	for _, name := range []string{"Create a VM", "Two <b>", "Three"} {
		pbs = append(pbs, api.addPlatformPlaybook(name, masterPlaybook))
	}
	pbs[1].version = 4
	rows := tableRows(admin.get(adminPlaybooksPath))
	if len(rows) != 3 {
		t.Fatalf("GET the playbooks: %d rows, want 3", len(rows))
	}
	for _, want := range []string{
		`<a href="` + adminPlaybookPath(pbs[1].id) + `" class="link">Two &lt;b&gt;</a>`, `<td class="font-mono text-code-02">4</td>`,
		`<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`,
	} {
		if !strings.Contains(rows[1], want) {
			t.Errorf("GET the playbooks: the second row doesn't contain %s", want)
		}
	}
}

func TestCreatePlatformPlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	form := newAdminPlaybookPath
	note := html.EscapeString(platformPlaybookNote)
	validate := `<button type="submit" formaction="/admin/playbooks/new?validate=true" class="btn btn-secondary">Validate</button>`

	// The form is a project's playbook's, with the note, which says who may
	// run and read the playbook.
	rec := admin.get(form)
	checkPage(t, "GET Create playbook", rec, http.StatusOK, "Up to 100 characters, unique on the platform.", "or localhost, the master itself")
	checkInOrder(t, "GET Create playbook", rec, adminPlaybooksNavCurrent, note, `<form method="post" action="/admin/playbooks/new" class="panel space-y-8 p-4">`,
		nameFieldPrefix, descriptionPrefix, contentEditor("new", false), `<textarea id="content"`, `</code-editor>`,
		`<a href="/admin/playbooks" class="btn btn-secondary">Cancel</a>`, validate, `<button type="submit" class="btn btn-primary">Create playbook</button>`)

	// Validate posts to the form's own path, saves nothing, and answers the
	// form as it was posted. A localhost play is valid.
	values := map[string]string{"name": "Create a VM", "description": "On\r\nProxmox.", "content": strings.ReplaceAll(masterPlaybook, "\n", "\r\n")}
	rec = admin.post(form+"?validate=true", values)
	checkPage(t, "POST Validate", rec, http.StatusOK, "Playbook valid.", "It has no errors. Nothing was saved.")
	checkHTML(t, "POST Validate", rec, nameFieldPrefix+`Create a VM"`, html.EscapeString(masterPlaybook), themeBackTo(form))
	if got := lastBodyOf(t, api, http.MethodPost, platformPlaybooksAPIPath+"/validate"); got["content"] != mustJSON(t, masterPlaybook) {
		t.Errorf("POST Validate: the API got %v", got)
	}

	// An invalid playbook shows its errors at their positions, as markers of
	// the code editor, whether it's validated or saved, and isn't saved.
	const problem = "Must be a list of plays."
	for target, want := range map[string]struct {
		status int
		texts  []string
	}{
		form + "?validate=true": {http.StatusOK, []string{"Playbook invalid.", "It has 1 error, listed below."}},
		form:                    {http.StatusUnprocessableEntity, []string{"Playbook not created.", "Its content has 1 error, listed below"}},
	} {
		rec = admin.post(target, map[string]string{"name": "Bad", "content": "hosts: all\n"})
		checkPage(t, "POST an invalid playbook to "+target, rec, want.status, append(want.texts, problem)...)
		checkInOrder(t, "POST an invalid playbook to "+target, rec, `<div id="content-problems" class="space-y-4">`,
			problemCell("1", "1", "error", problem), contentEditor("new", true), "hosts: all\n")
	}
	if len(api.platform.playbooks) != 0 {
		t.Fatalf("after the validations and the invalid playbook: %d playbooks, want none", len(api.platform.playbooks))
	}

	// Create playbook creates it, and goes to its page.
	rec = admin.post(form, values)
	if len(api.platform.playbooks) != 1 {
		t.Fatalf("POST Create playbook: %d playbooks, want 1", len(api.platform.playbooks))
	}
	page := adminPlaybookPath(api.platform.playbooks[0].id)
	checkRedirect(t, "POST Create playbook", rec, page)
	want := map[string]string{"name": `"Create a VM"`, "description": `"On\nProxmox."`, "content": mustJSON(t, masterPlaybook)}
	if got := lastBodyOf(t, api, http.MethodPost, platformPlaybooksAPIPath); !maps.Equal(got, want) {
		t.Errorf("POST Create playbook: the API got %v, want %v", got, want)
	}
	checkPage(t, "GET the playbook after it", admin.get(page), http.StatusOK, "Playbook created.", "Every project can run it now.")

	// A name that's taken goes under its field.
	rec = admin.post(form, values)
	checkPage(t, "POST a name that's taken", rec, http.StatusConflict, "Playbook not created.", "Fix the error below and try again.")
	checkHTML(t, "POST a name that's taken", rec, `<p id="name-error" class="error">Name is taken.</p>`)
}

func TestPlatformPlaybookPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	pb := api.addPlatformPlaybook("Create a VM", masterPlaybook)
	page := adminPlaybookPath(pb.id)
	rec := admin.get(page)
	checkPage(t, "GET the playbook", rec, http.StatusOK, "None: every play runs on the master", "A change applies to the next run, in every project.")
	checkHTML(t, "GET the playbook", rec, adminPlaybooksNavCurrent, html.EscapeString(platformPlaybookNote), hashOf(masterPlaybook),
		`<li class="tag font-mono wrap-anywhere">GREETING</li><li class="tag font-mono wrap-anywhere">TOKEN</li>`,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`, contentEditor(pb.id, false),
		`formaction="`+page+`?validate=true"`, `<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete playbook</a>`)
	checkPage(t, "GET one that doesn't exist", admin.get(adminPlaybookPath("nope")), http.StatusNotFound, "Page not found")

	// Validating a change saves nothing, nor does an invalid one. Saving it
	// adds 1 to the version, and goes back to the page.
	changed := map[string]string{"name": "Create a VM", "description": "", "content": bothPlaybook}
	checkPage(t, "POST Validate", admin.post(page+"?validate=true", changed), http.StatusOK, "Playbook valid.")
	rec = admin.post(page, map[string]string{"name": "Create a VM", "content": "nope"})
	checkPage(t, "POST an invalid change", rec, http.StatusUnprocessableEntity, "Playbook not saved.", "Must be a list of plays.")
	checkHTML(t, "POST an invalid change", rec, themeBackTo(page), contentEditor(pb.id, true))
	if pb.version != 1 || pb.content != masterPlaybook {
		t.Fatalf("after Validate and an invalid change: version %d, %q", pb.version, pb.content)
	}
	checkRedirect(t, "POST Save", admin.post(page, changed), page)
	rec = admin.get(page)
	checkPage(t, "GET the playbook after Save", rec, http.StatusOK, "Playbook saved.", "The servers of the project that runs it, or some of them")
	if pb.version != 2 || pb.content != bothPlaybook {
		t.Errorf("after Save: version %d, %q", pb.version, pb.content)
	}

	// Deleting asks first, and says that past runs keep their copy.
	rec = admin.get(page + "/delete")
	checkPage(t, "GET Delete playbook", rec, http.StatusOK, "Its past runs, in every project, keep their own copy of it", "Version 2")
	checkHTML(t, "GET Delete playbook", rec, `<form method="post" action="`+page+`/delete"`, `<a href="`+page+`" class="btn btn-secondary">Cancel</a>`)
	if len(api.platform.playbooks) != 1 {
		t.Fatal("GET Delete playbook: the playbook is gone")
	}
	checkRedirect(t, "POST Delete playbook", admin.post(page+"/delete", nil), adminPlaybooksPath)
	checkPage(t, "GET the playbooks after it", admin.get(adminPlaybooksPath), http.StatusOK, "Playbook deleted.", "The platform has no playbooks yet.")
}

// Every member of a project finds the platform's playbooks there, next to the
// built-in ones, and its variables that each references, with those that the
// project lacks marked.
func TestPlatformPlaybooksInProject(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withBuiltinsLab(api)
	catalog := playbooksURL(lab) + "/platform"
	admin := signedInAs(t, api, adminEmail)
	checkPage(t, "GET the catalog, without any, as the admin", admin.get(catalog), http.StatusOK, "Create one under Administration")
	checkPage(t, "GET the catalog, without any, as a reader", signedInAs(t, api, runReaderEmail).get(catalog), http.StatusOK, "Its admins create them.")
	checkInOrder(t, "GET the playbooks", admin.get(playbooksURL(lab)),
		`<a href="`+catalog+`" class="btn btn-secondary">Platform playbooks</a>`,
		`<a href="`+builtinsURL(lab)+`" class="btn btn-secondary">Built-in playbooks</a>`)

	pb := api.addPlatformPlaybook("Create a VM", masterPlaybook)
	pb.description = "On <Proxmox>."
	page := platformURL(lab, pb.id)
	for _, email := range []string{adminEmail, runReaderEmail} {
		rec := signedInAs(t, api, email).get(catalog)
		checkPage(t, "GET the catalog, as "+email, rec, http.StatusOK, "On <Proxmox>.")
		checkHTML(t, "GET the catalog, as "+email, rec, `<title>Platform playbooks · Lab · myLab</title>`, `<a href="`+page+`" class="link">Create a VM</a>`)
	}

	// The page shows the content, read-only, and what each viewer may do.
	// Lab has GREETING, and lacks TOKEN: a viewer who may read its variables
	// sees that, and one who may create them too has the link.
	const missing = `<span class="tag font-mono wrap-anywhere">TOKEN</span>`
	create := `<a href="/projects/` + lab.id + `/variables/new?name=TOKEN" class="link">Create variable<span class="sr-only"> TOKEN</span></a>`
	api.addUser("val@lab.test", "Val Variables", "")
	api.addRole("variable-reader", "project", []string{"project.read", "variables.read"})
	lab.roles["val@lab.test"] = []string{"variable-reader"}
	for _, tc := range []struct {
		email                              string
		edit, runs, run, marked, canCreate bool
	}{
		{adminEmail, true, true, true, true, true},
		{runStarterEmail, false, true, true, false, false},
		{runReaderEmail, false, true, false, false, false},
		{"val@lab.test", false, false, false, true, false},
	} {
		rec := signedInAs(t, api, tc.email).get(page)
		checkPage(t, "GET the playbook, as "+tc.email, rec, http.StatusOK, "On <Proxmox>.", "None: every play runs on the master")
		checkHTML(t, "GET the playbook, as "+tc.email, rec, `<code-editor kind="playbook" document="platform-`+pb.id+`" class="block">`, "readonly", missing)
		body := rec.Body.String()
		for what, has := range map[string]struct {
			html string
			want bool
		}{
			"Edit playbook":   {`<a href="` + adminPlaybookPath(pb.id) + `" class="btn btn-secondary">Edit playbook</a>`, tc.edit},
			"Runs":            {`<a href="` + runsURL(lab) + `?platform_playbook_id=` + pb.id + `" class="btn btn-secondary">Runs</a>`, tc.runs},
			"Run playbook":    {`<a href="` + page + `/run" class="btn btn-primary">Run playbook</a>`, tc.run},
			"Create variable": {create, tc.canCreate},
		} {
			if got := strings.Contains(body, has.html); got != has.want {
				t.Errorf("GET the playbook, as %s: %s shows %t, want %t", tc.email, what, got, has.want)
			}
		}
		if n := strings.Count(body, "Missing"); (n == 1) != tc.marked || n > 1 {
			t.Errorf("GET the playbook, as %s: %d variables marked Missing, want TOKEN's: %t", tc.email, n, tc.marked)
		}
	}
	checkPage(t, "GET one that doesn't exist", admin.get(platformURL(lab, "nope")), http.StatusNotFound, "Page not found")
	checkPage(t, "GET it in a project that the viewer doesn't see", signedInAs(t, api, memberEmail).get("/projects/nope/playbooks/platform"),
		http.StatusNotFound, "Page not found")
}

// A playbook that runs on the master alone runs in a project without
// servers, whose form has none to choose. Each run keeps what it ran.
func TestRunPlatformPlaybookOnMaster(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withRunsLab(api)
	empty := api.addProject("Empty", map[string][]string{runStarterEmail: {runStarter}, runReaderEmail: {runReader}})
	api.addVariable(empty, "GREETING", "Hello", false)
	pb := api.addPlatformPlaybook("Create a VM", masterPlaybook)
	form := platformURL(empty, pb.id) + "/run"
	b := signedInAs(t, api, runStarterEmail)

	rec := b.get(form)
	checkPage(t, "GET the run's form", rec, http.StatusOK, "Run Create a VM",
		"The run executes version 1 of the platform playbook on the master, as a uid of its own, and on none of the project's servers.",
		"Every play of the playbook targets localhost, so the run needs none of the project's servers.", "It still runs code on the master")
	checkHTML(t, "GET the run's form", rec, `id="mode"`, `id="extra_vars"`, `id="timeout"`, `<span class="tag font-mono wrap-anywhere">TOKEN</span>`,
		`<a href="`+platformURL(empty, pb.id)+`" class="btn btn-secondary">Cancel</a>`)
	if body := rec.Body.String(); strings.Contains(body, `name="server_id"`) || strings.Contains(body, `<legend class="label">Servers</legend>`) {
		t.Error("GET the run's form: it has servers to choose, want none")
	}

	// A variable that the project lacks shows on the form.
	values := func() url.Values {
		return url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"run"}, "extra_vars": {`{"size": 2}`}, "timeout": {"5"},
			// As a form posts them that was open when the playbook changed.
			"server_id": {"srv-stale"}}
	}
	rec = b.postValues(form, values())
	checkPage(t, "POST without TOKEN", rec, http.StatusUnprocessableEntity, "Run not started.", "variables that neither the project nor the platform has")
	checkInOrder(t, "POST without TOKEN", rec, `<h2 id="missing-variables"`, `<span class="font-mono text-code-02 wrap-anywhere">TOKEN</span>`)
	if len(empty.runs) != 0 {
		t.Fatal("POST without TOKEN: a run started")
	}

	api.addVariable(empty, "TOKEN", "t0ken", true)
	rec = b.postValues(form, values())
	if len(empty.runs) != 1 {
		t.Fatalf("POST the run: %d runs, want 1; the page: %s", len(empty.runs), rec.Body)
	}
	first := empty.runs[0]
	checkRedirect(t, "POST the run", rec, runURL(empty, first.id))
	calls := callsOf(api, http.MethodPost, runsAPIPath(empty.id))
	var body map[string]any
	_ = json.Unmarshal([]byte(calls[len(calls)-1].body), &body)
	if body["platform_playbook_id"] != pb.id || body["playbook_id"] != nil || body["builtin"] != nil || body["server_ids"] != nil ||
		body["mode"] != "run" || body["timeout_seconds"] != 300.0 {
		t.Errorf("POST the run: the API got %v", body)
	}
	first.status = runSucceeded

	// The run's page names the platform playbook, links to it, and says that
	// it has no servers.
	rec = b.get(runURL(empty, first.id))
	checkPage(t, "GET the run", rec, http.StatusOK, "None: every play of the playbook runs on the master.")
	checkHTML(t, "GET the run", rec, `<a href="`+platformURL(empty, pb.id)+`" class="link">Create a VM, version 1 (platform playbook)</a>`)

	// A change of the playbook changes what the next run executes, and not
	// the first run's copy.
	checkRedirect(t, "POST a change", signedInAs(t, api, adminEmail).post(adminPlaybookPath(pb.id),
		map[string]string{"name": "Create a VM", "content": "- hosts: localhost\n  tasks: [changed]\n"}), adminPlaybookPath(pb.id))
	b.postValues(form, values())
	if len(empty.runs) != 2 || !strings.Contains(empty.runs[1].content, "changed") || empty.runs[1].version != 2 {
		t.Fatalf("POST the run after the change: the runs %+v", empty.runs)
	}
	empty.runs[1].status = runSucceeded
	checkHTML(t, "GET the first run after the change", b.get(runURL(empty, first.id)), html.EscapeString(masterPlaybook), "version 1 (platform playbook)")

	// Without playbook_runs.execute, the form is the 403 page.
	before := len(callsOf(api, http.MethodPost, runsAPIPath(empty.id)))
	reader := signedInAs(t, api, runReaderEmail)
	checkPage(t, "GET the form, as a reader", reader.get(form), http.StatusForbidden, startRunNotAllowed)
	checkPage(t, "POST the form, as a reader", reader.postValues(form, values()), http.StatusForbidden, startRunNotAllowed)
	if len(callsOf(api, http.MethodPost, runsAPIPath(empty.id))) != before {
		t.Error("POST the form, as a reader: a call to the API, want none")
	}
}

// A playbook with plays on servers has the form of a project's playbook. Its
// runs are tagged Platform, and filtered by it, while it exists.
func TestRunPlatformPlaybookOnServers(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, srv1, _ := withRunsLab(api)
	admin := signedInAs(t, api, adminEmail)
	pb := api.addPlatformPlaybook("Both", bothPlaybook)
	form := platformURL(lab, pb.id) + "/run"
	rec := admin.get(form)
	checkPage(t, "GET the run's form", rec, http.StatusOK, "with the project's servers",
		"None checked targets every server of the project. Its plays on localhost, if any, run on the master either way.")
	checkHTML(t, "GET the run's form", rec, `<legend class="label">Servers</legend>`, `name="server_id" value="`+srv1.id+`"`)
	post := func() *fakeRun {
		t.Helper()
		n := len(lab.runs)
		rec := admin.postValues(form, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}, "server_id": {srv1.id}})
		if len(lab.runs) != n+1 {
			t.Fatalf("POST the run = %d %s", rec.Code, rec.Body)
		}
		return lab.runs[n]
	}
	run := post()
	if len(run.serverIDs) != 1 || run.serverIDs[0] != srv1.id {
		t.Errorf("POST the run: the servers %v, want vm-1", run.serverIDs)
	}
	run.status = runSucceeded
	api.addRun(lab, ping, modeRun, runSucceeded)

	rows := tableRows(admin.get(runsURL(lab)))
	if len(rows) != 2 || strings.Contains(rows[0], "Platform") || !strings.Contains(rows[1], `>Both</a> <span class="tag">Platform</span>`) {
		t.Errorf("GET the runs: %q, want Ping's, then Both's, tagged Platform", rows)
	}
	filtered := runsURL(lab) + "?platform_playbook_id=" + pb.id
	rec = admin.get(filtered)
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], runURL(lab, run.id)) {
		t.Errorf("GET the runs of Both: %d rows, want its run", len(rows))
	}
	checkHTML(t, "GET the runs of Both", rec, `<label for="platform_playbook_id" class="label">Platform playbook</label>`,
		`<option value="`+pb.id+`" selected>Both</option>`, `<a href="`+runsURL(lab)+`" class="btn btn-ghost">Clear</a>`)

	// A server called localhost keeps a platform playbook from running: the
	// form says so, and links to it.
	srv1.name = "localhost"
	rec = admin.postValues(form, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}})
	checkPage(t, "POST with a server called localhost", rec, http.StatusConflict, "Run not started.", "rename it before running a platform playbook")
	checkHTML(t, "POST with a server called localhost", rec, `<a href="/projects/`+lab.id+`/servers/`+srv1.id+`" class="link">localhost</a>`)
	srv1.name = "vm-1"

	// One that no longer passes the validation is the admins' to fix.
	pb.content = "nope"
	checkPage(t, "POST one that's invalid by now", admin.postValues(form, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"check"}}),
		http.StatusUnprocessableEntity, "one of the platform's admins must fix its errors")

	// Once it's deleted, its run keeps its copy, without a link.
	admin.post(adminPlaybookPath(pb.id)+"/delete", nil)
	rec = admin.get(runURL(lab, run.id))
	checkPage(t, "GET the run of a deleted playbook", rec, http.StatusOK, "Run of Both", "Both, version 1")
	checkHTML(t, "GET the run of a deleted playbook", rec, html.EscapeString(bothPlaybook))
	if strings.Contains(rec.Body.String(), platformURL(lab, pb.id)) {
		t.Error("GET the run of a deleted playbook: it links to the playbook")
	}
	checkHTML(t, "GET the runs of a deleted playbook", admin.get(filtered), `<option value="`+pb.id+`" selected>A deleted playbook</option>`)
}
