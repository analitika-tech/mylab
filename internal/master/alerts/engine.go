package alerts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

const (
	// watchParallel is how many projects the engine watches at once.
	watchParallel = 8
	// watchTimeout bounds the watch of one project, whose live parts wait
	// orchestrator.QueryTimeout at most.
	watchTimeout = 30 * time.Second
	// pruneEvery is how often the retention job runs, and pruneBatch how
	// many alerts a transaction of it deletes at most.
	pruneEvery = 24 * time.Hour
	pruneBatch = 1000
)

// key is what one pending or firing alert is of: a rule, a target and a
// subject in a project.
type key struct {
	project, rule, targetType, targetID, subject string
}

func keyOf(a *Alert) key {
	return key{a.ProjectID, a.Rule, a.Target.Type, a.Target.ID, a.subject}
}

// engine is the alerts' state: the pending and firing alerts, in memory as
// the database stores them, which only the loop's goroutine reads and
// changes, and the work that's queued for it.
type engine struct {
	active map[key]*Alert
	// highSince is when the higher threshold of a vitals rule started
	// holding for an alert, whose severity goes up once it held for the
	// rule's duration.
	highSince map[key]time.Time
	// serverNames are the servers' names, by project and server ID, as
	// the latest watch read them, which the vitals' summaries name.
	serverNames map[string]map[string]string

	// remindersQueued is set while an evaluation of the notes' reminders
	// is queued, which a later change of a note needn't queue again.
	remindersQueued atomic.Bool

	mu sync.Mutex
	// jobs are the work queued for the loop, in order, and vitals the
	// latest report of each worker that it hasn't checked yet.
	jobs   []func(context.Context)
	vitals map[string]vitalsReport
	wake   chan struct{}
	// stopping is closed once Stop starts: the loop does what's queued,
	// then returns.
	stopping chan struct{}
	done     chan struct{}
	// cancel ends the watches.
	cancel   context.CancelFunc
	watchers sync.WaitGroup
}

func (e *engine) init() {
	e.active = map[key]*Alert{}
	e.highSince = map[key]time.Time{}
	e.serverNames = map[string]map[string]string{}
	e.vitals = map[string]vitalsReport{}
	e.wake = make(chan struct{}, 1)
}

// enqueue queues a job for the loop. It never waits.
func (s *Service) enqueue(job func(context.Context)) {
	s.eng.mu.Lock()
	s.eng.jobs = append(s.eng.jobs, job)
	s.eng.mu.Unlock()
	s.signal()
}

func (s *Service) signal() {
	select {
	case s.eng.wake <- struct{}{}:
	default:
	}
}

// take returns what's queued, and empties the queue.
func (s *Service) take() ([]func(context.Context), []vitalsReport) {
	s.eng.mu.Lock()
	defer s.eng.mu.Unlock()
	jobs := s.eng.jobs
	s.eng.jobs = nil
	vitals := slices.Collect(maps.Values(s.eng.vitals))
	clear(s.eng.vitals)
	return jobs, vitals
}

// Start loads the pending and firing alerts, which continue from the
// database without firing again, and starts the engine: its loop, and the
// watches of the projects every interval, the first one interval after
// the start, so that the workers have reconnected by then. The notes'
// reminders are evaluated at once, and then every interval.
func (s *Service) Start(ctx context.Context) error {
	if err := s.load(ctx); err != nil {
		return err
	}
	s.NotesChanged()
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.eng.cancel = cancel
	s.eng.stopping, s.eng.done = make(chan struct{}), make(chan struct{})
	go s.loop(context.WithoutCancel(ctx))
	s.eng.watchers.Go(func() { s.watchLoop(bg) })
	// The custom checks (ALR-04): a run that Stop interrupts records
	// nothing, and the check runs again once the master is back.
	s.eng.watchers.Go(func() { s.checkLoop(bg) })
	return nil
}

// load loads the pending and firing alerts into the state.
func (s *Service) load(ctx context.Context) error {
	rows, err := s.DB.Read().ListActiveAlerts(ctx)
	if err != nil {
		return fmt.Errorf("alerts: load the pending and firing alerts: %w", err)
	}
	for _, row := range rows {
		a := alertOf(row)
		s.eng.active[keyOf(&a)] = &a
	}
	return nil
}

// Stop stops the watches, lets the loop do what's queued, such as the
// alert of a run that just failed, and waits for it until ctx is done.
func (s *Service) Stop(ctx context.Context) error {
	if s.eng.cancel == nil {
		return nil
	}
	s.eng.cancel()
	s.eng.watchers.Wait()
	close(s.eng.stopping)
	select {
	case <-s.eng.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// loop does the queued work, one job at a time, until the engine stops.
func (s *Service) loop(ctx context.Context) {
	defer close(s.eng.done)
	for {
		jobs, vitals := s.take()
		for _, job := range jobs {
			job(ctx)
		}
		for _, v := range vitals {
			s.applyVitals(ctx, v)
		}
		if len(jobs) > 0 || len(vitals) > 0 {
			continue
		}
		select {
		case <-s.eng.wake:
		case <-s.eng.stopping:
			if jobs, vitals := s.take(); len(jobs) == 0 && len(vitals) == 0 {
				return
			}
			s.signal()
		}
	}
}

// watchLoop watches every project every interval until ctx is done.
func (s *Service) watchLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.NotesChanged()
		s.watchAll(ctx, s.now().UTC())
	}
}

// watchAll watches every project, watchParallel at a time, and queues what
// each answered for the loop, as observed at the time at, when the watches
// began: the durations are counted from one watch to the next, so that a
// watch that the loop takes up a little later doesn't miss its turn.
func (s *Service) watchAll(ctx context.Context, at time.Time) {
	ps, err := s.Projects.All(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("alerts: can't list the projects to watch", "error", err.Error())
		}
		return
	}
	sem := make(chan struct{}, watchParallel)
	var wg sync.WaitGroup
	for _, p := range ps {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			wctx, cancel := context.WithTimeout(ctx, watchTimeout)
			defer cancel()
			inv, err := s.Inventory.Watch(wctx, p)
			if err != nil {
				if ctx.Err() == nil {
					s.Log.Warn("alerts: can't watch a project", "project_id", p.ID, "error", err.Error())
				}
				return
			}
			s.enqueue(func(ctx context.Context) { s.applyWatch(ctx, p, inv, at) })
		})
	}
	wg.Wait()
	known := make(map[string]bool, len(ps))
	for _, p := range ps {
		known[p.ID] = true
	}
	s.enqueue(func(ctx context.Context) { s.resolveGoneProjects(ctx, known) })
}

// transition is a change of an alert, which the loop stores, publishes,
// and then applies to its state.
type transition struct {
	change Change
	alert  Alert
	// created is set for a new alert, and at is when it changed.
	created bool
	at      time.Time
}

// commit stores the transitions in one write transaction, which publishes
// each, and applies them to the state once it commits. When it fails, the
// state stays as it was, and the next evaluation tries again.
func (s *Service) commit(ctx context.Context, ts []transition) {
	s.commitChecks(ctx, ts, nil, time.Time{})
}

// commitChecks is commit, which also applies the users' thresholds to the
// vitals alerts of the checks at the time now (ALR-05), before it matches
// the notification rules: a firing that a threshold hides is held back as
// a silenced one, and sent once the alert shows.
func (s *Service) commitChecks(ctx context.Context, ts []transition, checks []thresholdCheck, now time.Time) {
	if len(ts) == 0 && len(checks) == 0 {
		return
	}
	// The users whose silences until an alert resolves ended with it, and
	// those for whom a threshold showed or hid an alert.
	var silenced, changed []string
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		silenced, changed = nil, nil
		// The silences that ended with their alerts, which still count
		// for the notifications of their resolution.
		ended := map[string][]queries.AlertSilence{}
		for _, t := range ts {
			// Before a cleared alert's deletion, which would delete them
			// too, without saying whose they were.
			if t.change == ChangeResolved || t.change == ChangeCleared {
				rows, err := q.DeleteAlertSilencesUntil(ctx, &t.alert.ID)
				if err != nil {
					return fmt.Errorf("alerts: end the silences until the alert %s: %w", t.alert.ID, err)
				}
				for _, sil := range rows {
					silenced = append(silenced, sil.UserID)
				}
				ended[t.alert.ID] = rows
			}
			if err := s.store(ctx, q, t); err != nil {
				return err
			}
		}
		var shown []string
		var err error
		if shown, changed, err = s.applyThresholds(ctx, q, checks, now); err != nil {
			return err
		}
		if err := s.fanOut(ctx, q, ts, ended); err != nil {
			return err
		}
		if len(shown) == 0 {
			return nil
		}
		return s.release(ctx, q, shown...)
	})
	if err != nil {
		s.Log.Error("alerts: can't store the changes of alerts", "changes", len(ts), "error", err.Error())
		return
	}
	s.silences.notify(append(silenced, changed...)...)
	for _, t := range ts {
		a := t.alert
		k := keyOf(&a)
		switch t.change {
		case ChangeResolved, ChangeCleared:
			delete(s.eng.active, k)
			delete(s.eng.highSince, k)
		default:
			s.eng.active[k] = &a
		}
	}
}

// store stores a transition, and publishes it.
func (s *Service) store(ctx context.Context, q *queries.Queries, t transition) error {
	a := t.alert
	var err error
	switch {
	case t.change == ChangeCleared:
		err = q.DeleteAlert(ctx, queries.DeleteAlertParams{ProjectID: a.ProjectID, ID: a.ID})
	case t.created:
		err = q.CreateAlert(ctx, queries.CreateAlertParams{
			ID: a.ID, ProjectID: a.ProjectID, Rule: a.Rule, Severity: string(a.Severity), TargetType: a.Target.Type,
			TargetID: a.Target.ID, TargetName: a.Target.Name, Subject: a.subject, GroupKey: a.group,
			State: string(a.State), Summary: a.Summary, Value: a.Value, StartedAt: store.TimeToDB(a.StartedAt),
			FiredAt: store.NullTimeToDB(a.FiredAt), ResolvedAt: store.NullTimeToDB(a.ResolvedAt),
		})
	default:
		err = q.UpdateAlert(ctx, queries.UpdateAlertParams{
			ProjectID: a.ProjectID, ID: a.ID, State: string(a.State), Severity: string(a.Severity), Summary: a.Summary,
			Value: a.Value, FiredAt: store.NullTimeToDB(a.FiredAt), ResolvedAt: store.NullTimeToDB(a.ResolvedAt),
		})
	}
	if err != nil {
		return fmt.Errorf("alerts: store the %s alert %s: %w", t.change, a.ID, err)
	}
	if t.change != ChangeCleared {
		err = q.CreateAlertChange(ctx, queries.CreateAlertChangeParams{
			ID: ids.New(), AlertID: a.ID, State: string(a.State), Severity: string(a.Severity), Summary: a.Summary,
			Value: a.Value, At: store.TimeToDB(t.at),
		})
		if err != nil {
			return fmt.Errorf("alerts: store the change of the alert %s: %w", a.ID, err)
		}
	}
	return s.Publisher.Changed(ctx, t.change, a)
}

// observation is a rule's condition, which holds now for a target.
type observation struct {
	rule string
	// severity is the highest threshold that holds now, of a vitals rule,
	// or the rule's severity.
	severity Severity
	target   Target
	subject  string
	summary  string
	value    *float64
	// own is set for a custom check's (ALR-04): its duration, before
	// MYLAB_ALERTS_DURATION_SCALE, and its severity, severity, replace the
	// rule's.
	own    bool
	ownFor time.Duration
}

// reconcile compares what holds at the time at in a project with its alerts
// that inScope selects, those of the rules and targets that the observations
// are complete for: a new condition starts a pending alert, or a firing
// one when its rule fires at once; a pending one fires once its condition
// held for its rule's duration; a vitals alert's severity goes up once its
// higher threshold held for as long; and an alert in scope whose condition
// no longer holds is cleared, while pending, or resolved.
func (s *Service) reconcile(ctx context.Context, projectID string, obs []observation, inScope func(*Alert) bool,
	at time.Time) {
	now := at.UTC()
	var (
		ts     []transition
		checks []thresholdCheck
	)
	seen := map[key]bool{}
	for _, o := range obs {
		r, ok := ruleNamed(o.rule)
		if !ok {
			continue
		}
		k := key{projectID, o.rule, o.target.Type, o.target.ID, o.subject}
		if seen[k] {
			continue
		}
		seen[k] = true
		d, base := s.duration(r), r.Severity
		if o.own {
			d, base = scaled(o.ownFor, s.cfg.Scale), o.severity
		}
		high := o.severity.rank() > base.rank()
		if !high {
			delete(s.eng.highSince, k)
		} else if _, ok := s.eng.highSince[k]; !ok {
			s.eng.highSince[k] = now
		}
		severity := base
		if since, ok := s.eng.highSince[k]; ok && held(now.Sub(since), d) {
			severity = o.severity
		}
		a, ok := s.eng.active[k]
		if !ok {
			n := Alert{
				ID: ids.New(), ProjectID: projectID, Rule: o.rule, Severity: base, Target: o.target,
				State: Pending, Summary: o.summary, Value: o.value, StartedAt: now, subject: o.subject,
			}
			change := ChangePending
			if d == 0 {
				n.State, n.FiredAt, n.Severity, change = Firing, now, severity, ChangeFiring
			}
			ts = append(ts, transition{change: change, alert: n, created: true, at: now})
			// The vitals rules with levels, which a user's threshold may
			// raise (ALR-05): not volume_missing (#204),
			// nor container_restarting.
			if len(r.Thresholds) > 0 {
				checks = append(checks, thresholdCheck{alert: n, value: o.value, created: true})
			}
			continue
		}
		if len(r.Thresholds) > 0 {
			checks = append(checks, thresholdCheck{alert: *a, value: o.value})
		}
		switch {
		case a.State == Pending && held(now.Sub(a.StartedAt), d):
			n := *a
			n.State, n.FiredAt, n.Severity, n.Summary, n.Value = Firing, now, severity, o.summary, o.value
			ts = append(ts, transition{change: ChangeFiring, alert: n, at: now})
		case a.State == Firing && severity.rank() > a.Severity.rank():
			n := *a
			n.Severity, n.Summary, n.Value = severity, o.summary, o.value
			ts = append(ts, transition{change: ChangeFiring, alert: n, at: now})
		}
	}
	var ended []transition
	for k, a := range s.eng.active {
		if k.project != projectID || seen[k] || !inScope(a) {
			continue
		}
		ended = append(ended, s.ended(a, now))
	}
	slices.SortFunc(ended, func(a, b transition) int { return strings.Compare(a.alert.ID, b.alert.ID) })
	s.commitChecks(ctx, append(ts, ended...), s.thresholdChecks(ctx, checks), now)
}

// held reports whether a condition that held for elapsed held for the
// duration d, to the second: one watch or report to the next is a few
// milliseconds less than the interval at times, which mustn't put off an
// alert by a whole interval.
func held(elapsed, d time.Duration) bool {
	return elapsed.Round(time.Second) >= d
}

// ended returns the transition of an alert whose condition ended: a pending
// one is cleared, and a firing one resolves.
func (s *Service) ended(a *Alert, now time.Time) transition {
	n := *a
	if a.State == Pending {
		return transition{change: ChangeCleared, alert: n, at: now}
	}
	n.State, n.ResolvedAt = Resolved, now
	return transition{change: ChangeResolved, alert: n, at: now}
}

// resolveWhere resolves, or clears, every pending and firing alert that
// match selects.
func (s *Service) resolveWhere(ctx context.Context, match func(*Alert) bool) {
	now := s.now().UTC()
	var ts []transition
	for _, a := range s.eng.active {
		if match(a) {
			ts = append(ts, s.ended(a, now))
		}
	}
	slices.SortFunc(ts, func(a, b transition) int { return strings.Compare(a.alert.ID, b.alert.ID) })
	s.commit(ctx, ts)
}

// fire raises an alert that fires at once, as an event's does, unless one
// of its rule, target and subject is pending or firing already.
func (s *Service) fire(ctx context.Context, projectID string, o observation, group string) {
	r, ok := ruleNamed(o.rule)
	if !ok {
		return
	}
	a := Alert{
		ID: ids.New(), ProjectID: projectID, Rule: o.rule, Severity: r.Severity, Target: o.target, State: Firing,
		Summary: o.summary, Value: o.value, subject: o.subject, group: group,
	}
	if _, ok := s.eng.active[keyOf(&a)]; ok {
		return
	}
	now := s.now().UTC()
	a.StartedAt, a.FiredAt = now, now
	s.commit(ctx, []transition{{change: ChangeFiring, alert: a, created: true, at: now}})
}

// ProjectDeleted resolves the project's alerts once it has been deleted,
// as a project deletion hook. The alerts are kept, as their history.
func (s *Service) ProjectDeleted(_ context.Context, projectID string) {
	s.enqueue(func(ctx context.Context) {
		s.resolveWhere(ctx, func(a *Alert) bool { return a.ProjectID == projectID })
		delete(s.eng.serverNames, projectID)
	})
}

// resolveGoneProjects resolves the alerts of the projects that no longer
// exist, which a watch didn't list: a safety net for the deletion hook.
// A project that the list missed, because it's newer, still exists, and
// the platform's alerts, of "", are of none.
func (s *Service) resolveGoneProjects(ctx context.Context, listed map[string]bool) {
	gone := map[string]bool{}
	for _, a := range s.eng.active {
		if a.ProjectID == "" || listed[a.ProjectID] || gone[a.ProjectID] {
			continue
		}
		exists, err := s.DB.Read().ProjectExists(ctx, a.ProjectID)
		if err != nil {
			s.Log.Error("alerts: can't check a project", "project_id", a.ProjectID, "error", err.Error())
			return
		}
		if !exists {
			gone[a.ProjectID] = true
		}
	}
	if len(gone) > 0 {
		s.resolveWhere(ctx, func(a *Alert) bool { return gone[a.ProjectID] })
	}
}

// RetentionJob returns the lifecycle component that deletes the alerts that
// resolved longer than MYLAB_ALERTS_RETENTION ago, with their history: in
// the background at startup, and then every day.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "alert retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx, s.now().Add(-s.cfg.Retention))
		if n > 0 {
			s.Log.Info("deleted the alerts past their retention", "count", n, "retention", s.cfg.Retention.String())
		}
		return err
	})
}

// Prune deletes the alerts that resolved before the time before, with
// their history, in batches of a transaction each, and returns how many it
// deleted.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteResolvedAlertsBefore(ctx, queries.DeleteResolvedAlertsBeforeParams{
				Before: new(store.TimeToDB(before)), RowLimit: pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("alerts: delete the alerts that resolved before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < pruneBatch {
			return total, nil
		}
	}
}
