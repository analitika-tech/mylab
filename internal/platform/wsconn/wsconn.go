// Package wsconn is the WebSocket transport of the master↔worker protocol
// (DESIGN §9.1, P11), on github.com/coder/websocket, which both sides use:
// a mux.Transport of text messages only, with the subprotocol
// mylab.worker.v1, a read limit of 1 MiB, and pings every 15s, which drop
// the connection when no pong has come for 45s.
package wsconn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The defaults of Options.
const (
	DefaultPingEvery   = 15 * time.Second
	DefaultPongTimeout = 45 * time.Second
)

// Options configure a connection. Its zero value has the defaults; tests
// shorten the intervals.
type Options struct {
	// PingEvery is how often the connection sends a ping.
	PingEvery time.Duration
	// PongTimeout is how long the connection may go without a pong before
	// it's dropped.
	PongTimeout time.Duration
}

func (o Options) withDefaults() Options {
	if o.PingEvery <= 0 {
		o.PingEvery = DefaultPingEvery
	}
	if o.PongTimeout <= 0 {
		o.PongTimeout = DefaultPongTimeout
	}
	return o
}

// The errors of a connection that ended.
var (
	// ErrNoPong is the end of a connection that went PongTimeout without a
	// pong.
	ErrNoPong = errors.New("wsconn: no pong came in time: the connection is dropped")
	// ErrBinary is the end of a connection whose peer sent a binary
	// message, which closed it with protocol.CloseUnsupportedData.
	ErrBinary = errors.New("wsconn: the peer sent a binary message: the connection is closed with 1003")
	// ErrSubprotocol is a connection without the subprotocol
	// mylab.worker.v1, which the other side refused.
	ErrSubprotocol = errors.New("wsconn: the connection doesn't speak " + protocol.Subprotocol)
)

// Conn is a WebSocket connection of the protocol: a mux.Transport. Its
// methods are safe for concurrent use.
type Conn struct {
	ws   *websocket.Conn
	opts Options
	// lastPong is when the last pong came, in Unix nanoseconds, and
	// noPong is set once the keep-alive dropped the connection.
	lastPong atomic.Int64
	noPong   atomic.Bool
	binary   atomic.Bool
	// stop is closed to stop the keep-alive, which closes done once it
	// returned.
	stop     chan struct{}
	stopOnce sync.Once
	done     chan struct{}
}

// New returns the connection of ws, whose subprotocol is mylab.worker.v1:
// it sets the read limit, and starts the keep-alive, which Close stops, as
// does the end of the connection that ReadFrame returns.
func New(ws *websocket.Conn, opts Options) *Conn {
	opts = opts.withDefaults()
	ws.SetReadLimit(int64(protocol.DefaultLimits.MaxMessageBytes))
	c := &Conn{ws: ws, opts: opts, stop: make(chan struct{}), done: make(chan struct{})}
	c.lastPong.Store(time.Now().UnixNano())
	go c.keepAlive()
	return c
}

// Accept accepts the WebSocket handshake of a request, as the master does
// a worker's. The request must offer mylab.worker.v1; one that doesn't
// is closed with 1008, ErrSubprotocol. It checks the request's Origin as
// coder/websocket does: a browser's of another host is refused.
func Accept(w http.ResponseWriter, r *http.Request, opts Options) (*Conn, error) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol.Subprotocol}})
	if err != nil {
		return nil, fmt.Errorf("wsconn: accept: %w", err)
	}
	if ws.Subprotocol() != protocol.Subprotocol {
		_ = ws.Close(websocket.StatusPolicyViolation, "the subprotocol "+protocol.Subprotocol+" is required")
		return nil, ErrSubprotocol
	}
	return New(ws, opts), nil
}

// Dial opens a connection to url, ws:// or wss://, with the request's
// header, such as the worker's Authorization, as the worker does. It
// returns the handshake's response, such as a 401's, when it has one.
func Dial(ctx context.Context, url string, header http.Header, opts Options) (*Conn, *http.Response, error) {
	ws, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader:   header,
		Subprotocols: []string{protocol.Subprotocol},
	})
	if err != nil {
		return nil, resp, fmt.Errorf("wsconn: dial: %w", err)
	}
	if ws.Subprotocol() != protocol.Subprotocol {
		_ = ws.Close(websocket.StatusPolicyViolation, "the subprotocol "+protocol.Subprotocol+" is required")
		return nil, resp, ErrSubprotocol
	}
	return New(ws, opts), resp, nil
}

// keepAlive sends a ping every PingEvery, and drops the connection once
// PongTimeout has passed without a pong. A ping's context is its own:
// coder/websocket closes a connection whose write's context ends, so
// stopping doesn't cancel a ping, which a closed connection ends anyway.
func (c *Conn) keepAlive() {
	defer close(c.done)
	t := time.NewTicker(c.opts.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
		}
		if time.Since(time.Unix(0, c.lastPong.Load())) > c.opts.PongTimeout {
			c.noPong.Store(true)
			_ = c.ws.CloseNow()
			return
		}
		// A ping waits for its pong until the next one is due.
		pctx, cancel := context.WithTimeout(context.Background(), c.opts.PingEvery)
		if c.ws.Ping(pctx) == nil {
			c.lastPong.Store(time.Now().UnixNano())
		}
		cancel()
	}
}

// stopKeepAlive stops the keep-alive: at once, or once the ping in flight
// returns, which it does once the connection is closed.
func (c *Conn) stopKeepAlive() {
	c.stopOnce.Do(func() { close(c.stop) })
}

// ReadFrame returns the next message, a frame. Once the connection has
// ended, it returns why: a *mux.CloseError with the code and the reason
// that the peer closed it with, ErrNoPong, ErrBinary, or the error of the
// network. A binary message closes the connection with
// protocol.CloseUnsupportedData.
func (c *Conn) ReadFrame(ctx context.Context) ([]byte, error) {
	typ, b, err := c.ws.Read(ctx)
	switch {
	case err != nil:
		c.stopKeepAlive()
		if ce, ok := errors.AsType[websocket.CloseError](err); ok {
			return nil, &mux.CloseError{Code: int(ce.Code), Reason: ce.Reason}
		}
		if c.noPong.Load() {
			return nil, ErrNoPong
		}
		if c.binary.Load() {
			return nil, ErrBinary
		}
		return nil, fmt.Errorf("wsconn: read: %w", err)
	case typ != websocket.MessageText:
		c.binary.Store(true)
		_ = c.ws.Close(websocket.StatusUnsupportedData, "text messages only")
		c.stopKeepAlive()
		return nil, ErrBinary
	}
	return b, nil
}

// WriteFrame sends the frame as a text message.
func (c *Conn) WriteFrame(ctx context.Context, frame []byte) error {
	if err := c.ws.Write(ctx, websocket.MessageText, frame); err != nil {
		return fmt.Errorf("wsconn: write: %w", err)
	}
	return nil
}

// Close closes the connection with the code and the reason, and stops the
// keep-alive, which it waits for. It waits for the peer's close, for up to
// 5s, as coder/websocket does.
func (c *Conn) Close(code int, reason string) error {
	c.stopKeepAlive()
	err := c.ws.Close(websocket.StatusCode(code), reason)
	<-c.done
	if err != nil {
		return fmt.Errorf("wsconn: close: %w", err)
	}
	return nil
}
