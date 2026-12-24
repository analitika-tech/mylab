// Package mux is the multiplexer of protocol v1 (DESIGN §9.3), which both
// sides use: it carries requests, streams and events over one connection,
// a Transport that moves raw frames, and encodes and decodes the frames
// itself.
//
// The master calls: CallRaw sends a request and waits for its response,
// and OpenRaw starts a streaming request, whose items it receives in order,
// into which it sends input, and which it closes. A call takes its timeout
// from its context's deadline. The worker serves: it registers a handler
// per command, which runs under the request's timeout, and is cancelled by
// a cancel frame or when the connection drops. Either side sends events by
// name, and registers a handler per event name.
//
// Streams use credits (DESIGN §9.3): a stream starts with
// protocol.DefaultLimits.InitialCredits, each item uses one, and the
// calling side grants more, protocol.CreditBatch at a time, as its consumer
// reads the items; at zero, the producer blocks. Input works the same way
// in the other direction. A side that breaks the protocol, such as by
// sending an item without credit, or a frame that isn't valid, gets its
// connection closed with protocol.CloseProtocolError.
//
// Call, Handle, Open and HandleStream are the typed forms, which take a
// command's declaration (protocol.Unary, protocol.Streaming).
package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

// Transport moves the frames of one connection: each is one message. Its
// methods may be called from several goroutines at once: ReadFrame from
// one, and WriteFrame from another.
type Transport interface {
	// ReadFrame returns the next frame. Once the connection has ended, it
	// returns an error: a *CloseError when the peer closed it with a code.
	ReadFrame(ctx context.Context) ([]byte, error)
	// WriteFrame sends a frame.
	WriteFrame(ctx context.Context, frame []byte) error
	// Close closes the connection with the code and the reason.
	Close(code int, reason string) error
}

// CloseError is the end of a connection that a side closed with a code,
// such as protocol.CloseReplaced, and a reason.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("mux: the connection closed with %d %q", e.Code, e.Reason)
}

const (
	// OutboundQueue is how many encoded frames wait for the writer: a
	// side that sends more blocks until they're written.
	OutboundQueue = 256
	// DeadlineGrace is how long a call waits for its terminal frame once
	// its deadline has passed, should its context not end it, before it
	// fails with deadline_exceeded.
	DeadlineGrace = 5 * time.Second
	// maxCloseReason is the length of the longest reason of a WebSocket
	// close frame.
	maxCloseReason = 123
)

// errDisconnected is the error of the calls and the handlers in flight
// when the connection drops.
var errDisconnected = &protocol.Error{Code: protocol.CodeWorkerDisconnected, Message: "the connection dropped"}

// The causes of the cancellation of a handler.
var (
	errCancelFrame = errors.New("mux: the caller cancelled the request")
	errTimeout     = errors.New("mux: the request's timeout passed")
)

// Options configure a Mux.
type Options struct {
	// Limits are the connection's limits: protocol.DefaultLimits when
	// it's the zero Limits.
	Limits protocol.Limits
	// Log gets the handlers' panics, the unknown events, at debug level,
	// and the protocol errors, at warning level. Nil logs nothing.
	Log *slog.Logger
}

// Mux is the multiplexer of one connection. Register the handlers, then
// Run it: it serves until the connection ends. Its methods are safe for
// concurrent use.
type Mux struct {
	t      Transport
	limits protocol.Limits
	log    *slog.Logger
	// out holds the encoded frames for the writer.
	out chan []byte
	// slots holds a token for each of this side's calls in flight: at
	// most the limit's max_concurrent_requests, so that the serving side
	// is never busy for want of them.
	slots chan struct{}
	// done is closed once the connection has ended, and err says why.
	done     chan struct{}
	doneOnce sync.Once
	err      error
	// base is the context of the handlers, which ends with the
	// connection.
	base       context.Context
	cancelBase context.CancelCauseFunc

	mu       sync.Mutex
	handlers map[string]handler
	events   map[string]func(ctx context.Context, payload json.RawMessage)
	// calls are this side's requests in flight, and serving the requests
	// that it serves, by their IDs.
	calls   map[string]*call
	serving map[string]*served
	// active counts the handlers that run.
	active int
	// work counts the goroutines that Run waits for.
	work sync.WaitGroup
}

// handler is the handler of a command: unary or streaming.
type handler struct {
	unary  Handler
	stream StreamHandler
}

// New returns a Mux of the connection t.
func New(t Transport, opts Options) *Mux {
	limits := opts.Limits
	if limits == (protocol.Limits{}) {
		limits = protocol.DefaultLimits
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	base, cancel := context.WithCancelCause(context.Background())
	return &Mux{
		t:          t,
		limits:     limits,
		log:        log,
		out:        make(chan []byte, OutboundQueue),
		slots:      make(chan struct{}, limits.MaxConcurrentRequests),
		done:       make(chan struct{}),
		base:       base,
		cancelBase: cancel,
		handlers:   map[string]handler{},
		events:     map[string]func(context.Context, json.RawMessage){},
		calls:      map[string]*call{},
		serving:    map[string]*served{},
	}
}

// Request is a request that a handler serves.
type Request struct {
	ID  string
	Cmd string
	// Payload is the request's payload, or nil.
	Payload json.RawMessage
}

// Handler serves a unary command. Its context ends at the request's
// timeout, on a cancel frame, and when the connection drops. It returns
// the response's payload, which is marshalled unless it's a
// json.RawMessage, or an error: a *protocol.Error as it is, and any other
// as internal. Returning neither is internal too.
type Handler func(ctx context.Context, req Request) (any, error)

// StreamHandler serves a streaming command, as Handler does, and sends its
// items, and reads its input, through s. It returns the end's payload.
type StreamHandler func(ctx context.Context, req Request, s *ServerStream) (any, error)

// HandleRaw registers h as the handler of the unary command cmd. It's for
// before Run.
func (m *Mux) HandleRaw(cmd string, h Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[cmd] = handler{unary: h}
}

// HandleStreamRaw registers h as the handler of the streaming command cmd.
// It's for before Run.
func (m *Mux) HandleStreamRaw(cmd string, h StreamHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[cmd] = handler{stream: h}
}

// OnEvent registers h as the handler of the events with the name. Events
// are handled one at a time, in their order, so h must be quick. Events
// without a handler are dropped, and logged at debug level.
func (m *Mux) OnEvent(name string, h func(ctx context.Context, payload json.RawMessage)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events[name] = h
}

// Done returns a channel that's closed once the connection has ended.
func (m *Mux) Done() <-chan struct{} {
	return m.done
}

// Err returns why the connection ended, once it has.
func (m *Mux) Err() error {
	select {
	case <-m.done:
		return m.err
	default:
		return nil
	}
}

// ServedStreams returns how many streaming requests this side serves now,
// such as container sessions, log follows and deploys: those that haven't
// sent their stream_end yet.
func (m *Mux) ServedStreams() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.serving {
		if s.stream {
			n++
		}
	}
	return n
}

// Close closes the connection with the code and the reason. Run returns
// once the connection has ended.
func (m *Mux) Close(code int, reason string) {
	_ = m.t.Close(code, truncate(reason))
}

// Run serves the connection until it ends: when the peer closes it, when it
// drops, when Close closes it, when the peer breaks the protocol, which
// closes it with protocol.CloseProtocolError, and when ctx is done, which
// closes it with protocol.CloseShuttingDown. Then it fails the calls in
// flight with worker_disconnected, cancels the handlers, waits until they
// and its goroutines have returned, and returns why the connection ended.
func (m *Mux) Run(ctx context.Context) error {
	readCtx, stopRead := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRead()
	stop := context.AfterFunc(ctx, func() {
		m.Close(protocol.CloseShuttingDown, "shutting down")
		stopRead()
	})
	defer stop()

	events := make(chan protocol.Frame, 64)
	m.work.Add(2)
	go m.write()
	go m.dispatchEvents(events)

	for {
		b, err := m.t.ReadFrame(readCtx)
		if err != nil {
			if ctx.Err() != nil {
				err = fmt.Errorf("mux: %w", context.Cause(ctx))
			}
			m.end(err)
			break
		}
		f, err := protocol.Decode(b)
		if err == nil {
			err = m.dispatch(f, events)
		}
		if err != nil {
			m.protocolError(err)
			break
		}
	}
	close(events)
	m.work.Wait()
	return m.err
}

// protocolError closes the connection, which the peer broke the protocol
// of, with protocol.CloseProtocolError, and ends it.
func (m *Mux) protocolError(err error) {
	m.log.Warn("the peer broke the protocol: closing the connection", "error", err.Error())
	_ = m.t.Close(protocol.CloseProtocolError, truncate(err.Error()))
	m.end(err)
}

// truncate returns the reason, cut to the most that a close frame holds.
func truncate(reason string) string {
	if len(reason) <= maxCloseReason {
		return reason
	}
	return reason[:maxCloseReason]
}

// end ends the connection, for err: it fails the calls in flight and
// cancels the handlers.
func (m *Mux) end(err error) {
	m.doneOnce.Do(func() {
		m.err = err
		close(m.done)
		m.cancelBase(errDisconnected)
		m.mu.Lock()
		calls := m.calls
		m.calls = map[string]*call{}
		m.mu.Unlock()
		for _, c := range calls {
			c.fail(errDisconnected)
		}
	})
}

// write writes the queued frames until the connection ends.
func (m *Mux) write() {
	defer m.work.Done()
	for {
		select {
		case b := <-m.out:
			if err := m.t.WriteFrame(m.base, b); err != nil {
				_ = m.t.Close(protocol.CloseInternalError, "a write failed")
				m.end(fmt.Errorf("mux: write a frame: %w", err))
				return
			}
		case <-m.done:
			return
		}
	}
}

// dispatchEvents hands the events to their handlers, one at a time, until
// the channel closes.
func (m *Mux) dispatchEvents(events <-chan protocol.Frame) {
	defer m.work.Done()
	for f := range events {
		m.mu.Lock()
		h := m.events[f.Name]
		m.mu.Unlock()
		if h == nil {
			m.log.Debug("dropped an event without a handler", "name", f.Name)
			continue
		}
		h(m.base, f.Payload)
	}
}

// send encodes the frame, and queues it for the writer, until ctx is done
// or the connection ends. A frame over the limit isn't sent: it's a
// limit_exceeded error.
func (m *Mux) send(ctx context.Context, f protocol.Frame) error {
	b, err := protocol.Encode(f)
	if err != nil {
		return err
	}
	if len(b) > m.limits.MaxMessageBytes {
		return protocol.Errorf(protocol.CodeLimitExceeded, "a %s frame of %d bytes, over the limit of %d", f.Type,
			len(b), m.limits.MaxMessageBytes)
	}
	select {
	case m.out <- b:
		return nil
	case <-m.done:
		return errDisconnected
	case <-ctx.Done():
		return fmt.Errorf("mux: send a %s frame: %w", f.Type, context.Cause(ctx))
	}
}

// sendNow queues the frame as send does, whatever ctx, as for a cancel
// frame, whose caller's context is done already.
func (m *Mux) sendNow(f protocol.Frame) {
	_ = m.send(context.Background(), f)
}

// marshal returns v in JSON: as it is for a json.RawMessage.
func marshal(v any) (json.RawMessage, error) {
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(v)
}

// dispatch acts on a frame that the peer sent. It returns a
// *protocol.Violation when the frame breaks the protocol.
func (m *Mux) dispatch(f protocol.Frame, events chan<- protocol.Frame) error {
	switch f.Type {
	case protocol.TypeRequest:
		return m.serve(f)
	case protocol.TypeResponse, protocol.TypeStream, protocol.TypeStreamEnd:
		m.mu.Lock()
		c := m.calls[f.Re]
		m.mu.Unlock()
		if c == nil {
			// A late frame, as after a cancel.
			return nil
		}
		return c.receive(m, f)
	case protocol.TypeCredit:
		m.mu.Lock()
		s, c := m.serving[f.Re], m.calls[f.Re]
		m.mu.Unlock()
		switch {
		case s != nil:
			return s.addCredits(f.N)
		case c != nil:
			return c.addInputCredits(f.N)
		}
		return nil
	case protocol.TypeCancel:
		m.mu.Lock()
		s := m.serving[f.Re]
		m.mu.Unlock()
		if s != nil {
			s.cancel(errCancelFrame)
		}
		return nil
	case protocol.TypeInput:
		m.mu.Lock()
		s := m.serving[f.Re]
		m.mu.Unlock()
		if s != nil {
			return s.receiveInput(f.Payload)
		}
		return nil
	case protocol.TypeEvent:
		select {
		case events <- f:
		case <-m.done:
		}
		return nil
	}
	return &protocol.Violation{Reason: "unexpected frame type " + string(f.Type)}
}

// SendEvent sends the event with the name and the payload.
func (m *Mux) SendEvent(ctx context.Context, name string, payload any) error {
	p, err := marshal(payload)
	if err != nil {
		return fmt.Errorf("mux: the payload of the event %s: %w", name, err)
	}
	return m.send(ctx, protocol.Frame{V: protocol.Version, Type: protocol.TypeEvent, ID: protocol.NewID(), Name: name, Payload: p})
}
