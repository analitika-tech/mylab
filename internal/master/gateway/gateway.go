// Package gateway is the master's end of the workers' connections (DESIGN
// §9.1): it accepts a worker's WebSocket, checks its hello, keeps the
// connected workers in an in-memory registry, and reaches them for the
// services through the Dispatcher, over the protocol's multiplexer. It
// never chooses a worker for a command: that's routing, the orchestrator's
// (DEP-05, MON-02).
//
// Nothing about a connection is stored but what the worker says of its host,
// which the workers service keeps: the registry is lost with the master, and
// a worker is connected only while its connection is up.
package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/platform/wsconn"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The gateway's defaults.
const (
	// HelloTimeout is how long a worker has to send hello once connected.
	HelloTimeout = 10 * time.Second
	// TelemetryInterval is how often the workers report their hosts'
	// vitals, which welcome tells them.
	TelemetryInterval = 10 * time.Second
	// MinWorkerVersion is the oldest worker version that the master
	// accepts, as SemVer. It's raised only when a change of the worker
	// breaks its compatibility with the master: the pull request template
	// asks. WRK-05 publishes it in /version.
	//
	// It's the lowest version of a release, X.Y.Z-0, so that the release's
	// pre-releases, such as X.Y.Z-rc.1, which SemVer orders before X.Y.Z,
	// are accepted too, by each other's masters. A worker of the master's
	// own version is accepted even below it (REL-02): until that release,
	// main's builds, such as X.Y.(Z-1)-dev.7, are older than it.
	MinWorkerVersion = "0.1.0-0"
	// eventTimeout bounds the writes of a disconnection's event, which
	// may run while the master shuts down.
	eventTimeout = 5 * time.Second
)

// Options configure a Gateway. Its zero value has the defaults.
type Options struct {
	// Development accepts the development builds of the worker, whose
	// version is buildinfo.DevVersion, or isn't SemVer, such as a bare
	// commit hash.
	Development bool
	// MinWorkerVersion overrides MinWorkerVersion, for tests.
	MinWorkerVersion string
	// HelloTimeout overrides HelloTimeout, for tests.
	HelloTimeout time.Duration
	// MasterVersion is the master's version, which welcome tells the
	// workers, and whose workers are accepted whatever the minimum;
	// buildinfo's when empty.
	MasterVersion string
	// TelemetryInterval overrides TelemetryInterval, for tests.
	TelemetryInterval time.Duration
	// WS configures the WebSocket connections.
	WS wsconn.Options
	// ProjectType returns the type of the project with the ID, such as
	// bare-metal, which decides the commands that its workers serve
	// (protocol.ServesProject), and which welcome tells them. Nil says
	// none: the workers then serve no docker.* command.
	ProjectType func(ctx context.Context, projectID string) (string, error)
}

// Publisher publishes the changes of the workers' connections, as
// worker.updated events: Updated runs in the write transaction that ctx is
// in, and publishes once it commits.
type Publisher interface {
	Updated(ctx context.Context, w workers.Worker, p Presence) error
}

// Presence is a worker's connection, as the API shows it.
type Presence struct {
	Connected bool
	// Since is when the connection started; zero while not connected.
	Since time.Time
	// Facts are the latest facts of the worker's host, nil while not
	// connected: they're never served from storage.
	Facts *protocol.Facts
	// Capabilities are the commands that the connection advertises, of
	// those that the project's type has, nil while not connected (WRK-08).
	Capabilities []string
}

// Info is a connected worker.
type Info struct {
	WorkerID, ServerID, ProjectID string
	// Facts are the latest facts of the host, from hello and
	// facts.changed.
	Facts protocol.Facts
	// WorkerVersion is the worker's version, from hello.
	WorkerVersion string
	// Capabilities are the commands that the worker serves: those that its
	// hello advertised and the project's type has.
	Capabilities []string
	ConnectedAt  time.Time
}

// Vitals are a worker's latest telemetry.report, which the gateway keeps
// in memory only, while the worker is connected (P18).
type Vitals struct {
	Report     protocol.TelemetryReport
	ReceivedAt time.Time
}

// dropWarnEvery limits the warnings about the reports that a connection's
// worker sends and the gateway drops.
const dropWarnEvery = time.Minute

// conn is a worker's connection.
type conn struct {
	// info, vitals and dropWarned change only under the gateway's lock.
	info       Info
	vitals     *Vitals
	dropWarned time.Time
	caps       map[string]bool
	m          *mux.Mux
	remote     string
	// welcomed is closed once the handshake has ended: it has sent
	// welcome, or it refused the connection, which it removed first. The
	// connection is registered before, so that it can be replaced or
	// revoked, but nothing goes to the worker before welcome (§9.2): Mux
	// waits for it.
	welcomed chan struct{}
}

// Gateway accepts the workers' connections and reaches them. It's a
// lifecycle component, whose Stop closes the connections. It's safe for
// concurrent use.
type Gateway struct {
	workers *workers.Service
	pub     Publisher
	log     *slog.Logger
	opts    Options
	now     func() time.Time

	mu       sync.Mutex
	conns    map[string]*conn
	stopping bool
	// serving counts the connections being served, which Stop waits for.
	serving sync.WaitGroup
	// observers get each report that the gateway keeps (ALR-01).
	observers []func(Info, Vitals)
	// beforeWelcome, a test's, runs in each handshake once the connection
	// is registered, before welcome is sent.
	beforeWelcome func()
}

// ObserveVitals adds f to the functions that get each report of a worker's
// vitals that the gateway keeps, with the worker's connection, as the alerts
// check them (ALR-01). f runs on the connection's goroutine, so it must
// return at once: it hands the report on, and never waits. Observers are
// added before the gateway serves.
func (g *Gateway) ObserveVitals(f func(Info, Vitals)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.observers = append(g.observers, f)
}

// New returns a Gateway of the workers that ws stores, which publishes
// their connections' changes with pub. It closes a worker's connection
// once ws revokes it; the caller adds CloseProject to the project deletion
// hooks.
func New(ws *workers.Service, pub Publisher, log *slog.Logger, opts Options) *Gateway {
	opts.MinWorkerVersion = cmp.Or(opts.MinWorkerVersion, MinWorkerVersion)
	opts.HelloTimeout = cmp.Or(opts.HelloTimeout, HelloTimeout)
	opts.MasterVersion = cmp.Or(opts.MasterVersion, buildinfo.Get().Version)
	opts.TelemetryInterval = cmp.Or(opts.TelemetryInterval, TelemetryInterval)
	g := &Gateway{workers: ws, pub: pub, log: log, opts: opts, now: time.Now, conns: map[string]*conn{}}
	ws.AddRevocationHook(g.revoked)
	return g
}

// Start starts nothing: the HTTP server serves the connections.
func (g *Gateway) Start(context.Context) error { return nil }

// Stop closes every connection with 1001, and waits until they've ended,
// or ctx is done. The gateway accepts no connection after it.
func (g *Gateway) Stop(ctx context.Context) error {
	g.mu.Lock()
	g.stopping = true
	all := g.all()
	g.mu.Unlock()
	for _, c := range all {
		c.m.Close(protocol.CloseShuttingDown, "the master is shutting down")
	}
	done := make(chan struct{})
	go func() {
		g.serving.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("gateway: the connections didn't end in time: %w", context.Cause(ctx))
	}
}

// all returns every connection. The caller holds the lock.
func (g *Gateway) all() []*conn {
	out := make([]*conn, 0, len(g.conns))
	for _, c := range g.conns {
		out = append(out, c)
	}
	return out
}

// Serve serves the WebSocket of the worker that ctx's request authenticated,
// until it ends: it accepts it, waits for hello, checks it, registers the
// connection and answers welcome. The API checked the request's Origin and
// subprotocol (api.Upgrade).
func (g *Gateway) Serve(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	info := request.FromContext(ctx)
	pr := info.Principal
	if pr.Kind != request.Worker {
		http.Error(w, "not a worker", http.StatusForbidden)
		return
	}
	g.mu.Lock()
	if g.stopping {
		g.mu.Unlock()
		http.Error(w, "the master is shutting down", http.StatusServiceUnavailable)
		return
	}
	g.serving.Add(1)
	g.mu.Unlock()
	defer g.serving.Done()

	ws, err := wsconn.Accept(w, r, g.opts.WS)
	if err != nil {
		g.log.Debug("a worker's WebSocket failed to open", "worker_id", pr.ID, "error", err.Error())
		return
	}
	m := mux.New(ws, mux.Options{Log: g.log.With("worker_id", pr.ID)})
	hello := make(chan json.RawMessage, 1)
	m.OnEvent(protocol.EventHello, func(_ context.Context, p json.RawMessage) {
		select {
		case hello <- p:
		default:
			// A later hello changes nothing: facts.changed does.
		}
	})
	ran := make(chan error, 1)
	go func() { ran <- m.Run(ctx) }()

	log := g.log.With("worker_id", pr.ID, "project_id", pr.ProjectID, "remote_addr", info.ClientIP.String())
	c, code, reason := g.handshake(ctx, pr, m, hello)
	if c == nil {
		if code != 0 {
			m.Close(code, reason)
		}
		err := <-ran
		log.Info("worker refused", "close_code", code, "reason", reason, "error", errString(err))
		return
	}
	c.remote = info.ClientIP.String()
	log.Info("worker connected", "server_id", c.info.ServerID, "worker_version", c.info.WorkerVersion)
	err = <-ran
	code, reason = closeOf(err)
	log.Info("worker disconnected", "close_code", code, "reason", reason)
	g.disconnected(c)
}

// handshake waits for the worker's hello, checks it, stores its facts and
// registers the connection, and answers welcome. It returns the
// connection, or the code and the reason to close it with: none when it
// has ended already.
func (g *Gateway) handshake(ctx context.Context, pr request.Principal, m *mux.Mux, hello <-chan json.RawMessage) (*conn, int, string) {
	t := time.NewTimer(g.opts.HelloTimeout)
	defer t.Stop()
	var raw json.RawMessage
	select {
	case raw = <-hello:
	case <-t.C:
		return nil, protocol.CloseProtocolError, fmt.Sprintf("no hello within %v", g.opts.HelloTimeout)
	case <-m.Done():
		return nil, 0, "the connection ended before hello"
	}
	var h protocol.Hello
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, protocol.CloseProtocolError, "the hello doesn't decode: " + err.Error()
	}
	if !slices.Contains(h.ProtocolVersions, protocol.Version) {
		return nil, protocol.CloseIncompatibleVersion, fmt.Sprintf(
			"the worker doesn't speak protocol version %d, which the master does: re-run worker-install to update it",
			protocol.Version)
	}
	if err := g.checkVersion(h.WorkerVersion); err != nil {
		return nil, protocol.CloseIncompatibleVersion, err.Error() + ": re-run worker-install to update it"
	}

	clusterType := ""
	if g.opts.ProjectType != nil {
		var err error
		if clusterType, err = g.opts.ProjectType(ctx, pr.ProjectID); err != nil {
			g.log.Error("can't read a connecting worker's project's type", "worker_id", pr.ID, "error", err.Error())
			return nil, protocol.CloseInternalError, "an internal error occurred"
		}
	}
	// A worker advertises what its host has: what the project's type
	// hasn't, such as a bare-metal project's swarm, no request reaches
	// (Mux), whatever the worker serves.
	h.Capabilities = slices.DeleteFunc(h.Capabilities, func(cmd string) bool { return !protocol.ServesProject(clusterType, cmd) })

	now := g.now()
	c := &conn{
		info: Info{
			WorkerID: pr.ID, ServerID: pr.ServerID, ProjectID: pr.ProjectID, Facts: h.Facts,
			WorkerVersion: h.WorkerVersion, Capabilities: slices.Clone(h.Capabilities), ConnectedAt: now,
		},
		caps:     map[string]bool{},
		m:        m,
		welcomed: make(chan struct{}),
	}
	defer close(c.welcomed)
	for _, cmd := range h.Capabilities {
		c.caps[cmd] = true
	}
	presence := Presence{Connected: true, Since: now, Facts: new(h.Facts), Capabilities: slices.Clone(h.Capabilities)}
	_, err := g.workers.Connected(ctx, pr.ProjectID, pr.ID, factsOf(h.Facts, h.WorkerVersion), true,
		func(ctx context.Context, w workers.Worker) error { return g.pub.Updated(ctx, w, presence) })
	if code, reason := g.closeFor(err); code != 0 {
		return nil, code, reason
	}

	if !g.add(c) {
		return nil, protocol.CloseShuttingDown, "the master is shutting down"
	}
	// A revocation that committed before add found no connection to close:
	// the worker's state, read after add, says.
	if active, err := g.workers.Active(ctx, pr.ProjectID, pr.ID); err != nil || !active {
		g.remove(c)
		if err != nil {
			g.log.Error("can't check a connecting worker", "worker_id", pr.ID, "error", err.Error())
			return nil, protocol.CloseInternalError, "an internal error occurred"
		}
		return nil, protocol.CloseRevoked, "the worker was revoked"
	}
	m.OnEvent(protocol.EventFactsChanged, g.factsChanged(c))
	m.OnEvent(protocol.EventTelemetryReport, g.telemetry(c))
	if g.beforeWelcome != nil {
		g.beforeWelcome()
	}
	err = m.SendEvent(ctx, protocol.EventWelcome, protocol.Welcome{
		ProtocolVersion:     protocol.Version,
		MasterVersion:       g.opts.MasterVersion,
		WorkerID:            pr.ID,
		ServerID:            pr.ServerID,
		ProjectID:           pr.ProjectID,
		ClusterType:         clusterType,
		TelemetryIntervalMS: g.opts.TelemetryInterval.Milliseconds(),
		Limits:              protocol.DefaultLimits,
	})
	if err != nil {
		// The connection ended: Serve sees it.
		g.log.Debug("can't send welcome", "worker_id", pr.ID, "error", err.Error())
	}
	return c, 0, ""
}

// checkVersion returns an error unless the worker's version is at least the
// minimum, or the master's own: the master serves the worker binaries of its
// version, so they always fit it. A development build, whose version isn't
// SemVer or is buildinfo.DevVersion, which names no commit, passes only in
// development mode.
func (g *Gateway) checkVersion(v string) error {
	ok, err := buildinfo.AtLeast(v, g.opts.MinWorkerVersion)
	switch {
	case err != nil || v == buildinfo.DevVersion:
		if g.opts.Development {
			return nil
		}
		return fmt.Errorf("the worker is a development build, %q, which only a master in development mode accepts", v)
	case !ok && v != g.opts.MasterVersion:
		return fmt.Errorf("the worker's version, %s, is older than the oldest that the master accepts, %s",
			v, g.opts.MinWorkerVersion)
	}
	return nil
}

// closeFor returns the code and the reason to close a connection with for
// the workers service's error, or 0 for none.
func (g *Gateway) closeFor(err error) (int, string) {
	switch {
	case err == nil:
		return 0, ""
	case errors.Is(err, workers.ErrWorkerRevoked):
		return protocol.CloseRevoked, "the worker was revoked"
	case errors.Is(err, workers.ErrMachineInUse):
		// At most 123 bytes, a close reason's limit.
		return protocol.CloseForeignHost, "another active worker has the host's machine ID: a host is one worker's, " +
			"and a cloned VM needs a machine ID of its own"
	case errors.Is(err, workers.ErrEngineInUse):
		return protocol.CloseForeignHost, "another active worker has the host's Docker engine, which belongs to one " +
			"worker, of one project: revoke it, or remove the host from its project"
	case errors.Is(err, workers.ErrFactsInvalid):
		return protocol.CloseProtocolError, err.Error()
	default:
		g.log.Error("can't store a worker's facts", "error", err.Error())
		return protocol.CloseInternalError, "an internal error occurred"
	}
}

// factsOf returns the facts that the master stores.
func factsOf(f protocol.Facts, workerVersion string) workers.Facts {
	return workers.Facts{
		Hostname: f.Hostname, OS: f.OS, Arch: f.Arch, WorkerVersion: workerVersion, EngineID: f.EngineID,
		MachineID: f.MachineID,
	}
}

// factsChanged returns the handler of the connection's facts.changed
// events: it stores the facts, as at the handshake, keeps them in the
// registry and publishes the change.
func (g *Gateway) factsChanged(c *conn) func(context.Context, json.RawMessage) {
	return func(ctx context.Context, raw json.RawMessage) {
		var f protocol.Facts
		if err := json.Unmarshal(raw, &f); err != nil {
			c.m.Close(protocol.CloseProtocolError, "the facts don't decode: "+err.Error())
			return
		}
		g.mu.Lock()
		info := c.info
		g.mu.Unlock()
		presence := Presence{Connected: true, Since: info.ConnectedAt, Facts: new(f), Capabilities: slices.Clone(info.Capabilities)}
		_, err := g.workers.Connected(ctx, info.ProjectID, info.WorkerID, factsOf(f, info.WorkerVersion), false,
			func(ctx context.Context, w workers.Worker) error {
				// The registry has the facts before the event says that
				// they changed: a subscriber that looks them up then
				// finds them. A transaction that fails closes the
				// connection below.
				g.mu.Lock()
				c.info.Facts = f
				g.mu.Unlock()
				return g.pub.Updated(ctx, w, presence)
			})
		if code, reason := g.closeFor(err); code != 0 {
			c.m.Close(code, reason)
			return
		}
		g.mu.Lock()
		c.info.Facts = f
		g.mu.Unlock()
	}
}

// telemetry returns the handler of the connection's telemetry.report
// events: it keeps the latest report, which it hands to the observers, and
// drops, with a warning at most
// once a minute, one over 16 KiB, one that comes sooner than half the
// interval after the previous one, and one that doesn't decode. Nothing is
// stored.
func (g *Gateway) telemetry(c *conn) func(context.Context, json.RawMessage) {
	return func(_ context.Context, raw json.RawMessage) {
		now := g.now()
		g.mu.Lock()
		prev := c.vitals
		g.mu.Unlock()
		var r protocol.TelemetryReport
		switch {
		case len(raw) > protocol.MaxTelemetryReportBytes:
			g.dropReport(c, now, fmt.Sprintf("larger than %d KiB", protocol.MaxTelemetryReportBytes>>10), "bytes", len(raw))
			return
		case prev != nil && now.Sub(prev.ReceivedAt) < g.opts.TelemetryInterval/2:
			g.dropReport(c, now, "sooner than half the interval after the previous one",
				"since_previous", now.Sub(prev.ReceivedAt).String(), "interval", g.opts.TelemetryInterval.String())
			return
		case json.Unmarshal(raw, &r) != nil:
			g.dropReport(c, now, "it doesn't decode")
			return
		}
		v := Vitals{Report: r, ReceivedAt: now}
		g.mu.Lock()
		c.vitals = &v
		info, observers := c.info, g.observers
		g.mu.Unlock()
		for _, f := range observers {
			f(info, v)
		}
	}
}

// dropReport warns that the gateway dropped a report of the connection's
// worker, unless it warned within the last minute.
func (g *Gateway) dropReport(c *conn, now time.Time, why string, attrs ...any) {
	g.mu.Lock()
	warn := now.Sub(c.dropWarned) >= dropWarnEvery
	if warn {
		c.dropWarned = now
	}
	g.mu.Unlock()
	if warn {
		g.log.Warn("dropped a worker's vitals: "+why,
			append([]any{"worker_id", c.info.WorkerID, "project_id", c.info.ProjectID}, attrs...)...)
	}
}

// Vitals returns the latest vitals of the connected worker with the ID:
// none while it isn't connected, or hasn't reported yet.
func (g *Gateway) Vitals(workerID string) (Vitals, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.conns[workerID]
	if !ok || c.vitals == nil {
		return Vitals{}, false
	}
	return *c.vitals, true
}

// add registers the connection, and closes the worker's previous one with
// 4009. It returns false once the gateway is stopping.
func (g *Gateway) add(c *conn) bool {
	g.mu.Lock()
	if g.stopping {
		g.mu.Unlock()
		return false
	}
	old := g.conns[c.info.WorkerID]
	g.conns[c.info.WorkerID] = c
	g.mu.Unlock()
	if old != nil {
		old.m.Close(protocol.CloseReplaced, "replaced by a new connection of the worker")
	}
	return true
}

// remove unregisters the connection, unless another replaced it, and
// reports whether it did.
func (g *Gateway) remove(c *conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conns[c.info.WorkerID] != c {
		return false
	}
	delete(g.conns, c.info.WorkerID)
	return true
}

// disconnected unregisters the ended connection, and publishes that the
// worker is no longer connected, unless a new connection replaced it.
func (g *Gateway) disconnected(c *conn) {
	if !g.remove(c) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	err := g.workers.Notify(ctx, c.info.ProjectID, c.info.WorkerID, func(ctx context.Context, w workers.Worker) error {
		return g.pub.Updated(ctx, w, Presence{})
	})
	if err != nil && !errors.Is(err, workers.ErrNotFound) {
		g.log.Error("can't publish a worker's disconnection", "worker_id", c.info.WorkerID, "error", err.Error())
	}
}

// revoked closes the connection of the revoked worker with 4003.
func (g *Gateway) revoked(projectID, workerID string) {
	g.mu.Lock()
	c := g.conns[workerID]
	g.mu.Unlock()
	if c != nil && c.info.ProjectID == projectID {
		c.m.Close(protocol.CloseRevoked, "the worker was revoked")
	}
}

// CloseProject closes every connection of the deleted project with 4003. It's
// a projects.DeletionHook.
func (g *Gateway) CloseProject(_ context.Context, projectID string) {
	g.mu.Lock()
	var closing []*conn
	for _, c := range g.conns {
		if c.info.ProjectID == projectID {
			closing = append(closing, c)
		}
	}
	g.mu.Unlock()
	for _, c := range closing {
		c.m.Close(protocol.CloseRevoked, "the worker's project was deleted")
	}
}

// Lookup returns the connected worker with the ID.
func (g *Gateway) Lookup(workerID string) (Info, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.conns[workerID]
	if !ok {
		return Info{}, false
	}
	return c.info, true
}

// Project returns the project's connected workers, in the order of their
// IDs.
func (g *Gateway) Project(projectID string) []Info {
	return g.ProjectWhere(projectID, func(Info) bool { return true })
}

// ProjectWhere returns the project's connected workers that match, in the
// order of their IDs: such as those whose node's control is available, or
// whose node has an ID.
func (g *Gateway) ProjectWhere(projectID string, match func(Info) bool) []Info {
	g.mu.Lock()
	var out []Info
	for _, c := range g.conns {
		if c.info.ProjectID == projectID {
			out = append(out, c.info)
		}
	}
	g.mu.Unlock()
	out = slices.DeleteFunc(out, func(i Info) bool { return !match(i) })
	slices.SortFunc(out, func(a, b Info) int { return cmp.Compare(a.WorkerID, b.WorkerID) })
	return out
}

// ConnectedVersion returns the version of the active worker of the
// project's server with the ID, while it's connected: "" when the server
// has no active worker, or it isn't connected. Worker-install's
// verification asks it (WRK-06).
func (g *Gateway) ConnectedVersion(ctx context.Context, projectID, serverID string) (string, error) {
	id, ok, err := g.workers.ActiveWorker(ctx, projectID, serverID)
	if err != nil || !ok {
		return "", err
	}
	info, ok := g.Lookup(id)
	if !ok || info.ServerID != serverID {
		return "", nil
	}
	return info.WorkerVersion, nil
}

// ServerConnection returns whether the project's server has an active
// worker, and that worker's connection while it's connected, as
// swarm-cluster's verification waits for it (WRK-08).
func (g *Gateway) ServerConnection(ctx context.Context, projectID, serverID string) (registered bool, info Info, connected bool, err error) {
	id, ok, err := g.workers.ActiveWorker(ctx, projectID, serverID)
	if err != nil || !ok {
		return false, Info{}, false, err
	}
	info, ok = g.Lookup(id)
	if !ok || info.ServerID != serverID {
		return true, Info{}, false, nil
	}
	return true, info, true, nil
}

// Presence returns the worker's connection, as the API shows it.
func (g *Gateway) Presence(workerID string) Presence {
	info, ok := g.Lookup(workerID)
	if !ok {
		return Presence{}
	}
	return Presence{Connected: true, Since: info.ConnectedAt, Facts: new(info.Facts), Capabilities: slices.Clone(info.Capabilities)}
}

// closeOf returns the code and the reason that a connection ended with,
// from Run's error.
func closeOf(err error) (int, string) {
	if ce, ok := errors.AsType[*mux.CloseError](err); ok {
		return ce.Code, ce.Reason
	}
	return 0, errString(err)
}

// errString returns the error's text, or "".
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
