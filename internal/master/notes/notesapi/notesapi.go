// Package notesapi is the HTTP API of the notes (NOTE-01, DESIGN §5): a
// project's, under the project's path, the platform's, under
// /api/v1/platform-notes, and the board of both, /api/v1/notes, which
// package notes serves.
package notesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// BoardPath is the path of the board: every note that the caller may
	// read.
	BoardPath = api.BasePath + "/notes"
	// ProjectNotesPath is the path of a project's notes.
	ProjectNotesPath = api.ProjectPath + "/notes"
	// ProjectNotePath is the path of a note of a project.
	ProjectNotePath = ProjectNotesPath + "/{note_id}"
	// PlatformNotesPath is the path of the platform's notes.
	PlatformNotesPath = api.BasePath + "/platform-notes"
	// PlatformNotePath is the path of a note of the platform.
	PlatformNotePath = PlatformNotesPath + "/{note_id}"
)

// Note is a note as the API shows it.
type Note struct {
	ID          string     `json:"id" doc:"The note's ID."`
	Scope       string     `json:"scope" enum:"platform,project" doc:"platform for the platform's notes, which only admins read by default; project for a project's."`
	ProjectID   *string    `json:"project_id" doc:"The note's project; null for the platform's."`
	Title       string     `json:"title" doc:"The note's title." example:"Rotate the backup key"`
	Description string     `json:"description" doc:"What it's about, why, and the steps, in Markdown, up to 65,536 bytes: empty for none."`
	Labels      []string   `json:"labels" nullable:"false" doc:"Its labels, such as secret-rotation, certificate or runbook."`
	Refs        []NoteRef  `json:"refs" nullable:"false" doc:"The resources that it's about, in its order."`
	Links       []NoteLink `json:"links" nullable:"false" doc:"Links outside mylab, such as a page of another service's settings, or text, such as a file that a script reads."`
	State       string     `json:"state" enum:"open,done,archived" doc:"open; done, with what was done; or archived: it no longer applies, and it's read-only."`
	DoneAt      *time.Time `json:"done_at" doc:"When it was last marked done, while it's done, or archived after; else null."`
	DoneBy      *string    `json:"done_by" doc:"The ID of the user who marked it done; null with done_at."`
	DoneComment *string    `json:"done_comment" doc:"What was done; null with done_at."`
	ArchivedAt  *time.Time `json:"archived_at" doc:"When it was archived, while it is; else null."`
	ArchivedBy  *string    `json:"archived_by" doc:"The ID of the user who archived it; null with archived_at."`
	DueAt       *time.Time `json:"due_at" doc:"When it's due, or null for no date (NOTE-02). A date without its alert is only shown, and sorted by."`
	Alert       bool       `json:"alert" doc:"Whether its date raises the alert reminder_due ahead of time: a warning at its first lead time, changed at each further one, and critical once the date has passed, until the note is done, archived or deleted."`
	Lead        []string   `json:"lead" nullable:"false" doc:"The alert's lead times before the date, the longest first, such as 30d, 7d and 1d: in days, hours (h) or minutes (m). Empty without the alert."`
	Repeat      *string    `json:"repeat" doc:"How often the date repeats, in months (mo) or days (d), such as 12mo or 90d, or null for never: marking the note done keeps that cycle, moves the date on by the repeat, counted from the date, and leaves the note open."`
	CreatedAt   time.Time  `json:"created_at" doc:"When the note was created."`
	CreatedBy   string     `json:"created_by" doc:"The ID of the user who created it."`
	UpdatedAt   time.Time  `json:"updated_at" doc:"When it last changed: its content or its state."`
	UpdatedBy   string     `json:"updated_by" doc:"The ID of the user who last changed it."`
	// The suggestions (NOTE-03), which never happen by themselves.
	SuggestDone    bool `json:"suggest_done" doc:"Whether to mark it done: it's open, its date's first lead time has begun, and a resource that it references, which you may read, someone changed since, since the note was created, and since it was last marked done: a user's change, not the master's own, such as a git sync, nor a worker's. It's never marked done by itself."`
	SuggestArchive bool `json:"suggest_archive" doc:"Whether to archive it: it isn't archived, and every resource that it references is deleted. One that you may not read counts as there."`
}

// NoteDetail is a note with its cycles, as the operations on one note
// return it.
type NoteDetail struct {
	Note
	Cycles []NoteCycle `json:"cycles" nullable:"false" doc:"Its latest 100 cycles, the newest first: each time that it was marked done, with the date that it had then."`
}

// NoteCycle is a time that a note was marked done.
type NoteCycle struct {
	DueAt   *time.Time `json:"due_at" doc:"The note's date then, or null for none."`
	DoneAt  time.Time  `json:"done_at" doc:"When it was marked done."`
	DoneBy  string     `json:"done_by" doc:"The ID of the user who marked it done."`
	Comment string     `json:"comment" doc:"What was done, which may be empty."`
}

// refTypesDoc says which types each scope's notes reference.
const refTypesDoc = "A project's notes reference its variable, registry, ssh_key, server, stack, resource, namespace, playbook, " +
	"webhook_token, deployment, worker and join_token; the platform's reference platform_variable, platform_playbook, " +
	"user, project, and any project's worker and join_token."

// NoteRef is a reference of a note to a resource, as the caller sees it.
type NoteRef struct {
	Type      string  `json:"type" enum:"variable,registry,ssh_key,server,stack,resource,namespace,playbook,webhook_token,deployment,worker,join_token,platform_variable,platform_playbook,user,project" doc:"The resource's type: the target type of its audit events."`
	ID        string  `json:"id" doc:"The resource's ID, which a rename doesn't change. A webhook's follows its rotations."`
	Name      *string `json:"name" doc:"The resource's name now; null when it's deleted, or hidden."`
	ProjectID *string `json:"project_id" doc:"The project of a platform note's resource that belongs to one, such as a worker; else null."`
	Deleted   bool    `json:"deleted" doc:"Whether the resource is gone. A removed user is."`
	Hidden    bool    `json:"hidden" doc:"Whether you may not read resources of its type: the reference shows its type alone."`
}

// NoteLink is a link outside mylab.
type NoteLink struct {
	URL   string `json:"url,omitempty" required:"false" doc:"An http or https URL, up to 2,048 bytes; empty for text alone." example:"https://storage.example.com/settings"`
	Title string `json:"title,omitempty" required:"false" doc:"What it is, up to 200 characters, such as the file that a script reads: a URL, a title, or both."`
}

// NoteRefInput names a resource that a note references.
type NoteRefInput struct {
	Type string `json:"type" enum:"variable,registry,ssh_key,server,stack,resource,namespace,playbook,webhook_token,deployment,worker,join_token,platform_variable,platform_playbook,user,project" doc:"The resource's type."`
	ID   string `json:"id" doc:"The resource's ID."`
}

// NoteOf returns n as the API shows it.
func NoteOf(n notes.Note) Note {
	out := Note{
		ID: n.ID, Scope: "platform", Title: n.Title, Description: n.Description, Labels: n.Labels,
		Refs: make([]NoteRef, len(n.Refs)), Links: make([]NoteLink, len(n.Links)), State: string(n.State),
		DoneAt: optionalTime(n.DoneAt), ArchivedAt: optionalTime(n.ArchivedAt),
		CreatedAt: n.CreatedAt.UTC(), CreatedBy: n.CreatedBy, UpdatedAt: n.UpdatedAt.UTC(), UpdatedBy: n.UpdatedBy,
		SuggestDone: n.SuggestDone, SuggestArchive: n.SuggestArchive,
	}
	if n.ProjectID != "" {
		out.Scope, out.ProjectID = "project", &n.ProjectID
	}
	if !n.DoneAt.IsZero() {
		out.DoneBy, out.DoneComment = &n.DoneBy, &n.DoneComment
	}
	if !n.ArchivedAt.IsZero() {
		out.ArchivedBy = &n.ArchivedBy
	}
	for i, r := range n.Refs {
		out.Refs[i] = NoteRef{Type: r.Type, ID: r.ID, Name: optional(r.Name), ProjectID: optional(r.ProjectID),
			Deleted: r.Deleted, Hidden: r.Hidden}
	}
	for i, l := range n.Links {
		out.Links[i] = NoteLink(l)
	}
	if out.Labels == nil {
		out.Labels = []string{}
	}
	out.DueAt, out.Alert, out.Lead = optionalTime(n.DueAt), n.Alert, notes.FormatLeads(n.Leads)
	out.Repeat = optional(n.Repeat.String())
	return out
}

// NoteDetailOf returns n, with its cycles, as the API shows it.
func NoteDetailOf(n notes.Note) NoteDetail {
	out := NoteDetail{Note: NoteOf(n), Cycles: make([]NoteCycle, len(n.Cycles))}
	for i, c := range n.Cycles {
		out.Cycles[i] = NoteCycle{DueAt: optionalTime(c.DueAt), DoneAt: c.DoneAt.UTC(), DoneBy: c.DoneBy, Comment: c.Comment}
	}
	return out
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// CreateNoteRequest is the body of POST P/notes and /platform-notes.
type CreateNoteRequest struct {
	Title       string         `json:"title" doc:"The note's title, 1 to 200 characters." example:"Rotate the backup key"`
	Description string         `json:"description,omitempty" required:"false" doc:"What it's about, why, and the steps, in Markdown, up to 65,536 bytes."`
	Labels      []string       `json:"labels,omitempty" required:"false" doc:"Up to 20 labels, each 1 to 63 lower-case letters, digits and hyphens, such as secret-rotation: one given twice counts once."`
	Refs        []NoteRefInput `json:"refs,omitempty" required:"false" doc:"Up to 50 resources of the note's scope that it's about, each once, which you may read: else a 422 note_ref_not_found, whose details name each."`
	Links       []NoteLink     `json:"links,omitempty" required:"false" doc:"Up to 20 links outside mylab."`
	DueAt       *time.Time     `json:"due_at,omitempty" required:"false" doc:"When it's due, an RFC 3339 time, such as 2027-12-09T17:59:00Z." example:"2027-12-09T17:59:00Z"`
	Alert       bool           `json:"alert,omitempty" required:"false" doc:"Raise the alert reminder_due ahead of the date, which it needs."`
	Lead        []string       `json:"lead,omitempty" required:"false" doc:"With alert, up to 5 lead times before the date, at which the alert fires, and then changes, in days (d), hours (h) or minutes (m), up to 365d, in any order, each counted once: without any, 30d, 7d and 1d." example:"[\"30d\",\"7d\",\"1d\"]"`
	Repeat      string         `json:"repeat,omitempty" required:"false" doc:"How often the date repeats, which needs it: months (mo), up to 120mo, or days (d), up to 3650d, such as 12mo or 90d." example:"12mo"`
}

// UpdateNoteRequest is the body of PATCH on a note: the fields that it
// holds change, and a list replaces the note's.
type UpdateNoteRequest struct {
	Title       *string         `json:"title,omitempty" required:"false" doc:"The new title."`
	Description *string         `json:"description,omitempty" required:"false" doc:"The new description: empty for none."`
	Labels      *[]string       `json:"labels,omitempty" required:"false" doc:"The new labels, in place of the note's: empty for none."`
	Refs        *[]NoteRefInput `json:"refs,omitempty" required:"false" doc:"The new references, in place of the note's: empty for none. A reference that the note has stays, even one that you may not read; a new one must name a resource of the note's scope that you may read."`
	Links       *[]NoteLink     `json:"links,omitempty" required:"false" doc:"The new links, in place of the note's: empty for none."`
	DueAt       *string         `json:"due_at,omitempty" required:"false" doc:"The new date, an RFC 3339 time, such as 2027-12-09T17:59:00Z: empty for none, which removes the alert and the repeat too." example:"2027-12-09T17:59:00Z"`
	Alert       *bool           `json:"alert,omitempty" required:"false" doc:"Whether the date raises the alert reminder_due: true needs a date, and false removes the lead times."`
	Lead        *[]string       `json:"lead,omitempty" required:"false" doc:"The new lead times, as the creation's, which need the alert: empty for the default, 30d, 7d and 1d."`
	Repeat      *string         `json:"repeat,omitempty" required:"false" doc:"The new repeat, as the creation's: empty for never."`
}

// NoteDoneRequest is the body of POST …/done.
type NoteDoneRequest struct {
	Comment string `json:"comment,omitempty" required:"false" doc:"What was done, up to 10,000 characters, such as where the token was changed, which stays on the note as knowledge for the next time." example:"Rotated in the storage and in mylab"`
}

// Filters are the filters of the lists of notes.
type Filters struct {
	Q         string    `query:"q" maxLength:"200" doc:"Text in the title, the description or a label, ignoring case. A search finds archived notes too, unless state says otherwise."`
	Label     string    `query:"label" doc:"Only the notes with this label."`
	State     string    `query:"state" enum:"open,done,archived,all" doc:"Only the notes in this state, or all. Without it, the open and done ones: archived notes are left out, unless q is given."`
	RefType   string    `query:"ref_type" enum:"variable,registry,ssh_key,server,stack,resource,namespace,playbook,webhook_token,deployment,worker,join_token,platform_variable,platform_playbook,user,project" doc:"Only the notes that reference a resource of this type."`
	RefID     string    `query:"ref_id" doc:"With ref_type, only the notes that reference the resource with this ID."`
	DueBefore time.Time `query:"due_before" doc:"Only the notes with a date before this RFC 3339 time."`
	Sort      string    `query:"sort" enum:"updated,due" default:"updated" doc:"updated: the newest change first. due: the soonest date first, then the notes without one, each newest change first. A cursor is of its sort."`
}

func (f Filters) filter() notes.Filter {
	return notes.Filter{Q: f.Q, Label: f.Label, State: f.State, RefType: f.RefType, RefID: f.RefID, DueBefore: f.DueBefore,
		Sort: f.Sort}
}

type listOutput struct {
	Body api.Page[Note]
}

type noteOutput struct {
	Body NoteDetail
}

type boardInput struct {
	api.ListParams
	Filters
	ProjectID string `query:"project_id" doc:"Only the notes of this project, in which you need notes.read: else a 404 project_not_found, or a 403."`
	Scope     string `query:"scope" enum:"platform,project" doc:"Only the platform's notes, which needs platform_notes.read, else a 403; or only the projects'."`
}

type listProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
	Filters
}

type listPlatformInput struct {
	api.ListParams
	Filters
}

type createProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateNoteRequest
}

type createPlatformInput struct {
	Body CreateNoteRequest
}

type projectNoteInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	NoteID    string `path:"note_id" doc:"The note's ID."`
}

type platformNoteInput struct {
	NoteID string `path:"note_id" doc:"The note's ID."`
}

type updateProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	NoteID    string `path:"note_id" doc:"The note's ID."`
	Body      UpdateNoteRequest
}

type updatePlatformInput struct {
	NoteID string `path:"note_id" doc:"The note's ID."`
	Body   UpdateNoteRequest
}

type doneProjectInput struct {
	ProjectID string           `path:"project_id" doc:"The project's ID."`
	NoteID    string           `path:"note_id" doc:"The note's ID."`
	Body      *NoteDoneRequest `required:"false"`
}

type donePlatformInput struct {
	NoteID string           `path:"note_id" doc:"The note's ID."`
	Body   *NoteDoneRequest `required:"false"`
}

// cursor returns where the page of the list, sorted as f sorts it, starts:
// a cursor of another sort is invalid.
func cursor(p api.ListParams, f notes.Filter) (notes.Cursor, error) {
	key, err := p.AfterKey(func(k string) bool {
		c, ok := notes.ParseCursor(k)
		return ok && c.ByDue == (f.Sort == notes.SortDue)
	})
	if err != nil || key == "" {
		return notes.Cursor{}, err
	}
	c, _ := notes.ParseCursor(key)
	return c, nil
}

// page returns the page of the notes, sorted as f sorts them.
func page(list []notes.Note, limit int, f notes.Filter) api.Page[Note] {
	items := make([]Note, len(list))
	byID := make(map[string]notes.Note, len(list))
	for i, n := range list {
		items[i], byID[n.ID] = NoteOf(n), n
	}
	return api.NewPage(items, limit, func(n Note) string { return notes.CursorOf(byID[n.ID], f).Key() })
}

func refKeys(refs []NoteRefInput) []notes.RefKey {
	out := make([]notes.RefKey, len(refs))
	for i, r := range refs {
		out[i] = notes.RefKey{Type: r.Type, ID: r.ID}
	}
	return out
}

func newNote(r CreateNoteRequest) notes.NewNote {
	links := make([]notes.Link, len(r.Links))
	for i, l := range r.Links {
		links[i] = notes.Link(l)
	}
	n := notes.NewNote{Title: r.Title, Description: r.Description, Labels: r.Labels, Refs: refKeys(r.Refs), Links: links,
		Alert: r.Alert, Lead: r.Lead, Repeat: r.Repeat}
	if r.DueAt != nil {
		n.DueAt = *r.DueAt
	}
	return n
}

// update returns what the request changes: a date that isn't an RFC 3339
// time is a validation error.
func update(r UpdateNoteRequest) (notes.Update, error) {
	u := notes.Update{Title: r.Title, Description: r.Description, Labels: r.Labels, Alert: r.Alert, Lead: r.Lead,
		Repeat: r.Repeat}
	if r.DueAt != nil {
		var due time.Time
		if *r.DueAt != "" {
			var err error
			if due, err = time.Parse(time.RFC3339, *r.DueAt); err != nil {
				return notes.Update{}, apperr.New(apperr.Validation, "validation_failed", "the date is invalid").
					WithDetails(apperr.Detail{Location: "body.due_at", Message: "isn't an RFC 3339 time, such as 2027-12-09T17:59:00Z"})
			}
		}
		u.DueAt = &due
	}
	if r.Refs != nil {
		keys := refKeys(*r.Refs)
		u.Refs = &keys
	}
	if r.Links != nil {
		links := make([]notes.Link, len(*r.Links))
		for i, l := range *r.Links {
			links[i] = notes.Link(l)
		}
		u.Links = &links
	}
	return u, nil
}

// commentOf returns the comment of a done's body, which is optional.
func commentOf(b *NoteDoneRequest) string {
	if b == nil {
		return ""
	}
	return b.Comment
}

// noteResult returns a note, or the error, as an operation's answer.
func noteResult(n notes.Note, err error) (*noteOutput, error) {
	if err != nil {
		return nil, err
	}
	return &noteOutput{Body: NoteDetailOf(n)}, nil
}

// The descriptions that the operations of both scopes share.
const (
	listDoc = "Newest change first, or with sort=due the soonest date first. Each filter that's given narrows the " +
		"list. Archived notes are left out, unless " +
		"state asks for them, or q searches. A reference to a resource that you may not read shows its type alone; " +
		"one that's gone, deleted: true."
	createDoc = "Creates an open note, with a date, if it's given, and its alert. " + refTypesDoc + " A scope has up " +
		"to 10,000 notes: another is a 422 note_limit_reached."
	updateDoc = "Changes the fields that the request holds. An archived note is read-only: a 409 note_archived. An " +
		"update that changes nothing writes nothing. The audit log keeps each new description: it's the note's history."
	doneDoc = "Marks an open note done, with a comment of what was done, which stays on it as knowledge for the next " +
		"time: each done is a cycle of the note, with its date then. A note that repeats stays open, and its date moves " +
		"on by the repeat, counted from the date, as many times as it takes to come after now. A done note is a 409 " +
		"note_not_open, and an archived one a 409 note_archived."
	archiveDoc = "Archives the note: it no longer applies. It's read-only then, and left out of the lists, unless they " +
		"ask for it, or search. An archived note is a 409 note_archived."
	reopenDoc = "Opens a done or archived note again: its last done goes, which the audit log keeps. An open note is a " +
		"409 note_already_open."
	deleteDoc = "Deletes the note, which is for a note made by mistake: archive one that no longer applies."
)

// RegisterNotes registers on a the operations of the notes, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterNotes(a *api.API, s *notes.Service) {
	tags := []string{"Notes"}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-notes", Method: http.MethodGet, Path: BoardPath, Summary: "List the board's notes",
			Description: "Lists every note that you may read: the platform's, with platform_notes.read, and those of the " +
				"projects in which you hold notes.read, every project's for an admin. " + listDoc,
			Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *boardInput) (*listOutput, error) {
		f := in.filter()
		f.ProjectID, f.Scope = in.ProjectID, in.Scope
		after, err := cursor(in.ListParams, f)
		if err != nil {
			return nil, err
		}
		list, err := s.Board(ctx, f, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: page(list, in.Limit, f)}, nil
	})

	// A project's notes.
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-project-notes", Method: http.MethodGet, Path: ProjectNotesPath, Summary: "List a project's notes",
			Description: "Lists the project's notes. " + listDoc, Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.NotesRead),
	}, func(ctx context.Context, in *listProjectInput) (*listOutput, error) {
		f := in.filter()
		after, err := cursor(in.ListParams, f)
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, f, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: page(list, in.Limit, f)}, nil
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-project-note", Method: http.MethodPost, Path: ProjectNotesPath, Summary: "Create a project's note",
			Description: createDoc, Tags: tags, Errors: []int{http.StatusNotFound}, DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *createProjectInput) (*noteOutput, error) {
		return noteResult(s.Create(ctx, in.ProjectID, newNote(in.Body)))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-project-note", Method: http.MethodGet, Path: ProjectNotePath, Summary: "Get a project's note",
			Description: "Returns the note. One that the project doesn't have is a 404 note_not_found.", Tags: tags,
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.NotesRead),
	}, func(ctx context.Context, in *projectNoteInput) (*noteOutput, error) {
		return noteResult(s.Get(ctx, in.ProjectID, in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-project-note", Method: http.MethodPatch, Path: ProjectNotePath, Summary: "Update a project's note",
			Description: updateDoc, Tags: tags, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *updateProjectInput) (*noteOutput, error) {
		u, err := update(in.Body)
		if err != nil {
			return nil, err
		}
		return noteResult(s.Update(ctx, in.ProjectID, in.NoteID, u))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "mark-project-note-done", Method: http.MethodPost, Path: ProjectNotePath + "/done",
			Summary: "Mark a project's note done", Description: doneDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *doneProjectInput) (*noteOutput, error) {
		return noteResult(s.MarkDone(ctx, in.ProjectID, in.NoteID, commentOf(in.Body)))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "archive-project-note", Method: http.MethodPost, Path: ProjectNotePath + "/archive",
			Summary: "Archive a project's note", Description: archiveDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *projectNoteInput) (*noteOutput, error) {
		return noteResult(s.Archive(ctx, in.ProjectID, in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "reopen-project-note", Method: http.MethodPost, Path: ProjectNotePath + "/reopen",
			Summary: "Reopen a project's note", Description: reopenDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *projectNoteInput) (*noteOutput, error) {
		return noteResult(s.Reopen(ctx, in.ProjectID, in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-project-note", Method: http.MethodDelete, Path: ProjectNotePath,
			Summary: "Delete a project's note", Description: deleteDoc, Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.NotesManage),
	}, func(ctx context.Context, in *projectNoteInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.NoteID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	// The platform's notes.
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-platform-notes", Method: http.MethodGet, Path: PlatformNotesPath,
			Summary: "List the platform's notes", Description: "Lists the platform's notes. " + listDoc, Tags: tags,
		},
		Permission: string(rbac.PlatformNotesRead),
	}, func(ctx context.Context, in *listPlatformInput) (*listOutput, error) {
		f := in.filter()
		after, err := cursor(in.ListParams, f)
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, "", f, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: page(list, in.Limit, f)}, nil
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-platform-note", Method: http.MethodPost, Path: PlatformNotesPath,
			Summary: "Create a platform note", Description: createDoc, Tags: tags, DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *createPlatformInput) (*noteOutput, error) {
		return noteResult(s.Create(ctx, "", newNote(in.Body)))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-platform-note", Method: http.MethodGet, Path: PlatformNotePath, Summary: "Get a platform note",
			Description: "Returns the note. One that the platform doesn't have is a 404 note_not_found.", Tags: tags,
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformNotesRead),
	}, func(ctx context.Context, in *platformNoteInput) (*noteOutput, error) {
		return noteResult(s.Get(ctx, "", in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-platform-note", Method: http.MethodPatch, Path: PlatformNotePath,
			Summary: "Update a platform note", Description: updateDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *updatePlatformInput) (*noteOutput, error) {
		u, err := update(in.Body)
		if err != nil {
			return nil, err
		}
		return noteResult(s.Update(ctx, "", in.NoteID, u))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "mark-platform-note-done", Method: http.MethodPost, Path: PlatformNotePath + "/done",
			Summary: "Mark a platform note done", Description: doneDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *donePlatformInput) (*noteOutput, error) {
		return noteResult(s.MarkDone(ctx, "", in.NoteID, commentOf(in.Body)))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "archive-platform-note", Method: http.MethodPost, Path: PlatformNotePath + "/archive",
			Summary: "Archive a platform note", Description: archiveDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *platformNoteInput) (*noteOutput, error) {
		return noteResult(s.Archive(ctx, "", in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "reopen-platform-note", Method: http.MethodPost, Path: PlatformNotePath + "/reopen",
			Summary: "Reopen a platform note", Description: reopenDoc, Tags: tags,
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *platformNoteInput) (*noteOutput, error) {
		return noteResult(s.Reopen(ctx, "", in.NoteID))
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-platform-note", Method: http.MethodDelete, Path: PlatformNotePath,
			Summary: "Delete a platform note", Description: deleteDoc, Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformNotesManage),
	}, func(ctx context.Context, in *platformNoteInput) (*struct{}, error) {
		if err := s.Delete(ctx, "", in.NoteID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
	registerTimelines(a, s)
}
