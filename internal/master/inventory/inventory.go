// Package inventory is a project's inventory (INV-01): what the project has,
// from its servers up to its services, and the state that it's in now, what
// needs attention, and where to look for more.
//
// It's made anew for each call, from what the other services answer the
// caller, and nothing of it is stored or cached (DESIGN §8). Its live parts
// are a manager's answers, as package monitoring's views have them.
//
// project.read opens it, and each section needs the permission of its own
// endpoint, so that no one sees here what they couldn't see there. The
// caller's effective permissions are checked before a service is called: a
// section that they hide is marked forbidden, and isn't a denied request,
// which the audit log would record.
package inventory

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/protocol"
)

// MaxItems is how many items a list of the inventory has at most.
const MaxItems = 200

// Connections is the gateway's registry of the connected workers.
type Connections interface {
	Lookup(workerID string) (gateway.Info, bool)
}

// Deps are the services that the inventory reads.
type Deps struct {
	RBAC              *rbac.Service
	Projects          *projects.Service
	Servers           *servers.Service
	SSHKeys           *sshkeys.Service
	Workers           *workers.Service
	Connections       Connections
	Registries        *registries.Service
	Variables         *variables.Service
	PlatformVariables *platformvariables.Service
	Playbooks         *playbooks.Service
	PlatformPlaybooks *platformplaybooks.Service
	Builtins          *builtins.Registry
	Runs              *playbookruns.Service
	Stacks            *stacks.Service
	Deployments       *deployments.Service
	Monitoring        *monitoring.Service
	Webhooks          *webhooks.Service
	// Resources are a Kubernetes project's resources (K8S-10).
	Resources *resources.Service
	// Notes are the project's notes, whose dates are due (NOTE-02): none
	// when it's nil.
	Notes *notes.Service
	// MasterVersion is the master's version, which the workers' are
	// compared with (INV-03): buildinfo's when empty.
	MasterVersion string
	Log           *slog.Logger
}

// Service makes inventories. It's safe for concurrent use.
type Service struct {
	Deps
	now func() time.Time
}

// New returns the inventory's service.
func New(d Deps) *Service {
	d.MasterVersion = cmp.Or(d.MasterVersion, buildinfo.Get().Version)
	return &Service{Deps: d, now: time.Now}
}

// Status is whether the inventory has a part.
type Status string

// The statuses of a part.
const (
	// Available is a part that the inventory has, though it may be empty.
	Available Status = "available"
	// Forbidden is a part that the caller may not see.
	Forbidden Status = "forbidden"
	// Unavailable is a live part that the cluster didn't answer.
	Unavailable Status = "unavailable"
)

// Failure is why a live part is unavailable: the code and the message of its
// own endpoint's error.
type Failure struct {
	Code, Message string
}

// Part is whether the inventory has a part, and why not.
type Part struct {
	Status Status
	// Permission is what the caller lacks, when it's Forbidden.
	Permission rbac.Permission
	// Failure is set when it's Unavailable.
	Failure *Failure
}

// OK reports whether the inventory has the part.
func (p Part) OK() bool { return p.Status == Available }

// List is a part that's a list: its first MaxItems items, of Total.
type List[T any] struct {
	Part
	Items []T
	// Total is how many items there are, or, of a live list that the size of
	// the cluster's answer cut short, how many the answer had.
	Total     int
	Truncated bool
}

// listOf returns the list of the items, the first MaxItems of them. cut says
// that the items themselves were cut short.
func listOf[T any](p Part, items []T, cut bool) List[T] {
	if !p.OK() {
		return List[T]{Part: p}
	}
	if items == nil {
		items = []T{}
	}
	return List[T]{Part: p, Items: items[:min(len(items), MaxItems)], Total: len(items), Truncated: cut || len(items) > MaxItems}
}

// Named is a resource that another one refers to.
type Named struct {
	ID string
	// Name is "" when the caller may not see the resource, or it's gone.
	Name string
}

// Server is a server, with its key, its worker and its node.
type Server struct {
	servers.Server
	SSHKey Named
	// Worker is the server's active worker, or nil.
	Worker *Worker
	// Node is the cluster's node whose labels name the server, or nil.
	Node *monitoring.Node
}

// Worker is a server's active worker.
type Worker struct {
	workers.Worker
	Connected bool
	// Docker and Kubernetes are its host's runtimes' states, as a
	// connected worker last said (WRK-08, K8S-10): "" otherwise, and from
	// a worker that doesn't say.
	Docker, Kubernetes string
	// info is the worker's connection, when it's connected.
	info gateway.Info
}

// SSHKey is an SSH key, with the servers that use it.
type SSHKey struct {
	sshkeys.Key
	Servers []Named
}

// Run is the latest run of a playbook, with its servers.
type Run struct {
	playbookruns.Run
	Servers []Named
}

// Source is whose playbook one is.
type Source string

// The sources of playbooks.
const (
	SourceProject  Source = "project"
	SourcePlatform Source = "platform"
	SourceBuiltin  Source = "builtin"
)

// SourceOf returns whose playbook a run ran, or "" for one that was deleted
// since.
func SourceOf(p playbookruns.PlaybookRef) Source {
	switch {
	case p.ID != "":
		return SourceProject
	case p.PlatformID != "":
		return SourcePlatform
	case p.BuiltinKey != "":
		return SourceBuiltin
	}
	return ""
}

// Playbook is a playbook that the project can run.
type Playbook struct {
	Source Source
	// ID is a saved playbook's, and Key a built-in one's.
	ID, Key           string
	Name, Description string
	// Version is a saved playbook's, or 0.
	Version    int64
	Parameters []builtins.Parameter
}

// Variable is a variable that the project can use.
type Variable struct {
	variables.Variable
	// Platform is whether it's the platform's, and Overridden whether the
	// project has its own of the same name, which it gets instead.
	Platform, Overridden bool
}

// Stack is a stack's definition, with what its deployments say of it.
type Stack struct {
	stacks.Stack
	State deployments.State
}

// UnknownField is a field of the services that the worker that answered
// left out, since it's older than the version that added it (INV-03): its
// values are unknown, not none.
type UnknownField struct {
	// Field is its JSON name in the services' list, such as ports.
	Field string
	// WorkerVersion is the version of the worker that answered, and Since
	// the version that added the field.
	WorkerVersion, Since string
}

// ClusterService is a service in the cluster, with the project's definition
// of its stack, or nil.
type ClusterService struct {
	monitoring.ServiceView
	Definition *monitoring.Ref
}

// Inventory is a project's inventory.
type Inventory struct {
	GeneratedAt time.Time
	Project     projects.Project
	// Caller is what the caller may do in the project.
	Caller    rbac.Permissions
	Attention Attention

	Servers List[Server]
	// ServerWorkers and ServerNodes are the parts of Servers about their
	// workers and their nodes, SSHKeyServers that of SSHKeys about the
	// servers that use them, and NodesObservedAt is when the cluster
	// answered.
	ServerWorkers, ServerNodes Part
	NodesObservedAt            time.Time
	SSHKeys                    List[SSHKey]
	SSHKeyServers              Part
	Runs                       List[Run]
	// Playbooks always has the platform's and the built-in ones, and
	// ProjectPlaybooks is whether it has the project's.
	Playbooks        List[Playbook]
	ProjectPlaybooks Part
	Registries       List[registries.Registry]
	Variables        List[Variable]

	Cluster       Part
	ClusterHealth orchestrator.ClusterHealth

	Stacks List[Stack]
	// StackDeployments is the part of Stacks about their deployments.
	StackDeployments Part
	// ClusterStacks and Services are those in the cluster, whether the
	// project defines them or not.
	ClusterStacks                        List[monitoring.Stack]
	Services                             List[ClusterService]
	StacksObservedAt, ServicesObservedAt time.Time
	// ServicesUnknown are the services' fields that the worker that
	// answered left out, being too old to send them (INV-03).
	ServicesUnknown []UnknownField

	Webhooks List[webhooks.Listed]
	Lookups  []Lookup

	// Kube is a Kubernetes project's cluster and resources (K8S-10); nil
	// for a Swarm project's.
	Kube *Kube

	// Nodes are a Swarm cluster's nodes, each with its server, which the
	// alerts read (ALR-01): the API shows them with the servers.
	Nodes List[monitoring.Node]
	// Unformed says that the cluster doesn't answer because there's none
	// yet: the managers' workers are connected, and their hosts aren't in
	// a swarm, or have no Kubernetes credentials, as before swarm-cluster
	// or k3s-cluster formed it.
	Unformed bool
}

// monitorReads are the live views that a gathering reads: package
// monitoring's, which check monitoring.read, or its Unchecked ones, for
// Watch.
type monitorReads interface {
	Cluster(ctx context.Context, projectID string) (orchestrator.ClusterHealth, error)
	Nodes(ctx context.Context, projectID string) (monitoring.Nodes, error)
	Stacks(ctx context.Context, projectID string) (monitoring.Stacks, error)
	Services(ctx context.Context, projectID, stack string) (monitoring.Services, error)
	KubeCluster(ctx context.Context, projectID string) (monitoring.KubeCluster, error)
	KubeNodes(ctx context.Context, projectID string) (monitoring.KubeNodes, error)
	KubeNamespaces(ctx context.Context, projectID string) (monitoring.KubeNamespaces, error)
	KubeNamespaceTree(ctx context.Context, projectID, namespace string) (monitoring.KubeTree, error)
}

// Watch returns what the alerts' engine evaluates of a project (ALR-01):
// its attention items about its servers, workers, cluster, nodes, services
// and workloads, with the parts that they're derived from, read as if the
// caller held every project permission, and without checking anyone's,
// since no request makes it. Its live parts come from the same queries as
// the views', which the orchestrator shares, so the engine adds no polling
// of its own to the workers. The parts that it doesn't read, such as the
// stacks, the runs and the variables, are forbidden, and have no items.
func (s *Service) Watch(ctx context.Context, project projects.Project) (Inventory, error) {
	g := &gathering{s: s, ctx: ctx, project: project, held: rbac.InScope(rbac.ScopeProject), trusted: true,
		mon: s.Monitoring.Unchecked()}
	none := Part{Status: Forbidden, Permission: rbac.ProjectRead}
	g.keysPart, g.runsPart, g.playbooksPart, g.registriesPart, g.variablesPart = none, none, none, none, none
	g.stacksPart, g.deploymentsPart, g.webhooksPart, g.clusterStacksPart = none, none, none, none
	g.k.resourcesPart, g.k.statesPart, g.k.classRefsPart = none, none, none
	reads := []func(){g.readHealth, g.readNodes, g.readServices, g.readWatched}
	switch {
	case project.ClusterType == projects.Kubernetes:
		reads = []func(){g.readKubeHealth, g.readKubeNodes, g.readKubeNamespaces, g.readWatched}
	case !project.ClusterType.HasCluster():
		reads = []func(){g.readWatched}
	}
	var wg sync.WaitGroup
	for _, read := range reads {
		wg.Go(read)
	}
	wg.Wait()
	if len(g.errs) > 0 {
		return Inventory{}, g.errs[0]
	}
	g.markNotApplicable()
	inv := g.inventory()
	inv.GeneratedAt = s.now().UTC()
	return inv, nil
}

// readWatched reads, for Watch, the project's servers and active workers,
// through their services' internal access.
func (g *gathering) readWatched() {
	s, ctx, id := g.s, g.ctx, g.project.ID
	g.serversPart = g.part(rbac.ServersRead, func() error {
		targets, err := s.Servers.ProjectTargets(ctx, id)
		for _, t := range targets {
			g.servers = append(g.servers, servers.Server{ID: t.ID, Name: t.Name, ClusterRole: t.ClusterRole,
				PendingHostKey: t.PendingHostKey})
		}
		return err
	})
	g.workersPart = g.part(rbac.WorkersRead, func() error {
		ws, err := s.Workers.ActiveIn(ctx, id)
		g.addWorkers(ws)
		return err
	})
}

// addWorkers adds the project's active workers, with their connections.
func (g *gathering) addWorkers(ws []workers.Worker) {
	g.workers = make(map[string]Worker, len(ws))
	for _, w := range ws {
		info, connected := g.s.Connections.Lookup(w.ID)
		wk := Worker{Worker: w, Connected: connected, info: info}
		if connected {
			wk.Docker, wk.Kubernetes = info.Facts.Docker.State, info.Facts.Kubernetes.State
		}
		if w.InCluster {
			// A connected cluster's, which has no server (K8S-11).
			g.clusterWorkers = append(g.clusterWorkers, wk)
			continue
		}
		g.workers[w.ServerID] = wk
	}
}

// Get returns the project's inventory, as its caller may see it, who needs
// project.read.
func (s *Service) Get(ctx context.Context, projectID string) (Inventory, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return Inventory{}, err
	}
	caller, err := s.RBAC.CallerPermissions(ctx, projectID)
	if err != nil {
		return Inventory{}, err
	}
	project, err := s.Projects.Get(ctx, projectID)
	if err != nil {
		return Inventory{}, err
	}
	g := &gathering{s: s, ctx: ctx, project: project, held: caller.Project.Permissions, mon: s.Monitoring}
	// What the cluster answers, and what's stored, at the same time: a
	// manager that doesn't answer is waited for once.
	reads := []func(){g.readHealth, g.readNodes, g.readClusterStacks, g.readServices, g.readWebhooks, g.readStored,
		g.readReminders}
	switch {
	case project.ClusterType == projects.Kubernetes:
		// A Kubernetes project's cluster (K8S-10), in place of a Swarm's.
		reads = append(g.kubeReads(), g.readWebhooks, g.readStored, g.readReminders)
	case !project.ClusterType.HasCluster():
		// Nothing of a cluster's is asked, nor expected (P44).
		reads = []func(){g.readStored, g.readReminders}
	}
	var wg sync.WaitGroup
	for _, read := range reads {
		wg.Go(read)
	}
	wg.Wait()
	if len(g.errs) > 0 {
		return Inventory{}, g.errs[0]
	}
	g.markNotApplicable()
	inv := g.inventory()
	inv.GeneratedAt, inv.Caller = s.now().UTC(), caller
	return inv, nil
}

// markNotApplicable marks the parts that the project's type has none of: a
// Swarm's health, nodes, stacks and services in a project of any other
// type, and in one without a cluster (P44) the webhooks too, which are
// services' or workloads'.
func (g *gathering) markNotApplicable() {
	if g.project.ClusterType == projects.Swarm {
		return
	}
	na := Part{Status: NotApplicable}
	g.healthPart, g.nodesPart, g.clusterStacksPart, g.servicesPart = na, na, na, na
	g.stacksPart, g.deploymentsPart = na, na
	if !g.project.ClusterType.HasCluster() {
		g.webhooksPart = na
	}
}

// gathering is what an inventory is made of: every item, before MaxItems
// cuts the lists.
type gathering struct {
	s       *Service
	ctx     context.Context
	project projects.Project
	held    []rbac.Permission
	// mon reads the live parts, and trusted says that the gathering is
	// Watch's, which checks no permission.
	mon     monitorReads
	trusted bool

	mu   sync.Mutex
	errs []error

	health        orchestrator.ClusterHealth
	nodes         monitoring.Nodes
	clusterStacks monitoring.Stacks
	services      monitoring.Services
	definitions   map[string]string // the IDs of the project's stacks, by name
	// The parts of the four live reads, and of the stored ones.
	healthPart, nodesPart, clusterStacksPart, servicesPart Part

	servers []servers.Server
	workers map[string]Worker // by server ID
	// clusterWorkers are the workers inside a connected cluster (K8S-11).
	clusterWorkers    []Worker
	keys              []sshkeys.Key
	runs              []playbookruns.Run
	playbooks         []playbooks.Summary
	platformPlaybooks []platformplaybooks.Summary
	registries        []registries.Registry
	variables         []variables.Variable
	platformVariables []platformvariables.InProject
	stacks            []stacks.Stack
	states            map[string]deployments.State
	missing           map[string][]stacks.MissingVariable
	jobs              map[string][]string // the job services of the stacks' latest revisions, by stack ID
	webhooks          []webhooks.Listed
	// reminders are the project's notes whose dates are due (NOTE-02).
	reminders []notes.Reminder
	// restoreJobs are the job services of the last revision that deployed,
	// by stack ID, of each stack whose latest deploy of its latest revision
	// failed after an older one deployed, which its deployment_failed
	// suggests restoring (#243): an empty list for none, and no entry when
	// it couldn't be read.
	restoreJobs map[string][]string
	// k is a Kubernetes project's (K8S-10).
	k kubeGathering

	serversPart, workersPart, keysPart, runsPart, playbooksPart, registriesPart, variablesPart, stacksPart,
	deploymentsPart, webhooksPart Part
}

// holds reports whether the caller holds the permission in the project.
func (g *gathering) holds(p rbac.Permission) bool { return slices.Contains(g.held, p) }

// fail fails the inventory.
func (g *gathering) fail(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.errs = append(g.errs, err)
}

// part returns the part that read reads, for a caller with the permission:
// without it, read isn't called.
func (g *gathering) part(p rbac.Permission, read func() error) Part {
	if !g.holds(p) {
		return Part{Status: Forbidden, Permission: p}
	}
	err := read()
	if ae, ok := errors.AsType[*apperr.Error](err); ok && ae.Code == rbac.CodePermissionDenied {
		// Revoked since the caller's permissions were read.
		return Part{Status: Forbidden, Permission: p}
	}
	if err != nil {
		g.fail(err)
	}
	return Part{Status: Available}
}

// live returns the part that read reads from the cluster: when the cluster
// can't answer, it's Unavailable, and the inventory goes on without it.
func (g *gathering) live(read func() error) Part {
	var failure *Failure
	p := g.part(rbac.MonitoringRead, func() error {
		err := read()
		if err == nil || g.ctx.Err() != nil {
			return err
		}
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			if ae.Kind != apperr.Unavailable && ae.Kind != apperr.Timeout {
				return err
			}
			failure = &Failure{Code: ae.Code, Message: ae.Message}
			return nil
		}
		// Such as an answer that doesn't decode: the worker's fault.
		g.s.Log.Error("an inventory's live part failed", "project_id", g.project.ID, "error", err.Error())
		failure = &Failure{Code: "internal_error", Message: "the master couldn't read the cluster's answer: its log says why"}
		return nil
	})
	if failure != nil {
		return Part{Status: Unavailable, Failure: failure}
	}
	return p
}

func (g *gathering) readHealth() {
	g.healthPart = g.live(func() (err error) {
		g.health, err = g.mon.Cluster(g.ctx, g.project.ID)
		return err
	})
}

func (g *gathering) readNodes() {
	g.nodesPart = g.live(func() (err error) {
		g.nodes, err = g.mon.Nodes(g.ctx, g.project.ID)
		return err
	})
}

func (g *gathering) readClusterStacks() {
	g.clusterStacksPart = g.live(func() (err error) {
		g.clusterStacks, err = g.mon.Stacks(g.ctx, g.project.ID)
		return err
	})
}

func (g *gathering) readServices() {
	g.servicesPart = g.live(func() (err error) {
		if g.services, err = g.mon.Services(g.ctx, g.project.ID, ""); err != nil {
			return err
		}
		// Which stacks the project defines, as the view of the stacks in the
		// cluster says under the same permission.
		g.definitions, err = g.s.Stacks.Names(g.ctx, g.project.ID)
		return err
	})
}

// readWebhooks reads the webhooks, which ask the cluster for their services
// or workloads (K8S-09): without an answer, they're listed without them.
func (g *gathering) readWebhooks() {
	g.webhooksPart = g.part(rbac.WebhooksManage, func() (err error) {
		g.webhooks, err = g.s.Webhooks.List(g.ctx, g.project.ID)
		return err
	})
}

// readReminders reads the project's notes whose dates are due, which its
// attention lists (NOTE-02).
func (g *gathering) readReminders() {
	if g.s.Notes == nil {
		return
	}
	g.part(rbac.NotesRead, func() (err error) {
		g.reminders, err = g.s.Notes.ProjectReminders(g.ctx, g.project.ID)
		return err
	})
}

// readStored reads what the master stores of the project.
func (g *gathering) readStored() {
	s, ctx, id := g.s, g.ctx, g.project.ID
	g.serversPart = g.part(rbac.ServersRead, func() (err error) {
		g.servers, err = all(func(after string) ([]servers.Server, error) {
			return s.Servers.List(ctx, id, "", after, MaxItems)
		}, func(v servers.Server) string { return v.ID })
		return err
	})
	g.workersPart = g.part(rbac.WorkersRead, func() error {
		ws, err := all(func(after string) ([]workers.Worker, error) {
			return s.Workers.List(ctx, id, workers.Filter{Status: workers.Active}, after, MaxItems)
		}, func(v workers.Worker) string { return v.ID })
		g.addWorkers(ws)
		return err
	})
	g.keysPart = g.part(rbac.SSHKeysRead, func() (err error) {
		g.keys, err = all(func(after string) ([]sshkeys.Key, error) {
			return s.SSHKeys.List(ctx, id, after, MaxItems)
		}, func(v sshkeys.Key) string { return v.ID })
		return err
	})
	g.runsPart = g.part(rbac.PlaybookRunsRead, func() (err error) {
		g.runs, err = s.Runs.Latest(ctx, id)
		return err
	})
	g.playbooksPart = g.part(rbac.PlaybooksRead, func() (err error) {
		g.playbooks, err = all(func(after string) ([]playbooks.Summary, error) {
			return s.Playbooks.List(ctx, id, after, MaxItems)
		}, func(v playbooks.Summary) string { return v.ID })
		return err
	})
	// Every signed-in user reads the platform's.
	var err error
	g.platformPlaybooks, err = all(func(after string) ([]platformplaybooks.Summary, error) {
		return s.PlatformPlaybooks.List(ctx, after, MaxItems)
	}, func(v platformplaybooks.Summary) string { return v.ID })
	if err != nil {
		g.fail(err)
	}
	g.registriesPart = g.part(rbac.RegistriesRead, func() (err error) {
		g.registries, err = all(func(after string) ([]registries.Registry, error) {
			return s.Registries.List(ctx, id, after, MaxItems)
		}, func(v registries.Registry) string { return v.ID })
		return err
	})
	// Without their values.
	g.variablesPart = g.part(rbac.VariablesRead, func() (err error) {
		g.variables, err = all(func(after string) ([]variables.Variable, error) {
			return s.Variables.List(ctx, id, after, MaxItems, false)
		}, func(v variables.Variable) string { return v.Name })
		if err != nil {
			return err
		}
		g.platformVariables, err = all(func(after string) ([]platformvariables.InProject, error) {
			return s.PlatformVariables.ListInProject(ctx, id, after, MaxItems, false)
		}, func(v platformvariables.InProject) string { return v.Name })
		return err
	})
	if g.project.ClusterType != projects.Swarm {
		return
	}
	g.stacksPart = g.part(rbac.StacksRead, func() (err error) {
		g.stacks, err = all(func(after string) ([]stacks.Stack, error) {
			return s.Stacks.List(ctx, id, after, MaxItems)
		}, func(v stacks.Stack) string { return v.ID })
		if err != nil {
			return err
		}
		if g.jobs, err = s.Stacks.Jobs(ctx, id); err != nil || !g.holds(rbac.VariablesRead) {
			return err
		}
		g.missing, err = s.Stacks.Missing(ctx, id)
		return err
	})
	g.deploymentsPart = g.part(rbac.DeploymentsRead, func() (err error) {
		g.states, err = s.Deployments.States(ctx, id)
		return err
	})
	if g.stacksPart.OK() && g.deploymentsPart.OK() {
		g.readRestoreJobs()
	}
}

// readRestoreJobs reads the job services of the last revision that
// deployed of each stack whose latest deploy of its latest revision failed
// after an older one deployed (#243). A stack or a revision that's gone
// since has no entry.
func (g *gathering) readRestoreJobs() {
	g.restoreJobs = map[string][]string{}
	for _, st := range g.stacks {
		last := lastDeployedAfterFailure(st, g.states[st.ID])
		if last == 0 {
			continue
		}
		jobs, err := g.s.Stacks.RevisionJobs(g.ctx, g.project.ID, st.ID, last)
		if errors.Is(err, stacks.ErrNotFound) || errors.Is(err, stacks.ErrRevisionNotFound) {
			continue
		}
		if err != nil {
			g.fail(err)
			return
		}
		g.restoreJobs[st.ID] = append([]string{}, jobs...)
	}
}

// all returns the items of every page that list returns, each page after the
// item whose key is after.
func all[T any](list func(after string) ([]T, error), key func(T) string) ([]T, error) {
	var out []T
	after := ""
	for {
		page, err := list(after)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < MaxItems {
			return out, nil
		}
		after = key(page[len(page)-1])
	}
}

// inventory returns the inventory of what was gathered, sorted by name where
// the lists have no order of their own that means something.
func (g *gathering) inventory() Inventory {
	slices.SortFunc(g.servers, func(a, b servers.Server) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(g.keys, func(a, b sshkeys.Key) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(g.playbooks, func(a, b playbooks.Summary) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(g.platformPlaybooks, func(a, b platformplaybooks.Summary) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(g.registries, func(a, b registries.Registry) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(g.stacks, func(a, b stacks.Stack) int { return cmp.Compare(a.Name, b.Name) })

	inv := Inventory{
		Project:       g.project,
		ServerWorkers: g.workersPart, ServerNodes: g.nodesPart, NodesObservedAt: g.nodes.At,
		SSHKeyServers: g.serversPart, ProjectPlaybooks: g.playbooksPart,
		Registries: listOf(g.registriesPart, g.registries, false),
		Cluster:    g.healthPart, ClusterHealth: g.health,
		StackDeployments: g.deploymentsPart,
		ClusterStacks:    listOf(g.clusterStacksPart, g.clusterStacks.Items, g.clusterStacks.Truncated),
		StacksObservedAt: g.clusterStacks.At, ServicesObservedAt: g.services.At,
		Webhooks: listOf(g.webhooksPart, g.webhooks, false),
		Lookups:  g.lookups(),
	}

	// The names of keys and servers are theirs to show, so that they're ""
	// for a caller who may not read them.
	keyNames, usedBy := map[string]string{}, map[string][]Named{}
	for _, k := range g.keys {
		keyNames[k.ID] = k.Name
	}
	serverNames := map[string]string{}
	for _, v := range g.servers {
		serverNames[v.ID] = v.Name
		usedBy[v.SSHKeyID] = append(usedBy[v.SSHKeyID], Named{ID: v.ID, Name: v.Name})
	}
	nodes := g.nodesByServer()
	list := make([]Server, len(g.servers))
	for i, v := range g.servers {
		list[i] = Server{Server: v, SSHKey: Named{ID: v.SSHKeyID, Name: keyNames[v.SSHKeyID]}, Node: nodes[v.ID]}
		if w, ok := g.workers[v.ID]; ok {
			list[i].Worker = &w
		}
	}
	inv.Servers = listOf(g.serversPart, list, false)

	keys := make([]SSHKey, len(g.keys))
	for i, k := range g.keys {
		keys[i] = SSHKey{Key: k, Servers: usedBy[k.ID]}
	}
	inv.SSHKeys = listOf(g.keysPart, keys, false)

	runs := make([]Run, len(g.runs))
	for i, r := range g.runs {
		runs[i] = Run{Run: r, Servers: make([]Named, len(r.ServerIDs))}
		for j, id := range r.ServerIDs {
			runs[i].Servers[j] = Named{ID: id, Name: serverNames[id]}
		}
	}
	inv.Runs = listOf(g.runsPart, runs, false)

	inv.Playbooks = listOf(Part{Status: Available}, g.runnable(), false)

	vars := make([]Variable, 0, len(g.variables)+len(g.platformVariables))
	for _, v := range g.variables {
		vars = append(vars, Variable{Variable: v})
	}
	for _, v := range g.platformVariables {
		vars = append(vars, Variable{Variable: v.Variable, Platform: true, Overridden: v.Overridden})
	}
	inv.Variables = listOf(g.variablesPart, vars, false)

	defs := make([]Stack, len(g.stacks))
	for i, st := range g.stacks {
		defs[i] = Stack{Stack: st, State: g.states[st.ID]}
	}
	inv.Stacks = listOf(g.stacksPart, defs, false)

	svcs := make([]ClusterService, len(g.services.Items))
	for i, v := range g.services.Items {
		svcs[i] = ClusterService{ServiceView: v}
		if v.Stack != nil && g.definitions[*v.Stack] != "" {
			svcs[i].Definition = &monitoring.Ref{ID: g.definitions[*v.Stack], Name: *v.Stack}
		}
	}
	inv.Services = listOf(g.servicesPart, svcs, g.services.Truncated)
	inv.ServicesUnknown = g.unknownFields()

	if g.project.ClusterType == projects.Kubernetes {
		inv.Kube = g.kube()
	}
	inv.Nodes = listOf(g.nodesPart, g.nodes.Items, g.nodes.Truncated)
	inv.Unformed = g.unformed()
	inv.Attention = g.attention()
	return inv
}

// unformed reports whether the project's cluster doesn't answer because
// there's none yet: some of its servers' workers are connected, and none of
// them is in a swarm, or has Kubernetes credentials, as before
// swarm-cluster or k3s-cluster formed it, whatever their servers' roles. A
// connected cluster (K8S-11) always exists, and one of which no worker is
// connected may. A project of a type without a cluster has none to form.
func (g *gathering) unformed() bool {
	if !g.project.ClusterType.HasCluster() || g.connected() || !g.serversPart.OK() || !g.workersPart.OK() {
		return false
	}
	connected := 0
	for _, v := range g.servers {
		w := g.workers[v.ID]
		if !w.Connected {
			continue
		}
		connected++
		if g.project.ClusterType == projects.Kubernetes {
			if w.info.Facts.Kubernetes.State != protocol.KubernetesAbsent {
				return false
			}
		} else if w.info.Facts.Swarm.State != "inactive" && w.info.Facts.Docker.State != protocol.DockerAbsent {
			return false
		}
	}
	return connected > 0
}

// unknownFields returns the services' fields that the worker that answered
// left out, since it's older than the version that added each (INV-03), by
// the version that it connected with: none when that isn't a release's,
// or the worker can't be found any more.
func (g *gathering) unknownFields() []UnknownField {
	if !g.servicesPart.OK() {
		return nil
	}
	id := g.services.Source.WorkerID
	version := ""
	if info, ok := g.s.Connections.Lookup(id); ok {
		version = info.WorkerVersion
	} else {
		for _, w := range g.workers {
			if w.ID == id {
				version = w.WorkerVersion
			}
		}
	}
	if !released(version) {
		return nil
	}
	var out []UnknownField
	for _, f := range protocol.AddedFields(protocol.Service{}) {
		if newer, err := buildinfo.AtLeast(version, f.Since); err == nil && !newer {
			out = append(out, UnknownField{Field: f.Field, WorkerVersion: version, Since: f.Since})
		}
	}
	return out
}

// released reports whether a version is SemVer, and not a development
// build's, which is left out of the comparisons of versions (INV-03).
func released(v string) bool {
	_, err := buildinfo.AtLeast(v, v)
	return err == nil && v != buildinfo.DevVersion
}

// runnable returns the playbooks that the project can run: its own, the
// platform's, and the built-in ones for its cluster type.
func (g *gathering) runnable() []Playbook {
	var out []Playbook
	for _, p := range g.playbooks {
		out = append(out, Playbook{Source: SourceProject, ID: p.ID, Name: p.Name, Description: p.Description, Version: p.Version})
	}
	for _, p := range g.platformPlaybooks {
		out = append(out, Playbook{Source: SourcePlatform, ID: p.ID, Name: p.Name, Description: p.Description, Version: p.Version})
	}
	for _, b := range g.s.Builtins.List() {
		if b.ClusterType == "" || b.ClusterType == g.project.ClusterType {
			out = append(out, Playbook{Source: SourceBuiltin, Key: b.Key, Name: b.Name, Description: b.Description, Parameters: b.Parameters})
		}
	}
	return out
}

// nodesByServer returns the cluster's nodes by the IDs of the servers that
// their labels name.
func (g *gathering) nodesByServer() map[string]*monitoring.Node {
	out := map[string]*monitoring.Node{}
	for i, n := range g.nodes.Items {
		if n.Server != nil {
			out[n.Server.ID] = &g.nodes.Items[i]
		}
	}
	return out
}
