package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// monitorEmail holds monitor, a custom role that sees the cluster, and
// reads nothing else of the project: no servers, workers or stacks.
const (
	monitorEmail = "mona@lab.test"
	monitor      = "monitor"
)

func clusterURL(p *fakeProject) string  { return "/projects/" + p.id + "/cluster" }
func servicesURL(p *fakeProject) string { return "/projects/" + p.id + "/services" }

// withMonitoringLab is withStacksLab, with the monitor, and a cluster:
// withCluster's, whose manager's worker is vm-1's.
func withMonitoringLab(api *fakeAPI) (*fakeProject, *fakeCluster) {
	lab, _ := withStacksLab(api)
	api.addUser(monitorEmail, "Mona Monitor", "")
	api.addRole(monitor, "project", []string{"project.read", "monitoring.read"})
	lab.roles[monitorEmail] = []string{monitor}
	wk := api.addWorker(lab, lab.servers[0], nil)
	return lab, api.withCluster(lab, lab.servers[0], lab.servers[1], wk)
}

// fakeInterfaces are a lab VM's interfaces, as WRK-07's vitals list them.
func fakeInterfaces() []map[string]any {
	return []map[string]any{
		{"name": "eth0", "mac": "02:42:0a:d5:00:0b", "kind": "host", "up": true, "addresses": []string{"10.213.0.11/24", "fe80::42:aff:fed5:b/64"},
			"rx_bytes_per_sec": 1024, "tx_bytes_per_sec": 512},
		{"name": "docker0", "mac": "02:42:ac:11:00:01", "kind": "docker", "up": false, "addresses": []string{"172.17.0.1/16"},
			"rx_bytes_per_sec": 0, "tx_bytes_per_sec": 0},
		{"name": "lo", "mac": "", "kind": "loopback", "up": true, "addresses": []string{"127.0.0.1/8", "::1/128"},
			"rx_bytes_per_sec": 0, "tx_bytes_per_sec": 0},
		{"name": "tunl0", "mac": "", "kind": "host", "up": false, "addresses": []string{}, "rx_bytes_per_sec": 0, "tx_bytes_per_sec": 0},
	}
}

func TestClusterPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withMonitoringLab(api)
	admin := signedInAs(t, api, adminEmail)
	srv1 := lab.servers[0]
	wk := lab.workers[0]
	hello := lab.stacks[0]
	svc := cluster.services[0]

	// The live region, which the overview stream refreshes, rendered first
	// from the cluster's views: the resources wait for the first snapshot;
	// each stack, closed, with its services, each linking to its drawer and,
	// at the end of its row, to its logs (UI-56), and its definition; each
	// node's card, with its role, its Swarm address, and links to its server
	// and worker. Cluster is current in Monitoring, whose live overview is
	// gone.
	rec := admin.get(clusterURL(lab))
	checkPage(t, "GET the cluster", rec, http.StatusOK, "Resources", "Waiting for the first snapshot, which comes within 5 seconds.",
		"2 of 3 running", "Degraded", "Updating", "None in the project", "Scaled to zero", "Observed", "by vm-1's worker.")
	checkHTML(t, "GET the cluster", rec, `<title>Cluster · Lab · myLab</title>`,
		`<a href="`+clusterURL(lab)+`" class="sidenav-link" aria-current="page">`,
		`<div hx-ext="sse" sse-connect="/projects/`+lab.id+`/monitoring/events" sse-close="ended">`,
		`<div id="cluster" sse-swap="snapshot" class="space-y-12">`,
		`<keep-open name="stacks" store="mylab.cluster.`+lab.id+`" class="block space-y-2">`,
		`<details id="stack-hello" data-key="stack-hello" class="filters panel group">`,
		`<details id="stack-legacy" data-key="stack-legacy" class="filters panel group">`,
		`<a href="`+servicesURL(lab)+`/`+svc.id+`" class="link">hello_web</a>`,
		`<th scope="col">Update</th><th scope="col"><span class="sr-only">Actions</span></th>`,
		`<td class="py-0 text-right whitespace-nowrap"><a href="`+servicesURL(lab)+`/`+svc.id+`/logs" class="btn btn-sm btn-ghost">`+
			`Logs<span class="sr-only"> of hello_web</span></a></td>`,
		`<a href="`+stackURL(lab, hello)+`" class="link font-mono">hello</a>`,
		`<article id="node-node-vm-1" aria-labelledby="node-node-vm-1-name" class="panel min-w-0 space-y-4 p-4">`,
		`<h3 id="node-node-vm-1-name" class="font-mono text-heading-compact-01 wrap-anywhere">vm-1</h3><span class="tag">Leader</span>`,
		`<h3 id="node-node-vm-2-name" class="font-mono text-heading-compact-01 wrap-anywhere">vm-2</h3><span class="tag">Worker</span>`,
		`<span id="node-node-vm-1-swarm-address" class="font-mono text-code-02 break-all">10.0.0.1</span>`,
		`<copy-button for="node-node-vm-1-swarm-address"`,
		`<a href="/projects/`+lab.id+`/servers/`+srv1.id+`" class="link">vm-1</a>`,
		`<a href="/projects/`+lab.id+`/workers/`+wk.id+`" class="link">Connected</a>`,
		`<dd class="font-mono text-code-02">29.10.1</dd>`)
	body := rec.Body.String()
	for _, script := range []string{"keep-open.js", "copy-button.js"} {
		if n := strings.Count(body, staticPath(script)); n != 1 {
			t.Errorf("GET the cluster: %s %d times, want once", script, n)
		}
	}
	if strings.Contains(body, "Live overview") || strings.Contains(body, "/monitoring\"") {
		t.Error("GET the cluster: a link to the live overview, want none")
	}
	if n := strings.Count(body, "Waiting for the first snapshot"); n != 2 {
		t.Errorf("GET the cluster: %d waiting notes, want the resources' and vm-1's", n)
	}
	if !strings.Contains(body, "The node&#39;s server has no worker.") ||
		!strings.Contains(body, "The node is none of the project&#39;s servers, so it has no worker.") {
		t.Error("GET the cluster: vm-2 and vm-3 don't say why they have no vitals")
	}

	// The monitor, without workers.read, servers.read, stacks.read or
	// logs.read: no resources, no vitals, the names without links, and no
	// Logs column.
	rec = signedInAs(t, api, monitorEmail).get(clusterURL(lab))
	checkPage(t, "GET the cluster, as the monitor", rec, http.StatusOK, "hello_web")
	if body := rec.Body.String(); strings.Contains(body, "Resources") || strings.Contains(body, "No vitals") ||
		strings.Contains(body, "/servers/") || strings.Contains(body, "/workers/") || strings.Contains(body, stackURL(lab, hello)) ||
		!strings.Contains(body, `<span class="font-mono">hello</span>`) || strings.Contains(body, "/logs") ||
		strings.Contains(body, ">Actions<") {
		t.Errorf("GET the cluster, as the monitor: %.300s", body)
	}

	// A cluster that can't answer says why in place of the stacks, and
	// shows no node; the page is still the live region.
	for _, tc := range []struct {
		fail  string
		texts []string
	}{
		{clusterNoManager, []string{"The cluster is unavailable.", "No worker of a manager of the project", "Nothing is shown from before"}},
		{clusterDocker, []string{"The cluster is unavailable.", "The swarm does not have a leader."}},
		{clusterTimeout, []string{"answer in time.", "within the query"}},
	} {
		cluster.fail = tc.fail
		rec := admin.get(clusterURL(lab))
		checkPage(t, "GET the cluster, "+tc.fail, rec, http.StatusOK, append(tc.texts,
			"The nodes' Swarm details are unavailable while the cluster can't answer.")...)
		if strings.Contains(rec.Body.String(), "<table") || strings.Contains(rec.Body.String(), "<article") {
			t.Errorf("GET the cluster, %s: a view, want none", tc.fail)
		}
	}
	cluster.fail = ""

	// A member without monitoring.read gets the 403 page, without a call.
	calls := len(api.callsTo("/projects/" + lab.id + "/cluster/stacks"))
	checkPage(t, "GET the cluster, as a member", signedInAs(t, api, memberEmail).get(clusterURL(lab)), http.StatusForbidden, clusterNotAllowed)
	if len(api.callsTo("/projects/"+lab.id+"/cluster/stacks")) != calls {
		t.Error("GET the cluster, as a member: a call of the API, want none")
	}

	// The stack's page links to its services on the Cluster page.
	checkHTML(t, "GET hello", admin.get(stackURL(lab, hello)),
		`<a href="`+clusterURL(lab)+`#stack-hello" class="btn btn-secondary">Services in the cluster</a>`)
}

// The live overview's page, and the cluster's stacks' and services', go
// to the Cluster page.
func TestClusterRedirects(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, _ := withMonitoringLab(api)
	admin := signedInAs(t, api, adminEmail)
	for _, path := range []string{"/monitoring", "/cluster/stacks", "/services", "/services?stack=hello"} {
		checkRedirect(t, "GET "+path, admin.get("/projects/"+lab.id+path), clusterURL(lab))
	}
}

// clusterSnapshot returns the fragment of the first snapshot that the
// Cluster page's stream sends the user with email.
func clusterSnapshot(t *testing.T, api *fakeAPI, lab *fakeProject, email string) string {
	t.Helper()
	b := newBrowser(t, Config{VitalsInterval: 5 * time.Second}, api, nil)
	b.cookies[sessionCookie] = api.signIn(email)
	events := streamEvents(b.getStream("/projects/"+lab.id+"/monitoring/events", nil))
	if len(events) != 1 || !strings.HasPrefix(events[0], "id: 1\nevent: snapshot\n") {
		t.Fatalf("GET the cluster's stream, as %s: %q, want a snapshot", email, events)
	}
	return strings.ReplaceAll(events[0], "\ndata: ", "")
}

func TestClusterStream(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withMonitoringLab(api)
	vm1 := lab.workers[0]
	v1 := fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
	v1["interfaces"], v1["interfaces_omitted"] = fakeInterfaces(), 0
	// vm-1's worker reports its root, which holds Docker's data root, and
	// a data disk under /srv, 85 % full (#216).
	v1["filesystems"] = fakeDisks(gib(16), gib(340), true)
	api.setVitals(vm1, v1)
	// A connected worker of vm-2's server, which no node names, older than
	// #204: its root's and its data root's filesystems, without types; and
	// a disconnected one of the third server.
	other := api.addWorker(lab, lab.servers[1], fakeVitals(fakeCreated, 2*time.Second, 12.6, gib(32)))
	gone := api.addWorker(lab, lab.servers[0], nil)
	gone.connected = false

	// A snapshot: the page's body, with the resources, over the two
	// connected workers that reported, of the three, whose storage counts
	// every filesystem of vm-1's, and the older worker's data root alone,
	// which may share its root's disk, and says so on its bar; the stacks;
	// and the nodes, vm-1's with its bars, one for each filesystem, by its
	// path, with its device and type, the data root marked, and its
	// interfaces, host ones first, the others under N more, and a card of
	// the worker that isn't a node.
	snap := clusterSnapshot(t, api, lab, adminEmail)
	for _, want := range []string{
		"Resources", "25 % of 8 cores", "6.2 GiB of 16 GiB (39 %)",
		`<span id="resources-storage-label">Storage of 3 filesystems</span>`, "388 GiB of 528 GiB (140 GiB free)",
		"Over the connected workers that have reported their vitals: 2 of 3 workers. Storage counts each node&#39;s " +
			"filesystems once per device: its root, Docker&#39;s data root, and its disks under /mnt, /media and /srv.",
		`<details id="stack-hello" data-key="stack-hello" class="filters panel group">`,
		`<article id="node-node-vm-1"`, "37 % of 4 cores", "3.1 GiB of 8 GiB (39 %)",
		`<span id="node-node-vm-1-fs-0-label" class="font-mono text-code-02 wrap-anywhere">/</span>`,
		"16 GiB of 64 GiB (48 GiB free)", "/dev/sda1 · ext4 · Docker&#39;s data root",
		`<span id="node-node-vm-1-fs-1-label" class="font-mono text-code-02 wrap-anywhere">/srv/e2e-data</span>`,
		"340 GiB of 400 GiB (60 GiB free)", "/dev/loop0 · ext4", `aria-labelledby="node-node-vm-1-fs-1-label" aria-valuenow="85"`,
		`<span id="node-worker-` + other.id + `-fs-1-label" class="font-mono text-code-02 wrap-anywhere">/var/lib/docker</span>`,
		`<span class="font-mono">eth0</span>`, "02:42:0a:d5:00:0b",
		`<span id="node-node-vm-1-if-0-0" class="font-mono text-code-02 break-all">10.213.0.11/24</span>`,
		`<copy-button for="node-node-vm-1-if-0-0"`,
		"3 more: Docker&#39;s bridges, loopback and interfaces that are down without addresses",
		`<span class="font-mono">docker0</span>`, `<article id="node-worker-` + other.id + `"`, "Not in the cluster",
		"The node&#39;s server has no worker.",
	} {
		if !strings.Contains(snap, want) {
			t.Errorf("the snapshot doesn't contain %s", want)
		}
	}
	if strings.Contains(snap, "keep-open.js") || strings.Contains(snap, "copy-button.js") || strings.Contains(snap, "Waiting for the first snapshot") ||
		strings.Contains(snap, "node-worker-"+gone.id) {
		t.Error("the snapshot has a script, waits for a snapshot, or a card of the disconnected worker: want none")
	}
	if strings.Contains(snap, ">Storage</span>") {
		t.Error("the snapshot has a bar labelled Storage alone, want each filesystem's path, and the total's count")
	}

	// An unavailable cluster shows as such, while the connected workers'
	// cards keep their vitals.
	cluster.fail = clusterNoManager
	snap = clusterSnapshot(t, api, lab, adminEmail)
	if !strings.Contains(snap, "The cluster is unavailable.") || !strings.Contains(snap, "The nodes&#39; Swarm details are unavailable") ||
		strings.Contains(snap, "hello_web") || strings.Contains(snap, "Not in the cluster") || !strings.Contains(snap, "37 % of 4 cores") ||
		!strings.Contains(snap, `<article id="node-worker-`+vm1.id+`"`) {
		t.Errorf("the unavailable snapshot: %.600s", snap)
	}
	cluster.fail = ""

	// The monitor, without workers.read, gets the stacks and the nodes,
	// without the resources or any vitals.
	snap = clusterSnapshot(t, api, lab, monitorEmail)
	if !strings.Contains(snap, "hello_web") || strings.Contains(snap, "Resources") || strings.Contains(snap, "of 4 cores") ||
		!strings.Contains(snap, `<article id="node-node-vm-1"`) {
		t.Errorf("the monitor's snapshot: %.600s", snap)
	}

	// A member without monitoring.read gets the stream's end, at once.
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	if events := streamEvents(b.getStream("/projects/"+lab.id+"/monitoring/events", nil)); len(events) != 1 ||
		events[0] != "event: ended\ndata: not_allowed" {
		t.Errorf("GET the cluster's stream, as a member: %q, want ended", events)
	}
}

func TestServiceDrawer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, cluster := withMonitoringLab(api)
	admin := signedInAs(t, api, adminEmail)
	svc := cluster.services[0]
	drawer := servicesURL(lab) + "/" + svc.id

	// The list, with the drawer first, which polls its region: the
	// service's health, replicas, update, spec, and its current tasks.
	rec := admin.get(drawer)
	checkPage(t, "GET the drawer", rec, http.StatusOK, "2 of 3 running", "Updating", "update in progress", "8000:80/tcp, ingress",
		"hello_greeting_07305a320062 → /greeting.txt", "node.role == worker", "Refreshes every 2 seconds.")
	checkHTML(t, "GET the drawer", rec, `<title>hello_web · Lab · myLab</title>`,
		`<script src="`+staticPath("vendor/htmx.min.js")+`" defer></script>`,
		`<aside id="service-drawer" aria-labelledby="service-title"`,
		`<h2 id="service-title" class="font-mono text-heading-03 wrap-anywhere">hello_web</h2>`,
		`<a href="`+clusterURL(lab)+`" class="btn btn-ghost shrink-0">`,
		`<div id="service-panel" hx-get="`+drawer+`/panel" hx-trigger="every 2000ms" hx-swap="outerHTML"`,
		`<span class="tag h-auto min-h-6 max-w-full whitespace-normal wrap-anywhere">GREETING</span>`,
		`<dd class="font-mono text-code-02 whitespace-pre-wrap wrap-anywhere">sh -c &#39;cat /run/secrets/db_password; echo &#39;\&#39;&#39;hi there&#39;\&#39;&#39;; while true; do date; sleep 1; done&#39;</dd>`,
		`<dd class="font-mono text-code-02 wrap-anywhere">node.labels.zone == a-very-long-zone-name-that-has-no-spaces-in-it-at-all</dd>`,
		`<a href="`+drawer+`?history=true" class="px-2 sm:px-4">With finished</a>`,
		`<a href="`+clusterURL(lab)+`#stack-hello" class="link">hello</a>`,
		// Each task's short ID, as its log lines show it, and its
		// container's in the title (#257).
		`hello_web.1 <span class="block helper" title="Task task1, container c0ffeetask10">task1</span>`)
	body := rec.Body.String()
	if strings.Contains(body, `">c0ffeetask10</span>`) {
		t.Error("GET the drawer: a task shows its container's ID, want the task's")
	}
	if strings.Index(body, `id="service-drawer"`) > strings.Index(body, `id="cluster"`) {
		t.Error("GET the drawer: the Cluster page comes first, want the drawer")
	}
	if n := strings.Count(body, `">hello_web.`); n != 3 {
		t.Errorf("GET the drawer: %d tasks, want 3", n)
	}

	// The region alone, with the finished tasks too, as the API gives
	// them with history.
	rec = admin.get(drawer + "/panel?history=true")
	if body := rec.Body.String(); !strings.HasPrefix(body, `<div id="service-panel" hx-get="`+drawer+`/panel?history=true"`) ||
		strings.Contains(body, "<html") || !strings.Contains(body, "exit &lt;1&gt;") || strings.Count(body, `">hello_web.`) != 4 {
		t.Errorf("GET the drawer's region with history: %.200s", body)
	}
	if calls := api.callsTo("/projects/" + lab.id + "/services/" + svc.id + "/tasks"); calls[len(calls)-1].query != "history=true" {
		t.Errorf("GET the drawer's region with history: the API got %q", calls[len(calls)-1].query)
	}

	// A paused update, as a failed one leaves it: Degraded, though its
	// tasks run, with Docker's message (#245).
	const paused = "update paused due to failure or early termination of task y2m1p8"
	svc.health, svc.running, svc.desired = "degraded", 3, 3
	svc.update = map[string]any{"state": "paused", "message": paused, "started_at": fakeCreated, "completed_at": nil}
	checkPage(t, "GET the drawer's region, its update paused", admin.get(drawer+"/panel"), http.StatusOK, "Degraded",
		"3 of 3 running", "Paused", paused)

	// A cluster that can't answer replaces the region with why, which
	// still polls, so that it shows the service again once it can.
	cluster.fail = clusterDocker
	rec = admin.get(drawer + "/panel")
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.HasPrefix(body, `<div id="service-panel" hx-get=`) ||
		!strings.Contains(body, "The swarm does not have a leader.") || strings.Contains(body, "running") {
		t.Errorf("GET the drawer's region, unavailable: %d, %.300s", rec.Code, body)
	}
	cluster.fail = ""

	// Once the service is gone, htmx's poll goes to the Cluster page, which
	// says so; a GET of the drawer does too.
	cluster.services = cluster.services[1:]
	rec = admin.getHTMX(drawer + "/panel")
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != clusterURL(lab) || rec.Body.Len() != 0 {
		t.Errorf("GET the gone service's region: %d, HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	checkPage(t, "GET the Cluster page after it", admin.get(clusterURL(lab)), http.StatusOK, "The service is gone.",
		"The cluster no longer has it")
	checkRedirect(t, "GET the gone service's drawer", admin.get(drawer), clusterURL(lab))

	// The member may not see it, without a call.
	calls := len(api.callsTo("/projects/" + lab.id + "/services/" + svc.id))
	checkPage(t, "GET the drawer's region, as a member", signedInAs(t, api, memberEmail).get(drawer+"/panel"), http.StatusForbidden, clusterNotAllowed)
	if len(api.callsTo("/projects/"+lab.id+"/services/"+svc.id)) != calls {
		t.Error("GET the drawer's region, as a member: a call of the API, want none")
	}
}

func TestShellJoin(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"sleep", "3600"}, "sleep 3600"},
		{[]string{"sh", "-c", "date; sleep 1"}, "sh -c 'date; sleep 1'"},
		{[]string{"echo", "it's"}, `echo 'it'\''s'`},
		{[]string{"--port=8080", "/srv/app", ""}, "--port=8080 /srv/app ''"},
	} {
		if got := shellJoin(tc.args); got != tc.want {
			t.Errorf("shellJoin(%q) = %s, want %s", tc.args, got, tc.want)
		}
	}
}

// The drawer shows the image's digest (MON-04), short with the full one in
// its title and a copy button, the previous image when it differs, and
// each task's digest, tagged Old image when it isn't the service's.
func TestServiceDrawerDigests(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, cluster := withMonitoringLab(api)
	admin := signedInAs(t, api, adminEmail)
	svc := cluster.services[0]
	const (
		newDigest = "sha256:022845134ecc37d7e6a8f320a883509de619da85dbf2d8952c4b2230b47569aa"
		oldDigest = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
	)
	svc.imageDigest, svc.previousImage, svc.previousDigest = newDigest, svc.image, oldDigest
	svc.tasks[0]["image_digest"], svc.tasks[1]["image_digest"] = newDigest, oldDigest
	drawer := servicesURL(lab) + "/" + svc.id

	rec := admin.get(drawer)
	checkPage(t, "GET the drawer", rec, http.StatusOK, "Previous image", "What a rollback returns to.")
	checkHTML(t, "GET the drawer", rec,
		`<span class="font-mono text-code-02" title="`+newDigest+`">sha256:022845134ecc</span>`,
		`<span id="service-image-digest" hidden>`+newDigest+`</span>`, `<copy-button for="service-image-digest"`,
		`<span class="font-mono text-code-02" title="`+oldDigest+`">sha256:fb8458a97e96</span>`,
		`<span id="service-previous-digest" hidden>`+oldDigest+`</span>`, `<copy-button for="service-previous-digest"`,
		`<th scope="col">Image</th>`)
	// task1 runs the new digest; task2 the old one; task3, unpinned, isn't
	// the service's either.
	rows := tableRows(rec)
	var old []string
	for _, r := range rows {
		if strings.Contains(r, `<span class="tag">Old image</span>`) {
			old = append(old, r[strings.Index(r, "hello_web."):][:11])
		}
	}
	if strings.Join(old, ",") != "hello_web.2,hello_web.3" {
		t.Errorf("GET the drawer: the old images are %v, want tasks 2 and 3", old)
	}
	// The region alone, which polls, has them too, without a script.
	if body := admin.get(drawer + "/panel").Body.String(); !strings.Contains(body, "sha256:022845134ecc") ||
		strings.Contains(body, "<script type=\"module\" src=\""+staticPath("copy-button.js")) {
		t.Errorf("GET the drawer's region: %.300s", body)
	}

	// A previous spec of the same image and digest isn't shown, and an
	// image that isn't pinned says so.
	svc.imageDigest, svc.previousDigest = nil, nil
	svc.tasks[0]["image_digest"], svc.tasks[1]["image_digest"] = nil, nil
	rec = admin.get(drawer)
	checkPage(t, "GET an unpinned service's drawer", rec, http.StatusOK, "Not pinned")
	if body := rec.Body.String(); strings.Contains(body, "Previous image") || strings.Contains(body, "Old image") {
		t.Error("GET an unpinned service's drawer: a previous image or an old one, want neither")
	}
}
