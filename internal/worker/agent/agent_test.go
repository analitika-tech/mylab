package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/platform/wsconn"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/state"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

const credential = "mlw_credentialcredentialcredentialcredentialcredent12" //nolint:gosec // G101: made up, for a fake master.

// session is what the fake master does with a connection: answer with a
// status and a problem's code, or accept it and close it with a code,
// before welcome or after, or serve it.
type session struct {
	status    int
	code      string
	closeCode int
	// afterWelcome closes after welcome, once up has passed.
	afterWelcome bool
	up           time.Duration
	// noWelcome accepts hello and answers nothing.
	noWelcome bool
	// telemetryMS is welcome's interval; 10,000 when 0.
	telemetryMS int64
	// clusterType is welcome's project type.
	clusterType string
}

// master is a fake master, which plays its sessions in order, the last one
// for every later connection, and counts the facts.changed events.
type master struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	sessions []session
	hellos   []protocol.Hello
	facts    []protocol.Facts
	reports  []time.Time
	muxes    chan *mux.Mux
}

func newMaster(t *testing.T, sessions ...session) *master {
	m := &master{t: t, sessions: sessions, muxes: make(chan *mux.Mux, 16)}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *master) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	s := m.sessions[0]
	if len(m.sessions) > 1 {
		m.sessions = m.sessions[1:]
	}
	m.mu.Unlock()
	if r.URL.Path != ConnectPath || r.Header.Get("Authorization") != "Bearer "+credential {
		http.Error(w, "wrong request", http.StatusBadRequest)
		return
	}
	if s.status != 0 {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, `{"status":`+strconv.Itoa(s.status)+`,"code":"`+s.code+`"}`)
		return
	}
	c, err := wsconn.Accept(w, r, wsconn.Options{})
	if err != nil {
		return
	}
	mx := mux.New(c, mux.Options{})
	hello := make(chan protocol.Hello, 1)
	mx.OnEvent(protocol.EventHello, func(_ context.Context, p json.RawMessage) {
		var h protocol.Hello
		_ = json.Unmarshal(p, &h)
		hello <- h
	})
	mx.OnEvent(protocol.EventTelemetryReport, func(context.Context, json.RawMessage) {
		m.mu.Lock()
		m.reports = append(m.reports, time.Now())
		m.mu.Unlock()
	})
	mx.OnEvent(protocol.EventFactsChanged, func(_ context.Context, p json.RawMessage) {
		var f protocol.Facts
		_ = json.Unmarshal(p, &f)
		m.mu.Lock()
		m.facts = append(m.facts, f)
		m.mu.Unlock()
	})
	ran := make(chan struct{})
	go func() {
		_ = mx.Run(context.Background())
		close(ran)
	}()
	select {
	case h := <-hello:
		m.mu.Lock()
		m.hellos = append(m.hellos, h)
		m.mu.Unlock()
	case <-ran:
		return
	}
	switch {
	case s.noWelcome:
	case s.closeCode != 0 && !s.afterWelcome:
		mx.Close(s.closeCode, "closed by the test")
	default:
		_ = mx.SendEvent(context.Background(), protocol.EventWelcome, protocol.Welcome{
			ProtocolVersion: 1, ClusterType: s.clusterType, TelemetryIntervalMS: cmp.Or(s.telemetryMS, 10000), Limits: protocol.DefaultLimits,
		})
		m.muxes <- mx
		if s.closeCode != 0 {
			time.Sleep(s.up)
			mx.Close(s.closeCode, "closed by the test")
		}
	}
	<-ran
}

// fakeDriver serves swarm.list_nodes, and swarm.service_logs, a stream
// that runs until release is closed, while it's active, which it is unless
// inactive is set; it has facts that tests change.
type fakeDriver struct {
	mu       sync.Mutex
	facts    protocol.Facts
	inactive bool
	release  chan struct{}
	// containers adds docker.list_containers.
	containers bool
}

func (d *fakeDriver) Name() string { return "fake" }

func (d *fakeDriver) Active(context.Context) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.inactive
}

func (d *fakeDriver) setActive(active bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inactive = !active
}

func (d *fakeDriver) Commands() []driver.Command {
	cmds := []driver.Command{
		{Name: protocol.CmdSwarmListNodes, Unary: func(context.Context, mux.Request) (any, error) {
			return []string{"node-1"}, nil
		}},
		{Name: protocol.CmdSwarmServiceLogs, Stream: func(ctx context.Context, _ mux.Request, _ *mux.ServerStream) (any, error) {
			select {
			case <-d.release:
			case <-ctx.Done():
			}
			return struct{}{}, nil
		}},
	}
	if d.containers {
		cmds = append(cmds, driver.Command{Name: protocol.CmdDockerListContainers,
			Unary: func(context.Context, mux.Request) (any, error) { return protocol.ContainerList{}, nil }})
	}
	return cmds
}

// Facts fills in the host's name and the swarm, and Docker's state.
func (d *fakeDriver) Facts(_ context.Context, f *protocol.Facts) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f.Hostname, f.Swarm = cmp.Or(d.facts.Hostname, f.Hostname), d.facts.Swarm
	f.Docker.State = protocol.DockerReady
	if d.inactive {
		f.Docker.State = protocol.DockerAbsent
	}
}

func (d *fakeDriver) setState(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.facts.Swarm.State = s
}

// newManager returns a Manager of the master, with short timings, whose
// sleeps are recorded in sleeps; each sleep ends the run after the
// sessions' count, when stopAfter is set.
func newManager(t *testing.T, m *master, d driver.Driver) (*Manager, *[]time.Duration, *sync.Mutex) {
	mgr := New(Config{
		State: state.State{
			MasterURL: m.srv.URL, AllowInsecure: true, WorkerID: "w", ProjectID: "p", ServerID: "s",
			Credential: secret.FromString(credential), RegisteredAt: time.Now(),
		},
		Drivers: []driver.Driver{d}, Log: slog.New(slog.DiscardHandler), Version: "1.4.0",
		Host:           func() protocol.Facts { return protocol.Facts{Hostname: "host", MachineID: "m"} },
		WelcomeTimeout: 300 * time.Millisecond, FactsEvery: 20 * time.Millisecond, DetectEvery: 20 * time.Millisecond,
		InitialBackoff: 10 * time.Millisecond, MaxBackoff: time.Second, StableAfter: 200 * time.Millisecond,
	})
	var (
		mu     sync.Mutex
		sleeps []time.Duration
	)
	mgr.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		return ctx.Err()
	}
	return mgr, &sleeps, &mu
}

// Each way that a session ends leads to its action: the revocation stops
// the run; what only an operator fixes waits the backoff's maximum; the
// rest, the normal backoff.
func TestOutcomes(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	const (
		normal  = 10 * time.Millisecond
		maxWait = time.Second
	)
	for name, tt := range map[string]struct {
		session session
		// url overrides the master's URL.
		url     string
		revoked bool
		wait    time.Duration
	}{
		"HTTP 401 worker_revoked":       {session: session{status: 401, code: "worker_revoked"}, revoked: true},
		"close 4003":                    {session: session{closeCode: protocol.CloseRevoked}, revoked: true},
		"close 4003 after welcome":      {session: session{closeCode: protocol.CloseRevoked, afterWelcome: true}, revoked: true},
		"HTTP 401 unauthorized":         {session: session{status: 401, code: "unauthorized"}, wait: maxWait},
		"close 4001":                    {session: session{closeCode: protocol.CloseUnauthorized}, wait: maxWait},
		"close 4400":                    {session: session{closeCode: protocol.CloseIncompatibleVersion}, wait: maxWait},
		"close 4403":                    {session: session{closeCode: protocol.CloseForeignHost}, wait: maxWait},
		"close 4009":                    {session: session{closeCode: protocol.CloseReplaced, afterWelcome: true}, wait: maxWait},
		"close 1001":                    {session: session{closeCode: protocol.CloseShuttingDown, afterWelcome: true}, wait: normal},
		"HTTP 503":                      {session: session{status: 503, code: "unavailable"}, wait: normal},
		"a network error":               {url: closed.URL, wait: normal},
		"no welcome":                    {session: session{noWelcome: true}, wait: normal},
		"close 4500, an internal error": {session: session{closeCode: protocol.CloseInternalError}, wait: normal},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMaster(t, tt.session)
			mgr, sleeps, mu := newManager(t, m, &fakeDriver{facts: protocol.Facts{Hostname: "h"}})
			if tt.url != "" {
				mgr.cfg.State.MasterURL = tt.url
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := mgr.sleep
			mgr.sleep = func(ctx context.Context, d time.Duration) error {
				_ = stop(ctx, d)
				cancel()
				return context.Canceled
			}
			err := mgr.Run(ctx)
			mu.Lock()
			defer mu.Unlock()
			if tt.revoked {
				if !errors.Is(err, ErrRevoked) || len(*sleeps) != 0 {
					t.Errorf("Run = %v after sleeping %v, want ErrRevoked at once", err, *sleeps)
				}
				return
			}
			if err != nil || len(*sleeps) != 1 || (*sleeps)[0] != tt.wait {
				t.Errorf("Run = %v, and slept %v; want one sleep of %v", err, *sleeps, tt.wait)
			}
		})
	}
}

// A connection that stayed up for StableAfter starts the backoff over.
func TestBackoffReset(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	m := newMaster(t,
		session{status: 503}, session{status: 503}, session{status: 503},
		session{closeCode: protocol.CloseShuttingDown, afterWelcome: true, up: 300 * time.Millisecond})
	mgr, sleeps, mu := newManager(t, m, &fakeDriver{facts: protocol.Facts{Hostname: "h"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	record := mgr.sleep
	mgr.sleep = func(ctx context.Context, d time.Duration) error {
		_ = record(ctx, d)
		mu.Lock()
		n := len(*sleeps)
		mu.Unlock()
		if n == 4 {
			cancel()
		}
		return ctx.Err()
	}
	if err := mgr.Run(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if (*sleeps)[0] != 10*time.Millisecond || (*sleeps)[3] != 10*time.Millisecond {
		t.Errorf("the sleeps are %v: the first and the one after the stable connection must be the minimum", *sleeps)
	}
}

// hello advertises exactly the commands that have handlers, core.* and the
// driver's; each answers, and another command is unsupported. The facts
// are sent again only when they change.
func TestConnection(t *testing.T) {
	m := newMaster(t, session{})
	d := &fakeDriver{facts: protocol.Facts{Hostname: "h", Swarm: protocol.SwarmFacts{State: "inactive"}}}
	mgr, _, _ := newManager(t, m, d)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- mgr.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	mx := <-m.muxes

	m.mu.Lock()
	h := m.hellos[0]
	m.mu.Unlock()
	want := []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs}
	if !slices.Equal(h.Capabilities, want) || !slices.Equal(mgr.Capabilities(), want) || h.WorkerVersion != "1.4.0" ||
		!slices.Equal(h.ProtocolVersions, []int{1}) || h.Facts.Hostname != "h" || h.Facts.MachineID != "m" ||
		h.Facts.Docker.State != protocol.DockerReady {
		t.Errorf("hello = %+v, want the capabilities %v", h, want)
	}
	cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer ccancel()
	for _, cmd := range h.Capabilities {
		if cmd == protocol.CmdSwarmServiceLogs {
			continue
		}
		if _, err := mx.CallRaw(cctx, cmd, struct{}{}); err != nil {
			t.Errorf("%s = %v: an advertised command must have a handler", cmd, err)
		}
	}
	raw, _ := mx.CallRaw(cctx, protocol.CmdCoreGetCapabilities, struct{}{})
	var caps protocol.Capabilities
	if err := json.Unmarshal(raw, &caps); err != nil || !slices.Equal(caps.Capabilities, want) ||
		caps.WorkerVersion != "1.4.0" || caps.Facts.Hostname != "h" {
		t.Errorf("core.get_capabilities = %s, %v", raw, err)
	}
	_, err := mx.CallRaw(cctx, protocol.CmdSwarmListStacks, struct{}{})
	if pe, ok := errors.AsType[*protocol.Error](err); !ok || pe.Code != protocol.CodeUnsupportedCommand {
		t.Errorf("a command without a handler = %v, want unsupported_command", err)
	}

	// Several reads of the same facts send nothing; a change, one event.
	time.Sleep(100 * time.Millisecond)
	d.setState("active")
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		n := len(m.facts)
		m.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.facts) != 1 || m.facts[0].Swarm.State != "active" {
		t.Errorf("the facts.changed events are %+v, want one, active", m.facts)
	}
}

// The worker serves, of what its host has, what its project's type has: a
// bare-metal project's, the docker commands and none of the swarm's, and
// any other's the other way round, whatever its hello advertised.
func TestProjectType(t *testing.T) {
	all := []string{protocol.CmdDockerListContainers, protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs}
	for clusterType, serves := range map[string][]string{
		"":           {protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs},
		"swarm":      {protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs},
		"kubernetes": {protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs},
		"bare-metal": {protocol.CmdDockerListContainers},
		"database":   nil,
	} {
		t.Run(clusterType, func(t *testing.T) {
			m := newMaster(t, session{clusterType: clusterType})
			release := make(chan struct{})
			close(release)
			mgr, _, _ := newManager(t, m, &fakeDriver{containers: true, release: release})
			// Slow to take the setting: the worker must answer no request
			// before it has.
			v := &fakeVitals{watchDelay: 20 * time.Millisecond}
			mgr.cfg.Vitals = v
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- mgr.Run(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run = %v", err)
				}
			}()
			mx := <-m.muxes
			cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer ccancel()
			for _, cmd := range all {
				if cmd == protocol.CmdSwarmServiceLogs {
					continue
				}
				_, err := mx.CallRaw(cctx, cmd, struct{}{})
				pe, _ := errors.AsType[*protocol.Error](err)
				refused := pe != nil && pe.Code == protocol.CodeUnsupportedCommand
				if served := slices.Contains(serves, cmd); served != (err == nil) || served == refused {
					t.Errorf("%s = %v, want it served: %v", cmd, err, served)
				}
			}
			want := append([]string{protocol.CmdCoreGetCapabilities}, serves...)
			if got := mgr.Capabilities(); !slices.Equal(got, want) {
				t.Errorf("Capabilities = %v, want %v", got, want)
			}
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.restarts != (clusterType == "bare-metal") {
				t.Errorf("the vitals watch the restarts: %v", v.restarts)
			}
		})
	}
}

// helloCount returns how many hellos the master got.
func (m *master) helloCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.hellos)
}

// A driver whose runtime isn't there advertises nothing but core.*; once it
// is, the worker closes its connection, normally, and connects again at
// once, without a backoff, with a new hello that advertises its commands.
// It goes the other way too (WRK-08).
func TestCapabilitiesChange(t *testing.T) {
	m := newMaster(t, session{})
	d := &fakeDriver{inactive: true, facts: protocol.Facts{Hostname: "h"}}
	mgr, sleeps, mu := newManager(t, m, d)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- mgr.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	first := <-m.muxes
	m.mu.Lock()
	h := m.hellos[0]
	m.mu.Unlock()
	if !slices.Equal(h.Capabilities, []string{protocol.CmdCoreGetCapabilities}) || h.Facts.Docker.State != protocol.DockerAbsent {
		t.Fatalf("the first hello = %+v, want core.* alone, without Docker", h)
	}
	if !slices.Equal(mgr.Capabilities(), h.Capabilities) {
		t.Errorf("Capabilities = %v, want the hello's", mgr.Capabilities())
	}

	d.setActive(true)
	second := <-m.muxes
	<-first.Done()
	if ce, ok := errors.AsType[*mux.CloseError](first.Err()); !ok || ce.Code != protocol.CloseNormal {
		t.Errorf("the first connection ended with %v, want the worker's close, 1000", first.Err())
	}
	m.mu.Lock()
	h = m.hellos[1]
	m.mu.Unlock()
	want := []string{protocol.CmdCoreGetCapabilities, protocol.CmdSwarmListNodes, protocol.CmdSwarmServiceLogs}
	if !slices.Equal(h.Capabilities, want) || h.Facts.Docker.State != protocol.DockerReady {
		t.Errorf("the second hello = %+v, want %v", h, want)
	}
	cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer ccancel()
	if _, err := second.CallRaw(cctx, protocol.CmdSwarmListNodes, struct{}{}); err != nil {
		t.Errorf("swarm.list_nodes on the new connection = %v", err)
	}

	d.setActive(false)
	<-m.muxes
	<-second.Done()
	m.mu.Lock()
	h = m.hellos[2]
	m.mu.Unlock()
	if !slices.Equal(h.Capabilities, []string{protocol.CmdCoreGetCapabilities}) {
		t.Errorf("the third hello advertises %v, want core.* alone", h.Capabilities)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*sleeps) != 0 {
		t.Errorf("the reconnections slept %v, want none", *sleeps)
	}
}

// A change of capabilities waits for the streams that the worker serves,
// such as a log follow, and reconnects once they've ended; at the latest,
// after StreamsWait.
func TestCapabilitiesChangeWaitsForStreams(t *testing.T) {
	for name, tt := range map[string]struct {
		release bool
		wait    time.Duration
	}{
		"until the stream ends": {release: true, wait: time.Minute},
		"at most StreamsWait":   {wait: 300 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMaster(t, session{})
			d := &fakeDriver{facts: protocol.Facts{Hostname: "h"}, release: make(chan struct{})}
			mgr, _, _ := newManager(t, m, d)
			mgr.cfg.StreamsWait = tt.wait
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- mgr.Run(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run = %v", err)
				}
			}()
			first := <-m.muxes
			sctx, scancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer scancel()
			if _, err := first.OpenRaw(sctx, protocol.CmdSwarmServiceLogs, struct{}{}); err != nil {
				t.Fatal(err)
			}
			// The master can't see the worker's count: the request has
			// time to reach its handler.
			time.Sleep(100 * time.Millisecond)

			start := time.Now()
			d.setActive(false)
			time.Sleep(200 * time.Millisecond)
			if tt.release {
				if n := m.helloCount(); n != 1 {
					t.Fatalf("the worker reconnected while it served a stream: %d hellos", n)
				}
				close(d.release)
			}
			select {
			case <-m.muxes:
			case <-time.After(10 * time.Second):
				t.Fatal("the worker didn't reconnect")
			}
			if !tt.release && time.Since(start) < tt.wait {
				t.Errorf("the worker reconnected after %v, before StreamsWait, %v", time.Since(start), tt.wait)
			}
		})
	}
}

// fakeVitals counts its collections.
type fakeVitals struct {
	mu      sync.Mutex
	primed  int
	reports int
	// restarts says whether the reports name the restarting containers.
	restarts bool
	// watchDelay is how long WatchRestarts takes.
	watchDelay time.Duration
}

func (v *fakeVitals) Prime() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.primed++
}

func (v *fakeVitals) WatchRestarts(on bool) {
	time.Sleep(v.watchDelay)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.restarts = on
}

func (v *fakeVitals) Collect(context.Context) protocol.TelemetryReport {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.reports++
	return protocol.TelemetryReport{CollectedAt: time.Now(), Errors: []protocol.CollectorError{}}
}

// The worker reports its vitals once per welcome's interval, which it
// clamps to its bounds, with a warning.
func TestVitals(t *testing.T) {
	for name, tt := range map[string]struct {
		welcomeMS int64
		every     time.Duration
		warns     bool
	}{
		"welcome's interval": {welcomeMS: 100, every: 100 * time.Millisecond},
		"another interval":   {welcomeMS: 250, every: 250 * time.Millisecond},
		"below the minimum":  {welcomeMS: 10, every: 50 * time.Millisecond, warns: true},
		"none":               {welcomeMS: -1, every: 50 * time.Millisecond, warns: true},
		"above the maximum":  {welcomeMS: 60_000, every: 400 * time.Millisecond, warns: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMaster(t, session{telemetryMS: tt.welcomeMS})
			var logs syncBuffer
			v := &fakeVitals{}
			mgr, _, _ := newManager(t, m, &fakeDriver{facts: protocol.Facts{Hostname: "h"}})
			mgr.cfg.Vitals = v
			mgr.cfg.MinTelemetry, mgr.cfg.MaxTelemetry = 50*time.Millisecond, 400*time.Millisecond
			mgr.log = slog.New(slog.NewJSONHandler(&logs, nil))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- mgr.Run(ctx) }()
			<-m.muxes
			time.Sleep(10*tt.every + tt.every/2)
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			n := len(m.reports)
			m.mu.Unlock()
			if n < 8 || n > 11 {
				t.Errorf("%d reports in 10.5 intervals of %v, want about 10", n, tt.every)
			}
			if mgr.telemetryEvery != tt.every {
				t.Errorf("the interval is %v, want %v", mgr.telemetryEvery, tt.every)
			}
			v.mu.Lock()
			if v.primed != 1 {
				t.Errorf("primed %d times, want once, at the connection", v.primed)
			}
			v.mu.Unlock()
			if warned := strings.Contains(logs.String(), "out of bounds"); warned != tt.warns {
				t.Errorf("warned: %v, want %v", warned, tt.warns)
			}
		})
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

// wsURL maps https to wss and http to ws.
func TestWSURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://mylab.example.com":       "wss://mylab.example.com/api/v1/worker/connect",
		"https://mylab.example.com/base/": "wss://mylab.example.com/base/api/v1/worker/connect",
		"http://master:8080":              "ws://master:8080/api/v1/worker/connect",
	} {
		if got := wsURL(in); got != want {
			t.Errorf("wsURL(%q) = %q, want %q", in, got, want)
		}
	}
}
