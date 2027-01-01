package swarm

import (
	"context"
	"time"

	"github.com/moby/moby/api/types/swarm"

	"github.com/analitika-tech/mylab/protocol"
)

// stopMargin is how long an operation that was stopped may take to end
// after its command's SIGKILL, before one that waits for it gives up.
const stopMargin = 10 * time.Second

// operation is a deploy, a removal, a refresh or a restart that holds its
// stack.
type operation struct {
	// ctx is the operation's: once it's done, the operation was cancelled,
	// passed its deadline or lost its connection, and is stopping.
	ctx context.Context
	// done is closed once the operation has ended.
	done chan struct{}
}

// lockStack takes the stack for the operation whose context is ctx, and
// returns what releases it: one operation on a stack runs at a time on
// this worker. While another one runs, it returns conflict at once. One
// that's stopping is waited for, since the master goes on as soon as it
// has cancelled an operation, such as with the deploy that replaces it,
// while docker stack deploy has KillAfter to exit: until it has ended, ctx
// is done, or KillAfter and stopMargin have passed, which is conflict too.
func (d *Driver) lockStack(ctx context.Context, stack string) (func(), error) {
	limit := d.opts.KillAfter + stopMargin
	var expired <-chan time.Time
	for {
		d.mu.Lock()
		held := d.operations[stack]
		if held == nil {
			op := &operation{ctx: ctx, done: make(chan struct{})}
			d.operations[stack] = op
			d.mu.Unlock()
			return func() {
				d.mu.Lock()
				defer d.mu.Unlock()
				delete(d.operations, stack)
				close(op.done)
			}, nil
		}
		d.mu.Unlock()
		if held.ctx.Err() == nil {
			return nil, protocol.Errorf(protocol.CodeConflict, "a deploy of the stack %s is running on this worker", stack)
		}
		if expired == nil {
			d.opts.Log.Info("waiting for the stack's last operation, which is stopping", "stack", stack)
			t := time.NewTimer(limit)
			defer t.Stop()
			expired = t.C
		}
		select {
		case <-held.done:
		case <-ctx.Done():
		case <-expired:
			return nil, protocol.Errorf(protocol.CodeConflict,
				"a deploy of the stack %s was stopped, and still hasn't ended on this worker after %s", stack, limit)
		}
		// Whichever came first, nothing starts for a caller that's gone.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

// lockService takes the stack of the service with the ID, as lockStack
// does, and returns the service as it is then: a deploy that it waited for
// may have changed it, and Swarm refuses an update of an older version.
// check refuses a service that the operation isn't for.
func (d *Driver) lockService(ctx context.Context, id string, check func(swarm.Service) error) (swarm.Service, func(), error) {
	inspect := func() (swarm.Service, error) {
		s, err := d.inspectService(ctx, id)
		if err == nil {
			err = check(s)
		}
		return s, err
	}
	s, err := inspect()
	if err != nil {
		return swarm.Service{}, nil, err
	}
	unlock, err := d.lockStack(ctx, s.Spec.Labels[labelNamespace])
	if err != nil {
		return swarm.Service{}, nil, err
	}
	if s, err = inspect(); err != nil {
		unlock()
		return swarm.Service{}, nil, err
	}
	return s, unlock, nil
}
