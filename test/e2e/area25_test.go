//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// runStarted matches the line with which labctl run --follow names its run.
var runStarted = regexp.MustCompile(`The run ([0-9a-f-]{36}) started\.`)

// recapUnchanged matches a host's line of Ansible's recap that changed
// nothing.
func recapUnchanged(host string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(host) + ` +: ok=[0-9]+ +changed=0 +unreachable=0 +failed=0 `)
}

// areaKubernetesCluster: k3s-cluster forms e2e-k8s's Kubernetes cluster on
// vm-5, its control plane, and vm-6, an agent (K8S-02), after worker-install:
// first refused for a blocked port, before anything is installed, then a dry
// run, the run, the cluster as k3s sees it, the worker's credentials, and a
// run again, which changes nothing.
func areaKubernetesCluster(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	lab := func(want int, args ...string) result {
		t.Helper()
		return s.lab2(t, admin, want, append(args, k8s...)...)
	}

	// e2e-k8s's servers: vm-5 and vm-6 left e2e-b in area 14.
	key := s.labObj(t, admin, append([]string{"ssh-key", "create", "e2e-k8s", "--generate"}, k8s...)...).str("public_key")
	for n, role := range map[int]string{5: "manager", 6: "worker"} {
		s.authorize(t, n, key)
		name := fmt.Sprintf("vm-%d", n)
		srv := s.labObj(t, admin, append([]string{"server", "create", name, "--address", s.vmAddress(t, n), "--ssh-user", "root",
			"--ssh-key", "e2e-k8s", "--cluster-role", role, "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, n)}, k8s...)...)
		s.setID("server", name+" of e2e-k8s", srv.str("id"))
	}

	b := s.labObj(t, admin, append([]string{"builtin-playbook", "get", "k3s-cluster"}, k8s...)...)
	mustEqual(t, "builtin-playbook get k3s-cluster: its cluster type", b.str("cluster_type"), "kubernetes")
	mustEqual(t, "builtin-playbook get k3s-cluster: its parameters", strings.Join(names(toObjs(b.get("parameters")), "name"), " "),
		"k3s_version rotate_worker_credentials")
	// It's for Kubernetes projects, and swarm-cluster for Swarm ones.
	s.labRefused(t, admin, "builtin_cluster_type_mismatch", "run", "k3s-cluster", "--builtin", "--project", "e2e")

	res := lab(0, "run", "worker-install", "--builtin", "--follow")
	mustContain(t, "worker-install's output in e2e-k8s", res.stdout, "vm-5: connected, worker "+s.cfg.version,
		"vm-6: connected, worker "+s.cfg.version)

	// A blocked port fails the run before anything is installed, and names
	// every blocked path.
	res = func() result {
		s.vm(t, 5, "iptables", "-I", "INPUT", "-p", "tcp", "--dport", "6443", "-j", "DROP")
		defer s.vm(t, 5, "iptables", "-D", "INPUT", "-p", "tcp", "--dport", "6443", "-j", "DROP")
		return lab(1, "run", "k3s-cluster", "--builtin", "--follow")
	}()
	mustContain(t, "k3s-cluster's output with 6443/tcp blocked on vm-5", res.stdout,
		"k3s-cluster changed nothing", "vm-6 -> vm-5 ("+s.vmAddress(t, 5)+") 6443/tcp: timed out")
	s.noK3s(t)

	// A dry run checks, says what it would do, and changes nothing.
	res = lab(0, "run", "k3s-cluster", "--builtin", "--check", "--follow")
	mustContain(t, "k3s-cluster's dry run", res.stdout,
		"Check mode: vm-5 is a control-plane node: the run would install k3s",
		"Check mode: vm-6 is an agent: the run would install k3s", "check mode: no worker was restarted")
	s.noK3s(t)

	res = lab(0, "run", "k3s-cluster", "--builtin", "--follow")
	m := runStarted.FindStringSubmatch(res.stderr)
	if m == nil {
		t.Fatalf("labctl run named no run: %s", res.stderr)
	}
	run := s.labObj(t, admin, append([]string{"playbook-run", "get", m[1]}, k8s...)...)
	mustEqual(t, "k3s-cluster's run", run.str("status"), "succeeded")
	mustContain(t, "k3s-cluster's Verify", res.stdout,
		"Verify, with the worker's credentials:", "vm-5: a Ready node", "vm-6: a Ready node",
		"the worker may list pods: yes, list Secrets: no, create Deployments outside myLab's namespaces: no",
		"vm-5: the worker is connected, with its kubeconfig",
		"vm-6: the worker is connected; an agent's worker has no kubeconfig")

	// The cluster, as k3s sees it in vm-5, only read: two Ready nodes, each
	// labelled with its server.
	var nodes struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct{ Type, Status string } `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(s.vm(t, 5, "k3s", "kubectl", "get", "nodes", "-o", "json")), &nodes); err != nil {
		t.Fatal(err)
	}
	ready := map[string]string{}
	for _, n := range nodes.Items {
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready[n.Metadata.Labels["mylab.server_id"]] = n.Metadata.Name
			}
		}
		mustEqual(t, n.Metadata.Name+"'s project", n.Metadata.Labels["mylab.project_id"], s.id(t, "project", "e2e-k8s"))
	}
	for _, name := range []string{"vm-5", "vm-6"} {
		mustEqual(t, name+"'s node", ready[s.id(t, "server", name+" of e2e-k8s")], name)
	}
	mustEqual(t, "the nodes", len(nodes.Items), 2)

	// The worker's kubeconfig, on the control plane only, and what its
	// credentials may do.
	mustEqual(t, "vm-5's worker kubeconfig", strings.TrimSpace(s.vm(t, 5, "stat", "-c", "%a %U", "/var/lib/mylab-worker/kubeconfig")),
		"600 mylab-worker")
	if _, _, code := s.shCode(t, "vm-6", "test", "-e", "/var/lib/mylab-worker/kubeconfig"); code == 0 {
		t.Error("vm-6, an agent, has a worker kubeconfig")
	}
	as := "system:serviceaccount:mylab-system:mylab-worker"
	// It changes the cluster-scoped objects of the kinds that a project
	// allows, which the master decides (K8S-14).
	for check, want := range map[string]string{"list secrets": "no", "list pods": "yes", "create deployments": "no",
		"patch customresourcedefinitions": "yes", "escalate clusterroles": "yes"} {
		out, _, _ := s.shCode(t, "vm-5", append([]string{"k3s", "kubectl", "auth", "can-i"},
			append(strings.Fields(check), "--as", as, "-A")...)...)
		mustEqual(t, "can the worker "+check, strings.TrimSpace(out), want)
	}
	// The API server's health checks, and no other non-resource URL
	// (K8S-12).
	for path, want := range map[string]string{"/readyz": "yes", "/readyz/etcd": "yes", "/metrics": "no", "/logs": "no"} {
		out, _, _ := s.shCode(t, "vm-5", "k3s", "kubectl", "auth", "can-i", "get", path, "--as", as)
		mustEqual(t, "can the worker get "+path, strings.TrimSpace(out), want)
	}

	// The workers' Kubernetes (K8S-03): vm-5's, on the control plane, has
	// credentials whose API server answers, and serves k8s.*; vm-6's, an
	// agent's, has none. A worker that worker-install upgrades in place
	// keeps them.
	s.kubernetesWorkers(t, admin)
	lab(0, "run", "worker-install", "--builtin", "--follow")
	s.kubernetesWorkers(t, admin)

	s.namespaces(t, admin)

	// The secrets area looks for the join token and the worker's token.
	s.secret("the k3s join token", strings.TrimSpace(s.vm(t, 5, "cat", "/var/lib/rancher/k3s/server/token")))
	s.secret("the worker's Kubernetes token", strings.TrimSpace(s.vm(t, 5, "sed", "-n", "s/^ *token: //p", "/var/lib/mylab-worker/kubeconfig")))

	// Running it again changes nothing.
	res = lab(0, "run", "k3s-cluster", "--builtin", "--follow")
	for _, host := range []string{"vm-5", "vm-6"} {
		if !recapUnchanged(host).MatchString(res.stdout) {
			t.Errorf("k3s-cluster again changed something on %s:\n%s", host, res.stdout)
		}
	}
}

// kubernetesWorkers waits until e2e-k8s's workers say what they reach of
// the cluster: vm-5's, on the control plane, ready, with k3s's version,
// which it supports, and the k8s.* commands; vm-6's, an agent's, absent,
// without them.
func (s *suite) kubernetesWorkers(t *testing.T, u *user) {
	t.Helper()
	k8sCommands := func(w obj) []string {
		var out []string
		for _, c := range w.strs("capabilities") {
			if strings.HasPrefix(c, "k8s.") {
				out = append(out, c)
			}
		}
		return out
	}
	want := "k8s.apply k8s.cluster_health k8s.create_namespace k8s.delete_namespace k8s.dry_run k8s.exec k8s.get_object " +
		"k8s.get_pod k8s.list_namespaces k8s.list_nodes k8s.logs k8s.namespace_tree k8s.object_owners k8s.refresh_workload k8s.remove " +
		"k8s.restart_workload k8s.workload_logs"
	waitFor(t, time.Minute, "vm-5's worker serving k8s.*, and vm-6's without", func() (bool, string) {
		ws := s.activeWorkers(t, u, "--project", "e2e-k8s")
		cp, agent := ws["vm-5"], ws["vm-6"]
		saw := fmt.Sprintf("vm-5: %s %v; vm-6: %s %v", cp.str("facts.kubernetes.state"), k8sCommands(cp),
			agent.str("facts.kubernetes.state"), k8sCommands(agent))
		return cp.str("facts.kubernetes.state") == "ready" && strings.Join(k8sCommands(cp), " ") == want &&
			agent.str("facts.kubernetes.state") == "absent" && len(k8sCommands(agent)) == 0, saw
	})
	cp := s.activeWorkers(t, u, "--project", "e2e-k8s")["vm-5"]
	mustEqual(t, "vm-5's node", cp.str("facts.kubernetes.node_name"), "vm-5")
	mustEqual(t, "vm-5's node on the control plane", cp.str("facts.kubernetes.control_plane"), "true")
	mustEqual(t, "the cluster's version", cp.str("facts.kubernetes.server_version"), k3sVersion)
	mustEqual(t, "the cluster's version, supported", cp.str("facts.kubernetes.version_supported"), "true")
}

// namespaces: e2e-k8s's namespaces (K8S-04), which myLab creates in the
// cluster, with its labels and the worker's RoleBinding, and deletes from
// it. shop stays, for area 23, which deletes it before e2e-k8s.
func (s *suite) namespaces(t *testing.T, admin *user) {
	t.Helper()
	k8s := []string{"--project", "e2e-k8s"}
	ns := s.labObj(t, admin, append([]string{"namespace", "create", "shop", "--description", "The shop"}, k8s...)...)
	mustEqual(t, "namespace create shop: its name", ns.str("name"), "shop")
	mustEqual(t, "namespace create shop: its description", ns.str("description"), "The shop")
	s.setID("namespace", "shop", ns.str("id"))
	if find(s.labObj(t, admin, append([]string{"namespace", "list"}, k8s...)...).items(), "name", "shop") == nil {
		t.Error("namespace list has no shop")
	}
	// The worker answers from its caches, which see the namespace a moment
	// after it's created.
	waitFor(t, 30*time.Second, "shop in the cluster", func() (bool, string) {
		got := s.labObj(t, admin, append([]string{"namespace", "get", "shop"}, k8s...)...)
		return got.str("in_cluster") == "true", got.str("in_cluster")
	})

	// In vm-5, the namespace has myLab's labels, and the worker's
	// RoleBinding, which lets it write there, and nowhere else.
	var nsObj struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(s.vm(t, 5, "k3s", "kubectl", "get", "namespace", "shop", "-o", "json")), &nsObj); err != nil {
		t.Fatal(err)
	}
	mustEqual(t, "shop's label app.kubernetes.io/managed-by", nsObj.Metadata.Labels["app.kubernetes.io/managed-by"], "mylab")
	mustEqual(t, "shop's label mylab.project_id", nsObj.Metadata.Labels["mylab.project_id"], s.id(t, "project", "e2e-k8s"))
	mustEqual(t, "shop's label mylab.namespace_id", nsObj.Metadata.Labels["mylab.namespace_id"], ns.str("id"))
	mustEqual(t, "shop's RoleBinding", strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "get", "rolebinding",
		"mylab-worker", "-o", `jsonpath={.roleRef.kind}/{.roleRef.name} {.subjects[0].namespace}/{.subjects[0].name}`)),
		"ClusterRole/mylab-worker-manage mylab-system/mylab-worker")
	as := "system:serviceaccount:mylab-system:mylab-worker"
	for _, nsName := range []string{"shop", "default"} {
		out, _, _ := s.shCode(t, "vm-5", "k3s", "kubectl", "auth", "can-i", "create", "deployments", "-n", nsName, "--as", as)
		want := map[string]string{"shop": "yes", "default": "no"}[nsName]
		mustEqual(t, "can the worker create Deployments in "+nsName, strings.TrimSpace(out), want)
	}

	for _, name := range []string{"kube-test", "default"} {
		s.labRefused(t, admin, "namespace_name_reserved", append([]string{"namespace", "create", name}, k8s...)...)
	}
	got := s.labObj(t, admin, append([]string{"namespace", "update", "shop", "--description", "Shop"}, k8s...)...)
	mustEqual(t, "namespace update shop: its description", got.str("description"), "Shop")

	// A namespace's deletion takes what's in it, and needs its name.
	s.labObj(t, admin, append([]string{"namespace", "create", "scratch"}, k8s...)...)
	s.labRefused(t, admin, "confirmation_mismatch", append([]string{"namespace", "delete", "scratch", "--confirm", "shop"}, k8s...)...)
	mustEqual(t, "namespace delete scratch",
		s.lab(t, admin, append([]string{"namespace", "delete", "scratch", "--confirm", "scratch"}, k8s...)...), "Namespace deleted.\n")
	if _, _, code := s.shCode(t, "vm-5", "k3s", "kubectl", "get", "namespace", "scratch"); code == 0 {
		t.Error("the namespace scratch is still in the cluster")
	}
	if find(s.labObj(t, admin, append([]string{"namespace", "list"}, k8s...)...).items(), "name", "scratch") != nil {
		t.Error("namespace list still has scratch")
	}

	// A Swarm project has no namespaces.
	s.labRefused(t, admin, "cluster_type_mismatch", "namespace", "list", "--project", "e2e")
}

// k3sVersion is k3s-cluster's default k3s_version.
const k3sVersion = "v1.37.3+k3s1"

// noK3s fails t when vm-5 or vm-6 has k3s.
func (s *suite) noK3s(t *testing.T) {
	t.Helper()
	for _, vm := range []string{"vm-5", "vm-6"} {
		if _, _, code := s.shCode(t, vm, "test", "-e", "/usr/local/bin/k3s"); code == 0 {
			t.Fatalf("%s has k3s", vm)
		}
	}
}
