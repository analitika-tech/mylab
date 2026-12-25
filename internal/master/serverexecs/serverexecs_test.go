package serverexecs_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// secretValue is the value of the secret variable TOKEN of each test's
// project.
const secretValue = "s3cr3t-value-123"

// env is a test's world: a project, its owner, its SSH key, its variables
// TOKEN, secret, and PLAIN, and the commands' service.
type env struct {
	t        *testing.T
	w        *testworld.World
	s        *serverexecs.Service
	servers  *servers.Service
	projects *projects.Service
	vars     *variables.Service
	owner    users.User
	p        string
	key      sshkeys.Key
	pub      ssh.PublicKey
	ctx      context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), keys)
	s := serverexecs.New(serverexecs.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Servers: srv, Variables: vars, Streams: streams.New(sessions, w.RBAC, nil, log),
		Audit: w.Audit, Log: log,
	}, serverexecs.Config{Timeout: 5 * time.Minute, Retention: time.Hour})
	serverexecs.SetConnectLimit(s, 2*time.Second)
	owner := w.User(t)
	e := &env{t: t, w: w, s: s, servers: srv, projects: prj, vars: vars, owner: owner, p: w.Project(t, owner),
		ctx: testworld.As(t.Context(), owner)}
	k, err := keys.Create(e.ctx, e.p, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	e.key = k
	if e.pub, _, _, _, err = ssh.ParseAuthorizedKey([]byte(k.PublicKey)); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]struct {
		value  string
		secret bool
	}{"TOKEN": {secretValue, true}, "PLAIN": {"plain value", false}} {
		if _, err := vars.Create(e.ctx, e.p, variables.NewVariable{Name: name, Value: secret.FromString(v.value), Secret: v.secret}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// host is an SSH server of the project, whose shell is answer: what it
// gets is recorded.
type host struct {
	*sshtest.Server
	server servers.Server

	mu       sync.Mutex
	commands []string
	scripts  []string
	signals  []string
}

// answer is a host's stand-in for sh -s: it gets the script that the
// command sent on stdin.
type answer func(e sshtest.Exec, script string) (uint32, bool)

// exit is the answer that prints out and errOut, and exits with status.
func exit(out, errOut string, status uint32) answer {
	return func(e sshtest.Exec, _ string) (uint32, bool) {
		_, _ = io.WriteString(e.Stdout, out)
		_, _ = io.WriteString(e.Stderr, errOut)
		return status, true
	}
}

// newHost creates a server called name, whose SSH user is user, on a new
// SSH server whose shell is a; sudo -n true succeeds there.
func (e *env) newHost(name, user string, a answer) *host {
	e.t.Helper()
	h := &host{Server: sshtest.Start(e.t)}
	h.Authorize(user, e.pub)
	srv, err := e.servers.Create(e.ctx, e.p, servers.NewServer{Name: name, Connection: servers.Connection{
		Address: h.Address(), Port: h.Port(), SSHUser: user, SSHKeyID: e.key.ID,
	}})
	if err != nil {
		e.t.Fatalf("creating the server %s: %v", name, err)
	}
	h.server = srv
	h.serve(a, func(sshtest.Exec) (uint32, bool) { return 0, true })
	return h
}

// serve makes a answer the commands, and sudo answer sudo -n true.
func (h *host) serve(a answer, sudo func(sshtest.Exec) (uint32, bool)) {
	h.HandleStream(func(x sshtest.Exec) (uint32, bool) {
		h.mu.Lock()
		h.commands = append(h.commands, x.Command)
		h.mu.Unlock()
		if x.Command == "sudo -n true" {
			return sudo(x)
		}
		b, _ := io.ReadAll(x.Stdin)
		h.mu.Lock()
		h.scripts = append(h.scripts, string(b))
		h.mu.Unlock()
		go func() {
			for sig := range x.Signals {
				h.mu.Lock()
				h.signals = append(h.signals, sig)
				h.mu.Unlock()
			}
		}()
		return a(x, string(b))
	})
}

func (h *host) got() (commands, scripts, signals []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.commands), slices.Clone(h.scripts), slices.Clone(h.signals)
}

// recorder is a sink that records what a command streams, as event lines.
type recorder struct {
	mu     sync.Mutex
	events []string
	// started is closed with the first output.
	started chan struct{}
	once    sync.Once
}

func newRecorder() *recorder { return &recorder{started: make(chan struct{})} }

func (r *recorder) add(line string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, line)
	return nil
}

func (r *recorder) Started(e serverexecs.Exec) error { return r.add("started " + e.Status) }
func (r *recorder) Ended(e serverexecs.Exec) error   { return r.add("ended " + *e.EndReason) }
func (r *recorder) Output(o serverexecs.Output) error {
	r.once.Do(func() { close(r.started) })
	return r.add("output " + o.Name + " " + o.Stream + " " + o.Line)
}

func (r *recorder) Result(s serverexecs.Server) error { return r.add("result " + resultOf(s)) }

func (r *recorder) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// resultOf returns a server's result as a line.
func resultOf(s serverexecs.Server) string {
	switch {
	case s.ExitCode != nil:
		return s.Name + " exit " + strconv.Itoa(*s.ExitCode)
	case s.Error != nil:
		return s.Name + " " + *s.Error
	}
	return s.Name + " running"
}

// run prepares and runs the request as the owner.
func (e *env) run(req serverexecs.Request, sink serverexecs.Sink) serverexecs.Exec {
	e.t.Helper()
	return e.runAs(e.ctx, req, sink)
}

func (e *env) runAs(ctx context.Context, req serverexecs.Request, sink serverexecs.Sink) serverexecs.Exec {
	e.t.Helper()
	p, err := e.s.Prepare(ctx, e.p, req)
	if err != nil {
		e.t.Fatalf("Prepare(%+v): %v", req, err)
	}
	ex, err := p.Run(ctx, sink)
	if err != nil {
		e.t.Fatalf("Run: %v", err)
	}
	return ex
}

// events returns the server_exec.* events of the project, oldest first,
// with their actors' types and their details.
func (e *env) events() []audit.Entry {
	e.t.Helper()
	entries, err := e.w.Audit.List(e.t.Context(), audit.Filter{ProjectID: e.p, ActionPrefix: "server_exec."}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	slices.Reverse(entries)
	return entries
}

func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok || ae.Kind != kind || ae.Code != code {
		t.Errorf("%s: %v, want a %v %s", what, err, kind, code)
	}
}

// printf %s "${LONG}" | base64, of a value of 64 bytes, which base64
// breaks into lines of 76 characters: the command's output is masked as a
// stream, before it's cut into lines, so the two lines are one
// [masked:LONG], however the writes cut them (#249).
func TestRunWrappedBase64(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("0123456789abcdef", 4)
	if _, err := e.vars.Create(e.ctx, e.p, variables.NewVariable{Name: "LONG", Value: secret.FromString(long), Secret: true}); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(long))
	e.newHost("vm-1", "root", func(x sshtest.Exec, _ string) (uint32, bool) {
		_, _ = io.WriteString(x.Stdout, encoded[:40])
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(x.Stdout, encoded[40:76]+"\n"+encoded[76:80])
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(x.Stdout, encoded[80:]+"\ndone\n")
		return 0, true
	})
	rec := newRecorder()
	e.run(serverexecs.Request{Command: `printf %s "${LONG}" | base64; echo done`, All: true}, rec)
	var output []string
	for _, l := range rec.lines() {
		if strings.HasPrefix(l, "output ") {
			output = append(output, l)
		}
	}
	if want := []string{"output vm-1 stdout [masked:LONG]", "output vm-1 stdout done"}; !slices.Equal(output, want) {
		t.Errorf("the output = %q, want %q", output, want)
	}
}

// A command runs on every server, as root: the shell gets the script on
// stdin, with the variables exported, and the escape gone. Each line of
// output streams, masked, even when a write splits a secret, plain or in
// base64; then each server's result, and the end. The record and the audit
// log keep the command as written, and never a value.
func TestRun(t *testing.T) {
	e := newEnv(t)
	// printf x%s "${TOKEN}" | base64: the value 1 byte into a group.
	encoded := base64.StdEncoding.EncodeToString([]byte("x" + secretValue))
	one := e.newHost("vm-1", "root", func(x sshtest.Exec, _ string) (uint32, bool) {
		_, _ = io.WriteString(x.Stdout, "the token is s3cr3t-")
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(x.Stdout, "value-123 ok\n"+encoded[:9])
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(x.Stdout, encoded[9:]+"\npartial")
		_, _ = io.WriteString(x.Stderr, "warn\n")
		return 0, true
	})
	two := e.newHost("vm-2", "root", exit("two\n", "", 3))
	rec := newRecorder()
	command := `echo ${TOKEN} "${PLAIN}" $${HOME}`
	ex := e.run(serverexecs.Request{Command: command, All: true}, rec)

	if ex.Status != serverexecs.StatusEnded || *ex.EndReason != serverexecs.ReasonFinished || ex.Command != command ||
		ex.NoRoot || ex.TimeoutSeconds != 300 || ex.UserID != e.owner.ID {
		t.Errorf("the command = %+v", ex)
	}
	var results []string
	for _, r := range ex.Servers {
		results = append(results, resultOf(r))
	}
	if want := []string{"vm-1 exit 0", "vm-2 exit 3"}; !slices.Equal(results, want) {
		t.Errorf("the results = %q, want %q", results, want)
	}
	lines := rec.lines()
	if lines[0] != "started running" || lines[len(lines)-1] != "ended finished" {
		t.Errorf("the events = %q", lines)
	}
	for _, want := range []string{"output vm-1 stdout the token is [masked:TOKEN] ok",
		"output vm-1 stdout " + encoded[:2] + "[masked:TOKEN]", "output vm-1 stdout partial",
		"output vm-1 stderr warn", "output vm-2 stdout two", "result vm-1 exit 0", "result vm-2 exit 3"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the events %q lack %q", lines, want)
		}
	}
	for _, h := range []*host{one, two} {
		commands, scripts, _ := h.got()
		wantScript := "export PLAIN='plain value'\nexport TOKEN='" + secretValue + "'\n{\necho ${TOKEN} \"${PLAIN}\" ${HOME}\n} </dev/null\n"
		if !slices.Equal(commands, []string{"sh -s"}) || len(scripts) != 1 || scripts[0] != wantScript {
			t.Errorf("%s got %q, %q, want sh -s and %q", h.server.Name, commands, scripts, wantScript)
		}
	}

	got, err := e.s.Get(e.ctx, e.p, ex.ID)
	if err != nil || got.ID != ex.ID || got.Command != command || len(got.Servers) != 2 || *got.Servers[1].ExitCode != 3 ||
		*got.Servers[0].ServerID != one.server.ID || got.EndedAt == nil {
		t.Errorf("Get = %+v, %v", got, err)
	}
	list, err := e.s.List(e.ctx, e.p, serverexecs.Filter{ServerID: two.server.ID}, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != ex.ID {
		t.Errorf("List by server = %+v, %v", list, err)
	}

	events := e.events()
	if len(events) != 2 || events[0].Action != audit.ServerExecStarted || events[1].Action != audit.ServerExecEnded ||
		events[0].Actor.ID != e.owner.ID || events[1].Actor.ID != e.owner.ID || events[0].TargetID != ex.ID {
		t.Fatalf("the events = %+v", events)
	}
	var started struct {
		Command        string              `json:"command"`
		Servers        []map[string]string `json:"servers"`
		NoRoot         bool                `json:"no_root"`
		TimeoutSeconds int                 `json:"timeout_seconds"`
		Variables      []string            `json:"variables"`
	}
	if err := json.Unmarshal(events[0].Details, &started); err != nil || started.Command != command ||
		len(started.Servers) != 2 || started.Servers[0]["name"] != "vm-1" || started.Servers[0]["id"] != one.server.ID ||
		!slices.Equal(started.Variables, []string{"PLAIN", "TOKEN"}) || started.TimeoutSeconds != 300 {
		t.Errorf("server_exec.started = %s, %v", events[0].Details, err)
	}
	var ended struct {
		Servers []struct {
			Name     string  `json:"name"`
			ExitCode *int    `json:"exit_code"`
			Error    *string `json:"error"`
		} `json:"servers"`
		EndReason string `json:"end_reason"`
	}
	if err := json.Unmarshal(events[1].Details, &ended); err != nil || ended.EndReason != "finished" ||
		len(ended.Servers) != 2 || *ended.Servers[1].ExitCode != 3 || !strings.Contains(string(events[1].Details), "duration_ms") {
		t.Errorf("server_exec.ended = %s, %v", events[1].Details, err)
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Details), secretValue) {
			t.Errorf("%s holds the secret's value: %s", ev.Action, ev.Details)
		}
	}
}

// A user other than root runs the command through sudo -n, which is
// checked first; one whose sudo asks for a password fails with
// sudo_failed, and the command doesn't run. no_root runs it as the SSH
// user, or as nobody for root.
func TestUsers(t *testing.T) {
	e := newEnv(t)
	deploy := e.newHost("deploy", "deploy", exit("", "", 0))
	root := e.newHost("root", "root", exit("", "", 0))
	e.run(serverexecs.Request{Command: "id -u", ServerIDs: []string{deploy.server.ID, root.server.ID}}, newRecorder())
	e.run(serverexecs.Request{Command: "id -u", ServerIDs: []string{deploy.server.ID, root.server.ID}, NoRoot: true}, newRecorder())
	if commands, _, _ := deploy.got(); !slices.Equal(commands, []string{"sudo -n true", "sudo -n sh -s", "sh -s"}) {
		t.Errorf("as deploy, the commands were %q", commands)
	}
	if commands, _, _ := root.got(); !slices.Equal(commands, []string{"sh -s", "runuser -u nobody -- sh -s"}) {
		t.Errorf("as root, the commands were %q", commands)
	}

	strict := e.newHost("strict", "deploy", exit("", "", 0))
	strict.serve(exit("", "", 0), func(x sshtest.Exec) (uint32, bool) {
		_, _ = io.WriteString(x.Stderr, "sudo: a password is required\n")
		return 1, true
	})
	ex := e.run(serverexecs.Request{Command: "id -u", ServerIDs: []string{strict.server.ID}}, newRecorder())
	r := ex.Servers[0]
	if r.Error == nil || *r.Error != serverexecs.ErrorSudoFailed || r.ExitCode != nil ||
		!strings.Contains(*r.Message, "sudo: a password is required") || !strings.Contains(*r.Message, "--no-root") {
		t.Errorf("the server whose sudo asks for a password = %+v, %v", r, *r.Message)
	}
	if commands, _, _ := strict.got(); !slices.Equal(commands, []string{"sudo -n true"}) {
		t.Errorf("after sudo failed, the commands were %q", commands)
	}
}

// waitSignal is an answer that runs until it gets a signal, then exits
// with 143, or until the session closes.
func waitSignal(running chan<- struct{}) answer {
	return func(x sshtest.Exec, _ string) (uint32, bool) {
		running <- struct{}{}
		select {
		case <-x.Closed:
			return 0, false
		case <-time.After(30 * time.Second):
			return 0, true
		}
	}
}

// A command that runs past its timeout gets SIGTERM, and its session
// closes: timeout. One whose stream ends first is cancelled the same way,
// and the command ends with client_closed.
func TestTimeoutAndCancel(t *testing.T) {
	e := newEnv(t)
	running := make(chan struct{}, 4)
	h := e.newHost("vm-1", "root", waitSignal(running))
	start := time.Now()
	ex := e.run(serverexecs.Request{Command: "sleep 60", All: true, Timeout: time.Second}, newRecorder())
	if r := ex.Servers[0]; r.Error == nil || *r.Error != serverexecs.ErrorTimeout || !strings.Contains(*r.Message, "1s") {
		t.Errorf("the timed-out server = %+v", r)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the timeout took %s", d)
	}
	if *ex.EndReason != serverexecs.ReasonFinished || ex.TimeoutSeconds != 1 {
		t.Errorf("the command = %+v", ex)
	}
	<-running
	waitFor(t, func() bool { _, _, sig := h.got(); return slices.Contains(sig, "TERM") }, "the SIGTERM")

	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan serverexecs.Exec)
	go func() { done <- e.runAs(ctx, serverexecs.Request{Command: "sleep 60", All: true}, newRecorder()) }()
	<-running
	cancel()
	select {
	case ex = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled command didn't end")
	}
	if r := ex.Servers[0]; r.Error == nil || *r.Error != serverexecs.ErrorCancelled {
		t.Errorf("the cancelled server = %+v", r)
	}
	if *ex.EndReason != serverexecs.ReasonClientClosed {
		t.Errorf("the cancelled command ended with %s", *ex.EndReason)
	}
	got, err := e.s.Get(e.ctx, e.p, ex.ID)
	if err != nil || got.Status != serverexecs.StatusEnded || *got.Servers[0].Error != serverexecs.ErrorCancelled {
		t.Errorf("the stored cancelled command = %+v, %v", got, err)
	}
	events := e.events()
	if last := events[len(events)-1]; last.Action != audit.ServerExecEnded || !strings.Contains(string(last.Details), `"client_closed"`) {
		t.Errorf("the last event = %s %s", last.Action, last.Details)
	}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A server that doesn't answer is unreachable within the limit, and holds
// the others up no longer.
func TestUnreachable(t *testing.T) {
	e := newEnv(t)
	serverexecs.SetConnectLimit(e.s, 300*time.Millisecond)
	silent := e.newHost("silent", "root", exit("", "", 0))
	silent.SetMode(sshtest.Silent)
	e.newHost("vm-2", "root", exit("up\n", "", 0))
	start := time.Now()
	ex := e.run(serverexecs.Request{Command: "uptime", All: true}, newRecorder())
	if r := ex.Servers[0]; r.Error == nil || *r.Error != serverexecs.ErrorUnreachable || !strings.Contains(*r.Message, "300ms") {
		t.Errorf("the silent server = %+v, %v", r, r.Message)
	}
	if r := ex.Servers[1]; r.ExitCode == nil || *r.ExitCode != 0 {
		t.Errorf("the other server = %+v", r)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the command took %s", d)
	}
}

// No more than Parallel servers run the command at once; the others wait
// for their turn.
func TestParallel(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	cur, most := 0, 0
	full := make(chan struct{})
	a := func(sshtest.Exec, string) (uint32, bool) {
		mu.Lock()
		cur++
		most = max(most, cur)
		if cur == serverexecs.Parallel {
			close(full)
		}
		mu.Unlock()
		select {
		case <-full:
		case <-time.After(10 * time.Second):
		}
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
		return 0, true
	}
	for i := range serverexecs.Parallel + 2 {
		e.newHost("vm-"+string(rune('a'+i)), "root", a)
	}
	ex := e.run(serverexecs.Request{Command: "true", All: true}, newRecorder())
	if most != serverexecs.Parallel {
		t.Errorf("%d servers ran at once, want %d", most, serverexecs.Parallel)
	}
	for _, r := range ex.Servers {
		if r.ExitCode == nil || *r.ExitCode != 0 {
			t.Errorf("%s = %+v", r.Name, r)
		}
	}
}

// The permission comes first, and its denial is audited; then the
// project's setting; then the command, the servers and the variables.
func TestRefusals(t *testing.T) {
	e := newEnv(t)
	h := e.newHost("vm-1", "root", exit("", "", 0))
	operator := e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	_, err := e.s.Prepare(testworld.As(t.Context(), operator), e.p, serverexecs.Request{Command: "true", All: true})
	checkCode(t, "the operator", err, apperr.Forbidden, rbac.CodePermissionDenied)
	denied, err := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.p, ActionPrefix: "authz.denied", Outcome: audit.Denied}, "", 10)
	if err != nil || len(denied) != 1 || denied[0].Actor.ID != operator.ID || string(denied[0].Details) != `{"permission":"servers.exec"}` {
		t.Errorf("the denial's events = %+v, %v", denied, err)
	}

	for _, tt := range []struct {
		name string
		req  serverexecs.Request
		kind apperr.Kind
		code string
	}{
		{"an empty command", serverexecs.Request{Command: " ", All: true}, apperr.Validation, "validation_failed"},
		{"no servers", serverexecs.Request{Command: "true"}, apperr.Validation, "validation_failed"},
		{"servers and all", serverexecs.Request{Command: "true", All: true, ServerIDs: []string{h.server.ID}}, apperr.Validation, "validation_failed"},
		{"another server", serverexecs.Request{Command: "true", ServerIDs: []string{h.server.ID, "01a2787c-0000-7000-8000-000000000000"}}, apperr.NotFound, "server_not_found"},
		{"a long timeout", serverexecs.Request{Command: "true", All: true, Timeout: 2 * time.Hour}, apperr.Validation, "validation_failed"},
		{"a missing variable", serverexecs.Request{Command: "echo ${NOPE} ${TOKEN}", All: true}, apperr.Validation, variables.CodeMissing},
	} {
		_, err := e.s.Prepare(e.ctx, e.p, tt.req)
		checkCode(t, tt.name, err, tt.kind, tt.code)
	}
	// The shell's own, and the escape, aren't variables.
	p, err := e.s.Prepare(e.ctx, e.p, serverexecs.Request{Command: "echo $NOPE ${HOME} $${NOPE} ${NOPE:-x}", All: true})
	if err != nil {
		t.Errorf("the shell's own variables: %v", err)
	} else {
		p.Release()
	}

	set := func(v string) {
		if _, err := e.projects.Update(e.ctx, e.p, projects.Update{ServerExec: &v}); err != nil {
			t.Fatal(err)
		}
	}
	set("off")
	for _, noRoot := range []bool{false, true} {
		_, err := e.s.Prepare(e.ctx, e.p, serverexecs.Request{Command: "true", All: true, NoRoot: noRoot})
		checkCode(t, "off", err, apperr.Conflict, serverexecs.CodeDisabled)
		if ae, ok := errors.AsType[*apperr.Error](err); ok && (len(ae.Details) != 1 || ae.Details[0].Location != "server_exec" || ae.Details[0].Message != "off") {
			t.Errorf("off's details = %+v", ae.Details)
		}
	}
	set("reads")
	_, err = e.s.Prepare(e.ctx, e.p, serverexecs.Request{Command: "true", All: true})
	checkCode(t, "reads, as root", err, apperr.Conflict, serverexecs.CodeDisabled)
	ex := e.run(serverexecs.Request{Command: "true", All: true, NoRoot: true}, newRecorder())
	if r := ex.Servers[0]; r.ExitCode == nil || *r.ExitCode != 0 {
		t.Errorf("reads, with no_root = %+v", r)
	}
	set("on")
	if _, err := e.s.Prepare(e.ctx, e.p, serverexecs.Request{Command: "true", All: true}); err != nil {
		t.Errorf("on: %v", err)
	}
}

// A user without members.manage sees their own commands, and a holder of
// it everyone's.
func TestVisibility(t *testing.T) {
	e := newEnv(t)
	e.newHost("vm-1", "root", exit("", "", 0))
	maintainer := e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	asMaintainer := testworld.As(t.Context(), maintainer)
	mine := e.runAs(asMaintainer, serverexecs.Request{Command: "true", All: true}, newRecorder())
	owners := e.run(serverexecs.Request{Command: "false", All: true}, newRecorder())

	list, err := e.s.List(asMaintainer, e.p, serverexecs.Filter{}, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != mine.ID {
		t.Errorf("the maintainer's list = %+v, %v", list, err)
	}
	if _, err := e.s.List(asMaintainer, e.p, serverexecs.Filter{UserID: e.owner.ID}, "", 10); err == nil {
		t.Error("the maintainer listed the owner's commands")
	}
	_, err = e.s.Get(asMaintainer, e.p, owners.ID)
	checkCode(t, "the owner's command, as the maintainer", err, apperr.NotFound, "server_exec_not_found")
	list, err = e.s.List(e.ctx, e.p, serverexecs.Filter{}, "", 10)
	if err != nil || len(list) != 2 || list[0].ID != owners.ID || list[1].ID != mine.ID {
		t.Errorf("the owner's list = %+v, %v", list, err)
	}
	list, err = e.s.List(e.ctx, e.p, serverexecs.Filter{UserID: maintainer.ID}, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != mine.ID {
		t.Errorf("the owner's list of the maintainer's = %+v, %v", list, err)
	}
	if got, err := e.s.Get(e.ctx, e.p, mine.ID); err != nil || got.UserID != maintainer.ID {
		t.Errorf("the maintainer's command, as the owner = %+v, %v", got, err)
	}
}

// A restart ends the commands that it left running: master_restarted, by
// system, and each server without a result is cancelled.
func TestStart(t *testing.T) {
	e := newEnv(t)
	h := e.newHost("vm-1", "root", exit("", "", 0))
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if err := q.InsertServerExec(ctx, queries.InsertServerExecParams{ID: "01a2787c-0000-7000-8000-0000000000aa",
			ProjectID: e.p, UserID: e.owner.ID, Command: "sleep 600", TimeoutSeconds: 300, StartedAt: store.TimeToDB(time.Now())}); err != nil {
			return err
		}
		return q.InsertServerExecServer(ctx, queries.InsertServerExecServerParams{ProjectID: e.p,
			ExecID: "01a2787c-0000-7000-8000-0000000000aa", ServerID: &h.server.ID, ServerName: "vm-1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(e.ctx, e.p, "01a2787c-0000-7000-8000-0000000000aa")
	if err != nil || got.Status != serverexecs.StatusEnded || *got.EndReason != serverexecs.ReasonMasterRestarted ||
		*got.Servers[0].Error != serverexecs.ErrorCancelled {
		t.Errorf("after the restart = %+v, %v", got, err)
	}
	events := e.events()
	if len(events) != 1 || events[0].Action != audit.ServerExecEnded || events[0].Actor.Type != audit.ActorSystem {
		t.Errorf("the events = %+v", events)
	}
	if n, err := e.s.Prune(t.Context(), time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Errorf("Prune = %d, %v", n, err)
	}
}

// A custom check's command (ALR-04) runs as a command runs, on every
// server, with its variables, and its output masked; each server's result
// has its last line. Nothing is recorded. The project's server_exec setting,
// a missing variable and a short timeout are refused, as a command's are.
func TestCheck(t *testing.T) {
	e := newEnv(t)
	e.newHost("ok-1", "root", exit("checking\nall good\n", "", 0))
	e.newHost("bad-2", "root", exit("", "broken: "+secretValue+"\n", 2))
	req := serverexecs.Request{Command: "test -f /tmp/ok # ${TOKEN}", All: true, Timeout: 10 * time.Second}
	if err := e.s.ValidateCheck(t.Context(), e.p, req); err != nil {
		t.Fatal(err)
	}
	results, err := e.s.Check(t.Context(), e.p, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("the results are %+v", results)
	}
	bad, ok := results[0], results[1]
	if ok.Name != "ok-1" || ok.Failed() || ok.LastLine != "all good" {
		t.Errorf("ok-1's result: %+v", ok)
	}
	if bad.Name != "bad-2" || !bad.Failed() || *bad.ExitCode != 2 || bad.LastLine != "broken: [masked:TOKEN]" {
		t.Errorf("bad-2's result: %+v, %q", bad, bad.LastLine)
	}
	if list, _ := e.s.List(e.ctx, e.p, serverexecs.Filter{}, "", 10); len(list) != 0 {
		t.Errorf("a check recorded commands: %+v", list)
	}

	for name, c := range map[string]struct {
		req  serverexecs.Request
		code string
	}{
		"a missing variable": {serverexecs.Request{Command: "echo ${NOPE}", All: true, Timeout: time.Second}, "variables_missing"},
		"no timeout":         {serverexecs.Request{Command: "true", All: true}, "validation_failed"},
		"no servers":         {serverexecs.Request{Command: "true", Timeout: time.Second}, "validation_failed"},
	} {
		if err := e.s.ValidateCheck(t.Context(), e.p, c.req); !hasCode(err, c.code) {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
}

// hasCode reports whether err is an apperr.Error with the code.
func hasCode(err error, code string) bool {
	ae, ok := errors.AsType[*apperr.Error](err)
	return ok && ae.Code == code
}

// A platform variable of the platform playbooks (RES-10) doesn't exist for a
// command, nor for a custom check: a reference to it is refused with
// variables_missing, an optional one exports nothing, and the project's own
// of the same name is what the command gets.
func TestPlatformOnlyVariables(t *testing.T) {
	e := newEnv(t)
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.vars)
	const platformValue = "the platform playbooks' token"
	if _, err := platform.Create(testworld.As(t.Context(), e.w.User(t, rbac.AdminRole)), platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_TOKEN", Secret: true, Value: secret.FromString(platformValue)},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	h := e.newHost("vm-1", "root", exit("ok\n", "", 0))
	_, err := e.s.Prepare(e.ctx, e.p, serverexecs.Request{Command: "echo ${PP_TOKEN}", All: true})
	checkCode(t, "a command that references it", err, apperr.Validation, "variables_missing")
	err = e.s.ValidateCheck(t.Context(), e.p, serverexecs.Request{Command: "echo ${PP_TOKEN}", All: true, Timeout: time.Second})
	checkCode(t, "a custom check that references it", err, apperr.Validation, "variables_missing")

	e.run(serverexecs.Request{Command: "echo ${PP_TOKEN:-none}", All: true}, newRecorder())
	if _, err := e.vars.Create(e.ctx, e.p, variables.NewVariable{
		Name: "PP_TOKEN", Secret: true, Value: secret.FromString("the project's-own-token"),
	}); err != nil {
		t.Fatal(err)
	}
	e.run(serverexecs.Request{Command: "echo ${PP_TOKEN}", All: true}, newRecorder())
	_, scripts, _ := h.got()
	want := []string{
		"{\necho ${PP_TOKEN:-none}\n} </dev/null\n",
		"export PP_TOKEN='the project'\\''s-own-token'\n{\necho ${PP_TOKEN}\n} </dev/null\n",
	}
	if !slices.Equal(scripts, want) {
		t.Errorf("the scripts are %q, want %q", scripts, want)
	}
	for _, script := range scripts {
		if strings.Contains(script, platformValue) {
			t.Errorf("a script holds the platform's value: %q", script)
		}
	}
}

// A command's output can't tell whoever runs it how much of a platform
// playbooks' secret they guessed (#247's review): the project's mask set
// doesn't hold it, so its streaming redactor never holds back a prefix of
// it, which the 16 KiB lines would have shown as a line that comes late. A
// secret of the project's own still is masked, as ever.
//
// Each probe is compared with the same probe against the set from before the
// platform's secret existed: the project's own SSH key is in the set too, and
// its lines, which change with the IDs of the day, may start with any
// character, as one did with "Z" on 2026-12-25.
func TestNoPrefixOracle(t *testing.T) {
	e := newEnv(t)
	before, err := e.vars.MaskSet(t.Context(), e.p)
	if err != nil {
		t.Fatal(err)
	}
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.vars)
	const token = "Xq7Lm2Pz9Rt4Vw8Ka1Bc3De5Fg6Hj0Nk" //nolint:gosec // G101: a test's value.
	if _, err := platform.Create(testworld.As(t.Context(), e.w.User(t, rbac.AdminRole)), platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "HCLOUD_TOKEN", Secret: true, Value: secret.FromString(token)},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	set, err := e.vars.MaskSet(t.Context(), e.p)
	if err != nil {
		t.Fatal(err)
	}
	for _, guess := range []string{"X", "Xq7Lm", token[:len(token)-1], "Z"} {
		if early, want := serverexecs.Probe(set, guess), serverexecs.Probe(before, guess); early != want {
			t.Errorf("a probe of %q: %d lines before the line ended, want %d as without the platform's secret: the redactor held it back", guess, early, want)
		}
	}
	if early := serverexecs.Probe(set, token[:len(token)-1]); early != 1 {
		t.Errorf("a probe of all but the platform's secret's last character: %d lines before the line ended, want 1", early)
	}
	if got := set.MaskString(token); got != token {
		t.Errorf("the project's set masks the platform playbooks' secret: %q", got)
	}
	// The project's own secret, for contrast, is held back, and masked.
	if early := serverexecs.Probe(set, secretValue[:4]); early != 0 {
		t.Errorf("a prefix of the project's own TOKEN wasn't held back: %d lines", early)
	}
}
