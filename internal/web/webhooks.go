package web

import (
	"net/http"
	"net/url"
	"slices"
	"time"
)

// The 403 pages' messages of the webhooks' pages, and of Pull latest
// image's.
const (
	webhooksNotAllowed = "Managing webhooks requires the permission webhooks.manage."
	webhookNotAllowed  = "Creating or rotating a webhook requires the permissions webhooks.manage and deployments.create."
	refreshNotAllowed  = "Pulling a service's latest image requires the permission deployments.create."
)

// newWebhookCookie carries a webhook's URL that was just created or
// rotated, from its form's post to the service's drawer, which shows it
// once and deletes the cookie, as newTokenCookie does a join token's.
const newWebhookCookie = "new_webhook"

// The outcomes of a webhook's trigger, and of a refresh (DEP-07).
const (
	outcomeStarted = "started"
	outcomeQueued  = "queued"
	outcomeIgnored = "ignored"
)

// apiWebhook is a service's webhook, as the API shows it: never its token,
// nor its URL.
type apiWebhook struct {
	ID          string `json:"id"`
	ServiceName string `json:"service_name"`
	// Workload is a Kubernetes workload's webhook's (K8S-09), whose
	// ServiceName is "".
	Workload *apiWebhookWorkload `json:"workload"`
	// CreatedBy is the user who created it, or rotated it last, and
	// CreatedAt when.
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// LastUsedAt and LastOutcome are nil until a trigger uses it.
	LastUsedAt  *time.Time         `json:"last_used_at"`
	LastOutcome *apiWebhookOutcome `json:"last_outcome"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiWebhookOutcome is how a webhook's last trigger went: started, queued
// or ignored, with why for ignored.
type apiWebhookOutcome struct {
	Outcome string  `json:"outcome"`
	Reason  *string `json:"reason"`
}

// apiCreatedWebhook is a webhook that was just created, with its URL,
// which the API shows this once.
type apiCreatedWebhook struct {
	apiWebhook
	URL string `json:"url"`
	// Rotated says that it replaced the service's webhook, whose URL
	// stopped working.
	Rotated bool `json:"rotated"`
}

// apiListedWebhook is a webhook of the project's list: with its service's
// ID while the cluster has the service, and whether it has it, nil when
// the cluster couldn't be asked.
type apiListedWebhook struct {
	apiWebhook
	ServiceID *string `json:"service_id"`
	InCluster *bool   `json:"in_cluster"`
}

// apiRefreshResult is how a refresh went: started, with its deployment,
// or queued, behind its stack's active deployment.
type apiRefreshResult struct {
	Outcome      string  `json:"outcome"`
	DeploymentID *string `json:"deployment_id"`
}

// serviceWebhookAPIPath returns the path, in the API, of the project's
// service's webhook, by the service's name.
func serviceWebhookAPIPath(projectID, service string) string {
	return monitoringAPIPath(projectID, "services/"+url.PathEscape(service)+"/webhook")
}

// serviceWebhook returns the service's webhook, or nil without one.
func (c *apiClient) serviceWebhook(projectID, service string) (*apiWebhook, error) {
	var out struct {
		Token *apiWebhook `json:"token"`
	}
	if err := c.call(http.MethodGet, serviceWebhookAPIPath(projectID, service), nil, &out); err != nil {
		return nil, err
	}
	return out.Token, nil
}

// createWebhook creates the service's webhook, or rotates it.
func (c *apiClient) createWebhook(projectID, service string) (apiCreatedWebhook, error) {
	var out apiCreatedWebhook
	err := c.call(http.MethodPost, serviceWebhookAPIPath(projectID, service)+"/token", nil, &out)
	return out, err
}

// revokeWebhook revokes the service's webhook.
func (c *apiClient) revokeWebhook(projectID, service string) error {
	return c.call(http.MethodDelete, serviceWebhookAPIPath(projectID, service)+"/token", nil, nil)
}

// webhooks returns the project's webhooks: the services', by name, then
// the Kubernetes workloads' (K8S-09, UI-38).
func (c *apiClient) webhooks(projectID string) ([]apiListedWebhook, error) {
	return listAll[apiListedWebhook](c, monitoringAPIPath(projectID, "webhooks"))
}

// workloadPath returns the path of the drawer of the listed webhook's
// workload, or "" for a service's.
func (w apiListedWebhook) workloadPath(proj apiProject) string {
	if w.Workload == nil {
		return ""
	}
	return proj.workloadPath(w.Workload.Namespace, w.Workload.Kind, w.Workload.Name)
}

// revokePath returns the path of the page that revokes the listed webhook,
// from the list.
func (w apiListedWebhook) revokePath(proj apiProject) string {
	if w.Workload != nil {
		return w.workloadPath(proj) + "/webhook/revoke?from=list"
	}
	return proj.revokeWebhookPath(w.ServiceName, "")
}

// name names the listed webhook's service, or its workload.
func (w apiListedWebhook) name() string {
	if w.Workload != nil {
		return w.Workload.label()
	}
	return w.ServiceName
}

// refreshService refreshes the service, by its name, with the
// idempotency key: it pulls the image that its tag names now.
func (c *apiClient) refreshService(projectID, service, key string) (apiRefreshResult, error) {
	var out apiRefreshResult
	path := monitoringAPIPath(projectID, "services/"+url.PathEscape(service)+"/refresh")
	err := c.callWith(http.MethodPost, path, http.Header{"Idempotency-Key": {key}}, nil, &out)
	return out, err
}

// The paths of the webhooks' pages, and of Pull latest image's: a
// service's by its ID, since they're its drawer's, and the list's by the
// service's name, since a webhook outlives its service.
func (p apiProject) webhooksPath() string { return projectPath(p.ID) + "/webhooks" }
func (p apiProject) webhookPath(serviceID string) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(serviceID) + "/webhook"
}
func (p apiProject) rotateWebhookPath(serviceID string) string {
	return p.webhookPath(serviceID) + "/rotate"
}
func (p apiProject) refreshPath(serviceID string) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(serviceID) + "/refresh"
}

// revokeWebhookPath returns the path of the page that revokes the
// service's webhook, by its name, which goes back to the drawer of the
// service with serviceID when it's not "", or to the list.
func (p apiProject) revokeWebhookPath(service, serviceID string) string {
	path := p.webhooksPath() + "/" + url.PathEscape(service) + "/revoke"
	if serviceID != "" {
		path += "?" + url.Values{"service_id": {serviceID}}.Encode()
	}
	return path
}

// webhookAnchor is the id of the drawer's Webhook section, which a post
// goes back to.
const webhookAnchor = "service-webhook"

// newWebhook is a webhook's URL that was just created or rotated, in its
// cookie: its project, its service, its token's ID, the URL, and whether
// it was a rotation.
type newWebhook struct {
	ProjectID string `json:"p"`
	Service   string `json:"s"`
	ID        string `json:"i"`
	URL       string `json:"u"`
	Rotated   bool   `json:"r"`
}

// takeNewWebhook returns the webhook URL that r's cookie carries for the
// project's service, if it has one, and deletes the cookie, so that the
// URL shows once.
func (s *server) takeNewWebhook(w http.ResponseWriter, r *http.Request, proj apiProject, service string) *newWebhook {
	c, err := r.Cookie(s.cookieName(newWebhookCookie))
	if err != nil {
		return nil
	}
	http.SetCookie(w, s.cookie(newWebhookCookie, "", -1))
	var n newWebhook
	if !s.open(newWebhookCookie, c.Value, &n) || n.ProjectID != proj.ID || n.Service != service {
		return nil
	}
	return &n
}

// userNamer names users by their IDs, for a page that says who did what.
type userNamer struct {
	viewer  string
	members []apiMember
}

// namer returns the namer of the project's users, for v: with its members,
// if v may read them.
func (s *server) namer(v *viewer, proj apiProject) userNamer {
	n := userNamer{viewer: v.user.ID}
	if v.perms.canInProject("members.read") {
		m, err := v.api.members(proj.ID)
		if err != nil {
			s.log.Warn("can't list the members, to name the webhooks' creators", "error", err.Error())
		}
		n.members = m
	}
	return n
}

// name returns the name of the user with id: You, for the viewer, a
// member's display name, or their email if they have none, or, for one
// whom the page doesn't know, as one who has left the project, a user and
// their ID's start.
func (n userNamer) name(id string) string {
	if id == n.viewer {
		return "You"
	}
	if i := slices.IndexFunc(n.members, func(m apiMember) bool { return m.UserID == id }); i >= 0 {
		if n.members[i].DisplayName != "" {
			return n.members[i].DisplayName
		}
		return n.members[i].Email
	}
	return "User " + shortID(id)
}

// label says how a trigger went.
func (o apiWebhookOutcome) label() (status, string) {
	switch o.Outcome {
	case outcomeStarted:
		return statusSuccess, "Refresh started"
	case outcomeQueued:
		return statusPending, "Refresh queued"
	}
	return statusInactive, "Ignored"
}

// reason says why the trigger was ignored, as a sentence, or "".
func (o apiWebhookOutcome) reason() string {
	if o.Outcome != outcomeIgnored || o.Reason == nil || *o.Reason == "" {
		return ""
	}
	switch *o.Reason {
	case "pinned":
		return "The service's image is pinned by a digest, which a refresh doesn't move."
	case "service_not_found":
		return "The cluster had no service of the name in a stack of the project."
	}
	return sentence(*o.Reason)
}

// webhookSection is a service's drawer's Webhook section, for holders of
// webhooks.manage: the service's webhook, or none, with who created it,
// and the URL that was just created or rotated, shown once.
type webhookSection struct {
	// token is the service's webhook, or nil without one, and creator
	// names who created it.
	token   *apiWebhook
	creator string
	// created is the URL that was just created or rotated, or nil.
	created *newWebhook
	// failed says why the webhook couldn't be read, or why a post
	// failed, or is nil.
	failed *alert
	// canCreate creates and rotates it: deployments.create too.
	canCreate bool
	// notes are the notes about the webhook (NOTE-03, UI-41), or nil.
	notes *notesBoxView
}

// loadWebhook returns the drawer's Webhook section, for v, or nil when v
// may not manage webhooks, or the drawer doesn't know the service's name:
// the service's webhook, and the URL that r's cookie carries, which it
// shows only while it's the service's webhook's.
func (s *server) loadWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, d serviceDrawer) *webhookSection {
	if !v.perms.canInProject("webhooks.manage") || d.detail.Name == "" {
		return nil
	}
	sec := &webhookSection{canCreate: v.perms.canInProject("deployments.create")}
	if r.Method == http.MethodGet {
		sec.created = s.takeNewWebhook(w, r, proj, d.detail.Name)
	}
	t, err := v.api.serviceWebhook(proj.ID, d.detail.Name)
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

// showDrawer renders the Cluster page, with d's drawer open, with what v
// may do there: its logs, its terminal, Pull latest image, Restart, and its
// Webhook section, with failed in it, if a post failed.
func (s *server) showDrawer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, d serviceDrawer, failed *alert) {
	d.canLogs = v.perms.canInProject("logs.read")
	d.canRefresh = v.perms.canInProject("deployments.create") && d.detail.Name != ""
	d.canRestart = d.canRefresh && d.detail.restartable()
	d.webhook = s.loadWebhook(w, r, v, proj, d)
	if d.webhook != nil && failed != nil {
		d.webhook.failed = failed
	}
	if d.alerts = s.targetAlerts(r, v, proj, alertTarget{"service", d.id}); d.alerts != nil {
		d.alerts.inDrawer, d.alerts.next = true, proj.servicePath(d.id, false)
	}
	s.renderCluster(w, r, v, proj, &d, d.name())
}

// drawerOf returns the drawer of the service whose ID r's path has, for a
// page or a post that needs its name: a service that the cluster no longer
// has goes to the Cluster page, with a notice, a cluster that can't answer
// back to the drawer, which says why, and another failure to its page; each
// answers, and ok is false.
func (s *server) drawerOf(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (serviceDrawer, bool) {
	d, gone, err := loadDrawer(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return d, false
	case gone:
		s.setFlash(w, serviceGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return d, false
	case d.down != nil:
		s.setFlash(w, *d.down)
		http.Redirect(w, r, proj.servicePath(d.id, false), http.StatusSeeOther) //nolint:gosec // G710: servicePath escapes the IDs, so the path stays below /projects/ on this site.
		return d, false
	}
	return d, true
}

// webhookSectionPath returns the path of d's drawer, at its Webhook
// section.
func (d serviceDrawer) webhookSectionPath() string {
	return d.project.servicePath(d.id, false) + "#" + webhookAnchor
}

// webhookChanged is the flash of a post whose page showed another webhook
// than the service has, as when another drawer created it first.
var webhookChanged = alert{kind: noticeWarning, title: "The webhook changed.",
	message: "It was created, rotated or revoked since your page showed it, so nothing changed: its URL isn't shown again. Rotate it to get a new URL."}

// createWebhook serves POST /projects/{id}/services/{service_id}/webhook,
// which Create, in the drawer, and Rotate's page post: it creates the
// service's webhook, or rotates it, and goes to the drawer, which shows
// its URL once, from a sealed cookie. The form posts the ID of the
// webhook that its page showed, expected, "" for none: a webhook that has
// changed since, as when another drawer created it first, changes
// nothing.
func (s *server) createWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") || !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, webhookNotAllowed)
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
	name := d.detail.Name
	current, err := v.api.serviceWebhook(proj.ID, name)
	if err == nil {
		currentID := ""
		if current != nil {
			currentID = current.ID
		}
		if currentID != form.Get("expected") {
			s.setFlash(w, webhookChanged)
			http.Redirect(w, r, d.webhookSectionPath(), http.StatusSeeOther) //nolint:gosec // G710: servicePath escapes the IDs, so the path stays below /projects/ on this site.
			return
		}
		var c apiCreatedWebhook
		if c, err = v.api.createWebhook(proj.ID, name); err == nil {
			value, err := s.seal(newWebhookCookie, newWebhook{ProjectID: proj.ID, Service: name, ID: c.ID, URL: c.URL, Rotated: c.Rotated})
			if err != nil {
				s.log.Error("can't seal a webhook's URL", "error", err.Error())
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			http.SetCookie(w, s.cookie(newWebhookCookie, value, newTokenMaxAge))
			http.Redirect(w, r, d.webhookSectionPath(), http.StatusSeeOther) //nolint:gosec // G710: servicePath escapes the IDs, so the path stays below /projects/ on this site.
			return
		}
	}
	if isUnauthenticated(err) || refused(err) && !hasCode(err, "service_not_found") {
		s.failPage(w, r, v, err)
		return
	}
	// A service_not_found is one that isn't of a stack of the project,
	// which the drawer says.
	title := "Webhook not created."
	if form.Get("expected") != "" {
		title = "Webhook not rotated."
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = title
	d.status = status
	s.showDrawer(w, r, v, proj, d, &a)
}

// webhookActionView is the page that rotates a service's webhook, or
// revokes it: the service, its webhook, or nil without one, who created
// it, and where it goes back to.
type webhookActionView struct {
	project apiProject
	service string
	// serviceID is the drawer's service's, which the page goes back to, or
	// "" for the list.
	serviceID string
	token     *apiWebhook
	creator   string
}

// backPath returns the page that the action goes back to: the drawer, or
// the list.
func (v webhookActionView) backPath() string {
	if v.serviceID != "" {
		return v.project.servicePath(v.serviceID, false) + "#" + webhookAnchor
	}
	return v.project.webhooksPath()
}

// created says who created the webhook, and when.
func (v webhookActionView) created() string {
	return v.creator + ", " + v.token.CreatedAt.UTC().Format("2 Jan 2006 15:04 UTC")
}

// rotateWebhookForm serves GET
// /projects/{id}/services/{service_id}/webhook/rotate: the page that
// rotates the service's webhook, which warns that its URL stops working.
func (s *server) rotateWebhookForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") || !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, webhookNotAllowed)
		return
	}
	d, ok := s.drawerOf(w, r, v, proj)
	if !ok {
		return
	}
	t, err := v.api.serviceWebhook(proj.ID, d.detail.Name)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	view := webhookActionView{project: proj, service: d.detail.Name, serviceID: d.id, token: t}
	if t != nil {
		view.creator = s.namer(v, proj).name(t.CreatedBy)
	}
	s.render(w, r, http.StatusOK, rotateWebhookPage(s.newPage(r, v, "Rotate webhook"), view))
}

// revokeWebhookView returns the page that revokes the project's service's
// webhook, by its name, which r's path has, and goes back to the drawer of
// the service whose ID r's service_id has, if any.
func (s *server) revokeWebhookView(r *http.Request, v *viewer, proj apiProject) (webhookActionView, error) {
	view := webhookActionView{project: proj, service: r.PathValue("service_name"), serviceID: r.FormValue("service_id")}
	t, err := v.api.serviceWebhook(proj.ID, view.service)
	if err != nil {
		return view, err
	}
	view.token = t
	if t != nil {
		view.creator = s.namer(v, proj).name(t.CreatedBy)
	}
	return view, nil
}

// revokeWebhookForm serves GET /projects/{id}/webhooks/{service_name}/revoke:
// the page that revokes the service's webhook, from the list, or from the
// drawer, with ?service_id=.
func (s *server) revokeWebhookForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") {
		s.notAllowed(w, r, v, webhooksNotAllowed)
		return
	}
	view, err := s.revokeWebhookView(r, v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, revokeWebhookPage(s.newPage(r, v, "Revoke webhook"), view))
}

// revokeWebhook serves POST /projects/{id}/webhooks/{service_name}/revoke:
// it revokes the service's webhook, and goes back, with a flash. One that's
// gone already says so.
func (s *server) revokeWebhook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") {
		s.notAllowed(w, r, v, webhooksNotAllowed)
		return
	}
	if _, ok := readForm(w, r); !ok {
		return
	}
	view := webhookActionView{project: proj, service: r.PathValue("service_name"), serviceID: r.PostFormValue("service_id")}
	err := v.api.revokeWebhook(proj.ID, view.service)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Webhook revoked.",
			message: "Its URL stopped working: a registry or a CI job that posts to it gets 404."})
	case hasCode(err, "webhook_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "It's revoked already.", message: "The service has no webhook."})
	default:
		s.failPage(w, r, v, err)
		return
	}
	http.Redirect(w, r, view.backPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and servicePath escape the IDs, so the path stays below /projects/ on this site.
}

// webhookListView is the project's Webhooks page: its webhooks, by service
// name, with who created them.
type webhookListView struct {
	project apiProject
	items   []apiListedWebhook
	namer   userNamer
}

// clusterUnknown reports whether the cluster couldn't be asked which
// services it has.
func (v webhookListView) clusterUnknown() bool {
	return slices.ContainsFunc(v.items, func(w apiListedWebhook) bool { return w.InCluster == nil })
}

// webhookList serves GET /projects/{id}/webhooks: the project's webhooks.
func (s *server) webhookList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("webhooks.manage") {
		s.notAllowed(w, r, v, webhooksNotAllowed)
		return
	}
	items, err := v.api.webhooks(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	view := webhookListView{project: proj, items: items}
	if len(items) > 0 {
		view.namer = s.namer(v, proj)
	}
	s.render(w, r, http.StatusOK, webhooksPage(s.newPage(r, v, "Webhooks"), view))
}

// refreshView is Pull latest image's page: the service, the form's
// idempotency key, and why its post failed, if it did.
type refreshView struct {
	project apiProject
	drawer  serviceDrawer
	key     string
	notice  *alert
}

// refreshForm serves GET /projects/{id}/services/{service_id}/refresh: Pull
// latest image's page, which says what a refresh does.
func (s *server) refreshForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, refreshNotAllowed)
		return
	}
	d, ok := s.drawerOf(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, refreshPage(s.newPage(r, v, "Pull latest image"),
		refreshView{project: proj, drawer: d, key: newIdempotencyKey()}))
}

// refreshService serves POST /projects/{id}/services/{service_id}/refresh:
// it refreshes the service, with the form's idempotency key, and goes to
// the refresh's deployment, or, when it waits for its stack's active
// deployment, back to the drawer, with a flash that says so.
func (s *server) refreshService(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, refreshNotAllowed)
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
	res, err := v.api.refreshService(proj.ID, d.detail.Name, key)
	switch {
	case err == nil && res.Outcome == outcomeStarted && res.DeploymentID != nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Refresh started.", message: "Refresh " + d.detail.Name + "."})
		http.Redirect(w, r, proj.deploymentPath(*res.DeploymentID), http.StatusSeeOther) //nolint:gosec // G710: deploymentPath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{kind: noticeInfo, title: "Refresh queued.",
			message: "It waits for the stack's active deployment to end, then starts, and the stack's deployments list it."})
		http.Redirect(w, r, proj.servicePath(d.id, false), http.StatusSeeOther) //nolint:gosec // G710: servicePath escapes the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err) && !hasCode(err, "service_not_found"):
		s.failPage(w, r, v, err)
		return
	}
	// A service_not_found is one that isn't of a stack of the project,
	// which the page says.
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	a.title = "Not refreshed."
	p := s.newPage(r, v, "Pull latest image")
	s.render(w, r, status, refreshPage(p, refreshView{project: proj, drawer: d, key: key, notice: &a}))
}
