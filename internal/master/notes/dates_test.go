package notes_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

const day = 24 * time.Hour

func date(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// A note's date, its alert's lead times, the default ones, and its repeat;
// what a date needs, and what removing it removes (NOTE-02).
func TestNoteDates(t *testing.T) {
	e := newEnv(t)
	ctx := testworld.As(t.Context(), e.owner)
	due := date("2027-12-09T17:59:00Z")
	n, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "Rotate the backup key", DueAt: due, Alert: true})
	if err != nil {
		t.Fatal(err)
	}
	if !n.DueAt.Equal(due) || !n.Alert || !slices.Equal(n.Leads, notes.DefaultLeads) || !n.Repeat.IsZero() {
		t.Errorf("the note is %+v", n)
	}
	lead := []string{"1d", "90m", "7d", "1d"}
	n, err = e.s.Create(ctx, e.p, notes.NewNote{Title: "Renew", DueAt: due, Alert: true, Lead: lead, Repeat: "12mo"})
	if err != nil {
		t.Fatal(err)
	}
	if got := notes.FormatLeads(n.Leads); !slices.Equal(got, []string{"7d", "1d", "90m"}) || n.Repeat.String() != "12mo" {
		t.Errorf("the lead times are %v, and the repeat %s", got, n.Repeat)
	}
	got, err := e.s.Get(ctx, e.p, n.ID)
	if err != nil || !slices.Equal(got.Leads, n.Leads) || got.Repeat != n.Repeat || got.Cycles == nil {
		t.Errorf("the note's get is %+v, %v", got, err)
	}
	entries, err := e.w.Audit.List(t.Context(), audit.Filter{TargetType: notes.TargetType, TargetID: n.ID}, "", 10)
	if err != nil || len(entries) != 1 || !strings.Contains(string(entries[0].Details), `"lead":["7d","1d","90m"]`) ||
		!strings.Contains(string(entries[0].Details), `"due_at":"2027-12-09T17:59:00Z"`) {
		t.Errorf("the creation's event is %+v, %v", entries, err)
	}

	for what, nn := range map[string]notes.NewNote{
		"an alert without a date":     {Title: "x", Alert: true},
		"lead times without alert":    {Title: "x", DueAt: due, Lead: []string{"7d"}},
		"a repeat without a date":     {Title: "x", Repeat: "12mo"},
		"a repeat in minutes":         {Title: "x", DueAt: due, Repeat: "12m"},
		"a repeat over ten years":     {Title: "x", DueAt: due, Repeat: "121mo"},
		"a lead time of 0":            {Title: "x", DueAt: due, Alert: true, Lead: []string{"0d"}},
		"a lead time over a year":     {Title: "x", DueAt: due, Alert: true, Lead: []string{"366d"}},
		"a lead time in weeks":        {Title: "x", DueAt: due, Alert: true, Lead: []string{"2w"}},
		"six lead times":              {Title: "x", DueAt: due, Alert: true, Lead: []string{"6d", "5d", "4d", "3d", "2d", "1d"}},
		"a date past the year 9999":   {Title: "x", DueAt: date("9999-12-31T23:00:00Z").Add(2 * time.Hour)},
		"a date before the year 1970": {Title: "x", DueAt: date("1969-12-31T00:00:00Z")},
	} {
		if _, err := e.s.Create(ctx, e.p, nn); code(err) != "validation_failed" {
			t.Errorf("%s: %v", what, err)
		}
	}

	// Lead times without the alert's change are refused; turning it off
	// removes them; removing the date removes the alert and the repeat.
	lead = []string{"2d"}
	if _, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Alert: new(false), Lead: &lead}); code(err) != "validation_failed" {
		t.Errorf("lead times without the alert: %v", err)
	}
	u, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Lead: &lead})
	if err != nil || notes.FormatLeads(u.Leads)[0] != "2d" {
		t.Errorf("new lead times: %+v, %v", u, err)
	}
	if u, err = e.s.Update(ctx, e.p, n.ID, notes.Update{Alert: new(false)}); err != nil || u.Alert || len(u.Leads) != 0 ||
		u.Repeat.IsZero() {
		t.Errorf("the alert off: %+v, %v", u, err)
	}
	if u, err = e.s.Update(ctx, e.p, n.ID, notes.Update{Alert: new(true)}); err != nil || !slices.Equal(u.Leads, notes.DefaultLeads) {
		t.Errorf("the alert on again: %+v, %v", u, err)
	}
	if u, err = e.s.Update(ctx, e.p, n.ID, notes.Update{DueAt: &time.Time{}}); err != nil || !u.DueAt.IsZero() || u.Alert ||
		len(u.Leads) != 0 || !u.Repeat.IsZero() {
		t.Errorf("the date removed: %+v, %v", u, err)
	}
	if _, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Alert: new(true)}); code(err) != "validation_failed" {
		t.Errorf("an alert without a date: %v", err)
	}
	entries, err = e.w.Audit.List(t.Context(), audit.Filter{TargetType: notes.TargetType, TargetID: n.ID}, "", 10)
	if err != nil || !strings.Contains(string(entries[0].Details), `"fields":["due_at","alert","lead","repeat"]`) {
		t.Errorf("the latest event is %+v, %v", entries[0], err)
	}
}

// Each done is a cycle of the note, with its date then. A repeating note
// stays open, and its date moves on by the repeat, counted from the date:
// a month's last day when it's shorter, and past now when it's done late.
func TestNoteRepeat(t *testing.T) {
	e := newEnv(t)
	now := date("2026-12-16T10:00:00Z")
	e.s.SetClock(func() time.Time { return now })
	ctx := testworld.As(t.Context(), e.owner)
	for _, c := range []struct {
		due, repeat, next string
	}{
		{"2027-12-09T17:59:00Z", "12mo", "2028-12-09T17:59:00Z"},
		{"2027-01-31T10:00:00Z", "1mo", "2027-02-28T10:00:00Z"},
		{"2026-12-20T10:00:00Z", "90d", "2027-03-20T10:00:00Z"},
		// Done 100 days late: the first date of its schedule after now.
		{"2026-09-07T10:00:00Z", "30d", "2027-01-05T10:00:00Z"},
	} {
		n, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "Rotate", DueAt: date(c.due), Alert: true, Repeat: c.repeat})
		if err != nil {
			t.Fatal(err)
		}
		n, err = e.s.MarkDone(ctx, e.p, n.ID, "ok")
		if err != nil {
			t.Fatal(err)
		}
		if n.State != notes.Open || !n.DueAt.Equal(date(c.next)) || !n.DoneAt.IsZero() || len(n.Cycles) != 1 ||
			n.Cycles[0].Comment != "ok" || !n.Cycles[0].DueAt.Equal(date(c.due)) || n.Cycles[0].DoneBy != e.owner.ID ||
			!n.Cycles[0].DoneAt.Equal(now) || !n.Alert {
			t.Errorf("%s every %s, done: %+v", c.due, c.repeat, n)
		}
		entries, err := e.w.Audit.List(t.Context(), audit.Filter{TargetType: notes.TargetType, TargetID: n.ID}, "", 1)
		if err != nil || entries[0].Action != audit.NoteDone || !strings.Contains(string(entries[0].Details), `"next_due_at":"`+c.next+`"`) {
			t.Errorf("the done's event is %+v, %v", entries, err)
		}
	}

	// A note that doesn't repeat is done, with its cycle, which a reopening
	// keeps: the next done is another cycle, the newest first.
	n, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "Once", DueAt: date("2027-01-01T00:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if n, err = e.s.MarkDone(ctx, e.p, n.ID, "first"); err != nil || n.State != notes.Done || n.DoneComment != "first" ||
		len(n.Cycles) != 1 {
		t.Fatalf("the done note is %+v, %v", n, err)
	}
	if _, err := e.s.Reopen(ctx, e.p, n.ID); err != nil {
		t.Fatal(err)
	}
	n, err = e.s.MarkDone(ctx, e.p, n.ID, "second")
	if err != nil || len(n.Cycles) != 2 || n.Cycles[0].Comment != "second" || n.Cycles[1].Comment != "first" {
		t.Errorf("the cycles are %+v, %v", n.Cycles, err)
	}
	// A note without a date has cycles too, without one.
	n, err = e.s.Create(ctx, e.p, notes.NewNote{Title: "Undated"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err = e.s.MarkDone(ctx, e.p, n.ID, ""); err != nil || len(n.Cycles) != 1 || !n.Cycles[0].DueAt.IsZero() {
		t.Errorf("the undated note's cycles are %+v, %v", n.Cycles, err)
	}
}

// sort=due lists the soonest date first, then the notes without one, each
// newest change first, in pages; due_before selects the dates before it; a
// cursor of another sort is refused.
func TestNoteSortDue(t *testing.T) {
	e := newEnv(t)
	ctx := testworld.As(t.Context(), e.owner)
	for _, c := range []struct {
		title string
		due   time.Time
	}{
		{"c", date("2027-03-01T00:00:00Z")}, {"none-1", time.Time{}}, {"a", date("2027-01-01T00:00:00Z")},
		{"b1", date("2027-02-01T00:00:00Z")}, {"none-2", time.Time{}}, {"b2", date("2027-02-01T00:00:00Z")},
	} {
		if _, err := e.s.Create(ctx, e.p, notes.NewNote{Title: c.title, DueAt: c.due}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	f := notes.Filter{Sort: notes.SortDue}
	var got []string
	var after notes.Cursor
	for range 10 {
		list, err := e.s.List(ctx, e.p, f, after, 3)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, titles(list[:min(len(list), 2)])...)
		if len(list) <= 2 {
			break
		}
		after = notes.CursorOf(list[1], f)
	}
	if want := []string{"a", "b2", "b1", "c", "none-2", "none-1"}; !slices.Equal(got, want) {
		t.Errorf("sorted by date, the pages are %v, want %v", got, want)
	}
	list, err := e.s.List(ctx, e.p, notes.Filter{DueBefore: date("2027-02-15T00:00:00Z")}, notes.Cursor{}, 10)
	if err != nil || !slices.Equal(titles(list), []string{"b2", "b1", "a"}) {
		t.Errorf("due before 15 February: %v, %v", titles(list), err)
	}
	if _, err := e.s.List(ctx, e.p, notes.Filter{}, after, 10); code(err) != "validation_failed" {
		t.Errorf("a cursor of the sort by date, of the default sort: %v", err)
	}
	if _, err := e.s.List(ctx, e.p, notes.Filter{Sort: "title"}, notes.Cursor{}, 10); code(err) != "validation_failed" {
		t.Errorf("a sort by title: %v", err)
	}
	for _, c := range []notes.Cursor{after, {ByDue: true, UpdatedAt: time.UnixMilli(5), ID: list[0].ID}, notes.CursorOf(list[0], notes.Filter{})} {
		if got, ok := notes.ParseCursor(c.Key()); !ok || got.ByDue != c.ByDue || !got.DueAt.Equal(c.DueAt) || got.ID != c.ID {
			t.Errorf("the cursor %+v parses as %+v, %v", c, got, ok)
		}
	}
}

// The reminders are the open notes whose alert is on and whose first lead
// time has begun, or whose date has passed: of every scope for the alerts'
// engine, and of a project, for a reader of its notes, for its inventory.
// Each change of a note calls the change hooks once it commits.
func TestReminders(t *testing.T) {
	e := newEnv(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	e.s.SetClock(func() time.Time { return now })
	changes := 0
	e.s.AddChangeHook(func() { changes++ })
	ctx := testworld.As(t.Context(), e.owner)
	admin := testworld.As(t.Context(), e.w.User(t, rbac.AdminRole))
	create := func(ctx context.Context, project string, nn notes.NewNote) notes.Note {
		t.Helper()
		n, err := e.s.Create(ctx, project, nn)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	soon := create(ctx, e.p, notes.NewNote{Title: "soon", DueAt: now.Add(2 * day), Alert: true})
	create(ctx, e.p, notes.NewNote{Title: "no alert", DueAt: now.Add(time.Hour)})
	create(ctx, e.p, notes.NewNote{Title: "later", DueAt: now.Add(2 * day), Alert: true, Lead: []string{"1d"}})
	late := create(ctx, e.p, notes.NewNote{Title: "late", DueAt: now.Add(-time.Hour), Alert: true, Lead: []string{"1h"}})
	platform := create(admin, "", notes.NewNote{Title: "platform", DueAt: now.Add(time.Minute), Alert: true, Lead: []string{"2m"}})
	if changes != 5 {
		t.Errorf("the hooks were called %d times, want 5", changes)
	}
	if _, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "x", Alert: true}); err == nil || changes != 5 {
		t.Errorf("a refused creation: %v, and %d calls", err, changes)
	}
	ids := func(rs []notes.Reminder) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Title)
		}
		return out
	}
	rs, err := e.s.ProjectReminders(ctx, e.p)
	if err != nil || !slices.Equal(ids(rs), []string{"late", "soon"}) {
		t.Errorf("the project's reminders are %v, %v", ids(rs), err)
	}
	rs, err = e.s.DueReminders(t.Context(), now)
	if err != nil || !slices.Equal(ids(rs), []string{"late", "platform", "soon"}) || rs[1].ProjectID != "" {
		t.Errorf("every scope's reminders are %+v, %v", rs, err)
	}
	for _, c := range []struct {
		r       notes.Reminder
		lead    time.Duration
		overdue bool
	}{{rs[0], 0, true}, {rs[1], 2 * time.Minute, false}, {rs[2], 7 * day, false}} {
		if lead, overdue, ok := c.r.Stage(now); !ok || lead != c.lead || overdue != c.overdue {
			t.Errorf("the stage of %s is %s, %v, %v", c.r.Title, lead, overdue, ok)
		}
	}
	viewer := e.w.User(t)
	if _, err := e.s.ProjectReminders(testworld.As(t.Context(), viewer), e.p); code(err) != "project_not_found" {
		t.Errorf("an outsider's reminders: %v", err)
	}
	// Done, archived and deleted, they're not reminders.
	if _, err := e.s.MarkDone(ctx, e.p, soon.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Archive(ctx, e.p, late.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Delete(admin, "", platform.ID); err != nil {
		t.Fatal(err)
	}
	if rs, err := e.s.DueReminders(t.Context(), now); err != nil || len(rs) != 0 || changes != 8 {
		t.Errorf("the reminders are %v, %v, after %d calls", ids(rs), err, changes)
	}
}
