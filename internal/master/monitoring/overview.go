package monitoring

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The overview's pace (MON-03).
const (
	// OverviewEvery is how often a project's poller builds its overview.
	OverviewEvery = 5 * time.Second
	// OverviewPollTimeout is how long a poll may take.
	OverviewPollTimeout = 4 * time.Second
	// AttentionMax is how many services an overview's attention lists.
	AttentionMax = 20
)

// Overview is a project's overview at a time: its cluster, from the
// orchestrator, or unavailable, and its workers, from the gateway; the
// workers alone in a project of a type without a cluster (P44). It's kept
// only until a newer one replaces it.
type Overview struct {
	ObservedAt time.Time
	Interval   time.Duration
	// ClusterType is the project's: a Kubernetes project's overview has
	// Kube, and none of Services, Stacks and Attention (K8S-07), and one of
	// a type without a cluster has none of these, nor Cluster.
	ClusterType projects.ClusterType
	Cluster     OverviewCluster
	Kube        *KubeOverview
	// Services and Stacks count them by health; nil when the cluster is
	// unavailable.
	Services map[Health]int
	Stacks   map[Health]int
	// Attention are up to AttentionMax services that are down or
	// degraded, or whose update is paused or rolled back, of
	// AttentionTotal; nil when the cluster is unavailable.
	Attention      []orchestrator.Service
	AttentionTotal int
	// Workers are the workers of the cluster's servers, whose Capacity it
	// is; or, without a cluster, of every server of the project.
	Workers  []OverviewWorker
	Capacity Capacity
	// DatabaseWorkers are the workers of the database servers beside a
	// cluster, which are in none (RES-09): neither in Workers nor in
	// Capacity. A project without a cluster has none here.
	DatabaseWorkers []OverviewWorker
}

// OverviewCluster is the cluster's part of an overview: its health, or
// why it's unavailable.
type OverviewCluster struct {
	Available bool
	// Code and Message say why it's unavailable.
	Code, Message string
	Health        *orchestrator.ClusterHealth
}

// KubeOverview is a Kubernetes cluster's part of an overview (K8S-07): its
// health, its nodes, with their workers' vitals and metrics-server's
// figures, and every namespace, with its counts, from the workers' caches:
// no snapshot lists the cluster.
type KubeOverview struct {
	Health     KubeCluster
	Nodes      KubeNodes
	Namespaces KubeNamespaces
}

// OverviewWorker is a worker of the project, with its server, whether
// it's connected, and its latest vitals, if any.
type OverviewWorker struct {
	ID        string
	Server    *Ref
	Connected bool
	Vitals    *gateway.Vitals
}

// Capacity is the connected workers' that have reported: their cores,
// and their memory, total and used.
type Capacity struct {
	CPUCores                int
	MemoryTotal, MemoryUsed uint64
}

// Vitals is the gateway's registry of the workers' latest reports.
type Vitals interface {
	Vitals(workerID string) (gateway.Vitals, bool)
}

// Overviews are the projects' pollers: one per project that has a
// subscriber, which builds its overview every OverviewEvery, without a
// principal, through the orchestrator and internal access only.
type Overviews struct {
	s       *Service
	vitals  Vitals
	every   time.Duration
	timeout time.Duration
	now     func() time.Time

	mu      sync.Mutex
	pollers map[string]*poller
}

// NewOverviews returns the projects' pollers, which build overviews with
// the monitoring's dependencies, and the workers' vitals.
func (s *Service) NewOverviews(vitals Vitals) *Overviews {
	return &Overviews{s: s, vitals: vitals, every: OverviewEvery, timeout: OverviewPollTimeout, now: time.Now,
		pollers: map[string]*poller{}}
}

// poller polls a project's overview while it has subscribers.
type poller struct {
	o         *Overviews
	projectID string
	// clusterType is the project's, which never changes.
	clusterType projects.ClusterType
	stop        chan struct{}
	// busy is set while a poll runs: a tick then is skipped.
	busy atomic.Bool

	mu     sync.Mutex
	subs   map[*Subscription]struct{}
	latest *Overview
}

// Subscription receives a project's overviews: each replaces the one
// before, which a slow subscriber never gets.
type Subscription struct {
	// C gets the overviews.
	C      chan Overview
	p      *poller
	closed bool
}

// Subscribe subscribes to the project's overviews: the latest at once,
// when it's younger than an interval, and the next ones as they're built.
// The caller needs monitoring.read; it closes the subscription when it's
// done. The overview of a project of a type without a cluster (P44) has
// its workers alone.
func (o *Overviews) Subscribe(ctx context.Context, projectID string) (*Subscription, error) {
	if err := o.s.RBAC.CheckProject(ctx, rbac.MonitoringRead, projectID); err != nil {
		return nil, err
	}
	ct, err := o.s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.subscribe(projectID, ct), nil
}

func (o *Overviews) subscribe(projectID string, ct projects.ClusterType) *Subscription {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := o.pollers[projectID]
	start := p == nil
	if start {
		p = &poller{o: o, projectID: projectID, clusterType: ct, stop: make(chan struct{}), subs: map[*Subscription]struct{}{}}
		o.pollers[projectID] = p
	}
	sub := &Subscription{C: make(chan Overview, 1), p: p}
	p.mu.Lock()
	p.subs[sub] = struct{}{}
	if l := p.latest; l != nil && o.now().Sub(l.ObservedAt) < o.every {
		sub.C <- *l
	}
	p.mu.Unlock()
	if start {
		go p.run()
	}
	return sub
}

// Close ends the subscription; the project's last stops its poller, which
// drops its latest overview.
func (sub *Subscription) Close() {
	p := sub.p
	o := p.o
	o.mu.Lock()
	defer o.mu.Unlock()
	p.mu.Lock()
	if sub.closed {
		p.mu.Unlock()
		return
	}
	sub.closed = true
	delete(p.subs, sub)
	last := len(p.subs) == 0
	if last {
		p.latest = nil
	}
	p.mu.Unlock()
	if last && o.pollers[p.projectID] == p {
		delete(o.pollers, p.projectID)
		close(p.stop)
	}
}

// run polls at once, and then every interval, skipping a tick while a
// poll still runs, until it's stopped.
func (p *poller) run() {
	t := time.NewTicker(p.o.every)
	defer t.Stop()
	p.tick()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.tick()
		}
	}
}

// tick starts a poll, unless one runs.
func (p *poller) tick() {
	if !p.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer p.busy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), p.o.timeout)
		defer cancel()
		ov := p.o.build(ctx, p.projectID, p.clusterType)
		select {
		case <-p.stop:
			return
		default:
		}
		p.publish(ov)
	}()
}

// publish keeps the overview as the latest, and hands it to every
// subscriber, in place of one it hasn't taken.
func (p *poller) publish(ov Overview) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.subs) == 0 {
		return
	}
	p.latest = &ov
	for sub := range p.subs {
		select {
		case <-sub.C:
		default:
		}
		sub.C <- ov
	}
}

// build builds the project's overview: the cluster's health, services and
// stacks, from the orchestrator, sharing its answers with other clients,
// or unavailable, never what an earlier poll said; and the workers, with
// their vitals and capacity, from the gateway, which are all there is in a
// project of a type without a cluster.
func (o *Overviews) build(ctx context.Context, projectID string, ct projects.ClusterType) Overview {
	ov := Overview{ObservedAt: o.now(), Interval: o.every, ClusterType: ct}
	o.addWorkers(ctx, projectID, &ov)
	switch {
	case !ct.HasCluster():
		return ov
	case ct == projects.Kubernetes:
		return o.buildKube(ctx, projectID, ov)
	}
	health, services, stacks, err := o.cluster(ctx, projectID)
	if err != nil {
		ov.Cluster.Code, ov.Cluster.Message = errorOf(err)
		return ov
	}
	ov.Cluster = OverviewCluster{Available: true, Health: &health}
	ov.Services, ov.Stacks = map[Health]int{}, map[Health]int{}
	byStack := map[string][]Health{}
	for _, svc := range services.Items {
		h := ServiceHealth(svc)
		ov.Services[h]++
		if svc.Stack != nil {
			byStack[*svc.Stack] = append(byStack[*svc.Stack], h)
		}
		if h == HealthDown || h == HealthDegraded || svc.Update != nil && updateNeedsAttention(svc.Update.State) {
			ov.AttentionTotal++
			ov.Attention = append(ov.Attention, svc)
		}
	}
	for _, st := range stacks.Items {
		ov.Stacks[StackHealth(byStack[st.Name])]++
	}
	slices.SortFunc(ov.Attention, func(a, b orchestrator.Service) int { return strings.Compare(a.Name, b.Name) })
	ov.Attention = ov.Attention[:min(len(ov.Attention), AttentionMax)]
	if ov.Attention == nil {
		ov.Attention = []orchestrator.Service{}
	}
	return ov
}

// buildKube adds a Kubernetes cluster's health, nodes and namespaces to
// the overview, or why they're unavailable: never what an earlier poll
// said. Each node's worker has its vitals, as the workers do.
func (o *Overviews) buildKube(ctx context.Context, projectID string, ov Overview) Overview {
	if o.s.Kubernetes == nil {
		ov.Cluster.Code, ov.Cluster.Message = errorOf(orchestrator.ErrKubernetesUnsupported)
		return ov
	}
	health, err := o.s.kubeCluster(ctx, projectID)
	if err != nil {
		ov.Cluster.Code, ov.Cluster.Message = errorOf(err)
		return ov
	}
	nodes, err := o.s.kubeNodes(ctx, projectID)
	if err != nil {
		ov.Cluster.Code, ov.Cluster.Message = errorOf(err)
		return ov
	}
	namespaces, err := o.s.kubeNamespaces(ctx, projectID)
	if err != nil {
		ov.Cluster.Code, ov.Cluster.Message = errorOf(err)
		return ov
	}
	for i, n := range nodes.Items {
		if n.Worker == nil || !n.Worker.Connected {
			continue
		}
		if v, ok := o.vitals.Vitals(n.Worker.ID); ok {
			nodes.Items[i].Vitals = &v
		}
	}
	ov.Cluster = OverviewCluster{Available: true}
	ov.Kube = &KubeOverview{Health: health, Nodes: nodes, Namespaces: namespaces}
	return ov
}

// updateNeedsAttention reports whether an update's state is paused or
// rolled back.
func updateNeedsAttention(state string) bool {
	switch state {
	case "paused", "rollback_started", "rollback_paused", "rollback_completed":
		return true
	}
	return false
}

// cluster asks the orchestrator for the cluster's health, services and
// stacks.
func (o *Overviews) cluster(ctx context.Context, projectID string) (orchestrator.ClusterHealth,
	orchestrator.ServiceList, orchestrator.StackList, error) {
	ct, err := o.s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return orchestrator.ClusterHealth{}, orchestrator.ServiceList{}, orchestrator.StackList{}, err
	}
	m, err := o.s.Orchestrators.For(ct)
	if err != nil {
		return orchestrator.ClusterHealth{}, orchestrator.ServiceList{}, orchestrator.StackList{}, err
	}
	health, err := m.ClusterHealth(ctx, projectID)
	if err != nil {
		return orchestrator.ClusterHealth{}, orchestrator.ServiceList{}, orchestrator.StackList{}, err
	}
	services, err := m.Services(ctx, projectID, "")
	if err != nil {
		return orchestrator.ClusterHealth{}, orchestrator.ServiceList{}, orchestrator.StackList{}, err
	}
	stacks, err := m.Stacks(ctx, projectID)
	return health, services, stacks, err
}

// errorOf returns the code and the message of why the cluster is
// unavailable.
func errorOf(err error) (string, string) {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code, ae.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return orchestrator.ErrWorkerTimeout.Code, orchestrator.ErrWorkerTimeout.Message
	}
	return "internal_error", "the master couldn't build the overview: its log says why"
}

// addWorkers adds to ov the project's workers, each with its server,
// whether it's connected, and its vitals, and the capacity of those
// connected that have reported: the cluster's servers', and apart from
// them, without capacity, the database servers', which are in no cluster
// (RES-09); or, in a project without a cluster, every server's.
func (o *Overviews) addWorkers(ctx context.Context, projectID string, ov *Overview) {
	ov.Workers, ov.DatabaseWorkers = []OverviewWorker{}, []OverviewWorker{}
	active, err := o.s.Workers.ActiveWorkers(ctx, projectID)
	if err != nil {
		o.s.Log.Warn("the overview can't read the workers", "project_id", projectID, "error", err.Error())
		return
	}
	ns, err := o.s.nodeServers(ctx, projectID)
	if err != nil {
		o.s.Log.Warn("the overview can't read the servers", "project_id", projectID, "error", err.Error())
		return
	}
	for serverID, workerID := range active {
		w := OverviewWorker{ID: workerID}
		if name, ok := ns.servers[serverID]; ok {
			w.Server = &Ref{ID: serverID, Name: name}
		}
		_, w.Connected = o.s.Connections.Lookup(workerID)
		if v, ok := o.vitals.Vitals(workerID); ok && w.Connected {
			w.Vitals = &v
		}
		if ns.outside[serverID] && ov.ClusterType.HasCluster() {
			ov.DatabaseWorkers = append(ov.DatabaseWorkers, w)
			continue
		}
		if v := w.Vitals; v != nil {
			if cpu := v.Report.CPU; cpu != nil {
				ov.Capacity.CPUCores += cpu.Cores
			}
			if mem := v.Report.Memory; mem != nil {
				ov.Capacity.MemoryTotal += mem.Total
				ov.Capacity.MemoryUsed += mem.Used
			}
		}
		ov.Workers = append(ov.Workers, w)
	}
	byServer := func(a, b OverviewWorker) int {
		an, bn := "", ""
		if a.Server != nil {
			an = a.Server.Name
		}
		if b.Server != nil {
			bn = b.Server.Name
		}
		return strings.Compare(an+a.ID, bn+b.ID)
	}
	slices.SortFunc(ov.Workers, byServer)
	slices.SortFunc(ov.DatabaseWorkers, byServer)
}
