package swarmtest

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Container is a container of the engine, which a session's checks
// inspect: its label com.docker.swarm.task.id is TaskID, unless that's "".
// Its logs are Logs, multiplexed unless TTY, held open after them with
// HoldLogs, as a follow is, or as an engine that doesn't answer (LOG-03).
type Container struct {
	ID       string
	TaskID   string
	Running  bool
	TTY      bool
	Logs     []byte
	HoldLogs bool
}

// ExecCreate is an exec's create request, as Docker's API has it.
type ExecCreate struct {
	User         string
	Privileged   bool
	Tty          bool
	ConsoleSize  *[2]uint
	AttachStdin  bool
	AttachStdout bool
	AttachStderr bool
	Env          []string
	WorkingDir   string
	Cmd          []string
}

// Exec is an exec that the engine created.
type Exec struct {
	ID, ContainerID string
	Create          ExecCreate
	// Resizes are the sizes, height and width, that the TTY's resizes set.
	Resizes  [][2]int
	Started  bool
	Running  bool
	ExitCode int
}

// ExecSession is an exec's hijacked connection, as the test's run sees it:
// Read reads the exec's stdin, and Write writes its stdout.
type ExecSession struct {
	conn net.Conn
	r    *bufio.Reader
	tty  bool

	mu   sync.Mutex
	exit int
}

// Read reads what the client wrote, the exec's stdin: io.EOF once the
// client half-closed the connection.
func (s *ExecSession) Read(p []byte) (int, error) {
	return s.r.Read(p)
}

// Write writes stdout: as it is with a TTY, else in a frame.
func (s *ExecSession) Write(p []byte) (int, error) {
	if s.tty {
		return s.conn.Write(p)
	}
	if err := s.WriteStream(1, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// WriteStream writes a frame of the stream, 1 for stdout or 2 for stderr,
// as an exec without a TTY does.
func (s *ExecSession) WriteStream(stream byte, p []byte) error {
	header := make([]byte, 8, 8+len(p))
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(p))) //nolint:gosec // G115: a test's small writes.
	_, err := s.conn.Write(append(header, p...))
	return err
}

// Exit sets the exit code that the exec has once run returns.
func (s *ExecSession) Exit(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exit = code
}

// execs are the engine's containers and execs.
type execs struct {
	containers map[string]Container
	execs      map[string]*Exec
	order      []string
	run        func(*ExecSession)
	open       int
	next       int
}

// AddContainer adds a container to the engine.
func (e *Engine) AddContainer(c Container) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ex.containers[c.ID] = c
}

// SetExec makes the engine run each exec's session with run, until run
// returns, which closes the connection; the exec then has exited, with the
// code that Exit set.
func (e *Engine) SetExec(run func(*ExecSession)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ex.run = run
}

// Execs returns the execs that the engine created, in order.
func (e *Engine) Execs() []Exec {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Exec, 0, len(e.ex.order))
	for _, id := range e.ex.order {
		x := *e.ex.execs[id]
		x.Resizes = append([][2]int(nil), x.Resizes...)
		out = append(out, x)
	}
	return out
}

// OpenExecs returns how many execs' connections are open.
func (e *Engine) OpenExecs() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ex.open
}

var (
	containerPath = regexp.MustCompile(`^/containers/([^/]+)/(json|exec|logs)$`)
	execPath      = regexp.MustCompile(`^/exec/([^/]+)/(start|resize|json)$`)
	taskPath      = regexp.MustCompile(`^/tasks/([^/]+)$`)
)

// serveExecs serves the containers', the execs' and the tasks' paths, and
// reports whether it did.
func (e *Engine) serveExecs(w http.ResponseWriter, r *http.Request, path string) bool {
	if m := containerPath.FindStringSubmatch(path); m != nil {
		e.serveContainer(w, r, m[1], m[2])
		return true
	}
	if m := execPath.FindStringSubmatch(path); m != nil {
		e.serveExec(w, r, m[1], m[2])
		return true
	}
	if m := taskPath.FindStringSubmatch(path); m != nil && r.Method == http.MethodGet {
		e.serveTask(w, m[1])
		return true
	}
	return false
}

// findContainer returns the container that Docker's inspect of ref finds:
// the one whose ID it is, else whose ID it's the prefix of, when only one
// is.
func (e *Engine) findContainer(ref string) (Container, bool) {
	if c, ok := e.ex.containers[ref]; ok {
		return c, true
	}
	var found []Container
	for id, c := range e.ex.containers {
		if strings.HasPrefix(id, ref) {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		return Container{}, false
	}
	return found[0], true
}

func (e *Engine) serveContainer(w http.ResponseWriter, r *http.Request, ref, what string) {
	e.mu.Lock()
	c, ok := e.findContainer(ref)
	e.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	switch {
	case what == "json" && r.Method == http.MethodGet:
		labels := map[string]string{}
		if c.TaskID != "" {
			labels["com.docker.swarm.task.id"] = c.TaskID
		}
		status := "exited"
		if c.Running {
			status = "running"
		}
		writeJSON(w, map[string]any{"Id": c.ID, "Config": map[string]any{"Labels": labels, "Tty": c.TTY},
			"State": map[string]any{"Running": c.Running, "Status": status}})
	case what == "logs" && r.Method == http.MethodGet:
		e.mu.Lock()
		e.logQueries = append(e.logQueries, r.URL.Query())
		e.mu.Unlock()
		writeLogs(w, r, c.Logs, c.HoldLogs, !c.TTY)
	case what == "exec" && r.Method == http.MethodPost:
		var req ExecCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			apiError(w, http.StatusBadRequest, "bad exec: "+err.Error())
			return
		}
		if !c.Running {
			apiError(w, http.StatusConflict, "container "+c.ID+" is not running")
			return
		}
		e.mu.Lock()
		e.ex.next++
		id := fmt.Sprintf("%064x", e.ex.next)
		e.ex.execs[id] = &Exec{ID: id, ContainerID: c.ID, Create: req}
		e.ex.order = append(e.ex.order, id)
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
	default:
		http.NotFound(w, r)
	}
}

func (e *Engine) serveExec(w http.ResponseWriter, r *http.Request, id, what string) {
	e.mu.Lock()
	x, ok := e.ex.execs[id]
	var snapshot Exec
	if ok {
		snapshot = *x
	}
	e.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "No such exec instance: "+id)
		return
	}
	switch what {
	case "json":
		writeJSON(w, map[string]any{"ID": snapshot.ID, "ContainerID": snapshot.ContainerID, "Running": snapshot.Running,
			"ExitCode": snapshot.ExitCode, "Pid": 42})
	case "resize":
		h, _ := strconv.Atoi(r.URL.Query().Get("h"))
		wd, _ := strconv.Atoi(r.URL.Query().Get("w"))
		e.mu.Lock()
		x.Resizes = append(x.Resizes, [2]int{h, wd})
		e.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case "start":
		e.startExec(w, r, x)
	}
}

// startExec hijacks the connection, as Docker's exec start does, and runs
// the session on it.
func (e *Engine) startExec(w http.ResponseWriter, r *http.Request, x *Exec) {
	_, _ = io.Copy(io.Discard, r.Body)
	hj, ok := w.(http.Hijacker)
	if !ok || r.Header.Get("Upgrade") != "tcp" {
		apiError(w, http.StatusBadRequest, "the exec's start isn't an upgrade")
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	e.mu.Lock()
	tty := x.Create.Tty
	run := e.ex.run
	x.Started, x.Running = true, true
	e.ex.open++
	e.mu.Unlock()
	media := "application/vnd.docker.multiplexed-stream"
	if tty {
		media = "application/vnd.docker.raw-stream"
	}
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 UPGRADED\r\nContent-Type: %s\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n", media)
	_ = rw.Flush()
	s := &ExecSession{conn: conn, r: rw.Reader, tty: tty}
	if run != nil {
		run(s)
	}
	_ = conn.Close()
	s.mu.Lock()
	code := s.exit
	s.mu.Unlock()
	e.mu.Lock()
	x.Running, x.ExitCode = false, code
	e.ex.open--
	e.mu.Unlock()
}

// serveTask serves a task's inspect from the recorded tasks: as Docker
// does, the task whose ID ref is, else whose ID it's the prefix of, when
// only one is.
func (e *Engine) serveTask(w http.ResponseWriter, ref string) {
	e.mu.Lock()
	var tasks []map[string]any
	if e.recorded != nil {
		tasks = e.recorded.collections["tasks"]
	}
	var found []map[string]any
	for _, t := range tasks {
		if str(t, "ID") == ref {
			found = []map[string]any{t}
			break
		}
		if strings.HasPrefix(str(t, "ID"), ref) {
			found = append(found, t)
		}
	}
	e.mu.Unlock()
	if len(found) != 1 {
		apiError(w, http.StatusNotFound, "task "+ref+" not found")
		return
	}
	writeJSON(w, found[0])
}
