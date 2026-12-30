//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The master's public URL, which Caddy serves with the suite's certificate,
// and the name of labctl's context of it: its host. The dev lab's
// (E2E_MASTER_URL) replaces them, for make lab-test (DEV-01).
var (
	masterHost = "mylab.test"
	masterURL  = "https://" + masterHost
)

// suite is the scenario's harness.
type suite struct {
	cfg config
	// step is the area that runs, which the recording names.
	step string
	// http calls the API as a browser does: through Caddy, which it reaches
	// on 127.0.0.1, trusting only the suite's CA.
	http *http.Client
	rec  *recorder
	st   *state
	// logins paces labctl's device logins under the master's limit.
	logins loginLimiter
	// extAdminKey is the private key of ext-k8s's admin kubeconfig, which
	// the master must never have (K8S-11).
	extAdminKey string
}

func newSuite(t *testing.T) *suite {
	t.Helper()
	cfg := loadConfig(t)
	if err := os.MkdirAll(cfg.out, 0o750); err != nil {
		t.Fatal(err)
	}
	rec, err := newRecorder(cfg.out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rec.close)
	if cfg.masterURL != "" && cfg.masterURL != masterURL {
		u, err := url.Parse(cfg.masterURL)
		if err != nil || u.Host == "" {
			t.Fatalf("E2E_MASTER_URL: %q isn't a URL", cfg.masterURL)
		}
		masterURL, masterHost = strings.TrimRight(cfg.masterURL, "/"), u.Host
	}
	if strings.HasPrefix(masterURL, "http://") {
		// The dev lab: plain HTTP, which the host reaches at the same URL
		// as the client.
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		s := &suite{cfg: cfg, http: &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext}}, rec: rec}
		s.loadState(t)
		return s
	}
	ca, err := os.ReadFile(filepath.Join(cfg.work, "secrets", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the suite's CA isn't a PEM certificate")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == masterHost+":443" {
				addr = "127.0.0.1:" + cfg.httpsPort
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	s := &suite{cfg: cfg, http: &http.Client{Transport: tr}, rec: rec}
	s.loadState(t)
	return s
}

// ---- docker compose

// composeArgs are the arguments that name the environment.
func (s *suite) composeArgs(args ...string) []string {
	a := []string{"compose", "-p", s.cfg.project}
	if s.cfg.envFile != "" {
		a = append(a, "--env-file", s.cfg.envFile)
	}
	for _, f := range s.cfg.composeFiles {
		a = append(a, "-f", f)
	}
	return append(a, args...)
}

// compose runs docker compose in the environment, and returns its stdout,
// stderr and exit code. An error is a docker that didn't run.
func (s *suite) compose(ctx context.Context, stdin []byte, args ...string) (stdout, stderr string, code int, err error) {
	cmd := exec.CommandContext(ctx, "docker", s.composeArgs(args...)...) //nolint:gosec // G204: the suite runs docker compose with its own arguments.
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err = cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.String(), errb.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", "", -1, err
	}
	return out.String(), errb.String(), 0, nil
}

// sh runs a command in a service, and fails t unless it exits 0. It returns
// stdout. Checks outside myLab only read: the VMs' docker, journals and
// files.
func (s *suite) sh(t *testing.T, service string, args ...string) string {
	t.Helper()
	out, errOut, code := s.shCode(t, service, args...)
	if code != 0 {
		t.Fatalf("%s: %s exited with %d: %s%s", service, strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// shCode runs a command in a service, and returns its output and exit code.
func (s *suite) shCode(t *testing.T, service string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, errOut, code, err := s.compose(ctx, nil, append([]string{"exec", "-T", service}, args...)...)
	if err != nil {
		t.Fatalf("docker compose exec %s: %v", service, err)
	}
	return out, errOut, code
}

// vm runs a command on vm-N as root.
func (s *suite) vm(t *testing.T, n int, args ...string) string {
	t.Helper()
	return s.sh(t, fmt.Sprintf("vm-%d", n), args...)
}

// ---- waiting

// waitFor polls cond every half second until it holds, and fails t once the
// deadline passes, with cond's last description of what it saw.
func waitFor(t *testing.T, within time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		ok, saw := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s; the last time: %s", what, within, saw)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---- the recording

// recorder writes every labctl and API call to the output directory, as
// JSON lines: labctl.jsonl and api.jsonl.
type recorder struct {
	mu        sync.Mutex
	labctl    *os.File
	api       *os.File
	callCount int
}

func newRecorder(dir string) (*recorder, error) {
	open := func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: the recording's own files.
	}
	l, err := open("labctl.jsonl")
	if err != nil {
		return nil, err
	}
	a, err := open("api.jsonl")
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	return &recorder{labctl: l, api: a}, nil
}

func (r *recorder) close() {
	_ = r.labctl.Close()
	_ = r.api.Close()
}

func (r *recorder) write(f *os.File, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callCount++
	_, _ = f.Write(append(b, '\n'))
}

// labctlRecord is a labctl call in labctl.jsonl.
type labctlRecord struct {
	Step string   `json:"step"`
	User string   `json:"user"`
	Args []string `json:"args"`
	// Stdin is what the call read, by its length and SHA-256 alone, since
	// it's a secret's value or a file.
	Stdin  string    `json:"stdin,omitempty"`
	Exit   int       `json:"exit"`
	Want   int       `json:"want"`
	OK     bool      `json:"ok"`
	Stdout string    `json:"stdout"`
	Stderr string    `json:"stderr"`
	At     time.Time `json:"at"`
	MS     int64     `json:"ms"`
}

// apiRecord is an API call of the harness's in api.jsonl. The bodies leave
// out the fields that hold secrets.
type apiRecord struct {
	Step     string          `json:"step"`
	User     string          `json:"user,omitempty"`
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	Status   int             `json:"status"`
	Want     int             `json:"want"`
	OK       bool            `json:"ok"`
	Request  json.RawMessage `json:"request,omitempty"`
	Response string          `json:"response,omitempty"`
	At       time.Time       `json:"at"`
}

// describeStdin describes what a call read, without its content.
func describeStdin(b []byte) string {
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%d bytes, sha256 %s", len(b), hex.EncodeToString(sum[:]))
}

// showsSecret reports whether a labctl call prints a secret once by design,
// as token create prints the new personal access token (LATER-01), and
// ci-jobs connection create and replace-secret its webhook's (P46). Its
// stdout goes into the recording by its length and SHA-256 alone, as stdin
// does, so that the secrets area still looks for the token everywhere
// else: the rest of the recording, and the master's log.
func showsSecret(args []string) bool {
	if len(args) >= 3 && args[0] == "ci-jobs" && args[1] == "connection" {
		return args[2] == "create" || args[2] == "replace-secret"
	}
	return len(args) >= 2 && args[0] == "token" && args[1] == "create"
}

// secretFields are the JSON fields that the recording of API calls leaves
// out.
var secretFields = regexp.MustCompile(`"(password|current_password|new_password|setup_token|token|device_code|private_key|value)"\s*:\s*"(?:[^"\\]|\\.)*"`)

func scrub(b []byte) string {
	return secretFields.ReplaceAllString(string(b), `"$1":"[left out]"`)
}

// ---- labctl

// user is one of the suite's users.
type user struct {
	// Name is the suite's short name, such as admin, which names the HOME
	// of the user's labctl in the client: /home/<name>.
	Name  string `json:"name"`
	Email string `json:"email"`
	ID    string `json:"id"`
	// Token is a session of the user's for the harness's API calls, as the
	// web UI has one: from the setup, a password sign-in, an invite or a
	// sign-in link.
	Token string `json:"token"`
}

func (u *user) home() string { return "/home/" + u.Name }

// result is how a labctl call ended.
type result struct {
	exit           int
	stdout, stderr string
}

// call is a labctl call.
type call struct {
	user  *user
	args  []string
	stdin []byte
	// want is the exit code that the step expects.
	want int
	// code is the API's error code of a refusal that the step expects.
	code string
	// env are more variables for labctl.
	env []string
	// poll is a call that a wait repeats: its exit code is the caller's to
	// check, and it's recorded as expected when it's 0.
	poll bool
	// what names the check in a failure, such as the matrix's role,
	// permission and action.
	what string
}

// run runs labctl in the client as the call's user, records the call, and
// fails t unless it exits with want, and, for a refusal, names the API's
// code.
func (s *suite) run(t *testing.T, c call) result {
	t.Helper()
	args := []string{"exec", "-T", "-e", "HOME=" + c.user.home()}
	for _, e := range c.env {
		args = append(args, "-e", e)
	}
	args = append(args, "client", "labctl")
	args = append(args, c.args...)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	start := time.Now()
	out, errOut, code, err := s.compose(ctx, c.stdin, args...)
	if err != nil {
		t.Fatalf("labctl %s: %v", strings.Join(c.args, " "), err)
	}
	res := result{exit: code, stdout: out, stderr: errOut}
	ok := code == c.want && (c.code == "" || refusedWith(errOut, c.code))
	if c.poll {
		ok = code == 0
	}
	recorded := out
	if showsSecret(c.args) {
		recorded = describeStdin([]byte(out))
	}
	s.rec.write(s.rec.labctl, labctlRecord{
		Step: s.step, User: c.user.Name, Args: c.args, Stdin: describeStdin(c.stdin),
		Exit: code, Want: c.want, OK: ok, Stdout: recorded, Stderr: errOut, At: start.UTC(), MS: time.Since(start).Milliseconds(),
	})
	t.Logf("%s: labctl %s: exit %d", c.user.Name, strings.Join(c.args, " "), code)
	if c.poll {
		return res
	}
	if !ok {
		want := fmt.Sprintf("exit %d", c.want)
		if c.code != "" {
			want += " with " + c.code
		}
		t.Fatalf("%s%s: labctl %s: want %s, got exit %d\nstdout: %s\nstderr: %s",
			c.what, c.user.Name, strings.Join(c.args, " "), want, code, out, errOut)
	}
	return res
}

// refusedWith reports whether labctl's error line names the API's code: it
// prints "labctl: <what it did>: <code>: <detail>".
func refusedWith(stderr, code string) bool {
	re := regexp.MustCompile(`(?m)^labctl: (?:.*: )?` + regexp.QuoteMeta(code) + `: `)
	return re.MatchString(stderr)
}

// lab runs labctl as u, which must exit 0, and returns its stdout.
func (s *suite) lab(t *testing.T, u *user, args ...string) string {
	t.Helper()
	return s.run(t, call{user: u, args: args}).stdout
}

// labJSON runs labctl -o json as u, which must exit 0, and decodes its
// output into v.
func (s *suite) labJSON(t *testing.T, u *user, v any, args ...string) {
	t.Helper()
	out := s.run(t, call{user: u, args: append(args, "-o", "json")}).stdout
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("labctl %s -o json: %v: %s", strings.Join(args, " "), err, out)
	}
}

// labObj runs labctl -o json as u, and returns the object that it printed.
func (s *suite) labObj(t *testing.T, u *user, args ...string) obj {
	t.Helper()
	var o obj
	s.labJSON(t, u, &o, args...)
	return o
}

// labRefused runs labctl as u, which must exit 3 with the API's code.
func (s *suite) labRefused(t *testing.T, u *user, code string, args ...string) result {
	t.Helper()
	return s.run(t, call{user: u, args: args, want: 3, code: code})
}

// labExit runs labctl as u, which must exit with want.
func (s *suite) labExit(t *testing.T, u *user, want int, args ...string) result {
	t.Helper()
	return s.run(t, call{user: u, args: args, want: want})
}

// background is a labctl call that runs while the step goes on, such as
// login, logs --follow, events or exec.
type background struct {
	s       *suite
	c       call
	cmd     *exec.Cmd
	start   time.Time
	mu      sync.Mutex
	out     bytes.Buffer
	errOut  bytes.Buffer
	lines   chan string // stdout's lines, or stderr's with fromStderr
	done    chan struct{}
	pid     chan string // labctl's PID in the client, once
	pidSeen string
	exit    int
	waitErr error
}

// start starts labctl as the call's user, and sends the lines of stdout, or
// of stderr with fromStderr, to b.lines as they come.
func (s *suite) start(t *testing.T, c call, fromStderr bool) *background {
	t.Helper()
	args := []string{"exec", "-T", "-e", "HOME=" + c.user.home()}
	for _, e := range c.env {
		args = append(args, "-e", e)
	}
	// The shell prints its PID, which labctl takes over, so that interrupt
	// can signal it in the client: docker compose exec doesn't pass signals
	// on.
	args = append(args, "client", "sh", "-c", `echo "$$"; exec labctl "$@"`, "labctl")
	args = append(args, c.args...)
	cmd := exec.Command("docker", s.composeArgs(args...)...) //nolint:gosec,noctx // G204: the suite's own arguments; wait or the cleanup ends it.
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	b := &background{s: s, c: c, cmd: cmd, start: time.Now(), lines: make(chan string, 1024), done: make(chan struct{}), pid: make(chan string, 1)}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: labctl %s: started", c.user.Name, strings.Join(c.args, " "))
	var wg sync.WaitGroup
	copyLines := func(r io.Reader, w *bytes.Buffer, send, pid bool) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		if pid && sc.Scan() {
			b.pid <- strings.TrimSpace(sc.Text())
		}
		for sc.Scan() {
			b.mu.Lock()
			w.WriteString(sc.Text() + "\n")
			b.mu.Unlock()
			if send {
				select {
				case b.lines <- sc.Text():
				default:
				}
			}
		}
	}
	wg.Add(2)
	go copyLines(stdout, &b.out, !fromStderr, true)
	go copyLines(stderr, &b.errOut, fromStderr, false)
	t.Cleanup(func() {
		select {
		case <-b.done:
		default:
			b.signal("KILL")
			_ = cmd.Process.Kill()
		}
	})
	go func() {
		wg.Wait()
		err := cmd.Wait()
		b.exit = 0
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			b.exit = ee.ExitCode()
		} else if err != nil {
			b.waitErr = err
			b.exit = -1
		}
		close(b.lines)
		close(b.done)
	}()
	return b
}

// waitLine waits for a line that matches re, and returns its submatches.
func (b *background) waitLine(t *testing.T, within time.Duration, re *regexp.Regexp) []string {
	t.Helper()
	timeout := time.After(within)
	for {
		select {
		case line, ok := <-b.lines:
			if !ok {
				t.Fatalf("labctl %s ended before a line that matches %s:\nstdout: %s\nstderr: %s",
					strings.Join(b.c.args, " "), re, b.stdout(), b.stderr())
			}
			if m := re.FindStringSubmatch(line); m != nil {
				return m
			}
		case <-timeout:
			t.Fatalf("labctl %s: no line that matches %s within %s:\nstdout: %s\nstderr: %s",
				strings.Join(b.c.args, " "), re, within, b.stdout(), b.stderr())
		}
	}
}

func (b *background) stdout() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

func (b *background) stderr() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.errOut.String()
}

// interrupt sends labctl SIGINT in the client, as Ctrl-C does.
func (b *background) interrupt() { b.signal("INT") }

// signal sends labctl a signal in the client.
func (b *background) signal(name string) {
	if b.pidSeen == "" {
		select {
		case b.pidSeen = <-b.pid:
		case <-time.After(10 * time.Second):
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// kill is the shell's: the client has no kill program.
	_, _, _, _ = b.s.compose(ctx, nil, "exec", "-T", "client", "sh", "-c", "kill -"+name+" "+b.pidSeen)
}

// wait waits for labctl to end, records the call, and fails t unless it
// exits with the call's want.
func (b *background) wait(t *testing.T, within time.Duration) result {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(within):
		_ = b.cmd.Process.Kill()
		<-b.done
		b.record(false)
		t.Fatalf("labctl %s didn't end within %s:\nstdout: %s\nstderr: %s", strings.Join(b.c.args, " "), within, b.stdout(), b.stderr())
	}
	if b.waitErr != nil {
		t.Fatalf("labctl %s: %v", strings.Join(b.c.args, " "), b.waitErr)
	}
	res := result{exit: b.exit, stdout: b.stdout(), stderr: b.stderr()}
	ok := b.exit == b.c.want && (b.c.code == "" || refusedWith(res.stderr, b.c.code))
	b.record(ok)
	b.s.loggedEnd(t, b.c, b.exit)
	if !ok {
		t.Fatalf("%s: labctl %s: want exit %d %s, got %d\nstdout: %s\nstderr: %s",
			b.c.user.Name, strings.Join(b.c.args, " "), b.c.want, b.c.code, b.exit, res.stdout, res.stderr)
	}
	return res
}

func (s *suite) loggedEnd(t *testing.T, c call, exit int) {
	t.Helper()
	t.Logf("%s: labctl %s: exit %d", c.user.Name, strings.Join(c.args, " "), exit)
}

func (b *background) record(ok bool) {
	b.s.rec.write(b.s.rec.labctl, labctlRecord{
		Step: b.s.step, User: b.c.user.Name, Args: b.c.args, Stdin: describeStdin(b.c.stdin),
		Exit: b.exit, Want: b.c.want, OK: ok, Stdout: b.stdout(), Stderr: b.stderr(),
		At: b.start.UTC(), MS: time.Since(b.start).Milliseconds(),
	})
}

// ---- JSON

// obj is a JSON object that labctl -o json or the API printed.
type obj map[string]any

// str returns a field, following dots into objects, as a string; "" when
// it's missing or null.
func (o obj) str(path string) string {
	v := o.get(path)
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprint(int64(v))
		}
		return fmt.Sprint(v)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// get returns a field, following dots into objects.
func (o obj) get(path string) any {
	var v any = map[string]any(o)
	for p := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// items returns a list's items.
func (o obj) items() []obj {
	return toObjs(o.get("items"))
}

func toObjs(v any) []obj {
	list, _ := v.([]any)
	out := make([]obj, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, obj(m))
		}
	}
	return out
}

// strs returns a list of strings.
func (o obj) strs(path string) []string {
	list, _ := o.get(path).([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// find returns the item whose field has the value, or nil.
func find(items []obj, field, value string) obj {
	for _, it := range items {
		if it.str(field) == value {
			return it
		}
	}
	return nil
}

// names returns each item's field.
func names(items []obj, field string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.str(field))
	}
	slices.Sort(out)
	return out
}

// mustEqual fails t unless got equals want.
func mustEqual[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

// mustContain fails t unless s contains each of subs.
func mustContain(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Fatalf("%s: %q isn't in:\n%s", what, sub, s)
		}
	}
}

// user returns one of the suite's users, which an earlier area created.
func (s *suite) user(t *testing.T, name string) *user {
	t.Helper()
	u := s.st.Users[name]
	if u == nil {
		t.Fatalf("no user %q yet: an earlier area creates it", name)
	}
	return u
}

// runDocker runs the docker CLI, outside the environment's compose project,
// and returns its stdout.
func runDocker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // G204: the suite's own arguments.
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%w: %s", err, errOut.String())
	}
	return out.String(), nil
}

// shIn runs a command in a service with stdin, and fails t unless it exits
// 0. It returns stdout.
func (s *suite) shIn(t *testing.T, service string, stdin []byte, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, errOut, code, err := s.compose(ctx, stdin, append([]string{"exec", "-T", service}, args...)...)
	if err != nil || code != 0 {
		t.Fatalf("%s: %s: exit %d %v: %s%s", service, strings.Join(args, " "), code, err, out, errOut)
	}
	return out
}

// setting returns a setting of the environment's .env, which env.sh up
// wrote.
func (s *suite) setting(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(s.cfg.envFile)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			return v
		}
	}
	t.Fatalf("%s sets no %s", s.cfg.envFile, name)
	return ""
}

// vmAddress returns vm-N's fixed address (compose.test.yaml): vm-1 to vm-4
// at .251 to .254, and those without a container runtime, vm-5 and up, at
// .245 and up.
func (s *suite) vmAddress(t *testing.T, n int) string {
	t.Helper()
	if s.cfg.vmAddresses != nil {
		addr := s.cfg.vmAddresses[n]
		if addr == "" {
			t.Fatalf("E2E_VM_ADDRESSES has no vm-%d", n)
		}
		return addr
	}
	if n >= 5 {
		return fmt.Sprintf("%s.%d", s.setting(t, "E2E_NET"), 240+n)
	}
	return fmt.Sprintf("%s.%d", s.setting(t, "E2E_NET"), 250+n)
}

// copyTestdata copies testdata/ into the client, as /e2e, where labctl
// reads the playbooks and Compose files.
func (s *suite) copyTestdata(t *testing.T) {
	t.Helper()
	s.sh(t, "client", "rm", "-rf", "/e2e")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, errOut, code, err := s.compose(ctx, nil, "cp", "testdata", "client:/e2e"); err != nil || code != 0 {
		t.Fatalf("docker compose cp testdata client:/e2e: %v %d %s", err, code, errOut)
	}
}

// obj decodes the stdout of labctl -o json as an object.
func (r result) obj(t *testing.T) obj {
	t.Helper()
	var o obj
	if err := json.Unmarshal([]byte(r.stdout), &o); err != nil {
		t.Fatalf("labctl's output isn't a JSON object: %v: %s", err, r.stdout)
	}
	return o
}
