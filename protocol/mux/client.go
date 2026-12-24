package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

// errNoDeadline refuses a call whose context has no deadline, which the
// request's timeout_ms comes from.
var errNoDeadline = errors.New("mux: a call needs a context with a deadline")

// call is a request that this side made.
type call struct {
	id     string
	cmd    string
	stream bool
	// release frees the call's slot, once.
	release func()

	mu sync.Mutex
	// terminal is the response, or the stream's end, once it came, and
	// err the call's failure, such as worker_disconnected.
	terminal *protocol.Frame
	err      error
	// signal wakes the caller when something comes.
	signal chan struct{}
	// items hold the stream's items that the caller hasn't read, lastSeq
	// the number of the last one, granted the credits that the peer may
	// still use, and consumed the items read since the last grant.
	items    []json.RawMessage
	lastSeq  int64
	granted  int64
	consumed int64
	// inputCredits are the input frames that this side may still send,
	// and inputSignal wakes a sender that waits for some.
	inputCredits int64
	inputSignal  chan struct{}
}

// receive takes a frame of the call's: a response, a stream frame or a
// stream's end. A frame of the wrong kind, a gap in the items' numbers, or
// an item without credit, is a protocol error.
func (c *call) receive(m *Mux, f protocol.Frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case f.Type == protocol.TypeStream && !c.stream:
		return &protocol.Violation{Reason: "a stream frame for the unary request " + c.id}
	case f.Type == protocol.TypeStreamEnd && !c.stream:
		return &protocol.Violation{Reason: "a stream_end for the unary request " + c.id}
	case f.Type == protocol.TypeResponse && c.stream && *f.OK:
		// A server that doesn't know the command answers with a
		// response, which is an error.
		return &protocol.Violation{Reason: "a successful response for the streaming request " + c.id}
	case f.Type == protocol.TypeStream:
		if f.Seq != c.lastSeq+1 {
			return &protocol.Violation{Reason: fmt.Sprintf("stream item %d after %d", f.Seq, c.lastSeq)}
		}
		if c.granted <= 0 {
			return &protocol.Violation{Reason: "a stream item without credit"}
		}
		c.granted--
		c.lastSeq = f.Seq
		c.items = append(c.items, f.Payload)
	default:
		c.terminal = &f
		m.mu.Lock()
		delete(m.calls, c.id)
		m.mu.Unlock()
		c.release()
	}
	signal(c.signal)
	return nil
}

// fail fails the call with err, unless it ended.
func (c *call) fail(err error) {
	c.mu.Lock()
	if c.terminal == nil && c.err == nil {
		c.err = err
	}
	c.mu.Unlock()
	c.release()
	signal(c.signal)
	signal(c.inputSignal)
}

// ctxError returns the error of a call of cmd whose context ended first:
// a *protocol.Error, deadline_exceeded or cancelled, which wraps the
// context's cause too, so that errors.Is finds context.DeadlineExceeded or
// context.Canceled.
func ctxError(ctx context.Context, cmd string) error {
	pe := protocol.Errorf(protocol.CodeCancelled, "the call of %s was cancelled", cmd)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		pe = protocol.Errorf(protocol.CodeDeadlineExceeded, "no answer to %s within its timeout", cmd)
	}
	return fmt.Errorf("mux: %w: %w", pe, context.Cause(ctx))
}

// addInputCredits adds the input credits that the serving side granted.
func (c *call) addInputCredits(n int64) error {
	c.mu.Lock()
	c.inputCredits += n
	credits := c.inputCredits
	c.mu.Unlock()
	if credits > protocol.MaxCredits {
		return &protocol.Violation{Reason: fmt.Sprintf("%d input credits outstanding, over %d", credits, protocol.MaxCredits)}
	}
	signal(c.inputSignal)
	return nil
}

// start sends the request of a new call of cmd, with the payload, whose
// timeout comes from ctx's deadline.
func (m *Mux) start(ctx context.Context, cmd string, payload any, stream bool) (*call, time.Time, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, time.Time{}, errNoDeadline
	}
	if ctx.Err() != nil {
		return nil, time.Time{}, ctxError(ctx, cmd)
	}
	p, err := marshal(payload)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("mux: the payload of %s: %w", cmd, err)
	}
	// A slot first: beyond max_concurrent_requests, a call waits for one.
	select {
	case m.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, time.Time{}, ctxError(ctx, cmd)
	case <-m.done:
		return nil, time.Time{}, errDisconnected
	}
	var once sync.Once
	c := &call{
		id: protocol.NewID(), cmd: cmd, stream: stream,
		release:      func() { once.Do(func() { <-m.slots }) },
		signal:       make(chan struct{}, 1),
		granted:      int64(m.limits.InitialCredits),
		inputCredits: int64(m.limits.InitialCredits),
		inputSignal:  make(chan struct{}, 1),
	}
	m.mu.Lock()
	select {
	case <-m.done:
		m.mu.Unlock()
		c.release()
		return nil, time.Time{}, errDisconnected
	default:
	}
	m.calls[c.id] = c
	m.mu.Unlock()
	timeout := time.Until(deadline)
	if timeout <= 0 {
		m.forget(c)
		return nil, time.Time{}, ctxError(ctx, cmd)
	}
	// Round up, so that a timeout under a millisecond is still one.
	ms := (timeout + time.Millisecond - 1) / time.Millisecond
	err = m.send(ctx, protocol.Frame{
		V: protocol.Version, Type: protocol.TypeRequest, ID: c.id, Cmd: cmd, TimeoutMS: int64(ms), Payload: p,
	})
	if err != nil {
		m.forget(c)
		return nil, time.Time{}, err
	}
	return c, deadline, nil
}

// forget forgets the call, whose later frames are dropped, and frees its
// slot.
func (m *Mux) forget(c *call) {
	m.mu.Lock()
	delete(m.calls, c.id)
	m.mu.Unlock()
	c.release()
}

// cancelCall forgets the call, and tells the peer to cancel it.
func (m *Mux) cancelCall(c *call) {
	m.forget(c)
	m.sendNow(protocol.Frame{V: protocol.Version, Type: protocol.TypeCancel, Re: c.id})
}

// CallRaw calls the unary command cmd with the payload, which is
// marshalled unless it's a json.RawMessage, and returns the response's
// payload. The request's timeout is ctx's deadline: a ctx without one is
// refused. This side has at most the limit's max_concurrent_requests calls
// in flight, streams included: a call beyond them waits for one to end,
// within its deadline. When ctx is done first, CallRaw sends cancel and
// returns at once, with deadline_exceeded or cancelled, which wraps ctx's
// cause; should ctx not end it, the call fails with
// deadline_exceeded DeadlineGrace after the deadline. A response with an
// error returns it as a *protocol.Error, and a connection that drops,
// worker_disconnected.
func (m *Mux) CallRaw(ctx context.Context, cmd string, payload any) (json.RawMessage, error) {
	c, deadline, err := m.start(ctx, cmd, payload, false)
	if err != nil {
		return nil, err
	}
	grace := time.NewTimer(time.Until(deadline) + DeadlineGrace)
	defer grace.Stop()
	for {
		c.mu.Lock()
		f, cerr := c.terminal, c.err
		c.mu.Unlock()
		switch {
		case cerr != nil:
			return nil, cerr
		case f != nil && f.Error != nil:
			return nil, f.Error
		case f != nil:
			return f.Payload, nil
		}
		select {
		case <-c.signal:
		case <-ctx.Done():
			m.cancelCall(c)
			return nil, ctxError(ctx, cmd)
		case <-grace.C:
			m.cancelCall(c)
			return nil, protocol.Errorf(protocol.CodeDeadlineExceeded, "no answer to %s within its timeout", cmd)
		}
	}
}

// ClientStream is a streaming call: its items, its end, and its input.
type ClientStream struct {
	m     *Mux
	c     *call
	ctx   context.Context
	stop  func() bool
	grace *time.Timer
	// end is the end's payload, once Recv returned io.EOF.
	end json.RawMessage
}

// OpenRaw starts a call of the streaming command cmd with the payload.
// Its timeout is ctx's deadline, as for CallRaw, and ctx governs the whole
// stream: when it's done before the end, the stream sends cancel, and Recv
// returns ctx's cause. The caller reads the items with Recv, and closes the
// stream when it's done with it.
func (m *Mux) OpenRaw(ctx context.Context, cmd string, payload any) (*ClientStream, error) {
	c, deadline, err := m.start(ctx, cmd, payload, true)
	if err != nil {
		return nil, err
	}
	s := &ClientStream{m: m, c: c, ctx: ctx, grace: time.NewTimer(time.Until(deadline) + DeadlineGrace)}
	s.stop = context.AfterFunc(ctx, func() {
		c.mu.Lock()
		ended := c.terminal != nil || c.err != nil
		if !ended {
			c.err = ctxError(ctx, cmd)
		}
		c.mu.Unlock()
		if !ended {
			m.cancelCall(c)
			signal(c.signal)
			signal(c.inputSignal)
		}
	})
	return s, nil
}

// Recv returns the stream's next item. Once the items are done, it returns
// io.EOF, after a successful end, whose payload End returns, or the end's
// error, a *protocol.Error. It returns worker_disconnected when the
// connection drops, ctx's cause when the stream's context ends first, and
// deadline_exceeded when nothing ends the stream DeadlineGrace after its
// deadline. Reading items grants the serving side more credits,
// protocol.CreditBatch at a time.
func (s *ClientStream) Recv() (json.RawMessage, error) {
	c := s.c
	for {
		c.mu.Lock()
		if len(c.items) > 0 && c.err == nil {
			p := c.items[0]
			c.items = c.items[1:]
			c.consumed++
			var grant int64
			if c.consumed >= protocol.CreditBatch && c.terminal == nil {
				grant, c.consumed = c.consumed, 0
				c.granted += grant
			}
			c.mu.Unlock()
			if grant > 0 {
				if err := s.m.send(s.ctx, protocol.Frame{V: protocol.Version, Type: protocol.TypeCredit, Re: c.id, N: grant}); err != nil {
					return nil, err
				}
			}
			return p, nil
		}
		f, err := c.terminal, c.err
		c.mu.Unlock()
		switch {
		case err != nil:
			s.finish()
			return nil, err
		case f != nil && f.Error != nil:
			s.finish()
			return nil, f.Error
		case f != nil:
			s.finish()
			s.end = f.Payload
			return nil, io.EOF
		}
		select {
		case <-c.signal:
		case <-s.grace.C:
			c.fail(protocol.Errorf(protocol.CodeDeadlineExceeded, "the stream of %s didn't end within its timeout", c.cmd))
			s.m.cancelCall(c)
		}
	}
}

// finish releases what the stream holds, once it has ended.
func (s *ClientStream) finish() {
	s.stop()
	s.grace.Stop()
}

// End returns the payload of the stream's end, once Recv has returned
// io.EOF.
func (s *ClientStream) End() json.RawMessage {
	return s.end
}

// Send sends input into the stream, a payload of at most the limit's
// max_stream_payload_bytes. At zero input credits, it blocks until the
// serving side grants more, or the stream ends.
func (s *ClientStream) Send(payload any) error {
	c := s.c
	p, err := marshal(payload)
	if err != nil {
		return fmt.Errorf("mux: input of %s: %w", c.cmd, err)
	}
	if len(p) > s.m.limits.MaxStreamPayloadBytes {
		return protocol.Errorf(protocol.CodeLimitExceeded, "input of %d bytes, over the limit of %d", len(p),
			s.m.limits.MaxStreamPayloadBytes)
	}
	for {
		c.mu.Lock()
		switch {
		case c.err != nil:
			err := c.err
			c.mu.Unlock()
			return err
		case c.terminal != nil:
			c.mu.Unlock()
			return errStreamEnded
		case c.inputCredits > 0:
			c.inputCredits--
			c.mu.Unlock()
			return s.m.send(s.ctx, protocol.Frame{V: protocol.Version, Type: protocol.TypeInput, Re: c.id, Payload: p})
		}
		c.mu.Unlock()
		select {
		case <-c.inputSignal:
		case <-s.ctx.Done():
			return ctxError(s.ctx, c.cmd)
		}
	}
}

// Close ends the stream: unless it has ended, it sends cancel, and Recv
// returns an error. It's safe to call more than once.
func (s *ClientStream) Close() {
	c := s.c
	c.mu.Lock()
	ended := c.terminal != nil || c.err != nil
	if !ended {
		c.err = errStreamClosed
	}
	c.mu.Unlock()
	if !ended {
		s.m.cancelCall(c)
		signal(c.signal)
		signal(c.inputSignal)
	}
	s.finish()
}

// errStreamClosed is what Recv returns once Close closed the stream.
var errStreamClosed = errors.New("mux: the stream was closed")
