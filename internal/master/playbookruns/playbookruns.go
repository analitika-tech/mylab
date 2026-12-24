// Package playbookruns is the runs of playbooks in the projects (DESIGN §5,
// §6.6, §6.7): of their own, of the platform's, and of the built-in ones.
// They're long-running operations that a request starts, and that the
// master executes in the background, with the runner (RUN-01), one at a
// time per project (P22).
//
// A run copies the playbook as it is when the run is created, and targets
// the project's servers, or some of them. It's queued until the runner has
// a uid for it, then running, then succeeded, failed or cancelled. Its
// output, masked with the project's mask set as it was when the run was
// created, is stored in chunks, which its followers get live, and again
// when they reconnect (package output).
//
// A restart interrupts the runs in flight: at startup, before the API
// serves, the runs still queued or running fail with master_restarted.
// A daily job deletes the finished runs past MYLAB_RUN_RETENTION, with
// their output.
package playbookruns

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/extravars"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/master/platformplaybooks"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/runner"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TargetType is the target type of the audit events about runs.
const TargetType = "playbook_run"

// Status is a run's status.
type Status string

// The statuses of a run.
const (
	// Queued: the run waits for a uid of the runner.
	Queued Status = "queued"
	// Running: ansible-playbook runs.
	Running Status = "running"
	// Succeeded: it exited with 0.
	Succeeded Status = "succeeded"
	// Failed: it didn't, or the run couldn't execute; Error says why.
	Failed Status = "failed"
	// Cancelled: someone cancelled the run.
	Cancelled Status = "cancelled"
)

// Statuses are the statuses, in the order of a run's life.
var Statuses = []Status{Queued, Running, Succeeded, Failed, Cancelled}

// Finished reports whether a run with the status has finished.
func (s Status) Finished() bool {
	return s == Succeeded || s == Failed || s == Cancelled
}

// The codes of the errors of failed runs.
const (
	// ErrorAnsibleFailed: ansible-playbook exited with another status
	// than 0, which the run's exit code is.
	ErrorAnsibleFailed = "ansible_failed"
	// ErrorTimeout: the run took longer than its timeout.
	ErrorTimeout = "timeout"
	// ErrorMasterRestarted: the master stopped during the run.
	ErrorMasterRestarted = "master_restarted"
	// ErrorOutputPersistFailed: the master couldn't store the run's
	// output, so it cancelled the run, which nobody could have followed.
	ErrorOutputPersistFailed = "output_persist_failed"
	// ErrorRunnerError: the runner couldn't execute the run.
	ErrorRunnerError = "runner_error"
	// ErrorVerificationFailed: the check that a built-in playbook runs
	// after it failed (RUN-04).
	ErrorVerificationFailed = "verification_failed"
)

// The limits of a run's inputs.
const (
	// MaxExtraVarsBytes is the size of the largest extra vars, as JSON.
	MaxExtraVarsBytes = 256 << 10
	// MinTimeout is the shortest timeout of a run. The longest is
	// MYLAB_RUN_MAX_DURATION.
	MinTimeout = time.Minute
)

// InterruptedLine ends the output of a run that the master's stop
// interrupted.
const InterruptedLine = "[run interrupted: master restarted]"

// PlaybookRef is the playbook that a run copied, as it was when the run
// was created.
type PlaybookRef struct {
	// ID is the ID of the project's playbook, and PlatformID that of the
	// platform playbook (RES-06): one of them at most, and neither for a
	// built-in playbook, or once the playbook is deleted.
	ID         string
	PlatformID string
	// BuiltinKey names the built-in playbook (RUN-04), or is "" for a
	// saved one.
	BuiltinKey string
	Name       string
	// Version is the saved playbook's version, or 0 for a built-in one.
	Version int64
	// ContentHash is the SHA-256 of the content, in lower-case hex.
	ContentHash string
}

// VariableUsed is a variable that a run used: its name, its version, whether
// it's secret, and whether it's the project's or the platform's, never its
// value (RUN-03, RES-07).
type VariableUsed struct {
	Name    string
	Version int64
	Secret  bool
	Scope   variables.Scope
}

// Error is why a run failed: one of the codes above, and what it means,
// for people.
type Error struct {
	Code    string
	Message string
}

// Run is a run of a playbook.
type Run struct {
	ID        string
	ProjectID string
	Playbook  PlaybookRef
	// Content is the playbook that the run executes, or "" in a list.
	Content string
	Mode    runner.Mode
	Status  Status
	// ServerIDs are the servers that the run targets, in the order of
	// their names when it was created: none for a platform playbook that
	// runs on the master alone.
	ServerIDs []string
	// ExtraVarKeys are the top-level keys of the run's extra vars,
	// sorted: their values aren't stored.
	ExtraVarKeys  []string
	VariablesUsed []VariableUsed
	// Timeout is how long ansible-playbook may execute.
	Timeout time.Duration
	// ExitCode is ansible-playbook's exit status, or nil when it didn't
	// exit by itself, or hasn't yet.
	ExitCode *int
	// Error is why the run failed, or nil when it didn't.
	Error *Error
	// OutputBytes is the size of the stored output, and OutputTruncated
	// reports whether it reached output.MaxBytes, after which the run's
	// output isn't stored.
	OutputBytes     int64
	OutputTruncated bool
	CreatedAt       time.Time
	// CreatedBy is the ID of the user who started the run.
	CreatedBy string
	// StartedAt is when the run got a uid and started to execute, and
	// FinishedAt when it finished: zero until then.
	StartedAt  time.Time
	FinishedAt time.Time
	// CancelledBy is the ID of the user who cancelled the run, or "".
	CancelledBy string
	// Job is the job that started the run (RUN-10), at its time or by Run
	// now, or nil for a run that someone started, and once the job is
	// deleted.
	Job *JobRef
}

// JobRef is the job of a run: its ID, and its name now.
type JobRef struct {
	ID, Name string
}

// State is how a run is, or ended.
type State struct {
	Status   Status
	ExitCode *int
	Error    *Error
}

// NewRun is what Create needs to start a run.
type NewRun struct {
	// PlaybookID is the ID of the project's playbook to run,
	// PlatformPlaybookID that of the platform playbook to run (RES-06), and
	// Builtin the key of the built-in playbook to run (RUN-04): one of the
	// three.
	PlaybookID         string
	PlatformPlaybookID string
	Builtin            string
	// Mode is runner.ModeRun, the default, or runner.ModeCheck.
	Mode runner.Mode
	// ServerIDs are the servers to target, of the project. None means
	// every server of the project, or no server for a platform playbook
	// that runs on the master alone, which takes none.
	ServerIDs []string
	// ExtraVars, if any, is a JSON object of at most MaxExtraVarsBytes,
	// which the run passes to ansible-playbook as extra vars.
	ExtraVars []byte
	// Timeout is how long ansible-playbook may execute, from MinTimeout
	// to MYLAB_RUN_MAX_DURATION. Zero means the most.
	Timeout time.Duration
	// JobID is the job of the project that starts the run (RUN-10), or
	// "": the run records it, and its playbook_run.started event too.
	// Scheduled says that the job's schedule started it, rather than a
	// person's Run now: the event records it too.
	JobID     string
	Scheduled bool
	// InTx, when it's set, runs in the transaction that creates the run,
	// with the run, before its event is recorded: an error refuses the run,
	// which isn't created, and Create returns it. A job claims its fire
	// with it, so that the run and the job's next time commit together.
	InTx func(ctx context.Context, q *queries.Queries, run Run) error
}

// Filter selects runs. The zero Filter selects every run, and each field
// that's set narrows the selection.
type Filter struct {
	PlaybookID         string
	PlatformPlaybookID string
	BuiltinKey         string
	JobID              string
	Status             Status
}

// Executor executes runs, as runner.Runner does.
type Executor interface {
	// Check returns nil when runs can execute, and otherwise
	// runner.ErrUnavailable, or runner.ErrShuttingDown.
	Check() error
	// Run runs the job, writes its output to out, and returns how it
	// ended, as runner.Runner.Run does.
	Run(ctx context.Context, job runner.Job, out io.Writer) runner.Result
}

// Publisher publishes the changes of runs, as the event
// playbook_run.updated, which package playbookrunsapi declares: the
// service doesn't know how the API shows a run.
type Publisher interface {
	// Updated publishes the run, which changed in the write transaction
	// that ctx is in, once it commits.
	Updated(ctx context.Context, r Run) error
}

// The codes of the errors about runs whose details vary.
const (
	// CodeInProgress is the code of the conflict of a run that another
	// run of the same playbook in the project, queued or running, keeps
	// from starting (RUN-09), and of a project's deletion that any active
	// run refuses.
	CodeInProgress = "run_in_progress"
	// CodeUnknownServers is the code of a run that targets servers that
	// aren't the project's.
	CodeUnknownServers = "unknown_servers"
	// CodeHostKeyPending is the code of a run that targets servers whose
	// pending host keys wait to be accepted.
	CodeHostKeyPending = "host_key_pending"
	// CodeServerNamedLocalhost is the code of a run of a platform playbook
	// in a project with a server called localhost, which would take the
	// master's place in its plays.
	CodeServerNamedLocalhost = "server_named_localhost"
	// CodeBuiltinClusterTypeMismatch is the code of a run of a built-in
	// for another cluster type than the project's.
	CodeBuiltinClusterTypeMismatch = "builtin_cluster_type_mismatch"
	// CodeBuiltinClusterSourceMismatch is the code of a run of a built-in
	// that forms the cluster's nodes in a project whose cluster is
	// connected, which myLab never forms (K8S-11).
	CodeBuiltinClusterSourceMismatch = "builtin_cluster_source_mismatch"
	// CodeExtraVarReserved is the code of extra vars with a top-level key
	// that's reserved (ReservedExtraVar).
	CodeExtraVarReserved = "extra_var_reserved"
	// CodeSecretReference is the code of a built-in's parameters whose
	// secret references name variables that don't exist, or that aren't
	// secret (RUN-11).
	CodeSecretReference = "secret_reference_invalid"
	// CodeDatabaseServer is the code of a run of a built-in that forms the
	// cluster which targets a database server, or in a project whose
	// servers are all database servers (RES-09).
	CodeDatabaseServer = "database_server"
	// CodeExtraVarsTemplated is the code of extra vars that hold a template
	// in a run of a platform playbook that takes variables from the platform
	// alone (RES-10), which takes them as they are.
	CodeExtraVarsTemplated = "extra_vars_templated"
)

// The errors about runs, besides rbac.ErrProjectNotFound, playbooks'
// errors, runner.ErrUnavailable and the validation errors.
var (
	// ErrNotFound is a run that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "run_not_found", "the run doesn't exist")
	// ErrFinished is the cancellation of a run that has finished.
	ErrFinished = apperr.New(apperr.Conflict, "run_finished", "the run has finished: there's nothing to cancel")
	// ErrNoServers is a run in a project without servers.
	ErrNoServers = apperr.New(apperr.Validation, "no_servers",
		"the project has no servers: add one before running a playbook")
	// errInProgress is CodeInProgress of a start, without the ID of the
	// run, which inProgress adds.
	errInProgress = apperr.New(apperr.Conflict, CodeInProgress,
		"this playbook has a run queued or running in the project: wait for it to finish, or cancel it")
	// errProjectInProgress is CodeInProgress of a project's deletion,
	// which any active run refuses.
	errProjectInProgress = apperr.New(apperr.Conflict, CodeInProgress,
		"the project has a run queued or running: wait for it to finish, or cancel it")
	// errBuiltinNotFound is a built-in that doesn't exist.
	errBuiltinNotFound = builtins.ErrNotFound.WithDetails(
		apperr.Detail{Location: "body.builtin", Message: "isn't a built-in playbook"})
	// errPlaybookNotFound is a playbook that the project doesn't have.
	errPlaybookNotFound = playbooks.ErrNotFound.WithDetails(
		apperr.Detail{Location: "body.playbook_id", Message: "isn't a playbook of the project"})
	// errPlatformPlaybookNotFound is a platform playbook that doesn't exist.
	errPlatformPlaybookNotFound = platformplaybooks.ErrNotFound.WithDetails(
		apperr.Detail{Location: "body.platform_playbook_id", Message: "isn't a platform playbook"})
)

// inProgress returns the conflict of a start with the run with the ID, of
// the same playbook, which is queued or running.
func inProgress(runID string) error {
	return errInProgress.WithDetails(apperr.Detail{Location: "run_id", Message: runID})
}

// runErrors translates the errors of the runs queries.
var runErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		// The indexes of the active runs of a playbook (RUN-09): the check in
		// the same transaction comes first, and names the run.
		"playbook_runs.playbook_id":                                    errInProgress,
		"playbook_runs.project_id, playbook_runs.platform_playbook_id": errInProgress,
		"playbook_runs.project_id, playbook_runs.builtin_key":          errInProgress,
	},
}

// Config is the configuration of the runs (DESIGN §4).
type Config struct {
	// MaxDuration is the longest timeout of a run, and the default
	// (MYLAB_RUN_MAX_DURATION).
	MaxDuration time.Duration
	// Retention is how long a finished run is kept, with its output
	// (MYLAB_RUN_RETENTION).
	Retention time.Duration
}

// Deps are the services that the runs use.
type Deps struct {
	DB        *store.DB
	RBAC      *rbac.Service
	Projects  *projects.Service
	Playbooks *playbooks.Service
	// PlatformPlaybooks are the platform's playbooks, which every project
	// runs.
	PlatformPlaybooks *platformplaybooks.Service
	Servers           *servers.Service
	SSHKeys           *sshkeys.Service
	Variables         *variables.Service
	Audit             *audit.Recorder
	Builtins          *builtins.Registry
	Executor          Executor
	Publisher         Publisher
	Log               *slog.Logger
}

// Service starts, follows, cancels and lists runs. It's one of the
// master's components: Start ends the runs that a restart interrupted,
// before the API serves, and Stop waits until the runs in flight have
// recorded how they ended. It's safe for concurrent use.
type Service struct {
	Deps
	cfg Config
	now func() time.Time
	// appendHook, when set, runs before each chunk of output is stored,
	// and fails the store with its error, for tests.
	appendHook func(c output.Chunk) error

	mu sync.Mutex
	// active holds the runs that this process executes, by their IDs,
	// from just before they're created until they've finished.
	active map[string]*activeRun
	// runs counts the runs in flight.
	runs sync.WaitGroup
}

// activeRun is a run that the process executes.
type activeRun struct {
	// stream hands its output to its followers.
	stream *output.Stream
	// cancel cancels it, with a cause: errCancelled, or the error of the
	// output's store.
	cancel context.CancelCauseFunc
	// verify, when set, verifies a run of a built-in whose playbook
	// succeeded, and cleanup undoes what preparing it did, once it ends.
	verify  func(ctx context.Context, out io.Writer) error
	cleanup func()
}

// errCancelled is the cause of the cancellation of a run that someone
// cancelled.
var errCancelled = errors.New("playbookruns: the run was cancelled")

// New returns the Service of the runs in d.DB, with cfg. It adds the guard
// that refuses to delete a project with a run queued or running to
// d.Projects.
func New(d Deps, cfg Config) *Service {
	s := &Service{Deps: d, cfg: cfg, now: time.Now, active: map[string]*activeRun{}}
	if d.Projects != nil {
		d.Projects.AddDeleteGuard(s.deleteGuard)
	}
	return s
}

// List returns up to limit of the runs of the project with the ID that f
// selects, without their playbooks' content, newest first, from the one
// before the ID before, or from the newest when it's "". The caller needs
// playbook_runs.read in the project.
func (s *Service) List(ctx context.Context, projectID string, f Filter, before string, limit int) ([]Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsRead, projectID); err != nil {
		return nil, err
	}
	params := queries.ListPlaybookRunsParams{
		ProjectID: projectID,
		BeforeID:  maxID,
		RowLimit:  int64(limit),
	}
	if before != "" {
		params.BeforeID = before
	}
	if f.PlaybookID != "" {
		params.PlaybookID = f.PlaybookID
	}
	if f.PlatformPlaybookID != "" {
		params.PlatformPlaybookID = f.PlatformPlaybookID
	}
	if f.BuiltinKey != "" {
		params.BuiltinKey = f.BuiltinKey
	}
	if f.JobID != "" {
		params.JobID = f.JobID
	}
	if f.Status != "" {
		params.Status = string(f.Status)
	}
	rows, err := s.DB.Read().ListPlaybookRuns(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("playbookruns: list the runs of the project %s: %w", projectID, err)
	}
	runs := make([]Run, len(rows))
	for i, row := range rows {
		if runs[i], err = runOf(listedRow(row)); err != nil {
			return nil, err
		}
	}
	if err := nameJobs(ctx, s.DB.Read(), projectID, runs...); err != nil {
		return nil, err
	}
	return runs, nil
}

// Latest returns the latest run of each playbook that the project has run,
// newest first, without their playbooks' content, for a caller with
// playbook_runs.read. The runs of a playbook that was deleted since have
// only its name, and count as one playbook's when they have the same.
func (s *Service) Latest(ctx context.Context, projectID string) ([]Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListLatestPlaybookRuns(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("playbookruns: list the latest runs of the project %s: %w", projectID, err)
	}
	runs := make([]Run, len(rows))
	for i, row := range rows {
		if runs[i], err = runOf(listedRow(queries.ListPlaybookRunsRow(row))); err != nil {
			return nil, err
		}
	}
	if err := nameJobs(ctx, s.DB.Read(), projectID, runs...); err != nil {
		return nil, err
	}
	return runs, nil
}

// maxID sorts after every ID: List starts before it when it starts at the
// newest run.
const maxID = "ffffffff-ffff-ffff-ffff-ffffffffffff"

// Get returns the run with the ID of the project with the ID, with its
// playbook's content. The caller needs playbook_runs.read in the project.
// A run of another project is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsRead, projectID); err != nil {
		return Run{}, err
	}
	row, err := s.DB.Read().GetPlaybookRun(ctx, queries.GetPlaybookRunParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Run{}, runErrors.Translate(err)
	}
	r, err := runOf(row)
	if err != nil {
		return Run{}, err
	}
	err = nameJobs(ctx, s.DB.Read(), projectID, r)
	return r, err
}

// Create starts a run in the project with the ID, and returns it, queued:
// the run executes in the background. The caller needs
// playbook_runs.execute in the project. Its checks come in this order,
// each of which may refuse the run:
//
//  1. The playbook, which must be the project's or the platform's
//     (playbook_not_found), and still pass its validation
//     (playbook_invalid).
//  2. The targets: the project has servers (ErrNoServers), each of
//     nr.ServerIDs is one of them (CodeUnknownServers), and none that the
//     run targets has a pending host key (CodeHostKeyPending). A built-in
//     that forms the cluster targets the cluster's servers alone, and
//     refuses a database server, or a project without a server of the
//     cluster (CodeDatabaseServer): its run is limited to them. A platform
//     playbook that runs on the master alone has no targets, and needs no
//     servers: nr.ServerIDs must be empty. No platform playbook runs in a
//     project with a server called localhost (CodeServerNamedLocalhost).
//  3. The inputs, all at once: the mode, the extra vars and the timeout.
//     A platform playbook that takes variables from the platform alone
//     takes its extra vars as they are, without a template
//     (CodeExtraVarsTemplated) or one of Ansible's own variables
//     (CodeExtraVarReserved), and gets them as data alone.
//  4. The variables that the playbook and the extra vars reference, which
//     must resolve (variables_missing): in the run of a platform playbook
//     that declares any platform-only variable, every name to the
//     platform's variable alone, never the project's (RES-10).
//  5. The runner, which must be able to execute runs
//     (runner.ErrUnavailable).
//
// Then, in one transaction, it creates the run, with a copy of the
// playbook, unless another run of the same playbook in the project is
// queued or running (CodeInProgress, with its ID), records
// playbook_run.started, and publishes the run. The check is in the
// transaction, so of concurrent starts, one creates a run. A run of a job
// (nr.JobID, RUN-10) records the job, and its event the job's ID.
func (s *Service) Create(ctx context.Context, projectID string, nr NewRun) (Run, error) {
	c, err := s.check(ctx, projectID, nr, false)
	if err != nil {
		return Run{}, err
	}
	defer c.wipe()
	src, targets, selected, mode, extra, keys, timeout := c.src, c.targets, c.selected, c.mode, c.extra, c.keys, c.timeout
	if err := s.Executor.Check(); err != nil {
		return Run{}, err
	}

	// A platform playbook's run masks the secrets of the platform playbooks
	// that it declares too, which no other stream may (RES-10).
	set, err := s.Variables.MaskSetFor(ctx, projectID, src.reach)
	if err != nil {
		return Run{}, err
	}
	id := ids.New()
	serverIDs := make([]string, len(selected))
	for i, t := range selected {
		serverIDs[i] = t.ID
	}
	// The active run: its stream, its cancellation, and its built-in's
	// hooks, if any.
	runCtx, cancel := context.WithCancelCause(context.Background())
	a := &activeRun{stream: output.NewStream(), cancel: cancel}
	// created is the built-in's work in the run's creation transaction.
	var created func(ctx context.Context, q *queries.Queries) error
	if b := src.builtin; b != nil {
		in := builtins.Input{
			RunID: id, ProjectID: projectID, Targets: targets, ServerIDs: serverIDs,
			Check: mode == runner.ModeCheck, Timeout: timeout,
		}
		if b.Prepare != nil {
			prep, err := b.Prepare(ctx, in)
			if err != nil {
				cancel(nil)
				return Run{}, fmt.Errorf("playbookruns: prepare a run of %s: %w", b.Key, err)
			}
			a.cleanup = prep.Cleanup
			created = prep.Created
			for k, v := range prep.ExtraVars {
				extra[k] = v
			}
			if len(prep.Mask) > 0 {
				set = redact.Merge(set, redact.NewSet(prep.Mask...))
			}
		}
		if b.Verify != nil {
			a.verify = func(ctx context.Context, out io.Writer) error { return b.Verify(ctx, in, out) }
		}
	}
	// abandon undoes what the run has, should it not be created.
	abandon := func() {
		cancel(nil)
		if a.cleanup != nil {
			a.cleanup()
		}
	}

	job := runner.Job{
		RunID:     id,
		ProjectID: projectID,
		Mode:      mode,
		Playbook:  src.content,
		Targets:   targets,
		OnMaster:  src.platform,
		Timeout:   timeout,
	}
	// A run that targets some of the servers is limited to them, as is one
	// of a built-in that forms the cluster, in a project with database
	// servers, which aren't the cluster's.
	if len(nr.ServerIDs) > 0 || (c.needsServers && len(selected) < len(targets)) {
		for _, t := range selected {
			job.Limit = append(job.Limit, t.Name)
		}
		if src.platform {
			// Ansible skips the plays on localhost, without an error,
			// unless the limit names it too.
			job.Limit = append(job.Limit, runner.Localhost)
		}
	}
	vars := make([]extravars.Variable, len(c.resolved))
	used := make([]storedVariable, len(c.resolved))
	names := make([]string, len(c.resolved))
	for i, v := range c.resolved {
		vars[i] = extravars.Variable{Name: v.Name, Value: v.Value}
		used[i] = storedVariable{Name: v.Name, Version: v.Version, Secret: v.Secret, Scope: v.Scope}
		names[i] = v.Name
	}
	encode := extravars.Encode
	if src.platformOnly {
		// Its caller's extra vars are data, never templates or
		// expressions on the master, where the run holds the platform's
		// credentials (RES-10).
		encode = extravars.EncodeLiteral
	}
	if job.ExtraVars, err = encode(extra, vars); err != nil {
		abandon()
		return Run{}, fmt.Errorf("playbookruns: the extra-vars file of a run: %w", err)
	}
	if job.Keys, err = s.privateKeys(ctx, projectID, targets); err != nil {
		abandon()
		job.ExtraVars.Wipe()
		return Run{}, err
	}

	// The run is active before it's created, so that a follower that finds
	// it finds its stream.
	s.mu.Lock()
	s.active[id] = a
	s.mu.Unlock()

	details := audit.Details{
		"playbook_name":  src.name,
		"mode":           mode,
		"server_ids":     serverIDs,
		"extra_var_keys": keys,
		"variables":      names,
	}
	params := queries.CreatePlaybookRunParams{
		ID:                  id,
		ProjectID:           projectID,
		PlaybookName:        src.name,
		PlaybookContent:     src.content,
		PlaybookContentHash: src.hash,
		Mode:                string(mode),
		ServerIDs:           jsonOf(serverIDs),
		ExtraVarKeys:        jsonOf(keys),
		VariablesUsed:       string(must(json.Marshal(used))),
		TimeoutSeconds:      int64(timeout / time.Second),
		CreatedAt:           store.TimeToDB(s.now()),
		CreatedBy:           request.FromContext(ctx).Principal.ID,
	}
	if nr.JobID != "" {
		params.JobID, details["job_id"] = &nr.JobID, nr.JobID
		if nr.Scheduled {
			details["scheduled"] = true
		}
	}
	switch {
	case src.builtin != nil:
		params.BuiltinKey = &src.builtin.Key
		details["builtin_key"] = src.builtin.Key
	case src.platform:
		params.PlatformPlaybookID, params.PlaybookVersion = &src.playbookID, &src.version
		details["platform_playbook_id"], details["playbook_version"] = src.playbookID, src.version
	default:
		params.PlaybookID, params.PlaybookVersion = &src.playbookID, &src.version
		details["playbook_id"], details["playbook_version"] = src.playbookID, src.version
	}
	var run Run
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		// One run of a playbook at a time in the project (P22, RUN-09);
		// other playbooks run beside it.
		active, err := q.ActiveRunIDsOfPlaybook(ctx, queries.ActiveRunIDsOfPlaybookParams{ProjectID: projectID,
			PlaybookID: params.PlaybookID, PlatformPlaybookID: params.PlatformPlaybookID, BuiltinKey: params.BuiltinKey})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			return inProgress(active[0])
		}
		row, err := q.CreatePlaybookRun(ctx, params)
		if err != nil {
			return runErrors.Translate(err)
		}
		if run, err = runOf(row); err != nil {
			return err
		}
		if err := nameJobs(ctx, q, projectID, run); err != nil {
			return err
		}
		if created != nil {
			if err := created(ctx, q); err != nil {
				return err
			}
		}
		if nr.InTx != nil {
			if err := nr.InTx(ctx, q, run); err != nil {
				return err
			}
		}
		err = s.Audit.Record(ctx, q, audit.Event{
			Action:     audit.PlaybookRunStarted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    details,
		})
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, run)
	})
	if err != nil {
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		abandon()
		wipe(job)
		return Run{}, fmt.Errorf("playbookruns: create a run in the project %s: %w", projectID, err)
	}
	s.runs.Add(1)
	go s.execute(runCtx, a, run, job, set)
	return run, nil
}

// checked is what the start's checks found: the playbook, the targets, the
// inputs and the variables that the run gets, whose values the caller wipes.
type checked struct {
	src      source
	targets  []servers.Target
	selected []servers.Target
	// needsServers is whether the playbook has plays on servers.
	needsServers bool
	mode         runner.Mode
	extra        map[string]any
	keys         []string
	timeout      time.Duration
	resolved     []variables.Resolved
}

// wipe wipes the variables' values.
func (c checked) wipe() {
	for _, v := range c.resolved {
		v.Value.Wipe()
	}
}

// check runs the start's checks of a run of nr in the project with the ID,
// in Create's order, up to the variables: the caller's playbook_runs.execute
// in the project, the playbook (and a built-in's extra permissions and
// cluster type), its validation, the targets, the inputs and the variables.
// forJob leaves out a pending host key, which is about the moment of a run
// (RUN-10).
func (s *Service) check(ctx context.Context, projectID string, nr NewRun, forJob bool) (checked, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsExecute, projectID); err != nil {
		return checked{}, err
	}
	src, err := s.source(ctx, projectID, nr)
	if err != nil {
		return checked{}, err
	}
	validated := src.validate()
	if err := validated.Err(); err != nil {
		return checked{}, err
	}

	// The inventory lists every server of the project, whichever the run
	// targets.
	targets, err := s.Servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return checked{}, err
	}
	if src.platform {
		if err := checkLocalhost(targets); err != nil {
			return checked{}, err
		}
	}
	var selected []servers.Target
	if validated.NeedsServers {
		// A built-in that forms the cluster targets the cluster's servers
		// alone, never a database server (RES-09).
		candidates := targets
		if src.builtin != nil && src.builtin.FormsCluster {
			if candidates, err = clusterTargets(src.builtin.Key, targets, nr.ServerIDs); err != nil {
				return checked{}, err
			}
		}
		if selected, err = selectTargets(candidates, nr.ServerIDs, forJob); err != nil {
			return checked{}, err
		}
	} else if len(nr.ServerIDs) > 0 {
		return checked{}, invalid("body.server_ids", "is given, but every play of the playbook runs on the master, not on servers: leave it out")
	}

	mode, modeErr := checkMode(nr.Mode)
	extra, keys, refs, varsErr := checkExtraVars(nr.ExtraVars)
	timeout, timeoutErr := s.timeout(nr.Timeout)
	if err := apperr.JoinValidation(modeErr, varsErr, timeoutErr); err != nil {
		return checked{}, err
	}
	if src.platformOnly {
		// The run gets credentials that no project may read: nothing that
		// its caller writes may run on the master, where it could read
		// them, as one of Ansible's own variables, or as a template, which
		// this refuses up front; Create writes the extra vars as data
		// alone too (extravars.EncodeLiteral), which Ansible never
		// templates nor evaluates, even in a playbook's conditional
		// (RES-10).
		if err := checkPlatformOnlyExtraVars(extra); err != nil {
			return checked{}, err
		}
	}
	var secretRefs []builtins.SecretRef
	if src.builtin != nil {
		// A built-in's extra vars are its parameters, with their defaults,
		// and its secret references name secret variables (RUN-11).
		args, err := src.builtin.Arguments(extra)
		if err != nil {
			return checked{}, err
		}
		extra, secretRefs = args.Values, args.Secrets
		if err := s.checkSecretRefs(ctx, projectID, secretRefs); err != nil {
			return checked{}, err
		}
		// A built-in's strings are literal (P42): its references are its
		// secret references alone, never text that looks like one.
		refs = refs[:0]
		for _, r := range secretRefs {
			refs = append(refs, r.Name)
		}
	}
	// Every variable that the playbook or the extra vars reference is
	// required. The run of a platform playbook that declares any
	// platform-only variable resolves every name to the platform's variable
	// alone (RES-10); every other run as a project's own.
	resolved, err := s.Variables.ResolveFor(ctx, projectID, src.reach, append(validated.Variables(), refs...), nil)
	if err != nil {
		return checked{}, err
	}
	c := checked{src: src, targets: targets, selected: selected, needsServers: validated.NeedsServers, mode: mode,
		extra: extra, keys: keys, timeout: timeout, resolved: resolved}
	if err := secretValues(secretRefs, resolved); err != nil {
		c.wipe()
		return checked{}, err
	}
	return c, nil
}

// Validate runs the checks of Create on a run of nr in the project with the
// ID, without creating one, for a job's body (RUN-10): the caller's
// playbook_runs.execute, the playbook, a built-in's extra permissions and
// cluster type, its validation, the servers, the mode, the extra vars, the
// timeout and the variables, with Create's errors. It leaves out what's
// about the moment of a run: the runner, a run of the playbook in progress,
// and a pending host key. It returns the playbook as it is now, with its
// version and the hash of its content, which the caller approved.
func (s *Service) Validate(ctx context.Context, projectID string, nr NewRun) (PlaybookRef, error) {
	c, err := s.check(ctx, projectID, nr, true)
	if err != nil {
		return PlaybookRef{}, err
	}
	c.wipe()
	ref := PlaybookRef{Name: c.src.name, Version: c.src.version, ContentHash: c.src.hash}
	switch {
	case c.src.builtin != nil:
		ref.BuiltinKey, ref.Version = c.src.builtin.Key, 0
	case c.src.platform:
		ref.PlatformID = c.src.playbookID
	default:
		ref.ID = c.src.playbookID
	}
	return ref, nil
}

// source is the playbook of a run: a project's, a platform playbook, or a
// built-in.
type source struct {
	// playbookID and version are the saved playbook's, the platform's when
	// platform is set and otherwise the project's, and builtin the
	// built-in, or nil.
	playbookID string
	version    int64
	platform   bool
	builtin    *builtins.Builtin
	name       string
	// content is the playbook's content, which the run copies, and hash
	// its SHA-256, which source computes from the content rather than
	// trust the stored one (#231): a job's fire compares it with the hash
	// that the job's owner approved, as the run's copy has it.
	content string
	hash    string
	// reach is who the run resolves its variables for: a platform
	// playbook's, with the names that it declares, or the project's own
	// (RES-10). platformOnly is whether it declares any, and so takes every
	// variable from the platform alone.
	reach        variables.Reach
	platformOnly bool
}

// validate validates the content again, by the rules of its kind: only a
// platform playbook may run on the master itself (DESIGN §6.7).
func (src source) validate() playbooks.Result {
	if src.platform {
		return playbooks.ValidatePlatform(src.content)
	}
	return playbooks.Validate(src.content)
}

// source returns the playbook of the run, which names one of a playbook of
// the project, a platform playbook and a built-in. A run of a built-in needs
// its extra permissions in the project, and a project of its cluster type,
// if it has one.
func (s *Service) source(ctx context.Context, projectID string, nr NewRun) (source, error) {
	var given []string
	for _, ref := range []struct{ field, value string }{
		{"playbook_id", nr.PlaybookID},
		{"platform_playbook_id", nr.PlatformPlaybookID},
		{"builtin", nr.Builtin},
	} {
		if ref.value != "" {
			given = append(given, ref.field)
		}
	}
	switch {
	case len(given) == 0:
		return source{}, invalid("body.playbook_id", "is missing: give playbook_id, platform_playbook_id or builtin")
	case len(given) > 1:
		return source{}, invalid("body."+given[1], "is given with "+given[0]+": give one of them")
	case nr.PlatformPlaybookID != "":
		pb, err := s.PlatformPlaybooks.ForRun(ctx, nr.PlatformPlaybookID)
		if errors.Is(err, platformplaybooks.ErrNotFound) {
			return source{}, errPlatformPlaybookNotFound
		}
		if err != nil {
			return source{}, err
		}
		return source{
			playbookID: pb.ID, version: pb.Version, platform: true, name: pb.Name, content: pb.Content,
			hash:  playbooks.ContentHash(pb.Content),
			reach: variables.ForPlatformPlaybook(pb.PlatformOnlyVariables), platformOnly: len(pb.PlatformOnlyVariables) > 0,
		}, nil
	case nr.PlaybookID != "":
		pb, err := s.Playbooks.ForRun(ctx, projectID, nr.PlaybookID)
		if errors.Is(err, playbooks.ErrNotFound) {
			return source{}, errPlaybookNotFound
		}
		if err != nil {
			return source{}, err
		}
		return source{playbookID: pb.ID, version: pb.Version, name: pb.Name, content: pb.Content,
			hash: playbooks.ContentHash(pb.Content)}, nil
	}
	b, err := s.Builtins.Get(nr.Builtin)
	if errors.Is(err, builtins.ErrNotFound) {
		return source{}, errBuiltinNotFound
	}
	if err != nil {
		return source{}, err
	}
	for _, p := range b.ExtraPermissions {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return source{}, err
		}
	}
	if b.ClusterType != "" || b.FormsCluster {
		ct, src, err := s.Projects.Cluster(ctx, projectID)
		if err != nil {
			return source{}, err
		}
		if b.ClusterType != "" && ct != b.ClusterType {
			return source{}, apperr.New(apperr.Validation, CodeBuiltinClusterTypeMismatch,
				fmt.Sprintf("%s is for %s projects, and the project's cluster is %s", b.Key, b.ClusterType, ct)).
				WithDetails(apperr.Detail{Location: "body.builtin", Message: "is for " + string(b.ClusterType) + " projects"})
		}
		if b.FormsCluster && src == projects.Connected {
			return source{}, apperr.New(apperr.Validation, CodeBuiltinClusterSourceMismatch,
				fmt.Sprintf("%s forms a cluster's nodes, and the project's cluster is connected: myLab never forms, "+
					"joins or upgrades its nodes. labctl cluster connect runs the worker inside it", b.Key)).
				WithDetails(apperr.Detail{Location: "body.builtin", Message: "forms a cluster, and the project's is connected"})
		}
	}
	return source{builtin: &b, name: b.Name, content: b.Content, hash: playbooks.ContentHash(b.Content)}, nil
}

// clusterTargets returns the targets of a run of the built-in with the
// key, which forms the project's cluster: the servers that are the
// cluster's, every server but the database servers (RES-09). A server ID
// that names a database server is a CodeDatabaseServer error, at its
// location; so is a project without a server of the cluster, at
// body.builtin.
func clusterTargets(key string, targets []servers.Target, serverIDs []string) ([]servers.Target, error) {
	if len(targets) == 0 {
		return nil, ErrNoServers
	}
	var named []apperr.Detail
	for i, id := range serverIDs {
		j := slices.IndexFunc(targets, func(t servers.Target) bool { return t.ID == id })
		if j >= 0 && !servers.InCluster(targets[j].ClusterRole) {
			named = append(named, apperr.Detail{
				Location: "body.server_ids[" + strconv.Itoa(i) + "]",
				Message:  targets[j].Name + " is a database server, in no cluster",
			})
		}
	}
	if len(named) > 0 {
		return nil, apperr.New(apperr.Validation, CodeDatabaseServer,
			key+" forms the project's cluster, and never targets a database server, which is in no cluster: "+
				"leave it out").WithDetails(named...)
	}
	cluster := slices.DeleteFunc(slices.Clone(targets), func(t servers.Target) bool {
		return !servers.InCluster(t.ClusterRole)
	})
	if len(cluster) == 0 {
		return nil, apperr.New(apperr.Validation, CodeDatabaseServer,
			"the project's servers are all database servers, in no cluster, so "+key+" has none to form the "+
				"cluster of: add a server whose cluster role is manager").WithDetails(
			apperr.Detail{Location: "body.builtin", Message: "forms a cluster, and the project has no server of a cluster"})
	}
	return cluster, nil
}

// checkSecretRefs returns a CodeSecretReference error about the secret
// references that name a variable that neither the project nor the
// platform has, or one that isn't secret, each at its location. It reads
// no value.
func (s *Service) checkSecretRefs(ctx context.Context, projectID string, refs []builtins.SecretRef) error {
	if len(refs) == 0 {
		return nil
	}
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	kinds, err := s.Variables.Kinds(ctx, projectID, names)
	if err != nil {
		return err
	}
	var bad []apperr.Detail
	for _, r := range refs {
		switch secret, ok := kinds[r.Name]; {
		case !ok:
			bad = append(bad, apperr.Detail{Location: r.Location,
				Message: "names " + r.Name + ", which neither the project nor the platform has"})
		case !secret:
			bad = append(bad, apperr.Detail{Location: r.Location,
				Message: "names " + r.Name + ", which isn't secret: a secret reference names a secret variable, whose value the run masks"})
		}
	}
	if bad != nil {
		return apperr.New(apperr.Validation, CodeSecretReference,
			"the parameters reference variables that don't exist, or aren't secret").WithDetails(bad...)
	}
	return nil
}

// secretValues checks the variables that the secret references resolved
// to, as the run will get them: each secret still, which a plain variable
// of the project, made since checkSecretRefs, with a platform secret's
// name, wouldn't be (CodeSecretReference); and each value, without the
// white space around it, of its least length and of its character set
// (validation_failed). No error says a value.
func secretValues(refs []builtins.SecretRef, resolved []variables.Resolved) error {
	var plain, bad []apperr.Detail
	for _, r := range refs {
		i := slices.IndexFunc(resolved, func(v variables.Resolved) bool { return v.Name == r.Name })
		if i < 0 {
			continue
		}
		if !resolved[i].Secret {
			plain = append(plain, apperr.Detail{Location: r.Location,
				Message: "names " + r.Name + ", which isn't secret: a secret reference names a secret variable, whose value the run masks"})
			continue
		}
		value := bytes.TrimSpace(resolved[i].Value.Reveal())
		switch {
		case r.MinLength > 0 && utf8.RuneCount(value) < r.MinLength:
			bad = append(bad, apperr.Detail{Location: r.Location,
				Message: fmt.Sprintf("names %s, whose value is shorter than %d characters", r.Name, r.MinLength)})
		case !builtins.InCharset(r.Charset, value):
			bad = append(bad, apperr.Detail{Location: r.Location,
				Message: fmt.Sprintf("names %s, whose value isn't %s", r.Name, builtins.CharsetWords(r.Charset))})
		}
	}
	switch {
	case plain != nil:
		return apperr.New(apperr.Validation, CodeSecretReference,
			"the parameters reference variables that don't exist, or aren't secret").WithDetails(plain...)
	case bad != nil:
		return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(bad...)
	}
	return nil
}

// checkLocalhost returns a CodeServerNamedLocalhost error when a target is
// called localhost. Ansible takes the inventory's host of that name for the
// master: the playbook's plays on the master would run on the server, even
// in a run that doesn't target it.
func checkLocalhost(targets []servers.Target) error {
	for _, t := range targets {
		if t.Name == runner.Localhost {
			return apperr.New(apperr.Conflict, CodeServerNamedLocalhost,
				"the project has a server called localhost, which Ansible would take for the master: rename it "+
					"before running a platform playbook").WithDetails(
				apperr.Detail{Location: "servers[0].id", Message: t.ID},
				apperr.Detail{Location: "servers[0].name", Message: t.Name})
		}
	}
	return nil
}

// selectTargets returns the targets with the IDs, or every target when
// there's none, in the order of their names. An ID that isn't a target's is
// a CodeUnknownServers error, and a target with a pending host key a
// CodeHostKeyPending one, unless pendingOK.
func selectTargets(targets []servers.Target, serverIDs []string, pendingOK bool) ([]servers.Target, error) {
	if len(targets) == 0 {
		return nil, ErrNoServers
	}
	selected := targets
	if len(serverIDs) > 0 {
		want := map[string]bool{}
		var unknown []apperr.Detail
		for i, id := range serverIDs {
			if !slices.ContainsFunc(targets, func(t servers.Target) bool { return t.ID == id }) {
				unknown = append(unknown, apperr.Detail{
					Location: "body.server_ids[" + strconv.Itoa(i) + "]",
					Message:  "isn't a server of the project",
				})
			}
			want[id] = true
		}
		if len(unknown) > 0 {
			return nil, apperr.New(apperr.Validation, CodeUnknownServers,
				"the run targets servers that the project doesn't have").WithDetails(unknown...)
		}
		selected = slices.DeleteFunc(slices.Clone(targets), func(t servers.Target) bool { return !want[t.ID] })
	}
	if pendingOK {
		return selected, nil
	}
	var pending []apperr.Detail
	for _, t := range selected {
		if t.PendingHostKey != nil {
			i := strconv.Itoa(len(pending) / 2)
			pending = append(pending,
				apperr.Detail{Location: "servers[" + i + "].id", Message: t.ID},
				apperr.Detail{Location: "servers[" + i + "].name", Message: t.Name})
		}
	}
	if len(pending) > 0 {
		return nil, apperr.New(apperr.Conflict, CodeHostKeyPending,
			"servers that the run targets have new host keys, which wait to be accepted: accept them, or "+
				"leave the servers out").WithDetails(pending...)
	}
	return selected, nil
}

// checkMode returns the mode, runner.ModeRun when it's "".
func checkMode(m runner.Mode) (runner.Mode, error) {
	switch m {
	case "":
		return runner.ModeRun, nil
	case runner.ModeRun, runner.ModeCheck:
		return m, nil
	}
	return "", invalid("body.mode", "is neither run nor check")
}

// checkExtraVars checks the extra vars, which must be a JSON object of at
// most MaxExtraVarsBytes, or none, without a reserved top-level key
// (CodeExtraVarReserved), and whose strings, at any depth, use mylab_vars
// only to reference variables (playbooks.CodeUnsupportedReference). It
// returns them, as extravars.Decode does, their top-level keys, sorted, and
// the names of the variables that their strings reference, in order, with
// repeats.
func checkExtraVars(extraVars []byte) (object map[string]any, keys, refs []string, err error) {
	if len(extraVars) == 0 {
		return map[string]any{}, []string{}, nil, nil
	}
	if len(extraVars) > MaxExtraVarsBytes {
		return nil, nil, nil, invalid("body.extra_vars", "is longer than "+strconv.Itoa(MaxExtraVarsBytes)+" bytes of JSON")
	}
	object, err = extravars.Decode(extraVars)
	if err != nil {
		return nil, nil, nil, invalid("body.extra_vars", "isn't a JSON object")
	}
	// An empty object has no keys: [], never null, which the table
	// refuses.
	keys = append([]string{}, slices.Sorted(func(yield func(string) bool) {
		for k := range object {
			if !yield(k) {
				return
			}
		}
	})...)

	var reserved []apperr.Detail
	for _, k := range keys {
		if ReservedExtraVar(k) {
			reserved = append(reserved, apperr.Detail{
				Location: "body.extra_vars" + pathKey(k),
				Message: "is reserved: mylab_vars and mylab_* are the master's, and the connection's variables " +
					"come from the project's servers",
			})
		}
	}
	if reserved != nil {
		return nil, nil, nil, apperr.New(apperr.Validation, CodeExtraVarReserved,
			"the extra vars have reserved keys").WithDetails(reserved...)
	}

	var unsupported []apperr.Detail
	var walk func(v any, location string)
	walk = func(v any, location string) {
		switch v := v.(type) {
		case string:
			for _, u := range playbooks.ScanReferences(v) {
				if u.Reference() {
					refs = append(refs, u.Name)
				} else {
					unsupported = append(unsupported, apperr.Detail{Location: location, Message: u.Problem})
				}
			}
		case []any:
			for i, e := range v {
				walk(e, location+"["+strconv.Itoa(i)+"]")
			}
		case map[string]any:
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				for k := range v {
					if !yield(k) {
						return
					}
				}
			}) {
				walk(v[k], location+pathKey(k))
			}
		}
	}
	walk(object, "body.extra_vars")
	if unsupported != nil {
		return nil, nil, nil, apperr.New(apperr.Validation, playbooks.CodeUnsupportedReference,
			"the extra vars use mylab_vars other than to reference variables: reference one as mylab_vars.NAME, "+
				"mylab_vars['NAME'] or mylab_vars[\"NAME\"]").WithDetails(unsupported...)
	}
	return object, keys, refs, nil
}

// checkPlatformOnlyExtraVars checks the extra vars of a run of a platform
// playbook that takes variables from the platform alone (RES-10), whose
// caller mustn't run anything on the master, where the run holds them:
//
//   - a top-level key that starts with ansible_ is CodeExtraVarReserved, at
//     its location: Ansible's own variables, such as
//     ansible_python_interpreter, ansible_shell_executable or
//     ansible_become_exe, choose what runs on the master for the plays on
//     localhost;
//   - then a string or a key, at any depth, that holds {{, {% or {#, or
//     starts with #jinja2:, which Ansible would template on the master, is
//     CodeExtraVarsTemplated, at its location: the extra vars are taken as
//     they are.
func checkPlatformOnlyExtraVars(object map[string]any) error {
	var reserved []apperr.Detail
	for _, k := range slices.Sorted(maps.Keys(object)) {
		if strings.HasPrefix(k, "ansible_") {
			reserved = append(reserved, apperr.Detail{Location: "body.extra_vars" + pathKey(k),
				Message: "is reserved: the playbook takes variables from the platform alone, and Ansible's own " +
					"variables, ansible_*, would choose what runs on the master"})
		}
	}
	if reserved != nil {
		return apperr.New(apperr.Validation, CodeExtraVarReserved, "the extra vars have reserved keys").WithDetails(reserved...)
	}
	return checkLiteralExtraVars(object)
}

// checkLiteralExtraVars returns a CodeExtraVarsTemplated error about each
// string, and each key, at any depth of the extra vars, that holds {{, {% or
// {#, or starts with #jinja2:, which Ansible would template on the master,
// at its location.
func checkLiteralExtraVars(object map[string]any) error {
	var bad []apperr.Detail
	var walk func(v any, location string)
	walk = func(v any, location string) {
		switch v := v.(type) {
		case string:
			if !literal(v) {
				bad = append(bad, apperr.Detail{Location: location, Message: "holds {{, {% or {#, or starts with #jinja2:"})
			}
		case []any:
			for i, e := range v {
				walk(e, location+"["+strconv.Itoa(i)+"]")
			}
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(v)) {
				if !literal(k) {
					bad = append(bad, apperr.Detail{Location: location + pathKey(k),
						Message: "is a name that holds {{, {% or {#, or starts with #jinja2:"})
					continue
				}
				walk(v[k], location+pathKey(k))
			}
		}
	}
	walk(object, "body.extra_vars")
	if bad != nil {
		return apperr.New(apperr.Validation, CodeExtraVarsTemplated,
			"the playbook takes variables from the platform alone, so its extra vars are taken as they are, never as "+
				"templates: they can't reference variables, nor hold {{, {% or {#").WithDetails(bad...)
	}
	return nil
}

// literal reports whether s holds none of Jinja's delimiters, and doesn't
// start with the header that changes them, as builtins' parameters don't
// (P42).
func literal(s string) bool {
	return !strings.Contains(s, "{{") && !strings.Contains(s, "{%") && !strings.Contains(s, "{#") &&
		!strings.HasPrefix(s, "#jinja2:")
}

// reservedExtraVars are the top-level keys of extra vars that are
// reserved, besides those that start with a prefix of
// reservedExtraVarPrefixes.
var reservedExtraVars = []string{
	"ansible_host", "ansible_port", "ansible_user", "ansible_connection", "ansible_private_key_file",
}

// reservedExtraVarPrefixes start the reserved top-level keys of extra
// vars. mylab_ includes mylab_vars.
var reservedExtraVarPrefixes = []string{"mylab_", "ansible_ssh_"}

// ReservedExtraVar reports whether key is reserved as a top-level key of a
// run's extra vars (RUN-03): mylab_vars, and anything else that starts
// with mylab_, which are the master's; and the variables of the
// connection, which come from the project's servers, so that no run
// connects elsewhere than to them, or otherwise than with their pinned
// host keys: ansible_host, ansible_port, ansible_user,
// ansible_connection, ansible_private_key_file, and anything that starts
// with ansible_ssh_.
func ReservedExtraVar(key string) bool {
	if slices.Contains(reservedExtraVars, key) {
		return true
	}
	for _, p := range reservedExtraVarPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// identifier is a key that a location shows after a dot.
var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pathKey returns the part of a location that names the key of a mapping:
// .key, or ["key"] for a key that isn't an identifier.
func pathKey(key string) string {
	if identifier.MatchString(key) {
		return "." + key
	}
	return "[" + strconv.Quote(key) + "]"
}

// timeout returns the timeout of a run: d, or the most when it's zero.
func (s *Service) timeout(d time.Duration) (time.Duration, error) {
	switch {
	case d == 0:
		return s.cfg.MaxDuration, nil
	case d < MinTimeout || d > s.cfg.MaxDuration:
		return 0, invalid("body.timeout_seconds", fmt.Sprintf("isn't from %d to %d seconds, the master's longest",
			int(MinTimeout/time.Second), int(s.cfg.MaxDuration/time.Second)))
	}
	return d, nil
}

// invalid returns the validation error about the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// privateKeys returns the private keys of the SSH keys that the targets
// use, by the keys' IDs. The caller wipes them.
func (s *Service) privateKeys(ctx context.Context, projectID string, targets []servers.Target) (map[string]secret.Value, error) {
	keys := map[string]secret.Value{}
	for _, t := range targets {
		if _, ok := keys[t.SSHKeyID]; ok {
			continue
		}
		k, err := s.SSHKeys.PrivateKey(ctx, projectID, t.SSHKeyID)
		if err != nil {
			for _, k := range keys {
				k.Wipe()
			}
			return nil, fmt.Errorf("playbookruns: the private key of the SSH key %s: %w", t.SSHKeyID, err)
		}
		keys[t.SSHKeyID] = k
	}
	return keys, nil
}

// wipe wipes the secrets of the job.
func wipe(job runner.Job) {
	for _, k := range job.Keys {
		k.Wipe()
	}
	job.ExtraVars.Wipe()
}

// Cancel cancels the run with the ID of the project with the ID, and
// returns it. The caller needs playbook_runs.cancel in the project. A run
// that finished is ErrFinished.
//
// In one transaction, it records who cancelled the run, and
// playbook_run.cancelled. A queued run is cancelled at once, which also
// records playbook_run.finished. A running one gets the runner's cancel
// sequence once the transaction commits: SIGTERM, and what's left is
// killed 10 s later. A run that someone cancelled already stays as it is.
func (s *Service) Cancel(ctx context.Context, projectID, id string) (Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsCancel, projectID); err != nil {
		return Run{}, err
	}
	var (
		run       Run
		cancelled bool
	)
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetPlaybookRun(ctx, queries.GetPlaybookRunParams{ProjectID: projectID, ID: id})
		if err != nil {
			return runErrors.Translate(err)
		}
		status := Status(row.Status)
		switch {
		case status.Finished():
			return ErrFinished
		case row.CancelledBy != nil:
			// Cancelled already, and still running: the runner is
			// killing it.
			if run, err = runOf(row); err != nil {
				return err
			}
			return nameJobs(ctx, q, projectID, run)
		}
		row, err = q.CancelPlaybookRun(ctx, queries.CancelPlaybookRunParams{
			ProjectID:   projectID,
			ID:          id,
			CancelledBy: new(request.FromContext(ctx).Principal.ID),
			FinishedAt:  new(store.TimeToDB(s.now())),
		})
		if err != nil {
			return runErrors.Translate(err)
		}
		if run, err = runOf(row); err != nil {
			return err
		}
		if err := nameJobs(ctx, q, projectID, run); err != nil {
			return err
		}
		cancelled = true
		err = s.Audit.Record(ctx, q, audit.Event{
			Action:     audit.PlaybookRunCancelled,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"status": status},
		})
		if err == nil && run.Status == Cancelled {
			err = s.recordFinished(ctx, q, run, audit.Actor{})
		}
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, run)
	})
	if err != nil {
		return Run{}, fmt.Errorf("playbookruns: cancel the run %s: %w", id, err)
	}
	if cancelled {
		s.mu.Lock()
		a := s.active[id]
		s.mu.Unlock()
		if a != nil {
			a.cancel(errCancelled)
		}
	}
	return run, nil
}

// recordFinished records playbook_run.finished about the run, which
// finished, with its status, its exit code and how long it executed, by
// the actor: the request's for the zero Actor.
func (s *Service) recordFinished(ctx context.Context, q *queries.Queries, r Run, actor audit.Actor) error {
	var duration int64
	if !r.StartedAt.IsZero() {
		duration = r.FinishedAt.Sub(r.StartedAt).Milliseconds()
	}
	return s.Audit.Record(ctx, q, audit.Event{
		Action:     audit.PlaybookRunFinished,
		Actor:      actor,
		ProjectID:  r.ProjectID,
		TargetType: TargetType,
		TargetID:   r.ID,
		Details:    audit.Details{"status": r.Status, "exit_code": r.ExitCode, "duration_ms": duration},
	})
}

// deleteGuard refuses to delete a project with a run queued or running,
// with CodeInProgress (DESIGN §8): the run would go on against servers
// that nobody could see.
func (s *Service) deleteGuard(ctx context.Context, q *queries.Queries, projectID string) error {
	active, err := q.ActivePlaybookRunIDs(ctx, projectID)
	if err != nil {
		return fmt.Errorf("playbookruns: the active runs of the project %s: %w", projectID, err)
	}
	if len(active) > 0 {
		return errProjectInProgress.WithDetails(apperr.Detail{Location: "run_id", Message: active[0]})
	}
	return nil
}

// must returns v, and panics on an error, which only a bug causes.
func must[T any](v T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("playbookruns: %v", err))
	}
	return v
}

// jsonOf returns v in JSON, for a column: v is a list of strings, which
// always marshals.
func jsonOf(v []string) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("playbookruns: marshal %v: %v", v, err))
	}
	return string(b)
}

// storedVariable is a variable that a run used, as its column stores it.
type storedVariable struct {
	Name    string          `json:"name"`
	Version int64           `json:"version"`
	Secret  bool            `json:"secret"`
	Scope   variables.Scope `json:"scope"`
}

// listedRow returns the row of the playbook_runs table that row, a run of
// a list, is, without the playbook's content.
func listedRow(row queries.ListPlaybookRunsRow) queries.PlaybookRun {
	return queries.PlaybookRun{
		ID:                  row.ID,
		ProjectID:           row.ProjectID,
		PlaybookID:          row.PlaybookID,
		PlatformPlaybookID:  row.PlatformPlaybookID,
		BuiltinKey:          row.BuiltinKey,
		PlaybookName:        row.PlaybookName,
		PlaybookVersion:     row.PlaybookVersion,
		PlaybookContentHash: row.PlaybookContentHash,
		Mode:                row.Mode,
		Status:              row.Status,
		ServerIDs:           row.ServerIDs,
		ExtraVarKeys:        row.ExtraVarKeys,
		VariablesUsed:       row.VariablesUsed,
		TimeoutSeconds:      row.TimeoutSeconds,
		ExitCode:            row.ExitCode,
		ErrorCode:           row.ErrorCode,
		ErrorMessage:        row.ErrorMessage,
		OutputBytes:         row.OutputBytes,
		OutputTruncated:     row.OutputTruncated,
		CreatedAt:           row.CreatedAt,
		CreatedBy:           row.CreatedBy,
		StartedAt:           row.StartedAt,
		FinishedAt:          row.FinishedAt,
		CancelledBy:         row.CancelledBy,
		JobID:               row.JobID,
	}
}

// runOf returns the run that a row of the playbook_runs table stores.
func runOf(row queries.PlaybookRun) (Run, error) {
	r := Run{
		ID:        row.ID,
		ProjectID: row.ProjectID,
		Playbook: PlaybookRef{
			ID:          deref(row.PlaybookID),
			PlatformID:  deref(row.PlatformPlaybookID),
			BuiltinKey:  deref(row.BuiltinKey),
			Name:        row.PlaybookName,
			Version:     deref(row.PlaybookVersion),
			ContentHash: row.PlaybookContentHash,
		},
		Content:         row.PlaybookContent,
		Mode:            runner.Mode(row.Mode),
		Status:          Status(row.Status),
		Timeout:         time.Duration(row.TimeoutSeconds) * time.Second,
		OutputBytes:     row.OutputBytes,
		OutputTruncated: row.OutputTruncated == 1,
		CreatedAt:       store.TimeFromDB(row.CreatedAt),
		CreatedBy:       row.CreatedBy,
		CancelledBy:     deref(row.CancelledBy),
	}
	if row.JobID != nil {
		r.Job = &JobRef{ID: *row.JobID}
	}
	if row.ExitCode != nil {
		r.ExitCode = new(int(*row.ExitCode))
	}
	if row.ErrorCode != nil {
		r.Error = &Error{Code: *row.ErrorCode, Message: deref(row.ErrorMessage)}
	}
	if row.StartedAt != nil {
		r.StartedAt = store.TimeFromDB(*row.StartedAt)
	}
	if row.FinishedAt != nil {
		r.FinishedAt = store.TimeFromDB(*row.FinishedAt)
	}
	var used []storedVariable
	err := errors.Join(
		json.Unmarshal([]byte(row.ServerIDs), &r.ServerIDs),
		json.Unmarshal([]byte(row.ExtraVarKeys), &r.ExtraVarKeys),
		json.Unmarshal([]byte(row.VariablesUsed), &used),
	)
	if err != nil {
		return Run{}, fmt.Errorf("playbookruns: the run %s: %w", row.ID, err)
	}
	r.VariablesUsed = make([]VariableUsed, len(used))
	for i, v := range used {
		r.VariablesUsed[i] = VariableUsed(v)
	}
	return r, nil
}

// nameJobs gives the jobs of the runs of the project with the ID their
// names now, as q reads them, through their JobRefs, which the copies of a
// run share: a job is in the project of its runs.
func nameJobs(ctx context.Context, q *queries.Queries, projectID string, runs ...Run) error {
	var jobIDs []string
	for _, r := range runs {
		if r.Job != nil && !slices.Contains(jobIDs, r.Job.ID) {
			jobIDs = append(jobIDs, r.Job.ID)
		}
	}
	if len(jobIDs) == 0 {
		return nil
	}
	rows, err := q.JobNames(ctx, queries.JobNamesParams{ProjectID: projectID, IDs: jobIDs})
	if err != nil {
		return fmt.Errorf("playbookruns: the names of the jobs of the project %s: %w", projectID, err)
	}
	names := make(map[string]string, len(rows))
	for _, row := range rows {
		names[row.ID] = row.Name
	}
	for _, r := range runs {
		if r.Job != nil {
			r.Job.Name = names[r.Job.ID]
		}
	}
	return nil
}

// stateOf returns the state that a row stores.
func stateOf(row queries.GetPlaybookRunStateRow) State {
	st := State{Status: Status(row.Status)}
	if row.ExitCode != nil {
		st.ExitCode = new(int(*row.ExitCode))
	}
	if row.ErrorCode != nil {
		st.Error = &Error{Code: *row.ErrorCode, Message: deref(row.ErrorMessage)}
	}
	return st
}

// deref returns what p points to, or the zero value when it's nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// noRows reports whether err says that a query found no row.
func noRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
