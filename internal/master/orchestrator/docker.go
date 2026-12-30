package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
)

// The errors of a bare-metal project's servers' containers (P45). Those of
// a server that can't say what it runs name the reason, and what to do
// about it: they're the states of the servers in a list too, so that
// nothing ever takes such a server for one without containers.
var (
	// ErrServerNotFound is a server that the project doesn't have.
	ErrServerNotFound = apperr.New(apperr.NotFound, "server_not_found", "the project has no server with the ID")
	// ErrServerContainerNotFound is a container that the server doesn't
	// have, or an ID that isn't a container's full one.
	ErrServerContainerNotFound = apperr.New(apperr.NotFound, "container_not_found", "the server has no container with the ID")
	// ErrServerContainerNotRunning is a restart of a container that doesn't
	// run, which would start it, or a terminal in one.
	ErrServerContainerNotRunning = apperr.New(apperr.Conflict, "container_not_running",
		"the container isn't running: myLab restarts, and opens a terminal in, a running container only, and never starts one")
	// ErrServerWithoutWorker is a server without a worker.
	ErrServerWithoutWorker = apperr.New(apperr.Unavailable, "worker_missing",
		"the server has no worker: run worker-install on it")
	// ErrServerWorkerDisconnected is a server whose worker isn't connected.
	ErrServerWorkerDisconnected = apperr.New(apperr.Unavailable, "worker_disconnected",
		"the server's worker isn't connected to the master: check that the server is up and its worker runs")
	// ErrServerWorkerOutdated is a worker too old for the containers.
	ErrServerWorkerOutdated = apperr.New(apperr.Unavailable, "worker_outdated",
		"the server's worker is older than this feature: run worker-install on the server to update it")
	// ErrDockerMissing is a server without Docker.
	ErrDockerMissing = apperr.New(apperr.Unavailable, "docker_missing",
		"the server has no Docker: install Docker on it, then run worker-install on it again, since myLab doesn't install Docker")
	// ErrDockerAccessOff is a server whose worker may not use Docker.
	ErrDockerAccessOff = apperr.New(apperr.Unavailable, "docker_access_off",
		"the server doesn't let myLab manage its containers: run worker-install on it with \"Let myLab manage this server's "+
			"containers\", manage_containers, on")
	// ErrDockerUnavailable is a server whose Docker doesn't answer.
	ErrDockerUnavailable = apperr.New(apperr.Unavailable, "docker_unavailable",
		"the server's Docker doesn't answer: check that it runs, such as with systemctl status docker")
	// ErrServerWorkerTimeout is a worker that didn't answer in time.
	ErrServerWorkerTimeout = apperr.New(apperr.Timeout, "worker_timeout", "the server's worker didn't answer in time: try again")
	// ErrServerWorkerBusy is a worker that serves as many sessions, log
	// streams or requests as it may.
	ErrServerWorkerBusy = apperr.New(apperr.Unavailable, "worker_busy",
		"the server's worker serves as many sessions or log streams as it may: end one, or try again")
	// ErrDockerFailed is an error of the engine's, such as a restart that
	// failed: its message is Docker's.
	ErrDockerFailed = apperr.New(apperr.Conflict, "docker_error", "the server's Docker refused the request")
	// ErrNotBareMetal is a container of a server in another type's project,
	// which the API refuses first, by the operation's x-cluster-type.
	ErrNotBareMetal = apperr.New(apperr.Validation, "cluster_type_mismatch",
		"the project isn't a bare-metal project: its containers are its cluster's")
)

// RestartTimeout is how long a container's restart may take: Docker waits
// for its process to end as long as its stop timeout says, 10 s by default,
// before it kills it. It ends before the clients stop waiting for an answer.
const RestartTimeout = time.Minute

// containerIDFormat is a container's full ID.
var containerIDFormat = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidContainerID reports whether the ID is a container's full one: a
// container is never named by its name, or by a prefix of its ID.
func ValidContainerID(id string) bool { return containerIDFormat.MatchString(id) }

// ServerWorkers reach a server's worker: the gateway.
type ServerWorkers interface {
	gateway.Dispatcher
	// ServerConnection returns whether the project's server has an active
	// worker, and that worker's connection while it's connected.
	ServerConnection(ctx context.Context, projectID, serverID string) (registered bool, info gateway.Info, connected bool,
		err error)
}

// Docker reaches the containers of a bare-metal project's servers: each
// command names its server and its container, and goes to that server's own
// worker, once the server is found in the project. There's no cluster, no
// routing and no retry on another worker, and nothing that creates, starts,
// stops, changes or removes a container.
type Docker struct {
	gw      ServerWorkers
	servers Servers
	// version is the master's, which says whether a worker that doesn't
	// serve a command is older.
	version string
	log     *slog.Logger
	// queryTimeout is QueryTimeout, which tests shorten.
	queryTimeout time.Duration
}

// NewDocker returns a Docker, which reaches the workers through gw, of a
// master of the version.
func NewDocker(gw ServerWorkers, srv Servers, version string, log *slog.Logger) *Docker {
	return &Docker{gw: gw, servers: srv, version: version, log: log, queryTimeout: QueryTimeout}
}

// Servers returns the project's servers, by name.
func (d *Docker) Servers(ctx context.Context, projectID string) ([]Target, error) {
	targets, err := d.servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]Target, len(targets))
	for i, t := range targets {
		out[i] = Target{ServerID: t.ID, ServerName: t.Name}
	}
	return out, nil
}

// Target returns the worker of the project's server, once it's connected
// and serves the command, or the error that says why not.
func (d *Docker) Target(ctx context.Context, projectID, serverID, cmd string) (Target, error) {
	all, err := d.Servers(ctx, projectID)
	if err != nil {
		return Target{}, err
	}
	i := slices.IndexFunc(all, func(t Target) bool { return t.ServerID == serverID })
	if i < 0 {
		return Target{}, ErrServerNotFound
	}
	t := all[i]
	registered, info, connected, err := d.gw.ServerConnection(ctx, projectID, serverID)
	switch {
	case err != nil:
		return Target{}, err
	case !registered:
		return Target{}, ErrServerWithoutWorker
	case !connected:
		return Target{}, ErrServerWorkerDisconnected
	case slices.Contains(info.Capabilities, cmd):
		t.WorkerID = info.WorkerID
		return t, nil
	case info.Facts.Docker.State == protocol.DockerAbsent:
		return Target{}, ErrDockerMissing
	case info.WorkerVersion != d.version:
		return Target{}, ErrServerWorkerOutdated
	}
	// Docker was just installed: the worker reconnects with its commands
	// within half a minute.
	return Target{}, ErrServerWorkerDisconnected
}

// Containers returns every container of the project's server.
func (d *Docker) Containers(ctx context.Context, projectID, serverID string) (protocol.ContainerList, Target, error) {
	return dockerCall(ctx, d, projectID, serverID, protocol.ListContainers, protocol.Empty{}, d.queryTimeout)
}

// Restart restarts the running container of the project's server, and
// returns it once it runs again, with the worker that did.
func (d *Docker) Restart(ctx context.Context, projectID, serverID, containerID string) (protocol.Container, Target, error) {
	if !ValidContainerID(containerID) {
		return protocol.Container{}, Target{}, ErrServerContainerNotFound
	}
	return dockerCall(ctx, d, projectID, serverID, protocol.RestartContainer, protocol.ContainerRequest{ContainerID: containerID},
		RestartTimeout)
}

// dockerCall calls the command on the worker of the project's server.
func dockerCall[Req, Resp any](ctx context.Context, d *Docker, projectID, serverID string, c protocol.Unary[Req, Resp], req Req,
	timeout time.Duration) (Resp, Target, error) {
	var zero Resp
	t, err := d.Target(ctx, projectID, serverID, c.Name)
	if err != nil {
		return zero, Target{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := gateway.Call(cctx, d.gw, t.WorkerID, c, req)
	if err != nil {
		if ctx.Err() == nil && cctx.Err() != nil {
			return zero, t, ErrServerWorkerTimeout
		}
		return zero, t, d.errorOf(ctx, t.WorkerID, err)
	}
	return resp, t, nil
}

// ContainerLogs streams the container's log lines, masked with set, to
// each, as Swarm.Logs streams a service's: started is called once the
// worker's checks passed.
func (d *Docker) ContainerLogs(ctx context.Context, projectID, serverID, containerID string, opts LogOptions, set *redact.Set,
	started func(), each func([]LogLine) error) (LogTotals, error) {
	if !ValidContainerID(containerID) {
		return LogTotals{}, ErrServerContainerNotFound
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, LogsMaxDuration)
		defer cancel()
	}
	t, err := d.Target(ctx, projectID, serverID, protocol.CmdDockerContainerLogs)
	if err != nil {
		return LogTotals{}, err
	}
	payload, err := json.Marshal(protocol.ContainerLogsRequest{ContainerID: containerID, Tail: opts.Tail, Since: opts.Since,
		Until: opts.Until, Follow: opts.Follow, Streams: opts.Streams})
	if err != nil {
		return LogTotals{}, err
	}
	totals, _, err := streamLogs(ctx, d.gw, t.WorkerID, protocol.CmdDockerContainerLogs, payload, set, started,
		func(l protocol.LogLine) LogLine {
			return LogLine{TS: l.TS, Stream: l.Stream, Text: l.Text, Partial: l.Partial}
		}, each)
	if err != nil {
		return LogTotals{}, d.errorOf(ctx, t.WorkerID, err)
	}
	return totals, nil
}

// OpenContainerSession opens a session in the running container of the
// project's server, and returns once its process runs, with the worker that
// serves it. ctx, which must have a deadline, bounds the session.
func (d *Docker) OpenContainerSession(ctx context.Context, projectID, serverID string, req SessionRequest) (Session, Target, error) {
	if !ValidContainerID(req.ContainerID) {
		return nil, Target{}, ErrServerContainerNotFound
	}
	t, err := d.Target(ctx, projectID, serverID, protocol.CmdDockerContainerSession)
	if err != nil {
		return nil, Target{}, err
	}
	pr := protocol.SessionRequest{ContainerID: req.ContainerID, Command: req.Command, TTY: req.TTY, User: req.User,
		Workdir: req.Workdir}
	if req.TTY {
		pr.Size = &protocol.TermSize{Cols: req.Cols, Rows: req.Rows}
	}
	st, err := gateway.Open(ctx, d.gw, t.WorkerID, protocol.DockerSession, pr)
	if err != nil {
		return nil, Target{}, d.errorOf(ctx, t.WorkerID, err)
	}
	sess, err := startSession(st, t.WorkerID, func(err error) error { return d.errorOf(context.Background(), t.WorkerID, err) })
	switch {
	case errors.Is(err, ErrWorkerTimeout):
		return nil, Target{}, ErrServerWorkerTimeout
	case err != nil:
		return nil, Target{}, err
	}
	return sess, t, nil
}

// errorOf maps an error of a docker command: ctx's, or the worker's.
func (d *Docker) errorOf(ctx context.Context, workerID string, err error) error {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrServerWorkerTimeout
		}
		return context.Cause(ctx)
	}
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		// The caller's own, such as a log stream's each.
		return err
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable:
		return ErrServerWorkerDisconnected
	case protocol.CodeUnsupportedCommand:
		return ErrServerWorkerOutdated
	case protocol.CodeBusy:
		return ErrServerWorkerBusy
	case protocol.CodeNotFound:
		return ErrServerContainerNotFound
	case protocol.CodeConflict:
		return ErrServerContainerNotRunning
	case protocol.CodeDeadlineExceeded:
		return ErrServerWorkerTimeout
	case protocol.CodeDockerAccessDenied:
		return ErrDockerAccessOff
	case protocol.CodeDockerUnavailable:
		return ErrDockerUnavailable
	case protocol.CodeDockerError:
		return apperr.New(apperr.Conflict, ErrDockerFailed.Code, "the server's Docker refused: "+pe.Message)
	case protocol.CodeCancelled:
		return context.Canceled
	}
	d.log.Error("a docker command failed", "worker_id", workerID, "code", pe.Code, "error", pe.Message)
	return fmt.Errorf("orchestrator: the worker %s: %w", workerID, pe)
}

var _ ServerWorkers = (*gateway.Gateway)(nil)
