package monitoringapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/protocol"
)

// The paths of a Kubernetes cluster's views (K8S-07).
const (
	NamespacesPath    = ClusterPath + "/namespaces"
	NamespacePath     = NamespacesPath + "/{namespace}"
	NamespacePodPath  = NamespacePath + "/pods/{pod}"
	NamespaceKindPath = NamespacePath + "/objects/{kind}/{name}"
)

// SwarmCluster is a Swarm project's cluster's health, with its cluster
// type.
type SwarmCluster struct {
	ClusterType string `json:"cluster_type" enum:"swarm" doc:"swarm."`
	ClusterHealth
}

// KubeCheck is a check's outcome.
type KubeCheck struct {
	OK      bool    `json:"ok"`
	Message *string `json:"message" doc:"Why it failed; null when it passed."`
}

func checkOf(c protocol.KubeCheck) KubeCheck {
	out := KubeCheck{OK: c.OK}
	if !c.OK || c.Message != "" {
		out.Message = new(c.Message)
	}
	return out
}

// KubeNodeCounts are a Kubernetes cluster's nodes, by Ready's status, and
// those under each pressure, and unschedulable.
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

// KubeControlPlaneNode is a control-plane node.
type KubeControlPlaneNode struct {
	Name           string     `json:"name"`
	Ready          string     `json:"ready" enum:"True,False,Unknown" doc:"Its Ready condition's status."`
	Roles          []string   `json:"roles"`
	KubeletVersion string     `json:"kubelet_version"`
	Etcd           *KubeCheck `json:"etcd" doc:"Its etcd member's health, where k3s says it with the node's condition EtcdIsVoter; else null."`
}

// KubeCluster is a Kubernetes project's cluster's health (K8S-07).
type KubeCluster struct {
	ClusterType      string                 `json:"cluster_type" enum:"kubernetes" doc:"kubernetes."`
	ServerVersion    string                 `json:"server_version" doc:"The API server's version, such as v1.37.3+k3s1."`
	VersionSupported bool                   `json:"version_supported" doc:"Whether it's of the versions that myLab supports, 1.35 to 1.37."`
	Ready            KubeCheck              `json:"ready" doc:"The API server's /readyz."`
	Nodes            KubeNodeCounts         `json:"nodes"`
	ControlPlane     []KubeControlPlaneNode `json:"control_plane"`
	Etcd             *KubeCheck             `json:"etcd" doc:"The API server's check of etcd, /readyz/etcd, or null where it has none. One that the workers' role doesn't allow, from a cluster formed or connected before K8S-12, isn't ok, and its message starts with forbidden: run k3s-cluster again, or labctl cluster connect again."`
	IngressClasses   []KubeClass            `json:"ingress_classes" doc:"The cluster's IngressClasses, which a distribution brings, or none, as kubeadm does (K8S-11); null from a worker older than K8S-11."`
	StorageClasses   []KubeClass            `json:"storage_classes" doc:"The cluster's StorageClasses, as ingress_classes."`
	Error            *string                `json:"error" doc:"The API server's message when it isn't ready; else null."`
	ObservedAt       time.Time              `json:"observed_at" doc:"When the worker answered."`
	Source           Source                 `json:"source"`
}

// KubeClass is an IngressClass or a StorageClass.
type KubeClass struct {
	Name    string `json:"name"`
	Default bool   `json:"default" doc:"Whether it's the cluster's default, by its annotation: what an Ingress or a PVC that names no class gets."`
}

// classesOf returns the API's form of a cluster's classes: nil for nil.
func classesOf(cs []protocol.KubeClass) []KubeClass {
	if cs == nil {
		return nil
	}
	out := make([]KubeClass, len(cs))
	for i, c := range cs {
		out[i] = KubeClass{Name: c.Name, Default: c.Default}
	}
	return out
}

// KubeClusterOf returns the API's form of a Kubernetes cluster's health.
func KubeClusterOf(h monitoring.KubeCluster) KubeCluster {
	out := KubeCluster{ClusterType: string(projects.Kubernetes), ServerVersion: h.ServerVersion,
		VersionSupported: h.VersionSupported, Ready: checkOf(h.Ready), Error: h.Error, ObservedAt: h.At,
		Source: sourceOf(h.Observed), ControlPlane: make([]KubeControlPlaneNode, len(h.ControlPlane)),
		IngressClasses: classesOf(h.IngressClasses), StorageClasses: classesOf(h.StorageClasses),
		Nodes: KubeNodeCounts{Total: h.Nodes.Total, Ready: h.Nodes.Ready, NotReady: h.Nodes.NotReady, Unknown: h.Nodes.Unknown,
			MemoryPressure: h.Nodes.MemoryPressure, DiskPressure: h.Nodes.DiskPressure, PIDPressure: h.Nodes.PIDPressure,
			Unschedulable: h.Nodes.Unschedulable}}
	for i, n := range h.ControlPlane {
		cp := KubeControlPlaneNode{Name: n.Name, Ready: n.Ready, Roles: append([]string{}, n.Roles...), KubeletVersion: n.KubeletVersion}
		if n.Etcd != nil {
			cp.Etcd = new(checkOf(*n.Etcd))
		}
		out.ControlPlane[i] = cp
	}
	if h.Etcd != nil {
		out.Etcd = new(checkOf(*h.Etcd))
	}
	return out
}

// ClusterView is a cluster's health, of either cluster type: a Swarm
// project's, or a Kubernetes project's, each with cluster_type, and never
// the other's fields.
type ClusterView struct {
	Swarm *SwarmCluster
	Kube  *KubeCluster
}

// MarshalJSON marshals the view that it holds.
func (v ClusterView) MarshalJSON() ([]byte, error) {
	if v.Kube != nil {
		return json.Marshal(v.Kube)
	}
	return json.Marshal(v.Swarm)
}

// Schema is oneOf a Swarm cluster's and a Kubernetes cluster's.
func (ClusterView) Schema(r huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{
		r.Schema(reflect.TypeFor[SwarmCluster](), true, ""),
		r.Schema(reflect.TypeFor[KubeCluster](), true, ""),
	}}
}

// SwarmNodes are a Swarm project's nodes, with its cluster type.
type SwarmNodes struct {
	ClusterType string `json:"cluster_type" enum:"swarm" doc:"swarm."`
	ClusterNodeList
}

// KubeCondition is a condition of a node, a workload or a pod.
type KubeCondition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status" enum:"True,False,Unknown"`
	Reason             *string    `json:"reason"`
	Message            *string    `json:"message"`
	LastTransitionTime *time.Time `json:"last_transition_time"`
}

func conditionsOf(cs []protocol.KubeCondition) []KubeCondition {
	out := make([]KubeCondition, len(cs))
	for i, c := range cs {
		out[i] = KubeCondition{Type: c.Type, Status: c.Status, Reason: orNil(c.Reason), Message: orNil(c.Message),
			LastTransitionTime: c.LastTransitionTime}
	}
	return out
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// KubeTaint is a node's taint.
type KubeTaint struct {
	Key    string  `json:"key"`
	Value  *string `json:"value"`
	Effect string  `json:"effect" enum:"NoSchedule,PreferNoSchedule,NoExecute"`
}

// KubeMetrics are a node's usage, from metrics-server.
type KubeMetrics struct {
	CPUMillicores int64 `json:"cpu_millicores"`
	MemoryBytes   int64 `json:"memory_bytes"`
}

// KubeNode is a Kubernetes node (K8S-07).
type KubeNode struct {
	Name             string            `json:"name"`
	Roles            []string          `json:"roles" doc:"Its roles, from its node-role.kubernetes.io labels, such as control-plane and etcd."`
	Conditions       []KubeCondition   `json:"conditions"`
	Unschedulable    bool              `json:"unschedulable"`
	InternalIP       string            `json:"internal_ip" doc:"The first of its addresses of the type InternalIP."`
	Addresses        []KubeNodeAddress `json:"addresses" nullable:"true" doc:"Every one of its addresses, as Kubernetes has them, such as InternalIP, ExternalIP and Hostname: null from a worker older than 0.6.0-rc.2.dev.6 (#224)."`
	PodCIDRs         []string          `json:"pod_cidrs" nullable:"true" doc:"Its pods' ranges, such as 10.42.0.0/24: null from a worker older than 0.6.0-rc.2.dev.6."`
	KubeletVersion   string            `json:"kubelet_version"`
	OSImage          string            `json:"os_image"`
	ContainerRuntime string            `json:"container_runtime"`
	Capacity         map[string]string `json:"capacity" doc:"Its resources, as Kubernetes writes their quantities, such as {\"cpu\": \"4\", \"memory\": \"8Gi\"}."`
	Allocatable      map[string]string `json:"allocatable"`
	Taints           []KubeTaint       `json:"taints"`
	Labels           map[string]string `json:"labels"`
	Metrics          *KubeMetrics      `json:"metrics" doc:"metrics-server's CPU and memory, or null, as metrics_error says why."`
	CreatedAt        time.Time         `json:"created_at"`
	Server           *Ref              `json:"server" doc:"The project's server that the node's labels mylab.project_id and mylab.server_id name; null otherwise, as for every node of a connected cluster. Host names never match."`
	Worker           *ClusterWorker    `json:"worker" doc:"The server's worker, and whether it's connected; null without one."`
	NoVitals         *string           `json:"no_vitals" doc:"Why the node has no vitals: a node that no server of the project names has no worker of the project's. Null for a node with a server."`
}

// KubeNodeAddress is one of a node's addresses (#224).
type KubeNodeAddress struct {
	Type    string `json:"type" doc:"InternalIP, ExternalIP, Hostname, InternalDNS or ExternalDNS."`
	Address string `json:"address"`
}

// KubeNodeOf returns the API's form of a node, which the inventory has
// too (K8S-10).
func KubeNodeOf(n monitoring.KubeNode) KubeNode {
	out := KubeNode{Name: n.Name, Roles: append([]string{}, n.Roles...), Conditions: conditionsOf(n.Conditions),
		Unschedulable: n.Unschedulable, InternalIP: n.InternalIP, KubeletVersion: n.KubeletVersion, OSImage: n.OSImage,
		PodCIDRs:         n.PodCIDRs,
		ContainerRuntime: n.ContainerRuntime, Capacity: n.Capacity, Allocatable: n.Allocatable, Labels: n.Labels,
		Taints: make([]KubeTaint, len(n.Taints)), CreatedAt: n.CreatedAt, Server: refOf(n.Server), NoVitals: orNil(n.NoVitals)}
	for i, t := range n.Taints {
		out.Taints[i] = KubeTaint{Key: t.Key, Value: orNil(t.Value), Effect: t.Effect}
	}
	if n.Addresses != nil {
		out.Addresses = make([]KubeNodeAddress, len(n.Addresses))
		for i, a := range n.Addresses {
			out.Addresses[i] = KubeNodeAddress{Type: a.Type, Address: a.Address}
		}
	}
	if m := n.Metrics; m != nil {
		out.Metrics = &KubeMetrics{CPUMillicores: m.CPUMillicores, MemoryBytes: m.MemoryBytes}
	}
	if w := n.Worker; w != nil {
		out.Worker = &ClusterWorker{ID: w.ID, Connected: w.Connected}
	}
	return out
}

// KubeNodes are a Kubernetes project's nodes (K8S-07).
type KubeNodes struct {
	ClusterType  string     `json:"cluster_type" enum:"kubernetes" doc:"kubernetes."`
	Items        []KubeNode `json:"items"`
	MetricsError *string    `json:"metrics_error" doc:"Why every node's metrics are null, such as metrics-server not answering; null when they're there."`
	Truncated    bool       `json:"truncated"`
	ObservedAt   time.Time  `json:"observed_at"`
	Source       Source     `json:"source"`
}

// KubeNodesOf returns the API's form of a Kubernetes project's nodes.
func KubeNodesOf(l monitoring.KubeNodes) KubeNodes {
	out := KubeNodes{ClusterType: string(projects.Kubernetes), Items: make([]KubeNode, len(l.Items)),
		MetricsError: orNil(l.MetricsError), Truncated: l.Truncated, ObservedAt: l.At, Source: sourceOf(l.Observed)}
	for i, n := range l.Items {
		out.Items[i] = KubeNodeOf(n)
	}
	return out
}

// NodesView is a cluster's nodes, of either cluster type.
type NodesView struct {
	Swarm *SwarmNodes
	Kube  *KubeNodes
}

// MarshalJSON marshals the view that it holds.
func (v NodesView) MarshalJSON() ([]byte, error) {
	if v.Kube != nil {
		return json.Marshal(v.Kube)
	}
	return json.Marshal(v.Swarm)
}

// Schema is oneOf a Swarm cluster's nodes and a Kubernetes cluster's.
func (NodesView) Schema(r huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{
		r.Schema(reflect.TypeFor[SwarmNodes](), true, ""),
		r.Schema(reflect.TypeFor[KubeNodes](), true, ""),
	}}
}

// KubeNamespace is a namespace of the cluster (K8S-07).
type KubeNamespace struct {
	Name         string            `json:"name"`
	Phase        string            `json:"phase" enum:"Active,Terminating"`
	Managed      bool              `json:"managed" doc:"Whether myLab manages it: a namespace of the project's (K8S-04), with myLab's labels."`
	NamespaceID  *string           `json:"namespace_id" doc:"The project's namespace's ID, when myLab manages it; else null."`
	Workloads    *int              `json:"workloads" doc:"Its workloads, a Deployment's ReplicaSets and a CronJob's Jobs folded in; null from a worker older than K8S-07."`
	Pods         *int              `json:"pods" doc:"Its pods; null from a worker older than K8S-07."`
	PodsNotReady *int              `json:"pods_not_ready" doc:"Its pods that aren't ready, but those that succeeded; null from a worker older than K8S-07."`
	Labels       map[string]string `json:"labels"`
	CreatedAt    time.Time         `json:"created_at"`
}

// KubeNamespaceOf returns the API's form of a namespace, which the
// inventory has too (K8S-10).
func KubeNamespaceOf(n monitoring.KubeNamespace) KubeNamespace {
	return KubeNamespace{Name: n.Name, Phase: n.Phase, Managed: n.Managed, NamespaceID: orNil(n.NamespaceID),
		Workloads: n.Workloads, Pods: n.Pods, PodsNotReady: n.PodsNotReady, Labels: n.Labels, CreatedAt: n.CreatedAt}
}

// KubeNamespaceList is every namespace of the cluster.
type KubeNamespaceList struct {
	Items      []KubeNamespace `json:"items"`
	Truncated  bool            `json:"truncated"`
	ObservedAt time.Time       `json:"observed_at"`
	Source     Source          `json:"source"`
}

// KubeNamespacesOf returns the API's form of the cluster's namespaces.
func KubeNamespacesOf(l monitoring.KubeNamespaces) KubeNamespaceList {
	out := KubeNamespaceList{Items: make([]KubeNamespace, len(l.Items)), Truncated: l.Truncated, ObservedAt: l.At,
		Source: sourceOf(l.Observed)}
	for i, n := range l.Items {
		out.Items[i] = KubeNamespaceOf(n)
	}
	return out
}

// KubeResourceRef is an object's resource (K8S-05), which its label
// mylab.resource_id names.
type KubeResourceRef struct {
	ID   string  `json:"id"`
	Name *string `json:"name" doc:"The resource's name; null when the project no longer has it."`
}

// KubePod is a pod of a tree.
type KubePod struct {
	Name       string           `json:"name"`
	Phase      string           `json:"phase" enum:"Pending,Running,Succeeded,Failed,Unknown"`
	Ready      int              `json:"ready" doc:"Its ready containers."`
	Containers int              `json:"containers"`
	Restarts   int32            `json:"restarts"`
	Node       string           `json:"node"`
	IP         string           `json:"ip"`
	CreatedAt  time.Time        `json:"created_at"`
	Resource   *KubeResourceRef `json:"resource" doc:"Its resource, by its label mylab.resource_id, which a pod inherits from its template; null when it's not managed by myLab."`
	Reason     *string          `json:"reason" doc:"Why it isn't ready, such as ImagePullBackOff or CrashLoopBackOff: its first container's that isn't, or the pod's own; \"\" for a ready pod; null from a worker older than K8S-10."`
}

// KubeWorkload is a workload of a tree.
type KubeWorkload struct {
	Kind       string           `json:"kind" enum:"Deployment,ReplicaSet,StatefulSet,DaemonSet,Job,CronJob"`
	Name       string           `json:"name"`
	Ready      int32            `json:"ready" doc:"Its ready pods; a CronJob's active Jobs."`
	Desired    int32            `json:"desired"`
	Images     []string         `json:"images"`
	Conditions []KubeCondition  `json:"conditions" doc:"Its status's conditions; null from a worker older than K8S-07."`
	Schedule   *string          `json:"schedule" doc:"A CronJob's schedule; else null."`
	Pods       []KubePod        `json:"pods" doc:"Every pod of it, a Deployment's ReplicaSets' folded in."`
	Jobs       []KubeWorkload   `json:"jobs" doc:"A CronJob's Jobs; [] for the others."`
	CreatedAt  time.Time        `json:"created_at"`
	Resource   *KubeResourceRef `json:"resource" doc:"Its resource, by its label mylab.resource_id; null when it's not managed by myLab."`
}

// KubeServicePort is a Service's port.
type KubeServicePort struct {
	Name       *string `json:"name"`
	Protocol   string  `json:"protocol"`
	Port       int32   `json:"port"`
	TargetPort string  `json:"target_port"`
	NodePort   *int32  `json:"node_port"`
}

// KubeService is a Service of a tree.
type KubeService struct {
	Name           string            `json:"name"`
	Type           string            `json:"type" enum:"ClusterIP,NodePort,LoadBalancer,ExternalName"`
	ClusterIP      string            `json:"cluster_ip"`
	Ports          []KubeServicePort `json:"ports"`
	Pods           []string          `json:"pods" doc:"The pods that its selector selects, by name, which are under their workloads too."`
	ReadyEndpoints int               `json:"ready_endpoints"`
	CreatedAt      time.Time         `json:"created_at"`
	Resource       *KubeResourceRef  `json:"resource"`
}

// KubeIngressPath is an Ingress's path.
type KubeIngressPath struct {
	Host    string `json:"host"`
	Path    string `json:"path"`
	Service string `json:"service"`
	Port    string `json:"port"`
}

// KubeIngress is an Ingress of a tree.
type KubeIngress struct {
	Name      string            `json:"name"`
	Class     *string           `json:"class"`
	Hosts     []string          `json:"hosts"`
	Paths     []KubeIngressPath `json:"paths"`
	TLSHosts  []string          `json:"tls_hosts" nullable:"true" doc:"The hosts that its TLS serves, spec.tls[].hosts, each once, [] for none: a host among them is served over HTTPS, the others over HTTP. Null from a worker older than 0.7.0-rc.1.dev.16 (UI-53), which doesn't say."`
	CreatedAt time.Time         `json:"created_at"`
	Resource  *KubeResourceRef  `json:"resource"`
}

// KubeObjectRef is another object of a tree.
type KubeObjectRef struct {
	Group     string           `json:"group" doc:"Its API group; \"\" for the core group."`
	Version   string           `json:"version"`
	Kind      string           `json:"kind"`
	Name      string           `json:"name"`
	CreatedAt time.Time        `json:"created_at"`
	Resource  *KubeResourceRef `json:"resource"`
}

// KubeTree is a namespace's tree (K8S-07).
type KubeTree struct {
	Namespace     string          `json:"namespace"`
	ClusterDomain *string         `json:"cluster_domain" doc:"The cluster's DNS domain, such as cluster.local, as CoreDNS's configuration names it: a Service's name in the cluster is <service>.<namespace>.svc.<domain>. Null when the worker can't read it, or is older than 0.6.0-rc.2.dev.21 (#223): the domain is then most likely cluster.local, Kubernetes' default."`
	Managed       bool            `json:"managed" doc:"Whether myLab manages the namespace."`
	Workloads     []KubeWorkload  `json:"workloads"`
	Services      []KubeService   `json:"services"`
	Ingresses     []KubeIngress   `json:"ingresses"`
	Objects       []KubeObjectRef `json:"objects" doc:"Every other object of the namespace that the worker can list, by kind, but Secrets, which myLab never shows."`
	Standalone    []KubePod       `json:"standalone" doc:"The pods that no workload of the tree owns."`
	Truncated     bool            `json:"truncated" doc:"Whether pods or objects were left out: past 2,000 pods, 5,000 objects, or a message's size."`
	Unlisted      []string        `json:"unlisted" doc:"The kinds that the worker couldn't list, with why, such as widgets.example.com: forbidden."`
	ObservedAt    time.Time       `json:"observed_at"`
	Source        Source          `json:"source"`
}

// treeBuilder maps a worker's tree to the API's, naming its resources.
type treeBuilder struct{ resources map[string]string }

func (b treeBuilder) resource(m protocol.KubeMeta) *KubeResourceRef {
	if m.ResourceID == "" {
		return nil
	}
	ref := &KubeResourceRef{ID: m.ResourceID}
	if name, ok := b.resources[m.ResourceID]; ok {
		ref.Name = &name
	}
	return ref
}

func (b treeBuilder) pods(ps []protocol.KubePod) []KubePod {
	out := make([]KubePod, len(ps))
	for i, p := range ps {
		out[i] = KubePod{Name: p.Name, Phase: p.Phase, Ready: p.Ready, Containers: p.Containers, Restarts: p.Restarts,
			Node: p.Node, IP: p.IP, CreatedAt: p.CreatedAt, Resource: b.resource(p.KubeMeta), Reason: p.Reason}
	}
	return out
}

func (b treeBuilder) workloads(ws []protocol.KubeWorkload) []KubeWorkload {
	out := make([]KubeWorkload, len(ws))
	for i, w := range ws {
		kw := KubeWorkload{Kind: w.Kind, Name: w.Name, Ready: w.Ready, Desired: w.Desired, Images: append([]string{}, w.Images...),
			Schedule: orNil(w.Schedule), Pods: b.pods(w.Pods), Jobs: b.workloads(w.Jobs), CreatedAt: w.CreatedAt,
			Resource: b.resource(w.KubeMeta)}
		if w.Conditions != nil {
			kw.Conditions = conditionsOf(w.Conditions)
		}
		out[i] = kw
	}
	return out
}

// KubeTreeOf returns the API's form of a namespace's tree.
func KubeTreeOf(t monitoring.KubeTree) KubeTree {
	b := treeBuilder{resources: t.Resources}
	out := KubeTree{Namespace: t.Namespace, ClusterDomain: orNil(t.ClusterDomain), Managed: t.Managed, Workloads: b.workloads(t.Workloads),
		Services: make([]KubeService, len(t.Services)), Ingresses: make([]KubeIngress, len(t.Ingresses)),
		Objects: make([]KubeObjectRef, len(t.Objects)), Standalone: b.pods(t.Standalone), Truncated: t.Truncated,
		Unlisted: append([]string{}, t.Unlisted...), ObservedAt: t.At, Source: sourceOf(t.Observed)}
	for i, s := range t.Services {
		ks := KubeService{Name: s.Name, Type: s.Type, ClusterIP: s.ClusterIP, Ports: make([]KubeServicePort, len(s.Ports)),
			Pods: append([]string{}, s.Pods...), ReadyEndpoints: s.ReadyEndpoints, CreatedAt: s.CreatedAt, Resource: b.resource(s.KubeMeta)}
		for j, p := range s.Ports {
			kp := KubeServicePort{Name: orNil(p.Name), Protocol: p.Protocol, Port: p.Port, TargetPort: p.TargetPort}
			if p.NodePort != 0 {
				kp.NodePort = new(p.NodePort)
			}
			ks.Ports[j] = kp
		}
		out.Services[i] = ks
	}
	for i, in := range t.Ingresses {
		ki := KubeIngress{Name: in.Name, Class: orNil(in.Class), Hosts: append([]string{}, in.Hosts...),
			Paths: make([]KubeIngressPath, len(in.Paths)), CreatedAt: in.CreatedAt, Resource: b.resource(in.KubeMeta)}
		if in.TLSHosts != nil {
			// An older worker's is nil, which stays null: it doesn't say.
			ki.TLSHosts = append([]string{}, in.TLSHosts...)
		}
		for j, p := range in.Paths {
			ki.Paths[j] = KubeIngressPath{Host: p.Host, Path: p.Path, Service: p.Service, Port: p.Port}
		}
		out.Ingresses[i] = ki
	}
	for i, o := range t.Objects {
		out.Objects[i] = KubeObjectRef{Group: o.Group, Version: o.Version, Kind: o.Kind, Name: o.Name, CreatedAt: o.CreatedAt,
			Resource: b.resource(o.KubeMeta)}
	}
	return out
}

// KubeTermination is a container's previous end.
type KubeTermination struct {
	Reason     string     `json:"reason"`
	ExitCode   int32      `json:"exit_code"`
	FinishedAt *time.Time `json:"finished_at"`
}

// KubeContainer is a pod's container.
type KubeContainer struct {
	Name            string           `json:"name"`
	Image           string           `json:"image" doc:"The spec's image, as written."`
	ImageDigest     *string          `json:"image_digest" doc:"The digest of the image that runs, sha256: and 64 lower-case hex characters, as MON-04's; null before it has started."`
	Ready           bool             `json:"ready"`
	Restarts        int32            `json:"restarts"`
	State           string           `json:"state" enum:"waiting,running,terminated"`
	StateReason     *string          `json:"state_reason" doc:"Why it's waiting or terminated, such as ImagePullBackOff or Completed; else null."`
	StartedAt       *time.Time       `json:"started_at"`
	LastTermination *KubeTermination `json:"last_termination" doc:"Its previous container's end: its reason and exit code; null without one."`
}

// KubeOwner is an owner of a pod.
type KubeOwner struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// KubeEvent is an event about a pod.
type KubeEvent struct {
	Type    string     `json:"type" enum:"Normal,Warning"`
	Reason  string     `json:"reason"`
	Message string     `json:"message"`
	Count   int32      `json:"count"`
	First   *time.Time `json:"first"`
	Last    *time.Time `json:"last"`
	Source  *string    `json:"source"`
}

// KubePodDetail is a pod's detail (K8S-07).
type KubePodDetail struct {
	Namespace      string            `json:"namespace"`
	Name           string            `json:"name"`
	Phase          string            `json:"phase" enum:"Pending,Running,Succeeded,Failed,Unknown"`
	Reason         *string           `json:"reason"`
	Message        *string           `json:"message"`
	Node           string            `json:"node"`
	NodeServer     *Ref              `json:"node_server" doc:"The project's server of its node, by the node's labels; null otherwise."`
	IPs            []string          `json:"ips"`
	Labels         map[string]string `json:"labels"`
	Conditions     []KubeCondition   `json:"conditions"`
	InitContainers []KubeContainer   `json:"init_containers"`
	Containers     []KubeContainer   `json:"containers"`
	Owners         []KubeOwner       `json:"owners" doc:"Its chain of owners, the nearest first, such as its ReplicaSet, then their Deployment."`
	Events         []KubeEvent       `json:"events" doc:"The namespace's events about it, the newest first."`
	CreatedAt      time.Time         `json:"created_at"`
	Resource       *KubeResourceRef  `json:"resource"`
	ObservedAt     time.Time         `json:"observed_at"`
	Source         Source            `json:"source"`
}

func containersOf(cs []protocol.KubeContainer) []KubeContainer {
	out := make([]KubeContainer, len(cs))
	for i, c := range cs {
		kc := KubeContainer{Name: c.Name, Image: c.Image, ImageDigest: monitoring.ImageDigest(c.ImageID), Ready: c.Ready,
			Restarts: c.Restarts, State: c.State, StateReason: orNil(c.StateReason), StartedAt: c.StartedAt}
		if t := c.LastTermination; t != nil {
			kc.LastTermination = &KubeTermination{Reason: t.Reason, ExitCode: t.ExitCode, FinishedAt: t.FinishedAt}
		}
		out[i] = kc
	}
	return out
}

// KubePodOf returns the API's form of a pod's detail, naming its resource.
func KubePodOf(p monitoring.KubePod) KubePodDetail {
	out := KubePodDetail{Namespace: p.Namespace, Name: p.Name, Phase: p.Phase, Reason: orNil(p.Reason), Message: orNil(p.Message),
		Node: p.Node, NodeServer: refOf(p.NodeServer), IPs: append([]string{}, p.IPs...), Labels: p.Labels,
		Conditions: conditionsOf(p.Conditions), InitContainers: containersOf(p.InitContainers),
		Containers: containersOf(p.Containers), Owners: make([]KubeOwner, len(p.Owners)), Events: make([]KubeEvent, len(p.Events)),
		CreatedAt: p.CreatedAt, Resource: treeBuilder{resources: p.Resources}.resource(p.KubeMeta), ObservedAt: p.At,
		Source: sourceOf(p.Observed)}
	for i, o := range p.Owners {
		out.Owners[i] = KubeOwner{Kind: o.Kind, Name: o.Name}
	}
	for i, e := range p.Events {
		out.Events[i] = KubeEvent{Type: e.Type, Reason: e.Reason, Message: e.Message, Count: e.Count, First: e.First, Last: e.Last,
			Source: orNil(e.Source)}
	}
	return out
}

// KubeObjectYAML is an object's YAML (K8S-07).
type KubeObjectYAML struct {
	Namespace  string    `json:"namespace"`
	Kind       string    `json:"kind" doc:"Its kind, as the path named it: Kind.group, or Kind for the core group."`
	Name       string    `json:"name"`
	YAML       string    `json:"yaml" doc:"The object as YAML, without its managedFields, as the API server has it."`
	ObservedAt time.Time `json:"observed_at"`
	Source     Source    `json:"source"`
}

type namespaceInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The namespace's name."`
}

type podInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The namespace's name."`
	Pod       string `path:"pod" doc:"The pod's name."`
}

type objectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The namespace's name."`
	Kind      string `path:"kind" doc:"The object's kind and API group, Kind.group, such as Deployment.apps or Ingress.networking.k8s.io, or Kind alone for the core group, such as Service."`
	Name      string `path:"name" doc:"The object's name."`
	Version   string `query:"version" doc:"The API version to read it at, such as v1; the cluster's preferred one when it's left out."`
}

type (
	namespacesOutput struct{ Body KubeNamespaceList }
	treeOutput       struct{ Body KubeTree }
	podOutput        struct{ Body KubePodDetail }
	objectOutput     struct{ Body KubeObjectYAML }
)

// kubeLiveDoc is a Kubernetes view's common description.
const kubeLiveDoc = " The answer comes from a worker of the project with Kubernetes credentials, from its watch-based " +
	"caches, which the master asks within 10 seconds, and the next one once after a dropped connection, a busy worker " +
	"or an API server that it can't reach: observed_at says when it answered, and source which worker it was. Nothing " +
	"is stored, and nothing stored is ever served instead: with no such worker, the answer is a 503 cluster_unavailable, " +
	"and a worker that doesn't answer in time is a 504 worker_timeout."

func registerKube[I, O any](a *api.API, id, path, summary, doc string, h func(context.Context, *I) (*O, error)) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: id, Method: http.MethodGet, Path: path, Summary: summary, Description: doc + kubeLiveDoc,
			Tags:   []string{"Cluster"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		},
		Permission:  string(rbac.MonitoringRead),
		ClusterType: api.ClusterKubernetes,
	}, h)
}

// registerKubernetes registers the views of a Kubernetes cluster (K8S-07),
// each x-cluster-type: kubernetes.
func registerKubernetes(a *api.API, s *monitoring.Service) {
	registerKube(a, "list-cluster-namespaces", NamespacesPath, "List the cluster's namespaces",
		"Lists every namespace of the cluster, by name, those that myLab doesn't manage included, such as kube-system: "+
			"each with whether myLab manages it, and then its namespace's ID, its phase, and its counts of workloads, "+
			"pods and pods that aren't ready.",
		func(ctx context.Context, in *projectInput) (*namespacesOutput, error) {
			l, err := s.KubeNamespaces(ctx, in.ProjectID)
			if err != nil {
				return nil, err
			}
			return &namespacesOutput{Body: KubeNamespacesOf(l)}, nil
		})

	registerKube(a, "get-cluster-namespace", NamespacePath, "Get a namespace's tree",
		"Returns the namespace as a tree: its workloads, Deployments, ReplicaSets without one, StatefulSets, "+
			"DaemonSets, Jobs and CronJobs, each with its conditions and every one of its pods, a Deployment's "+
			"ReplicaSets folded in, and a CronJob's Jobs under it; its Services, each with the pods that it selects; its "+
			"Ingresses, with their hosts, paths and Services; every other object, by kind, but Secrets, which myLab "+
			"never shows; and the pods that no workload owns. Each object that its label mylab.resource_id names a "+
			"resource of has it, with its name; the others are not managed by myLab. A namespace that the cluster "+
			"hasn't is a 404 not_found.",
		func(ctx context.Context, in *namespaceInput) (*treeOutput, error) {
			t, err := s.KubeNamespaceTree(ctx, in.ProjectID, in.Namespace)
			if err != nil {
				return nil, err
			}
			return &treeOutput{Body: KubeTreeOf(t)}, nil
		})

	registerKube(a, "get-cluster-pod", NamespacePodPath, "Get a pod",
		"Returns the pod: its containers and init containers, each with its image and the digest that runs, its state "+
			"and its previous end's reason and exit code, and its restarts; its conditions, its node with its server, "+
			"its IPs, its chain of owners, and its events, the newest first. A pod that the cluster hasn't is a 404 "+
			"not_found.",
		func(ctx context.Context, in *podInput) (*podOutput, error) {
			p, err := s.KubePod(ctx, in.ProjectID, in.Namespace, in.Pod)
			if err != nil {
				return nil, err
			}
			return &podOutput{Body: KubePodOf(p)}, nil
		})

	registerKube(a, "get-cluster-object", NamespaceKindPath, "Get an object's YAML",
		"Returns an object of the namespace as YAML, without its managedFields, as the API server has it, through a "+
			"worker: {kind} is Kind.group, such as Deployment.apps, or Kind alone for the core group, such as Service. "+
			"A Secret is a 404 not_found, without asking the cluster, so that this endpoint never confirms that one "+
			"exists; so is an object, or a kind, that the cluster hasn't.",
		func(ctx context.Context, in *objectInput) (*objectOutput, error) {
			o, err := s.KubeObject(ctx, in.ProjectID, in.Namespace, in.Kind, in.Version, in.Name)
			if err != nil {
				return nil, err
			}
			return &objectOutput{Body: KubeObjectYAML{Namespace: in.Namespace, Kind: in.Kind, Name: in.Name,
				YAML: strings.TrimRight(o.YAML, "\n") + "\n", ObservedAt: o.At, Source: sourceOf(o.Observed)}}, nil
		})
}
