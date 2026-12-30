package monitoring_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/protocol"
)

// pollingCluster counts the overview's polls, and how many run at once.
type pollingCluster struct {
	*fakeCluster
	polls, running, most atomic.Int32
	// builds counts the overview's builds, each of which reads the
	// workers first, even when its timeout ends it before it asks the
	// cluster.
	builds  atomic.Int32
	delay   time.Duration
	failing atomic.Bool
}

// countingWorkers counts the reads of the workers in builds.
type countingWorkers struct {
	workerStore
	builds *atomic.Int32
}

func (c countingWorkers) ActiveWorkers(ctx context.Context, projectID string) (map[string]string, error) {
	c.builds.Add(1)
	return c.workerStore.ActiveWorkers(ctx, projectID)
}

func (p *pollingCluster) ClusterHealth(ctx context.Context, _ string) (orchestrator.ClusterHealth, error) {
	p.polls.Add(1)
	n := p.running.Add(1)
	defer p.running.Add(-1)
	for {
		m := p.most.Load()
		if n <= m || p.most.CompareAndSwap(m, n) {
			break
		}
	}
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
		}
	}
	if p.failing.Load() {
		return orchestrator.ClusterHealth{}, orchestrator.ErrClusterUnavailable
	}
	return orchestrator.ClusterHealth{Quorum: true}, nil
}

// vitals reports every worker's vitals, connected or not.
type vitals struct{}

func (vitals) Vitals(string) (gateway.Vitals, bool) {
	return gateway.Vitals{ReceivedAt: time.Now(), Report: protocol.TelemetryReport{
		CPU: &protocol.CPU{Cores: 4}, Memory: &protocol.Memory{Total: 8 << 30, Used: 2 << 30},
	}}, true
}

// overviews are the env's pollers on a counting cluster, at a short pace.
func (e *env) overviews(p *pollingCluster) *monitoring.Overviews {
	e.t.Helper()
	s := monitoring.New(monitoring.Deps{
		RBAC: e.w.RBAC, Projects: e.prj, Orchestrators: orchestrator.New(p), Servers: e.servers,
		Workers: countingWorkers{workerStore{e.w}, &p.builds}, Connections: &e.conns, StackNames: e.stacks,
		MaskSets: e.vars, Log: e.log,
	})
	o := s.NewOverviews(vitals{})
	monitoring.SetPace(o, pace, 40*time.Millisecond)
	return o
}

// next waits for the subscription's next overview.
func next(t *testing.T, sub *monitoring.Subscription) monitoring.Overview {
	t.Helper()
	select {
	case ov := <-sub.C:
		return ov
	case <-time.After(5 * time.Second):
		t.Fatal("no overview came")
		return monitoring.Overview{}
	}
}

// pace is the overviews' interval in these tests.
const pace = 50 * time.Millisecond

// Two subscribers of a project share one poll per interval; without
// subscribers, nothing polls.
func TestPollerShared(t *testing.T) {
	e := newEnv(t)
	p := &pollingCluster{fakeCluster: e.cluster}
	o := e.overviews(p)
	start := time.Now()
	a, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	b, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		next(t, a)
		next(t, b)
	}
	// One build per interval, for both: a's 4 came from 4 of them, and at
	// most one ran per interval since the first.
	builds, most := int64(p.builds.Load()), int64(time.Since(start)/pace)+1
	if builds < 4 || builds > most {
		t.Errorf("two subscribers' 4 overviews took %d builds, in %d intervals", builds, most)
	}
	a.Close()
	b.Close()
	builds = int64(p.builds.Load())
	time.Sleep(200 * time.Millisecond)
	if after := int64(p.builds.Load()); after > builds+1 {
		t.Errorf("without subscribers, %d more builds ran", after-builds)
	}
	if _, err := o.Subscribe(testworld.As(t.Context(), e.w.User(t)), e.project); err == nil {
		t.Error("a stranger subscribed")
	}
}

// A slow poll makes the poller skip ticks: two never run at once.
func TestPollerSkips(t *testing.T) {
	e := newEnv(t)
	p := &pollingCluster{fakeCluster: e.cluster, delay: 30 * time.Millisecond}
	o := e.overviews(p)
	monitoring.SetPace(o, 10*time.Millisecond, time.Second)
	sub, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	for range 5 {
		next(t, sub)
	}
	if m := p.most.Load(); m != 1 {
		t.Errorf("%d polls ran at once", m)
	}
}

// When the cluster fails, the next overview is unavailable, with null
// cluster sections and the workers' vitals still there; the capacity
// counts only connected workers.
func TestUnavailable(t *testing.T) {
	e := newEnv(t)
	p := &pollingCluster{fakeCluster: e.cluster}
	o := e.overviews(p)
	sub, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ov := next(t, sub)
	if !ov.Cluster.Available || ov.Cluster.Health == nil || ov.Services == nil || ov.Attention == nil {
		t.Errorf("the first overview is %+v", ov)
	}
	// vm-1's worker is connected, vm-2's isn't: 4 cores, 8 GiB.
	if ov.Capacity != (monitoring.Capacity{CPUCores: 4, MemoryTotal: 8 << 30, MemoryUsed: 2 << 30}) || len(ov.Workers) != 2 {
		t.Errorf("the capacity is %+v of %+v", ov.Capacity, ov.Workers)
	}
	p.failing.Store(true)
	for {
		ov = next(t, sub)
		if !ov.Cluster.Available {
			break
		}
	}
	if ov.Cluster.Code != "cluster_unavailable" || ov.Cluster.Health != nil || ov.Services != nil || ov.Stacks != nil ||
		ov.Attention != nil {
		t.Errorf("the unavailable overview is %+v", ov)
	}
	var connected int
	for _, w := range ov.Workers {
		if w.Connected {
			connected++
			if w.Vitals == nil {
				t.Errorf("the connected worker %s has no vitals", w.ID)
			}
		} else if w.Vitals != nil {
			t.Errorf("the disconnected worker %s has vitals", w.ID)
		}
	}
	if connected != 1 || ov.Capacity.CPUCores != 4 {
		t.Errorf("the unavailable overview's workers are %+v, capacity %+v", ov.Workers, ov.Capacity)
	}
}

// The overview's workers are the cluster's servers': a database server's,
// connected or not, is in no cluster, and neither in the workers nor in
// the capacity (RES-09).
func TestDatabaseServerWorker(t *testing.T) {
	e := newEnv(t)
	db, w := e.server(e.keyID, "db-9", "database")
	e.conns = append(e.conns, gateway.Info{WorkerID: w, ServerID: db, ProjectID: e.project})
	sub, err := e.overviews(&pollingCluster{fakeCluster: e.cluster}).Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ov := next(t, sub)
	if len(ov.Workers) != 2 || ov.Capacity.CPUCores != 4 {
		t.Errorf("the overview's workers are %+v, capacity %+v; want vm-1's and vm-2's, 4 cores", ov.Workers, ov.Capacity)
	}
	for _, ow := range ov.Workers {
		if ow.ID == w {
			t.Errorf("the overview has the database server's worker: %+v", ow)
		}
	}
}

// Attention lists the services that are down or degraded, or whose update
// is paused or rolled back; a paused update makes a service degraded.
func TestAttention(t *testing.T) {
	e := newEnv(t)
	p := &pollingCluster{fakeCluster: e.cluster}
	e.cluster.services = []orchestrator.Service{
		{ID: "a", Name: "a", Mode: "replicated", Running: 1, Desired: 1},
		{ID: "b", Name: "b", Mode: "replicated", Running: 0, Desired: 1},
		{ID: "c", Name: "c", Mode: "replicated", Running: 1, Desired: 2},
		{ID: "d", Name: "d", Mode: "replicated", Running: 1, Desired: 1, Update: &orchestrator.UpdateStatus{State: "rollback_completed"}},
		{ID: "e", Name: "e", Mode: "replicated", Running: 1, Desired: 1, Update: &orchestrator.UpdateStatus{State: "completed"}},
		{ID: "f", Name: "f", Mode: "replicated", Running: 1, Desired: 1, Update: &orchestrator.UpdateStatus{State: "paused"}},
	}
	o := e.overviews(p)
	sub, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ov := next(t, sub)
	var names []string
	for _, s := range ov.Attention {
		names = append(names, s.Name)
	}
	// f, whose update is paused, is degraded (#245).
	if ov.AttentionTotal != 4 || !slices.Equal(names, []string{"b", "c", "d", "f"}) ||
		ov.Services[monitoring.HealthOK] != 3 || ov.Services[monitoring.HealthDown] != 1 ||
		ov.Services[monitoring.HealthDegraded] != 2 {
		t.Errorf("the attention is %v of %d, the services %v", names, ov.AttentionTotal, ov.Services)
	}
}

// A project of a type without a cluster (P44) has no overview, and starts
// no poller.
func TestOverviewWithoutCluster(t *testing.T) {
	e := newEnv(t)
	p := &pollingCluster{fakeCluster: e.cluster}
	o := e.overviews(p)
	owner := e.w.User(t)
	for _, ct := range []projects.ClusterType{projects.BareMetal, projects.Database} {
		_, err := o.Subscribe(testworld.As(t.Context(), owner), e.w.ProjectOf(t, owner, string(ct)))
		if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "cluster_type_mismatch" {
			t.Errorf("Subscribe to a %s project = %v, want cluster_type_mismatch", ct, err)
		}
	}
	if n := p.builds.Load(); n != 0 {
		t.Errorf("%d overviews were built", n)
	}
}
