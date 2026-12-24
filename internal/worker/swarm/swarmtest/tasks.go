package swarmtest

import (
	"encoding/json"
	"net/http"
	"time"
)

// Task is a task of the fake engine (DEP-10), which it lists when it has no
// recorded tasks: a stack's, by its com.docker.stack.namespace label, of
// the service with the ID, in the slot, or on the node for a global
// service's (slot 0), in the state, with Docker's error.
type Task struct {
	ID, ServiceID, Stack string
	Slot                 int
	NodeID               string
	State, Err           string
	CreatedAt            time.Time
}

// SetTask adds the task, or replaces the one with its ID, as Swarm changes
// a task's state.
func (e *Engine) SetTask(t Task) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	for i, old := range e.tasks {
		if old.ID == t.ID {
			e.tasks[i] = t
			return
		}
	}
	e.tasks = append(e.tasks, t)
}

// serveTasks lists the tasks, filtered by their stack's label, and
// reports whether it did: an engine with recorded tasks serves those.
func (e *Engine) serveTasks(w http.ResponseWriter, r *http.Request, path string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if path != "/tasks" || r.Method != http.MethodGet || e.recorded != nil && e.recorded.collections["tasks"] != nil {
		return false
	}
	var filters map[string]map[string]bool
	if f := r.URL.Query().Get("filters"); f != "" {
		if err := json.Unmarshal([]byte(f), &filters); err != nil {
			apiError(w, http.StatusBadRequest, "bad filters")
			return true
		}
	}
	out := []map[string]any{}
	for _, t := range e.tasks {
		if labels := filters["label"]; len(labels) > 0 && !labels["com.docker.stack.namespace="+t.Stack] {
			continue
		}
		out = append(out, map[string]any{
			"ID": t.ID, "ServiceID": t.ServiceID, "Slot": t.Slot, "NodeID": t.NodeID,
			"CreatedAt": t.CreatedAt.UTC().Format(time.RFC3339Nano), "DesiredState": "running",
			"Status": map[string]any{"State": t.State, "Err": t.Err, "Message": t.State},
		})
	}
	writeJSON(w, out)
	return true
}
