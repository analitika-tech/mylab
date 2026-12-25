package web

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

func containerSessionsURL(p *fakeProject) string { return "/projects/" + p.id + "/container-sessions" }

func TestContainerSessionList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withTerminalLab(api)
	list := containerSessionsURL(lab)
	api.addContainerSession(lab, operatorEmail, fakeCreated, "exited", new(0))
	idle := api.addContainerSession(lab, adminEmail, fakeCreated.Add(time.Hour), "idle_timeout", nil)
	api.addContainerSession(lab, operatorEmail, fakeCreated.Add(2*time.Hour), "error", nil)
	admin := signedInAs(t, api, adminEmail)
	operatorB := signedInAs(t, api, operatorEmail)

	// A holder of container_sessions.manage sees everyone's, newest first,
	// with who opened each, and the user filter; a page at a time.
	rec := admin.get(list)
	checkPage(t, "GET the sessions", rec, http.StatusOK, "Container sessions", "Everyone's sessions in the project's containers")
	checkHTML(t, "GET the sessions", rec, `<title>Container sessions · Lab · mylab</title>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`,
		`<th scope="col" class="min-w-48">User</th>`, `<option value="" selected>Anyone</option>`,
		`<option value="`+fakeUserID(adminEmail)+`">You</option>`, `<option value="`+fakeUserID(operatorEmail)+`">Otto Operator</option>`,
		`<a href="`+servicesURL(lab)+`/svc1hello0000000000000000" class="link font-mono text-code-02">hello_web</a>`,
		`<span class="block helper">Task task1</span>`, ">Older sessions</a>")
	rows := tableRows(rec)
	if len(rows) != 2 || !strings.Contains(rows[0], "Otto Operator") || !strings.Contains(rows[0], "Failed") ||
		!strings.Contains(rows[1], "You") || !strings.Contains(rows[1], "No input for too long") ||
		!strings.Contains(rows[1], "1m 30s") || !strings.Contains(rows[1], "1.5 KiB in, 1.5 KiB out") {
		t.Errorf("GET the sessions: rows %q", rows)
	}
	if strings.Contains(rec.Body.String(), `/end">`) {
		t.Error("GET the sessions: End on an ended session")
	}
	rec = admin.get(list + "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(idle.id)))
	checkHTML(t, "GET the older sessions", rec, "Exited with code 0", ">Newest sessions</a>")

	// The filter: the API gets it, and an empty list says so.
	rec = admin.get(list + "?status=active&user_id=" + fakeUserID(operatorEmail))
	checkPage(t, "GET the active sessions", rec, http.StatusOK, "No sessions match the filters.")
	calls := api.callsTo("/projects/" + lab.id + "/container-sessions")
	if q := calls[len(calls)-1].query; q != "limit=50&status=active&user_id=u-operator%40lab.test" {
		t.Errorf("GET the active sessions: the API got %q", q)
	}

	// Without container_sessions.manage, your own only, without the user
	// filter, which the query can't set.
	rec = operatorB.get(list + "?user_id=" + fakeUserID(adminEmail))
	checkPage(t, "GET the sessions, as the operator", rec, http.StatusOK, "Your sessions in the project's containers")
	if body := rec.Body.String(); strings.Contains(body, ">User</th>") || strings.Contains(body, "Anyone") {
		t.Error("GET the sessions, as the operator: the user filter")
	}
	calls = api.callsTo("/projects/" + lab.id + "/container-sessions")
	if q := calls[len(calls)-1].query; q != "limit=50" {
		t.Errorf("GET the sessions, as the operator: the API got %q", q)
	}
	if rows := tableRows(rec); len(rows) != 2 || strings.Contains(rows[0]+rows[1], "idle") {
		t.Errorf("GET the sessions, as the operator: rows %q", rows)
	}

	// Without container_sessions.create: no link, and the 403 page.
	monitor := signedInAs(t, api, monitorEmail)
	if strings.Contains(monitor.get(servicesURL(lab)).Body.String(), list) {
		t.Error("GET the services, as the monitor: the link to the container sessions")
	}
	checkPage(t, "GET the sessions, as the monitor", monitor.get(list), http.StatusForbidden,
		"Seeing container sessions requires the permission container_sessions.create.")
}

func TestEndContainerSession(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _ := withTerminalLab(api)
	srv := terminalServer(t, api)
	list := containerSessionsURL(lab)
	admin := signedInAs(t, api, adminEmail)

	// The operator's terminal, open in task1.
	tc := openTerminal(t, srv, "/projects/"+lab.id+"/tasks/task1/terminal/session", api.signIn(operatorEmail))
	started, _, _ := tc.next()
	path := list + "/" + started.SessionID + "/end"

	// The admin sees it active, with End, which posts the list's filter.
	rec := admin.get(list + "?status=active")
	checkHTML(t, "GET the active sessions", rec, `<form method="post" action="`+path+`">`,
		`<input type="hidden" name="status" value="active">`,
		`End<span class="sr-only"> the session of Otto Operator in hello_web</span>`)
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], "Active") || strings.Contains(rows[0], " in, ") {
		t.Errorf("GET the active sessions: rows %q", rows)
	}

	// The operator may not end the admin's: a 404, as the API's.
	checkPage(t, "POST End, as another user", signedInAs(t, api, operatorEmail).post(list+"/cs-9999/end", nil),
		http.StatusNotFound, "The project has no container session with the ID.")

	// The admin ends it: back to the list, with its filter, which says so,
	// and the operator's terminal shows that it ended.
	rec = admin.post(path, map[string]string{"status": "active"})
	checkRedirect(t, "POST End", rec, list+"?status=active")
	checkPage(t, "GET the sessions after End", admin.get(list), http.StatusOK, "Session ended.", "Ended by you")
	end := tc.expectEnd("the ended session's terminal", "terminated", "It was ended from the list of container sessions.")
	if !strings.HasPrefix(end.Notice, `<div role="alert" class="notice notice-warning">`) {
		t.Errorf("the ended session's terminal: the notice %s", end.Notice)
	}

	// Ending it again ends nothing, and says so as well.
	checkRedirect(t, "POST End again", admin.post(path, nil), list)
	checkPage(t, "POST End, as the monitor", signedInAs(t, api, monitorEmail).post(path, nil), http.StatusForbidden,
		"Seeing container sessions requires the permission container_sessions.create.")
}
