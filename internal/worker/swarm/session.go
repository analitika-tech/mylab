package swarm

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The container sessions' limits (SES-01).
const (
	// MaxSessions is how many sessions a worker runs at once.
	MaxSessions = 16
	// lingerCheck is how long after a session's end the worker checks
	// whether its exec still runs: Docker can't stop an exec.
	lingerCheck = 2 * time.Second
	// exitWait is how long the worker waits for an exec's exit code once
	// its output ended.
	exitWait = 2 * time.Second
)

// TaskLabel is the label of a Swarm task's container that names its task.
const TaskLabel = "com.docker.swarm.task.id"

// containerID is a container's full ID: a session never names one by a
// prefix, or by its name.
var containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sessionCommands are swarm.get_task and swarm.container_session.
func (d *Driver) sessionCommands() []driver.Command {
	return []driver.Command{
		query(d, protocol.GetTask, d.getTask),
		{Name: protocol.CmdSwarmContainerSession, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.ContainerSession, d.containerSession)
		}},
	}
}

// getTask answers the task with the ID: its service, slot, node and
// container. Its ID must be the request's, so that a prefix never selects
// a task.
func (d *Driver) getTask(ctx context.Context, req protocol.TaskRequest, _ system.Info) (protocol.TaskInfo, error) {
	if !serviceID.MatchString(req.TaskID) {
		return protocol.TaskInfo{}, protocol.Errorf(protocol.CodeBadRequest,
			"the task ID %q isn't 25 lower-case letters and digits", req.TaskID)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.TaskInspect(ctx, req.TaskID, client.TaskInspectOptions{})
	if cerrdefs.IsNotFound(err) || err == nil && res.Task.ID != req.TaskID {
		return protocol.TaskInfo{}, protocol.Errorf(protocol.CodeNotFound, "no task has the ID %s", req.TaskID)
	}
	if err != nil {
		return protocol.TaskInfo{}, dockerError(err)
	}
	t := res.Task
	info := protocol.TaskInfo{ID: t.ID, ServiceID: t.ServiceID, Slot: t.Slot, NodeID: t.NodeID,
		State: string(t.Status.State), DesiredState: string(t.DesiredState)}
	if cs := t.Status.ContainerStatus; cs != nil {
		info.ContainerID = cs.ContainerID
	}
	svc, err := d.docker.ServiceInspect(ctx, t.ServiceID, client.ServiceInspectOptions{})
	switch {
	case err == nil && svc.Service.ID == t.ServiceID:
		info.ServiceName = svc.Service.Spec.Name
	case err != nil && !cerrdefs.IsNotFound(err):
		return protocol.TaskInfo{}, dockerError(err)
	}
	return info, nil
}

// checkSession checks a session's request, before anything reaches Docker.
func checkSession(req protocol.SessionRequest) error {
	bad := func(format string, args ...any) error {
		return protocol.Errorf(protocol.CodeBadRequest, format, args...)
	}
	if !serviceID.MatchString(req.TaskID) {
		return bad("the task ID %q isn't 25 lower-case letters and digits", req.TaskID)
	}
	if !containerID.MatchString(req.ContainerID) {
		return bad("the container ID %q isn't a full ID, 64 hex digits", req.ContainerID)
	}
	return protocol.CheckSessionCommand(req.Command, req.TTY, req.Size)
}

// checkTarget checks that the container is the task's, and runs: a
// container whose ID or task label differs is not_found, so that only Swarm
// task containers are reached, and a stopped one conflict. A request
// without a task, docker.container_session's, takes any container.
func (d *Driver) checkTarget(ctx context.Context, req protocol.SessionRequest) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.ContainerInspect(ctx, req.ContainerID, client.ContainerInspectOptions{})
	c := res.Container
	switch {
	case req.TaskID == "" && (cerrdefs.IsNotFound(err) || err == nil && c.ID != req.ContainerID):
		return noContainer(req.ContainerID)
	case req.TaskID == "" && err != nil:
		return d.containerError(err)
	case cerrdefs.IsNotFound(err) || err == nil && req.TaskID != "" && (c.ID != req.ContainerID || c.Config == nil ||
		c.Config.Labels[TaskLabel] != req.TaskID):
		return protocol.Errorf(protocol.CodeNotFound, "no container of the task %s has the ID %s", req.TaskID, req.ContainerID)
	case err != nil:
		return dockerError(err)
	}
	if c.State == nil || !c.State.Running {
		return protocol.Errorf(protocol.CodeConflict, "the container %s isn't running", req.ContainerID)
	}
	return nil
}

// containerSession serves swarm.container_session: in a running container
// of the task, an exec of the command, never through a shell, never
// privileged, with no environment from the request, whose input, output,
// resizes and exit code the stream relays. It neither stores nor logs the
// input or the output.
func (d *Driver) containerSession(ctx context.Context, req protocol.SessionRequest,
	items mux.Items[protocol.SessionOutput]) (protocol.SessionEnd, error) {
	if err := checkSession(req); err != nil {
		return protocol.SessionEnd{}, err
	}
	return d.runSession(ctx, req, items)
}

// runSession runs a checked session: of a task's container, or, without a
// task, of any container.
func (d *Driver) runSession(ctx context.Context, req protocol.SessionRequest,
	items mux.Items[protocol.SessionOutput]) (protocol.SessionEnd, error) {
	if n := d.sessions.Add(1); n > MaxSessions {
		d.sessions.Add(-1)
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker runs %d sessions already", MaxSessions)
	}
	defer d.sessions.Add(-1)
	if err := d.checkTarget(ctx, req); err != nil {
		return protocol.SessionEnd{}, err
	}

	var size client.ConsoleSize
	if req.Size != nil {
		size = client.ConsoleSize{Height: uint(req.Size.Rows), Width: uint(req.Size.Cols)} //nolint:gosec // G115: checked to be 1 to 1,000.
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	ex, err := d.docker.ExecCreate(cctx, req.ContainerID, client.ExecCreateOptions{
		User: req.User, TTY: req.TTY, ConsoleSize: size, AttachStdin: true, AttachStdout: true, AttachStderr: true,
		WorkingDir: req.Workdir, Cmd: req.Command,
	})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return protocol.SessionEnd{}, ctx.Err()
		}
		if cerrdefs.IsNotFound(err) {
			return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeNotFound, "the container %s is gone", req.ContainerID)
		}
		if cerrdefs.IsConflict(err) {
			return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeConflict, "the container %s isn't running", req.ContainerID)
		}
		return protocol.SessionEnd{}, dockerError(err)
	}
	att, err := d.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{TTY: req.TTY, ConsoleSize: size})
	if err != nil {
		if ctx.Err() != nil {
			return protocol.SessionEnd{}, ctx.Err()
		}
		return protocol.SessionEnd{}, dockerError(err)
	}
	log := d.opts.Log.With("task_id", req.TaskID, "container_id", req.ContainerID, "exec_id", ex.ID)
	log.Info("container session started", "tty", req.TTY)
	// A cancel, the deadline or a lost connection closes the exec's
	// connection, which ends both relays.
	var closeOnce sync.Once
	closeConn := func() { closeOnce.Do(func() { att.Close() }) }
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	defer closeConn()

	end, err := d.relay(ctx, req, ex.ID, att, closeConn, items)
	if ctx.Err() != nil {
		closeConn()
		d.checkLinger(log, ex.ID)
		log.Info("container session ended", "error", context.Cause(ctx).Error())
		return protocol.SessionEnd{}, ctx.Err()
	}
	if err != nil {
		closeConn()
		d.checkLinger(log, ex.ID)
		log.Info("container session ended", "error", err.Error())
		return protocol.SessionEnd{}, err
	}
	log.Info("container session ended", "exit_code", end.ExitCode)
	return end, nil
}

// errInputDone ends the input relay without an error.
var errInputDone = errors.New("swarm: the session's input ended")

// relay says that the session started, then relays its input and its
// output until the output ends, and returns the exec's exit code.
func (d *Driver) relay(ctx context.Context, req protocol.SessionRequest, execID string, att client.ExecAttachResult,
	closeConn func(), items mux.Items[protocol.SessionOutput]) (protocol.SessionEnd, error) {
	if err := items.Send(protocol.SessionOutput{Started: true}); err != nil {
		return protocol.SessionEnd{}, err
	}
	// A bad input ends the session at once: its error is in inputErr
	// before the connection closes, which ends the output's relay.
	inputErr := make(chan error, 1)
	go func() {
		err := d.relayInput(ctx, req.TTY, execID, att, items)
		if errors.Is(err, errInputDone) {
			err = nil
		}
		inputErr <- err
		if err != nil {
			closeConn()
		}
	}()

	var err error
	if req.TTY {
		err = relayRaw(att.Reader, items)
	} else {
		err = relayFrames(att.Reader, items)
	}
	if ctx.Err() != nil {
		return protocol.SessionEnd{}, ctx.Err()
	}
	select {
	case ierr := <-inputErr:
		if ierr != nil {
			return protocol.SessionEnd{}, ierr
		}
	default:
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeDockerError, "the session's output: %v", err)
	}
	return d.exitCode(ctx, execID)
}

// relayRaw relays a TTY's output, all stdout: each read becomes an item at
// once, so that what's typed echoes without delay. At zero credits, it
// stops reading.
func relayRaw(r io.Reader, items mux.Items[protocol.SessionOutput]) error {
	buf := make([]byte, protocol.MaxSessionData)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			if serr := items.Send(protocol.SessionOutput{Stream: protocol.SessionStdout, Data: data}); serr != nil {
				return serr
			}
		}
		if err != nil {
			return err
		}
	}
}

// relayFrames relays the output of an exec without a TTY: frames of
// stdout and stderr, each behind an 8-byte header, as Docker's logs; each
// read of a frame's payload becomes an item.
func relayFrames(r *bufio.Reader, items mux.Items[protocol.SessionOutput]) error {
	var header [8]byte
	buf := make([]byte, protocol.MaxSessionData)
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return err
		}
		stream := protocol.SessionStdout
		if header[0] == 2 {
			stream = protocol.SessionStderr
		}
		left := int(binary.BigEndian.Uint32(header[4:]))
		for left > 0 {
			n, err := r.Read(buf[:min(left, len(buf))])
			if n > 0 {
				left -= n
				data := append([]byte(nil), buf[:n]...)
				if serr := items.Send(protocol.SessionOutput{Stream: stream, Data: data}); serr != nil {
					return serr
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
		}
	}
}

// relayInput writes the session's input to the exec's connection, resizes
// its TTY, or half-closes the connection, one input at a time: the mux
// grants input credits as the relay takes inputs, so that a process that
// doesn't read slows the master's input down.
func (d *Driver) relayInput(ctx context.Context, tty bool, execID string, att client.ExecAttachResult,
	items mux.Items[protocol.SessionOutput]) error {
	eof := false
	for {
		raw, err := items.Recv()
		if err != nil {
			return errInputDone
		}
		var in protocol.SessionInput
		if err := json.Unmarshal(raw, &in); err != nil {
			return protocol.Errorf(protocol.CodeBadRequest, "an input doesn't decode: %v", err)
		}
		switch {
		case in.Resize != nil:
			if !tty {
				return protocol.Errorf(protocol.CodeBadRequest, "only a session with a TTY resizes")
			}
			if err := protocol.CheckTermSize(*in.Resize); err != nil {
				return err
			}
			rctx, cancel := context.WithTimeout(ctx, timeout)
			_, err := d.docker.ExecResize(rctx, execID, client.ExecResizeOptions{
				Height: uint(in.Resize.Rows), Width: uint(in.Resize.Cols), //nolint:gosec // G115: checked to be 1 to 1,000.
			})
			cancel()
			if err != nil && ctx.Err() == nil {
				d.opts.Log.Warn("a session's resize failed", "exec_id", execID, "error", dockerMessage(err))
			}
		case in.EOF:
			if !eof {
				eof = true
				if err := att.CloseWrite(); err != nil {
					return errInputDone
				}
			}
		case len(in.Data) > protocol.MaxSessionData:
			return protocol.Errorf(protocol.CodeBadRequest, "an input of %d bytes, over %d", len(in.Data),
				protocol.MaxSessionData)
		case len(in.Data) > 0 && !eof:
			if _, err := att.Conn.Write(in.Data); err != nil {
				return errInputDone
			}
		}
	}
}

// exitCode returns the exec's exit code, once Docker has it.
func (d *Driver) exitCode(ctx context.Context, execID string) (protocol.SessionEnd, error) {
	deadline := time.Now().Add(exitWait)
	for {
		ictx, cancel := context.WithTimeout(ctx, timeout)
		res, err := d.docker.ExecInspect(ictx, execID, client.ExecInspectOptions{})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return protocol.SessionEnd{}, ctx.Err()
			}
			return protocol.SessionEnd{}, dockerError(err)
		}
		if !res.Running || time.Now().After(deadline) {
			return protocol.SessionEnd{ExitCode: res.ExitCode}, nil
		}
		select {
		case <-ctx.Done():
			return protocol.SessionEnd{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// checkLinger checks once, lingerCheck after a session ended early,
// whether its exec still runs, which Docker can't stop: a process that
// ignores the hangup, or one without a TTY that doesn't read its stdin.
func (d *Driver) checkLinger(log *slog.Logger, execID string) {
	time.AfterFunc(lingerCheck, func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		res, err := d.docker.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err == nil && res.Running {
			log.Warn(fmt.Sprintf("a container session's process still runs %s after its end: Docker can't stop an exec",
				lingerCheck))
		}
	})
}
