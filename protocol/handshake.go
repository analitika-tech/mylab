package protocol

// Hello is the payload of the hello event, which the worker sends first,
// within 10s of connecting (DESIGN §9.1).
type Hello struct {
	// WorkerVersion is the worker's SemVer version, such as 1.4.0.
	WorkerVersion string `json:"worker_version"`
	// ProtocolVersions are the protocol versions that the worker speaks.
	ProtocolVersions []int `json:"protocol_versions"`
	// Capabilities are the commands that the worker serves.
	Capabilities []string `json:"capabilities"`
	Facts        Facts    `json:"facts"`
}

// Facts describe the worker's host (DESIGN §9.4).
type Facts struct {
	Hostname string `json:"hostname"`
	// OS and Arch are Go's names, such as linux and amd64.
	OS   string `json:"os"`
	Arch string `json:"arch"`
	// MachineID is the SHA-256 of the host's /etc/machine-id, in
	// lower-case hex, which the master binds to one active worker (WRK-08):
	// never the raw ID, a stable identifier of the host that other software
	// uses too. A worker older than WRK-08, or one on a host without a
	// machine ID, leaves it empty.
	MachineID string `json:"machine_id"`
	// Docker is the state of the host's Docker engine (WRK-08), empty from
	// an older worker.
	Docker DockerFacts `json:"docker"`
	// EngineID is the Docker engine's ID, which the master binds to one
	// worker, of one project.
	EngineID         string `json:"engine_id"`
	EngineVersion    string `json:"engine_version"`
	DockerCLIVersion string `json:"docker_cli_version"`
	// Swarm is empty unless Docker's state is ready.
	Swarm SwarmFacts `json:"swarm"`
	// Kubernetes is the cluster that the worker's credentials reach
	// (K8S-03), empty from an older worker.
	Kubernetes KubernetesFacts `json:"kubernetes"`
}

// The states of a host's Docker engine (WRK-08): absent, without the
// engine's socket or the docker CLI; unreachable, with both, but an engine
// that doesn't answer; ready.
const (
	DockerAbsent      = "absent"
	DockerUnreachable = "unreachable"
	DockerReady       = "ready"
)

// DockerFacts are the state of the host's Docker engine.
type DockerFacts struct {
	// State is DockerAbsent, DockerUnreachable or DockerReady; empty from
	// a worker older than WRK-08.
	State string `json:"state"`
	// AccessDenied reports an unreachable engine whose socket refuses the
	// worker's user, which isn't in the group docker: the engine may well
	// answer others. False from an older worker, which doesn't say.
	AccessDenied bool `json:"access_denied,omitempty"`
}

// SwarmFacts are what the host's Docker engine says about its swarm.
type SwarmFacts struct {
	// State is the engine's local node state: inactive, pending, active,
	// error or locked.
	State string `json:"state"`
	// NodeID and ClusterID are empty outside a swarm, and ClusterID on a
	// worker node.
	NodeID    string `json:"node_id"`
	ClusterID string `json:"cluster_id"`
	IsManager bool   `json:"is_manager"`
	// ControlAvailable reports whether the node is a manager that can
	// serve the swarm's API.
	ControlAvailable bool `json:"control_available"`
}

// Welcome is the payload of the welcome event, the master's answer to
// hello.
type Welcome struct {
	// ProtocolVersion is the protocol version that the connection speaks.
	ProtocolVersion int    `json:"protocol_version"`
	MasterVersion   string `json:"master_version"`
	WorkerID        string `json:"worker_id"`
	ServerID        string `json:"server_id"`
	ProjectID       string `json:"project_id"`
	// ClusterType is the project's type, such as bare-metal, which decides
	// the commands that the worker serves (ServesProject); empty from an
	// older master.
	ClusterType string `json:"cluster_type,omitempty"`
	// TelemetryIntervalMS is how often the worker reports the host's
	// vitals, in milliseconds.
	TelemetryIntervalMS int64  `json:"telemetry_interval_ms"`
	Limits              Limits `json:"limits"`
}

// Limits are the limits of a connection, which both sides apply (DESIGN
// §9.1, §9.3).
type Limits struct {
	// MaxConcurrentRequests is how many requests a worker serves at once:
	// it answers the others busy.
	MaxConcurrentRequests int `json:"max_concurrent_requests"`
	// MaxMessageBytes is the size of the largest frame, encoded.
	MaxMessageBytes int `json:"max_message_bytes"`
	// MaxStreamPayloadBytes is the size of the largest payload of a stream
	// frame, or of an input frame.
	MaxStreamPayloadBytes int `json:"max_stream_payload_bytes"`
	// InitialCredits is how many items a stream, and how much input, may
	// send before the other side grants more.
	InitialCredits int `json:"initial_credits"`
}

// DefaultLimits are the limits of version 1.
var DefaultLimits = Limits{
	MaxConcurrentRequests: 64,
	MaxMessageBytes:       1 << 20,
	MaxStreamPayloadBytes: 64 << 10,
	InitialCredits:        16,
}

// The rules of credits (DESIGN §9.3).
const (
	// CreditBatch is how many credits a side grants at once, as it
	// consumes items or input.
	CreditBatch = 8
	// MaxCredits is the most credits that may be outstanding on a stream,
	// or its input: a credit frame that grants more is a protocol error.
	MaxCredits = 1024
)
