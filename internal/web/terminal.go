package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

// A container session's terminal (UI-26) is a page that opens a session in
// a task's container, or a service's, over SES-02's WebSocket, which the
// UI relays (websocket.go): the page's script, container-terminal.js, runs
// xterm.js, which sends what's typed and shows what the process writes.

// sessionSubprotocol is the WebSocket subprotocol of a container session,
// which the browser's WebSocket and the API's both speak.
const sessionSubprotocol = "mylab.session.v1"

// terminalNotAllowed is the 403 page's message of a terminal.
const terminalNotAllowed = "Opening a terminal in a container requires the permission container_sessions.create."

// defaultCommand is the command of a terminal whose query gives none, or
// an empty one: the API's default.
const defaultCommand = "/bin/sh"

// The limits of a session's command, as the API has them: 1 to 64
// strings, each 4 KiB at most, and 16 KiB in all.
const (
	maxCommandArgs     = 64
	maxCommandArgBytes = 4 << 10
	maxCommandBytes    = 16 << 10
)

// errCommandQuote and errCommandEscape are the errors of a command that
// splitCommand can't split.
var (
	errCommandQuote  = errors.New("web: a quote isn't closed")
	errCommandEscape = errors.New("web: a backslash ends the command")
)

// splitCommand splits a command line into its strings, as a shell splits
// its words: at spaces, tabs and line breaks, outside quotes. Single quotes
// keep what's in them as it is; double quotes too, but for a backslash,
// which escapes a double quote or a backslash; and outside quotes, a
// backslash escapes any character. Nothing else of a shell's applies: no
// variables, globs, pipes or redirections, since the command runs as it
// is, never through a shell.
func splitCommand(line string) ([]string, error) {
	var (
		args    []string
		word    strings.Builder
		inWord  bool
		quote   rune
		escaped bool
	)
	for _, c := range line {
		switch {
		case escaped:
			if quote == '"' && c != '"' && c != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(c)
			escaped = false
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				word.WriteRune(c)
			}
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(c)
			}
		case c == '\\':
			escaped, inWord = true, true
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				args = append(args, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	switch {
	case quote != 0:
		return nil, errCommandQuote
	case escaped:
		return nil, errCommandEscape
	case inWord:
		args = append(args, word.String())
	}
	return args, nil
}

// parseCommand returns the strings of a terminal's command line, or, if
// they're more than the API takes, or it can't split them, the field's
// error, as a sentence. An empty line is defaultCommand.
func parseCommand(line string) ([]string, string) {
	args, err := splitCommand(line)
	switch {
	case errors.Is(err, errCommandQuote):
		return nil, "Command has a quote that isn't closed."
	case errors.Is(err, errCommandEscape):
		return nil, "Command ends with a backslash, which escapes nothing."
	case len(args) == 0:
		return []string{defaultCommand}, ""
	case args[0] == "":
		return nil, "Command must start with a program, not an empty string."
	case len(args) > maxCommandArgs:
		return nil, fmt.Sprintf("Command has %d strings: it may have %d at most.", len(args), maxCommandArgs)
	}
	total := 0
	for _, a := range args {
		if len(a) > maxCommandArgBytes {
			return nil, "Command has a string over 4 KiB."
		}
		total += len(a)
	}
	if total > maxCommandBytes {
		return nil, "Command is over 16 KiB."
	}
	return args, ""
}

// terminalTarget is the container that a terminal opens a session in: a
// task's, a running task's of a service, or a Kubernetes pod's (UI-38).
type terminalTarget struct {
	// taskID is the task's, for a task's terminal; serviceID is the
	// service's, for a service's terminal, or a task's service, when the
	// page knows it (?service=).
	taskID, serviceID string
	// namespace, pod and container are a pod's container's, the one
	// named, or the pod's only one when it's "".
	namespace, pod, container string
	// serverID and containerID are a bare-metal project's server's
	// container's (P45).
	serverID, containerID string
}

// path returns the path of the target's terminal in proj, with the
// command line in its query, unless it's "".
func (t terminalTarget) path(proj apiProject, command string) string {
	var path string
	q := url.Values{}
	if t.pod != "" {
		path = proj.podPath(t.namespace, t.pod) + "/terminal"
		if t.container != "" {
			q.Set("container", t.container)
		}
	} else if t.containerID != "" {
		path = proj.containerPath(t.serverID, t.containerID, "/terminal")
	} else if t.taskID != "" {
		path = projectPath(proj.ID) + "/tasks/" + url.PathEscape(t.taskID) + "/terminal"
		if t.serviceID != "" {
			q.Set("service", t.serviceID)
		}
	} else {
		path = projectPath(proj.ID) + "/services/" + url.PathEscape(t.serviceID) + "/terminal"
	}
	if command != "" {
		q.Set("command", command)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

// socketPath returns the path of the target's terminal's WebSocket, which
// the UI relays to the API's.
func (t terminalTarget) socketPath(proj apiProject) string {
	path, _, _ := strings.Cut(t.path(proj, ""), "?")
	if t.pod != "" && t.container != "" {
		return path + "/session?" + url.Values{"container": {t.container}}.Encode()
	}
	return path + "/session"
}

// podTerminalPath returns the path of a terminal in the project's pod's
// container, or its only one when container is "".
func (p apiProject) podTerminalPath(namespace, pod, container string) string {
	return terminalTarget{namespace: namespace, pod: pod, container: container}.path(p, "")
}

// podSessionAPIPath returns the path, in the API, of the WebSocket of a
// session in the project's pod's container (K8S-08).
func podSessionAPIPath(projectID, namespace, pod, container string) string {
	path := kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(pod)+"/session")
	if container != "" {
		path += "?" + url.Values{"container": {container}}.Encode()
	}
	return path
}

// taskTerminalPath and serviceTerminalPath return the paths of the
// terminals of the project's task with taskID, of the service with
// serviceID, and of the service with serviceID.
func (p apiProject) taskTerminalPath(taskID, serviceID string) string {
	return terminalTarget{taskID: taskID, serviceID: serviceID}.path(p, "")
}

func (p apiProject) serviceTerminalPath(serviceID string) string {
	return terminalTarget{serviceID: serviceID}.path(p, "")
}

// sessionAPIPath returns the path, in the API, of the WebSocket of a
// session in the project's task's container, kind "tasks", or service's,
// kind "services", with id.
func sessionAPIPath(projectID, kind, id string) string {
	return "/projects/" + url.PathEscape(projectID) + "/" + kind + "/" + url.PathEscape(id) + "/session"
}

// terminalView is a terminal's page: the command's form, and, unless its
// command has an error, the terminal.
type terminalView struct {
	project apiProject
	target  terminalTarget
	// name names the container: the task's, hello_web.1, the service's,
	// or, when the page doesn't know them, the ID's kind and the ID.
	name string
	// node is the task's node's hostname, if the page knows it.
	node    string
	command formField
	args    []string
	invalid bool
	// canMonitor links to the service's drawer, when the page knows the
	// service.
	canMonitor bool
}

// title is the page's title.
func (v terminalView) title() string { return "Terminal in " + v.name }

// commandJSON is the command's strings, as the terminal's open sends them.
func (v terminalView) commandJSON() string {
	b, _ := json.Marshal(v.args) // strings always encode
	return string(b)
}

// servicePath returns the path of the service's drawer, or the pod's, or
// "" when the page doesn't link to it.
func (v terminalView) servicePath() string {
	switch {
	case !v.canMonitor:
		return ""
	case v.target.pod != "":
		return v.project.podPath(v.target.namespace, v.target.pod)
	case v.target.containerID != "":
		return v.project.containersPath()
	case v.target.serviceID == "":
		return ""
	}
	return v.project.servicePath(v.target.serviceID, false)
}

// reconnectPath is the terminal's path, with its command: it opens a new
// session.
func (v terminalView) reconnectPath() string {
	return v.target.path(v.project, v.command.value)
}

// formPath is the path that the command's form gets: the terminal's,
// without a query, but the task's service, which a hidden field keeps.
func (v terminalView) formPath() string {
	path, _, _ := strings.Cut(v.target.path(v.project, ""), "?")
	return path
}

// newTerminalView returns the page of a terminal in target, with the
// command line of r's query, or defaultCommand.
func newTerminalView(r *http.Request, proj apiProject, target terminalTarget) terminalView {
	line := defaultCommand
	if q := r.URL.Query(); q.Has("command") {
		line = strings.TrimSpace(q.Get("command"))
	}
	v := terminalView{
		project: proj, target: target,
		command: formField{id: "command", name: "command", label: "Command", kind: "text", value: line,
			autocomplete: "off", verbatim: true,
			hint: "The program and its arguments, split at spaces, with quotes as a shell has them, but run as they are, " +
				"never through a shell. /bin/sh when it's empty."},
	}
	var msg string
	if v.args, msg = parseCommand(line); msg != "" {
		v.command.err, v.invalid = msg, true
	}
	return v
}

// taskTerminal serves GET /projects/{id}/tasks/{task_id}/terminal: a
// terminal in the task's container, with the command of the query. The
// task's service, ?service=, which the drawer's links give, names it.
func (s *server) taskTerminal(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, terminalNotAllowed)
		return
	}
	tv := newTerminalView(r, proj, terminalTarget{taskID: r.PathValue("task_id"), serviceID: r.URL.Query().Get("service")})
	tv.name = "task " + shortID(tv.target.taskID)
	if tv.target.serviceID != "" && v.perms.canInProject("monitoring.read") {
		// The task's name and node are the page's context: without them,
		// it shows the task's ID, and the terminal still opens.
		if d, err := v.api.clusterService(proj.ID, tv.target.serviceID); err == nil {
			tv.canMonitor = true
			if tasks, err := v.api.serviceTasks(proj.ID, tv.target.serviceID, true); err == nil {
				if i := slices.IndexFunc(tasks.Items, func(t apiTask) bool { return t.ID == tv.target.taskID }); i >= 0 {
					tv.name, tv.node = d.taskName(tasks.Items[i]), tasks.Items[i].NodeHostname
				}
			}
		} else if isUnauthenticated(err) {
			s.toSignIn(w, r, true)
			return
		}
	}
	s.renderTerminal(w, r, v, tv)
}

// serviceTerminal serves GET /projects/{id}/services/{service_id}/terminal:
// a terminal in a running task's container of the service, which the API
// picks, with the command of the query. A service that the cluster doesn't
// have goes to the list of services, with a notice, for those who may see
// the cluster, who see its name too.
func (s *server) serviceTerminal(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, terminalNotAllowed)
		return
	}
	tv := newTerminalView(r, proj, terminalTarget{serviceID: r.PathValue("service_id")})
	tv.name = "service " + shortID(tv.target.serviceID)
	if v.perms.canInProject("monitoring.read") {
		d, err := v.api.clusterService(proj.ID, tv.target.serviceID)
		switch {
		case err == nil:
			tv.name, tv.canMonitor = d.Name, true
		case hasCode(err, "service_not_found"):
			s.setFlash(w, serviceGone)
			http.Redirect(w, r, proj.clusterPath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath is below /projects/ on this site.
			return
		case clusterDown(err) == nil:
			s.failPage(w, r, v, err)
			return
		}
	}
	s.renderTerminal(w, r, v, tv)
}

// renderTerminal renders a terminal's page: a 422, without the terminal,
// for a command that the API would refuse.
func (s *server) renderTerminal(w http.ResponseWriter, r *http.Request, v *viewer, tv terminalView) {
	status := http.StatusOK
	if tv.invalid {
		status = http.StatusUnprocessableEntity
	}
	s.render(w, r, status, terminalPage(s.newPage(r, v, tv.title()), tv))
}

// taskSession and serviceSession serve the terminals' WebSockets, GET
// …/tasks/{task_id}/terminal/session and …/services/{service_id}/terminal/session,
// which the UI relays to the API's sessions.
func (s *server) taskSession(w http.ResponseWriter, r *http.Request) {
	s.terminalSocket(w, r, sessionAPIPath(r.PathValue("id"), "tasks", r.PathValue("task_id")))
}

func (s *server) serviceSession(w http.ResponseWriter, r *http.Request) {
	s.terminalSocket(w, r, sessionAPIPath(r.PathValue("id"), "services", r.PathValue("service_id")))
}

// podSession serves a pod's terminal's WebSocket, GET
// …/namespaces/{namespace}/pods/{pod}/terminal/session?container=, which the
// UI relays to the API's session in the pod's container (K8S-08).
func (s *server) podSession(w http.ResponseWriter, r *http.Request) {
	s.terminalSocket(w, r, podSessionAPIPath(r.PathValue("id"), r.PathValue("namespace"), r.PathValue("pod"),
		r.URL.Query().Get("container")))
}

// podTerminal serves GET …/namespaces/{namespace}/pods/{pod}/terminal: a
// terminal in the pod's container, the one that ?container= names, or its
// only one, with the command of the query. The API opens it only in a
// namespace that myLab manages, and says why otherwise.
func (s *server) podTerminal(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("container_sessions.create") {
		s.notAllowed(w, r, v, terminalNotAllowed)
		return
	}
	t := terminalTarget{namespace: r.PathValue("namespace"), pod: r.PathValue("pod"), container: r.URL.Query().Get("container")}
	tv := newTerminalView(r, proj, t)
	tv.name = t.pod
	if t.container != "" {
		tv.name += "/" + t.container
	}
	if v.perms.canInProject("monitoring.read") {
		d, err := v.api.kubePod(proj.ID, t.namespace, t.pod)
		switch {
		case err == nil:
			tv.canMonitor, tv.node = true, d.Node
		case hasCode(err, "not_found"):
			s.setFlash(w, podGone)
			http.Redirect(w, r, proj.clusterPath()+"#"+namespaceKey(t.namespace), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
			return
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		}
	}
	s.renderTerminal(w, r, v, tv)
}

// terminalSocket serves a terminal's WebSocket: it refuses another site's
// with a 403, then accepts the browser's, opens the API's at path in
// process, with the session's token, and relays them, each message as it
// is, but the API's end, which gets its notice (terminalEnd). The API
// checks the rest, as for any client: the permission, the Origin again,
// the limits and the container. When it refuses, or the browser has no
// session, the browser gets an end that says why, so the terminal shows
// it, as a WebSocket's handshake can't.
func (s *server) terminalSocket(w http.ResponseWriter, r *http.Request, path string) {
	if err := checkSocketOrigin(r, s.cfg.SecureCookies); err != nil {
		s.log.Warn("refused a WebSocket from another origin", "path", r.URL.Path, "origin", r.Header.Get("Origin"))
		http.Error(w, "Forbidden: a WebSocket of this site's must come from its own pages.", http.StatusForbidden)
		return
	}
	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{sessionSubprotocol},
		InsecureSkipVerify: true}) // checkSocketOrigin has checked it
	if err != nil {
		return // Accept has answered
	}
	defer func() { _ = browser.CloseNow() }()
	browser.SetReadLimit(socketReadLimit)
	ctx := r.Context()
	if browser.Subprotocol() != sessionSubprotocol {
		_ = browser.Close(websocket.StatusPolicyViolation, "the subprotocol "+sessionSubprotocol+" is required")
		return
	}
	token := s.sessionToken(r)
	if token == "" {
		s.endSocket(ctx, browser, sessionSignedOut)
		return
	}
	api, err := s.api(r, token).socket(ctx, path, sessionSubprotocol)
	if err != nil {
		s.endSocket(ctx, browser, s.sessionRefused(r, err))
		return
	}
	rl := &socketRelay{browser: browser, api: api, fromAPI: func(msg []byte) []byte { return terminalEnd(ctx, msg) },
		cut: endMessage(ctx, nil, sessionCut)}
	rl.run(ctx)
}

// endSocket sends the browser a session's end that never started, with
// the notice a, and closes its WebSocket.
func (s *server) endSocket(ctx context.Context, browser *websocket.Conn, a alert) {
	wctx, cancel := context.WithTimeout(ctx, socketWriteTimeout)
	defer cancel()
	_ = browser.Write(wctx, websocket.MessageText, endMessage(ctx, nil, a))
	_ = browser.Close(websocket.StatusNormalClosure, "")
}

// apiSessionEnd is the last message of a session's WebSocket, as the API
// sends it: why it ended, the process's exit code, if it exited, and the
// error, if it failed.
type apiSessionEnd struct {
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	ExitCode *int   `json:"exit_code"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// terminalEnd returns a text message of the API's as the terminal gets it:
// as it is, but the end, which gets its notice (endMessage).
func terminalEnd(ctx context.Context, msg []byte) []byte {
	var end apiSessionEnd
	if json.Unmarshal(msg, &end) != nil || end.Type != "end" {
		return msg
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(msg, &fields) != nil {
		return msg
	}
	return endMessage(ctx, fields, sessionEndNotice(end))
}

// endMessage returns the end of a session, as the terminal gets it: the
// API's fields, or, if they're nil, those of a session that failed to
// open, with the notice a, which the page shows, rendered by templ, so
// that what it holds is escaped, and as text, without control characters,
// which the terminal writes.
func endMessage(ctx context.Context, fields map[string]json.RawMessage, a alert) []byte {
	if fields == nil {
		code := a.code
		if code == "" {
			code = "session_not_opened"
		}
		e, _ := json.Marshal(map[string]string{"code": code, "message": a.message})
		fields = map[string]json.RawMessage{"type": json.RawMessage(`"end"`), "reason": json.RawMessage(`"error"`),
			"exit_code": json.RawMessage("null"), "error": e}
	}
	// The notice and the text are always the UI's own.
	var html bytes.Buffer
	if err := alertNotice(a).Render(ctx, &html); err != nil {
		html.Reset()
	}
	fields["notice"], _ = json.Marshal(html.String())
	fields["text"], _ = json.Marshal(plainText(strings.TrimSpace(a.title + " " + a.message)))
	b, _ := json.Marshal(fields) // raw JSON and strings always encode
	return b
}

// sessionSignedOut is the notice of a terminal whose browser has no
// session, sessionCut that of one whose WebSocket with the API ended
// without its end, as when the master stops abruptly.
var (
	sessionSignedOut = alert{kind: noticeInfo, title: "You aren't signed in.",
		message: "Sign in again, then open the terminal again.", code: "unauthenticated"}
	sessionCut = alert{kind: noticeError, title: "The session ended.",
		message: "The connection to the master broke before the session's end.", code: "connection_lost"}
)

// sessionEndNotice says why a session ended, from the API's end: the
// process exited, with its exit code; or the session was closed, idle, too
// long, ended from the list, or by a change of permissions, sign-in or
// project; or its worker or the master went away; or it failed.
func sessionEndNotice(end apiSessionEnd) alert {
	ended := "The session ended."
	switch end.Reason {
	case "exited":
		code := "that's unknown"
		if end.ExitCode != nil {
			code = strconv.Itoa(*end.ExitCode)
		}
		return alert{kind: noticeInfo, title: ended, message: "The process exited with code " + code + "."}
	case "client_closed":
		return alert{kind: noticeInfo, title: ended, message: "The terminal closed it."}
	case "idle_timeout":
		return alert{kind: noticeInfo, title: ended, message: "It had no input for too long. Reconnect to open a new one."}
	case "max_duration":
		return alert{kind: noticeInfo, title: ended, message: "It lasted as long as a session may. Reconnect to open a new one."}
	case "terminated":
		return alert{kind: noticeWarning, title: ended, message: "It was ended from the list of container sessions."}
	case "permission_revoked":
		return alert{kind: noticeWarning, title: ended, message: "You may no longer open container sessions in this project."}
	case "session_ended":
		return alert{kind: noticeInfo, title: ended, message: "You signed out, or your sign-in ended. Sign in again to open a new one."}
	case "project_deleted":
		return alert{kind: noticeWarning, title: ended, message: "The project was deleted."}
	case "worker_disconnected":
		return alert{kind: noticeError, title: ended, message: "The worker of the container's server disconnected."}
	case "master_restarted":
		return alert{kind: noticeInfo, title: ended, message: "The master restarted. Reconnect once it's back."}
	case "error":
		a := alert{kind: noticeError, title: "The session failed."}
		if end.Error != nil {
			a.message, a.code = sentence(end.Error.Message), end.Error.Code
		}
		return a
	}
	return alert{kind: noticeInfo, title: ended}
}

// sessionRefused says why the API refused to open a session: the sign-in
// ended, the permission, the Origin, the target, which doesn't exist or
// doesn't run, the user's limits, or the cluster, which can't answer.
func (s *server) sessionRefused(r *http.Request, err error) alert {
	title := "The session didn't open."
	e, ok := asAPIError(err)
	if a := containerRefused(r, err); a != nil {
		a.title = title
		return *a
	}
	switch {
	case !ok:
		s.log.Error("can't open the API's WebSocket of a session", "path", r.URL.Path, "error", err.Error())
		return alert{kind: noticeError, title: title, message: "Try again, and if it keeps failing, look in the master's log."}
	case isUnauthenticated(err):
		return sessionSignedOut
	case e.code == "permission_denied":
		return alert{kind: noticeError, title: title, message: terminalNotAllowed}
	case e.code == "origin_not_allowed":
		return alert{kind: noticeError, title: title, code: e.code,
			message: "The master doesn't allow this page's origin: its URL, MYLAB_PUBLIC_URL, or one of MYLAB_ALLOWED_ORIGINS, must be the one that the browser shows."}
	case e.code == "task_not_found":
		return alert{kind: noticeError, title: title, code: e.code,
			message: "The cluster has no task with this ID, perhaps since it was replaced. Open a terminal from the service's tasks."}
	case e.code == "service_not_found":
		return alert{kind: noticeError, title: title, code: e.code, message: "The cluster no longer has the service."}
	case e.code == "task_not_running":
		return alert{kind: noticeError, title: title, code: e.code,
			message: "The task isn't running. Open a terminal from the service's tasks, in one that is."}
	case e.code == "not_found":
		return alert{kind: noticeError, title: title, code: e.code, message: "The cluster no longer has the pod."}
	case e.code == "container_not_running":
		return alert{kind: noticeError, title: title, code: e.code, message: "The container isn't running: open a terminal once it is."}
	case e.code == "container_required":
		return alert{kind: noticeError, title: title, code: e.code, message: "The pod has several containers: open the terminal of one, from the pod's drawer."}
	case e.code == "container_not_found":
		return alert{kind: noticeError, title: title, code: e.code, message: "The pod has no container of that name."}
	case e.code == "namespace_not_managed":
		return alert{kind: noticeError, title: title, code: e.code,
			message: "Terminals open only in the namespaces that myLab manages: a shell elsewhere, such as in kube-system, would have the cluster admin's power over the node."}
	case e.code == "no_running_task":
		return alert{kind: noticeError, title: title, code: e.code, message: "The service has no running task to open a session in."}
	case e.code == "session_limit_reached":
		return alert{kind: noticeWarning, title: "Too many sessions.", code: e.code,
			message: "You have as many container sessions open as you may, across projects: end one, from its terminal or the list of sessions, then reconnect."}
	case e.code == "stream_limit_reached":
		return alert{kind: noticeWarning, title: "Too many streams.", code: e.code,
			message: "You have as many live streams open as you may, such as live pages, logs and sessions: close one, then reconnect."}
	case clusterDown(err) != nil:
		return *clusterDown(err)
	}
	a, _ := s.failure(r, err)
	a.title, a.code = title, e.code
	return a
}
