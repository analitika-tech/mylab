//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// hookURL is the environment's webhook receiver, which keeps each POST's
// body as a file of its /hooks.
const hookURL = "http://receiver/cgi-bin/hook"

// hooks returns the JSON bodies that the receiver got, in no order.
func (s *suite) hooks(t *testing.T) []obj {
	t.Helper()
	out := s.sh(t, "receiver", "sh", "-c", `for f in /hooks/*.json; do [ -e "$f" ] && cat "$f" && echo; done; true`)
	var bodies []obj
	for line := range strings.Lines(out) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var o obj
		if err := json.Unmarshal([]byte(line), &o); err != nil {
			t.Fatalf("the receiver got %q: %v", line, err)
		}
		bodies = append(bodies, o)
	}
	return bodies
}

// waitHook waits until the receiver got a body that match selects, and
// returns it.
func (s *suite) waitHook(t *testing.T, within time.Duration, what string, match func(obj) bool) obj {
	t.Helper()
	var found obj
	waitFor(t, within, what, func() (bool, string) {
		bodies := s.hooks(t)
		for _, b := range bodies {
			if match(b) {
				found = b
				return true, ""
			}
		}
		return false, fmt.Sprintf("%d bodies", len(bodies))
	})
	return found
}

// countHooks returns how many bodies that match selects the receiver got.
func (s *suite) countHooks(t *testing.T, match func(obj) bool) int {
	t.Helper()
	n := 0
	for _, b := range s.hooks(t) {
		if match(b) {
			n++
		}
	}
	return n
}

// hookOf returns the match of the bodies of the change of an alert whose
// target has the name, or whose name starts with it when it ends with *.
func hookOf(change, target string) func(obj) bool {
	return func(b obj) bool {
		name := b.str("alert.target.name")
		ok := name == target
		if prefix, found := strings.CutSuffix(target, "*"); found {
			ok = strings.HasPrefix(name, prefix)
		}
		return b.str("change") == change && ok
	}
}

// quiet waits out a user's window of emails, 6 s at the suite's scale, and
// an evaluation of the attention items, so that a message that's coming has
// come.
func quiet() { time.Sleep(15 * time.Second) }

// areaNotifications: personal alert notifications (ALR-03), by email to
// Mailpit and by webhook to the environment's receiver, with e2e's
// maintainer A, its viewer, who has no rule, and the throwaway user, whom
// area 7 removed from e2e.
func areaNotifications(t *testing.T, s *suite) {
	a := s.user(t, "maintainer")
	viewer := s.user(t, "viewer")
	gone := s.user(t, "throwaway")
	// A rerun starts from no message or rule of the area's.
	for _, u := range []*user{a, viewer, gone} {
		q := url.Values{"query": {fmt.Sprintf("to:%q subject:%q", u.Email, "[myLab]")}}
		s.mailpit(t, http.MethodDelete, "/search?"+q.Encode(), nil)
		for _, r := range s.labObj(t, u, "alert", "notify", "list").items() {
			s.lab(t, u, "alert", "notify", "delete", r.str("id"))
		}
	}
	s.sh(t, "receiver", "sh", "-c", "rm -f /hooks/*.json")

	// The viewer has no rule, as a new user.

	// 1. An email rule of the critical service_down alerts, and its test.
	rule := s.labObj(t, a, "alert", "notify", "create", "--email", "--severity", "critical", "--on", "fired,resolved",
		"--rule", "service_down")
	mustEqual(t, "the rule's channel", rule.str("channel"), "email")
	mustEqual(t, "the rule's minimum severity", rule.str("min_severity"), "critical")
	mustEqual(t, "the rule's changes", strings.Join(rule.strs("on"), ","), "fired,resolved")
	mustEqual(t, "the email's test", s.labObj(t, a, "alert", "notify", "test", rule.str("id")).str("status"), "queued")
	mustContain(t, "the test's email", s.waitMails(t, a.Email, "[myLab] A test of your alert notifications", 1),
		rule.str("id"))
	mustEqual(t, "the rule's get", s.labObj(t, a, "alert", "notify", "get", rule.str("id")).str("id"), rule.str("id"))
	// The user whom area 7 removed from e2e tells themselves about every
	// alert, and may read none of e2e's.
	goneRule := s.labObj(t, gone, "alert", "notify", "create", "--email")

	// 2. A service breaks: one firing email, with the service's name; fixed,
	// one resolved email.
	s.waitRemovedNetworks(t)
	s.labObj(t, a, "stack", "apply", "-f", stacksDir+"alerting/compose.yaml", "--stack", "notified", "--message", "notified 1")
	s.lab2(t, a, 0, "deploy", "notified", "--follow")
	s.labObj(t, a, "stack", "apply", "-f", stacksDir+"alerting-broken/compose.yaml", "--stack", "notified",
		"--message", "notified 2")
	s.lab2(t, a, 1, "deploy", "notified", "--follow")
	down := s.waitAlert(t, a, 2*time.Minute, "service_down of notified_app firing",
		about("service_down", "notified_app", "firing"), "--state", "firing")
	firing := "[myLab] Firing: Service notified_app: 0 of 1 tasks run"
	resolved := "[myLab] Resolved: Service notified_app: 0 of 1 tasks run"
	mustContain(t, "the firing's email", s.waitMails(t, a.Email, firing, 1), "Rule:     service_down",
		"Target:   service notified_app", down.str("id"), rule.str("id"))
	s.lab2(t, a, 0, "revision", "restore", "notified", "1", "--deploy", "--follow")
	s.waitState(t, a, down.str("id"), "resolved", 2*time.Minute)
	s.waitMails(t, a.Email, resolved, 1)
	quiet()
	mustEqual(t, "the firing emails", len(s.mails(t, a.Email, firing)), 1)
	mustEqual(t, "the resolved emails", len(s.mails(t, a.Email, resolved)), 1)

	// 4, set up first. A webhook, whose URL comes from stdin, and its test.
	// It exists before the service breaks again: a service whose task exits
	// can flap, and its alert resolve by itself before the restore of step
	// 4, which a webhook made after it would never hear of (release run
	// 161).
	hook := s.run(t, call{user: a, stdin: []byte(hookURL + "\n"), args: []string{"alert", "notify", "create",
		"--webhook-file", "-", "--rule", "service_down", "-o", "json"}}).obj(t)
	mustEqual(t, "the webhook's host", hook.str("webhook_host"), "receiver")
	if strings.Contains(fmt.Sprint(hook), "cgi-bin") {
		t.Errorf("the rule shows its URL: %v", hook)
	}
	mustEqual(t, "the webhook's test", s.labObj(t, a, "alert", "notify", "test", hook.str("id")).str("status"), "sent")
	test := s.waitHook(t, 30*time.Second, "the webhook's test", func(b obj) bool { return b.str("change") == "test" })
	if test.get("alert") != nil {
		t.Errorf("the test's alert is %v", test.get("alert"))
	}
	mustContain(t, "the test's text", test.str("text"), hook.str("id"))

	// 3. A's silence of service_down: the service breaks again, and nothing
	// comes; deleting the silence while it fires sends the firing.
	sil := s.labObj(t, a, "alert", "silence", "create", "--rule", "service_down", "--comment", "notifications")
	s.lab2(t, a, 1, "revision", "restore", "notified", "2", "--deploy", "--follow")
	again := s.waitAlert(t, a, 2*time.Minute, "service_down of notified_app firing again", func(o obj) bool {
		return about("service_down", "notified_app", "firing")(o) && o.str("id") != down.str("id")
	}, "--state", "firing")
	quiet()
	mustEqual(t, "the firing emails while silenced", len(s.mails(t, a.Email, firing)), 1)
	mustEqual(t, "silence deleted", s.lab(t, a, "alert", "silence", "delete", sil.str("id")), "Silence deleted.\n")
	s.waitMails(t, a.Email, firing, 2)

	// 4. The webhook gets the alert's resolution, as {change, alert, text},
	// whether the restore resolves it or it resolved by itself already.
	s.lab2(t, a, 0, "revision", "restore", "notified", "1", "--deploy", "--follow")
	s.waitState(t, a, again.str("id"), "resolved", 2*time.Minute)
	got := s.waitHook(t, time.Minute, "the webhook's resolution", func(b obj) bool {
		return hookOf("resolved", "notified_app")(b) && b.str("alert.id") == again.str("id")
	})
	mustEqual(t, "the webhook's alert", got.str("alert.id"), again.str("id"))
	mustEqual(t, "the webhook's alert's state", got.str("alert.state"), "resolved")
	mustContain(t, "the webhook's text", got.str("text"), "Resolved in e2e: Service notified_app: 0 of 1 tasks run")
	s.waitMails(t, a.Email, resolved, 2)
	if r := s.labObj(t, a, "alert", "notify", "get", hook.str("id")); r.get("last_error") != nil || r.str("last_sent_at") == "" {
		t.Errorf("the webhook's rule after its POSTs: %v", r)
	}

	// 5. Twenty services break at once, none of whose tasks can run: one
	// email lists them, and the webhook gets each. 6. The removed user gets
	// nothing of them.
	s.labObj(t, a, "stack", "apply", "-f", stacksDir+"flood/compose.yaml", "--message", "flood")
	s.lab2(t, a, 1, "deploy", "flood", "--follow", "--timeout", "60s")
	waitFor(t, 2*time.Minute, "flood's 20 service_down firing", func() (bool, string) {
		n := 0
		for _, al := range s.labObj(t, a, "alert", "list", "--rule", "service_down", "--state", "firing", "--limit", "100").items() {
			if strings.HasPrefix(al.str("target.name"), "flood_") {
				n++
			}
		}
		return n == 20, fmt.Sprint(n)
	})
	mustContain(t, "the grouped email", s.waitMails(t, a.Email, "[myLab] 20 alerts changed: 20 firing", 1),
		"flood_app01", "flood_app20")
	waitFor(t, time.Minute, "the webhook's 20 firings", func() (bool, string) {
		n := s.countHooks(t, hookOf("firing", "flood_*"))
		return n == 20, fmt.Sprint(n)
	})
	s.lab2(t, a, 0, "stack", "undeploy", "flood", "--confirm", "flood", "--follow")
	s.waitMails(t, a.Email, "[myLab] 20 alerts changed: 20 resolved", 1)
	quiet()
	mustEqual(t, "the single emails of flood", len(s.mails(t, a.Email, "Service flood_")), 0)
	mustEqual(t, "the removed user's emails", len(s.mails(t, gone.Email, "[myLab]")), 0)
	mustEqual(t, "the viewer's emails, without a rule", len(s.mails(t, viewer.Email, "[myLab]")), 0)

	// Clean up.
	for _, r := range []struct {
		u  *user
		id string
	}{{a, rule.str("id")}, {a, hook.str("id")}, {gone, goneRule.str("id")}} {
		mustEqual(t, "rule deleted", s.lab(t, r.u, "alert", "notify", "delete", r.id), "Notification rule deleted.\n")
	}
	s.labRefused(t, a, "alert_notification_not_found", "alert", "notify", "get", rule.str("id"))
	s.lab2(t, a, 0, "stack", "undeploy", "notified", "--confirm", "notified", "--follow")
	for _, name := range []string{"notified", "flood"} {
		s.lab2(t, a, 0, "stack", "delete", name)
	}
}
