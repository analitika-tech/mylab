package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The ways that fakeCluster fails every view, as the API does: no
// manager's worker connected, the cluster's own error, such as Docker's
// without a leader, and a query that times out.
const (
	clusterNoManager = "no_manager"
	clusterDocker    = "docker"
	clusterTimeout   = "timeout"
)

// fakeCluster is a fakeProject's live cluster, as a manager's worker
// answers its views.
type fakeCluster struct {
	nodes    []map[string]any
	services []*fakeService
	// fail makes every view fail, as one of the constants says, or none
	// when it's "".
	fail string
}

// fakeService is a service of a fakeCluster, with its tasks.
type fakeService struct {
	id, name, stack, image, mode, health string
	// imageDigest is the digest that its spec pins, and previousImage
	// and previousDigest its previous spec's, nil without them.
	imageDigest, previousImage, previousDigest any
	running, desired                           int
	update                                     map[string]any
	// updateConfig is its update_config, which a detail shows, or nil.
	updateConfig map[string]any
	tasks        []map[string]any
	// finished are the tasks that only ?history=true adds.
	finished []map[string]any
	// logs are its log lines, oldest first, and logsFail, when it's set,
	// ends a stream of them with that error after its lines.
	logs     []fakeLogLine
	logsFail string
	// logsWarning, when it's set, is a warning's message that a live
	// stream sends after its lines (LOG-03).
	logsWarning string
}

// fakeLogLine is a line of a fakeService's logs.
type fakeLogLine struct {
	ts           time.Time
	stream, text string
}

// json returns s as the API lists a service, or, if detail, shows one.
func (s *fakeService) json(detail bool) map[string]any {
	var stack, update any
	if s.stack != "" {
		stack = s.stack
	}
	if s.update != nil {
		update = s.update
	}
	j := map[string]any{
		"id": s.id, "name": s.name, "stack": stack, "image": s.image, "image_digest": s.imageDigest, "mode": s.mode,
		"replicas": map[string]any{"running": s.running, "desired": s.desired, "completed": 0},
		"update":   update, "created_at": fakeCreated, "updated_at": fakeCreated, "health": s.health,
	}
	if detail {
		j["ports"] = []map[string]any{{"protocol": "tcp", "target_port": 80, "published_port": 8000, "publish_mode": "ingress"}}
		j["networks"] = []string{s.stack + "_default"}
		j["mounts"] = []map[string]any{}
		j["configs"] = []map[string]any{{"name": s.stack + "_greeting_07305a320062", "target": "/greeting.txt"}}
		j["secrets"] = []map[string]any{}
		j["env_names"] = []string{"GREETING"}
		j["command"] = []string{}
		j["args"] = []string{"sh", "-c", "cat /run/secrets/db_password; echo 'hi there'; while true; do date; sleep 1; done"}
		j["constraints"] = []string{"node.role == worker", "node.labels.zone == a-very-long-zone-name-that-has-no-spaces-in-it-at-all"}
		j["labels"] = map[string]string{"com.docker.stack.namespace": s.stack}
		j["resources"] = map[string]any{"limits": nil, "reservations": nil}
		var uc any
		if s.updateConfig != nil {
			uc = s.updateConfig
		}
		j["restart_policy"], j["update_config"], j["version"] = nil, uc, 42
		j["previous_image"], j["previous_image_digest"] = s.previousImage, s.previousDigest
	}
	return j
}

// fakeTask returns a task of a service, in slot, on the node with
// hostname, in state.
func fakeTask(id string, slot int, hostname, state, message, errText string) map[string]any {
	return map[string]any{
		"id": id, "slot": slot, "node_id": "node-" + hostname, "node_hostname": hostname,
		"container_id": "c0ffee" + id + "0123456789abcdef", "desired_state": "running", "state": state, "message": message,
		"error": errText, "exit_code": nil, "created_at": fakeCreated, "updated_at": fakeCreated.Add(time.Minute),
	}
}

// withCluster gives p a cluster of three nodes: vm-1, the leader, mapped
// to srv1, whose worker is connected; vm-2, mapped to srv2, without a
// worker; and vm-3, whose labels name no server of p. Its services are
// hello_web, of the stack hello, 2 of 3 running, mid-update, with a
// running task, a starting one and a finished one, and legacy_cron, of
// legacy, a stack that p hasn't, scaled to zero.
func (f *fakeAPI) withCluster(p *fakeProject, srv1, srv2 *fakeServer, worker *fakeWorker) *fakeCluster {
	f.mu.Lock()
	defer f.mu.Unlock()
	node := func(hostname, role string, leader bool, server *fakeServer, worker *fakeWorker) map[string]any {
		var srv, wk, reach any
		if server != nil {
			srv = map[string]any{"id": server.id, "name": server.name}
		}
		if worker != nil {
			wk = map[string]any{"id": worker.id, "connected": true}
		}
		if role == "manager" {
			reach = "reachable"
		}
		return map[string]any{
			"id": "node-" + hostname, "hostname": hostname, "role": role, "availability": "active", "state": "ready",
			"message": "", "address": "10.0.0.1", "engine_version": "29.10.1", "platform": map[string]any{"os": "linux", "arch": "arm64"},
			"resources": map[string]any{"nano_cpus": 2000000000, "memory_bytes": 4 << 30}, "labels": map[string]string{},
			"leader": leader, "reachability": reach, "created_at": fakeCreated, "updated_at": fakeCreated, "server": srv, "worker": wk,
		}
	}
	c := &fakeCluster{
		nodes: []map[string]any{
			node("vm-1", "manager", true, srv1, worker), node("vm-2", "worker", false, srv2, nil), node("vm-3", "worker", false, nil, nil),
		},
		services: []*fakeService{
			{
				id: "svc1hello0000000000000000", name: "hello_web", stack: "hello", image: "registry:5000/whoami:latest",
				mode: "replicated", health: "degraded", running: 2, desired: 3,
				update: map[string]any{"state": "updating", "message": "update in progress", "started_at": fakeCreated, "completed_at": nil},
				tasks: []map[string]any{
					fakeTask("task1", 1, "vm-1", "running", "started", ""),
					fakeTask("task2", 2, "vm-2", "running", "started", ""),
					fakeTask("task3", 3, "vm-3", "starting", "starting", ""),
				},
				finished: []map[string]any{fakeTask("task0", 1, "vm-1", "failed", "task: non-zero exit (1)", "exit <1>")},
			},
			{id: "svc2legacy000000000000000", name: "legacy_cron", stack: "legacy", image: "busybox", mode: "replicated", health: "scaled_to_zero"},
		},
	}
	p.cluster = c
	return c
}

// observed is the part of every view that says when, and from where, it
// was observed.
func (c *fakeCluster) observed(j map[string]any) map[string]any {
	j["observed_at"] = fakeCreated
	j["source"] = map[string]any{"worker_id": "wrk-manager", "server_id": "srv-manager", "server_name": "vm-1"}
	return j
}

// list returns items as the API's one live read of a list.
func (c *fakeCluster) list(items []map[string]any) map[string]any {
	if items == nil {
		items = []map[string]any{}
	}
	return c.observed(map[string]any{"items": items, "next_cursor": nil, "truncated": false})
}

// serveMonitoring answers the views of the live cluster of the project
// with projectID, of the user with email, rest being cluster,
// cluster/nodes, cluster/stacks, services, services/{id} or
// services/{id}/tasks, each with monitoring.read, from p's fakeCluster: a
// project without one has no manager's worker connected.
func (f *fakeAPI) serveMonitoring(w http.ResponseWriter, r *http.Request, email, projectID, rest string) {
	if p := f.visibleProjectLocked(email, projectID); p != nil && p.clusterType == clusterKubernetes {
		f.serveKube(w, r, email, p, rest)
		return
	}
	if r.Method != http.MethodGet {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	perm := "monitoring.read"
	if strings.HasSuffix(rest, "/logs") || strings.HasSuffix(rest, "/logs/download") {
		perm = "logs.read"
	}
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	}
	c := p.cluster
	switch {
	case c == nil || c.fail == clusterNoManager:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"no worker of a manager of the project's cluster is connected, with control available: start the worker of a server whose cluster role is manager")
		return
	case c.fail == clusterDocker:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"the cluster can't answer: rpc error: code = Unknown desc = The swarm does not have a leader")
		return
	case c.fail == clusterTimeout:
		writeProblem(w, http.StatusGatewayTimeout, "worker_timeout", "the manager's worker didn't answer within the query's timeout: try again")
		return
	}
	switch rest {
	case "cluster":
		writeJSON(w, http.StatusOK, c.observed(map[string]any{
			"cluster_id": "cluster-1", "created_at": fakeCreated,
			"nodes":    map[string]any{"total": 3, "ready": 3, "down": 0, "disconnected": 0, "unknown": 0},
			"managers": map[string]any{"total": 1, "reachable": 1, "unreachable": 0},
			"leader":   map[string]any{"node_id": "node-vm-1", "hostname": "vm-1"}, "quorum": true, "error": nil,
		}))
	case "cluster/nodes":
		writeJSON(w, http.StatusOK, c.list(c.nodes))
	case "cluster/stacks":
		var items []map[string]any
		for _, s := range c.services {
			var def any
			if i := slices.IndexFunc(p.stacks, func(st *fakeStack) bool { return st.name == s.stack }); i >= 0 {
				def = map[string]any{"id": p.stacks[i].id, "name": s.stack}
			}
			items = append(items, map[string]any{
				"name": s.stack, "services": 1, "networks": 1, "configs": 0, "secrets": 0,
				"replicas": map[string]any{"running": s.running, "desired": s.desired}, "definition": def, "health": s.health,
			})
		}
		writeJSON(w, http.StatusOK, c.list(items))
	case "services":
		var items []map[string]any
		for _, s := range c.services {
			if stack := r.URL.Query().Get("stack"); stack == "" || s.stack == stack {
				items = append(items, s.json(false))
			}
		}
		writeJSON(w, http.StatusOK, c.list(items))
	default:
		id, sub, _ := strings.Cut(strings.TrimPrefix(rest, "services/"), "/")
		i := slices.IndexFunc(c.services, func(s *fakeService) bool { return s.id == id })
		switch {
		case i >= 0 && (sub == "logs" || sub == "logs/download"):
			c.services[i].serveLogs(w, r, sub == "logs/download")
		case i < 0 || sub != "" && sub != "tasks":
			writeProblem(w, http.StatusNotFound, "service_not_found", "the cluster has no service with the ID")
		case sub == "":
			writeJSON(w, http.StatusOK, c.observed(c.services[i].json(true)))
		case r.URL.Query().Get("history") == "true":
			writeJSON(w, http.StatusOK, c.list(append(slices.Clone(c.services[i].tasks), c.services[i].finished...)))
		default:
			writeJSON(w, http.StatusOK, c.list(c.services[i].tasks))
		}
	}
}

// serveOverview answers GET /projects/{id}/monitoring, the overview's
// stream, of the user with email, with monitoring.read: one snapshot of
// p's cluster and workers, as the API builds it, then the stream's end.
// The cluster's sections are null while it fails, and the workers and the
// capacity for a user without workers.read. A project without a cluster
// has the workers and the capacity alone (P44), and one with a cluster its
// database servers' workers apart (RES-09).
func (f *fakeAPI) serveOverview(w http.ResponseWriter, email, projectID string) {
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), "monitoring.read"):
		writePermissionDenied(w, "monitoring.read")
		return
	}
	if p.clusterType == clusterKubernetes {
		data, _ := json.Marshal(f.kubeSnapshot(email, p))
		startFakeStream(w)
		writeFrame(w, "id: 1\nevent: snapshot\ndata: "+string(data)+"\n\n")
		return
	}
	snap := map[string]any{
		"cluster_type": p.clusterType, "observed_at": fakeCreated, "interval_ms": 5000, "services": nil, "stacks": nil, "attention": nil,
		"attention_total": nil, "workers": nil, "capacity": nil,
	}
	c := p.cluster
	hasCluster := p.clusterType != typeBareMetal && p.clusterType != typeDatabase
	if !hasCluster {
		for _, k := range []string{"services", "stacks", "attention", "attention_total"} {
			delete(snap, k)
		}
	} else if c == nil || c.fail != "" {
		snap["cluster"] = map[string]any{"status": "unavailable", "health": nil,
			"error": map[string]any{"code": "cluster_unavailable", "message": "no worker of a manager of the project's cluster is connected"}}
	} else {
		services, stacks, attention := map[string]int{}, map[string]int{}, []map[string]any{}
		for _, s := range c.services {
			services[s.health]++
			stacks[s.health]++
			if s.health == "down" || s.health == "degraded" {
				a := s.json(false)
				attention = append(attention, map[string]any{"id": a["id"], "name": a["name"], "stack": a["stack"], "health": a["health"], "update": a["update"]})
			}
		}
		snap["cluster"] = map[string]any{"status": "available", "error": nil, "health": map[string]any{
			"cluster_id": "cluster-1", "created_at": fakeCreated,
			"nodes":    map[string]any{"total": 3, "ready": 3, "down": 0, "disconnected": 0, "unknown": 0},
			"managers": map[string]any{"total": 1, "reachable": 1, "unreachable": 0},
			"leader":   map[string]any{"node_id": "node-vm-1", "hostname": "vm-1"}, "quorum": true, "error": nil,
		}}
		snap["services"], snap["stacks"], snap["attention"], snap["attention_total"] = services, stacks, attention, len(attention)
	}
	f.addSnapshotWorkers(snap, email, p, hasCluster)
	data, _ := json.Marshal(snap)
	startFakeStream(w)
	writeFrame(w, "id: 1\nevent: snapshot\ndata: "+string(data)+"\n\n")
}

// serveLogs answers GET …/services/{id}/logs, live, or its download, of s,
// as the API does: its latest lines, filtered by stream and tail, then,
// live, the end, completed unless it doesn't follow, or s.logsFail's
// error; or, as a download, each line as "<ts> <stream> <task_id> <text>".
func (s *fakeService) serveLogs(w http.ResponseWriter, r *http.Request, download bool) {
	q := r.URL.Query()
	var lines []fakeLogLine
	for _, l := range s.logs {
		if len(q["stream"]) == 0 || slices.Contains(q["stream"], l.stream) {
			lines = append(lines, l)
		}
	}
	tail, err := strconv.Atoi(q.Get("tail"))
	switch {
	case q.Get("tail") == "" && !download:
		tail = 200
	case q.Get("tail") == "":
		tail = len(lines)
	case err != nil || tail < 0 || !download && tail > 10000:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the tail is out of range",
			fieldProblem{Location: "query.tail", Message: "must be from 0 to 10000"})
		return
	}
	lines = lines[max(0, len(lines)-tail):]
	if download {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+s.name+`-20260314T092600Z.log"`)
		for _, l := range lines {
			_, _ = w.Write([]byte(l.ts.UTC().Format(time.RFC3339Nano) + " " + l.stream + " task1 " + l.text + "\n"))
		}
		return
	}
	startFakeStream(w)
	for i := 0; i < len(lines); i += 2 {
		var batch []map[string]any
		for _, l := range lines[i:min(i+2, len(lines))] {
			batch = append(batch, map[string]any{"ts": l.ts, "stream": l.stream, "task_id": "task1aaaaaaaaaaaaaaaaaaaaa",
				"node_id": "node-vm-1", "text": l.text, "partial": false})
		}
		data, _ := json.Marshal(map[string]any{"lines": batch})
		writeFrame(w, "id: "+batch[len(batch)-1]["ts"].(time.Time).Format(time.RFC3339Nano)+"\nevent: lines\ndata: "+string(data)+"\n\n")
	}
	if s.logsWarning != "" {
		data, _ := json.Marshal(map[string]any{"node_id": "node2aaaaaaaaaaaaaaaaaaaa", "node_hostname": "vm-2",
			"task_ids": []string{"task2aaaaaaaaaaaaaaaaaaaa"}, "reason": "timed_out", "message": s.logsWarning,
			"recovered": false})
		writeFrame(w, "event: warning\ndata: "+string(data)+"\n\n")
	}
	var end map[string]any
	switch {
	case s.logsFail != "":
		end = map[string]any{"reason": "error", "error": map[string]any{"code": "docker_error", "message": s.logsFail}}
	case q.Get("follow") == "false":
		end = map[string]any{"reason": "completed", "error": nil}
	default:
		return
	}
	data, _ := json.Marshal(end)
	writeFrame(w, "event: end\ndata: "+string(data)+"\n\n")
}

// addSnapshotWorkers adds to snap p's workers, with their vitals, and their
// capacity, for a user with workers.read, the database servers' workers
// apart when the project has a cluster (RES-09).
func (f *fakeAPI) addSnapshotWorkers(snap map[string]any, email string, p *fakeProject, hasCluster bool) {
	if !slices.Contains(f.projectPermissionsLocked(email, p), "workers.read") {
		return
	}
	workers, databases := []map[string]any{}, []map[string]any{}
	var cores int
	var total, used uint64
	for _, wk := range p.workers {
		var srv, vitals any
		if wk.server != nil {
			srv = map[string]any{"id": wk.server.id, "name": wk.server.name}
		}
		if wk.connected && wk.vitals != nil {
			vitals = wk.vitals
		}
		item := map[string]any{"id": wk.id, "server": srv, "connected": wk.connected, "vitals": vitals}
		if hasCluster && wk.server != nil && wk.server.clusterRole == clusterRoleDatabase {
			databases = append(databases, item)
			continue
		}
		if vitals != nil {
			cores += 4
			total, used = total+gib(8), used+gib(3.1)
		}
		workers = append(workers, item)
	}
	snap["workers"] = workers
	if hasCluster {
		snap["database_workers"] = databases
	}
	snap["capacity"] = map[string]any{"cpu_cores": cores, "memory_total": total, "memory_used": used}
}
