package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// Sessions are a cluster type's container sessions (SES-02): a task's
// container and node, from a manager, and a session in the container, on
// the worker of its node.
type Sessions interface {
	// Task answers the task with the ID, as the queries route.
	Task(ctx context.Context, projectID, taskID string) (TaskInfo, error)
	// OpenSession opens a session on the worker, which the caller resolved
	// as the one of the task's node, and returns once its process runs.
	// ctx, which must have a deadline, bounds the session.
	OpenSession(ctx context.Context, workerID string, req SessionRequest) (Session, error)
}

// TaskInfo is a task: its service, its slot, its node, its container's ID,
// empty until it has one, and its states.
type TaskInfo struct {
	ID, ServiceID, ServiceName string
	Slot                       int
	NodeID, ContainerID        string
	State, DesiredState        string
}

// SessionRequest is a session's: the task's container, the command, run as
// it is, with a TTY of the size, or without, as the user and in the
// directory, or the container's own when they're "".
type SessionRequest struct {
	TaskID, ContainerID string
	Command             []string
	TTY                 bool
	User, Workdir       string
	Cols, Rows          int
}

// Session is an open session. Recv and the inputs may run concurrently.
type Session interface {
	// Recv returns the next output, of stdout or stderr: io.EOF once the
	// process exited, whose code ExitCode then returns. The next output
	// is read from the worker only as Recv is called.
	Recv() (stream string, data []byte, err error)
	ExitCode() int
	// Input writes data to the process's stdin; Resize resizes its TTY;
	// CloseInput ends its stdin. Each blocks while the worker takes no
	// more input.
	Input(data []byte) error
	Resize(cols, rows int) error
	CloseInput() error
	// Close ends the session, unless it has ended.
	Close()
}

var (
	// ErrTaskNotFound is a task that the cluster doesn't have, or a task
	// ID that isn't Swarm's.
	ErrTaskNotFound = apperr.New(apperr.NotFound, "task_not_found", "the cluster has no task with the ID")
	// ErrTaskNotRunning is a task that doesn't run, or isn't desired to.
	ErrTaskNotRunning = apperr.New(apperr.Conflict, "task_not_running", "the task isn't running")
	// ErrNoRunningTask is a service without a running task.
	ErrNoRunningTask = apperr.New(apperr.Conflict, "no_running_task", "the service has no running task")
	// ErrWorkerUnavailable is a container-level command whose node no
	// verified worker serves.
	ErrWorkerUnavailable = apperr.New(apperr.Unavailable, "worker_unavailable",
		"no connected worker is verified to run on the node: its worker isn't connected, or a manager doesn't map the "+
			"node to the worker's server")
	// ErrWorkerDisconnected ends a session whose worker's connection
	// dropped.
	ErrWorkerDisconnected = apperr.New(apperr.Unavailable, "worker_disconnected", "the worker's connection dropped")
	// ErrSessionsBusy is a worker that runs as many sessions as it may.
	ErrSessionsBusy = apperr.New(apperr.Unavailable, "worker_unavailable",
		"the worker of the task's node runs as many sessions as it may: end one first")
)

// ValidTaskID reports whether the ID is in Swarm's format: a task is named
// by its full ID, never by a prefix of it.
func ValidTaskID(id string) bool {
	return serviceIDFormat.MatchString(id)
}

// SessionStartTimeout is how long a session waits for its process to
// start, as a query waits for its answer.
var SessionStartTimeout = QueryTimeout

// Task answers the task with the ID, as the queries route.
func (s *Swarm) Task(ctx context.Context, projectID, taskID string) (TaskInfo, error) {
	if !ValidTaskID(taskID) {
		return TaskInfo{}, ErrTaskNotFound
	}
	raw, _, err := s.query(ctx, projectID, protocol.CmdSwarmGetTask, protocol.TaskRequest{TaskID: taskID})
	if errors.Is(err, ErrServiceNotFound) {
		return TaskInfo{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskInfo{}, err
	}
	t, err := decode[protocol.TaskInfo](raw, protocol.CmdSwarmGetTask)
	if err != nil {
		return TaskInfo{}, err
	}
	return TaskInfo{ID: t.ID, ServiceID: t.ServiceID, ServiceName: t.ServiceName, Slot: t.Slot, NodeID: t.NodeID,
		ContainerID: t.ContainerID, State: t.State, DesiredState: t.DesiredState}, nil
}

// OpenSession opens a session on the worker, and returns once its process
// runs: within SessionStartTimeout, or ErrWorkerTimeout.
func (s *Swarm) OpenSession(ctx context.Context, workerID string, req SessionRequest) (Session, error) {
	m, err := s.gw.Mux(workerID, protocol.CmdSwarmContainerSession)
	if err != nil {
		return nil, ErrWorkerUnavailable
	}
	pr := protocol.SessionRequest{TaskID: req.TaskID, ContainerID: req.ContainerID, Command: req.Command, TTY: req.TTY,
		User: req.User, Workdir: req.Workdir}
	if req.TTY {
		pr.Size = &protocol.TermSize{Cols: req.Cols, Rows: req.Rows}
	}
	st, err := mux.Open(ctx, m, protocol.ContainerSession, pr)
	if err != nil {
		return nil, s.sessionError(ctx, workerID, err)
	}
	sess, err := startSession(st, workerID, func(err error) error { return s.sessionError(context.Background(), workerID, err) })
	if err != nil && ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return sess, err
}

// startSession waits for a session's first item, which says that its
// process runs, within SessionStartTimeout, or ErrWorkerTimeout, and
// returns the session, whose errors errOf maps.
func startSession(st *mux.Stream[protocol.SessionOutput, protocol.SessionEnd], workerID string, errOf func(error) error) (Session,
	error) {
	type first struct {
		item protocol.SessionOutput
		err  error
	}
	got := make(chan first, 1)
	go func() {
		item, err := st.Recv()
		got <- first{item, err}
	}()
	timer := time.NewTimer(SessionStartTimeout)
	defer timer.Stop()
	select {
	case f := <-got:
		if f.err == nil && f.item.Started {
			return &streamSession{st: st, errOf: errOf}, nil
		}
		st.Close()
		if f.err == nil || errors.Is(f.err, io.EOF) {
			return nil, fmt.Errorf("orchestrator: the session on the worker %s didn't say that it started", workerID)
		}
		return nil, errOf(f.err)
	case <-timer.C:
		st.Close()
		return nil, ErrWorkerTimeout
	}
}

// sessionError maps a session's error.
func (s *Swarm) sessionError(ctx context.Context, workerID string, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		s.log.Error("a container session failed", "worker_id", workerID, "error", err.Error())
		return fmt.Errorf("orchestrator: the session on the worker %s: %w", workerID, err)
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected:
		return ErrWorkerDisconnected
	case protocol.CodeWorkerUnavailable, protocol.CodeUnsupportedCommand:
		return ErrWorkerUnavailable
	case protocol.CodeBusy:
		return ErrSessionsBusy
	case protocol.CodeNotFound:
		return ErrTaskNotFound
	case protocol.CodeConflict:
		return ErrTaskNotRunning
	case protocol.CodeDeadlineExceeded:
		return ErrWorkerTimeout
	case protocol.CodeDockerError, protocol.CodeDockerUnavailable:
		return clusterUnavailable(pe.Message)
	case protocol.CodeCancelled:
		return context.Canceled
	default:
		s.log.Error("a container session failed", "worker_id", workerID, "code", pe.Code, "error", pe.Message)
		return fmt.Errorf("orchestrator: the session on the worker %s: %w", workerID, pe)
	}
}

// streamSession is a session on a worker: a stream of
// swarm.container_session, or of k8s.exec (K8S-08), whose errors errOf
// maps.
type streamSession struct {
	st    *mux.Stream[protocol.SessionOutput, protocol.SessionEnd]
	errOf func(error) error

	mu   sync.Mutex
	exit int
}

func (ss *streamSession) Recv() (string, []byte, error) {
	item, err := ss.st.Recv()
	if errors.Is(err, io.EOF) {
		end, err := ss.st.End()
		if err != nil {
			return "", nil, err
		}
		ss.mu.Lock()
		ss.exit = end.ExitCode
		ss.mu.Unlock()
		return "", nil, io.EOF
	}
	if err != nil {
		return "", nil, ss.errOf(err)
	}
	return item.Stream, item.Data, nil
}

func (ss *streamSession) ExitCode() int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.exit
}

func (ss *streamSession) Input(data []byte) error {
	return ss.st.Send(protocol.SessionInput{Data: data})
}

func (ss *streamSession) Resize(cols, rows int) error {
	return ss.st.Send(protocol.SessionInput{Resize: &protocol.TermSize{Cols: cols, Rows: rows}})
}

func (ss *streamSession) CloseInput() error {
	return ss.st.Send(protocol.SessionInput{EOF: true})
}

func (ss *streamSession) Close() {
	ss.st.Close()
}
