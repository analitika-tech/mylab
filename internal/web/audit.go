package web

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"
)

// auditLogPath is the path of the platform's audit log.
const auditLogPath = "/admin/audit-log"

// The messages of the 403 pages of the audit logs, which say what each
// takes.
const (
	auditLogNotAllowed        = "Reading the audit log requires the permission audit.read_all."
	projectAuditLogNotAllowed = "Reading a project's audit log requires the permission audit.read."
)

const (
	// auditPageSize is how many events a page of an audit log shows.
	auditPageSize = 50
	// maxAuditFilter is the most characters that the API takes in a filter
	// of text, such as an action.
	maxAuditFilter = 100
	// filtersNotApplied is the title of the notice of filters that are
	// wrong.
	filtersNotApplied = "Filters not applied."
	// secondsLayout is the layout of an event's time in the list:
	// timeLayout's, with the second, since many events happen in the same
	// minute.
	secondsLayout = "2006-01-02 15:04:05"
)

// The outcomes of events, and the types of their actors, in the order of
// the filters' selects.
var (
	auditOutcomes   = []string{"success", "denied", "failed"}
	auditActorTypes = []string{"user", "worker", "system", "anonymous"}
)

// auditLabels are the labels of the outcomes and of the actors' types, by
// the API's names.
var auditLabels = map[string]string{
	"success": "Success", "denied": "Denied", "failed": "Failed",
	"user": "User", "worker": "Worker", "system": "System", "anonymous": "Anonymous",
}

// filterTimeLayouts are the layouts of the times that the filters take, in
// UTC unless the time has an offset: RFC 3339's, with a T or a space, and
// the list's, with a space or a T, to the second, to the minute, or only
// the date. Parsing takes a fraction of a second after the seconds too.
var filterTimeLayouts = []string{
	time.RFC3339, "2006-01-02 15:04:05Z07:00",
	secondsLayout, "2006-01-02T15:04:05",
	timeLayout, "2006-01-02T15:04",
	time.DateOnly,
}

// apiAuditEvent is an event of the audit log: an item of GET
// /audit-events, or of a project's. A field that the API has as null is
// "", since JSON's null leaves a string as it is.
type apiAuditEvent struct {
	ID         string     `json:"id"`
	OccurredAt time.Time  `json:"occurred_at"`
	Actor      auditActor `json:"actor"`
	// ProjectID is the ID of the event's project, or "" for an event of
	// none.
	ProjectID string      `json:"project_id"`
	Action    string      `json:"action"`
	Target    auditTarget `json:"target"`
	// Outcome is success, denied or failed.
	Outcome   string `json:"outcome"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
	// Details are what the action recorded, by key, as JSON.
	Details map[string]json.RawMessage `json:"details"`
}

// auditActor is who acted: a user, with their email address at the time, a
// worker, the system, or someone anonymous, such as a sign-in that failed.
type auditActor struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Email string `json:"email"`
}

// auditTarget is what an event is about: its type, such as user or role,
// and its ID. An event about nothing has neither.
type auditTarget struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// auditLogPath returns the path of the project's audit log.
func (p apiProject) auditLogPath() string { return projectPath(p.ID) + "/audit-log" }

// auditEvents returns a page of the audit log, newest first, filtered by
// q: the platform's, the events of every project and of none, for
// projectID "", or else the project's.
func (c *apiClient) auditEvents(projectID string, q url.Values) (apiPage[apiAuditEvent], error) {
	path := "/audit-events"
	if projectID != "" {
		path = "/projects/" + url.PathEscape(projectID) + path
	}
	var page apiPage[apiAuditEvent]
	err := c.call(http.MethodGet, path+"?"+q.Encode(), nil, &page)
	return page, err
}

// auditFilter is what a page of an audit log shows: the events that match
// its filters, from its cursor on. Its fields are its query's, whose names
// are the API's, and "" filters nothing.
type auditFilter struct {
	action, outcome, actorType, actorID, targetType, targetID, projectID string
	// since and until are the times of From and Before, as the user wrote
	// them: the page shows the events at since or later, and those before
	// until.
	since, until string
	// cursor is the API's next_cursor of the page before, or "" for the
	// first page, of the newest events.
	cursor string
}

// parseAuditFilter returns the filter of a page of an audit log, from its
// query, q: the values of text, trimmed, and an outcome or an actor's type
// that the API knows, or else none. A project's log has no filter of the
// project.
func parseAuditFilter(q url.Values, inProject bool) auditFilter {
	text := func(name string) string { return strings.TrimSpace(q.Get(name)) }
	f := auditFilter{
		action: text("action"), actorID: text("actor_id"), targetType: text("target_type"), targetID: text("target_id"),
		since: text("since"), until: text("until"), cursor: q.Get("cursor"),
	}
	if !inProject {
		f.projectID = text("project_id")
	}
	if o := q.Get("outcome"); slices.Contains(auditOutcomes, o) {
		f.outcome = o
	}
	if t := q.Get("actor_type"); slices.Contains(auditActorTypes, t) {
		f.actorType = t
	}
	return f
}

// query returns f as the query of a page: the filters that are set, and
// the cursor, if there's one.
func (f auditFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{
		"action": f.action, "outcome": f.outcome, "actor_type": f.actorType, "actor_id": f.actorID,
		"target_type": f.targetType, "target_id": f.targetID, "project_id": f.projectID,
		"since": f.since, "until": f.until, "cursor": f.cursor,
	} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// filtered reports whether f has a filter set, whatever its cursor.
func (f auditFilter) filtered() bool {
	f.cursor = ""
	return f != auditFilter{}
}

// parseFilterTime returns the time that s, a time of the filters, is, and
// whether it's one.
func parseFilterTime(s string) (time.Time, bool) {
	for _, layout := range filterTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// anyOf returns the options of a filter's select: Any, which sends "",
// then each of values, with its label.
func anyOf(values []string) []selectOption {
	options := []selectOption{{"", "Any"}}
	for _, v := range values {
		options = append(options, selectOption{v, auditLabels[v]})
	}
	return options
}

// auditLogView is a page of an audit log: the platform's, or a project's.
type auditLogView struct {
	// project is the project whose log it is, or nil for the platform's.
	project *apiProject
	filter  auditFilter
	// The filters' fields, with filter's values, and the errors of those
	// that are wrong. Only the platform's log has projectID.
	action, actorID, targetType, targetID, projectID, since, until formField
	outcome, actorType                                             selectField
	// sinceTime and untilTime are the times of since and until, once
	// checkTimes has read them.
	sinceTime, untilTime time.Time
	// events are the page's, newest first, and next is the API's
	// next_cursor, or "" on the last page.
	events []apiAuditEvent
	next   string
	// failed is the notice above the filters, when they're wrong, or nil.
	failed *alert
}

// newAuditLogView returns the page of the log of proj, or of the
// platform's for nil, that the query q asks for, before its events load.
func newAuditLogView(proj *apiProject, q url.Values) auditLogView {
	f := parseAuditFilter(q, proj != nil)
	text := func(name, label, value, hint string) formField {
		return formField{id: name, name: name, label: label, kind: "text", value: value, hint: hint}
	}
	const timeHint = "Such as 2026-12-05 or 2026-12-05 14:02:05."
	return auditLogView{
		project: proj, filter: f,
		action:     text("action", "Action", f.action, "An action, such as auth.signed_in, or the start of one, such as invite."),
		outcome:    selectField{id: "outcome", name: "outcome", label: "Outcome", options: anyOf(auditOutcomes), value: f.outcome},
		actorType:  selectField{id: "actor_type", name: "actor_type", label: "Actor type", options: anyOf(auditActorTypes), value: f.actorType},
		actorID:    text("actor_id", "Actor ID", f.actorID, "A user's or a worker's ID."),
		targetType: text("target_type", "Target type", f.targetType, "Such as user, role or project."),
		targetID:   text("target_id", "Target ID", f.targetID, ""),
		projectID:  text("project_id", "Project ID", f.projectID, ""),
		since:      text("since", "From (UTC)", f.since, timeHint),
		until:      text("until", "Before (UTC)", f.until, timeHint),
	}
}

// filterField is a field of text of the filters, with what its errors
// call it.
type filterField struct {
	field *formField
	name  string
}

// textFields returns the filters' fields of text, by their names in the
// query, which the API's errors locate them by: query.action.
func (v *auditLogView) textFields() map[string]filterField {
	fields := map[string]filterField{
		"action": {&v.action, "Action"}, "actor_id": {&v.actorID, "Actor ID"},
		"target_type": {&v.targetType, "Target type"}, "target_id": {&v.targetID, "Target ID"},
		"since": {&v.since, "From"}, "until": {&v.until, "Before"},
	}
	if v.project == nil {
		fields["project_id"] = filterField{&v.projectID, "Project ID"}
	}
	return fields
}

// checkTimes reads the times of the filters, and puts what's wrong with
// them under their fields, as the API would refuse it: a time that isn't
// one, and Before that isn't later than From. It returns how many are
// wrong.
func (v *auditLogView) checkTimes() int {
	n := 0
	for _, t := range []struct {
		filterField
		at *time.Time
	}{{filterField{&v.since, "From"}, &v.sinceTime}, {filterField{&v.until, "Before"}, &v.untilTime}} {
		if t.field.value == "" {
			continue
		}
		at, ok := parseFilterTime(t.field.value)
		if !ok {
			t.field.err = t.name + " must be a date, such as 2026-12-05, or a date and time, such as 2026-12-05 14:02."
			n++
			continue
		}
		*t.at = at
	}
	if n == 0 && v.since.value != "" && v.until.value != "" && !v.untilTime.After(v.sinceTime) {
		v.until.err = "Before must be later than From."
		n++
	}
	return n
}

// apiQuery returns the query of the API's call for the page: its filter's,
// with the times in RFC 3339, in UTC, and the page's size.
func (v auditLogView) apiQuery() url.Values {
	q := v.filter.query()
	q.Set("limit", strconv.Itoa(auditPageSize))
	if v.filter.since != "" {
		q.Set("since", v.sinceTime.UTC().Format(time.RFC3339Nano))
	}
	if v.filter.until != "" {
		q.Set("until", v.untilTime.UTC().Format(time.RFC3339Nano))
	}
	return q
}

// placeErrors puts the errors of err, the API's 422 for the page's query,
// under the filters' fields, and returns how many it put: none, should one
// be of a parameter that the form hasn't, such as the cursor. The API's
// message for a value that's too long is its schema's, "expected length <=
// 100", so the field says what it takes instead.
func (v *auditLogView) placeErrors(err error) int {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" || len(e.fields) == 0 {
		return 0
	}
	fields := v.textFields()
	for _, p := range e.fields {
		name, isQuery := strings.CutPrefix(p.Location, "query.")
		if _, ok := fields[name]; !isQuery || !ok {
			return 0
		}
	}
	n := 0
	for _, p := range e.fields {
		f := fields[strings.TrimPrefix(p.Location, "query.")]
		if f.field.err != "" {
			continue
		}
		f.field.err = fieldError(f.name, p.Message)
		if utf8.RuneCountInString(f.field.value) > maxAuditFilter {
			f.field.err = f.name + " must be at most 100 characters."
		}
		n++
	}
	return n
}

// filtersOpen reports whether the filters show open: when one is set, or
// when they're wrong.
func (v auditLogView) filtersOpen() bool {
	return v.filter.filtered() || v.failed != nil
}

// basePath returns the path of the log, without a query.
func (v auditLogView) basePath() string {
	if v.project != nil {
		return v.project.auditLogPath()
	}
	return auditLogPath
}

// pathOf returns the path of the page of the log that f shows.
func (v auditLogView) pathOf(f auditFilter) string {
	if q := f.query().Encode(); q != "" {
		return v.basePath() + "?" + q
	}
	return v.basePath()
}

// olderPath returns the path of the next page, of older events, with the
// same filters, or "" on the last page.
func (v auditLogView) olderPath() string {
	if v.next == "" {
		return ""
	}
	f := v.filter
	f.cursor = v.next
	return v.pathOf(f)
}

// newestPath returns the path of the first page, of the newest events,
// with the same filters, which the pages after it link back to, or "" on
// the first page.
func (v auditLogView) newestPath() string {
	if v.filter.cursor == "" {
		return ""
	}
	f := v.filter
	f.cursor = ""
	return v.pathOf(f)
}

// byActorPath returns the path of the log's events by e's actor, or "" for
// an actor without an ID.
func (v auditLogView) byActorPath(e apiAuditEvent) string {
	if e.Actor.ID == "" {
		return ""
	}
	return v.pathOf(auditFilter{actorType: e.Actor.Type, actorID: e.Actor.ID})
}

// aboutTargetPath returns the path of the log's events about e's target,
// or "" for an event about nothing.
func (v auditLogView) aboutTargetPath(e apiAuditEvent) string {
	if e.Target.ID == "" {
		return ""
	}
	return v.pathOf(auditFilter{targetType: e.Target.Type, targetID: e.Target.ID})
}

// ofProjectPath returns the path of the platform's log of the events of
// e's project, or "" for an event of no project, and on a project's log.
func (v auditLogView) ofProjectPath(e apiAuditEvent) string {
	if v.project != nil || e.ProjectID == "" {
		return ""
	}
	return v.pathOf(auditFilter{projectID: e.ProjectID})
}

// intro is the line under the page's title.
func (v auditLogView) intro() string {
	if v.project != nil {
		return "What happened in the project, newest first. Open an event to see its details."
	}
	return "What happened on the platform, newest first: in every project, deleted ones included, and outside them. Open an event to see its details."
}

// empty is what the page says when it has no events.
func (v auditLogView) empty() string {
	switch {
	case v.filter.cursor != "":
		return "There are no older events."
	case v.filter.filtered():
		return "No events match the filters."
	}
	return "There are no events yet."
}

// occurred returns when e happened, as the list shows it: in UTC, to the
// second.
func (e apiAuditEvent) occurred() string {
	return e.OccurredAt.UTC().Format(secondsLayout)
}

// datetime returns when e happened, as its time element's datetime has it:
// in UTC, to the second, as the list shows it.
func (e apiAuditEvent) datetime() string {
	return e.OccurredAt.UTC().Format(time.RFC3339)
}

// actorName returns who acted in e, as the list shows them: a user's email
// address, or else what the actor is, such as Worker.
func (e apiAuditEvent) actorName() string {
	if e.Actor.Type == "user" && e.Actor.Email != "" {
		return e.Actor.Email
	}
	return auditLabel(e.Actor.Type)
}

// actorParts returns actorName in the parts that the list breaks its line
// between, if it must: an email address before its @.
func (e apiAuditEvent) actorParts() []string {
	name := e.actorName()
	if i := strings.LastIndex(name, "@"); i > 0 {
		return []string{name[:i], name[i:]}
	}
	return []string{name}
}

// actionParts returns e's action in the parts that the list breaks its
// line between, if it must: after each dot, as in role_binding.|granted.
func (e apiAuditEvent) actionParts() []string {
	return strings.SplitAfter(e.Action, ".")
}

// breakable writes parts, as text, with a <wbr> between each two: a line
// that's too long breaks there, rather than anywhere, as wrap-anywhere
// would break it.
func breakable(parts []string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		for i, part := range parts {
			if i > 0 {
				if _, err := io.WriteString(w, "<wbr>"); err != nil {
					return err
				}
			}
			if _, err := io.WriteString(w, html.EscapeString(part)); err != nil {
				return err
			}
		}
		return nil
	})
}

// outcomeStatus returns how e's outcome shows: a success as one, a denial,
// which a permission that the actor lacks refused, as a warning, and a
// failure as one.
func (e apiAuditEvent) outcomeStatus() status {
	switch e.Outcome {
	case "success":
		return statusSuccess
	case "denied":
		return statusWarning
	case "failed":
		return statusFailed
	}
	return statusInactive
}

// auditLabel returns the label of an outcome or of an actor's type, or the
// API's name of one that the UI doesn't know.
func auditLabel(name string) string {
	if label, ok := auditLabels[name]; ok {
		return label
	}
	return orDash(name)
}

// auditDetail is a field of an event's details: its key, and its value, as
// the page shows it.
type auditDetail struct {
	key, value string
	// json says that value is JSON, which the page shows as code, rather
	// than text.
	json bool
}

// detailList returns e's details, sorted by key: a string as it is, or "—"
// if it's empty or null, and any other value as compact JSON.
func (e apiAuditEvent) detailList() []auditDetail {
	details := make([]auditDetail, 0, len(e.Details))
	for _, key := range slices.Sorted(maps.Keys(e.Details)) {
		raw := e.Details[key]
		var s string
		if json.Unmarshal(raw, &s) == nil {
			details = append(details, auditDetail{key: key, value: orDash(s)})
			continue
		}
		var b bytes.Buffer
		if json.Compact(&b, raw) != nil {
			b.Reset()
			b.Write(raw)
		}
		details = append(details, auditDetail{key: key, value: b.String(), json: true})
	}
	return details
}

// auditLog serves GET /admin/audit-log: the platform's audit log.
func (s *server) auditLog(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.perms.can("audit.read_all") {
		s.notAllowed(w, r, v, auditLogNotAllowed)
		return
	}
	s.serveAuditLog(w, r, v, nil)
}

// projectAuditLog serves GET /projects/{id}/audit-log: the project's audit
// log.
func (s *server) projectAuditLog(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("audit.read") {
		s.notAllowed(w, r, v, projectAuditLogNotAllowed)
		return
	}
	s.serveAuditLog(w, r, v, &proj)
}

// serveAuditLog serves a page of the audit log of proj, or of the
// platform's for nil: the events that the query's filters match, newest
// first, from its cursor on. A query that isn't as the page's links write
// it, such as the filters' form's, which sends the fields that are empty
// too, goes to the page's own path, so that the address of a filtered view
// is a short link. Filters that are wrong, by checkTimes or by the API's
// 422, get the page with their errors, and no events.
func (s *server) serveAuditLog(w http.ResponseWriter, r *http.Request, v *viewer, proj *apiProject) {
	lv := newAuditLogView(proj, r.URL.Query())
	if lv.filter.query().Encode() != r.URL.RawQuery {
		http.Redirect(w, r, lv.pathOf(lv.filter), http.StatusSeeOther) //nolint:gosec // G710: the path is the log's, whose project ID projectPath escapes, and its query is encoded, so it stays on this site.
		return
	}
	status := http.StatusOK
	if n := lv.checkTimes(); n > 0 {
		lv.failed, status = &alert{kind: noticeError, title: filtersNotApplied, message: fixBelow(n)}, http.StatusUnprocessableEntity
	} else {
		projectID := ""
		if proj != nil {
			projectID = proj.ID
		}
		page, err := v.api.auditEvents(projectID, lv.apiQuery())
		switch n := lv.placeErrors(err); {
		case err == nil:
			lv.events = page.Items
			if page.NextCursor != nil {
				lv.next = *page.NextCursor
			}
		case n > 0:
			lv.failed, status = &alert{kind: noticeError, title: filtersNotApplied, message: fixBelow(n)}, http.StatusUnprocessableEntity
		default:
			s.failPage(w, r, v, err)
			return
		}
	}
	s.render(w, r, status, auditLogPage(s.newPage(r, v, "Audit log"), lv))
}
