package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/protocol"
)

// served is a request that this side serves.
type served struct {
	m      *Mux
	id     string
	cmd    string
	stream bool
	ctx    context.Context
	cancel context.CancelCauseFunc
	// finished is closed once the terminal frame is sent, or the
	// connection dropped.
	finished   chan struct{}
	finishOnce sync.Once

	// sendMu orders the frames of the request: an item is queued under
	// it, and the terminal frame too, once ended is set, so that no item
	// follows it.
	sendMu sync.Mutex
	ended  bool

	mu sync.Mutex
	// credits are the items that the handler may still send, and
	// creditSignal wakes a sender that waits for credits. seq, the number
	// of the last item sent, is guarded by sendMu.
	credits      int64
	seq          int64
	creditSignal chan struct{}
	// input holds the input that the handler hasn't read; inputCredits
	// are the input frames that the peer may still send, and consumed the
	// input read since the last grant.
	input        []json.RawMessage
	inputCredits int64
	consumed     int64
	inputSignal  chan struct{}
}

// outcome is what a handler returned.
type outcome struct {
	value any
	err   error
}

// serve starts serving a request, or answers it at once: unsupported_command
// for a command without a handler, and busy beyond the limit of concurrent
// requests.
func (m *Mux) serve(f protocol.Frame) error {
	m.mu.Lock()
	if _, ok := m.serving[f.ID]; ok {
		m.mu.Unlock()
		return &protocol.Violation{Reason: "a request with the ID of a request in flight: " + f.ID}
	}
	h, ok := m.handlers[f.Cmd]
	if !ok {
		m.mu.Unlock()
		m.answerNow(terminal(f.ID, false, nil, protocol.Errorf(protocol.CodeUnsupportedCommand,
			"the worker doesn't serve %s", f.Cmd)))
		return nil
	}
	isStream := h.stream != nil
	if m.active >= m.limits.MaxConcurrentRequests {
		m.mu.Unlock()
		busy := protocol.Errorf(protocol.CodeBusy, "the worker serves %d requests already", m.limits.MaxConcurrentRequests)
		busy.Retryable = true
		m.answerNow(terminal(f.ID, isStream, nil, busy))
		return nil
	}
	m.active++
	timeout := time.Duration(f.TimeoutMS) * time.Millisecond
	ctx, cancel := context.WithCancelCause(m.base)
	ctx, stopTimeout := context.WithTimeoutCause(ctx, timeout, errTimeout)
	s := &served{
		m: m, id: f.ID, cmd: f.Cmd, stream: isStream,
		ctx: ctx,
		cancel: func(cause error) {
			cancel(cause)
			stopTimeout()
		},
		finished:     make(chan struct{}),
		credits:      int64(m.limits.InitialCredits),
		creditSignal: make(chan struct{}, 1),
		inputCredits: int64(m.limits.InitialCredits),
		inputSignal:  make(chan struct{}, 1),
	}
	m.serving[f.ID] = s
	m.work.Add(2)
	m.mu.Unlock()

	req := Request{ID: f.ID, Cmd: f.Cmd, Payload: f.Payload}
	result := make(chan outcome, 1)
	go func() {
		defer m.work.Done()
		var o outcome
		func() {
			defer func() {
				if r := recover(); r != nil {
					m.log.Error("a handler panicked", "cmd", f.Cmd, "panic", fmt.Sprint(r))
					o = outcome{err: protocol.Errorf(protocol.CodeInternal, "the worker failed to serve %s", f.Cmd)}
				}
			}()
			if isStream {
				o.value, o.err = h.stream(ctx, req, &ServerStream{s: s})
			} else {
				o.value, o.err = h.unary(ctx, req)
			}
		}()
		// The handler no longer counts before its answer goes, so that a
		// caller that sends its next request at once never finds it busy.
		m.mu.Lock()
		m.active--
		m.mu.Unlock()
		result <- o
	}()
	go func() {
		defer m.work.Done()
		select {
		case o := <-result:
			s.finish(&o)
		case <-ctx.Done():
			s.finish(nil)
		}
	}()
	return nil
}

// answerNow sends the frame in the background, so that the reader never
// waits for the writer.
func (m *Mux) answerNow(f protocol.Frame) {
	m.work.Add(1)
	go func() {
		defer m.work.Done()
		m.sendNow(f)
	}()
}

// terminal returns the frame that ends the request with the ID: a response,
// or a stream's end, with the payload, or with the error when it's not nil.
func terminal(re string, stream bool, payload json.RawMessage, err *protocol.Error) protocol.Frame {
	f := protocol.Frame{V: protocol.Version, Type: protocol.TypeResponse, ID: protocol.NewID(), Re: re}
	if stream {
		f.Type = protocol.TypeStreamEnd
	}
	if err != nil {
		f.OK, f.Error = protocol.Bool(false), err
	} else {
		f.OK, f.Payload = protocol.Bool(true), payload
	}
	return f
}

// finish ends the request with its one terminal frame: from o, what the
// handler returned, or, when it's nil, from why the request's context
// ended first. A request whose connection dropped gets none.
func (s *served) finish(o *outcome) {
	s.finishOnce.Do(func() {
		defer close(s.finished)
		defer s.cancel(nil)
		s.sendMu.Lock()
		defer s.sendMu.Unlock()
		s.ended = true
		m := s.m
		m.mu.Lock()
		delete(m.serving, s.id)
		m.mu.Unlock()

		if errors.Is(context.Cause(s.ctx), errDisconnected) {
			return
		}
		payload, perr := s.answer(o)
		f := terminal(s.id, s.stream, payload, perr)
		if err := m.send(context.Background(), f); err != nil && perr == nil {
			// The payload is over the limit: the request gets an error
			// instead.
			pe, ok := errors.AsType[*protocol.Error](err)
			if !ok {
				return
			}
			m.sendNow(terminal(s.id, s.stream, nil, pe))
		}
	})
}

// answer returns the payload, or the error, that ends the request.
func (s *served) answer(o *outcome) (json.RawMessage, *protocol.Error) {
	if o != nil && o.err == nil {
		if o.value == nil {
			s.m.log.Error("a handler returned without an answer", "cmd", s.cmd)
			return nil, protocol.Errorf(protocol.CodeInternal, "the worker returned no answer to %s", s.cmd)
		}
		p, err := marshal(o.value)
		if err != nil {
			s.m.log.Error("a handler's answer doesn't marshal", "cmd", s.cmd, "error", err.Error())
			return nil, protocol.Errorf(protocol.CodeInternal, "the worker's answer to %s doesn't marshal", s.cmd)
		}
		return p, nil
	}
	if s.ctx.Err() != nil {
		switch cause := context.Cause(s.ctx); {
		case errors.Is(cause, errCancelFrame):
			return nil, protocol.Errorf(protocol.CodeCancelled, "the request was cancelled")
		case errors.Is(cause, errTimeout):
			return nil, protocol.Errorf(protocol.CodeDeadlineExceeded, "the request took longer than its timeout")
		}
	}
	if o == nil {
		return nil, protocol.Errorf(protocol.CodeInternal, "the worker stopped serving %s", s.cmd)
	}
	if pe, ok := errors.AsType[*protocol.Error](o.err); ok {
		return nil, pe
	}
	s.m.log.Error("a handler failed", "cmd", s.cmd, "error", o.err.Error())
	return nil, protocol.Errorf(protocol.CodeInternal, "the worker failed to serve %s", s.cmd)
}

// addCredits adds the credits that the caller granted. More than
// protocol.MaxCredits outstanding is a protocol error.
func (s *served) addCredits(n int64) error {
	s.mu.Lock()
	s.credits += n
	credits := s.credits
	s.mu.Unlock()
	if credits > protocol.MaxCredits {
		return &protocol.Violation{Reason: fmt.Sprintf("%d credits outstanding on a stream, over %d", credits, protocol.MaxCredits)}
	}
	signal(s.creditSignal)
	return nil
}

// receiveInput queues input for the handler. Input without credit is a
// protocol error.
func (s *served) receiveInput(p json.RawMessage) error {
	s.mu.Lock()
	if !s.stream || s.inputCredits <= 0 {
		s.mu.Unlock()
		return &protocol.Violation{Reason: "input without credit, or into a request that isn't a stream"}
	}
	s.inputCredits--
	s.input = append(s.input, p)
	s.mu.Unlock()
	signal(s.inputSignal)
	return nil
}

// signal wakes whoever waits on ch, if anyone.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// ServerStream is the stream of a request that a StreamHandler serves.
type ServerStream struct {
	s *served
}

// errStreamEnded is the error of a send to a stream whose request ended.
var errStreamEnded = errors.New("mux: the stream's request ended")

// Send sends an item, a payload of at most the limit's
// max_stream_payload_bytes, which is marshalled unless it's a
// json.RawMessage. At zero credits, it blocks until the caller grants more,
// or the request ends. Items are sent in the order of the calls.
func (st *ServerStream) Send(item any) error {
	s := st.s
	p, err := marshal(item)
	if err != nil {
		return fmt.Errorf("mux: a stream item of %s: %w", s.cmd, err)
	}
	if len(p) > s.m.limits.MaxStreamPayloadBytes {
		return protocol.Errorf(protocol.CodeLimitExceeded, "a stream item of %d bytes, over the limit of %d", len(p),
			s.m.limits.MaxStreamPayloadBytes)
	}
	// A credit first, which the item uses.
	for {
		s.mu.Lock()
		if s.credits > 0 {
			s.credits--
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		select {
		case <-s.creditSignal:
		case <-s.finished:
			return errStreamEnded
		case <-s.ctx.Done():
			return fmt.Errorf("mux: %w", context.Cause(s.ctx))
		}
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.ended || s.ctx.Err() != nil {
		return errStreamEnded
	}
	s.seq++
	return s.m.send(s.ctx, protocol.Frame{
		V: protocol.Version, Type: protocol.TypeStream, ID: protocol.NewID(), Re: s.id, Seq: s.seq, Payload: p,
	})
}

// Recv returns the next input that the caller sent, and blocks until
// there's some, or the request ends. Reading input grants the caller more,
// protocol.CreditBatch at a time.
func (st *ServerStream) Recv() (json.RawMessage, error) {
	s := st.s
	for {
		s.mu.Lock()
		if len(s.input) > 0 {
			p := s.input[0]
			s.input = s.input[1:]
			s.consumed++
			var grant int64
			if s.consumed >= protocol.CreditBatch {
				grant, s.consumed = s.consumed, 0
				s.inputCredits += grant
			}
			s.mu.Unlock()
			if grant > 0 {
				err := s.m.send(s.ctx, protocol.Frame{V: protocol.Version, Type: protocol.TypeCredit, Re: s.id, N: grant})
				if err != nil {
					return nil, err
				}
			}
			return p, nil
		}
		s.mu.Unlock()
		select {
		case <-s.inputSignal:
		case <-s.finished:
			return nil, errStreamEnded
		case <-s.ctx.Done():
			return nil, fmt.Errorf("mux: %w", context.Cause(s.ctx))
		}
	}
}
