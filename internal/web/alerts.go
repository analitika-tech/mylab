package web

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// The alerts (UI-40, DESIGN §13): a live table of the alerts that the
// viewer may read, which ALR-01 raises, at /alerts (UI-45), which the home
// page's bar links to; an alert's page,
// with its history; the silence menu of each, ALR-02's personal silences;
// and Settings → Alerts, the viewer's silences and notification rules
// (ALR-03). Everything here is the viewer's own: their filters, silences
// and rules change nothing for anyone else.

// The alerts' paths.
const (
	alertsPath       = "/alerts"
	alertsTablePath  = "/alerts/table"
	alertsStreamPath = "/alerts/events"
	alertsViewPath   = "/alerts/view"
	alertsPagePrefix = "/alerts/"
	settingsAlerts   = "/settings/alerts"
	// alertsTableID is the id of the table's region, which a change of the
	// alerts, or of the viewer's silences, gets again.
	alertsTableID = "alerts-table"
	// alertsCountID is the id of the navigation's count, which the table's
	// region replaces too (hx-swap-oob).
	alertsCountID = "nav-alert-count"
	// alertsChanged is the name of the live page's event: an alert
	// changed, or the viewer's silences did, so the table loads again.
	alertsChanged = "changed"
	// alertsDay is how long the table keeps a resolved alert.
	alertsDay = 24 * time.Hour
	// maxCount is the most firing alerts that the navigation counts: more
	// show as "99+".
	maxCount = 99
)

// The alerts' rules, severities, states and target types, as the API names
// them, in the order that the filters list them.
var (
	alertRules = []string{"worker_disconnected", "node_down", "cluster_unavailable", "service_down",
		"host_key_changed", "disk", "memory", "cpu", "volume_missing", "container_restarting", "run_failed", "job_not_started", "deployment_failed",
		"custom_check", "reminder_due"}
	alertSeverities  = []string{"critical", "warning"}
	alertStates      = []string{"firing", "pending", "resolved"}
	alertTargetTypes = []string{"server", "node", "cluster", "service", "workload", "worker", "playbook_run", "deployment",
		"check", "note", "job"}
)

// apiAlertTarget is what an alert is about, as the API shows it.
type apiAlertTarget struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// apiAlert is an alert, as the API shows it.
type apiAlert struct {
	ID         string         `json:"id"`
	Rule       string         `json:"rule"`
	Severity   string         `json:"severity"`
	ProjectID  string         `json:"project_id"`
	Target     apiAlertTarget `json:"target"`
	State      string         `json:"state"`
	Summary    string         `json:"summary"`
	Value      *float64       `json:"value"`
	StartedAt  time.Time      `json:"started_at"`
	FiredAt    *time.Time     `json:"fired_at"`
	ResolvedAt *time.Time     `json:"resolved_at"`
	Silenced   bool           `json:"silenced"`
}

// apiAlertHistoryEntry is a change of an alert's state.
type apiAlertHistoryEntry struct {
	State    string    `json:"state"`
	Severity string    `json:"severity"`
	Summary  string    `json:"summary"`
	Value    *float64  `json:"value"`
	At       time.Time `json:"at"`
}

// apiAlertDetail is an alert with its history, the viewer's silences that
// match it, and their threshold that applies to it, with whether it hides
// the alert from them (ALR-05).
type apiAlertDetail struct {
	apiAlert
	History   []apiAlertHistoryEntry `json:"history"`
	Silences  []apiSilence           `json:"silences"`
	Threshold *apiThreshold          `json:"threshold"`
	Hidden    bool                   `json:"hidden"`
}

// apiThreshold is one of the viewer's thresholds of a vitals rule (ALR-05).
type apiThreshold struct {
	ID         string    `json:"id"`
	Rule       string    `json:"rule"`
	Above      float64   `json:"above"`
	ForSeconds int64     `json:"for_seconds"`
	ProjectID  *string   `json:"project_id"`
	TargetType *string   `json:"target_type"`
	TargetID   *string   `json:"target_id"`
	CreatedAt  time.Time `json:"created_at"`
}

// apiSilence is one of the viewer's silences.
type apiSilence struct {
	ID           string     `json:"id"`
	Rule         *string    `json:"rule"`
	ProjectID    *string    `json:"project_id"`
	TargetType   *string    `json:"target_type"`
	TargetID     *string    `json:"target_id"`
	Severity     *string    `json:"severity"`
	ExpiresAt    *time.Time `json:"expires_at"`
	UntilAlertID *string    `json:"until_alert_id"`
	Comment      string     `json:"comment"`
	CreatedAt    time.Time  `json:"created_at"`
}

// apiAlertView is the viewer's saved filters of the alerts.
type apiAlertView struct {
	Severity   *string `json:"severity"`
	ProjectID  *string `json:"project_id"`
	Rule       *string `json:"rule"`
	TargetType *string `json:"target_type"`
	TargetID   *string `json:"target_id"`
	State      *string `json:"state"`
	Silenced   *string `json:"silenced"`
}

// apiNotification is one of the viewer's notification rules.
type apiNotification struct {
	ID          string     `json:"id"`
	Channel     string     `json:"channel"`
	WebhookHost *string    `json:"webhook_host"`
	Rule        *string    `json:"rule"`
	ProjectID   *string    `json:"project_id"`
	TargetType  *string    `json:"target_type"`
	TargetID    *string    `json:"target_id"`
	MinSeverity string     `json:"min_severity"`
	On          []string   `json:"on"`
	LastSentAt  *time.Time `json:"last_sent_at"`
	LastError   *string    `json:"last_error"`
	LastErrorAt *time.Time `json:"last_error_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// apiNotificationTest is how a test of a rule went.
type apiNotificationTest struct {
	Status string  `json:"status"`
	Error  *string `json:"error"`
}

// str returns what p points to, or "".
func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// alertFilter is the table's filters: each set one narrows it.
type alertFilter struct {
	severity, projectID, rule, targetType, state string
	// silenced is hide, the default, only or show.
	silenced string
}

// silencedModes are the modes of the silenced filter, the default first.
var silencedModes = []string{"hide", "show", "only"}

// filterOf returns the filter of a query, or of a saved view's fields, with
// what isn't one of the known values dropped.
func filterOf(get func(string) string) alertFilter {
	known := func(name string, values []string) string {
		if v := get(name); slices.Contains(values, v) {
			return v
		}
		return ""
	}
	f := alertFilter{
		severity: known("severity", alertSeverities), rule: known("rule", alertRules),
		targetType: known("target_type", alertTargetTypes), state: known("state", alertStates),
		silenced: known("silenced", silencedModes),
	}
	if id := get("project_id"); len(id) <= 100 {
		f.projectID = id
	}
	if f.silenced == "" {
		f.silenced = "hide"
	}
	return f
}

// viewFilter returns the filter that a saved view holds.
func viewFilter(v apiAlertView) alertFilter {
	fields := map[string]string{"severity": str(v.Severity), "project_id": str(v.ProjectID), "rule": str(v.Rule),
		"target_type": str(v.TargetType), "state": str(v.State), "silenced": str(v.Silenced)}
	return filterOf(func(name string) string { return fields[name] })
}

// query returns the filter as the API's query, with the API's names.
func (f alertFilter) query() url.Values {
	q := url.Values{}
	for name, v := range map[string]string{"severity": f.severity, "project_id": f.projectID, "rule": f.rule,
		"target_type": f.targetType, "state": f.state, "silenced": f.silenced} {
		if v != "" {
			q.Set(name, v)
		}
	}
	return q
}

// set reports whether any filter but the default silenced one is set.
func (f alertFilter) set() bool {
	return f.severity != "" || f.projectID != "" || f.rule != "" || f.targetType != "" || f.state != "" ||
		f.silenced != "hide"
}

// withQuery returns path with the filter as its query.
func (f alertFilter) withQuery(path string) string {
	if q := f.query().Encode(); q != "" {
		return path + "?" + q
	}
	return path
}

// alerts returns the alerts that f selects, of the last day: those that are
// pending or firing, and those that resolved since.
func (c *apiClient) alerts(f alertFilter, now time.Time) ([]apiAlert, error) {
	q := f.query()
	q.Set("since", now.Add(-alertsDay).UTC().Format(time.RFC3339))
	return listAll[apiAlert](c, "/alerts?"+q.Encode())
}

// alertCount returns how many alerts are firing that none of the viewer's
// silences matches, of the project with projectID, or of every project that
// they see for "", up to maxCount and whether there are more, and the
// highest of their severities.
func (c *apiClient) alertCount(projectID string) (int, bool, string, error) {
	var page apiPage[apiAlert]
	q := url.Values{"state": {"firing"}, "silenced": {"hide"}, "limit": {strconv.Itoa(maxCount)}}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	if err := c.call(http.MethodGet, "/alerts?"+q.Encode(), nil, &page); err != nil {
		return 0, false, "", err
	}
	severity := ""
	for _, a := range page.Items {
		if a.Severity == "critical" || severity == "" {
			severity = a.Severity
		}
	}
	return len(page.Items), page.NextCursor != nil && *page.NextCursor != "", severity, nil
}

func (c *apiClient) alert(id string) (apiAlertDetail, error) {
	var d apiAlertDetail
	err := c.call(http.MethodGet, "/alerts/"+url.PathEscape(id), nil, &d)
	return d, err
}

func (c *apiClient) alertView() (apiAlertView, error) {
	var v apiAlertView
	err := c.call(http.MethodGet, "/me/alert-view", nil, &v)
	return v, err
}

func (c *apiClient) setAlertView(f alertFilter) error {
	body := map[string]string{}
	for name, v := range f.query() {
		body[name] = v[0]
	}
	if f.silenced == "hide" {
		// The default, which the view needn't keep.
		delete(body, "silenced")
	}
	return c.call(http.MethodPut, "/me/alert-view", body, nil)
}

func (c *apiClient) silences() ([]apiSilence, error) {
	return listAll[apiSilence](c, "/me/alert-silences")
}

func (c *apiClient) createSilence(body map[string]any) (apiSilence, error) {
	var s apiSilence
	err := c.call(http.MethodPost, "/me/alert-silences", body, &s)
	return s, err
}

func (c *apiClient) updateSilence(id string, body map[string]any) error {
	return c.call(http.MethodPatch, "/me/alert-silences/"+url.PathEscape(id), body, nil)
}

func (c *apiClient) deleteSilence(id string) error {
	return c.call(http.MethodDelete, "/me/alert-silences/"+url.PathEscape(id), nil, nil)
}

func (c *apiClient) thresholds() ([]apiThreshold, error) {
	return listAll[apiThreshold](c, "/me/alert-thresholds")
}

func (c *apiClient) setThreshold(body map[string]any) (apiThreshold, error) {
	var t apiThreshold
	err := c.call(http.MethodPost, "/me/alert-thresholds", body, &t)
	return t, err
}

func (c *apiClient) deleteThreshold(id string) error {
	return c.call(http.MethodDelete, "/me/alert-thresholds/"+url.PathEscape(id), nil, nil)
}

func (c *apiClient) notifications() ([]apiNotification, error) {
	return listAll[apiNotification](c, "/me/alert-notifications")
}

func (c *apiClient) createNotification(body map[string]any) (apiNotification, error) {
	var n apiNotification
	err := c.call(http.MethodPost, "/me/alert-notifications", body, &n)
	return n, err
}

func (c *apiClient) deleteNotification(id string) error {
	return c.call(http.MethodDelete, "/me/alert-notifications/"+url.PathEscape(id), nil, nil)
}

func (c *apiClient) testNotification(id string) (apiNotificationTest, error) {
	var t apiNotificationTest
	err := c.call(http.MethodPost, "/me/alert-notifications/"+url.PathEscape(id)+"/test", nil, &t)
	return t, err
}

// sortAlerts orders the table's alerts: firing first, the latest to fire
// first, then pending ones, the latest first, then resolved ones, the most
// recently resolved first.
func sortAlerts(as []apiAlert) {
	rank := map[string]int{"firing": 0, "pending": 1, "resolved": 2}
	at := func(a apiAlert) time.Time {
		switch {
		case a.State == "resolved" && a.ResolvedAt != nil:
			return *a.ResolvedAt
		case a.FiredAt != nil:
			return *a.FiredAt
		}
		return a.StartedAt
	}
	slices.SortStableFunc(as, func(a, b apiAlert) int {
		if c := cmp.Compare(rank[a.State], rank[b.State]); c != 0 {
			return c
		}
		return at(b).Compare(at(a))
	})
}

// alertRow is an alert as the table shows it: with its project's name, its
// project's Alerts page and its target's page, if the viewer may open them.
type alertRow struct {
	apiAlert
	project                 string
	projectHref, targetHref string
}

// alertSince returns when the alert's state began: when it resolved, fired
// or started.
func (a alertRow) since() time.Time {
	switch {
	case a.State == "resolved" && a.ResolvedAt != nil:
		return *a.ResolvedAt
	case a.FiredAt != nil:
		return *a.FiredAt
	}
	return a.StartedAt
}

// severityStatus returns how the alert's severity shows.
func severityStatus(severity string) (status, string) {
	if severity == "critical" {
		return statusFailed, "Critical"
	}
	return statusWarning, "Warning"
}

// stateStatus returns how the alert's state shows.
func stateStatus(state string) (status, string) {
	switch state {
	case "firing":
		return statusFailed, "Firing"
	case "pending":
		return statusPending, "Pending"
	}
	return statusSuccess, "Resolved"
}

// path returns the alert's page.
func (a apiAlert) path() string { return alertsPagePrefix + url.PathEscape(a.ID) }

// silencePath returns where its silence menu posts.
func (a apiAlert) silencePath() string { return a.path() + "/silence" }

// targetLabel says what the alert's target is, such as "Service shop_web".
func (a apiAlert) targetLabel() string {
	kinds := map[string]string{"server": "Server", "node": "Node", "cluster": "Cluster", "service": "Service",
		"workload": "Workload", "worker": "Worker", "playbook_run": "Run of", "deployment": "Deployment of",
		"check": "Check", "note": "Note", "job": "Job"}
	kind := cmp.Or(kinds[a.Target.Type], a.Target.Type)
	if a.Target.Name == "" {
		return kind
	}
	return kind + " " + a.Target.Name
}

// targetHref returns the page of the alert's target in the project, or ""
// when it has none: a server's, a worker's, a service's drawer, a
// workload's, a run's, a deployment's, the cluster's for a node and the
// cluster, a custom check's row of the project's Checks tab (UI-43), a
// note's page, of the project's notes or of the platform's (UI-41), or a
// job's, whose job_not_started it is (UI-52).
func targetHref(a apiAlert) string {
	p := "/projects/" + url.PathEscape(a.ProjectID)
	id := url.PathEscape(a.Target.ID)
	if a.ProjectID == "" {
		// A platform alert, a platform note's reminder_due (NOTE-02).
		if a.Target.Type == "note" {
			return adminNotesPath + "/" + id
		}
		return ""
	}
	switch a.Target.Type {
	case "note":
		return p + "/notes/" + id
	case "server":
		return p + "/servers/" + id
	case "worker":
		return p + "/workers/" + id
	case "service":
		return p + "/services/" + id
	case "node", "cluster":
		return p + "/cluster"
	case "playbook_run":
		return p + "/runs/" + id
	case "deployment":
		return p + "/deployments/" + id
	case "check":
		return p + "/alerts/checks#check-" + id
	case "job":
		return p + "/jobs/" + id
	case "workload":
		ns, rest, ok := strings.Cut(a.Target.ID, "/")
		kind, name, ok2 := strings.Cut(rest, "/")
		if !ok || !ok2 {
			return ""
		}
		return p + "/cluster/namespaces/" + url.PathEscape(ns) + "/workloads/" + url.PathEscape(kind) + "/" +
			url.PathEscape(name)
	}
	return ""
}

// rowsOf returns the table's rows of the alerts, in the table's order, with
// the names of the projects that the viewer sees: an alert of a project
// that they don't see, a deleted one's, which an admin reads, shows its
// ID, and no link to its target. A platform alert, of no project, such as a
// platform note's reminder_due (NOTE-02), shows Platform, and links its
// target.
func rowsOf(as []apiAlert, projects []apiProject) []alertRow {
	names := map[string]string{}
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	sortAlerts(as)
	rows := make([]alertRow, len(as))
	for i, a := range as {
		rows[i] = alertRow{apiAlert: a, project: cmp.Or(names[a.ProjectID], a.ProjectID)}
		if a.ProjectID == "" {
			rows[i].project, rows[i].targetHref = "Platform", targetHref(a)
			continue
		}
		if _, ok := names[a.ProjectID]; ok {
			rows[i].projectHref = projectAlertsPath(a.ProjectID)
			rows[i].targetHref = targetHref(a)
		}
	}
	return rows
}

// alertsView is the alerts page, or a project's Alerts page (UI-44): its
// rows, filters, and the projects that the project filter lists.
type alertsView struct {
	rows     []alertRow
	filter   alertFilter
	projects []apiProject
	// project is the project whose Alerts page it is, or nil on the home
	// page. Its table has no Project column, and its filters no Project.
	project *apiProject
	// isAdmin says that the table has every project's alerts.
	isAdmin bool
	// next is the page that a silence menu's form goes back to.
	next   string
	loaded time.Time
}

// stream returns the path of the live page's stream, with the filters.
func (v alertsView) stream() string {
	if v.project != nil {
		return v.filter.withQuery(v.project.alertsPath() + "/events")
	}
	return v.filter.withQuery(alertsStreamPath)
}

// table returns the path of the table's region, with the filters.
func (v alertsView) table() string {
	if v.project != nil {
		return v.filter.withQuery(v.project.alertsPath() + "/table")
	}
	return v.filter.withQuery(alertsTablePath)
}

// cols returns the class of the table's rows: their columns.
func (v alertsView) cols() string {
	if v.project != nil {
		return "alert-cols alert-cols-project"
	}
	return "alert-cols"
}

// filterFields returns the filters' selects.
func (v alertsView) filterFields() []selectField {
	opts := func(values []string, labels map[string]string) []selectOption {
		out := []selectOption{{value: "", label: "Any"}}
		for _, val := range values {
			out = append(out, selectOption{value: val, label: cmp.Or(labels[val], val)})
		}
		return out
	}
	projects := []selectOption{{value: "", label: "Any"}}
	for _, p := range v.projects {
		projects = append(projects, selectOption{value: p.ID, label: p.Name})
	}
	fields := []selectField{
		{id: "filter-severity", name: "severity", label: "Severity", value: v.filter.severity,
			options: opts(alertSeverities, map[string]string{"critical": "Critical", "warning": "Warning"})},
		{id: "filter-project", name: "project_id", label: "Project", value: v.filter.projectID, options: projects},
		{id: "filter-rule", name: "rule", label: "Rule", value: v.filter.rule, options: opts(alertRules, nil)},
		{id: "filter-target", name: "target_type", label: "Target", value: v.filter.targetType,
			options: opts(alertTargetTypes, map[string]string{"playbook_run": "run"})},
		{id: "filter-state", name: "state", label: "State", value: v.filter.state,
			options: opts(alertStates, map[string]string{"firing": "Firing", "pending": "Pending", "resolved": "Resolved"})},
		{id: "filter-silenced", name: "silenced", label: "Silenced alerts", value: v.filter.silenced,
			options: []selectOption{{value: "hide", label: "Hide"}, {value: "show", label: "Show, marked"},
				{value: "only", label: "Only them"}}},
	}
	if v.project != nil {
		// The page is the project's.
		fields = slices.Delete(fields, 1, 2)
	}
	return fields
}

// empty says why the table is empty.
func (v alertsView) empty() string {
	switch {
	case v.filter.set():
		return "No alert of the last day matches the filters."
	case v.project != nil:
		return "Nothing needs attention in this project: no alert fired in the last day."
	}
	return "Nothing needs attention: no alert fired in the last day."
}

// homeFilter returns the filter of the alerts page: the query's, when it has
// one, or else the viewer's saved view.
func (s *server) homeFilter(r *http.Request, v *viewer) alertFilter {
	if r.URL.RawQuery != "" {
		return filterOf(r.URL.Query().Get)
	}
	view, err := v.api.alertView()
	if err != nil {
		s.log.Warn("can't read the saved alert filters", "error", err.Error())
		return filterOf(func(string) string { return "" })
	}
	return viewFilter(view)
}

// loadAlerts returns the alerts page's view for the filter.
func (s *server) loadAlerts(v *viewer, f alertFilter, next string) (alertsView, error) {
	now := time.Now()
	as, err := v.api.alerts(f, now)
	if err != nil {
		return alertsView{}, err
	}
	projects, err := v.api.projects()
	if err != nil {
		return alertsView{}, err
	}
	return alertsView{rows: rowsOf(as, projects), filter: f, projects: projects, isAdmin: v.perms.IsAdmin,
		next: next, loaded: now}, nil
}

// alertsHome serves GET /alerts: the live table of the viewer's alerts,
// with the filters of the query, or else those that they saved.
func (s *server) alertsHome(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := s.homeFilter(r, v)
	view, err := s.loadAlerts(v, f, f.withQuery(alertsPath))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, "Alerts")
	p.live = true
	s.render(w, r, http.StatusOK, alertsPage(p, view))
}

// alertsTable serves GET /alerts/table: the table's region, with the
// filters of the query, which a change gets again, with the navigation's
// count.
func (s *server) alertsTable(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := filterOf(r.URL.Query().Get)
	view, err := s.loadAlerts(v, f, f.withQuery(alertsPath))
	if err != nil {
		a, status := s.failure(r, err)
		s.render(w, r, status, alertsFailed(a))
		return
	}
	count := s.navCount(v, "")
	s.render(w, r, http.StatusOK, templ.Join(alertsTable(view), navCountOOB(count)))
}

// alertsEvents serves GET /alerts/events: the live page's stream, whose
// every alert change of the filters, and change of the viewer's silences,
// makes the table load again.
func (s *server) alertsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := filterOf(r.URL.Query().Get)
	q := f.query()
	// The API's stream filters the changes, not their state's age.
	q.Del("silenced")
	path := "/alerts/stream"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	s.serveLive(w, r, v, liveFeed{path: path, fresh: true, render: func(e apiEvent) (string, templ.Component, bool) {
		if e.name != "alert" && e.name != "silences" {
			return "", nil, false
		}
		// The data says nothing that the table needs: the region loads it
		// again. An event needs some.
		return alertsChanged, templ.Raw("1"), true
	}})
}

// saveAlertView serves POST /alerts/view: it saves the filters that the
// form posts as the viewer's view, which the alerts page restores, and goes
// back to the alerts.
func (s *server) saveAlertView(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := filterOf(form.Get)
	if form.Get("clear") != "" {
		f = filterOf(func(string) string { return "" })
	}
	if err := v.api.setAlertView(f); err != nil {
		a, _ := s.failure(r, err)
		s.setFlash(w, a)
	}
	http.Redirect(w, r, alertsPath, http.StatusSeeOther)
}

// alertID returns the alert's ID of the request's path.
func alertID(r *http.Request) string { return r.PathValue("alert_id") }

// alertDetailView is an alert's page.
type alertDetailView struct {
	alertRow
	history  []apiAlertHistoryEntry
	silences []apiSilence
	// threshold is the viewer's threshold that applies to it, or nil, and
	// hidden whether it hides the alert from them (ALR-05).
	threshold *apiThreshold
	hidden    bool
	next      string
}

// thresholdPath returns the path of the alert's threshold form.
func (v alertDetailView) thresholdPath() string { return v.path() + "/threshold" }

// thresholdMenu reports whether the page has the menu that sets the
// viewer's threshold of the alert's rule on its target.
func (v alertDetailView) thresholdMenu() bool { return thresholdTarget(v.apiAlert) }

// alertPage serves GET /alerts/{alert_id}: the alert, with its history, a
// link to its target, and the viewer's silences that match it.
func (s *server) alertPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	d, err := v.api.alert(alertID(r))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	projects, err := v.api.projects()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	row := rowsOf([]apiAlert{d.apiAlert}, projects)[0]
	view := alertDetailView{alertRow: row, history: d.History, silences: d.Silences, threshold: d.Threshold, hidden: d.Hidden,
		next: d.path()}
	s.render(w, r, http.StatusOK, alertDetailPage(s.newPage(r, v, d.Summary), view))
}

// silenceChoices are the silence menu's choices: how long the silence
// lasts.
var silenceChoices = []radioChoice{
	{value: "1h", label: "For an hour"},
	{value: "8h", label: "For 8 hours"},
	{value: "1d", label: "For a day"},
	{value: "7d", label: "For a week"},
	{value: "until_resolved", label: "Until it resolves", hint: "It ends by itself once this alert resolves."},
	{value: "always", label: "Always", hint: "This rule on this target, until you end the silence."},
}

// silenceDurations are the choices' durations.
var silenceDurations = map[string]time.Duration{"1h": time.Hour, "8h": 8 * time.Hour, "1d": 24 * time.Hour,
	"7d": 7 * 24 * time.Hour}

// silenceAlert serves POST /alerts/{alert_id}/silence: it silences the
// alert for the viewer, as the menu's choice says, with its comment, and
// goes back to the page that the form names.
func (s *server) silenceAlert(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	next := safeNext(form.Get("next"), alertsPath)
	body := map[string]any{"alert_id": alertID(r)}
	if c := strings.TrimSpace(form.Get("comment")); c != "" {
		body["comment"] = c
	}
	choice := form.Get("for")
	label := ""
	switch {
	case silenceDurations[choice] > 0:
		body["expires_at"] = time.Now().Add(silenceDurations[choice]).UTC().Format(time.RFC3339)
		label = strings.ToLower(choiceLabel(choice))
	case choice == "until_resolved":
		body["until_resolved"] = true
		label = "until it resolves"
	case choice == "always":
		label = "always"
	default:
		s.setFlash(w, alert{kind: noticeError, title: "Not silenced.", message: "Choose how long to silence the alert."})
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if _, err := v.api.createSilence(body); err != nil {
		a, _ := s.failure(r, err)
		a.title = "Not silenced."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Silenced " + label + ".",
			message: "For you alone: everyone else still sees it. Settings → Alerts lists your silences."})
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// choiceLabel returns the label of the silence menu's choice.
func choiceLabel(value string) string {
	for _, c := range silenceChoices {
		if c.value == value {
			return c.label
		}
	}
	return value
}

// safeNext returns next when it's a path of this site, or else def.
func safeNext(next, def string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return def
	}
	return next
}

// navCount is the navigation's count of the viewer's firing alerts that
// none of their silences matches.
type navCount struct {
	n    int
	more bool
	// severity is the highest of theirs, which colors it.
	severity string
}

// label returns the count as the navigation shows it.
func (c navCount) label() string {
	if c.more {
		return strconv.Itoa(maxCount) + "+"
	}
	return strconv.Itoa(c.n)
}

// sr says it for screen readers.
func (c navCount) sr() string {
	if c.n == 1 && !c.more {
		return "1 alert firing"
	}
	return c.label() + " alerts firing"
}

// status returns the count's status: its highest severity's.
func (c navCount) status() status {
	s, _ := severityStatus(c.severity)
	return s
}

// navCount returns the viewer's count, of the project with projectID, or of
// every project that they see for "", or none when it can't be read: the
// navigation does without it.
func (s *server) navCount(v *viewer, projectID string) navCount {
	n, more, severity, err := v.api.alertCount(projectID)
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't count the firing alerts", "error", err.Error())
		}
		return navCount{}
	}
	return navCount{n: n, more: more, severity: severity}
}

// settingsAlertsView is Settings → Alerts: the viewer's silences,
// thresholds (ALR-05) and notification rules, with the forms that set a
// threshold and add a rule.
type settingsAlertsView struct {
	silences      []apiSilence
	thresholds    []apiThreshold
	rules         []apiNotification
	projects      map[string]string
	form          notificationForm
	thresholdForm thresholdForm
}

// silenceMatchers says what a silence matches, such as "cpu on server
// 01a…", for the viewer.
func (v settingsAlertsView) silenceMatchers(sil apiSilence) string {
	return matchersText(v.projects, str(sil.Rule), str(sil.ProjectID), str(sil.TargetType), str(sil.TargetID),
		str(sil.Severity))
}

// ruleMatchers says what a notification rule matches, such as "every
// alert in Lab, critical only".
func (v settingsAlertsView) ruleMatchers(n apiNotification) string {
	text := matchersText(v.projects, str(n.Rule), str(n.ProjectID), str(n.TargetType), str(n.TargetID), "")
	if n.MinSeverity == "critical" {
		text += ", critical only"
	}
	return text
}

// matchersText says what matchers match, in words.
func matchersText(projects map[string]string, rule, projectID, targetType, targetID, severity string) string {
	var parts []string
	if severity != "" {
		parts = append(parts, severity)
	}
	if rule != "" {
		parts = append(parts, rule)
	}
	if targetType != "" || targetID != "" {
		parts = append(parts, strings.TrimSpace("on "+targetType+" "+targetID))
	}
	if projectID != "" {
		parts = append(parts, "in "+cmp.Or(projects[projectID], projectID))
	}
	if len(parts) == 0 {
		return "Every alert"
	}
	return strings.Join(parts, " ")
}

// silenceEnds says when a silence ends.
func silenceEnds(sil apiSilence) string {
	switch {
	case sil.ExpiresAt != nil:
		return formatTime(*sil.ExpiresAt) + " UTC"
	case sil.UntilAlertID != nil:
		return "When its alert resolves"
	}
	return "Never"
}

// notificationForm is the form that adds a notification rule.
type notificationForm struct {
	channel, projectID, rule, minSeverity string
	onFired, onResolved                   bool
	err                                   string
	// noEmail says that the master can't send email, so that the form
	// offers only a webhook.
	noEmail bool
}

// channelField returns the form's channel choice.
func (f notificationForm) channelField() radioField {
	email := radioChoice{value: "email", label: "By email", hint: "To your address, from the master's outbox. Up to 10 changes a minute come one email each; more come in one email."}
	webhook := radioChoice{value: "webhook", label: "To a webhook", hint: "A POST of JSON {change, alert, text} for each change, such as to a Slack or Mattermost incoming webhook."}
	field := radioField{id: "rule-channel", name: "channel", label: "Send", value: cmp.Or(f.channel, email.value),
		choices: []radioChoice{email, webhook}}
	if f.noEmail {
		field.value, field.choices = webhook.value, []radioChoice{webhook}
	}
	return field
}

// urlField returns the form's webhook URL.
func (f notificationForm) urlField() formField {
	return formField{id: "rule-url", name: "webhook_url", label: "Webhook URL (for a webhook)", kind: "password",
		autocomplete: "off", verbatim: true, value: "",
		hint: "http:// or https://. It's stored encrypted, since it can hold a token, and only its host is shown."}
}

// severityField returns the form's minimum severity.
func (f notificationForm) severityField() selectField {
	return selectField{id: "rule-severity", name: "min_severity", label: "Severity", value: cmp.Or(f.minSeverity, "warning"),
		options: []selectOption{{value: "warning", label: "Warning and critical"}, {value: "critical", label: "Critical only"}}}
}

// ruleField returns the form's rule matcher.
func (f notificationForm) ruleField() selectField {
	opts := []selectOption{{value: "", label: "Any rule"}}
	for _, r := range alertRules {
		opts = append(opts, selectOption{value: r, label: r})
	}
	return selectField{id: "rule-rule", name: "rule", label: "Rule", value: f.rule, options: opts}
}

// projectField returns the form's project matcher, of the projects.
func (f notificationForm) projectField(projects []apiProject) selectField {
	opts := []selectOption{{value: "", label: "Any project that you may read"}}
	for _, p := range projects {
		opts = append(opts, selectOption{value: p.ID, label: p.Name})
	}
	return selectField{id: "rule-project", name: "project_id", label: "Project", value: f.projectID, options: opts}
}

// settingsAlertsPage serves GET /settings/alerts.
func (s *server) settingsAlertsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.renderSettingsAlerts(w, r, v, http.StatusOK, notificationForm{onFired: true, onResolved: true}, thresholdForm{})
}

// renderSettingsAlerts renders Settings → Alerts with the forms.
func (s *server) renderSettingsAlerts(w http.ResponseWriter, r *http.Request, v *viewer, status int, form notificationForm,
	tf thresholdForm) {
	silences, err := v.api.silences()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	thresholds, err := v.api.thresholds()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	rules, err := v.api.notifications()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	projects, err := v.api.projects()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	names := map[string]string{}
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	form.noEmail = s.emailOff(r)
	view := settingsAlertsView{silences: silences, thresholds: sortedThresholds(thresholds), rules: rules, projects: names,
		form: form, thresholdForm: tf}
	s.render(w, r, status, settingsAlertsPage(s.newPage(r, v, "Alert settings"), view, projects))
}

// endSilence serves POST /settings/alerts/silences/{silence_id}/end: it
// deletes the viewer's silence, and goes back to the page that the form
// names.
func (s *server) endSilence(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	next := safeNext(form.Get("next"), settingsAlerts)
	if err := v.api.deleteSilence(r.PathValue("silence_id")); err != nil {
		a, _ := s.failure(r, err)
		a.title = "The silence didn't end."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Silence ended.",
			message: "The alerts that it silenced come back to you, if they still fire."})
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// extendSilence serves POST /settings/alerts/silences/{silence_id}: it
// changes the silence's end, as the form's choice says.
func (s *server) extendSilence(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	switch choice := form.Get("for"); {
	case silenceDurations[choice] > 0:
		body["expires_at"] = time.Now().Add(silenceDurations[choice]).UTC().Format(time.RFC3339)
	case choice == "always":
		body["always"] = true
	default:
		s.setFlash(w, alert{kind: noticeError, title: "Not changed.", message: "Choose when the silence ends."})
		http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
		return
	}
	if err := v.api.updateSilence(r.PathValue("silence_id"), body); err != nil {
		a, _ := s.failure(r, err)
		a.title = "Not changed."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Silence changed."})
	}
	http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
}

// addNotification serves POST /settings/alerts/rules: it creates a
// notification rule of the viewer's, or shows the form again with why not.
func (s *server) addNotification(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := notificationForm{channel: form.Get("channel"), projectID: form.Get("project_id"), rule: form.Get("rule"),
		minSeverity: form.Get("min_severity"), onFired: form.Get("on_fired") != "", onResolved: form.Get("on_resolved") != ""}
	body := map[string]any{"channel": f.channel, "min_severity": cmp.Or(f.minSeverity, "warning")}
	if f.channel == "webhook" {
		body["webhook_url"] = strings.TrimSpace(form.Get("webhook_url"))
	}
	if f.projectID != "" {
		body["project_id"] = f.projectID
	}
	if f.rule != "" {
		body["rule"] = f.rule
	}
	var on []string
	if f.onFired {
		on = append(on, "fired")
	}
	if f.onResolved {
		on = append(on, "resolved")
	}
	if len(on) == 0 {
		f.err = "Choose when to send: when an alert fires, when it resolves, or both."
		s.renderSettingsAlerts(w, r, v, http.StatusUnprocessableEntity, f, thresholdForm{})
		return
	}
	body["on"] = on
	n, err := v.api.createNotification(body)
	if err != nil {
		if statusOf(err) == http.StatusUnprocessableEntity || statusOf(err) == http.StatusConflict ||
			statusOf(err) == http.StatusNotFound {
			a, _ := s.failure(r, err)
			f.err = cmp.Or(a.message, a.title)
			s.renderSettingsAlerts(w, r, v, statusOf(err), f, thresholdForm{})
			return
		}
		s.failPage(w, r, v, err)
		return
	}
	what := "by email"
	if n.Channel == "webhook" {
		what = "to " + str(n.WebhookHost)
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Notification rule added.",
		message: "It sends the alerts that it matches " + what + ". Test sends a message now."})
	http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
}

// testNotification serves POST /settings/alerts/rules/{rule_id}/test: it
// sends the rule's test message, and says how it went.
func (s *server) testNotification(w http.ResponseWriter, r *http.Request, v *viewer) {
	res, err := v.api.testNotification(r.PathValue("rule_id"))
	switch {
	case err != nil:
		a, _ := s.failure(r, err)
		a.title = "The test didn't run."
		s.setFlash(w, a)
	case res.Status == "queued":
		s.setFlash(w, alert{kind: noticeSuccess, title: "Test email sent.",
			message: "It's in the outbox: it should reach your inbox within a minute."})
	case res.Status == "sent":
		s.setFlash(w, alert{kind: noticeSuccess, title: "Test sent.", message: "The webhook answered with 2xx."})
	default:
		s.setFlash(w, alert{kind: noticeError, title: "The test failed.", message: fmt.Sprintf("The webhook: %s.",
			strings.TrimSuffix(str(res.Error), "."))})
	}
	http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
}

// deleteNotification serves POST /settings/alerts/rules/{rule_id}/delete.
func (s *server) deleteNotification(w http.ResponseWriter, r *http.Request, v *viewer) {
	if err := v.api.deleteNotification(r.PathValue("rule_id")); err != nil {
		a, _ := s.failure(r, err)
		a.title = "Not deleted."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Notification rule deleted."})
	}
	http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
}

// valueText shows a history entry's figure, or "—".
func valueText(v *float64) string {
	if v == nil {
		return "—"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// silencePath returns the path that changes the viewer's silence, and
// silenceEndPath the one that ends it.
func silencePath(id string) string    { return settingsAlerts + "/silences/" + url.PathEscape(id) }
func silenceEndPath(id string) string { return silencePath(id) + "/end" }

// rulePath returns the path of the viewer's notification rule.
func rulePath(id string) string { return settingsAlerts + "/rules/" + url.PathEscape(id) }
