package monitoringapi_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/monitoring/monitoringapi"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/protocol"
)

func keys(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Each view of either cluster type has its cluster_type, and never the
// other's fields (K8S-07).
func TestViewsByClusterType(t *testing.T) {
	swarm := keys(t, monitoringapi.ClusterView{Swarm: &monitoringapi.SwarmCluster{ClusterType: "swarm",
		ClusterHealth: monitoringapi.HealthOf(orchestrator.ClusterHealth{Quorum: true})}})
	kube := keys(t, monitoringapi.ClusterView{Kube: new(monitoringapi.KubeClusterOf(monitoring.KubeCluster{
		KubeClusterHealth: protocol.KubeClusterHealth{ServerVersion: "v1.37.3+k3s1", Ready: protocol.KubeCheck{OK: true}}}))})
	if swarm["cluster_type"] != "swarm" || swarm["quorum"] != true || swarm["server_version"] != nil {
		t.Errorf("a Swarm cluster is %v", swarm)
	}
	if kube["cluster_type"] != "kubernetes" || kube["server_version"] != "v1.37.3+k3s1" || kube["quorum"] != nil || kube["managers"] != nil {
		t.Errorf("a Kubernetes cluster is %v", kube)
	}

	ov := monitoring.Overview{ClusterType: projects.Kubernetes, ObservedAt: time.Now(), Cluster: monitoring.OverviewCluster{Available: true},
		Kube: &monitoring.KubeOverview{Nodes: monitoring.KubeNodes{Items: []monitoring.KubeNode{{KubeNode: protocol.KubeNode{Name: "vm-5"},
			NoVitals: monitoring.NoServerReason}}}, Namespaces: monitoring.KubeNamespaces{Items: []monitoring.KubeNamespace{
			{KubeNamespace: protocol.KubeNamespace{Name: "shop"}, Managed: true, NamespaceID: "ns-1"}}}}}
	snap := keys(t, monitoringapi.SnapshotOf(ov, time.Now()))
	for _, k := range []string{"services", "stacks", "attention", "attention_total"} {
		if _, ok := snap[k]; ok {
			t.Errorf("a Kubernetes snapshot has %s: %v", k, snap)
		}
	}
	if snap["cluster_type"] != "kubernetes" || len(snap["nodes"].([]any)) != 1 || len(snap["namespaces"].([]any)) != 1 {
		t.Errorf("a Kubernetes snapshot is %v", snap)
	}
	if node := snap["nodes"].([]any)[0].(map[string]any); !strings.Contains(node["no_vitals"].(string), "mylab.server_id") {
		t.Errorf("a node without a server is %v", node)
	}
	swarmSnap := keys(t, monitoringapi.SnapshotOf(monitoring.Overview{ObservedAt: time.Now()}, time.Now()))
	if swarmSnap["cluster_type"] != "swarm" || swarmSnap["namespaces"] != nil {
		t.Errorf("a Swarm snapshot is %v", swarmSnap)
	}
	if _, ok := swarmSnap["services"]; !ok {
		t.Errorf("a Swarm snapshot lost services: %v", swarmSnap)
	}
}

// A container's image ID gives its digest, as MON-04's image_digest has
// it; a kind is Kind.group.
func TestDigestAndKind(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	for id, want := range map[string]string{"registry:5000/whoami@" + d: d, d: d, "": "", "docker.io/x@sha256:short": ""} {
		got := monitoring.ImageDigest(id)
		if (got == nil) != (want == "") || got != nil && *got != want {
			t.Errorf("the digest of %q is %v, want %q", id, got, want)
		}
	}
	for s, want := range map[string][2]string{"Deployment.apps": {"apps", "Deployment"}, "Service": {"", "Service"},
		"Ingress.networking.k8s.io": {"networking.k8s.io", "Ingress"}} {
		if g, k := monitoring.ParseKind(s); g != want[0] || k != want[1] {
			t.Errorf("ParseKind(%q) = %q, %q", s, g, k)
		}
	}
}

// An Ingress's TLS hosts pass through the tree (UI-53): [] for none, and
// null from an older worker, which doesn't say, so that nobody guesses.
func TestKubeTreeIngressTLSHosts(t *testing.T) {
	tree := monitoring.KubeTree{KubeNamespaceTree: protocol.KubeNamespaceTree{Namespace: "shop", Ingresses: []protocol.KubeIngress{
		{KubeMeta: protocol.KubeMeta{Name: "secure"}, Hosts: []string{"a.example.test"}, TLSHosts: []string{"a.example.test"}},
		{KubeMeta: protocol.KubeMeta{Name: "plain"}, Hosts: []string{"b.example.test"}, TLSHosts: []string{}},
		{KubeMeta: protocol.KubeMeta{Name: "older"}, Hosts: []string{"c.example.test"}},
	}}}
	ings := keys(t, monitoringapi.KubeTreeOf(tree))["ingresses"].([]any)
	want := []string{`["a.example.test"]`, `[]`, `null`}
	for i, in := range ings {
		b, err := json.Marshal(in.(map[string]any)["tls_hosts"])
		if err != nil || string(b) != want[i] {
			t.Errorf("Ingress %d's tls_hosts are %s, want %s", i, b, want[i])
		}
	}
}
