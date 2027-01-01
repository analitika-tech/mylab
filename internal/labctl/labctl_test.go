package labctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	docssite "github.com/analitika-tech/mylab/docs/site"
	"github.com/analitika-tech/mylab/internal/labctl/config"
	"github.com/analitika-tech/mylab/internal/platform/cliinstall"
)

// The IDs of the fake master's resources, and its tokens.
const (
	projectID    = "01a25eb5-0000-7000-8000-000000000001"
	stackID      = "01a25eb5-0000-7000-8000-000000000002"
	deploymentID = "01a25eb5-0000-7000-8000-000000000003"
	deviceCode   = "mld_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	userCode     = "BDKF-XQTM"
)

func sessionToken(n int) string {
	return "mls_" + strings.Repeat("abcdefgh"[n:n+1], 52)
}

// fakeMaster answers as a master does: what each test needs, by method and
// path below /api/v1, with a handler that the test may replace.
type fakeMaster struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	calls    []fakeCall
	version  string
	// cliVersion is the version of the labctl that it serves, or "".
	cliVersion string
	// sessions are the valid tokens.
	sessions map[string]bool
}

type fakeCall struct {
	op, query, auth, body string
	header                http.Header
}

func newFakeMaster(t *testing.T) *fakeMaster {
	t.Helper()
	m := &fakeMaster{t: t, handlers: map[string]http.HandlerFunc{}, sessions: map[string]bool{}, version: "1.2.0"}
	m.srv = httptest.NewServer(m)
	t.Cleanup(m.srv.Close)
	m.json("GET /me", `{"id":"u1","email":"ada@lab.test","display_name":"Ada"}`)
	m.json("GET /projects", `{"items":[{"id":"`+projectID+`","name":"genomics"}],"next_cursor":null}`)
	m.json("GET /projects/"+projectID+"/stacks", `{"items":[{"id":"`+stackID+`","name":"hello","latest_revision":{"number":3}}],"next_cursor":null}`)
	m.json("GET /projects/"+projectID, `{"id":"`+projectID+`","name":"genomics"}`)
	m.handle("POST /auth/sign-out", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		delete(m.sessions, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	return m
}

func (m *fakeMaster) handle(op string, h http.HandlerFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[op] = h
}

func (m *fakeMaster) json(op, body string) {
	m.handle(op, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
}

func problem(w http.ResponseWriter, status int, code, detail, errs string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Request-ID", "req-42")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"code":%q,"detail":%q,"errors":[%s]}`, code, detail, errs) //nolint:gosec // G705: a test's own JSON.
}

func (m *fakeMaster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/version" {
		_, _ = fmt.Fprintf(w, `{"version":%q,"cli_version":%q}`, m.version, m.cliVersion)
		return
	}
	op := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	m.mu.Lock()
	m.calls = append(m.calls, fakeCall{op: op, query: r.URL.RawQuery, auth: tok, body: string(b), header: r.Header.Clone()})
	h, valid := m.handlers[op], m.sessions[tok]
	m.mu.Unlock()
	switch {
	case tok != "" && !valid, tok == "" && !strings.HasPrefix(op, "POST /auth/device-logins") && !strings.HasPrefix(op, "GET /docs/"):
		problem(w, http.StatusUnauthorized, "unauthenticated", "sign in again", "")
	case h == nil:
		problem(w, http.StatusNotFound, "not_found", "no "+op, "")
	default:
		h(w, r)
	}
}

// callsTo returns the calls of the operation.
func (m *fakeMaster) callsTo(op string) []fakeCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var cs []fakeCall
	for _, c := range m.calls {
		if c.op == op {
			cs = append(cs, c)
		}
	}
	return cs
}

// allCalls returns every call, in order.
func (m *fakeMaster) allCalls() []fakeCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// user is a user of labctl, with their own config file.
type user struct {
	t          *testing.T
	env        Env
	out, err   bytes.Buffer
	opened     []string
	interrupts chan os.Signal
}

func newUser(t *testing.T) *user {
	t.Helper()
	u := &user{t: t, interrupts: make(chan os.Signal, 4)}
	u.env = Env{
		Stdin: strings.NewReader(""), Getenv: func(string) string { return "" },
		ConfigPath:  filepath.Join(t.TempDir(), "labctl", "config.json"),
		OpenBrowser: func(url string) error { u.opened = append(u.opened, url); return nil },
		Hostname:    func() (string, error) { return "build-01", nil },
		Interrupts:  u.interrupts,
		Sleep:       func(ctx context.Context, _ time.Duration) error { return context.Cause(ctx) },
		Version:     "1.2.3",
	}
	return u
}

// loggedIn returns a user with a session of m, and genomics as their default
// project.
func loggedIn(t *testing.T, m *fakeMaster) *user {
	t.Helper()
	u := newUser(t)
	m.sessions[sessionToken(0)] = true
	f, err := config.Load(u.env.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	f.Current = "lab"
	f.Contexts["lab"] = &config.Context{URL: m.srv.URL, Token: config.Token(sessionToken(0)), User: "ada@lab.test", ProjectID: projectID, ProjectName: "genomics"}
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	return u
}

// run runs labctl, and returns its exit code. Every run checks that no token,
// nor the device code, was printed.
func (u *user) run(args ...string) int {
	u.t.Helper()
	u.out.Reset()
	u.err.Reset()
	u.env.Stdout, u.env.Stderr = &u.out, &syncWriter{w: &u.err}
	code := Run(u.t.Context(), args, u.env)
	for _, s := range []string{u.out.String(), u.err.String()} {
		if strings.Contains(s, "mls_") || strings.Contains(s, "mld_") {
			u.t.Errorf("labctl %s prints a token: %s", strings.Join(args, " "), s)
		}
	}
	return code
}

// syncWriter is a writer that goroutines share.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}

// check runs labctl, and fails the test unless it exits with code, and prints
// each of texts to stdout or stderr.
func (u *user) check(code int, args []string, texts ...string) {
	u.t.Helper()
	got := u.run(args...)
	all := u.out.String() + u.err.String()
	if got != code {
		u.t.Fatalf("labctl %s exits with %d, want %d:\n%s", strings.Join(args, " "), got, code, all)
	}
	for _, s := range texts {
		if !strings.Contains(all, s) {
			u.t.Errorf("labctl %s doesn't print %q:\n%s", strings.Join(args, " "), s, all)
		}
	}
}

func (u *user) config() *config.File {
	u.t.Helper()
	f, err := config.Load(u.env.ConfigPath)
	if err != nil {
		u.t.Fatal(err)
	}
	return f
}

// deviceLogins makes m answer device logins, which give the session with the
// token after the answers of polls: the codes of problems.
func (m *fakeMaster) deviceLogins(token string, polls ...string) {
	m.json("POST /auth/device-logins", `{"device_code":"`+deviceCode+`","user_code":"`+userCode+`","verification_url":"`+m.srv.URL+
		`/device","verification_url_complete":"`+m.srv.URL+`/device?code=`+userCode+`","expires_at":"2099-01-01T00:00:00Z","interval_seconds":5}`)
	n := 0
	status := map[string]int{"device_login_pending": 409, "device_login_denied": 403, "invalid_or_expired_device_login": 401}
	m.handle("POST /auth/device-logins/redeem", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["device_code"] != deviceCode {
			m.t.Errorf("a redemption with %v, %v", in, err)
		}
		if n < len(polls) {
			n++
			problem(w, status[polls[n-1]], polls[n-1], "no", "")
			return
		}
		m.mu.Lock()
		m.sessions[token] = true
		m.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"token":%q,"session":{"id":"s1"},"user":{"email":"ada@lab.test"}}`, token)
	})
}

// login shows the code, opens the browser, polls, and stores the session once
// it works. Logging in again signs the old session out, after the new one
// works, and keeps the default project.
func TestLogin(t *testing.T) {
	m := newFakeMaster(t)
	u := newUser(t)
	m.deviceLogins(sessionToken(1), "device_login_pending", "device_login_pending")
	u.check(0, []string{"login", m.srv.URL + "/", "--debug"}, userCode, m.srv.URL+"/device?code="+userCode, "Logged in to "+m.srv.URL+" as ada@lab.test.", "request ID")
	if !slices.Equal(u.opened, []string{m.srv.URL + "/device?code=" + userCode}) {
		t.Errorf("the browser opened %q", u.opened)
	}
	if c := m.callsTo("POST /auth/device-logins"); len(c) != 1 || c[0].body != `{"client_name":"labctl on build-01"}` || !strings.HasPrefix(c[0].header.Get("User-Agent"), "labctl/") {
		t.Errorf("the login started with %+v", c)
	}
	name := strings.TrimPrefix(m.srv.URL, "http://")
	f := u.config()
	if c := f.Contexts[name]; f.Current != name || c == nil || c.URL != m.srv.URL || c.Token.Reveal() != sessionToken(1) {
		t.Fatalf("the contexts are %+v", f)
	}

	u.check(0, []string{"project", "use", "genomics"}, "genomics")
	// Without a URL, it's the context's master again.
	m.deviceLogins(sessionToken(1))
	u.check(0, []string{"login", "--no-browser"}, userCode)
	m.sessions[sessionToken(1)] = true
	m.deviceLogins(sessionToken(2))
	if len(u.opened) != 1 {
		t.Errorf("--no-browser opened %q", u.opened[1:])
	}
	u.check(0, []string{"login", m.srv.URL}, "Logged in")
	out := m.callsTo("POST /auth/sign-out")
	if len(out) == 0 || out[len(out)-1].auth != sessionToken(1) || m.sessions[sessionToken(1)] || !m.sessions[sessionToken(2)] {
		t.Errorf("the old session wasn't signed out: %+v", out)
	}
	if c := u.config().Contexts[name]; c.Token.Reveal() != sessionToken(2) || c.ProjectName != "genomics" {
		t.Errorf("the context is %+v", *c)
	}
}

// A login that's denied, that expires or whose session doesn't work stores
// nothing, and exits with 3. So does a URL that would send the token in the
// clear.
func TestLoginFails(t *testing.T) {
	for poll, want := range map[string]string{
		"device_login_denied":             "denied",
		"invalid_or_expired_device_login": "expired",
	} {
		m := newFakeMaster(t)
		u := newUser(t)
		m.deviceLogins(sessionToken(1), "device_login_pending", poll)
		u.check(3, []string{"login", m.srv.URL}, want)
		if _, err := os.Stat(u.env.ConfigPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after %s, there's a config file: %v", poll, err)
		}
	}

	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.deviceLogins(sessionToken(1))
	m.handle("GET /me", func(w http.ResponseWriter, _ *http.Request) { problem(w, 500, "internal_error", "oops", "") })
	u.check(3, []string{"login", m.srv.URL, "--context", "lab"}, "nothing was stored")
	if m.sessions[sessionToken(1)] {
		t.Error("the new session, which nobody uses, is still valid")
	}
	if !m.sessions[sessionToken(0)] || u.config().Contexts["lab"].Token.Reveal() != sessionToken(0) {
		t.Error("the old session went, though the new one doesn't work")
	}

	u = newUser(t)
	u.check(3, []string{"login", "http://lab.example.com"}, "in the clear", "--allow-insecure")
	u.check(3, []string{"login"}, "MYLAB_URL")
	u.check(3, []string{"me"}, "unknown command")
	u.env.Getenv = func(k string) string { return map[string]string{"MYLAB_URL": m.srv.URL}[k] }
	m.json("GET /me", `{"email":"ada@lab.test"}`)
	u.check(0, []string{"login"}, "Logged in")
}

// An interrupt during a login stores nothing.
func TestLoginInterrupted(t *testing.T) {
	m := newFakeMaster(t)
	u := newUser(t)
	m.deviceLogins(sessionToken(1), slices.Repeat([]string{"device_login_pending"}, 1000)...)
	polls := 0
	u.env.Sleep = func(ctx context.Context, _ time.Duration) error {
		if polls++; polls == 3 {
			u.interrupts <- os.Interrupt
			<-ctx.Done()
		}
		return context.Cause(ctx)
	}
	u.check(130, []string{"login", m.srv.URL})
	if _, err := os.Stat(u.env.ConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there's a config file: %v", err)
	}
}

// logout signs the session out and deletes its token, which it does too when
// the master can't be reached, with a warning. The next command says to log
// in, as it does once the session was revoked.
func TestLogout(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	u.check(0, []string{"logout"}, "Logged out of "+m.srv.URL)
	if m.sessions[sessionToken(0)] || u.config().Contexts["lab"].Token != "" {
		t.Error("the session or its token is still there")
	}
	u.check(3, []string{"project", "list"}, "labctl login "+m.srv.URL+" --context lab")
	u.check(0, []string{"logout"}, "already")

	u = loggedIn(t, m)
	delete(m.sessions, sessionToken(0))
	u.check(3, []string{"project", "list"}, "your session has ended, or was revoked: run labctl login "+m.srv.URL)

	u = loggedIn(t, m)
	m.srv.Close()
	u.check(0, []string{"logout"}, "stays valid until it ends", m.srv.URL+"/account")
	if u.config().Contexts["lab"].Token != "" {
		t.Error("the token is still there")
	}
}

// auth status shows the user, their permissions and the session's end, and
// warns of one that ends within 3 days, however active it is.
func TestAuthStatus(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	u.env.Now = func() time.Time { return now }
	m.json("GET /me/permissions", `{"is_admin":false,"platform":["projects.create"],"project":{"project_id":"p","roles":["owner"],"permissions":["stacks.read"]}}`)
	session := func(expires time.Time) {
		m.json("GET /me/sessions", `{"items":[{"id":"other","current":false,"expires_at":"2026-12-10T10:00:00Z","idle_expires_at":"2026-12-10T10:00:00Z"},{"id":"mine","current":true,"expires_at":"`+
			expires.Format(time.RFC3339)+`","idle_expires_at":"2026-12-17T09:00:00Z"}],"next_cursor":null}`)
	}
	session(now.Add(20 * 24 * time.Hour))
	u.check(0, []string{"auth", "status"}, "ada@lab.test", "projects.create", "owner", "mine", "2026-12-17 09:00:00Z")
	if strings.Contains(u.err.String(), "warning") {
		t.Errorf("a warning with 20 days left: %s", u.err.String())
	}
	session(now.Add(3*24*time.Hour - time.Minute))
	u.check(0, []string{"auth", "status"}, "warning: your session ends in 2 days", "labctl login")
	u.check(0, []string{"auth", "status", "-o", "json"})
	var v struct {
		User    struct{ Email string }
		Session struct{ ID string }
	}
	if err := json.Unmarshal(u.out.Bytes(), &v); err != nil || v.User.Email != "ada@lab.test" || v.Session.ID != "mine" {
		t.Errorf("the JSON is %s, %v", u.out.String(), err)
	}
}

// -o json prints the API's answer byte for byte, whatever labctl knows of it.
// YAML has the same fields in the same order. A table has every page.
func TestOutput(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const body = `{"name":"gen<omics>","zeta":1.50,"alpha":[ {"b":null,"a":"1"} ],"unknown":{"x":true},"text":"a\nb","id":"` + projectID + `"}` + "\n"
	m.json("GET /projects/"+projectID, body)
	u.check(0, []string{"project", "get", projectID, "-o", "json"})
	if u.out.String() != body {
		t.Errorf("the output is %q, want the API's %q", u.out.String(), body)
	}
	u.check(0, []string{"-o", "yaml", "project", "get", projectID})
	if want := "name: gen<omics>\nzeta: 1.50\nalpha:\n  - b: null\n    a: \"1\"\nunknown:\n  x: true\ntext: |-\n  a\n  b\nid: " + projectID + "\n"; u.out.String() != want {
		t.Errorf("the YAML is %q, want %q", u.out.String(), want)
	}

	pages := map[string]string{
		"":   `{"items":[{"id":"1","name":"one","cluster_type":"swarm"}],"next_cursor":"c1"}`,
		"c1": `{"items":[{"id":"2","name":"tw\u001b[31mo\u202e","cluster_type":"swarm"}],"next_cursor":null}`,
	}
	m.handle("GET /projects", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, pages[r.URL.Query().Get("cursor")])
	})
	u.check(0, []string{"project", "list"}, "NAME", "one", "tw\ufffd[31mo\ufffd")
	u.check(0, []string{"project", "list", "--limit", "1", "-o", "json"}, "--cursor c1")
	if u.out.String() != pages[""]+"\n" {
		t.Errorf("a page as JSON is %q", u.out.String())
	}
	u.check(3, []string{"project", "list", "-o", "xml"}, "table, json or yaml")
}

// A problem prints as one line with its code and message, and --debug adds the
// request's ID.
func TestProblem(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.handle("POST /projects", func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 422, "validation_failed", "the request is invalid", `{"location":"body.name","message":"is too long"}`)
	})
	u.check(3, []string{"project", "create", "x"})
	if want := "labctl: validation_failed: the request is invalid (name: is too long)\n"; u.err.String() != want {
		t.Errorf("stderr is %q, want %q", u.err.String(), want)
	}
	u.check(3, []string{"project", "create", "x", "--debug"}, "(request ID req-42)", "debug: POST /api/v1/projects: 422")
}

// terminal is a fake terminal.
type terminal struct{ password string }

func (t terminal) ReadPassword() ([]byte, error) { return []byte(t.password), nil }
func (terminal) Size() (int, int, error)         { return 100, 30, nil }
func (terminal) Raw() (func(), error)            { return func() {}, nil }

// Secrets come from a file, from stdin, or from a prompt: never from a flag.
// None is printed, not even with --debug.
func TestSecretInput(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const op = "POST /projects/" + projectID + "/variables"
	m.json(op, `{"name":"DB_PASSWORD","secret":true,"value":null,"version":1}`)
	const secret = "hunter2 hunter2"
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	create := []string{"variable", "create", "DB_PASSWORD", "--secret", "--debug"}
	for name, setup := range map[string]func() []string{
		"a file": func() []string { return append(slices.Clone(create), "--value-file", file) },
		"stdin":  func() []string { u.env.Stdin = strings.NewReader(secret + "\r\n"); return create },
		"a prompt": func() []string {
			u.env.Stdin, u.env.Terminal = strings.NewReader(""), terminal{password: secret}
			return create
		},
	} {
		u.env.Terminal = nil
		before := len(m.callsTo(op))
		u.check(0, setup(), "DB_PASSWORD")
		cs := m.callsTo(op)
		if len(cs) != before+1 || cs[before].body != `{"name":"DB_PASSWORD","secret":true,"value":"`+secret+`"}` {
			t.Errorf("from %s, the master got %+v", name, cs[before:])
		}
		if strings.Contains(u.out.String()+u.err.String(), "hunter2") {
			t.Errorf("from %s, the secret is printed: %s%s", name, u.out.String(), u.err.String())
		}
	}
	u.check(3, []string{"variable", "create", "X", "--value", secret}, "not defined: --value")
}

// stream answers with the events of a deployment's output, then, unless hold
// is nil, the end that hold returns.
func stream(events string, hold func(r *http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
		w.(http.Flusher).Flush()
		if hold != nil {
			_, _ = io.WriteString(w, hold(r))
		}
	}
}

const (
	deployOp = "POST /projects/" + projectID + "/stacks/" + stackID + "/deployments"
	outputOp = "GET /projects/" + projectID + "/deployments/" + deploymentID + "/output"
	cancelOp = "POST /projects/" + projectID + "/deployments/" + deploymentID + "/cancel"
	chunk    = "id: 1\nevent: output\ndata: {\"seq\":1,\"text\":\"deploying\\nhel\"}\n\nid: 2\nevent: output\ndata: {\"seq\":2,\"text\":\"lo_web\"}\n\n"
)

func endEvent(status string) string {
	return "id: 2\nevent: end\ndata: {\"status\":\"" + status + "\"}\n\n"
}

// deploy --follow streams the output to stdout, and exits with 0, 1 or 2 for a
// deployment that succeeded, failed or was cancelled.
func TestDeployFollow(t *testing.T) {
	for status, code := range map[string]int{"succeeded": 0, "failed": 1, "cancelled": 2} {
		m := newFakeMaster(t)
		u := loggedIn(t, m)
		m.json(deployOp, `{"id":"`+deploymentID+`","status":"queued"}`)
		m.handle(outputOp, stream(chunk+endEvent(status), nil))
		u.check(code, []string{"deploy", "hello", "--follow", "--timeout", "2m"}, status)
		if u.out.String() != "deploying\nhello_web\n" {
			t.Errorf("stdout is %q", u.out.String())
		}
		if cs := m.callsTo(deployOp); len(cs) != 1 || cs[0].body != `{"timeout_seconds":120,"trigger":"cli"}` || cs[0].header.Get("Idempotency-Key") == "" {
			t.Errorf("the deploy was %+v", cs)
		}
	}
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	u.check(3, []string{"deploy", "nope", "--follow"}, `there's no stack "nope"`)
	u.check(3, []string{"deploy", "hello", "--cancel-on-interrupt"}, "needs --follow")
	m.handle(deployOp, func(w http.ResponseWriter, _ *http.Request) { problem(w, 503, "cluster_unavailable", "no manager", "") })
	u.check(3, []string{"deploy", "hello", "--follow"}, "cluster_unavailable: no manager")
}

// After a deploy that fails, deploy, stack apply --deploy and revision
// restore --deploy print the restore that the inventory's deployment_failed
// of the stack suggests (#243), with the context's flag; nothing when it
// suggests none, or is about another stack, and nothing either when the
// inventory can't be read, or for a deploy that succeeds. The exit code is
// the deployment's.
func TestFailedDeploySuggestsRestore(t *testing.T) {
	const (
		inventoryOp = "GET /projects/" + projectID + "/inventory"
		restore     = "labctl revision restore hello 2 --deploy --follow --project " + projectID
		message     = "Revision 3 failed to deploy; revision 2 is the last that deployed. labctl deployment output " + deploymentID +
			" --project " + projectID + " says why. The next deploy takes revision 3 again, unless a restore of revision 2 makes it the latest."
	)
	item := func(stack, command string) string {
		return `{"code":"deployment_failed","message":"` + message + `","resource":{"type":"stack","id":"` + stack +
			`","name":"hello"},"command":"` + command + `","permission":"stacks.update"}`
	}
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(deployOp, `{"id":"`+deploymentID+`","status":"queued"}`)
	m.handle(outputOp, stream(chunk+endEvent("failed"), nil))
	m.json(inventoryOp, `{"attention":{"items":[`+item("other", "labctl revision restore other 1 --deploy --follow")+`,`+
		item(stackID, restore)+`]}}`)
	file := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(file, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.json("GET /projects/"+projectID+"/stacks/"+stackID, `{"id":"`+stackID+`","content":"old","latest_revision":{"number":2}}`)
	m.json("POST /projects/"+projectID+"/stacks/"+stackID+"/revisions",
		`{"id":"r3","number":3,"deployment":{"id":"`+deploymentID+`","status":"queued"}}`)
	m.json("POST /projects/"+projectID+"/stacks/"+stackID+"/revisions/2/restore",
		`{"revision":{"number":3},"deployment":{"id":"`+deploymentID+`","status":"queued"}}`)
	for _, args := range [][]string{
		{"deploy", "hello", "--follow"},
		{"stack", "apply", "-f", file, "--stack", "hello", "--deploy", "--follow"},
		{"revision", "restore", "hello", "2", "--deploy", "--follow"},
	} {
		u.check(1, args, "The deployment "+deploymentID+": failed.\n"+message+"\nRestore it with: "+restore+"\n")
		if strings.Contains(u.out.String(), "Restore") || strings.Contains(u.err.String(), "restore other") {
			t.Errorf("labctl %s prints the restore on stdout, or another stack's:\n%s%s", strings.Join(args, " "), u.out.String(), u.err.String())
		}
	}
	u.check(1, []string{"deploy", "hello", "--follow", "--context", "lab"}, "Restore it with: "+restore+" --context lab\n")

	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"no restore": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"attention":{"items":[`+item(stackID, "labctl deployment output "+deploymentID)+`]}}`)
		},
		"another stack's": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"attention":{"items":[`+item("other", restore)+`]}}`)
		},
		"no inventory": func(w http.ResponseWriter, _ *http.Request) { problem(w, 403, "permission_denied", "no", "") },
	} {
		m.handle(inventoryOp, answer)
		u.check(1, []string{"deploy", "hello", "--follow"}, "failed.")
		if strings.Contains(u.err.String(), "Restore it") {
			t.Errorf("with %s, labctl prints a restore:\n%s", name, u.err.String())
		}
	}

	m.json(inventoryOp, `{"attention":{"items":[`+item(stackID, restore)+`]}}`)
	before := len(m.callsTo(inventoryOp))
	m.handle(outputOp, stream(chunk+endEvent("succeeded"), nil))
	u.check(0, []string{"deploy", "hello", "--follow"}, "succeeded")
	if n := len(m.callsTo(inventoryOp)); n != before {
		t.Errorf("a deploy that succeeded read the inventory %d times", n-before)
	}
}

// Ctrl-C stops following, and says how to go on. With --cancel-on-interrupt, it
// cancels the deployment, and follows it to its end.
func TestInterruptFollow(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(deployOp, `{"id":"`+deploymentID+`","status":"queued"}`)
	m.handle(outputOp, stream(chunk, func(r *http.Request) string {
		u.interrupts <- os.Interrupt
		<-r.Context().Done()
		return ""
	}))
	u.check(130, []string{"deploy", "hello", "--follow"}, "the deployment goes on", "labctl deployment output "+deploymentID+" --follow --project "+projectID)
	if n := len(m.callsTo(cancelOp)); n != 0 {
		t.Errorf("Ctrl-C cancelled the deployment %d times", n)
	}

	cancelled := make(chan struct{})
	m.handle(cancelOp, func(w http.ResponseWriter, _ *http.Request) {
		close(cancelled)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"id":"`+deploymentID+`"}`)
	})
	m.handle(outputOp, stream(chunk, func(*http.Request) string {
		u.interrupts <- os.Interrupt
		<-cancelled
		return endEvent("cancelled")
	}))
	u.check(2, []string{"deploy", "hello", "--follow", "--cancel-on-interrupt"}, "Cancelling the deployment", "cancelled")

	// An interrupt that comes before the deployment has an ID isn't lost.
	cancelled = make(chan struct{})
	m.handle(deployOp, func(w http.ResponseWriter, _ *http.Request) {
		u.interrupts <- os.Interrupt
		for len(u.interrupts) > 0 {
			time.Sleep(time.Millisecond)
		}
		_, _ = io.WriteString(w, `{"id":"`+deploymentID+`","status":"queued"}`)
	})
	m.handle(outputOp, stream(chunk, func(*http.Request) string {
		<-cancelled
		return endEvent("cancelled")
	}))
	u.check(2, []string{"deploy", "hello", "--follow", "--cancel-on-interrupt"}, "cancelled")
}

// apply saves a revision with the source cli, based on the latest, and creates
// the stack when there's none. An unchanged file saves nothing. --deploy
// deploys exactly that revision: a new one in the same request, which the
// master saves with its deployment, or not at all (#244), and an unchanged
// one as it is. A --timeout out of the master's range sends nothing, and a
// file's problems print at their places.
func TestStackApply(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	// The stack is called after the file's directory.
	dir := filepath.Join(t.TempDir(), "Hello")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "compose.yaml")
	const content = "services: {}\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	const stack, revisions = "GET /projects/" + projectID + "/stacks/" + stackID, "POST /projects/" + projectID + "/stacks/" + stackID + "/revisions"
	m.json(stack, `{"id":"`+stackID+`","content":"old","latest_revision":{"number":3}}`)
	m.json(revisions, `{"id":"r4","number":4,"deployment":{"id":"`+deploymentID+`","status":"queued"}}`)
	m.handle(outputOp, stream(endEvent("succeeded"), nil))
	u.check(0, []string{"stack", "apply", "-f", file, "--deploy", "--follow", "--timeout", "90s"}, "Revision 4", "succeeded")
	if cs := m.callsTo(revisions); len(cs) != 1 ||
		cs[0].body != `{"base_revision":3,"content":"services: {}\n","deploy":true,"source":"cli","timeout_seconds":90,"trigger":"cli"}` {
		t.Errorf("the revision was %+v", cs)
	}
	if cs := m.callsTo(deployOp); len(cs) != 0 {
		t.Errorf("a new revision was deployed with a request of its own: %+v", cs)
	}

	// A refused deploy is the save's refusal: there's nothing to deploy.
	m.handle(revisions, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 409, "deployment_in_progress", "a deployment of the stack is queued or running", "")
	})
	u.check(3, []string{"stack", "apply", "-f", file, "--deploy"}, "deployment_in_progress")
	if cs := m.callsTo(deployOp); len(cs) != 0 {
		t.Errorf("a refused save was deployed: %+v", cs)
	}

	// A timeout that the master would refuse sends nothing.
	before := len(m.allCalls())
	for _, timeout := range []string{"45s", "2h"} {
		u.check(3, []string{"stack", "apply", "-f", file, "--deploy", "--timeout", timeout}, "--timeout must be from 60s to 1h")
	}
	if calls := m.allCalls(); len(calls) != before {
		t.Errorf("a timeout out of range sent %+v", calls[before:])
	}

	m.json(stack, `{"id":"`+stackID+`","content":"services: {}\n","latest_revision":{"number":4}}`)
	u.env.Stdin = strings.NewReader(content)
	u.check(3, []string{"stack", "apply", "-f", "-"}, "--stack is required")
	u.check(0, []string{"stack", "apply", "-f", "-", "--stack", "hello"}, "unchanged, at revision 4")
	if n := len(m.callsTo(revisions)); n != 2 {
		t.Errorf("an unchanged file saved %d revisions", n-2)
	}
	// An unchanged file's --deploy deploys the latest revision, as it is.
	m.json(deployOp, `{"id":"`+deploymentID+`","status":"queued"}`)
	u.check(0, []string{"stack", "apply", "-f", file, "--stack", "hello", "--deploy"}, deploymentID)
	if cs := m.callsTo(deployOp); len(cs) != 1 || cs[0].body != `{"expected_revision":4,"trigger":"cli"}` {
		t.Errorf("the deploy was %+v", cs)
	}

	const stacks = "POST /projects/" + projectID + "/stacks"
	m.json(stacks, `{"id":"new","content":"","latest_revision":{"number":1},"deployment":null}`)
	u.check(0, []string{"stack", "apply", "-f", file, "--stack", "other"}, "Stack other created, with revision 1")
	if cs := m.callsTo(stacks); len(cs) != 1 || !strings.Contains(cs[0].body, `"source":"cli"`) || !strings.Contains(cs[0].body, `"name":"other"`) ||
		strings.Contains(cs[0].body, `"deploy"`) {
		t.Errorf("the stack was %+v", cs)
	}
	// A stack that apply creates is deployed in the same request.
	m.json(stacks, `{"id":"new","content":"","latest_revision":{"number":1},"deployment":{"id":"`+deploymentID+`","status":"queued"}}`)
	u.check(0, []string{"stack", "apply", "-f", file, "--stack", "third", "--deploy"}, "Stack third created, with revision 1", deploymentID)
	if cs := m.callsTo(stacks); len(cs) != 2 || !strings.Contains(cs[1].body, `"deploy":true`) || !strings.Contains(cs[1].body, `"trigger":"cli"`) {
		t.Errorf("the stack was %+v", cs)
	}
	if cs := m.callsTo(deployOp); len(cs) != 1 {
		t.Errorf("a created stack was deployed with a request of its own: %+v", cs)
	}

	m.handle(stacks, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 422, "stack_invalid", "the file is invalid", `{"location":"services.web.image","message":"is missing","line":4,"column":7}`)
	})
	u.check(3, []string{"stack", "apply", "-f", file, "--stack", "bad"}, file+":4:7: services.web.image: is missing\n", "labctl: stack_invalid: the file is invalid\n")
}

// A create whose answer is lost isn't sent again, and says how to check.
func TestLostCreate(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.handle("POST /projects", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	u.check(3, []string{"project", "create", "x"}, "unknown whether", "Check with: labctl project list")
	if n := len(m.callsTo("POST /projects")); n != 1 {
		t.Errorf("the create was sent %d times", n)
	}
}

// exec relays the streams, and exits with the command's exit code. A session
// that ends otherwise is 3.
func TestExec(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const serviceID = "abcdefghijklmnopqrstuvwxy"
	m.json("GET /projects/"+projectID+"/services", `{"items":[{"id":"`+serviceID+`","name":"hello_web"}],"next_cursor":null}`)
	var opened, input string
	end := `{"type":"end","reason":"exited","exit_code":7}`
	m.handle("GET /projects/"+projectID+"/services/"+serviceID+"/session", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"mylab.session.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		_, b, _ := conn.Read(ctx)
		opened, input = string(b), ""
		for {
			typ, b, err := conn.Read(ctx)
			if err != nil || typ == websocket.MessageText {
				break
			}
			input += string(b[1:])
		}
		_ = conn.Write(ctx, websocket.MessageBinary, []byte("\x01out\n"))
		_ = conn.Write(ctx, websocket.MessageBinary, []byte("\x02err\n"))
		_ = conn.Write(ctx, websocket.MessageText, []byte(end))
		_, _, _ = conn.Read(ctx)
	})
	u.env.Stdin = strings.NewReader("typed")
	u.check(7, []string{"exec", "hello_web", "--", "sh", "-c", "exit 7"})
	if opened != `{"command":["sh","-c","exit 7"],"tty":false,"type":"open"}` || input != "typed" || u.out.String() != "out\n" || u.err.String() != "err\n" {
		t.Errorf("the session opened with %s, got %q, and printed %q and %q", opened, input, u.out.String(), u.err.String())
	}
	u.env.Stdin, u.env.Terminal = strings.NewReader(""), terminal{}
	end = `{"type":"end","reason":"exited","exit_code":0}`
	u.check(0, []string{"exec", "hello_web"})
	if opened != `{"cols":100,"rows":30,"tty":true,"type":"open"}` {
		t.Errorf("with a terminal, the session opened with %s", opened)
	}
	end = `{"type":"end","reason":"idle_timeout","exit_code":null}`
	u.check(3, []string{"exec", "hello_web"}, "the session ended: idle_timeout")
}

// logs prints each stream where it belongs, and no line twice when the stream
// resumes.
func TestLogs(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const serviceID = "abcdefghijklmnopqrstuvwxy"
	m.json("GET /projects/"+projectID+"/services", `{"items":[{"id":"`+serviceID+`","name":"hello_web"}],"next_cursor":null}`)
	const op = "GET /projects/" + projectID + "/services/" + serviceID + "/logs"
	line := func(ts, stream, text string, partial bool) string {
		return fmt.Sprintf(`{"ts":%q,"stream":%q,"task_id":"t1","text":%q,"partial":%t}`, ts, stream, text, partial)
	}
	n := 0
	m.handle(op, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			_, _ = io.WriteString(w, "id: T2\nevent: lines\ndata: {\"lines\":["+line("T1", "stdout", "one", false)+","+line("T2", "stdout", "two", false)+","+line("T2", "stdout", "two", false)+"]}\n\n")
			return // dropped
		}
		if r.Header.Get("Last-Event-ID") != "T2" {
			t.Errorf("the stream resumed from %q", r.Header.Get("Last-Event-ID"))
		}
		_, _ = io.WriteString(w, "id: T3\nevent: lines\ndata: {\"lines\":["+line("T2", "stdout", "two", false)+","+line("T2", "stdout", "two", false)+","+
			line("T2", "stdout", "two", false)+","+line("T3", "stdout", "lo", true)+","+line("T3", "stdout", "ng", false)+","+line("T3", "stderr", "oops", false)+
			"]}\n\nevent: end\ndata: {\"reason\":\"completed\",\"error\":null}\n\n")
	})
	u.check(0, []string{"logs", "hello_web", "--follow", "--tail", "5"})
	if u.out.String() != "one\ntwo\ntwo\ntwo\nlong\n" || u.err.String() != "oops\n" {
		t.Errorf("stdout is %q, and stderr %q", u.out.String(), u.err.String())
	}
	if q := m.callsTo(op)[0].query; q != "follow=true&tail=5" {
		t.Errorf("the query is %q", q)
	}
}

// logs prints a part of the logs that the stream doesn't have as a warning
// on stderr, in every format, and ends (LOG-03).
func TestLogsWarning(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const serviceID = "abcdefghijklmnopqrstuvwxy"
	m.json("GET /projects/"+projectID+"/services", `{"items":[{"id":"`+serviceID+`","name":"hello_web"}],"next_cursor":null}`)
	m.handle("GET /projects/"+projectID+"/services/"+serviceID+"/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "id: T1\nevent: lines\ndata: {\"lines\":[{\"ts\":\"T1\",\"stream\":\"stdout\",\"task_id\":\"t1\","+
			"\"text\":\"one\",\"partial\":false}]}\n\nevent: warning\ndata: {\"node_id\":\"n2\",\"node_hostname\":\"vm-2\","+
			"\"task_ids\":[\"t2\"],\"reason\":\"timed_out\",\"message\":\"Docker didn't send the logs of node vm-2 (n2)\","+
			"\"recovered\":false}\n\nevent: end\ndata: {\"reason\":\"completed\",\"error\":null}\n\n")
	})
	u.check(0, []string{"logs", "hello_web", "--tail", "5"})
	if u.out.String() != "one\n" || u.err.String() != "warning: Docker didn't send the logs of node vm-2 (n2)\n" {
		t.Errorf("stdout is %q, and stderr %q", u.out.String(), u.err.String())
	}
	u.out.Reset()
	u.err.Reset()
	u.check(0, []string{"logs", "hello_web", "-o", "json"})
	if strings.Contains(u.out.String(), "warning") || !strings.HasPrefix(u.err.String(), "warning: ") {
		t.Errorf("with -o json, stdout is %q, and stderr %q", u.out.String(), u.err.String())
	}
}

// labctl warns of a master of another minor version, newer or older, and
// supports those of its own.
func TestVersionWarning(t *testing.T) {
	for master, want := range map[string]string{
		"1.2.0": "", "1.2.9-dev.4": "", "0.0.0-dev": "", "1.3.0": "newer", "2.0.0": "newer", "1.1.9": "older", "0.9.0": "older",
	} {
		m := newFakeMaster(t)
		m.version = master
		u := loggedIn(t, m)
		u.check(0, []string{"project", "list"}, want)
		if got := strings.Contains(u.err.String(), "warning"); got != (want != "") {
			t.Errorf("with the master %s, labctl 1.2.3 prints %q", master, u.err.String())
		}
	}

	// With the command that installs the master's own, when it serves one.
	m := newFakeMaster(t)
	m.version, m.cliVersion = "1.3.0", "1.3.0"
	u := loggedIn(t, m)
	u.check(0, []string{"project", "list"}, "Install the master's own labctl, 1.3.0, with:\n  "+cliinstall.Command(m.srv.URL, runtime.GOOS, runtime.GOARCH)+"\n")
	m.version = "1.2.0"
	if u.check(0, []string{"project", "list"}); u.err.Len() != 0 {
		t.Errorf("with a supported master, labctl prints %q", u.err.String())
	}
}

// Flags may come before and after the command and its arguments.
func TestFlagOrder(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json("GET /projects/"+projectID+"/stacks/"+stackID, `{"id":"x"}`)
	for _, args := range [][]string{
		{"--project", "genomics", "-o", "json", "stack", "get", "hello"},
		{"stack", "--project", "genomics", "get", "-o", "json", "hello"},
		{"stack", "get", "hello", "--project=genomics", "--output=json"},
	} {
		u.check(0, args, `{"id":"x"}`)
	}
	u.check(3, []string{"stack", "get", "hello", "extra"}, `unexpected argument "extra"`)
	u.check(3, []string{"stack", "get"}, "missing argument")
	u.check(0, []string{"stack", "get", "-h"}, "Usage: labctl stack get <stack>")
}

// The usage of variable and platform-variable says that a changed value
// reaches a stack at its next deploy, and names the docs' page that says
// how to find those stacks, which the served docs have (DOC-02).
func TestVariableUsageNamesStacksDocs(t *testing.T) {
	u := loggedIn(t, newFakeMaster(t))
	for _, group := range []string{"variable", "platform-variable"} {
		u.check(0, []string{group, "-h"}, "A changed value reaches a stack only when the stack is deployed again",
			"labctl docs deployments/stacks")
	}
	if _, err := fs.Stat(docssite.FS, "deployments/stacks.md"); err != nil {
		t.Errorf("the served docs have no deployments/stacks.md: %v", err)
	}
}

// inventory prints the API's Markdown document as it is, and its JSON, or the
// same as YAML, with --output.
func TestInventory(t *testing.T) {
	m := newFakeMaster(t)
	const op = "GET /projects/" + projectID + "/inventory"
	m.handle(op, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") == "markdown" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = io.WriteString(w, "# Project inventory\n\n- Name: `Genomics`\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"project":{"name":"Genomics"}}`)
	})
	u := loggedIn(t, m)
	for _, tt := range []struct{ args, query, want string }{
		{"inventory", "format=markdown", "# Project inventory\n\n- Name: `Genomics`\n"},
		{"inventory -o json", "", `{"project":{"name":"Genomics"}}`},
		{"inventory -o yaml", "", "project:\n"},
	} {
		if code := u.run(strings.Fields(tt.args)...); code != 0 || !strings.HasPrefix(u.out.String(), tt.want) {
			t.Errorf("labctl %s = %d, %q, %q", tt.args, code, u.out.String(), u.err.String())
		}
		if calls := m.callsTo(op); calls[len(calls)-1].query != tt.query {
			t.Errorf("labctl %s asks for %q", tt.args, calls[len(calls)-1].query)
		}
	}
}

// labctl docs reads the docs without a session, and sends no token, from
// the master of --url, of MYLAB_URL or of the context.
func TestDocs(t *testing.T) {
	m := newFakeMaster(t)
	m.json("GET /docs/current/nav", `{"title":"myLab","sections":[{"title":"Guides","pages":[`+
		`{"path":"guides/playbooks","title":"Which kind of playbook","pages":[{"path":"guides/swarm-cluster","title":"Form a Swarm cluster","pages":[]}]}]},`+
		`{"title":"Command line","pages":[{"path":"cli/install","title":"Install labctl","pages":[]}]}]}`)
	m.json("GET /docs/versions", `{"items":[{"slug":"current","version":"1.2.0","current":true,"dev":false},`+
		`{"slug":"1.1","version":"1.1.4","current":false,"dev":false}],"next_cursor":null}`)
	m.json("GET /docs/current/search", `{"items":[{"path":"guides/swarm-cluster","title":"Form a Swarm cluster",`+
		`"heading":"Run it","heading_id":"run-it","snippet":"<mark>swarm</mark>"},`+
		`{"path":"index","title":"myLab","heading":"","heading_id":"","snippet":"x"}],"next_cursor":null}`)
	for _, v := range []string{"current", "1.1"} {
		m.handle("GET /docs/"+v+"/pages/guides/swarm-cluster", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("format") == "markdown" {
				w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
				_, _ = io.WriteString(w, "# Form a Swarm cluster\n\nRun \x1b[31mit\x1b[0m:\n\n\tlabctl run swarm-cluster --builtin\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"path":"guides/swarm-cluster","title":"Form a Swarm cluster"}`)
		})
	}

	// Without a URL or a context, it says how to give one.
	u := newUser(t)
	u.check(3, []string{"docs"}, "give the master's URL with --url, or set MYLAB_URL")

	// With MYLAB_URL: the pages, by section, each with its path.
	u.env.Getenv = func(k string) string {
		if k == "MYLAB_URL" {
			return m.srv.URL
		}
		return ""
	}
	u.check(0, []string{"docs"})
	want := "Guides\n  guides/playbooks        Which kind of playbook\n    guides/swarm-cluster  Form a Swarm cluster\n" +
		"\nCommand line\n  cli/install             Install labctl\n"
	if u.out.String() != want {
		t.Errorf("labctl docs prints\n%s\nwant\n%s", u.out.String(), want)
	}
	u.check(0, []string{"docs", "list", "-o", "json"}, `"title":"myLab"`)

	// A page, by its path, its file or its link, as the terminal may get it.
	u.check(0, []string{"docs", "guides/swarm-cluster.md"})
	if want := "# Form a Swarm cluster\n\nRun \uFFFD[31mit\uFFFD[0m:\n\n\tlabctl run swarm-cluster --builtin\n"; u.out.String() != want {
		t.Errorf("labctl docs <page> prints %q, want %q", u.out.String(), want)
	}
	if calls := m.callsTo("GET /docs/current/pages/guides/swarm-cluster"); calls[len(calls)-1].query != "format=markdown" {
		t.Errorf("labctl docs <page> asks for %q", calls[len(calls)-1].query)
	}
	u.check(0, []string{"docs", m.srv.URL + "/docs/1.1/guides/swarm-cluster#run-it"}, "# Form a Swarm cluster")
	if len(m.callsTo("GET /docs/1.1/pages/guides/swarm-cluster")) != 1 {
		t.Error("labctl docs <link> doesn't read the link's version")
	}
	u.check(0, []string{"docs", "/docs/1.1/guides/swarm-cluster", "--version", "current", "-o", "json"}, `"path":"guides/swarm-cluster"`)

	// A search, and the versions.
	u.check(0, []string{"docs", "search", "swarm", "clu", "--limit", "5"},
		"PAGE", "guides/swarm-cluster#run-it  Form a Swarm cluster › Run it", "index")
	if calls := m.callsTo("GET /docs/current/search"); calls[len(calls)-1].query != "limit=5&q=swarm+clu" {
		t.Errorf("labctl docs search asks for %q", calls[len(calls)-1].query)
	}
	u.check(0, []string{"docs", "versions"}, "VERSION", "current  1.2.0", "1.1")

	// What the master refuses, and mistakes.
	u.check(3, []string{"docs", "nope"}, "not_found")
	u.check(3, []string{"docs", "a", "b"}, "give one page")
	u.check(3, []string{"docs", "search"}, "the words to find")
	u.check(3, []string{"docs", "--limit", "3"}, "--limit is for search")
	u.check(3, []string{"docs", "search", "x", "--limit", "51"}, "from 1 to 50")

	// With a context, which --url overrides: no token goes with the docs.
	l := loggedIn(t, m)
	l.check(0, []string{"docs", "guides/swarm-cluster"}, "# Form a Swarm cluster")
	l.check(0, []string{"docs", "versions", "--url", m.srv.URL}, "current")
	for _, c := range m.calls {
		if strings.HasPrefix(c.op, "GET /docs/") && c.auth != "" {
			t.Errorf("%s was sent with a token", c.op)
		}
	}
}

// In a Kubernetes project, logs and exec take pod/<pod> and a workload's
// <kind>/<name>, with --namespace and -c (K8S-08): a workload's lines start
// with their pods and containers, and a pod's download is the API's text.
func TestKubernetesLogsAndExec(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	base := "GET /projects/" + projectID + "/cluster/namespaces/shop"
	line := func(pod, container, text string) string {
		return fmt.Sprintf(`{"ts":"T1","stream":"combined","task_id":"","node_id":"","pod":%q,"container":%q,"text":%q,"partial":false}`,
			pod, container, text)
	}
	m.handle(base+"/workloads/deployment/ticker/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "id: T1\nevent: lines\ndata: {\"lines\":["+line("ticker-a", "tick", "1")+","+line("ticker-b", "tick", "2")+
			"]}\n\nevent: end\ndata: {\"reason\":\"completed\",\"error\":null}\n\n")
	})
	u.check(0, []string{"logs", "deployment/ticker", "--namespace", "shop", "--since", "1m"})
	if u.out.String() != "ticker-a/tick 1\nticker-b/tick 2\n" {
		t.Errorf("a workload's logs printed %q", u.out.String())
	}
	if q := m.callsTo(base + "/workloads/deployment/ticker/logs")[0].query; q != "follow=false&since=1m&tail=200" {
		t.Errorf("a workload's query is %q", q)
	}

	u.out.Reset()
	m.handle(base+"/pods/ticker-a/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "id: T1\nevent: lines\ndata: {\"lines\":["+line("ticker-a", "tick", "1")+
			"]}\n\nevent: end\ndata: {\"reason\":\"completed\",\"error\":null}\n\n")
	})
	u.check(0, []string{"logs", "pod/ticker-a", "--namespace", "shop", "-c", "tick", "--previous"})
	if u.out.String() != "1\n" {
		t.Errorf("a pod's logs printed %q", u.out.String())
	}
	if q := m.callsTo(base + "/pods/ticker-a/logs")[0].query; q != "container=tick&follow=false&previous=true&tail=200" {
		t.Errorf("a pod's query is %q", q)
	}

	u.out.Reset()
	m.handle(base+"/pods/ticker-a/logs/download", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ticker-a/tick 1\n")
	})
	u.check(0, []string{"logs", "pod/ticker-a", "--namespace", "shop", "--download"})
	if u.out.String() != "ticker-a/tick 1\n" {
		t.Errorf("a pod's download printed %q", u.out.String())
	}

	u.check(3, []string{"logs", "pod/ticker-a"}, "pod/ticker-a needs --namespace")
	u.check(3, []string{"logs", "deployment/ticker", "--namespace", "shop", "--previous"}, "--previous is a pod's")
	u.check(3, []string{"logs", "service/ticker", "--namespace", "shop"}, "neither a service nor <kind>/<name>")
	u.check(3, []string{"exec", "job/ticker", "--namespace", "shop"}, "labctl exec runs in a pod")
	u.check(3, []string{"exec", "deployment/ticker"}, "deployment/ticker needs --namespace")
	u.check(3, []string{"exec", "deployment/ticker", "--namespace", "shop", "--task", "x"}, "has no --task, --user or --workdir")
	u.check(3, []string{"exec", "pod/ticker-a", "--namespace", "shop", "--user", "root"}, "has no --task, --user or --workdir")

	var opened string
	m.handle(base+"/pods/ticker-a/session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("container") != "tick" {
			t.Errorf("the session's query is %q", r.URL.RawQuery)
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"mylab.session.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, b, _ := conn.Read(r.Context())
		opened = string(b)
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"end","reason":"exited","exit_code":7}`))
		_, _, _ = conn.Read(r.Context())
	})
	u.env.Stdin = strings.NewReader("")
	u.check(7, []string{"exec", "pod/ticker-a", "--namespace", "shop", "-c", "tick", "--", "sh", "-c", "exit 7"})
	if opened != `{"command":["sh","-c","exit 7"],"tty":false,"type":"open"}` {
		t.Errorf("the pod's session opened with %s", opened)
	}
}

// exec deployment/<name> runs in the workload's first ready pod by name, as
// pod/<pod> does, never one that's being deleted, and names it on stderr
// alone, with a TTY too (#30).
func TestExecWorkload(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	base := "GET /projects/" + projectID + "/cluster/namespaces/shop"
	pod := func(name, phase string, ready int) string {
		return fmt.Sprintf(`{"name":%q,"phase":%q,"ready":%d,"containers":2}`, name, phase, ready)
	}
	tree := func(truncated bool, pods ...string) {
		m.json(base, fmt.Sprintf(`{"namespace":"shop","truncated":%t,"workloads":[
			{"kind":"StatefulSet","name":"web","pods":[%s]},{"kind":"Deployment","name":"web","pods":[%s]}]}`,
			truncated, pod("web-0", "Running", 2), strings.Join(pods, ",")))
	}
	object := func(name, metadata, ready string) {
		b, err := json.Marshal(map[string]string{"yaml": "metadata:\n  name: " + name + "\n" + metadata +
			"status:\n  conditions:\n  - status: \"True\"\n    type: Initialized\n  - status: \"" + ready + "\"\n    type: Ready\n"})
		if err != nil {
			t.Fatal(err)
		}
		m.json(base+"/objects/Pod/"+name, string(b))
	}
	var query string
	session := func(name string) {
		m.handle(base+"/pods/"+name+"/session", func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.RawQuery
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"mylab.session.v1"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, _ = conn.Read(r.Context())
			_ = conn.Write(r.Context(), websocket.MessageBinary, []byte("\x01out\n"))
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"end","reason":"exited","exit_code":7}`))
			_, _, _ = conn.Read(r.Context())
		})
	}
	// Out of order, and before web-e by name: one that isn't ready, one
	// that's being deleted, one whose readiness gate fails, and one that went
	// away since.
	tree(false, pod("web-f", "Running", 2), pod("web-e", "Running", 2), pod("web-d", "Running", 2),
		pod("web-c", "Running", 2), pod("web-b", "Running", 2), pod("web-a", "Running", 1))
	object("web-b", "  deletionTimestamp: \"2026-12-31T10:00:00Z\"\n", "True")
	object("web-c", "", "False")
	object("web-e", "", "True")
	object("web-f", "", "True")
	object("web-0", "", "True")
	session("web-e")
	session("web-0")
	args := []string{"exec", "deployment/web", "--namespace", "shop", "-c", "app", "-o", "json", "--", "true"}
	u.env.Stdin = strings.NewReader("")
	u.check(7, args)
	if u.out.String() != "out\n" || u.err.String() != "Running in pod/web-e, of deployment/web.\n" || query != "container=app" {
		t.Errorf("exec deployment/web printed %q and %q, with the query %q", u.out.String(), u.err.String(), query)
	}
	u.env.Stdin, u.env.Terminal = strings.NewReader(""), terminal{}
	u.check(7, []string{"exec", "statefulset/web", "--namespace", "shop"})
	if u.out.String() != "out\n" || u.err.String() != "Running in pod/web-0, of statefulset/web.\n" {
		t.Errorf("with a terminal, exec statefulset/web printed %q and %q", u.out.String(), u.err.String())
	}
	u.env.Terminal = nil

	// The pod goes away between the look-up and the session: no other is
	// tried.
	m.handle(base+"/pods/web-e/session", func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, "not_found", "there's no pod shop/web-e", "")
	})
	u.check(3, args, "pod/web-e, of deployment/web, went away before the session opened, so nothing ran: run the command again: not_found")
	if n := len(m.callsTo(base + "/pods/web-f/session")); n != 0 {
		t.Errorf("labctl tried another pod %d times", n)
	}

	// No such workload, none of its kind, and no ready pod.
	u.check(3, []string{"exec", "deployment/nope", "--namespace", "shop"}, `there's no deployment "nope" in the namespace shop`)
	u.check(3, []string{"exec", "daemonset/web", "--namespace", "shop"}, `there's no daemonset "web" in the namespace shop`)
	tree(false, pod("web-a", "Running", 1), pod("web-b", "Running", 2))
	u.check(3, args, "deployment/web has no ready pod: labctl cluster tree --namespace shop lists its pods")
	tree(true)
	u.check(3, args, "deployment/web has no ready pod in the part of the namespace")

	// Without monitoring.read, pod/<pod> is the way.
	m.handle(base, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusForbidden, "permission_denied", "you need monitoring.read", "")
	})
	u.check(3, args, "finding a pod of deployment/web takes monitoring.read, which pod/<pod> doesn't: permission_denied")
}

// webhook revoke prints that it's done to stdout, of a service's webhook
// or a workload's (K8S-09).
func TestWebhookRevoke(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.handle("DELETE /projects/"+projectID+"/services/hello_web/webhook/token", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	m.handle("DELETE /projects/"+projectID+"/cluster/namespaces/shop/workloads/deployment/web/webhook/token",
		func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, args := range [][]string{{"webhook", "revoke", "hello_web"}, {"webhook", "revoke", "deployment/web", "--namespace", "shop"}} {
		u.check(0, args)
		if u.out.String() != "Webhook revoked.\n" {
			t.Errorf("labctl %v printed %q", args, u.out.String())
		}
	}
	u.check(3, []string{"webhook", "revoke", "pod/web", "--namespace", "shop"}, "a webhook refreshes a deployment, statefulset or daemonset")
	u.check(3, []string{"webhook", "revoke", "deployment/web"}, "deployment/web needs --namespace")
}

// audit list reads the project's log, and with --platform the platform's,
// with the same filters and no project (RBAC-07).
func TestAuditListPlatform(t *testing.T) {
	m := newFakeMaster(t)
	const event = `{"items":[{"occurred_at":"2026-12-13T20:00:00Z","actor":{"type":"user","email":"admin@lab.test"},"action":"project.deleted","outcome":"success","target":{"type":"project","id":"p1"}}],"next_cursor":null}`
	const platform, project = "GET /audit-events", "GET /projects/" + projectID + "/audit-events"
	m.json(platform, event)
	m.json(project, event)
	u := loggedIn(t, m)
	u.check(0, []string{"audit", "list", "--platform", "--action", "project.delete"}, "project.deleted")
	if calls := m.callsTo(platform); len(calls) != 1 || calls[0].query != "action=project.delete&limit=200" {
		t.Errorf("audit list --platform asks for %+v", calls)
	}
	u.check(0, []string{"audit", "list", "--action", "project.delete"}, "project.deleted")
	if calls := m.callsTo(project); len(calls) != 1 || calls[0].query != "action=project.delete&limit=200" {
		t.Errorf("audit list asks for %+v", calls)
	}
}

// alert list reads the context's project's alerts, and with --platform
// every project's; alert watch prints each change as a line, or as JSON
// (ALR-01).
func TestAlerts(t *testing.T) {
	m := newFakeMaster(t)
	const alert = `{"id":"a1","rule":"service_down","severity":"critical","project_id":"` + projectID + `","target":{"type":"service","id":"s1","name":"shop_web"},"state":"firing","summary":"Service shop_web: 0 of 1 tasks run","value":0,"started_at":"2026-12-15T09:00:00Z","fired_at":"2026-12-15T09:03:00Z","resolved_at":null}`
	m.json("GET /alerts", `{"items":[`+alert+`],"next_cursor":null}`)
	u := loggedIn(t, m)
	u.check(0, []string{"alert", "list", "--state", "firing", "--rule", "service_down"}, "Service shop_web: 0 of 1 tasks run")
	u.check(0, []string{"alert", "list", "--platform", "--severity", "critical"}, "shop_web")
	calls := m.callsTo("GET /alerts")
	if len(calls) != 2 || calls[0].query != "limit=200&project_id="+projectID+"&rule=service_down&state=firing" ||
		calls[1].query != "limit=200&scope=platform&severity=critical" {
		t.Errorf("alert list asks for %+v", calls)
	}

	m.handle("GET /alerts/stream", stream("id: e-1\nevent: alert\ndata: {\"change\":\"firing\",\"alert\":"+alert+"}\n\n"+
		"event: closed\ndata: {\"reason\":\"session_ended\"}\n\n", nil))
	u.check(3, []string{"alert", "watch"}, "firing critical service_down service:shop_web Service shop_web: 0 of 1 tasks run")
	u.check(3, []string{"alert", "watch", "--output", "json"}, `"change":"firing"`)
	if calls := m.callsTo("GET /alerts/stream"); len(calls) != 2 || calls[0].query != "project_id="+projectID {
		t.Errorf("alert watch asks for %+v", calls)
	}
}

// alert silence create builds its matchers and expiry from its flags, a
// server of --target by its name in the project; update changes the expiry;
// alert list passes --silenced on (ALR-02).
func TestAlertSilences(t *testing.T) {
	const serverID = "01a25eb5-0000-7000-8000-0000000000aa"
	m := newFakeMaster(t)
	const sil = `{"id":"s1","rule":"cpu","project_id":null,"target_type":"server","target_id":"` + serverID + `","severity":null,"expires_at":null,"until_alert_id":null,"comment":"Forgejo Actions","created_at":"2026-12-15T09:00:00Z","updated_at":"2026-12-15T09:00:00Z"}`
	m.json("GET /projects/"+projectID+"/servers", `{"items":[{"id":"`+serverID+`","name":"vm-1"}],"next_cursor":null}`)
	m.json("POST /me/alert-silences", sil)
	m.json("PATCH /me/alert-silences/s1", sil)
	m.json("GET /alerts", `{"items":[],"next_cursor":null}`)
	u := loggedIn(t, m)
	u.check(0, []string{"alert", "silence", "create", "--rule", "cpu", "--target", "server:vm-1", "--comment", "Forgejo Actions"}, "Forgejo Actions")
	calls := m.callsTo("POST /me/alert-silences")
	if len(calls) != 1 || calls[0].body != `{"comment":"Forgejo Actions","rule":"cpu","target_id":"`+serverID+`","target_type":"server"}` {
		t.Errorf("alert silence create sent %+v", calls)
	}
	u.check(0, []string{"alert", "silence", "create", "--alert", "a1", "--for", "1m"}, "Forgejo Actions")
	if calls := m.callsTo("POST /me/alert-silences"); len(calls) != 2 || !strings.Contains(calls[1].body, `"alert_id":"a1"`) ||
		!strings.Contains(calls[1].body, `"expires_at":"`) {
		t.Errorf("alert silence create --alert --for sent %+v", calls)
	}
	u.check(3, []string{"alert", "silence", "create", "--target", "vm-1"}, "--target must be type:name")
	u.check(0, []string{"alert", "silence", "update", "s1", "--always"}, "Forgejo Actions")
	if calls := m.callsTo("PATCH /me/alert-silences/s1"); len(calls) != 1 || calls[0].body != `{"always":true}` {
		t.Errorf("alert silence update --always sent %+v", calls)
	}
	u.check(3, []string{"alert", "silence", "update", "s1"}, "nothing to change")
	u.check(0, []string{"alert", "list", "--silenced", "hide"})
	if calls := m.callsTo("GET /alerts"); len(calls) != 1 || !strings.Contains(calls[0].query, "silenced=hide") {
		t.Errorf("alert list --silenced asks for %+v", calls)
	}
}

// alert threshold set sends the rule, the level and the duration, a server
// of --target by its name in the project, with the project; without --for,
// the rule's own duration (ALR-05).
func TestAlertThresholds(t *testing.T) {
	const serverID = "01a25eb5-0000-7000-8000-0000000000aa"
	m := newFakeMaster(t)
	const th = `{"id":"t1","rule":"cpu","above":100,"for_seconds":1800,"project_id":"` + projectID + `","target_type":"server",` +
		`"target_id":"` + serverID + `","created_at":"2026-12-17T09:00:00Z","updated_at":"2026-12-17T09:00:00Z"}`
	m.json("GET /projects/"+projectID+"/servers", `{"items":[{"id":"`+serverID+`","name":"runner-1"}],"next_cursor":null}`)
	m.json("POST /me/alert-thresholds", th)
	m.json("GET /me/alert-thresholds", `{"items":[`+th+`],"next_cursor":null}`)
	m.handle("DELETE /me/alert-thresholds/t1", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	u := loggedIn(t, m)
	u.check(0, []string{"alert", "threshold", "set", "cpu", "--above", "100", "--for", "30m", "--target", "server:runner-1"},
		"Above", "100", "1800")
	calls := m.callsTo("POST /me/alert-thresholds")
	if len(calls) != 1 || calls[0].body != `{"above":100,"for_seconds":1800,"project_id":"`+projectID+`","rule":"cpu",`+
		`"target_id":"`+serverID+`","target_type":"server"}` {
		t.Errorf("alert threshold set sent %+v", calls)
	}
	u.check(0, []string{"alert", "threshold", "set", "memory", "--above", "97.5", "--of-project", "genomics"})
	if calls := m.callsTo("POST /me/alert-thresholds"); len(calls) != 2 ||
		calls[1].body != `{"above":97.5,"project_id":"`+projectID+`","rule":"memory"}` {
		t.Errorf("alert threshold set --of-project sent %+v", calls)
	}
	u.check(3, []string{"alert", "threshold", "set", "cpu"}, "give --above")
	u.check(3, []string{"alert", "threshold", "set", "cpu", "--above", "95", "--target", "service:shop_web"}, "a server or a worker")
	u.check(0, []string{"alert", "threshold", "list"}, "cpu", "100", serverID)
	u.check(0, []string{"alert", "threshold", "delete", "t1"}, "Threshold deleted.")
	// alert get says whether the threshold hides the alert.
	const alert = `{"id":"a1","rule":"cpu","severity":"warning","project_id":"` + projectID + `","target":{"type":"server",` +
		`"id":"` + serverID + `","name":"runner-1"},"state":"firing","summary":"CPU on runner-1 at 97%","value":97,` +
		`"started_at":"2026-12-15T09:00:00Z","fired_at":"2026-12-15T09:15:00Z","resolved_at":null,"silenced":false,` +
		`"history":[],"silences":[],"threshold":` + th + `,"hidden":true}`
	m.json("GET /alerts/a1", alert)
	u.check(0, []string{"alert", "get", "a1"}, "Hidden by your threshold, above 100% for 1800s")
}

// alert notify create sends the channel, the URL from stdin and never from a
// flag, the minimum severity and the changes; test prints how it went
// (ALR-03).
func TestAlertNotifications(t *testing.T) {
	m := newFakeMaster(t)
	const rule = `{"id":"n1","channel":"webhook","webhook_host":"receiver","rule":null,"project_id":null,"target_type":null,"target_id":null,"min_severity":"critical","on":["fired"],"last_sent_at":null,"last_error":null,"last_error_at":null,"created_at":"2026-12-15T09:00:00Z"}`
	m.json("POST /me/alert-notifications", rule)
	m.json("POST /me/alert-notifications/n1/test", `{"status":"failed","error":"HTTP 404"}`)
	u := loggedIn(t, m)
	u.env.Stdin = strings.NewReader("http://receiver/hook?token=t0k3n\n")
	u.check(0, []string{"alert", "notify", "create", "--webhook-file", "-", "--severity", "critical", "--on", "fired"}, "receiver")
	calls := m.callsTo("POST /me/alert-notifications")
	if len(calls) != 1 || calls[0].body != `{"channel":"webhook","min_severity":"critical","on":["fired"],"webhook_url":"http://receiver/hook?token=t0k3n"}` {
		t.Errorf("alert notify create --webhook-file sent %+v", calls)
	}
	u.check(0, []string{"alert", "notify", "create", "--email", "--on", "fired,resolved"}, "receiver")
	if calls := m.callsTo("POST /me/alert-notifications"); len(calls) != 2 || calls[1].body != `{"channel":"email","on":["fired","resolved"]}` {
		t.Errorf("alert notify create --email sent %+v", calls)
	}
	u.check(3, []string{"alert", "notify", "create"}, "give --email or --webhook-file")
	u.check(3, []string{"alert", "notify", "create", "--email", "--on", "fired,later"}, "--on must be")
	u.check(3, []string{"alert", "notify", "create", "--webhook", "http://receiver/hook"}, "")
	u.check(0, []string{"alert", "notify", "test", "n1"}, "HTTP 404")
}

// alert check create sends a URL check's or a command check's fields, the
// command's servers by their names, and the durations in seconds (ALR-04).
func TestAlertChecks(t *testing.T) {
	const serverID = "01a25eb5-0000-7000-8000-0000000000aa"
	m := newFakeMaster(t)
	const check = `{"id":"c1","project_id":"` + projectID + `","name":"seaweedfs","description":"","kind":"url","method":"GET","url":"http://10.0.0.5:9333/cluster/status","expected_status":200,"command":null,"server_ids":null,"all":null,"no_root":null,"timeout_seconds":10,"interval_seconds":120,"for_seconds":60,"severity":"critical","next_run_at":"2026-12-15T09:00:00Z","last_run_at":null,"last_ok":null,"last_summary":null,"created_by":"u1","created_at":"2026-12-15T09:00:00Z"}`
	m.json("GET /projects/"+projectID+"/servers", `{"items":[{"id":"`+serverID+`","name":"vm-1"}],"next_cursor":null}`)
	m.json("POST /projects/"+projectID+"/alert-checks", check)
	u := loggedIn(t, m)
	u.check(0, []string{"alert", "check", "create", "seaweedfs", "--url", "http://10.0.0.5:9333/cluster/status",
		"--interval", "2m", "--for", "1m", "--severity", "critical"}, "seaweedfs")
	calls := m.callsTo("POST /projects/" + projectID + "/alert-checks")
	if len(calls) != 1 || calls[0].body != `{"for_seconds":60,"interval_seconds":120,"kind":"url","name":"seaweedfs","severity":"critical","url":"http://10.0.0.5:9333/cluster/status"}` {
		t.Errorf("alert check create --url sent %+v", calls)
	}
	u.check(0, []string{"alert", "check", "create", "ok-file", "--server", "vm-1", "--no-root", "--", "test", "-f", "/tmp/ok"}, "seaweedfs")
	if calls := m.callsTo("POST /projects/" + projectID + "/alert-checks"); len(calls) != 2 ||
		calls[1].body != `{"command":"test -f /tmp/ok","kind":"command","name":"ok-file","no_root":true,"server_ids":["`+serverID+`"]}` {
		t.Errorf("alert check create -- sent %+v", calls)
	}
	u.check(3, []string{"alert", "check", "create", "x"}, "give --url, or a command after --")
	u.check(3, []string{"alert", "check", "create", "x", "--", "true"}, "give the servers")
	u.check(3, []string{"alert", "check", "create", "x", "--url", "http://x/", "--all"}, "a command check's")
	u.check(3, []string{"alert", "check", "create", "x", "--url", "http://x/", "--interval", "1.5s"}, "whole seconds")
}

// note create resolves --ref's names to IDs, and sends the labels, the links
// and the description from a file; --platform uses the platform's
// operations; get prints each reference as type:name (NOTE-01).
func TestNotes(t *testing.T) {
	const (
		serverID   = "01a25eb5-0000-7000-8000-0000000000aa"
		variableID = "01a25eb5-0000-7000-8000-0000000000bb"
		noteID     = "01a25eb5-0000-7000-8000-0000000000cc"
	)
	m := newFakeMaster(t)
	const note = `{"id":"` + noteID + `","scope":"project","project_id":"` + projectID + `","title":"Rotate the backup key",` +
		`"description":"1. Rotate it.","labels":["secret-rotation"],"refs":[` +
		`{"type":"variable","id":"` + variableID + `","name":"BACKUP_S3_KEY","project_id":null,"deleted":false,"hidden":false},` +
		`{"type":"server","id":"` + serverID + `","name":null,"project_id":null,"deleted":true,"hidden":false},` +
		`{"type":"registry","id":"r1","name":null,"project_id":null,"deleted":false,"hidden":true}],` +
		`"links":[{"url":"https://storage.example.com","title":"Storage"}],"state":"open","done_at":null,"done_by":null,` +
		`"done_comment":null,"archived_at":null,"archived_by":null,"created_at":"2026-12-16T09:00:00Z","created_by":"u1",` +
		`"updated_at":"2026-12-16T09:00:00Z","updated_by":"u1"}`
	m.json("GET /projects/"+projectID+"/servers", `{"items":[{"id":"`+serverID+`","name":"vm-1"}],"next_cursor":null}`)
	m.json("GET /projects/"+projectID+"/variables", `{"items":[{"id":"`+variableID+`","name":"BACKUP_S3_KEY"}],"next_cursor":null}`)
	m.json("POST /projects/"+projectID+"/notes", note)
	m.json("POST /platform-notes", note)
	m.json("GET /projects/"+projectID+"/notes", `{"items":[`+note+`],"next_cursor":null}`)
	m.json("GET /projects/"+projectID+"/notes/"+noteID, note)
	m.json("PATCH /projects/"+projectID+"/notes/"+noteID, note)
	m.json("POST /projects/"+projectID+"/notes/"+noteID+"/done", note)
	m.json("POST /platform-notes/"+noteID+"/archive", note)
	m.handle("DELETE /projects/"+projectID+"/notes/"+noteID, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	u := loggedIn(t, m)
	u.env.Stdin = strings.NewReader("1. Rotate it.")
	u.check(0, []string{"note", "create", "--title", "Rotate the backup key", "--ref", "variable:BACKUP_S3_KEY",
		"--ref", "server:vm-1", "--label", "secret-rotation", "--link", "https://storage.example.com The storage's settings",
		"--link", "/etc/backup/s3-key", "-f", "-"},
		"Rotate the backup key", "variable:BACKUP_S3_KEY", "server:"+serverID+" (deleted)", "registry (hidden)", "1. Rotate it.")
	want := `{"description":"1. Rotate it.","labels":["secret-rotation"],"links":[{"title":"The storage's settings",` +
		`"url":"https://storage.example.com"},{"title":"/etc/backup/s3-key"}],"refs":[{"id":"` + variableID + `","type":"variable"},` +
		`{"id":"` + serverID + `","type":"server"}],"title":"Rotate the backup key"}`
	if calls := m.callsTo("POST /projects/" + projectID + "/notes"); len(calls) != 1 || calls[0].body != want {
		t.Errorf("note create sent %+v, want %s", calls, want)
	}
	u.check(0, []string{"note", "create", "--platform", "--title", "x", "--ref", "deployment:" + deploymentID})
	if calls := m.callsTo("POST /platform-notes"); len(calls) != 1 ||
		calls[0].body != `{"refs":[{"id":"`+deploymentID+`","type":"deployment"}],"title":"x"}` {
		t.Errorf("note create --platform sent %+v", calls)
	}
	u.check(3, []string{"note", "create", "--title", "x", "--ref", "deployment:last"}, "takes the deployment's ID")
	u.check(3, []string{"note", "create", "--title", "x", "--ref", "cluster:k3s"}, "isn't one that notes reference")
	u.check(3, []string{"note", "create", "--ref", "server:vm-1"}, "--title is required")

	u.check(0, []string{"note", "list", "--ref", "variable:BACKUP_S3_KEY", "-q", "backup"}, "Rotate the backup key",
		"variable:BACKUP_S3_KEY")
	if calls := m.callsTo("GET /projects/" + projectID + "/notes"); len(calls) != 1 ||
		calls[0].query != "limit=200&q=backup&ref_id="+variableID+"&ref_type=variable" {
		t.Errorf("note list asks for %+v", calls)
	}
	u.check(0, []string{"note", "update", noteID, "--title", "Changed", "--no-links"})
	if calls := m.callsTo("PATCH /projects/" + projectID + "/notes/" + noteID); len(calls) != 1 ||
		calls[0].body != `{"links":[],"title":"Changed"}` {
		t.Errorf("note update sent %+v", calls)
	}
	u.check(3, []string{"note", "update", noteID, "--link", "x", "--no-links"}, "not both")
	u.check(3, []string{"note", "update", noteID}, "nothing to change")
	u.check(0, []string{"note", "done", noteID, "--comment", "Rotated"})
	if calls := m.callsTo("POST /projects/" + projectID + "/notes/" + noteID + "/done"); len(calls) != 1 ||
		calls[0].body != `{"comment":"Rotated"}` {
		t.Errorf("note done sent %+v", calls)
	}
	u.check(0, []string{"note", "archive", "--platform", noteID})
	u.check(0, []string{"note", "delete", noteID})
	if u.out.String() != "Note deleted.\n" {
		t.Errorf("note delete printed %q", u.out.String())
	}
}

// The board and note get print each reference by labctl's name of its type,
// as --ref takes it, and the board names each note's project, by its ID
// when the caller's projects don't have it, and - for a platform note
// (#198); -o json keeps the API's.
func TestNoteBoardNames(t *testing.T) {
	const (
		noteID  = "01a25eb5-0000-7000-8000-0000000000cc"
		otherID = "01a25eb5-0000-7000-8000-0000000000dd"
		gone    = "01a25eb5-0000-7000-8000-0000000000ee"
	)
	m := newFakeMaster(t)
	note := func(scope, project, title string) string {
		return `{"id":"` + noteID + `","scope":"` + scope + `","project_id":` + project + `,"title":"` + title + `",` +
			`"description":"","labels":[],"refs":[` +
			`{"type":"platform_variable","id":"v1","name":"BACKUP_S3_KEY","project_id":null,"deleted":false,"hidden":false},` +
			`{"type":"webhook_token","id":"w1","name":"hello_web","project_id":null,"deleted":false,"hidden":false},` +
			`{"type":"join_token","id":"` + otherID + `","name":null,"project_id":null,"deleted":true,"hidden":false},` +
			`{"type":"ssh_key","id":"k1","name":null,"project_id":null,"deleted":false,"hidden":true}],` +
			`"links":[],"state":"open","updated_at":"2026-12-16T09:00:00Z"}`
	}
	m.json("GET /notes", `{"items":[`+note("platform", "null", "Rotate the token")+`,`+
		note("project", `"`+projectID+`"`, "Rotate the key")+`,`+note("project", `"`+gone+`"`, "Elsewhere")+
		`],"next_cursor":null}`)
	m.json("GET /platform-notes/"+noteID, note("platform", "null", "Rotate the token"))
	u := loggedIn(t, m)
	refs := []string{"platform-variable:BACKUP_S3_KEY", "webhook:hello_web", "join-token:" + otherID + " (deleted)",
		"ssh-key (hidden)"}
	u.check(0, []string{"note", "board"}, refs...)
	lines := strings.Split(u.out.String(), "\n")
	for _, want := range []struct{ title, project string }{
		{"Rotate the token", "-"}, {"Rotate the key", "genomics"}, {"Elsewhere", gone},
	} {
		i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, want.title+" ") })
		if i < 0 || strings.Fields(strings.TrimPrefix(lines[i], want.title))[1] != want.project {
			t.Errorf("the board's row of %q doesn't name the project %s:\n%s", want.title, want.project, u.out.String())
		}
	}
	for _, apiType := range []string{"platform_variable", "webhook_token", "join_token", "ssh_key"} {
		if strings.Contains(u.out.String(), apiType) {
			t.Errorf("the board prints the API's type %s:\n%s", apiType, u.out.String())
		}
	}
	u.out.Reset()
	u.check(0, []string{"note", "get", "--platform", noteID}, refs...)
	u.out.Reset()
	u.check(0, []string{"note", "board", "-o", "json"}, `"type":"platform_variable"`, `"project_id":"`+projectID+`"`)
}

// note create and update send a note's date, alert, lead times and repeat,
// and update's --no-due, --no-alert and --no-repeat remove them; list sends
// --due-before and --sort; get prints the cycles (NOTE-02).
func TestNoteDates(t *testing.T) {
	const noteID = "01a25eb5-0000-7000-8000-0000000000cc"
	m := newFakeMaster(t)
	const note = `{"id":"` + noteID + `","scope":"project","project_id":"` + projectID + `","title":"Rotate","description":"",` +
		`"labels":[],"refs":[],"links":[],"state":"open","done_at":null,"done_by":null,"done_comment":null,` +
		`"archived_at":null,"archived_by":null,"due_at":"2028-12-09T17:59:00Z","alert":true,"lead":["30d","7d","1d"],` +
		`"repeat":"12mo","created_at":"2026-12-16T09:00:00Z","created_by":"u1","updated_at":"2026-12-16T09:00:00Z",` +
		`"updated_by":"u1","cycles":[{"due_at":"2027-12-09T17:59:00Z","done_at":"2026-12-16T10:00:00Z","done_by":"u1",` +
		`"comment":"Rotated in the storage"}]}`
	m.json("POST /projects/"+projectID+"/notes", note)
	m.json("PATCH /projects/"+projectID+"/notes/"+noteID, note)
	m.json("GET /projects/"+projectID+"/notes/"+noteID, note)
	m.json("GET /projects/"+projectID+"/notes", `{"items":[`+note+`],"next_cursor":null}`)
	u := loggedIn(t, m)
	u.check(0, []string{"note", "create", "--title", "Rotate", "--due", "2027-12-09T18:59:00+01:00", "--alert",
		"--lead", "30d, 7d,1d", "--repeat", "12mo"})
	want := `{"alert":true,"due_at":"2027-12-09T18:59:00+01:00","lead":["30d","7d","1d"],"repeat":"12mo","title":"Rotate"}`
	if calls := m.callsTo("POST /projects/" + projectID + "/notes"); len(calls) != 1 || calls[0].body != want {
		t.Errorf("note create sent %+v, want %s", calls, want)
	}
	u.check(0, []string{"note", "update", noteID, "--due", "2028-01-15", "--no-alert", "--no-repeat"})
	u.check(0, []string{"note", "update", noteID, "--no-due"})
	calls := m.callsTo("PATCH /projects/" + projectID + "/notes/" + noteID)
	if len(calls) != 2 || calls[0].body != `{"alert":false,"due_at":"2028-01-15T00:00:00Z","repeat":""}` ||
		calls[1].body != `{"due_at":""}` {
		t.Errorf("note update sent %+v", calls)
	}
	u.check(3, []string{"note", "update", noteID, "--due", "2028-01-15", "--no-due"}, "not both")
	u.check(3, []string{"note", "update", noteID, "--due", "next week"}, "--due must be an RFC 3339 time")
	u.check(0, []string{"note", "list", "--due-before", "2028-01-01", "--sort", "due"}, "Rotate", "2028-12-09 17:59:00Z")
	if calls := m.callsTo("GET /projects/" + projectID + "/notes"); len(calls) != 1 ||
		calls[0].query != "due_before=2028-01-01T00%3A00%3A00Z&limit=200&sort=due" {
		t.Errorf("note list asks for %+v", calls)
	}
	u.check(0, []string{"note", "get", noteID}, "Lead:", "30d, 7d, 1d", "Repeat:", "12mo", "Cycles:",
		"2026-12-16 10:00:00Z by u1, due 2027-12-09 17:59:00Z: Rotated in the storage")
}

// A resource's get prints the notes that reference it, a line each, with
// their dates; note timeline lists a note's events; note get prints its
// suggestions (NOTE-03).
func TestNoteLinks(t *testing.T) {
	const noteID = "01a25eb5-0000-7000-8000-0000000000cc"
	m := newFakeMaster(t)
	m.json("GET /projects/"+projectID+"/variables/BACKUP_S3_KEY", `{"id":"v1","name":"BACKUP_S3_KEY","description":"",`+
		`"secret":true,"version":2,"created_at":"2026-12-16T09:00:00Z","created_by":"u1","updated_at":"2026-12-16T09:00:00Z",`+
		`"updated_by":"u1","notes":[{"id":"n1","scope":"project","title":"Rotate the backup key","state":"open",`+
		`"due_at":"2027-12-09T17:59:00Z"},{"id":"n2","scope":"platform","title":"Where tokens live, and why","state":"done",`+
		`"due_at":null}]}`)
	m.json("GET /projects/"+projectID+"/notes/"+noteID+"/timeline", `{"items":[{"id":"e2",`+
		`"occurred_at":"2026-12-16T10:00:00Z","actor":{"type":"user","id":"u1","email":"ops@mylab.test"},`+
		`"action":"variable.updated","target":{"type":"variable","id":"v1","name":"BACKUP_S3_KEY"},"details":{}},`+
		`{"id":"e1","occurred_at":"2026-12-16T09:00:00Z","actor":{"type":"user","id":"u1","email":"ops@mylab.test"},`+
		`"action":"note.created","target":{"type":"note","id":"`+noteID+`","name":"Rotate the backup key"},"details":{}}],`+
		`"next_cursor":null}`)
	m.json("GET /platform-notes/"+noteID, `{"id":"`+noteID+`","scope":"platform","project_id":null,"title":"x",`+
		`"description":"","labels":[],"refs":[],"links":[],"state":"open","done_at":null,"done_by":null,"done_comment":null,`+
		`"archived_at":null,"archived_by":null,"created_at":"2026-12-16T09:00:00Z","created_by":"u1",`+
		`"updated_at":"2026-12-16T09:00:00Z","updated_by":"u1","suggest_done":true,"suggest_archive":true}`)
	u := loggedIn(t, m)
	u.check(0, []string{"variable", "get", "BACKUP_S3_KEY"}, "Notes:", "Rotate the backup key (due 2027-12-09)\n",
		"Where tokens live, and why (done, platform)\n")
	u.check(0, []string{"note", "timeline", noteID}, "variable.updated", "ops@mylab.test", "BACKUP_S3_KEY", "note.created")
	if calls := m.callsTo("GET /projects/" + projectID + "/notes/" + noteID + "/timeline"); len(calls) != 1 ||
		calls[0].query != "limit=200" {
		t.Errorf("note timeline asks for %+v", calls)
	}
	u.check(0, []string{"note", "get", "--platform", noteID}, "Mark done?", "labctl note done --platform "+noteID,
		"Archive?", "labctl note archive --platform "+noteID)
}
