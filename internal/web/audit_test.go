package web

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The user agents of the audit log's events.
const (
	firefoxUA = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	curlUA    = "curl/8.5.0"
)

// The HTML of the audit logs' side navigation's links, current, and of
// their filters, closed and open.
const (
	auditNavCurrent = `<a href="/admin/audit-log" class="sidenav-link" aria-current="page">`
	filtersClosed   = `<details class="filters panel group">`
	filtersOpen     = `<details class="filters panel group" open>`
)

// auditURL returns the path of p's audit log, and auditAPIPath that of the
// API's events of p.
func auditURL(p *fakeProject) string     { return "/projects/" + p.id + "/audit-log" }
func auditAPIPath(p *fakeProject) string { return "/projects/" + p.id + "/audit-events" }

// auditTime returns the time that's minutes and seconds after fakeCreated.
func auditTime(minutes, seconds int) time.Time {
	return fakeCreated.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second)
}

// withAuditLog adds the users and the project Lab of withMembersLab, the
// project Genomics, of which Olive alone is a member, and ten events, ev-0001
// to ev-0010, from 09:26:05 to 09:34:00 on fakeCreated's day: by the admin,
// Mo, someone anonymous, a worker and the system; in Lab, in Genomics and
// in neither; with every outcome; and with details of every kind of value.
// The worker's event has its time in +01:00, which the API's needn't be in
// UTC, and its details' keys out of order, which the page sorts.
func withAuditLog(api *fakeAPI) (lab, genomics *fakeProject) {
	lab = withMembersLab(api)
	genomics = api.addProject("Genomics", map[string][]string{ownerEmail: {"owner"}})
	admin, mo := fakeUserID(adminEmail), fakeUserID(memberEmail)
	for _, e := range []fakeAuditEvent{
		{
			occurred: auditTime(0, 5), actorType: "user", actorID: admin, actorEmail: adminEmail, action: "auth.signed_in",
			targetType: "session", targetID: "sess-0001", outcome: "success", ip: "10.214.0.128", userAgent: firefoxUA,
			details: map[string]any{"method": "password"},
		},
		{
			occurred: auditTime(1, 10), actorType: "anonymous", action: "auth.sign_in_failed",
			targetType: "user", targetID: mo, outcome: "failed", ip: "10.214.0.129", userAgent: curlUA,
			details: map[string]any{"method": "sign_in_link", "reason": "used"},
		},
		{
			occurred: auditTime(2, 0), actorType: "user", actorID: admin, actorEmail: adminEmail, projectID: lab.id, action: "project.created",
			targetType: "project", targetID: lab.id, outcome: "success", ip: "10.214.0.128", userAgent: firefoxUA,
			details: map[string]any{"cluster_type": "kubernetes", "name": "Lab"},
		},
		{
			occurred: auditTime(2, 30), actorType: "user", actorID: admin, actorEmail: adminEmail, projectID: lab.id, action: "role_binding.granted",
			targetType: "user", targetID: mo, outcome: "success", ip: "10.214.0.128", userAgent: firefoxUA,
			details: map[string]any{"project_id": lab.id, "role_id": "role-maintainer", "scope": "project", "user_id": mo},
		},
		{
			occurred: auditTime(3, 15), actorType: "user", actorID: mo, actorEmail: memberEmail, projectID: lab.id, action: "authz.denied",
			outcome: "denied", ip: "10.214.0.130", userAgent: firefoxUA,
			details: map[string]any{"permission": "project.delete"},
		},
		{
			occurred: auditTime(4, 0), actorType: "user", actorID: admin, actorEmail: adminEmail, projectID: genomics.id, action: "project.created",
			targetType: "project", targetID: genomics.id, outcome: "success", ip: "10.214.0.128", userAgent: firefoxUA,
			details: map[string]any{"cluster_type": "kubernetes", "name": "Genomics"},
		},
		{
			occurred: auditTime(5, 59).Add(999 * time.Millisecond).In(time.FixedZone("", 3600)), actorType: "worker", actorID: "wrk-7", projectID: lab.id,
			action: "playbook_run.finished", targetType: "playbook_run", targetID: "run-1", outcome: "failed", ip: "10.214.0.140",
			details: json.RawMessage(`{"ok": false, "note": null, "reason": "", "exit_code": 2}`),
		},
		{
			occurred: auditTime(6, 1), actorType: "user", actorID: admin, actorEmail: adminEmail, action: "invite.created",
			targetType: "invite", targetID: "inv-1", outcome: "success", ip: "10.214.0.128", userAgent: firefoxUA,
			details: map[string]any{"email": "ann@lab.test", "grants": []map[string]string{{"project_id": lab.id, "role_id": "role-viewer"}}},
		},
		{
			occurred: auditTime(7, 0), actorType: "user", actorID: mo, actorEmail: memberEmail, action: "auth.signed_out",
			targetType: "session", targetID: "sess-0002", outcome: "success",
		},
		{occurred: auditTime(8, 0), actorType: "system", action: "invite.expired", targetType: "invite", targetID: "inv-1", outcome: "success"},
	} {
		api.addEvent(e)
	}
	return lab, genomics
}

// textOf returns html as screen readers read it: its text, unescaped, with
// its tags, but <wbr>, and runs of space as single spaces.
func textOf(s string) string {
	s = strings.ReplaceAll(s, "<wbr>", "")
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(s, " "))), " ")
}

// eventRows returns the rows of rec's events, as the HTML of their
// summaries, and their details, once open, as HTML too.
func eventRows(rec *httptest.ResponseRecorder) (rows, details []string) {
	for _, s := range strings.Split(rec.Body.String(), `<summary class="event-cols">`)[1:] {
		row, rest, _ := strings.Cut(s, "</summary>")
		detail, _, _ := strings.Cut(rest, "</details>")
		rows, details = append(rows, row), append(details, detail)
	}
	return rows, details
}

// listedEvent is an event as an audit log's page shows it: the text of its
// row, as screen readers read it, the color of its outcome's icon, and the
// text of its details, once open.
type listedEvent struct {
	row, outcome, details string
}

// checkEvents checks that rec's events are want, in order.
func checkEvents(t *testing.T, name string, rec *httptest.ResponseRecorder, want []listedEvent) {
	t.Helper()
	rows, details := eventRows(rec)
	if len(rows) != len(want) {
		var got []string
		for _, row := range rows {
			got = append(got, textOf(row))
		}
		t.Errorf("%s: the rows %q, want %d", name, got, len(want))
		return
	}
	for i, w := range want {
		if got := textOf(rows[i]); got != w.row {
			t.Errorf("%s: row %d is %q, want %q", name, i+1, got, w.row)
		}
		if !strings.Contains(rows[i], `class="size-4 `+w.outcome+`"`) {
			t.Errorf("%s: row %d's outcome isn't in %s", name, i+1, w.outcome)
		}
		if w.details == "" {
			continue
		}
		if got := textOf(details[i]); got != w.details {
			t.Errorf("%s: row %d's details are %q, want %q", name, i+1, got, w.details)
		}
	}
}

// pagerLinks returns the paths of rec's links to the newest events and to
// older ones, or "" for one that it hasn't.
func pagerLinks(rec *httptest.ResponseRecorder) (newest, older string) {
	link := func(label string) string {
		m := regexp.MustCompile(`<a href="([^"]*)" class="btn btn-ghost">` + label + `</a>`).FindStringSubmatch(rec.Body.String())
		if m == nil {
			return ""
		}
		return html.UnescapeString(m[1])
	}
	return link("Newest events"), link("Older events")
}

// auditPages gets target and the pages that follow it, by their links to
// older events, and returns the text of their rows, and the paths of the
// pages that it got after target, each of which links to the newest
// events at newest. It gets 20 pages at most.
func auditPages(t *testing.T, b *browser, target, newest string) (rows, pages []string) {
	t.Helper()
	for page := target; page != ""; {
		if len(pages) == 20 {
			t.Errorf("GET %s: more than 20 pages after it", target)
			break
		}
		rec := b.get(page)
		checkPage(t, "GET "+page, rec, http.StatusOK)
		html, _ := eventRows(rec)
		for _, row := range html {
			rows = append(rows, textOf(row))
		}
		gotNewest, older := pagerLinks(rec)
		if want := map[bool]string{true: "", false: newest}[page == target]; gotNewest != want {
			t.Errorf("GET %s: Newest events links to %q, want %q", page, gotNewest, want)
		}
		if older != "" {
			pages = append(pages, older)
		}
		page = older
	}
	return rows, pages
}

// auditRow returns the text of an event's row: when it happened, at the
// time of auditTime, and the rest of its cells.
func auditRow(minutes, seconds int, actor, action, target, outcome, ip string) string {
	return "Time (UTC) " + auditTime(minutes, seconds).Format("2006-01-02 15:04:05") + " Actor " + actor + " Action " + action +
		" Target " + target + " Outcome " + outcome + " IP address " + ip
}

func TestAuditLogSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withAuditLog(api)
	b := newBrowser(t, Config{}, api, nil)
	for _, target := range []string{auditLogPath, auditLogPath + "?action=auth.", auditURL(lab), auditURL(lab) + "?outcome=failed"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	if n := len(api.callsTo("/audit-events")) + len(api.callsTo(auditAPIPath(lab))); n > 0 {
		t.Errorf("the requests of a browser that's signed out: %d calls of the audit log, want none", n)
	}
}

func TestAuditLog(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withAuditLog(api)
	admin := signedInAs(t, api, adminEmail)
	mo, worker, target := fakeUserID(memberEmail), "wrk-7", "inv-1"

	// The admin sees the newest events, with the filters closed, and the
	// side navigation's Audit log current. The page asks the API for 50
	// events; the fake's pages have 2.
	rec := admin.get(auditLogPath)
	checkPage(t, "GET /admin/audit-log", rec, http.StatusOK,
		"What happened on the platform, newest first: in every project, deleted ones included, and outside them. Open an event to see its details.")
	checkHTML(t, "GET /admin/audit-log", rec,
		`<title>Audit log · mylab</title>`, `<h1 class="text-heading-04">Audit log</h1>`, adminNavTitle, auditNavCurrent, filtersClosed,
		`<form method="get" action="/admin/audit-log" class="space-y-8 border-t border-line p-4">`,
		`<a href="/admin/audit-log" class="btn btn-secondary">Clear</a>`, `<button type="submit" class="btn btn-primary">Apply filters</button>`,
		`<input id="project_id" name="project_id" type="text" value="" class="field">`,
		`<div class="event-cols h-10 items-center bg-line text-heading-compact-01" aria-hidden="true">`,
		`<time datetime="2026-03-14T09:34:00Z">2026-03-14 09:34:00</time>`,
		`<span class="sr-only">Actor</span> System`, `<span class="sr-only">Action</span> invite.<wbr>expired`,
		`<span class="sr-only">Actor</span> member<wbr>@lab.test`, `<span class="sr-only">Action</span> auth.<wbr>signed_out`)
	if q := queriesOf(api, "/audit-events", 0); !slices.Equal(q, []string{"limit=50"}) {
		t.Errorf("GET /admin/audit-log: the queries %q, want limit=50", q)
	}
	byMo := "/admin/audit-log?actor_id=" + url.QueryEscape(mo) + "&amp;actor_type=user"
	checkEvents(t, "GET /admin/audit-log", rec, []listedEvent{
		{
			auditRow(8, 0, "System", "invite.expired", "invite", "Success", "—"), "text-success",
			"Actor System Actor ID — Target type invite Target ID inv-1 Event ID ev-0010 Project ID — User agent — Details — Events about this target",
		},
		{
			auditRow(7, 0, memberEmail, "auth.signed_out", "session", "Success", "—"), "text-success",
			"Actor member@lab.test Actor ID " + mo + " Target type session Target ID sess-0002 Event ID ev-0009 Project ID — User agent — Details — Events by this actor Events about this target",
		},
	})
	checkHTML(t, "GET /admin/audit-log", rec,
		`<a href="`+byMo+`" class="link">Events by this actor</a>`,
		`<a href="/admin/audit-log?target_id=inv-1&amp;target_type=invite" class="link">Events about this target</a>`)

	// Older events shows the next page, which links back to the newest,
	// and the details show what each action recorded, sorted by key: text
	// as it is, "—" for empty text or null, and the rest as JSON, as code.
	_, older := pagerLinks(rec)
	rec = admin.get(older)
	checkPage(t, "GET "+older, rec, http.StatusOK)
	checkEvents(t, "GET "+older, rec, []listedEvent{
		{
			auditRow(6, 1, adminEmail, "invite.created", "invite", "Success", "10.214.0.128"), "text-success",
			"Actor admin@lab.test Actor ID " + fakeUserID(adminEmail) + " Target type invite Target ID inv-1 Event ID ev-0008 Project ID — User agent " + firefoxUA +
				` Details email ann@lab.test grants [{"project_id":"` + lab.id + `","role_id":"role-viewer"}] Events by this actor Events about this target`,
		},
		{
			auditRow(5, 59, "Worker", "playbook_run.finished", "playbook_run", "Failed", "10.214.0.140"), "text-danger",
			"Actor Worker Actor ID wrk-7 Target type playbook_run Target ID run-1 Event ID ev-0007 Project ID " + lab.id +
				" User agent — Details exit_code 2 note — ok false reason — Events by this actor Events about this target Events of this project",
		},
	})
	checkHTML(t, "GET "+older, rec, filtersClosed,
		`<time datetime="2026-03-14T09:31:59Z">2026-03-14 09:31:59</time>`,
		`<dd class="min-w-0 wrap-anywhere">ann@lab.test</dd>`,
		`<dd class="min-w-0 wrap-anywhere font-mono text-code-02">2</dd>`,
		`<dd class="min-w-0 wrap-anywhere font-mono text-code-02">false</dd>`,
		`<dd class="min-w-0 wrap-anywhere">—</dd>`,
		`<a href="/admin/audit-log?actor_id=wrk-7&amp;actor_type=worker" class="link">Events by this actor</a>`,
		`<a href="/admin/audit-log?project_id=`+lab.id+`" class="link">Events of this project</a>`)
	if newest, _ := pagerLinks(rec); newest != auditLogPath {
		t.Errorf("GET %s: Newest events links to %q, want %s", older, newest, auditLogPath)
	}
	if q := queriesOf(api, "/audit-events", 1); len(q) != 1 || !strings.HasPrefix(q[0], "cursor=") || !strings.HasSuffix(q[0], "&limit=50") {
		t.Errorf("GET %s: the queries %q, want the cursor, and limit=50", older, q)
	}

	// The pages that follow have every event, newest first, each once.
	rows, pages := auditPages(t, admin, auditLogPath, auditLogPath)
	want := []string{
		auditRow(8, 0, "System", "invite.expired", "invite", "Success", "—"),
		auditRow(7, 0, memberEmail, "auth.signed_out", "session", "Success", "—"),
		auditRow(6, 1, adminEmail, "invite.created", "invite", "Success", "10.214.0.128"),
		auditRow(5, 59, "Worker", "playbook_run.finished", "playbook_run", "Failed", "10.214.0.140"),
		auditRow(4, 0, adminEmail, "project.created", "project", "Success", "10.214.0.128"),
		auditRow(3, 15, memberEmail, "authz.denied", "—", "Denied", "10.214.0.130"),
		auditRow(2, 30, adminEmail, "role_binding.granted", "user", "Success", "10.214.0.128"),
		auditRow(2, 0, adminEmail, "project.created", "project", "Success", "10.214.0.128"),
		auditRow(1, 10, "Anonymous", "auth.sign_in_failed", "user", "Failed", "10.214.0.129"),
		auditRow(0, 5, adminEmail, "auth.signed_in", "session", "Success", "10.214.0.128"),
	}
	if !slices.Equal(rows, want) {
		t.Errorf("GET /admin/audit-log, and the pages after it: the rows\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	if len(pages) != 4 {
		t.Errorf("GET /admin/audit-log: %d pages after it, want 4", len(pages))
	}

	// A denial's outcome is a warning. Someone anonymous has no events of
	// their own to link to.
	rec = admin.get(pages[1])
	checkEvents(t, "GET "+pages[1], rec, []listedEvent{
		{row: want[4], outcome: "text-success"},
		{
			want[5], "text-warning",
			"Actor member@lab.test Actor ID " + mo + " Target type — Target ID — Event ID ev-0005 Project ID " + lab.id + " User agent " + firefoxUA +
				" Details permission project.delete Events by this actor Events of this project",
		},
	})
	rec = admin.get(pages[3])
	checkEvents(t, "GET "+pages[3], rec, []listedEvent{
		{
			want[8], "text-danger",
			"Actor Anonymous Actor ID — Target type user Target ID " + mo + " Event ID ev-0002 Project ID — User agent " + curlUA +
				" Details method sign_in_link reason used Events about this target",
		},
		{row: want[9], outcome: "text-success"},
	})

	// A pivot shows the events by the actor, about the target, or of the
	// project, with its filters open.
	for _, tc := range []struct {
		target string
		query  url.Values
		html   []string
		want   []string
	}{
		{
			"/admin/audit-log?actor_id=" + url.QueryEscape(mo) + "&actor_type=user", url.Values{"actor_id": {mo}, "actor_type": {"user"}},
			[]string{`<option value="user" selected>User</option>`, `<input id="actor_id" name="actor_id" type="text" value="` + mo + `" class="field" aria-describedby="actor_id-hint">`},
			[]string{want[1], want[5]},
		},
		{
			"/admin/audit-log?actor_id=" + worker + "&actor_type=worker", url.Values{"actor_id": {worker}, "actor_type": {"worker"}},
			[]string{`<option value="worker" selected>Worker</option>`},
			[]string{want[3]},
		},
		{
			"/admin/audit-log?target_id=" + target + "&target_type=invite", url.Values{"target_id": {target}, "target_type": {"invite"}},
			[]string{`<input id="target_type" name="target_type" type="text" value="invite" class="field" aria-describedby="target_type-hint">`},
			[]string{want[0], want[2]},
		},
		{
			"/admin/audit-log?project_id=" + lab.id, url.Values{"project_id": {lab.id}},
			[]string{`<input id="project_id" name="project_id" type="text" value="` + lab.id + `" class="field">`},
			[]string{want[3], want[5]},
		},
	} {
		n := len(callsOf(api, http.MethodGet, "/audit-events"))
		rec := admin.get(tc.target)
		checkPage(t, "GET "+tc.target, rec, http.StatusOK)
		checkHTML(t, "GET "+tc.target, rec, append(tc.html, filtersOpen)...)
		tc.query.Set("limit", "50")
		if q := queriesOf(api, "/audit-events", n); !slices.Equal(q, []string{tc.query.Encode()}) {
			t.Errorf("GET %s: the queries %q, want %s", tc.target, q, tc.query.Encode())
		}
		html, _ := eventRows(rec)
		var rows []string
		for _, row := range html {
			rows = append(rows, textOf(row))
		}
		if !slices.Equal(rows, tc.want) {
			t.Errorf("GET %s: the rows\n%s\nwant\n%s", tc.target, strings.Join(rows, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

func TestAuditLogEmpty(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	admin := signedInAs(t, api, adminEmail)

	// A log without events says so, and links to no other page.
	rec := admin.get(auditLogPath)
	checkPage(t, "GET /admin/audit-log, without events", rec, http.StatusOK, "There are no events yet.")
	if newest, older := pagerLinks(rec); newest != "" || older != "" {
		t.Errorf("GET /admin/audit-log, without events: the links %q and %q, want none", newest, older)
	}

	// A page after the oldest event says that there are no older ones, and
	// links to the newest.
	withAuditLog(api)
	target := auditLogPath + "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("ev-0001"))
	rec = admin.get(target)
	checkPage(t, "GET "+target, rec, http.StatusOK, "There are no older events.")
	checkHTML(t, "GET "+target, rec, filtersClosed)
	if newest, older := pagerLinks(rec); newest != auditLogPath || older != "" {
		t.Errorf("GET %s: the links %q and %q, want %s alone", target, newest, older, auditLogPath)
	}
}

func TestAuditLogFilters(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withAuditLog(api)
	admin := signedInAs(t, api, adminEmail)

	// The filters' form sends its empty fields too, and a query in any
	// order, or with what the page ignores, such as an outcome that the
	// API doesn't know, goes to the page's own, short, address: its
	// filters, trimmed, in order.
	for target, location := range map[string]string{
		"/admin/audit-log?action=+auth.+&outcome=&actor_type=&actor_id=&target_type=&target_id=&since=&until=&project_id=": "/admin/audit-log?action=auth.",
		"/admin/audit-log?outcome=failed&action=auth.":                                                                     "/admin/audit-log?action=auth.&outcome=failed",
		"/admin/audit-log?outcome=bogus&actor_type=robot":                                                                  "/admin/audit-log",
		"/admin/audit-log?action=&since=":                                                                                  "/admin/audit-log",
		"/admin/audit-log?action=a&action=b":                                                                               "/admin/audit-log?action=a",
		"/admin/audit-log?since=2026-03-14%2009:27&limit=10":                                                               "/admin/audit-log?since=2026-03-14+09%3A27",
	} {
		checkRedirect(t, "GET "+target, admin.get(target), location)
	}
	if n := len(api.callsTo("/audit-events")); n > 0 {
		t.Errorf("GET pages of the audit log, with queries that aren't theirs: %d calls of the audit log, want none", n)
	}

	// The filters show what's set, and the API gets them, with times in
	// RFC 3339, in UTC: a date is its midnight, and a time without an
	// offset is in UTC.
	for _, tc := range []struct {
		filters url.Values
		query   string
		rows    int
		html    []string
	}{
		{
			url.Values{"action": {"auth."}, "outcome": {"failed"}},
			"action=auth.&limit=50&outcome=failed", 1,
			[]string{`<input id="action" name="action" type="text" value="auth." class="field" aria-describedby="action-hint">`, `<option value="failed" selected>Failed</option>`},
		},
		{
			url.Values{"since": {"2026-03-14T10:27:00+01:00"}, "until": {"2026-03-14 09:30"}},
			"limit=50&since=2026-03-14T09%3A27%3A00Z&until=2026-03-14T09%3A30%3A00Z", 2,
			[]string{`<input id="until" name="until" type="text" value="2026-03-14 09:30" class="field" aria-describedby="until-hint">`},
		},
		{
			url.Values{"since": {"2026-03-14"}, "until": {"2026-03-14 10:29:15.5+01:00"}},
			"limit=50&since=2026-03-14T00%3A00%3A00Z&until=2026-03-14T09%3A29%3A15.5Z", 2,
			nil,
		},
		{
			url.Values{"target_type": {"nothing"}},
			"limit=50&target_type=nothing", 0,
			[]string{"No events match the filters."},
		},
	} {
		target := auditLogPath + "?" + tc.filters.Encode()
		n := len(callsOf(api, http.MethodGet, "/audit-events"))
		rec := admin.get(target)
		checkPage(t, "GET "+target, rec, http.StatusOK)
		checkHTML(t, "GET "+target, rec, append(tc.html, filtersOpen, `<option value="" selected>Any</option>`)...)
		if q := queriesOf(api, "/audit-events", n); !slices.Equal(q, []string{tc.query}) {
			t.Errorf("GET %s: the queries %q, want %s", target, q, tc.query)
		}
		if rows, _ := eventRows(rec); len(rows) != tc.rows {
			t.Errorf("GET %s: %d rows, want %d", target, len(rows), tc.rows)
		}
	}

	// Older events keeps the filters, and so does Newest events.
	rows, pages := auditPages(t, admin, auditLogPath+"?outcome=success", auditLogPath+"?outcome=success")
	if len(rows) != 7 || len(pages) != 3 {
		t.Errorf("GET /admin/audit-log?outcome=success, and the pages after it: %d rows on %d pages after it, want 7 on 3", len(rows), len(pages))
	}
	for _, page := range pages {
		if !strings.HasPrefix(page, auditLogPath+"?cursor=") || !strings.HasSuffix(page, "&outcome=success") {
			t.Errorf("GET /admin/audit-log?outcome=success: a page after it is %s, want the cursor and the filter", page)
		}
	}
}

func TestAuditLogBadFilters(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withAuditLog(api)
	admin := signedInAs(t, api, adminEmail)
	long := strings.Repeat("é", maxAuditFilter+1)
	fromError := "From must be a date, such as 2026-12-05, or a date and time, such as 2026-12-05 14:02."
	beforeError := "Before must be a date, such as 2026-12-05, or a date and time, such as 2026-12-05 14:02."

	// Times that aren't, or Before that isn't later than From, get the
	// page with their errors, and no events, without calling the API.
	for _, tc := range []struct {
		filters url.Values
		errors  []string
	}{
		{url.Values{"since": {"yesterday"}}, []string{fromError}},
		{url.Values{"until": {"2026-02-30"}}, []string{beforeError}},
		{url.Values{"since": {"2026-3-14"}, "until": {"14.03.2026"}}, []string{fromError, beforeError}},
		{url.Values{"since": {"2026-03-14 10:00"}, "until": {"2026-03-14T10:00:00Z"}}, []string{"Before must be later than From."}},
		{url.Values{"since": {"2026-03-14 10:00"}, "until": {"2026-03-14"}}, []string{"Before must be later than From."}},
	} {
		target := auditLogPath + "?" + tc.filters.Encode()
		rec := admin.get(target)
		checkPage(t, "GET "+target, rec, http.StatusUnprocessableEntity, append(tc.errors, "Filters not applied.", fixBelow(len(tc.errors)))...)
		checkHTML(t, "GET "+target, rec, filtersOpen, `aria-invalid="true"`)
		if rows, _ := eventRows(rec); len(rows) > 0 || strings.Contains(rec.Body.String(), `<div class="event-cols`) {
			t.Errorf("GET %s: %d events, want none", target, len(rows))
		}
	}
	if n := len(api.callsTo("/audit-events")); n > 0 {
		t.Errorf("GET pages of the audit log, with times that are wrong: %d calls of the audit log, want none", n)
	}

	// The API's 422 for a filter that's too long goes under its field, as
	// what it takes. Every character counts as one, as the API counts them.
	for _, tc := range []struct {
		target string
		errors []string
	}{
		{auditLogPath + "?action=" + url.QueryEscape(long), []string{"Action must be at most 100 characters."}},
		{
			auditLogPath + "?" + url.Values{"actor_id": {long}, "target_id": {long}, "target_type": {long}, "project_id": {long}}.Encode(),
			[]string{"Actor ID must be at most 100 characters.", "Target type must be at most 100 characters.", "Target ID must be at most 100 characters.", "Project ID must be at most 100 characters."},
		},
	} {
		n := len(callsOf(api, http.MethodGet, "/audit-events"))
		rec := admin.get(tc.target)
		checkPage(t, "GET "+tc.target, rec, http.StatusUnprocessableEntity, append(tc.errors, "Filters not applied.", fixBelow(len(tc.errors)))...)
		checkHTML(t, "GET "+tc.target, rec, filtersOpen)
		if n := len(callsOf(api, http.MethodGet, "/audit-events")) - n; n != 1 {
			t.Errorf("GET %s: %d calls of the audit log, want 1", tc.target, n)
		}
	}
	rec := admin.get(auditLogPath + "?action=" + url.QueryEscape(long[:2*maxAuditFilter]))
	checkPage(t, "GET /admin/audit-log, with an action of 100 characters", rec, http.StatusOK, "No events match the filters.")

	// A cursor that the API didn't return is its error's page, as is the
	// API's failure.
	checkPage(t, "GET /admin/audit-log?cursor=%25", admin.get(auditLogPath+"?cursor=%25"), http.StatusUnprocessableEntity, "The cursor is invalid.")
	b := newBrowser(t, Config{}, failing(api, http.MethodGet, "/audit-events"), nil)
	b.cookies = admin.cookies
	checkPage(t, "GET /admin/audit-log, when the API fails", b.get(auditLogPath), http.StatusInternalServerError, "Something went wrong")
	b = newBrowser(t, Config{}, failing(api, http.MethodGet, auditAPIPath(lab)), nil)
	b.cookies = admin.cookies
	checkPage(t, "GET "+auditURL(lab)+", when the API fails", b.get(auditURL(lab)), http.StatusInternalServerError, "Something went wrong")
}

func TestAuditLogNotAllowed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, genomics := withAuditLog(api)

	// Mo, who isn't an admin, may not read the platform's log, and Mia,
	// who manages Lab's members, may not read Lab's: the page says what it
	// takes, without calling the API, and their side navigation has no
	// Audit log.
	for _, tc := range []struct {
		email, target, message, link string
	}{
		{memberEmail, auditLogPath, auditLogNotAllowed, `href="/admin/audit-log"`},
		{memberEmail, auditLogPath + "?action=auth.", auditLogNotAllowed, `href="/admin/audit-log"`},
		{managerEmail, auditURL(lab), projectAuditLogNotAllowed, `href="` + auditURL(lab) + `"`},
	} {
		rec := signedInAs(t, api, tc.email).get(tc.target)
		checkPage(t, "GET "+tc.target+", as "+tc.email, rec, http.StatusForbidden, "Not allowed", tc.message)
		if strings.Contains(rec.Body.String(), tc.link) {
			t.Errorf("GET %s, as %s: Audit log in the side navigation, want it only for those who may read the log", tc.target, tc.email)
		}
	}

	// A project that Mo isn't a member of is the 404 page.
	checkPage(t, "GET "+auditURL(genomics)+", as Mo", signedInAs(t, api, memberEmail).get(auditURL(genomics)), http.StatusNotFound, "Page not found")
	if n := len(api.callsTo("/audit-events")) + len(api.callsTo(auditAPIPath(lab))) + len(api.callsTo(auditAPIPath(genomics))); n > 0 {
		t.Errorf("GET the audit logs, as those who may not read them: %d calls of the audit log, want none", n)
	}
	checkHTML(t, "GET /, as an admin", signedInAs(t, api, adminEmail).get("/"), `<a href="/admin/audit-log" class="sidenav-link">`)
}

func TestProjectAuditLog(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withAuditLog(api)
	olive := signedInAs(t, api, ownerEmail)
	mo := fakeUserID(memberEmail)

	// Olive, Lab's owner, sees its events, newest first, without the
	// project's filter, or its ID in the details: each link goes to the
	// project's log.
	log := auditURL(lab)
	rec := olive.get(log)
	checkPage(t, "GET "+log, rec, http.StatusOK, "What happened in the project, newest first. Open an event to see its details.")
	checkHTML(t, "GET "+log, rec,
		`<title>Audit log · Lab · mylab</title>`, `<a href="`+log+`" class="sidenav-link" aria-current="page">`, filtersClosed,
		`<form method="get" action="`+log+`" class="space-y-8 border-t border-line p-4">`, `<a href="`+log+`" class="btn btn-secondary">Clear</a>`,
		`<a href="`+log+`?actor_id=`+url.QueryEscape(mo)+`&amp;actor_type=user" class="link">Events by this actor</a>`,
		`<a href="`+log+`?actor_id=wrk-7&amp;actor_type=worker" class="link">Events by this actor</a>`)
	for _, html := range []string{`name="project_id"`, "Project ID", "Events of this project"} {
		if strings.Contains(rec.Body.String(), html) {
			t.Errorf("GET %s: the page contains %s, want none on a project's log", log, html)
		}
	}
	if q := queriesOf(api, auditAPIPath(lab), 0); !slices.Equal(q, []string{"limit=50"}) {
		t.Errorf("GET %s: the queries %q, want limit=50", log, q)
	}
	checkEvents(t, "GET "+log, rec, []listedEvent{
		{
			auditRow(5, 59, "Worker", "playbook_run.finished", "playbook_run", "Failed", "10.214.0.140"), "text-danger",
			"Actor Worker Actor ID wrk-7 Target type playbook_run Target ID run-1 Event ID ev-0007 User agent — Details exit_code 2 note — ok false reason — Events by this actor Events about this target",
		},
		{row: auditRow(3, 15, memberEmail, "authz.denied", "—", "Denied", "10.214.0.130"), outcome: "text-warning"},
	})
	rows, pages := auditPages(t, olive, log, log)
	if len(rows) != 4 || len(pages) != 1 {
		t.Errorf("GET %s, and the pages after it: %d rows on %d pages after it, want 4 on 1", log, len(rows), len(pages))
	}

	// The project's log never sends a project's filter, and goes to its
	// address without one.
	checkRedirect(t, "GET "+log+"?project_id=x&action=auth.", olive.get(log+"?project_id=x&action=auth."), log+"?action=auth.")
	n := len(callsOf(api, http.MethodGet, auditAPIPath(lab)))
	rec = olive.get(log + "?action=role_binding.")
	checkPage(t, "GET "+log+"?action=role_binding.", rec, http.StatusOK)
	checkHTML(t, "GET "+log+"?action=role_binding.", rec, filtersOpen)
	if q := queriesOf(api, auditAPIPath(lab), n); !slices.Equal(q, []string{"action=role_binding.&limit=50"}) {
		t.Errorf("GET %s?action=role_binding.: the queries %q, want the action, and limit=50", log, q)
	}
	if rows, _ := eventRows(rec); len(rows) != 1 {
		t.Errorf("GET %s?action=role_binding.: %d rows, want 1", log, len(rows))
	}

	// Mo, a maintainer, may read it too, as may the admin.
	for _, email := range []string{memberEmail, adminEmail} {
		checkPage(t, "GET "+log+", as "+email, signedInAs(t, api, email).get(log), http.StatusOK, "What happened in the project")
	}
}

func TestBreakable(t *testing.T) {
	for _, tc := range []struct {
		parts []string
		want  string
	}{
		{nil, ""},
		{[]string{"System"}, "System"},
		{[]string{"role_binding.", "granted"}, "role_binding.<wbr>granted"},
		{[]string{`"a&b"`, "@<lab>.test"}, "&#34;a&amp;b&#34;<wbr>@&lt;lab&gt;.test"},
	} {
		var b strings.Builder
		if err := breakable(tc.parts).Render(t.Context(), &b); err != nil || b.String() != tc.want {
			t.Errorf("breakable(%q) writes %q, %v, want %q", tc.parts, b.String(), err, tc.want)
		}
	}
	for _, tc := range []struct {
		e           apiAuditEvent
		actor, want []string
	}{
		{apiAuditEvent{Actor: auditActor{Type: "user", Email: "ann.lee@lab.test"}, Action: "user.password_changed"}, []string{"ann.lee", "@lab.test"}, []string{"user.", "password_changed"}},
		{apiAuditEvent{Actor: auditActor{Type: "user", Email: `"a@b"@lab.test`}, Action: "authz.denied"}, []string{`"a@b"`, "@lab.test"}, []string{"authz.", "denied"}},
		{apiAuditEvent{Actor: auditActor{Type: "worker"}, Action: "server.host_key_accepted"}, []string{"Worker"}, []string{"server.", "host_key_accepted"}},
	} {
		if got := tc.e.actorParts(); !slices.Equal(got, tc.actor) {
			t.Errorf("actorParts of %q = %q, want %q", tc.e.actorName(), got, tc.actor)
		}
		if got := tc.e.actionParts(); !slices.Equal(got, tc.want) {
			t.Errorf("actionParts of %q = %q, want %q", tc.e.Action, got, tc.want)
		}
	}
}

func TestParseFilterTime(t *testing.T) {
	at := time.Date(2026, time.March, 14, 9, 27, 0, 0, time.UTC)
	for s, want := range map[string]time.Time{
		"2026-03-14":                time.Date(2026, time.March, 14, 0, 0, 0, 0, time.UTC),
		"2026-03-14 09:27":          at,
		"2026-03-14 9:27":           at,
		"2026-03-14T09:27":          at,
		"2026-03-14 09:27:10":       at.Add(10 * time.Second),
		"2026-03-14T09:27:10":       at.Add(10 * time.Second),
		"2026-03-14 09:27:10.25":    at.Add(10250 * time.Millisecond),
		"2026-03-14T09:27:10Z":      at.Add(10 * time.Second),
		"2026-03-14T10:27:10+01:00": at.Add(10 * time.Second),
		"2026-03-14 10:27:10+01:00": at.Add(10 * time.Second),
	} {
		if got, ok := parseFilterTime(s); !ok || !got.Equal(want) {
			t.Errorf("parseFilterTime(%q) = %v, %t, want %v", s, got, ok, want)
		}
	}
	for _, s := range []string{"yesterday", "2026-3-14", "14.03.2026", "2026-02-30", "2026-03-14 09", "09:27"} {
		if got, ok := parseFilterTime(s); ok {
			t.Errorf("parseFilterTime(%q) = %v, want no time", s, got)
		}
	}
}
