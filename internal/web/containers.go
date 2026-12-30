package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The containers of a bare-metal project's servers (P45): their list, on
// the project's Containers page and on each server's, a restart, and the
// logs and the terminal of one, which logs.go and terminal.go show. The UI
// creates, starts, stops and deletes none.

// The 403 pages' messages.
const (
	containersNotAllowed       = "Seeing the servers' containers requires the permission monitoring.read."
	containerRestartNotAllowed = "Restarting a container requires the permission deployments.create."
	containerLogsNotAllowed    = "Seeing containers' logs requires the permission logs.read."
)

// containersPageSize is how many containers a page of the list has.
const containersPageSize = 50

// noComposeProject is the filter of the containers of no Compose project,
// as the API has it.
const noComposeProject = "-"

// containerStates are the states that the filter offers: Docker's.
var containerStates = []selectOption{
	{value: "running", label: "Running"}, {value: "restarting", label: "Restarting"}, {value: "paused", label: "Paused"},
	{value: "exited", label: "Exited"}, {value: "created", label: "Created"}, {value: "removing", label: "Being removed"},
	{value: "dead", label: "Dead"},
}

// apiContainerPort is a port of a container: published on the server, or,
// without a host port, only exposed.
type apiContainerPort struct {
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// label shows the port as docker ps does: 0.0.0.0:8080->80/tcp, or 80/tcp.
func (p apiContainerPort) label() string {
	inner := strconv.Itoa(p.ContainerPort) + "/" + plainText(p.Protocol)
	if p.HostPort == 0 {
		return inner
	}
	ip := plainText(p.HostIP)
	if strings.Contains(ip, ":") {
		ip = "[" + ip + "]"
	}
	return ip + ":" + strconv.Itoa(p.HostPort) + "->" + inner
}

// apiContainer is a container of a server, as its Docker has it now. Its
// name, its image and its labels are its author's text, which the page
// shows as plain text.
type apiContainer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	Server struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"server"`
	Compose *struct {
		Project string `json:"project"`
		Service string `json:"service"`
	} `json:"compose"`
	State        string             `json:"state"`
	Health       *string            `json:"health"`
	ExitCode     *int               `json:"exit_code"`
	Ports        []apiContainerPort `json:"ports"`
	RestartCount *int               `json:"restart_count"`
	CreatedAt    time.Time          `json:"created_at"`
	StartedAt    *time.Time         `json:"started_at"`
	FinishedAt   *time.Time         `json:"finished_at"`
}

// name returns the container's name as plain text, or its short ID when
// it has none.
func (c apiContainer) name() string {
	if n := plainText(c.Name); n != "" {
		return n
	}
	return shortID(c.ID)
}

// composeProject and composeService name its Compose project and service,
// or are "".
func (c apiContainer) composeProject() string {
	if c.Compose == nil {
		return ""
	}
	return c.Compose.Project
}

func (c apiContainer) composeService() string {
	if c.Compose == nil {
		return ""
	}
	return plainText(c.Compose.Service)
}

// restartable reports whether a restart may restart it: a running one, or
// one that Docker keeps restarting. The API starts no stopped container.
func (c apiContainer) restartable() bool { return c.State == "running" || c.State == "restarting" }

// statusOf returns the icon and the label of its state.
func (c apiContainer) statusOf() (status, string) {
	label := c.State
	if i := slices.IndexFunc(containerStates, func(o selectOption) bool { return o.value == c.State }); i >= 0 {
		label = containerStates[i].label
	}
	switch c.State {
	case "running":
		if c.Health != nil && *c.Health == "unhealthy" {
			return statusFailed, label
		}
		return statusSuccess, label
	case "restarting":
		return statusWarning, label
	case "dead":
		return statusFailed, label
	case "exited":
		if c.ExitCode != nil {
			label += " with code " + strconv.Itoa(*c.ExitCode)
		}
	}
	return statusInactive, label
}

// healthLabel says what its health check says, or is "" without one.
func (c apiContainer) healthLabel() string {
	if c.Health == nil {
		return ""
	}
	switch *c.Health {
	case "healthy":
		return "Healthy"
	case "unhealthy":
		return "Unhealthy"
	case "starting":
		return "Health check starting"
	}
	return *c.Health
}

// restarts is how often its restart policy restarted it, or "".
func (c apiContainer) restarts() string {
	if c.RestartCount == nil {
		return ""
	}
	return strconv.Itoa(*c.RestartCount)
}

// runsFor says how long it has run by at, or is "" when it doesn't run.
func (c apiContainer) runsFor(at time.Time) string {
	if c.StartedAt == nil || c.State != "running" && c.State != "paused" {
		return ""
	}
	return roughDuration(at.Sub(*c.StartedAt))
}

// roughDuration says how long d is with its two largest units: 3d 4h.
func roughDuration(d time.Duration) string {
	d = max(d, 0)
	days, hours, minutes, seconds := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

// apiContainerServer is a server that the list asked, with why it can't
// say what it runs, or nil.
type apiContainerServer struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Containers int    `json:"containers"`
	Truncated  bool   `json:"truncated"`
	Error      *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// apiContainerList is a page of containers, with the servers asked.
type apiContainerList struct {
	apiPage[apiContainer]
	Servers         []apiContainerServer `json:"servers"`
	ComposeProjects []string             `json:"compose_projects"`
	ObservedAt      time.Time            `json:"observed_at"`
}

// containerFilter is the filter of the list, from its query.
type containerFilter struct {
	serverID, composeProject, state, cursor string
}

// containerFilterOf returns the filter of q. A state that Docker hasn't is
// none.
func containerFilterOf(q url.Values) containerFilter {
	f := containerFilter{serverID: q.Get("server_id"), composeProject: q.Get("compose_project"), state: q.Get("state"),
		cursor: q.Get("cursor")}
	if !slices.ContainsFunc(containerStates, func(o selectOption) bool { return o.value == f.state }) {
		f.state = ""
	}
	return f
}

// query returns f as a query, the page's and the API's, with only what's
// set.
func (f containerFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"server_id": f.serverID, "compose_project": f.composeProject,
		"state": f.state, "cursor": f.cursor} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f containerFilter) filtered() bool {
	return f.serverID != "" || f.composeProject != "" || f.state != ""
}

// containerAPIPath returns the path, in the API, of the server's container
// with containerID, or, with a rest, such as /restart, of what's below it.
func containerAPIPath(projectID, serverID, containerID, rest string) string {
	return "/projects/" + url.PathEscape(projectID) + "/servers/" + url.PathEscape(serverID) + "/containers/" +
		url.PathEscape(containerID) + rest
}

// containers returns a page of the containers of the project's servers.
func (c *apiClient) containers(projectID string, f containerFilter) (apiContainerList, error) {
	q := f.query()
	q.Set("limit", strconv.Itoa(containersPageSize))
	var list apiContainerList
	err := c.call(http.MethodGet, "/projects/"+url.PathEscape(projectID)+"/containers?"+q.Encode(), nil, &list)
	return list, err
}

// container returns the server's container with containerID.
func (c *apiClient) container(projectID, serverID, containerID string) (apiContainer, error) {
	var out apiContainer
	err := c.call(http.MethodGet, containerAPIPath(projectID, serverID, containerID, ""), nil, &out)
	return out, err
}

// restartContainer restarts the server's container with containerID, and
// returns once it runs again.
func (c *apiClient) restartContainer(projectID, serverID, containerID string) error {
	return c.call(http.MethodPost, containerAPIPath(projectID, serverID, containerID, "/restart"), nil, nil)
}

// containersPath returns the path of the project's Containers page, and
// containerPath that of what's below a server's container: /logs, /restart
// or /terminal.
func (p apiProject) containersPath() string { return projectPath(p.ID) + "/containers" }

func (p apiProject) containerPath(serverID, containerID, rest string) string {
	return p.containersPath() + "/" + url.PathEscape(serverID) + "/" + url.PathEscape(containerID) + rest
}

// isBareMetal reports whether the project's servers run containers in no
// cluster, which the project shows (P45).
func (p apiProject) isBareMetal() bool { return p.ClusterType == typeBareMetal }

// inBareMetalProject is inProject for the pages of the servers'
// containers: a project of another type has none, and they're the 404 page
// there.
func (s *server) inBareMetalProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.isBareMetal() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// inContainerProject is inProject for the pages of what has containers: a
// cluster, or a bare-metal project's servers.
func (s *server) inContainerProject(h projectHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		if !proj.hasCluster() && !proj.isBareMetal() {
			s.notFound(w, r, v)
			return
		}
		h(w, r, v, proj)
	})
}

// containerGroup is the containers of one Compose project of one server,
// or those of the server in no Compose project, whose project is "".
type containerGroup struct {
	id, server, serverID, project string
	list                          []apiContainer
}

// title names the group.
func (g containerGroup) title() string {
	if g.project == "" {
		return "No Compose project"
	}
	return plainText(g.project)
}

// containerGroups groups list, which the API orders by server and Compose
// project.
func containerGroups(list []apiContainer) []containerGroup {
	var groups []containerGroup
	for _, c := range list {
		project := c.composeProject()
		if n := len(groups); n == 0 || groups[n-1].serverID != c.Server.ID || groups[n-1].project != project {
			groups = append(groups, containerGroup{id: "containers-" + strconv.Itoa(len(groups)+1),
				server: c.Server.Name, serverID: c.Server.ID, project: project})
		}
		g := &groups[len(groups)-1]
		g.list = append(g.list, c)
	}
	return groups
}

// containerListView is the containers that a page shows, the project's
// Containers page or a server's: the list, how each server answered, and
// what the viewer may do.
type containerListView struct {
	project apiProject
	filter  containerFilter
	list    apiContainerList
	// servers are the project's servers, which the filter lists, or those
	// that the list asked for who may not read the project's.
	servers []selectOption
	// onServer is a server's page, whose list has no filter, and whose
	// server needs no naming.
	onServer bool
	// failed is why there's no list, or nil.
	failed *alert

	canLogs, canRestart, canTerminal, canInstall bool
}

func newContainerListView(v *viewer, proj apiProject, f containerFilter) containerListView {
	return containerListView{project: proj, filter: f, canLogs: v.perms.canInProject("logs.read"),
		canRestart:  v.perms.canInProject("deployments.create"),
		canTerminal: v.perms.canInProject("container_sessions.create"), canInstall: canInstallWorkers(v.perms)}
}

// groups are the list's containers by server and Compose project.
func (v containerListView) groups() []containerGroup { return containerGroups(v.list.Items) }

// answered returns how many of the servers said what they run.
func (v containerListView) answered() int {
	n := 0
	for _, s := range v.list.Servers {
		if s.Error == nil {
			n++
		}
	}
	return n
}

// empty says why the list has no containers, when servers answered: never
// for those that couldn't, whose notices say why. "" says nothing.
func (v containerListView) empty() string {
	answered := v.answered()
	switch {
	case len(v.list.Items) > 0 || answered == 0:
		return ""
	case v.filter.cursor != "":
		return "No more containers."
	case v.filter.composeProject != "" || v.filter.state != "":
		return "No containers match the filters."
	case len(v.list.Servers) == 1:
		return "The server has no containers."
	case answered < len(v.list.Servers):
		return "The servers that answered have no containers."
	}
	return "The project's servers have no containers."
}

// serverNotice says why a server can't say what it runs, for its notice.
func (v containerListView) serverNotice(srv apiContainerServer) alert {
	a := alert{kind: noticeWarning, title: srv.Name + " can't say which containers it has.",
		message: sentence(srv.Error.Message), code: srv.Error.Code}
	if srv.Error.Code == "docker_access_off" {
		a.kind, a.title = noticeInfo, "myLab doesn't manage the containers of "+srv.Name+"."
	}
	return a
}

// installFixes reports whether worker-install is what the server's error
// asks for, so that its notice links to it, for those who may run it.
func (v containerListView) installFixes(srv apiContainerServer) bool {
	return v.canInstall && slices.Contains([]string{"docker_access_off", "worker_missing", "worker_outdated"}, srv.Error.Code)
}

// path returns the path of the page with f.
func (v containerListView) path(f containerFilter) string {
	path := v.project.containersPath()
	if q := f.query(); len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

// nextPath and firstPath are the paths of the next page, and of the first,
// with the same filters.
func (v containerListView) nextPath() string {
	f := v.filter
	f.cursor = *v.list.NextCursor
	return v.path(f)
}

func (v containerListView) firstPath() string {
	f := v.filter
	f.cursor = ""
	return v.path(f)
}

// serverField, composeField and stateField are the filter's selects. A
// value that the list doesn't have is an option of its own, so that the
// filter shows what it is.
func (v containerListView) serverField() selectField {
	return withValue(selectField{id: "server_id", name: "server_id", label: "Server", value: v.filter.serverID,
		options: append([]selectOption{{value: "", label: "Any"}}, v.servers...)})
}

func (v containerListView) composeField() selectField {
	f := selectField{id: "compose_project", name: "compose_project", label: "Compose project", value: v.filter.composeProject,
		options: []selectOption{{value: "", label: "Any"}, {value: noComposeProject, label: "None"}}}
	for _, p := range v.list.ComposeProjects {
		f.options = append(f.options, selectOption{value: p, label: plainText(p)})
	}
	return withValue(f)
}

func (v containerListView) stateField() selectField {
	return selectField{id: "state", name: "state", label: "State", value: v.filter.state,
		options: append([]selectOption{{value: "", label: "Any"}}, containerStates...)}
}

// withValue returns f with its value among its options.
func withValue(f selectField) selectField {
	if !slices.ContainsFunc(f.options, func(o selectOption) bool { return o.value == f.value }) {
		f.options = append(f.options, selectOption{value: f.value, label: plainText(f.value)})
	}
	return f
}

// containerList serves GET /projects/{id}/containers: a page of the
// containers of the project's servers, filtered by its query, which a GET
// form sets, so that a filtered view is a link. A server that can't say
// what it runs has a notice, with why and what to do.
func (s *server) containerList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, containersNotAllowed)
		return
	}
	lv := newContainerListView(v, proj, containerFilterOf(r.URL.Query()))
	var err error
	if lv.list, err = v.api.containers(proj.ID, lv.filter); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	srvs, err := s.projectServers(v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	for _, srv := range srvs {
		lv.servers = append(lv.servers, selectOption{value: srv.ID, label: srv.Name})
	}
	if srvs == nil {
		for _, srv := range lv.list.Servers {
			lv.servers = append(lv.servers, selectOption{value: srv.ID, label: srv.Name})
		}
	}
	p := s.newPage(r, v, "Containers")
	p.wide = true
	s.render(w, r, http.StatusOK, containersPage(p, lv))
}

// serverContainers returns the containers of a bare-metal project's
// server, for its page, or nil when the viewer may not see them, or the
// project is of another type. A failure is the section's notice.
func (s *server) serverContainers(r *http.Request, v *viewer, proj apiProject, serverID string) *containerListView {
	if !proj.isBareMetal() || !v.perms.canInProject("monitoring.read") {
		return nil
	}
	lv := newContainerListView(v, proj, containerFilter{serverID: serverID})
	lv.onServer = true
	var err error
	if lv.list, err = v.api.containers(proj.ID, lv.filter); err != nil {
		a, _ := s.failure(r, err)
		a.title = "The containers can't be shown."
		lv.failed = &a
	}
	return &lv
}

// containerDown is the notice of an error that says why the container's
// server can't answer, or that Docker refused, or nil for another error.
func containerDown(err error) *alert {
	e, ok := asAPIError(err)
	if !ok {
		return nil
	}
	switch e.code {
	case "worker_missing", "worker_disconnected", "worker_outdated", "worker_busy", "worker_timeout", "docker_missing",
		"docker_access_off", "docker_unavailable":
		return &alert{kind: noticeError, title: "The server can't answer.", message: sentence(e.detail), code: e.code}
	case "docker_error":
		return &alert{kind: noticeError, title: "Docker refused.", message: sentence(e.detail), code: e.code}
	}
	return nil
}

// containerGone is the flash of a container that its server no longer has.
var containerGone = alert{kind: noticeInfo, title: "The container is gone.",
	message: "Its server no longer has it: docker compose up may have replaced it with another."}

// containerOf returns the container that the path names, for a page of it.
// It's nil, with ok, when the server can't answer, with why. One that's
// gone sends the browser to the list, and another failure is answered with
// failPage: ok is false.
func (s *server) containerOf(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (c *apiContainer, down *alert, ok bool) {
	got, err := v.api.container(proj.ID, r.PathValue("server_id"), r.PathValue("container_id"))
	switch {
	case err == nil:
		return &got, nil, true
	case hasCode(err, "container_not_found"):
		s.setFlash(w, containerGone)
		http.Redirect(w, r, proj.containersPath(), http.StatusSeeOther) //nolint:gosec // G710: containersPath escapes the ID, so the path stays below /projects/ on this site.
		return nil, nil, false
	case containerDown(err) != nil:
		return nil, containerDown(err), true
	}
	s.failPage(w, r, v, err)
	return nil, nil, false
}

// containerRestartView is a container's Restart page: the container, or
// nil when its server can't answer, and why its post failed.
type containerRestartView struct {
	project               apiProject
	serverID, containerID string
	container             *apiContainer
	notice                *alert
}

// restartContainerForm serves GET
// /projects/{id}/containers/{server_id}/{container_id}/restart: the page
// that says what a restart does, and asks for it.
func (s *server) restartContainerForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, containerRestartNotAllowed)
		return
	}
	s.renderContainerRestart(w, r, v, proj, http.StatusOK, nil)
}

// renderContainerRestart renders a container's Restart page, with notice.
func (s *server) renderContainerRestart(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, status int, notice *alert) {
	rv := containerRestartView{project: proj, serverID: r.PathValue("server_id"), containerID: r.PathValue("container_id"), notice: notice}
	if v.perms.canInProject("monitoring.read") {
		c, down, ok := s.containerOf(w, r, v, proj)
		if !ok {
			return
		}
		rv.container = c
		if rv.notice == nil {
			rv.notice = down
		}
	}
	s.render(w, r, status, restartContainerPage(s.newPage(r, v, "Restart container"), rv))
}

// restartContainer serves POST
// /projects/{id}/containers/{server_id}/{container_id}/restart: it restarts
// the container, and goes back to the containers once it runs again.
func (s *server) restartContainer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, containerRestartNotAllowed)
		return
	}
	err := v.api.restartContainer(proj.ID, r.PathValue("server_id"), r.PathValue("container_id"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Container restarted.", message: "It runs again."})
		http.Redirect(w, r, proj.containersPath(), http.StatusSeeOther) //nolint:gosec // G710: containersPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "container_not_found"):
		s.setFlash(w, containerGone)
		http.Redirect(w, r, proj.containersPath(), http.StatusSeeOther) //nolint:gosec // G710: containersPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	if down := containerDown(err); down != nil {
		a = *down
	}
	passRetryAfter(w, err)
	a.title = "Not restarted."
	s.renderContainerRestart(w, r, v, proj, status, &a)
}

// containerPageName names the container of r's path for a page of it, its
// logs or its terminal, for those who may see the containers: its name and
// its server's, or, for the others, and while its server can't answer, its
// short ID, since the page's own stream then says why. One that's gone
// sends the browser to the list: ok is false.
func (s *server) containerPageName(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (name, server string, ok bool) {
	name = shortID(r.PathValue("container_id"))
	if !v.perms.canInProject("monitoring.read") {
		return name, "", true
	}
	c, _, ok := s.containerOf(w, r, v, proj)
	if !ok || c == nil {
		return name, "", ok
	}
	return c.name(), c.Server.Name, true
}

// containerLogs serves GET
// /projects/{id}/containers/{server_id}/{container_id}/logs: the
// container's logs, as serviceLogs serves a service's.
func (s *server) containerLogs(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, containerLogsNotAllowed)
		return
	}
	name, _, ok := s.containerPageName(w, r, v, proj)
	if !ok {
		return
	}
	f := logFilterOf(r)
	lv := newLogsView(proj, r.PathValue("container_id"), name, f, f.errors(time.Now()))
	lv.tail.hint = containerTailHint
	lv.server, lv.canMonitor = r.PathValue("server_id"), v.perms.canInProject("monitoring.read")
	status := http.StatusOK
	if lv.invalid {
		status = http.StatusUnprocessableEntity
	}
	p := s.newPage(r, v, "Logs of "+name)
	p.live = !lv.invalid
	s.render(w, r, status, logsPage(p, lv))
}

// containerLogsEvents serves GET …/{container_id}/logs/events: the stream
// of the container's logs, as logsEvents serves a service's.
func (s *server) containerLogsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v != nil && !v.perms.canInProject("logs.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	s.streamLogs(w, r, v, containerAPIPath(r.PathValue("id"), r.PathValue("server_id"), r.PathValue("container_id"), "/logs"),
		func(end apiLogEnd, follow bool) alert {
			a := logEndNotice(end, follow)
			if end.Reason == "completed" && follow {
				a.message = "The container stopped, or restarted. Load the page again to follow it on."
			}
			return a
		},
		func(err error) alert {
			if a := containerRefused(r, err); a != nil {
				return *a
			}
			return logRefusedNotice(err)
		})
}

// containerLogsDownload serves GET …/{container_id}/logs/download: the
// container's logs as text, as logsDownload serves a service's.
func (s *server) containerLogsDownload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, containerLogsNotAllowed)
		return
	}
	serverID, id := r.PathValue("server_id"), r.PathValue("container_id")
	lv := newLogsView(proj, id, shortID(id), logFilterOf(r), nil)
	lv.tail.hint = containerTailHint
	lv.server, lv.canMonitor = serverID, v.perms.canInProject("monitoring.read")
	s.downloadLogs(w, r, v, lv, containerAPIPath(proj.ID, serverID, id, "/logs/download"))
}

// containerRefused says why the API refused the logs or a session of the
// server's container that r's path names: the container is gone, or doesn't
// run, or its server can't answer. It's nil for another error, and for a
// path that names none.
func containerRefused(r *http.Request, err error) *alert {
	if r.PathValue("container_id") == "" {
		return nil
	}
	switch {
	case hasCode(err, "container_not_found"):
		return &alert{kind: noticeInfo, title: containerGone.title, message: containerGone.message, code: "container_not_found"}
	case hasCode(err, "server_not_found"):
		return &alert{kind: noticeInfo, title: "The server is gone.", message: "The project no longer has it.", code: "server_not_found"}
	}
	return containerDown(err)
}

// containerTerminal serves GET
// /projects/{id}/containers/{server_id}/{container_id}/terminal: a terminal
// in the container, with the command of the query.
func (s *server) containerTerminal(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, terminalNotAllowed)
		return
	}
	tv := newTerminalView(r, proj, terminalTarget{serverID: r.PathValue("server_id"), containerID: r.PathValue("container_id")})
	var ok bool
	if tv.name, tv.node, ok = s.containerPageName(w, r, v, proj); !ok {
		return
	}
	tv.canMonitor = v.perms.canInProject("monitoring.read")
	s.renderTerminal(w, r, v, tv)
}

// containerSession serves a container's terminal's WebSocket, GET
// …/{container_id}/terminal/session, which the UI relays to the API's.
func (s *server) containerSession(w http.ResponseWriter, r *http.Request) {
	s.terminalSocket(w, r, containerAPIPath(r.PathValue("id"), r.PathValue("server_id"), r.PathValue("container_id"), "/session"))
}

// containerTailHint is the hint of a container's logs' Lines: a container
// has no tasks.
const containerTailHint = "How many of the latest lines, up to 10,000."
