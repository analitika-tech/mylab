package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The fake's custom checks (ALR-04, UI-43), as the API answers them: alerts.read
// lists and reads them; alerts.checks.manage creates, changes, runs and
// deletes them, and a command check's creation or change takes servers.exec
// too. The fake checks a part of the API's rules: the name, a URL's scheme,
// the interval, a name that's taken, and a kind's fields.

var fakeCheckName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// addCheck adds a check of the project, with the fields, and returns it.
func (f *fakeAPI) addCheck(p *fakeProject, fields map[string]any) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addCheckLocked(p, fields)
}

func (f *fakeAPI) addCheckLocked(p *fakeProject, fields map[string]any) map[string]any {
	f.nextID++
	c := map[string]any{"id": fmt.Sprintf("check-%04d", f.nextID), "project_id": p.id, "description": "",
		"method": nil, "url": nil, "expected_status": nil, "command": nil, "server_ids": nil, "all": nil, "no_root": nil,
		"timeout_seconds": 10, "interval_seconds": 60, "for_seconds": 0, "severity": "warning",
		"next_run_at": time.Now().UTC(), "last_run_at": nil, "last_ok": nil, "last_summary": nil,
		"created_by": "user-0001", "created_at": fakeCreated}
	for k, v := range fields {
		c[k] = v
	}
	p.checks = append(p.checks, c)
	return c
}

// serveChecks answers the checks' operations of the user with email,
// below /projects/{id}/alert-checks: rest is "", a check's ID, or its ID
// and /run.
func (f *fakeAPI) serveChecks(w http.ResponseWriter, r *http.Request, email, id, rest string, body []byte) {
	p := f.visibleProjectLocked(email, id)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	perms := f.projectPermissionsLocked(email, p)
	need := "alerts.checks.manage"
	if r.Method == http.MethodGet {
		need = "alerts.read"
	}
	if !slices.Contains(perms, need) {
		writePermissionDenied(w, need)
		return
	}
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	checkID, run := strings.CutSuffix(rest, "/run")
	i := slices.IndexFunc(p.checks, func(c map[string]any) bool { return c["id"] == checkID })
	if rest != "" && i < 0 {
		writeProblem(w, http.StatusNotFound, "alert_check_not_found", "the project has no check with the ID")
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		items := slices.Clone(p.checks)
		slices.SortFunc(items, func(a, b map[string]any) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
		writeJSON(w, http.StatusOK, map[string]any{"items": cmpList(items), "next_cursor": nil})
	case rest == "" && r.Method == http.MethodPost:
		kind, _ := in["kind"].(string)
		if kind == "command" && !slices.Contains(perms, "servers.exec") {
			writePermissionDenied(w, "servers.exec")
			return
		}
		c := map[string]any{"kind": kind, "timeout_seconds": 10, "interval_seconds": 60, "for_seconds": 0, "severity": "warning"}
		if kind == "url" {
			c["method"], c["expected_status"] = "GET", 200
		} else {
			c["server_ids"], c["all"], c["no_root"] = []string{}, false, false
		}
		if !f.applyCheckLocked(w, p, c, in, "") {
			return
		}
		writeJSON(w, http.StatusCreated, f.addCheckLocked(p, c))
	case run && r.Method == http.MethodPost:
		p.checks[i]["next_run_at"] = time.Now().UTC()
		writeJSON(w, http.StatusAccepted, p.checks[i])
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, p.checks[i])
	case r.Method == http.MethodPatch:
		c := p.checks[i]
		if c["kind"] == "command" && !slices.Contains(perms, "servers.exec") {
			writePermissionDenied(w, "servers.exec")
			return
		}
		next := map[string]any{}
		for k, v := range c {
			next[k] = v
		}
		if !f.applyCheckLocked(w, p, next, in, checkID) {
			return
		}
		next["next_run_at"] = time.Now().UTC()
		p.checks[i] = next
		writeJSON(w, http.StatusOK, next)
	case r.Method == http.MethodDelete:
		p.checks = slices.Delete(p.checks, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}

// applyCheckLocked sets the fields of in on c, a check of the project
// other than the one with id self, or answers why not and returns false.
func (f *fakeAPI) applyCheckLocked(w http.ResponseWriter, p *fakeProject, c, in map[string]any, self string) bool {
	var problems []fieldProblem
	other := map[string][]string{"url": {"command", "server_ids", "all", "no_root"},
		"command": {"url", "method", "expected_status"}}[c["kind"].(string)]
	for k, v := range in {
		switch {
		case k == "kind" && self == "":
		case slices.Contains(other, k):
			problems = append(problems, fieldProblem{Location: "body." + k, Message: "isn't a " + c["kind"].(string) + " check's"})
		case k == "expected_status" || k == "interval_seconds" || k == "for_seconds" || k == "timeout_seconds":
			c[k] = int(v.(float64))
		case k == "server_ids":
			var ids []string
			for _, id := range v.([]any) {
				ids = append(ids, id.(string))
			}
			c[k], c["all"] = ids, false
		case k == "all" && v == true:
			c[k], c["server_ids"] = true, []string{}
		default:
			c[k] = v
		}
	}
	name, _ := c["name"].(string)
	if !fakeCheckName.MatchString(name) {
		problems = append(problems, fieldProblem{Location: "body.name", Message: "isn't a DNS label"})
	}
	if u, ok := c["url"].(string); c["kind"] == "url" && (!ok || !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://")) {
		problems = append(problems, fieldProblem{Location: "body.url", Message: "must be an http:// or https:// URL"})
	}
	if n, _ := c["interval_seconds"].(int); n < 30 {
		problems = append(problems, fieldProblem{Location: "body.interval_seconds", Message: "is from 30 to 86400 seconds"})
	}
	if c["kind"] == "command" && c["all"] != true && len(c["server_ids"].([]string)) == 0 {
		problems = append(problems, fieldProblem{Location: "body.server_ids", Message: "are needed, or all"})
	}
	if len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the check is invalid", problems...)
		return false
	}
	if slices.ContainsFunc(p.checks, func(o map[string]any) bool { return o["name"] == name && o["id"] != self }) {
		writeProblem(w, http.StatusConflict, "alert_check_name_taken", "the project has a check with this name",
			fieldProblem{Location: "body.name", Message: "is another check's"})
		return false
	}
	return true
}
