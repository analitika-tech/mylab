package alerts

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/notes"
)

// The notes' dates (NOTE-02): an open note whose alert is on raises
// reminder_due once its first lead time has begun, a warning whose value is
// that lead time, in seconds. Each further lead time is a change of the
// alert, firing again with its new summary and value, which notifies those
// who chose it, and the date's passing another, critical, whose value is 0.
// The alert's subject is the date, so that a note done, archived or
// deleted, or whose date moved, resolves its alert, and a repeating note's
// next cycle raises a new one. A platform note's alert is of no project:
// only holders of alerts.read_all read it.
//
// The stage that an alert reached is its value and severity, which the
// database keeps: a master that restarts compares the stage now with them,
// and changes nothing, nor notifies anyone, of a stage that was raised
// before. The lead times aren't scaled by MYLAB_ALERTS_DURATION_SCALE.

// NotesChanged queues an evaluation of the notes' reminders, unless one is
// queued already: the notes call it once each change of a note commits, so
// that a note marked done resolves its alert at once, and the engine every
// interval. It never waits.
func (s *Service) NotesChanged() {
	if s.eng.remindersQueued.CompareAndSwap(false, true) {
		s.enqueue(s.evaluateReminders)
	}
}

// evaluateReminders compares the notes' reminders now with the reminder_due
// alerts: it fires an alert of each reminder that has none, changes one
// whose stage changed, and resolves those of the notes that aren't
// reminders any more.
func (s *Service) evaluateReminders(ctx context.Context) {
	// A change after this point queues the next evaluation, which reads it.
	s.eng.remindersQueued.Store(false)
	if s.Notes == nil {
		return
	}
	now := s.now().UTC()
	reminders, err := s.Notes.DueReminders(ctx, now)
	if err != nil {
		s.Log.Error("alerts: can't read the notes' reminders", "error", err.Error())
		return
	}
	var ts []transition
	seen := map[key]bool{}
	for _, r := range reminders {
		lead, overdue, ok := r.Stage(now)
		if !ok {
			continue
		}
		subject := r.DueAt.UTC().Format(time.RFC3339)
		k := key{r.ProjectID, RuleReminderDue, TargetNote, r.NoteID, subject}
		seen[k] = true
		severity, value, summary := reminderStage(r, lead, overdue)
		a, ok := s.eng.active[k]
		switch {
		case !ok:
			n := Alert{
				ID: ids.New(), ProjectID: r.ProjectID, Rule: RuleReminderDue, Severity: severity,
				Target: Target{Type: TargetNote, ID: r.NoteID, Name: r.Title}, State: Firing, Summary: summary,
				Value: &value, StartedAt: now, FiredAt: now, subject: subject,
			}
			ts = append(ts, transition{change: ChangeFiring, alert: n, created: true, at: now})
		case a.Value == nil || *a.Value != value || a.Severity != severity:
			n := *a
			n.Severity, n.Summary, n.Value = severity, summary, &value
			ts = append(ts, transition{change: ChangeFiring, alert: n, at: now})
		}
	}
	var ended []transition
	for k, a := range s.eng.active {
		if k.rule == RuleReminderDue && !seen[k] {
			ended = append(ended, s.ended(a, now))
		}
	}
	slices.SortFunc(ended, func(a, b transition) int { return strings.Compare(a.alert.ID, b.alert.ID) })
	s.commit(ctx, append(ts, ended...))
}

// reminderStage returns the severity, value and summary of a reminder's
// alert in the lead time lead, or once its date has passed.
func reminderStage(r notes.Reminder, lead time.Duration, overdue bool) (Severity, float64, string) {
	date := r.DueAt.UTC().Format("2006-01-02 15:04 UTC")
	if overdue {
		return Critical, 0, "Note " + r.Title + " was due on " + date
	}
	return Warning, lead.Seconds(), "Note " + r.Title + " is due within " + notes.FormatLead(lead) + ", on " + date
}
