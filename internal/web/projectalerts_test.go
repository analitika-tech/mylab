package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func projectAlertsURL(p *fakeProject) string { return "/projects/" + p.id + "/alerts" }

// A project's Alerts page (UI-44) is the home page's live table of the
// project's alerts alone: firing, then pending, then resolved, without a
// Project column or filter, with its navigation's count of the project's
// firing alerts. It's a 404 in a project that the viewer doesn't see, and
// the 403 page without alerts.read, whose holders alone have its link.
func TestProjectAlerts(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"owner"}})
	other := api.addProject("Other", map[string][]string{adminEmail: {"owner"}})
	now := time.Now().UTC()
	resolved := api.addAlert(lab.id, "service_down", "critical", "resolved", "shop_old", now.Add(-2*time.Hour))
	pending := api.addAlert(lab.id, "cpu", "warning", "pending", "shop_cpu", now.Add(-time.Minute))
	firing := api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", now.Add(-10*time.Minute))
	api.addAlert(other.id, "service_down", "critical", "firing", "secret_web", now)
	api.addAlert(other.id, "service_down", "critical", "firing", "secret_api", now)
	page := projectAlertsURL(lab)

	member := signedInAs(t, api, memberEmail)
	rec := member.get(page)
	checkPage(t, "GET the project's alerts", rec, http.StatusOK, "Service shop_web: 0 of 1 tasks run",
		"What needs attention in this project")
	body := rec.Body.String()
	if strings.Contains(body, "secret_web") {
		t.Error("GET the project's alerts: another project's alert")
	}
	f, p, r := strings.Index(body, `id="alert-`+firing.id+`"`), strings.Index(body, `id="alert-`+pending.id+`"`),
		strings.Index(body, `id="alert-`+resolved.id+`"`)
	if f < 0 || p < f || r < p {
		t.Errorf("GET the project's alerts: the rows' order is firing %d, pending %d, resolved %d", f, p, r)
	}
	checkHTML(t, "GET the project's alerts", rec,
		`<title>Alerts · Lab · myLab</title>`,
		// The navigation: Overview, then Alerts, current, with the
		// project's count alone, then Inventory.
		`<a href="`+page+`" class="sidenav-link" aria-current="page">`,
		`<span class="sr-only">1 alert firing</span>`,
		`<li id="alert-`+firing.id+`" class="alert-cols alert-cols-project grid`,
		`<a href="/projects/`+lab.id+`/services/svc-shop_web" class="link">Service shop_web</a>`,
		`<form method="post" action="/alerts/`+firing.id+`/silence"`,
		`<input type="hidden" name="next" value="`+page+`?silenced=hide">`,
		`sse-connect="`+page+`/events?silenced=hide"`,
		`hx-get="`+page+`/table?silenced=hide"`,
		`<form method="get" action="`+page+`"`,
		`<a href="`+page+`" class="btn btn-secondary">Clear</a>`,
		`<a href="/projects/`+lab.id+`/inventory" class="link">inventory</a>`)
	for _, unwanted := range []string{`name="project_id"`, `<span>Project</span>`, `<span class="text-label-01 md:sr-only">Project </span>`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("GET the project's alerts: the page has %s", unwanted)
		}
	}
	nav := body[strings.Index(body, `<nav aria-label="Main"`):]
	o, a, i := strings.Index(nav, `href="/projects/`+lab.id+`"`), strings.Index(nav, `href="`+page+`"`),
		strings.Index(nav, `href="/projects/`+lab.id+`/inventory"`)
	if o < 0 || a < o || i < a {
		t.Errorf("the navigation's order: Overview %d, Alerts %d, Inventory %d", o, a, i)
	}
	// The API gets the project's ID, for the table and for the count.
	var table, count bool
	for _, c := range api.callsTo("/alerts") {
		if strings.Contains(c.query, "project_id="+lab.id) {
			table = table || strings.Contains(c.query, "since=")
			count = count || strings.Contains(c.query, "state=firing")
		}
	}
	if !table || !count {
		t.Errorf("GET the project's alerts: the API got the project's table %t, its count %t", table, count)
	}

	// The filters narrow the table, from the query: a project in it is
	// the page's.
	rec = member.get(page + "?severity=warning&project_id=" + other.id)
	checkPage(t, "GET the project's warnings", rec, http.StatusOK, "shop_cpu")
	if strings.Contains(rec.Body.String(), "shop_web") || strings.Contains(rec.Body.String(), "secret") {
		t.Error("GET the project's warnings: an alert that the filters leave out")
	}
	checkHTML(t, "GET the project's warnings", rec, `<details class="filters panel" open>`)

	// The table's region, which a change gets again, replaces the
	// project's count too.
	rec = member.get(page + "/table?silenced=hide")
	checkPage(t, "GET the project's table", rec, http.StatusOK, "shop_web")
	checkHTML(t, "GET the project's table", rec, `<div id="alerts-table"`, `<span id="nav-alert-count" class="ml-auto" hx-swap-oob="true">`,
		`<span class="sr-only">1 alert firing</span>`)
	if strings.Contains(rec.Body.String(), "<html") || strings.Contains(rec.Body.String(), "secret") {
		t.Error("GET the project's table: a whole page, or another project's alert")
	}

	// The alerts page's project names link to their Alerts pages.
	checkHTML(t, "GET /alerts as the admin", signedInAs(t, api, adminEmail).get("/alerts"),
		`<a href="`+page+`" class="link">Lab</a>`, `<a href="`+projectAlertsURL(other)+`" class="link">Other</a>`)

	// Another project's page is a 404 for a member of Lab alone.
	checkPage(t, "GET another project's alerts", member.get(projectAlertsURL(other)), http.StatusNotFound)

	// Without alerts.read, the 403 page, and no link.
	lab.roles[memberEmail] = []string{"maintainer"}
	checkPage(t, "GET the project's alerts without alerts.read", member.get(page), http.StatusForbidden,
		"requires the permission alerts.read")
	if strings.Contains(member.get("/projects/"+lab.id).Body.String(), `href="`+page+`"`) {
		t.Error("the overview links to the Alerts page without alerts.read")
	}
}

// A project's Alerts page's stream relays the API's, of the project alone.
func TestProjectAlertsEvents(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"owner"}})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPath+"/alerts/stream" {
			api.ServeHTTP(w, r)
			return
		}
		if q := r.URL.Query(); q.Get("project_id") != lab.id || q.Get("silenced") != "" || q.Get("rule") != "cpu" {
			t.Errorf("the stream's query %s", r.URL.RawQuery)
		}
		startFakeStream(w)
		writeFrame(w, "id: e-1\nevent: alert\ndata: {\"change\":\"firing\",\"alert\":{}}\n\n")
		writeFrame(w, "event: closed\ndata: {\"reason\":\"session_ended\"}\n\n")
	})
	b := newBrowser(t, Config{}, h, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	events := strings.Join(streamEvents(b.getStream(projectAlertsURL(lab)+"/events?rule=cpu&silenced=hide", nil)), " | ")
	for _, want := range []string{"event: reset", "id: e-1\nevent: changed", "event: ended"} {
		if !strings.Contains(events, want) {
			t.Errorf("the stream's events %q lack %q", events, want)
		}
	}
}

// A target's page shows its alerts that are pending or firing, with their
// silence menus, which come back to it, and a link to the project's
// Alerts page: a service's drawer, a server's page, a worker's, with its
// server's, a run's and a deployment's. One without any has no section,
// and neither has one for a viewer without alerts.read.
func TestTargetAlerts(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withMonitoringLab(api)
	srv1, srv2, wk := lab.servers[0], lab.servers[1], lab.workers[0]
	run := api.addRun(lab, lab.playbooks[0], "run", runFailed)
	dep := api.addDeployment(lab, lab.stacks[0], "deploy", runFailed, wk.id)
	now := time.Now().UTC()
	about := func(a *fakeAlert, typ, id string) *fakeAlert {
		a.targetType, a.targetID = typ, id
		return a
	}
	service := about(api.addAlert(lab.id, "service_down", "critical", "firing", "hello_web", now), "service",
		"svc1hello0000000000000000")
	gone := about(api.addAlert(lab.id, "service_down", "critical", "resolved", "hello_web", now.Add(-time.Hour)), "service",
		"svc1hello0000000000000000")
	disk := about(api.addAlert(lab.id, "disk", "warning", "pending", "vm-1", now), "server", srv1.id)
	disconnected := about(api.addAlert(lab.id, "worker_disconnected", "critical", "firing", "vm-1", now), "worker", wk.id)
	runFailedAlert := about(api.addAlert(lab.id, "run_failed", "warning", "firing", "Greet", now), "playbook_run", run.id)
	depFailed := about(api.addAlert(lab.id, "deployment_failed", "critical", "firing", "hello", now), "deployment", dep.id)
	admin := signedInAs(t, api, adminEmail)

	for _, tc := range []struct {
		what, path string
		shown      []*fakeAlert
		heading    string
	}{
		{"a service's drawer", "/projects/" + lab.id + "/services/svc1hello0000000000000000", []*fakeAlert{service},
			`<h3 id="target-alerts-title" class="text-heading-compact-01">Alerts</h3>`},
		{"a server's page", serverURL(lab, srv1), []*fakeAlert{disk}, `<h2 id="target-alerts-title" class="text-heading-03">Alerts</h2>`},
		{"a worker's page", workerURL(lab, wk), []*fakeAlert{disconnected, disk}, `<h2 id="target-alerts-title"`},
		{"a run's page", runURL(lab, run.id), []*fakeAlert{runFailedAlert}, `<h2 id="target-alerts-title"`},
		{"a deployment's page", deploymentURL(lab, dep.id), []*fakeAlert{depFailed}, `<h2 id="target-alerts-title"`},
	} {
		rec := admin.get(tc.path)
		checkPage(t, tc.what, rec, http.StatusOK)
		checkHTML(t, tc.what, rec, tc.heading, `<a href="`+projectAlertsURL(lab)+`" class="link">All of the project's alerts</a>`)
		for _, a := range tc.shown {
			checkHTML(t, tc.what, rec, `<li id="target-alert-`+a.id+`"`, `<a href="/alerts/`+a.id+`" class="link block wrap-anywhere">`,
				`<form method="post" action="/alerts/`+a.id+`/silence"`)
		}
		if strings.Contains(rec.Body.String(), "target-alert-"+gone.id) {
			t.Errorf("%s: a resolved alert", tc.what)
		}
	}
	// The silence menu comes back to the target's page.
	checkHTML(t, "a server's page", admin.get(serverURL(lab, srv1)),
		`<input type="hidden" name="next" value="`+serverURL(lab, srv1)+`">`)

	// A target without alerts has no section.
	if strings.Contains(admin.get(serverURL(lab, srv2)).Body.String(), "target-alerts-title") {
		t.Error("a server without alerts has the Alerts section")
	}
	// Nor has a viewer without alerts.read.
	if strings.Contains(signedInAs(t, api, monitorEmail).get("/projects/"+lab.id+"/services/svc1hello0000000000000000").Body.String(),
		"target-alerts-title") {
		t.Error("the monitor, without alerts.read, sees a service's alerts")
	}
}

// The overview sums up the project's alerts that fire, by severity, and
// those that are pending, which none of the viewer's silences matches,
// with a link to its Alerts page; without any, it has no summary.
func TestOverviewAlertSummary(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"owner"}})
	quiet := api.addProject("Quiet", map[string][]string{memberEmail: {"owner"}})
	now := time.Now().UTC()
	api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", now)
	api.addAlert(lab.id, "cpu", "warning", "firing", "shop_cpu", now)
	api.addAlert(lab.id, "memory", "warning", "pending", "shop_mem", now)
	api.addAlert(lab.id, "service_down", "critical", "resolved", "shop_old", now.Add(-time.Hour))
	api.addAlert(quiet.id, "service_down", "critical", "resolved", "quiet_web", now.Add(-time.Hour))
	member := signedInAs(t, api, memberEmail)

	rec := member.get("/projects/" + lab.id)
	checkPage(t, "the overview", rec, http.StatusOK, "2 firing: 1 critical, 1 warning", "1 pending")
	checkHTML(t, "the overview", rec, `<h2 id="alert-summary-title"`,
		`<a href="`+projectAlertsURL(lab)+`" class="link ml-auto">View the alerts</a>`)
	if strings.Contains(member.get("/projects/"+quiet.id).Body.String(), "alert-summary-title") {
		t.Error("the overview of a project without active alerts has a summary")
	}
}

// The inventory's page says how its Attention and the alerts differ, with
// a link to the project's Alerts page, for holders of alerts.read.
func TestInventoryLinksAlerts(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"owner"}})
	lab.inventory = goldenInventory(t, "full.md")
	member := signedInAs(t, api, memberEmail)
	path := "/projects/" + lab.id + "/inventory"
	checkHTML(t, "the inventory", member.get(path), "Its Attention is what needs attention now.",
		`<a href="`+projectAlertsURL(lab)+`" class="link">Alerts</a>`)
	lab.roles[memberEmail] = []string{"maintainer"}
	if strings.Contains(member.get(path).Body.String(), "Its Attention is what needs attention now.") {
		t.Error("the inventory links to the alerts without alerts.read")
	}
}
