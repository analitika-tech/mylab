package web

import (
	"crypto/sha256"
	"encoding/hex"
	"html"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The users of the playbooks' tests, besides the fake's admin, who holds no
// role in Lab, but may do anything in it, its member, who maintains it, and
// the viewer of the SSH keys' tests, neither of whom sees its playbooks in
// the fake: one who holds playbookReader, a custom project role that sees
// the playbooks but changes nothing; one who holds playbookWriter, which
// creates and changes them without reading them, and so can't validate
// them; and one who holds playbookEditor, which reads and changes them,
// but neither creates nor deletes them, nor creates variables.
const (
	playbookReaderEmail = "pia@lab.test"
	playbookWriterEmail = "pat@lab.test"
	playbookEditorEmail = "ed@lab.test"
	playbookReader      = "playbook-reader"
	playbookWriter      = "playbook-writer"
	playbookEditor      = "playbook-editor"
)

// The playbooks of the tests: one that pings every server, one that greets
// with two variables, and one that targets localhost, which the API
// refuses.
var (
	pingPlaybook  = "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"
	greetPlaybook = "- hosts: web\n  tasks:\n    - name: Greet\n      ansible.builtin.debug:\n" +
		"        msg: \"{{ mylab_vars.GREETING }}, {{ mylab_vars.TARGET }}\"\n"
	localPlaybook = "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n- hosts: localhost\n  tasks: []\n"
)

// withPlaybooksLab adds the users of the playbooks' tests, and their roles,
// to api, which has the fake's admin and member, and returns Lab, a project
// without playbooks.
func withPlaybooksLab(api *fakeAPI) *fakeProject {
	api.addUser(viewerEmail, "Vic Viewer", "")
	api.addUser(playbookReaderEmail, "Pia Reader", "")
	api.addUser(playbookWriterEmail, "Pat Writer", "")
	api.addUser(playbookEditorEmail, "Ed Editor", "")
	api.addRole(playbookReader, "project", []string{"project.read", "playbooks.read"})
	api.addRole(playbookWriter, "project", []string{"project.read", "playbooks.create", "playbooks.update"})
	api.addRole(playbookEditor, "project", []string{"project.read", "playbooks.read", "playbooks.update"})
	return api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, viewerEmail: {"viewer"}, playbookReaderEmail: {playbookReader},
		playbookWriterEmail: {playbookWriter}, playbookEditorEmail: {playbookEditor},
	})
}

func playbooksURL(p *fakeProject) string           { return "/projects/" + p.id + "/playbooks" }
func playbookURL(p *fakeProject, id string) string { return playbooksURL(p) + "/" + id }

// playbooksNavCurrent is the side navigation's Playbooks link, current.
func playbooksNavCurrent(p *fakeProject) string {
	return `<a href="` + playbooksURL(p) + `" class="sidenav-link" aria-current="page">`
}

// contentArea returns the HTML of the content field of a playbook's form:
// its last attributes, rest, such as `aria-describedby="content-hint">`,
// and its text, content.
func contentArea(rest, content string) string {
	return `<textarea id="content" name="content" rows="20" class="field font-mono text-code-02" spellcheck="false" autocomplete="off" ` +
		rest + "\n" + html.EscapeString(content) + "</textarea>"
}

// validateButtonOf returns the HTML of the Validate button of a playbook's
// form of p.
func validateButtonOf(p *fakeProject) string {
	return `<button type="submit" formaction="` + playbooksURL(p) + `/validate" class="btn btn-secondary">Validate</button>`
}

// problemCell returns the HTML of the position of a problem in the list of
// a playbook's problems: a link to the content, with the problem as data,
// for the code editor.
func problemCell(line, column, severity, message string) string {
	return `<td class="whitespace-nowrap"><a href="#content" class="link" data-line="` + line + `" data-column="` + column +
		`" data-severity="` + severity + `" data-message="` + html.EscapeString(message) + `">Line ` + line + `, column ` + column + `</a></td>`
}

// contentEditor returns the start of the code editor of a playbook's form
// of the playbook named document, or new, which shows the problems that the
// page lists, if problems.
func contentEditor(document string, problems bool) string {
	attrs := ` kind="playbook" document="` + document + `"`
	if problems {
		attrs += ` problems="content-problems"`
	}
	return `<script type="module" src="` + staticPath("code-editor.js") + `"></script><code-editor` + attrs + ` class="block">`
}

// hashOf returns the SHA-256 of content, in lower-case hex.
func hashOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestPlaybooksSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	pb := api.addPlaybook(lab, "Ping", pingPlaybook)
	b := newBrowser(t, Config{}, api, nil)
	page := playbookURL(lab, pb.id)
	for _, target := range []string{playbooksURL(lab), playbooksURL(lab) + "/new", page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for name, target := range map[string]string{
		"Create playbook": playbooksURL(lab), "Validate": playbooksURL(lab) + "/validate", "a playbook": page, "delete": page + "/delete",
	} {
		checkRedirect(t, "POST "+name+", signed out", b.post(target, map[string]string{"name": "x", "content": pingPlaybook}), "/sign-in")
	}
	if calls := len(api.callsTo(apiPlaybooksPath(lab.id))) + len(api.callsTo(apiPlaybookPath(lab.id, pb.id))); calls > 0 {
		t.Errorf("the requests of a browser that's signed out: %d calls of the playbooks, want none", calls)
	}
}

func TestPlaybookList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := playbooksURL(lab)
	createLink := `<a href="` + list + `/new" class="btn btn-primary">Create playbook</a>`

	// Without playbooks, the list says so, and what to do for those who may
	// create one. The side navigation has Playbooks, current, under
	// Provisioning, and the project's members, audit log and settings
	// under Administration.
	rec := admin.get(list)
	checkPage(t, "GET the playbooks, without any", rec, http.StatusOK,
		"The project has no playbooks yet. Create one to run Ansible on the project's servers.")
	checkHTML(t, "GET the playbooks, without any", rec,
		`<title>Playbooks · Lab · myLab</title>`, `<h1 class="text-heading-04">Playbooks</h1>`, createLink, playbooksNavCurrent(lab))
	checkInOrder(t, "GET the playbooks, without any", rec,
		`<p id="nav-provisioning" class="sidenav-title">Provisioning</p>`,
		`<a href="/projects/`+lab.id+`/ssh-keys" class="sidenav-link">`,
		`<a href="/projects/`+lab.id+`/variables" class="sidenav-link">`,
		playbooksNavCurrent(lab),
		`<p id="nav-deployments" class="sidenav-title">Deployments</p>`,
		`<a href="/projects/`+lab.id+`/stacks" class="sidenav-link">`,
		`<p id="nav-monitoring" class="sidenav-title">Monitoring</p>`,
		`<a href="/projects/`+lab.id+`/cluster" class="sidenav-link">`,
		`<p id="nav-administration" class="sidenav-title">Administration</p>`,
		`<a href="/projects/`+lab.id+`/members" class="sidenav-link">`,
		`<a href="/projects/`+lab.id+`/audit-log" class="sidenav-link">`,
		`<a href="/projects/`+lab.id+`/settings" class="sidenav-link">`)

	// The list follows the API's pages, in the order of the IDs, and gets
	// each playbook for the variables that it references. Each name links
	// to its playbook's page.
	ping := api.addPlaybook(lab, "Ping", pingPlaybook)
	greet := api.addPlaybook(lab, "Greet <visitors>", greetPlaybook)
	greet.version = 3
	third := api.addPlaybook(lab, "Third", pingPlaybook)
	for _, email := range []string{adminEmail, playbookReaderEmail} {
		name := "GET the playbooks, as " + email
		gets := len(callsOf(api, http.MethodGet, apiPlaybooksPath(lab.id)))
		rec := signedInAs(t, api, email).get(list)
		checkPage(t, name, rec, http.StatusOK)
		rows := tableRows(rec)
		if len(rows) != 3 {
			t.Fatalf("%s: %d rows, want 3", name, len(rows))
		}
		for i, want := range []struct {
			pb   *fakePlaybook
			name string
			html []string
		}{
			{ping, "Ping", []string{`<td class="font-mono text-code-02">1</td>`, "<td>—</td>"}},
			{greet, "Greet &lt;visitors&gt;", []string{`<td class="font-mono text-code-02">3</td>`,
				`<li class="tag font-mono wrap-anywhere">GREETING</li><li class="tag font-mono wrap-anywhere">TARGET</li>`}},
			{third, "Third", nil},
		} {
			for _, h := range append(want.html, `<a href="`+playbookURL(lab, want.pb.id)+`" class="link">`+want.name+`</a>`,
				`<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`) {
				if !strings.Contains(rows[i], h) {
					t.Errorf("%s: row %d doesn't contain %s", name, i, h)
				}
			}
		}
		if got := len(callsOf(api, http.MethodGet, apiPlaybooksPath(lab.id))) - gets; got != 2 {
			t.Errorf("%s: %d calls of the list, want 2, one for each of its pages", name, got)
		}
		if got, want := contains(rec, "Create playbook"), email == adminEmail; got != want {
			t.Errorf("%s: Create playbook shows %t, want %t", name, got, want)
		}
	}

	// A playbook that's deleted while the list gets the others is left
	// out.
	gone := deletingPlaybook(api, lab, greet.id)
	b := newBrowser(t, Config{}, gone, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	if rows := tableRows(b.get(list)); len(rows) != 2 || strings.Contains(strings.Join(rows, ""), "Greet") {
		t.Errorf("GET the playbooks, one deleted meanwhile: %d rows, want 2, without Greet", len(rows))
	}

	// Those without playbooks.read get the 403 page, without a call, and
	// the side navigation leaves Playbooks out.
	for _, email := range []string{memberEmail, viewerEmail, playbookWriterEmail} {
		calls := len(api.callsTo(apiPlaybooksPath(lab.id)))
		rec := signedInAs(t, api, email).get(list)
		checkPage(t, "GET the playbooks, as "+email, rec, http.StatusForbidden, "Not allowed", playbooksNotAllowed)
		if len(api.callsTo(apiPlaybooksPath(lab.id))) != calls {
			t.Errorf("GET the playbooks, as %s: a call of the list, want none", email)
		}
		if strings.Contains(rec.Body.String(), `href="`+list+`"`) {
			t.Errorf("GET the playbooks, as %s: the side navigation links to them", email)
		}
	}
}

// deletingPlaybook returns api, but for its GETs of the playbook of p with
// id, which get a 404, as if it were deleted after the list.
func deletingPlaybook(api *fakeAPI, p *fakeProject, id string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == apiPath+apiPlaybookPath(p.id, id) {
			writeProblem(w, http.StatusNotFound, "playbook_not_found", "the playbook doesn't exist")
			return
		}
		api.ServeHTTP(w, r)
	})
}

func TestCreatePlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	api.addVariable(lab, "GREETING", "Hello", false)
	admin := signedInAs(t, api, adminEmail)
	list, form := playbooksURL(lab), playbooksURL(lab)+"/new"
	createCall := apiPlaybooksPath(lab.id)
	formStart := `<form method="post" action="` + list + `" class="panel space-y-8 p-4">`

	// The form asks for the playbook's name, its description and its
	// content, in a monospace textarea, and has Validate, then Create
	// playbook.
	rec := admin.get(form)
	checkPage(t, "GET Create playbook", rec, http.StatusOK,
		"Up to 100 characters, unique in the project.",
		"An Ansible playbook: one YAML document, a list of plays, each with the hosts or groups of the project's servers "+
			"that it targets, up to 1 MiB. It isn't encrypted: reference secrets as variables, the project's "+
			"or the platform's, mylab_vars.NAME.")
	checkHTML(t, "GET Create playbook", rec, `<title>Create playbook · Lab · myLab</title>`, themeBackTo(form), playbooksNavCurrent(lab))
	checkInOrder(t, "GET Create playbook", rec,
		formStart,
		nameFieldPrefix+`" class="field" autocomplete="off" required aria-describedby="name-hint">`,
		descriptionPrefix+"</textarea>",
		contentEditor("new", false),
		`<label for="content" class="label">Content</label>`,
		contentArea(`aria-describedby="content-hint">`, ""),
		`</code-editor>`,
		`<a href="`+list+`" class="btn btn-secondary">Cancel</a>`,
		validateButtonOf(lab),
		`<button type="submit" class="btn btn-primary">Create playbook</button>`)

	// Create playbook creates the playbook, and goes to its page, which
	// says that it was created. The API gets the form, with the line
	// breaks of the description and the content as LF.
	rec = admin.post(list, map[string]string{
		"name": "Greet", "description": "Greets.\r\nEveryone.", "content": strings.ReplaceAll(greetPlaybook, "\n", "\r\n"),
	})
	if len(lab.playbooks) != 1 {
		t.Fatalf("POST Create playbook: %d playbooks, want 1", len(lab.playbooks))
	}
	pb := lab.playbooks[0]
	page := playbookURL(lab, pb.id)
	checkRedirect(t, "POST Create playbook", rec, page)
	want := map[string]string{"name": `"Greet"`, "description": `"Greets.\nEveryone."`, "content": mustJSON(t, greetPlaybook)}
	if got := lastBodyOf(t, api, http.MethodPost, createCall); !maps.Equal(got, want) {
		t.Errorf("POST Create playbook: the API got %v, want %v", got, want)
	}
	if pb.content != greetPlaybook || pb.description != "Greets.\nEveryone." || pb.version != 1 {
		t.Errorf("POST Create playbook: the playbook %q, version %d, with %q", pb.description, pb.version, pb.content)
	}
	checkPage(t, "GET the playbook after it", admin.get(page), http.StatusOK, "Playbook created.")

	// A playbook that targets localhost shows the error at its line and
	// column, with its location, and nothing is saved. The form keeps what
	// was posted.
	rec = admin.post(list, map[string]string{"name": "Local", "description": "", "content": localPlaybook})
	checkPage(t, "POST Create playbook, targeting localhost", rec, http.StatusUnprocessableEntity,
		"Playbook not created.", "Its content has 1 error, listed below: fix them and try again.",
		"Targets localhost, which is the master itself: plays run only on the project's servers.")
	checkInOrder(t, "POST Create playbook, targeting localhost", rec,
		errorNotice,
		`<div id="content-problems" class="space-y-4">`,
		`<h2 id="playbook-errors" class="text-heading-compact-01">Errors (1)</h2>`,
		problemCell("4", "10", "error", "Targets localhost, which is the master itself: plays run only on the project's servers.")+
			`<td class="font-mono text-code-02 wrap-anywhere">content[0].hosts</td>`,
		formStart,
		nameFieldPrefix+`Local" class="field"`,
		contentEditor("new", true),
		contentArea(`aria-describedby="content-hint">`, localPlaybook),
		`</code-editor>`)
	if len(lab.playbooks) != 1 {
		t.Errorf("POST Create playbook, targeting localhost: %d playbooks, want 1", len(lab.playbooks))
	}

	// Errors of the other fields go under them.
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		html    []string
	}{
		{"a name that's taken", map[string]string{"name": "Greet"}, http.StatusConflict,
			[]string{`<p id="name-error" class="error">Name is taken.</p>`}},
		{"no name", map[string]string{"name": " "}, http.StatusUnprocessableEntity,
			[]string{`<p id="name-error" class="error">Name is empty.</p>`}},
		{"a description too long", map[string]string{"description": strings.Repeat("d", 10001)}, http.StatusUnprocessableEntity,
			[]string{`<p id="description-error" class="error">Description is longer than 10000 characters.</p>`}},
		{"content too long", map[string]string{"content": "- hosts: all\n#" + strings.Repeat("x", fakeMaxContentBytes)}, http.StatusUnprocessableEntity,
			[]string{`<p id="content-error" class="error">` + contentTooLongError + `</p>`}},
	} {
		values := map[string]string{"name": "Ping", "description": "", "content": pingPlaybook}
		maps.Copy(values, tc.changes)
		rec := admin.post(list, values)
		checkPage(t, "POST Create playbook with "+tc.name, rec, tc.status, "Playbook not created.", "Fix the error below and try again.")
		checkHTML(t, "POST Create playbook with "+tc.name, rec, tc.html...)
	}
	if len(lab.playbooks) != 1 {
		t.Errorf("POST Create playbook, refused: %d playbooks, want 1", len(lab.playbooks))
	}

	// A playbook of 1 MiB saves, though its post is longer than the UI's
	// cap on other forms.
	large := "- hosts: all\n#" + strings.Repeat("x:", (fakeMaxContentBytes-14)/2)
	rec = admin.post(list, map[string]string{"name": "Large", "description": "", "content": large})
	if rec.Code != http.StatusSeeOther || len(lab.playbooks) != 2 || lab.playbooks[1].content != large {
		t.Errorf("POST Create playbook of %d bytes: status %d, %d playbooks; want a 303, and the playbook", len(large), rec.Code, len(lab.playbooks))
	}

	// A failure of the API shows its request ID.
	rec = admin.post(list, map[string]string{"name": brokenName, "description": "", "content": pingPlaybook})
	checkPage(t, "POST Create playbook, failing", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")

	// Those without playbooks.create get the 403 page, without a call. A
	// writer, who may create but not read playbooks, has no Validate.
	for _, email := range []string{playbookReaderEmail, memberEmail} {
		calls := len(api.callsTo(createCall))
		b := signedInAs(t, api, email)
		checkPage(t, "GET Create playbook, as "+email, b.get(form), http.StatusForbidden, createPlaybookNotAllowed)
		checkPage(t, "POST Create playbook, as "+email, b.post(list, map[string]string{"name": "X", "content": pingPlaybook}),
			http.StatusForbidden, createPlaybookNotAllowed)
		if len(api.callsTo(createCall)) != calls {
			t.Errorf("Create playbook, as %s: a call of the API, want none", email)
		}
	}
	rec = signedInAs(t, api, playbookWriterEmail).get(form)
	checkPage(t, "GET Create playbook, as a writer", rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "formaction=") {
		t.Error("GET Create playbook, as a writer: Validate, want none without playbooks.read")
	}
}

// mustJSON returns s as a JSON string.
func mustJSON(t *testing.T, s string) string {
	t.Helper()
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
	return `"` + q + `"`
}

func TestValidatePlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	api.addVariable(lab, "GREETING", "Hello", false)
	admin := signedInAs(t, api, adminEmail)
	validate := playbooksURL(lab) + "/validate"
	createVariable := `<a href="/projects/` + lab.id + `/variables/new?name=TARGET" class="link">Create variable<span class="sr-only"> TARGET</span></a>`

	// Validate on Create playbook's form answers the form again, with what
	// the validation found above it, and saves nothing. A reference to a
	// variable that the project doesn't have is a warning, which links to
	// Create variable, with the name filled in.
	rec := admin.post(validate, map[string]string{"name": "Greet", "description": "Hi.", "content": greetPlaybook})
	checkPage(t, "POST Validate, with a warning", rec, http.StatusOK,
		"Playbook valid, with warnings.", "It has 1 warning, listed below. It can be saved, but its runs fail until the project "+
			"or the platform has the variables that it references. Nothing was saved.",
		"References the variable TARGET, which neither the project nor the platform has: create it before running the playbook.")
	checkInOrder(t, "POST Validate, with a warning", rec,
		warningNotice,
		`<h2 id="playbook-warnings" class="text-heading-compact-01">Warnings (1)</h2>`,
		problemCell("5", "45", "warning",
			"References the variable TARGET, which neither the project nor the platform has: create it before running the playbook."),
		createVariable,
		`<form method="post" action="`+playbooksURL(lab)+`" class="panel space-y-8 p-4">`,
		nameFieldPrefix+`Greet" class="field"`,
		contentEditor("new", true),
		contentArea(`aria-describedby="content-hint">`, greetPlaybook))
	checkHTML(t, "POST Validate, with a warning", rec, `<title>Create playbook · Lab · myLab</title>`, themeBackTo(playbooksURL(lab)+"/new"))
	if len(lab.playbooks) != 0 || len(api.callsTo(apiPlaybooksPath(lab.id))) != 0 {
		t.Error("POST Validate: a playbook saved, want none")
	}
	if got := lastBodyOf(t, api, http.MethodPost, apiPlaybooksPath(lab.id)+"/validate"); !maps.Equal(got, map[string]string{"content": mustJSON(t, greetPlaybook)}) {
		t.Errorf("POST Validate: the API got %v, want the content alone", got)
	}

	// Create variable's form has the name filled in.
	checkHTML(t, "GET Create variable, named", admin.get("/projects/"+lab.id+"/variables/new?name=TARGET"),
		variableNameInput("TARGET", `required aria-describedby="name-hint">`))

	// A valid playbook says so; an invalid one lists its errors.
	checkPage(t, "POST Validate, valid", admin.post(validate, map[string]string{"name": "", "content": pingPlaybook}),
		http.StatusOK, "Playbook valid.", "It has no errors or warnings. Nothing was saved.")
	rec = admin.post(validate, map[string]string{"name": "", "content": localPlaybook + "    - debug: {msg: '{{ mylab_vars.NOPE }}'}\n"})
	checkPage(t, "POST Validate, invalid", rec, http.StatusOK, "Playbook invalid.",
		"It has 1 error and 1 warning, listed below. It can't be saved until its errors are fixed. Nothing was saved.")
	checkInOrder(t, "POST Validate, invalid", rec, errorNotice, "Errors (1)", "Line 4, column 10", "Warnings (1)", "Line 6, column 24")

	// An editor, who may change playbooks but not create them, may not
	// validate Create playbook's form.
	rec = signedInAs(t, api, playbookEditorEmail).post(validate, map[string]string{"playbook_id": "", "content": greetPlaybook})
	checkPage(t, "POST Validate, as an editor", rec, http.StatusForbidden, createPlaybookNotAllowed)

	// On a playbook's page, Validate posts the playbook's ID, and the page
	// answers, with the form as it was posted.
	pb := api.addPlaybook(lab, "Ping", pingPlaybook)
	page := playbookURL(lab, pb.id)
	editor := signedInAs(t, api, playbookEditorEmail)
	rec = editor.get(page)
	checkInOrder(t, "GET a playbook, as an editor", rec,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4"><input type="hidden" name="playbook_id" value="`+pb.id+`">`,
		contentEditor(pb.id, false), validateButtonOf(lab), `<button type="submit" class="btn btn-primary">Save</button>`)
	rec = editor.post(validate, map[string]string{"playbook_id": pb.id, "name": "Pong", "description": "", "content": greetPlaybook})
	checkPage(t, "POST Validate a playbook, as an editor", rec, http.StatusOK, "Playbook valid, with warnings.")
	checkHTML(t, "POST Validate a playbook, as an editor", rec, `<title>Ping · Lab · myLab</title>`, themeBackTo(page),
		nameFieldPrefix+`Pong" class="field"`, contentEditor(pb.id, true), contentArea(`aria-describedby="content-hint">`, greetPlaybook))
	if strings.Contains(rec.Body.String(), "/variables/new?name=") {
		t.Error("POST Validate, as an editor: a link to Create variable, want none without variables.create")
	}
	if pb.name != "Ping" || pb.content != pingPlaybook {
		t.Errorf("POST Validate a playbook: it's %s, %q, want it unchanged", pb.name, pb.content)
	}

	// Validating takes playbooks.read, and the form's permission.
	for _, tc := range []struct {
		email, id, message string
	}{
		{playbookWriterEmail, "", validatePlaybookNotAllowed},
		{playbookReaderEmail, "", createPlaybookNotAllowed},
		{playbookReaderEmail, pb.id, updatePlaybookNotAllowed},
		{memberEmail, pb.id, validatePlaybookNotAllowed},
	} {
		calls := len(api.callsTo(apiPlaybooksPath(lab.id) + "/validate"))
		rec := signedInAs(t, api, tc.email).post(validate, map[string]string{"playbook_id": tc.id, "content": pingPlaybook})
		checkPage(t, "POST Validate, as "+tc.email, rec, http.StatusForbidden, tc.message)
		if len(api.callsTo(apiPlaybooksPath(lab.id)+"/validate")) != calls {
			t.Errorf("POST Validate, as %s: a call of the API, want none", tc.email)
		}
	}
}

func TestPlaybookPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	pb := api.addPlaybook(lab, "Greet", greetPlaybook)
	pb.description = "Greets the <visitors>."
	page := playbookURL(lab, pb.id)
	deleteLink := `<a href="` + page + `/delete" class="btn btn-danger-ghost">Delete playbook</a>`

	// Every reader sees its version, its content's hash and its ID, each
	// with a copy button, the variables that it references, and when it
	// was created and changed.
	for _, email := range []string{adminEmail, playbookReaderEmail, playbookEditorEmail} {
		name := "GET a playbook, as " + email
		rec := signedInAs(t, api, email).get(page)
		checkPage(t, name, rec, http.StatusOK)
		checkHTML(t, name, rec, `<title>Greet · Lab · myLab</title>`, playbooksNavCurrent(lab),
			`<dd id="content-hash" class="font-mono text-code-02 wrap-anywhere">`+hashOf(greetPlaybook)+`</dd>`,
			`<copy-button for="content-hash"`, `<copy-button for="playbook-id"`,
			`<li class="tag font-mono wrap-anywhere">GREETING</li><li class="tag font-mono wrap-anywhere">TARGET</li>`,
			`<dd class="font-mono text-code-02">1</dd>`)
		// The reader sees the content, and the description; the others
		// have them in the form.
		reader := email == playbookReaderEmail
		if got := strings.Contains(rec.Body.String(), `<pre id="content" class="max-h-[40rem] overflow-auto font-mono text-code-02">`+"\n"+html.EscapeString(greetPlaybook)+`</pre>`); got != reader {
			t.Errorf("%s: the content shows read-only %t, want %t", name, got, reader)
		}
		if got := strings.Contains(rec.Body.String(), contentArea(`aria-describedby="content-hint">`, greetPlaybook)); got == reader {
			t.Errorf("%s: the form's content %t, want %t", name, got, !reader)
		}
		if got := contains(rec, "Greets the <visitors>."); !got {
			t.Errorf("%s: the description isn't shown", name)
		}
		if got := strings.Contains(rec.Body.String(), deleteLink); got != (email == adminEmail) {
			t.Errorf("%s: Delete playbook %t, want %t", name, got, email == adminEmail)
		}
	}

	// A playbook that doesn't exist is the 404 page, and those without
	// playbooks.read get the 403 page, without a call.
	checkPage(t, "GET a playbook that doesn't exist", signedInAs(t, api, adminEmail).get(playbookURL(lab, "pb-nope")),
		http.StatusNotFound, "Page not found")
	calls := len(api.callsTo(apiPlaybookPath(lab.id, pb.id)))
	checkPage(t, "GET a playbook, as a writer", signedInAs(t, api, playbookWriterEmail).get(page), http.StatusForbidden, playbooksNotAllowed)
	if len(api.callsTo(apiPlaybookPath(lab.id, pb.id))) != calls {
		t.Error("GET a playbook, as a writer: a call of the API, want none")
	}
}

func TestUpdatePlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	pb := api.addPlaybook(lab, "Ping", pingPlaybook)
	api.addPlaybook(lab, "Greet", greetPlaybook)
	page := playbookURL(lab, pb.id)
	editor := signedInAs(t, api, playbookEditorEmail)

	// Saving the same content changes the name and the description, and
	// not the version; new content adds 1 to it. The API gets every field,
	// with the line breaks as LF.
	rec := editor.post(page, map[string]string{"name": "Ping all", "description": "Pings.\r\nAll.", "content": pingPlaybook})
	checkRedirect(t, "POST a playbook, renamed", rec, page)
	want := map[string]string{"name": `"Ping all"`, "description": `"Pings.\nAll."`, "content": mustJSON(t, pingPlaybook)}
	if got := lastBodyOf(t, api, http.MethodPatch, apiPlaybookPath(lab.id, pb.id)); !maps.Equal(got, want) {
		t.Errorf("POST a playbook: the API got %v, want %v", got, want)
	}
	if pb.name != "Ping all" || pb.description != "Pings.\nAll." || pb.version != 1 {
		t.Errorf("POST a playbook, renamed: %s, %q, version %d", pb.name, pb.description, pb.version)
	}
	checkPage(t, "GET the playbook after it", editor.get(page), http.StatusOK, "Playbook saved.")
	changed := pingPlaybook + "    - ansible.builtin.setup:\n"
	checkRedirect(t, "POST a playbook, changed", editor.post(page, map[string]string{
		"name": "Ping all", "description": "", "content": strings.ReplaceAll(changed, "\n", "\r\n"),
	}), page)
	if pb.content != changed || pb.version != 2 {
		t.Errorf("POST a playbook, changed: version %d, with %q; want version 2", pb.version, pb.content)
	}
	checkHTML(t, "GET the playbook, changed", editor.get(page), `<dd class="font-mono text-code-02">2</dd>`, hashOf(changed))

	// What the API refuses keeps the form as it was posted, and the page
	// shows the playbook as it is.
	rec = editor.post(page, map[string]string{"name": "Ping all", "description": "", "content": localPlaybook})
	checkPage(t, "POST a playbook, targeting localhost", rec, http.StatusUnprocessableEntity, "Playbook not saved.",
		"Its content has 1 error, listed below: fix them and try again.")
	checkHTML(t, "POST a playbook, targeting localhost", rec, contentArea(`aria-describedby="content-hint">`, localPlaybook),
		`<dd class="font-mono text-code-02">2</dd>`)
	rec = editor.post(page, map[string]string{"name": "Greet", "description": "", "content": changed})
	checkPage(t, "POST a playbook, with a name that's taken", rec, http.StatusConflict, "Playbook not saved.", "Name is taken.")
	if pb.content != changed || pb.name != "Ping all" {
		t.Errorf("POST a playbook, refused: %s, %q", pb.name, pb.content)
	}

	// Those without playbooks.update get the 403 page, without a call.
	patches := len(callsOf(api, http.MethodPatch, apiPlaybookPath(lab.id, pb.id)))
	checkPage(t, "POST a playbook, as a reader", signedInAs(t, api, playbookReaderEmail).post(page, map[string]string{
		"name": "X", "content": pingPlaybook,
	}), http.StatusForbidden, updatePlaybookNotAllowed)
	if len(callsOf(api, http.MethodPatch, apiPlaybookPath(lab.id, pb.id))) != patches {
		t.Error("POST a playbook, as a reader: a call of the API, want none")
	}
}

func TestDeletePlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	pb := api.addPlaybook(lab, "Ping", pingPlaybook)
	admin := signedInAs(t, api, adminEmail)
	page := playbookURL(lab, pb.id)

	rec := admin.get(page + "/delete")
	checkPage(t, "GET Delete playbook", rec, http.StatusOK, deletePlaybookWarning, "Ping", "Version 1")
	checkHTML(t, "GET Delete playbook", rec, `<form method="post" action="`+page+`/delete" class="panel space-y-8 p-4">`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a>`)

	// Those without playbooks.delete get the 403 page, without a call.
	for _, email := range []string{playbookEditorEmail, playbookReaderEmail} {
		b := signedInAs(t, api, email)
		checkPage(t, "GET Delete playbook, as "+email, b.get(page+"/delete"), http.StatusForbidden, deletePlaybookNotAllowed)
		checkPage(t, "POST Delete playbook, as "+email, b.post(page+"/delete", nil), http.StatusForbidden, deletePlaybookNotAllowed)
	}
	if len(callsOf(api, http.MethodDelete, apiPlaybookPath(lab.id, pb.id))) != 0 || len(lab.playbooks) != 1 {
		t.Error("Delete playbook, without playbooks.delete: a call of the API, want none")
	}

	checkRedirect(t, "POST Delete playbook", admin.post(page+"/delete", nil), playbooksURL(lab))
	if len(lab.playbooks) != 0 {
		t.Errorf("POST Delete playbook: %d playbooks, want none", len(lab.playbooks))
	}
	checkPage(t, "GET the playbooks after it", admin.get(playbooksURL(lab)), http.StatusOK, "Playbook deleted.")
	checkPage(t, "POST Delete playbook, again", admin.post(page+"/delete", nil), http.StatusNotFound, "Page not found")
}

// A playbook that git manages (GIT-02) is refused by the API, whose
// refusal the forms show as theirs.
func TestManagedPlaybook(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	pb := api.addPlaybook(lab, "Ping", pingPlaybook)
	pb.managed = true
	page := playbookURL(lab, pb.id)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.post(page, map[string]string{"name": "Ping", "description": "Mine", "content": pingPlaybook})
	checkPage(t, "POST a playbook that git manages", rec, http.StatusConflict, "Playbook not saved.",
		"The playbook is managed by git: change its file in the repository, or detach the playbook first.")
	rec = admin.post(page+"/delete", nil)
	checkPage(t, "POST Delete playbook, which git manages", rec, http.StatusConflict, "Playbook not deleted.",
		"The playbook is managed by git: change its file in the repository, or detach the playbook first.")
	if pb.description != "" || len(lab.playbooks) != 1 {
		t.Errorf("the playbook that git manages changed: %+v", pb)
	}
}

// TestPlaybooksFlow is the issue's flow: create a playbook, validate it,
// save it, edit it, and delete it.
func TestPlaybooksFlow(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := playbooksURL(lab)

	checkPage(t, "validate", admin.post(list+"/validate", map[string]string{"name": "Greet", "content": greetPlaybook}),
		http.StatusOK, "Playbook valid, with warnings.")
	checkRedirect(t, "create", admin.post(list, map[string]string{"name": "Greet", "description": "", "content": greetPlaybook}),
		playbookURL(lab, lab.playbooks[0].id))
	page := playbookURL(lab, lab.playbooks[0].id)
	checkRedirect(t, "edit", admin.post(page, map[string]string{"name": "Greet", "description": "", "content": pingPlaybook}), page)
	if pb := lab.playbooks[0]; pb.version != 2 || pb.content != pingPlaybook {
		t.Errorf("edit: version %d, want 2", pb.version)
	}
	checkRedirect(t, "delete", admin.post(page+"/delete", nil), list)
	checkPage(t, "the list", admin.get(list), http.StatusOK, "Playbook deleted.", "The project has no playbooks yet.")
}
