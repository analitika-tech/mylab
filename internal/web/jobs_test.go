package web

import (
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// The users of the jobs' tests (UI-52), besides the fake's admin, who owns
// Lab, and its member, whose maintainer role in the fake holds no jobs.*:
// a maintainer, who manages jobs, as the seeded maintainer does; an
// operator, who reads them and runs them now; and a viewer, who reads
// them. Only the maintainer reads the members, and so the owner's name.
const (
	jobMaintainerEmail = "mia@lab.test"
	jobOperatorEmail   = "otis@lab.test"
	jobViewerEmail     = "vera@lab.test"
	jobMaintainerName  = "Mia Maintainer"
)

// withJobsLab returns the runs' lab, Lab, with Ping and Greet, and its two
// servers, and adds the jobs' users and roles.
func withJobsLab(api *fakeAPI) (lab *fakeProject, greet, ping *fakePlaybook, srv1, srv2 *fakeServer) {
	lab, greet, ping, srv1, srv2 = withRunsLab(api)
	api.addUser(jobMaintainerEmail, jobMaintainerName, "")
	api.addUser(jobOperatorEmail, "Otis Operator", "")
	api.addUser(jobViewerEmail, "Vera Viewer", "")
	api.addRole("job-maintainer", "project", []string{"project.read", "members.read", "servers.read", "variables.read", "variables.create",
		"playbooks.read", "playbook_runs.read", "playbook_runs.execute", "jobs.read", "jobs.manage"})
	api.addRole("job-operator", "project", []string{"project.read", "playbooks.read", "playbook_runs.read", "playbook_runs.execute", "jobs.read"})
	api.addRole("job-viewer", "project", []string{"project.read", "playbooks.read", "playbook_runs.read", "jobs.read"})
	lab.roles[jobMaintainerEmail] = []string{"job-maintainer"}
	lab.roles[jobOperatorEmail] = []string{"job-operator"}
	lab.roles[jobViewerEmail] = []string{"job-viewer"}
	return lab, greet, ping, srv1, srv2
}

func jobsURL(p *fakeProject) string           { return "/projects/" + p.id + "/jobs" }
func jobURL(p *fakeProject, id string) string { return jobsURL(p) + "/" + id }

// fakeFire returns a job's last fire, as the API shows it.
func fakeFire(outcome, runID, code, message string) map[string]any {
	f := map[string]any{"at": fakeCreated.Add(30 * time.Minute), "outcome": outcome, "run_id": nil, "error": nil}
	if runID != "" {
		f["run_id"] = runID
	}
	if code != "" {
		f["error"] = map[string]string{"code": code, "message": message}
	}
	return f
}

func TestJobList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, _, _ := withJobsLab(api)
	list := jobsURL(lab)

	rec := signedInAs(t, api, jobViewerEmail).get(list)
	checkPage(t, "GET the jobs, without any", rec, http.StatusOK, "The project has no jobs yet.")
	checkHTML(t, "GET the jobs, without any", rec, `<title>Jobs · Lab · mylab</title>`,
		`<a href="`+list+`" class="sidenav-link" aria-current="page">`)
	if contains(rec, "New job") {
		t.Error("GET the jobs, as a viewer: New job, want none without jobs.manage")
	}

	done := api.addRun(lab, ping, modeRun, runSucceeded)
	busy := api.addRun(lab, ping, modeRun, runRunning)
	nightly := api.addJob(lab, "nightly", ping, fakeJobOptions{zone: "Europe/Sarajevo", lastFire: fakeFire(fireStarted, done.id, "", "")})
	waiter := api.addJob(lab, "waiter", ping, fakeJobOptions{schedule: "*/15 * * * *", lastFire: fakeFire(fireWaiting, busy.id, "", "")})
	lost := api.addJob(lab, "lost", ping, fakeJobOptions{reason: pausedPermissionLost,
		lastFire: fakeFire(fireRefused, "", "variables_missing", "neither the project nor the platform has TARGET")})
	paused := api.addJob(lab, "paused", ping, fakeJobOptions{reason: pausedByUser, pausedBy: jobMaintainerEmail})
	token := api.addJob(lab, "token", nil, fakeJobOptions{kind: jobKindBuiltin, ref: "swarm-cluster", reason: pausedTokenEnded})

	// The list follows next_cursor, in the order of the names, each with
	// its playbook, its schedule and time zone, its next run, how it last
	// fired, and its owner: the viewer, who may not read the members, sees
	// the owner's email address.
	viewer := signedInAs(t, api, jobViewerEmail)
	rec = viewer.get(list)
	checkPage(t, "GET the jobs", rec, http.StatusOK)
	rows := tableRows(rec)
	if len(rows) != 5 {
		t.Fatalf("GET the jobs: %d rows, want 5", len(rows))
	}
	for i, want := range [][]string{
		{">lost</a>", `<span class="tag">Paused</span>`, "Paused: " + adminEmail + " can no longer run playbooks in this project.",
			"> Refused</span>", ">variables_missing</span>"},
		{">nightly</a>", ">Ping", ">0 2 * * *</span>", ">Europe/Sarajevo</span>", `<relative-time><time datetime="2026-12-22T01:00:00Z"`,
			`<a href="` + runURL(lab, done.id) + `" class="link">Started</a>`, "Succeeded", adminEmail},
		{">paused</a>", "Paused by User " + shortID(fakeUserID(jobMaintainerEmail)) + ", <span><script", "</relative-time></span>.</p>"},
		{">token</a>", ">Swarm cluster", `<span class="tag">Built-in</span>`, "Paused: the access token it was set up with has ended."},
		{">waiter</a>", "Waiting for", `<a href="` + runURL(lab, busy.id) + `" class="link">this playbook's run in progress</a>`},
	} {
		for _, h := range want {
			if !strings.Contains(rows[i], h) {
				t.Errorf("GET the jobs: row %d doesn't contain %s", i, h)
			}
		}
	}
	for _, j := range []*fakeJob{nightly, waiter, lost, paused, token} {
		checkHTML(t, "GET the jobs", rec, `<a href="`+jobURL(lab, j.id)+`" class="link">`+j.name+`</a>`)
	}

	// The maintainer, who reads the members, sees the owner's name, and New
	// job, which keeps the list's filter.
	maint := signedInAs(t, api, jobMaintainerEmail)
	rec = maint.get(list + "?playbook=project:" + ping.id + "&paused=false")
	checkPage(t, "GET the running jobs of Ping", rec, http.StatusOK, adminEmail)
	if rows := tableRows(rec); len(rows) != 2 || !strings.Contains(rows[0], ">nightly</a>") || !strings.Contains(rows[1], ">waiter</a>") {
		t.Errorf("GET the running jobs of Ping: %d rows, want nightly and waiter", len(rows))
	}
	calls := callsOf(api, http.MethodGet, jobsAPIPath(lab.id))
	q, _ := url.ParseQuery(calls[len(calls)-1].query)
	if q.Get("playbook_id") != ping.id || q.Get("paused") != "false" {
		t.Errorf("GET the running jobs of Ping: the API got %v", q)
	}
	checkHTML(t, "GET the running jobs of Ping", rec,
		`<a href="`+html.EscapeString(list+"/new?paused=false&playbook=project%3A"+ping.id)+`" class="btn btn-primary">New job</a>`,
		`<option value="project:`+ping.id+`" selected>Ping</option>`, `<option value="false" selected>Not paused</option>`,
		`<optgroup label="Built-in playbooks">`, `<a href="`+list+`" class="btn btn-ghost">Clear</a>`)
	rec = maint.get(list + "?playbook=nope&paused=maybe")
	if len(tableRows(rec)) != 5 {
		t.Error("GET the jobs with filters that aren't ones: want them left out")
	}

	// The member, who may not read jobs, gets the 403 page, without a call,
	// and no link.
	calls = callsOf(api, http.MethodGet, jobsAPIPath(lab.id))
	member := signedInAs(t, api, memberEmail)
	checkPage(t, "GET the jobs, as a member", member.get(list), http.StatusForbidden, jobsNotAllowed)
	if len(callsOf(api, http.MethodGet, jobsAPIPath(lab.id))) != len(calls) {
		t.Error("GET the jobs, as a member: a call of the API, want none")
	}
	if strings.Contains(member.get("/projects/"+lab.id).Body.String(), `href="`+list+`"`) {
		t.Error("the overview, as a member: a link to Jobs, want none without jobs.read")
	}
}

func TestNewJob(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, greet, ping, srv1, _ := withJobsLab(api)
	form := jobsURL(lab) + "/new"

	// Those who may not create a job get the 403 page, without a call.
	for _, email := range []string{jobOperatorEmail, jobViewerEmail, memberEmail} {
		calls := len(api.calls)
		checkPage(t, "GET New job, as "+email, signedInAs(t, api, email).get(form), http.StatusForbidden, manageJobNotAllowed)
		checkPage(t, "POST New job, as "+email, signedInAs(t, api, email).post(form, nil), http.StatusForbidden, manageJobNotAllowed)
		for _, c := range api.calls[calls:] {
			if strings.Contains(c.path, "/jobs") {
				t.Errorf("New job, as %s: the API got %s %s, want no call of the jobs", email, c.method, c.path)
			}
		}
	}

	// New job is a drawer over the list, with the playbook of the list's
	// filter filled in, as Schedule… opens it; Apply, UTC and the time
	// zones' list; and the region of the next times, which follows the
	// fields, on a live page.
	maint := signedInAs(t, api, jobMaintainerEmail)
	target := form + "?playbook=project:" + ping.id
	rec := maint.get(target)
	checkPage(t, "GET New job", rec, http.StatusOK, "Type a schedule, or fill one in with a preset, to see its next times.")
	checkHTML(t, "GET New job", rec, `<title>New job · Lab · mylab</title>`,
		`<aside id="job-drawer" aria-labelledby="job-drawer-title"`, `<h2 id="job-drawer-title" class="text-heading-03">New job</h2>`,
		`<a href="`+html.EscapeString(jobsURL(lab)+"?playbook=project%3A"+ping.id)+`" class="btn btn-ghost shrink-0">`,
		`<option value="project:`+ping.id+`" selected>Ping</option>`, `<option value="run" selected>Apply: make the changes</option>`,
		`name="time_zone" type="text" value="UTC" class="field" autocomplete="off" autocapitalize="none" spellcheck="false" list="time-zones"`,
		`<datalist id="time-zones"><option value="UTC"></option>`, `<option value="Europe/Sarajevo"></option>`,
		`hx-get="/projects/`+lab.id+`/jobs/schedule-preview"`, `hx-include="#schedule, #time_zone"`,
		`htmx.min.js`, `local-time.js`, `A secret belongs in a secret variable`,
		`<button type="submit" name="preview" value="1" formaction="`+html.EscapeString(target)+`#schedule-preview"`)
	if !strings.Contains(rec.Body.String(), `name="server_id" value="`+srv1.id+`"`) {
		t.Error("GET New job: the servers, want a checkbox each for one who reads them")
	}

	// Fill in schedule fills it in from the presets, and Show next times
	// shows the times in the job's time zone and in UTC, saving nothing.
	values := url.Values{"name": {"nightly"}, "playbook": {"project:" + ping.id}, "schedule": {""},
		"time_zone": {"Europe/Sarajevo"}, "mode": {"run"}, "preset": {"weekly"}, "preset_weekday": {"1"},
		"preset_at": {"03:30"}, "fill": {"1"}}
	rec = maint.postValues(target, values)
	checkPage(t, "POST Fill in schedule", rec, http.StatusOK, "Mon 2026-12-28 03:30 CET", "2026-12-28 02:30 UTC")
	checkHTML(t, "POST Fill in schedule", rec, "In the job's time zone, Europe/Sarajevo, then in UTC<span data-local hidden>")
	checkHTML(t, "POST Fill in schedule", rec, `name="schedule" type="text" value="30 3 * * 1"`)
	values.Set("preset_at", "25:00")
	rec = maint.postValues(target, values)
	checkPage(t, "POST Fill in schedule at 25:00", rec, http.StatusUnprocessableEntity, "At must be a time of day, HH:MM, such as 02:00.")
	values.Del("fill")
	values.Set("schedule", "0 2 * * *")
	values.Set("preview", "1")
	checkPage(t, "POST Show next times", maint.postValues(target, values), http.StatusOK, "Tue 2026-12-22 02:00 CET", "2026-12-22 01:00 UTC")
	if len(callsOf(api, http.MethodPost, jobsAPIPath(lab.id))) != 0 {
		t.Fatal("Fill in and Show next times: a job created, want none")
	}
	values.Del("preview")

	// What the API refuses shows at its field, with the API's text, and the
	// notice has the code.
	for _, tc := range []struct {
		name, field, value string
		status             int
		texts              []string
	}{
		{"a name that isn't a DNS label", "name", "Night Ly", http.StatusUnprocessableEntity,
			[]string{"Name isn't a DNS label: 1 to 63 lowercase letters", "validation_failed"}},
		{"a schedule of 4 fields", "schedule", "0 2 * *", http.StatusUnprocessableEntity,
			[]string{"Schedule has 4 fields: give 5, minute, hour, day of the month, month and day of the week, without seconds.", "schedule_invalid"}},
		{"a time zone that isn't one", "time_zone", "Mars/Olympus", http.StatusUnprocessableEntity,
			[]string{"Time zone isn't an IANA time zone: Mars/Olympus.", "time_zone_invalid"}},
		{"extra vars with a reserved key", "extra_vars", `{"mylab_x": 1}`, http.StatusUnprocessableEntity,
			[]string{"Extra vars: mylab_x is reserved", "extra_var_reserved"}},
		{"extra vars that aren't an object", "extra_vars", `[1]`, http.StatusUnprocessableEntity,
			[]string{`Extra vars must be a JSON object, such as {"app_version": "1.2"}.`}},
		{"a timeout that isn't minutes", "timeout", "soon", http.StatusUnprocessableEntity,
			[]string{"Timeout must be a whole number of minutes, 1 at least."}},
		{"no playbook", "playbook", "", http.StatusUnprocessableEntity, []string{"Choose the playbook that the job runs."}},
		{"a server that's gone", "server_id", "srv-gone", http.StatusUnprocessableEntity,
			[]string{"A server that the form listed is no longer the project's: choose the servers again.", "unknown_servers"}},
		{"a playbook with a variable that's missing", "playbook", "project:" + greet.id, http.StatusUnprocessableEntity,
			[]string{"Job not created.", "The playbook or the extra vars reference variables", "TARGET", "variables_missing"}},
	} {
		v := url.Values{}
		for k, vs := range values {
			v[k] = slices.Clone(vs)
		}
		v.Set(tc.field, tc.value)
		rec := maint.postValues(target, v)
		checkPage(t, "POST New job with "+tc.name, rec, tc.status, tc.texts...)
		checkHTML(t, "POST New job with "+tc.name, rec, `<aside id="job-drawer"`)
	}
	api.addJob(lab, "taken", ping, fakeJobOptions{})
	v := url.Values{}
	for k, vs := range values {
		v[k] = vs
	}
	v.Set("name", "taken")
	checkPage(t, "POST New job with a name that's taken", maint.postValues(target, v), http.StatusConflict,
		"Name is another job's: choose another.", "job_name_taken")

	// A job is created as the maintainer, with what the form holds, and
	// the browser goes to its page.
	values.Set("extra_vars", "{\r\n  \"retain_days\": 14\r\n}")
	values.Set("timeout", "30")
	values["server_id"] = []string{srv1.id}
	values.Set("description", "Backs up.\r\nEvery night.")
	rec = maint.postValues(target, values)
	created := lab.jobs[len(lab.jobs)-1]
	checkRedirect(t, "POST New job", rec, jobURL(lab, created.id))
	body := lastBodyOf(t, api, http.MethodPost, jobsAPIPath(lab.id))
	for field, want := range map[string]string{
		"name": `"nightly"`, "playbook_id": `"` + ping.id + `"`, "schedule": `"0 2 * * *"`, "time_zone": `"Europe/Sarajevo"`,
		"mode": `"run"`, "server_ids": `["` + srv1.id + `"]`, "timeout_seconds": "1800", "extra_vars": `{"retain_days":14}`,
		"description": `"Backs up.\nEvery night."`,
	} {
		if body[field] != want {
			t.Errorf("POST New job: the API got %s %s, want %s", field, body[field], want)
		}
	}
	if created.ownerMail != jobMaintainerEmail {
		t.Errorf("POST New job: the owner is %s, want the maintainer", created.ownerMail)
	}
	checkPage(t, "GET the new job", maint.get(jobURL(lab, created.id)), http.StatusOK, "Job created.", "It runs as you, at the times of its schedule.")
}

func TestSchedulePreviewRegion(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, _, _, _ := withJobsLab(api)
	region := jobsURL(lab) + "/schedule-preview"
	viewer := signedInAs(t, api, jobViewerEmail)

	rec := viewer.get(region + "?schedule=" + url.QueryEscape("0 2 * * 1-5") + "&time_zone=Europe%2FSarajevo")
	checkPage(t, "GET the next times", rec, http.StatusOK, "Tue 2026-12-22 02:00 CET", "2026-12-22 01:00 UTC",
		"Mon 2026-12-28 02:00 CET")
	checkHTML(t, "GET the next times", rec, `<local-time zone="Europe/Sarajevo"`,
		`<time data-local-time datetime="2026-12-22T01:00:00Z">2026-12-22 01:00 UTC</time>`)
	if strings.Contains(rec.Body.String(), "<html") || strings.Contains(rec.Body.String(), "<script") {
		t.Error("GET the next times: a page, or a script, want the region's content alone")
	}
	// In UTC, the times show once.
	rec = viewer.get(region + "?schedule=%40daily&time_zone=")
	checkPage(t, "GET the next times in UTC", rec, http.StatusOK, "Tue 2026-12-22 00:00 UTC")
	checkHTML(t, "GET the next times in UTC", rec, "In UTC, the job's time zone<span data-local hidden>")
	if strings.Contains(rec.Body.String(), "2026-12-22 00:00 UTC</span>") {
		t.Error("GET the next times in UTC: each time twice, want once in UTC")
	}
	checkPage(t, "GET the next times of a schedule that isn't one", viewer.get(region+"?schedule=0+2&time_zone=UTC"),
		http.StatusOK, "Schedule has 2 fields")
	checkPage(t, "GET the next times in a zone that isn't one", viewer.get(region+"?schedule=0+2+*+*+*&time_zone=Nowhere"),
		http.StatusOK, "Time zone isn't an IANA time zone: Nowhere.")
	checkPage(t, "GET the next times of nothing", viewer.get(region+"?schedule=&time_zone=UTC"),
		http.StatusOK, "Type a schedule, or fill one in with a preset")
	checkPage(t, "GET the next times, as a member", signedInAs(t, api, memberEmail).get(region+"?schedule=%40daily"),
		http.StatusForbidden, jobsNotAllowed)
}

func TestJobPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, srv1, _ := withJobsLab(api)
	run := api.addRun(lab, ping, modeRun, runSucceeded)
	run.jobID, run.jobName = "pending", "nightly"
	j := api.addJob(lab, "nightly", ping, fakeJobOptions{zone: "Europe/Sarajevo", extraVars: `{"retain_days": 14}`,
		serverIDs: []string{srv1.id}, timeout: 1800, description: "Backs up the databases.",
		lastFire: fakeFire(fireStarted, run.id, "", "")})
	run.jobID = j.id
	page := jobURL(lab, j.id)

	// Everyone who reads jobs sees what the job is, its next runs in its
	// time zone and in UTC, its last fire, and its runs; only the
	// maintainer sees its extra vars' values, and the others their keys.
	for _, tc := range []struct {
		email                         string
		edit, pause, run, del, values bool
		owner                         string
		takeover                      bool
	}{
		{adminEmail, true, true, true, true, true, "You", false},
		{jobMaintainerEmail, true, true, true, true, true, adminEmail, true},
		{jobOperatorEmail, false, false, true, false, false, adminEmail, false},
		{jobViewerEmail, false, false, false, false, false, adminEmail, false},
	} {
		rec := signedInAs(t, api, tc.email).get(page)
		name := "GET the job, as " + tc.email
		checkPage(t, name, rec, http.StatusOK, "nightly", "Apply of Ping, at the times of its schedule, as its owner.",
			"Tue 2026-12-22 02:00 CET", "2026-12-22 01:00 UTC", tc.owner, "Version 1", hashOf(pingPlaybook),
			"Backs up the databases.", "30m 0s", "Europe/Sarajevo")
		checkHTML(t, name, rec, `<title>nightly · Lab · mylab</title>`,
			`<a href="`+runURL(lab, run.id)+`" class="link">Started</a>`,
			`<a href="`+html.EscapeString(runsURL(lab)+"?job_id="+j.id)+`" class="link">All its runs</a>`,
			`<a href="/projects/`+lab.id+`/playbooks/`+ping.id+`" class="link">Ping</a>`)
		for _, c := range []struct {
			has  bool
			html string
		}{
			{tc.edit, `<a href="` + page + `/edit" class="btn btn-secondary">Edit</a>`},
			{tc.pause, `action="` + page + `/pause"`},
			{tc.run, `action="` + page + `/run"`},
			{tc.del, `<a href="` + page + `/delete" class="btn btn-danger-ghost">Delete job</a>`},
			{tc.values, `&#34;retain_days&#34;: 14`},
			{!tc.values, `<li class="tag font-mono wrap-anywhere">retain_days</li>`},
			{tc.edit, `<li class="tag wrap-anywhere">vm-1</li>`},
			{tc.takeover, "This job will run as you from now on if you edit it: it runs as " + adminEmail + " now."},
		} {
			if strings.Contains(rec.Body.String(), c.html) != c.has {
				t.Errorf("%s: has %s is %v, want %v", name, c.html, !c.has, c.has)
			}
		}
		if !tc.values && strings.Contains(rec.Body.String(), "14") && strings.Contains(rec.Body.String(), "retain_days&#34;") {
			t.Errorf("%s: the extra vars' values, want their keys alone", name)
		}
	}

	// A job that the master paused says why, and one paused by a user who
	// and when; Resume, for those who may, says what it takes over.
	lost := api.addJob(lab, "lost", ping, fakeJobOptions{reason: pausedPermissionLost})
	rec := signedInAs(t, api, jobMaintainerEmail).get(jobURL(lab, lost.id))
	checkPage(t, "GET a job that lost its permission", rec, http.StatusOK,
		"Paused: "+adminEmail+" can no longer run playbooks in this project.",
		"This job will run as you from now on if you resume it or edit it: it runs as "+adminEmail+" now.")
	checkHTML(t, "GET a job that lost its permission", rec, "None while it's paused")
	checkHTML(t, "GET a job that lost its permission", rec, `action="`+jobURL(lab, lost.id)+`/resume"`)
	mine := api.addJob(lab, "mine", ping, fakeJobOptions{reason: pausedByUser, owner: jobMaintainerEmail})
	rec = signedInAs(t, api, jobMaintainerEmail).get(jobURL(lab, mine.id))
	checkPage(t, "GET the maintainer's paused job", rec, http.StatusOK, "Paused by you, ")
	if contains(rec, "This job will run as you") {
		t.Error("GET the maintainer's paused job: a takeover's note, want none for its owner")
	}

	// A job whose playbook changed since it was approved says so, with
	// Approve the current playbook and what changed, from a run of the
	// approved content.
	old := hashOf(pingPlaybook)
	ping.content, ping.version = pingPlaybook+"    - ansible.builtin.setup:\n", 2
	rec = signedInAs(t, api, jobMaintainerEmail).get(page)
	checkPage(t, "GET a job whose playbook changed", rec, http.StatusOK, "Its playbook changed since it was approved.",
		"Version 1 was approved, and it's version 2 now.", "Approve the current playbook", "ansible.builtin.setup:")
	checkHTML(t, "GET a job whose playbook changed", rec, `as <a href="`+runURL(lab, run.id)+`" class="link">a run of it</a> keeps it`)
	if j.hash != old {
		t.Fatal("the job's approved hash changed")
	}
	rec = signedInAs(t, api, jobViewerEmail).get(page)
	checkPage(t, "GET a job whose playbook changed, as a viewer", rec, http.StatusOK, "Its playbook changed since it was approved.")
	if contains(rec, "Approve the current playbook") {
		t.Error("GET a job whose playbook changed, as a viewer: Approve, want none")
	}
	// Approve names the content that the page showed (#231): Approve the
	// current playbook resumes the job with that hash, which approves it
	// as it is now, and takes it over. A resume without it, or with the hash
	// of content that changed again since, approves nothing.
	maint := signedInAs(t, api, jobMaintainerEmail)
	checkHTML(t, "GET a job whose playbook changed", maint.get(page),
		`<input type="hidden" name="approve_content_hash" value="`+hashOf(ping.content)+`">`)
	rec = maint.postValues(page+"/resume", url.Values{})
	checkPage(t, "POST Resume without an approval", rec, http.StatusConflict, "Job not resumed.", "playbook_changed",
		"review what changed now, below, and approve that.")
	rec = maint.postValues(page+"/resume", url.Values{"approve_content_hash": {old}})
	checkPage(t, "POST Approve of content that changed again", rec, http.StatusConflict, "playbook_changed")
	if j.hash != old || j.ownerMail == jobMaintainerEmail {
		t.Fatalf("the refused approvals changed the job: hash %s, owned by %s", j.hash, j.ownerMail)
	}
	checkRedirect(t, "POST Approve the current playbook",
		maint.postValues(page+"/resume", url.Values{"approve_content_hash": {hashOf(ping.content)}}), page)
	if j.hash != hashOf(ping.content) || j.version != 2 || j.ownerMail != jobMaintainerEmail {
		t.Errorf("POST Approve the current playbook: version %d, owned by %s, want 2, owned by the maintainer", j.version, j.ownerMail)
	}
	rec = maint.get(page)
	checkPage(t, "GET the job after Approve", rec, http.StatusOK, "Playbook approved.", "It runs as you from now on")
	if contains(rec, "Its playbook changed since it was approved.") {
		t.Error("GET the job after Approve: the playbook changed, want it approved")
	}

	// A job that doesn't exist is the 404 page; the member may not see one.
	checkPage(t, "GET a job that doesn't exist", signedInAs(t, api, jobViewerEmail).get(jobURL(lab, "job-9999")), http.StatusNotFound)
	checkPage(t, "GET the job, as a member", signedInAs(t, api, memberEmail).get(page), http.StatusForbidden, jobsNotAllowed)
}

func TestJobActions(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, _, _ := withJobsLab(api)
	j := api.addJob(lab, "nightly", ping, fakeJobOptions{})
	page := jobURL(lab, j.id)
	maint := signedInAs(t, api, jobMaintainerEmail)

	// Each action takes its permission: the 403 page, without a call.
	for _, tc := range []struct {
		email, action, message string
	}{
		{jobOperatorEmail, "/pause", pauseJobNotAllowed},
		{jobOperatorEmail, "/resume", manageJobNotAllowed},
		{jobOperatorEmail, "/delete", deleteJobNotAllowed},
		{jobViewerEmail, "/run", runJobNotAllowed},
		{jobOperatorEmail, "/edit", manageJobNotAllowed},
	} {
		calls := len(api.calls)
		checkPage(t, "POST "+tc.action+", as "+tc.email, signedInAs(t, api, tc.email).post(page+tc.action, nil), http.StatusForbidden, tc.message)
		for _, c := range api.calls[calls:] {
			if strings.Contains(c.path, "/jobs") {
				t.Errorf("POST %s, as %s: the API got %s %s, want no call of the jobs", tc.action, tc.email, c.method, c.path)
			}
		}
	}
	checkPage(t, "GET Delete job, as an operator", signedInAs(t, api, jobOperatorEmail).get(page+"/delete"), http.StatusForbidden, deleteJobNotAllowed)

	// Pause, by the maintainer, doesn't take the job over; Resume does.
	checkRedirect(t, "POST Pause", maint.post(page+"/pause", nil), page)
	if j.pausedAt == nil || j.pausedBy != fakeUserID(jobMaintainerEmail) || j.ownerMail != adminEmail {
		t.Errorf("POST Pause: paused by %q, owned by %s, want paused by the maintainer, owned by the admin", j.pausedBy, j.ownerMail)
	}
	checkPage(t, "GET the job after Pause", maint.get(page), http.StatusOK, "Job paused.", "Paused by you, ")
	checkRedirect(t, "POST Resume", maint.post(page+"/resume", nil), page)
	if j.pausedAt != nil || j.ownerMail != jobMaintainerEmail {
		t.Errorf("POST Resume: paused %v, owned by %s, want running, owned by the maintainer", j.pausedAt != nil, j.ownerMail)
	}
	checkPage(t, "GET the job after Resume", maint.get(page), http.StatusOK, "Job resumed.", "It runs as you from now on")

	// Run now starts the job's run as the operator, once per key, and
	// goes to the run's page; a run of the playbook in flight is refused,
	// with its link.
	op := signedInAs(t, api, jobOperatorEmail)
	key := between(op.get(page).Body.String(), `name="idempotency_key" value="`, `"`)
	rec := op.postValues(page+"/run", url.Values{"idempotency_key": {key}})
	started := lab.runs[len(lab.runs)-1]
	checkRedirect(t, "POST Run now", rec, runURL(lab, started.id))
	if started.jobID != j.id {
		t.Errorf("POST Run now: the run's job is %q, want %s", started.jobID, j.id)
	}
	if got := callsOf(api, http.MethodPost, jobAPIPath(lab.id, j.id)+"/run")[0].header.Get("Idempotency-Key"); got != key {
		t.Errorf("POST Run now: the Idempotency-Key %q, want the form's %q", got, key)
	}
	checkPage(t, "GET the run after Run now", op.get(runURL(lab, started.id)), http.StatusOK, "Run started.", "Apply of Ping, as you.",
		"Started by job")
	checkRedirect(t, "POST Run now again, with the key", op.postValues(page+"/run", url.Values{"idempotency_key": {key}}), runURL(lab, started.id))
	rec = op.postValues(page+"/run", url.Values{"idempotency_key": {"another"}})
	checkPage(t, "POST Run now while a run is in flight", rec, http.StatusConflict, "Run not started.",
		"This playbook has a run queued or running: wait for it to finish, or cancel it.", "run_in_progress")
	checkHTML(t, "POST Run now while a run is in flight", rec, `<a href="`+runURL(lab, started.id)+`" class="link">See the run in progress</a>`,
		`name="idempotency_key" value="another"`)

	// Delete job has a page of its own, and goes back to the list; the
	// job's runs stay, as runs of no job.
	checkPage(t, "GET Delete job", maint.get(page+"/delete"), http.StatusOK, "Deleting the job stops its schedule for good.", "nightly")
	checkRedirect(t, "POST Delete job", maint.post(page+"/delete", nil), jobsURL(lab))
	if len(lab.jobs) != 0 || started.jobID != "" {
		t.Errorf("POST Delete job: %d jobs, the run's job %q, want none", len(lab.jobs), started.jobID)
	}
	checkPage(t, "GET the jobs after Delete job", maint.get(jobsURL(lab)), http.StatusOK, "Job deleted.", "Its runs stay, as runs of no job.")
	checkPage(t, "POST Pause of a job that's gone", maint.post(page+"/pause", nil), http.StatusNotFound)
}

func TestEditJob(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, srv1, srv2 := withJobsLab(api)
	j := api.addJob(lab, "nightly", ping, fakeJobOptions{zone: "Europe/Sarajevo", extraVars: `{"retain_days":14}`,
		serverIDs: []string{srv1.id}, timeout: 1800, mode: modeCheck})
	edit := jobURL(lab, j.id) + "/edit"

	checkPage(t, "GET Edit job, as an operator", signedInAs(t, api, jobOperatorEmail).get(edit), http.StatusForbidden, manageJobNotAllowed)

	// The drawer, over the job's page, has the job's fields, its extra
	// vars' values, and says, before the change, that it takes the job
	// over.
	maint := signedInAs(t, api, jobMaintainerEmail)
	rec := maint.get(edit)
	checkPage(t, "GET Edit job", rec, http.StatusOK, "This job will run as you from now on: it runs as "+adminEmail+" now.",
		"Tue 2026-12-22 02:00 CET")
	checkHTML(t, "GET Edit job", rec, `<title>Edit nightly · Lab · mylab</title>`, `<p class="label">Edit job</p>`,
		`name="name" type="text" value="nightly"`, `name="schedule" type="text" value="0 2 * * *"`,
		`name="time_zone" type="text" value="Europe/Sarajevo"`, `<option value="check" selected>`,
		`<option value="project:`+ping.id+`" selected>Ping</option>`, `name="timeout" type="text" value="30"`,
		"\n{\n  &#34;retain_days&#34;: 14\n}</textarea>", `<button type="submit" class="btn btn-primary">Save job</button>`,
		`<a href="`+jobURL(lab, j.id)+`" class="btn btn-ghost shrink-0">`)
	if !strings.Contains(rec.Body.String(), `name="server_id" value="`+srv1.id+`" type="checkbox" class="peer checkbox" checked`) {
		t.Error("GET Edit job: the job's server, want it checked")
	}

	// A timeout can't be taken off, which the API keeps once it's set.
	values := url.Values{"name": {"nightly-2"}, "playbook": {"project:" + ping.id}, "schedule": {"30 1 * * *"},
		"time_zone": {"UTC"}, "mode": {"run"}, "server_id": {srv2.id}, "extra_vars": {""}, "timeout": {""}, "description": {""}}
	rec = maint.postValues(edit, values)
	checkPage(t, "POST Edit job without a timeout", rec, http.StatusUnprocessableEntity, "Timeout can't be taken off a job once it's set")
	if len(callsOf(api, http.MethodPatch, jobAPIPath(lab.id, j.id))) != 0 {
		t.Fatal("POST Edit job without a timeout: a call of the API, want none")
	}

	// A change sends every field, and takes the job over; it approves
	// nothing that it doesn't name (#231).
	values.Set("timeout", "45")
	checkRedirect(t, "POST Edit job", maint.postValues(edit, values), jobURL(lab, j.id))
	body := lastBodyOf(t, api, http.MethodPatch, jobAPIPath(lab.id, j.id))
	for field, want := range map[string]string{
		"name": `"nightly-2"`, "playbook_id": `"` + ping.id + `"`, "schedule": `"30 1 * * *"`, "time_zone": `"UTC"`,
		"mode": `"run"`, "server_ids": `["` + srv2.id + `"]`, "timeout_seconds": "2700", "extra_vars": "{}", "description": `""`,
		"approve_content_hash": "",
	} {
		if body[field] != want {
			t.Errorf("POST Edit job: the API got %s %s, want %s", field, body[field], want)
		}
	}
	if j.ownerMail != jobMaintainerEmail || j.name != "nightly-2" {
		t.Errorf("POST Edit job: %s owned by %s, want nightly-2, owned by the maintainer", j.name, j.ownerMail)
	}
	rec = maint.get(jobURL(lab, j.id))
	checkPage(t, "GET the job after Edit job", rec, http.StatusOK, "Job saved.", "It runs as you from now on.")
	if contains(rec, "approved as it is now") {
		t.Error("GET the job after Edit job: an approval, want none")
	}

	// A job whose playbook changed: the drawer shows what changed, and
	// Approve, which saving sends only when it's checked.
	old := j.hash
	ping.content, ping.version = pingPlaybook+"    - ansible.builtin.setup:\n", 2
	rec = maint.get(edit)
	checkPage(t, "GET Edit job of a changed playbook", rec, http.StatusOK, "Its playbook changed since it was approved",
		"No run of the approved content is kept to compare it with", "Approve its content as it is now")
	checkHTML(t, "GET Edit job of a changed playbook", rec,
		`name="approve_content_hash" value="`+hashOf(ping.content)+`" type="checkbox"`)
	values.Set("name", "nightly-2")
	checkRedirect(t, "POST Edit job, not approved", maint.postValues(edit, values), jobURL(lab, j.id))
	if body := lastBodyOf(t, api, http.MethodPatch, jobAPIPath(lab.id, j.id)); body["approve_content_hash"] != "" || j.hash != old {
		t.Errorf("POST Edit job, not approved: the API got %s, and the job's hash is %s", body["approve_content_hash"], j.hash)
	}
	checkPage(t, "GET the job after Edit job, not approved", maint.get(jobURL(lab, j.id)), http.StatusOK,
		"Its playbook's change isn't approved")
	values.Set("approve_content_hash", hashOf(ping.content))
	checkRedirect(t, "POST Edit job, approved", maint.postValues(edit, values), jobURL(lab, j.id))
	if body := lastBodyOf(t, api, http.MethodPatch, jobAPIPath(lab.id, j.id)); body["approve_content_hash"] != `"`+hashOf(ping.content)+`"` ||
		j.hash != hashOf(ping.content) {
		t.Errorf("POST Edit job, approved: the API got %s, and the job's hash is %s", body["approve_content_hash"], j.hash)
	}
	checkPage(t, "GET the job after Edit job, approved", maint.get(jobURL(lab, j.id)), http.StatusOK,
		"Its playbook is approved as it is now.")
	values.Del("approve_content_hash")

	// A name that's taken shows under it, in the drawer.
	api.addJob(lab, "other", ping, fakeJobOptions{})
	values.Set("name", "other")
	rec = maint.postValues(edit, values)
	checkPage(t, "POST Edit job with a name that's taken", rec, http.StatusConflict, "Job not saved.", "Name is another job's: choose another.")
	checkHTML(t, "POST Edit job with a name that's taken", rec, `<aside id="job-drawer"`)
}

func TestRunsOfJobs(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, greet, ping, _, _ := withJobsLab(api)
	j := api.addJob(lab, "nightly", ping, fakeJobOptions{})
	byJob := api.addRun(lab, ping, modeRun, runSucceeded)
	byJob.jobID, byJob.jobName = j.id, j.name
	api.addRun(lab, greet, modeRun, runSucceeded)

	// The Runs list has a Job column, which links to the job, and a Job
	// filter, whose query the API gets.
	viewer := signedInAs(t, api, jobViewerEmail)
	rec := viewer.get(runsURL(lab) + "?job_id=" + j.id)
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], `<a href="`+jobURL(lab, j.id)+`" class="link">nightly</a>`) {
		t.Errorf("GET the runs of nightly: %d rows, want its run, with its job's link", len(tableRows(rec)))
	}
	checkHTML(t, "GET the runs of nightly", rec, `<option value="`+j.id+`" selected>nightly</option>`)
	calls := callsOf(api, http.MethodGet, runsAPIPath(lab.id))
	if q, _ := url.ParseQuery(calls[len(calls)-1].query); q.Get("job_id") != j.id {
		t.Errorf("GET the runs of nightly: the API got %v", q)
	}
	// A run's page says which job started it, with a link for those who
	// may read jobs.
	checkHTML(t, "GET the job's run", viewer.get(runURL(lab, byJob.id)),
		`Started by job <a href="`+jobURL(lab, j.id)+`" class="link wrap-anywhere">nightly</a>.`)
	// Those who may not read jobs see its name, and no filter.
	rec = signedInAs(t, api, runReaderEmail).get(runURL(lab, byJob.id))
	checkHTML(t, "GET the job's run, as a reader", rec, `Started by job <span class="wrap-anywhere">nightly</span>.`)
	if strings.Contains(signedInAs(t, api, runReaderEmail).get(runsURL(lab)).Body.String(), `id="job_id"`) {
		t.Error("GET the runs, as a reader: a job filter, want none without jobs.read")
	}
}

func TestPlaybookJobs(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, ping, _, _ := withJobsLab(api)
	j := api.addJob(lab, "nightly", ping, fakeJobOptions{})
	platform := api.addPlatformPlaybook("Renew", pingPlaybook)
	pj := api.addJob(lab, "renew", nil, fakeJobOptions{kind: jobKindPlatform, ref: platform.id, approvedHash: hashOf(pingPlaybook), approvedVersion: 1})

	// A playbook's page lists its jobs; Schedule… opens New job with it
	// filled in, for those who may create one.
	rec := signedInAs(t, api, jobMaintainerEmail).get(playbookURL(lab, ping.id))
	checkHTML(t, "GET Ping, as the maintainer", rec, `<a href="`+jobURL(lab, j.id)+`" class="link wrap-anywhere">nightly</a>`,
		`<a href="`+html.EscapeString(jobsURL(lab)+"/new?playbook=project%3A"+ping.id)+`" class="btn btn-secondary">Schedule…</a>`)
	rec = signedInAs(t, api, jobViewerEmail).get(playbookURL(lab, ping.id))
	checkHTML(t, "GET Ping, as a viewer", rec, `>nightly</a>`)
	if contains(rec, "Schedule…") {
		t.Error("GET Ping, as a viewer: Schedule…, want none without jobs.manage")
	}
	rec = signedInAs(t, api, jobMaintainerEmail).get("/projects/" + lab.id + "/playbooks/platform/" + platform.id)
	checkHTML(t, "GET Renew in Lab", rec, `>renew</a>`, `/jobs/new?playbook=platform%3A`+platform.id)
	rec = signedInAs(t, api, adminEmail).get("/projects/" + lab.id + "/playbooks/builtin/swarm-cluster")
	checkHTML(t, "GET Swarm cluster", rec, `/jobs/new?playbook=builtin%3Aswarm-cluster`)

	// Deleting a playbook that jobs run lists them, with links.
	rec = signedInAs(t, api, adminEmail).post(playbookURL(lab, ping.id)+"/delete", nil)
	checkPage(t, "POST Delete Ping", rec, http.StatusConflict, "Playbook not deleted.", "Its jobs")
	checkHTML(t, "POST Delete Ping", rec, `<a href="`+jobURL(lab, j.id)+`" class="link wrap-anywhere">nightly</a>`)
	// The platform's names each job's project, without a link.
	rec = signedInAs(t, api, adminEmail).post("/admin/playbooks/"+platform.id+"/delete", nil)
	checkPage(t, "POST Delete Renew", rec, http.StatusConflict, "renew, in the project Lab")
	if strings.Contains(rec.Body.String(), jobURL(lab, pj.id)) {
		t.Error("POST Delete Renew: a link to the job, want none: the details don't name its project's ID")
	}
}

func TestJobAlertTarget(t *testing.T) {
	a := apiAlert{ProjectID: "proj-1", Target: apiAlertTarget{Type: "job", ID: "job-1", Name: "nightly"}}
	if got := targetHref(a); got != "/projects/proj-1/jobs/job-1" {
		t.Errorf("targetHref of a job: %q", got)
	}
	if got := a.targetLabel(); got != "Job nightly" {
		t.Errorf("targetLabel of a job: %q", got)
	}
	if !slices.Contains(alertRules, "job_not_started") || !slices.Contains(alertTargetTypes, "job") {
		t.Error("the alerts' filters: want job_not_started and job")
	}
}

func TestParamsText(t *testing.T) {
	got := paramsText([]apiBuiltinParameter{
		{Name: "databases", Type: "list", Required: true},
		{Name: "pg_settings", Type: "map", Default: map[string]any{}},
		{Name: "install_docker", Type: "bool", Default: true},
		{Name: "listen_interface", Type: "string"},
	})
	if want := "databases (list, required), pg_settings (map, {} by default), install_docker (bool, true by default), listen_interface (string)"; got != want {
		t.Errorf("paramsText: %q, want %q", got, want)
	}
}

func TestTimeZones(t *testing.T) {
	if timeZones[0] != "UTC" || len(timeZones) < 400 {
		t.Fatalf("the time zones: %d, starting with %s, want UTC first, then zone.tab's", len(timeZones), timeZones[0])
	}
	seen := map[string]bool{}
	for _, name := range timeZones {
		if seen[name] {
			t.Errorf("%s: twice", name)
		}
		seen[name] = true
		if _, err := time.LoadLocation(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !seen["Europe/Sarajevo"] {
		t.Error("the time zones lack Europe/Sarajevo")
	}
}

func TestPresetSchedule(t *testing.T) {
	for _, tc := range []struct {
		repeat, weekday, day, at, want string
	}{
		{"hourly", "", "", "02:15", "15 * * * *"},
		{"daily", "", "", "02:00", "0 2 * * *"},
		{"weekly", "0", "", "23:59", "59 23 * * 0"},
		{"monthly", "", "31", "04:05", "5 4 31 * *"},
	} {
		p := newPresetFields(url.Values{"preset": {tc.repeat}, "preset_weekday": {tc.weekday}, "preset_day": {tc.day}, "preset_at": {tc.at}})
		if got, ok := p.schedule(); !ok || got != tc.want {
			t.Errorf("%s at %s: %q, %v, want %q", tc.repeat, tc.at, got, ok, tc.want)
		}
	}
	for _, at := range []string{"24:00", "2:5", "", "noon", "02:60"} {
		p := newPresetFields(url.Values{"preset_at": {at}})
		p.at.value = at
		if _, ok := p.schedule(); ok {
			t.Errorf("at %q: a schedule, want At's error", at)
		}
	}
}
