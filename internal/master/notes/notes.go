// Package notes is the notes of the platform and of its projects (NOTE-01,
// DESIGN §8.1): a dictionary of what they hold, and of what will need
// doing. A note has a title, a description in Markdown and labels; the
// resources of its scope that it's about, by their types and IDs, so that a
// rename changes nothing and a deletion shows; links outside mylab; and a
// state, open, done or archived. It may have a date, which, with its alert
// on, raises the alert reminder_due ahead of time (NOTE-02, dates.go).
//
// A project's notes are its members': notes.read reads them, and
// notes.manage writes them. The platform's are the admins',
// platform_notes.read and platform_notes.manage. The board lists every
// note that the caller may read, of both scopes. The audit log is the
// history of each note: its events carry each new description.
//
// Each resource's get shows the notes that reference it (Linking), and a
// note's timeline merges its own audit events with those about the
// resources that it references, read at request time (Timeline): a change
// or a deletion of a resource is recorded there, never alerted (NOTE-03).
package notes

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// TargetType is the target type of the audit events about notes.
const TargetType = "note"

// State is a note's state.
type State string

// The states.
const (
	// Open is a note that applies.
	Open State = "open"
	// Done is a note whose work is done, with a comment of what was done.
	Done State = "done"
	// Archived is a note that no longer applies: read-only, and left out
	// of the lists unless they ask for it, or search.
	Archived State = "archived"
)

// The limits of a note.
const (
	MaxTitle       = 200
	MaxDescription = 65536
	MaxComment     = 10000
	MaxLabels      = 20
	MaxRefs        = 50
	MaxLinks       = 20
	MaxLinkURL     = 2048
	MaxLinkTitle   = 200
	// MaxNotes is how many notes a project has, and the platform, at most.
	MaxNotes = 10000
)

// Note is a note of a project, or of the platform.
type Note struct {
	ID string
	// ProjectID is the note's project, or "" for the platform's.
	ProjectID   string
	Title       string
	Description string
	Labels      []string
	// Refs are the resources that it's about, in its order.
	Refs  []Ref
	Links []Link
	State State
	// DoneAt is when it was last marked done, by DoneBy, with DoneComment:
	// set while it's done, and kept while it's archived after.
	DoneAt      time.Time
	DoneBy      string
	DoneComment string
	// ArchivedAt is when it was archived, by ArchivedBy, while it is.
	ArchivedAt time.Time
	ArchivedBy string
	// DueAt is when it's due, or zero for none (NOTE-02). With Alert, the
	// date raises reminder_due at each of Leads before it, the longest
	// first. Repeat is how often it repeats, or zero for never.
	DueAt  time.Time
	Alert  bool
	Leads  []time.Duration
	Repeat Repeat
	// Cycles are its latest MaxCycles cycles, the newest first: only the
	// note that Get, and a change of one note, return has them.
	Cycles    []Cycle
	CreatedAt time.Time
	CreatedBy string
	UpdatedAt time.Time
	UpdatedBy string
	// SuggestDone and SuggestArchive are what the note suggests, as the
	// reader sees it (NOTE-03): marking it done, for an open note whose
	// referenced resource someone changed in its lead time; archiving it, for one
	// whose every reference is deleted. Neither happens by itself.
	SuggestDone, SuggestArchive bool
}

// Ref is a reference of a note to a resource, by its type and ID, as the
// reader sees it.
type Ref struct {
	Type, ID string
	// Name is the resource's name now: "" when it's hidden or deleted.
	Name string
	// ProjectID is the project of a platform note's resource that belongs
	// to one, such as a worker, for the reader who reads it; else "".
	ProjectID string
	// Deleted is a resource that's gone.
	Deleted bool
	// Hidden is a resource of a type that the reader may not read: the
	// reference shows its type alone.
	Hidden bool
}

// RefKey names a resource that a note references.
type RefKey struct {
	Type, ID string
}

// Link is a link outside mylab: a URL, a title, or both, such as the file
// that a script reads.
type Link struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// NewNote is what Create needs.
type NewNote struct {
	Title, Description string
	Labels             []string
	Refs               []RefKey
	Links              []Link
	// DueAt is the note's date, or zero for none. Alert, which needs it,
	// raises reminder_due at the lead times of Lead, such as 7d, or of
	// DefaultLeads without any. Repeat, such as 12mo, or "" for never,
	// needs it too.
	DueAt  time.Time
	Alert  bool
	Lead   []string
	Repeat string
}

// Update is what Update changes: the fields that aren't nil. A list
// replaces the note's. A zero DueAt removes the date, with its alert and
// its repeat; Alert false removes the alert, with its lead times; an empty
// Repeat removes the repeat.
type Update struct {
	Title, Description *string
	Labels             *[]string
	Refs               *[]RefKey
	Links              *[]Link
	DueAt              *time.Time
	Alert              *bool
	Lead               *[]string
	Repeat             *string
}

// Filter selects notes. Its zero value selects every note of the scope
// but the archived ones.
type Filter struct {
	// ProjectID and Scope, on the board only: the project's notes, or
	// those of a scope, platform or project, else both.
	ProjectID, Scope string
	// State is open, done, archived or all; "" is open and done, or all
	// with Q.
	State string
	Label string
	// RefType and RefID select the notes that reference a resource of
	// the type, and with the ID, which needs the type.
	RefType, RefID string
	// Q is text in the title, the description or a label, ignoring case.
	Q string
	// DueBefore selects the notes with a date before it.
	DueBefore time.Time
	// Sort is SortUpdated, newest change first, or SortDue, the soonest
	// date first, and the notes without one last, each newest change
	// first; "" is SortUpdated.
	Sort string
}

// The sorts of the lists.
const (
	SortUpdated = "updated"
	SortDue     = "due"
)

// The scopes of the board's filter.
const (
	ScopePlatform = "platform"
	ScopeProject  = "project"
)

// StateAll is the state of the filter that selects every note.
const StateAll = "all"

var (
	// ErrNotFound is a note that doesn't exist in the scope.
	ErrNotFound = apperr.New(apperr.NotFound, "note_not_found", "the note doesn't exist")
	// ErrArchived is a change of an archived note, which is read-only.
	ErrArchived = apperr.New(apperr.Conflict, "note_archived",
		"the note is archived, which makes it read-only: reopen it first")
	// ErrNotOpen is a note marked done that isn't open.
	ErrNotOpen = apperr.New(apperr.Conflict, "note_not_open", "the note is done already: reopen it first")
	// ErrAlreadyOpen is a note reopened that's open.
	ErrAlreadyOpen = apperr.New(apperr.Conflict, "note_already_open", "the note is open already")
	// ErrLimitReached is a note beyond MaxNotes.
	ErrLimitReached = apperr.New(apperr.Validation, "note_limit_reached",
		fmt.Sprintf("the scope has %d notes, the most it may have: delete or archive some first", MaxNotes))
	// ErrCursorSort is a cursor of a list of another sort.
	ErrCursorSort = apperr.New(apperr.Validation, "validation_failed", "the cursor is invalid").
			WithDetails(apperr.Detail{Location: "query.cursor", Message: "is of a list of another sort"})
)

// CodeRefNotFound is the code of a reference to a resource that doesn't
// exist in the note's scope, or that the caller may not read: a 422 whose
// details name each one.
const CodeRefNotFound = "note_ref_not_found"

// rowErrors translates the errors of the notes queries.
var rowErrors = store.ErrorMap{NotFound: ErrNotFound}

// labelForm is a label: lower-case letters, digits and hyphens.
var labelForm = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Service stores the notes. It's safe for concurrent use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	audit *audit.Recorder
	now   func() time.Time
	// hooks are called once each change of a note commits.
	hooks []func()
}

// New returns a Service of the notes in db. A project's deletion deletes
// its notes, through the database.
func New(db *store.DB, roles *rbac.Service, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, audit: recorder, now: time.Now}
}

// check checks that the caller may read the notes of the project, or of
// the platform for "", or manage them, and returns their permissions.
func (s *Service) check(ctx context.Context, projectID string, manage bool) (rbac.Effective, error) {
	var err error
	switch {
	case projectID == "" && manage:
		err = s.rbac.CheckPlatform(ctx, rbac.PlatformNotesManage)
	case projectID == "":
		err = s.rbac.CheckPlatform(ctx, rbac.PlatformNotesRead)
	case manage:
		err = s.rbac.CheckProject(ctx, rbac.NotesManage, projectID)
	default:
		err = s.rbac.CheckProject(ctx, rbac.NotesRead, projectID)
	}
	if err != nil {
		return rbac.Effective{}, err
	}
	return s.rbac.Caller(ctx)
}

// Cursor is where a page of a list starts: after the note with this
// change time and ID, and, of a list sorted by date, ByDue, this date, or
// zero for none. Its zero value is the first page.
type Cursor struct {
	ByDue     bool
	DueAt     time.Time
	UpdatedAt time.Time
	ID        string
}

// duePrefix starts the key of a cursor of a list sorted by date.
const duePrefix = "due."

// Key returns the cursor's key, which ParseCursor parses.
func (c Cursor) Key() string {
	key := strconv.FormatInt(store.TimeToDB(c.UpdatedAt), 10) + "." + c.ID
	if !c.ByDue {
		return key
	}
	due := "none"
	if !c.DueAt.IsZero() {
		due = strconv.FormatInt(store.TimeToDB(c.DueAt), 10)
	}
	return duePrefix + due + "." + key
}

// ParseCursor returns the cursor of a key that Key made, and whether it
// is one.
func ParseCursor(key string) (Cursor, bool) {
	var c Cursor
	if rest, ok := strings.CutPrefix(key, duePrefix); ok {
		due, after, ok := strings.Cut(rest, ".")
		ms, err := strconv.ParseInt(due, 10, 64)
		if !ok || (due != "none" && err != nil) {
			return Cursor{}, false
		}
		c.ByDue, key = true, after
		if due != "none" {
			c.DueAt = store.TimeFromDB(ms)
		}
	}
	at, id, ok := strings.Cut(key, ".")
	ms, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || !ids.Valid(id) {
		return Cursor{}, false
	}
	c.UpdatedAt, c.ID = store.TimeFromDB(ms), id
	return c, true
}

// CursorOf returns the cursor of the page after the note, of a list sorted
// as the filter sorts it.
func CursorOf(n Note, f Filter) Cursor {
	c := Cursor{UpdatedAt: n.UpdatedAt, ID: n.ID}
	if f.Sort == SortDue {
		c.ByDue, c.DueAt = true, n.DueAt
	}
	return c
}

// List returns up to limit notes of the project, or of the platform for
// "", newest change first, from the one after the cursor, that the filter
// selects: its ProjectID and Scope are the board's, and ignored. The
// caller needs notes.read in the project, or platform_notes.read.
func (s *Service) List(ctx context.Context, projectID string, f Filter, after Cursor, limit int) ([]Note, error) {
	e, err := s.check(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	params := queries.ListNotesParams{ProjectIDs: "[]"}
	if projectID == "" {
		params.Platform = 1
	} else {
		b, err := json.Marshal([]string{projectID})
		if err != nil {
			return nil, err
		}
		params.ProjectIDs = string(b)
	}
	return s.list(ctx, e, params, f, after, limit)
}

// Board returns up to limit of the notes that the caller may read, of the
// platform and of every project, newest change first, from the one after
// the cursor, that the filter selects. A project's are those of the
// projects in which the caller holds notes.read, and the platform's need
// platform_notes.read: the filter's project, or the platform's scope,
// without it, is a 404 or a 403.
func (s *Service) Board(ctx context.Context, f Filter, after Cursor, limit int) ([]Note, error) {
	e, err := s.rbac.Caller(ctx)
	if err != nil {
		return nil, err
	}
	params := queries.ListNotesParams{ProjectIDs: "[]"}
	switch {
	case f.ProjectID != "":
		if f.Scope == ScopePlatform {
			return nil, invalid("the filter is invalid", "query.scope", "is platform, whose notes are of no project")
		}
		if err := s.rbac.CheckProject(ctx, rbac.NotesRead, f.ProjectID); err != nil {
			return nil, err
		}
		b, err := json.Marshal([]string{f.ProjectID})
		if err != nil {
			return nil, err
		}
		params.ProjectID, params.ProjectIDs = f.ProjectID, string(b)
	case f.Scope == ScopePlatform:
		if err := s.rbac.CheckPlatform(ctx, rbac.PlatformNotesRead); err != nil {
			return nil, err
		}
		params.Platform = 1
	default:
		if f.Scope != ScopeProject && e.HasPlatform(rbac.PlatformNotesRead) {
			params.Platform = 1
		}
		if e.Admin {
			params.AllProjects = 1
		} else {
			b, err := json.Marshal(e.ProjectsWith(rbac.NotesRead))
			if err != nil {
				return nil, err
			}
			params.ProjectIDs = string(b)
		}
	}
	return s.list(ctx, e, params, f, after, limit)
}

// list returns the notes that params, with the filter's other fields,
// select, as the reader whose permissions are e sees them.
func (s *Service) list(ctx context.Context, e rbac.Effective, params queries.ListNotesParams, f Filter, after Cursor,
	limit int) ([]Note, error) {
	if err := checkFilter(f); err != nil {
		return nil, err
	}
	params.BeforeAt, params.BeforeID, params.RowLimit = math.MaxInt64, "~", int64(limit)
	params.AfterDue = math.MinInt64
	if f.Sort == SortDue {
		params.ByDue = 1
	}
	if after.ID != "" {
		if after.ByDue != (f.Sort == SortDue) {
			return nil, ErrCursorSort
		}
		params.BeforeAt, params.BeforeID = store.TimeToDB(after.UpdatedAt), after.ID
		params.AfterDue = math.MaxInt64
		if !after.DueAt.IsZero() {
			params.AfterDue = store.TimeToDB(after.DueAt)
		}
	}
	if !f.DueBefore.IsZero() {
		params.DueBefore = store.TimeToDB(f.DueBefore)
	}
	params.State = f.State
	switch {
	case f.State == StateAll:
		params.State = "any"
	case f.State == "" && f.Q != "":
		// Search finds the archived notes too.
		params.State = "any"
	case f.State == "":
		params.State = "listed"
	}
	params.Label, params.RefType, params.RefID = nullable(f.Label), nullable(f.RefType), nullable(f.RefID)
	if q := strings.TrimSpace(f.Q); q != "" {
		params.Q = strings.ToLower(q)
	}
	rows, err := s.db.Read().ListNotes(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("notes: list the notes: %w", err)
	}
	return s.notesOf(ctx, s.db.Read(), e, rows)
}

// checkFilter returns the error of a filter that selects nothing that it
// could mean.
func checkFilter(f Filter) error {
	var errs []error
	switch f.State {
	case "", string(Open), string(Done), string(Archived), StateAll:
	default:
		errs = append(errs, invalid("the filter is invalid", "query.state", "isn't open, done, archived or all"))
	}
	if f.Scope != "" && f.Scope != ScopePlatform && f.Scope != ScopeProject {
		errs = append(errs, invalid("the filter is invalid", "query.scope", "isn't platform or project"))
	}
	if f.RefID != "" && f.RefType == "" {
		errs = append(errs, invalid("the filter is invalid", "query.ref_id", "needs ref_type"))
	}
	if _, ok := refTypeOf(f.RefType); f.RefType != "" && !ok {
		errs = append(errs, invalid("the filter is invalid", "query.ref_type", "isn't a type of resource that notes reference"))
	}
	if len(f.Q) > 200 {
		errs = append(errs, invalid("the filter is invalid", "query.q", "is longer than 200 bytes"))
	}
	if f.Sort != "" && f.Sort != SortUpdated && f.Sort != SortDue {
		errs = append(errs, invalid("the filter is invalid", "query.sort", "isn't updated or due"))
	}
	return apperr.JoinValidation(errs...)
}

// Get returns the note of the project, or of the platform for "", with the
// ID. The caller needs notes.read in the project, or platform_notes.read.
func (s *Service) Get(ctx context.Context, projectID, id string) (Note, error) {
	e, err := s.check(ctx, projectID, false)
	if err != nil {
		return Note{}, err
	}
	row, err := get(ctx, s.db.Read(), projectID, id)
	if err != nil {
		return Note{}, err
	}
	return s.detail(ctx, s.db.Read(), e, row)
}

// detail returns the note that the row stores, with its references and its
// cycles, as the reader whose permissions are e sees it.
func (s *Service) detail(ctx context.Context, q *queries.Queries, e rbac.Effective, row queries.Note) (Note, error) {
	notes, err := s.notesOf(ctx, q, e, []queries.Note{row})
	if err != nil {
		return Note{}, err
	}
	n := notes[0]
	if n.Cycles, err = cycles(ctx, q, n.ID); err != nil {
		return Note{}, err
	}
	return n, nil
}

// get returns the row of the note of the scope with the ID: a note of
// another scope is ErrNotFound.
func get(ctx context.Context, q *queries.Queries, projectID, id string) (queries.Note, error) {
	if !ids.Valid(id) {
		return queries.Note{}, ErrNotFound
	}
	row, err := q.GetNote(ctx, id)
	if err != nil {
		return queries.Note{}, rowErrors.Translate(err)
	}
	if deref(row.ProjectID) != projectID {
		return queries.Note{}, ErrNotFound
	}
	return row, nil
}

// Create creates a note of the project, or of the platform for "", and
// returns it. The caller needs notes.manage in the project, or
// platform_notes.manage, and must read each resource that it references,
// which must be of the note's scope: else a CodeRefNotFound error. It
// records note.created, with the note's content and its date.
func (s *Service) Create(ctx context.Context, projectID string, nn NewNote) (Note, error) {
	e, err := s.check(ctx, projectID, true)
	if err != nil {
		return Note{}, err
	}
	labels, links, err := checkContent(nn.Title, nn.Description, nn.Labels, nn.Links)
	if err != nil {
		return Note{}, err
	}
	refs, err := checkRefs(nn.Refs, projectID)
	if err != nil {
		return Note{}, err
	}
	d, err := checkDate(nn.DueAt, nn.Alert, nn.Lead, nn.Repeat)
	if err != nil {
		return Note{}, err
	}
	labelsJSON, linksJSON, err := encode(labels, links)
	if err != nil {
		return Note{}, err
	}
	dueAt, alert, leads, repeat, err := d.row()
	if err != nil {
		return Note{}, err
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var out Note
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountNotes(ctx, nullableString(projectID))
		if err != nil {
			return err
		}
		if n >= MaxNotes {
			return ErrLimitReached
		}
		if err := checkRefsExist(ctx, q, e, projectID, refs, nil); err != nil {
			return err
		}
		row, err := q.CreateNote(ctx, queries.CreateNoteParams{
			ID: ids.New(), ProjectID: nullableString(projectID), Title: nn.Title, Description: nn.Description,
			Labels: labelsJSON, Links: linksJSON, DueAt: dueAt, Alert: alert, Leads: leads, RepeatEvery: repeat,
			CreatedAt: now, CreatedBy: creator, UpdatedAt: now, UpdatedBy: creator,
		})
		if err != nil {
			return err
		}
		if err := setRefs(ctx, q, row.ID, refs); err != nil {
			return err
		}
		details := audit.Details{"title": row.Title, "description": row.Description, "labels": labels,
			"links": linkDetails(links), "refs": refDetails(refs)}
		maps.Copy(details, d.details())
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NoteCreated, ProjectID: projectID, TargetType: TargetType, TargetID: row.ID, Details: details,
		})
		if err != nil {
			return err
		}
		if err := s.changed(ctx); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, e, row)
		return err
	})
	if err != nil {
		return Note{}, fmt.Errorf("notes: create the note %q: %w", nn.Title, err)
	}
	return out, nil
}

// Update changes the fields of the note that u holds, and returns it. The
// caller needs notes.manage in the project, or platform_notes.manage. An
// archived note is ErrArchived. A reference that the note had stays, even
// one that the caller may not read; a new one is checked as Create does.
// An update that changes nothing writes nothing; another records
// note.updated, with the fields that changed, and the new description, or
// date, alert, lead times and repeat, when they're among them.
func (s *Service) Update(ctx context.Context, projectID, id string, u Update) (Note, error) {
	e, err := s.check(ctx, projectID, true)
	if err != nil {
		return Note{}, err
	}
	updater := request.FromContext(ctx).Principal.ID
	var out Note
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		if State(row.State) == Archived {
			return ErrArchived
		}
		old, err := s.notesOf(ctx, q, e, []queries.Note{row})
		if err != nil {
			return err
		}
		cur := old[0]
		title, description, labels, links := cur.Title, cur.Description, cur.Labels, cur.Links
		if u.Title != nil {
			title = *u.Title
		}
		if u.Description != nil {
			description = *u.Description
		}
		if u.Labels != nil {
			labels = *u.Labels
		}
		if u.Links != nil {
			links = *u.Links
		}
		labels, links, err = checkContent(title, description, labels, links)
		if err != nil {
			return err
		}
		d, err := updatedDate(cur, u)
		if err != nil {
			return err
		}
		refs := keysOf(cur.Refs)
		if u.Refs != nil {
			if refs, err = checkRefs(*u.Refs, projectID); err != nil {
				return err
			}
			if err := checkRefsExist(ctx, q, e, projectID, refs, keysOf(cur.Refs)); err != nil {
				return err
			}
		}
		var fields []string
		details := audit.Details{"title": title}
		if title != cur.Title {
			fields, details["old_title"] = append(fields, "title"), cur.Title
		}
		if description != cur.Description {
			fields, details["description"] = append(fields, "description"), description
		}
		if !slices.Equal(labels, cur.Labels) {
			fields, details["labels"] = append(fields, "labels"), labels
		}
		if !slices.Equal(links, cur.Links) {
			fields, details["links"] = append(fields, "links"), linkDetails(links)
		}
		refsChanged := !slices.Equal(refs, keysOf(cur.Refs))
		if refsChanged {
			fields, details["refs"] = append(fields, "refs"), refDetails(refs)
		}
		was, set := dateOf(cur), d.details()
		if !d.dueAt.Equal(was.dueAt) {
			fields, details["due_at"] = append(fields, "due_at"), set["due_at"]
		}
		if d.alert != was.alert {
			fields, details["alert"] = append(fields, "alert"), d.alert
		}
		if !slices.Equal(d.leads, was.leads) {
			fields, details["lead"] = append(fields, "lead"), FormatLeads(d.leads)
		}
		if d.repeat != was.repeat {
			fields, details["repeat"] = append(fields, "repeat"), set["repeat"]
		}
		if len(fields) == 0 {
			out, err = s.detail(ctx, q, e, row)
			return err
		}
		details["fields"] = fields
		labelsJSON, linksJSON, err := encode(labels, links)
		if err != nil {
			return err
		}
		dueAt, alert, leads, repeat, err := d.row()
		if err != nil {
			return err
		}
		row, err = q.UpdateNote(ctx, queries.UpdateNoteParams{
			ID: id, Title: title, Description: description, Labels: labelsJSON, Links: linksJSON, DueAt: dueAt,
			Alert: alert, Leads: leads, RepeatEvery: repeat, UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: updater,
		})
		if err != nil {
			return rowErrors.Translate(err)
		}
		if refsChanged {
			if err := q.DeleteNoteRefs(ctx, id); err != nil {
				return err
			}
			if err := setRefs(ctx, q, id, refs); err != nil {
				return err
			}
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NoteUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
		if err != nil {
			return err
		}
		if err := s.changed(ctx); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, e, row)
		return err
	})
	if err != nil {
		return Note{}, fmt.Errorf("notes: update the note %s: %w", id, err)
	}
	return out, nil
}

// MarkDone marks the open note done, with a comment of what was done, and
// returns it. Each done is a cycle of the note, which keeps its date then,
// the comment, and who marked it done when (NOTE-02). A note that repeats
// stays open, and its date moves on by the repeat, counted from the date,
// as many times as it takes to come after now; another is done. The caller
// needs notes.manage in the project, or platform_notes.manage. A note
// that's done already is ErrNotOpen, and an archived one ErrArchived. It
// records note.done, with the comment, and the date and the next one.
func (s *Service) MarkDone(ctx context.Context, projectID, id, comment string) (Note, error) {
	if err := checkText("the comment is invalid", "body.comment", comment, MaxComment, true); err != nil {
		return Note{}, err
	}
	e, err := s.check(ctx, projectID, true)
	if err != nil {
		return Note{}, err
	}
	by := request.FromContext(ctx).Principal.ID
	var out Note
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		switch State(row.State) {
		case Archived:
			return ErrArchived
		case Done:
			return ErrNotOpen
		}
		at := s.now()
		now := store.TimeToDB(at)
		err = q.AddNoteCycle(ctx, queries.AddNoteCycleParams{
			ID: ids.New(), NoteID: id, DueAt: row.DueAt, DoneAt: now, DoneBy: by, Comment: comment,
		})
		if err != nil {
			return err
		}
		details := audit.Details{"title": row.Title, "comment": comment}
		repeat, _ := ParseRepeat(deref(row.RepeatEvery))
		switch {
		case row.DueAt != nil && !repeat.IsZero():
			due := store.TimeFromDB(*row.DueAt)
			next, ok := repeat.next(due, at)
			if !ok {
				return invalid("the repeat is invalid", "repeat", "moves the date past the year 9999")
			}
			details["due_at"], details["next_due_at"] = due.UTC().Format(time.RFC3339), next.Format(time.RFC3339)
			row, err = q.MoveNoteDue(ctx, queries.MoveNoteDueParams{
				ID: id, DueAt: new(store.TimeToDB(next)), UpdatedAt: now, UpdatedBy: by,
			})
		default:
			if row.DueAt != nil {
				details["due_at"] = store.TimeFromDB(*row.DueAt).UTC().Format(time.RFC3339)
			}
			row, err = q.SetNoteState(ctx, queries.SetNoteStateParams{
				ID: id, State: string(Done), DoneAt: &now, DoneBy: &by, DoneComment: &comment, UpdatedAt: now, UpdatedBy: by,
			})
		}
		if err != nil {
			return rowErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NoteDone, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
		if err != nil {
			return err
		}
		if err := s.changed(ctx); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, e, row)
		return err
	})
	if err != nil {
		return Note{}, fmt.Errorf("notes: %s the note %s: %w", audit.NoteDone, id, err)
	}
	return out, nil
}

// Archive archives the note, which makes it read-only, and leaves it out of
// the lists that don't ask for it, and returns it. The caller needs
// notes.manage in the project, or platform_notes.manage. A note that's
// archived already is ErrArchived. It records note.archived.
func (s *Service) Archive(ctx context.Context, projectID, id string) (Note, error) {
	return s.setState(ctx, projectID, id, audit.NoteArchived, func(row queries.Note, by string, now int64) (queries.SetNoteStateParams, error) {
		if State(row.State) == Archived {
			return queries.SetNoteStateParams{}, ErrArchived
		}
		return queries.SetNoteStateParams{State: string(Archived), DoneAt: row.DoneAt, DoneBy: row.DoneBy,
			DoneComment: row.DoneComment, ArchivedAt: &now, ArchivedBy: &by}, nil
	})
}

// Reopen opens the done or archived note again, and returns it: its last
// done goes, which the audit log keeps. The caller needs notes.manage in
// the project, or platform_notes.manage. An open note is ErrAlreadyOpen.
// It records note.reopened.
func (s *Service) Reopen(ctx context.Context, projectID, id string) (Note, error) {
	return s.setState(ctx, projectID, id, audit.NoteReopened, func(row queries.Note, _ string, _ int64) (queries.SetNoteStateParams, error) {
		if State(row.State) == Open {
			return queries.SetNoteStateParams{}, ErrAlreadyOpen
		}
		return queries.SetNoteStateParams{State: string(Open)}, nil
	})
}

// setState changes the note's state as next says, records the action with
// the note's title, and returns the note.
func (s *Service) setState(ctx context.Context, projectID, id string, action audit.Action,
	next func(row queries.Note, by string, now int64) (queries.SetNoteStateParams, error)) (Note, error) {
	e, err := s.check(ctx, projectID, true)
	if err != nil {
		return Note{}, err
	}
	by := request.FromContext(ctx).Principal.ID
	var out Note
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		now := store.TimeToDB(s.now())
		params, err := next(row, by, now)
		if err != nil {
			return err
		}
		params.ID, params.UpdatedAt, params.UpdatedBy = id, now, by
		if row, err = q.SetNoteState(ctx, params); err != nil {
			return rowErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action: action, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"title": row.Title},
		})
		if err != nil {
			return err
		}
		if err := s.changed(ctx); err != nil {
			return err
		}
		out, err = s.detail(ctx, q, e, row)
		return err
	})
	if err != nil {
		return Note{}, fmt.Errorf("notes: %s the note %s: %w", action, id, err)
	}
	return out, nil
}

// Delete deletes the note, with its references: deleting is for a note
// made by mistake, and archiving for one that no longer applies. The
// caller needs notes.manage in the project, or platform_notes.manage. It
// records note.deleted.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if _, err := s.check(ctx, projectID, true); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		if err := q.DeleteNote(ctx, id); err != nil {
			return err
		}
		if err := s.changed(ctx); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.NoteDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"title": row.Title},
		})
	})
	if err != nil {
		return fmt.Errorf("notes: delete the note %s: %w", id, err)
	}
	return nil
}

// notesOf returns the notes that the rows store, with their references, as
// the reader whose permissions are e sees them.
func (s *Service) notesOf(ctx context.Context, q *queries.Queries, e rbac.Effective, rows []queries.Note) ([]Note, error) {
	out := make([]Note, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	idx := make(map[string]int, len(rows))
	noteIDs := make([]string, len(rows))
	for i, row := range rows {
		n, err := noteOf(row)
		if err != nil {
			return nil, err
		}
		out[i], idx[row.ID], noteIDs[i] = n, i, row.ID
	}
	refs, err := q.NoteRefs(ctx, noteIDs)
	if err != nil {
		return nil, fmt.Errorf("notes: the references: %w", err)
	}
	for _, r := range refs {
		n := &out[idx[r.NoteID]]
		n.Refs = append(n.Refs, Ref{Type: r.Type, ID: r.RefID})
	}
	if err := resolve(ctx, q, e, out); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.suggest(ctx, q, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// noteOf returns the note that a row stores, without its references and
// its cycles.
func noteOf(row queries.Note) (Note, error) {
	n := Note{
		ID: row.ID, ProjectID: deref(row.ProjectID), Title: row.Title, Description: row.Description,
		State: State(row.State), DoneAt: store.NullTimeFromDB(row.DoneAt), DoneBy: deref(row.DoneBy),
		DoneComment: deref(row.DoneComment), ArchivedAt: store.NullTimeFromDB(row.ArchivedAt),
		ArchivedBy: deref(row.ArchivedBy), DueAt: store.NullTimeFromDB(row.DueAt), Alert: row.Alert == 1,
		CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy, Labels: []string{}, Links: []Link{},
	}
	if err := json.Unmarshal([]byte(row.Labels), &n.Labels); err != nil {
		return Note{}, fmt.Errorf("notes: the labels of the note %s: %w", row.ID, err)
	}
	if err := json.Unmarshal([]byte(row.Links), &n.Links); err != nil {
		return Note{}, fmt.Errorf("notes: the links of the note %s: %w", row.ID, err)
	}
	var err error
	if n.Leads, err = decodeLeads(row.Leads); err != nil {
		return Note{}, fmt.Errorf("notes: the lead times of the note %s: %w", row.ID, err)
	}
	if row.RepeatEvery != nil {
		if n.Repeat, err = ParseRepeat(*row.RepeatEvery); err != nil {
			return Note{}, fmt.Errorf("notes: the repeat of the note %s: %w", row.ID, err)
		}
	}
	return n, nil
}

// checkContent checks a note's title, description, labels and links, and
// returns its labels without the ones that repeat, and its links, trimmed.
func checkContent(title, description string, labels []string, links []Link) ([]string, []Link, error) {
	var errs []error
	if err := checkText("the title is invalid", "body.title", title, MaxTitle, false); err != nil {
		errs = append(errs, err)
	} else if strings.TrimSpace(title) == "" {
		errs = append(errs, invalid("the title is invalid", "body.title", "is empty"))
	}
	switch {
	case len(description) > MaxDescription:
		errs = append(errs, invalid("the description is invalid", "body.description",
			fmt.Sprintf("is longer than %d bytes", MaxDescription)))
	default:
		if err := checkText("the description is invalid", "body.description", description, MaxDescription, true); err != nil {
			errs = append(errs, err)
		}
	}
	if len(labels) > MaxLabels {
		errs = append(errs, invalid("the labels are invalid", "body.labels", fmt.Sprintf("are more than %d", MaxLabels)))
	}
	kept := []string{}
	for i, l := range labels {
		if !labelForm.MatchString(l) {
			errs = append(errs, invalid("the labels are invalid", fmt.Sprintf("body.labels[%d]", i),
				"isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter or a digit"))
			continue
		}
		if !slices.Contains(kept, l) {
			kept = append(kept, l)
		}
	}
	if len(links) > MaxLinks {
		errs = append(errs, invalid("the links are invalid", "body.links", fmt.Sprintf("are more than %d", MaxLinks)))
	}
	trimmed := make([]Link, len(links))
	for i, l := range links {
		l = Link{URL: strings.TrimSpace(l.URL), Title: strings.TrimSpace(l.Title)}
		trimmed[i] = l
		where := fmt.Sprintf("body.links[%d]", i)
		if l.URL == "" && l.Title == "" {
			errs = append(errs, invalid("the links are invalid", where, "has neither a url nor a title"))
		}
		if err := checkText("the links are invalid", where+".title", l.Title, MaxLinkTitle, false); err != nil {
			errs = append(errs, err)
		}
		if l.URL != "" {
			u, err := url.Parse(l.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(l.URL) > MaxLinkURL {
				errs = append(errs, invalid("the links are invalid", where+".url",
					fmt.Sprintf("isn't an http or https URL of up to %d bytes", MaxLinkURL)))
			}
		}
	}
	return kept, trimmed, apperr.JoinValidation(errs...)
}

// checkText returns the error of a text that isn't valid UTF-8, is longer
// than max characters, or has a control character: of any but a tab or a
// line break when lines is true.
func checkText(message, location, s string, maxLen int, lines bool) error {
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case utf8.RuneCountInString(s) > maxLen:
		problem = fmt.Sprintf("is longer than %d characters", maxLen)
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && (!lines || !strings.ContainsRune("\t\n\r", r)) }):
		problem = "has a control character"
		if lines {
			problem = "has a control character other than a tab or a line break"
		}
	default:
		return nil
	}
	return invalid(message, location, problem)
}

// checkRefs checks the form of a note's references: at most MaxRefs, each
// of a type that the scope's notes may reference, once.
func checkRefs(refs []RefKey, projectID string) ([]RefKey, error) {
	var errs []error
	if len(refs) > MaxRefs {
		errs = append(errs, invalid("the references are invalid", "body.refs", fmt.Sprintf("are more than %d", MaxRefs)))
	}
	for i, r := range refs {
		where := fmt.Sprintf("body.refs[%d]", i)
		t, ok := refTypeOf(r.Type)
		switch {
		case !ok:
			errs = append(errs, invalid("the references are invalid", where+".type",
				"isn't a type of resource that notes reference"))
		case !t.allowed(projectID):
			scope, allowed := "a project's", ProjectRefTypes()
			if projectID == "" {
				scope, allowed = "the platform's", PlatformRefTypes()
			}
			errs = append(errs, invalid("the references are invalid", where+".type",
				fmt.Sprintf("isn't a type that %s notes reference: %s", scope, strings.Join(allowed, ", "))))
		case !ids.Valid(r.ID):
			errs = append(errs, invalid("the references are invalid", where+".id", "isn't an ID"))
		case slices.Index(refs, r) < i:
			errs = append(errs, invalid("the references are invalid", where, "is given twice"))
		}
	}
	return slices.Clone(refs), apperr.JoinValidation(errs...)
}

// checkRefsExist checks that each reference names a resource of the note's
// scope that the caller, whose permissions are e, may read: else a
// CodeRefNotFound error that names each. A reference that the note had,
// in had, stays without the check.
func checkRefsExist(ctx context.Context, q *queries.Queries, e rbac.Effective, projectID string, refs, had []RefKey) error {
	probe := Note{ProjectID: projectID}
	var at []int
	for i, r := range refs {
		if !slices.Contains(had, r) {
			probe.Refs, at = append(probe.Refs, Ref{Type: r.Type, ID: r.ID}), append(at, i)
		}
	}
	if len(probe.Refs) == 0 {
		return nil
	}
	notes := []Note{probe}
	if err := resolve(ctx, q, e, notes); err != nil {
		return err
	}
	var details []apperr.Detail
	for j, r := range notes[0].Refs {
		if r.Deleted || r.Hidden {
			details = append(details, apperr.Detail{Location: fmt.Sprintf("body.refs[%d]", at[j]),
				Message: "names no " + strings.ReplaceAll(r.Type, "_", " ") + " of the note's scope that you may read"})
		}
	}
	if len(details) == 0 {
		return nil
	}
	return apperr.New(apperr.Validation, CodeRefNotFound,
		"a reference names a resource that doesn't exist in the note's scope, or that you may not read").
		WithDetails(details...)
}

// setRefs adds the references to the note, in their order.
func setRefs(ctx context.Context, q *queries.Queries, noteID string, refs []RefKey) error {
	for i, r := range refs {
		err := q.AddNoteRef(ctx, queries.AddNoteRefParams{NoteID: noteID, Position: int64(i), Type: r.Type, RefID: r.ID})
		if err != nil {
			return err
		}
	}
	return nil
}

// keysOf returns the keys of the references.
func keysOf(refs []Ref) []RefKey {
	out := make([]RefKey, len(refs))
	for i, r := range refs {
		out[i] = RefKey{Type: r.Type, ID: r.ID}
	}
	return out
}

// encode returns the labels and the links as the table stores them.
func encode(labels []string, links []Link) (string, string, error) {
	l, err := json.Marshal(labels)
	if err != nil {
		return "", "", err
	}
	k, err := json.Marshal(links)
	if err != nil {
		return "", "", err
	}
	return string(l), string(k), nil
}

// refDetails and linkDetails return references and links as audit
// details.
func refDetails(refs []RefKey) []map[string]string {
	out := make([]map[string]string, len(refs))
	for i, r := range refs {
		out[i] = map[string]string{"type": r.Type, "id": r.ID}
	}
	return out
}

func linkDetails(links []Link) []map[string]string {
	out := make([]map[string]string, len(links))
	for i, l := range links {
		out[i] = map[string]string{"url": l.URL, "title": l.Title}
	}
	return out
}

// invalid returns a validation error about one field.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// nullable returns s, or nil when it's "", for a filter of a query.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableString returns a pointer to s, or nil when it's "".
func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
