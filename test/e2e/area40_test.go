//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// crdFile is a CRD of the kind Widget, and a Widget in shop (K8S-14).
const crdFile = "/e2e/k8s/crd.yaml"

// The CRDs of area 40: widgets.e2e.mylab.test is crd.yaml's, and
// gadgets.e2e.mylab.test one that ext-k8s's admin applied by hand.
const (
	widgetsCRD = "widgets.e2e.mylab.test"
	gadgetsCRD = "gadgets.e2e.mylab.test"
	crdKind    = "apiextensions.k8s.io/CustomResourceDefinition"
)

// gadgetsFile is a CRD of the cluster-scoped kind Gadget.
const gadgetsFile = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: gadgets.e2e.mylab.test
spec:
  group: e2e.mylab.test
  scope: Cluster
  names:
    kind: Gadget
    listKind: GadgetList
    plural: gadgets
    singular: gadget
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          x-kubernetes-preserve-unknown-fields: true
`

// areaClusterScopedKinds: a Kubernetes project's cluster-scoped objects,
// CRDs here, which an admin allows per project, as Argo CD's AppProject
// does (K8S-14). In e2e-k8s, a formed cluster, whose workers k3s-cluster
// gave the cluster role: a CRD and its custom resource refused, then
// allowed by the admin alone, deployed in one go, the CRD first; the CRD
// taken out of the file, which stays in the cluster, missing; and an
// admin's undeploy that deletes it. Then a second project, e2e-crd,
// connected to ext-k8s, as myLab can't put two projects in one cluster at
// once: refused until its admin connects with --cluster-scoped; the same
// CRD, which ext-k8s has as e2e-k8s's, by its labels, is refused with 409
// owned_by_another_project; one that ext-k8s's admin applied by hand is
// adopted only with --adopt.
func areaClusterScopedKinds(t *testing.T, s *suite) {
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
		return strings.TrimSpace(s.vm(t, 5, append([]string{"k3s", "kubectl"}, args...)...))
	}

	// 1. Without the kind allowed, the CRD is refused.
	res := labIn(3, "", "resource", "apply", "-f", crdFile, "--resource", "widgets")
	mustContain(t, "resource apply crd.yaml without the kind", res.stderr, ": cluster_scoped_kind: ", "resource_invalid",
		"--cluster-kinds "+crdKind)

	// 2. Only an admin allows it: a maintainer of e2e-k8s may not.
	maintainer := s.user(t, "maintainer")
	project := s.id(t, "project", "e2e-k8s")
	s.lab(t, admin, "member", "set", maintainer.ID, "--role", "maintainer", "--project", project)
	s.labRefused(t, maintainer, "permission_denied", "project", "update", project, "--cluster-kinds", crdKind)
	s.lab(t, admin, "member", "remove", maintainer.ID, "--project", project)
	p := s.labObj(t, admin, "project", "update", "e2e-k8s", "--cluster-kinds", crdKind)
	mustEqual(t, "project update --cluster-kinds: the kinds", p.str("cluster_kinds"),
		`[{"group":"apiextensions.k8s.io","kind":"CustomResourceDefinition"}]`)
	mustContain(t, "project get e2e-k8s", s.lab(t, admin, "project", "get", "e2e-k8s"), "Cluster kinds:", crdKind)

	// The preview doesn't dry-run the Widget, whose kind the cluster
	// doesn't serve before its CRD.
	r := s.labObj(t, admin, append([]string{"resource", "apply", "-f", crdFile, "--resource", "widgets"}, k8s...)...)
	objs := toObjs(r.get("objects"))
	crd := find(objs, "name", widgetsCRD)
	if crd == nil || crd.str("namespace") != "" || crd.str("missing") != "false" {
		t.Errorf("resource apply crd.yaml: the objects are %v", r.get("objects"))
	}
	res = labIn(2, "", "resource", "diff", "widgets")
	mustContain(t, "resource diff widgets", res.stdout, "CustomResourceDefinition "+widgetsCRD+": created", "Widget shop/w1: created",
		"not dry-run")

	// The deploy applies the CRD first, waits until it's Established,
	// then the Widget, in one go.
	res = labIn(0, "", "resource", "deploy", "widgets", "--follow")
	mustContain(t, "resource deploy widgets", res.stdout, "CustomResourceDefinition "+widgetsCRD+" created",
		"CustomResourceDefinition "+widgetsCRD+": established", "Widget shop/w1 created")
	deps := s.labObj(t, admin, append([]string{"deployment", "list", "widgets"}, k8s...)...).items()
	d := s.labObj(t, admin, append([]string{"deployment", "get", deps[0].str("id")}, k8s...)...)
	mustEqual(t, "deployment get: the deploy's status", d.str("status"), "succeeded")
	mustEqual(t, "the Widget in vm-5", kubectl("-n", "shop", "get", widgetsCRD, "w1", "-o", "jsonpath={.spec.size}"), "3")
	mustEqual(t, "the CRD's project", kubectl("get", "crd", widgetsCRD, "-o", `jsonpath={.metadata.labels.mylab\.project_id}`), project)
	widgetsID := r.str("id")
	mustEqual(t, "the CRD's resource", kubectl("get", "crd", widgetsCRD, "-o", `jsonpath={.metadata.labels.mylab\.resource_id}`),
		widgetsID)

	// 3. Without the CRD in the file: it stays in the cluster, missing.
	content := s.sh(t, "client", "cat", crdFile)
	widgetOnly := content[strings.Index(content, "---\n")+4:]
	res = labIn(0, widgetOnly, "resource", "apply", "-f", "-", "--resource", "widgets", "--deploy", "--follow")
	mustContain(t, "widgets without its CRD", res.stdout, "Widget shop/w1 unchanged", "CustomResourceDefinition "+widgetsCRD+" kept")
	mustEqual(t, "the CRD after the deploy", kubectl("get", "crd", widgetsCRD, "-o", "name"),
		"customresourcedefinition.apiextensions.k8s.io/"+widgetsCRD)
	r = s.labObj(t, admin, append([]string{"resource", "get", "widgets", "-o", "json"}, k8s...)...)
	crd = find(toObjs(r.get("objects")), "name", widgetsCRD)
	if crd == nil || crd.str("missing") != "true" || crd.str("namespace") != "" {
		t.Errorf("resource get widgets: the CRD is %v, want it missing", crd)
	}
	mustEqual(t, "the Widget, still in the latest revision", find(toObjs(r.get("objects")), "name", "w1").str("missing"), "false")

	// Deleting it is an admin's undeploy that asks for it.
	s.lab(t, admin, "member", "set", maintainer.ID, "--role", "maintainer", "--project", project)
	s.labRefused(t, maintainer, "permission_denied", "resource", "undeploy", "widgets", "--confirm", "widgets", "--delete-crds",
		"--project", project)
	s.lab(t, admin, "member", "remove", maintainer.ID, "--project", project)
	res = labIn(0, "", "resource", "undeploy", "widgets", "--confirm", "widgets", "--delete-crds", "--follow")
	mustContain(t, "resource undeploy widgets --delete-crds", res.stdout, "Widget shop/w1 deleted",
		"CustomResourceDefinition "+widgetsCRD+" deleted")
	waitFor(t, 2*time.Minute, "the CRD gone from vm-5", func() (bool, string) {
		_, errOut, code := s.shCode(t, "vm-5", "k3s", "kubectl", "get", "crd", widgetsCRD)
		return code != 0 && strings.Contains(errOut, "NotFound"), errOut
	})
	mustEqual(t, "resource delete widgets", lab("resource", "delete", "widgets"), "Resource deleted.\n")
	connectedProjectCRDs(t, s, project, widgetsID, content)
	s.labObj(t, admin, "project", "update", "e2e-k8s", "--cluster-kinds", "")
}

// connectedProjectCRDs: step 4 of area 40, in e2e-crd, connected to
// ext-k8s, where the CRD of crd.yaml is e2e-k8s's resource's, by its
// labels, as e2e-k8s's deploy left it in a cluster that it had used: the
// same CRD is refused with 409 owned_by_another_project. A CRD that
// ext-k8s's admin applied by hand, without myLab's labels, is refused with
// 409 object_not_managed, then adopted with --adopt. content is crd.yaml.
func connectedProjectCRDs(t *testing.T, s *suite, otherProject, otherResource, content string) {
	admin := s.user(t, "admin")
	prj := []string{"--project", "e2e-crd"}
	lab := func(args ...string) string {
		t.Helper()
		return s.lab(t, admin, append(args, prj...)...)
	}
	labIn := func(want int, stdin string, args ...string) result {
		t.Helper()
		return s.run(t, call{user: admin, args: append(args, prj...), stdin: []byte(stdin), want: want})
	}
	kubectl := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(s.sh(t, "ext-k8s", append([]string{"kubectl"}, args...)...))
	}

	adminKubeconfig(t, s)
	p := s.labObj(t, admin, "project", "create", "e2e-crd", "--cluster-type", "kubernetes", "--cluster-source", "connected",
		"--description", "The end-to-end suite's second project with CRDs")
	s.setID("project", "e2e-crd", p.str("id"))
	s.labObj(t, admin, "project", "update", "e2e-crd", "--cluster-kinds", crdKind)
	// Connected without --cluster-scoped: the workers write nothing
	// outside the project's namespaces.
	connect := func(args ...string) string {
		t.Helper()
		return lab(append([]string{"cluster", "connect", "--kubeconfig", extKubeconfig, "--ca-file",
			"/usr/local/share/ca-certificates/mylab-e2e.crt", "--replicas", "1"}, args...)...)
	}
	connect()
	waitFor(t, 4*time.Minute, "e2e-crd's worker inside ext-k8s, connected", func() (bool, string) {
		var saw []string
		for _, w := range s.labObj(t, admin, append([]string{"worker", "list", "-o", "json"}, prj...)...).items() {
			if w.str("status") != "active" {
				continue
			}
			saw = append(saw, w.str("hostname")+" "+w.str("connected")+" "+w.str("facts.kubernetes.state"))
			if w.str("connected") == "true" && w.str("facts.kubernetes.state") == "ready" &&
				strings.Contains(w.str("capabilities"), "k8s.object_owners") {
				return true, ""
			}
		}
		return false, strings.Join(saw, "; ")
	})
	mustContain(t, "namespace create shop", lab("namespace", "create", "shop"), "shop")

	// Without --cluster-scoped, the project's allowed kinds are refused
	// before a deploy starts, and the preview says why; the connect that
	// opts in gives the workers the role at once.
	labIn(0, gadgetsFile, "resource", "apply", "-f", "-", "--resource", "gadgets")
	res := s.labRefused(t, admin, "cluster_scoped_not_permitted", append([]string{"resource", "deploy", "gadgets"}, prj...)...)
	mustContain(t, "resource deploy gadgets without --cluster-scoped", res.stderr, "--cluster-scoped")
	res = labIn(1, "", "resource", "diff", "gadgets")
	mustContain(t, "resource diff gadgets without --cluster-scoped", res.stdout,
		"CustomResourceDefinition "+gadgetsCRD+": failed", "--cluster-scoped")
	as := "--as=system:serviceaccount:mylab-system:mylab-worker"
	canPatch := func() string {
		t.Helper()
		out, _, _ := s.shCode(t, "ext-k8s", "kubectl", "auth", "can-i", "patch", "customresourcedefinitions", as)
		return strings.TrimSpace(out)
	}
	mustEqual(t, "the workers may patch CRDs, without --cluster-scoped", canPatch(), "no")
	mustContain(t, "cluster connect --cluster-scoped", connect("--cluster-scoped"), "ClusterRole mylab-worker-cluster applied",
		"ClusterRoleBinding mylab-worker-cluster applied")
	mustEqual(t, "the workers may patch CRDs, with --cluster-scoped", canPatch(), "yes")

	// The CRD that ext-k8s has as e2e-k8s's resource's.
	labels := "  labels:\n    app.kubernetes.io/managed-by: mylab\n    mylab.project_id: " + otherProject +
		"\n    mylab.resource_id: " + otherResource + "\n"
	crdOnly := content[:strings.Index(content, "---\n")]
	owned := strings.Replace(crdOnly, "  name: "+widgetsCRD+"\n", "  name: "+widgetsCRD+"\n"+labels, 1)
	s.shIn(t, "ext-k8s", []byte(owned), "kubectl", "apply", "-f", "-")
	labIn(0, crdOnly, "resource", "apply", "-f", "-", "--resource", "widgets")
	s.labRefused(t, admin, "owned_by_another_project", append([]string{"resource", "deploy", "widgets"}, prj...)...)
	s.labRefused(t, admin, "owned_by_another_project", append([]string{"resource", "deploy", "widgets", "--adopt"}, prj...)...)
	mustEqual(t, "the other project's CRD, unchanged", kubectl("get", "crd", widgetsCRD, "-o",
		`jsonpath={.metadata.labels.mylab\.project_id}`), otherProject)
	mustEqual(t, "resource delete widgets in e2e-crd", lab("resource", "delete", "widgets"), "Resource deleted.\n")

	// A CRD that ext-k8s's admin applied: adopted only with --adopt.
	s.shIn(t, "ext-k8s", []byte(gadgetsFile), "kubectl", "apply", "-f", "-")
	s.labRefused(t, admin, "object_not_managed", append([]string{"resource", "deploy", "gadgets"}, prj...)...)
	res = labIn(0, "", "resource", "deploy", "gadgets", "--adopt", "--follow")
	mustContain(t, "resource deploy gadgets --adopt", res.stdout, "[mylab] adopting",
		"CustomResourceDefinition "+gadgetsCRD+" configured", "CustomResourceDefinition "+gadgetsCRD+": established")
	mustEqual(t, "the adopted CRD's project", kubectl("get", "crd", gadgetsCRD, "-o", `jsonpath={.metadata.labels.mylab\.project_id}`),
		p.str("id"))

	// Clean-up: the admin's undeploy deletes the adopted CRD; the other
	// project's goes as it came, by hand.
	res = labIn(0, "", "resource", "undeploy", "gadgets", "--confirm", "gadgets", "--delete-crds", "--follow")
	mustContain(t, "resource undeploy gadgets --delete-crds", res.stdout, "CustomResourceDefinition "+gadgetsCRD+" deleted")
	mustEqual(t, "resource delete gadgets", lab("resource", "delete", "gadgets"), "Resource deleted.\n")
	mustEqual(t, "namespace delete shop", lab("namespace", "delete", "shop", "--confirm", "shop"), "Namespace deleted.\n")
	lab("cluster", "disconnect", "--kubeconfig", extKubeconfig)
	mustEqual(t, "project delete e2e-crd", s.lab(t, admin, "project", "delete", "e2e-crd", "--confirm", "e2e-crd"),
		"Project deleted.\n")
	kubectl("delete", "crd", widgetsCRD, "--wait=true")
	waitFor(t, 2*time.Minute, "the CRDs gone from ext-k8s", func() (bool, string) {
		out, errOut, _ := s.shCode(t, "ext-k8s", "kubectl", "get", "crd", widgetsCRD, gadgetsCRD, "--ignore-not-found", "-o", "name")
		return strings.TrimSpace(out) == "", out + errOut
	})
}
