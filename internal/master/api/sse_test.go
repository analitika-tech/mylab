package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/api/ssetest"
	"github.com/analitika-tech/myLab/internal/master/request"
)

// checkFrames fails the test unless the conn sent the frames, each with a
// flush of its own, and nothing else.
func checkFrames(t *testing.T, c *ssetest.Conn, want ...string) {
	t.Helper()
	if got := c.Frames(); !slices.Equal(got, want) {
		t.Errorf("the stream sent\n%q\nwant\n%q", got, want)
	}
}

// The frames that every stream starts with, and its pings.
const (
	retryFrame = "retry: 3000\n\n"
	pingFrame  = ": ping\n\n"
)

// closedFrame returns the frame of the closed event for the reason.
func closedFrame(reason string) string {
	return "event: closed\ndata: {\"reason\":\"" + reason + "\"}\n\n"
}

// registerSSE registers GET /api/v1/stream, an SSE operation of the user
// that serves with serve.
func registerSSE(ta *testAPI, serve func(ctx context.Context, s *api.SSE) error) {
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream", Method: http.MethodGet, Path: "/api/v1/stream",
			Description: "Streams the events: thing.changed, with the thing.",
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*api.SSEOutput, error) {
		return api.ServeSSE(serve), nil
	})
}

// openStream serves a GET of the stream on c, in the background, under ctx.
// It returns a channel that's closed once the request has been served.
func openStream(ctx context.Context, t *testing.T, ta *testAPI, c http.ResponseWriter) <-chan struct{} {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+userToken)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ta.ServeHTTP(c, req)
	}()
	return done
}

// waitServed fails the test unless the request has been served within d,
// or once its goroutines are blocked, in a synctest bubble.
func waitServed(t *testing.T, done <-chan struct{}, d time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("the stream goes on after %v", d)
	}
}

// A stream has the headers of DESIGN §5, starts with retry, and sends each
// event in a frame of its own, flushed at once, with a write deadline of
// 30s: its ID, unless it has none, its name, and its data as JSON, on one
// line. serve runs under the request's context, with its ID and its
// principal. A stream whose serve returns ends with no closed event.
func TestSSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		var info request.Info
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			info = request.FromContext(ctx)
			for _, e := range []struct {
				id, event string
				data      any
			}{
				{"k3f9a2qd-1", "thing.changed", map[string]any{"name": "line\nbreak\r\u2028", "n": 1}},
				{"", "note", "no ID"},
				{"k3f9a2qd-2", "thing.changed", json.RawMessage("{\n  \"indented\": true\n}")},
			} {
				if err := s.Send(e.id, e.event, e.data); err != nil {
					return err
				}
			}
			return nil
		})
		c := ssetest.NewConn()
		waitServed(t, openStream(t.Context(), t, ta, c), time.Second)

		if c.Status() != http.StatusOK {
			t.Errorf("status = %d, want 200", c.Status())
		}
		for name, want := range map[string]string{
			"Content-Type":      "text/event-stream; charset=utf-8",
			"Cache-Control":     "no-cache",
			"X-Accel-Buffering": "no",
			"Content-Length":    "",
		} {
			if got := c.SentHeader().Values(name); strings.Join(got, ", ") != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		if c.SentHeader().Get("X-Request-ID") == "" {
			t.Error("the stream has no X-Request-ID")
		}
		if id := c.SentHeader().Get("X-Request-ID"); info.ID != id || info.Principal != testUser {
			t.Errorf("serve's context has the request %q of %+v, want %q of %+v", info.ID, info.Principal, id, testUser)
		}
		checkFrames(t, c,
			retryFrame,
			"id: k3f9a2qd-1\nevent: thing.changed\ndata: {\"n\":1,\"name\":\"line\\nbreak\\r\\u2028\"}\n\n",
			"event: note\ndata: \"no ID\"\n\n",
			"id: k3f9a2qd-2\nevent: thing.changed\ndata: {\"indented\":true}\n\n",
		)
		// One deadline when the stream starts, and one per write.
		if want := slices.Repeat([]time.Duration{30 * time.Second}, 5); !slices.Equal(c.Deadlines(), want) {
			t.Errorf("write deadlines %v, want %v", c.Deadlines(), want)
		}
		if logged := ta.logs.records(t, "api request"); len(logged) != 1 || logged[0]["status"] != 200.0 {
			t.Errorf("access log = %v, want the status 200", logged)
		}
	})
}

// A stream sends a comment every 15s, without data, until it ends.
func TestSSEHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			<-ctx.Done()
			return ctx.Err()
		})
		c := ssetest.NewConn()
		ctx, cancel := context.WithCancel(t.Context())
		done := openStream(ctx, t, ta, c)
		time.Sleep(14 * time.Second)
		synctest.Wait()
		checkFrames(t, c, retryFrame)
		time.Sleep(46 * time.Second)
		synctest.Wait()
		checkFrames(t, c, retryFrame, pingFrame, pingFrame, pingFrame, pingFrame)

		// The client went away: the stream ends, with nothing more.
		cancel()
		waitServed(t, done, time.Second)
		time.Sleep(time.Minute)
		checkFrames(t, c, retryFrame, pingFrame, pingFrame, pingFrame, pingFrame)
		if logged := ta.logs.records(t, "SSE stream failed"); len(logged) != 0 {
			t.Errorf("logged %v, want nothing", logged)
		}
	})
}

// A client that stops reading is dropped when a write takes 30s: an
// event's, or the next ping's. The stream sends nothing more, and logs
// nothing.
func TestSSEStalled(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			stalled := make(chan struct{})
			sendErr := make(chan error, 1)
			registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
				<-stalled
				if !quiet {
					err := s.Send("", "thing.changed", 1)
					sendErr <- err
					if err == nil {
						return nil
					}
				}
				<-ctx.Done()
				return ctx.Err()
			})
			c := ssetest.NewConn()
			done := openStream(t.Context(), t, ta, c)
			synctest.Wait()
			start := time.Now()
			c.Stall()
			close(stalled)
			waitServed(t, done, time.Minute)
			want := 30 * time.Second
			if quiet {
				// The ping at 15s takes 30s.
				want = 45 * time.Second
			} else if err := <-sendErr; !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("Send = %v, want os.ErrDeadlineExceeded", err)
			}
			if d := time.Since(start); d != want {
				t.Errorf("the stalled stream ended after %v, want %v", d, want)
			}
			checkFrames(t, c, retryFrame)
			if logged := ta.logs.records(t, "SSE stream failed"); len(logged) != 0 {
				t.Errorf("logged %v, want nothing", logged)
			}
		})
	}
}

// errBroken is the error of a flush to a connection that broke.
var errBroken = errors.New("write tcp 127.0.0.1:8080->127.0.0.1:50000: write: broken pipe")

// brokenConn is a Conn whose flushes fail once it's broken, as net/http's
// do once the connection breaks: what's written goes to a buffer, which
// the flush sends.
type brokenConn struct {
	*ssetest.Conn
	broken atomic.Bool
}

func (c *brokenConn) FlushError() error {
	if c.broken.Load() {
		return errBroken
	}
	return c.Conn.FlushError()
}

// A stream whose flush fails ends as one whose write fails does: Send
// returns the error, the stream's context is done with it, and the stream
// sends nothing more, and logs nothing.
func TestSSEFlushFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		c := &brokenConn{Conn: ssetest.NewConn()}
		var sendErr, cause error
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			c.broken.Store(true)
			sendErr = s.Send("k3f9a2qd-1", "thing.changed", 1)
			cause = context.Cause(ctx)
			return sendErr
		})
		waitServed(t, openStream(t.Context(), t, ta, c), time.Second)
		if !errors.Is(sendErr, errBroken) || !errors.Is(cause, errBroken) {
			t.Errorf("Send = %v, and the stream's context's cause is %v, want %v", sendErr, cause, errBroken)
		}
		checkFrames(t, c.Conn, retryFrame)
		if logged := ta.logs.records(t, "SSE stream failed"); len(logged) != 0 {
			t.Errorf("logged %v, want nothing", logged)
		}
	})
}

// Close ends a stream: its context is done, it sends nothing more, and,
// once serve returns, it sends a closed event with the first reason, and
// no ID.
func TestSSEClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		var sendErr error
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			go func() {
				time.Sleep(time.Minute + time.Second)
				s.Close("session_ended")
				s.Close("permission_revoked")
			}()
			<-ctx.Done()
			sendErr = s.Send("k3f9a2qd-3", "thing.changed", 3)
			return context.Cause(ctx)
		})
		c := ssetest.NewConn()
		done := openStream(t.Context(), t, ta, c)
		waitServed(t, done, 2*time.Minute)
		if sendErr == nil {
			t.Error("Send after Close = nil, want an error")
		}
		checkFrames(t, c, retryFrame, pingFrame, pingFrame, pingFrame, pingFrame, closedFrame("session_ended"))
		if logged := ta.logs.records(t, "SSE stream failed"); len(logged) != 0 {
			t.Errorf("logged %v, want nothing: the error is Close's", logged)
		}
	})
}

// A stream writes nothing once serve returned, as a response can't be
// written once it has been served: a Send that was waiting for another's
// write then fails, and sends nothing.
func TestSSESendAfterTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		start, returns, late := make(chan struct{}), make(chan struct{}), make(chan struct{})
		firstErr, lateErr := make(chan error, 1), make(chan error, 1)
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			<-start
			go func() { firstErr <- s.Send("k3f9a2qd-1", "thing.changed", 1) }()
			go func() {
				<-late
				lateErr <- s.Send("k3f9a2qd-2", "thing.changed", 2)
			}()
			<-returns
			return nil
		})
		c := ssetest.NewConn()
		done := openStream(t.Context(), t, ta, c)
		synctest.Wait()
		c.Stall()
		close(start)
		synctest.Wait() // the first Send's write waits for the client
		close(returns)
		synctest.Wait() // the stream's end waits for that write
		close(late)
		synctest.Wait() // the late Send waits for the end
		c.Resume()
		waitServed(t, done, time.Second)
		synctest.Wait()
		if err := <-firstErr; err != nil {
			t.Errorf("the first Send = %v, want nil", err)
		}
		if err := <-lateErr; err == nil {
			t.Error("the late Send = nil, want an error")
		}
		checkFrames(t, c, retryFrame, "id: k3f9a2qd-1\nevent: thing.changed\ndata: 1\n\n")
	})
}

// An error that serve returns while the stream goes on is logged with the
// request's ID, and the stream ends without a closed event, so that its
// client reconnects.
func TestSSEServeFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			if err := s.Send("k3f9a2qd-1", "thing.changed", 1); err != nil {
				return err
			}
			return errors.New("the database is locked")
		})
		c := ssetest.NewConn()
		waitServed(t, openStream(t.Context(), t, ta, c), time.Second)
		checkFrames(t, c, retryFrame, "id: k3f9a2qd-1\nevent: thing.changed\ndata: 1\n\n")
		logged := ta.logs.records(t, "SSE stream failed")
		if len(logged) != 1 || logged[0]["level"] != "ERROR" || logged[0]["error"] != "the database is locked" ||
			logged[0]["request_id"] != c.SentHeader().Get("X-Request-ID") {
			t.Errorf("logged %v, want the error, with the request's ID %s", logged, c.SentHeader().Get("X-Request-ID"))
		}
	})
}

// An event whose ID or name would end its field, or that has no name, or
// whose data doesn't marshal, isn't sent, and the stream goes on.
func TestSSEInvalidEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		var errs []string
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			for _, e := range []struct {
				id, event string
				data      any
			}{
				{"k3f9a2qd-1\nevent: evil", "thing.changed", 1},
				{"k3f9a2qd-1\r", "thing.changed", 1},
				{"k3f9a2qd-1\x00", "thing.changed", 1},
				{"k3f9a2qd-1", "thing.changed\ndata: evil", 1},
				{"k3f9a2qd-1", "thing.changed\r", 1},
				{"k3f9a2qd-1", "thing\x00changed", 1},
				{"k3f9a2qd-1", "", 1},
				{"k3f9a2qd-1", "thing.changed", math.NaN()},
				{"k3f9a2qd-1", "thing.changed", make(chan int)},
			} {
				err := s.Send(e.id, e.event, e.data)
				if err == nil {
					return fmt.Errorf("Send(%q, %q, %v) = nil, want an error", e.id, e.event, e.data)
				}
				errs = append(errs, err.Error())
			}
			return s.Send("k3f9a2qd-2", "thing.changed", 2)
		})
		c := ssetest.NewConn()
		waitServed(t, openStream(t.Context(), t, ta, c), time.Second)
		checkFrames(t, c, retryFrame, "id: k3f9a2qd-2\nevent: thing.changed\ndata: 2\n\n")
		if logged := ta.logs.records(t, "SSE stream failed"); len(logged) != 0 {
			t.Errorf("logged %v", logged)
		}
		if len(errs) != 9 {
			t.Errorf("errors %q, want 9", errs)
		}
	})
}

// The events that goroutines send at once each go in one piece.
func TestSSEConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		const senders, each = 10, 100
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			var wg sync.WaitGroup
			for i := range senders {
				wg.Go(func() {
					for j := range each {
						if err := s.Send(fmt.Sprintf("k3f9a2qd-%d", i*each+j), "thing.changed", strings.Repeat("x", 100)); err != nil {
							t.Error(err)
						}
					}
				})
			}
			wg.Wait()
			return nil
		})
		c := ssetest.NewConn()
		waitServed(t, openStream(t.Context(), t, ta, c), time.Second)
		frames := c.Frames()
		if len(frames) != 1+senders*each {
			t.Fatalf("%d frames, want %d", len(frames), 1+senders*each)
		}
		seen := map[string]bool{}
		for _, f := range frames[1:] {
			id, rest, _ := strings.Cut(strings.TrimPrefix(f, "id: "), "\n")
			if rest != "event: thing.changed\ndata: \""+strings.Repeat("x", 100)+"\"\n\n" || seen[id] {
				t.Fatalf("the frame %q", f)
			}
			seen[id] = true
		}
	})
}

// flushOnly is a ResponseWriter that flushes, and can't take a write
// deadline.
type flushOnly struct {
	*httptest.ResponseRecorder
}

// noFlush is a ResponseWriter that takes write deadlines, and can't flush.
type noFlush struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *noFlush) Header() http.Header              { return w.header }
func (w *noFlush) WriteHeader(status int)           { w.status = status }
func (w *noFlush) Write(p []byte) (int, error)      { return w.body.Write(p) }
func (w *noFlush) SetWriteDeadline(time.Time) error { return nil }

// A response that can't stream, because it can't flush, or take a write
// deadline, fails with a 500 before anything is sent, and serve doesn't
// run.
func TestSSECantStream(t *testing.T) {
	for _, c := range []struct {
		name string
		w    func() (http.ResponseWriter, func() (int, http.Header, string))
		err  string
	}{
		{"no flush", func() (http.ResponseWriter, func() (int, http.Header, string)) {
			w := &noFlush{header: http.Header{}}
			return w, func() (int, http.Header, string) { return w.status, w.header, w.body.String() }
		}, "api: an SSE stream can't flush the response"},
		{"no write deadline", func() (http.ResponseWriter, func() (int, http.Header, string)) {
			w := flushOnly{httptest.NewRecorder()}
			return w, func() (int, http.Header, string) { return w.Code, w.Header(), w.Body.String() }
		}, "api: an SSE stream can't set the response's write deadline: feature not supported"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			served := false
			registerSSE(ta, func(context.Context, *api.SSE) error {
				served = true
				return nil
			})
			w, result := c.w()
			<-openStream(t.Context(), t, ta, w)
			status, header, body := result()
			if served || status != http.StatusInternalServerError || header.Get("Content-Type") != "application/problem+json" ||
				!strings.Contains(body, `"code":"internal_error"`) {
				t.Errorf("served %v; the response is %d %v %s, want a 500 problem", served, status, header, body)
			}
			logged := ta.logs.records(t, "API request failed")
			if len(logged) != 1 || logged[0]["error"] != c.err || logged[0]["level"] != "ERROR" {
				t.Errorf("logged %v, want the error %q", logged, c.err)
			}
		})
	}
}

// unwrapOnly is a ResponseWriter that flushes, and takes write deadlines,
// only through the one that it wraps, as a middleware's does.
type unwrapOnly struct {
	http.ResponseWriter
}

func (w unwrapOnly) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A response that flushes through the ResponseWriter that it wraps, as a
// middleware's does, streams.
func TestSSEWrapped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ta := newAPI(t, api.Config{})
		registerSSE(ta, func(ctx context.Context, s *api.SSE) error {
			return s.Send("k3f9a2qd-1", "thing.changed", 1)
		})
		c := ssetest.NewConn()
		waitServed(t, openStream(t.Context(), t, ta, unwrapOnly{c}), time.Second)
		if c.Status() != http.StatusOK {
			t.Errorf("status = %d, want 200", c.Status())
		}
		checkFrames(t, c, retryFrame, "id: k3f9a2qd-1\nevent: thing.changed\ndata: 1\n\n")
	})
}

// An SSE operation is documented as a stream of server-sent events, and
// must have a description, which lists its events.
func TestSSEDocumented(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerSSE(ta, func(context.Context, *api.SSE) error { return nil })
	resp := ta.OpenAPI().Paths["/api/v1/stream"].Get.Responses["200"]
	if resp == nil || len(resp.Content) != 1 || resp.Content["text/event-stream"] == nil ||
		resp.Content["text/event-stream"].Schema.Type != huma.TypeString ||
		!strings.Contains(resp.Description, "retry: 3000") || !strings.Contains(resp.Description, ": ping comment every 15s") {
		t.Errorf("the response is %+v, want a stream of server-sent events", resp)
	}

	defer func() {
		want := "api: GET /api/v1/undescribed: an SSE operation has no description: it lists the events and their data"
		if r := recover(); fmt.Sprint(r) != want {
			t.Errorf("Register of an SSE operation without a description panics with %v, want %q", r, want)
		}
	}()
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "undescribed", Method: http.MethodGet, Path: "/api/v1/undescribed"},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*api.SSEOutput, error) {
		return api.ServeSSE(func(context.Context, *api.SSE) error { return nil }), nil
	})
}

// An SSE operation's stream schema refers to the schemas that its
// description links to, the data of its events, so that the document keeps
// them: huma leaves out the schemas that nothing refers to (#190). A link
// to a schema that isn't registered panics.
func TestSSEDocumentedEventData(t *testing.T) {
	type thingChange struct {
		Change string `json:"change"`
	}
	ta := newAPI(t, api.Config{})
	registry := ta.OpenAPI().Components.Schemas
	ref := registry.Schema(reflect.TypeFor[thingChange](), true, "").Ref
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-things", Method: http.MethodGet, Path: "/api/v1/things/stream",
			Description: "thing.changed, with a ThingChange (" + ref + "). thing.again: a ThingChange (" + ref + ").",
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*api.SSEOutput, error) {
		return api.ServeSSE(func(context.Context, *api.SSE) error { return nil }), nil
	})

	raw, err := ta.Document()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string `json:"description"`
				Content     map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	resp := doc.Paths["/api/v1/things/stream"]["get"].Responses["200"]
	schema := resp.Content["text/event-stream"].Schema
	want := []any{map[string]any{"$ref": "#/components/schemas/ThingChange"}}
	if schema["type"] != "string" || fmt.Sprint(schema["x-event-data"]) != fmt.Sprint(want) {
		t.Errorf("the stream's schema is %v, want a string whose x-event-data is %v", schema, want)
	}
	if !strings.Contains(resp.Description, "x-event-data") {
		t.Errorf("the response's description %q doesn't mention x-event-data", resp.Description)
	}
	if doc.Components.Schemas["ThingChange"] == nil {
		t.Error("the document left out ThingChange, which only the stream's description names")
	}
	// A stream without links has no x-event-data.
	ta2 := newAPI(t, api.Config{})
	registerSSE(ta2, func(context.Context, *api.SSE) error { return nil })
	if ext := ta2.OpenAPI().Paths["/api/v1/stream"].Get.Responses["200"].Content["text/event-stream"].Schema.Extensions; ext != nil {
		t.Errorf("a stream whose description links to no schema has the extensions %v", ext)
	}

	defer func() {
		want := "api: GET /api/v1/missing/stream: the description links to the schema Missing, which isn't " +
			"registered: register it with Registry.Schema before the operation"
		if r := recover(); fmt.Sprint(r) != want {
			t.Errorf("Register of a stream that links to an unregistered schema panics with %v, want %q", r, want)
		}
	}()
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-missing", Method: http.MethodGet, Path: "/api/v1/missing/stream",
			Description: "missing.changed, with a Missing (#/components/schemas/Missing).",
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*api.SSEOutput, error) {
		return api.ServeSSE(func(context.Context, *api.SSE) error { return nil }), nil
	})
}

// An SSE operation may answer plain text in place of a stream, which it's
// documented with. A failure before the text starts is a 500, and one
// after it is logged.
func TestServeText(t *testing.T) {
	ta := newAPI(t, api.Config{})
	type input struct {
		Fail string `query:"fail"`
	}
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "text", Method: http.MethodGet, Path: "/api/v1/text",
			Description: "Streams the events: thing.changed, with the thing.",
		},
		Permission: api.Authenticated,
		Text:       "the things so far.",
	}, func(_ context.Context, in *input) (*api.SSEOutput, error) {
		return api.ServeText(func(_ context.Context, w io.Writer) error {
			switch in.Fail {
			case "before":
				return errors.New("the database is gone")
			case "after":
				_, _ = io.WriteString(w, "half")
				return errors.New("the database went away")
			case "empty":
				return nil
			}
			_, err := io.WriteString(w, "one\ntwo\n")
			return err
		}), nil
	})
	resp := ta.OpenAPI().Paths["/api/v1/text"].Get.Responses["200"]
	if resp == nil || resp.Content["text/event-stream"] == nil || resp.Content["text/plain"] == nil ||
		!strings.HasSuffix(resp.Description, " Or plain text: the things so far.") {
		t.Errorf("the response is %+v, want a stream of server-sent events, or plain text", resp)
	}

	get := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/text"+query, nil)
		req.Header.Set("Authorization", "Bearer "+userToken)
		rec := httptest.NewRecorder()
		ta.ServeHTTP(rec, req)
		return rec
	}
	for _, tt := range []struct {
		query, body, contentType string
		status                   int
	}{
		{"", "one\ntwo\n", "text/plain; charset=utf-8", http.StatusOK},
		{"?fail=empty", "", "text/plain; charset=utf-8", http.StatusOK},
		{"?fail=after", "half", "text/plain; charset=utf-8", http.StatusOK},
	} {
		rec := get(tt.query)
		if rec.Code != tt.status || rec.Body.String() != tt.body || rec.Header().Get("Content-Type") != tt.contentType ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s = %d %q, %q, Cache-Control %q; want %d %q, %q, no-store", tt.query, rec.Code,
				rec.Body.String(), rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), tt.status,
				tt.body, tt.contentType)
		}
	}
	if logged := ta.logs.records(t, "plain-text response failed"); len(logged) != 1 ||
		logged[0]["error"] != "the database went away" {
		t.Errorf("the failure after the text started logged %v, want its error", logged)
	}
	rec := get("?fail=before")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"code":"internal_error"`) {
		t.Errorf("a failure before the text = %d %s, want a 500 internal_error", rec.Code, rec.Body.String())
	}

	defer func() {
		want := "api: GET /api/v1/plain: only an SSE operation answers plain text in place of a stream"
		if r := recover(); fmt.Sprint(r) != want {
			t.Errorf("Register of a JSON operation with Text panics with %v, want %q", r, want)
		}
	}()
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "plain", Method: http.MethodGet, Path: "/api/v1/plain"},
		Permission: api.Authenticated,
		Text:       "nothing.",
	}, func(context.Context, *struct{}) (*struct{}, error) { return &struct{}{}, nil })
}

// Every stream of server-sent events goes through the writer of sse.go
// (DESIGN §5), or, for the web UI's live pages, which proxy the API's
// streams, through the UI's one writer, live.go (DESIGN §13): no other file
// of the master's sets their media type, or uses huma's sse package, whose
// IDs are numbers. labctl only reads the API's streams: the two files of it
// that name the type are exempt, and no others.
func TestSSEOnlyInWriter(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	writers := map[string]bool{
		filepath.Join(root, "internal", "master", "api", "sse.go"): true,
		filepath.Join(root, "internal", "web", "live.go"):          true,
	}
	// readers name the type to ask for a stream, or to find one in the
	// OpenAPI document (LATER-02).
	readers := map[string]bool{
		filepath.Join(root, "internal", "labctl", "client", "stream.go"):   true,
		filepath.Join(root, "internal", "labctl", "api", "gen", "main.go"): true,
	}
	var checked int
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "bin") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || writers[path] {
			return nil
		}
		checked++
		src, err := os.ReadFile(path) //nolint:gosec // G304: a file of the repository, which the walk found.
		if err != nil {
			return err
		}
		if bytes.Contains(src, []byte("text/event-stream")) && !readers[path] {
			t.Errorf("%s has text/event-stream: send SSE with api.ServeSSE, or the UI's live.go", path)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "github.com/danielgtaylor/huma/v2/sse" {
				t.Errorf("%s imports %s: send SSE with api.ServeSSE", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Errorf("checked %d files, want the master's", checked)
	}
}
