package gateway_test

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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/gateway/gatewayapi"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/workers"
	"github.com/analitika-tech/myLab/internal/master/workers/workersapi"
	"github.com/analitika-tech/myLab/internal/platform/wsconn"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// helloTimeout is the tests' HelloTimeout.
const helloTimeout = 300 * time.Millisecond

// env is a master's API with a gateway, two projects, A and B, whose owner
// makes the users' requests, and the workers' service.
type env struct {
	t        *testing.T
	w        *testworld.World
	ws       *workers.Service
	gw       *gateway.Gateway
	projects *projects.Service
	broker   *events.Broker
	keys     *sshkeys.Service
	sessions *auth.Service
	log      *syncBuffer
	srv      *httptest.Server
	owner    users.User
	ctx      context.Context
	session  string
	a, b     string
}

func newEnv(t *testing.T, opts gateway.Options) *env {
	t.Helper()
	w := testworld.New(t)
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	ws := workers.New(w.DB, w.RBAC, servers.New(w.DB, w.RBAC, keys, w.Audit), w.Audit, log)
	owner := w.User(t)
	e := &env{
		t: t, w: w, ws: ws, keys: keys, log: logs, owner: owner, ctx: testworld.As(t.Context(), owner),
		projects: projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		broker:   events.New(),
		sessions: auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
			auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour}),
	}
	e.a, e.b = w.Project(t, owner), w.Project(t, owner)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := e.sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		e.session = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	opts.HelloTimeout = helloTimeout
	e.gw = e.newGateway(opts)
	e.projects.AddDeletionHook(e.gw.CloseProject)
	e.srv = httptest.NewServer(e.newAPI(e.gw))
	t.Cleanup(e.srv.Close)
	t.Cleanup(func() { _ = e.gw.Stop(context.Background()) })
	return e
}

// newGateway returns a gateway of the env's workers, as a master's.
func (e *env) newGateway(opts gateway.Options) *gateway.Gateway {
	log := slog.New(slog.NewJSONHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return gateway.New(e.ws, workersapi.NewPublisher(e.broker), log, opts)
}

// newAPI returns the API of the gateway and of the workers.
func (e *env) newAPI(gw *gateway.Gateway) *api.API {
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{
		string(token.Session): e.sessions,
		string(token.Worker):  api.AuthenticatorFunc(e.ws.AuthenticateWorker),
	}}, slog.New(slog.NewJSONHandler(e.log, nil)))
	gatewayapi.RegisterGateway(a, gw)
	workersapi.RegisterWorkers(a, e.ws, gw)
	return a
}

// newWorker stores an active worker of the project, for a new server, with
// the engine ID, if any, and returns its ID and its credential.
func (e *env) newWorker(projectID, engineID string) (id, cred string) {
	e.t.Helper()
	id = ids.New()
	// A UUIDv7's random tail: its head is the time.
	tail := id[len(id)-12:]
	k, err := e.keys.Create(e.ctx, projectID, sshkeys.NewKey{Name: "k" + tail, Generate: true})
	if err != nil {
		e.t.Fatal(err)
	}
	v, hash := token.New(token.Worker)
	err = e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		srv, err := q.CreateServer(ctx, queries.CreateServerParams{
			ID: ids.New(), ProjectID: projectID, Name: "s" + tail, Address: "192.0.2.1", Port: 22, SSHUser: "root",
			SSHKeyID: k.ID, ClusterRole: "worker", HostKeyType: "ssh-ed25519", HostKey: "AAAA" + id,
			HostKeyFingerprint: "SHA256:" + id, CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		})
		if err != nil {
			return err
		}
		params := queries.CreateWorkerParams{
			ID: id, ProjectID: projectID, CredentialHash: hash, ServerID: &srv.ID, Hostname: "old", OS: "linux",
			Arch: "amd64", WorkerVersion: "1.0.0", RegisteredAt: now,
		}
		if engineID != "" {
			params.EngineID = &engineID
		}
		_, err = q.CreateWorker(ctx, params)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id, string(v.Reveal())
}

// hello is a worker's hello, of the version, for the engine.
func hello(version, engineID string) protocol.Hello {
	return protocol.Hello{
		WorkerVersion: version, ProtocolVersions: []int{1},
		Capabilities: []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes},
		Facts: protocol.Facts{
			Hostname: "vm-1", OS: "linux", Arch: "arm64", EngineID: engineID, EngineVersion: "28.0.0",
			Swarm: protocol.SwarmFacts{State: "active", NodeID: "node-1", IsManager: true, ControlAvailable: true},
		},
	}
}

// worker is a fake worker's connection.
type worker struct {
	t       *testing.T
	m       *mux.Mux
	ran     chan error
	welcome chan protocol.Welcome
}

// dial opens a connection with the credential and the header. It returns
// the status of the handshake's response, when it has one.
func (e *env) dial(cred string, header http.Header) (*worker, int, error) {
	if header == nil {
		header = http.Header{}
	}
	header.Set("Authorization", "Bearer "+cred)
	url := "ws" + strings.TrimPrefix(e.srv.URL, "http") + gatewayapi.ConnectPath
	c, resp, err := wsconn.Dial(e.t.Context(), url, header, wsconn.Options{})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	if err != nil {
		return nil, status, err
	}
	w := &worker{t: e.t, m: mux.New(c, mux.Options{}), ran: make(chan error, 1), welcome: make(chan protocol.Welcome, 1)}
	w.m.OnEvent(protocol.EventWelcome, func(_ context.Context, p json.RawMessage) {
		var wel protocol.Welcome
		_ = json.Unmarshal(p, &wel)
		w.welcome <- wel
	})
	go func() { w.ran <- w.m.Run(context.Background()) }()
	e.t.Cleanup(func() { w.m.Close(protocol.CloseNormal, "") })
	return w, status, nil
}

// connect connects with the credential and sends the hello.
func (e *env) connect(cred string, h protocol.Hello) *worker {
	e.t.Helper()
	w, _, err := e.dial(cred, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := w.m.SendEvent(e.t.Context(), protocol.EventHello, h); err != nil {
		e.t.Fatal(err)
	}
	return w
}

// welcomed waits for the welcome.
func (w *worker) welcomed() protocol.Welcome {
	w.t.Helper()
	select {
	case wel := <-w.welcome:
		return wel
	case err := <-w.ran:
		w.t.Fatalf("the connection ended without welcome: %v", err)
	case <-time.After(5 * time.Second):
		w.t.Fatal("no welcome")
	}
	return protocol.Welcome{}
}

// closed waits until the master closes the connection, within the time, and
// returns the code and the reason.
func (w *worker) closed(within time.Duration) (int, string) {
	w.t.Helper()
	select {
	case err := <-w.ran:
		ce, ok := errors.AsType[*mux.CloseError](err)
		if !ok {
			w.t.Fatalf("the connection ended with %v, not a close", err)
		}
		return ce.Code, ce.Reason
	case <-time.After(within):
		w.t.Fatalf("the connection is still open after %v", within)
	}
	return 0, ""
}

// get gets the project's workers as the owner.
func (e *env) get(srv *httptest.Server, projectID string) []workersapi.Worker {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodGet, srv.URL+"/api/v1/projects/"+projectID+"/workers", nil)
	req.Header.Set("Authorization", "Bearer "+e.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page api.Page[workersapi.Worker]
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("GET workers = %d, %v", resp.StatusCode, err)
	}
	return page.Items
}

// A worker that says hello gets welcome; its facts are stored, it's in the
// registry and the API shows it connected, with its facts, until it
// disconnects, and after a restart of the master.
func TestConnect(t *testing.T) {
	e := newEnv(t, gateway.Options{MasterVersion: "9.9.9"})
	id, cred := e.newWorker(e.a, "")
	sub := e.broker.Subscribe(events.Filter{ProjectIDs: []string{e.a}, TypePrefixes: []string{"worker."}}, "")
	defer sub.Close()

	w := e.connect(cred, hello("1.4.0", "ENGINE-A"))
	wel := w.welcomed()
	stored, _ := e.ws.Get(e.ctx, e.a, id)
	want := protocol.Welcome{
		ProtocolVersion: 1, MasterVersion: "9.9.9", WorkerID: id, ServerID: stored.ServerID, ProjectID: e.a,
		TelemetryIntervalMS: 10000, Limits: protocol.DefaultLimits,
	}
	if wel != want {
		t.Errorf("welcome = %+v, want %+v", wel, want)
	}
	if stored.Hostname != "vm-1" || stored.Arch != "arm64" || stored.WorkerVersion != "1.4.0" ||
		stored.EngineID != "ENGINE-A" || stored.LastConnectedAt.IsZero() {
		t.Errorf("the stored worker is %+v", stored)
	}
	info, ok := e.gw.Lookup(id)
	if !ok || info.Facts.Swarm.NodeID != "node-1" || info.ProjectID != e.a {
		t.Errorf("Lookup = %+v, %v", info, ok)
	}
	if got := e.gw.ProjectWhere(e.a, func(i gateway.Info) bool { return i.Facts.Swarm.ControlAvailable }); len(got) != 1 {
		t.Errorf("the project's workers whose control is available are %+v", got)
	}
	if got := e.gw.Project(e.b); len(got) != 0 {
		t.Errorf("B's connected workers are %+v", got)
	}
	ws := e.get(e.srv, e.a)
	if len(ws) != 1 || !ws[0].Connected || ws[0].ConnectedSince == nil || ws[0].Facts == nil ||
		ws[0].Facts.Swarm.NodeID != "node-1" {
		t.Errorf("GET workers while connected = %+v", ws)
	}
	checkEvent(t, sub, id, true)

	// The facts change.
	f := hello("1.4.0", "ENGINE-A").Facts
	f.Hostname, f.Swarm.NodeID = "vm-1b", "node-2"
	if err := w.m.SendEvent(t.Context(), protocol.EventFactsChanged, f); err != nil {
		t.Fatal(err)
	}
	checkEvent(t, sub, id, true)
	if info, _ := e.gw.Lookup(id); info.Facts.Swarm.NodeID != "node-2" {
		t.Errorf("after facts.changed, the registry's facts are %+v", info.Facts)
	}
	if stored, _ := e.ws.Get(e.ctx, e.a, id); stored.Hostname != "vm-1b" {
		t.Errorf("after facts.changed, the stored host name is %s", stored.Hostname)
	}

	// A master that restarted knows of no connection.
	restarted := httptest.NewServer(e.newAPI(e.newGateway(gateway.Options{})))
	defer restarted.Close()
	if ws := e.get(restarted, e.a); ws[0].Connected || ws[0].Facts != nil || ws[0].ConnectedSince != nil {
		t.Errorf("GET workers after a restart = %+v", ws[0])
	}

	w.m.Close(protocol.CloseNormal, "bye")
	checkEvent(t, sub, id, false)
	if _, ok := e.gw.Lookup(id); ok {
		t.Error("the disconnected worker is still in the registry")
	}
	if ws := e.get(e.srv, e.a); ws[0].Connected || ws[0].Facts != nil {
		t.Errorf("GET workers after the disconnection = %+v", ws[0])
	}
	logs := e.log.String()
	for _, msg := range []string{`"msg":"worker connected"`, `"msg":"worker disconnected"`, `"close_code":1000`} {
		if !strings.Contains(logs, msg) {
			t.Errorf("the logs lack %s", msg)
		}
	}
	if strings.Contains(logs, cred) {
		t.Error("the logs hold the credential")
	}
}

// checkEvent waits for the worker's worker.updated event.
func checkEvent(t *testing.T, sub *events.Subscription, id string, connected bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	msg, err := sub.Next(ctx)
	if err != nil {
		t.Fatalf("no event: %v", err)
	}
	var w workersapi.Worker
	_ = json.Unmarshal(msg.Data, &w)
	if msg.Type != "worker.updated" || w.ID != id || w.Connected != connected || (w.Facts != nil) != connected {
		t.Errorf("the event is %s %s, want worker.updated with connected %v", msg.Type, msg.Data, connected)
	}
}

// The handshake's refusals close the connection with their codes.
func TestHandshakeRefusals(t *testing.T) {
	t.Run("no hello", func(t *testing.T) {
		e := newEnv(t, gateway.Options{})
		_, cred := e.newWorker(e.a, "")
		w, _, err := e.dial(cred, nil)
		if err != nil {
			t.Fatal(err)
		}
		if code, _ := w.closed(5 * time.Second); code != protocol.CloseProtocolError {
			t.Errorf("without hello, the code is %d, want 1002", code)
		}
	})
	// A build of main, after the minimum was raised to the next release.
	next := gateway.Options{MasterVersion: "0.1.1-dev.7", MinWorkerVersion: "0.2.0-0"}
	for name, tt := range map[string]struct {
		opts    gateway.Options
		hello   protocol.Hello
		code    int
		welcome bool
	}{
		"protocol version 2":       {hello: protocol.Hello{WorkerVersion: "1.4.0", ProtocolVersions: []int{2}}, code: 4400},
		"older than the minimum":   {opts: gateway.Options{MinWorkerVersion: "2.0.0"}, hello: hello("1.4.0", ""), code: 4400},
		"a development build":      {hello: hello("0.0.0-dev", ""), code: 4400},
		"a commit hash":            {hello: hello("d360cce-dirty", ""), code: 4400},
		"a development build, dev": {opts: gateway.Options{Development: true}, hello: hello("d360cce", ""), welcome: true},
		"the minimum":              {hello: hello(gateway.MinWorkerVersion, ""), welcome: true},
		"the master's version":     {opts: next, hello: hello("0.1.1-dev.7", ""), welcome: true},
		"the build before it":      {opts: next, hello: hello("0.1.1-dev.6", ""), code: 4400},
		"a hash, next release":     {opts: next, hello: hello("815617d", ""), code: 4400},
		"the master's hash": {
			opts: gateway.Options{MasterVersion: "815617d"}, hello: hello("815617d", ""), code: 4400,
		},
		"invalid facts": {hello: protocol.Hello{WorkerVersion: "1.4.0", ProtocolVersions: []int{1}}, code: 1002},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, tt.opts)
			_, cred := e.newWorker(e.a, "")
			w := e.connect(cred, tt.hello)
			if tt.welcome {
				w.welcomed()
				return
			}
			code, reason := w.closed(5 * time.Second)
			if code != tt.code {
				t.Errorf("the code is %d (%s), want %d", code, reason, tt.code)
			}
			if code == 4400 && !strings.Contains(reason, "re-run worker-install") {
				t.Errorf("the reason doesn't say to re-run worker-install: %s", reason)
			}
		})
	}
}

// An engine of another active worker, of any project, closes the
// connection with 4403 and records worker.rejected.
func TestEngineInUse(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	_, _ = e.newWorker(e.b, "ENGINE-X")
	id, cred := e.newWorker(e.a, "")
	w := e.connect(cred, hello("1.4.0", "ENGINE-X"))
	if code, _ := w.closed(5 * time.Second); code != protocol.CloseForeignHost {
		t.Errorf("the code is %d, want 4403", code)
	}
	entries, err := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.a, ActionPrefix: "worker.rejected"}, "", 10)
	if err != nil || len(entries) != 1 || entries[0].TargetID != id || !bytes.Contains(entries[0].Details, []byte("engine_in_use")) {
		t.Errorf("the rejections are %+v, %v", entries, err)
	}
	if stored, _ := e.ws.Get(e.ctx, e.a, id); stored.EngineID != "" || !stored.LastConnectedAt.IsZero() {
		t.Errorf("the refused connection stored %+v", stored)
	}
}

// A machine ID of another active worker, of any project, closes the
// connection with 4403 and records worker.rejected, without Docker: the
// host of a VM cloned from another (WRK-08). The first worker stores its
// machine ID.
func TestMachineInUse(t *testing.T) {
	const machine = "5e8d1b0c4f9a2e7d3c6b1a0f9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d"
	e := newEnv(t, gateway.Options{})
	firstID, firstCred := e.newWorker(e.b, "")
	h := hello("1.4.0", "")
	h.Facts.MachineID, h.Facts.Docker.State, h.Facts.Swarm = machine, protocol.DockerAbsent, protocol.SwarmFacts{}
	first := e.connect(firstCred, h)
	first.welcomed()
	if stored, _ := e.ws.Get(e.ctx, e.b, firstID); stored.MachineID != machine {
		t.Errorf("the first worker stored the machine ID %q, want %q", stored.MachineID, machine)
	}

	id, cred := e.newWorker(e.a, "")
	w := e.connect(cred, h)
	code, reason := w.closed(5 * time.Second)
	if code != protocol.CloseForeignHost || !strings.Contains(reason, "machine ID") {
		t.Errorf("the close is %d (%s), want 4403 about the machine ID", code, reason)
	}
	entries, err := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.a, ActionPrefix: "worker.rejected"}, "", 10)
	if err != nil || len(entries) != 1 || entries[0].TargetID != id || !bytes.Contains(entries[0].Details, []byte("machine_in_use")) {
		t.Errorf("the rejections are %+v, %v", entries, err)
	}
	if stored, _ := e.ws.Get(e.ctx, e.a, id); stored.MachineID != "" || !stored.LastConnectedAt.IsZero() {
		t.Errorf("the refused connection stored %+v", stored)
	}

	// A worker older than WRK-08, without a machine ID, is bound by its
	// engine alone.
	_, _ = e.newWorker(e.b, "ENGINE-Y")
	_, oldCred := e.newWorker(e.a, "")
	old := e.connect(oldCred, hello("1.4.0", "ENGINE-Y"))
	if code, _ := old.closed(5 * time.Second); code != protocol.CloseForeignHost {
		t.Errorf("an older worker on another's engine: the code is %d, want 4403", code)
	}
}

// A second connection of the worker closes the first with 4009, and the
// registry keeps the second.
func TestReplaced(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	id, cred := e.newWorker(e.a, "")
	first := e.connect(cred, hello("1.4.0", ""))
	first.welcomed()
	h := hello("1.4.0", "")
	h.Facts.Hostname = "second"
	second := e.connect(cred, h)
	second.welcomed()
	if code, _ := first.closed(5 * time.Second); code != protocol.CloseReplaced {
		t.Errorf("the first connection closed with %d, want 4009", code)
	}
	// Its end, which the gateway logs once it has cleaned up, doesn't take
	// the second's place in the registry.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(e.log.String(), `"msg":"worker disconnected"`) {
		if time.Now().After(deadline) {
			t.Fatal("the first connection's end isn't logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if info, ok := e.gw.Lookup(id); !ok || info.Facts.Hostname != "second" {
		t.Errorf("the registry has %+v, %v; want the second connection", info, ok)
	}
}

// Revoking a connected worker closes its connection with 4003 within a
// second, and so does deleting its project, for each of its workers.
func TestRevocations(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	id, cred := e.newWorker(e.a, "")
	w := e.connect(cred, hello("1.4.0", ""))
	w.welcomed()
	if err := e.ws.Revoke(e.ctx, e.a, id); err != nil {
		t.Fatal(err)
	}
	if code, _ := w.closed(time.Second); code != protocol.CloseRevoked {
		t.Errorf("the revoked worker's connection closed with %d, want 4003", code)
	}
	// Its credential no longer opens a WebSocket: a 401.
	if _, status, err := e.dial(cred, nil); err == nil || status != http.StatusUnauthorized {
		t.Errorf("the revoked worker's dial = %d, %v; want a 401", status, err)
	}

	_, c1 := e.newWorker(e.b, "")
	_, c2 := e.newWorker(e.b, "")
	w1, w2 := e.connect(c1, hello("1.4.0", "")), e.connect(c2, hello("1.4.0", ""))
	w1.welcomed()
	w2.welcomed()
	p, err := e.projects.Get(e.ctx, e.b)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.projects.Delete(e.ctx, e.b, p.Name); err != nil {
		t.Fatal(err)
	}
	for _, w := range []*worker{w1, w2} {
		if code, _ := w.closed(time.Second); code != protocol.CloseRevoked {
			t.Errorf("a deleted project's worker's connection closed with %d, want 4003", code)
		}
	}
}

// The dispatcher calls a connected worker's commands, fails at once for a
// worker that isn't connected and a command that it doesn't serve, and
// fails a pending call with worker_disconnected when the connection drops.
func TestDispatcher(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	id, cred := e.newWorker(e.a, "")
	w, _, err := e.dial(cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		calls []string
	)
	entered := make(chan struct{})
	w.m.HandleRaw(protocol.CmdCoreGetCapabilities, func(_ context.Context, req mux.Request) (any, error) {
		mu.Lock()
		calls = append(calls, req.Cmd)
		mu.Unlock()
		return map[string]any{"commands": []string{"a"}}, nil
	})
	w.m.HandleRaw(protocol.CmdSwarmListNodes, func(ctx context.Context, _ mux.Request) (any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	w.m.HandleRaw(protocol.CmdSwarmListStacks, func(context.Context, mux.Request) (any, error) {
		mu.Lock()
		calls = append(calls, protocol.CmdSwarmListStacks)
		mu.Unlock()
		return nil, nil
	})
	if err := w.m.SendEvent(t.Context(), protocol.EventHello, hello("1.4.0", "")); err != nil {
		t.Fatal(err)
	}
	w.welcomed()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	caps := protocol.Unary[struct{}, map[string]any]{Name: protocol.CmdCoreGetCapabilities}
	got, err := gateway.Call(ctx, e.gw, id, caps, struct{}{})
	if err != nil || fmt.Sprint(got["commands"]) != "[a]" {
		t.Errorf("a call = %v, %v", got, err)
	}
	stacks := protocol.Unary[struct{}, any]{Name: protocol.CmdSwarmListStacks}
	_, err = gateway.Call(ctx, e.gw, id, stacks, struct{}{})
	checkCode(t, "a command that the worker doesn't serve", err, protocol.CodeUnsupportedCommand)
	start := time.Now()
	_, err = gateway.Call(ctx, e.gw, ids.New(), caps, struct{}{})
	checkCode(t, "a call to a worker that isn't connected", err, protocol.CodeWorkerUnavailable)
	if time.Since(start) > 100*time.Millisecond {
		t.Errorf("worker_unavailable took %v", time.Since(start))
	}

	pending := make(chan error, 1)
	go func() {
		_, err := gateway.Call(ctx, e.gw, id, protocol.Unary[struct{}, any]{Name: protocol.CmdSwarmListNodes}, struct{}{})
		pending <- err
	}()
	<-entered
	w.m.Close(protocol.CloseNormal, "dropping")
	select {
	case err := <-pending:
		checkCode(t, "a pending call when the connection drops", err, protocol.CodeWorkerDisconnected)
	case <-time.After(5 * time.Second):
		t.Fatal("the pending call didn't end")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Errorf("the worker got %q, want the one call that it serves", calls)
	}
}

// A call that the master makes once the connection is registered, while
// the handshake still checks the worker, waits for welcome: the worker
// reads nothing before it (DESIGN §9.2), and would drop the connection.
func TestWelcomeFirst(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	id, cred := e.newWorker(e.a, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	caps := protocol.Unary[struct{}, map[string]any]{Name: protocol.CmdCoreGetCapabilities}
	called := make(chan error, 1)
	gateway.SetBeforeWelcome(e.gw, func() {
		go func() {
			_, err := gateway.Call(ctx, e.gw, id, caps, struct{}{})
			called <- err
		}()
		// Time enough for the call to send its request, if it doesn't wait.
		time.Sleep(200 * time.Millisecond)
	})

	url := "ws" + strings.TrimPrefix(e.srv.URL, "http") + gatewayapi.ConnectPath
	c, resp, err := wsconn.Dial(ctx, url, http.Header{"Authorization": {"Bearer " + cred}}, wsconn.Options{})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(hello("1.4.0", ""))
	if err != nil {
		t.Fatal(err)
	}
	frame, err := protocol.Encode(protocol.Frame{
		V: protocol.Version, Type: protocol.TypeEvent, ID: protocol.NewID(), Name: protocol.EventHello, Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFrame(ctx, frame); err != nil {
		t.Fatal(err)
	}
	read := func() protocol.Frame {
		t.Helper()
		b, err := c.ReadFrame(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f, err := protocol.Decode(b)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if f := read(); f.Type != protocol.TypeEvent || f.Name != protocol.EventWelcome {
		t.Fatalf("the first frame is a %s %s%s, want welcome", f.Type, f.Name, f.Cmd)
	}
	if f := read(); f.Type != protocol.TypeRequest || f.Cmd != protocol.CmdCoreGetCapabilities {
		t.Errorf("the second frame is a %s %s%s, want the call's request", f.Type, f.Name, f.Cmd)
	}
	_ = c.Close(protocol.CloseNormal, "")
	select {
	case err := <-called:
		checkCode(t, "the call, as the connection closes", err, protocol.CodeWorkerDisconnected)
	case <-ctx.Done():
		t.Fatal("the call didn't end")
	}
}

// checkCode fails the test unless err is a protocol error with the code.
func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if pe, ok := errors.AsType[*protocol.Error](err); !ok || pe.Code != code {
		t.Errorf("%s = %v, want %s", what, err, code)
	}
}

// The upgrade refuses an Origin header and a missing subprotocol, and an
// unknown credential gets a 401, not a WebSocket.
func TestUpgradeRefusals(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	_, cred := e.newWorker(e.a, "")
	if _, status, err := e.dial(cred, http.Header{"Origin": {"https://evil.example"}}); err == nil ||
		status != http.StatusForbidden {
		t.Errorf("a dial with an Origin = %d, %v; want a 403", status, err)
	}
	if _, status, err := e.dial("mlw_"+strings.Repeat("a", 52), nil); err == nil || status != http.StatusUnauthorized {
		t.Errorf("a dial with an unknown credential = %d, %v; want a 401", status, err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+gatewayapi.ConnectPath, nil)
	req.Header.Set("Authorization", "Bearer "+cred)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var p struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	if resp.StatusCode != http.StatusBadRequest || p.Code != api.CodeSubprotocolRequired {
		t.Errorf("a request without the subprotocol = %d %s", resp.StatusCode, p.Code)
	}
}

// A worker tries to connect 10 times a minute; the 11th try gets a 429, and
// another worker isn't limited by it.
func TestConnectRateLimit(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	_, cred := e.newWorker(e.a, "")
	_, other := e.newWorker(e.a, "")
	try := func(cred string) int {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+gatewayapi.ConnectPath, nil)
		req.Header.Set("Authorization", "Bearer "+cred)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for i := range 10 {
		if status := try(cred); status != http.StatusBadRequest {
			t.Fatalf("try %d = %d, want the 400 of the missing subprotocol", i+1, status)
		}
	}
	if status := try(cred); status != http.StatusTooManyRequests {
		t.Errorf("the 11th try = %d, want 429", status)
	}
	if status := try(other); status != http.StatusBadRequest {
		t.Errorf("another worker's try = %d, want 400", status)
	}
}

// The observers of the vitals get each report that the gateway keeps, with
// the worker's connection, and none that it drops (ALR-01).
func TestVitalsObservers(t *testing.T) {
	e := newEnv(t, gateway.Options{TelemetryInterval: 200 * time.Millisecond})
	var (
		mu  sync.Mutex
		got []gateway.Vitals
		who []gateway.Info
	)
	e.gw.ObserveVitals(func(i gateway.Info, v gateway.Vitals) {
		mu.Lock()
		defer mu.Unlock()
		got, who = append(got, v), append(who, i)
	})
	id, cred := e.newWorker(e.a, "")
	w := e.connect(cred, hello("1.4.0", ""))
	w.welcomed()
	send := func(cores int) {
		r := protocol.TelemetryReport{CollectedAt: time.Now().UTC(), CPU: &protocol.CPU{Cores: cores, Percent: 95}}
		if err := w.m.SendEvent(t.Context(), protocol.EventTelemetryReport, r); err != nil {
			t.Fatal(err)
		}
	}
	send(1)
	// Too soon: dropped, and not observed.
	send(2)
	time.Sleep(150 * time.Millisecond)
	send(3)
	waitFor(t, "two reports observed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if got[0].Report.CPU.Cores != 1 || got[1].Report.CPU.Cores != 3 || got[1].ReceivedAt.IsZero() {
		t.Errorf("the observed reports are %+v", got)
	}
	if who[0].WorkerID != id || who[0].ProjectID != e.a {
		t.Errorf("the observed worker is %+v, want %s of %s", who[0], id, e.a)
	}
}

// The gateway keeps each worker's latest vitals, in memory only, and the
// API serves them while the worker is connected; it drops a report that's
// too large, or that comes too soon.
func TestVitals(t *testing.T) {
	e := newEnv(t, gateway.Options{TelemetryInterval: 200 * time.Millisecond})
	id, cred := e.newWorker(e.a, "")
	w := e.connect(cred, hello("1.4.0", ""))
	if wel := w.welcomed(); wel.TelemetryIntervalMS != 200 {
		t.Errorf("welcome's interval is %d ms, want 200", wel.TelemetryIntervalMS)
	}
	if status, code := e.vitals(id, nil); status != http.StatusServiceUnavailable || code != "worker_unavailable" {
		t.Errorf("the vitals before a report = %d %s, want 503 worker_unavailable", status, code)
	}
	before := rowCounts(t, e.w.DB.Path())

	report := func(cores int) protocol.TelemetryReport {
		return protocol.TelemetryReport{
			CollectedAt: time.Now().UTC().Truncate(time.Millisecond), UptimeSeconds: new(int64(100)),
			CPU:    &protocol.CPU{Cores: cores, Percent: 50},
			Errors: []protocol.CollectorError{{Collector: "containers", Message: "docker: down"}},
		}
	}
	send := func(v any) {
		if err := w.m.SendEvent(t.Context(), protocol.EventTelemetryReport, v); err != nil {
			t.Fatal(err)
		}
	}
	send(report(1))
	var got workersapi.Vitals
	waitFor(t, "the first report", func() bool {
		status, _ := e.vitals(id, &got)
		return status == http.StatusOK
	})
	if got.CPU == nil || got.CPU.Cores != 1 || got.Memory != nil || len(got.Errors) != 1 || got.ReceivedAt.IsZero() || got.AgeMS < 0 {
		t.Errorf("the vitals are %+v", got)
	}
	// A report of a worker older than WRK-07 has no interfaces: they're
	// null, without an error.
	if got.Interfaces != nil || got.InterfacesOmitted != nil {
		t.Errorf("an older worker's interfaces are %+v, %v", got.Interfaces, got.InterfacesOmitted)
	}
	// Too soon: dropped.
	send(report(2))
	time.Sleep(50 * time.Millisecond)
	if _, _ = e.vitals(id, &got); got.CPU == nil || got.CPU.Cores != 1 {
		t.Errorf("a report that came too soon replaced the first: %+v", got.CPU)
	}
	// Too large: dropped.
	time.Sleep(100 * time.Millisecond)
	big := report(3)
	big.Errors = []protocol.CollectorError{{Collector: "cpu", Message: strings.Repeat("x", protocol.MaxTelemetryReportBytes)}}
	send(big)
	// The interfaces pass through (WRK-07).
	withInterfaces := report(4)
	withInterfaces.Interfaces = []protocol.Interface{{Name: "eth0", MAC: "02:42:0a:d5:00:0b", Kind: protocol.InterfaceHost,
		Up: true, Addresses: []string{"10.213.0.11/24"}, RxBytesPerSec: 1024}}
	withInterfaces.InterfacesOmitted = new(0)
	send(withInterfaces)
	waitFor(t, "the fourth report", func() bool {
		_, _ = e.vitals(id, &got)
		return got.CPU != nil && got.CPU.Cores == 4
	})
	if len(got.Interfaces) != 1 || got.Interfaces[0].Name != "eth0" || got.Interfaces[0].Addresses[0] != "10.213.0.11/24" ||
		got.InterfacesOmitted == nil || *got.InterfacesOmitted != 0 {
		t.Errorf("the interfaces are %+v, %v", got.Interfaces, got.InterfacesOmitted)
	}
	if !strings.Contains(e.log.String(), "dropped a worker's vitals") {
		t.Error("no warning about the dropped reports")
	}
	for range 3 {
		time.Sleep(110 * time.Millisecond)
		send(report(5))
	}
	if after := rowCounts(t, e.w.DB.Path()); !maps.Equal(before, after) {
		t.Errorf("rows changed while reports came: before %v, after %v", before, after)
	}

	w.m.Close(protocol.CloseNormal, "bye")
	waitFor(t, "the vitals to go", func() bool {
		status, code := e.vitals(id, nil)
		return status == http.StatusServiceUnavailable && code == "worker_unavailable"
	})
	if _, ok := e.gw.Vitals(id); ok {
		t.Error("the gateway keeps a disconnected worker's vitals")
	}
}

// vitals gets the worker's vitals as the owner, into v when it's set, and
// returns the status and the problem's code.
func (e *env) vitals(id string, v *workersapi.Vitals) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodGet,
		e.srv.URL+"/api/v1/projects/"+e.a+"/workers/"+id+"/vitals", nil)
	req.Header.Set("Authorization", "Bearer "+e.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(b, &p)
	if v != nil && resp.StatusCode == http.StatusOK {
		*v = workersapi.Vitals{}
		_ = json.Unmarshal(b, v)
	}
	return resp.StatusCode, p.Code
}

// waitFor waits until ok, within 5 seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("no %s within 5s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rowCounts returns the number of rows of each table of the database.
func rowCounts(t *testing.T, path string) map[string]int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tables := tableNames(t, db)
	counts := map[string]int64{}
	for _, name := range tables {
		var n int64
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM "`+name+`"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts[name] = n
	}
	if len(counts) < 10 {
		t.Fatalf("the database has %d tables", len(counts))
	}
	return counts
}

// tableNames returns the names of the database's tables.
func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

// Stop closes the connections with 1001.
func TestStop(t *testing.T) {
	e := newEnv(t, gateway.Options{})
	_, cred := e.newWorker(e.a, "")
	w := e.connect(cred, hello("1.4.0", ""))
	w.welcomed()
	if err := e.gw.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if code, _ := w.closed(time.Second); code != protocol.CloseShuttingDown {
		t.Errorf("the code is %d, want 1001", code)
	}
}

// syncBuffer is a buffer that goroutines write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
