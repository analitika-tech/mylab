package notes_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

// record records an audit event as the context's principal.
func (e *env) record(ctx context.Context, ev audit.Event) {
	e.t.Helper()
	if err := e.w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return e.w.Audit.Record(ctx, q, ev)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func linkedTitles(list []notes.Linked) string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = n.Title
	}
	return strings.Join(out, ", ")
}

// A resource's get shows the notes that reference it, which the caller may
// read: the project's, and the platform's for the types that they
// reference, open ones first, but no archived one (NOTE-03).
func TestLinking(t *testing.T) {
	e := newEnv(t)
	admin, viewer, outsider := e.w.User(t, rbac.AdminRole), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	noNotes := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.VariablesRead)
	e.w.Bind(t, e.p, outsider, noNotes.Name)
	asOwner, asAdmin := testworld.As(t.Context(), e.owner), testworld.As(t.Context(), admin)
	asViewer, asOutsider := testworld.As(t.Context(), viewer), testworld.As(t.Context(), outsider)
	token, other := e.variable(e.p, "BACKUP_S3_KEY"), e.variable(e.p, "OTHER")
	server := e.server(e.p, "vm-1")
	worker, now := ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: worker, ProjectID: e.p, CredentialHash: strings.Repeat("a", 64), ServerID: &server, Hostname: "vm", OS: "linux",
			Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: now,
		})
		return err
	})
	create := func(ctx context.Context, projectID, title string, refs ...notes.RefKey) notes.Note {
		t.Helper()
		n, err := e.s.Create(ctx, projectID, notes.NewNote{Title: title, Refs: refs})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	tokenRef := notes.RefKey{Type: notes.RefVariable, ID: token}
	done := create(asOwner, e.p, "Done", tokenRef)
	if _, err := e.s.MarkDone(asOwner, e.p, done.ID, "ok"); err != nil {
		t.Fatal(err)
	}
	create(asOwner, e.p, "Older", tokenRef)
	create(asOwner, e.p, "Newer", tokenRef, notes.RefKey{Type: notes.RefVariable, ID: other})
	archived := create(asOwner, e.p, "Archived", tokenRef)
	if _, err := e.s.Archive(asOwner, e.p, archived.ID); err != nil {
		t.Fatal(err)
	}
	create(asOwner, e.p, "Of the worker", notes.RefKey{Type: notes.RefWorker, ID: worker})
	create(asAdmin, "", "The platform's, of the worker", notes.RefKey{Type: notes.RefWorker, ID: worker})

	for _, c := range []struct {
		name             string
		ctx              context.Context
		projectID, t, id string
		want             string
	}{
		{"the viewer, of the token", asViewer, e.p, notes.RefVariable, token, "Newer, Older, Done"},
		{"the viewer, of the other", asViewer, e.p, notes.RefVariable, other, "Newer"},
		{"one without notes.read", asOutsider, e.p, notes.RefVariable, token, ""},
		{"the viewer, of the worker", asViewer, e.p, notes.RefWorker, worker, "Of the worker"},
		{"the admin, of the worker", asAdmin, e.p, notes.RefWorker, worker, "The platform's, of the worker, Of the worker"},
		{"a type that no note references", asViewer, e.p, "alert_check", token, ""},
		{"a resource of another project", asAdmin, e.w.Project(t, e.owner), notes.RefVariable, token, ""},
	} {
		got, err := e.s.Linking(c.ctx, c.projectID, c.t, c.id)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if linkedTitles(got) != c.want {
			t.Errorf("%s: the notes are %q, want %q", c.name, linkedTitles(got), c.want)
		}
		if got == nil {
			t.Errorf("%s: the notes are nil", c.name)
		}
	}
	got, err := e.s.Linking(asViewer, e.p, notes.RefVariable, token)
	if err != nil || len(got) != 3 || got[0].State != notes.Open || got[2].State != notes.Done || got[0].ProjectID != e.p ||
		!got[0].DueAt.IsZero() {
		t.Errorf("the token's notes are %+v, %v", got, err)
	}
}

// actions returns the events' actions, each with what it's about.
func actions(list []notes.Event) []string {
	out := make([]string, len(list))
	for i, ev := range list {
		out[i] = string(ev.Action) + " " + ev.TargetName
	}
	return out
}

// A note's timeline merges its own events and those of the resources that
// it references, newest first, from the audit log: the resources' for
// those who read the project's audit log (NOTE-03). A note whose every
// reference is deleted suggests archiving it.
func TestTimeline(t *testing.T) {
	e := newEnv(t)
	maintainer, viewer := e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	asMaintainer, asViewer := testworld.As(t.Context(), maintainer), testworld.As(t.Context(), viewer)
	token := e.variable(e.p, "BACKUP_S3_KEY")
	n, err := e.s.Create(asMaintainer, e.p, notes.NewNote{Title: "Rotate the token",
		Refs: []notes.RefKey{{Type: notes.RefVariable, ID: token}}})
	if err != nil {
		t.Fatal(err)
	}
	if n.SuggestArchive || n.SuggestDone {
		t.Errorf("the new note suggests %+v", n)
	}
	// The variable changes, in the project and as another project's
	// target with its ID, which isn't the note's.
	e.record(asMaintainer, audit.Event{Action: audit.VariableUpdated, ProjectID: e.p, TargetType: notes.RefVariable,
		TargetID: token, Details: audit.Details{"name": "BACKUP_S3_KEY"}})
	e.record(asMaintainer, audit.Event{Action: audit.VariableUpdated, ProjectID: e.w.Project(t, e.owner),
		TargetType: notes.RefVariable, TargetID: token})
	e.record(asMaintainer, audit.Event{Action: audit.VariableUpdated, Outcome: audit.Denied, ProjectID: e.p,
		TargetType: notes.RefVariable, TargetID: token})
	if _, err := e.s.Update(asMaintainer, e.p, n.ID, notes.Update{Title: new("Rotate the backup storage's key")}); err != nil {
		t.Fatal(err)
	}

	list, err := e.s.Timeline(asMaintainer, e.p, n.ID, "", 10)
	want := []string{"note.updated Rotate the backup storage's key", "variable.updated BACKUP_S3_KEY", "note.created Rotate the backup storage's key"}
	if err != nil || !slices.Equal(actions(list), want) {
		t.Fatalf("the maintainer's timeline is %q, %v, want %q", actions(list), err, want)
	}
	if list[1].Actor.ID != maintainer.ID || list[1].Actor.Email != maintainer.Email {
		t.Errorf("the variable's change is by %+v", list[1].Actor)
	}
	// A page at a time.
	page, err := e.s.Timeline(asMaintainer, e.p, n.ID, list[0].ID, 1)
	if err != nil || !slices.Equal(actions(page), want[1:2]) {
		t.Errorf("the second page is %q, %v", actions(page), err)
	}
	// A viewer, without audit.read, sees the note's own.
	list, err = e.s.Timeline(asViewer, e.p, n.ID, "", 10)
	if err != nil || !slices.Equal(actions(list), []string{want[0], want[2]}) {
		t.Errorf("the viewer's timeline is %q, %v", actions(list), err)
	}

	// The variable goes: its deletion is on the timeline, and the note
	// suggests archiving it.
	e.exec(`DELETE FROM variables WHERE id = ?`, token)
	e.record(asMaintainer, audit.Event{Action: audit.VariableDeleted, ProjectID: e.p, TargetType: notes.RefVariable,
		TargetID: token})
	list, err = e.s.Timeline(asMaintainer, e.p, n.ID, "", 1)
	if err != nil || !slices.Equal(actions(list), []string{"variable.deleted "}) {
		t.Errorf("the timeline after the deletion is %q, %v", actions(list), err)
	}
	got, err := e.s.Get(asViewer, e.p, n.ID)
	if err != nil || !got.SuggestArchive || got.SuggestDone || got.State != notes.Open {
		t.Errorf("the note of a deleted variable is %+v, %v", got, err)
	}
	if got, err = e.s.Archive(asMaintainer, e.p, n.ID); err != nil || got.SuggestArchive {
		t.Errorf("the archived note is %+v, %v", got, err)
	}

	// Another scope's note, and a note that doesn't exist, aren't found.
	for _, c := range []struct{ projectID, id string }{{"", n.ID}, {e.p, ids.New()}, {e.p, "x"}} {
		if _, err := e.s.Timeline(asMaintainer, c.projectID, c.id, "", 10); code(err) != "note_not_found" && code(err) != rbac.CodePermissionDenied {
			t.Errorf("the timeline of %q in %q: %v", c.id, c.projectID, err)
		}
	}
}

// A platform note's timeline has the resources' events, of any project and
// of none, for those who read the whole audit log.
func TestPlatformTimeline(t *testing.T) {
	e := newEnv(t)
	admin, reader := e.w.User(t, rbac.AdminRole), e.w.User(t)
	notesReader := e.w.Role(t, rbac.ScopePlatform, rbac.PlatformNotesRead, rbac.UsersRead)
	e.w.Grant(t, reader, notesReader.Name)
	asAdmin, asReader := testworld.As(t.Context(), admin), testworld.As(t.Context(), reader)
	n, err := e.s.Create(asAdmin, "", notes.NewNote{Title: "The owner's access",
		Refs: []notes.RefKey{{Type: notes.RefUser, ID: e.owner.ID}, {Type: notes.RefProject, ID: e.p}}})
	if err != nil {
		t.Fatal(err)
	}
	e.record(asAdmin, audit.Event{Action: audit.UserUpdated, TargetType: notes.RefUser, TargetID: e.owner.ID})
	e.record(asAdmin, audit.Event{Action: audit.ProjectUpdated, ProjectID: e.p, TargetType: notes.RefProject, TargetID: e.p})
	list, err := e.s.Timeline(asAdmin, "", n.ID, "", 10)
	if err != nil || len(list) != 3 || list[0].Action != audit.ProjectUpdated || list[1].Action != audit.UserUpdated ||
		list[1].TargetName != e.owner.Email || list[2].Action != audit.NoteCreated {
		t.Errorf("the admin's timeline is %q, %v", actions(list), err)
	}
	list, err = e.s.Timeline(asReader, "", n.ID, "", 10)
	if err != nil || len(list) != 1 || list[0].Action != audit.NoteCreated {
		t.Errorf("the timeline of a reader without audit.read_all is %q, %v", actions(list), err)
	}
	if _, err := e.s.Timeline(testworld.As(t.Context(), e.owner), "", n.ID, "", 10); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a project owner's timeline of a platform note: %v", err)
	}
	if got, err := e.s.Linking(asAdmin, e.p, notes.RefProject, e.p); err != nil || linkedTitles(got) != "The owner's access" {
		t.Errorf("the project's notes are %q, %v", linkedTitles(got), err)
	}
	if got, err := e.s.Linking(asReader, "", notes.RefUser, e.owner.ID); err != nil || linkedTitles(got) != "The owner's access" {
		t.Errorf("the user's notes, for a reader of the platform's notes, are %q, %v", linkedTitles(got), err)
	}
	if got, err := e.s.Linking(testworld.As(t.Context(), e.owner), e.p, notes.RefProject, e.p); err != nil || len(got) != 0 {
		t.Errorf("the project's notes, for its owner, are %q, %v", linkedTitles(got), err)
	}
}

// "Mark done?" counts a person's change of a reference after the latest of
// the lead time's start, the note's creation and its last done: not one
// from before the note existed, nor one of the cycle that a done ended, nor
// the master's or a worker's own (#197).
func TestSuggestDoneSince(t *testing.T) {
	e := newEnv(t)
	maintainer := e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	asMaintainer := testworld.As(t.Context(), maintainer)
	token := e.variable(e.p, "OVHCLOUD_APPLICATION_KEY")
	changed := func() {
		t.Helper()
		e.record(asMaintainer, audit.Event{Action: audit.VariableUpdated, ProjectID: e.p, TargetType: notes.RefVariable,
			TargetID: token})
		time.Sleep(5 * time.Millisecond) // a later time than the change's, to the millisecond
	}
	suggests := func(id string) bool {
		t.Helper()
		n, err := e.s.Get(asMaintainer, e.p, id)
		if err != nil {
			t.Fatal(err)
		}
		return n.SuggestDone
	}

	// A change before the note existed, in what is its lead time: the
	// note, overdue at once, doesn't suggest it.
	changed()
	n, err := e.s.Create(asMaintainer, e.p, notes.NewNote{Title: "Renew the key", DueAt: time.Now().Add(-time.Hour),
		Alert: true, Repeat: "10d", Refs: []notes.RefKey{{Type: notes.RefVariable, ID: token}}})
	if err != nil {
		t.Fatal(err)
	}
	if n.SuggestDone || suggests(n.ID) {
		t.Error("a change from before the note existed suggests marking it done")
	}
	// The master's own change, such as a git sync, and a worker's don't
	// count; a person's does.
	e.record(t.Context(), audit.Event{Action: audit.VariableUpdated, Actor: audit.System, ProjectID: e.p,
		TargetType: notes.RefVariable, TargetID: token})
	e.record(t.Context(), audit.Event{Action: audit.VariableUpdated, Actor: audit.Actor{Type: audit.ActorWorker, ID: ids.New()},
		ProjectID: e.p, TargetType: notes.RefVariable, TargetID: token})
	if suggests(n.ID) {
		t.Error("the master's or a worker's change suggests marking it done")
	}
	changed()
	if !suggests(n.ID) {
		t.Error("a person's change after the note was created doesn't suggest marking it done")
	}
	// Marked done, it repeats, in 10 days, in its 30-day lead time again:
	// the change was the cycle's that ended, until a new one.
	done, err := e.s.MarkDone(asMaintainer, e.p, n.ID, "Renewed")
	if err != nil || done.State != notes.Open || len(done.Cycles) != 1 {
		t.Fatalf("the repeating note done is %+v, %v", done, err)
	}
	if done.SuggestDone || suggests(n.ID) {
		t.Error("a change before the note was last marked done suggests it again")
	}
	time.Sleep(5 * time.Millisecond)
	changed()
	if !suggests(n.ID) {
		t.Error("a change after the note was last marked done doesn't suggest it")
	}
	// A system event newer than a person's change doesn't hide it.
	e.record(t.Context(), audit.Event{Action: audit.VariableUpdated, Actor: audit.System, ProjectID: e.p,
		TargetType: notes.RefVariable, TargetID: token})
	if !suggests(n.ID) {
		t.Error("the master's newer event hides a person's change")
	}
}
