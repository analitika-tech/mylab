package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeExec is a command on a fakeProject's servers (RUN-07), which the fake
// runs by its words: "echo X" prints X on each server, "fail N" exits with
// N, "err X" prints X on stderr, "sleep" runs until its stream ends, and
// each of the project's secret variables that it references as ${NAME}
// prints [masked:NAME]. A server named down is unreachable.
type fakeExec struct {
	id, email, command string
	noRoot             bool
	timeout            int
	status, endReason  string
	started            time.Time
	ended              *time.Time
	servers            []fakeExecServer
}

// fakeExecServer is a server of a fakeExec, with its result.
type fakeExecServer struct {
	id, name string
	exitCode *int
	err, msg string
}

// json returns r as the API shows a command's server.
func (r fakeExecServer) json() map[string]any {
	j := map[string]any{"server_id": r.id, "name": r.name, "exit_code": r.exitCode, "error": nil, "message": nil}
	if r.err != "" {
		j["error"], j["message"] = r.err, r.msg
	}
	return j
}

// json returns e as the API shows a command.
func (e *fakeExec) json() map[string]any {
	servers := make([]map[string]any, len(e.servers))
	for i, r := range e.servers {
		servers[i] = r.json()
	}
	j := map[string]any{
		"id": e.id, "user_id": fakeUserID(e.email), "command": e.command, "no_root": e.noRoot, "timeout_seconds": e.timeout,
		"status": e.status, "end_reason": nil, "started_at": e.started, "ended_at": nil, "servers": servers,
	}
	if e.ended != nil {
		j["end_reason"], j["ended_at"] = e.endReason, *e.ended
	}
	return j
}

// addExec adds to p an ended command of the user with email, which ran
// command on servers, each with the exit code 0, started at started.
func (f *fakeAPI) addExec(p *fakeProject, email, command string, started time.Time, servers ...*fakeServer) *fakeExec {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	ended := started.Add(3 * time.Second)
	e := &fakeExec{id: fmt.Sprintf("exec-%04d", f.nextID), email: email, command: command, timeout: 300, status: "ended",
		endReason: "finished", started: started, ended: &ended}
	for _, s := range servers {
		e.servers = append(e.servers, fakeExecServer{id: s.id, name: s.name, exitCode: new(0)})
	}
	p.execs = append(p.execs, e)
	return e
}

// serveExecs answers the operations of p's commands, of the user with
// email, below /projects/{id}/server-execs: rest is "" for the list, or a
// command's ID. As the API does, a command needs servers.exec, and another
// user's needs members.manage too.
func (f *fakeAPI) serveExecs(w http.ResponseWriter, r *http.Request, email, id, rest string) {
	p := f.visibleProjectLocked(email, id)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	perms := f.projectPermissionsLocked(email, p)
	if !slices.Contains(perms, "servers.exec") {
		writePermissionDenied(w, "servers.exec")
		return
	}
	manage := slices.Contains(perms, "members.manage")
	if rest != "" {
		i := slices.IndexFunc(p.execs, func(e *fakeExec) bool { return e.id == rest && (manage || e.email == email) })
		if r.Method != http.MethodGet || i < 0 {
			writeProblem(w, http.StatusNotFound, "server_exec_not_found", "the project has no command on its servers with the ID")
			return
		}
		writeJSON(w, http.StatusOK, p.execs[i].json())
		return
	}
	q := r.URL.Query()
	user := q.Get("user_id")
	if user != "" && user != fakeUserID(email) && !manage {
		writePermissionDenied(w, "members.manage")
		return
	}
	items := []map[string]any{}
	for _, e := range slices.Backward(p.execs) {
		switch {
		case !manage && e.email != email, user != "" && fakeUserID(e.email) != user:
			continue
		case q.Get("server_id") != "" && !slices.ContainsFunc(e.servers, func(s fakeExecServer) bool { return s.id == q.Get("server_id") }):
			continue
		}
		items = append(items, e.json())
	}
	writeOrderedPage(w, r, items, "id", true)
}

// fakeExecReference is a ${NAME} reference of a command.
var fakeExecReference = regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*)\}`)

// serveRunExec answers POST /projects/{id}/server-execs with the API's
// checks, in its order, then the command's stream: started, each server's
// output and result, then ended. It's served outside the fake's lock,
// which it takes as it needs, since a command lasts as long as its stream.
func (f *fakeAPI) serveRunExec(w http.ResponseWriter, r *http.Request, id string) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(),
		remoteAddr: r.RemoteAddr, body: string(body)})
	e, p, ok := f.startExecLocked(w, r, id, body)
	f.mu.Unlock()
	if !ok {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	seq := 0
	send := func(event string, data any) bool {
		b, _ := json.Marshal(data)
		seq++
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", seq, event, b); err != nil {
			return false
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		return true
	}
	f.mu.Lock()
	started := e.json()
	masks := map[string]bool{}
	for _, x := range p.variables {
		masks[x.name] = x.secret
	}
	f.mu.Unlock()
	_, _ = fmt.Fprint(w, ": ping\n\n")
	send("started", started)
	words := strings.Fields(e.command)
	cancelled := false
	for i := range e.servers {
		s := &e.servers[i]
		switch {
		case s.name == "down":
			s.err, s.msg = "unreachable", "dial tcp 10.0.0.99:22: connect: no route to host"
		case len(words) > 0 && words[0] == "sleep":
			send("output", map[string]any{"server_id": s.id, "name": s.name, "stream": "stdout", "line": "sleeping"})
			<-r.Context().Done()
			cancelled = true
			s.err, s.msg = "cancelled", "the command's stream ended, and the master closed the session"
		default:
			code := 0
			for _, line := range fakeExecLines(e.command, masks) {
				stream := "stdout"
				if strings.HasPrefix(e.command, "err ") {
					stream = "stderr"
				}
				send("output", map[string]any{"server_id": s.id, "name": s.name, "stream": stream, "line": line})
			}
			if len(words) == 2 && words[0] == "fail" {
				code, _ = strconv.Atoi(words[1])
			}
			s.exitCode = new(code)
		}
		if cancelled {
			break
		}
		send("result", s.json())
	}
	f.mu.Lock()
	now := time.Now()
	e.status, e.ended, e.endReason = "ended", &now, "finished"
	if cancelled {
		e.endReason = "client_closed"
		for i := range e.servers {
			if e.servers[i].exitCode == nil && e.servers[i].err == "" {
				e.servers[i].err, e.servers[i].msg = "cancelled", "the command's stream ended, and the master closed the session"
			}
		}
	}
	ended := e.json()
	f.mu.Unlock()
	if !cancelled {
		send("ended", ended)
	}
}

// fakeExecLines are the lines that command prints on a server: echo's and
// err's words, with each secret variable that it references masked, as
// [masked:NAME], and a variable that isn't secret as its name's value.
func fakeExecLines(command string, masks map[string]bool) []string {
	words := strings.Fields(command)
	if len(words) < 2 || words[0] != "echo" && words[0] != "err" {
		return nil
	}
	line := strings.Join(words[1:], " ")
	return []string{fakeExecReference.ReplaceAllStringFunc(line, func(ref string) string {
		name := fakeExecReference.FindStringSubmatch(ref)[1]
		if masks[name] {
			return "[masked:" + name + "]"
		}
		return "value-of-" + name
	})}
}

// startExecLocked checks a command of the request, r, in the API's order,
// and answers a refusal: the session, the project, servers.exec, the
// Origin, the setting, the command, the servers and the variables. It
// returns the command, stored as running, and its project.
func (f *fakeAPI) startExecLocked(w http.ResponseWriter, r *http.Request, id string, body []byte) (*fakeExec, *fakeProject, bool) {
	email := ""
	if s, ok := f.sessions[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
		email = s.email
	}
	if email == "" {
		writeUnauthenticated(w)
		return nil, nil, false
	}
	p := f.visibleProjectLocked(email, id)
	if p == nil {
		writeProjectNotFound(w)
		return nil, nil, false
	}
	if !slices.Contains(f.projectPermissionsLocked(email, p), "servers.exec") {
		writePermissionDenied(w, "servers.exec")
		return nil, nil, false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host && o != "https://"+r.Host {
		writeProblem(w, http.StatusForbidden, "origin_not_allowed", "the request's origin isn't allowed")
		return nil, nil, false
	}
	var in struct {
		Command   string   `json:"command"`
		ServerIDs []string `json:"server_ids"`
		All       bool     `json:"all"`
		NoRoot    bool     `json:"no_root"`
		Timeout   int      `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid")
		return nil, nil, false
	}
	switch {
	case p.serverExec == serverExecOff:
		writeProblem(w, http.StatusConflict, "server_exec_disabled",
			"the project's server_exec setting is off: no command runs on its servers, until an owner changes it")
		return nil, nil, false
	case p.serverExec == serverExecReads && !in.NoRoot:
		writeProblem(w, http.StatusConflict, "server_exec_disabled",
			"the project's server_exec setting is reads: a command runs only as the SSH user, with --no-root")
		return nil, nil, false
	case strings.TrimSpace(in.Command) == "":
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the command is empty",
			fieldProblem{Location: "body.command", Message: "the command is empty"})
		return nil, nil, false
	case !in.All && len(in.ServerIDs) == 0:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "give the servers to run the command on, or all",
			fieldProblem{Location: "body.server_ids", Message: "give the servers to run the command on, or all"})
		return nil, nil, false
	}
	f.nextID++
	e := &fakeExec{id: fmt.Sprintf("exec-%04d", f.nextID), email: email, command: in.Command, noRoot: in.NoRoot,
		timeout: cmp.Or(in.Timeout, 300), status: "running", started: time.Now()}
	for _, s := range p.servers {
		if in.All || slices.Contains(in.ServerIDs, s.id) {
			e.servers = append(e.servers, fakeExecServer{id: s.id, name: s.name})
		}
	}
	if len(e.servers) != len(in.ServerIDs) && !in.All {
		writeProblem(w, http.StatusNotFound, "server_not_found", "the project has no server with the ID")
		return nil, nil, false
	}
	var missing []string
	for _, m := range fakeExecReference.FindAllStringSubmatch(in.Command, -1) {
		if !slices.ContainsFunc(p.variables, func(x *fakeVariable) bool { return x.name == m[1] }) {
			missing = append(missing, m[1])
		}
	}
	if len(missing) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing",
			"the variables that the command references aren't set: "+strings.Join(missing, ", "))
		return nil, nil, false
	}
	p.execs = append(p.execs, e)
	return e, p, true
}
