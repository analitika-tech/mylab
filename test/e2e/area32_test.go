//go:build e2e

package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// stubURL is the receiver's stub, which answers with the status that its
// /srv/status holds.
const stubURL = "http://receiver/cgi-bin/status"

// stubStatus sets the status that the receiver's stub answers with.
func (s *suite) stubStatus(t *testing.T, status string) {
	t.Helper()
	s.sh(t, "receiver", "sh", "-c", "echo "+status+" > /srv/status")
}

// areaCustomChecks: a project's custom checks (ALR-04), with e2e's
// maintainer, who creates them, its viewer, who sees their alerts, and its
// operator, who may not create one. The alerts' durations are a tenth of
// the checks' own, and the checks run every 30 s, the least.
func areaCustomChecks(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	viewer := s.user(t, "viewer")
	operator := s.user(t, "operator")

	// A rerun starts from no check of the area's.
	for _, c := range s.labObj(t, maintainer, "alert", "check", "list").items() {
		s.lab(t, maintainer, "alert", "check", "delete", c.str("id"))
	}

	// 1. A URL check of the stub, which answers 500: pending at its first
	// run, and firing at its next, once its minute (6 s, scaled) held.
	// Switched to 200, it resolves at its next run.
	s.stubStatus(t, "500")
	defer s.stubStatus(t, "200")
	web := s.labObj(t, maintainer, "alert", "check", "create", "stub-web", "--url", stubURL, "--interval", "30s",
		"--for", "1m", "--severity", "critical", "--description", "the receiver's stub")
	mustEqual(t, "the URL check's kind", web.str("kind"), "url")
	mustEqual(t, "the URL check's expected status", web.str("expected_status"), "200")
	mustEqual(t, "the URL check's method", web.str("method"), "GET")
	firing := s.waitAlert(t, viewer, 2*time.Minute, "custom_check of stub-web firing",
		about("custom_check", "stub-web", "firing"), "--rule", "custom_check")
	mustEqual(t, "the URL check's alert's target", firing.str("target.type"), "check")
	mustEqual(t, "the URL check's alert's target ID", firing.str("target.id"), web.str("id"))
	mustEqual(t, "the URL check's alert's severity", firing.str("severity"), "critical")
	mustEqual(t, "the URL check's alert's summary", firing.str("summary"), "Check stub-web: HTTP 500, expected 200")
	mustEqual(t, "the URL check's history", strings.Join(history(s.labObj(t, viewer, "alert", "get", firing.str("id"))), " "),
		"pending firing")
	got := s.labObj(t, viewer, "alert", "check", "get", "stub-web")
	if got.get("last_ok") != false || got.str("last_summary") != "Check stub-web: HTTP 500, expected 200" {
		t.Errorf("the URL check after its runs: %v", got)
	}
	s.stubStatus(t, "200")
	s.waitState(t, viewer, firing.str("id"), "resolved", 2*time.Minute)
	if got := s.labObj(t, viewer, "alert", "check", "get", "stub-web"); got.get("last_ok") != true {
		t.Errorf("the URL check after it passed: %v", got)
	}

	// 2. A change (UI-43): expecting 204, which the stub doesn't answer,
	// the check fails at its next run, which Run now makes now: --wait
	// exits 1. Expecting 200 again, it passes. The operator may do neither.
	changed := s.labObj(t, maintainer, "alert", "check", "update", "stub-web", "--expect", "204",
		"--description", "expects 204")
	mustEqual(t, "the changed check's expected status", changed.str("expected_status"), "204")
	mustEqual(t, "the changed check's description", changed.str("description"), "expects 204")
	mustEqual(t, "the changed check's interval", changed.str("interval_seconds"), "30")
	s.run(t, call{user: maintainer, args: []string{"alert", "check", "run", "stub-web", "--wait"}, want: 1})
	mustEqual(t, "the check after Run now", s.labObj(t, viewer, "alert", "check", "get", "stub-web").str("last_summary"),
		"Check stub-web: HTTP 200, expected 204")
	s.labRefused(t, operator, "permission_denied", "alert", "check", "run", "stub-web")
	s.labRefused(t, operator, "permission_denied", "alert", "check", "update", "stub-web", "--description", "nope")
	s.labObj(t, maintainer, "alert", "check", "update", "stub-web", "--expect", "200")
	s.run(t, call{user: maintainer, args: []string{"alert", "check", "run", "stub-web", "--wait"}})
	if got := s.labObj(t, viewer, "alert", "check", "get", "stub-web"); got.get("last_ok") != true {
		t.Errorf("the URL check after it expects 200 again: %v", got)
	}

	// 3. A command check on vm-1, test -f /tmp/ok: it passes while the file
	// is there, fires at its next run once it's deleted, and resolves once
	// it's back.
	s.vm(t, 1, "touch", "/tmp/ok")
	// -o json before --: what follows -- is the command.
	file := s.run(t, call{user: maintainer, args: []string{"alert", "check", "create", "ok-file", "--server", "vm-1",
		"--interval", "30s", "-o", "json", "--", "test", "-f", "/tmp/ok"}}).obj(t)
	mustEqual(t, "the command check's kind", file.str("kind"), "command")
	mustEqual(t, "the command check's command", file.str("command"), "test -f /tmp/ok")
	waitFor(t, time.Minute, "ok-file's first run", func() (bool, string) {
		c := s.labObj(t, viewer, "alert", "check", "get", "ok-file")
		return c.get("last_ok") == true, c.str("last_summary")
	})
	s.vm(t, 1, "rm", "-f", "/tmp/ok")
	gone := s.waitAlert(t, viewer, 2*time.Minute, "custom_check of ok-file firing",
		about("custom_check", "ok-file", "firing"), "--rule", "custom_check")
	mustEqual(t, "the command check's alert's severity", gone.str("severity"), "warning")
	mustEqual(t, "the command check's alert's summary", gone.str("summary"), "Check ok-file: vm-1 exited with 1")
	s.vm(t, 1, "touch", "/tmp/ok")
	s.waitState(t, viewer, gone.str("id"), "resolved", 2*time.Minute)

	// 4. The web UI (UI-43): the maintainer creates a URL check in the
	// Alerts page's Checks tab, which labctl lists, with its last run; it
	// fails, so its alert fires, and the tab says why; deleted in the web
	// UI, its alert resolves, and the audit log has both. The operator's
	// tab lists the checks, without New check, Run now or Delete.
	tab := "/projects/" + s.id(t, "project", "e2e") + "/alerts/checks"
	s.stubStatus(t, "500")
	status, loc := s.webPost(t, maintainer, tab+"/new?kind=url", url.Values{"name": {"web-ui"}, "url": {stubURL},
		"method": {"GET"}, "expected_status": {"200"}, "interval_seconds": {"30"}, "for_seconds": {"0"},
		"timeout_seconds": {"10"}, "severity": {"warning"}, "description": {"created in the web UI"}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, tab+"#check-") {
		t.Fatalf("the web UI's New check: %d to %q", status, loc)
	}
	uiCheck := strings.TrimPrefix(loc, tab+"#check-")
	uiAlert := s.waitAlert(t, viewer, 2*time.Minute, "custom_check of web-ui firing",
		about("custom_check", "web-ui", "firing"), "--rule", "custom_check")
	listed := find(s.labObj(t, viewer, "alert", "check", "list").items(), "name", "web-ui")
	if listed == nil || listed.str("id") != uiCheck || listed.get("last_ok") != false || listed.str("last_run_at") == "" {
		t.Errorf("labctl lists the web UI's check as %v", listed)
	}
	page := s.webBody(t, viewer, tab)
	mustContain(t, "the Checks tab", page, `<tr id="check-`+uiCheck+`">`)
	mustContain(t, "the Checks tab", page, "Check web-ui: HTTP 500, expected 200")
	mustContain(t, "the Checks tab", page, `href="/alerts/`+uiAlert.str("id")+`"`)
	// The check's own Run now and Delete: every project page links its
	// playbook runs, at …/runs.
	if opPage := s.webBody(t, operator, tab); !strings.Contains(opPage, "web-ui") || strings.Contains(opPage, "New check") ||
		strings.Contains(opPage, tab+"/"+uiCheck+"/run") || strings.Contains(opPage, tab+"/"+uiCheck+"/delete") {
		t.Error("the operator's Checks tab: the checks missing, or New check, Run now or Delete there")
	}
	if status, loc := s.webPost(t, maintainer, tab+"/"+uiCheck+"/delete", nil); status != http.StatusSeeOther || loc != tab {
		t.Errorf("the web UI's Delete: %d to %q", status, loc)
	}
	s.waitState(t, viewer, uiAlert.str("id"), "resolved", time.Minute)
	var actions []string
	for _, e := range s.labObj(t, maintainer, "audit", "list", "--action", "alert_check.", "--limit", "200").items() {
		if e.str("target.id") == uiCheck {
			actions = append(actions, e.str("action"))
		}
	}
	mustEqual(t, "the web UI's check's events", strings.Join(actions, " "), "alert_check.deleted alert_check.created")
	s.stubStatus(t, "200")

	// 5. The operator may not create a check; the viewer lists them.
	s.labRefused(t, operator, "permission_denied", "alert", "check", "create", "nope", "--url", stubURL)
	if names := names(s.labObj(t, viewer, "alert", "check", "list").items(), "name"); len(names) != 2 {
		t.Errorf("the viewer lists the checks %v", names)
	}

	// Clean up: deleting a check resolves its alerts.
	for _, name := range []string{"stub-web", "ok-file"} {
		mustEqual(t, "check deleted", s.lab(t, maintainer, "alert", "check", "delete", name), "Check deleted.\n")
	}
	s.labRefused(t, viewer, "alert_check_not_found", "alert", "check", "get", file.str("id"))
	s.vm(t, 1, "rm", "-f", "/tmp/ok")
}
