package web

import (
	"net/url"
	"time"
)

// notesBoxView is the notes about a resource, on its page (UI-41): those
// that its get shows (NOTE-03), which the viewer may read, open ones
// first, with their dates.
type notesBoxView struct {
	notes []apiLinkedNote
	// projectID is the project of the notes of scope project: the
	// resource's, or "" for a platform resource.
	projectID string
	// add is the path of the editor of a new note of the scope with the
	// resource filled in, or "" when the viewer may not add one.
	add string
	// what names the resource, such as "this variable", and title is the
	// box's title: Notes, or Platform notes on a project's overview.
	what, title string
	// inDrawer says that it's in a drawer's section, as a webhook's, whose
	// title is a level lower.
	inDrawer bool
	// now is when the page renders, which an overdue note's status is of.
	now time.Time
}

// notePath returns the page of the note n.
func (b notesBoxView) notePath(n apiLinkedNote) string {
	if n.Scope == "platform" || b.projectID == "" {
		return adminNotesPath + "/" + url.PathEscape(n.ID)
	}
	return projectPath(b.projectID) + "/notes/" + url.PathEscape(n.ID)
}

// notesAbout returns the box of the notes about the resource of the type
// with the ID, whose own notes are of the scope sc, named what, such as
// "this variable", from its get's notes; or nil when the viewer may not
// read the scope's notes. A worker's are the platform's too, for those who
// read them.
func notesAbout(v *viewer, sc noteScope, typ, id, what string, notes []apiLinkedNote) *notesBoxView {
	if id == "" || !sc.canRead(v.perms) {
		return nil
	}
	b := &notesBoxView{notes: notes, projectID: sc.projectID(), what: what, title: "Notes", now: time.Now()}
	if sc.canManage(v.perms) {
		b.add = sc.newPathWith(refKey(typ, id))
	}
	return b
}

// projectNotesAbout is notesAbout for a resource of the viewer's project.
func projectNotesAbout(v *viewer, typ, id, what string, notes []apiLinkedNote) *notesBoxView {
	if v.project == nil {
		return nil
	}
	return notesAbout(v, projectNoteScope(*v.project), typ, id, what, notes)
}

// refsDescribedBy is the id of what describes the editor's references: its
// error, or its hint.
func refsDescribedBy(f noteForm) string {
	if f.refsErr != "" {
		return "note-refs-error"
	}
	return "note-refs-hint"
}
