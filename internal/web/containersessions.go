package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// sessionsNotAllowed is the 403 page's message of the container sessions.
const sessionsNotAllowed = "Seeing container sessions requires the permission container_sessions.create."

// sessionsPageSize is how many sessions a page of the list has.
const sessionsPageSize = 50

// sessionStatuses are the statuses that the list's filter offers.
var sessionStatuses = []string{"active", "ended"}

// apiContainerSession is a container session's record: who opened it, in
// which container, on which worker, when, how it ended, and how many bytes
// went in and out, never what they were.
type apiContainerSession struct {
	ID      string `json:"id"`
	UserID  string `json:"user_id"`
	Service struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"service"`
	TaskID string `json:"task_id"`
	NodeID string `json:"node_id"`
	// Pod is a Kubernetes session's pod's namespace, name and container
	// (K8S-08), whose service, task and node are empty; nil for a Swarm
	// session.
	Pod *struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Container string `json:"container"`
	} `json:"pod"`
	// Container is a bare-metal project's server's container (P45), whose
	// service, task and node are empty; nil for another session.
	Container *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"container"`
	// Worker is nil once the worker is deleted, and its server's ID and
	// name once the server is.
	Worker *struct {
		ID         string  `json:"id"`
		ServerID   *string `json:"server_id"`
		ServerName *string `json:"server_name"`
	} `json:"worker"`
	// Program is the command's first element, never its arguments.
	Program   string     `json:"program"`
	TTY       bool       `json:"tty"`
	Status    string     `json:"status"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	EndReason *string    `json:"end_reason"`
	ExitCode  *int       `json:"exit_code"`
	BytesIn   int64      `json:"bytes_in"`
	BytesOut  int64      `json:"bytes_out"`
	// EndedBy is the user who ended it, when one did.
	EndedBy *string `json:"ended_by"`
}

// active reports whether the session is still open.
func (cs apiContainerSession) active() bool { return cs.Status == "active" }

// statusOf returns the session's status and its label: Active, Failed, or
// Ended.
func (cs apiContainerSession) statusOf() (status, string) {
	switch {
	case cs.active():
		return statusPending, "Active"
	case cs.EndReason != nil && *cs.EndReason == "error":
		return statusFailed, "Failed"
	}
	return statusInactive, "Ended"
}

// serverName returns the name of the server whose worker served the
// session, or "" once it's deleted.
func (cs apiContainerSession) serverName() string {
	if cs.Worker == nil || cs.Worker.ServerName == nil {
		return ""
	}
	return *cs.Worker.ServerName
}

// duration returns how long the session lasted, or "" while it's open.
func (cs apiContainerSession) duration() string {
	if cs.EndedAt == nil {
		return ""
	}
	return formatDuration(cs.EndedAt.Sub(cs.StartedAt))
}

// traffic says how many bytes went in, and how many came out, or is ""
// while the session is open: the API counts them when it ends.
func (cs apiContainerSession) traffic() string {
	if cs.active() {
		return ""
	}
	return formatBytes(float64(cs.BytesIn)) + " in, " + formatBytes(float64(cs.BytesOut)) + " out"
}

// sessionFilter is the filter of the list of container sessions, from its
// query: their status, the user who opened them, for those who may see
// everyone's, and the cursor of the page.
type sessionFilter struct {
	status, userID, cursor string
}

// sessionFilterOf returns the filter of r's query. A status that the list
// doesn't know is none, and so is a user for those who see only their own
// sessions.
func sessionFilterOf(q url.Values, canManage bool) sessionFilter {
	f := sessionFilter{status: q.Get("status"), cursor: q.Get("cursor")}
	if !slices.Contains(sessionStatuses, f.status) {
		f.status = ""
	}
	if canManage {
		f.userID = q.Get("user_id")
	}
	return f
}

// query returns f as a query, with only what's set.
func (f sessionFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"status": f.status, "user_id": f.userID, "cursor": f.cursor} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// hidden returns f's query as the names and values of hidden fields, in
// order: a row's form posts them, so that the list it goes back to keeps
// them.
func (f sessionFilter) hidden() [][2]string {
	var fields [][2]string
	for _, h := range [][2]string{{"status", f.status}, {"user_id", f.userID}, {"cursor", f.cursor}} {
		if h[1] != "" {
			fields = append(fields, h)
		}
	}
	return fields
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f sessionFilter) filtered() bool { return f.status != "" || f.userID != "" }

// containerSessionsAPIPath returns the path, in the API, of the project's
// container sessions.
func containerSessionsAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/container-sessions"
}

// containerSessions returns a page of the project's container sessions,
// newest first, filtered by f: everyone's for a holder of
// container_sessions.manage, and otherwise the caller's own.
func (c *apiClient) containerSessions(projectID string, f sessionFilter) (apiPage[apiContainerSession], error) {
	q := f.query()
	q.Set("limit", strconv.Itoa(sessionsPageSize))
	var page apiPage[apiContainerSession]
	err := c.call(http.MethodGet, containerSessionsAPIPath(projectID)+"?"+q.Encode(), nil, &page)
	return page, err
}

// endContainerSession ends the project's container session with id, and
// returns once it ended. One that ended already is left as it is.
func (c *apiClient) endContainerSession(projectID, id string) error {
	return c.call(http.MethodDelete, containerSessionsAPIPath(projectID)+"/"+url.PathEscape(id), nil, nil)
}

// containerSessionsPath and containerSessionEndPath return the paths of
// the list of the project's container sessions, and of the form that ends
// the session with id.
func (p apiProject) containerSessionsPath() string { return projectPath(p.ID) + "/container-sessions" }

func (p apiProject) containerSessionEndPath(id string) string {
	return p.containerSessionsPath() + "/" + url.PathEscape(id) + "/end"
}

// sessionListView is the list of a project's container sessions: a page
// of them, newest first, with the filter, and the links to the next page
// and back to the first.
type sessionListView struct {
	project apiProject
	filter  sessionFilter
	list    []apiContainerSession
	// next is the API's next_cursor, or "" on the last page.
	next string
	// viewer is the signed-in user, whose sessions are theirs.
	viewer string
	// members are the project's members, whom the user filter lists, and
	// whose names the list shows, for those who may read them.
	members []apiMember
	// canManage shows everyone's sessions, who opened each, and the user
	// filter; canMonitor links each service to its drawer.
	canManage, canMonitor bool
}

// path returns the path of the list with f.
func (v sessionListView) path(f sessionFilter) string {
	if q := f.query(); len(q) > 0 {
		return v.project.containerSessionsPath() + "?" + q.Encode()
	}
	return v.project.containerSessionsPath()
}

// olderPath and newestPath return the paths of the next page, and of the
// first, with the same filters.
func (v sessionListView) olderPath() string {
	f := v.filter
	f.cursor = v.next
	return v.path(f)
}

func (v sessionListView) newestPath() string {
	f := v.filter
	f.cursor = ""
	return v.path(f)
}

// intro is the line under the list's title.
func (v sessionListView) intro() string {
	if v.canManage {
		return "Everyone's sessions in the project's containers, newest first: who opened each, where and when, and how it ended. What was typed and shown is never kept."
	}
	return "Your sessions in the project's containers, newest first: where and when, and how each ended. What was typed and shown is never kept."
}

// empty is what the list says when it has no sessions.
func (v sessionListView) empty() string {
	if v.filter.filtered() {
		return "No sessions match the filters."
	}
	from := "a service's drawer"
	if v.project.isBareMetal() {
		from = "Containers"
	}
	if v.canManage {
		return "No one has opened a session in the project's containers yet. Open one from " + from + ", with Terminal."
	}
	return "You haven't opened a session in the project's containers yet. Open one from " + from + ", with Terminal."
}

// userName returns the name of the user with id: You, for the viewer, a
// member's display name, or their email if they have none, or, for one
// whom the page doesn't know, a user and their ID's start.
func (v sessionListView) userName(id string) string {
	if id == v.viewer {
		return "You"
	}
	if i := slices.IndexFunc(v.members, func(m apiMember) bool { return m.UserID == id }); i >= 0 {
		if v.members[i].DisplayName != "" {
			return v.members[i].DisplayName
		}
		return v.members[i].Email
	}
	return "User " + shortID(id)
}

// endLabel says how the session ended, or is "" while it's open.
func (v sessionListView) endLabel(cs apiContainerSession) string {
	if cs.EndReason == nil {
		return ""
	}
	switch *cs.EndReason {
	case "exited":
		if cs.ExitCode == nil {
			return "Exited"
		}
		return "Exited with code " + strconv.Itoa(*cs.ExitCode)
	case "client_closed":
		return "Closed by its terminal"
	case "idle_timeout":
		return "No input for too long"
	case "max_duration":
		return "Lasted as long as it may"
	case "terminated":
		if cs.EndedBy == nil {
			return "Ended from the list"
		}
		if *cs.EndedBy == v.viewer {
			return "Ended by you"
		}
		return "Ended by " + v.userName(*cs.EndedBy)
	case "permission_revoked":
		return "Permission revoked"
	case "session_ended":
		return "Signed out"
	case "project_deleted":
		return "Project deleted"
	case "worker_disconnected":
		return "Worker disconnected"
	case "master_restarted":
		return "Master restarted"
	case "error":
		return "Failed"
	}
	return *cs.EndReason
}

// rowName names a session's row for screen readers, after its button's
// label: "End the session of Ada Admin in hello_web".
func (v sessionListView) rowName(cs apiContainerSession) string {
	who := "your session"
	if cs.UserID != v.viewer {
		who = "the session of " + v.userName(cs.UserID)
	}
	return " " + who + " in " + cs.containerName()
}

// containerName names the session's container: its service's name, a
// Kubernetes session's pod and container, "shop/whoami-7c9d/whoami", or a
// server's container's name.
func (cs apiContainerSession) containerName() string {
	if cs.Pod != nil {
		return cs.Pod.Namespace + "/" + cs.Pod.Name + "/" + cs.Pod.Container
	}
	if cs.Container != nil {
		return plainText(cs.Container.Name)
	}
	return cs.Service.Name
}

// statusField and userField are the filter's selects: the user's, for
// those who see everyone's sessions, lists the members, if the viewer may
// read them, and the user that the filter names, whom it may not.
func (v sessionListView) statusField() selectField {
	return selectField{id: "status", name: "status", label: "Status", value: v.filter.status, options: []selectOption{
		{value: "", label: "Any"}, {value: "active", label: "Active"}, {value: "ended", label: "Ended"},
	}}
}

func (v sessionListView) userField() selectField {
	f := selectField{id: "user_id", name: "user_id", label: "User", value: v.filter.userID,
		options: []selectOption{{value: "", label: "Anyone"}, {value: v.viewer, label: "You"}}}
	for _, m := range v.members {
		if m.UserID != v.viewer {
			f.options = append(f.options, selectOption{value: m.UserID, label: v.userName(m.UserID)})
		}
	}
	if id := v.filter.userID; id != "" && !slices.ContainsFunc(f.options, func(o selectOption) bool { return o.value == id }) {
		f.options = append(f.options, selectOption{value: id, label: v.userName(id)})
	}
	return f
}

// containerSessionList serves GET /projects/{id}/container-sessions: a page
// of the project's container sessions, newest first, everyone's for a
// holder of container_sessions.manage, and otherwise the viewer's own,
// filtered by its query, which a GET form sets, so that a filtered view is
// a link, with the link to the next page.
func (s *server) containerSessionList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, sessionsNotAllowed)
		return
	}
	lv := sessionListView{project: proj, viewer: v.user.ID, canManage: v.perms.canInProject("container_sessions.manage"),
		canMonitor: v.perms.canInProject("monitoring.read")}
	lv.filter = sessionFilterOf(r.URL.Query(), lv.canManage)
	page, err := v.api.containerSessions(proj.ID, lv.filter)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.list = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	// The members name the users: should they fail, the list shows their
	// IDs' starts, and still shows.
	if lv.canManage && v.perms.canInProject("members.read") {
		if lv.members, err = v.api.members(proj.ID); err != nil {
			s.log.Warn("can't list the members for the container sessions", "error", err.Error())
		}
	}
	s.render(w, r, http.StatusOK, sessionListPage(s.newPage(r, v, "Container sessions"), lv))
}

// endContainerSession serves POST
// /projects/{id}/container-sessions/{session_id}/end: it ends the session,
// the viewer's own, or anyone's with container_sessions.manage, and goes
// back to the list, with the filter that the form posts. Its terminal says
// that it ended.
func (s *server) endContainerSession(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, sessionsNotAllowed)
		return
	}
	err := v.api.endContainerSession(proj.ID, r.PathValue("session_id"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Session ended.", message: "Its terminal says that it ended."})
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		a, _ := s.failure(r, err)
		a.title = "Session not ended."
		s.setFlash(w, a)
	}
	lv := sessionListView{project: proj, filter: sessionFilterOf(form, v.perms.canInProject("container_sessions.manage"))}
	http.Redirect(w, r, lv.path(lv.filter), http.StatusSeeOther) //nolint:gosec // G710: containerSessionsPath escapes the ID, and the query is encoded, so the path stays below /projects/ on this site.
}
