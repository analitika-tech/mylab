package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The users of the notes' tests: a reader of a project's notes, and a
// writer of them, who reads its variables and servers too.
const (
	noteReaderEmail = "nora@lab.test"
	noteWriterEmail = "will@lab.test"
)

func notesURL(p *fakeProject) string { return "/projects/" + p.id + "/notes" }

// withNotesLab is withRunsLab's lab, with the notes' reader and writer, a
// variable that a note references, a note about it and vm-1, a done note,
// and a platform note about a platform variable.
func withNotesLab(api *fakeAPI) (lab *fakeProject, backup, done, platform *fakeNote) {
	lab, _, _, srv1, _ := withRunsLab(api)
	api.addUser(noteReaderEmail, "Nora Reader", "")
	api.addUser(noteWriterEmail, "Will Writer", "")
	api.addRole("note-reader", "project", []string{"project.read", "notes.read"})
	api.addRole("note-writer", "project", []string{"project.read", "notes.read", "notes.manage", "variables.read", "servers.read"})
	lab.roles[noteReaderEmail] = []string{"note-reader"}
	lab.roles[noteWriterEmail] = []string{"note-writer"}
	api.addVariable(lab, "BACKUP_S3_KEY", "secret-value", true)
	api.addVariable(api.platform, "BACKUP_S3_KEY", "secret-value", true)
	backup = api.addNote(lab, "Rotate the backup key",
		apiNoteRefKey{Type: "variable", ID: fakeVariableID("BACKUP_S3_KEY")}, apiNoteRefKey{Type: "server", ID: srv1.id},
		apiNoteRefKey{Type: "variable", ID: fakeVariableID("GONE")})
	backup.description = "# Steps\n\n1. Create a key in [the storage](https://storage.example.com/access-keys).\n2. Update it.\n\n<script>alert(1)</script>\n"
	backup.labels = []string{"secret-rotation", "backup"}
	backup.links = []apiNoteLink{{URL: "https://storage.example.com/access-keys", Title: "The storage's access keys"},
		{Title: "/etc/backup/s3-key, which sync.sh reads"}}
	done = api.addNote(lab, "Renew the certificate")
	done.state, done.comment, done.doneAt, done.labels = noteDone, "Renewed with certbot.", fakeCreated, []string{"certificate"}
	platform = api.addNote(nil, "Rotate the platform's token", apiNoteRefKey{Type: "platform_variable", ID: fakeVariableID("BACKUP_S3_KEY")})
	// The backup key's note changed last, and the platform's before it: the
	// fake's pages have 2 notes.
	backup.updated = platform.updated.Add(time.Minute)
	return lab, backup, done, platform
}

// The board lists every note that the viewer may read, of both scopes,
// with its scope, labels, references and state; its search and filters go
// to the API, from a query that has only what's set. A member without
// platform_notes.read sees the projects' alone, and no Platform notes.
func TestNotesBoard(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, done, platform := withNotesLab(api)

	rec := signedInAs(t, api, adminEmail).get("/notes")
	checkPage(t, "the admin's board", rec, http.StatusOK, "Rotate the backup key", "Rotate the platform's token",
		"secret-rotation", "BACKUP_S3_KEY", "Platform", "Lab")
	checkHTML(t, "the admin's board", rec,
		`<title>Notes · mylab</title>`,
		`<a href="/notes" class="sidenav-link" aria-current="page">`,
		`<a href="/admin/notes" class="sidenav-link">`,
		`<li id="note-`+backup.id+`" class="note-cols grid`,
		`<a href="`+notesURL(lab)+`/`+backup.id+`" class="link block wrap-anywhere">Rotate the backup key</a>`,
		`<a href="/admin/notes/`+platform.id+`" class="link block wrap-anywhere">`,
		`<a href="`+notesURL(lab)+`" class="link">Lab</a>`,
		`<a href="/admin/notes" class="link">Platform</a>`,
		`<a href="/projects/`+lab.id+`/variables/BACKUP_S3_KEY" class="link">BACKUP_S3_KEY</a>`,
		`<span class="text-muted">Deleted</span>`,
		`<option value="`+lab.id+`">Lab</option>`,
		`<select id="notes-scope" name="scope"`)
	if strings.Contains(rec.Body.String(), "<script>alert") {
		t.Error("the board shows a description's raw HTML")
	}
	// The fake's pages have 2 notes: More notes has the third.
	_, more, _ := strings.Cut(rec.Body.String(), `<a href="/notes?cursor=`)
	more, _, _ = strings.Cut(more, `"`)
	rec = signedInAs(t, api, adminEmail).get("/notes?cursor=" + more)
	checkPage(t, "the board's next page", rec, http.StatusOK, done.title)
	checkHTML(t, "the board's next page", rec, `<a href="/notes" class="btn btn-sm btn-ghost">Newest notes</a>`)

	// The form's query, with its empty fields, goes to the board's own.
	checkRedirect(t, "the filters' form", signedInAs(t, api, adminEmail).get("/notes?q=backup&scope=&project=&label=&state="),
		"/notes?q=backup")
	rec = signedInAs(t, api, adminEmail).get("/notes?q=backup")
	checkPage(t, "a search", rec, http.StatusOK, "Rotate the backup key")
	if contains(rec, "Renew the certificate") {
		t.Error("a search for backup has the certificate's note")
	}
	calls := api.callsTo("/notes")
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "q=backup") || !strings.Contains(last.query, "limit=50") {
		t.Errorf("the board's query %q", last.query)
	}
	rec = signedInAs(t, api, adminEmail).get("/notes?scope=platform")
	if contains(rec, "Rotate the backup key") || !contains(rec, "Rotate the platform's token") {
		t.Error("the platform's scope has another note, or lacks its own")
	}
	checkHTML(t, "a filter", rec, `<details class="filters panel group" open>`)
	rec = signedInAs(t, api, adminEmail).get("/notes?label=certificate&state=done")
	if !contains(rec, done.title) || contains(rec, backup.title) {
		t.Error("the label and state filters")
	}
	// A filter that the API refuses shows under its field.
	rec = signedInAs(t, api, adminEmail).get("/notes?label=Not+A+Label")
	checkPage(t, "a wrong label", rec, http.StatusUnprocessableEntity, "Filters not applied.", "Label isn't a label.")

	// A project's notes on the board are the reader's; the platform's
	// aren't, and the platform's scope isn't a filter.
	rec = signedInAs(t, api, noteReaderEmail).get("/notes")
	checkPage(t, "the reader's board", rec, http.StatusOK, backup.title, done.title)
	for _, unwanted := range []string{platform.title, `href="/admin/notes"`, `name="scope"`} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("the reader's board has %s", unwanted)
		}
	}
	// The reader reads neither the variable nor the server: hidden.
	checkHTML(t, "the reader's board", rec, `<span>Variable</span> <span class="text-muted">Hidden</span>`)
	rec = signedInAs(t, api, memberEmail).get("/notes")
	checkPage(t, "a maintainer's board", rec, http.StatusOK, "There are no notes yet.")
}

// A project's Notes lists its notes, with New note for holders of
// notes.manage, in its side navigation for holders of notes.read; the
// 403 page without it. Platform notes is for holders of
// platform_notes.read.
func TestNoteLists(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, platform := withNotesLab(api)
	list := notesURL(lab)

	rec := signedInAs(t, api, noteWriterEmail).get(list)
	checkPage(t, "the writer's notes", rec, http.StatusOK, backup.title, "Renew the certificate")
	checkHTML(t, "the writer's notes", rec,
		`<title>Notes · Lab · mylab</title>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+list+`/new" class="btn btn-primary">New note</a>`,
		`class="note-cols note-cols-scoped grid`)
	if contains(rec, platform.title) {
		t.Error("the project's notes have the platform's")
	}
	rec = signedInAs(t, api, noteReaderEmail).get(list)
	checkPage(t, "the reader's notes", rec, http.StatusOK, backup.title)
	if contains(rec, "New note") {
		t.Error("the reader may add a note")
	}
	// Archived notes show only on request.
	backup.state = noteArchived
	if rec = signedInAs(t, api, noteReaderEmail).get(list); contains(rec, backup.title) {
		t.Error("the list has the archived note")
	}
	if rec = signedInAs(t, api, noteReaderEmail).get(list + "?state=archived"); !contains(rec, backup.title) {
		t.Error("the archived notes lack the archived note")
	}
	backup.state = noteOpen

	// Without notes.read: no link, and the 403 page.
	rec = signedInAs(t, api, memberEmail).get(list)
	checkPage(t, "the notes without notes.read", rec, http.StatusForbidden, "requires the permission notes.read")
	if strings.Contains(rec.Body.String(), `href="`+list+`"`) {
		t.Error("the side navigation links the notes without notes.read")
	}

	// The platform's notes are the admin's.
	rec = signedInAs(t, api, adminEmail).get("/admin/notes")
	checkPage(t, "the platform's notes", rec, http.StatusOK, platform.title, "Only admins read them.")
	checkHTML(t, "the platform's notes", rec, `<a href="/admin/notes/new" class="btn btn-primary">New note</a>`)
	if contains(rec, backup.title) {
		t.Error("the platform's notes have a project's")
	}
	checkPage(t, "the platform's notes, as a member", signedInAs(t, api, memberEmail).get("/admin/notes"),
		http.StatusForbidden, "requires the permission platform_notes.read")
}

// A note's page renders its description as the docs do, without raw HTML,
// links its references to their pages, strikes the deleted ones through,
// and shows its links and labels; Edit, Mark done, Archive and Delete are
// for holders of notes.manage alone.
func TestNotePage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, done, _ := withNotesLab(api)
	page := notesURL(lab) + "/" + backup.id

	rec := signedInAs(t, api, noteWriterEmail).get(page)
	checkPage(t, "the note", rec, http.StatusOK, "Rotate the backup key", "Open", "secret-rotation",
		"The storage's access keys", "/etc/backup/s3-key, which sync.sh reads", "vm-1")
	checkHTML(t, "the note", rec,
		`<title>Rotate the backup key · Lab · mylab</title>`,
		`<a href="`+notesURL(lab)+`" class="sidenav-link" aria-current="page">`,
		`<article aria-label="Description" class="doc max-w-3xl">`,
		`<h2 id="md-steps">Steps<a href="#md-steps" class="doc-anchor"`,
		`<a href="https://storage.example.com/access-keys">the storage</a>`,
		`<a href="/projects/`+lab.id+`/variables/BACKUP_S3_KEY" class="link">BACKUP_S3_KEY</a>`,
		`<del>Variable <span class="font-mono text-code-01">var-GONE</span></del>`,
		`<a href="https://storage.example.com/access-keys" class="link" rel="noreferrer">The storage&#39;s access keys</a>`,
		`<a href="`+page+`/edit" class="btn btn-primary">Edit</a>`,
		`<form method="post" action="`+page+`/done"`,
		`<form method="post" action="`+page+`/archive">`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete note</a>`)
	if strings.Contains(rec.Body.String(), "<script>alert") {
		t.Error("the note's page renders raw HTML")
	}
	// A reader sees it without the buttons.
	rec = signedInAs(t, api, noteReaderEmail).get(page)
	checkPage(t, "the reader's note", rec, http.StatusOK, backup.title)
	for _, unwanted := range []string{"/edit", "/done", "/archive", "/delete", "Mark done"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("the reader's note has %s", unwanted)
		}
	}
	// A done note shows what was done, and Reopen.
	rec = signedInAs(t, api, noteWriterEmail).get(notesURL(lab) + "/" + done.id)
	checkPage(t, "the done note", rec, http.StatusOK, "Done", "Renewed with certbot.")
	checkHTML(t, "the done note", rec, `action="`+notesURL(lab)+`/`+done.id+`/reopen"`)
	checkPage(t, "a note of another scope", signedInAs(t, api, noteWriterEmail).get(notesURL(lab)+"/no-such-note"),
		http.StatusNotFound)
}

// The editor of a new note starts with the references of its address, as a
// resource's Add a note has them; Preview renders the description; Find
// lists the type's resources; and Save creates the note, with the form's
// values as the API's fields, and shows what the API refused beside its
// field.
func TestCreateNote(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _, _ := withNotesLab(api)
	newPath := notesURL(lab) + "/new"
	b := signedInAs(t, api, noteWriterEmail)

	ref := "variable:" + fakeVariableID("BACKUP_S3_KEY")
	rec := b.get(newPath + "?ref=" + url.QueryEscape(ref))
	checkPage(t, "the new note", rec, http.StatusOK, "New note", "Variable BACKUP_S3_KEY", "secret-rotation", "certificate")
	checkHTML(t, "the new note", rec,
		`<form method="post" action="`+newPath+`" class="panel space-y-8 p-4">`,
		`name="ref" value="`+ref+`" type="checkbox" class="peer checkbox" checked>`,
		`<option value="variable" selected>Variable</option>`,
		`<option value="server">Server</option>`,
		`name="find" value="1" formaction="`+newPath+`#note-refs"`,
		`name="preview" value="1" formaction="`+newPath+`#note-preview"`)
	if strings.Contains(rec.Body.String(), `<option value="registry"`) {
		t.Error("the picker offers a type that the writer may not list")
	}

	form := url.Values{"title": {"Rotate the key"}, "description": {"## Steps\r\n\r\nRun `sync.sh`.\r\n"},
		"label": {"backup"}, "new_labels": {"rotation, yearly"}, "ref": {ref}, "ref_type": {"server"}, "ref_q": {"vm-2"},
		"links": {"https://example.com/keys Keys\r\n\r\n/etc/key"}}
	// Preview renders the description beside it.
	preview := url.Values{"preview": {"1"}}
	for k, v := range form {
		preview[k] = v
	}
	rec = b.postValues(newPath, preview)
	checkPage(t, "the preview", rec, http.StatusOK, "Preview")
	checkHTML(t, "the preview", rec, `<section id="note-preview"`, `<h2 id="md-steps">Steps`, `<code>sync.sh</code>`,
		`value="Rotate the key"`)
	// Find lists the servers that match, but those that the note has.
	find := url.Values{"find": {"1"}}
	for k, v := range form {
		find[k] = v
	}
	rec = b.postValues(newPath, find)
	checkPage(t, "the picker", rec, http.StatusOK, "Server vm-2", "Variable BACKUP_S3_KEY")
	if contains(rec, "Server vm-1") {
		t.Error("the picker lists vm-1 for vm-2")
	}
	srv2 := lab.servers[1]
	form["ref"] = append(form["ref"], "server:"+srv2.id)

	rec = b.postValues(newPath, form)
	calls := api.callsTo("/projects/" + lab.id + "/notes")
	last := calls[len(calls)-1]
	for _, want := range []string{`"title":"Rotate the key"`, `"description":"## Steps\n\nRun ` + "`sync.sh`" + `.\n"`,
		`"labels":["backup","rotation","yearly"]`,
		`"refs":[{"type":"variable","id":"var-BACKUP_S3_KEY"},{"type":"server","id":"` + srv2.id + `"}]`,
		`"links":[{"url":"https://example.com/keys","title":"Keys"},{"title":"/etc/key"}]`} {
		if last.method != http.MethodPost || !strings.Contains(last.body, want) {
			t.Errorf("the creation's body %s lacks %s", last.body, want)
		}
	}
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, notesURL(lab)+"/note-") {
		t.Fatalf("the creation: %d to %s", rec.Code, loc)
	}
	checkPage(t, "after the creation", b.get(loc), http.StatusOK, "Note created.", "Rotate the key", "yearly")

	// What the API refuses, beside its field.
	form["new_labels"], form["links"] = []string{"Bad_Label"}, []string{"ftp://example.com/x is text\nhttp:///x Old"}
	rec = b.postValues(newPath, form)
	checkPage(t, "an invalid note", rec, http.StatusUnprocessableEntity, "Note not created.", "Fix the errors below and try again.",
		"The label Bad_Label isn't 1 to 63 lower-case letters", "Line 2: its URL isn't an http or https URL")
	form["new_labels"], form["links"] = nil, nil
	form["ref"] = []string{"server:no-such-server"}
	rec = b.postValues(newPath, form)
	checkPage(t, "a reference that isn't one", rec, http.StatusUnprocessableEntity, "Note not created.",
		"Server no-such-server names no server of the note's scope that you may read.")
	checkHTML(t, "a reference that isn't one", rec, `aria-describedby="note-refs-error"`)

	// The reader may not.
	checkPage(t, "the reader's new note", signedInAs(t, api, noteReaderEmail).get(newPath), http.StatusForbidden,
		"requires the permission notes.manage")
}

// The editor of a note has its values, and sends the fields that differ;
// one that changes nothing calls nothing. An archived note goes back to
// its page.
func TestEditNote(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, _ := withNotesLab(api)
	page := notesURL(lab) + "/" + backup.id
	b := signedInAs(t, api, noteWriterEmail)

	rec := b.get(page + "/edit")
	checkPage(t, "the editor", rec, http.StatusOK, "Edit note", "Variable BACKUP_S3_KEY", "Server vm-1",
		"Variable var-GONE, deleted", "https://storage.example.com/access-keys The storage's access keys")
	checkHTML(t, "the editor", rec, `value="Rotate the backup key"`, `name="label" value="backup" type="checkbox" class="peer checkbox" checked>`)
	form := url.Values{"title": {backup.title}, "description": {backup.description}, "label": backup.labels,
		"links": {"https://storage.example.com/access-keys The storage's access keys\n/etc/backup/s3-key, which sync.sh reads"}}
	for _, r := range backup.refs {
		form.Add("ref", r.Type+":"+r.ID)
	}
	before := len(api.callsTo("/projects/" + lab.id + "/notes/" + backup.id))
	rec = b.postValues(page+"/edit", form)
	checkRedirect(t, "a change of nothing", rec, page)
	if n := len(api.callsTo("/projects/" + lab.id + "/notes/" + backup.id)); n != before+1 {
		t.Errorf("a change of nothing called the API %d times, want the GET alone", n-before)
	}
	// A new title, and no more deleted reference.
	form.Set("title", "Rotate the backup storage's key")
	form["ref"] = form["ref"][:2]
	rec = b.postValues(page+"/edit", form)
	checkRedirect(t, "a change", rec, page)
	calls := api.callsTo("/projects/" + lab.id + "/notes/" + backup.id)
	last := calls[len(calls)-1]
	if last.method != http.MethodPatch || !strings.Contains(last.body, `"title":"Rotate the backup storage's key"`) ||
		!strings.Contains(last.body, `"refs":[`) || strings.Contains(last.body, `"description"`) ||
		strings.Contains(last.body, `"labels"`) || strings.Contains(last.body, `"links"`) {
		t.Errorf("the change's body %s", last.body)
	}
	if len(backup.refs) != 2 {
		t.Errorf("the note's references %v", backup.refs)
	}
	// An archived note is read-only.
	backup.state = noteArchived
	checkRedirect(t, "an archived note's editor", b.get(page+"/edit"), page)
	checkPage(t, "an archived note", b.get(page), http.StatusOK, "The note is archived.", "Archived.")
}

// Mark done takes a comment, Archive and Reopen change the state, and
// Delete asks first; each goes back with a flash.
func TestNoteActions(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, platform := withNotesLab(api)
	page := notesURL(lab) + "/" + backup.id
	b := signedInAs(t, api, noteWriterEmail)

	rec := b.post(page+"/done", map[string]string{"comment": strings.Repeat("x", 10001)})
	checkPage(t, "a long comment", rec, http.StatusUnprocessableEntity, "Note not marked done.",
		"The comment is longer than 10000 characters.")
	checkRedirect(t, "done", b.post(page+"/done", map[string]string{"comment": "Rotated in the storage\r\nand in mylab"}), page)
	if backup.state != noteDone || backup.comment != "Rotated in the storage\nand in mylab" {
		t.Errorf("the done note: %s, %q", backup.state, backup.comment)
	}
	checkPage(t, "after done", b.get(page), http.StatusOK, "Note marked done.", "Rotated in the storage")
	checkRedirect(t, "done again", b.post(page+"/done", nil), page)
	checkPage(t, "after done again", b.get(page), http.StatusOK, "Note not marked done.", "The note is done already.")
	checkRedirect(t, "archive", b.post(page+"/archive", nil), page)
	if backup.state != noteArchived {
		t.Errorf("the archived note: %s", backup.state)
	}
	checkRedirect(t, "reopen", b.post(page+"/reopen", nil), page)
	if backup.state != noteOpen {
		t.Errorf("the reopened note: %s", backup.state)
	}
	checkPage(t, "an action that isn't one", b.post(page+"/explode", nil), http.StatusNotFound)
	checkPage(t, "the reader's done", signedInAs(t, api, noteReaderEmail).post(page+"/done", nil), http.StatusForbidden)

	rec = b.get(page + "/delete")
	checkPage(t, "the delete page", rec, http.StatusOK, "Delete note", backup.title, "only the audit log keeps what it said")
	checkRedirect(t, "delete", b.post(page+"/delete", nil), notesURL(lab))
	if api.fakeNoteByID(backup.id) != nil {
		t.Error("the note is still there")
	}
	// The platform's, as the admin.
	admin := signedInAs(t, api, adminEmail)
	checkRedirect(t, "the platform's done", admin.post("/admin/notes/"+platform.id+"/done", map[string]string{"comment": "Rotated"}),
		"/admin/notes/"+platform.id)
	if platform.state != noteDone || platform.comment != "Rotated" {
		t.Errorf("the platform's done note: %s, %q", platform.state, platform.comment)
	}
}

// A resource's page has the Notes box: the notes that the viewer may read
// that reference it, and Add a note, which opens the editor with it filled
// in, for those who may add one.
func TestNotesBox(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, platform := withNotesLab(api)
	variable := "/projects/" + lab.id + "/variables/BACKUP_S3_KEY"

	rec := signedInAs(t, api, noteWriterEmail).get(variable)
	checkPage(t, "the variable's notes", rec, http.StatusOK, "Notes", backup.title)
	checkHTML(t, "the variable's notes", rec,
		`<a href="`+notesURL(lab)+`/`+backup.id+`" class="link block wrap-anywhere">`,
		`<a href="`+notesURL(lab)+`/new?ref=variable%3A`+fakeVariableID("BACKUP_S3_KEY")+`" class="btn btn-sm btn-ghost">Add a note</a>`)
	// The notes are the variable's get's (NOTE-03): the page reads no list.
	if calls := api.callsTo("/notes"); len(calls) != 0 {
		t.Errorf("the variable's page listed the board: %v", calls)
	}
	// A dated, overdue note says so.
	backup.due = time.Now().Add(-time.Hour)
	checkPage(t, "an overdue note", signedInAs(t, api, noteWriterEmail).get(variable), http.StatusOK, "Due ", "Overdue")
	// A server's page, without a note about it but the backup key's.
	srv := lab.servers[1]
	rec = signedInAs(t, api, noteWriterEmail).get("/projects/" + lab.id + "/servers/" + srv.id)
	checkPage(t, "a server without notes", rec, http.StatusOK, "No open or done notes are about this server.")

	// The admin's platform variable has the platform's.
	rec = signedInAs(t, api, adminEmail).get("/admin/variables/BACKUP_S3_KEY")
	checkPage(t, "the platform variable's notes", rec, http.StatusOK, platform.title)
	checkHTML(t, "the platform variable's notes", rec,
		`<a href="/admin/notes/new?ref=platform_variable%3A`+fakeVariableID("BACKUP_S3_KEY")+`"`)
	// Without notes.read, no box.
	api.addRole("var-reader", "project", []string{"project.read", "variables.read"})
	lab.roles[noteReaderEmail] = []string{"var-reader"}
	if rec = signedInAs(t, api, noteReaderEmail).get(variable); contains(rec, "Add a note") || contains(rec, backup.title) {
		t.Error("the variable's page has notes without notes.read")
	}
}

// The lists sort by what's due first, as the API does with sort=due, or by
// the newest change; their Due column shows each date, and Overdue or Due
// soon while it's open; the Date filter is the API's due_before.
func TestNoteListsDates(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, done, _ := withNotesLab(api)
	soon := api.addNote(lab, "Renew the domain")
	soon.due, soon.alert, soon.lead, soon.repeat = time.Now().Add(48*time.Hour), true, []string{"7d", "1d"}, "12mo"
	backup.due = time.Now().Add(-time.Hour)
	b := signedInAs(t, api, noteWriterEmail)

	rec := b.get(notesURL(lab))
	checkPage(t, "the notes by date", rec, http.StatusOK, "Due (UTC)", "Overdue", "Due soon", "Repeats every 12 months")
	calls := api.callsTo("/projects/" + lab.id + "/notes")
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "sort=due") {
		t.Errorf("the list's query %q", last.query)
	}
	// What's due first: the overdue note, then the one due soon.
	body := rec.Body.String()
	if i, j := strings.Index(body, backup.title), strings.Index(body, soon.title); i < 0 || j < 0 || i > j {
		t.Errorf("the notes aren't by date: %d, %d", i, j)
	}
	rec = b.get(notesURL(lab) + "?sort=updated")
	calls = api.callsTo("/projects/" + lab.id + "/notes")
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "sort=updated") {
		t.Errorf("the newest change's query %q", last.query)
	}
	checkHTML(t, "the newest change first", rec, `<option value="updated" selected>Newest change first</option>`)
	// The Date filter.
	rec = b.get(notesURL(lab) + "?due=7d")
	calls = api.callsTo("/projects/" + lab.id + "/notes")
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "due_before=") {
		t.Errorf("the date filter's query %q", last.query)
	}
	if !contains(rec, soon.title) || contains(rec, done.title) {
		t.Error("the notes due within 7 days")
	}
	checkRedirect(t, "a date filter that isn't one", b.get(notesURL(lab)+"?due=never"), notesURL(lab))
}

// The editor has the date, Raise an alert, the lead times and the repeat,
// which a new note sends as the API's fields; a change sends those that
// differ, and an empty date removes it.
func TestNoteDates(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, _ := withNotesLab(api)
	newPath := notesURL(lab) + "/new"
	b := signedInAs(t, api, noteWriterEmail)

	rec := b.get(newPath)
	checkHTML(t, "the editor's date", rec, `name="due_at" type="text"`, `name="alert" value="1" type="checkbox"`,
		`name="lead" type="text"`, `name="repeat" type="text"`)
	form := url.Values{"title": {"Renew the certificate"}, "due_at": {"2027-12-09 17:59"}, "alert": {"1"},
		"lead": {"14d, 2d"}, "repeat": {"12mo"}}
	rec = b.postValues(newPath, form)
	calls := api.callsTo("/projects/" + lab.id + "/notes")
	last := calls[len(calls)-1]
	for _, want := range []string{`"due_at":"2027-12-09T17:59:00Z"`, `"alert":true`, `"lead":["14d","2d"]`, `"repeat":"12mo"`} {
		if !strings.Contains(last.body, want) {
			t.Errorf("the creation's body %s lacks %s", last.body, want)
		}
	}
	loc := rec.Header().Get("Location")
	checkPage(t, "the dated note", b.get(loc), http.StatusOK, "Date", "2027-12-09 17:59", "On, 14d and 2d before",
		"Every 12 months")
	// A date that isn't one, and an alert without a date.
	form.Set("due_at", "next year")
	checkPage(t, "a date that isn't one", b.postValues(newPath, form), http.StatusUnprocessableEntity, "Note not created.",
		"Date isn't one")
	form.Set("due_at", "")
	checkPage(t, "an alert without a date", b.postValues(newPath, form), http.StatusUnprocessableEntity,
		"The alert needs a date: a note without a date has no alert.")

	// A change: the date alone, then none.
	backup.due, backup.alert, backup.lead = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), true, []string{"30d", "7d", "1d"}
	page := notesURL(lab) + "/" + backup.id
	rec = b.get(page + "/edit")
	checkHTML(t, "the editor of a dated note", rec, `value="2027-01-01 00:00"`, `value="30d, 7d, 1d"`,
		`name="alert" value="1" type="checkbox" class="peer checkbox" checked`)
	edit := url.Values{"title": {backup.title}, "description": {backup.description}, "label": backup.labels,
		"links":  {"https://storage.example.com/access-keys The storage's access keys\n/etc/backup/s3-key, which sync.sh reads"},
		"due_at": {"2027-02-01"}, "alert": {"1"}, "lead": {"30d, 7d, 1d"}}
	for _, r := range backup.refs {
		edit.Add("ref", r.Type+":"+r.ID)
	}
	checkRedirect(t, "a new date", b.postValues(page+"/edit", edit), page)
	calls = api.callsTo("/projects/" + lab.id + "/notes/" + backup.id)
	if last := calls[len(calls)-1]; last.body != `{"due_at":"2027-02-01T00:00:00Z"}` {
		t.Errorf("the new date's body %s", last.body)
	}
	edit.Set("due_at", "")
	checkRedirect(t, "no date", b.postValues(page+"/edit", edit), page)
	calls = api.callsTo("/projects/" + lab.id + "/notes/" + backup.id)
	if last := calls[len(calls)-1]; last.body != `{"due_at":""}` || !backup.due.IsZero() || backup.alert {
		t.Errorf("no date's body %s, the note's date %v, alert %t", last.body, backup.due, backup.alert)
	}
}

// A note's page has its cycles, its timeline, its alert while it fires,
// and the suggestions, Mark done? and Archive?, with their actions for
// those who may change it.
func TestNotePageHistory(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, backup, _, platform := withNotesLab(api)
	page := notesURL(lab) + "/" + backup.id
	backup.due, backup.alert, backup.lead, backup.repeat = time.Now().Add(24*time.Hour), true, []string{"7d"}, "12mo"
	backup.suggestDone, backup.suggestArchive = true, true
	backup.timeline = []map[string]any{{"id": "ev-2", "occurred_at": time.Now(), "action": "variable.updated",
		"actor":  map[string]any{"type": "user", "id": "u-1", "email": "ada@lab.test"},
		"target": map[string]any{"type": "variable", "id": fakeVariableID("BACKUP_S3_KEY"), "name": "BACKUP_S3_KEY"}}}
	b := signedInAs(t, api, noteWriterEmail)

	// A repeating note stays open, with its next date, and keeps the cycle.
	checkRedirect(t, "done", b.post(page+"/done", map[string]string{"comment": "Rotated"}), page)
	rec := b.get(page)
	checkPage(t, "the repeating note", rec, http.StatusOK, "Open", "Cycles", "Rotated", "Every 12 months", "Mark done?",
		"Archive?", "Timeline", "variable.updated", "Variable BACKUP_S3_KEY", "by ada@lab.test", "note.created")
	checkHTML(t, "the repeating note", rec, `<a href="#note-mark-done-title" class="btn btn-sm btn-ghost">Mark done</a>`,
		`<section id="note-timeline"`)
	if backup.state != noteOpen || backup.due.Before(time.Now().AddDate(1, 0, 0)) {
		t.Errorf("the repeating note: %s, due %v", backup.state, backup.due)
	}
	// A reader has the suggestions without their actions.
	rec = signedInAs(t, api, noteReaderEmail).get(page)
	checkPage(t, "the reader's suggestions", rec, http.StatusOK, "Mark done?", "Archive?",
		"The resources' events need the permission audit.read too.")
	if strings.Contains(rec.Body.String(), `href="#note-mark-done-title"`) {
		t.Error("the reader may mark the note done")
	}

	// Its reminder_due alert, while it fires, links to the note, as does
	// the alerts' table; a platform note's is the platform's.
	a := api.addAlert(lab.id, "reminder_due", "warning", "firing", "x", time.Now())
	a.targetType, a.targetID, a.targetName, a.summary = "note", backup.id, backup.title, "Note due: "+backup.title
	pa := api.addAlert("", "reminder_due", "critical", "firing", "x", time.Now())
	pa.targetType, pa.targetID, pa.targetName, pa.summary = "note", platform.id, platform.title, "Note overdue: "+platform.title
	admin := signedInAs(t, api, adminEmail)
	checkPage(t, "the note's alert", admin.get(page), http.StatusOK, "Note due: "+backup.title)
	rec = admin.get("/alerts")
	checkHTML(t, "the alerts' note", rec, `<a href="`+page+`" class="link">Note `+backup.title+`</a>`,
		`<a href="/admin/notes/`+platform.id+`" class="link">Note Rotate the platform&#39;s token</a>`)
	checkPage(t, "the platform's alert", rec, http.StatusOK, "Platform")
	checkPage(t, "the platform note's alert", admin.get("/admin/notes/"+platform.id), http.StatusOK,
		"Note overdue: "+platform.title)
}
