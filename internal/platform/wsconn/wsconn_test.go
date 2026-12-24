package wsconn_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/analitika-tech/myLab/internal/platform/wsconn"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// short are the tests' intervals.
var short = wsconn.Options{PingEvery: 20 * time.Millisecond, PongTimeout: 100 * time.Millisecond}

// server serves WebSocket connections, which it hands to serve, on a local
// HTTP server, until the test ends. It returns the server's ws:// URL.
func server(t *testing.T, serve func(c *wsconn.Conn)) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := wsconn.Accept(w, r, short)
		if err != nil {
			return
		}
		serve(c)
	}))
	t.Cleanup(s.Close)
	return "ws" + strings.TrimPrefix(s.URL, "http")
}

// dial opens a connection to url, with the tests' intervals.
func dial(t *testing.T, url string) *wsconn.Conn {
	t.Helper()
	c, resp, err := wsconn.Dial(t.Context(), url, nil, short)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// rawDial opens a WebSocket connection to url, without the transport, as
// a peer that breaks its rules; it closes when the test ends.
func rawDial(t *testing.T, url string, opts *websocket.DialOptions) *websocket.Conn {
	t.Helper()
	ws, resp, err := websocket.Dial(t.Context(), url, opts)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

// noLeaks fails the test when, a few seconds after it ends, there are
// more goroutines than when it started.
func noLeaks(t *testing.T) {
	t.Helper()
	before := runtime.NumGoroutine()
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for runtime.NumGoroutine() > before {
			if time.Now().After(deadline) {
				buf := make([]byte, 1<<20)
				t.Errorf("%d goroutines are left, %d before:\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

// Frames go both ways as text messages, and a side that closes the
// connection gives the other its code and its reason.
func TestFramesAndClose(t *testing.T) {
	noLeaks(t)
	done := make(chan error, 1)
	url := server(t, func(c *wsconn.Conn) {
		b, err := c.ReadFrame(t.Context())
		if err != nil {
			done <- err
			return
		}
		if err := c.WriteFrame(t.Context(), append([]byte("echo "), b...)); err != nil {
			done <- err
			return
		}
		done <- c.Close(protocol.CloseReplaced, "replaced by a new connection")
	})
	c := dial(t, url)
	if err := c.WriteFrame(t.Context(), []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if b, err := c.ReadFrame(t.Context()); err != nil || string(b) != "echo hello" {
		t.Fatalf("ReadFrame = %q, %v", b, err)
	}
	_, err := c.ReadFrame(t.Context())
	ce, ok := errors.AsType[*mux.CloseError](err)
	if !ok || ce.Code != protocol.CloseReplaced || ce.Reason != "replaced by a new connection" {
		t.Errorf("ReadFrame once the server closed = %v, want its code and reason", err)
	}
	if err := <-done; err != nil {
		t.Errorf("the server's Close = %v", err)
	}
}

// A binary message closes the connection with 1003.
func TestBinary(t *testing.T) {
	noLeaks(t)
	ended := make(chan error, 1)
	url := server(t, func(c *wsconn.Conn) {
		_, err := c.ReadFrame(context.Background())
		ended <- err
	})
	ws := rawDial(t, url, &websocket.DialOptions{Subprotocols: []string{protocol.Subprotocol}})
	if err := ws.Write(t.Context(), websocket.MessageBinary, []byte{0, 1, 2}); err != nil {
		t.Fatal(err)
	}
	_, _, err := ws.Read(t.Context())
	if websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Errorf("the client's read = %v, want a close with 1003", err)
	}
	if err := <-ended; !errors.Is(err, wsconn.ErrBinary) {
		t.Errorf("the server's ReadFrame = %v, want ErrBinary", err)
	}
}

// A peer that stops answering pings is dropped once PongTimeout passes.
func TestNoPong(t *testing.T) {
	noLeaks(t)
	ended := make(chan error, 1)
	url := server(t, func(c *wsconn.Conn) {
		_, err := c.ReadFrame(context.Background())
		ended <- err
	})
	// The server's connection counts PongTimeout from when it's made, after
	// the dial begins and before it returns: the test's clock starts before
	// the dial, so that it never starts after the server's (#258).
	start := time.Now()
	// A client that never reads never answers a ping.
	rawDial(t, url, &websocket.DialOptions{Subprotocols: []string{protocol.Subprotocol}})
	select {
	case err := <-ended:
		if !errors.Is(err, wsconn.ErrNoPong) || time.Since(start) < short.PongTimeout {
			t.Errorf("the server's ReadFrame = %v after %v, want ErrNoPong after %v", err, time.Since(start), short.PongTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server kept the connection of a peer that answers no ping")
	}
}

// A peer that answers pings, by reading, stays connected however long
// it's quiet.
func TestPongs(t *testing.T) {
	noLeaks(t)
	ended := make(chan error, 1)
	url := server(t, func(c *wsconn.Conn) {
		_, err := c.ReadFrame(context.Background())
		ended <- err
	})
	c := dial(t, url)
	read := make(chan error, 1)
	go func() {
		_, err := c.ReadFrame(context.Background())
		read <- err
	}()
	select {
	case err := <-ended:
		t.Fatalf("the server dropped a peer that answers pings: %v", err)
	case <-time.After(5 * short.PongTimeout):
	}
	if err := c.Close(protocol.CloseNormal, "done"); err != nil {
		t.Error(err)
	}
	t.Logf("the client's ReadFrame returned %v", <-read)
	if err := <-ended; !isClose(err, protocol.CloseNormal) {
		t.Errorf("the server's ReadFrame = %v, want the client's close", err)
	}
}

// isClose reports whether err is a *mux.CloseError with the code.
func isClose(err error, code int) bool {
	ce, ok := errors.AsType[*mux.CloseError](err)
	return ok && ce.Code == code
}

// A connection without the subprotocol is refused.
func TestSubprotocol(t *testing.T) {
	noLeaks(t)
	url := server(t, func(c *wsconn.Conn) { t.Error("a connection without the subprotocol was accepted") })
	ws := rawDial(t, url, nil)
	if _, _, err := ws.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("the client's read = %v, want a close with 1008", err)
	}
}

// Two multiplexers talk over the transport.
func TestMux(t *testing.T) {
	noLeaks(t)
	served := make(chan error, 1)
	url := server(t, func(c *wsconn.Conn) {
		w := mux.New(c, mux.Options{})
		w.HandleRaw(protocol.CmdCoreGetCapabilities, func(context.Context, mux.Request) (any, error) {
			return map[string][]string{"capabilities": {protocol.CmdCoreGetCapabilities}}, nil
		})
		served <- w.Run(context.Background())
	})
	c := dial(t, url)
	m := mux.New(c, mux.Options{})
	runErr := make(chan error, 1)
	go func() { runErr <- m.Run(context.Background()) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := m.CallRaw(ctx, protocol.CmdCoreGetCapabilities, nil)
	if err != nil || string(got) != `{"capabilities":["core.get_capabilities"]}` {
		t.Errorf("the call = %s, %v", got, err)
	}
	m.Close(protocol.CloseShuttingDown, "the test ended")
	t.Logf("the master's Run returned %v", <-runErr)
	if ce, ok := errors.AsType[*mux.CloseError](<-served); !ok || ce.Code != protocol.CloseShuttingDown {
		t.Error("the worker's Run didn't end with the master's close")
	}
}
