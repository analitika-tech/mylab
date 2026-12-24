package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The fake's alerts (UI-40): the alerts of the projects, which a user sees
// in the projects that they see, and each user's silences, saved view,
// notification rules and thresholds, as ALR-01 to ALR-03 and ALR-05 answer
// them.

// fakeAlert is an alert of fakeAPI.
type fakeAlert struct {
	id, projectID, rule, severity, state, summary string
	targetType, targetID, targetName              string
	started                                       time.Time
	fired, resolved                               *time.Time
	// hiddenFor are the users from whom a threshold of theirs hides it,
	// by their email addresses (ALR-05).
	hiddenFor map[string]bool
}

func (a *fakeAlert) json(silenced bool) map[string]any {
	return map[string]any{
		"id": a.id, "rule": a.rule, "severity": a.severity, "project_id": a.projectID,
		"target": map[string]any{"type": a.targetType, "id": a.targetID, "name": a.targetName},
		"state":  a.state, "summary": a.summary, "value": nil, "started_at": a.started,
		"fired_at": a.fired, "resolved_at": a.resolved, "silenced": silenced,
	}
}

// fakeAlerts are the fake's alerts and each user's own.
type fakeAlerts struct {
	alerts   []*fakeAlert
	silences map[string][]map[string]any
	views    map[string]map[string]any
	rules    map[string][]map[string]any
	// thresholds are each user's thresholds (ALR-05).
	thresholds map[string][]map[string]any
	// testStatus is how a webhook's test goes: sent, or failed.
	testStatus string
}

// addAlert adds a firing alert of the project, about the service, which
// fired at, and returns it.
func (f *fakeAPI) addAlert(projectID, rule, severity, state, serviceName string, at time.Time) *fakeAlert {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	a := &fakeAlert{id: fmt.Sprintf("alert-%04d", f.nextID), projectID: projectID, rule: rule, severity: severity,
		state: state, summary: "Service " + serviceName + ": 0 of 1 tasks run", targetType: "service",
		targetID: "svc-" + serviceName, targetName: serviceName, started: at.Add(-time.Minute)}
	if state != "pending" {
		a.fired = &at
	}
	if state == "resolved" {
		r := at.Add(time.Minute)
		a.resolved = &r
	}
	f.alertData.alerts = append(f.alertData.alerts, a)
	return a
}

// seesAlertLocked reports whether the user with email sees a: a project's
// alert, in a project that they see, or a platform alert, of no project,
// such as a platform note's reminder_due (NOTE-02), for an admin, who holds
// alerts.read_all.
func (f *fakeAPI) seesAlertLocked(email string, a *fakeAlert) bool {
	if a.projectID == "" {
		return f.users[email].admin
	}
	return f.visibleProjectLocked(email, a.projectID) != nil
}

// silencedLocked reports whether one of the user's silences matches a.
func (f *fakeAPI) silencedLocked(email string, a *fakeAlert) bool {
	for _, s := range f.alertData.silences[email] {
		match := func(k, v string) bool { return s[k] == nil || s[k] == v }
		if match("rule", a.rule) && match("project_id", a.projectID) && match("target_type", a.targetType) &&
			match("target_id", a.targetID) && match("severity", a.severity) {
			return true
		}
	}
	return false
}

// serveAlerts answers the alerts' operations of the user with email: op is
// the method and the path below the API's.
func (f *fakeAPI) serveAlerts(w http.ResponseWriter, r *http.Request, email, op string, body []byte) {
	d := &f.alertData
	if d.silences == nil {
		d.silences, d.views, d.rules = map[string][]map[string]any{}, map[string]map[string]any{}, map[string][]map[string]any{}
	}
	if d.thresholds == nil {
		d.thresholds = map[string][]map[string]any{}
	}
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	switch {
	case op == "GET /alerts":
		q := r.URL.Query()
		items := []map[string]any{}
		for _, a := range slices.Backward(d.alerts) {
			if !f.seesAlertLocked(email, a) || a.hiddenFor[email] {
				continue
			}
			silenced := f.silencedLocked(email, a)
			match := func(name, v string) bool { return q.Get(name) == "" || q.Get(name) == v }
			if !match("project_id", a.projectID) || !match("state", a.state) || !match("severity", a.severity) ||
				!match("rule", a.rule) || !match("target_type", a.targetType) || !match("target_id", a.targetID) ||
				(q.Get("silenced") == "hide" && silenced) || (q.Get("silenced") == "only" && !silenced) {
				continue
			}
			// since leaves out what resolved before it.
			if since, err := time.Parse(time.RFC3339, q.Get("since")); err == nil && a.resolved != nil &&
				a.resolved.Before(since) {
				continue
			}
			items = append(items, a.json(silenced))
		}
		limit, err := strconv.Atoi(q.Get("limit"))
		var next any
		if err == nil && limit > 0 && len(items) > limit {
			items, next = items[:limit], "more"
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
	case strings.HasPrefix(op, "GET /alerts/"):
		id := strings.TrimPrefix(op, "GET /alerts/")
		for _, a := range d.alerts {
			if a.id == id && f.seesAlertLocked(email, a) {
				out := a.json(f.silencedLocked(email, a))
				out["history"] = []map[string]any{{"state": "pending", "severity": a.severity, "summary": a.summary,
					"value": nil, "at": a.started}}
				out["silences"] = []map[string]any{}
				out["threshold"], out["hidden"] = f.thresholdOfLocked(email, a), a.hiddenFor[email]
				writeJSON(w, http.StatusOK, out)
				return
			}
		}
		writeProblem(w, http.StatusNotFound, "alert_not_found", "the alert doesn't exist")
	case op == "GET /me/alert-view":
		v := map[string]any{"updated_at": nil}
		for k, val := range d.views[email] {
			v[k] = val
		}
		writeJSON(w, http.StatusOK, v)
	case op == "PUT /me/alert-view":
		d.views[email] = in
		writeJSON(w, http.StatusOK, in)
	case op == "GET /me/alert-silences":
		writeJSON(w, http.StatusOK, map[string]any{"items": cmpList(d.silences[email]), "next_cursor": nil})
	case op == "POST /me/alert-silences":
		f.nextID++
		s := map[string]any{"id": fmt.Sprintf("silence-%04d", f.nextID), "comment": in["comment"],
			"expires_at": in["expires_at"], "created_at": time.Now().UTC()}
		if id, _ := in["alert_id"].(string); id != "" {
			for _, a := range d.alerts {
				if a.id == id {
					s["rule"], s["project_id"], s["target_type"], s["target_id"] = a.rule, a.projectID, a.targetType, a.targetID
					if in["until_resolved"] == true {
						s["until_alert_id"] = a.id
					}
				}
			}
			if s["rule"] == nil {
				writeProblem(w, http.StatusNotFound, "alert_not_found", "the alert doesn't exist")
				return
			}
		}
		d.silences[email] = append(d.silences[email], s)
		writeJSON(w, http.StatusCreated, s)
	case strings.HasPrefix(op, "PATCH /me/alert-silences/"), strings.HasPrefix(op, "DELETE /me/alert-silences/"):
		_, id, _ := strings.Cut(op, "/me/alert-silences/")
		i := slices.IndexFunc(d.silences[email], func(s map[string]any) bool { return s["id"] == id })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "alert_silence_not_found", "the silence doesn't exist")
			return
		}
		if r.Method == http.MethodDelete {
			d.silences[email] = slices.Delete(d.silences[email], i, i+1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s := d.silences[email][i]
		if in["always"] == true {
			s["expires_at"] = nil
		} else if v, ok := in["expires_at"]; ok {
			s["expires_at"] = v
		}
		writeJSON(w, http.StatusOK, s)
	case op == "GET /me/alert-thresholds":
		writeJSON(w, http.StatusOK, map[string]any{"items": cmpList(d.thresholds[email]), "next_cursor": nil})
	case op == "POST /me/alert-thresholds":
		above, _ := in["above"].(float64)
		rule, _ := in["rule"].(string)
		if low := map[string]float64{"cpu": 90, "memory": 90, "disk": 85}[rule]; above < low {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the threshold is invalid",
				fieldProblem{Location: "body.above", Message: fmt.Sprintf(
					"is below %s's default, %g%%: a threshold may only be at or above it, up to 100", rule, low)})
			return
		}
		forSeconds := in["for_seconds"]
		if forSeconds == nil {
			forSeconds = map[string]float64{"cpu": 900, "memory": 600, "disk": 300}[rule]
		}
		key := func(t map[string]any) bool {
			return t["rule"] == rule && t["project_id"] == in["project_id"] && t["target_id"] == in["target_id"]
		}
		if i := slices.IndexFunc(d.thresholds[email], key); i >= 0 {
			d.thresholds[email][i]["above"], d.thresholds[email][i]["for_seconds"] = above, forSeconds
			writeJSON(w, http.StatusOK, d.thresholds[email][i])
			return
		}
		f.nextID++
		t := map[string]any{"id": fmt.Sprintf("threshold-%04d", f.nextID), "rule": rule, "above": above,
			"for_seconds": forSeconds, "project_id": in["project_id"], "target_type": in["target_type"],
			"target_id": in["target_id"], "created_at": time.Now().UTC(), "updated_at": time.Now().UTC()}
		d.thresholds[email] = append(d.thresholds[email], t)
		writeJSON(w, http.StatusOK, t)
	case strings.HasPrefix(op, "DELETE /me/alert-thresholds/"):
		id := strings.TrimPrefix(op, "DELETE /me/alert-thresholds/")
		i := slices.IndexFunc(d.thresholds[email], func(t map[string]any) bool { return t["id"] == id })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "alert_threshold_not_found", "the threshold doesn't exist")
			return
		}
		d.thresholds[email] = slices.Delete(d.thresholds[email], i, i+1)
		w.WriteHeader(http.StatusNoContent)
	case op == "GET /me/alert-notifications":
		writeJSON(w, http.StatusOK, map[string]any{"items": cmpList(d.rules[email]), "next_cursor": nil})
	case op == "POST /me/alert-notifications":
		url, _ := in["webhook_url"].(string)
		if in["channel"] == "webhook" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the notification rule is invalid",
				fieldProblem{Location: "body.webhook_url", Message: "must be an http:// or https:// URL"})
			return
		}
		f.nextID++
		n := map[string]any{"id": fmt.Sprintf("rule-%04d", f.nextID), "channel": in["channel"], "webhook_host": nil,
			"rule": in["rule"], "project_id": in["project_id"], "target_type": nil, "target_id": nil,
			"min_severity": in["min_severity"], "on": in["on"], "last_sent_at": nil, "last_error": nil,
			"last_error_at": nil, "created_at": time.Now().UTC()}
		if in["channel"] == "webhook" {
			host, _, _ := strings.Cut(strings.SplitN(url, "://", 2)[1], "/")
			n["webhook_host"] = host
		}
		d.rules[email] = append(d.rules[email], n)
		writeJSON(w, http.StatusCreated, n)
	case strings.HasPrefix(op, "DELETE /me/alert-notifications/"), strings.HasPrefix(op, "POST /me/alert-notifications/"):
		_, rest, _ := strings.Cut(op, "/me/alert-notifications/")
		id, test := strings.CutSuffix(rest, "/test")
		i := slices.IndexFunc(d.rules[email], func(n map[string]any) bool { return n["id"] == id })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "alert_notification_not_found", "the notification rule doesn't exist")
			return
		}
		n := d.rules[email][i]
		switch {
		case r.Method == http.MethodDelete:
			d.rules[email] = slices.Delete(d.rules[email], i, i+1)
			w.WriteHeader(http.StatusNoContent)
		case test && n["channel"] == "email":
			writeJSON(w, http.StatusOK, map[string]any{"status": "queued", "error": nil})
		case test && d.testStatus == "failed":
			n["last_error"], n["last_error_at"] = "HTTP 404", time.Now().UTC()
			writeJSON(w, http.StatusOK, map[string]any{"status": "failed", "error": "HTTP 404"})
		case test:
			writeJSON(w, http.StatusOK, map[string]any{"status": "sent", "error": nil})
		default:
			writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		}
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// thresholdOfLocked returns the user's threshold that applies to a: the
// most specific of theirs that match it, or nil.
func (f *fakeAPI) thresholdOfLocked(email string, a *fakeAlert) map[string]any {
	var best map[string]any
	rank := -1
	for _, t := range f.alertData.thresholds[email] {
		match := func(k, v string) bool { return t[k] == nil || t[k] == v }
		if t["rule"] != a.rule || !match("project_id", a.projectID) || !match("target_id", a.targetID) {
			continue
		}
		r := 0
		if t["target_id"] != nil {
			r = 2
		} else if t["project_id"] != nil {
			r = 1
		}
		if r > rank {
			best, rank = t, r
		}
	}
	return best
}

// cmpList returns l, or an empty list for nil, as the API's lists are.
func cmpList(l []map[string]any) []map[string]any {
	if l == nil {
		return []map[string]any{}
	}
	return l
}
