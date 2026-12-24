package kubernetes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	metadatafake "k8s.io/client-go/metadata/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// fakeCluster is an API server for deploys: server-side apply stores each
// object, and answers with it as the API server does, a Secret with its
// data, its stringData merged in; gets and lists read the store, the
// metadata ones without a Secret's data; deletes remove from it. Its
// Deployments are rolled out at once.
type fakeCluster struct {
	mu      sync.Mutex
	objects map[string]*unstructured.Unstructured
	version int
	// reject, when set, refuses the apply of the object with its name,
	// with a message that has the Secret's value, as an admission might.
	reject string
	// conflict, when set, is the name of the object whose apply conflicts
	// with another field manager.
	conflict string
	// crdConditions, when set, are the conditions of the CRDs that it
	// applies: Established at once otherwise (K8S-14).
	crdConditions []any
	// discovery is its discovery, which a test may extend between calls.
	discovery *fakediscovery.FakeDiscovery
	// denied are the resources that the worker may not create or patch,
	// by SelfSubjectAccessReviews (K8S-14): every other is allowed.
	denied map[string]bool
}

func clusterKey(resource, ns, name string) string { return resource + "/" + ns + "/" + name }

var deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

func newFakeCluster(t *testing.T) (*fakeCluster, *Clients) {
	t.Helper()
	f := &fakeCluster{objects: map[string]*unstructured.Unstructured{}}
	typed := fake.NewSimpleClientset() //nolint:staticcheck // SA1019: as newLab's.
	disco := typed.Discovery().(*fakediscovery.FakeDiscovery)
	all := metav1.Verbs{"get", "list", "watch", "create", "update", "patch", "delete"}
	disco.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: all},
			{Name: "secrets", Namespaced: true, Kind: "Secret", Verbs: all},
			{Name: "services", Namespaced: true, Kind: "Service", Verbs: all},
			{Name: "persistentvolumeclaims", Namespaced: true, Kind: "PersistentVolumeClaim", Verbs: all},
			{Name: "nodes", Kind: "Node", Verbs: all},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Namespaced: true, Kind: "Deployment", Verbs: all},
		}},
		{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "customresourcedefinitions", Kind: "CustomResourceDefinition", Verbs: all},
		}},
		{GroupVersion: "rbac.authorization.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "clusterroles", Kind: "ClusterRole", Verbs: all},
		}},
	}
	dyn := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	dyn.PrependReactor("*", "*", f.react)
	meta := metadatafake.NewSimpleMetadataClient(metadatafake.NewTestScheme())
	meta.PrependReactor("*", "*", f.reactMeta)
	typed.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		g := a.(k8stesting.GetAction)
		f.mu.Lock()
		u, ok := f.objects[clusterKey("deployments", g.GetNamespace(), g.GetName())]
		f.mu.Unlock()
		if !ok {
			return true, nil, apierrors.NewNotFound(deploymentsGVR.GroupResource(), g.GetName())
		}
		d := &appsv1.Deployment{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, d); err != nil {
			return true, nil, err
		}
		n := replicas(d.Spec.Replicas)
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: n, UpdatedReplicas: n,
			AvailableReplicas: n, ReadyReplicas: n}
		return true, d, nil
	})
	typed.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview).DeepCopy()
		f.mu.Lock()
		r.Status.Allowed = !f.denied[r.Spec.ResourceAttributes.Resource]
		f.mu.Unlock()
		return true, r, nil
	})
	return f, &Clients{Typed: typed, Dynamic: dyn, Discovery: disco, Meta: meta, Config: &rest.Config{},
		Get: func(context.Context, string) (int, []byte, error) { return http.StatusOK, nil, nil }}
}

// react serves the dynamic client.
func (f *fakeCluster) react(a k8stesting.Action) (bool, runtime.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := a.GetResource()
	// A delete has a name too: it comes before a get.
	if act, ok := a.(k8stesting.DeleteAction); ok {
		delete(f.objects, clusterKey(res.Resource, act.GetNamespace(), act.GetName()))
		return true, nil, nil
	}
	switch act := a.(type) {
	case k8stesting.PatchAction:
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal(act.GetPatch(), &u.Object); err != nil {
			return true, nil, err
		}
		name := act.GetName()
		if name == f.conflict {
			return true, nil, apierrors.NewApplyConflict([]metav1.StatusCause{{Type: metav1.CauseTypeFieldManagerConflict,
				Message: `conflict with "kubectl-edit"`, Field: ".spec.replicas"}}, "conflict")
		}
		if name == f.reject {
			// The message has the value, as some admission webhooks echo
			// what they refuse, plain and as the object's data, in base64.
			sd, _, _ := unstructured.NestedStringMap(u.Object, "stringData")
			return true, nil, apierrors.NewBadRequest("admission webhook denied the request: weak password " + sd["pw"] +
				` in {"data":{"pw":"` + base64.StdEncoding.EncodeToString([]byte(sd["pw"])) + `"}}`)
		}
		key := clusterKey(res.Resource, act.GetNamespace(), name)
		if u.GetKind() == "Secret" {
			sd, _, _ := unstructured.NestedStringMap(u.Object, "stringData")
			data := map[string]any{}
			for k, v := range sd {
				data[k] = base64.StdEncoding.EncodeToString([]byte(v))
			}
			unstructured.RemoveNestedField(u.Object, "stringData")
			_ = unstructured.SetNestedMap(u.Object, data, "data")
		}
		old, existed := f.objects[key]
		if existed {
			oldCopy := old.DeepCopy()
			unstructured.RemoveNestedField(oldCopy.Object, "metadata", "resourceVersion")
			unstructured.RemoveNestedField(oldCopy.Object, "metadata", "generation")
			unstructured.RemoveNestedField(oldCopy.Object, "status")
			if equalJSON(oldCopy.Object, u.Object) {
				return true, old.DeepCopy(), nil
			}
		}
		f.version++
		u.SetResourceVersion(strconv.Itoa(f.version))
		u.SetGeneration(1)
		if u.GetKind() == "CustomResourceDefinition" {
			conds := f.crdConditions
			if conds == nil {
				conds = []any{map[string]any{"type": "NamesAccepted", "status": "True"},
					map[string]any{"type": "Established", "status": "True"}}
			}
			_ = unstructured.SetNestedSlice(u.Object, conds, "status", "conditions")
		}
		f.objects[key] = u
		return true, u.DeepCopy(), nil
	case k8stesting.GetAction:
		u, ok := f.objects[clusterKey(res.Resource, act.GetNamespace(), act.GetName())]
		if !ok {
			return true, nil, apierrors.NewNotFound(res.GroupResource(), act.GetName())
		}
		return true, u.DeepCopy(), nil
	}
	return false, nil, nil
}

// reactMeta serves the metadata client, which has no Secret's data.
func (f *fakeCluster) reactMeta(a k8stesting.Action) (bool, runtime.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := a.GetResource()
	partial := func(u *unstructured.Unstructured) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: u.GetAPIVersion(), Kind: u.GetKind()},
			ObjectMeta: metav1.ObjectMeta{Name: u.GetName(), Namespace: u.GetNamespace(), Labels: u.GetLabels(),
				Annotations: u.GetAnnotations(), ResourceVersion: u.GetResourceVersion()}}
	}
	switch act := a.(type) {
	case k8stesting.GetAction:
		u, ok := f.objects[clusterKey(res.Resource, act.GetNamespace(), act.GetName())]
		if !ok {
			return true, nil, apierrors.NewNotFound(res.GroupResource(), act.GetName())
		}
		return true, partial(u), nil
	case k8stesting.ListAction:
		// The fake client wants a List, which it filters by the labels.
		out := &metav1.List{}
		for k, u := range f.objects {
			if strings.HasPrefix(k, res.Resource+"/"+act.GetNamespace()+"/") {
				out.Items = append(out.Items, runtime.RawExtension{Object: partial(u)})
			}
		}
		return true, out, nil
	}
	return false, nil, nil
}

func equalJSON(a, b map[string]any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

const deploySecret = "deploy-secret-value-42"

// deployRequest is a resource's request: a ConfigMap, a Secret with the
// value, a Deployment, and a PVC, in shop.
func deployRequest(t *testing.T, objs ...string) protocol.KubeApplyRequest {
	t.Helper()
	all := map[string]map[string]any{
		"cm": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": objMeta("cfg"), "data": map[string]any{"a": "1"}},
		"secret": {"apiVersion": "v1", "kind": "Secret", "metadata": objMeta("sec"),
			"stringData": map[string]any{"pw": deploySecret}},
		"deploy": {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": objMeta("web"), "spec": map[string]any{
			"replicas": 1, "selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
			"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
				"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "busybox:1"}}}}}},
		"pvc":    {"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": objMeta("data")},
		"node":   {"apiVersion": "v1", "kind": "Node", "metadata": objMeta("n1")},
		"widget": {"apiVersion": "example.com/v1", "kind": "Widget", "metadata": objMeta("w")},
	}
	req := protocol.KubeApplyRequest{ProjectID: "p1", ResourceID: "r1", RevisionNumber: 1, Namespaces: []string{"shop"},
		Kinds: []protocol.KubeGroupKind{{Kind: "ConfigMap"}, {Kind: "Secret"}, {Kind: "PersistentVolumeClaim"},
			{Group: "apps", Kind: "Deployment"}}}
	for _, o := range objs {
		b, err := json.Marshal(all[o])
		if err != nil {
			t.Fatal(err)
		}
		req.Objects = append(req.Objects, b)
	}
	return req
}

func objMeta(name string) map[string]any {
	return map[string]any{"name": name, "namespace": "shop", "labels": map[string]any{protocol.LabelResourceID: "r1"}}
}

// deployDriver returns a connection to a driver whose clients are the
// fake cluster's.
func deployDriver(t *testing.T) (*fakeCluster, *mux.Mux) {
	t.Helper()
	f, clients := newFakeCluster(t)
	d := New(Options{ServerID: "s1",
		Credentials: func() (*rest.Config, string, error) { return &rest.Config{Host: "https://127.0.0.1:6443"}, "k1", nil },
		NewClients:  func(*rest.Config) (*Clients, error) { return clients, nil }})
	t.Cleanup(d.Close)
	if !d.Active(t.Context()) {
		t.Fatal("the driver isn't active")
	}
	return f, connect(t, d)
}

// runApply runs k8s.apply, and returns its output, its end and its error,
// all as JSON, which must hold no Secret's value.
func runApply(t *testing.T, m *mux.Mux, req protocol.KubeApplyRequest) (string, protocol.KubeApplyEnd, error) {
	t.Helper()
	c, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := mux.Open(c, m, protocol.K8sApply, req)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for {
		item, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			noValue(t, "the apply's output and error", out.String()+err.Error())
			return out.String(), protocol.KubeApplyEnd{}, err
		}
		out.WriteString(item.Text)
	}
	end, err := st.End()
	b, _ := json.Marshal(end)
	noValue(t, "the apply's output and end", out.String()+string(b))
	return out.String(), end, err
}

// noValue fails when s has the Secret's value, plain or in base64.
func noValue(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, deploySecret) || strings.Contains(s, base64.StdEncoding.EncodeToString([]byte(deploySecret))) {
		t.Errorf("%s has the Secret's value: %s", what, s)
	}
}

func TestApply(t *testing.T) {
	f, m := deployDriver(t)
	out, end, err := runApply(t, m, deployRequest(t, "deploy", "pvc", "secret", "cm"))
	if err != nil {
		t.Fatal(err)
	}
	// The order of the apply, whatever the file's.
	want := "ConfigMap shop/cfg created\nSecret shop/sec created\nPersistentVolumeClaim shop/data created\n" +
		"Deployment shop/web created\nDeployment shop/web: 1 of 1 updated, 1 available\n"
	if out != want {
		t.Errorf("the output is\n%s\nwant\n%s", out, want)
	}
	if len(end.Applied) != 4 || len(end.Pruned) != 0 || len(end.Kept) != 0 {
		t.Errorf("the end is %+v", end)
	}

	// Again, without the PVC and the ConfigMap: unchanged, pruned, kept.
	out, end, err = runApply(t, m, deployRequest(t, "secret", "deploy"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Secret shop/sec unchanged") || !strings.Contains(out, "ConfigMap shop/cfg pruned") ||
		!strings.Contains(out, "PersistentVolumeClaim shop/data kept") {
		t.Errorf("the second output is\n%s", out)
	}
	if len(end.Pruned) != 1 || end.Pruned[0].Kind != "ConfigMap" || len(end.Kept) != 1 || end.Kept[0].Kind != "PersistentVolumeClaim" {
		t.Errorf("the second end is %+v", end)
	}
	f.mu.Lock()
	_, cmLeft := f.objects[clusterKey("configmaps", "shop", "cfg")]
	_, pvcLeft := f.objects[clusterKey("persistentvolumeclaims", "shop", "data")]
	f.mu.Unlock()
	if cmLeft || !pvcLeft {
		t.Errorf("the ConfigMap is left: %v; the PVC: %v", cmLeft, pvcLeft)
	}
}

func TestApplyRefuses(t *testing.T) {
	f, m := deployDriver(t)
	// A conflict with another field manager names the field and the
	// manager, and applies nothing after it.
	f.conflict = "cfg"
	_, _, err := runApply(t, m, deployRequest(t, "cm", "deploy"))
	if code(err) != protocol.CodeConflict || !strings.Contains(err.Error(), "kubectl-edit") || !strings.Contains(err.Error(), ".spec.replicas") {
		t.Errorf("a conflict = %v", err)
	}
	f.mu.Lock()
	n := len(f.objects)
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("the conflict left %d objects", n)
	}
	f.conflict = ""
	// An admission's refusal that echoes the Secret's value is masked, in
	// base64 too (#249).
	f.reject = "sec"
	if _, _, err := runApply(t, m, deployRequest(t, "secret")); code(err) != protocol.CodeBadRequest ||
		!strings.Contains(err.Error(), `weak password [masked:sec.pw] in {"data":{"pw":"[masked:sec.pw]"}}`) {
		t.Errorf("a refused Secret = %v", err)
	}
	pre, err := mux.Call(ctx(t), m, protocol.K8sDryRun, deployRequest(t, "secret"))
	b, _ := json.Marshal(pre)
	noValue(t, "a refused Secret's preview", string(b))
	if err != nil || len(pre.Objects) != 1 || pre.Objects[0].Action != protocol.KubeFailed {
		t.Errorf("a refused Secret's preview = %s, %v", b, err)
	}
	f.reject = ""
	// A cluster-scoped kind, and one that the cluster doesn't serve, fail
	// before anything is applied.
	for _, o := range []string{"node", "widget"} {
		_, _, err = runApply(t, m, deployRequest(t, "cm", o))
		if code(err) != protocol.CodeBadRequest {
			t.Errorf("a %s = %v", o, err)
		}
	}
	// An object of another resource, or namespace.
	req := deployRequest(t, "cm")
	req.ResourceID = "r2"
	if _, _, err := runApply(t, m, req); code(err) != protocol.CodeBadRequest {
		t.Errorf("another resource's object = %v", err)
	}
	req = deployRequest(t, "cm")
	req.Namespaces = []string{"other"}
	if _, _, err := runApply(t, m, req); code(err) != protocol.CodeBadRequest {
		t.Errorf("an object outside the project's namespaces = %v", err)
	}
}

// TestDryRun checks the preview's actions, and that a Secret's values are
// in no answer: its change is its keys'.
func TestDryRun(t *testing.T) {
	_, m := deployDriver(t)
	pre, err := mux.Call(ctx(t), m, protocol.K8sDryRun, deployRequest(t, "cm", "secret", "node", "widget"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pre)
	noValue(t, "the first preview", string(b))
	actions := map[string]string{}
	for _, o := range pre.Objects {
		actions[o.Kind] = o.Action
	}
	if actions["ConfigMap"] != protocol.KubeCreated || actions["Secret"] != protocol.KubeCreated ||
		actions["Node"] != protocol.KubeFailed || actions["Widget"] != protocol.KubeFailed {
		t.Errorf("the first preview is %s", b)
	}
	if _, _, err := runApply(t, m, deployRequest(t, "cm", "secret", "pvc")); err != nil {
		t.Fatal(err)
	}
	// The ConfigMap's data and the Secret's key's hash change; the PVC
	// would be kept.
	req := deployRequest(t, "cm", "secret")
	var cm, sec map[string]any
	_ = json.Unmarshal(req.Objects[0], &cm)
	cm["data"] = map[string]any{"a": "2"}
	_ = json.Unmarshal(req.Objects[1], &sec)
	sec["metadata"].(map[string]any)["annotations"] = map[string]any{protocol.AnnotationSecretKeys: `{"pw":"new"}`}
	req.Objects[0], _ = json.Marshal(cm)
	req.Objects[1], _ = json.Marshal(sec)
	pre, err = mux.Call(ctx(t), m, protocol.K8sDryRun, req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(pre)
	noValue(t, "the second preview", string(b))
	if len(pre.Objects) != 2 || pre.Objects[0].Action != protocol.KubeChanged || len(pre.Objects[0].Changes) != 1 ||
		pre.Objects[0].Changes[0].Path != "data.a" || pre.Objects[1].Action != protocol.KubeChanged ||
		len(pre.Objects[1].Keys) != 1 || pre.Objects[1].Keys[0] != "pw" || len(pre.Kept) != 1 {
		t.Errorf("the second preview is %s", b)
	}
}

func TestRemove(t *testing.T) {
	f, m := deployDriver(t)
	if _, _, err := runApply(t, m, deployRequest(t, "cm", "secret", "pvc")); err != nil {
		t.Fatal(err)
	}
	remove := func(deleteVolumes bool) protocol.KubeRemoveEnd {
		t.Helper()
		c, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		st, err := mux.Open(c, m, protocol.K8sRemove, protocol.KubeRemoveRequest{ProjectID: "p1", ResourceID: "r1",
			Namespaces: []string{"shop"}, Kinds: deployRequest(t).Kinds, DeleteVolumes: deleteVolumes})
		if err != nil {
			t.Fatal(err)
		}
		for {
			_, err := st.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		end, err := st.End()
		if err != nil {
			t.Fatal(err)
		}
		return end
	}
	if end := remove(false); len(end.Removed) != 2 || len(end.Kept) != 1 {
		t.Errorf("a removal that keeps the volumes = %+v", end)
	}
	if end := remove(true); len(end.Removed) != 1 || end.Removed[0].Kind != "PersistentVolumeClaim" {
		t.Errorf("a removal of the volumes = %+v", end)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.objects) != 0 {
		t.Errorf("objects are left: %v", f.objects)
	}
}

// TestProgress checks that a rollout's progress says its old pods, which
// the available count includes, so that a broken new pod beside a running
// old one doesn't read as done.
func TestProgress(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{progressOf(1, 1, 1, "available", 1), "1 of 1 updated, 1 available, 1 old still running"},
		{progressOf(2, 2, 2, "available", 0), "2 of 2 updated, 2 available"},
		{progressOf(0, 3, 0, "ready", 0), "0 of 3 updated, 0 ready"},
	} {
		if c.got != c.want {
			t.Errorf("progress = %q, want %q", c.got, c.want)
		}
	}
}

// TestCurrentPods checks that a rollout judges only its current template's
// pods, by the ReplicaSet of the Deployment's revision: an older template's
// crashing pod, which the rollout replaces, doesn't fail it, and a current
// one that failed before the deploy started does.
func TestCurrentPods(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "d1",
		Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "d1", Controller: new(true)}}
	rs := func(hash, rev string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-" + hash, Namespace: "shop", OwnerReferences: owner,
			Labels:      map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: hash},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": rev}}}
	}
	pod := func(name, hash, reason string, restarts int32) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			Labels:            map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: hash}}}
		st := corev1.ContainerStatus{Name: "web", RestartCount: restarts}
		if reason != "" {
			st.State.Waiting = &corev1.ContainerStateWaiting{Reason: reason, Message: "it fails"}
		} else {
			st.State.Running = &corev1.ContainerStateRunning{}
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{st}
		return p
	}
	check := func(objs ...runtime.Object) error {
		t.Helper()
		typed := fake.NewSimpleClientset(append([]runtime.Object{d, rs("old", "1"), rs("new", "2")}, objs...)...) //nolint:staticcheck // SA1019: as newLab's.
		c := &Clients{Typed: typed}
		w := &workload{id: protocol.KubeObjectID{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"},
			reasons: map[string]int{}, scheduled: map[string]time.Time{}}
		_, _, sel, err := status(t.Context(), c, w.id)
		if err != nil {
			t.Fatal(err)
		}
		w.selector = sel
		return New(Options{}).checkPods(t.Context(), c, w)
	}
	if err := check(pod("web-old-1", "old", "CrashLoopBackOff", 9), pod("web-new-1", "new", "", 0)); err != nil {
		t.Errorf("an older template's crashing pod fails the rollout: %v", err)
	}
	err := check(pod("web-old-1", "old", "", 0), pod("web-new-1", "new", "ImagePullBackOff", 0))
	if code(err) != protocol.CodeRolloutFailed || !strings.Contains(err.Error(), "web-new-1") {
		t.Errorf("a current pod that failed before the deploy = %v", err)
	}

	// Right after an apply, the controller hasn't observed the new spec:
	// the revision annotation still names the broken revision's
	// ReplicaSet, whose pod doesn't fail the new rollout (#165).
	d.Generation, d.Status.ObservedGeneration = 3, 2
	if err := check(pod("web-old-1", "old", "", 0), pod("web-new-1", "new", "ImagePullBackOff", 0)); err != nil {
		t.Errorf("before the controller observed the spec, the rollout = %v", err)
	}
}
