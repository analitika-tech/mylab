package integration_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/gateway/gatewayapi"
	"github.com/analitika-tech/mylab/internal/master/idempotency"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/agent"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/state"
	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
)

// lab is a master, in process, with one project whose worker runs in the
// same process, against a fake Docker engine.
type lab struct {
	t        *testing.T
	w        *testworld.World
	ws       *workers.Service
	sessions *auth.Service
	broker   *events.Broker
	gw       *gateway.Gateway
	srv      *httptest.Server
	addr     string
	session  string
	project  string
	workerID string
	cred     string
	engine   *swarmtest.Engine
	stopped  chan error
	keys     *sshkeys.Service
	owner    users.User
	// register, when set, registers more operations on the master's API,
	// with its gateway.
	register func(l *lab, a *api.API)
	// cli is the worker's docker CLI: a script that prints nothing and
	// fails, unless a test sets another. An empty one is missing, and the
	// host has no Docker then (WRK-08).
	cli string
	// stopWorker stops the worker that startWorker started.
	stopWorker func()
	// deploys are the deployments, when the test serves them, and stackID
	// the stack that they deploy.
	deploys *deployments.Service
	stackID string
	// apiLog is the master's API's log, with its access log.
	apiLog *logBuffer
}

func newLab(t *testing.T) *lab {
	return newLabWith(t, nil)
}

// newLabWith returns a lab whose master's API has the operations that
// register registers too.
func newLabWith(t *testing.T, register func(l *lab, a *api.API)) *lab {
	t.Helper()
	return newLabOf(t, "swarm", register)
}

// newLabOf is newLabWith, whose project is of the type.
func newLabOf(t *testing.T, clusterType string, register func(l *lab, a *api.API)) *lab {
	t.Helper()
	w := testworld.New(t)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	log := slog.New(slog.DiscardHandler)
	l := &lab{
		t: t, w: w, broker: events.New(), engine: swarmtest.Start(t), keys: keys, register: register,
		cli: failingCLI(t), apiLog: &logBuffer{},
		ws: workers.New(w.DB, w.RBAC, servers.New(w.DB, w.RBAC, keys, w.Audit), w.Audit, log),
		sessions: auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
			auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour}),
	}
	owner := w.User(t)
	l.owner = owner
	l.project = w.ProjectOf(t, owner, clusterType)
	k, err := keys.Create(testworld.As(t.Context(), owner), l.project, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	cred, hash := token.New(token.Worker)
	l.cred, l.workerID = string(cred.Reveal()), ids.New()
	err = w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := l.sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		if err != nil {
			return err
		}
		l.session = string(v.Reveal())
		now := store.TimeToDB(time.Now())
		srv, err := q.CreateServer(ctx, queries.CreateServerParams{
			ID: ids.New(), ProjectID: l.project, Name: "vm-1", Address: "192.0.2.1", Port: 22, SSHUser: "root",
			SSHKeyID: k.ID, ClusterRole: "manager", HostKeyType: "ssh-ed25519", HostKey: "AAAA", HostKeyFingerprint: "SHA256:x",
			CreatedAt: now, CreatedBy: owner.ID, UpdatedAt: now, UpdatedBy: owner.ID,
		})
		if err != nil {
			return err
		}
		_, err = q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: l.workerID, ProjectID: l.project, CredentialHash: hash, ServerID: &srv.ID, Hostname: "vm-1",
			OS: "linux", Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: now,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	l.startMaster("127.0.0.1:0")
	return l
}

// failingCLI returns the path of a docker CLI that prints nothing and
// fails: the host has Docker, whose CLI the test doesn't use.
func failingCLI(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // G306: an executable.
		t.Fatal(err)
	}
	return path
}

// startMaster starts the master's gateway and API on the address.
func (l *lab) startMaster(addr string) {
	l.t.Helper()
	log := slog.New(slog.DiscardHandler)
	l.gw = gateway.New(l.ws, workersapi.NewPublisher(l.broker), log, gateway.Options{
		TelemetryInterval: 200 * time.Millisecond,
		ProjectType: func(ctx context.Context, projectID string) (string, error) {
			ct, err := projects.New(l.w.DB, l.w.RBAC, l.w.Keyring, l.w.Audit).ClusterType(ctx, projectID)
			return string(ct), err
		},
	})
	a := api.New(api.Config{Idempotency: idempotency.NewStore(l.w.DB), Authenticators: map[string]api.Authenticator{
		string(token.Session): l.sessions,
		string(token.Worker):  api.AuthenticatorFunc(l.ws.AuthenticateWorker),
	}}, slog.New(slog.NewJSONHandler(l.apiLog, nil)))
	gatewayapi.RegisterGateway(a, l.gw)
	workersapi.RegisterWorkers(a, l.ws, l.gw)
	if l.register != nil {
		l.register(l, a)
	}
	ln, err := (&net.ListenConfig{}).Listen(l.t.Context(), "tcp", addr)
	if err != nil {
		l.t.Fatal(err)
	}
	l.srv = httptest.NewUnstartedServer(a)
	_ = l.srv.Listener.Close()
	l.srv.Listener = ln
	l.srv.Start()
	l.addr = ln.Addr().String()
	gw, srv := l.gw, l.srv
	l.t.Cleanup(func() {
		_ = gw.Stop(context.Background())
		srv.Close()
	})
}

// stopMaster stops the master, as a restart does: its connections close
// with 1001.
func (l *lab) stopMaster() {
	l.t.Helper()
	if err := l.gw.Stop(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	l.srv.Close()
}

// startWorker runs the worker until the test ends.
func (l *lab) startWorker() *agent.Manager {
	l.t.Helper()
	cli := l.cli
	if cli == "" {
		cli = "/nonexistent/docker"
	}
	d, err := swarm.New(swarm.Options{Host: l.engine.Host(), DockerCLI: cli, TempDir: l.t.TempDir()})
	if err != nil {
		l.t.Fatal(err)
	}
	m := agent.New(agent.Config{
		State: state.State{
			MasterURL: "http://" + l.addr, AllowInsecure: true, WorkerID: l.workerID, ProjectID: l.project,
			ServerID: "s", Credential: secret.FromString(l.cred), RegisteredAt: time.Now(),
		},
		Drivers: []driver.Driver{d}, Vitals: vitals.New(vitals.Options{Docker: d}), Log: slog.New(slog.DiscardHandler), Version: "1.4.0",
		FactsEvery: 100 * time.Millisecond, InitialBackoff: 50 * time.Millisecond, MaxBackoff: 500 * time.Millisecond,
		MinTelemetry: 100 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	l.stopped = make(chan error, 1)
	go func() { l.stopped <- m.Run(ctx) }()
	var once sync.Once
	l.stopWorker = func() {
		once.Do(func() {
			cancel()
			if err := <-l.stopped; err != nil {
				l.t.Errorf("the worker's Run = %v", err)
			}
			_ = d.Close()
		})
	}
	l.t.Cleanup(l.stopWorker)
	return m
}

// worker returns the worker, as GET P/workers/{id} shows it.
func (l *lab) worker() workersapi.Worker {
	l.t.Helper()
	req, _ := http.NewRequestWithContext(l.t.Context(), http.MethodGet,
		"http://"+l.addr+"/api/v1/projects/"+l.project+"/workers/"+l.workerID, nil)
	req.Header.Set("Authorization", "Bearer "+l.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var w workersapi.Worker
	if err := json.NewDecoder(resp.Body).Decode(&w); err != nil || resp.StatusCode != http.StatusOK {
		l.t.Fatalf("GET worker = %d, %v", resp.StatusCode, err)
	}
	return w
}

// waitFor waits until the worker, as the API shows it, matches, within
// the time.
func (l *lab) waitFor(within time.Duration, what string, match func(workersapi.Worker) bool) workersapi.Worker {
	l.t.Helper()
	deadline := time.Now().Add(within)
	for {
		w := l.worker()
		if match(w) {
			return w
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("after %v, the worker isn't %s: %+v", within, what, w)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// connected says whether the worker is connected, as its row says too: the
// API reads the rows, then the live connections, so a connection made
// between the two shows a row from before it, for a moment.
func connected(w workersapi.Worker) bool {
	return w.Connected && w.Facts != nil && w.LastConnectedAt != nil
}

// The worker connects, and the API shows its facts; a change of the
// engine's Swarm state sends one facts.changed, which the API shows, and
// core.get_capabilities answers with the registered commands.
func TestWorkerConnects(t *testing.T) {
	l := newLab(t)
	sub := l.broker.Subscribe(events.Filter{ProjectIDs: []string{l.project}, TypePrefixes: []string{"worker."}}, "")
	defer sub.Close()
	m := l.startWorker()

	w := l.waitFor(10*time.Second, "connected", connected)
	if w.Facts.EngineID != "671d8e56-31e9-4896-a728-0d0a04672a55" || w.Facts.Swarm.State != "inactive" ||
		w.Facts.Hostname != "vm-1" || w.Facts.EngineVersion != "29.0.0" || w.EngineID == nil {
		t.Errorf("the connected worker is %+v, facts %+v", w, *w.Facts)
	}
	nextEvent(t, sub) // The connection's.

	l.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "node-1", ClusterID: "c-1", ControlAvailable: true})
	ev := nextEvent(t, sub)
	if ev.Facts == nil || !ev.Facts.Swarm.IsManager || !ev.Facts.Swarm.ControlAvailable || ev.Facts.Swarm.NodeID != "node-1" {
		t.Errorf("the facts.changed's event shows %+v", ev.Facts)
	}
	// Only one: the facts don't change again.
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if msg, err := sub.Next(ctx); err == nil {
		t.Errorf("another event: %s", msg.Data)
	}
	if w := l.worker(); !w.Facts.Swarm.ControlAvailable {
		t.Errorf("GET shows %+v", w.Facts.Swarm)
	}

	cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer ccancel()
	caps, err := gateway.Call(cctx, l.gw, l.workerID, protocol.GetCapabilities, protocol.GetCapabilitiesRequest{})
	if err != nil || !slices.Equal(caps.Capabilities, m.Capabilities()) || caps.WorkerVersion != "1.4.0" ||
		caps.Facts.Swarm.NodeID != "node-1" {
		t.Errorf("core.get_capabilities = %+v, %v; want %v", caps, err, m.Capabilities())
	}
	if info, _ := l.gw.Lookup(l.workerID); !slices.Equal(info.Capabilities, m.Capabilities()) {
		t.Errorf("the gateway has the capabilities %v, want %v", info.Capabilities, m.Capabilities())
	}
}

// nextEvent returns the worker in the next worker.updated event.
func nextEvent(t *testing.T, sub *events.Subscription) workersapi.Worker {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	msg, err := sub.Next(ctx)
	if err != nil {
		t.Fatalf("no event within 10s: %v", err)
	}
	var w workersapi.Worker
	if err := json.Unmarshal(msg.Data, &w); err != nil || msg.Type != "worker.updated" {
		t.Fatalf("the event is %s %s", msg.Type, msg.Data)
	}
	return w
}

// The worker reports its vitals at welcome's interval, and the API serves
// the latest, while it's connected.
func TestVitals(t *testing.T) {
	l := newLab(t)
	l.startWorker()
	l.waitFor(10*time.Second, "connected", connected)
	deadline := time.Now().Add(10 * time.Second)
	var v workersapi.Vitals
	for {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://"+l.addr+"/api/v1/projects/"+l.project+"/workers/"+l.workerID+"/vitals", nil)
		req.Header.Set("Authorization", "Bearer "+l.session)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		status := resp.StatusCode
		err = json.NewDecoder(resp.Body).Decode(&v)
		_ = resp.Body.Close()
		if status == http.StatusOK && err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no vitals within 10s: %d", status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The fake engine's containers; the host's own filesystems.
	if v.Containers == nil || len(v.Filesystems) == 0 || v.CollectedAt.IsZero() || v.ReceivedAt.IsZero() {
		t.Errorf("the vitals are %+v", v)
	}
	// The host's interfaces (WRK-07), or, without /proc/net/dev, as on
	// macOS, the collector's error.
	failed := slices.ContainsFunc(v.Errors, func(e protocol.CollectorError) bool { return e.Collector == "interfaces" })
	if (v.Interfaces == nil || v.InterfacesOmitted == nil) && !failed {
		t.Errorf("the vitals have no interfaces, and no error: %+v", v)
	}
}

// A worker on a host without Docker, installed first (WRK-08), connects
// with core.* alone, says Docker is absent, and reports the host's vitals
// without containers; the API shows its capabilities.
func TestWithoutDocker(t *testing.T) {
	l := newLab(t)
	l.cli = ""
	l.startWorker()
	w := l.waitFor(10*time.Second, "connected", connected)
	if w.Facts.Docker.State != protocol.DockerAbsent || w.Facts.EngineID != "" || w.Facts.Swarm.State != "" {
		t.Errorf("the facts are %+v, want Docker absent", *w.Facts)
	}
	if !slices.Equal(w.Capabilities, []string{protocol.CmdCoreGetCapabilities}) {
		t.Errorf("the capabilities are %v, want core.* alone", w.Capabilities)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var v workersapi.Vitals
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://"+l.addr+"/api/v1/projects/"+l.project+"/workers/"+l.workerID+"/vitals", nil)
		req.Header.Set("Authorization", "Bearer "+l.session)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&v)
			_ = resp.Body.Close()
		}
		if err == nil && resp.StatusCode == http.StatusOK {
			if v.Containers != nil || slices.ContainsFunc(v.Errors, func(e protocol.CollectorError) bool { return e.Collector == "containers" }) {
				t.Errorf("the vitals of a host without Docker have containers, or their error: %+v", v)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no vitals within 10s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// With the engine down, the worker connects anyway, Docker unreachable,
// without a Swarm state or an engine ID.
func TestDockerDown(t *testing.T) {
	l := newLab(t)
	l.engine.SetDown(true)
	l.startWorker()
	w := l.waitFor(10*time.Second, "connected", connected)
	if w.Facts.Docker.State != protocol.DockerUnreachable || w.Facts.Swarm.State != "" || w.Facts.EngineID != "" {
		t.Errorf("the facts are %+v, want Docker unreachable, and no Swarm state or engine ID", *w.Facts)
	}
}

// After the master stops and starts again, the worker reconnects within
// the backoff's maximum, without a restart.
func TestMasterRestart(t *testing.T) {
	l := newLab(t)
	l.startWorker()
	first := l.waitFor(10*time.Second, "connected", connected)
	addr := l.addr
	l.stopMaster()
	time.Sleep(200 * time.Millisecond)
	l.startMaster(addr)
	start := time.Now()
	w := l.waitFor(5*time.Second, "connected again", func(w workersapi.Worker) bool {
		return connected(w) && !w.ConnectedSince.Equal(*first.ConnectedSince)
	})
	if took := time.Since(start); took > time.Second {
		t.Errorf("the worker reconnected after %v, more than the backoff's maximum, 500ms, allows", took)
	}
	if w.Facts.EngineID == "" {
		t.Errorf("the facts after the reconnection are %+v", *w.Facts)
	}
	select {
	case err := <-l.stopped:
		t.Errorf("the worker stopped: %v", err)
	default:
	}
}
