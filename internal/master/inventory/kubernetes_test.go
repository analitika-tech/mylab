package inventory_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"time"

	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// fakeKube is a Kubernetes cluster of the project's workers' caches: its
// health, nodes, namespaces and each namespace's tree.
type fakeKube struct {
	mu         sync.Mutex
	nodes      protocol.KubeNodeList
	namespaces []protocol.KubeNamespace
	trees      map[string]protocol.KubeNamespaceTree
	worker     string
	// ingress and storage are the cluster's classes, nil from an older
	// worker.
	ingress, storage []protocol.KubeClass
}

func (f *fakeKube) target() orchestrator.Target {
	return orchestrator.Target{WorkerID: f.worker, ServerName: "vm-5"}
}

func (f *fakeKube) KubeClusterHealth(context.Context, string) (protocol.KubeClusterHealth, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return protocol.KubeClusterHealth{ServerVersion: "v1.37.3+k3s1", VersionSupported: true, Ready: protocol.KubeCheck{OK: true},
		Nodes: protocol.KubeNodeCounts{Total: 2, Ready: 1, NotReady: 1}, IngressClasses: f.ingress,
		StorageClasses: f.storage}, f.target(), nil
}

func (f *fakeKube) KubeNodes(context.Context, string) (protocol.KubeNodeList, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodes, f.target(), nil
}

func (f *fakeKube) KubeNamespaces(context.Context, string) (protocol.KubeNamespaceList, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return protocol.KubeNamespaceList{Items: f.namespaces}, f.target(), nil
}

func (f *fakeKube) KubeNamespaceTree(_ context.Context, _, ns string) (protocol.KubeNamespaceTree, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.trees[ns], f.target(), nil
}

func (f *fakeKube) KubePod(context.Context, string, string, string) (protocol.KubePodDetail, orchestrator.Target, error) {
	return protocol.KubePodDetail{}, orchestrator.Target{}, nil
}

func (f *fakeKube) KubeObject(context.Context, string, protocol.KubeObjectRequest) (protocol.KubeObject, orchestrator.Target, error) {
	return protocol.KubeObject{}, orchestrator.Target{}, nil
}

type nsCluster struct{}

func (nsCluster) Create(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (nsCluster) Delete(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (nsCluster) Namespaces(context.Context, string) (map[string]string, error) { return nil, nil }

type nsEvents struct{}

func (nsEvents) Updated(context.Context, namespaces.Namespace, bool) error { return nil }

type resourceEvents struct{}

func (resourceEvents) Updated(context.Context, resources.Resource, bool) error { return nil }

// whoamiResource is whoami's resource: a Deployment and its Service.
const whoamiResource = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: whoami
spec:
  selector:
    matchLabels: {app: whoami}
  template:
    metadata:
      labels: {app: whoami}
    spec:
      containers:
        - name: whoami
          image: registry:5000/whoami:v1.12.0
---
apiVersion: v1
kind: Service
metadata:
  name: whoami
spec:
  selector: {app: whoami}
  ports:
    - port: 80
`

func ready(status string) []protocol.KubeCondition {
	return []protocol.KubeCondition{{Type: "Ready", Status: status}}
}

// A Kubernetes project's inventory (K8S-10): its cluster's health, nodes
// with their servers, every namespace, each managed one's tree, and its
// resources, with what needs attention: a control-plane server whose worker
// has no Kubernetes credentials, a node that isn't ready, metrics-server
// that doesn't answer, a resource that was never deployed, a workload that
// isn't ready, with its pods' reasons, and an object that no resource
// deployed, each with its command; and none of a Swarm's parts or items.
func TestKubernetesProject(t *testing.T) {
	e := newEnv(t)
	e.project = e.w.ProjectOf(t, e.owner, "kubernetes")
	var err error
	if e.key, err = e.keys.Create(e.ctx, e.project, sshkeys.NewKey{Name: "deploy", Generate: true}); err != nil {
		t.Fatal(err)
	}
	vm5, vm6, vm7 := e.addServer("vm-5", "manager"), e.addServer("vm-6", "worker"), e.addServer("vm-7", "manager")
	w5, w7 := e.addWorker(vm5, "b"), e.addWorker(vm7, "c")
	// A database server, with its worker, which is no node, and has no
	// Kubernetes credentials: no item is about it (RES-09).
	pg := e.addServer("pg", "database")
	wpg := e.addWorker(pg, "d")
	e.conns[wpg] = gateway.Info{WorkerID: wpg, ServerID: pg, WorkerVersion: "1.4.0",
		Facts: protocol.Facts{Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesAbsent}}}
	e.conns[w5] = gateway.Info{WorkerID: w5, ServerID: vm5, WorkerVersion: "1.4.0",
		Facts: protocol.Facts{Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesReady}}}
	e.conns[w7] = gateway.Info{WorkerID: w7, ServerID: vm7, WorkerVersion: "1.4.0",
		Facts: protocol.Facts{Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesAbsent}}}
	shop, err := e.namespaces.Create(e.ctx, e.project, namespaces.NewNamespace{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	res, _, _, err := e.resources.Create(e.ctx, e.project, resources.NewResource{Name: "whoami", Namespace: "shop",
		Content: whoamiResource})
	if err != nil {
		t.Fatal(err)
	}
	labels := func(server string) map[string]string {
		return map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: server}
	}
	managed := func(kind, name string) protocol.KubeMeta {
		return protocol.KubeMeta{Name: name, ManagedBy: protocol.ManagedByMyLab, ResourceID: res.ID}
	}
	e.kube.worker = w5
	e.kube.nodes = protocol.KubeNodeList{MetricsError: "the metrics.k8s.io API isn't served", Items: []protocol.KubeNode{
		{Name: "vm-5", Labels: labels(vm5), Roles: []string{"control-plane"}, Conditions: ready("True")},
		{Name: "vm-6", Labels: labels(vm6), Conditions: ready("False")},
	}}
	e.kube.namespaces = []protocol.KubeNamespace{
		{Name: "kube-system", Phase: "Active"},
		{Name: "shop", Phase: "Active", Labels: map[string]string{protocol.LabelManagedBy: protocol.ManagedByMyLab,
			protocol.LabelProjectID: e.project, protocol.LabelNamespaceID: shop.ID}},
	}
	e.kube.trees = map[string]protocol.KubeNamespaceTree{"shop": {
		Namespace: "shop",
		Workloads: []protocol.KubeWorkload{
			{Kind: "Deployment", KubeMeta: managed("Deployment", "whoami"), Desired: 2, Images: []string{"registry:5000/whoami:v1.12.0"},
				Pods: []protocol.KubePod{
					{KubeMeta: managed("Pod", "whoami-a"), Phase: "Pending", Containers: 1, Reason: new("ImagePullBackOff")},
					{KubeMeta: managed("Pod", "whoami-b"), Phase: "Pending", Containers: 1, Reason: new("ImagePullBackOff")},
				}},
			{Kind: "Deployment", KubeMeta: protocol.KubeMeta{Name: "stray"}, Ready: 1, Desired: 1, Images: []string{"busybox"}},
			// Ready, while its new pod's image doesn't pull: a rollout that
			// doesn't come up; and one whose new pod is on its way up.
			{Kind: "StatefulSet", KubeMeta: managed("StatefulSet", "db"), Ready: 1, Desired: 1, Pods: []protocol.KubePod{
				{KubeMeta: managed("Pod", "db-0"), Phase: "Running", Ready: 1, Containers: 1, Reason: new("")},
				{KubeMeta: managed("Pod", "db-1"), Phase: "Pending", Containers: 1, Reason: new("ErrImagePull")},
			}},
			{Kind: "DaemonSet", KubeMeta: managed("DaemonSet", "agent"), Ready: 1, Desired: 1, Pods: []protocol.KubePod{
				{KubeMeta: managed("Pod", "agent-a"), Phase: "Pending", Containers: 1, Reason: new("ContainerCreating")},
			}},
		},
		Services: []protocol.KubeService{{KubeMeta: managed("Service", "whoami"), Type: "ClusterIP"}},
		Objects: []protocol.KubeObjectRef{
			{Version: "v1", Kind: "ConfigMap", KubeMeta: protocol.KubeMeta{Name: "kube-root-ca.crt"}},
			{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding",
				KubeMeta: protocol.KubeMeta{Name: "mylab-worker", ManagedBy: protocol.ManagedByMyLab}},
			{Version: "v1", Kind: "PersistentVolumeClaim", KubeMeta: managed("PersistentVolumeClaim", "data")},
		},
	}}

	inv, err := e.s.Get(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]inventory.Part{"cluster": inv.Cluster, "nodes": inv.ServerNodes,
		"stacks": inv.Stacks.Part, "services": inv.Services.Part} {
		if p.Status != inventory.NotApplicable {
			t.Errorf("a Kubernetes project's %s are %+v", name, p)
		}
	}
	k := inv.Kube
	if k == nil || !k.Health.OK() || len(k.Nodes.Items) != 2 || len(k.Namespaces.Items) != 2 || len(k.Trees.Items) != 1 ||
		k.Trees.Items[0].Namespace != "shop" || len(k.Resources.Items) != 1 || k.Resources.Items[0].State.Deployed {
		t.Fatalf("the Kubernetes part is %+v", k)
	}
	byCode := map[inventory.Code][]inventory.Item{}
	var commands []string
	for _, it := range inv.Attention.Items {
		byCode[it.Code] = append(byCode[it.Code], it)
		if it.Command != "" {
			commands = append(commands, it.Command)
		}
	}
	want := []inventory.Code{inventory.WorkerMissing, inventory.WorkerCredentialsMissing, inventory.NodeMissing,
		inventory.NodeNotReady, inventory.MetricsUnavailable, inventory.ResourceNotDeployed,
		inventory.ResourceRunningUnmanaged, inventory.WorkloadNotReady}
	if got := slices.Compact(codes(inv.Attention)); !slices.Equal(got, want) {
		t.Errorf("the codes are %v, want %v", got, want)
	}
	check := func(code inventory.Code, n int, about, message, command string) {
		t.Helper()
		items := byCode[code]
		if len(items) != n {
			t.Fatalf("%s has %d items: %+v", code, len(items), items)
		}
		it := items[0]
		if it.Resource == nil || it.Resource.Name != about || !strings.Contains(it.Message, message) || it.Command != command {
			t.Errorf("%s is %+v, about %+v", code, it, it.Resource)
		}
	}
	p := " --project " + e.project
	check(inventory.WorkerCredentialsMissing, 1, "vm-7", "no Kubernetes credentials", "labctl run k3s-cluster --builtin --follow"+p)
	check(inventory.NodeMissing, 1, "vm-7", "isn't a node", "labctl run k3s-cluster --builtin --follow"+p)
	check(inventory.NodeNotReady, 1, "vm-6", "isn't ready", "labctl server ping vm-6"+p)
	check(inventory.ResourceNotDeployed, 1, "whoami", "isn't deployed", "labctl deploy whoami --follow"+p)
	check(inventory.WorkloadNotReady, 2, "shop/whoami", "0 of 2 ready: ImagePullBackOff (2 pods)",
		"labctl logs deployment/whoami --namespace shop"+p)
	if it := byCode[inventory.WorkloadNotReady][1]; it.Resource.Name != "shop/db" ||
		!strings.Contains(it.Message, "1 of 1 ready, but 1 of its pods fail") || !strings.Contains(it.Message, "ErrImagePull") ||
		it.Command != "labctl logs statefulset/db --namespace shop"+p {
		t.Errorf("the StatefulSet's item is %+v", it)
	}
	check(inventory.ResourceRunningUnmanaged, 1, "shop/stray", "no resource deployed it",
		"labctl object get Deployment.apps stray --namespace shop"+p)
	// The cluster's message is the nodes' list's, never an item's.
	if it := byCode[inventory.MetricsUnavailable][0]; strings.Contains(it.Message, "metrics.k8s.io") ||
		it.Command != "labctl node list"+p || k.MetricsError != "the metrics.k8s.io API isn't served" {
		t.Errorf("metrics_unavailable is %+v, and the nodes' error %q", it, k.MetricsError)
	}
	checkCommands(t, strings.Join(commands, " && "))

	js, md := render(t, inv)
	for _, there := range []string{`"kubernetes":{`, `"reason":"ImagePullBackOff"`, `"not_applicable"`} {
		if !strings.Contains(js, there) {
			t.Errorf("the JSON lacks %s", there)
		}
	}
	for _, there := range []string{"## Namespaces", "## Workloads", "### Namespace `shop`", "`ImagePullBackOff`", "## Resources",
		"`v1.37.3+k3s1`", "No CPU and memory figures"} {
		if !strings.Contains(md, there) {
			t.Errorf("the document lacks %s:\n%s", there, md)
		}
	}
	if strings.Contains(md, "## Stacks") || strings.Contains(md, "Nodes of the servers") {
		t.Errorf("the document has a Swarm's sections:\n%s", md)
	}
}

// webResource names an IngressClass and a StorageClass.
const webResource = `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web}
spec:
  ingressClassName: nginx
  rules: [{host: web.example.com}]
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data}
spec:
  storageClassName: local-path
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
`

// A connected cluster (K8S-11): it needs no server, its workers are its
// pods', listed apart, and a resource's object that names a class that the
// cluster hasn't is an item; without a worker, connecting is the command.
func TestConnectedProject(t *testing.T) {
	e := newEnv(t)
	e.project = e.w.ConnectedProject(t, e.owner)
	if _, err := e.namespaces.Create(e.ctx, e.project, namespaces.NewNamespace{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.resources.Create(e.ctx, e.project, resources.NewResource{Name: "web", Namespace: "shop",
		Content: webResource}); err != nil {
		t.Fatal(err)
	}
	id := ids.New()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: id, ProjectID: e.project, CredentialHash: strings.Repeat("d", 64), Hostname: "mylab-worker-0", OS: "linux",
			Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: time.Now().UnixMilli(), MachineID: new(strings.Repeat("e", 64)),
			InCluster: 1,
		})
		return err
	})
	e.conns[id] = gateway.Info{WorkerID: id, WorkerVersion: "1.4.0", Facts: protocol.Facts{
		Kubernetes: protocol.KubernetesFacts{State: protocol.KubernetesReady, InCluster: true}}}
	e.kube.worker = id
	e.kube.ingress = []protocol.KubeClass{{Name: "traefik", Default: true}}
	e.kube.storage = []protocol.KubeClass{{Name: "local-path", Default: true}}
	e.kube.nodes = protocol.KubeNodeList{Items: []protocol.KubeNode{{Name: "node-1", Conditions: ready("True")}}}

	inv, err := e.s.Get(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	k := inv.Kube
	if k == nil || !k.Connected || len(k.Workers.Items) != 1 || k.Workers.Items[0].ID != id ||
		k.Workers.Items[0].Kubernetes != protocol.KubernetesReady {
		t.Fatalf("the Kubernetes part is %+v", k)
	}
	got := codes(inv.Attention)
	if slices.Contains(got, inventory.NoServers) || slices.Contains(got, inventory.StorageClassMissing) ||
		!slices.Contains(got, inventory.IngressClassMissing) {
		t.Errorf("the codes are %v", got)
	}
	for _, it := range inv.Attention.Items {
		if it.Code == inventory.IngressClassMissing && (it.Resource.Name != "shop/web" ||
			it.Resource.ID != "Ingress.networking.k8s.io/web" || strings.Contains(it.Message, "nginx") ||
			it.Command != "labctl cluster get --project "+e.project) {
			t.Errorf("the item is %+v, about %+v", it, it.Resource)
		}
	}

	// An older worker doesn't say what classes the cluster has: none is
	// missing; and without any worker, connecting is the command.
	e.kube.ingress, e.kube.storage = nil, nil
	if got := codes(e.get(e.ctx).Attention); slices.Contains(got, inventory.IngressClassMissing) {
		t.Errorf("an older worker's codes are %v", got)
	}
}
