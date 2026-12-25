package namespaces_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/protocol"
)

// fakeCluster is a project's cluster: the namespaces that it has, by
// name, with their mylab.namespace_id, and the calls that it got.
type fakeCluster struct {
	mu     sync.Mutex
	ns     map[string]string
	calls  []string
	failed error
}

func (c *fakeCluster) Create(_ context.Context, projectID string, ns protocol.KubeNamespaceSpec) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, fmt.Sprintf("create %s %s", ns.Name, projectID))
	if c.failed != nil {
		return false, c.failed
	}
	if id, ok := c.ns[ns.Name]; ok {
		if id != ns.NamespaceID {
			return false, apperr.New(apperr.Conflict, "conflict", "the namespace "+ns.Name+" exists in the cluster, and mylab doesn't manage it")
		}
		return false, nil
	}
	c.ns[ns.Name] = ns.NamespaceID
	return true, nil
}

func (c *fakeCluster) Delete(_ context.Context, _ string, ns protocol.KubeNamespaceSpec) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "delete "+ns.Name)
	if c.failed != nil {
		return false, c.failed
	}
	if c.ns[ns.Name] != ns.NamespaceID {
		return false, nil
	}
	delete(c.ns, ns.Name)
	return true, nil
}

func (c *fakeCluster) Namespaces(context.Context, string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed != nil {
		return nil, c.failed
	}
	return maps(c.ns), nil
}

func maps(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// fakePublisher records the events.
type fakePublisher struct {
	mu     sync.Mutex
	events []string
}

func (p *fakePublisher) Updated(_ context.Context, ns namespaces.Namespace, deleted bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, fmt.Sprintf("%s deleted=%t", ns.Name, deleted))
	return nil
}

type setup struct {
	s       *namespaces.Service
	w       *testworld.World
	cluster *fakeCluster
	pub     *fakePublisher
	prj     *projects.Service
}

func newService(t *testing.T) setup {
	t.Helper()
	w := testworld.New(t)
	cluster := &fakeCluster{ns: map[string]string{"web": ""}}
	pub := &fakePublisher{}
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	return setup{s: namespaces.New(w.DB, w.RBAC, prj, w.Audit, cluster, pub), w: w, cluster: cluster, pub: pub, prj: prj}
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

// A namespace is created in the cluster, then saved, with its event and
// its audit event; its name is checked first.
func TestCreate(t *testing.T) {
	st := newService(t)
	owner := st.w.User(t)
	project := st.w.ProjectOf(t, owner, string(projects.Kubernetes))
	ctx := testworld.As(t.Context(), owner)

	ns, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "shop", Description: "The shop"})
	if err != nil {
		t.Fatal(err)
	}
	if ns.Name != "shop" || ns.Description != "The shop" || ns.ProjectID != project || ns.CreatedBy != owner.ID {
		t.Errorf("the namespace is %+v", ns)
	}
	if st.cluster.ns["shop"] != ns.ID {
		t.Errorf("the cluster's namespace has the ID %q, want %q", st.cluster.ns["shop"], ns.ID)
	}
	if got, err := st.s.Get(ctx, project, ns.ID); err != nil || got != ns {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if in := st.s.InCluster(ctx, ns); in == nil || !*in {
		t.Errorf("InCluster = %v, want true", in)
	}
	checkEvent(t, st.w, project, audit.NamespaceCreated, ns.ID, `{"name":"shop"}`)

	for _, tt := range []struct {
		name, code string
	}{
		{"default", "namespace_name_reserved"},
		{"mylab-system", "namespace_name_reserved"},
		{"kube-test", "namespace_name_reserved"},
		{"Shop", "validation_failed"},
		{"1shop", "validation_failed"},
		{"shop-", "validation_failed"},
		{strings.Repeat("a", 64), "validation_failed"},
		{"shop", "namespace_name_taken"},
		{"web", namespaces.CodeExists},
	} {
		if _, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: tt.name}); code(err) != tt.code {
			t.Errorf("Create(%s) = %v, want %s", tt.name, err, tt.code)
		}
	}

	st.cluster.failed = orchestrator.ErrNoKubernetesWorker
	if _, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "blog"}); code(err) != "cluster_unavailable" {
		t.Errorf("Create without a worker = %v", err)
	}
	if list, _ := st.s.List(ctx, project, "", 10); len(list) != 1 {
		t.Errorf("the project has %d namespaces, want only shop: a failed creation saves nothing", len(list))
	}
	if in := st.s.InCluster(ctx, ns); in != nil {
		t.Errorf("InCluster without a worker = %v, want nil", *in)
	}
	if !slices.Equal(st.pub.events, []string{"shop deleted=false"}) {
		t.Errorf("the events are %q", st.pub.events)
	}
}

// Only a holder of namespaces.manage changes namespaces, and of
// namespaces.read reads them.
func TestPermissions(t *testing.T) {
	st := newService(t)
	owner, viewer := st.w.User(t), st.w.User(t)
	project := st.w.ProjectOf(t, owner, string(projects.Kubernetes))
	st.w.Bind(t, project, viewer, rbac.ViewerRole)
	ns, err := st.s.Create(testworld.As(t.Context(), owner), project, namespaces.NewNamespace{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	asViewer := testworld.As(t.Context(), viewer)
	if _, err := st.s.Get(asViewer, project, ns.ID); err != nil {
		t.Errorf("a viewer's Get = %v", err)
	}
	if _, err := st.s.Create(asViewer, project, namespaces.NewNamespace{Name: "blog"}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a viewer's Create = %v", err)
	}
	if err := st.s.Delete(asViewer, project, ns.ID, "shop"); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a viewer's Delete = %v", err)
	}
}

// Updating changes the description only, and records what changed; an
// update that changes nothing writes nothing.
func TestUpdate(t *testing.T) {
	st := newService(t)
	owner := st.w.User(t)
	project := st.w.ProjectOf(t, owner, string(projects.Kubernetes))
	ctx := testworld.As(t.Context(), owner)
	ns, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.s.Update(ctx, project, ns.ID, new("Shop"))
	if err != nil || got.Description != "Shop" || got.Name != "shop" {
		t.Errorf("Update = %+v, %v", got, err)
	}
	if _, err := st.s.Update(ctx, project, ns.ID, new("Shop")); err != nil {
		t.Fatal(err)
	}
	checkEvent(t, st.w, project, audit.NamespaceUpdated, ns.ID, `{"fields":["description"],"name":"shop"}`)
	if n := countEvents(t, st.w, project, "namespace.updated"); n != 1 {
		t.Errorf("%d namespace.updated events, want 1: the second update changed nothing", n)
	}
	if _, err := st.s.Update(ctx, project, "nope", new("x")); code(err) != "namespace_not_found" {
		t.Errorf("Update of a missing namespace = %v", err)
	}
}

// Deleting needs the name typed in, deletes the namespace from the cluster,
// then its row; one that the cluster doesn't have goes at once; a cluster
// that can't answer keeps the row.
func TestDelete(t *testing.T) {
	st := newService(t)
	owner := st.w.User(t)
	project := st.w.ProjectOf(t, owner, string(projects.Kubernetes))
	ctx := testworld.As(t.Context(), owner)
	ns, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.s.Delete(ctx, project, ns.ID, "shops"); code(err) != "confirmation_mismatch" {
		t.Errorf("Delete with another confirmation = %v", err)
	}
	st.cluster.failed = orchestrator.ErrNoKubernetesWorker
	if err := st.s.Delete(ctx, project, ns.ID, "shop"); code(err) != "cluster_unavailable" {
		t.Errorf("Delete without a worker = %v", err)
	}
	if _, err := st.s.Get(ctx, project, ns.ID); err != nil {
		t.Errorf("the namespace is gone after a failed deletion: %v", err)
	}
	st.cluster.failed = nil
	if err := st.s.Delete(ctx, project, ns.ID, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.cluster.ns["shop"]; ok {
		t.Error("the cluster still has the namespace")
	}
	if _, err := st.s.Get(ctx, project, ns.ID); code(err) != "namespace_not_found" {
		t.Errorf("Get after the deletion = %v", err)
	}
	checkEvent(t, st.w, project, audit.NamespaceDeleted, ns.ID, `{"existed":true,"name":"shop"}`)

	gone, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	delete(st.cluster.ns, "blog")
	if err := st.s.Delete(ctx, project, gone.ID, "blog"); err != nil {
		t.Fatal(err)
	}
	checkEvent(t, st.w, project, audit.NamespaceDeleted, gone.ID, `{"existed":false,"name":"blog"}`)
	if want := []string{"shop deleted=false", "shop deleted=true", "blog deleted=false", "blog deleted=true"}; !slices.Equal(st.pub.events, want) {
		t.Errorf("the events are %q, want %q", st.pub.events, want)
	}
}

// A project with namespaces can't be deleted: they go first.
func TestProjectDeleteGuard(t *testing.T) {
	st := newService(t)
	owner := st.w.User(t)
	project := st.w.ProjectOf(t, owner, string(projects.Kubernetes))
	ctx := testworld.As(t.Context(), owner)
	ns, err := st.s.Create(ctx, project, namespaces.NewNamespace{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.prj.Get(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	err = st.prj.Delete(ctx, project, p.Name)
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != namespaces.CodeProjectHasNamespaces || len(e.Details) != 1 ||
		e.Details[0] != (apperr.Detail{Location: "namespace." + ns.ID, Message: "shop"}) {
		t.Errorf("deleting a project with a namespace = %v", err)
	}
	if err := st.s.Delete(ctx, project, ns.ID, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := st.prj.Delete(ctx, project, p.Name); err != nil {
		t.Errorf("deleting the project once its namespaces are gone = %v", err)
	}
}

// checkEvent fails the test unless the project's latest namespace event is
// the action about the namespace, with the details, as canonical JSON.
func checkEvent(t *testing.T, w *testworld.World, projectID string, action audit.Action, id, details string) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "namespace."}, "", 1)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the project's namespace events: %v, %v", entries, err)
	}
	e := entries[0]
	var v any
	if err := json.Unmarshal(e.Details, &v); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(v)
	if e.Action != action || e.TargetType != namespaces.TargetType || e.TargetID != id || string(got) != details {
		t.Errorf("the latest namespace event is %s on %s:%s %s, want %s on namespace:%s %s", e.Action, e.TargetType,
			e.TargetID, got, action, id, details)
	}
}

// countEvents counts the project's events of the action.
func countEvents(t *testing.T, w *testworld.World, projectID, action string) int {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: action}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}
