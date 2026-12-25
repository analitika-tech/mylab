package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// crdFile is a resource's file with a CRD, cluster-scoped, and a custom
// resource of its kind.
const crdFile = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n" +
	"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: widgets\n  namespace: shop\n"

// A Kubernetes project's cluster-scoped kinds (K8S-14, UI-42): an admin
// changes them on the settings' page, and the project's owner sees them;
// a Swarm project has none.
func TestClusterKinds(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, _ := withKubeLab(api)
	shop.roles[memberEmail] = []string{"owner"}
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	settings := "/projects/" + shop.id + "/settings"
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(settings)
	checkPage(t, "an admin's settings", rec, http.StatusOK, "Cluster-scoped kinds", "None at first.")
	checkHTML(t, "an admin's settings", rec,
		`<form method="post" action="`+settings+`/cluster-kinds" class="panel space-y-8 p-4">`,
		`<textarea id="cluster-kinds" name="cluster_kinds" rows="4" class="field font-mono text-code-02" spellcheck="false" aria-describedby="cluster-kinds-hint">`,
		`<a href="/docs/current/deployments/resources#cluster-scoped-objects-and-crds" class="link">Cluster-scoped objects and CRDs</a>`)
	if strings.Contains(admin.get("/projects/"+lab.id+"/settings").Body.String(), "Cluster-scoped kinds") {
		t.Error("a Swarm project's settings: cluster-scoped kinds")
	}

	// Saving sends the kinds, a line or a comma each, Kind alone for the
	// core group.
	checkRedirect(t, "saving", admin.post(settings+"/cluster-kinds", map[string]string{
		"cluster_kinds": "apiextensions.k8s.io/CustomResourceDefinition\r\n\r\nPersistentVolume, example.com/*"}), settings)
	want := []apiClusterKind{{"apiextensions.k8s.io", "CustomResourceDefinition"}, {"", "PersistentVolume"}, {"example.com", "*"}}
	if got := shop.clusterKinds; len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("saving: the kinds are %v, want %v", got, want)
	}
	rec = admin.get(settings)
	checkPage(t, "after saving", rec, http.StatusOK, "Cluster-scoped kinds saved.")
	checkHTML(t, "after saving", rec, "\napiextensions.k8s.io/CustomResourceDefinition\nPersistentVolume\nexample.com/*</textarea>")

	// What the form or the API refuses shows under the field.
	checkPage(t, "a kind that isn't one", admin.post(settings+"/cluster-kinds", map[string]string{"cluster_kinds": "example.com/"}),
		http.StatusUnprocessableEntity, "Cluster-scoped kinds not saved.", "“example.com/” isn't a kind")
	checkPage(t, "a Namespace", admin.post(settings+"/cluster-kinds", map[string]string{"cluster_kinds": "PersistentVolume\nNamespace"}),
		http.StatusUnprocessableEntity, "“Namespace”: myLab creates the project's namespaces")
	checkPage(t, "a group that isn't one", admin.post(settings+"/cluster-kinds", map[string]string{"cluster_kinds": "bad_group/Thing"}),
		http.StatusUnprocessableEntity, "“bad_group/Thing”: its group must be empty for the core group")
	if len(shop.clusterKinds) != 3 {
		t.Errorf("a refused post changed the kinds: %v", shop.clusterKinds)
	}
	// Clearing them sends an empty list.
	checkRedirect(t, "clearing", admin.post(settings+"/cluster-kinds", map[string]string{"cluster_kinds": ""}), settings)
	if body := lastJSON(t, api, "/projects/"+shop.id); body["cluster_kinds"] == nil || len(shop.clusterKinds) != 0 {
		t.Errorf("clearing: the API got %v", body)
	}

	// The owner, who isn't an admin, sees them, and who changes them; a post
	// is the 403 page, without a call.
	shop.clusterKinds = want[:1]
	m := signedInAs(t, api, memberEmail)
	rec = m.get(settings)
	checkPage(t, "an owner's settings", rec, http.StatusOK, "apiextensions.k8s.io/CustomResourceDefinition", "Only an admin changes them.")
	if strings.Contains(rec.Body.String(), "/cluster-kinds") {
		t.Error("an owner's settings: the kinds' form")
	}
	before := len(callsOf(api, http.MethodPatch, "/projects/"+shop.id))
	checkPage(t, "an owner's post", m.post(settings+"/cluster-kinds", map[string]string{"cluster_kinds": "*/*"}),
		http.StatusForbidden, clusterKindsNotAllowed)
	if len(callsOf(api, http.MethodPatch, "/projects/"+shop.id)) != before {
		t.Error("an owner's post: a call of the API")
	}
}

// A resource of a project that allows cluster-scoped kinds: its deploy's
// Adopt existing objects, which the API's object_not_managed asks for; an
// admin's Also delete its CRDs, with its warning; and a kept CRD, Missing.
func TestClusterScopedResource(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, whoami := withKubeLab(api)
	shop.roles[memberEmail] = []string{"owner"}
	op := api.addResource(shop, "operator", crdFile)
	op.missing = []fakeObject{{group: "apiextensions.k8s.io", version: "v1", kind: "CustomResourceDefinition", name: "gadgets.example.com"}}
	op.unmanaged = []string{"CustomResourceDefinition widgets.example.com"}
	page := resourceURL(shop, op)
	admin := signedInAs(t, api, adminEmail)

	// Without cluster kinds, the deploy has no Adopt.
	if strings.Contains(admin.get(resourceURL(shop, whoami)).Body.String(), "Adopt existing objects") {
		t.Error("a project without cluster kinds: Adopt existing objects")
	}
	shop.clusterKinds = []apiClusterKind{{"apiextensions.k8s.io", "CustomResourceDefinition"}}
	rec := admin.get(page)
	checkPage(t, "the resource", rec, http.StatusOK, "Adopt existing objects", "Another project's objects are never taken over.",
		"gadgets.example.com", "Missing: the latest revision no longer has the CRD")
	checkHTML(t, "the resource", rec, `gadgets.example.com <span class="tag tag-sm">Missing</span>`,
		`<input id="adopt" name="adopt" value="true" type="checkbox" class="peer checkbox" aria-describedby="adopt-hint">`)
	if strings.Contains(rec.Body.String(), `title="The latest revision`) {
		t.Error("the resource: a tooltip, want the note under the objects")
	}

	// A deploy of objects that the cluster has without myLab's labels says
	// to adopt them, naming them; Adopt deploys them.
	rec = admin.postValues(page+"/deploy", url.Values{"expected_revision": {"1"}, "idempotency_key": {"k-1"}})
	checkPage(t, "a deploy without adopt", rec, http.StatusConflict, "Not deployed.", "check Adopt existing objects",
		"The CustomResourceDefinition widgets.example.com has no label of myLab's: adopt takes it over.", "object_not_managed")
	rec = admin.postValues(page+"/deploy", url.Values{"expected_revision": {"1"}, "idempotency_key": {"k-2"}, "adopt": {"true"}})
	d := shop.deployments[len(shop.deployments)-1]
	checkRedirect(t, "a deploy with adopt", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	if body := lastJSON(t, api, "/projects/"+shop.id+"/resources/"+op.id+"/deployments"); body["adopt"] != true {
		t.Errorf("a deploy with adopt: the API got %v", body)
	}
	d.status = runSucceeded
	checkPage(t, "the preview", admin.get(page+"/preview"), http.StatusOK, "Adopt existing objects")

	// The removal's page: an admin's Also delete its CRDs, with its warning.
	rec = admin.get(page + "/undeploy")
	checkPage(t, "an admin's removal", rec, http.StatusOK, "Also delete its CRDs", "Deleting a CRD deletes every object of its kind.")
	rec = admin.postValues(page+"/undeploy", url.Values{"confirm": {"operator"}, "delete_crds": {"true"}, "idempotency_key": {"k-3"}})
	d = shop.deployments[len(shop.deployments)-1]
	checkRedirect(t, "a removal with the CRDs", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	if body := lastJSON(t, api, "/projects/"+shop.id+"/resources/"+op.id+"/undeploy"); body["delete_crds"] != true {
		t.Errorf("a removal with the CRDs: the API got %v", body)
	}
	checkPage(t, "the removal", admin.get("/projects/"+shop.id+"/deployments/"+d.id), http.StatusOK,
		"Its CRDs are deleted too, with every object of their kinds.")
	d.status = runSucceeded

	// The owner, who isn't an admin, has no Also delete its CRDs, and a
	// post of it sends none; nor has a resource without a CRD.
	m := signedInAs(t, api, memberEmail)
	if strings.Contains(m.get(page+"/undeploy").Body.String(), "Also delete its CRDs") {
		t.Error("an owner's removal: Also delete its CRDs")
	}
	m.postValues(page+"/undeploy", url.Values{"confirm": {"operator"}, "delete_crds": {"true"}, "idempotency_key": {"k-4"}})
	if body := lastJSON(t, api, "/projects/"+shop.id+"/resources/"+op.id+"/undeploy"); body["delete_crds"] != nil {
		t.Errorf("an owner's removal: the API got %v", body)
	}
	if strings.Contains(admin.get(resourceURL(shop, whoami)+"/undeploy").Body.String(), "Also delete its CRDs") {
		t.Error("a removal of a resource without a CRD: Also delete its CRDs")
	}
}
