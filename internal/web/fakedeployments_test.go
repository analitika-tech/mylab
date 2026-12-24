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

// fakeForgottenLine is the output of a removal that forgets its stack.
const fakeForgottenLine = "[mylab] forgotten: nothing was removed from the cluster\n"

// fakeDeployment is a deployment of a fakeStack, or of a fakeResource, of
// a fakeProject: its output, in chunks.
type fakeDeployment struct {
	id                string
	stack             *fakeStack
	resource          *fakeResource
	deleteVolumes     bool
	action, status    string
	revision          int64
	workerID          string
	timeout           int64
	created           time.Time
	started, finished *time.Time
	cancelledBy       string
	chunks            []string
	// service is the service that a refresh updates, and trigger what
	// started it, "" for api.
	service, trigger string
	// used are the variables that it used, or nil for fakeUsed's.
	used []map[string]any
	// workload is the workload that a resource's refresh updates, or nil.
	workload map[string]any
}

func (d *fakeDeployment) active() bool { return d.status == runQueued || d.status == runRunning }

// json returns d as the API shows a deployment.
func (d *fakeDeployment) json() map[string]any {
	var revision, worker, cancelled, service any
	if d.action == actionDeploy {
		revision = d.revision
	}
	if d.service != "" {
		service = d.service
	}
	trigger := d.trigger
	if trigger == "" {
		trigger = "api"
	}
	if d.workerID != "" {
		worker = d.workerID
	}
	if d.cancelledBy != "" {
		cancelled = d.cancelledBy
	}
	var stackID, resourceID any
	if d.stack != nil {
		stackID = d.stack.id
	}
	if d.resource != nil {
		resourceID = d.resource.id
	}
	return map[string]any{
		"id": d.id, "stack_id": stackID, "resource_id": resourceID, "workload": d.workload, "action": d.action,
		"service_name": service, "revision_number": revision,
		"status": d.status, "trigger": trigger, "worker_id": worker,
		"variables_used":  fakeUsed(d.used),
		"timeout_seconds": d.timeout, "output_bytes": len(strings.Join(d.chunks, "")), "output_truncated": false,
		"created_at": d.created, "created_by": "u-admin", "started_at": d.started, "finished_at": d.finished,
		"cancelled_by": cancelled,
	}
}

// addDeployment adds to p a deployment of st, with action, of its latest
// revision for a deploy, with status, on the worker workerID, once it has
// started, with the output chunks, and returns it.
func (f *fakeAPI) addDeployment(p *fakeProject, st *fakeStack, action, status, workerID string, chunks ...string) *fakeDeployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.newDeploymentLocked(p, st, action)
	d.status, d.chunks = status, chunks
	if status != runQueued {
		started := d.created.Add(time.Second)
		d.started, d.workerID = &started, workerID
	}
	if !d.active() {
		finished := d.started.Add(42 * time.Second)
		d.finished = &finished
	}
	return d
}

// newDeploymentLocked adds to p a queued deployment of st, with action, of
// its latest revision for a deploy, and returns it.
func (f *fakeAPI) newDeploymentLocked(p *fakeProject, st *fakeStack, action string) *fakeDeployment {
	f.nextID++
	d := &fakeDeployment{
		id: fmt.Sprintf("dep-%04d", f.nextID), stack: st, action: action, status: runQueued, timeout: 900,
		created: fakeCreated.Add(time.Duration(f.nextID) * time.Minute),
	}
	switch action {
	case actionDeploy:
		d.revision = st.latest().number
		d.chunks = []string{"[mylab] deploying revision " + strconv.FormatInt(d.revision, 10) + " of " + st.name + "\n"}
	case actionRefresh:
		d.chunks = []string{"[mylab] refreshing a service of the stack " + st.name + "\n"}
	case actionRestart:
		d.chunks = []string{"[mylab] restarting a service of the stack " + st.name + "\n"}
	default:
		d.timeout = 300
		d.chunks = []string{"[mylab] removing " + st.name + " from the cluster\n"}
	}
	p.deployments = append(p.deployments, d)
	return d
}

// activeDeployment returns p's deployment of st that's queued or running,
// or nil.
func (p *fakeProject) activeDeployment(st *fakeStack) *fakeDeployment {
	for _, d := range p.deployments {
		if d.stack == st && d.active() {
			return d
		}
	}
	return nil
}

// mayBeDeployed reports whether st may be in p's cluster: a deploy of it
// started after its last removal that succeeded, if any.
func (p *fakeProject) mayBeDeployed(st *fakeStack) bool {
	deployed := false
	for _, d := range p.deployments {
		switch {
		case d.stack != st:
		case d.action == actionRemove && d.status == runSucceeded:
			deployed = false
		case d.action == actionDeploy && d.started != nil:
			deployed = true
		}
	}
	return deployed
}

// fakeDeployRequest is the body of a deploy's, a restore's and an
// undeploy's posts.
type fakeDeployRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Confirm          string `json:"confirm"`
	Forget           bool   `json:"forget"`
	Description      string `json:"description"`
	Deploy           bool   `json:"deploy"`
}

// idempotentDeployment returns p's deployment that a request with r's
// Idempotency-Key created, or nil; with no key, it answers the 400, and
// ok is false.
func (f *fakeAPI) idempotentDeployment(w http.ResponseWriter, r *http.Request, p *fakeProject) (d *fakeDeployment, key string, ok bool) {
	key = r.Header.Get("Idempotency-Key")
	if key == "" {
		writeProblem(w, http.StatusBadRequest, "idempotency_key_required", "the request needs an Idempotency-Key")
		return nil, "", false
	}
	if id, seen := f.idempotent[key]; seen {
		for _, d := range p.deployments {
			if d.id == id {
				return d, key, true
			}
		}
	}
	return nil, key, true
}

// remember records that the request with key created d.
func (f *fakeAPI) remember(key string, d *fakeDeployment) {
	if f.idempotent == nil {
		f.idempotent = map[string]string{}
	}
	f.idempotent[key] = d.id
}

// deployChecks answers what a deploy of content to st, in p, is refused
// with, in the API's order after the revision: the plan, which validates
// the file and needs its variables; a manager's worker, connected; and no
// other deployment of st active. It reports whether it refused it.
func (f *fakeAPI) deployChecks(w http.ResponseWriter, p *fakeProject, st *fakeStack, content string) bool {
	report := f.compose(p, content)
	if writeStackInvalid(w, report) {
		return true
	}
	if missing := report["variables_missing"].([]string); len(missing) > 0 {
		fields := make([]fieldProblem, len(missing))
		for i, name := range missing {
			fields[i] = fieldProblem{Location: "variables[" + strconv.Itoa(i) + "].name", Message: name}
		}
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing", "neither the project nor the platform has the variables …", fields...)
		return true
	}
	return clusterChecks(w, p, st)
}

// clusterChecks answers a 503 cluster_unavailable when p has no manager's
// worker connected, and a 409 deployment_in_progress when st has a
// deployment active, and reports whether it did.
func clusterChecks(w http.ResponseWriter, p *fakeProject, st *fakeStack) bool {
	if p.clusterDown {
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"no worker of a server whose cluster role is manager is connected, with control available")
		return true
	}
	if d := p.activeDeployment(st); d != nil {
		writeProblem(w, http.StatusConflict, "deployment_in_progress", "a deployment of the stack is queued or running: wait for it, or cancel it",
			fieldProblem{Location: "deployment_id", Message: d.id})
		return true
	}
	return false
}

// serveStackDeployments answers, below a stack st of p, GET and POST of
// …/deployments, and POST of …/undeploy, whose permissions the caller
// checked: the list, newest first, filtered by status and action; a
// deploy of the latest revision; and a removal, or a forgetting.
func (f *fakeAPI) serveStackDeployments(w http.ResponseWriter, r *http.Request, p *fakeProject, st *fakeStack, sub string, body []byte,
	mayCancel bool) {
	if sub == "deployments" && r.Method == http.MethodGet {
		q := r.URL.Query()
		items := []map[string]any{}
		for _, d := range slices.Backward(p.deployments) {
			if d.stack == st && (q.Get("status") == "" || d.status == q.Get("status")) && (q.Get("action") == "" || d.action == q.Get("action")) {
				items = append(items, d.json())
			}
		}
		writeOrderedPage(w, r, items, "id", true)
		return
	}
	var in fakeDeployRequest
	if len(body) > 0 && json.Unmarshal(body, &in) != nil {
		writeProblem(w, http.StatusBadRequest, "malformed_body", "the body isn't JSON")
		return
	}
	done, key, ok := f.idempotentDeployment(w, r, p)
	switch {
	case !ok:
		return
	case done != nil:
		writeJSON(w, http.StatusAccepted, done.json())
		return
	}
	var d *fakeDeployment
	if sub == "deployments" {
		if in.ExpectedRevision != 0 && in.ExpectedRevision != st.latest().number {
			writeProblem(w, http.StatusConflict, "stale_revision", "expected_revision isn't the stack's latest revision",
				fieldProblem{Location: "body.expected_revision", Message: "the latest revision is " + strconv.FormatInt(st.latest().number, 10)})
			return
		}
		// A deploy replaces the stack's active deployment, for a caller who
		// may cancel it (DEP-10).
		if old := p.activeDeployment(st); old != nil && mayCancel {
			now := time.Now()
			old.status, old.finished, old.cancelledBy = runCancelled, &now, "u-admin"
		}
		if f.deployChecks(w, p, st, st.latest().content) {
			return
		}
		d = f.newDeploymentLocked(p, st, actionDeploy)
	} else {
		if in.Confirm != st.name {
			writeProblem(w, http.StatusUnprocessableEntity, "confirmation_mismatch", "confirm isn't the stack's name",
				fieldProblem{Location: "body.confirm", Message: "isn't the stack's name"})
			return
		}
		if !in.Forget && clusterChecks(w, p, st) {
			return
		}
		d = f.newDeploymentLocked(p, st, actionRemove)
		if in.Forget {
			now := d.created
			d.status, d.started, d.finished, d.chunks = runSucceeded, &now, &now, []string{fakeForgottenLine}
		}
	}
	f.remember(key, d)
	writeJSON(w, http.StatusAccepted, d.json())
}

// restoreAndDeploy answers POST …/revisions/{number}/restore of rev, of
// st, in p, with deploy: true: the deploy's checks against rev's content,
// then the new revision and its deployment, together.
func (f *fakeAPI) restoreAndDeploy(w http.ResponseWriter, r *http.Request, p *fakeProject, st *fakeStack, rev *fakeRevision, description string) {
	done, key, ok := f.idempotentDeployment(w, r, p)
	switch {
	case !ok:
		return
	case done != nil:
		writeJSON(w, http.StatusCreated, map[string]any{"revision": st.revisions[done.revision-1].json(st, true), "deployment": done.json()})
		return
	case f.deployChecks(w, p, st, rev.content):
		return
	}
	restored := st.addRevision(rev.content, description, "restore", rev.number)
	d := f.newDeploymentLocked(p, st, actionDeploy)
	f.remember(key, d)
	writeJSON(w, http.StatusCreated, map[string]any{"revision": restored.json(st, true), "deployment": d.json()})
}

// serveDeployments answers the operations of the deployments of the
// project with projectID, of the user with email, below
// /projects/{id}/deployments: GET of one, POST of its cancel, and GET of
// its output, as text, or as a stream that replays the chunks, then ends
// with end, for one that has finished.
func (f *fakeAPI) serveDeployments(w http.ResponseWriter, r *http.Request, email, projectID, rest string) {
	id, sub, _ := strings.Cut(rest, "/")
	perm := map[string]string{"GET ": "deployments.read", "POST cancel": "deployments.cancel", "GET output": "deployments.read"}[r.Method+" "+sub]
	if perm == "" || id == "" {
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
	}
	i := slices.IndexFunc(p.deployments, func(d *fakeDeployment) bool { return d.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "deployment_not_found", "the deployment doesn't exist")
		return
	}
	d := p.deployments[i]
	switch sub {
	case "":
		writeJSON(w, http.StatusOK, d.json())
	case "cancel":
		if !d.active() {
			writeProblem(w, http.StatusConflict, "deployment_finished", "the deployment has finished: there's nothing to cancel")
			return
		}
		now := time.Now()
		d.status, d.finished, d.cancelledBy = runCancelled, &now, "u-admin"
		writeJSON(w, http.StatusAccepted, d.json())
	case "output":
		if r.URL.Query().Get("format") == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(strings.Join(d.chunks, "")))
			return
		}
		after, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
		startFakeStream(w)
		for j, chunk := range d.chunks {
			if j+1 > after {
				data, _ := json.Marshal(map[string]any{"seq": j + 1, "text": chunk})
				writeFrame(w, "id: "+strconv.Itoa(j+1)+"\nevent: output\ndata: "+string(data)+"\n\n")
			}
		}
		if !d.active() {
			data, _ := json.Marshal(map[string]any{"status": d.status})
			writeFrame(w, "id: "+strconv.Itoa(len(d.chunks))+"\nevent: end\ndata: "+string(data)+"\n\n")
		}
	}
}
