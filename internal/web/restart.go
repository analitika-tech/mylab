package web

import (
	"fmt"
	"net/http"
	"net/url"
)

// The restarts of a Swarm service and of a Kubernetes workload (DEP-12),
// from their drawers: a page that says what a restart does, and its form,
// which posts once, with an idempotency key, and goes to the restart's
// deployment.

// The 403 pages' messages of the restarts.
const (
	restartNotAllowed         = "Restarting a service requires the permission deployments.create."
	workloadRestartNotAllowed = "Restarting a workload requires the permission deployments.create."
)

// apiUpdateConfig is a service's update_config: how Swarm replaces its
// tasks.
type apiUpdateConfig struct {
	Parallelism int    `json:"parallelism"`
	Delay       string `json:"delay"`
	Order       string `json:"order"`
}

// restartService restarts the service, by its name, with the idempotency
// key: its tasks start again.
func (c *apiClient) restartService(projectID, service, key string) (apiRefreshResult, error) {
	var out apiRefreshResult
	path := monitoringAPIPath(projectID, "services/"+url.PathEscape(service)+"/restart")
	err := c.callWith(http.MethodPost, path, http.Header{"Idempotency-Key": {key}}, nil, &out)
	return out, err
}

// restartWorkload restarts the workload, with the idempotency key: its pods
// start again.
func (c *apiClient) restartWorkload(projectID, namespace, kind, name, key string) (apiRefreshResult, error) {
	var out apiRefreshResult
	err := c.callWith(http.MethodPost, workloadAPIPath(projectID, namespace, kind, name, "restart"),
		http.Header{"Idempotency-Key": {key}}, nil, &out)
	return out, err
}

// restartPath returns the path of a service's Restart page.
func (p apiProject) restartPath(serviceID string) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(serviceID) + "/restart"
}

// restartPath returns the path of the workload's Restart page.
func (d workloadDrawer) restartPath() string { return d.path() + "/restart" }

// restartable reports whether the service runs tasks that a restart starts
// again: not a job, whose tasks run once, nor a replicated service scaled
// to 0. A global service restarts node by node.
func (s apiClusterService) restartable() bool {
	switch s.Mode {
	case "global":
		return true
	case "replicated":
		return s.Replicas.Desired > 0
	}
	return false
}

// restartable reports whether a restart may start the workload's pods
// again: a resource's Deployment or StatefulSet with replicas, or its
// DaemonSet.
func (w apiKubeWorkload) restartable() bool {
	return w.refreshable() && (w.Kind == "DaemonSet" || w.Desired > 0)
}

// updateText says how Swarm replaces the service's tasks, as its
// update_config says, or its defaults without one.
func (d apiServiceDetail) updateText() string {
	order, parallelism, delay := "stop-first", 1, "0s"
	if c := d.UpdateConfig; c != nil {
		if c.Order != "" {
			order = c.Order
		}
		parallelism = c.Parallelism
		if c.Delay != "" {
			delay = c.Delay
		}
	}
	n := fmt.Sprintf("%d at a time", parallelism)
	if parallelism == 0 {
		n = "all at once"
	}
	return fmt.Sprintf("Order %s, %s, delay %s", order, n, delay)
}

// restartView is a service's Restart page: the service, the form's
// idempotency key, and why its post failed.
type restartView struct {
	project apiProject
	drawer  serviceDrawer
	key     string
	notice  *alert
}

// restartForm serves GET /projects/{id}/services/{service_id}/restart: the
// page that says what a restart does.
func (s *server) restartForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, restartNotAllowed)
		return
	}
	d, ok := s.drawerOf(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, restartPage(s.newPage(r, v, "Restart service"),
		restartView{project: proj, drawer: d, key: newIdempotencyKey()}))
}

// restartService serves POST /projects/{id}/services/{service_id}/restart:
// it restarts the service, with the form's idempotency key, and goes to
// the restart's deployment, or, when it waits for its stack's active
// deployment, back to the drawer, with a flash that says so.
func (s *server) restartService(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, restartNotAllowed)
		return
	}
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	d, ok := s.drawerOf(w, r, v, proj)
	if !ok {
		return
	}
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	res, err := v.api.restartService(proj.ID, d.detail.Name, key)
	switch {
	case err == nil && res.Outcome == outcomeStarted && res.DeploymentID != nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Restart started.", message: "Restart " + d.detail.Name + "."})
		http.Redirect(w, r, proj.deploymentPath(*res.DeploymentID), http.StatusSeeOther) //nolint:gosec // G710: deploymentPath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeInfo, title: "Restart queued.",
			message: "It waits for the stack's active deployment to end, then starts, and the stack's deployments list it."})
		http.Redirect(w, r, proj.servicePath(d.id, false), http.StatusSeeOther) //nolint:gosec // G710: servicePath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !hasCode(err, "service_not_found") && !hasCode(err, "nothing_to_restart"):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = "Not restarted."
	s.render(w, r, status, restartPage(s.newPage(r, v, "Restart service"),
		restartView{project: proj, drawer: d, key: key, notice: &a}))
}

// workloadRestartView is a workload's Restart page: the workload, the
// form's idempotency key, and why its post failed.
type workloadRestartView struct {
	drawer workloadDrawer
	key    string
	notice *alert
}

// restartWorkloadForm serves GET …/workloads/{kind}/{name}/restart: the
// page that says what a restart does.
func (s *server) restartWorkloadForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, workloadRestartNotAllowed)
		return
	}
	d, ok := s.workloadOf(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, restartWorkloadPage(s.newPage(r, v, "Restart workload"),
		workloadRestartView{drawer: d, key: newIdempotencyKey()}))
}

// restartWorkload serves POST …/workloads/{kind}/{name}/restart: it
// restarts the workload, with the form's idempotency key, and goes to the
// restart's deployment, or, when it waits for its resource's active
// deployment, back to the drawer, with a flash that says so.
func (s *server) restartWorkload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, workloadRestartNotAllowed)
		return
	}
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	d, ok := s.workloadOf(w, r, v, proj)
	if !ok {
		return
	}
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	res, err := v.api.restartWorkload(proj.ID, d.namespace, d.kind, d.name, key)
	switch {
	case err == nil && res.Outcome == outcomeStarted && res.DeploymentID != nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Restart started.", message: "Restart " + d.title() + "."})
		http.Redirect(w, r, proj.deploymentPath(*res.DeploymentID), http.StatusSeeOther) //nolint:gosec // G710: deploymentPath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeInfo, title: "Restart queued.",
			message: "It waits for the resource's active deployment to end, then starts, and the resource's deployments list it."})
		http.Redirect(w, r, d.path(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath escapes its parts, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !hasCode(err, "workload_not_found") && !hasCode(err, "nothing_to_restart"):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = "Not restarted."
	s.render(w, r, status, restartWorkloadPage(s.newPage(r, v, "Restart workload"),
		workloadRestartView{drawer: d, key: key, notice: &a}))
}
