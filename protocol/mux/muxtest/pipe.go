// Package muxtest is an in-memory connection for the tests of package mux
// and of its users: Pipe connects two transports, as a WebSocket would,
// and Drop drops the connection, as a network that fails would.
package muxtest

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/analitika-tech/mylab/protocol/mux"
)

// ErrDropped is what a read or a write returns once the connection
// dropped.
var ErrDropped = errors.New("muxtest: the connection dropped")

// state is what both ends of a pipe share.
type state struct {
	once   sync.Once
	closed chan struct{}
	// err is what the ends' reads and writes return once closed: a
	// *mux.CloseError, or ErrDropped.
	err error
}

func (s *state) close(err error) {
	s.once.Do(func() {
		s.err = err
		close(s.closed)
	})
}

// Conn is an end of a pipe: a mux.Transport.
type Conn struct {
	in  <-chan []byte
	out chan<- []byte
	s   *state

	mu sync.Mutex
	// sent are the frames that this end wrote, for the tests.
	sent [][]byte
}

// Pipe returns the two ends of a new connection. Each frame that one end
// writes, the other reads, in order. Each direction holds up to 64 frames
// that the other end hasn't read; a write beyond that waits.
func Pipe() (a, b *Conn) {
	ab, ba := make(chan []byte, 64), make(chan []byte, 64)
	s := &state{closed: make(chan struct{})}
	return &Conn{in: ba, out: ab, s: s}, &Conn{in: ab, out: ba, s: s}
}

// ReadFrame returns the next frame that the other end wrote, or, once the
// connection has ended, a *mux.CloseError with the code and the reason of
// the end that closed it, or ErrDropped.
func (c *Conn) ReadFrame(ctx context.Context) ([]byte, error) {
	select {
	case <-c.s.closed:
		return nil, c.s.err
	default:
	}
	select {
	case b := <-c.in:
		return b, nil
	case <-c.s.closed:
		return nil, c.s.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// WriteFrame sends a copy of the frame to the other end.
func (c *Conn) WriteFrame(ctx context.Context, frame []byte) error {
	b := slices.Clone(frame)
	select {
	case <-c.s.closed:
		return c.s.err
	default:
	}
	select {
	case c.out <- b:
		c.mu.Lock()
		c.sent = append(c.sent, b)
		c.mu.Unlock()
		return nil
	case <-c.s.closed:
		return c.s.err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Close closes the connection with the code and the reason, which both
// ends' reads return as a *mux.CloseError.
func (c *Conn) Close(code int, reason string) error {
	c.s.close(&mux.CloseError{Code: code, Reason: reason})
	return nil
}

// Drop drops the connection: both ends' reads and writes fail with
// ErrDropped.
func (c *Conn) Drop() {
	c.s.close(ErrDropped)
}

// Sent returns the frames that this end wrote, in order.
func (c *Conn) Sent() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent)
}

// Closed returns how the connection ended: a *mux.CloseError, ErrDropped,
// or nil while it hasn't.
func (c *Conn) Closed() error {
	select {
	case <-c.s.closed:
		return c.s.err
	default:
		return nil
	}
}
