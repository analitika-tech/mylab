package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The home page is the alerts' live table: firing first, then pending,
// then resolved; each row with its severity, project, target's link and
// state, and a silence menu while it's active; the navigation counts the
// firing ones. A member sees their projects' alerts alone.
func TestAlertsHome(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	other := api.addProject("Other", map[string][]string{adminEmail: {"owner"}})
	now := time.Now().UTC()
	resolved := api.addAlert(lab.id, "service_down", "critical", "resolved", "shop_old", now.Add(-2*time.Hour))
	pending := api.addAlert(lab.id, "cpu", "warning", "pending", "shop_cpu", now.Add(-time.Minute))
	firing := api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", now.Add(-10*time.Minute))
	hidden := api.addAlert(other.id, "service_down", "critical", "firing", "secret_web", now)

	member := signedInAs(t, api, memberEmail)
	rec := member.get("/alerts")
	checkPage(t, "GET /alerts, as a member", rec, http.StatusOK, "Service shop_web: 0 of 1 tasks run", "Lab")
	body := rec.Body.String()
	if strings.Contains(body, "secret_web") {
		t.Error("GET /alerts, as a member: another project's alert")
	}
	f, p, r := strings.Index(body, `id="alert-`+firing.id+`"`), strings.Index(body, `id="alert-`+pending.id+`"`),
		strings.Index(body, `id="alert-`+resolved.id+`"`)
	if f < 0 || p < f || r < p {
		t.Errorf("GET /alerts: the rows' order is firing %d, pending %d, resolved %d", f, p, r)
	}
	checkHTML(t, "GET /alerts, as a member", rec,
		`<title>Alerts · mylab</title>`,
		`<a href="/alerts/`+firing.id+`" class="link block text-fg wrap-anywhere">Service shop_web: 0 of 1 tasks run</a>`,
		`<a href="/projects/`+lab.id+`/services/svc-shop_web" class="link">Service shop_web</a>`,
		`<form method="post" action="/alerts/`+firing.id+`/silence"`,
		`sse-connect="/alerts/events?silenced=hide"`,
		`hx-trigger="sse:changed delay:500ms" hx-get="/alerts/table?silenced=hide"`,
		`<live-status`,
		// The navigation: Projects, home, then Alerts, current, with its
		// count of 1 critical.
		`<a href="/" class="sidenav-link">`,
		`<a href="/alerts" class="sidenav-link" aria-current="page">`,
		`<span class="sr-only">1 alert firing</span>`)
	if strings.Contains(body, `action="/alerts/`+resolved.id+`/silence"`) {
		t.Error("GET /alerts: a resolved alert has a silence menu")
	}
	// The admin sees every project's.
	checkPage(t, "GET /alerts, as an admin", signedInAs(t, api, adminEmail).get("/alerts"), http.StatusOK, "secret_web", "Other")
	_ = hidden

	// The table's region, which a change gets again, replaces the count
	// too.
	rec = member.get("/alerts/table?silenced=hide")
	checkPage(t, "GET /alerts/table", rec, http.StatusOK, "shop_web")
	checkHTML(t, "GET /alerts/table", rec, `<div id="alerts-table"`, `<span id="nav-alert-count" class="ml-auto" hx-swap-oob="true">`)
	if strings.Contains(rec.Body.String(), "<html") {
		t.Error("GET /alerts/table: a whole page, want the region alone")
	}
}

// The filters save as the viewer's view, which the alerts page restores, and
// pass on to the API; Clear clears them.
func TestAlertsFilters(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", time.Now())
	api.addAlert(lab.id, "cpu", "warning", "firing", "shop_cpu", time.Now())
	b := signedInAs(t, api, memberEmail)
	checkRedirect(t, "POST /alerts/view", b.post("/alerts/view", map[string]string{"severity": "critical",
		"project_id": lab.id, "rule": "", "target_type": "", "state": "", "silenced": "show"}), "/alerts")
	views := api.callsTo("/me/alert-view")
	if last := views[len(views)-1]; last.method != http.MethodPut || !strings.Contains(last.body, `"severity":"critical"`) ||
		!strings.Contains(last.body, `"silenced":"show"`) {
		t.Errorf("POST /alerts/view: the API got %s %s", last.method, last.body)
	}
	rec := b.get("/alerts")
	checkPage(t, "GET /alerts with the saved view", rec, http.StatusOK, "shop_web")
	if strings.Contains(rec.Body.String(), "shop_cpu") {
		t.Error("GET /alerts with the saved view: a warning, want critical alone")
	}
	checkHTML(t, "GET /alerts with the saved view", rec, `<details class="filters panel" open>`,
		`<option value="critical" selected>Critical</option>`)
	var q url.Values
	for _, c := range api.callsTo("/alerts") {
		if cq, _ := url.ParseQuery(c.query); cq.Get("since") != "" {
			q = cq
		}
	}
	if q.Get("severity") != "critical" || q.Get("project_id") != lab.id || q.Get("since") == "" {
		t.Errorf("GET /alerts: the alerts' query %v", q)
	}
	checkRedirect(t, "Clear", b.post("/alerts/view", map[string]string{"clear": "1", "severity": "critical"}), "/alerts")
	checkPage(t, "GET /alerts after Clear", b.get("/alerts"), http.StatusOK, "shop_cpu", "shop_web")
}

// The live page's stream turns each change of an alert, and of the
// viewer's silences, into changed, with the filters but silenced.
func TestAlertsStream(t *testing.T) {
	api := newFakeAPI().withMember()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != apiPath+"/alerts/stream" {
			api.ServeHTTP(w, r)
			return
		}
		if r.URL.Query().Get("silenced") != "" || r.URL.Query().Get("severity") != "critical" {
			t.Errorf("the stream's query %s", r.URL.RawQuery)
		}
		startFakeStream(w)
		writeFrame(w, "id: e-1\nevent: alert\ndata: {\"change\":\"firing\",\"alert\":{}}\n\n")
		writeFrame(w, "event: silences\ndata: {}\n\n")
		writeFrame(w, "event: closed\ndata: {\"reason\":\"session_ended\"}\n\n")
	})
	b := newBrowser(t, Config{}, h, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	events := streamEvents(b.getStream("/alerts/events?severity=critical&silenced=hide", nil))
	got := strings.Join(events, " | ")
	for _, want := range []string{"event: reset", "id: e-1\nevent: changed", "event: changed", "event: ended"} {
		if !strings.Contains(got, want) {
			t.Errorf("the stream's events %q lack %q", got, want)
		}
	}
}

// The silence menu silences an alert for the viewer: for a while, until it
// resolves, or always, with a comment, and goes back.
func TestSilenceAlert(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	a := api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", time.Now())
	b := signedInAs(t, api, memberEmail)
	path := "/alerts/" + a.id + "/silence"
	for _, tc := range []struct{ choice, body, flash string }{
		{"1h", `"expires_at":"`, "Silenced for an hour."},
		{"until_resolved", `"until_resolved":true`, "Silenced until it resolves."},
		{"always", `"alert_id":"` + a.id + `"`, "Silenced always."},
	} {
		rec := b.post(path, map[string]string{"for": tc.choice, "comment": "known", "next": "/alerts?state=firing"})
		checkRedirect(t, "silence "+tc.choice, rec, "/alerts?state=firing")
		calls := api.callsTo("/me/alert-silences")
		last := calls[len(calls)-1]
		if last.method != http.MethodPost || !strings.Contains(last.body, tc.body) || !strings.Contains(last.body, `"comment":"known"`) {
			t.Errorf("silence %s: the API got %s %s", tc.choice, last.method, last.body)
		}
		checkPage(t, "after silence "+tc.choice, b.get("/alerts?state=firing"), http.StatusOK, tc.flash)
	}
	// The row leaves the table, and Show silenced brings it back, marked.
	if strings.Contains(b.get("/alerts?silenced=hide").Body.String(), "shop_web") {
		t.Error("GET /alerts: the silenced alert is listed")
	}
	checkPage(t, "GET /alerts?silenced=show", b.get("/alerts?silenced=show"), http.StatusOK, "shop_web", "Silenced")
	checkRedirect(t, "an off-site next", b.post(path, map[string]string{"for": "8h", "next": "//evil.example"}), "/alerts")
	checkRedirect(t, "no choice", b.post(path, map[string]string{"next": "/alerts"}), "/alerts")
}

// An alert's page shows its history and its target; another project's is
// a 404.
func TestAlertPage(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	other := api.addProject("Other", nil)
	a := api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", time.Now())
	x := api.addAlert(other.id, "service_down", "critical", "firing", "secret", time.Now())
	b := signedInAs(t, api, memberEmail)
	rec := b.get("/alerts/" + a.id)
	checkPage(t, "GET the alert", rec, http.StatusOK, "History", "service_down", "Your silences of it",
		"None of your silences matches this alert.")
	checkHTML(t, "GET the alert", rec, `<a href="/projects/`+lab.id+`/services/svc-shop_web" class="link">Service shop_web</a>`)
	checkPage(t, "GET another project's alert", b.get("/alerts/"+x.id), http.StatusNotFound)
}

// Settings → Alerts lists the viewer's silences, to end or change, and
// their notification rules, to add, test and delete, with a webhook's last
// error.
func TestSettingsAlerts(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	a := api.addAlert(lab.id, "cpu", "warning", "firing", "shop_web", time.Now())
	b := signedInAs(t, api, memberEmail)
	checkPage(t, "GET /settings/alerts, empty", b.get("/settings/alerts"), http.StatusOK,
		"You have no silences.", "You have no notification rules.", "Add a notification rule")

	b.post("/alerts/"+a.id+"/silence", map[string]string{"for": "always", "comment": "CI runners"})
	rec := b.get("/settings/alerts")
	checkPage(t, "GET /settings/alerts", rec, http.StatusOK, "cpu on service svc-shop_web in Lab", "CI runners", "Never")
	sil := api.alertData.silences[memberEmail][0]["id"].(string)
	checkRedirect(t, "change the silence", b.post(silencePath(sil), map[string]string{"for": "1d"}), "/settings/alerts")
	if api.alertData.silences[memberEmail][0]["expires_at"] == nil {
		t.Error("change the silence: it still never ends")
	}
	checkRedirect(t, "end the silence", b.post(silenceEndPath(sil), map[string]string{"next": "/settings/alerts"}), "/settings/alerts")
	checkPage(t, "after ending it", b.get("/settings/alerts"), http.StatusOK, "Silence ended.", "You have no silences.")

	// An email rule, and its test.
	checkRedirect(t, "add an email rule", b.post("/settings/alerts/rules", map[string]string{"channel": "email",
		"min_severity": "critical", "project_id": lab.id, "on_fired": "1"}), "/settings/alerts")
	rules := api.callsTo("/me/alert-notifications")
	if last := rules[len(rules)-1]; !strings.Contains(last.body, `"on":["fired"]`) || !strings.Contains(last.body, `"min_severity":"critical"`) {
		t.Errorf("add an email rule: the API got %s", last.body)
	}
	email := api.alertData.rules[memberEmail][0]["id"].(string)
	checkRedirect(t, "test it", b.post(rulePath(email)+"/test", nil), "/settings/alerts")
	checkPage(t, "after its test", b.get("/settings/alerts"), http.StatusOK, "Test email sent.", "Email", "in Lab, critical only")

	// A webhook's URL that isn't one shows the form again, with why.
	rec = b.post("/settings/alerts/rules", map[string]string{"channel": "webhook", "webhook_url": "ftp://x",
		"on_fired": "1", "on_resolved": "1"})
	checkPage(t, "a bad webhook", rec, http.StatusUnprocessableEntity, "Rule not added.")
	rec = b.post("/settings/alerts/rules", map[string]string{"channel": "email"})
	checkPage(t, "no changes", rec, http.StatusUnprocessableEntity, "Choose when to send")
	checkRedirect(t, "add a webhook", b.post("/settings/alerts/rules", map[string]string{"channel": "webhook",
		"webhook_url": "https://hooks.example.com/s3cr3t", "on_fired": "1"}), "/settings/alerts")
	hook := api.alertData.rules[memberEmail][1]["id"].(string)
	api.alertData.testStatus = "failed"
	checkRedirect(t, "test the webhook", b.post(rulePath(hook)+"/test", nil), "/settings/alerts")
	rec = b.get("/settings/alerts")
	checkPage(t, "after the webhook's test", rec, http.StatusOK, "The test failed.", "The webhook: HTTP 404.", "hooks.example.com")
	if strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Error("GET /settings/alerts: the webhook's URL")
	}
	checkRedirect(t, "delete it", b.post(rulePath(hook)+"/delete", nil), "/settings/alerts")
	checkPage(t, "after the deletion", b.get("/settings/alerts"), http.StatusOK, "Notification rule deleted.")
	if len(api.alertData.rules[memberEmail]) != 1 {
		t.Errorf("the rules after the deletion: %v", api.alertData.rules[memberEmail])
	}
}

// Settings → Alerts sets the viewer's thresholds, for every server or a
// project's, says why one isn't set, and deletes them; a vitals alert's page
// sets one for its server, and says when the viewer's threshold hides the
// alert, which leaves the table (ALR-05).
func TestThresholds(t *testing.T) {
	api := newFakeAPI().withMember()
	lab := api.addProject("Lab", map[string][]string{memberEmail: {"viewer"}})
	b := signedInAs(t, api, memberEmail)
	checkPage(t, "GET /settings/alerts, empty", b.get("/settings/alerts"), http.StatusOK, "Thresholds",
		"You have no thresholds", "Set a threshold")

	rec := b.post("/settings/alerts/thresholds", map[string]string{"rule": "cpu", "above": "80"})
	checkPage(t, "a threshold below the default", rec, http.StatusUnprocessableEntity, "Threshold not set.",
		"The level is below cpu's default, 90%: a threshold may only be at or above it")
	rec = b.post("/settings/alerts/thresholds", map[string]string{"rule": "cpu", "above": "100", "for": "soon"})
	checkPage(t, "a duration that isn't one", rec, http.StatusUnprocessableEntity, "such as 30m, 2h or 1h30m")
	checkRedirect(t, "set a project's", b.post("/settings/alerts/thresholds", map[string]string{"rule": "memory",
		"above": "97.5", "for": "1h", "project_id": lab.id}), "/settings/alerts")
	checkRedirect(t, "set every server's", b.post("/settings/alerts/thresholds", map[string]string{"rule": "cpu",
		"above": "100%"}), "/settings/alerts")
	calls := api.callsTo("/me/alert-thresholds")
	if len(calls) < 2 || calls[len(calls)-2].body != `{"above":97.5,"for_seconds":3600,"project_id":"`+lab.id+`","rule":"memory"}` ||
		calls[len(calls)-1].body != `{"above":100,"rule":"cpu"}` {
		t.Errorf("the API got %+v", calls)
	}
	rec = b.get("/settings/alerts")
	checkPage(t, "GET /settings/alerts", rec, http.StatusOK, "Threshold set.", "cpu on every server",
		"Above 100%, for 15 min", "memory in Lab", "Above 97.5%, for 1 h")
	if body := rec.Body.String(); strings.Index(body, "cpu on every server") > strings.Index(body, "memory in Lab") {
		t.Error("GET /settings/alerts: the thresholds aren't by rule, cpu first")
	}

	// A cpu alert about a server: its page sets the viewer's threshold of
	// it, and says when it hides the alert, which leaves the table.
	a := api.addAlert(lab.id, "cpu", "warning", "firing", "vm-1", time.Now())
	a.targetType, a.targetID, a.targetName = "server", "srv-1", "vm-1"
	checkPage(t, "GET the cpu alert", b.get("/alerts/"+a.id), http.StatusOK, "Set your threshold", "Your threshold",
		"Above 100%, for 15 min")
	checkRedirect(t, "set the server's", b.post("/alerts/"+a.id+"/threshold", map[string]string{"above": "99", "for": "30m"}),
		"/alerts/"+a.id)
	calls = api.callsTo("/me/alert-thresholds")
	if last := calls[len(calls)-1]; last.body != `{"above":99,"for_seconds":1800,"project_id":"`+lab.id+`","rule":"cpu",`+
		`"target_id":"srv-1","target_type":"server"}` {
		t.Errorf("the alert's threshold: the API got %s", last.body)
	}
	a.hiddenFor = map[string]bool{memberEmail: true}
	checkPage(t, "GET the hidden alert", b.get("/alerts/"+a.id), http.StatusOK, "Threshold set.", "Hidden by your threshold",
		"Above 99%, for 30 min", "It hides this alert from you")
	if strings.Contains(b.get("/alerts?silenced=show").Body.String(), "vm-1") {
		t.Error("GET /alerts: the hidden alert is listed")
	}
	checkRedirect(t, "a threshold below the default from the alert's page",
		b.post("/alerts/"+a.id+"/threshold", map[string]string{"above": "50"}), "/alerts/"+a.id)
	checkPage(t, "after it", b.get("/alerts/"+a.id), http.StatusOK, "Not set.", "The level is below cpu's default")
	// Another rule's alert has no threshold menu.
	other := api.addAlert(lab.id, "service_down", "critical", "firing", "shop_web", time.Now())
	if strings.Contains(b.get("/alerts/"+other.id).Body.String(), "Set your threshold") {
		t.Error("GET a service_down alert: it has the threshold menu")
	}
	checkRedirect(t, "a service_down's threshold", b.post("/alerts/"+other.id+"/threshold", map[string]string{"above": "99"}),
		"/alerts/"+other.id)

	th := api.alertData.thresholds[memberEmail][0]["id"].(string)
	checkRedirect(t, "delete one", b.post(thresholdPath(th)+"/delete", map[string]string{"next": "/settings/alerts"}),
		"/settings/alerts")
	checkPage(t, "after the deletion", b.get("/settings/alerts"), http.StatusOK, "Threshold deleted.")
	if len(api.alertData.thresholds[memberEmail]) != 2 {
		t.Errorf("the thresholds after the deletion: %v", api.alertData.thresholds[memberEmail])
	}
}

// The filters offer the rules and the target types that GET /api/v1/alerts
// takes, in the API's order: a rule that the master adds, such as RUN-10's
// job_not_started, is one that the web UI filters by too.
func TestAlertFiltersMatchTheAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string `json:"name"`
				Schema struct {
					Enum []string `json:"enum"`
				} `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	enums := map[string][]string{}
	for _, p := range doc.Paths["/api/v1/alerts"]["get"].Parameters {
		enums[p.Name] = p.Schema.Enum
	}
	for name, got := range map[string][]string{"rule": alertRules, "target_type": alertTargetTypes} {
		if want := enums[name]; len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("the filter %s: got %v, want the API's %v", name, got, want)
		}
	}
}
