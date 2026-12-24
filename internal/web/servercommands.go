package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// Commands on a project's servers (UI-39, RUN-07): a member with
// servers.exec runs a shell command on one, several or all of the
// project's servers, from a form whose script posts it to the UI's own
// route. The route relays the API's stream, which the POST of the command
// is, in process with the session's token, as live pages' streams are
// (live.go), and sends the browser HTML fragments that templ renders: the
// command's servers, each line of their output, each server's result, and
// the end. The browser never holds a token, and the output is kept
// nowhere: the history has each command's record only.

// The 403 page's message of the server commands.
const serverCommandsNotAllowed = "Running commands on the project's servers requires the permission servers.exec."

// serverCommandsPageSize is how many commands a page of the history has.
const serverCommandsPageSize = 50

// The events of the stream that the form's script reads, each an HTML
// fragment: the command's servers once it started, a line of a server's
// output, a server's result, which replaces its row, the end, which
// replaces the servers, and the API's refusal to start, which says why.
// A stream whose session ended sends liveEnded, which loads the page
// again, and so sends the browser to sign in.
const (
	execStartedEvent = "exec-started"
	execOutputEvent  = "exec-output"
	execResultEvent  = "exec-result"
	execEndedEvent   = "exec-ended"
	execRefusedEvent = "exec-refused"
)

// The values of a project's server_exec setting (RUN-07): on, the default,
// lets the holders of servers.exec run commands as root or as the SSH user;
// reads, only as the SSH user; off, none.
const (
	serverExecOn    = "on"
	serverExecReads = "reads"
	serverExecOff   = "off"
)

// maxExecTimeout is the longest time limit of a command, in seconds, as the
// API takes it.
const maxExecTimeout = 3600

// The ends of a command, and the errors of a server, as the API names
// them.
const (
	execFinished     = "finished"
	execClientClosed = "client_closed"
	execCancelled    = "cancelled"
)

// apiExecServer is a server of a command, and its result once it has one.
type apiExecServer struct {
	// ServerID is nil once the server is deleted.
	ServerID *string `json:"server_id"`
	// Name is the server's name when the command ran.
	Name string `json:"name"`
	// ExitCode is nil while the command runs, and with an error.
	ExitCode *int `json:"exit_code"`
	// Error says why the server has no exit code: unreachable, timeout,
	// cancelled, sudo_failed or failed.
	Error *string `json:"error"`
	// Message says what went wrong, with an error.
	Message *string `json:"message"`
}

// apiServerExec is a command's record: who ran it, as written, on which
// servers, when, and each server's result, never its output.
type apiServerExec struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	// Command is as written, with its ${NAME} references: never a
	// variable's value.
	Command        string `json:"command"`
	NoRoot         bool   `json:"no_root"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	// Status is running or ended.
	Status string `json:"status"`
	// EndReason is finished, or what ended the stream; nil while it runs.
	EndReason *string         `json:"end_reason"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at"`
	Servers   []apiExecServer `json:"servers"`
}

// apiExecOutput is a line of a server's output, masked, as the stream's
// output event has it.
type apiExecOutput struct {
	ServerID string `json:"server_id"`
	Name     string `json:"name"`
	// Stream is stdout or stderr.
	Stream string `json:"stream"`
	Line   string `json:"line"`
}

// execRequest is the body of POST /projects/{id}/server-execs.
type execRequest struct {
	Command   string   `json:"command"`
	ServerIDs []string `json:"server_ids,omitempty"`
	All       bool     `json:"all,omitempty"`
	NoRoot    bool     `json:"no_root,omitempty"`
	Timeout   int      `json:"timeout_seconds,omitempty"`
}

// serverExecsAPIPath returns the path, in the API, of the project's
// commands on its servers.
func serverExecsAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/server-execs"
}

// serverExecs returns a page of the project's commands, newest first,
// filtered by f: the caller's own, or everyone's for a holder of
// members.manage.
func (c *apiClient) serverExecs(projectID string, f execFilter) (apiPage[apiServerExec], error) {
	q := f.query()
	q.Set("limit", strconv.Itoa(serverCommandsPageSize))
	var page apiPage[apiServerExec]
	err := c.call(http.MethodGet, serverExecsAPIPath(projectID)+"?"+q.Encode(), nil, &page)
	return page, err
}

// serverExec returns the project's command with id: the caller's own, or
// anyone's for a holder of members.manage, or a 404 server_exec_not_found.
func (c *apiClient) serverExec(projectID, id string) (apiServerExec, error) {
	var e apiServerExec
	err := c.call(http.MethodGet, serverExecsAPIPath(projectID)+"/"+url.PathEscape(id), nil, &e)
	return e, err
}

// runServerExec runs in on the project's servers, under ctx, whose end
// ends the command, and returns its stream. The browser's Origin goes with
// it, which the API's stream guard checks. A refusal, before the stream, is
// an *apiError.
func (c *apiClient) runServerExec(ctx context.Context, projectID string, in execRequest) (*apiStream, error) {
	return c.postStream(ctx, serverExecsAPIPath(projectID), in)
}

// serverCommandsPath returns the path of the form that runs a command on
// the project's servers, below which are the history and the records.
func (p apiProject) serverCommandsPath() string { return projectPath(p.ID) + "/server-commands" }

// serverCommandsHistoryPath, serverCommandPath and serverCommandResultsPath
// return the paths of the history, of the record of the command with id,
// and of its servers' results alone, which the form's script gets once
// Stop ended the stream.
func (p apiProject) serverCommandsHistoryPath() string { return p.serverCommandsPath() + "/history" }

func (p apiProject) serverCommandPath(id string) string {
	return p.serverCommandsPath() + "/" + url.PathEscape(id)
}

func (p apiProject) serverCommandResultsPath(id string) string {
	return p.serverCommandPath(id) + "/results"
}

// runCommandPath returns the path of the form with the server with id
// checked, as a server list's row links to it.
func (p apiProject) runCommandPath(serverID string) string {
	return p.serverCommandsPath() + "?" + url.Values{"server_id": {serverID}}.Encode()
}

// runAgainPath returns the path of the form filled in from the command
// with id.
func (p apiProject) runAgainPath(id string) string {
	return p.serverCommandsPath() + "?" + url.Values{"again": {id}}.Encode()
}

// serverExecSetting returns the project's server_exec setting, on when
// the API didn't say.
func (p apiProject) serverExecSetting() string {
	switch p.ServerExec {
	case serverExecReads, serverExecOff:
		return p.ServerExec
	}
	return serverExecOn
}

// serverExecLabel says what a value of the setting allows.
func serverExecLabel(setting string) string {
	switch setting {
	case serverExecReads:
		return "Only as the SSH user"
	case serverExecOff:
		return "Off"
	}
	return "On"
}

// serverExecChoices are the setting's radio buttons, each with what it
// allows.
var serverExecChoices = []radioChoice{
	{value: serverExecOn, label: serverExecLabel(serverExecOn),
		hint: "Members with servers.exec run commands on the servers as root, or as the SSH user."},
	{value: serverExecReads, label: serverExecLabel(serverExecReads),
		hint: "Commands run only as each server's SSH user, or as nobody when that's root: never through sudo."},
	{value: serverExecOff, label: serverExecLabel(serverExecOff), hint: "No command runs on the servers."},
}

// serverColors are the colors of the servers' names in a command's output
// and results, in turn, so that each server's lines read apart: tokens
// for text, never danger, which reads as an error, nor warning, which
// marks stderr's lines.
var serverColors = []string{"text-accent", "text-info", "text-success"}

// serverColor returns the color of the server at position i of a command.
func serverColor(i int) string { return serverColors[i%len(serverColors)] }

// execLine is a line of a command's output, as the page shows it: its
// server's name, in its color, then, for stderr's, err, then the line.
type execLine struct {
	apiExecOutput
	color string
}

// streamLabel marks a line of stderr, or is "" for stdout's.
func (l execLine) streamLabel() string {
	if l.Stream == "stderr" {
		return "err"
	}
	return ""
}

// execView is a command's servers and their results, as the form shows
// them while it runs, and once it ended, and as its record does.
type execView struct {
	project apiProject
	exec    apiServerExec
}

// running reports whether the command still runs.
func (v execView) running() bool { return v.exec.Status != "ended" }

// serverRowID returns the key of the row of the server at position i, which
// a result's row replaces: its ID, or its position once it's deleted.
func (v execView) serverRowID(i int) string {
	if id := v.exec.Servers[i].ServerID; id != nil {
		return *id
	}
	return "#" + strconv.Itoa(i)
}

// statusOf returns the command's status and its label: Running, or how it
// ended.
func (v execView) statusOf() (status, string) {
	if v.running() {
		return statusPending, "Running"
	}
	if v.exec.EndReason == nil || *v.exec.EndReason == execFinished {
		return statusInactive, "Finished"
	}
	return statusWarning, endReasonLabel(*v.exec.EndReason)
}

// endReasonLabel says what ended a command.
func endReasonLabel(reason string) string {
	switch reason {
	case execFinished:
		return "Finished"
	case execClientClosed:
		return "Stopped"
	case "permission_revoked":
		return "Permission revoked"
	case "session_ended":
		return "Signed out"
	case "project_deleted":
		return "Project deleted"
	case "master_restarted":
		return "Master restarted"
	}
	return reason
}

// endText says, in a sentence, how the command ended, after the label of
// its status, or what it does while it runs.
func (v execView) endText() string {
	n := len(v.exec.Servers)
	if v.running() {
		return "Running on " + count(n, "server") + "."
	}
	if v.exec.EndReason == nil {
		return "Ended."
	}
	switch *v.exec.EndReason {
	case execFinished:
		return "Every server's command ended on its own."
	case execClientClosed:
		return "Its stream ended, by Stop or by leaving the page, and each server where it still ran was cancelled."
	case "permission_revoked":
		return "Its runner no longer holds servers.exec in the project. Each server where it still ran was cancelled."
	case "session_ended":
		return "Its runner's session ended. Each server where it still ran was cancelled."
	case "project_deleted":
		return "The project was deleted."
	case "master_restarted":
		return "The master restarted. Each server where it still ran was cancelled."
	}
	return "Ended: " + *v.exec.EndReason + "."
}

// resultOf returns the result of a command's server: its status and its
// label, and the message of an error, or "".
func resultOf(r apiExecServer) (st status, label, message string) {
	if r.Message != nil {
		message = *r.Message
	}
	switch {
	case r.ExitCode != nil && *r.ExitCode == 0:
		return statusSuccess, "Exit code 0", ""
	case r.ExitCode != nil:
		return statusFailed, "Exit code " + strconv.Itoa(*r.ExitCode), ""
	case r.Error == nil:
		return statusPending, "Running", ""
	}
	switch *r.Error {
	case "unreachable":
		return statusFailed, "Unreachable", message
	case "timeout":
		return statusWarning, "Timed out", message
	case execCancelled:
		return statusInactive, "Cancelled", message
	case "sudo_failed":
		return statusFailed, "sudo failed", message
	}
	return statusFailed, "Failed", message
}

// resultsSummary says what each server's command came to, in groups, in
// the order of their first server: "3 exit code 0", "2 exit code 0, 1
// unreachable", or "On 2 servers" while it runs.
func (v execView) resultsSummary() string {
	if v.running() {
		return "On " + count(len(v.exec.Servers), "server")
	}
	var labels []string
	counts := map[string]int{}
	for _, r := range v.exec.Servers {
		_, label, _ := resultOf(r)
		label = strings.ToLower(label[:1]) + label[1:]
		if counts[label] == 0 {
			labels = append(labels, label)
		}
		counts[label]++
	}
	parts := make([]string, len(labels))
	for i, l := range labels {
		parts[i] = strconv.Itoa(counts[l]) + " " + l
	}
	return strings.Join(parts, ", ")
}

// serverNames names the command's servers, in their order.
func (v execView) serverNames() string {
	names := make([]string, len(v.exec.Servers))
	for i, r := range v.exec.Servers {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// runAs says whom the command ran as.
func (v execView) runAs() string {
	if v.exec.NoRoot {
		return "The SSH user, or nobody when that's root"
	}
	return "root"
}

// took returns how long the command ran, or "" while it runs.
func (v execView) took() string {
	if v.exec.EndedAt == nil {
		return ""
	}
	return formatDuration(v.exec.EndedAt.Sub(v.exec.StartedAt))
}

// commandVariable is a variable that a command may reference as ${NAME}:
// the project's, or the platform's that the project doesn't override.
type commandVariable struct {
	name             string
	secret, platform bool
}

// commandForm is the form that runs a command: its servers, as checkboxes
// with All, the command, Run as root, and the time limit.
type commandForm struct {
	project apiProject
	// setting is the project's server_exec setting: off can't be sent,
	// and reads can't run as root.
	setting string
	// servers are the project's servers, and serversUnknown says why
	// they're not shown, when the viewer can't read them: the form then
	// runs on all of them.
	servers        []apiServer
	serversUnknown string
	// checked are the IDs of the servers that are checked, and all says
	// that All is; posted are the checked IDs in the order that the form
	// posted them.
	checked map[string]bool
	posted  []string
	all     bool
	command formField
	root    checkField
	timeout formField
	// variables are the names that ${NAME} may use, and variablesUnknown
	// says why they're not shown.
	variables        []commandVariable
	variablesUnknown string
	// failed is what the post failed with, as a form's notice, for a
	// browser without the page's script; again says that the record that
	// the form was to be filled in from can't be read.
	failed, again *alert
}

// disabled reports whether the form can't be sent: the setting is off.
func (f commandForm) disabled() bool { return f.setting == serverExecOff }

// readsOnly reports whether Run as root is off, and can't be turned on.
func (f commandForm) readsOnly() bool { return f.setting == serverExecReads }

// allField and serverField are the servers' checkboxes: All, then each
// server.
func (f commandForm) allField() checkField {
	return checkField{id: "server-all", name: "all", value: "true", checked: f.all,
		hint: "Every server of the project, those added after this page loaded too."}
}

func (f commandForm) serverField(srv apiServer) checkField {
	return checkField{id: "server-" + srv.ID, name: "server_id", value: srv.ID, checked: f.all || f.checked[srv.ID],
		hint: srv.SSHUser + "@" + hostPort(srv.Address, srv.Port)}
}

// newCommandForm returns the form of proj, empty, with Run as root on
// unless the setting is reads.
func newCommandForm(proj apiProject) commandForm {
	f := commandForm{
		project: proj,
		setting: proj.serverExecSetting(),
		checked: map[string]bool{},
		command: formField{
			id: "command", name: "command", label: "Command", rows: 4, code: true, required: true, verbatim: true,
			hint: "Run by sh on each server, which reads it on stdin: up to 16 KiB. ${NAME} is a variable below, which the " +
				"server's shell gets exported, so its value is data; $${NAME} sends ${NAME} as it is.",
		},
		root: checkField{id: "root", name: "root", value: "true", checked: true,
			hint: "Through sudo -n when the SSH user isn't root. Off runs it as the SSH user, or as nobody when that's root."},
		timeout: formField{
			id: "timeout_seconds", name: "timeout_seconds", label: "Time limit", kind: "text", inputMode: "numeric",
			autocomplete: "off", verbatim: true,
			hint: "Optional. Seconds, from 1 to 3600, on each server. Empty is the master's default, 300 unless MYLAB_SERVER_EXEC_TIMEOUT says otherwise.",
		},
	}
	if f.readsOnly() {
		f.root.checked, f.root.disabled = false, true
		f.root.hint = "The project's settings allow commands only as each server's SSH user, or as nobody when that's root."
	}
	return f
}

// fill fills the form in from what was posted: the servers, All, the
// command, Run as root and the time limit.
func (f *commandForm) fill(values url.Values) {
	f.all = values.Get("all") == "true"
	for _, id := range values["server_id"] {
		if !f.checked[id] {
			f.checked[id] = true
			f.posted = append(f.posted, id)
		}
	}
	f.command.value = lineFeeds(values.Get("command"))
	// What was posted goes to the API, which refuses root where the
	// setting rules it out, though the page didn't.
	f.root.checked = values.Get("root") == "true"
	f.timeout.value = strings.TrimSpace(values.Get("timeout_seconds"))
}

// fillFrom fills the form in from e, a command's record, as Run again
// does: its servers that still exist, its command, whom it ran as, and its
// time limit.
func (f *commandForm) fillFrom(e apiServerExec) {
	for _, r := range e.Servers {
		if r.ServerID != nil {
			f.checked[*r.ServerID] = true
		}
	}
	f.command.value = e.Command
	if !f.readsOnly() {
		f.root.checked = !e.NoRoot
	}
	f.timeout.value = strconv.Itoa(e.TimeoutSeconds)
}

// request returns the API's request of what the form posted: All, or the
// checked servers, in the form's order, which the API checks. A time limit
// that isn't a number of seconds that the API takes is an error of its
// field.
func (f *commandForm) request() (execRequest, bool) {
	req := execRequest{Command: f.command.value, All: f.all, NoRoot: !f.root.checked}
	if !f.all {
		req.ServerIDs = f.posted
	}
	if f.timeout.value != "" {
		n, err := strconv.Atoi(f.timeout.value)
		if err != nil || n < 1 || n > maxExecTimeout {
			f.timeout.err = "Time limit must be a number of seconds, from 1 to 3600."
			return req, false
		}
		req.Timeout = n
	}
	return req, true
}

// loadCommandForm returns proj's form for v, with the servers and the
// variables that it lists: those that v may read. A list that fails, or
// that v may not read, leaves a line that says why, and the form shows
// still.
func (s *server) loadCommandForm(v *viewer, proj apiProject) commandForm {
	f := newCommandForm(proj)
	if !v.perms.canInProject("servers.read") {
		f.serversUnknown = "Listing the servers requires the permission servers.read: the command can run on all of them."
	} else if list, err := v.api.servers(proj.ID); err != nil {
		s.log.Warn("can't list the servers for the server commands' form", "error", err.Error())
		f.serversUnknown = "The servers can't be listed now: the command can run on all of them."
	} else {
		f.servers = list
	}
	if !v.perms.canInProject("variables.read") {
		f.variablesUnknown = "Listing the variables requires the permission variables.read."
		return f
	}
	own, err := v.api.variables(proj.ID, false)
	if err != nil {
		s.log.Warn("can't list the variables for the server commands' form", "error", err.Error())
		f.variablesUnknown = "The variables can't be listed now."
		return f
	}
	for _, x := range own {
		f.variables = append(f.variables, commandVariable{name: x.Name, secret: x.Secret})
	}
	platform, err := v.api.projectPlatformVariables(proj.ID, false)
	if err != nil {
		s.log.Warn("can't list the platform's variables for the server commands' form", "error", err.Error())
		f.variablesUnknown = "The platform's variables can't be listed now."
	}
	for _, x := range platform {
		if !x.Overridden {
			f.variables = append(f.variables, commandVariable{name: x.Name, secret: x.Secret, platform: true})
		}
	}
	slices.SortFunc(f.variables, func(a, b commandVariable) int { return strings.Compare(a.name, b.name) })
	return f
}

// serverCommandForm serves GET /projects/{id}/server-commands: the form
// that runs a command on the project's servers, with the server of the
// query's server_id checked, as a server's row links to it, or filled in
// from the command of its again, as Run again does.
func (s *server) serverCommandForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.exec") {
		s.notAllowed(w, r, v, serverCommandsNotAllowed)
		return
	}
	f := s.loadCommandForm(v, proj)
	q := r.URL.Query()
	for _, id := range q["server_id"] {
		f.checked[id] = true
	}
	if id := q.Get("again"); id != "" {
		e, err := v.api.serverExec(proj.ID, id)
		switch {
		case err == nil:
			f.fillFrom(e)
		case isUnauthenticated(err):
			s.toSignIn(w, r, true)
			return
		default:
			a, _ := s.failure(r, err)
			a.title = "The command can't be filled in."
			f.again = &a
		}
	}
	s.render(w, r, http.StatusOK, serverCommandsPage(s.newPage(r, v, "Server commands"), f))
}

// runServerCommand serves POST /projects/{id}/server-commands, which the
// form's script posts, accepting a stream: it runs the command, and relays
// the API's stream as the page's events, each an HTML fragment that templ
// renders. A refusal of the API's, before the stream, such as a 409 for a
// setting that's off, is one event, exec-refused, with the API's message;
// an ended session is liveEnded. The end of the browser's request, Stop or
// leaving the page, ends the API's stream, which cancels the command on
// each server where it still runs. A post without the script, which
// doesn't accept a stream, renders the form again, with a notice that the
// page needs its script.
func (s *server) runServerCommand(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("servers.exec") {
		s.notAllowed(w, r, v, serverCommandsNotAllowed)
		return
	}
	if !acceptsStream(r) {
		f := s.loadCommandForm(v, proj)
		f.fill(form)
		f.root.checked = f.root.checked && !f.readsOnly()
		f.failed = &alert{kind: noticeError, title: "Command not run.",
			message: "The page runs commands with its script, which streams their output: let the page run scripts, and try again."}
		p := s.newPage(r, v, "Server commands")
		p.path = proj.serverCommandsPath()
		s.render(w, r, http.StatusBadRequest, serverCommandsPage(p, f))
		return
	}
	f := newCommandForm(proj)
	f.fill(form)
	req, valid := f.request()
	if !valid {
		s.refuseCommand(w, r, alert{kind: noticeError, title: "Command not run.", message: f.timeout.err})
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stream, err := v.api.runServerExec(ctx, proj.ID, req)
	switch {
	case isUnauthenticated(err):
		s.endLive(w, r, sessionEnded)
		return
	case err != nil:
		s.refuseCommand(w, r, s.commandRefusal(r, err))
		return
	}
	defer stream.Close()
	live, err := startLive(w)
	if err != nil {
		return
	}
	s.relayCommand(ctx, r, live, stream, proj)
}

// relayCommand relays the API's stream of a command to the browser, as
// the page's events, until it ends, or the browser goes away.
func (s *server) relayCommand(ctx context.Context, r *http.Request, live *liveWriter, stream *apiStream, proj apiProject) {
	// colors are the servers' colors, by ID, from the command's record.
	colors := map[string]string{}
	for {
		e, comment, err := stream.next()
		switch {
		case err != nil:
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				s.log.Warn("a server command's stream failed", "path", r.URL.Path, "error", err.Error())
			}
			return
		case comment:
			err = live.ping()
		case e.name == "closed":
			if reasonOf(e) == sessionEnded {
				_ = live.send("", liveEnded, []byte(sessionEnded))
			}
			return
		default:
			name, c, ok := s.commandEvent(e, proj, colors)
			if !ok {
				continue
			}
			var b bytes.Buffer
			if err := c.Render(ctx, &b); err != nil {
				s.log.Error("can't render a server command's event", "path", r.URL.Path, "event", e.name, "error", err.Error())
				return
			}
			err = live.send(e.id, name, b.Bytes())
		}
		if err != nil {
			return
		}
	}
}

// commandEvent returns the page's event of e, an event of the API's
// stream of a command of proj: its name and its fragment, or ok false for
// one that the page doesn't show. The started event sets colors, the
// servers' colors by ID, which the output's lines take.
func (s *server) commandEvent(e apiEvent, proj apiProject, colors map[string]string) (string, templ.Component, bool) {
	switch e.name {
	case "started", "ended":
		var x apiServerExec
		if err := json.Unmarshal(e.data, &x); err != nil {
			s.log.Warn("a server command's event can't be read", "event", e.name, "error", err.Error())
			return "", nil, false
		}
		if e.name == "started" {
			for i, r := range x.Servers {
				if r.ServerID != nil {
					colors[*r.ServerID] = serverColor(i)
				}
			}
			return execStartedEvent, execResults(execView{project: proj, exec: x}), true
		}
		return execEndedEvent, execResults(execView{project: proj, exec: x}), true
	case "output":
		var o apiExecOutput
		if err := json.Unmarshal(e.data, &o); err != nil {
			s.log.Warn("a server command's line can't be read", "error", err.Error())
			return "", nil, false
		}
		return execOutputEvent, execOutputLine(execLine{apiExecOutput: o, color: colors[o.ServerID]}), true
	case "result":
		var r apiExecServer
		if err := json.Unmarshal(e.data, &r); err != nil {
			s.log.Warn("a server command's result can't be read", "error", err.Error())
			return "", nil, false
		}
		color := ""
		if r.ServerID != nil {
			color = colors[*r.ServerID]
		}
		return execResultEvent, execResultRow(r, color, ptrOr(r.ServerID, "")), true
	}
	return "", nil, false
}

// commandRefusal returns the notice of err, the API's refusal of a
// command, as it says it: a 403's, a 409's, a 404's, a 422's and a 429's
// message as they are, with a field's problem of a 422 that says more.
func (s *server) commandRefusal(r *http.Request, err error) alert {
	e, ok := asAPIError(err)
	if !ok || e.status >= 500 {
		a, _ := s.failure(r, err)
		a.title = "Command not run."
		return a
	}
	if e.status == http.StatusTooManyRequests {
		a, _ := s.failure(r, err)
		a.title = "Command not run."
		if e.retryAfter == 0 {
			a.message = sentence(e.detail)
		}
		return a
	}
	// The API's own problems say it all in their detail; a field's
	// message that says more, as huma's do, follows it.
	msgs := []string{sentence(e.detail)}
	for _, f := range e.fields {
		name := strings.TrimPrefix(f.Location, "body.")
		if label, ok := commandFieldLabels[name]; ok && f.Message != "" && f.Message != e.detail {
			msgs = append(msgs, fieldError(label, f.Message))
		}
	}
	return alert{kind: noticeError, title: "Command not run.", message: strings.Join(msgs, " ")}
}

// commandFieldLabels are the labels of the fields of the API's request, by
// name, which a 422's problems name.
var commandFieldLabels = map[string]string{
	"command": "Command", "server_ids": "Servers", "all": "All servers", "timeout_seconds": "Time limit",
}

// refuseCommand answers the form's post with the stream's one event,
// exec-refused, which says why the command didn't run.
func (s *server) refuseCommand(w http.ResponseWriter, r *http.Request, a alert) {
	var b bytes.Buffer
	if err := alertNotice(a).Render(r.Context(), &b); err != nil {
		s.log.Error("can't render a server command's refusal", "path", r.URL.Path, "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	live, err := startLive(w)
	if err == nil {
		err = live.send("", execRefusedEvent, b.Bytes())
	}
	if err != nil && r.Context().Err() == nil {
		s.log.Warn("can't answer a refused server command", "path", r.URL.Path, "error", err.Error())
	}
}

// acceptsStream reports whether r, a post, accepts a stream of server-sent
// events, as the form's script asks for.
func acceptsStream(r *http.Request) bool {
	for _, v := range r.Header.Values("Accept") {
		for part := range strings.SplitSeq(v, ",") {
			media, _, _ := strings.Cut(strings.TrimSpace(part), ";")
			if strings.EqualFold(strings.TrimSpace(media), sseMediaType) {
				return true
			}
		}
	}
	return false
}

// ptrOr returns *p, or or when p is nil.
func ptrOr(p *string, or string) string {
	if p == nil {
		return or
	}
	return *p
}

// execFilter is the filter of the history, from its query: the user who
// ran the commands, for those who see everyone's, the server that they ran
// on, and the cursor of the page.
type execFilter struct {
	userID, serverID, cursor string
}

// execFilterOf returns the filter of q. A user is none for those who see
// only their own commands.
func execFilterOf(q url.Values, canManage bool) execFilter {
	f := execFilter{serverID: q.Get("server_id"), cursor: q.Get("cursor")}
	if canManage {
		f.userID = q.Get("user_id")
	}
	return f
}

// query returns f as a query, with only what's set.
func (f execFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"user_id": f.userID, "server_id": f.serverID, "cursor": f.cursor} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f execFilter) filtered() bool { return f.userID != "" || f.serverID != "" }

// historyView is the history of a project's commands: a page of them,
// newest first, with the filter, and the links to the next page and back
// to the first.
type historyView struct {
	project apiProject
	filter  execFilter
	list    []apiServerExec
	// next is the API's next_cursor, or "" on the last page.
	next string
	// viewer is the signed-in user, whose commands are theirs.
	viewer string
	// members name the users, for those who may read them; servers are
	// the project's, which the server filter lists, for those who may.
	members []apiMember
	servers []apiServer
	// canManage shows everyone's commands, who ran each, and the user
	// filter.
	canManage bool
}

// path returns the path of the history with f.
func (v historyView) path(f execFilter) string {
	if q := f.query(); len(q) > 0 {
		return v.project.serverCommandsHistoryPath() + "?" + q.Encode()
	}
	return v.project.serverCommandsHistoryPath()
}

// olderPath and newestPath return the paths of the next page, and of the
// first, with the same filters.
func (v historyView) olderPath() string {
	f := v.filter
	f.cursor = v.next
	return v.path(f)
}

func (v historyView) newestPath() string {
	f := v.filter
	f.cursor = ""
	return v.path(f)
}

// intro is the line under the history's title.
func (v historyView) intro() string {
	if v.canManage {
		return "Everyone's commands on the project's servers, newest first: who ran each, as written, where, and what it came to. Their output is never kept."
	}
	return "Your commands on the project's servers, newest first: as written, where, and what each came to. Their output is never kept."
}

// empty is what the history says when it has no commands.
func (v historyView) empty() string {
	if v.filter.filtered() {
		return "No commands match the filters."
	}
	if v.canManage {
		return "No one has run a command on the project's servers yet."
	}
	return "You haven't run a command on the project's servers yet."
}

// userName returns the name of the user with id: You, for the viewer, a
// member's display name, or their email, or a user and their ID's start.
func (v historyView) userName(id string) string {
	return nameOfMember(v.members, v.viewer, id)
}

// nameOfMember returns the name of the user with id among members: You, for
// viewer, a member's display name, or their email if they have none, or,
// for one whom the page doesn't know, a user and their ID's start.
func nameOfMember(members []apiMember, viewer, id string) string {
	if id == viewer {
		return "You"
	}
	if i := slices.IndexFunc(members, func(m apiMember) bool { return m.UserID == id }); i >= 0 {
		if members[i].DisplayName != "" {
			return members[i].DisplayName
		}
		return members[i].Email
	}
	return "User " + shortID(id)
}

// userField and serverField are the filter's selects: the user's, for
// those who see everyone's commands, and the server's, for those who may
// read the servers.
func (v historyView) userField() selectField {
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

func (v historyView) serverField() selectField {
	f := selectField{id: "server_id", name: "server_id", label: "Server", value: v.filter.serverID,
		options: []selectOption{{value: "", label: "Any"}}}
	for _, srv := range v.servers {
		f.options = append(f.options, selectOption{value: srv.ID, label: srv.Name})
	}
	if id := v.filter.serverID; id != "" && !slices.ContainsFunc(f.options, func(o selectOption) bool { return o.value == id }) {
		f.options = append(f.options, selectOption{value: id, label: "Server " + shortID(id)})
	}
	return f
}

// execOf returns the view of a command of the history.
func (v historyView) execOf(e apiServerExec) execView { return execView{project: v.project, exec: e} }

// commandLine returns a command's first line, cut to 200 characters, for
// a row of the history: its page shows it whole.
func commandLine(command string) string {
	line, _, more := strings.Cut(command, "\n")
	if r := []rune(line); len(r) > 200 {
		line, more = string(r[:200]), true
	}
	if more {
		line += " …"
	}
	return line
}

// serverCommandHistory serves GET /projects/{id}/server-commands/history:
// a page of the project's commands on its servers, newest first, the
// viewer's own, or everyone's for a holder of members.manage, filtered by
// its query, which a GET form sets, with the link to the next page.
func (s *server) serverCommandHistory(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.exec") {
		s.notAllowed(w, r, v, serverCommandsNotAllowed)
		return
	}
	hv := historyView{project: proj, viewer: v.user.ID, canManage: v.perms.canInProject("members.manage")}
	hv.filter = execFilterOf(r.URL.Query(), hv.canManage)
	page, err := v.api.serverExecs(proj.ID, hv.filter)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	hv.list = page.Items
	if page.NextCursor != nil {
		hv.next = *page.NextCursor
	}
	// The members name the users, and the servers fill the filter: should
	// they fail, the history still shows.
	if hv.canManage && v.perms.canInProject("members.read") {
		if hv.members, err = v.api.members(proj.ID); err != nil {
			s.log.Warn("can't list the members for the server commands' history", "error", err.Error())
		}
	}
	if v.perms.canInProject("servers.read") {
		if hv.servers, err = v.api.servers(proj.ID); err != nil {
			s.log.Warn("can't list the servers for the server commands' history", "error", err.Error())
		}
	}
	s.render(w, r, http.StatusOK, serverCommandHistoryPage(s.newPage(r, v, "Server command history"), hv))
}

// commandRecordView is a command's record: the command, who ran it, and
// each server's result.
type commandRecordView struct {
	execView
	// user names who ran it.
	user string
}

// showServerCommand serves GET /projects/{id}/server-commands/{exec_id}:
// the record of a command, the viewer's own, or anyone's for a holder of
// members.manage, with Run again.
func (s *server) showServerCommand(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.exec") {
		s.notAllowed(w, r, v, serverCommandsNotAllowed)
		return
	}
	e, err := v.api.serverExec(proj.ID, r.PathValue("exec_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	rv := commandRecordView{execView: execView{project: proj, exec: e}}
	var members []apiMember
	if e.UserID != v.user.ID && v.perms.canInProject("members.read") {
		if members, err = v.api.members(proj.ID); err != nil {
			s.log.Warn("can't list the members for a server command's record", "error", err.Error())
		}
	}
	rv.user = nameOfMember(members, v.user.ID, e.UserID)
	s.render(w, r, http.StatusOK, serverCommandPage(s.newPage(r, v, "Server command"), rv))
}

// serverCommandResults serves GET
// /projects/{id}/server-commands/{exec_id}/results, which the form's
// script gets once Stop, or a lost connection, ended the stream: the
// command's servers and their results, as its record has them, alone.
func (s *server) serverCommandResults(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.exec") {
		s.notAllowed(w, r, v, serverCommandsNotAllowed)
		return
	}
	e, err := v.api.serverExec(proj.ID, r.PathValue("exec_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	var b bytes.Buffer
	if err := execResults(execView{project: proj, exec: e}).Render(r.Context(), &b); err != nil {
		s.log.Error("can't render a server command's results", "path", r.URL.Path, "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_, _ = b.WriteTo(w)
}

// timeLimit says a command's time limit: "300 seconds".
func (v execView) timeLimit() string {
	return count(v.exec.TimeoutSeconds, "second")
}
