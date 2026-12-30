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
	checkPage(t, "GET the Kubernetes project", rec, http.StatusOK, "Kubernetes", "Project type")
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

// A project of a type without a cluster (P44), made with Create project,
// whose failed post keeps the type. Its overview says what comes first, until
// it has a server. Its side navigation has nothing of a cluster's, whose pages are the 404 page; the
// list, its overview and its settings name its type; and nothing calls it a
// Swarm.
func TestProjectWithoutCluster(t *testing.T) {
	for clusterType, label := range map[string]string{typeBareMetal: "Bare metal", typeDatabase: "Database"} {
		api := newFakeAPI().withAdmin()
		b := signedInAs(t, api, adminEmail)
		checked := `name="cluster_type" value="` + clusterType + `" type="radio" class="peer radio" checked`
		rec := b.post("/projects/new", map[string]string{"name": " ", "cluster_type": clusterType})
		checkPage(t, "POST /projects/new without a name", rec, http.StatusUnprocessableEntity, "Name is empty.")
		checkHTML(t, "POST /projects/new without a name", rec, checked)
		rec = b.post("/projects/new", map[string]string{"name": "Runners", "cluster_type": clusterType})
		if len(api.projects) != 1 || api.projects[0].clusterType != clusterType || api.projects[0].clusterSource != "" {
			t.Fatalf("POST /projects/new of a %s project: %+v", clusterType, api.projects)
		}
		proj := api.projects[0]
		base := "/projects/" + proj.id
		checkRedirect(t, "POST /projects/new of a "+clusterType+" project", rec, base)
		steps := []string{`<a href="` + base + `/ssh-keys" class="link">Add an SSH key</a>`,
			`<a href="` + base + `/servers" class="link">Add the server</a>`, `<a href="` + base + `/workers/install" class="link">Install the worker</a>`}
		checkHTML(t, "GET the new "+clusterType+" project", b.get(base), steps...)
		if got := strings.Contains(b.get(base).Body.String(), "Run postgres-server"); got != (clusterType == typeDatabase) {
			t.Errorf("the overview of the %s project says to run postgres-server: %v", clusterType, got)
		}
		key := api.addSSHKey(proj, "deploy", "ssh-ed25519")
		api.addHost("192.0.2.31", "vm-5", "ssh-ed25519")
		srv := api.addServer(proj, "vm-5", "192.0.2.31", key)
		wk := api.addWorker(proj, srv, nil)

		checkPage(t, "GET the projects", b.get("/"), http.StatusOK, label)
		rec = b.get(base)
		checkPage(t, "GET the "+clusterType+" project", rec, http.StatusOK, "Project type", label)
		if strings.Contains(rec.Body.String(), "Set up the project") {
			t.Errorf("the overview of the %s project with a server says how to set it up", clusterType)
		}
		without := []string{"/stacks", "/namespaces", "/resources", "/cluster", "/webhooks"}
		if clusterType == typeBareMetal {
			// Its servers' containers, and their sessions (P45).
			checkHTML(t, "GET the bare-metal project", rec, `href="`+base+`/containers"`, `href="`+base+`/container-sessions"`)
		} else {
			without = append(without, "/containers", "/container-sessions")
		}
		for _, path := range without {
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
			"/servers/" + srv.id: "What runs on it stays as it is.", "/servers/new": "Add server", "/workers": "Docker",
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

// Create project refuses a type that it doesn't offer, rather than creating
// a project of another.
func TestCreateProjectOfUnknownType(t *testing.T) {
	api := newFakeAPI().withAdmin()
	rec := signedInAs(t, api, adminEmail).post("/projects/new", map[string]string{"name": "Lab", "cluster_type": "nomad"})
	checkPage(t, "POST /projects/new of an unknown type", rec, http.StatusUnprocessableEntity, "Project not created.", "Choose a project type.")
	if len(api.projects) != 0 {
		t.Errorf("a project was created: %+v", api.projects)
	}
}

// The role of a server without a cluster (P44): a database project's is
// database, which its forms post without a choice; a bare-metal project
// offers what means something there, and keeps another that the API gave.
func TestServerRolesWithoutCluster(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := signedInAs(t, api, adminEmail)
	owner := map[string][]string{adminEmail: {"owner"}}
	db, bare := api.addProject("Databases", owner), api.addProject("Runners", owner)
	db.clusterType, bare.clusterType = typeDatabase, typeBareMetal
	dbKey, bareKey := api.addSSHKey(db, "deploy", "ssh-ed25519"), api.addSSHKey(bare, "deploy", "ssh-ed25519")
	api.addHost("192.0.2.31", "pg-1", "ssh-ed25519")
	api.addHost("192.0.2.32", "runner-1", "ssh-ed25519")

	rec := b.post("/projects/"+db.id+"/servers/probe", map[string]string{"address": "192.0.2.31", "port": "22", "ssh_user": "root", "ssh_key_id": dbKey.id})
	checkPage(t, "step 2 in a database project", rec, http.StatusOK, "A database project holds database servers alone.")
	checkHTML(t, "step 2 in a database project", rec, `<input type="hidden" name="cluster_role" value="database">`)
	if strings.Contains(rec.Body.String(), `<select id="cluster-role"`) {
		t.Error("step 2 in a database project offers roles")
	}
	// Whatever the post says, the role is database.
	for i, role := range []string{"", clusterRoleManager} {
		b.post("/projects/"+db.id+"/servers", map[string]string{"address": "192.0.2.31", "port": "22", "ssh_user": "root", "ssh_key_id": dbKey.id,
			"name": "pg-1", "cluster_role": role, "host_key_type": "ssh-ed25519", "host_key_fingerprint": fakeFingerprint("pg-1")})
		if len(db.servers) != 1 || db.servers[0].clusterRole != clusterRoleDatabase {
			t.Fatalf("post %d of the server: %+v", i, db.servers)
		}
		db.servers = nil
	}

	rec = b.post("/projects/"+bare.id+"/servers/probe", map[string]string{"address": "192.0.2.32", "port": "22", "ssh_user": "root", "ssh_key_id": bareKey.id})
	checkPage(t, "step 2 in a bare-metal project", rec, http.StatusOK, "A standard server runs containers, or anything else.", "Database: a database server")
	if strings.Contains(rec.Body.String(), `value="manager"`) {
		t.Error("step 2 in a bare-metal project offers manager")
	}
	srv := api.addServer(bare, "runner-1", "192.0.2.32", bareKey)
	checkPage(t, "GET the bare-metal project's servers", b.get("/projects/"+bare.id+"/servers"), http.StatusOK, "Role", "Standard")
	srv.clusterRole = clusterRoleManager
	checkHTML(t, "GET a bare-metal project's manager", b.get("/projects/"+bare.id+"/servers/"+srv.id), `<option value="manager" selected>`)
}
