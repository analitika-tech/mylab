package web

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// fakeWorker is a worker of a fakeProject.
type fakeWorker struct {
	id, hostname string
	// server is the server that it registered for, or nil once it's
	// deleted.
	server *fakeServer
	// revoked is when it was revoked, or zero while it's active.
	revoked   time.Time
	connected bool
	// vitals is its latest report, as the API shows it, or nil while it's
	// unavailable: not connected, or not reported yet.
	vitals map[string]any
	// manager makes its host a swarm manager, in control; otherwise it's
	// a worker node.
	manager bool
	// reason is why it was revoked: manual, replaced or server_deleted.
	reason string
	// noDocker makes its host one without Docker (WRK-08): its facts say
	// absent, without an engine or a swarm.
	noDocker bool
	// kubernetes, when set, is its facts' Kubernetes part (K8S-03).
	kubernetes map[string]any
	// inCluster makes it a worker inside a connected cluster, without a
	// server (K8S-11).
	inCluster bool
}

// json returns w as the API shows a worker.
func (w *fakeWorker) json() map[string]any {
	var serverID, serverName, since, revokedAt, reason any
	if w.server != nil {
		serverID, serverName = w.server.id, w.server.name
	}
	status := workerActive
	if !w.revoked.IsZero() {
		status, revokedAt, reason = workerRevoked, w.revoked, cmp.Or(w.reason, "manual")
	}
	var facts any
	switch {
	case w.connected && w.noDocker:
		since = fakeCreated.Add(time.Hour)
		facts = map[string]any{
			"hostname": w.hostname, "os": "linux", "arch": "amd64", "machine_id": strings.Repeat("ab", 32),
			"docker": map[string]any{"state": "absent"}, "engine_id": "", "engine_version": "", "docker_cli_version": "",
			"swarm": map[string]any{"state": "", "node_id": "", "cluster_id": "", "is_manager": false, "control_available": false},
		}
	case w.connected:
		since = fakeCreated.Add(time.Hour)
		facts = map[string]any{
			"hostname": w.hostname, "os": "linux", "arch": "amd64", "machine_id": strings.Repeat("cd", 32),
			"docker": map[string]any{"state": "ready"}, "engine_id": "engine-" + w.id,
			"engine_version": "29.1.2", "docker_cli_version": "29.1.1",
			"swarm": map[string]any{
				"state": "active", "node_id": "node-" + w.id, "cluster_id": "cluster-1", "is_manager": w.manager,
				"control_available": w.manager,
			},
		}
	}
	if f, ok := facts.(map[string]any); ok && w.kubernetes != nil {
		f["kubernetes"] = w.kubernetes
	}
	return map[string]any{
		"id": w.id, "server_id": serverID, "server_name": serverName, "status": status, "hostname": w.hostname,
		"os": "linux", "arch": "amd64", "worker_version": "0.1.0", "engine_id": nil, "machine_id": nil, "registered_at": fakeCreated,
		"last_connected_at": fakeCreated.Add(time.Hour), "revoked_at": revokedAt, "revoked_reason": reason,
		"connected": w.connected, "connected_since": since, "facts": facts, "in_cluster": w.inCluster,
	}
}

// addClusterWorker adds to p a worker of its connected cluster's pod,
// without a server, connected unless it's a pod still starting, and
// returns it (K8S-11).
func (f *fakeAPI) addClusterWorker(p *fakeProject, pod string, connected bool) *fakeWorker {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	w := &fakeWorker{id: fmt.Sprintf("wrk-%04d", f.nextID), hostname: pod, connected: connected, noDocker: true,
		inCluster: true, kubernetes: map[string]any{"state": "ready", "node_name": "", "control_plane": false,
			"server_version": "v1.36.2", "version_supported": true, "in_cluster": true}}
	p.workers = append(p.workers, w)
	return w
}

// addWorker adds to p a worker of srv, connected, with vitals, if they
// aren't nil, and returns it.
func (f *fakeAPI) addWorker(p *fakeProject, srv *fakeServer, vitals map[string]any) *fakeWorker {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	w := &fakeWorker{id: fmt.Sprintf("wrk-%04d", f.nextID), hostname: srv.name + ".lab", server: srv, connected: true, vitals: vitals}
	p.workers = append(p.workers, w)
	return w
}

// setVitals sets w's latest report: nil makes it unavailable.
func (f *fakeAPI) setVitals(w *fakeWorker, vitals map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.vitals = vitals
}

// fakeVitals returns a complete report, as the API shows the vitals, that
// the master got age ago, collected at at: a host of 4 cores at percent,
// whose memory is 39 % used, and whose root filesystem is used, of 64 GiB.
func fakeVitals(at time.Time, age time.Duration, percent float64, rootUsed uint64) map[string]any {
	return map[string]any{
		"received_at": at, "age_ms": age.Milliseconds(), "collected_at": at, "uptime_seconds": 90000,
		"cpu":    map[string]any{"cores": 4, "percent": percent, "load1": 0.5, "load5": 0.25, "load15": 0.125},
		"memory": map[string]any{"total": gib(8), "used": gib(3.1), "available": gib(4.9)},
		"swap":   map[string]any{"total": 0, "used": 0},
		"filesystems": []map[string]any{
			{"path": "/", "total": gib(64), "used": rootUsed, "free": gib(64) - rootUsed},
			{"path": "/var/lib/docker", "total": gib(64), "used": rootUsed, "free": gib(64) - rootUsed},
		},
		"network":    map[string]any{"rx_bytes_per_sec": 1536, "tx_bytes_per_sec": 512},
		"containers": map[string]any{"running": 3, "total": 5},
		"errors":     []map[string]any{},
	}
}

// fakeDisks are a newer worker's filesystems (#204): the root's, on
// /dev/sda1, with rootUsed of its 64 GiB, which holds Docker's data root
// when docker is set; and a data disk's at /srv/e2e-data, on /dev/loop0,
// with dataUsed of its 400 GiB.
func fakeDisks(rootUsed, dataUsed uint64, docker bool) []map[string]any {
	return []map[string]any{
		{"path": "/", "total": gib(64), "used": rootUsed, "free": gib(64) - rootUsed, "device": "/dev/sda1", "type": "ext4",
			"docker_data_root": docker},
		{"path": "/srv/e2e-data", "total": gib(400), "used": dataUsed, "free": gib(400) - dataUsed, "device": "/dev/loop0",
			"type": "ext4", "docker_data_root": false},
	}
}

// serveWorkers answers the operations of the workers of the project with
// projectID, of the user with email, below /projects/{id}/workers: GET of
// the list, filtered by status and server_id, a page at a time; GET of a
// worker, and of its vitals, which is a 503 worker_unavailable while it
// has none; and DELETE, which revokes it, and disconnects it. As the API
// does, it checks first that the user sees the project, then
// workers.read, or workers.manage to revoke.
func (f *fakeAPI) serveWorkers(w http.ResponseWriter, r *http.Request, email, projectID, rest string) {
	id, sub, _ := strings.Cut(rest, "/")
	perm := "workers.read"
	switch {
	case r.Method == http.MethodGet && (sub == "" || sub == "vitals" && id != ""):
	case r.Method == http.MethodDelete && id != "" && sub == "":
		perm = "workers.manage"
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	}
	if id == "" {
		q := r.URL.Query()
		if s := q.Get("status"); s != "" && s != workerActive && s != workerRevoked {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "query.status", Message: "isn't a status"})
			return
		}
		var items []map[string]any
		for _, wk := range p.workers {
			j := wk.json()
			if s := q.Get("status"); s != "" && j["status"] != s ||
				q.Get("server_id") != "" && (wk.server == nil || wk.server.id != q.Get("server_id")) {
				continue
			}
			items = append(items, j)
		}
		writePage(w, r, items)
		return
	}
	i := slices.IndexFunc(p.workers, func(wk *fakeWorker) bool { return wk.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "worker_not_found", "the worker doesn't exist")
		return
	}
	wk := p.workers[i]
	switch {
	case r.Method == http.MethodDelete:
		if wk.revoked.IsZero() {
			wk.revoked, wk.connected, wk.vitals = fakeCreated.Add(2*time.Hour), false, nil
		}
		w.WriteHeader(http.StatusNoContent)
	case sub == "":
		writeJSON(w, http.StatusOK, wk.json())
	case wk.vitals == nil || !wk.connected || !wk.revoked.IsZero():
		writeProblem(w, http.StatusServiceUnavailable, "worker_unavailable",
			"the worker isn't connected, or hasn't reported its vitals yet")
	default:
		writeJSON(w, http.StatusOK, wk.vitals)
	}
}

// fakeBinaries are the fake's worker binaries, by platform.
var fakeBinaries = map[string]string{
	"linux/amd64": "\x7fELF fake mylab-worker for linux/amd64",
	"linux/arm64": "\x7fELF fake mylab-worker for linux/arm64",
}

// fakeBinary returns the fake's worker binary for os and arch, and its
// SHA-256, in hex, and fakeBinaryOf the binary of platform, os/arch, from
// the table, so that nothing of a request is written back, or false for a
// platform that it has none for.
func fakeBinary(os, arch string) ([]byte, string) {
	b, _ := fakeBinaryOf(os + "/" + arch)
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

func fakeBinaryOf(platform string) ([]byte, bool) {
	for p, b := range fakeBinaries {
		if p == platform {
			return []byte(b), true
		}
	}
	return nil, false
}

// serveWorkerDownload answers GET /worker/downloads/{os}/{arch}, the
// worker's binary, with its checksum in X-Checksum-Sha256, and its
// /sha256, the checksum's line, for linux/amd64 and linux/arm64, as the
// API does; a 404 platform_unsupported for others, and a 503
// worker_binaries_unavailable when the fake has noBinaries.
func (f *fakeAPI) serveWorkerDownload(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if r.Method != http.MethodGet || len(parts) < 2 || len(parts) > 3 || len(parts) == 3 && parts[2] != "sha256" {
		writeProblem(w, http.StatusNotFound, "not_found", "the path doesn't exist")
		return
	}
	b, ok := fakeBinaryOf(parts[0] + "/" + parts[1])
	switch {
	case !ok:
		writeProblem(w, http.StatusNotFound, "platform_unsupported", "the master has no worker for the platform")
		return
	case f.noBinaries:
		writeProblem(w, http.StatusServiceUnavailable, "worker_binaries_unavailable", "the master's worker binaries are unavailable")
		return
	}
	sum := sha256.Sum256(b)
	if len(parts) == 3 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  mylab-worker\n"))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Checksum-Sha256", hex.EncodeToString(sum[:]))
	_, _ = w.Write(b)
}
