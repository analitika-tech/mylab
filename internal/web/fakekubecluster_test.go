package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The ways that fakeKube fails every view of the cluster: no worker with
// Kubernetes credentials connected, and a worker that doesn't answer.
const (
	kubeUnavailable = "unavailable"
	kubeTimeout     = "timeout"
)

// fakeKube is a Kubernetes project's live cluster (K8S-07), as a worker
// with credentials answers its views.
type fakeKube struct {
	fail string
	// version and supported are the API server's version, and whether
	// myLab supports it.
	version   string
	supported bool
	// nodes are its nodes, as the API shows them, without vitals, which
	// the snapshot adds from their workers.
	nodes []map[string]any
	// nodeWorkers are the workers of the nodes, by the nodes' names.
	nodeWorkers  map[string]*fakeWorker
	metricsError any
	// namespaces are its namespaces, in the order of their names, each
	// with its tree.
	namespaces []*fakeKubeNamespace
	// pods are its pods' details, by "namespace/pod".
	pods map[string]map[string]any
	// objects are its objects' YAML, by "namespace/Kind[.group]/name".
	objects map[string]string
	// logs are its pods' lines.
	logs []fakeKubeLog
}

// fakeKubeNamespace is a namespace of a fakeKube: whether myLab manages
// it, and its tree, as the API shows it.
type fakeKubeNamespace struct {
	name    string
	managed bool
	tree    map[string]any
	// broken makes its tree answer 500.
	broken bool
}

// fakeKubeLog is a line of a pod's container's log.
type fakeKubeLog struct {
	pod, container, text string
	previous             bool
}

// json returns ns as the API lists a namespace, with its counts from its
// tree.
func (ns *fakeKubeNamespace) json() map[string]any {
	workloads, pods, notReady := 0, 0, 0
	count := func(list any) {
		for _, p := range list.([]map[string]any) {
			pods++
			if p["phase"] != "Succeeded" && p["ready"].(int) < p["containers"].(int) {
				notReady++
			}
		}
	}
	for _, w := range ns.tree["workloads"].([]map[string]any) {
		workloads++
		count(w["pods"])
	}
	count(ns.tree["standalone"])
	var id any
	if ns.managed {
		id = "ns-id-" + ns.name
	}
	return map[string]any{"name": ns.name, "phase": "Active", "managed": ns.managed, "namespace_id": id, "workloads": workloads,
		"pods": pods, "pods_not_ready": notReady, "labels": map[string]string{}, "created_at": fakeCreated}
}

// kubeRef is a resource's reference, as a tree's objects carry it.
func kubeRef(id, name string) map[string]any { return map[string]any{"id": id, "name": name} }

// kubePodJSON returns a pod of a tree, with its IP, "" before it has one.
func kubePodJSON(name, phase string, ready, containers, restarts int, node, ip string, resource any) map[string]any {
	reason := ""
	if ready < containers {
		reason = phase
	}
	return map[string]any{"name": name, "phase": phase, "reason": reason, "ready": ready, "containers": containers,
		"restarts": restarts, "node": node, "ip": ip, "created_at": fakeCreated, "resource": resource}
}

// withKube gives p, a Kubernetes project, a cluster of two nodes: vm-5, a
// control-plane node, mapped to srv, whose worker is wk, with
// metrics-server's figures; and vm-6, an agent that isn't ready, of no
// server. Its namespaces are shop, which myLab manages, with whoami, a
// Deployment of 2 pods that the resource res deployed, its Service, a
// headless one, and its Ingress, a ConfigMap and a standalone pod, which
// has no IP yet, in a tree with the cluster's DNS domain, lab.internal;
// and kube-system, which it doesn't, with CoreDNS and its Service, in an
// older worker's tree, without the domain.
func (f *fakeAPI) withKube(p *fakeProject, srv *fakeServer, wk *fakeWorker, res *fakeResource) *fakeKube {
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := kubeRef(res.id, res.name)
	k := &fakeKube{
		version: "v1.37.3+k3s1", supported: true, nodeWorkers: map[string]*fakeWorker{"vm-5": wk},
		nodes: []map[string]any{
			{"name": "vm-5", "roles": []string{"control-plane", "etcd"}, "unschedulable": false, "internal_ip": "10.213.0.15",
				"addresses": []map[string]any{{"type": "Hostname", "address": "vm-5"}, {"type": "InternalIP", "address": "10.213.0.15"},
					{"type": "ExternalIP", "address": "203.0.113.15"}},
				"pod_cidrs": []string{"10.42.0.0/24"},
				"conditions": []map[string]any{{"type": "Ready", "status": "True", "reason": "KubeletReady", "message": "kubelet is posting ready status", "last_transition_time": fakeCreated},
					{"type": "EtcdIsVoter", "status": "True", "reason": "MemberNotLearner", "message": "Node is a voting member of the etcd cluster", "last_transition_time": fakeCreated},
					{"type": "DiskPressure", "status": "True", "reason": "KubeletHasDiskPressure", "message": "kubelet has disk pressure", "last_transition_time": fakeCreated}},
				"kubelet_version": "v1.37.3+k3s1", "os_image": "Debian", "container_runtime": "containerd://2.1",
				"capacity": map[string]string{"cpu": "4", "memory": "8Gi"}, "allocatable": map[string]string{}, "taints": []any{},
				"labels": map[string]string{}, "metrics": map[string]any{"cpu_millicores": 250, "memory_bytes": gib(2)},
				"created_at": fakeCreated, "server": map[string]any{"id": srv.id, "name": srv.name},
				"worker": map[string]any{"id": wk.id, "connected": true}, "no_vitals": nil},
			{"name": "vm-6", "roles": []string{}, "unschedulable": true, "internal_ip": "10.213.0.16",
				"conditions":      []map[string]any{{"type": "Ready", "status": "Unknown", "reason": "NodeStatusUnknown", "message": "Kubelet stopped posting node status.", "last_transition_time": fakeCreated}},
				"kubelet_version": "v1.37.3+k3s1", "os_image": "Debian", "container_runtime": "containerd://2.1",
				"capacity": map[string]string{"cpu": "2", "memory": "4Gi"}, "allocatable": map[string]string{}, "taints": []any{},
				"labels": map[string]string{}, "metrics": nil, "created_at": fakeCreated, "server": nil, "worker": nil,
				"no_vitals": "no server of the project names the node"},
		},
		pods: map[string]map[string]any{}, objects: map[string]string{},
	}
	whoamiPods := []map[string]any{
		kubePodJSON("whoami-7c9d-a1", "Running", 1, 1, 0, "vm-5", "10.42.0.12", ref),
		kubePodJSON("whoami-7c9d-b2", "Running", 0, 1, 3, "vm-6", "10.42.1.7", ref),
	}
	whoamiPods[1]["reason"] = "CrashLoopBackOff"
	k.namespaces = []*fakeKubeNamespace{
		{name: "kube-system", tree: map[string]any{
			"namespace": "kube-system", "cluster_domain": nil, "managed": false,
			"workloads": []map[string]any{{"kind": "Deployment", "name": "coredns", "ready": 1, "desired": 1,
				"images": []string{"rancher/mirrored-coredns-coredns:1.12.1"}, "conditions": []any{}, "schedule": nil,
				"pods": []map[string]any{kubePodJSON("coredns-55d-x", "Running", 1, 1, 0, "vm-5", "10.42.0.3", nil)}, "jobs": []any{},
				"created_at": fakeCreated, "resource": nil}},
			"services": []map[string]any{{"name": "kube-dns", "type": "ClusterIP", "cluster_ip": "10.43.0.2",
				"ports": []map[string]any{{"name": "dns", "protocol": "UDP", "port": 53, "target_port": "53", "node_port": nil},
					{"name": "dns-tcp", "protocol": "TCP", "port": 53, "target_port": "53", "node_port": nil},
					{"name": "metrics", "protocol": "TCP", "port": 9153, "target_port": "9153", "node_port": nil}},
				"pods": []string{"coredns-55d-x"}, "ready_endpoints": 1, "created_at": fakeCreated, "resource": nil}},
			"ingresses": []map[string]any{}, "objects": []map[string]any{},
			"standalone": []map[string]any{}, "truncated": false, "unlisted": []string{},
		}},
		{name: "shop", managed: true, tree: map[string]any{
			"namespace": "shop", "cluster_domain": "lab.internal", "managed": true,
			"workloads": []map[string]any{{"kind": "Deployment", "name": "whoami", "ready": 1, "desired": 2,
				"images": []string{"registry:5000/whoami:v1.12.0"}, "conditions": []any{}, "schedule": nil, "pods": whoamiPods,
				"jobs": []any{}, "created_at": fakeCreated, "resource": ref}},
			"services": []map[string]any{{"name": "whoami", "type": "ClusterIP", "cluster_ip": "10.43.0.10",
				"ports": []map[string]any{{"name": nil, "protocol": "TCP", "port": 80, "target_port": "8080", "node_port": nil}},
				"pods":  []string{"whoami-7c9d-a1", "whoami-7c9d-b2"}, "ready_endpoints": 1, "created_at": fakeCreated, "resource": ref},
				{"name": "whoami-headless", "type": "ClusterIP", "cluster_ip": "None",
					"ports": []map[string]any{{"name": nil, "protocol": "TCP", "port": 80, "target_port": "8080", "node_port": nil}},
					"pods":  []string{"whoami-7c9d-a1", "whoami-7c9d-b2"}, "ready_endpoints": 1, "created_at": fakeCreated, "resource": ref}},
			"ingresses": []map[string]any{{"name": "whoami", "class": "traefik", "hosts": []string{"whoami.kube.test"},
				"paths":      []map[string]any{{"host": "whoami.kube.test", "path": "/", "service": "whoami", "port": "80"}},
				"created_at": fakeCreated, "resource": ref}},
			"objects": []map[string]any{{"group": "", "version": "v1", "kind": "ConfigMap", "name": "whoami-config",
				"created_at": fakeCreated, "resource": ref}},
			"standalone": []map[string]any{kubePodJSON("debug", "Pending", 0, 1, 0, "", "", nil)},
			"truncated":  false, "unlisted": []string{"widgets.example.com: forbidden"},
		}},
	}
	digest := "sha256:" + strings.Repeat("ab", 32)
	k.pods["shop/whoami-7c9d-b2"] = map[string]any{
		"namespace": "shop", "name": "whoami-7c9d-b2", "phase": "Running", "reason": nil, "message": nil, "node": "vm-6",
		"node_server": nil, "ips": []string{"10.42.1.7", "fd42:1::7"}, "labels": map[string]string{},
		"conditions": []any{},
		"init_containers": []map[string]any{
			{"name": "setup", "image": "busybox:1.37", "image_digest": nil, "ready": false, "restarts": 0,
				"state": "terminated", "state_reason": "Completed", "started_at": fakeCreated, "last_termination": nil},
			{"name": "proxy", "image": "busybox:1.37", "image_digest": nil, "ready": true, "restarts": 0,
				"state": "running", "state_reason": nil, "started_at": fakeCreated, "last_termination": nil},
		},
		"containers": []map[string]any{
			{"name": "whoami", "image": "registry:5000/whoami:v1.12.0", "image_digest": digest, "ready": false, "restarts": 3,
				"state": "waiting", "state_reason": "CrashLoopBackOff", "started_at": nil,
				"last_termination": map[string]any{"reason": "Error", "exit_code": 2, "finished_at": fakeCreated}},
			{"name": "sidecar", "image": "busybox:1.37", "image_digest": nil, "ready": true, "restarts": 0,
				"state": "running", "state_reason": nil, "started_at": fakeCreated, "last_termination": nil},
		},
		"owners": []map[string]any{{"kind": "ReplicaSet", "name": "whoami-7c9d"}, {"kind": "Deployment", "name": "whoami"}},
		"events": []map[string]any{
			{"type": "Warning", "reason": "BackOff", "message": "Back-off restarting failed container whoami", "count": 5,
				"first": fakeCreated, "last": fakeCreated, "source": "kubelet"},
		},
		"created_at": fakeCreated, "resource": ref, "observed_at": fakeCreated,
		"source": map[string]any{"worker_id": wk.id, "server_id": srv.id, "server_name": srv.name},
	}
	k.pods["kube-system/coredns-55d-x"] = map[string]any{
		"namespace": "kube-system", "name": "coredns-55d-x", "phase": "Running", "reason": nil, "message": nil, "node": "vm-5",
		"node_server": map[string]any{"id": srv.id, "name": srv.name}, "ips": []string{"10.42.0.3"}, "labels": map[string]string{},
		"conditions": []any{}, "init_containers": []map[string]any{},
		"containers": []map[string]any{{"name": "coredns", "image": "rancher/mirrored-coredns-coredns:1.12.1", "image_digest": digest,
			"ready": true, "restarts": 0, "state": "running", "state_reason": nil, "started_at": fakeCreated, "last_termination": nil}},
		"owners":     []map[string]any{{"kind": "ReplicaSet", "name": "coredns-55d"}, {"kind": "Deployment", "name": "coredns"}},
		"events":     []map[string]any{},
		"created_at": fakeCreated, "resource": nil, "observed_at": fakeCreated,
		"source": map[string]any{"worker_id": wk.id, "server_id": srv.id, "server_name": srv.name},
	}
	k.objects["shop/ConfigMap/whoami-config"] = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: whoami-config\n  namespace: shop\n" +
		"  labels:\n    mylab.resource_id: " + res.id + "\ndata:\n  greeting: <hello>\n"
	k.logs = []fakeKubeLog{{pod: "whoami-7c9d-b2", container: "whoami", text: "listening on :8080"},
		{pod: "whoami-7c9d-b2", container: "sidecar", text: "sidecar up"},
		{pod: "whoami-7c9d-a1", container: "whoami", text: "\x1b[32mready\x1b[0m"},
		{pod: "whoami-7c9d-b2", container: "whoami", text: "panic: boom", previous: true}}
	p.kube = k
	return k
}

// namespace returns k's namespace named name, or nil.
func (k *fakeKube) namespace(name string) *fakeKubeNamespace {
	if i := slices.IndexFunc(k.namespaces, func(ns *fakeKubeNamespace) bool { return ns.name == name }); i >= 0 {
		return k.namespaces[i]
	}
	return nil
}

// hasWorkload reports whether k's namespace has the workload of kind, in
// lower case, named name.
func (k *fakeKube) hasWorkload(namespace, kind, name string) (managed, ok bool) {
	ns := k.namespace(namespace)
	if ns == nil {
		return false, false
	}
	for _, w := range ns.tree["workloads"].([]map[string]any) {
		if strings.EqualFold(w["kind"].(string), kind) && w["name"] == name {
			return w["resource"] != nil, true
		}
	}
	return false, false
}

// observed adds when, and by which worker, a view was observed.
func (k *fakeKube) observed(j map[string]any) map[string]any {
	j["observed_at"] = fakeCreated
	j["source"] = map[string]any{"worker_id": "wrk-k8s", "server_id": "srv-k8s", "server_name": "vm-5"}
	return j
}

// health returns k's health, as GET …/cluster answers it.
func (k *fakeKube) health() map[string]any {
	ready, total := 0, len(k.nodes)
	for _, n := range k.nodes {
		if n["conditions"].([]map[string]any)[0]["status"] == "True" {
			ready++
		}
	}
	return k.observed(map[string]any{
		"cluster_type": "kubernetes", "server_version": k.version, "version_supported": k.supported,
		"ready": map[string]any{"ok": true, "message": nil},
		"nodes": map[string]any{"total": total, "ready": ready, "not_ready": 0, "unknown": total - ready, "memory_pressure": 0,
			"disk_pressure": 0, "pid_pressure": 0, "unschedulable": 1},
		"control_plane": []map[string]any{{"name": "vm-5", "ready": "True", "roles": []string{"control-plane", "etcd"},
			"kubelet_version": "v1.37.3+k3s1", "etcd": map[string]any{"ok": true, "message": nil}}},
		"etcd":  map[string]any{"ok": false, "message": "etcd: a member is unhealthy"},
		"error": nil,
	})
}

// namespacesJSON returns k's namespaces, as the API lists them.
func (k *fakeKube) namespacesJSON() []map[string]any {
	items := []map[string]any{}
	for _, ns := range k.namespaces {
		items = append(items, ns.json())
	}
	return items
}

// kubePermission returns the permission of a Kubernetes view below
// /projects/{id}/, by its method and its rest, or "".
func kubePermission(method, rest string) string {
	switch {
	case strings.HasSuffix(rest, "/logs") || strings.HasSuffix(rest, "/logs/download"):
		return "logs.read"
	case strings.HasSuffix(rest, "/webhook") && method == http.MethodGet, strings.HasSuffix(rest, "/webhook/token"):
		return "webhooks.manage"
	case (strings.HasSuffix(rest, "/refresh") || strings.HasSuffix(rest, "/restart")) && method == http.MethodPost:
		return "deployments.create"
	case method == http.MethodGet:
		return "monitoring.read"
	}
	return ""
}

// serveKube answers the views of p's Kubernetes cluster, of the user with
// email, rest being cluster, or cluster/ and nodes, namespaces, a
// namespace's tree, a pod, an object, logs, a workload's webhook and
// refresh, each with its permission, from p's fakeKube: a project without
// one has no worker with credentials connected.
func (f *fakeAPI) serveKube(w http.ResponseWriter, r *http.Request, email string, p *fakeProject, rest string) {
	perm := kubePermission(r.Method, rest)
	perms := f.projectPermissionsLocked(email, p)
	switch {
	case perm == "":
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	case !slices.Contains(perms, perm):
		writePermissionDenied(w, perm)
		return
	case strings.HasSuffix(rest, "/webhook/token") && r.Method == http.MethodPost && !slices.Contains(perms, "deployments.create"):
		writePermissionDenied(w, "deployments.create")
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) >= 7 && parts[3] == "workloads" && (parts[6] == "webhook" || parts[6] == "refresh" || parts[6] == "restart") {
		f.serveWorkloadWebhook(w, r, email, p, parts[2], parts[4], parts[5], strings.Join(parts[6:], "/"))
		return
	}
	k := p.kube
	switch {
	case k == nil || k.fail == kubeUnavailable:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"no worker of the project with Kubernetes credentials is connected: run k3s-cluster, or start a control-plane node's worker")
		return
	case k.fail == kubeTimeout:
		writeProblem(w, http.StatusGatewayTimeout, "worker_timeout", "the worker didn't answer within 10 seconds: try again")
		return
	}
	notFound := func() { writeProblem(w, http.StatusNotFound, "not_found", "the cluster has no such object") }
	switch {
	case rest == "cluster":
		writeJSON(w, http.StatusOK, k.health())
	case rest == "cluster/nodes":
		writeJSON(w, http.StatusOK, k.observed(map[string]any{"cluster_type": "kubernetes", "items": k.nodes,
			"metrics_error": k.metricsError, "truncated": false}))
	case rest == "cluster/namespaces":
		writeJSON(w, http.StatusOK, k.observed(map[string]any{"items": k.namespacesJSON(), "truncated": false}))
	case len(parts) == 3 && parts[1] == "namespaces":
		ns := k.namespace(parts[2])
		switch {
		case ns == nil:
			notFound()
		case ns.broken:
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		default:
			writeJSON(w, http.StatusOK, k.observed(ns.tree))
		}
	case len(parts) == 5 && parts[3] == "pods":
		if pod, ok := k.pods[parts[2]+"/"+parts[4]]; ok {
			writeJSON(w, http.StatusOK, pod)
			return
		}
		notFound()
	case len(parts) == 6 && parts[3] == "objects":
		y, ok := k.objects[parts[2]+"/"+parts[4]+"/"+parts[5]]
		if !ok || strings.HasPrefix(parts[4], "Secret") {
			notFound()
			return
		}
		writeJSON(w, http.StatusOK, k.observed(map[string]any{"namespace": parts[2], "kind": parts[4], "name": parts[5], "yaml": y}))
	case len(parts) >= 6 && parts[3] == "pods" && parts[5] == "logs":
		k.serveLogs(w, r, parts[4], len(parts) == 7)
	case len(parts) == 7 && parts[3] == "workloads" && parts[6] == "logs":
		k.serveLogs(w, r, "", false)
	default:
		notFound()
	}
}

// serveLogs answers a pod's logs, live or as a download, or, for pod "",
// a workload's: the lines of the container that the query names, or a 422
// container_required for a pod of several without one, then, live, the
// end unless it follows.
func (k *fakeKube) serveLogs(w http.ResponseWriter, r *http.Request, pod string, download bool) {
	q := r.URL.Query()
	container, previous := q.Get("container"), q.Get("previous") == "true"
	if pod != "" && container == "" {
		writeProblem(w, http.StatusUnprocessableEntity, "container_required", "the pod has several containers: name one",
			fieldProblem{Location: "query.container", Message: "whoami"}, fieldProblem{Location: "query.container", Message: "sidecar"})
		return
	}
	var lines []map[string]any
	for _, l := range k.logs {
		if (pod == "" || l.pod == pod) && (container == "" || l.container == container) && l.previous == previous {
			lines = append(lines, map[string]any{"ts": fakeCreated, "stream": "combined", "pod": l.pod, "container": l.container,
				"text": l.text, "partial": false})
		}
	}
	if download {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+pod+`-`+container+`.log"`)
		for _, l := range lines {
			_, _ = w.Write([]byte(l["pod"].(string) + "/" + l["container"].(string) + " " + l["text"].(string) + "\n"))
		}
		return
	}
	startFakeStream(w)
	if len(lines) > 0 {
		data, _ := json.Marshal(map[string]any{"lines": lines})
		writeFrame(w, "id: 1\nevent: lines\ndata: "+string(data)+"\n\n")
	}
	if q.Get("follow") == "false" {
		data, _ := json.Marshal(map[string]any{"reason": "completed", "error": nil})
		writeFrame(w, "event: end\ndata: "+string(data)+"\n\n")
	}
}

// serveWorkloadWebhook answers the operations of a workload's webhook,
// below …/workloads/{kind}/{name}: GET of webhook, POST and DELETE of
// webhook/token, and POST of refresh, as K8S-09's API does, and of
// restart, as DEP-12's does.
func (f *fakeAPI) serveWorkloadWebhook(w http.ResponseWriter, r *http.Request, email string, p *fakeProject, namespace, kind, name, sub string) {
	key := namespace + "/" + kind + "/" + name
	hook := p.webhook(key)
	managed, inCluster := false, false
	if p.kube != nil && p.kube.fail == "" {
		managed, inCluster = p.kube.hasWorkload(namespace, kind, name)
	}
	refusal := func() bool {
		switch {
		case !inCluster:
			writeProblem(w, http.StatusNotFound, "workload_not_found", "the cluster has no such workload")
		case !managed:
			writeProblem(w, http.StatusUnprocessableEntity, "workload_not_managed", "no resource of the project deployed the workload")
		default:
			return false
		}
		return true
	}
	switch r.Method + " " + sub {
	case "GET webhook":
		var token any
		if hook != nil {
			token = hook.json()
		}
		writeJSON(w, http.StatusOK, map[string]any{"token": token})
	case "POST webhook/token":
		if refusal() {
			return
		}
		h := f.newWebhookLocked(p, key, email)
		h.workload = map[string]any{"namespace": namespace, "kind": kind, "name": name}
		j := h.json()
		j["url"], j["rotated"] = h.url, hook != nil
		writeJSON(w, http.StatusCreated, j)
	case "DELETE webhook/token":
		if hook == nil {
			writeProblem(w, http.StatusNotFound, "webhook_not_found", "the workload has no webhook")
			return
		}
		p.webhooks = slices.DeleteFunc(p.webhooks, func(h *fakeWebhook) bool { return h == hook })
		w.WriteHeader(http.StatusNoContent)
	case "POST refresh", "POST restart":
		done, idem, ok := f.idempotentDeployment(w, r, p)
		switch {
		case !ok:
			return
		case done != nil:
			writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeStarted, "deployment_id": done.id})
			return
		case refusal():
			return
		}
		res := p.resources[0]
		if p.activeResourceDeployment(res) != nil {
			writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeQueued, "deployment_id": nil})
			return
		}
		d := f.newResourceDeploymentLocked(p, res, sub)
		d.workload = map[string]any{"namespace": namespace, "kind": kind, "name": name}
		f.remember(idem, d)
		writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeStarted, "deployment_id": d.id})
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}

// kubeSnapshot returns p's Kubernetes snapshot, for the user with email:
// the cluster's health, nodes, each with its worker's vitals, for a holder
// of workers.read, and namespaces; or, while the cluster fails, its error.
func (f *fakeAPI) kubeSnapshot(email string, p *fakeProject) map[string]any {
	snap := map[string]any{"cluster_type": "kubernetes", "observed_at": fakeCreated, "interval_ms": 5000,
		"nodes": nil, "metrics_error": nil, "namespaces": nil, "workers": nil, "capacity": nil}
	f.addSnapshotWorkers(snap, email, p, true)
	k := p.kube
	if k == nil || k.fail != "" {
		snap["cluster"] = map[string]any{"status": "unavailable", "health": nil,
			"error": map[string]any{"code": "cluster_unavailable", "message": "no worker of the project with Kubernetes credentials is connected"}}
		return snap
	}
	vitals := slices.Contains(f.projectPermissionsLocked(email, p), "workers.read")
	nodes := []map[string]any{}
	for _, n := range k.nodes {
		j := map[string]any{}
		for key, v := range n {
			j[key] = v
		}
		j["vitals"] = nil
		if wk := k.nodeWorkers[n["name"].(string)]; vitals && wk != nil && wk.connected && wk.vitals != nil {
			j["vitals"] = wk.vitals
		}
		nodes = append(nodes, j)
	}
	snap["cluster"] = map[string]any{"status": "available", "error": nil, "health": k.health()}
	snap["nodes"], snap["metrics_error"], snap["namespaces"] = nodes, k.metricsError, k.namespacesJSON()
	return snap
}

// podSessionTarget returns the session of the user with email in the pod's
// container, of a namespace that myLab manages, or answers why there's
// none.
func (k *fakeKube) podSessionTarget(w http.ResponseWriter, email, namespace, pod, container string) (*fakeContainerSession, bool) {
	ns := k.namespace(namespace)
	detail, ok := k.pods[namespace+"/"+pod]
	switch {
	case ns == nil || !ok:
		writeProblem(w, http.StatusNotFound, "not_found", "the cluster has no such pod")
		return nil, false
	case !ns.managed:
		writeProblem(w, http.StatusForbidden, "namespace_not_managed", "the namespace isn't one that myLab manages for the project")
		return nil, false
	}
	containers := detail["containers"].([]map[string]any)
	if container == "" && len(containers) > 1 {
		writeProblem(w, http.StatusUnprocessableEntity, "container_required", "the pod has several containers: name one")
		return nil, false
	}
	if container != "" {
		// A named container may be an init container too (#221).
		containers = slices.Concat(containers, detail["init_containers"].([]map[string]any))
	}
	for _, c := range containers {
		if container != "" && c["name"] != container {
			continue
		}
		if c["state"] != "running" {
			writeProblem(w, http.StatusConflict, "container_not_running", "the container isn't running")
			return nil, false
		}
		return &fakeContainerSession{email: email, pod: map[string]any{"namespace": namespace, "name": pod, "container": c["name"]}}, true
	}
	writeProblem(w, http.StatusNotFound, "container_not_found", "the pod has no container "+strconv.Quote(container))
	return nil, false
}
