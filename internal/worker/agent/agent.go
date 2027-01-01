// Package agent is the worker's connection manager (DESIGN §9.1): it keeps
// one authenticated WebSocket to the master, says hello and waits for
// welcome, routes the master's requests to the handlers of the core.*
// commands and of the active drivers', reports the host's facts as they
// change, and reconnects, with a backoff that each way of ending sets.
//
// The commands that a connection advertises are fixed for it (WRK-08): the
// manager asks the drivers whether their runtimes are there when it
// connects, and every 30 s, and when the answer changes, it closes the
// connection and connects again with a new hello, once the streams that it
// serves have ended, or 10 minutes have passed.
package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/backoff"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/platform/wsconn"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/hostinfo"
	"github.com/analitika-tech/mylab/internal/worker/state"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// ConnectPath is the path of the master's WebSocket for workers.
const ConnectPath = "/api/v1/worker/connect"

// The defaults of Config's timings.
const (
	DefaultDialTimeout    = 15 * time.Second
	DefaultWelcomeTimeout = 10 * time.Second
	DefaultFactsEvery     = 10 * time.Second
	DefaultStopTimeout    = 10 * time.Second
	DefaultInitialBackoff = time.Second
	DefaultMaxBackoff     = 60 * time.Second
	// DefaultStableAfter is how long a connection must stay up for the
	// backoff to start over.
	DefaultStableAfter = 60 * time.Second
	// DefaultDetectEvery is how often the manager asks the drivers whether
	// their runtimes are there (WRK-08).
	DefaultDetectEvery = 30 * time.Second
	// DefaultStreamsWait is how long a change of capabilities waits for the
	// streams that the worker serves, such as a container session, before
	// it reconnects anyway.
	DefaultStreamsWait = 10 * time.Minute
)

// ErrRevoked is the end of Run when the master revoked the worker: the
// worker stops, and only a new registration starts it again.
var ErrRevoked = errors.New("agent: the master revoked the worker")

// Vitals collect the host's vitals for telemetry.report (package vitals).
type Vitals interface {
	// Prime starts the CPU's and the network's measures over.
	Prime()
	// WatchRestarts says whether the vitals name the containers that keep
	// restarting: a bare-metal project's, which no orchestrator watches.
	WatchRestarts(on bool)
	// Collect returns the vitals.
	Collect(ctx context.Context) protocol.TelemetryReport
}

// Config configures a Manager. The zero timings are the defaults; tests
// shorten them.
type Config struct {
	State state.State
	// Drivers are the worker's drivers, each of a runtime, active or not.
	Drivers []driver.Driver
	// Host returns the host's own facts, which the drivers fill in:
	// HostFacts when nil.
	Host func() protocol.Facts
	// Vitals, when set, are reported at welcome's interval.
	Vitals Vitals
	Log    *slog.Logger
	// Version is the worker's version, buildinfo's when empty.
	Version string
	WS      wsconn.Options

	DialTimeout, WelcomeTimeout, FactsEvery, StopTimeout time.Duration
	InitialBackoff, MaxBackoff, StableAfter              time.Duration
	// DetectEvery is how often the drivers are asked whether their
	// runtimes are there, and StreamsWait how long a change of
	// capabilities waits for the streams that the worker serves.
	DetectEvery, StreamsWait time.Duration
	// MinTelemetry and MaxTelemetry bound welcome's interval:
	// protocol.MinTelemetryInterval and MaxTelemetryInterval by default.
	MinTelemetry, MaxTelemetry time.Duration
}

// HostFacts returns the host's own facts: its name, the OS and the
// architecture that the worker was built for, and the hash of its machine
// ID, which is empty when the host has none (WRK-08).
func HostFacts() protocol.Facts {
	f := protocol.Facts{OS: runtime.GOOS, Arch: runtime.GOARCH}
	f.Hostname, _ = os.Hostname()
	f.MachineID, _ = hostinfo.MachineID(hostinfo.DefaultMachineIDFile)
	return f
}

// Manager keeps the worker's connection to the master.
type Manager struct {
	cfg Config
	log *slog.Logger
	// sleep waits for d, or until ctx ends; tests watch it.
	sleep func(ctx context.Context, d time.Duration) error

	mu sync.Mutex
	// caps are the commands that the worker advertises, of the drivers
	// that were active when it last connected, or when it started.
	caps []string
	// telemetryEvery is the welcome's interval, for the vitals (WRK-04).
	telemetryEvery time.Duration
}

// New returns a Manager of the configuration.
func New(cfg Config) *Manager {
	cfg.Version = cmp.Or(cfg.Version, buildinfo.Get().Version)
	cfg.DialTimeout = cmp.Or(cfg.DialTimeout, DefaultDialTimeout)
	cfg.WelcomeTimeout = cmp.Or(cfg.WelcomeTimeout, DefaultWelcomeTimeout)
	cfg.FactsEvery = cmp.Or(cfg.FactsEvery, DefaultFactsEvery)
	cfg.StopTimeout = cmp.Or(cfg.StopTimeout, DefaultStopTimeout)
	cfg.InitialBackoff = cmp.Or(cfg.InitialBackoff, DefaultInitialBackoff)
	cfg.MaxBackoff = cmp.Or(cfg.MaxBackoff, DefaultMaxBackoff)
	cfg.StableAfter = cmp.Or(cfg.StableAfter, DefaultStableAfter)
	cfg.MinTelemetry = cmp.Or(cfg.MinTelemetry, protocol.MinTelemetryInterval)
	cfg.MaxTelemetry = cmp.Or(cfg.MaxTelemetry, protocol.MaxTelemetryInterval)
	cfg.DetectEvery = cmp.Or(cfg.DetectEvery, DefaultDetectEvery)
	cfg.StreamsWait = cmp.Or(cfg.StreamsWait, DefaultStreamsWait)
	if cfg.Host == nil {
		cfg.Host = HostFacts
	}
	m := &Manager{cfg: cfg, log: cfg.Log, sleep: sleep}
	_, m.caps = commandsOf(m.active(context.Background()))
	return m
}

// active returns the drivers whose runtimes are there now.
func (m *Manager) active(ctx context.Context) []driver.Driver {
	var out []driver.Driver
	for _, d := range m.cfg.Drivers {
		if d.Active(ctx) {
			out = append(out, d)
		}
	}
	return out
}

// names returns the drivers' names.
func names(ds []driver.Driver) []string {
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Name())
	}
	return out
}

// commandsOf returns the commands of the drivers, and the capabilities that
// they make: core.* and theirs, sorted.
func commandsOf(ds []driver.Driver) ([]driver.Command, []string) {
	var cmds []driver.Command
	caps := []string{protocol.GetCapabilities.Name}
	for _, d := range ds {
		for _, c := range d.Commands() {
			cmds = append(cmds, c)
			caps = append(caps, c.Name)
		}
	}
	slices.Sort(caps)
	return cmds, caps
}

// commandsFor returns the commands that a worker of a project of the type
// serves (protocol.ServesProject), and the capabilities that they make.
func commandsFor(clusterType string, cmds []driver.Command) ([]driver.Command, []string) {
	var out []driver.Command
	caps := []string{protocol.GetCapabilities.Name}
	for _, c := range cmds {
		if protocol.ServesProject(clusterType, c.Name) {
			out = append(out, c)
			caps = append(caps, c.Name)
		}
	}
	slices.Sort(caps)
	return out, caps
}

// facts returns the host's facts, read fresh: the host's own, which every
// driver fills in, active or not.
func (m *Manager) facts(ctx context.Context) protocol.Facts {
	f := m.cfg.Host()
	for _, d := range m.cfg.Drivers {
		d.Facts(ctx, &f)
	}
	return f
}

// register registers the handlers of the commands that the connection
// advertises: core.* and the active drivers'.
func (m *Manager) register(mx *mux.Mux, cmds []driver.Command) {
	mux.Handle(mx, protocol.GetCapabilities, m.getCapabilities)
	driver.Register(mx, cmds)
}

// Capabilities returns the commands that the worker serves: exactly those
// that it has handlers for, core.* and the active drivers', as of its
// latest connection, whose welcome says which of them the project's type
// has, or of its start.
func (m *Manager) Capabilities() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.caps)
}

// getCapabilities answers core.get_capabilities, with the facts read
// fresh.
func (m *Manager) getCapabilities(ctx context.Context, _ protocol.GetCapabilitiesRequest) (protocol.Capabilities, error) {
	return protocol.Capabilities{
		WorkerVersion: m.cfg.Version, Capabilities: m.Capabilities(), Facts: m.facts(ctx),
	}, nil
}

// sleep waits for d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// outcome is how a session ended.
type outcome struct {
	// status and code are the HTTP status of a refused upgrade, and its
	// problem's code.
	status int
	code   string
	// closeCode and reason are the close of a connection that the master
	// closed.
	closeCode int
	reason    string
	// err is any other failure, such as a network error.
	err error
	// up is how long the connection stayed up after welcome.
	up time.Duration
	// stopped is a session that ended because Run's context did.
	stopped bool
	// recapable is a session that the manager closed because the drivers
	// that are active changed: it reconnects at once (WRK-08).
	recapable bool
}

// action is what an outcome leads to.
type action int

const (
	// retry is the normal backoff.
	retry action = iota
	// retryAtMax waits the backoff's maximum: something that only an
	// operator fixes.
	retryAtMax
	// revoked stops the worker.
	revoked
)

// decide returns what the outcome leads to, and what to log about it, at
// error level when it takes an operator.
func decide(o outcome) (action, string, slog.Level) {
	switch {
	case o.status == http.StatusUnauthorized && o.code == "worker_revoked", o.closeCode == protocol.CloseRevoked:
		return revoked, "the master revoked the worker: run worker-install again to register it", slog.LevelError
	case o.status == http.StatusUnauthorized, o.closeCode == protocol.CloseUnauthorized:
		return retryAtMax, "the master doesn't know the worker's credential: retrying, in case it was restored " +
			"from an older backup; otherwise run worker-install again", slog.LevelError
	case o.closeCode == protocol.CloseIncompatibleVersion:
		return retryAtMax, "the master refused the worker's version: " + o.reason, slog.LevelError
	case o.closeCode == protocol.CloseForeignHost:
		return retryAtMax, "the master refused the host: " + o.reason, slog.LevelError
	case o.closeCode == protocol.CloseReplaced:
		return retryAtMax, "another process connected with this worker's credential, which replaced this " +
			"connection: run one worker per credential", slog.LevelError
	default:
		return retry, "the connection to the master ended; reconnecting", slog.LevelWarn
	}
}

// Run keeps the connection until ctx ends, which returns nil, or the master
// revokes the worker, which returns ErrRevoked.
func (m *Manager) Run(ctx context.Context) error {
	b := backoff.New(m.cfg.InitialBackoff, m.cfg.MaxBackoff)
	for {
		o := m.session(ctx)
		if o.stopped || ctx.Err() != nil {
			return nil
		}
		if o.recapable {
			m.log.Info("reconnecting to the master with the new capabilities")
			continue
		}
		act, msg, level := decide(o)
		if o.up >= m.cfg.StableAfter {
			b.Reset()
		}
		var wait time.Duration
		switch act {
		case revoked:
			m.log.Error(msg, "close_code", o.closeCode, "status", o.status, "reason", o.reason)
			return ErrRevoked
		case retryAtMax:
			wait = m.cfg.MaxBackoff
		default:
			wait = b.Next()
		}
		attrs := []any{"retry_in", wait.String()}
		if o.status != 0 {
			attrs = append(attrs, "status", o.status, "code", o.code)
		}
		if o.closeCode != 0 {
			attrs = append(attrs, "close_code", o.closeCode, "reason", o.reason)
		}
		if o.err != nil {
			attrs = append(attrs, "error", o.err.Error())
		}
		m.log.Log(ctx, level, msg, attrs...)
		if err := m.sleep(ctx, wait); err != nil {
			return nil
		}
	}
}

// wsURL returns the URL of the master's WebSocket, from its base URL:
// https becomes wss, and http ws, which the state allows only with
// allow_insecure.
func wsURL(masterURL string) string {
	u := strings.TrimSuffix(masterURL, "/") + ConnectPath
	if rest, ok := strings.CutPrefix(u, "https://"); ok {
		return "wss://" + rest
	}
	return "ws://" + strings.TrimPrefix(u, "http://")
}

// session connects once, and serves the connection until it ends.
func (m *Manager) session(ctx context.Context) outcome {
	dctx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	header := http.Header{"Authorization": {"Bearer " + string(m.cfg.State.Credential.Reveal())}}
	conn, resp, err := wsconn.Dial(dctx, wsURL(m.cfg.State.MasterURL), header, m.cfg.WS)
	if err != nil {
		if ctx.Err() != nil {
			return outcome{stopped: true}
		}
		return refused(resp, err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	// The commands that the connection advertises are those of the drivers
	// that are active now, for as long as it lasts.
	active := m.active(ctx)
	cmds, caps := commandsOf(active)
	m.mu.Lock()
	m.caps = caps
	m.mu.Unlock()
	facts := m.facts(ctx)
	welcome, o, ok := m.handshake(ctx, conn, facts, caps)
	if !ok {
		return o
	}
	// Of what the host has, the worker serves what its project's type has:
	// the master drops the others from hello too.
	cmds, caps = commandsFor(welcome.ClusterType, cmds)
	m.mu.Lock()
	m.caps = caps
	m.mu.Unlock()
	every := m.telemetryInterval(welcome.TelemetryIntervalMS)
	m.log.Info("connected to the master", "master_version", welcome.MasterVersion,
		"telemetry_interval", every.String(), "drivers", names(active), "docker", facts.Docker.State)

	// The connection takes the welcome's limits.
	mx := mux.New(conn, mux.Options{Limits: welcome.Limits, Log: m.log})
	m.register(mx, cmds)
	// What the project's type sets is in place before the first request is
	// answered.
	if m.cfg.Vitals != nil {
		m.cfg.Vitals.WatchRestarts(welcome.ClusterType == protocol.ProjectBareMetal)
	}
	since := time.Now()
	runCtx, stopRun := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRun()
	ran := make(chan error, 1)
	go func() { ran <- mx.Run(runCtx) }()
	go m.reportFacts(runCtx, mx, facts)
	var recapable atomic.Bool
	go m.watchDrivers(runCtx, mx, names(active), &recapable)
	if m.cfg.Vitals != nil {
		go m.reportVitals(runCtx, mx, every)
	}

	var runErr error
	select {
	case runErr = <-ran:
	case <-ctx.Done():
		// Stop: the mux closes with 1001, cancels the requests in
		// flight and waits for them, which StopTimeout bounds.
		stopRun()
		select {
		case err := <-ran:
			m.log.Debug("the connection closed", "error", errString(err))
		case <-time.After(m.cfg.StopTimeout):
			m.log.Warn("requests in flight didn't end in time; stopping anyway",
				"stop_timeout", m.cfg.StopTimeout.String())
		}
		return outcome{stopped: true}
	}
	o = outcome{up: time.Since(since), err: runErr, recapable: recapable.Load()}
	if ce, ok := errors.AsType[*mux.CloseError](runErr); ok {
		o.closeCode, o.reason, o.err = ce.Code, ce.Reason, nil
	}
	return o
}

// watchDrivers asks the drivers whether their runtimes are there every
// DetectEvery, while the connection lasts. When the active ones differ
// from was, the connection's, it waits until the connection serves no
// stream, at most StreamsWait, then sets recapable and closes the
// connection, normally, so that the next one advertises the new commands.
func (m *Manager) watchDrivers(ctx context.Context, mx *mux.Mux, was []string, recapable *atomic.Bool) {
	t := time.NewTicker(m.cfg.DetectEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := names(m.active(ctx))
		if slices.Equal(now, was) {
			continue
		}
		m.log.Info("the host's runtimes changed, and with them the worker's capabilities: reconnecting with a new hello",
			"drivers_before", was, "drivers_now", now)
		if !m.waitStreams(ctx, mx) {
			return
		}
		recapable.Store(true)
		mx.Close(protocol.CloseNormal, "the worker's capabilities changed")
		return
	}
}

// waitStreams waits until the connection serves no stream, such as a
// container session or a log follow, or StreamsWait has passed. It returns
// false when ctx ends first.
func (m *Manager) waitStreams(ctx context.Context, mx *mux.Mux) bool {
	poll := min(m.cfg.DetectEvery, time.Second)
	deadline := time.Now().Add(m.cfg.StreamsWait)
	logged := false
	for {
		n := mx.ServedStreams()
		if n == 0 {
			return true
		}
		if time.Now().After(deadline) {
			m.log.Warn("streams that the worker serves are still open: reconnecting anyway, which ends them",
				"streams", n, "waited", m.cfg.StreamsWait.String())
			return true
		}
		if !logged {
			m.log.Info("waiting for the streams that the worker serves to end before it reconnects",
				"streams", n, "at_most", m.cfg.StreamsWait.String())
			logged = true
		}
		if err := sleep(ctx, poll); err != nil {
			return false
		}
	}
}

// refused returns the outcome of a dial that failed, with its HTTP status
// and its problem's code, when the master answered.
func refused(resp *http.Response, err error) outcome {
	o := outcome{err: err}
	if resp == nil {
		return o
	}
	o.status = resp.StatusCode
	if resp.Body != nil {
		var p struct {
			Code string `json:"code"`
		}
		// The WebSocket client keeps the first 1,024 bytes of the body.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		if json.Unmarshal(b, &p) == nil {
			o.code = p.Code
		}
	}
	return o
}

// handshake sends hello on the bare connection, and reads welcome, its
// next frame, within WelcomeTimeout: the connection's multiplexer starts
// with welcome's limits.
func (m *Manager) handshake(ctx context.Context, conn mux.Transport, facts protocol.Facts, caps []string) (protocol.Welcome, outcome, bool) {
	fail := func(o outcome) (protocol.Welcome, outcome, bool) {
		if o.closeCode == 0 {
			_ = conn.Close(protocol.CloseProtocolError, cmp.Or(errString(o.err), "handshake failed"))
		}
		if ctx.Err() != nil {
			o.stopped = true
		}
		return protocol.Welcome{}, o, false
	}
	hello, err := json.Marshal(protocol.Hello{
		WorkerVersion: m.cfg.Version, ProtocolVersions: []int{protocol.Version}, Capabilities: caps, Facts: facts,
	})
	if err != nil {
		return fail(outcome{err: err})
	}
	frame, err := protocol.Encode(protocol.Frame{
		V: protocol.Version, Type: protocol.TypeEvent, ID: protocol.NewID(), Name: protocol.EventHello, Payload: hello,
	})
	if err != nil {
		return fail(outcome{err: err})
	}
	hctx, cancel := context.WithTimeout(ctx, m.cfg.WelcomeTimeout)
	defer cancel()
	if err := conn.WriteFrame(hctx, frame); err != nil {
		return fail(closeOutcome(err))
	}
	// The master sends nothing before welcome.
	b, err := conn.ReadFrame(hctx)
	if err != nil {
		if hctx.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("no welcome within %v", m.cfg.WelcomeTimeout)
		}
		return fail(closeOutcome(err))
	}
	f, err := protocol.Decode(b)
	if err != nil {
		return fail(outcome{err: fmt.Errorf("a frame before welcome: %w", err)})
	}
	if f.Type != protocol.TypeEvent || f.Name != protocol.EventWelcome {
		return fail(outcome{err: fmt.Errorf("a %s frame before welcome", f.Type)})
	}
	var w protocol.Welcome
	if err := json.Unmarshal(f.Payload, &w); err != nil {
		return fail(outcome{err: fmt.Errorf("the welcome doesn't decode: %w", err)})
	}
	return w, outcome{}, true
}

// closeOutcome returns the outcome of a connection's error: its close, when
// the master closed it.
func closeOutcome(err error) outcome {
	if ce, ok := errors.AsType[*mux.CloseError](err); ok {
		return outcome{closeCode: ce.Code, reason: ce.Reason}
	}
	return outcome{err: err}
}

// reportFacts reads the facts every FactsEvery, and sends facts.changed
// when they differ from the last that the master got, which hello carried
// first.
func (m *Manager) reportFacts(ctx context.Context, mx *mux.Mux, last protocol.Facts) {
	t := time.NewTicker(m.cfg.FactsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f := m.facts(ctx)
		if f == last {
			continue
		}
		if err := mx.SendEvent(ctx, protocol.EventFactsChanged, f); err != nil {
			// The connection ended: the session sees it.
			return
		}
		m.log.Info("the host's facts changed", "docker", f.Docker.State, "swarm_state", f.Swarm.State,
			"is_manager", f.Swarm.IsManager, "control_available", f.Swarm.ControlAvailable,
			"kubernetes", f.Kubernetes.State, "kubernetes_node", f.Kubernetes.NodeName)
		last = f
	}
}

// telemetryInterval returns welcome's interval, in milliseconds, clamped
// to the bounds, with a warning when it's out of them: a bad value never
// stops the worker.
func (m *Manager) telemetryInterval(ms int64) time.Duration {
	var d time.Duration
	switch {
	case ms < m.cfg.MinTelemetry.Milliseconds():
		d = m.cfg.MinTelemetry
	case ms > m.cfg.MaxTelemetry.Milliseconds():
		d = m.cfg.MaxTelemetry
	default:
		d = time.Duration(ms) * time.Millisecond
	}
	if d.Milliseconds() != ms {
		m.log.Warn("welcome's telemetry interval is out of bounds: using the nearest bound",
			"telemetry_interval_ms", ms, "interval", d.String(),
			"min", m.cfg.MinTelemetry.String(), "max", m.cfg.MaxTelemetry.String())
	}
	m.mu.Lock()
	m.telemetryEvery = d
	m.mu.Unlock()
	return d
}

// reportVitals sends the host's vitals every interval while the
// connection lasts: never buffered while it's down, and never logged.
func (m *Manager) reportVitals(ctx context.Context, mx *mux.Mux, every time.Duration) {
	m.cfg.Vitals.Prime()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := mx.SendEvent(ctx, protocol.EventTelemetryReport, m.cfg.Vitals.Collect(ctx)); err != nil {
			// The connection ended: the session sees it.
			return
		}
	}
}

// errString returns the error's text, or "".
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
