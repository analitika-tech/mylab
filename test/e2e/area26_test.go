//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// whoamiFile is whoami, a Deployment, its Service and an Ingress in shop;
// tickerFile ticker, a Deployment of two containers, and its Secret;
// waiterFile waiter, a Deployment whose pod waits in an init container;
// addressesFile echo, a Deployment, its Service and a headless one;
// ingressesFile two Ingresses, one whose TLS serves its host.
const (
	whoamiFile    = "/e2e/k8s/whoami.yaml"
	tickerFile    = "/e2e/k8s/ticker.yaml"
	waiterFile    = "/e2e/k8s/waiter.yaml"
	addressesFile = "/e2e/k8s/addresses.yaml"
	ingressesFile = "/e2e/k8s/ingresses.yaml"
)

// areaKubernetesResources: e2e-k8s's resources (K8S-05), files of Kubernetes
// objects with revisions: whoami saved, changed and restored; each refusal
// with its code; a secret variable in a Secret's stringData; a resource
// deleted; and a Swarm project, which has none.
func areaKubernetesResources(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, k8s...)...)
	}
	labIn := func(want int, stdin string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, args: append(args, k8s...), stdin: []byte(stdin), want: want})
	}

	mustContain(t, "resource validate whoami.yaml", lab("resource", "validate", "-f", whoamiFile), "whoami.yaml is valid.")
	r := s.labObj(t, admin, append([]string{"resource", "apply", "-f", whoamiFile}, k8s...)...)
	mustEqual(t, "resource apply: its name, after the file", r.str("name"), "whoami")
	mustEqual(t, "resource apply: its revision", r.str("latest_revision.number"), "1")
	var kinds []string
	for _, o := range toObjs(r.get("objects")) {
		kinds = append(kinds, o.str("kind")+" "+o.str("namespace")+"/"+o.str("name"))
	}
	mustEqual(t, "resource apply: its objects", strings.Join(kinds, ", "),
		"Deployment shop/whoami, Ingress shop/whoami, Service shop/whoami")
	s.setID("resource", "whoami", r.str("id"))

	// A change of the replicas is revision 2; the same file again saves
	// nothing.
	original := s.sh(t, "client", "cat", whoamiFile)
	two := strings.Replace(original, "replicas: 1", "replicas: 2", 1)
	r = labIn(0, two, "resource", "apply", "-f", "-", "--resource", "whoami", "-o", "json").obj(t)
	mustEqual(t, "resource apply of 2 replicas: its revision", r.str("latest_revision.number"), "2")
	res := labIn(0, two, "resource", "apply", "-f", "-", "--resource", "whoami")
	mustContain(t, "resource apply of the same file", res.stderr, "Resource whoami is unchanged, at revision 2.")
	revs := s.labObj(t, admin, append([]string{"revision", "list", "whoami"}, k8s...)...).items()
	var numbers []string
	for _, r := range revs {
		numbers = append(numbers, r.str("number"))
	}
	mustEqual(t, "revision list whoami, newest first", strings.Join(numbers, " "), "2 1")
	first := s.labObj(t, admin, append([]string{"revision", "get", "whoami", "1"}, k8s...)...)
	mustEqual(t, "revision get whoami 1: its content", first.str("content"), original)
	mustContain(t, "resource list --namespace shop", lab("resource", "list", "--namespace", "shop"), "whoami")
	got := s.labObj(t, admin, append([]string{"resource", "update", "whoami", "--description", "whoami, in shop"}, k8s...)...)
	mustEqual(t, "resource update whoami: its description", got.str("description"), "whoami, in shop")
	mustContain(t, "resource get whoami", lab("resource", "get", "whoami"), "Deployment", "Ingress", "Service")

	// The refusals, each with its code, at its place.
	refused := func(what, file, name, code string) {
		t.Helper()
		res := labIn(3, file, "resource", "apply", "-f", "-", "--resource", name)
		mustContain(t, what, res.stderr, ": "+code+": ", "resource_invalid")
	}
	refused("a ClusterRole", "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: reader\n",
		"reader", "cluster_scoped_kind")
	refused("an object in default", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: default\n",
		"settings", "namespace_unknown")
	refused("a second resource with whoami's Deployment", strings.SplitN(original, "---", 2)[0], "copy", "object_owned")
	envFile := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: db-client\n  namespace: shop\nspec:\n  selector:\n" +
		"    matchLabels: {app: db-client}\n  template:\n    metadata:\n      labels: {app: db-client}\n    spec:\n" +
		"      containers:\n        - name: client\n          image: registry:5000/busybox:1.38.0\n" +
		"          env:\n            - name: PASSWORD\n              value: ${DB_PASSWORD}\n"
	s.run(t, call{user: admin, args: append([]string{"variable", "create", "DB_PASSWORD", "--secret", "--value-file", "-"}, k8s...),
		stdin: []byte("e2e-k8s-db-password\n")})
	refused("a secret variable in a Deployment's env", envFile, "db-client", "secret_variable_not_allowed")
	secretFile := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: shop\nstringData:\n  password: ${DB_PASSWORD}\n" //nolint:gosec // G101: a reference, not a credential.
	r = labIn(0, secretFile, "resource", "apply", "-f", "-", "--resource", "db-secret", "-o", "json").obj(t)
	mustEqual(t, "a secret variable in a Secret's stringData: the resource's revision", r.str("latest_revision.number"), "1")

	// A restore is a new revision.
	restored := s.labObj(t, admin, append([]string{"revision", "restore", "whoami", "1"}, k8s...)...)
	mustEqual(t, "revision restore whoami 1: its number", restored.str("number"), "3")
	mustEqual(t, "revision restore whoami 1: restored_from", restored.str("restored_from"), "1")

	// A resource that was never deployed is deleted at once; shop, which
	// whoami uses, can't be.
	mustEqual(t, "resource delete db-secret", lab("resource", "delete", "db-secret"), "Resource deleted.\n")
	ns := s.labObj(t, admin, append([]string{"namespace", "get", "shop"}, k8s...)...)
	mustEqual(t, "namespace get shop: its resources", strings.Join(names(toObjs(ns.get("resources")), "name"), " "), "whoami")
	s.labRefused(t, admin, "namespace_in_use", append([]string{"namespace", "delete", "shop", "--confirm", "shop"}, k8s...)...)

	// A Swarm project has no resources.
	s.labRefused(t, admin, "cluster_type_mismatch", "resource", "list", "--project", "e2e")

	deployResources(t, s, original)
}

// The objects that the deploys of area 26 add to whoami.yaml (K8S-06): a
// ConfigMap with a plain variable, a Secret with a secret one, which a
// busybox container beside whoami reads, since whoami's image has no
// shell; and a PVC that no pod uses.
const (
	whoamiConfig = `---
apiVersion: v1
kind: ConfigMap
metadata:
  name: whoami-config
  namespace: shop
data:
  GREETING: "${GREETING}"
---
apiVersion: v1
kind: Secret
metadata:
  name: whoami-secret
  namespace: shop
stringData:
  API_KEY: "${API_KEY}"
`
	whoamiShell = `        - name: shell
          image: registry:5000/busybox:1.38.0
          command: [sleep, "86400"]
          envFrom:
            - configMapRef:
                name: whoami-config
            - secretRef:
                name: whoami-secret
          resources:
            requests:
              cpu: 10m
              memory: 16Mi
---
apiVersion: v1
kind: Service`
	whoamiPVC = `---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: whoami-data
  namespace: shop
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 16Mi
`
)

// deployResources: whoami deployed (K8S-06): previewed, deployed through
// the private registry's pull secret, its pods Ready and its Service
// answering; a ConfigMap's and a Secret's values in its pods, and a changed
// variable that rolls them out; an Ingress pruned and a PVC kept; a broken
// image that fails, while a second deploy is refused; a dry run that saves
// nothing; and undeploys, without and with the volumes. original is
// whoami.yaml, whose content is whoami's latest revision.
func deployResources(t *testing.T, s *suite, original string) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, k8s...)...)
	}
	labIn := func(want int, stdin string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, args: append(args, k8s...), stdin: []byte(stdin), want: want})
	}
	kubectl := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(s.vm(t, 5, append([]string{"k3s", "kubectl", "-n", "shop"}, args...)...))
	}
	missing := func(what string, args ...string) {
		t.Helper()
		out, errOut, code := s.shCode(t, "vm-5", append([]string{"k3s", "kubectl", "-n", "shop", "get"}, args...)...)
		if code == 0 || !strings.Contains(errOut, "NotFound") {
			t.Errorf("%s: kubectl get %v exited with %d: %s%s", what, args, code, out, errOut)
		}
	}
	whoamiID := s.id(t, "resource", "whoami")

	// The preview of a resource that was never deployed: its three objects
	// to create, and the exit of a change.
	res := labIn(2, "", "resource", "diff", "whoami")
	mustContain(t, "resource diff whoami", res.stdout, "Deployment shop/whoami: created", "Service shop/whoami: created",
		"Ingress shop/whoami: created")

	// The lab's registry refuses an anonymous pull: e2e-k8s's credentials
	// reach the cluster as the pull secret.
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	labIn(0, strings.TrimSpace(string(password))+"\n", "registry", "create", "lab", "--url", "http://registry:5000",
		"--username", "lab", "--password-file", "-")
	res = labIn(0, "", "deploy", "whoami", "--follow")
	mustContain(t, "deploy whoami --follow", res.stdout, "[mylab] deploying revision 3 of the resource whoami",
		"[mylab] pull secrets of the registries: registry:5000", "Deployment shop/whoami created",
		"Deployment shop/whoami: 1 of 1 updated, 1 available")
	deps := s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items()
	mustEqual(t, "deployment list whoami: the deploy's status", deps[0].str("status"), "succeeded")
	mustEqual(t, "deployment list whoami: its resource", deps[0].str("resource_id"), whoamiID)
	mustEqual(t, "whoami's ready replicas, in vm-5", kubectl("get", "deployment", "whoami", "-o", "jsonpath={.status.readyReplicas}"), "1")
	ip := kubectl("get", "service", "whoami", "-o", "jsonpath={.spec.clusterIP}")
	mustContain(t, "whoami through its Service, from vm-5", s.vm(t, 5, "curl", "-sS", "--max-time", "10", "http://"+ip+"/"),
		"Hostname: whoami-")
	mustContain(t, "whoami's pull secret", kubectl("get", "deployment", "whoami", "-o",
		"jsonpath={.spec.template.spec.imagePullSecrets[*].name}"), "mylab-pull-")
	s.labRefused(t, admin, "resource_deployed", append([]string{"resource", "delete", "whoami"}, k8s...)...)
	monitorKubernetes(t, s, whoamiID)
	logsAndTerminals(t, s)
	clusterAddresses(t, s)
	ingressURLs(t, s)
	initContainerTerminals(t, s)
	refreshWorkloads(t, s, original)

	// A ConfigMap and a Secret: the pods get both values.
	const apiKey = "e2e-whoami-api-key-0d5f" //nolint:gosec // G101: a test's value.
	s.secret("whoami's API_KEY", apiKey)
	labIn(0, "hello from e2e\n", "variable", "create", "GREETING", "--value-file", "-")
	labIn(0, apiKey+"\n", "variable", "create", "API_KEY", "--secret", "--value-file", "-")
	parts := strings.SplitN(original, "---\napiVersion: v1\nkind: Service", 2)
	configured := parts[0] + whoamiShell + parts[1] + whoamiConfig
	res = labIn(0, configured, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")
	mustContain(t, "whoami with its ConfigMap and Secret", res.stdout, "ConfigMap shop/whoami-config created",
		"Secret shop/whoami-secret created", "Deployment shop/whoami configured")
	env := func(name, want string) {
		t.Helper()
		waitFor(t, 2*time.Minute, "whoami's pod with "+name, func() (bool, string) {
			out, errOut, _ := s.shCode(t, "vm-5", "k3s", "kubectl", "-n", "shop", "exec", "deploy/whoami", "-c", "shell", "--",
				"printenv", name)
			return strings.TrimSpace(out) == want, out + errOut
		})
	}
	env("GREETING", "hello from e2e")
	env("API_KEY", apiKey)
	// The Deployment's revision counts its ReplicaSets: a new one replaces
	// the pods.
	rollouts := func() string {
		t.Helper()
		return kubectl("get", "deployment", "whoami", "-o", `jsonpath={.metadata.annotations.deployment\.kubernetes\.io/revision}`)
	}
	before := rollouts()

	// A changed variable changes the ConfigMap, whose hash rolls the pods
	// out.
	labIn(0, "hello again\n", "variable", "update", "GREETING", "--value-file", "-")
	res = labIn(0, "", "deploy", "whoami", "--follow")
	mustContain(t, "whoami with a new GREETING", res.stdout, "ConfigMap shop/whoami-config configured", "Deployment shop/whoami configured")
	env("GREETING", "hello again")
	if after := rollouts(); after == before {
		t.Errorf("whoami's pods weren't replaced: the Deployment's revision is still %s", after)
	}

	// Pruning: the Ingress goes; a PVC that the file no longer has stays.
	noIngress := configured[:strings.Index(configured, "---\napiVersion: networking.k8s.io/v1")] + whoamiConfig
	res = labIn(0, noIngress, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")
	mustContain(t, "whoami without its Ingress", res.stdout, "Ingress shop/whoami pruned")
	missing("the pruned Ingress", "ingress", "whoami")
	labIn(0, noIngress+whoamiPVC, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")
	mustEqual(t, "whoami's PVC", kubectl("get", "pvc", "whoami-data", "-o", "name"), "persistentvolumeclaim/whoami-data")
	res = labIn(0, noIngress, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")
	mustContain(t, "whoami without its PVC", res.stdout, "PersistentVolumeClaim shop/whoami-data kept")
	mustEqual(t, "whoami's kept PVC", kubectl("get", "pvc", "whoami-data", "-o", "name"), "persistentvolumeclaim/whoami-data")

	// A dry run of a broken image previews the change, and saves nothing.
	latest := s.labObj(t, admin, append([]string{"resource", "get", "whoami"}, k8s...)...).str("latest_revision.number")
	broken := strings.Replace(noIngress, "registry:5000/whoami:v1.12.0", "registry:5000/whoami:v0.0.0-missing", 1)
	res = labIn(2, broken, "resource", "apply", "-f", "-", "--resource", "whoami", "--dry-run")
	mustContain(t, "resource apply --dry-run", res.stdout, "Deployment shop/whoami: changed", "spec.template.spec.containers[0].image",
		"registry:5000/whoami:v0.0.0-missing")
	mustContain(t, "resource apply --dry-run", res.stderr, "Nothing was saved.")
	mustEqual(t, "whoami's revision after a dry run",
		s.labObj(t, admin, append([]string{"resource", "get", "whoami"}, k8s...)...).str("latest_revision.number"), latest)

	// The broken image fails its deploy within the timeout, with the pod's
	// reason; meanwhile, a second deploy is refused.
	d := labIn(0, broken, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--timeout", "3m", "-o", "json").obj(t)
	s.labRefused(t, admin, "deployment_in_progress", append([]string{"deploy", "whoami"}, k8s...)...)
	// apply --deploy saves the revision and its deployment together, or
	// neither (#244): meanwhile, it's refused, and saves no revision; and a
	// timeout out of the master's range is refused before anything is sent.
	revisions := len(s.labObj(t, admin, append([]string{"revision", "list", "whoami"}, k8s...)...).items())
	s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--timeout",
		"90s"}, k8s...), stdin: []byte(noIngress), want: 3, code: "deployment_in_progress"})
	res = labIn(3, noIngress, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--timeout", "45s")
	mustContain(t, "resource apply --deploy --timeout 45s", res.stderr, "--timeout must be from 60s to 1h")
	// So does revision restore --deploy (#253).
	s.run(t, call{user: admin, args: append([]string{"revision", "restore", "whoami", latest, "--deploy", "--timeout", "90s"}, k8s...),
		want: 3, code: "deployment_in_progress"})
	mustEqual(t, "whoami's revisions after the refused applies and restore",
		len(s.labObj(t, admin, append([]string{"revision", "list", "whoami"}, k8s...)...).items()), revisions)
	res = labIn(1, "", "deployment", "output", d.str("id"), "--follow")
	mustContain(t, "the broken image's deployment", res.stdout, "ImagePullBackOff", "[mylab] failed: rollout_failed: ")
	inventoryAttention(t, s, d.str("id"))
	// The revision before the broken one, restored and deployed in one
	// request: one new revision, and one deployment.
	res = labIn(0, "", "revision", "restore", "whoami", latest, "--deploy", "--follow")
	restoredNumber := fmt.Sprint(revisions + 1)
	mustContain(t, "revision restore whoami --deploy", res.stderr, "Revision "+restoredNumber+" saved.")
	mustContain(t, "revision restore whoami --deploy", res.stdout, "[mylab] deploying revision "+restoredNumber+" of the resource whoami")
	after := s.labObj(t, admin, append([]string{"revision", "list", "whoami"}, k8s...)...).items()
	mustEqual(t, "whoami's revisions after the restore --deploy", len(after), revisions+1)
	mustEqual(t, "the restored revision's restored_from", after[0].str("restored_from"), latest)
	deps = s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items()
	mustEqual(t, "the restore's deployment: its revision", deps[0].str("revision_number"), restoredNumber)
	mustEqual(t, "the deployment before the restore's", deps[1].str("id"), d.str("id"))

	// Undeploying keeps the PVC; with the volumes, nothing is left; then
	// whoami may be deleted.
	res = labIn(0, "", "resource", "undeploy", "whoami", "--confirm", "whoami", "--follow")
	mustContain(t, "resource undeploy whoami", res.stdout, "Deployment shop/whoami deleted",
		"PersistentVolumeClaim shop/whoami-data kept")
	missing("the undeployed Deployment", "deployment", "whoami")
	mustEqual(t, "whoami's PVC after the undeploy", kubectl("get", "pvc", "whoami-data", "-o", "name"), "persistentvolumeclaim/whoami-data")
	res = labIn(0, "", "resource", "undeploy", "whoami", "--confirm", "whoami", "--delete-volumes", "--follow")
	mustContain(t, "resource undeploy whoami --delete-volumes", res.stdout, "PersistentVolumeClaim shop/whoami-data deleted")
	// The pods go with their ReplicaSets, after their grace period.
	waitFor(t, 2*time.Minute, "none of whoami's objects left", func() (bool, string) {
		left := kubectl("get", "all,configmap,secret,pvc,ingress", "-l", "mylab.resource_id="+whoamiID, "-o", "name")
		return left == "", left
	})
	mustEqual(t, "resource delete whoami", lab("resource", "delete", "whoami"), "Resource deleted.\n")
}

// monitorKubernetes: e2e-k8s's live cluster through labctl (K8S-07), once
// whoami is deployed: its health, its nodes with their servers, workers
// and metrics, its namespaces, managed or not, shop's tree with whoami's
// objects and pods, kube-system's, a pod with its digest, an object's
// YAML, a refused Secret, an overview snapshot; and the Swarm project,
// whose views are as before.
func monitorKubernetes(t *testing.T, s *suite, whoamiID string) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	get := func(args ...string) obj {
		t.Helper()
		return s.labObj(t, admin, append(args, k8s...)...)
	}

	c := get("cluster", "get")
	mustEqual(t, "cluster get: its type", c.str("cluster_type"), "kubernetes")
	mustEqual(t, "cluster get: ready", c.str("ready.ok"), "true")
	// vm-5's embedded etcd, which the workers' role may read (K8S-12).
	mustEqual(t, "cluster get: etcd", c.str("etcd.ok"), "true")
	if m := c.get("etcd.message"); m != nil {
		t.Errorf("cluster get: etcd's message is %v", m)
	}
	mustEqual(t, "cluster get: its nodes ready", c.str("nodes.ready"), "2")

	// Metrics come within a minute of the cluster forming, or say why.
	var nodes obj
	waitFor(t, time.Minute, "every node's metrics", func() (bool, string) {
		nodes = get("node", "list")
		for _, n := range nodes.items() {
			if n.get("metrics") == nil {
				return false, n.str("name") + ": no metrics yet; " + nodes.str("metrics_error")
			}
		}
		return true, ""
	})
	for _, n := range nodes.items() {
		name := n.str("name")
		mustEqual(t, "node list: "+name+"'s server", n.str("server.name"), name)
		if n.get("worker") == nil {
			t.Errorf("node list: %s has no worker", name)
		}
		// Every address, by type, and the pods' range (#224): the VM's
		// address is its InternalIP, and k3s gives each node a /24 of
		// 10.42.0.0/16.
		var vm int
		if _, err := fmt.Sscanf(name, "vm-%d", &vm); err != nil {
			t.Fatalf("node list: %s isn't a VM's name", name)
		}
		addrs := toObjs(n.get("addresses"))
		internal := find(addrs, "type", "InternalIP")
		if internal == nil || internal.str("address") != s.vmAddress(t, vm) || n.str("internal_ip") != s.vmAddress(t, vm) {
			t.Errorf("node list: %s's addresses are %v, internal_ip %s, want InternalIP %s", name, addrs, n.str("internal_ip"), s.vmAddress(t, vm))
		}
		if find(addrs, "type", "Hostname") == nil {
			t.Errorf("node list: %s's addresses %v have no Hostname", name, addrs)
		}
		if cidrs := n.strs("pod_cidrs"); len(cidrs) == 0 || !strings.HasPrefix(cidrs[0], "10.42.") || !strings.HasSuffix(cidrs[0], "/24") {
			t.Errorf("node list: %s's pod_cidrs are %v, want a /24 of 10.42.0.0/16", name, cidrs)
		}
	}

	ns := get("cluster", "namespaces").items()
	mustEqual(t, "cluster namespaces: shop, managed", find(ns, "name", "shop").str("managed"), "true")
	mustEqual(t, "cluster namespaces: shop's ID", find(ns, "name", "shop").str("namespace_id"), s.id(t, "namespace", "shop"))
	mustEqual(t, "cluster namespaces: kube-system, not managed", find(ns, "name", "kube-system").str("managed"), "false")

	tree := get("cluster", "tree", "--namespace", "shop")
	dep := find(toObjs(tree.get("workloads")), "name", "whoami")
	mustEqual(t, "cluster tree shop: whoami's kind", dep.str("kind"), "Deployment")
	mustEqual(t, "cluster tree shop: whoami's resource", dep.str("resource.name"), "whoami")
	pods := names(toObjs(dep.get("pods")), "name")
	if len(pods) != 1 {
		t.Errorf("cluster tree shop: whoami's pods are %v, want its one replica's", pods)
	}
	svc := find(toObjs(tree.get("services")), "name", "whoami")
	mustEqual(t, "cluster tree shop: the Service's pods", strings.Join(svc.strs("pods"), " "), strings.Join(pods, " "))
	mustEqual(t, "cluster tree shop: the Service's resource", svc.str("resource.name"), "whoami")
	ing := find(toObjs(tree.get("ingresses")), "name", "whoami")
	mustEqual(t, "cluster tree shop: the Ingress's Service", toObjs(ing.get("paths"))[0].str("service"), "whoami")
	mustEqual(t, "cluster tree shop: the Ingress's resource", ing.str("resource.id"), whoamiID)
	for _, o := range toObjs(tree.get("objects")) {
		if o.str("kind") == "Secret" {
			t.Errorf("cluster tree shop lists the Secret %s", o.str("name"))
		}
	}
	mustContain(t, "cluster tree shop, as text", s.lab(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...),
		"shop (managed by myLab)", "Deployment whoami  1/1  [resource whoami]", "pod "+pods[0])

	// Every namespace's tree at once, as the Cluster page asks for them,
	// round after round past othersFor's 30 s: no kind is unlisted, and
	// shop's other objects have its ConfigMap kube-root-ca.crt (K8S-13).
	var all []string
	for _, n := range ns {
		all = append(all, n.str("name"))
	}
	start := time.Now()
	for round := 1; time.Since(start) < 40*time.Second; round++ {
		trees := make([]obj, len(all))
		var wg sync.WaitGroup
		for i, name := range all {
			wg.Go(func() { trees[i] = get("cluster", "tree", "--namespace", name) })
		}
		wg.Wait()
		for i, tr := range trees {
			if u := tr.strs("unlisted"); len(u) > 0 {
				t.Fatalf("round %d: cluster tree %s, asked with every namespace's: unlisted %q", round, all[i], u)
			}
			if all[i] == "shop" && find(toObjs(tr.get("objects")), "name", "kube-root-ca.crt").str("kind") != "ConfigMap" {
				t.Fatalf("round %d: cluster tree shop: no ConfigMap kube-root-ca.crt among %v", round, tr.get("objects"))
			}
		}
		time.Sleep(5 * time.Second)
	}

	kube := get("cluster", "tree", "--namespace", "kube-system")
	coredns := find(toObjs(kube.get("workloads")), "name", "coredns")
	mustEqual(t, "cluster tree kube-system: CoreDNS's kind", coredns.str("kind"), "Deployment")
	if len(toObjs(coredns.get("pods"))) == 0 || coredns.get("resource") != nil || kube.str("managed") != "false" {
		t.Errorf("cluster tree kube-system: CoreDNS is %v, in a namespace managed %s", coredns, kube.str("managed"))
	}

	pod := get("pod", "get", "shop/"+pods[0])
	container := toObjs(pod.get("containers"))[0]
	if !strings.HasPrefix(container.str("image_digest"), "sha256:") {
		t.Errorf("pod get: whoami's container is %v, without a digest", container)
	}
	yaml := s.lab(t, admin, append([]string{"object", "get", "Deployment.apps", "whoami", "--namespace", "shop"}, k8s...)...)
	mustContain(t, "object get Deployment.apps whoami", yaml, "kind: Deployment", "name: whoami")
	if strings.Contains(yaml, "managedFields") {
		t.Errorf("object get prints managedFields:\n%s", yaml)
	}
	pull := strings.Fields(strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "get", "secrets", "-l",
		"mylab.resource_id="+whoamiID, "-o", "name")))
	if len(pull) == 0 {
		t.Fatal("whoami has no Secret in shop: its pull secret")
	}
	s.labRefused(t, admin, "not_found", append([]string{"object", "get", "Secret", strings.TrimPrefix(pull[0], "secret/"),
		"--namespace", "shop"}, k8s...)...)

	snap := get("cluster", "watch", "--count", "1")
	mustEqual(t, "cluster watch: a snapshot's type", snap.str("cluster_type"), "kubernetes")
	mustEqual(t, "cluster watch: its cluster", snap.str("cluster.status"), "available")
	if find(toObjs(snap.get("namespaces")), "name", "shop") == nil || snap.get("services") != nil {
		t.Errorf("cluster watch: the snapshot is %v", snap)
	}

	// The Swarm project's views are as before, and it has no namespaces.
	mustEqual(t, "cluster get in e2e: its type", s.labObj(t, admin, "cluster", "get", "--project", "e2e").str("cluster_type"), "swarm")
	s.labRefused(t, admin, "cluster_type_mismatch", "cluster", "tree", "--namespace", "shop", "--project", "e2e")
}

// tickerPods returns the names of ticker's pods in shop, as labctl
// cluster tree shows them.
func tickerPods(t *testing.T, s *suite) []string {
	t.Helper()
	tree := s.labObj(t, s.user(t, "admin"), "cluster", "tree", "--namespace", "shop", "--project", "e2e-k8s")
	dep := find(toObjs(tree.get("workloads")), "name", "ticker")
	if dep == nil {
		t.Fatal("shop has no ticker: area 26 deploys it")
	}
	return names(toObjs(dep.get("pods")), "name")
}

// tickerPod returns the name of ticker's one pod.
func tickerPod(t *testing.T, s *suite) string {
	t.Helper()
	pods := tickerPods(t, s)
	if len(pods) != 1 {
		t.Fatalf("ticker's pods are %v, want its one replica's", pods)
	}
	return pods[0]
}

// logsAndTerminals: ticker's logs and terminals beside whoami (K8S-08): a
// workload's logs, each line with its pod and container, and the secret
// variable's value masked, which area 22 checks too; a pod's container's,
// followed, downloaded, and its previous container's; container_required
// naming both containers; terminals in shop, recorded as container
// sessions, and refused in kube-system; and a workload's logs that pick up
// a new pod. ticker stays deployed for area 18, and goes in area 23.
func logsAndTerminals(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, k8s...)...)
	}
	get := func(args ...string) obj {
		t.Helper()
		return s.labObj(t, admin, append(args, k8s...)...)
	}

	const token = "e2e-ticker-token-5c1e" //nolint:gosec // G101: a test's value.
	s.secret("ticker's TICKER_TOKEN", token)
	s.run(t, call{user: admin, args: append([]string{"variable", "create", "TICKER_TOKEN", "--secret", "--value-file", "-"}, k8s...),
		stdin: []byte(token + "\n")})
	res := s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", tickerFile, "--deploy", "--follow"}, k8s...)})
	mustContain(t, "resource apply ticker.yaml --deploy", res.stdout, "Deployment shop/ticker created",
		"Deployment shop/ticker: 1 of 1 updated, 1 available")
	pod := tickerPod(t, s)

	// A workload's logs: each line after its pod and container, the token
	// masked.
	var out string
	waitFor(t, time.Minute, "ticker's lines in its workload's logs", func() (bool, string) {
		out = lab("logs", "deployment/ticker", "--namespace", "shop", "--since", "1m")
		return strings.Contains(out, pod+"/ticker tick ") && strings.Contains(out, pod+"/sidecar sidecar up"), out
	})
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		if !strings.HasPrefix(line, pod+"/ticker ") && !strings.HasPrefix(line, pod+"/sidecar ") {
			t.Errorf("logs deployment/ticker: a line without its pod and container: %q", line)
		}
	}
	if strings.Contains(out, token) || !strings.Contains(out, "token [masked:") {
		t.Errorf("logs deployment/ticker doesn't mask TICKER_TOKEN:\n%s", out)
	}

	// A pod's container's: followed until it's stopped, and downloaded, with
	// the workload's lines.
	b := s.start(t, call{user: admin, args: append([]string{"logs", "pod/" + pod, "--namespace", "shop", "-c", "ticker",
		"--follow", "--tail", "0"}, k8s...), want: 130}, false)
	b.waitLine(t, 10*time.Second, regexp.MustCompile(`^tick \d+ token \[masked:`))
	b.interrupt()
	b.wait(t, 30*time.Second)
	download := lab("logs", "pod/"+pod, "--namespace", "shop", "-c", "ticker", "--download")
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		if strings.HasPrefix(line, pod+"/ticker ") && !strings.Contains(download, line+"\n") {
			t.Errorf("logs --download lacks the workload's line %q", line)
		}
	}
	res = s.labRefused(t, admin, "container_required", append([]string{"logs", "pod/" + pod, "--namespace", "shop"}, k8s...)...)
	mustContain(t, "logs of a pod of two containers, without -c", res.stderr, "ticker", "sidecar")

	// Terminals: in shop, with the command's exit code, recorded; refused in
	// kube-system.
	s.labExit(t, admin, 7, withProject([]string{"exec", "pod/" + pod, "--namespace", "shop", "-c", "ticker", "--",
		"sh", "-c", "exit 7"}, "e2e-k8s")...)
	mustEqual(t, "exec in ticker: hostname", s.lab(t, admin, withProject([]string{"exec", "pod/" + pod, "--namespace", "shop",
		"-c", "ticker", "--", "hostname"}, "e2e-k8s")...), pod+"\n")
	coredns := find(toObjs(get("cluster", "tree", "--namespace", "kube-system").get("workloads")), "name", "coredns")
	s.labRefused(t, admin, "namespace_not_managed", withProject([]string{"exec", "pod/" + toObjs(coredns.get("pods"))[0].str("name"),
		"--namespace", "kube-system", "--", "true"}, "e2e-k8s")...)
	execWorkload(t, s, pod)
	var session obj
	for _, it := range get("container-session", "list").items() {
		if it.str("pod.name") == pod && it.str("program") == "sh" {
			session = it
			break
		}
	}
	if session == nil {
		t.Fatalf("container-session list has no session in %s", pod)
	}
	mustEqual(t, "the session's namespace", session.str("pod.namespace"), "shop")
	mustEqual(t, "the session's container", session.str("pod.container"), "ticker")
	mustEqual(t, "the session's exit code", session.str("exit_code"), "7")
	if session.get("service") != nil || session.get("task_id") != nil {
		t.Errorf("the pod's session has a service or a task: %v", session)
	}
	mustContain(t, "container-session list", lab("container-session", "list"), pod, "ticker")

	// The previous container's log, after kill 1 restarted it.
	s.labExit(t, admin, 0, withProject([]string{"exec", "pod/" + pod, "--namespace", "shop", "-c", "ticker", "--", "kill", "1"},
		"e2e-k8s")...)
	waitFor(t, 2*time.Minute, "ticker's container restarted", func() (bool, string) {
		c := find(toObjs(get("pod", "get", "shop/"+pod).get("containers")), "name", "ticker")
		return c.str("restarts") == "1" && c.str("state") == "running", c.str("restarts") + " " + c.str("state")
	})
	mustContain(t, "logs --previous", lab("logs", "pod/"+pod, "--namespace", "shop", "-c", "ticker", "--previous"), "tick ")

	// A workload's logs pick up the pod that replaces a deleted one.
	b = s.start(t, call{user: admin, args: append([]string{"logs", "deployment/ticker", "--namespace", "shop", "-c", "ticker",
		"--follow", "--tail", "1"}, k8s...), want: 130}, false)
	line := regexp.MustCompile(`^(\S+)/ticker tick `)
	b.waitLine(t, 30*time.Second, line)
	s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "delete", "pod", pod, "--wait=false")
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if m := b.waitLine(t, time.Until(deadline), line); m[1] != pod {
			break
		}
	}
	b.interrupt()
	b.wait(t, 30*time.Second)
	// exec in the workload never chooses the pod that's being deleted: only
	// the other, once it's ready.
	waitFor(t, time.Minute, "exec in deployment/ticker, in its new pod", func() (bool, string) {
		res := s.run(t, call{user: admin, poll: true, args: withProject([]string{"exec", "deployment/ticker", "--namespace", "shop",
			"-c", "ticker", "--", "hostname"}, "e2e-k8s")})
		if strings.Contains(res.stderr, pod) {
			t.Fatalf("exec deployment/ticker chose %s, which is being deleted: %s", pod, res.stderr)
		}
		return res.exit == 0 && res.stdout != pod+"\n", res.stdout + res.stderr
	})
	// The deleted pod goes, after its grace period: area 18 uses the other.
	waitFor(t, time.Minute, "ticker's one pod", func() (bool, string) {
		pods := tickerPods(t, s)
		return len(pods) == 1 && pods[0] != pod, strings.Join(pods, " ")
	})
}

// initContainerLogs: the logs of waiter's init containers through the
// workload, while its pod waits in Init (#29): wait's and the native sidecar
// proxy's by their names, as through the pod, none without a name, where app
// hasn't started, and a container that waiter hasn't refused, through the
// pod too.
func initContainerLogs(t *testing.T, s *suite, pod string) {
	admin := s.user(t, "admin")
	logs := func(target string, args ...string) []string {
		return withProject(append([]string{"logs", target, "--namespace", "shop"}, args...), "e2e-k8s")
	}
	for _, container := range []string{"wait", "proxy"} {
		line := container + " started"
		waitFor(t, time.Minute, container+"'s line in waiter's logs", func() (bool, string) {
			out := s.lab(t, admin, logs("deployment/waiter", "-c", container)...)
			return out == pod+"/"+container+" "+line+"\n", out
		})
		mustEqual(t, "logs pod/ -c "+container, s.lab(t, admin, logs("pod/"+pod, "-c", container)...), line+"\n")
	}
	mustEqual(t, "logs deployment/waiter, without -c", s.lab(t, admin, logs("deployment/waiter")...), "")
	res := s.labRefused(t, admin, "validation_failed", logs("deployment/waiter", "-c", "nope")...)
	mustContain(t, "logs deployment/waiter -c nope", res.stderr, `"nope"`, "app, proxy, wait")
	s.labRefused(t, admin, "validation_failed", logs("pod/"+pod, "-c", "nope")...)
}

// execWorkload: a command in ticker, by deployment/ticker (#30), runs in its
// one pod, with its own output and exit code, and the pod's name on stderr;
// without -c, it's container_required, as for the pod. A workload that shop
// hasn't, a kind that exec doesn't take, and a namespace that mylab doesn't
// manage are refused; one without a ready pod is, in initContainerTerminals.
func execWorkload(t *testing.T, s *suite, pod string) {
	t.Helper()
	admin := s.user(t, "admin")
	exec := func(want int, code, target, namespace string, rest ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, want: want, code: code, args: withProject(slices.Concat([]string{"exec", target,
			"--namespace", namespace}, rest), "e2e-k8s")})
	}
	chosen := "Running in pod/" + pod + ", of deployment/ticker.\n"
	res := exec(0, "", "deployment/ticker", "shop", "-c", "ticker", "--", "hostname")
	mustEqual(t, "exec deployment/ticker: hostname", res.stdout, pod+"\n")
	mustEqual(t, "exec deployment/ticker: stderr", res.stderr, chosen)
	res = exec(7, "", "deployment/ticker", "shop", "-c", "ticker", "--", "sh", "-c", "exit 7")
	mustEqual(t, "exec deployment/ticker, exit 7: stdout", res.stdout, "")
	exec(3, "container_required", "deployment/ticker", "shop", "--", "true")
	mustContain(t, "exec in a Deployment that shop hasn't", exec(3, "", "deployment/nope", "shop", "--", "true").stderr,
		`there's no deployment "nope" in the namespace shop`)
	mustContain(t, "exec in a Job", exec(3, "", "job/ticker", "shop", "--", "true").stderr, "labctl exec runs in a pod")
	exec(3, "namespace_not_managed", "deployment/coredns", "kube-system", "--", "true")
}

// clusterAddresses: the cluster's internal addresses (UI-54), with
// addresses.yaml's echo: labctl cluster tree has the cluster's DNS domain,
// k3s's, which the worker reads from CoreDNS's configuration, and shows
// echo's Service's cluster IP and its DNS name with its port, the headless
// one's None and its name at the pod's port, its target port, and echo's
// pod's IP, each as the cluster has them; from ticker's pod, in shop, each
// name resolves, the headless one to the pod's IP, and answers at the port
// shown. addresses goes again.
func clusterAddresses(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	get := func(args ...string) obj {
		t.Helper()
		return s.labObj(t, admin, append(args, k8s...)...)
	}
	kubectl := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(s.vm(t, 5, append([]string{"k3s", "kubectl", "-n", "shop"}, args...)...))
	}
	res := s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", addressesFile, "--deploy", "--follow"}, k8s...)})
	mustContain(t, "resource apply addresses.yaml --deploy", res.stdout, "Deployment shop/echo created", "Service shop/echo created",
		"Service shop/echo-headless created", "Deployment shop/echo: 1 of 1 updated, 1 available")

	// The worker reads the domain once its last read is 30 s old, at most.
	var tree obj
	waitFor(t, time.Minute, "shop's tree with the cluster's DNS domain", func() (bool, string) {
		tree = get("cluster", "tree", "--namespace", "shop")
		return tree.str("cluster_domain") == "cluster.local", tree.str("cluster_domain")
	})
	services := toObjs(tree.get("services"))
	ip := find(services, "name", "echo").str("cluster_ip")
	mustEqual(t, "cluster tree shop: echo's cluster IP", ip, kubectl("get", "service", "echo", "-o", "jsonpath={.spec.clusterIP}"))
	mustEqual(t, "cluster tree shop: echo-headless's cluster IP", find(services, "name", "echo-headless").str("cluster_ip"), "None")
	pods := toObjs(find(toObjs(tree.get("workloads")), "name", "echo").get("pods"))
	if len(pods) != 1 {
		t.Fatalf("cluster tree shop: echo's pods are %v, want its one replica's", pods)
	}
	pod, podIP := pods[0].str("name"), pods[0].str("ip")
	mustEqual(t, "cluster tree shop: echo's pod's IP", podIP, kubectl("get", "pod", pod, "-o", "jsonpath={.status.podIP}"))
	name, headless := "echo.shop.svc.cluster.local:8080", "echo-headless.shop.svc.cluster.local:80"
	mustContain(t, "cluster tree shop, as text", s.lab(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...),
		"  Service echo  ClusterIP "+ip+"  8080/TCP  [resource addresses]\n    dns "+name+"\n    pod "+pod+"\n",
		"  Service echo-headless  ClusterIP None  8081/TCP  [resource addresses]\n    dns "+headless+"\n    pod "+pod+"\n",
		"    pod "+pod+"  Running  1/1 ready  "+pods[0].str("node")+"  "+podIP+"\n")

	// From ticker's pod, each name resolves, and answers at its port.
	ticker := tickerPod(t, s)
	exec := func(args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, poll: true, args: withProject(slices.Concat([]string{"exec", "pod/" + ticker, "--namespace",
			"shop", "-c", "ticker", "--"}, args), "e2e-k8s")})
	}
	for _, n := range []string{name, headless} {
		waitFor(t, time.Minute, "echo at "+n+", from ticker's pod", func() (bool, string) {
			res := exec("wget", "-qO-", "-T", "5", "http://"+n+"/")
			return res.exit == 0 && strings.Contains(res.stdout, "Hostname: "+pod), res.stdout + res.stderr
		})
	}
	host, _, _ := strings.Cut(headless, ":")
	if res := exec("nslookup", host); res.exit != 0 || !strings.Contains(res.stdout, podIP) {
		t.Errorf("nslookup %s from ticker's pod exited with %d, without echo's pod's IP %s: %s%s", host, res.exit, podIP,
			res.stdout, res.stderr)
	}

	res = s.run(t, call{user: admin, args: append([]string{"resource", "undeploy", "addresses", "--confirm", "addresses", "--follow"},
		k8s...)})
	mustContain(t, "resource undeploy addresses", res.stdout, "Deployment shop/echo deleted")
	mustEqual(t, "resource delete addresses", s.lab(t, admin, append([]string{"resource", "delete", "addresses"}, k8s...)...),
		"Resource deleted.\n")
}

// ingressURLs: an Ingress's rules as the URLs that open them (UI-53), with
// ingresses.yaml: secure's TLS serves its host, so labctl cluster tree
// shows its rule as https://, and its tls_hosts with -o json; plain has no
// TLS, so http://, and tls_hosts []. ingresses goes again.
func ingressURLs(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	res := s.run(t, call{user: admin, args: append([]string{"resource", "apply", "-f", ingressesFile, "--deploy", "--follow"}, k8s...)})
	mustContain(t, "resource apply ingresses.yaml --deploy", res.stdout, "Ingress shop/secure created", "Ingress shop/plain created")
	tree := s.labObj(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...)
	ingresses := toObjs(tree.get("ingresses"))
	mustEqual(t, "cluster tree shop: secure's tls_hosts", fmt.Sprint(find(ingresses, "name", "secure").get("tls_hosts")),
		"[secure.shop.test]")
	mustEqual(t, "cluster tree shop: plain's tls_hosts", fmt.Sprint(find(ingresses, "name", "plain").get("tls_hosts")), "[]")
	mustContain(t, "cluster tree shop, as text", s.lab(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...),
		"  Ingress secure  [resource ingresses]\n    https://secure.shop.test/ -> whoami:80\n",
		"  Ingress plain  [resource ingresses]\n    http://plain.shop.test/ -> whoami:80\n")

	res = s.run(t, call{user: admin, args: append([]string{"resource", "undeploy", "ingresses", "--confirm", "ingresses", "--follow"},
		k8s...)})
	mustContain(t, "resource undeploy ingresses", res.stdout, "Ingress shop/secure deleted", "Ingress shop/plain deleted")
	mustEqual(t, "resource delete ingresses", s.lab(t, admin, append([]string{"resource", "delete", "ingresses"}, k8s...)...),
		"Resource deleted.\n")
}

// initContainerTerminals: terminals in a pod's init containers (#221), as
// kubectl exec -c has them: waiter's pod waits in Init, in its init
// container wait, after its native sidecar proxy; a terminal in wait takes
// a file on its stdin, without a TTY, and one in proxy runs too; a terminal
// that creates wait's /tmp/go lets the pod start; then wait, which ended,
// is container_not_running, while proxy and app take terminals. waiter
// goes again.
func initContainerTerminals(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	get := func(args ...string) obj {
		t.Helper()
		return s.labObj(t, admin, append(args, k8s...)...)
	}
	mustEqual(t, "resource apply waiter.yaml: its name", get("resource", "apply", "-f", waiterFile).str("name"), "waiter")
	d := get("deploy", "waiter")
	var pod string
	waitFor(t, 2*time.Minute, "waiter's pod, in Init, its init container wait running", func() (bool, string) {
		dep := find(toObjs(get("cluster", "tree", "--namespace", "shop").get("workloads")), "name", "waiter")
		pods := names(toObjs(dep.get("pods")), "name")
		if len(pods) != 1 {
			return false, strings.Join(pods, " ")
		}
		pod = pods[0]
		res := s.run(t, call{user: admin, args: append([]string{"pod", "get", "shop/" + pod, "-o", "json"}, k8s...), poll: true})
		if res.exit != 0 {
			return false, res.stderr
		}
		wait := find(toObjs(res.obj(t).get("init_containers")), "name", "wait")
		return wait.str("state") == "running", wait.str("state")
	})
	exec := func(want int, code, stdin, container string, command ...string) result {
		t.Helper()
		args := slices.Concat([]string{"exec", "pod/" + pod, "--namespace", "shop", "-c", container, "--no-tty"}, k8s,
			[]string{"--"}, command)
		return s.run(t, call{user: admin, args: args, stdin: []byte(stdin), want: want, code: code})
	}

	// In Init: a file through wait's stdin, its checksum the same; and a
	// terminal in proxy, the native sidecar. app hasn't started.
	data := strings.Repeat("e2e init container data\n", 2048)
	sum := sha256.Sum256([]byte(data))
	mustEqual(t, "exec in the init container wait, a file on stdin: its checksum",
		exec(0, "", data, "wait", "sh", "-c", "cat > /tmp/data && sha256sum /tmp/data").stdout,
		hex.EncodeToString(sum[:])+"  /tmp/data\n")
	mustEqual(t, "exec in the native sidecar proxy: hostname", exec(0, "", "", "proxy", "hostname").stdout, pod+"\n")
	exec(3, "container_not_running", "", "app", "true")
	mustContain(t, "exec in deployment/waiter, without a ready pod", s.labExit(t, admin, 3, withProject([]string{"exec",
		"deployment/waiter", "--namespace", "shop", "-c", "wait", "--", "true"}, "e2e-k8s")...).stderr,
		"deployment/waiter has no ready pod")

	initContainerLogs(t, s, pod)

	// /tmp/go ends wait: the pod starts, and the deploy succeeds.
	exec(0, "", "", "wait", "touch", "/tmp/go")
	res := s.run(t, call{user: admin, args: append([]string{"deployment", "output", d.str("id"), "--follow"}, k8s...)})
	mustContain(t, "waiter's deploy, once wait ended", res.stdout, "Deployment shop/waiter: 1 of 1 updated, 1 available")
	waitFor(t, time.Minute, "waiter's pod ready, wait ended", func() (bool, string) {
		p := get("pod", "get", "shop/"+pod)
		app := find(toObjs(p.get("containers")), "name", "app")
		wait := find(toObjs(p.get("init_containers")), "name", "wait")
		return app.str("ready") == "true" && wait.str("state") == "terminated", app.str("ready") + " " + wait.str("state")
	})

	// wait ended: container_not_running, not container_not_found; proxy
	// runs on beside app.
	exec(3, "container_not_running", "", "wait", "true")
	exec(3, "container_not_found", "", "nope", "true")
	exec(0, "", "", "proxy", "true")
	mustEqual(t, "exec in app: hostname", exec(0, "", "", "app", "hostname").stdout, pod+"\n")

	s.lab2(t, admin, 0, append([]string{"resource", "undeploy", "waiter", "--confirm", "waiter", "--follow"}, k8s...)...)
	mustEqual(t, "resource delete waiter", s.lab(t, admin, append([]string{"resource", "delete", "waiter"}, k8s...)...),
		"Resource deleted.\n")
}

// pushRebuilt builds whoami's image again on vm-1, with one more label, and
// pushes it under the tag, which area 26 alone uses; it returns the
// pushed manifest's digest.
func (s *suite) pushRebuilt(t *testing.T, tag, label string) string {
	t.Helper()
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-1", password, "sh", "-c", "docker login registry:5000 --username lab --password-stdin >/dev/null 2>&1")
	defer s.vm(t, 1, "docker", "logout", "registry:5000")
	dockerfile := "FROM registry:5000/whoami:v1.12.0\nLABEL org.mylab.e2e.k8s-refresh=" + label + "\n"
	s.shIn(t, "vm-1", []byte(dockerfile), "docker", "build", "--quiet", "--tag", tag, "-")
	out := s.vm(t, 1, "docker", "push", tag)
	m := regexp.MustCompile(`digest: (sha256:[0-9a-f]{64})`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("docker push printed no digest: %s", out)
	}
	return m[1]
}

// refreshWorkloads: whoami's refresh and webhook (K8S-09), on a tag of its
// own: a new image under the tag rolls every pod out to its digest, and a
// second refresh is unchanged; the webhook's URL refreshes it, and a
// revoked one is a 404; CoreDNS can't be refreshed; a refresh during a
// deploy waits for it; and a deploy takes the pinned images back, with its
// file's tag. original is whoami.yaml.
func refreshWorkloads(t *testing.T, s *suite, original string) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, k8s...)...)
	}
	labIn := func(want int, stdin string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, args: append(args, k8s...), stdin: []byte(stdin), want: want})
	}
	image := func() string {
		t.Helper()
		return strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "get", "deployment", "whoami", "-o",
			`jsonpath={.spec.template.spec.containers[?(@.name=="whoami")].image}`))
	}
	// Every current pod runs the digest, by its container's image ID.
	runs := func(what, digest string) {
		t.Helper()
		waitFor(t, 2*time.Minute, what, func() (bool, string) {
			tree := s.labObj(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...)
			dep := find(toObjs(tree.get("workloads")), "name", "whoami")
			var saw []string
			for _, p := range toObjs(dep.get("pods")) {
				// A rollout's old pod may be gone by now: the wait goes on.
				res := s.run(t, call{user: admin, args: append([]string{"pod", "get", "shop/" + p.str("name"), "-o", "json"}, k8s...),
					poll: true})
				if res.exit != 0 {
					saw = append(saw, "gone: "+p.str("name"))
					continue
				}
				pod := res.obj(t)
				saw = append(saw, find(toObjs(pod.get("containers")), "name", "whoami").str("image_digest"))
			}
			want := len(saw) > 0
			for _, d := range saw {
				want = want && d == digest
			}
			return want, strings.Join(saw, " ")
		})
	}

	s.pushAs(t, "registry:5000/whoami:v1.12.0", "registry:5000/whoami:refresh")
	refreshFile := strings.Replace(original, "registry:5000/whoami:v1.12.0", "registry:5000/whoami:refresh", 1)
	labIn(0, refreshFile, "resource", "apply", "-f", "-", "--resource", "whoami", "--deploy", "--follow")

	// A new image under the tag: the refresh pins it, and every pod runs it;
	// a second refresh changes nothing.
	digest := s.pushRebuilt(t, "registry:5000/whoami:refresh", "1")
	res := labIn(0, "", "workload", "refresh", "deployment/whoami", "--namespace", "shop", "--follow")
	mustContain(t, "workload refresh deployment/whoami", res.stdout,
		"[mylab] refreshing the deployment shop/whoami of the resource whoami",
		"Deployment shop/whoami: whoami pinned to registry:5000/whoami:refresh@"+digest)
	mustEqual(t, "whoami's image after the refresh", image(), "registry:5000/whoami:refresh@"+digest)
	runs("whoami's pods on the refreshed digest", digest)
	res = labIn(0, "", "workload", "refresh", "deployment/whoami", "--namespace", "shop", "--follow")
	mustContain(t, "a second workload refresh", res.stdout, "Deployment shop/whoami unchanged")
	deps := s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items()
	mustEqual(t, "deployment list whoami: the refresh's action", deps[0].str("action"), "refresh")
	mustEqual(t, "deployment list whoami: the refresh's workload", deps[0].str("workload.kind")+" "+
		deps[0].str("workload.namespace")+"/"+deps[0].str("workload.name"), "deployment shop/whoami")

	// The webhook: its URL refreshes whoami, until it's revoked.
	url := strings.TrimSpace(lab("webhook", "create", "deployment/whoami", "--namespace", "shop"))
	if !strings.Contains(url, "/cluster/namespaces/shop/workloads/deployment/whoami/webhook/mlh_") {
		t.Fatalf("webhook create printed %q", url)
	}
	hooks := s.labObj(t, admin, append([]string{"webhook", "list"}, k8s...)...).items()
	hook := find(hooks, "workload.name", "whoami")
	if hook == nil || hook.str("in_cluster") != "true" || hook.str("workload.kind") != "deployment" {
		t.Errorf("webhook list: %v", hooks)
	}
	digest = s.pushRebuilt(t, "registry:5000/whoami:refresh", "2")
	mustEqual(t, "the workload webhook's trigger", s.trigger(t, url), "202")
	runs("whoami's pods on the webhook's digest", digest)
	// The webhook's refresh ends once its rollout has: then whoami may be
	// deployed again.
	waitFor(t, 2*time.Minute, "the webhook's refresh's end", func() (bool, string) {
		latest := s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items()[0]
		return latest.str("trigger") == "webhook" && latest.str("status") == "succeeded",
			latest.str("trigger") + " " + latest.str("status")
	})
	lab("webhook", "revoke", "deployment/whoami", "--namespace", "shop")
	mustEqual(t, "a revoked workload webhook's trigger", s.trigger(t, url), "404")

	// A workload that no resource deployed.
	s.labRefused(t, admin, "workload_not_managed", "workload", "refresh", "deployment/coredns", "--namespace", "kube-system",
		"--project", "e2e-k8s")

	// A refresh during a deploy waits for it. The deploy takes the pinned
	// image back, with its file's tag, and the refresh pins it again.
	d := labIn(0, "", "deploy", "whoami", "-o", "json").obj(t)
	r := labIn(0, "", "workload", "refresh", "deployment/whoami", "--namespace", "shop", "-o", "json").obj(t)
	mustEqual(t, "a refresh during a deploy", r.str("outcome"), "queued")
	res = labIn(0, "", "deployment", "output", d.str("id"), "--follow")
	mustContain(t, "the deploy after a refresh", res.stdout, "Deployment shop/whoami configured")
	waitFor(t, 2*time.Minute, "the queued refresh, after the deploy", func() (bool, string) {
		for _, dep := range s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items() {
			if dep.str("action") == "refresh" && dep.str("created_at") > d.str("created_at") {
				return dep.str("status") == "succeeded", dep.str("status")
			}
		}
		return false, "none"
	})
	mustEqual(t, "whoami's image after the queued refresh", image(), "registry:5000/whoami:refresh@"+digest)
	labIn(0, "", "deploy", "whoami", "--follow")
	mustEqual(t, "whoami's image after a deploy", image(), "registry:5000/whoami:refresh")

	// A restart (DEP-12): every pod starts again, as kubectl rollout restart
	// does it, by the pod template's annotation, which the next deploy
	// keeps: the resource's preview shows whoami unchanged.
	pods := func() map[string]bool {
		t.Helper()
		tree := s.labObj(t, admin, append([]string{"cluster", "tree", "--namespace", "shop"}, k8s...)...)
		names := map[string]bool{}
		for _, p := range toObjs(find(toObjs(tree.get("workloads")), "name", "whoami").get("pods")) {
			names[p.str("name")] = true
		}
		return names
	}
	old := pods()
	res = labIn(0, "", "workload", "restart", "deployment/whoami", "--namespace", "shop", "--follow")
	mustContain(t, "workload restart deployment/whoami", res.stdout,
		"[mylab] restarting the deployment shop/whoami of the resource whoami", "Deployment shop/whoami: restarted")
	restarted := strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "get", "deployment", "whoami", "-o",
		`jsonpath={.spec.template.metadata.annotations.kubectl\.kubernetes\.io/restartedAt}`))
	if restarted == "" {
		t.Fatal("whoami's pod template has no restartedAt after its restart")
	}
	latest := s.labObj(t, admin, append([]string{"deployment", "list", "whoami"}, k8s...)...).items()[0]
	mustEqual(t, "deployment list whoami: the restart", latest.str("action")+" "+latest.str("status")+" "+
		latest.str("workload.name"), "restart succeeded whoami")
	waitFor(t, 2*time.Minute, "whoami's pods replaced by the restart", func() (bool, string) {
		now := pods()
		for name := range now {
			if old[name] {
				return false, name + " is still there"
			}
		}
		return len(now) > 0, fmt.Sprint(len(now), " pods")
	})
	diff := s.run(t, call{user: admin, args: append([]string{"resource", "diff", "whoami"}, k8s...), poll: true})
	mustContain(t, "resource diff whoami after the restart", diff.stdout, "Deployment shop/whoami: unchanged\n")
	labIn(0, "", "deploy", "whoami", "--follow")
	mustEqual(t, "whoami's restartedAt after a deploy", strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "get",
		"deployment", "whoami", "-o", `jsonpath={.spec.template.metadata.annotations.kubectl\.kubernetes\.io/restartedAt}`)),
		restarted)
}

// attentionItem returns e2e-k8s's inventory's attention item of the code
// about what's named, or nil.
func attentionItem(inv obj, code, about string) obj {
	for _, it := range toObjs(inv.get("attention.items")) {
		if it.str("code") == code && it.str("resource.name") == about {
			return it
		}
	}
	return nil
}

// inventoryAttention: e2e-k8s's inventory (K8S-10), with whoami's image
// broken by the deployment, failed: its document, its namespaces,
// resources and workloads, and the items about whoami, with their
// commands; then a Deployment that someone created by hand, as a person
// would, which no resource deployed.
func inventoryAttention(t *testing.T, s *suite, failed string) {
	admin := s.user(t, "admin")
	k8s := []string{"--project", "e2e-k8s"}
	project := s.id(t, "project", "e2e-k8s")
	md := s.lab(t, admin, append([]string{"inventory"}, k8s...)...)
	mustContain(t, "the Kubernetes inventory's document", md, "## Namespaces", "## Workloads", "### Namespace `shop`",
		"## Resources", "`whoami`", "Project type: kubernetes")
	if strings.Contains(md, "## Stacks") || strings.Contains(md, "doesn't read a Kubernetes cluster yet") {
		t.Errorf("the Kubernetes inventory has a Swarm's sections:\n%s", md)
	}
	var inv obj
	waitFor(t, 2*time.Minute, "whoami's broken pods in the inventory", func() (bool, string) {
		inv = s.labObj(t, admin, append([]string{"inventory"}, k8s...)...)
		// The kubelet says ErrImagePull, then ImagePullBackOff, by turns. The
		// old pod serves on: the workload is ready, and the new pod fails.
		it := attentionItem(inv, "workload_not_ready", "shop/whoami")
		return it != nil && strings.Contains(it.str("message"), "ImagePull"), fmt.Sprint(inv.get("attention.items"))
	})
	it := attentionItem(inv, "workload_not_ready", "shop/whoami")
	mustEqual(t, "workload_not_ready's command", it.str("command"), "labctl logs deployment/whoami --namespace shop --project "+project)
	failedItem := attentionItem(inv, "deployment_failed", "whoami")
	if failedItem == nil || failedItem.str("command") != "labctl deployment output "+failed+" --project "+project {
		t.Errorf("deployment_failed is %v", failedItem)
	}
	for _, path := range []string{"kubernetes.namespaces.items", "kubernetes.resources.items", "kubernetes.trees.items",
		"kubernetes.nodes.items"} {
		if len(toObjs(inv.get(path))) == 0 {
			t.Errorf("the inventory's %s are empty", path)
		}
	}
	mustEqual(t, "the inventory's stacks", inv.str("stacks.status"), "not_applicable")
	shop := find(toObjs(inv.get("kubernetes.trees.items")), "namespace", "shop")
	if shop == nil || find(toObjs(shop.get("workloads")), "name", "whoami") == nil {
		t.Errorf("the inventory's shop is %v", shop)
	}

	// A Deployment that no resource has.
	s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "create", "deployment", "stray", "--image", "registry:5000/busybox:1.38.0",
		"--", "sleep", "3600")
	waitFor(t, time.Minute, "the stray Deployment in the inventory", func() (bool, string) {
		inv = s.labObj(t, admin, append([]string{"inventory"}, k8s...)...)
		return attentionItem(inv, "resource_running_unmanaged", "shop/stray") != nil, fmt.Sprint(inv.get("attention.items"))
	})
	mustEqual(t, "resource_running_unmanaged's command", attentionItem(inv, "resource_running_unmanaged", "shop/stray").str("command"),
		"labctl object get Deployment.apps stray --namespace shop --project "+project)
	s.vm(t, 5, "k3s", "kubectl", "-n", "shop", "delete", "deployment", "stray", "--wait=false")
}
