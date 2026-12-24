package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/containersessions"
	"github.com/analitika-tech/myLab/internal/master/containersessions/containersessionsapi"
	"github.com/analitika-tech/myLab/internal/master/monitoring"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
)

// The tasks of the sessions' lab, of rec_web, on vm-1's node: one runs,
// and one has stopped.
const (
	sessNode       = "uunprmqb9l06eipl0fwtdbpkh"
	sessTask       = "sesstask00000000000000001"
	sessStopped    = "sesstask00000000000000002"
	sessContainer  = "5e55105c0b1a1e000000000000000000000000000000000000000000000000c1"
	sessContainer2 = "5e55105c0b1a1e000000000000000000000000000000000000000000000000c2"
)

// logBuffer is the master's log, which several goroutines write.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// sessionLab is a lab whose master serves the container sessions, with the
// timing of cfg, and whose worker's engine has rec_web's tasks on vm-1's
// node, which a manager's node list maps to the lab's server.
type sessionLab struct {
	*lab
	svc *containersessions.Service
	log logBuffer
}

func newSessionLab(t *testing.T, cfg containersessions.Config) *sessionLab {
	t.Helper()
	sl := &sessionLab{}
	sl.lab = newLabWith(t, func(l *lab, a *api.API) {
		log := slog.New(slog.NewTextHandler(&sl.log, nil))
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
		srv := servers.New(w.DB, w.RBAC, l.keys, w.Audit)
		orcs := orchestrator.New(orchestrator.NewSwarm(l.gw, srv, log))
		mon := monitoring.New(monitoring.Deps{
			RBAC: w.RBAC, Projects: prj, Orchestrators: orcs, Servers: srv, Workers: l.ws, Connections: l.gw,
			StackNames: st, MaskSets: vars, Log: log,
		})
		sl.svc = containersessions.New(containersessions.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: prj, Orchestrators: orcs, NodeWorkers: mon,
			Streams: streams.New(l.sessions, w.RBAC, nil, log), Audit: w.Audit,
			Publisher: containersessionsapi.NewPublisher(l.broker), Log: log,
		}, cfg)
		containersessionsapi.RegisterSessions(a, sl.svc)
	})
	l := sl.lab
	if err := l.engine.Replay("../../internal/worker/swarm/swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	wk, err := l.w.DB.Read().GetWorker(t.Context(), queries.GetWorkerParams{ProjectID: l.project, ID: l.workerID})
	if err != nil {
		t.Fatal(err)
	}
	l.engine.SetRecorded("nodes", []map[string]any{{
		"ID": sessNode, "Description": map[string]any{"Hostname": "vm-1"},
		"Spec":   map[string]any{"Role": "manager", "Availability": "active", "Labels": map[string]any{"mylab.project_id": l.project, "mylab.server_id": *wk.ServerID}},
		"Status": map[string]any{"State": "ready"}, "ManagerStatus": map[string]any{"Leader": true, "Reachability": "reachable"},
	}})
	task := func(id, state, container string) map[string]any {
		return map[string]any{"ID": id, "ServiceID": recWeb, "Slot": 1, "NodeID": sessNode, "DesiredState": state,
			"Status": map[string]any{"State": state, "ContainerStatus": map[string]any{"ContainerID": container}}}
	}
	l.engine.SetRecorded("tasks", []map[string]any{task(sessTask, "running", sessContainer),
		task(sessStopped, "shutdown", sessContainer2)})
	l.engine.AddContainer(swarmtest.Container{ID: sessContainer, TaskID: sessTask, Running: true})
	l.engine.AddContainer(swarmtest.Container{ID: sessContainer2, TaskID: sessStopped})
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return sl
}

// dial opens a session's WebSocket at the project's path, as the token.
func (l *lab) dial(ctx context.Context, path, tok string) (*websocket.Conn, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	conn, resp, err := websocket.Dial(ctx, "ws://"+l.addr+"/api/v1/projects/"+l.project+path,
		&websocket.DialOptions{HTTPHeader: h, Subprotocols: []string{containersessions.Subprotocol}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// sessionClient is a session's client.
type sessionClient struct {
	t    *testing.T
	conn *websocket.Conn
	id   string
}

// open dials a session and opens it with the open message, and waits for
// its started message.
func (l *lab) open(t *testing.T, path, tok string, open map[string]any) *sessionClient {
	t.Helper()
	conn, err := l.dial(t.Context(), path, tok)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	c := &sessionClient{t: t, conn: conn}
	open["type"] = "open"
	c.text(open)
	typ, data, err := conn.Read(timeout(t))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if typ != websocket.MessageText || json.Unmarshal(data, &m) != nil || m["type"] != "started" {
		t.Fatalf("the first message is %s", data)
	}
	c.id = m["session_id"].(string)
	return c
}

func timeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (c *sessionClient) text(m map[string]any) {
	c.t.Helper()
	b, _ := json.Marshal(m)
	if err := c.conn.Write(c.t.Context(), websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
}

func (c *sessionClient) stdin(s string) {
	c.t.Helper()
	if err := c.conn.Write(c.t.Context(), websocket.MessageBinary, append([]byte{0}, s...)); err != nil {
		c.t.Fatal(err)
	}
}

// rest reads the session to its end: the output, as channel and data, and
// the end message.
func (c *sessionClient) rest() ([]string, map[string]any) {
	c.t.Helper()
	var out []string
	for {
		typ, data, err := c.conn.Read(timeout(c.t))
		if err != nil {
			c.t.Fatalf("the session ended without its end: %v (after %q)", err, out)
		}
		if typ == websocket.MessageBinary {
			out = append(out, string(rune('0'+data[0]))+" "+string(data[1:]))
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		if m["type"] == "end" {
			_, _, err := c.conn.Read(timeout(c.t))
			if websocket.CloseStatus(err) == -1 && !errors.Is(err, io.EOF) {
				c.t.Errorf("after the end, the connection = %v", err)
			}
			return out, m
		}
	}
}

// waitEnded waits until the session's record has ended, and returns it.
func (sl *sessionLab) waitEnded(t *testing.T, id string) queries.GetContainerSessionRow {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := sl.w.DB.Read().GetContainerSession(t.Context(), queries.GetContainerSessionParams{ProjectID: sl.project, ID: id})
		if err == nil && r.Status == containersessions.StatusEnded {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("the session %s didn't end: %+v, %v", id, r, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// echo is an exec that echoes its input, and exits with 3 at "exit 3",
// once it printed a marker.
func echo(s *swarmtest.ExecSession) {
	buf := make([]byte, 4096)
	for {
		n, err := s.Read(buf)
		if n > 0 {
			_, _ = s.Write(buf[:n])
			if bytes.Contains(buf[:n], []byte("exit 3")) {
				_, _ = s.Write([]byte("OUTPUT-MARKER-91c4\r\n"))
				s.Exit(3)
				return
			}
		}
		if err != nil {
			return
		}
	}
}

var defaultConfig = containersessions.Config{IdleTimeout: time.Minute, MaxDuration: time.Hour, Retention: time.Hour}

// A TTY session echoes its input, and exit 3 ends it with exited and 3;
// it's recorded and audited with its fields, but neither what was typed
// nor what was printed is in the database, the log or the audit details.
func TestSessionEndToEnd(t *testing.T) {
	sl := newSessionLab(t, defaultConfig)
	sl.engine.SetExec(echo)
	c := sl.open(t, "/tasks/"+sessTask+"/session", sl.session, map[string]any{"command": []string{"sh", "-l"}})
	c.text(map[string]any{"type": "resize", "cols": 100, "rows": 30})
	c.stdin("echo INPUT-MARKER-5b7e\r")
	typ, data, err := c.conn.Read(timeout(t))
	if err != nil || typ != websocket.MessageBinary || string(data) != "\x01echo INPUT-MARKER-5b7e\r" {
		t.Fatalf("the echo is %q, %v", data, err)
	}
	c.stdin("exit 3\r")
	out, end := c.rest()
	if end["reason"] != "exited" || end["exit_code"] != float64(3) || end["error"] != nil ||
		!strings.Contains(strings.Join(out, ""), "OUTPUT-MARKER-91c4") {
		t.Errorf("the session ended with %v, after %q", end, out)
	}
	r := sl.waitEnded(t, c.id)
	if *r.EndReason != "exited" || *r.ExitCode != 3 || r.Program != "sh" || r.Tty != 1 || deref(r.TaskID) != sessTask ||
		deref(r.ContainerID) != sessContainer || deref(r.NodeID) != sessNode || deref(r.ServiceName) != "rec_web" || *r.WorkerID != sl.workerID ||
		r.BytesIn != int64(len("echo INPUT-MARKER-5b7e\r")+len("exit 3\r")) || r.BytesOut == 0 || r.UserID != sl.owner.ID {
		t.Errorf("the session is %+v", r)
	}
	x := sl.engine.Execs()[0]
	if strings.Join(x.Create.Cmd, " ") != "sh -l" || !x.Create.Tty || x.Create.Privileged || len(x.Resizes) != 1 ||
		x.Resizes[0] != [2]int{30, 100} {
		t.Errorf("the exec is %+v", x)
	}
	events := auditOf(t, sl.lab, c.id)
	if len(events) != 2 {
		t.Fatalf("the audit events are %+v", events)
	}
	opened, closed := events[0], events[1]
	if opened.Action != "container_session.opened" || !strings.Contains(opened.Details, `"program":"sh"`) ||
		!strings.Contains(opened.Details, `"task_id":"`+sessTask+`"`) || !strings.Contains(opened.Details, `"node_id":"`+sessNode+`"`) ||
		!strings.Contains(opened.Details, `"service_name":"rec_web"`) || !strings.Contains(opened.Details, `"tty":true`) {
		t.Errorf("the opening's event is %+v", opened)
	}
	if closed.Action != "container_session.closed" || !strings.Contains(closed.Details, `"end_reason":"exited"`) ||
		!strings.Contains(closed.Details, `"exit_code":3`) || !strings.Contains(closed.Details, `"duration_ms":`) ||
		!strings.Contains(closed.Details, `"bytes_in":`) || !strings.Contains(closed.Details, `"bytes_out":`) {
		t.Errorf("the end's event is %+v", closed)
	}
	dump := dumpDB(t, sl.lab)
	for _, marker := range []string{"INPUT-MARKER-5b7e", "OUTPUT-MARKER-91c4"} {
		if strings.Contains(dump, marker) || strings.Contains(sl.log.String(), marker) {
			t.Errorf("%s is in the database or the log", marker)
		}
	}
}

// Without a TTY, stdout and stderr arrive on channels 1 and 2, and eof ends
// a cat that reads its stdin.
func TestSessionNoTTYEndToEnd(t *testing.T) {
	sl := newSessionLab(t, defaultConfig)
	sl.engine.SetExec(func(s *swarmtest.ExecSession) {
		_, _ = s.Write([]byte("out"))
		_ = s.WriteStream(2, []byte("err"))
		in, _ := io.ReadAll(s)
		_, _ = s.Write(in)
	})
	c := sl.open(t, "/services/"+recWeb+"/session", sl.session, map[string]any{"command": []string{"cat"}, "tty": false})
	c.stdin("abc")
	c.text(map[string]any{"type": "eof"})
	out, end := c.rest()
	if strings.Join(out, "|") != "1 out|2 err|1 abc" || end["reason"] != "exited" || end["exit_code"] != float64(0) {
		t.Errorf("the session ended with %v, after %q", end, out)
	}
	if r := sl.waitEnded(t, c.id); deref(r.TaskID) != sessTask || r.Tty != 0 {
		t.Errorf("the service's session is %+v", r)
	}
}

// The handshake's checks come before the upgrade, as problems: the
// subprotocol, the Origin, the target, and the user's 6th session.
func TestSessionHandshake(t *testing.T) {
	sl := newSessionLab(t, defaultConfig)
	sl.engine.SetExec(func(s *swarmtest.ExecSession) { _, _ = io.Copy(io.Discard, s) })
	get := func(path string, headers map[string]string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+sl.addr+"/api/v1/projects/"+sl.project+path, nil)
		req.Header.Set("Authorization", "Bearer "+sl.session)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var p struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&p)
		return resp.StatusCode, p.Code
	}
	ws := map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
		"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Protocol": containersessions.Subprotocol}
	with := func(k, v string) map[string]string {
		h := map[string]string{}
		for kk, vv := range ws {
			h[kk] = vv
		}
		if v == "" {
			delete(h, k)
		} else {
			h[k] = v
		}
		return h
	}
	before := len(sl.engine.Calls())
	for _, tt := range []struct {
		name, path string
		headers    map[string]string
		status     int
		code       string
	}{
		{"no subprotocol", "/tasks/" + sessTask + "/session", with("Sec-WebSocket-Protocol", ""), 400, "subprotocol_required"},
		{"another origin", "/tasks/" + sessTask + "/session", with("Origin", "https://evil.example"), 403, "origin_not_allowed"},
		{"a malformed task ID", "/tasks/sesstask/session", ws, 404, "task_not_found"},
		{"a malformed service ID", "/services/rec_web/session", ws, 404, "service_not_found"},
	} {
		if status, code := get(tt.path, tt.headers); status != tt.status || code != tt.code {
			t.Errorf("%s = %d %s, want %d %s", tt.name, status, code, tt.status, tt.code)
		}
	}
	if calls := sl.engine.Calls()[before:]; len(calls) != 0 {
		t.Errorf("the checks reached the engine: %v", calls)
	}
	if status, code := get("/tasks/"+sessStopped+"/session", ws); status != 409 || code != "task_not_running" {
		t.Errorf("a stopped task = %d %s", status, code)
	}
	if status, code := get("/tasks/"+strings.Repeat("0", 25)+"/session", ws); status != 404 || code != "task_not_found" {
		t.Errorf("an unknown task = %d %s", status, code)
	}
	for range containersessions.MaxPerUser {
		sl.open(t, "/tasks/"+sessTask+"/session", sl.session, map[string]any{})
	}
	if status, code := get("/tasks/"+sessTask+"/session", ws); status != 429 || code != "session_limit_reached" {
		t.Errorf("a 6th session = %d %s", status, code)
	}
}

// The idle timeout ends a session without input, even with output; the
// maximum duration ends one with input.
func TestSessionTimeouts(t *testing.T) {
	sl := newSessionLab(t, containersessions.Config{IdleTimeout: 400 * time.Millisecond, MaxDuration: 1500 * time.Millisecond,
		Retention: time.Hour})
	sl.engine.SetExec(func(s *swarmtest.ExecSession) {
		go func() { _, _ = io.Copy(io.Discard, s) }()
		for {
			if _, err := s.Write([]byte("tick\r\n")); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	c := sl.open(t, "/tasks/"+sessTask+"/session", sl.session, map[string]any{"command": []string{"top"}})
	if _, end := c.rest(); end["reason"] != "idle_timeout" {
		t.Errorf("an unattended top ended with %v", end)
	}
	c = sl.open(t, "/tasks/"+sessTask+"/session", sl.session, map[string]any{})
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				_ = c.conn.Write(context.Background(), websocket.MessageBinary, []byte{0, 'x'})
			}
		}
	}()
	_, end := c.rest()
	close(stop)
	if end["reason"] != "max_duration" {
		t.Errorf("a busy session ended with %v", end)
	}
	if r := sl.waitEnded(t, c.id); *r.EndReason != "max_duration" {
		t.Errorf("the session is %+v", r)
	}
}

// memberWith returns a member of the lab's project whose role holds the
// permissions, and a token of theirs.
func memberWith(t *testing.T, l *lab, perms ...rbac.Permission) (users.User, string, string) {
	t.Helper()
	admin := l.w.User(t, rbac.AdminRole)
	role, err := l.w.RBAC.CreateRole(testworld.As(t.Context(), admin), rbac.RoleSpec{
		Name: "r" + strings.ToLower(l.w.User(t).ID[24:]), Scope: rbac.ScopeProject, Permissions: perms,
	})
	if err != nil {
		t.Fatal(err)
	}
	u := l.w.User(t)
	var tok string
	err = l.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if err := l.w.RBAC.GrantProjectRole(ctx, q, l.project, u.ID, role.ID, admin.ID); err != nil {
			return err
		}
		v, _, err := l.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return u, tok, role.ID
}

// deleteSession ends the session as the token.
func (l *lab) deleteSession(t *testing.T, id, tok string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodDelete,
		"http://"+l.addr+"/api/v1/projects/"+l.project+"/container-sessions/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// DELETE ends a session with terminated: its user's own, or anyone's with
// container_sessions.manage, which sets ended_by; another user's is a 404.
// The list shows a user their own sessions. Stopping the worker ends a
// session with worker_disconnected, and a restart ends those left active
// with master_restarted.
func TestSessionEnding(t *testing.T) {
	sl := newSessionLab(t, defaultConfig)
	sl.engine.SetExec(func(s *swarmtest.ExecSession) { _, _ = io.Copy(io.Discard, s) })
	u1, tok1, _ := memberWith(t, sl.lab, rbac.ProjectRead, rbac.ContainerSessionsCreate)
	_, tok2, _ := memberWith(t, sl.lab, rbac.ProjectRead, rbac.ContainerSessionsCreate)
	c := sl.open(t, "/tasks/"+sessTask+"/session", tok1, map[string]any{})
	if code := sl.deleteSession(t, c.id, tok2); code != http.StatusNotFound {
		t.Errorf("another user's DELETE = %d", code)
	}
	if code := sl.deleteSession(t, c.id, sl.session); code != http.StatusNoContent {
		t.Errorf("the owner's DELETE = %d", code)
	}
	if _, end := c.rest(); end["reason"] != "terminated" {
		t.Errorf("the session ended with %v", end)
	}
	if r := sl.waitEnded(t, c.id); r.EndedBy == nil || *r.EndedBy != sl.owner.ID {
		t.Errorf("the session is %+v", r)
	}
	if code := sl.deleteSession(t, c.id, sl.session); code != http.StatusNoContent {
		t.Errorf("a DELETE of an ended session = %d", code)
	}
	c = sl.open(t, "/tasks/"+sessTask+"/session", tok1, map[string]any{})
	if code := sl.deleteSession(t, c.id, tok1); code != http.StatusNoContent {
		t.Errorf("its user's DELETE = %d", code)
	}
	if r := sl.waitEnded(t, c.id); *r.EndReason != "terminated" || *r.EndedBy != u1.ID {
		t.Errorf("the session is %+v", r)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+sl.addr+"/api/v1/projects/"+sl.project+"/container-sessions", nil)
	req.Header.Set("Authorization", "Bearer "+tok2)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&page)
	_ = resp.Body.Close()
	if len(page.Items) != 0 {
		t.Errorf("another user lists %d sessions", len(page.Items))
	}

	c = sl.open(t, "/tasks/"+sessTask+"/session", sl.session, map[string]any{})
	sl.stopWorker()
	if _, end := c.rest(); end["reason"] != "worker_disconnected" {
		t.Errorf("without the worker, the session ended with %v", end)
	}
	sl.waitEnded(t, c.id)

	// A session that a restart left active.
	err = sl.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return q.InsertContainerSession(ctx, queries.InsertContainerSessionParams{
			ID: "left-active", ProjectID: sl.project, UserID: sl.owner.ID, ServiceID: new(recWeb),
			ServiceName: new("rec_web"), TaskID: new(sessTask), NodeID: new(sessNode), ContainerID: new(sessContainer),
			Program: "sh", Tty: 1, StartedAt: 1,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sl.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := sl.waitEnded(t, "left-active"); *r.EndReason != "master_restarted" {
		t.Errorf("the session left active is %+v", r)
	}
}

// Revoking container_sessions.create ends an open session with
// permission_revoked, within the guard's minute.
func TestSessionRevoked(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the stream guard's minute")
	}
	// Longer than the guard's minute: the session idles meanwhile.
	sl := newSessionLab(t, containersessions.Config{IdleTimeout: 5 * time.Minute, MaxDuration: time.Hour,
		Retention: time.Hour})
	sl.engine.SetExec(func(s *swarmtest.ExecSession) { _, _ = io.Copy(io.Discard, s) })
	u, tok, roleID := memberWith(t, sl.lab, rbac.ProjectRead, rbac.ContainerSessionsCreate)
	c := sl.open(t, "/tasks/"+sessTask+"/session", tok, map[string]any{})
	err := sl.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return sl.w.RBAC.RevokeProjectRole(ctx, q, sl.project, u.ID, roleID)
	})
	if err != nil {
		t.Fatal(err)
	}
	sl.w.RBAC.Invalidate()
	ctx, cancel := context.WithTimeout(t.Context(), streams.CheckEvery+5*time.Second)
	defer cancel()
	for {
		typ, data, err := c.conn.Read(ctx)
		if err != nil {
			t.Fatalf("no end within %v: %v", streams.CheckEvery, err)
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"type":"end"`) {
			if !strings.Contains(string(data), `"reason":"permission_revoked"`) {
				t.Errorf("the end is %s", data)
			}
			return
		}
	}
}

// auditOf returns the audit events of the session, in order.
func auditOf(t *testing.T, l *lab, id string) []auditEvent {
	t.Helper()
	rows, err := l.w.DB.Read().ListAuditEvents(t.Context(), queries.ListAuditEventsParams{BeforeID: "~", TargetID: id,
		RowLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var out []auditEvent
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, auditEvent{Action: rows[i].Action, Details: rows[i].Details})
	}
	return out
}

type auditEvent struct {
	Action, Details string
}

// dumpDB returns every text of every table of a backup of the database.
func dumpDB(t *testing.T, l *lab) string {
	t.Helper()
	path := t.TempDir() + "/dump.db"
	if err := l.w.DB.Backup(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the test's backup.
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// deref returns a nullable column's value, or "".
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
