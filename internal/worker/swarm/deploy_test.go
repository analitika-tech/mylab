package swarm_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/internal/worker/swarm"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
	"github.com/analitika-tech/myLab/protocol/mux/muxtest"
)

// fakeDocker is the fake docker CLI's binary, which TestMain builds.
var fakeDocker string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakedocker")
	if err != nil {
		panic(err)
	}
	fakeDocker = filepath.Join(dir, "docker")
	//nolint:gosec,noctx // G204: go build of the fake, into the test's directory.
	if out, err := exec.Command("go", "build", "-o", fakeDocker, "./testdata/fakedocker").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// script is the fake's script.
type script struct {
	Version    string    `json:"version"`
	Record     string    `json:"record"`
	Lines      []string  `json:"lines"`
	Bulk       int       `json:"bulk"`
	Exit       int       `json:"exit"`
	Hang       bool      `json:"hang"`
	IgnoreTerm bool      `json:"ignore_term"`
	Updates    []updates `json:"updates"`
}

// updates is a service's update by the fake, as docker stack deploy's: its
// task template changes, unless same, with the configs and secrets, by
// name, when they're given (DEP-08).
type updates struct {
	ID      string   `json:"id"`
	Same    bool     `json:"same,omitempty"`
	Configs []string `json:"configs,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
}

// deployer is a worker with the Swarm driver, on a fake engine and a fake
// docker CLI, and the master's end of its connection.
type deployer struct {
	t      *testing.T
	engine *swarmtest.Engine
	master *mux.Mux
	conn   *muxtest.Conn
	log    *syncBuffer
	record string
	tmp    string
	cli    string
	// script is the fake's script, in bin/fake.json.
	script script
	bin    string
}

// syncBuffer is the worker's log.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// newDeployer returns a deployer whose fake CLI follows the script, and
// whose driver has the options that opts change.
func newDeployer(t *testing.T, s script, opts ...func(*swarm.Options)) *deployer {
	t.Helper()
	d := &deployer{t: t, engine: swarmtest.Start(t), log: &syncBuffer{}, record: t.TempDir(), tmp: t.TempDir()}
	d.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n1", ClusterID: "c1", ControlAvailable: true})
	bin := t.TempDir()
	d.cli = filepath.Join(bin, "docker")
	data, err := os.ReadFile(fakeDocker) //nolint:gosec // G304: the fake that TestMain built.
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.cli, data, 0o700); err != nil { //nolint:gosec // G306: an executable.
		t.Fatal(err)
	}
	s.Version = cmp.Or(s.Version, "29.10.1")
	s.Record = d.record
	d.bin = bin
	d.setScript(func(s2 *script) { *s2 = s })
	o := swarm.Options{
		Host: d.engine.Host(), DockerCLI: d.cli, TempDir: d.tmp,
		KillAfter: 300 * time.Millisecond, ChunkEvery: 20 * time.Millisecond, UpdatePoll: 100 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(d.log, nil)),
	}
	for _, change := range opts {
		change(&o)
	}
	drv, err := swarm.New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	a, b := muxtest.Pipe()
	worker, master := mux.New(a, mux.Options{}), mux.New(b, mux.Options{})
	driver.Register(worker, drv.Commands())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = worker.Run(ctx) }()
	go func() { _ = master.Run(ctx) }()
	t.Cleanup(cancel)
	d.master, d.conn = master, b
	return d
}

// setScript changes the fake's script.
func (d *deployer) setScript(change func(*script)) {
	d.t.Helper()
	change(&d.script)
	raw, _ := json.Marshal(d.script)
	if err := os.WriteFile(filepath.Join(d.bin, "fake.json"), raw, 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// open starts a deploy.
func (d *deployer) open(ctx context.Context, req protocol.DeployStackRequest) *mux.Stream[protocol.DeployOutput, protocol.DeployEnd] {
	d.t.Helper()
	st, err := mux.Open(ctx, d.master, protocol.DeployStack, req)
	if err != nil {
		d.t.Fatal(err)
	}
	return st
}

// drain reads the stream to its end, and returns the output and the end.
func drain(st *mux.Stream[protocol.DeployOutput, protocol.DeployEnd]) (string, protocol.DeployEnd, error) {
	var out strings.Builder
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := st.End()
			return out.String(), end, err
		}
		if err != nil {
			return out.String(), protocol.DeployEnd{}, err
		}
		out.WriteString(item.Text)
	}
}

// recorded reads what the fake recorded, into v; it reports whether the
// fake recorded it.
func (d *deployer) recorded(name string, v any) bool {
	d.t.Helper()
	b, err := os.ReadFile(filepath.Join(d.record, name)) //nolint:gosec // G304: the test's own directory.
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		d.t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		d.t.Fatal(err)
	}
	return true
}

func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if pe, ok := errors.AsType[*protocol.Error](err); !ok || pe.Code != code {
		t.Errorf("%s = %v, want %s", what, err, code)
	}
}

func timeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// A deploy runs docker stack deploy with exactly its arguments, the file on
// stdin, and a clean environment, streams its output in order, and ends
// with its exit code; a two-service file and a one-service file go the
// same way. Its directory is gone afterwards.
func TestDeploy(t *testing.T) {
	t.Setenv("WORKER_SECRET", "not for the deploy")
	for name, compose := range map[string]string{
		"one service":  "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n",
		"two services": "services:\n  web:\n    image: registry:5000/whoami\n  db:\n    image: postgres:17\n",
	} {
		t.Run(name, func(t *testing.T) {
			lines := []string{"Creating network hello_default", "Creating service hello_web", "overall progress: 1 out of 1 tasks",
				"verify: Service converged", "line 5", "line 6"}
			d := newDeployer(t, script{Lines: lines, Exit: 3})
			out, end, err := drain(d.open(timeout(t), protocol.DeployStackRequest{
				Stack: "hello", RevisionNumber: 2, ContentHash: strings.Repeat("a", 64), Compose: compose,
				Env: map[string]string{"TAG": "1.10"},
			}))
			if err != nil || end.ExitCode != 3 {
				t.Fatalf("the deploy ended with %+v, %v", end, err)
			}
			if out != strings.Join(lines, "\n")+"\n" {
				t.Errorf("the output is %q", out)
			}
			var args, env []string
			var stdin string
			d.recorded("args.json", &args)
			d.recorded("env.json", &env)
			d.recorded("stdin.json", &stdin)
			want := []string{"stack", "deploy", "--compose-file", "-", "--prune", "--detach=false", "--with-registry-auth", "hello"}
			if !slices.Equal(args, want) || stdin != compose {
				t.Errorf("the command got %q and stdin %q", args, stdin)
			}
			var home string
			got := map[string]string{}
			for _, kv := range env {
				k, v, _ := strings.Cut(kv, "=")
				got[k] = v
			}
			home = got["HOME"]
			wantEnv := map[string]string{
				"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME": home,
				"DOCKER_CONFIG": home, "DOCKER_HOST": d.engine.Host(), "TAG": "1.10",
			}
			if len(got) != len(wantEnv) || !strings.HasPrefix(home, d.tmp) {
				t.Errorf("the environment is %q", env)
			}
			for k, v := range wantEnv {
				if got[k] != v {
					t.Errorf("%s is %q, want %q", k, got[k], v)
				}
			}
			if _, err := os.Stat(home); !os.IsNotExist(err) {
				t.Errorf("the deploy's directory is still there: %v", err)
			}
			// The log has the deploy's stack, revision, hash, exit code and
			// duration, and nothing of its file, variables or output.
			log := d.log.String()
			for _, want := range []string{"stack=hello", "revision_number=2", "content_hash=" + strings.Repeat("a", 64),
				"exit_code=3", "duration="} {
				if !strings.Contains(log, want) {
					t.Errorf("the log doesn't have %s: %s", want, log)
				}
			}
			// The clock's fields may hold 1.10 too, as time=…:51.101 does.
			rest := clockFields.ReplaceAllString(log, "")
			for _, secret := range []string{"1.10", "image", "Creating", "converged"} {
				if strings.Contains(rest, secret) {
					t.Errorf("the log has %q: %s", secret, log)
				}
			}
		})
	}
}

// clockFields are a log's fields of the clock: the time, and a duration.
var clockFields = regexp.MustCompile(`(time|duration)=\S+`)

// pidGone waits until the process is gone.
func pidGone(t *testing.T, pid int) {
	t.Helper()
	if !eventually(func() bool { return syscall.Kill(pid, 0) != nil }) {
		t.Fatalf("the process %d is still there", pid)
	}
}

// hanging is a deploy of a fake that hangs, which has started.
type hanging struct {
	d      *deployer
	st     *mux.Stream[protocol.DeployOutput, protocol.DeployEnd]
	cancel context.CancelFunc
	pid    int
}

// startHanging opens a deploy of a fake that follows s, whose deadline is
// in the given time, and waits until the fake has started: until it
// recorded its PID. When the deadline comes first, it waits until the
// deploy has ended, and its process is gone, and returns nil.
func startHanging(t *testing.T, s script, deadline time.Duration) *hanging {
	t.Helper()
	h := &hanging{d: newDeployer(t, s)}
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	t.Cleanup(cancel)
	h.cancel = cancel
	h.st = h.d.open(ctx, protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"})
	for !h.d.recorded("pid.json", &h.pid) {
		if ctx.Err() != nil {
			if h.d.recorded("pid.json", &h.pid) {
				return h
			}
			_, _, _ = drain(h.st)
			waitGone(t, h.d.tmp)
			if h.d.recorded("pid.json", &h.pid) {
				pidGone(t, h.pid)
			}
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return h
}

// A deploy that never exits is stopped on cancel, at its deadline, and
// when the connection drops, by SIGTERM, or SIGKILL when it ignores
// SIGTERM: no process is left, and its directory is gone.
func TestCancel(t *testing.T) {
	ends := map[string]struct {
		deadline time.Duration
		end      func(d *deployer, cancel context.CancelFunc)
		want     func(err error) bool
	}{
		"cancel": {
			end:  func(_ *deployer, cancel context.CancelFunc) { cancel() },
			want: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		"the deadline": {
			deadline: 1500 * time.Millisecond,
			end:      func(*deployer, context.CancelFunc) {},
			// The worker's end, or the caller's own deadline, whichever
			// comes first.
			want: func(err error) bool {
				pe, ok := errors.AsType[*protocol.Error](err)
				return errors.Is(err, context.DeadlineExceeded) || ok && pe.Code == protocol.CodeDeadlineExceeded
			},
		},
		"a lost connection": {
			end:  func(d *deployer, _ context.CancelFunc) { d.conn.Drop() },
			want: func(err error) bool { return err != nil },
		},
	}
	fakes := map[string]script{
		"a fake that exits on SIGTERM": {Hang: true},
		"a fake that ignores SIGTERM":  {Hang: true, IgnoreTerm: true},
	}
	for endName, e := range ends {
		for fakeName, s := range fakes {
			t.Run(endName+", "+fakeName, func(t *testing.T) {
				// The fake starts within the deadline, which a loaded
				// machine may need a longer one for; the other ends have
				// waitBound.
				var h *hanging
				withRoom(t, cmp.Or(e.deadline, waitBound), func(deadline time.Duration) string {
					if h = startHanging(t, s, deadline); h == nil {
						return "the fake didn't start before it"
					}
					return ""
				})
				e.end(h.d, h.cancel)
				if _, _, err := drain(h.st); !e.want(err) {
					t.Errorf("the deploy ended with %v", err)
				}
				pidGone(t, h.pid)
				waitGone(t, h.d.tmp)
			})
		}
	}
}

// waitGone waits until the directory is empty: the deploy removed its own.
func waitGone(t *testing.T, dir string) {
	t.Helper()
	var entries []os.DirEntry
	if !eventually(func() bool {
		entries, _ = os.ReadDir(dir)
		return len(entries) == 0
	}) {
		t.Fatalf("%s still holds %v", dir, entries)
	}
}

// A consumer that grants no credits blocks the command on its output, and
// loses nothing.
func TestBackPressure(t *testing.T) {
	const bulk = 4 << 20
	d := newDeployer(t, script{Bulk: bulk})
	st := d.open(timeout(t), protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"})
	time.Sleep(time.Second)
	var done bool
	if d.recorded("done.json", &done) {
		t.Fatal("the fake wrote all its output, though nobody read it")
	}
	out, end, err := drain(st)
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v", end, err)
	}
	line := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n"
	if want := strings.Repeat(line, (bulk+len(line)-1)/len(line)); out != want {
		t.Errorf("%d bytes arrived, want the fake's %d", len(out), len(want))
	}
	if !d.recorded("done.json", &done) {
		t.Error("the fake didn't finish")
	}
}

// A node that isn't a manager with control answers not_manager, which may
// be retried, and runs nothing.
func TestNotManager(t *testing.T) {
	d := newDeployer(t, script{})
	d.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, _, err := drain(d.open(timeout(t), protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"}))
	checkCode(t, "a deploy on a worker node", err, protocol.CodeNotManager)
	if pe, ok := errors.AsType[*protocol.Error](err); ok && !pe.Retryable {
		t.Error("not_manager isn't retryable")
	}
	var args []string
	if d.recorded("args.json", &args) {
		t.Errorf("the command ran: %q", args)
	}
}

// A second deploy of the stack while one runs is a conflict; another
// stack's isn't.
func TestConflict(t *testing.T) {
	d := newDeployer(t, script{Hang: true})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	first := d.open(ctx, protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"})
	var pid int
	if !eventually(func() bool { return d.recorded("pid.json", &pid) }) {
		t.Fatal("the fake didn't start")
	}
	_, _, err := drain(d.open(timeout(t), protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"}))
	checkCode(t, "a second deploy of the stack", err, protocol.CodeConflict)
	cancel()
	_, _, _ = drain(first)
	pidGone(t, pid)
}

// The request's checks, and the CLI's, come before anything runs.
func TestRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		s    script
		req  protocol.DeployStackRequest
		code string
	}{
		"a bad stack name": {req: protocol.DeployStackRequest{Stack: "Hello", Compose: "services: {}\n"}, code: protocol.CodeBadRequest},
		"a reserved variable": {req: protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n",
			Env: map[string]string{"DOCKER_HOST": "tcp://elsewhere"}}, code: protocol.CodeBadRequest},
		"a variable that isn't a project's": {req: protocol.DeployStackRequest{Stack: "hello", Compose: "x",
			Env: map[string]string{"lower": "x"}}, code: protocol.CodeBadRequest},
		"a file over 256 KiB": {req: protocol.DeployStackRequest{Stack: "hello", Compose: strings.Repeat("#", 256<<10+1)},
			code: protocol.CodeBadRequest},
		"an old CLI": {s: script{Version: "25.0.5"}, req: protocol.DeployStackRequest{Stack: "hello", Compose: "x"},
			code: protocol.CodeDockerError},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDeployer(t, tt.s)
			_, _, err := drain(d.open(timeout(t), tt.req))
			checkCode(t, name, err, tt.code)
			var args []string
			if d.recorded("args.json", &args) {
				t.Errorf("the command ran: %q", args)
			}
		})
	}
}
