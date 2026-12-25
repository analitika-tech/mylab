package kubernetes

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/rest"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// crdKinds allows the CustomResourceDefinitions (K8S-14).
var crdKinds = []protocol.KubeGroupKind{{Group: protocol.CRDGroup, Kind: protocol.CRDKind}}

// crdObjects are a deploy's cluster-scoped objects and custom resources: a
// CRD of the namespaced kind Widget, one of the cluster-scoped kind Gadget,
// a Widget in shop, a Gadget, and a ClusterRole.
var crdObjects = map[string]map[string]any{
	"crd": {"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": clusterMeta("widgets.example.com"),
		"spec": map[string]any{"group": "example.com", "scope": "Namespaced",
			"names":    map[string]any{"kind": "Widget", "plural": "widgets"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true}}}},
	"gadgets": {"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": clusterMeta("gadgets.example.com"),
		"spec": map[string]any{"group": "example.com", "scope": "Cluster",
			"names":    map[string]any{"kind": "Gadget", "plural": "gadgets"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true}}}},
	"widget":      {"apiVersion": "example.com/v1", "kind": "Widget", "metadata": objMeta("w"), "spec": map[string]any{"size": 1}},
	"gadget":      {"apiVersion": "example.com/v1", "kind": "Gadget", "metadata": clusterMeta("g")},
	"clusterrole": {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": clusterMeta("reader")},
}

func clusterMeta(name string) map[string]any {
	return map[string]any{"name": name, "labels": map[string]any{protocol.LabelResourceID: "r1",
		protocol.LabelManagedBy: protocol.ManagedByMyLab, protocol.LabelProjectID: "p1"}}
}

// crdRequest is a deploy's request of the objects, of deployRequest's or
// crdObjects', which allows the kinds.
func crdRequest(t *testing.T, allowed []protocol.KubeGroupKind, objs ...string) protocol.KubeApplyRequest {
	t.Helper()
	var plain []string
	req := deployRequest(t)
	for _, o := range objs {
		if m, ok := crdObjects[o]; ok {
			b, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			req.Objects = append(req.Objects, b)
			continue
		}
		plain = append(plain, o)
	}
	req.Objects = append(req.Objects, deployRequest(t, plain...).Objects...)
	req.ClusterKinds = allowed
	req.Kinds = append(req.Kinds, protocol.KubeGroupKind{Group: protocol.CRDGroup, Kind: protocol.CRDKind},
		protocol.KubeGroupKind{Group: "example.com", Kind: "Widget"}, protocol.KubeGroupKind{Group: "example.com", Kind: "Gadget"},
		protocol.KubeGroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"})
	return req
}

// serves makes the fake cluster's discovery serve example.com's kinds, as
// once their CRDs are Established, between two calls.
func serves(f *fakeCluster) {
	f.discovery.Resources = append(f.discovery.Resources, &metav1.APIResourceList{GroupVersion: "example.com/v1",
		APIResources: []metav1.APIResource{
			{Name: "widgets", Namespaced: true, Kind: "Widget", Verbs: metav1.Verbs{"get", "list", "patch", "delete"}},
			{Name: "gadgets", Kind: "Gadget", Verbs: metav1.Verbs{"get", "list", "patch", "delete"}},
		}})
}

// crdDriver is deployDriver, with the fake's discovery at hand.
func crdDriver(t *testing.T) (*fakeCluster, *mux.Mux) {
	t.Helper()
	f, clients := newFakeCluster(t)
	f.discovery = clients.Discovery.(*fakediscovery.FakeDiscovery)
	d := New(Options{ServerID: "s1",
		Credentials: func() (*rest.Config, string, error) { return &rest.Config{Host: "https://127.0.0.1:6443"}, "k1", nil },
		NewClients:  func(*rest.Config) (*Clients, error) { return clients, nil }})
	t.Cleanup(d.Close)
	if !d.Active(t.Context()) {
		t.Fatal("the driver isn't active")
	}
	return f, connect(t, d)
}

// A deploy applies the CRDs first, waits until they're Established, then
// the rest, their custom resources included, which the cluster didn't
// serve before; a cluster-scoped custom resource has no namespace. A CRD
// that the file no longer has is kept, never pruned; another
// cluster-scoped kind is pruned (K8S-14).
func TestApplyCRDs(t *testing.T) {
	f, m := crdDriver(t)
	all := append(slices.Clone(crdKinds), protocol.KubeGroupKind{Group: "example.com", Kind: "Gadget"},
		protocol.KubeGroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"})
	out, end, err := runApply(t, m, crdRequest(t, all, "cm", "widget", "gadget", "crd", "gadgets", "clusterrole"))
	if err != nil {
		t.Fatal(err)
	}
	want := "CustomResourceDefinition widgets.example.com created\nCustomResourceDefinition widgets.example.com: established\n" +
		"CustomResourceDefinition gadgets.example.com created\nCustomResourceDefinition gadgets.example.com: established\n" +
		"ClusterRole reader created\nConfigMap shop/cfg created\nWidget shop/w created\nGadget g created\n"
	if out != want {
		t.Errorf("the output is\n%s\nwant\n%s", out, want)
	}
	if len(end.Applied) != 6 || end.Applied[0].Namespace != "" || end.Applied[0].Name != "widgets.example.com" {
		t.Errorf("the end is %+v", end)
	}
	f.mu.Lock()
	_, crd := f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")]
	_, widget := f.objects[clusterKey("widgets", "shop", "w")]
	_, gadget := f.objects[clusterKey("gadgets", "", "g")]
	f.mu.Unlock()
	if !crd || !widget || !gadget {
		t.Errorf("the cluster has the CRD %v, the Widget %v, the Gadget %v", crd, widget, gadget)
	}

	// Without the CRDs and the ClusterRole: the CRDs stay, kept; the
	// ClusterRole is pruned.
	serves(f)
	out, end, err = runApply(t, m, crdRequest(t, all, "cm", "widget", "gadget"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Widget shop/w unchanged", "ClusterRole reader pruned",
		"CustomResourceDefinition widgets.example.com kept: the revision hasn't it, and a deploy never deletes a CustomResourceDefinition"} {
		if !strings.Contains(out, line) {
			t.Errorf("the second output has no %q:\n%s", line, out)
		}
	}
	var kept []string
	for _, k := range end.Kept {
		kept = append(kept, k.String())
	}
	if !slices.Equal(kept, []string{"CustomResourceDefinition gadgets.example.com", "CustomResourceDefinition widgets.example.com"}) ||
		len(end.Pruned) != 1 || end.Pruned[0].Kind != "ClusterRole" {
		t.Errorf("the second end is %+v", end)
	}
	f.mu.Lock()
	_, crd = f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")]
	_, role := f.objects[clusterKey("clusterroles", "", "reader")]
	f.mu.Unlock()
	if !crd || role {
		t.Errorf("the CRD is left: %v; the ClusterRole: %v", crd, role)
	}
}

// A cluster-scoped kind that the project doesn't allow, and a Namespace,
// fail before anything is applied; so does a CRD that the cluster has as
// another project's, or without myLab's labels, unless the deploy adopts
// it; one whose names the API server refuses fails as it's applied.
func TestApplyCRDsRefuses(t *testing.T) {
	f, m := crdDriver(t)
	if _, _, err := runApply(t, m, crdRequest(t, nil, "cm", "crd")); code(err) != protocol.CodeBadRequest ||
		!strings.Contains(err.Error(), "doesn't allow the kind") {
		t.Errorf("a CRD that the project doesn't allow = %v", err)
	}
	ns := crdRequest(t, []protocol.KubeGroupKind{{Group: "*", Kind: "*"}})
	b, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": clusterMeta("extra")})
	f.discovery.Resources[0].APIResources = append(f.discovery.Resources[0].APIResources,
		metav1.APIResource{Name: "namespaces", Kind: "Namespace", Verbs: metav1.Verbs{"get", "patch"}})
	ns.Objects = append(ns.Objects, b)
	if _, _, err := runApply(t, m, ns); code(err) != protocol.CodeBadRequest || !strings.Contains(err.Error(), "never a resource's") {
		t.Errorf("a Namespace = %v", err)
	}
	f.mu.Lock()
	n := len(f.objects)
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("the refusals left %d objects", n)
	}

	store := func(labels map[string]any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		meta := map[string]any{"name": "widgets.example.com", "resourceVersion": "100"}
		if labels != nil {
			meta["labels"] = labels
		}
		f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")] = &unstructured.Unstructured{
			Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": meta}}
	}
	store(map[string]any{protocol.LabelManagedBy: protocol.ManagedByMyLab, protocol.LabelProjectID: "p2",
		protocol.LabelResourceID: "r9"})
	if _, _, err := runApply(t, m, crdRequest(t, crdKinds, "cm", "crd")); code(err) != protocol.CodeConflict ||
		!strings.Contains(err.Error(), "owned_by_another_project") {
		t.Errorf("another project's CRD = %v", err)
	}
	req := crdRequest(t, crdKinds, "cm", "crd")
	req.Adopt = true
	if _, _, err := runApply(t, m, req); code(err) != protocol.CodeConflict {
		t.Errorf("another project's CRD, adopted = %v", err)
	}
	store(nil)
	if _, _, err := runApply(t, m, crdRequest(t, crdKinds, "cm", "crd")); code(err) != protocol.CodeConflict ||
		!strings.Contains(err.Error(), "object_not_managed") {
		t.Errorf("a CRD without myLab's labels = %v", err)
	}
	f.mu.Lock()
	_, cm := f.objects[clusterKey("configmaps", "shop", "cfg")]
	f.mu.Unlock()
	if cm {
		t.Error("a refused deploy applied the ConfigMap")
	}
	out, _, err := runApply(t, m, req)
	if err != nil || !strings.Contains(out, "CustomResourceDefinition widgets.example.com configured") {
		t.Errorf("the adopted CRD = %q, %v", out, err)
	}
	f.mu.Lock()
	labels := f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")].GetLabels()
	f.mu.Unlock()
	if labels[protocol.LabelProjectID] != "p1" || labels[protocol.LabelResourceID] != "r1" {
		t.Errorf("the adopted CRD's labels are %v", labels)
	}

	// A CRD whose names the API server refuses never gets Established.
	f.crdConditions = []any{map[string]any{"type": "NamesAccepted", "status": "False", "message": "the plural is taken"}}
	if _, _, err := runApply(t, m, crdRequest(t, crdKinds, "gadgets")); code(err) != protocol.CodeBadRequest ||
		!strings.Contains(err.Error(), "the plural is taken") {
		t.Errorf("a CRD whose names aren't accepted = %v", err)
	}
}

// The preview: a CRD's custom resource, whose kind the cluster doesn't
// serve yet, isn't dry-run; another project's CRD fails; one without
// myLab's labels warns that only adopt takes it over (K8S-14).
func TestDryRunCRDs(t *testing.T) {
	f, m := crdDriver(t)
	pre, err := mux.Call(ctx(t), m, protocol.K8sDryRun, crdRequest(t, crdKinds, "crd", "widget"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pre.Objects) != 2 || pre.Objects[0].Kind != "CustomResourceDefinition" || pre.Objects[0].Action != protocol.KubeCreated ||
		pre.Objects[1].Action != protocol.KubeCreated || len(pre.Objects[1].Warnings) != 1 ||
		!strings.Contains(pre.Objects[1].Warnings[0], "not dry-run") {
		t.Errorf("the preview is %+v", pre)
	}
	f.mu.Lock()
	f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")] = &unstructured.Unstructured{
		Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]any{"name": "widgets.example.com", "labels": map[string]any{protocol.LabelProjectID: "p2"}}}}
	f.mu.Unlock()
	pre, err = mux.Call(ctx(t), m, protocol.K8sDryRun, crdRequest(t, crdKinds, "crd"))
	if err != nil || pre.Objects[0].Action != protocol.KubeFailed || !strings.Contains(pre.Objects[0].Error, "another project's") {
		t.Errorf("another project's CRD's preview = %+v, %v", pre, err)
	}
	f.mu.Lock()
	f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")].SetLabels(nil)
	f.mu.Unlock()
	pre, err = mux.Call(ctx(t), m, protocol.K8sDryRun, crdRequest(t, crdKinds, "crd"))
	if err != nil || pre.Objects[0].Action == protocol.KubeFailed || len(pre.Objects[0].Warnings) != 1 ||
		!strings.Contains(pre.Objects[0].Warnings[0], "--adopt") {
		t.Errorf("an unlabelled CRD's preview = %+v, %v", pre, err)
	}
}

// k8s.object_owners answers the cluster-scoped objects that the cluster
// has, with their labels: not the namespaced ones, those that it hasn't,
// nor those of kinds that it doesn't serve (K8S-14).
func TestObjectOwners(t *testing.T) {
	f, m := crdDriver(t)
	f.mu.Lock()
	f.objects[clusterKey("customresourcedefinitions", "", "widgets.example.com")] = &unstructured.Unstructured{
		Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]any{"name": "widgets.example.com", "labels": map[string]any{
				protocol.LabelManagedBy: protocol.ManagedByMyLab, protocol.LabelProjectID: "p2", protocol.LabelResourceID: "r9"}}}}
	f.objects[clusterKey("configmaps", "shop", "cfg")] = &unstructured.Unstructured{
		Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "cfg", "namespace": "shop"}}}
	f.mu.Unlock()
	c, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := mux.Call(c, m, protocol.K8sObjectOwners, protocol.KubeObjectOwnersRequest{ProjectID: "p1", Objects: []protocol.KubeObjectID{
		{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "widgets.example.com"},
		{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "gadgets.example.com"},
		{Kind: "ConfigMap", Namespace: "shop", Name: "cfg"},
		{Group: "example.com", Kind: "Widget", Namespace: "shop", Name: "w"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []protocol.KubeObjectOwner{{KubeObjectID: protocol.KubeObjectID{Group: protocol.CRDGroup, Kind: protocol.CRDKind,
		Name: "widgets.example.com"}, Managed: true, ProjectID: "p2", ResourceID: "r9"}}
	if !slices.Equal(got.Objects, want) {
		t.Errorf("the owners are %+v, want %+v", got.Objects, want)
	}
}

// An undeploy keeps the resource's CRDs, with every object of their kinds,
// unless it deletes them, last (K8S-14).
func TestRemoveCRDs(t *testing.T) {
	f, m := crdDriver(t)
	if _, _, err := runApply(t, m, crdRequest(t, crdKinds, "cm", "crd", "widget")); err != nil {
		t.Fatal(err)
	}
	serves(f)
	remove := func(deleteCRDs bool) (string, protocol.KubeRemoveEnd) {
		t.Helper()
		c, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		req := crdRequest(t, crdKinds)
		st, err := mux.Open(c, m, protocol.K8sRemove, protocol.KubeRemoveRequest{ProjectID: "p1", ResourceID: "r1",
			Namespaces: []string{"shop"}, Kinds: req.Kinds, DeleteCRDs: deleteCRDs})
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for {
			item, err := st.Recv()
			if err != nil {
				break
			}
			out.WriteString(item.Text)
		}
		end, err := st.End()
		if err != nil {
			t.Fatal(err)
		}
		return out.String(), end
	}
	out, end := remove(false)
	if !strings.Contains(out, "CustomResourceDefinition widgets.example.com kept") || len(end.Kept) != 1 ||
		!strings.Contains(out, "Widget shop/w deleted") {
		t.Errorf("the undeploy said\n%s\nand ended with %+v", out, end)
	}
	out, end = remove(true)
	if !strings.HasSuffix(out, "CustomResourceDefinition widgets.example.com deleted\n") || len(end.Kept) != 0 {
		t.Errorf("the undeploy with the CRDs said\n%s\nand ended with %+v", out, end)
	}
}

// Without the cluster role, as a connected cluster's worker has it unless
// its admin opted in, a cluster-scoped object is refused before anything
// is applied, named in the preview, and listed by k8s.object_owners, with
// what grants it (K8S-14).
func TestClusterScopedNotPermitted(t *testing.T) {
	f, m := crdDriver(t)
	f.denied = map[string]bool{"customresourcedefinitions": true}
	_, _, err := runApply(t, m, crdRequest(t, crdKinds, "cm", "crd"))
	if code(err) != protocol.CodeClusterForbidden || !strings.Contains(err.Error(), "--cluster-scoped") ||
		!strings.Contains(err.Error(), protocol.CodeClusterScopedNotPermitted) {
		t.Errorf("a CRD that the worker may not create = %v", err)
	}
	f.mu.Lock()
	n := len(f.objects)
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("the refusal left %d objects", n)
	}
	pre, err := mux.Call(ctx(t), m, protocol.K8sDryRun, crdRequest(t, crdKinds, "cm", "crd"))
	if err != nil || len(pre.Objects) != 2 || pre.Objects[0].Action != protocol.KubeFailed ||
		!strings.Contains(pre.Objects[0].Error, "--cluster-scoped") || pre.Objects[1].Action != protocol.KubeCreated {
		t.Errorf("the preview = %+v, %v", pre, err)
	}
	got, err := mux.Call(ctx(t), m, protocol.K8sObjectOwners, protocol.KubeObjectOwnersRequest{ProjectID: "p1",
		Objects: []protocol.KubeObjectID{{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "widgets.example.com"},
			{Group: protocol.CRDGroup, Kind: protocol.CRDKind, Name: "gadgets.example.com"}, {Kind: "ConfigMap", Namespace: "shop", Name: "cfg"}}})
	if err != nil || len(got.Objects) != 0 || !slices.Equal(got.NotPermitted, crdKinds) {
		t.Errorf("the owners are %+v, %v", got, err)
	}
}
