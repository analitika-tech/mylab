package web

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

// fakeContainer is a container of a bare-metal project's server (P45).
type fakeContainer struct {
	id, name, image    string
	server             *fakeServer
	project, service   string
	state, health      string
	exitCode, restarts *int
	ports              []map[string]any
	started, finished  *time.Time
	// logs are its logs, as a service's.
	logs fakeService
	// restarted counts its restarts, and restartFail is the code of the
	// next one's failure, or "".
	restarted   int
	restartFail string
}

func (c *fakeContainer) json() map[string]any {
	j := map[string]any{"id": c.id, "name": c.name, "image": c.image, "server": map[string]any{"id": c.server.id, "name": c.server.name},
		"compose": nil, "state": c.state, "health": nil, "exit_code": c.exitCode, "ports": append([]map[string]any{}, c.ports...),
		"restart_count": c.restarts, "created_at": fakeCreated, "started_at": c.started, "finished_at": c.finished}
	if c.project != "" {
		j["compose"] = map[string]any{"project": c.project, "service": c.service}
	}
	if c.health != "" {
		j["health"] = c.health
	}
	return j
}

// containerErrorDetails are the messages of a server's errors, and their
// statuses, as the API has them.
var containerErrorDetails = map[string]string{
	"docker_access_off":   "the server doesn't let myLab manage its containers: run worker-install on it",
	"docker_missing":      "the server has no Docker: install Docker on it",
	"docker_unavailable":  "the server's Docker doesn't answer: check that it runs",
	"docker_error":        "cannot restart: the port is taken",
	"worker_disconnected": "the server's worker isn't connected to the master",
}

// containerOf returns p's server's container, or answers why it can't.
func (p *fakeProject) containerOf(w http.ResponseWriter, serverID, containerID string) *fakeContainer {
	if code := p.containerErrors[serverID]; code != "" {
		writeProblem(w, http.StatusServiceUnavailable, code, containerErrorDetails[code])
		return nil
	}
	for _, c := range p.containers {
		if c.server.id == serverID && c.id == containerID {
			return c
		}
	}
	writeProblem(w, http.StatusNotFound, "container_not_found", "the server has no container with the ID")
	return nil
}

// serveContainers answers GET /projects/{id}/containers, a page of one
// and the rest after it for a guarded project, and GET, POST restart and the logs of a server's container.
func (f *fakeAPI) serveContainers(w http.ResponseWriter, r *http.Request, email, projectID string, rest []string) {
	p := f.visibleProjectLocked(email, projectID)
	need := "monitoring.read"
	switch {
	case len(rest) > 3 && rest[3] == "restart":
		need = "deployments.create"
	case len(rest) > 3 && rest[3] == "logs":
		need = "logs.read"
	}
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
		return
	case p.clusterType != typeBareMetal:
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_mismatch", "the project isn't bare metal")
		return
	}
	if len(rest) == 0 {
		f.listContainers(w, r, p)
		return
	}
	c := p.containerOf(w, rest[0], rest[2])
	if c == nil {
		return
	}
	switch strings.Join(rest[3:], "/") {
	case "":
		writeJSON(w, http.StatusOK, c.json())
	case "restart":
		switch {
		case c.restartFail != "":
			writeProblem(w, http.StatusConflict, c.restartFail, containerErrorDetails[c.restartFail])
		case c.state != "running":
			writeProblem(w, http.StatusConflict, "container_not_running", "the container isn't running")
		default:
			c.restarted++
			writeJSON(w, http.StatusOK, c.json())
		}
	case "logs", "logs/download":
		c.logs.name = c.id[:12]
		c.logs.serveLogs(w, r, len(rest) == 5)
	}
}

func (f *fakeAPI) listContainers(w http.ResponseWriter, r *http.Request, p *fakeProject) {
	q := r.URL.Query()
	servers, items, projects := []map[string]any{}, []map[string]any{}, []string{}
	for _, srv := range p.servers {
		if id := q.Get("server_id"); id != "" && id != srv.id {
			continue
		}
		s := map[string]any{"id": srv.id, "name": srv.name, "containers": 0, "truncated": false, "error": nil}
		servers = append(servers, s)
		if code := p.containerErrors[srv.id]; code != "" {
			s["error"] = map[string]any{"code": code, "message": containerErrorDetails[code]}
			continue
		}
		for _, c := range p.containers {
			if c.server != srv {
				continue
			}
			if c.project != "" && !slices.Contains(projects, c.project) {
				projects = append(projects, c.project)
			}
			want := q.Get("compose_project")
			if (want == "" || want == c.project || want == noComposeProject && c.project == "") &&
				(q.Get("state") == "" || q.Get("state") == c.state) {
				items = append(items, c.json())
			}
		}
	}
	var next any
	if p.guarded && q.Get("cursor") == "" && len(items) > 1 {
		items, next = items[:1], "page-2"
	} else if q.Get("cursor") != "" {
		items = items[1:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next, "servers": servers,
		"compose_projects": projects, "observed_at": fakeCreated.Add(3 * time.Hour)})
}
