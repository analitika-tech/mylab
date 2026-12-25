//go:build e2e

package e2e

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// refNames returns a note's references as type:name, or type:deleted.
func refNames(n obj) []string {
	var out []string
	for _, r := range toObjs(n.get("refs")) {
		name := r.str("name")
		if r.get("deleted") == true {
			name = "deleted"
		}
		out = append(out, r.str("type")+":"+name)
	}
	return out
}

// areaNotes: the platform's notes and the project's, which reference
// resources by their IDs (NOTE-01): a rename follows, a deletion shows.
// e2e's operator writes the project's, its viewer reads them, and the admin
// writes the platform's.
func areaNotes(t *testing.T, s *suite) {
	admin, maintainer := s.user(t, "admin"), s.user(t, "maintainer")
	operator, viewer := s.user(t, "operator"), s.user(t, "viewer")

	// The variables that the notes reference: the backup key, and one
	// that goes.
	token := newSecret(t)
	s.secret("BACKUP_S3_KEY's value", token)
	s.run(t, call{user: maintainer, args: []string{"variable", "create", "BACKUP_S3_KEY", "--secret", "--value-file", "-",
		"--description", "The backups' S3 access key, which pg-backup uses"}, stdin: []byte(token + "\n")})
	s.run(t, call{user: maintainer, args: []string{"variable", "create", "E2E_NOTE_TEMP", "--value-file", "-"},
		stdin: []byte("temporary\n")})
	tokenID := s.labObj(t, operator, "variable", "get", "BACKUP_S3_KEY").str("id")
	if tokenID == "" {
		t.Fatal("variable get has no id")
	}

	// 1. As an operator: a note about the token and a server, with its
	// steps from a file.
	steps := "The access key expires on 2027-12-09 at 17:59 UTC.\n\n1. Create a new key in the storage.\n2. Update BACKUP_S3_KEY.\n"
	n := s.run(t, call{user: operator, args: []string{"note", "create", "--title", "Rotate the backup key",
		"--ref", "variable:BACKUP_S3_KEY", "--ref", "server:vm-3", "--ref", "variable:E2E_NOTE_TEMP",
		"--label", "secret-rotation", "--label", "backup",
		"--link", "https://storage.example.com/access-keys The storage's access keys", "--link", "/etc/backup/s3-key, read by sync.sh",
		"-f", "-", "-o", "json"}, stdin: []byte(steps)}).obj(t)
	id := n.str("id")
	mustEqual(t, "the note's state", n.str("state"), "open")
	mustEqual(t, "the note's scope", n.str("scope"), "project")
	mustEqual(t, "the note's references", strings.Join(refNames(n), " "),
		"variable:BACKUP_S3_KEY server:vm-3 variable:E2E_NOTE_TEMP")
	mustEqual(t, "the note's labels", strings.Join(n.strs("labels"), " "), "secret-rotation backup")
	mustEqual(t, "the note's description", n.str("description"), steps)
	links := toObjs(n.get("links"))
	if len(links) != 2 || links[0].str("url") != "https://storage.example.com/access-keys" || links[1].str("url") != "" ||
		links[1].str("title") != "/etc/backup/s3-key, read by sync.sh" {
		t.Errorf("the note's links are %v", n.get("links"))
	}
	mustContain(t, "note get's table", s.lab(t, viewer, "note", "get", id), "Rotate the backup key",
		"variable:BACKUP_S3_KEY", "server:vm-3", "1. Create a new key in the storage.")

	// 2. Found by its reference, and by a word of its description.
	for _, args := range [][]string{
		{"note", "list", "--ref", "variable:BACKUP_S3_KEY"}, {"note", "list", "--ref", "variable:" + tokenID},
		{"note", "list", "-q", "ACCESS KEY"}, {"note", "list", "--label", "backup"}, {"note", "board", "-q", "backup"},
	} {
		if find(s.labObj(t, viewer, args...).items(), "id", id) == nil {
			t.Errorf("labctl %s lacks the note", strings.Join(args, " "))
		}
	}
	if items := s.labObj(t, viewer, "note", "list", "--label", "certificate").items(); len(items) != 0 {
		t.Errorf("the notes labelled certificate are %v", names(items, "title"))
	}

	// 3. A rename shows the new name; a deleted variable shows deleted.
	s.labObj(t, maintainer, "server", "update", "vm-3", "--name", "vm-3-renamed")
	s.lab(t, maintainer, "variable", "delete", "E2E_NOTE_TEMP")
	got := s.labObj(t, viewer, "note", "get", id)
	s.labObj(t, maintainer, "server", "update", "vm-3-renamed", "--name", "vm-3")
	mustEqual(t, "the references after a rename and a deletion", strings.Join(refNames(got), " "),
		"variable:BACKUP_S3_KEY server:vm-3-renamed variable:deleted")

	// The operator changes it: a title, and no more deleted reference.
	n = s.labObj(t, operator, "note", "update", id, "--title", "Rotate the backup storage's key", "--ref", "variable:BACKUP_S3_KEY",
		"--ref", "server:vm-3")
	mustEqual(t, "the changed title", n.str("title"), "Rotate the backup storage's key")
	mustEqual(t, "the changed references", strings.Join(refNames(n), " "), "variable:BACKUP_S3_KEY server:vm-3")

	// 4. Done, then archived: hidden from the list but by --state archived,
	// then open again.
	n = s.labObj(t, operator, "note", "done", id, "--comment", "Rotated in the storage and in mylab")
	mustEqual(t, "the done note's state", n.str("state"), "done")
	mustEqual(t, "the done comment", n.str("done_comment"), "Rotated in the storage and in mylab")
	s.labRefused(t, operator, "note_not_open", "note", "done", id)
	mustEqual(t, "the archived note's state", s.labObj(t, operator, "note", "archive", id).str("state"), "archived")
	if find(s.labObj(t, viewer, "note", "list").items(), "id", id) != nil {
		t.Error("note list has the archived note")
	}
	if find(s.labObj(t, viewer, "note", "list", "--state", "archived").items(), "id", id) == nil {
		t.Error("note list --state archived lacks the archived note")
	}
	if find(s.labObj(t, viewer, "note", "list", "-q", "backup").items(), "id", id) == nil {
		t.Error("a search lacks the archived note")
	}
	s.labRefused(t, operator, "note_archived", "note", "update", id, "--title", "Read-only")
	n = s.labObj(t, operator, "note", "reopen", id)
	if n.str("state") != "open" || n.get("done_at") != nil {
		t.Errorf("the reopened note is %v", n)
	}

	// 5. A viewer reads, and can't write; a non-admin can't read the
	// platform's notes.
	s.labRefused(t, viewer, "permission_denied", "note", "create", "--title", "A viewer's note")
	s.labRefused(t, viewer, "permission_denied", "note", "done", id)
	s.labRefused(t, maintainer, "permission_denied", "note", "list", "--platform")
	s.labRefused(t, operator, "note_ref_not_found", "note", "create", "--title", "x", "--ref", "deployment:"+tokenID)

	// 6. As the admin: a platform note about the platform's variable, in
	// the audit log.
	s.run(t, call{user: admin, args: []string{"platform-variable", "create", "BACKUP_S3_KEY", "--secret", "--value-file", "-"},
		stdin: []byte(token + "\n")})
	pn := s.labObj(t, admin, "note", "create", "--platform", "--title", "Rotate the platform's backup key",
		"--ref", "platform-variable:BACKUP_S3_KEY", "--ref", "user:"+userEmails["operator"], "--label", "secret-rotation")
	mustEqual(t, "the platform note's scope", pn.str("scope"), "platform")
	mustEqual(t, "the platform note's references", strings.Join(refNames(pn), " "),
		"platform_variable:BACKUP_S3_KEY user:"+userEmails["operator"])
	if find(s.labObj(t, admin, "note", "list", "--platform").items(), "id", pn.str("id")) == nil {
		t.Error("note list --platform lacks the platform note")
	}
	mustEqual(t, "note get --platform", s.labObj(t, admin, "note", "get", "--platform", pn.str("id")).str("title"),
		"Rotate the platform's backup key")
	mustEqual(t, "the platform note done", s.labObj(t, admin, "note", "done", "--platform", pn.str("id"),
		"--comment", "Rotated").str("state"), "done")
	mustEqual(t, "the platform note archived", s.labObj(t, admin, "note", "archive", "--platform", pn.str("id")).str("state"),
		"archived")
	mustEqual(t, "the platform note reopened", s.labObj(t, admin, "note", "reopen", "--platform", pn.str("id")).str("state"),
		"open")
	s.labRefused(t, admin, "note_not_found", "note", "get", "--platform", id)
	board := s.labObj(t, admin, "note", "board", "--label", "secret-rotation").items()
	if find(board, "id", pn.str("id")) == nil || find(board, "id", id) == nil {
		t.Errorf("the admin's board has %v", names(board, "title"))
	}
	// The board's table names each note's project, - for the platform's,
	// and the references by labctl's types, as --ref takes them (#198).
	table := s.lab(t, admin, "note", "board", "--label", "secret-rotation")
	mustContain(t, "the board's table", table, "platform-variable:BACKUP_S3_KEY", "user:"+userEmails["operator"])
	for _, row := range []struct{ id, cells string }{{pn.str("id"), " platform - "}, {id, " project e2e "}} {
		i := slices.IndexFunc(strings.Split(table, "\n"), func(l string) bool {
			l = " " + strings.Join(strings.Fields(l), " ") + " "
			return strings.Contains(l, " "+row.id+" ") && strings.Contains(l, row.cells)
		})
		if i < 0 || strings.Contains(table, "platform_variable") {
			t.Errorf("the board's row of %s doesn't have %q, or has the API's types:\n%s", row.id, row.cells, table)
		}
	}
	if board := s.labObj(t, viewer, "note", "board").items(); find(board, "id", pn.str("id")) != nil {
		t.Error("the viewer's board has the platform note")
	}
	events := s.labObj(t, admin, "audit", "list", "--platform", "--action", "note.", "--limit", "200").items()
	var actions []string
	for _, ev := range events {
		if ev.str("target.id") == pn.str("id") || ev.str("target.id") == id {
			actions = append(actions, ev.str("action"))
		}
	}
	for _, want := range []string{"note.created", "note.updated", "note.done", "note.archived", "note.reopened"} {
		if !slices.Contains(actions, want) {
			t.Errorf("the audit log's events of the notes are %v, without %s", actions, want)
		}
	}

	// 7. The web UI (UI-41): the operator adds a note from the variable's
	// page, with a date and its alert, which labctl reads as the page wrote
	// it, which the variable's get has in .notes (NOTE-03), its page lists,
	// and the board's search finds; the viewer reads it without the edit
	// buttons; done, archive and delete in the page, which labctl sees; a
	// non-admin has no Platform notes, and the admin's platform note from
	// Administration is in note list --platform.
	notes := "/projects/" + s.id(t, "project", "e2e") + "/notes"
	variablePage := "/projects/" + s.id(t, "project", "e2e") + "/variables/BACKUP_S3_KEY"
	mustContain(t, "the variable's page", s.webBody(t, operator, variablePage),
		`href="`+notes+`/new?ref=variable%3A`+tokenID+`"`, ">Add a note</a>")
	status, loc := s.webPost(t, operator, notes+"/new", url.Values{"title": {"Rotate the key from the web UI"},
		"description": {"## Steps\n\n1. Rotate it.\n"}, "new_labels": {"web-ui, secret-rotation"},
		"ref": {"variable:" + tokenID}, "links": {"https://storage.example.com/access-keys The storage's access keys"},
		"due_at": {"2027-12-09 17:59"}, "alert": {"1"}, "lead": {"30d, 7d"}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, notes+"/") {
		t.Fatalf("the web UI's New note: %d to %q", status, loc)
	}
	webNote := strings.TrimPrefix(loc, notes+"/")
	got = s.labObj(t, viewer, "note", "get", webNote)
	mustEqual(t, "the web UI's note's title", got.str("title"), "Rotate the key from the web UI")
	mustEqual(t, "the web UI's note's labels", strings.Join(got.strs("labels"), " "), "web-ui secret-rotation")
	mustEqual(t, "the web UI's note's references", strings.Join(refNames(got), " "), "variable:BACKUP_S3_KEY")
	mustEqual(t, "the web UI's note's description", got.str("description"), "## Steps\n\n1. Rotate it.\n")
	mustEqual(t, "the web UI's note's date", got.str("due_at"), "2027-12-09T17:59:00Z")
	if got.get("alert") != true || strings.Join(got.strs("lead"), " ") != "30d 7d" {
		t.Errorf("the web UI's note's alert is %v, at %v", got.get("alert"), got.get("lead"))
	}
	if find(toObjs(s.labObj(t, viewer, "variable", "get", "BACKUP_S3_KEY").get("notes")), "id", webNote) == nil {
		t.Error("variable get's notes lack the note added from the variable's page")
	}
	mustContain(t, "the variable's notes", s.webBody(t, viewer, variablePage), `href="`+loc+`"`)
	mustContain(t, "the board's search", s.webBody(t, viewer, "/notes?q=web+UI"), "Rotate the key from the web UI")
	page := s.webBody(t, viewer, loc)
	mustContain(t, "the viewer's note", page, `<h2 id="md-steps">Steps`, "The storage&#39;s access keys")
	for _, unwanted := range []string{loc + "/edit", loc + "/done", loc + "/archive", loc + "/delete"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the viewer's note links %s", unwanted)
		}
	}
	if status, loc2 := s.webPost(t, operator, loc+"/done", url.Values{"comment": {"Rotated from the web UI"}}); status != http.StatusSeeOther || loc2 != loc {
		t.Errorf("the web UI's Mark done: %d to %q", status, loc2)
	}
	got = s.labObj(t, viewer, "note", "get", webNote)
	if got.str("state") != "done" || got.str("done_comment") != "Rotated from the web UI" {
		t.Errorf("the note done in the web UI is %v", got)
	}
	s.webPost(t, operator, loc+"/archive", nil)
	if find(s.labObj(t, viewer, "note", "list", "--state", "archived").items(), "id", webNote) == nil {
		t.Error("note list --state archived lacks the note archived in the web UI")
	}
	if status := s.webPage(t, maintainer, "/admin/notes"); status != http.StatusForbidden {
		t.Errorf("a non-admin's Platform notes: %d", status)
	}
	if strings.Contains(s.webBody(t, maintainer, "/"), `href="/admin/notes"`) {
		t.Error("a non-admin's side navigation links Platform notes")
	}
	status, loc = s.webPost(t, admin, "/admin/notes/new", url.Values{"title": {"A platform note from the web UI"},
		"ref": {"platform_variable:" + s.labObj(t, admin, "platform-variable", "get", "BACKUP_S3_KEY").str("id")}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/admin/notes/") {
		t.Fatalf("the web UI's New platform note: %d to %q", status, loc)
	}
	webPlatformNote := strings.TrimPrefix(loc, "/admin/notes/")
	if find(s.labObj(t, admin, "note", "list", "--platform").items(), "id", webPlatformNote) == nil {
		t.Error("note list --platform lacks the web UI's platform note")
	}
	if status, loc := s.webPost(t, operator, notes+"/"+webNote+"/delete", nil); status != http.StatusSeeOther || loc != notes {
		t.Errorf("the web UI's Delete note: %d to %q", status, loc)
	}
	s.labRefused(t, viewer, "note_not_found", "note", "get", webNote)
	s.lab(t, admin, "note", "delete", "--platform", webPlatformNote)

	// Clean up: the notes, and the variables.
	mustEqual(t, "note delete", s.lab(t, operator, "note", "delete", id), "Note deleted.\n")
	s.labRefused(t, viewer, "note_not_found", "note", "get", id)
	s.lab(t, admin, "note", "delete", "--platform", pn.str("id"))
	s.lab(t, maintainer, "variable", "delete", "BACKUP_S3_KEY")
	s.lab(t, admin, "platform-variable", "delete", "BACKUP_S3_KEY")
}
