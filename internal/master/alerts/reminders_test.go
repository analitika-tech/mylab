package alerts_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

// reminderList is a fake of the notes' reminders: those whose first lead
// time has begun, as the notes return them.
type reminderList struct {
	mu   sync.Mutex
	list []notes.Reminder
}

func (f *reminderList) DueReminders(_ context.Context, at time.Time) ([]notes.Reminder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []notes.Reminder
	for _, r := range f.list {
		if _, _, ok := r.Stage(at); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *reminderList) set(rs ...notes.Reminder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = rs
}

// evaluate has the engine evaluate the reminders, as a change of a note
// does.
func (e *env) evaluate() {
	e.s.NotesChanged()
	e.s.Drain(e.ctx)
}

// A note due in 30 days, with lead times of 7 and 1 days, raises nothing
// until 7 days before; then reminder_due fires as a warning, changes at 1
// day, and turns critical once the date has passed. A restart changes
// nothing that was raised, and the note's done resolves it (NOTE-02).
func TestReminderDue(t *testing.T) {
	e := newEnv(t, 0.1)
	f := &reminderList{}
	e.s.Notes = f
	due := e.now.Add(30 * 24 * time.Hour)
	r := notes.Reminder{NoteID: "n1", ProjectID: "p1", Title: "Rotate the token", DueAt: due,
		Leads: []time.Duration{7 * 24 * time.Hour, 24 * time.Hour}}
	f.set(r)
	e.evaluate()
	check(t, "30 days before", e.rec.take())
	e.advance(23*24*time.Hour - time.Minute)
	e.evaluate()
	check(t, "a minute before the lead time", e.rec.take())
	e.advance(time.Minute)
	e.evaluate()
	check(t, "7 days before", e.rec.take(), "firing reminder_due note:n1 firing warning")
	admin := e.w.User(t, rbac.AdminRole)
	list, err := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleReminderDue}, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("the reminder_due alerts are %+v, %v", list, err)
	}
	a := list[0]
	if a.Summary != "Note Rotate the token is due within 7d, on 2027-01-14 09:00 UTC" || a.Value == nil || *a.Value != 604800 ||
		a.Target != (alerts.Target{Type: alerts.TargetNote, ID: "n1", Name: "Rotate the token"}) || a.ProjectID != "p1" {
		t.Errorf("the alert is %+v", a)
	}
	e.advance(time.Hour)
	e.evaluate()
	check(t, "within the same lead time", e.rec.take())

	// The master restarts within the lead time: nothing fires again.
	e.s = e.service(t, 0.1)
	e.s.Notes = f
	e.evaluate()
	check(t, "after a restart", e.rec.take())
	e.advance(6*24*time.Hour - time.Hour)
	e.evaluate()
	check(t, "1 day before", e.rec.take(), "firing reminder_due note:n1 firing warning")
	e.advance(24 * time.Hour)
	e.evaluate()
	check(t, "the date", e.rec.take(), "firing reminder_due note:n1 firing critical")
	e.s = e.service(t, 0.1)
	e.s.Notes = f
	e.advance(time.Hour)
	e.evaluate()
	check(t, "overdue, after a restart", e.rec.take())
	d, err := e.s.Get(testworld.As(e.ctx, admin), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var history []string
	for _, h := range d.History {
		history = append(history, string(h.State)+" "+string(h.Severity)+" "+h.Summary)
	}
	check(t, "the history", history, "firing warning Note Rotate the token is due within 7d, on 2027-01-14 09:00 UTC",
		"firing warning Note Rotate the token is due within 1d, on 2027-01-14 09:00 UTC",
		"firing critical Note Rotate the token was due on 2027-01-14 09:00 UTC")

	// Done: the note isn't a reminder any more.
	f.set()
	e.evaluate()
	check(t, "done", e.rec.take(), "resolved reminder_due note:n1 resolved critical")
}

// A date that moves within the lead time resolves the alert of the old
// date and raises one of the new; out of it, resolves it. A note created
// past its date fires critical at once.
func TestReminderMoved(t *testing.T) {
	e := newEnv(t, 1)
	f := &reminderList{}
	e.s.Notes = f
	r := notes.Reminder{NoteID: "n1", ProjectID: "p1", Title: "t", DueAt: e.now.Add(time.Hour),
		Leads: []time.Duration{2 * time.Hour}}
	f.set(r)
	e.evaluate()
	check(t, "in the lead time", e.rec.take(), "firing reminder_due note:n1 firing warning")
	r.DueAt = e.now.Add(90 * time.Minute)
	f.set(r)
	e.evaluate()
	check(t, "moved within it", e.rec.take(), "firing reminder_due note:n1 firing warning",
		"resolved reminder_due note:n1 resolved warning")
	r.DueAt = e.now.Add(3 * time.Hour)
	f.set(r)
	e.evaluate()
	check(t, "moved out of it", e.rec.take(), "resolved reminder_due note:n1 resolved warning")
	f.set(notes.Reminder{NoteID: "n2", ProjectID: "p1", Title: "late", DueAt: e.now.Add(-time.Minute),
		Leads: []time.Duration{time.Hour}})
	e.evaluate()
	check(t, "past its date", e.rec.take(), "firing reminder_due note:n2 firing critical")
}

// A platform note's alert is of no project: only holders of
// alerts.read_all see it, and are notified of it, on the platform; a
// project's member isn't, and no watch resolves it as a deleted project's.
func TestReminderPlatform(t *testing.T) {
	e := newNotifyEnv(t)
	f := &reminderList{}
	e.s.Notes = f
	admin := e.w.User(t, rbac.AdminRole)
	e.rule(t, admin, email)
	e.rule(t, e.a, email)
	f.set(notes.Reminder{NoteID: "n1", Title: "Renew the domain", DueAt: e.now.Add(time.Hour),
		Leads: []time.Duration{24 * time.Hour}})
	e.evaluate()
	check(t, "the platform's reminder", e.rec.take(), "firing reminder_due note:n1 firing warning")
	list, err := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10)
	if err != nil || len(list) != 1 || list[0].ProjectID != "" {
		t.Fatalf("the admin's alerts are %+v, %v", list, err)
	}
	if got, err := e.s.List(testworld.As(e.ctx, e.a), alerts.Filter{}, "", 10); err != nil || len(got) != 0 {
		t.Errorf("the viewer's alerts are %+v, %v", got, err)
	}
	if _, err := e.s.Get(testworld.As(e.ctx, e.a), list[0].ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("the viewer's get of the platform's alert: %v, want a 404", err)
	}
	for _, c := range []struct {
		id   string
		want bool
	}{{admin.ID, true}, {e.a.ID, false}} {
		if got, err := e.s.Readable(e.ctx, c.id, ""); err != nil || got != c.want {
			t.Errorf("Readable(%s, \"\") = %v, %v, want %v", c.id, got, err, c.want)
		}
	}
	msgs := e.mails(t)
	check(t, "the emails", subjects(msgs),
		admin.Email+" [mylab] Firing: Note Renew the domain is due within 1d, on 2026-12-15 10:00 UTC")
	if !strings.Contains(msgs[0].Text, "Firing, warning, on the platform:") {
		t.Errorf("the email is %+v", msgs[0])
	}
	// The watches, which list no project, leave it as it is.
	e.s.Projects = projectList{}
	e.s.Inventory = watcher{}
	e.s.WatchAll(e.ctx)
	if got := e.rec.take(); slices.Contains(got, "resolved reminder_due note:n1 resolved warning") {
		t.Errorf("a watch resolved the platform's alert: %v", got)
	}
}
