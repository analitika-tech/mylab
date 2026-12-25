package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// logReaderEmail holds logReader, a custom role that reads logs, without
// seeing the cluster.
const (
	logReaderEmail = "lou@lab.test"
	logReader      = "log-reader"
)

// withLogsLab is withMonitoringLab, with the log reader, and four lines
// of hello_web's logs: one with HTML, one in color, on stderr, and the
// last on stdout.
func withLogsLab(api *fakeAPI) (*fakeProject, *fakeService) {
	lab, cluster := withMonitoringLab(api)
	api.addUser(logReaderEmail, "Lou Logs", "")
	api.addRole(logReader, "project", []string{"project.read", "logs.read"})
	lab.roles[logReaderEmail] = []string{logReader}
	svc := cluster.services[0]
	svc.logs = []fakeLogLine{
		{fakeCreated, "stdout", "starting"},
		{fakeCreated.Add(time.Second), "stdout", "<script>alert(1)</script>"},
		{fakeCreated.Add(2 * time.Second), "stderr", "\x1b[31mred\x1b[0m alert\x07"},
		{fakeCreated.Add(3 * time.Second), "stdout", "ticking"},
	}
	return lab, svc
}

func logsURL(p *fakeProject, svc *fakeService) string { return servicesURL(p) + "/" + svc.id + "/logs" }

func TestLogsPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, svc := withLogsLab(api)
	admin := signedInAs(t, api, adminEmail)
	page := logsURL(lab, svc)

	// The drawer links to the logs, whose page has the filter, 200 lines
	// followed from both streams, and the viewer, which follows its
	// stream, with the same filter, and a download, which never follows.
	checkHTML(t, "GET the drawer", admin.get(servicesURL(lab)+"/"+svc.id), `<a href="`+page+`" class="link">Logs</a>`)
	rec := admin.get(page)
	checkPage(t, "GET the logs", rec, http.StatusOK, "Logs of", "Nothing is stored.")
	checkHTML(t, "GET the logs", rec, `<title>Logs of hello_web · Lab · mylab</title>`,
		`<form method="get" action="`+page+`"`, `value="200"`, `<option value="true" selected>Follow the new lines</option>`,
		`<input id="stream-stdout" name="stream" value="stdout" type="checkbox" class="peer checkbox" checked>`,
		`<input id="stream-stderr" name="stream" value="stderr" type="checkbox" class="peer checkbox" checked>`,
		`<script type="module" src="`+staticPath("log-viewer.js")+`"></script>`,
		`<div hx-ext="sse" sse-connect="`+page+`/events?follow=true&amp;tail=200" sse-close="end">`,
		`<log-viewer max-lines="10000" class="block space-y-2">`,
		`<div id="log-lines" data-lines sse-swap="lines" hx-swap="beforeend" role="log" aria-live="off" aria-label="Log lines" tabindex="0"`,
		`<div id="log-end" sse-swap="end"></div>`,
		`<a href="`+page+`/download?tail=200" class="link" download>Download as text</a>`,
		`<a href="`+servicesURL(lab)+`/`+svc.id+`" class="link">The service</a>`)

	// A filter is a link, which the stream and the download take.
	rec = admin.get(page + "?" + url.Values{"tail": {"1000"}, "since": {"1h"}, "follow": {"false"}, "stream": {"stderr"}}.Encode())
	checkHTML(t, "GET the logs, filtered", rec,
		`sse-connect="`+page+`/events?follow=false&amp;since=1h&amp;stream=stderr&amp;tail=1000"`,
		`<a href="`+page+`/download?since=1h&amp;stream=stderr&amp;tail=1000" class="link" download>`,
		`<option value="false" selected>Stop at the latest</option>`)
	if strings.Contains(rec.Body.String(), `value="stdout" type="checkbox" class="peer checkbox" checked`) {
		t.Error("GET the logs, filtered: stdout checked, want only stderr")
	}

	// A filter that the API would refuse shows its errors, and no viewer.
	rec = admin.get(page + "?" + url.Values{"tail": {"lots"}, "since": {"yesterday"}, "until": {"2h"}}.Encode())
	checkPage(t, "GET the logs, invalid", rec, http.StatusUnprocessableEntity, "Logs not shown.",
		"Lines must be a whole number from 0 to 10,000.", "Since must be an RFC 3339 time")
	if strings.Contains(rec.Body.String(), "sse-connect") {
		t.Error("GET the logs, invalid: a stream, want none")
	}
	checkPage(t, "GET the logs, since after until", admin.get(page+"?"+url.Values{"tail": {"5"}, "since": {"1h"}, "until": {"2h"}}.Encode()),
		http.StatusUnprocessableEntity, "Until must not be earlier than since.")

	// The log reader, who doesn't see the cluster, gets the page by the
	// service's ID; a service that's gone goes to the list, for those who
	// see it; the monitor and the member, without logs.read, get 403s.
	rec = signedInAs(t, api, logReaderEmail).get(page)
	checkHTML(t, "GET the logs, as the log reader", rec, `<title>Logs of `+svc.id+` · Lab · mylab</title>`)
	if strings.Contains(rec.Body.String(), "The service</a>") {
		t.Error("GET the logs, as the log reader: a link to the drawer, want none")
	}
	checkRedirect(t, "GET the logs of a service that's gone", admin.get(servicesURL(lab)+"/gone0000000000000000000000/logs"), clusterURL(lab))
	checkPage(t, "GET the logs, as the monitor", signedInAs(t, api, monitorEmail).get(page), http.StatusForbidden, logsNotAllowed)
	checkPage(t, "GET the logs, as a member", signedInAs(t, api, memberEmail).get(page), http.StatusForbidden, logsNotAllowed)
}

func TestLogsStream(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, svc := withLogsLab(api)
	events := func(email, target string) []string {
		t.Helper()
		b := newBrowser(t, Config{}, api, nil)
		b.cookies[sessionCookie] = api.signIn(email)
		return streamEvents(b.getStream(target, nil))
	}

	// The lines come in the API's batches, with its IDs, as text: HTML
	// escaped, the terminal's escapes and control characters dropped,
	// stderr's marked; then the end, which says that's every line.
	got := events(adminEmail, logsURL(lab, svc)+"/events?tail=3&follow=false")
	if len(got) != 3 {
		t.Fatalf("GET the logs' stream: %q, want two batches and the end", got)
	}
	if !strings.HasPrefix(got[0], "id: 2026-03-14T09:26:02Z\nevent: lines\n") {
		t.Errorf("GET the logs' stream: the first batch %q", got[0])
	}
	first := strings.ReplaceAll(got[0], "\ndata: ", "")
	for _, want := range []string{
		`<div class="whitespace-pre-wrap wrap-anywhere"><span class="text-muted">2026-03-14T09:26:01Z</span> <span class="text-muted">out</span> <span class="text-muted">task1aaaaaaa</span> &lt;script&gt;alert(1)&lt;/script&gt;</div>`,
		`<span class="text-warning">err</span> <span class="text-muted">task1aaaaaaa</span> red alert</div>`,
	} {
		if !strings.Contains(first, want) {
			t.Errorf("GET the logs' stream: the first batch\n%s\ndoesn't contain\n%s", first, want)
		}
	}
	if !strings.HasPrefix(got[1], "id: 2026-03-14T09:26:03Z\nevent: lines\n") || !strings.Contains(got[1], "ticking") {
		t.Errorf("GET the logs' stream: the second batch %q", got[1])
	}
	if !strings.HasPrefix(got[2], "event: end\n") || !strings.Contains(html.UnescapeString(got[2]), "That's every line.") {
		t.Errorf("GET the logs' stream: the end %q", got[2])
	}

	// A part of the logs that the stream doesn't have is a warning
	// (LOG-03), before the end.
	svc.logsWarning = "Docker didn't send the logs of node vm-2 (node2aaaaaaaaaaaaaaaaaaaa) <b>"
	got = events(adminEmail, logsURL(lab, svc)+"/events?tail=1&follow=false")
	if len(got) != 3 || !strings.HasPrefix(got[1], "event: warning\n") ||
		!strings.Contains(html.UnescapeString(got[1]), "Some logs are missing.") ||
		!strings.Contains(got[1], "vm-2 (node2aaaaaaaaaaaaaaaaaaaa) &lt;b&gt;") || !strings.HasPrefix(got[2], "event: end\n") {
		t.Errorf("GET the logs' stream, with a warning: %q", got)
	}
	svc.logsWarning = ""

	// A stream that fails after it started says why.
	svc.logsFail = "the container is gone"
	got = events(adminEmail, logsURL(lab, svc)+"/events?tail=1&follow=true")
	if len(got) != 2 || !strings.Contains(got[1], "The logs stopped.") || !strings.Contains(got[1], "The container is gone.") {
		t.Errorf("GET the logs' stream, failing: %q", got)
	}
	svc.logsFail = ""

	// A stream that the API refuses to open ends at once, with why: a
	// cluster that's unavailable, a service that's gone.
	lab.cluster.fail = clusterNoManager
	got = events(adminEmail, logsURL(lab, svc)+"/events?tail=1")
	if len(got) != 1 || !strings.HasPrefix(got[0], "event: end\n") || !strings.Contains(got[0], "The cluster is unavailable.") {
		t.Errorf("GET the logs' stream, unavailable: %q", got)
	}
	lab.cluster.fail = ""
	got = events(adminEmail, servicesURL(lab)+"/gone0000000000000000000000/logs/events?tail=1")
	if len(got) != 1 || !strings.Contains(got[0], "The service is gone.") {
		t.Errorf("GET the logs' stream of a service that's gone: %q", got)
	}

	// The log reader follows; a member, without logs.read, gets the end.
	if got := events(logReaderEmail, logsURL(lab, svc)+"/events?tail=1&follow=false"); len(got) != 2 {
		t.Errorf("GET the logs' stream, as the log reader: %q", got)
	}
	if got := events(memberEmail, logsURL(lab, svc)+"/events"); len(got) != 1 || got[0] != "event: ended\ndata: not_allowed" {
		t.Errorf("GET the logs' stream, as a member: %q, want ended", got)
	}
}

func TestLogsDownload(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, svc := withLogsLab(api)
	admin := signedInAs(t, api, adminEmail)
	download := logsURL(lab, svc) + "/download"

	// The lines, as the API writes them, with its file name; the API gets
	// the filter, without follow.
	rec := admin.get(download + "?tail=2&stream=stdout")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="hello_web-20260314T092600Z.log"` ||
		rec.Body.String() != "2026-03-14T09:26:01Z stdout task1 <script>alert(1)</script>\n2026-03-14T09:26:03Z stdout task1 ticking\n" {
		t.Errorf("GET the download: %d, %q, %q", rec.Code, rec.Header().Get("Content-Disposition"), rec.Body.String())
	}
	calls := api.callsTo("/projects/" + lab.id + "/services/" + svc.id + "/logs/download")
	if q := calls[len(calls)-1].query; q != "stream=stdout&tail=2" {
		t.Errorf("GET the download: the API got %q", q)
	}

	// Without a tail, every line.
	if rec := admin.get(download); strings.Count(rec.Body.String(), "\n") != 4 {
		t.Errorf("GET the download of every line: %q", rec.Body.String())
	}

	// A filter that the API would refuse gets the page, with its errors;
	// a cluster that's unavailable, the error page; the member, the 403.
	checkPage(t, "GET the download, invalid", admin.get(download+"?since=yesterday"), http.StatusUnprocessableEntity, "Since must be an RFC 3339 time")
	lab.cluster.fail = clusterNoManager
	checkPage(t, "GET the download, unavailable", admin.get(download), http.StatusServiceUnavailable)
	lab.cluster.fail = ""
	checkPage(t, "GET the download, as a member", signedInAs(t, api, memberEmail).get(download), http.StatusForbidden, logsNotAllowed)
}

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                             "plain",
		"\x1b[1;31mbold red\x1b[0m":         "bold red",
		"\x1b]0;title\x07after":             "after",
		"tab\there\r":                       "tab\there",
		"bell\x07 and \x1b[2Kcleared":       "bell and cleared",
		"<b>html</b> stays text, for templ": "<b>html</b> stays text, for templ",
		"null\x00byte, del\x7f, c1\u0085":   "nullbyte, del, c1",
	} {
		if got := plainText(in); got != want {
			t.Errorf("plainText(%q) = %q, want %q", in, got, want)
		}
	}
}
