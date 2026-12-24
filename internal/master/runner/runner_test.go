//go:build unix

package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ansible"
	"github.com/analitika-tech/mylab/internal/master/ansible/ansibletest"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The grace periods of the tests' runners.
const testGrace = 300 * time.Millisecond

// newTestRunner returns a runner of cfg, in development, that lacks the
// capabilities that isolate runs, so that runs execute as the test's own
// uid, and that runs the test binary as ansible-playbook: the fake that
// TestMain makes of it. A zero RunsDir is a new directory, and zero UIDs are
// two. The runner stops when the test ends. It isn't started.
func newTestRunner(t *testing.T, cfg Config) (*Runner, *logs) {
	t.Helper()
	if cfg.RunsDir == "" {
		cfg.RunsDir = tempDir(t)
	}
	if cfg.UIDs == nil {
		cfg.UIDs = []int{20001, 20002}
	}
	if cfg.MaxDuration == 0 {
		cfg.MaxDuration = time.Minute
	}
	cfg.Development = true
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l, log := newLogs()
	r := New(cfg, log)
	r.ansible = exe
	r.installation = ansible.NewAt(filepath.Join(cfg.RunsDir, "nothing-installed"), "/nonexistent")
	r.self = "/nonexistent"
	r.missingCaps = func() ([]string, error) { return missingCaps(0), nil }
	r.termGrace, r.outputGrace = testGrace, testGrace
	t.Cleanup(func() {
		if err := r.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return r, l
}

// startTestRunner returns a started runner of newTestRunner.
func startTestRunner(t *testing.T, cfg Config) (*Runner, *logs) {
	t.Helper()
	r, l := newTestRunner(t, cfg)
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r, l
}

// run runs job, and returns its result and its output.
func run(t *testing.T, r *Runner, job Job) (Result, string) {
	t.Helper()
	var out bytes.Buffer
	res := r.Run(t.Context(), job, &out)
	return res, out.String()
}

// checkCleanedUp checks that no workspace is left in the runs dir.
func checkCleanedUp(t *testing.T, r *Runner) {
	t.Helper()
	entries, err := os.ReadDir(r.cfg.RunsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("the runs dir has %v, want nothing", entries)
	}
}

// watcher is an output that tells when it gets a line.
type watcher struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	line string
	seen chan struct{}
}

func newWatcher(line string) *watcher {
	return &watcher{line: line, seen: make(chan struct{})}
}

func (w *watcher) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if w.line != "" && strings.Contains(w.buf.String(), w.line+"\n") {
		w.line = ""
		close(w.seen)
	}
	return len(p), nil
}

func (w *watcher) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// await waits until the watcher gets its line, or the test's run ends with
// res.
func (w *watcher) await(t *testing.T, res <-chan Result) {
	t.Helper()
	select {
	case <-w.seen:
	case r := <-res:
		t.Fatalf("the run ended with %+v before it printed %q; its output:\n%s", r, w.line, w)
	case <-time.After(30 * time.Second):
		t.Fatalf("the run didn't print %q; its output:\n%s", w.line, w)
	}
}

// goRun runs job in the background, with ctx, and returns its result's
// channel and its output.
func goRun(ctx context.Context, r *Runner, job Job, line string) (<-chan Result, *watcher) {
	w := newWatcher(line)
	res := make(chan Result, 1)
	go func() { res <- r.Run(ctx, job, w) }()
	return res, w
}

// pidOf returns the pid that the output's line "name PID" has.
func pidOf(t *testing.T, out, name string) int {
	t.Helper()
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			pid, err := strconv.Atoi(v)
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
	}
	t.Fatalf("no %q line in the output:\n%s", name, out)
	return 0
}

// awaitGone waits until the process pid is gone: dead, as a zombie that
// its parent, init, has yet to reap, or reaped.
func awaitGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); alive(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive", pid)
		}
	}
}

// alive reports whether the process pid exists, and isn't a zombie, which
// only Linux's /proc tells.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return true
	}
	state := statusFields(string(b))["State"]
	return state == "" || (state[0] != 'Z' && state[0] != 'X')
}

func TestRun(t *testing.T) {
	r, l := startTestRunner(t, Config{})
	res, out := run(t, r, testJob(t, "print out\nstderr err\nprint out again\n"))
	if res != (Result{}) || out != "out\nerr\nout again\n" {
		t.Errorf("Run = %+v, with the output %q; want exit code 0, with stdout and stderr merged", res, out)
	}
	checkCleanedUp(t, r)
	runs := l.find(t, "WARN", fallbackRunMessage)
	if len(runs) != 1 || runs[0]["run_id"] != testRunID || runs[0]["project_id"] != testProjectID {
		t.Errorf("the log has %v, want a WARN line about the run without isolation; the log:\n%s", runs, l)
	}

	// Each run executes, without isolation, with that warning.
	job := testJob(t, "exit 3\n")
	job.RunID = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e"
	if res, _ := run(t, r, job); res != (Result{ExitCode: 3}) {
		t.Errorf("Run = %+v, want exit code 3", res)
	}
	if runs := l.find(t, "WARN", fallbackRunMessage); len(runs) != 2 || runs[1]["run_id"] != job.RunID {
		t.Errorf("the log has %v, want a WARN line for each run; the log:\n%s", runs, l)
	}
	checkCleanedUp(t, r)
}

// A run executes ansible-playbook in its workspace, as its HOME, with the
// arguments of its job, and with the environment of a run and nothing else.
func TestRunCommand(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	ws := filepath.Join(r.cfg.RunsDir, testRunID)
	tests := []struct {
		name   string
		change func(job *Job)
		want   string
	}{
		{"run", func(*Job) {}, "playbook.yml"},
		{"check", func(job *Job) { job.Mode = ModeCheck }, "--check --diff playbook.yml"},
		{"limit", func(job *Job) { job.Limit = []string{"web-1"} }, "--limit @limit.txt playbook.yml"},
		{"extra vars", func(job *Job) { job.ExtraVars = secret.FromString("a: 1\n") }, "-e @extra-vars.yml playbook.yml"},
		{"all", func(job *Job) {
			job.Mode, job.Limit, job.ExtraVars = ModeCheck, []string{"web-1"}, secret.FromString("a: 1\n")
		}, "--check --diff --limit @limit.txt -e @extra-vars.yml playbook.yml"},
	}
	for _, tt := range tests {
		job := testJob(t, "args\npwd\nenv\n")
		tt.change(&job)
		res, out := run(t, r, job)
		want := strings.Join([]string{
			"args: " + tt.want,
			ws,
			"ANSIBLE_COLLECTIONS_PATH=" + ansible.ImageCollections,
			"ANSIBLE_CONFIG=" + ws + "/ansible.cfg",
			"ANSIBLE_LOCAL_TEMP=" + ws + "/tmp",
			"ANSIBLE_NOCOLOR=1",
			"HOME=" + ws,
			"LANG=C.UTF-8",
			"MYLAB_ANSIBLE_DIR=",
			"PATH=/opt/ansible/bin:/usr/bin:/bin",
			"PYTHONDONTWRITEBYTECODE=1",
		}, "\n") + "\n"
		// macOS resolves the temporary directory's symbolic link.
		out = strings.ReplaceAll(out, "/private"+ws, ws)
		if res != (Result{}) || out != want {
			t.Errorf("%s: Run = %+v, with the output:\n%s\nwant exit code 0, with the output:\n%s", tt.name, res, out, want)
		}
	}
}

// The workspace has the files of the job, which only the run can read.
func TestRunWorkspace(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	job := goldenJob(t)
	job.ExtraVars = secret.FromString("a: 1\n")
	job.Limit = []string{"web-1"}
	job.Playbook = "ls\ncat keys/" + testKeyID + "\ncat extra-vars.yml\ncat limit.txt\n"
	res, out := run(t, r, job)
	want := strings.Join([]string{
		". drwx------",
		"ansible.cfg -rw-------",
		"cp drwx------",
		"extra-vars.yml -rw-------",
		"inventory.json -rw-------",
		"keys drwx------",
		"keys/" + testKeyID + " -rw-------",
		"keys/" + testKeyID2 + " -rw-------",
		"known_hosts -rw-------",
		"limit.txt -rw-------",
		"playbook.yml -rw-------",
		"tmp drwx------",
		"private key 1",
		"a: 1",
		"web-1",
	}, "\n") + "\n"
	if res != (Result{}) || out != want {
		t.Errorf("Run = %+v, with the output:\n%s\nwant exit code 0, with the output:\n%s", res, out, want)
	}
	checkCleanedUp(t, r)
}

// A run that's cancelled gets SIGTERM, and SIGKILL after the grace period.
// One that exits by itself on SIGTERM keeps its exit code.
func TestRunCancel(t *testing.T) {
	tests := []struct {
		name   string
		script string
		want   Result
		// killed reports whether the run's end waits for the grace period.
		killed bool
	}{
		{"SIGTERM", "print started\nsleep 1h\n", Result{ExitCode: -1, Cancelled: true}, false},
		{"SIGTERM ignored", "ignore-term\nprint started\nsleep 1h\n", Result{ExitCode: -1, Cancelled: true}, true},
		{"exit on SIGTERM", "exit-on-term 7\nprint started\nsleep 1h\n", Result{ExitCode: 7, Cancelled: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := startTestRunner(t, Config{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			res, w := goRun(ctx, r, testJob(t, tt.script), "started")
			w.await(t, res)
			cancelled := time.Now()
			cancel()
			got := <-res
			took := time.Since(cancelled)
			if got != tt.want {
				t.Errorf("Run = %+v, want %+v", got, tt.want)
			}
			if killed := took >= testGrace; killed != tt.killed {
				t.Errorf("the run ended %s after it was cancelled, with a grace period of %s", took, testGrace)
			}
			checkCleanedUp(t, r)
		})
	}
}

// A run that runs out of time ends as a cancelled one does, but it's timed
// out. Its timeout is the job's, at most MaxDuration.
func TestRunTimeout(t *testing.T) {
	tests := []struct {
		name             string
		timeout, maxTime time.Duration
	}{
		{"the job's timeout", 200 * time.Millisecond, time.Hour},
		{"no timeout", 0, 200 * time.Millisecond},
		{"a timeout above the maximum", time.Hour, 200 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := startTestRunner(t, Config{MaxDuration: tt.maxTime})
			job := testJob(t, "sleep 1h\n")
			job.Timeout = tt.timeout
			start := time.Now()
			res, _ := run(t, r, job)
			if res != (Result{ExitCode: -1, TimedOut: true}) {
				t.Errorf("Run = %+v, want a timeout", res)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the run took %s, with a timeout of 200ms", took)
			}
			checkCleanedUp(t, r)
		})
	}
}

// Stop fails the runs that wait for a uid, cancels the runs in flight, waits
// for their cleanup, and refuses new runs.
func TestStop(t *testing.T) {
	r, _ := startTestRunner(t, Config{UIDs: []int{20001}})
	running, w := goRun(t.Context(), r, testJob(t, "print started\nsleep 1h\n"), "started")
	w.await(t, running)
	waiting := make(chan Result, 1)
	job := testJob(t, "exit 0\n")
	job.RunID = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e"
	job.Started = func() { t.Error("the waiting run started") }
	go func() { waiting <- r.Run(t.Context(), job, nil) }()
	awaitWaiters(t, r.pool, 1)

	if err := r.Stop(t.Context()); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	// Stop returned after the runs' cleanup. Their Run calls return then,
	// though their goroutines may not have sent the results yet.
	checkCleanedUp(t, r)
	select {
	case res := <-running:
		if res != (Result{ExitCode: -1, Cancelled: true, Err: ErrShuttingDown}) {
			t.Errorf("the running run's Run = %+v, want it cancelled with ErrShuttingDown", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the running run's Run didn't return after Stop")
	}
	select {
	case res := <-waiting:
		if res != (Result{ExitCode: -1, Cancelled: true, Err: ErrShuttingDown}) {
			t.Errorf("the waiting run's Run = %+v, want it cancelled with ErrShuttingDown", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting run's Run didn't return after Stop")
	}

	if err := r.Check(); !errors.Is(err, ErrShuttingDown) {
		t.Errorf("Check after Stop = %v, want ErrShuttingDown", err)
	}
	if res := r.Run(t.Context(), testJob(t, "exit 0\n"), nil); res != (Result{ExitCode: -1, Cancelled: true, Err: ErrShuttingDown}) {
		t.Errorf("Run after Stop = %+v, want it refused with ErrShuttingDown", res)
	}
	if err := r.Stop(t.Context()); err != nil {
		t.Errorf("a second Stop = %v", err)
	}
}

// A uid that a run frees while the runner stops goes to no run that waits
// for one: Stop has failed them already, so that no run starts once Stop
// begins (#263).
func TestStopFreesNoUIDToAWaitingRun(t *testing.T) {
	r, _ := startTestRunner(t, Config{UIDs: []int{20001}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	running, w := goRun(ctx, r, testJob(t, "print started\nsleep 1h\n"), "started")
	w.await(t, running)
	job := testJob(t, "exit 0\n")
	job.RunID = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e"
	job.Started = func() { t.Error("the waiting run started") }
	waiting, _ := goRun(t.Context(), r, job, "")
	awaitWaiters(t, r.pool, 1)

	// The running run ends within Stop, before Stop cancels it, as a run
	// that ends by itself may: its Run returns once its uid is free.
	r.beforeCancel = func() {
		r.beforeCancel = nil // for the Stop of the test's cleanup
		cancel()
		if res := <-running; res != (Result{ExitCode: -1, Cancelled: true}) {
			t.Errorf("the running run's Run = %+v, want it cancelled", res)
		}
		r.pool.mu.Lock()
		free := slices.Clone(r.pool.free)
		r.pool.mu.Unlock()
		if !slices.Equal(free, []int{20001}) {
			t.Errorf("the free uids are %v, want the freed uid 20001, which no run that waited got", free)
		}
	}
	if err := r.Stop(t.Context()); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	if res := <-waiting; res != (Result{ExitCode: -1, Cancelled: true, Err: ErrShuttingDown}) {
		t.Errorf("the waiting run's Run = %+v, want it cancelled with ErrShuttingDown", res)
	}
	checkCleanedUp(t, r)
}

// Stop gives up on the runs that are still ending when its context is done.
func TestStopTimeout(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	r.termGrace = 2 * time.Second
	res, w := goRun(t.Context(), r, testJob(t, "ignore-term\nprint started\nsleep 1h\n"), "started")
	w.await(t, res)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := r.Stop(ctx); err == nil || !strings.Contains(err.Error(), "runner: runs are still ending: context deadline exceeded") {
		t.Errorf("Stop = %v, want an error about the runs that are still ending", err)
	}
	if got := <-res; got != (Result{ExitCode: -1, Cancelled: true, Err: ErrShuttingDown}) {
		t.Errorf("Run = %+v, want it cancelled with ErrShuttingDown", got)
	}
}

// awaitWaiters waits until n runs wait for a uid of p.
func awaitWaiters(t *testing.T, p *pool, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if got := p.waiting(); got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d runs wait for a uid, want %d", p.waiting(), n)
		}
	}
}

// A project's runs get the uids in the order that they ask for them, and
// one whose context is done stops waiting.
func TestRunWaitsForAUID(t *testing.T) {
	r, _ := startTestRunner(t, Config{UIDs: []int{20001}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, w := goRun(ctx, r, testJob(t, "print started\nsleep 1h\n"), "started")
	w.await(t, first)

	var mu sync.Mutex
	var order []string
	results := make(map[string]<-chan Result)
	var cancelWaiter context.CancelFunc
	for i, name := range []string{"second", "cancelled", "third"} {
		job := testJob(t, "exit 0\n")
		job.RunID = fmt.Sprintf("019ae182-3c00-7a1b-8c2d-3e4f5a6b7c9%d", i)
		job.Started = func() {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name)
		}
		ctx := t.Context()
		if name == "cancelled" {
			ctx, cancelWaiter = context.WithCancel(ctx)
		}
		results[name], _ = goRun(ctx, r, job, "")
		awaitWaiters(t, r.pool, i+1)
	}
	cancelWaiter()
	if res := <-results["cancelled"]; res != (Result{ExitCode: -1, Cancelled: true}) {
		t.Errorf("the cancelled run's Run = %+v, want it cancelled", res)
	}
	awaitWaiters(t, r.pool, 2)

	cancel()
	for _, name := range []string{"second", "third"} {
		if res := <-results[name]; res != (Result{}) {
			t.Errorf("the %s run's Run = %+v, want exit code 0", name, res)
		}
	}
	if res := <-first; res != (Result{ExitCode: -1, Cancelled: true}) {
		t.Errorf("the first run's Run = %+v, want it cancelled", res)
	}
	if want := []string{"second", "third"}; !slices.Equal(order, want) {
		t.Errorf("the runs started in the order %q, want %q", order, want)
	}
	checkCleanedUp(t, r)
}

// A run whose context is done as it gets its uid never starts, and passes
// the uid on.
func TestRunCancelledBeforeItStarts(t *testing.T) {
	r, _ := startTestRunner(t, Config{UIDs: []int{20001}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	job := testJob(t, "print started\n")
	job.Started = func() { t.Error("the cancelled run started") }
	var out bytes.Buffer
	if res := r.Run(ctx, job, &out); res != (Result{ExitCode: -1, Cancelled: true}) || out.Len() > 0 {
		t.Errorf("Run = %+v, with the output %q; want it cancelled, without output", res, out.String())
	}
	if res, _ := run(t, r, testJob(t, "exit 0\n")); res != (Result{}) {
		t.Errorf("the next run's Run = %+v, want exit code 0", res)
	}
	checkCleanedUp(t, r)
}

// A run's processes go with it, even those that it leaves behind.
func TestRunKillsTheProcessGroup(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	res, out := run(t, r, testJob(t, "spawn-child\nprint done\n"))
	if res != (Result{}) || !strings.HasSuffix(out, "done\n") {
		t.Errorf("Run = %+v, with the output %q; want exit code 0", res, out)
	}
	awaitGone(t, pidOf(t, out, "child"))
}

// Without isolation, a process that left the run's process group survives
// it, and may hold the output open: the run ends once the output's grace
// period passes.
func TestRunEscapedProcess(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	start := time.Now()
	res, out := run(t, r, testJob(t, "spawn-escaped 1h\nprint done\n"))
	pid := pidOf(t, out, "escaped")
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if res != (Result{}) || !strings.HasSuffix(out, "done\n") {
		t.Errorf("Run = %+v, with the output %q; want exit code 0", res, out)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the run took %s", took)
	}
	checkCleanedUp(t, r)
}

// failingWriter fails every write.
type failingWriter struct{ writes int }

func (w *failingWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("disk full")
}

// A run whose output can't be written goes on to its end: its output is
// read and discarded, so that it never blocks.
func TestRunOutputFails(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	out := &failingWriter{}
	res := r.Run(t.Context(), testJob(t, "flood 1000000\nexit 4\n"), out)
	if res.ExitCode != 4 || res.Cancelled || res.TimedOut || res.Err == nil ||
		res.Err.Error() != "runner: write the output: disk full" || out.writes != 1 {
		t.Errorf("Run = %+v, with %d writes; want exit code 4, and the write's error after one write", res, out.writes)
	}
	checkCleanedUp(t, r)
}

// The cleanup deletes what the run left in its workspace, which it may
// have made unreadable.
func TestRunCleansUpTheWorkspace(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	res, out := run(t, r, testJob(t, "lock tmp/locked\nlock locked\nchmod 0500 tmp\n"))
	if res != (Result{}) {
		t.Errorf("Run = %+v, with the output %q; want exit code 0", res, out)
	}
	checkCleanedUp(t, r)
}

// A uid whose cleanup fails is out of service until the master restarts.
func TestRunCleanupFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes the workspace from the read-only runs dir")
	}
	r, l := startTestRunner(t, Config{UIDs: []int{20001}})
	// The run takes the runs dir's write permission, which its removal
	// needs.
	res, out := run(t, r, testJob(t, "chmod 0500 ..\n"))
	if err := os.Chmod(r.cfg.RunsDir, 0o700); err != nil { //nolint:gosec // G302: a directory.
		t.Fatal(err)
	}
	if res != (Result{}) {
		t.Errorf("Run = %+v, with the output %q; want exit code 0", res, out)
	}
	if lines := l.find(t, "ERROR", "a run's cleanup failed"); len(lines) != 1 || lines[0]["uid"] != 20001.0 ||
		lines[0]["run_id"] != testRunID || !strings.Contains(lines[0]["error"].(string), "permission denied") {
		t.Errorf("the log has %v, want an ERROR line about the cleanup; the log:\n%s", lines, l)
	}
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable once every uid is out of service", err)
	}
	job := testJob(t, "exit 0\n")
	job.RunID = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e"
	if res, _ := run(t, r, job); res != (Result{ExitCode: -1, Err: ErrUnavailable}) {
		t.Errorf("Run = %+v, want ErrUnavailable", res)
	}
}

// An invalid job is refused before anything of it is written.
func TestRunInvalidJob(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	job := testJob(t, "exit 0\n")
	job.Targets[0].Address = "{{ lookup('pipe', 'id') }}"
	res, _ := run(t, r, job)
	if res.ExitCode != -1 || res.Cancelled || res.Err == nil || !strings.Contains(res.Err.Error(), "the address isn't") {
		t.Errorf("Run = %+v, want the job refused", res)
	}
	checkCleanedUp(t, r)
}

// A run whose workspace can't be prepared, or whose ansible-playbook can't
// start, ends at once, and its uid is free again. A workspace that the run
// didn't create stays.
func TestRunPrepareFails(t *testing.T) {
	r, _ := startTestRunner(t, Config{UIDs: []int{20001}})
	ws := filepath.Join(r.cfg.RunsDir, testRunID)
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(ws, "marker")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, _ := run(t, r, testJob(t, "exit 0\n"))
	if res.ExitCode != -1 || res.Err == nil || !strings.Contains(res.Err.Error(), "runner: run "+testRunID+": prepare the workspace: ") ||
		!errors.Is(res.Err, fs.ErrExist) {
		t.Errorf("Run = %+v, want an error about the workspace", res)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the workspace that the run didn't create is gone: %v", err)
	}
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}

	r.ansible = filepath.Join(t.TempDir(), "ansible-playbook")
	res, _ = run(t, r, testJob(t, "exit 0\n"))
	if res.ExitCode != -1 || res.Err == nil || !strings.Contains(res.Err.Error(), "runner: run "+testRunID+": start ansible-playbook: ") {
		t.Errorf("Run = %+v, want an error about ansible-playbook", res)
	}
	checkCleanedUp(t, r)

	// The uid is free again.
	r.ansible = os.Args[0]
	if res, _ := run(t, r, testJob(t, "exit 0\n")); res != (Result{}) {
		t.Errorf("Run = %+v, want exit code 0", res)
	}
}

// A run finds the collections that the operator installed before the image's,
// and their Python packages (RUN-05). One that can't tell what's installed
// doesn't start.
func TestRunInstalled(t *testing.T) {
	r, _ := startTestRunner(t, Config{})
	dir := t.TempDir()
	gen := ansibletest.Install(t, dir, map[string]string{"installed.json": "{}"})
	r.installation = ansible.NewAt(dir, "/nonexistent")
	res, out := run(t, r, testJob(t, "env\n"))
	for _, want := range []string{
		"ANSIBLE_COLLECTIONS_PATH=" + gen + "/collections:" + ansible.ImageCollections + "\n", "MYLAB_ANSIBLE_DIR=" + gen + "\n",
	} {
		if res != (Result{}) || !strings.Contains(out, want) {
			t.Errorf("Run = %+v, with the environment\n%s\nwant exit code 0, with %s", res, out, want)
		}
	}
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // G302: the lax mode is the test's.
		t.Fatal(err)
	}
	if res, _ := run(t, r, testJob(t, "env\n")); res.Err == nil || !strings.Contains(res.Err.Error(), "only the master may write to") {
		t.Errorf("Run where any uid may install = %+v, want an error", res)
	}
	checkCleanedUp(t, r)
}

// Start warns about the Python packages that are missing once the image's
// Python changed, and names the command that installs them again.
func TestStartMissingPython(t *testing.T) {
	venv := t.TempDir()
	if err := os.MkdirAll(filepath.Join(venv, "lib", "python3.14"), 0o755); err != nil { //nolint:gosec // G301: a test's directory.
		t.Fatal(err)
	}
	for _, python := range []string{"python3.13", "python3.14"} {
		dir := t.TempDir()
		ansibletest.Install(t, dir, map[string]string{
			"installed.json": `{"collections": {}, "python": {"proxmoxer": "2.3.0"}}`,
			python + "/proxmoxer-2.3.0.dist-info/METADATA": "Name: proxmoxer\nVersion: 2.3.0\n",
		})
		r, l := newTestRunner(t, Config{})
		r.installation = ansible.NewAt(dir, venv)
		if err := r.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		lines := l.find(t, "WARN", "Python packages that were installed")
		if python == "python3.14" {
			if len(lines) != 0 {
				t.Errorf("with the packages there, the log has %v", lines)
			}
			continue
		}
		if len(lines) != 1 || !strings.Contains(lines[0]["msg"].(string), "mylab-master ansible sync") ||
			lines[0]["python"] != "3.14" || !reflect.DeepEqual(lines[0]["packages"], []any{"proxmoxer==2.3.0"}) {
			t.Errorf("with the packages of Python 3.13, the log has %v, want a warning that names them, and sync", lines)
		}
	}
}

// Start detects how runs execute, and logs it.
func TestStart(t *testing.T) {
	program := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(program, nil, 0o755); err != nil { //nolint:gosec // G306: a program.
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(private, nil, 0o750); err != nil { //nolint:gosec // G306: a program.
		t.Fatal(err)
	}
	notAProgram := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(notAProgram, nil, 0o644); err != nil { //nolint:gosec // G306: a file that anyone may read.
		t.Fatal(err)
	}
	runsDir := func(mode fs.FileMode) func(t *testing.T) string {
		return func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "runs")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			return dir
		}
	}
	symlink := func(t *testing.T) string {
		dir := filepath.Join(t.TempDir(), "runs")
		if err := os.Symlink(t.TempDir(), dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	missing := func(t *testing.T) string { return filepath.Join(t.TempDir(), "a", "runs") }
	allCaps := func() ([]string, error) { return nil, nil }
	noCaps := func() ([]string, error) { return missingCaps(0), nil }
	unreadable := func() ([]string, error) { return nil, errors.New("no /proc") }

	const ready = "INFO playbook runner ready\n"
	tests := []struct {
		name    string
		dev     bool
		caps    func() ([]string, error)
		ansible string
		runsDir func(t *testing.T) string
		// want is the log, a line each, and isolated whether runs are.
		want     string
		isolated bool
	}{
		{"isolated", false, allCaps, program, runsDir(0o711), ready, true},
		{"isolated, runs dir 0701", false, allCaps, program, runsDir(0o701), ready, true},
		{"isolated in development", true, allCaps, program, runsDir(0o711), ready, true},
		{"fallback", true, noCaps, program, runsDir(0o700), "WARN " + fallbackStartMessage + "\n" + ready, false},
		{"fallback, with a program for the master only", true, noCaps, private, runsDir(0o700),
			"WARN " + fallbackStartMessage + "\n" + ready, false},
		{"fallback creates the runs dir", true, noCaps, program, missing, "WARN " + fallbackStartMessage + "\n" + ready, false},
		{"no capabilities in production", false, noCaps, program, runsDir(0o711),
			"ERROR playbook runs are unavailable: the master lacks capabilities that isolate them; give its container " +
				"CAP_CHOWN, CAP_KILL, CAP_SETGID and CAP_SETUID, without no-new-privileges (DESIGN §6.7)\n", false},
		{"unreadable capabilities", false, unreadable, program, runsDir(0o711),
			"ERROR playbook runs are unavailable: can't read the master's capabilities\n", false},
		{"unreadable capabilities in development", true, unreadable, program, runsDir(0o711),
			"WARN playbook runs are unavailable: can't read the master's capabilities\n", false},
		{"no Ansible", false, allCaps, filepath.Join(t.TempDir(), "x"), runsDir(0o711),
			"ERROR playbook runs are unavailable: Ansible isn't installed as the image installs it\n", false},
		{"Ansible for the master only", false, allCaps, private, runsDir(0o711),
			"ERROR playbook runs are unavailable: Ansible isn't installed as the image installs it\n", false},
		{"Ansible not a program", true, noCaps, notAProgram, runsDir(0o711), "WARN " + fallbackStartMessage +
			"\nWARN playbook runs are unavailable: Ansible isn't installed as the image installs it\n", false},
		{"Ansible a directory", false, allCaps, t.TempDir(), runsDir(0o711),
			"ERROR playbook runs are unavailable: Ansible isn't installed as the image installs it\n", false},
		{"no runs dir", false, allCaps, program, missing,
			"ERROR playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces\n", false},
		{"a runs dir that others can list", false, allCaps, program, runsDir(0o755),
			"ERROR playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces\n", false},
		{"a runs dir that run uids can't traverse", false, allCaps, program, runsDir(0o700),
			"ERROR playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces\n", false},
		{"a runs dir that's a symbolic link", true, noCaps, program, symlink, "WARN " + fallbackStartMessage +
			"\nWARN playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, l := newTestRunner(t, Config{RunsDir: tt.runsDir(t), Development: tt.dev})
			r.cfg.Development = tt.dev
			// Uids that the test's own uid may stand for: the runner checks
			// that they exist.
			r.cfg.UIDs = []int{os.Getuid()}
			r.pool = newPool(r.cfg.UIDs)
			r.missingCaps, r.ansible = tt.caps, tt.ansible
			if tt.name == "fallback creates the runs dir" {
				// A umask that MkdirAll's mode goes through: the runner
				// sets the mode itself.
				defer syscall.Umask(syscall.Umask(0o077))
			}
			if err := r.Start(t.Context()); err != nil {
				t.Fatalf("Start = %v", err)
			}
			if got := l.levels(t); got != tt.want {
				t.Errorf("the log:\n%s\nwant:\n%s", got, tt.want)
			}
			wantMode := unavailable
			if strings.HasSuffix(tt.want, ready) {
				wantMode = fallback
				if tt.isolated {
					wantMode = isolated
				}
				if line := l.find(t, "INFO", "playbook runner ready")[0]; line["isolated"] != tt.isolated ||
					line["runs_dir"] != r.cfg.RunsDir || line["uids"] != 1.0 {
					t.Errorf("the log line %v, want isolated %t, the runs dir and one uid", line, tt.isolated)
				}
				if fi, err := os.Lstat(r.cfg.RunsDir); err != nil || !fi.IsDir() {
					t.Errorf("the runs dir: %v, %v", fi, err)
				} else if tt.name == "fallback creates the runs dir" && fi.Mode().Perm() != 0o711 {
					t.Errorf("the runs dir has mode %v, want 0711", fi.Mode())
				}
			}
			if r.mode != wantMode {
				t.Errorf("the mode is %d, want %d", r.mode, wantMode)
			}
			wantCheck := error(nil)
			if wantMode == unavailable {
				wantCheck = ErrUnavailable
				if res := r.Run(t.Context(), testJob(t, "exit 0\n"), nil); res != (Result{ExitCode: -1, Err: ErrUnavailable}) {
					t.Errorf("Run = %+v, want ErrUnavailable", res)
				}
			}
			if err := r.Check(); err != wantCheck { //nolint:errorlint // the error itself.
				t.Errorf("Check = %v, want %v", err, wantCheck)
			}
		})
	}
}

// The lack of capabilities is logged with the missing ones.
func TestStartMissingCapabilities(t *testing.T) {
	r, l := newTestRunner(t, Config{})
	r.cfg.Development = false
	r.missingCaps = func() ([]string, error) { return missingCaps(0b1100001), nil }
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	lines := l.find(t, "ERROR", "playbook runs are unavailable: the master lacks capabilities")
	if len(lines) != 1 || fmt.Sprint(lines[0]["missing"]) != "[CAP_SETUID]" {
		t.Errorf("the log has %v, want an ERROR line with the missing capability; the log:\n%s", lines, l)
	}
}

// A runs dir that another uid owns makes runs unavailable: that uid could
// reach the workspaces.
func TestStartRunsDirOfAnotherUID(t *testing.T) {
	r, l := newTestRunner(t, Config{})
	r.cfg.Development = false
	r.missingCaps = func() ([]string, error) { return nil, nil }
	r.ansible = filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(r.ansible, nil, 0o755); err != nil { //nolint:gosec // G306: a program.
		t.Fatal(err)
	}
	if err := os.Chmod(r.cfg.RunsDir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
		t.Fatal(err)
	}
	// The master is another uid than the test's, which owns the runs dir.
	r.uid = os.Getuid() + 1
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	lines := l.find(t, "ERROR", "playbook runs are unavailable: the runs dir, MYLAB_RUNS_DIR, can't hold workspaces")
	want := fmt.Sprintf("%s isn't the master's: uid %d owns it, and the master is uid %d", r.cfg.RunsDir, os.Getuid(), r.uid)
	if len(lines) != 1 || lines[0]["error"] != want {
		t.Errorf("the log has %v, want an ERROR line with the error %q; the log:\n%s", lines, want, l)
	}
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable", err)
	}
}

// Check and Run refuse runs until Start.
func TestRunBeforeStart(t *testing.T) {
	r, _ := newTestRunner(t, Config{})
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable", err)
	}
	if res := r.Run(t.Context(), testJob(t, "exit 0\n"), nil); res != (Result{ExitCode: -1, Err: ErrUnavailable}) {
		t.Errorf("Run = %+v, want ErrUnavailable", res)
	}
}

// With isolation, a run uid without a passwd entry is out of service.
func TestStartUserWithoutPasswdEntry(t *testing.T) {
	const noUser = 2147480001
	if _, err := user.LookupId(strconv.Itoa(noUser)); err == nil {
		t.Skipf("uid %d has a passwd entry", noUser)
	}
	if _, err := user.LookupId(strconv.Itoa(os.Getuid())); err != nil {
		t.Skipf("the test's uid has no passwd entry: %v", err)
	}
	program := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(program, nil, 0o755); err != nil { //nolint:gosec // G306: a program.
		t.Fatal(err)
	}
	for _, uids := range [][]int{{os.Getuid(), noUser}, {noUser}} {
		r, l := newTestRunner(t, Config{UIDs: uids})
		if err := os.Chmod(r.cfg.RunsDir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse it.
			t.Fatal(err)
		}
		r.cfg.Development = false
		r.ansible = program
		r.missingCaps = func() ([]string, error) { return nil, nil }
		if err := r.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		lines := l.find(t, "ERROR", "a run uid has no passwd entry")
		if len(lines) != 1 || lines[0]["uid"] != float64(noUser) {
			t.Errorf("uids %v: the log has %v, want an ERROR line about uid %d; the log:\n%s", uids, lines, noUser, l)
		}
		wantCheck, wantLast := error(nil), "INFO playbook runner ready"
		if len(uids) == 1 {
			wantCheck = ErrUnavailable
			wantLast = "ERROR playbook runs are unavailable: every run uid is out of service; the errors above say why"
		}
		if got := l.levels(t); !strings.HasSuffix(got, wantLast+"\n") {
			t.Errorf("uids %v: the log:\n%s\nwant it to end with %q", uids, got, wantLast)
		}
		if err := r.Check(); err != wantCheck { //nolint:errorlint // the error itself.
			t.Errorf("uids %v: Check = %v, want %v", uids, err, wantCheck)
		}
	}
}

// Start cleans up the workspaces that runs left in the runs dir: without
// isolation, all of them, and with it, those that the master owns, which no
// run's process ever ran in.
func TestStartCleansUpLeftovers(t *testing.T) {
	for _, isolate := range []bool{false, true} {
		t.Run(fmt.Sprint("isolated ", isolate), func(t *testing.T) {
			r, l := newTestRunner(t, Config{})
			dir := r.cfg.RunsDir
			if isolate {
				if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse it.
					t.Fatal(err)
				}
				r.missingCaps = func() ([]string, error) { return nil, nil }
				r.cfg.UIDs = []int{os.Getuid()}
				r.pool = newPool(r.cfg.UIDs)
			}
			ws := filepath.Join(dir, testRunID)
			for _, d := range []string{ws, filepath.Join(ws, "tmp")} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := lockDir(filepath.Join(ws, "tmp", "locked")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(ws, 0); err != nil {
				t.Fatal(err)
			}
			// The runner leaves what isn't a workspace.
			for _, name := range []string{"not-a-run", "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e"} {
				if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8f"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(dir, "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c90")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e")); err != nil {
				t.Fatal(err)
			}

			if err := r.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			if want := "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8f 019ae182-3c00-7a1b-8c2d-3e4f5a6b7c90 not-a-run"; strings.Join(names, " ") != want {
				t.Errorf("the runs dir has %q, want %q", names, want)
			}
			if lines := l.find(t, "INFO", "cleaned up a workspace that a run left"); len(lines) != 1 || lines[0]["workspace"] != ws {
				t.Errorf("the log has %v, want an INFO line about the workspace; the log:\n%s", lines, l)
			}
			if lines := l.find(t, "INFO", "playbook runner ready"); len(lines) != 1 || lines[0]["isolated"] != isolate {
				t.Errorf("the log:\n%s\nwant the runner ready", l)
			}
		})
	}
}

// A runs dir that can't be listed makes runs unavailable: no uid is known
// to be clean.
func TestStartUnlistableRunsDir(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root lists any directory")
	}
	r, l := newTestRunner(t, Config{})
	if err := os.Chmod(r.cfg.RunsDir, 0o300); err != nil { //nolint:gosec // G302: a runs dir that the master can't list.
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.cfg.RunsDir, 0o700) }) //nolint:gosec // G302: a directory.
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := "WARN " + fallbackStartMessage +
		"\nWARN playbook runs are unavailable: can't clean up the workspaces in the runs dir\n"
	if got := l.levels(t); got != want {
		t.Errorf("the log:\n%s\nwant:\n%s", got, want)
	}
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable", err)
	}
}
