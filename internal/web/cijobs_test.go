package web

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// runnersProject returns a bare-metal project, whose viewer is the member.
func runnersProject(api *fakeAPI) *fakeProject {
	p := api.addProject("Runners", map[string][]string{memberEmail: {"viewer"}})
	p.clusterType = typeBareMetal
	return p
}

func checkWithout(t *testing.T, name, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(body, text) {
			t.Errorf("%s: it has %q", name, text)
		}
	}
}

// Without a connection, the page says how to begin, to those who may.
func TestCIJobsWithoutConnection(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	proj := runnersProject(api)
	base := "/projects/" + proj.id + "/ci-jobs"
	admin, member := signedInAs(t, api, adminEmail), signedInAs(t, api, memberEmail)
	rec := admin.get(base)
	checkPage(t, "the CI jobs", rec, http.StatusOK, "No forge is connected yet.")
	checkHTML(t, "the CI jobs", rec, `<a href="`+base+`" class="sidenav-link" aria-current="page">`,
		`<a href="`+base+`/connections/new?forge=github" class="btn btn-primary">Connect GitHub</a>`,
		`<a href="`+base+`/connections/new?forge=forgejo" class="btn btn-secondary">Connect Forgejo</a>`)
	rec = member.get(base)
	checkPage(t, "the CI jobs, as a viewer", rec, http.StatusOK, "Connecting one takes the permission git_bindings.manage")
	checkWithout(t, "the CI jobs, as a viewer", rec.Body.String(), "/connections/new")
	for _, path := range []string{"/connections/new?forge=github", "/connections/x/secret", "/connections/x/delete"} {
		checkPage(t, path+", as a viewer", member.get(base+path), http.StatusForbidden, ciNotAllowed)
	}

	// Another type of project has no CI jobs, nor a link to them.
	shop := api.addProject("Shop", nil)
	checkWithout(t, "a Swarm project", admin.get("/projects/"+shop.id).Body.String(), "/ci-jobs")
	for _, path := range []string{"", "/table", "/connections", "/connections/new", "/runs/x"} {
		checkPage(t, "a Swarm project's "+path, admin.get("/projects/"+shop.id+"/ci-jobs"+path), http.StatusNotFound, "Page not found")
	}
	checkPage(t, "Create project", admin.get("/projects/new"), http.StatusOK, "or host CI runners", "never creates, starts, stops or deletes one. It also shows the CI jobs that GitHub and Forgejo send it.")
}

func TestCIRuns(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	proj := runnersProject(api)
	base := "/projects/" + proj.id + "/ci-jobs"
	b := signedInAs(t, api, memberEmail)
	gh := api.addCIConnection(proj, "github", "GitHub", nil)
	checkPage(t, "before a delivery", b.get(base), http.StatusOK, "No delivery has come yet.")
	gh["last_delivery_at"], gh["status"] = fakeCreated, "connected"
	checkPage(t, "before a run", b.get(base), http.StatusOK, "No run yet.")
	fj := api.addCIConnection(proj, "forgejo", "Forge", map[string]any{"last_problem": "bad_signature", "last_problem_at": fakeCreated})

	started := fakeCreated.Add(time.Minute)
	api.addCIRun(proj, gh, map[string]any{"workflow": nil, "branch": nil, "event": nil, "created_at": time.Now()})
	done := api.addCIRun(proj, gh, map[string]any{"status": ciCompleted, "result": ciFailure, "attempt": 2, "jobs_done": 2, "started_at": started,
		"duration_seconds": 65, "url": "https://github.example.com/acme/shop/actions/runs/1"},
		map[string]any{"name": "lint <b>", "status": ciCompleted, "result": ciSuccess, "runner": "runner-7", "started_at": started, "duration_seconds": 5,
			"url": "https://github.example.com/acme/shop/actions/runs/1/job/1", "steps": []any{
				map[string]any{"number": 1, "name": "Check <i>", "status": ciCompleted, "result": ciSuccess, "duration_seconds": 3},
				map[string]any{"number": 2, "name": "Test", "status": ciRunning, "result": nil, "duration_seconds": nil}}},
		map[string]any{"name": "test", "attempt": 2, "status": ciCompleted, "result": ciTimedOut},
		map[string]any{"name": "test", "superseded": true, "status": ciCompleted, "result": ciFailure})
	running := api.addCIRun(proj, fj, map[string]any{"workflow": "ci.yml", "repository": "acme/api", "status": ciRunning, "times_approximate": true,
		"started_at": started, "duration_seconds": 7}, map[string]any{"status": ciUnknown})

	// The newest first, a page at a time (the fake's is of 2), live, with
	// the connection whose deliveries are refused above.
	rec := b.get(base)
	checkInOrder(t, "the list", rec, "Forge had a delivery refused.", `name="repository"`, `sse-connect="`+base+`/events"`,
		`hx-get="`+base+`/table"`, `<a href="`+base+`/runs/`+running+`" class="link wrap-anywhere">ci.yml</a>`, "acme/api", "Forgejo", "main · push", "Running", "0 of 1", "about 7s",
		`<a href="`+base+`/runs/`+done+`" class="link wrap-anywhere">CI</a>`, "acme/shop", "GitHub", " · attempt 2", "Failed", "2 of 3", "1m 5s", "Older runs")
	older := api.nextPath(rec.Body.String(), "Older runs")
	rec = b.get(older)
	checkPage(t, "the older runs", rec, http.StatusOK, "Unnamed workflow", "Waiting", "Newest runs")
	checkWithout(t, "the older runs", rec.Body.String(), "Older runs", "acme/api")

	// The filters go to the API, and stay in the pages' links and the
	// region's.
	for query, want := range map[string]string{
		"state=failure": "acme/shop", "state=running": "acme/api", "forge=forgejo": "acme/api", "repository=+api+": "acme/api", "age=24h": "Unnamed workflow",
	} {
		rec := b.get(base + "?" + query)
		checkPage(t, query, rec, http.StatusOK, want)
		if n := strings.Count(rec.Body.String(), `<li class="ci-run-cols`); n != 1 {
			t.Errorf("%s: %d runs, want 1", query, n)
		}
		checkHTML(t, query, rec, `>Clear</a>`)
	}
	checkPage(t, "no match", b.get(base+"?state=skipped"), http.StatusOK, "No run matches the filters.")
	checkHTML(t, "no match", b.get(base+"?state=skipped&forge=nonsense"), `hx-get="`+base+`/table?state=skipped"`)
	rec = b.get(base + "/table?state=failure")
	checkHTML(t, "the region", rec, `<div id="ci-runs" class="space-y-4">`)
	checkWithout(t, "the region", rec.Body.String(), "<html", "acme/api")

	// A run: its jobs, with their steps, then the earlier attempts, and
	// what the forge sent, escaped.
	rec = b.get(base + "/runs/" + done)
	checkInOrder(t, "a run", rec, `<a href="https://github.example.com/acme/shop/actions/runs/1" class="btn btn-secondary" target="_blank" rel="noopener noreferrer">`,
		`sse-connect="`+base+`/events?run=`+done+`"`, "Failed", "2 of 3", "1m 5s", "lint &lt;b&gt;", "Succeeded", "runner-7", "self-hosted", "5s",
		"1 of 2 steps", "1. Check &lt;i&gt;", "2. Test", "Running", "Attempt 2", "Timed out", "Earlier attempts", "Attempt 1", "Failed")
	rec = b.get(base + "/runs/" + running)
	checkPage(t, "Forgejo's run", rec, http.StatusOK, "say which runner a job is on", "about 7s", "Unknown")
	checkWithout(t, "Forgejo's run", rec.Body.String(), "Open on", "Earlier attempts")
	proj.ci.runs[2]["status"] = ciUnknown
	checkPage(t, "a lost run", b.get(base+"/runs/"+running+"/panel"), http.StatusOK, "How the run ended is unknown.")
	checkPage(t, "no run", b.get(base+"/runs/x"), http.StatusNotFound, "Page not found")
}

// nextPath returns the link of body whose text is text.
func (f *fakeAPI) nextPath(body, text string) string {
	before, _, _ := strings.Cut(body, ">"+text+"</a>")
	_, link, _ := strings.Cut(before[strings.LastIndex(before, "<a "):], `href="`)
	link, _, _ = strings.Cut(link, `"`)
	return strings.ReplaceAll(link, "&amp;", "&")
}

// Each change of a run tells the page to load its region again, and a run's
// page of its own run alone.
func TestCIEvents(t *testing.T) {
	api := newFakeAPI().withAdmin()
	proj := runnersProject(api)
	token := api.signIn(adminEmail)
	h := streamingEvents(api, func(w http.ResponseWriter, _ *http.Request) {
		startFakeStream(w)
		for _, id := range []string{"cir-1", "cir-2"} {
			writeFrame(w, "id: e-"+id+"\nevent: ci_run.updated\ndata: {\"project_id\":\"p\",\"resource\":{\"id\":\""+id+"\"}}\n\n")
		}
	})
	b := newBrowser(t, Config{Development: true}, h, nil)
	b.cookies[sessionCookie] = token
	for query, want := range map[string]string{
		"":           "event: reset\ndata: fresh|id: e-cir-1\nevent: changed\ndata: 1|id: e-cir-2\nevent: changed\ndata: 1",
		"?run=cir-2": "event: reset\ndata: fresh|id: e-cir-2\nevent: changed\ndata: 1",
	} {
		rec := b.getStream("/projects/"+proj.id+"/ci-jobs/events"+query, nil)
		if got := strings.Join(streamEvents(rec), "|"); got != want {
			t.Errorf("the stream%s:\n%s\nwant\n%s", query, got, want)
		}
	}
	calls := api.callsTo("/events")
	if len(calls) == 0 || calls[0].query != "project_id="+proj.id+"&type=ci_run." {
		t.Errorf("the API's stream: %+v", calls)
	}
}

func TestCIConnections(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	proj := runnersProject(api)
	base := "/projects/" + proj.id + "/ci-jobs/connections"
	b := signedInAs(t, api, adminEmail)

	checkHTML(t, "Connect GitHub", b.get(base+"/new?forge=github"), `value="https://github.com"`, `<input type="hidden" name="forge" value="github">`)
	checkPage(t, "Connect Forgejo", b.get(base+"/new?forge=forgejo"), http.StatusOK, "Forgejo must be version 17 or newer",
		"Every member of the project sees what comes.")
	rec := b.post(base+"/new", map[string]string{"forge": "forgejo", "forge_url": "forge.test"})
	checkPage(t, "a wrong address", rec, http.StatusUnprocessableEntity, "Forgejo not connected.", "Forgejo's address must be an http:// or https:// URL.")
	checkHTML(t, "a wrong address", rec, `value="forge.test"`)

	// The secret shows once, on the connection's page.
	rec = b.post(base+"/new", map[string]string{"forge": "forgejo", "forge_url": "https://forgejo.example.com"})
	id := proj.ci.connections[0]["id"].(string)
	page := base + "/" + id
	checkRedirect(t, "connect", rec, page)
	checkWithout(t, "the redirect", rec.Header().Get("Set-Cookie"), fakeCISecret(1))
	rec = b.get(page)
	checkInOrder(t, "the new connection", rec, "Copy the secret now.", fakeCISecret(1), "Waiting for the first delivery",
		"Target URL", fakePublicURL+"/api/v1/ci-jobs/hooks/"+id, "application/json", "every box under Workflow job events", "Edit connection", "Replace secret", "Delete connection")
	checkWithout(t, "the page again", b.get(page).Body.String(), fakeCISecret(1), "Copy the secret now.")
	rec = b.post(base+"/new", map[string]string{"forge": "forgejo", "forge_url": "https://forgejo.example.com"})
	checkPage(t, "the same name", rec, http.StatusConflict, "Name is taken.")

	// How it goes, and why a delivery was refused.
	c := proj.ci.connections[0]
	for problem, want := range map[string]string{
		"missing_signature": "had no signature", "bad_signature": "has another secret", "wrong_forge": "came from another forge than Forgejo",
		"invalid_payload": "couldn't be read", "rate_limited": "More than 3,000 deliveries",
	} {
		c["last_problem"], c["last_problem_at"] = problem, fakeCreated
		checkPage(t, problem, b.get(page), http.StatusOK, "The last delivery was refused.", want, "Refusing deliveries")
	}
	c["last_delivery_at"], c["last_event"], c["status"] = fakeCreated.Add(time.Minute), "push", "no_jobs"
	checkPage(t, "no jobs", b.get(page), http.StatusOK, "An earlier delivery was refused.", "Deliveries come, but none tells of a job.", "event was push.")
	checkPage(t, "the list", b.get(base), http.StatusOK, "No jobs in the deliveries", "https://forgejo.example.com", "Connect GitHub")

	// A viewer sees it without what changes it.
	m := signedInAs(t, api, memberEmail)
	rec = m.get(page)
	checkPage(t, "as a viewer", rec, http.StatusOK, "Set on Forgejo")
	checkWithout(t, "as a viewer", rec.Body.String(), "Edit connection", page+"/secret", page+"/delete")
	checkPage(t, "save, as a viewer", m.post(page, map[string]string{"name": "x"}), http.StatusForbidden, ciNotAllowed)

	api.addCIConnection(proj, "github", "GitHub", nil)
	rec = b.post(page, map[string]string{"name": "GitHub", "forge_url": "https://forgejo.example.com"})
	checkPage(t, "a name that's taken", rec, http.StatusConflict, "Connection not saved.", "Name is taken.")
	checkRedirect(t, "save", b.post(page, map[string]string{"name": "Work", "forge_url": "https://git.example.com"}), page)
	checkPage(t, "saved", b.get(page), http.StatusOK, "Connection saved.", "Forgejo at https://git.example.com")

	checkPage(t, "Replace secret", b.get(page+"/secret"), http.StatusOK, "Deliveries signed with the old one are refused")
	checkRedirect(t, "replace the secret", b.post(page+"/secret", nil), page)
	checkPage(t, "the new secret", b.get(page), http.StatusOK, "Copy the new secret now.", fakeCISecret(2))
	checkPage(t, "Delete connection", b.get(page+"/delete"), http.StatusOK, "with every run and job that came through it")
	checkRedirect(t, "delete", b.post(page+"/delete", nil), base)
	checkPage(t, "deleted", b.get(base), http.StatusOK, "Connection deleted.", "Delete its webhook on the forge too.")
	checkPage(t, "its page", b.get(page), http.StatusNotFound, "Page not found")
}
