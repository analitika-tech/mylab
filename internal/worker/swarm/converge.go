package swarm

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/protocol"
)

// convergeMargin is how long before its deadline a deploy stops waiting
// for its services' updates, so that its own deadline_exceeded, which
// names the services still updating, ends it (DEP-08).
const convergeMargin = 2 * time.Second

// updates follows the services' updates that started after it began
// (DEP-08): a deploy's and a refresh's. Swarm resets a service's
// UpdateStatus whenever its spec is updated, and sets it to updating, with
// a new StartedAt, once a task has to change; so an update with another
// StartedAt than the one that the service had before is one that started
// since, whatever the clocks of the worker and of Swarm's leader say. It
// says a line when one's state changes, such as hello_web: updating, not
// one each time it reads.
type updates struct {
	// before is the StartedAt of each service's update when the watch
	// began, by ID: a service that it lacks had none, or didn't exist.
	before map[string]time.Time
	// state is the state last said, by service ID; reason the message of a
	// rollback's start, which its end replaces with "rollback completed".
	state, reason map[string]string
	say           func(string, ...any) error
}

// newUpdates begins to follow the services' updates: those that start
// from now on.
func newUpdates(services []swarm.Service, say func(string, ...any) error) *updates {
	u := &updates{before: map[string]time.Time{}, state: map[string]string{}, reason: map[string]string{}, say: say}
	for _, s := range services {
		if s.UpdateStatus != nil && s.UpdateStatus.StartedAt != nil {
			u.before[s.ID] = *s.UpdateStatus.StartedAt
		}
	}
	return u
}

// check returns whether the service has an update that started since the
// watch began, and whether it's still rolling: updating, or rolling back.
// A completed one is done; one that paused, or whose rollback paused or
// completed, is docker_error, with Swarm's message.
func (u *updates) check(s swarm.Service) (started, rolling bool, err error) {
	us := s.UpdateStatus
	if us == nil || us.StartedAt == nil {
		return false, false, nil
	}
	if before, ok := u.before[s.ID]; ok && us.StartedAt.Equal(before) {
		return false, false, nil
	}
	state := string(us.State)
	if us.State == swarm.UpdateStateRollbackStarted && us.Message != "" {
		u.reason[s.ID] = us.Message
	}
	if state != u.state[s.ID] {
		u.state[s.ID] = state
		line := s.Spec.Name + ": " + state
		// The routine states' messages, "update in progress" and "update
		// completed", say nothing more.
		if us.Message != "" && us.State != swarm.UpdateStateUpdating && us.State != swarm.UpdateStateCompleted {
			line += ": " + us.Message
		}
		if err := u.say("%s", line); err != nil {
			return true, false, err
		}
	}
	switch us.State {
	case swarm.UpdateStateCompleted:
		return true, false, nil
	case swarm.UpdateStatePaused, swarm.UpdateStateRollbackPaused, swarm.UpdateStateRollbackCompleted:
		msg := us.Message
		if r := u.reason[s.ID]; r != "" && us.State == swarm.UpdateStateRollbackCompleted {
			msg = r + "; " + msg
		}
		return true, false, protocol.Errorf(protocol.CodeDockerError,
			"the update of the service %s didn't complete: %s: %s", s.Spec.Name, us.State, msg)
	}
	// updating and rollback_started, and a state that this Docker doesn't
	// know, which the deadline bounds.
	return true, true, nil
}

// poll is how often a deploy and a refresh read their services while
// their updates roll.
func (d *Driver) poll() time.Duration {
	if d.opts.UpdatePoll > 0 {
		return d.opts.UpdatePoll
	}
	return updatePoll
}

// stackServices lists the services with the stack's namespace's label.
func (d *Driver) stackServices(ctx context.Context, stack string) ([]swarm.Service, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.ServiceList(ctx, client.ServiceListOptions{
		Filters: client.Filters{}.Add("label", labelNamespace+"="+stack),
	})
	if err != nil {
		return nil, err
	}
	var out []swarm.Service
	for _, s := range res.Items {
		if s.Spec.Labels[labelNamespace] == stack {
			out = append(out, s)
		}
	}
	return out, nil
}

// awaitStack waits until none of the stack's services has an update that
// started since u began and still rolls (DEP-08): docker stack deploy
// --detach=false counts a global service's tasks as if Swarm replaced them
// all at once, and so returns after the first node of a rolling update. It
// reads the stack's services every second. A service whose update paused
// or rolled back is docker_error; one that it can't read, Docker's error.
// It stops 2 s before its deadline, to end with its own
// deadline_exceeded, which names the services still updating, as the
// output does.
func (d *Driver) awaitStack(ctx context.Context, stack string, u *updates) error {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 2*convergeMargin {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-convergeMargin))
		defer cancel()
	}
	var pending []string
	read := false
	for {
		services, err := d.stackServices(ctx, stack)
		if err != nil {
			if ctx.Err() != nil {
				return u.stopped(ctx, pending, read)
			}
			return protocol.Errorf(protocol.CodeDockerError, "the stack's services, whose updates the deploy waits for: %s",
				dockerMessage(err))
		}
		read = true
		pending = pending[:0]
		for _, s := range services {
			_, rolling, err := u.check(s)
			if err != nil {
				return err
			}
			if rolling {
				pending = append(pending, s.Spec.Name)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return u.stopped(ctx, pending, read)
		case <-time.After(d.poll()):
		}
	}
}

// stopped returns the error of a wait that ctx ended: a cancel's, or, at
// the deadline, deadline_exceeded, which names the services still
// updating, and says so in the output first.
func (u *updates) stopped(ctx context.Context, pending []string, read bool) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	what := strings.Join(pending, ", ")
	if !read {
		what = "unknown: the deploy couldn't read the stack's services before its deadline"
	}
	_ = u.say("Still updating at the deadline: %s", what)
	return protocol.Errorf(protocol.CodeDeadlineExceeded,
		"the deploy took longer than its timeout, while services were still updating, which may still roll: %s", what)
}
