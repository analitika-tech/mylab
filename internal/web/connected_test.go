package web

import (
	"maps"
	"net/http"
	"strings"
	"testing"
)

// Create project connects an existing Kubernetes cluster: a Kubernetes
// project whose cluster source is connected (K8S-11).
func TestCreateConnectedProject(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := signedInAs(t, api, adminEmail)
	checkPage(t, "GET /projects/new", b.get("/projects/new"), http.StatusOK,
		"Connect an existing Kubernetes cluster", "its admin runs labctl cluster connect")
	rec := b.post("/projects/new", map[string]string{"name": "Ext", "cluster_type": "kubernetes-connected"})
	if len(api.projects) != 1 {
		t.Fatalf("POST /projects/new: %d projects, want 1", len(api.projects))
	}
	ext := api.projects[0]
	checkRedirect(t, "POST /projects/new", rec, "/projects/"+ext.id)
	want := map[string]string{"name": "Ext", "description": "", "cluster_type": "kubernetes", "cluster_source": "connected"}
	if got := lastBody(t, api, "/projects"); !maps.Equal(got, want) {
		t.Errorf("POST /projects/new: the API got %v, want %v", got, want)
	}
	checkPage(t, "GET the connected project", b.get("/projects/"+ext.id), http.StatusOK, "Kubernetes, connected")
}

// A connected project's overview shows the command that connects its
// cluster, with its copy button, until a worker inside it connects, and
// then the workers and the cluster's version; its servers' page says that
// it needs none, and its workers' page that they're inside the cluster.
func TestConnectedOverview(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	ext := api.addProject("Ext", map[string][]string{memberEmail: {"viewer"}})
	ext.clusterType, ext.clusterSource = "kubernetes", "connected"
	b := signedInAs(t, api, adminEmail)

	command := "labctl cluster connect --project " + ext.id + " --kubeconfig &lt;file&gt;"
	rec := b.get("/projects/" + ext.id)
	checkPage(t, "the overview before connecting", rec, http.StatusOK, "The cluster", "Until then, nothing can be deployed.")
	checkHTML(t, "the overview before connecting", rec, command, `<copy-button for="connect-command"`)
	// A viewer sees neither the workers nor the command.
	viewer := signedInAs(t, api, memberEmail)
	rec = viewer.get("/projects/" + ext.id)
	checkPage(t, "a viewer's overview", rec, http.StatusOK, "Seeing workers requires the permission workers.read.")
	if strings.Contains(rec.Body.String(), "labctl cluster connect") {
		t.Error("a viewer's overview shows the command")
	}

	// A pod still starting connects nothing; once one is connected, the
	// workers and the version show.
	api.addClusterWorker(ext, "mylab-worker-1", false)
	checkPage(t, "the overview while a pod starts", b.get("/projects/"+ext.id), http.StatusOK, "Until then")
	w := api.addClusterWorker(ext, "mylab-worker-0", true)
	rec = b.get("/projects/" + ext.id)
	checkPage(t, "the overview once connected", rec, http.StatusOK, "Kubernetes v1.36.2, connected", "mylab-worker-0",
		"mylab-worker-1")
	checkHTML(t, "the overview once connected", rec, `href="/projects/`+ext.id+`/workers/`+w.id+`"`)
	if strings.Contains(rec.Body.String(), "labctl cluster connect") {
		t.Error("the overview of a connected cluster still shows the command")
	}

	checkPage(t, "the servers of a connected project", b.get("/projects/"+ext.id+"/servers"), http.StatusOK,
		"A connected cluster needs no server")
	empty := api.addProject("Empty", nil)
	empty.clusterType, empty.clusterSource = "kubernetes", "connected"
	checkPage(t, "the workers of a connected project without any", b.get("/projects/"+empty.id+"/workers"), http.StatusOK,
		"its cluster's admin runs labctl cluster connect")
	rec = b.get("/projects/" + ext.id + "/workers")
	checkPage(t, "the workers of a connected project", rec, http.StatusOK, "Inside the cluster")
	if strings.Contains(rec.Body.String(), "Server deleted") {
		t.Error("an in-cluster worker shows as one whose server was deleted")
	}
	rec = b.get("/projects/" + ext.id + "/workers/" + w.id)
	checkPage(t, "an in-cluster worker's page", rec, http.StatusOK, "None: it runs inside the project")
}

// What renews the workers' credentials depends on where the cluster comes
// from: k3s-cluster in a formed one, and labctl cluster connect in a
// connected one, where k3s-cluster never runs.
func TestClusterForbiddenBySource(t *testing.T) {
	forbidden := &apiError{status: http.StatusServiceUnavailable, code: "cluster_forbidden", detail: "the credentials don't allow it"}
	for source, want := range map[string]string{"formed": "run k3s-cluster again", sourceConnected: "runs labctl cluster connect again"} {
		v := &viewer{project: &apiProject{ClusterType: clusterKubernetes, ClusterSource: source}}
		a, status := (&server{}).clusterFailed(v, forbidden, "Namespace not created.")
		if status != http.StatusServiceUnavailable || !strings.Contains(a.message, want) {
			t.Errorf("clusterFailed in a %s cluster = %d %q, want a 503 with %q", source, status, a.message, want)
		}
	}
}
