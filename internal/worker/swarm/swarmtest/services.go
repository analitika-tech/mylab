package swarmtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"
)

// Service is a stack's service of the fake engine (DEP-08), whose updates
// roll as its Rollout says. Once a test adds one, the engine lists,
// inspects and updates these services only.
type Service struct {
	// ID is the service's, which AddService sets.
	ID string
	// Name is the service's name, such as hello_web, and Stack its stack's,
	// which its com.docker.stack.namespace label names.
	Name, Stack string
	// Global is mode: global; else the service is replicated, with a
	// replica on each of the rollout's nodes.
	Global bool
	// Configs and Secrets are the names of the configs and the secrets that
	// its spec uses.
	Configs, Secrets []string
	// Rollout is how its updates roll.
	Rollout Rollout
}

// Rollout is how a service's update rolls, as Swarm rolls one with
// update_config: {parallelism: 1, delay: Every}: one node after another.
type Rollout struct {
	// Nodes is how many nodes the service runs on, whose tasks the update
	// replaces one at a time.
	Nodes int
	// Every is how long each node takes: the first node's new task runs at
	// once, the next one's Every later, and the update completes Every
	// after the last one's. 0 completes it at once.
	Every time.Duration
	// PauseAt, when it's a node's number, from 1, pauses the update when it
	// reaches that node, whose new task fails, as failure_action: pause
	// does.
	PauseAt int
	// RollbackAt, when it's a node's number, rolls the update back when it
	// reaches that node, as failure_action: rollback does: the rollback
	// starts then, and completes Every later.
	RollbackAt int
}

// service is a Service with its state: its spec and previous spec, as the
// engine's API shows them, its version, and its update since its spec's
// last update, if any.
type service struct {
	Service
	spec, previous map[string]any
	version        int
	started        *time.Time
}

// AddService adds a service of a stack, with its first spec and no update,
// and returns its ID.
func (e *Engine) AddService(s Service) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.nextID++
	s.ID = fmt.Sprintf("svc%022d", e.nextID)
	mode := map[string]any{"Replicated": map[string]any{"Replicas": s.Rollout.Nodes}}
	if s.Global {
		mode = map[string]any{"Global": map[string]any{}}
	}
	spec := clone(map[string]any{
		"Name": s.Name,
		"Labels": map[string]any{
			"com.docker.stack.namespace": s.Stack, "com.docker.stack.image": "registry:5000/whoami:v1.12.0",
		},
		"TaskTemplate": map[string]any{
			"ContainerSpec": map[string]any{
				"Image":   "registry:5000/whoami:v1.12.0@sha256:" + strings.Repeat("a", 64),
				"Configs": References("Config", s.Configs), "Secrets": References("Secret", s.Secrets),
			},
			"ForceUpdate": 0,
		},
		"Mode":         mode,
		"UpdateConfig": map[string]any{"Parallelism": 1, "Delay": int64(s.Rollout.Every), "FailureAction": "pause"},
	})
	e.services = append(e.services, &service{Service: s, spec: spec, version: 1})
	return s.ID
}

// References returns the references to configs or secrets (kind Config or
// Secret) by their names, as a container spec has them.
func References(kind string, names []string) []any {
	out := []any{}
	for _, n := range names {
		out = append(out, map[string]any{
			kind + "Name": n, kind + "ID": n,
			"File": map[string]any{"Name": "/" + n, "UID": "0", "GID": "0", "Mode": 292},
		})
	}
	return out
}

// StartUpdate starts an update of the service, as one that someone else
// began, which rolls as its Rollout says.
func (e *Engine) StartUpdate(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.services {
		if s.ID == id {
			s.started = new(time.Now())
		}
	}
}

// Rolled returns how many of the service's nodes run its spec's task now:
// all of them when no update has started since its spec's last update.
func (e *Engine) Rolled(id string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.services {
		if s.ID == id {
			_, n := s.status(time.Now())
			return n
		}
	}
	return 0
}

// status returns the service's update status at now, nil without an
// update, and how many of its nodes run its spec's task.
func (s *service) status(now time.Time) (map[string]any, int) {
	r := s.Rollout
	if s.started == nil {
		return nil, r.Nodes
	}
	step := r.Nodes + 1
	if r.Every > 0 {
		step = int(now.Sub(*s.started) / r.Every)
	}
	status := func(state, message string, ended bool) map[string]any {
		st := map[string]any{"State": state, "Message": message, "StartedAt": s.started.UTC().Format(time.RFC3339Nano)}
		if ended {
			st["CompletedAt"] = now.UTC().Format(time.RFC3339Nano)
		}
		return st
	}
	// The update reaches the node n at the step n-1.
	failed := fmt.Sprintf("update %%s due to failure or early termination of task %s.%d", s.ID, max(r.PauseAt, r.RollbackAt))
	switch {
	case r.PauseAt > 0 && step >= r.PauseAt-1:
		return status("paused", fmt.Sprintf(failed, "paused"), false), r.PauseAt - 1
	case r.RollbackAt > 0 && step >= r.RollbackAt:
		return status("rollback_completed", "rollback completed", true), 0
	case r.RollbackAt > 0 && step >= r.RollbackAt-1:
		return status("rollback_started", fmt.Sprintf(failed, "rolled back"), false), r.RollbackAt - 1
	case step >= r.Nodes:
		return status("completed", "update completed", true), r.Nodes
	default:
		return status("updating", "update in progress", false), step + 1
	}
}

// json is the service as the engine's API shows it.
func (s *service) json(now time.Time) map[string]any {
	out := map[string]any{"ID": s.ID, "Version": map[string]any{"Index": s.version}, "Spec": clone(s.spec)}
	if s.previous != nil {
		out["PreviousSpec"] = clone(s.previous)
	}
	if st, _ := s.status(now); st != nil {
		out["UpdateStatus"] = st
	}
	return out
}

// serveServices serves the services that AddService added, and reports
// whether it did: their list, with Docker's label, id and name filters,
// their inspects, by ID or name, and their updates. As Swarm does, an
// update makes the spec the previous one, and starts an update that rolls
// only when the task template changed: otherwise the service has none.
func (e *Engine) serveServices(w http.ResponseWriter, r *http.Request, path string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.services) == 0 || !strings.HasPrefix(path, "/services") {
		return false
	}
	now := time.Now()
	find := func(ref string) *service {
		for _, s := range e.services {
			if s.ID == ref || s.Name == ref {
				return s
			}
		}
		return nil
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(path, "/services"), "/")
	switch {
	case r.Method == http.MethodGet && rest == "":
		var filters map[string]map[string]bool
		if f := r.URL.Query().Get("filters"); f != "" {
			if err := json.Unmarshal([]byte(f), &filters); err != nil {
				apiError(w, http.StatusBadRequest, "bad filters")
				return true
			}
		}
		out := []any{}
		for _, s := range e.services {
			labels, _ := s.spec["Labels"].(map[string]any)
			if matchesLabels(labels, filters["label"]) && (len(filters["id"]) == 0 || anyPrefix(filters["id"], s.ID)) &&
				(len(filters["name"]) == 0 || filters["name"][s.Name]) {
				out = append(out, s.json(now))
			}
		}
		writeJSON(w, out)
	case r.Method == http.MethodGet:
		s := find(rest)
		if s == nil {
			apiError(w, http.StatusNotFound, "service "+rest+" not found")
			return true
		}
		writeJSON(w, s.json(now))
	case r.Method == http.MethodPost && strings.HasSuffix(rest, "/update"):
		s := find(strings.TrimSuffix(rest, "/update"))
		if s == nil {
			apiError(w, http.StatusNotFound, "service "+rest+" not found")
			return true
		}
		body, _ := io.ReadAll(r.Body)
		var spec map[string]any
		if err := json.Unmarshal(body, &spec); err != nil {
			apiError(w, http.StatusBadRequest, "bad spec")
			return true
		}
		dirty := !reflect.DeepEqual(spec["TaskTemplate"], s.spec["TaskTemplate"])
		s.previous, s.spec = s.spec, spec
		s.version++
		s.started = nil
		if dirty {
			s.started = &now
		}
		tt, _ := spec["TaskTemplate"].(map[string]any)
		cs, _ := tt["ContainerSpec"].(map[string]any)
		e.rf.updates = append(e.rf.updates, Update{ServiceID: s.ID, Version: r.URL.Query().Get("version"),
			Image: str(cs, "Image"), AuthUsername: authUsername(r)})
		writeJSON(w, map[string]any{"Warnings": nil})
	default:
		apiError(w, http.StatusNotFound, "page not found")
	}
	return true
}

// matchesLabels reports whether the labels match each of the filters,
// key=value or key.
func matchesLabels(labels map[string]any, filters map[string]bool) bool {
	for label := range filters {
		k, v, hasValue := strings.Cut(label, "=")
		got, ok := labels[k]
		if !ok || hasValue && fmt.Sprint(got) != v {
			return false
		}
	}
	return true
}
