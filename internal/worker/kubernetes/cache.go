package kubernetes

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	k8s "k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
	networkinglisters "k8s.io/client-go/listers/networking/v1"
	toolscache "k8s.io/client-go/tools/cache"

	"github.com/analitika-tech/mylab/protocol"
)

// The caches' indexes.
const (
	// byOwner indexes an object by the UIDs of its owners.
	byOwner = "owner"
	// byInvolved indexes an event by the object that it's about:
	// namespace/kind/name.
	byInvolved = "involved"
)

// cache is the driver's watch-based caches: shared informers of the kinds
// that the reads answer from, which list each kind once, then watch it.
// They drop the objects' managedFields, to save memory.
type cache struct {
	factory informers.SharedInformerFactory
	stop    chan struct{}
	synced  atomic.Bool
	closed  sync.Once

	namespaces     corelisters.NamespaceLister
	nodes          corelisters.NodeLister
	pods           corelisters.PodLister
	services       corelisters.ServiceLister
	events         corelisters.EventLister
	replicaSets    appslisters.ReplicaSetLister
	deployments    appslisters.DeploymentLister
	statefulSets   appslisters.StatefulSetLister
	daemonSets     appslisters.DaemonSetLister
	jobs           batchlisters.JobLister
	cronJobs       batchlisters.CronJobLister
	endpointSlices discoverylisters.EndpointSliceLister
	ingresses      networkinglisters.IngressLister

	podIndex, replicaSetIndex, jobIndex, eventIndex toolscache.Indexer

	// domain is the cluster's DNS domain, which the trees carry (#223).
	domain domainCache
}

// stripManagedFields is the informers' transform, which may change the
// object in place: it's the reflector's own, freshly decoded. It writes
// only when there's something to drop.
func stripManagedFields(obj any) (any, error) {
	if m, ok := obj.(metav1.Object); ok && len(m.GetManagedFields()) > 0 {
		m.SetManagedFields(nil)
	}
	return obj, nil
}

// ownerIndex indexes an object by its owners' UIDs.
func ownerIndex(obj any) ([]string, error) {
	m, ok := obj.(metav1.Object)
	if !ok {
		return nil, nil
	}
	var out []string
	for _, o := range m.GetOwnerReferences() {
		out = append(out, string(o.UID))
	}
	return out, nil
}

// involvedIndex indexes an event by the object that it's about.
func involvedIndex(obj any) ([]string, error) {
	e, ok := obj.(*corev1.Event)
	if !ok {
		return nil, nil
	}
	o := e.InvolvedObject
	return []string{o.Namespace + "/" + o.Kind + "/" + o.Name}, nil
}

// startCache starts the informers, and marks the cache synced once every
// one has listed its kind.
func startCache(cs k8s.Interface, log *slog.Logger) *cache {
	f := informers.NewSharedInformerFactoryWithOptions(cs, 0, informers.WithTransform(stripManagedFields))
	core, apps, batch := f.Core().V1(), f.Apps().V1(), f.Batch().V1()
	c := &cache{
		factory:        f,
		stop:           make(chan struct{}),
		namespaces:     core.Namespaces().Lister(),
		nodes:          core.Nodes().Lister(),
		pods:           core.Pods().Lister(),
		services:       core.Services().Lister(),
		events:         core.Events().Lister(),
		replicaSets:    apps.ReplicaSets().Lister(),
		deployments:    apps.Deployments().Lister(),
		statefulSets:   apps.StatefulSets().Lister(),
		daemonSets:     apps.DaemonSets().Lister(),
		jobs:           batch.Jobs().Lister(),
		cronJobs:       batch.CronJobs().Lister(),
		endpointSlices: f.Discovery().V1().EndpointSlices().Lister(),
		ingresses:      f.Networking().V1().Ingresses().Lister(),
	}
	owner := toolscache.Indexers{byOwner: ownerIndex}
	for _, inf := range []toolscache.SharedIndexInformer{core.Pods().Informer(), apps.ReplicaSets().Informer(),
		batch.Jobs().Informer()} {
		_ = inf.AddIndexers(owner)
	}
	_ = core.Events().Informer().AddIndexers(toolscache.Indexers{byInvolved: involvedIndex})
	c.podIndex = core.Pods().Informer().GetIndexer()
	c.replicaSetIndex = apps.ReplicaSets().Informer().GetIndexer()
	c.jobIndex = batch.Jobs().Informer().GetIndexer()
	c.eventIndex = core.Events().Informer().GetIndexer()

	start := time.Now()
	f.Start(c.stop)
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-c.stop
			cancel()
		}()
		for t, ok := range f.WaitForCacheSync(c.stop) {
			if !ok && ctx.Err() == nil {
				log.Warn("a Kubernetes cache didn't sync", "type", t.String())
				return
			}
		}
		if ctx.Err() == nil {
			c.synced.Store(true)
			log.Info("the Kubernetes caches are loaded", "duration", time.Since(start).Round(time.Millisecond).String())
		}
	}()
	return c
}

// close stops the informers.
func (c *cache) close() {
	c.closed.Do(func() {
		close(c.stop)
		go c.factory.Shutdown()
	})
}

// ready returns cluster_unavailable until every informer has synced.
func (c *cache) ready() error {
	if c == nil || !c.synced.Load() {
		return protocol.Errorf(protocol.CodeClusterUnavailable, "the worker is still loading the cluster")
	}
	return nil
}

// owned returns the objects of the index that the owner with the UID owns.
func owned[T any](index toolscache.Indexer, uid string) []T {
	objs, _ := index.ByIndex(byOwner, uid)
	out := make([]T, 0, len(objs))
	for _, o := range objs {
		if t, ok := o.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// everything selects every object.
var everything = labels.Everything()
