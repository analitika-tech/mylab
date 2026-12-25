//go:build e2e

package e2e

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// extKubeconfig is the customer's admin kubeconfig in the client: ext-k8s's
// own, for its name in the suite's network.
const extKubeconfig = "/e2e/ext-admin.yaml"

// extShell is a busybox container beside whoami's, which has no shell, for
// labctl exec.
const extShell = `        - name: shell
          image: registry:5000/busybox:1.38.0
          command: [sleep, "86400"]
          resources:
            requests:
              cpu: 10m
              memory: 16Mi
---
apiVersion: v1
kind: Service`

// edgeFile names an IngressClass that ext-k8s hasn't: it has no ingress
// controller, as a kubeadm cluster has none.
const edgeFile = `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: edge
  namespace: shop
spec:
  ingressClassName: nginx
  rules:
    - host: edge.shop.test
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: whoami
                port:
                  number: 80
`

// areaConnectedCluster: a customer's existing Kubernetes cluster, ext-k8s,
// which the suite never forms, connected (K8S-11). The customer's admin
// runs labctl cluster connect with their own kubeconfig, which never
// reaches the master: the workers run inside the cluster, and the project
// works on it as on a formed one. Disconnecting removes myLab from it, and
// leaves the workloads.
func areaConnectedCluster(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	ext := []string{"--project", "e2e-ext"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, ext...)...)
	}
	labIn := func(want int, stdin string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, args: append(args, ext...), stdin: []byte(stdin), want: want})
	}
	kubectl := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(s.sh(t, "ext-k8s", append([]string{"kubectl"}, args...)...))
	}

	adminKubeconfig(t, s)
	customerDNS(t, s)

	p := s.labObj(t, admin, "project", "create", "e2e-ext", "--cluster-type", "kubernetes", "--cluster-source", "connected",
		"--description", "The end-to-end suite's connected cluster")
	mustEqual(t, "project create e2e-ext: its cluster's source", p.str("cluster_source"), "connected")
	s.setID("project", "e2e-ext", p.str("id"))
	// No built-in forms a connected cluster's nodes.
	s.labRefused(t, admin, "builtin_cluster_source_mismatch", append([]string{"run", "k3s-cluster", "--builtin"}, ext...)...)
	// Before connecting: no server needed, and connecting is what to do.
	inv := s.labObj(t, admin, append([]string{"inventory", "-o", "json"}, ext...)...)
	if attentionItem(inv, "no_servers", "") != nil || !strings.Contains(inv.str("attention.items"), "labctl cluster connect --kubeconfig") {
		t.Errorf("e2e-ext's attention before connecting: %s", inv.str("attention.items"))
	}

	// Connecting, with the suite's CA, which issued mylab.test's
	// certificate.
	out := lab("cluster", "connect", "--kubeconfig", extKubeconfig, "--ca-file", "/usr/local/share/ca-certificates/mylab-e2e.crt")
	mustContain(t, "cluster connect", out, "Namespace mylab-system applied", "ClusterRole mylab-worker-read applied",
		"StatefulSet mylab-system/mylab-worker applied", "Secret mylab-system/mylab-worker-state-0 created",
		"runs 2 workers of mylab-worker:"+s.cfg.version)
	first := s.inClusterWorkers(t, admin)
	mustEqual(t, "the workers' pods", strings.Join(sortedKeys(first), " "), "mylab-worker-0 mylab-worker-1")
	// The workers' ServiceAccount: it reads everything but Secrets, and
	// writes only in the namespaces that myLab manages.
	as := "--as=system:serviceaccount:mylab-system:mylab-worker"
	for check, want := range map[string]string{
		"list pods --all-namespaces":                       "yes",
		"get secrets -n kube-system":                       "no",
		"create deployments -n default":                    "no",
		"get secrets/mylab-worker-state-0 -n mylab-system": "yes",
		"get secrets/mylab-worker-join -n mylab-system":    "no",
		"get /readyz/etcd":                                 "yes",
		"get /metrics":                                     "no",
		// No cluster-scoped write without --cluster-scoped (K8S-14).
		"patch customresourcedefinitions": "no",
		"escalate clusterroles":           "no",
	} {
		args := append([]string{"kubectl", "auth", "can-i"}, strings.Fields(check)...)
		got, _, _ := s.shCode(t, "ext-k8s", append(args, as)...)
		mustEqual(t, "the worker's ServiceAccount may "+check, strings.TrimSpace(got), want)
	}
	// The pods meet Pod Security's restricted profile, which mylab-system
	// enforces: they run.
	mustEqual(t, "mylab-system's Pod Security", kubectl("get", "namespace", "mylab-system", "-o",
		"jsonpath={.metadata.labels.pod-security\\.kubernetes\\.io/enforce}"), "restricted")

	// Running it again changes nothing that runs: the same workers.
	out = lab("cluster", "connect", "--kubeconfig", extKubeconfig, "--ca-file", "/usr/local/share/ca-certificates/mylab-e2e.crt")
	mustContain(t, "cluster connect, again", out, "Secret mylab-system/mylab-worker-state-0 kept",
		"Secret mylab-system/mylab-worker-state-1 kept")
	again := s.inClusterWorkers(t, admin)
	for pod, id := range first {
		mustEqual(t, "the worker of "+pod+" after connecting again", again[pod], id)
	}
	// --output yaml prints the manifests, which the cluster accepts, and
	// applies nothing: the harness only reads.
	yaml := labIn(0, "", "cluster", "connect", "--kubeconfig", extKubeconfig, "-o", "yaml")
	mustContain(t, "cluster connect -o yaml", yaml.stdout, "kind: StatefulSet", "kind: ClusterRoleBinding")
	mustContain(t, "cluster connect -o yaml says that it holds a token", yaml.stderr, "join token")
	mustContain(t, "kubectl apply --dry-run=server of the manifests",
		s.shIn(t, "ext-k8s", []byte(yaml.stdout), "kubectl", "apply", "--dry-run=server", "-f", "-"),
		"statefulset.apps/mylab-worker configured (server dry run)")

	// Its health: etcd's check reads, or the API server has none, and it's
	// never one that the workers' role refuses (K8S-12).
	var health obj
	waitFor(t, time.Minute, "the connected cluster's health", func() (bool, string) {
		health = s.labObj(t, admin, append([]string{"cluster", "get"}, ext...)...)
		return health.str("ready.ok") == "true", health.str("ready.message")
	})
	if e := health.get("etcd"); e != nil && (health.str("etcd.ok") != "true" || health.get("etcd.message") != nil) {
		t.Errorf("cluster get on the connected cluster: etcd is %v", e)
	}

	// The project works on the cluster, as area 26's does.
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	labIn(0, strings.TrimSpace(string(password))+"\n", "registry", "create", "lab", "--url", "http://registry:5000",
		"--username", "lab", "--password-file", "-")
	mustContain(t, "namespace create shop", lab("namespace", "create", "shop"), "shop")
	parts := strings.SplitN(s.sh(t, "client", "cat", whoamiFile), "---\napiVersion: v1\nkind: Service", 2)
	whoami := parts[0] + extShell + parts[1]
	res := labIn(0, whoami, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")
	mustContain(t, "resource apply whoami --deploy --follow", res.stdout, "Deployment shop/whoami created",
		"Deployment shop/whoami: 1 of 1 updated, 1 available")
	mustContain(t, "cluster tree --namespace shop", lab("cluster", "tree", "--namespace", "shop"),
		"Deployment whoami  1/1", "Service whoami")
	for _, n := range s.labObj(t, admin, append([]string{"node", "list", "-o", "json"}, ext...)...).items() {
		if n.get("server") != nil || n.str("no_vitals") == "" {
			t.Errorf("the node %s has the server %v and no_vitals %q", n.str("name"), n.get("server"), n.str("no_vitals"))
		}
	}
	pod := kubectl("-n", "shop", "get", "pods", "-l", "app=whoami", "-o", "jsonpath={.items[0].metadata.name}")
	mustContain(t, "logs of whoami", lab("logs", "deployment/whoami", "--namespace", "shop", "-c", "whoami", "--tail", "5"),
		"Starting up on port 80")
	mustEqual(t, "exec in whoami's pod", s.lab(t, admin, withProject([]string{"exec", "pod/" + pod, "--namespace", "shop",
		"-c", "shell", "--", "hostname"}, "e2e-ext")...), pod+"\n")

	// The preview shows Pod Security's refusals, which a namespace that the
	// customer's admin restricts would give whoami's pods.
	kubectl("label", "namespace", "shop", "pod-security.kubernetes.io/enforce=restricted")
	res = labIn(0, "", "resource", "diff", "whoami")
	mustContain(t, "resource diff whoami in a restricted namespace", res.stdout, "Deployment shop/whoami: unchanged",
		"warning: ", "PodSecurity")
	kubectl("label", "namespace", "shop", "pod-security.kubernetes.io/enforce-")

	// The inventory: the workers inside the cluster, which has no
	// metrics-server, and an Ingress of a class that it hasn't.
	labIn(0, edgeFile, "resource", "apply", "-f", "-", "--resource", "edge")
	inv = s.labObj(t, admin, append([]string{"inventory", "-o", "json"}, ext...)...)
	mustEqual(t, "the inventory: the cluster is connected", inv.str("kubernetes.connected"), "true")
	mustEqual(t, "the inventory: the workers inside the cluster", len(toObjs(inv.get("kubernetes.workers.items"))), 2)
	for code, about := range map[string]string{"ingress_class_missing": "shop/edge", "metrics_unavailable": ""} {
		if attentionItem(inv, code, about) == nil {
			t.Errorf("e2e-ext's attention has no %s about %q: %s", code, about, inv.str("attention.items"))
		}
	}
	if attentionItem(inv, "no_servers", "") != nil {
		t.Errorf("e2e-ext's attention has no_servers: %s", inv.str("attention.items"))
	}
	mustContain(t, "inventory of e2e-ext", lab("inventory"), "### Workers inside the cluster", "`mylab-worker-0`",
		"Ingress classes: none")
	mustEqual(t, "resource delete edge", lab("resource", "delete", "edge"), "Resource deleted.\n")
	// The admin's credentials never reach the master: not in its data.
	s.masterHasNone(t, "the connected cluster's admin key", s.extAdminKey)

	// Disconnecting: the workers are revoked, and myLab leaves the
	// cluster, but for shop and what runs in it.
	out = lab("cluster", "disconnect", "--kubeconfig", extKubeconfig)
	mustContain(t, "cluster disconnect", out, "Revoked 2 workers", "The namespace shop stays")
	for _, w := range s.labObj(t, admin, append([]string{"worker", "list", "-o", "json"}, ext...)...).items() {
		mustEqual(t, "the worker "+w.str("hostname")+"'s revocation", w.str("revoked_reason"), "disconnected")
	}
	waitFor(t, 2*time.Minute, "mylab-system gone from ext-k8s", func() (bool, string) {
		_, errOut, code := s.shCode(t, "ext-k8s", "kubectl", "get", "namespace", "mylab-system")
		return code != 0 && strings.Contains(errOut, "NotFound"), errOut
	})
	mustEqual(t, "whoami after the disconnect", kubectl("-n", "shop", "get", "deployment", "whoami", "-o",
		"jsonpath={.status.readyReplicas}"), "1")

	// Connecting again, to delete what the project has: a project's
	// namespaces need a worker to go.
	lab("cluster", "connect", "--kubeconfig", extKubeconfig, "--ca-file", "/usr/local/share/ca-certificates/mylab-e2e.crt")
	s.inClusterWorkers(t, admin)
	s.lab2(t, admin, 0, append([]string{"resource", "undeploy", "whoami", "--confirm", "whoami", "--follow"}, ext...)...)
	mustEqual(t, "resource delete whoami", lab("resource", "delete", "whoami"), "Resource deleted.\n")
	mustEqual(t, "namespace delete shop", lab("namespace", "delete", "shop", "--confirm", "shop"), "Namespace deleted.\n")
	lab("cluster", "disconnect", "--kubeconfig", extKubeconfig)
	mustEqual(t, "project delete e2e-ext", s.lab(t, admin, "project", "delete", "e2e-ext", "--confirm", "e2e-ext"),
		"Project deleted.\n")
}

// adminKubeconfig gives the client the customer's admin kubeconfig, and
// keeps its client key among the secrets that area 22 looks for.
func adminKubeconfig(t *testing.T, s *suite) {
	t.Helper()
	raw := s.sh(t, "ext-k8s", "cat", "/etc/rancher/k3s/k3s.yaml")
	m := regexp.MustCompile(`client-key-data: (\S+)`).FindStringSubmatch(raw)
	if m == nil {
		t.Fatal("ext-k8s's kubeconfig has no client-key-data")
	}
	key, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	s.extAdminKey = strings.TrimSpace(string(key))
	s.secret("the connected cluster's admin key", s.extAdminKey)
	kubeconfig := strings.Replace(raw, "https://127.0.0.1:6443", "https://ext-k8s:6443", 1)
	s.shIn(t, "client", []byte(kubeconfig), "sh", "-c", "cat > "+extKubeconfig+" && chmod 0644 "+extKubeconfig)
}

// customerDNS lets ext-k8s's pods resolve mylab.test, as a customer's DNS
// does: a CoreDNS server block of its own, for the master's name alone.
func customerDNS(t *testing.T, s *suite) {
	t.Helper()
	ip := strings.Fields(s.sh(t, "client", "getent", "hosts", "mylab.test"))[0]
	cm := `apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
data:
  mylab.server: |
    mylab.test:53 {
      hosts {
        ` + ip + ` mylab.test
      }
    }
`
	s.shIn(t, "ext-k8s", []byte(cm), "kubectl", "apply", "-f", "-")
	s.sh(t, "ext-k8s", "kubectl", "-n", "kube-system", "rollout", "restart", "deployment/coredns")
	s.sh(t, "ext-k8s", "kubectl", "-n", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=2m")
}

// inClusterWorkers waits for the two workers inside ext-k8s, connected, in
// the cluster, with the k8s.* commands, and returns their IDs by pod.
func (s *suite) inClusterWorkers(t *testing.T, u *user) map[string]string {
	t.Helper()
	ids := map[string]string{}
	waitFor(t, 4*time.Minute, "two workers inside ext-k8s, connected", func() (bool, string) {
		clear(ids)
		var saw []string
		for _, w := range s.labObj(t, u, "worker", "list", "--project", "e2e-ext", "-o", "json").items() {
			if w.str("status") != "active" {
				continue
			}
			saw = append(saw, w.str("hostname")+" "+w.str("connected")+" "+w.str("facts.kubernetes.state"))
			if w.str("connected") == "true" && w.str("in_cluster") == "true" && w.str("facts.kubernetes.in_cluster") == "true" &&
				w.str("server_id") == "" && strings.Contains(w.str("capabilities"), "k8s.namespace_tree") {
				ids[w.str("hostname")] = w.str("id")
			}
		}
		return len(ids) == 2, strings.Join(saw, "; ")
	})
	return ids
}

// masterHasNone fails the test when the master's data directory holds the
// value: its database, its WAL, its keys.
func (s *suite) masterHasNone(t *testing.T, what, value string) {
	t.Helper()
	for _, needle := range []string{value, base64.StdEncoding.EncodeToString([]byte(value))} {
		got := s.shIn(t, "master", []byte(needle), "sh", "-c", `p="$(cat)"; grep -rlF -e "$p" /var/lib/mylab || true`)
		if strings.TrimSpace(got) != "" {
			t.Errorf("the master's data has %s: %s", what, got)
		}
	}
}

// sortedKeys returns a map's keys, sorted.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
