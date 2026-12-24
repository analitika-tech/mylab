package gateway

import (
	"context"
	"time"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// Dispatcher reaches a given worker for the services (DESIGN §3): Call and
// Open make unary and streaming calls to it through Mux. It never chooses
// a worker: the caller names it, as the orchestrator routes. The Gateway
// implements it, and tests fake it.
type Dispatcher interface {
	// Mux returns the multiplexer of the connected worker with the ID,
	// to call the command on. It fails at once with worker_unavailable
	// when the worker isn't connected, and with unsupported_command when
	// the worker doesn't serve the command, which isn't sent.
	Mux(workerID, cmd string) (*mux.Mux, error)
}

// welcomeWait is how long Mux waits for a connection's welcome: its
// handshake only checks the worker again before it sends it.
const welcomeWait = 10 * time.Second

// Mux returns the multiplexer of the connected worker with the ID, to call
// the command on, as Dispatcher says. A connection whose handshake hasn't
// sent welcome yet is waited for, up to welcomeWait: the worker reads
// nothing before welcome, and drops a connection whose first frame is a
// request (§9.2).
func (g *Gateway) Mux(workerID, cmd string) (*mux.Mux, error) {
	c, ok := g.welcomedConn(workerID)
	switch {
	case !ok:
		return nil, protocol.Errorf(protocol.CodeWorkerUnavailable, "worker %s isn't connected", workerID)
	case !c.caps[cmd]:
		return nil, protocol.Errorf(protocol.CodeUnsupportedCommand, "worker %s doesn't serve %s", workerID, cmd)
	}
	return c.m, nil
}

// welcomedConn returns the worker's connection once its handshake has
// ended, and whether it's still registered then: a handshake that refuses
// the connection removes it. A connection that ends meanwhile is returned
// as it is, and its calls fail with worker_disconnected.
func (g *Gateway) welcomedConn(workerID string) (*conn, bool) {
	g.mu.Lock()
	c, ok := g.conns[workerID]
	g.mu.Unlock()
	if !ok {
		return nil, false
	}
	t := time.NewTimer(welcomeWait)
	defer t.Stop()
	select {
	case <-c.welcomed:
	case <-c.m.Done():
	case <-t.C:
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return c, g.conns[workerID] == c
}

// Call calls the unary command c on the worker with the ID, through d. A
// failure is a *protocol.Error, such as worker_unavailable, or
// worker_disconnected when the connection drops while the call waits.
func Call[Req, Resp any](ctx context.Context, d Dispatcher, workerID string, c protocol.Unary[Req, Resp], req Req) (Resp, error) {
	m, err := d.Mux(workerID, c.Name)
	if err != nil {
		var zero Resp
		return zero, err
	}
	return mux.Call(ctx, m, c, req)
}

// Open opens the streaming command c on the worker with the ID, through d.
func Open[Req, Item, End any](ctx context.Context, d Dispatcher, workerID string, c protocol.Streaming[Req, Item, End], req Req) (*mux.Stream[Item, End], error) {
	m, err := d.Mux(workerID, c.Name)
	if err != nil {
		return nil, err
	}
	return mux.Open(ctx, m, c, req)
}
