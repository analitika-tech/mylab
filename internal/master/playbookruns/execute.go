package playbookruns

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/runner"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

// execute executes the run, which Create created, in the background: it
// runs the job, with the run's output through the pipeline into its store
// and its stream, then records how the run ended, and ends the stream.
//
// ctx is cancelled when someone cancels the run (errCancelled), and when
// its output can't be stored (output.ErrStoreFailed): a run that nobody can
// observe must not go on changing servers.
func (s *Service) execute(ctx context.Context, a *activeRun, run Run, job runner.Job, set *redact.Set) {
	defer s.runs.Done()
	defer a.cancel(nil)
	defer wipe(job)
	log := s.Log.With("run_id", run.ID, "project_id", run.ProjectID)

	// The output's store goes on as the run is cancelled, so that its last
	// words are kept.
	w := output.NewWriter(context.WithoutCancel(ctx), set, s.outputStore(run.ProjectID, run.ID), a.stream,
		func(err error) { a.cancel(err) })
	job.Started = func() { s.started(run, log) }
	res := s.Executor.Run(ctx, job, w)
	var verifyErr error
	if a.verify != nil && res.Err == nil && !res.Cancelled && !res.TimedOut && res.ExitCode == 0 && ctx.Err() == nil {
		// The built-in's check, whose lines go to the output.
		verifyErr = a.verify(ctx, w)
	}
	closeErr := w.Close()

	o := outcomeOf(res, context.Cause(ctx), closeErr, verifyErr)
	switch o.code {
	case ErrorRunnerError:
		log.Error("a playbook run couldn't execute", "error", res.Err.Error())
	case ErrorOutputPersistFailed:
		log.Error("the output of a playbook run can't be stored: the run is cancelled", "error",
			errors.Join(context.Cause(ctx), closeErr).Error())
	case ErrorVerificationFailed:
		log.Warn("the check of a built-in playbook's run failed", "error", verifyErr.Error())
	}
	s.finish(run, o, log)
	a.stream.End()
	s.mu.Lock()
	delete(s.active, run.ID)
	s.mu.Unlock()
	if a.cleanup != nil {
		a.cleanup()
	}
}

// outcome is how a run ended: its status, its exit code, and its error's
// code and message, for a failed run.
type outcome struct {
	status   Status
	exitCode *int
	code     string
	message  string
}

// outcomeOf returns the outcome of a run that ended with res, whose
// context's cause is cause, whose output's Close returned closeErr, and
// whose built-in's check, if any, returned verifyErr.
func outcomeOf(res runner.Result, cause, closeErr, verifyErr error) outcome {
	var o outcome
	if res.ExitCode >= 0 {
		o.exitCode = new(res.ExitCode)
	}
	switch {
	case errors.Is(cause, output.ErrStoreFailed) || errors.Is(closeErr, output.ErrStoreFailed):
		o.status, o.code = Failed, ErrorOutputPersistFailed
		o.message = "the master couldn't store the run's output, so it cancelled the run, which nobody could follow"
	case res.TimedOut:
		o.status, o.code = Failed, ErrorTimeout
		o.message = "the run took longer than its timeout, so the master stopped it"
	case errors.Is(res.Err, runner.ErrShuttingDown) || errors.Is(cause, runner.ErrShuttingDown):
		o.status, o.code = Failed, ErrorMasterRestarted
		o.message = "the master stopped during the run, which it then stopped"
	case res.Cancelled || errors.Is(cause, errCancelled):
		o.status = Cancelled
	case res.Err != nil:
		o.status, o.code = Failed, ErrorRunnerError
		o.message = "the master couldn't execute the run: its log says why"
	case verifyErr != nil:
		o.status, o.code = Failed, ErrorVerificationFailed
		o.message = "the check after the playbook failed: " + verifyErr.Error()
	case res.ExitCode == 0:
		o.status = Succeeded
	default:
		o.status, o.code = Failed, ErrorAnsibleFailed
		o.message = "ansible-playbook exited with the status " + strconv.Itoa(res.ExitCode)
	}
	return o
}

// started marks the run running, once the runner has a uid for it, unless
// it was cancelled meanwhile, and publishes it.
func (s *Service) started(run Run, log *slog.Logger) {
	err := s.DB.WriteTx(context.Background(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.StartPlaybookRun(ctx, queries.StartPlaybookRunParams{
			ProjectID: run.ProjectID,
			ID:        run.ID,
			StartedAt: new(store.TimeToDB(s.now())),
		})
		if noRows(err) {
			// Cancelled while it was queued.
			return nil
		}
		if err != nil {
			return err
		}
		r, err := runOf(row)
		if err != nil {
			return err
		}
		if err := nameJobs(ctx, q, r.ProjectID, r); err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, r)
	})
	if err != nil {
		log.Error("can't mark a playbook run running", "error", err.Error())
	}
}

// finish records how the run ended, unless it had finished already, as a
// run cancelled while it was queued has: it records
// playbook_run.finished, by the master, and publishes the run. A run that
// the master's stop interrupted gets InterruptedLine at the end of its
// output.
func (s *Service) finish(run Run, o outcome, log *slog.Logger) {
	err := s.DB.WriteTx(context.Background(), func(ctx context.Context, q *queries.Queries) error {
		if o.code == ErrorMasterRestarted {
			if err := appendLine(ctx, q, run.ProjectID, run.ID, InterruptedLine); err != nil {
				return err
			}
		}
		return s.end(ctx, q, run.ProjectID, run.ID, o)
	})
	if err != nil {
		log.Error("can't record how a playbook run ended", "status", o.status, "error", err.Error())
	}
}

// end records the outcome of the project's run with the ID, through q,
// unless it had finished already, records playbook_run.finished by the
// master, and publishes the run.
func (s *Service) end(ctx context.Context, q *queries.Queries, projectID, id string, o outcome) error {
	params := queries.FinishPlaybookRunParams{
		ProjectID:  projectID,
		ID:         id,
		Status:     string(o.status),
		FinishedAt: new(store.TimeToDB(s.now())),
	}
	if o.exitCode != nil {
		params.ExitCode = new(int64(*o.exitCode))
	}
	if o.code != "" {
		params.ErrorCode, params.ErrorMessage = &o.code, &o.message
	}
	row, err := q.FinishPlaybookRun(ctx, params)
	if noRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	r, err := runOf(row)
	if err != nil {
		return err
	}
	if err := nameJobs(ctx, q, projectID, r); err != nil {
		return err
	}
	if err := s.recordFinished(ctx, q, r, audit.System); err != nil {
		return err
	}
	return s.Publisher.Updated(ctx, r)
}

// appendLine appends the line to the output of the project's run, through
// q: on a line of its own, as the next chunk.
func appendLine(ctx context.Context, q *queries.Queries, projectID, runID, line string) error {
	last, err := q.LastPlaybookRunOutput(ctx, queries.LastPlaybookRunOutputParams{ProjectID: projectID, RunID: runID})
	if err != nil {
		return err
	}
	text, seq := line+"\n", int64(1)
	if len(last) > 0 {
		seq = last[0].Seq + 1
		if last[0].LastChar != "\n" {
			text = "\n" + text
		}
	}
	err = q.AppendPlaybookRunOutput(ctx, queries.AppendPlaybookRunOutputParams{
		ProjectID: projectID, RunID: runID, Seq: seq, Text: text,
	})
	if err != nil {
		return err
	}
	return q.AddPlaybookRunOutputBytes(ctx, queries.AddPlaybookRunOutputBytesParams{
		ProjectID: projectID, ID: runID, N: int64(len(text)),
	})
}

// runOutput is the output of a run in the database: the store and the
// reader of its chunks.
type runOutput struct {
	s                *Service
	projectID, runID string
}

// outputStore returns the store of the output of the project's run with
// the ID.
func (s *Service) outputStore(projectID, runID string) *runOutput {
	return &runOutput{s: s, projectID: projectID, runID: runID}
}

// Append stores the chunk, and adds its size to the run's, in one
// transaction.
func (o *runOutput) Append(ctx context.Context, c output.Chunk, truncated bool) error {
	if o.s.appendHook != nil {
		if err := o.s.appendHook(c); err != nil {
			return err
		}
	}
	return o.s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		err := q.AppendPlaybookRunOutput(ctx, queries.AppendPlaybookRunOutputParams{
			ProjectID: o.projectID, RunID: o.runID, Seq: c.Seq, Text: c.Text,
		})
		if err != nil {
			return err
		}
		var flag int64
		if truncated {
			flag = 1
		}
		return q.AddPlaybookRunOutputBytes(ctx, queries.AddPlaybookRunOutputBytesParams{
			ProjectID: o.projectID, ID: o.runID, N: int64(len(c.Text)), Truncated: flag,
		})
	})
}

// Chunks returns up to limit of the stored chunks after the one numbered
// after.
func (o *runOutput) Chunks(ctx context.Context, after int64, limit int) ([]output.Chunk, error) {
	rows, err := o.s.DB.Read().ListPlaybookRunOutput(ctx, queries.ListPlaybookRunOutputParams{
		ProjectID: o.projectID, RunID: o.runID, AfterSeq: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("playbookruns: read the output of the run %s: %w", o.runID, err)
	}
	chunks := make([]output.Chunk, len(rows))
	for i, row := range rows {
		chunks[i] = output.Chunk{Seq: row.Seq, Text: row.Text}
	}
	return chunks, nil
}

// Output is the output of a run, which Service.Output opens for reading.
type Output struct {
	o *runOutput
}

// Output returns the output of the run with the ID of the project with
// the ID. The caller needs playbook_runs.read in the project. A run of
// another project is ErrNotFound.
func (s *Service) Output(ctx context.Context, projectID, id string) (*Output, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsRead, projectID); err != nil {
		return nil, err
	}
	if _, err := s.state(ctx, projectID, id); err != nil {
		return nil, err
	}
	return &Output{o: s.outputStore(projectID, id)}, nil
}

// state returns the state of the project's run with the ID.
func (s *Service) state(ctx context.Context, projectID, id string) (State, error) {
	row, err := s.DB.Read().GetPlaybookRunState(ctx, queries.GetPlaybookRunStateParams{ProjectID: projectID, ID: id})
	if err != nil {
		return State{}, runErrors.Translate(err)
	}
	return stateOf(row), nil
}

// Follow sends the run's output to send, a chunk at a time, after the one
// numbered after: the stored chunks, then the live ones, until the run has
// finished, and returns how it ended. send gets each chunk once, in order,
// as one unit, so that a replay sends what the live stream did. It returns
// early with the error of send, or ctx's cause once ctx is done.
func (out *Output) Follow(ctx context.Context, after int64, send func(output.Chunk) error) (State, error) {
	o := out.o
	o.s.mu.Lock()
	var stream *output.Stream
	if a := o.s.active[o.runID]; a != nil {
		stream = a.stream
	}
	o.s.mu.Unlock()
	// A run that this process doesn't execute has finished: its output is
	// complete.
	if _, err := output.Follow(ctx, o, stream, after, send); err != nil {
		return State{}, err
	}
	st, err := o.s.state(ctx, o.projectID, o.runID)
	if err != nil {
		return State{}, err
	}
	if !st.Status.Finished() {
		return State{}, fmt.Errorf("playbookruns: the output of the run %s ended, and the run is %s", o.runID, st.Status)
	}
	return st, nil
}

// WriteText writes the run's stored output to w, as it is so far.
func (out *Output) WriteText(ctx context.Context, w io.Writer) error {
	var after int64
	for {
		chunks, err := out.o.Chunks(ctx, after, 64)
		if err != nil {
			return err
		}
		for _, c := range chunks {
			if _, err := io.WriteString(w, c.Text); err != nil {
				return err
			}
			after = c.Seq
		}
		if len(chunks) < 64 {
			return nil
		}
	}
}

// Start ends the runs that a restart interrupted, before the API serves
// (DESIGN §4): those still queued or running fail with master_restarted,
// and get InterruptedLine at the end of their output.
func (s *Service) Start(ctx context.Context) error {
	n, err := s.Recover(ctx)
	if n > 0 {
		s.Log.Warn("ended the playbook runs that a restart interrupted", "count", n)
	}
	if err != nil {
		return fmt.Errorf("end the playbook runs that a restart interrupted: %w", err)
	}
	return nil
}

// Recover ends the runs still queued or running, of every project, as
// failed with master_restarted, each in a transaction of its own, which
// appends InterruptedLine to its output, records playbook_run.finished, by
// the master, and publishes the run. It returns how many it ended. It's
// for startup, when no run executes.
func (s *Service) Recover(ctx context.Context) (int, error) {
	rows, err := s.DB.Read().ListUnfinishedPlaybookRuns(ctx)
	if err != nil {
		return 0, err
	}
	o := outcome{status: Failed, code: ErrorMasterRestarted, message: "the master restarted during the run"}
	for i, row := range rows {
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if err := appendLine(ctx, q, row.ProjectID, row.ID, InterruptedLine); err != nil {
				return err
			}
			return s.end(ctx, q, row.ProjectID, row.ID, o)
		})
		if err != nil {
			return i, fmt.Errorf("the run %s: %w", row.ID, err)
		}
	}
	return len(rows), nil
}

// Stop cancels the runs in flight, as the master stops, and waits until
// they've recorded how they ended, or ctx is done. The runner, which stops
// first, has cancelled them already.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	for _, a := range s.active {
		a.cancel(runner.ErrShuttingDown)
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("playbookruns: runs are still ending: %w", context.Cause(ctx))
	}
}

const (
	// pruneEvery is how often the retention job runs.
	pruneEvery = 24 * time.Hour
	// pruneBatch is how many runs a transaction of Prune deletes at most,
	// with their output, so that it never holds the write lock for long.
	pruneBatch = 100
)

// Prune deletes the runs that finished before the time before, with their
// output, in batches of a transaction each, and returns how many it
// deleted. It never deletes a run that's queued or running.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteFinishedPlaybookRunsBefore(ctx, queries.DeleteFinishedPlaybookRunsBeforeParams{
				Before:   new(store.TimeToDB(before)),
				RowLimit: pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("playbookruns: delete the runs that finished before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < pruneBatch {
			return total, nil
		}
	}
}

// RetentionJob returns the lifecycle component that deletes the finished
// runs older than MYLAB_RUN_RETENTION, with their output: in the
// background at startup, and then every day.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "playbook run retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx, s.now().Add(-s.cfg.Retention))
		if n > 0 {
			s.Log.Info("deleted the playbook runs past their retention", "count", n,
				"retention", s.cfg.Retention.String())
		}
		return err
	})
}
