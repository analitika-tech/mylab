package web

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// clusterIntroKube says what a Kubernetes project's Cluster page is.
const clusterIntroKube = "The project's Kubernetes cluster, live: every namespace, with its workloads, Services, " +
	"Ingresses and pods, and the nodes, as a worker with Kubernetes credentials answers now, never what it answered before."

// apiKubeCheck is a check of the API server's: whether it passed, and why
// it failed.
type apiKubeCheck struct {
	OK      bool    `json:"ok"`
	Message *string `json:"message"`
}

// apiKubeNodeCounts counts a cluster's nodes, by their conditions.
type apiKubeNodeCounts struct {
	Total         int `json:"total"`
	Ready         int `json:"ready"`
	NotReady      int `json:"not_ready"`
	Unknown       int `json:"unknown"`
	Unschedulable int `json:"unschedulable"`
}

// apiKubeControlPlaneNode is a control-plane node of the cluster's health:
// its Ready condition, True, False or Unknown, and its etcd member's
// health, where k3s says it.
type apiKubeControlPlaneNode struct {
	Name  string        `json:"name"`
	Ready string        `json:"ready"`
	Etcd  *apiKubeCheck `json:"etcd"`
}

// apiKubeCluster is a Kubernetes cluster's health (K8S-07), as GET
// …/cluster answers it, and a snapshot carries it.
type apiKubeCluster struct {
	ServerVersion    string                    `json:"server_version"`
	VersionSupported bool                      `json:"version_supported"`
	Ready            *apiKubeCheck             `json:"ready"`
	Nodes            *apiKubeNodeCounts        `json:"nodes"`
	ControlPlane     []apiKubeControlPlaneNode `json:"control_plane"`
	Etcd             *apiKubeCheck             `json:"etcd"`
	// Error is the API server's message when it isn't ready.
	Error *string `json:"error"`
	apiObserved
}

// apiKubeCondition is a condition of a node, a workload or a pod.
type apiKubeCondition struct {
	Type    string  `json:"type"`
	Status  string  `json:"status"`
	Reason  *string `json:"reason"`
	Message *string `json:"message"`
}

// apiKubeMetrics is metrics-server's CPU and memory of a node.
type apiKubeMetrics struct {
	CPUMillicores int64  `json:"cpu_millicores"`
	MemoryBytes   uint64 `json:"memory_bytes"`
}

// apiKubeNode is a node of the cluster, with the project's server that its
// labels name, and that server's worker; and, in a snapshot, that worker's
// latest vitals.
type apiKubeNode struct {
	Name          string             `json:"name"`
	Roles         []string           `json:"roles"`
	Conditions    []apiKubeCondition `json:"conditions"`
	Unschedulable bool               `json:"unschedulable"`
	InternalIP    string             `json:"internal_ip"`
	// Addresses and PodCIDRs are nil from a worker older than #224's,
	// whose node has its InternalIP alone.
	Addresses      []apiKubeNodeAddress `json:"addresses"`
	PodCIDRs       []string             `json:"pod_cidrs"`
	KubeletVersion string               `json:"kubelet_version"`
	Capacity       map[string]string    `json:"capacity"`
	Metrics        *apiKubeMetrics      `json:"metrics"`
	Server         *apiRef              `json:"server"`
	Worker         *struct {
		ID        string `json:"id"`
		Connected bool   `json:"connected"`
	} `json:"worker"`
	// NoVitals says why the node has no vitals: no server of the project
	// names it.
	NoVitals *string    `json:"no_vitals"`
	Vitals   *apiVitals `json:"vitals"`
}

// apiKubeNodeAddress is one of a node's addresses, with its type.
type apiKubeNodeAddress struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

// apiKubeNodes is the cluster's nodes, as GET …/cluster/nodes answers them,
// with why metrics-server's figures are missing, if they are.
type apiKubeNodes struct {
	Items        []apiKubeNode `json:"items"`
	MetricsError *string       `json:"metrics_error"`
	Truncated    bool          `json:"truncated"`
	apiObserved
}

// apiKubeNamespace is a namespace of the cluster, every one, managed by
// myLab or not, with its counts.
type apiKubeNamespace struct {
	Name    string `json:"name"`
	Phase   string `json:"phase"`
	Managed bool   `json:"managed"`
	// Workloads, Pods and PodsNotReady are nil from a worker older than
	// K8S-07.
	Workloads    *int `json:"workloads"`
	Pods         *int `json:"pods"`
	PodsNotReady *int `json:"pods_not_ready"`
}

// apiKubeNamespaceList is the cluster's namespaces.
type apiKubeNamespaceList struct {
	Items     []apiKubeNamespace `json:"items"`
	Truncated bool               `json:"truncated"`
	apiObserved
}

// apiKubeResourceRef is the project's resource that manages an object, by
// its label; Name is nil when the project no longer has it.
type apiKubeResourceRef struct {
	ID   string  `json:"id"`
	Name *string `json:"name"`
}

// apiKubePod is a pod of a namespace's tree: Reason is why it isn't
// ready, such as ImagePullBackOff, "" for a ready one, and nil from a
// worker older than K8S-10; IP is its IP, "" before it has one.
type apiKubePod struct {
	Name       string              `json:"name"`
	Phase      string              `json:"phase"`
	Reason     *string             `json:"reason"`
	Ready      int                 `json:"ready"`
	Containers int                 `json:"containers"`
	Restarts   int                 `json:"restarts"`
	Node       string              `json:"node"`
	IP         string              `json:"ip"`
	CreatedAt  time.Time           `json:"created_at"`
	Resource   *apiKubeResourceRef `json:"resource"`
}

// apiKubeWorkload is a workload of a namespace's tree, with every one of
// its pods; a CronJob's Jobs, each with its pods.
type apiKubeWorkload struct {
	Kind       string              `json:"kind"`
	Name       string              `json:"name"`
	Ready      int                 `json:"ready"`
	Desired    int                 `json:"desired"`
	Images     []string            `json:"images"`
	Conditions []apiKubeCondition  `json:"conditions"`
	Schedule   *string             `json:"schedule"`
	Pods       []apiKubePod        `json:"pods"`
	Jobs       []apiKubeWorkload   `json:"jobs"`
	CreatedAt  time.Time           `json:"created_at"`
	Resource   *apiKubeResourceRef `json:"resource"`
}

// apiKubeServicePort is a port of a Kubernetes Service.
type apiKubeServicePort struct {
	Name       *string `json:"name"`
	Protocol   string  `json:"protocol"`
	Port       int     `json:"port"`
	TargetPort string  `json:"target_port"`
	NodePort   *int    `json:"node_port"`
}

// apiKubeService is a Service of a namespace's tree, with the pods that its
// selector selects. ClusterIP is None for a headless one, and "" for an
// ExternalName.
type apiKubeService struct {
	Name      string               `json:"name"`
	Type      string               `json:"type"`
	ClusterIP string               `json:"cluster_ip"`
	Ports     []apiKubeServicePort `json:"ports"`
	Pods      []string             `json:"pods"`
	Resource  *apiKubeResourceRef  `json:"resource"`
}

// apiKubeIngressPath is a path of an Ingress, to its Service.
type apiKubeIngressPath struct {
	Host    string `json:"host"`
	Path    string `json:"path"`
	Service string `json:"service"`
	Port    string `json:"port"`
}

// apiKubeIngress is an Ingress of a namespace's tree, with the hosts that
// its TLS serves (UI-53): nil from a worker older than UI-53, which doesn't
// say, and the page then makes no link.
type apiKubeIngress struct {
	Name     string               `json:"name"`
	Class    *string              `json:"class"`
	Hosts    []string             `json:"hosts"`
	Paths    []apiKubeIngressPath `json:"paths"`
	TLSHosts []string             `json:"tls_hosts"`
	Resource *apiKubeResourceRef  `json:"resource"`
}

// ingressHost matches a host that an Ingress's rule may open: a DNS name,
// as Kubernetes validates it, without a wildcard.
var ingressHost = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// ruleURL returns the URL that opens an Ingress's rule in a browser
// (UI-53): https:// when its host is among the Ingress's TLS hosts, which
// a wildcard one, *.example.com, covers one label of, else http://; or ""
// when there's nothing to open, or the page can't tell how: a rule without
// a host, or with a wildcard one, a default backend's "*", or an older
// worker's Ingress, without its TLS hosts.
func (in apiKubeIngress) ruleURL(p apiKubeIngressPath) string {
	if in.TLSHosts == nil || !ingressHost.MatchString(p.Host) || !strings.HasPrefix(p.Path, "/") {
		return ""
	}
	u := url.URL{Scheme: "http", Host: p.Host, Path: p.Path}
	for _, h := range in.TLSHosts {
		if h == p.Host || strings.HasPrefix(h, "*.") && strings.Count(h, ".") == strings.Count(p.Host, ".") &&
			strings.HasSuffix(p.Host, h[1:]) {
			u.Scheme = "https"
			break
		}
	}
	return u.String()
}

// apiKubeObjectRef is another object of a namespace's tree, which links to
// its YAML.
type apiKubeObjectRef struct {
	Group    string              `json:"group"`
	Version  string              `json:"version"`
	Kind     string              `json:"kind"`
	Name     string              `json:"name"`
	Resource *apiKubeResourceRef `json:"resource"`
}

// apiKubeTree is a namespace's tree (K8S-07): its workloads, each with
// every pod, its Services, with the pods they select, its Ingresses, its
// other objects, and its pods that no workload owns; and the cluster's DNS
// domain, nil when the worker couldn't read it, or is older than UI-54.
type apiKubeTree struct {
	Namespace     string             `json:"namespace"`
	ClusterDomain *string            `json:"cluster_domain"`
	Managed       bool               `json:"managed"`
	Workloads     []apiKubeWorkload  `json:"workloads"`
	Services      []apiKubeService   `json:"services"`
	Ingresses     []apiKubeIngress   `json:"ingresses"`
	Objects       []apiKubeObjectRef `json:"objects"`
	Standalone    []apiKubePod       `json:"standalone"`
	Truncated     bool               `json:"truncated"`
	Unlisted      []string           `json:"unlisted"`
	apiObserved
}

// apiKubeSnapshot is a Kubernetes project's snapshot of the overview
// stream: the cluster's health, its nodes, each with its worker's vitals,
// and its namespaces, with their counts, all nil while the cluster can't
// answer.
type apiKubeSnapshot struct {
	ClusterType string    `json:"cluster_type"`
	ObservedAt  time.Time `json:"observed_at"`
	Cluster     struct {
		Status string `json:"status"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Health *apiKubeCluster `json:"health"`
	} `json:"cluster"`
	Nodes        []apiKubeNode      `json:"nodes"`
	MetricsError *string            `json:"metrics_error"`
	Namespaces   []apiKubeNamespace `json:"namespaces"`
}

// kubeAPIPath returns the path, in the API, of rest below the project's
// Kubernetes cluster, such as "namespaces/shop".
func kubeAPIPath(projectID, rest string) string {
	return monitoringAPIPath(projectID, "cluster/"+rest)
}

func (c *apiClient) kubeCluster(projectID string) (apiKubeCluster, error) {
	var k apiKubeCluster
	err := c.call(http.MethodGet, monitoringAPIPath(projectID, "cluster"), nil, &k)
	return k, err
}

func (c *apiClient) kubeNodes(projectID string) (apiKubeNodes, error) {
	var l apiKubeNodes
	err := c.call(http.MethodGet, kubeAPIPath(projectID, "nodes"), nil, &l)
	return l, err
}

func (c *apiClient) kubeNamespaces(projectID string) (apiKubeNamespaceList, error) {
	var l apiKubeNamespaceList
	err := c.call(http.MethodGet, kubeAPIPath(projectID, "namespaces"), nil, &l)
	return l, err
}

func (c *apiClient) kubeTree(projectID, namespace string) (apiKubeTree, error) {
	var t apiKubeTree
	err := c.call(http.MethodGet, kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)), nil, &t)
	return t, err
}

// The paths of the pages below a Kubernetes namespace: a pod's drawer, a
// workload's, an object's YAML.
func (p apiProject) kubeNamespacePath(namespace string) string {
	return p.clusterPath() + "/namespaces/" + url.PathEscape(namespace)
}

func (p apiProject) podPath(namespace, pod string) string {
	return p.kubeNamespacePath(namespace) + "/pods/" + url.PathEscape(pod)
}

func (p apiProject) workloadPath(namespace, kind, name string) string {
	return p.kubeNamespacePath(namespace) + "/workloads/" + url.PathEscape(strings.ToLower(kind)) + "/" + url.PathEscape(name)
}

// workloadLogsPath returns the path of a workload's logs' page, every
// pod's lines.
func (p apiProject) workloadLogsPath(namespace, kind, name string) string {
	return p.workloadPath(namespace, kind, name) + "/logs"
}

// hasWorkloadLogs reports whether the workload logs' page serves a
// workload of kind, as the tree writes it: one of workloadPathKinds.
func hasWorkloadLogs(kind string) bool {
	return slices.Contains(workloadPathKinds, strings.ToLower(kind))
}

// objectPath returns the path of an object's YAML page: its kind is
// Kind.group, or Kind for the core group, as the API names it.
func (p apiProject) objectPath(namespace, group, kind, name string) string {
	k := kind
	if group != "" {
		k += "." + group
	}
	return p.kubeNamespacePath(namespace) + "/objects/" + url.PathEscape(k) + "/" + url.PathEscape(name)
}

// namespaceKey is the namespace's key, which its disclosure keeps across
// the snapshots, and its anchor.
func namespaceKey(name string) string { return "ns-" + name }

// kubeTreeResult is a namespace's tree, or why it couldn't be read.
type kubeTreeResult struct {
	tree   *apiKubeTree
	failed *alert
}

// kubeData is a Kubernetes project's Cluster page: the cluster's health,
// its nodes, its namespaces, each with its tree, or why the cluster
// couldn't answer; and whether a snapshot has come, which the nodes'
// vitals wait for.
type kubeData struct {
	project      apiProject
	health       *apiKubeCluster
	nodes        []apiKubeNode
	metricsError *string
	namespaces   []apiKubeNamespace
	trees        []kubeTreeResult
	truncated    bool
	down         *alert
	snapshot     bool
	observed     observedView
	// at is when the page was rendered, which the pods' ages count from.
	at time.Time
	// What the viewer may see and do: link the nodes' servers and
	// workers, see the workers' vitals, link the resources, and open the
	// workloads' and pods' logs from their lines (UI-56).
	canServers, canWorkers, canResources, canLogs bool
}

// now is when the page was rendered, or the time now.
func (d kubeData) now() time.Time {
	if d.at.IsZero() {
		return time.Now()
	}
	return d.at
}

// workloadGroupOf returns the API group of a workload's kind: apps, or
// batch for a Job's and a CronJob's.
func workloadGroupOf(kind string) string {
	if kind == "Job" || kind == "CronJob" {
		return "batch"
	}
	return "apps"
}

// kubeDown returns the notice of a snapshot's cluster that can't answer,
// from its error, as clusterDown does for a view's.
func kubeDown(code, message string) *alert {
	if code == "worker_timeout" {
		return &alert{kind: noticeError, title: "The cluster didn't answer in time.", message: sentence(message)}
	}
	return &alert{kind: noticeError, title: "The cluster is unavailable.",
		message: sentence(message) + " Nothing is shown from before: every view is the cluster's live answer."}
}

// newKubeData returns a Kubernetes cluster's data without anything of the
// cluster yet: what v may see and do.
func newKubeData(v *viewer, proj apiProject) kubeData {
	return kubeData{project: proj, at: time.Now(), canServers: v.perms.canInProject("servers.read"),
		canWorkers: v.perms.canInProject("workers.read"), canResources: v.perms.canInProject("resources.read"),
		canLogs: v.perms.canInProject("logs.read")}
}

// kubeOfSnapshot returns what snap, a snapshot of the overview stream, says
// of the cluster, for v: its health, nodes and namespaces, without their
// trees, or the notice of why it can't answer.
func kubeOfSnapshot(v *viewer, proj apiProject, snap apiKubeSnapshot) kubeData {
	d := newKubeData(v, proj)
	d.snapshot = true
	if snap.Cluster.Status != "available" || snap.Cluster.Health == nil {
		code, message := "cluster_unavailable", "The cluster can't answer."
		if e := snap.Cluster.Error; e != nil {
			code, message = e.Code, e.Message
		}
		d.down = kubeDown(code, message)
		return d
	}
	d.health, d.nodes, d.metricsError, d.namespaces = snap.Cluster.Health, snap.Nodes, snap.MetricsError, snap.Namespaces
	d.observed = observedView{at: snap.ObservedAt, server: snap.Cluster.Health.Source.ServerName}
	return d
}

// loadKube returns the Kubernetes Cluster page's data, for v, from snap, a
// snapshot of the overview stream, or, without one, from the cluster's
// views: its health, nodes and namespaces; then each namespace's tree,
// concurrentCalls at a time. A cluster that can't answer is the notice of
// why; err is any other error.
func loadKube(v *viewer, proj apiProject, snap *apiKubeSnapshot) (kubeData, error) {
	d := newKubeData(v, proj)
	if snap != nil {
		if d = kubeOfSnapshot(v, proj, *snap); d.down != nil {
			return d, nil
		}
	} else {
		health, err := v.api.kubeCluster(proj.ID)
		var nodes apiKubeNodes
		var namespaces apiKubeNamespaceList
		if err == nil {
			if nodes, err = v.api.kubeNodes(proj.ID); err == nil {
				namespaces, err = v.api.kubeNamespaces(proj.ID)
			}
		}
		if err != nil {
			if d.down = clusterDown(err); d.down == nil {
				return d, err
			}
			return d, nil
		}
		d.health, d.nodes, d.metricsError, d.namespaces = &health, nodes.Items, nodes.MetricsError, namespaces.Items
		d.truncated = nodes.Truncated || namespaces.Truncated
		d.observed = observedOf(namespaces.apiObserved)
	}
	d.trees = make([]kubeTreeResult, len(d.namespaces))
	eachAtOnce(len(d.namespaces), func(i int) {
		t, err := v.api.kubeTree(proj.ID, d.namespaces[i].Name)
		switch {
		case err == nil:
			d.trees[i].tree = &t
		case clusterDown(err) != nil:
			d.trees[i].failed = clusterDown(err)
		default:
			a := alert{kind: noticeError, title: "The namespace couldn't be read."}
			if e, ok := asAPIError(err); ok {
				a.message, a.requestID = sentence(e.detail), e.requestID
			}
			d.trees[i].failed = &a
		}
	})
	return d, nil
}

// kubeNamespaceView is a namespace of the page, with its tree, or why it
// couldn't be read.
type kubeNamespaceView struct {
	ns   apiKubeNamespace
	tree kubeTreeResult
}

// namespaceViews returns the page's namespaces, the managed ones first,
// each in the cluster's order, which is by name.
func (d kubeData) namespaceViews() []kubeNamespaceView {
	views := make([]kubeNamespaceView, len(d.namespaces))
	for i, ns := range d.namespaces {
		views[i] = kubeNamespaceView{ns: ns}
		if i < len(d.trees) {
			views[i].tree = d.trees[i]
		}
	}
	slices.SortStableFunc(views, func(a, b kubeNamespaceView) int {
		switch {
		case a.ns.Managed == b.ns.Managed:
			return 0
		case a.ns.Managed:
			return -1
		}
		return 1
	})
	return views
}

// health is the namespace's one status, from its counts (UI-55), as
// healthOf names a stack's: ok when no pod is not ready, degraded when
// some are, down when none is ready, empty without workloads or pods; or
// "" from a worker that doesn't count them (older than K8S-07). A
// namespace that's terminating is that alone, which the summary shows in
// its place.
func (n kubeNamespaceView) health() string {
	ns := n.ns
	switch {
	case ns.Workloads == nil || ns.Pods == nil || ns.PodsNotReady == nil:
		return ""
	case *ns.Workloads == 0 && *ns.Pods == 0:
		return "empty"
	case *ns.PodsNotReady == 0:
		return "ok"
	case *ns.PodsNotReady >= *ns.Pods:
		return "down"
	}
	return "degraded"
}

// workloadCount is how many workloads the namespace has: its count, or,
// from a worker that doesn't count, its tree's.
func (n kubeNamespaceView) workloadCount() int {
	if n.ns.Workloads != nil {
		return *n.ns.Workloads
	}
	if t := n.tree.tree; t != nil {
		return len(t.Workloads)
	}
	return 0
}

// podCounts are how many pods the namespace has, and how many of them
// aren't ready, but those that succeeded: its counts, or, from a worker
// that doesn't count, its tree's.
func (n kubeNamespaceView) podCounts() (pods, notReady int) {
	if n.ns.Pods != nil && n.ns.PodsNotReady != nil {
		return *n.ns.Pods, *n.ns.PodsNotReady
	}
	t := n.tree.tree
	if t == nil {
		return 0, 0
	}
	count := func(ps []apiKubePod) {
		for _, p := range ps {
			pods++
			if p.Phase != "Succeeded" && p.Ready < p.Containers {
				notReady++
			}
		}
	}
	count(t.Standalone)
	for _, w := range t.Workloads {
		count(w.Pods)
		for _, j := range w.Jobs {
			count(j.Pods)
		}
	}
	return pods, notReady
}

// resources returns the project's resources that manage objects in the
// namespace, by the tree's labels, each once, by name, a deleted one last.
func (t apiKubeTree) resources() []apiKubeResourceRef {
	var refs []apiKubeResourceRef
	add := func(r *apiKubeResourceRef) {
		if r != nil && !slices.ContainsFunc(refs, func(o apiKubeResourceRef) bool { return o.ID == r.ID }) {
			refs = append(refs, *r)
		}
	}
	for _, w := range t.Workloads {
		add(w.Resource)
		for _, j := range w.Jobs {
			add(j.Resource)
		}
	}
	for _, s := range t.Services {
		add(s.Resource)
	}
	for _, in := range t.Ingresses {
		add(in.Resource)
	}
	for _, o := range t.Objects {
		add(o.Resource)
	}
	for _, p := range t.Standalone {
		add(p.Resource)
	}
	slices.SortStableFunc(refs, func(a, b apiKubeResourceRef) int {
		switch {
		case a.Name == nil && b.Name == nil:
			return strings.Compare(a.ID, b.ID)
		case a.Name == nil:
			return 1
		case b.Name == nil:
			return -1
		}
		return strings.Compare(*a.Name, *b.Name)
	})
	return refs
}

// leftOut says what a truncated tree left out: the pods that the
// namespace counts beyond those that the tree shows, when it says.
func (n kubeNamespaceView) leftOut() string {
	t := n.tree.tree
	msg := "The namespace's answer reached its limit, past 2,000 pods, 5,000 objects or a message's size: some are left out."
	if n.ns.Pods == nil {
		return msg
	}
	shown := len(t.Standalone)
	for _, w := range t.Workloads {
		shown += len(w.Pods)
		for _, j := range w.Jobs {
			shown += len(j.Pods)
		}
	}
	if missing := *n.ns.Pods - shown; missing > 0 {
		msg += " It has " + plural(shown, "pod", "pods") + " of " + strconv.Itoa(*n.ns.Pods) + ": " +
			plural(missing, "pod is", "pods are") + " left out."
	}
	return msg
}

// unlistedSummary says how many kinds the workers couldn't list, which a
// disclosure lists, each with why.
func unlistedSummary(n int) string {
	return "The workers couldn't list " + plural(n, "kind", "kinds") + ", so Other objects may lack some: why"
}

// workloadKindOrder are the kinds of workloads, in the order that a
// namespace's workloads table has them.
var workloadKindOrder = []string{"Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "CronJob"}

// sortedWorkloads returns the tree's workloads, by kind, in workloadKindOrder's
// order, then another kind's, by its name, and then by name.
func (t apiKubeTree) sortedWorkloads() []apiKubeWorkload {
	rank := func(kind string) int {
		if i := slices.Index(workloadKindOrder, kind); i >= 0 {
			return i
		}
		return len(workloadKindOrder)
	}
	ws := slices.Clone(t.Workloads)
	slices.SortStableFunc(ws, func(a, b apiKubeWorkload) int {
		return cmp.Or(cmp.Compare(rank(a.Kind), rank(b.Kind)), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name))
	})
	return ws
}

// sortedObjects returns the tree's other objects, by kind, then by name.
func (t apiKubeTree) sortedObjects() []apiKubeObjectRef {
	os := slices.Clone(t.Objects)
	slices.SortStableFunc(os, func(a, b apiKubeObjectRef) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name))
	})
	return os
}

// podStatus returns how a pod's phase shows, by whether its containers
// are all ready: Running, Running but not ready, Pending, Succeeded,
// Failed or Unknown.
func podStatus(phase string, ready, containers int) (status, string) {
	switch phase {
	case "Running":
		if ready < containers {
			return statusWarning, "Running, not ready"
		}
		return statusSuccess, "Running"
	case "Pending":
		return statusPending, "Pending"
	case "Succeeded":
		return statusInactive, "Succeeded"
	case "Failed":
		return statusFailed, "Failed"
	}
	return statusWarning, cmp.Or(phase, "Unknown")
}

// statusOf returns how the pod shows: why it isn't ready, when the tree
// says, such as ImagePullBackOff, or else its phase.
func (p apiKubePod) statusOf() (status, string) {
	if p.Reason != nil && *p.Reason != "" && p.Phase != "Succeeded" {
		return reasonStatus(*p.Reason)
	}
	return podStatus(p.Phase, p.Ready, p.Containers)
}

// reasonStatus returns how a pod's or a container's reason for not being
// ready shows: under way for one that starts, such as ContainerCreating,
// failed for the others, such as CrashLoopBackOff.
func reasonStatus(reason string) (status, string) {
	switch reason {
	case "ContainerCreating", "PodInitializing", "Pending":
		return statusPending, reason
	case "Completed":
		return statusInactive, reason
	}
	return statusFailed, reason
}

// readyRatio says how many of the pod's containers are ready, as a Pods
// table's Ready: "1/1".
func (p apiKubePod) readyRatio() string {
	return strconv.Itoa(p.Ready) + "/" + strconv.Itoa(p.Containers)
}

// readyText says how many of the workload's pods are ready, of how many
// it wants: "3/3 ready"; a CronJob's active Jobs.
func (w apiKubeWorkload) readyText() string {
	if w.Kind == "CronJob" {
		return plural(w.Ready, "active Job", "active Jobs")
	}
	return strconv.Itoa(w.Ready) + "/" + strconv.Itoa(w.Desired) + " ready"
}

// podsText is a workload's Pods in a namespace's workloads table (UI-55):
// ready of desired, "3 of 3"; a Job's completions, "1 of 1 completed"; a
// CronJob's active Jobs.
func (w apiKubeWorkload) podsText() string {
	if w.Kind == "Job" {
		return w.podsCount() + " completed"
	}
	return w.podsCount()
}

// podsCount is podsText but a Job's "completed", which the workloads
// table lets wrap below its count, so that the table fits a 1280px screen
// (UI-57).
func (w apiKubeWorkload) podsCount() string {
	if w.Kind == "CronJob" {
		return plural(w.Ready, "active Job", "active Jobs")
	}
	return strconv.Itoa(w.Ready) + " of " + strconv.Itoa(w.Desired)
}

// health is a workload's status in a namespace's workloads table, in a
// Swarm service's words (healthOf, UI-55): job for a Job and a CronJob,
// scaled_to_zero, ok with all its pods ready, down with none, else
// degraded.
func (w apiKubeWorkload) health() string {
	switch {
	case w.Kind == "CronJob" || w.Kind == "Job":
		return "job"
	case w.Desired == 0:
		return "scaled_to_zero"
	case w.Ready >= w.Desired:
		return "ok"
	case w.Ready == 0:
		return "down"
	}
	return "degraded"
}

// notReadyReason is why the workload's first pod that isn't ready isn't,
// a CronJob's Jobs' pods' too, such as CrashLoopBackOff, or "".
func (w apiKubeWorkload) notReadyReason() string {
	for _, p := range w.Pods {
		if p.Reason != nil && *p.Reason != "" && p.Phase != "Succeeded" {
			return *p.Reason
		}
	}
	for _, j := range w.Jobs {
		if r := j.notReadyReason(); r != "" {
			return r
		}
	}
	return ""
}

// jobStatus returns how a CronJob's Job shows in its drawer's Jobs table:
// Complete or Failed, by its condition, else Running.
func (w apiKubeWorkload) jobStatus() (status, string) {
	for _, c := range w.Conditions {
		switch {
		case c.Status != "True":
		case c.Type == "Failed":
			return statusFailed, "Failed"
		case c.Type == "Complete":
			return statusSuccess, "Complete"
		}
	}
	return statusPending, "Running"
}

// statusOf returns how the workload's pods show: all ready, some, or none.
func (w apiKubeWorkload) statusOf() (status, string) {
	switch {
	case w.Kind == "CronJob" || w.Kind == "Job":
		return statusInactive, w.readyText()
	case w.Desired == 0:
		return statusInactive, "Scaled to zero"
	case w.Ready >= w.Desired:
		return statusSuccess, w.readyText()
	case w.Ready == 0:
		return statusFailed, w.readyText()
	}
	return statusWarning, w.readyText()
}

// refreshable reports whether the workload is one that Pull latest image
// and a webhook update: a Deployment, StatefulSet or DaemonSet that a
// resource of the project deployed (K8S-09).
func (w apiKubeWorkload) refreshable() bool {
	return w.Resource != nil && (w.Kind == "Deployment" || w.Kind == "StatefulSet" || w.Kind == "DaemonSet")
}

// portTexts says a Service's ports, one each, as its table's Ports
// column has them, a line each: "80/TCP → 8080".
func (s apiKubeService) portTexts() []string {
	parts := make([]string, 0, len(s.Ports))
	for _, p := range s.Ports {
		t := strconv.Itoa(p.Port) + "/" + p.Protocol
		if p.TargetPort != "" && p.TargetPort != strconv.Itoa(p.Port) {
			t += " → " + p.TargetPort
		}
		if p.NodePort != nil {
			t += ", node port " + strconv.Itoa(*p.NodePort)
		}
		parts = append(parts, t)
	}
	return parts
}

// defaultClusterDomain is Kubernetes' default DNS domain, which a tree
// without the cluster's has (UI-54): a worker older than UI-54's, or one
// that can't read CoreDNS's configuration.
const defaultClusterDomain = "cluster.local"

// clusterDomain returns the cluster's DNS domain, or defaultClusterDomain
// when the tree hasn't it.
func (t apiKubeTree) clusterDomain() string {
	if t.ClusterDomain == nil || *t.ClusterDomain == "" {
		return defaultClusterDomain
	}
	return *t.ClusterDomain
}

// clusterIP returns the Service's cluster IP, or "" when it has none: a
// headless Service's is None, and an ExternalName's empty.
func (s apiKubeService) clusterIP() string {
	if s.ClusterIP == "None" {
		return ""
	}
	return s.ClusterIP
}

// dnsNames returns the Service's names in the cluster,
// <service>.<namespace>.svc.<domain>, one with each of its ports, which an
// app in the cluster dials, or the name alone without ports (UI-54). A
// headless Service's name resolves to its pods' IPs, which kube-proxy
// doesn't translate, so its ports are their target ports, where they're
// numbers.
func (t apiKubeTree) dnsNames(s apiKubeService) []string {
	name := s.Name + "." + t.Namespace + ".svc." + t.clusterDomain()
	if len(s.Ports) == 0 {
		return []string{name}
	}
	names := make([]string, 0, len(s.Ports))
	for _, p := range s.Ports {
		port := strconv.Itoa(p.Port)
		if _, err := strconv.Atoi(p.TargetPort); err == nil && s.ClusterIP == "None" {
			port = p.TargetPort
		}
		if n := name + ":" + port; !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// serviceAddressID returns the element ID of a Service's address in a
// namespace's tree: what is "ip" for its cluster IP, or "dns-N" for its
// Nth DNS name.
func serviceAddressID(namespace, service, what string) string {
	return namespaceKey(namespace) + "-svc-" + service + "-" + what
}

// podIPID returns the element ID of a pod's IP in a list of pods whose
// IDs start with prefix: a namespace's key in its tree, workload in a
// workload's drawer.
func podIPID(prefix, pod string) string { return prefix + "-pod-" + pod + "-ip" }

// resourceLabel names the resource that manages an object, or says that
// it's gone from the project.
func resourceLabel(r *apiKubeResourceRef) string {
	if r.Name == nil {
		return "A deleted resource"
	}
	return *r.Name
}

// age says how long ago t was, as kubectl does: "4d", "3h", "12m", "40s".
func age(t time.Time, now time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return "—"
	case d < time.Minute:
		return strconv.Itoa(max(0, int(d.Seconds()))) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

// healthNodes says how many of the nodes are ready, of how many, and the
// status that shows it.
func (k apiKubeCluster) healthNodes() (status, string) {
	if k.Nodes == nil {
		return statusWarning, "Unknown"
	}
	text := strconv.Itoa(k.Nodes.Ready) + " of " + plural(k.Nodes.Total, "node", "nodes") + " ready"
	if k.Nodes.Ready < k.Nodes.Total {
		return statusWarning, text
	}
	return statusSuccess, text
}

// checkStatus returns how a check of the API server's shows: Healthy,
// Failing, Not readable, when the API server refused the workers the
// check, which says nothing of what it checks, or Not reported.
func checkStatus(c *apiKubeCheck) (status, string) {
	switch {
	case c == nil:
		return statusInactive, "Not reported"
	case c.OK:
		return statusSuccess, "Healthy"
	case checkForbidden(c):
		return statusWarning, "Not readable"
	}
	return statusFailed, "Failing"
}

// checkForbidden reports whether the API server refused the workers the
// check: its answer, the message, is a 403's.
func checkForbidden(c *apiKubeCheck) bool {
	return c != nil && !c.OK && c.Message != nil && strings.Contains(strings.ToLower(*c.Message), "forbidden")
}

// checkMessage is why a check failed, as a sentence, or "".
func checkMessage(c *apiKubeCheck) string {
	switch {
	case c == nil || c.OK || c.Message == nil:
		return ""
	case checkForbidden(c):
		return "The workers' role doesn't allow this check, so the cluster's answer can't say. Run k3s-cluster again, " +
			"or labctl cluster connect again, which give it the rule."
	}
	return sentence(*c.Message)
}

// readyStatus returns how a node's Ready condition shows: Ready, or
// NotReady, as kubectl says for False and Unknown alike.
func readyStatus(ready string) (status, string) {
	if ready == "True" {
		return statusSuccess, "Ready"
	}
	return statusFailed, "NotReady"
}

// kubeNodeCard is a node's card of a Kubernetes Cluster page.
type kubeNodeCard struct {
	project      apiProject
	node         apiKubeNode
	metricsError *string
	snapshot     bool
	showsVitals  bool
	canServers   bool
	canWorkers   bool
}

// nodeCards returns the cards of the page's nodes, in the cluster's order.
func (d kubeData) nodeCards() []kubeNodeCard {
	cards := make([]kubeNodeCard, len(d.nodes))
	for i, n := range d.nodes {
		cards[i] = kubeNodeCard{project: d.project, node: n, metricsError: d.metricsError, snapshot: d.snapshot,
			showsVitals: d.canWorkers, canServers: d.canServers, canWorkers: d.canWorkers}
	}
	return cards
}

// resourcesView returns the Resources section of a Kubernetes project's
// Cluster page (UI-55), as a Swarm project's (resourceTotals): the totals
// of what the node cards below show, each node with its one block of
// metrics (#224), its worker's vitals, for those who may read the
// workers, or else metrics-server's; storage from the workers alone, once
// per device (#216). Without any metrics, why, in their place.
func (d kubeData) resourcesView() (*resources, string) {
	var t resourceTotals
	for _, c := range d.nodeCards() {
		switch _, source := c.usage(); source {
		case fromWorker:
			t.addVitals(*c.node.Vitals)
		case fromMetricsServer:
			t.reporting++
			m := c.node.Metrics
			if cores := parseCPU(c.node.Capacity["cpu"]); cores > 0 {
				t.addCPU(float64(m.CPUMillicores)/(cores*10), cores)
			}
			t.addMemory(m.MemoryBytes, parseBytes(c.node.Capacity["memory"]))
		}
	}
	if t.reporting == 0 {
		return nil, d.noResources()
	}
	return t.resources(d.resourcesNote(t)), ""
}

// resourcesNote says what a Kubernetes cluster's resources cover: each
// node's metrics, "1 of 2 nodes" when that's not all of them, and the
// filesystems of the nodes whose workers report them, or, for those who
// may read the workers, why there's no storage.
func (d kubeData) resourcesNote(t resourceTotals) string {
	s := "Over each node's metrics: its worker's vitals, or else metrics-server's figures"
	if !d.canWorkers {
		s = "Over metrics-server's figures for each node"
	}
	if t.reporting != len(d.nodes) {
		s += ": " + strconv.Itoa(t.reporting) + " of " + plural(len(d.nodes), "node", "nodes")
	}
	s += "."
	switch {
	case t.filesystems > 0:
		s += " Storage counts the filesystems that the nodes' workers report, once per device: each one's root, " +
			"and its disks under /mnt, /media and /srv"
		if t.storages != len(d.nodes) {
			s += ", on " + strconv.Itoa(t.storages) + " of " + plural(len(d.nodes), "node", "nodes")
		}
		s += "."
	case d.canWorkers && !d.snapshot:
		s += " Only the nodes' workers report storage, which comes with the first snapshot, within 5 seconds."
	case d.canWorkers:
		s += " Only the nodes' workers report storage, and none has."
	}
	return s
}

// noResources says why the cluster's resources have no figures: no
// nodes, or neither metrics-server nor, for those who may read the
// workers, a worker has any.
func (d kubeData) noResources() string {
	if len(d.nodes) == 0 {
		return "The cluster has no nodes."
	}
	why := "No node has metrics. metrics-server has no figures for the nodes yet."
	if d.metricsError != nil {
		why = "No node has metrics. " + sentence(*d.metricsError)
	}
	switch {
	case d.canWorkers && !d.snapshot:
		why += " The workers' vitals come with the first snapshot, within 5 seconds."
	case d.canWorkers:
		why += " No node's worker has reported its vitals."
	}
	return why
}

// id is the card's element ID.
func (c kubeNodeCard) id() string { return "kube-node-" + c.node.Name }

// role is the node's role: Control plane, or Agent.
func (c kubeNodeCard) role() string {
	if slices.Contains(c.node.Roles, "control-plane") || slices.Contains(c.node.Roles, "master") {
		return "Control plane"
	}
	return "Agent"
}

// badConditions are the node conditions that are a problem when they're
// True; another, such as k3s's EtcdIsVoter, only informs.
var badConditions = []string{"MemoryPressure", "DiskPressure", "PIDPressure", "NetworkUnavailable"}

// conditionNotes are the node's conditions that aren't as they should be:
// Ready that isn't True, and a pressure that is, each with its message;
// and whether it's cordoned.
func (c kubeNodeCard) conditionNotes() []conditionNote {
	var notes []conditionNote
	for _, cond := range c.node.Conditions {
		bad := cond.Type == "Ready" && cond.Status != "True" || slices.Contains(badConditions, cond.Type) && cond.Status == "True"
		if !bad {
			continue
		}
		n := conditionNote{label: cond.Type}
		if cond.Message != nil {
			n.message = sentence(*cond.Message)
		}
		if cond.Type == "Ready" {
			_, n.label = readyStatus(cond.Status)
			n.message = strings.TrimSpace("Its Ready condition is " + cond.Status + ". " + n.message)
		}
		notes = append(notes, n)
	}
	if c.node.Unschedulable {
		notes = append(notes, conditionNote{label: "Cordoned", message: "No new pods are scheduled on it."})
	}
	return notes
}

// conditionNote is a condition that shows on a node's card: its label,
// and its message.
type conditionNote struct {
	label, message string
}

// ready reports whether the node's Ready condition is True.
func (c kubeNodeCard) ready() bool {
	return slices.ContainsFunc(c.node.Conditions, func(cond apiKubeCondition) bool {
		return cond.Type == "Ready" && cond.Status == "True"
	})
}

// The sources of a node card's metrics (#224).
const (
	fromWorker        = "From the worker"
	fromMetricsServer = "From metrics-server"
)

// usage returns the node's one block of metrics, and its source: its
// worker's CPU and memory, and a bar for each filesystem (#216), for those
// who may read the workers, once the worker reports them; or else
// metrics-server's CPU and memory, which has no storage; or nil when
// neither has them.
func (c kubeNodeCard) usage() ([]usage, string) {
	if c.showsVitals && c.vitalsReason() == "" {
		return c.bars(), fromWorker
	}
	if m := c.metrics(); len(m) > 0 {
		return m, fromMetricsServer
	}
	return nil, ""
}

// noStorageReason says why the card has no storage, when its metrics are
// metrics-server's, which has none, for those who may read the workers:
// why the worker's are missing (#216); "" otherwise.
func (c kubeNodeCard) noStorageReason() string {
	if !c.showsVitals {
		return ""
	}
	why := c.vitalsReason()
	if why == "" {
		return ""
	}
	return "Only the node's worker reports storage. " + why
}

// noMetricsReason says why the node has no metrics: metrics-server's
// reason, and the worker's, for those who may read the workers.
func (c kubeNodeCard) noMetricsReason() string {
	why := c.metricsReason()
	if c.showsVitals {
		why += " " + c.vitalsReason()
	}
	return why
}

// kubeAddress is one of a node's Kubernetes addresses, as its card shows
// it.
type kubeAddress struct {
	label, address string
}

// addressLabels are the names of Kubernetes' types of node addresses.
var addressLabels = map[string]string{"InternalIP": "Internal IP", "ExternalIP": "External IP", "Hostname": "Hostname",
	"InternalDNS": "Internal DNS", "ExternalDNS": "External DNS"}

// addresses returns the node's Kubernetes addresses, each with its type,
// InternalIP first and the others in the node's order; a node of a worker
// older than #224's has its InternalIP alone.
func (c kubeNodeCard) addresses() []kubeAddress {
	if c.node.Addresses == nil {
		if c.node.InternalIP == "" {
			return nil
		}
		return []kubeAddress{{label: addressLabels["InternalIP"], address: c.node.InternalIP}}
	}
	out := make([]kubeAddress, 0, len(c.node.Addresses))
	for _, internal := range []bool{true, false} {
		for _, a := range c.node.Addresses {
			if (a.Type == "InternalIP") == internal {
				out = append(out, kubeAddress{label: cmp.Or(addressLabels[a.Type], a.Type), address: a.Address})
			}
		}
	}
	return out
}

// interfaces returns the node's host's interfaces, from its worker's
// vitals, host ones first and the others apart, for those who may read
// the workers: nil without them.
func (c kubeNodeCard) interfaces() (host, others []apiInterface) {
	if !c.showsVitals || c.node.Vitals == nil {
		return nil, nil
	}
	return splitInterfaces(c.node.Vitals.Interfaces)
}

// hasAddresses reports whether the card has any address to show.
func (c kubeNodeCard) hasAddresses() bool {
	host, others := c.interfaces()
	return len(c.addresses()) > 0 || len(c.node.PodCIDRs) > 0 || len(host) > 0 || len(others) > 0
}

// metrics returns metrics-server's CPU and memory of the node, as usage
// bars of its capacity, or nil without them.
func (c kubeNodeCard) metrics() []usage {
	m := c.node.Metrics
	if m == nil {
		return nil
	}
	cores := parseCPU(c.node.Capacity["cpu"])
	cpu := usage{id: c.id() + "-metrics-cpu", label: "CPU", total: 1000}
	if cores > 0 {
		cpu.used = uint64(math.Round(float64(m.CPUMillicores) / (cores * 1000) * 1000))
	}
	cpu.textOverride = strconv.FormatInt(m.CPUMillicores, 10) + "m of " + strconv.FormatFloat(cores, 'f', -1, 64) + " cores (" +
		formatPercent(cpu.percent()) + ")"
	mem := usage{id: c.id() + "-metrics-memory", label: "Memory", used: m.MemoryBytes, total: parseBytes(c.node.Capacity["memory"])}
	return []usage{cpu, mem}
}

// metricsReason says why the node has no metrics: metrics-server's error,
// or that it has none.
func (c kubeNodeCard) metricsReason() string {
	if c.metricsError != nil {
		return sentence(*c.metricsError)
	}
	return "metrics-server has no figures for the node yet."
}

// vitalsReason says why the card has no vitals, or "" when it has.
func (c kubeNodeCard) vitalsReason() string {
	switch {
	case c.node.NoVitals != nil:
		return sentence(*c.node.NoVitals)
	case c.node.Server == nil:
		return "The node is none of the project's servers, so it has no worker."
	case c.node.Worker == nil:
		return "The node's server has no worker."
	case !c.snapshot:
		return waitingForSnapshot
	case !c.node.Worker.Connected:
		return "The worker isn't connected."
	case c.node.Vitals == nil:
		return "The worker hasn't reported its vitals yet."
	}
	return ""
}

// bars returns the node's worker's CPU and memory bars, and its
// filesystems'.
func (c kubeNodeCard) bars() []usage { return vitalBars(c.id(), *c.node.Vitals) }

// parseCPU returns a quantity of CPU, as Kubernetes writes it, "4" or
// "3500m", in cores, or 0 when it isn't one.
func parseCPU(q string) float64 {
	if m, ok := strings.CutSuffix(q, "m"); ok {
		n, err := strconv.ParseFloat(m, 64)
		if err != nil {
			return 0
		}
		return n / 1000
	}
	n, err := strconv.ParseFloat(q, 64)
	if err != nil {
		return 0
	}
	return n
}

// quantitySuffixes are the suffixes of Kubernetes' quantities of bytes,
// the binary ones first.
var quantitySuffixes = []struct {
	suffix string
	factor float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50},
	{"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15},
}

// parseBytes returns a quantity of bytes, as Kubernetes writes it, such as
// "8Gi", "8148512Ki" or "8000000000", or 0 when it isn't one.
func parseBytes(q string) uint64 {
	for _, s := range quantitySuffixes {
		if n, ok := strings.CutSuffix(q, s.suffix); ok {
			f, err := strconv.ParseFloat(n, 64)
			if err != nil || f < 0 {
				return 0
			}
			return uint64(f * s.factor)
		}
	}
	f, err := strconv.ParseFloat(q, 64)
	if err != nil || f < 0 {
		return 0
	}
	return uint64(f)
}

// workloadTitle names a workload: "Deployment whoami".
func workloadTitle(kind, name string) string { return kind + " " + name }

// kubeKindLabel returns a workload's kind as Kubernetes writes it, from
// the API's lower-case one: deployment is Deployment.
func kubeKindLabel(kind string) string {
	for _, k := range workloadKindOrder {
		if strings.EqualFold(k, kind) {
			return k
		}
	}
	return kind
}

// decodeKubeSnapshot returns the snapshot of an event's data, or false
// when it isn't a Kubernetes project's.
func decodeKubeSnapshot(data []byte) (apiKubeSnapshot, bool) {
	var snap apiKubeSnapshot
	if json.Unmarshal(data, &snap) != nil || snap.ClusterType != clusterKubernetes {
		return snap, false
	}
	return snap, true
}
