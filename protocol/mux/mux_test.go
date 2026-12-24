package mux_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
	"github.com/analitika-tech/mylab/protocol/mux/muxtest"
)

// The tests run in synctest bubbles: time is fake, and a test fails when a
// goroutine is left once it returns.

// conn is a master and a worker, connected by a pipe, which run until the
// test closes the connection.
type conn struct {
	t              *testing.T
	master, worker *mux.Mux
	m, w           *muxtest.Conn
	masterErr      chan error
	workerErr      chan error
}

// connect returns a master and a worker that run over a pipe. setup
// registers the worker's handlers before it runs. The connection closes
// when the test ends.
func connect(t *testing.T, setup func(w *mux.Mux)) *conn {
	t.Helper()
	return connectWith(t, mux.Options{}, setup)
}

// connectWith is connect with the master's options.
func connectWith(t *testing.T, masterOpts mux.Options, setup func(w *mux.Mux)) *conn {
	t.Helper()
	m, w := muxtest.Pipe()
	c := &conn{
		t: t, m: m, w: w,
		master: mux.New(m, masterOpts), worker: mux.New(w, mux.Options{}),
		masterErr: make(chan error, 1), workerErr: make(chan error, 1),
	}
	if setup != nil {
		setup(c.worker)
	}
	go func() { c.masterErr <- c.master.Run(context.Background()) }()
	go func() { c.workerErr <- c.worker.Run(context.Background()) }()
	t.Cleanup(c.close)
	return c
}

// close closes the connection, and waits until both sides returned.
func (c *conn) close() {
	c.master.Close(protocol.CloseNormal, "the test ended")
	c.t.Logf("the master's Run returned %v, and the worker's %v", <-c.masterErr, <-c.workerErr)
}

// timeout returns a context with a deadline a minute away.
func timeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// checkCode fails the test unless err is a *protocol.Error with the code,
// which it returns.
func checkCode(t *testing.T, what string, err error, code string) protocol.Error {
	t.Helper()
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok || pe.Code != code {
		t.Errorf("%s = %v, want a %s error", what, err, code)
		return protocol.Error{}
	}
	return *pe
}

// Concurrent unary calls each get their own response. The master has at
// most 64 in flight, the worker's limit, so none is busy: the others wait
// for a slot.
func TestConcurrentCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu            sync.Mutex
			running, most int
		)
		c := connect(t, func(w *mux.Mux) {
			w.HandleRaw("echo", func(_ context.Context, r mux.Request) (any, error) {
				mu.Lock()
				running++
				most = max(most, running)
				mu.Unlock()
				time.Sleep(time.Millisecond)
				mu.Lock()
				running--
				mu.Unlock()
				return r.Payload, nil
			})
		})
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Go(func() {
				got, err := c.master.CallRaw(timeout(t), "echo", map[string]int{"n": i})
				if want := fmt.Sprintf(`{"n":%d}`, i); err != nil || string(got) != want {
					t.Errorf("call %d = %s, %v; want %s", i, got, err, want)
				}
			})
		}
		wg.Wait()
		if most != 64 {
			t.Errorf("the worker ran %d handlers at once, at most; want 64, the limit", most)
		}
	})
}

// A consumer that stops reading leaves the producer blocked after exactly
// 16 items; reading again delivers every item, in order, and the end.
func TestCredits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent atomic.Int64
		c := connect(t, func(w *mux.Mux) {
			w.HandleStreamRaw("count", func(_ context.Context, _ mux.Request, s *mux.ServerStream) (any, error) {
				for i := range 100 {
					if err := s.Send(i); err != nil {
						return nil, err
					}
					sent.Add(1)
				}
				return map[string]int{"total": 100}, nil
			})
		})
		s, err := c.master.OpenRaw(timeout(t), "count", nil)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if n := sent.Load(); n != 16 {
			t.Fatalf("the producer sent %d items before the consumer read any, want 16", n)
		}
		for i := range 100 {
			item, err := s.Recv()
			if err != nil || string(item) != fmt.Sprint(i) {
				t.Fatalf("item %d = %s, %v", i, item, err)
			}
		}
		if _, err := s.Recv(); !errors.Is(err, io.EOF) || string(s.End()) != `{"total":100}` {
			t.Errorf("after the items, Recv = %v, End = %s; want io.EOF, the total", err, s.End())
		}
	})
}

// Cancelling a stream ends it on the worker with stream_end and cancelled,
// and the handler's context is done.
func TestCancelStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handlerDone := make(chan error, 1)
		c := connect(t, func(w *mux.Mux) {
			w.HandleStreamRaw("tail", func(ctx context.Context, _ mux.Request, s *mux.ServerStream) (any, error) {
				for i := 0; ; i++ {
					if err := s.Send(i); err != nil {
						<-ctx.Done()
						handlerDone <- context.Cause(ctx)
						return nil, err
					}
					time.Sleep(time.Second)
				}
			})
		})
		s, err := c.master.OpenRaw(timeout(t), "tail", nil)
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if _, err := s.Recv(); err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
		if _, err := s.Recv(); err == nil {
			t.Error("Recv after Close succeeded")
		}
		if cause := <-handlerDone; cause == nil {
			t.Error("the handler's context isn't done")
		}
		synctest.Wait()
		last := lastFrame(t, c.w)
		if last.Type != protocol.TypeStreamEnd || last.Error == nil || last.Error.Code != protocol.CodeCancelled {
			t.Errorf("the worker's last frame is %+v, want a stream_end with cancelled", last)
		}
		// The late frames after the cancel are dropped, and the
		// connection goes on.
		if _, err := c.master.CallRaw(timeout(t), "nope", nil); !errors.Is(err, &protocol.Error{Code: protocol.CodeUnsupportedCommand}) {
			t.Errorf("a call after the cancel = %v", err)
		}
	})
}

// lastFrame returns the last frame that the end sent.
func lastFrame(t *testing.T, c *muxtest.Conn) protocol.Frame {
	t.Helper()
	sent := c.Sent()
	if len(sent) == 0 {
		t.Fatal("the end sent no frame")
	}
	f, err := protocol.Decode(sent[len(sent)-1])
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// A handler that outlives the request's timeout produces deadline_exceeded,
// at the timeout, even as it runs on. The master's call ends then too.
func TestHandlerOutlivesTimeout(t *testing.T) {
	slow := func(m *mux.Mux) {
		m.HandleRaw("slow", func(context.Context, mux.Request) (any, error) {
			time.Sleep(time.Hour) // ignores its context
			return "late", nil
		})
	}
	synctest.Test(t, func(t *testing.T) {
		// A raw caller, which sends no cancel at the deadline.
		p := newPeer(t, slow)
		start := time.Now()
		p.write(`{"v":1,"type":"request","id":"` + id1 + `","cmd":"slow","timeout_ms":10000}`)
		f := p.read()
		if f.Type != protocol.TypeResponse || f.Error == nil || f.Error.Code != protocol.CodeDeadlineExceeded ||
			time.Since(start) != 10*time.Second {
			t.Errorf("the worker answered %+v after %v, want deadline_exceeded after 10s", f, time.Since(start))
		}
		time.Sleep(time.Hour) // the handler returns, and its answer is dropped
		synctest.Wait()
		if sent := len(p.c.Sent()); sent != 1 {
			t.Errorf("the caller sent %d frames, want 1", sent)
		}
		_ = p.c.Close(protocol.CloseNormal, "done")
		if err := <-p.errs; err == nil {
			t.Error("Run returned nil once the connection closed")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, slow)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		_, err := c.master.CallRaw(ctx, "slow", nil)
		// The worker's answer and the caller's deadline come at once:
		// either way, it's deadline_exceeded.
		if !errors.Is(err, &protocol.Error{Code: protocol.CodeDeadlineExceeded}) || time.Since(start) != 10*time.Second {
			t.Errorf("the call = %v after %v, want deadline_exceeded after 10s", err, time.Since(start))
		}
		time.Sleep(time.Hour)
	})
}

// The 65th concurrent request gets busy, which may be retried, and a
// command without a handler gets unsupported_command. The master here may
// have more calls in flight than the worker serves.
func TestBusyAndUnsupported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		limits := protocol.DefaultLimits
		limits.MaxConcurrentRequests = 128
		c := connectWith(t, mux.Options{Limits: limits}, func(w *mux.Mux) {
			w.HandleRaw("wait", func(ctx context.Context, _ mux.Request) (any, error) {
				select {
				case <-release:
					return "done", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		})
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				if _, err := c.master.CallRaw(timeout(t), "wait", nil); err != nil {
					t.Errorf("one of 64 calls = %v", err)
				}
			})
		}
		synctest.Wait()
		_, err := c.master.CallRaw(timeout(t), "wait", nil)
		if pe := checkCode(t, "the 65th call", err, protocol.CodeBusy); pe.Code != "" && !pe.Retryable {
			t.Error("busy isn't retryable")
		}
		close(release)
		wg.Wait()
		_, err = c.master.CallRaw(timeout(t), "swarm.unknown", nil)
		checkCode(t, "a call of a command without a handler", err, protocol.CodeUnsupportedCommand)
		s, err := c.master.OpenRaw(timeout(t), "swarm.unknown", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Recv()
		checkCode(t, "a stream of a command without a handler", err, protocol.CodeUnsupportedCommand)
	})
}

// A dropped connection fails the calls in flight with worker_disconnected,
// and cancels the handlers.
func TestDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cancelled := make(chan error, 1)
		c := connect(t, func(w *mux.Mux) {
			w.HandleRaw("wait", func(ctx context.Context, _ mux.Request) (any, error) {
				<-ctx.Done()
				cancelled <- context.Cause(ctx)
				return nil, ctx.Err()
			})
			w.HandleStreamRaw("tail", func(ctx context.Context, _ mux.Request, _ *mux.ServerStream) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		})
		s, err := c.master.OpenRaw(timeout(t), "tail", nil)
		if err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 1)
		go func() {
			_, err := c.master.CallRaw(timeout(t), "wait", nil)
			errs <- err
		}()
		synctest.Wait()
		c.m.Drop()
		checkCode(t, "a call in flight", <-errs, protocol.CodeWorkerDisconnected)
		_, err = s.Recv()
		checkCode(t, "a stream in flight", err, protocol.CodeWorkerDisconnected)
		if cause := <-cancelled; cause == nil {
			t.Error("the handler wasn't cancelled")
		}
		_, err = c.master.CallRaw(timeout(t), "wait", nil)
		checkCode(t, "a call once the connection dropped", err, protocol.CodeWorkerDisconnected)
		if !errors.Is(<-c.masterErr, muxtest.ErrDropped) {
			t.Error("the master's Run doesn't return the drop")
		}
		c.masterErr <- nil
	})
}

// peer is a raw end of a pipe, which sends frames to a mux as the test
// writes them.
type peer struct {
	t    *testing.T
	c    *muxtest.Conn
	mux  *mux.Mux
	errs chan error
}

// newPeer returns a mux, set up by setup, that runs against a raw peer.
func newPeer(t *testing.T, setup func(m *mux.Mux)) *peer {
	t.Helper()
	a, b := muxtest.Pipe()
	p := &peer{t: t, c: b, mux: mux.New(a, mux.Options{}), errs: make(chan error, 1)}
	if setup != nil {
		setup(p.mux)
	}
	go func() { p.errs <- p.mux.Run(context.Background()) }()
	return p
}

// write sends a raw frame to the mux.
func (p *peer) write(frame string) {
	p.t.Helper()
	if err := p.c.WriteFrame(p.t.Context(), []byte(frame)); err != nil {
		p.t.Fatal(err)
	}
}

// read returns the next frame that the mux sent.
func (p *peer) read() protocol.Frame {
	p.t.Helper()
	b, err := p.c.ReadFrame(p.t.Context())
	if err != nil {
		p.t.Fatalf("reading a frame: %v", err)
	}
	f, err := protocol.Decode(b)
	if err != nil {
		p.t.Fatal(err)
	}
	return f
}

// checkClosed fails the test unless the mux closed the connection with
// the code, and its Run returned a protocol error.
func (p *peer) checkClosed(code int) {
	p.t.Helper()
	err := <-p.errs
	ce, ok := errors.AsType[*mux.CloseError](p.c.Closed())
	if !ok || ce.Code != code || !protocol.IsViolation(err) {
		p.t.Errorf("the connection ended with %v, and Run returned %v; want %d, a protocol error", p.c.Closed(), err, code)
	}
}

const id1 = "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b"

// A frame with unknown fields decodes; an unknown type closes the
// connection with 1002.
func TestUnknownFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPeer(t, func(m *mux.Mux) {
			m.HandleRaw("ping", func(context.Context, mux.Request) (any, error) { return "pong", nil })
		})
		p.write(`{"v":1,"type":"request","id":"` + id1 + `","cmd":"ping","timeout_ms":1000,"trace":{"span":"x"}}`)
		if f := p.read(); f.Type != protocol.TypeResponse || string(f.Payload) != `"pong"` {
			t.Errorf("the answer to a request with unknown fields is %+v", f)
		}
		p.write(`{"v":1,"type":"telepathy","id":"` + id1 + `"}`)
		p.checkClosed(protocol.CloseProtocolError)
	})
}

// Breaking the rules of streams closes the connection with 1002: an item
// without credit, a gap in the items' numbers, and too many credits.
func TestStreamViolations(t *testing.T) {
	item := func(re string, seq int) string {
		return fmt.Sprintf(`{"v":1,"type":"stream","id":"%s","re":"%s","seq":%d,"payload":%d}`, protocol.NewID(), re, seq, seq)
	}
	for _, tt := range []struct {
		name  string
		frame func(re string) []string
	}{
		{"an item without credit", func(re string) []string {
			var frames []string
			for seq := 1; seq <= 17; seq++ {
				frames = append(frames, item(re, seq))
			}
			return frames
		}},
		{"a gap in the items", func(re string) []string { return []string{item(re, 1), item(re, 3)} }},
		{"a stream frame for a unary call", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPeer(t, nil)
				stream := tt.frame != nil
				go func() {
					if stream {
						// It reads no item, and so grants no more
						// credits than the first 16.
						_, _ = p.mux.OpenRaw(timeout(t), "tail", nil)
						return
					}
					_, _ = p.mux.CallRaw(timeout(t), "get", nil)
				}()
				req := p.read()
				frames := []string{item(req.ID, 1)}
				if stream {
					frames = tt.frame(req.ID)
				}
				for _, f := range frames {
					p.write(f)
				}
				p.checkClosed(protocol.CloseProtocolError)
			})
		})
	}
	t.Run("too many credits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := newPeer(t, func(m *mux.Mux) {
				m.HandleStreamRaw("tail", func(ctx context.Context, _ mux.Request, _ *mux.ServerStream) (any, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				})
			})
			p.write(`{"v":1,"type":"request","id":"` + id1 + `","cmd":"tail","timeout_ms":60000}`)
			synctest.Wait()
			p.write(`{"v":1,"type":"credit","re":"` + id1 + `","n":1009}`)
			p.checkClosed(protocol.CloseProtocolError)
		})
	})
}

// A handler that panics, or returns without an answer, gives internal; a
// call without a deadline is refused; frames over the limits aren't sent.
func TestFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, func(w *mux.Mux) {
			w.HandleRaw("panic", func(context.Context, mux.Request) (any, error) { panic("boom") })
			w.HandleRaw("nothing", func(context.Context, mux.Request) (any, error) { return nil, nil })
			w.HandleRaw("refuse", func(context.Context, mux.Request) (any, error) {
				return nil, protocol.Errorf(protocol.CodeNotManager, "not a manager")
			})
			w.HandleRaw("fail", func(context.Context, mux.Request) (any, error) { return nil, errors.New("disk on fire") })
			w.HandleStreamRaw("big", func(_ context.Context, _ mux.Request, s *mux.ServerStream) (any, error) {
				return nil, s.Send(strings.Repeat("x", 64<<10))
			})
		})
		for cmd, code := range map[string]string{
			"panic": protocol.CodeInternal, "nothing": protocol.CodeInternal, "refuse": protocol.CodeNotManager,
			"fail": protocol.CodeInternal,
		} {
			_, err := c.master.CallRaw(timeout(t), cmd, nil)
			pe := checkCode(t, cmd, err, code)
			if strings.Contains(pe.Message, "disk on fire") {
				t.Errorf("%s: the error tells the handler's error: %v", cmd, pe)
			}
		}
		if _, err := c.master.CallRaw(t.Context(), "nothing", nil); err == nil || !strings.Contains(err.Error(), "deadline") {
			t.Errorf("a call without a deadline = %v", err)
		}
		_, err := c.master.CallRaw(timeout(t), "nothing", strings.Repeat("x", 1<<20))
		checkCode(t, "a request over 1 MiB", err, protocol.CodeLimitExceeded)
		s, err := c.master.OpenRaw(timeout(t), "big", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Recv()
		checkCode(t, "an item over 64 KiB", err, protocol.CodeLimitExceeded)
		if err := c.master.SendEvent(timeout(t), "big", strings.Repeat("x", 1<<20)); err == nil {
			t.Error("an event over 1 MiB was sent")
		}
	})
}

// Input flows into a stream, with credits, as items flow out.
func TestInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, func(w *mux.Mux) {
			w.HandleStreamRaw("echo", func(_ context.Context, _ mux.Request, s *mux.ServerStream) (any, error) {
				for range 50 {
					in, err := s.Recv()
					if err != nil {
						return nil, err
					}
					if err := s.Send(in); err != nil {
						return nil, err
					}
				}
				return "bye", nil
			})
		})
		s, err := c.master.OpenRaw(timeout(t), "echo", nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for i := range 50 {
				if err := s.Send(i); err != nil {
					t.Errorf("input %d: %v", i, err)
					return
				}
			}
		}()
		for i := range 50 {
			got, err := s.Recv()
			if err != nil || string(got) != fmt.Sprint(i) {
				t.Fatalf("echo %d = %s, %v", i, got, err)
			}
		}
		if _, err := s.Recv(); !errors.Is(err, io.EOF) || string(s.End()) != `"bye"` {
			t.Errorf("the end = %v, %s", err, s.End())
		}
	})
}

// Events go to their handlers by name, in order; those without one are
// dropped.
func TestEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []string
		c := connect(t, func(w *mux.Mux) {
			w.OnEvent(protocol.EventWelcome, func(_ context.Context, p json.RawMessage) {
				got = append(got, string(p))
			})
		})
		for i := range 3 {
			if err := c.master.SendEvent(timeout(t), protocol.EventWelcome, map[string]int{"n": i}); err != nil {
				t.Fatal(err)
			}
			if err := c.master.SendEvent(timeout(t), "unheard.of", nil); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if want := []string{`{"n":0}`, `{"n":1}`, `{"n":2}`}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("the worker got %v, want %v", got, want)
		}
	})
}

// The typed forms of a command's declaration.
type (
	getNodeRequest struct {
		ID string `json:"id"`
	}
	node struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	}
	logLine struct {
		Text string `json:"text"`
	}
	logEnd struct {
		Lines int `json:"lines"`
	}
)

var (
	getNode = protocol.Unary[getNodeRequest, node]{Name: "test.get_node"}
	tail    = protocol.Streaming[getNodeRequest, logLine, logEnd]{Name: "test.tail"}
)

// The typed forms decode the payloads, and refuse one that doesn't decode
// with bad_request.
func TestTyped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, func(w *mux.Mux) {
			mux.Handle(w, getNode, func(_ context.Context, req getNodeRequest) (node, error) {
				return node{ID: req.ID, Role: "manager"}, nil
			})
			mux.HandleStream(w, tail, func(_ context.Context, req getNodeRequest, items mux.Items[logLine]) (logEnd, error) {
				for i := range 3 {
					if err := items.Send(logLine{Text: fmt.Sprintf("%s %d", req.ID, i)}); err != nil {
						return logEnd{}, err
					}
				}
				return logEnd{Lines: 3}, nil
			})
		})
		n, err := mux.Call(timeout(t), c.master, getNode, getNodeRequest{ID: "n1"})
		if err != nil || n != (node{ID: "n1", Role: "manager"}) {
			t.Errorf("Call = %+v, %v", n, err)
		}
		_, err = c.master.CallRaw(timeout(t), getNode.Name, json.RawMessage(`["not", "a", "request"]`))
		checkCode(t, "a payload that doesn't decode", err, protocol.CodeBadRequest)
		s, err := mux.Open(timeout(t), c.master, tail, getNodeRequest{ID: "n2"})
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for {
			line, err := s.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line.Text)
		}
		end, err := s.End()
		if fmt.Sprint(lines) != "[n2 0 n2 1 n2 2]" || err != nil || end.Lines != 3 {
			t.Errorf("the stream sent %v, then %+v, %v", lines, end, err)
		}
	})
}

// A stream whose context is cancelled sends cancel, and Recv returns at
// once; Run returns when its context ends, having closed the connection
// with 1001.
func TestContexts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, func(w *mux.Mux) {
			w.HandleStreamRaw("tail", func(ctx context.Context, _ mux.Request, _ *mux.ServerStream) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		s, err := c.master.OpenRaw(ctx, "tail", nil)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		if _, err := s.Recv(); !errors.Is(err, context.Canceled) || !errors.Is(err, &protocol.Error{Code: protocol.CodeCancelled}) {
			t.Errorf("Recv once the stream's context ended = %v, want cancelled, and context.Canceled", err)
		}
		synctest.Wait()
		if last := lastFrame(t, c.w); last.Error == nil || last.Error.Code != protocol.CodeCancelled {
			t.Errorf("the worker's last frame is %+v, want cancelled", last)
		}

		a, b := muxtest.Pipe()
		m := mux.New(a, mux.Options{})
		runCtx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- m.Run(runCtx) }()
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run once its context ended = %v", err)
		}
		if ce, ok := errors.AsType[*mux.CloseError](b.Closed()); !ok || ce.Code != protocol.CloseShuttingDown {
			t.Errorf("the connection ended with %v, want 1001", b.Closed())
		}
	})
}

// A call that waits for a slot, beyond the 64 in flight, ends with its
// deadline; one that gets a slot as another ends goes on.
func TestSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		c := connect(t, func(w *mux.Mux) {
			w.HandleRaw("wait", func(ctx context.Context, _ mux.Request) (any, error) {
				select {
				case <-release:
					return "done", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		})
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				if _, err := c.master.CallRaw(timeout(t), "wait", nil); err != nil {
					t.Errorf("one of 64 calls = %v", err)
				}
			})
		}
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := c.master.CallRaw(ctx, "wait", nil)
		if !errors.Is(err, &protocol.Error{Code: protocol.CodeDeadlineExceeded}) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a call that waited for a slot past its deadline = %v", err)
		}
		waiting := make(chan error, 1)
		go func() {
			_, err := c.master.CallRaw(timeout(t), "wait", nil)
			waiting <- err
		}()
		synctest.Wait()
		close(release)
		if err := <-waiting; err != nil {
			t.Errorf("a call that got a slot as the others ended = %v", err)
		}
		wg.Wait()
	})
}

// ServedStreams counts the streaming requests that a side serves, until
// each sends its stream_end; unary requests don't count (WRK-08).
func TestServedStreams(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	c := connect(t, func(w *mux.Mux) {
		w.HandleStreamRaw("test.follow", func(context.Context, mux.Request, *mux.ServerStream) (any, error) {
			entered <- struct{}{}
			<-release
			return struct{}{}, nil
		})
		w.HandleRaw("test.wait", func(context.Context, mux.Request) (any, error) {
			entered <- struct{}{}
			<-release
			return struct{}{}, nil
		})
	})
	if n := c.worker.ServedStreams(); n != 0 {
		t.Fatalf("ServedStreams = %d before any request, want 0", n)
	}
	ctx := timeout(t)
	st, err := c.master.OpenRaw(ctx, "test.follow", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	unary := make(chan error, 1)
	go func() {
		_, err := c.master.CallRaw(ctx, "test.wait", struct{}{})
		unary <- err
	}()
	<-entered
	if n := c.worker.ServedStreams(); n != 1 {
		t.Errorf("ServedStreams = %d with a stream and a unary request in flight, want 1", n)
	}
	close(release)
	if err := <-unary; err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := st.Recv(); err != nil {
			break
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.worker.ServedStreams() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := c.worker.ServedStreams(); n != 0 {
		t.Errorf("ServedStreams = %d once the stream ended, want 0", n)
	}
}
