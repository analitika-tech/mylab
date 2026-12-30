package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// workersNotAllowed is the 403 page's message for a worker's pages, which
// workers.read gives.
const workersNotAllowed = "Seeing workers requires the permission workers.read."

// apiWorker is a worker of a project, as the API shows it.
type apiWorker struct {
	ID string `json:"id"`
	// ServerID and ServerName are the server that it registered for, or
	// nil once the server is deleted.
	ServerID   *string `json:"server_id"`
	ServerName *string `json:"server_name"`
	// InCluster is set for a worker inside the project's connected
	// Kubernetes cluster, which never has a server (K8S-11).
	InCluster     bool   `json:"in_cluster"`
	Status        string `json:"status"`
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	WorkerVersion string `json:"worker_version"`
	// Connected is whether it's connected to the master now, since
	// ConnectedSince.
	Connected       bool       `json:"connected"`
	ConnectedSince  *time.Time `json:"connected_since"`
	LastConnectedAt *time.Time `json:"last_connected_at"`
	RegisteredAt    time.Time  `json:"registered_at"`
	RevokedAt       *time.Time `json:"revoked_at"`
	// RevokedReason is why it was revoked: manual, replaced or
	// server_deleted; nil unless it was.
	RevokedReason *string `json:"revoked_reason"`
	// Facts are what the connected worker says of its host and its Docker
	// engine, nil while it isn't connected.
	Facts *apiFacts `json:"facts"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiFacts are what a connected worker says of its host and its Docker
// engine.
type apiFacts struct {
	// Docker is the engine's state (WRK-08): absent, unreachable or
	// ready; empty from an older worker.
	Docker           apiDockerFacts `json:"docker"`
	EngineVersion    string         `json:"engine_version"`
	DockerCLIVersion string         `json:"docker_cli_version"`
	Swarm            apiSwarmFacts  `json:"swarm"`
	// Kubernetes is the cluster that the worker's credentials reach
	// (K8S-03); its state is empty from an older worker.
	Kubernetes apiKubernetesFacts `json:"kubernetes"`
}

// apiKubernetesFacts are what the worker knows of its Kubernetes cluster:
// its state, absent, unreachable or ready, the node of its server, whether
// it's a control-plane node, the API server's version, and whether the
// worker supports it.
type apiKubernetesFacts struct {
	State            string `json:"state"`
	NodeName         string `json:"node_name"`
	ControlPlane     bool   `json:"control_plane"`
	ServerVersion    string `json:"server_version"`
	VersionSupported bool   `json:"version_supported"`
}

// The states of a worker's Kubernetes.
const (
	kubernetesAbsent      = "absent"
	kubernetesUnreachable = "unreachable"
)

// apiDockerFacts are the state of the host's Docker engine.
type apiDockerFacts struct {
	State string `json:"state"`
}

// The states of a host's Docker engine.
const (
	dockerAbsent      = "absent"
	dockerUnreachable = "unreachable"
)

// apiSwarmFacts are the host's place in a Docker Swarm, as its engine says:
// its state, inactive, pending, active, error or locked, its node, and
// whether it's a manager that's in control.
type apiSwarmFacts struct {
	State            string `json:"state"`
	NodeID           string `json:"node_id"`
	ClusterID        string `json:"cluster_id"`
	IsManager        bool   `json:"is_manager"`
	ControlAvailable bool   `json:"control_available"`
}

// The statuses of a worker.
const (
	workerActive  = "active"
	workerRevoked = "revoked"
)

// connection returns how the worker's connection shows: Revoked, Connected
// or Not connected.
func (w apiWorker) connection() (status, string) {
	switch {
	case w.Status != workerActive:
		return statusInactive, "Revoked"
	case w.Connected:
		return statusSuccess, "Connected"
	}
	return statusWarning, "Not connected"
}

// revokedWhy says why the worker was revoked, or "".
func (w apiWorker) revokedWhy() string {
	if w.RevokedReason == nil {
		return ""
	}
	switch *w.RevokedReason {
	case "manual":
		return "Revoked by hand."
	case "replaced":
		if w.InCluster {
			return "Replaced by a new registration of its pod."
		}
		return "Replaced by a new registration of its server."
	case "server_deleted":
		return "Its server was deleted."
	case "disconnected":
		return "Removed from its connected cluster, by labctl cluster disconnect."
	}
	return ""
}

// cluster says what the worker's host is in the project's cluster: its
// Kubernetes in a Kubernetes project, its swarm in a Swarm one, and in a
// project without a cluster, its Docker.
func (w apiWorker) cluster(p apiProject) string {
	switch {
	case p.isKubernetes():
		return w.kubernetes()
	case !p.hasCluster():
		return w.docker()
	}
	return w.swarm()
}

// engineTerm heads the workers' column of what cluster says of each host
// that isn't in a Kubernetes cluster.
func (p apiProject) engineTerm() string {
	if p.hasCluster() {
		return "Swarm"
	}
	return "Docker"
}

// docker says what the worker reaches of its host's Docker, from its facts;
// "" without facts.
func (w apiWorker) docker() string {
	if w.Facts == nil {
		return ""
	}
	switch w.Facts.Docker.State {
	case dockerAbsent:
		return "No container runtime"
	case dockerUnreachable:
		return "Docker isn't answering"
	}
	return "Engine " + w.Facts.EngineVersion
}

// kubernetes says what the worker reaches of its Kubernetes cluster, from
// its facts; "" without facts.
func (w apiWorker) kubernetes() string {
	if w.Facts == nil {
		return ""
	}
	switch w.Facts.Kubernetes.State {
	case kubernetesAbsent, "":
		return "No credentials"
	case kubernetesUnreachable:
		return "Its API server isn't answering"
	}
	return "Ready"
}

// kubernetesNode names the worker's node, and its role, from its facts.
func (w apiWorker) kubernetesNode() string {
	k := w.Facts.Kubernetes
	if k.NodeName == "" {
		return "No node of its server"
	}
	if k.ControlPlane {
		return "Node " + k.NodeName + ", control plane"
	}
	return "Node " + k.NodeName + ", agent"
}

// kubernetesUnsupported reports whether the worker's cluster's version is
// outside those that it supports.
func (w apiWorker) kubernetesUnsupported() bool {
	return w.Facts != nil && w.Facts.Kubernetes.ServerVersion != "" && !w.Facts.Kubernetes.VersionSupported
}

// swarm says what the worker's host is in its Docker Swarm, from its
// facts: a manager or a worker node, or why it's neither; "" without facts.
func (w apiWorker) swarm() string {
	if w.Facts == nil {
		return ""
	}
	switch w.Facts.Docker.State {
	case dockerAbsent:
		return "No container runtime"
	case dockerUnreachable:
		return "Docker isn't answering"
	}
	sw := w.Facts.Swarm
	switch sw.State {
	case "active":
		if sw.IsManager {
			if !sw.ControlAvailable {
				return "Manager, without control"
			}
			return "Manager"
		}
		return "Worker node"
	case "inactive", "":
		return "Not in a swarm"
	case "pending":
		return "Joining a swarm"
	case "locked":
		return "Swarm locked"
	case "error":
		return "Swarm error"
	}
	return sw.State
}

// name returns the worker's name: its server's, or its host's, once the
// server is deleted.
func (w apiWorker) name() string {
	if w.ServerName != nil {
		return *w.ServerName
	}
	return w.Hostname
}

// workersAPIPath returns the path, in the API, of the project's workers,
// and workerAPIPath that of its worker with workerID.
func workersAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/workers"
}

func workerAPIPath(projectID, workerID string) string {
	return workersAPIPath(projectID) + "/" + url.PathEscape(workerID)
}

// worker returns the project's worker with workerID: a 404
// worker_not_found for one that doesn't exist.
func (c *apiClient) worker(projectID, workerID string) (apiWorker, error) {
	var w apiWorker
	err := c.call(http.MethodGet, workerAPIPath(projectID, workerID), nil, &w)
	return w, err
}

// revokeWorker revokes the project's worker with workerID, whose
// credential then stops working.
func (c *apiClient) revokeWorker(projectID, workerID string) error {
	return c.call(http.MethodDelete, workerAPIPath(projectID, workerID), nil, nil)
}

// workers returns a page of the project's workers that f asks for.
func (c *apiClient) workers(projectID string, f workerFilter) (apiPage[apiWorker], error) {
	q := url.Values{"limit": {strconv.Itoa(workersPageSize)}}
	if f.status != workerStatusAny {
		q.Set("status", f.status)
	}
	if f.serverID != "" {
		q.Set("server_id", f.serverID)
	}
	if f.cursor != "" {
		q.Set("cursor", f.cursor)
	}
	var page apiPage[apiWorker]
	err := c.call(http.MethodGet, workersAPIPath(projectID)+"?"+q.Encode(), nil, &page)
	return page, err
}

// workersPath returns the path of the project's workers, below which are
// their pages; workerPath that of the page of its worker with id,
// vitalsPath that of its vitals panel, which the page polls, and
// revokeWorkerPath that of the form that revokes it.
func (p apiProject) workersPath() string { return projectPath(p.ID) + "/workers" }
func (p apiProject) workerPath(id string) string {
	return p.workersPath() + "/" + url.PathEscape(id)
}

func (p apiProject) vitalsPath(id string) string       { return p.workerPath(id) + "/vitals" }
func (p apiProject) revokeWorkerPath(id string) string { return p.workerPath(id) + "/revoke" }

// workersPageSize is how many workers the list shows at a time.
const workersPageSize = 50

// workerStatusAny is the list's status filter for every worker, revoked
// or not; without a status, the list has the active ones.
const workerStatusAny = "any"

// workerFilter is what the list of workers shows: those with status,
// active, revoked or any, those of the server with serverID, if it's
// set, and the page from cursor.
type workerFilter struct {
	status, serverID, cursor string
}

// workerFilterOf returns the filter of r's query: the active workers,
// unless it asks for revoked ones, or any.
func workerFilterOf(r *http.Request) workerFilter {
	q := r.URL.Query()
	f := workerFilter{status: workerActive, serverID: q.Get("server_id"), cursor: q.Get("cursor")}
	if s := q.Get("status"); s == workerRevoked || s == workerStatusAny {
		f.status = s
	}
	return f
}

// query returns f as the list's query: the status, unless it's active.
func (f workerFilter) query() url.Values {
	q := url.Values{}
	if f.status != workerActive {
		q.Set("status", f.status)
	}
	if f.serverID != "" {
		q.Set("server_id", f.serverID)
	}
	if f.cursor != "" {
		q.Set("cursor", f.cursor)
	}
	return q
}

func (f workerFilter) filtered() bool { return f.status != workerActive || f.serverID != "" }

// workerListView is the list of a project's workers: a page of them, with
// the filters, and the links to the next page and back to the first.
type workerListView struct {
	project apiProject
	filter  workerFilter
	workers []apiWorker
	// next is the API's next_cursor, or "" on the last page.
	next string
	// servers are the project's servers, which the filter lists, if the
	// viewer may read them.
	servers []apiServer
	// canInstall shows Install workers, and canTokens Join tokens.
	canInstall, canTokens bool
}

// path returns the path of the list with f.
func (v workerListView) path(f workerFilter) string {
	if q := f.query(); len(q) > 0 {
		return v.project.workersPath() + "?" + q.Encode()
	}
	return v.project.workersPath()
}

func (v workerListView) nextPath() string {
	f := v.filter
	f.cursor = v.next
	return v.path(f)
}

func (v workerListView) firstPath() string {
	f := v.filter
	f.cursor = ""
	return v.path(f)
}

// statusField and serverField are the filter's selects.
func (v workerListView) statusField() selectField {
	return selectField{id: "status", name: "status", label: "Status", value: v.filter.status, options: []selectOption{
		{value: workerActive, label: "Active"}, {value: workerRevoked, label: "Revoked"}, {value: workerStatusAny, label: "Any"},
	}}
}

func (v workerListView) serverField() selectField {
	f := selectField{id: "server_id", name: "server_id", label: "Server", value: v.filter.serverID,
		options: []selectOption{{value: "", label: "Any"}}}
	for _, srv := range v.servers {
		f.options = append(f.options, selectOption{value: srv.ID, label: srv.Name})
	}
	if v.filter.serverID != "" && !slices.ContainsFunc(v.servers, func(srv apiServer) bool { return srv.ID == v.filter.serverID }) {
		f.options = append(f.options, selectOption{value: v.filter.serverID, label: "A deleted server"})
	}
	return f
}

// empty is what the list says when it has no workers.
func (v workerListView) empty() string {
	if v.filter.filtered() {
		return "No workers match the filters."
	}
	if v.project.isConnected() {
		return "The project has no workers yet: its cluster's admin runs labctl cluster connect, which runs them inside the cluster."
	}
	return "The project has no workers yet. Install them on its servers."
}

// canInstallWorkers reports whether the viewer may start worker-install,
// which needs join_tokens.manage besides playbook_runs.execute.
func canInstallWorkers(perms myPermissions) bool {
	return perms.canInProject("playbook_runs.execute") && perms.canInProject("join_tokens.manage")
}

// workerList serves GET /projects/{id}/workers: a page of the project's
// workers, the active ones unless the query asks for others, with each
// one's server, connection, version and place in the swarm.
func (s *server) workerList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("workers.read") {
		s.notAllowed(w, r, v, workersNotAllowed)
		return
	}
	lv := workerListView{
		project: proj, filter: workerFilterOf(r),
		canInstall: canInstallWorkers(v.perms), canTokens: v.perms.canInProject("join_tokens.manage"),
	}
	page, err := v.api.workers(proj.ID, lv.filter)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.workers = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	if lv.servers, err = s.projectServers(v, proj); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, workerListPage(s.newPage(r, v, "Workers"), lv))
}

// vitalsInterval is how often the workers report their vitals.
func (s *server) vitalsInterval() time.Duration {
	return cmp.Or(s.cfg.VitalsInterval, defaultVitalsInterval)
}

// loadVitals returns the vitals panel of the project's worker with
// workerID, which polls for itself: unavailable on the API's 503
// worker_unavailable, which isn't an error.
func (s *server) loadVitals(v *viewer, proj apiProject, workerID string) (vitalsView, error) {
	vv := vitalsView{id: "vitals-" + workerID, poll: proj.vitalsPath(workerID), interval: s.vitalsInterval()}
	r, err := v.api.vitals(proj.ID, workerID)
	switch {
	case hasCode(err, "worker_unavailable"):
		vv.reason = workerUnavailable
	case err != nil:
		return vitalsView{}, err
	default:
		vv.report = &r
	}
	return vv, nil
}

// workerView is a worker's page.
type workerView struct {
	project apiProject
	worker  apiWorker
	// serverPath is the path of its server's page, or "" when the viewer
	// may not read servers, or it's deleted.
	serverPath string
	// vitals is its vitals panel, which a revoked worker doesn't have.
	vitals *vitalsView
	// alerts are the alerts about it, and about its server, that are
	// pending or firing (UI-44), for holders of alerts.read, or nil.
	alerts *targetAlertsView
	// canRevoke links to the form that revokes it, for a holder of
	// workers.manage, while it's active.
	canRevoke bool
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// showWorker serves GET /projects/{id}/workers/{worker_id}: the worker,
// with its connection and its vitals, which htmx polls for at the
// interval of its reports.
func (s *server) showWorker(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("workers.read") {
		s.notAllowed(w, r, v, workersNotAllowed)
		return
	}
	wk, err := v.api.worker(proj.ID, r.PathValue("worker_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	wv := workerView{project: proj, worker: wk, canRevoke: wk.Status == workerActive && v.perms.canInProject("workers.manage")}
	if wk.ServerID != nil && v.perms.canInProject("servers.read") {
		wv.serverPath = proj.serverPath(*wk.ServerID)
	}
	targets := []alertTarget{{"worker", wk.ID}}
	if wk.ServerID != nil {
		targets = append(targets, alertTarget{"server", *wk.ServerID})
	}
	wv.alerts = s.targetAlerts(r, v, proj, targets...)
	wv.notes = projectNotesAbout(v, "worker", wk.ID, "this worker", wk.Notes)
	p := s.newPage(r, v, wk.name())
	if wk.Status == workerActive {
		vv, err := s.loadVitals(v, proj, wk.ID)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		wv.vitals = &vv
		p.live = true
	}
	s.render(w, r, http.StatusOK, workerPage(p, wv))
}

// workerVitals serves GET /projects/{id}/workers/{worker_id}/vitals, the
// vitals panel of the worker's page, fresh, without its script, which htmx
// polls for.
func (s *server) workerVitals(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("workers.read") {
		s.notAllowed(w, r, v, workersNotAllowed)
		return
	}
	vv, err := s.loadVitals(v, proj, r.PathValue("worker_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, vitalsRegion(vv))
}

// workersManageNotAllowed is the 403 page's message for the form that
// revokes a worker, which workers.manage gives.
const workersManageNotAllowed = "Revoking workers requires the permission workers.manage."

// revokeWorkerForm serves GET /projects/{id}/workers/{worker_id}/revoke:
// the page that asks to confirm, which shows the worker.
func (s *server) revokeWorkerForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("workers.manage") {
		s.notAllowed(w, r, v, workersManageNotAllowed)
		return
	}
	wk, err := v.api.worker(proj.ID, r.PathValue("worker_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, revokeWorkerPage(s.newPage(r, v, "Revoke worker"), proj, wk))
}

// revokeWorker serves POST /projects/{id}/workers/{worker_id}/revoke: it
// revokes the worker, which the master disconnects, and goes back to its
// page.
func (s *server) revokeWorker(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("workers.manage") {
		s.notAllowed(w, r, v, workersManageNotAllowed)
		return
	}
	id := r.PathValue("worker_id")
	if err := v.api.revokeWorker(proj.ID, id); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Worker revoked.",
		message: "The master disconnected it, and its credential no longer works. Install it again to replace it."})
	http.Redirect(w, r, proj.workerPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and workerPath escape the IDs, so the path stays below /projects/ on this site.
}
