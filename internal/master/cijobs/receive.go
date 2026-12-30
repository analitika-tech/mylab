package cijobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The outcomes of a delivery that's taken.
const (
	// Accepted told of a job or a run.
	Accepted = "accepted"
	// Ignored was signed as it should be, and told of neither: a ping, or
	// an event that the webhook needn't send.
	Ignored = "ignored"
)

// The problems of a delivery, as a connection shows its last one.
const (
	ProblemMissingSignature = forge.MissingSignature
	ProblemBadSignature     = forge.BadSignature
	// ProblemWrongForge is another forge's than the connection's.
	ProblemWrongForge = "wrong_forge"
	// ProblemInvalidPayload is an event of a job or a run that can't be
	// read, or that doesn't say which.
	ProblemInvalidPayload = "invalid_payload"
	ProblemRateLimited    = "rate_limited"
)

// The refusals of a delivery.
var (
	// ErrRefused is the one answer to a connection that doesn't exist, a
	// signature that's missing and one that's wrong, so that the answer
	// doesn't tell which connections exist. The connection's page says
	// which it was.
	ErrRefused = apperr.New(apperr.Unauthenticated, "bad_signature",
		"the delivery isn't signed with the secret of a CI connection at this URL")
	errWrongForge = apperr.New(apperr.Validation, ProblemWrongForge,
		"the delivery is another forge's than the connection's: connect this one")
	errInvalidPayload = apperr.New(apperr.Validation, ProblemInvalidPayload,
		"the delivery's payload can't be read as this event's: send it as JSON")
	errRateLimited = apperr.New(apperr.RateLimited, "rate_limited", "the connection receives too many deliveries: send them again later")
)

// noSecret is what a delivery to a connection that doesn't exist is
// verified with, so that its refusal takes as long as a wrong signature's.
var noSecret = []byte(forge.NewSecret())

// Receive takes a delivery to the connection with the ID, and returns its
// outcome. Its signature, over the body as it came, is checked before
// anything reads it. Nothing of a payload is logged, or named in an error.
func (s *Service) Receive(ctx context.Context, id string, d forge.Delivery) (string, error) {
	conn, err := s.DB.Read().GetCIConnectionOfHook(ctx, id)
	key := noSecret
	switch {
	case errors.Is(connectionErrors.Translate(err), ErrConnectionNotFound):
	case err != nil:
		return "", fmt.Errorf("cijobs: read the connection of a delivery: %w", err)
	default:
		var opened secret.Value
		if opened, err = s.Keyring.Open(ctx, field(conn.ProjectID, conn.ID), conn.WebhookSecret); err != nil {
			return "", fmt.Errorf("cijobs: open the webhook's secret of %s: %w", conn.ID, err)
		}
		defer opened.Wipe()
		key = opened.Reveal()
	}
	// The connection's forge says how it signs, not the delivery.
	signer := conn.Forge
	if signer == "" {
		signer = forge.GitHub
	}
	if problem := forge.Verify(signer, d.Headers, d.Body, key); problem != "" || conn.ID == "" {
		if conn.ID != "" {
			if err := s.problem(ctx, conn, problem); err != nil {
				return "", err
			}
		}
		return "", ErrRefused
	}
	// Only what the forge signed counts, so that nobody else can use up the
	// connection's rate.
	if ok, retry := s.deliveries.Allow(conn.ID); !ok {
		if err := s.problem(ctx, conn, ProblemRateLimited); err != nil {
			return "", err
		}
		return "", errRateLimited.WithRetryAfter(retry)
	}
	from, event, _ := forge.Of(d.Headers)
	if from != conn.Forge {
		if err := s.problem(ctx, conn, ProblemWrongForge); err != nil {
			return "", err
		}
		return "", errWrongForge
	}
	u, told, err := update{}, false, error(nil)
	if payload, ok := forge.JSON(d.ContentType, d.Body); ok {
		u, told, err = adapters[conn.Forge].read(event, payload)
	} else {
		told = true
	}
	if told && (err != nil || !u.clean(conn.ForgeUrl)) {
		if err := s.problem(ctx, conn, ProblemInvalidPayload); err != nil {
			return "", err
		}
		return "", errInvalidPayload
	}
	now := store.TimeToDB(s.now())
	event = text(event, maxEvent)
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := q.RecordCIDelivery(ctx, queries.RecordCIDeliveryParams{
			ProjectID: conn.ProjectID, ID: conn.ID, Now: &now, Event: &event, Told: toDB(told),
		}); err != nil || !told {
			return err
		}
		return s.apply(ctx, q, conn, u, now)
	})
	if err != nil {
		return "", fmt.Errorf("cijobs: store a delivery to %s: %w", conn.ID, err)
	}
	if !told {
		return Ignored, nil
	}
	return Accepted, nil
}

// problem records why a delivery to the connection was refused.
func (s *Service) problem(ctx context.Context, conn queries.CIConnection, why string) error {
	now := s.now()
	// Most repeats end here, without waiting for the database's one writer.
	if conn.LastProblem != nil && *conn.LastProblem == why && now.Sub(store.TimeFromDB(*conn.LastProblemAt)) < time.Minute {
		return nil
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return q.RecordCIProblem(ctx, queries.RecordCIProblemParams{
			ProjectID: conn.ProjectID, ID: conn.ID, Now: new(store.TimeToDB(now)), Problem: &why,
			Before: new(store.TimeToDB(now.Add(-time.Minute))),
		})
	})
	if err != nil {
		return fmt.Errorf("cijobs: record a problem of %s: %w", conn.ID, err)
	}
	return nil
}

// apply stores the update, and publishes the run if it changed anything
// that the run shows.
func (s *Service) apply(ctx context.Context, q *queries.Queries, conn queries.CIConnection, u update, now int64) error {
	run, err := s.runFor(ctx, q, conn, u, now)
	if err != nil {
		return err
	}
	changed := false
	if u.job != nil {
		if changed, err = applyJob(ctx, q, run, *u.job, now); err != nil {
			return err
		}
	}
	next := run
	next.UpdatedAt = now
	u.describe(&next)
	if u.attempt > next.Attempt {
		// What the forge said of the run was of the attempt before.
		next.Attempt, next.ForgeStatus, next.ForgeResult, next.ForgeEndedAt = u.attempt, nil, nil, nil
	}
	if u.run != nil && u.attempt == next.Attempt && advances(next.ForgeStatus, u.run.status) {
		next.ForgeStatus = &u.run.status
		if u.run.status == Completed {
			next.ForgeResult, next.ForgeEndedAt = &u.run.result, timeDB(u.run.endedAt)
		}
	}
	n, err := q.CountCIJobs(ctx, queries.CountCIJobsParams{ProjectID: run.ProjectID, RunID: run.ID, Attempt: next.Attempt})
	if err != nil {
		return err
	}
	conclude(&next, n)
	if err := q.UpdateCIRun(ctx, queries.UpdateCIRunParams{
		ProjectID: next.ProjectID, ID: next.ID, Repository: next.Repository, Workflow: next.Workflow, Branch: next.Branch,
		Event: next.Event, Url: next.Url, Attempt: next.Attempt, ForgeStatus: next.ForgeStatus, ForgeResult: next.ForgeResult,
		ForgeEndedAt: next.ForgeEndedAt, Status: next.Status, Result: next.Result, JobsTotal: next.JobsTotal,
		JobsDone: next.JobsDone, StartedAt: next.StartedAt, EndedAt: next.EndedAt, TimesApproximate: next.TimesApproximate,
		UpdatedAt: next.UpdatedAt,
	}); err != nil {
		return err
	}
	if !changed && sameRun(run, next) {
		return nil
	}
	return s.publish(ctx, q, run.ProjectID, run.ID)
}

// runFor returns the connection's run that the update is about, which it
// stores when this is the first to tell of it: a job's delivery may come
// before its run's, or without any.
func (s *Service) runFor(ctx context.Context, q *queries.Queries, conn queries.CIConnection, u update, now int64) (queries.CIRun, error) {
	key := queries.GetCIRunOfForgeParams{ProjectID: conn.ProjectID, ConnectionID: conn.ID, ForgeRunID: u.runID}
	run, err := q.GetCIRunOfForge(ctx, key)
	if err == nil || !errors.Is(runErrors.Translate(err), ErrRunNotFound) {
		return run, err
	}
	if err := q.CreateCIRun(ctx, queries.CreateCIRunParams{
		ID: ids.New(), ProjectID: conn.ProjectID, ConnectionID: conn.ID, ForgeRunID: u.runID, Repository: u.repository, Now: now,
	}); err != nil {
		return queries.CIRun{}, err
	}
	return q.GetCIRunOfForge(ctx, key)
}

// describe gives the run what the update says of it, and leaves what it
// doesn't.
func (u update) describe(r *queries.CIRun) {
	for _, f := range []struct {
		to   *string
		from string
	}{
		{&r.Repository, u.repository}, {&r.Workflow, u.workflow}, {&r.Branch, u.branch}, {&r.Event, u.event}, {&r.Url, u.runURL},
	} {
		if f.from != "" {
			*f.to = f.from
		}
	}
}

// order is how far a status is: a job, or an attempt of a run, never goes
// back.
var order = map[string]int{Blocked: 1, Waiting: 2, Running: 3, Completed: 4}

func advances(from *string, to string) bool {
	return from == nil || order[to] > order[*from]
}

// applyJob stores the update of an attempt of a job, and reports whether it
// changed anything. A status that's behind the stored one only fills in what
// came late: the times of a forge that sends them.
func applyJob(ctx context.Context, q *queries.Queries, run queries.CIRun, u jobUpdate, now int64) (bool, error) {
	old, err := q.GetCIJobOfForge(ctx, queries.GetCIJobOfForgeParams{
		ProjectID: run.ProjectID, RunID: run.ID, ForgeJobID: u.id, Attempt: u.attempt,
	})
	created := errors.Is(runErrors.Translate(err), ErrRunNotFound)
	if err != nil && !created {
		return false, err
	}
	next := old
	if created {
		next = queries.CIJob{
			ID: ids.New(), ProjectID: run.ProjectID, RunID: run.ID, ForgeJobID: u.id, JobKey: u.key, Attempt: u.attempt,
			Name: u.name, Labels: "[]", Steps: "[]", Status: u.status, TimesApproximate: toDB(!u.timed), CreatedAt: now,
		}
	}
	next.UpdatedAt = now
	ahead := created || order[u.status] > order[old.Status]
	if ahead {
		next.Status = u.status
		if u.status == Completed {
			next.Result = &u.result
		}
	}
	if len(u.labels) > 0 {
		next.Labels = jsonOf(u.labels)
	}
	if u.runner != "" {
		next.Runner = &u.runner
	}
	if u.url != "" {
		next.Url = u.url
	}
	// The steps go with the status: those of a late delivery are older.
	if len(u.steps) > 0 && order[u.status] >= order[next.Status] {
		next.Steps = jsonOf(u.steps)
	}
	if u.timed {
		fill(&next.QueuedAt, u.queuedAt)
		fill(&next.StartedAt, u.startedAt)
		fill(&next.EndedAt, u.endedAt)
	} else if ahead {
		// The forge sends no times: a change happened about when its
		// delivery came, unless it came after a later one.
		switch u.status {
		case Blocked, Waiting:
			if next.QueuedAt == nil && created {
				next.QueuedAt = &now
			}
		case Running:
			next.StartedAt = &now
		case Completed:
			if u.result != Skipped {
				next.EndedAt = &now
			}
		}
	}
	if !created {
		if next.Labels == old.Labels && same(next.Runner, old.Runner) && next.Url == old.Url && next.Status == old.Status &&
			next.Steps == old.Steps && same(next.QueuedAt, old.QueuedAt) && same(next.StartedAt, old.StartedAt) &&
			same(next.EndedAt, old.EndedAt) {
			return false, nil
		}
		return true, q.UpdateCIJob(ctx, queries.UpdateCIJobParams{
			ProjectID: next.ProjectID, ID: next.ID, Labels: next.Labels, Runner: next.Runner, Url: next.Url, Status: next.Status,
			Result: next.Result, QueuedAt: next.QueuedAt, StartedAt: next.StartedAt, EndedAt: next.EndedAt, Steps: next.Steps,
			UpdatedAt: now,
		})
	}
	latest, err := q.LatestCIJobAttempt(ctx, queries.LatestCIJobAttemptParams{ProjectID: run.ProjectID, RunID: run.ID, JobKey: u.key})
	if err != nil {
		return false, err
	}
	next.Superseded = toDB(latest > u.attempt)
	if latest > 0 && latest < u.attempt {
		if err := q.SupersedeCIJobs(ctx, queries.SupersedeCIJobsParams{
			ProjectID: run.ProjectID, RunID: run.ID, JobKey: u.key, Attempt: u.attempt,
		}); err != nil {
			return false, err
		}
	}
	return true, q.CreateCIJob(ctx, queries.CreateCIJobParams{
		ID: next.ID, ProjectID: next.ProjectID, RunID: next.RunID, ForgeJobID: next.ForgeJobID, JobKey: next.JobKey,
		Attempt: next.Attempt, Superseded: next.Superseded, Name: next.Name, Labels: next.Labels, Runner: next.Runner, Url: next.Url,
		Status: next.Status, Result: next.Result, QueuedAt: next.QueuedAt, StartedAt: next.StartedAt, EndedAt: next.EndedAt,
		TimesApproximate: next.TimesApproximate, Steps: next.Steps, Now: now,
	})
}

// fill sets a time that the forge sent, once.
func fill(to **int64, t time.Time) {
	if *to == nil {
		*to = timeDB(t)
	}
}

// conclude gives the run the state that its current jobs, and what the forge
// said of it, come to.
func conclude(r *queries.CIRun, n queries.CountCIJobsRow) {
	r.JobsTotal, r.JobsDone, r.TimesApproximate = n.Total, n.Done, n.Approximate
	r.Result, r.StartedAt, r.EndedAt = nil, nonZero(n.FirstStart), nil
	allDone := n.Total > 0 && n.Done == n.Total
	switch {
	case r.ForgeStatus != nil && *r.ForgeStatus == Completed:
		r.Status, r.Result = Completed, r.ForgeResult
	case allDone && r.ForgeStatus == nil:
		r.Status, r.Result = Completed, new(resultOf(n))
	case n.Begun > 0 || r.ForgeStatus != nil && *r.ForgeStatus == Running:
		r.Status = Running
	default:
		r.Status = Waiting
	}
	if r.Status == Completed {
		if r.EndedAt = nonZero(n.LastEnd); r.EndedAt == nil {
			r.EndedAt = r.ForgeEndedAt
		}
	}
}

// resultOf is the result of a run whose jobs have all ended, as the forges
// count it: the worst of theirs, and skipped when all are.
func resultOf(n queries.CountCIJobsRow) string {
	switch {
	case n.Failed > 0:
		return Failure
	case n.TimedOut > 0:
		return TimedOut
	case n.Cancelled > 0:
		return Cancelled
	case n.Skipped == n.Total:
		return Skipped
	case n.Other == n.Total:
		return Other
	}
	return Success
}

// sameRun reports whether two states of a run show the same.
func sameRun(a, b queries.CIRun) bool {
	return a.Repository == b.Repository && a.Workflow == b.Workflow && a.Branch == b.Branch && a.Event == b.Event &&
		a.Url == b.Url && a.Attempt == b.Attempt && a.Status == b.Status && same(a.Result, b.Result) &&
		a.JobsTotal == b.JobsTotal && a.JobsDone == b.JobsDone && same(a.StartedAt, b.StartedAt) && same(a.EndedAt, b.EndedAt)
}

func same[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func toDB(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func nonZero(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func timeDB(t time.Time) *int64 {
	if t.IsZero() || t.Year() < 2000 || t.Year() > 9999 {
		return nil
	}
	return new(store.TimeToDB(t))
}

func timeOf(n *int64) time.Time {
	if n == nil {
		return time.Time{}
	}
	return store.TimeFromDB(*n)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// jsonOf returns a list of strings or steps as JSON, which can't fail.
func jsonOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic("cijobs: " + err.Error())
	}
	return string(b)
}

func connectionOf(r queries.CIConnection) Connection {
	return Connection{
		ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Forge: r.Forge, ForgeURL: r.ForgeUrl,
		SecretSetAt: store.TimeFromDB(r.SecretSetAt), LastDeliveryAt: timeOf(r.LastDeliveryAt), LastJobAt: timeOf(r.LastJobAt),
		LastEvent: deref(r.LastDeliveryEvent), LastProblemAt: timeOf(r.LastProblemAt), LastProblem: deref(r.LastProblem),
		CreatedAt: store.TimeFromDB(r.CreatedAt), UpdatedAt: store.TimeFromDB(r.UpdatedAt),
	}
}

func runOf(r queries.CIRun, connection, from string) Run {
	return Run{
		ID: r.ID, ProjectID: r.ProjectID, ConnectionID: r.ConnectionID, ConnectionName: connection, Forge: from,
		Repository: r.Repository, Workflow: r.Workflow, Branch: r.Branch, Event: r.Event, URL: r.Url, Attempt: int(r.Attempt),
		Status: r.Status, Result: deref(r.Result), JobsTotal: int(r.JobsTotal), JobsDone: int(r.JobsDone),
		StartedAt: timeOf(r.StartedAt), EndedAt: timeOf(r.EndedAt), TimesApproximate: r.TimesApproximate == 1,
		CreatedAt: store.TimeFromDB(r.CreatedAt), UpdatedAt: store.TimeFromDB(r.UpdatedAt),
	}
}

// jobOf returns the job of its row, in a run with the status. One that
// hasn't ended, though its run has, or is lost, or whose later attempt came,
// is unknown: its end never arrived.
func jobOf(r queries.CIJob, runStatus string) (Job, error) {
	j := Job{
		ID: r.ID, Name: r.Name, Attempt: int(r.Attempt), Superseded: r.Superseded == 1, Runner: deref(r.Runner), URL: r.Url,
		Status: r.Status, Result: deref(r.Result), QueuedAt: timeOf(r.QueuedAt), StartedAt: timeOf(r.StartedAt),
		EndedAt: timeOf(r.EndedAt), TimesApproximate: r.TimesApproximate == 1,
	}
	if err := errors.Join(json.Unmarshal([]byte(r.Labels), &j.Labels), json.Unmarshal([]byte(r.Steps), &j.Steps)); err != nil {
		return Job{}, fmt.Errorf("cijobs: the labels or the steps of the job %s: %w", r.ID, err)
	}
	if j.Status != Completed && (j.Superseded || runStatus == Completed || runStatus == Unknown) {
		j.Status = Unknown
		j.Steps = slices.Clone(j.Steps)
		for i := range j.Steps {
			if j.Steps[i].Status != Completed {
				j.Steps[i].Status = Unknown
			}
		}
	}
	return j, nil
}
