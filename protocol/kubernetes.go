package protocol

import (
	"encoding/json"
	"time"
)

// The commands of the Kubernetes driver (K8S-03, DESIGN §9.4): the read side
// of a project's Kubernetes cluster, which any worker that advertises them
// answers, through client-go, from its caches.
var (
	// K8sClusterHealth answers the cluster's health.
	K8sClusterHealth = Unary[Empty, KubeClusterHealth]{Name: CmdK8sClusterHealth}
	// K8sListNodes lists the cluster's nodes.
	K8sListNodes = Unary[Empty, KubeNodeList]{Name: CmdK8sListNodes}
	// K8sListNamespaces lists the cluster's namespaces.
	K8sListNamespaces = Unary[Empty, KubeNamespaceList]{Name: CmdK8sListNamespaces}
	// K8sNamespaceTree answers what a namespace holds: its workloads with
	// their pods, its Services and Ingresses, and every other object but
	// Secrets.
	K8sNamespaceTree = Unary[KubeNamespaceRequest, KubeNamespaceTree]{Name: CmdK8sNamespaceTree}
	// K8sGetPod answers a pod, with its containers, owners and events.
	K8sGetPod = Unary[KubePodRequest, KubePodDetail]{Name: CmdK8sGetPod}
	// K8sGetObject answers one object, as YAML, but a Secret.
	K8sGetObject = Unary[KubeObjectRequest, KubeObject]{Name: CmdK8sGetObject}
	// K8sLogs streams a pod's container's log lines, with
	// swarm.service_logs' items, end and limits (LOG-01).
	K8sLogs = Streaming[KubeLogsRequest, LogBatch, LogsEnd]{Name: CmdK8sLogs}
	// K8sWorkloadLogs streams every pod's log lines of a workload, the new
	// ones' too as they start, each line with its pod and container
	// (K8S-08).
	K8sWorkloadLogs = Streaming[KubeWorkloadLogsRequest, LogBatch, LogsEnd]{Name: CmdK8sWorkloadLogs}
	// K8sRefreshWorkload pins a resource's workload's images to the
	// digests that their tags name now, and waits for its rollout
	// (K8S-09).
	K8sRefreshWorkload = Streaming[KubeRefreshRequest, DeployOutput, KubeRefreshEnd]{Name: CmdK8sRefreshWorkload}
	// K8sRestartWorkload restarts a resource's workload's pods, as kubectl
	// rollout restart does, and waits for its rollout (DEP-12).
	K8sRestartWorkload = Streaming[KubeRestartRequest, DeployOutput, KubeRestartEnd]{Name: CmdK8sRestartWorkload}
	// K8sExec runs a command in a pod's container, with
	// swarm.container_session's inputs, items, end and limits (SES-01).
	K8sExec = Streaming[KubeExecRequest, SessionOutput, SessionEnd]{Name: CmdK8sExec}
	// K8sCreateNamespace creates a namespace that myLab manages, with its
	// labels, and binds the worker's role mylab-worker-manage in it
	// (K8S-04).
	K8sCreateNamespace = Unary[KubeNamespaceSpec, KubeNamespaceCreated]{Name: CmdK8sCreateNamespace}
	// K8sDeleteNamespace deletes a namespace that myLab manages, with
	// everything in it, and waits until it's gone, or its deadline
	// (K8S-04).
	K8sDeleteNamespace = Unary[KubeNamespaceSpec, KubeNamespaceDeleted]{Name: CmdK8sDeleteNamespace}
	// K8sApply deploys a resource's objects with server-side apply, prunes
	// those of the resource that the revision hasn't, but PVCs, and waits
	// for the workloads' rollouts (K8S-06). Its items are lines of output.
	K8sApply = Streaming[KubeApplyRequest, DeployOutput, KubeApplyEnd]{Name: CmdK8sApply}
	// K8sDryRun answers what a deploy of the objects would do: a
	// server-side dry run, without pruning (K8S-06).
	K8sDryRun = Unary[KubeApplyRequest, KubePreview]{Name: CmdK8sDryRun}
	// K8sRemove deletes a resource's objects, but its PVCs and its
	// CustomResourceDefinitions unless asked, and waits until they're gone
	// (K8S-06, K8S-14).
	K8sRemove = Streaming[KubeRemoveRequest, DeployOutput, KubeRemoveEnd]{Name: CmdK8sRemove}
	// K8sObjectOwners answers whose the cluster-scoped objects of a deploy
	// are, by their labels, before the deploy starts (K8S-14).
	K8sObjectOwners = Unary[KubeObjectOwnersRequest, KubeObjectOwners]{Name: CmdK8sObjectOwners}
)

// The labels and annotations that a deploy puts on a resource's objects
// (K8S-06), besides LabelManagedBy and LabelProjectID.
const (
	// LabelResourceID names an object's resource, by which a deploy finds
	// what to prune.
	LabelResourceID = "mylab.resource_id"
	// AnnotationConfigHash is a pod template's hash of the file's
	// ConfigMaps and Secrets that it uses: a change rolls its pods out.
	AnnotationConfigHash = "mylab.config_hash"
	// AnnotationSecretKeys is a Secret's hash of each key's source, its
	// template and the versions of the variables that it references,
	// never its value, as JSON: the preview names the keys that change.
	AnnotationSecretKeys = "mylab.secret_keys"
	// FieldManager is the field manager of a deploy's server-side apply.
	FieldManager = "mylab"
)

// KubeApplyRequest is a deploy's, or a preview's: the resource, its
// revision, the project's namespaces, where its namespaced objects are,
// and its objects, as JSON, as the plan made them.
//
// Kinds are the kinds that a deploy of the resource may have left in the
// cluster, which the master records (ApplySet's contains-group-kinds):
// pruning lists only those, in the namespaces, by the resource's label,
// and cluster-wide for a cluster-scoped kind (K8S-14).
//
// ClusterKinds are the cluster-scoped kinds that the project may deploy,
// its allowlist, as an Argo CD AppProject's clusterResourceWhitelist, "*"
// matching any group or kind (K8S-14): a cluster-scoped object of another
// kind is refused. Adopt takes over a cluster-scoped object that the
// cluster has without myLab's labels, which a deploy otherwise refuses.
// An older worker ignores both, and refuses every cluster-scoped object.
type KubeApplyRequest struct {
	ProjectID      string            `json:"project_id"`
	ResourceID     string            `json:"resource_id"`
	RevisionNumber int64             `json:"revision_number"`
	Namespaces     []string          `json:"namespaces"`
	Kinds          []KubeGroupKind   `json:"kinds"`
	ClusterKinds   []KubeGroupKind   `json:"cluster_kinds,omitempty"`
	Adopt          bool              `json:"adopt,omitempty"`
	Objects        []json.RawMessage `json:"objects"`
}

// KubeGroupKind is a kind, with its API group, "" for the core group.
type KubeGroupKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

// AnyKind is the group, or the kind, of an allowlist's entry that matches
// any (K8S-14).
const AnyKind = "*"

// Matches reports whether the allowlist's entry k matches the kind of the
// group: each of its group and kind equal, or AnyKind.
func (k KubeGroupKind) Matches(group, kind string) bool {
	return (k.Group == AnyKind || k.Group == group) && (k.Kind == AnyKind || k.Kind == kind)
}

// Allowed reports whether an entry of the allowlist matches the kind of
// the group.
func Allowed(allowlist []KubeGroupKind, group, kind string) bool {
	for _, k := range allowlist {
		if k.Matches(group, kind) {
			return true
		}
	}
	return false
}

// The CustomResourceDefinitions' kind (K8S-14), which a deploy applies
// first, waits for until they're Established, and never prunes.
const (
	CRDGroup = "apiextensions.k8s.io"
	CRDKind  = "CustomResourceDefinition"
)

// IsCRD reports whether the kind of the group is CustomResourceDefinition.
func IsCRD(group, kind string) bool { return group == CRDGroup && kind == CRDKind }

// KubeObjectID names an object: its namespace is "" for a cluster-scoped
// one (K8S-14).
type KubeObjectID struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// String names the object as the output does: Deployment shop/web, or
// CustomResourceDefinition widgets.example.com for a cluster-scoped one.
func (o KubeObjectID) String() string {
	if o.Namespace == "" {
		return o.Kind + " " + o.Name
	}
	return o.Kind + " " + o.Namespace + "/" + o.Name
}

// KubeApplyEnd is a deploy's end: the objects that it applied, those that
// it pruned, and those that it kept, which the revision hasn't: the PVCs,
// and the CustomResourceDefinitions, which a deploy never deletes (K8S-14).
type KubeApplyEnd struct {
	Applied []KubeObjectID `json:"applied"`
	Pruned  []KubeObjectID `json:"pruned"`
	Kept    []KubeObjectID `json:"kept"`
}

// The actions of a preview's object.
const (
	KubeCreated   = "created"
	KubeChanged   = "changed"
	KubeUnchanged = "unchanged"
	KubeFailed    = "failed"
)

// KubePreview is k8s.dry_run's answer: each object of the file, the
// objects that a deploy would prune, and the PVCs that it would keep.
type KubePreview struct {
	Objects []KubePreviewObject `json:"objects"`
	Pruned  []KubeObjectID      `json:"pruned"`
	Kept    []KubeObjectID      `json:"kept"`
}

// KubePreviewObject is what a deploy would do to an object: create it,
// change it, with the fields that change, or a Secret's keys whose values
// change, leave it as it is, or fail, with the API server's message.
type KubePreviewObject struct {
	KubeObjectID
	Action  string       `json:"action"`
	Changes []KubeChange `json:"changes,omitempty"`
	Keys    []string     `json:"keys,omitempty"`
	Error   string       `json:"error,omitempty"`
	// Warnings are what the API server warned of as it dry-ran the object,
	// such as Pod Security's refusals of its pods (K8S-11): a deploy would
	// create the workload, whose pods the namespace's policy refuses.
	Warnings []string `json:"warnings,omitempty"`
}

// KubeChange is a field that a deploy would change: its path, and its
// values before and after, as JSON.
type KubeChange struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// KubeRemoveRequest is an undeploy's: the resource, the project's
// namespaces, the kinds that its deploys may have left, as
// KubeApplyRequest's, whether its PVCs go too, and whether its
// CustomResourceDefinitions go too, with every object of theirs, which an
// admin alone asks for (K8S-14). An older worker ignores DeleteCRDs.
type KubeRemoveRequest struct {
	ProjectID     string          `json:"project_id"`
	ResourceID    string          `json:"resource_id"`
	Namespaces    []string        `json:"namespaces"`
	Kinds         []KubeGroupKind `json:"kinds"`
	DeleteVolumes bool            `json:"delete_volumes"`
	DeleteCRDs    bool            `json:"delete_crds,omitempty"`
}

// KubeRemoveEnd is an undeploy's end: the objects that it removed, and the
// PVCs and CustomResourceDefinitions that it kept.
type KubeRemoveEnd struct {
	Removed []KubeObjectID `json:"removed"`
	Kept    []KubeObjectID `json:"kept"`
}

// KubeObjectOwnersRequest asks whose a deploy's objects are (K8S-14): the
// project's, and the objects, cluster-scoped or not, of which the worker
// answers the cluster-scoped ones that the cluster has.
type KubeObjectOwnersRequest struct {
	ProjectID string         `json:"project_id"`
	Objects   []KubeObjectID `json:"objects"`
}

// KubeObjectOwners is k8s.object_owners' answer: each of the request's
// objects that's cluster-scoped, by discovery, and that the cluster has,
// with its labels; and NotPermitted, the cluster-scoped kinds of the
// request that the worker's credentials may not create or patch, by
// SelfSubjectAccessReviews, as a connected cluster's are without labctl
// cluster connect --cluster-scoped. A kind that the cluster doesn't serve
// yet, such as a custom resource whose CustomResourceDefinition the deploy
// brings, is in neither.
type KubeObjectOwners struct {
	Objects      []KubeObjectOwner `json:"objects"`
	NotPermitted []KubeGroupKind   `json:"not_permitted"`
}

// CodeClusterScopedNotPermitted ends a worker's refusal of a cluster-scoped
// object whose kind its credentials may not change (K8S-14), in its
// message, which names what grants them.
const CodeClusterScopedNotPermitted = "cluster_scoped_not_permitted"

// KubeObjectOwner is a cluster-scoped object that the cluster has, and its
// labels: Managed is whether app.kubernetes.io/managed-by is mylab, and
// ProjectID and ResourceID are mylab.project_id and mylab.resource_id, ""
// without them.
type KubeObjectOwner struct {
	KubeObjectID
	Managed    bool   `json:"managed"`
	ProjectID  string `json:"project_id"`
	ResourceID string `json:"resource_id"`
}

// The labels of a namespace that myLab manages (K8S-04).
const (
	// LabelManagedBy is Kubernetes' label of the tool that manages an
	// object, which is ManagedByMyLab on a namespace of myLab's.
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedByMyLab = "mylab"
	// LabelProjectID and LabelNamespaceID name the namespace's project,
	// and its row in myLab.
	LabelProjectID   = "mylab.project_id"
	LabelNamespaceID = "mylab.namespace_id"
)

// KubeNamespaceSpec is a namespace that myLab manages: its name, its
// project's ID and its own ID, which its labels carry.
type KubeNamespaceSpec struct {
	Name        string `json:"name"`
	ProjectID   string `json:"project_id"`
	NamespaceID string `json:"namespace_id"`
}

// KubeNamespaceCreated is k8s.create_namespace's answer: whether the
// namespace was created, or was there already with the same labels, as
// after a retry.
type KubeNamespaceCreated struct {
	Created bool `json:"created"`
}

// KubeNamespaceDeleted is k8s.delete_namespace's answer: whether the
// namespace was in the cluster, with its labels, and is gone now. A
// namespace of the name without them isn't the one, and stays.
type KubeNamespaceDeleted struct {
	Existed bool `json:"existed"`
}

// The limits of k8s.namespace_tree's answer, beyond which it's truncated.
const (
	MaxTreePods    = 2000
	MaxTreeObjects = 5000
)

// StreamCombined is the stream of a Kubernetes container's log lines:
// Kubernetes keeps stdout and stderr in one log.
const StreamCombined = "combined"

// The states of a host's Kubernetes (K8S-03): absent, without credentials;
// unreachable, with credentials whose API server doesn't answer /readyz;
// ready.
const (
	KubernetesAbsent      = "absent"
	KubernetesUnreachable = "unreachable"
	KubernetesReady       = "ready"
)

// KubernetesFacts are what the worker knows of the Kubernetes cluster that
// its credentials reach (K8S-03).
type KubernetesFacts struct {
	// State is KubernetesAbsent, KubernetesUnreachable or KubernetesReady;
	// empty from a worker older than K8S-03.
	State string `json:"state"`
	// NodeName is the node whose label mylab.server_id is the worker's
	// server, or empty without one.
	NodeName string `json:"node_name"`
	// ControlPlane reports whether that node is a control-plane node.
	ControlPlane bool `json:"control_plane"`
	// ServerVersion is the API server's version, such as v1.37.3+k3s1,
	// once it's ready.
	ServerVersion string `json:"server_version"`
	// VersionSupported reports whether the worker's client-go supports
	// ServerVersion: its minor, or one of the two before. It says nothing
	// without a version. A plain bool keeps Facts comparable.
	VersionSupported bool `json:"version_supported"`
	// InCluster reports a worker that runs inside the cluster, as labctl
	// cluster connect runs it (K8S-11), whose credentials are its pod's
	// ServiceAccount's: it has no host, and no vitals.
	InCluster bool `json:"in_cluster"`
}

// KubeMeta is what every object of an answer has.
type KubeMeta struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	// ManagedBy is its label app.kubernetes.io/managed-by, and
	// ResourceID its label mylab.resource_id, or empty.
	ManagedBy  string `json:"managed_by,omitempty"`
	ResourceID string `json:"resource_id,omitempty"`
}

// KubeCheck is the outcome of a check: whether it passed, and why not.
type KubeCheck struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// KubeClusterHealth is k8s.cluster_health's answer.
type KubeClusterHealth struct {
	ServerVersion    string `json:"server_version"`
	VersionSupported bool   `json:"version_supported"`
	// Ready is the API server's /readyz.
	Ready KubeCheck      `json:"ready"`
	Nodes KubeNodeCounts `json:"nodes"`
	// ControlPlane are the control-plane nodes.
	ControlPlane []KubeControlPlaneNode `json:"control_plane"`
	// Etcd is the API server's check of etcd, /readyz/etcd, or null where
	// it has none.
	Etcd *KubeCheck `json:"etcd"`
	// IngressClasses and StorageClasses are the classes that the cluster
	// has, by name, which a resource's Ingresses and PVCs name (K8S-11): a
	// distribution brings its own, or none.
	IngressClasses []KubeClass `json:"ingress_classes" since:"0.2.1-rc.6.dev.4"`
	StorageClasses []KubeClass `json:"storage_classes" since:"0.2.1-rc.6.dev.4"`
}

// KubeClass is an IngressClass or a StorageClass: its name, and whether
// it's the cluster's default, by its annotation.
type KubeClass struct {
	Name    string `json:"name"`
	Default bool   `json:"default"`
}

// KubeNodeCounts count the nodes by their conditions: Ready's status, and
// the pressures that are true.
type KubeNodeCounts struct {
	Total          int `json:"total"`
	Ready          int `json:"ready"`
	NotReady       int `json:"not_ready"`
	Unknown        int `json:"unknown"`
	MemoryPressure int `json:"memory_pressure"`
	DiskPressure   int `json:"disk_pressure"`
	PIDPressure    int `json:"pid_pressure"`
	Unschedulable  int `json:"unschedulable"`
}

// KubeControlPlaneNode is a control-plane node: its Ready status, True,
// False or Unknown, its roles, and its etcd member's health, where k3s
// says it with the node's condition EtcdIsVoter, or null.
type KubeControlPlaneNode struct {
	Name           string     `json:"name"`
	Ready          string     `json:"ready"`
	Roles          []string   `json:"roles"`
	KubeletVersion string     `json:"kubelet_version"`
	Etcd           *KubeCheck `json:"etcd"`
}

// KubeNodeList is k8s.list_nodes' answer: the nodes, with metrics-server's
// usage when it answers, else MetricsError says why each node's metrics
// are null.
type KubeNodeList struct {
	Items        []KubeNode `json:"items"`
	MetricsError string     `json:"metrics_error,omitempty"`
	Truncated    bool       `json:"truncated"`
}

// KubeNode is a node.
type KubeNode struct {
	Name          string            `json:"name"`
	CreatedAt     time.Time         `json:"created_at"`
	Labels        map[string]string `json:"labels"`
	Roles         []string          `json:"roles"`
	Conditions    []KubeCondition   `json:"conditions"`
	Unschedulable bool              `json:"unschedulable"`
	// InternalIP is the first of its addresses of the type InternalIP, which
	// older readers know.
	InternalIP string `json:"internal_ip"`
	// Addresses are every one of the node's addresses, as its status has
	// them, and PodCIDRs its pods' ranges (#224): null from a worker older
	// than their since tags.
	Addresses        []KubeNodeAddress `json:"addresses" since:"0.6.0-rc.2.dev.6"`
	PodCIDRs         []string          `json:"pod_cidrs" since:"0.6.0-rc.2.dev.6"`
	KubeletVersion   string            `json:"kubelet_version"`
	OSImage          string            `json:"os_image"`
	ContainerRuntime string            `json:"container_runtime"`
	// Capacity and Allocatable are the node's resources, as Kubernetes
	// writes their quantities, such as {"cpu": "4", "memory": "8Gi"}.
	Capacity    map[string]string `json:"capacity"`
	Allocatable map[string]string `json:"allocatable"`
	Taints      []KubeTaint       `json:"taints"`
	Metrics     *KubeNodeMetrics  `json:"metrics"`
}

// KubeNodeAddress is one of a node's addresses: its type, InternalIP,
// ExternalIP, Hostname, InternalDNS or ExternalDNS, and the address.
type KubeNodeAddress struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

// KubeCondition is an object's condition.
type KubeCondition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason,omitempty"`
	Message            string     `json:"message,omitempty"`
	LastTransitionTime *time.Time `json:"last_transition_time"`
}

// KubeTaint is a node's taint.
type KubeTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

// KubeNodeMetrics are a node's usage, from metrics-server.
type KubeNodeMetrics struct {
	CPUMillicores int64 `json:"cpu_millicores"`
	MemoryBytes   int64 `json:"memory_bytes"`
}

// KubeNamespaceList is k8s.list_namespaces' answer.
type KubeNamespaceList struct {
	Items     []KubeNamespace `json:"items"`
	Truncated bool            `json:"truncated"`
}

// KubeNamespace is a namespace, with its counts of workloads, as
// namespace_tree lists them, of pods, and of pods that aren't ready, from
// the caches (K8S-07): null from a worker older than their since tag.
type KubeNamespace struct {
	Name         string            `json:"name"`
	Phase        string            `json:"phase"`
	Labels       map[string]string `json:"labels"`
	CreatedAt    time.Time         `json:"created_at"`
	Workloads    *int              `json:"workloads" since:"0.2.1-rc.2.dev.1"`
	Pods         *int              `json:"pods" since:"0.2.1-rc.2.dev.1"`
	PodsNotReady *int              `json:"pods_not_ready" since:"0.2.1-rc.2.dev.1"`
}

// KubeNamespaceRequest names a namespace.
type KubeNamespaceRequest struct {
	Namespace string `json:"namespace"`
}

// KubeNamespaceTree is k8s.namespace_tree's answer. A Deployment's
// ReplicaSets are folded into it, and a CronJob's Jobs are under it.
type KubeNamespaceTree struct {
	Namespace string `json:"namespace"`
	// ClusterDomain is the cluster's DNS domain, which its Services' names
	// end with, such as cluster.local, as CoreDNS's configuration has it
	// (#223): "" when the worker can't read it, and left out by a worker
	// older than its since tag. Readers take cluster.local then.
	ClusterDomain string         `json:"cluster_domain,omitempty" since:"0.6.0-rc.2.dev.21"`
	Workloads     []KubeWorkload `json:"workloads"`
	Services      []KubeService  `json:"services"`
	Ingresses     []KubeIngress  `json:"ingresses"`
	// Objects are every other object of the namespace that the worker
	// can list, but Secrets.
	Objects []KubeObjectRef `json:"objects"`
	// Standalone are the pods with no owner, or whose owner isn't a
	// workload of the tree.
	Standalone []KubePod `json:"standalone"`
	// Truncated reports that the answer left pods or objects out: over
	// MaxTreePods pods, MaxTreeObjects objects, or a message's size.
	Truncated bool `json:"truncated"`
	// Unlisted are the kinds that the worker couldn't list, with why,
	// such as "widgets.example.com: forbidden".
	Unlisted []string `json:"unlisted,omitempty"`
}

// KubeWorkload is a Deployment, StatefulSet, DaemonSet, Job, CronJob, or a
// ReplicaSet without a Deployment.
type KubeWorkload struct {
	Kind string `json:"kind"`
	KubeMeta
	// Ready and Desired count its pods; a CronJob's are its active Jobs.
	Ready   int32    `json:"ready"`
	Desired int32    `json:"desired"`
	Images  []string `json:"images"`
	// Conditions are its status's conditions, such as a Deployment's
	// Available and Progressing (K8S-07): null from a worker older than
	// their since tag.
	Conditions []KubeCondition `json:"conditions" since:"0.2.1-rc.2.dev.1"`
	// Schedule is a CronJob's.
	Schedule string    `json:"schedule,omitempty"`
	Pods     []KubePod `json:"pods"`
	// Jobs are a CronJob's.
	Jobs []KubeWorkload `json:"jobs,omitempty"`
}

// KubePod is a pod of a tree.
type KubePod struct {
	KubeMeta
	Phase      string `json:"phase"`
	Ready      int    `json:"ready"`
	Containers int    `json:"containers"`
	Restarts   int32  `json:"restarts"`
	Node       string `json:"node"`
	IP         string `json:"ip"`
	// Reason is why the pod isn't ready (K8S-10): its first container's
	// that isn't, waiting, as ImagePullBackOff or CrashLoopBackOff, or
	// terminated, or else the pod's own, as Evicted; "" for a ready pod,
	// and null from a worker older than its since tag.
	Reason *string `json:"reason" since:"0.2.1-rc.6.dev.1"`
}

// KubeService is a Service, with the pods that its selector selects, and
// how many endpoints its EndpointSlices have ready.
type KubeService struct {
	KubeMeta
	Type           string            `json:"type"`
	ClusterIP      string            `json:"cluster_ip"`
	Ports          []KubeServicePort `json:"ports"`
	Pods           []string          `json:"pods"`
	ReadyEndpoints int               `json:"ready_endpoints"`
}

// KubeServicePort is a Service's port.
type KubeServicePort struct {
	Name       string `json:"name,omitempty"`
	Protocol   string `json:"protocol"`
	Port       int32  `json:"port"`
	TargetPort string `json:"target_port"`
	NodePort   int32  `json:"node_port,omitempty"`
}

// KubeIngress is an Ingress, with its hosts and paths and their Services,
// and the hosts that its TLS serves, spec.tls[].hosts (UI-53), [] for
// none: a host among them is served over HTTPS. An older worker leaves
// TLSHosts out, which isn't the same as none.
type KubeIngress struct {
	KubeMeta
	Class    string            `json:"class,omitempty"`
	Hosts    []string          `json:"hosts"`
	Paths    []KubeIngressPath `json:"paths"`
	TLSHosts []string          `json:"tls_hosts" since:"0.7.0-rc.1.dev.16"`
}

// KubeIngressPath is an Ingress's path, and the Service's port that it
// leads to.
type KubeIngressPath struct {
	Host    string `json:"host"`
	Path    string `json:"path"`
	Service string `json:"service"`
	Port    string `json:"port"`
}

// KubeObjectRef is an object of a namespace, by its kind and name.
type KubeObjectRef struct {
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
	KubeMeta
}

// KubePodRequest names a pod.
type KubePodRequest struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// KubePodDetail is k8s.get_pod's answer.
type KubePodDetail struct {
	Namespace string `json:"namespace"`
	KubeMeta
	Labels         map[string]string `json:"labels"`
	Phase          string            `json:"phase"`
	Reason         string            `json:"reason,omitempty"`
	Message        string            `json:"message,omitempty"`
	Node           string            `json:"node"`
	IPs            []string          `json:"ips"`
	Conditions     []KubeCondition   `json:"conditions"`
	InitContainers []KubeContainer   `json:"init_containers"`
	Containers     []KubeContainer   `json:"containers"`
	// Owners is its chain of owners, the nearest first, such as its
	// ReplicaSet, then their Deployment.
	Owners []KubeOwner `json:"owners"`
	// Events are the namespace's events about it, the latest last.
	Events []KubeEvent `json:"events"`
}

// KubeContainer is a pod's container: its image, and imageID, the digest
// of the image that it runs, its state and its restarts.
type KubeContainer struct {
	Name     string `json:"name"`
	Image    string `json:"image"`
	ImageID  string `json:"image_id"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
	// State is waiting, running or terminated, with its reason.
	State       string     `json:"state"`
	StateReason string     `json:"state_reason,omitempty"`
	StartedAt   *time.Time `json:"started_at"`
	// LastTermination is its previous container's end, or null.
	LastTermination *KubeTermination `json:"last_termination"`
}

// KubeTermination is a container's end.
type KubeTermination struct {
	Reason     string     `json:"reason"`
	ExitCode   int32      `json:"exit_code"`
	FinishedAt *time.Time `json:"finished_at"`
}

// KubeOwner is an object's owner.
type KubeOwner struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// KubeEvent is an event about an object.
type KubeEvent struct {
	Type    string     `json:"type"`
	Reason  string     `json:"reason"`
	Message string     `json:"message"`
	Count   int32      `json:"count"`
	First   *time.Time `json:"first"`
	Last    *time.Time `json:"last"`
	Source  string     `json:"source,omitempty"`
}

// KubeObjectRequest names an object: its group, empty for the core group,
// its version, empty for the kind's preferred one (K8S-07), its kind, its namespace, empty for a cluster-wide one, and
// its name.
type KubeObjectRequest struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// KubeObject is k8s.get_object's answer: the object as YAML, without its
// managedFields.
type KubeObject struct {
	YAML string `json:"yaml"`
}

// KubeLogsRequest asks for a pod's container's log lines: all, or the last
// Tail, since Since, with their timestamps or without, following the new
// ones or not, of its previous container with Previous.
type KubeLogsRequest struct {
	Namespace  string     `json:"namespace"`
	Pod        string     `json:"pod"`
	Container  string     `json:"container"`
	Follow     bool       `json:"follow"`
	Tail       *int       `json:"tail"`
	Since      *time.Time `json:"since"`
	Timestamps bool       `json:"timestamps"`
	Previous   bool       `json:"previous"`
}

// FieldManagerRefresh is the field manager of a refresh's server-side
// apply (K8S-09), which owns the images that it pinned, until a deploy,
// as FieldManager, takes them back.
const FieldManagerRefresh = "mylab-refresh"

// KubeRefreshRequest asks for a refresh of a resource's Deployment,
// StatefulSet or DaemonSet: each container's image that has a tag, init
// containers' too, resolved to the digest that the tag names now, through
// the image's registry, and pinned as image:tag@digest by server-side
// apply as FieldManagerRefresh, then the rollout, as a deploy's, within
// the request's deadline. The workload's label mylab.resource_id must
// name ResourceID: else not_found, as for a workload that the cluster
// hasn't. A workload whose images run their tags' digests already is
// unchanged, and nothing rolls out.
type KubeRefreshRequest struct {
	ProjectID  string `json:"project_id"`
	ResourceID string `json:"resource_id"`
	Namespace  string `json:"namespace"`
	// Kind is Deployment, StatefulSet or DaemonSet.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Registries are the credentials of the project's registries of the
	// workload's images, by host, and whether one speaks plain HTTP, as its
	// URL says. A host without one is asked anonymously, over HTTPS.
	Registries []KubeRegistry `json:"registries,omitempty"`
}

// KubeRegistry is a registry's access, for a refresh's resolution of its
// images' tags.
type KubeRegistry struct {
	Host     string `json:"host"`
	Insecure bool   `json:"insecure"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// KubeRefreshEnd is how k8s.refresh_workload went: each tagged image,
// with its digest before, pinned or running, and the one that its tag
// names now, and whether anything changed.
type KubeRefreshEnd struct {
	Images  []KubeRefreshedImage `json:"images"`
	Changed bool                 `json:"changed"`
}

// KubeRefreshedImage is a container's image that a refresh resolved.
type KubeRefreshedImage struct {
	Container string `json:"container"`
	// Image is the image with its tag, without a digest.
	Image string `json:"image"`
	// Before is the digest that the template pinned, or that every
	// current pod ran, before; null when neither said.
	Before *string `json:"before"`
	Digest string  `json:"digest"`
}

// MaxWorkloadLogPods is how many of a workload's pods k8s.workload_logs
// follows at once.
const MaxWorkloadLogPods = 50

// KubeWorkloadLogsRequest asks for a workload's pods' log lines: a
// Deployment's, StatefulSet's, DaemonSet's, ReplicaSet's, Job's or
// CronJob's, by its kind and name, of every app container, or the one named,
// an init container too, with KubeLogsRequest's options, following the pods
// that start. A container that neither a pod nor the workload's template has
// is bad_request.
type KubeWorkloadLogsRequest struct {
	Namespace  string     `json:"namespace"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Container  string     `json:"container"`
	Follow     bool       `json:"follow"`
	Tail       *int       `json:"tail"`
	Since      *time.Time `json:"since"`
	Timestamps bool       `json:"timestamps"`
}

// KubeExecRequest asks for a command in a pod's container, run as it is,
// never through a shell, with a TTY of the size, or without.
type KubeExecRequest struct {
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Command   []string  `json:"command"`
	TTY       bool      `json:"tty"`
	Size      *TermSize `json:"size,omitempty"`
}
