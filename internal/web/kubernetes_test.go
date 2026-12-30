package web

import (
	"net/http"
	"strings"
	"testing"
)

// A Kubernetes project (K8S-01): Create project sends its cluster type; its
// side navigation has no Stacks; its stack, service and task pages are the
// 404 page; its Cluster page is a Kubernetes cluster's (UI-38);
// and its servers' cluster roles are a control plane and agents. A Swarm
// project's are as before.
func TestKubernetesProject(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := signedInAs(t, api, adminEmail)

	rec := b.post("/projects/new", map[string]string{"name": "Shop", "cluster_type": "kubernetes"})
	if len(api.projects) != 1 {
		t.Fatalf("POST /projects/new: %d projects, want 1", len(api.projects))
	}
	shop := api.projects[0]
	checkRedirect(t, "POST /projects/new of a Kubernetes project", rec, "/projects/"+shop.id)
	if got := lastBody(t, api, "/projects"); got["cluster_type"] != "kubernetes" {
		t.Errorf("POST /projects/new: the API got %v, want the cluster type kubernetes", got)
	}
	base := "/projects/" + shop.id
	rec = b.get(base)
	checkPage(t, "GET the Kubernetes project", rec, http.StatusOK, "Kubernetes", "Cluster")
	if strings.Contains(rec.Body.String(), "k3s") {
		t.Error("GET the Kubernetes project: its overview names k3s, which only k3s-cluster is about")
	}
	if strings.Contains(rec.Body.String(), `href="`+base+`/stacks"`) {
		t.Error("GET the Kubernetes project: its side navigation has Stacks")
	}
	for _, path := range []string{"/stacks", "/stacks/new", "/stacks/stk-1", "/services/svc-1", "/services/svc-1/logs",
		"/tasks/task-1/terminal", "/cluster/stacks"} {
		checkPage(t, "GET "+path+" of the Kubernetes project", b.get(base+path), http.StatusNotFound, "Page not found")
	}
	// Its Cluster page is a Kubernetes cluster's (UI-38), which says that
	// the cluster is unavailable while the project has none.
	checkPage(t, "GET the Kubernetes project's Cluster", b.get(base+"/cluster"), http.StatusOK, "The cluster is unavailable.")

	key := api.addSSHKey(shop, "deploy", "ssh-ed25519")
	api.addHost("192.0.2.31", "vm-5", "ssh-ed25519")
	srv := api.addServer(shop, "vm-5", "192.0.2.31", key)
	srv.clusterRole = clusterRoleManager
	checkPage(t, "GET the Kubernetes project's servers", b.get(base+"/servers"), http.StatusOK, "Control plane")
	checkPage(t, "GET a Kubernetes project's server", b.get(base+"/servers/"+srv.id), http.StatusOK, "Control plane", "Agent")

	// A Swarm project has Stacks, and its pages.
	rec = b.post("/projects/new", map[string]string{"name": "Lab"})
	lab := api.projects[1]
	checkRedirect(t, "POST /projects/new of a Swarm project", rec, "/projects/"+lab.id)
	if !strings.Contains(b.get("/projects/"+lab.id).Body.String(), `href="/projects/`+lab.id+`/stacks"`) {
		t.Error("GET the Swarm project: its side navigation has no Stacks")
	}
	checkPage(t, "GET the Swarm project's stacks", b.get("/projects/"+lab.id+"/stacks"), http.StatusOK, "Stacks")
}

// A Kubernetes project's workers (K8S-03): their list's column and their
// pages say what each reaches of the cluster, not of a swarm; a control-plane
// node's worker shows the version and its node, with a warning for a version
// that it doesn't support, and an agent's says that it has no credentials.
func TestKubernetesWorkers(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := signedInAs(t, api, adminEmail)
	b.post("/projects/new", map[string]string{"name": "Shop", "cluster_type": "kubernetes"})
	shop := api.projects[0]
	key := api.addSSHKey(shop, "deploy", "ssh-ed25519")
	api.addHost("192.0.2.31", "vm-5", "ssh-ed25519")
	api.addHost("192.0.2.32", "vm-6", "ssh-ed25519")
	cp := api.addWorker(shop, api.addServer(shop, "vm-5", "192.0.2.31", key), nil)
	cp.noDocker = true
	cp.kubernetes = map[string]any{"state": "ready", "node_name": "vm-5", "control_plane": true,
		"server_version": "v1.37.3+k3s1", "version_supported": true}
	agent := api.addWorker(shop, api.addServer(shop, "vm-6", "192.0.2.32", key), nil)
	agent.noDocker = true
	agent.kubernetes = map[string]any{"state": "absent", "node_name": "", "control_plane": false, "server_version": "",
		"version_supported": false}

	rec := b.get(workersURL(shop))
	checkPage(t, "GET a Kubernetes project's workers", rec, http.StatusOK, "Ready", "No credentials")
	if body := rec.Body.String(); !strings.Contains(body, `<th scope="col">Kubernetes</th>`) ||
		strings.Contains(body, "No container runtime") {
		t.Error("GET a Kubernetes project's workers: no Kubernetes column, or a row says No container runtime")
	}
	rec = b.get(workerURL(shop, cp))
	checkPage(t, "GET a control-plane node's worker", rec, http.StatusOK, "Kubernetes", "v1.37.3+k3s1",
		"Node vm-5, control plane")
	for _, s := range []string{"swarm-cluster", "Unsupported Kubernetes version"} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a control-plane node's worker: it says %q", s)
		}
	}
	checkPage(t, "GET an agent's worker", b.get(workerURL(shop, agent)), http.StatusOK, "No credentials",
		"once k3s-cluster gives them their credentials")

	cp.kubernetes["server_version"], cp.kubernetes["version_supported"] = "v1.34.2", false
	checkPage(t, "GET a worker of an unsupported version", b.get(workerURL(shop, cp)), http.StatusOK,
		"Unsupported Kubernetes version", "The cluster's Kubernetes v1.34.2 is outside the versions that the worker supports.")
}

// A project of a type without a cluster (P44), made through the API: Create
// project doesn't offer the type yet, but the project's pages work. Its side
// navigation has nothing of a cluster's, whose pages are the 404 page; the
// list, its overview and its settings name its type; and nothing calls it a
// Swarm.
func TestProjectWithoutCluster(t *testing.T) {
	for clusterType, label := range map[string]string{typeBareMetal: "Bare metal", typeDatabase: "Database"} {
		api := newFakeAPI().withAdmin()
		b := signedInAs(t, api, adminEmail)
		if strings.Contains(b.get("/projects/new").Body.String(), `value="`+clusterType+`"`) {
			t.Errorf("Create project offers %s", clusterType)
		}
		proj := api.addProject("Runners", map[string][]string{adminEmail: {"owner"}})
		proj.clusterType = clusterType
		base := "/projects/" + proj.id
		key := api.addSSHKey(proj, "deploy", "ssh-ed25519")
		api.addHost("192.0.2.31", "vm-5", "ssh-ed25519")
		srv := api.addServer(proj, "vm-5", "192.0.2.31", key)
		wk := api.addWorker(proj, srv, nil)

		checkPage(t, "GET the projects", b.get("/"), http.StatusOK, label)
		rec := b.get(base)
		checkPage(t, "GET the "+clusterType+" project", rec, http.StatusOK, "Project type", label)
		for _, path := range []string{"/stacks", "/namespaces", "/resources", "/cluster", "/container-sessions", "/webhooks"} {
			if strings.Contains(rec.Body.String(), `href="`+base+path+`"`) {
				t.Errorf("the side navigation of the %s project has %s", clusterType, path)
			}
			checkPage(t, "GET "+path+" of the "+clusterType+" project", b.get(base+path), http.StatusNotFound, "Page not found")
		}
		for _, path := range []string{"/services/svc-1", "/tasks/task-1/terminal", "/monitoring"} {
			checkPage(t, "GET "+path+" of the "+clusterType+" project", b.get(base+path), http.StatusNotFound, "Page not found")
		}
		for path, want := range map[string]string{
			"/settings": "The project type can't change once the project exists.", "/servers": "vm-5",
			"/servers/" + srv.id: "The project has no cluster", "/servers/new": "Add server", "/workers": "Docker",
			"/workers/" + wk.id: "Docker", "/playbooks": "Playbooks", "/runs": "Runs", "/variables": "Variables",
			"/registries": "Registries", "/jobs": "Jobs", "/alerts": "Alerts", "/notes": "Notes",
		} {
			rec := b.get(base + path)
			checkPage(t, "GET "+path+" of the "+clusterType+" project", rec, http.StatusOK, want)
			if strings.Contains(rec.Body.String(), "Docker Swarm") {
				t.Errorf("GET %s of the %s project names a Docker Swarm", path, clusterType)
			}
		}
	}
}
