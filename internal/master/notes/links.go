package notes

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// What NOTE-03 adds to the notes: the notes on each resource's get, a
// note's timeline, and the suggestions to mark a note done or to archive it.

// MaxLinked is how many notes a resource's get shows at most.
const MaxLinked = 50

// Linked is a note that references a resource, as the resource's get shows
// it.
type Linked struct {
	ID string
	// ProjectID is the note's project, or "" for a platform note.
	ProjectID string
	Title     string
	State     State
	// DueAt is when the note is due: the zero time for a note without a
	// date (NOTE-02).
	DueAt time.Time
}

// linkedOf returns the note as a resource's get shows it.
func linkedOf(n Note) Linked {
	return Linked{ID: n.ID, ProjectID: n.ProjectID, Title: n.Title, State: n.State, DueAt: n.DueAt}
}

// Linking returns up to MaxLinked of the notes that reference the resource
// of the type, the target type of its audit events, with the ID, for the
// resource's get, which names the resource's project, or "" for one of the
// platform: the open ones first, then each newest change first. They are
// those that the caller may read, but the archived ones: the project's
// notes, with notes.read in it, when the type is one that a project's notes
// reference; and the platform's, with platform_notes.read, when it's one
// that the platform's do, such as a worker or a project. A type that no
// note references has none.
func (s *Service) Linking(ctx context.Context, projectID, refType, refID string) ([]Linked, error) {
	t, ok := refTypeOf(refType)
	if !ok || refID == "" {
		return []Linked{}, nil
	}
	e, err := s.rbac.Caller(ctx)
	if err != nil {
		return nil, err
	}
	q := s.db.Read()
	var rows []queries.Note
	if t.project && projectID != "" && e.HasProject(projectID, rbac.NotesRead) {
		got, err := q.ProjectNotesLinking(ctx, queries.ProjectNotesLinkingParams{
			ProjectID: &projectID, RefType: refType, RefID: refID, RowLimit: MaxLinked,
		})
		if err != nil {
			return nil, fmt.Errorf("notes: the notes that reference the %s %s: %w", refType, refID, err)
		}
		rows = append(rows, got...)
	}
	if t.platform && e.HasPlatform(rbac.PlatformNotesRead) {
		got, err := q.PlatformNotesLinking(ctx, queries.PlatformNotesLinkingParams{
			RefType: refType, RefID: refID, RowLimit: MaxLinked,
		})
		if err != nil {
			return nil, fmt.Errorf("notes: the platform notes that reference the %s %s: %w", refType, refID, err)
		}
		rows = append(rows, got...)
	}
	out := make([]Linked, 0, len(rows))
	for _, row := range rows {
		n, err := noteOf(row)
		if err != nil {
			return nil, err
		}
		out = append(out, linkedOf(n))
	}
	// Both scopes' notes in one order, as each query gives its own.
	byState := map[State]int{Open: 0, Done: 1}
	updated := make(map[string]int64, len(rows))
	for _, row := range rows {
		updated[row.ID] = row.UpdatedAt
	}
	slices.SortStableFunc(out, func(a, b Linked) int {
		return cmp.Or(cmp.Compare(byState[a.State], byState[b.State]), cmp.Compare(updated[b.ID], updated[a.ID]),
			cmp.Compare(b.ID, a.ID))
	})
	if len(out) > MaxLinked {
		out = out[:MaxLinked]
	}
	return out, nil
}

// Event is an event of a note's timeline: an audit event about the note, or
// about a resource that it references.
type Event struct {
	audit.Entry
	// TargetName is what the event is about: the note's title, or the name
	// of the resource now, as the note's reference shows it; "" when it's
	// deleted.
	TargetName string
}

// Timeline returns up to limit of the events of the note's timeline, of the
// project, or of the platform for "", newest first: from the newest when
// after is "", and otherwise from the one after the event with that ID. It
// merges, from the audit log at the time of the call, so that nothing new
// is recorded, and within its retention:
//   - the note's own events, which every reader of the note reads;
//   - the successful events about the resources that it references, of
//     the note's project, or of any project and of none for a platform
//     note, for a reader who reads the audit log there: audit.read in the
//     note's project, or audit.read_all for a platform note. A reference
//     that's hidden from the reader has none, and a deleted one keeps its
//     events, its deletion among them.
//
// The caller needs notes.read in the project, or platform_notes.read. A
// note of another scope is ErrNotFound.
func (s *Service) Timeline(ctx context.Context, projectID, id, after string, limit int) ([]Event, error) {
	e, err := s.check(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	row, err := get(ctx, s.db.Read(), projectID, id)
	if err != nil {
		return nil, err
	}
	notes, err := s.notesOf(ctx, s.db.Read(), e, []queries.Note{row})
	if err != nil {
		return nil, err
	}
	n := notes[0]
	names := map[audit.Target]string{{Type: TargetType, ID: n.ID}: n.Title}
	targets := []audit.Target{{Type: TargetType, ID: n.ID}}
	if readsEvents(e, projectID) {
		for _, r := range n.Refs {
			if r.Hidden {
				continue
			}
			t := audit.Target{Type: r.Type, ID: r.ID}
			targets, names[t] = append(targets, t), r.Name
		}
	}
	entries, err := s.audit.About(ctx, projectID, targets, after, limit)
	if err != nil {
		return nil, fmt.Errorf("notes: the timeline of the note %s: %w", id, err)
	}
	out := make([]Event, len(entries))
	for i, en := range entries {
		out[i] = Event{Entry: en, TargetName: names[audit.Target{Type: en.TargetType, ID: en.TargetID}]}
	}
	return out, nil
}

// readsEvents reports whether the reader whose permissions are e reads the
// audit events of the resources that the notes of the project, or of the
// platform for "", reference: as the audit log's own endpoints allow, with
// audit.read in the project, or audit.read_all, which reads every project's
// events and the platform's, for the platform's notes.
func readsEvents(e rbac.Effective, projectID string) bool {
	if projectID == "" {
		return e.HasPlatform(rbac.AuditReadAll)
	}
	return e.HasProject(projectID, rbac.AuditRead)
}

// suggest sets the note's suggestions, as the reader sees its references,
// reading the note's cycles through q:
//   - SuggestArchive, for a note that isn't archived, has references, and
//     whose every reference is deleted. One that's hidden from the reader
//     counts as there;
//   - SuggestDone, for an open note in its lead time, once a person changed
//     a resource that it references, and that the reader may read, after
//     its lead time began, after the note was created, and after it was
//     last marked done (#197). It's never marked done by itself.
func (s *Service) suggest(ctx context.Context, q *queries.Queries, n *Note) error {
	n.SuggestArchive = n.State != Archived && len(n.Refs) > 0 &&
		!slices.ContainsFunc(n.Refs, func(r Ref) bool { return !r.Deleted })
	if n.State != Open {
		return nil
	}
	began, ok := inLeadTime(*n, s.now())
	if !ok {
		return nil
	}
	since, err := doneSince(ctx, q, *n, began)
	if err != nil {
		return err
	}
	n.SuggestDone, err = s.changedSince(ctx, *n, since)
	return err
}

// doneSince returns the time after which a change of a resource that the
// note references suggests marking it done: the latest of when its lead
// time began, when it was created, and when it was last marked done, which
// for a repeating note is when its current cycle began. A change before it
// was made for another date, or before the note existed (#197).
func doneSince(ctx context.Context, q *queries.Queries, n Note, began time.Time) (time.Time, error) {
	since := began
	if n.CreatedAt.After(since) {
		since = n.CreatedAt
	}
	last, err := q.NoteCycles(ctx, queries.NoteCyclesParams{NoteID: n.ID, RowLimit: 1})
	if err != nil {
		return time.Time{}, fmt.Errorf("notes: the last cycle of the note %s: %w", n.ID, err)
	}
	if len(last) > 0 {
		if done := store.TimeFromDB(last[0].DoneAt); done.After(since) {
			since = done
		}
	}
	return since, nil
}

// changesPage is how many events of a note's references changedSince reads
// at a time.
const changesPage = 50

// changedSince reports whether a person changed a resource that the note
// references, and that the reader may read, after the time: whether a
// successful audit event about it after the time is a user's, in the web
// UI or with an API token. The master's own events, such as a git sync,
// and a worker's don't count (decided with the user on 2026-12-17, #197).
func (s *Service) changedSince(ctx context.Context, n Note, since time.Time) (bool, error) {
	var targets []audit.Target
	for _, r := range n.Refs {
		if !r.Hidden {
			targets = append(targets, audit.Target{Type: r.Type, ID: r.ID})
		}
	}
	if len(targets) == 0 {
		return false, nil
	}
	after := ""
	for {
		page, err := s.audit.About(ctx, n.ProjectID, targets, after, changesPage)
		if err != nil {
			return false, fmt.Errorf("notes: the changes of the note %s's references: %w", n.ID, err)
		}
		for _, en := range page {
			if !en.Time.After(since) {
				return false, nil
			}
			if en.Actor.Type == audit.ActorUser {
				return true, nil
			}
		}
		if len(page) < changesPage {
			return false, nil
		}
		after = page[len(page)-1].ID
	}
}

// inLeadTime returns when the first lead time of the note's date began,
// and whether it has, at now: a change after it of a resource that the
// note references suggests marking it done. Only a dated note with its
// alert on has lead times (NOTE-02): the first is the longest, and an
// overdue note is still in it.
func inLeadTime(n Note, now time.Time) (time.Time, bool) {
	if n.DueAt.IsZero() || !n.Alert || len(n.Leads) == 0 {
		return time.Time{}, false
	}
	began := n.DueAt.Add(-slices.Max(n.Leads))
	return began, !now.Before(began)
}
