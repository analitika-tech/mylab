package inventory

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/protocol"
)

// A Kubernetes project's inventory (K8S-10): its cluster's health, nodes,
// namespaces, and each managed namespace's tree, live, from a worker with
// Kubernetes credentials, as package monitoring's views have them; and its
// resources, with what their deployments say of them.

// NotApplicable is a part of another project type's: a Kubernetes
// project's stacks and services, and everything of a cluster's in a project
// of a type without one (P44).
const NotApplicable Status = "not_applicable"

// The attention codes of a Kubernetes project's (K8S-10).
const (
	WorkerCredentialsMissing Code = "worker_credentials_missing" //nolint:gosec // G101: a code, not a credential.
	MetricsUnavailable       Code = "metrics_unavailable"
	ResourceNotDeployed      Code = "resource_not_deployed"
	ResourceRunningUnmanaged Code = "resource_running_unmanaged"
	WorkloadNotReady         Code = "workload_not_ready"
	// IngressClassMissing and StorageClassMissing are an object of a
	// resource that names a class that the cluster hasn't (K8S-11).
	IngressClassMissing Code = "ingress_class_missing"
	StorageClassMissing Code = "storage_class_missing"
)

// Kube is a Kubernetes project's cluster and resources, as its inventory
// has them.
type Kube struct {
	Health     Part
	HealthView monitoring.KubeCluster
	Nodes      List[monitoring.KubeNode]
	// MetricsError says why the nodes have no metrics-server figures, or
	// is "".
	MetricsError    string
	NodesObservedAt time.Time
	// Namespaces are every namespace, managed by myLab or not.
	Namespaces           List[monitoring.KubeNamespace]
	NamespacesObservedAt time.Time
	// Trees are the managed namespaces' trees, by name: their workloads,
	// Services, Ingresses, PVCs and other objects.
	Trees     List[monitoring.KubeTree]
	Resources List[KubeResource]
	// ResourceDeployments is the part of Resources about their
	// deployments.
	ResourceDeployments Part
	// Connected is set for a cluster that exists already, which labctl
	// cluster connect runs the workers inside of (K8S-11), and Workers are
	// those workers: they have no server.
	Connected bool
	Workers   List[Worker]
	// Unknown are the fields that the worker that answered left out, being
	// too old to send them (INV-03).
	Unknown []UnknownField
}

// KubeResource is a resource, with what its deployments say of it.
type KubeResource struct {
	resources.Resource
	State deployments.State
}

// kubeGathering is what a Kubernetes project's inventory is made of.
type kubeGathering struct {
	health     monitoring.KubeCluster
	nodes      monitoring.KubeNodes
	namespaces monitoring.KubeNamespaces
	trees      []monitoring.KubeTree
	// treesCut says that the managed namespaces were more than MaxItems,
	// or that the namespaces' list was cut short.
	treesCut  bool
	resources []resources.Resource
	states    map[string]deployments.State
	// owners are the resources that declare each object, by kind,
	// namespace and name.
	owners map[string]string
	// classRefs are the classes that the resources' latest revisions name
	// (K8S-11).
	classRefs []resources.ClassRef

	healthPart, nodesPart, namespacesPart, resourcesPart, statesPart, classRefsPart Part
}

// kubeReads are a Kubernetes project's live reads, and its resources'.
func (g *gathering) kubeReads() []func() {
	return []func(){g.readKubeHealth, g.readKubeNodes, g.readKubeNamespaces, g.readKubeResources}
}

func (g *gathering) readKubeHealth() {
	g.k.healthPart = g.live(func() (err error) {
		g.k.health, err = g.mon.KubeCluster(g.ctx, g.project.ID)
		return err
	})
}

func (g *gathering) readKubeNodes() {
	g.k.nodesPart = g.live(func() (err error) {
		g.k.nodes, err = g.mon.KubeNodes(g.ctx, g.project.ID)
		return err
	})
}

// readKubeNamespaces reads every namespace, then each managed one's tree,
// MaxItems at most, from the worker's caches.
func (g *gathering) readKubeNamespaces() {
	g.k.namespacesPart = g.live(func() (err error) {
		if g.k.namespaces, err = g.mon.KubeNamespaces(g.ctx, g.project.ID); err != nil {
			return err
		}
		g.k.treesCut = g.k.namespaces.Truncated
		for _, n := range g.k.namespaces.Items {
			if !n.Managed {
				continue
			}
			if len(g.k.trees) == MaxItems {
				g.k.treesCut = true
				break
			}
			t, err := g.mon.KubeNamespaceTree(g.ctx, g.project.ID, n.Name)
			if err != nil {
				return err
			}
			g.k.trees = append(g.k.trees, t)
		}
		// Watch has no use for them: they're the unmanaged objects'.
		if g.holds(rbac.ResourcesRead) && !g.trusted {
			g.k.owners, err = g.s.Resources.ObjectOwners(g.ctx, g.project.ID)
		}
		return err
	})
}

func (g *gathering) readKubeResources() {
	s, ctx, id := g.s, g.ctx, g.project.ID
	g.k.resourcesPart = g.part(rbac.ResourcesRead, func() (err error) {
		g.k.resources, err = all(func(after string) ([]resources.Resource, error) {
			return s.Resources.List(ctx, id, "", after, MaxItems)
		}, func(v resources.Resource) string { return v.ID })
		return err
	})
	g.k.statesPart = g.part(rbac.DeploymentsRead, func() (err error) {
		g.k.states, err = s.Deployments.ResourceStates(ctx, id)
		return err
	})
	g.k.classRefsPart = g.part(rbac.ResourcesRead, func() (err error) {
		g.k.classRefs, err = s.Resources.ClassRefs(ctx, id)
		return err
	})
}

// connected reports whether the project's cluster is connected (K8S-11).
func (g *gathering) connected() bool {
	return g.project.ClusterSource == projects.Connected
}

// kube returns a Kubernetes project's part of the inventory.
func (g *gathering) kube() *Kube {
	slices.SortFunc(g.k.resources, func(a, b resources.Resource) int { return cmp.Compare(a.Name, b.Name) })
	rs := make([]KubeResource, len(g.k.resources))
	for i, r := range g.k.resources {
		rs[i] = KubeResource{Resource: r, State: g.k.states[r.ID]}
	}
	return &Kube{
		Health: g.k.healthPart, HealthView: g.k.health,
		Nodes:        listOf(g.k.nodesPart, g.k.nodes.Items, g.k.nodes.Truncated),
		MetricsError: g.k.nodes.MetricsError, NodesObservedAt: g.k.nodes.At,
		Namespaces:           listOf(g.k.namespacesPart, g.k.namespaces.Items, g.k.namespaces.Truncated),
		NamespacesObservedAt: g.k.namespaces.At,
		Trees:                listOf(g.k.namespacesPart, g.k.trees, g.k.treesCut),
		Resources:            listOf(g.k.resourcesPart, rs, false),
		ResourceDeployments:  g.k.statesPart,
		Connected:            g.connected(),
		Workers:              listOf(g.workersPart, g.clusterWorkers, false),
		Unknown:              g.kubeUnknown(),
	}
}

// kubeUnknown returns the fields of the namespaces and the trees that the
// worker that answered left out, since it's older than the version that
// added each (INV-03).
func (g *gathering) kubeUnknown() []UnknownField {
	if !g.k.namespacesPart.OK() {
		return nil
	}
	version := g.workerVersion(g.k.namespaces.Source.WorkerID)
	if !released(version) {
		return nil
	}
	var out []UnknownField
	for _, f := range slices.Concat(protocol.AddedFields(protocol.KubeNamespace{}), protocol.AddedFields(protocol.KubeNamespaceTree{}),
		protocol.AddedFields(protocol.KubeWorkload{}), protocol.AddedFields(protocol.KubePod{}), protocol.AddedFields(protocol.KubeIngress{})) {
		if newer, err := buildinfo.AtLeast(version, f.Since); err == nil && !newer {
			out = append(out, UnknownField{Field: f.Field, WorkerVersion: version, Since: f.Since})
		}
	}
	return append(out, g.classesUnknown()...)
}

// classesUnknown returns the cluster's classes when the worker whose
// health answered is too old to send them (K8S-11).
func (g *gathering) classesUnknown() []UnknownField {
	if !g.k.healthPart.OK() {
		return nil
	}
	version := g.workerVersion(g.k.health.Source.WorkerID)
	if !released(version) {
		return nil
	}
	var out []UnknownField
	for _, f := range protocol.AddedFields(protocol.KubeClusterHealth{}) {
		if newer, err := buildinfo.AtLeast(version, f.Since); err == nil && !newer {
			out = append(out, UnknownField{Field: f.Field, WorkerVersion: version, Since: f.Since})
		}
	}
	return out
}

// classItems returns the objects of the resources whose IngressClass or
// StorageClass the cluster hasn't, once a worker that sends the cluster's
// classes answered (K8S-11): a distribution such as kubeadm brings none,
// and myLab installs nothing in a connected cluster but its worker.
func (g *gathering) classItems() []Item {
	h := g.k.health
	if !g.k.healthPart.OK() || !g.k.classRefsPart.OK() || h.IngressClasses == nil || h.StorageClasses == nil {
		return nil
	}
	has := map[string]bool{}
	for _, c := range h.IngressClasses {
		has["IngressClass "+c.Name] = true
	}
	for _, c := range h.StorageClasses {
		has["StorageClass "+c.Name] = true
	}
	var out []Item
	for _, r := range g.k.classRefs {
		if has[r.ClassKind+" "+r.Class] {
			continue
		}
		code := IngressClassMissing
		if r.ClassKind == "StorageClass" {
			code = StorageClassMissing
		}
		out = append(out, Item{Code: code,
			Resource: &Resource{Type: "object", Named: Named{ID: kindRef(r.Kind, kubeGroups[r.Kind]) + "/" + r.Name,
				Name: r.Namespace + "/" + r.Name}},
			// The class's name is the resource's, which Resource names:
			// the message has none.
			Message: fmt.Sprintf("The %s of the resource names %s that the cluster hasn't, so it won't be served: "+
				"labctl cluster get lists the cluster's.", r.Kind, map[string]string{
				"IngressClass": "an IngressClass", "StorageClass": "a StorageClass"}[r.ClassKind]),
			Command: g.command("cluster get"), Permission: rbac.MonitoringRead})
	}
	return out
}

// workerVersion returns the version that the worker with the ID connected
// with, or "" when it can't be found any more.
func (g *gathering) workerVersion(id string) string {
	if info, ok := g.s.Connections.Lookup(id); ok {
		return info.WorkerVersion
	}
	for _, w := range g.workers {
		if w.ID == id {
			return w.WorkerVersion
		}
	}
	return ""
}

// kubeServerItems returns the items about a Kubernetes project's servers:
// a server that's no node of the cluster, and a control-plane server whose
// worker has no Kubernetes credentials, as before k3s-cluster formed the
// cluster, or after its kubeconfig was lost. A database server is in no
// cluster, and has neither (RES-09).
func (g *gathering) kubeServerItems() []Item {
	// A connected cluster's nodes are no servers' (K8S-11).
	if !g.serversPart.OK() || g.connected() {
		return nil
	}
	nodes := map[string]bool{}
	for _, n := range g.k.nodes.Items {
		if n.Server != nil {
			nodes[n.Server.ID] = true
		}
	}
	form := g.command("run k3s-cluster --builtin --follow")
	var out []Item
	for _, v := range g.servers {
		if !servers.InCluster(v.ClusterRole) {
			continue
		}
		about := &Resource{Type: "server", Named: Named{ID: v.ID, Name: v.Name}}
		if g.workersPart.OK() && v.ClusterRole == servers.ClusterRoleManager {
			if w, ok := g.workers[v.ID]; ok && w.Connected && w.info.Facts.Kubernetes.State == protocol.KubernetesAbsent {
				out = append(out, Item{
					Code: WorkerCredentialsMissing, Resource: about,
					Message: "The server is in the control plane, and its worker has no Kubernetes credentials, so it " +
						"can't serve the cluster: k3s-cluster forms the cluster, or gives the worker its kubeconfig again.",
					Command: form, Permission: rbac.PlaybookRunsExecute,
				})
			}
		}
		if g.k.nodesPart.OK() && !g.k.nodes.Truncated && !nodes[v.ID] {
			out = append(out, Item{
				Code: NodeMissing, Message: "The server isn't a node of the project's cluster.", Resource: about,
				Command: form, Permission: rbac.PlaybookRunsExecute,
			})
		}
	}
	return out
}

// kubeClusterItems returns the items about a Kubernetes cluster: one that
// no worker answers for, unless the project's servers are all database
// servers, its nodes that aren't ready, and metrics-server.
func (g *gathering) kubeClusterItems() []Item {
	var out []Item
	for _, p := range []Part{g.k.healthPart, g.k.nodesPart, g.k.namespacesPart} {
		if p.Status != Unavailable || g.withoutCluster() {
			continue
		}
		it := Item{Code: ClusterUnavailable, Message: "No worker with Kubernetes credentials answers (" +
			p.Failure.Code + "), so what runs in the cluster is unknown, and nothing can be deployed."}
		if g.connected() {
			it.Message = "No worker inside the connected cluster answers (" + p.Failure.Code + "), so what runs in " +
				"it is unknown, and nothing can be deployed: labctl cluster connect, with the cluster's admin's " +
				"kubeconfig, runs them."
			it.Command, it.Permission = g.command("cluster connect --kubeconfig <file>"), rbac.JoinTokensManage
		}
		out = append(out, it)
		break
	}
	for _, n := range g.k.nodes.Items {
		if kubeReady(n.Conditions) {
			continue
		}
		it := Item{Code: NodeNotReady, Resource: &Resource{Type: "node", Named: Named{ID: n.Name, Name: n.Name}},
			Message: "The node isn't ready, so its pods don't run, and none is scheduled on it."}
		if n.Server != nil && g.serversPart.OK() {
			it.Command, it.Permission = g.command("server ping "+n.Server.Name), rbac.ServersRead
		}
		out = append(out, it)
	}
	if g.k.nodesPart.OK() && g.k.nodes.MetricsError != "" {
		out = append(out, Item{Code: MetricsUnavailable,
			// Its message is the cluster's, which the nodes' list has.
			Message: "metrics-server doesn't answer, so the nodes have no CPU and memory figures: labctl node list " +
				"says why.",
			Command: g.command("node list"), Permission: rbac.MonitoringRead})
	}
	return out
}

// kubeReady reports whether a node's Ready condition is True.
func kubeReady(cs []protocol.KubeCondition) bool {
	for _, c := range cs {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// resourceItems returns the items about the resources and their
// deployments.
func (g *gathering) resourceItems() []Item {
	if !g.k.resourcesPart.OK() || !g.k.statesPart.OK() {
		return nil
	}
	var out []Item
	for _, r := range g.k.resources {
		// A resource's name is a DNS label.
		about := &Resource{Type: "resource", Named: Named{ID: r.ID, Name: r.Name}}
		state := g.k.states[r.ID]
		if !state.Deployed {
			msg := "The resource isn't deployed: it never was, or it was undeployed."
			if state.Removed {
				msg = "The resource was undeployed: none of its objects is in the cluster, but the PVCs that it kept."
			}
			out = append(out, Item{Code: ResourceNotDeployed, Resource: about, Message: msg,
				Command: g.command("deploy " + r.Name + " --follow"), Permission: rbac.DeploymentsCreate})
		}
		d := state.Latest
		if d == nil {
			continue
		}
		output := "deployment output " + d.ID
		switch d.Status {
		case stacks.StatusFailed:
			out = append(out, Item{
				Code: DeploymentFailed, Resource: about, Message: "The latest deployment failed, a " + d.Action + ": its output says why.",
				Command: g.command(output), Permission: rbac.DeploymentsRead,
			})
		case stacks.StatusQueued, stacks.StatusRunning:
			out = append(out, Item{
				Code: DeploymentInProgress, Resource: &Resource{Type: "deployment", Named: Named{ID: d.ID, Name: r.Name}},
				Message: "A deployment of the resource is " + d.Status + ", a " + d.Action + ": another is refused until it ends.",
				Command: g.command(output + " --follow"), Permission: rbac.DeploymentsRead,
			})
		}
	}
	return out
}

// kubeGroups are the API groups of the kinds of a namespace's tree, which
// name none.
var kubeGroups = map[string]string{"Deployment": "apps", "StatefulSet": "apps", "DaemonSet": "apps", "ReplicaSet": "apps",
	"Job": "batch", "CronJob": "batch", "Ingress": "networking.k8s.io"}

// kindRef is a kind as labctl object get takes it: Kind.group, or Kind
// for the core group.
func kindRef(kind, group string) string {
	if group == "" {
		return kind
	}
	return kind + "." + group
}

// kubeSystem reports whether an object of a managed namespace is
// Kubernetes' own, or myLab's, which no resource has: its root CA's
// ConfigMap, its default ServiceAccount, and what myLab created there,
// such as the worker's RoleBinding (K8S-04).
func kubeSystem(kind, name, managedBy string) bool {
	return managedBy == protocol.ManagedByMyLab || (kind == "ConfigMap" && name == "kube-root-ca.crt") ||
		(kind == "ServiceAccount" && name == "default")
}

// workloadItems returns the items about the managed namespaces' trees:
// the workloads that aren't ready, or that are while some of their pods
// fail, as in a rollout of a broken image, whose old pods serve on, with
// their pods' reasons; and the objects that no resource deployed (INV-02's
// counterpart).
func (g *gathering) workloadItems() []Item {
	var out []Item
	for _, t := range g.k.trees {
		for _, w := range t.Workloads {
			reasons, failing := podReasons(w.Pods)
			if w.Kind == "CronJob" || w.Kind == "Job" || (w.Ready >= w.Desired && failing == 0) {
				continue
			}
			lower := strings.ToLower(w.Kind)
			msg := fmt.Sprintf("The %s is %d of %d ready%s.", w.Kind, w.Ready, w.Desired, reasons)
			if w.Ready >= w.Desired {
				msg = fmt.Sprintf("The %s is %d of %d ready, but %d of its pods fail, as in a rollout that doesn't come up%s.",
					w.Kind, w.Ready, w.Desired, failing, reasons)
			}
			it := Item{Code: WorkloadNotReady, Resource: &Resource{Type: "workload", Named: Named{ID: lower + "/" + w.Name,
				Name: t.Namespace + "/" + w.Name}}, Message: msg}
			if lower != "replicaset" {
				it.Command = g.command("logs " + lower + "/" + w.Name + " --namespace " + t.Namespace)
				it.Permission = rbac.LogsRead
			}
			out = append(out, it)
		}
		out = append(out, g.unmanagedItems(t)...)
	}
	return out
}

// reasonWord is a reason as Kubernetes names them, ImagePullBackOff or
// CrashLoopBackOff: an item's message has no other text that the cluster
// wrote.
var reasonWord = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)

// starting are the reasons of a pod that's on its way up, which no pod
// fails with.
var starting = map[string]bool{"ContainerCreating": true, "PodInitializing": true}

// podReasons says why the workload's pods that aren't ready aren't, by
// reason, such as ": ImagePullBackOff (2 pods)", or "", and how many of them
// fail: not ready, with a reason, but one of a pod that's starting.
func podReasons(pods []protocol.KubePod) (string, int) {
	counts := map[string]int{}
	var order []string
	failing := 0
	for _, p := range pods {
		if p.Reason == nil || !reasonWord.MatchString(*p.Reason) || (p.Ready == p.Containers && p.Phase == "Running") ||
			p.Phase == "Succeeded" {
			continue
		}
		if !starting[*p.Reason] {
			failing++
		}
		if counts[*p.Reason] == 0 {
			order = append(order, *p.Reason)
		}
		counts[*p.Reason]++
	}
	if len(order) == 0 {
		return "", failing
	}
	parts := make([]string, len(order))
	for i, r := range order {
		parts[i] = r
		if counts[r] > 1 {
			parts[i] += fmt.Sprintf(" (%d pods)", counts[r])
		}
	}
	return ": " + strings.Join(parts, ", "), failing
}

// unmanagedItems returns an item for each object of the managed namespace
// that no resource deployed, by its label mylab.resource_id: one that a
// resource declares runs there, but myLab didn't deploy it, so the command
// is that resource's preview, which says what its deploy would do; another
// is no resource's at all, so the command shows it.
func (g *gathering) unmanagedItems(t monitoring.KubeTree) []Item {
	type object struct{ kind, group, name string }
	var objs []object
	for _, w := range t.Workloads {
		if w.ResourceID == "" && !kubeSystem(w.Kind, w.Name, w.ManagedBy) {
			objs = append(objs, object{w.Kind, kubeGroups[w.Kind], w.Name})
		}
	}
	for _, s := range t.Services {
		if s.ResourceID == "" && !kubeSystem("Service", s.Name, s.ManagedBy) {
			objs = append(objs, object{"Service", "", s.Name})
		}
	}
	for _, in := range t.Ingresses {
		if in.ResourceID == "" && !kubeSystem("Ingress", in.Name, in.ManagedBy) {
			objs = append(objs, object{"Ingress", kubeGroups["Ingress"], in.Name})
		}
	}
	for _, p := range t.Standalone {
		if p.ResourceID == "" && !kubeSystem("Pod", p.Name, p.ManagedBy) {
			objs = append(objs, object{"Pod", "", p.Name})
		}
	}
	for _, o := range t.Objects {
		if o.ResourceID == "" && !kubeSystem(o.Kind, o.Name, o.ManagedBy) {
			objs = append(objs, object{o.Kind, o.Group, o.Name})
		}
	}
	out := make([]Item, 0, len(objs))
	for _, o := range objs {
		it := Item{Code: ResourceRunningUnmanaged,
			Resource: &Resource{Type: "object", Named: Named{ID: kindRef(o.kind, o.group) + "/" + o.name,
				Name: t.Namespace + "/" + o.name}},
			Message:    "The " + o.kind + " runs in a namespace that myLab manages, and no resource deployed it.",
			Command:    g.command("object get " + kindRef(o.kind, o.group) + " " + o.name + " --namespace " + t.Namespace),
			Permission: rbac.MonitoringRead,
		}
		if owner := g.k.owners[o.kind+" "+t.Namespace+"/"+o.name]; owner != "" {
			it.Message = "The " + o.kind + " is in the latest revision of a resource, which was never deployed from " +
				"myLab: a deploy would take it over, as the resource's preview shows."
			it.Command, it.Permission = g.command("resource diff "+owner), rbac.DeploymentsCreate
		}
		out = append(out, it)
	}
	return out
}
