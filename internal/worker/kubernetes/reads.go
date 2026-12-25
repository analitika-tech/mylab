package kubernetes

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/yaml"

	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// Commands returns the commands that the driver serves while it's active:
// the reads, k8s.logs, k8s.exec, the namespaces' creation and deletion,
// the resources' deploys, and the workloads' refreshes and restarts.
func (d *Driver) Commands() []driver.Command {
	return append([]driver.Command{
		query(d, protocol.K8sClusterHealth, d.clusterHealth),
		query(d, protocol.K8sListNodes, d.listNodes),
		query(d, protocol.K8sListNamespaces, d.listNamespaces),
		query(d, protocol.K8sNamespaceTree, d.namespaceTree),
		query(d, protocol.K8sGetPod, d.getPod),
		query(d, protocol.K8sGetObject, d.getObject),
		{Name: protocol.CmdK8sLogs, Register: func(m *mux.Mux) { mux.HandleStream(m, protocol.K8sLogs, d.logs) }},
		{Name: protocol.CmdK8sWorkloadLogs, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.K8sWorkloadLogs, d.workloadLogs)
		}},
		{Name: protocol.CmdK8sExec, Register: func(m *mux.Mux) { mux.HandleStream(m, protocol.K8sExec, d.exec) }},
	}, append(append(d.namespaceCommands(), d.deployCommands()...), d.refreshCommand(), d.restartCommand())...)
}

// reader is what a read needs: the clients, the synced caches, the cache
// of the other objects, and the mask of messages.
type reader struct {
	c      *Clients
	cache  *cache
	others *othersCache
	mask   *redact.Set
}

// query is the read c, whose handler h runs once the caches have synced;
// it logs the command's name and duration, never its result, and maps
// Kubernetes' errors.
func query[Req, Resp any](d *Driver, c protocol.Unary[Req, Resp], h func(context.Context, Req, reader) (Resp, error)) driver.Command {
	return driver.Command{Name: c.Name, Register: func(m *mux.Mux) {
		mux.Handle(m, c, func(ctx context.Context, req Req) (Resp, error) {
			start := time.Now()
			defer func() { d.opts.Log.Debug("served a query", "cmd", c.Name, "duration", time.Since(start).String()) }()
			var zero Resp
			clients, cache, others, mask, err := d.current()
			if err != nil {
				return zero, err
			}
			if err := cache.ready(); err != nil {
				return zero, err
			}
			ctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
			defer cancel()
			resp, err := h(ctx, req, reader{c: clients, cache: cache, others: others, mask: mask})
			if err != nil {
				return zero, apiError(err, mask, "")
			}
			return resp, nil
		})
	}}
}

// clusterHealth answers the cluster's health: the server's version, the
// API server's /readyz and its etcd check, the nodes' counts by condition,
// and the control-plane nodes, with their etcd members' health where k3s
// says it.
func (d *Driver) clusterHealth(ctx context.Context, _ protocol.Empty, r reader) (protocol.KubeClusterHealth, error) {
	d.mu.Lock()
	v := d.version
	d.mu.Unlock()
	out := protocol.KubeClusterHealth{ServerVersion: v, VersionSupported: Supported(v),
		ControlPlane: []protocol.KubeControlPlaneNode{}}
	out.Ready = check(ctx, r, "/readyz")
	if etcd := check(ctx, r, "/readyz/etcd"); etcd.Message != notFound {
		out.Etcd = &etcd
	}
	nodes, err := r.cache.nodes.List(everything)
	if err != nil {
		return out, err
	}
	sortByName(nodes)
	for _, n := range nodes {
		out.Nodes.Total++
		ready := conditionStatus(n.Status.Conditions, corev1.NodeReady)
		switch ready {
		case string(corev1.ConditionTrue):
			out.Nodes.Ready++
		case string(corev1.ConditionFalse):
			out.Nodes.NotReady++
		default:
			out.Nodes.Unknown++
		}
		for t, count := range map[corev1.NodeConditionType]*int{corev1.NodeMemoryPressure: &out.Nodes.MemoryPressure,
			corev1.NodeDiskPressure: &out.Nodes.DiskPressure, corev1.NodePIDPressure: &out.Nodes.PIDPressure} {
			if conditionStatus(n.Status.Conditions, t) == string(corev1.ConditionTrue) {
				*count++
			}
		}
		if n.Spec.Unschedulable {
			out.Nodes.Unschedulable++
		}
		if !isControlPlane(n.Labels) {
			continue
		}
		cp := protocol.KubeControlPlaneNode{Name: n.Name, Ready: ready, Roles: rolesOf(n.Labels),
			KubeletVersion: n.Status.NodeInfo.KubeletVersion}
		for _, c := range n.Status.Conditions {
			if c.Type == "EtcdIsVoter" {
				cp.Etcd = &protocol.KubeCheck{OK: c.Status == corev1.ConditionTrue, Message: c.Message}
			}
		}
		out.ControlPlane = append(out.ControlPlane, cp)
	}
	out.IngressClasses, out.StorageClasses = classes(ctx, r)
	return out, nil
}

// defaultClassAnnotations mark a cluster's default IngressClass and
// StorageClass, the beta one as older clusters wrote it.
var defaultClassAnnotations = []string{"ingressclass.kubernetes.io/is-default-class",
	"storageclass.kubernetes.io/is-default-class", "storageclass.beta.kubernetes.io/is-default-class"}

// classes returns the cluster's IngressClasses and StorageClasses, sorted
// by name, which a distribution brings, or not (K8S-11). A list that fails
// is empty: the health says what it can.
func classes(ctx context.Context, r reader) ([]protocol.KubeClass, []protocol.KubeClass) {
	isDefault := func(annotations map[string]string) bool {
		for _, a := range defaultClassAnnotations {
			if annotations[a] == "true" {
				return true
			}
		}
		return false
	}
	ingress, storage := []protocol.KubeClass{}, []protocol.KubeClass{}
	if l, err := r.c.Typed.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, c := range l.Items {
			ingress = append(ingress, protocol.KubeClass{Name: c.Name, Default: isDefault(c.Annotations)})
		}
	}
	if l, err := r.c.Typed.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, c := range l.Items {
			storage = append(storage, protocol.KubeClass{Name: c.Name, Default: isDefault(c.Annotations)})
		}
	}
	byName := func(a, b protocol.KubeClass) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(ingress, byName)
	slices.SortFunc(storage, byName)
	return ingress, storage
}

// notFound is check's message for a path that the API server doesn't
// have.
const notFound = "not found"

// ForbiddenCheck is check's message for a health path that the workers'
// role doesn't allow, a 401's or a 403's, and what to do (K8S-12): it says
// nothing of what the path checks. It keeps the word forbidden, which the
// web UI looks for.
func ForbiddenCheck(path string) string {
	return "forbidden: the workers' role doesn't allow " + path +
		": run k3s-cluster again, or labctl cluster connect again, which give it the rule"
}

// check asks the API server one of its health paths.
func check(ctx context.Context, r reader, path string) protocol.KubeCheck {
	status, body, err := r.c.Get(ctx, path)
	switch {
	case err != nil:
		return protocol.KubeCheck{Message: r.mask.MaskString(err.Error())}
	case status == http.StatusOK:
		return protocol.KubeCheck{OK: true}
	case status == http.StatusNotFound:
		return protocol.KubeCheck{Message: notFound}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return protocol.KubeCheck{Message: ForbiddenCheck(path)}
	default:
		msg := strings.TrimSpace(string(body))
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		return protocol.KubeCheck{Message: cmp.Or(r.mask.MaskString(msg), fmt.Sprintf("HTTP %d", status))}
	}
}

// listNodes lists the nodes, with metrics-server's usage when it answers.
func (d *Driver) listNodes(ctx context.Context, _ protocol.Empty, r reader) (protocol.KubeNodeList, error) {
	nodes, err := r.cache.nodes.List(everything)
	if err != nil {
		return protocol.KubeNodeList{}, err
	}
	sortByName(nodes)
	usage := map[string]*protocol.KubeNodeMetrics{}
	out := protocol.KubeNodeList{}
	mctx, cancel := context.WithTimeout(ctx, readyTimeout)
	metrics, err := r.c.Metrics.MetricsV1beta1().NodeMetricses().List(mctx, metav1.ListOptions{})
	cancel()
	if err != nil {
		out.MetricsError = "metrics-server doesn't answer: " + r.mask.MaskString(err.Error())
	} else {
		for _, m := range metrics.Items {
			usage[m.Name] = &protocol.KubeNodeMetrics{CPUMillicores: m.Usage.Cpu().MilliValue(),
				MemoryBytes: m.Usage.Memory().Value()}
		}
	}
	items := make([]protocol.KubeNode, 0, len(nodes))
	for _, n := range nodes {
		node := protocol.KubeNode{
			Name: n.Name, CreatedAt: n.CreationTimestamp.UTC(), Labels: n.Labels, Roles: rolesOf(n.Labels),
			Conditions: nodeConditions(n.Status.Conditions), Unschedulable: n.Spec.Unschedulable,
			KubeletVersion: n.Status.NodeInfo.KubeletVersion, OSImage: n.Status.NodeInfo.OSImage,
			ContainerRuntime: n.Status.NodeInfo.ContainerRuntimeVersion,
			Capacity:         quantities(n.Status.Capacity), Allocatable: quantities(n.Status.Allocatable),
			Taints: []protocol.KubeTaint{}, Metrics: usage[n.Name],
			Addresses: make([]protocol.KubeNodeAddress, 0, len(n.Status.Addresses)), PodCIDRs: podCIDRs(n.Spec),
		}
		for _, a := range n.Status.Addresses {
			node.Addresses = append(node.Addresses, protocol.KubeNodeAddress{Type: string(a.Type), Address: a.Address})
			if a.Type == corev1.NodeInternalIP && node.InternalIP == "" {
				node.InternalIP = a.Address
			}
		}
		for _, t := range n.Spec.Taints {
			node.Taints = append(node.Taints, protocol.KubeTaint{Key: t.Key, Value: t.Value, Effect: string(t.Effect)})
		}
		items = append(items, node)
	}
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// podCIDRs returns a node's pods' ranges: podCIDRs, or else the older
// podCIDR, which holds the first of them; empty when it has none.
func podCIDRs(spec corev1.NodeSpec) []string {
	switch {
	case len(spec.PodCIDRs) > 0:
		return append([]string{}, spec.PodCIDRs...)
	case spec.PodCIDR != "":
		return []string{spec.PodCIDR}
	}
	return []string{}
}

// listNamespaces lists the namespaces.
func (d *Driver) listNamespaces(_ context.Context, _ protocol.Empty, r reader) (protocol.KubeNamespaceList, error) {
	nss, err := r.cache.namespaces.List(everything)
	if err != nil {
		return protocol.KubeNamespaceList{}, err
	}
	sortByName(nss)
	counts, err := namespaceCounts(r.cache)
	if err != nil {
		return protocol.KubeNamespaceList{}, err
	}
	items := make([]protocol.KubeNamespace, 0, len(nss))
	for _, ns := range nss {
		c := counts[ns.Name]
		items = append(items, protocol.KubeNamespace{Name: ns.Name, Phase: string(ns.Status.Phase), Labels: ns.Labels,
			CreatedAt: ns.CreationTimestamp.UTC(), Workloads: new(c.workloads), Pods: new(c.pods),
			PodsNotReady: new(c.notReady)})
	}
	out := protocol.KubeNamespaceList{}
	out.Items, out.Truncated = fit(items, d.opts.MaxMessageBytes)
	return out, nil
}

// getPod answers a pod: its containers, conditions, owners, and the
// namespace's events about it.
func (d *Driver) getPod(_ context.Context, req protocol.KubePodRequest, r reader) (protocol.KubePodDetail, error) {
	if err := checkNames(req.Namespace, req.Name, ""); err != nil {
		return protocol.KubePodDetail{}, err
	}
	p, err := r.cache.pods.Pods(req.Namespace).Get(req.Name)
	if err != nil {
		return protocol.KubePodDetail{}, apiError(err, r.mask, "pod "+req.Namespace+"/"+req.Name)
	}
	out := protocol.KubePodDetail{
		Namespace: p.Namespace, KubeMeta: metaOf(p), Labels: p.Labels, Phase: string(p.Status.Phase),
		Reason: p.Status.Reason, Message: p.Status.Message, Node: p.Spec.NodeName, IPs: []string{},
		Conditions: []protocol.KubeCondition{}, Owners: r.owners(p.Namespace, p.OwnerReferences),
		InitContainers: containers(p.Spec.InitContainers, p.Status.InitContainerStatuses),
		Containers:     containers(p.Spec.Containers, p.Status.ContainerStatuses),
		Events:         r.eventsAbout(p.Namespace, "Pod", p.Name, string(p.UID)),
	}
	for _, ip := range p.Status.PodIPs {
		out.IPs = append(out.IPs, ip.IP)
	}
	for _, c := range p.Status.Conditions {
		out.Conditions = append(out.Conditions, protocol.KubeCondition{Type: string(c.Type), Status: string(c.Status),
			Reason: c.Reason, Message: c.Message, LastTransitionTime: timeOf(c.LastTransitionTime)})
	}
	return out, nil
}

// containers returns a pod's containers, with their statuses.
func containers(specs []corev1.Container, statuses []corev1.ContainerStatus) []protocol.KubeContainer {
	out := make([]protocol.KubeContainer, 0, len(specs))
	for _, c := range specs {
		kc := protocol.KubeContainer{Name: c.Name, Image: c.Image, State: "waiting"}
		for _, s := range statuses {
			if s.Name != c.Name {
				continue
			}
			kc.ImageID, kc.Ready, kc.Restarts = s.ImageID, s.Ready, s.RestartCount
			switch {
			case s.State.Running != nil:
				kc.State, kc.StartedAt = "running", timeOf(s.State.Running.StartedAt)
			case s.State.Terminated != nil:
				kc.State, kc.StateReason = "terminated", s.State.Terminated.Reason
				kc.StartedAt = timeOf(s.State.Terminated.StartedAt)
			case s.State.Waiting != nil:
				kc.StateReason = s.State.Waiting.Reason
			}
			if t := s.LastTerminationState.Terminated; t != nil {
				kc.LastTermination = &protocol.KubeTermination{Reason: t.Reason, ExitCode: t.ExitCode,
					FinishedAt: timeOf(t.FinishedAt)}
			}
		}
		out = append(out, kc)
	}
	return out
}

// owners returns an object's chain of owners, the nearest first, as far as
// the caches know them: a ReplicaSet's Deployment, a Job's CronJob.
func (r reader) owners(namespace string, refs []metav1.OwnerReference) []protocol.KubeOwner {
	out := []protocol.KubeOwner{}
	for range 5 {
		ref := controllerOf(refs)
		if ref == nil {
			return out
		}
		out = append(out, protocol.KubeOwner{Kind: ref.Kind, Name: ref.Name})
		switch ref.Kind {
		case "ReplicaSet":
			rs, err := r.cache.replicaSets.ReplicaSets(namespace).Get(ref.Name)
			if err != nil {
				return out
			}
			refs = rs.OwnerReferences
		case "Job":
			j, err := r.cache.jobs.Jobs(namespace).Get(ref.Name)
			if err != nil {
				return out
			}
			refs = j.OwnerReferences
		default:
			return out
		}
	}
	return out
}

// controllerOf returns the owner that controls an object, or its first
// owner, or nil.
func controllerOf(refs []metav1.OwnerReference) *metav1.OwnerReference {
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	if len(refs) > 0 {
		return &refs[0]
	}
	return nil
}

// eventsAbout returns the namespace's events about an object, the latest
// last.
func (r reader) eventsAbout(namespace, kind, name, uid string) []protocol.KubeEvent {
	objs, _ := r.cache.eventIndex.ByIndex(byInvolved, namespace+"/"+kind+"/"+name)
	var events []*corev1.Event
	for _, o := range objs {
		if e, ok := o.(*corev1.Event); ok && (e.InvolvedObject.UID == "" || string(e.InvolvedObject.UID) == uid) {
			events = append(events, e)
		}
	}
	slices.SortFunc(events, func(a, b *corev1.Event) int { return eventTime(a).Compare(eventTime(b)) })
	out := make([]protocol.KubeEvent, 0, len(events))
	for _, e := range events {
		first, last := timeOf(e.FirstTimestamp), timeOf(e.LastTimestamp)
		if last == nil {
			last = microTimeOf(e.EventTime)
		}
		out = append(out, protocol.KubeEvent{Type: e.Type, Reason: e.Reason, Message: e.Message,
			Count: max(e.Count, 1), First: cmp.Or(first, last), Last: last, Source: cmp.Or(e.Source.Component, e.ReportingController)})
	}
	return out
}

// eventTime is when an event last happened.
func eventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

// getObject answers one object, as YAML without its managedFields: never
// a Secret.
func (d *Driver) getObject(ctx context.Context, req protocol.KubeObjectRequest, r reader) (protocol.KubeObject, error) {
	if req.Kind == "" || req.Name == "" {
		return protocol.KubeObject{}, protocol.Errorf(protocol.CodeBadRequest, "an object needs its kind and name")
	}
	if req.Namespace != "" {
		if err := checkNames(req.Namespace, "", ""); err != nil {
			return protocol.KubeObject{}, err
		}
	}
	if isSecret(req.Group, req.Kind) {
		return protocol.KubeObject{}, errSecret
	}
	gvk := schema.GroupVersionKind{Group: req.Group, Version: req.Version, Kind: req.Kind}
	mapping, err := r.mapping(gvk)
	if err != nil {
		return protocol.KubeObject{}, err
	}
	if mapping.Resource.Group == "" && mapping.Resource.Resource == "secrets" {
		return protocol.KubeObject{}, errSecret
	}
	res := r.c.Dynamic.Resource(mapping.Resource)
	what := strings.ToLower(req.Kind) + " " + req.Name
	var obj *unstructured.Unstructured
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		if req.Namespace == "" {
			return protocol.KubeObject{}, protocol.Errorf(protocol.CodeBadRequest, "a %s is in a namespace: name it", req.Kind)
		}
		what = strings.ToLower(req.Kind) + " " + req.Namespace + "/" + req.Name
		obj, err = res.Namespace(req.Namespace).Get(ctx, req.Name, metav1.GetOptions{})
	} else {
		obj, err = res.Get(ctx, req.Name, metav1.GetOptions{})
	}
	if err != nil {
		return protocol.KubeObject{}, apiError(err, r.mask, what)
	}
	obj.SetManagedFields(nil)
	raw, err := json.Marshal(obj.Object)
	if err != nil {
		return protocol.KubeObject{}, err
	}
	out, err := yaml.JSONToYAML(raw)
	if err != nil {
		return protocol.KubeObject{}, err
	}
	if len(out)*2 > d.opts.MaxMessageBytes-listMargin {
		return protocol.KubeObject{}, protocol.Errorf(protocol.CodeLimitExceeded, "the %s is %d bytes of YAML, more than "+
			"an answer holds", what, len(out))
	}
	return protocol.KubeObject{YAML: string(out)}, nil
}

// errSecret refuses a Secret: mylab never reads one.
var errSecret = protocol.Errorf(protocol.CodeBadRequest, "mylab never reads a Secret")

// isSecret reports whether a group and a kind are a Secret's.
func isSecret(group, kind string) bool {
	return group == "" && strings.EqualFold(kind, "Secret")
}

// mapping maps a kind to its resource, through discovery: a kind that it
// doesn't know refreshes discovery once.
func (r reader) mapping(gvk schema.GroupVersionKind) (*meta.RESTMapping, error) {
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(r.c.Discovery))
	m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if meta.IsNoMatchError(err) {
		return nil, protocol.Errorf(protocol.CodeNotFound, "the cluster serves no kind %s in %s", gvk.Kind,
			cmp.Or(gvk.GroupVersion().String(), "v1"))
	}
	if err != nil {
		return nil, apiError(err, r.mask, "")
	}
	return m, nil
}

// ownNode returns the node whose label mylab.server_id is the worker's
// server: from the caches once they've synced, or else from the API
// server.
func (d *Driver) ownNode(ctx context.Context, c *cache) *corev1.Node {
	if d.opts.ServerID == "" {
		return nil
	}
	sel := labels.SelectorFromSet(labels.Set{ServerLabel: d.opts.ServerID})
	if c.ready() == nil {
		nodes, err := c.nodes.List(sel)
		if err == nil && len(nodes) > 0 {
			sortByName(nodes)
			return nodes[0]
		}
		return nil
	}
	clients, _, _, _, err := d.current()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	list, err := clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: sel.String(), Limit: 1})
	if err != nil || len(list.Items) == 0 {
		return nil
	}
	return &list.Items[0]
}

// checkNames checks a namespace's, a pod's and a container's names, those
// that aren't empty, before anything reaches the API server.
func checkNames(namespace, pod, container string) error {
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		return protocol.Errorf(protocol.CodeBadRequest, "the namespace %q isn't a namespace's name: %s", namespace, errs[0])
	}
	if pod != "" {
		if errs := validation.IsDNS1123Subdomain(pod); len(errs) > 0 {
			return protocol.Errorf(protocol.CodeBadRequest, "the pod %q isn't a pod's name: %s", pod, errs[0])
		}
	}
	if container != "" {
		if errs := validation.IsDNS1123Label(container); len(errs) > 0 {
			return protocol.Errorf(protocol.CodeBadRequest, "the container %q isn't a container's name: %s", container, errs[0])
		}
	}
	return nil
}

// metaOf returns an object's name, age, and mylab's labels.
func metaOf(o metav1.Object) protocol.KubeMeta {
	l := o.GetLabels()
	return protocol.KubeMeta{Name: o.GetName(), CreatedAt: o.GetCreationTimestamp().UTC(), ManagedBy: l[ManagedByLabel],
		ResourceID: l[ResourceLabel]}
}

// nodeConditions returns a node's conditions.
func nodeConditions(cs []corev1.NodeCondition) []protocol.KubeCondition {
	out := make([]protocol.KubeCondition, 0, len(cs))
	for _, c := range cs {
		out = append(out, protocol.KubeCondition{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason,
			Message: c.Message, LastTransitionTime: timeOf(c.LastTransitionTime)})
	}
	return out
}

// conditionStatus returns the status of a node's condition, or Unknown.
func conditionStatus(cs []corev1.NodeCondition, t corev1.NodeConditionType) string {
	for _, c := range cs {
		if c.Type == t {
			return string(c.Status)
		}
	}
	return string(corev1.ConditionUnknown)
}

// quantities returns resources as Kubernetes writes their quantities.
func quantities(l corev1.ResourceList) map[string]string {
	out := make(map[string]string, len(l))
	for k, v := range l {
		out[string(k)] = v.String()
	}
	return out
}

// timeOf returns the time in UTC, or nil for the zero time.
func timeOf(t metav1.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// microTimeOf returns the time in UTC, or nil for the zero time.
func microTimeOf(t metav1.MicroTime) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// sortByName sorts objects by their names.
func sortByName[T metav1.Object](objs []T) {
	slices.SortFunc(objs, func(a, b T) int { return strings.Compare(a.GetName(), b.GetName()) })
}

// nsCounts are a namespace's counts of workloads, pods, and pods that
// aren't ready.
type nsCounts struct {
	workloads, pods, notReady int
}

// namespaceCounts counts each namespace's workloads, as namespace_tree
// lists them, a Deployment's ReplicaSets and a CronJob's Jobs folded in,
// its pods, and its pods that aren't ready, but those that have succeeded,
// from the caches alone.
func namespaceCounts(c *cache) (map[string]nsCounts, error) {
	out := map[string]nsCounts{}
	add := func(ns string, f func(*nsCounts)) {
		n := out[ns]
		f(&n)
		out[ns] = n
	}
	deployments, err := c.deployments.List(everything)
	if err != nil {
		return nil, err
	}
	for _, d := range deployments {
		add(d.Namespace, func(n *nsCounts) { n.workloads++ })
	}
	rss, err := c.replicaSets.List(everything)
	if err != nil {
		return nil, err
	}
	for _, rs := range rss {
		if ref := controllerOf(rs.OwnerReferences); ref == nil || ref.Kind != "Deployment" {
			add(rs.Namespace, func(n *nsCounts) { n.workloads++ })
		}
	}
	sets, err := c.statefulSets.List(everything)
	if err != nil {
		return nil, err
	}
	for _, s := range sets {
		add(s.Namespace, func(n *nsCounts) { n.workloads++ })
	}
	dss, err := c.daemonSets.List(everything)
	if err != nil {
		return nil, err
	}
	for _, ds := range dss {
		add(ds.Namespace, func(n *nsCounts) { n.workloads++ })
	}
	cjs, err := c.cronJobs.List(everything)
	if err != nil {
		return nil, err
	}
	for _, cj := range cjs {
		add(cj.Namespace, func(n *nsCounts) { n.workloads++ })
	}
	jobs, err := c.jobs.List(everything)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if ref := controllerOf(j.OwnerReferences); ref == nil || ref.Kind != "CronJob" {
			add(j.Namespace, func(n *nsCounts) { n.workloads++ })
		}
	}
	pods, err := c.pods.List(everything)
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		ready := p.Status.Phase == corev1.PodSucceeded
		for _, cond := range p.Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		add(p.Namespace, func(n *nsCounts) {
			n.pods++
			if !ready {
				n.notReady++
			}
		})
	}
	return out, nil
}
