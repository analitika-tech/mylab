// Package monitoring is the live views of a project's cluster (MON-02,
// DESIGN §9.5, §11): its health, its nodes, each with its server and
// worker, its stacks, each with its definition and health, its services,
// with their health, a service's detail, and its tasks. Every view comes
// from a manager's live answer, through the orchestrator, which shares
// identical queries for 2 s; nothing is stored, and nothing stored is
// ever served instead. Its methods need monitoring.read; it reads the
// names of servers, workers and stacks through the internal access that
// their services provide, and has no database access of its own.
package monitoring

import (
	"bytes"
	"context"
	"log/slog"

	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/platform/redact"
)

// The labels with which RUN-04's swarm-cluster labels every node.
const (
	LabelProjectID = "mylab.project_id"
	LabelServerID  = "mylab.server_id"
)

// ErrWorkerUnavailable is a container-level command whose node no
// verified worker serves.
var ErrWorkerUnavailable = orchestrator.ErrWorkerUnavailable

// Health is a service's or a stack's health, which the master derives
// from each answer, and never stores.
type Health string

// The healths, a stack's being its worst service's, in this order.
const (
	HealthDown         Health = "down"
	HealthDegraded     Health = "degraded"
	HealthOK           Health = "ok"
	HealthScaledToZero Health = "scaled_to_zero"
	HealthJob          Health = "job"
	// HealthEmpty is a stack with no service left, of which networks,
	// configs or secrets remain.
	HealthEmpty Health = "empty"
)

// severity orders the healths, the worst first.
var severity = map[Health]int{HealthDown: 0, HealthDegraded: 1, HealthOK: 2, HealthScaledToZero: 3, HealthJob: 4}

// ServiceHealth is a service's health: a job is job; otherwise
// scaled_to_zero when no task is desired, ok when at least the desired
// tasks run, down when none does, and degraded in between. The running
// tasks are those that Swarm means to run, as the worker counts them
// (#245). A paused update, or a paused rollback, makes a service degraded
// at best: Swarm waits for someone, with the service as the failed update
// left it.
func ServiceHealth(s orchestrator.Service) Health {
	var h Health
	switch {
	case s.Mode == "replicated-job" || s.Mode == "global-job":
		return HealthJob
	case s.Desired == 0:
		h = HealthScaledToZero
	case s.Running >= s.Desired:
		h = HealthOK
	case s.Running == 0:
		return HealthDown
	default:
		return HealthDegraded
	}
	if UpdatePaused(s.Update) {
		return HealthDegraded
	}
	return h
}

// UpdatePaused reports whether the update is paused, or its rollback is:
// Swarm stopped it, and waits for someone to act.
func UpdatePaused(u *orchestrator.UpdateStatus) bool {
	return u != nil && (u.State == "paused" || u.State == "rollback_paused")
}

// StackHealth is a stack's health: its worst service's, or empty without
// a service.
func StackHealth(services []Health) Health {
	if len(services) == 0 {
		return HealthEmpty
	}
	worst := services[0]
	for _, h := range services[1:] {
		if severity[h] < severity[worst] {
			worst = h
		}
	}
	return worst
}

// Servers is the internal access to a project's servers.
type Servers interface {
	ProjectTargets(ctx context.Context, projectID string) ([]servers.Target, error)
}

// Workers is the internal access to a project's workers.
type Workers interface {
	ActiveWorkers(ctx context.Context, projectID string) (map[string]string, error)
}

// Connections is the gateway's registry of the connected workers.
type Connections interface {
	Lookup(workerID string) (gateway.Info, bool)
	ProjectWhere(projectID string, match func(gateway.Info) bool) []gateway.Info
}

// StackNames is the internal access to a project's stacks' names.
type StackNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// MaskSets returns the projects' mask sets.
type MaskSets interface {
	MaskSet(ctx context.Context, projectID string) (*redact.Set, error)
}

// Deps are what the monitoring uses.
type Deps struct {
	RBAC          *rbac.Service
	Projects      *projects.Service
	Orchestrators *orchestrator.Orchestrators
	Servers       Servers
	Workers       Workers
	Connections   Connections
	StackNames    StackNames
	MaskSets      MaskSets
	// Kubernetes, Namespaces and Resources serve a Kubernetes project's
	// views (K8S-07).
	Kubernetes KubeReader
	Namespaces NamespaceNames
	Resources  ResourceNames
	Log        *slog.Logger
}

// Service is the monitoring's service.
type Service struct {
	Deps
}

// New returns the monitoring's service.
func New(d Deps) *Service {
	return &Service{Deps: d}
}

// monitor checks monitoring.read, and returns the project's orchestrator.
func (s *Service) monitor(ctx context.Context, projectID string) (orchestrator.Monitor, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.MonitoringRead, projectID); err != nil {
		return nil, err
	}
	return s.orchestrator(ctx, projectID)
}

// orchestrator returns the project's orchestrator, without a permission
// check.
func (s *Service) orchestrator(ctx context.Context, projectID string) (orchestrator.Monitor, error) {
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return s.Orchestrators.For(ct)
}

// Cluster returns the cluster's health.
func (s *Service) Cluster(ctx context.Context, projectID string) (orchestrator.ClusterHealth, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return orchestrator.ClusterHealth{}, err
	}
	return m.ClusterHealth(ctx, projectID)
}

// Unchecked is the views of the monitoring that check no permission, for
// the master's own reads, which no request makes: the alerts' engine, which
// evaluates every project's attention items (ALR-01). Their answers are
// the views', from the same queries, which the orchestrator shares, so the
// engine adds no polling of its own to the workers.
type Unchecked struct{ s *Service }

// Unchecked returns the views that check no permission.
func (s *Service) Unchecked() Unchecked { return Unchecked{s: s} }

// Cluster is Service.Cluster, without the check.
func (u Unchecked) Cluster(ctx context.Context, projectID string) (orchestrator.ClusterHealth, error) {
	m, err := u.s.orchestrator(ctx, projectID)
	if err != nil {
		return orchestrator.ClusterHealth{}, err
	}
	return m.ClusterHealth(ctx, projectID)
}

// Nodes is Service.Nodes, without the check.
func (u Unchecked) Nodes(ctx context.Context, projectID string) (Nodes, error) {
	m, err := u.s.orchestrator(ctx, projectID)
	if err != nil {
		return Nodes{}, err
	}
	return u.s.nodes(ctx, m, projectID)
}

// Stacks is Service.Stacks, without the check.
func (u Unchecked) Stacks(ctx context.Context, projectID string) (Stacks, error) {
	m, err := u.s.orchestrator(ctx, projectID)
	if err != nil {
		return Stacks{}, err
	}
	return u.s.stacks(ctx, m, projectID)
}

// Services is Service.Services, without the check.
func (u Unchecked) Services(ctx context.Context, projectID, stack string) (Services, error) {
	m, err := u.s.orchestrator(ctx, projectID)
	if err != nil {
		return Services{}, err
	}
	return u.s.services(ctx, m, projectID, stack)
}

// KubeCluster is Service.KubeCluster, without the check.
func (u Unchecked) KubeCluster(ctx context.Context, projectID string) (KubeCluster, error) {
	if err := u.s.kubeType(ctx, projectID); err != nil {
		return KubeCluster{}, err
	}
	return u.s.kubeCluster(ctx, projectID)
}

// KubeNodes is Service.KubeNodes, without the check.
func (u Unchecked) KubeNodes(ctx context.Context, projectID string) (KubeNodes, error) {
	if err := u.s.kubeType(ctx, projectID); err != nil {
		return KubeNodes{}, err
	}
	return u.s.kubeNodes(ctx, projectID)
}

// KubeNamespaces is Service.KubeNamespaces, without the check.
func (u Unchecked) KubeNamespaces(ctx context.Context, projectID string) (KubeNamespaces, error) {
	if err := u.s.kubeType(ctx, projectID); err != nil {
		return KubeNamespaces{}, err
	}
	return u.s.kubeNamespaces(ctx, projectID)
}

// KubeNamespaceTree is Service.KubeNamespaceTree, without the check.
func (u Unchecked) KubeNamespaceTree(ctx context.Context, projectID, namespace string) (KubeTree, error) {
	if err := u.s.kubeType(ctx, projectID); err != nil {
		return KubeTree{}, err
	}
	return u.s.kubeNamespaceTree(ctx, projectID, namespace)
}

// Ref names a server or a stack's definition.
type Ref struct {
	ID, Name string
}

// WorkerRef is a node's server's worker.
type WorkerRef struct {
	ID        string
	Connected bool
}

// Node is a node, with its server and its server's worker, or nil.
type Node struct {
	orchestrator.Node
	Server *Ref
	Worker *WorkerRef
}

// Nodes are the cluster's nodes.
type Nodes struct {
	orchestrator.Observed
	Items     []Node
	Truncated bool
}

// nodeServers maps nodes to the project's servers.
type nodeServers struct {
	projectID string
	servers   map[string]string
	// outside are the database servers, which are in no cluster (RES-09).
	outside map[string]bool
}

func (s *Service) nodeServers(ctx context.Context, projectID string) (nodeServers, error) {
	targets, err := s.Servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nodeServers{}, err
	}
	m := nodeServers{projectID: projectID, servers: make(map[string]string, len(targets)), outside: map[string]bool{}}
	for _, t := range targets {
		m.servers[t.ID] = t.Name
		if !servers.InCluster(t.ClusterRole) {
			m.outside[t.ID] = true
		}
	}
	return m, nil
}

// server returns the node's server: the project's whose ID the node's
// label mylab.server_id holds, when its label mylab.project_id holds the
// project's. Host names never match.
func (m nodeServers) server(n orchestrator.Node) *Ref {
	if n.Labels[LabelProjectID] != m.projectID {
		return nil
	}
	id := n.Labels[LabelServerID]
	name, ok := m.servers[id]
	if !ok {
		return nil
	}
	return &Ref{ID: id, Name: name}
}

// Nodes returns the cluster's nodes, each with its server and worker.
func (s *Service) Nodes(ctx context.Context, projectID string) (Nodes, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return Nodes{}, err
	}
	return s.nodes(ctx, m, projectID)
}

func (s *Service) nodes(ctx context.Context, m orchestrator.Monitor, projectID string) (Nodes, error) {
	l, err := m.Nodes(ctx, projectID)
	if err != nil {
		return Nodes{}, err
	}
	ns, err := s.nodeServers(ctx, projectID)
	if err != nil {
		return Nodes{}, err
	}
	workers, err := s.Workers.ActiveWorkers(ctx, projectID)
	if err != nil {
		return Nodes{}, err
	}
	out := Nodes{Observed: l.Observed, Truncated: l.Truncated, Items: make([]Node, len(l.Items))}
	for i, n := range l.Items {
		out.Items[i] = Node{Node: n, Server: ns.server(n)}
		if out.Items[i].Server == nil {
			continue
		}
		if id, ok := workers[out.Items[i].Server.ID]; ok {
			_, connected := s.Connections.Lookup(id)
			out.Items[i].Worker = &WorkerRef{ID: id, Connected: connected}
		}
	}
	return out, nil
}

// Stack is a stack in the cluster, with the project's definition of its
// name, or nil, and its health.
type Stack struct {
	orchestrator.Stack
	Definition *Ref
	Health     Health
}

// Stacks are the stacks in the cluster.
type Stacks struct {
	orchestrator.Observed
	Items     []Stack
	Truncated bool
}

// Stacks returns the stacks in the cluster, each with its definition and
// health, which its services' answer gives.
func (s *Service) Stacks(ctx context.Context, projectID string) (Stacks, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return Stacks{}, err
	}
	return s.stacks(ctx, m, projectID)
}

func (s *Service) stacks(ctx context.Context, m orchestrator.Monitor, projectID string) (Stacks, error) {
	l, err := m.Stacks(ctx, projectID)
	if err != nil {
		return Stacks{}, err
	}
	services, err := m.Services(ctx, projectID, "")
	if err != nil {
		return Stacks{}, err
	}
	healths := map[string][]Health{}
	for _, svc := range services.Items {
		if svc.Stack != nil {
			healths[*svc.Stack] = append(healths[*svc.Stack], ServiceHealth(svc))
		}
	}
	names, err := s.StackNames.Names(ctx, projectID)
	if err != nil {
		return Stacks{}, err
	}
	out := Stacks{Observed: l.Observed, Truncated: l.Truncated, Items: make([]Stack, len(l.Items))}
	for i, st := range l.Items {
		out.Items[i] = Stack{Stack: st, Health: StackHealth(healths[st.Name])}
		if id, ok := names[st.Name]; ok {
			out.Items[i].Definition = &Ref{ID: id, Name: st.Name}
		}
	}
	return out, nil
}

// ServiceView is a service, with its health.
type ServiceView struct {
	orchestrator.Service
	Health Health
}

// Services are services.
type Services struct {
	orchestrator.Observed
	Items     []ServiceView
	Truncated bool
}

// Services returns the services: every one, or those of the stack with
// the name, when it's set.
func (s *Service) Services(ctx context.Context, projectID, stack string) (Services, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return Services{}, err
	}
	return s.services(ctx, m, projectID, stack)
}

func (s *Service) services(ctx context.Context, m orchestrator.Monitor, projectID, stack string) (Services, error) {
	l, err := m.Services(ctx, projectID, stack)
	if err != nil {
		return Services{}, err
	}
	out := Services{Observed: l.Observed, Truncated: l.Truncated, Items: make([]ServiceView, len(l.Items))}
	for i, svc := range l.Items {
		out.Items[i] = ServiceView{Service: svc, Health: ServiceHealth(svc)}
	}
	return out, nil
}

// StackServices returns the services of the project's stack with the ID:
// none when it isn't in the cluster. A stack that the project doesn't have
// is stacks.ErrNotFound.
func (s *Service) StackServices(ctx context.Context, projectID, stackID string) (Services, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return Services{}, err
	}
	names, err := s.StackNames.Names(ctx, projectID)
	if err != nil {
		return Services{}, err
	}
	for name, id := range names {
		if id == stackID {
			return s.services(ctx, m, projectID, name)
		}
	}
	return Services{}, stacks.ErrNotFound
}

// ServiceDetail is a service, in detail, with its health. The strings of
// its spec are masked with the project's mask set.
type ServiceDetail struct {
	orchestrator.ServiceDetail
	Health Health
}

// Service returns the service with the ID, in detail. An ID that isn't in
// Swarm's format is orchestrator.ErrServiceNotFound, without asking a
// worker.
func (s *Service) Service(ctx context.Context, projectID, serviceID string) (ServiceDetail, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return ServiceDetail{}, err
	}
	if !orchestrator.ValidServiceID(serviceID) {
		return ServiceDetail{}, orchestrator.ErrServiceNotFound
	}
	d, err := m.Service(ctx, projectID, serviceID)
	if err != nil {
		return ServiceDetail{}, err
	}
	// As defense in depth: the environment's values never reach the
	// master, and the spec's other strings are masked.
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return ServiceDetail{}, err
	}
	d.Command, d.Args = maskAll(set, d.Command), maskAll(set, d.Args)
	labels := make(map[string]string, len(d.Labels))
	for k, v := range d.Labels {
		labels[k] = mask(set, v)
	}
	d.Labels = labels
	return ServiceDetail{ServiceDetail: d, Health: ServiceHealth(d.Service)}, nil
}

// mask masks the string with the set.
func mask(set *redact.Set, s string) string {
	var b bytes.Buffer
	w := redact.NewWriter(&b, set)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func maskAll(set *redact.Set, ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = mask(set, s)
	}
	return out
}

// Tasks returns the service's tasks: its working set, and its finished
// ones too with history.
func (s *Service) Tasks(ctx context.Context, projectID, serviceID string, history bool) (orchestrator.TaskList, error) {
	m, err := s.monitor(ctx, projectID)
	if err != nil {
		return orchestrator.TaskList{}, err
	}
	if !orchestrator.ValidServiceID(serviceID) {
		return orchestrator.TaskList{}, orchestrator.ErrServiceNotFound
	}
	return m.Tasks(ctx, projectID, serviceID, history)
}

// NodeWorker returns the worker for a container-level command on the
// project's Swarm node with the ID (DESIGN §9.5, SES-02), with its server:
// the connected worker whose facts claim the node, accepted only when a
// manager's node list, as the views share it, maps the node to the
// worker's own server.
// Otherwise, it's ErrWorkerUnavailable; a worker that claims a node of
// another server is logged. It checks no permission: its callers have
// checked theirs.
func (s *Service) NodeWorker(ctx context.Context, projectID, nodeID string) (orchestrator.Target, error) {
	claims := s.Connections.ProjectWhere(projectID, func(i gateway.Info) bool {
		return nodeID != "" && i.Facts.Swarm.NodeID == nodeID
	})
	if len(claims) == 0 {
		return orchestrator.Target{}, ErrWorkerUnavailable
	}
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return orchestrator.Target{}, err
	}
	m, err := s.Orchestrators.For(ct)
	if err != nil {
		return orchestrator.Target{}, err
	}
	l, err := m.Nodes(ctx, projectID)
	if err != nil {
		return orchestrator.Target{}, err
	}
	ns, err := s.nodeServers(ctx, projectID)
	if err != nil {
		return orchestrator.Target{}, err
	}
	var server *Ref
	for _, n := range l.Items {
		if n.ID == nodeID {
			server = ns.server(n)
		}
	}
	for _, c := range claims {
		if server != nil && c.ServerID == server.ID {
			return orchestrator.Target{WorkerID: c.WorkerID, ServerID: server.ID, ServerName: server.Name}, nil
		}
		mapped := ""
		if server != nil {
			mapped = server.ID
		}
		s.Log.Warn("a worker claims a node that a manager doesn't map to its server", "worker_id", c.WorkerID,
			"server_id", c.ServerID, "node_id", nodeID, "node_server_id", mapped)
	}
	return orchestrator.Target{}, ErrWorkerUnavailable
}
