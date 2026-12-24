// Package lifecycle runs the master's components (DESIGN §4). It starts them
// in the startup order, keeps them running until the master is told to stop
// or one of them fails, and stops them in reverse order, so that each one
// stops before the components it depends on.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// A Component is a part of the master that runs from startup to shutdown,
// such as the database, the gateway or the HTTP server.
type Component interface {
	// Start starts the component and returns once it's running. ctx bounds
	// the start only: work that the component goes on doing in the
	// background must keep going until Stop.
	Start(ctx context.Context) error
	// Stop stops the component. It waits for the work in flight until ctx
	// is done, and then abandons it.
	Stop(ctx context.Context) error
}

// A Failer is a component whose background work can end on its own, such as
// a server whose listener breaks. When it does, the master shuts down.
type Failer interface {
	Component
	// Failed returns a channel that receives the error that ended the
	// component's background work, if that ever happens.
	Failed() <-chan error
}

// A Group runs components.
type Group struct {
	log         *slog.Logger
	stopTimeout time.Duration
	components  []named
}

type named struct {
	name string
	Component
}

// New returns a Group without components. Its shutdown, every component's
// Stop together, may take up to stopTimeout.
func New(log *slog.Logger, stopTimeout time.Duration) *Group {
	return &Group{log: log, stopTimeout: stopTimeout}
}

// Add adds the component c under name, which logs and errors use. The
// components start in the order they're added.
func (g *Group) Add(name string, c Component) {
	g.components = append(g.components, named{name, c})
}

// Run starts the components in order, then waits until ctx is done or a
// component fails. Then it stops the components that started, in reverse
// order and within the stop timeout.
//
// It returns nil when the components ran until ctx was done and stopped
// cleanly. Otherwise it returns every error: the start or the failure that
// ended the run, and those of the stops.
func (g *Group) Run(ctx context.Context) error {
	var err error
	started := 0
	for _, c := range g.components {
		g.log.Debug("starting component", "component", c.name)
		if err = c.Start(ctx); err != nil {
			err = fmt.Errorf("start %s: %w", c.name, err)
			break
		}
		started++
	}

	if err == nil {
		err = g.wait(ctx, g.components)
	}
	if err == nil {
		g.log.Info("shutting down", "cause", context.Cause(ctx).Error(), "timeout", g.stopTimeout.String())
	} else {
		g.log.Error("shutting down after an error", "error", err.Error(), "timeout", g.stopTimeout.String())
	}

	// ctx is done, or about to be abandoned: the stops get their own
	// deadline.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.stopTimeout)
	defer cancel()
	for i := started - 1; i >= 0; i-- {
		c := g.components[i]
		g.log.Debug("stopping component", "component", c.name)
		if serr := c.Stop(stopCtx); serr != nil {
			err = errors.Join(err, fmt.Errorf("stop %s: %w", c.name, serr))
		}
	}
	return err
}

// wait waits until ctx is done, and returns nil, or until one of the
// components that are Failers fails, and returns its error.
func (g *Group) wait(ctx context.Context, components []named) error {
	failed := make(chan error, len(components))
	done := make(chan struct{})
	defer close(done)
	for _, c := range components {
		f, ok := c.Component.(Failer)
		if !ok {
			continue
		}
		go func() {
			select {
			case err := <-f.Failed():
				failed <- fmt.Errorf("%s failed: %w", c.name, err)
			case <-done:
			}
		}()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}
