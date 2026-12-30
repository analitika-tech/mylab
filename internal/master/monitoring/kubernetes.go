package monitoring

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/protocol"
)

// KubeReader reads a Kubernetes project's cluster (K8S-07): the Kubernetes
// orchestrator, whose workers answer from their watch-based caches.
type KubeReader interface {
	KubeClusterHealth(ctx context.Context, projectID string) (protocol.KubeClusterHealth, orchestrator.Target, error)
	KubeNodes(ctx context.Context, projectID string) (protocol.KubeNodeList, orchestrator.Target, error)
	KubeNamespaces(ctx context.Context, projectID string) (protocol.KubeNamespaceList, orchestrator.Target, error)
	KubeNamespaceTree(ctx context.Context, projectID, namespace string) (protocol.KubeNamespaceTree, orchestrator.Target, error)
	KubePod(ctx context.Context, projectID, namespace, name string) (protocol.KubePodDetail, orchestrator.Target, error)
	KubeObject(ctx context.Context, projectID string, req protocol.KubeObjectRequest) (protocol.KubeObject, orchestrator.Target, error)
}

// NamespaceNames is the internal access to a project's namespaces (K8S-04):
// their IDs, by their names.
type NamespaceNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// ResourceNames is the internal access to a project's resources (K8S-05):
// their names, by their IDs.
type ResourceNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// NoServerReason is why a node that no server of the project names has no
// vitals.
const NoServerReason = "no server of the project names this node with its label mylab.server_id: it has no worker of " +
	"the project's, so no vitals; metrics-server's figures still show"

// ErrNotFound is a namespace's object, or pod, that the cluster hasn't, or
// a Secret, which myLab never reads, so that its existence isn't
// confirmed.
var ErrNotFound = apperr.New(apperr.NotFound, "not_found", "the cluster has no such object")

// observed returns the Observed of an answer of the worker t, now.
func observed(t orchestrator.Target) orchestrator.Observed {
	return orchestrator.Observed{At: time.Now().UTC(), Source: t}
}

// KubeCluster is a Kubernetes cluster's health.
type KubeCluster struct {
	orchestrator.Observed
	protocol.KubeClusterHealth
	// Error is the API server's message when it isn't ready, or nil.
	Error *string
}

// kube checks monitoring.read, and that the project's cluster is a
// Kubernetes cluster.
func (s *Service) kube(ctx context.Context, projectID string) error {
	if err := s.RBAC.CheckProject(ctx, rbac.MonitoringRead, projectID); err != nil {
		return err
	}
	return s.kubeType(ctx, projectID)
}

// kubeType checks that the project's cluster is a Kubernetes cluster, which
// the master serves.
func (s *Service) kubeType(ctx context.Context, projectID string) error {
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return err
	}
	if ct != projects.Kubernetes {
		return errNotKubernetes
	}
	if s.Kubernetes == nil {
		return orchestrator.ErrKubernetesUnsupported
	}
	return nil
}

// errNotKubernetes is a Kubernetes view of another type's project, which the API
// refuses before it asks, as cluster_type_mismatch.
var errNotKubernetes = apperr.New(apperr.Validation, "cluster_type_mismatch",
	"the project isn't a kubernetes project: this view is a Kubernetes cluster's")

// CheckRead checks that the caller holds monitoring.read in the project.
func (s *Service) CheckRead(ctx context.Context, projectID string) error {
	return s.RBAC.CheckProject(ctx, rbac.MonitoringRead, projectID)
}

// ClusterType returns the project's cluster type, for a caller that has
// checked its permission.
func (s *Service) ClusterType(ctx context.Context, projectID string) (projects.ClusterType, error) {
	return s.Projects.ClusterType(ctx, projectID)
}

// KubeCluster returns a Kubernetes project's cluster's health. The caller
// needs monitoring.read.
func (s *Service) KubeCluster(ctx context.Context, projectID string) (KubeCluster, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubeCluster{}, err
	}
	return s.kubeCluster(ctx, projectID)
}

func (s *Service) kubeCluster(ctx context.Context, projectID string) (KubeCluster, error) {
	h, t, err := s.Kubernetes.KubeClusterHealth(ctx, projectID)
	if err != nil {
		return KubeCluster{}, err
	}
	out := KubeCluster{Observed: observed(t), KubeClusterHealth: h}
	if !h.Ready.OK {
		msg := strings.TrimSpace(h.Ready.Message)
		if msg == "" {
			msg = "the API server isn't ready"
		}
		out.Error = &msg
	}
	if out.ControlPlane == nil {
		out.ControlPlane = []protocol.KubeControlPlaneNode{}
	}
	return out, nil
}

// KubeNode is a Kubernetes node, with the project's server that its label
// names, and that server's worker, or the reason it has no vitals.
type KubeNode struct {
	protocol.KubeNode
	Server *Ref
	Worker *WorkerRef
	// NoVitals says why the node has no vitals: NoServerReason for a node
	// that no server names; "" otherwise.
	NoVitals string
	// Vitals are its worker's latest report, which only an overview has.
	Vitals *gateway.Vitals
}

// KubeNodes are a Kubernetes cluster's nodes.
type KubeNodes struct {
	orchestrator.Observed
	Items []KubeNode
	// MetricsError says why each node's metrics are nil, or "".
	MetricsError string
	Truncated    bool
}

// KubeNodes returns a Kubernetes project's nodes, each with its server and
// worker, by the node's labels mylab.project_id and mylab.server_id,
// never by its host name. The caller needs monitoring.read.
func (s *Service) KubeNodes(ctx context.Context, projectID string) (KubeNodes, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubeNodes{}, err
	}
	return s.kubeNodes(ctx, projectID)
}

func (s *Service) kubeNodes(ctx context.Context, projectID string) (KubeNodes, error) {
	l, t, err := s.Kubernetes.KubeNodes(ctx, projectID)
	if err != nil {
		return KubeNodes{}, err
	}
	ns, err := s.nodeServers(ctx, projectID)
	if err != nil {
		return KubeNodes{}, err
	}
	workers, err := s.Workers.ActiveWorkers(ctx, projectID)
	if err != nil {
		return KubeNodes{}, err
	}
	out := KubeNodes{Observed: observed(t), MetricsError: l.MetricsError, Truncated: l.Truncated,
		Items: make([]KubeNode, len(l.Items))}
	for i, n := range l.Items {
		kn := KubeNode{KubeNode: n, Server: ns.server(orchestrator.Node{Labels: n.Labels})}
		if kn.Server == nil {
			kn.NoVitals = NoServerReason
		} else if id, ok := workers[kn.Server.ID]; ok {
			_, connected := s.Connections.Lookup(id)
			kn.Worker = &WorkerRef{ID: id, Connected: connected}
		}
		out.Items[i] = kn
	}
	return out, nil
}

// KubeNamespace is a namespace of the cluster: managed when myLab manages
// it, by its labels and a namespace of the project's of its name (K8S-04),
// whose ID it then has.
type KubeNamespace struct {
	protocol.KubeNamespace
	Managed     bool
	NamespaceID string
}

// KubeNamespaces are every namespace of a Kubernetes cluster, the system's
// included.
type KubeNamespaces struct {
	orchestrator.Observed
	Items     []KubeNamespace
	Truncated bool
}

// KubeNamespaces returns every namespace of a Kubernetes project's
// cluster, each managed or not. The caller needs monitoring.read.
func (s *Service) KubeNamespaces(ctx context.Context, projectID string) (KubeNamespaces, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubeNamespaces{}, err
	}
	return s.kubeNamespaces(ctx, projectID)
}

func (s *Service) kubeNamespaces(ctx context.Context, projectID string) (KubeNamespaces, error) {
	l, t, err := s.Kubernetes.KubeNamespaces(ctx, projectID)
	if err != nil {
		return KubeNamespaces{}, err
	}
	names, err := s.Namespaces.Names(ctx, projectID)
	if err != nil {
		return KubeNamespaces{}, err
	}
	out := KubeNamespaces{Observed: observed(t), Truncated: l.Truncated, Items: make([]KubeNamespace, len(l.Items))}
	for i, n := range l.Items {
		kn := KubeNamespace{KubeNamespace: n}
		id, ours := names[n.Name]
		if ours && n.Labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab && n.Labels[protocol.LabelProjectID] == projectID &&
			n.Labels[protocol.LabelNamespaceID] == id {
			kn.Managed, kn.NamespaceID = true, id
		}
		out.Items[i] = kn
	}
	return out, nil
}

// KubeTree is a namespace's tree, with the names of the project's
// resources that its objects' labels mylab.resource_id name.
type KubeTree struct {
	orchestrator.Observed
	protocol.KubeNamespaceTree
	// Managed says that myLab manages the namespace.
	Managed bool
	// Resources are the names of the project's resources, by their IDs.
	Resources map[string]string
}

// KubeNamespaceTree returns a namespace's tree: its workloads, each with
// every pod, its Services with the pods that they select, its Ingresses,
// every other object but Secrets, and its standalone pods. The caller
// needs monitoring.read.
func (s *Service) KubeNamespaceTree(ctx context.Context, projectID, namespace string) (KubeTree, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubeTree{}, err
	}
	return s.kubeNamespaceTree(ctx, projectID, namespace)
}

func (s *Service) kubeNamespaceTree(ctx context.Context, projectID, namespace string) (KubeTree, error) {
	tree, t, err := s.Kubernetes.KubeNamespaceTree(ctx, projectID, namespace)
	if err != nil {
		return KubeTree{}, err
	}
	resources, err := s.Resources.Names(ctx, projectID)
	if err != nil {
		return KubeTree{}, err
	}
	names, err := s.Namespaces.Names(ctx, projectID)
	if err != nil {
		return KubeTree{}, err
	}
	_, managed := names[namespace]
	return KubeTree{Observed: observed(t), KubeNamespaceTree: tree, Managed: managed, Resources: resources}, nil
}

// KubePod is a pod's detail, with its node's server, and its events, the
// newest first.
type KubePod struct {
	orchestrator.Observed
	protocol.KubePodDetail
	// NodeServer is the project's server of the pod's node, or nil.
	NodeServer *Ref
	// Resources are the names of the project's resources, by their IDs.
	Resources map[string]string
}

// KubePod returns a pod's detail: its containers, each with its image's
// digest, its conditions, its node with its server, its IPs, its owners
// and its events, the newest first. The caller needs monitoring.read.
func (s *Service) KubePod(ctx context.Context, projectID, namespace, name string) (KubePod, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubePod{}, err
	}
	p, t, err := s.Kubernetes.KubePod(ctx, projectID, namespace, name)
	if err != nil {
		return KubePod{}, err
	}
	resources, err := s.Resources.Names(ctx, projectID)
	if err != nil {
		return KubePod{}, err
	}
	out := KubePod{Observed: observed(t), KubePodDetail: p, Resources: resources}
	slices.Reverse(out.Events)
	if p.Node != "" {
		// The node's server, by its labels: a node that's gone, or a list
		// that fails, leaves it unknown.
		if nodes, _, err := s.Kubernetes.KubeNodes(ctx, projectID); err == nil {
			srv, err := s.nodeServers(ctx, projectID)
			if err == nil {
				for _, n := range nodes.Items {
					if n.Name == p.Node {
						out.NodeServer = srv.server(orchestrator.Node{Labels: n.Labels})
					}
				}
			}
		}
	}
	return out, nil
}

// ImageDigest returns the digest of a container's image ID, sha256: and
// its hex, as MON-04's image_digest has it, or nil when it holds none.
func ImageDigest(imageID string) *string {
	_, digest, ok := strings.Cut(imageID, "@")
	if !ok {
		digest = imageID
	}
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return nil
	}
	return &digest
}

// KubeObjectYAML is an object's YAML, without its managedFields.
type KubeObjectYAML struct {
	orchestrator.Observed
	YAML string
}

// ParseKind returns the group and the kind of an object's kind as the API
// names it, Kind.group, such as Deployment.apps, or Kind alone for the
// core group, such as Service.
func ParseKind(s string) (group, kind string) {
	kind, group, _ = strings.Cut(s, ".")
	return group, kind
}

// KubeObject returns an object's YAML, without its managedFields, of its
// kind, Kind.group, at the version given, or its preferred one. A Secret
// is ErrNotFound, without asking the cluster, so that its existence isn't
// confirmed. The caller needs monitoring.read.
func (s *Service) KubeObject(ctx context.Context, projectID, namespace, kind, version, name string) (KubeObjectYAML, error) {
	if err := s.kube(ctx, projectID); err != nil {
		return KubeObjectYAML{}, err
	}
	group, k := ParseKind(kind)
	if group == "" && k == "Secret" {
		return KubeObjectYAML{}, ErrNotFound
	}
	o, t, err := s.Kubernetes.KubeObject(ctx, projectID, protocol.KubeObjectRequest{Group: group, Version: version, Kind: k,
		Namespace: namespace, Name: name})
	if err != nil {
		return KubeObjectYAML{}, err
	}
	return KubeObjectYAML{Observed: observed(t), YAML: o.YAML}, nil
}
