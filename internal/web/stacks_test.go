package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// stackReaderEmail holds stackReader, a custom role that reads stacks, and
// nothing else of them.
const (
	stackReaderEmail = "sam@lab.test"
	stackReader      = "stack-reader"
)

// helloCompose is a stack's Compose file, and helloV2 its next revision.
const (
	helloCompose = "services:\n  web:\n    image: nginx:1.27\n"
	helloV2      = "services:\n  web:\n    image: nginx:1.28\n    environment:\n      GREETING: ${GREETING}\n"
)

func stacksURL(p *fakeProject) string               { return "/projects/" + p.id + "/stacks" }
func stackURL(p *fakeProject, st *fakeStack) string { return stacksURL(p) + "/" + st.id }

// withStacksLab is withRunsLab, whose project has GREETING, with the stack
// hello, and the stack reader.
func withStacksLab(api *fakeAPI) (*fakeProject, *fakeStack) {
	lab, _, _, _, _ := withRunsLab(api)
	hello := api.addStack(lab, "hello", helloCompose)
	api.addUser(stackReaderEmail, "Sam Stacks", "")
	api.addRole(stackReader, "project", []string{"project.read", "stacks.read"})
	lab.roles[stackReaderEmail] = []string{stackReader}
	return lab, hello
}

func TestStackList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	hello.description = "The <hello> app"
	api.addStack(lab, "api", helloCompose)
	api.addStack(lab, "db", helloCompose)
	list := stacksURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// The list has the stacks, a page at a time, each name linking to its
	// page, with its description, escaped, and its latest revision, and
	// Create stack for those who may; Deployments' Stacks is current.
	rec := admin.get(list)
	checkPage(t, "GET the stacks", rec, http.StatusOK, "The <hello> app")
	checkHTML(t, "GET the stacks", rec, `<title>Stacks · Lab · myLab</title>`,
		`<a href="`+stackURL(lab, hello)+`" class="link">hello</a>`, `<a href="`+list+`/new" class="btn btn-primary">Create stack</a>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`)
	next := html.UnescapeString(between(rec.Body.String(), `<a href="`+list+`?`, `" class="btn btn-secondary">Next page</a>`))
	if rows := tableRows(rec); len(rows) != 2 || next == "" {
		t.Fatalf("GET the stacks: %d rows, next %q; want a page of 2, and a next one", len(rows), next)
	}
	if rows := tableRows(admin.get(list + "?" + next)); len(rows) != 1 {
		t.Errorf("GET the stacks' next page: %d rows, want 1", len(rows))
	}

	// A reader sees them, without Create stack; a member without
	// stacks.read gets the 403 page, without a call.
	if body := signedInAs(t, api, stackReaderEmail).get(list).Body.String(); strings.Contains(body, "Create stack") {
		t.Error("GET the stacks, as a reader: Create stack, want none")
	}
	before := len(callsOf(api, http.MethodGet, stacksAPIPath(lab.id)))
	checkPage(t, "GET the stacks, as a member", signedInAs(t, api, memberEmail).get(list), http.StatusForbidden, stacksNotAllowed)
	if len(callsOf(api, http.MethodGet, stacksAPIPath(lab.id))) != before {
		t.Error("GET the stacks, as a member: a call of the API, want none")
	}
}

func TestCreateStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withStacksLab(api)
	list := stacksURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// The form has the name, the description, the Compose file, in the
	// code editor of the compose kind, and what the revision is.
	rec := admin.get(list + "/new")
	checkPage(t, "GET Create stack", rec, http.StatusOK, "Create stack")
	checkHTML(t, "GET Create stack", rec, `<code-editor kind="compose" document="new" class="block">`,
		`<form method="post" action="`+list+`" class="panel space-y-8 p-4">`,
		`<button type="submit" formaction="`+list+`/validate" class="btn btn-secondary">Validate</button>`,
		`id="revision_description" name="revision_description"`)

	// Validate shows the report, and saves nothing: the services, images and
	// variables, and the warnings, with Create variable for one that the
	// project lacks.
	file := "services:\n  web:\n    image: nginx:1.27\n    container_name: web\n    environment:\n      TOKEN: ${API_TOKEN}\n"
	rec = admin.postValues(list+"/validate", url.Values{"name": {"web"}, "content": {strings.ReplaceAll(file, "\n", "\r\n")}})
	checkPage(t, "POST Validate, with warnings", rec, http.StatusOK, "Compose file valid, with warnings.", "nginx:1.27",
		"Container_name isn't supported by docker stack deploy, which ignores it.")
	checkHTML(t, "POST Validate, with warnings", rec, `<li class="tag font-mono wrap-anywhere">API_TOKEN</li>`,
		`data-line="6" data-column="14" data-severity="warning"`,
		`<a href="/projects/`+lab.id+`/variables/new?name=API_TOKEN" class="link">Create variable`,
		`<code-editor kind="compose" document="new" problems="content-problems" class="block">`)
	calls := callsOf(api, http.MethodPost, stacksAPIPath(lab.id)+"/validate")
	if !strings.Contains(calls[0].body, `"stack_name":"web"`) || strings.Contains(calls[0].body, `\r`) {
		t.Errorf("POST Validate: the API got %s", calls[0].body)
	}
	if len(lab.stacks) != 1 {
		t.Error("POST Validate: a stack was created, want none")
	}

	// A file that the API refuses lists its errors, at their positions,
	// and saves nothing; so does a name that's taken, or isn't a name.
	for _, tc := range []struct {
		name   string
		values url.Values
		status int
		html   string
	}{
		{"a build", url.Values{"name": {"web"}, "content": {"services:\n  web:\n    build: .\n"}}, http.StatusUnprocessableEntity,
			`data-line="3" data-column="5" data-severity="error" data-message="The servers build nothing: build and push the image, then set image."`},
		{"a name that's taken", url.Values{"name": {"hello"}, "content": {helloCompose}}, http.StatusConflict,
			`<p id="name-error" class="error">Name is taken.</p>`},
		{"a name that isn't one", url.Values{"name": {"Hello!"}, "content": {helloCompose}}, http.StatusUnprocessableEntity,
			`<p id="name-error" class="error">Name isn&#39;t 1 to 24 lower-case letters`},
		{"a file too long", url.Values{"name": {"big"}, "content": {strings.Repeat("#", 300<<10)}}, http.StatusUnprocessableEntity,
			`<p id="content-error" class="error">Content must be at most 256 KiB (262,144 bytes).</p>`},
	} {
		rec := admin.postValues(list, tc.values)
		checkPage(t, "POST a stack with "+tc.name, rec, tc.status, "Stack not created.")
		checkHTML(t, "POST a stack with "+tc.name, rec, tc.html)
	}
	if len(lab.stacks) != 1 {
		t.Errorf("POST stacks that the API refuses: %d stacks, want 1", len(lab.stacks))
	}

	// Creating sends the fields, with the line breaks as LF, and goes to
	// the stack's page.
	rec = admin.postValues(list, url.Values{
		"name": {"web"}, "description": {"The\r\nsite"}, "content": {strings.ReplaceAll(helloCompose, "\n", "\r\n")},
		"revision_description": {"First"},
	})
	if len(lab.stacks) != 2 {
		t.Fatalf("POST a stack: %d stacks, want 2", len(lab.stacks))
	}
	web := lab.stacks[1]
	checkRedirect(t, "POST a stack", rec, stackURL(lab, web))
	if web.name != "web" || web.description != "The\nsite" || web.latest().content != helloCompose || web.latest().description != "First" {
		t.Errorf("POST a stack: the API got %+v, %+v", web, web.latest())
	}
	checkPage(t, "GET the new stack", admin.get(stackURL(lab, web)), http.StatusOK, "Stack created.", "Its Compose file is revision 1.")

	// A reader gets the 403 page, without a call.
	r := signedInAs(t, api, stackReaderEmail)
	before := len(callsOf(api, http.MethodPost, stacksAPIPath(lab.id)))
	checkPage(t, "GET Create stack, as a reader", r.get(list+"/new"), http.StatusForbidden, createStackNotAllowed)
	checkPage(t, "POST a stack, as a reader", r.postValues(list, url.Values{"name": {"x"}}), http.StatusForbidden, createStackNotAllowed)
	checkPage(t, "POST Validate, as a reader", r.postValues(list+"/validate", url.Values{"content": {helloCompose}}),
		http.StatusForbidden, createStackNotAllowed)
	if len(callsOf(api, http.MethodPost, stacksAPIPath(lab.id))) != before {
		t.Error("POST a stack, as a reader: a call of the API, want none")
	}
}

func TestStackPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)

	// An admin's page has the description's form, and the form that saves
	// a revision, from the latest, with Validate; a reader's, the file
	// read-only.
	rec := admin.get(page)
	checkPage(t, "GET the stack", rec, http.StatusOK, "Save revision", "Save description", "Delete stack")
	checkHTML(t, "GET the stack", rec, `<h1 class="font-mono text-heading-04 wrap-anywhere">hello</h1>`,
		`<a href="`+page+`/revisions" class="btn btn-secondary">Revisions</a>`,
		`<a href="`+page+`/revisions/1" class="link">Revision 1</a>`,
		`<input type="hidden" name="base_revision" value="1">`, `<input type="hidden" name="stack_id" value="`+hello.id+`">`,
		`<code-editor kind="compose" document="`+hello.id+`" class="block">`)
	rec = signedInAs(t, api, stackReaderEmail).get(page)
	checkHTML(t, "GET the stack, as a reader", rec, `readonly`)
	if body := rec.Body.String(); strings.Contains(body, "Save revision") || strings.Contains(body, "Delete stack") {
		t.Error("GET the stack, as a reader: a form, or Delete stack, want neither")
	}

	// Saving a revision sends it with its base, and its description.
	rec = admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {helloV2}, "revision_description": {"Newer nginx"}})
	checkRedirect(t, "POST a revision", rec, page)
	calls := callsOf(api, http.MethodPost, stackAPIPath(lab.id, hello.id)+"/revisions")
	var body map[string]any
	_ = json.Unmarshal([]byte(calls[0].body), &body)
	if body["base_revision"] != float64(1) || body["content"] != helloV2 || body["description"] != "Newer nginx" || len(hello.revisions) != 2 {
		t.Errorf("POST a revision: the API got %s", calls[0].body)
	}
	checkPage(t, "GET the stack after a revision", admin.get(page), http.StatusOK, "Revision 2 saved.")

	// The same content again changes nothing.
	rec = admin.postValues(page, url.Values{"base_revision": {"2"}, "content": {helloV2}})
	checkPage(t, "POST an unchanged revision", rec, http.StatusConflict, "Nothing changed.")

	// The description saves on its own.
	checkRedirect(t, "POST the description", admin.postValues(page, url.Values{"description": {"Hello\r\nworld"}}), page)
	if hello.description != "Hello\nworld" || len(hello.revisions) != 2 {
		t.Errorf("POST the description: %q, %d revisions", hello.description, len(hello.revisions))
	}

	// A file that the API refuses lists its errors.
	rec = admin.postValues(page, url.Values{"base_revision": {"2"}, "content": {"services:\n  web:\n    build: .\n"}})
	checkPage(t, "POST an invalid revision", rec, http.StatusUnprocessableEntity, "Revision not saved.")
	checkHTML(t, "POST an invalid revision", rec, `data-line="3" data-column="5" data-severity="error"`)

	// A reader gets the 403 page, without a call.
	r := signedInAs(t, api, stackReaderEmail)
	checkPage(t, "POST a revision, as a reader", r.postValues(page, url.Values{"content": {helloCompose}}), http.StatusForbidden, updateStackNotAllowed)
	if len(hello.revisions) != 2 {
		t.Error("POST a revision, as a reader: a revision, want none")
	}
	checkPage(t, "GET a stack that doesn't exist", admin.get(stacksURL(lab)+"/nope"), http.StatusNotFound, "Page not found")
}

// TestStackConflict is the issue's second flow: two tabs saving the same
// stack, the second gets the conflict, with a link to compare, and keeps
// its file.
func TestStackConflict(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)

	first := between(admin.get(page).Body.String(), `name="base_revision" value="`, `"`)
	second := between(admin.get(page).Body.String(), `name="base_revision" value="`, `"`)
	checkRedirect(t, "POST the first tab", admin.postValues(page, url.Values{"base_revision": {first}, "content": {helloV2}}), page)
	mine := "services:\n  web:\n    image: nginx:1.29\n"
	rec := admin.postValues(page, url.Values{"base_revision": {second}, "content": {mine}})
	checkPage(t, "POST the second tab", rec, http.StatusConflict, "Revision not saved: another was saved first.",
		"Revision 2 is the latest now, and yours started from revision 1.")
	checkHTML(t, "POST the second tab", rec, `<a href="`+page+`/revisions/1" class="link">Compare revision 1, which yours started from, with the latest</a>`,
		`<input type="hidden" name="base_revision" value="2">`, "nginx:1.29")
	if len(hello.revisions) != 2 {
		t.Fatalf("POST the second tab: %d revisions, want 2", len(hello.revisions))
	}

	// Saving again, from the latest, saves it.
	checkRedirect(t, "POST the second tab again", admin.postValues(page, url.Values{"base_revision": {"2"}, "content": {mine}}), page)
	if len(hello.revisions) != 3 || hello.latest().content != mine {
		t.Errorf("POST the second tab again: %d revisions", len(hello.revisions))
	}
}

// TestRevisions is the issue's first flow: create a stack, save a second
// revision, read the first, and restore it as a third.
func TestRevisions(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withStacksLab(api)
	admin := signedInAs(t, api, adminEmail)
	admin.postValues(stacksURL(lab), url.Values{"name": {"web"}, "content": {helloCompose}})
	web := lab.stacks[1]
	page := stackURL(lab, web)
	checkRedirect(t, "POST revision 2", admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {helloV2}}), page)

	// Revision 1's page has its file, read-only, how it differs from the
	// latest, and Restore.
	rec := admin.get(page + "/revisions/1")
	checkPage(t, "GET revision 1", rec, http.StatusOK, "Compared with the latest, revision 2", "Lines 1 to 5", "Restore revision 1")
	checkHTML(t, "GET revision 1", rec, `<title>Revision 1 of web · Lab · myLab</title>`, `readonly`,
		`<code-editor kind="compose" document="`+web.id+`-1" class="block">`,
		`<tr class="bg-danger/10"><td class="w-12 px-2 text-right text-muted select-none">3</td><td class="w-12 px-2 text-right text-muted select-none"></td>`,
		`<span class="sr-only">Removed: </span>    image: nginx:1.27</td>`, `<span class="sr-only">Added: </span>    image: nginx:1.28</td>`,
		`<form method="post" action="`+page+`/revisions/1/restore"`)

	// Restoring it saves revision 3, restored from 1, and goes to the
	// stack.
	rec = admin.postValues(page+"/revisions/1/restore", url.Values{"description": {"Back to 1.27"}})
	checkRedirect(t, "POST restore", rec, page)
	if len(web.revisions) != 3 || web.latest().source != "restore" || web.latest().restoredFrom != 1 || web.latest().content != helloCompose ||
		web.latest().description != "Back to 1.27" {
		t.Fatalf("POST restore: revision 3 is %+v", web.latest())
	}
	checkPage(t, "GET the stack after a restore", admin.get(page), http.StatusOK, "Revision 1 restored.", "Its Compose file is revision 3 now.")

	// The list is newest first, the latest tagged, a restore's source
	// linking nowhere but saying where it came from.
	rec = admin.get(page + "/revisions")
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[0], "Revision 3") || !strings.Contains(rows[0], "Latest") ||
		!strings.Contains(rows[0], "Restored from revision 1") || !strings.Contains(rows[1], "Revision 2") {
		t.Errorf("GET the revisions: %q, want 3, then 2, on the first page", rows)
	}
	next := html.UnescapeString(between(rec.Body.String(), `<a href="`+page+`/revisions?`, `" class="btn btn-secondary">Next page</a>`))
	if rows := tableRows(admin.get(page + "/revisions?" + next)); len(rows) != 1 || !strings.Contains(rows[0], "Revision 1") {
		t.Errorf("GET the revisions' next page: %q, want revision 1", rows)
	}

	// The latest's page compares nothing, and restores nothing; revision
	// 1's, whose file is the latest's now, is a 409 that says so.
	rec = admin.get(page + "/revisions/3")
	checkPage(t, "GET revision 3", rec, http.StatusOK, "latest revision: its desired state.", "Restored from")
	if body := rec.Body.String(); strings.Contains(body, "Compared with the latest") || strings.Contains(body, "/restore") {
		t.Error("GET the latest revision: a comparison, or Restore, want neither")
	}
	checkPage(t, "GET revision 1, the latest's file", admin.get(page+"/revisions/1"), http.StatusOK, "Their Compose files are the same.")
	checkPage(t, "POST restore of the latest's file", admin.postValues(page+"/revisions/1/restore", url.Values{}), http.StatusConflict,
		"Nothing restored.")
	checkPage(t, "GET a revision that isn't one", admin.get(page+"/revisions/x"), http.StatusNotFound, "Page not found")
	checkPage(t, "GET a revision that doesn't exist", admin.get(page+"/revisions/9"), http.StatusNotFound, "Page not found")

	// A reader reads them, without Restore, and may not restore.
	r := signedInAs(t, api, stackReaderEmail)
	if strings.Contains(r.get(page+"/revisions/2").Body.String(), "/restore") {
		t.Error("GET revision 2, as a reader: Restore, want none")
	}
	checkPage(t, "POST restore, as a reader", r.postValues(page+"/revisions/2/restore", url.Values{}), http.StatusForbidden, updateStackNotAllowed)
}

// A stack that git manages (GIT-03) is refused by the API, whose refusal
// the forms show as theirs.
func TestManagedStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	hello.managed = true
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)
	const refusal = "The stack is managed by git: change its file in the repository, or detach the stack first."

	rec := admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {helloV2}})
	checkPage(t, "POST a revision of a stack that git manages", rec, http.StatusConflict, "Revision not saved.", refusal)
	rec = admin.postValues(page, url.Values{"description": {"Mine"}})
	checkPage(t, "POST the description of a stack that git manages", rec, http.StatusConflict, "Description not saved.", refusal)
	rec = admin.postValues(page+"/delete", url.Values{})
	checkPage(t, "POST Delete stack, which git manages", rec, http.StatusConflict, "Stack not deleted.", refusal)
	if hello.description != "" || len(hello.revisions) != 1 || len(lab.stacks) != 1 {
		t.Errorf("the stack that git manages changed: %+v", hello)
	}
}

func TestDeleteStack(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)

	// The form shows the stack; a stack that may be deployed, or whose
	// deployment is under way, says to remove it from the cluster first.
	checkPage(t, "GET Delete stack", admin.get(page+"/delete"), http.StatusOK, "Deleting never touches the cluster", "Revision 1 is its latest.")
	hello.deployed = true
	checkPage(t, "POST Delete stack, deployed", admin.postValues(page+"/delete", url.Values{}), http.StatusConflict,
		"Stack not deleted.", "It may be in the cluster: remove it from the cluster first.")
	hello.deploying = true
	checkPage(t, "POST Delete stack, deploying", admin.postValues(page+"/delete", url.Values{}), http.StatusConflict,
		"A deployment of it is queued or running")
	hello.deployed, hello.deploying = false, false

	// A reader gets the 403 page, without a call; an admin deletes it.
	r := signedInAs(t, api, stackReaderEmail)
	checkPage(t, "GET Delete stack, as a reader", r.get(page+"/delete"), http.StatusForbidden, deleteStackNotAllowed)
	checkPage(t, "POST Delete stack, as a reader", r.postValues(page+"/delete", url.Values{}), http.StatusForbidden, deleteStackNotAllowed)
	checkRedirect(t, "POST Delete stack", admin.postValues(page+"/delete", url.Values{}), stacksURL(lab))
	if len(lab.stacks) != 0 {
		t.Error("POST Delete stack: the stack is still there")
	}
	checkPage(t, "GET the stacks after deleting one", admin.get(stacksURL(lab)), http.StatusOK, "Stack deleted.")
}
