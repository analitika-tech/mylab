package orchestrator

import (
	"context"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// Monitor is the orchestrator's read-only operations about a project's
// cluster (MON-02, DESIGN §11): each answers from a live response, which
// nothing keeps, with neutral types that a Kubernetes implementation can
// fill too. Their errors are ErrClusterUnavailable (503), ErrWorkerTimeout
// (504), ErrServiceNotFound (404), or internal ones.
type Monitor interface {
	ClusterHealth(ctx context.Context, projectID string) (ClusterHealth, error)
	Nodes(ctx context.Context, projectID string) (NodeList, error)
	Stacks(ctx context.Context, projectID string) (StackList, error)
	// Services lists the services: every one, or those of the stack with
	// the name, when it's set.
	Services(ctx context.Context, projectID, stack string) (ServiceList, error)
	Service(ctx context.Context, projectID, serviceID string) (ServiceDetail, error)
	// Tasks lists the service's tasks: its working set, and its finished
	// ones too with history.
	Tasks(ctx context.Context, projectID, serviceID string, history bool) (TaskList, error)
}

var (
	// ErrWorkerTimeout is a query that the manager didn't answer within
	// its timeout.
	ErrWorkerTimeout = apperr.New(apperr.Timeout, "worker_timeout",
		"the manager's worker didn't answer within the query's timeout: try again")
	// ErrServiceNotFound is a service that the cluster doesn't have, or a
	// service ID that isn't Swarm's.
	ErrServiceNotFound = apperr.New(apperr.NotFound, "service_not_found", "the cluster has no service with the ID")
)

// clusterUnavailable is ErrClusterUnavailable with the cluster's own
// message, such as Docker's without a leader.
func clusterUnavailable(message string) error {
	return apperr.New(apperr.Unavailable, CodeClusterUnavailable, "the cluster can't answer: "+message)
}

// Observed says when, and from where, a view's response came.
type Observed struct {
	// At is when the worker answered.
	At     time.Time
	Source Target
}

// ClusterHealth is the cluster's health.
type ClusterHealth struct {
	Observed
	ClusterID string
	CreatedAt *time.Time
	Nodes     NodeCounts
	Managers  ManagerCounts
	// Leader is nil without one.
	Leader *Leader
	Quorum bool
	// Error is the cluster's message when it can't list its nodes.
	Error *string
}

// NodeCounts are the nodes, by state.
type NodeCounts struct {
	Total, Ready, Down, Disconnected, Unknown int
}

// ManagerCounts are the managers, by reachability.
type ManagerCounts struct {
	Total, Reachable, Unreachable int
}

// Leader is the leading manager.
type Leader struct {
	NodeID, Hostname string
}

// NodeList is the cluster's nodes.
type NodeList struct {
	Observed
	Items     []Node
	Truncated bool
}

// Node is a node of the cluster.
type Node struct {
	ID, Hostname, Role, Availability, State, Message, Address, EngineVersion string
	OS, Arch                                                                 string
	NanoCPUs, MemoryBytes                                                    int64
	Labels                                                                   map[string]string
	Leader                                                                   bool
	// Reachability is a manager's; nil for a worker.
	Reachability         *string
	CreatedAt, UpdatedAt time.Time
}

// StackList is the stacks in the cluster.
type StackList struct {
	Observed
	Items     []Stack
	Truncated bool
}

// Stack is a stack in the cluster.
type Stack struct {
	Name                                 string
	Services, Networks, Configs, Secrets int
	Running, Desired                     uint64
}

// ServiceList is services.
type ServiceList struct {
	Observed
	Items     []Service
	Truncated bool
}

// Service is a service of the cluster.
type Service struct {
	ID, Name string
	// Stack is nil for a service of no stack.
	Stack *string
	// Image is without its digest; ImageDigest is the digest that the
	// spec pins, or nil when it isn't pinned, or the worker is older than
	// MON-04.
	Image                       string
	ImageDigest                 *string
	Mode                        string
	Running, Desired, Completed uint64
	// Update is nil for a service that was never updated.
	Update               *UpdateStatus
	CreatedAt, UpdatedAt time.Time
	// Ports are the ports that it publishes, and Networks the names of
	// its networks: empty for none, and nil when they're unknown, as in
	// the lists of a worker older than MON-05.
	Ports    []Port
	Networks []string
}

// UpdateStatus is a service's latest update.
type UpdateStatus struct {
	State, Message         string
	StartedAt, CompletedAt *time.Time
}

// ServiceDetail is a service, in detail, without its environment's values.
type ServiceDetail struct {
	Observed
	Service
	Mounts                  []Mount
	Configs, Secrets        []FileRef
	EnvNames, Command, Args []string
	Labels                  map[string]string
	Constraints             []string
	Limits, Reservations    *Resources
	RestartPolicy           *RestartPolicy
	UpdateConfig            *UpdateConfig
	Version                 uint64
	// PreviousImage and PreviousImageDigest are the previous spec's: nil
	// without one.
	PreviousImage, PreviousImageDigest *string
}

// Port is a published port.
type Port struct {
	Protocol                  string
	TargetPort, PublishedPort uint32
	PublishMode               string
}

// Mount is a service's mount.
type Mount struct {
	Type, Source, Target string
	ReadOnly             bool
}

// FileRef is a mounted config or secret.
type FileRef struct {
	Name, Target string
}

// Resources are a limit or a reservation.
type Resources struct {
	NanoCPUs, MemoryBytes int64
}

// RestartPolicy is a service's restart policy.
type RestartPolicy struct {
	Condition     string
	Delay, Window *string
	MaxAttempts   *uint64
}

// UpdateConfig is how a service's updates roll.
type UpdateConfig struct {
	Parallelism                          uint64
	Delay, FailureAction, Monitor, Order string
	MaxFailureRatio                      float32
}

// TaskList is a service's tasks.
type TaskList struct {
	Observed
	Items     []Task
	Truncated bool
}

// Task is a task of a service.
type Task struct {
	ID                                                                     string
	Slot                                                                   int
	NodeID, NodeHostname, ContainerID, DesiredState, State, Message, Error string
	ExitCode                                                               *int
	CreatedAt, UpdatedAt                                                   time.Time
	// ImageDigest is the digest that the task's spec pins, or nil.
	ImageDigest *string
}
