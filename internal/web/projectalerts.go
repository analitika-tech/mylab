package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// A project's alerts (UI-44, DESIGN §13): its Alerts page, the alerts page's
// live table of the project's alerts alone, which its navigation counts;
// the alerts of a target, on its own page; and the overview's summary. All
// of them need alerts.read in the project.

// alertsNotAllowed is the 403 page's message of a project's Alerts page.
const alertsNotAllowed = "Seeing a project's alerts requires the permission alerts.read."

// projectAlertsPath returns the path of the Alerts page of the project with
// id.
func projectAlertsPath(id string) string { return projectPath(id) + "/alerts" }

func (p apiProject) alertsPath() string { return projectAlertsPath(p.ID) }

// projectFilter returns the filter of the project's Alerts page: the
// query's, without a project, which the page is.
func projectFilter(r *http.Request) alertFilter {
	f := filterOf(r.URL.Query().Get)
	f.projectID = ""
	return f
}

// loadProjectAlerts returns the project's Alerts page's view for the filter.
func (s *server) loadProjectAlerts(v *viewer, proj apiProject, f alertFilter) (alertsView, error) {
	now := time.Now()
	in := f
	in.projectID = proj.ID
	as, err := v.api.alerts(in, now)
	if err != nil {
		return alertsView{}, err
	}
	return alertsView{rows: rowsOf(as, []apiProject{proj}), filter: f, project: &proj,
		next: f.withQuery(proj.alertsPath()), loaded: now}, nil
}

// projectAlerts serves GET /projects/{id}/alerts: the live table of the
// project's alerts, firing, then pending, then what resolved in the last
// day, with the alerts page's filters but Project, which the query holds,
// and the alerts page's silence menus.
func (s *server) projectAlerts(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("alerts.read") {
		s.notAllowed(w, r, v, alertsNotAllowed)
		return
	}
	view, err := s.loadProjectAlerts(v, proj, projectFilter(r))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, "Alerts")
	p.live = true
	s.render(w, r, http.StatusOK, projectAlertsPage(p, view))
}

// projectAlertsTable serves GET /projects/{id}/alerts/table: the table's
// region, which a change gets again, with the navigation's count of the
// project.
func (s *server) projectAlertsTable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	view, err := s.loadProjectAlerts(v, proj, projectFilter(r))
	if err != nil {
		a, status := s.failure(r, err)
		s.render(w, r, status, alertsFailed(a))
		return
	}
	count := s.navCount(v, proj.ID)
	s.render(w, r, http.StatusOK, templ.Join(alertsTable(view), navCountOOB(count)))
}

// projectAlertsEvents serves GET /projects/{id}/alerts/events: the stream
// of the project's alerts' changes, and of the viewer's silences', each of
// which makes the table load again.
func (s *server) projectAlertsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := filterOf(r.URL.Query().Get)
	q := f.query()
	q.Del("silenced")
	q.Set("project_id", r.PathValue("id"))
	s.serveLive(w, r, v, liveFeed{path: "/alerts/stream?" + q.Encode(), fresh: true,
		render: func(e apiEvent) (string, templ.Component, bool) {
			if e.name != "alert" && e.name != "silences" {
				return "", nil, false
			}
			return alertsChanged, templ.Raw("1"), true
		}})
}

// alertTarget is what alerts are about: a target's type and ID, as the API
// names them.
type alertTarget struct{ typ, id string }

// targetAlertsView is the alerts of a target, on its page: those that are
// pending or firing now, firing first.
type targetAlertsView struct {
	rows []alertRow
	// all is the project's Alerts page, and next the page that a silence
	// menu goes back to: the target's.
	all, next string
	// inDrawer says that it's in a drawer, as a service's.
	inDrawer bool
}

// activeAlerts returns the alerts of the project about the target that
// are pending or firing now, those that the viewer silenced too.
func (c *apiClient) activeAlerts(projectID string, t alertTarget) ([]apiAlert, error) {
	q := url.Values{"project_id": {projectID}, "target_type": {t.typ}, "target_id": {t.id}, "silenced": {"show"},
		"since": {time.Now().UTC().Format(time.RFC3339)}}
	as, err := listAll[apiAlert](c, "/alerts?"+q.Encode())
	if err != nil {
		return nil, err
	}
	active := as[:0]
	for _, a := range as {
		if a.State != "resolved" {
			active = append(active, a)
		}
	}
	return active, nil
}

// targetAlerts returns the view of the alerts about the targets, on the
// page at r, or nil when the viewer may not read the project's alerts, or
// none is pending or firing. One that can't be read is left out: the page
// does without it.
func (s *server) targetAlerts(r *http.Request, v *viewer, proj apiProject, targets ...alertTarget) *targetAlertsView {
	if !v.perms.canInProject("alerts.read") {
		return nil
	}
	var as []apiAlert
	for _, t := range targets {
		if t.id == "" {
			continue
		}
		got, err := v.api.activeAlerts(proj.ID, t)
		if err != nil {
			if !isUnauthenticated(err) {
				s.log.Warn("can't read a target's alerts", "target_type", t.typ, "target_id", t.id, "error", err.Error())
			}
			return nil
		}
		as = append(as, got...)
	}
	if len(as) == 0 {
		return nil
	}
	return &targetAlertsView{rows: rowsOf(as, []apiProject{proj}), all: proj.alertsPath(), next: r.URL.RequestURI()}
}

// alertSummary is the summary of the alerts that are firing or pending,
// which none of the viewer's silences matches: a project's, on its
// overview (UI-44), or those of every project that the viewer may read, on
// the home page (UI-45), which the platform's Alerts link counts too.
type alertSummary struct {
	firing, critical, warning, pending int
	href                               string
}

// loadAlertSummary returns the summary of the alerts of the project with
// projectID, or of every project that the viewer may read for "", whose
// link goes to href, or nil when none is firing or pending, or they can't
// be read: the page does without it.
func (s *server) loadAlertSummary(v *viewer, projectID, href string) *alertSummary {
	q := url.Values{"silenced": {"hide"}, "since": {time.Now().UTC().Format(time.RFC3339)}}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	as, err := listAll[apiAlert](v.api, "/alerts?"+q.Encode())
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't read the alerts", "project_id", projectID, "error", err.Error())
		}
		return nil
	}
	sum := alertSummary{href: href}
	for _, a := range as {
		switch {
		case a.State == "pending":
			sum.pending++
		case a.State != "firing":
		case a.Severity == "critical":
			sum.firing++
			sum.critical++
		default:
			sum.firing++
			sum.warning++
		}
	}
	if sum.firing+sum.pending == 0 {
		return nil
	}
	return &sum
}

// firingText says how many alerts fire, by severity, such as "2 firing: 1
// critical, 1 warning".
func (s alertSummary) firingText() string {
	var parts []string
	if s.critical > 0 {
		parts = append(parts, fmt.Sprintf("%d critical", s.critical))
	}
	if s.warning > 0 {
		parts = append(parts, fmt.Sprintf("%d warning", s.warning))
	}
	return fmt.Sprintf("%d firing: %s", s.firing, strings.Join(parts, ", "))
}

// firingStatus returns how the firing alerts show: as their highest
// severity.
func (s alertSummary) firingStatus() status {
	severity := "warning"
	if s.critical > 0 {
		severity = "critical"
	}
	st, _ := severityStatus(severity)
	return st
}
