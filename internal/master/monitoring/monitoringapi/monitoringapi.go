// Package monitoringapi is the HTTP API of the live views of a project's
// cluster (MON-02).
package monitoringapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the views.
const (
	ClusterPath       = api.ProjectPath + "/cluster"
	NodesPath         = ClusterPath + "/nodes"
	ClusterStacksPath = ClusterPath + "/stacks"
	StackServicesPath = api.ProjectPath + "/stacks/{stack_id}/services"
	ServicesPath      = api.ProjectPath + "/services"
	ServicePath       = ServicesPath + "/{service_id}"
	TasksPath         = ServicePath + "/tasks"
)

// Source is the worker whose answer a view is.
type Source struct {
	WorkerID   string `json:"worker_id" doc:"The worker that answered."`
	ServerID   string `json:"server_id" doc:"Its server."`
	ServerName string `json:"server_name" doc:"Its server's name."`
}

func sourceOf(o orchestrator.Observed) Source {
	return Source{WorkerID: o.Source.WorkerID, ServerID: o.Source.ServerID, ServerName: o.Source.ServerName}
}

// ClusterNodeCounts are the nodes, by state.
type ClusterNodeCounts struct {
	Total        int `json:"total"`
	Ready        int `json:"ready"`
	Down         int `json:"down"`
	Disconnected int `json:"disconnected"`
	Unknown      int `json:"unknown"`
}

// ClusterManagers are the managers, by reachability.
type ClusterManagers struct {
	Total       int `json:"total"`
	Reachable   int `json:"reachable"`
	Unreachable int `json:"unreachable"`
}

// ClusterLeader is the leading manager.
type ClusterLeader struct {
	NodeID   string `json:"node_id"`
	Hostname string `json:"hostname"`
}

// ClusterHealth is the cluster's health.
type ClusterHealth struct {
	ClusterID  string            `json:"cluster_id"`
	CreatedAt  *time.Time        `json:"created_at"`
	Nodes      ClusterNodeCounts `json:"nodes"`
	Managers   ClusterManagers   `json:"managers"`
	Leader     *ClusterLeader    `json:"leader" doc:"The leading manager, or null without one."`
	Quorum     bool              `json:"quorum" doc:"Whether more than half of the managers are reachable."`
	Error      *string           `json:"error" doc:"The cluster's message when it can't list its nodes, as without a leader; else null."`
	ObservedAt time.Time         `json:"observed_at" doc:"When the worker answered."`
	Source     Source            `json:"source"`
}

// HealthOf returns the API's form of the cluster's health, for the other
// operations that show it too.
func HealthOf(h orchestrator.ClusterHealth) ClusterHealth {
	out := ClusterHealth{
		ClusterID: h.ClusterID, CreatedAt: h.CreatedAt, Quorum: h.Quorum, Error: h.Error, ObservedAt: h.At,
		Source: sourceOf(h.Observed),
		Nodes: ClusterNodeCounts{Total: h.Nodes.Total, Ready: h.Nodes.Ready, Down: h.Nodes.Down,
			Disconnected: h.Nodes.Disconnected, Unknown: h.Nodes.Unknown},
		Managers: ClusterManagers{Total: h.Managers.Total, Reachable: h.Managers.Reachable, Unreachable: h.Managers.Unreachable},
	}
	if h.Leader != nil {
		out.Leader = &ClusterLeader{NodeID: h.Leader.NodeID, Hostname: h.Leader.Hostname}
	}
	return out
}

// Ref is a server's or a stack definition's ID and name.
type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func refOf(r *monitoring.Ref) *Ref {
	if r == nil {
		return nil
	}
	return &Ref{ID: r.ID, Name: r.Name}
}

// ClusterWorker is a node's server's worker.
type ClusterWorker struct {
	ID        string `json:"id"`
	Connected bool   `json:"connected"`
}

// ClusterPlatform is a node's OS and architecture.
type ClusterPlatform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// ClusterResources are a node's resources, or a service's limit or
// reservation.
type ClusterResources struct {
	NanoCPUs    int64 `json:"nano_cpus"`
	MemoryBytes int64 `json:"memory_bytes"`
}

// ClusterNode is a node of the cluster.
type ClusterNode struct {
	ID            string            `json:"id"`
	Hostname      string            `json:"hostname"`
	Role          string            `json:"role" enum:"manager,worker"`
	Availability  string            `json:"availability"`
	State         string            `json:"state"`
	Message       string            `json:"message"`
	Address       string            `json:"address"`
	EngineVersion string            `json:"engine_version"`
	Platform      ClusterPlatform   `json:"platform"`
	Resources     ClusterResources  `json:"resources"`
	Labels        map[string]string `json:"labels"`
	Leader        bool              `json:"leader"`
	Reachability  *string           `json:"reachability" doc:"A manager's; null for a worker."`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Server        *Ref              `json:"server" doc:"The project's server that the node's labels mylab.project_id and mylab.server_id name; null otherwise. Host names never match."`
	Worker        *ClusterWorker    `json:"worker" doc:"The server's worker, and whether it's connected; null without one."`
}

// ClusterReplicas are a stack's tasks, running and desired.
type ClusterReplicas struct {
	Running uint64 `json:"running" doc:"Its services' running tasks, as each service counts them."`
	Desired uint64 `json:"desired"`
}

// ClusterStack is a stack in the cluster.
type ClusterStack struct {
	Name       string          `json:"name"`
	Services   int             `json:"services"`
	Networks   int             `json:"networks"`
	Configs    int             `json:"configs"`
	Secrets    int             `json:"secrets"`
	Replicas   ClusterReplicas `json:"replicas"`
	Definition *Ref            `json:"definition" doc:"The project's stack of the name, or null."`
	Health     string          `json:"health" enum:"down,degraded,ok,scaled_to_zero,job,empty" doc:"Its worst service's health; empty without a service left."`
}

// StackOf returns the API's form of a stack in the cluster, for the other
// operations that show it too.
func StackOf(st monitoring.Stack) ClusterStack {
	return ClusterStack{
		Name: st.Name, Services: st.Services, Networks: st.Networks, Configs: st.Configs, Secrets: st.Secrets,
		Replicas: ClusterReplicas{Running: st.Running, Desired: st.Desired}, Definition: refOf(st.Definition),
		Health: string(st.Health),
	}
}

// ClusterServiceReplicas are a service's tasks.
type ClusterServiceReplicas struct {
	Running   uint64 `json:"running" doc:"The tasks that run, and that Swarm means to run: their state and desired state are both running, so a task that Swarm stops, as an update does, no longer counts, though it may run until its stop grace period ends. A job's are the running tasks of its current run, whose tasks are meant to complete. A worker older than #245 counts every task whose state is running, as docker service ls does."`
	Desired   uint64 `json:"desired"`
	Completed uint64 `json:"completed"`
}

// ClusterUpdate is a service's latest update.
type ClusterUpdate struct {
	State       string     `json:"state"`
	Message     string     `json:"message"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// ClusterService is a service of the cluster.
type ClusterService struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Stack       *string                `json:"stack" doc:"Its stack's name, or null."`
	Image       string                 `json:"image" doc:"The spec's image, without the digest that pins it, such as registry:5000/whoami:v1.12.0."`
	ImageDigest *string                `json:"image_digest" doc:"The digest that the spec pins, sha256: and 64 lower-case hex characters, which docker stack deploy or docker service update resolved from the registry when the service was deployed. For a multi-platform image, it's the index's: the digest that the registry lists for the tag, which Harbor, Docker Hub and GHCR show, and docker pull <image>@<digest> takes. Null when the image isn't pinned, as when the registry couldn't be reached at deploy time, or the service was created with --no-resolve-image, and when the cluster's worker is older than MON-04."`
	Mode        string                 `json:"mode" enum:"replicated,global,replicated-job,global-job"`
	Replicas    ClusterServiceReplicas `json:"replicas"`
	Update      *ClusterUpdate         `json:"update" doc:"Its latest update, as it is, or null for a service never updated."`
	CreatedAt   time.Time              `json:"created_at"`
	UpdatedAt   time.Time              `json:"updated_at"`
	Health      string                 `json:"health" enum:"down,degraded,ok,scaled_to_zero,job" doc:"ok when the desired tasks run, down when none does, degraded in between; scaled_to_zero when none is desired; job for a job. An update or a rollback that's paused, as a failed update with failure_action pause leaves it, makes it degraded at best, whatever runs: its update says why."`
	Ports       []ClusterPort          `json:"ports" doc:"The ports that it publishes, as Swarm publishes them, those that it chose itself included; empty for none. Null in the lists when the cluster's worker is older than MON-05: unknown, not none."`
	Networks    []string               `json:"networks" doc:"The names of the networks that it's on, or the ID of one without a name; empty for none. Null in the lists when the cluster's worker is older than MON-05: unknown, not none."`
}

// ServiceOf returns the API's form of a service, as the lists show it, for
// the other operations that show it too.
func ServiceOf(s orchestrator.Service, h monitoring.Health) ClusterService {
	out := ClusterService{
		ID: s.ID, Name: s.Name, Stack: s.Stack, Image: s.Image, ImageDigest: s.ImageDigest, Mode: s.Mode,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		Replicas: ClusterServiceReplicas{Running: s.Running, Desired: s.Desired, Completed: s.Completed}, Health: string(h),
		Networks: s.Networks,
	}
	if s.Ports != nil {
		out.Ports = make([]ClusterPort, len(s.Ports))
		for i, p := range s.Ports {
			out.Ports[i] = ClusterPort{Protocol: p.Protocol, TargetPort: p.TargetPort, PublishedPort: p.PublishedPort,
				PublishMode: p.PublishMode}
		}
	}
	if u := s.Update; u != nil {
		out.Update = &ClusterUpdate{State: u.State, Message: u.Message, StartedAt: u.StartedAt, CompletedAt: u.CompletedAt}
	}
	return out
}

// ClusterPort is a published port.
type ClusterPort struct {
	Protocol      string `json:"protocol"`
	TargetPort    uint32 `json:"target_port"`
	PublishedPort uint32 `json:"published_port"`
	PublishMode   string `json:"publish_mode"`
}

// ClusterMount is a service's mount.
type ClusterMount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// ClusterFileRef is a config or a secret that a service mounts.
type ClusterFileRef struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// ClusterServiceResources are a service's limits and reservations.
type ClusterServiceResources struct {
	Limits       *ClusterResources `json:"limits"`
	Reservations *ClusterResources `json:"reservations"`
}

// ClusterRestartPolicy is a service's restart policy.
type ClusterRestartPolicy struct {
	Condition   string  `json:"condition"`
	Delay       *string `json:"delay"`
	MaxAttempts *uint64 `json:"max_attempts"`
	Window      *string `json:"window"`
}

// ClusterUpdateConfig is how a service's updates roll.
type ClusterUpdateConfig struct {
	Parallelism     uint64  `json:"parallelism"`
	Delay           string  `json:"delay"`
	FailureAction   string  `json:"failure_action"`
	Monitor         string  `json:"monitor"`
	MaxFailureRatio float32 `json:"max_failure_ratio"`
	Order           string  `json:"order"`
}

// ClusterServiceDetail is a service, in detail.
type ClusterServiceDetail struct {
	ClusterService
	Mounts              []ClusterMount          `json:"mounts"`
	Configs             []ClusterFileRef        `json:"configs"`
	Secrets             []ClusterFileRef        `json:"secrets"`
	EnvNames            []string                `json:"env_names" doc:"The environment variables' names: never their values."`
	Command             []string                `json:"command"`
	Args                []string                `json:"args"`
	Labels              map[string]string       `json:"labels"`
	Constraints         []string                `json:"constraints"`
	Resources           ClusterServiceResources `json:"resources"`
	RestartPolicy       *ClusterRestartPolicy   `json:"restart_policy"`
	UpdateConfig        *ClusterUpdateConfig    `json:"update_config"`
	Version             uint64                  `json:"version" doc:"The swarm object's version."`
	PreviousImage       *string                 `json:"previous_image" doc:"The previous spec's image, without its digest: what docker service rollback would return to. Null without a previous spec."`
	PreviousImageDigest *string                 `json:"previous_image_digest" doc:"The digest that the previous spec pins, as image_digest. Null without a previous spec, or when its image isn't pinned."`
	ObservedAt          time.Time               `json:"observed_at"`
	Source              Source                  `json:"source"`
}

// ClusterTask is a task of a service.
type ClusterTask struct {
	ID           string    `json:"id" doc:"The task's ID, which its log lines carry as task_id."`
	Slot         int       `json:"slot"`
	NodeID       string    `json:"node_id"`
	NodeHostname string    `json:"node_hostname"`
	ContainerID  string    `json:"container_id"`
	DesiredState string    `json:"desired_state"`
	State        string    `json:"state"`
	Message      string    `json:"message"`
	Error        string    `json:"error"`
	ExitCode     *int      `json:"exit_code"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	ImageDigest  *string   `json:"image_digest" doc:"The digest that the task's own spec pins, which its container was created from: during a rolling update, tasks of the old and the new digest appear. Null when it isn't pinned, or the worker is older than MON-04."`
}

// The lists: one live read each, so next_cursor is always null.
type (
	// ClusterNodeList is the cluster's nodes.
	ClusterNodeList struct {
		Items      []ClusterNode `json:"items" nullable:"false"`
		NextCursor *string       `json:"next_cursor" doc:"Always null: a list is one live read."`
		Truncated  bool          `json:"truncated" doc:"Whether the answer's size limit left items out."`
		ObservedAt time.Time     `json:"observed_at"`
		Source     Source        `json:"source"`
	}
	// ClusterStackList is the stacks in the cluster.
	ClusterStackList struct {
		Items      []ClusterStack `json:"items" nullable:"false"`
		NextCursor *string        `json:"next_cursor"`
		Truncated  bool           `json:"truncated"`
		ObservedAt time.Time      `json:"observed_at"`
		Source     Source         `json:"source"`
	}
	// ClusterServiceList is services.
	ClusterServiceList struct {
		Items      []ClusterService `json:"items" nullable:"false"`
		NextCursor *string          `json:"next_cursor"`
		Truncated  bool             `json:"truncated"`
		ObservedAt time.Time        `json:"observed_at"`
		Source     Source           `json:"source"`
	}
	// ClusterTaskList is a service's tasks.
	ClusterTaskList struct {
		Items      []ClusterTask `json:"items" nullable:"false"`
		NextCursor *string       `json:"next_cursor"`
		Truncated  bool          `json:"truncated"`
		ObservedAt time.Time     `json:"observed_at"`
		Source     Source        `json:"source"`
	}
)

type projectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
}

type stackInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
}

type servicesInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Stack     string `query:"stack" doc:"Only the services labelled with the stack of the name."`
}

type serviceInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServiceID string `path:"service_id" doc:"The service's ID, 25 lower-case letters and digits: never its name."`
}

type tasksInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServiceID string `path:"service_id" doc:"The service's ID."`
	History   bool   `query:"history" doc:"Add the finished tasks that the cluster still keeps."`
}

type (
	clusterOutput  struct{ Body ClusterView }
	nodesOutput    struct{ Body NodesView }
	stacksOutput   struct{ Body ClusterStackList }
	servicesOutput struct{ Body ClusterServiceList }
	serviceOutput  struct{ Body ClusterServiceDetail }
	tasksOutput    struct{ Body ClusterTaskList }
)

// liveDoc is the views' common description.
const liveDoc = " The answer comes from a manager of the cluster, live: a worker of a server whose cluster role is manager, " +
	"connected, with control available, which the master asks within 10 seconds, and asks the next one once after " +
	"not_manager, a dropped connection, busy or an unavailable engine. observed_at says when it answered, and source " +
	"which worker it was. Identical requests of the project within 2 seconds share one answer. Nothing is stored, " +
	"and nothing stored is ever served instead: without a manager, the answer is a 503 cluster_unavailable, with the " +
	"cluster's message in detail when it gave one, such as without a leader; a manager that doesn't answer in time " +
	"is a 504 worker_timeout."

func register[I, O any](a *api.API, id, method, path, summary, doc string, h func(context.Context, *I) (*O, error)) {
	// The cluster's health and its nodes serve both cluster types; the
	// stacks, services and tasks are Swarm's (K8S-01).
	clusterType := api.ClusterSwarm
	if path == ClusterPath || path == NodesPath {
		clusterType = ""
	}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: id, Method: method, Path: path, Summary: summary, Description: doc + liveDoc,
			Tags:   []string{"Cluster"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		},
		Permission:  string(rbac.MonitoringRead),
		ClusterType: clusterType,
	}, h)
}

// RegisterMonitoring registers on a the views of the cluster, which s
// serves.
func RegisterMonitoring(a *api.API, s *monitoring.Service) {
	registerKubernetes(a, s)
	register(a, "get-cluster", http.MethodGet, ClusterPath, "Get the cluster's health",
		"Returns the cluster's health, by the project's cluster type, which cluster_type says. A Swarm cluster's: its "+
			"nodes, by state, its managers, by reachability, its leader, and whether it has a quorum. A Kubernetes "+
			"cluster's (K8S-07): the API server's version, whether myLab supports it, and whether it's ready, its "+
			"nodes by Ready's status and pressure, its control-plane nodes with their etcd members' health where k3s "+
			"gives it, and etcd's; error is the API server's message when it isn't ready. A Kubernetes cluster's "+
			"answer comes from a worker's watch-based caches. A project of a type without a cluster, bare-metal or "+
			"database, is a 422 cluster_type_mismatch.",
		func(ctx context.Context, in *projectInput) (*clusterOutput, error) {
			if kube, err := isKube(ctx, s, in.ProjectID); err != nil || kube {
				if err != nil {
					return nil, err
				}
				h, err := s.KubeCluster(ctx, in.ProjectID)
				if err != nil {
					return nil, err
				}
				return &clusterOutput{Body: ClusterView{Kube: new(KubeClusterOf(h))}}, nil
			}
			h, err := s.Cluster(ctx, in.ProjectID)
			if err != nil {
				return nil, err
			}
			return &clusterOutput{Body: ClusterView{Swarm: &SwarmCluster{ClusterType: string(projects.Swarm), ClusterHealth: HealthOf(h)}}}, nil
		})

	register(a, "list-cluster-nodes", http.MethodGet, NodesPath, "List the cluster's nodes",
		"Lists the cluster's nodes, by the project's cluster type, which cluster_type says: each with the project's "+
			"server that its labels name, and the server's worker. A Kubernetes cluster's nodes (K8S-07), by name, have "+
			"their roles, conditions, versions, capacity, allocatable and taints, and metrics-server's CPU and memory, "+
			"or null, as metrics_error says why; a node that no server names has no_vitals, which says why it has no "+
			"vitals. A project of a type without a cluster is a 422 cluster_type_mismatch.",
		func(ctx context.Context, in *projectInput) (*nodesOutput, error) {
			if kube, err := isKube(ctx, s, in.ProjectID); err != nil || kube {
				if err != nil {
					return nil, err
				}
				l, err := s.KubeNodes(ctx, in.ProjectID)
				if err != nil {
					return nil, err
				}
				return &nodesOutput{Body: NodesView{Kube: new(KubeNodesOf(l))}}, nil
			}
			l, err := s.Nodes(ctx, in.ProjectID)
			if err != nil {
				return nil, err
			}
			out := ClusterNodeList{Items: make([]ClusterNode, len(l.Items)), Truncated: l.Truncated, ObservedAt: l.At,
				Source: sourceOf(l.Observed)}
			for i, n := range l.Items {
				out.Items[i] = ClusterNode{
					ID: n.ID, Hostname: n.Hostname, Role: n.Role, Availability: n.Availability, State: n.State,
					Message: n.Message, Address: n.Address, EngineVersion: n.EngineVersion,
					Platform:  ClusterPlatform{OS: n.OS, Arch: n.Arch},
					Resources: ClusterResources{NanoCPUs: n.NanoCPUs, MemoryBytes: n.MemoryBytes},
					Labels:    n.Labels, Leader: n.Leader, Reachability: n.Reachability, CreatedAt: n.CreatedAt,
					UpdatedAt: n.UpdatedAt, Server: refOf(n.Server),
				}
				if w := n.Worker; w != nil {
					out.Items[i].Worker = &ClusterWorker{ID: w.ID, Connected: w.Connected}
				}
			}
			return &nodesOutput{Body: NodesView{Swarm: &SwarmNodes{ClusterType: string(projects.Swarm), ClusterNodeList: out}}}, nil
		})

	register(a, "list-cluster-stacks", http.MethodGet, ClusterStacksPath, "List the stacks in the cluster",
		"Lists the stacks in the cluster, by name: those that the namespace's label of services, networks, configs "+
			"or secrets names, whether the project defines them or not, each with the project's definition of its "+
			"name, or null, and its health. A stack of which only networks, configs or secrets are left is listed, "+
			"empty; a removed one isn't.",
		func(ctx context.Context, in *projectInput) (*stacksOutput, error) {
			l, err := s.Stacks(ctx, in.ProjectID)
			if err != nil {
				return nil, err
			}
			out := ClusterStackList{Items: make([]ClusterStack, len(l.Items)), Truncated: l.Truncated, ObservedAt: l.At,
				Source: sourceOf(l.Observed)}
			for i, st := range l.Items {
				out.Items[i] = StackOf(st)
			}
			return &stacksOutput{Body: out}, nil
		})

	services := func(l monitoring.Services) *servicesOutput {
		out := ClusterServiceList{Items: make([]ClusterService, len(l.Items)), Truncated: l.Truncated, ObservedAt: l.At,
			Source: sourceOf(l.Observed)}
		for i, svc := range l.Items {
			out.Items[i] = ServiceOf(svc.Service, svc.Health)
		}
		return &servicesOutput{Body: out}
	}
	register(a, "list-stack-services", http.MethodGet, StackServicesPath, "List a stack's services in the cluster",
		"Lists the services of the project's stack in the cluster, by name: none when it isn't in the cluster. A "+
			"stack of another project, or none, is a 404 stack_not_found.",
		func(ctx context.Context, in *stackInput) (*servicesOutput, error) {
			l, err := s.StackServices(ctx, in.ProjectID, in.StackID)
			if err != nil {
				return nil, err
			}
			return services(l), nil
		})
	register(a, "list-cluster-services", http.MethodGet, ServicesPath, "List the cluster's services",
		"Lists every service of the cluster, by name, or those of the stack that ?stack= names, each with its "+
			"health, the ports that it publishes and its networks: which ports of the cluster are taken, and which "+
			"networks a stack can join.",
		func(ctx context.Context, in *servicesInput) (*servicesOutput, error) {
			l, err := s.Services(ctx, in.ProjectID, in.Stack)
			if err != nil {
				return nil, err
			}
			return services(l), nil
		})

	register(a, "get-cluster-service", http.MethodGet, ServicePath, "Get a service of the cluster",
		"Returns the service, in detail: its environment variables' names, never their values, and its command, "+
			"args and labels masked with the project's and the platform's secret values. An ID that isn't Swarm's, 25 lower-case letters "+
			"and digits, such as a name or a prefix of an ID, is a 404 service_not_found, without asking a worker, as "+
			"is a service that the cluster doesn't have.",
		func(ctx context.Context, in *serviceInput) (*serviceOutput, error) {
			d, err := s.Service(ctx, in.ProjectID, in.ServiceID)
			if err != nil {
				return nil, err
			}
			out := ClusterServiceDetail{
				ClusterService: ServiceOf(d.Service, d.Health), EnvNames: d.EnvNames,
				Command: d.Command, Args: d.Args, Labels: d.Labels, Constraints: d.Constraints, Version: d.Version,
				PreviousImage: d.PreviousImage, PreviousImageDigest: d.PreviousImageDigest,
				ObservedAt: d.At, Source: sourceOf(d.Observed), Mounts: []ClusterMount{},
				Configs: []ClusterFileRef{}, Secrets: []ClusterFileRef{},
			}
			for _, m := range d.Mounts {
				out.Mounts = append(out.Mounts, ClusterMount{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
			}
			for _, c := range d.Configs {
				out.Configs = append(out.Configs, ClusterFileRef{Name: c.Name, Target: c.Target})
			}
			for _, sec := range d.Secrets {
				out.Secrets = append(out.Secrets, ClusterFileRef{Name: sec.Name, Target: sec.Target})
			}
			if l := d.Limits; l != nil {
				out.Resources.Limits = &ClusterResources{NanoCPUs: l.NanoCPUs, MemoryBytes: l.MemoryBytes}
			}
			if r := d.Reservations; r != nil {
				out.Resources.Reservations = &ClusterResources{NanoCPUs: r.NanoCPUs, MemoryBytes: r.MemoryBytes}
			}
			if rp := d.RestartPolicy; rp != nil {
				out.RestartPolicy = &ClusterRestartPolicy{Condition: rp.Condition, Delay: rp.Delay, MaxAttempts: rp.MaxAttempts,
					Window: rp.Window}
			}
			if uc := d.UpdateConfig; uc != nil {
				out.UpdateConfig = &ClusterUpdateConfig{Parallelism: uc.Parallelism, Delay: uc.Delay,
					FailureAction: uc.FailureAction, Monitor: uc.Monitor, MaxFailureRatio: uc.MaxFailureRatio, Order: uc.Order}
			}
			return &serviceOutput{Body: out}, nil
		})

	register(a, "list-cluster-service-tasks", http.MethodGet, TasksPath, "List a service's tasks",
		"Lists the service's current tasks, without those whose desired state is shutdown, unless ?history=true "+
			"adds the finished ones that the cluster still keeps: by slot, then newest first within a slot, whatever "+
			"node each ran on; a global service's by node, by its hostname, then newest first. A task's id is the "+
			"task_id of its log lines. An ID that isn't Swarm's is a 404 service_not_found, without asking a worker.",
		func(ctx context.Context, in *tasksInput) (*tasksOutput, error) {
			l, err := s.Tasks(ctx, in.ProjectID, in.ServiceID, in.History)
			if err != nil {
				return nil, err
			}
			out := ClusterTaskList{Items: make([]ClusterTask, len(l.Items)), Truncated: l.Truncated, ObservedAt: l.At,
				Source: sourceOf(l.Observed)}
			for i, t := range l.Items {
				out.Items[i] = ClusterTask{
					ID: t.ID, Slot: t.Slot, NodeID: t.NodeID, NodeHostname: t.NodeHostname, ContainerID: t.ContainerID,
					DesiredState: t.DesiredState, State: t.State, Message: t.Message, Error: t.Error, ExitCode: t.ExitCode,
					CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, ImageDigest: t.ImageDigest,
				}
			}
			return &tasksOutput{Body: out}, nil
		})
}

// isKube reports whether the project's cluster is a Kubernetes cluster,
// once the caller holds monitoring.read in it, whose check comes first, as
// for every view.
func isKube(ctx context.Context, s *monitoring.Service, projectID string) (bool, error) {
	if err := s.CheckRead(ctx, projectID); err != nil {
		return false, err
	}
	ct, err := s.ClusterType(ctx, projectID)
	return ct == projects.Kubernetes, err
}
