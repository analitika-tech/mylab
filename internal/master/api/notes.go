package api

import (
	"context"
	"time"
)

// LinkedNote is a note that references a resource, as the resource's get
// shows it (NOTE-03).
type LinkedNote struct {
	ID    string     `json:"id" doc:"The note's ID."`
	Scope string     `json:"scope" enum:"platform,project" doc:"platform for a platform note, whose path is /api/v1/platform-notes/{note_id}; project for one of the resource's project."`
	Title string     `json:"title" doc:"The note's title." example:"Rotate the backup key"`
	State string     `json:"state" enum:"open,done" doc:"open, or done. An archived note isn't listed."`
	DueAt *time.Time `json:"due_at" doc:"When the note is due, or null for a note without a date."`
}

// Notes are the notes that reference a resource, which its get shows
// (NOTE-03): a get's answer embeds them.
type Notes struct {
	Notes []LinkedNote `json:"notes" nullable:"false" doc:"The notes that reference it, and that you may read: the project's with notes.read, and the platform's with platform_notes.read. Open ones first, then done ones, each newest change first, up to 50. An archived one isn't listed: GET /api/v1/notes?ref_type=…&ref_id=…&state=all lists every one."`
}

// NoteLinks tell the API the notes that reference a resource, for the
// request's principal: the notes service's (package notesapi).
type NoteLinks interface {
	// LinkedNotes returns the notes that reference the resource of the
	// type, the target type of its audit events, with the ID, of the
	// project, or of the platform for "", which the principal may read.
	LinkedNotes(ctx context.Context, projectID, refType, refID string) ([]LinkedNote, error)
}

// LinkedNotes returns the notes that reference the resource of the type with
// the ID, of the project, or of the platform for "", which the request's
// principal may read, for its get to show. Without NoteLinks, as for the
// OpenAPI document, there are none.
func (a *API) LinkedNotes(ctx context.Context, projectID, refType, refID string) (Notes, error) {
	out := Notes{Notes: []LinkedNote{}}
	if a.cfg.Notes == nil {
		return out, nil
	}
	list, err := a.cfg.Notes.LinkedNotes(ctx, projectID, refType, refID)
	if err != nil {
		return Notes{}, err
	}
	if list != nil {
		out.Notes = list
	}
	return out, nil
}
