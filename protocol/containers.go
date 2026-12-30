package protocol

import "time"

// The commands of a server's containers without an orchestrator (DESIGN
// §9.4): a bare-metal project's workers list their engine's containers,
// stream the logs of one, restart one that runs, and run an exec in one.
// There's none that creates, starts, stops, changes or removes a
// container, on purpose: myLab doesn't do that in a bare-metal project.
//
// What they answer comes from the containers, whose names, labels, images
// and logs anyone who runs one chooses: it's untrusted text.
var (
	// ListContainers answers every container of the engine, stopped ones
	// included.
	ListContainers = Unary[Empty, ContainerList]{Name: CmdDockerListContainers}
	// ContainerLogs streams a container's log lines, as TaskLogs streams a
	// task's: its first item, without lines, says that the checks passed.
	ContainerLogs = Streaming[ContainerLogsRequest, LogBatch, LogsEnd]{Name: CmdDockerContainerLogs}
	// RestartContainer restarts a running container, as docker restart
	// does, and answers it once it runs again.
	RestartContainer = Unary[ContainerRequest, Container]{Name: CmdDockerRestartContainer}
	// DockerSession runs an exec in a running container, as
	// ContainerSession does in a task's.
	DockerSession = Streaming[SessionRequest, SessionOutput, SessionEnd]{Name: CmdDockerContainerSession}
)

// The bounds of a listed container's text, which a container's author
// chooses: what's longer is cut.
const (
	MaxContainerText  = 512
	MaxContainerPorts = 32
)

// ContainerList is an engine's containers, by Compose project, service and
// name. Truncated says that some were left out, for the answer to fit a
// message.
type ContainerList struct {
	Items     []Container `json:"items"`
	Truncated bool        `json:"truncated"`
}

// Container is a container, without its environment, its command, its
// mounts or its labels, which may hold secrets, but the two that say which
// Compose project and service it is.
type Container struct {
	// ID is its full ID, 64 hex digits.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Image is the image's reference that it was created with.
	Image string `json:"image"`
	// State is Docker's: created, running, paused, restarting, removing,
	// exited or dead. Health is its health check's: starting, healthy or
	// unhealthy, or empty without one.
	State  string `json:"state"`
	Health string `json:"health"`
	// ExitCode is its last process's, null while it runs, or before it
	// ever did.
	ExitCode *int            `json:"exit_code"`
	Ports    []ContainerPort `json:"ports"`
	// RestartCount is how often Docker restarted it by its restart policy;
	// null when the engine didn't say. A restart that someone asks for
	// isn't counted.
	RestartCount *int `json:"restart_count"`
	// CreatedAt is when it was created; StartedAt when it last started,
	// and FinishedAt when it last ended, or null.
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	// ComposeProject and ComposeService are what docker compose labelled
	// it with; empty for a container of docker run.
	ComposeProject string `json:"compose_project"`
	ComposeService string `json:"compose_service"`
}

// ContainerPort is a port of a container, published on the host's address
// and port, or only exposed, without them.
type ContainerPort struct {
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// ContainerRequest names a container by its full ID: never by its name, or
// by a prefix of its ID.
type ContainerRequest struct {
	ContainerID string `json:"container_id"`
}

// ContainerLogsRequest is the request of docker.container_logs: the
// container's full ID, and swarm.service_logs' options.
type ContainerLogsRequest struct {
	ContainerID string     `json:"container_id"`
	Tail        *int       `json:"tail"`
	Since       *time.Time `json:"since"`
	Until       *time.Time `json:"until"`
	Follow      bool       `json:"follow"`
	Streams     []string   `json:"streams"`
}
