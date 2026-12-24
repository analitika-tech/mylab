package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/wsconn"
	"github.com/analitika-tech/myLab/internal/worker/agent"
	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/internal/worker/hostinfo"
	"github.com/analitika-tech/myLab/internal/worker/state"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

const (
	joinToken  = "mlj_jointokenjointokenjointokenjointokenjointoken1234" //nolint:gosec // G101: made up, for a fake master.
	credential = "mlw_credentialcredentialcredentialcredentialcredent12" //nolint:gosec // G101: made up, for a fake master.
	workerID   = "01a2552b-0264-78df-905f-29e4cce74567"
	projectID  = "01a241f9-f337-782d-af01-3eb397587b2f"
	serverID   = "01a24bdc-dadd-7792-a69a-f638e5026a7d"
	hostKey1   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq4fXdbP7GHhfL7Zi4YcBUhxpUc3NVZ/1hVAqk1DAyq root@vm-1"
	hostKey2   = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBE root@vm-1"
)

// master is a fake master, which answers each request with the next of its
// answers, or the last one, and records the requests.
type master struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// answers are status and body pairs; before, if set, runs before each
	// answer.
	answers []answer
	before  func()
	reqs    []request
}

type answer struct {
	status int
	body   string
}

type request struct {
	method, path, auth, body string
}

func newMaster(t *testing.T, answers ...answer) *master {
	m := &master{t: t, answers: answers}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *master) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.reqs = append(m.reqs, request{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)})
	a := m.answers[0]
	if len(m.answers) > 1 {
		m.answers = m.answers[1:]
	}
	before := m.before
	m.mu.Unlock()
	if before != nil {
		before()
	}
	if a.status >= 400 {
		w.Header().Set("Content-Type", "application/problem+json")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body)
}

func (m *master) requests() []request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]request(nil), m.reqs...)
}

// problem returns the answer of a refusal.
func problem(status int, code string) answer {
	return answer{status, `{"status":` + strconv.Itoa(status) + `,"code":"` + code + `","detail":"no"}`}
}

var (
	registered = answer{http.StatusCreated, `{"worker_id":"` + workerID + `","project_id":"` + projectID +
		`","server_id":"` + serverID + `","credential":"` + credential + `"}`}
	identity = answer{http.StatusOK, `{"worker_id":"` + workerID + `","project_id":"` + projectID +
		`","server_id":"` + serverID + `","server_name":"vm-1"}`}
)

// world is a host: its state directory, its SSH directory with two host
// keys, and no Docker.
type world struct {
	t              *testing.T
	stateDir       string
	stdout, stderr bytes.Buffer
	env            env
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, stateDir: t.TempDir()}
	// As systemd's StateDirectoryMode=0700 makes it.
	if err := os.Chmod(w.stateDir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its x bit.
		t.Fatal(err)
	}
	sshDir := t.TempDir()
	for name, line := range map[string]string{"ssh_host_ed25519_key.pub": hostKey1, "ssh_host_ecdsa_key.pub": hostKey2} {
		if err := os.WriteFile(filepath.Join(sshDir, name), []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sshDir, "ssh_host_ed25519_key"), []byte("PRIVATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.env = env{
		stdin:  strings.NewReader(joinToken + "\n"),
		stdout: &w.stdout, stderr: &w.stderr,
		getenv: func(string) string { return "" },
		host: hostinfo.Options{
			SSHDir: sshDir, DockerSocket: filepath.Join(sshDir, "no-docker.sock"),
			Hostname: func() (string, error) { return "vm-1", nil },
		},
		now:    func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC) },
		driver: &fakeDriver{},
		tune: func(c *agent.Config) {
			c.InitialBackoff, c.MaxBackoff = time.Millisecond, 2*time.Millisecond
		},
	}
	return w
}

// run runs mylab-worker with the arguments, and --state-dir for the
// commands that take it.
func (w *world) run(args ...string) int {
	w.t.Helper()
	w.stdout.Reset()
	w.stderr.Reset()
	if len(args) > 0 && (args[0] == "register" || args[0] == "whoami" || args[0] == "run") {
		args = append([]string{args[0], "--state-dir", w.stateDir}, args[1:]...)
	}
	return run(w.t.Context(), args, w.env)
}

// register runs register against the master.
func (w *world) register(m *master, extra ...string) int {
	w.t.Helper()
	return w.run(append([]string{"register", "--master-url", m.srv.URL, "--server-id", serverID, "--allow-insecure"}, extra...)...)
}

// writeState writes a state of the worker with the ID, for the master.
func (w *world) writeState(m *master, id string) {
	w.t.Helper()
	b, _ := json.Marshal(map[string]any{
		"master_url": m.srv.URL, "allow_insecure": true, "worker_id": id, "project_id": projectID,
		"server_id": serverID, "credential": credential, "registered_at": "2026-12-08T10:00:00Z",
	})
	if err := os.WriteFile(state.Path(w.stateDir), b, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func TestUsage(t *testing.T) {
	tests := []struct {
		args     []string
		wantCode int
		// The output must contain these; an empty one must stay empty.
		wantStdout, wantStderr string
	}{
		{[]string{"version"}, exitOK, "version: 0.0.0-dev\ncommit: unknown\nbuilt_at: unknown\nprotocol_versions: 1\n", ""},
		{[]string{"version", "--json"}, exitOK, `{"version":"0.0.0-dev","commit":"unknown","built_at":"unknown","protocol_versions":[1]}`, ""},
		{[]string{"help"}, exitOK, "Usage: mylab-worker <command>", ""},
		{[]string{"-h"}, exitOK, "Usage: mylab-worker <command>", ""},
		{[]string{"--help"}, exitOK, "Usage: mylab-worker <command>", ""},
		{[]string{"register", "-h"}, exitOK, "", "Usage: mylab-worker register --master-url"},
		{nil, exitUsage, "", "mylab-worker: no command given\n\nUsage: mylab-worker <command>"},
		{[]string{"bogus"}, exitUsage, "", "mylab-worker: unknown command \"bogus\"\n\nUsage: mylab-worker <command>"},
		{[]string{"version", "extra"}, exitUsage, "", "mylab-worker version: unexpected arguments"},
		{[]string{"whoami", "--bogus"}, exitUsage, "", "flag provided but not defined: -bogus"},
		{[]string{"register", "--server-id", serverID}, exitUsage, "", "--master-url and --server-id are required"},
		// The join token is never a flag.
		{[]string{"register", "--master-url", "https://m", "--server-id", serverID, "--join-token", joinToken}, exitUsage, "",
			"flag provided but not defined: -join-token"},
		{[]string{"run", "--log-level", "loud"}, exitUsage, "", "mylab-worker run:"},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), tt.args, env{stdout: &stdout, stderr: &stderr, getenv: func(string) string { return "" }})
		if code != tt.wantCode {
			t.Errorf("run(%q) = %d, want %d", tt.args, code, tt.wantCode)
		}
		for _, out := range []struct {
			name, got, want string
		}{
			{"stdout", stdout.String(), tt.wantStdout},
			{"stderr", stderr.String(), tt.wantStderr},
		} {
			if out.want == "" && out.got != "" || !strings.Contains(out.got, out.want) {
				t.Errorf("run(%q) %s = %q, want %q", tt.args, out.name, out.got, out.want)
			}
		}
	}
}

// register sends the host's facts with the join token as the bearer token,
// and writes state.json, 0600; the token is in no log line, nor in the
// output.
func TestRegister(t *testing.T) {
	w := newWorld(t)
	m := newMaster(t, registered)
	if code := w.register(m); code != exitOK {
		t.Fatalf("register = %d; stderr:\n%s", code, w.stderr.String())
	}
	reqs := m.requests()
	if len(reqs) != 1 || reqs[0].method != http.MethodPost || reqs[0].path != "/api/v1/worker/register" ||
		reqs[0].auth != "Bearer "+joinToken {
		t.Fatalf("the master got %+v", reqs)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(reqs[0].body), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		// The OS and the architecture that the worker was built for.
		"server_id": serverID, "hostname": "vm-1", "os": runtime.GOOS, "arch": runtime.GOARCH, "worker_version": "0.0.0-dev",
		// In the order of their files' names; no engine ID, without Docker.
		"host_keys": []any{hostKey2, hostKey1},
	}
	if g, _ := json.Marshal(body); string(g) != mustJSON(t, want) {
		t.Errorf("the body is %s, want %s", g, mustJSON(t, want))
	}
	if strings.Contains(reqs[0].body, joinToken) {
		t.Error("the body holds the join token")
	}

	fi, err := os.Stat(state.Path(w.stateDir))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state.json is %v, %v; want mode 0600", fi.Mode(), err)
	}
	b, _ := os.ReadFile(state.Path(w.stateDir))
	var st map[string]any
	_ = json.Unmarshal(b, &st)
	wantState := map[string]any{
		"master_url": m.srv.URL, "allow_insecure": true, "worker_id": workerID, "project_id": projectID,
		"server_id": serverID, "credential": credential, "registered_at": "2026-12-08T10:00:00Z",
	}
	if mustJSON(t, st) != mustJSON(t, wantState) {
		t.Errorf("state.json is %s, want %s", b, mustJSON(t, wantState))
	}
	if entries, _ := os.ReadDir(w.stateDir); len(entries) != 1 {
		t.Errorf("the state directory holds %d files, want state.json alone", len(entries))
	}
	for _, out := range []string{w.stdout.String(), w.stderr.String()} {
		if strings.Contains(out, joinToken) || strings.Contains(out, credential) {
			t.Errorf("the output holds a token:\n%s", out)
		}
	}
	if !strings.Contains(w.stdout.String(), `"worker_id":"`+workerID+`"`) {
		t.Errorf("stdout is %q", w.stdout.String())
	}

	// A registered worker registers again only with --force.
	w.env.stdin = strings.NewReader(joinToken)
	if code := w.register(m); code != exitUsage || len(m.requests()) != 1 {
		t.Errorf("register again = %d, and sent %d requests; want 2 and none", code, len(m.requests())-1)
	}
	w.env.stdin = strings.NewReader(joinToken + "\r\n")
	if code := w.register(m, "--force"); code != exitOK || len(m.requests()) != 2 {
		t.Errorf("register --force = %d; stderr:\n%s", code, w.stderr.String())
	}
}

// Each failure gives its exit code, and those refused before the master is
// asked send nothing.
func TestExitCodes(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tls := httptest.NewUnstartedServer(http.NotFoundHandler())
	tls.Config.ErrorLog = log.New(io.Discard, "", 0)
	tls.StartTLS()
	defer tls.Close()

	tests := []struct {
		name string
		// args, after the command and --state-dir; {master} stands for
		// the fake master's URL.
		args   []string
		answer answer
		// setup changes the world first.
		setup func(w *world, m *master)
		want  int
		// sends is whether the master gets a request.
		sends bool
	}{
		// register
		{name: "register", want: exitOK, sends: true, answer: registered},
		{name: "join token invalid", answer: problem(401, "join_token_invalid"), want: exitRefused, sends: true},
		{name: "unknown server", answer: problem(422, "unknown_server"), want: exitRefused, sends: true},
		{name: "host key mismatch", answer: problem(422, "host_key_mismatch"), want: exitRefused, sends: true},
		{name: "host in other project", answer: problem(409, "host_in_other_project"), want: exitRefused, sends: true},
		{name: "not a join token", answer: problem(403, "forbidden"), want: exitRefused, sends: true},
		{name: "invalid registration", answer: problem(422, "validation_failed"), want: exitUsage, sends: true},
		{name: "server error", answer: problem(503, "unavailable"), want: exitTransient, sends: true},
		{name: "rate limited", answer: problem(429, "rate_limited"), want: exitTransient, sends: true},
		{name: "network error", args: []string{"--master-url", closed.URL}, want: exitTransient},
		{name: "untrusted certificate", args: []string{"--master-url", tls.URL}, want: exitTransient},
		{name: "http without --allow-insecure", args: []string{"--master-url", "{plain}"}, want: exitUsage},
		{name: "not a URL", args: []string{"--master-url", "mylab.example.com"}, want: exitUsage},
		{name: "no join token", want: exitUsage, setup: func(w *world, _ *master) { w.env.stdin = strings.NewReader("") }},
		{name: "join token in the environment only", want: exitUsage, setup: func(w *world, _ *master) {
			w.env.stdin = strings.NewReader("")
			w.env.getenv = func(string) string { return joinToken }
		}},
		{name: "not a join token on stdin", want: exitUsage, setup: func(w *world, _ *master) {
			w.env.stdin = strings.NewReader(credential + "\n")
		}},
		{name: "join token too long", want: exitUsage, setup: func(w *world, _ *master) {
			w.env.stdin = strings.NewReader("mlj_" + strings.Repeat("a", 253) + "\n")
		}},
		{name: "state directory 0755", want: exitUsage, setup: func(w *world, _ *master) {
			_ = os.Chmod(w.stateDir, 0o755) //nolint:gosec // G302: the test needs a lax directory.
		}},
		{name: "no state directory", want: exitUsage, setup: func(w *world, _ *master) { w.stateDir += "/missing" }},
		{name: "registered", want: exitUsage, setup: func(w *world, m *master) { w.writeState(m, workerID) }},
		{name: "no host key", want: exitUsage, setup: func(w *world, _ *master) { w.env.host.SSHDir = w.t.TempDir() }},

		// whoami
		{name: "whoami", args: []string{}, answer: identity, want: exitOK, sends: true,
			setup: func(w *world, m *master) { w.writeState(m, workerID) }},
		{name: "whoami revoked", args: []string{}, answer: problem(401, "worker_revoked"), want: exitRevoked, sends: true,
			setup: func(w *world, m *master) { w.writeState(m, workerID) }},
		{name: "whoami unknown", args: []string{}, answer: problem(401, "unauthorized"), want: exitRevoked, sends: true,
			setup: func(w *world, m *master) { w.writeState(m, workerID) }},
		{name: "whoami server error", args: []string{}, answer: problem(500, "internal"), want: exitTransient, sends: true,
			setup: func(w *world, m *master) { w.writeState(m, workerID) }},
		{name: "whoami without state", args: []string{}, want: exitUsage},
		{name: "whoami with a state of mode 0644", args: []string{}, want: exitUsage, setup: func(w *world, m *master) {
			w.writeState(m, workerID)
			_ = os.Chmod(state.Path(w.stateDir), 0o644) //nolint:gosec // G302: the test needs a world-readable file.
		}},
		{name: "whoami network error", args: []string{}, want: exitTransient, setup: func(w *world, m *master) {
			w.writeState(m, workerID)
			m.srv.Close()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			a := tt.answer
			if a.status == 0 {
				a = problem(500, "unexpected")
			}
			m := newMaster(t, a)
			if tt.setup != nil {
				tt.setup(w, m)
			}
			cmd := "register"
			args := []string{"--master-url", m.srv.URL, "--server-id", serverID, "--allow-insecure"}
			if tt.args != nil {
				args = tt.args
				if len(args) == 0 {
					cmd = "whoami"
				} else {
					args = append(args, "--server-id", serverID)
					if args[1] == "{plain}" {
						args[1] = m.srv.URL
					} else {
						args = append(args, "--allow-insecure")
					}
				}
			}
			code := w.run(append([]string{cmd}, args...)...)
			if code != tt.want {
				t.Errorf("%s = %d, want %d; stderr:\n%s", cmd, code, tt.want, w.stderr.String())
			}
			if sent := len(m.requests()) > 0; sent != tt.sends {
				t.Errorf("the master got a request: %v, want %v", sent, tt.sends)
			}
			for _, out := range []string{w.stdout.String(), w.stderr.String()} {
				if strings.Contains(out, joinToken) || strings.Contains(out, credential) {
					t.Errorf("the output holds a token:\n%s", out)
				}
			}
			if tt.name == "whoami with a state of mode 0644" && !strings.Contains(w.stderr.String(), state.Path(w.stateDir)) {
				t.Errorf("the error doesn't name the file:\n%s", w.stderr.String())
			}
		})
	}
}

// run exits 3 once the master revokes the worker, and renames the state,
// unless it holds another worker by then; it retries what may pass, and
// stops when its context ends.
func TestRun(t *testing.T) {
	t.Run("revoked", func(t *testing.T) {
		w := newWorld(t)
		// A 5xx, an unknown credential and a response that isn't an
		// upgrade are retried; worker_revoked isn't.
		m := newMaster(t, problem(503, "unavailable"), problem(401, "unauthorized"), identity, problem(401, "worker_revoked"))
		w.writeState(m, workerID)
		if code := w.run("run"); code != exitRevoked {
			t.Fatalf("run = %d, want 3; stderr:\n%s", code, w.stderr.String())
		}
		reqs := m.requests()
		if len(reqs) != 4 || reqs[0].path != "/api/v1/worker/connect" || reqs[0].auth != "Bearer "+credential {
			t.Errorf("the master got %+v, want 4 connections", reqs)
		}
		if _, err := os.Stat(state.Path(w.stateDir)); !os.IsNotExist(err) {
			t.Errorf("state.json is still there: %v", err)
		}
		if _, err := os.Stat(filepath.Join(w.stateDir, state.RevokedName)); err != nil {
			t.Errorf("no state.json.revoked: %v", err)
		}
		if !strings.Contains(w.stderr.String(), "run worker-install again") {
			t.Errorf("the logs don't say what to do:\n%s", w.stderr.String())
		}
		// And it doesn't start again.
		if code := w.run("run"); code != exitUsage {
			t.Errorf("run after the revocation = %d, want 2", code)
		}
	})
	t.Run("a newer registration", func(t *testing.T) {
		w := newWorld(t)
		m := newMaster(t, problem(401, "worker_revoked"))
		w.writeState(m, workerID)
		const newer = "01a2552b-2ce0-7e7a-80e3-6806af5703a5"
		m.before = func() { w.writeState(m, newer) }
		if code := w.run("run"); code != exitRevoked {
			t.Fatalf("run = %d, want 3", code)
		}
		st, err := state.Load(w.stateDir)
		if err != nil || st.WorkerID != newer {
			t.Errorf("the state is %s, %v; want the newer worker's", st.WorkerID, err)
		}
		if _, err := os.Stat(filepath.Join(w.stateDir, state.RevokedName)); !os.IsNotExist(err) {
			t.Errorf("state.json.revoked exists: %v", err)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		w := newWorld(t)
		m := newMaster(t, identity)
		w.writeState(m, workerID)
		ctx, cancel := context.WithCancel(t.Context())
		m.before = cancel
		start := time.Now()
		code := run(ctx, []string{"run", "--state-dir", w.stateDir}, w.env)
		if code != exitOK || time.Since(start) > 10*time.Second {
			t.Errorf("run = %d after %v, want 0 at once", code, time.Since(start))
		}
		if !strings.Contains(w.stderr.String(), `"msg":"worker stopped"`) {
			t.Errorf("the logs are:\n%s", w.stderr.String())
		}
	})
}

// SIGTERM during a long command cancels the command's context, and run
// exits 0 within 10s.
func TestRunStops(t *testing.T) {
	w := newWorld(t)
	drv := &fakeDriver{entered: make(chan struct{}), cancelled: make(chan struct{})}
	w.env.driver = drv
	welcomed := make(chan *mux.Mux, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		c, err := wsconn.Accept(rw, r, wsconn.Options{})
		if err != nil {
			return
		}
		m := mux.New(c, mux.Options{})
		m.OnEvent(protocol.EventHello, func(ctx context.Context, _ json.RawMessage) {
			_ = m.SendEvent(ctx, protocol.EventWelcome, protocol.Welcome{ProtocolVersion: 1, Limits: protocol.DefaultLimits})
			welcomed <- m
		})
		_ = m.Run(context.Background())
	}))
	defer srv.Close()
	w.writeState(&master{srv: srv}, workerID)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"run", "--state-dir", w.stateDir}, w.env) }()

	m := <-welcomed
	go func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_, _ = m.CallRaw(cctx, protocol.CmdSwarmListNodes, struct{}{})
	}()
	<-drv.entered
	start := time.Now()
	cancel()
	select {
	case code := <-done:
		if code != exitOK || time.Since(start) > 10*time.Second {
			t.Errorf("run = %d after %v, want 0 within 10s", code, time.Since(start))
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run didn't stop")
	}
	select {
	case <-drv.cancelled:
	default:
		t.Error("the long command's context wasn't cancelled")
	}
}

// fakeDriver serves swarm.list_nodes, which waits until it's cancelled,
// and says entered and cancelled when they're set.
type fakeDriver struct {
	entered, cancelled chan struct{}
}

func (d *fakeDriver) Commands() []driver.Command {
	return []driver.Command{{Name: protocol.CmdSwarmListNodes, Unary: func(ctx context.Context, _ mux.Request) (any, error) {
		if d.entered != nil {
			close(d.entered)
		}
		<-ctx.Done()
		if d.cancelled != nil {
			close(d.cancelled)
		}
		return nil, ctx.Err()
	}}}
}

func (d *fakeDriver) Name() string { return "fake" }

func (d *fakeDriver) Active(context.Context) bool { return true }

func (d *fakeDriver) Facts(_ context.Context, f *protocol.Facts) {
	f.Hostname, f.OS, f.Arch = "vm-1", "linux", "arm64"
	f.Docker.State = protocol.DockerReady
	f.Swarm = protocol.SwarmFacts{State: "inactive"}
}

// A worker started by systemd takes its state directory from
// $STATE_DIRECTORY.
func TestStateDirectory(t *testing.T) {
	w := newWorld(t)
	m := newMaster(t, identity)
	w.writeState(m, workerID)
	w.env.getenv = func(k string) string {
		if k == "STATE_DIRECTORY" {
			return w.stateDir + ":/elsewhere"
		}
		return ""
	}
	if code := run(t.Context(), []string{"whoami"}, w.env); code != exitOK {
		t.Fatalf("whoami = %d; stderr:\n%s", code, w.stderr.String())
	}
	if !strings.Contains(w.stdout.String(), `"server_name":"vm-1"`) {
		t.Errorf("stdout is %q", w.stdout.String())
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// run's flags of a connected cluster need --in-cluster, which needs its
// pod's name and namespace, and a pod (K8S-11).
func TestRunInClusterUsage(t *testing.T) {
	w := newWorld(t)
	if code := w.run("run", "--master-url", "https://mylab.example.com"); code != exitUsage ||
		!strings.Contains(w.stderr.String(), "run --in-cluster's") {
		t.Errorf("--master-url without --in-cluster = %d, %s", code, w.stderr.String())
	}
	if code := w.run("run", "--in-cluster"); code != exitUsage || !strings.Contains(w.stderr.String(), "$POD_NAME") {
		t.Errorf("--in-cluster without $POD_NAME = %d, %s", code, w.stderr.String())
	}
	w.env.getenv = func(k string) string {
		return map[string]string{"POD_NAME": "mylab-worker", "POD_NAMESPACE": "mylab-system"}[k]
	}
	if code := w.run("run", "--in-cluster"); code != exitUsage || !strings.Contains(w.stderr.String(), "isn't a StatefulSet's") {
		t.Errorf("--in-cluster in a pod without an ordinal = %d, %s", code, w.stderr.String())
	}
	w.env.getenv = func(k string) string {
		return map[string]string{"POD_NAME": "mylab-worker-0", "POD_NAMESPACE": "mylab-system"}[k]
	}
	if code := w.run("run", "--in-cluster"); code != exitUsage || !strings.Contains(w.stderr.String(), "only in a Kubernetes pod") {
		t.Errorf("--in-cluster outside a pod = %d, %s", code, w.stderr.String())
	}
}
