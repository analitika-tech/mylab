package protocol

import "time"

// ServiceLogs streams a service's log lines from a manager (LOG-01): those
// that the nodes' logging drivers keep, and, with follow, the new ones
// until the stream is cancelled or the service goes. The first item has
// no lines: it says that the checks passed, and the stream started.
var ServiceLogs = Streaming[ServiceLogsRequest, LogBatch, LogsEnd]{Name: CmdSwarmServiceLogs}

// The streams of a log line.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	// StreamTTY is the one raw stream of a service with a TTY.
	StreamTTY = "tty"
)

// ServiceLogsRequest is the request of swarm.service_logs.
type ServiceLogsRequest struct {
	// ServiceID is the service's ID, in Swarm's format.
	ServiceID string `json:"service_id"`
	// Tail is how many of the latest lines, or null for all.
	Tail *int `json:"tail"`
	// Since and Until bound the lines' times, or are null.
	Since *time.Time `json:"since"`
	Until *time.Time `json:"until"`
	// Follow streams the new lines too.
	Follow bool `json:"follow"`
	// Streams are stdout, stderr or both.
	Streams []string `json:"streams"`
}

// LogBatch is an item of swarm.service_logs: lines, in order, and, from
// LOG-03, the parts of the logs that the stream doesn't have, each once.
// A batch of warnings has no lines; an older master skips it.
type LogBatch struct {
	Lines    []LogLine    `json:"lines"`
	Warnings []LogWarning `json:"warnings,omitempty"`
}

// The reasons of a LogWarning (LOG-03).
const (
	// LogNodeUnavailable is a node that Docker says it can't reach: "node
	// <id> is not available", or "disconnected unexpectedly".
	LogNodeUnavailable = "node_unavailable"
	// LogTimedOut is a node whose part Docker didn't send within
	// LogPartTimeout, or a probe's 5 s, without ending it.
	LogTimedOut = "timed_out"
	// LogDockerWarning is another warning of Docker's about the logs.
	LogDockerWarning = "docker_warning"
	// LogTailTruncated is the earliest lines of a tail with until, which
	// the worker left out, since it holds at most so many bytes of the
	// latest lines before until (#257).
	LogTailTruncated = "tail_truncated"
)

// LogTailBytes is how much of the latest lines before until a stream's
// tail with until holds on the worker, at most (#257): Docker takes a tail
// before until, so the worker asks it for every line, and keeps the latest
// itself.
const LogTailBytes = 8 << 20

// LogPartTimeout is how long a stream that doesn't follow waits for
// Docker's next message, while it waits for nothing else, before it ends
// without the parts that didn't come (LOG-03).
const LogPartTimeout = 20 * time.Second

// LogWarning is a part of a service's logs that the stream doesn't have
// (LOG-03): a node's, whose tasks the stream covers, which the manager's
// engine couldn't serve, or a warning of Docker's, which names no node.
// NodeHostname is "" when the manager doesn't know the node.
type LogWarning struct {
	NodeID       string    `json:"node_id"`
	NodeHostname string    `json:"node_hostname"`
	Tasks        []LogTask `json:"tasks"`
	Reason       string    `json:"reason"`
	Message      string    `json:"message"`
}

// LogTask is a task of a LogWarning's node: its ID, and its container's
// full ID, empty until it has one.
type LogTask struct {
	ID          string `json:"id"`
	ContainerID string `json:"container_id"`
}

// LogLine is a log line, or a piece of one: a line longer than 16 KiB
// comes in pieces, all but the last partial.
type LogLine struct {
	TS      time.Time `json:"ts"`
	Stream  string    `json:"stream"`
	TaskID  string    `json:"task_id"`
	NodeID  string    `json:"node_id"`
	Text    string    `json:"text"`
	Partial bool      `json:"partial"`
	// Pod and Container are a workload's line's (K8S-08); empty
	// otherwise.
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
}

// TaskLogs streams the log lines of a task's container from the worker of
// the task's node, which reads them from its own engine (LOG-03): the
// master asks for them when the manager's engine couldn't serve that
// node's part of a service's logs. Its items and its end are
// swarm.service_logs', each line with the task's and the node's IDs.
var TaskLogs = Streaming[TaskLogsRequest, LogBatch, LogsEnd]{Name: CmdSwarmTaskLogs}

// TaskLogsRequest is the request of swarm.task_logs: the task, its
// container's full ID, which must have the task's label, and
// swarm.service_logs' options.
type TaskLogsRequest struct {
	TaskID      string     `json:"task_id"`
	ContainerID string     `json:"container_id"`
	Tail        *int       `json:"tail"`
	Since       *time.Time `json:"since"`
	Until       *time.Time `json:"until"`
	Follow      bool       `json:"follow"`
	Streams     []string   `json:"streams"`
}

// LogsEnd is the end of swarm.service_logs: the lines and the bytes of
// text that it sent.
type LogsEnd struct {
	Lines int64 `json:"lines"`
	Bytes int64 `json:"bytes"`
}
