// Package swarmtest is a fake Docker engine for the worker's tests: an HTTP
// server of the engine's /_ping, /version and /info, whose Swarm state a
// test changes, and which it can take down, and of the Swarm's configs and
// secrets, which it lists, inspects, creates and removes.
package swarmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// APIVersion is the fake engine's API version, Docker 29's.
const APIVersion = "1.52"

// Swarm is the fake engine's Swarm state.
type Swarm struct {
	State            string
	NodeID           string
	ClusterID        string
	ControlAvailable bool
}

// Object is a config, a secret, a service or a network of the fake
// engine.
type Object struct {
	// Kind is config, secret, service or network.
	Kind   string
	ID     string
	Name   string
	Labels map[string]string
	Data   []byte
}

// Engine is a fake Docker engine.
type Engine struct {
	srv *httptest.Server
	// host is the engine's address, as DOCKER_HOST names it.
	host string

	mu      sync.Mutex
	swarm   Swarm
	down    bool
	objects []*Object
	inUse   map[string]bool
	created []string
	nextID  int
	// failures are how many more removals of the object with the name
	// fail, as one that's still in use does.
	failures map[string]int
	// recorded, when set, answers the monitoring commands' queries
	// (Replay); fail fails the requests to a path; calls are the paths
	// that the engine got.
	recorded *recorded
	fail     map[string]failure
	calls    []string
	// requests are the requests' methods and paths, such as GET /nodes.
	requests []string
	// logs are the services' logs, by ID; logQueries the queries of the
	// log requests; openLogs how many are in progress.
	logs       map[string]logs
	logQueries []url.Values
	openLogs   int
	// taskLogs are the tasks' logs, by ID, and taskLogQueries the tasks
	// whose logs were asked for (LOG-03).
	taskLogs       map[string]logs
	taskLogQueries []string
	// ex are the containers and the execs of sessions (SES-01).
	ex execs
	// rf are the registry's digests and the services' updates of
	// refreshes (DEP-07).
	rf refreshes
	// services are the services whose updates roll as a test says
	// (DEP-08), and tasks the tasks that a test sets (DEP-10).
	services []*service
	tasks    []Task
	// volumes are the engine's volumes (#204).
	volumes []Volume
}

// Volume is a volume of the fake engine.
type Volume struct {
	Name, Driver    string
	Labels, Options map[string]string
}

// SetVolumes replaces the engine's volumes, which it lists with Docker's
// label filter.
func (e *Engine) SetVolumes(v []Volume) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.volumes = slices.Clone(v)
}

// serveVolumes serves the volumes' list.
func (e *Engine) serveVolumes(w http.ResponseWriter, r *http.Request) {
	var filters map[string]map[string]bool
	if f := r.URL.Query().Get("filters"); f != "" {
		if err := json.Unmarshal([]byte(f), &filters); err != nil {
			apiError(w, http.StatusBadRequest, "bad filters")
			return
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	list := []map[string]any{}
	for _, v := range e.volumes {
		labels := map[string]any{}
		for k, l := range v.Labels {
			labels[k] = l
		}
		if matchesLabels(labels, filters["label"]) {
			list = append(list, map[string]any{"Name": v.Name, "Driver": v.Driver, "Labels": v.Labels,
				"Options": v.Options, "Scope": "local", "Mountpoint": "/var/lib/docker/volumes/" + v.Name + "/_data"})
		}
	}
	writeJSON(w, map[string]any{"Volumes": list, "Warnings": []string{}})
}

type logs struct {
	body []byte
	hold bool
}

// logsPath is the path of a service's logs, and taskLogsPath of a task's.
var (
	logsPath     = regexp.MustCompile(`^/services/([^/]+)/logs$`)
	taskLogsPath = regexp.MustCompile(`^/tasks/([^/]+)/logs$`)
)

// SetTaskLogs makes the engine serve the task's logs, as SetLogs does a
// service's (LOG-03): a task without them has an empty log, which ends at
// once, as a node's agent that answers ends it.
func (e *Engine) SetTaskLogs(taskID string, body []byte, hold bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.taskLogs == nil {
		e.taskLogs = map[string]logs{}
	}
	e.taskLogs[taskID] = logs{body: body, hold: hold}
}

// TaskLogQueries returns the tasks whose logs the engine served, in order.
func (e *Engine) TaskLogQueries() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.taskLogQueries...)
}

// serveTaskLogs serves a task's logs.
func (e *Engine) serveTaskLogs(w http.ResponseWriter, r *http.Request, id string) {
	e.mu.Lock()
	l := e.taskLogs[id]
	e.taskLogQueries = append(e.taskLogQueries, id)
	e.mu.Unlock()
	writeLogs(w, r, l.body, l.hold, true)
}

// writeLogs writes a log stream's body, and, with hold, holds the
// connection open until the request ends.
func writeLogs(w http.ResponseWriter, r *http.Request, body []byte, hold, multiplexed bool) {
	ct := "application/vnd.docker.raw-stream"
	if multiplexed {
		ct = "application/vnd.docker.multiplexed-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if hold {
		<-r.Context().Done()
	}
}

// SetLogs makes the engine serve the service's logs: the body, and, with
// hold, a connection held open until the request ends, as a follow is.
func (e *Engine) SetLogs(serviceID string, body []byte, hold bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.logs == nil {
		e.logs = map[string]logs{}
	}
	e.logs[serviceID] = logs{body: body, hold: hold}
}

// LogQueries returns the queries of the log requests, in order.
func (e *Engine) LogQueries() []url.Values {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]url.Values(nil), e.logQueries...)
}

// OpenLogs returns how many log requests are in progress.
func (e *Engine) OpenLogs() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.openLogs
}

// serveLogs serves a service's logs.
func (e *Engine) serveLogs(w http.ResponseWriter, r *http.Request, id string) {
	e.mu.Lock()
	l, ok := e.logs[id]
	e.logQueries = append(e.logQueries, r.URL.Query())
	e.openLogs++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.openLogs--
		e.mu.Unlock()
	}()
	if !ok {
		apiError(w, http.StatusNotFound, "service "+id+" not found")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(l.body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if l.hold {
		<-r.Context().Done()
	}
}

// Start starts a fake engine, of a host named vm-1, outside any swarm,
// which the test's end stops.
func Start(t testing.TB) *Engine {
	e := newEngine()
	e.srv = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	e.host = "tcp://" + strings.TrimPrefix(e.srv.URL, "http://")
	return e
}

// socketSendBuffer is the send buffer of each connection to StartUnix's
// engine.
const socketSendBuffer = 64 << 10

// StartUnix starts a fake engine as Start does, on a Unix socket, as
// Docker's own is. Each connection's send buffer is socketSendBuffer, so
// the kernel holds at most about that much of what the engine writes and
// the worker doesn't read, however the host tunes its sockets: over TCP,
// that's megabytes, and grows with the host's buffers (TestLogsBackpressure
// failed on a Forgejo runner for it).
func StartUnix(t testing.TB) *Engine {
	// Not t.TempDir: a socket's path has at most 104 bytes on macOS, and a
	// test's name can be long.
	dir, err := os.MkdirTemp("", "swarmtest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "docker.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine()
	e.srv = httptest.NewUnstartedServer(http.HandlerFunc(e.serve))
	_ = e.srv.Listener.Close()
	e.srv.Listener = l
	e.srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if uc, ok := c.(*net.UnixConn); ok && s == http.StateNew {
			_ = uc.SetWriteBuffer(socketSendBuffer)
		}
	}
	e.srv.Start()
	t.Cleanup(e.srv.Close)
	e.host = "unix://" + path
	return e
}

func newEngine() *Engine {
	return &Engine{swarm: Swarm{State: "inactive"}, inUse: map[string]bool{}, failures: map[string]int{},
		fail: map[string]failure{}, ex: execs{containers: map[string]Container{}, execs: map[string]*Exec{}}}
}

// Host returns the engine's address, as DOCKER_HOST names it.
func (e *Engine) Host() string {
	return e.host
}

// SetSwarm sets the engine's Swarm state.
func (e *Engine) SetSwarm(s Swarm) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.swarm = s
}

// SetDown makes the engine answer every request with a 500, as one that
// doesn't work, or work again.
func (e *Engine) SetDown(down bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.down = down
}

// AddObject adds a config or a secret, as one that exists already.
func (e *Engine) AddObject(o Object) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.nextID++
	o.ID = fmt.Sprintf("%025d", e.nextID)
	e.objects = append(e.objects, &o)
}

// Objects returns the configs or the secrets, by kind, sorted by name.
func (e *Engine) Objects(kind string) []Object {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Object
	for _, o := range e.objects {
		if o.Kind == kind {
			out = append(out, *o)
		}
	}
	slices.SortFunc(out, func(a, b Object) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Created returns the names of the objects that the engine created, in
// order.
func (e *Engine) Created() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.created)
}

// SetInUse makes removing the object with the name fail, as one that a
// service uses.
func (e *Engine) SetInUse(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inUse[name] = true
}

// FailRemovals makes the next n removals of the object with the name fail,
// as removing a network fails while it still has endpoints.
func (e *Engine) FailRemovals(name string, n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failures[name] = n
}

// objectPath is the path of the configs, the secrets, the services and the
// networks: the kind, and what follows.
var objectPath = regexp.MustCompile(`^(?:/v[0-9.]+)?/(configs|secrets|services|networks)(?:/(.+))?$`)

// serveObjects serves the configs and the secrets.
func (e *Engine) serveObjects(w http.ResponseWriter, r *http.Request, kind, rest string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	find := func(idOrName string) *Object {
		for _, o := range e.objects {
			if o.Kind == kind && (o.ID == idOrName || o.Name == idOrName) {
				return o
			}
		}
		return nil
	}
	switch {
	case r.Method == http.MethodGet && rest == "":
		var filters map[string]map[string]bool
		if f := r.URL.Query().Get("filters"); f != "" {
			if err := json.Unmarshal([]byte(f), &filters); err != nil {
				apiError(w, http.StatusBadRequest, "bad filters")
				return
			}
		}
		out := []any{}
		for _, o := range e.objects {
			if o.Kind == kind && matches(o, filters) {
				out = append(out, objectJSON(o))
			}
		}
		writeJSON(w, out)
	case r.Method == http.MethodGet:
		o := find(rest)
		if o == nil {
			apiError(w, http.StatusNotFound, kind+" "+rest+" not found")
			return
		}
		writeJSON(w, objectJSON(o))
	case r.Method == http.MethodPost && rest == "create":
		var spec struct {
			Name   string
			Labels map[string]string
			Data   []byte
		}
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			apiError(w, http.StatusBadRequest, "bad spec")
			return
		}
		if find(spec.Name) != nil {
			apiError(w, http.StatusConflict, kind+" "+spec.Name+" already exists")
			return
		}
		e.nextID++
		o := &Object{Kind: kind, ID: fmt.Sprintf("%025d", e.nextID), Name: spec.Name, Labels: spec.Labels, Data: spec.Data}
		e.objects = append(e.objects, o)
		e.created = append(e.created, o.Name)
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]string{"ID": o.ID})
	case r.Method == http.MethodDelete:
		o := find(rest)
		switch {
		case o == nil:
			apiError(w, http.StatusNotFound, kind+" "+rest+" not found")
		case e.inUse[o.Name]:
			apiError(w, http.StatusBadRequest, kind+" '"+o.Name+"' is in use by the following service: hello_web")
		case e.failures[o.Name] > 0:
			e.failures[o.Name]--
			apiError(w, http.StatusForbidden, "error while removing network: network "+o.Name+" id "+o.ID+
				" has active endpoints")
		default:
			e.objects = slices.DeleteFunc(e.objects, func(x *Object) bool { return x == o })
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		apiError(w, http.StatusNotFound, "page not found")
	}
}

// matches reports whether the object matches the filters: each of their
// labels, key=value or key, and any of their names, as a prefix.
func matches(o *Object, filters map[string]map[string]bool) bool {
	for label := range filters["label"] {
		k, v, hasValue := strings.Cut(label, "=")
		got, ok := o.Labels[k]
		if !ok || hasValue && got != v {
			return false
		}
	}
	if names := filters["name"]; len(names) > 0 {
		for n := range names {
			if strings.HasPrefix(o.Name, n) {
				return true
			}
		}
		return false
	}
	return true
}

// objectJSON is an object as the engine's API shows it: a secret without
// its data.
func objectJSON(o *Object) map[string]any {
	if o.Kind == "network" {
		return map[string]any{"Id": o.ID, "Name": o.Name, "Labels": o.Labels, "Scope": "swarm", "Driver": "overlay"}
	}
	spec := map[string]any{"Name": o.Name, "Labels": o.Labels}
	if o.Kind == "config" {
		spec["Data"] = o.Data
	}
	return map[string]any{"ID": o.ID, "Version": map[string]any{"Index": 1}, "Spec": spec}
}

func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

// versionPrefix is the API's version in a request's path.
var versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func (e *Engine) serve(w http.ResponseWriter, r *http.Request) {
	path := versionPrefix.ReplaceAllString(r.URL.Path, "")
	e.mu.Lock()
	s, down := e.swarm, e.down
	e.calls = append(e.calls, path)
	e.requests = append(e.requests, r.Method+" "+path)
	f, failing := e.fail[path]
	e.mu.Unlock()
	if down {
		http.Error(w, "the engine is down", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Api-Version", APIVersion)
	w.Header().Set("Ostype", "linux")
	if failing {
		apiError(w, f.status, f.message)
		return
	}
	if m := logsPath.FindStringSubmatch(path); m != nil {
		e.serveLogs(w, r, m[1])
		return
	}
	if m := taskLogsPath.FindStringSubmatch(path); m != nil {
		e.serveTaskLogs(w, r, m[1])
		return
	}
	if path == "/volumes" && r.Method == http.MethodGet {
		e.serveVolumes(w, r)
		return
	}
	if e.serveExecs(w, r, path) {
		return
	}
	if e.serveServices(w, r, path) {
		return
	}
	if e.serveTasks(w, r, path) {
		return
	}
	if e.serveRefresh(w, r, path) {
		return
	}
	if e.serveRecorded(w, r, path) {
		return
	}
	if m := objectPath.FindStringSubmatch(r.URL.Path); m != nil {
		e.serveObjects(w, r, strings.TrimSuffix(m[1], "s"), m[2])
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/_ping"):
		_, _ = w.Write([]byte("OK"))
	case strings.HasSuffix(r.URL.Path, "/version"):
		writeJSON(w, map[string]any{
			"Version": "29.0.0", "ApiVersion": APIVersion, "MinAPIVersion": "1.24", "Os": "linux", "Arch": "arm64",
		})
	case strings.HasSuffix(r.URL.Path, "/info"):
		swarm := map[string]any{
			"NodeID": s.NodeID, "LocalNodeState": s.State, "ControlAvailable": s.ControlAvailable,
		}
		if s.ClusterID != "" {
			swarm["Cluster"] = map[string]any{"ID": s.ClusterID}
		}
		writeJSON(w, map[string]any{
			"ID": "671d8e56-31e9-4896-a728-0d0a04672a55", "Name": "vm-1", "OSType": "linux",
			"Architecture": "aarch64", "ServerVersion": "29.0.0", "Swarm": swarm,
		})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Requests returns the methods and the paths of the requests that the
// engine got, without the API's version, in order, such as GET /nodes.
func (e *Engine) Requests() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.requests...)
}
