package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// workloadRefreshNotAllowed is the 403 page's message of a workload's Pull
// latest image.
const workloadRefreshNotAllowed = "Pulling a workload's latest image requires the permission deployments.create."

// workloadPathKinds are the kinds of workloads, in lower case, as the
// pages' and the API's paths name them.
var workloadPathKinds = []string{"deployment", "statefulset", "daemonset", "replicaset", "job", "cronjob"}

// apiWebhookWorkload is the workload of a workload's webhook (K8S-09).
type apiWebhookWorkload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
}

// label names the workload: "Deployment shop/whoami".
func (w apiWebhookWorkload) label() string {
	return kubeKindLabel(w.Kind) + " " + w.Namespace + "/" + w.Name
}

// workloadAPIPath returns the path, in the API, of rest below the
// project's workload, such as "webhook".
func workloadAPIPath(projectID, namespace, kind, name, rest string) string {
	return kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)+"/workloads/"+url.PathEscape(kind)+"/"+
		url.PathEscape(name)+"/"+rest)
}

// workloadWebhook returns the workload's webhook, or nil without one.
func (c *apiClient) workloadWebhook(projectID, namespace, kind, name string) (*apiWebhook, error) {
	var out struct {
		Token *apiWebhook `json:"token"`
	}
	if err := c.call(http.MethodGet, workloadAPIPath(projectID, namespace, kind, name, "webhook"), nil, &out); err != nil {
		return nil, err
	}
	return out.Token, nil
}

// createWorkloadWebhook creates the workload's webhook, or rotates it.
func (c *apiClient) createWorkloadWebhook(projectID, namespace, kind, name string) (apiCreatedWebhook, error) {
	var out apiCreatedWebhook
	err := c.call(http.MethodPost, workloadAPIPath(projectID, namespace, kind, name, "webhook/token"), nil, &out)
	return out, err
}

// revokeWorkloadWebhook revokes the workload's webhook.
func (c *apiClient) revokeWorkloadWebhook(projectID, namespace, kind, name string) error {
	return c.call(http.MethodDelete, workloadAPIPath(projectID, namespace, kind, name, "webhook/token"), nil, nil)
}

// refreshWorkload pins the workload's images to the digests that their
// tags name now, with the idempotency key.
func (c *apiClient) refreshWorkload(projectID, namespace, kind, name, key string) (apiRefreshResult, error) {
	var out apiRefreshResult
	err := c.callWith(http.MethodPost, workloadAPIPath(projectID, namespace, kind, name, "refresh"),
		http.Header{"Idempotency-Key": {key}}, nil, &out)
	return out, err
}

// workloadKey names a workload in a webhook's cookie, apart from a
// service's name.
func workloadKey(namespace, kind, name string) string {
	return "workload:" + namespace + "/" + kind + "/" + name
}

// workloadDrawer is a workload's drawer, over the Cluster page: the
// workload, from its namespace's tree, live, with its pods, or why the
// cluster couldn't answer; its actions: Logs of all pods, Pull latest
// image, and its Webhook section.
type workloadDrawer struct {
	project apiProject
	// namespace, kind, in lower case, and name are the path's.
	namespace, kind, name string
	workload              *apiKubeWorkload
	observed              apiObserved
	down                  *alert
	canLogs, canResources bool
	// canRefresh links to Pull latest image: a holder of
	// deployments.create, for a workload that a resource deployed; and
	// canRestart to Restart, for one with replicas (DEP-12).
	canRefresh, canRestart bool
	webhook                *workloadWebhookSection
	// alerts are its alerts that are pending or firing (UI-44), for
	// holders of alerts.read, or nil.
	alerts *targetAlertsView
	// status is the page's, when a post that failed renders the drawer.
	status int
}

// title names the workload: "Deployment whoami".
func (d workloadDrawer) title() string { return workloadTitle(kubeKindLabel(d.kind), d.name) }

// The drawer's paths: its own, its region's, back to the Cluster page,
// its logs, Pull latest image, and its webhook's.
func (d workloadDrawer) path() string      { return d.project.workloadPath(d.namespace, d.kind, d.name) }
func (d workloadDrawer) panelPath() string { return d.path() + "/panel" }
func (d workloadDrawer) closePath() string {
	return d.project.clusterPath() + "#" + namespaceKey(d.namespace)
}
func (d workloadDrawer) logsPath() string {
	return d.project.workloadLogsPath(d.namespace, d.kind, d.name)
}
func (d workloadDrawer) refreshPath() string        { return d.path() + "/refresh" }
func (d workloadDrawer) webhookPath() string        { return d.path() + "/webhook" }
func (d workloadDrawer) rotatePath() string         { return d.webhookPath() + "/rotate" }
func (d workloadDrawer) revokePath() string         { return d.webhookPath() + "/revoke" }
func (d workloadDrawer) webhookSectionPath() string { return d.path() + "#" + webhookAnchor }
func (d workloadDrawer) trigger() string {
	return "every " + strconv.FormatInt(serviceRefresh.Milliseconds(), 10) + "ms"
}

// workloadGone is the notice of a workload whose drawer closes, since the
// cluster no longer has it.
var workloadGone = alert{kind: noticeInfo, title: "The workload is gone.",
	message: "The cluster no longer has it, so its drawer closed."}

// findWorkload returns the tree's workload of kind, in lower case, named
// name, a CronJob's Job too, or nil.
func findWorkload(t apiKubeTree, kind, name string) *apiKubeWorkload {
	for i := range t.Workloads {
		w := &t.Workloads[i]
		if strings.EqualFold(w.Kind, kind) && w.Name == name {
			return w
		}
		for j := range w.Jobs {
			if strings.EqualFold(w.Jobs[j].Kind, kind) && w.Jobs[j].Name == name {
				return &w.Jobs[j]
			}
		}
	}
	return nil
}

// loadWorkload returns the drawer of the workload that r's path names,
// from its namespace's tree. gone reports one that the cluster doesn't
// have, or a kind that isn't a workload's; err is any other error but the
// cluster's being down, which the drawer shows.
func loadWorkload(r *http.Request, v *viewer, proj apiProject) (d workloadDrawer, gone bool, err error) {
	d = workloadDrawer{project: proj, namespace: r.PathValue("namespace"), kind: strings.ToLower(r.PathValue("kind")),
		name: r.PathValue("name"), canLogs: v.perms.canInProject("logs.read"), canResources: v.perms.canInProject("resources.read")}
	if !slices.Contains(workloadPathKinds, d.kind) {
		return d, true, nil
	}
	t, err := v.api.kubeTree(proj.ID, d.namespace)
	switch {
	case err == nil:
		if d.workload = findWorkload(t, d.kind, d.name); d.workload == nil {
			return d, true, nil
		}
		d.observed = t.apiObserved
		d.canRefresh = v.perms.canInProject("deployments.create") && d.workload.refreshable()
		d.canRestart = d.canRefresh && d.workload.restartable()
		return d, false, nil
	case hasCode(err, "not_found"):
		return d, true, nil
	}
	if d.down = clusterDown(err); d.down != nil {
		return d, false, nil
	}
	return d, false, err
}

// workloadWebhookSection is a workload's drawer's Webhook section, as a
// service's (webhookSection), for holders of webhooks.manage, of a
// workload that a webhook may refresh.
type workloadWebhookSection struct {
	webhookSection
}

// loadWorkloadWebhook returns the drawer's Webhook section, for v, or nil
// when v may not manage webhooks, or a webhook can't refresh the workload:
// its webhook, and the URL that r's cookie carries, while it's the
// workload's webhook's.
func (s *server) loadWorkloadWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, d workloadDrawer) *workloadWebhookSection {
	if !v.perms.canInProject("webhooks.manage") || d.workload == nil || !d.workload.refreshable() {
		return nil
	}
	sec := &workloadWebhookSection{webhookSection{canCreate: v.perms.canInProject("deployments.create")}}
	if r.Method == http.MethodGet {
		sec.created = s.takeNewWebhook(w, r, proj, workloadKey(d.namespace, d.kind, d.name))
	}
	t, err := v.api.workloadWebhook(proj.ID, d.namespace, d.kind, d.name)
	if err != nil {
		a, _ := s.failure(r, err)
		a.title = "The webhook couldn't be read."
		sec.failed, sec.created = &a, nil
		return sec
	}
	sec.token = t
	if t == nil || sec.created != nil && sec.created.ID != t.ID {
		sec.created = nil
	}
	if t != nil {
		sec.creator = s.namer(v, proj).name(t.CreatedBy)
		if sec.notes = projectNotesAbout(v, "webhook_token", t.ID, "this webhook", t.Notes); sec.notes != nil {
			sec.notes.inDrawer = true
		}
	}
	return sec
}

// showWorkloadDrawer renders the Cluster page, with d's drawer open, and
// its Webhook section, with failed in it, if a post failed.
func (s *server) showWorkloadDrawer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, d workloadDrawer, failed *alert) {
	d.webhook = s.loadWorkloadWebhook(w, r, v, proj, d)
	if d.webhook != nil && failed != nil {
		d.webhook.failed = failed
	}
	if d.alerts = s.targetAlerts(r, v, proj, alertTarget{"workload", d.namespace + "/" + d.kind + "/" + d.name}); d.alerts != nil {
		d.alerts.inDrawer, d.alerts.next = true, d.path()
	}
	status := http.StatusOK
	if d.status != 0 {
		status = d.status
	}
	s.renderKubeCluster(w, r, v, proj, workloadDrawerAside(d), d.title(), status)
}

// workloadOf returns the drawer of the workload that r's path names, for
// a page or a post that needs it: one that the cluster doesn't have goes to
// the Cluster page, with a notice, a cluster that can't answer back to the
// drawer, which says why, and another failure to its page; each answers,
// and ok is false.
func (s *server) workloadOf(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (workloadDrawer, bool) {
	d, gone, err := loadWorkload(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return d, false
	case gone:
		s.setFlash(w, workloadGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return d, false
	case d.down != nil:
		s.setFlash(w, *d.down)
		http.Redirect(w, r, d.path(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath escapes its parts, so the path stays below /projects/ on this site.
		return d, false
	}
	return d, true
}

// showWorkload serves GET …/namespaces/{namespace}/workloads/{kind}/{name}:
// the Cluster page, with the workload's drawer open, which refreshes live.
func (s *server) showWorkload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadWorkload(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone:
		s.setFlash(w, workloadGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.showWorkloadDrawer(w, r, v, proj, d, nil)
}

// workloadPanel serves GET …/workloads/{kind}/{name}/panel, which the
// workload's drawer polls: its region alone, fresh, or why the cluster
// couldn't answer. A workload that's gone closes the drawer.
func (s *server) workloadPanel(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadWorkload(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone:
		s.setFlash(w, workloadGone)
		if isHTMX(r) {
			w.Header().Set("HX-Redirect", d.closePath())
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.render(w, r, http.StatusOK, workloadPanel(d))
}

// createWorkloadWebhook serves POST …/workloads/{kind}/{name}/webhook,
// which Create, in the drawer, and Rotate's page post: it creates the
// workload's webhook, or rotates it, and goes to the drawer, which shows
// its URL once, as a service's does (createWebhook), with the ID of the
// webhook that the page showed, expected.
func (s *server) createWorkloadWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") || !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, webhookNotAllowed)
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
	current, err := v.api.workloadWebhook(proj.ID, d.namespace, d.kind, d.name)
	if err == nil {
		currentID := ""
		if current != nil {
			currentID = current.ID
		}
		if currentID != form.Get("expected") {
			s.setFlash(w, webhookChanged)
			http.Redirect(w, r, d.webhookSectionPath(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath escapes its parts, so the path stays below /projects/ on this site.
			return
		}
		var c apiCreatedWebhook
		if c, err = v.api.createWorkloadWebhook(proj.ID, d.namespace, d.kind, d.name); err == nil {
			value, err := s.seal(newWebhookCookie, newWebhook{ProjectID: proj.ID, Service: workloadKey(d.namespace, d.kind, d.name),
				ID: c.ID, URL: c.URL, Rotated: c.Rotated})
			if err != nil {
				s.log.Error("can't seal a webhook's URL", "error", err.Error())
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			http.SetCookie(w, s.cookie(newWebhookCookie, value, newTokenMaxAge))
			http.Redirect(w, r, d.webhookSectionPath(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath escapes its parts, so the path stays below /projects/ on this site.
			return
		}
	}
	if isUnauthenticated(err) || refused(err) && !hasCode(err, "workload_not_found") {
		s.failPage(w, r, v, err)
		return
	}
	title := "Webhook not created."
	if form.Get("expected") != "" {
		title = "Webhook not rotated."
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = title
	d.status = status
	s.showWorkloadDrawer(w, r, v, proj, d, &a)
}

// workloadWebhookView is the page that rotates a workload's webhook, or
// revokes it: the workload, its webhook, or nil, who created it, and
// whether it goes back to the list rather than the drawer.
type workloadWebhookView struct {
	drawer   workloadDrawer
	token    *apiWebhook
	creator  string
	fromList bool
}

// backPath returns the page that the action goes back to.
func (v workloadWebhookView) backPath() string {
	if v.fromList {
		return v.drawer.project.webhooksPath()
	}
	return v.drawer.webhookSectionPath()
}

// created says who created the webhook, and when.
func (v workloadWebhookView) created() string {
	return v.creator + ", " + v.token.CreatedAt.UTC().Format("2 Jan 2006 15:04 UTC")
}

// label names the workload: "Deployment shop/whoami".
func (v workloadWebhookView) label() string {
	return kubeKindLabel(v.drawer.kind) + " " + v.drawer.namespace + "/" + v.drawer.name
}

// workloadWebhookViewOf returns the rotate's or revoke's page of the
// workload that r's path names, which needn't be in the cluster: a
// webhook outlives its workload.
func (s *server) workloadWebhookViewOf(r *http.Request, v *viewer, proj apiProject) (workloadWebhookView, error) {
	d := workloadDrawer{project: proj, namespace: r.PathValue("namespace"), kind: strings.ToLower(r.PathValue("kind")),
		name: r.PathValue("name")}
	view := workloadWebhookView{drawer: d, fromList: r.FormValue("from") == "list"}
	t, err := v.api.workloadWebhook(proj.ID, d.namespace, d.kind, d.name)
	if err != nil {
		return view, err
	}
	view.token = t
	if t != nil {
		view.creator = s.namer(v, proj).name(t.CreatedBy)
	}
	return view, nil
}

// rotateWorkloadWebhookForm serves GET …/workloads/{kind}/{name}/webhook/rotate:
// the page that rotates the workload's webhook.
func (s *server) rotateWorkloadWebhookForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") || !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, webhookNotAllowed)
		return
	}
	view, err := s.workloadWebhookViewOf(r, v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, rotateWorkloadWebhookPage(s.newPage(r, v, "Rotate webhook"), view))
}

// revokeWorkloadWebhookForm serves GET …/workloads/{kind}/{name}/webhook/revoke:
// the page that revokes the workload's webhook, from its drawer, or from
// the list, with ?from=list.
func (s *server) revokeWorkloadWebhookForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") {
		s.notAllowed(w, r, v, webhooksNotAllowed)
		return
	}
	view, err := s.workloadWebhookViewOf(r, v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, revokeWorkloadWebhookPage(s.newPage(r, v, "Revoke webhook"), view))
}

// revokeWorkloadWebhook serves POST …/workloads/{kind}/{name}/webhook/revoke:
// it revokes the workload's webhook, and goes back, with a flash.
func (s *server) revokeWorkloadWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") {
		s.notAllowed(w, r, v, webhooksNotAllowed)
		return
	}
	if _, ok := readForm(w, r); !ok {
		return
	}
	d := workloadDrawer{project: proj, namespace: r.PathValue("namespace"), kind: strings.ToLower(r.PathValue("kind")),
		name: r.PathValue("name")}
	view := workloadWebhookView{drawer: d, fromList: r.PostFormValue("from") == "list"}
	err := v.api.revokeWorkloadWebhook(proj.ID, d.namespace, d.kind, d.name)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Webhook revoked.",
			message: "Its URL stopped working: a registry or a CI job that posts to it gets 404."})
	case hasCode(err, "webhook_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "It's revoked already.", message: "The workload has no webhook."})
	default:
		s.failPage(w, r, v, err)
		return
	}
	http.Redirect(w, r, view.backPath(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath and webhooksPath escape their parts, so the path stays below /projects/ on this site.
}

// workloadRefreshView is a workload's Pull latest image's page: the
// workload, the form's idempotency key, and why its post failed.
type workloadRefreshView struct {
	drawer workloadDrawer
	key    string
	notice *alert
}

// refreshWorkloadForm serves GET …/workloads/{kind}/{name}/refresh: Pull
// latest image's page, which says what a refresh does.
func (s *server) refreshWorkloadForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, workloadRefreshNotAllowed)
		return
	}
	d, ok := s.workloadOf(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, refreshWorkloadPage(s.newPage(r, v, "Pull latest image"),
		workloadRefreshView{drawer: d, key: newIdempotencyKey()}))
}

// refreshWorkload serves POST …/workloads/{kind}/{name}/refresh: it pins
// the workload's images to the digests that their tags name now, with the
// form's idempotency key, and goes to the refresh's deployment, or, when
// it waits for its resource's active deployment, back to the drawer, with
// a flash that says so.
func (s *server) refreshWorkload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, workloadRefreshNotAllowed)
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
	res, err := v.api.refreshWorkload(proj.ID, d.namespace, d.kind, d.name, key)
	switch {
	case err == nil && res.Outcome == outcomeStarted && res.DeploymentID != nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Refresh started.", message: "Refresh " + d.title() + "."})
		http.Redirect(w, r, proj.deploymentPath(*res.DeploymentID), http.StatusSeeOther) //nolint:gosec // G710: deploymentPath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeInfo, title: "Refresh queued.",
			message: "It waits for the resource's active deployment to end, then starts, and the resource's deployments list it."})
		http.Redirect(w, r, d.path(), http.StatusSeeOther) //nolint:gosec // G710: workloadPath escapes its parts, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !hasCode(err, "workload_not_found"):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = "Not refreshed."
	s.render(w, r, status, refreshWorkloadPage(s.newPage(r, v, "Pull latest image"),
		workloadRefreshView{drawer: d, key: key, notice: &a}))
}
