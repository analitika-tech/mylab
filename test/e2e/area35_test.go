//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// timelineActions returns the actions of a note's timeline, newest first.
func timelineActions(timeline obj) []string {
	var out []string
	for _, ev := range timeline.items() {
		out = append(out, ev.str("action"))
	}
	return out
}

// areaNoteTimeline: the notes on each resource's get, and a note's
// timeline, which reads the audit log's events about its references
// (NOTE-03). e2e's operator writes the note, its maintainer changes the
// variable, and its viewer, without audit.read, sees the note's own events
// alone.
func areaNoteTimeline(t *testing.T, s *suite) {
	admin, maintainer := s.user(t, "admin"), s.user(t, "maintainer")
	operator, viewer := s.user(t, "operator"), s.user(t, "viewer")
	const name = "E2E_TIMELINE_TOKEN"

	// 1. A variable, and a note that references it: the variable's get
	// lists the note.
	s.run(t, call{user: maintainer, args: []string{"variable", "create", name, "--value-file", "-"},
		stdin: []byte("first\n")})
	n := s.labObj(t, operator, "note", "create", "--title", "Rotate the timeline's token", "--ref", "variable:"+name)
	id := n.str("id")
	v := s.labObj(t, viewer, "variable", "get", name)
	notes := toObjs(v.get("notes"))
	if len(notes) != 1 || notes[0].str("id") != id || notes[0].str("state") != "open" || notes[0].get("due_at") != nil {
		t.Fatalf("variable get's notes are %v, want the note %s", v.get("notes"), id)
	}
	mustContain(t, "variable get's table", s.lab(t, viewer, "variable", "get", name), "Notes:", "Rotate the timeline's token")
	if notes := toObjs(s.labObj(t, viewer, "variable", "get", "E2E_PLAIN").get("notes")); len(notes) != 0 {
		t.Errorf("another variable's notes are %v", notes)
	}

	// 2. The maintainer changes the variable: the note's timeline has it,
	// with who did it, and the note's own creation.
	s.run(t, call{user: maintainer, args: []string{"variable", "update", name, "--value-file", "-"}, stdin: []byte("second\n")})
	timeline := s.labObj(t, maintainer, "note", "timeline", id)
	updated := find(timeline.items(), "action", "variable.updated")
	if updated == nil {
		t.Fatalf("the maintainer's timeline is %v, without variable.updated", timelineActions(timeline))
	}
	mustEqual(t, "the change's actor", updated.str("actor.email"), userEmails["maintainer"])
	mustEqual(t, "the change's target", updated.str("target.name"), name)
	if updated.str("occurred_at") == "" {
		t.Error("the change has no time")
	}
	mustEqual(t, "the timeline, newest first", strings.Join(timelineActions(timeline), " "),
		"variable.updated note.created variable.created")
	mustContain(t, "note timeline's table", s.lab(t, maintainer, "note", "timeline", id), "variable.updated",
		userEmails["maintainer"], name)
	if got := s.labObj(t, viewer, "note", "get", id); got.get("suggest_done") != false || got.get("suggest_archive") != false {
		t.Errorf("the undated note suggests done %v, archive %v", got.get("suggest_done"), got.get("suggest_archive"))
	}

	// A note in its lead time from its creation: step 2's change, from
	// before the note existed, doesn't suggest marking it done (#197).
	inLead := s.labObj(t, operator, "note", "create", "--title", "Rotate it, overdue soon", "--ref", "variable:"+name,
		"--due", time.Now().UTC().Add(24*time.Hour).Format(time.RFC3339), "--alert", "--lead", "2d")
	mustEqual(t, "the suggestion of a note created in its lead time", inLead.get("suggest_done"), any(false))
	mustEqual(t, "its suggestion on get", s.labObj(t, viewer, "note", "get", inLead.str("id")).get("suggest_done"),
		any(false))

	// 3. A note that's due, in its lead time (NOTE-02's --due, --alert and
	// --lead): changing the variable suggests marking it done, and it stays
	// open. Its first lead time begins a few seconds after its creation,
	// after step 2's change, which doesn't count.
	due := time.Now().UTC().Add(2*time.Minute + 5*time.Second).Truncate(time.Second)
	dated := s.labObj(t, operator, "note", "create", "--title", "Rotate it by the due date", "--ref", "variable:"+name,
		"--due", due.Format(time.RFC3339), "--alert", "--lead", "2m,1m")
	mustEqual(t, "the dated note's suggestion before its lead time", dated.get("suggest_done"), any(false))
	time.Sleep(time.Until(due.Add(-2*time.Minute)) + time.Second)
	dated = s.labObj(t, viewer, "note", "get", dated.str("id"))
	mustEqual(t, "the dated note's suggestion in its lead time, before the change", dated.get("suggest_done"), any(false))
	s.run(t, call{user: maintainer, args: []string{"variable", "update", name, "--value-file", "-"}, stdin: []byte("third\n")})
	dated = s.labObj(t, viewer, "note", "get", dated.str("id"))
	mustEqual(t, "the dated note's suggestion after the change", dated.get("suggest_done"), any(true))
	mustEqual(t, "the dated note's state", dated.str("state"), "open")
	mustContain(t, "note get's table", s.lab(t, viewer, "note", "get", dated.str("id")), "Mark done?")
	if got := s.labObj(t, viewer, "note", "get", id); got.get("suggest_done") != false {
		t.Error("the undated note suggests done")
	}
	mustEqual(t, "the suggestion of the note created in its lead time, after the change",
		s.labObj(t, viewer, "note", "get", inLead.str("id")).get("suggest_done"), any(true))
	s.lab(t, operator, "note", "delete", dated.str("id"))
	s.lab(t, operator, "note", "delete", inLead.str("id"))

	// 4. The variable goes: the timeline has its deletion, and the note
	// suggests archiving it.
	s.lab(t, maintainer, "variable", "delete", name)
	timeline = s.labObj(t, maintainer, "note", "timeline", id)
	deleted := find(timeline.items(), "action", "variable.deleted")
	if deleted == nil || deleted.str("actor.email") != userEmails["maintainer"] || deleted.get("target.name") != nil {
		t.Errorf("the timeline after the deletion is %v: %v", timelineActions(timeline), deleted)
	}
	n = s.labObj(t, viewer, "note", "get", id)
	mustEqual(t, "the note's suggestion to archive it", n.get("suggest_archive"), any(true))
	mustEqual(t, "the note's state", n.str("state"), "open")
	mustContain(t, "note get's table", s.lab(t, viewer, "note", "get", id), "Archive?")

	// 5. The viewer, without audit.read, sees the note's own events alone.
	got := timelineActions(s.labObj(t, viewer, "note", "timeline", id))
	if slices.ContainsFunc(got, func(a string) bool { return !strings.HasPrefix(a, "note.") }) || !slices.Contains(got, "note.created") {
		t.Errorf("the viewer's timeline is %v, want the note's own events alone", got)
	}

	// A platform note's timeline: the admin, who reads the whole audit log,
	// sees the platform variable's change; the platform variable's get
	// lists the note.
	s.run(t, call{user: admin, args: []string{"platform-variable", "create", name, "--value-file", "-"}, stdin: []byte("first\n")})
	pn := s.labObj(t, admin, "note", "create", "--platform", "--title", "The platform's timeline token",
		"--ref", "platform-variable:"+name)
	if notes := toObjs(s.labObj(t, admin, "platform-variable", "get", name).get("notes")); len(notes) != 1 ||
		notes[0].str("id") != pn.str("id") || notes[0].str("scope") != "platform" {
		t.Errorf("platform-variable get's notes are %v", notes)
	}
	s.labObj(t, admin, "platform-variable", "update", name, "--description", "Changed for the timeline")
	timeline = s.labObj(t, admin, "note", "timeline", "--platform", pn.str("id"))
	if ev := find(timeline.items(), "action", "platform_variable.updated"); ev == nil || ev.str("actor.email") != userEmails["admin"] {
		t.Errorf("the platform note's timeline is %v", timelineActions(timeline))
	}
	s.labRefused(t, maintainer, "permission_denied", "note", "timeline", "--platform", pn.str("id"))

	// Clean up.
	s.lab(t, admin, "note", "delete", "--platform", pn.str("id"))
	s.lab(t, admin, "platform-variable", "delete", name)
	s.lab(t, operator, "note", "delete", id)
}
