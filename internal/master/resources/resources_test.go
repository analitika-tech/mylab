package resources_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/protocol"
)

// cluster is the namespaces' fake cluster, which does as it's asked.
type cluster struct{}

func (cluster) Create(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (cluster) Delete(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (cluster) Namespaces(context.Context, string) (map[string]string, error) { return nil, nil }

type nopNamespaces struct{}

func (nopNamespaces) Updated(context.Context, namespaces.Namespace, bool) error { return nil }

type publisher struct {
	mu     sync.Mutex
	events []string
}

func (p *publisher) Updated(_ context.Context, r resources.Resource, deleted bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	ev := r.Name
	if deleted {
		ev += " deleted"
	}
	p.events = append(p.events, ev)
	return nil
}

// vars are the project's variables: DB_PASSWORD is secret.
type vars struct{}

func (vars) Kinds(_ context.Context, _ string, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		if n == "DB_PASSWORD" {
			out[n] = true
		}
	}
	return out, nil
}

type setup struct {
	s       *resources.Service
	ns      *namespaces.Service
	w       *testworld.World
	pub     *publisher
	ctx     context.Context
	project string
}

// newSetup returns a Kubernetes project with the namespace shop.
func newSetup(t *testing.T) setup {
	t.Helper()
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	pub := &publisher{}
	st := setup{s: resources.New(w.DB, w.RBAC, vars{}, w.Audit, pub),
		ns: namespaces.New(w.DB, w.RBAC, prj, w.Audit, cluster{}, nopNamespaces{}), w: w, pub: pub}
	owner := w.User(t)
	st.project = w.ProjectOf(t, owner, string(projects.Kubernetes))
	st.ctx = testworld.As(t.Context(), owner)
	if _, err := st.ns.Create(st.ctx, st.project, namespaces.NewNamespace{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	return st
}

const web = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: web
          image: nginx:1.29
          resources: {requests: {cpu: 10m}}
---
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  selector: {app: web}
`

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

// A file of two objects saves as one resource, with its objects; revisions
// as a stack's: the next number, conflicts, unchanged content and restores.
func TestResourceAndRevisions(t *testing.T) {
	st := newSetup(t)
	r, rev, objs, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web", Namespace: "shop", Content: web})
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "web" || r.Namespace != "shop" || rev.Number != 1 || rev.Source != resources.SourceSave || len(objs) != 2 ||
		objs[0] != (resources.Object{Group: "apps", Version: "v1", Kind: "Deployment", Namespace: "shop", Name: "web"}) {
		t.Fatalf("Create = %+v, %+v, %+v", r, rev, objs)
	}
	if _, _, got, err := st.s.Get(st.ctx, st.project, r.ID); err != nil || len(got) != 2 || got[1].Kind != "Service" {
		t.Errorf("Get's objects = %+v, %v", got, err)
	}

	two := strings.Replace(web, "replicas: 1", "replicas: 2", 1)
	if _, err := st.s.AddRevision(st.ctx, st.project, r.ID, resources.NewRevision{Content: two, BaseRevision: 2}); code(err) != "revision_conflict" {
		t.Errorf("a revision on a base that isn't the latest = %v", err)
	}
	if _, err := st.s.AddRevision(st.ctx, st.project, r.ID, resources.NewRevision{Content: web, BaseRevision: 1}); code(err) != "revision_unchanged" {
		t.Errorf("a revision of the same content = %v", err)
	}
	rev2, err := st.s.AddRevision(st.ctx, st.project, r.ID, resources.NewRevision{Content: two, BaseRevision: 1})
	if err != nil || rev2.Number != 2 {
		t.Fatalf("AddRevision = %+v, %v", rev2, err)
	}
	rev3, err := st.s.Restore(st.ctx, st.project, r.ID, 1, "")
	if err != nil || rev3.Number != 3 || rev3.Source != resources.SourceRestore || rev3.RestoredFrom != 1 || rev3.Content != web {
		t.Fatalf("Restore = %+v, %v", rev3, err)
	}
	list, err := st.s.Revisions(st.ctx, st.project, r.ID, 0, 10)
	if err != nil || len(list) != 3 || list[0].Number != 3 || list[2].Number != 1 || list[0].Content != "" {
		t.Errorf("Revisions = %+v, %v", list, err)
	}
	entries, err := st.w.Audit.List(t.Context(), audit.Filter{ProjectID: st.project, ActionPrefix: "resource."}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range entries {
		actions = append(actions, string(e.Action))
	}
	if want := "resource.revision_restored resource.revision_created resource.revision_created resource.created"; strings.Join(actions, " ") != want {
		t.Errorf("the audit events are %q, want %q", actions, want)
	}
	if err := st.s.Delete(st.ctx, st.project, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.s.Get(st.ctx, st.project, r.ID); code(err) != "resource_not_found" {
		t.Errorf("Get after the deletion = %v", err)
	}
	if want := "web web web web deleted"; strings.Join(st.pub.events, " ") != want {
		t.Errorf("the events are %q, want %q", st.pub.events, want)
	}
}

// The refusals: a file that the validation refuses, with each error's code
// in its details; another resource's object; a default namespace that the
// project hasn't.
func TestRefusals(t *testing.T) {
	st := newSetup(t)
	if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web", Namespace: "shop", Content: web}); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "copy", Namespace: "shop", Content: web})
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Code != "resource_invalid" || len(e.Details) != 2 || !strings.HasPrefix(e.Details[0].Message, "object_owned: ") ||
		e.Details[0].Line != 4 {
		t.Errorf("a second resource with the same objects = %v", err)
	}
	if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web2", Namespace: "nope", Content: web}); code(err) != "namespace_unknown" {
		t.Errorf("a default namespace that the project hasn't = %v", err)
	}
	secret := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n  namespace: shop\ndata:\n  p: ${DB_PASSWORD}\n" //nolint:gosec // G101: a reference, not a credential.
	_, _, _, err = st.s.Create(st.ctx, st.project, resources.NewResource{Name: "c", Content: secret})
	if e, ok := errors.AsType[*apperr.Error](err); !ok || len(e.Details) != 1 ||
		!strings.HasPrefix(e.Details[0].Message, "secret_variable_not_allowed: ") {
		t.Errorf("a secret variable outside a Secret = %v", err)
	}
	if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "Web", Content: web}); code(err) != "validation_failed" {
		t.Errorf("a name with a capital = %v", err)
	}
	if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web", Namespace: "shop",
		Content: strings.ReplaceAll(web, "web", "other")}); code(err) != "resource_name_taken" {
		t.Errorf("a name that the project has = %v", err)
	}
	r, err := st.s.Validate(st.ctx, st.project, "web", "shop", web)
	if err != nil || !r.Valid {
		t.Errorf("Validate of the resource's own file, by its name = %+v, %v", r.Errors, err)
	}
	if r, err := st.s.Validate(st.ctx, st.project, "", "shop", web); err != nil || r.Valid {
		t.Errorf("Validate of another's objects, without a name = %v, %v", r.Valid, err)
	}
}

// An object belongs to one resource, however many requests race.
func TestObjectRace(t *testing.T) {
	st := newSetup(t)
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, _, _, errs[i] = st.s.Create(st.ctx, st.project, resources.NewResource{
				Name: "web-" + strconv.Itoa(i), Namespace: "shop", Content: web,
			})
		})
	}
	wg.Wait()
	created := 0
	for _, err := range errs {
		switch c := code(err); {
		case err == nil:
			created++
		case c != "resource_invalid" && c != "object_owned":
			t.Errorf("a racing creation = %v", err)
		}
	}
	if created != 1 {
		t.Errorf("%d resources have the objects, want 1", created)
	}
}

// A namespace that a resource has objects in can't be deleted, and lists
// it.
func TestNamespaceInUse(t *testing.T) {
	st := newSetup(t)
	r, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web", Namespace: "shop", Content: web})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := st.ns.List(st.ctx, st.project, "", 10)
	shop := list[0]
	users, err := st.ns.Resources(st.ctx, shop)
	if err != nil || len(users) != 1 || users[0].Name != "web" {
		t.Errorf("the namespace's resources = %+v, %v", users, err)
	}
	err = st.ns.Delete(st.ctx, st.project, shop.ID, "shop")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != namespaces.CodeInUse || len(e.Details) != 1 ||
		e.Details[0] != (apperr.Detail{Location: "resource." + r.ID, Message: "web"}) {
		t.Errorf("deleting a namespace in use = %v", err)
	}
	if err := st.s.Delete(st.ctx, st.project, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ns.Delete(st.ctx, st.project, shop.ID, "shop"); err != nil {
		t.Errorf("deleting the namespace once its resource is gone = %v", err)
	}
}

// List keeps, with a namespace, the resources that have an object there.
func TestListByNamespace(t *testing.T) {
	st := newSetup(t)
	if _, err := st.ns.Create(st.ctx, st.project, namespaces.NewNamespace{Name: "blog"}); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"shop", "blog"} {
		if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "web-" + ns, Namespace: ns, Content: web}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.s.List(st.ctx, st.project, "", "", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("List = %d, %v", len(all), err)
	}
	blog, err := st.s.List(st.ctx, st.project, "blog", "", 10)
	if err != nil || len(blog) != 1 || blog[0].Name != "web-blog" || blog[0].Latest.Number != 1 {
		t.Errorf("List in blog = %+v, %v", blog, err)
	}
}

// crds is a CRD of the kind Widget, and a Widget in shop.
const crds = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec: {group: example.com, scope: Namespaced, names: {kind: Widget, plural: widgets}}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: w, namespace: shop}
`

// A resource holds a CRD once an admin allows the kind; the CRD has no
// namespace. One that a deploy kept, which the latest revision no longer
// has, is missing; another resource of the project that saves it takes it,
// and the resource's own revision that has it again too (K8S-14).
func TestClusterScopedAndMissing(t *testing.T) {
	st := newSetup(t)
	if _, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "crds", Content: crds}); !apperr.Is(err, apperr.Validation) ||
		!strings.Contains(err.Error(), "resource_invalid") {
		t.Fatalf("a CRD that the project doesn't allow = %v", err)
	}
	prj := projects.New(st.w.DB, st.w.RBAC, st.w.Keyring, st.w.Audit)
	asAdmin := testworld.As(t.Context(), st.w.User(t, rbac.AdminRole))
	if _, err := prj.Update(asAdmin, st.project, projects.Update{ClusterKinds: &[]protocol.KubeGroupKind{
		{Group: protocol.CRDGroup, Kind: protocol.CRDKind}}}); err != nil {
		t.Fatal(err)
	}
	r, _, objs, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "crds", Content: crds})
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].Kind != protocol.CRDKind || objs[0].Namespace != "" || objs[1].Namespace != "shop" {
		t.Fatalf("the objects are %+v", objs)
	}
	crd := protocol.KubeObjectID{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "widgets.example.com"}
	setMissing := func(id string, kept ...protocol.KubeObjectID) {
		t.Helper()
		if err := st.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			return resources.SetMissing(ctx, q, st.project, id, kept)
		}); err != nil {
			t.Fatal(err)
		}
	}
	missing := func(id string) []string {
		t.Helper()
		_, _, objs, err := st.s.Get(st.ctx, st.project, id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range objs {
			out = append(out, o.Kind+" "+o.Namespace+"/"+o.Name+" "+strconv.FormatBool(o.Missing))
		}
		return out
	}

	// The CRD is the latest revision's: a deploy's end that kept it
	// changes nothing.
	setMissing(r.ID, crd)
	if got := missing(r.ID); strings.Join(got, ", ") != "CustomResourceDefinition /widgets.example.com false, Widget shop/w false" {
		t.Errorf("the objects are %q", got)
	}
	// Without the CRD, then a deploy that kept it: missing.
	widget := crds[strings.Index(crds, "---\n")+4:]
	if _, err := st.s.AddRevision(st.ctx, st.project, r.ID, resources.NewRevision{Content: widget, BaseRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if got := missing(r.ID); strings.Join(got, ", ") != "Widget shop/w false" {
		t.Errorf("the objects after the revision are %q", got)
	}
	setMissing(r.ID, crd, protocol.KubeObjectID{Kind: "PersistentVolumeClaim", Namespace: "shop", Name: "data"})
	if got := missing(r.ID); strings.Join(got, ", ") != "CustomResourceDefinition /widgets.example.com true, Widget shop/w false" {
		t.Errorf("the objects after the deploy are %q", got)
	}

	// Another resource takes it, which keeps it from the first's next
	// deploy's end.
	crdOnly := crds[:strings.Index(crds, "---\n")]
	other, _, _, err := st.s.Create(st.ctx, st.project, resources.NewResource{Name: "other", Content: crdOnly})
	if err != nil {
		t.Fatalf("another resource with the missing CRD = %v", err)
	}
	setMissing(r.ID, crd)
	if got, want := missing(r.ID), "Widget shop/w false"; strings.Join(got, ", ") != want {
		t.Errorf("the first resource's objects are %q, want %q", got, want)
	}
	if got, want := missing(other.ID), "CustomResourceDefinition /widgets.example.com false"; strings.Join(got, ", ") != want {
		t.Errorf("the other resource's objects are %q, want %q", got, want)
	}
}
