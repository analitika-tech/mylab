package orchestrator

import (
	"context"

	"github.com/analitika-tech/mylab/protocol"
)

// The Kubernetes orchestrator's reads of a project's cluster (K8S-07),
// which the monitoring serves: each goes to a worker that serves the
// command, as KubernetesCall routes it, and returns the worker's answer,
// from its watch-based caches, with the worker that gave it.

// KubeClusterHealth asks k8s.cluster_health.
func (k *Kubernetes) KubeClusterHealth(ctx context.Context, projectID string) (protocol.KubeClusterHealth, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sClusterHealth, protocol.Empty{})
}

// KubeNodes asks k8s.list_nodes.
func (k *Kubernetes) KubeNodes(ctx context.Context, projectID string) (protocol.KubeNodeList, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sListNodes, protocol.Empty{})
}

// KubeNamespaces asks k8s.list_namespaces.
func (k *Kubernetes) KubeNamespaces(ctx context.Context, projectID string) (protocol.KubeNamespaceList, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sListNamespaces, protocol.Empty{})
}

// KubeNamespaceTree asks k8s.namespace_tree of the namespace.
func (k *Kubernetes) KubeNamespaceTree(ctx context.Context, projectID, namespace string) (protocol.KubeNamespaceTree, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: namespace})
}

// KubePod asks k8s.get_pod of the pod.
func (k *Kubernetes) KubePod(ctx context.Context, projectID, namespace, name string) (protocol.KubePodDetail, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sGetPod, protocol.KubePodRequest{Namespace: namespace, Name: name})
}

// KubeObject asks k8s.get_object of the object.
func (k *Kubernetes) KubeObject(ctx context.Context, projectID string, req protocol.KubeObjectRequest) (protocol.KubeObject, Target, error) {
	return KubernetesCall(ctx, k, projectID, protocol.K8sGetObject, req)
}
