package labctl

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	resourceID         = "01a25eb5-0000-7000-8000-000000000010"
	resourcePreviewOp  = "POST /projects/" + projectID + "/resources/" + resourceID + "/preview"
	resourceDeployOp   = "POST /projects/" + projectID + "/resources/" + resourceID + "/deployments"
	resourceListOp     = "GET /projects/" + projectID + "/resources/" + resourceID + "/deployments"
	resourceUndeployOp = "POST /projects/" + projectID + "/resources/" + resourceID + "/undeploy"
)

// kubeMaster is a fake master whose project is a Kubernetes project, with
// the resource whoami.
func kubeMaster(t *testing.T) (*fakeMaster, *user) {
	t.Helper()
	m := newFakeMaster(t)
	m.json("GET /projects/"+projectID, `{"id":"`+projectID+`","name":"genomics","cluster_type":"kubernetes"}`)
	m.json("GET /projects/"+projectID+"/resources",
		`{"items":[{"id":"`+resourceID+`","name":"whoami","latest_revision":{"number":2}}],"next_cursor":null}`)
	return m, loggedIn(t, m)
}

// The preview of a changed Deployment and Secret, a pruned Ingress and a
// kept PVC, as the master answers it (K8S-06).
const changedResourcePreview = `{"resource_id":"` + resourceID + `","revision_number":2,"observed_at":"2026-12-13T13:00:00Z",
"objects":[
 {"group":"apps","kind":"Deployment","namespace":"shop","name":"whoami","action":"changed",
  "changes":[{"path":"spec.replicas","before":"1","after":"2"}],"keys":[],"error":null},
 {"group":"","kind":"Secret","namespace":"shop","name":"whoami","action":"changed","changes":[],"keys":["API_KEY"],"error":null},
 {"group":"","kind":"Service","namespace":"shop","name":"whoami","action":"unchanged","changes":[],"keys":[],"error":null}],
"pruned":[{"group":"networking.k8s.io","kind":"Ingress","namespace":"shop","name":"whoami"}],
"kept":[{"group":"","kind":"PersistentVolumeClaim","namespace":"shop","name":"data"}],
"warnings":[{"code":"image_unpinned","location":"documents[0].spec","message":"the image has no tag"}]}`

// resource diff prints each object, its changes and a Secret's keys, then
// what the deploy would prune and keep; it exits with 2 for a change, 0
// for none, and 1 when the cluster would refuse an object.
func TestResourceDiff(t *testing.T) {
	m, u := kubeMaster(t)
	m.json(resourcePreviewOp, changedResourcePreview)
	u.check(2, []string{"resource", "diff", "whoami"},
		"Deployment shop/whoami: changed\n  spec.replicas\n    - 1\n    + 2\n",
		"Secret shop/whoami: changed, the values of API_KEY\n",
		"Service shop/whoami: unchanged\n",
		"Ingress shop/whoami: pruned: the file no longer has it\n",
		"PersistentVolumeClaim shop/data: kept, with its data",
		"warning: documents[0].spec: the image has no tag\n")
	if cs := m.callsTo(resourcePreviewOp); len(cs) != 1 || cs[0].body != "{}" {
		t.Errorf("the preview was %+v", cs)
	}
	u.check(2, []string{"resource", "diff", "whoami", "--revision", "1"})
	if cs := m.callsTo(resourcePreviewOp); len(cs) != 2 || cs[1].body != `{"revision":1}` {
		t.Errorf("the preview of revision 1 was %+v", cs[len(cs)-1])
	}

	m.json(resourcePreviewOp, `{"resource_id":"`+resourceID+`","revision_number":2,"observed_at":"2026-12-13T13:00:00Z",
"objects":[{"group":"","kind":"Service","namespace":"shop","name":"whoami","action":"unchanged","changes":[],"keys":[],"error":null},
{"group":"apps","kind":"Deployment","namespace":"shop","name":"whoami","action":"unchanged","changes":[],"keys":[],"error":null,
 "warnings":["would violate PodSecurity \"restricted:latest\": runAsNonRoot != true"]}],
"pruned":[],"kept":[{"group":"","kind":"PersistentVolumeClaim","namespace":"shop","name":"data"}],"warnings":[]}`)
	u.check(0, []string{"resource", "diff", "whoami"}, "A deploy would change nothing.\n",
		"Deployment shop/whoami: unchanged\n  warning: would violate PodSecurity \"restricted:latest\": runAsNonRoot != true\n")

	m.json(resourcePreviewOp, `{"resource_id":"`+resourceID+`","revision_number":2,"observed_at":"2026-12-13T13:00:00Z",
"objects":[{"group":"example.com","kind":"Widget","namespace":"shop","name":"w","action":"failed","changes":[],"keys":[],
"error":"the cluster serves no kind Widget in example.com/v1"}],"pruned":[],"kept":[],"warnings":[]}`)
	u.check(1, []string{"resource", "diff", "whoami"}, "Widget shop/w: failed: the cluster serves no kind Widget")
	u.check(3, []string{"resource", "diff", "whoami", "--revision", "1", "-f", "x.yaml"}, "one or the other")
}

// In a Kubernetes project, deploy and deployment list work on a resource,
// and resource undeploy sends its confirmation and its options.
func TestResourceDeployAndUndeploy(t *testing.T) {
	m, u := kubeMaster(t)
	m.json(resourceDeployOp, `{"id":"`+deploymentID+`","status":"queued","resource_id":"`+resourceID+`"}`)
	u.check(0, []string{"deploy", "whoami", "--expected-revision", "2"}, deploymentID)
	if cs := m.callsTo(resourceDeployOp); len(cs) != 1 || cs[0].body != `{"expected_revision":2,"trigger":"cli"}` ||
		cs[0].header.Get("Idempotency-Key") == "" {
		t.Errorf("the deploy was %+v", cs)
	}

	m.json(resourceListOp, `{"items":[{"id":"`+deploymentID+`","action":"deploy","revision_number":2,"status":"succeeded",
"trigger":"cli","created_at":"2026-12-13T13:00:00Z"}],"next_cursor":null}`)
	u.check(0, []string{"deployment", "list", "whoami"}, deploymentID, "succeeded")
	if n := len(m.callsTo(resourceListOp)); n != 1 {
		t.Errorf("deployment list asked for the resource's deployments %d times", n)
	}

	m.json(resourceUndeployOp, `{"id":"`+deploymentID+`","status":"queued","action":"remove"}`)
	u.check(3, []string{"resource", "undeploy", "whoami"}, "--confirm is required")
	u.check(0, []string{"resource", "undeploy", "whoami", "--confirm", "whoami", "--delete-volumes"}, deploymentID)
	cs := m.callsTo(resourceUndeployOp)
	if len(cs) != 1 {
		t.Fatalf("the undeploy was %+v", cs)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(cs[0].body), &body); err != nil {
		t.Fatal(err)
	}
	if body["confirm"] != "whoami" || body["delete_volumes"] != true || body["trigger"] != "cli" || body["forget"] != nil {
		t.Errorf("the undeploy's body is %s", cs[0].body)
	}
}

// resource deploy --adopt, labctl deploy --adopt and resource apply
// --deploy --adopt take over a resource's cluster-scoped objects; a
// stack's deploy has none; resource undeploy --delete-crds deletes its
// CRDs (K8S-14).
func TestResourceAdoptAndCRDs(t *testing.T) {
	m, u := kubeMaster(t)
	m.json(resourceDeployOp, `{"id":"`+deploymentID+`","status":"queued","resource_id":"`+resourceID+`"}`)
	u.check(0, []string{"resource", "deploy", "whoami", "--adopt"}, deploymentID)
	u.check(0, []string{"deploy", "whoami", "--adopt"}, deploymentID)
	u.check(0, []string{"resource", "deploy", "whoami"}, deploymentID)
	cs := m.callsTo(resourceDeployOp)
	if len(cs) != 3 || cs[0].body != `{"adopt":true,"trigger":"cli"}` || cs[1].body != `{"adopt":true,"trigger":"cli"}` ||
		cs[2].body != `{"trigger":"cli"}` {
		t.Errorf("the deploys were %+v", cs)
	}
	u.check(3, []string{"resource", "apply", "-f", "whoami.yaml", "--adopt"}, "need --deploy")

	m.json(resourceUndeployOp, `{"id":"`+deploymentID+`","status":"queued","action":"remove"}`)
	u.check(0, []string{"resource", "undeploy", "whoami", "--confirm", "whoami", "--delete-crds"}, deploymentID)
	cs = m.callsTo(resourceUndeployOp)
	var body map[string]any
	if len(cs) != 1 || json.Unmarshal([]byte(cs[0].body), &body) != nil || body["delete_crds"] != true || body["delete_volumes"] != nil {
		t.Errorf("the undeploy was %+v", cs)
	}
}

// resource apply --deploy saves a new revision and its deployment in one
// request, with --adopt and --timeout, which the master saves together, or
// not at all (#244); a --timeout out of the master's range sends nothing; an
// unchanged file deploys the latest revision, as it is; and a resource that
// apply creates is deployed in the request that creates it.
func TestResourceApplyDeploy(t *testing.T) {
	m, u := kubeMaster(t)
	const (
		getOp       = "GET /projects/" + projectID + "/resources/" + resourceID
		revisionsOp = "POST /projects/" + projectID + "/resources/" + resourceID + "/revisions"
		createOp    = "POST /projects/" + projectID + "/resources"
		file        = "kind: ConfigMap\n"
		deployment  = `{"id":"` + deploymentID + `","status":"queued","resource_id":"` + resourceID + `"}`
	)
	apply := func(code int, name string, args []string, texts ...string) {
		t.Helper()
		u.env.Stdin = strings.NewReader(file)
		u.check(code, append([]string{"resource", "apply", "-f", "-", "--resource", name}, args...), texts...)
	}
	m.json(getOp, `{"id":"`+resourceID+`","name":"whoami","content":"old","latest_revision":{"number":2}}`)
	m.json(revisionsOp, `{"id":"r3","number":3,"deployment":`+deployment+`}`)
	apply(0, "whoami", []string{"--deploy", "--adopt", "--timeout", "2m"}, "Revision 3 of the resource whoami saved.", deploymentID)
	if cs := m.callsTo(revisionsOp); len(cs) != 1 ||
		cs[0].body != `{"adopt":true,"base_revision":2,"content":"kind: ConfigMap\n","deploy":true,"timeout_seconds":120,"trigger":"cli"}` {
		t.Errorf("the revision was %+v", cs)
	}
	if cs := m.callsTo(resourceDeployOp); len(cs) != 0 {
		t.Errorf("a new revision was deployed with a request of its own: %+v", cs)
	}

	m.handle(revisionsOp, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 409, "deployment_in_progress", "a deployment of the resource is queued or running", "")
	})
	apply(3, "whoami", []string{"--deploy"}, "deployment_in_progress")
	before := len(m.allCalls())
	apply(3, "whoami", []string{"--deploy", "--timeout", "30s"}, "--timeout must be from 60s to 1h")
	if calls := m.allCalls(); len(calls) != before {
		t.Errorf("a timeout out of range sent %+v", calls[before:])
	}
	if cs := m.callsTo(resourceDeployOp); len(cs) != 0 {
		t.Errorf("a refused save was deployed: %+v", cs)
	}

	m.json(getOp, `{"id":"`+resourceID+`","name":"whoami","content":"kind: ConfigMap\n","latest_revision":{"number":3}}`)
	m.json(resourceDeployOp, deployment)
	apply(0, "whoami", []string{"--deploy"}, "unchanged, at revision 3", deploymentID)
	if cs := m.callsTo(resourceDeployOp); len(cs) != 1 || cs[0].body != `{"expected_revision":3,"trigger":"cli"}` {
		t.Errorf("the deploy of the unchanged file was %+v", cs)
	}

	m.json(createOp, `{"id":"new","name":"fresh","latest_revision":{"number":1},"deployment":`+deployment+`}`)
	apply(0, "fresh", []string{"--deploy"}, "Resource fresh created, with revision 1.", deploymentID)
	if cs := m.callsTo(createOp); len(cs) != 1 || !strings.Contains(cs[0].body, `"deploy":true`) ||
		!strings.Contains(cs[0].body, `"name":"fresh"`) {
		t.Errorf("the create was %+v", cs)
	}
	if cs := m.callsTo(resourceDeployOp); len(cs) != 1 {
		t.Errorf("a created resource was deployed with a request of its own: %+v", cs)
	}
}

// revision restore --deploy, in a Kubernetes project, restores the
// resource's revision and deploys it in one request, as a stack's restore
// does (#253): a refused deploy saves nothing, and no deploy follows on its
// own; without --deploy, it restores only.
func TestResourceRestoreDeploy(t *testing.T) {
	m, u := kubeMaster(t)
	const (
		restoreOp  = "POST /projects/" + projectID + "/resources/" + resourceID + "/revisions/1/restore"
		deployment = `{"id":"` + deploymentID + `","status":"queued","resource_id":"` + resourceID + `"}`
	)
	m.json(restoreOp, `{"id":"r3","number":3,"restored_from":1,"deployment":`+deployment+`}`)
	u.check(0, []string{"revision", "restore", "whoami", "1", "--deploy", "--timeout", "2m", "--description", "Back"},
		"Revision 3 saved.", deploymentID)
	if cs := m.callsTo(restoreOp); len(cs) != 1 ||
		cs[0].body != `{"deploy":true,"description":"Back","timeout_seconds":120,"trigger":"cli"}` ||
		cs[0].header.Get("Idempotency-Key") == "" {
		t.Errorf("the restore was %+v", cs)
	}
	if cs := m.callsTo(resourceDeployOp); len(cs) != 0 {
		t.Errorf("the restored revision was deployed with a request of its own: %+v", cs)
	}

	m.handle(restoreOp, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 409, "deployment_in_progress", "a deployment of the resource is queued or running", "")
	})
	u.check(3, []string{"revision", "restore", "whoami", "1", "--deploy"}, "deployment_in_progress")
	before := len(m.allCalls())
	u.check(3, []string{"revision", "restore", "whoami", "1", "--deploy", "--timeout", "30s"}, "--timeout must be from 60s to 1h")
	if calls := m.allCalls(); len(calls) != before {
		t.Errorf("a timeout out of range sent %+v", calls[before:])
	}
	if cs := m.callsTo(resourceDeployOp); len(cs) != 0 {
		t.Errorf("a refused restore was deployed: %+v", cs)
	}

	m.json(restoreOp, `{"id":"r4","number":4,"restored_from":1,"source":"restore","deployment":null}`)
	u.check(0, []string{"revision", "restore", "whoami", "1"}, "r4")
	if cs := m.callsTo(restoreOp); cs[len(cs)-1].body != `{}` {
		t.Errorf("a restore without --deploy sent %s", cs[len(cs)-1].body)
	}
}

// project update --cluster-kinds sends the kinds, group/Kind, or Kind for
// the core group; "" clears them; and project get shows them (K8S-14).
func TestProjectClusterKinds(t *testing.T) {
	m, u := kubeMaster(t)
	const op = "PATCH /projects/" + projectID
	m.json(op, `{"id":"`+projectID+`","name":"genomics","cluster_type":"kubernetes","cluster_kinds":[`+
		`{"group":"apiextensions.k8s.io","kind":"CustomResourceDefinition"},{"group":"","kind":"PersistentVolume"}]}`)
	u.check(0, []string{"project", "update", "genomics", "--cluster-kinds",
		"apiextensions.k8s.io/CustomResourceDefinition, PersistentVolume"},
		"Cluster kinds:", "apiextensions.k8s.io/CustomResourceDefinition, PersistentVolume")
	u.check(0, []string{"project", "update", "genomics", "--cluster-kinds", ""})
	u.check(3, []string{"project", "update", "genomics", "--cluster-kinds", "a.example.com/"}, "isn't a kind")
	cs := m.callsTo(op)
	if len(cs) != 2 || cs[0].body != `{"cluster_kinds":[{"group":"apiextensions.k8s.io","kind":"CustomResourceDefinition"},`+
		`{"group":"","kind":"PersistentVolume"}]}` || cs[1].body != `{"cluster_kinds":[]}` {
		t.Errorf("the updates were %+v", cs)
	}
}
