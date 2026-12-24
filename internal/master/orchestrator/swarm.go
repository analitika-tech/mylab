package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/protocol"
)

// CheckTimeout is how long the check that a candidate is still a manager
// has, before a deploy or a removal.
const CheckTimeout = 5 * time.Second

// Gateway is what Swarm needs of the workers' connections.
type Gateway interface {
	gateway.Dispatcher
	// ProjectWhere returns the project's connected workers that match.
	ProjectWhere(projectID string, match func(gateway.Info) bool) []gateway.Info
}

// Servers is what Swarm needs of the project's servers: their names and
// cluster roles, in the order of their names.
type Servers interface {
	ProjectTargets(ctx context.Context, projectID string) ([]servers.Target, error)
}

// Swarm is the orchestrator of the projects whose cluster is a swarm.
type Swarm struct {
	gw      Gateway
	servers Servers
	log     *slog.Logger
	// checkTimeout is CheckTimeout, and queryTimeout QueryTimeout, which
	// tests shorten.
	checkTimeout time.Duration
	queryTimeout time.Duration
	// share shares the queries; now is the clock of their reuse.
	share sharing
	now   func() time.Time
}

// NewSwarm returns the Swarm orchestrator, which reaches the workers
// through gw.
func NewSwarm(gw Gateway, srv Servers, log *slog.Logger) *Swarm {
	return &Swarm{gw: gw, servers: srv, log: log, checkTimeout: CheckTimeout, queryTimeout: QueryTimeout, now: time.Now}
}

// candidates returns the workers that may run the project's cluster-wide
// command (DESIGN §9.5): the connected workers of its servers whose
// cluster role is manager, which the project's admins set, whose latest
// facts show control available, and that list the command in their
// capabilities, in the order of their servers' names. A worker's own claim
// to be a manager isn't enough, and one without Docker serves no swarm.*
// command (WRK-08).
//
// With cmd empty, a worker that doesn't list the command is a candidate
// too: a preview tells an older worker that way.
func (s *Swarm) candidates(ctx context.Context, projectID, cmd string) ([]Target, error) {
	targets, err := s.servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	connected := map[string]gateway.Info{}
	for _, i := range s.gw.ProjectWhere(projectID, func(i gateway.Info) bool {
		return i.Facts.Swarm.ControlAvailable && (cmd == "" || slices.Contains(i.Capabilities, cmd))
	}) {
		connected[i.ServerID] = i
	}
	var out []Target
	for _, t := range targets {
		if t.ClusterRole != servers.ClusterRoleManager {
			continue
		}
		if i, ok := connected[t.ID]; ok {
			out = append(out, Target{WorkerID: i.WorkerID, ServerID: t.ID, ServerName: t.Name})
		}
	}
	return out, nil
}

// Available returns ErrClusterUnavailable unless a candidate that serves
// swarm.deploy_stack is connected: deploys and removals need a manager's
// worker with Docker.
func (s *Swarm) Available(ctx context.Context, projectID string) error {
	return s.available(ctx, projectID, protocol.CmdSwarmDeployStack)
}

// RefreshAvailable returns ErrClusterUnavailable unless a candidate that
// serves swarm.refresh_service is connected.
func (s *Swarm) RefreshAvailable(ctx context.Context, projectID string) error {
	return s.available(ctx, projectID, protocol.CmdSwarmRefreshService)
}

// RestartAvailable returns ErrClusterUnavailable unless a candidate that
// serves swarm.restart_service is connected (DEP-12).
func (s *Swarm) RestartAvailable(ctx context.Context, projectID string) error {
	return s.available(ctx, projectID, protocol.CmdSwarmRestartService)
}

// available returns why no candidate that serves cmd is connected, or nil
// when one is.
func (s *Swarm) available(ctx context.Context, projectID, cmd string) error {
	c, err := s.candidates(ctx, projectID, cmd)
	if err != nil {
		return err
	}
	if len(c) == 0 {
		return s.noCandidate(ctx, projectID, cmd)
	}
	return nil
}

// noCandidate returns why no worker of the project may run cmd:
// ErrClusterUnavailable, or, when its managers' workers are connected
// without a container runtime, a cluster_unavailable that says that no
// worker can run it (WRK-08). Nothing stored is used.
func (s *Swarm) noCandidate(ctx context.Context, projectID, cmd string) error {
	targets, err := s.servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return err
	}
	managers := map[string]bool{}
	for _, t := range targets {
		if t.ClusterRole == servers.ClusterRoleManager {
			managers[t.ID] = true
		}
	}
	bare := s.gw.ProjectWhere(projectID, func(i gateway.Info) bool {
		return managers[i.ServerID] && i.Facts.Docker.State == protocol.DockerAbsent && !slices.Contains(i.Capabilities, cmd)
	})
	if len(bare) > 0 {
		return apperr.New(apperr.Unavailable, CodeClusterUnavailable, "no worker of the project can run "+cmd+
			": the workers of its managers are connected without a container runtime. Run swarm-cluster, which "+
			"installs Docker: they serve Swarm's commands once it's there")
	}
	return ErrClusterUnavailable
}

// confirm asks the candidate, with core.get_capabilities, whether it's
// still a manager with control available, and serves the command.
func (s *Swarm) confirm(ctx context.Context, t Target, cmd string) bool {
	ctx, cancel := context.WithTimeout(ctx, s.checkTimeout)
	defer cancel()
	caps, err := gateway.Call(ctx, s.gw, t.WorkerID, protocol.GetCapabilities, protocol.GetCapabilitiesRequest{})
	if err != nil {
		s.log.Info("a candidate manager didn't answer the check before a command", "worker_id", t.WorkerID,
			"cmd", cmd, "error", err.Error())
		return false
	}
	ok := caps.Facts.Swarm.ControlAvailable && slices.Contains(caps.Capabilities, cmd)
	if !ok {
		s.log.Info("a candidate manager isn't one any more, or doesn't serve the command", "worker_id", t.WorkerID,
			"cmd", cmd)
	}
	return ok
}

// Deploy sends the deploy's request to the first candidate that confirms
// that it's a manager, and streams its output to run.Output. A not_manager
// before the command started is retried once, on the next candidate. With
// no candidate left, it's a cluster_unavailable Failure.
func (s *Swarm) Deploy(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return s.route(ctx, projectID, command{name: protocol.CmdSwarmDeployStack, what: "deploy", payload: payload,
		end: func(raw json.RawMessage) (Result, error) {
			var end protocol.DeployEnd
			err := json.Unmarshal(raw, &end)
			return Result{ExitCode: end.ExitCode}, err
		}}, run)
}

// Remove sends the removal of the stack to the first candidate that
// confirms that it's a manager, as Deploy does.
func (s *Swarm) Remove(ctx context.Context, projectID, stack string, run Run) (Result, error) {
	payload, err := json.Marshal(protocol.RemoveStackRequest{Stack: stack})
	if err != nil {
		return Result{}, err
	}
	return s.route(ctx, projectID, command{name: protocol.CmdSwarmRemoveStack, what: "removal", payload: payload,
		end: func(raw json.RawMessage) (Result, error) {
			var end protocol.RemoveStackEnd
			err := json.Unmarshal(raw, &end)
			return Result{Removed: end.Removed}, err
		}}, run)
}

// Refresh sends the refresh's request to the first candidate that serves
// swarm.refresh_service and confirms that it's a manager, as Deploy does.
func (s *Swarm) Refresh(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return s.route(ctx, projectID, command{name: protocol.CmdSwarmRefreshService, what: "refresh", payload: payload,
		end: func(raw json.RawMessage) (Result, error) {
			var end protocol.RefreshServiceEnd
			err := json.Unmarshal(raw, &end)
			return Result{Refreshed: end}, err
		}}, run)
}

// Restart sends the restart's request to the first candidate that serves
// swarm.restart_service and confirms that it's a manager, as Deploy does
// (DEP-12).
func (s *Swarm) Restart(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return s.route(ctx, projectID, command{name: protocol.CmdSwarmRestartService, what: "restart", payload: payload,
		end: func(raw json.RawMessage) (Result, error) {
			var end protocol.RestartServiceEnd
			err := json.Unmarshal(raw, &end)
			return Result{Restarted: end}, err
		}}, run)
}

// command is a cluster-wide streaming command that route sends.
type command struct {
	name string
	// what names the operation in its failures' messages.
	what    string
	payload json.RawMessage
	// end decodes the payload of the command's end.
	end func(json.RawMessage) (Result, error)
}

// route sends the command to the first candidate that serves it and
// confirms that it's a manager, and streams its output to run.Output. A
// not_manager before the command started is retried once, on the next
// candidate. With no candidate left, it's a cluster_unavailable Failure.
func (s *Swarm) route(ctx context.Context, projectID string, c command, run Run) (Result, error) {
	cands, err := s.candidates(ctx, projectID, c.name)
	if err != nil {
		return Result{}, err
	}
	if len(cands) == 0 {
		err := s.noCandidate(ctx, projectID, c.name)
		if e, ok := errors.AsType[*apperr.Error](err); ok {
			return Result{}, &Failure{Code: CodeClusterUnavailable, Message: e.Message}
		}
		return Result{}, err
	}
	retried := false
	for _, t := range cands {
		if ctx.Err() != nil {
			return Result{}, failureOf(ctx, c.what, ctx.Err())
		}
		if !s.confirm(ctx, t, c.name) {
			continue
		}
		res, started, err := s.runOn(ctx, t, c, run)
		if f, ok := AsFailure(err); ok && f.Code == CodeNotManager && !started && !retried {
			retried = true
			s.log.Info("a manager answered not_manager before the command started: retrying on the next one",
				"worker_id", t.WorkerID, "cmd", c.name)
			continue
		}
		return res, err
	}
	return Result{}, &Failure{Code: CodeClusterUnavailable,
		Message: "no worker of a manager of the project's cluster could take the " + c.what + ": each was " +
			"disconnected, or wasn't a manager with control available any more"}
}

// runOn runs the command on the target. started reports whether the
// worker sent any output, before which a not_manager may be retried.
func (s *Swarm) runOn(ctx context.Context, t Target, c command, run Run) (Result, bool, error) {
	m, err := s.gw.Mux(t.WorkerID, c.name)
	if err != nil {
		return Result{}, false, failureOf(ctx, c.what, err)
	}
	st, err := m.OpenRaw(ctx, c.name, c.payload)
	if err != nil {
		return Result{}, false, failureOf(ctx, c.what, err)
	}
	defer st.Close()
	if run.Dispatched != nil {
		run.Dispatched(t)
	}
	started := false
	for {
		p, err := st.Recv()
		if errors.Is(err, io.EOF) {
			res, err := c.end(st.End())
			if err != nil {
				return Result{}, true, &Failure{Code: CodeDockerError, Message: "the worker's end doesn't decode: " + err.Error()}
			}
			return res, true, nil
		}
		if err != nil {
			return Result{}, started, failureOf(ctx, c.what, err)
		}
		var item protocol.DeployOutput
		if err := json.Unmarshal(p, &item); err != nil {
			return Result{}, true, &Failure{Code: CodeDockerError, Message: "the worker's output doesn't decode: " + err.Error()}
		}
		started = true
		if _, err := io.WriteString(run.Output, item.Text); err != nil {
			// The output can't be stored: the caller cancels ctx.
			return Result{}, true, err
		}
	}
}

// failureOf returns the Failure of a command's error: ctx's cause when
// ctx was cancelled, a timeout when its deadline passed, and otherwise the
// worker's error by its code. what names the operation.
func failureOf(ctx context.Context, what string, err error) error {
	timedOut := &Failure{Code: CodeTimeout, Message: "the deploy took longer than its timeout, so the worker " +
		"stopped docker stack deploy: the stack may be partly updated"}
	switch what {
	case "removal":
		timedOut.Message = "the " + what + " took longer than its timeout: the stack may be partly removed"
	case "refresh":
		timedOut.Message = "the refresh took longer than its timeout: the service's update may still roll"
	case "restart":
		timedOut.Message = "the restart took longer than its timeout: the service's tasks may still be replaced"
	}
	pe, isProtocol := errors.AsType[*protocol.Error](err)
	if isProtocol && pe.Code == protocol.CodeDeadlineExceeded && what == "removal" {
		// The worker's own, which lists what's left.
		timedOut.Message = pe.Message
	}
	if isProtocol && pe.Code == protocol.CodeDeadlineExceeded && what == "deploy" && ctx.Err() == nil {
		// The worker's own, before the deadline, which names the services
		// still updating, once docker stack deploy exited (DEP-08).
		timedOut.Message = pe.Message
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return timedOut
		}
		return context.Cause(ctx)
	}
	if !isProtocol {
		return &Failure{Code: CodeDockerError, Message: err.Error()}
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable:
		return &Failure{Code: CodeWorkerDisconnected, Message: "the worker's connection dropped during the " + what +
			", whose outcome is unknown: check the stack's services before trying again"}
	case protocol.CodeDeadlineExceeded:
		return timedOut
	case protocol.CodeNotManager:
		return &Failure{Code: CodeNotManager, Message: pe.Message}
	case protocol.CodeDockerUnavailable:
		return &Failure{Code: CodeDockerUnavailable, Message: pe.Message}
	case protocol.CodeRolloutFailed:
		// A service whose tasks keep failing, which stopped the deploy
		// (DEP-10), or the restart (DEP-12).
		if what == "restart" {
			return &Failure{Code: CodeRolloutFailed, Message: pe.Message + ". Its tasks didn't start again: see its " +
				"tasks' errors and logs"}
		}
		return &Failure{Code: CodeRolloutFailed, Message: pe.Message + ". The stack stays as it is: fix the file " +
			"and deploy again, or restore a revision that worked"}
	default:
		return &Failure{Code: CodeDockerError, Message: fmt.Sprintf("%s: %s", pe.Code, pe.Message)}
	}
}
