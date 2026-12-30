package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// fakeContainerSession is a container session of a fakeProject, which the
// fake's shell serves: it echoes what's typed, says each resize, and exits
// with N at the line "exit N"; at "cut", it drops its WebSocket without
// its end, as a master that stops abruptly does.
type fakeContainerSession struct {
	id, email                              string
	serviceID, serviceName, taskID, nodeID string
	command                                []string
	tty                                    bool
	// cols and rows are the open's size, then the last resize's.
	cols, rows int
	status     string
	started    time.Time
	ended      *time.Time
	reason     string
	exitCode   *int
	endedBy    string
	bytesIn    int64
	// terminate ends the session, as DELETE does: its shell sends the end,
	// terminated, and closes.
	terminate chan struct{}
	// pod is a Kubernetes session's pod: its namespace, name and container
	// (K8S-08); nil for a Swarm session's.
	pod map[string]any
	// container is a server's container's ID and name (P45); nil for
	// another session's.
	container map[string]any
}

// json returns s as the API lists it.
func (s *fakeContainerSession) json() map[string]any {
	j := map[string]any{
		"id": s.id, "user_id": fakeUserID(s.email), "service": map[string]any{"id": s.serviceID, "name": s.serviceName},
		"task_id": s.taskID, "node_id": s.nodeID, "program": s.command[0], "tty": s.tty, "status": s.status,
		"worker":     map[string]any{"id": "wrk-1", "server_id": "srv-1", "server_name": "vm-1"},
		"started_at": s.started, "ended_at": nil, "end_reason": nil, "exit_code": s.exitCode, "bytes_in": s.bytesIn,
		"bytes_out": s.bytesIn, "ended_by": nil,
	}
	if s.ended != nil {
		j["ended_at"], j["end_reason"] = *s.ended, s.reason
	}
	if s.endedBy != "" {
		j["ended_by"] = fakeUserID(s.endedBy)
	}
	j["pod"], j["container"] = nil, nil
	if s.container != nil {
		j["service"], j["task_id"], j["node_id"], j["container"] = nil, nil, nil, s.container
	}
	if s.pod != nil {
		j["service"], j["task_id"], j["node_id"], j["pod"] = nil, nil, nil, s.pod
	}
	return j
}

// addContainerSession adds an ended session to p, of the user with email,
// in hello_web's task1, which started at started and ended with reason.
func (f *fakeAPI) addContainerSession(p *fakeProject, email string, started time.Time, reason string, exitCode *int) *fakeContainerSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	ended := started.Add(90 * time.Second)
	s := &fakeContainerSession{
		id: fmt.Sprintf("cs-%04d", f.nextID), email: email, serviceID: "svc1hello0000000000000000", serviceName: "hello_web",
		taskID: "task1", nodeID: "node-vm-1", command: []string{"/bin/sh"}, tty: true, status: "ended", started: started,
		ended: &ended, reason: reason, exitCode: exitCode, bytesIn: 1536,
	}
	p.containerSessions = append(p.containerSessions, s)
	return s
}

// serveSession answers the WebSocket of a session, GET
// /projects/{id}/tasks/{task_id}/session or …/services/{service_id}/session,
// with the API's checks, in its order: the session, the project and
// container_sessions.create, the Origin, which must be the request's host's,
// the subprotocol, the user's 5 active sessions, then the target, in p's
// fakeCluster: a running task, or a service's running task with the lowest
// slot. It's served outside the fake's lock, which it takes as it needs.
func (f *fakeAPI) serveSession(w http.ResponseWriter, r *http.Request, projectID, kind, id string) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(),
		remoteAddr: r.RemoteAddr})
	sess, ok := f.sessionTargetLocked(w, r, projectID, kind, id)
	f.mu.Unlock()
	if !ok {
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{sessionSubprotocol}, InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx := context.WithoutCancel(r.Context())
	octx, cancel := context.WithTimeout(ctx, 10*time.Second)
	typ, data, err := conn.Read(octx)
	cancel()
	var open struct {
		Type    string   `json:"type"`
		Command []string `json:"command"`
		TTY     *bool    `json:"tty"`
		Cols    int      `json:"cols"`
		Rows    int      `json:"rows"`
	}
	if err != nil || typ != websocket.MessageText || json.Unmarshal(data, &open) != nil || open.Type != "open" {
		return
	}
	sess.command, sess.tty, sess.cols, sess.rows = open.Command, open.TTY == nil || *open.TTY, open.Cols, open.Rows
	if len(sess.command) == 0 {
		sess.command = []string{"/bin/sh"}
	}
	f.mu.Lock()
	f.nextID++
	sess.id = fmt.Sprintf("cs-%04d", f.nextID)
	sess.status, sess.started, sess.terminate = "active", time.Now(), make(chan struct{}, 1)
	p := f.visibleProjectLocked(sess.email, projectID)
	p.containerSessions = append(p.containerSessions, sess)
	f.mu.Unlock()
	writeSessionJSON(ctx, conn, map[string]any{"type": "started", "session_id": sess.id})
	f.runShell(ctx, conn, sess)
}

// sessionTargetLocked checks a session's handshake, and answers it with
// the API's problem, or returns the session that it opens, unstarted.
func (f *fakeAPI) sessionTargetLocked(w http.ResponseWriter, r *http.Request, projectID, kind, id string) (*fakeContainerSession, bool) {
	email := ""
	if s, ok := f.sessions[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
		email = s.email
	}
	p := f.visibleProjectLocked(email, projectID)
	active := 0
	for _, proj := range f.projects {
		for _, s := range proj.containerSessions {
			if s.email == email && s.status == "active" {
				active++
			}
		}
	}
	switch {
	case email == "":
		writeUnauthenticated(w)
	case p == nil:
		writeProjectNotFound(w)
	case !slices.Contains(f.projectPermissionsLocked(email, p), "container_sessions.create"):
		writePermissionDenied(w, "container_sessions.create")
	case r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host:
		writeProblem(w, http.StatusForbidden, "origin_not_allowed", "the request's Origin isn't allowed")
	case !strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), sessionSubprotocol):
		writeProblem(w, http.StatusBadRequest, "subprotocol_required", "the WebSocket subprotocol mylab.session.v1 is required")
	case active >= 5:
		writeProblem(w, http.StatusTooManyRequests, "session_limit_reached", "you have 5 active container sessions: end one first")
	case kind == "pods" && p.kube == nil:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no worker of the project with Kubernetes credentials is connected")
	case kind == "pods":
		namespace, pod, _ := strings.Cut(id, "/")
		return p.kube.podSessionTarget(w, email, namespace, pod, r.URL.Query().Get("container"))
	case kind == "containers":
		serverID, containerID, _ := strings.Cut(id, "/")
		if c := p.containerOf(w, serverID, containerID); c != nil {
			if c.state == "running" {
				return &fakeContainerSession{email: email, container: map[string]any{"id": c.id, "name": c.name}}, true
			}
			writeProblem(w, http.StatusConflict, "container_not_running", "the container isn't running")
		}
	case p.cluster == nil:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"no worker of a manager of the project's cluster is connected, with control available")
	default:
		return p.cluster.sessionTarget(w, email, kind, id)
	}
	return nil, false
}

// sessionTarget returns the session of the user with email in the task
// with id, kind "tasks", or in the service's running task with the lowest
// slot, kind "services", or answers why there's none.
func (c *fakeCluster) sessionTarget(w http.ResponseWriter, email, kind, id string) (*fakeContainerSession, bool) {
	for _, svc := range c.services {
		if kind == "services" && svc.id != id {
			continue
		}
		for _, t := range svc.tasks {
			if kind == "tasks" && t["id"] != id {
				continue
			}
			if t["state"] != "running" {
				if kind == "tasks" {
					writeProblem(w, http.StatusConflict, "task_not_running", "the task isn't running")
					return nil, false
				}
				continue
			}
			return &fakeContainerSession{email: email, serviceID: svc.id, serviceName: svc.name, taskID: t["id"].(string),
				nodeID: t["node_id"].(string)}, true
		}
		if kind == "services" {
			writeProblem(w, http.StatusConflict, "no_running_task", "the service has no running task")
			return nil, false
		}
	}
	if kind == "services" {
		writeProblem(w, http.StatusNotFound, "service_not_found", "the cluster has no service with the ID")
	} else {
		writeProblem(w, http.StatusNotFound, "task_not_found", "the cluster has no task with the ID")
	}
	return nil, false
}

// runShell serves the session's shell until it ends: what's typed comes
// back, a resize says its size, "exit N" exits with N, and "cut" drops the
// connection. A DELETE terminates it; a client that closes ends it with
// client_closed.
func (f *fakeAPI) runShell(ctx context.Context, conn *websocket.Conn, sess *fakeContainerSession) {
	type message struct {
		typ  websocket.MessageType
		data []byte
	}
	in := make(chan message)
	go func() {
		defer close(in)
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			in <- message{typ, data}
		}
	}()
	end := func(reason string, code *int) {
		f.mu.Lock()
		if sess.status == "active" {
			now := time.Now()
			sess.status, sess.ended, sess.reason, sess.exitCode = "ended", &now, reason, code
		}
		f.mu.Unlock()
		if reason != "client_closed" {
			writeSessionJSON(ctx, conn, map[string]any{"type": "end", "reason": reason, "exit_code": code, "error": nil})
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}
	}
	var line strings.Builder
	for {
		select {
		case <-sess.terminate:
			end("terminated", nil)
			return
		case m, ok := <-in:
			if !ok {
				end("client_closed", nil)
				return
			}
			if m.typ == websocket.MessageText {
				var msg struct {
					Type       string `json:"type"`
					Cols, Rows int
				}
				_ = json.Unmarshal(m.data, &msg)
				switch msg.Type {
				case "resize":
					f.mu.Lock()
					sess.cols, sess.rows = msg.Cols, msg.Rows
					f.mu.Unlock()
					_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{1}, fmt.Sprintf("resized to %dx%d\r\n", msg.Cols, msg.Rows)...))
				case "eof":
					end("exited", new(0))
					return
				}
				continue
			}
			if len(m.data) == 0 || m.data[0] != 0 {
				continue
			}
			f.mu.Lock()
			sess.bytesIn += int64(len(m.data) - 1)
			f.mu.Unlock()
			_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{1}, m.data[1:]...))
			for _, b := range m.data[1:] {
				if b != '\r' {
					line.WriteByte(b)
					continue
				}
				cmd := line.String()
				line.Reset()
				if n, ok := strings.CutPrefix(cmd, "exit "); ok {
					code, _ := strconv.Atoi(n)
					end("exited", &code)
					return
				}
				if cmd == "cut" {
					_ = conn.CloseNow()
					end("client_closed", nil)
					return
				}
			}
		}
	}
}

func writeSessionJSON(ctx context.Context, conn *websocket.Conn, v any) {
	b, _ := json.Marshal(v)
	_ = conn.Write(ctx, websocket.MessageText, b)
}

// serveContainerSessions answers the container sessions of the project with
// projectID, of the user with email: GET, rest "", the list, newest
// first, everyone's with container_sessions.manage, else their own, by
// ?status= and ?user_id=, which takes container_sessions.manage; and
// DELETE, rest the session's ID, which ends it, with terminated, the
// user's own, or anyone's with container_sessions.manage. Another's is a
// 404.
func (f *fakeAPI) serveContainerSessions(w http.ResponseWriter, r *http.Request, email, projectID, rest string) {
	p := f.visibleProjectLocked(email, projectID)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	perms := f.projectPermissionsLocked(email, p)
	if !slices.Contains(perms, "container_sessions.create") {
		writePermissionDenied(w, "container_sessions.create")
		return
	}
	manage := slices.Contains(perms, "container_sessions.manage")
	switch {
	case r.Method == http.MethodGet && rest == "":
		q := r.URL.Query()
		if q.Get("user_id") != "" && !manage {
			writePermissionDenied(w, "container_sessions.manage")
			return
		}
		var items []map[string]any
		for _, s := range slices.Backward(p.containerSessions) {
			if (manage || s.email == email) && (q.Get("status") == "" || s.status == q.Get("status")) &&
				(q.Get("user_id") == "" || fakeUserID(s.email) == q.Get("user_id")) {
				items = append(items, s.json())
			}
		}
		writeOrderedPage(w, r, items, "id", true)
	case r.Method == http.MethodDelete:
		i := slices.IndexFunc(p.containerSessions, func(s *fakeContainerSession) bool {
			return s.id == rest && (manage || s.email == email)
		})
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "container_session_not_found", "the project has no container session with the ID")
			return
		}
		if s := p.containerSessions[i]; s.status == "active" {
			now := time.Now()
			s.status, s.ended, s.reason, s.endedBy = "ended", &now, "terminated", email
			s.terminate <- struct{}{}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}
