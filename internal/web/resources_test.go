package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestResourceList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, whoami := withKubeLab(api)
	whoami.description = "The <whoami> app"
	api.addResource(shop, "api", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: api\n  namespace: shop\n")
	broken := api.addResource(shop, "db", whoamiFile)
	broken.broken = true
	list := resourcesURL(shop)
	admin := signedInAs(t, api, adminEmail)

	// The list has the resources, a page at a time, each linking to its
	// page, with its description, escaped, its latest revision, and its
	// objects' kinds and namespaces, from each one's details; and Create
	// resource for those who may.
	rec := admin.get(list)
	checkPage(t, "GET the resources", rec, http.StatusOK, "The <whoami> app")
	checkHTML(t, "GET the resources", rec, `<title>Resources · Shop · mylab</title>`,
		`<a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a>`,
		`<span class="tag">Deployment</span><span class="tag">Service</span>`,
		`<p class="mt-1 text-label-01 wrap-anywhere">In <span class="font-mono">shop</span></p>`,
		`<a href="`+list+`/new" class="btn btn-primary">Create resource</a>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`)
	next := html.UnescapeString(between(rec.Body.String(), `<a href="`+list+`?`, `" class="btn btn-secondary">Next page</a>`))
	if rows := tableRows(rec); len(rows) != 2 || next == "" {
		t.Fatalf("GET the resources: %d rows, next %q; want a page of 2, and a next one", len(rows), next)
	}
	checkPage(t, "GET the resources' next page", admin.get(list+"?"+next), http.StatusOK, "Objects unavailable")

	// A reader sees them, without Create resource; a viewer without
	// resources.read gets the 403 page.
	if body := signedInAs(t, api, kubeReaderEmail).get(list).Body.String(); strings.Contains(body, "Create resource") {
		t.Error("GET the resources, as a reader: Create resource, want none")
	}
	shop.roles[memberEmail] = []string{"viewer"}
	checkPage(t, "GET the resources, as a viewer", signedInAs(t, api, memberEmail).get(list), http.StatusForbidden, resourcesNotAllowed)
}

func TestCreateResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _ := withKubeLab(api)
	api.addNamespace(shop, "web")
	list := resourcesURL(shop)
	admin := signedInAs(t, api, adminEmail)

	// The form has the name, the description, the default namespace, a
	// select of the project's namespaces, the file, in the code editor of
	// the yaml kind, and what the revision is.
	rec := admin.get(list + "/new")
	checkPage(t, "GET Create resource", rec, http.StatusOK, "Create resource", "Default namespace")
	checkHTML(t, "GET Create resource", rec, `<code-editor kind="yaml" document="new" class="block">`,
		`<form method="post" action="`+list+`" class="panel space-y-8 p-4">`,
		`<button type="submit" formaction="`+list+`/validate" class="btn btn-secondary">Validate</button>`,
		`<option value="" selected>None</option>`, `<option value="shop">shop</option>`, `<option value="web">web</option>`,
		`id="revision_description" name="revision_description"`)

	// Validate shows the report, and saves nothing: the objects, the
	// variables, and the warnings, with Create variable for one that the
	// project lacks, as markers in the editor.
	file := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: greeting\ndata:\n  text: ${GREETING}\n"
	rec = admin.postValues(list+"/validate", url.Values{"name": {"greeting"}, "namespace": {"web"},
		"content": {strings.ReplaceAll(file, "\n", "\r\n")}})
	checkPage(t, "POST Validate, with warnings", rec, http.StatusOK, "File valid, with warnings.", "ConfigMap web/greeting",
		"Variable_missing: neither the project nor the platform has the variable GREETING")
	checkHTML(t, "POST Validate, with warnings", rec, `<li class="tag font-mono wrap-anywhere">GREETING</li>`,
		`data-line="6" data-column="9" data-severity="warning"`,
		`<a href="/projects/`+shop.id+`/variables/new?name=GREETING" class="link">Create variable`,
		`<code-editor kind="yaml" document="new" problems="content-problems" class="block">`,
		`<option value="web" selected>web</option>`)
	calls := callsOf(api, http.MethodPost, resourcesAPIPath(shop.id)+"/validate")
	if !strings.Contains(calls[0].body, `"name":"greeting"`) || !strings.Contains(calls[0].body, `"namespace":"web"`) ||
		strings.Contains(calls[0].body, `\r`) {
		t.Errorf("POST Validate: the API got %s", calls[0].body)
	}
	if len(shop.resources) != 1 {
		t.Error("POST Validate: a resource was created, want none")
	}

	// A file that the API refuses lists its errors, at their positions,
	// and saves nothing; so does a name that's taken, or isn't a name, and
	// a default namespace that isn't the project's.
	for _, tc := range []struct {
		name   string
		values url.Values
		status int
		html   string
	}{
		{"a cluster-scoped kind", url.Values{"name": {"ns"}, "content": {"apiVersion: v1\nkind: Namespace\nmetadata:\n  name: x\n"}},
			http.StatusUnprocessableEntity, `data-line="1" data-column="1" data-severity="error" data-message="Cluster_scoped_kind: Namespace is cluster-scoped`},
		{"an unknown namespace", url.Values{"name": {"x"}, "content": {strings.ReplaceAll(whoamiFile, "shop", "nope")}},
			http.StatusUnprocessableEntity, `data-severity="error" data-message="Namespace_unknown: the project has no namespace nope: create it first."`},
		{"a name that's taken", url.Values{"name": {"whoami"}, "content": {whoamiFile}}, http.StatusConflict,
			`<p id="name-error" class="error">Name is taken.</p>`},
		{"a name that isn't one", url.Values{"name": {"Who"}, "content": {whoamiFile}}, http.StatusUnprocessableEntity,
			`<p id="name-error" class="error">Name isn&#39;t 1 to 63 lower-case letters`},
		{"a file too long", url.Values{"name": {"big"}, "content": {strings.Repeat("#", 1100<<10)}}, http.StatusUnprocessableEntity,
			`<p id="content-error" class="error">File must be at most 1 MiB (1,048,576 bytes).</p>`},
	} {
		rec := admin.postValues(list, tc.values)
		checkPage(t, "POST a resource with "+tc.name, rec, tc.status, "Resource not created.")
		checkHTML(t, "POST a resource with "+tc.name, rec, tc.html)
	}
	if len(shop.resources) != 1 {
		t.Errorf("POST resources that the API refuses: %d resources, want 1", len(shop.resources))
	}

	// Creating sends the fields, with the line breaks as LF, and goes to
	// the resource's page.
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\n"
	rec = admin.postValues(list, url.Values{
		"name": {"web"}, "description": {"The\r\nsite"}, "namespace": {"web"}, "content": {strings.ReplaceAll(cm, "\n", "\r\n")},
		"revision_description": {"First"},
	})
	if len(shop.resources) != 2 {
		t.Fatalf("POST a resource: %d resources, want 2", len(shop.resources))
	}
	web := shop.resources[1]
	checkRedirect(t, "POST a resource", rec, resourceURL(shop, web))
	if web.name != "web" || web.description != "The\nsite" || web.namespace != "web" || web.latest().content != cm ||
		web.latest().description != "First" {
		t.Errorf("POST a resource: the API got %+v, %+v", web, web.latest())
	}
	checkPage(t, "GET the new resource", admin.get(resourceURL(shop, web)), http.StatusOK, "Resource created.", "Its file is revision 1.")

	// A reader gets the 403 page, without a call.
	r := signedInAs(t, api, kubeReaderEmail)
	checkPage(t, "GET Create resource, as a reader", r.get(list+"/new"), http.StatusForbidden, createResourceNotAllowed)
	checkPage(t, "POST Validate, as a reader", r.postValues(list+"/validate", url.Values{"content": {cm}}),
		http.StatusForbidden, createResourceNotAllowed)
}

func TestResourcePage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)

	// An admin's page has the objects, the deploy section with Preview
	// deploy, the details' form, and the form that saves a revision, from
	// the latest; a reader's, the file read-only.
	rec := admin.get(page)
	checkPage(t, "GET the resource", rec, http.StatusOK, "Save revision", "Save details", "Remove from the cluster", "Delete resource",
		"The resource has never been deployed.", "Deploy revision 1")
	checkHTML(t, "GET the resource", rec, `<h1 class="font-mono text-heading-04 wrap-anywhere">whoami</h1>`,
		`<a href="`+page+`/revisions" class="btn btn-secondary">Revisions</a>`,
		`<td class="whitespace-nowrap">Deployment</td><td class="font-mono text-code-02 wrap-anywhere">shop</td><td class="font-mono text-code-02 wrap-anywhere">whoami</td><td class="font-mono text-code-02 whitespace-nowrap">apps/v1</td>`,
		`<a href="`+page+`/preview" class="btn btn-secondary">Preview deploy</a>`,
		`<input type="hidden" name="expected_revision" value="1">`,
		`<input type="hidden" name="base_revision" value="1">`, `<input type="hidden" name="resource_id" value="`+whoami.id+`">`,
		`<code-editor kind="yaml" document="`+whoami.id+`" class="block">`,
		`<a href="`+page+`/undeploy" class="btn btn-danger-ghost">Remove from the cluster</a>`)
	rec = signedInAs(t, api, kubeReaderEmail).get(page)
	checkHTML(t, "GET the resource, as a reader", rec, `readonly`)
	for _, unwanted := range []string{"Save revision", "Delete resource", "Preview deploy", "Remove from the cluster"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("GET the resource, as a reader: %s, want none", unwanted)
		}
	}

	// Saving a revision sends it with its base, and its description.
	rec = admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {whoamiV2}, "revision_description": {"Two"}})
	checkRedirect(t, "POST a revision", rec, page)
	calls := callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/revisions")
	var body map[string]any
	_ = json.Unmarshal([]byte(calls[0].body), &body)
	if body["base_revision"] != float64(1) || body["content"] != whoamiV2 || body["description"] != "Two" || len(whoami.revisions) != 2 {
		t.Errorf("POST a revision: the API got %s", calls[0].body)
	}
	checkPage(t, "GET the resource after a revision", admin.get(page), http.StatusOK, "Revision 2 saved.")

	// The same content again changes nothing; a revision saved since, as
	// labctl resource apply does, keeps the posted file, links to the
	// comparison, and takes the latest as the base.
	checkPage(t, "POST an unchanged revision", admin.postValues(page, url.Values{"base_revision": {"2"}, "content": {whoamiV2}}),
		http.StatusConflict, "Nothing changed.")
	api.mu.Lock()
	whoami.addRevision(whoamiFile, "From labctl", "save", 0)
	api.mu.Unlock()
	mine := strings.ReplaceAll(whoamiV2, "replicas: 2", "replicas: 5")
	rec = admin.postValues(page, url.Values{"base_revision": {"2"}, "content": {mine}})
	checkPage(t, "POST a revision after another", rec, http.StatusConflict, "Revision not saved: another was saved first.",
		"Revision 3 is the latest now, and yours started from revision 2.", "replicas: 5")
	checkHTML(t, "POST a revision after another", rec, `<a href="`+page+`/revisions/2" class="link">Compare revision 2, which yours started from, with the latest</a>`,
		`<input type="hidden" name="base_revision" value="3">`)
	checkRedirect(t, "POST the revision again", admin.postValues(page, url.Values{"base_revision": {"3"}, "content": {mine}}), page)

	// The details save the description and the default namespace; one
	// that isn't the project's shows under its field.
	checkRedirect(t, "POST the details", admin.postValues(page, url.Values{"description": {"Who\r\nami"}, "namespace": {"shop"}}), page)
	if whoami.description != "Who\nami" || whoami.namespace != "shop" {
		t.Errorf("POST the details: %+v", whoami)
	}
	checkPage(t, "GET the resource after its details", admin.get(page), http.StatusOK, "Details saved.")
	checkPage(t, "POST an unknown default namespace", admin.postValues(page, url.Values{"description": {""}, "namespace": {"nope"}}),
		http.StatusUnprocessableEntity, "Details not saved.", "The project has no namespace nope: create it first, or choose another.")
}

func TestResourceRevisions(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	api.mu.Lock()
	whoami.addRevision(whoamiV2, "Two replicas", "save", 0)
	api.mu.Unlock()
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(page + "/revisions")
	checkPage(t, "GET the revisions", rec, http.StatusOK, "Two replicas", "Latest")
	checkHTML(t, "GET the revisions", rec, `<a href="`+page+`/revisions/2" class="link">Revision 2</a> <span class="tag">Latest</span>`,
		`<a href="`+page+`/revisions/1" class="link">Revision 1</a>`)

	// An older revision's page compares it with the latest, and restores
	// it, once, with its key.
	rec = admin.get(page + "/revisions/1")
	checkPage(t, "GET revision 1", rec, http.StatusOK, "Compared with the latest, revision 2", "Restore revision 1",
		"Lines marked − are this revision's, and lines marked + the latest's.")
	key := between(rec.Body.String(), `<input type="hidden" name="idempotency_key" value="`, `"`)
	rec = admin.postValues(page+"/revisions/1/restore", url.Values{"idempotency_key": {key}, "description": {"Back"}})
	checkRedirect(t, "POST restore", rec, page)
	if len(whoami.revisions) != 3 || whoami.latest().restoredFrom != 1 || whoami.latest().description != "Back" {
		t.Fatalf("POST restore: %+v", whoami.latest())
	}
	if got := callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/revisions/1/restore")[0].header.Get("Idempotency-Key"); got != key {
		t.Errorf("POST restore: Idempotency-Key %q, want %q", got, key)
	}
	checkPage(t, "GET the resource after a restore", admin.get(page), http.StatusOK, "Revision 1 restored.", "Its file is revision 3 now.")

	// Restoring the latest's content changes nothing; a file that the
	// validation refuses now shows its errors.
	checkPage(t, "POST restore of the same content", admin.postValues(page+"/revisions/1/restore", url.Values{}),
		http.StatusConflict, "Nothing restored.")
	api.mu.Lock()
	shop.namespaces = nil
	api.mu.Unlock()
	rec = admin.postValues(page+"/revisions/2/restore", url.Values{})
	checkPage(t, "POST restore of a file that's invalid now", rec, http.StatusUnprocessableEntity, "Revision not restored.",
		"the project has no namespace shop")
	checkPage(t, "GET a revision that isn't one", admin.get(page+"/revisions/x"), http.StatusNotFound, "Page not found")
}

// A resource's revision's page has Restore and deploy, for a holder of
// resources.update and deployments.create (UI-59): one restore with
// deploy: true and its key, which goes to the deployment. Each refusal
// shows on the revision's page, with the key and the description, and
// saves nothing: no worker, a deployment in progress, a missing variable,
// and cluster-scoped objects to adopt, whose Adopt existing objects the
// form has where the deploy has it. A holder of resources.update alone
// restores, without the button, and a post of it is the 403 page, without
// a call.
func TestRestoreAndDeployResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	api.mu.Lock()
	whoami.addRevision(whoamiV2+"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: g\n  namespace: shop\ndata:\n  g: ${NOPE}\n", "", "save", 0)
	whoami.addRevision(whoamiV2, "Two replicas", "save", 0)
	api.mu.Unlock()
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)
	unchanged := func(name string) {
		t.Helper()
		if len(whoami.revisions) != 3 || len(shop.deployments) != 0 {
			t.Errorf("%s: %d revisions, %d deployments, want 3 and none", name, len(whoami.revisions), len(shop.deployments))
		}
	}

	rec := admin.get(page + "/revisions/1")
	checkPage(t, "GET revision 1", rec, http.StatusOK, "Restore and deploy saves it and deploys it to the cluster: both, or neither.")
	checkHTML(t, "GET revision 1", rec,
		`<button type="submit" name="deploy" value="true" class="btn btn-secondary" data-busy="Deploying…">Restore and deploy</button>`)
	if contains(rec, "Adopt existing objects") {
		t.Error("GET revision 1 of a project without cluster kinds: Adopt existing objects")
	}
	key := html.UnescapeString(between(rec.Body.String(), `name="idempotency_key" value="`, `"`))
	restore := url.Values{"idempotency_key": {key}, "deploy": {"true"}, "description": {"Back"}}

	// No worker: neither the revision nor the deployment, and the form
	// keeps its key and description.
	shop.clusterDown = true
	rec = admin.postValues(page+"/revisions/1/restore", restore)
	checkPage(t, "POST Restore and deploy without a worker", rec, http.StatusServiceUnavailable, "Not restored, and not deployed.",
		"No worker of the project with Kubernetes credentials is connected")
	checkHTML(t, "POST Restore and deploy without a worker", rec, `name="idempotency_key" value="`+key+`"`, `value="Back"`)
	unchanged("POST Restore and deploy without a worker")
	shop.clusterDown = false

	// A missing variable links to Create variable.
	rec = admin.postValues(page+"/revisions/2/restore", url.Values{"idempotency_key": {"k-var"}, "deploy": {"true"}})
	checkPage(t, "POST Restore and deploy with a missing variable", rec, http.StatusUnprocessableEntity, "Not restored, and not deployed.",
		"The file requires variables that neither the project nor the platform has")
	checkHTML(t, "POST Restore and deploy with a missing variable", rec,
		`<a href="/projects/`+shop.id+`/variables/new?name=NOPE" class="link">Create variable`)
	unchanged("POST Restore and deploy with a missing variable")

	// A deployment in progress links to it.
	running := api.addResourceDeployment(shop, whoami, actionDeploy, runRunning, "")
	rec = admin.postValues(page+"/revisions/1/restore", restore)
	checkPage(t, "POST Restore and deploy while one runs", rec, http.StatusConflict, "Not restored, and not deployed.",
		"A deployment of the resource is queued or running: wait for it to finish, or cancel it.")
	checkHTML(t, "POST Restore and deploy while one runs", rec,
		`<a href="/projects/`+shop.id+`/deployments/`+running.id+`" class="link">See the deployment in progress</a>`)
	if len(whoami.revisions) != 3 || len(shop.deployments) != 1 {
		t.Errorf("POST Restore and deploy while one runs: %d revisions, %d deployments", len(whoami.revisions), len(shop.deployments))
	}
	running.status = runSucceeded

	// Cluster-scoped objects that the cluster has without mylab's labels:
	// the form has Adopt existing objects, as the deploy has, which a
	// refusal keeps.
	shop.clusterKinds = []apiClusterKind{{"apiextensions.k8s.io", "CustomResourceDefinition"}}
	whoami.unmanaged = []string{"CustomResourceDefinition widgets.example.com"}
	checkPage(t, "GET revision 1 with cluster kinds", admin.get(page+"/revisions/1"), http.StatusOK, "Adopt existing objects",
		"Only Restore and deploy uses it.")
	rec = admin.postValues(page+"/revisions/1/restore", restore)
	checkPage(t, "POST Restore and deploy without adopt", rec, http.StatusConflict, "Not restored, and not deployed.",
		"check Adopt existing objects", "The CustomResourceDefinition widgets.example.com has no label of mylab's: adopt takes it over.")
	if len(whoami.revisions) != 3 || len(shop.deployments) != 1 {
		t.Errorf("POST Restore and deploy without adopt: %d revisions, %d deployments", len(whoami.revisions), len(shop.deployments))
	}

	// Adopt: revision 4, with revision 1's file, and its deployment, in
	// one request, then the deployment's page.
	restore.Set("adopt", "true")
	rec = admin.postValues(page+"/revisions/1/restore", restore)
	if len(whoami.revisions) != 4 || whoami.latest().restoredFrom != 1 || len(shop.deployments) != 2 || shop.deployments[1].revision != 4 {
		t.Fatalf("POST Restore and deploy: %d revisions, %d deployments", len(whoami.revisions), len(shop.deployments))
	}
	d := shop.deployments[1]
	checkRedirect(t, "POST Restore and deploy", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	calls := callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/revisions/1/restore")
	call := calls[len(calls)-1]
	var body map[string]any
	_ = json.Unmarshal([]byte(call.body), &body)
	if body["deploy"] != true || body["adopt"] != true || body["description"] != "Back" || call.header.Get("Idempotency-Key") != key {
		t.Errorf("POST Restore and deploy: the API got %s, with the key %q", call.body, call.header.Get("Idempotency-Key"))
	}
	checkPage(t, "GET the deployment", admin.get("/projects/"+shop.id+"/deployments/"+d.id), http.StatusOK,
		"Revision 1 restored, and deploying.", "Its file is revision 4 now, which this deployment applies.", "Deploy of revision 4.")

	// The same post again saves nothing more.
	checkRedirect(t, "POST Restore and deploy again", admin.postValues(page+"/revisions/1/restore", restore),
		"/projects/"+shop.id+"/deployments/"+d.id)
	if len(whoami.revisions) != 4 || len(shop.deployments) != 2 {
		t.Errorf("POST Restore and deploy again: %d revisions, %d deployments", len(whoami.revisions), len(shop.deployments))
	}
	d.status = runSucceeded

	// A holder of resources.update without deployments.create restores,
	// but has no Restore and deploy, whose post is the 403 page.
	api.addUser("editor@lab.test", "Eddie Editor", "")
	api.addRole("resource-editor", "project", []string{"project.read", "resources.read", "resources.update"})
	api.mu.Lock()
	shop.roles["editor@lab.test"] = []string{"resource-editor"}
	api.mu.Unlock()
	e := signedInAs(t, api, "editor@lab.test")
	rec = e.get(page + "/revisions/2")
	checkPage(t, "GET revision 2, as the editor", rec, http.StatusOK, "Restore revision 2")
	if contains(rec, "Restore and deploy") || contains(rec, "Adopt existing objects") {
		t.Error("GET revision 2, as the editor: Restore and deploy, want none")
	}
	n := len(callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/revisions/3/restore"))
	checkPage(t, "POST Restore and deploy, as the editor",
		e.postValues(page+"/revisions/3/restore", url.Values{"deploy": {"true"}, "idempotency_key": {"k-e"}}),
		http.StatusForbidden, deployResourceNotAllowed)
	if got := len(callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/revisions/3/restore")); got != n {
		t.Errorf("POST Restore and deploy, as the editor: %d calls of the API, want none", got-n)
	}
	checkRedirect(t, "POST Restore, as the editor", e.postValues(page+"/revisions/3/restore", url.Values{"idempotency_key": {"k-e2"}}), page)
	if len(whoami.revisions) != 5 || len(shop.deployments) != 2 {
		t.Errorf("POST Restore, as the editor: %d revisions, %d deployments", len(whoami.revisions), len(shop.deployments))
	}
}

func TestDeployResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)

	// A deploy posts the revision that the page showed, and its key, and
	// goes to the deployment's page, which names the resource and links
	// its revision.
	key := between(admin.get(page).Body.String(), `<input type="hidden" name="idempotency_key" value="`, `"`)
	rec := admin.postValues(page+"/deploy", url.Values{"idempotency_key": {key}, "expected_revision": {"1"}})
	if len(shop.deployments) != 1 {
		t.Fatalf("POST deploy: %d deployments, want 1", len(shop.deployments))
	}
	d := shop.deployments[0]
	dpage := "/projects/" + shop.id + "/deployments/" + d.id
	checkRedirect(t, "POST deploy", rec, dpage)
	if got := callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/deployments")[0]; got.header.Get("Idempotency-Key") != key ||
		got.body != `{"expected_revision":1}` {
		t.Errorf("POST deploy: the API got %s, key %q", got.body, got.header.Get("Idempotency-Key"))
	}
	rec = admin.get(dpage)
	checkPage(t, "GET the deployment", rec, http.StatusOK, "Deployment started.", "Deploy of revision 1.")
	checkHTML(t, "GET the deployment", rec, `<title>Deployment of whoami · Shop · mylab</title>`,
		`<a href="`+page+`" class="link font-mono">whoami</a>`, `<a href="`+page+`/revisions/1" class="link">Revision 1</a>`)

	// While it runs, another is refused, linking to it; its page lists
	// it, with the filters.
	rec = admin.postValues(page+"/deploy", url.Values{"expected_revision": {"1"}})
	checkPage(t, "POST deploy while one runs", rec, http.StatusConflict, "Not deployed.",
		"A deployment of the resource is queued or running: wait for it to finish, or cancel it.")
	checkHTML(t, "POST deploy while one runs", rec, `<a href="`+dpage+`" class="link">See the deployment in progress</a>`)
	rec = admin.get(page + "/deployments")
	checkPage(t, "GET the deployments", rec, http.StatusOK, "The resource's deploys and removals from the cluster")
	checkHTML(t, "GET the deployments", rec, `<a href="`+dpage+`" class="link">Deploy of revision 1</a>`,
		`<form method="get" action="`+page+`/deployments"`)
	checkPage(t, "GET the failed deployments", admin.get(page+"/deployments?status=failed"), http.StatusOK,
		"No deployments match the filters.")
	d.status = runSucceeded

	// A revision saved since links to the comparison; no worker says so;
	// a missing variable links to Create variable.
	api.mu.Lock()
	whoami.addRevision(whoamiV2, "", "save", 0)
	api.mu.Unlock()
	rec = admin.postValues(page+"/deploy", url.Values{"expected_revision": {"1"}})
	checkPage(t, "POST a stale deploy", rec, http.StatusConflict, "Another revision was saved since the page loaded")
	checkHTML(t, "POST a stale deploy", rec, `<a href="`+page+`/revisions/1" class="link">Compare the revision that you meant to deploy with the latest</a>`)
	shop.clusterDown = true
	checkPage(t, "POST deploy without a cluster", admin.postValues(page+"/deploy", url.Values{"expected_revision": {"2"}}),
		http.StatusServiceUnavailable, "No worker of the project with Kubernetes credentials is connected")
	shop.clusterDown = false
	api.mu.Lock()
	whoami.addRevision(whoamiV2+"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: g\n  namespace: shop\ndata:\n  g: ${NOPE}\n", "", "save", 0)
	api.mu.Unlock()
	rec = admin.postValues(page+"/deploy", url.Values{"expected_revision": {"3"}})
	checkPage(t, "POST deploy with a missing variable", rec, http.StatusUnprocessableEntity,
		"The file requires variables that neither the project nor the platform has")
	checkHTML(t, "POST deploy with a missing variable", rec, `<a href="/projects/`+shop.id+`/variables/new?name=NOPE" class="link">Create variable`)

	// The page says Redeploy once the latest revision is deployed.
	api.mu.Lock()
	whoami.revisions = whoami.revisions[:2]
	api.mu.Unlock()
	api.addResourceDeployment(shop, whoami, actionDeploy, runSucceeded, "")
	checkPage(t, "GET the resource after its deploy", admin.get(page), http.StatusOK, "Redeploy revision 2")
}

func TestPreviewResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	preview := resourceURL(shop, whoami) + "/preview"
	admin := signedInAs(t, api, adminEmail)

	// A resource that was never deployed creates each object.
	rec := admin.get(preview)
	checkPage(t, "GET the preview", rec, http.StatusOK, "Deployment shop/whoami", "Service shop/whoami", "Created", "Deploy revision 1")
	if got := callsOf(api, http.MethodPost, resourceAPIURL(shop, whoami)+"/preview")[0].body; got != `{"revision":1}` {
		t.Errorf("GET the preview: the API got %s", got)
	}

	// A change shows its fields, before and after; a Secret its keys; a
	// failure why; and what's pruned and kept.
	failure := "the cluster serves no kind Widget"
	whoami.preview = map[string]any{
		"objects": []map[string]any{
			{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "whoami", "action": "changed",
				"changes": []map[string]any{{"path": "spec.replicas", "before": "1", "after": "2"}}, "keys": []string{}, "error": nil,
				"warnings": []string{`would violate PodSecurity "restricted:latest": runAsNonRoot != true`}},
			{"group": "", "kind": "Secret", "namespace": "shop", "name": "db", "action": "changed", "changes": []map[string]any{},
				"keys": []string{"password"}, "error": nil},
			{"group": "", "kind": "Service", "namespace": "shop", "name": "whoami", "action": "unchanged", "changes": []map[string]any{},
				"keys": []string{}, "error": nil},
			{"group": "example.com", "kind": "Widget", "namespace": "shop", "name": "w", "action": "failed", "changes": []map[string]any{},
				"keys": []string{}, "error": failure},
		},
		"pruned": []map[string]any{{"group": "networking.k8s.io", "kind": "Ingress", "namespace": "shop", "name": "whoami"}},
		"kept":   []map[string]any{{"group": "", "kind": "PersistentVolumeClaim", "namespace": "shop", "name": "data"}},
	}
	rec = admin.get(preview)
	checkPage(t, "GET a preview of changes", rec, http.StatusOK, "Changed", "Unchanged", "Fails", "The cluster serves no kind Widget.",
		"Ingress shop/whoami", "PersistentVolumeClaim shop/data", "Pruned", "Kept", "would change: compared by the hashes",
		`Warning: Would violate PodSecurity "restricted:latest": runAsNonRoot != true.`)
	checkHTML(t, "GET a preview of changes", rec, `spec.replicas</th>`, `<span class="sr-only">Before: </span>1</td>`,
		`<span class="sr-only">After: </span>2</td>`, `<span class="font-mono text-code-02">password</span>`)

	// No worker, or one that doesn't answer, says why; the deploy form
	// stays.
	shop.clusterDown = true
	checkPage(t, "GET the preview without a cluster", admin.get(preview), http.StatusServiceUnavailable, "No preview.",
		"No worker of the project with Kubernetes credentials is connected", "Deploy revision 1")
	shop.clusterDown, shop.previewTimeout = false, true
	checkPage(t, "GET the preview that times out", admin.get(preview), http.StatusGatewayTimeout, "No preview.",
		"a preview changes nothing")

	// A reader gets the 403 page, without a call.
	checkPage(t, "GET the preview, as a reader", signedInAs(t, api, kubeReaderEmail).get(preview), http.StatusForbidden,
		deployResourceNotAllowed)
}

// A resource that git manages (GIT-03) is refused by the API, whose
// refusal the forms show as theirs.
func TestManagedResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	whoami.managed = true
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)
	const refusal = "The resource is managed by git: change its file in the repository, or detach the resource first."

	rec := admin.postValues(page, url.Values{"base_revision": {"1"}, "content": {whoamiV2}})
	checkPage(t, "POST a revision of a resource that git manages", rec, http.StatusConflict, "Revision not saved.", refusal)
	rec = admin.postValues(page+"/delete", url.Values{})
	checkPage(t, "POST Delete resource, which git manages", rec, http.StatusConflict, "Resource not deleted.", refusal)
	if len(whoami.revisions) != 1 || len(shop.resources) == 0 {
		t.Errorf("the resource that git manages changed: %+v", whoami)
	}
}

func TestUndeployAndDeleteResource(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)
	api.addResourceDeployment(shop, whoami, actionDeploy, runSucceeded, "")

	// Deleting a resource that may be deployed says to remove it first,
	// linking to the form.
	rec := admin.postValues(page+"/delete", url.Values{})
	checkPage(t, "POST Delete of a deployed resource", rec, http.StatusConflict, "Resource not deleted.", "remove it from the cluster first")
	checkHTML(t, "POST Delete of a deployed resource", rec, `<a href="`+page+`/undeploy" class="link">Remove the resource from the cluster</a>`)

	// The removal's page says what stays, and asks for the name; Also
	// delete volumes says that the data goes.
	rec = admin.get(page + "/undeploy")
	checkPage(t, "GET Remove from the cluster", rec, http.StatusOK, "Type “whoami” to confirm", "Also delete volumes",
		"Its persistent volume claims stay, with their data", "the data in their volumes, which can't be recovered",
		"Forget the resource: its cluster is gone")
	checkPage(t, "POST a removal with another name", admin.postValues(page+"/undeploy", url.Values{"confirm": {"who"}}),
		http.StatusUnprocessableEntity, "That isn't the resource's name.")
	shop.clusterDown = true
	checkPage(t, "POST a removal without a cluster", admin.postValues(page+"/undeploy", url.Values{"confirm": {"whoami"}}),
		http.StatusServiceUnavailable, "forget the resource instead")
	shop.clusterDown = false
	rec = admin.postValues(page+"/undeploy", url.Values{"confirm": {"whoami"}, "delete_volumes": {"true"}, "idempotency_key": {"k-1"}})
	d := shop.deployments[len(shop.deployments)-1]
	checkRedirect(t, "POST a removal", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	if d.action != actionRemove || !d.deleteVolumes {
		t.Errorf("POST a removal: %+v", d)
	}
	checkPage(t, "GET the removal", admin.get("/projects/"+shop.id+"/deployments/"+d.id), http.StatusOK, "Removal started.",
		"its PVCs and their data too", "Removal of whoami")
	d.status = runSucceeded

	// Once it's removed, deleting it goes to the list.
	checkPage(t, "GET Delete resource", admin.get(page+"/delete"), http.StatusOK, "Revision 1 is its latest.", deleteResourceWarning)
	checkRedirect(t, "POST Delete", admin.postValues(page+"/delete", url.Values{}), resourcesURL(shop))
	if len(shop.resources) != 0 {
		t.Error("POST Delete: the resource stays")
	}
	checkPage(t, "GET the resources after a delete", admin.get(resourcesURL(shop)), http.StatusOK, "Resource deleted.")
}

// A Kubernetes project's catalog of built-in playbooks lists k3s-cluster,
// for Kubernetes projects.
func TestKubernetesBuiltins(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _ := withKubeLab(api)
	rec := signedInAs(t, api, adminEmail).get("/projects/" + shop.id + "/playbooks/builtin")
	checkPage(t, "GET the built-ins of a Kubernetes project", rec, http.StatusOK, "k3s cluster", "Kubernetes (k3s)")
}
