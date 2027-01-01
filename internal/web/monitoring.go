package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// clusterNotAllowed is the 403 page's message of the cluster's pages.
const clusterNotAllowed = "Seeing the cluster requires the permission monitoring.read."

// serviceRefresh is how often a service's drawer gets itself again. The
// API reuses a view's answer for 2 seconds, so polling faster would show
// nothing newer.
const serviceRefresh = 2 * time.Second

// The ids of a service's drawer, and of its region that polls.
const (
	serviceDrawerID = "service-drawer"
	servicePanelID  = "service-panel"
)

// apiSource is the worker that answered a view of the cluster, and its
// server.
type apiSource struct {
	WorkerID   string `json:"worker_id"`
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
}

// apiObserved says when, and from where, a view of the cluster came: every
// view is a live answer of a manager's worker, which the master doesn't
// keep.
type apiObserved struct {
	ObservedAt time.Time `json:"observed_at"`
	Source     apiSource `json:"source"`
}

// apiRef names a resource of the project: a node's server, or a stack's
// definition.
type apiRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// apiClusterList is a list of the cluster's view, which is one live read:
// it has no next page, and Truncated says whether the answer's size limit
// left items out.
type apiClusterList[T any] struct {
	Items     []T  `json:"items"`
	Truncated bool `json:"truncated"`
	apiObserved
}

// apiClusterNode is a node of the cluster, with the project's server that
// its labels name, and that server's worker, if it has one.
type apiClusterNode struct {
	ID            string `json:"id"`
	Hostname      string `json:"hostname"`
	Role          string `json:"role"`
	Availability  string `json:"availability"`
	State         string `json:"state"`
	Message       string `json:"message"`
	Address       string `json:"address"`
	EngineVersion string `json:"engine_version"`
	Leader        bool   `json:"leader"`
	// Reachability is a manager's, or nil for a worker node.
	Reachability *string `json:"reachability"`
	Server       *apiRef `json:"server"`
	Worker       *struct {
		ID        string `json:"id"`
		Connected bool   `json:"connected"`
	} `json:"worker"`
}

// apiReplicas are how many of a stack's or a service's tasks run, of how
// many are desired, and, for a job, have completed.
type apiReplicas struct {
	Running   int `json:"running"`
	Desired   int `json:"desired"`
	Completed int `json:"completed"`
}

// apiClusterStack is a stack in the cluster: what it has, its health, and
// the project's stack of its name, if there's one.
type apiClusterStack struct {
	Name       string      `json:"name"`
	Services   int         `json:"services"`
	Networks   int         `json:"networks"`
	Configs    int         `json:"configs"`
	Secrets    int         `json:"secrets"`
	Replicas   apiReplicas `json:"replicas"`
	Definition *apiRef     `json:"definition"`
	Health     string      `json:"health"`
}

// apiServiceUpdate is a service's latest update, as Swarm has it.
type apiServiceUpdate struct {
	State       string     `json:"state"`
	Message     string     `json:"message"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// apiClusterService is a service in the cluster.
type apiClusterService struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Stack *string `json:"stack"`
	Image string  `json:"image"`
	// ImageDigest is the digest that the service's spec pins (MON-04), or
	// nil when it isn't pinned, or the worker is older than MON-04.
	ImageDigest *string `json:"image_digest"`
	// Mode is replicated, global, replicated-job or global-job.
	Mode     string      `json:"mode"`
	Replicas apiReplicas `json:"replicas"`
	// Update is nil for a service that was never updated.
	Update    *apiServiceUpdate `json:"update"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Health    string            `json:"health"`
}

// apiServicePort is a port that a service publishes.
type apiServicePort struct {
	Protocol      string `json:"protocol"`
	TargetPort    int    `json:"target_port"`
	PublishedPort int    `json:"published_port"`
	PublishMode   string `json:"publish_mode"`
}

// apiServiceMount is a mount of a service's tasks.
type apiServiceMount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// apiFileRef is a config or a secret that a service's tasks get as a
// file.
type apiFileRef struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// apiServiceDetail is a service, with what its spec says, masked: the
// environment's names, never its values.
type apiServiceDetail struct {
	apiClusterService
	Ports       []apiServicePort  `json:"ports"`
	Networks    []string          `json:"networks"`
	Mounts      []apiServiceMount `json:"mounts"`
	Configs     []apiFileRef      `json:"configs"`
	Secrets     []apiFileRef      `json:"secrets"`
	EnvNames    []string          `json:"env_names"`
	Command     []string          `json:"command"`
	Args        []string          `json:"args"`
	Constraints []string          `json:"constraints"`
	// PreviousImage and PreviousImageDigest are the previous spec's: what
	// a rollback returns to, nil without one.
	PreviousImage       *string `json:"previous_image"`
	PreviousImageDigest *string `json:"previous_image_digest"`
	// UpdateConfig is how Swarm replaces its tasks, nil without one: what a
	// restart says (DEP-12).
	UpdateConfig *apiUpdateConfig `json:"update_config"`
	apiObserved
}

// apiTask is a task of a service.
type apiTask struct {
	ID           string     `json:"id"`
	Slot         int        `json:"slot"`
	NodeID       string     `json:"node_id"`
	NodeHostname string     `json:"node_hostname"`
	ContainerID  string     `json:"container_id"`
	DesiredState string     `json:"desired_state"`
	State        string     `json:"state"`
	Message      string     `json:"message"`
	Error        string     `json:"error"`
	ExitCode     *int       `json:"exit_code"`
	UpdatedAt    time.Time  `json:"updated_at"`
	CreatedAt    *time.Time `json:"created_at"`
	// ImageDigest is the digest that the task's own spec pins, which its
	// container was created from, or nil.
	ImageDigest *string `json:"image_digest"`
}

// monitoringAPIPath returns the path, in the API, of a view of the
// project's cluster, rest, such as "cluster/nodes".
func monitoringAPIPath(projectID, rest string) string {
	return "/projects/" + url.PathEscape(projectID) + "/" + rest
}

// clusterNodes returns the cluster's nodes.
func (c *apiClient) clusterNodes(projectID string) (apiClusterList[apiClusterNode], error) {
	var l apiClusterList[apiClusterNode]
	err := c.call(http.MethodGet, monitoringAPIPath(projectID, "cluster/nodes"), nil, &l)
	return l, err
}

// clusterStacks returns the stacks in the cluster.
func (c *apiClient) clusterStacks(projectID string) (apiClusterList[apiClusterStack], error) {
	var l apiClusterList[apiClusterStack]
	err := c.call(http.MethodGet, monitoringAPIPath(projectID, "cluster/stacks"), nil, &l)
	return l, err
}

// clusterServices returns the cluster's services, those of the stack named
// stack, unless it's "".
func (c *apiClient) clusterServices(projectID, stack string) (apiClusterList[apiClusterService], error) {
	path := monitoringAPIPath(projectID, "services")
	if stack != "" {
		path += "?" + url.Values{"stack": {stack}}.Encode()
	}
	var l apiClusterList[apiClusterService]
	err := c.call(http.MethodGet, path, nil, &l)
	return l, err
}

// clusterService returns the cluster's service with id: a 404
// service_not_found when there's none.
func (c *apiClient) clusterService(projectID, id string) (apiServiceDetail, error) {
	var d apiServiceDetail
	err := c.call(http.MethodGet, monitoringAPIPath(projectID, "services/"+url.PathEscape(id)), nil, &d)
	return d, err
}

// serviceTasks returns the tasks of the service with id, the finished ones
// too, which the cluster still keeps, if history.
func (c *apiClient) serviceTasks(projectID, id string, history bool) (apiClusterList[apiTask], error) {
	path := monitoringAPIPath(projectID, "services/"+url.PathEscape(id)+"/tasks")
	if history {
		path += "?history=true"
	}
	var l apiClusterList[apiTask]
	err := c.call(http.MethodGet, path, nil, &l)
	return l, err
}

// The paths of the Cluster page (UI-28), and of its stream: the
// overview's, whose snapshots refresh it.
func (p apiProject) clusterPath() string       { return projectPath(p.ID) + "/cluster" }
func (p apiProject) clusterEventsPath() string { return projectPath(p.ID) + "/monitoring/events" }

// clusterStore returns the key under which the browser remembers which
// groups of the project's Cluster page, its stacks or its namespaces, the
// user left open (keep-open.js).
func (p apiProject) clusterStore() string { return "mylab.cluster." + p.ID }

// stackAnchorPath returns the path of the Cluster page, at the stack
// named stack.
func (p apiProject) stackAnchorPath(stack string) string {
	return p.clusterPath() + "#" + stackAnchor(stack)
}

// servicePath returns the path of the Cluster page with the drawer of the
// service with id open, with its finished tasks if history.
func (p apiProject) servicePath(id string, history bool) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(id) + serviceQuery(history)
}

// servicePanelPath returns the path of the service's drawer's region
// alone, which the drawer polls.
func (p apiProject) servicePanelPath(id string, history bool) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(id) + "/panel" + serviceQuery(history)
}

func serviceQuery(history bool) string {
	if history {
		return "?history=true"
	}
	return ""
}

// clusterDown returns the notice that a view of the cluster shows in place
// of what the API couldn't give: a 503 cluster_unavailable, with the API's
// detail, which has the cluster's own message when there's one, such as
// Docker's without a leader, or a 504 worker_timeout. It's nil for any
// other error.
func clusterDown(err error) *alert {
	e, ok := asAPIError(err)
	switch {
	case !ok:
		return nil
	case e.code == "cluster_unavailable":
		return &alert{kind: noticeError, title: "The cluster is unavailable.", message: sentence(e.detail) + " Nothing is shown from before: every view is the cluster's live answer."}
	case e.code == "worker_timeout":
		return &alert{kind: noticeError, title: "The cluster didn't answer in time.", message: sentence(e.detail)}
	}
	return nil
}

// healthOf returns how a stack's or a service's health shows: its icon and
// its label.
func healthOf(health string) (status, string) {
	switch health {
	case "ok":
		return statusSuccess, "Healthy"
	case "degraded":
		return statusWarning, "Degraded"
	case "down":
		return statusFailed, "Down"
	case "scaled_to_zero":
		return statusInactive, "Scaled to zero"
	case "job":
		return statusInactive, "Job"
	case "empty":
		return statusInactive, "Empty"
	}
	return statusInactive, health
}

// availabilityLabel says a node's availability: Active, Paused or
// Draining.
func availabilityLabel(availability string) string {
	switch availability {
	case "pause":
		return "Paused"
	case "drain":
		return "Draining"
	}
	return capitalized(availability)
}

// updateOf returns how a service's latest update shows: its icon and its
// label, Rolling back for rollback_started.
func updateOf(u apiServiceUpdate) (status, string) {
	switch u.State {
	case "updating":
		return statusPending, "Updating"
	case "completed":
		return statusSuccess, "Completed"
	case "paused":
		return statusWarning, "Paused"
	case "rollback_started":
		return statusWarning, "Rolling back"
	case "rollback_paused":
		return statusWarning, "Rollback paused"
	case "rollback_completed":
		return statusWarning, "Rolled back"
	}
	return statusInactive, capitalized(strings.ReplaceAll(u.State, "_", " "))
}

// taskStateOf returns how a task's state shows.
func taskStateOf(state string) (status, string) {
	switch state {
	case "running":
		return statusSuccess, "Running"
	case "failed", "rejected":
		return statusFailed, capitalized(state)
	case "complete", "shutdown", "remove", "orphaned":
		return statusInactive, capitalized(state)
	}
	return statusPending, capitalized(state)
}

// capitalized returns s with its first letter upper-case.
func capitalized(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// isJob reports whether the service is a job, whose tasks complete.
func (s apiClusterService) isJob() bool { return strings.HasSuffix(s.Mode, "-job") }

// replicasText says how many of the service's tasks run, of how many are
// desired: "2 of 3 running", or, for a job, "1 of 2 completed".
func (s apiClusterService) replicasText() string {
	if s.isJob() {
		return strconv.Itoa(s.Replicas.Completed) + " of " + strconv.Itoa(s.Replicas.Desired) + " completed"
	}
	return strconv.Itoa(s.Replicas.Running) + " of " + strconv.Itoa(s.Replicas.Desired) + " running"
}

// taskName names a task of the service as Docker does: the service's name
// and the task's slot, or, for a global service's, its node's ID.
func (s apiClusterService) taskName(t apiTask) string {
	if t.Slot > 0 {
		return s.Name + "." + strconv.Itoa(t.Slot)
	}
	return s.Name + "." + shortID(t.NodeID)
}

// modeLabel says the service's mode: Replicated, Global, Replicated job
// or Global job.
func (s apiClusterService) modeLabel() string {
	return capitalized(strings.ReplaceAll(s.Mode, "-", " "))
}

// stackName returns the name of the service's stack, or "".
func (s apiClusterService) stackName() string {
	if s.Stack == nil {
		return ""
	}
	return *s.Stack
}

// portText says a published port: "8000:80/tcp, ingress".
func (p apiServicePort) text() string {
	t := strconv.Itoa(p.TargetPort) + "/" + p.Protocol
	if p.PublishedPort != 0 {
		t = strconv.Itoa(p.PublishedPort) + ":" + t
	}
	if p.PublishMode != "" {
		t += ", " + p.PublishMode
	}
	return t
}

// mountText says a mount: "volume data → /var/lib/data, read-only".
func (m apiServiceMount) text() string {
	t := m.Type + " " + m.Source + " → " + m.Target
	if m.ReadOnly {
		t += ", read-only"
	}
	return t
}

// shellSafe matches an argument that a shell takes as it is, unquoted.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./=:@,+%^-]+$`)

// shellJoin returns args as one shell command line: each argument that a
// shell wouldn't take as it is in single quotes, a single quote in it
// closing them, escaped with a backslash, and opening them again.
func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		if shellSafe.MatchString(a) {
			quoted[i] = a
		} else {
			quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(quoted, " ")
}

// shortDigest returns a digest as the drawer shows it: sha256: and its
// first 12 hex characters.
func shortDigest(d string) string {
	algo, hex, ok := strings.Cut(d, ":")
	if !ok {
		return d
	}
	return algo + ":" + hex[:min(12, len(hex))]
}

// digestValue returns the digest, or "" for none.
func digestValue(d *string) string {
	if d == nil {
		return ""
	}
	return *d
}

// showsPrevious reports whether the drawer shows the service's previous
// image: when the previous spec's image or digest differs from the
// current one's.
func (d serviceDrawer) showsPrevious() bool {
	p := d.detail.PreviousImage
	return p != nil && (*p != d.detail.Image || digestValue(d.detail.PreviousImageDigest) != digestValue(d.detail.ImageDigest))
}

// oldImage reports whether the task runs another image digest than the
// service's spec pins, as during a rolling update, or a task stuck on the
// old image.
func (d serviceDrawer) oldImage(t apiTask) bool {
	return digestValue(t.ImageDigest) != digestValue(d.detail.ImageDigest)
}

// shortID returns the first 12 characters of an ID, as Docker shows a
// container's or a task's.
func shortID(id string) string { return id[:min(12, len(id))] }

// idTitle names the task by its whole ID, and its container by its short
// one, as docker ps shows it: the Tasks table shows the task's short ID,
// which its log lines show too (#257).
func (t apiTask) idTitle() string {
	if t.ContainerID == "" {
		return "Task " + t.ID + ", no container"
	}
	return "Task " + t.ID + ", container " + shortID(t.ContainerID)
}

// observedView is when, and by which server's worker, a view was observed.
type observedView struct {
	at     time.Time
	server string
}

func observedOf(o apiObserved) observedView {
	return observedView{at: o.ObservedAt, server: o.Source.ServerName}
}

// serviceDrawer is a service's drawer, over the Cluster page: the service
// and its tasks, the finished ones too if history, live, or the notice of
// why the cluster couldn't answer.
type serviceDrawer struct {
	project apiProject
	id      string
	history bool
	detail  apiServiceDetail
	tasks   apiClusterList[apiTask]
	down    *alert
	// canLogs links to the service's logs, canSession to its terminal and
	// its running tasks', canRefresh to Pull latest image, and canRestart
	// to Restart (DEP-12).
	canLogs, canSession, canRefresh, canRestart bool
	// webhook is its Webhook section, for holders of webhooks.manage, or
	// nil.
	webhook *webhookSection
	// alerts are its alerts that are pending or firing (UI-44), for
	// holders of alerts.read, or nil.
	alerts *targetAlertsView
	// status is the page's, when a post that failed renders the drawer, or
	// 0 for 200.
	status int
}

// name is the service's name, or its ID while the drawer doesn't know it.
func (d serviceDrawer) name() string {
	if d.detail.Name != "" {
		return d.detail.Name
	}
	return d.id
}

// closePath, panelPath and historyLinks are the drawer's links: back to
// the Cluster page, its region, and its tasks' switch.
func (d serviceDrawer) closePath() string { return d.project.clusterPath() }
func (d serviceDrawer) panelPath() string { return d.project.servicePanelPath(d.id, d.history) }

func (d serviceDrawer) historyLinks() []switchLink {
	return []switchLink{
		{label: "Current", href: d.project.servicePath(d.id, false), current: !d.history},
		{label: "With finished", href: d.project.servicePath(d.id, true), current: d.history},
	}
}

// trigger is the hx-trigger of the drawer's region.
func (d serviceDrawer) trigger() string {
	return "every " + strconv.FormatInt(serviceRefresh.Milliseconds(), 10) + "ms"
}

// serviceGone is the notice of a service whose drawer closes, since the
// cluster no longer has it.
var serviceGone = alert{kind: noticeInfo, title: "The service is gone.",
	message: "The cluster no longer has it: it was removed, or its stack was, so its drawer closed."}

// loadDrawer returns the drawer of the service whose ID r's path has, from
// the cluster: its detail, then its tasks. gone reports a service that
// the cluster doesn't have; err is any other error but the cluster's
// being down, which the drawer shows.
func loadDrawer(r *http.Request, v *viewer, proj apiProject) (d serviceDrawer, gone bool, err error) {
	q := r.URL.Query()
	d = serviceDrawer{project: proj, id: r.PathValue("service_id"), history: q.Get("history") == "true",
		canSession: v.perms.canInProject("container_sessions.create")}
	if d.detail, err = v.api.clusterService(proj.ID, d.id); err == nil {
		d.tasks, err = v.api.serviceTasks(proj.ID, d.id, d.history)
	}
	switch {
	case err == nil:
		return d, false, nil
	case hasCode(err, "service_not_found"):
		return d, true, nil
	}
	if d.down = clusterDown(err); d.down != nil {
		return d, false, nil
	}
	return d, false, err
}

// showService serves GET /projects/{id}/services/{service_id}: the Cluster
// page, with the service's drawer open, which refreshes live. A service
// that the cluster doesn't have goes to the Cluster page, with a notice.
func (s *server) showService(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadDrawer(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone:
		s.setFlash(w, serviceGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.showDrawer(w, r, v, proj, d, nil)
}

// servicePanel serves GET /projects/{id}/services/{service_id}/panel, which
// the service's drawer polls: its region alone, fresh, or the notice of
// why the cluster couldn't answer, which the next poll may replace. A
// service that the cluster no longer has closes the drawer: htmx goes to
// the list (HX-Redirect), which shows a notice.
func (s *server) servicePanel(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadDrawer(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone && isHTMX(r):
		s.setFlash(w, serviceGone)
		w.Header().Set("HX-Redirect", d.closePath())
		w.WriteHeader(http.StatusOK)
		return
	case gone:
		s.setFlash(w, serviceGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.render(w, r, http.StatusOK, servicePanel(d))
}
