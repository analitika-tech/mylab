package namespaces

import (
	"context"

	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/protocol"
)

// KubernetesCluster is the Cluster of the Kubernetes orchestrator: every
// call goes to a worker of the project that serves its command (K8S-03).
type KubernetesCluster struct {
	Orchestrator *orchestrator.Kubernetes
}

var _ Cluster = KubernetesCluster{}

// Create asks a worker to create the namespace, with k8s.create_namespace.
func (c KubernetesCluster) Create(ctx context.Context, projectID string, ns protocol.KubeNamespaceSpec) (bool, error) {
	resp, _, err := orchestrator.KubernetesCall(ctx, c.Orchestrator, projectID, protocol.K8sCreateNamespace, ns)
	return resp.Created, err
}

// Delete asks a worker to delete the namespace, with k8s.delete_namespace,
// whose deadline is DeleteTimeout: the worker waits until it's gone.
func (c KubernetesCluster) Delete(ctx context.Context, projectID string, ns protocol.KubeNamespaceSpec) (bool, error) {
	resp, _, err := orchestrator.KubernetesCallFor(ctx, c.Orchestrator, projectID, protocol.K8sDeleteNamespace, ns,
		DeleteTimeout)
	return resp.Existed, err
}

// Namespaces asks a worker for the cluster's namespaces, which it answers
// from its caches, as it last saw them.
func (c KubernetesCluster) Namespaces(ctx context.Context, projectID string) (map[string]string, error) {
	list, _, err := orchestrator.KubernetesCall(ctx, c.Orchestrator, projectID, protocol.K8sListNamespaces, protocol.Empty{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(list.Items))
	for _, ns := range list.Items {
		id := ""
		if ns.Labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab {
			id = ns.Labels[protocol.LabelNamespaceID]
		}
		out[ns.Name] = id
	}
	return out, nil
}
