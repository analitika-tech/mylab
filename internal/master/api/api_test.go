package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// clock is the API's clock in tests, which they move.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logBuffer collects the log, as JSON lines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// records returns the log records with the message msg.
func (l *logBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var recs []map[string]any
	for line := range strings.Lines(l.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			recs = append(recs, rec)
		}
	}
	return recs
}

type testAPI struct {
	*api.API
	logs  *logBuffer
	clock *clock
}

// newAPI returns an API with the test authenticators, a clock at t0, and a
// log that the test can read.
func newAPI(t *testing.T, cfg api.Config) *testAPI {
	t.Helper()
	ta := &testAPI{logs: &logBuffer{}, clock: &clock{now: t0}}
	if cfg.Version == "" {
		cfg.Version = "1.2.3"
	}
	if cfg.Now == nil {
		cfg.Now = ta.clock.Now
	}
	if cfg.Authenticators == nil {
		cfg.Authenticators = testAuthenticators
	}
	log := slog.New(slog.NewJSONHandler(ta.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ta.API = api.New(cfg, log)
	return ta
}

// The principals of the test tokens.
var (
	testUser = request.Principal{
		Kind:      request.User,
		ID:        "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d",
		Email:     "ada@example.com",
		Method:    request.MethodSession,
		SessionID: "019ae182-3c00-7a1b-8c2d-000000000001",
	}
	testWorker = request.Principal{
		Kind:      request.Worker,
		ID:        "019ae182-3c00-7a1b-8c2d-000000000002",
		ProjectID: "019ae182-3c00-7a1b-8c2d-000000000003",
		ServerID:  "019ae182-3c00-7a1b-8c2d-000000000004",
	}
	testJoinToken = request.Principal{
		Kind:      request.JoinToken,
		ID:        "019ae182-3c00-7a1b-8c2d-000000000005",
		ProjectID: "019ae182-3c00-7a1b-8c2d-000000000003",
	}
)

// The test tokens. Each prefix has its own authenticator.
//
//nolint:gosec // G101: tokens that only the test authenticators accept.
const (
	userToken   = "mls_user-token-value"
	userToken2  = "mls_other-user-token-value"
	workerToken = "mlw_worker-token-value"
	joinToken   = "mlj_join-token-value"
	patToken    = "mlp_pat-token-value"
)

// testPATUser is testUser, authenticated with a personal access token.
var testPATUser = request.Principal{
	Kind: request.User, ID: testUser.ID, Email: testUser.Email, Method: request.MethodPAT,
	Token: &request.Token{ID: "019ae182-3c00-7a1b-8c2d-000000000007", Permissions: []string{"users.read"}},
}

var testUser2 = request.Principal{Kind: request.User, ID: "019ae182-3c00-7a1b-8c2d-000000000006", Method: request.MethodSession}

var testAuthenticators = map[string]api.Authenticator{
	"mls_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
		switch string(token.Reveal()) {
		case userToken:
			return testUser, nil
		case userToken2:
			return testUser2, nil
		case "mls_expired":
			return request.Principal{}, apperr.New(apperr.Unauthenticated, "session_expired", "the session has expired")
		case "mls_locked":
			return request.Principal{}, errors.New("database is locked")
		case "mls_unavailable":
			return request.Principal{}, apperr.New(apperr.Unavailable, "database_unavailable", "the database is unavailable")
		case "mls_anonymous":
			return request.Principal{}, nil
		}
		return request.Principal{}, apperr.New(apperr.Unauthenticated, "unauthenticated", "the session token is invalid")
	}),
	"mlw_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
		if string(token.Reveal()) == workerToken {
			return testWorker, nil
		}
		return request.Principal{}, apperr.New(apperr.Unauthenticated, "unauthenticated", "the worker token is invalid")
	}),
	"mlj_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
		if string(token.Reveal()) == joinToken {
			return testJoinToken, nil
		}
		return request.Principal{}, apperr.New(apperr.Unauthenticated, "unauthenticated", "the join token is invalid")
	}),
	"mlp_": api.AuthenticatorFunc(func(_ context.Context, token secret.Value) (request.Principal, error) {
		if string(token.Reveal()) == patToken {
			return testPATUser, nil
		}
		return request.Principal{}, apperr.New(apperr.Unauthenticated, "unauthenticated", "the token is invalid")
	}),
}

// newRequest returns a request with a JSON body, when body isn't empty.
func newRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, target, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// serve serves the request and returns the response.
func (ta *testAPI) serve(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	ta.ServeHTTP(rec, req)
	return rec
}

// get serves a GET of target, with the token when it's not empty.
func (ta *testAPI) get(t *testing.T, target, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequest(t, http.MethodGet, target, "")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return ta.serve(req)
}

// checkStatus fails the test unless the response has the status.
func checkStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, status, rec.Body)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, as DESIGN §5 has it, and returns the problem.
// problem is a problem as clients read it. Unlike api.Problem, it isn't an
// error, which callers would have to check.
type problem struct {
	Type     string             `json:"type"`
	Title    string             `json:"title"`
	Status   int                `json:"status"`
	Detail   string             `json:"detail"`
	Instance string             `json:"instance"`
	Code     string             `json:"code"`
	Errors   []api.ProblemError `json:"errors"`
}

func checkProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) problem {
	t.Helper()
	checkStatus(t, rec, status)
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", ct)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatalf("problem %s: %v", rec.Body, err)
	}
	for _, name := range []string{"type", "title", "status", "detail", "instance", "code", "errors"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("the problem %s has no %s", rec.Body, name)
		}
	}
	if string(fields["errors"]) == "null" {
		t.Errorf("the problem's errors are null, not an array: %s", rec.Body)
	}
	var p problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("problem %s: %v", rec.Body, err)
	}
	if p.Type != "about:blank" || p.Title != http.StatusText(status) || p.Status != status || p.Code != code {
		t.Errorf("problem = %s, want the type about:blank, the title %q, the status %d and the code %q",
			rec.Body, http.StatusText(status), status, code)
	}
	if id := rec.Header().Get("X-Request-ID"); p.Instance != id || id == "" {
		t.Errorf("the problem's instance is %q, and the X-Request-ID %q", p.Instance, id)
	}
	if p.Detail == "" {
		t.Errorf("the problem %s has no detail", rec.Body)
	}
	return p
}

// whoami is what the whoami operation answers: what the handler knows about
// the request.
type whoami struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Email     string `json:"email"`
	ClientIP  string `json:"client_ip"`
	RequestID string `json:"request_id"`
	UserAgent string `json:"user_agent"`
}

type whoamiOutput struct {
	Body whoami
}

// whoamiHandler answers with what it knows about the request.
func whoamiHandler(ctx context.Context, _ *struct{}) (*whoamiOutput, error) {
	info := request.FromContext(ctx)
	out := &whoamiOutput{Body: whoami{
		Kind:      info.Principal.Kind.String(),
		ID:        info.Principal.ID,
		Email:     info.Principal.Email,
		RequestID: info.ID,
		UserAgent: info.UserAgent,
	}}
	if info.ClientIP.IsValid() {
		out.Body.ClientIP = info.ClientIP.String()
	}
	return out, nil
}

// registerWhoami registers GET path, with the permission, served by
// whoamiHandler.
func registerWhoami(ta *testAPI, path, permission string) {
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "whoami" + strings.ReplaceAll(path, "/", "-"), Method: http.MethodGet, Path: path},
		Permission: permission,
	}, whoamiHandler)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("response %s: %v", rec.Body, err)
	}
	return v
}

func TestPing(t *testing.T) {
	ta := newAPI(t, api.Config{})
	rec := ta.get(t, "/api/v1/ping", "")
	checkStatus(t, rec, http.StatusOK)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"pong":true}` {
		t.Errorf("body = %s, want {\"pong\":true}", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestHeaders(t *testing.T) {
	ta := newAPI(t, api.Config{})
	for _, target := range []string{"/api/v1/ping", "/api/v1/nothing-here"} {
		rec := ta.get(t, target, "")
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s: Cache-Control = %q, want no-store", target, got)
		}
		if id := rec.Header().Get("X-Request-ID"); !ids.Valid(id) {
			t.Errorf("GET %s: X-Request-ID = %q, want a new ID", target, id)
		}
	}
	// Every request gets its own ID.
	if a, b := ta.get(t, "/api/v1/ping", ""), ta.get(t, "/api/v1/ping", ""); a.Header().Get("X-Request-ID") == b.Header().Get("X-Request-ID") {
		t.Error("two requests got the same ID")
	}
}

func TestUnmatched(t *testing.T) {
	ta := newAPI(t, api.Config{})
	checkProblem(t, ta.get(t, "/api/v1/nothing-here", ""), http.StatusNotFound, "not_found")

	rec := ta.serve(newRequest(t, http.MethodDelete, "/api/v1/ping", ""))
	checkProblem(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
		t.Errorf("Allow = %q, want GET in it", allow)
	}
}

// errorOutput is the output of the operations that only fail.
type errorOutput struct {
	Body struct{}
}

func TestApplicationErrors(t *testing.T) {
	tests := []struct {
		kind   apperr.Kind
		status int
	}{
		{apperr.NotFound, http.StatusNotFound},
		{apperr.Conflict, http.StatusConflict},
		{apperr.Validation, http.StatusUnprocessableEntity},
		{apperr.Forbidden, http.StatusForbidden},
		{apperr.Unauthenticated, http.StatusUnauthorized},
		{apperr.Unavailable, http.StatusServiceUnavailable},
		{apperr.Timeout, http.StatusGatewayTimeout},
		{apperr.RateLimited, http.StatusTooManyRequests},
	}
	ta := newAPI(t, api.Config{})
	errs := map[string]error{}
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "fail", Method: http.MethodGet, Path: "/api/v1/fail/{kind}"},
		Permission: api.Public,
	}, func(_ context.Context, in *struct {
		Kind string `path:"kind"`
	},
	) (*errorOutput, error) {
		return nil, errs[in.Kind]
	})

	for _, tt := range tests {
		t.Run(tt.kind.String(), func(t *testing.T) {
			code := "test_" + tt.kind.String()
			// Wrapped, as services may return it.
			errs[tt.kind.String()] = fmt.Errorf("context: %w", apperr.New(tt.kind, code, "it went wrong").
				WithDetails(apperr.Detail{Location: "body.compose", Message: "is invalid", Line: 3, Column: 7}).
				WithRetryAfter(1500*time.Millisecond))
			rec := ta.get(t, "/api/v1/fail/"+tt.kind.String(), "")
			p := checkProblem(t, rec, tt.status, code)
			if p.Detail != "it went wrong" {
				t.Errorf("detail = %q, want the error's message", p.Detail)
			}
			want := []api.ProblemError{{Location: "body.compose", Message: "is invalid", Line: 3, Column: 7}}
			if !slices.Equal(p.Errors, want) {
				t.Errorf("errors = %+v, want %+v", p.Errors, want)
			}
			wantAuth, wantRetry := "", ""
			switch tt.status {
			case http.StatusUnauthorized:
				wantAuth = "Bearer"
			case http.StatusTooManyRequests:
				wantRetry = "2" // rounded up
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != wantAuth {
				t.Errorf("WWW-Authenticate = %q, want %q", got, wantAuth)
			}
			if got := rec.Header().Get("Retry-After"); got != wantRetry {
				t.Errorf("Retry-After = %q, want %q", got, wantRetry)
			}
		})
	}

	t.Run("no details", func(t *testing.T) {
		errs["none"] = apperr.New(apperr.NotFound, "server_not_found", "the server doesn't exist")
		rec := ta.get(t, "/api/v1/fail/none", "")
		if p := checkProblem(t, rec, http.StatusNotFound, "server_not_found"); len(p.Errors) != 0 {
			t.Errorf("errors = %+v, want none", p.Errors)
		}
		if !strings.Contains(rec.Body.String(), `"errors":[]`) {
			t.Errorf("body = %s, want errors as an empty array", rec.Body)
		}
	})
}

// A handler may return huma's errors too. They become problems, with the
// status's code.
func TestHumaErrors(t *testing.T) {
	ta := newAPI(t, api.Config{})
	tests := []struct {
		name   string
		err    error
		status int
		code   string
		detail string
		cause  string // what the log gets, for an internal error
	}{
		{"precondition", huma.Error412PreconditionFailed("the ETag doesn't match"), 412, "precondition_failed", "the ETag doesn't match", ""},
		{"teapot", huma.NewError(http.StatusTeapot, "short and stout"), 418, "i_m_a_teapot", "short and stout", ""},
		{
			"internal", huma.Error500InternalServerError("can't query", errors.New("disk I/O error")),
			500, "internal_error", "an internal error occurred", "can't query: disk I/O error",
		},
		{
			"unavailable", huma.Error503ServiceUnavailable("the database is down"),
			503, "unavailable", "an internal error occurred", "the database is down",
		},
	}
	errs := map[string]error{}
	for _, tt := range tests {
		errs[tt.name] = tt.err
	}
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "fail", Method: http.MethodGet, Path: "/api/v1/fail/{name}"},
		Permission: api.Public,
	}, func(_ context.Context, in *struct {
		Name string `path:"name"`
	},
	) (*errorOutput, error) {
		return nil, errs[in.Name]
	})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := ta.get(t, "/api/v1/fail/"+tt.name, "")
			p := checkProblem(t, rec, tt.status, tt.code)
			if p.Detail != tt.detail {
				t.Errorf("detail = %q, want %q", p.Detail, tt.detail)
			}
			if tt.cause == "" {
				return
			}
			if strings.Contains(rec.Body.String(), tt.cause) {
				t.Errorf("the problem %s tells the cause", rec.Body)
			}
			logged := ta.logs.records(t, "API request failed")
			if len(logged) == 0 || logged[len(logged)-1]["error"] != tt.cause || logged[len(logged)-1]["request_id"] != p.Instance {
				t.Errorf("log = %v, want the cause %q with the request ID", logged, tt.cause)
			}
		})
	}
}

func TestUnknownError(t *testing.T) {
	ta := newAPI(t, api.Config{})
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "fail", Method: http.MethodGet, Path: "/api/v1/fail"},
		Permission: api.Public,
	}, func(context.Context, *struct{}) (*errorOutput, error) {
		return nil, errors.New("query servers: disk I/O error at /var/lib/mylab")
	})
	rec := ta.get(t, "/api/v1/fail", "")
	p := checkProblem(t, rec, http.StatusInternalServerError, "internal_error")
	if strings.Contains(rec.Body.String(), "disk I/O") {
		t.Errorf("the problem %s tells the cause", rec.Body)
	}
	logged := ta.logs.records(t, "API request failed")
	if len(logged) != 1 || logged[0]["request_id"] != p.Instance || !strings.Contains(logged[0]["error"].(string), "disk I/O") ||
		logged[0]["level"] != "ERROR" {
		t.Errorf("log = %v, want the cause at ERROR with the request ID %s", logged, p.Instance)
	}
}

func TestPanic(t *testing.T) {
	ta := newAPI(t, api.Config{})
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "panic", Method: http.MethodGet, Path: "/api/v1/panic"},
		Permission: api.Public,
	}, func(context.Context, *struct{}) (*errorOutput, error) {
		panic("the secret is 42")
	})
	rec := ta.get(t, "/api/v1/panic", "")
	p := checkProblem(t, rec, http.StatusInternalServerError, "internal_error")
	for _, leak := range []string{"secret", "goroutine", ".go:"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("the problem %s contains %q", rec.Body, leak)
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	logged := ta.logs.records(t, "panic serving an API request")
	if len(logged) != 1 || logged[0]["request_id"] != p.Instance || logged[0]["panic"] != "the secret is 42" ||
		!strings.Contains(logged[0]["stack"].(string), "api_test.TestPanic") {
		t.Errorf("log = %v, want the panic and its stack, with the request ID %s", logged, p.Instance)
	}
	if access := ta.logs.records(t, "api request"); len(access) != 1 || access[0]["status"] != 500.0 {
		t.Errorf("access log = %v, want one line with the status 500", access)
	}
}

// A panic once the response has started, with a write or with a flush,
// aborts it: it can't become a problem any more.
func TestPanicAfterTheResponseStarted(t *testing.T) {
	for name, start := range map[string]func(huma.Context){
		"a write": func(ctx huma.Context) {
			ctx.SetStatus(http.StatusOK)
			_, _ = ctx.BodyWriter().Write([]byte("partial"))
		},
		"a flush": func(ctx huma.Context) {
			_ = http.NewResponseController(ctx.BodyWriter().(http.ResponseWriter)).Flush()
		},
	} {
		t.Run(name, func(t *testing.T) {
			ta := newAPI(t, api.Config{})
			api.Register(ta.API, api.Operation{
				Operation:  huma.Operation{OperationID: "panic", Method: http.MethodGet, Path: "/api/v1/panic"},
				Permission: api.Public,
			}, func(context.Context, *struct{}) (*streamOutput, error) {
				return &streamOutput{Body: func(ctx huma.Context) {
					start(ctx)
					panic("mid-stream")
				}}, nil
			})
			defer func() {
				if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // recover returns the value itself
					t.Errorf("recovered %v, want http.ErrAbortHandler, to abort the response", v)
				}
				if logged := ta.logs.records(t, "panic serving an API request"); len(logged) != 1 {
					t.Errorf("log = %v, want the panic", logged)
				}
			}()
			ta.get(t, "/api/v1/panic", "")
			t.Error("ServeHTTP returned")
		})
	}
}

type streamOutput struct {
	Body func(huma.Context)
}

// A stream can flush what it has written. (Server-sent events go through
// api.ServeSSE, whose tests are in sse_test.go.)
func TestStream(t *testing.T) {
	ta := newAPI(t, api.Config{})
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "stream", Method: http.MethodGet, Path: "/api/v1/stream"},
		Permission: api.Public,
	}, func(context.Context, *struct{}) (*streamOutput, error) {
		return &streamOutput{Body: func(ctx huma.Context) {
			ctx.SetHeader("Content-Type", "application/x-ndjson")
			if err := http.NewResponseController(ctx.BodyWriter().(http.ResponseWriter)).Flush(); err != nil {
				t.Errorf("Flush: %v", err)
			}
			_, _ = ctx.BodyWriter().Write([]byte("{\"n\":1}\n"))
		}}, nil
	})
	rec := ta.get(t, "/api/v1/stream", "")
	checkStatus(t, rec, http.StatusOK)
	if !rec.Flushed || rec.Body.String() != "{\"n\":1}\n" {
		t.Errorf("flushed %v, body %q; want a flush and the line", rec.Flushed, rec.Body)
	}
	if logged := ta.logs.records(t, "api request"); len(logged) != 1 || logged[0]["status"] != 200.0 {
		t.Errorf("access log = %v, want the status 200", logged)
	}
}

func TestAccessLog(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerWhoami(ta, "/api/v1/projects/{project_id}/whoami", "project.read")
	req := newRequest(t, http.MethodGet, "/api/v1/projects/p1/whoami?search=hunter2", "")
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Cookie", "session=cookie-value")
	req.Header.Set("User-Agent", "agent-value")
	req.RemoteAddr = "198.51.100.7:4321"
	rec := ta.serve(req)
	checkStatus(t, rec, http.StatusOK)

	logs := ta.logs.String()
	for _, leak := range []string{"user-token-value", "Authorization", "authorization", "cookie-value", "hunter2", "agent-value"} {
		if strings.Contains(logs, leak) {
			t.Errorf("the log has %q:\n%s", leak, logs)
		}
	}
	logged := ta.logs.records(t, "api request")
	if len(logged) != 1 {
		t.Fatalf("access log = %v, want one line", logged)
	}
	want := map[string]any{
		"method":         "GET",
		"route":          "/api/v1/projects/{project_id}/whoami",
		"status":         200.0,
		"bytes":          float64(rec.Body.Len()),
		"request_id":     rec.Header().Get("X-Request-ID"),
		"principal_kind": "user",
		"principal_id":   testUser.ID,
		"client_ip":      "198.51.100.7",
	}
	for k, v := range want {
		if logged[0][k] != v {
			t.Errorf("access log %s = %v, want %v", k, logged[0][k], v)
		}
	}
	if _, ok := logged[0]["duration_ms"].(float64); !ok {
		t.Errorf("access log = %v, want duration_ms", logged[0])
	}
}

// net/http drops the body of a response to HEAD, so the access log counts
// none.
func TestAccessLogOfHEAD(t *testing.T) {
	ta := newAPI(t, api.Config{})
	checkStatus(t, ta.serve(newRequest(t, http.MethodHead, "/api/v1/ping", "")), http.StatusOK)
	logged := ta.logs.records(t, "api request")
	if len(logged) != 1 || logged[0]["method"] != "HEAD" || logged[0]["route"] != "/api/v1/ping" || logged[0]["bytes"] != 0.0 {
		t.Errorf("access log = %v, want HEAD /api/v1/ping with 0 bytes", logged)
	}
}

func TestAccessLogOfARefusedPrincipal(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerWhoami(ta, "/api/v1/whoami", api.Worker)
	checkProblem(t, ta.get(t, "/api/v1/whoami", userToken), http.StatusForbidden, "forbidden")
	logged := ta.logs.records(t, "api request")
	if len(logged) != 1 || logged[0]["principal_id"] != testUser.ID || logged[0]["status"] != 403.0 {
		t.Errorf("access log = %v, want the refused user and the status 403", logged)
	}
}

type itemInput struct {
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"10"`
	}
}

type itemOutput struct {
	Body struct {
		Name string `json:"name"`
	}
}

func registerCreateItem(ta *testAPI, maxBodyBytes int64) {
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID:  "create-item",
			Method:       http.MethodPost,
			Path:         "/api/v1/items",
			MaxBodyBytes: maxBodyBytes,
		},
		Permission: api.Public,
	}, func(_ context.Context, in *itemInput) (*itemOutput, error) {
		out := &itemOutput{}
		out.Body.Name = in.Body.Name
		return out, nil
	})
}

func TestRequestErrors(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerCreateItem(ta, 0)

	rec := ta.serve(newRequest(t, http.MethodPost, "/api/v1/items", `{"name":`))
	checkProblem(t, rec, http.StatusBadRequest, "malformed_request")

	rec = ta.serve(newRequest(t, http.MethodPost, "/api/v1/items", `{"name":"far too long a name"}`))
	p := checkProblem(t, rec, http.StatusUnprocessableEntity, "validation_failed")
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.name" || p.Errors[0].Message == "" {
		t.Errorf("errors = %+v, want one about body.name", p.Errors)
	}
	if strings.Contains(rec.Body.String(), "far too long") {
		t.Errorf("the problem %s repeats the value", rec.Body)
	}

	req := newRequest(t, http.MethodPost, "/api/v1/items", `name=a`)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	checkProblem(t, ta.serve(req), http.StatusUnsupportedMediaType, "unsupported_media_type")
}

func TestBodyLimit(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerCreateItem(ta, 0)
	// Valid JSON, just over 1 MiB.
	big := `{"name":"a"` + strings.Repeat(" ", api.DefaultMaxBodyBytes) + `}`
	checkProblem(t, ta.serve(newRequest(t, http.MethodPost, "/api/v1/items", big)), http.StatusRequestEntityTooLarge, "body_too_large")
	// A body of exactly the limit is fine.
	exact := `{"name":"a"` + strings.Repeat(" ", api.DefaultMaxBodyBytes-len(`{"name":"a"}`)) + `}`
	checkStatus(t, ta.serve(newRequest(t, http.MethodPost, "/api/v1/items", exact)), http.StatusOK)

	// An operation can raise its limit, as those that take a stack do.
	ta = newAPI(t, api.Config{})
	registerCreateItem(ta, 2<<20)
	checkStatus(t, ta.serve(newRequest(t, http.MethodPost, "/api/v1/items", big)), http.StatusOK)
}

// The document fails when a text links to a schema that it doesn't have,
// such as one that only an operation's description names, which huma
// leaves out of it (#190).
func TestDocumentSchemaLinks(t *testing.T) {
	type unused struct {
		Name string `json:"name"`
	}
	ta := newAPI(t, api.Config{})
	ref := ta.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[unused](), true, "").Ref
	api.Register(ta.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-linked", Method: http.MethodGet, Path: "/api/v1/linked",
			Description: "Its webhook sends an Unused (" + ref + "), and a Gone (#/components/schemas/Gone).",
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*struct{}, error) { return &struct{}{}, nil })
	_, err := ta.Document()
	want := "api: the OpenAPI document links to schemas that it doesn't have, which only texts name: refer to " +
		"each, as an SSE operation's description does to its events' data: Gone, Unused"
	if err == nil || err.Error() != want {
		t.Errorf("Document = %v, want the error %q", err, want)
	}
	checkStatus(t, ta.get(t, "/api/v1/openapi.json", ""), http.StatusInternalServerError)
}

func TestDocument(t *testing.T) {
	ta := newAPI(t, api.Config{Version: "1.2.3"})
	rec := ta.get(t, "/api/v1/openapi.json", "")
	checkStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	want, err := ta.Document()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.Body.Bytes(), want) {
		t.Error("GET /api/v1/openapi.json isn't Document")
	}

	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Version string `json:"version"`
		} `json:"info"`
		Servers    []any                                 `json:"servers"`
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			SecuritySchemes map[string]struct {
				Type   string `json:"type"`
				Scheme string `json:"scheme"`
			} `json:"securitySchemes"`
		} `json:"components"`
	}
	if err := json.Unmarshal(want, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Version != "1.2.3" || doc.Servers != nil {
		t.Errorf("openapi %q, info.version %q, servers %v; want 3.1.0, 1.2.3 and no servers", doc.OpenAPI, doc.Info.Version, doc.Servers)
	}
	if s := doc.Components.SecuritySchemes["bearerAuth"]; s.Type != "http" || s.Scheme != "bearer" {
		t.Errorf("bearerAuth = %+v, want an HTTP bearer scheme", s)
	}
	for _, path := range []string{"/api/v1/ping", "/api/v1/openapi.json"} {
		if _, ok := doc.Paths[path]["get"]; !ok {
			t.Errorf("the document has no GET %s", path)
		}
	}
	if _, ok := doc.Paths["/api/v1/docs"]; ok {
		t.Error("the document has the reference page")
	}
	if err := api.CheckPermissions(ta.OpenAPI()); err != nil {
		t.Error(err)
	}
	if !bytes.HasSuffix(want, []byte("}\n")) || bytes.Contains(want, []byte(`\u003c`)) {
		t.Error("the document doesn't end with a newline, or escapes <")
	}
}

func TestDocs(t *testing.T) {
	ta := newAPI(t, api.Config{Development: true})
	rec := ta.get(t, "/api/v1/docs", "")
	checkStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
	if !strings.Contains(rec.Body.String(), `apiDescriptionUrl="/api/v1/openapi.json"`) {
		t.Errorf("the page doesn't load the document:\n%s", rec.Body)
	}

	ta = newAPI(t, api.Config{Development: false})
	checkProblem(t, ta.get(t, "/api/v1/docs", ""), http.StatusNotFound, "not_found")
}
