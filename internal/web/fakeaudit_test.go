package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// fakeAuditEvent is an event of fakeAPI's audit log. A field that's "" is
// null in the API's JSON.
type fakeAuditEvent struct {
	// id sorts in the order that the events happened, as the API's
	// UUIDv7s do.
	id                             string
	occurred                       time.Time
	actorType, actorID, actorEmail string
	projectID                      string
	action                         string
	targetType, targetID           string
	outcome                        string
	ip, userAgent                  string
	// details are what the action recorded: a map, whose JSON has its keys
	// sorted, or a json.RawMessage, whose keys are in its order; nil is {}.
	details any
}

// addEvent adds e to the log, after the events that are there, with the
// next ID, which it returns.
func (f *fakeAPI) addEvent(e fakeAuditEvent) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	e.id = fmt.Sprintf("ev-%04d", len(f.events)+1)
	f.events = append(f.events, e)
	return e.id
}

// json returns e as the API's JSON has it.
func (e fakeAuditEvent) json() map[string]any {
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	details := e.details
	if details == nil {
		details = map[string]any{}
	}
	return map[string]any{
		"id": e.id, "occurred_at": e.occurred.Format(time.RFC3339Nano),
		"actor":      map[string]any{"type": e.actorType, "id": null(e.actorID), "email": null(e.actorEmail)},
		"project_id": null(e.projectID), "action": e.action,
		"target":  map[string]any{"type": null(e.targetType), "id": null(e.targetID)},
		"outcome": e.outcome, "ip": null(e.ip), "user_agent": null(e.userAgent), "details": details,
	}
}

// serveAuditEvents answers GET /audit-events of the user with email, for
// projectID "", or else GET /projects/{projectID}/audit-events: a page of
// the events, of the platform's log or of the project's, that match the
// query's filters, newest first. The platform's log takes audit.read_all,
// and a project's audit.read in the project, which is a 404 for a user who
// doesn't see it. A project's log ignores the query's project_id, as the
// API's does.
func (f *fakeAPI) serveAuditEvents(w http.ResponseWriter, r *http.Request, email, projectID string) {
	if r.Method != http.MethodGet {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	q := r.URL.Query()
	if projectID == "" {
		if !slices.Contains(f.platformPermissionsLocked(email), "audit.read_all") {
			writePermissionDenied(w, "audit.read_all")
			return
		}
	} else {
		p := f.visibleProjectLocked(email, projectID)
		switch {
		case p == nil:
			writeProjectNotFound(w)
			return
		case !slices.Contains(f.projectPermissionsLocked(email, p), "audit.read"):
			writePermissionDenied(w, "audit.read")
			return
		}
		q.Set("project_id", projectID)
	}
	match, ok := auditMatcher(w, q)
	if !ok {
		return
	}
	items := []map[string]any{}
	for _, e := range slices.Backward(f.events) {
		if match(e) {
			items = append(items, e.json())
		}
	}
	writeOrderedPage(w, r, items, "id", true)
}

// auditMatcher checks the filters of the query q of the audit log, as the
// API's schema does, and answers its 422 if one is wrong. Otherwise it
// returns whether an event matches them: an action that starts with the
// query's, values that are the query's, and a time at since or later and
// before until.
func auditMatcher(w http.ResponseWriter, q url.Values) (func(fakeAuditEvent) bool, bool) {
	var errs []fieldProblem
	for _, name := range []string{"action", "actor_id", "project_id", "target_id", "target_type"} {
		if utf8.RuneCountInString(q.Get(name)) > 100 {
			errs = append(errs, fieldProblem{Location: "query." + name, Message: "expected length <= 100"})
		}
	}
	for name, values := range map[string][]string{
		"actor_type": {"user", "worker", "system", "anonymous"},
		"outcome":    {"success", "denied", "failed"},
	} {
		if v := q.Get(name); v != "" && !slices.Contains(values, v) {
			errs = append(errs, fieldProblem{
				Location: "query." + name, Message: `expected value to be one of "` + strings.Join(values, ", ") + `"`,
			})
		}
	}
	var since, until time.Time
	for name, t := range map[string]*time.Time{"since": &since, "until": &until} {
		if v := q.Get(name); v != "" {
			var err error
			if *t, err = time.Parse(time.RFC3339Nano, v); err != nil {
				errs = append(errs, fieldProblem{
					Location: "query." + name, Message: "invalid date/time for format 2006-01-02T15:04:05.999999999Z07:00",
				})
			}
		}
	}
	if len(errs) > 0 {
		slices.SortFunc(errs, func(a, b fieldProblem) int { return strings.Compare(a.Location, b.Location) })
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed", errs...)
		return nil, false
	}
	if !since.IsZero() && !until.IsZero() && !until.After(since) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the time range is empty",
			fieldProblem{Location: "query.until", Message: "must be later than since"})
		return nil, false
	}
	is := func(name, value string) bool { return q.Get(name) == "" || q.Get(name) == value }
	return func(e fakeAuditEvent) bool {
		return strings.HasPrefix(e.action, q.Get("action")) && is("project_id", e.projectID) &&
			is("actor_type", e.actorType) && is("actor_id", e.actorID) &&
			is("target_type", e.targetType) && is("target_id", e.targetID) && is("outcome", e.outcome) &&
			(since.IsZero() || !e.occurred.Before(since)) && (until.IsZero() || e.occurred.Before(until))
	}, true
}
