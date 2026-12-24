package protocol

import "time"

// The read-only commands about a manager's swarm (MON-01, DESIGN §9.4):
// each reads the Docker API when it's called, and its answer is never
// stored. Their requests carry only names and IDs.
var (
	// GetClusterHealth answers the swarm's nodes and managers, by state,
	// and its leader.
	GetClusterHealth = Unary[Empty, ClusterHealth]{Name: CmdSwarmGetClusterHealth}
	// ListNodes lists the swarm's nodes.
	ListNodes = Unary[Empty, NodeList]{Name: CmdSwarmListNodes}
	// ListStacks lists the stacks: the namespaces of the labels of the
	// services, networks, configs and secrets.
	ListStacks = Unary[Empty, StackList]{Name: CmdSwarmListStacks}
	// ListServices lists every service.
	ListServices = Unary[Empty, ServiceList]{Name: CmdSwarmListServices}
	// ListStackServices lists the services of a stack.
	ListStackServices = Unary[StackRequest, ServiceList]{Name: CmdSwarmListStackServices}
	// GetService answers a service, in detail.
	GetService = Unary[ServiceRequest, ServiceDetail]{Name: CmdSwarmGetService}
	// ListServiceTasks lists a service's tasks.
	ListServiceTasks = Unary[ServiceTasksRequest, TaskList]{Name: CmdSwarmListServiceTasks}
)

// Empty is the request of a command that takes nothing.
type Empty struct{}

// StackRequest names a stack: a label com.docker.stack.namespace's value,
// of 1 to 63 letters, digits, and _ . -, starting with a letter or a
// digit, so that stacks deployed outside my-lab can be queried too.
type StackRequest struct {
	Stack string `json:"stack"`
}

// ServiceRequest names a service by its ID, 25 lower-case letters and
// digits: never by its name, or a prefix of its ID.
type ServiceRequest struct {
	ServiceID string `json:"service_id"`
}

// ServiceTasksRequest names a service, and whether its finished tasks,
// which the swarm still keeps, are wanted too.
type ServiceTasksRequest struct {
	ServiceID      string `json:"service_id"`
	IncludeHistory bool   `json:"include_history"`
}

// ClusterHealth is the swarm's health, as its nodes say now.
type ClusterHealth struct {
	ClusterID string     `json:"cluster_id"`
	CreatedAt *time.Time `json:"created_at"`
	Nodes     NodeCounts `json:"nodes"`
	Managers  Managers   `json:"managers"`
	// Leader is the leading manager, or null without one.
	Leader *Leader `json:"leader"`
	// Quorum is whether more than half of the managers are reachable.
	Quorum bool `json:"quorum"`
	// Error is Docker's message when the nodes can't be listed, as
	// without a leader; null otherwise.
	Error *string `json:"error"`
}

// NodeCounts are the swarm's nodes, by state.
type NodeCounts struct {
	Total        int `json:"total"`
	Ready        int `json:"ready"`
	Down         int `json:"down"`
	Disconnected int `json:"disconnected"`
	Unknown      int `json:"unknown"`
}

// Managers are the swarm's managers, by reachability.
type Managers struct {
	Total       int `json:"total"`
	Reachable   int `json:"reachable"`
	Unreachable int `json:"unreachable"`
}

// Leader is the swarm's leading manager.
type Leader struct {
	NodeID   string `json:"node_id"`
	Hostname string `json:"hostname"`
}

// NodeList is the swarm's nodes. Truncated says that the answer's size
// limit left some out.
type NodeList struct {
	Items     []Node `json:"items"`
	Truncated bool   `json:"truncated"`
}

// Node is a node of the swarm.
type Node struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
	// Role is manager or worker; Availability active, pause or drain;
	// State unknown, down, ready or disconnected.
	Role          string            `json:"role"`
	Availability  string            `json:"availability"`
	State         string            `json:"state"`
	Message       string            `json:"message"`
	Address       string            `json:"address"`
	EngineVersion string            `json:"engine_version"`
	Platform      Platform          `json:"platform"`
	Resources     Resources         `json:"resources"`
	Labels        map[string]string `json:"labels"`
	// Leader and Reachability are a manager's; false and null for a
	// worker.
	Leader       bool      `json:"leader"`
	Reachability *string   `json:"reachability"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Platform is a node's OS, and its architecture, in Go's names.
type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// Resources are a node's, or a limit or a reservation of a service's.
type Resources struct {
	NanoCPUs    int64 `json:"nano_cpus"`
	MemoryBytes int64 `json:"memory_bytes"`
}

// StackList is the stacks.
type StackList struct {
	Items     []Stack `json:"items"`
	Truncated bool    `json:"truncated"`
}

// Stack is a stack in the swarm: what has its namespace's label. One whose
// services are gone, but whose networks or secrets remain, is a stack too.
type Stack struct {
	Name     string   `json:"name"`
	Services int      `json:"services"`
	Networks int      `json:"networks"`
	Configs  int      `json:"configs"`
	Secrets  int      `json:"secrets"`
	Replicas Replicas `json:"replicas"`
}

// Replicas are a stack's tasks, running and desired, running counted as
// each service's are (ServiceReplicas).
type Replicas struct {
	Running uint64 `json:"running"`
	Desired uint64 `json:"desired"`
}

// ServiceList is services: every one, or a stack's.
type ServiceList struct {
	Items     []Service `json:"items"`
	Truncated bool      `json:"truncated"`
}

// Service is a service of the swarm.
type Service struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Stack is its namespace's label, or null.
	Stack *string `json:"stack"`
	// Image is the spec's image, without the digest that pins it.
	Image string `json:"image"`
	// ImageDigest is the digest that the spec pins, sha256: and 64
	// lower-case hex characters, which docker stack deploy or docker
	// service update resolved from the registry: for a multi-platform
	// image, the index's. Null when the image isn't pinned, or what
	// follows its @ isn't such a digest. A worker older than MON-04,
	// 0.1.0-dev.98, leaves it out, as its since tag says (INV-03).
	ImageDigest *string `json:"image_digest" since:"0.1.0-dev.98"`
	// Mode is replicated, global, replicated-job or global-job.
	Mode     string          `json:"mode"`
	Replicas ServiceReplicas `json:"replicas"`
	// Update is its latest update's status, or null for a service that
	// was never updated.
	Update    *UpdateStatus `json:"update"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	// Ports are the ports that its endpoint publishes, those that Swarm
	// chose included, and Networks the names of the networks that it's
	// on, or the ID of one without a name. Both are empty for none. In
	// the lists, a worker older than MON-05, 0.1.0-dev.117, leaves them
	// out, which is null: unknown, not none, as their since tags say
	// (INV-03). The detail has them from every worker.
	Ports    []Port   `json:"ports" since:"0.1.0-dev.117"`
	Networks []string `json:"networks" since:"0.1.0-dev.117"`
}

// ServiceReplicas are a service's tasks: running, desired, and completed,
// for a job. Running are the tasks whose state and desired state are both
// running, not Docker's ServiceStatus.RunningTasks, which counts a task
// that Swarm stops until it has exited (#245); a job's are Docker's, of its
// current iteration. A worker older than #245 sends Docker's.
type ServiceReplicas struct {
	Running   uint64 `json:"running"`
	Desired   uint64 `json:"desired"`
	Completed uint64 `json:"completed"`
}

// UpdateStatus is a service's latest update.
type UpdateStatus struct {
	State       string     `json:"state"`
	Message     string     `json:"message"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// ServiceDetail is a service, in detail. Its environment variables are
// their names only, never their values.
type ServiceDetail struct {
	Service
	Mounts        []Mount           `json:"mounts"`
	Configs       []FileRef         `json:"configs"`
	Secrets       []FileRef         `json:"secrets"`
	EnvNames      []string          `json:"env_names"`
	Command       []string          `json:"command"`
	Args          []string          `json:"args"`
	Labels        map[string]string `json:"labels"`
	Constraints   []string          `json:"constraints"`
	Resources     ServiceResources  `json:"resources"`
	RestartPolicy *RestartPolicy    `json:"restart_policy"`
	UpdateConfig  *UpdateConfig     `json:"update_config"`
	// Version is the swarm object's version.
	Version uint64 `json:"version"`
	// PreviousImage and PreviousImageDigest are the previous spec's, as
	// Image and ImageDigest are the spec's: what docker service rollback
	// would return to. Null without a previous spec; a worker older than
	// MON-04 leaves them out.
	PreviousImage       *string `json:"previous_image"`
	PreviousImageDigest *string `json:"previous_image_digest"`
}

// Port is a port that a service publishes.
type Port struct {
	Protocol      string `json:"protocol"`
	TargetPort    uint32 `json:"target_port"`
	PublishedPort uint32 `json:"published_port"`
	PublishMode   string `json:"publish_mode"`
}

// Mount is a service's mount.
type Mount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// FileRef is a config or a secret that a service mounts: its name, and
// the file's.
type FileRef struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// ServiceResources are a service's limits and reservations, null when it
// has none.
type ServiceResources struct {
	Limits       *Resources `json:"limits"`
	Reservations *Resources `json:"reservations"`
}

// RestartPolicy is a service's restart policy. Its durations are Go's,
// such as 5s.
type RestartPolicy struct {
	Condition   string  `json:"condition"`
	Delay       *string `json:"delay"`
	MaxAttempts *uint64 `json:"max_attempts"`
	Window      *string `json:"window"`
}

// UpdateConfig is how a service's updates roll. Its durations are Go's.
type UpdateConfig struct {
	Parallelism     uint64  `json:"parallelism"`
	Delay           string  `json:"delay"`
	FailureAction   string  `json:"failure_action"`
	Monitor         string  `json:"monitor"`
	MaxFailureRatio float32 `json:"max_failure_ratio"`
	Order           string  `json:"order"`
}

// TaskList is a service's tasks.
type TaskList struct {
	Items     []Task `json:"items"`
	Truncated bool   `json:"truncated"`
}

// Task is a task of a service.
type Task struct {
	ID string `json:"id"`
	// Slot is a replicated service's; 0 for a global one's.
	Slot         int    `json:"slot"`
	NodeID       string `json:"node_id"`
	NodeHostname string `json:"node_hostname"`
	ContainerID  string `json:"container_id"`
	DesiredState string `json:"desired_state"`
	State        string `json:"state"`
	Message      string `json:"message"`
	Error        string `json:"error"`
	// ExitCode is the container's, or null without one.
	ExitCode  *int      `json:"exit_code"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ImageDigest is the digest that the task's own spec pins, which its
	// container was created from, as Service's: during a rolling update,
	// tasks of both digests appear. A worker older than MON-04 leaves it
	// out.
	ImageDigest *string `json:"image_digest"`
}
