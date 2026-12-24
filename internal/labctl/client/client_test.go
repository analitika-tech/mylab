package client_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

const token = "mls_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// fake is a server whose handler is told how often it was called.
type fake struct {
	mu       sync.Mutex
	requests []*http.Request
	debug    strings.Builder
}

func (f *fake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// newClient returns a client of a server that answers the nth request, from
// 1, with h.
func newClient(t *testing.T, h func(n int, w http.ResponseWriter, r *http.Request)) (*client.Client, *fake) {
	t.Helper()
	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r)
		n := len(f.requests)
		f.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		h(n, w, r)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return client.New(client.Config{
		URL: u, Token: token, Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		Debug: func(format string, args ...any) {
			f.mu.Lock()
			defer f.mu.Unlock()
			fmt.Fprintf(&f.debug, format+"\n", args...)
		},
	}), f
}

// drop closes the connection without an answer, as a network that fails does.
func drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Request-ID", "req-1")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"code":%q,"detail":"no","errors":[{"location":"body.name","message":"is taken"}]}`, code)
}

// params are values for the parameters of every path.
func params(op api.Operation) map[string]string {
	m := map[string]string{}
	for _, p := range op.Params() {
		m[p] = "x"
	}
	return m
}

// An operation that takes an Idempotency-Key is sent again when its answer is
// lost, with the same key. One that only reads, or that changes nothing more
// when it's repeated, is too. Any other isn't: its outcome is unknown. A
// create is sent again only with its key, as a save that deploys too (#244).
func TestRetries(t *testing.T) {
	withKey := []string{"deploy-stack", "refresh-service", "refresh-workload", "restart-service", "restart-workload",
		"restore-stack-revision", "restore-resource-revision",
		"start-playbook-run", "run-job", "undeploy-stack", "deploy-resource", "undeploy-resource",
		"create-stack", "create-stack-revision", "create-resource", "create-resource-revision"}
	for _, op := range api.Operations {
		if op.Answer != api.AnswerJSON && op.Answer != api.AnswerNone {
			continue
		}
		c, f := newClient(t, func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 1 {
				drop(w)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
		})
		var body any
		if len(op.Body) > 0 {
			body = map[string]string{"a": "b"}
		}
		// A request that Go's transport may send again by itself must be one
		// that labctl would.
		_, err := c.Call(t.Context(), client.Request{Op: op, Params: params(op), Body: body, Check: "labctl look"})
		keys := []string{}
		for _, r := range f.requests {
			keys = append(keys, r.Header.Get("Idempotency-Key"))
		}
		unknown, isUnknown := errors.AsType[*client.UnknownOutcomeError](err)
		switch client.RetryOf(op) {
		case client.WithKey:
			if !slices.Contains(withKey, op.ID) {
				t.Errorf("%s takes an Idempotency-Key, which the test doesn't know", op.ID)
			}
			if err != nil || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
				t.Errorf("%s: %v, with the keys %q; want two requests with the same key", op.ID, err, keys)
			}
		case client.Harmless:
			if err != nil || len(keys) != 2 || keys[0] != "" {
				t.Errorf("%s: %v, with the keys %q; want a second request", op.ID, err, keys)
			}
		case client.Never:
			if !isUnknown || len(keys) != 1 || !strings.Contains(unknown.Error(), "labctl look") || !strings.Contains(unknown.Error(), "unknown whether") {
				t.Errorf("%s: %v after %d requests; want an unknown outcome after one, which says how to check", op.ID, err, len(keys))
			}
		}
		if strings.HasPrefix(op.ID, "create-") && client.RetryOf(op) == client.Harmless {
			t.Errorf("%s would be sent again without a key", op.ID)
		}
	}
}

// A retry that finds the first request still at work waits for its answer,
// and one whose answers are all lost says that the outcome is unknown.
func TestRetryInProgress(t *testing.T) {
	op := api.ByID("deploy-stack")
	c, f := newClient(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		switch n {
		case 1:
			drop(w)
		case 2, 3:
			problem(w, http.StatusConflict, "idempotency_key_in_progress")
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"d1"}`)
		}
	})
	res, err := c.Call(t.Context(), client.Request{Op: op, Params: params(op), Body: map[string]string{}})
	if err != nil || string(res.Body) != `{"id":"d1"}` || f.count() != 4 {
		t.Errorf("Call = %s, %v after %d requests", res.Body, err, f.count())
	}

	c, f = newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) { drop(w) })
	_, err = c.Call(t.Context(), client.Request{Op: op, Params: params(op), Body: map[string]string{}})
	if ue, ok := errors.AsType[*client.UnknownOutcomeError](err); !ok || !ue.Retried || f.count() != 4 {
		t.Errorf("Call = %v after %d requests, want an unknown outcome after 4", err, f.count())
	}
}

// A DELETE that finds nothing once its first answer was lost did its work.
func TestDeleteAgain(t *testing.T) {
	op := api.ByID("delete-stack")
	c, _ := newClient(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			drop(w)
			return
		}
		problem(w, http.StatusNotFound, "stack_not_found")
	})
	if _, err := c.Call(t.Context(), client.Request{Op: op, Params: params(op)}); err != nil {
		t.Errorf("a DELETE whose first answer was lost: %v", err)
	}
	c, _ = newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, "stack_not_found")
	})
	if _, err := c.Call(t.Context(), client.Request{Op: op, Params: params(op)}); !client.HasCode(err, "stack_not_found") {
		t.Errorf("a DELETE of nothing: %v", err)
	}
}

// A refusal is never sent again, a server that isn't reached gets nothing, and
// a proxy's error page isn't taken for the master's answer.
func TestFailures(t *testing.T) {
	create := api.ByID("create-project")
	c, f := newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) { problem(w, http.StatusConflict, "name_taken") })
	_, err := c.Call(t.Context(), client.Request{Op: create, Body: map[string]string{"name": "x"}})
	if p, ok := errors.AsType[*client.Problem](err); !ok || p.Code != "name_taken" || p.RequestID != "req-1" || len(p.Errors) != 1 || f.count() != 1 {
		t.Errorf("a refusal = %v after %d requests", err, f.count())
	}

	c, f = newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	})
	if _, err := c.Call(t.Context(), client.Request{Op: api.ByID("get-me")}); err == nil || f.count() != 4 {
		t.Errorf("a GET behind a broken proxy = %v after %d requests, want 4", err, f.count())
	}
	_, err = c.Call(t.Context(), client.Request{Op: create, Body: map[string]string{"name": "x"}})
	if _, ok := errors.AsType[*client.UnknownOutcomeError](err); !ok || f.count() != 5 {
		t.Errorf("a create behind a broken proxy = %v after %d requests, want an unknown outcome after one more", err, f.count())
	}

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c = client.New(client.Config{URL: &url.URL{Scheme: "http", Host: addr}, Token: token, Sleep: func(context.Context, time.Duration) error { return nil }})
	_, err = c.Call(t.Context(), client.Request{Op: create, Body: map[string]string{"name": "x"}})
	if _, ok := errors.AsType[*client.UnreachableError](err); !ok {
		t.Errorf("a create without a server = %v, want that it can't be reached: nothing was sent", err)
	}
}

// The token goes to the master alone: a redirect isn't followed. Neither the
// token nor a body shows in what --debug prints, and /version gets no token.
func TestTokenStays(t *testing.T) {
	var got []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	c, f := newClient(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			if r.Header.Get("Authorization") != "" {
				t.Error("/version got the token")
			}
			_, _ = io.WriteString(w, `{"version":"1.2.3"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("%s got the Authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		http.Redirect(w, r, other.URL+"/stolen", http.StatusTemporaryRedirect)
	})
	if v, err := c.Version(t.Context()); err != nil || v.Version != "1.2.3" {
		t.Errorf("Version = %+v, %v", v, err)
	}
	for _, id := range []string{"get-me", "create-variable"} {
		op := api.ByID(id)
		if _, err := c.Call(t.Context(), client.Request{Op: op, Params: params(op), Body: map[string]string{"value": "hunter2hunter2"}}); err == nil || !strings.Contains(err.Error(), "redirected") {
			t.Errorf("%s that's redirected: %v", id, err)
		}
	}
	if len(got) != 0 {
		t.Errorf("the other server got %d requests", len(got))
	}
	if d := f.debug.String(); d == "" || strings.Contains(d, "mls_") || strings.Contains(d, "hunter2") {
		t.Errorf("--debug prints %q", d)
	}
}

// A stream that drops goes on after its last event, and ends when its function
// says so, or when the master closes it for good.
func TestStream(t *testing.T) {
	op := api.ByID("stream-deployment-output")
	var last []string
	c, _ := newClient(t, func(n int, w http.ResponseWriter, r *http.Request) {
		last = append(last, r.Header.Get("Last-Event-ID"))
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = io.WriteString(w, "retry: 3000\n\n: ping\n\nid: 1\nevent: output\ndata: {\"a\":\ndata: 1}\n\nid: 2\nevent: output\ndata: two\n\nid: 3\nevent: output\ndata: cut")
			w.(http.Flusher).Flush()
			drop(w)
		case 2:
			_, _ = io.WriteString(w, "id: 3\r\nevent: output\r\ndata: three\r\n\r\nevent: closed\ndata: {\"reason\":\"shutting_down\"}\n\n")
		default:
			_, _ = io.WriteString(w, "id: 3\nevent: end\ndata: {}\n\nid: 4\nevent: output\ndata: never\n\n")
		}
	})
	var got []string
	err := c.Stream(t.Context(), client.Request{Op: op, Params: params(op)}, func(e client.Event) error {
		got = append(got, e.Name+" "+string(e.Data))
		if e.Name == "end" {
			return client.ErrStop
		}
		return nil
	})
	want := []string{"output {\"a\":\n1}", "output two", client.Resumed + " ", "output three", client.Resumed + " ", "end {}"}
	if err != nil || !slices.Equal(got, want) || !slices.Equal(last, []string{"", "2", "3"}) {
		t.Errorf("Stream got %q, %v, from %q; want %q from 2 and 3", got, err, last, want)
	}

	c, f := newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "event: closed\ndata: {\"reason\":\"session_ended\"}\n\n")
	})
	err = c.Stream(t.Context(), client.Request{Op: op, Params: params(op)}, func(client.Event) error { return nil })
	if ce, ok := errors.AsType[*client.ClosedError](err); !ok || ce.Reason != "session_ended" || f.count() != 1 {
		t.Errorf("a stream that's closed for good: %v after %d requests", err, f.count())
	}
	c, f = newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, "deployment_not_found")
	})
	err = c.Stream(t.Context(), client.Request{Op: op, Params: params(op)}, func(client.Event) error { return nil })
	if !client.HasCode(err, "deployment_not_found") || f.count() != 1 {
		t.Errorf("a stream of nothing: %v after %d requests", err, f.count())
	}
}

// Names that a path can't hold as they are arrive as they were.
func TestPathsAreEscaped(t *testing.T) {
	op := api.ByID("get-service-webhook")
	c, f := newClient(t, func(_ int, w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	if _, err := c.Call(t.Context(), client.Request{Op: op, Params: map[string]string{"project_id": "p", "service_name": "a/../b c?d"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.requests[0].URL.EscapedPath(); got != "/api/v1/projects/p/services/a%2F..%2Fb%20c%3Fd/webhook" {
		t.Errorf("the path is %s", got)
	}
}
