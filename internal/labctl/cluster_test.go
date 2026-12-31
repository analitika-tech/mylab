package labctl

import (
	"net/http"
	"strings"
	"testing"
)

const (
	clusterOp    = "GET /projects/" + projectID + "/cluster"
	nodesOp      = "GET /projects/" + projectID + "/cluster/nodes"
	namespacesOp = "GET /projects/" + projectID + "/cluster/namespaces"
	treeShopOp   = "GET /projects/" + projectID + "/cluster/namespaces/shop"
	treeKubeOp   = "GET /projects/" + projectID + "/cluster/namespaces/kube-system"
	podOp        = "GET /projects/" + projectID + "/cluster/namespaces/shop/pods/whoami-1"
	objectOp     = "GET /projects/" + projectID + "/cluster/namespaces/shop/objects/Deployment.apps/whoami"
	overviewOp   = "GET /projects/" + projectID + "/monitoring"
)

// cluster get and node list show either cluster type's view, by its
// cluster_type (K8S-07).
func TestClusterViewsByType(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(clusterOp, `{"cluster_type":"swarm","cluster_id":"c1","quorum":true,"managers":{"total":3,"reachable":3},
"nodes":{"total":3},"leader":null,"error":null,"observed_at":"2026-12-13T13:00:00Z","source":{"server_name":"vm-1"}}`)
	u.check(0, []string{"cluster", "get"}, "c1", "Quorum:     yes")
	m.json(clusterOp, `{"cluster_type":"kubernetes","server_version":"v1.37.3+k3s1","version_supported":true,
"ready":{"ok":true,"message":null},"nodes":{"total":2,"ready":2,"not_ready":0},"control_plane":[],"etcd":null,"error":null,
"ingress_classes":[{"name":"traefik","default":true}],"storage_classes":[],
"observed_at":"2026-12-13T13:00:00Z","source":{"server_name":"vm-5"}}`)
	u.check(0, []string{"cluster", "get"}, "kubernetes", "v1.37.3+k3s1", "vm-5", "Ingress classes:  traefik")

	m.json(nodesOp, `{"cluster_type":"kubernetes","items":[
{"name":"vm-5","roles":["control-plane"],"conditions":[{"type":"Ready","status":"True"}],"kubelet_version":"v1.37.3+k3s1",
 "metrics":{"cpu_millicores":120,"memory_bytes":1048576},"server":{"id":"s5","name":"vm-5"},"worker":{"id":"w5","connected":true}},
{"name":"vm-9","roles":[],"conditions":[{"type":"Ready","status":"False"}],"metrics":null,"server":null,"worker":null,
 "no_vitals":"no server of the project names this node"}],
"metrics_error":null,"truncated":false,"observed_at":"2026-12-13T13:00:00Z","source":{}}`)
	u.check(0, []string{"node", "list"}, "vm-5", "True", "120", "vm-9", "False")
}

// cluster namespaces lists them; cluster tree prints a namespace's tree,
// indented, or every namespace's, and -o json the API's: each pod with its
// IP, each Service with its cluster IP, or None for a headless one, and its
// DNS names with their ports, in the cluster's domain, or cluster.local in
// an older worker's tree, which hasn't it (UI-54).
func TestClusterTree(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(namespacesOp, `{"items":[{"name":"kube-system","managed":false,"phase":"Active","workloads":3,"pods":4,"pods_not_ready":0},
{"name":"shop","managed":true,"namespace_id":"ns-1","phase":"Active","workloads":1,"pods":2,"pods_not_ready":1}],"truncated":false}`)
	u.check(0, []string{"cluster", "namespaces"}, "kube-system  no", "shop         yes")
	shop := `{"namespace":"shop","cluster_domain":"lab.internal","managed":true,"workloads":[{"kind":"Deployment","name":"whoami","ready":2,"desired":2,
"pods":[{"name":"whoami-1","phase":"Running","ready":1,"containers":1,"node":"vm-5","ip":"10.42.0.5"},
{"name":"whoami-2","phase":"Running","ready":1,"containers":1,"node":"vm-6","ip":"10.42.1.5"}],"jobs":[],
"resource":{"id":"r1","name":"whoami"}}],
"services":[{"name":"whoami","type":"ClusterIP","cluster_ip":"10.43.0.9","ports":[{"port":80,"protocol":"TCP","target_port":"8080"}],
"pods":["whoami-1","whoami-2"],"resource":{"id":"r1","name":"whoami"}},
{"name":"whoami-headless","type":"ClusterIP","cluster_ip":"None","ports":[{"port":80,"protocol":"TCP","target_port":"8080"},
{"port":443,"protocol":"TCP","target_port":"https"}],"pods":[]}],
"ingresses":[{"name":"whoami","tls_hosts":["whoami.shop.test","*.apps.shop.test"],"paths":[{"host":"whoami.shop.test","path":"/","service":"whoami","port":"80"},
{"host":"api.apps.shop.test","path":"/v1","service":"api","port":"http"},{"host":"*.shop.test","path":"/","service":"whoami","port":"80"},
{"host":"","path":"/","service":"whoami","port":"80"}]},
{"name":"plain","tls_hosts":[],"paths":[{"host":"plain.shop.test","path":"/","service":"plain","port":"80"},
{"host":"","path":"*","service":"plain","port":"80"}]},
{"name":"older","paths":[{"host":"older.shop.test","path":"/","service":"older","port":"80"}]}],
"objects":[{"kind":"ConfigMap","name":"whoami-config","resource":{"id":"r1","name":"whoami"}}],"standalone":[],"truncated":false}`
	m.json(treeShopOp, shop)
	m.json(treeKubeOp, `{"namespace":"kube-system","managed":false,"workloads":[{"kind":"Deployment","name":"coredns","ready":1,
"desired":1,"pods":[{"name":"coredns-1","phase":"Running","ready":1,"containers":1}],"jobs":[]}],
"services":[{"name":"kube-dns","type":"ClusterIP","cluster_ip":"10.43.0.10","ports":[{"port":53,"protocol":"UDP","target_port":"53"},
{"port":53,"protocol":"TCP","target_port":"53"},{"port":9153,"protocol":"TCP","target_port":"9153"}],"pods":["coredns-1"]},
{"name":"upstream","type":"ExternalName","cluster_ip":"","ports":[],"pods":[]}],"ingresses":[],
"objects":[],"standalone":[],"truncated":false}`)
	u.check(0, []string{"cluster", "tree", "--namespace", "shop"},
		"shop (managed by myLab)\n",
		"  Deployment whoami  2/2  [resource whoami]\n    pod whoami-1  Running  1/1 ready  vm-5  10.42.0.5\n",
		"  Service whoami  ClusterIP 10.43.0.9  80/TCP  [resource whoami]\n    dns whoami.shop.svc.lab.internal:80\n"+
			"    pod whoami-1\n    pod whoami-2\n",
		"  Service whoami-headless  ClusterIP None  80/TCP,443/TCP\n    dns whoami-headless.shop.svc.lab.internal:8080\n"+
			"    dns whoami-headless.shop.svc.lab.internal:443\n",
		// Each rule is the URL that opens it, by the TLS hosts (UI-53); a
		// rule without a host, or with a wildcard one, a default backend,
		// and an older worker's, which doesn't say, are as they are.
		"  Ingress whoami\n    https://whoami.shop.test/ -> whoami:80\n    https://api.apps.shop.test/v1 -> api:http\n"+
			"    *.shop.test/ -> whoami:80\n    / -> whoami:80\n",
		"  Ingress plain\n    http://plain.shop.test/ -> plain:80\n    * -> plain:80\n",
		"  Ingress older\n    older.shop.test/ -> older:80\n",
		"  ConfigMap whoami-config  [resource whoami]\n")
	u.check(0, []string{"cluster", "tree"}, "kube-system (not managed by myLab)\n  Deployment coredns  1/1\n",
		"  Service kube-dns  ClusterIP 10.43.0.10  53/UDP,53/TCP,9153/TCP\n    dns kube-dns.kube-system.svc.cluster.local:53\n"+
			"    dns kube-dns.kube-system.svc.cluster.local:9153\n    pod coredns-1\n",
		"  Service upstream  ExternalName None  \n    dns upstream.kube-system.svc.cluster.local\n", "shop (managed by myLab)")
	u.check(0, []string{"cluster", "tree", "-o", "json"}, `{"items":[{"namespace":"kube-system"`)
}

// pod get prints the pod, its containers with their digests, and its
// events; object get prints the YAML as it comes; cluster watch prints a
// line per snapshot, and stops after --count.
func TestPodObjectAndWatch(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(podOp, `{"namespace":"shop","name":"whoami-1","phase":"Running","node":"vm-5","node_server":{"id":"s5","name":"vm-5"},
"ips":["10.42.0.5"],"containers":[{"name":"whoami","image":"registry:5000/whoami:v1.12.0","image_digest":"sha256:abc",
"state":"running","restarts":0,"last_termination":null}],"init_containers":[],
"events":[{"type":"Normal","reason":"Started","message":"Started container whoami","count":1}],"resource":{"id":"r1","name":"whoami"}}`)
	u.check(0, []string{"pod", "get", "shop/whoami-1"}, "whoami-1", "vm-5", "sha256:abc", "Started container whoami", "whoami")
	u.check(3, []string{"pod", "get", "whoami-1"}, "<namespace>/<pod>")

	m.json(objectOp, `{"namespace":"shop","kind":"Deployment.apps","name":"whoami","yaml":"apiVersion: apps/v1\nkind: Deployment\n"}`)
	u.check(0, []string{"object", "get", "Deployment.apps", "whoami", "--namespace", "shop"})
	if u.out.String() != "apiVersion: apps/v1\nkind: Deployment\n" {
		t.Errorf("object get printed %q", u.out.String())
	}
	u.check(3, []string{"object", "get", "Deployment.apps", "whoami"}, "--namespace is required")

	snapshot := `{"cluster_type":"kubernetes","observed_at":"2026-12-13T13:00:00Z","cluster":{"status":"available",
"health":{"nodes":{"total":2,"ready":2}}},"namespaces":[{"name":"shop","pods":2,"pods_not_ready":1}]}`
	events := "id: 1\nevent: snapshot\ndata: " + strings.ReplaceAll(snapshot, "\n", "") + "\n\n" +
		"id: 2\nevent: snapshot\ndata: " + strings.ReplaceAll(snapshot, "\n", "") + "\n\n"
	m.handle(overviewOp, stream(events, func(r *http.Request) string {
		<-r.Context().Done()
		return ""
	}))
	u.check(0, []string{"cluster", "watch", "--count", "1"},
		"kubernetes available: 2 of 2 nodes ready, 1 namespaces, 2 pods, 1 not ready")
	if n := strings.Count(u.out.String(), "\n"); n != 1 {
		t.Errorf("cluster watch --count 1 printed %d lines: %q", n, u.out.String())
	}

	// A project without a cluster has its servers' workers, which are null
	// without workers.read.
	for want, workers := range map[string]string{
		"bare-metal: 1 of 2 workers connected, 4 cores, memory 1024 of 8192 MiB used": `[{"connected":true},{"connected":false}],
"capacity":{"cpu_cores":4,"memory_total":8589934592,"memory_used":1073741824}`,
		"bare-metal: the workers take workers.read": `null,"capacity":null`,
	} {
		event := "id: 1\nevent: snapshot\ndata: " + strings.ReplaceAll(`{"cluster_type":"bare-metal","observed_at":"2026-12-13T13:00:00Z",
"workers":`+workers+`}`, "\n", "") + "\n\n"
		m.handle(overviewOp, stream(event, func(r *http.Request) string {
			<-r.Context().Done()
			return ""
		}))
		u.check(0, []string{"cluster", "watch", "--count", "1"}, want)
	}
}

// service get prints a service's health and its latest update, with
// Docker's message, which says why a paused update stopped (#245).
func TestServiceGetUpdate(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const id = "y2m1p8demoapp000000000000"
	m.json("GET /projects/"+projectID+"/services", `{"items":[{"id":"`+id+`","name":"demo_app"}],"next_cursor":null}`)
	m.json("GET /projects/"+projectID+"/services/"+id, `{"id":"`+id+`","name":"demo_app","stack":"demo","health":"degraded",
"mode":"replicated","replicas":{"running":1,"desired":2,"completed":0},"image":"registry:5000/whoami:missing","image_digest":null,
"networks":["demo_default"],"update":{"state":"paused","message":"update paused due to failure or early termination of task y2m1p8",
"started_at":"2026-12-23T10:05:00Z","completed_at":null},"updated_at":"2026-12-23T10:05:00Z"}`)
	u.check(0, []string{"service", "get", "demo_app"}, "Health:          degraded\n", "Running:         1\n",
		"Update:          paused\n", "Update message:  update paused due to failure or early termination of task y2m1p8\n")
}
