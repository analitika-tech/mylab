package monitoring_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/protocol"
)

// fakeKube answers a Kubernetes cluster's reads as the test sets them, and
// counts the object reads.
type fakeKube struct {
	health     protocol.KubeClusterHealth
	nodes      protocol.KubeNodeList
	namespaces protocol.KubeNamespaceList
	tree       protocol.KubeNamespaceTree
	pod        protocol.KubePodDetail
	objects    atomic.Int32
	lastObject protocol.KubeObjectRequest
	// failing, when it holds an error, is every read's answer: a test sets
	// it while the overview's poller reads it.
	failing atomic.Pointer[error]
}

func (f *fakeKube) err() error {
	if e := f.failing.Load(); e != nil {
		return *e
	}
	return nil
}

func (f *fakeKube) fail(err error) { f.failing.Store(&err) }

var kubeTarget = orchestrator.Target{WorkerID: "w5", ServerID: "s5", ServerName: "vm-5"}

func (f *fakeKube) KubeClusterHealth(context.Context, string) (protocol.KubeClusterHealth, orchestrator.Target, error) {
	return f.health, kubeTarget, f.err()
}

func (f *fakeKube) KubeNodes(context.Context, string) (protocol.KubeNodeList, orchestrator.Target, error) {
	return f.nodes, kubeTarget, f.err()
}

func (f *fakeKube) KubeNamespaces(context.Context, string) (protocol.KubeNamespaceList, orchestrator.Target, error) {
	return f.namespaces, kubeTarget, f.err()
}

func (f *fakeKube) KubeNamespaceTree(_ context.Context, _, ns string) (protocol.KubeNamespaceTree, orchestrator.Target, error) {
	t := f.tree
	t.Namespace = ns
	return t, kubeTarget, f.err()
}

func (f *fakeKube) KubePod(context.Context, string, string, string) (protocol.KubePodDetail, orchestrator.Target, error) {
	return f.pod, kubeTarget, f.err()
}

func (f *fakeKube) KubeObject(_ context.Context, _ string, req protocol.KubeObjectRequest) (protocol.KubeObject, orchestrator.Target, error) {
	f.objects.Add(1)
	f.lastObject = req
	return protocol.KubeObject{YAML: "kind: " + req.Kind + "\n"}, kubeTarget, f.err()
}

// names is a fake of the namespaces' or the resources' names.
type names map[string]string

func (n names) Names(context.Context, string) (map[string]string, error) { return n, nil }

// kubeEnv is a Kubernetes project with the servers vm-5, whose worker is
// connected, and vm-6, whose worker isn't, its namespace shop, the resource
// whoami, and the views on a fake cluster.
type kubeEnv struct {
	*env
	kube *fakeKube
}

func newKubeEnv(t *testing.T) *kubeEnv {
	t.Helper()
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, slog.New(slog.DiscardHandler), stacks.Config{Retention: time.Hour})
	owner := w.User(t)
	e := &kubeEnv{env: &env{t: t, w: w, cluster: &fakeCluster{}, ctx: testworld.As(t.Context(), owner), prj: prj, servers: srv,
		stacks: st, vars: vars, log: slog.New(slog.DiscardHandler)}, kube: &fakeKube{}}
	e.project, e.other = w.ProjectOf(t, owner, string(projects.Kubernetes)), w.Project(t, owner)
	k, err := keys.Create(e.ctx, e.project, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	e.vm1, e.worker1 = e.server(k.ID, "vm-5", "manager")
	e.vm2, e.worker2 = e.server(k.ID, "vm-6", "worker")
	e.conns = fakeConnections{{WorkerID: e.worker1, ServerID: e.vm1, ProjectID: e.project}}
	e.s = monitoring.New(monitoring.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(e.cluster), Servers: srv, Workers: workerStore{w},
		Connections: &e.conns, StackNames: st, MaskSets: vars, Kubernetes: e.kube,
		Namespaces: names{"shop": "ns-1", "gone": "ns-2"}, Resources: names{"res-1": "whoami"},
		Log: slog.New(slog.DiscardHandler),
	})
	return e
}

func nodeLabels(projectID, serverID string) map[string]string {
	return map[string]string{monitoring.LabelProjectID: projectID, monitoring.LabelServerID: serverID}
}

func managedLabels(projectID, id string) map[string]string {
	return map[string]string{protocol.LabelManagedBy: protocol.ManagedByMyLab, protocol.LabelProjectID: projectID,
		protocol.LabelNamespaceID: id}
}

func code(err error) string {
	if ae, ok := errors.AsType[*apperr.Error](err); ok {
		return ae.Code
	}
	return ""
}

// A Kubernetes cluster's health says the API server's message when it
// isn't ready; its nodes map to servers by their labels, with their
// workers, and a node that no server names says why it has no vitals; its
// namespaces are managed by their labels and a row of the project's.
func TestKubeClusterAndNodes(t *testing.T) {
	e := newKubeEnv(t)
	e.kube.health = protocol.KubeClusterHealth{ServerVersion: "v1.37.3+k3s1", VersionSupported: true,
		Ready: protocol.KubeCheck{OK: false, Message: "etcd failed"}, Nodes: protocol.KubeNodeCounts{Total: 3, Ready: 2}}
	h, err := e.s.KubeCluster(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	if h.Error == nil || *h.Error != "etcd failed" || h.Source.ServerName != "vm-5" || h.ControlPlane == nil {
		t.Errorf("the health is %+v", h)
	}

	e.kube.nodes = protocol.KubeNodeList{Items: []protocol.KubeNode{
		{Name: "vm-5", Labels: nodeLabels(e.project, e.vm1)},
		{Name: "vm-6", Labels: nodeLabels(e.project, e.vm2)},
		{Name: "vm-6-by-name"},
		{Name: "other", Labels: nodeLabels(e.other, e.vm1)},
	}, MetricsError: "metrics-server isn't answering"}
	l, err := e.s.KubeNodes(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	if l.MetricsError != "metrics-server isn't answering" || len(l.Items) != 4 {
		t.Fatalf("the nodes are %+v", l)
	}
	if n := l.Items[0]; n.Server == nil || n.Server.Name != "vm-5" || n.Worker == nil || !n.Worker.Connected || n.NoVitals != "" {
		t.Errorf("vm-5 is %+v", n)
	}
	if n := l.Items[1]; n.Server == nil || n.Server.Name != "vm-6" || n.Worker == nil || n.Worker.Connected {
		t.Errorf("vm-6 is %+v", n)
	}
	for _, n := range l.Items[2:] {
		if n.Server != nil || n.Worker != nil || n.NoVitals != monitoring.NoServerReason {
			t.Errorf("%s, which no server of the project names, is %+v", n.Name, n)
		}
	}

	e.kube.namespaces = protocol.KubeNamespaceList{Items: []protocol.KubeNamespace{
		{Name: "kube-system", Pods: new(4)},
		{Name: "shop", Labels: managedLabels(e.project, "ns-1")},
		{Name: "gone", Labels: managedLabels(e.project, "ns-other")},
		{Name: "theirs", Labels: managedLabels(e.other, "ns-3")},
	}}
	ns, err := e.s.KubeNamespaces(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	managed := map[string]string{}
	for _, n := range ns.Items {
		if n.Managed {
			managed[n.Name] = n.NamespaceID
		}
	}
	if len(managed) != 1 || managed["shop"] != "ns-1" || *ns.Items[0].Pods != 4 {
		t.Errorf("the managed namespaces are %v, of %+v", managed, ns.Items)
	}

	// A Swarm project has none of these views.
	if _, err := e.s.KubeCluster(e.ctx, e.other); code(err) != "cluster_type_mismatch" {
		t.Errorf("a Swarm project's Kubernetes health = %v", err)
	}
	e.kube.fail(orchestrator.ErrNoKubernetesWorker)
	if _, err := e.s.KubeNodes(e.ctx, e.project); code(err) != "cluster_unavailable" {
		t.Errorf("no worker = %v", err)
	}
}

// A tree names its objects' resources; a pod has its events newest first
// and its node's server; a Secret's YAML is not_found without asking.
func TestKubeTreePodAndObject(t *testing.T) {
	e := newKubeEnv(t)
	e.kube.tree = protocol.KubeNamespaceTree{Workloads: []protocol.KubeWorkload{{Kind: "Deployment",
		KubeMeta: protocol.KubeMeta{Name: "whoami", ResourceID: "res-1"}}}}
	tree, err := e.s.KubeNamespaceTree(e.ctx, e.project, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !tree.Managed || tree.Namespace != "shop" || tree.Resources["res-1"] != "whoami" {
		t.Errorf("the tree is %+v", tree)
	}
	if tree, _ = e.s.KubeNamespaceTree(e.ctx, e.project, "kube-system"); tree.Managed {
		t.Error("kube-system is managed")
	}

	first, last := time.Now().Add(-time.Minute), time.Now()
	e.kube.pod = protocol.KubePodDetail{Namespace: "shop", KubeMeta: protocol.KubeMeta{Name: "whoami-1", ResourceID: "res-1"},
		Node: "vm-5", Events: []protocol.KubeEvent{{Reason: "Scheduled", Last: &first}, {Reason: "Started", Last: &last}}}
	e.kube.nodes = protocol.KubeNodeList{Items: []protocol.KubeNode{{Name: "vm-5", Labels: nodeLabels(e.project, e.vm1)}}}
	p, err := e.s.KubePod(e.ctx, e.project, "shop", "whoami-1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Events[0].Reason != "Started" || p.NodeServer == nil || p.NodeServer.Name != "vm-5" || p.Resources["res-1"] != "whoami" {
		t.Errorf("the pod is %+v", p)
	}

	if _, err := e.s.KubeObject(e.ctx, e.project, "shop", "Secret", "", "db"); code(err) != "not_found" || e.kube.objects.Load() != 0 {
		t.Errorf("a Secret's YAML = %v, after %d reads", err, e.kube.objects.Load())
	}
	o, err := e.s.KubeObject(e.ctx, e.project, "shop", "Deployment.apps", "", "whoami")
	if err != nil || o.YAML != "kind: Deployment\n" || e.kube.lastObject.Group != "apps" || e.kube.lastObject.Namespace != "shop" {
		t.Errorf("a Deployment's YAML = %+v, %v, asked %+v", o, err, e.kube.lastObject)
	}
	if _, err := e.s.KubeObject(e.ctx, e.project, "shop", "Ingress.networking.k8s.io", "v1", "web"); err != nil ||
		e.kube.lastObject.Group != "networking.k8s.io" || e.kube.lastObject.Version != "v1" {
		t.Errorf("an Ingress's YAML was asked as %+v: %v", e.kube.lastObject, err)
	}
}

// A Kubernetes project's overview has its health, its nodes with their
// workers' vitals, and its namespaces, and none of a Swarm overview's
// sections; when the cluster can't answer, it says why.
func TestKubeOverview(t *testing.T) {
	e := newKubeEnv(t)
	e.kube.health = protocol.KubeClusterHealth{Ready: protocol.KubeCheck{OK: true}}
	e.kube.nodes = protocol.KubeNodeList{Items: []protocol.KubeNode{
		{Name: "vm-5", Labels: nodeLabels(e.project, e.vm1)}, {Name: "vm-6", Labels: nodeLabels(e.project, e.vm2)}}}
	e.kube.namespaces = protocol.KubeNamespaceList{Items: []protocol.KubeNamespace{{Name: "shop",
		Labels: managedLabels(e.project, "ns-1"), Workloads: new(1), Pods: new(2), PodsNotReady: new(0)}}}
	o := e.s.NewOverviews(vitals{})
	monitoring.SetPace(o, pace, time.Second)
	sub, err := o.Subscribe(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ov := next(t, sub)
	if ov.ClusterType != projects.Kubernetes || !ov.Cluster.Available || ov.Kube == nil || ov.Services != nil || ov.Attention != nil {
		t.Fatalf("the overview is %+v", ov)
	}
	if n := ov.Kube.Nodes.Items; len(n) != 2 || n[0].Vitals == nil || n[1].Vitals != nil {
		t.Errorf("the nodes' vitals are %+v", n)
	}
	if ns := ov.Kube.Namespaces.Items; len(ns) != 1 || !ns[0].Managed || *ns[0].Pods != 2 {
		t.Errorf("the namespaces are %+v", ns)
	}
	if len(ov.Workers) != 2 {
		t.Errorf("the workers are %+v", ov.Workers)
	}

	e.kube.fail(orchestrator.ErrNoKubernetesWorker)
	for {
		ov = next(t, sub)
		if !ov.Cluster.Available {
			break
		}
	}
	if ov.Kube != nil || ov.Cluster.Code != "cluster_unavailable" || !strings.Contains(ov.Cluster.Message, "Kubernetes") {
		t.Errorf("an unavailable cluster's overview is %+v", ov)
	}
}
