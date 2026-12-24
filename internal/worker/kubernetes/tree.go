package kubernetes

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"

	"github.com/analitika-tech/myLab/protocol"
)

// othersFor is how long the other objects are kept, for every namespace
// at once (K8S-13).
const othersFor = 30 * time.Second

// metricsGroup is metrics-server's API group, whose usage the tree leaves
// out: it isn't objects.
const metricsGroup = "metrics.k8s.io"

// listConcurrency is how many kinds the other objects' listing lists at
// once.
const listConcurrency = 8

// listTimeout bounds the other objects' listing, which every tree that
// asks while it runs shares: its own deadline, not one caller's.
const listTimeout = 30 * time.Second

// maxOtherObjects bounds the objects that the listing keeps, of every
// namespace: past it, every namespace's tree is truncated.
const maxOtherObjects = 100_000

// cached are the resources that the caches hold, or that the tree leaves
// out: they aren't among the other objects. Secrets are never listed;
// Endpoints mirror the EndpointSlices; events are a pod's; metrics.k8s.io's
// are usage, not objects.
var cached = map[string]bool{
	"/pods": true, "/services": true, "/events": true, "/secrets": true, "/endpoints": true,
	"apps/deployments": true, "apps/replicasets": true, "apps/statefulsets": true, "apps/daemonsets": true,
	"batch/jobs": true, "batch/cronjobs": true, "networking.k8s.io/ingresses": true,
	"discovery.k8s.io/endpointslices": true, "events.k8s.io/events": true,
}

// othersCache keeps the other objects of every namespace, from one
// cluster-wide List of each kind, for othersFor (K8S-13): a tree of any
// namespace answers from it, so the calls don't grow with the namespaces,
// and the trees that ask while a listing runs wait for it, rather than
// each starting its own.
type othersCache struct {
	mu  sync.Mutex
	all *othersEntry
	// running closes when the listing in flight ends; nil when none is.
	running chan struct{}
	now     func() time.Time
	lists   int
}

// othersEntry is a listing: the objects by namespace, those namespaces
// whose objects reached MaxTreeObjects, and the kinds that it couldn't
// list, with why, which every namespace's tree names.
type othersEntry struct {
	at       time.Time
	byNS     map[string][]protocol.KubeObjectRef
	full     map[string]bool
	allFull  bool
	unlisted []string
}

func newOthersCache() *othersCache {
	return &othersCache{now: time.Now}
}

// namespaceTree answers what a namespace holds: its workloads with their
// pods, a Deployment's through its ReplicaSets, a CronJob's Jobs under it;
// its Services with the pods that they select, and its Ingresses; every
// other object that the worker can list, but Secrets; and the pods with no
// workload; with the cluster's DNS domain, when CoreDNS's configuration
// names it. Over MaxTreePods pods or MaxTreeObjects objects, or a
// message's size, it's truncated.
func (d *Driver) namespaceTree(ctx context.Context, req protocol.KubeNamespaceRequest, r reader) (protocol.KubeNamespaceTree, error) {
	ns := req.Namespace
	if err := checkNames(ns, "", ""); err != nil {
		return protocol.KubeNamespaceTree{}, err
	}
	if _, err := r.cache.namespaces.Get(ns); err != nil {
		return protocol.KubeNamespaceTree{}, apiError(err, r.mask, "namespace "+ns)
	}
	t := &treeBuilder{r: r, ns: ns, placed: map[string]bool{}}
	out := protocol.KubeNamespaceTree{Namespace: ns, ClusterDomain: r.cache.domain.get(ctx, r.c.Typed),
		Workloads: []protocol.KubeWorkload{}, Services: []protocol.KubeService{}, Ingresses: []protocol.KubeIngress{},
		Objects: []protocol.KubeObjectRef{}, Standalone: []protocol.KubePod{}}
	var err error
	if out.Workloads, err = t.workloads(); err != nil {
		return out, err
	}
	pods, err := r.cache.pods.Pods(ns).List(everything)
	if err != nil {
		return out, err
	}
	sortByName(pods)
	for _, p := range pods {
		if !t.placed[string(p.UID)] {
			if kp, ok := t.pod(p); ok {
				out.Standalone = append(out.Standalone, kp)
			}
		}
	}
	if out.Services, err = t.services(pods); err != nil {
		return out, err
	}
	if out.Ingresses, err = t.ingresses(); err != nil {
		return out, err
	}
	objects, unlisted, full := r.otherObjects(ctx, ns)
	out.Objects, out.Unlisted = objects, unlisted
	out.Truncated = t.truncated || full
	d.fitTree(&out)
	return out, nil
}

// treeBuilder builds a namespace's tree from the caches.
type treeBuilder struct {
	r  reader
	ns string
	// placed are the UIDs of the pods under a workload.
	placed    map[string]bool
	pods      int
	truncated bool
}

// pod returns a pod of the tree, unless the tree has MaxTreePods already.
func (t *treeBuilder) pod(p *corev1.Pod) (protocol.KubePod, bool) {
	t.placed[string(p.UID)] = true
	if t.pods >= protocol.MaxTreePods {
		t.truncated = true
		return protocol.KubePod{}, false
	}
	t.pods++
	kp := protocol.KubePod{KubeMeta: metaOf(p), Phase: string(p.Status.Phase), Containers: len(p.Spec.Containers),
		Node: p.Spec.NodeName, IP: p.Status.PodIP}
	reason := ""
	for _, s := range p.Status.ContainerStatuses {
		if s.Ready {
			kp.Ready++
		}
		kp.Restarts += s.RestartCount
		switch {
		case reason != "" || s.Ready:
		case s.State.Waiting != nil && s.State.Waiting.Reason != "":
			reason = s.State.Waiting.Reason
		case s.State.Terminated != nil && s.State.Terminated.Reason != "":
			reason = s.State.Terminated.Reason
		}
	}
	if reason == "" && p.Status.Phase != corev1.PodRunning && p.Status.Phase != corev1.PodSucceeded {
		reason = p.Status.Reason
	}
	kp.Reason = &reason
	return kp, true
}

// podsOf returns the pods of the tree that the owner with the UID owns.
func (t *treeBuilder) podsOf(uid string) []protocol.KubePod {
	pods := owned[*corev1.Pod](t.r.cache.podIndex, uid)
	pods = slices.DeleteFunc(pods, func(p *corev1.Pod) bool { return p.Namespace != t.ns })
	sortByName(pods)
	out := []protocol.KubePod{}
	for _, p := range pods {
		if kp, ok := t.pod(p); ok {
			out = append(out, kp)
		}
	}
	return out
}

// workloads returns the namespace's workloads, sorted by kind and name.
func (t *treeBuilder) workloads() ([]protocol.KubeWorkload, error) {
	c, ns := t.r.cache, t.ns
	out := []protocol.KubeWorkload{}
	deployments, err := c.deployments.Deployments(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(deployments)
	foldedRS := map[string]bool{}
	for _, dep := range deployments {
		w := protocol.KubeWorkload{Kind: "Deployment", KubeMeta: metaOf(dep), Ready: dep.Status.ReadyReplicas,
			Desired: replicas(dep.Spec.Replicas), Images: images(dep.Spec.Template.Spec), Pods: []protocol.KubePod{},
			Conditions: conditionsOf(dep.Status.Conditions, func(c appsv1.DeploymentCondition) (string, corev1.ConditionStatus, string, string, metav1.Time) {
				return string(c.Type), c.Status, c.Reason, c.Message, c.LastTransitionTime
			})}
		rss := owned[*appsv1.ReplicaSet](c.replicaSetIndex, string(dep.UID))
		sortByName(rss)
		for _, rs := range rss {
			foldedRS[string(rs.UID)] = true
			w.Pods = append(w.Pods, t.podsOf(string(rs.UID))...)
		}
		out = append(out, w)
	}
	rss, err := c.replicaSets.ReplicaSets(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(rss)
	for _, rs := range rss {
		if foldedRS[string(rs.UID)] {
			continue
		}
		// A ReplicaSet without a Deployment, or whose Deployment is gone,
		// is a workload of its own.
		out = append(out, protocol.KubeWorkload{Kind: "ReplicaSet", KubeMeta: metaOf(rs), Ready: rs.Status.ReadyReplicas,
			Desired: replicas(rs.Spec.Replicas), Images: images(rs.Spec.Template.Spec), Pods: t.podsOf(string(rs.UID)),
			Conditions: conditionsOf(rs.Status.Conditions, func(c appsv1.ReplicaSetCondition) (string, corev1.ConditionStatus, string, string, metav1.Time) {
				return string(c.Type), c.Status, c.Reason, c.Message, c.LastTransitionTime
			})})
	}
	sets, err := c.statefulSets.StatefulSets(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(sets)
	for _, s := range sets {
		out = append(out, protocol.KubeWorkload{Kind: "StatefulSet", KubeMeta: metaOf(s), Ready: s.Status.ReadyReplicas,
			Desired: replicas(s.Spec.Replicas), Images: images(s.Spec.Template.Spec), Pods: t.podsOf(string(s.UID)),
			Conditions: conditionsOf(s.Status.Conditions, func(c appsv1.StatefulSetCondition) (string, corev1.ConditionStatus, string, string, metav1.Time) {
				return string(c.Type), c.Status, c.Reason, c.Message, c.LastTransitionTime
			})})
	}
	dss, err := c.daemonSets.DaemonSets(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(dss)
	for _, ds := range dss {
		out = append(out, protocol.KubeWorkload{Kind: "DaemonSet", KubeMeta: metaOf(ds), Ready: ds.Status.NumberReady,
			Desired: ds.Status.DesiredNumberScheduled, Images: images(ds.Spec.Template.Spec), Pods: t.podsOf(string(ds.UID)),
			Conditions: conditionsOf(ds.Status.Conditions, func(c appsv1.DaemonSetCondition) (string, corev1.ConditionStatus, string, string, metav1.Time) {
				return string(c.Type), c.Status, c.Reason, c.Message, c.LastTransitionTime
			})})
	}
	cjs, err := c.cronJobs.CronJobs(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(cjs)
	cronJobUIDs := map[string]bool{}
	var cronJobs []protocol.KubeWorkload
	for _, cj := range cjs {
		cronJobUIDs[string(cj.UID)] = true
		w := protocol.KubeWorkload{Kind: "CronJob", KubeMeta: metaOf(cj), Ready: int32(len(cj.Status.Active)), //nolint:gosec // G115: a CronJob's active Jobs.
			Desired: int32(len(cj.Status.Active)), Images: images(cj.Spec.JobTemplate.Spec.Template.Spec), //nolint:gosec // G115: as above.
			Schedule: cj.Spec.Schedule, Pods: []protocol.KubePod{}, Jobs: []protocol.KubeWorkload{},
			Conditions: []protocol.KubeCondition{}}
		jobs := owned[*batchv1.Job](c.jobIndex, string(cj.UID))
		sortByName(jobs)
		for _, j := range jobs {
			w.Jobs = append(w.Jobs, t.job(j))
		}
		cronJobs = append(cronJobs, w)
	}
	jobs, err := c.jobs.Jobs(ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(jobs)
	for _, j := range jobs {
		if ref := controllerOf(j.OwnerReferences); ref != nil && cronJobUIDs[string(ref.UID)] {
			continue
		}
		out = append(out, t.job(j))
	}
	return append(out, cronJobs...), nil
}

// job returns a Job of the tree, with its pods.
func (t *treeBuilder) job(j *batchv1.Job) protocol.KubeWorkload {
	desired := int32(1)
	if j.Spec.Completions != nil {
		desired = *j.Spec.Completions
	}
	return protocol.KubeWorkload{Kind: "Job", KubeMeta: metaOf(j), Ready: j.Status.Succeeded, Desired: desired,
		Images: images(j.Spec.Template.Spec), Pods: t.podsOf(string(j.UID)),
		Conditions: conditionsOf(j.Status.Conditions, func(c batchv1.JobCondition) (string, corev1.ConditionStatus, string, string, metav1.Time) {
			return string(c.Type), c.Status, c.Reason, c.Message, c.LastTransitionTime
		})}
}

// services returns the namespace's Services, with the pods that their
// selectors select, and their ready endpoints.
func (t *treeBuilder) services(pods []*corev1.Pod) ([]protocol.KubeService, error) {
	svcs, err := t.r.cache.services.Services(t.ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(svcs)
	slices, err := t.r.cache.endpointSlices.EndpointSlices(t.ns).List(everything)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.KubeService, 0, len(svcs))
	for _, s := range svcs {
		ks := protocol.KubeService{KubeMeta: metaOf(s), Type: string(s.Spec.Type), ClusterIP: s.Spec.ClusterIP,
			Ports: []protocol.KubeServicePort{}, Pods: []string{}}
		for _, p := range s.Spec.Ports {
			ks.Ports = append(ks.Ports, protocol.KubeServicePort{Name: p.Name, Protocol: string(p.Protocol), Port: p.Port,
				TargetPort: p.TargetPort.String(), NodePort: p.NodePort})
		}
		if len(s.Spec.Selector) > 0 {
			sel := labels.SelectorFromSet(s.Spec.Selector)
			for _, p := range pods {
				if sel.Matches(labels.Set(p.Labels)) {
					ks.Pods = append(ks.Pods, p.Name)
				}
			}
		}
		for _, es := range slices {
			if es.Labels[discoveryv1.LabelServiceName] != s.Name {
				continue
			}
			for _, e := range es.Endpoints {
				if e.Conditions.Ready == nil || *e.Conditions.Ready {
					ks.ReadyEndpoints++
				}
			}
		}
		out = append(out, ks)
	}
	return out, nil
}

// ingresses returns the namespace's Ingresses, with their hosts and paths,
// and the hosts that their TLS serves, each once (UI-53).
func (t *treeBuilder) ingresses() ([]protocol.KubeIngress, error) {
	ings, err := t.r.cache.ingresses.Ingresses(t.ns).List(everything)
	if err != nil {
		return nil, err
	}
	sortByName(ings)
	out := make([]protocol.KubeIngress, 0, len(ings))
	for _, ing := range ings {
		ki := protocol.KubeIngress{KubeMeta: metaOf(ing), Hosts: []string{}, Paths: []protocol.KubeIngressPath{}, TLSHosts: []string{}}
		if ing.Spec.IngressClassName != nil {
			ki.Class = *ing.Spec.IngressClassName
		}
		for _, tls := range ing.Spec.TLS {
			for _, h := range tls.Hosts {
				if h != "" && !slicesContains(ki.TLSHosts, h) {
					ki.TLSHosts = append(ki.TLSHosts, h)
				}
			}
		}
		for _, rule := range ing.Spec.Rules {
			if rule.Host != "" && !slicesContains(ki.Hosts, rule.Host) {
				ki.Hosts = append(ki.Hosts, rule.Host)
			}
			if rule.HTTP == nil {
				continue
			}
			for _, p := range rule.HTTP.Paths {
				kp := protocol.KubeIngressPath{Host: rule.Host, Path: cmp.Or(p.Path, "/")}
				if s := p.Backend.Service; s != nil {
					kp.Service = s.Name
					kp.Port = cmp.Or(s.Port.Name, fmt.Sprint(s.Port.Number))
				}
				ki.Paths = append(ki.Paths, kp)
			}
		}
		if b := ing.Spec.DefaultBackend; b != nil && b.Service != nil {
			ki.Paths = append(ki.Paths, protocol.KubeIngressPath{Path: "*", Service: b.Service.Name,
				Port: cmp.Or(b.Service.Port.Name, fmt.Sprint(b.Service.Port.Number))})
		}
		out = append(out, ki)
	}
	return out, nil
}

// otherObjects returns the namespace's other objects, from the listing of
// every namespace's (K8S-13), which it starts when the one it has is older
// than othersFor, or waits for, when another tree started it. A caller
// whose context ends first gets the previous listing, or none.
func (r reader) otherObjects(ctx context.Context, ns string) ([]protocol.KubeObjectRef, []string, bool) {
	oc := r.others
	for {
		oc.mu.Lock()
		e := oc.all
		if e != nil && oc.now().Sub(e.at) < othersFor {
			oc.mu.Unlock()
			return e.of(ns)
		}
		running := oc.running
		if running == nil {
			running = make(chan struct{})
			oc.running = running
			// The listing outlives the caller that started it: every tree
			// that asks meanwhile shares it.
			go r.listOthers(context.WithoutCancel(ctx), running)
		}
		oc.mu.Unlock()
		select {
		case <-running:
			oc.mu.Lock()
			e = oc.all
			oc.mu.Unlock()
			if e == nil {
				return []protocol.KubeObjectRef{}, []string{"other objects: the listing failed"}, false
			}
			return e.of(ns)
		case <-ctx.Done():
			if e != nil {
				return e.of(ns)
			}
			return []protocol.KubeObjectRef{}, []string{"other objects: still being listed, which takes longer than " +
				"the query: ask again"}, false
		}
	}
}

// of returns the namespace's objects, the kinds unlisted, and whether its
// objects reached the limit.
func (e *othersEntry) of(ns string) ([]protocol.KubeObjectRef, []string, bool) {
	objects := e.byNS[ns]
	if objects == nil {
		objects = []protocol.KubeObjectRef{}
	}
	return objects, e.unlisted, e.full[ns] || e.allFull
}

// listOthers lists every namespaced kind that discovery lists with the verb
// list, at its preferred version, but those that the caches hold and
// Secrets, once, cluster-wide, with the listing's own client and deadline,
// and keeps the objects by namespace; then it closes done. The kinds that
// it couldn't list are unlisted, with why.
func (r reader) listOthers(ctx context.Context, done chan struct{}) {
	oc := r.others
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	e := &othersEntry{byNS: map[string][]protocol.KubeObjectRef{}, full: map[string]bool{}}
	defer func() {
		oc.mu.Lock()
		if e != nil {
			e.at = oc.now()
			oc.all = e
			oc.lists++
		}
		oc.running = nil
		oc.mu.Unlock()
		close(done)
	}()

	lists, err := preferredNamespaced(ctx, r.c.Discovery)
	if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
		e.unlisted = []string{"discovery: " + r.mask.MaskString(err.Error())}
		return
	}
	if gerr, ok := errors.AsType[*discovery.ErrGroupDiscoveryFailed](err); ok {
		for gv, err := range gerr.Groups {
			// The tree leaves metrics.k8s.io out, whose usage isn't
			// objects: its discovery, stale while metrics-server starts,
			// is no kind that the tree lacks (#189).
			if gv.Group == metricsGroup {
				continue
			}
			e.unlisted = append(e.unlisted, gv.String()+": "+r.mask.MaskString(err.Error()))
		}
	}
	type kind struct {
		gvr  schema.GroupVersionResource
		kind string
	}
	var kinds []kind
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil || gv.Group == metricsGroup {
			continue
		}
		for _, res := range l.APIResources {
			if strings.Contains(res.Name, "/") || !slicesContains(res.Verbs, "list") || cached[gv.Group+"/"+res.Name] {
				continue
			}
			kinds = append(kinds, kind{gvr: gv.WithResource(res.Name), kind: res.Kind})
		}
	}

	dyn := r.c.Listing
	if dyn == nil {
		dyn = r.c.Dynamic
	}
	var mu sync.Mutex
	total := 0
	sem := make(chan struct{}, listConcurrency)
	var wg sync.WaitGroup
	for _, k := range kinds {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var cont string
			for {
				list, err := dyn.Resource(k.gvr).List(ctx, metav1.ListOptions{Limit: 500, Continue: cont})
				if err != nil {
					why := r.mask.MaskString(err.Error())
					if apierrors.IsForbidden(err) {
						why = "forbidden"
					}
					mu.Lock()
					e.unlisted = append(e.unlisted, resourceName(k.gvr)+": "+why)
					mu.Unlock()
					return
				}
				mu.Lock()
				for i := range list.Items {
					o := &list.Items[i]
					ns := o.GetNamespace()
					switch {
					case total >= maxOtherObjects:
						e.allFull = true
					case len(e.byNS[ns]) >= protocol.MaxTreeObjects:
						e.full[ns] = true
					default:
						e.byNS[ns] = append(e.byNS[ns], protocol.KubeObjectRef{Group: k.gvr.Group, Version: k.gvr.Version,
							Kind: k.kind, KubeMeta: metaOf(o)})
						total++
					}
				}
				stop := e.allFull
				mu.Unlock()
				cont = list.GetContinue()
				if cont == "" || stop {
					return
				}
			}
		})
	}
	wg.Wait()
	for _, objects := range e.byNS {
		slices.SortFunc(objects, func(a, b protocol.KubeObjectRef) int {
			return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Group, b.Group), strings.Compare(a.Name, b.Name))
		})
	}
	slices.Sort(e.unlisted)
}

// preferredNamespaced returns the namespaced resources that discovery
// lists, each at its group's preferred version.
func preferredNamespaced(ctx context.Context, d discovery.DiscoveryInterface) ([]*metav1.APIResourceList, error) {
	if dc, ok := d.(discovery.DiscoveryInterfaceWithContext); ok {
		return discovery.ServerPreferredNamespacedResourcesWithContext(ctx, dc)
	}
	return discovery.ServerPreferredNamespacedResources(d)
}

// resourceName names a resource as kubectl does: widgets.example.com, or
// configmaps.
func resourceName(gvr schema.GroupVersionResource) string {
	if gvr.Group == "" {
		return gvr.Resource
	}
	return gvr.Resource + "." + gvr.Group
}

// fitTree trims the tree to an answer's size: the other objects first,
// then the pods without a workload, then the workloads' pods, from the
// end.
func (d *Driver) fitTree(t *protocol.KubeNamespaceTree) {
	budget := d.opts.MaxMessageBytes - listMargin
	size := func() int {
		b, _ := json.Marshal(t)
		return len(b)
	}
	for n := size(); n > budget; n = size() {
		t.Truncated = true
		over := n - budget
		switch {
		case len(t.Objects) > 0:
			t.Objects = t.Objects[:max(0, len(t.Objects)-max(1, over/80))]
		case len(t.Standalone) > 0:
			t.Standalone = t.Standalone[:max(0, len(t.Standalone)-max(1, over/150))]
		default:
			trimmed := false
			for i := len(t.Workloads) - 1; i >= 0 && !trimmed; i-- {
				if p := t.Workloads[i].Pods; len(p) > 0 {
					t.Workloads[i].Pods = p[:max(0, len(p)-max(1, over/150))]
					trimmed = true
				}
			}
			if !trimmed {
				return
			}
		}
	}
}

// replicas returns a spec's replicas, 1 when it doesn't say.
func replicas(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}

// images returns a pod template's containers' images.
func images(spec corev1.PodSpec) []string {
	out := make([]string, 0, len(spec.Containers))
	for _, c := range spec.Containers {
		out = append(out, c.Image)
	}
	return out
}

func slicesContains(s []string, v string) bool { return slices.Contains(s, v) }

// conditionsOf returns a workload's conditions, which each kind keeps in
// its own type, by what of returns of each: [] for none.
func conditionsOf[C any](cs []C, of func(C) (string, corev1.ConditionStatus, string, string, metav1.Time)) []protocol.KubeCondition {
	out := make([]protocol.KubeCondition, 0, len(cs))
	for _, c := range cs {
		typ, status, reason, message, at := of(c)
		out = append(out, protocol.KubeCondition{Type: typ, Status: string(status), Reason: reason, Message: message,
			LastTransitionTime: timeOf(at)})
	}
	return out
}
