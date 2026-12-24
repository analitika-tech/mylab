package deployments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/master/platformvariables"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// The values that must never be stored, nor shown.
const (
	dbPassword       = "correct horse battery staple" //nolint:gosec // G101: a test's value.
	registryPassword = "registry-password-of-the-lab" //nolint:gosec // G101: a test's value.
)

// stackFile is the file of the tests' stack, with a config, a secret and
// an image of the lab's registry.
const stackFile = `services:
  web:
    image: registry:5000/whoami:${TAG}
    configs: [app]
    secrets: [db_password]
configs:
  app:
    content: "greeting: ${GREETING}\n"
secrets:
  db_password:
    environment: DB_PASSWORD
`

// fakeOrchestrator deploys as the test says.
type fakeOrchestrator struct {
	// The queries and the logs, which these tests don't use.
	orchestrator.Orchestrator
	mu        sync.Mutex
	available error
	deploy    func(ctx context.Context, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error)
	remove    func(ctx context.Context, stack string, run orchestrator.Run) (orchestrator.Result, error)
	// preview answers the previews (DEP-09).
	preview  func(ctx context.Context, payload json.RawMessage) (protocol.StackPreview, error)
	payloads []json.RawMessage
}

func (f *fakeOrchestrator) Preview(ctx context.Context, _ string, payload json.RawMessage) (protocol.StackPreview, error) {
	f.mu.Lock()
	f.payloads = append(f.payloads, append(json.RawMessage(nil), payload...))
	preview := f.preview
	f.mu.Unlock()
	if preview == nil {
		return protocol.StackPreview{}, errors.New("no preview in this test")
	}
	return preview(ctx, payload)
}

func (f *fakeOrchestrator) Available(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available
}

func (f *fakeOrchestrator) Deploy(ctx context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	f.mu.Lock()
	f.payloads = append(f.payloads, append(json.RawMessage(nil), payload...))
	deploy := f.deploy
	f.mu.Unlock()
	return deploy(ctx, payload, run)
}

func (f *fakeOrchestrator) Remove(ctx context.Context, _, stack string, run orchestrator.Run) (orchestrator.Result, error) {
	f.mu.Lock()
	remove := f.remove
	f.mu.Unlock()
	if remove == nil {
		return orchestrator.Result{}, errors.New("no removal in this test")
	}
	return remove(ctx, stack, run)
}

// env is a project with a stack, its variables, a registry, a manager's
// worker, and the deployments' service with a fake orchestrator.
type env struct {
	t        *testing.T
	w        *testworld.World
	s        *deployments.Service
	stacks   *stacks.Service
	projects *projects.Service
	vars     *variables.Service
	orc      *fakeOrchestrator
	owner    users.User
	ctx      context.Context
	project  string
	stack    stacks.Stack
	target   orchestrator.Target
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
	orc := &fakeOrchestrator{deploy: succeed}
	e := &env{t: t, w: w, stacks: st, projects: prj, vars: vars, orc: orc, owner: w.User(t)}
	e.s = deployments.New(deployments.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, MaskSets: vars, Planner: plan.New(vars, regs, 0),
		Orchestrators: orchestrator.New(orc), Audit: w.Audit, Publisher: nopPublisher{}, Log: log,
	})
	t.Cleanup(func() {
		if err := e.s.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	e.project = w.Project(t, e.owner)
	e.ctx = testworld.As(t.Context(), e.owner)
	for _, v := range []variables.NewVariable{
		{Name: "TAG", Value: secret.FromString("1.10")},
		{Name: "GREETING", Value: secret.FromString("hello")},
		{Name: "DB_PASSWORD", Secret: true, Value: secret.FromString(dbPassword)},
	} {
		if _, err := vars.Create(e.ctx, e.project, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := regs.Create(e.ctx, e.project, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: secret.FromString(registryPassword),
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	if e.stack, _, err = st.Create(e.ctx, e.project, stacks.NewStack{Name: "hello", Content: stackFile}); err != nil {
		t.Fatal(err)
	}
	e.target = e.worker(keys)
	return e
}

// worker stores a manager's worker of the project, which the fake
// orchestrator dispatches to.
func (e *env) worker(keys *sshkeys.Service) orchestrator.Target {
	e.t.Helper()
	k, err := keys.Create(e.ctx, e.project, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		e.t.Fatal(err)
	}
	t := orchestrator.Target{WorkerID: ids.New(), ServerID: ids.New(), ServerName: "vm-1"}
	err = e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		if _, err := q.CreateServer(ctx, queries.CreateServerParams{
			ID: t.ServerID, ProjectID: e.project, Name: "vm-1", Address: "192.0.2.1", Port: 22, SSHUser: "root",
			SSHKeyID: k.ID, ClusterRole: "manager", HostKeyType: "ssh-ed25519", HostKey: "AAAA",
			HostKeyFingerprint: "SHA256:x", CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		}); err != nil {
			return err
		}
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: t.WorkerID, ProjectID: e.project, CredentialHash: strings.Repeat("0", 64), ServerID: &t.ServerID, Hostname: "vm-1",
			OS: "linux", Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: now,
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return t
}

type nopPublisher struct{}

func (nopPublisher) Updated(context.Context, deployments.Deployment) error { return nil }

// succeed dispatches the deploy to the env's worker, which prints what
// the request holds, and the secrets in plain text, as a careless program
// might, and exits 0.
func succeed(_ context.Context, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.DeployStackRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-1"})
	_, _ = fmt.Fprintf(run.Output, "Creating service %s_web\n", req.Stack)
	for _, o := range req.Objects {
		_, _ = fmt.Fprintf(run.Output, "the %s %s holds %s\n", o.Kind, o.Name, o.Data)
	}
	for _, a := range req.RegistryAuth {
		_, _ = fmt.Fprintf(run.Output, "signing in to %s as %s with %s\n", a.Host, a.Username, a.Password)
	}
	return orchestrator.Result{ExitCode: 0}, nil
}

// theWorker is the env's worker, which succeed dispatches to.
var theWorker sync.Map

func workerOf(run orchestrator.Run) string {
	v, _ := theWorker.Load("id")
	s, _ := v.(string)
	return s
}

// wait waits until the deployment has finished, and returns it.
func (e *env) wait(id string) deployments.Deployment {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		d, err := e.s.Get(e.ctx, e.project, id)
		if err != nil {
			e.t.Fatal(err)
		}
		if d.Finished() {
			return d
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("the deployment is still %s", d.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// text returns the deployment's stored output.
func (e *env) text(id string) string {
	e.t.Helper()
	out, err := e.s.Output(e.ctx, e.project, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var b strings.Builder
	if err := out.WriteText(e.t.Context(), &b); err != nil {
		e.t.Fatal(err)
	}
	return b.String()
}

func code(err error) string {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code
	}
	return fmt.Sprint(err)
}

// A deployment records whose each of its variables was, and its output masks
// the platform's secrets, one that the project overrides included.
func TestPlatformVariables(t *testing.T) {
	e := newEnv(t)
	platform := platformvariables.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit, e.vars)
	admin := testworld.As(t.Context(), e.w.User(t, rbac.AdminRole))
	for _, v := range []variables.NewVariable{
		{Name: "GREETING", Value: secret.FromString("the platform's hello")},
		{Name: "DB_PASSWORD", Secret: true, Value: secret.FromString("the platform's password")},
	} {
		if _, err := platform.Create(admin, platformvariables.NewVariable{NewVariable: v}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.vars.Delete(e.ctx, e.project, "GREETING"); err != nil {
		t.Fatal(err)
	}
	theWorker.Store("id", e.target.WorkerID)
	e.orc.deploy = func(ctx context.Context, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
		res, err := succeed(ctx, payload, run)
		_, _ = io.WriteString(run.Output, "printed the platform's password and "+dbPassword+"\n")
		return res, err
	}
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	want := []plan.Used{
		{Name: "DB_PASSWORD", Version: 1, Secret: true, Scope: variables.ScopeProject},
		{Name: "GREETING", Version: 1, Scope: variables.ScopePlatform},
		{Name: "TAG", Version: 1, Scope: variables.ScopeProject},
	}
	if d = e.wait(d.ID); !slices.Equal(d.VariablesUsed, want) {
		t.Errorf("the deployment used %+v, want %+v", d.VariablesUsed, want)
	}
	if got := e.text(d.ID); !strings.Contains(got, "printed [masked:DB_PASSWORD] and [masked:DB_PASSWORD]\n") {
		t.Errorf("the output is %q", got)
	}
}

// A deploy runs the plan of the stack's latest revision on a manager's
// worker: it's recorded queued, then running on the worker, then
// succeeded, with the revision; its output starts with the master's lines,
// and has no secret. The same revision deployed again is another
// deployment.
func TestDeploy(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != stacks.StatusQueued || d.RevisionNumber != 1 || d.Timeout != deployments.DefaultTimeout ||
		len(d.VariablesUsed) != 3 || d.CreatedBy != e.owner.ID {
		t.Errorf("the new deployment is %+v", d)
	}
	d = e.wait(d.ID)
	if d.Status != stacks.StatusSucceeded || d.WorkerID != e.target.WorkerID || d.StartedAt.IsZero() ||
		d.FinishedAt.IsZero() || d.RevisionNumber != 1 {
		t.Errorf("the deployment ended %+v", d)
	}
	text := e.text(d.ID)
	want := "[mylab] deploying revision 1 of the stack hello\n[mylab] variables: DB_PASSWORD, GREETING, TAG\n" +
		"[mylab] on the server vm-1, by its worker " + e.target.WorkerID + "\nCreating service hello_web\n"
	if !strings.HasPrefix(text, want) {
		t.Errorf("the output is %q, want it to start with %q", text, want)
	}
	if !strings.Contains(text, "[masked:DB_PASSWORD]") || !strings.Contains(text, "[masked:registry]") ||
		strings.Contains(text, dbPassword) || strings.Contains(text, registryPassword) {
		t.Errorf("the output isn't masked: %q", text)
	}
	if len(e.orc.payloads) != 1 || !strings.Contains(string(e.orc.payloads[0]), `"stack":"hello"`) {
		t.Errorf("the orchestrator got %d payloads", len(e.orc.payloads))
	}

	again, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{Timeout: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(again.ID)
	list, err := e.s.List(e.ctx, e.project, e.stack.ID, deployments.Filter{}, "", 10)
	if err != nil || len(list) != 2 || list[0].ID != again.ID || list[1].ID != d.ID || list[0].RevisionNumber != 1 {
		t.Errorf("the stack's deployments are %+v, %v", list, err)
	}
	if list, _ := e.s.List(e.ctx, e.project, e.stack.ID, deployments.Filter{Status: stacks.StatusFailed}, "", 10); len(list) != 0 {
		t.Errorf("the failed deployments are %+v", list)
	}
	searchDB(t, e.w.DB, dbPassword, registryPassword)
}

// searchDB fails the test when the database, every page of a backup of
// it, holds one of the secrets, in plain text.
func searchDB(t *testing.T, db *store.DB, secrets ...string) {
	t.Helper()
	searchDBFor(t, db, []string{"hello_web", "services:"}, secrets...)
}

// searchDBFor fails when the database holds any of the secrets, once a
// backup of it is found to hold one of the markers.
func searchDBFor(t *testing.T, db *store.DB, markers []string, secrets ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := db.Backup(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 4096 || !slices.ContainsFunc(markers, func(m string) bool { return bytes.Contains(b, []byte(m)) }) {
		t.Fatalf("the backup of %d bytes holds none of %v", len(b), markers)
	}
	for _, sec := range secrets {
		if bytes.Contains(b, []byte(sec)) {
			t.Errorf("the database holds the secret %q", sec)
		}
	}
}

// A stack that references no variable deploys, and used none.
func TestNoVariables(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	st, _, err := e.stacks.Create(e.ctx, e.project, stacks.NewStack{Name: "tools",
		Content: "services:\n  sleeper:\n    image: registry:5000/busybox\n    command: [\"sleep\", \"3600\"]\n"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.s.Create(e.ctx, e.project, st.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded || d.VariablesUsed == nil || len(d.VariablesUsed) != 0 {
		t.Errorf("the deployment is %+v", d)
	}
	if text := e.text(d.ID); !strings.Contains(text, "[mylab] variables: none\n") {
		t.Errorf("the output is %q", text)
	}
}

// A deploy's checks come before anything is created: a stale revision is
// 409, a cluster without a manager's worker 503, a timeout out of range
// 422.
func TestRefusals(t *testing.T) {
	e := newEnv(t)
	_, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{ExpectedRevision: new(int64(2))})
	if code(err) != "stale_revision" {
		t.Errorf("a stale revision = %v", err)
	}
	_, err = e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{Timeout: 30 * time.Second})
	if code(err) != "validation_failed" {
		t.Errorf("a timeout of 30 s = %v", err)
	}
	e.orc.available = orchestrator.ErrClusterUnavailable
	_, err = e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if code(err) != "cluster_unavailable" {
		t.Errorf("without a manager = %v", err)
	}
	_, err = e.s.Create(e.ctx, e.project, ids.New(), deployments.NewDeployment{})
	if code(err) != "stack_not_found" {
		t.Errorf("a stack that doesn't exist = %v", err)
	}
	if list, _ := e.s.List(e.ctx, e.project, e.stack.ID, deployments.Filter{}, "", 10); len(list) != 0 {
		t.Errorf("the refusals created %+v", list)
	}
}

// block is a deploy that's dispatched, when dispatch is set, prints a
// line, and waits until it's cancelled, or released.
func block(dispatch bool, release <-chan struct{}) func(context.Context, json.RawMessage, orchestrator.Run) (orchestrator.Result, error) {
	return func(ctx context.Context, _ json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
		if dispatch {
			v, _ := theWorker.Load("id")
			id, _ := v.(string)
			run.Dispatched(orchestrator.Target{WorkerID: id, ServerName: "vm-1"})
			_, _ = io.WriteString(run.Output, "Updating service hello_web\n")
		}
		select {
		case <-ctx.Done():
			return orchestrator.Result{}, context.Cause(ctx)
		case <-release:
			return orchestrator.Result{ExitCode: 0}, nil
		}
	}
}

// One deployment of a stack is active at a time, however many requests
// race: each replaces the one before it (DEP-10), or is a 409
// deployment_in_progress, when another one took its place meanwhile. Once
// released, the last succeeds, and the others were cancelled.
func TestOneAtATime(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	release := make(chan struct{})
	e.orc.deploy = block(true, release)
	const n = 5
	errs := make(chan error, n)
	var ok sync.Map
	for range n {
		go func() {
			d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
			if err == nil {
				ok.Store(d.ID, true)
			}
			errs <- err
		}()
	}
	created := 0
	for range n {
		err := <-errs
		switch code(err) {
		case "<nil>":
			created++
		case "deployment_in_progress":
		default:
			t.Errorf("a racing deploy = %v", err)
		}
	}
	if created == 0 {
		t.Fatal("no deployment was created")
	}
	close(release)
	statuses := map[string]int{}
	ok.Range(func(k, _ any) bool {
		statuses[e.wait(k.(string)).Status]++
		return true
	})
	if statuses[stacks.StatusSucceeded] != 1 || statuses[stacks.StatusCancelled] != created-1 {
		t.Errorf("the %d deployments ended %v", created, statuses)
	}
}

// A deploy replaces the stack's deployment that still runs (DEP-10): it
// cancels it, waits until it ended, and says so in its output. A caller
// who may not cancel deployments gets the 409 deployment_in_progress,
// which names it, and so does one that doesn't end in time.
func TestReplace(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	e.orc.deploy = block(true, nil)
	first, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	for first.Status != stacks.StatusRunning {
		time.Sleep(5 * time.Millisecond)
		first, _ = e.s.Get(e.ctx, e.project, first.ID)
	}

	// A member who may deploy, but not cancel.
	deployer := e.w.User(t)
	role := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.DeploymentsRead, rbac.DeploymentsCreate)
	e.w.Bind(t, e.project, deployer, role.Name)
	_, err = e.s.Create(testworld.As(t.Context(), deployer), e.project, e.stack.ID, deployments.NewDeployment{})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "deployment_in_progress" ||
		len(ae.Details) != 1 || ae.Details[0].Message != first.ID {
		t.Errorf("a deploy without deployments.cancel = %v", err)
	}

	second, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if d := e.wait(first.ID); d.Status != stacks.StatusCancelled || d.CancelledBy != e.owner.ID {
		t.Errorf("the replaced deployment is %+v", d)
	}
	for second.Status != stacks.StatusRunning {
		time.Sleep(5 * time.Millisecond)
		second, _ = e.s.Get(e.ctx, e.project, second.ID)
	}
	// One that doesn't end in time stays.
	e.orc.deploy = func(ctx context.Context, _ json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
		run.Dispatched(orchestrator.Target{WorkerID: e.target.WorkerID, ServerName: "vm-1"})
		<-ctx.Done()
		time.Sleep(time.Second)
		return orchestrator.Result{}, context.Cause(ctx)
	}
	defer func(w time.Duration) { deployments.ReplaceWait = w }(deployments.ReplaceWait)
	deployments.ReplaceWait = 200 * time.Millisecond
	if _, err := e.s.Cancel(e.ctx, e.project, second.ID); err != nil {
		t.Fatal(err)
	}
	e.wait(second.ID)
	if text := e.text(second.ID); !strings.Contains(text, "[mylab] replaces the deployment "+first.ID+", which it cancelled\n") {
		t.Errorf("the replacing deployment's output is %q", text)
	}
	third, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	for third.Status != stacks.StatusRunning {
		time.Sleep(5 * time.Millisecond)
		third, _ = e.s.Get(e.ctx, e.project, third.ID)
	}
	if _, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{}); code(err) != "deployment_in_progress" {
		t.Errorf("a deploy whose predecessor doesn't stop in time = %v", err)
	}
	e.wait(third.ID)
}

// A failed deploy explains itself in its output's last line.
func TestFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		deploy func(context.Context, json.RawMessage, orchestrator.Run) (orchestrator.Result, error)
		line   string
	}{
		"docker stack deploy exits 1": {
			deploy: func(_ context.Context, _ json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
				_, _ = io.WriteString(run.Output, "failed to update service hello_web") // no line break
				return orchestrator.Result{ExitCode: 1}, nil
			},
			line: "[mylab] failed: deploy_failed: docker stack deploy exited with the status 1",
		},
		"the worker disconnects": {
			deploy: func(context.Context, json.RawMessage, orchestrator.Run) (orchestrator.Result, error) {
				return orchestrator.Result{}, &orchestrator.Failure{Code: orchestrator.CodeWorkerDisconnected,
					Message: "the outcome is unknown"}
			},
			line: "[mylab] failed: worker_disconnected: the outcome is unknown",
		},
		"no manager is left": {
			deploy: func(context.Context, json.RawMessage, orchestrator.Run) (orchestrator.Result, error) {
				return orchestrator.Result{}, &orchestrator.Failure{Code: orchestrator.CodeClusterUnavailable, Message: "none"}
			},
			line: "[mylab] failed: cluster_unavailable: none",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.orc.deploy = tt.deploy
			d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
			if err != nil {
				t.Fatal(err)
			}
			if d = e.wait(d.ID); d.Status != stacks.StatusFailed {
				t.Errorf("the deployment ended %s", d.Status)
			}
			if text := e.text(d.ID); !strings.HasSuffix(text, "\n"+tt.line+"\n") {
				t.Errorf("the output is %q, want it to end with %q", text, tt.line)
			}
		})
	}
}

// A queued deployment is cancelled at once; a running one once its deploy
// has stopped. Either way, cancelled_by is set; a finished one is 409.
func TestCancel(t *testing.T) {
	for _, dispatch := range []bool{false, true} {
		// Each has its own orchestrator: a deployment that's cancelled while
		// it's queued may still reach it once the next one has started.
		e := newEnv(t)
		theWorker.Store("id", e.target.WorkerID)
		e.orc.deploy = block(dispatch, nil)
		d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
		if err != nil {
			t.Fatal(err)
		}
		if dispatch {
			for d.Status != stacks.StatusRunning {
				time.Sleep(5 * time.Millisecond)
				d, _ = e.s.Get(e.ctx, e.project, d.ID)
			}
		}
		c, err := e.s.Cancel(e.ctx, e.project, d.ID)
		if err != nil || c.CancelledBy != e.owner.ID {
			t.Fatalf("Cancel = %+v, %v", c, err)
		}
		if !dispatch && c.Status != stacks.StatusCancelled {
			t.Errorf("the queued deployment is %s", c.Status)
		}
		if d = e.wait(d.ID); d.Status != stacks.StatusCancelled || d.CancelledBy != e.owner.ID {
			t.Errorf("the cancelled deployment is %+v", d)
		}
		if _, err := e.s.Cancel(e.ctx, e.project, d.ID); code(err) != "deployment_finished" {
			t.Errorf("a second cancel = %v", err)
		}
	}
}

// A deployment without a timeout gets MYLAB_DEPLOY_DEFAULT_TIMEOUT's
// (DEP-10), 5 minutes when it's not set.
func TestDefaultTimeout(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil || d.Timeout != 5*time.Minute {
		t.Fatalf("Create = %+v, %v", d, err)
	}
	e.wait(d.ID)
	e.s.DefaultTimeout = 2 * time.Minute
	if d, err = e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{}); err != nil || d.Timeout != 2*time.Minute {
		t.Errorf("with a default of 2 minutes, Create = %+v, %v", d, err)
	}
	e.wait(d.ID)
}

// A restore that deploys saves the revision and the deployment together;
// with no manager, neither.
func TestRestoreAndDeploy(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	if _, err := e.stacks.AddRevision(e.ctx, e.project, e.stack.ID, stacks.NewRevision{
		Content: strings.Replace(stackFile, "greeting", "salute", 1),
	}); err != nil {
		t.Fatal(err)
	}
	e.orc.available = orchestrator.ErrClusterUnavailable
	_, _, err := e.s.RestoreAndDeploy(e.ctx, e.project, e.stack.ID, 1, "back", 0, deployments.TriggerCLI)
	if code(err) != "cluster_unavailable" {
		t.Errorf("a restore without a manager = %v", err)
	}
	if revs, _ := e.stacks.Revisions(e.ctx, e.project, e.stack.ID, 0, 10); len(revs) != 2 {
		t.Errorf("the refused restore left %d revisions", len(revs))
	}
	e.orc.available = nil
	rev, d, err := e.s.RestoreAndDeploy(e.ctx, e.project, e.stack.ID, 1, "back", 0, deployments.TriggerCLI)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Number != 3 || rev.RestoredFrom != 1 || rev.Source != stacks.SourceRestore || d.RevisionNumber != 3 ||
		d.RevisionID != rev.ID || d.Trigger != deployments.TriggerCLI {
		t.Errorf("the restore saved %+v and %+v", rev, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s", d.Status)
	}
}

// A new revision that deploys saves the revision and the deployment
// together, or neither (#244): a caller without deployments.create, a
// timeout out of range, a missing variable, a cluster without a manager, and
// a deployment in progress that the caller may not replace save nothing.
// The revision's own refusals are its save's.
func TestAddRevisionAndDeploy(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	changed := stacks.NewRevision{Content: strings.Replace(stackFile, "greeting", "salute", 1), BaseRevision: new(int64(1)),
		Source: stacks.SourceCLI}
	revisions := func() int {
		t.Helper()
		revs, err := e.stacks.Revisions(e.ctx, e.project, e.stack.ID, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(revs)
	}
	// A member who may save revisions, but not deploy; one who may deploy,
	// but not cancel.
	member := func(perms ...rbac.Permission) context.Context {
		u := e.w.User(t)
		e.w.Bind(t, e.project, u, e.w.Role(t, rbac.ScopeProject, append([]rbac.Permission{rbac.ProjectRead, rbac.StacksRead,
			rbac.StacksUpdate, rbac.DeploymentsRead}, perms...)...).Name)
		return testworld.As(t.Context(), u)
	}
	saver, deployer := member(), member(rbac.DeploymentsCreate)
	for what, tt := range map[string]struct {
		ctx     context.Context
		nr      stacks.NewRevision
		timeout time.Duration
		code    string
	}{
		"without deployments.create": {ctx: saver, nr: changed, code: rbac.CodePermissionDenied},
		"a timeout of 30 s":          {ctx: e.ctx, nr: changed, timeout: 30 * time.Second, code: "validation_failed"},
		"a missing variable": {ctx: e.ctx, nr: stacks.NewRevision{Content: strings.Replace(stackFile, "${TAG}", "${NO_TAG}", 1)},
			code: "variables_missing"},
		"a base that isn't the latest": {ctx: e.ctx, nr: stacks.NewRevision{Content: changed.Content, BaseRevision: new(int64(2))},
			code: "revision_conflict"},
		"the latest's content": {ctx: e.ctx, nr: stacks.NewRevision{Content: stackFile}, code: "revision_unchanged"},
	} {
		if _, _, err := e.s.AddRevisionAndDeploy(tt.ctx, e.project, e.stack.ID, tt.nr, tt.timeout, ""); code(err) != tt.code {
			t.Errorf("%s = %v, want %s", what, err, tt.code)
		}
	}
	e.orc.available = orchestrator.ErrClusterUnavailable
	if _, _, err := e.s.AddRevisionAndDeploy(e.ctx, e.project, e.stack.ID, changed, 0, ""); code(err) != "cluster_unavailable" {
		t.Errorf("without a manager = %v", err)
	}
	e.orc.available = nil
	release := make(chan struct{})
	e.orc.deploy = block(true, release)
	first, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.AddRevisionAndDeploy(deployer, e.project, e.stack.ID, changed, 0, ""); code(err) != "deployment_in_progress" {
		t.Errorf("during a deployment that the caller may not replace = %v", err)
	}
	close(release)
	e.wait(first.ID)
	if n := revisions(); n != 1 {
		t.Fatalf("the refusals left %d revisions", n)
	}

	e.orc.deploy = succeed
	rev, d, err := e.s.AddRevisionAndDeploy(deployer, e.project, e.stack.ID, changed, 2*time.Minute, deployments.TriggerCLI)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Number != 2 || rev.Source != stacks.SourceCLI || rev.Content != changed.Content || d.RevisionNumber != 2 ||
		d.RevisionID != rev.ID || d.Trigger != deployments.TriggerCLI || d.Timeout != 2*time.Minute || d.Status != stacks.StatusQueued {
		t.Errorf("the save saved %+v and %+v", rev, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s", d.Status)
	}
	var req protocol.DeployStackRequest
	if err := json.Unmarshal(e.orc.payloads[len(e.orc.payloads)-1], &req); err != nil || req.RevisionNumber != 2 ||
		req.ContentHash != rev.ContentHash || !strings.Contains(e.text(d.ID), "[mylab] deploying revision 2 of the stack hello\n") {
		t.Errorf("the deploy's request is %+v, %v", req, err)
	}
	if n := revisions(); n != 2 {
		t.Errorf("the stack has %d revisions", n)
	}
}

// A stack that's created and deployed is saved with its revision 1 and the
// deployment, or none of them is (#244).
func TestCreateAndDeploy(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	ns := stacks.NewStack{Name: "tools", Content: "services:\n  sleeper:\n    image: registry:5000/busybox\n",
		Source: stacks.SourceCLI}
	creator := e.w.User(t)
	e.w.Bind(t, e.project, creator, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.StacksRead, rbac.StacksCreate).Name)
	if _, _, _, err := e.s.CreateAndDeploy(testworld.As(t.Context(), creator), e.project, ns, 0, ""); code(err) != rbac.CodePermissionDenied {
		t.Errorf("without deployments.create = %v", err)
	}
	e.orc.available = orchestrator.ErrClusterUnavailable
	if _, _, _, err := e.s.CreateAndDeploy(e.ctx, e.project, ns, 0, ""); code(err) != "cluster_unavailable" {
		t.Errorf("without a manager = %v", err)
	}
	e.orc.available = nil
	if _, _, _, err := e.s.CreateAndDeploy(e.ctx, e.project, stacks.NewStack{Name: "hello", Content: ns.Content}, 0, ""); code(err) != "stack_name_taken" {
		t.Errorf("a name that's taken = %v", err)
	}
	if names, err := e.stacks.Names(e.ctx, e.project); err != nil || len(names) != 1 {
		t.Fatalf("the refusals left the stacks %v, %v", names, err)
	}

	st, rev, d, err := e.s.CreateAndDeploy(e.ctx, e.project, ns, 0, deployments.TriggerCLI)
	if err != nil {
		t.Fatal(err)
	}
	if st.Name != "tools" || st.Latest.Number != 1 || rev.Number != 1 || rev.Source != stacks.SourceCLI || d.StackID != st.ID ||
		d.RevisionID != rev.ID || d.RevisionNumber != 1 || d.Trigger != deployments.TriggerCLI {
		t.Errorf("the create saved %+v, %+v and %+v", st, rev, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s", d.Status)
	}
	if got, _, err := e.stacks.Get(e.ctx, e.project, st.ID); err != nil || got.Name != "tools" {
		t.Errorf("Get = %+v, %v", got, err)
	}
}

// A deploy and a removal have the trigger that their request names, and api
// without one.
func TestTriggers(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	for trigger, want := range map[string]string{"": deployments.TriggerAPI, deployments.TriggerCLI: deployments.TriggerCLI} {
		d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{Trigger: trigger})
		if err != nil {
			t.Fatal(err)
		}
		if d = e.wait(d.ID); d.Trigger != want {
			t.Errorf("a deploy by %q has the trigger %q, want %q", trigger, d.Trigger, want)
		}
		d, err = e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "hello", Forget: true, Trigger: trigger})
		if err != nil || d.Trigger != want {
			t.Errorf("a removal by %q has the trigger %q, %v; want %q", trigger, d.Trigger, err, want)
		}
	}
}

// A restart fails the deployments that were queued or running, with the
// master_restarted line; and a project with an active deployment can't be
// deleted.
func TestRecoverAndGuard(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	e.orc.deploy = block(true, nil)
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	for d.Status != stacks.StatusRunning {
		time.Sleep(5 * time.Millisecond)
		d, _ = e.s.Get(e.ctx, e.project, d.ID)
	}
	if err := e.projects.Delete(e.ctx, e.project, "Project 1"); code(err) != "deployment_in_progress" {
		t.Errorf("deleting the project = %v", err)
	}
	// The output so far is stored, as a crash finds it.
	for !strings.Contains(e.text(d.ID), "Updating service hello_web") {
		time.Sleep(20 * time.Millisecond)
	}
	// The restarted master's service, on the same database.
	restarted := deployments.New(deployments.Deps{
		DB: e.w.DB, RBAC: e.w.RBAC, Projects: e.projects, Stacks: e.stacks, Publisher: nopPublisher{},
		Audit: e.w.Audit, Log: slog.New(slog.DiscardHandler),
	})
	if n, err := restarted.Recover(t.Context()); n != 1 || err != nil {
		t.Fatalf("Recover = %d, %v", n, err)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusFailed {
		t.Errorf("the interrupted deployment is %s", d.Status)
	}
	if text := e.text(d.ID); !strings.HasSuffix(text, "\n"+deployments.RestartedLine+"\n") {
		t.Errorf("the output is %q", text)
	}
}

// A chunk that can't be stored fails the deployment with
// output_persist_failed, and cancels its deploy.
func TestOutputPersistFailed(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	stopped := make(chan error, 1)
	e.orc.deploy = func(ctx context.Context, _ json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
		v, _ := theWorker.Load("id")
		id, _ := v.(string)
		run.Dispatched(orchestrator.Target{WorkerID: id, ServerName: "vm-1"})
		for i := 0; ctx.Err() == nil; i++ {
			if _, err := fmt.Fprintf(run.Output, "line %d\n", i); err != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		<-ctx.Done()
		stopped <- context.Cause(ctx)
		return orchestrator.Result{}, context.Cause(ctx)
	}
	deployments.SetAppendHook(e.s, func(c output.Chunk) error {
		if c.Seq > 1 {
			return errors.New("the disk is full")
		}
		return nil
	})
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if cause := <-stopped; !errors.Is(cause, output.ErrStoreFailed) {
		t.Errorf("the deploy stopped with %v", cause)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusFailed {
		t.Errorf("the deployment is %s", d.Status)
	}
	if text := e.text(d.ID); !strings.Contains(text, "[mylab] failed: output_persist_failed: ") {
		t.Errorf("the output is %q", text)
	}
}

// Following a finished deployment sends its stored chunks, which join
// into its text, and its status.
func TestFollow(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.s.Output(e.ctx, e.project, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	end, err := out.Follow(e.ctx, 0, func(c output.Chunk) error {
		b.WriteString(c.Text)
		return nil
	})
	if err != nil || end.Status != stacks.StatusSucceeded {
		t.Fatalf("Follow = %+v, %v", end, err)
	}
	if text := e.text(d.ID); b.String() != text || text == "" {
		t.Errorf("the followed output %q isn't the text %q", b.String(), text)
	}
}

// removeOK is a removal that's dispatched, says what it removes, and
// succeeds.
func removeOK(_ context.Context, stack string, run orchestrator.Run) (orchestrator.Result, error) {
	v, _ := theWorker.Load("id")
	id, _ := v.(string)
	run.Dispatched(orchestrator.Target{WorkerID: id, ServerName: "vm-1"})
	_, _ = fmt.Fprintf(run.Output, "Removing service %s_web\n", stack)
	return orchestrator.Result{Removed: protocol.Removed{Services: []string{stack + "_web"}}}, nil
}

// A removal needs the stack's name as its confirmation; it's a deployment
// with the action remove, without a revision; once it has succeeded, the
// stack may be deleted, which it may not before.
func TestUndeploy(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	e.orc.remove = removeOK
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(d.ID)
	if err := e.stacks.Delete(e.ctx, e.project, e.stack.ID); code(err) != "stack_deployed" {
		t.Errorf("deleting a deployed stack = %v", err)
	}
	if _, err := e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "Hello"}); code(err) != "confirmation_mismatch" {
		t.Errorf("a wrong confirmation = %v", err)
	}
	if list, _ := e.s.List(e.ctx, e.project, e.stack.ID, deployments.Filter{Action: stacks.ActionRemove}, "", 10); len(list) != 0 {
		t.Errorf("the wrong confirmation created %+v", list)
	}
	r, err := e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != stacks.ActionRemove || r.RevisionID != "" || r.RevisionNumber != 0 ||
		r.Timeout != deployments.DefaultRemoveTimeout || r.Status != stacks.StatusQueued {
		t.Errorf("the removal is %+v", r)
	}
	if r = e.wait(r.ID); r.Status != stacks.StatusSucceeded || r.WorkerID != e.target.WorkerID {
		t.Errorf("the removal ended %+v", r)
	}
	text := e.text(r.ID)
	if !strings.HasPrefix(text, "[mylab] removing the stack hello from the cluster") ||
		!strings.Contains(text, "Removing service hello_web\n") {
		t.Errorf("the removal's output is %q", text)
	}
	// The removal ends after the request: the master records
	// stack.undeployed, as it does deployment.finished.
	if ev := e.lastAudit(audit.StackUndeployed); ev.ActorType != string(audit.ActorSystem) || ev.ActorID != nil {
		t.Errorf("stack.undeployed's actor is %s %v, not the system", ev.ActorType, ev.ActorID)
	}
	if err := e.stacks.Delete(e.ctx, e.project, e.stack.ID); err != nil {
		t.Errorf("deleting the removed stack = %v", err)
	}
}

// lastAudit returns the project's newest audit event of the action.
func (e *env) lastAudit(action audit.Action) queries.AuditEvent {
	e.t.Helper()
	rows, err := e.w.DB.Read().ListProjectAuditEvents(e.ctx, queries.ListProjectAuditEventsParams{
		ProjectID: &e.project, BeforeID: "~", RowLimit: 1000,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, ev := range rows {
		if ev.Action == string(action) {
			return ev
		}
	}
	e.t.Fatalf("the project's audit log has no %s", action)
	return queries.AuditEvent{}
}

// Forgetting a stack records a removal that succeeded, without a worker,
// whose output says that nothing was removed.
func TestForget(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	e.orc.available = orchestrator.ErrClusterUnavailable
	d, err := e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if code(err) != "cluster_unavailable" {
		t.Fatalf("a deploy without a cluster = %+v, %v", d, err)
	}
	// A deployment that started, as one from before the cluster went.
	e.orc.available = nil
	d, err = e.s.Create(e.ctx, e.project, e.stack.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(d.ID)
	e.orc.available = orchestrator.ErrClusterUnavailable
	if _, err := e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "hello"}); code(err) != "cluster_unavailable" {
		t.Errorf("a removal without a cluster = %v", err)
	}
	r, err := e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "hello", Forget: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != stacks.StatusSucceeded || r.StartedAt.IsZero() || r.FinishedAt.IsZero() || r.WorkerID != "" {
		t.Errorf("the forgetting removal is %+v", r)
	}
	if text := e.text(r.ID); text != deployments.ForgottenLine+"\n" {
		t.Errorf("its output is %q", text)
	}
	// Forgetting is the request's own: its user is the actor.
	if ev := e.lastAudit(audit.StackUndeployed); ev.ActorType != string(audit.ActorUser) || ev.ActorID == nil {
		t.Errorf("the forgetting's stack.undeployed's actor is %s %v, not the user", ev.ActorType, ev.ActorID)
	}
	if err := e.stacks.Delete(e.ctx, e.project, e.stack.ID); err != nil {
		t.Errorf("deleting the forgotten stack = %v", err)
	}
}

// A removal that reaches its timeout fails, and its last line lists what's
// left, as the worker says.
func TestUndeployTimeout(t *testing.T) {
	e := newEnv(t)
	theWorker.Store("id", e.target.WorkerID)
	e.orc.remove = func(context.Context, string, orchestrator.Run) (orchestrator.Result, error) {
		return orchestrator.Result{}, &orchestrator.Failure{Code: orchestrator.CodeTimeout,
			Message: "the removal took longer than its timeout; still in the cluster: network hello_default"}
	}
	r, err := e.s.Undeploy(e.ctx, e.project, e.stack.ID, deployments.Undeploy{Confirm: "hello", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if r = e.wait(r.ID); r.Status != stacks.StatusFailed {
		t.Errorf("the removal ended %s", r.Status)
	}
	if text := e.text(r.ID); !strings.HasSuffix(text,
		"\n[mylab] failed: timeout: the removal took longer than its timeout; still in the cluster: network hello_default\n") {
		t.Errorf("its output is %q", text)
	}
}
