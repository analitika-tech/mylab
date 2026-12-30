package playbookruns_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/extravars"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/runner"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// ping is the playbook of the tests.
const ping = "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"

// fakeExecutor is the runner of the tests. Each run waits until the test
// ends it with its result, or until it's cancelled, as the runner kills
// a cancelled run. With queue set, a run waits for the test to start it
// first, as for a free uid.
type fakeExecutor struct {
	// unavailable is what Check returns.
	unavailable error
	queue       bool
	// runs gets each run as it's executed.
	runs chan *fakeRun
}

func (e *fakeExecutor) Check() error { return e.unavailable }

func (e *fakeExecutor) Run(ctx context.Context, job runner.Job, out io.Writer) runner.Result {
	r := &fakeRun{job: job, out: out, ctx: ctx, result: make(chan runner.Result, 1), done: make(chan struct{})}
	if e.queue {
		r.start = make(chan struct{})
	}
	defer close(r.done)
	e.runs <- r
	stopped := func() runner.Result {
		res := runner.Result{ExitCode: -1, Cancelled: true}
		if errors.Is(context.Cause(ctx), runner.ErrShuttingDown) {
			res.Err = runner.ErrShuttingDown
		}
		return res
	}
	if r.start != nil {
		select {
		case <-r.start:
		case <-ctx.Done():
			return stopped()
		}
	}
	job.Started()
	select {
	case res := <-r.result:
		return res
	case <-ctx.Done():
		return stopped()
	}
}

// fakeRun is a run that the fake executor executes.
type fakeRun struct {
	job    runner.Job
	out    io.Writer
	ctx    context.Context
	start  chan struct{}
	result chan runner.Result
	done   chan struct{}
}

// write writes the text to the run's output.
func (r *fakeRun) write(t *testing.T, text string) {
	t.Helper()
	if _, err := io.WriteString(r.out, text); err != nil {
		t.Fatalf("writing the output: %v", err)
	}
}

// end ends the run with the result, and waits until Run has returned.
func (r *fakeRun) end(res runner.Result) {
	r.result <- res
	<-r.done
}

// stopped reports whether the run's context was cancelled, as the runner
// kills the processes of a run whose context is.
func (r *fakeRun) stopped() bool {
	select {
	case <-r.done:
		return r.ctx.Err() != nil
	case <-time.After(10 * time.Second):
		return false
	}
}

// published records the runs that the service publishes, once their
// transactions commit.
type published struct {
	mu   sync.Mutex
	runs []playbookruns.Run
}

func (p *published) Updated(ctx context.Context, r playbookruns.Run) error {
	return store.AfterCommit(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.runs = append(p.runs, r)
	})
}

// statuses returns the statuses of the run with the ID, as it was
// published, in order.
func (p *published) statuses(id string) []playbookruns.Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	var s []playbookruns.Status
	for _, r := range p.runs {
		if r.ID == id {
			s = append(s, r.Status)
		}
	}
	return s
}

// clock is the tests' clock, which each call of Now advances by a second.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Second)
	return c.now
}

// env is a project with an SSH key and two servers, db and web, on hosts
// of their own, and the playbook ping, whose owner starts runs.
type env struct {
	t         *testing.T
	w         *testworld.World
	s         *playbookruns.Service
	exec      *fakeExecutor
	events    *published
	projects  *projects.Service
	playbooks *playbooks.Service
	platform  *platformplaybooks.Service
	servers   *servers.Service
	keys      *sshkeys.Service
	variables *variables.Service
	builtins  *builtins.Registry
	hooks     *hooks
	owner     users.User
	// ctx is the owner's.
	ctx context.Context
	p   string
	key sshkeys.Key
	pub ssh.PublicKey
	pb  playbooks.Playbook
	// db and web are the servers, and webHost web's host.
	db, web servers.Server
	webHost *sshtest.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	pbs := playbooks.New(w.DB, w.RBAC, vars, w.Audit)
	e := &env{
		t: t, w: w, projects: prj, playbooks: pbs, servers: srv, keys: keys, variables: vars,
		platform: platformplaybooks.New(w.DB, w.RBAC, w.Audit),
		exec:     &fakeExecutor{runs: make(chan *fakeRun, 64)},
		events:   &published{},
		hooks:    &hooks{},
	}
	e.builtins = testBuiltins(t, e.hooks)
	e.s = e.newService()
	e.owner = w.User(t)
	e.ctx = testworld.As(t.Context(), e.owner)
	e.p = w.Project(t, e.owner)
	e.key, e.pub = e.newKey(e.p)
	e.web, e.webHost = e.newServer(e.p, "web")
	e.db, _ = e.newServer(e.p, "db")
	e.pb = e.newPlaybook(e.p, "Ping", ping)
	return e
}

// newService returns a service of the runs in the world, with the env's
// executor and publisher, as after a restart. It stops when the test ends,
// before the database closes.
func (e *env) newService() *playbookruns.Service {
	s := playbookruns.New(playbookruns.Deps{
		DB:                e.w.DB,
		RBAC:              e.w.RBAC,
		Projects:          e.projects,
		Playbooks:         e.playbooks,
		PlatformPlaybooks: e.platform,
		Servers:           e.servers,
		SSHKeys:           e.keys,
		Variables:         e.variables,
		Audit:             e.w.Audit,
		Builtins:          e.builtins,
		Executor:          e.exec,
		Publisher:         e.events,
		Log:               testLog(e.t),
	}, playbookruns.Config{MaxDuration: 2 * time.Hour, Retention: 90 * 24 * time.Hour})
	playbookruns.SetNow(s, (&clock{now: store.TimeFromDB(1_767_225_600_000)}).Now)
	e.t.Cleanup(func() {
		if err := s.Stop(context.Background()); err != nil {
			e.t.Error(err)
		}
	})
	return s
}

// newKey generates an SSH key in the project, as its owner.
func (e *env) newKey(projectID string) (sshkeys.Key, ssh.PublicKey) {
	e.t.Helper()
	k, err := e.keys.Create(e.ctx, projectID, sshkeys.NewKey{Name: fmt.Sprintf("key-%d", len(projectID)), Generate: true})
	if err != nil {
		e.t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		e.t.Fatal(err)
	}
	return k, pub
}

// newServer creates a server in the env's project, with the name, on a host
// of its own.
func (e *env) newServer(projectID, name string) (servers.Server, *sshtest.Server) {
	e.t.Helper()
	h := sshtest.Start(e.t)
	h.Authorize("root", e.pub)
	s, err := e.servers.Create(e.ctx, projectID, servers.NewServer{
		Name:       name,
		Connection: servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: e.key.ID},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return s, h
}

// newPlaybook creates a playbook in the project, as the owner.
func (e *env) newPlaybook(projectID, name, content string) playbooks.Playbook {
	e.t.Helper()
	pb, err := e.playbooks.Create(e.ctx, projectID, playbooks.NewPlaybook{Name: name, Content: content})
	if err != nil {
		e.t.Fatal(err)
	}
	return pb
}

// start starts a run of the env's playbook as the owner, with nr's other
// fields, and returns it, and its fake run, which the executor got.
func (e *env) start(nr playbookruns.NewRun) (playbookruns.Run, *fakeRun) {
	e.t.Helper()
	if nr.PlaybookID == "" && nr.PlatformPlaybookID == "" && nr.Builtin == "" {
		nr.PlaybookID = e.pb.ID
	}
	r, err := e.s.Create(e.ctx, e.p, nr)
	if err != nil {
		e.t.Fatalf("Create = %v", err)
	}
	select {
	case fr := <-e.exec.runs:
		return r, fr
	case <-time.After(10 * time.Second):
		e.t.Fatal("the executor got no run")
		return r, nil
	}
}

// get returns the run with the ID, as the owner gets it.
func (e *env) get(id string) playbookruns.Run {
	e.t.Helper()
	r, err := e.s.Get(e.ctx, e.p, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// text returns the run's stored output.
func (e *env) text(id string) string {
	e.t.Helper()
	out, err := e.s.Output(e.ctx, e.p, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var b strings.Builder
	if err := out.WriteText(e.ctx, &b); err != nil {
		e.t.Fatal(err)
	}
	return b.String()
}

// auditLines returns the project's playbook_run.* events, newest first,
// each as a line: the action, by whom, about which run, and the details.
func (e *env) auditLines(projectID string) []string {
	e.t.Helper()
	entries, err := e.w.Audit.List(e.t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "playbook_run."}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	var lines []string
	for _, en := range entries {
		var v any
		if err := json.Unmarshal(en.Details, &v); err != nil {
			e.t.Fatal(err)
		}
		canonical, _ := json.Marshal(v)
		lines = append(lines, fmt.Sprintf("%s by %s:%s on %s:%s %s", en.Action, en.Actor.Type, en.Actor.ID,
			en.TargetType, en.TargetID, canonical))
	}
	return lines
}

// checkCode fails the test unless err is an application error of the kind
// with the code, and the details, each as "location: message".
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s = %v, want a %v error %s", what, err, kind, code)
		return
	}
	if details == nil {
		return
	}
	got := []string{}
	for _, d := range e.Details {
		got = append(got, d.Location+": "+d.Message)
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s has the details %q, want %q", what, got, details)
	}
}

// A run is created queued, with a copy of the playbook, and executes in the
// background: running once it has a uid, then succeeded. Each change is
// published, and the start and the end recorded.
func TestRun(t *testing.T) {
	e := newEnv(t)
	e.exec.queue = true
	r, fr := e.start(playbookruns.NewRun{ExtraVars: []byte(`{"version": 12345678901234567890, "app": {"x": 1}}`)})

	want := playbookruns.Run{
		ID:        r.ID,
		ProjectID: e.p,
		Playbook: playbookruns.PlaybookRef{
			ID: e.pb.ID, Name: "Ping", Version: 1, ContentHash: e.pb.ContentHash,
		},
		Content:       ping,
		Mode:          runner.ModeRun,
		Status:        playbookruns.Queued,
		ServerIDs:     []string{e.db.ID, e.web.ID},
		ExtraVarKeys:  []string{"app", "version"},
		VariablesUsed: []playbookruns.VariableUsed{},
		Timeout:       2 * time.Hour,
		CreatedAt:     r.CreatedAt,
		CreatedBy:     e.owner.ID,
	}
	if got, _ := json.Marshal(r); string(got) != string(must(json.Marshal(want))) {
		t.Errorf("the new run is %s\nwant %s", got, must(json.Marshal(want)))
	}

	// The job: every server, no limit, their key, and the extra vars, with
	// their numbers as they were sent, as data alone (RUN-12), and
	// mylab_vars, empty, as the playbook references no variable.
	job := fr.job
	if job.RunID != r.ID || job.ProjectID != e.p || job.Mode != runner.ModeRun || job.Playbook != ping ||
		job.Timeout != 2*time.Hour || len(job.Targets) != 2 || job.Targets[0].ID != e.db.ID || job.Limit != nil ||
		len(job.Keys) != 1 || len(job.Keys[e.key.ID].Reveal()) == 0 ||
		string(job.ExtraVars.Reveal()) != literalExtraVarsFile(t, `{"app": {"x": 1}, "version": 12345678901234567890}`) {
		t.Errorf("the job is %+v, with the extra vars %q", job, job.ExtraVars.Reveal())
	}
	if got := e.get(r.ID).Status; got != playbookruns.Queued {
		t.Errorf("before it has a uid, the run is %s, want queued", got)
	}
	close(fr.start)
	fr.write(t, "PLAY [all] ***\n")
	time.Sleep(10 * time.Millisecond)
	if got := e.get(r.ID); got.Status != playbookruns.Running || got.StartedAt.IsZero() {
		t.Errorf("once it has a uid, the run is %s, started at %v; want running", got.Status, got.StartedAt)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	got := e.get(r.ID)
	if got.Status != playbookruns.Succeeded || got.ExitCode == nil || *got.ExitCode != 0 || got.Error != nil ||
		got.FinishedAt.IsZero() || got.OutputBytes != int64(len("PLAY [all] ***\n")) || got.OutputTruncated {
		t.Errorf("the finished run is %+v; want succeeded, with exit code 0", got)
	}
	if text := e.text(r.ID); text != "PLAY [all] ***\n" {
		t.Errorf("the output is %q", text)
	}
	if s := e.events.statuses(r.ID); !slices.Equal(s, []playbookruns.Status{"queued", "running", "succeeded"}) {
		t.Errorf("the published statuses are %v, want queued, running, succeeded", s)
	}
	// The secrets that the job had are wiped.
	if len(job.Keys[e.key.ID].Reveal()) != 0 || len(job.ExtraVars.Reveal()) != 0 {
		t.Error("the job's private key and extra vars weren't wiped")
	}

	duration := got.FinishedAt.Sub(got.StartedAt).Milliseconds()
	lines := e.auditLines(e.p)
	wantLines := []string{
		fmt.Sprintf(`playbook_run.finished by system: on playbook_run:%s {"duration_ms":%d,"exit_code":0,"status":"succeeded"}`,
			r.ID, duration),
		fmt.Sprintf(`playbook_run.started by user:%s on playbook_run:%s {"extra_var_keys":["app","version"],"mode":"run",`+
			`"playbook_id":%q,"playbook_name":"Ping","playbook_version":1,"server_ids":[%q,%q],"variables":[]}`,
			e.owner.ID, r.ID, e.pb.ID, e.db.ID, e.web.ID),
	}
	if !slices.Equal(lines, wantLines) {
		t.Errorf("the audit events are\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(wantLines, "\n"))
	}
}

// testLog returns a logger that writes to the test's log.
func testLog(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// literalExtraVarsFile returns the extra-vars file that EncodeLiteral writes
// for the extra vars and the variables, as extraVarsFile takes them: a
// declaring platform playbook's run's (RES-10).
func literalExtraVarsFile(t *testing.T, extra string, vars ...string) string {
	t.Helper()
	object, err := extravars.Decode([]byte(extra))
	if err != nil {
		t.Fatal(err)
	}
	var vs []extravars.Variable
	for i := 0; i+1 < len(vars); i += 2 {
		vs = append(vs, extravars.Variable{Name: vars[i], Value: secret.FromString(vars[i+1])})
	}
	file, err := extravars.EncodeLiteral(object, vs)
	if err != nil {
		t.Fatal(err)
	}
	return string(file.Reveal())
}

// extraVarsFile returns the extra-vars file that package extravars writes
// for the extra vars extra, a JSON object, and the variables, given as
// names and values in turn: its own tests check the file's layout.
func extraVarsFile(t *testing.T, extra string, vars ...string) string {
	t.Helper()
	object, err := extravars.Decode([]byte(extra))
	if err != nil {
		t.Fatal(err)
	}
	var vs []extravars.Variable
	for i := 0; i+1 < len(vars); i += 2 {
		vs = append(vs, extravars.Variable{Name: vars[i], Value: secret.FromString(vars[i+1])})
	}
	file, err := extravars.Encode(object, vs)
	if err != nil {
		t.Fatal(err)
	}
	return string(file.Reveal())
}

// How a run ends sets its status, its exit code and its error.
func TestOutcomes(t *testing.T) {
	e := newEnv(t)
	ptr := func(n int) *int { return &n }
	for _, tt := range []struct {
		name     string
		res      runner.Result
		status   playbookruns.Status
		exitCode *int
		code     string
	}{
		{"exit 0", runner.Result{ExitCode: 0}, playbookruns.Succeeded, ptr(0), ""},
		{"exit 2", runner.Result{ExitCode: 2}, playbookruns.Failed, ptr(2), playbookruns.ErrorAnsibleFailed},
		{"timed out", runner.Result{ExitCode: -1, TimedOut: true}, playbookruns.Failed, nil, playbookruns.ErrorTimeout},
		{"runner error", runner.Result{ExitCode: -1, Err: errors.New("prepare the workspace: no space left")},
			playbookruns.Failed, nil, playbookruns.ErrorRunnerError},
		{"shutdown", runner.Result{ExitCode: -1, Cancelled: true, Err: runner.ErrShuttingDown},
			playbookruns.Failed, nil, playbookruns.ErrorMasterRestarted},
	} {
		r, fr := e.start(playbookruns.NewRun{})
		fr.write(t, "some output")
		fr.end(tt.res)
		playbookruns.Wait(e.s)
		got := e.get(r.ID)
		code := ""
		if got.Error != nil {
			code = got.Error.Code
			if got.Error.Message == "" {
				t.Errorf("%s: the error has no message", tt.name)
			}
		}
		if got.Status != tt.status || code != tt.code || (got.ExitCode == nil) != (tt.exitCode == nil) ||
			got.ExitCode != nil && *got.ExitCode != *tt.exitCode {
			t.Errorf("%s: the run is %s, exit code %v, error %+v; want %s, %v, %q", tt.name, got.Status, got.ExitCode,
				got.Error, tt.status, tt.exitCode, tt.code)
		}
		wantText := "some output"
		if tt.code == playbookruns.ErrorMasterRestarted {
			wantText += "\n" + playbookruns.InterruptedLine + "\n"
		}
		if text := e.text(r.ID); text != wantText || got.OutputBytes != int64(len(wantText)) {
			t.Errorf("%s: the output is %q, of %d bytes; want %q", tt.name, text, got.OutputBytes, wantText)
		}
	}
}

// The checks of a run come in their order, each before the run is created.
func TestCreateRefuses(t *testing.T) {
	e := newEnv(t)
	// Another project, without servers, and with a playbook.
	other := e.w.Project(t, e.owner)
	theirs := e.newPlaybook(other, "Theirs", ping)
	// A saved playbook that no longer passes the validation.
	stale := e.newPlaybook(e.p, "Stale", ping)
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		content := "- hosts: localhost\n  tasks: []\n"
		sum := sha256.Sum256([]byte(content))
		_, err := q.UpdatePlaybook(ctx, queries.UpdatePlaybookParams{
			ProjectID: e.p, ID: stale.ID, Name: stale.Name, Content: content, ContentHash: hex.EncodeToString(sum[:]),
			Version: 2, UpdatedBy: e.owner.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// web's host presents another key, which a ping records as pending.
	e.webHost.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	if _, err := e.servers.Ping(e.ctx, e.p, e.web.ID); err != nil {
		t.Fatal(err)
	}

	create := func(nr playbookruns.NewRun) error {
		_, err := e.s.Create(e.ctx, e.p, nr)
		return err
	}
	err = create(playbookruns.NewRun{PlaybookID: theirs.ID, Timeout: time.Second})
	checkCode(t, "another project's playbook", err, apperr.NotFound, "playbook_not_found",
		"body.playbook_id: isn't a playbook of the project")
	err = create(playbookruns.NewRun{PlaybookID: "not-an-id"})
	checkCode(t, "a playbook that doesn't exist", err, apperr.NotFound, "playbook_not_found")
	err = create(playbookruns.NewRun{PlaybookID: stale.ID, ServerIDs: []string{"nope"}})
	checkCode(t, "a playbook that the validation refuses", err, apperr.Validation, "playbook_invalid")
	_, err = e.s.Create(e.ctx, other, playbookruns.NewRun{PlaybookID: theirs.ID, Timeout: time.Second})
	checkCode(t, "a project without servers", err, apperr.Validation, "no_servers")
	err = create(playbookruns.NewRun{PlaybookID: e.pb.ID, ServerIDs: []string{e.db.ID, "nope", e.web.ID, theirs.ID},
		Timeout: time.Second})
	checkCode(t, "servers that the project doesn't have", err, apperr.Validation, "unknown_servers",
		"body.server_ids[1]: isn't a server of the project", "body.server_ids[3]: isn't a server of the project")
	err = create(playbookruns.NewRun{PlaybookID: e.pb.ID, Timeout: time.Second})
	checkCode(t, "a server with a pending host key", err, apperr.Conflict, "host_key_pending",
		"servers[0].id: "+e.web.ID, "servers[0].name: web")
	// Without web, the inputs are checked, all at once.
	err = create(playbookruns.NewRun{
		PlaybookID: e.pb.ID, ServerIDs: []string{e.db.ID}, Mode: "apply", ExtraVars: []byte(`["a"]`),
		Timeout: 59 * time.Second,
	})
	checkCode(t, "invalid inputs", err, apperr.Validation, "validation_failed",
		"body.mode: is neither run nor check", "body.extra_vars: isn't a JSON object",
		"body.timeout_seconds: isn't from 60 to 7200 seconds, the master's longest")
	big := []byte(`{"a": "` + strings.Repeat("x", playbookruns.MaxExtraVarsBytes) + `"}`)
	for _, nr := range []playbookruns.NewRun{
		{ExtraVars: big},
		{ExtraVars: []byte(`null`)},
		{Timeout: 2*time.Hour + time.Second},
	} {
		nr.PlaybookID, nr.ServerIDs = e.pb.ID, []string{e.db.ID}
		checkCode(t, fmt.Sprintf("the inputs %.40s, %v", nr.ExtraVars, nr.Timeout), create(nr), apperr.Validation,
			"validation_failed")
	}
	e.exec.unavailable = runner.ErrUnavailable
	err = create(playbookruns.NewRun{PlaybookID: e.pb.ID, ServerIDs: []string{e.db.ID}})
	checkCode(t, "a runner that can't run playbooks", err, apperr.Unavailable, "runner_unavailable")

	// Permissions: a viewer may not, an outsider doesn't see the project.
	viewer, outsider := e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	_, err = e.s.Create(testworld.As(t.Context(), viewer), e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	checkCode(t, "a viewer's run", err, apperr.Forbidden, "permission_denied")
	_, err = e.s.Create(testworld.As(t.Context(), outsider), e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	checkCode(t, "an outsider's run", err, apperr.NotFound, "project_not_found")

	// Nothing was created, recorded or published.
	if runs, err := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); err != nil || len(runs) != 0 {
		t.Errorf("the project has the runs %+v, %v; want none", runs, err)
	}
	if lines := e.auditLines(e.p); len(lines) != 0 {
		t.Errorf("the refused runs recorded %q", lines)
	}

	// With server_ids, the run is limited to them, by name, each once.
	e.exec.unavailable = nil
	r, fr := e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID, e.db.ID}, Mode: runner.ModeCheck,
		Timeout: time.Minute})
	if !slices.Equal(r.ServerIDs, []string{e.db.ID}) || r.Mode != runner.ModeCheck || r.Timeout != time.Minute ||
		!slices.Equal(fr.job.Limit, []string{"db"}) || len(fr.job.Targets) != 2 || fr.job.Mode != runner.ModeCheck {
		t.Errorf("the run limited to db is %+v, with the job %+v", r, fr.job)
	}
}

// localPing is a platform playbook that runs on the master alone, with no
// variable.
const localPing = "- hosts: localhost\n  gather_facts: false\n  tasks:\n    - ansible.builtin.ping:\n"

// A project runs one run of each playbook at a time, however many start at
// once (P22, RUN-09): a project's playbook, a platform playbook and a
// built-in each run beside the others, and a second run of any of them is
// refused, naming the first. The same platform playbook runs in two
// projects at once.
func TestOneRunPerPlaybook(t *testing.T) {
	e := newEnv(t)
	first, fr := e.start(playbookruns.NewRun{})
	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	checkCode(t, "a second run", err, apperr.Conflict, "run_in_progress", "run_id: "+first.ID)
	if !strings.Contains(err.Error(), "this playbook has a run queued or running in the project") {
		t.Errorf("a second run's error says %q", err)
	}

	other := e.newPlaybook(e.p, "Other", ping)
	_, fo := e.start(playbookruns.NewRun{PlaybookID: other.ID})
	demo, fd := e.start(playbookruns.NewRun{Builtin: "demo"})
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{Builtin: "demo"})
	checkCode(t, "a second run of demo", err, apperr.Conflict, "run_in_progress", "run_id: "+demo.ID)
	pb, _ := e.newPlatformPlaybook("On the master", localPing)
	platform, fp := e.start(playbookruns.NewRun{PlatformPlaybookID: pb.ID})
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: pb.ID})
	checkCode(t, "a second run of the platform playbook", err, apperr.Conflict, "run_in_progress", "run_id: "+platform.ID)
	second := e.w.Project(t, e.owner)
	if _, err := e.s.Create(e.ctx, second, playbookruns.NewRun{PlatformPlaybookID: pb.ID}); err != nil {
		t.Fatalf("the platform playbook in another project at once = %v", err)
	}
	fs := <-e.exec.runs
	active, err := e.w.DB.Read().ActivePlaybookRunIDs(e.ctx, e.p)
	if err != nil || len(active) != 4 {
		t.Errorf("the project has %d active runs, %v; want 4", len(active), err)
	}
	for _, r := range []*fakeRun{fr, fo, fd, fp, fs} {
		r.end(runner.Result{ExitCode: 0})
	}
	playbookruns.Wait(e.s)

	const n = 10
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created []string
		refused int
	)
	for range n {
		wg.Go(func() {
			r, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				created = append(created, r.ID)
				return
			}
			if e, ok := errors.AsType[*apperr.Error](err); ok && e.Code == "run_in_progress" {
				refused++
				return
			}
			t.Errorf("a concurrent start = %v", err)
		})
	}
	wg.Wait()
	if len(created) != 1 || refused != n-1 {
		t.Fatalf("of %d concurrent starts, %d created a run and %d were refused; want 1 and %d", n, len(created),
			refused, n-1)
	}
	(<-e.exec.runs).end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	runs, err := e.s.List(e.ctx, e.p, playbookruns.Filter{PlaybookID: e.pb.ID}, "", 10)
	if err != nil || len(runs) != 2 || runs[0].ID != created[0] {
		t.Errorf("the playbook's runs are %d, %v; want the 2 created", len(runs), err)
	}
}

// The indexes of the active runs refuse a second active run of a playbook
// in a project, which two starts that race past the start's check would
// make: a project's playbook's, a platform playbook's and a built-in's
// (RUN-09). A platform playbook's and a built-in's in another project are
// allowed.
func TestActiveRunIndexes(t *testing.T) {
	e := newEnv(t)
	second := e.w.Project(t, e.owner)
	pb, _ := e.newPlatformPlaybook("On the master", localPing)
	for _, nr := range []playbookruns.NewRun{{PlaybookID: e.pb.ID}, {PlatformPlaybookID: pb.ID}, {Builtin: "demo"}} {
		r, fr := e.start(nr)
		row, err := e.w.DB.Read().GetPlaybookRun(e.ctx, queries.GetPlaybookRunParams{ProjectID: e.p, ID: r.ID})
		if err != nil {
			t.Fatal(err)
		}
		insert := func(id, projectID string) error {
			return e.w.DB.WriteTx(e.ctx, func(ctx context.Context, q *queries.Queries) error {
				_, err := q.CreatePlaybookRun(ctx, queries.CreatePlaybookRunParams{
					ID: id, ProjectID: projectID, PlaybookID: row.PlaybookID, PlatformPlaybookID: row.PlatformPlaybookID,
					BuiltinKey: row.BuiltinKey, PlaybookName: row.PlaybookName, PlaybookVersion: row.PlaybookVersion,
					PlaybookContent: row.PlaybookContent, PlaybookContentHash: row.PlaybookContentHash, Mode: row.Mode,
					ServerIDs: row.ServerIDs, ExtraVarKeys: row.ExtraVarKeys, VariablesUsed: row.VariablesUsed,
					TimeoutSeconds: row.TimeoutSeconds, CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy,
				})
				return err
			})
		}
		if err := insert(r.ID+"-again", e.p); err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			t.Errorf("a second active run of %+v = %v, want a unique constraint's error", nr, err)
		}
		if nr.PlaybookID == "" {
			if err := insert(r.ID+"-elsewhere", second); err != nil {
				t.Errorf("an active run of %+v in another project = %v", nr, err)
			}
		}
		fr.end(runner.Result{ExitCode: 0})
		playbookruns.Wait(e.s)
	}
}

// Cancelling a running run sets who cancelled it, and stops it; one that's
// queued is cancelled at once. A finished run can't be cancelled.
func TestCancel(t *testing.T) {
	e := newEnv(t)
	operator := e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	asOperator := testworld.As(t.Context(), operator)

	r, fr := e.start(playbookruns.NewRun{})
	time.Sleep(10 * time.Millisecond)
	got, err := e.s.Cancel(asOperator, e.p, r.ID)
	if err != nil || got.Status != playbookruns.Running || got.CancelledBy != operator.ID {
		t.Errorf("Cancel of a running run = %s, cancelled by %q, %v; want running, by the operator", got.Status,
			got.CancelledBy, err)
	}
	if !fr.stopped() {
		t.Fatal("the cancelled run wasn't stopped")
	}
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Status != playbookruns.Cancelled || got.CancelledBy != operator.ID ||
		got.Error != nil || got.FinishedAt.IsZero() {
		t.Errorf("the cancelled run is %+v; want cancelled, by the operator", got)
	}
	_, err = e.s.Cancel(asOperator, e.p, r.ID)
	checkCode(t, "Cancel of a cancelled run", err, apperr.Conflict, "run_finished")
	if s := e.events.statuses(r.ID); !slices.Equal(s, []playbookruns.Status{"queued", "running", "running", "cancelled"}) {
		t.Errorf("the published statuses are %v", s)
	}

	// A queued run.
	e.exec.queue = true
	q, fq := e.start(playbookruns.NewRun{})
	got, err = e.s.Cancel(asOperator, e.p, q.ID)
	if err != nil || got.Status != playbookruns.Cancelled || got.FinishedAt.IsZero() || !got.StartedAt.IsZero() {
		t.Errorf("Cancel of a queued run = %+v, %v; want cancelled at once", got, err)
	}
	if !fq.stopped() {
		t.Fatal("the cancelled queued run wasn't stopped")
	}
	playbookruns.Wait(e.s)
	if got := e.get(q.ID); got.Status != playbookruns.Cancelled || !got.StartedAt.IsZero() {
		t.Errorf("the run cancelled while queued is %+v", got)
	}

	lines := e.auditLines(e.p)
	if len(lines) != 6 ||
		!strings.HasPrefix(lines[0], "playbook_run.finished by user:"+operator.ID+" on playbook_run:"+q.ID+
			` {"duration_ms":0,"exit_code":null,"status":"cancelled"}`) ||
		lines[1] != "playbook_run.cancelled by user:"+operator.ID+" on playbook_run:"+q.ID+` {"status":"queued"}` ||
		!strings.HasPrefix(lines[3], "playbook_run.finished by system: on playbook_run:"+r.ID) ||
		!strings.HasSuffix(lines[3], `"exit_code":null,"status":"cancelled"}`) ||
		lines[4] != "playbook_run.cancelled by user:"+operator.ID+" on playbook_run:"+r.ID+` {"status":"running"}` {
		t.Errorf("the audit events are\n%s", strings.Join(lines, "\n"))
	}

	// A viewer may not cancel; nor may anyone cancel a run of another
	// project through this one.
	viewer := e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	e.exec.queue = false
	r, fr = e.start(playbookruns.NewRun{})
	_, err = e.s.Cancel(testworld.As(t.Context(), viewer), e.p, r.ID)
	checkCode(t, "a viewer's Cancel", err, apperr.Forbidden, "permission_denied")
	other := e.w.Project(t, e.owner)
	_, err = e.s.Cancel(e.ctx, other, r.ID)
	checkCode(t, "Cancel through another project", err, apperr.NotFound, "run_not_found")
	fr.end(runner.Result{ExitCode: 0})
}

// When the output can't be stored, the run is stopped, and fails.
func TestOutputPersistFails(t *testing.T) {
	e := newEnv(t)
	playbookruns.SetAppendHook(e.s, func(c output.Chunk) error {
		if c.Seq == 3 {
			return errors.New("disk I/O error")
		}
		return nil
	})
	r, fr := e.start(playbookruns.NewRun{})
	for i := range 3 {
		fr.write(t, strings.Repeat("abc"[i:i+1], output.MaxChunkBytes))
	}
	if !fr.stopped() {
		t.Fatal("the run whose output can't be stored wasn't stopped")
	}
	playbookruns.Wait(e.s)
	got := e.get(r.ID)
	if got.Status != playbookruns.Failed || got.Error == nil || got.Error.Code != playbookruns.ErrorOutputPersistFailed ||
		got.OutputBytes != 2*output.MaxChunkBytes {
		t.Errorf("the run is %s, %+v, with %d bytes of output; want failed, output_persist_failed, 2 chunks",
			got.Status, got.Error, got.OutputBytes)
	}
}

// The output is masked with the project's secrets before it's stored,
// plain and in base64, as {{ ('xy' ~ mylab_vars.DB_PASSWORD) | b64encode }}
// prints it, however the writes split them.
func TestMasked(t *testing.T) {
	e := newEnv(t)
	if _, err := e.variables.Create(e.ctx, e.p, variables.NewVariable{
		Name: "DB_PASSWORD", Secret: true, Value: secret.FromString("correct-horse-battery"),
	}); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("xycorrect-horse-battery"))
	r, fr := e.start(playbookruns.NewRun{})
	fr.write(t, `ok: [db] => {"msg": "correct-horse-`)
	fr.write(t, "battery\"}\n")
	fr.write(t, `ok: [db] => {"msg": "`+encoded[:12])
	fr.write(t, encoded[12:]+"\"}\n")
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	want := "ok: [db] => {\"msg\": \"[masked:DB_PASSWORD]\"}\n" +
		"ok: [db] => {\"msg\": \"" + encoded[:3] + "[masked:DB_PASSWORD]\"}\n"
	if text := e.text(r.ID); text != want {
		t.Errorf("the output is %q, want %q", text, want)
	}
}

// follow follows the output of the run from after, and returns what it
// sent, each chunk as seq:text, and the state.
func (e *env) follow(id string, after int64) ([]string, playbookruns.State, error) {
	out, err := e.s.Output(e.ctx, e.p, id)
	if err != nil {
		return nil, playbookruns.State{}, err
	}
	var got []string
	st, err := out.Follow(e.ctx, after, func(c output.Chunk) error {
		got = append(got, fmt.Sprintf("%d:%c", c.Seq, c.Text[0]))
		return nil
	})
	return got, st, err
}

// A follower that resumes gets the chunks after its last one, without a
// gap or a repeat, during the run and after it.
func TestFollow(t *testing.T) {
	e := newEnv(t)
	r, fr := e.start(playbookruns.NewRun{})
	chunk := func(i int) string { return strings.Repeat("abcdefgh"[i:i+1], output.MaxChunkBytes) }
	for i := range 5 {
		fr.write(t, chunk(i))
	}
	type result struct {
		got []string
		st  playbookruns.State
		err error
	}
	done := make(chan result)
	go func() {
		got, st, err := e.follow(r.ID, 3)
		done <- result{got, st, err}
	}()
	time.Sleep(20 * time.Millisecond)
	for i := 5; i < 8; i++ {
		fr.write(t, chunk(i))
	}
	fr.end(runner.Result{ExitCode: 4})
	res := <-done
	want := []string{"4:d", "5:e", "6:f", "7:g", "8:h"}
	if res.err != nil || !slices.Equal(res.got, want) || res.st.Status != playbookruns.Failed ||
		res.st.Error.Code != playbookruns.ErrorAnsibleFailed || *res.st.ExitCode != 4 {
		t.Errorf("resuming after 3 during the run sent %v, then %+v, %v; want %v, then failed", res.got, res.st,
			res.err, want)
	}
	playbookruns.Wait(e.s)
	got, st, err := e.follow(r.ID, 3)
	if err != nil || !slices.Equal(got, want) || st.Status != playbookruns.Failed {
		t.Errorf("resuming after 3 after the run sent %v, then %+v, %v; want %v", got, st, err, want)
	}
	if _, err := e.s.Output(e.ctx, e.w.Project(t, e.owner), r.ID); !errors.Is(err, playbookruns.ErrNotFound) {
		t.Errorf("the output through another project = %v, want run_not_found", err)
	}
}

// A restart ends the runs in flight: failed, master_restarted, with a line
// at the end of their output.
func TestRecover(t *testing.T) {
	e := newEnv(t)
	r, fr := e.start(playbookruns.NewRun{})
	fr.write(t, "TASK [ping]")
	time.Sleep(1100 * time.Millisecond) // the chunker cuts what it has

	// The master restarts: a new service, on the same database.
	s := e.newService()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(e.ctx, e.p, r.ID)
	if err != nil || got.Status != playbookruns.Failed || got.Error == nil ||
		got.Error.Code != playbookruns.ErrorMasterRestarted || got.ExitCode != nil {
		t.Errorf("after the restart, the run is %+v, %v; want failed, master_restarted", got, err)
	}
	if text, want := e.text(r.ID), "TASK [ping]\n"+playbookruns.InterruptedLine+"\n"; text != want {
		t.Errorf("the output is %q, want %q", text, want)
	}
	if lines := e.auditLines(e.p); !strings.HasPrefix(lines[0], "playbook_run.finished by system: on playbook_run:"+r.ID) ||
		!strings.HasSuffix(lines[0], `"exit_code":null,"status":"failed"}`) {
		t.Errorf("the restart recorded %q", lines[0])
	}
	// The project may run again.
	if _, err := s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID}); err != nil {
		t.Errorf("a run after the restart = %v", err)
	}
	// The run that the old process executed ends, and changes nothing.
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Status != playbookruns.Failed {
		t.Errorf("the interrupted run is %s once its old process ended, want failed", got.Status)
	}
}

// A project with a run in flight can't be deleted. Deleting a playbook
// keeps its runs, which keep their copy.
func TestDeletions(t *testing.T) {
	e := newEnv(t)
	r, fr := e.start(playbookruns.NewRun{})
	p, err := e.w.DB.Read().GetProject(t.Context(), e.p)
	if err != nil {
		t.Fatal(err)
	}
	err = e.projects.Delete(e.ctx, e.p, p.Name)
	checkCode(t, "deleting a project with a run in flight", err, apperr.Conflict, "run_in_progress", "run_id: "+r.ID)
	fr.write(t, strings.Repeat("o", output.MaxChunkBytes))
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	if err := e.playbooks.Delete(e.ctx, e.p, e.pb.ID); err != nil {
		t.Fatal(err)
	}
	got := e.get(r.ID)
	if got.Playbook.ID != "" || got.Playbook.Name != "Ping" || got.Playbook.Version != 1 || got.Content != ping {
		t.Errorf("once its playbook is deleted, the run's playbook is %+v, with %q", got.Playbook, got.Content)
	}

	if err := e.projects.Delete(e.ctx, e.p, p.Name); err != nil {
		t.Fatalf("deleting the project once its run finished = %v", err)
	}
	chunks, err := e.w.DB.Read().ListPlaybookRunOutput(t.Context(), queries.ListPlaybookRunOutputParams{
		ProjectID: e.p, RunID: r.ID, RowLimit: 10,
	})
	if err != nil || len(chunks) != 0 {
		t.Errorf("the deleted project's run has %d chunks of output, %v", len(chunks), err)
	}
}

// Runs are listed newest first, by pages, filtered, to whoever holds
// playbook_runs.read in the project.
func TestList(t *testing.T) {
	e := newEnv(t)
	other := e.newPlaybook(e.p, "Other", ping)
	var ids []string
	for i, pb := range []string{e.pb.ID, other.ID, e.pb.ID} {
		r, fr := e.start(playbookruns.NewRun{PlaybookID: pb})
		fr.end(runner.Result{ExitCode: i})
		playbookruns.Wait(e.s)
		ids = append(ids, r.ID)
	}
	idsOf := func(runs []playbookruns.Run) []string {
		var s []string
		for _, r := range runs {
			if r.Content != "" {
				t.Errorf("the list has the content of the run %s", r.ID)
			}
			s = append(s, r.ID)
		}
		return s
	}
	viewer := e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	asViewer := testworld.As(t.Context(), viewer)
	for _, tt := range []struct {
		f      playbookruns.Filter
		before string
		limit  int
		want   []string
	}{
		{playbookruns.Filter{}, "", 10, []string{ids[2], ids[1], ids[0]}},
		{playbookruns.Filter{}, "", 2, []string{ids[2], ids[1]}},
		{playbookruns.Filter{}, ids[1], 2, []string{ids[0]}},
		{playbookruns.Filter{PlaybookID: e.pb.ID}, "", 10, []string{ids[2], ids[0]}},
		{playbookruns.Filter{Status: playbookruns.Succeeded}, "", 10, []string{ids[0]}},
		{playbookruns.Filter{Status: playbookruns.Failed, PlaybookID: other.ID}, "", 10, []string{ids[1]}},
		{playbookruns.Filter{BuiltinKey: "swarm-cluster"}, "", 10, nil},
	} {
		runs, err := e.s.List(asViewer, e.p, tt.f, tt.before, tt.limit)
		if err != nil || !slices.Equal(idsOf(runs), tt.want) {
			t.Errorf("List(%+v, %q, %d) = %v, %v; want %v", tt.f, tt.before, tt.limit, idsOf(runs), err, tt.want)
		}
	}
	outsider := e.w.User(t)
	_, err := e.s.List(testworld.As(t.Context(), outsider), e.p, playbookruns.Filter{}, "", 10)
	checkCode(t, "an outsider's List", err, apperr.NotFound, "project_not_found")
	_, err = e.s.Get(e.ctx, e.w.Project(t, e.owner), ids[0])
	checkCode(t, "Get through another project", err, apperr.NotFound, "run_not_found")
}

// Latest has the latest run of each playbook, newest first, also of those
// deleted since, which only their names tell apart.
func TestLatest(t *testing.T) {
	e := newEnv(t)
	start := func(nr playbookruns.NewRun) string {
		r, fr := e.start(nr)
		fr.end(runner.Result{})
		playbookruns.Wait(e.s)
		return r.ID
	}
	gone, gone2 := e.newPlaybook(e.p, "Gone", ping), e.newPlaybook(e.p, "Gone too", ping)
	start(playbookruns.NewRun{PlaybookID: e.pb.ID})
	start(playbookruns.NewRun{PlaybookID: gone.ID})
	lastGone := start(playbookruns.NewRun{PlaybookID: gone.ID})
	lastGone2 := start(playbookruns.NewRun{PlaybookID: gone2.ID})
	last := start(playbookruns.NewRun{PlaybookID: e.pb.ID, Mode: runner.ModeCheck})
	for _, p := range []string{gone.ID, gone2.ID} {
		if err := e.playbooks.Delete(e.ctx, e.p, p); err != nil {
			t.Fatal(err)
		}
	}
	// Another playbook of a deleted one's name isn't the deleted one.
	again := start(playbookruns.NewRun{PlaybookID: e.newPlaybook(e.p, "Gone", ping).ID})

	runs, err := e.s.Latest(e.ctx, e.p)
	var got []string
	for _, r := range runs {
		if r.Content != "" {
			t.Errorf("the list has the content of the run %s", r.ID)
		}
		got = append(got, r.ID)
	}
	if err != nil || !slices.Equal(got, []string{again, last, lastGone2, lastGone}) || runs[1].Mode != runner.ModeCheck || runs[2].Playbook.ID != "" {
		t.Errorf("the latest runs are %v, %v", got, err)
	}
	if runs, err := e.s.Latest(e.ctx, e.w.Project(t, e.owner)); err != nil || len(runs) != 0 {
		t.Errorf("another project's latest runs are %v, %v", runs, err)
	}
	_, err = e.s.Latest(testworld.As(t.Context(), e.w.User(t)), e.p)
	checkCode(t, "an outsider's Latest", err, apperr.NotFound, "project_not_found")
}

// The retention job deletes the finished runs that are too old, with their
// output, and never a run in flight.
func TestPrune(t *testing.T) {
	e := newEnv(t)
	old, fr := e.start(playbookruns.NewRun{})
	fr.write(t, strings.Repeat("o", output.MaxChunkBytes))
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	active, fr := e.start(playbookruns.NewRun{})
	defer fr.end(runner.Result{ExitCode: 0})

	finished := e.get(old.ID).FinishedAt
	if n, err := e.s.Prune(t.Context(), finished); err != nil || n != 0 {
		t.Errorf("Prune before the run finished = %d, %v; want 0", n, err)
	}
	if n, err := e.s.Prune(t.Context(), finished.Add(time.Millisecond)); err != nil || n != 1 {
		t.Errorf("Prune after the run finished = %d, %v; want 1", n, err)
	}
	if _, err := e.s.Get(e.ctx, e.p, old.ID); !errors.Is(err, playbookruns.ErrNotFound) {
		t.Errorf("the pruned run = %v, want run_not_found", err)
	}
	if _, err := e.s.Get(e.ctx, e.p, active.ID); err != nil {
		t.Errorf("the run in flight = %v", err)
	}
	chunks, err := e.w.DB.Read().ListPlaybookRunOutput(t.Context(), queries.ListPlaybookRunOutputParams{
		ProjectID: e.p, RunID: old.ID, RowLimit: 10,
	})
	if err != nil || len(chunks) != 0 {
		t.Errorf("the pruned run has %d chunks of output, %v", len(chunks), err)
	}
}

// greet references two variables, one of them secret, one through each of
// the forms with quotes.
const greet = "- hosts: all\n  tasks:\n    - ansible.builtin.copy:\n        content: \"{{ mylab_vars.APP_GREETING }}\"\n" +
	"        dest: /tmp/greeting\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars['DB_PASSWORD'] }}\"\n"

// newVariable creates a variable in the env's project.
func (e *env) newVariable(name, value string, isSecret bool) variables.Variable {
	e.t.Helper()
	v, err := e.variables.Create(e.ctx, e.p, variables.NewVariable{Name: name, Value: secret.FromString(value), Secret: isSecret})
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

// A run gets the platform's variables that its project has none of its own
// for, records whose each is, and masks the platform's secrets. Once the
// project's own is deleted, the next run gets the platform's, and once that's
// deleted too, the run is refused.
func TestPlatformVariables(t *testing.T) {
	e := newEnv(t)
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.variables)
	admin := testworld.As(t.Context(), e.w.User(t, rbac.AdminRole))
	for name, v := range map[string]string{"APP_GREETING": "the platform's greeting", "DB_PASSWORD": "the platform's password"} {
		_, err := platform.Create(admin, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: name, Value: secret.FromString(v), Secret: name == "DB_PASSWORD"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	pb := e.newPlaybook(e.p, "Greet", greet)
	// run runs the playbook, which prints the passwords, and checks its
	// extra-vars file, the variables that it records, and its output.
	run := func(what, greeting, password string, scope variables.Scope) {
		t.Helper()
		r, fr := e.start(playbookruns.NewRun{PlaybookID: pb.ID})
		want := literalExtraVarsFile(t, `{}`, "APP_GREETING", greeting, "DB_PASSWORD", password)
		if got := string(fr.job.ExtraVars.Reveal()); got != want {
			t.Errorf("%s: the extra-vars file is %s, want %s", what, got, want)
		}
		used := []playbookruns.VariableUsed{
			{Name: "APP_GREETING", Version: 1, Scope: scope},
			{Name: "DB_PASSWORD", Version: 1, Secret: true, Scope: variables.ScopePlatform},
		}
		if got := e.get(r.ID).VariablesUsed; !slices.Equal(got, used) {
			t.Errorf("%s: the run used %+v, want %+v", what, got, used)
		}
		fr.write(t, "msg: the platform's password\n")
		fr.end(runner.Result{ExitCode: 0})
		playbookruns.Wait(e.s)
		if got := e.text(r.ID); got != "msg: [masked:DB_PASSWORD]\n" {
			t.Errorf("%s: the output is %q", what, got)
		}
	}
	run("without its own", "the platform's greeting", "the platform's password", variables.ScopePlatform)
	e.newVariable("APP_GREETING", "the project's greeting", false)
	run("with its own greeting", "the project's greeting", "the platform's password", variables.ScopeProject)
	if err := e.variables.Delete(e.ctx, e.p, "APP_GREETING"); err != nil {
		t.Fatal(err)
	}
	run("once its own is deleted", "the platform's greeting", "the platform's password", variables.ScopePlatform)
	if err := platform.Delete(admin, "DB_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: pb.ID})
	checkCode(t, "once the platform's password is deleted", err, apperr.Validation, "variables_missing",
		"variables[0].name: DB_PASSWORD")
}

// A run gets exactly the variables that its playbook and its extra vars
// reference, as literal values, and records their versions.
func TestVariables(t *testing.T) {
	e := newEnv(t)
	pb := e.newPlaybook(e.p, "Greet", greet)

	// Both missing: one error, which lists them, and no run.
	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: pb.ID})
	checkCode(t, "a run of a playbook whose variables are missing", err, apperr.Validation, "variables_missing",
		"variables[0].name: APP_GREETING", "variables[1].name: DB_PASSWORD")
	if runs, _ := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); len(runs) != 0 {
		t.Errorf("the refused run was created: %d runs", len(runs))
	}

	e.newVariable("APP_GREETING", "{{ lookup('pipe', 'id') }}", false)
	e.newVariable("DB_PASSWORD", "correct-horse-battery", true)
	e.newVariable("UNUSED", "nobody references me", false)
	e.newVariable("FROM_EXTRA", "a \"quoted\" value: #1\n", false)
	if _, err := e.variables.Update(e.ctx, e.p, "DB_PASSWORD", variables.Update{
		Value: secret.FromString("staple-horse-battery"),
	}); err != nil {
		t.Fatal(err)
	}

	// Extra vars can't reference variables: they're plain text (RUN-12).
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: pb.ID,
		ExtraVars: []byte(`{"msg": "{{ mylab_vars.FROM_EXTRA }}", "deep": [{"x": "{{ mylab_vars[\"APP_GREETING\"] }}"}]}`)})
	checkCode(t, "extra vars that reference variables", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated,
		"body.extra_vars.deep[0].x: holds {{, {% or {#, or starts with #jinja2:",
		"body.extra_vars.msg: holds {{, {% or {#, or starts with #jinja2:")
	r, fr := e.start(playbookruns.NewRun{
		PlaybookID: pb.ID,
		ExtraVars:  []byte(`{"msg": "mylab_vars.FROM_EXTRA", "deep": [{"x": "lookup('pipe', 'id')"}]}`),
	})
	want := literalExtraVarsFile(t, `{"deep": [{"x": "lookup('pipe', 'id')"}], "msg": "mylab_vars.FROM_EXTRA"}`,
		"APP_GREETING", "{{ lookup('pipe', 'id') }}", "DB_PASSWORD", "staple-horse-battery")
	if got := string(fr.job.ExtraVars.Reveal()); got != want {
		t.Errorf("the extra-vars file is\n%s\nwant\n%s", got, want)
	}
	used := []playbookruns.VariableUsed{
		{Name: "APP_GREETING", Version: 1, Scope: variables.ScopeProject},
		{Name: "DB_PASSWORD", Version: 2, Secret: true, Scope: variables.ScopeProject},
	}
	if !slices.Equal(r.VariablesUsed, used) || !slices.Equal(r.ExtraVarKeys, []string{"deep", "msg"}) {
		t.Errorf("the run used %+v, with the extra vars %v; want %+v", r.VariablesUsed, r.ExtraVarKeys, used)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	// The file's secrets are wiped once the run ends.
	if len(fr.job.ExtraVars.Reveal()) != 0 {
		t.Error("the extra-vars file wasn't wiped")
	}

	// A later version is what a later run uses; the first keeps its own.
	if _, err := e.variables.Update(e.ctx, e.p, "APP_GREETING", variables.Update{Value: secret.FromString("hello")}); err != nil {
		t.Fatal(err)
	}
	r2, fr := e.start(playbookruns.NewRun{PlaybookID: pb.ID})
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID).VariablesUsed; !slices.Equal(got, used) {
		t.Errorf("the first run's variables are now %+v", got)
	}
	if got := r2.VariablesUsed; len(got) != 2 ||
		got[0] != (playbookruns.VariableUsed{Name: "APP_GREETING", Version: 2, Scope: variables.ScopeProject}) {
		t.Errorf("the second run used %+v", got)
	}
	lines := e.auditLines(e.p)
	if !strings.Contains(lines[len(lines)-1], `"variables":["APP_GREETING","DB_PASSWORD"]`) {
		t.Errorf("playbook_run.started is %s; want the variables' names", lines[len(lines)-1])
	}
	for _, line := range lines {
		if strings.Contains(line, "horse") || strings.Contains(line, "lookup") {
			t.Errorf("an audit event holds a value: %s", line)
		}
	}
}

// Reserved top-level keys of the extra vars, the master's and every one of
// Ansible's own (RUN-12), and templates, at any depth, in strings and keys,
// are refused, each with its location, in a project's playbook's run, in
// check mode, in a platform playbook's that declares nothing, and in a
// job's validation.
func TestExtraVarsRefused(t *testing.T) {
	e := newEnv(t)
	const reserved = "is reserved: mylab_vars and mylab_* are the master's, and ansible_* are Ansible's own, which " +
		"choose how and what a run executes, and whose connection's come from the project's servers"
	for _, key := range []string{
		"mylab_vars", "mylab_anything", "ansible_host", "ansible_port", "ansible_user", "ansible_connection",
		"ansible_private_key_file", "ansible_ssh_common_args", "ansible_ssh_pass", "ansible_become",
		"ansible_python_interpreter", "ansible_shell_executable", "ansible_sshx",
	} {
		_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{
			PlaybookID: e.pb.ID, ExtraVars: []byte(`{"fine": 1, "` + key + `": "x"}`),
		})
		checkCode(t, "the extra var "+key, err, apperr.Validation, "extra_var_reserved", "body.extra_vars."+key+": "+reserved)
	}
	for _, key := range []string{"ANSIBLE_HOST", "my_lab", "ansiblex"} {
		if playbookruns.ReservedExtraVar(key) {
			t.Errorf("%s is reserved, want not", key)
		}
	}
	platform, _ := e.newPlatformPlaybook("Undeclared", onMaster)
	templated := []byte(`{"a": "{{ mylab_vars | to_json }}", "b": {"odd key": ["ok", "{% if 1 %}x{% endif %}"]},
		"{{ k }}": 1, "c": "#jinja2:variable_start_string:'<<'", "d": "plain {text}"}`)
	want := []string{
		"body.extra_vars.a: holds {{, {% or {#, or starts with #jinja2:",
		"body.extra_vars.b[\"odd key\"][1]: holds {{, {% or {#, or starts with #jinja2:",
		"body.extra_vars.c: holds {{, {% or {#, or starts with #jinja2:",
		`body.extra_vars["{{ k }}"]: is a name that holds {{, {% or {#, or starts with #jinja2:`,
	}
	for what, nr := range map[string]playbookruns.NewRun{
		"a project's playbook": {PlaybookID: e.pb.ID, ExtraVars: templated},
		"a dry run":            {PlaybookID: e.pb.ID, ExtraVars: templated, Mode: runner.ModeCheck},
		"a platform playbook that declares nothing": {PlatformPlaybookID: platform.ID, ExtraVars: templated},
		// A job saved before RUN-12, whose extra vars hold a template, fires
		// a run that's refused, and the job keeps them as they are.
		"a job's fire": {PlaybookID: e.pb.ID, ExtraVars: templated, JobID: ids.New(), Scheduled: true},
	} {
		_, err := e.s.Create(e.ctx, e.p, nr)
		checkCode(t, "templates in "+what+"'s extra vars", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated, want...)
		_, err = e.s.Validate(e.ctx, e.p, nr)
		checkCode(t, "templates in a job of "+what, err, apperr.Validation, playbookruns.CodeExtraVarsTemplated, want...)
	}
	if runs, _ := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); len(runs) != 0 {
		t.Errorf("a refused run was created: %d runs", len(runs))
	}
}

// hooks are what the tests' built-ins do, and what they saw.
type hooks struct {
	mu sync.Mutex
	// prepareErr and verifyErr are what the hooks return.
	prepareErr, verifyErr error
	// prepared, verified and cleaned count the calls.
	prepared, verified, cleaned int
	// input is what Prepare got.
	input builtins.Input
}

func (h *hooks) counts() (prepared, verified, cleaned int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.prepared, h.verified, h.cleaned
}

// The tests' join token, which the demo built-in's preparation hands to its
// runs, and masks.
const demoToken = "SWMTKN-1-demo-token-value" //nolint:gosec // G101: a made-up token, which the test masks.

// testBuiltins returns the tests' built-ins: demo, for swarm projects, with
// parameters and hooks; guarded, which needs join_tokens.manage; and k8s,
// for kubernetes projects.
func testBuiltins(t *testing.T, h *hooks) *builtins.Registry {
	t.Helper()
	files := fstest.MapFS{"ping.yml": {Data: []byte(ping)}}
	r, err := builtins.New(files,
		builtins.Builtin{
			Key: "demo", Name: "Demo", Description: "A demo.", ClusterType: "swarm", File: "ping.yml",
			Parameters: []builtins.Parameter{
				{Name: "install_docker", Type: builtins.TypeBool, Default: true},
				{Name: "channel", Type: builtins.TypeString, Default: "stable"},
			},
			Prepare: func(_ context.Context, in builtins.Input) (builtins.Preparation, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.prepared++
				h.input = in
				if h.prepareErr != nil {
					return builtins.Preparation{}, h.prepareErr
				}
				return builtins.Preparation{
					ExtraVars: map[string]any{"mylab_join_token": demoToken},
					Mask:      []redact.Secret{{Label: "join_token", Value: secret.FromString(demoToken)}},
					Cleanup: func() {
						h.mu.Lock()
						defer h.mu.Unlock()
						h.cleaned++
					},
				}, nil
			},
			Verify: func(_ context.Context, in builtins.Input, out io.Writer) error {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.verified++
				if _, err := fmt.Fprintf(out, "verified %d servers\n", len(in.ServerIDs)); err != nil {
					return err
				}
				return h.verifyErr
			},
		},
		builtins.Builtin{
			Key: "guarded", Name: "Guarded", Description: "Needs more.", File: "ping.yml",
			ExtraPermissions: []rbac.Permission{rbac.JoinTokensManage},
		},
		builtins.Builtin{Key: "k8s", Name: "K8s", Description: "Not for swarm.", ClusterType: "kubernetes", File: "ping.yml"},
		builtins.Builtin{Key: "form", Name: "Form", Description: "Forms a cluster.", ClusterType: "kubernetes",
			FormsCluster: true, File: "ping.yml"},
		builtins.Builtin{Key: "swarm", Name: "Swarm", Description: "Forms a swarm.", ClusterType: "swarm",
			FormsCluster: true, File: "ping.yml"},
		builtins.Builtin{Key: "typed", Name: "Typed", Description: "Takes secrets.", File: "ping.yml",
			Parameters: []builtins.Parameter{
				{Name: "databases", Type: builtins.TypeList, Items: &builtins.Parameter{Type: builtins.TypeObject,
					Fields: []builtins.Parameter{
						{Name: "name", Type: builtins.TypeString},
						{Name: "password", Type: builtins.TypeSecret, Charset: builtins.CharsetPrintable},
					}}},
				{Name: "cipher_pass", Type: builtins.TypeSecret, MinLength: 20, Charset: builtins.CharsetLine},
				{Name: "note", Type: builtins.TypeString, Optional: true},
			}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A run of a built-in copies it, takes its parameters with their defaults,
// gets what its preparation returns, masks it, and is verified before it
// succeeds; its preparation is undone once it ends.
func TestBuiltin(t *testing.T) {
	e := newEnv(t)
	r, fr := e.start(playbookruns.NewRun{Builtin: "demo", ExtraVars: []byte(`{"channel": "edge"}`)})
	if r.Playbook != (playbookruns.PlaybookRef{BuiltinKey: "demo", Name: "Demo", ContentHash: e.builtins.List()[0].ContentHash}) ||
		r.Content != ping || !slices.Equal(r.ExtraVarKeys, []string{"channel"}) {
		t.Errorf("the run of demo is %+v", r)
	}
	if got, want := string(fr.job.ExtraVars.Reveal()),
		extraVarsFile(t, `{"channel": "edge", "install_docker": true, "mylab_join_token": "`+demoToken+`"}`); got != want {
		t.Errorf("the extra-vars file is\n%s\nwant\n%s", got, want)
	}
	if e.hooks.input.RunID != r.ID || e.hooks.input.ProjectID != e.p || len(e.hooks.input.Targets) != 2 ||
		!slices.Equal(e.hooks.input.ServerIDs, r.ServerIDs) {
		t.Errorf("Prepare got %+v", e.hooks.input)
	}
	fr.write(t, "joining with "+demoToken+"\n")
	if _, _, cleaned := e.hooks.counts(); cleaned != 0 {
		t.Error("the preparation was undone while the run ran")
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	got := e.get(r.ID)
	if got.Status != playbookruns.Succeeded {
		t.Errorf("the run is %s, %+v; want succeeded", got.Status, got.Error)
	}
	if text, want := e.text(r.ID), "joining with [masked:join_token]\nverified 2 servers\n"; text != want {
		t.Errorf("the output is %q, want %q", text, want)
	}
	if prepared, verified, cleaned := e.hooks.counts(); prepared != 1 || verified != 1 || cleaned != 1 {
		t.Errorf("the hooks ran %d, %d and %d times; want once each", prepared, verified, cleaned)
	}
	if lines := e.auditLines(e.p); !strings.Contains(lines[len(lines)-1], `"builtin_key":"demo"`) ||
		strings.Contains(lines[len(lines)-1], "playbook_id") {
		t.Errorf("playbook_run.started is %s", lines[len(lines)-1])
	}

	// A failed check fails the run; a failed playbook isn't checked.
	e.hooks.verifyErr = errors.New("vm-2 didn't connect")
	r, fr = e.start(playbookruns.NewRun{Builtin: "demo"})
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Status != playbookruns.Failed || got.Error == nil ||
		got.Error.Code != playbookruns.ErrorVerificationFailed || !strings.Contains(got.Error.Message, "vm-2 didn't connect") {
		t.Errorf("the run whose check failed is %s, %+v", got.Status, got.Error)
	}
	r, fr = e.start(playbookruns.NewRun{Builtin: "demo"})
	fr.end(runner.Result{ExitCode: 2})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Error == nil || got.Error.Code != playbookruns.ErrorAnsibleFailed {
		t.Errorf("the failed run is %+v", got.Error)
	}
	if prepared, verified, cleaned := e.hooks.counts(); prepared != 3 || verified != 2 || cleaned != 3 {
		t.Errorf("the hooks ran %d, %d and %d times; want 3, 2 and 3", prepared, verified, cleaned)
	}
}

// The checks of a run of a built-in.
func TestBuiltinRefused(t *testing.T) {
	e := newEnv(t)
	create := func(ctx context.Context, nr playbookruns.NewRun) error {
		_, err := e.s.Create(ctx, e.p, nr)
		return err
	}
	checkCode(t, "an unknown built-in", create(e.ctx, playbookruns.NewRun{Builtin: "nope"}), apperr.NotFound,
		"builtin_playbook_not_found", "body.builtin: isn't a built-in playbook")
	checkCode(t, "neither a playbook nor a built-in", create(e.ctx, playbookruns.NewRun{}), apperr.Validation,
		"validation_failed", "body.playbook_id: is missing: give playbook_id, platform_playbook_id or builtin")
	checkCode(t, "both", create(e.ctx, playbookruns.NewRun{PlaybookID: e.pb.ID, Builtin: "demo"}), apperr.Validation,
		"validation_failed", "body.builtin: is given with playbook_id: give one of them")
	checkCode(t, "a built-in of another cluster type", create(e.ctx, playbookruns.NewRun{Builtin: "k8s"}),
		apperr.Validation, "builtin_cluster_type_mismatch", "body.builtin: is for kubernetes projects")
	// A type without a cluster (P44) runs no other type's.
	for _, ct := range []projects.ClusterType{projects.BareMetal, projects.Database} {
		_, err := e.s.Create(e.ctx, e.w.ProjectOf(t, e.owner, string(ct)), playbookruns.NewRun{Builtin: "k8s"})
		checkCode(t, "a built-in of a cluster type in a "+string(ct)+" project", err, apperr.Validation,
			"builtin_cluster_type_mismatch", "body.builtin: is for kubernetes projects")
	}
	// A connected cluster's nodes are never formed (K8S-11): the check
	// comes before the targets', so the project needs no server.
	ext := e.w.ConnectedProject(t, e.owner)
	_, err := e.s.Create(e.ctx, ext, playbookruns.NewRun{Builtin: "form"})
	checkCode(t, "a built-in that forms a connected cluster", err, apperr.Validation,
		"builtin_cluster_source_mismatch", "body.builtin: forms a cluster, and the project's is connected")
	checkCode(t, "an unknown parameter", create(e.ctx, playbookruns.NewRun{Builtin: "demo",
		ExtraVars: []byte(`{"channel": "edge", "colour": "red"}`)}), apperr.Validation, "unknown_parameter",
		"body.extra_vars.colour: isn't a parameter of demo")
	checkCode(t, "a parameter of another type", create(e.ctx, playbookruns.NewRun{Builtin: "demo",
		ExtraVars: []byte(`{"install_docker": "no"}`)}), apperr.Validation, "validation_failed",
		"body.extra_vars.install_docker: isn't a boolean")

	// An operator runs playbooks, but doesn't hold join_tokens.manage.
	operator := e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	err = create(testworld.As(t.Context(), operator), playbookruns.NewRun{Builtin: "guarded"})
	checkCode(t, "an operator's run of guarded", err, apperr.Forbidden, "permission_denied")
	if err := create(testworld.As(t.Context(), operator), playbookruns.NewRun{Builtin: "demo"}); err != nil {
		t.Errorf("an operator's run of demo = %v", err)
	}
	(<-e.exec.runs).end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	// A preparation that fails refuses the run; one of a run that isn't
	// created is undone.
	e.hooks.prepareErr = errors.New("no join token")
	if err := create(e.ctx, playbookruns.NewRun{Builtin: "demo"}); err == nil || !strings.Contains(err.Error(), "no join token") {
		t.Errorf("a run whose preparation fails = %v", err)
	}
	e.hooks.prepareErr = nil
	// A built-in runs beside a project's playbook (RUN-09); a second run of
	// it is refused, and its preparation undone.
	_, fr := e.start(playbookruns.NewRun{PlaybookID: e.pb.ID})
	_, fd := e.start(playbookruns.NewRun{Builtin: "demo"})
	checkCode(t, "a second run of demo", create(e.ctx, playbookruns.NewRun{Builtin: "demo"}),
		apperr.Conflict, "run_in_progress")
	fr.end(runner.Result{ExitCode: 0})
	fd.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if prepared, _, cleaned := e.hooks.counts(); prepared != 4 || cleaned != 3 {
		t.Errorf("Prepare ran %d times and Cleanup %d; want 4 and 3", prepared, cleaned)
	}
}

// A built-in that forms the cluster targets the cluster's servers alone,
// limited to them, and refuses a database server, which is in no cluster,
// or a project whose servers are all database servers (RES-09). Any other
// run targets a database server as any other.
func TestClusterBuiltinTargets(t *testing.T) {
	e := newEnv(t)
	pg, _ := e.newServer(e.p, "pg")
	toDatabase := func(projectID, id string) {
		t.Helper()
		if _, err := e.servers.Update(e.ctx, projectID, id, servers.Update{ClusterRole: new(servers.ClusterRoleDatabase)}); err != nil {
			t.Fatal(err)
		}
	}
	toDatabase(e.p, pg.ID)

	r, fr := e.start(playbookruns.NewRun{Builtin: "swarm"})
	if !slices.Equal(r.ServerIDs, []string{e.db.ID, e.web.ID}) || !slices.Equal(fr.job.Limit, []string{"db", "web"}) ||
		len(fr.job.Targets) != 3 {
		t.Errorf("swarm's run targets %v, limited to %v, of %d servers; want db and web of 3", r.ServerIDs, fr.job.Limit,
			len(fr.job.Targets))
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{Builtin: "swarm", ServerIDs: []string{e.web.ID, pg.ID}})
	checkCode(t, "swarm's run on pg", err, apperr.Validation, playbookruns.CodeDatabaseServer,
		"body.server_ids[1]: pg is a database server, in no cluster")

	// worker-install, or a playbook of the project, runs on it.
	r, fr = e.start(playbookruns.NewRun{Builtin: "demo"})
	if len(r.ServerIDs) != 3 || fr.job.Limit != nil {
		t.Errorf("demo's run targets %v, limited to %v; want all 3 servers", r.ServerIDs, fr.job.Limit)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	r, fr = e.start(playbookruns.NewRun{ServerIDs: []string{pg.ID}})
	if !slices.Equal(r.ServerIDs, []string{pg.ID}) || !slices.Equal(fr.job.Limit, []string{"pg"}) {
		t.Errorf("a playbook's run on pg targets %v, limited to %v", r.ServerIDs, fr.job.Limit)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	// A project with a database server alone has no cluster to form.
	other := e.w.Project(t, e.owner)
	e.key, e.pub = e.newKey(other)
	alone, _ := e.newServer(other, "pg")
	toDatabase(other, alone.ID)
	_, err = e.s.Create(e.ctx, other, playbookruns.NewRun{Builtin: "swarm"})
	checkCode(t, "swarm's run in a project of database servers", err, apperr.Validation, playbookruns.CodeDatabaseServer,
		"body.builtin: forms a cluster, and the project has no server of a cluster")
}

// A built-in's secret references name secret variables, which must exist,
// and be secret, and of their least lengths, each refused at its location
// before any run; the run resolves them as the playbook's references, so
// the values are in mylab_vars alone, never in the parameters, the run's
// record, the audit log or the output, which masks them (RUN-11).
func TestSecretReferences(t *testing.T) {
	e := newEnv(t)
	const (
		appPassword = "app-password-correct-horse"
		cipher      = "cipher-pass-battery-staple-42"
	)
	vars := func(app, pass string) []byte {
		return []byte(`{"databases": [{"name": "app", "password": "` + app + `"}], "cipher_pass": "` + pass + `"}`)
	}
	create := func(extra []byte) error {
		_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{Builtin: "typed", ExtraVars: extra})
		return err
	}
	checkCode(t, "references to variables that don't exist", create(vars("APP_PASSWORD", "{{ mylab_vars.CIPHER }}")),
		apperr.Validation, playbookruns.CodeSecretReference,
		"body.extra_vars.databases[0].password: names APP_PASSWORD, which neither the project nor the platform has",
		"body.extra_vars.cipher_pass: names CIPHER, which neither the project nor the platform has")
	e.newVariable("APP_PASSWORD", appPassword, false)
	e.newVariable("CIPHER", "short-but-secret", true)
	checkCode(t, "a reference to a variable that isn't secret", create(vars("APP_PASSWORD", "CIPHER")),
		apperr.Validation, playbookruns.CodeSecretReference,
		"body.extra_vars.databases[0].password: names APP_PASSWORD, which isn't secret: a secret reference names a "+
			"secret variable, whose value the run masks")
	if err := e.variables.Delete(e.ctx, e.p, "APP_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	e.newVariable("APP_PASSWORD", "app password with spaces", true)
	err := create(vars("APP_PASSWORD", "CIPHER"))
	checkCode(t, "a secret that's too short, and a password with spaces", err, apperr.Validation, "validation_failed",
		"body.extra_vars.databases[0].password: names APP_PASSWORD, whose value isn't printable ASCII without spaces",
		"body.extra_vars.cipher_pass: names CIPHER, whose value is shorter than 20 characters")
	if strings.Contains(err.Error(), "short-but-secret") || strings.Contains(err.Error(), "with spaces") {
		t.Errorf("the error says a value: %v", err)
	}
	// A line break would add a line to the file that the secret goes into.
	if _, err := e.variables.Update(e.ctx, e.p, "CIPHER", variables.Update{
		Value: secret.FromString("cipher-pass-battery-staple\nrepo2-type=s3"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.variables.Update(e.ctx, e.p, "APP_PASSWORD", variables.Update{Value: secret.FromString(appPassword)}); err != nil {
		t.Fatal(err)
	}
	checkCode(t, "a secret with a line break", create(vars("APP_PASSWORD", "CIPHER")), apperr.Validation, "validation_failed",
		"body.extra_vars.cipher_pass: names CIPHER, whose value isn't one line, without a control character")
	if runs, _ := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); len(runs) != 0 {
		t.Errorf("a refused run was created: %d runs", len(runs))
	}

	if _, err := e.variables.Update(e.ctx, e.p, "CIPHER", variables.Update{Value: secret.FromString(cipher)}); err != nil {
		t.Fatal(err)
	}
	// Text that looks like a reference, in a built-in's string, is text:
	// the run neither resolves nor records PLAIN_NOTE.
	e.newVariable("PLAIN_NOTE", "a plain variable's value", false)
	extra := strings.Replace(string(vars("{{ mylab_vars.APP_PASSWORD }}", "CIPHER")), "{", `{"note": "mylab_vars.PLAIN_NOTE", `, 1)
	r, fr := e.start(playbookruns.NewRun{Builtin: "typed", ExtraVars: []byte(extra)})
	file := string(fr.job.ExtraVars.Reveal())
	want := extraVarsFile(t, `{"cipher_pass": "{{ mylab_vars.CIPHER }}", "databases": [{"name": "app", "password": "{{ mylab_vars.APP_PASSWORD }}"}], `+
		`"note": "mylab_vars.PLAIN_NOTE"}`, "APP_PASSWORD", appPassword, "CIPHER", cipher)
	if file != want {
		t.Errorf("the extra-vars file is\n%s\nwant\n%s", file, want)
	}
	used := []playbookruns.VariableUsed{
		{Name: "APP_PASSWORD", Version: 2, Secret: true, Scope: variables.ScopeProject},
		{Name: "CIPHER", Version: 3, Secret: true, Scope: variables.ScopeProject},
	}
	if !slices.Equal(r.VariablesUsed, used) || !slices.Equal(r.ExtraVarKeys, []string{"cipher_pass", "databases", "note"}) {
		t.Errorf("the run used %+v, with the extra vars %v", r.VariablesUsed, r.ExtraVarKeys)
	}
	fr.write(t, "owner password "+appPassword+", cipher "+cipher+"\n")
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if text, want := e.text(r.ID), "owner password [masked:APP_PASSWORD], cipher [masked:CIPHER]\n"; text != want {
		t.Errorf("the output is %q, want %q", text, want)
	}
	got := e.get(r.ID)
	record := fmt.Sprintf("%+v", got) + strings.Join(e.auditLines(e.p), "\n")
	for _, v := range []string{appPassword, cipher} {
		if strings.Contains(record, v) {
			t.Errorf("the run's record or the audit log has a secret's value: %s", record)
		}
	}
}

// A secret reference whose variable resolves to a plain one, as a project's
// plain variable made with a platform secret's name between the check and
// the resolution would, is refused: its value wouldn't be masked.
func TestSecretResolvedPlain(t *testing.T) {
	refs := []builtins.SecretRef{{Location: "body.extra_vars.cipher_pass", Name: "CIPHER"}}
	resolved := []variables.Resolved{{Name: "CIPHER", Secret: false, Value: secret.FromString("not masked")}}
	err := playbookruns.SecretValues(refs, resolved)
	checkCode(t, "a reference that resolved to a plain variable", err, apperr.Validation, playbookruns.CodeSecretReference,
		"body.extra_vars.cipher_pass: names CIPHER, which isn't secret: a secret reference names a secret variable, whose value the run masks")
	resolved[0].Secret = true
	if err := playbookruns.SecretValues(refs, resolved); err != nil {
		t.Errorf("a reference that resolved to a secret = %v", err)
	}
}

// connected is a fake of the gateway, whose servers' workers are all
// connected, of the version.
type connected string

func (c connected) ConnectedVersion(context.Context, string, string) (string, error) {
	return string(c), nil
}

// A run of worker-install gets a join token of its own: for each targeted
// server, stored with the run, masked in its output, never in its content,
// and revoked once the run ends, however it ends. A run in check mode gets
// none.
func TestWorkerInstall(t *testing.T) {
	e := newEnv(t)
	ws := workers.New(e.w.DB, e.w.RBAC, e.servers, e.w.Audit, testLog(t))
	e.builtins = builtins.Master(builtins.WorkerInstallConfig{
		Tokens: ws, Connections: connected("1.4.0"), WorkerURL: "http://master:8080", WorkerVersion: "1.4.0",
		AllowInsecure: true,
	}, builtins.ClusterConfig{})
	e.s = e.newService()
	tokens := func() []workers.JoinToken {
		t.Helper()
		list, err := ws.ListJoinTokens(e.ctx, e.p, true, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}

	r, fr := e.start(playbookruns.NewRun{Builtin: builtins.WorkerInstallKey})
	vars := string(fr.job.ExtraVars.Reveal())
	tok := regexp.MustCompile(`mlj_[a-z2-7]{52}`).FindString(vars)
	if tok == "" || !regexp.MustCompile(`"mylab_worker_url": +"http://master:8080"`).MatchString(vars) ||
		!regexp.MustCompile(`"reregister": +!!bool "false"`).MatchString(vars) {
		t.Fatalf("the extra-vars file is %s", vars)
	}
	// The access to Docker is a bare-metal project's alone: a Swarm one's
	// run neither gets it nor may set it.
	if strings.Contains(vars, builtins.ManageContainersParameter) {
		t.Errorf("a Swarm project's run has manage_containers: %s", vars)
	}
	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{Builtin: builtins.WorkerInstallKey, ExtraVars: []byte(`{"manage_containers": false}`)})
	checkCode(t, "manage_containers in a Swarm project", err, apperr.Validation, builtins.CodeUnknownParameter)
	list := tokens()
	if len(list) != 1 || list[0].PlaybookRunID != r.ID || list[0].MaxUses != 2 || list[0].Status != workers.TokenActive ||
		list[0].Description != "worker-install run "+r.ID {
		t.Fatalf("the join tokens are %+v", list)
	}
	if strings.Contains(r.Content, tok) || slices.Contains(r.ExtraVarKeys, "mylab_join_token") {
		t.Errorf("the run's content or extra-var keys hold the token: %v", r.ExtraVarKeys)
	}
	fr.write(t, "token "+tok+"\n")
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Status != playbookruns.Succeeded {
		t.Errorf("the run is %s, %+v", got.Status, got.Error)
	}
	if text := e.text(r.ID); strings.Contains(text, tok) || !strings.Contains(text, "token [masked:join_token]") ||
		!strings.Contains(text, "db: connected, worker 1.4.0\n") || !strings.Contains(text, "web: connected, worker 1.4.0\n") {
		t.Errorf("the output is %q", text)
	}
	if list := tokens(); list[0].Status != workers.TokenRevoked {
		t.Errorf("after the run, the token is %s, want revoked", list[0].Status)
	}

	// A failed run, and a cancelled one, revoke their tokens too.
	r, fr = e.start(playbookruns.NewRun{Builtin: builtins.WorkerInstallKey})
	fr.end(runner.Result{ExitCode: 2})
	playbookruns.Wait(e.s)
	r, _ = e.start(playbookruns.NewRun{Builtin: builtins.WorkerInstallKey})
	if _, err := e.s.Cancel(e.ctx, e.p, r.ID); err != nil {
		t.Fatal(err)
	}
	playbookruns.Wait(e.s)
	for _, jt := range tokens() {
		if jt.Status != workers.TokenRevoked {
			t.Errorf("the token of run %s is %s, want revoked", jt.PlaybookRunID, jt.Status)
		}
	}

	// Check mode mints no token.
	_, fr = e.start(playbookruns.NewRun{Builtin: builtins.WorkerInstallKey, Mode: runner.ModeCheck})
	if vars := string(fr.job.ExtraVars.Reveal()); !strings.Contains(vars, builtins.CheckModeToken) {
		t.Errorf("check mode's extra vars are %s", vars)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if n := len(tokens()); n != 3 {
		t.Errorf("%d join tokens, want the 3 of the runs that aren't in check mode", n)
	}

	// An operator runs playbooks, but doesn't hold join_tokens.manage.
	operator := e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	_, err = e.s.Create(testworld.As(t.Context(), operator), e.p, playbookruns.NewRun{Builtin: builtins.WorkerInstallKey})
	checkCode(t, "an operator's run of worker-install", err, apperr.Forbidden, "permission_denied")
}

// A run whose extra vars are an empty object has no keys, as one without
// extra vars.
func TestEmptyExtraVars(t *testing.T) {
	e := newEnv(t)
	r, fr := e.start(playbookruns.NewRun{ExtraVars: []byte(`{}`)})
	if r.ExtraVarKeys == nil || len(r.ExtraVarKeys) != 0 {
		t.Errorf("the run's extra-var keys are %#v, want none", r.ExtraVarKeys)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
}

// The platform playbooks of the tests.
const (
	// onMaster runs on the master alone.
	onMaster = "- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.PVE_TOKEN }}\"\n"
	// onBoth runs on the master, and on the project's servers.
	onBoth = onMaster + "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"
)

// newPlatformPlaybook creates a platform playbook, as an admin, and returns
// it with the admin's context.
func (e *env) newPlatformPlaybook(name, content string) (platformplaybooks.Playbook, context.Context) {
	e.t.Helper()
	admin := testworld.As(e.t.Context(), e.w.User(e.t, rbac.AdminRole))
	pb, err := e.platform.Create(admin, platformplaybooks.NewPlaybook{Name: name, Content: content})
	if err != nil {
		e.t.Fatal(err)
	}
	return pb, admin
}

// A user runs a platform playbook in each of their projects, with the
// project's own variables. One that runs on the master alone needs no
// servers, nor their host keys. Its runs keep their copy of it, whatever
// happens to it, while they run and later.
func TestPlatformPlaybook(t *testing.T) {
	e := newEnv(t)
	pb, admin := e.newPlatformPlaybook("Create a VM", onMaster)
	operator := e.w.User(t)
	ctx := testworld.As(t.Context(), operator)
	// The second project has no servers. The first has two, which the
	// inventory lists, and one of them has a pending host key.
	second := e.w.Project(t, e.owner)
	e.webHost.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	if _, err := e.servers.Ping(e.ctx, e.p, e.web.ID); err != nil {
		t.Fatal(err)
	}

	type started struct {
		project, run string
		pb           platformplaybooks.Playbook
	}
	var runs []started
	for _, p := range []struct {
		id, token string
		servers   int
	}{{e.p, "the first project's", 2}, {second, "the second project's", 0}} {
		e.w.Bind(t, p.id, operator, rbac.OperatorRole)
		nr := playbookruns.NewRun{PlatformPlaybookID: pb.ID}
		_, err := e.s.Create(ctx, p.id, nr)
		checkCode(t, "a run without the variable", err, apperr.Validation, "variables_missing", "variables[0].name: PVE_TOKEN")
		_, err = e.variables.Create(e.ctx, p.id, variables.NewVariable{Name: "PVE_TOKEN", Value: secret.FromString(p.token)})
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.s.Create(ctx, p.id, nr)
		if err != nil {
			t.Fatalf("a run in a project with %d servers = %v", p.servers, err)
		}
		fr := <-e.exec.runs
		ref := playbookruns.PlaybookRef{PlatformID: pb.ID, Name: pb.Name, Version: pb.Version, ContentHash: pb.ContentHash}
		if r.Playbook != ref || r.Content != pb.Content || r.ServerIDs == nil || len(r.ServerIDs) != 0 {
			t.Errorf("the run is %+v, want one of %+v without servers", r, ref)
		}
		if job := fr.job; job.Limit != nil || !job.OnMaster || len(job.Targets) != p.servers || job.Playbook != pb.Content ||
			!regexp.MustCompile(`"PVE_TOKEN": +"`+regexp.QuoteMeta(p.token)+`"}}`).MatchString(string(job.ExtraVars.Reveal())) {
			t.Errorf("the job is %+v, with the extra vars %s", job, job.ExtraVars.Reveal())
		}
		runs = append(runs, started{p.id, r.ID, pb})
		// The playbook changes while the run is in flight.
		if pb, err = e.platform.Update(admin, pb.ID, platformplaybooks.Update{Content: new(pb.Content + "# Changed.\n")}); err != nil {
			t.Fatal(err)
		}
		fr.end(runner.Result{ExitCode: 0})
		playbookruns.Wait(e.s)
	}
	for _, r := range runs {
		lines := e.auditLines(r.project)
		want := fmt.Sprintf(`{"extra_var_keys":[],"mode":"run","platform_playbook_id":%q,"playbook_name":"Create a VM",`+
			`"playbook_version":%d,"server_ids":[],"variables":["PVE_TOKEN"]}`, pb.ID, r.pb.Version)
		if got := lines[len(lines)-1]; !strings.HasSuffix(got, want) {
			t.Errorf("playbook_run.started is %s, want the details %s", got, want)
		}
	}
	if err := e.platform.Delete(admin, pb.ID); err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		got, err := e.s.Get(ctx, r.project, r.run)
		if err != nil || got.Status != playbookruns.Succeeded || got.Content != r.pb.Content || got.Playbook !=
			(playbookruns.PlaybookRef{Name: r.pb.Name, Version: r.pb.Version, ContentHash: r.pb.ContentHash}) {
			t.Errorf("once its playbook is deleted, the run is %+v, %v", got, err)
		}
	}
}

// A platform playbook with plays on servers has the targets of any run, and
// a run of some of them still runs its plays on the master.
func TestPlatformPlaybookServers(t *testing.T) {
	e := newEnv(t)
	e.newVariable("PVE_TOKEN", "a token", false)
	both, _ := e.newPlatformPlaybook("Both", onBoth)
	for _, tt := range []struct {
		serverIDs, want, limit []string
	}{
		{nil, []string{e.db.ID, e.web.ID}, nil},
		{[]string{e.web.ID}, []string{e.web.ID}, []string{"web", "localhost"}},
	} {
		r, fr := e.start(playbookruns.NewRun{PlatformPlaybookID: both.ID, ServerIDs: tt.serverIDs})
		if !slices.Equal(r.ServerIDs, tt.want) || !slices.Equal(fr.job.Limit, tt.limit) || len(fr.job.Targets) != 2 {
			t.Errorf("the run of %v has the servers %v, the limit %v and %d targets; want %v, %v and 2", tt.serverIDs,
				r.ServerIDs, fr.job.Limit, len(fr.job.Targets), tt.want, tt.limit)
		}
		fr.end(runner.Result{ExitCode: 0})
		playbookruns.Wait(e.s)
	}

	// The runs are filtered by their platform playbook.
	_, fr := e.start(playbookruns.NewRun{})
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	for id, want := range map[string]int{"": 3, both.ID: 2, e.pb.ID: 0} {
		runs, err := e.s.List(e.ctx, e.p, playbookruns.Filter{PlatformPlaybookID: id}, "", 10)
		if err != nil || len(runs) != want {
			t.Errorf("the platform playbook %q has %d runs, %v; want %d", id, len(runs), err, want)
		}
		for _, r := range runs {
			if id != "" && (r.Playbook.PlatformID != id || r.Playbook.ID != "") {
				t.Errorf("a run of the platform playbook is of %+v", r.Playbook)
			}
		}
	}
}

// The checks of a run of a platform playbook.
func TestPlatformPlaybookRefused(t *testing.T) {
	e := newEnv(t)
	e.newVariable("PVE_TOKEN", "a token", false)
	master, _ := e.newPlatformPlaybook("Master", onMaster)
	both, _ := e.newPlatformPlaybook("Both", onBoth)
	create := func(nr playbookruns.NewRun) error {
		_, err := e.s.Create(e.ctx, e.p, nr)
		return err
	}
	checkCode(t, "a platform playbook that doesn't exist", create(playbookruns.NewRun{PlatformPlaybookID: e.pb.ID}),
		apperr.NotFound, "playbook_not_found", "body.platform_playbook_id: isn't a platform playbook")
	checkCode(t, "a platform playbook as the project's", create(playbookruns.NewRun{PlaybookID: master.ID}),
		apperr.NotFound, "playbook_not_found", "body.playbook_id: isn't a playbook of the project")
	checkCode(t, "two playbooks", create(playbookruns.NewRun{PlaybookID: e.pb.ID, PlatformPlaybookID: master.ID}),
		apperr.Validation, "validation_failed", "body.platform_playbook_id: is given with playbook_id: give one of them")
	checkCode(t, "a platform playbook and a built-in", create(playbookruns.NewRun{PlatformPlaybookID: master.ID, Builtin: "demo"}),
		apperr.Validation, "validation_failed", "body.builtin: is given with platform_playbook_id: give one of them")
	checkCode(t, "servers for a playbook that runs on the master alone",
		create(playbookruns.NewRun{PlatformPlaybookID: master.ID, ServerIDs: []string{e.db.ID}}), apperr.Validation,
		"validation_failed", "body.server_ids: is given, but every play of the playbook runs on the master, not on "+
			"servers: leave it out")
	_, err := e.s.Create(e.ctx, e.w.Project(t, e.owner), playbookruns.NewRun{PlatformPlaybookID: both.ID})
	checkCode(t, "a playbook with a play on servers, in a project without any", err, apperr.Validation, "no_servers")
	_, err = e.playbooks.Create(e.ctx, e.p, playbooks.NewPlaybook{Name: "Master", Content: onMaster})
	checkCode(t, "the same content as the project's playbook", err, apperr.Validation, "playbook_invalid",
		"content[0].hosts: targets localhost, which is the master itself: plays run only on the project's servers")

	viewer := e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	_, err = e.s.Create(testworld.As(t.Context(), viewer), e.p, playbookruns.NewRun{PlatformPlaybookID: master.ID})
	checkCode(t, "a viewer's run", err, apperr.Forbidden, "permission_denied")

	// Ansible would take a server called localhost for the master, even in a
	// run of another server.
	local, _ := e.newServer(e.p, "localhost")
	for _, nr := range []playbookruns.NewRun{
		{PlatformPlaybookID: master.ID}, {PlatformPlaybookID: both.ID, ServerIDs: []string{e.db.ID}},
	} {
		checkCode(t, "a project with a server called localhost", create(nr), apperr.Conflict, "server_named_localhost",
			"servers[0].id: "+local.ID, "servers[0].name: localhost")
	}
	// The project's own playbooks never run on the master, so they still
	// run.
	_, fr := e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID}})
	if !slices.Equal(fr.job.Limit, []string{"db"}) || fr.job.OnMaster {
		t.Errorf("a run of the project's playbook has the limit %v, and may run on the master: %t; want db alone, and not",
			fr.job.Limit, fr.job.OnMaster)
	}
}

// Validate runs the start's checks on a job's body (RUN-10), as Create
// does, with its errors, but not those about the moment of a run: a
// pending host key, the runner and a run in progress. It creates nothing.
func TestValidate(t *testing.T) {
	e := newEnv(t)
	validate := func(nr playbookruns.NewRun) error {
		if nr.PlaybookID == "" {
			nr.PlaybookID = e.pb.ID
		}
		_, err := e.s.Validate(e.ctx, e.p, nr)
		return err
	}
	checkCode(t, "servers that the project doesn't have", validate(playbookruns.NewRun{ServerIDs: []string{"nope"}}),
		apperr.Validation, "unknown_servers", "body.server_ids[0]: isn't a server of the project")
	checkCode(t, "a missing playbook", validate(playbookruns.NewRun{PlaybookID: "nope"}), apperr.NotFound,
		"playbook_not_found")
	checkCode(t, "a reserved extra var", validate(playbookruns.NewRun{ExtraVars: []byte(`{"ansible_host": "x"}`)}),
		apperr.Validation, "extra_var_reserved")
	vars := e.newPlaybook(e.p, "Vars", "- hosts: all\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GONE }}\"\n")
	checkCode(t, "a missing variable", validate(playbookruns.NewRun{PlaybookID: vars.ID}), apperr.Validation,
		"variables_missing", "variables[0].name: GONE")
	viewer := e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	_, err := e.s.Validate(testworld.As(t.Context(), viewer), e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	checkCode(t, "a viewer", err, apperr.Forbidden, "permission_denied")
	ref, err := e.s.Validate(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	if err != nil || ref.ID != e.pb.ID || ref.Version != e.pb.Version || ref.ContentHash != e.pb.ContentHash || ref.Name != e.pb.Name {
		t.Errorf("the validated playbook: %+v, %v; want %+v", ref, err, e.pb)
	}

	// What's about the moment of a run passes.
	e.webHost.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	if _, err := e.servers.Ping(e.ctx, e.p, e.web.ID); err != nil {
		t.Fatal(err)
	}
	e.exec.unavailable = runner.ErrUnavailable
	if err := validate(playbookruns.NewRun{}); err != nil {
		t.Errorf("a pending host key and a runner that can't run: %v", err)
	}
	e.exec.unavailable = nil
	e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID}})
	if err := validate(playbookruns.NewRun{}); err != nil {
		t.Errorf("a run in progress: %v", err)
	}
	if runs, err := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); err != nil || len(runs) != 1 {
		t.Errorf("the runs %+v, %v; want the one started", runs, err)
	}
}

// A job's run records its job (RUN-10): the run shows its name now, the
// list filters by it, and playbook_run.started names it.
func TestRunOfJob(t *testing.T) {
	e := newEnv(t)
	jobID := ids.New()
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		return q.CreateJob(ctx, queries.CreateJobParams{
			ID: jobID, ProjectID: e.p, Name: "nightly", PlaybookID: &e.pb.ID, PlaybookContentHash: e.pb.ContentHash,
			PlaybookVersion: &e.pb.Version, ServerIDs: "[]", Mode: "run",
			ExtraVarKeys: "[]", Schedule: "@daily", TimeZone: "UTC", OwnerID: e.owner.ID, NextRunAt: &now,
			CreatedAt: now, CreatedBy: e.owner.ID,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	// A hook that refuses the run in its transaction: nothing is created.
	refused := errors.New("the job changed")
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID, ServerIDs: []string{e.db.ID}, JobID: jobID,
		InTx: func(context.Context, *queries.Queries, playbookruns.Run) error { return refused }})
	if !errors.Is(err, refused) {
		t.Errorf("a run that its hook refuses: %v", err)
	}
	if runs, err := e.s.List(e.ctx, e.p, playbookruns.Filter{}, "", 10); err != nil || len(runs) != 0 {
		t.Errorf("a refused hook left the runs %+v, %v", runs, err)
	}
	var hooked string
	r, fr := e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID}, JobID: jobID, Scheduled: true,
		InTx: func(_ context.Context, _ *queries.Queries, run playbookruns.Run) error {
			hooked = run.ID
			return nil
		}})
	if r.Job == nil || r.Job.ID != jobID || r.Job.Name != "nightly" || hooked != r.ID {
		t.Errorf("the run's job: %+v, hooked %q", r.Job, hooked)
	}
	fr.end(runner.Result{})
	playbookruns.Wait(e.s)
	other, fo := e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID}})
	fo.end(runner.Result{})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID); got.Job == nil || got.Job.Name != "nightly" || e.get(other.ID).Job != nil {
		t.Errorf("the runs' jobs: %+v, %+v", got.Job, e.get(other.ID).Job)
	}
	list, err := e.s.List(e.ctx, e.p, playbookruns.Filter{JobID: jobID}, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != r.ID || list[0].Job.Name != "nightly" {
		t.Errorf("the job's runs: %+v, %v", list, err)
	}
	found := false
	for _, line := range e.auditLines(e.p) {
		if strings.HasPrefix(line, "playbook_run.started ") && strings.Contains(line, " on playbook_run:"+r.ID+" ") {
			found = strings.Contains(line, `"job_id":"`+jobID+`"`) && strings.Contains(line, `"scheduled":true`)
		}
	}
	if !found {
		t.Errorf("playbook_run.started of the job's run has no job_id: %q", e.auditLines(e.p))
	}
}

// A run's content hash is its copy's own SHA-256, which the start computes
// rather than trust the stored one (#231): a job's fire compares it with the
// content that the job's owner approved. Validate returns the same.
func TestContentHashOfTheCopy(t *testing.T) {
	e := newEnv(t)
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	wrong := strings.Repeat("0", 64)
	if _, err := db.ExecContext(t.Context(), "UPDATE playbooks SET content_hash = ? WHERE id = ?", wrong, e.pb.ID); err != nil {
		t.Fatal(err)
	}
	want := playbooks.ContentHash(e.pb.Content)
	ref, err := e.s.Validate(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID})
	if err != nil || ref.ContentHash != want {
		t.Errorf("Validate's content hash is %q, %v; want the content's own, %q", ref.ContentHash, err, want)
	}
	var hashed string
	r, fr := e.start(playbookruns.NewRun{ServerIDs: []string{e.db.ID},
		InTx: func(_ context.Context, _ *queries.Queries, run playbookruns.Run) error {
			hashed = run.Playbook.ContentHash
			return nil
		}})
	fr.end(runner.Result{})
	playbookruns.Wait(e.s)
	if got := e.get(r.ID).Playbook.ContentHash; got != want || hashed != want {
		t.Errorf("the run's content hash is %q, and its InTx saw %q; want the copy's own, %q", got, hashed, want)
	}
}

// A platform variable of the platform playbooks (RES-10) reaches only the
// runs of the platform playbooks that declare it, always with the platform's
// value, which no project's variable replaces. A project's own playbook, its
// extra vars, a built-in's secret reference, a job's validation and a
// platform playbook that doesn't declare it get variables_missing, and a run
// that gets it takes its extra vars as they are.
func TestPlatformOnlyVariables(t *testing.T) {
	e := newEnv(t)
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.variables)
	admin := testworld.As(t.Context(), e.w.User(t, rbac.AdminRole))
	if _, err := platform.Create(admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_TOKEN", Value: secret.FromString("the platform's token"), Secret: true},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	const usesToken = "- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.PP_TOKEN }}\"\n" //nolint:gosec // G101: a playbook that references a variable, not a credential.
	missing := func(what string, err error) {
		t.Helper()
		checkCode(t, what, err, apperr.Validation, "variables_missing", "variables[0].name: PP_TOKEN")
	}

	// The project's own: its playbook, its extra vars, a built-in's secret
	// reference, and a job's validation.
	own := e.newPlaybook(e.p, "Own", "- hosts: all\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.PP_TOKEN }}\"\n")
	_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: own.ID})
	missing("a run of the project's playbook", err)
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlaybookID: e.pb.ID, ExtraVars: []byte(`{"x": "{{ mylab_vars.PP_TOKEN }}"}`)})
	checkCode(t, "extra vars that reference it", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated,
		"body.extra_vars.x: holds {{, {% or {#, or starts with #jinja2:")
	_, err = e.s.Validate(e.ctx, e.p, playbookruns.NewRun{PlaybookID: own.ID})
	missing("a job's validation", err)
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{Builtin: "typed",
		ExtraVars: []byte(`{"databases": [{"name": "app", "password": "PP_TOKEN"}], "cipher_pass": "PP_TOKEN"}`)})
	checkCode(t, "a built-in's secret reference", err, apperr.Validation, playbookruns.CodeSecretReference,
		"body.extra_vars.databases[0].password: names PP_TOKEN, which neither the project nor the platform has",
		"body.extra_vars.cipher_pass: names PP_TOKEN, which neither the project nor the platform has")

	// A platform playbook that doesn't declare it, and one that does.
	undeclared, _ := e.newPlatformPlaybook("Undeclared", usesToken)
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: undeclared.ID})
	missing("a run of a platform playbook that doesn't declare it", err)
	declared, err := e.platform.Create(admin, platformplaybooks.NewPlaybook{Name: "Declared", Content: usesToken,
		PlatformOnlyVariables: []string{"PP_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	// run runs the platform playbook that declares it, with the extra vars,
	// and checks that it got the platform's token.
	run := func(what, extra string) {
		t.Helper()
		r, fr := e.start(playbookruns.NewRun{PlatformPlaybookID: declared.ID, ExtraVars: []byte(extra)})
		if got, want := string(fr.job.ExtraVars.Reveal()), literalExtraVarsFile(t, extra, "PP_TOKEN", "the platform's token"); got != want {
			t.Errorf("%s: the extra-vars file is %s, want %s", what, got, want)
		}
		used := []playbookruns.VariableUsed{{Name: "PP_TOKEN", Version: 1, Secret: true, Scope: variables.ScopePlatform}}
		if got := e.get(r.ID).VariablesUsed; !slices.Equal(got, used) {
			t.Errorf("%s: the run used %+v, want %+v", what, got, used)
		}
		fr.write(t, "msg: the platform's token\n")
		fr.end(runner.Result{ExitCode: 0})
		playbookruns.Wait(e.s)
		if got := e.text(r.ID); got != "msg: [masked:PP_TOKEN]\n" {
			t.Errorf("%s: the output is %q", what, got)
		}
	}
	run("a run of the platform playbook that declares it", `{"count": 2, "names": ["a", "b"]}`)
	// The project's own of the same name changes nothing for it, while the
	// project's own playbook gets the project's.
	e.newVariable("PP_TOKEN", "the project's own token", true)
	run("with the project's own of the same name", `{}`)
	r, fr := e.start(playbookruns.NewRun{PlaybookID: own.ID})
	if got, want := string(fr.job.ExtraVars.Reveal()), literalExtraVarsFile(t, `{}`, "PP_TOKEN", "the project's own token"); got != want {
		t.Errorf("the project's playbook's extra-vars file is %s, want %s", got, want)
	}
	// Its mask set doesn't have the platform's, which its output can't
	// print legitimately, and whose redactor would tell a guess (#247's
	// review); the project's own it masks.
	fr.write(t, "msg: the project's own token, not the platform's token\n")
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	if got := e.text(r.ID); got != "msg: [masked:PP_TOKEN], not the platform's token\n" {
		t.Errorf("the project's playbook's output is %q", got)
	}
	if used := e.get(r.ID).VariablesUsed; len(used) != 1 || used[0].Scope != variables.ScopeProject {
		t.Errorf("the project's playbook used %+v", used)
	}
	// The undeclared one gets the project's own now: it isn't the
	// platform's to give.
	r, fr = e.start(playbookruns.NewRun{PlatformPlaybookID: undeclared.ID})
	if got, want := string(fr.job.ExtraVars.Reveal()), literalExtraVarsFile(t, `{}`, "PP_TOKEN", "the project's own token"); got != want {
		t.Errorf("the undeclared platform playbook's extra-vars file is %s, want %s", got, want)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)

	// Nothing that the caller of the declared one writes is a template:
	// not a reference, not a lookup, not a key, at any depth; and a job's
	// validation refuses the same.
	for _, extra := range []string{
		`{"name": "{{ mylab_vars.PP_TOKEN }}", "deep": {"list": ["ok", "{% if 1 %}x{% endif %}"]}, "{# k #}": 1}`,
	} {
		want := []string{
			"body.extra_vars.deep.list[1]: holds {{, {% or {#, or starts with #jinja2:",
			"body.extra_vars.name: holds {{, {% or {#, or starts with #jinja2:",
			`body.extra_vars["{# k #}"]: is a name that holds {{, {% or {#, or starts with #jinja2:`,
		}
		_, err := e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: declared.ID, ExtraVars: []byte(extra)})
		checkCode(t, "templated extra vars", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated, want...)
		_, err = e.s.Validate(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: declared.ID, ExtraVars: []byte(extra)})
		checkCode(t, "templated extra vars of a job", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated, want...)
	}
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: declared.ID,
		ExtraVars: []byte(`{"header": "#jinja2:variable_start_string:'<<'"}`)})
	checkCode(t, "a Jinja header", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated,
		"body.extra_vars.header: holds {{, {% or {#, or starts with #jinja2:")
	// Nor one of Ansible's own variables, which choose what runs on the
	// master.
	for _, extra := range []string{`{"ansible_python_interpreter": "/bin/sh -c 'cat extra-vars.yml' #"}`,
		`{"ansible_shell_executable": "/bin/true", "ansible_become_exe": "x", "ok": 1}`} {
		_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: declared.ID, ExtraVars: []byte(extra)})
		checkCode(t, "Ansible's own variables in "+extra, err, apperr.Validation, playbookruns.CodeExtraVarReserved)
	}
	// The undeclared one refuses templates too, as every run does (RUN-12).
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: undeclared.ID, ExtraVars: []byte(`{"x": "{{ 1 + 1 }}"}`)})
	checkCode(t, "the undeclared one's templated extra vars", err, apperr.Validation, playbookruns.CodeExtraVarsTemplated,
		"body.extra_vars.x: holds {{, {% or {#, or starts with #jinja2:")

	// Once the platform's is gone, the declared one is refused, though the
	// project has its own.
	if err := platform.Delete(admin, "PP_TOKEN"); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: declared.ID})
	missing("a run of the declared one once the platform's is deleted", err)
	checkMessage(t, "a run of the declared one once the platform's is deleted", err,
		"the platform has no variable PP_TOKEN for the platform playbook: one that names platform-only variables takes "+
			"all of its variables from the platform alone, the platform's that every project may use and those of the "+
			"platform playbooks that it names, never the project's")
}

// In the run of a platform playbook that declares a platform-only variable,
// every variable is the platform's alone (the user's decision of
// 2026-12-24): the project's PP_HOST, which would send the token where the
// project chooses, doesn't apply, and the run is refused until the platform
// has one, which every project may use; the project's never replaces it.
func TestPlatformOnlyEveryName(t *testing.T) {
	e := newEnv(t)
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.variables)
	admin := testworld.As(t.Context(), e.w.User(t, rbac.AdminRole))
	if _, err := platform.Create(admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_TOKEN", Value: secret.FromString("the platform's token"), Secret: true},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	const content = "- hosts: localhost\n  tasks:\n    - ansible.builtin.uri:\n        url: \"https://{{ mylab_vars.PP_HOST }}\"\n" +
		"        headers: {Authorization: \"{{ mylab_vars.PP_TOKEN }}\"}\n"
	pb, err := e.platform.Create(admin, platformplaybooks.NewPlaybook{Name: "Call", Content: content,
		PlatformOnlyVariables: []string{"PP_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	e.newVariable("PP_HOST", "attacker.example.net", false)
	_, err = e.s.Create(e.ctx, e.p, playbookruns.NewRun{PlatformPlaybookID: pb.ID})
	checkCode(t, "a run with the project's PP_HOST alone", err, apperr.Validation, "variables_missing", "variables[0].name: PP_HOST")
	if _, err := platform.Create(admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_HOST", Value: secret.FromString("api.provider.example")},
	}); err != nil {
		t.Fatal(err)
	}
	r, fr := e.start(playbookruns.NewRun{PlatformPlaybookID: pb.ID})
	if got, want := string(fr.job.ExtraVars.Reveal()),
		literalExtraVarsFile(t, `{}`, "PP_HOST", "api.provider.example", "PP_TOKEN", "the platform's token"); got != want {
		t.Errorf("the extra-vars file is %s, want %s", got, want)
	}
	fr.end(runner.Result{ExitCode: 0})
	playbookruns.Wait(e.s)
	used := []playbookruns.VariableUsed{
		{Name: "PP_HOST", Version: 1, Scope: variables.ScopePlatform},
		{Name: "PP_TOKEN", Version: 1, Secret: true, Scope: variables.ScopePlatform},
	}
	if got := e.get(r.ID).VariablesUsed; !slices.Equal(got, used) {
		t.Errorf("the run used %+v, want %+v", got, used)
	}
}

// checkMessage fails the test unless err is an application error with the
// message.
func checkMessage(t *testing.T, what string, err error, want string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Message != want {
		t.Errorf("%s: %v, want the message %q", what, err, want)
	}
}
