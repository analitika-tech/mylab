package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The users of the checks' tests: a reader of the alerts, a manager of the
// checks, without servers.exec, and one with it.
const (
	checkReaderEmail  = "reece@lab.test"
	checkManagerEmail = "mandy@lab.test"
	checkExecEmail    = "ezra@lab.test"
)

func checksURL(p *fakeProject) string { return "/projects/" + p.id + "/alerts/checks" }

// withChecksLab is withRunsLab's lab, with the three users of the checks,
// a URL check whose last run failed, and whose alert fires, and a command
// check on vm-1, as the SSH user, which never ran.
func withChecksLab(api *fakeAPI) (lab *fakeProject, web, data map[string]any) {
	lab, _, _, srv1, _ := withRunsLab(api)
	for email, perms := range map[string][]string{
		checkReaderEmail:  {"project.read", "alerts.read"},
		checkManagerEmail: {"project.read", "alerts.read", "alerts.checks.manage", "servers.read"},
		checkExecEmail:    {"project.read", "alerts.read", "alerts.checks.manage", "servers.read", "servers.exec"},
	} {
		role := strings.Split(email, "@")[0]
		api.addUser(email, role, "")
		api.addRole(role, "project", perms)
		lab.roles[email] = []string{role}
	}
	ran := time.Now().UTC().Add(-time.Minute)
	web = api.addCheck(lab, map[string]any{"name": "seaweedfs", "kind": "url", "method": "GET",
		"url": "http://10.0.0.5:9333/cluster/status", "expected_status": 200, "description": "SeaweedFS has a leader",
		"severity": "critical", "for_seconds": 120, "last_run_at": ran, "last_ok": false,
		"last_summary": "Check seaweedfs: HTTP 503, expected 200"})
	data = api.addCheck(lab, map[string]any{"name": "data", "kind": "command", "command": "mountpoint -q /data",
		"server_ids": []string{srv1.id}, "all": false, "no_root": true, "interval_seconds": 300})
	a := api.addAlert(lab.id, "custom_check", "critical", "firing", "seaweedfs", time.Now())
	a.targetType, a.targetID, a.targetName = "check", web["id"].(string), "seaweedfs"
	a.summary = "Check seaweedfs: HTTP 503, expected 200"
	return lab, web, data
}

// The Checks tab lists the project's checks, with what each checks, how
// often, its last run and its alert; for holders of alerts.checks.manage,
// New check, Run now, Edit, a command check's for holders of servers.exec
// alone, and Delete. A reader sees them, and changes none.
func TestChecksPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, web, data := withChecksLab(api)
	page := checksURL(lab)
	webID, dataID := web["id"].(string), data["id"].(string)

	rec := signedInAs(t, api, checkExecEmail).get(page)
	checkPage(t, "the checks", rec, http.StatusOK, "seaweedfs", "SeaweedFS has a leader",
		"http://10.0.0.5:9333/cluster/status", "GET, expects 200", "Every 1 min; fires after 2 min",
		"Check seaweedfs: HTTP 503, expected 200", "mountpoint -q /data", "on vm-1, as the SSH user",
		"Every 5 min; fires at once", "Not run yet")
	checkHTML(t, "the checks", rec,
		`<title>Checks · Lab · mylab</title>`,
		`<a href="/projects/`+lab.id+`/alerts" class="sidenav-link" aria-current="page">`,
		`<a href="/projects/`+lab.id+`/alerts" class="px-2 sm:px-4">Alerts</a>`,
		`<a href="`+page+`" class="px-2 sm:px-4" aria-current="page">Checks</a>`,
		`<a href="`+page+`/new?kind=url" class="btn btn-primary">New check</a>`,
		`<tr id="check-`+webID+`">`,
		`<form method="post" action="`+page+`/`+webID+`/run" class="inline">`,
		`<a href="`+page+`/`+webID+`/edit" class="btn btn-sm btn-ghost">`,
		`<a href="`+page+`/`+dataID+`/edit" class="btn btn-sm btn-ghost">`,
		`<a href="`+page+`/`+dataID+`/delete" class="btn btn-sm btn-danger-ghost">`)
	// The URL check's alert fires: its row links to it.
	if !strings.Contains(rec.Body.String(), `<a href="/alerts/alert-`) {
		t.Error("the checks: no link to the URL check's alert")
	}
	// The project's Alerts page links to its Checks tab.
	checkHTML(t, "the project's alerts", signedInAs(t, api, checkReaderEmail).get("/projects/"+lab.id+"/alerts"),
		`<a href="`+page+`" class="px-2 sm:px-4">Checks</a>`,
		`<a href="`+page+`#check-`+webID+`" class="link">Check seaweedfs</a>`)

	// Without servers.exec, a command check can't be edited.
	rec = signedInAs(t, api, checkManagerEmail).get(page)
	checkHTML(t, "the manager's checks", rec, `<a href="`+page+`/`+webID+`/edit"`)
	if strings.Contains(rec.Body.String(), `href="`+page+`/`+dataID+`/edit"`) {
		t.Error("the manager, without servers.exec, may edit a command check")
	}
	// A reader changes nothing.
	rec = signedInAs(t, api, checkReaderEmail).get(page)
	checkPage(t, "the reader's checks", rec, http.StatusOK, "seaweedfs", "data")
	for _, unwanted := range []string{"New check", "/run", "/edit", "/delete"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("the reader's checks have %s", unwanted)
		}
	}
	// Without alerts.read, the 403 page.
	lab.roles[checkReaderEmail] = []string{"viewer"}
	checkPage(t, "the checks without alerts.read", signedInAs(t, api, checkReaderEmail).get(page), http.StatusForbidden,
		"requires the permission alerts.read")
}

// New check creates a URL check, or a command check for a holder of
// servers.exec, with the form's fields as the API's, and says what the API
// refused beside its field.
func TestCreateCheck(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _ := withChecksLab(api)
	page := checksURL(lab)
	b := signedInAs(t, api, checkExecEmail)

	rec := b.get(page + "/new")
	checkPage(t, "the new URL check", rec, http.StatusOK, "New check")
	checkHTML(t, "the new URL check", rec, `<form method="post" action="`+page+`/new?kind=url"`, `name="url"`,
		`name="expected_status" type="text" value="200"`, `name="interval_seconds" type="text" value="60"`,
		`<a href="`+page+`/new?kind=command" class="px-2 sm:px-4">Command</a>`)
	form := map[string]string{"name": "minio", "url": "http://10.0.0.6:9000/minio/health/live", "method": "HEAD",
		"expected_status": "200", "interval_seconds": "30", "for_seconds": "60", "timeout_seconds": "5",
		"severity": "critical", "description": ""}
	rec = b.post(page+"/new?kind=url", form)
	calls := api.callsTo("/projects/" + lab.id + "/alert-checks")
	last := calls[len(calls)-1]
	for _, want := range []string{`"kind":"url"`, `"name":"minio"`, `"method":"HEAD"`, `"expected_status":200`,
		`"interval_seconds":30`, `"for_seconds":60`, `"timeout_seconds":5`, `"severity":"critical"`} {
		if last.method != http.MethodPost || !strings.Contains(last.body, want) {
			t.Errorf("the creation's body %s lacks %s", last.body, want)
		}
	}
	if strings.Contains(last.body, "description") {
		t.Errorf("the creation sent an empty description: %s", last.body)
	}
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, page+"#check-check-") {
		t.Fatalf("the creation: %d to %s", rec.Code, loc)
	}
	checkPage(t, "after the creation", b.get(page), http.StatusOK, "Check minio created.", "minio")

	// What the API refuses, beside its field.
	form["name"], form["interval_seconds"] = "Bad_Name", "10"
	rec = b.post(page+"/new?kind=url", form)
	checkPage(t, "an invalid check", rec, http.StatusUnprocessableEntity, "Check not created.",
		"Name isn't a DNS label.", "Interval (seconds) is from 30 to 86400 seconds.")
	form["name"], form["interval_seconds"] = "minio", "30"
	checkPage(t, "a name that's taken", b.post(page+"/new?kind=url", form), http.StatusConflict,
		"Another check of the project has this name.")
	n := len(api.callsTo("/projects/" + lab.id + "/alert-checks"))
	form["interval_seconds"] = "soon"
	checkPage(t, "an interval that isn't a number", b.post(page+"/new?kind=url", form), http.StatusUnprocessableEntity,
		"Interval (seconds) must be a whole number.")
	if len(api.callsTo("/projects/"+lab.id+"/alert-checks")) != n {
		t.Error("a form with a bad number called the API")
	}

	// A command check, on a server, as the SSH user.
	srv2 := lab.servers[1]
	rec = b.get(page + "/new?kind=command")
	checkHTML(t, "the new command check", rec, `name="command"`, `name="server_id" value="`+srv2.id+`"`,
		`<input id="check-all" name="all" value="1" type="checkbox" class="peer checkbox" checked`)
	b.post(page+"/new?kind=command", map[string]string{"name": "data-2", "command": "mountpoint -q /data",
		"server_id": srv2.id, "no_root": "1", "interval_seconds": "300", "for_seconds": "0", "timeout_seconds": "10",
		"severity": "warning"})
	calls = api.callsTo("/projects/" + lab.id + "/alert-checks")
	last = calls[len(calls)-1]
	for _, want := range []string{`"kind":"command"`, `"command":"mountpoint -q /data"`, `"server_ids":["` + srv2.id + `"]`,
		`"all":false`, `"no_root":true`} {
		if !strings.Contains(last.body, want) {
			t.Errorf("the command check's body %s lacks %s", last.body, want)
		}
	}

	// Without servers.exec, no command check; without alerts.checks.manage,
	// no check.
	manager := signedInAs(t, api, checkManagerEmail)
	checkPage(t, "a command check without servers.exec", manager.get(page+"/new?kind=command"), http.StatusForbidden,
		"requires the permission servers.exec too")
	if strings.Contains(manager.get(page+"/new").Body.String(), "kind=command") {
		t.Error("the manager, without servers.exec, has the Command kind")
	}
	checkPage(t, "a check without alerts.checks.manage", signedInAs(t, api, checkReaderEmail).get(page+"/new"),
		http.StatusForbidden, "requires the permission alerts.checks.manage")
}

// Edit shows the check's values, sends the fields that changed alone, and
// a command check's needs servers.exec.
func TestEditCheck(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, web, data := withChecksLab(api)
	page := checksURL(lab)
	webID, dataID := web["id"].(string), data["id"].(string)
	b := signedInAs(t, api, checkExecEmail)

	rec := b.get(page + "/" + webID + "/edit")
	checkPage(t, "the URL check's form", rec, http.StatusOK, "Edit check seaweedfs", "Its kind can")
	checkHTML(t, "the URL check's form", rec, `name="name" type="text" value="seaweedfs"`,
		`name="url" type="text" value="http://10.0.0.5:9333/cluster/status"`, `name="for_seconds" type="text" value="120"`,
		`<option value="critical" selected>`)
	form := map[string]string{"name": "seaweedfs", "url": "http://10.0.0.5:9333/cluster/status", "method": "GET",
		"expected_status": "204", "interval_seconds": "60", "for_seconds": "120", "timeout_seconds": "10",
		"severity": "critical", "description": "SeaweedFS has a leader"}
	rec = b.post(page+"/"+webID+"/edit", form)
	checkRedirect(t, "the change", rec, page+"#check-"+webID)
	calls := api.callsTo("/projects/" + lab.id + "/alert-checks/" + webID)
	if last := calls[len(calls)-1]; last.method != http.MethodPatch || last.body != `{"expected_status":204}` {
		t.Errorf("the change sent %s %s", last.method, last.body)
	}
	checkPage(t, "after the change", b.get(page), http.StatusOK, "Check seaweedfs changed.", "GET, expects 204")

	// Nothing changed: no call.
	n := len(api.callsTo("/projects/" + lab.id + "/alert-checks/" + webID))
	checkRedirect(t, "no change", b.post(page+"/"+webID+"/edit", form), page+"#check-"+webID)
	if len(api.callsTo("/projects/"+lab.id+"/alert-checks/"+webID)) != n+1 {
		t.Error("a form without changes called PATCH")
	}

	// A command check: All servers replaces its server.
	rec = b.get(page + "/" + dataID + "/edit")
	checkHTML(t, "the command check's form", rec, `name="command"`, `name="no_root" value="1" type="checkbox" class="peer checkbox" checked`)
	b.post(page+"/"+dataID+"/edit", map[string]string{"name": "data", "command": "mountpoint -q /data", "all": "1",
		"no_root": "1", "interval_seconds": "300", "for_seconds": "0", "timeout_seconds": "10", "severity": "warning"})
	calls = api.callsTo("/projects/" + lab.id + "/alert-checks/" + dataID)
	if last := calls[len(calls)-1]; last.method != http.MethodPatch || last.body != `{"all":true}` {
		t.Errorf("all servers sent %s %s", last.method, last.body)
	}
	checkPage(t, "a command check's form without servers.exec", signedInAs(t, api, checkManagerEmail).get(page+"/"+dataID+"/edit"),
		http.StatusForbidden, "requires the permission servers.exec too")
}

// Run now makes the check run, and Delete asks first, then deletes it.
func TestRunAndDeleteCheck(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, web, _ := withChecksLab(api)
	page := checksURL(lab)
	webID := web["id"].(string)
	b := signedInAs(t, api, checkManagerEmail)

	checkRedirect(t, "Run now", b.post(page+"/"+webID+"/run", nil), page+"#check-"+webID)
	calls := api.callsTo("/projects/" + lab.id + "/alert-checks/" + webID + "/run")
	if len(calls) != 1 || calls[0].method != http.MethodPost {
		t.Errorf("Run now called %v", calls)
	}
	checkPage(t, "after Run now", b.get(page), http.StatusOK, "Check seaweedfs runs now.")

	rec := b.get(page + "/" + webID + "/delete")
	checkPage(t, "Delete check", rec, http.StatusOK, "Delete check seaweedfs", "http://10.0.0.5:9333/cluster/status")
	checkHTML(t, "Delete check", rec, `<form method="post" action="`+page+`/`+webID+`/delete"`)
	checkRedirect(t, "the deletion", b.post(page+"/"+webID+"/delete", nil), page)
	rec = b.get(page)
	checkPage(t, "after the deletion", rec, http.StatusOK, "Check deleted.")
	if strings.Contains(rec.Body.String(), "check-"+webID) {
		t.Error("the deleted check is still listed")
	}

	// A reader may do neither.
	reader := signedInAs(t, api, checkReaderEmail)
	checkPage(t, "the reader's Delete check", reader.get(page+"/"+webID+"/delete"), http.StatusForbidden)
}
