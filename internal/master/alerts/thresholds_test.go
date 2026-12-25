package alerts_test

import (
	"errors"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// thresholdEnv is an env with a project p, whose server srv-1 reports its
// vitals, which users a and b view.
type thresholdEnv struct {
	*env
	p    projects.Project
	a, b users.User
}

func newThresholdEnv(t *testing.T) *thresholdEnv {
	t.Helper()
	e := &thresholdEnv{env: newEnv(t, 1)}
	owner := e.w.User(t)
	e.p = projects.Project{ID: e.w.Project(t, owner), ClusterType: projects.Swarm}
	e.a, e.b = e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p.ID, e.a, rbac.ViewerRole)
	e.w.Bind(t, e.p.ID, e.b, rbac.ViewerRole)
	return e
}

// report checks a report of srv-1's worker, in p, with its CPU, and its
// memory at 50%.
func (e *thresholdEnv) report(cpu float64) {
	info, v := vitals(cpu, 50)
	info.ProjectID = e.p.ID
	e.s.ApplyVitals(e.ctx, info, v)
}

// set sets a threshold of u's.
func (e *thresholdEnv) set(t *testing.T, u users.User, nt alerts.NewThreshold) alerts.PersonalThreshold {
	t.Helper()
	th, _, err := e.s.SetThreshold(testworld.As(e.ctx, u), nt)
	if err != nil {
		t.Fatal(err)
	}
	return th
}

// sees returns the states of the cpu alerts that u lists.
func (e *thresholdEnv) sees(t *testing.T, u users.User) []string {
	t.Helper()
	list, err := e.s.List(testworld.As(e.ctx, u), alerts.Filter{Rule: alerts.RuleCPU}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = string(a.State)
	}
	return out
}

// A user's threshold hides the alerts of its rule from them alone until
// their value has been above it for its duration: the other user lists them
// at once; a value that drops under it hides them again; and a resolved
// alert stays as its threshold last left it.
func TestThresholdHidesForItsUser(t *testing.T) {
	e := newThresholdEnv(t)
	asA := testworld.As(e.ctx, e.a)
	th := e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 99, ProjectID: e.p.ID,
		TargetType: alerts.TargetServer, TargetID: "srv-1"})
	if th.For != 15*time.Minute {
		t.Errorf("the threshold's duration is %s, want cpu's 15m", th.For)
	}
	e.report(95)
	check(t, "A's alerts at 95%", e.sees(t, e.a))
	check(t, "B's alerts at 95%", e.sees(t, e.b), "pending")
	e.advance(15 * time.Minute)
	e.report(95)
	check(t, "A's alerts, firing at 95%", e.sees(t, e.a))
	check(t, "B's alerts, firing at 95%", e.sees(t, e.b), "firing")
	list, _ := e.s.List(testworld.As(e.ctx, e.b), alerts.Filter{Rule: alerts.RuleCPU}, "", 10)
	d, err := e.s.Get(asA, list[0].ID)
	if err != nil || !d.Hidden || d.Threshold == nil || d.Threshold.ID != th.ID {
		t.Errorf("A's detail of the hidden alert is %+v, %v", d, err)
	}
	if d, _ := e.s.Get(testworld.As(e.ctx, e.b), list[0].ID); d.Hidden || d.Threshold != nil {
		t.Errorf("B's detail is hidden %v, by %+v", d.Hidden, d.Threshold)
	}

	// Above the threshold, for its duration.
	e.report(100)
	e.advance(14 * time.Minute)
	e.report(100)
	check(t, "A's alerts, 14 min at 100%", e.sees(t, e.a))
	e.advance(time.Minute)
	e.report(100)
	check(t, "A's alerts, 15 min at 100%", e.sees(t, e.a), "firing")
	// Under it again, then resolved: hidden as it was last.
	e.report(96)
	check(t, "A's alerts at 96%", e.sees(t, e.a))
	e.report(50)
	check(t, "A's alerts, resolved", e.sees(t, e.a))
	check(t, "B's alerts, resolved", e.sees(t, e.b), "resolved")
}

// A threshold of a project's, or of every server, applies to its alerts,
// and the most specific of a user's applies; one without a duration shows
// an alert above it at once; and deleting it applies the next one, or
// shows the alert.
func TestThresholdSpecificity(t *testing.T) {
	e := newThresholdEnv(t)
	asA := testworld.As(e.ctx, e.a)
	zero := time.Duration(0)
	every := e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 100})
	server := e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95, For: &zero, ProjectID: e.p.ID,
		TargetType: alerts.TargetServer, TargetID: "srv-1"})
	e.report(97)
	check(t, "A's alerts at 97%, above the server's 95", e.sees(t, e.a), "pending")
	if err := e.s.DeleteThreshold(asA, server.ID); err != nil {
		t.Fatal(err)
	}
	check(t, "A's alerts under every server's 100", e.sees(t, e.a))
	project := e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 96, For: &zero, ProjectID: e.p.ID})
	check(t, "A's alerts above the project's 96, set at once", e.sees(t, e.a), "pending")
	// Setting it again replaces it.
	again, created, err := e.s.SetThreshold(asA, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 98, ProjectID: e.p.ID})
	if err != nil || created || again.ID != project.ID || again.Above != 98 || again.For != 15*time.Minute {
		t.Errorf("the threshold set again is %+v, created %v, %v", again, created, err)
	}
	check(t, "A's alerts under the project's 98", e.sees(t, e.a))
	if err := e.s.DeleteThreshold(asA, project.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteThreshold(asA, every.ID); err != nil {
		t.Fatal(err)
	}
	check(t, "A's alerts without a threshold", e.sees(t, e.a), "pending")
	if list, err := e.s.ListThresholds(asA, "", 10); err != nil || len(list) != 0 {
		t.Errorf("A's thresholds are %+v, %v", list, err)
	}
}

// What a threshold made of an alert survives a restart: an alert shown
// stays shown, and the time above it goes on.
func TestThresholdRestart(t *testing.T) {
	e := newThresholdEnv(t)
	e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95})
	e.report(97)
	e.advance(10 * time.Minute)
	e.s = e.service(t, 1)
	e.report(97)
	check(t, "A's alerts 10 min above, after a restart", e.sees(t, e.a))
	e.advance(5 * time.Minute)
	e.report(97)
	check(t, "A's alerts 15 min above", e.sees(t, e.a), "firing")
	e.s = e.service(t, 1)
	e.report(97)
	check(t, "A's alerts after a second restart", e.sees(t, e.a), "firing")
}

// A threshold is at or above its rule's default, of a vitals rule, of a
// project that its user may read, with a target of a project; another
// user's doesn't exist.
func TestThresholdValidation(t *testing.T) {
	e := newThresholdEnv(t)
	asA := testworld.As(e.ctx, e.a)
	hour, long := time.Hour, 8*24*time.Hour
	for name, nt := range map[string]alerts.NewThreshold{
		"below cpu's default":       {Rule: alerts.RuleCPU, Above: 89},
		"below disk's lower level":  {Rule: alerts.RuleDisk, Above: 84.9},
		"over 100":                  {Rule: alerts.RuleMemory, Above: 100.1},
		"not a vitals rule":         {Rule: alerts.RuleRunFailed, Above: 95},
		"a duration over 7 days":    {Rule: alerts.RuleCPU, Above: 95, For: &long},
		"a target without project":  {Rule: alerts.RuleCPU, Above: 95, TargetType: alerts.TargetServer, TargetID: "srv-1"},
		"a target without its type": {Rule: alerts.RuleCPU, Above: 95, ProjectID: e.p.ID, TargetID: "srv-1"},
		"a service":                 {Rule: alerts.RuleCPU, Above: 95, ProjectID: e.p.ID, TargetType: "service", TargetID: "x"},
	} {
		if _, _, err := e.s.SetThreshold(asA, nt); codeOf(err) != "validation_failed" {
			t.Errorf("%s: %v, want validation_failed", name, err)
		}
	}
	other := e.w.Project(t, e.w.User(t))
	if _, _, err := e.s.SetThreshold(asA, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95, ProjectID: other}); codeOf(err) != "project_not_found" {
		t.Errorf("another project's threshold: %v", err)
	}
	th := e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleDisk, Above: 85, For: &hour})
	if th.For != time.Hour || th.Above != 85 {
		t.Errorf("the disk threshold is %+v", th)
	}
	if err := e.s.DeleteThreshold(testworld.As(e.ctx, e.b), th.ID); codeOf(err) != "alert_threshold_not_found" {
		t.Errorf("B deletes A's threshold: %v", err)
	}
	if list, _ := e.s.ListThresholds(testworld.As(e.ctx, e.b), "", 10); len(list) != 0 {
		t.Errorf("B lists %+v", list)
	}
}

// A threshold holds back its user's notifications of the alerts that it
// hides, as a silence does: the firing goes once the alert shows, and the
// resolution of one that showed goes too.
func TestNotificationThreshold(t *testing.T) {
	e := newThresholdEnv(t)
	n := &notifyEnv{env: e.env, p: e.p, a: e.a, b: e.b}
	n.rule(t, e.a, email)
	n.rule(t, e.b, email)
	zero := time.Duration(0)
	e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 99, For: &zero})
	// The fake servers name p1's alone: srv-1 has no name in p.
	const cpu = "CPU on  at 95%"
	e.report(95)
	e.advance(15 * time.Minute)
	e.report(95)
	check(t, "the firing's emails", subjects(n.mails(t)), e.b.Email+" [mylab] Firing: "+cpu)
	e.report(100)
	check(t, "the emails once the alert shows to A", subjects(n.mails(t)), e.a.Email+" [mylab] Firing: "+cpu)
	e.report(50)
	check(t, "the resolution's emails", subjects(n.mails(t)), e.a.Email+" [mylab] Resolved: "+cpu,
		e.b.Email+" [mylab] Resolved: "+cpu)
}

// codeOf returns the code of an application error, or "".
func codeOf(err error) string {
	var e *apperr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// The users' streams are told when a threshold of theirs shows or hides an
// alert, and only then: not at each report, nor for another user's
// threshold, nor for one that doesn't match the alert.
func TestThresholdTellsTheStream(t *testing.T) {
	e := newThresholdEnv(t)
	zero := time.Duration(0)
	e.set(t, e.a, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95, For: &zero})
	other := e.w.Project(t, e.w.User(t))
	e.w.Bind(t, other, e.b, rbac.ViewerRole)
	e.set(t, e.b, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95, ProjectID: other})
	toA, stopA := e.s.WatchSilences(e.a.ID)
	defer stopA()
	toB, stopB := e.s.WatchSilences(e.b.ID)
	defer stopB()
	told := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	e.report(93)
	e.report(93)
	if told(toA) || told(toB) {
		t.Error("a new alert under A's threshold told a stream")
	}
	e.report(97)
	if !told(toA) || told(toB) {
		t.Error("the alert above A's threshold didn't tell A's stream alone")
	}
	e.report(98)
	e.report(94)
	if !told(toA) || told(toB) {
		t.Error("the alert under A's threshold again didn't tell A's stream alone")
	}
}
