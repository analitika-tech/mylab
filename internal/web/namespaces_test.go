package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// kubeReaderEmail holds kubeReader, a custom role that reads a Kubernetes
// project's namespaces and resources, and nothing else of them.
const (
	kubeReaderEmail = "kim@lab.test"
	kubeReader      = "kube-reader"
)

// whoamiFile is a resource's file, a Deployment and its Service in shop,
// and whoamiV2 its next revision, with two replicas.
const (
	whoamiFile = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: whoami\n  namespace: shop\nspec:\n  replicas: 1\n" +
		"---\napiVersion: v1\nkind: Service\nmetadata:\n  name: whoami\n  namespace: shop\nspec:\n  ports:\n    - port: 80\n"
	whoamiV2 = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: whoami\n  namespace: shop\nspec:\n  replicas: 2\n" +
		"---\napiVersion: v1\nkind: Service\nmetadata:\n  name: whoami\n  namespace: shop\nspec:\n  ports:\n    - port: 80\n"
)

func namespacesURL(p *fakeProject) string                     { return "/projects/" + p.id + "/namespaces" }
func namespaceURL(p *fakeProject, ns *fakeNamespace) string   { return namespacesURL(p) + "/" + ns.id }
func resourcesURL(p *fakeProject) string                      { return "/projects/" + p.id + "/resources" }
func resourceURL(p *fakeProject, res *fakeResource) string    { return resourcesURL(p) + "/" + res.id }
func resourceAPIURL(p *fakeProject, res *fakeResource) string { return resourceAPIPath(p.id, res.id) }

// withKubeLab adds a Kubernetes project, Shop, which the admin owns, with
// the namespace shop, which the cluster has, and the resource whoami in
// it; and the kube reader.
func withKubeLab(api *fakeAPI) (*fakeProject, *fakeNamespace, *fakeResource) {
	shop := api.addProject("Shop", map[string][]string{adminEmail: {"owner"}})
	shop.clusterType = clusterKubernetes
	ns := api.addNamespace(shop, "shop")
	whoami := api.addResource(shop, "whoami", whoamiFile)
	api.addUser(kubeReaderEmail, "Kim Kube", "")
	api.addRole(kubeReader, "project", []string{"project.read", "namespaces.read", "resources.read", "deployments.read"})
	shop.roles[kubeReaderEmail] = []string{kubeReader}
	return shop, ns, whoami
}

// A Kubernetes project's side navigation has Namespaces and Resources,
// each for a holder of its read permission, and never Stacks; a Swarm
// project's has Stacks, and never the others, whose pages are the 404
// page there. Resources is current on a deployment's page, as Stacks is in
// a Swarm project.
func TestKubernetesNavigation(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, whoami := withKubeLab(api)
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get("/projects/" + shop.id)
	checkHTML(t, "GET the Kubernetes project", rec, `<p id="nav-deployments" class="sidenav-title">Deployments</p>`,
		`<a href="`+namespacesURL(shop)+`" class="sidenav-link">`, `<a href="`+resourcesURL(shop)+`" class="sidenav-link">`)
	if strings.Contains(rec.Body.String(), `href="/projects/`+shop.id+`/stacks"`) {
		t.Error("GET the Kubernetes project: its side navigation has Stacks")
	}
	d := api.addResourceDeployment(shop, whoami, actionDeploy, runSucceeded, "")
	checkHTML(t, "GET a resource's deployment", admin.get("/projects/"+shop.id+"/deployments/"+d.id),
		`<a href="`+resourcesURL(shop)+`" class="sidenav-link" aria-current="page">`)

	rec = admin.get("/projects/" + lab.id)
	for _, path := range []string{"/namespaces", "/resources"} {
		if strings.Contains(rec.Body.String(), `href="/projects/`+lab.id+path+`"`) {
			t.Errorf("GET the Swarm project: its side navigation has %s", path)
		}
	}
	for _, path := range []string{"/namespaces", "/namespaces/new", "/namespaces/ns-1", "/namespaces/ns-1/delete", "/resources",
		"/resources/new", "/resources/res-1", "/resources/res-1/revisions", "/resources/res-1/revisions/1",
		"/resources/res-1/deployments", "/resources/res-1/preview", "/resources/res-1/undeploy", "/resources/res-1/delete"} {
		checkPage(t, "GET "+path+" of the Swarm project", admin.get("/projects/"+lab.id+path), http.StatusNotFound, "Page not found")
	}

	// A member without namespaces.read or resources.read has neither link.
	shop.roles[memberEmail] = []string{"viewer"}
	rec = signedInAs(t, api, memberEmail).get("/projects/" + shop.id)
	if body := rec.Body.String(); strings.Contains(body, namespacesURL(shop)) || strings.Contains(body, resourcesURL(shop)) {
		t.Error("GET the Kubernetes project, as a viewer without their permissions: Namespaces or Resources")
	}
}

func TestNamespaceList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, ns, whoami := withKubeLab(api)
	ns.description = "The <shop>"
	gone := api.addNamespace(shop, "old")
	out := false
	gone.inCluster = &out
	unknown := api.addNamespace(shop, "unknown")
	unknown.inCluster = nil
	broken := api.addNamespace(shop, "broken")
	broken.broken = true
	admin := signedInAs(t, api, adminEmail)

	// Each namespace links to its page, with its description, escaped,
	// whether the cluster has it, and the resources that use it, linked;
	// one whose details the API fails says so.
	rec := admin.get(namespacesURL(shop))
	checkPage(t, "GET the namespaces", rec, http.StatusOK, "The <shop>", "In the cluster", "Not in the cluster", "Unknown",
		"Details unavailable")
	checkHTML(t, "GET the namespaces", rec, `<title>Namespaces · Shop · mylab</title>`,
		`<a href="`+namespaceURL(shop, ns)+`" class="link">shop</a>`,
		`<a href="`+resourceURL(shop, whoami)+`" class="link font-mono text-code-02 wrap-anywhere">whoami</a>`,
		`<a href="`+namespacesURL(shop)+`/new" class="btn btn-primary">Create namespace</a>`,
		`<a href="`+namespacesURL(shop)+`" class="sidenav-link" aria-current="page">`)
	if rows := tableRows(rec); len(rows) != 4 {
		t.Errorf("GET the namespaces: %d rows, want 4", len(rows))
	}

	// A reader sees them without Create namespace; a member without
	// namespaces.read gets the 403 page.
	if body := signedInAs(t, api, kubeReaderEmail).get(namespacesURL(shop)).Body.String(); strings.Contains(body, "Create namespace") {
		t.Error("GET the namespaces, as a reader: Create namespace, want none")
	}
	shop.roles[memberEmail] = []string{"viewer"}
	checkPage(t, "GET the namespaces, as a viewer", signedInAs(t, api, memberEmail).get(namespacesURL(shop)), http.StatusForbidden,
		namespacesNotAllowed)
}

func TestCreateNamespace(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _ := withKubeLab(api)
	shop.foreignNamespaces = []string{"legacy"}
	admin := signedInAs(t, api, adminEmail)
	list := namespacesURL(shop)

	rec := admin.get(list + "/new")
	checkPage(t, "GET Create namespace", rec, http.StatusOK, "Create namespace", "default, mylab-system and the names that start with kube-")
	checkHTML(t, "GET Create namespace", rec, `<form method="post" action="`+list+`" class="panel space-y-8 p-4">`,
		`data-busy="Creating…">Create namespace</button>`)

	// What the API refuses shows under the name, or above the form.
	for _, tc := range []struct {
		name, value string
		status      int
		texts       []string
	}{
		{"a name that isn't one", "Web!", http.StatusUnprocessableEntity, []string{"Name isn't 1 to 63 lower-case letters"}},
		{"a reserved name", "kube-public", http.StatusUnprocessableEntity, []string{"That name is Kubernetes' or mylab's own: choose another."}},
		{"a name that's taken", "shop", http.StatusConflict, []string{"The project has a namespace with this name."}},
		{"the cluster's own", "legacy", http.StatusConflict,
			[]string{"The cluster has a namespace with this name that mylab doesn't manage: choose another."}},
	} {
		rec := admin.postValues(list, url.Values{"name": {tc.value}})
		checkPage(t, "POST a namespace with "+tc.name, rec, tc.status, append(tc.texts, "Namespace not created.")...)
	}
	shop.clusterDown = true
	checkPage(t, "POST a namespace without a cluster", admin.postValues(list, url.Values{"name": {"web"}}),
		http.StatusServiceUnavailable, "Namespace not created.", "No worker of the project can reach its Kubernetes cluster.",
		"Nothing was changed.")
	shop.clusterDown = false

	// Creating sends the name, trimmed, and the description, with LF, and
	// goes to its page.
	rec = admin.postValues(list, url.Values{"name": {" web "}, "description": {"The\r\nsite"}})
	if len(shop.namespaces) != 2 {
		t.Fatalf("POST a namespace: %d namespaces, want 2", len(shop.namespaces))
	}
	web := shop.namespaces[1]
	checkRedirect(t, "POST a namespace", rec, namespaceURL(shop, web))
	if web.name != "web" || web.description != "The\nsite" {
		t.Errorf("POST a namespace: the API got %+v", web)
	}
	checkPage(t, "GET the new namespace", admin.get(namespaceURL(shop, web)), http.StatusOK, "Namespace created.", "In the cluster")

	// A reader gets the 403 page.
	r := signedInAs(t, api, kubeReaderEmail)
	checkPage(t, "GET Create namespace, as a reader", r.get(list+"/new"), http.StatusForbidden, manageNamespacesNotAllowed)
	checkPage(t, "POST a namespace, as a reader", r.postValues(list, url.Values{"name": {"x"}}), http.StatusForbidden,
		manageNamespacesNotAllowed)
}

func TestNamespacePage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, ns, whoami := withKubeLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := namespaceURL(shop, ns)

	rec := admin.get(page)
	checkPage(t, "GET the namespace", rec, http.StatusOK, "In the cluster", "Save description", "Delete namespace",
		"persistent volume claims, with their data")
	checkHTML(t, "GET the namespace", rec, `<h1 class="font-mono text-heading-04 wrap-anywhere">shop</h1>`,
		`<a href="`+resourceURL(shop, whoami)+`" class="link font-mono text-code-02 wrap-anywhere">whoami</a>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete namespace</a>`,
		`<a href="`+namespacesURL(shop)+`" class="sidenav-link" aria-current="page">`)

	// The description saves, with LF.
	checkRedirect(t, "POST the description", admin.postValues(page, url.Values{"description": {"A\r\nshop"}}), page)
	if ns.description != "A\nshop" {
		t.Errorf("POST the description: %q", ns.description)
	}
	checkPage(t, "GET the namespace after its description", admin.get(page), http.StatusOK, "Description saved.")

	// A reader sees the description, without forms.
	rec = signedInAs(t, api, kubeReaderEmail).get(page)
	checkPage(t, "GET the namespace, as a reader", rec, http.StatusOK, "A\nshop")
	if body := rec.Body.String(); strings.Contains(body, "Save description") || strings.Contains(body, "Delete namespace") {
		t.Error("GET the namespace, as a reader: a form, want none")
	}
	checkPage(t, "GET an unknown namespace", admin.get(namespacesURL(shop)+"/ns-nope"), http.StatusNotFound, "Page not found")
}

func TestDeleteNamespace(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, ns, whoami := withKubeLab(api)
	admin := signedInAs(t, api, adminEmail)
	form := namespaceURL(shop, ns) + "/delete"

	rec := admin.get(form)
	checkPage(t, "GET Delete namespace", rec, http.StatusOK, "Type “shop” to confirm",
		"Deleting the namespace deletes everything in it from the cluster")
	checkHTML(t, "GET Delete namespace", rec, `data-busy="Deleting…">Delete namespace</button>`)

	// A name that isn't the namespace's shows under the field; a namespace
	// that resources use lists them, linked.
	checkPage(t, "POST Delete with another name", admin.postValues(form, url.Values{"confirm": {"web"}}),
		http.StatusUnprocessableEntity, "That isn't the namespace's name.")
	rec = admin.postValues(form, url.Values{"confirm": {"shop"}})
	checkPage(t, "POST Delete of a namespace in use", rec, http.StatusConflict, "Namespace not deleted.",
		"Resources have objects in it", "Resources in the namespace")
	checkHTML(t, "POST Delete of a namespace in use", rec, `<a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a>`)

	// A cluster that can't answer, or a namespace that takes too long to
	// go, says so.
	shop.resources = nil
	shop.clusterDown = true
	checkPage(t, "POST Delete without a cluster", admin.postValues(form, url.Values{"confirm": {"shop"}}),
		http.StatusServiceUnavailable, "Namespace not deleted.", "Nothing was changed.")
	shop.clusterDown, shop.namespaceTimeout = false, true
	checkPage(t, "POST Delete that times out", admin.postValues(form, url.Values{"confirm": {"shop"}}),
		http.StatusGatewayTimeout, "Namespace not deleted yet.", "delete it again later")
	shop.namespaceTimeout = false

	// Deleting goes to the list.
	rec = admin.postValues(form, url.Values{"confirm": {" shop "}})
	checkRedirect(t, "POST Delete", rec, namespacesURL(shop))
	if len(shop.namespaces) != 0 {
		t.Error("POST Delete: the namespace stays")
	}
	checkPage(t, "GET the namespaces after a delete", admin.get(namespacesURL(shop)), http.StatusOK, "Namespace deleted.")
}
