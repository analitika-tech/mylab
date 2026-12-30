package kubernetes

import (
	"context"
	"errors"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
	"github.com/analitika-tech/mylab/protocol/mux/muxtest"
)

// The supported versions are client-go's minor and the two before it.
func TestSupported(t *testing.T) {
	for v, want := range map[string]bool{
		"v1.37.3+k3s1": true, "v1.36.0": true, "v1.35.9+rke2r1": true, "v1.34.5": false, "v1.38.0": false,
		"v2.37.0": false, "nonsense": false, "": false,
	} {
		if got := Supported(v); got != want {
			t.Errorf("Supported(%q) = %v, want %v", v, got, want)
		}
	}
}

// ClientMinor is the minor of the client-go that go.mod pins.
func TestClientMinorIsGoMods(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("no build information")
	}
	for _, m := range info.Deps {
		if m.Path == "k8s.io/client-go" {
			if want := "v0." + strconv.Itoa(ClientMinor) + "."; !strings.HasPrefix(m.Version, want) {
				t.Errorf("go.mod pins client-go %s, and ClientMinor is %d: change both, DESIGN §11 and the docs together",
					m.Version, ClientMinor)
			}
			return
		}
	}
	t.Error("the test's build has no k8s.io/client-go")
}

// lab is a fake cluster: its typed, dynamic, discovery and metrics clients,
// and its API server's health paths, with the lists that the clients made.
type lab struct {
	typed   *fake.Clientset
	dynamic *dynamicfake.FakeDynamicClient
	metrics *metricsfake.Clientset
	clients *Clients

	mu      sync.Mutex
	status  map[string]int
	lists   map[string]int
	dynList map[string]int
}

func (l *lab) count(m map[string]int, resource string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m[resource]++
}

func (l *lab) listed(m map[string]int, resource string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return m[resource]
}

func controller(kind, name, uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{Kind: kind, Name: name, UID: types.UID(uid), Controller: new(true)}}
}

func runningPod(name, uid string, owners []metav1.OwnerReference, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "web", UID: types.UID(uid), OwnerReferences: owners,
			Labels: labels, CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC))},
		Spec: corev1.PodSpec{NodeName: "vm-5", Containers: []corev1.Container{{Name: "app", Image: "nginx:1.29"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.42.0.7", PodIPs: []corev1.PodIP{{IP: "10.42.0.7"}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, RestartCount: 1,
				ImageID: "docker.io/library/nginx@sha256:" + strings.Repeat("a", 64),
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "OOMKilled", ExitCode: 137}}}}},
	}
}

// objects are the fake cluster's: two nodes; in web, a Deployment with its
// ReplicaSet and two pods, a StatefulSet, a CronJob's Job and its pod, a
// pod of its own, a Service, its EndpointSlice, an Ingress, and an event.
func objects() []runtime.Object {
	ready := []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	return []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "web"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "vm-5", Labels: map[string]string{ServerLabel: "s1",
			roleLabel + "control-plane": "true", roleLabel + "etcd": "true"}},
			Spec: corev1.NodeSpec{PodCIDR: "10.42.0.0/24", PodCIDRs: []string{"10.42.0.0/24", "fd42::/64"}},
			Status: corev1.NodeStatus{Conditions: append(ready, corev1.NodeCondition{Type: "EtcdIsVoter", Status: corev1.ConditionTrue,
				Message: "Node is a voting etcd member"}), NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.37.3+k3s1"},
				Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "vm-5"},
					{Type: corev1.NodeInternalIP, Address: "10.213.0.15"}, {Type: corev1.NodeInternalIP, Address: "fd00::15"},
					{Type: corev1.NodeExternalIP, Address: "203.0.113.15"}}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "vm-6", Labels: map[string]string{ServerLabel: "s2"}},
			Spec:   corev1.NodeSpec{Taints: []corev1.Taint{{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule}}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "web", UID: "d1",
			Labels: map[string]string{ManagedByLabel: "mylab", ResourceLabel: "r1"}},
			Spec: appsv1.DeploymentSpec{Replicas: new(int32(2)), Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "nginx:1.29"}}}}},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 2}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "api-7d9", Namespace: "web", UID: "rs1",
			OwnerReferences: controller("Deployment", "api", "d1")}},
		runningPod("api-7d9-a", "p1", controller("ReplicaSet", "api-7d9", "rs1"), map[string]string{"app": "api"}),
		runningPod("api-7d9-b", "p2", controller("ReplicaSet", "api-7d9", "rs1"), map[string]string{"app": "api"}),
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "web", UID: "ss1"}},
		runningPod("db-0", "p3", controller("StatefulSet", "db", "ss1"), nil),
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "web", UID: "cj1"},
			Spec: batchv1.CronJobSpec{Schedule: "0 3 * * *"}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "backup-1", Namespace: "web", UID: "j1",
			OwnerReferences: controller("CronJob", "backup", "cj1")}, Status: batchv1.JobStatus{Succeeded: 1}},
		runningPod("backup-1-x", "p4", controller("Job", "backup-1", "j1"), nil),
		runningPod("debug", "p5", nil, nil),
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "web"}, Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP, ClusterIP: "10.43.0.10", Selector: map[string]string{"app": "api"},
			Ports: []corev1.ServicePort{{Name: "http", Protocol: corev1.ProtocolTCP, Port: 80}}}},
		&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "api-x", Namespace: "web",
			Labels: map[string]string{discoveryv1.LabelServiceName: "api"}},
			Endpoints: []discoveryv1.Endpoint{{Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
				{Conditions: discoveryv1.EndpointConditions{Ready: new(false)}}}},
		&networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "web"}, Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"api.example.com", "www.example.com"}, SecretName: "api-tls"},
				{Hosts: []string{"api.example.com", ""}}},
			Rules: []networkingv1.IngressRule{{Host: "api.example.com", IngressRuleValue: networkingv1.IngressRuleValue{
				HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/",
					Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "api",
						Port: networkingv1.ServiceBackendPort{Number: 80}}}}}}}}}}},
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "api-7d9-a.1", Namespace: "web"}, Type: "Normal", Reason: "Pulled",
			Message: "Container image already present", Count: 2,
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "web", Name: "api-7d9-a", UID: "p1"},
			LastTimestamp:  metav1.NewTime(time.Date(2026, 12, 13, 10, 1, 0, 0, time.UTC))},
	}
}

var (
	configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	secrets    = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	widgets    = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	gadgets    = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "gadgets"}
)

func newLab(t *testing.T, objs ...runtime.Object) *lab {
	t.Helper()
	// NewClientset's tracker adds managedFields, and hands the watchers its
	// own objects, which the informers' transform clears in place: a race
	// that only the fake has, since a real watch decodes each object anew.
	// NewSimpleClientset's tracker keeps no managedFields.
	l := &lab{typed: fake.NewSimpleClientset(objs...), metrics: metricsfake.NewSimpleClientset(), //nolint:staticcheck // SA1019: as above.
		status: map[string]int{"/readyz": http.StatusOK, "/readyz/etcd": http.StatusOK},
		lists:  map[string]int{}, dynList: map[string]int{}}
	l.typed.PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		l.count(l.lists, a.GetResource().Resource)
		return false, nil, nil
	})
	disco := l.typed.Discovery().(*fakediscovery.FakeDiscovery)
	disco.FakedServerVersion = &version.Info{GitVersion: "v1.37.3+k3s1"}
	verbs := metav1.Verbs{"get", "list", "watch"}
	disco.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Namespaced: true, Kind: "Pod", Verbs: verbs},
			{Name: "pods/log", Namespaced: true, Kind: "Pod", Verbs: metav1.Verbs{"get"}},
			{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: verbs},
			{Name: "secrets", Namespaced: true, Kind: "Secret", Verbs: verbs},
			{Name: "services", Namespaced: true, Kind: "Service", Verbs: verbs},
			{Name: "bindings", Namespaced: true, Kind: "Binding", Verbs: metav1.Verbs{"create"}},
			{Name: "namespaces", Kind: "Namespace", Verbs: verbs},
		}},
		{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{
			{Name: "widgets", Namespaced: true, Kind: "Widget", Verbs: verbs},
			{Name: "gadgets", Namespaced: true, Kind: "Gadget", Verbs: verbs},
		}},
	}
	widget := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "w1", "namespace": "web", "labels": map[string]any{ResourceLabel: "r2"}}}}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "web",
		ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}}, Data: map[string]string{"mode": "fast"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "token", Namespace: "web"}, Data: map[string][]byte{"t": []byte("s3cret")}}
	l.dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, map[schema.GroupVersionResource]string{
		configMaps: "ConfigMapList", secrets: "SecretList", widgets: "WidgetList", gadgets: "GadgetList",
	}, cm, secret, widget)
	l.dynamic.PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		l.count(l.dynList, a.GetResource().Resource)
		if a.GetResource().Resource == "gadgets" {
			return true, nil, apierrors.NewForbidden(gadgets.GroupResource(), "", errors.New("no"))
		}
		return false, nil, nil
	})
	l.clients = &Clients{Typed: l.typed, Dynamic: l.dynamic, Discovery: disco, Metrics: l.metrics,
		Get: func(_ context.Context, path string) (int, []byte, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if s, ok := l.status[path]; ok {
				return s, nil, nil
			}
			return http.StatusNotFound, nil, nil
		}}
	return l
}

// withCredentials returns a driver whose credentials are cfg's, of the
// lab's clients; cfg nil has none.
func (l *lab) driver(t *testing.T, creds *func() (*rest.Config, string, error)) *Driver {
	t.Helper()
	d := New(Options{ServerID: "s1", Credentials: func() (*rest.Config, string, error) { return (*creds)() },
		NewClients: func(*rest.Config) (*Clients, error) { return l.clients, nil }})
	t.Cleanup(d.Close)
	return d
}

func withCreds() func() (*rest.Config, string, error) {
	return func() (*rest.Config, string, error) { return &rest.Config{Host: "https://127.0.0.1:6443"}, "k1", nil }
}

// synced waits until the driver's caches have synced.
func synced(t *testing.T, d *Driver) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		c := d.cache
		d.mu.Unlock()
		if c.ready() == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the caches didn't sync")
}

// connect returns the master's end of a connection to a worker that serves
// the driver's commands.
func connect(t *testing.T, d *Driver) *mux.Mux {
	t.Helper()
	a, b := muxtest.Pipe()
	worker, master := mux.New(a, mux.Options{}), mux.New(b, mux.Options{})
	driver.Register(worker, d.Commands())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = worker.Run(ctx) }()
	go func() { _ = master.Run(ctx) }()
	t.Cleanup(cancel)
	return master
}

// ctx is a context with the deadline that the mux's calls need.
func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

func code(err error) string {
	if pe, ok := errors.AsType[*protocol.Error](err); ok {
		return pe.Code
	}
	return ""
}

// The driver is active while it has credentials whose API server answers
// /readyz, and its facts say so: absent without credentials, unreachable
// when /readyz fails, and once ready, the version and the worker's node.
// The caches run only while it's active.
func TestActiveAndFacts(t *testing.T) {
	l := newLab(t, objects()...)
	none := func() (*rest.Config, string, error) { return nil, "", nil }
	creds := none
	d := l.driver(t, &creds)
	ctx := ctx(t)

	var f protocol.Facts
	if d.Active(ctx) {
		t.Error("the driver is active without credentials")
	}
	d.Facts(ctx, &f)
	if f.Kubernetes != (protocol.KubernetesFacts{State: protocol.KubernetesAbsent}) {
		t.Errorf("the facts without credentials are %+v", f.Kubernetes)
	}

	creds = withCreds()
	l.mu.Lock()
	l.status["/readyz"] = http.StatusServiceUnavailable
	l.mu.Unlock()
	if d.Active(ctx) {
		t.Error("the driver is active while /readyz fails")
	}
	d.Facts(ctx, &f)
	if f.Kubernetes.State != protocol.KubernetesUnreachable || d.cache != nil {
		t.Errorf("the facts while /readyz fails are %+v, caches %v", f.Kubernetes, d.cache != nil)
	}

	l.mu.Lock()
	l.status["/readyz"] = http.StatusOK
	l.mu.Unlock()
	if !d.Active(ctx) {
		t.Fatal("the driver isn't active with /readyz answering")
	}
	synced(t, d)
	d.Facts(ctx, &f)
	if k := f.Kubernetes; k.State != protocol.KubernetesReady || k.ServerVersion != "v1.37.3+k3s1" ||
		!k.VersionSupported || k.NodeName != "vm-5" || !k.ControlPlane || k.InCluster {
		t.Errorf("the facts once ready are %+v", k)
	}

	// The pod's ServiceAccount's credentials, inside a connected cluster
	// (K8S-11).
	creds = func() (*rest.Config, string, error) {
		return &rest.Config{Host: "https://10.43.0.1:443"}, inClusterKey + "https://10.43.0.1:443", nil
	}
	d.Active(ctx)
	synced(t, d)
	d.Facts(ctx, &f)
	if k := f.Kubernetes; k.State != protocol.KubernetesReady || !k.InCluster {
		t.Errorf("the facts inside the cluster are %+v", k)
	}

	creds = none
	if d.Active(ctx) || d.cache != nil {
		t.Errorf("the driver is active, or its caches run, once its credentials are gone")
	}
}

// A ready driver asks /readyz again when it fails, and stays ready, with
// its caches, when it answers then: k3s's etcd check that a busy host
// misses once isn't an outage (nightly run 129). Twice in a row, it's
// unreachable. A driver that isn't ready doesn't ask twice.
func TestReadyThroughOneFailedReadyz(t *testing.T) {
	l := newLab(t, objects()...)
	var mu sync.Mutex
	var fails, asked int
	clients := *l.clients
	clients.Get = func(ctx context.Context, path string) (int, []byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if path != "/readyz" {
			return l.clients.Get(ctx, path)
		}
		asked++
		if fails > 0 {
			fails--
			return http.StatusInternalServerError, []byte("[-]etcd failed: reason withheld"), nil
		}
		return http.StatusOK, nil, nil
	}
	creds := withCreds()
	d := New(Options{ServerID: "s1", Credentials: func() (*rest.Config, string, error) { return creds() },
		NewClients: func(*rest.Config) (*Clients, error) { return &clients, nil }, ReadyRetry: time.Millisecond})
	t.Cleanup(d.Close)
	failing := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		fails, asked = n, 0
	}
	askedTimes := func() int {
		mu.Lock()
		defer mu.Unlock()
		return asked
	}
	ctx := ctx(t)

	// Not ready yet: one ask, and unreachable.
	failing(1)
	if d.Active(ctx) || askedTimes() != 1 {
		t.Fatalf("a driver that wasn't ready, /readyz failing once: active, asked %d times", askedTimes())
	}
	failing(0)
	if !d.Active(ctx) {
		t.Fatal("the driver isn't active with /readyz answering")
	}
	synced(t, d)
	d.mu.Lock()
	c := d.cache
	d.mu.Unlock()

	failing(1)
	if !d.Active(ctx) || askedTimes() != 2 {
		t.Errorf("a ready driver, /readyz failing once: inactive, or asked %d times, want 2", askedTimes())
	}
	var f protocol.Facts
	d.Facts(ctx, &f)
	d.mu.Lock()
	same := d.cache == c
	d.mu.Unlock()
	if f.Kubernetes.State != protocol.KubernetesReady || !same {
		t.Errorf("after one failed /readyz: %s, the same caches %v", f.Kubernetes.State, same)
	}

	failing(2)
	if d.Active(ctx) || askedTimes() != 2 {
		t.Errorf("a ready driver, /readyz failing twice: active, or asked %d times, want 2", askedTimes())
	}
	d.mu.Lock()
	stopped := d.cache == nil
	d.mu.Unlock()
	if !stopped {
		t.Error("the caches run while the API server is unreachable")
	}
}

// The reads answer from the caches: each kind is listed once, by its
// informer, however many reads there are; the other objects of a
// namespace are listed again only once othersFor has passed.
func TestReadsFromCaches(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	if !d.Active(t.Context()) {
		t.Fatal("the driver isn't active")
	}
	synced(t, d)
	m := connect(t, d)
	for range 5 {
		if _, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"}); err != nil {
			t.Fatal(err)
		}
		if _, err := mux.Call(ctx(t), m, protocol.K8sListNodes, protocol.Empty{}); err != nil {
			t.Fatal(err)
		}
		if _, err := mux.Call(ctx(t), m, protocol.K8sGetPod, protocol.KubePodRequest{Namespace: "web", Name: "db-0"}); err != nil {
			t.Fatal(err)
		}
		if _, err := mux.Call(ctx(t), m, protocol.K8sClusterHealth, protocol.Empty{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, res := range []string{"pods", "nodes", "namespaces", "deployments", "replicasets", "services", "events",
		"endpointslices", "ingresses", "jobs", "cronjobs"} {
		if n := l.listed(l.lists, res); n != 1 {
			t.Errorf("%s were listed %d times, want once, by their informer", res, n)
		}
	}
	if n := l.listed(l.dynList, "configmaps"); n != 1 {
		t.Errorf("the configmaps were listed %d times in 30 s, want once", n)
	}
	d.mu.Lock()
	d.others.now = func() time.Time { return time.Now().Add(othersFor + time.Second) }
	d.mu.Unlock()
	if _, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"}); err != nil {
		t.Fatal(err)
	}
	if n := l.listed(l.dynList, "configmaps"); n != 2 {
		t.Errorf("the configmaps were listed %d times once othersFor passed, want twice", n)
	}
	if n := l.listed(l.dynList, "secrets"); n != 0 {
		t.Errorf("the Secrets were listed %d times", n)
	}
}

// Until the caches have synced, the reads answer cluster_unavailable.
func TestReadsBeforeSync(t *testing.T) {
	l := newLab(t, objects()...)
	release := make(chan struct{})
	l.typed.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		<-release
		return false, nil, nil
	})
	creds := withCreds()
	d := l.driver(t, &creds)
	if !d.Active(t.Context()) {
		t.Fatal("the driver isn't active")
	}
	m := connect(t, d)
	_, err := mux.Call(ctx(t), m, protocol.K8sListNamespaces, protocol.Empty{})
	if code(err) != protocol.CodeClusterUnavailable || !strings.Contains(err.Error(), "still loading the cluster") {
		t.Errorf("a read before the caches synced = %v", err)
	}
	close(release)
	synced(t, d)
	if l, err := mux.Call(ctx(t), m, protocol.K8sListNamespaces, protocol.Empty{}); err != nil || len(l.Items) != 1 {
		t.Errorf("the read once synced = %+v, %v", l, err)
	}
}

// A namespace's tree: the Deployment with its ReplicaSet's pods, the
// StatefulSet, the CronJob with its Job and pod, the pod of its own, the
// Service with its pods, the Ingress, with the hosts that its TLS serves,
// each once (UI-53), and the other objects but the Secret, with the kind
// that the worker may not list unlisted.
func TestNamespaceTree(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range tree.Workloads {
		line := w.Kind + " " + w.Name + ":"
		for _, p := range w.Pods {
			line += " " + p.Name
		}
		for _, j := range w.Jobs {
			line += " [" + j.Kind + " " + j.Name + ":"
			for _, p := range j.Pods {
				line += " " + p.Name
			}
			line += "]"
		}
		got = append(got, line)
	}
	want := []string{"Deployment api: api-7d9-a api-7d9-b", "StatefulSet db: db-0", "CronJob backup: [Job backup-1: backup-1-x]"}
	if !slices.Equal(got, want) {
		t.Errorf("the workloads are %q, want %q", got, want)
	}
	if dep := tree.Workloads[0]; dep.Ready != 2 || dep.Desired != 2 || dep.ManagedBy != "mylab" || dep.ResourceID != "r1" ||
		dep.Pods[0].Restarts != 1 || dep.Pods[0].Ready != 1 || dep.Pods[0].Node != "vm-5" {
		t.Errorf("the Deployment is %+v", dep)
	}
	if len(tree.Standalone) != 1 || tree.Standalone[0].Name != "debug" {
		t.Errorf("the pods without a workload are %+v", tree.Standalone)
	}
	if len(tree.Services) != 1 || !slices.Equal(tree.Services[0].Pods, []string{"api-7d9-a", "api-7d9-b"}) ||
		tree.Services[0].ReadyEndpoints != 1 {
		t.Errorf("the Services are %+v", tree.Services)
	}
	if len(tree.Ingresses) != 1 || tree.Ingresses[0].Paths[0] != (protocol.KubeIngressPath{Host: "api.example.com", Path: "/",
		Service: "api", Port: "80"}) || !slices.Equal(tree.Ingresses[0].TLSHosts, []string{"api.example.com", "www.example.com"}) {
		t.Errorf("the Ingresses are %+v", tree.Ingresses)
	}
	var objs []string
	for _, o := range tree.Objects {
		objs = append(objs, o.Kind+" "+o.Name+" "+o.ResourceID)
	}
	if want := []string{"ConfigMap settings ", "Widget w1 r2"}; !slices.Equal(objs, want) {
		t.Errorf("the other objects are %q, want %q", objs, want)
	}
	if !slices.Equal(tree.Unlisted, []string{"gadgets.example.com: forbidden"}) || tree.Truncated {
		t.Errorf("unlisted %q, truncated %v", tree.Unlisted, tree.Truncated)
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "nope"}); code(err) != protocol.CodeNotFound {
		t.Errorf("the tree of a missing namespace = %v", err)
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "Bad_NS"}); code(err) != protocol.CodeBadRequest {
		t.Errorf("the tree of a bad name = %v", err)
	}
}

// The tree fits an answer: over the limit, it's truncated.
func TestNamespaceTreeFits(t *testing.T) {
	d := New(Options{MaxMessageBytes: 8 << 10})
	tree := protocol.KubeNamespaceTree{Workloads: []protocol.KubeWorkload{{Kind: "Deployment"}}}
	for i := range 500 {
		tree.Objects = append(tree.Objects, protocol.KubeObjectRef{Kind: "ConfigMap", KubeMeta: protocol.KubeMeta{Name: "cm-" + strconv.Itoa(i)}})
		tree.Workloads[0].Pods = append(tree.Workloads[0].Pods, protocol.KubePod{KubeMeta: protocol.KubeMeta{Name: "p-" + strconv.Itoa(i)}})
	}
	d.fitTree(&tree)
	if !tree.Truncated || len(tree.Objects) != 0 || len(tree.Workloads[0].Pods) == 0 || len(tree.Workloads[0].Pods) == 500 {
		t.Errorf("the fitted tree is truncated %v, with %d objects and %d pods", tree.Truncated, len(tree.Objects),
			len(tree.Workloads[0].Pods))
	}
}

// A pod: its containers with their images' digests and last terminations,
// its owners up to the Deployment, and the events about it.
func TestGetPod(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	p, err := mux.Call(ctx(t), m, protocol.K8sGetPod, protocol.KubePodRequest{Namespace: "web", Name: "api-7d9-a"})
	if err != nil {
		t.Fatal(err)
	}
	c := p.Containers[0]
	if c.Image != "nginx:1.29" || !strings.HasPrefix(c.ImageID, "docker.io/library/nginx@sha256:") || c.State != "running" ||
		c.LastTermination == nil || c.LastTermination.Reason != "OOMKilled" || c.LastTermination.ExitCode != 137 {
		t.Errorf("the container is %+v", c)
	}
	if want := []protocol.KubeOwner{{Kind: "ReplicaSet", Name: "api-7d9"}, {Kind: "Deployment", Name: "api"}}; !slices.Equal(p.Owners, want) {
		t.Errorf("the owners are %+v, want %+v", p.Owners, want)
	}
	if len(p.Events) != 1 || p.Events[0].Reason != "Pulled" || p.Events[0].Count != 2 {
		t.Errorf("the events are %+v", p.Events)
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sGetPod, protocol.KubePodRequest{Namespace: "web", Name: "gone"}); code(err) != protocol.CodeNotFound ||
		!strings.Contains(err.Error(), "pod web/gone") {
		t.Errorf("a missing pod = %v", err)
	}
}

// The nodes, with their roles and taints; metrics-server's absence says
// why.
func TestListNodesAndHealth(t *testing.T) {
	// The cluster's classes, the default ones by their annotations
	// (K8S-11).
	l := newLab(t, append(objects(),
		&networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "traefik",
			Annotations: map[string]string{"ingressclass.kubernetes.io/is-default-class": "true"}}},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs"}},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local-path",
			Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}}})...)
	l.metrics.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
	})
	l.mu.Lock()
	delete(l.status, "/readyz/etcd")
	l.mu.Unlock()
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	nodes, err := mux.Call(ctx(t), m, protocol.K8sListNodes, protocol.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes.Items) != 2 || !slices.Equal(nodes.Items[0].Roles, []string{"control-plane", "etcd"}) ||
		nodes.Items[0].InternalIP != "10.213.0.15" || nodes.Items[1].Taints[0].Key != "dedicated" ||
		nodes.Items[0].Metrics != nil || !strings.Contains(nodes.MetricsError, "metrics-server doesn't answer") {
		t.Errorf("the nodes are %+v", nodes)
	}
	// Every address, in the status's order, and the pods' ranges (#224);
	// a node without either has empty lists, not null.
	wantAddrs := []protocol.KubeNodeAddress{{Type: "Hostname", Address: "vm-5"}, {Type: "InternalIP", Address: "10.213.0.15"},
		{Type: "InternalIP", Address: "fd00::15"}, {Type: "ExternalIP", Address: "203.0.113.15"}}
	if !slices.Equal(nodes.Items[0].Addresses, wantAddrs) || !slices.Equal(nodes.Items[0].PodCIDRs, []string{"10.42.0.0/24", "fd42::/64"}) ||
		nodes.Items[1].Addresses == nil || len(nodes.Items[1].Addresses) != 0 || nodes.Items[1].PodCIDRs == nil {
		t.Errorf("the nodes' addresses and pod ranges are %+v and %v, %+v and %v", nodes.Items[0].Addresses, nodes.Items[0].PodCIDRs,
			nodes.Items[1].Addresses, nodes.Items[1].PodCIDRs)
	}
	h, err := mux.Call(ctx(t), m, protocol.K8sClusterHealth, protocol.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if !h.Ready.OK || h.Etcd != nil || h.Nodes.Total != 2 || h.Nodes.Ready != 1 || h.Nodes.NotReady != 1 ||
		len(h.ControlPlane) != 1 || h.ControlPlane[0].Etcd == nil || !h.ControlPlane[0].Etcd.OK || !h.VersionSupported {
		t.Errorf("the health is %+v", h)
	}
	if !slices.Equal(h.IngressClasses, []protocol.KubeClass{{Name: "traefik", Default: true}}) ||
		!slices.Equal(h.StorageClasses, []protocol.KubeClass{{Name: "local-path", Default: true}, {Name: "nfs"}}) {
		t.Errorf("the classes are %+v and %+v", h.IngressClasses, h.StorageClasses)
	}

	// A check that the workers' role doesn't allow, a 403's or a 401's,
	// says so, and what to do, never the API server's JSON (K8S-12).
	for _, code := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		l.mu.Lock()
		l.status["/readyz/etcd"] = code
		l.mu.Unlock()
		h, err = mux.Call(ctx(t), m, protocol.K8sClusterHealth, protocol.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		if h.Etcd == nil || h.Etcd.OK || h.Etcd.Message != "forbidden: the workers' role doesn't allow /readyz/etcd: "+
			"run k3s-cluster again, or labctl cluster connect again, which give it the rule" {
			t.Errorf("with a %d, etcd's check is %+v", code, h.Etcd)
		}
	}
}

// An object as YAML, without its managedFields; never a Secret.
func TestGetObject(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	obj, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Version: "v1", Kind: "ConfigMap",
		Namespace: "web", Name: "settings"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(obj.YAML, "mode: fast") || strings.Contains(obj.YAML, "managedFields") {
		t.Errorf("the ConfigMap's YAML is %s", obj.YAML)
	}
	for _, kind := range []string{"Secret", "secret"} {
		_, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Version: "v1", Kind: kind,
			Namespace: "web", Name: "token"})
		if code(err) != protocol.CodeBadRequest || !strings.Contains(err.Error(), "never reads a Secret") {
			t.Errorf("get_object of a %s = %v", kind, err)
		}
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Group: "nope.io", Version: "v1",
		Kind: "Thing", Namespace: "web", Name: "x"}); code(err) != protocol.CodeNotFound {
		t.Errorf("an unknown kind = %v", err)
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Version: "v1", Kind: "ConfigMap",
		Namespace: "web", Name: "gone"}); code(err) != protocol.CodeNotFound || !strings.Contains(err.Error(), "configmap web/gone") {
		t.Errorf("a missing object = %v", err)
	}
}

// Kubernetes' errors map to the protocol's codes, masked.
func TestAPIError(t *testing.T) {
	mask := maskOf(&rest.Config{BearerToken: "eyJhbGciOiJSUzI1NiIsImtpZCI6InRlc3QifQ.secret-token-value"}) //nolint:gosec // G101: a test's fake token.
	gr := schema.GroupResource{Resource: "pods"}
	for _, tt := range []struct {
		err  error
		code string
		want string
	}{
		{apierrors.NewForbidden(gr, "x", errors.New(`User "system:serviceaccount:mylab-system:mylab-worker" cannot list resource "pods"`)),
			protocol.CodeClusterForbidden, "Re-run k3s-cluster, or labctl cluster connect in a connected cluster"},
		{apierrors.NewUnauthorized("bad token"), protocol.CodeClusterForbidden, "rotate_worker_credentials"},
		{apierrors.NewNotFound(gr, "x"), protocol.CodeNotFound, "the cluster has no pod web/x"},
		{apierrors.NewBadRequest("container y is not valid"), protocol.CodeBadRequest, "container y"},
		{errors.New("dial tcp 127.0.0.1:6443: connect: connection refused, token eyJhbGciOiJSUzI1NiIsImtpZCI6InRlc3QifQ.secret-token-value"),
			protocol.CodeClusterUnavailable, "[masked:kubernetes_token]"},
	} {
		err := apiError(tt.err, mask, "pod web/x")
		if code(err) != tt.code || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "secret-token-value") {
			t.Errorf("apiError(%v) = %v, want %s containing %q", tt.err, err, tt.code, tt.want)
		}
	}
}

// A log's lines: their timestamps, a long line in pieces, and invalid
// UTF-8 replaced.
func TestReadLog(t *testing.T) {
	long := strings.Repeat("é", 20000)
	in := "2026-12-13T10:00:00.5Z first\n2026-12-13T10:00:01Z " + long + "\nno-time \xff\n"
	var lines []protocol.LogLine
	err := readLog(strings.NewReader(in), true, func(l protocol.LogLine) error {
		lines = append(lines, l)
		return nil
	})
	if err == nil || err.Error() != "EOF" {
		t.Fatalf("readLog = %v", err)
	}
	if lines[0].Text != "first" || !lines[0].TS.Equal(time.Date(2026, 12, 13, 10, 0, 0, 5e8, time.UTC)) ||
		lines[0].Stream != protocol.StreamCombined || lines[0].Partial {
		t.Errorf("the first line is %+v", lines[0])
	}
	var joined string
	i := 1
	for ; lines[i].Partial; i++ {
		joined += lines[i].Text
	}
	joined += lines[i].Text
	if joined != long || i < 2 || !lines[1].TS.Equal(time.Date(2026, 12, 13, 10, 0, 1, 0, time.UTC)) {
		t.Errorf("the long line came in %d pieces, whole %v", i, joined == long)
	}
	if last := lines[len(lines)-1]; last.Text != "no-time �" || !last.TS.IsZero() {
		t.Errorf("the last line is %+v", last)
	}
}

// k8s.logs streams a container's lines, after an empty first item.
func TestLogs(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	m := connect(t, d)
	st, err := mux.Open(ctx(t), m, protocol.K8sLogs, protocol.KubeLogsRequest{Namespace: "web", Pod: "db-0", Container: "app"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.Recv()
	if err != nil || len(first.Lines) != 0 {
		t.Fatalf("the first item is %+v, %v", first, err)
	}
	batch, err := st.Recv()
	if err != nil || len(batch.Lines) != 1 || batch.Lines[0].Text != "fake logs" {
		t.Errorf("the lines are %+v, %v", batch, err)
	}
	if _, err := st.Recv(); err == nil || err.Error() != "EOF" {
		t.Errorf("the stream's end = %v", err)
	}
	if end, err := st.End(); err != nil || end.Lines != 1 {
		t.Errorf("the end is %+v, %v", end, err)
	}
	_, err = mux.Open(ctx(t), m, protocol.K8sLogs, protocol.KubeLogsRequest{Namespace: "web", Pod: "db-0", Container: "Bad Name"})
	if err == nil {
		st, _ := mux.Open(ctx(t), m, protocol.K8sLogs, protocol.KubeLogsRequest{Namespace: "web", Pod: "db-0", Container: "Bad Name"})
		_, err = st.Recv()
	}
	if code(err) != protocol.CodeBadRequest {
		t.Errorf("a bad container name = %v", err)
	}
}

// A namespace's counts (K8S-07): its workloads as the tree lists them, a
// Deployment's ReplicaSet and a CronJob's Job folded in, its pods, and
// those that aren't ready; and each workload has its conditions, [] for
// none.
func TestNamespaceCounts(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	list, err := mux.Call(ctx(t), m, protocol.K8sListNamespaces, protocol.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"})
	if err != nil {
		t.Fatal(err)
	}
	pods := len(tree.Standalone)
	for _, w := range tree.Workloads {
		pods += len(w.Pods)
		for _, j := range w.Jobs {
			pods += len(j.Pods)
		}
		if w.Conditions == nil {
			t.Errorf("the %s %s has no conditions, not even []", w.Kind, w.Name)
		}
	}
	for _, ns := range list.Items {
		if ns.Name != "web" {
			continue
		}
		if ns.Workloads == nil || *ns.Workloads != len(tree.Workloads) || ns.Pods == nil || *ns.Pods != pods ||
			ns.PodsNotReady == nil || *ns.PodsNotReady > pods {
			t.Errorf("web's counts are %v %v %v, want %d workloads and %d pods", ns.Workloads, ns.Pods, ns.PodsNotReady,
				len(tree.Workloads), pods)
		}
		return
	}
	t.Fatalf("no namespace web in %+v", list.Items)
}

// Every namespace's tree, asked for at once, comes from one cluster-wide
// List of each kind, which the trees share while it runs, through the
// listing's own client: each namespace gets its own objects, and no kind
// is unlisted but for its own reason (K8S-13).
func TestOtherObjectsOncePerKind(t *testing.T) {
	var objs []runtime.Object
	for _, ns := range []string{"a", "b", "c", "d", "e", "f"} {
		objs = append(objs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns},
			Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}})
	}
	l := newLab(t, append(objects(), objs...)...)
	cm := func(ns, name string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	}
	listing := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, map[schema.GroupVersionResource]string{
		configMaps: "ConfigMapList", secrets: "SecretList", widgets: "WidgetList", gadgets: "GadgetList",
	}, cm("a", "kube-root-ca.crt"), cm("b", "kube-root-ca.crt"), cm("b", "settings"), cm("web", "settings"))
	release := make(chan struct{})
	var lists atomic.Int32
	listing.PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() != "" {
			t.Errorf("a list in the namespace %q", a.GetNamespace())
		}
		switch a.GetResource().Resource {
		case "configmaps":
			lists.Add(1)
			<-release
		case "gadgets":
			return true, nil, apierrors.NewForbidden(gadgets.GroupResource(), "", errors.New("no"))
		}
		return false, nil, nil
	})
	l.clients.Listing = listing
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	type answer struct {
		ns   string
		tree protocol.KubeNamespaceTree
		err  error
	}
	answers := make(chan answer)
	namespaces := []string{"a", "b", "c", "d", "e", "f", "web"}
	for _, ns := range namespaces {
		go func() {
			tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: ns})
			answers <- answer{ns, tree, err}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	for range namespaces {
		a := <-answers
		if a.err != nil {
			t.Fatalf("the tree of %s: %v", a.ns, a.err)
		}
		var names []string
		for _, o := range a.tree.Objects {
			names = append(names, o.Kind+" "+a.ns+"/"+o.Name)
		}
		want := map[string]string{"a": "ConfigMap a/kube-root-ca.crt", "b": "ConfigMap b/kube-root-ca.crt ConfigMap b/settings",
			"web": "ConfigMap web/settings"}[a.ns]
		if strings.Join(names, " ") != want || !slices.Equal(a.tree.Unlisted, []string{"gadgets.example.com: forbidden"}) {
			t.Errorf("the tree of %s has %q, unlisted %q", a.ns, names, a.tree.Unlisted)
		}
	}
	if n := lists.Load(); n != 1 {
		t.Errorf("the ConfigMaps were listed %d times for %d trees, want once", n, len(namespaces))
	}
	if n := l.listed(l.dynList, "configmaps"); n != 0 {
		t.Errorf("the deploys' dynamic client listed the ConfigMaps %d times", n)
	}
}

// staleDiscovery is the lab's discovery, whose groups of failed fail, as
// a stale GroupVersion does: they're among the server's groups, and their
// resources don't answer.
type staleDiscovery struct {
	*fakediscovery.FakeDiscovery
	failed []schema.GroupVersion
}

func (d staleDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	return d.ServerResourcesForGroupVersionWithContext(context.Background(), gv)
}

func (d staleDiscovery) ServerResourcesForGroupVersionWithContext(ctx context.Context, gv string) (*metav1.APIResourceList,
	error) {
	for _, f := range d.failed {
		if f.String() == gv {
			return nil, discovery.StaleGroupVersionError{}
		}
	}
	return d.FakeDiscovery.ServerResourcesForGroupVersionWithContext(ctx, gv)
}

// A stale metrics.k8s.io in discovery, as while metrics-server starts, is
// no kind that a tree lacks: the trees leave it out (#189). Another
// group's is unlisted.
func TestOtherObjectsStaleMetrics(t *testing.T) {
	l := newLab(t, objects()...)
	fd := l.typed.Discovery().(*fakediscovery.FakeDiscovery)
	failed := []schema.GroupVersion{{Group: "metrics.k8s.io", Version: "v1beta1"}, {Group: "example.org", Version: "v1"}}
	for _, gv := range failed {
		fd.Resources = append(fd.Resources, &metav1.APIResourceList{GroupVersion: gv.String()})
	}
	l.clients.Discovery = staleDiscovery{FakeDiscovery: fd, failed: failed}
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Unlisted) != 2 || !strings.HasPrefix(tree.Unlisted[0], "example.org/v1: ") ||
		tree.Unlisted[1] != "gadgets.example.com: forbidden" {
		t.Errorf("unlisted %q, want example.org/v1's and gadgets.example.com's", tree.Unlisted)
	}
}
