package swarmtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// recorded is what the engine replays: JSON recorded from the dev lab's
// engine (MON-01), by collection.
type recorded struct {
	info        map[string]any
	collections map[string][]map[string]any
	// services are the inspects of the services, by ID.
	services map[string]map[string]any
}

// The collections that Replay reads, each from <name>.json.
var collections = []string{"nodes", "services", "networks", "configs", "secrets"}

// Replay makes the engine answer the monitoring commands' queries with the
// JSON recorded from the dev lab's engine in dir (testdata/lab): info.json,
// nodes.json, services.json, with their tasks' counts, service-<id>.json,
// tasks-<id>.json, networks.json, configs.json and secrets.json. /info is
// the recorded one's, with the Swarm state that SetSwarm sets, which Replay
// sets to the recorded one.
func (e *Engine) Replay(dir string) error {
	r := &recorded{collections: map[string][]map[string]any{}, services: map[string]map[string]any{}}
	if err := readJSON(filepath.Join(dir, "info.json"), &r.info); err != nil {
		return err
	}
	for _, c := range collections {
		var items []map[string]any
		if err := readJSON(filepath.Join(dir, c+".json"), &items); err != nil {
			return err
		}
		r.collections[c] = items
	}
	var tasks []map[string]any
	files, err := filepath.Glob(filepath.Join(dir, "tasks-*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		var items []map[string]any
		if err := readJSON(f, &items); err != nil {
			return err
		}
		tasks = append(tasks, items...)
	}
	r.collections["tasks"] = tasks
	files, err = filepath.Glob(filepath.Join(dir, "service-*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		var svc map[string]any
		if err := readJSON(f, &svc); err != nil {
			return err
		}
		r.services[str(svc, "ID")] = svc
	}
	swarm, _ := r.info["Swarm"].(map[string]any)
	cluster, _ := swarm["Cluster"].(map[string]any)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.recorded = r
	e.swarm = Swarm{State: str(swarm, "LocalNodeState"), NodeID: str(swarm, "NodeID"), ClusterID: str(cluster, "ID"),
		ControlAvailable: swarm["ControlAvailable"] == true}
	return nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the tests' recorded files.
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// SetRecorded replaces the recorded collection, such as services, with the
// items, each a JSON object as the engine's API shows it.
func (e *Engine) SetRecorded(name string, items []map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.recorded.collections[name] = items
}

// FailPath makes the requests to the path, without the API's version,
// such as /nodes, fail with the status, and Docker's message.
func (e *Engine) FailPath(path string, status int, message string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fail[path] = failure{status: status, message: message}
}

type failure struct {
	status  int
	message string
}

// Calls returns the paths of the requests that the engine got, without the
// API's version, in order.
func (e *Engine) Calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

// serveRecorded serves a query from the recorded JSON, and reports whether
// it did.
func (e *Engine) serveRecorded(w http.ResponseWriter, r *http.Request, path string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.recorded
	if rec == nil || r.Method != http.MethodGet {
		return false
	}
	var filters map[string]map[string]bool
	if f := r.URL.Query().Get("filters"); f != "" {
		if err := json.Unmarshal([]byte(f), &filters); err != nil {
			apiError(w, http.StatusBadRequest, "bad filters")
			return true
		}
	}
	switch {
	case path == "/info":
		info := clone(rec.info)
		swarm, _ := info["Swarm"].(map[string]any)
		swarm["LocalNodeState"], swarm["NodeID"], swarm["ControlAvailable"] = e.swarm.State, e.swarm.NodeID,
			e.swarm.ControlAvailable
		writeJSON(w, info)
	case path == "/nodes", path == "/services", path == "/networks", path == "/configs", path == "/secrets",
		path == "/tasks":
		name := strings.TrimPrefix(path, "/")
		out := []map[string]any{}
		for _, item := range rec.collections[name] {
			if matchesRecorded(name, item, filters, rec) {
				out = append(out, item)
			}
		}
		writeJSON(w, out)
	case strings.HasPrefix(path, "/services/"):
		// As Docker does: an ID, a name, or a prefix of a single ID.
		ref := strings.TrimPrefix(path, "/services/")
		svc := findService(rec, ref)
		if svc == nil {
			apiError(w, http.StatusNotFound, "service "+ref+" not found")
			return true
		}
		writeJSON(w, svc)
	default:
		return false
	}
	return true
}

// findService returns the service that Docker's inspect of ref returns: the
// one whose ID it is, else whose name, else whose ID it's the prefix of,
// when only one is.
func findService(rec *recorded, ref string) map[string]any {
	services := rec.collections["services"]
	inspect := func(item map[string]any) map[string]any {
		if svc, ok := rec.services[str(item, "ID")]; ok {
			return svc
		}
		return item
	}
	for _, item := range services {
		if str(item, "ID") == ref {
			return inspect(item)
		}
	}
	for _, item := range services {
		if spec, _ := item["Spec"].(map[string]any); str(spec, "Name") == ref {
			return inspect(item)
		}
	}
	var found map[string]any
	for _, item := range services {
		if strings.HasPrefix(str(item, "ID"), ref) {
			if found != nil {
				return nil
			}
			found = item
		}
	}
	if found == nil {
		return nil
	}
	return inspect(found)
}

// matchesRecorded reports whether the item of the collection matches the
// filters, as the engine's do: label (key=value, or key; a task's are its
// service's, as swarmkit matches a task's ServiceAnnotations), id (a
// prefix), name, service (a task's service's ID or name), and
// desired-state.
func matchesRecorded(collection string, item map[string]any, filters map[string]map[string]bool, rec *recorded) bool {
	labels := map[string]any{}
	switch collection {
	case "networks":
		labels, _ = item["Labels"].(map[string]any)
	case "tasks":
		if id := str(item, "ServiceID"); id != "" {
			spec, _ := findService(rec, id)["Spec"].(map[string]any)
			labels, _ = spec["Labels"].(map[string]any)
		}
	default:
		if spec, ok := item["Spec"].(map[string]any); ok {
			labels, _ = spec["Labels"].(map[string]any)
		}
	}
	for label := range filters["label"] {
		k, v, hasValue := strings.Cut(label, "=")
		got, ok := labels[k]
		if !ok || hasValue && fmt.Sprint(got) != v {
			return false
		}
	}
	if ids := filters["id"]; len(ids) > 0 && !anyPrefix(ids, str(item, "ID")) {
		return false
	}
	if services := filters["service"]; len(services) > 0 {
		id := str(item, "ServiceID")
		ok := services[id]
		if svc := findService(rec, id); svc != nil {
			spec, _ := svc["Spec"].(map[string]any)
			ok = ok || services[str(spec, "Name")]
		}
		if !ok {
			return false
		}
	}
	if states := filters["desired-state"]; len(states) > 0 && !states[str(item, "DesiredState")] {
		return false
	}
	return true
}

func anyPrefix(set map[string]bool, s string) bool {
	for p := range set {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// clone copies a JSON object, deeply.
func clone(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}
