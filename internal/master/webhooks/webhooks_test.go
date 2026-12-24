package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
)

// The services of the fake cluster: hello's two, of the project's stack,
// and one outside any stack.
const (
	webID    = "9uw3nzucftmtiknwwdcfa4f44"
	tickerID = "1l1xgvewft41kft0ke6uqefem"
	plainID  = "i78f5aql10k3nyqh0wjhbjsmz"
)

// fakeCluster is the project's cluster: its services, as the
// orchestrator's views answer them, and the refreshes, which it records.
type fakeCluster struct {
	orchestrator.Orchestrator
	mu       sync.Mutex
	services map[string]orchestrator.ServiceDetail
	down     bool
	// hold, when it's set, holds each refresh of the service ID until it's
	// closed.
	hold      map[string]chan struct{}
	refreshed []protocol.RefreshServiceRequest
	// restarted are the restarts' requests (DEP-12).
	restarted []protocol.RestartServiceRequest
}

func newCluster() *fakeCluster {
	svc := func(id, name, stack, image string) orchestrator.ServiceDetail {
		labels := map[string]string{}
		if stack != "" {
			labels["com.docker.stack.namespace"], labels["com.docker.stack.image"] = stack, image
		}
		return orchestrator.ServiceDetail{Service: orchestrator.Service{ID: id, Name: name, Mode: "replicated", Desired: 2},
			Labels: labels}
	}
	return &fakeCluster{services: map[string]orchestrator.ServiceDetail{
		webID:    svc(webID, "hello_web", "hello", "registry:5000/whoami"),
		tickerID: svc(tickerID, "hello_ticker", "hello", "registry:5000/busybox"),
		plainID:  svc(plainID, "plain", "", ""),
	}, hold: map[string]chan struct{}{}}
}

func (f *fakeCluster) Services(context.Context, string, string) (orchestrator.ServiceList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return orchestrator.ServiceList{}, orchestrator.ErrClusterUnavailable
	}
	var l orchestrator.ServiceList
	for _, s := range f.services {
		l.Items = append(l.Items, s.Service)
	}
	// A service whose name starts with hello_web's, which a name filter
	// would match too.
	l.Items = append(l.Items, orchestrator.Service{ID: "zzzzzzzzzzzzzzzzzzzzzzzzz", Name: "hello_web2"})
	return l, nil
}

func (f *fakeCluster) Service(_ context.Context, _, id string) (orchestrator.ServiceDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.services[id]
	if !ok {
		return orchestrator.ServiceDetail{}, orchestrator.ErrServiceNotFound
	}
	return s, nil
}

func (f *fakeCluster) RefreshAvailable(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return orchestrator.ErrClusterUnavailable
	}
	return nil
}

func (f *fakeCluster) Refresh(ctx context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.RefreshServiceRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	f.mu.Lock()
	f.refreshed = append(f.refreshed, req)
	hold := f.hold[req.ServiceID]
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return orchestrator.Result{}, ctx.Err()
		}
	}
	_, _ = io.WriteString(run.Output, "hello_web: unchanged\n")
	return orchestrator.Result{Refreshed: protocol.RefreshServiceEnd{Image: "registry:5000/whoami"}}, nil
}

func (f *fakeCluster) RestartAvailable(ctx context.Context, projectID string) error {
	return f.RefreshAvailable(ctx, projectID)
}

func (f *fakeCluster) Restart(_ context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.RestartServiceRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	f.mu.Lock()
	f.restarted = append(f.restarted, req)
	f.mu.Unlock()
	_, _ = io.WriteString(run.Output, "hello_web: restarted\n")
	return orchestrator.Result{Restarted: protocol.RestartServiceEnd{ForceUpdate: 1}}, nil
}

// setService changes the service's mode and desired tasks.
func (f *fakeCluster) setService(id, mode string, desired uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.services[id]
	s.Mode, s.Desired = mode, desired
	f.services[id] = s
}

// refreshes returns how many refreshes of the service ID ran.
func (f *fakeCluster) refreshes(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.refreshed {
		if r.ServiceID == id {
			n++
		}
	}
	return n
}

// env is a project with the stack hello, a registry, and the webhooks'
// service on a fake cluster.
type env struct {
	t       *testing.T
	w       *testworld.World
	s       *webhooks.Service
	deploys *deployments.Service
	cluster *fakeCluster
	owner   users.User
	ctx     context.Context
	project string
	stack   string
}

const registryPassword = "fake-registry-password"

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
	e := &env{t: t, w: w, cluster: newCluster(), owner: w.User(t)}
	e.deploys = deployments.New(deployments.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, MaskSets: vars, Planner: plan.New(vars, regs, 0),
		Orchestrators: orchestrator.New(e.cluster), Audit: w.Audit, Publisher: nopPublisher{}, Log: log,
	})
	t.Cleanup(func() {
		if err := e.deploys.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	e.s = webhooks.New(webhooks.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, Orchestrators: orchestrator.New(e.cluster),
		Deployments: e.deploys, Audit: w.Audit, PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: log,
	})
	e.project = w.Project(t, e.owner)
	e.ctx = testworld.As(t.Context(), e.owner)
	if _, err := regs.Create(e.ctx, e.project, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: secret.FromString(registryPassword),
	}); err != nil {
		t.Fatal(err)
	}
	s, _, err := st.Create(e.ctx, e.project, stacks.NewStack{Name: "hello",
		Content: "services:\n  web:\n    image: registry:5000/whoami\n  ticker:\n    image: registry:5000/busybox\n"})
	if err != nil {
		t.Fatal(err)
	}
	e.stack = s.ID
	return e
}

type nopPublisher struct{}

func (nopPublisher) Updated(context.Context, deployments.Deployment) error { return nil }

// create creates the service's webhook as the owner, and returns its token,
// from its URL.
func (e *env) create(service string) (webhooks.Created, string) {
	e.t.Helper()
	c, err := e.s.Create(e.ctx, e.project, webhooks.Target{Service: service})
	if err != nil {
		e.t.Fatal(err)
	}
	u := string(c.URL.Reveal())
	prefix := "https://mylab.example.com/api/v1/projects/" + e.project + "/services/" + service + "/webhook/"
	if !strings.HasPrefix(u, prefix) || !strings.HasPrefix(u[len(prefix):], "mlh_") {
		e.t.Fatalf("the URL is %s", u)
	}
	return c, u[len(prefix):]
}

// trigger triggers the service's webhook with the token, anonymously.
func (e *env) trigger(service, tok string, githubEvent string, body []byte) (webhooks.TriggerResult, error) {
	e.t.Helper()
	return e.s.Trigger(testworld.Anonymous(e.t.Context()), e.project, webhooks.Target{Service: service}, webhooks.Trigger{
		Token: secret.FromString(tok), GitHubEvent: githubEvent, Body: body,
	})
}

func code(err error) string {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code
	}
	if err != nil {
		return "internal: " + err.Error()
	}
	return ""
}

// waitFor waits until ok, within 5 seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s didn't happen within 5s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// deployments returns the stack's deployments, newest first.
func (e *env) deployments() []deployments.Deployment {
	e.t.Helper()
	l, err := e.deploys.List(e.ctx, e.project, e.stack, deployments.Filter{}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

// finished reports whether every deployment of the stack has finished.
func (e *env) finished() bool {
	for _, d := range e.deployments() {
		if !d.Finished() {
			return false
		}
	}
	return true
}

// A webhook's URL holds its token, shown once; a trigger with it refreshes
// its service, as a deployment of the stack by system, with the registry's
// credentials, and records its last use.
func TestTrigger(t *testing.T) {
	e := newEnv(t)
	if tok, err := e.s.Get(e.ctx, e.project, webhooks.Target{Service: "hello_web"}); err != nil || tok != nil {
		t.Fatalf("the webhook before one = %+v, %v", tok, err)
	}
	c, tok := e.create("hello_web")
	if c.Rotated || c.Target.Service != "hello_web" || c.CreatedBy != e.owner.ID {
		t.Errorf("the webhook is %+v", c)
	}
	res, err := e.trigger("hello_web", tok, "", nil)
	if err != nil || res.Outcome != webhooks.OutcomeStarted || res.DeploymentID == "" {
		t.Fatalf("an empty body = %+v, %v", res, err)
	}
	waitFor(t, "the refresh to finish", e.finished)
	d, err := e.deploys.Get(e.ctx, e.project, res.DeploymentID)
	if err != nil || d.Action != stacks.ActionRefresh || d.ServiceName != "hello_web" || d.Trigger != deployments.TriggerWebhook ||
		d.CreatedBy != "" || d.RevisionNumber != 0 || d.Status != stacks.StatusSucceeded {
		t.Errorf("the refresh is %+v, %v", d, err)
	}
	if len(e.cluster.refreshed) != 1 || e.cluster.refreshed[0].ServiceID != webID ||
		len(e.cluster.refreshed[0].RegistryAuth) != 1 || e.cluster.refreshed[0].RegistryAuth[0].Password != registryPassword {
		t.Errorf("the worker got %+v", e.cluster.refreshed)
	}
	got, err := e.s.Get(e.ctx, e.project, webhooks.Target{Service: "hello_web"})
	if err != nil || got == nil || got.LastUsedAt.IsZero() || got.LastOutcome == nil || got.LastOutcome.Outcome != "started" {
		t.Errorf("the webhook after a trigger is %+v, %v", got, err)
	}

	// The audit has the refresh, by system, with the token's ID and the
	// service, and the creation, with the service: never the token.
	events := e.audit()
	var started, created bool
	for _, ev := range events {
		switch ev.Action {
		case string(audit.DeploymentStarted):
			started = ev.ActorType == string(audit.ActorSystem) && strings.Contains(ev.Details, `"service_name":"hello_web"`) &&
				strings.Contains(ev.Details, `"webhook_token_id":"`+c.ID+`"`)
		case string(audit.WebhookTokenCreated):
			created = ev.TargetID != nil && *ev.TargetID == c.ID && strings.Contains(ev.Details, `"service_name":"hello_web"`)
		}
		if strings.Contains(ev.Details, tok) {
			t.Errorf("the audit event %s holds the token", ev.Action)
		}
	}
	if !started || !created {
		t.Errorf("deployment.started %t, webhook_token.created %t: %+v", started, created, events)
	}
	// Nor does the database file, or its WAL.
	for _, name := range []string{e.w.DB.Path(), e.w.DB.Path() + "-wal"} {
		b, _ := os.ReadFile(name) //nolint:gosec // G304: the test's database.
		if bytes.Contains(b, []byte(tok)) {
			t.Errorf("%s holds the token", filepath.Base(name))
		}
	}
}

// audit returns the project's audit events.
func (e *env) audit() []queries.AuditEvent {
	e.t.Helper()
	rows, err := e.w.DB.Read().ListProjectAuditEvents(e.t.Context(), queries.ListProjectAuditEventsParams{
		ProjectID: &e.project, BeforeID: "~", RowLimit: 1000,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

// A token that isn't one of this service's in this project is the same
// 404: unknown, malformed, revoked, rotated away, another service's.
func TestTriggerNotFound(t *testing.T) {
	e := newEnv(t)
	_, web := e.create("hello_web")
	_, ticker := e.create("hello_ticker")
	_, revoked := e.create("hello_ticker")
	for name, c := range map[string]struct{ service, tok string }{
		"another service's": {"hello_web", ticker},
		"unknown":           {"hello_web", "mlh_" + strings.Repeat("a", 52)},
		"malformed":         {"hello_web", "not-a-token"},
		"another prefix":    {"hello_web", "mls_" + web[4:]},
		"a service without": {"hello_web2", web},
		"a bad name":        {"../etc", web},
	} {
		if _, err := e.trigger(c.service, c.tok, "", nil); code(err) != "webhook_not_found" {
			t.Errorf("%s = %v", name, err)
		}
	}
	if err := e.s.Revoke(e.ctx, e.project, webhooks.Target{Service: "hello_ticker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.trigger("hello_ticker", revoked, "", nil); code(err) != "webhook_not_found" {
		t.Errorf("a revoked token = %v", err)
	}
	if _, err := e.trigger("hello_ticker", ticker, "", nil); code(err) != "webhook_not_found" {
		t.Errorf("a token rotated away before the revoke = %v", err)
	}
	if err := e.s.Revoke(e.ctx, e.project, webhooks.Target{Service: "hello_ticker"}); code(err) != "webhook_not_found" {
		t.Errorf("a second revoke = %v", err)
	}
	rotated, newTok := e.create("hello_web")
	if !rotated.Rotated {
		t.Error("the second creation didn't rotate")
	}
	if _, err := e.trigger("hello_web", web, "", nil); code(err) != "webhook_not_found" {
		t.Errorf("a rotated-away token = %v", err)
	}
	if res, err := e.trigger("hello_web", newTok, "", nil); err != nil || res.Outcome != webhooks.OutcomeStarted {
		t.Errorf("the new token = %+v, %v", res, err)
	}
	// Another project's path.
	other := e.w.Project(t, e.owner)
	if _, err := e.s.Trigger(testworld.Anonymous(t.Context()), other, webhooks.Target{Service: "hello_web"}, webhooks.Trigger{
		Token: secret.FromString(newTok)}); code(err) != "webhook_not_found" {
		t.Errorf("another project's path = %v", err)
	}
	waitFor(t, "the refreshes to finish", e.finished)
}

// The service must be in the cluster, of a stack of the project, to get a
// webhook; one that has gone since, or whose image is pinned by digest,
// is ignored.
func TestServices(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"plain", "hello_we", "nothing", "a b"} {
		if _, err := e.s.Create(e.ctx, e.project, webhooks.Target{Service: name}); code(err) != "service_not_found" {
			t.Errorf("a webhook of %q = %v", name, err)
		}
	}
	_, tok := e.create("hello_web")
	e.cluster.mu.Lock()
	web := e.cluster.services[webID]
	web.Labels = map[string]string{"com.docker.stack.namespace": "hello",
		"com.docker.stack.image": "registry:5000/whoami@sha256:" + strings.Repeat("ab", 32)}
	e.cluster.services[webID] = web
	e.cluster.mu.Unlock()
	if res, err := e.trigger("hello_web", tok, "", nil); err != nil || res.Outcome != "ignored" || res.Reason != "pinned" {
		t.Errorf("a pinned image = %+v, %v", res, err)
	}
	e.cluster.mu.Lock()
	delete(e.cluster.services, webID)
	e.cluster.mu.Unlock()
	if res, err := e.trigger("hello_web", tok, "", nil); err != nil || res.Outcome != "ignored" || res.Reason != "service_not_found" {
		t.Errorf("a service that has gone = %+v, %v", res, err)
	}
	got, _ := e.s.Get(e.ctx, e.project, webhooks.Target{Service: "hello_web"})
	if got == nil || got.LastOutcome == nil || got.LastOutcome.Outcome != "ignored" || got.LastOutcome.Reason != "service_not_found" {
		t.Errorf("the last outcome is %+v", got)
	}
	l, err := e.s.List(e.ctx, e.project)
	if err != nil || len(l) != 1 || l[0].InCluster == nil || *l[0].InCluster || l[0].ServiceID != "" {
		t.Errorf("the list is %+v, %v", l, err)
	}
	if len(e.cluster.refreshed) != 0 {
		t.Errorf("ignored triggers refreshed %+v", e.cluster.refreshed)
	}
	// Without the cluster, a trigger that would refresh is a 503.
	e.cluster.mu.Lock()
	e.cluster.down = true
	e.cluster.mu.Unlock()
	if _, err := e.trigger("hello_web", tok, "", nil); code(err) != "cluster_unavailable" {
		t.Errorf("without the cluster = %v", err)
	}
	if l, err := e.s.List(e.ctx, e.project); err != nil || len(l) != 1 || l[0].InCluster != nil {
		t.Errorf("the list without the cluster is %+v, %v", l, err)
	}
}

// A registry's push of another image is ignored, with both images; one of
// the service's image refreshes it, and GitHub's ping is ignored.
func TestPushes(t *testing.T) {
	e := newEnv(t)
	_, tok := e.create("hello_web")
	dockerHub, err := os.ReadFile(filepath.Join("testdata", "dockerhub_push.json"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.trigger("hello_web", tok, "", dockerHub)
	if err != nil || res.Outcome != "ignored" || res.Reason !=
		"Docker Hub pushed docker.io/svendowideit/testhook:latest, and the service's image is registry:5000/whoami" {
		t.Errorf("Docker Hub's push of another image = %+v, %v", res, err)
	}
	if res, err := e.trigger("hello_web", tok, "ping", []byte(`{"zen":"Keep it logically awesome."}`)); err != nil ||
		res.Outcome != "ignored" {
		t.Errorf("GitHub's ping = %+v, %v", res, err)
	}
	harbor := strings.NewReplacer("localhost/harbor/alpine@", "registry:5000/whoami:latest#").Replace(
		string(readFile(t, "harbor_push_artifact.json")))
	harbor = strings.Replace(harbor, "registry:5000/whoami:latest#sha256:954b378c375d852eb3c63ab88978f640b4348b01c1b3456a024a81536dafbbf4",
		"registry:5000/whoami:latest", 1)
	res, err = e.trigger("hello_web", tok, "", []byte(harbor))
	if err != nil || res.Outcome != webhooks.OutcomeStarted {
		t.Errorf("Harbor's push of the service's image = %+v, %v", res, err)
	}
	waitFor(t, "the refresh to finish", e.finished)
	if n := e.cluster.refreshes(webID); n != 1 {
		t.Errorf("%d refreshes, want the Harbor push's", n)
	}
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: the tests' own files.
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Triggers during an active deployment of the stack make one refresh,
// once it ends, which the triggers of the same service join.
func TestQueued(t *testing.T) {
	e := newEnv(t)
	_, web := e.create("hello_web")
	_, ticker := e.create("hello_ticker")
	hold := make(chan struct{})
	e.cluster.mu.Lock()
	e.cluster.hold[tickerID] = hold
	e.cluster.mu.Unlock()
	if res, err := e.trigger("hello_ticker", ticker, "", nil); err != nil || res.Outcome != webhooks.OutcomeStarted {
		t.Fatalf("the ticker's refresh = %+v, %v", res, err)
	}
	for i := range 10 {
		res, err := e.trigger("hello_web", web, "", nil)
		if err != nil || res.Outcome != webhooks.OutcomeQueued || res.DeploymentID != "" {
			t.Fatalf("trigger %d during the ticker's refresh = %+v, %v", i+1, res, err)
		}
	}
	if n := e.cluster.refreshes(webID); n != 0 {
		t.Fatalf("%d refreshes of web ran during the ticker's", n)
	}
	close(hold)
	waitFor(t, "web's refresh", func() bool { return e.cluster.refreshes(webID) == 1 && e.finished() })
	time.Sleep(50 * time.Millisecond)
	if n := e.cluster.refreshes(webID); n != 1 {
		t.Errorf("%d refreshes of web, want one", n)
	}
	if n := len(e.deployments()); n != 2 {
		t.Errorf("the stack has %d deployments, want the two refreshes", n)
	}
}

// Creating a webhook needs webhooks.manage and deployments.create; once
// created, it keeps working after its creator leaves the project. A token
// triggers 30 times a minute.
func TestPermissionsAndLimit(t *testing.T) {
	e := newEnv(t)
	manager := e.w.User(t)
	e.w.Bind(t, e.project, manager, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.WebhooksManage).Name)
	as := testworld.As(t.Context(), manager)
	if _, err := e.s.Create(as, e.project, webhooks.Target{Service: "hello_web"}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a creation without deployments.create = %v", err)
	}
	if _, err := e.s.Refresh(as, e.project, webhooks.Target{Service: "hello_web"}, deployments.TriggerAPI); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a refresh without deployments.create = %v", err)
	}
	if _, err := e.s.Get(as, e.project, webhooks.Target{Service: "hello_web"}); err != nil {
		t.Errorf("a read with webhooks.manage = %v", err)
	}
	creator := e.w.User(t)
	e.w.Bind(t, e.project, creator, rbac.OwnerRole)
	c, err := e.s.Create(testworld.As(t.Context(), creator), e.project, webhooks.Target{Service: "hello_web"})
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimPrefix(string(c.URL.Reveal()), "https://mylab.example.com/api/v1/projects/"+e.project+
		"/services/hello_web/webhook/")
	e.w.Unbind(t, e.project, creator, rbac.OwnerRole)
	if res, err := e.trigger("hello_web", tok, "", nil); err != nil || res.Outcome == webhooks.OutcomeIgnored {
		t.Errorf("after its creator left = %+v, %v", res, err)
	}
	for range webhooks.TokenLimit.Count - 1 {
		if _, err := e.trigger("hello_web", tok, "ping", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.trigger("hello_web", tok, "ping", nil); code(err) != "rate_limited" {
		t.Errorf("the 31st trigger in a minute = %v", err)
	}
	waitFor(t, "the refresh to finish", e.finished)
}

// A user's refresh, with the trigger api, has the user as its actor.
func TestRefresh(t *testing.T) {
	e := newEnv(t)
	r, err := e.s.Refresh(e.ctx, e.project, webhooks.Target{Service: "hello_web"}, deployments.TriggerAPI)
	if err != nil || r.Outcome != webhooks.OutcomeStarted {
		t.Fatalf("the refresh = %+v, %v", r, err)
	}
	if r.Deployment.Trigger != "api" || r.Deployment.CreatedBy != e.owner.ID || r.Deployment.ServiceName != "hello_web" {
		t.Errorf("the refresh's deployment is %+v", r.Deployment)
	}
	if _, err := e.s.Refresh(e.ctx, e.project, webhooks.Target{Service: "plain"}, deployments.TriggerAPI); code(err) != "service_not_found" {
		t.Errorf("a service outside the project's stacks = %v", err)
	}
	waitFor(t, "the refresh to finish", e.finished)
	for _, ev := range e.audit() {
		if ev.Action == string(audit.DeploymentStarted) && (ev.ActorID == nil || *ev.ActorID != e.owner.ID) {
			t.Errorf("deployment.started's actor is %v", ev.ActorID)
		}
	}
}

// A user's restart (DEP-12) is a deployment of the stack, with the action
// restart and the service, the trigger, and the user as its actor. A
// global service restarts whatever its desired tasks; one scaled to 0, or
// a job, is nothing_to_restart, and creates no deployment. It needs
// deployments.create.
func TestRestart(t *testing.T) {
	e := newEnv(t)
	r, err := e.s.Restart(e.ctx, e.project, webhooks.Target{Service: "hello_web"}, deployments.TriggerCLI)
	if err != nil || r.Outcome != webhooks.OutcomeStarted {
		t.Fatalf("the restart = %+v, %v", r, err)
	}
	if d := r.Deployment; d.Action != stacks.ActionRestart || d.Trigger != "cli" || d.CreatedBy != e.owner.ID ||
		d.ServiceName != "hello_web" || d.RevisionNumber != 0 {
		t.Errorf("the restart's deployment is %+v", d)
	}
	waitFor(t, "the restart to finish", e.finished)
	e.cluster.mu.Lock()
	restarted := e.cluster.restarted
	e.cluster.mu.Unlock()
	if len(restarted) != 1 || restarted[0].ServiceID != webID || e.cluster.refreshes(webID) != 0 {
		t.Errorf("the cluster's restarts are %+v", restarted)
	}
	started := 0
	for _, ev := range e.audit() {
		if ev.Action == string(audit.DeploymentStarted) && strings.Contains(string(ev.Details), `"action":"restart"`) {
			started++
		}
	}
	if started != 1 {
		t.Errorf("%d deployment.started events of a restart, want one", started)
	}

	e.cluster.setService(tickerID, "global", 0)
	if r, err := e.s.Restart(e.ctx, e.project, webhooks.Target{Service: "hello_ticker"}, deployments.TriggerAPI); err != nil ||
		r.Outcome != webhooks.OutcomeStarted {
		t.Errorf("a global service's restart = %+v, %v", r, err)
	}
	waitFor(t, "the restart to finish", e.finished)
	before := len(e.deployments())
	e.cluster.setService(webID, "replicated", 0)
	if _, err := e.s.Restart(e.ctx, e.project, webhooks.Target{Service: "hello_web"}, deployments.TriggerAPI); code(err) != "nothing_to_restart" {
		t.Errorf("a restart of a service scaled to 0 = %v", err)
	}
	e.cluster.setService(webID, "replicated-job", 1)
	if _, err := e.s.Restart(e.ctx, e.project, webhooks.Target{Service: "hello_web"}, deployments.TriggerAPI); code(err) != "nothing_to_restart" {
		t.Errorf("a restart of a job = %v", err)
	}
	if after := len(e.deployments()); after != before {
		t.Errorf("the refused restarts created %d deployments", after-before)
	}
	if _, err := e.s.Restart(e.ctx, e.project, webhooks.Target{Service: "plain"}, deployments.TriggerAPI); code(err) != "service_not_found" {
		t.Errorf("a service outside the project's stacks = %v", err)
	}
	manager := e.w.User(t)
	e.w.Bind(t, e.project, manager, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.WebhooksManage).Name)
	if _, err := e.s.Restart(testworld.As(t.Context(), manager), e.project, webhooks.Target{Service: "hello_ticker"},
		deployments.TriggerAPI); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a restart without deployments.create = %v", err)
	}
}

// A webhook that a personal access token created triggers nothing once the
// token is revoked: the trigger is ignored, and says why (the user's rule
// of 2026-12-17, LATER-01). A rotation with a session takes it over.
func TestTokenWebhookStopsWithItsToken(t *testing.T) {
	e := newEnv(t)
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, slog.New(slog.DiscardHandler))
	pat, pt, err := tokens.Create(e.ctx, pats.NewToken{Name: "ci",
		Permissions: []string{string(rbac.WebhooksManage), string(rbac.DeploymentsCreate)}, ProjectIDs: []string{e.project},
		ExpiresAt: time.Now().Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(e.ctx, pat)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.Create(testworld.AsPrincipal(e.ctx, p), e.project, webhooks.Target{Service: "hello_web"})
	if err != nil {
		t.Fatal(err)
	}
	u := string(c.URL.Reveal())
	tok := u[strings.LastIndex(u, "/")+1:]
	if err := tokens.RevokeOwn(e.ctx, pt.ID); err != nil {
		t.Fatal(err)
	}
	res, err := e.trigger("hello_web", tok, "", nil)
	if err != nil || res.Outcome != webhooks.OutcomeIgnored || res.Reason != webhooks.ReasonTokenRevoked {
		t.Fatalf("a trigger after the token's revocation = %+v, %v", res, err)
	}
	if got, err := e.s.Get(e.ctx, e.project, webhooks.Target{Service: "hello_web"}); err != nil || got.LastOutcome == nil ||
		got.LastOutcome.Reason != webhooks.ReasonTokenRevoked {
		t.Errorf("the webhook's last outcome = %+v, %v", got, err)
	}
	_, tok = e.create("hello_web")
	if res, err := e.trigger("hello_web", tok, "", nil); err != nil || res.Outcome != webhooks.OutcomeStarted {
		t.Errorf("after a session's rotation, a trigger = %+v, %v", res, err)
	}
	waitFor(t, "the refresh to finish", e.finished)
}

// A refresh that a webhook of a personal access token's queued doesn't
// start once the token is revoked while it waits: queued work rechecks the
// token as it starts (LATER-01).
func TestQueuedTokenRefreshStopsWithItsToken(t *testing.T) {
	e := newEnv(t)
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, slog.New(slog.DiscardHandler))
	pat, pt, err := tokens.Create(e.ctx, pats.NewToken{Name: "ci",
		Permissions: []string{string(rbac.WebhooksManage), string(rbac.DeploymentsCreate)}, ProjectIDs: []string{e.project},
		ExpiresAt: time.Now().Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(e.ctx, pat)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.Create(testworld.AsPrincipal(e.ctx, p), e.project, webhooks.Target{Service: "hello_web"})
	if err != nil {
		t.Fatal(err)
	}
	u := string(c.URL.Reveal())
	web := u[strings.LastIndex(u, "/")+1:]
	_, ticker := e.create("hello_ticker")
	hold := make(chan struct{})
	e.cluster.mu.Lock()
	e.cluster.hold[tickerID] = hold
	e.cluster.mu.Unlock()
	if res, err := e.trigger("hello_ticker", ticker, "", nil); err != nil || res.Outcome != webhooks.OutcomeStarted {
		t.Fatalf("the ticker's refresh = %+v, %v", res, err)
	}
	if res, err := e.trigger("hello_web", web, "", nil); err != nil || res.Outcome != webhooks.OutcomeQueued {
		t.Fatalf("web's trigger during the ticker's refresh = %+v, %v", res, err)
	}
	if err := tokens.RevokeOwn(e.ctx, pt.ID); err != nil {
		t.Fatal(err)
	}
	close(hold)
	waitFor(t, "the ticker's refresh to finish", e.finished)
	time.Sleep(200 * time.Millisecond)
	if n := e.cluster.refreshes(webID); n != 0 {
		t.Errorf("%d refreshes of web ran after its token's revocation, want none", n)
	}
	if n := len(e.deployments()); n != 1 {
		t.Errorf("the stack has %d deployments, want the ticker's alone", n)
	}
}
