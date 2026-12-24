package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// The 403 pages' messages of the deployments' pages, by the permission
// that each takes.
const (
	deploymentsNotAllowed      = "Seeing deployments requires the permission deployments.read."
	deployNotAllowed           = "Deploying stacks requires the permission deployments.create."
	cancelDeploymentNotAllowed = "Cancelling deployments requires the permission deployments.cancel."
	removeStackNotAllowed      = "Removing stacks from the cluster requires the permission stacks.undeploy."
)

// The actions of a deployment: a deploy applies a revision, and a remove
// takes the stack out of the cluster; refresh updates one of its services
// to the image that its tag names now (DEP-07), and restart starts one's
// tasks again (DEP-12).
const (
	actionDeploy  = "deploy"
	actionRemove  = "remove"
	actionRefresh = "refresh"
	actionRestart = "restart"
)

// deploymentActions are the actions, in the order that the filter lists
// them.
var deploymentActions = []string{actionDeploy, actionRemove, actionRefresh, actionRestart}

// triggerLabels name what started a deployment, by its trigger.
var triggerLabels = map[string]string{"api": "API", "cli": "CLI", "gitops": "GitOps", "webhook": "Webhook"}

// A deployment's statuses are a run's: queued, running, then succeeded,
// failed or cancelled (runStatuses).

// failedPrefix starts the last line of a failed deployment's output, which
// goes on with its code and its message.
const failedPrefix = "[mylab] failed: "

// The ids of a deployment's page's regions, which its streams swap into.
// Its events are a run's page's: deployment while it's active, finished
// once it has finished, and the output's output, then done.
const (
	deploymentEventName = "deployment"
	deploymentStatusID  = "deployment-status"
	deploymentOutputID  = "deployment-output"
)

// apiDeployment is a deployment of a stack, or of a Kubernetes project's
// resource (K8S-06), as the API shows it, and as its deployment.updated
// events carry it.
type apiDeployment struct {
	ID string `json:"id"`
	// StackID is the stack's ID, or "" for a resource's deployment, whose
	// ResourceID is its resource's.
	StackID    string  `json:"stack_id"`
	ResourceID *string `json:"resource_id"`
	// Action is deploy, remove, refresh or restart.
	Action string `json:"action"`
	// ServiceName is the service that a stack's refresh updates, or its
	// restart restarts, or nil.
	ServiceName *string `json:"service_name"`
	// Workload is the workload that a resource's refresh updates (K8S-09),
	// or its restart restarts (DEP-12), or nil.
	Workload *apiDeploymentWorkload `json:"workload"`
	// RevisionNumber is the revision that a deploy applies, or nil for a
	// remove.
	RevisionNumber *int64 `json:"revision_number"`
	Status         string `json:"status"`
	// Trigger is what started it: api, cli, gitops or webhook.
	Trigger string `json:"trigger"`
	// WorkerID is the worker that ran it, once it's running, until the
	// worker is deleted.
	WorkerID        *string           `json:"worker_id"`
	VariablesUsed   []apiVariableUsed `json:"variables_used"`
	TimeoutSeconds  int64             `json:"timeout_seconds"`
	OutputBytes     int64             `json:"output_bytes"`
	OutputTruncated bool              `json:"output_truncated"`
	CreatedAt       time.Time         `json:"created_at"`
	StartedAt       *time.Time        `json:"started_at"`
	FinishedAt      *time.Time        `json:"finished_at"`
	CancelledBy     *string           `json:"cancelled_by"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiDeploymentWorkload is the workload that a resource's refresh updates:
// its kind, deployment, statefulset or daemonset, in its namespace.
type apiDeploymentWorkload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
}

// workloadKinds name a workload's kinds, by the API's lower-case ones.
var workloadKinds = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet"}

// label names the workload: "Deployment shop/whoami".
func (w apiDeploymentWorkload) label() string {
	kind := workloadKinds[w.Kind]
	if kind == "" {
		kind = w.Kind
	}
	return kind + " " + w.Namespace + "/" + w.Name
}

// resourceID returns the ID of the deployment's resource, or "" for a
// stack's.
func (d apiDeployment) resourceID() string {
	if d.ResourceID == nil {
		return ""
	}
	return *d.ResourceID
}

// active reports whether the deployment is queued or running.
func (d apiDeployment) active() bool { return d.Status == runQueued || d.Status == runRunning }

// statusOf returns how the deployment's status shows: its icon and its
// label.
func (d apiDeployment) statusOf() (status, string) { return lifecycleStatus(d.Status) }

// isRemove reports whether the deployment removes its stack from the
// cluster.
func (d apiDeployment) isRemove() bool { return d.Action == actionRemove }

// isRefresh reports whether the deployment refreshes one of the stack's
// services.
func (d apiDeployment) isRefresh() bool { return d.Action == actionRefresh }

// isRestart reports whether the deployment restarts one of the stack's
// services, or of the resource's workloads (DEP-12).
func (d apiDeployment) isRestart() bool { return d.Action == actionRestart }

// oneTarget reports whether the deployment is a refresh or a restart: of
// one service, or one workload, which leaves the deployed revision as it
// was.
func (d apiDeployment) oneTarget() bool { return d.isRefresh() || d.isRestart() }

// service is the service that a stack's refresh updates, or the workload
// that a resource's does, "Deployment shop/whoami", or "".
func (d apiDeployment) service() string {
	switch {
	case d.ServiceName != nil:
		return *d.ServiceName
	case d.Workload != nil:
		return d.Workload.label()
	}
	return ""
}

// triggerLabel names what started the deployment: API, CLI, GitOps or
// Webhook.
func (d apiDeployment) triggerLabel() string {
	if l, ok := triggerLabels[d.Trigger]; ok {
		return l
	}
	return d.Trigger
}

// label says what the deployment does: "Deploy of revision 3", "Removal
// from the cluster", or "Refresh hello_web".
func (d apiDeployment) label() string {
	if d.isRefresh() {
		return "Refresh " + d.service()
	}
	if d.isRestart() {
		return "Restart " + d.service()
	}
	if d.isRemove() || d.RevisionNumber == nil {
		return "Removal from the cluster"
	}
	return "Deploy of " + strings.ToLower(revisionLabel(*d.RevisionNumber))
}

// noun names the deployment in a sentence: "deployment", "removal", or
// "refresh".
func (d apiDeployment) noun() string {
	if d.isRemove() {
		return "removal"
	}
	if d.isRefresh() {
		return "refresh"
	}
	if d.isRestart() {
		return "restart"
	}
	return "deployment"
}

// duration says how long the deployment ran, or "" while it hasn't both
// started and finished.
func (d apiDeployment) duration() string {
	if d.StartedAt == nil || d.FinishedAt == nil {
		return ""
	}
	return formatDuration(d.FinishedAt.Sub(*d.StartedAt))
}

// label names the variable, with the version of its value: "GREETING
// v2", with ", secret" for a secret, and ", Platform" for one of the
// platform's.
func (x apiVariableUsed) label() string {
	label := x.Name + " v" + strconv.FormatInt(x.Version, 10)
	if x.Secret {
		label += ", secret"
	}
	if x.Scope == "platform" {
		label += ", Platform"
	}
	return label
}

// deploymentFailure is why a deployment failed, from its output's last
// line, [mylab] failed: <code>: <message>.
type deploymentFailure struct {
	code, message string
}

// failureOf returns why the deployment whose output is out failed, or
// false when its last line doesn't say.
func failureOf(out string) (deploymentFailure, bool) {
	out = strings.TrimRight(out, "\n")
	last := out[strings.LastIndexByte(out, '\n')+1:]
	rest, ok := strings.CutPrefix(last, failedPrefix)
	if !ok {
		return deploymentFailure{}, false
	}
	code, message, _ := strings.Cut(rest, ": ")
	return deploymentFailure{code: code, message: message}, true
}

// deploymentsAPIPath returns the path, in the API, of the deployments of
// the project's stack with stackID, resourceDeploymentsAPIPath that of its
// resource's, and deploymentAPIPath that of its deployment with id.
func deploymentsAPIPath(projectID, stackID string) string {
	return stackAPIPath(projectID, stackID) + "/deployments"
}

func resourceDeploymentsAPIPath(projectID, resourceID string) string {
	return resourceAPIPath(projectID, resourceID) + "/deployments"
}

func deploymentAPIPath(projectID, id string) string {
	return "/projects/" + url.PathEscape(projectID) + "/deployments/" + url.PathEscape(id)
}

// deployments returns a page of the deployments of the project's stack
// with stackID, newest first, filtered by f, from its cursor on, of up to
// limit.
func (c *apiClient) deployments(projectID, stackID string, f deploymentFilter, limit int) (apiPage[apiDeployment], error) {
	return c.deploymentsAt(deploymentsAPIPath(projectID, stackID), f, limit)
}

// deploymentsAt returns a page of the deployments at path, a stack's or a
// resource's, newest first, filtered by f, from its cursor on, of up to
// limit.
func (c *apiClient) deploymentsAt(path string, f deploymentFilter, limit int) (apiPage[apiDeployment], error) {
	q := f.query()
	q.Set("limit", strconv.Itoa(limit))
	var page apiPage[apiDeployment]
	err := c.call(http.MethodGet, path+"?"+q.Encode(), nil, &page)
	return page, err
}

// deployment returns the project's deployment with id: a 404
// deployment_not_found for one that doesn't exist.
func (c *apiClient) deployment(projectID, id string) (apiDeployment, error) {
	var d apiDeployment
	err := c.call(http.MethodGet, deploymentAPIPath(projectID, id), nil, &d)
	return d, err
}

// deploy starts a deploy of the latest revision of the project's stack
// with stackID, which must be expected, with the idempotency key key, so
// that a post that's sent again starts no other deployment.
func (c *apiClient) deploy(projectID, stackID, key string, expected int64) (apiDeployment, error) {
	var d apiDeployment
	in := map[string]int64{}
	if expected > 0 {
		in["expected_revision"] = expected
	}
	err := c.callWith(http.MethodPost, deploymentsAPIPath(projectID, stackID), http.Header{"Idempotency-Key": {key}}, in, &d)
	return d, err
}

// undeploy starts the removal from the cluster of the project's stack with
// stackID, confirmed by its name, confirm, or records it without
// contacting the cluster, if forget, with the idempotency key key.
func (c *apiClient) undeploy(projectID, stackID, key, confirm string, forget bool) (apiDeployment, error) {
	var d apiDeployment
	in := map[string]any{"confirm": confirm}
	if forget {
		in["forget"] = true
	}
	err := c.callWith(http.MethodPost, stackAPIPath(projectID, stackID)+"/undeploy", http.Header{"Idempotency-Key": {key}}, in, &d)
	return d, err
}

// cancelDeployment cancels the project's deployment with id.
func (c *apiClient) cancelDeployment(projectID, id string) error {
	return c.call(http.MethodPost, deploymentAPIPath(projectID, id)+"/cancel", nil, nil)
}

// deploymentOutput returns the stored output of the project's deployment
// with id, as plain text.
func (c *apiClient) deploymentOutput(projectID, id string) ([]byte, error) {
	return c.text(deploymentAPIPath(projectID, id) + "/output?format=text")
}

// The paths of a stack's deployments' pages, and of its forms that deploy
// it and remove it from the cluster.
func (p apiProject) deploymentsPath(stackID string) string {
	return p.stackPath(stackID) + "/deployments"
}
func (p apiProject) deployPath(stackID string) string      { return p.stackPath(stackID) + "/deploy" }
func (p apiProject) removeStackPath(stackID string) string { return p.stackPath(stackID) + "/remove" }

// deploymentPath returns the path of the page of the project's deployment
// with id.
func (p apiProject) deploymentPath(id string) string {
	return projectPath(p.ID) + "/deployments/" + url.PathEscape(id)
}

// deploymentFilter is the list of deployments' filters, from its query:
// the status and the action, and the API's next_cursor of the page
// before, or "" for the first page.
type deploymentFilter struct {
	status, action, cursor string
}

// deploymentFilterOf returns the filter of r's query, without a status or
// an action that isn't one.
func deploymentFilterOf(r *http.Request) deploymentFilter {
	q := r.URL.Query()
	f := deploymentFilter{status: q.Get("status"), action: q.Get("action"), cursor: q.Get("cursor")}
	if !slices.Contains(runStatuses, f.status) {
		f.status = ""
	}
	if !slices.Contains(deploymentActions, f.action) {
		f.action = ""
	}
	return f
}

// query returns f as a query, with only what's set.
func (f deploymentFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"status": f.status, "action": f.action, "cursor": f.cursor} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f deploymentFilter) filtered() bool { return f.status != "" || f.action != "" }

// deploymentListView is the list of a stack's deployments, or of a
// resource's: a page of them, newest first, with the filters, and the
// links to the next page and back to the first.
type deploymentListView struct {
	project apiProject
	// noun is "stack" or "resource", name its name, ownerPath its page's
	// path, and listPath the path of the list.
	noun, name, ownerPath, listPath string
	filter                          deploymentFilter
	deployments                     []apiDeployment
	// next is the API's next_cursor, or "" on the last page.
	next string
}

// pagePath returns the path of the list's page from cursor, with its
// filters.
func (v deploymentListView) pagePath(cursor string) string {
	f := v.filter
	f.cursor = cursor
	if q := f.query(); len(q) > 0 {
		return v.listPath + "?" + q.Encode()
	}
	return v.listPath
}

// statusField and actionField are the filter's selects.
func (v deploymentListView) statusField() selectField {
	f := selectField{id: "status", name: "status", label: "Status", value: v.filter.status,
		options: []selectOption{{value: "", label: "Any"}}}
	for _, s := range runStatuses {
		f.options = append(f.options, selectOption{value: s, label: strings.ToUpper(s[:1]) + s[1:]})
	}
	return f
}

func (v deploymentListView) actionField() selectField {
	return selectField{id: "action", name: "action", label: "Action", value: v.filter.action,
		options: []selectOption{{value: "", label: "Any"}, {value: actionDeploy, label: "Deploy"}, {value: actionRemove, label: "Removal"},
			{value: actionRefresh, label: "Refresh"}, {value: actionRestart, label: "Restart"}}}
}

// empty is what the list says when it has no deployments.
func (v deploymentListView) empty() string {
	if v.filter.filtered() {
		return "No deployments match the filters."
	}
	return "The " + v.noun + " has never been deployed."
}

// deploymentList serves GET /projects/{id}/stacks/{stack_id}/deployments: a
// page of the stack's deployments, newest first, filtered by its query,
// which a GET form sets, with the link to the next page.
func (s *server) deploymentList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.read") {
		s.notAllowed(w, r, v, deploymentsNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	lv := deploymentListView{
		project: proj, noun: "stack", name: st.Name, ownerPath: proj.stackPath(st.ID), listPath: proj.deploymentsPath(st.ID),
		filter: deploymentFilterOf(r),
	}
	page, err := v.api.deployments(proj.ID, st.ID, lv.filter, stacksPageSize)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.deployments = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, http.StatusOK, deploymentListPage(s.newPage(r, v, "Deployments of "+st.Name), lv))
}

// deployForm is the form that deploys a stack's latest revision, expected,
// with the key that makes its post start one deployment, however often
// it's sent, and what its post failed with.
type deployForm struct {
	key      string
	expected int64
	// adopt is a resource's Adopt existing objects, for a project whose
	// resources may hold cluster-scoped objects (K8S-14), or nil.
	adopt *checkField
	// redeploy is whether the stack's latest deployment applied the same
	// revision, which the button then says it deploys again.
	redeploy bool
	failed   deployFailure
}

// deployFailure is what a deploy's post failed with: the notice, with the
// variables that are missing, each with the way to create it, the
// errors that the Compose file has, or the largest configs and secrets,
// the deployment in progress, and the revision that the form expected,
// whose comparison with the latest the notice links to.
type deployFailure struct {
	notice   *alert
	missing  []missingVar
	problems []fieldProblem
	active   string
	compare  string
	workers  string
}

// deployTarget is what a deploy's or a removal's post is about, a stack or a
// resource, as its refusals name it.
type deployTarget struct {
	// revisionPath returns the path of its revision's page, which compares
	// it with the latest.
	revisionPath func(number int64) string
	// noun is "stack" or "resource", and file names its file: "Compose
	// file" or "file".
	noun, file string
	// invalid is the code of a file that the validation refuses:
	// stack_invalid or resource_invalid.
	invalid string
	// unavailable is a 503 cluster_unavailable's message, and tooLarge a
	// 422 deploy_payload_too_large's.
	unavailable, tooLarge string
}

// stackTarget is the deployTarget of proj's stack with stackID.
func stackTarget(proj apiProject, stackID string) deployTarget {
	return deployTarget{
		revisionPath: func(n int64) string { return proj.revisionPath(stackID, n) },
		noun:         "stack", file: "Compose file", invalid: "stack_invalid",
		unavailable: "No manager of the project's cluster is connected: deploying needs the worker of a server whose cluster role is manager, connected, with control available. Nothing was saved.",
		tooLarge:    "The deploy's request is larger than the protocol's largest message: make the largest configs or secrets smaller.",
	}
}

// deployFailed returns what a deploy's post, or a restore's that deploys,
// tells the viewer when the API refused it with err, for v in proj, of the
// stack with stackID, and the status to answer with. expected is the
// revision that the post expected, for a 409 stale_revision.
func (s *server) deployFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, stackID string, expected int64, err error, title string) (deployFailure, int) {
	return s.deployFailedFor(w, r, v, proj, stackTarget(proj, stackID), expected, err, title)
}

// deployFailedFor is deployFailed, for the stack or the resource that t
// describes.
func (s *server) deployFailedFor(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, t deployTarget, expected int64, err error, title string) (deployFailure, int) {
	var f deployFailure
	status := http.StatusInternalServerError
	e, ok := asAPIError(err)
	if ok {
		status = e.status
	}
	switch {
	case hasCode(err, "stale_revision"):
		f.notice = &alert{kind: noticeWarning, title: title,
			message: "Another revision was saved since the page loaded, and a deployment always applies the latest: check it, then deploy again."}
		f.compare = t.revisionPath(expected)
	case hasCode(err, "deployment_in_progress"):
		for _, p := range e.fields {
			if p.Location == "deployment_id" {
				f.active = proj.deploymentPath(p.Message)
			}
		}
		f.notice = &alert{kind: noticeWarning, title: title,
			message: "A deployment of the " + t.noun + " is queued or running: wait for it to finish, or cancel it."}
	case hasCode(err, "cluster_unavailable"):
		f.notice = &alert{kind: noticeError, title: title, message: t.unavailable}
		if v.perms.canInProject("workers.read") {
			f.workers = proj.workersPath()
		}
	case hasCode(err, "variables_missing"):
		for _, p := range e.fields {
			mv := missingVar{name: p.Message}
			if v.perms.canInProject("variables.create") {
				mv.create = proj.newVariableNamed(p.Message)
			}
			f.missing = append(f.missing, mv)
		}
		f.notice = &alert{kind: noticeError, title: title,
			message: "The " + t.file + " requires variables that neither the project nor the platform has: " +
				"create them, then deploy again."}
	case hasCode(err, t.invalid):
		f.problems = e.fields
		f.notice = &alert{kind: noticeError, title: title,
			message: "The " + t.file + " doesn't pass the master's validation, which may have changed, as when a variable became secret: fix it in a new revision."}
	case hasCode(err, "deploy_payload_too_large"):
		f.problems = e.fields
		f.notice = &alert{kind: noticeError, title: title, message: t.tooLarge}
	default:
		f.notice, status = s.formFailed(w, r, err, title)
	}
	return f, status
}

// deployStack serves POST /projects/{id}/stacks/{stack_id}/deploy: it
// starts a deploy of the stack's latest revision, which the form expects,
// once, with its idempotency key, and goes to the deployment's page.
// Should the API refuse it, the stack's page answers, with why.
func (s *server) deployStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, deployNotAllowed)
		return
	}
	stackID := r.PathValue("stack_id")
	expected, _ := strconv.ParseInt(form.Get("expected_revision"), 10, 64)
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	d, err := v.api.deploy(proj.ID, stackID, key, expected)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Deployment started.", message: d.label() + "."})
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	failed, status := s.deployFailed(w, r, v, proj, stackID, expected, err, "Not deployed.")
	st, ok := s.loadStack(w, r, v, proj, stackID)
	if !ok {
		return
	}
	sv := s.stackPageView(v, proj, st)
	if sv.deploy != nil {
		// The same key: the API keeps only what succeeded, and nothing did.
		sv.deploy.key, sv.deploy.failed = key, failed
	}
	s.renderStack(w, r, v, status, sv)
}

// deploymentView is a deployment's page: the deployment, with the name of
// its stack, if the viewer may read it, its worker's, if the viewer may
// read workers, why it failed, if its output says, what the viewer may do
// with it, and its output, once it has finished, since the page then
// follows no stream.
type deploymentView struct {
	project    apiProject
	deployment apiDeployment
	// alerts are its deployment_failed alert, while it's pending or firing
	// (UI-44), for holders of alerts.read, or nil.
	alerts *targetAlertsView
	// ownerName is the name of its stack, or of its resource, or "" when
	// the page doesn't know it.
	ownerName string
	// workerName is the name of the worker that ran it, or "".
	workerName     string
	canReadWorkers bool
	failure        *deploymentFailure
	output         string
	canCancel      bool
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// path, and the paths below it: the output as text, Cancel, the status,
// which a reset gets, and the streams of the status and the output.
func (v deploymentView) path() string         { return v.project.deploymentPath(v.deployment.ID) }
func (v deploymentView) outputText() string   { return v.path() + "/output.txt" }
func (v deploymentView) cancelPath() string   { return v.path() + "/cancel" }
func (v deploymentView) statusPath() string   { return v.path() + "/status" }
func (v deploymentView) eventsStream() string { return v.path() + "/events" }
func (v deploymentView) outputStream() string { return v.path() + "/output" }

// title is the page's title: "Deployment of hello", "Removal of hello", or
// "Refresh of hello".
func (v deploymentView) title() string {
	name := v.ownerName
	switch {
	case name != "":
	case v.deployment.ResourceID != nil:
		name = "a resource"
	default:
		name = "a stack"
	}
	return strings.ToUpper(v.deployment.noun()[:1]) + v.deployment.noun()[1:] + " of " + name
}

// ownerPath returns the path of the page of the deployment's stack, or of
// its resource.
func (v deploymentView) ownerPath() string {
	if id := v.deployment.resourceID(); id != "" {
		return v.project.resourcePath(id)
	}
	return v.project.stackPath(v.deployment.StackID)
}

// revisionPath returns the path of the page of the revision number of the
// deployment's stack, or of its resource.
func (v deploymentView) revisionPath(number int64) string {
	if id := v.deployment.resourceID(); id != "" {
		return v.project.resourceRevisionPath(id, number)
	}
	return v.project.revisionPath(v.deployment.StackID, number)
}

// workerPath returns the path of the page of the worker that ran the
// deployment, or "" when there's none, or the viewer may not read it.
func (v deploymentView) workerPath() string {
	if v.deployment.WorkerID == nil || !v.canReadWorkers {
		return ""
	}
	return v.project.workerPath(*v.deployment.WorkerID)
}

// workerLabel names the worker that ran the deployment: its name, or its
// ID, or "—" before it has one.
func (v deploymentView) workerLabel() string {
	switch {
	case v.workerName != "":
		return v.workerName
	case v.deployment.WorkerID != nil:
		return *v.deployment.WorkerID
	}
	return "—"
}

// newDeploymentView returns d's page, of proj, for v: with the name of the
// worker that runs it, if v may read workers, and why it failed, from out,
// its output, if it has finished; an output of nil is fetched, for a
// deployment that failed.
func (s *server) newDeploymentView(v *viewer, proj apiProject, d apiDeployment, out []byte) deploymentView {
	dv := deploymentView{
		project: proj, deployment: d, canCancel: v.perms.canInProject("deployments.cancel"),
		canReadWorkers: v.perms.canInProject("workers.read"),
	}
	if d.WorkerID != nil && dv.canReadWorkers {
		wk, err := v.api.worker(proj.ID, *d.WorkerID)
		switch {
		case err == nil:
			dv.workerName = wk.name()
		case statusOf(err) != http.StatusNotFound:
			s.log.Warn("can't get the worker of a deployment", "error", err.Error())
		}
	}
	if d.Status == runFailed {
		if out == nil {
			var err error
			if out, err = v.api.deploymentOutput(proj.ID, d.ID); err != nil {
				s.log.Warn("can't get the output of a failed deployment", "error", err.Error())
			}
		}
		if f, ok := failureOf(string(out)); ok {
			dv.failure = &f
		}
	}
	return dv
}

// loadDeployment returns proj's deployment whose ID the path has. Should
// the API fail, as for one that doesn't exist, it answers with failPage,
// and ok is false.
func (s *server) loadDeployment(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (apiDeployment, bool) {
	d, err := v.api.deployment(proj.ID, r.PathValue("deployment_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiDeployment{}, false
	}
	return d, true
}

// showDeployment serves GET /projects/{id}/deployments/{deployment_id}: the
// deployment, with its status and its output, which follow it live while
// it's active.
func (s *server) showDeployment(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.read") {
		s.notAllowed(w, r, v, deploymentsNotAllowed)
		return
	}
	d, ok := s.loadDeployment(w, r, v, proj)
	if !ok {
		return
	}
	var out []byte
	if !d.active() {
		var err error
		if out, err = v.api.deploymentOutput(proj.ID, d.ID); err != nil {
			s.failPage(w, r, v, err)
			return
		}
	}
	dv := s.newDeploymentView(v, proj, d, out)
	dv.output = string(out)
	// The stack's name, or the resource's, for those who may read it: one
	// that's gone leaves the page without it.
	switch id := d.resourceID(); {
	case id != "" && v.perms.canInProject("resources.read"):
		res, err := v.api.resource(proj.ID, id)
		switch {
		case err == nil:
			dv.ownerName = res.Name
		case statusOf(err) != http.StatusNotFound:
			s.log.Warn("can't get the resource of a deployment", "error", err.Error())
		}
	case id == "" && v.perms.canInProject("stacks.read"):
		st, err := v.api.stack(proj.ID, d.StackID)
		switch {
		case err == nil:
			dv.ownerName = st.Name
		case statusOf(err) != http.StatusNotFound:
			s.log.Warn("can't get the stack of a deployment", "error", err.Error())
		}
	}
	dv.alerts = s.targetAlerts(r, v, proj, alertTarget{"deployment", d.ID})
	dv.notes = projectNotesAbout(v, "deployment", d.ID, "this deployment", d.Notes)
	p := s.newPage(r, v, dv.title())
	p.live = d.active()
	s.render(w, r, http.StatusOK, deploymentPage(p, dv))
}

// deploymentStatus serves GET /projects/{id}/deployments/{deployment_id}/status,
// which the deployment's page gets after a reset of its status's stream:
// the status, fresh.
func (s *server) deploymentStatus(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.read") {
		s.notAllowed(w, r, v, deploymentsNotAllowed)
		return
	}
	d, ok := s.loadDeployment(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deploymentStatusRegion(s.newDeploymentView(v, proj, d, nil)))
}

// deploymentOutputText serves GET …/deployments/{deployment_id}/output.txt:
// the deployment's stored output, as a plain-text download.
func (s *server) deploymentOutputText(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.read") {
		s.notAllowed(w, r, v, deploymentsNotAllowed)
		return
	}
	id := r.PathValue("deployment_id")
	out, err := v.api.deploymentOutput(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", `attachment; filename="deployment-`+safeFileName(id)+`.txt"`)
	_, _ = w.Write(out)
}

// cancelDeployment serves POST …/deployments/{deployment_id}/cancel: it
// cancels the deployment, and sends the browser back to its page, which
// says how it went: one that has finished has nothing to cancel.
func (s *server) cancelDeployment(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("deployments.cancel") {
		s.notAllowed(w, r, v, cancelDeploymentNotAllowed)
		return
	}
	id := r.PathValue("deployment_id")
	err := v.api.cancelDeployment(proj.ID, id)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Deployment cancelled.",
			message: "A queued deployment stops at once; a running one once the worker has stopped it, which may leave the stack partly updated."})
	case hasCode(err, "deployment_finished"):
		s.setFlash(w, alert{kind: noticeInfo, title: "The deployment has finished.", message: "There's nothing to cancel."})
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		a, _ := s.failure(r, err)
		a.title = "Deployment not cancelled."
		s.setFlash(w, a)
	}
	http.Redirect(w, r, proj.deploymentPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
}

// deploymentEvents serves GET …/deployments/{deployment_id}/events: the
// stream of the deployment's status, from the events of the project's
// deployments, of which it sends only the deployment's, each as its
// status, until it finishes.
func (s *server) deploymentEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	projectID, id := r.PathValue("id"), r.PathValue("deployment_id")
	if v != nil && !v.perms.canInProject("deployments.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	proj := apiProject{ID: projectID}
	q := url.Values{"project_id": {projectID}, "type": {"deployment."}}
	s.serveLive(w, r, v, liveFeed{
		path:  "/events?" + q.Encode(),
		fresh: true,
		render: func(e apiEvent) (string, templ.Component, bool) {
			var data struct {
				Resource apiDeployment `json:"resource"`
			}
			if json.Unmarshal(e.data, &data) != nil || data.Resource.ID != id {
				return "", nil, false
			}
			name := deploymentEventName
			if !data.Resource.active() {
				name = runFinishedEvent
			}
			return name, deploymentStatusBody(s.newDeploymentView(v, proj, data.Resource, nil)), true
		},
	})
}

// deploymentOutputStream serves GET …/deployments/{deployment_id}/output:
// the stream of the deployment's output, which replays what's stored, then
// follows, each chunk as text that templ escapes, until it ends.
func (s *server) deploymentOutputStream(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v != nil && !v.perms.canInProject("deployments.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	s.serveLive(w, r, v, liveFeed{
		path:   deploymentAPIPath(r.PathValue("id"), r.PathValue("deployment_id")) + "/output",
		render: renderOutput,
	})
}

// removeStackView is the form that removes a stack from the cluster, once
// its name is typed, with what was typed, whether to forget it, the key
// that makes its post start one removal, and what its post failed with.
type removeStackView struct {
	project apiProject
	stack   apiStackDetail
	key     string
	confirm formField
	forget  checkField
	failed  deployFailure
}

func newRemoveStackView(proj apiProject, st apiStackDetail, form url.Values) removeStackView {
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	return removeStackView{
		project: proj, stack: st, key: key,
		confirm: formField{
			id: "confirm", name: "confirm", label: "Type “" + st.Name + "” to confirm", kind: "text",
			value: strings.TrimSpace(form.Get("confirm")), autocomplete: "off", verbatim: true, required: true,
		},
		forget: checkField{
			id: "forget", name: "forget", value: "true", checked: form.Get("forget") == "true",
			hint: "Only for a cluster that's gone for good: the removal is recorded at once, without contacting any worker, " +
				"and nothing is removed. The stack may then be deleted.",
		},
	}
}

// removeStackForm serves GET /projects/{id}/stacks/{stack_id}/remove: the
// form that removes the stack from the cluster.
func (s *server) removeStackForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.undeploy") {
		s.notAllowed(w, r, v, removeStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, removeStackPage(s.newPage(r, v, "Remove from the cluster"), newRemoveStackView(proj, st, url.Values{})))
}

// removeStack serves POST /projects/{id}/stacks/{stack_id}/remove: it starts
// the stack's removal from the cluster, if the name typed is the stack's,
// once, with the form's idempotency key, and goes to its page.
func (s *server) removeStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("stacks.undeploy") {
		s.notAllowed(w, r, v, removeStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	rv := newRemoveStackView(proj, st, form)
	d, err := v.api.undeploy(proj.ID, st.ID, rv.key, rv.confirm.value, rv.forget.checked)
	const title = "Not removed."
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		a := alert{kind: noticeSuccess, title: "Removal started.", message: "The stack's services, networks, configs and secrets are removed from the cluster."}
		if rv.forget.checked {
			a = alert{kind: noticeSuccess, title: "Stack forgotten.", message: "Nothing was removed from the cluster."}
		}
		s.setFlash(w, a)
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "confirmation_mismatch"):
		rv.confirm.err = "That isn't the stack's name."
		rv.failed.notice = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	default:
		rv.failed, status = s.deployFailed(w, r, v, proj, st.ID, 0, err, title)
		if hasCode(err, "cluster_unavailable") {
			rv.failed.notice.message = "No manager of the project's cluster is connected: removing needs the worker of a server whose cluster role is manager, connected, with control available. " +
				"If the cluster is gone for good, forget the stack instead."
		}
	}
	s.render(w, r, status, removeStackPage(s.newPage(r, v, "Remove from the cluster"), rv))
}
