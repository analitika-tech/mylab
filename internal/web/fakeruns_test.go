package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeRun is a playbook run of a fakeProject: a copy of its playbook, and
// its output, in chunks.
type fakeRun struct {
	id                       string
	playbookID, playbookName string
	builtinKey               string
	// platformPlaybookID is the platform playbook's, whose runs have no
	// playbookID, and deleted is whether it's gone.
	platformPlaybookID      string
	deleted                 bool
	version                 int64
	content                 string
	mode, status            string
	serverIDs, extraVarKeys []string
	timeout                 int64
	exitCode                *int
	errCode, errMessage     string
	created                 time.Time
	started, finished       *time.Time
	// chunks are its output, each an event of its stream.
	chunks []string
	// used are the variables that it used, or nil for fakeUsed's.
	used []map[string]any
	// jobID and jobName are the job's that started it (RUN-10), or "".
	jobID, jobName string
}

// json returns r as the API shows a run, with its playbook's content if
// detail.
func (r *fakeRun) json(detail bool) map[string]any {
	pb := map[string]any{"id": nil, "platform_playbook_id": nil, "builtin_key": nil, "name": r.playbookName, "version": nil, "content_hash": hashOf(r.content)}
	switch {
	case r.builtinKey != "":
		pb["builtin_key"] = r.builtinKey
	case r.platformPlaybookID != "":
		pb["platform_playbook_id"], pb["version"] = r.platformPlaybookID, r.version
	case r.deleted:
		pb["version"] = r.version
	default:
		pb["id"], pb["version"] = r.playbookID, r.version
	}
	var runErr any
	if r.errCode != "" {
		runErr = map[string]string{"code": r.errCode, "message": r.errMessage}
	}
	j := map[string]any{
		"id": r.id, "playbook": pb, "mode": r.mode, "status": r.status, "server_ids": r.serverIDs,
		"extra_var_keys": r.extraVarKeys, "variables_used": fakeUsed(r.used),
		"timeout_seconds": r.timeout, "exit_code": r.exitCode, "error": runErr, "output_bytes": len(strings.Join(r.chunks, "")),
		"output_truncated": false, "created_at": r.created, "created_by": "u-creator", "started_at": r.started,
		"finished_at": r.finished, "cancelled_by": nil,
	}
	j["job"] = nil
	if r.jobID != "" {
		j["job"] = map[string]string{"id": r.jobID, "name": r.jobName}
	}
	if detail {
		j["playbook_content"] = r.content
	}
	return j
}

func (r *fakeRun) active() bool { return r.status == runQueued || r.status == runRunning }

// addRun adds to p a run of pb, in mode, with status, created at
// fakeCreated, with the output chunks, and returns it.
func (f *fakeAPI) addRun(p *fakeProject, pb *fakePlaybook, mode, status string, chunks ...string) *fakeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	started := fakeCreated.Add(time.Second)
	r := &fakeRun{
		id: fmt.Sprintf("run-%04d", f.nextID), playbookID: pb.id, playbookName: pb.name, version: pb.version,
		content: pb.content, mode: mode, status: status, serverIDs: []string{}, extraVarKeys: []string{}, timeout: 7200,
		created: fakeCreated, started: &started, chunks: chunks,
	}
	if !r.active() {
		finished := started.Add(125 * time.Second)
		r.finished = &finished
		code := 0
		if status == runFailed {
			code = 2
			r.errCode, r.errMessage = "ansible_failed", "ansible-playbook exited with 2"
		}
		r.exitCode = &code
	}
	p.runs = append(p.runs, r)
	return r
}

// fakeStartRequest is the body of POST /projects/{id}/playbook-runs.
type fakeStartRequest struct {
	PlaybookID         string         `json:"playbook_id"`
	PlatformPlaybookID string         `json:"platform_playbook_id"`
	Builtin            string         `json:"builtin"`
	Mode               string         `json:"mode"`
	ServerIDs          []string       `json:"server_ids"`
	ExtraVars          map[string]any `json:"extra_vars"`
	TimeoutSeconds     int            `json:"timeout_seconds"`
}

// servePlaybookRuns answers the operations of the runs of the project with
// projectID, of the user with email, below /projects/{id}/playbook-runs:
// GET and POST of the list, GET of a run, POST of its cancel, and GET of
// its output, as text, or as a stream that replays the chunks, then ends
// with end, for a run that has finished. As the API does, it checks first
// that the user sees the project, then the operation's permission.
func (f *fakeAPI) servePlaybookRuns(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	id, sub, _ := strings.Cut(rest, "/")
	need := map[string]string{
		"GET ": "playbook_runs.read", "POST ": "playbook_runs.execute", "GET id": "playbook_runs.read",
		"POST cancel": "playbook_runs.cancel", "GET output": "playbook_runs.read",
	}
	key := r.Method + " " + sub
	if id != "" && sub == "" {
		key = r.Method + " id"
	}
	perm, ok := need[key]
	if !ok || id == "" && rest != "" {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	case rest == "" && r.Method == http.MethodGet:
		f.listRuns(w, r, p)
		return
	case rest == "":
		f.startRun(w, r, email, p, body)
		return
	}
	i := slices.IndexFunc(p.runs, func(run *fakeRun) bool { return run.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "run_not_found", "the run doesn't exist")
		return
	}
	run := p.runs[i]
	switch sub {
	case "":
		writeJSON(w, http.StatusOK, run.json(true))
	case "cancel":
		if !run.active() {
			writeProblem(w, http.StatusConflict, "run_finished", "the run has finished: there's nothing to cancel")
			return
		}
		run.status = runCancelled
		now := time.Now()
		run.finished = &now
		writeJSON(w, http.StatusAccepted, run.json(false))
	case "output":
		if r.URL.Query().Get("format") == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(strings.Join(run.chunks, "")))
			return
		}
		f.streamOutput(w, r, run)
	}
}

// listRuns answers GET /projects/{id}/playbook-runs of p: its runs, newest
// first, filtered by the query, a page at a time.
func (f *fakeAPI) listRuns(w http.ResponseWriter, r *http.Request, p *fakeProject) {
	q := r.URL.Query()
	if s := q.Get("status"); s != "" && !slices.Contains(runStatuses, s) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "query.status", Message: "isn't a status"})
		return
	}
	items := []map[string]any{}
	for _, run := range slices.Backward(p.runs) {
		if pid := q.Get("playbook_id"); pid != "" && run.playbookID != pid ||
			q.Get("platform_playbook_id") != "" && run.platformPlaybookID != q.Get("platform_playbook_id") ||
			q.Get("builtin_key") != "" && run.builtinKey != q.Get("builtin_key") ||
			q.Get("job_id") != "" && run.jobID != q.Get("job_id") ||
			q.Get("status") != "" && run.status != q.Get("status") {
			continue
		}
		items = append(items, run.json(false))
	}
	writeOrderedPage(w, r, items, "id", true)
}

// startRun answers POST /projects/{id}/playbook-runs of p, in the API's
// order: the playbook, or the built-in, with its extra permissions and its
// parameters; the targets; the timeout; the variables that the
// playbook references, all of which p must have; and no run in progress.
// A request with an Idempotency-Key that started a run gets that run again.
func (f *fakeAPI) startRun(w http.ResponseWriter, r *http.Request, email string, p *fakeProject, body []byte) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeProblem(w, http.StatusBadRequest, "idempotency_key_required", "the request needs an Idempotency-Key")
		return
	}
	if id, ok := f.idempotent[key]; ok {
		for _, run := range p.runs {
			if run.id == id {
				writeJSON(w, http.StatusAccepted, run.json(false))
				return
			}
		}
	}
	var in fakeStartRequest
	if err := json.Unmarshal(body, &in); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_body", "the body isn't JSON")
		return
	}
	// pb is the saved playbook, or, for a built-in, its name and content.
	var pb *fakePlaybook
	builtinKey := ""
	if in.Builtin != "" {
		b, ok := builtinNamed(in.Builtin)
		if !ok {
			writeProblem(w, http.StatusNotFound, "builtin_playbook_not_found", "the built-in playbook doesn't exist",
				fieldProblem{Location: "body.builtin", Message: "isn't a built-in playbook"})
			return
		}
		for _, perm := range b.extra {
			if !slices.Contains(f.projectPermissionsLocked(email, p), perm) {
				writePermissionDenied(w, perm)
				return
			}
		}
		if b.cluster != "" && b.cluster != "swarm" {
			writeProblem(w, http.StatusUnprocessableEntity, "builtin_cluster_type_mismatch", b.key+" is for "+b.cluster+" projects")
			return
		}
		if !builtinArguments(w, b, in.ExtraVars) {
			return
		}
		for j, sid := range in.ServerIDs {
			i := slices.IndexFunc(p.servers, func(s *fakeServer) bool { return s.id == sid })
			if b.forms && i >= 0 && p.servers[i].clusterRole == clusterRoleDatabase {
				writeProblem(w, http.StatusUnprocessableEntity, "database_server",
					b.key+" forms the project's cluster, and never targets a database server, which is in no cluster: leave it out",
					fieldProblem{Location: "body.server_ids[" + strconv.Itoa(j) + "]", Message: p.servers[i].name + " is a database server, in no cluster"})
				return
			}
		}
		pb, builtinKey = &fakePlaybook{name: b.name, content: b.content}, b.key
	} else if in.PlatformPlaybookID != "" {
		if pb = f.platformRun(w, p, in.PlatformPlaybookID, in.ServerIDs); pb == nil {
			return
		}
	} else {
		i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == in.PlaybookID })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "playbook_not_found", "the playbook doesn't exist",
				fieldProblem{Location: "body.playbook_id", Message: "isn't a playbook of the project"})
			return
		}
		pb = p.playbooks[i]
	}
	onMaster := in.PlatformPlaybookID != "" && !needsServers(pb.content)
	if len(p.servers) == 0 && !onMaster {
		writeProblem(w, http.StatusUnprocessableEntity, "no_servers", "the project has no servers: add one before running a playbook")
		return
	}
	var unknown []fieldProblem
	for j, sid := range in.ServerIDs {
		if !slices.ContainsFunc(p.servers, func(s *fakeServer) bool { return s.id == sid }) {
			unknown = append(unknown, fieldProblem{Location: "body.server_ids[" + strconv.Itoa(j) + "]", Message: "isn't a server of the project"})
		}
	}
	if len(unknown) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "unknown_servers", "the run targets servers that the project doesn't have", unknown...)
		return
	}
	if in.TimeoutSeconds != 0 && in.TimeoutSeconds < 60 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.timeout_seconds", Message: "isn't from 60 to 7200 seconds, the master's longest"})
		return
	}
	for k := range in.ExtraVars {
		if builtinKey == "" && (strings.HasPrefix(k, "mylab_") || strings.HasPrefix(k, "ansible_")) {
			writeProblem(w, http.StatusUnprocessableEntity, "extra_var_reserved", "the extra vars have reserved keys",
				fieldProblem{Location: "body.extra_vars." + k, Message: "is reserved: mylab_vars and mylab_* are the master's, and ansible_* are Ansible's own"})
			return
		}
	}
	if builtinKey == "" && literalExtraVars(w, in.ExtraVars) {
		return
	}
	var missing []fieldProblem
	for _, name := range validateFake(pb.content).variables() {
		// A platform playbook that declares any takes every name from the
		// platform alone (RES-10).
		if len(pb.declared()) > 0 {
			if !slices.ContainsFunc(f.platform.variables, func(x *fakeVariable) bool { return x.name == name }) {
				missing = append(missing, fieldProblem{Location: "variables[" + strconv.Itoa(len(missing)) + "].name", Message: name})
			}
			continue
		}
		if x, _ := f.variableIn(p, name); x == nil {
			missing = append(missing, fieldProblem{Location: "variables[" + strconv.Itoa(len(missing)) + "].name", Message: name})
		}
	}
	if len(missing) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing", "neither the project nor the platform has the variables …", missing...)
		return
	}
	for _, run := range p.runs {
		if run.active() {
			writeProblem(w, http.StatusConflict, "run_in_progress", "this playbook has a run queued or running in the project",
				fieldProblem{Location: "run_id", Message: run.id})
			return
		}
	}
	f.nextID++
	mode := in.Mode
	if mode == "" {
		mode = modeRun
	}
	timeout := int64(in.TimeoutSeconds)
	if timeout == 0 {
		timeout = 7200
	}
	keys := []string{}
	for k := range in.ExtraVars {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	servers := in.ServerIDs
	if onMaster {
		servers = []string{}
	} else if len(servers) == 0 {
		for _, s := range p.servers {
			servers = append(servers, s.id)
		}
	}
	run := &fakeRun{
		id: fmt.Sprintf("run-%04d", f.nextID), playbookID: pb.id, playbookName: pb.name, version: pb.version,
		builtinKey: builtinKey, content: pb.content, mode: mode, status: runQueued, serverIDs: servers, extraVarKeys: keys,
		timeout: timeout, created: time.Now(), used: f.usedIn(p, validateFake(pb.content).variables()),
	}
	if in.PlatformPlaybookID != "" {
		run.playbookID, run.platformPlaybookID = "", pb.id
	}
	p.runs = append(p.runs, run)
	if f.idempotent == nil {
		f.idempotent = map[string]string{}
	}
	f.idempotent[key] = run.id
	writeJSON(w, http.StatusAccepted, run.json(false))
}

// streamOutput answers GET .../output of run as a stream: the chunks after
// Last-Event-ID, each an output event with its number as its ID, then, for
// a run that has finished, end.
func (f *fakeAPI) streamOutput(w http.ResponseWriter, r *http.Request, run *fakeRun) {
	after, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
	startFakeStream(w)
	for i, chunk := range run.chunks {
		if i+1 <= after {
			continue
		}
		data, _ := json.Marshal(map[string]any{"seq": i + 1, "text": chunk})
		writeFrame(w, "id: "+strconv.Itoa(i+1)+"\nevent: output\ndata: "+string(data)+"\n\n")
	}
	if !run.active() {
		data, _ := json.Marshal(map[string]any{"status": run.status, "exit_code": run.exitCode, "error": nil})
		writeFrame(w, "id: "+strconv.Itoa(len(run.chunks))+"\nevent: end\ndata: "+string(data)+"\n\n")
	}
}
