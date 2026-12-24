package web

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A note's date (NOTE-02, UI-41): when it's due, whether it raises its
// alert, reminder_due, at its lead times before the date, and how often the
// date repeats; and how the pages show them.

// leadForm is a lead time, as the API writes it: a number of days, hours
// or minutes.
var leadForm = regexp.MustCompile(`^([0-9]+)(d|h|m)$`)

// leadDuration returns the duration of a lead time, such as 7d, or false
// for one that isn't one.
func leadDuration(lead string) (time.Duration, bool) {
	m := leadForm.FindStringSubmatch(lead)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	unit := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute}[m[2]]
	return time.Duration(n) * unit, true
}

// firstLead returns the note's longest lead time, when its alert fires
// first, or 0 without the alert.
func (n apiNote) firstLead() time.Duration {
	if !n.Alert {
		return 0
	}
	var longest time.Duration
	for _, l := range n.Lead {
		if d, ok := leadDuration(l); ok && d > longest {
			longest = d
		}
	}
	return longest
}

// dueStatus returns how an open note's date stands at now: Overdue once it
// has passed, Due soon from the alert's first lead time on, and ok false
// otherwise, for a note without a date, or one that isn't open.
func (n apiNote) dueStatus(now time.Time) (status, string, bool) {
	if n.DueAt == nil || n.State != noteOpen {
		return status{}, "", false
	}
	switch {
	case !now.Before(*n.DueAt):
		return statusFailed, "Overdue", true
	case n.firstLead() > 0 && n.DueAt.Sub(now) <= n.firstLead():
		return statusWarning, "Due soon", true
	}
	return status{}, "", false
}

// linkedDueStatus is dueStatus for a note that a resource's get shows,
// which knows only its date: Overdue, once it has passed, for an open one.
func linkedDueStatus(n apiLinkedNote, now time.Time) (status, string, bool) {
	if n.DueAt == nil || n.State != noteOpen || now.Before(*n.DueAt) {
		return status{}, "", false
	}
	return statusFailed, "Overdue", true
}

// repeatText says how often a date repeats, such as "every 12 months", or
// "" for never.
func repeatText(repeat *string) string {
	r := str(repeat)
	if r == "" {
		return ""
	}
	var n, unit string
	switch {
	case strings.HasSuffix(r, "mo"):
		n, unit = strings.TrimSuffix(r, "mo"), "month"
	case strings.HasSuffix(r, "d"):
		n, unit = strings.TrimSuffix(r, "d"), "day"
	default:
		return "every " + r
	}
	if n == "1" {
		return "every " + unit
	}
	return "every " + n + " " + unit + "s"
}

// leadText says the alert's lead times, such as "30d, 7d and 1d".
func leadText(lead []string) string {
	switch len(lead) {
	case 0:
		return ""
	case 1:
		return lead[0]
	}
	return strings.Join(lead[:len(lead)-1], ", ") + " and " + lead[len(lead)-1]
}

// dueFieldValue returns a date as the editor's field shows it, in UTC: to
// the minute, or to the second when it has seconds.
func dueFieldValue(t *time.Time) string {
	if t == nil {
		return ""
	}
	u := t.UTC()
	if u.Second() != 0 {
		return u.Format("2006-01-02 15:04:05")
	}
	return u.Format("2006-01-02 15:04")
}

// leadsOf returns the lead times of a field, separated by commas or
// spaces.
func leadsOf(text string) []string {
	out := []string{}
	for _, l := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		out = append(out, strings.TrimSpace(l))
	}
	return out
}
