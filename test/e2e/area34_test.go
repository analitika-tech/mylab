//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// datesLabel is the label of area 34's notes, which a rerun deletes first.
const datesLabel = "e2e-dates"

// areaNoteDates: a note's date, and the alert reminder_due that it raises
// ahead of time (NOTE-02), with lead times in minutes, which
// MYLAB_ALERTS_DURATION_SCALE doesn't scale, so that it runs in the suite's
// time. e2e's operator writes the project's notes, and is told of their
// alerts by email; the admin writes a platform note, whose alert only
// admins see. The master restarts during a lead time, and sends no email
// twice.
func areaNoteDates(t *testing.T, s *suite) {
	admin, maintainer, operator := s.user(t, "admin"), s.user(t, "maintainer"), s.user(t, "operator")
	// A rerun starts from none of the area's notes, rules or emails.
	for _, args := range [][]string{{"note", "list"}, {"note", "list", "--platform"}} {
		u := operator
		if slices.Contains(args, "--platform") {
			u = admin
		}
		for _, n := range s.labObj(t, u, append(args, "--label", datesLabel, "--state", "all")...).items() {
			s.lab(t, u, append([]string{"note", "delete", n.str("id")}, args[2:]...)...)
		}
	}
	q := url.Values{"query": {fmt.Sprintf("to:%q subject:%q", operator.Email, "[myLab]")}}
	s.mailpit(t, http.MethodDelete, "/search?"+q.Encode(), nil)
	for _, r := range s.labObj(t, operator, "alert", "notify", "list").items() {
		s.lab(t, operator, "alert", "notify", "delete", r.str("id"))
	}
	rule := s.labObj(t, operator, "alert", "notify", "create", "--email", "--rule", "reminder_due", "--on", "fired,resolved")

	// 1. A note due in 3 minutes, with lead times of 2 and 1 minutes; one
	// with a date and no alert; and one due in 30 days, with lead times of
	// 7 and 1 days.
	due := time.Now().UTC().Add(3 * time.Minute).Truncate(time.Second)
	n := s.labObj(t, operator, "note", "create", "--title", "E2E reminder", "--label", datesLabel,
		"--due", due.Format(time.RFC3339), "--alert", "--lead", "2m,1m")
	id := n.str("id")
	mustEqual(t, "the note's date", n.str("due_at"), due.Format(time.RFC3339))
	mustEqual(t, "the note's lead times", strings.Join(n.strs("lead"), ","), "2m,1m")
	mustEqual(t, "the note's alert", n.str("alert"), "true")
	dated := s.labObj(t, operator, "note", "create", "--title", "E2E dated", "--label", datesLabel,
		"--due", due.Add(-90*time.Second).Format(time.RFC3339)).str("id")
	far := s.labObj(t, operator, "note", "create", "--title", "E2E far", "--label", datesLabel,
		"--due", due.Add(30*24*time.Hour).Format(time.RFC3339), "--alert", "--lead", "7d,1d").str("id")
	reminders := func(u *user, noteID string, args ...string) []obj {
		t.Helper()
		return s.labObj(t, u, append([]string{"alert", "list", "--rule", "reminder_due", "--target-id", noteID}, args...)...).items()
	}
	if got := reminders(operator, id); len(got) != 0 {
		t.Fatalf("before its lead time, the note's alerts are %v", got)
	}
	sorted := s.labObj(t, operator, "note", "list", "--label", datesLabel, "--sort", "due").items()
	// In the list's order: names sorts.
	var byDate []string
	for _, it := range sorted {
		byDate = append(byDate, it.str("title"))
	}
	mustEqual(t, "the notes by their dates", strings.Join(byDate, ", "), "E2E dated, E2E reminder, E2E far")
	soon := s.labObj(t, operator, "note", "list", "--label", datesLabel, "--due-before", due.Add(time.Hour).Format(time.RFC3339)).items()
	mustEqual(t, "the notes due within the hour", len(soon), 2)

	// A platform note, in its lead time at once: only the admin sees its
	// alert, of no project; deleting the note resolves it.
	pn := s.labObj(t, admin, "note", "create", "--platform", "--title", "E2E platform reminder", "--label", datesLabel,
		"--due", due.Add(10*time.Minute).Format(time.RFC3339), "--alert", "--lead", "1h").str("id")
	pa := s.waitAlert(t, admin, 30*time.Second, "the platform note's reminder_due", func(o obj) bool {
		return o.str("target.id") == pn && o.str("state") == "firing"
	}, "--platform", "--rule", "reminder_due")
	mustEqual(t, "the platform alert's project", pa.str("project_id"), "")
	mustEqual(t, "the platform alert's severity", pa.str("severity"), "warning")
	if got := reminders(maintainer, pn); len(got) != 0 {
		t.Errorf("the maintainer sees the platform note's alert: %v", got)
	}
	s.labRefused(t, maintainer, "alert_not_found", "alert", "get", pa.str("id"))
	s.lab(t, admin, "note", "delete", "--platform", pn)
	s.waitState(t, admin, pa.str("id"), "resolved", 30*time.Second)

	// After a minute, reminder_due fires, as a warning.
	warning := s.waitAlert(t, operator, 2*time.Minute, "reminder_due of E2E reminder firing", func(o obj) bool {
		return o.str("state") == "firing"
	}, "--rule", "reminder_due", "--target-id", id)
	alertID := warning.str("id")
	mustEqual(t, "the alert's severity", warning.str("severity"), "warning")
	mustEqual(t, "the alert's target", warning.str("target.type")+" "+warning.str("target.name"), "note E2E reminder")
	mustEqual(t, "the alert's value, the lead time in seconds", warning.str("value"), "120")
	if fired, err := time.Parse(time.RFC3339, warning.str("fired_at")); err != nil || fired.Before(due.Add(-2*time.Minute)) {
		t.Errorf("the alert fired at %s, before its first lead time, %s", warning.str("fired_at"), due.Add(-2*time.Minute))
	}
	mustContain(t, "the alert's summary", warning.str("summary"), "E2E reminder", due.Format("2006-01-02 15:04 UTC"))
	s.waitMails(t, operator.Email, "[myLab] Firing: "+warning.str("summary"), 1)

	// 4. The inventory lists the alerting note in its lead time alone.
	var listed []string
	for _, it := range toObjs(s.labObj(t, operator, "inventory").get("attention.items")) {
		if it.str("code") == "reminder_due" {
			listed = append(listed, it.str("resource.id"))
		}
	}
	if !slices.Equal(listed, []string{id}) {
		t.Errorf("the inventory's reminder_due items are about %v, want %s alone", listed, id)
	}

	// 5. The master restarts within the lead time: once it's back, the
	// alert goes on, and changes at the next lead time, and at the date.
	s.composeOK(t, "restart", "master")
	s.waitMaster(t)
	s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	critical := s.waitAlert(t, operator, 4*time.Minute, "reminder_due of E2E reminder critical", func(o obj) bool {
		return o.str("severity") == "critical"
	}, "--rule", "reminder_due", "--target-id", id, "--state", "firing")
	mustEqual(t, "the critical alert", critical.str("id"), alertID)
	mustEqual(t, "the overdue alert's value", critical.str("value"), "0")

	// 4. The notes without an alert, or before their lead time, raised
	// nothing.
	for _, other := range []string{dated, far} {
		if got := reminders(operator, other); len(got) != 0 {
			t.Errorf("the note %s raised %v", other, got)
		}
	}

	// 2. Done resolves the alert.
	s.labObj(t, operator, "note", "done", id, "--comment", "ok")
	resolved := s.waitState(t, operator, alertID, "resolved", 30*time.Second)

	// Each change, one email: the restart sent none again.
	var firings []string
	for _, h := range toObjs(resolved.get("history")) {
		if h.str("state") == "firing" {
			firings = append(firings, h.str("summary"))
		}
	}
	// A restart that took longer than a minute missed the second lead
	// time, which the alert then skipped.
	if len(firings) < 2 || len(firings) > 3 || !strings.Contains(firings[0], "within 2m") ||
		!strings.Contains(firings[len(firings)-1], "was due") || len(firings) == 3 && !strings.Contains(firings[1], "within 1m") {
		t.Fatalf("the alert's firings are %v, want one at each lead time, and at the date", firings)
	}
	if len(firings) == 2 {
		t.Logf("the restart outlasted the lead time of 1m: the firings are %v", firings)
	}
	resolvedSubject := "[myLab] Resolved: " + firings[len(firings)-1]
	s.waitMails(t, operator.Email, resolvedSubject, 1)
	quiet()
	for _, summary := range firings {
		mustEqual(t, "the emails of the firing "+summary, len(s.mails(t, operator.Email, "[myLab] Firing: "+summary)), 1)
	}
	mustEqual(t, "the emails of the resolution", len(s.mails(t, operator.Email, resolvedSubject)), 1)

	// 3. A note that repeats every 12 months: done moves its date by 12
	// months, counted from the date, keeps the cycle's comment, and stays
	// open.
	d := time.Now().UTC().AddDate(0, 1, 0)
	first := time.Date(d.Year(), d.Month(), 15, 17, 59, 0, 0, time.UTC)
	rotation := s.labObj(t, operator, "note", "create", "--title", "E2E rotation", "--label", datesLabel,
		"--due", first.Format(time.RFC3339), "--repeat", "12mo").str("id")
	s.labObj(t, operator, "note", "done", rotation, "--comment", "ok")
	got := s.labObj(t, operator, "note", "get", rotation)
	mustEqual(t, "the repeating note's date", got.str("due_at"), first.AddDate(1, 0, 0).Format(time.RFC3339))
	mustEqual(t, "the repeating note's state", got.str("state"), "open")
	cycles := toObjs(got.get("cycles"))
	if len(cycles) != 1 || cycles[0].str("comment") != "ok" || cycles[0].str("due_at") != first.Format(time.RFC3339) {
		t.Errorf("the repeating note's cycles are %v", got.get("cycles"))
	}
	mustContain(t, "note get's table", s.lab(t, operator, "note", "get", rotation), "Repeat:", "12mo", "Cycles:")

	// Clean up.
	for _, noteID := range []string{id, dated, far, rotation} {
		mustEqual(t, "note delete", s.lab(t, operator, "note", "delete", noteID), "Note deleted.\n")
	}
	s.lab(t, operator, "alert", "notify", "delete", rule.str("id"))
}
