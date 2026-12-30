package protocol

// The commands of container sessions (SES-01, DESIGN §9.4): a manager
// answers which node and container run a task, and the worker on that node
// runs an exec in the container, whose input, output, resizes and exit code
// one bidirectional stream carries.
var (
	// GetTask answers a task: its service, slot, node and container.
	GetTask = Unary[TaskRequest, TaskInfo]{Name: CmdSwarmGetTask}
	// ContainerSession runs an exec in a running Swarm task container:
	// its input comes as SessionInput, its output as SessionOutput items,
	// the first of which says that it started, and its end is its exit
	// code.
	ContainerSession = Streaming[SessionRequest, SessionOutput, SessionEnd]{Name: CmdSwarmContainerSession}
)

// The limits of a container session's command, and of its data.
const (
	// MaxSessionArgs is how many strings a command has at most, each of at
	// most MaxSessionArgBytes, and MaxSessionCommandBytes in all.
	MaxSessionArgs         = 64
	MaxSessionArgBytes     = 4 << 10
	MaxSessionCommandBytes = 16 << 10
	// MaxSessionData is the most data, decoded, of an input or an output
	// item: base64 keeps it within the stream payload's 64 KiB.
	MaxSessionData = 32 << 10
	// MaxTermSize is the most columns, and rows, of a session's TTY.
	MaxTermSize = 1000
)

// TaskRequest names a task by its ID, 25 lower-case letters and digits:
// never by a prefix of it.
type TaskRequest struct {
	TaskID string `json:"task_id"`
}

// TaskInfo is a task: its service, its slot, a replicated service's, or 0,
// the node that it's assigned to, its container's ID, empty until it has
// one, and its states.
type TaskInfo struct {
	ID           string `json:"id"`
	ServiceID    string `json:"service_id"`
	ServiceName  string `json:"service_name"`
	Slot         int    `json:"slot"`
	NodeID       string `json:"node_id"`
	ContainerID  string `json:"container_id"`
	State        string `json:"state"`
	DesiredState string `json:"desired_state"`
}

// TermSize is a TTY's size.
type TermSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// SessionRequest asks for a session in the container of the task: the
// container's full ID, an argv that Docker runs as it is, never through a
// shell, with a TTY or without, as the user and in the directory, or the
// container's own when they're empty, and, with a TTY, its size. A
// docker.container_session names no task: its TaskID is empty.
type SessionRequest struct {
	TaskID      string    `json:"task_id,omitempty"`
	ContainerID string    `json:"container_id"`
	Command     []string  `json:"command"`
	TTY         bool      `json:"tty"`
	User        string    `json:"user,omitempty"`
	Workdir     string    `json:"workdir,omitempty"`
	Size        *TermSize `json:"size,omitempty"`
}

// SessionInput is an input of a session: data for its stdin, base64 in
// JSON, a resize of its TTY, or the end of its stdin.
type SessionInput struct {
	Data   []byte    `json:"data,omitempty"`
	Resize *TermSize `json:"resize,omitempty"`
	EOF    bool      `json:"eof,omitempty"`
}

// The streams of a session's output: a TTY's is all stdout.
const (
	SessionStdout = "stdout"
	SessionStderr = "stderr"
)

// SessionOutput is an item of a session: the first says that it started;
// each other is a read of its output, of a stream, base64 in JSON.
type SessionOutput struct {
	Started bool   `json:"started,omitempty"`
	Stream  string `json:"stream,omitempty"`
	Data    []byte `json:"data,omitempty"`
}

// SessionEnd is a session's end: its process's exit code.
type SessionEnd struct {
	ExitCode int `json:"exit_code"`
}

// CheckSessionCommand checks a session's command, and its TTY: 1 to
// MaxSessionArgs strings, each of at most MaxSessionArgBytes and
// MaxSessionCommandBytes in all, and a size with a TTY only, which
// CheckTermSize checks. Its errors are bad_request.
func CheckSessionCommand(command []string, tty bool, size *TermSize) error {
	bad := func(format string, args ...any) error {
		return Errorf(CodeBadRequest, format, args...)
	}
	if n := len(command); n < 1 || n > MaxSessionArgs {
		return bad("the command has %d strings: it has 1 to %d", n, MaxSessionArgs)
	}
	total := 0
	for _, a := range command {
		if len(a) > MaxSessionArgBytes {
			return bad("a string of the command is over %d bytes", MaxSessionArgBytes)
		}
		total += len(a)
	}
	if total > MaxSessionCommandBytes {
		return bad("the command is over %d bytes", MaxSessionCommandBytes)
	}
	switch {
	case tty && size == nil:
		return bad("a session with a TTY needs its size")
	case !tty && size != nil:
		return bad("only a session with a TTY has a size")
	case size != nil:
		return CheckTermSize(*size)
	}
	return nil
}

// CheckTermSize checks a TTY's size: 1 to MaxTermSize columns and rows.
func CheckTermSize(s TermSize) error {
	if s.Cols < 1 || s.Cols > MaxTermSize || s.Rows < 1 || s.Rows > MaxTermSize {
		return Errorf(CodeBadRequest, "the size %dx%d isn't 1 to %d columns and rows", s.Cols, s.Rows, MaxTermSize)
	}
	return nil
}
