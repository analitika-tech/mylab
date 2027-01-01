package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// withKubeClusterLab is withKubeLab, whose project's cluster is fakeKube's:
// vm-5, a control-plane node of the server vm-5, with its addresses and
// pods' range, whose worker reports its vitals and interfaces, without
// Docker: its root and a data disk under /srv, which no data root is on;
// and vm-6, an agent of no server, from an older worker, with its internal
// IP alone.
func withKubeClusterLab(api *fakeAPI) (*fakeProject, *fakeKube, *fakeResource, *fakeWorker) {
	shop, _, whoami := withKubeLab(api)
	key := api.addSSHKey(shop, "deploy", "ssh-ed25519")
	api.addHost("192.0.2.35", "vm-5", "ssh-ed25519")
	srv := api.addServer(shop, "vm-5", "192.0.2.35", key)
	v := fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
	v["interfaces"], v["interfaces_omitted"] = fakeInterfaces(), 0
	v["filesystems"], v["containers"] = fakeDisks(gib(16), gib(340), false), nil
	wk := api.addWorker(shop, srv, v)
	return shop, api.withKube(shop, srv, wk, whoami), whoami, wk
}

func kubeClusterURL(p *fakeProject) string { return "/projects/" + p.id + "/cluster" }
func kubeNSURL(p *fakeProject, ns string) string {
	return kubeClusterURL(p) + "/namespaces/" + ns
}

// The Kubernetes Cluster page (UI-55): the cluster's resources, its
// health, every namespace, the managed ones first and open, each a
// disclosure like a stack's, with its status, its facts and its tables,
// and the nodes, from the cluster's views until the first snapshot.
func TestKubeClusterPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, kube, whoami, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(kubeClusterURL(shop))
	checkPage(t, "GET the Kubernetes Cluster page", rec, http.StatusOK,
		"v1.37.3+k3s1", "1 of 2 nodes ready", "Failing", "Etcd: a member is unhealthy.",
		"Managed by myLab", "Not managed", "2 not ready", "1 of 2", "Degraded", "CrashLoopBackOff", "80/TCP → 8080",
		"whoami.kube.test/ → whoami:80", "Services", "Ingresses", "Other objects", "Pods of no workload",
		"The workers couldn't list 1 kind, so Other objects may lack some: why", "widgets.example.com: forbidden",
		// Resources adds up the node cards' metrics: vm-5's metrics-server
		// figures alone, since vm-6 has none.
		"6 % of 4 cores", "Over each node's metrics: its worker's vitals, or else metrics-server's figures: 1 of 2 nodes.",
		"Only the nodes' workers report storage, which comes with the first snapshot, within 5 seconds.",
		"Control plane", "Agent", "250m of 4 cores (6 %)", "2 GiB of 8 GiB (25 %)", "NotReady",
		"Its Ready condition is Unknown. Kubelet stopped posting node status.",
		"Cordoned", "No metrics", "metrics-server has no figures for the node yet. No server of the project names the node.",
		"DiskPressure", "Kubelet has disk pressure.",
		// Before the first snapshot, vm-5's metrics are metrics-server's,
		// which has no storage, and the card says why (#216); its addresses
		// are every Kubernetes one, InternalIP first, and its pods' range;
		// vm-6's, from an older worker, its internal IP alone.
		"From metrics-server", "No storage",
		"Only the node's worker reports storage. Waiting for the first snapshot, which comes within 5 seconds.",
		"Internal IP", "External IP", "Hostname", "Pod range")
	body := rec.Body.String()
	if strings.Contains(body, "EtcdIsVoter") {
		t.Error("GET the Kubernetes Cluster page: EtcdIsVoter, a condition that only informs, shows")
	}
	checkHTML(t, "GET the Kubernetes Cluster page", rec,
		`<span id="kube-node-vm-5-address-0" class="font-mono text-code-02 break-all">10.213.0.15</span>`,
		`<span id="kube-node-vm-5-address-1" class="font-mono text-code-02 break-all">vm-5</span>`,
		`<span id="kube-node-vm-5-address-2" class="font-mono text-code-02 break-all">203.0.113.15</span>`,
		`<span id="kube-node-vm-5-pods-0" class="font-mono text-code-02 break-all">10.42.0.0/24</span>`,
		`<span id="kube-node-vm-6-address-0" class="font-mono text-code-02 break-all">10.213.0.16</span>`)
	if n := strings.Count(body, `<p class="label">Metrics</p>`); n != 2 || strings.Contains(body, `<p class="label">Vitals</p>`) ||
		strings.Contains(body, "From the worker") || strings.Contains(body, "kube-node-vm-5-if-0") {
		t.Errorf("GET the Kubernetes Cluster page: %d Metrics blocks, want one a node, no Vitals, and no worker's figures "+
			"or interfaces before the first snapshot", n)
	}
	checkHTML(t, "GET the Kubernetes Cluster page", rec,
		// Every namespace is closed, the managed ones too, and the browser
		// remembers those that the user opens, by project.
		`<keep-open name="namespaces" store="mylab.cluster.`+shop.id+`" class="block space-y-2">`,
		`<details id="ns-shop" data-key="ns-shop" class="filters panel group">`,
		`<details id="ns-kube-system" data-key="ns-kube-system" class="filters panel group">`,
		// Each namespace's summary: its name, whether myLab manages it, and
		// one status; then its facts.
		`<span class="font-mono wrap-anywhere">shop</span> <span class="tag">Managed by myLab</span> <span class="status">`,
		` Degraded</span></summary>`, ` Healthy</span></summary>`,
		`<dt class="text-muted">Workloads</dt><dd>1</dd>`, `<dt class="text-muted">Pods</dt><dd>3</dd>`,
		`<dt class="text-muted">Resources</dt><dd class="font-mono wrap-anywhere"><a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a></dd>`,
		`<dt class="text-muted">Resources</dt><dd class="text-muted">None: myLab doesn't manage it</dd>`,
		// The workloads table: name, kind, image, pods, status with the
		// first not-ready pod's reason, resource, and Logs.
		`<th scope="col" class="min-w-40">Workload</th><th scope="col">Kind</th><th scope="col" class="min-w-48">Image</th>`+
			`<th scope="col">Pods</th><th scope="col" class="min-w-40">Status</th><th scope="col">Resource</th>`+
			`<th scope="col"><span class="sr-only">Actions</span></th>`,
		`<td class="font-mono wrap-anywhere"><a href="`+kubeNSURL(shop, "shop")+`/workloads/deployment/whoami" class="link">whoami</a></td>`+
			`<td class="whitespace-nowrap">Deployment</td><td class="font-mono text-code-02 wrap-anywhere"><span class="block">registry:5000/whoami:v1.12.0</span>`,
		`<td><span class="whitespace-nowrap">1 of 2</span> </td>`,
		` Degraded</span><span class="whitespace-nowrap text-muted">CrashLoopBackOff</span>`,
		`<td class="font-mono text-code-02 wrap-anywhere"><a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a></td>`,
		// The Services, Ingresses and other objects tables.
		`<th scope="col" class="min-w-40">Service</th><th scope="col">Type</th><th scope="col">Cluster IP</th>`+
			`<th scope="col" class="min-w-48">DNS name</th><th scope="col">Ports</th><th scope="col">Pods</th><th scope="col">Resource</th>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/objects/Service/whoami" class="link">whoami</a></td><td class="whitespace-nowrap">ClusterIP</td>`,
		`<td class="font-mono text-code-02 whitespace-nowrap"><span class="block">80/TCP → 8080</span> </td><td class="whitespace-nowrap">2</td>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/objects/Ingress.networking.k8s.io/whoami" class="link">whoami</a></td><td class="whitespace-nowrap">traefik</td>`+
			`<td class="font-mono text-code-02 wrap-anywhere"><span class="block">whoami.kube.test/ → whoami:80</span></td>`,
		`<td class="whitespace-nowrap">ConfigMap</td><td class="font-mono text-code-02 wrap-anywhere">`+
			`<a href="`+kubeNSURL(shop, "shop")+`/objects/ConfigMap/whoami-config" class="link">whoami-config</a></td>`,
		// Pods of no workload, as a drawer's Pods table: debug has no IP yet.
		`<th scope="col" class="min-w-48">Pod</th><th scope="col">Status</th><th scope="col">Ready</th><th scope="col">Restarts</th>`+
			`<th scope="col">Node</th><th scope="col">IP</th><th scope="col">Age</th>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/pods/debug" class="link">debug</a>`,
		`<td class="whitespace-nowrap">0/1</td><td class="whitespace-nowrap">0</td><td class="font-mono text-code-02 whitespace-nowrap">—</td><td class="whitespace-nowrap">—</td>`,
		`<div hx-ext="sse" sse-connect="/projects/`+shop.id+`/monitoring/events" sse-close="ended">`,
		`<a href="/projects/`+shop.id+`/cluster" class="sidenav-link" aria-current="page">`)
	if strings.Index(body, `id="ns-shop"`) > strings.Index(body, `id="ns-kube-system"`) {
		t.Error("GET the Kubernetes Cluster page: kube-system before shop, want the managed namespaces first")
	}
	if i, j := strings.Index(body, `id="cluster-resources"`), strings.Index(body, `id="kube-health"`); i < 0 || i > j ||
		j > strings.Index(body, `id="kube-namespaces"`) || strings.Index(body, `id="kube-namespaces"`) > strings.Index(body, `id="kube-nodes"`) {
		t.Error("GET the Kubernetes Cluster page: want Resources, Health, Namespaces and Nodes, in that order")
	}
	// A workload's pods, and the pods that a Service selects, are in the
	// drawers, not on the page.
	for _, pod := range []string{"whoami-7c9d-a1", "whoami-7c9d-b2", "coredns-55d-x"} {
		if strings.Contains(body, pod) {
			t.Errorf("GET the Kubernetes Cluster page: %s, a workload's pod, is on the page", pod)
		}
	}

	// Each workload's row ends with Logs, every pod's lines, the page that
	// its drawer's Logs of all pods opens; a pod of no workload has its
	// own (UI-56). A kind that the workload logs' page doesn't serve gets
	// none.
	checkHTML(t, "GET the Kubernetes Cluster page", rec,
		`<td class="py-0 text-right whitespace-nowrap"><a href="`+kubeNSURL(shop, "shop")+`/workloads/deployment/whoami/logs" class="btn btn-sm btn-ghost">`+
			`Logs<span class="sr-only"> of whoami</span></a></td>`,
		`<a href="`+kubeNSURL(shop, "kube-system")+`/workloads/deployment/coredns/logs" class="btn btn-sm btn-ghost">Logs<span class="sr-only"> of coredns</span></a>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/pods/debug/logs" class="btn btn-sm btn-ghost">Logs<span class="sr-only"> of debug</span></a>`)
	checkHTML(t, "GET a workload's drawer", admin.get(kubeNSURL(shop, "shop")+"/workloads/deployment/whoami"),
		`<a href="`+kubeNSURL(shop, "shop")+`/workloads/deployment/whoami/logs" class="link">Logs of all pods</a>`)
	if strings.Contains(body, "/pods/whoami-7c9d-a1/logs") || strings.Contains(body, "/pods/coredns-55d-x/logs") {
		t.Error("GET the Kubernetes Cluster page: a workload's pod links to its logs, want only the pods of no workload")
	}
	if hasWorkloadLogs("ReplicationController") || !hasWorkloadLogs("CronJob") || !hasWorkloadLogs("Job") {
		t.Error("hasWorkloadLogs: want every kind of workloadPathKinds, and no other")
	}

	// A monitor without logs.read sees no Logs.
	api.addRole("kube-monitor", "project", []string{"project.read", "monitoring.read"})
	shop.roles[memberEmail] = []string{"kube-monitor"}
	rec = signedInAs(t, api, memberEmail).get(kubeClusterURL(shop))
	checkPage(t, "GET the Kubernetes Cluster page, as a monitor", rec, http.StatusOK, "whoami", "debug")
	if body := rec.Body.String(); strings.Contains(body, "/logs") || strings.Contains(body, ">Actions<") {
		t.Error("GET the Kubernetes Cluster page, as a monitor without logs.read: a link to logs, or its column, want none")
	}

	// A namespace whose tree fails says so, and the page still renders;
	// a cluster that can't answer shows why, in place of the rest.
	kube.namespace("kube-system").broken = true
	checkPage(t, "GET the page with a namespace that fails", admin.get(kubeClusterURL(shop)), http.StatusOK,
		"The namespace couldn't be read.", "1 of 2")
	kube.namespace("kube-system").broken = false
	kube.fail = kubeUnavailable
	rec = admin.get(kubeClusterURL(shop))
	checkPage(t, "GET the page without a cluster", rec, http.StatusOK, "The cluster is unavailable.",
		"No worker of the project with Kubernetes credentials is connected")
	if strings.Contains(rec.Body.String(), "ns-shop") {
		t.Error("GET the page without a cluster: the namespaces, want none")
	}
	kube.fail = ""

	// A Swarm project's pages of a Kubernetes cluster are the 404 page.
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}})
	for _, path := range []string{"/cluster/namespaces/shop/pods/p", "/cluster/namespaces/shop/workloads/deployment/w",
		"/cluster/namespaces/shop/objects/ConfigMap/c", "/cluster/namespaces/shop/pods/p/logs"} {
		checkPage(t, "GET "+path+" of a Swarm project", admin.get("/projects/"+lab.id+path), http.StatusNotFound, "Page not found")
	}
}

// metrics-server's error, when it doesn't answer, shows as the cluster
// gives it, with the component's name in lowercase as it's written: in
// the Resources notice that no node has metrics, and on each node card.
func TestKubeClusterMetricsServerError(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, kube, _, _ := withKubeClusterLab(api)
	kube.nodes[0]["metrics"] = nil
	kube.metricsError = "metrics-server doesn't answer: the server is currently unable to handle the request"
	rec := signedInAs(t, api, adminEmail).get(kubeClusterURL(shop))
	checkPage(t, "GET the Kubernetes Cluster page without metrics-server", rec, http.StatusOK,
		"No node has metrics. metrics-server doesn't answer: the server is currently unable to handle the request.",
		"No metrics")
	body := html.UnescapeString(rec.Body.String())
	if n := strings.Count(body, "metrics-server doesn't answer: the server is currently unable to handle the request."); n != 3 {
		t.Errorf("GET the Kubernetes Cluster page without metrics-server: metrics-server's error shows %d times, "+
			"want 3: the Resources notice and both node cards", n)
	}
	if strings.Contains(body, "Metrics-server") {
		t.Error("GET the Kubernetes Cluster page without metrics-server: Metrics-server, want metrics-server as it's named")
	}
}

// A node card's one block of metrics (#224): the worker's, with a bar for
// each filesystem (#216), for those who may read the workers once it
// reports them; else metrics-server's, without storage, which the card
// says why it lacks for those who may read the workers; else why neither
// has any. Its addresses: InternalIP first, and an older worker's node's
// internal IP alone.
func TestKubeNodeCardMetricsAndAddresses(t *testing.T) {
	vitals := &apiVitals{CPU: &apiCPU{Cores: 4, Percent: 25}, Memory: &apiMemory{Total: 8 << 30, Used: 2 << 30},
		Filesystems: []apiFilesystem{{Path: "/", Total: gib(64), Used: gib(16), Free: gib(48), Device: "/dev/sda1", Type: "ext4"},
			{Path: "/srv/e2e-data", Total: gib(400), Used: gib(340), Free: gib(60), Device: "/dev/loop0", Type: "ext4"}}}
	node := apiKubeNode{Name: "vm-5", Capacity: map[string]string{"cpu": "4", "memory": "8Gi"},
		Metrics: &apiKubeMetrics{CPUMillicores: 250, MemoryBytes: 2 << 30}, Server: &apiRef{ID: "s", Name: "vm-5"},
		Worker: &struct {
			ID        string `json:"id"`
			Connected bool   `json:"connected"`
		}{ID: "w", Connected: true}, Vitals: vitals,
		Addresses: []apiKubeNodeAddress{{Type: "Hostname", Address: "vm-5"}, {Type: "InternalIP", Address: "10.0.0.5"},
			{Type: "ExternalIP", Address: "203.0.113.5"}, {Type: "InternalIP", Address: "fd00::5"}}}
	card := kubeNodeCard{node: node, snapshot: true, showsVitals: true}
	if bars, source := card.usage(); source != fromWorker || len(bars) != 4 || bars[2].label != "/" || bars[3].label != "/srv/e2e-data" ||
		bars[3].detail != "/dev/loop0 · ext4" || card.noStorageReason() != "" {
		t.Errorf("with the worker's vitals: %s, %+v, %q", source, bars, card.noStorageReason())
	}
	card.showsVitals = false
	if bars, source := card.usage(); source != fromMetricsServer || len(bars) != 2 || card.noStorageReason() != "" {
		t.Errorf("without workers.read: %s, %+v, %q", source, bars, card.noStorageReason())
	}
	if host, others := card.interfaces(); host != nil || others != nil {
		t.Error("without workers.read: the host's interfaces show")
	}
	card.showsVitals, card.node.Worker.Connected = true, false
	if bars, source := card.usage(); source != fromMetricsServer || len(bars) != 2 ||
		card.noStorageReason() != "Only the node's worker reports storage. The worker isn't connected." {
		t.Errorf("with a disconnected worker: %s, %+v, %q", source, bars, card.noStorageReason())
	}
	card.node.Metrics = nil
	if bars, source := card.usage(); bars != nil || source != "" ||
		card.noMetricsReason() != "metrics-server has no figures for the node yet. The worker isn't connected." {
		t.Errorf("with neither: %s, %+v, %q", source, bars, card.noMetricsReason())
	}
	var got []string
	for _, a := range card.addresses() {
		got = append(got, a.label+" "+a.address)
	}
	if want := "Internal IP 10.0.0.5,Internal IP fd00::5,Hostname vm-5,External IP 203.0.113.5"; strings.Join(got, ",") != want {
		t.Errorf("the addresses are %v, want %s", got, want)
	}
	card.node.Addresses, card.node.InternalIP = nil, "10.0.0.5"
	if a := card.addresses(); len(a) != 1 || a[0] != (kubeAddress{label: "Internal IP", address: "10.0.0.5"}) {
		t.Errorf("an older worker's node's addresses are %v", a)
	}
}

// The cluster's internal addresses (UI-54), each copyable: a Service's
// cluster IP, or None for a headless one, and its DNS name with each port,
// in the cluster's domain, or cluster.local in an older worker's tree
// without it; a pod of no workload's IP in its row, and a workload's pods'
// in its drawer, under IDs of their own, but a pod's that has none yet;
// and every IP of a pod, dual-stack, in its drawer. The live region's
// snapshots have them too.
func TestKubeClusterAddresses(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, kube, _, _ := withKubeClusterLab(api)
	kube.namespace("shop").tree["standalone"] = []map[string]any{kubePodJSON("debug", "Running", 1, 1, 0, "vm-5", "10.42.0.9", nil),
		kubePodJSON("pending", "Pending", 0, 1, 0, "", "", nil)}
	admin := signedInAs(t, api, adminEmail)
	span := func(id, text string) string {
		return `<span id="` + id + `" class="font-mono text-code-02 break-all">` + text + `</span>`
	}
	addresses := []string{
		span("ns-shop-svc-whoami-ip", "10.43.0.10"), `<copy-button for="ns-shop-svc-whoami-ip"`,
		span("ns-shop-svc-whoami-dns-0", "whoami.shop.svc.lab.internal:80"), `<copy-button for="ns-shop-svc-whoami-dns-0"`,
		// A headless Service's name answers at its pods' target port.
		span("ns-shop-svc-whoami-headless-dns-0", "whoami-headless.shop.svc.lab.internal:8080"),
		// kube-system's tree is an older worker's, without the domain:
		// cluster.local, each port once.
		span("ns-kube-system-svc-kube-dns-ip", "10.43.0.2"),
		span("ns-kube-system-svc-kube-dns-dns-0", "kube-dns.kube-system.svc.cluster.local:53"),
		span("ns-kube-system-svc-kube-dns-dns-1", "kube-dns.kube-system.svc.cluster.local:9153"),
		span("ns-shop-pod-debug-ip", "10.42.0.9"), `<copy-button for="ns-shop-pod-debug-ip"`,
	}
	rec := admin.get(kubeClusterURL(shop))
	checkPage(t, "GET the Cluster page", rec, http.StatusOK, "Cluster IP", "DNS name")
	checkHTML(t, "GET the Cluster page", rec, addresses...)
	checkHTML(t, "GET the Cluster page", rec, `whoami-headless</a></td><td class="whitespace-nowrap">ClusterIP</td><td class="whitespace-nowrap">None</td>`)
	body := rec.Body.String()
	for _, id := range []string{"ns-shop-svc-whoami-headless-ip", "ns-kube-system-svc-kube-dns-dns-2", "ns-shop-pod-pending-ip",
		"ns-shop-pod-whoami-7c9d-a1-ip", "ns-kube-system-pod-coredns-55d-x-ip"} {
		if strings.Contains(body, `id="`+id+`"`) {
			t.Errorf("GET the Cluster page: %s, want none", id)
		}
	}
	snap := clusterSnapshot(t, api, shop, adminEmail)
	for _, a := range addresses {
		if !strings.Contains(snap, a) {
			t.Errorf("the snapshot doesn't contain %s", a)
		}
	}

	// A workload's drawer lists its pods' IPs under IDs of its own, over
	// the page, whose pods of no workload keep theirs.
	rec = admin.get(kubeNSURL(shop, "shop") + "/workloads/deployment/whoami")
	checkHTML(t, "GET a workload's drawer", rec, span("workload-pod-whoami-7c9d-a1-ip", "10.42.0.12"),
		`<copy-button for="workload-pod-whoami-7c9d-a1-ip"`, span("workload-pod-whoami-7c9d-b2-ip", "10.42.1.7"),
		span("ns-shop-pod-debug-ip", "10.42.0.9"))
	if n := strings.Count(rec.Body.String(), `id="ns-shop-pod-debug-ip"`); n != 1 {
		t.Errorf("GET a workload's drawer: the page's pod IP's ID is there %d times, want once", n)
	}

	// A pod's drawer: each of its IPs.
	rec = admin.get(kubeNSURL(shop, "shop") + "/pods/whoami-7c9d-b2")
	checkHTML(t, "GET a pod's drawer", rec, span("pod-ip-0", "10.42.1.7"), span("pod-ip-1", "fd42:1::7"),
		`<copy-button for="pod-ip-1"`)
}

// A Service's DNS names: the cluster's domain, or cluster.local; each
// port once; a headless Service's at its numeric target ports, else its
// ports; the name alone without ports. Its cluster IP: none for a headless
// Service, nor for an ExternalName.
func TestKubeServiceAddresses(t *testing.T) {
	domain := "corp.example"
	tree := apiKubeTree{Namespace: "shop", ClusterDomain: &domain}
	svc := apiKubeService{Name: "api", ClusterIP: "10.43.0.5", Ports: []apiKubeServicePort{
		{Protocol: "TCP", Port: 80, TargetPort: "8080"}, {Protocol: "UDP", Port: 80, TargetPort: "8080"},
		{Protocol: "TCP", Port: 443, TargetPort: "https"}}}
	if got := tree.dnsNames(svc); !slices.Equal(got, []string{"api.shop.svc.corp.example:80", "api.shop.svc.corp.example:443"}) ||
		svc.clusterIP() != "10.43.0.5" {
		t.Errorf("a Service's DNS names are %q, its cluster IP %q", got, svc.clusterIP())
	}
	svc.ClusterIP = "None"
	if got := tree.dnsNames(svc); !slices.Equal(got, []string{"api.shop.svc.corp.example:8080", "api.shop.svc.corp.example:443"}) ||
		svc.clusterIP() != "" {
		t.Errorf("a headless Service's DNS names are %q, its cluster IP %q", got, svc.clusterIP())
	}
	tree.ClusterDomain = nil
	svc.ClusterIP, svc.Ports = "", nil
	if got := tree.dnsNames(svc); !slices.Equal(got, []string{"api.shop.svc.cluster.local"}) || svc.clusterIP() != "" {
		t.Errorf("an ExternalName's DNS names, in an older worker's tree, are %q, its cluster IP %q", got, svc.clusterIP())
	}
}

// Each snapshot redraws the page's body, with the nodes' vitals, for
// those who may read the workers; a snapshot of a cluster that can't
// answer says why, never what it said before.
func TestKubeClusterStream(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, kube, _, _ := withKubeClusterLab(api)

	snap := clusterSnapshot(t, api, shop, adminEmail)
	for _, want := range []string{`<article id="kube-node-vm-5"`, "37 % of 4 cores", "1 of 2", "Managed by myLab",
		// Resources adds up vm-5's worker's vitals, its storage too, once
		// per device, and says that they cover 1 of 2 nodes.
		`<span id="resources-cpu-label">CPU</span> <span class="flex flex-wrap items-center gap-x-2"><span>37 % of 4 cores</span>`,
		`<span id="resources-storage-label">Storage of 2 filesystems</span>`,
		"Over each node&#39;s metrics: its worker&#39;s vitals, or else metrics-server&#39;s figures: 1 of 2 nodes. " +
			"Storage counts the filesystems that the nodes&#39; workers report, once per device: each one&#39;s root, " +
			"and its disks under /mnt, /media and /srv, on 1 of 2 nodes.",
		`<details id="ns-shop" data-key="ns-shop" class="filters panel group">`,
		// vm-5's one block of metrics is its worker's, with a bar for each
		// filesystem, by its path, with its device and type, none of them
		// Docker's data root (#216); its host's interfaces follow its
		// Kubernetes addresses.
		"From the worker",
		`<span id="kube-node-vm-5-fs-0-label" class="font-mono text-code-02 wrap-anywhere">/</span>`,
		"16 GiB of 64 GiB (48 GiB free)", "/dev/sda1 · ext4",
		`<span id="kube-node-vm-5-fs-1-label" class="font-mono text-code-02 wrap-anywhere">/srv/e2e-data</span>`,
		"340 GiB of 400 GiB (60 GiB free)", "/dev/loop0 · ext4", "High",
		`<span id="kube-node-vm-5-if-0-0" class="font-mono text-code-02 break-all">10.213.0.11/24</span>`,
		"3 more"} {
		if !strings.Contains(snap, want) {
			t.Errorf("the snapshot doesn't contain %s", want)
		}
	}
	if strings.Contains(snap, `kube-node-vm-5-metrics-cpu`) || strings.Contains(snap, ">Storage</span>") ||
		strings.Contains(snap, "Docker&#39;s data root") || strings.Contains(snap, "No storage") {
		t.Error("the snapshot shows vm-5's metrics-server figures beside its worker's, a bar labelled Storage alone, " +
			"a data root without Docker, or No storage")
	}

	// A monitor without workers.read gets metrics-server's CPU and memory
	// alone, with neither the worker's storage nor why it's missing.
	api.addRole("kube-monitor", "project", []string{"project.read", "monitoring.read"})
	shop.roles[memberEmail] = []string{"kube-monitor"}
	snap = clusterSnapshot(t, api, shop, memberEmail)
	if !strings.Contains(snap, "From metrics-server") || !strings.Contains(snap, "kube-node-vm-5-metrics-cpu") ||
		strings.Contains(snap, "/srv/e2e-data") || strings.Contains(snap, "No storage") || strings.Contains(snap, "From the worker") ||
		!strings.Contains(snap, "Over metrics-server&#39;s figures for each node: 1 of 2 nodes.</p>") ||
		strings.Contains(snap, "resources-storage") || !strings.Contains(snap, "<span>6 % of 4 cores</span>") {
		t.Errorf("the monitor's snapshot: %.600s", snap)
	}
	if strings.Contains(snap, "keep-open.js") || strings.Contains(snap, "Waiting for the first snapshot") {
		t.Error("the snapshot has a script, or waits for a snapshot: want neither")
	}
	kube.fail = kubeUnavailable
	snap = clusterSnapshot(t, api, shop, adminEmail)
	if !strings.Contains(snap, "The cluster is unavailable.") || strings.Contains(snap, "ns-shop") {
		t.Errorf("the unavailable snapshot: %.400s", snap)
	}
	kube.fail = ""
}

// A pod's drawer: its phase, node, IPs and owners, linked; each container
// with its state, restarts, image and digest, last end, its logs and
// Previous, and a terminal where it runs, a running init container's too,
// in a managed namespace only; its events. A pod that's gone closes the
// drawer.
func TestPodDrawer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, whoami, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	pod := kubeNSURL(shop, "shop") + "/pods/whoami-7c9d-b2"

	rec := admin.get(pod)
	checkPage(t, "GET a pod's drawer", rec, http.StatusOK, "Pod in shop", "CrashLoopBackOff", "3 restarts",
		"Error, exit code 2", "sha256:abababababab", "BackOff", "Back-off restarting failed container whoami", "×5",
		"10.42.1.7", "The nearest owner first.", "1 of 2")
	checkHTML(t, "GET a pod's drawer", rec,
		`<title>whoami-7c9d-b2 · Shop · myLab</title>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/workloads/deployment/whoami" class="link">Deployment whoami</a>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/objects/ReplicaSet.apps/whoami-7c9d" class="link">ReplicaSet whoami-7c9d</a>`,
		`<a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a>`,
		`<a href="`+pod+`/logs?container=whoami" class="link">Logs<span class="sr-only"> of whoami</span></a>`,
		`<a href="`+pod+`/logs?container=whoami&amp;previous=true" class="link">Previous logs<span class="sr-only"> of whoami</span></a>`,
		`<a href="`+pod+`/terminal?container=sidecar" class="link">Terminal<span class="sr-only"> in sidecar</span></a>`,
		`<h3 id="pod-init-containers" class="text-heading-compact-01">Init containers</h3>`,
		`<a href="`+pod+`/terminal?container=proxy" class="link">Terminal<span class="sr-only"> in proxy</span></a>`,
		`hx-get="`+pod+`/panel" hx-trigger="every 2000ms"`,
		`<copy-button for="pod-container-0-digest"`)
	for _, c := range []string{"whoami", "setup"} {
		if strings.Contains(rec.Body.String(), pod+`/terminal?container=`+c+`"`) {
			t.Errorf("GET a pod's drawer: a terminal in %s, which isn't running", c)
		}
	}
	checkPage(t, "GET a pod's region", admin.get(pod+"/panel"), http.StatusOK, "CrashLoopBackOff")

	// A pod of a namespace that myLab doesn't manage has no terminal, and
	// says why.
	rec = admin.get(kubeNSURL(shop, "kube-system") + "/pods/coredns-55d-x")
	checkPage(t, "GET a kube-system pod's drawer", rec, http.StatusOK, "Terminals open only in the namespaces that myLab manages")
	if strings.Contains(rec.Body.String(), "/terminal?container=") {
		t.Error("GET a kube-system pod's drawer: a terminal, want none")
	}

	// A pod that's gone closes the drawer, with a notice; its region tells
	// htmx to go.
	checkRedirect(t, "GET a pod that's gone", admin.get(kubeNSURL(shop, "shop")+"/pods/gone"), kubeClusterURL(shop)+"#ns-shop")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, kubeNSURL(shop, "shop")+"/pods/gone/panel", nil)
	req.Header.Set("HX-Request", "true")
	if rec := admin.do(req); rec.Header().Get("HX-Redirect") != kubeClusterURL(shop)+"#ns-shop" {
		t.Errorf("GET a gone pod's region: HX-Redirect %q", rec.Header().Get("HX-Redirect"))
	}

	// A member without monitoring.read gets the 403 page.
	shop.roles[memberEmail] = []string{"viewer"}
	checkPage(t, "GET a pod's drawer, as a viewer", signedInAs(t, api, memberEmail).get(pod), http.StatusForbidden, clusterNotAllowed)
}

// An object's YAML page shows the YAML, read-only, escaped, with the
// resource that manages it; a Secret is the 404 page.
func TestObjectPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	rec := admin.get(kubeNSURL(shop, "shop") + "/objects/ConfigMap/whoami-config")
	checkPage(t, "GET a ConfigMap's YAML", rec, http.StatusOK, "greeting: <hello>")
	checkHTML(t, "GET a ConfigMap's YAML", rec, `<a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a>`,
		`<code-editor kind="yaml" document="object"`, `readonly`, `<copy-button for="object-yaml"`)
	checkPage(t, "GET a Secret's YAML", admin.get(kubeNSURL(shop, "shop")+"/objects/Secret/db"), http.StatusNotFound, "Page not found")
}

// A workload's drawer: its pods, resource and images, Logs of all pods,
// Pull latest image and its webhook, for a workload that a resource
// deployed; Create, the URL once, Rotate, Revoke, and the Webhooks list.
func TestWorkloadDrawer(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	shop, _, whoami, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	drawer := kubeNSURL(shop, "shop") + "/workloads/deployment/whoami"

	rec := admin.get(drawer)
	checkPage(t, "GET a workload's drawer", rec, http.StatusOK, "Deployment in shop", "1/2 ready", "registry:5000/whoami:v1.12.0",
		"The workload has no webhook.", "Logs of all pods", "Pull latest image")
	checkHTML(t, "GET a workload's drawer", rec, `<a href="`+resourceURL(shop, whoami)+`" class="link">whoami</a>`,
		`<form method="post" action="`+drawer+`/webhook">`, `hx-get="`+drawer+`/panel"`,
		`<a href="`+kubeNSURL(shop, "shop")+`/objects/Deployment.apps/whoami" class="link">YAML</a>`,
		// Its pods, as a table on a panel, as a service's tasks (UI-55).
		`<h3 id="workload-pods" class="text-heading-compact-01">Pods</h3><div class="overflow-x-auto panel"><table class="table">`,
		`<a href="`+kubeNSURL(shop, "shop")+`/pods/whoami-7c9d-b2" class="link">whoami-7c9d-b2</a></td><td class="whitespace-nowrap">`,
		` CrashLoopBackOff</span></td><td class="whitespace-nowrap">0/1</td><td class="whitespace-nowrap">3</td>`+
			`<td class="font-mono text-code-02 whitespace-nowrap">vm-6</td>`,
		`<td class="whitespace-nowrap" title="`+fullTime(fakeCreated)+`">`)
	if strings.Contains(rec.Body.String(), `id="workload-jobs"`) {
		t.Error("GET a workload's drawer: a Jobs table, want one only for a CronJob")
	}

	// Create shows the URL once, from a sealed cookie.
	rec = admin.postValues(drawer+"/webhook", url.Values{})
	checkRedirect(t, "POST Create webhook", rec, drawer+"#service-webhook")
	h := shop.webhook("shop/deployment/whoami")
	if h == nil {
		t.Fatal("POST Create webhook: no webhook")
	}
	checkPage(t, "GET the drawer after Create", admin.get(drawer), http.StatusOK, h.url, "Rotate webhook", "Revoke webhook")
	if strings.Contains(admin.get(drawer).Body.String(), h.url) {
		t.Error("GET the drawer again: the URL, want it shown once")
	}
	checkPage(t, "GET Rotate", admin.get(drawer+"/webhook/rotate"), http.StatusOK, "The current URL stops working at once.",
		"Deployment shop/whoami")

	// The Webhooks page lists it, linked to its drawer, with Revoke.
	rec = admin.get("/projects/" + shop.id + "/webhooks")
	checkHTML(t, "GET the webhooks", rec, `<a href="`+drawer+`" class="link font-mono text-code-02 wrap-anywhere">Deployment shop/whoami</a>`,
		`<a href="`+drawer+`/webhook/revoke?from=list" class="btn btn-sm btn-danger-ghost">`)
	checkPage(t, "GET Revoke, from the list", admin.get(drawer+"/webhook/revoke?from=list"), http.StatusOK, "Revoke webhook")
	rec = admin.postValues(drawer+"/webhook/revoke", url.Values{"from": {"list"}})
	checkRedirect(t, "POST Revoke", rec, "/projects/"+shop.id+"/webhooks")
	if shop.webhook("shop/deployment/whoami") != nil {
		t.Error("POST Revoke: the webhook stays")
	}

	// A workload that no resource deployed has neither Pull latest image
	// nor a webhook.
	rec = admin.get(kubeNSURL(shop, "kube-system") + "/workloads/deployment/coredns")
	checkHTML(t, "GET CoreDNS's drawer", rec, "None: myLab doesn't manage it.")
	if body := rec.Body.String(); strings.Contains(body, "/refresh") || strings.Contains(body, "Create webhook") {
		t.Error("GET CoreDNS's drawer: Pull latest image or a webhook, want neither")
	}
	checkRedirect(t, "GET a workload that's gone", admin.get(kubeNSURL(shop, "shop")+"/workloads/deployment/gone"),
		kubeClusterURL(shop)+"#ns-shop")
}

// A namespace's workloads table, by kind, then by name, with a Job's
// completions, a CronJob's active Jobs and schedule, and a StatefulSet
// scaled to zero; a CronJob's Jobs aren't rows, but its drawer's Jobs
// table, each opening the Job's drawer (UI-55).
func TestKubeWorkloadsTable(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, kube, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	schedule := "0 3 * * *"
	job := func(name string, succeeded int, cond string, pods ...map[string]any) map[string]any {
		if pods == nil {
			pods = []map[string]any{}
		}
		return map[string]any{"kind": "Job", "name": name, "ready": succeeded, "desired": 1, "images": []string{"busybox:1.38.0"},
			"conditions": []map[string]any{{"type": cond, "status": "True", "reason": nil, "message": nil}}, "schedule": nil,
			"pods": pods, "jobs": []any{}, "created_at": fakeCreated, "resource": nil}
	}
	ns := kube.namespace("shop")
	ns.tree["workloads"] = append([]map[string]any{
		{"kind": "CronJob", "name": "backup", "ready": 0, "desired": 0, "images": []string{"busybox:1.38.0"}, "conditions": []any{},
			"schedule": schedule, "pods": []map[string]any{}, "created_at": fakeCreated, "resource": nil,
			"jobs": []map[string]any{job("backup-1", 1, "Complete", kubePodJSON("backup-1-x", "Succeeded", 0, 1, 0, "vm-5", "", nil)),
				job("backup-2", 0, "Failed")}},
		job("migrate", 1, "Complete"),
		{"kind": "StatefulSet", "name": "db", "ready": 0, "desired": 0, "images": []string{"postgres:17", "busybox:1.38.0"},
			"conditions": []any{}, "schedule": nil, "pods": []map[string]any{}, "jobs": []any{}, "created_at": fakeCreated, "resource": nil},
	}, ns.tree["workloads"].([]map[string]any)...)

	rec := admin.get(kubeClusterURL(shop))
	checkHTML(t, "GET the Cluster page", rec,
		`<td><span class="whitespace-nowrap">0 of 0</span> </td><td><span class="flex flex-wrap items-center gap-x-2 gap-y-0.5"><span class="status">`,
		` Scaled to zero</span>`,
		`<span class="block">postgres:17</span> <span class="block">busybox:1.38.0</span>`,
		// A Job's "completed" may wrap below its count (UI-57).
		`<td><span class="whitespace-nowrap">1 of 1</span> completed</td>`,
		`<td><span class="whitespace-nowrap">0 active Jobs</span> </td>`,
		` Job</span><span class="font-mono text-code-02 whitespace-nowrap text-muted">0 3 * * *</span>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/workloads/cronjob/backup/logs" class="btn btn-sm btn-ghost">`)
	body := rec.Body.String()
	var order []int
	for _, name := range []string{`/workloads/deployment/whoami"`, `/workloads/statefulset/db"`, `/workloads/job/migrate"`,
		`/workloads/cronjob/backup"`} {
		order = append(order, strings.Index(body, name))
	}
	if !slices.IsSorted(order) || order[0] < 0 {
		t.Errorf("GET the Cluster page: the workloads at %v, want Deployment, StatefulSet, Job, CronJob", order)
	}
	if strings.Contains(body, "backup-1") {
		t.Error("GET the Cluster page: a CronJob's Job is a row, want it in the CronJob's drawer")
	}

	// The CronJob's drawer: its Jobs, each with its status and
	// completions, opening its drawer; no Pods table.
	cron := kubeNSURL(shop, "shop") + "/workloads/cronjob/backup"
	rec = admin.get(cron)
	checkHTML(t, "GET the CronJob's drawer", rec,
		`<h3 id="workload-jobs" class="text-heading-compact-01">Jobs</h3><div class="panel overflow-x-auto"><table class="table">`,
		`<th scope="col" class="min-w-48">Job</th><th scope="col">Status</th><th scope="col">Pods</th><th scope="col">Age</th>`,
		`<a href="`+kubeNSURL(shop, "shop")+`/workloads/job/backup-1" class="link">backup-1</a>`,
		` Complete</span></td><td class="whitespace-nowrap">1 of 1 completed</td>`,
		` Failed</span></td><td class="whitespace-nowrap">0 of 1 completed</td>`)
	if strings.Contains(rec.Body.String(), `id="workload-pods"`) {
		t.Error("GET the CronJob's drawer: a Pods table, want its Jobs")
	}
	// A Job's drawer, which findWorkload finds under its CronJob, has its
	// pods.
	checkHTML(t, "GET a CronJob's Job's drawer", admin.get(kubeNSURL(shop, "shop")+"/workloads/job/backup-1"),
		`<a href="`+kubeNSURL(shop, "shop")+`/pods/backup-1-x" class="link">backup-1-x</a>`)
	checkPage(t, "GET a Job without pods", admin.get(kubeNSURL(shop, "shop")+"/workloads/job/backup-2"), http.StatusOK, "It has no pods.")
}

// An Ingress's rules open the app in a new tab (UI-53): https:// for a host
// among its TLS hosts, a wildcard one covering one label, else http://; a
// rule without a host, with a wildcard host, a default backend, and an
// older worker's Ingress, without its TLS hosts, stay text. Its object
// page has the same links, from the namespace's tree.
func TestIngressLinks(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, kube, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	rule := func(host, path, svc string) map[string]any {
		return map[string]any{"host": host, "path": path, "service": svc, "port": "80"}
	}
	ingress := func(name string, tls any, paths ...map[string]any) map[string]any {
		in := map[string]any{"name": name, "class": "traefik", "hosts": []string{}, "paths": paths, "created_at": fakeCreated, "resource": nil}
		if tls != nil {
			in["tls_hosts"] = tls
		}
		return in
	}
	kube.namespace("shop").tree["ingresses"] = []map[string]any{
		ingress("secure", []string{"secure.kube.test", "*.apps.kube.test"}, rule("secure.kube.test", "/", "web"),
			rule("api.apps.kube.test", "/v1", "api"), rule("deep.api.apps.kube.test", "/", "api"), rule("*.kube.test", "/", "web"),
			rule("", "/", "web")),
		ingress("plain", []string{}, rule("plain.kube.test", "/", "plain"), rule("", "*", "plain")),
		ingress("older", nil, rule("older.kube.test", "/", "older")),
	}
	kube.objects["shop/Ingress.networking.k8s.io/secure"] = "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: secure\n"
	// Each link is its text, what screen readers add, and the launch icon.
	var svg strings.Builder
	if err := icon(iconLaunch, "size-4 shrink-0").Render(t.Context(), &svg); err != nil {
		t.Fatal(err)
	}
	launch := svg.String()
	link := func(u, text string) string {
		return `<a href="` + u + `" target="_blank" rel="noopener noreferrer" class="link inline-flex items-center gap-1">` + text +
			`<span class="sr-only"> (opens in a new tab)</span>` + launch + `</a>`
	}
	links := []string{
		link("https://secure.kube.test/", "secure.kube.test/") + " → web:80",
		link("https://api.apps.kube.test/v1", "api.apps.kube.test/v1") + " → api:80",
		link("http://deep.api.apps.kube.test/", "deep.api.apps.kube.test/") + " → api:80",
		link("http://plain.kube.test/", "plain.kube.test/") + " → plain:80",
	}
	rec := admin.get(kubeClusterURL(shop))
	checkHTML(t, "GET the Cluster page", rec, append(links,
		`<span class="block">*.kube.test/ → web:80</span>`, `<span class="block">—/ → web:80</span>`,
		`<span class="block">—* → plain:80</span>`, `<span class="block">older.kube.test/ → older:80</span>`)...)
	for _, u := range []string{`href="https://older`, `href="http://older`, `//*.kube.test`, `href="http:///`} {
		if strings.Contains(rec.Body.String(), u) {
			t.Errorf("GET the Cluster page: %s, want text", u)
		}
	}
	checkHTML(t, "GET secure's YAML", admin.get(kubeNSURL(shop, "shop")+"/objects/Ingress.networking.k8s.io/secure"),
		append([]string{`<dt class="label">Rules</dt>`}, links[:3]...)...)
	if body := admin.get(kubeNSURL(shop, "shop") + "/objects/ConfigMap/whoami-config").Body.String(); strings.Contains(body, ">Rules<") {
		t.Error("GET a ConfigMap's YAML: Rules, want them only for an Ingress")
	}
}

// A namespace's status and facts, from its counts, or from its tree for a
// worker that doesn't count them (older than K8S-07), which shows no
// status; and the resources that manage its objects, each once.
func TestKubeNamespaceView(t *testing.T) {
	n := func(workloads, pods, notReady int) kubeNamespaceView {
		return kubeNamespaceView{ns: apiKubeNamespace{Name: "shop", Workloads: &workloads, Pods: &pods, PodsNotReady: &notReady}}
	}
	for _, tc := range []struct {
		view kubeNamespaceView
		want string
	}{
		{n(2, 5, 0), "ok"}, {n(2, 5, 1), "degraded"}, {n(2, 5, 5), "down"}, {n(0, 0, 0), "empty"}, {n(1, 0, 0), "ok"},
		{kubeNamespaceView{ns: apiKubeNamespace{Name: "old"}}, ""},
	} {
		if got := tc.view.health(); got != tc.want {
			t.Errorf("health of %+v: %q, want %q", tc.view.ns, got, tc.want)
		}
	}
	shopApp, shopDB := "shop-app", "shop-db"
	app := &apiKubeResourceRef{ID: "r1", Name: &shopApp}
	tree := &apiKubeTree{
		Workloads: []apiKubeWorkload{{Kind: "Deployment", Name: "web", Resource: app,
			Pods: []apiKubePod{{Name: "web-1", Phase: "Running", Ready: 1, Containers: 1}, {Name: "web-2", Phase: "Pending", Containers: 1}}},
			{Kind: "CronJob", Name: "backup", Jobs: []apiKubeWorkload{{Kind: "Job", Name: "backup-1",
				Resource: &apiKubeResourceRef{ID: "r2", Name: &shopDB},
				Pods:     []apiKubePod{{Name: "backup-1-x", Phase: "Succeeded", Containers: 1}}}}}},
		Services:   []apiKubeService{{Name: "web", Resource: app}},
		Objects:    []apiKubeObjectRef{{Kind: "ConfigMap", Name: "gone", Resource: &apiKubeResourceRef{ID: "r0"}}},
		Standalone: []apiKubePod{{Name: "debug", Phase: "Running", Ready: 1, Containers: 1}},
	}
	old := kubeNamespaceView{ns: apiKubeNamespace{Name: "old"}, tree: kubeTreeResult{tree: tree}}
	if pods, notReady := old.podCounts(); old.workloadCount() != 2 || pods != 4 || notReady != 1 {
		t.Errorf("an older worker's facts: %d workloads, %d pods, %d not ready, want 2, 4, 1", old.workloadCount(), pods, notReady)
	}
	var got []string
	for _, r := range tree.resources() {
		got = append(got, r.ID)
	}
	if strings.Join(got, ",") != "r1,r2,r0" {
		t.Errorf("the namespace's resources: %v, want shop-app, shop-db, then the deleted one", got)
	}
}

// Pull latest image of a workload: its page, then a refresh, which goes
// to its deployment, named after the workload.
func TestRefreshWorkload(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	refresh := kubeNSURL(shop, "shop") + "/workloads/deployment/whoami/refresh"

	rec := admin.get(refresh)
	checkPage(t, "GET Pull latest image", rec, http.StatusOK, "Deployment shop/whoami")
	checkHTML(t, "GET Pull latest image", rec, "Pins the workload's images")
	key := between(rec.Body.String(), `<input type="hidden" name="idempotency_key" value="`, `"`)
	rec = admin.postValues(refresh, url.Values{"idempotency_key": {key}})
	d := shop.deployments[len(shop.deployments)-1]
	checkRedirect(t, "POST Pull latest image", rec, "/projects/"+shop.id+"/deployments/"+d.id)
	if got := callsOf(api, http.MethodPost, "/projects/"+shop.id+"/cluster/namespaces/shop/workloads/deployment/whoami/refresh"); len(got) != 1 ||
		got[0].header.Get("Idempotency-Key") != key {
		t.Errorf("POST Pull latest image: the API got %+v", got)
	}
	checkPage(t, "GET the refresh", admin.get("/projects/"+shop.id+"/deployments/"+d.id), http.StatusOK, "Refresh started.",
		"Refresh Deployment shop/whoami", "Workload")
	checkPage(t, "POST Pull latest image of CoreDNS", admin.postValues(kubeNSURL(shop, "kube-system")+"/workloads/deployment/coredns/refresh",
		url.Values{}), http.StatusUnprocessableEntity, "Not refreshed.", "No resource of the project deployed the workload.")
}

// A pod's logs: a picker of its containers, the first at first, and
// Previous; their stream, and the previous container's; and the download.
// A workload's: every pod's lines, each with its pod and container.
func TestKubeLogs(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	logs := kubeNSURL(shop, "shop") + "/pods/whoami-7c9d-b2/logs"

	rec := admin.get(logs)
	checkPage(t, "GET a pod's logs", rec, http.StatusOK, "pod whoami-7c9d-b2", "Previous container")
	checkHTML(t, "GET a pod's logs", rec, `<title>Logs of whoami-7c9d-b2 · Shop · myLab</title>`)
	checkHTML(t, "GET a pod's logs", rec, `<option value="whoami" selected>whoami</option>`, `<option value="sidecar">sidecar</option>`,
		`sse-connect="`+logs+`/events?container=whoami&amp;follow=true&amp;tail=200"`,
		`<a href="`+logs+`/download?container=whoami&amp;tail=200" class="link" download>Download as text</a>`)
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	got := streamEvents(b.getStream(logs+"/events?container=whoami&tail=10&follow=false", nil))
	if len(got) != 2 || !strings.Contains(got[0], "listening on :8080") || strings.Contains(got[0], "panic") ||
		!strings.Contains(html.UnescapeString(got[1]), "That's every line.") {
		t.Errorf("GET a pod's logs' stream: %q", got)
	}
	got = streamEvents(b.getStream(logs+"/events?container=whoami&previous=true", nil))
	if len(got) != 2 || !strings.Contains(got[0], "panic: boom") {
		t.Errorf("GET the previous container's stream: %q", got)
	}
	got = streamEvents(b.getStream(logs+"/events?tail=10", nil))
	if len(got) != 1 || !strings.Contains(got[0], "Which container?") || !strings.Contains(got[0], "whoami, sidecar") {
		t.Errorf("GET the stream without a container: %q", got)
	}
	rec = admin.get(logs + "/download?container=sidecar")
	if rec.Code != http.StatusOK || rec.Body.String() != "whoami-7c9d-b2/sidecar sidecar up\n" {
		t.Errorf("GET the download: %d %q", rec.Code, rec.Body.String())
	}
	checkPage(t, "GET a pod's logs with a tail that isn't one", admin.get(logs+"?tail=x"), http.StatusUnprocessableEntity,
		"Lines must be a whole number from 0 to 10,000.")

	wlogs := kubeNSURL(shop, "shop") + "/workloads/deployment/whoami/logs"
	checkPage(t, "GET a workload's logs", admin.get(wlogs), http.StatusOK, "Deployment whoami", "every pod of the workload")
	got = streamEvents(b.getStream(wlogs+"/events?tail=10&follow=false", nil))
	if len(got) != 2 || !strings.Contains(got[0], `<span class="text-info">whoami-7c9d-a1/whoami</span> ready`) ||
		strings.Contains(got[0], "\x1b") {
		t.Errorf("GET a workload's logs' stream: %q", got)
	}
}

// A terminal in a pod's container: its page, and its session, which the
// API opens only in a managed namespace's running container; the list of
// sessions shows its namespace, pod and container.
func TestPodTerminal(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, _, _ := withKubeClusterLab(api)
	admin := signedInAs(t, api, adminEmail)
	pod := kubeNSURL(shop, "shop") + "/pods/whoami-7c9d-b2"

	rec := admin.get(pod + "/terminal?container=sidecar")
	checkPage(t, "GET a pod's terminal", rec, http.StatusOK, "whoami-7c9d-b2/sidecar")
	checkHTML(t, "GET a pod's terminal", rec, "through the API server's exec")
	checkHTML(t, "GET a pod's terminal", rec, `socket="`+pod+`/terminal/session?container=sidecar"`,
		`<a href="`+pod+`" class="link">`, `<input type="hidden" name="container" value="sidecar">`)

	srv := terminalServer(t, api)
	token := api.signIn(adminEmail)
	tc := openTerminal(t, srv, pod+"/terminal/session?container=sidecar", token, "/bin/sh")
	if msg, _, _ := tc.next(); msg.Type != "started" {
		t.Fatalf("open: %+v, want started", msg)
	}
	tc.input("exit 0\r")
	tc.expectEnd("exit 0", "exited", "The process exited with code 0.")
	for _, tc := range []struct{ path, text string }{
		{pod + "/terminal/session?container=whoami", "The container isn't running"},
		{kubeNSURL(shop, "kube-system") + "/pods/coredns-55d-x/terminal/session", "Terminals open only in the namespaces that myLab manages"},
	} {
		conn := openTerminal(t, srv, tc.path, token)
		if end, _, _ := conn.next(); end.Type != "end" || !strings.Contains(end.Text, tc.text) {
			t.Errorf("open %s: %+v, want %q", tc.path, end, tc.text)
		}
	}

	rec = admin.get("/projects/" + shop.id + "/container-sessions")
	checkPage(t, "GET the sessions", rec, http.StatusOK, "Namespace shop, container sidecar")
	checkHTML(t, "GET the sessions", rec, `<a href="`+pod+`" class="link font-mono text-code-02">whoami-7c9d-b2</a>`)
}

// A check that the API server refused the workers reads Not readable, not
// Failing: it says nothing of what it checks.
func TestCheckStatus(t *testing.T) {
	msg := func(s string) *string { return &s }
	for _, tc := range []struct {
		check *apiKubeCheck
		label string
		note  bool
	}{
		{nil, "Not reported", false},
		{&apiKubeCheck{OK: true}, "Healthy", false},
		{&apiKubeCheck{Message: msg("etcd: a member is unhealthy")}, "Failing", true},
		{&apiKubeCheck{Message: msg(`{"kind":"Status","message":"forbidden: User \"system:serviceaccount:mylab-system:mylab-worker\" cannot get path \"/readyz/etcd\"","code":403}`)}, "Not readable", true},
	} {
		if _, label := checkStatus(tc.check); label != tc.label || (checkMessage(tc.check) != "") != tc.note {
			t.Errorf("checkStatus(%+v): %q, message %q; want %q", tc.check, label, checkMessage(tc.check), tc.label)
		}
	}
	// The worker's own message of a check that its role doesn't allow
	// (K8S-12), and what to do.
	m := checkMessage(&apiKubeCheck{Message: msg("forbidden: the workers' role doesn't allow /readyz/etcd: run k3s-cluster again, " +
		"or labctl cluster connect again, which give it the rule")})
	if !strings.Contains(m, "The workers' role doesn't allow this check") || !strings.Contains(m, "Run k3s-cluster again") {
		t.Errorf("checkMessage of a forbidden check: %q", m)
	}
}

// The Cluster page takes the window's full width, Swarm and Kubernetes,
// and, with a service's, a workload's or a pod's drawer open, its content
// gets the drawer's width as its right margin from 2xl up, so that nothing
// sits under the drawer (UI-57). main is outside the live region, so a
// snapshot's swap keeps its classes; the nodes' grid, inside it, has its
// columns by its container's width. Other pages keep the 896px cap.
func TestClusterWidth(t *testing.T) {
	const wide, room, capped = `<main class="w-full min-w-0 p-8">`, `<main class="w-full min-w-0 p-8 2xl:mr-144">`,
		`<main class="w-full max-w-4xl min-w-0 p-8">`
	grid := `<div class="@container"><div class="grid gap-4 @md:grid-cols-2 @5xl:grid-cols-3 @7xl:grid-cols-4">`

	swarmAPI := newFakeAPI().withAdmin()
	lab, cluster := withMonitoringLab(swarmAPI)
	swarm := signedInAs(t, swarmAPI, adminEmail)
	checkHTML(t, "GET the Swarm Cluster page", swarm.get(clusterURL(lab)), wide, grid)
	checkHTML(t, "GET a service's drawer", swarm.get(servicesURL(lab)+"/"+cluster.services[0].id), room)
	checkHTML(t, "GET the stacks", swarm.get(stacksURL(lab)), capped)
	if snap := clusterSnapshot(t, swarmAPI, lab, adminEmail); strings.Contains(snap, "<main") || !strings.Contains(snap, grid) {
		t.Errorf("the Swarm snapshot: main, or no nodes' grid: %.300s", snap)
	}

	kubeAPI := newFakeAPI().withAdmin()
	shop, _, _, _ := withKubeClusterLab(kubeAPI)
	kube := signedInAs(t, kubeAPI, adminEmail)
	rec := kube.get(kubeClusterURL(shop))
	checkHTML(t, "GET the Kubernetes Cluster page", rec, wide, grid)
	if body := rec.Body.String(); strings.Index(body, wide) > strings.Index(body, `id="cluster"`) {
		t.Error("GET the Kubernetes Cluster page: the live region isn't inside main")
	}
	for _, path := range []string{"/workloads/deployment/whoami", "/pods/whoami-7c9d-b2"} {
		checkHTML(t, "GET the drawer "+path, kube.get(kubeNSURL(shop, "shop")+path), room)
	}
	if snap := clusterSnapshot(t, kubeAPI, shop, adminEmail); strings.Contains(snap, "<main") || !strings.Contains(snap, grid) {
		t.Errorf("the Kubernetes snapshot: main, or no nodes' grid: %.300s", snap)
	}
	checkHTML(t, "GET an object's YAML", kube.get(kubeNSURL(shop, "shop")+"/objects/ConfigMap/whoami-config"), capped)
}
