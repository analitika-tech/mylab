package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// fakeCI is a bare-metal project's CI jobs in fakeAPI (P46), as the API
// shows them: its connections, its runs, and the runs' jobs, by the run's
// ID.
type fakeCI struct {
	connections []map[string]any
	runs        []map[string]any
	jobs        map[string][]map[string]any
	secrets     int
}

// fakeCISecret is the nth secret that the fake makes.
func fakeCISecret(n int) string { return fmt.Sprintf("ci-secret-%04d", n) }

// addCIConnection adds a connection of the forge to p, and returns it.
func (f *fakeAPI) addCIConnection(p *fakeProject, forge, name string, set map[string]any) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addCIConnectionLocked(p, forge, name, "https://"+forge+".example.com", set)
}

func (f *fakeAPI) addCIConnectionLocked(p *fakeProject, forge, name, forgeURL string, set map[string]any) map[string]any {
	f.nextID++
	id := fmt.Sprintf("cic-%04d", f.nextID)
	c := map[string]any{
		"id": id, "name": name, "forge": forge, "forge_url": forgeURL, "webhook_url": fakePublicURL + "/api/v1/ci-jobs/hooks/" + id,
		"status": "waiting", "last_delivery_at": nil, "last_event": nil, "last_job_at": nil, "last_problem": nil, "last_problem_at": nil,
		"secret_changed_at": fakeCreated, "created_at": fakeCreated, "updated_at": fakeCreated,
	}
	maps.Copy(c, set)
	p.ci.connections = append(p.ci.connections, c)
	return c
}

// addCIRun adds a run of the connection to p, with its jobs, and returns its
// ID. set changes its fields, and each job's are over a waiting one's.
func (f *fakeAPI) addCIRun(p *fakeProject, c map[string]any, set map[string]any, jobs ...map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("cir-%04d", f.nextID)
	r := map[string]any{
		"id": id, "connection": map[string]any{"id": c["id"], "name": c["name"]}, "forge": c["forge"], "repository": "acme/shop",
		"workflow": "CI", "branch": "main", "event": "push", "url": nil, "attempt": 1, "status": ciWaiting, "result": nil,
		"jobs_total": len(jobs), "jobs_done": 0, "started_at": nil, "ended_at": nil, "duration_seconds": nil, "times_approximate": false,
		"created_at": fakeCreated, "updated_at": fakeCreated,
	}
	maps.Copy(r, set)
	p.ci.runs = append(p.ci.runs, r)
	if p.ci.jobs == nil {
		p.ci.jobs = map[string][]map[string]any{}
	}
	for i, j := range jobs {
		job := map[string]any{
			"id": fmt.Sprintf("%s-job-%02d", id, i), "name": "test", "attempt": 1, "superseded": false, "labels": []string{"self-hosted"},
			"runner": nil, "url": nil, "status": ciWaiting, "result": nil, "queued_at": nil, "started_at": nil, "ended_at": nil,
			"duration_seconds": nil, "times_approximate": false, "steps": []any{},
		}
		maps.Copy(job, j)
		p.ci.jobs[id] = append(p.ci.jobs[id], job)
	}
	return id
}

// serveCI answers the operations below /projects/{id}/ci-jobs/, as the user
// with email: rest is the path below it.
func (f *fakeAPI) serveCI(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	p := f.visibleProjectLocked(email, projectID)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	need := "project.read"
	if r.Method != http.MethodGet {
		need = "git_bindings.manage"
	}
	if !slices.Contains(f.projectPermissionsLocked(email, p), need) {
		writePermissionDenied(w, need)
		return
	}
	if p.clusterType != typeBareMetal {
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_mismatch", "the project isn't a bare-metal project")
		return
	}
	var in map[string]string
	_ = json.Unmarshal(body, &in)
	parts := strings.Split(rest, "/")
	switch {
	case parts[0] == "runs" && len(parts) == 1:
		f.serveCIRuns(w, r, p)
	case parts[0] == "runs":
		i := slices.IndexFunc(p.ci.runs, func(run map[string]any) bool { return run["id"] == parts[1] })
		switch {
		case i < 0:
			writeProblem(w, http.StatusNotFound, "ci_run_not_found", "the CI run doesn't exist")
		case len(parts) == 3:
			writePage(w, r, p.ci.jobs[parts[1]])
		default:
			writeJSON(w, http.StatusOK, p.ci.runs[i])
		}
	case len(parts) == 1 && r.Method == http.MethodGet:
		writePage(w, r, p.ci.connections)
	case len(parts) == 1:
		if ciNameTaken(p, in["name"], "") || in["name"] == "" && ciNameTaken(p, forgeLabel(in["forge"]), "") {
			writeCINameTaken(w)
			return
		}
		if !strings.HasPrefix(in["forge_url"], "http") {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.forge_url", Message: "must be an http:// or https:// URL"})
			return
		}
		name := in["name"]
		if name == "" {
			name = forgeLabel(in["forge"])
		}
		f.writeCISecret(w, http.StatusCreated, p, f.addCIConnectionLocked(p, in["forge"], name, in["forge_url"], nil))
	default:
		f.serveCIConnection(w, r, p, parts, in)
	}
}

func ciNameTaken(p *fakeProject, name, but string) bool {
	return slices.ContainsFunc(p.ci.connections, func(c map[string]any) bool { return c["name"] == name && c["id"] != but })
}

func writeCINameTaken(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "ci_connection_name_taken", "another connection of the project has the name",
		fieldProblem{Location: "body.name", Message: "is taken"})
}

func (f *fakeAPI) writeCISecret(w http.ResponseWriter, status int, p *fakeProject, c map[string]any) {
	p.ci.secrets++
	out := maps.Clone(c)
	out["webhook_secret"] = fakeCISecret(p.ci.secrets)
	writeJSON(w, status, out)
}

func (f *fakeAPI) serveCIConnection(w http.ResponseWriter, r *http.Request, p *fakeProject, parts []string, in map[string]string) {
	i := slices.IndexFunc(p.ci.connections, func(c map[string]any) bool { return c["id"] == parts[1] })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "ci_connection_not_found", "the CI connection doesn't exist")
		return
	}
	c := p.ci.connections[i]
	switch r.Method {
	case http.MethodPost:
		f.writeCISecret(w, http.StatusOK, p, c)
	case http.MethodPatch:
		if ciNameTaken(p, in["name"], parts[1]) {
			writeCINameTaken(w)
			return
		}
		c["name"], c["forge_url"] = in["name"], in["forge_url"]
		writeJSON(w, http.StatusOK, c)
	case http.MethodDelete:
		p.ci.connections = slices.Delete(p.ci.connections, i, i+1)
		p.ci.runs = slices.DeleteFunc(p.ci.runs, func(run map[string]any) bool { return run["connection"].(map[string]any)["id"] == parts[1] })
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, c)
	}
}

// serveCIRuns answers the list of p's runs, the newest first, filtered.
func (f *fakeAPI) serveCIRuns(w http.ResponseWriter, r *http.Request, p *fakeProject) {
	q := r.URL.Query()
	items := []map[string]any{}
	for _, run := range slices.Backward(p.ci.runs) {
		result, _ := run["result"].(string)
		since, _ := time.Parse(time.RFC3339, q.Get("since"))
		if q.Has("status") && run["status"] != q.Get("status") || q.Has("result") && result != q.Get("result") ||
			q.Has("forge") && run["forge"] != q.Get("forge") || !strings.Contains(run["repository"].(string), q.Get("repository")) ||
			run["created_at"].(time.Time).Before(since) {
			continue
		}
		items = append(items, run)
	}
	writeOrderedPage(w, r, items, "id", true)
}
