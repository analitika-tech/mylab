package alerts_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// commands is a fake CommandChecker: each server answers as its exit code
// says, a missing one with exit 0, and a run blocks while block is set.
type commands struct {
	mu      sync.Mutex
	exit    map[string]int
	last    string
	runs    atomic.Int32
	running atomic.Int32
	peak    atomic.Int32
	block   chan struct{}
	invalid error
}

func (c *commands) ValidateCheck(context.Context, string, serverexecs.Request) error {
	return c.invalid
}

func (c *commands) Check(ctx context.Context, _ string, req serverexecs.Request) ([]serverexecs.CheckResult, error) {
	c.runs.Add(1)
	n := c.running.Add(1)
	defer c.running.Add(-1)
	for p := c.peak.Load(); n > p; p = c.peak.Load() {
		if c.peak.CompareAndSwap(p, n) {
			break
		}
	}
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []serverexecs.CheckResult
	for _, name := range []string{"vm-1", "vm-2"} {
		code := c.exit[name]
		out = append(out, serverexecs.CheckResult{Server: serverexecs.Server{Name: name, ExitCode: &code}, LastLine: c.last})
	}
	return out, nil
}

// checkEnv is an env with a project p, which maintainer m, operator o and
// viewer v hold roles in, and a fake of the commands.
type checkEnv struct {
	*env
	p       projects.Project
	m, o, v users.User
	cmd     *commands
}

func newCheckEnv(t *testing.T) *checkEnv {
	t.Helper()
	e := &checkEnv{env: newEnv(t, 1), cmd: &commands{exit: map[string]int{}}}
	owner := e.w.User(t)
	e.p = projects.Project{ID: e.w.Project(t, owner), Name: "shop", ClusterType: projects.Swarm}
	e.m, e.o, e.v = e.w.User(t), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p.ID, e.m, rbac.MaintainerRole)
	e.w.Bind(t, e.p.ID, e.o, rbac.OperatorRole)
	e.w.Bind(t, e.p.ID, e.v, rbac.ViewerRole)
	e.s.Commands, e.s.Audit = e.cmd, e.w.Audit
	alerts.AllowLoopback(e.s, nil)
	return e
}

// alertOf returns the check's alert that u lists, in any state, or false.
func (e *checkEnv) alertOf(t *testing.T, u users.User, checkID string) (alerts.Alert, bool) {
	t.Helper()
	list, err := e.s.List(testworld.As(e.ctx, u), alerts.Filter{Rule: alerts.RuleCustomCheck, TargetID: checkID}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		return alerts.Alert{}, false
	}
	return list[0], true
}

// A URL check against an endpoint that answers 500 fires within its
// interval plus its duration, and resolves once it answers 200; its last
// run is on the check.
func TestURLCheck(t *testing.T) {
	e := newCheckEnv(t)
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("User-Agent") != "mylab" {
			t.Errorf("the check sent %s with %q", r.Method, r.Header.Get("User-Agent"))
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	asM := testworld.As(e.ctx, e.m)
	c, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "seaweedfs", Kind: alerts.CheckURL,
		URL: srv.URL + "/cluster/status", Interval: time.Minute, For: 2 * time.Minute, Severity: alerts.Critical})
	if err != nil {
		t.Fatal(err)
	}
	if c.Method != http.MethodGet || c.ExpectedStatus != 200 || c.Timeout != 10*time.Second || !c.NextRunAt.Equal(e.now) {
		t.Errorf("the check is %+v", c)
	}
	e.s.RunDueChecks(e.ctx)
	a, ok := e.alertOf(t, e.v, c.ID)
	if !ok || a.State != alerts.Pending || a.Severity != alerts.Critical || a.Target.Type != alerts.TargetCheck ||
		a.Target.Name != "seaweedfs" || a.Summary != "Check seaweedfs: HTTP 500, expected 200" || *a.Value != 500 {
		t.Fatalf("the check's alert after a failure is %+v, %v", a, ok)
	}
	got, _ := e.s.GetCheck(testworld.As(e.ctx, e.v), e.p.ID, c.ID)
	if got.LastOK == nil || *got.LastOK || got.LastSummary != a.Summary || !got.NextRunAt.Equal(e.now.Add(time.Minute)) {
		t.Errorf("the check after its run: %+v", got)
	}
	// Not due yet: nothing runs.
	e.s.RunDueChecks(e.ctx)
	e.advance(time.Minute)
	e.s.RunDueChecks(e.ctx)
	if a, _ := e.alertOf(t, e.v, c.ID); a.State != alerts.Pending {
		t.Errorf("after a minute, the alert is %s", a.State)
	}
	e.advance(time.Minute)
	e.s.RunDueChecks(e.ctx)
	if a, _ := e.alertOf(t, e.v, c.ID); a.State != alerts.Firing {
		t.Errorf("after its 2 minutes, the alert is %s", a.State)
	}
	status.Store(http.StatusOK)
	e.advance(time.Minute)
	e.s.RunDueChecks(e.ctx)
	if a, _ := e.alertOf(t, e.v, c.ID); a.State != alerts.Resolved {
		t.Errorf("once it answers 200, the alert is %s", a.State)
	}
	if got, _ := e.s.GetCheck(asM, e.p.ID, c.ID); got.LastOK == nil || !*got.LastOK || got.LastSummary != "Check seaweedfs: HTTP 200" {
		t.Errorf("the check after it passed: %+v", got)
	}
}

// A URL check connects to no loopback address, and follows no redirect: a
// redirect is its status, which it may expect.
func TestURLCheckGuard(t *testing.T) {
	e := newCheckEnv(t)
	srv := httptest.NewServer(http.RedirectHandler("/elsewhere", http.StatusFound))
	defer srv.Close()
	asM := testworld.As(e.ctx, e.m)
	moved, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "moved", Kind: alerts.CheckURL, URL: srv.URL,
		ExpectedStatus: http.StatusFound, Interval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	if _, ok := e.alertOf(t, e.v, moved.ID); ok {
		t.Error("an expected redirect fired")
	}
	// A service with the guard, as the master has it.
	guard := e.service(t, 1)
	guard.Commands, guard.Audit = e.cmd, e.w.Audit
	local, err := guard.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "local", Kind: alerts.CheckURL, URL: srv.URL,
		ExpectedStatus: http.StatusFound, Interval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	guard.RunDueChecks(e.ctx)
	list, _ := guard.List(testworld.As(e.ctx, e.v), alerts.Filter{Rule: alerts.RuleCustomCheck, TargetID: local.ID}, "", 10)
	if len(list) != 1 || !strings.Contains(list[0].Summary, "doesn't connect to") {
		t.Errorf("a check of a loopback address: %+v", list)
	}
}

// A command check fails when its command fails on any server: the summary
// names the first, with its last line, and the figure is how many failed.
func TestCommandCheck(t *testing.T) {
	e := newCheckEnv(t)
	asM := testworld.As(e.ctx, e.m)
	c, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "ok-file", Kind: alerts.CheckCommand,
		Command: "test -f /tmp/ok", AllServers: true, Interval: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	if _, ok := e.alertOf(t, e.v, c.ID); ok {
		t.Fatal("a passing command fired")
	}
	e.cmd.mu.Lock()
	e.cmd.exit["vm-2"], e.cmd.last = 1, "no such file"
	e.cmd.mu.Unlock()
	e.advance(30 * time.Second)
	e.s.RunDueChecks(e.ctx)
	a, ok := e.alertOf(t, e.v, c.ID)
	if !ok || a.State != alerts.Firing || a.Severity != alerts.Warning ||
		a.Summary != "Check ok-file: 1 of 2 servers failed; vm-2 exited with 1: no such file" || *a.Value != 1 {
		t.Fatalf("the failing command's alert: %+v, %v", a, ok)
	}
	e.cmd.mu.Lock()
	e.cmd.exit["vm-2"] = 0
	e.cmd.mu.Unlock()
	e.advance(30 * time.Second)
	e.s.RunDueChecks(e.ctx)
	if a, _ := e.alertOf(t, e.v, c.ID); a.State != alerts.Resolved {
		t.Errorf("the command passed again, and the alert is %s", a.State)
	}
}

// Creating and deleting checks takes alerts.checks.manage, a command check
// servers.exec too; alerts.read reads them; another project's are a 404.
// Both are audited, and a deletion resolves the check's alert.
func TestCheckAccess(t *testing.T) {
	e := newCheckEnv(t)
	asM, asO, asV := testworld.As(e.ctx, e.m), testworld.As(e.ctx, e.o), testworld.As(e.ctx, e.v)
	// Nothing listens on port 1: the check fails at once.
	url := alerts.NewCheck{Name: "web", Kind: alerts.CheckURL, URL: "http://127.0.0.1:1/health"}
	if _, err := e.s.CreateCheck(asO, e.p.ID, url); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the operator's check: %v, want a 403", err)
	}
	outsider := e.w.User(t)
	if _, err := e.s.ListChecks(testworld.As(e.ctx, outsider), e.p.ID, "", 10); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("an outsider's list: %v, want a 404", err)
	}
	checksOnly := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.AlertsRead, rbac.AlertsChecksManage)
	custom := e.w.User(t)
	e.w.Bind(t, e.p.ID, custom, checksOnly.Name)
	cmd := alerts.NewCheck{Name: "disk", Kind: alerts.CheckCommand, Command: "true", AllServers: true}
	if _, err := e.s.CreateCheck(testworld.As(e.ctx, custom), e.p.ID, cmd); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("a command check without servers.exec: %v, want a 403", err)
	}
	c, err := e.s.CreateCheck(testworld.As(e.ctx, custom), e.p.ID, url)
	if err != nil {
		t.Fatalf("a URL check without servers.exec: %v", err)
	}
	if list, err := e.s.ListChecks(asV, e.p.ID, "", 10); err != nil || len(list) != 1 || list[0].ID != c.ID {
		t.Errorf("the viewer's list: %+v, %v", list, err)
	}
	if _, err := e.s.GetCheck(asV, e.p.ID, "01a00000-0000-7000-8000-000000000000"); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a check that doesn't exist: %v", err)
	}
	if err := e.s.DeleteCheck(asV, e.p.ID, c.ID); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the viewer's deletion: %v, want a 403", err)
	}
	e.s.RunDueChecks(e.ctx) // refused: firing at once, with For 0
	if a, ok := e.alertOf(t, e.v, c.ID); !ok || a.State != alerts.Firing {
		t.Fatalf("the check's alert: %+v, %v", a, ok)
	}
	if err := e.s.DeleteCheck(asM, e.p.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	e.s.Drain(e.ctx)
	if a, _ := e.alertOf(t, e.v, c.ID); a.State != alerts.Resolved {
		t.Errorf("a deleted check's alert is %s", a.State)
	}
	if err := e.s.DeleteCheck(asM, e.p.ID, c.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a second deletion: %v", err)
	}
	events, err := e.w.Audit.List(e.ctx, audit.Filter{ProjectID: e.p.ID}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, ev := range events {
		if strings.HasPrefix(string(ev.Action), "alert_check.") {
			actions = append(actions, string(ev.Action)+" "+ev.TargetID)
		}
	}
	check(t, "the checks' events", actions, "alert_check.deleted "+c.ID, "alert_check.created "+c.ID)
}

// A check's fields are checked; a project has 50 at most, each with a name
// of its own; a command check is checked by the commands' service.
func TestCheckValidation(t *testing.T) {
	e := newCheckEnv(t)
	asM := testworld.As(e.ctx, e.m)
	for name, nc := range map[string]alerts.NewCheck{
		"a bad name":           {Name: "Web_1", Kind: alerts.CheckURL, URL: "http://x/"},
		"no kind":              {Name: "x"},
		"a short interval":     {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", Interval: 29 * time.Second},
		"a timeout too long":   {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", Timeout: 2 * time.Minute},
		"an ftp URL":           {Name: "x", Kind: alerts.CheckURL, URL: "ftp://x/"},
		"a bad method":         {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", Method: "DELETE"},
		"a bad status":         {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", ExpectedStatus: 99},
		"a URL with a command": {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", Command: "true"},
		"a command with a URL": {Name: "x", Kind: alerts.CheckCommand, Command: "true", URL: "http://x/"},
		"no command":           {Name: "x", Kind: alerts.CheckCommand, AllServers: true},
		"a bad severity":       {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", Severity: "info"},
		"a negative duration":  {Name: "x", Kind: alerts.CheckURL, URL: "http://x/", For: -time.Second},
	} {
		if _, err := e.s.CreateCheck(asM, e.p.ID, nc); !apperr.Is(err, apperr.Validation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	e.cmd.invalid = apperr.New(apperr.Conflict, "server_exec_disabled", "off")
	if _, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "x", Kind: alerts.CheckCommand, Command: "true",
		AllServers: true}); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("a command that the commands' service refuses: %v", err)
	}
	e.cmd.invalid = nil
	url := alerts.NewCheck{Name: "web", Kind: alerts.CheckURL, URL: "http://10.0.0.1/"}
	if _, err := e.s.CreateCheck(asM, e.p.ID, url); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateCheck(asM, e.p.ID, url); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("a second check named web: %v", err)
	}
	for i := 1; i < alerts.MaxChecks; i++ {
		url.Name = "web-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		if _, err := e.s.CreateCheck(asM, e.p.ID, url); err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
	}
	url.Name = "one-more"
	if _, err := e.s.CreateCheck(asM, e.p.ID, url); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("the 51st check: %v", err)
	}
}

// The master runs ChecksAtOnce checks at once: the others wait their turn.
func TestChecksAtOnce(t *testing.T) {
	e := newCheckEnv(t)
	asM := testworld.As(e.ctx, e.m)
	for i := range alerts.ChecksAtOnce + 3 {
		_, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "c" + string(rune('a'+i)), Kind: alerts.CheckCommand,
			Command: "true", AllServers: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	e.cmd.block = make(chan struct{})
	done := make(chan struct{})
	go func() {
		e.s.RunDueChecks(e.ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for e.cmd.running.Load() < alerts.ChecksAtOnce && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := e.cmd.running.Load(); n != alerts.ChecksAtOnce {
		t.Errorf("%d checks run at once, want %d", n, alerts.ChecksAtOnce)
	}
	close(e.cmd.block)
	<-done
	e.s.RunDueChecks(e.ctx)
	if n, peak := e.cmd.runs.Load(), e.cmd.peak.Load(); n != alerts.ChecksAtOnce+3 || peak != alerts.ChecksAtOnce {
		t.Errorf("%d runs, at most %d at once; want %d, %d", n, peak, alerts.ChecksAtOnce+3, alerts.ChecksAtOnce)
	}
}

// checkEvents returns the project's alert_check.* events' actions, newest
// first, each with its target's ID.
func (e *checkEnv) checkEvents(t *testing.T) []string {
	t.Helper()
	events, err := e.w.Audit.List(e.ctx, audit.Filter{ProjectID: e.p.ID}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, ev := range events {
		if strings.HasPrefix(string(ev.Action), "alert_check.") {
			actions = append(actions, string(ev.Action)+" "+ev.TargetID)
		}
	}
	return actions
}

// A change of a check (UI-43) replaces the fields that it gives, under the
// rules of a new check's, keeps its kind, and makes it run at once; it
// takes alerts.checks.manage, and a command check's servers.exec too, and
// is audited with the fields that changed.
func TestUpdateCheck(t *testing.T) {
	e := newCheckEnv(t)
	asM, asO := testworld.As(e.ctx, e.m), testworld.As(e.ctx, e.o)
	// Nothing listens on port 1: the check fails at once.
	web, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "web", Kind: alerts.CheckURL, URL: "http://127.0.0.1:1/",
		Interval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	taken, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "taken", Kind: alerts.CheckURL, URL: "http://10.0.0.2/"})
	if err != nil {
		t.Fatal(err)
	}
	e.advance(10 * time.Second)

	name, status, interval, severity := "web-2", 204, 2*time.Minute, alerts.Critical
	got, err := e.s.UpdateCheck(asM, e.p.ID, web.ID, alerts.CheckUpdate{Name: &name, ExpectedStatus: &status,
		Interval: &interval, Severity: &severity})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "web-2" || got.ExpectedStatus != 204 || got.Interval != interval || got.Severity != alerts.Critical ||
		got.URL != "http://127.0.0.1:1/" || got.Method != http.MethodGet || got.Kind != alerts.CheckURL ||
		!got.NextRunAt.Equal(e.now) || got.LastRunAt.IsZero() {
		t.Errorf("the changed check: %+v", got)
	}
	if read, _ := e.s.GetCheck(asM, e.p.ID, web.ID); read.Name != "web-2" || read.Interval != interval {
		t.Errorf("the check as it's read: %+v", read)
	}

	command := "true"
	for what, u := range map[string]alerts.CheckUpdate{
		"a command on a URL check": {Command: &command},
		"a status of 99":           {ExpectedStatus: new(99)},
		"a timeout over an hour":   {Timeout: new(2 * time.Hour), Interval: new(3 * time.Hour)},
	} {
		if _, err := e.s.UpdateCheck(asM, e.p.ID, web.ID, u); !apperr.Is(err, apperr.Validation) {
			t.Errorf("%s: %v, want a validation error", what, err)
		}
	}
	if _, err := e.s.UpdateCheck(asM, e.p.ID, web.ID, alerts.CheckUpdate{Name: new("taken")}); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("another check's name: %v, want a 409", err)
	}
	if _, err := e.s.UpdateCheck(asO, e.p.ID, web.ID, alerts.CheckUpdate{Name: new("x")}); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the operator's change: %v, want a 403", err)
	}
	if _, err := e.s.UpdateCheck(asM, e.p.ID, "01a00000-0000-7000-8000-000000000000",
		alerts.CheckUpdate{Name: new("x")}); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a check that doesn't exist: %v, want a 404", err)
	}

	// A command check: its servers, or all, and servers.exec.
	disk, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "disk", Kind: alerts.CheckCommand, Command: "df /",
		AllServers: true})
	if err != nil {
		t.Fatal(err)
	}
	servers := []string{"01a00000-0000-7000-8000-000000000001"}
	got, err = e.s.UpdateCheck(asM, e.p.ID, disk.ID, alerts.CheckUpdate{ServerIDs: &servers, NoRoot: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if got.AllServers || len(got.ServerIDs) != 1 || !got.NoRoot || got.Command != "df /" {
		t.Errorf("the command check on a server: %+v", got)
	}
	if _, err := e.s.UpdateCheck(asM, e.p.ID, disk.ID, alerts.CheckUpdate{ServerIDs: &servers,
		AllServers: new(true)}); !apperr.Is(err, apperr.Validation) {
		t.Errorf("servers and all: %v, want a validation error", err)
	}
	if _, err := e.s.UpdateCheck(asM, e.p.ID, disk.ID, alerts.CheckUpdate{URL: new("http://x/")}); !apperr.Is(err, apperr.Validation) {
		t.Errorf("a URL on a command check: %v, want a validation error", err)
	}
	checksOnly := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.AlertsRead, rbac.AlertsChecksManage)
	custom := e.w.User(t)
	e.w.Bind(t, e.p.ID, custom, checksOnly.Name)
	if _, err := e.s.UpdateCheck(testworld.As(e.ctx, custom), e.p.ID, disk.ID,
		alerts.CheckUpdate{Description: new("x")}); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("a command check's change without servers.exec: %v, want a 403", err)
	}
	e.cmd.invalid = apperr.New(apperr.Conflict, "server_exec_disabled", "off")
	if _, err := e.s.UpdateCheck(asM, e.p.ID, disk.ID, alerts.CheckUpdate{Description: new("x")}); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("a command that the commands' service refuses: %v", err)
	}
	e.cmd.invalid = nil

	check(t, "the checks' events", e.checkEvents(t), "alert_check.updated "+disk.ID, "alert_check.created "+disk.ID,
		"alert_check.updated "+web.ID, "alert_check.created "+taken.ID, "alert_check.created "+web.ID)
	events, _ := e.w.Audit.List(e.ctx, audit.Filter{ProjectID: e.p.ID, ActionPrefix: string(audit.AlertCheckUpdated)}, "", 10)
	if len(events) != 2 || !strings.Contains(string(events[1].Details), `"changed":["name","expected_status","interval_seconds","severity"]`) ||
		!strings.Contains(string(events[1].Details), `"old_name":"web"`) {
		t.Errorf("the change's event: %+v", events)
	}
}

// Run now (UI-43) makes a check due at once: it runs as it does every
// interval, and its interval starts again from that run. It takes
// alerts.checks.manage, and is audited.
func TestRunCheck(t *testing.T) {
	e := newCheckEnv(t)
	asM, asV := testworld.As(e.ctx, e.m), testworld.As(e.ctx, e.v)
	c, err := e.s.CreateCheck(asM, e.p.ID, alerts.NewCheck{Name: "ok-file", Kind: alerts.CheckCommand,
		Command: "test -f /tmp/ok", AllServers: true, Interval: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	e.advance(time.Minute)
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 1 {
		t.Fatalf("%d runs before Run now, want 1", n)
	}
	got, err := e.s.RunCheck(asM, e.p.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NextRunAt.Equal(e.now) || got.LastRunAt.IsZero() {
		t.Errorf("the check after Run now: %+v", got)
	}
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 2 {
		t.Errorf("%d runs after Run now, want 2", n)
	}
	if read, _ := e.s.GetCheck(asV, e.p.ID, c.ID); !read.NextRunAt.Equal(e.now.Add(5 * time.Minute)) {
		t.Errorf("the next run after Run now: %v", read.NextRunAt)
	}
	if _, err := e.s.RunCheck(asV, e.p.ID, c.ID); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the viewer's Run now: %v, want a 403", err)
	}
	if _, err := e.s.RunCheck(asM, e.p.ID, "01a00000-0000-7000-8000-000000000000"); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a check that doesn't exist: %v, want a 404", err)
	}
	check(t, "the checks' events", e.checkEvents(t), "alert_check.run_requested "+c.ID, "alert_check.created "+c.ID)
}

// A command check that a personal access token created runs while the
// token is active, and is skipped once it's revoked, saying why, without
// changing its alerts: a revoked token does nothing more (the user's rule
// of 2026-12-17, LATER-01). A change with a session takes it over.
func TestTokenCheckStopsWithItsToken(t *testing.T) {
	e := newCheckEnv(t)
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, slog.New(slog.DiscardHandler))
	tok, pt, err := tokens.Create(testworld.As(e.ctx, e.m), pats.NewToken{Name: "ci",
		Permissions: []string{string(rbac.AlertsChecksManage), string(rbac.ServersExec)}, ProjectIDs: []string{e.p.ID},
		ExpiresAt: time.Now().Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(e.ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.CreateCheck(testworld.AsPrincipal(e.ctx, p), e.p.ID, alerts.NewCheck{Name: "ok-file",
		Kind: alerts.CheckCommand, Command: "test -f /tmp/ok", AllServers: true, Interval: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 1 {
		t.Fatalf("the token's check ran %d times, want once", n)
	}

	if err := tokens.RevokeOwn(testworld.As(e.ctx, e.m), pt.ID); err != nil {
		t.Fatal(err)
	}
	e.advance(30 * time.Second)
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 1 {
		t.Errorf("after its token's revocation, the check ran %d times, want still once", n)
	}
	got, err := e.s.GetCheck(testworld.As(e.ctx, e.m), e.p.ID, c.ID)
	if err != nil || got.SkippedAt.IsZero() || !strings.Contains(got.SkippedReason, "was revoked") {
		t.Errorf("the skipped check = %+v, %v", got, err)
	}
	// Run now answers that it's skipped, and runs nothing.
	ran, err := e.s.RunCheck(testworld.As(e.ctx, e.m), e.p.ID, c.ID)
	if err != nil || !strings.Contains(ran.SkippedReason, "was revoked") {
		t.Errorf("run now of the skipped check = %+v, %v", ran, err)
	}
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 1 {
		t.Errorf("run now of the skipped check ran it: %d runs", n)
	}

	// A session's change takes it over: it runs again, and isn't skipped.
	if _, err := e.s.UpdateCheck(testworld.As(e.ctx, e.m), e.p.ID, c.ID, alerts.CheckUpdate{Description: new("taken over")}); err != nil {
		t.Fatal(err)
	}
	e.s.RunDueChecks(e.ctx)
	if n := e.cmd.runs.Load(); n != 2 {
		t.Errorf("after a session's change, the check ran %d times, want twice", n)
	}
	if got, err := e.s.GetCheck(testworld.As(e.ctx, e.m), e.p.ID, c.ID); err != nil || got.SkippedReason != "" {
		t.Errorf("the check taken over = %+v, %v", got, err)
	}
}
