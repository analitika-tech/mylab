package notes

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// A note's date (NOTE-02): when it's due, and, with its alert on, the lead
// times before it at which the alert reminder_due fires, and then changes,
// through the alerts (ALR-01); and how often it repeats. A date without its
// alert is only shown, and sorted by. Marking a repeating note done records
// its cycle, moves its date on by the repeat, counted from the date, and
// leaves it open.

// The limits of a note's date.
const (
	// MaxLeads is how many lead times a note's alert has at most.
	MaxLeads = 5
	// MaxLead is the longest lead time.
	MaxLead = 365 * day
	// MaxRepeatMonths and MaxRepeatDays bound a repeat: ten years.
	MaxRepeatMonths = 120
	MaxRepeatDays   = 3650
	// MaxCycles is how many of a note's latest cycles it shows.
	MaxCycles = 100
)

const day = 24 * time.Hour

// DefaultLeads are the lead times of an alert that names none: 30, 7 and 1
// days.
var DefaultLeads = []time.Duration{30 * day, 7 * day, day}

// The forms of a lead time, such as 30d, 12h or 90m, and of a repeat, such
// as 12mo or 90d.
var (
	leadForm   = regexp.MustCompile(`^([1-9][0-9]{0,5})(d|h|m)$`)
	repeatForm = regexp.MustCompile(`^([1-9][0-9]{0,3})(mo|d)$`)
)

// ParseLead returns the lead time of a text such as 30d, 12h or 90m: days,
// hours or minutes, from a minute up to MaxLead.
func ParseLead(s string) (time.Duration, error) {
	m := leadForm.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("isn't a number of days, hours or minutes, such as 30d, 12h or 90m")
	}
	n, _ := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"d": day, "h": time.Hour, "m": time.Minute}[m[2]]
	d := time.Duration(n) * unit
	if d > MaxLead {
		return 0, fmt.Errorf("is longer than %s", FormatLead(MaxLead))
	}
	return d, nil
}

// FormatLead returns a lead time as ParseLead parses it: in days when it's
// whole days, else in hours or minutes.
func FormatLead(d time.Duration) string {
	switch {
	case d%day == 0:
		return strconv.FormatInt(int64(d/day), 10) + "d"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	}
	return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
}

// FormatLeads returns the lead times as FormatLead does each.
func FormatLeads(leads []time.Duration) []string {
	out := make([]string, len(leads))
	for i, l := range leads {
		out[i] = FormatLead(l)
	}
	return out
}

// Repeat is how often a note's date repeats: a number of months, or of
// days. Its zero value never repeats.
type Repeat struct {
	Months, Days int
}

// IsZero reports whether the repeat is never.
func (r Repeat) IsZero() bool { return r == Repeat{} }

// String returns the repeat as ParseRepeat parses it, such as 12mo or 90d,
// or "" for never.
func (r Repeat) String() string {
	switch {
	case r.Months > 0:
		return strconv.Itoa(r.Months) + "mo"
	case r.Days > 0:
		return strconv.Itoa(r.Days) + "d"
	}
	return ""
}

// ParseRepeat returns the repeat of a text such as 12mo or 90d: months, of
// the calendar, or days, up to ten years. A month is mo, never m, which
// lead times take for minutes.
func ParseRepeat(s string) (Repeat, error) {
	m := repeatForm.FindStringSubmatch(s)
	if m == nil {
		return Repeat{}, fmt.Errorf("isn't a number of months or days, such as 12mo or 90d")
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] == "mo" {
		if n > MaxRepeatMonths {
			return Repeat{}, fmt.Errorf("is longer than %d months", MaxRepeatMonths)
		}
		return Repeat{Months: n}, nil
	}
	if n > MaxRepeatDays {
		return Repeat{}, fmt.Errorf("is longer than %d days", MaxRepeatDays)
	}
	return Repeat{Days: n}, nil
}

// add returns the time t moved on by the repeat once, in UTC. A month
// that's shorter than the day of t ends at its last day, as 31 January
// moves to 28 or 29 February.
func (r Repeat) add(t time.Time) time.Time {
	t = t.UTC()
	if r.Days > 0 {
		return t.AddDate(0, 0, r.Days)
	}
	y, mo, d := t.Date()
	first := time.Date(y, mo+time.Month(r.Months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(d, last)-1)
}

// next returns the date that follows due once a cycle is done at the time
// now: due moved on by the repeat, as many times as it takes to come after
// now, so that the schedule doesn't drift, and a cycle done late isn't
// overdue at once. It returns false past the year 9999.
func (r Repeat) next(due, now time.Time) (time.Time, bool) {
	next := r.add(due)
	for !next.After(now) {
		if next.Year() > 9999 {
			return time.Time{}, false
		}
		next = r.add(next)
	}
	return next, next.Year() <= 9999
}

// Cycle is one time that a note was marked done, with the date that it had
// then.
type Cycle struct {
	// DueAt is the note's date then, or zero for none.
	DueAt   time.Time
	DoneAt  time.Time
	DoneBy  string
	Comment string
}

// date is a note's date, as checkDate returns it.
type date struct {
	dueAt  time.Time
	alert  bool
	leads  []time.Duration
	repeat Repeat
}

// checkDate checks a note's date, alert, lead times and repeat, as they'll
// be: an alert or a repeat needs a date, lead times need the alert, and an
// alert without them has DefaultLeads.
func checkDate(dueAt time.Time, alert bool, lead []string, repeat string) (date, error) {
	var errs []error
	d := date{dueAt: dueAt.UTC(), alert: alert}
	if !dueAt.IsZero() && (dueAt.Year() < 1970 || dueAt.Year() > 9999) {
		errs = append(errs, invalid("the date is invalid", "body.due_at", "isn't between the years 1970 and 9999"))
	}
	if alert && dueAt.IsZero() {
		errs = append(errs, invalid("the alert is invalid", "body.alert", "needs due_at: a note without a date has no alert"))
	}
	switch {
	case !alert && len(lead) > 0:
		errs = append(errs, invalid("the lead times are invalid", "body.lead", "need alert: they're when its alert fires"))
	case len(lead) > MaxLeads:
		errs = append(errs, invalid("the lead times are invalid", "body.lead", fmt.Sprintf("are more than %d", MaxLeads)))
	case alert && len(lead) == 0:
		d.leads = slices.Clone(DefaultLeads)
	case alert:
		for i, l := range lead {
			v, err := ParseLead(l)
			if err != nil {
				errs = append(errs, invalid("the lead times are invalid", fmt.Sprintf("body.lead[%d]", i), err.Error()))
				continue
			}
			if !slices.Contains(d.leads, v) {
				d.leads = append(d.leads, v)
			}
		}
		// The longest first.
		slices.SortFunc(d.leads, func(a, b time.Duration) int { return cmp.Compare(b, a) })
	}
	if repeat != "" {
		r, err := ParseRepeat(repeat)
		switch {
		case err != nil:
			errs = append(errs, invalid("the repeat is invalid", "body.repeat", err.Error()))
		case dueAt.IsZero():
			errs = append(errs, invalid("the repeat is invalid", "body.repeat", "needs due_at: it repeats a date"))
		default:
			d.repeat = r
		}
	}
	return d, apperr.JoinValidation(errs...)
}

// encodeLeads returns the lead times as the table stores them: a JSON array
// of seconds.
func encodeLeads(leads []time.Duration) (string, error) {
	secs := make([]int64, len(leads))
	for i, l := range leads {
		secs[i] = int64(l / time.Second)
	}
	b, err := json.Marshal(secs)
	return string(b), err
}

// decodeLeads returns the lead times that the table stores.
func decodeLeads(s string) ([]time.Duration, error) {
	var secs []int64
	if err := json.Unmarshal([]byte(s), &secs); err != nil {
		return nil, err
	}
	out := make([]time.Duration, len(secs))
	for i, v := range secs {
		out[i] = time.Duration(v) * time.Second
	}
	return out, nil
}

// row returns the date's columns.
func (d date) row() (dueAt *int64, alert int64, leads string, repeat *string, err error) {
	if !d.dueAt.IsZero() {
		dueAt = new(store.TimeToDB(d.dueAt))
	}
	if d.alert {
		alert = 1
	}
	leads, err = encodeLeads(d.leads)
	return dueAt, alert, leads, nullableString(d.repeat.String()), err
}

// details returns the date as audit details: its fields that are set.
func (d date) details() map[string]any {
	out := map[string]any{}
	if !d.dueAt.IsZero() {
		out["due_at"] = d.dueAt.Format(time.RFC3339)
	}
	if d.alert {
		out["alert"], out["lead"] = true, FormatLeads(d.leads)
	}
	if !d.repeat.IsZero() {
		out["repeat"] = d.repeat.String()
	}
	return out
}

// dateOf returns a note's date.
func dateOf(n Note) date {
	return date{dueAt: n.DueAt, alert: n.Alert, leads: n.Leads, repeat: n.Repeat}
}

// Reminder is an open note whose alert is on, and whose first lead time has
// begun: the alerts raise reminder_due of it, and its project's inventory
// lists it as needing attention.
type Reminder struct {
	NoteID string
	// ProjectID is the note's project, or "" for a platform note.
	ProjectID string
	Title     string
	DueAt     time.Time
	// Leads are its lead times, the longest first.
	Leads []time.Duration
}

// Stage returns the lead time that the reminder is in at the time at: the
// shortest of its lead times that has begun, or 0 with overdue once its date
// has come. ok is false before its first lead time.
func (r Reminder) Stage(at time.Time) (lead time.Duration, overdue, ok bool) {
	if !at.Before(r.DueAt) {
		return 0, true, true
	}
	left := r.DueAt.Sub(at)
	for _, l := range r.Leads {
		if left <= l {
			lead, ok = l, true
		}
	}
	return lead, false, ok
}

// DueReminders returns the reminders of every scope at the time at, the
// platform's too, which the alerts' engine evaluates: internal access, which
// checks no permission.
func (s *Service) DueReminders(ctx context.Context, at time.Time) ([]Reminder, error) {
	return s.reminders(ctx, nil, at)
}

// ProjectReminders returns the project's reminders now, which its inventory
// lists. The caller needs notes.read in the project.
func (s *Service) ProjectReminders(ctx context.Context, projectID string) ([]Reminder, error) {
	if _, err := s.check(ctx, projectID, false); err != nil {
		return nil, err
	}
	return s.reminders(ctx, projectID, s.now())
}

// reminders returns the reminders at the time at, of the project, or of
// every scope for nil.
func (s *Service) reminders(ctx context.Context, projectID any, at time.Time) ([]Reminder, error) {
	rows, err := s.db.Read().DueNotes(ctx, queries.DueNotesParams{Now: new(store.TimeToDB(at)), ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("notes: the reminders: %w", err)
	}
	out := make([]Reminder, 0, len(rows))
	for _, row := range rows {
		leads, err := decodeLeads(row.Leads)
		if err != nil {
			return nil, fmt.Errorf("notes: the lead times of the note %s: %w", row.ID, err)
		}
		r := Reminder{NoteID: row.ID, ProjectID: deref(row.ProjectID), Title: row.Title, DueAt: store.TimeFromDB(row.DueAt),
			Leads: leads}
		if _, _, ok := r.Stage(at); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// AddChangeHook adds a function that's called each time that a change of a
// note commits: its creation, a change, a done, an archiving, a reopening
// or a deletion, any of which may change the reminders, so that the alerts'
// engine evaluates them again at once. It must not wait. Hooks are added
// before the master serves.
func (s *Service) AddChangeHook(f func()) {
	s.hooks = append(s.hooks, f)
}

// changed calls the change hooks once the write transaction that ctx is in
// commits.
func (s *Service) changed(ctx context.Context) error {
	if len(s.hooks) == 0 {
		return nil
	}
	return store.AfterCommit(ctx, func() {
		for _, f := range s.hooks {
			f()
		}
	})
}

// cycles returns the note's latest MaxCycles cycles, the newest first.
func cycles(ctx context.Context, q *queries.Queries, noteID string) ([]Cycle, error) {
	rows, err := q.NoteCycles(ctx, queries.NoteCyclesParams{NoteID: noteID, RowLimit: MaxCycles})
	if err != nil {
		return nil, fmt.Errorf("notes: the cycles of the note %s: %w", noteID, err)
	}
	out := make([]Cycle, len(rows))
	for i, row := range rows {
		out[i] = Cycle{DueAt: store.NullTimeFromDB(row.DueAt), DoneAt: store.TimeFromDB(row.DoneAt), DoneBy: row.DoneBy,
			Comment: row.Comment}
	}
	return out, nil
}

// updatedDate returns the note's date as the update u leaves it. Removing
// the date removes its alert and its repeat, and removing the alert its
// lead times.
func updatedDate(cur Note, u Update) (date, error) {
	dueAt, alert, lead, repeat := cur.DueAt, cur.Alert, FormatLeads(cur.Leads), cur.Repeat.String()
	if u.DueAt != nil {
		if dueAt = *u.DueAt; dueAt.IsZero() {
			alert, lead, repeat = false, nil, ""
		}
	}
	if u.Alert != nil {
		if alert = *u.Alert; !alert {
			lead = nil
		}
	}
	if u.Lead != nil {
		lead = *u.Lead
	}
	if u.Repeat != nil {
		repeat = *u.Repeat
	}
	return checkDate(dueAt, alert, lead, repeat)
}
