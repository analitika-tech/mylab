//go:build e2e

package e2e

import (
	"testing"
	"time"
)

// busyLoop is the shell of a CPU busy loop, at nice 19, once per CPU: a
// VM reads its host's /proc/stat, so every VM's CPU goes over 90%.
const busyLoop = `for i in $(seq "$(nproc)"); do nohup nice -n 19 sh -c 'while :; do :; done' >/dev/null 2>&1 & done`

// areaSilences: personal silences and saved filters (ALR-02), and personal
// thresholds (ALR-05), with two users of e2e, its maintainer A and its
// viewer B: A's silences and thresholds hide alerts for A alone.
func areaSilences(t *testing.T, s *suite) {
	a := s.user(t, "maintainer")
	b := s.user(t, "viewer")

	// 1. A silences CPU on vm-2, always.
	sil := s.labObj(t, a, "alert", "silence", "create", "--rule", "cpu", "--target", "server:vm-2", "--comment", "Forgejo Actions")
	if sil.str("id") == "" || sil.get("expires_at") != nil || sil.str("target_id") != s.id(t, "server", "vm-2") {
		t.Fatalf("A's silence is %v", sil)
	}
	if find(s.labObj(t, a, "alert", "silence", "list").items(), "id", sil.str("id")) == nil {
		t.Errorf("A's list lacks the silence %s", sil.str("id"))
	}
	mustEqual(t, "the silence's comment", s.labObj(t, a, "alert", "silence", "get", sil.str("id")).str("comment"), "Forgejo Actions")
	if items := s.labObj(t, b, "alert", "silence", "list").items(); len(items) != 0 {
		t.Errorf("B lists A's silence: %v", items)
	}

	// A's threshold of cpu on vm-3: 100%, which hides its alerts from A
	// always. One below the rule's default isn't allowed.
	th := s.labObj(t, a, "alert", "threshold", "set", "cpu", "--above", "100", "--target", "server:vm-3")
	if th.str("target_id") != s.id(t, "server", "vm-3") || th.str("project_id") != s.id(t, "project", "e2e") ||
		th.str("for_seconds") != "900" || th.str("above") != "100" {
		t.Fatalf("A's threshold is %v", th)
	}
	s.labRefused(t, a, "validation_failed", "alert", "threshold", "set", "cpu", "--above", "80")
	if items := s.labObj(t, b, "alert", "threshold", "list").items(); len(items) != 0 {
		t.Errorf("B lists A's threshold: %v", items)
	}

	// 2. CPU over 90% on vm-2, for the rule's 90 s (scaled): B sees the
	// alert, and A only with --silenced only, marked.
	s.vm(t, 2, "sh", "-c", busyLoop)
	stopped := false
	stop := func() {
		if !stopped {
			// Only the VM's own processes, and not this shell: [:] matches
			// the loop's ":", and not itself.
			s.vm(t, 2, "sh", "-c", `pkill -f "while [:]; do" || true`)
			stopped = true
		}
	}
	defer stop()
	cpu := s.waitAlert(t, b, 3*time.Minute, "cpu of vm-2 firing for B", about("cpu", "vm-2", "firing"), "--rule", "cpu")
	if cpu.get("silenced") != false {
		t.Errorf("B's cpu alert is silenced: %v", cpu)
	}
	for _, it := range s.labObj(t, a, "alert", "list", "--rule", "cpu", "--silenced", "hide").items() {
		if it.str("id") == cpu.str("id") {
			t.Errorf("A's list without the silenced has %s", cpu.str("id"))
		}
	}
	only := find(s.labObj(t, a, "alert", "list", "--rule", "cpu", "--silenced", "only").items(), "id", cpu.str("id"))
	if only == nil || only.get("silenced") != true {
		t.Errorf("A's list of the silenced lacks %s, marked: %v", cpu.str("id"), only)
	}
	// Every VM's CPU is up: vm-3's alert fires for B, and A's threshold
	// hides it from A, even with the silenced shown; its page says so.
	cpu3 := s.waitAlert(t, b, 2*time.Minute, "cpu of vm-3 firing for B", about("cpu", "vm-3", "firing"), "--rule", "cpu")
	if find(s.labObj(t, a, "alert", "list", "--rule", "cpu", "--silenced", "show").items(), "id", cpu3.str("id")) != nil {
		t.Errorf("A's list has vm-3's alert %s, which A's threshold hides", cpu3.str("id"))
	}
	got := s.labObj(t, a, "alert", "get", cpu3.str("id"))
	if got.get("hidden") != true || got.str("threshold.id") != th.str("id") {
		t.Errorf("A's vm-3 alert is %v", got)
	}
	mustContain(t, "alert get's table", s.lab(t, a, "alert", "get", cpu3.str("id")), "Hidden by your threshold")
	// Deleted, it shows to A at once, while it fires.
	mustEqual(t, "A's threshold deleted", s.lab(t, a, "alert", "threshold", "delete", th.str("id")), "Threshold deleted.\n")
	if find(s.labObj(t, a, "alert", "list", "--rule", "cpu").items(), "id", cpu3.str("id")) == nil {
		t.Errorf("A's list lacks vm-3's alert %s once the threshold is deleted", cpu3.str("id"))
	}
	s.labRefused(t, a, "alert_threshold_not_found", "alert", "threshold", "delete", th.str("id"))
	stop()
	s.waitState(t, b, cpu.str("id"), "resolved", 2*time.Minute)

	// A failed run, whose alert fires until the playbook succeeds, for
	// the silences that end.
	s.labObj(t, a, "playbook", "create", "silenced", "-f", "/e2e/playbooks/fail.yaml")
	s.lab2(t, a, 1, "run", "silenced", "--server", "vm-1", "--follow")
	run := s.waitAlert(t, a, time.Minute, "run_failed of silenced", about("run_failed", "silenced", "firing"), "--rule", "run_failed")
	visible := func(u *user) bool {
		return find(s.labObj(t, u, "alert", "list", "--rule", "run_failed", "--silenced", "hide").items(), "id", run.str("id")) != nil
	}

	// 3. A silence for a minute: the alert, still firing, is back once it
	// ends.
	timed := s.labObj(t, a, "alert", "silence", "create", "--alert", run.str("id"), "--for", "1m")
	if timed.str("expires_at") == "" || timed.str("rule") != "run_failed" {
		t.Fatalf("the silence for a minute is %v", timed)
	}
	if visible(a) {
		t.Errorf("A sees %s through a silence", run.str("id"))
	}
	if !visible(b) {
		t.Errorf("B doesn't see %s", run.str("id"))
	}
	waitFor(t, 2*time.Minute, "the run's alert back for A after a minute", func() (bool, string) {
		return visible(a), ""
	})

	// 4. A silence until the alert resolves ends with it.
	until := s.labObj(t, a, "alert", "silence", "create", "--alert", run.str("id"), "--until-resolved", "--comment", "until fixed")
	mustEqual(t, "the silence until resolved", until.str("until_alert_id"), run.str("id"))
	if visible(a) {
		t.Errorf("A sees %s through a silence until it resolves", run.str("id"))
	}
	updated := s.labObj(t, a, "alert", "silence", "update", until.str("id"), "--comment", "until the playbook is fixed")
	mustEqual(t, "the changed comment", updated.str("comment"), "until the playbook is fixed")
	s.labObj(t, a, "playbook", "update", "silenced", "-f", "/e2e/playbooks/debug.yaml")
	s.lab2(t, a, 0, "run", "silenced", "--server", "vm-1", "--follow")
	s.waitState(t, a, run.str("id"), "resolved", time.Minute)
	waitFor(t, time.Minute, "the silence until resolved gone with its alert", func() (bool, string) {
		return find(s.labObj(t, a, "alert", "silence", "list").items(), "id", until.str("id")) == nil, ""
	})

	// 5. B can't touch A's silence: it doesn't exist for B.
	s.labRefused(t, b, "alert_silence_not_found", "alert", "silence", "delete", sil.str("id"))
	s.labRefused(t, b, "alert_silence_not_found", "alert", "silence", "get", sil.str("id"))
	mustEqual(t, "A's silence after B's deletion", s.labObj(t, a, "alert", "silence", "get", sil.str("id")).str("id"), sil.str("id"))

	// The saved filters are A's own.
	view := s.labObj(t, a, "alert", "view", "set", "--severity", "critical", "--silenced", "hide")
	mustEqual(t, "A's saved severity", view.str("severity"), "critical")
	mustEqual(t, "A's view", s.labObj(t, a, "alert", "view", "get").str("silenced"), "hide")
	if v := s.labObj(t, b, "alert", "view", "get"); v.get("severity") != nil || v.get("updated_at") != nil {
		t.Errorf("B's view is %v", v)
	}

	// Clean up.
	mustEqual(t, "A's silence deleted", s.lab(t, a, "alert", "silence", "delete", sil.str("id")), "Silence deleted.\n")
	s.lab2(t, a, 0, "playbook", "delete", "silenced")
	s.labObj(t, a, "alert", "view", "set")
}
