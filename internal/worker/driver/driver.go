// Package driver is the worker's seam to an orchestrator (DESIGN §11): a
// driver says whether its runtime is on the host, lists the commands that it
// serves then, each with its handler, and reads its part of the host's facts.
// The drivers are Swarm's (package swarm) and Kubernetes' (package
// kubernetes, K8S-03); both can be active on one host, and their commands
// don't overlap.
//
// The worker is installed before any runtime (WRK-08, P33), and uses what it
// finds: it advertises the commands of the drivers that are active, and asks
// them again every 30 s.
package driver

import (
	"context"

	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// Driver serves an orchestrator's commands on the worker's host.
type Driver interface {
	// Name names the driver in the worker's logs, such as swarm.
	Name() string
	// Active reports whether the driver's runtime is on the host now, so
	// that the worker advertises its commands: the Swarm driver's is
	// Docker's socket and CLI, which it looks for, running nothing; the
	// Kubernetes driver's, credentials whose API server answers /readyz,
	// which it asks within 5 s.
	Active(ctx context.Context) bool
	// Commands returns the commands that the driver serves while it's
	// active, such as swarm.list_nodes, each with its handler. The worker
	// advertises them, with its own core.* commands, as its capabilities.
	Commands() []Command
	// Facts fills in the driver's part of the host's facts, fresh, active
	// or not: an inactive driver says that its runtime is absent. It
	// doesn't fail: what it can't read, it leaves empty, or reports as
	// unreachable, such as a Docker engine that doesn't answer.
	Facts(ctx context.Context, f *protocol.Facts)
}

// Command is a command that a driver serves: exactly one of Unary,
// Stream and Register handles it. Register registers a typed handler, such
// as with mux.HandleStream.
type Command struct {
	Name     string
	Unary    mux.Handler
	Stream   mux.StreamHandler
	Register func(m *mux.Mux)
}

// Register registers the commands' handlers on m.
func Register(m *mux.Mux, cmds []Command) {
	for _, c := range cmds {
		switch {
		case c.Register != nil:
			c.Register(m)
		case c.Stream != nil:
			m.HandleStreamRaw(c.Name, c.Stream)
		default:
			m.HandleRaw(c.Name, c.Unary)
		}
	}
}
