// Package runner runs Ansible playbooks in isolation (DESIGN §6.7).
//
// Each run executes ansible-playbook as a uid of its own from
// MYLAB_RUNNER_UIDS, in a workspace under MYLAB_RUNS_DIR that only that uid
// can reach, with a clean environment, and with the servers' pinned host
// keys as the only ones that SSH accepts. However a run ends, the kill
// helper then kills every process of its uid and deletes what the uid left,
// and only then does the uid serve another run.
//
// The master needs four capabilities for that, which the image gives its
// binary as file capabilities: CAP_SETUID and CAP_SETGID to start a run as
// its uid, CAP_CHOWN to give the workspace to that uid, and CAP_KILL to
// signal the run's processes. Without them, runs execute as the master's own
// uid in development, and are refused in production.
//
// The kill helper is the master's own binary, which the master runs as
// "mylab-master internal kill-uid" with the run's uid. It drops every
// capability before it signals anything: kill(-1, SIGKILL) with a capability
// left would kill every process in the container.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ansible"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// selfExe is the executable that the master runs from, which runs the kill
// helper too.
const selfExe = "/proc/self/exe"

// The timings of a run's end.
const (
	// termGrace is how long a run has to exit after SIGTERM, when it's
	// cancelled or times out, before the kill helper kills it.
	termGrace = 10 * time.Second
	// helperTimeout bounds the kill helper, whose kill rounds take up to
	// 5s, and which then deletes the files that the run's uid left.
	helperTimeout = time.Minute
	// outputGrace is how long the runner waits for the end of a run's
	// output once its processes are gone. A process that the runner can't
	// kill, such as one that left the process group of a run that executes
	// without isolation, may hold the output open.
	outputGrace = 5 * time.Second
)

// Mode is how a job runs its playbook.
type Mode string

// The modes of a job.
const (
	// ModeRun runs the playbook.
	ModeRun Mode = "run"
	// ModeCheck runs it with --check --diff: a dry run, which still runs
	// code on the master, and still runs the tasks with check_mode: false.
	ModeCheck Mode = "check"
)

// Localhost is Ansible's name for the controller, the master itself, which
// no inventory needs to list.
const Localhost = "localhost"

// Job is one run of a playbook.
type Job struct {
	// RunID is the run's ID, which names its workspace, and ProjectID is
	// its project's. Both show in the log.
	RunID     string
	ProjectID string
	Mode      Mode
	// Playbook is the playbook's content.
	Playbook string
	// Targets are the project's servers, as servers.Service.Targets returns
	// them, which the inventory lists. Keys holds the private key of each
	// SSH key that they use, by the key's ID.
	//
	// The runner doesn't wipe Keys or ExtraVars: the caller does, once Run
	// returns.
	Targets []servers.Target
	Keys    map[string]secret.Value
	// Limit, when set, names the servers, of Targets, that the run is
	// limited to. With OnMaster, it names Localhost too, without which the
	// run skips the playbook's plays on the master.
	Limit []string
	// OnMaster says that the playbook may run plays and tasks on the master
	// itself, as only a platform playbook may (RES-06).
	OnMaster bool
	// ExtraVars is the content of the run's extra-vars file, or the zero
	// Value for none.
	ExtraVars secret.Value
	// Timeout is how long the run may execute, from the start of
	// ansible-playbook. Zero, or more than the runner's maximum, means the
	// maximum.
	Timeout time.Duration
	// Started, when set, is called once the run has a uid, as it starts to
	// execute. Until then, it waits for one.
	Started func()
}

// Result is how a run ended.
type Result struct {
	// ExitCode is ansible-playbook's exit status, or -1 when it has none:
	// it never started, or a signal killed it.
	ExitCode int
	// Cancelled reports whether the run was cancelled: its context was
	// done, or the runner stopped, before it ended by itself.
	Cancelled bool
	// TimedOut reports whether it ran out of time.
	TimedOut bool
	// Err is why the run couldn't execute or finish, or nil: such as
	// ErrUnavailable, or ErrShuttingDown for a run that the runner refused
	// or cancelled as the master shut down. A failed write to the output
	// shows here too, unless another error does.
	Err error
}

var (
	// ErrUnavailable is the error of a run that the runner can't execute:
	// the master lacks the capabilities to isolate runs in production, it
	// can't find Ansible or use the runs dir, or every run uid is out of
	// service. The master's log says which.
	ErrUnavailable = apperr.New(apperr.Unavailable, "runner_unavailable",
		"the master can't run playbooks at the moment; its log says why")
	// ErrShuttingDown is the error of a run that the runner refused, or
	// cancelled, because the master is shutting down.
	ErrShuttingDown = errors.New("runner: the master is shutting down")
)

// Config is the runner's configuration (DESIGN §4).
type Config struct {
	// RunsDir holds the runs' workspaces (MYLAB_RUNS_DIR).
	RunsDir string
	// UIDs are the uids that runs execute as, one run per uid at a time
	// (MYLAB_RUNNER_UIDS).
	UIDs []int
	// MaxDuration is the longest that a run may execute
	// (MYLAB_RUN_MAX_DURATION).
	MaxDuration time.Duration
	// Development lets runs execute without isolation, as the master's own
	// uid, when the master lacks the capabilities to isolate them.
	Development bool
}

// mode is how the runner executes runs, which Start detects.
type mode uint8

const (
	// unavailable refuses runs. It's the mode until Start.
	unavailable mode = iota
	// isolated executes each run as its uid.
	isolated
	// fallback executes runs as the master's own uid, in development.
	fallback
)

// The warnings of the development fallback.
const (
	fallbackStartMessage = "playbook runs execute without isolation, as the master's own uid: the master lacks the " +
		"capabilities CAP_CHOWN, CAP_KILL, CAP_SETGID and CAP_SETUID that isolate them, which only development allows " +
		"(DESIGN §6.7)"
	fallbackRunMessage = "a playbook run executes without isolation, as the master's own uid (DESIGN §6.7)"
)

// A Runner runs playbooks. It's one of the master's components: Start
// detects how runs execute and cleans up the workspaces that a crash left,
// and Stop cancels the runs in flight and waits for their cleanup.
type Runner struct {
	cfg Config
	log *slog.Logger

	// New sets these, and tests change them.
	ansible       string // ansible-playbook
	installation  *ansible.Installation
	self          string // the executable that runs the kill helper
	missingCaps   func() ([]string, error)
	termGrace     time.Duration
	helperTimeout time.Duration
	outputGrace   time.Duration
	// beforeCancel, when set, is called by Stop once it refuses runs and
	// has failed those that wait for a uid, before it cancels the runs in
	// flight: tests end a run there.
	beforeCancel func()

	// uid and gid are the master's own.
	uid, gid int
	pool     *pool
	// stopCtx is cancelled, with ErrShuttingDown as its cause, when the
	// runner stops, which cancels the runs.
	stopCtx context.Context
	stopAll context.CancelCauseFunc

	mu       sync.Mutex
	mode     mode
	stopping bool
	// runs counts the calls of Run in flight.
	runs sync.WaitGroup
}

// New returns a runner with cfg, which logs to log. It runs nothing until
// Start.
func New(cfg Config, log *slog.Logger) *Runner {
	stopCtx, stopAll := context.WithCancelCause(context.Background())
	return &Runner{
		cfg:           cfg,
		log:           log,
		ansible:       ansible.Playbook,
		installation:  ansible.New(),
		self:          selfExe,
		missingCaps:   missingCapabilities,
		termGrace:     termGrace,
		helperTimeout: helperTimeout,
		outputGrace:   outputGrace,
		uid:           os.Getuid(),
		gid:           os.Getgid(),
		pool:          newPool(cfg.UIDs),
		stopCtx:       stopCtx,
		stopAll:       stopAll,
	}
}

// Start detects how runs execute: isolated when the master has the four
// capabilities, without isolation in development when it hasn't, and not at
// all otherwise, or when Ansible or the runs dir is missing. Then it cleans
// up the workspaces that a crash left, before any run starts.
//
// It always returns nil, so that the master serves without runs: when runs
// can't execute, it logs why, and Check and Run return ErrUnavailable.
func (r *Runner) Start(context.Context) error {
	m := r.detect()
	if m != unavailable {
		if err := r.cleanLeftovers(m); err != nil {
			r.report()("playbook runs are unavailable: can't clean up the workspaces in the runs dir", "error",
				err.Error())
			m = unavailable
		}
	}
	r.mu.Lock()
	r.mode = m
	r.mu.Unlock()
	switch {
	case m == unavailable:
	case r.pool.available() != nil:
		r.log.Error("playbook runs are unavailable: every run uid is out of service; the errors above say why")
	default:
		r.log.Info("playbook runner ready", "isolated", m == isolated, "runs_dir", r.cfg.RunsDir,
			"uids", len(r.cfg.UIDs))
	}
	return nil
}

// detect returns the mode that runs execute in, and logs why when it's
// unavailable.
func (r *Runner) detect() mode {
	report := r.report()
	missing, err := r.missingCaps()
	if err != nil {
		report("playbook runs are unavailable: can't read the master's capabilities", "error", err.Error())
		return unavailable
	}
	m := isolated
	if len(missing) > 0 {
		if !r.cfg.Development {
			r.log.Error("playbook runs are unavailable: the master lacks capabilities that isolate them; give its "+
				"container CAP_CHOWN, CAP_KILL, CAP_SETGID and CAP_SETUID, without no-new-privileges (DESIGN §6.7)",
				"missing", missing)
			return unavailable
		}
		m = fallback
		r.log.Warn(fallbackStartMessage, "missing", missing)
	}
	if err := r.checkAnsible(m); err != nil {
		report("playbook runs are unavailable: Ansible isn't installed as the image installs it", "error", err.Error())
		return unavailable
	}
	if err := r.checkRunsDir(m); err != nil {
		report("playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces", "error", err.Error())
		return unavailable
	}
	if m == isolated {
		r.checkUsers()
	}
	r.checkPython()
	return m
}

// checkPython warns when Python packages that the operator installed for runs
// are missing, as they are once an upgrade of the image changes its Python
// (RUN-05). The master never downloads anything by itself.
func (r *Runner) checkPython() {
	missing, version, err := r.installation.MissingPython()
	if err != nil {
		r.log.Warn("can't check the Python packages that were installed for playbook runs", "error", err.Error())
		return
	}
	if len(missing) > 0 {
		r.log.Warn("Python packages that were installed for playbook runs are missing for the image's Python: run "+
			"\"mylab-master ansible sync\" to install them again", "python", version, "packages",
			ansible.Python.Formats(missing))
	}
}

// report returns how the runner logs why runs are unavailable: as an error
// in production, and as a warning in development, where the master may well
// run without Ansible.
func (r *Runner) report() func(msg string, args ...any) {
	if r.cfg.Development {
		return r.log.Warn
	}
	return r.log.Error
}

// checkAnsible checks that ansible-playbook is a program that runs can
// execute: in isolation, by its other-execute bit.
func (r *Runner) checkAnsible(m mode) error {
	fi, err := os.Stat(r.ansible)
	if err != nil {
		return err
	}
	var want fs.FileMode = 0o111
	if m == isolated {
		want = 0o001
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&want == 0 {
		return fmt.Errorf("%s isn't a program that the runs' uids may execute", r.ansible)
	}
	return nil
}

// checkRunsDir checks the runs dir, which development creates when it's
// missing: a directory, not a symbolic link, that the master owns. With
// isolation, its mode must be 0711 or 0701, so that run uids can reach
// their workspaces, but can't list the others (DESIGN §4).
func (r *Runner) checkRunsDir(m mode) error {
	dir := r.cfg.RunsDir
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) && r.cfg.Development {
		if err := os.MkdirAll(dir, 0o711); err != nil { //nolint:gosec // G301: run uids must reach their workspaces in it.
			return err
		}
		// MkdirAll's mode goes through the umask.
		if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
			return err
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, ok := ownerOf(fi)
	switch perm := fi.Mode().Perm(); {
	case !fi.IsDir():
		return fmt.Errorf("%s isn't a directory", dir)
	case !ok || owner != r.uid:
		return fmt.Errorf("%s isn't the master's: uid %d owns it, and the master is uid %d", dir, owner, r.uid)
	case m == isolated && perm != 0o711 && perm != 0o701:
		return fmt.Errorf("%s has mode %#o: want 0711 or 0701, so that run uids can reach their workspaces, "+
			"but can't list them", dir, uint32(perm))
	}
	return nil
}

// checkUsers retires the run uids that have no passwd entry: Ansible and
// OpenSSH refuse to run as such a uid.
func (r *Runner) checkUsers() {
	for _, uid := range r.cfg.UIDs {
		if _, err := user.LookupId(strconv.Itoa(uid)); err != nil {
			r.pool.retire(uid)
			r.log.Error("a run uid has no passwd entry, which Ansible and OpenSSH need: it's out of service; "+
				"give the master an image with entries for MYLAB_RUNNER_UIDS", "uid", uid, "error", err.Error())
		}
	}
}

// Check returns nil when runs can execute, so that a run can be refused
// before it's created: ErrUnavailable when the runner can't execute runs,
// and ErrShuttingDown when it's stopping. A run that passed Check may still
// get either from Run.
func (r *Runner) Check() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopping:
		return ErrShuttingDown
	case r.mode == unavailable:
		return ErrUnavailable
	}
	return r.pool.available()
}

// Stop refuses new runs and fails those waiting for a uid, then cancels the
// runs in flight, and waits until they're cleaned up, or ctx is done. No run
// starts once Stop begins: the uids that the runs in flight free go to no
// run (#263).
func (r *Runner) Stop(ctx context.Context) error {
	// The queue closes as the runner refuses runs, before it cancels any:
	// a run's cancellation frees its uid, which would go to a run that
	// waits, and that run's context learns of the stop only later, in a
	// goroutine of context.AfterFunc's.
	r.mu.Lock()
	r.stopping = true
	r.pool.close()
	r.mu.Unlock()
	if r.beforeCancel != nil {
		r.beforeCancel()
	}
	r.stopAll(ErrShuttingDown)

	done := make(chan struct{})
	go func() {
		r.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("runner: runs are still ending: %w", context.Cause(ctx))
	}
}

// Run runs job, and writes its output, stdout and stderr merged, to out.
//
// First it waits for a free uid: in turn with the other projects whose runs
// wait, round-robin, and behind its project's runs that asked before it.
// Then the run executes until ansible-playbook exits, the timeout passes, ctx is
// done or the runner stops. In the last three cases, the run's process group
// gets SIGTERM, and the kill helper kills what's left after 10s. However the
// run ends, every process of its uid is killed and its workspace deleted
// before Run returns, and only then is the uid free again. A uid whose
// cleanup fails is out of service until the master restarts.
//
// out gets no write after Run returns. When a write fails, Run goes on
// reading the output and discards it, so that the run never blocks on it.
func (r *Runner) Run(ctx context.Context, job Job, out io.Writer) Result {
	m, err := r.enter()
	if err != nil {
		return Result{ExitCode: -1, Cancelled: errors.Is(err, ErrShuttingDown), Err: err}
	}
	defer r.runs.Done()
	if err := checkJob(job); err != nil {
		return Result{ExitCode: -1, Err: err}
	}
	if out == nil {
		out = io.Discard
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(r.stopCtx, func() { cancel(ErrShuttingDown) })()

	uid, err := r.pool.acquire(ctx, job.ProjectID)
	if err == nil && ctx.Err() != nil {
		// The run was cancelled as it got the uid, which is clean: pass it
		// on.
		r.pool.release(uid)
		err = context.Cause(ctx)
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return Result{ExitCode: -1, Cancelled: true, Err: shutdownCause(ctx)}
	default:
		return Result{ExitCode: -1, Cancelled: errors.Is(err, ErrShuttingDown), Err: err}
	}
	if job.Started != nil {
		job.Started()
	}
	log := r.log.With("run_id", job.RunID, "project_id", job.ProjectID)
	if m == fallback {
		log.Warn(fallbackRunMessage)
	}
	return r.execute(ctx, m, job, uid, out, log)
}

// enter counts a call of Run in, unless the runner is stopping or runs are
// unavailable, and returns the mode that the run executes in.
func (r *Runner) enter() (mode, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopping:
		return unavailable, ErrShuttingDown
	case r.mode == unavailable:
		return unavailable, ErrUnavailable
	}
	r.runs.Add(1)
	return r.mode, nil
}

// shutdownCause returns ErrShuttingDown when the runner's stop ended ctx,
// and nil when ctx's own parent did.
func shutdownCause(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), ErrShuttingDown) {
		return ErrShuttingDown
	}
	return nil
}

// execute executes job in mode m as uid, which it frees or retires before
// it returns.
func (r *Runner) execute(ctx context.Context, m mode, job Job, uid int, out io.Writer, log *slog.Logger) Result {
	res := Result{ExitCode: -1}
	ws := filepath.Join(r.cfg.RunsDir, job.RunID)
	log = log.With("uid", uid)

	if created, err := r.prepare(m, ws, job, uid); err != nil {
		res.Err = fmt.Errorf("runner: run %s: prepare the workspace: %w", job.RunID, err)
		var cleanErr error
		if created {
			cleanErr = r.discard(m, ws)
		}
		r.free(uid, cleanErr, log)
		return res
	}

	p, err := r.start(m, ws, job, uid, out)
	if err != nil {
		res.Err = fmt.Errorf("runner: run %s: start ansible-playbook: %w", job.RunID, err)
		r.free(uid, r.cleanUp(m, ws, uid, nil), log)
		return res
	}
	timeout := job.Timeout
	if timeout <= 0 || timeout > r.cfg.MaxDuration {
		timeout = r.cfg.MaxDuration
	}
	res.Cancelled, res.TimedOut = p.wait(ctx, timeout, r.termGrace)
	if res.Cancelled {
		res.Err = shutdownCause(ctx)
	}
	cleanErr := r.cleanUp(m, ws, uid, p)
	res.ExitCode, err = p.end(r.outputGrace)
	if res.Err == nil {
		res.Err = err
	}
	r.free(uid, cleanErr, log)
	return res
}

// free returns uid to the pool after a cleanup, or retires it when the
// cleanup failed.
func (r *Runner) free(uid int, cleanErr error, log *slog.Logger) {
	if cleanErr == nil {
		r.pool.release(uid)
		return
	}
	r.pool.retire(uid)
	log.Error("a run's cleanup failed: its uid is out of service until the master restarts, and its workspace "+
		"may be left", "error", cleanErr.Error())
}
