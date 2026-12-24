package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

const (
	// fireEvery is how often the loop fires the jobs that are due.
	fireEvery = 15 * time.Second
	// dueBatch is how many due jobs a tick fires at most: the others wait
	// for the next.
	dueBatch = 100
	// maxMessage is the longest message of a refusal that a job keeps, in
	// bytes.
	maxMessage = 1024
	// codeInternal is the code of a fire that the master itself couldn't
	// start, which its log explains.
	codeInternal = "internal_error"
)

// Start starts the loop that fires the jobs that are due, every 15 s from
// one tick after the start: a job whose time passed while the master was
// down fires once then, and counts on from then.
func (s *Service) Start(ctx context.Context) error {
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel, s.done = cancel, make(chan struct{})
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(fireEvery)
		defer ticker.Stop()
		for {
			select {
			case <-bg.Done():
				return
			case <-ticker.C:
			}
			s.fireDue(bg)
		}
	}()
	return nil
}

// Stop stops the loop, and waits until the fire in flight, if any, ends,
// or ctx is done. A run that a fire started goes on: the runs stop on
// their own.
func (s *Service) Stop(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// fireDue fires the jobs that are due now and not paused, the most overdue
// first, one at a time.
func (s *Service) fireDue(ctx context.Context) {
	now := s.now()
	rows, err := s.DB.Read().ListDueJobs(ctx, queries.ListDueJobsParams{Now: new(store.TimeToDB(now)), RowLimit: dueBatch})
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("jobs: can't list the jobs that are due", "error", err.Error())
		}
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		s.fire(ctx, row.Job, row.OwnerEmail, now)
	}
}

// fire fires the job, which is due at now:
//
//  1. Its owner: a job whose personal access token ended pauses with
//     TokenEnded; one whose owner is no longer an active user who holds
//     jobs.manage, playbook_runs.execute and a built-in's extra
//     permissions in the project, within that token's limits, pauses with
//     PermissionLost. Either fires job_not_started.
//  2. Its playbook: one whose content isn't what the owner approved is
//     refused with CodePlaybookChanged: nothing runs that its owner didn't
//     approve.
//  3. The run, which it starts as its owner, with its job_id. The run's
//     creation claims the fire in its transaction (claim): it checks the
//     playbook's content again, and records the fire, and the job's next
//     time, the schedule's next after now, unless the job was paused,
//     changed or deleted since it was read. So the run and the job's
//     advance commit together, or neither does.
//  4. Waiting, for a run of the same playbook that's in flight (RUN-09):
//     its next time stays, so the next tick tries again, and the times
//     that pass meanwhile are skipped, not stacked.
//  5. Refused, for any other refusal: its next time moves on, it records
//     the code and the message, and job_not_started fires.
//
// What it records after the start's answer, it records with a context
// that Stop doesn't cancel. A job that changed meanwhile records nothing,
// and raises nothing: the fire isn't its own any more.
func (s *Service) fire(ctx context.Context, j queries.Job, ownerEmail string, now time.Time) {
	log := s.Log.With("job_id", j.ID, "project_id", j.ProjectID)
	sched, err := ParseSchedule(j.Schedule, j.TimeZone)
	if err != nil {
		// Saved schedules parse: only another zoneinfo could refuse one.
		log.Error("jobs: a job's schedule doesn't parse", "error", err.Error())
		s.refused(ctx, j, Fire{At: now, Outcome: Refused, ErrorCode: CodeScheduleInvalid,
			ErrorMessage: "the job's schedule doesn't parse: change it"}, now.Add(24*time.Hour), log)
		return
	}

	owner, paused, err := s.owner(ctx, j, ownerEmail, now)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("jobs: can't check a job's owner", "error", err.Error())
		}
		return
	}
	if paused {
		return
	}
	hash, err := s.currentHash(ctx, j)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("jobs: can't read a job's playbook", "error", err.Error())
		}
		return
	}
	if hash != "" && hash != j.PlaybookContentHash {
		s.refused(ctx, j, refusal(now, playbookChanged(hash)), sched.Next(now), log)
		return
	}

	b, opened, err := s.bodyOf(ctx, j)
	if err != nil {
		log.Error("jobs: can't read a job", "error", err.Error())
		return
	}
	nr := b.newRun(j.ID)
	nr.Scheduled = true
	next := sched.Next(now)
	nr.InTx = func(ctx context.Context, q *queries.Queries, run playbookruns.Run) error {
		return s.claim(ctx, q, j, run, now, next)
	}
	runCtx := request.NewContext(ctx, request.Info{ID: ids.New(), Principal: owner})
	_, err = s.Runs.Create(runCtx, j.ProjectID, nr)
	opened.Wipe()
	ae, isApp := errors.AsType[*apperr.Error](relocate(err))
	switch {
	case err == nil:
		s.resolved(j.ProjectID, j.ID)
	case errors.Is(err, errNotClaimed):
		// Paused, changed or deleted since it was read: not this fire's.
	case isApp && ae.Code == playbookruns.CodeInProgress:
		f := Fire{At: now, Outcome: Waiting}
		for _, d := range ae.Details {
			if d.Location == "run_id" {
				f.RunID = d.Message
			}
		}
		s.record(ctx, j, f, store.TimeFromDB(*j.NextRunAt), log)
	case isApp && lostPermission(ae):
		// The owner lost a permission between the check and the start.
		if err := s.pauseAutomatically(context.WithoutCancel(ctx), j, PermissionLost, ae.Message, log); err != nil {
			log.Error("jobs: can't pause a job", "error", err.Error())
		}
	case isApp:
		s.refused(ctx, j, refusal(now, ae), next, log)
	case ctx.Err() == nil:
		log.Error("jobs: a job's run couldn't start", "error", err.Error())
		s.refused(ctx, j, Fire{At: now, Outcome: Refused, ErrorCode: codeInternal,
			ErrorMessage: "the master couldn't start the run: its log says why"}, next, log)
	}
}

// errNotClaimed is a fire whose job was paused, changed or deleted since
// the loop read it: its run isn't created.
var errNotClaimed = errors.New("jobs: the job changed since it was due")

// claim claims the job's fire in the transaction that creates its run: the
// run must be of the playbook as the owner approved it, and the job as the
// loop read it, due and not paused, which it makes due next at next, with
// the fire recorded as started. Otherwise the run isn't created.
func (s *Service) claim(ctx context.Context, q *queries.Queries, j queries.Job, run playbookruns.Run, now, next time.Time) error {
	if run.Playbook.ContentHash != j.PlaybookContentHash {
		return playbookChanged(run.Playbook.ContentHash)
	}
	n, err := s.writeFire(ctx, q, j, Fire{At: now, Outcome: Started, RunID: run.ID}, next)
	if err != nil {
		return err
	}
	if n == 0 {
		return errNotClaimed
	}
	return nil
}

// currentHash returns the stored hash of the content of the job's playbook
// now, which a fire compares with the approved one before it starts a run,
// or "" for a playbook that's gone, which is the start's to refuse. The
// run's start then hashes its copy itself, which claim compares again.
func (s *Service) currentHash(ctx context.Context, j queries.Job) (string, error) {
	switch {
	case j.BuiltinKey != nil:
		if s.Builtins == nil {
			return "", nil
		}
		b, err := s.Builtins.Get(*j.BuiltinKey)
		if err != nil {
			return "", nil
		}
		return b.ContentHash, nil
	case j.PlatformPlaybookID != nil:
		row, err := s.DB.Read().GetPlatformPlaybookPin(ctx, *j.PlatformPlaybookID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return row.ContentHash, err
	default:
		row, err := s.DB.Read().GetPlaybookPin(ctx, queries.GetPlaybookPinParams{ProjectID: j.ProjectID, ID: deref(j.PlaybookID)})
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return row.ContentHash, err
	}
}

// refusal returns the refused fire at the time at, of the start's error.
func refusal(at time.Time, e *apperr.Error) Fire {
	return Fire{At: at, Outcome: Refused, ErrorCode: e.Code, ErrorMessage: clip(e.Message, maxMessage)}
}

// lostPermission reports whether the start's refusal says that its caller,
// the job's owner, may not run it: a permission that they lack, a user who
// isn't active, or a project that they don't see. Any other refusal is a
// refusal of the run.
func lostPermission(e *apperr.Error) bool {
	return e.Kind == apperr.Forbidden && e.Code == rbac.CodePermissionDenied ||
		e.Kind == apperr.Unauthenticated ||
		e.Kind == apperr.NotFound && e.Code == rbac.ErrProjectNotFound.Code
}

// owner returns the job's owner as the principal of its runs, with the
// limits of the personal access token with which they set the job up, if
// any; or it pauses the job, and reports that it did, when that token
// ended, or the owner no longer holds what the job needs.
func (s *Service) owner(ctx context.Context, j queries.Job, email string, now time.Time) (request.Principal, bool, error) {
	log := s.Log.With("job_id", j.ID, "project_id", j.ProjectID)
	p := request.Principal{Kind: request.User, ID: j.OwnerID, Email: email, Method: request.MethodSession}
	if j.PatID != nil {
		ended, err := pats.Ended(ctx, s.DB.Read(), *j.PatID, now)
		if err != nil {
			return p, false, err
		}
		if ended != "" {
			return p, true, s.pauseAutomatically(ctx, j, TokenEnded, pats.Stopped(ended), log)
		}
		t, err := pats.Limits(ctx, s.DB.Read(), j.OwnerID, *j.PatID)
		if errors.Is(err, pats.ErrInvalid) {
			return p, true, s.pauseAutomatically(ctx, j, TokenEnded, pats.Stopped(pats.EndedRevoked), log)
		}
		if err != nil {
			return p, false, err
		}
		p.Method, p.Token = request.MethodPAT, t
	}
	need := []rbac.Permission{rbac.JobsManage, rbac.PlaybookRunsExecute}
	if j.BuiltinKey != nil && s.Builtins != nil {
		if b, err := s.Builtins.Get(*j.BuiltinKey); err == nil {
			need = append(need, b.ExtraPermissions...)
		}
	}
	for _, perm := range need {
		ok, err := s.RBAC.HoldsAs(ctx, p, perm, j.ProjectID)
		if err != nil {
			return p, false, err
		}
		if !ok {
			why := "its owner is no longer an active member who holds " + string(perm) + " in the project"
			if p.Token != nil {
				why += ", within the limits of the personal access token that set it up"
			}
			return p, true, s.pauseAutomatically(ctx, j, PermissionLost, why+": a resume by someone who does takes it over", log)
		}
	}
	return p, false, nil
}

// pauseAutomatically pauses the job, as the master, for the reason,
// PermissionLost or TokenEnded, unless someone changed it meanwhile:
// records job.paused by the system, and fires job_not_started.
func (s *Service) pauseAutomatically(ctx context.Context, j queries.Job, reason, why string, log *slog.Logger) error {
	var n int64
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		n, err = q.PauseJobAutomatically(ctx, queries.PauseJobAutomaticallyParams{
			ProjectID: j.ProjectID, ID: j.ID, Now: new(store.TimeToDB(s.now())), Reason: &reason,
			WasUpdatedAt: j.UpdatedAt,
		})
		if err != nil || n == 0 {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobPaused, Actor: audit.System, ProjectID: j.ProjectID, TargetType: TargetType, TargetID: j.ID,
			Details: audit.Details{"name": j.Name, "reason": reason, "owner_id": j.OwnerID, "why": clip(why, maxMessage)},
		})
	})
	if err != nil {
		return fmt.Errorf("jobs: pause the job %s: %w", j.ID, err)
	}
	if n > 0 && s.Alerts != nil {
		s.Alerts.JobNotStarted(j.ProjectID, j.ID, j.Name, fmt.Sprintf("Job %s paused (%s): %s", j.Name, reason, why))
	}
	return nil
}

// refused records the job's refused fire, and its next time, and
// job.fire_refused by the system, and fires job_not_started, unless the job
// was paused, changed or deleted since it was read. A fire refused as the
// job's last was, with the same code and message, since nobody changed the
// job, records no event again (#231): a job of every minute whose playbook
// changed records it once per change, whose content its message names,
// rather than at each fire until someone approves it.
func (s *Service) refused(ctx context.Context, j queries.Job, f Fire, next time.Time, log *slog.Logger) {
	var n int64
	again := refusedAgain(j, f)
	err := s.DB.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, q *queries.Queries) error {
		var err error
		if n, err = s.writeFire(ctx, q, j, f, next); err != nil || n == 0 || again {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobFireRefused, Actor: audit.System, ProjectID: j.ProjectID, TargetType: TargetType, TargetID: j.ID,
			Details: audit.Details{"name": j.Name, "code": f.ErrorCode},
		})
	})
	if err != nil {
		log.Error("jobs: can't record a job's fire", "error", err.Error())
		return
	}
	if n > 0 && s.Alerts != nil {
		s.Alerts.JobNotStarted(j.ProjectID, j.ID, j.Name,
			fmt.Sprintf("Job %s didn't start a run (%s): %s", j.Name, f.ErrorCode, f.ErrorMessage))
	}
}

// refusedAgain reports whether the refused fire f is refused as the job's
// last fire was, with its code and its message, and nobody changed or
// resumed the job since, which moves its updated_at on.
func refusedAgain(j queries.Job, f Fire) bool {
	message := f.ErrorMessage
	if message == "" {
		message = f.ErrorCode
	}
	return deref(j.LastFireOutcome) == Refused && deref(j.LastFireErrorCode) == f.ErrorCode &&
		deref(j.LastFireErrorMessage) == message && j.LastFireAt != nil && *j.LastFireAt >= j.UpdatedAt
}

// record records the job's fire, and its next time, unless the job was
// paused, changed or deleted since it was read.
func (s *Service) record(ctx context.Context, j queries.Job, f Fire, next time.Time, log *slog.Logger) {
	err := s.DB.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, q *queries.Queries) error {
		_, err := s.writeFire(ctx, q, j, f, next)
		return err
	})
	if err != nil {
		log.Error("jobs: can't record a job's fire", "error", err.Error())
	}
}

// writeFire writes the job's fire, and makes it due next at next, unless
// someone paused, changed or deleted it since it was read, and reports
// whether it did.
func (s *Service) writeFire(ctx context.Context, q *queries.Queries, j queries.Job, f Fire, next time.Time) (int64, error) {
	params := queries.RecordJobFireParams{
		ProjectID: j.ProjectID, ID: j.ID, At: new(store.TimeToDB(f.At)), Outcome: &f.Outcome,
		RunID: nonEmpty(f.RunID), ErrorCode: nonEmpty(f.ErrorCode), ErrorMessage: nonEmpty(f.ErrorMessage),
		WasDueAt: j.NextRunAt, WasUpdatedAt: j.UpdatedAt, NextRunAt: new(store.TimeToDB(next)),
	}
	if f.Outcome == Refused && f.ErrorMessage == "" {
		params.ErrorMessage = new(f.ErrorCode)
	}
	return q.RecordJobFire(ctx, params)
}
