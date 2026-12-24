package deployments_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/namespaces"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/resources"
	resplan "github.com/analitika-tech/myLab/internal/master/resources/plan"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// apiKey is the resource's secret variable's value, which must never be
// stored, nor shown.
const apiKey = "the-api-key-of-whoami" //nolint:gosec // G101: a test's value.

// whoami is the tests' resource: a ConfigMap and a Secret that a
// Deployment of the lab's registry's image uses.
const whoami = `apiVersion: v1
kind: ConfigMap
metadata: {name: whoami}
data: {GREETING: "${GREETING}"}
---
apiVersion: v1
kind: Secret
metadata: {name: whoami}
stringData: {API_KEY: "${API_KEY}"}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: whoami}
spec:
  selector: {matchLabels: {app: whoami}}
  template:
    metadata: {labels: {app: whoami}}
    spec:
      containers:
        - name: whoami
          image: registry:5000/whoami:1.10
          envFrom: [{configMapRef: {name: whoami}}, {secretRef: {name: whoami}}]
          resources: {requests: {cpu: 10m}}
`

// fakeKube deploys, previews and removes as the test says.
type fakeKube struct {
	mu        sync.Mutex
	available error
	// refresh serves a workload's refresh (K8S-09), and refreshes are
	// their requests.
	refresh   func(ctx context.Context, req protocol.KubeRefreshRequest, run orchestrator.Run) (orchestrator.Result, error)
	refreshes []protocol.KubeRefreshRequest
	// restarts are the requests of the workloads' restarts (DEP-12).
	restarts []protocol.KubeRestartRequest
	apply    func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error)
	remove   func(ctx context.Context, req protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error)
	dryRun   func(req protocol.KubeApplyRequest) (protocol.KubePreview, error)
	requests []protocol.KubeApplyRequest
	removals []protocol.KubeRemoveRequest
	// owners are the cluster-scoped objects that the cluster has (K8S-14),
	// and ownerRequests what k8s.object_owners was asked.
	owners        []protocol.KubeObjectOwner
	notPermitted  []protocol.KubeGroupKind
	ownerRequests []protocol.KubeObjectOwnersRequest
}

func (f *fakeKube) ObjectOwners(_ context.Context, _ string, req protocol.KubeObjectOwnersRequest) (protocol.KubeObjectOwners, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ownerRequests = append(f.ownerRequests, req)
	return protocol.KubeObjectOwners{Objects: append([]protocol.KubeObjectOwner{}, f.owners...),
		NotPermitted: append([]protocol.KubeGroupKind{}, f.notPermitted...)}, nil
}

func (f *fakeKube) ApplyAvailable(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available
}

func (f *fakeKube) Apply(ctx context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.KubeApplyRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	apply := f.apply
	f.mu.Unlock()
	return apply(ctx, req, run)
}

func (f *fakeKube) RemoveResource(ctx context.Context, _ string, req protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error) {
	f.mu.Lock()
	f.removals = append(f.removals, req)
	remove := f.remove
	f.mu.Unlock()
	return remove(ctx, req, run)
}

func (f *fakeKube) RefreshWorkloadAvailable(context.Context, string) error { return f.available }

func (f *fakeKube) RefreshWorkload(ctx context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.KubeRefreshRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	f.mu.Lock()
	f.refreshes = append(f.refreshes, req)
	refresh := f.refresh
	f.mu.Unlock()
	if refresh == nil {
		return orchestrator.Result{KubeRefreshed: protocol.KubeRefreshEnd{Changed: true}}, nil
	}
	return refresh(ctx, req, run)
}

func (f *fakeKube) RestartWorkloadAvailable(context.Context, string) error { return f.available }

func (f *fakeKube) RestartWorkload(_ context.Context, _ string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error) {
	var req protocol.KubeRestartRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return orchestrator.Result{}, err
	}
	f.mu.Lock()
	f.restarts = append(f.restarts, req)
	f.mu.Unlock()
	run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
	_, _ = run.Output.Write([]byte("Deployment shop/whoami: restarted\n"))
	return orchestrator.Result{KubeRestarted: protocol.KubeRestartEnd{RestartedAt: "2026-12-15T10:00:00Z"}}, nil
}

func (f *fakeKube) DryRun(_ context.Context, _ string, payload json.RawMessage) (protocol.KubePreview, error) {
	var req protocol.KubeApplyRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return protocol.KubePreview{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	dryRun := f.dryRun
	f.mu.Unlock()
	return dryRun(req)
}

// applyOK dispatches the deploy, prints every object as it came, as a
// careless worker might, the Secret's value included, and succeeds.
func applyOK(_ context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
	run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
	var end protocol.KubeApplyEnd
	for _, o := range req.Objects {
		_, _ = fmt.Fprintf(run.Output, "applied %s\n", o)
		var m struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal(o, &m)
		end.Applied = append(end.Applied, protocol.KubeObjectID{Kind: m.Kind, Namespace: m.Metadata.Namespace, Name: m.Metadata.Name})
	}
	return orchestrator.Result{Applied: end}, nil
}

// kubeEnv is a Kubernetes project with the namespace shop, its variables,
// the lab's registry, the resource whoami, and the deployments' service
// with a fake cluster.
type kubeEnv struct {
	*env
	kube      *fakeKube
	resources *resources.Service
	resource  resources.Resource
}

type nsCluster struct{}

func (nsCluster) Create(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (nsCluster) Delete(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (nsCluster) Namespaces(context.Context, string) (map[string]string, error) { return nil, nil }

type nsPublisher struct{}

func (nsPublisher) Updated(context.Context, namespaces.Namespace, bool) error { return nil }

type resPublisher struct{}

func (resPublisher) Updated(context.Context, resources.Resource, bool) error { return nil }

func newKubeEnv(t *testing.T) *kubeEnv {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
	res := resources.New(w.DB, w.RBAC, vars, w.Audit, resPublisher{})
	kube := &fakeKube{apply: applyOK}
	e := &kubeEnv{env: &env{t: t, w: w, stacks: st, projects: prj, vars: vars, owner: w.User(t)}, kube: kube, resources: res}
	e.s = deployments.New(deployments.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st, MaskSets: vars, Planner: plan.New(vars, regs, 0),
		Orchestrators: orchestrator.New(&fakeOrchestrator{}), Resources: res,
		ResourcePlanner: resplan.New(res, vars, regs, 0), Kubernetes: kube, Audit: w.Audit, Publisher: nopPublisher{}, Log: log,
	})
	t.Cleanup(func() {
		if err := e.s.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	e.project = w.ProjectOf(t, e.owner, string(projects.Kubernetes))
	e.ctx = testworld.As(t.Context(), e.owner)
	ns := namespaces.New(w.DB, w.RBAC, prj, w.Audit, nsCluster{}, nsPublisher{})
	if _, err := ns.Create(e.ctx, e.project, namespaces.NewNamespace{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []variables.NewVariable{
		{Name: "GREETING", Value: secret.FromString("hello")},
		{Name: "API_KEY", Secret: true, Value: secret.FromString(apiKey)},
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
	if e.resource, _, _, err = res.Create(e.ctx, e.project, resources.NewResource{Name: "whoami", Namespace: "shop",
		Content: whoami}); err != nil {
		t.Fatal(err)
	}
	e.target = e.worker(keys)
	theWorker.Store("id", e.target.WorkerID)
	return e
}

// deployedKinds returns the resource's deployed kinds, as stored.
func (e *kubeEnv) deployedKinds() []protocol.KubeGroupKind {
	e.t.Helper()
	row, err := e.w.DB.Read().GetResource(e.t.Context(), queries.GetResourceParams{ProjectID: e.project, ID: e.resource.ID})
	if err != nil {
		e.t.Fatal(err)
	}
	var kinds []protocol.KubeGroupKind
	if err := json.Unmarshal([]byte(row.DeployedKinds), &kinds); err != nil {
		e.t.Fatal(err)
	}
	return kinds
}

var whoamiKinds = []protocol.KubeGroupKind{{Kind: "ConfigMap"}, {Kind: "Secret"}, {Group: "apps", Kind: "Deployment"}}

// A resource's deploy plans its latest revision, records its kinds, runs
// through the Kubernetes orchestrator, and succeeds, with its output
// masked; no value of a secret is stored.
func TestDeployResource(t *testing.T) {
	e := newKubeEnv(t)
	d, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if d.ResourceID != e.resource.ID || d.StackID != "" || d.Action != stacks.ActionDeploy || d.RevisionNumber != 1 ||
		d.Status != stacks.StatusQueued || d.Trigger != deployments.TriggerAPI {
		t.Errorf("the deployment is %+v", d)
	}
	d = e.wait(d.ID)
	if d.Status != stacks.StatusSucceeded || d.WorkerID != e.target.WorkerID || d.RevisionNumber != 1 {
		t.Errorf("the deployment ended %+v", d)
	}
	text := e.text(d.ID)
	for _, want := range []string{"[mylab] deploying revision 1 of the resource whoami\n", "[mylab] variables: API_KEY, GREETING\n",
		"[mylab] pull secrets of the registries: registry:5000\n", "[mylab] on the server vm-5"} {
		if !strings.Contains(text, want) {
			t.Errorf("the output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, apiKey) || strings.Contains(text, registryPassword) {
		t.Errorf("the output has a secret:\n%s", text)
	}
	req := e.kube.requests[0]
	if req.ResourceID != e.resource.ID || req.RevisionNumber != 1 || !slices.Equal(req.Namespaces, []string{"shop"}) ||
		!slices.Equal(req.Kinds, whoamiKinds) || len(req.Objects) != 4 {
		t.Errorf("the request is %+v", req)
	}
	if got := e.deployedKinds(); !slices.Equal(got, whoamiKinds) {
		t.Errorf("the deployed kinds are %v", got)
	}
	got, err := e.s.Get(e.ctx, e.project, d.ID)
	if err != nil || got.ResourceID != e.resource.ID || got.RevisionNumber != 1 {
		t.Errorf("Get = %+v, %v", got, err)
	}
	list, err := e.s.ListResource(e.ctx, e.project, e.resource.ID, deployments.Filter{}, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != d.ID || list[0].RevisionNumber != 1 {
		t.Errorf("ListResource = %+v, %v", list, err)
	}
	started := e.lastAudit(audit.DeploymentStarted)
	if !strings.Contains(started.Details, `"resource_id":"`+e.resource.ID+`"`) {
		t.Errorf("deployment.started's details are %s", started.Details)
	}
	searchDBFor(t, e.w.DB, []string{"registry:5000/whoami:1.10"}, apiKey, registryPassword)

	// A revision without the ConfigMap keeps its kind among the deployed
	// ones, so that pruning finds it.
	if _, err := e.resources.AddRevision(e.ctx, e.project, e.resource.ID, resources.NewRevision{
		Content: whoami[strings.Index(whoami, "---\n")+4:], BaseRevision: 1}); err != nil {
		t.Fatal(err)
	}
	d2, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{ExpectedRevision: new(int64(2))})
	if err != nil {
		t.Fatal(err)
	}
	if e.wait(d2.ID).Status != stacks.StatusSucceeded {
		t.Fatal(e.text(d2.ID))
	}
	if req := e.kube.requests[1]; !slices.Equal(req.Kinds, whoamiKinds) || len(req.Objects) != 3 {
		t.Errorf("the second request's kinds are %v, with %d objects", req.Kinds, len(req.Objects))
	}

	// A resource that may be deployed can't be deleted.
	if err := e.resources.Delete(e.ctx, e.project, e.resource.ID); code(err) != "resource_deployed" {
		t.Errorf("deleting a deployed resource = %v", err)
	}
}

// The checks before a deploy, in DEP-05's order, and P22.
func TestDeployResourceRefusals(t *testing.T) {
	e := newKubeEnv(t)
	if _, err := e.s.DeployResource(e.ctx, e.project, "nope", deployments.NewDeployment{}); code(err) != "resource_not_found" {
		t.Errorf("an unknown resource = %v", err)
	}
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{ExpectedRevision: new(int64(2)),
		Timeout: time.Second}); code(err) != "stale_revision" {
		t.Errorf("a stale revision = %v", err)
	}
	if err := e.vars.Delete(e.ctx, e.project, "GREETING"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{Timeout: time.Second}); code(err) != "variables_missing" {
		t.Errorf("a missing variable = %v", err)
	}
	if _, err := e.vars.Create(e.ctx, e.project, variables.NewVariable{Name: "GREETING", Secret: true, Value: secret.FromString("a secret greeting")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{Timeout: time.Second}); code(err) != "resource_invalid" {
		t.Errorf("a variable that became secret = %v", err)
	}
	if err := e.vars.Delete(e.ctx, e.project, "GREETING"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.vars.Create(e.ctx, e.project, variables.NewVariable{Name: "GREETING", Value: secret.FromString("hi")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{Timeout: time.Second}); code(err) != "validation_failed" {
		t.Errorf("a timeout of 1 s = %v", err)
	}
	e.kube.available = orchestrator.ErrNoKubernetesWorker
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{}); code(err) != "cluster_unavailable" {
		t.Errorf("no worker = %v", err)
	}
	e.kube.available = nil

	// One at a time: a second deploy, or an undeploy, waits for the first.
	release := make(chan struct{})
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		<-release
		return applyOK(ctx, req, run)
	}
	d, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{}); code(err) != "deployment_in_progress" {
		t.Errorf("a second deploy = %v", err)
	}
	if _, err := e.s.UndeployResource(e.ctx, e.project, e.resource.ID, deployments.ResourceUndeploy{Confirm: "whoami"}); code(err) != "deployment_in_progress" {
		t.Errorf("an undeploy during a deploy = %v", err)
	}
	if err := e.resources.Delete(e.ctx, e.project, e.resource.ID); code(err) != "deployment_in_progress" {
		t.Errorf("a deletion during a deploy = %v", err)
	}
	close(release)
	e.wait(d.ID)
}

// A resource's new revision that deploys saves the revision and the
// deployment together, or neither (#244): a caller without
// deployments.create, a timeout out of range, a cluster without a worker,
// and a deployment in progress save nothing. The revision's own refusals are
// its save's.
func TestAddResourceRevisionAndDeploy(t *testing.T) {
	e := newKubeEnv(t)
	changed := resources.NewRevision{Content: strings.Replace(whoami, "whoami:1.10", "whoami:1.11", 1), BaseRevision: 1,
		Description: "1.11"}
	revisions := func() int {
		t.Helper()
		revs, err := e.resources.Revisions(e.ctx, e.project, e.resource.ID, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(revs)
	}
	saver := e.w.User(t)
	e.w.Bind(t, e.project, saver, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.ResourcesRead, rbac.ResourcesUpdate).Name)
	for what, tt := range map[string]struct {
		ctx  context.Context
		nr   resources.NewRevision
		nd   deployments.NewDeployment
		code string
	}{
		"without deployments.create":   {ctx: testworld.As(t.Context(), saver), nr: changed, code: rbac.CodePermissionDenied},
		"a timeout of 30 s":            {ctx: e.ctx, nr: changed, nd: deployments.NewDeployment{Timeout: 30 * time.Second}, code: "validation_failed"},
		"a base that isn't the latest": {ctx: e.ctx, nr: resources.NewRevision{Content: changed.Content, BaseRevision: 2}, code: "revision_conflict"},
		"the latest's content":         {ctx: e.ctx, nr: resources.NewRevision{Content: whoami, BaseRevision: 1}, code: "revision_unchanged"},
	} {
		if _, _, err := e.s.AddResourceRevisionAndDeploy(tt.ctx, e.project, e.resource.ID, tt.nr, tt.nd); code(err) != tt.code {
			t.Errorf("%s = %v, want %s", what, err, tt.code)
		}
	}
	e.kube.available = orchestrator.ErrNoKubernetesWorker
	if _, _, err := e.s.AddResourceRevisionAndDeploy(e.ctx, e.project, e.resource.ID, changed, deployments.NewDeployment{}); code(err) != "cluster_unavailable" {
		t.Errorf("no worker = %v", err)
	}
	e.kube.available = nil
	release := make(chan struct{})
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		<-release
		return applyOK(ctx, req, run)
	}
	first, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.AddResourceRevisionAndDeploy(e.ctx, e.project, e.resource.ID, changed, deployments.NewDeployment{}); code(err) != "deployment_in_progress" {
		t.Errorf("during a deployment = %v", err)
	}
	close(release)
	e.wait(first.ID)
	if n := revisions(); n != 1 {
		t.Fatalf("the refusals left %d revisions", n)
	}

	rev, d, err := e.s.AddResourceRevisionAndDeploy(e.ctx, e.project, e.resource.ID, changed,
		deployments.NewDeployment{Timeout: 2 * time.Minute, Trigger: deployments.TriggerCLI, ExpectedRevision: new(int64(7))})
	if err != nil {
		t.Fatal(err)
	}
	if rev.Number != 2 || rev.Description != "1.11" || d.ResourceID != e.resource.ID || d.RevisionNumber != 2 ||
		d.RevisionID != rev.ID || d.Trigger != deployments.TriggerCLI || d.Timeout != 2*time.Minute {
		t.Errorf("the save saved %+v and %+v", rev, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s:\n%s", d.Status, e.text(d.ID))
	}
	if req := e.kube.requests[len(e.kube.requests)-1]; req.RevisionNumber != 2 || req.ResourceID != e.resource.ID ||
		!strings.Contains(e.text(d.ID), "[mylab] deploying revision 2 of the resource whoami\n") {
		t.Errorf("the deploy's request is %+v", req)
	}
	if n := revisions(); n != 2 {
		t.Errorf("the resource has %d revisions", n)
	}
}

// A resource's restore that deploys saves the revision and the deployment
// together, or neither (#253), as a stack's does: a caller without
// deployments.create, a timeout out of range, a cluster without a worker,
// and a deployment in progress save nothing. The restore's own refusals are
// its save's.
func TestRestoreResourceAndDeploy(t *testing.T) {
	e := newKubeEnv(t)
	if _, err := e.resources.AddRevision(e.ctx, e.project, e.resource.ID, resources.NewRevision{
		Content: strings.Replace(whoami, "whoami:1.10", "whoami:1.11", 1), BaseRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	revisions := func() int {
		t.Helper()
		revs, err := e.resources.Revisions(e.ctx, e.project, e.resource.ID, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(revs)
	}
	restorer := e.w.User(t)
	e.w.Bind(t, e.project, restorer, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.ResourcesRead, rbac.ResourcesUpdate).Name)
	for what, tt := range map[string]struct {
		ctx    context.Context
		number int64
		nd     deployments.NewDeployment
		code   string
	}{
		"without deployments.create": {ctx: testworld.As(t.Context(), restorer), number: 1, code: rbac.CodePermissionDenied},
		"a timeout of 30 s":          {ctx: e.ctx, number: 1, nd: deployments.NewDeployment{Timeout: 30 * time.Second}, code: "validation_failed"},
		"a revision that isn't":      {ctx: e.ctx, number: 9, code: "revision_not_found"},
		"the latest's content":       {ctx: e.ctx, number: 2, code: "revision_unchanged"},
	} {
		if _, _, err := e.s.RestoreResourceAndDeploy(tt.ctx, e.project, e.resource.ID, tt.number, "", tt.nd); code(err) != tt.code {
			t.Errorf("%s = %v, want %s", what, err, tt.code)
		}
	}
	e.kube.available = orchestrator.ErrNoKubernetesWorker
	if _, _, err := e.s.RestoreResourceAndDeploy(e.ctx, e.project, e.resource.ID, 1, "", deployments.NewDeployment{}); code(err) != "cluster_unavailable" {
		t.Errorf("no worker = %v", err)
	}
	e.kube.available = nil
	release := make(chan struct{})
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		<-release
		return applyOK(ctx, req, run)
	}
	first, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.RestoreResourceAndDeploy(e.ctx, e.project, e.resource.ID, 1, "", deployments.NewDeployment{}); code(err) != "deployment_in_progress" {
		t.Errorf("during a deployment = %v", err)
	}
	close(release)
	e.wait(first.ID)
	if n := revisions(); n != 2 {
		t.Fatalf("the refusals left %d revisions", n)
	}

	rev, d, err := e.s.RestoreResourceAndDeploy(e.ctx, e.project, e.resource.ID, 1, "Back to 1.10",
		deployments.NewDeployment{Timeout: 2 * time.Minute, Trigger: deployments.TriggerCLI, ExpectedRevision: new(int64(7))})
	if err != nil {
		t.Fatal(err)
	}
	if rev.Number != 3 || rev.RestoredFrom != 1 || rev.Source != resources.SourceRestore || rev.Description != "Back to 1.10" ||
		rev.Content != whoami || d.ResourceID != e.resource.ID || d.RevisionNumber != 3 || d.RevisionID != rev.ID ||
		d.Trigger != deployments.TriggerCLI || d.Timeout != 2*time.Minute {
		t.Errorf("the restore saved %+v and %+v", rev, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s:\n%s", d.Status, e.text(d.ID))
	}
	if req := e.kube.requests[len(e.kube.requests)-1]; req.RevisionNumber != 3 || req.ResourceID != e.resource.ID ||
		!strings.Contains(e.text(d.ID), "[mylab] deploying revision 3 of the resource whoami\n") {
		t.Errorf("the deploy's request is %+v", req)
	}
	if n := revisions(); n != 3 {
		t.Errorf("the resource has %d revisions", n)
	}
}

// A resource that's created and deployed is saved with its revision 1, its
// objects and the deployment, or none of them is (#244).
func TestCreateResourceAndDeploy(t *testing.T) {
	e := newKubeEnv(t)
	nr := resources.NewResource{Name: "echo", Namespace: "shop", Content: strings.ReplaceAll(whoami, "whoami", "echo")}
	creator := e.w.User(t)
	e.w.Bind(t, e.project, creator, e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.ResourcesRead, rbac.ResourcesCreate).Name)
	if _, _, _, _, err := e.s.CreateResourceAndDeploy(testworld.As(t.Context(), creator), e.project, nr, deployments.NewDeployment{}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("without deployments.create = %v", err)
	}
	e.kube.available = orchestrator.ErrNoKubernetesWorker
	if _, _, _, _, err := e.s.CreateResourceAndDeploy(e.ctx, e.project, nr, deployments.NewDeployment{}); code(err) != "cluster_unavailable" {
		t.Errorf("no worker = %v", err)
	}
	e.kube.available = nil
	if _, _, _, _, err := e.s.CreateResourceAndDeploy(e.ctx, e.project, resources.NewResource{Name: "whoami", Namespace: "shop", Content: nr.Content},
		deployments.NewDeployment{}); code(err) != "resource_name_taken" {
		t.Errorf("a name that's taken = %v", err)
	}
	if list, err := e.resources.List(e.ctx, e.project, "", "", 10); err != nil || len(list) != 1 {
		t.Fatalf("the refusals left the resources %+v, %v", list, err)
	}

	res, rev, objs, d, err := e.s.CreateResourceAndDeploy(e.ctx, e.project, nr, deployments.NewDeployment{Trigger: deployments.TriggerCLI})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "echo" || res.Namespace != "shop" || res.Latest.Number != 1 || rev.Number != 1 || len(objs) != 3 ||
		d.ResourceID != res.ID || d.RevisionID != rev.ID || d.RevisionNumber != 1 || d.Trigger != deployments.TriggerCLI {
		t.Errorf("the create saved %+v, %+v, %+v and %+v", res, rev, objs, d)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Errorf("the deployment ended %s:\n%s", d.Status, e.text(d.ID))
	}
	if req := e.kube.requests[len(e.kube.requests)-1]; req.ResourceID != res.ID || req.RevisionNumber != 1 {
		t.Errorf("the deploy's request is %+v", req)
	}
	if got, _, _, err := e.resources.Get(e.ctx, e.project, res.ID); err != nil || got.Name != "echo" {
		t.Errorf("Get = %+v, %v", got, err)
	}
}

// A rollout that fails ends the deployment failed, with the worker's code.
func TestResourceFailure(t *testing.T) {
	e := newKubeEnv(t)
	e.kube.apply = func(_ context.Context, _ protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
		_, _ = io.WriteString(run.Output, "Deployment shop/whoami: 0 of 1 updated, 0 available\n")
		return orchestrator.Result{}, &orchestrator.Failure{Code: orchestrator.CodeRolloutFailed,
			Message: "the pod shop/whoami-1 of Deployment shop/whoami doesn't come up: ImagePullBackOff"}
	}
	d, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusFailed {
		t.Errorf("the deployment is %s", d.Status)
	}
	if text := e.text(d.ID); !strings.HasSuffix(text, "[mylab] failed: rollout_failed: the pod shop/whoami-1 of "+
		"Deployment shop/whoami doesn't come up: ImagePullBackOff\n") {
		t.Errorf("the output is\n%s", text)
	}
}

// removeKept removes the resource's objects, but a PVC, which it keeps.
func removeKept(_ context.Context, _ protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error) {
	run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
	_, _ = io.WriteString(run.Output, "Deployment shop/whoami deleted\n")
	return orchestrator.Result{KubeRemoved: protocol.KubeRemoveEnd{
		Removed: []protocol.KubeObjectID{{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "whoami"}},
		Kept:    []protocol.KubeObjectID{{Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"}},
	}}, nil
}

// An undeploy removes the resource's objects of its deployed kinds, keeps
// the PVCs' kind when it kept some, and then the resource may be deleted;
// forgetting needs no worker.
func TestUndeployResource(t *testing.T) {
	e := newKubeEnv(t)
	d, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(d.ID)
	if _, err := e.s.UndeployResource(e.ctx, e.project, e.resource.ID, deployments.ResourceUndeploy{Confirm: "who"}); code(err) != "confirmation_mismatch" {
		t.Errorf("a wrong confirmation = %v", err)
	}
	e.kube.remove = removeKept
	r, err := e.s.UndeployResource(e.ctx, e.project, e.resource.ID, deployments.ResourceUndeploy{Confirm: "whoami"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != stacks.ActionRemove || r.ResourceID != e.resource.ID || r.RevisionNumber != 0 || r.Timeout != deployments.DefaultRemoveTimeout {
		t.Errorf("the removal is %+v", r)
	}
	if r = e.wait(r.ID); r.Status != stacks.StatusSucceeded {
		t.Fatalf("the removal ended %s:\n%s", r.Status, e.text(r.ID))
	}
	rm := e.kube.removals[0]
	if rm.DeleteVolumes || !slices.Equal(rm.Kinds, whoamiKinds) || !slices.Equal(rm.Namespaces, []string{"shop"}) {
		t.Errorf("the removal's request is %+v", rm)
	}
	if text := e.text(r.ID); !strings.Contains(text, "PVCs stay, with their data") {
		t.Errorf("the removal's output is\n%s", text)
	}
	if got := e.deployedKinds(); !slices.Equal(got, []protocol.KubeGroupKind{{Kind: "PersistentVolumeClaim"}}) {
		t.Errorf("after keeping a PVC, the deployed kinds are %v", got)
	}
	undeployed := e.lastAudit(audit.ResourceUndeployed)
	if undeployed.TargetID == nil || *undeployed.TargetID != e.resource.ID || !strings.Contains(undeployed.Details, `"delete_volumes":false`) {
		t.Errorf("resource.undeployed is %+v", undeployed)
	}

	// With the volumes: nothing is left.
	e.kube.remove = func(_ context.Context, req protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error) {
		run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
		return orchestrator.Result{KubeRemoved: protocol.KubeRemoveEnd{Removed: []protocol.KubeObjectID{
			{Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"}}}}, nil
	}
	r, err = e.s.UndeployResource(e.ctx, e.project, e.resource.ID, deployments.ResourceUndeploy{Confirm: "whoami", DeleteVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(r.ID)
	if rm := e.kube.removals[1]; !rm.DeleteVolumes || !slices.Contains(rm.Kinds, protocol.KubeGroupKind{Kind: "PersistentVolumeClaim"}) {
		t.Errorf("the second removal's request is %+v", rm)
	}
	if got := e.deployedKinds(); len(got) != 0 {
		t.Errorf("after deleting the volumes, the deployed kinds are %v", got)
	}
	if err := e.resources.Delete(e.ctx, e.project, e.resource.ID); err != nil {
		t.Errorf("deleting an undeployed resource = %v", err)
	}
}

func TestForgetResource(t *testing.T) {
	e := newKubeEnv(t)
	d, err := e.s.DeployResource(e.ctx, e.project, e.resource.ID, deployments.NewDeployment{})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(d.ID)
	e.kube.available = orchestrator.ErrNoKubernetesWorker
	r, err := e.s.UndeployResource(e.ctx, e.project, e.resource.ID, deployments.ResourceUndeploy{Confirm: "whoami", Forget: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != stacks.StatusSucceeded || e.text(r.ID) != deployments.ForgottenLine+"\n" || len(e.kube.removals) != 0 {
		t.Errorf("the forgotten removal is %+v: %q", r, e.text(r.ID))
	}
	if got := e.deployedKinds(); len(got) != 0 {
		t.Errorf("after forgetting, the deployed kinds are %v", got)
	}
	if err := e.resources.Delete(e.ctx, e.project, e.resource.ID); err != nil {
		t.Errorf("deleting a forgotten resource = %v", err)
	}
}

// A preview plans as a deploy, with the deployed kinds for pruning, saves
// nothing, and maps the worker's refusal of the file.
func TestPreviewResource(t *testing.T) {
	e := newKubeEnv(t)
	e.kube.dryRun = func(req protocol.KubeApplyRequest) (protocol.KubePreview, error) {
		out := protocol.KubePreview{Pruned: []protocol.KubeObjectID{}, Kept: []protocol.KubeObjectID{}}
		for range req.Objects {
			out.Objects = append(out.Objects, protocol.KubePreviewObject{Action: protocol.KubeCreated,
				Error: "echoed " + apiKey})
		}
		return out, nil
	}
	p, err := e.s.PreviewResource(e.ctx, e.project, e.resource.ID, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.RevisionNumber != 1 || len(p.Objects) != 4 || strings.Contains(p.Objects[0].Error, apiKey) {
		t.Errorf("the preview is %+v", p)
	}
	content := whoami[strings.Index(whoami, "---\n")+4:]
	if p, err = e.s.PreviewResource(e.ctx, e.project, e.resource.ID, 0, &content); err != nil || p.RevisionNumber != 0 || len(p.Objects) != 3 {
		t.Errorf("a file's preview = %+v, %v", p, err)
	}
	if _, err := e.s.PreviewResource(e.ctx, e.project, e.resource.ID, 7, nil); code(err) != "revision_not_found" {
		t.Errorf("an unknown revision's preview = %v", err)
	}
	e.kube.dryRun = func(protocol.KubeApplyRequest) (protocol.KubePreview, error) {
		return protocol.KubePreview{}, protocol.Errorf(protocol.CodeBadRequest, "the object isn't labelled")
	}
	if _, err := e.s.PreviewResource(e.ctx, e.project, e.resource.ID, 0, nil); code(err) != "resource_invalid" {
		t.Errorf("a refused file's preview = %v", err)
	}
	list, err := e.s.ListResource(e.ctx, e.project, e.resource.ID, deployments.Filter{}, "", 10)
	if err != nil || len(list) != 0 {
		t.Errorf("a preview created deployments: %v, %v", list, err)
	}
	if got := e.deployedKinds(); len(got) != 0 {
		t.Errorf("a preview recorded the kinds %v", got)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// crdFile is a CRD of the kind Widget, and a Widget in shop.
const crdFile = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec: {group: example.com, scope: Namespaced, names: {kind: Widget, plural: widgets}}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: w}
`

// A resource's CRD that the cluster has as another project's is a 409
// owned_by_another_project; without myLab's labels, a 409
// object_not_managed, unless the deploy adopts it. The deploy's request
// carries the project's kinds; a CRD that it kept is the resource's
// missing object; an undeploy deletes the CRDs only for an admin (K8S-14).
func TestDeployClusterScoped(t *testing.T) {
	e := newKubeEnv(t)
	prj := projects.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit)
	admin := e.w.User(t, rbac.AdminRole)
	kinds := []protocol.KubeGroupKind{{Group: protocol.CRDGroup, Kind: protocol.CRDKind}}
	if _, err := prj.Update(testworld.As(t.Context(), admin), e.project, projects.Update{ClusterKinds: &kinds}); err != nil {
		t.Fatal(err)
	}
	res, _, _, err := e.resources.Create(e.ctx, e.project, resources.NewResource{Name: "widgets", Namespace: "shop", Content: crdFile})
	if err != nil {
		t.Fatal(err)
	}
	crd := protocol.KubeObjectID{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "widgets.example.com"}
	// Workers that may not change CRDs, as a formed cluster's whose role
	// k3s-cluster made before: the refusal says what grants them.
	e.kube.notPermitted = kinds
	_, err = e.s.DeployResource(e.ctx, e.project, res.ID, deployments.NewDeployment{})
	if ae, _ := errors.AsType[*apperr.Error](err); code(err) != "cluster_scoped_not_permitted" || ae == nil ||
		!strings.Contains(fmt.Sprint(ae.Details), "k3s-cluster") {
		t.Errorf("CRDs that the workers may not change = %v", err)
	}
	e.kube.notPermitted = nil
	e.kube.owners = []protocol.KubeObjectOwner{{KubeObjectID: crd, Managed: true, ProjectID: "another", ResourceID: "r9"}}
	if _, err := e.s.DeployResource(e.ctx, e.project, res.ID, deployments.NewDeployment{Adopt: true}); code(err) != "owned_by_another_project" {
		t.Errorf("another project's CRD = %v", err)
	}
	if reqs := e.kube.ownerRequests; len(reqs) != 2 || reqs[0].ProjectID != e.project || len(reqs[0].Objects) != 2 ||
		reqs[0].Objects[0] != crd {
		t.Errorf("k8s.object_owners was asked %+v", reqs)
	}
	e.kube.owners = []protocol.KubeObjectOwner{{KubeObjectID: crd}}
	if _, err := e.s.DeployResource(e.ctx, e.project, res.ID, deployments.NewDeployment{}); code(err) != "object_not_managed" {
		t.Errorf("a CRD without myLab's labels = %v", err)
	}
	e.kube.apply = func(ctx context.Context, req protocol.KubeApplyRequest, run orchestrator.Run) (orchestrator.Result, error) {
		r, err := applyOK(ctx, req, run)
		r.Applied.Kept = []protocol.KubeObjectID{crd, {Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"}}
		return r, err
	}
	d, err := e.s.DeployResource(e.ctx, e.project, res.ID, deployments.NewDeployment{Adopt: true})
	if err != nil {
		t.Fatal(err)
	}
	if d = e.wait(d.ID); d.Status != stacks.StatusSucceeded {
		t.Fatalf("the deploy ended %s:\n%s", d.Status, e.text(d.ID))
	}
	req := e.kube.requests[len(e.kube.requests)-1]
	if !req.Adopt || !slices.Equal(req.ClusterKinds, kinds) || !strings.Contains(e.text(d.ID), "[mylab] adopting") {
		t.Errorf("the deploy's request is %+v; its output\n%s", req, e.text(d.ID))
	}
	if started := e.lastAudit(audit.DeploymentStarted); !strings.Contains(started.Details, `"adopt":true`) {
		t.Errorf("deployment.started is %+v", started)
	}
	// The kept CRD, the project's now, is the resource's missing object
	// while its revision hasn't it.
	e.kube.owners = []protocol.KubeObjectOwner{{KubeObjectID: crd, Managed: true, ProjectID: e.project, ResourceID: res.ID}}
	widget := crdFile[strings.Index(crdFile, "---\n")+4:]
	if _, err := e.resources.AddRevision(e.ctx, e.project, res.ID, resources.NewRevision{Content: widget, BaseRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if d, err = e.s.DeployResource(e.ctx, e.project, res.ID, deployments.NewDeployment{}); err != nil {
		t.Fatal(err)
	}
	e.wait(d.ID)
	_, _, objs, err := e.resources.Get(e.ctx, e.project, res.ID)
	if err != nil || len(objs) != 2 || objs[0].Kind != protocol.CRDKind || !objs[0].Missing || objs[1].Missing {
		t.Errorf("the resource's objects are %+v, %v", objs, err)
	}

	// Deleting the CRDs is an admin's.
	_, err = e.s.UndeployResource(e.ctx, e.project, res.ID, deployments.ResourceUndeploy{Confirm: "widgets", DeleteCRDs: true})
	if code(err) != "permission_denied" {
		t.Errorf("the owner's undeploy with the CRDs = %v", err)
	}
	e.kube.remove = func(_ context.Context, req protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error) {
		run.Dispatched(orchestrator.Target{WorkerID: workerOf(run), ServerName: "vm-5"})
		return orchestrator.Result{KubeRemoved: protocol.KubeRemoveEnd{Removed: []protocol.KubeObjectID{crd}}}, nil
	}
	r, err := e.s.UndeployResource(testworld.As(t.Context(), admin), e.project, res.ID,
		deployments.ResourceUndeploy{Confirm: "widgets", DeleteCRDs: true})
	if err != nil {
		t.Fatal(err)
	}
	if r = e.wait(r.ID); r.Status != stacks.StatusSucceeded || !e.kube.removals[0].DeleteCRDs ||
		!slices.Contains(e.kube.removals[0].Kinds, kinds[0]) {
		t.Fatalf("the removal ended %s with the request %+v", r.Status, e.kube.removals)
	}
	if _, _, objs, err := e.resources.Get(e.ctx, e.project, res.ID); err != nil || len(objs) != 1 || objs[0].Missing {
		t.Errorf("after deleting the CRDs, the objects are %+v, %v", objs, err)
	}
}
