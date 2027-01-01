package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
)

// logCapture is the standard error of a master that a test runs: it keeps
// the log, and wakes up the test that waits for a line.
type logCapture struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{} // closed at the next write
}

func newLogCapture() *logCapture {
	return &logCapture{wrote: make(chan struct{})}
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.wrote)
	c.wrote = make(chan struct{})
	return c.buf.Write(p)
}

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// lines returns the log's lines, decoded from JSON.
func (c *logCapture) lines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(c.String()) {
		var l map[string]any
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("the log line %q isn't JSON: %v", line, err)
		}
		lines = append(lines, l)
	}
	return lines
}

// waitFor waits up to a minute for a line with the message, and returns it
// as soon as it's logged. A master's start applies every migration to a new
// database, which took more than 10 seconds with the race detector on CI,
// while every package's tests started too.
func (c *logCapture) waitFor(t *testing.T, msg string) map[string]any {
	t.Helper()
	timeout := time.NewTimer(time.Minute)
	defer timeout.Stop()
	for {
		c.mu.Lock()
		wrote := c.wrote
		c.mu.Unlock()
		for _, l := range c.lines(t) {
			if l["msg"] == msg {
				return l
			}
		}
		select {
		case <-wrote:
		case <-timeout.C:
			t.Fatalf("the master logged no %q; its log:\n%s", msg, c)
		}
	}
}

// startMaster runs serve with the variables, and returns its log, the URL
// of its API, and a function that stops it and returns its exit code. The
// test's cleanup stops it too.
func startMaster(t *testing.T, vars map[string]string) (logs *logCapture, apiURL string, stop func() int) {
	t.Helper()
	logs = newLogCapture()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve"}, environment{stdout: io.Discard, stderr: logs, lookup: func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		}})
	}()
	var once sync.Once
	code := -1
	stop = func() int {
		once.Do(func() {
			cancel()
			code = <-done
		})
		return code
	}
	t.Cleanup(func() { stop() })
	addr, _ := logs.waitFor(t, "HTTP server listening")["addr"].(string)
	return logs, "http://" + addr + "/api/v1", stop
}

// call makes a request with the JSON of body, unless it's nil, and returns
// the response's status and body.
func call(t *testing.T, method, url string, body any) (int, string) {
	t.Helper()
	return callAs(t, "", method, url, body)
}

// callAs is call with the bearer token, unless it's "".
func callAs(t *testing.T, tok, method, url string, body any) (int, string) {
	t.Helper()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(got))
}

// devVars returns the variables of a master in development mode, with a
// data directory of its own, that listens on a free port of the loopback
// address.
func devVars(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its x bit.
		t.Fatal(err)
	}
	// The runs dir: one of the test's own, short enough for the runs' SSH
	// control sockets, unlike t.TempDir's (config.MaxRunsDirLen).
	runsDir, err := os.MkdirTemp("/tmp", "mylab-runs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runsDir) })
	if err := os.Chmod(runsDir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
		t.Fatal(err)
	}
	_, kek := newKEK(t)
	return map[string]string{
		"MYLAB_ENV":         "development",
		"MYLAB_PUBLIC_URL":  "http://127.0.0.1:8080",
		"MYLAB_LISTEN_ADDR": "127.0.0.1:0",
		"MYLAB_DATA_DIR":    dir,
		"MYLAB_RUNS_DIR":    runsDir,
		"MYLAB_KEK":         kek,
		"MYLAB_SMTP_HOST":   "127.0.0.1",
		"MYLAB_SMTP_TLS":    "none",
		"MYLAB_MAIL_FROM":   "noreply@mylab.test",
	}
}

// setupTokenLine is the message of the WARN line with the setup token.
var setupTokenLine = regexp.MustCompile(`^` + regexp.QuoteMeta(auth.SetupOpenMessage) + `setup token (mlb_[a-z2-7]{52})$`)

// A fresh master is claimed as its operator would claim it: with the setup
// token of the one WARN line that it logs. The log shows that token nowhere
// else, and never the password; after a restart, with setup closed, it shows
// no token at all.
func TestServeSetup(t *testing.T) {
	vars := devVars(t)
	logs, apiURL, stop := startMaster(t, vars)

	var tok string
	for _, l := range logs.lines(t) {
		if !strings.Contains(l["msg"].(string), "mlb_") {
			continue
		}
		m := setupTokenLine.FindStringSubmatch(l["msg"].(string))
		if tok != "" || l["level"] != "WARN" || m == nil || len(l) != 3 {
			t.Fatalf("the log line %v has a token; want one WARN line with a setup token in its message, and nothing else", l)
		}
		tok = m[1]
	}
	if tok == "" {
		t.Fatalf("the master logged no setup token; its log:\n%s", logs)
	}

	const pw = "correct horse battery staple"
	admin := func(tok string) map[string]string {
		return map[string]string{"setup_token": tok, "email": "admin@example.com", "display_name": "Ada Lovelace", "password": pw}
	}
	wrong, _ := token.New(token.Setup)
	for _, step := range []struct {
		method, path string
		body         any
		status       int
		// want is in the response's body.
		want string
	}{
		{http.MethodGet, "/setup", nil, http.StatusOK, `{"open":true,"email_configured":true}`},
		{http.MethodPost, "/setup/admin", admin(string(wrong.Reveal())), http.StatusUnauthorized, `"code":"invalid_setup_token"`},
		{http.MethodPost, "/setup/admin", admin(tok), http.StatusCreated, `"email":"admin@example.com"`},
		{http.MethodGet, "/setup", nil, http.StatusOK, `{"open":false,"email_configured":true}`},
		{http.MethodPost, "/setup/admin", admin(tok), http.StatusConflict, `"code":"setup_closed"`},
	} {
		status, body := call(t, step.method, apiURL+step.path, step.body)
		if status != step.status || !strings.Contains(body, step.want) {
			t.Fatalf("%s %s = %d %s, want %d with %s", step.method, step.path, status, body, step.status, step.want)
		}
	}
	if code := stop(); code != exitOK {
		t.Fatalf("the master exited with %d; its log:\n%s", code, logs)
	}
	// The playbook runner starts with the master, as development's: what
	// it lacks here, such as Ansible, which only the image installs, gets a
	// warning, where production's would log an error.
	var runnerLines []map[string]any
	for _, l := range logs.lines(t) {
		if strings.HasPrefix(l["msg"].(string), "playbook run") {
			runnerLines = append(runnerLines, l)
		}
	}
	if len(runnerLines) == 0 || slices.ContainsFunc(runnerLines, func(l map[string]any) bool { return l["level"] == "ERROR" }) {
		t.Errorf("the playbook runner logged %v, want its start, without an ERROR line; the log:\n%s", runnerLines, logs)
	}
	log := logs.String()
	if strings.Contains(log, pw) {
		t.Errorf("the log shows the password:\n%s", log)
	}
	if n := strings.Count(log, "mlb_"); n != 1 {
		t.Errorf("the log shows %d setup tokens, want only the one of the WARN line:\n%s", n, log)
	}

	logs, _, stop = startMaster(t, vars)
	if code := stop(); code != exitOK {
		t.Fatalf("the restarted master exited with %d; its log:\n%s", code, logs)
	}
	if log := logs.String(); strings.Contains(log, "setup is open") || strings.Contains(log, "mlb_") {
		t.Errorf("with setup closed, the master logged a setup line:\n%s", log)
	}
}

// A master without mail settings starts, and is ready; its one warning about
// it lists what doesn't work; and it refuses a sign-in link.
func TestServeWithoutEmail(t *testing.T) {
	vars := devVars(t)
	for _, name := range []string{"MYLAB_SMTP_HOST", "MYLAB_SMTP_TLS", "MYLAB_MAIL_FROM"} {
		delete(vars, name)
	}
	logs, apiURL, stop := startMaster(t, vars)
	for _, step := range []struct {
		method, path string
		body         any
		status       int
		want         string
	}{
		{http.MethodGet, "/setup", nil, http.StatusOK, `{"open":true,"email_configured":false}`},
		{http.MethodPost, "/auth/sign-in-links", map[string]string{"email": "ada@example.com"}, http.StatusConflict, `"code":"email_not_configured"`},
	} {
		status, body := call(t, step.method, apiURL+step.path, step.body)
		if status != step.status || !strings.Contains(body, step.want) {
			t.Errorf("%s %s = %d %s, want %d with %s", step.method, step.path, status, body, step.status, step.want)
		}
	}
	if code := stop(); code != exitOK {
		t.Errorf("the master exited with %d; its log:\n%s", code, logs)
	}
	var warned int
	for _, l := range logs.lines(t) {
		if l["msg"] != emailMissing {
			continue
		}
		warned++
		if list, _ := l["without_email"].([]any); l["level"] != "WARN" || len(list) != len(withoutEmail) ||
			l["set_up"] != "http://127.0.0.1:8080/docs/current/operations/install#email" {
			t.Errorf("the warning is %v", l)
		}
	}
	if warned != 1 {
		t.Errorf("%d warnings that email isn't set up, want 1; the log:\n%s", warned, logs)
	}
}

// The bootstrap admin signs in with their password, uses the session, and
// signs out, after which its token gets a 401. The session serves every
// package's operations, such as the projects'. The log names the session's
// user, and never shows the token or the password.
func TestServeSignIn(t *testing.T) {
	vars := devVars(t)
	setupToken, _ := token.New(token.Setup)
	vars["MYLAB_SETUP_TOKEN"] = string(setupToken.Reveal())
	logs, apiURL, stop := startMaster(t, vars)

	const pw = "correct horse battery staple"
	status, body := call(t, http.MethodPost, apiURL+"/setup/admin", map[string]string{
		"setup_token": string(setupToken.Reveal()), "email": "admin@example.com", "display_name": "Ada Lovelace", "password": pw,
	})
	var admin struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &admin) != nil {
		t.Fatalf("creating the admin = %d %s, want 201", status, body)
	}
	status, body = call(t, http.MethodPost, apiURL+"/auth/password", map[string]string{"email": "admin@example.com", "password": pw})
	var signIn struct {
		Token string `json:"token"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &signIn) != nil || !strings.HasPrefix(signIn.Token, "mls_") {
		t.Fatalf("signing in = %d %s, want 200 and a session token", status, body)
	}
	// registryPassword is the password of the registry that the steps
	// create, which the log never shows.
	const registryPassword = "Tr0ub4dor&3 of the registry" //nolint:gosec // G101: made up, for a registry that is never asked.
	// variableValue is the value of the secret variable that the steps
	// create, which neither a response nor the log ever shows.
	const variableValue = "the payments database's password" //nolint:gosec // G101: made up, for a project that no run uses.
	// project is the ID of the project that the steps create, for the paths
	// of the steps after, in which it stands for {project}.
	var project string
	for _, step := range []struct {
		method, path string
		// body is the request's, if any.
		body   any
		status int
		// want is in the response's body.
		want string
	}{
		{http.MethodGet, "/me", nil, http.StatusOK, `"id":"` + admin.ID + `"`},
		{http.MethodGet, "/me/sessions", nil, http.StatusOK, `"current":true`},
		{http.MethodPost, "/projects", map[string]string{"name": "Payments"}, http.StatusCreated, `"created_by":"` + admin.ID + `"`},
		{http.MethodGet, "/projects", nil, http.StatusOK, `"name":"Payments"`},
		{http.MethodGet, "/me/permissions", nil, http.StatusOK, `"is_admin":true`},
		{http.MethodGet, "/roles?scope=project", nil, http.StatusOK, `"name":"owner"`},
		{http.MethodGet, "/projects/{project}/members", nil, http.StatusOK, `"user_id":"` + admin.ID + `"`},
		{http.MethodPost, "/projects/{project}/registries", map[string]string{
			"name": "GitHub", "url": "ghcr.io/example-org", "username": "deploy-bot", "password": registryPassword,
		}, http.StatusCreated, `"has_password":true`},
		// The master's tests connect to no loopback address: there, it would
		// reach itself.
		{http.MethodPost, "/projects/{project}/registries/test", map[string]string{
			"url": "http://127.0.0.1:5000", "username": "lab", "password": registryPassword,
		}, http.StatusOK, `"code":"address_not_allowed"`},
		{http.MethodPost, "/projects/{project}/variables", map[string]any{
			"name": "DB_PASSWORD", "value": variableValue, "secret": true,
		}, http.StatusCreated, `"secret":true`},
		{http.MethodPost, "/projects/{project}/variables", map[string]string{
			"name": "GREETING", "value": "Hello from Payments",
		}, http.StatusCreated, `"version":1`},
		{http.MethodGet, "/projects/{project}/variables?include_values=true", nil, http.StatusOK,
			`"value":"Hello from Payments"`},
		{http.MethodGet, "/projects/{project}/audit-events?action=variable.", nil, http.StatusOK,
			`"action":"variable.created"`},
		{http.MethodPost, "/projects/{project}/playbooks/validate", map[string]string{
			"content": "- hosts: localhost\n",
		}, http.StatusOK, `"line":1,"column":10}],"warnings":[]`},
		{http.MethodPost, "/projects/{project}/playbooks", map[string]string{
			"name":    "Greet",
			"content": "- hosts: all\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GREETING }}\"\n",
		}, http.StatusCreated, `"variables_referenced":["GREETING"]`},
		{http.MethodGet, "/projects/{project}/audit-events?action=playbook.", nil, http.StatusOK,
			`"action":"playbook.created"`},
		{http.MethodGet, "/users/" + admin.ID, nil, http.StatusOK, `"project_name":"Payments"`},
		{http.MethodGet, "/audit-events?action=auth.", nil, http.StatusOK, `"action":"auth.signed_in"`},
		{http.MethodGet, "/projects/{project}/audit-events", nil, http.StatusOK, `"action":"project.created"`},
		{http.MethodPost, "/auth/sign-out", nil, http.StatusNoContent, ""},
		{http.MethodGet, "/me", nil, http.StatusUnauthorized, `"code":"unauthenticated"`},
	} {
		status, body := callAs(t, signIn.Token, step.method, apiURL+strings.ReplaceAll(step.path, "{project}", project), step.body)
		if status != step.status || !strings.Contains(body, step.want) {
			t.Fatalf("%s %s = %d %s, want %d with %s", step.method, step.path, status, body, step.status, step.want)
		}
		if strings.Contains(body, variableValue) {
			t.Errorf("%s %s = %s, which holds the secret variable's value", step.method, step.path, body)
		}
		if step.method == http.MethodPost && step.path == "/projects" {
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal([]byte(body), &p); err != nil {
				t.Fatal(err)
			}
			project = p.ID
		}
	}
	if code := stop(); code != exitOK {
		t.Fatalf("the master exited with %d; its log:\n%s", code, logs)
	}

	served := 0
	for _, l := range logs.lines(t) {
		if l["msg"] != "api request" || l["route"] != "/api/v1/me" || l["status"] != float64(http.StatusOK) {
			continue
		}
		served++
		if l["principal_kind"] != "user" || l["principal_id"] != admin.ID {
			t.Errorf("the access log line %v doesn't name the admin", l)
		}
	}
	if served != 1 {
		t.Errorf("the log has %d lines of a GET /me that succeeded, want 1:\n%s", served, logs)
	}
	if log := logs.String(); strings.Contains(log, "mls_") || strings.Contains(log, pw) || strings.Contains(log, registryPassword) ||
		strings.Contains(log, variableValue) {
		t.Errorf("the log shows a session token, a password or a secret variable's value:\n%s", log)
	}
}

// openEvents opens the events stream with the token, from a page of the
// origin unless it's "", and returns the response, whose body the caller
// closes.
func openEvents(t *testing.T, apiURL, tok, origin string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, apiURL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// SIGTERM stops a master that has an event stream open within the 30
// seconds that its shutdown may take, with exit code 0, and the stream ends
// with closed, shutting_down (FND-03). The master's own origin may open the
// stream, and another origin may not.
func TestServeShutdownClosesStreams(t *testing.T) {
	vars := devVars(t)
	setupToken, _ := token.New(token.Setup)
	vars["MYLAB_SETUP_TOKEN"] = string(setupToken.Reveal())
	logs, apiURL, stop := startMaster(t, vars)
	const pw = "correct horse battery staple"
	status, body := call(t, http.MethodPost, apiURL+"/setup/admin", map[string]string{
		"setup_token": string(setupToken.Reveal()), "email": "admin@example.com", "display_name": "Ada Lovelace", "password": pw,
	})
	if status != http.StatusCreated {
		t.Fatalf("creating the admin = %d %s, want 201", status, body)
	}
	status, body = call(t, http.MethodPost, apiURL+"/auth/password", map[string]string{"email": "admin@example.com", "password": pw})
	var signIn struct {
		Token string `json:"token"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &signIn) != nil {
		t.Fatalf("signing in = %d %s, want 200 and a session token", status, body)
	}

	forbidden := openEvents(t, apiURL, signIn.Token, "https://evil.example.com")
	_ = forbidden.Body.Close()
	if forbidden.StatusCode != http.StatusForbidden {
		t.Errorf("the stream from another origin = %d, want 403", forbidden.StatusCode)
	}
	resp := openEvents(t, apiURL, signIn.Token, vars["MYLAB_PUBLIC_URL"])
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("the stream = %d %s, want a 200 of server-sent events", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	stream := bufio.NewReader(resp.Body)
	if first, err := stream.ReadString('\n'); err != nil || first != "retry: 3000\n" {
		t.Fatalf("the stream starts with %q, %v, want retry", first, err)
	}

	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := self.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// The signal may reach one of the process's threads after Signal
	// returns. Stopping the master before then would give the signal its
	// default behavior back, and the signal would end the test binary, so
	// the test waits until the master has handled it.
	if cause := logs.waitFor(t, "shutting down")["cause"]; cause != "terminated signal received" {
		t.Errorf("the master shut down because of %v, want the signal", cause)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("the master exited with %d; its log:\n%s", code, logs)
	}
	if d := time.Since(start); d >= shutdownTimeout {
		t.Errorf("the master took %v to stop, want less than %v", d, shutdownTimeout)
	}
	rest, err := io.ReadAll(stream)
	if err != nil || !strings.HasSuffix(string(rest), "event: closed\ndata: {\"reason\":\"shutting_down\"}\n\n") {
		t.Errorf("the stream ended with %q, %v, want closed, shutting_down", rest, err)
	}
	logs.waitFor(t, "mylab-master stopped")
}

// serve exits with 2 for a malformed setup token, without showing it.
func TestServeSetupTokenMalformed(t *testing.T) {
	vars := devVars(t)
	const malformed = "mlb_not-a-setup-token"
	vars["MYLAB_SETUP_TOKEN"] = malformed
	code, _, stderr := runCommand(t, vars, "serve")
	if code != exitUsage || !strings.Contains(stderr, "MYLAB_SETUP_TOKEN: the value isn't a setup token") {
		t.Errorf("serve with a malformed setup token = %d, want %d; stderr: %s", code, exitUsage, stderr)
	}
	if strings.Contains(stderr, malformed) {
		t.Errorf("stderr shows the malformed token: %s", stderr)
	}
}

// The master serves the docs of the earlier releases that its image carries
// in MYLAB_DOCS_DIR (REL-04), after its own: one that fails its checks is
// logged and left out, and the master is ready all the same.
func TestServeDocsVersions(t *testing.T) {
	dir := t.TempDir()
	nav := "format: 1\ntitle: myLab\nsections:\n  - title: Start\n    pages:\n      - index.md\n"
	for name, content := range map[string]string{
		"0.2/VERSION": "0.2.3\n", "0.2/nav.yaml": nav, "0.2/index.md": "# myLab\n\nThe docs of 0.2.3.\n",
		"0.1/VERSION": "0.1.0\n", "0.1/nav.yaml": nav, "0.1/index.md": "# myLab\n\n[Gone](gone.md)\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil { //nolint:gosec // G703: in the test's temporary directory.
			t.Fatal(err)
		}
	}
	vars := devVars(t)
	vars["MYLAB_DOCS_DIR"] = dir
	logs, apiURL, _ := startMaster(t, vars)

	ready := false
	for deadline := time.Now().Add(30 * time.Second); !ready && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		status, _ := call(t, http.MethodGet, strings.TrimSuffix(apiURL, "/api/v1")+"/readyz", nil)
		ready = status == http.StatusOK
	}
	if !ready {
		t.Fatalf("the master isn't ready; its log:\n%s", logs)
	}
	status, body := call(t, http.MethodGet, apiURL+"/docs/versions", nil)
	var versions struct {
		Items []struct {
			Slug, Version string
			Current       bool
		}
	}
	if err := json.Unmarshal([]byte(body), &versions); status != http.StatusOK || err != nil {
		t.Fatalf("GET /docs/versions = %d %s", status, body)
	}
	var got []string
	for _, v := range versions.Items {
		got = append(got, fmt.Sprintf("%s %s %v", v.Slug, v.Version, v.Current))
	}
	if want := []string{"current " + buildinfo.Get().Version + " true", "0.2 0.2.3 false"}; !slices.Equal(got, want) {
		t.Errorf("the versions = %q, want %q", got, want)
	}
	if status, body := call(t, http.MethodGet, apiURL+"/docs/0.2/pages/index?format=markdown", nil); status != http.StatusOK ||
		!strings.Contains(body, "The docs of 0.2.3.") {
		t.Errorf("0.2's index = %d %s", status, body)
	}
	if status, body := call(t, http.MethodGet, apiURL+"/docs/0.1/nav", nil); status != http.StatusNotFound ||
		!strings.Contains(body, `"code":"docs_version_not_found"`) {
		t.Errorf("0.1's nav = %d %s", status, body)
	}
	broken := logs.waitFor(t, "the docs of a version fail their checks, and aren't served")
	if broken["level"] != "ERROR" || broken["slug"] != "0.1" || broken["version"] != "0.1.0" {
		t.Errorf("the broken version's line = %v", broken)
	}
}
