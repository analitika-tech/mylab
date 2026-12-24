package swarm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// restartCommand is swarm.restart_service (DEP-12), registered with its
// typed handler.
func (d *Driver) restartCommand() driver.Command {
	return driver.Command{Name: protocol.CmdSwarmRestartService, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.RestartService, d.restart)
	}}
}

// restart serves swarm.restart_service: on a manager with control
// available, it inspects the service, a stack's, and updates it through
// the Engine API with its TaskTemplate.ForceUpdate plus one, as docker
// service update --force does, and nothing else of its spec changed: no
// registry query, so its image stays as it's pinned, and no credentials,
// so the Swarm keeps those that the spec has. Swarm then replaces its
// tasks as its update_config says. It waits until the update has rolled,
// as --detach=false does, and follows the service's new tasks as a deploy
// does (DEP-10): a slot whose tasks keep failing is rollout_failed, and an
// update that pauses or rolls back docker_error. A job isn't restarted:
// its tasks run once.
func (d *Driver) restart(ctx context.Context, req protocol.RestartServiceRequest,
	items mux.Items[protocol.DeployOutput]) (protocol.RestartServiceEnd, error) {
	if !serviceID.MatchString(req.ServiceID) {
		return protocol.RestartServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service ID %q isn't 25 lower-case letters and digits", req.ServiceID)
	}
	if err := d.checkManager(ctx); err != nil {
		return protocol.RestartServiceEnd{}, err
	}
	s, err := d.inspectService(ctx, req.ServiceID)
	if err != nil {
		return protocol.RestartServiceEnd{}, err
	}
	stack := s.Spec.Labels[labelNamespace]
	switch {
	case stack == "":
		return protocol.RestartServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service %s isn't a stack's: it has no %s label", s.Spec.Name, labelNamespace)
	case s.Spec.Mode.ReplicatedJob != nil || s.Spec.Mode.GlobalJob != nil:
		return protocol.RestartServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service %s is a job, whose tasks run once: there's nothing to restart", s.Spec.Name)
	}
	// A deploy of the stack on this worker would race the update.
	unlock, err := d.lockStack(stack)
	if err != nil {
		return protocol.RestartServiceEnd{}, err
	}
	defer unlock()

	log := d.opts.Log.With("service_id", s.ID, "service", s.Spec.Name)
	start := time.Now()
	log.Info("restarting a service")
	send := func(line string) error {
		return items.Send(protocol.DeployOutput{Text: line + "\n"})
	}
	say := func(format string, args ...any) error { return send(fmt.Sprintf(format, args...)) }
	if err := say("restarting %s: Swarm replaces its tasks as its update_config says: %s", s.Spec.Name,
		updateConfigText(s.Spec.UpdateConfig)); err != nil {
		return protocol.RestartServiceEnd{}, err
	}
	// The service's new tasks, followed while it restarts (DEP-10).
	watch, err := d.newTaskWatch(ctx, stack, send)
	if err != nil {
		return protocol.RestartServiceEnd{}, protocol.Errorf(protocol.CodeDockerError, "the stack's tasks: %s", dockerMessage(err))
	}
	watch.only, watch.what = s.ID, "restart"
	u := newUpdates([]swarm.Service{s}, say)

	spec := s.Spec
	spec.TaskTemplate.ForceUpdate++
	updateCtx, cancel := context.WithTimeout(ctx, timeout)
	res, err := d.docker.ServiceUpdate(updateCtx, s.ID, client.ServiceUpdateOptions{Version: s.Version, Spec: spec})
	cancel()
	if err != nil {
		log.Warn("the restart's update failed", "error", err.Error(), "duration", time.Since(start).String())
		return protocol.RestartServiceEnd{}, dockerError(err)
	}
	for _, w := range res.Warnings {
		if err := say("%s", strings.TrimSpace(strings.ReplaceAll(w, "\n", " "))); err != nil {
			return protocol.RestartServiceEnd{}, err
		}
	}

	wctx, wcancel := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if err := watch.run(wctx); err != nil {
			wcancel(err)
		}
	}()
	after, err := d.awaitRestart(wctx, s, u)
	wcancel(nil)
	<-watched
	if err != nil {
		if cause := context.Cause(wctx); ctx.Err() == nil && errors.Is(cause, &protocol.Error{Code: protocol.CodeRolloutFailed}) {
			err = cause
		}
		log.Warn("the restart didn't finish", "error", err.Error(), "duration", time.Since(start).String())
		return protocol.RestartServiceEnd{}, err
	}
	if err := say("%s: restarted", s.Spec.Name); err != nil {
		return protocol.RestartServiceEnd{}, err
	}
	log.Info("restarted a service", "duration", time.Since(start).String())
	return protocol.RestartServiceEnd{ForceUpdate: after.Spec.TaskTemplate.ForceUpdate}, nil
}

// awaitRestart returns the service once the update that its restart
// started has rolled: Swarm starts it a moment after the service's update
// returns, so until then the service has no update since the watch began.
// It stops convergeMargin before its deadline, with deadline_exceeded, as
// a deploy's wait does.
func (d *Driver) awaitRestart(ctx context.Context, before swarm.Service, u *updates) (swarm.Service, error) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 2*convergeMargin {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-convergeMargin))
		defer cancel()
	}
	pending := []string{before.Spec.Name}
	for {
		s, err := d.inspectService(ctx, before.ID)
		if err != nil {
			if ctx.Err() != nil {
				return swarm.Service{}, u.stopped(ctx, pending, true)
			}
			return swarm.Service{}, err
		}
		started, rolling, err := u.check(s)
		if err != nil {
			return swarm.Service{}, err
		}
		if started && !rolling {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return swarm.Service{}, u.stopped(ctx, pending, true)
		case <-time.After(d.poll()):
		}
	}
}

// updateConfigText says how Swarm replaces a service's tasks, as its
// update_config says, or Swarm's defaults without one.
func updateConfigText(c *swarm.UpdateConfig) string {
	order, parallelism, delay := swarm.UpdateOrderStopFirst, uint64(1), time.Duration(0)
	if c != nil {
		if c.Order != "" {
			order = c.Order
		}
		parallelism, delay = c.Parallelism, c.Delay
	}
	n := fmt.Sprintf("%d at a time", parallelism)
	if parallelism == 0 {
		n = "all at once"
	}
	return fmt.Sprintf("order %s, %s, delay %s", order, n, delay)
}
