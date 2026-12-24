package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/jobs"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// fakeRuns stands in for the runs: Validate returns validateErr, or the
// playbook as the database has it, and each Create the next of results, nil
// for a run of the playbook as the database has it then, created in a
// transaction that runs the run's InTx, or a start when they're used up.
// before, when it's set, runs in Create before its transaction, as the
// world changes during a tick, and after once Create has created a run.
// duringValidate runs in Validate.
type fakeRuns struct {
	db             *store.DB
	mu             sync.Mutex
	validateErr    error
	results        []error
	calls          []runCall
	before, after  func()
	duringValidate func()
}

// runCall is a call of Create: its principal and its run.
type runCall struct {
	principal request.Principal
	projectID string
	nr        playbookruns.NewRun
	extraVars string
	runID     string
}

// playbook returns the playbook of the run as the database has it.
func (f *fakeRuns) playbook(ctx context.Context, projectID string, nr playbookruns.NewRun) playbookruns.PlaybookRef {
	ref := playbookruns.PlaybookRef{ID: nr.PlaybookID, PlatformID: nr.PlatformPlaybookID, BuiltinKey: nr.Builtin}
	switch {
	case nr.Builtin != "":
		if b, err := builtins.Default().Get(nr.Builtin); err == nil {
			ref.ContentHash = b.ContentHash
		}
	case nr.PlaybookID != "":
		if row, err := f.db.Read().GetPlaybookPin(ctx, queries.GetPlaybookPinParams{ProjectID: projectID, ID: nr.PlaybookID}); err == nil {
			ref.ContentHash, ref.Version = row.ContentHash, row.Version
		}
	}
	return ref
}

func (f *fakeRuns) Validate(ctx context.Context, projectID string, nr playbookruns.NewRun) (playbookruns.PlaybookRef, error) {
	f.mu.Lock()
	during, err := f.duringValidate, f.validateErr
	f.mu.Unlock()
	if during != nil {
		during()
	}
	if err != nil {
		return playbookruns.PlaybookRef{}, err
	}
	return f.playbook(ctx, projectID, nr), nil
}

func (f *fakeRuns) Create(ctx context.Context, projectID string, nr playbookruns.NewRun) (playbookruns.Run, error) {
	f.mu.Lock()
	before, after := f.before, f.after
	var err error
	if len(f.results) > 0 {
		err, f.results = f.results[0], f.results[1:]
	}
	f.mu.Unlock()
	if before != nil {
		before()
	}
	c := runCall{principal: request.FromContext(ctx).Principal, projectID: projectID, nr: nr, extraVars: string(nr.ExtraVars)}
	run := playbookruns.Run{ID: ids.New(), ProjectID: projectID, Playbook: f.playbook(ctx, projectID, nr),
		Job: &playbookruns.JobRef{ID: nr.JobID}}
	if err == nil && nr.InTx != nil {
		err = f.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error { return nr.InTx(ctx, q, run) })
	}
	if err == nil {
		c.runID = run.ID
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if err != nil {
		return playbookruns.Run{}, err
	}
	if after != nil {
		after()
	}
	return run, nil
}

// then queues the outcomes of the next calls of Create.
func (f *fakeRuns) then(errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results = append(f.results, errs...)
}

// started returns the calls of Create that started a run.
func (f *fakeRuns) started() []runCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runCall
	for _, c := range f.calls {
		if c.runID != "" {
			out = append(out, c)
		}
	}
	return out
}

// count returns how many times Create was called.
func (f *fakeRuns) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeAlerts records what the jobs tell the alerts.
type fakeAlerts struct {
	mu   sync.Mutex
	told []string
}

func (a *fakeAlerts) JobNotStarted(_, jobID, _, summary string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.told = append(a.told, "fire "+jobID+" "+summary)
}

func (a *fakeAlerts) JobResolved(_, jobID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.told = append(a.told, "resolve "+jobID)
}

// take returns what the alerts were told since the last take.
func (a *fakeAlerts) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.told
	a.told = nil
	return out
}

// clock is the tests' clock, which they set.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// winter is the tests' first now: 2026-12-21 10:00 UTC, 11:00 in Sarajevo.
var winter = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

// env is a project, with a playbook, its creator (the owner role), a
// maintainer, an operator and a viewer, and the jobs' service with fake
// runs and alerts.
type env struct {
	t                         *testing.T
	w                         *testworld.World
	s                         *jobs.Service
	runs                      *fakeRuns
	alerts                    *fakeAlerts
	clock                     *clock
	p, pb                     string
	creator, maint, op, viewr users.User
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	e := &env{t: t, w: w, runs: &fakeRuns{db: w.DB}, alerts: &fakeAlerts{}, clock: &clock{now: winter}}
	e.creator = w.User(t)
	e.p = w.Project(t, e.creator)
	e.maint, e.op, e.viewr = w.User(t), w.User(t), w.User(t)
	w.Bind(t, e.p, e.maint, rbac.MaintainerRole)
	w.Bind(t, e.p, e.op, rbac.OperatorRole)
	w.Bind(t, e.p, e.viewr, rbac.ViewerRole)
	e.pb = e.playbook("backup")
	e.s = e.newService()
	return e
}

// newService returns a service of the jobs in the env's world, as after a
// restart.
func (e *env) newService() *jobs.Service {
	s := jobs.New(jobs.Deps{
		DB: e.w.DB, RBAC: e.w.RBAC, Keyring: e.w.Keyring, Runs: e.runs, Builtins: builtins.Default(), Audit: e.w.Audit,
		Alerts: e.alerts, Log: slog.New(slog.DiscardHandler),
	})
	jobs.SetNow(s, e.clock.Now)
	return s
}

// playbook stores a playbook of the project, and returns its ID.
func (e *env) playbook(name string) string {
	e.t.Helper()
	id := ids.New()
	err := e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		_, err := q.CreatePlaybook(ctx, queries.CreatePlaybookParams{
			ID: id, ProjectID: e.p, Name: name, Content: "- hosts: all\n  tasks: []\n", ContentHash: strings.Repeat("a", 64),
			CreatedAt: now, CreatedBy: e.creator.ID, UpdatedAt: now, UpdatedBy: e.creator.ID,
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// as returns a context of the user's request.
func (e *env) as(u users.User) context.Context {
	return testworld.As(e.t.Context(), u)
}

// create creates a job as the maintainer, of the env's playbook unless nj
// names one, and fails the test when it fails.
func (e *env) create(nj jobs.NewJob) jobs.Job {
	e.t.Helper()
	return e.createAs(e.as(e.maint), nj)
}

func (e *env) createAs(ctx context.Context, nj jobs.NewJob) jobs.Job {
	e.t.Helper()
	if nj.PlaybookID == "" && nj.PlatformPlaybookID == "" && nj.BuiltinKey == "" {
		nj.PlaybookID = e.pb
	}
	j, err := e.s.Create(ctx, e.p, nj)
	if err != nil {
		e.t.Fatal(err)
	}
	return j
}

// get reads the job as the project's creator.
func (e *env) get(id string) jobs.Job {
	e.t.Helper()
	j, err := e.s.Get(e.as(e.creator), e.p, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return j
}

// fireAt fires the jobs that are due at the time.
func (e *env) fireAt(t time.Time) {
	e.clock.set(t)
	jobs.FireDue(e.t.Context(), e.s)
}

// events returns the project's job.* events, oldest first, each as
// "<action> <actor type> <details>".
func (e *env) events() []string {
	e.t.Helper()
	list, err := e.w.Audit.List(e.t.Context(), audit.Filter{ProjectID: e.p, ActionPrefix: "job."}, "", 200)
	if err != nil {
		e.t.Fatal(err)
	}
	out := make([]string, len(list))
	for i, ev := range list {
		out[len(list)-1-i] = string(ev.Action) + " " + string(ev.Actor.Type) + " " + string(ev.Details)
	}
	return out
}

// code returns the code of an application error, or its text.
func code(err error) string {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// A schedule is 5 fields or one of five descriptors, in an IANA time zone,
// and nothing else.
func TestParseSchedule(t *testing.T) {
	for _, spec := range []string{"0 2 * * *", "*/5 * * * *", "0 2 * * 1-5", "@hourly", "@daily", "@weekly", "@monthly",
		"@yearly", "  15 3 1 * *  "} {
		if _, err := jobs.ParseSchedule(spec, ""); err != nil {
			t.Errorf("%q: %v", spec, err)
		}
	}
	for _, spec := range []string{"", "61 * * * *", "* * * * * *", "0 2 * *", "@every 1h", "@reboot", "@annually",
		"@midnight", "TZ=UTC 0 2 * * *", "CRON_TZ=Europe/Sarajevo 0 2 * * *", "0 0 30 2 *", "nonsense"} {
		if _, err := jobs.ParseSchedule(spec, "UTC"); code(err) != jobs.CodeScheduleInvalid {
			t.Errorf("%q: %v, want %s", spec, err, jobs.CodeScheduleInvalid)
		}
	}
	for _, zone := range []string{"Mars/Base", "Local", "../etc/passwd", "/etc/localtime", "Europe/", "utc "} {
		if _, err := jobs.ParseSchedule("0 2 * * *", zone); code(err) != jobs.CodeTimeZoneInvalid {
			t.Errorf("%q: %v, want %s", zone, err, jobs.CodeTimeZoneInvalid)
		}
	}
	s, err := jobs.ParseSchedule("0 2 * * *", "")
	if err != nil || s.Location.String() != "UTC" {
		t.Fatalf("the default time zone: %v, %v", s.Location, err)
	}
	if got := s.NextN(winter, 2); !slices.Equal(got, []time.Time{
		time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC), time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC),
	}) {
		t.Errorf("the next times in UTC: %v", got)
	}
}

// A clock change, as the docs say, "skip it, double never" (the user's
// decision of 2026-12-21): in Europe/Sarajevo, clocks go forward from 02:00
// to 03:00 on 2026-03-29, and back from 03:00 to 02:00 on 2026-10-25. A
// daily time that the change skips comes once, right after the jump, at
// 03:00; one that it repeats comes once, the first time; an hourly job runs
// once for each wall-clock hour, 23 times on the short day and 24 on the
// long one; and a time outside 02:00 to 03:00 comes once a day, at its
// wall-clock time. A preview shows the same times.
//
// Australia/Lord_Howe changes its clock by half an hour (#231): forward
// from 02:00 to 02:30 on 2026-10-04, and back from 02:00 to 01:30 on
// 2026-04-05, so robfig/cron's hour-by-hour stepping alone named 02:30
// after 01:30 on the night of the change, and skipped a day of 00:00, 02:00
// and 03:00 around each.
func TestScheduleDaylightSaving(t *testing.T) {
	parse := func(spec, zone string) jobs.Schedule {
		t.Helper()
		s, err := jobs.ParseSchedule(spec, zone)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const sarajevo, lordHowe = "Europe/Sarajevo", "Australia/Lord_Howe"
	utc := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
	}
	tests := []struct {
		what, spec, zone string
		from             time.Time
		want             []time.Time
	}{
		{"02:30 comes at 03:00, right after the jump, on the day that clocks go forward", "30 2 * * *", sarajevo,
			utc(3, 27, 12, 0), []time.Time{utc(3, 28, 1, 30), utc(3, 29, 1, 0), utc(3, 30, 0, 30), utc(3, 31, 0, 30)}},
		{"02:00 comes at 03:00 too", "0 2 * * *", sarajevo, utc(3, 27, 12, 0),
			[]time.Time{utc(3, 28, 1, 0), utc(3, 29, 1, 0), utc(3, 30, 0, 0)}},
		{"02:30 comes once on the day that clocks go back, the first time", "30 2 * * *", sarajevo, utc(10, 24, 12, 0),
			[]time.Time{utc(10, 25, 0, 30), utc(10, 26, 1, 30), utc(10, 27, 1, 30)}},
		{"02:00 comes once too", "0 2 * * *", sarajevo, utc(10, 24, 12, 0),
			[]time.Time{utc(10, 25, 0, 0), utc(10, 26, 1, 0)}},
		{"04:00 comes once a day, at 04:00 local time", "0 4 * * *", sarajevo, utc(10, 24, 12, 0),
			[]time.Time{utc(10, 25, 3, 0), utc(10, 26, 3, 0)}},
		{"04:00 across the spring change", "0 4 * * *", sarajevo, utc(3, 28, 12, 0),
			[]time.Time{utc(3, 29, 2, 0), utc(3, 30, 2, 0)}},
		{"every 30 minutes across the autumn change: the repeated hour is skipped", "*/30 * * * *", sarajevo,
			utc(10, 24, 23, 45), []time.Time{utc(10, 25, 0, 0), utc(10, 25, 0, 30), utc(10, 25, 2, 0)}},
		{"every 30 minutes across the spring change: 02:00 and 02:30 come once, at 03:00", "*/30 * * * *", sarajevo,
			utc(3, 28, 23, 45), []time.Time{utc(3, 29, 0, 0), utc(3, 29, 0, 30), utc(3, 29, 1, 0), utc(3, 29, 1, 30)}},

		// Lord Howe is 10:30 ahead of UTC in its winter, and 11:00 in its
		// summer.
		{"01:30 comes once on the night that clocks go forward half an hour, not again at 02:30", "30 1 * * *", lordHowe,
			utc(10, 2, 12, 0), []time.Time{utc(10, 2, 15, 0), utc(10, 3, 15, 0), utc(10, 4, 14, 30), utc(10, 5, 14, 30)}},
		{"02:00 comes at 02:30, right after the half-hour jump", "0 2 * * *", lordHowe,
			utc(10, 2, 12, 0), []time.Time{utc(10, 2, 15, 30), utc(10, 3, 15, 30), utc(10, 4, 15, 0)}},
		{"02:15 comes at 02:30 too, and 02:30 itself once", "15,30 2 * * *", lordHowe,
			utc(10, 3, 12, 0), []time.Time{utc(10, 3, 15, 30), utc(10, 4, 15, 15), utc(10, 4, 15, 30)}},
		{"00:00 and 03:00 come each day across the forward change", "0 0,3 * * *", lordHowe,
			utc(10, 2, 12, 0), []time.Time{utc(10, 2, 13, 30), utc(10, 2, 16, 30), utc(10, 3, 13, 30), utc(10, 3, 16, 0),
				utc(10, 4, 13, 0), utc(10, 4, 16, 0)}},
		{"01:30 comes once on the night that clocks go back half an hour, the first time", "30 1 * * *", lordHowe,
			utc(4, 3, 12, 0), []time.Time{utc(4, 3, 14, 30), utc(4, 4, 14, 30), utc(4, 5, 15, 0)}},
		{"02:00 comes on the night that clocks go back, after the repeated half hour", "0 2 * * *", lordHowe,
			utc(4, 3, 12, 0), []time.Time{utc(4, 3, 15, 0), utc(4, 4, 15, 30), utc(4, 5, 15, 30)}},
		{"00:00 and 03:00 come each day across the backward change", "0 0,3 * * *", lordHowe,
			utc(4, 3, 12, 0), []time.Time{utc(4, 3, 13, 0), utc(4, 3, 16, 0), utc(4, 4, 13, 0), utc(4, 4, 16, 30),
				utc(4, 5, 13, 30)}},
		{"every 15 minutes across the backward change: the repeated half hour comes once", "*/15 * * * *", lordHowe,
			utc(4, 4, 14, 20), []time.Time{utc(4, 4, 14, 30), utc(4, 4, 14, 45), utc(4, 4, 15, 30), utc(4, 4, 15, 45)}},
	}
	for _, tt := range tests {
		if got := parse(tt.spec, tt.zone).NextN(tt.from, len(tt.want)); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.what, got, tt.want)
		}
	}

	// One run each night of the changes, of a daily job at each time of
	// the night, each at its own wall-clock time or right after the jump,
	// and one run of each wall-clock hour of an hourly job: in Sarajevo, 23
	// on the short day and 24 on the long one; in Lord Howe, whose changes
	// skip and repeat half an hour, 24 on both, and 47 and 48 runs of a job
	// of every 30 minutes.
	for _, day := range []struct {
		zone              string
		month             time.Month
		day               int
		hourly, halfHours int
	}{
		{sarajevo, 3, 29, 23, 46},
		{sarajevo, 10, 25, 24, 48},
		{lordHowe, 4, 5, 24, 48},
		{lordHowe, 10, 4, 24, 47},
	} {
		loc, err := time.LoadLocation(day.zone)
		if err != nil {
			t.Fatal(err)
		}
		from := time.Date(2026, day.month, day.day, 0, 0, 0, 0, loc)
		to := from.AddDate(0, 0, 1)
		on := fmt.Sprintf("%s on 2026-%02d-%02d", day.zone, day.month, day.day)
		times := func(spec string) []time.Time {
			s := parse(spec, day.zone)
			var out []time.Time
			for at := s.Next(from.Add(-time.Second)); !at.IsZero() && at.Before(to); at = s.Next(at) {
				out = append(out, at)
			}
			return out
		}
		for _, hm := range []string{"0 0", "0 1", "30 1", "45 1", "0 2", "15 2", "30 2", "59 2", "0 3", "30 3"} {
			got := times(hm + " * * *")
			if len(got) != 1 {
				t.Errorf("a daily job at %s, in %s: %v, want 1 run", hm, on, got)
				continue
			}
			var minute, hour int
			if _, err := fmt.Sscanf(hm, "%d %d", &minute, &hour); err != nil {
				t.Fatal(err)
			}
			// At its wall-clock time, or, when the change skipped it, at
			// the jump, within the hour after it.
			local := got[0].In(loc)
			wall := local.Hour()*60 + local.Minute()
			if want := hour*60 + minute; wall != want && (wall < want || wall > want+60 || local.Second() != 0) {
				t.Errorf("a daily job at %s, in %s: at %s", hm, on, local)
			}
		}
		if n := len(times("0 * * * *")); n != day.hourly {
			t.Errorf("an hourly job, in %s: %d runs, want %d", on, n, day.hourly)
		}
		if n := len(times("*/30 * * * *")); n != day.halfHours {
			t.Errorf("a job of every 30 minutes, in %s: %d runs, want %d", on, n, day.halfHours)
		}
	}
}

// A job is created as its owner, the maintainer: its next time is its
// schedule's, in its time zone, its extra vars sealed, and its values shown
// to holders of jobs.manage alone.
func TestCreate(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Description: "The *backup*.", Schedule: "0 2 * * *",
		TimeZone: "Europe/Sarajevo", ExtraVars: []byte(`{"target": "s3://bucket-of-secrets", "retain_days": 7}`)})
	if want := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC); !j.NextRunAt.Equal(want) {
		t.Errorf("next_run_at %s, want %s: 02:00 in Sarajevo, in winter", j.NextRunAt, want)
	}
	if j.OwnerID != e.maint.ID || j.OwnerEmail != e.maint.Email || j.Paused() || j.Playbook.Kind != jobs.KindProject ||
		j.Playbook.ID != e.pb || j.Playbook.Name != "backup" || j.Mode != "run" || j.TimeZone != "Europe/Sarajevo" {
		t.Errorf("the job: %+v", j)
	}
	if len(j.NextRuns) != jobs.PreviewCount || !j.NextRuns[0].Equal(j.NextRunAt) {
		t.Errorf("next_runs %v", j.NextRuns)
	}
	if !slices.Equal(j.ExtraVarKeys, []string{"retain_days", "target"}) {
		t.Errorf("extra_var_keys %v", j.ExtraVarKeys)
	}

	// Sealed at rest, for the row: the value isn't in the database.
	row, err := e.w.DB.Read().GetJob(t.Context(), queries.GetJobParams{ProjectID: e.p, ID: j.ID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Job.ExtraVars), "bucket-of-secrets") || len(row.Job.ExtraVars) == 0 {
		t.Errorf("the extra vars aren't sealed: %q", row.Job.ExtraVars)
	}

	// Values for jobs.manage alone.
	for _, u := range []users.User{e.maint, e.creator} {
		got, err := e.s.Get(e.as(u), e.p, j.ID)
		if err != nil || !strings.Contains(string(got.ExtraVars), "bucket-of-secrets") {
			t.Errorf("a manager's job has extra vars %q, %v", got.ExtraVars, err)
		}
	}
	for _, u := range []users.User{e.op, e.viewr} {
		got, err := e.s.Get(e.as(u), e.p, j.ID)
		if err != nil || got.ExtraVars != nil || !slices.Equal(got.ExtraVarKeys, []string{"retain_days", "target"}) {
			t.Errorf("a reader's job has extra vars %q, keys %v, %v", got.ExtraVars, got.ExtraVarKeys, err)
		}
	}
	list, err := e.s.List(e.as(e.maint), e.p, jobs.Filter{}, "", 10)
	if err != nil || len(list) != 1 || list[0].ExtraVars != nil {
		t.Errorf("the list: %+v, %v", list, err)
	}
	// A token whose limits leave out jobs.manage doesn't see them either.
	tok := testworld.AsToken(t.Context(), e.maint, []rbac.Permission{rbac.JobsRead}, e.p)
	if got, err := e.s.Get(tok, e.p, j.ID); err != nil || got.ExtraVars != nil {
		t.Errorf("a token of jobs.read's job has extra vars %q, %v", got.ExtraVars, err)
	}
	for _, ev := range e.events() {
		if strings.Contains(ev, "bucket-of-secrets") {
			t.Errorf("an event has a value of the extra vars: %s", ev)
		}
	}
	if ev := e.events(); len(ev) != 1 || !strings.HasPrefix(ev[0], "job.created user ") ||
		!strings.Contains(ev[0], `"extra_var_keys":["retain_days","target"]`) {
		t.Errorf("the events: %v", ev)
	}
}

// A creation's refusals: its own fields' codes, the start's errors as they
// are, the playbook's builtin as builtin_key, and its permissions.
func TestCreateRefused(t *testing.T) {
	e := newEnv(t)
	e.create(jobs.NewJob{Name: "nightly", Schedule: "@daily"})
	tests := []struct {
		what string
		ctx  context.Context
		nj   jobs.NewJob
		want string
	}{
		{"a name that's taken", e.as(e.maint), jobs.NewJob{Name: "nightly", Schedule: "@daily"}, "job_name_taken"},
		{"a name that isn't a label", e.as(e.maint), jobs.NewJob{Name: "Night_ly", Schedule: "@daily"}, "validation_failed"},
		{"61 minutes", e.as(e.maint), jobs.NewJob{Name: "a", Schedule: "61 * * * *"}, jobs.CodeScheduleInvalid},
		{"no such zone", e.as(e.maint), jobs.NewJob{Name: "a", Schedule: "@daily", TimeZone: "Mars/Base"}, jobs.CodeTimeZoneInvalid},
		{"the viewer", e.as(e.viewr), jobs.NewJob{Name: "a", Schedule: "@daily"}, rbac.CodePermissionDenied},
		{"the operator", e.as(e.op), jobs.NewJob{Name: "a", Schedule: "@daily"}, rbac.CodePermissionDenied},
		{"jobs.manage without playbook_runs.execute",
			testworld.AsToken(t.Context(), e.maint, []rbac.Permission{rbac.JobsManage}, e.p),
			jobs.NewJob{Name: "a", Schedule: "@daily"}, rbac.CodePermissionDenied},
	}
	for _, tt := range tests {
		if tt.nj.PlaybookID == "" {
			tt.nj.PlaybookID = e.pb
		}
		if _, err := e.s.Create(tt.ctx, e.p, tt.nj); code(err) != tt.want {
			t.Errorf("%s: %v, want %s", tt.what, err, tt.want)
		}
	}

	e.runs.validateErr = apperr.New(apperr.Validation, "variables_missing", "the variables are missing").
		WithDetails(apperr.Detail{Location: "variables[0].name", Message: "GONE"})
	if _, err := e.s.Create(e.as(e.maint), e.p, jobs.NewJob{Name: "a", PlaybookID: e.pb, Schedule: "@daily"}); code(err) != "variables_missing" {
		t.Errorf("a missing variable: %v", err)
	}
	e.runs.validateErr = apperr.New(apperr.NotFound, "builtin_playbook_not_found", "no such built-in").
		WithDetails(apperr.Detail{Location: "body.builtin", Message: "isn't a built-in playbook"})
	_, err := e.s.Create(e.as(e.maint), e.p, jobs.NewJob{Name: "a", BuiltinKey: "nope", Schedule: "@daily"})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Details[0].Location != "body.builtin_key" {
		t.Errorf("a built-in that isn't: %#v", err)
	}
	e.runs.validateErr = nil

	// 50 jobs at most.
	for i := 1; i < jobs.MaxJobs; i++ {
		e.create(jobs.NewJob{Name: fmt.Sprintf("j%d", i), Schedule: "@daily"})
	}
	if _, err := e.s.Create(e.as(e.maint), e.p, jobs.NewJob{Name: "one-more", PlaybookID: e.pb, Schedule: "@daily"}); code(err) != "job_limit_reached" {
		t.Errorf("the 51st job: %v", err)
	}
}

// A due job starts a run as its owner, with its body and its job_id, once:
// its next time is the schedule's next after now.
func TestFireStarts(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *", TimeZone: "Europe/Sarajevo",
		ExtraVars: []byte(`{"retain_days": 7}`), ServerIDs: []string{"s1"}})
	e.fireAt(winter.Add(time.Hour))
	if e.runs.count() != 0 {
		t.Fatal("a job fired before its time")
	}
	due := time.Date(2026, 12, 22, 1, 0, 3, 0, time.UTC)
	e.fireAt(due)
	e.fireAt(due.Add(10 * time.Second))
	started := e.runs.started()
	if len(started) != 1 {
		t.Fatalf("%d runs, want 1", len(started))
	}
	c := started[0]
	if c.principal.Kind != request.User || c.principal.ID != e.maint.ID || c.principal.Email != e.maint.Email ||
		c.principal.Token != nil || c.projectID != e.p || c.nr.JobID != j.ID || c.nr.PlaybookID != e.pb ||
		c.extraVars != `{"retain_days": 7}` || !slices.Equal(c.nr.ServerIDs, []string{"s1"}) || c.nr.Mode != "run" ||
		!c.nr.Scheduled {
		t.Errorf("the run: %+v", c)
	}
	got := e.get(j.ID)
	if got.LastFire == nil || got.LastFire.Outcome != jobs.Started || got.LastFire.RunID != c.runID ||
		!got.LastFire.At.Equal(due) || got.LastFire.ErrorCode != "" {
		t.Errorf("the last fire: %+v", got.LastFire)
	}
	if want := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC); !got.NextRunAt.Equal(want) {
		t.Errorf("next_run_at %s, want %s", got.NextRunAt, want)
	}
	if told := e.alerts.take(); !slices.Equal(told, []string{"resolve " + j.ID}) {
		t.Errorf("the alerts were told %v", told)
	}
}

// Late is fine, double never: while a run of its playbook is in flight, a
// job waits, without moving its next time, and tries again each tick; once
// its run starts, its next time is counted from then, so the times that
// passed meanwhile are skipped, not stacked. Waiting raises no alert.
func TestFireWaits(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "hourly", Schedule: "0 * * * *"})
	inFlight := apperr.New(apperr.Conflict, playbookruns.CodeInProgress, "this playbook has a run queued or running").
		WithDetails(apperr.Detail{Location: "run_id", Message: "run-in-flight"})
	e.runs.then(inFlight, inFlight)

	e.fireAt(time.Date(2026, 12, 21, 11, 0, 5, 0, time.UTC))
	got := e.get(j.ID)
	due := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	if got.LastFire == nil || got.LastFire.Outcome != jobs.Waiting || got.LastFire.RunID != "run-in-flight" ||
		!got.NextRunAt.Equal(due) {
		t.Fatalf("a waiting job: %+v, next %s", got.LastFire, got.NextRunAt)
	}
	// 12:00 passes while it waits.
	e.fireAt(time.Date(2026, 12, 21, 12, 30, 0, 0, time.UTC))
	if got := e.get(j.ID); got.LastFire.Outcome != jobs.Waiting || !got.NextRunAt.Equal(due) {
		t.Fatalf("still waiting: %+v, next %s", got.LastFire, got.NextRunAt)
	}
	// The run in flight ended: the job starts once, at 13:05, and goes on at
	// 14:00, not at 12:00 and 13:00.
	start := time.Date(2026, 12, 21, 13, 5, 0, 0, time.UTC)
	e.fireAt(start)
	e.fireAt(start.Add(15 * time.Second))
	if n, calls := len(e.runs.started()), e.runs.count(); n != 1 || calls != 3 {
		t.Errorf("%d runs started of %d starts, want 1 of 3", n, calls)
	}
	got = e.get(j.ID)
	if got.LastFire.Outcome != jobs.Started || !got.NextRunAt.Equal(time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("the job after its late start: %+v, next %s", got.LastFire, got.NextRunAt)
	}
	if told := e.alerts.take(); !slices.Equal(told, []string{"resolve " + j.ID}) {
		t.Errorf("the alerts were told %v: waiting raises nothing", told)
	}
}

// A refused fire records its code and message, moves on to the next time,
// records job.fire_refused by the system, and fires job_not_started; the
// next started run resolves it.
func TestFireRefused(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	e.runs.then(apperr.New(apperr.Validation, "variables_missing",
		"the playbook references variables that neither the project nor the platform has").
		WithDetails(apperr.Detail{Location: "variables[0].name", Message: "S3_KEY"}))
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	got := e.get(j.ID)
	if got.LastFire == nil || got.LastFire.Outcome != jobs.Refused || got.LastFire.ErrorCode != "variables_missing" ||
		got.LastFire.ErrorMessage == "" || got.LastFire.RunID != "" ||
		!got.NextRunAt.Equal(time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)) || got.Paused() {
		t.Errorf("a refused job: %+v, next %s", got.LastFire, got.NextRunAt)
	}
	told := e.alerts.take()
	if len(told) != 1 || !strings.HasPrefix(told[0], "fire "+j.ID+" Job nightly didn't start a run (variables_missing)") {
		t.Errorf("the alerts were told %v", told)
	}
	if ev := e.events(); len(ev) != 2 || ev[1] != `job.fire_refused system {"code":"variables_missing","name":"nightly"}` {
		t.Errorf("the events: %v", ev)
	}
	e.fireAt(time.Date(2026, 12, 23, 2, 0, 1, 0, time.UTC))
	if told := e.alerts.take(); !slices.Equal(told, []string{"resolve " + j.ID}) {
		t.Errorf("the next started run told the alerts %v", told)
	}
}

// A job saved before RUN-12, whose extra vars hold a template, which a run
// refuses now, is refused when it fires, with extra_vars_templated, which
// job_not_started tells, and keeps its extra vars as they were: nothing
// changes them silently.
func TestFireTemplatedExtraVars(t *testing.T) {
	e := newEnv(t)
	const saved = `{"retain_days": "{{ 3 + 4 }}"}`
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *", ExtraVars: []byte(saved)})
	e.runs.then(apperr.New(apperr.Validation, playbookruns.CodeExtraVarsTemplated,
		"a run's extra vars are plain text, never templates").
		WithDetails(apperr.Detail{Location: "body.extra_vars.retain_days", Message: "holds {{, {% or {#, or starts with #jinja2:"}))
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	got, err := e.s.Get(e.as(e.creator), e.p, j.ID)
	if err != nil || got.LastFire == nil || got.LastFire.Outcome != jobs.Refused ||
		got.LastFire.ErrorCode != playbookruns.CodeExtraVarsTemplated || got.Paused() {
		t.Fatalf("the job is %+v, %v", got.LastFire, err)
	}
	if calls := e.runs.count(); calls != 1 || e.runs.calls[0].extraVars != saved {
		t.Errorf("the fire sent %d runs, with %q; want its saved extra vars as they are", calls, e.runs.calls[0].extraVars)
	}
	if string(got.ExtraVars) != saved {
		t.Errorf("the job's extra vars are now %q, want %q", got.ExtraVars, saved)
	}
	if told := e.alerts.take(); len(told) != 1 ||
		!strings.HasPrefix(told[0], "fire "+j.ID+" Job nightly didn't start a run (extra_vars_templated)") {
		t.Errorf("the alerts were told %v", told)
	}
}

// A job whose owner lost a permission pauses with permission_lost at its
// next fire, starts no run, and fires job_not_started; a resume by someone
// who holds them takes it over, and resolves it.
func TestFirePermissionLost(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	e.w.Unbind(t, e.p, e.maint, rbac.MaintainerRole)
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	if e.runs.count() != 0 {
		t.Error("a job whose owner lost a permission started a run")
	}
	got := e.get(j.ID)
	if !got.Paused() || got.PausedReason != jobs.PermissionLost || got.PausedBy != "" || !got.NextRunAt.IsZero() {
		t.Errorf("the job: paused %v for %q by %q, next %s", got.PausedAt, got.PausedReason, got.PausedBy, got.NextRunAt)
	}
	told := e.alerts.take()
	if len(told) != 1 || !strings.Contains(told[0], "paused (permission_lost)") || !strings.Contains(told[0], "jobs.manage") {
		t.Errorf("the alerts were told %v", told)
	}
	if ev := e.events(); len(ev) != 2 || !strings.HasPrefix(ev[1], "job.paused system ") ||
		!strings.Contains(ev[1], `"reason":"permission_lost"`) {
		t.Errorf("the events: %v", ev)
	}
	// It stays paused, and fires no more.
	e.fireAt(time.Date(2026, 12, 23, 2, 0, 1, 0, time.UTC))
	if e.runs.count() != 0 || len(e.alerts.take()) != 0 {
		t.Error("a paused job fired")
	}

	resumed, err := e.s.Resume(e.as(e.creator), e.p, j.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Paused() || resumed.OwnerID != e.creator.ID || resumed.PausedReason != "" ||
		!resumed.NextRunAt.Equal(time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("the resumed job: %+v", resumed)
	}
	if told := e.alerts.take(); !slices.Equal(told, []string{"resolve " + j.ID}) {
		t.Errorf("the resume told the alerts %v", told)
	}
	e.fireAt(time.Date(2026, 12, 24, 2, 0, 1, 0, time.UTC))
	if started := e.runs.started(); len(started) != 1 || started[0].principal.ID != e.creator.ID {
		t.Errorf("the runs after the takeover: %+v", started)
	}
}

// A start that refuses the owner, as one who lost a permission between the
// check and the start, pauses the job with permission_lost too.
func TestFireForbidden(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	// Another 403 is a refusal of the run, with its code.
	e.runs.then(apperr.New(apperr.Forbidden, "forbidden", "the operation isn't available"))
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	if got := e.get(j.ID); got.Paused() || got.LastFire == nil || got.LastFire.Outcome != jobs.Refused ||
		got.LastFire.ErrorCode != "forbidden" {
		t.Errorf("the job after another 403: %+v", got.LastFire)
	}
	e.runs.then(apperr.New(apperr.Forbidden, rbac.CodePermissionDenied, "the operation requires the permission servers.update"))
	e.fireAt(time.Date(2026, 12, 23, 2, 0, 1, 0, time.UTC))
	if got := e.get(j.ID); got.PausedReason != jobs.PermissionLost {
		t.Errorf("the job: %+v", got)
	}
}

// A job set up with a personal access token runs within its limits, and
// pauses with token_ended once the token is revoked.
func TestFireTokenEnded(t *testing.T) {
	e := newEnv(t)
	patID := ids.New()
	perms := []string{string(rbac.JobsManage), string(rbac.JobsRead), string(rbac.PlaybookRunsExecute),
		string(rbac.PlaybooksRead)}
	slices.Sort(perms)
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		raw, _ := json.Marshal(perms)
		_, err := q.CreatePersonalAccessToken(ctx, queries.CreatePersonalAccessTokenParams{
			ID: patID, UserID: e.maint.ID, Name: "ci", TokenHash: strings.Repeat("a", 64), Permissions: string(raw),
			ProjectIDs: `["` + e.p + `"]`, ExpiresAt: store.TimeToDB(winter.Add(30 * 24 * time.Hour)),
			CreatedAt: store.TimeToDB(winter),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testworld.AsPrincipal(t.Context(), request.Principal{
		Kind: request.User, ID: e.maint.ID, Email: e.maint.Email, Method: request.MethodPAT,
		Token: &request.Token{ID: patID, Permissions: perms, ProjectIDs: []string{e.p}, ExpiresAt: winter.Add(time.Hour)},
	})
	j := e.createAs(ctx, jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})

	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	started := e.runs.started()
	if len(started) != 1 || started[0].principal.Token == nil || started[0].principal.Token.ID != patID ||
		!slices.Equal(started[0].principal.Token.Permissions, perms) || started[0].principal.Method != request.MethodPAT {
		t.Fatalf("the run with the token: %+v", started)
	}

	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.RevokePersonalAccessToken(ctx, queries.RevokePersonalAccessTokenParams{
			Now: store.TimeToDB(winter.Add(2 * time.Hour)), Reason: "revoked_by_user", ID: patID, UserID: e.maint.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.fireAt(time.Date(2026, 12, 23, 2, 0, 1, 0, time.UTC))
	if got := e.get(j.ID); got.PausedReason != jobs.TokenEnded || e.runs.count() != 1 {
		t.Errorf("the job after its token's revocation: %+v, %d starts", got, e.runs.count())
	}
	if told := e.alerts.take(); len(told) != 2 || !strings.Contains(told[1], "paused (token_ended)") {
		t.Errorf("the alerts were told %v", told)
	}
}

// After a restart, a job whose time passed while the master was down fires
// once, then counts on from then.
func TestFireAfterRestart(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "hourly", Schedule: "0 * * * *"})
	// The master was down for three days.
	e.s = e.newService()
	back := winter.Add(72*time.Hour + 20*time.Minute)
	e.fireAt(back)
	e.fireAt(back.Add(15 * time.Second))
	if n := len(e.runs.started()); n != 1 {
		t.Errorf("%d runs after the restart, want 1", n)
	}
	if got := e.get(j.ID); !got.NextRunAt.Equal(winter.Add(73 * time.Hour)) {
		t.Errorf("next_run_at %s, want %s", got.NextRunAt, winter.Add(73*time.Hour))
	}
}

// A pause by anyone with jobs.manage stops the job, with the reason user,
// and doesn't take it over; a change by another user takes it over, keeps
// its extra vars unless it gives them, and keeps it paused.
func TestPauseAndUpdate(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *", ExtraVars: []byte(`{"a": 1}`)})
	if _, err := e.s.Pause(e.as(e.op), e.p, j.ID); code(err) != rbac.CodePermissionDenied {
		t.Errorf("the operator's pause: %v", err)
	}
	paused, err := e.s.Pause(e.as(e.creator), e.p, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !paused.Paused() || paused.PausedReason != jobs.PausedByUser || paused.PausedBy != e.creator.ID ||
		!paused.NextRunAt.IsZero() || len(paused.NextRuns) != 0 || paused.OwnerID != e.maint.ID {
		t.Errorf("the paused job: %+v", paused)
	}
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	if e.runs.count() != 0 {
		t.Error("a paused job fired")
	}

	desc, other := "Changed.", e.playbook("other")
	changed, err := e.s.Update(e.as(e.creator), e.p, j.ID, jobs.Update{Description: &desc, PlaybookID: &other})
	if err != nil {
		t.Fatal(err)
	}
	if changed.OwnerID != e.creator.ID || changed.UpdatedBy != e.creator.ID || changed.Description != desc ||
		changed.Playbook.ID != other || !changed.Paused() || string(changed.ExtraVars) != `{"a": 1}` {
		t.Errorf("the changed job: %+v", changed)
	}
	none := []byte("{}")
	cleared, err := e.s.Update(e.as(e.maint), e.p, j.ID, jobs.Update{ExtraVars: &none})
	if err != nil || string(cleared.ExtraVars) != "{}" || len(cleared.ExtraVarKeys) != 0 || cleared.OwnerID != e.maint.ID {
		t.Errorf("the job without extra vars: %+v, %v", cleared, err)
	}
	if ev := e.events(); len(ev) != 4 || !strings.HasPrefix(ev[2], "job.updated user ") ||
		!strings.Contains(ev[2], `"changed":["description","playbook"]`) || !strings.Contains(ev[2], `"previous_owner_id"`) {
		t.Errorf("the events: %v", ev)
	}
}

// Run now runs as the caller, not the owner, as the job's run, while the
// job is paused too, without moving its next time; it needs
// playbook_runs.execute alone.
func TestRunNow(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	if _, err := e.s.RunNow(e.as(e.viewr), e.p, j.ID); code(err) != rbac.CodePermissionDenied {
		t.Errorf("the viewer's run: %v", err)
	}
	r, err := e.s.RunNow(e.as(e.op), e.p, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	started := e.runs.started()
	if len(started) != 1 || started[0].principal.ID != e.op.ID || started[0].nr.JobID != j.ID || r.ID != started[0].runID ||
		started[0].nr.Scheduled {
		t.Errorf("the run: %+v", started)
	}
	if got := e.get(j.ID); !got.NextRunAt.Equal(j.NextRunAt) || got.LastFire != nil {
		t.Errorf("run now moved the job: %+v", got)
	}
	if _, err := e.s.Pause(e.as(e.maint), e.p, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.RunNow(e.as(e.op), e.p, j.ID); err != nil {
		t.Errorf("run now of a paused job: %v", err)
	}
	if _, err := e.s.RunNow(e.as(e.op), e.p, ids.New()); code(err) != "job_not_found" {
		t.Errorf("run now of no job: %v", err)
	}
	if ev := e.events(); !strings.HasPrefix(ev[1], "job.run_requested user ") {
		t.Errorf("the events: %v", ev)
	}
}

// A playbook that jobs run can't be deleted, nor can the foreign key let
// it; a job's deletion clears its runs' job; a project's deletion deletes
// its jobs.
func TestDeletion(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	k := e.create(jobs.NewJob{Name: "hourly", Schedule: "@hourly"})
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return jobs.PlaybookGuard(ctx, q, e.p, e.pb)
	})
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok || ae.Code != jobs.CodePlaybookHasJobs || len(ae.Details) != 2 ||
		ae.Details[0] != (apperr.Detail{Location: "job." + k.ID, Message: "hourly"}) ||
		ae.Details[1] != (apperr.Detail{Location: "job." + j.ID, Message: "nightly"}) {
		t.Errorf("the guard: %#v", err)
	}
	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeletePlaybook(ctx, queries.DeletePlaybookParams{ProjectID: e.p, ID: e.pb})
		return err
	})
	if err == nil {
		t.Error("the database deleted a playbook that jobs run")
	}

	// A run of the job, whose job its deletion clears.
	runID := ids.New()
	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreatePlaybookRun(ctx, queries.CreatePlaybookRunParams{
			ID: runID, ProjectID: e.p, PlaybookID: &e.pb, PlaybookName: "backup", PlaybookVersion: new(int64(1)),
			PlaybookContent: "-", PlaybookContentHash: strings.Repeat("0", 64), Mode: "run", ServerIDs: "[]",
			ExtraVarKeys: "[]", VariablesUsed: "[]", TimeoutSeconds: 60, CreatedAt: store.TimeToDB(winter),
			CreatedBy: e.maint.ID, JobID: &j.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.Delete(e.as(e.maint), e.p, j.ID); err != nil {
		t.Fatal(err)
	}
	row, err := e.w.DB.Read().GetPlaybookRun(t.Context(), queries.GetPlaybookRunParams{ProjectID: e.p, ID: runID})
	if err != nil || row.JobID != nil {
		t.Errorf("the run of a deleted job: job %v, %v", row.JobID, err)
	}
	if told := e.alerts.take(); !slices.Equal(told, []string{"resolve " + j.ID}) {
		t.Errorf("the deletion told the alerts %v", told)
	}
	if _, err := e.s.Get(e.as(e.maint), e.p, j.ID); code(err) != "job_not_found" {
		t.Errorf("a deleted job: %v", err)
	}

	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return q.DeleteProject(ctx, e.p)
	})
	if err != nil {
		t.Fatalf("the deletion of a project with jobs: %v", err)
	}
	if n, err := e.w.DB.Read().CountProjectJobs(t.Context(), e.p); err != nil || n != 0 {
		t.Errorf("the project's jobs after its deletion: %d, %v", n, err)
	}
}

// changePlaybook changes the content of the env's playbook, as a holder of
// playbooks.update, or a git sync, does: a new version, of another hash.
func (e *env) changePlaybook(hash string) {
	e.t.Helper()
	err := e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetPlaybookPin(ctx, queries.GetPlaybookPinParams{ProjectID: e.p, ID: e.pb})
		if err != nil {
			return err
		}
		_, err = q.UpdatePlaybook(ctx, queries.UpdatePlaybookParams{
			ProjectID: e.p, ID: e.pb, Name: "backup", Content: "- hosts: all\n  tasks: [{ping: }]\n", ContentHash: hash,
			Version: row.Version + 1, UpdatedAt: store.TimeToDB(time.Now()), UpdatedBy: e.creator.ID,
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// A fire claims its job in the transaction that creates its run: a job that
// someone paused, changed or deleted during the tick doesn't start with what
// the loop read, and records nothing, and raises nothing; and once a run is
// created, a cancelled tick never starts the same time again.
func TestFireClaimed(t *testing.T) {
	due := time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC)
	for _, tt := range []struct {
		what   string
		during func(e *env, j jobs.Job)
	}{
		{"paused", func(e *env, j jobs.Job) {
			if _, err := e.s.Pause(e.as(e.creator), e.p, j.ID); err != nil {
				t.Error(err)
			}
		}},
		{"changed", func(e *env, j jobs.Job) {
			desc := "changed during the tick"
			if _, err := e.s.Update(e.as(e.creator), e.p, j.ID, jobs.Update{Description: &desc}); err != nil {
				t.Error(err)
			}
		}},
		{"deleted", func(e *env, j jobs.Job) {
			if err := e.s.Delete(e.as(e.creator), e.p, j.ID); err != nil {
				t.Error(err)
			}
		}},
	} {
		e := newEnv(t)
		j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
		e.alerts.take()
		e.runs.before = func() { tt.during(e, j) }
		e.fireAt(due)
		e.runs.before = nil
		if n := len(e.runs.started()); n != 0 {
			t.Errorf("a job %s during the tick started %d runs", tt.what, n)
		}
		for _, ev := range e.events() {
			if strings.HasPrefix(ev, "job.fire_refused") || strings.Contains(ev, "job.paused system") {
				t.Errorf("a job %s during the tick recorded %s", tt.what, ev)
			}
		}
		for _, told := range e.alerts.take() {
			if strings.HasPrefix(told, "fire ") {
				t.Errorf("a job %s during the tick told the alerts %s", tt.what, told)
			}
		}
		if tt.what != "deleted" {
			if got := e.get(j.ID); got.LastFire != nil {
				t.Errorf("a job %s during the tick has the last fire %+v", tt.what, got.LastFire)
			}
		}
	}

	// A tick cancelled once the run is created, as by Stop: the run and the
	// job's next time committed together, so the next tick, at the same
	// time, starts nothing.
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	ctx, cancel := context.WithCancel(t.Context())
	e.runs.after = cancel
	e.clock.set(due)
	jobs.FireDue(ctx, e.s)
	e.runs.after = nil
	e.fireAt(due)
	if n := len(e.runs.started()); n != 1 {
		t.Errorf("a cancelled tick and the next one started %d runs, want 1", n)
	}
	if got := e.get(j.ID); got.LastFire == nil || got.LastFire.Outcome != jobs.Started ||
		!got.NextRunAt.Equal(time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("the job after a cancelled tick: %+v, next %s", got.LastFire, got.NextRunAt)
	}
}

// Nothing runs that its owner didn't approve: a fire whose playbook changed
// since the job was created or approved is refused with playbook_changed,
// and moves on, and raises job_not_started, and records job.fire_refused
// once per change. Nothing approves it but a resume or a change that names
// the content now by its hash (#231), by a caller who may read the
// playbook: a change of the description keeps the approval as it was, and
// a resume without the hash, or with another, is refused.
func TestFirePlaybookChanged(t *testing.T) {
	e := newEnv(t)
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *"})
	if j.Playbook.ContentHash != a || j.Playbook.Version != 1 {
		t.Fatalf("the approved playbook: %+v", j.Playbook)
	}
	e.changePlaybook(b)
	e.fireAt(time.Date(2026, 12, 22, 2, 0, 1, 0, time.UTC))
	got := e.get(j.ID)
	if e.runs.count() != 0 || got.LastFire == nil || got.LastFire.Outcome != jobs.Refused ||
		got.LastFire.ErrorCode != jobs.CodePlaybookChanged || got.Paused() ||
		!got.NextRunAt.Equal(time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("a job whose playbook changed: %d starts, %+v, next %s", e.runs.count(), got.LastFire, got.NextRunAt)
	}
	if msg := got.LastFire.ErrorMessage; !strings.Contains(msg, "to the content "+b) || strings.Contains(msg, "a resume") {
		t.Errorf("the refusal's message: %q", msg)
	}
	if told := e.alerts.take(); len(told) != 1 || !strings.Contains(told[0], "(playbook_changed)") {
		t.Errorf("the alerts were told %v", told)
	}
	refusals := func() int {
		return len(slices.DeleteFunc(e.events(), func(s string) bool { return !strings.HasPrefix(s, "job.fire_refused ") }))
	}
	// Refused again for the same change: job_not_started is told again,
	// but job.fire_refused isn't recorded again.
	e.fireAt(time.Date(2026, 12, 23, 2, 0, 1, 0, time.UTC))
	if n := refusals(); n != 1 || len(e.alerts.take()) != 1 {
		t.Errorf("job.fire_refused recorded %d times for one change, want once", n)
	}
	// Another change records it again.
	e.changePlaybook(c)
	e.fireAt(time.Date(2026, 12, 24, 2, 0, 1, 0, time.UTC))
	if n := refusals(); n != 2 {
		t.Errorf("job.fire_refused recorded %d times for two changes, want twice", n)
	}
	e.alerts.take()
	e.changePlaybook(b)

	// A change of the description approves nothing: the approved content
	// stays, and the fires are still refused.
	desc := "Not an approval"
	changed, err := e.s.Update(e.as(e.creator), e.p, j.ID, jobs.Update{Description: &desc})
	if err != nil || changed.Playbook.ContentHash != a || changed.Playbook.Version != 1 || changed.OwnerID != e.creator.ID {
		t.Fatalf("the changed job: %+v, owner %s, %v", changed.Playbook, changed.OwnerID, err)
	}
	// Naming the same playbook isn't naming another either.
	if changed, err = e.s.Update(e.as(e.creator), e.p, j.ID, jobs.Update{PlaybookID: &e.pb}); err != nil ||
		changed.Playbook.ContentHash != a {
		t.Fatalf("the job, its playbook named again: %+v, %v", changed.Playbook, err)
	}

	// A resume without an approval, or with one of other content, is
	// refused, with the hash now.
	_, err = e.s.Resume(e.as(e.maint), e.p, j.ID, "")
	if ae, _ := errors.AsType[*apperr.Error](err); code(err) != jobs.CodePlaybookChanged || ae.Kind != apperr.Conflict ||
		len(ae.Details) != 1 || ae.Details[0].Location != "body.approve_content_hash" ||
		!strings.Contains(ae.Details[0].Message, b+" now, version 4") {
		t.Errorf("a resume without an approval: %#v", err)
	}
	if _, err := e.s.Resume(e.as(e.maint), e.p, j.ID, c); code(err) != jobs.CodePlaybookChanged {
		t.Errorf("a resume that approves other content: %v", err)
	}
	if _, err := e.s.Update(e.as(e.maint), e.p, j.ID, jobs.Update{ApproveContentHash: c}); code(err) != jobs.CodePlaybookChanged {
		t.Errorf("a change that approves other content: %v", err)
	}
	// A manager who may not read the playbook approves nothing.
	blind := e.w.User(t)
	e.w.Bind(t, e.p, blind, e.w.Role(t, rbac.ScopeProject, rbac.JobsRead, rbac.JobsManage, rbac.PlaybookRunsExecute).Name)
	for what, err := range map[string]error{
		"resume": func() error { _, err := e.s.Resume(e.as(blind), e.p, j.ID, b); return err }(),
		"change": func() error {
			_, err := e.s.Update(e.as(blind), e.p, j.ID, jobs.Update{ApproveContentHash: b})
			return err
		}(),
		"creation": func() error {
			_, err := e.s.Create(e.as(blind), e.p, jobs.NewJob{Name: "blind", PlaybookID: e.pb, Schedule: "@daily"})
			return err
		}(),
	} {
		if !apperr.Is(err, apperr.Forbidden) || !strings.Contains(fmt.Sprint(err), string(rbac.PlaybooksRead)) {
			t.Errorf("the %s of a manager without playbooks.read: %v", what, err)
		}
	}
	if got := e.get(j.ID); got.Playbook.ContentHash != a {
		t.Fatalf("the job after the refusals: %+v", got.Playbook)
	}

	// The maintainer's resume that approves the content now, of the job,
	// which runs.
	resumed, err := e.s.Resume(e.as(e.maint), e.p, j.ID, b)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Playbook.ContentHash != b || resumed.Playbook.Version != 4 || resumed.OwnerID != e.maint.ID ||
		!resumed.NextRunAt.Equal(time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("the resumed job: %+v, next %s", resumed.Playbook, resumed.NextRunAt)
	}
	e.fireAt(time.Date(2026, 12, 25, 2, 0, 1, 0, time.UTC))
	if n := len(e.runs.started()); n != 1 {
		t.Fatalf("%d runs after the approval, want 1", n)
	}
	// A resume of a job whose playbook didn't change needs no approval.
	if _, err := e.s.Resume(e.as(e.maint), e.p, j.ID, ""); err != nil {
		t.Errorf("a resume of a job whose playbook didn't change: %v", err)
	}

	// A change during the tick, after the loop's check: the run's creation
	// refuses it.
	e.runs.before = func() { e.changePlaybook(c) }
	e.fireAt(time.Date(2026, 12, 26, 2, 0, 1, 0, time.UTC))
	e.runs.before = nil
	if got := e.get(j.ID); len(e.runs.started()) != 1 || got.LastFire.ErrorCode != jobs.CodePlaybookChanged ||
		!strings.Contains(got.LastFire.ErrorMessage, c) {
		t.Errorf("a change during the tick: %d runs, %+v", len(e.runs.started()), got.LastFire)
	}
	// A change of the job that approves the content now, as its new
	// owner's.
	changed, err = e.s.Update(e.as(e.creator), e.p, j.ID, jobs.Update{Description: &desc, ApproveContentHash: c})
	if err != nil || changed.Playbook.ContentHash != c || changed.OwnerID != e.creator.ID {
		t.Errorf("the changed job: %+v, %v", changed.Playbook, err)
	}
	e.fireAt(time.Date(2026, 12, 27, 2, 0, 1, 0, time.UTC))
	if started := e.runs.started(); len(started) != 2 || started[1].principal.ID != e.creator.ID {
		t.Errorf("the runs after the change: %+v", started)
	}
	ev := e.events()
	for _, want := range []string{`"content_hash":"` + b, `"content_hash":"` + c} {
		if !slices.ContainsFunc(ev, func(s string) bool {
			return (strings.HasPrefix(s, "job.resumed user ") || strings.HasPrefix(s, "job.updated user ")) &&
				strings.Contains(s, want) && strings.Contains(s, `"previous_content_hash":"`)
		}) {
			t.Errorf("no approval of %s…: %v", want, ev)
		}
	}
}

// A resume of a job that someone changed meanwhile is refused: it would
// take over a body that it never checked.
func TestResumeChanged(t *testing.T) {
	e := newEnv(t)
	j := e.create(jobs.NewJob{Name: "nightly", Schedule: "0 2 * * *", Paused: true})
	e.runs.duringValidate = func() {
		e.runs.duringValidate = nil
		desc := "changed meanwhile"
		if _, err := e.s.Update(e.as(e.maint), e.p, j.ID, jobs.Update{Description: &desc}); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.s.Resume(e.as(e.creator), e.p, j.ID, ""); code(err) != jobs.CodeJobChanged {
		t.Errorf("a resume of a job changed meanwhile: %v", err)
	}
	if got := e.get(j.ID); !got.Paused() || got.OwnerID != e.maint.ID {
		t.Errorf("the job: %+v", got)
	}
}
