package web

import (
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The notes of the pages, as the ticket words them: not the constants that
// the pages show, so that a change to those fails the tests.
const (
	wantChangeNote = "Changing or deleting a platform variable affects every project that uses it. Running services keep the " +
		"old value until each stack is redeployed, and after a deletion, runs and deploys that need the variable are refused."
	wantOverrideNote = "If a project has its own variable with the same name, the project's value wins."
	wantReadersHint  = "Anyone who can deploy or run playbooks in any project can read the value."
	// wantScopedReadersHint is the hint of the box that makes a platform
	// variable secret, which has a scope (RES-10).
	wantScopedReadersHint = "Anyone who can deploy or run playbooks in any project can read the value, unless its scope " +
		"is platform playbooks only."
)

// The secret values of the platform variables' tests, which no page may show.
const (
	platformSecret        = "platform-secret-one"
	rotatedPlatformSecret = "platform-secret-two"
)

// adminVariablesNavCurrent is the platform's side navigation's Variables
// link, current.
const adminVariablesNavCurrent = `<a href="/admin/variables" class="sidenav-link" aria-current="page">`

// noteHTML returns the HTML of note as the text of a notice, which nothing
// hides.
func noteHTML(note string) string { return "<p>" + html.EscapeString(note) + "</p>" }

// checkNotes fails the test unless rec's page has the notes as the text of
// notices, each once, in order, and before the snippet below.
func checkNotes(t *testing.T, name string, rec *httptest.ResponseRecorder, below string, notes ...string) {
	t.Helper()
	var snippets []string
	for _, note := range notes {
		snippets = append(snippets, noteHTML(note))
	}
	checkInOrder(t, name, rec, append(snippets, below)...)
	for _, note := range []string{wantChangeNote, wantOverrideNote} {
		want := 0
		for _, n := range notes {
			if n == note {
				want = 1
			}
		}
		if n := strings.Count(rec.Body.String(), html.EscapeString(note)); n != want {
			t.Errorf("%s: the page has the note %q %d times, want %d", name, note, n, want)
		}
	}
}

// Each place that the ticket lists shows its notes, above what they're about,
// on a form that answers a failed post too.
func TestPlatformVariableNotes(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	admin := signedInAs(t, api, adminEmail)
	both := []string{wantChangeNote, wantOverrideNote}
	checkNotes(t, "the empty list", admin.get("/admin/variables"), "The platform has no variables yet.", both...)
	checkNotes(t, "a project's page, without platform variables", admin.get(variablesURL(lab)), "The platform has no variables yet.", both...)

	api.addPlatformVariable("SMTP_HOST", "smtp.lab.test", false)
	api.addPlatformVariable("API_TOKEN", platformSecret, true)
	newForm, page := `<form method="post" action="/admin/variables" `, `<form method="post" action="/admin/variables/SMTP_HOST" `
	for _, tc := range []struct {
		name  string
		rec   *httptest.ResponseRecorder
		below string
		notes []string
	}{
		{"the list", admin.get("/admin/variables"), `<table class="table">`, both},
		{"Create variable, in Administration", admin.get("/admin/variables/new"), newForm, both},
		{"Create variable, in Administration, failed", admin.post("/admin/variables", map[string]string{"name": "x"}), newForm, both},
		{"a platform variable's page", admin.get("/admin/variables/SMTP_HOST"), page, both},
		{"a platform variable's page, failed", admin.post("/admin/variables/SMTP_HOST", map[string]string{"secret": "true", "value": "x"}), page, both},
		{"a secret platform variable's page", admin.get("/admin/variables/API_TOKEN"), `<form method="post" action="/admin/variables/API_TOKEN" `, both},
		{"its Delete page", admin.get("/admin/variables/SMTP_HOST/delete"), `<button type="submit" class="btn btn-danger-ghost">`, both},
		{"a project's page", admin.get(variablesURL(lab)), `<table class="table">`, both},
		{"a project's page, for a reader", signedInAs(t, api, variableReaderEmail).get(variablesURL(lab)), `<table class="table">`, both},
		{"Create variable, in a project", admin.get(variablesURL(lab) + "/new"), `<form method="post" action="` + variablesURL(lab) + `" `,
			[]string{wantOverrideNote}},
		{"Create variable, in a project, failed", admin.post(variablesURL(lab), map[string]string{"name": "x"}),
			`<form method="post" action="` + variablesURL(lab) + `" `, []string{wantOverrideNote}},
	} {
		checkNotes(t, tc.name, tc.rec, tc.below, tc.notes...)
	}

	// The box that makes a platform variable secret says who can read it,
	// and a project's doesn't.
	for target, want := range map[string]bool{"/admin/variables/new": true, "/admin/variables/SMTP_HOST": true, variablesURL(lab) + "/new": false} {
		body := admin.get(target).Body.String()
		_, hint, ok := strings.Cut(body, `id="secret-hint"`)
		if hint, _, _ = strings.Cut(hint, "</p>"); !ok || strings.Contains(hint, wantScopedReadersHint) != want {
			t.Errorf("GET %s: the hint of Secret is %q, want who can read the value: %t", target, hint, want)
		}
	}
}

// Only a holder of platform_variables.manage manages the platform's
// variables: the others get the 403 page, without a call to the API, and no
// link in the side navigation, but see them in a project whose variables they
// may read.
func TestPlatformVariablesNotAllowed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember().withReader()
	lab := withVariablesLab(api)
	x := api.addPlatformVariable("SMTP_HOST", "smtp.lab.test", false)
	const page = "/admin/variables/SMTP_HOST"
	out := newBrowser(t, Config{}, api, nil)
	for _, target := range []string{"/admin/variables", "/admin/variables/new", page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", out.get(target), "/sign-in?next="+url.QueryEscape(target))
		for _, email := range []string{memberEmail, readerEmail, variableReaderEmail} {
			rec := signedInAs(t, api, email).get(target)
			checkPage(t, "GET "+target+", as "+email, rec, http.StatusForbidden, "Not allowed", managePlatformVariablesNotAllowed)
			if strings.Contains(rec.Body.String(), `href="/admin/variables"`) {
				t.Errorf("GET %s, as %s: the side navigation links to the variables", target, email)
			}
		}
	}
	for _, target := range []string{"/admin/variables", page, page + "/delete"} {
		values := map[string]string{"name": "NEW", "value": "changed"}
		checkRedirect(t, "POST "+target+", signed out", out.post(target, values), "/sign-in")
		checkPage(t, "POST "+target+", as a member", signedInAs(t, api, memberEmail).post(target, values), http.StatusForbidden,
			managePlatformVariablesNotAllowed)
	}
	for _, call := range api.calls {
		if strings.Contains(call.path, platformVariablesAPIPath) {
			t.Errorf("without platform_variables.manage: the call %s %s, want none", call.method, call.path)
		}
	}
	if len(api.platform.variables) != 1 || x.value != "smtp.lab.test" {
		t.Error("without platform_variables.manage: the variables changed")
	}

	rec := signedInAs(t, api, variableReaderEmail).get(variablesURL(lab))
	checkPage(t, "GET the project's variables, as a reader", rec, http.StatusOK, "Platform variables", "SMTP_HOST", "smtp.lab.test")
	if strings.Contains(rec.Body.String(), "/admin/variables") {
		t.Error("GET the project's variables, as a reader: the page links to Administration")
	}
}

// An admin creates, edits and deletes a plain and a secret platform variable,
// with the forms of a project's. No page shows the secret's value.
func TestPlatformVariableLifecycle(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	const list, plain, secret = "/admin/variables", "/admin/variables/SMTP_HOST", "/admin/variables/API_TOKEN"
	pages := map[string]*httptest.ResponseRecorder{}

	pages["the empty list"] = admin.get(list)
	checkHTML(t, "GET the empty list", pages["the empty list"], `<title>Variables · myLab</title>`,
		`<a href="/admin/variables/new" class="btn btn-primary">Create variable</a>`)
	checkInOrder(t, "GET the empty list", pages["the empty list"], `<a href="/alerts" class="sidenav-link">`, adminVariablesNavCurrent,
		`<a href="/admin/playbooks" class="sidenav-link">`, `<a href="/admin/roles" class="sidenav-link">`)
	pages["Create variable"] = admin.get(list + "/new")
	checkPage(t, "GET Create variable", pages["Create variable"], http.StatusOK, "such as SMTP_HOST, unique on the platform.")
	checkHTML(t, "GET Create variable", pages["Create variable"], adminVariablesNavCurrent, emptyValueArea, secretBox(false),
		`<a href="/admin/variables" class="btn btn-secondary">Cancel</a>`)

	checkRedirect(t, "POST the plain variable", admin.post(list, map[string]string{
		"name": "SMTP_HOST", "description": "The\r\nrelay.", "value": "smtp.lab.test"}), plain)
	want := map[string]string{"name": `"SMTP_HOST"`, "description": `"The\nrelay."`, "secret": "false", "value": `"smtp.lab.test"`}
	if got := lastBodyOf(t, api, http.MethodPost, platformVariablesAPIPath); !maps.Equal(got, want) {
		t.Errorf("POST the plain variable: the API got %v, want %v", got, want)
	}
	pages["the plain variable"] = admin.get(plain)
	checkPage(t, "GET the plain variable", pages["the plain variable"], http.StatusOK, "Variable created.", "Every project can use it now.")
	checkHTML(t, "GET the plain variable", pages["the plain variable"], adminVariablesNavCurrent,
		valueArea(`aria-describedby="value-hint">`, "smtp.lab.test"), secretBox(false),
		`<a href="/admin/variables/SMTP_HOST/delete" class="btn btn-danger-ghost">Delete variable</a>`)

	// A secret value that fails isn't shown again, and neither is one that's
	// saved.
	pages["a name that's taken"] = admin.post(list, map[string]string{"name": "SMTP_HOST", "value": platformSecret, "secret": "true"})
	checkPage(t, "POST a name that's taken", pages["a name that's taken"], http.StatusConflict, "Variable not created.", "Name is taken.", typeValueAgainHint)
	checkHTML(t, "POST a name that's taken", pages["a name that's taken"], secretBox(true), themeBackTo(list+"/new"))
	checkRedirect(t, "POST the secret variable", admin.post(list, map[string]string{"name": "API_TOKEN", "value": platformSecret, "secret": "true"}), secret)
	pages["the secret variable"] = admin.get(secret)
	checkPage(t, "GET the secret variable", pages["the secret variable"], http.StatusOK, "New value",
		"Leave it empty to keep the stored one, which no page shows.", wantReadersHint)
	checkHTML(t, "GET the secret variable", pages["the secret variable"], emptyValueArea, `<span class="tag">Secret</span>`)

	pages["the list"] = admin.get(list)
	rows := tableRows(pages["the list"])
	if len(rows) != 2 || !strings.Contains(rows[0], `<a href="/admin/variables/API_TOKEN" class="link font-mono text-code-02">API_TOKEN</a>`) ||
		!strings.Contains(rows[0], `<span class="tag">Secret</span>`) || !strings.Contains(rows[1], ">smtp.lab.test</span>") ||
		!strings.Contains(rows[1], "The\nrelay.") {
		t.Errorf("GET the list: the rows are %q, want API_TOKEN's Secret, then SMTP_HOST's value and description", rows)
	}

	// An empty field keeps a secret value, and a new one replaces it. The
	// plain one's field is its value.
	checkRedirect(t, "POST the secret variable's description", admin.post(secret, map[string]string{"description": "Rotated.", "value": ""}), secret)
	if got := lastBodyOf(t, api, http.MethodPatch, platformVariableAPIPath("API_TOKEN")); !maps.Equal(got, map[string]string{"description": `"Rotated."`}) {
		t.Errorf("POST the secret variable's description: the API got %v, want the description alone", got)
	}
	pages["a value too short"] = admin.post(secret, map[string]string{"value": shortSecret})
	checkPage(t, "POST a value too short", pages["a value too short"], http.StatusUnprocessableEntity, "Variable not saved.",
		secretTooShortError+" "+typeNewValueAgainHint)
	checkRedirect(t, "POST the secret variable's value", admin.post(secret, map[string]string{"description": "Rotated.", "value": rotatedPlatformSecret}), secret)
	pages["the secret variable, edited"] = admin.get(secret)
	checkPage(t, "GET the secret variable after it", pages["the secret variable, edited"], http.StatusOK, "Variable saved.", "Rotated.")
	checkRedirect(t, "POST the plain variable's value", admin.post(plain, map[string]string{"value": "smtp-2.lab.test"}), plain)
	if x := api.platform.variables; len(x) != 2 || x[0].value != "smtp-2.lab.test" || x[0].version != 2 || x[1].value != rotatedPlatformSecret ||
		x[1].version != 2 || !x[1].secret {
		t.Errorf("the variables after the edits: %+v, %+v", x[0], x[1])
	}

	// Deleting asks first. A failure says so, and deletes nothing.
	pages["Delete variable"] = admin.get(secret + "/delete")
	checkPage(t, "GET Delete variable", pages["Delete variable"], http.StatusOK, "Secret value, version 2", deletePlatformVariableWarning)
	api.platform.variables[1].description = brokenName
	checkPage(t, "POST Delete variable, failed", admin.post(secret+"/delete", nil), http.StatusInternalServerError, "Something went wrong.")
	api.platform.variables[1].description = ""
	checkRedirect(t, "POST Delete variable", admin.post(secret+"/delete", nil), list)
	checkPage(t, "GET the list after it", admin.get(list), http.StatusOK, "Variable deleted.")
	for _, target := range []string{secret, secret + "/delete"} {
		checkPage(t, "GET "+target+" after it", admin.get(target), http.StatusNotFound, "Page not found")
	}
	if len(api.platform.variables) != 1 {
		t.Errorf("after Delete variable: %d variables, want 1", len(api.platform.variables))
	}
	for name, rec := range pages {
		for _, value := range []string{platformSecret, rotatedPlatformSecret, shortSecret} {
			checkNoSecret(t, name, rec, value)
		}
	}

	for len(api.platform.variables) < fakeMaxVariables {
		api.addPlatformVariable("FULL", "", false)
	}
	checkPage(t, "POST one more than the platform can have", admin.post(list, map[string]string{"name": "ONE_MORE", "value": ""}),
		http.StatusUnprocessableEntity, platformVariableLimitMessage)
}

// A project's Variables page lists the platform's below its own, read-only:
// with the values for those who may read them, Overridden with the link to
// the project's own, and otherwise the link to create it, for those who may.
func TestPlatformVariablesInProject(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	api.addPlatformVariable("SMTP_HOST", "smtp.platform.test", false)
	api.addPlatformVariable("API_TOKEN", platformSecret, true)
	list := variablesURL(lab)
	const tag = `<span class="tag">Platform</span>`
	createOwn := func(name string) string {
		return `<a href="` + list + `/new?name=` + name + `" class="link">Create the project's own<span class="sr-only"> ` + name + `</span></a>`
	}
	inAdmin := func(name string) string {
		return `<a href="/admin/variables/` + name + `" class="link">Edit in Administration<span class="sr-only"> ` + name + `</span></a>`
	}
	// check checks the rows of the page's only table for the user: what each
	// has, and has not.
	check := func(email string, values bool, has, hasNot [2][]string) {
		t.Helper()
		api.calls = nil
		rec := signedInAs(t, api, email).get(list)
		rows := tableRows(rec)
		if len(rows) != 2 {
			t.Fatalf("as %s: %d rows, want 2", email, len(rows))
		}
		for i, row := range rows {
			for _, want := range append([]string{tag}, has[i]...) {
				if !strings.Contains(row, want) {
					t.Errorf("as %s: row %d doesn't contain %s", email, i+1, want)
				}
			}
			for _, not := range hasNot[i] {
				if strings.Contains(row, not) {
					t.Errorf("as %s: row %d contains %s", email, i+1, not)
				}
			}
		}
		checkNoSecret(t, "as "+email, rec, platformSecret)
		if got := valuesAsked(t, api, projectPlatformVariablesAPIPath(lab.id), 0); len(got) != 1 || got[0] != values {
			t.Errorf("as %s: the calls for the platform's variables asked for the values: %v, want %t once", email, got, values)
		}
	}
	const writeOnly, hidden, value = `<span class="tag">Secret</span>`, `<span class="text-muted">Hidden</span>`, ">smtp.platform.test</span>"
	check(adminEmail, true, [2][]string{{writeOnly, createOwn("API_TOKEN"), inAdmin("API_TOKEN")}, {value, createOwn("SMTP_HOST"), inAdmin("SMTP_HOST")}},
		[2][]string{{"Overridden"}, {"Overridden"}})
	check(variableReaderEmail, true, [2][]string{{writeOnly, "—"}, {value}}, [2][]string{{"<a "}, {"<a "}})
	check(variableCreatorEmail, false, [2][]string{{writeOnly, createOwn("API_TOKEN")}, {hidden, createOwn("SMTP_HOST")}},
		[2][]string{{"/admin/"}, {"/admin/", "smtp.platform.test"}})

	// The link fills the name in. Once the project has its own, the
	// platform's is Overridden, and links to it.
	admin := signedInAs(t, api, adminEmail)
	checkHTML(t, "GET Create variable, from the link", admin.get(list+"/new?name=SMTP_HOST"), variableNameInput("SMTP_HOST", ""))
	checkRedirect(t, "POST the project's own", admin.post(list, map[string]string{"name": "SMTP_HOST", "value": "smtp.project.test"}), variableURL(lab, "SMTP_HOST"))
	rec := admin.get(list)
	checkInOrder(t, "GET the variables after it", rec, ">smtp.project.test</span>", `<h2 id="platform-variables"`, createOwn("API_TOKEN"),
		value, `<span class="tag">Overridden</span>`,
		`<a href="`+variableURL(lab, "SMTP_HOST")+`" class="link">The project's own<span class="sr-only"> SMTP_HOST</span></a>`, inAdmin("SMTP_HOST"))
	if strings.Contains(rec.Body.String(), createOwn("SMTP_HOST")) {
		t.Error("GET the variables after it: the overridden variable still has the link to create the project's own")
	}

	// Should the call for the platform's fail, the project's own still show.
	api.platformVariablesBroken = true
	rec = admin.get(list)
	checkPage(t, "GET the variables without the platform's", rec, http.StatusOK, "smtp.project.test", "The platform's variables can't be shown.")
	if rows := tableRows(rec); len(rows) != 1 {
		t.Errorf("GET the variables without the platform's: %d rows, want the project's own", len(rows))
	}
}

// Deleting a project's own variable says that the project gets the
// platform's value, when the platform has one with the name, and that runs and
// deploys fail only when it has none.
func TestDeleteOverride(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	api.addPlatformVariable("SMTP_HOST", "smtp.platform.test", false)
	admin := signedInAs(t, api, adminEmail)
	warnings := []string{deleteVariableWarning, deleteOverrideWarning, deleteUnknownWarning}
	check := func(name, want string) {
		t.Helper()
		for _, target := range []string{variableURL(lab, name), variableURL(lab, name) + "/delete"} {
			rec := admin.get(target)
			checkPage(t, "GET "+target, rec, http.StatusOK)
			for _, warning := range warnings {
				if got := strings.Contains(rec.Body.String(), "<p class=\"text-muted\">"+html.EscapeString(warning)+"</p>") ||
					strings.Contains(rec.Body.String(), "<p class=\"max-w-2xl text-muted\">"+html.EscapeString(warning)+"</p>"); got != (warning == want) {
					t.Errorf("GET %s: the warning %q shows: %t", target, warning, got)
				}
			}
		}
	}
	api.addVariable(lab, "SMTP_HOST", "smtp.project.test", false)
	api.addVariable(lab, "ONLY_HERE", "x", false)
	check("SMTP_HOST", deleteOverrideWarning)
	check("ONLY_HERE", deleteVariableWarning)
	if !strings.Contains(deleteOverrideWarning, "the project gets the platform's value from its next run or deploy") ||
		strings.Contains(deleteOverrideWarning, "fail") {
		t.Errorf("the warning of an override is %q", deleteOverrideWarning)
	}
	// When the UI can't find out, it says both.
	api.platformVariablesBroken = true
	check("SMTP_HOST", deleteUnknownWarning)
}

// A platform playbook's variables that come from the platform are marked so,
// and aren't Missing, on its page and on the form that runs it. Its run, and a
// deployment, mark the platform's variables that they used.
func TestPlatformVariablesUsed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	pb := api.addPlatformPlaybook("Create a VM", masterPlaybook) // TOKEN and GREETING
	api.addPlatformVariable("TOKEN", platformSecret, true)
	admin := signedInAs(t, api, adminEmail)
	ref := func(name, rest string) string {
		return `<span class="tag font-mono wrap-anywhere">` + name + `</span>` + rest
	}
	const fromPlatform = `<span class="tag">Platform</span>`
	for _, target := range []string{platformURL(lab, pb.id), platformURL(lab, pb.id) + "/run"} {
		rec := admin.get(target)
		checkInOrder(t, "GET "+target, rec, ref("GREETING", ""), "Missing", ref("TOKEN", " "+fromPlatform))
		if n := strings.Count(rec.Body.String(), "Missing"); n != 1 {
			t.Errorf("GET %s: %d variables are Missing, want GREETING alone", target, n)
		}
	}
	// One that the project has too is its own.
	api.addVariable(lab, "GREETING", "hello", false)
	api.addPlatformVariable("GREETING", "the platform's", false)
	rec := admin.get(platformURL(lab, pb.id))
	if n := strings.Count(rec.Body.String(), fromPlatform); n != 1 || strings.Contains(rec.Body.String(), "Missing") {
		t.Errorf("GET the playbook, with both: %d variables are the platform's, want TOKEN alone, and none missing", n)
	}
	rec = admin.postValues(platformURL(lab, pb.id)+"/run", url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"run"}})
	if len(lab.runs) != 1 {
		t.Fatalf("POST Run playbook: %d runs, %d %.300s", len(lab.runs), rec.Code, rec.Body)
	}
	run := lab.runs[0]
	checkInOrder(t, "GET the run", admin.get(runURL(lab, run.id)), `<li class="tag font-mono">GREETING v1</li>`,
		`<li class="tag font-mono">TOKEN v1, secret, Platform</li>`)

	// Should the call for the platform's variables fail, none is marked.
	lab.variables = nil
	api.platformVariablesBroken = true
	rec = admin.get(platformURL(lab, pb.id))
	checkPage(t, "GET the playbook without the platform's variables", rec, http.StatusOK, "TOKEN", "GREETING")
	if strings.Contains(rec.Body.String(), "Missing") {
		t.Error("GET the playbook without the platform's variables: a variable is Missing, which the page can't know")
	}
}

// The label of a variable that a deployment or a run used.
func TestVariableUsedLabel(t *testing.T) {
	for want, x := range map[string]apiVariableUsed{
		"GREETING v2":                    {Name: "GREETING", Version: 2, Scope: "project"},
		"TOKEN v1, secret":               {Name: "TOKEN", Version: 1, Secret: true, Scope: "project"},
		"SMTP_HOST v3, Platform":         {Name: "SMTP_HOST", Version: 3, Scope: "platform"},
		"API_TOKEN v1, secret, Platform": {Name: "API_TOKEN", Version: 1, Secret: true, Scope: "platform"},
	} {
		if got := x.label(); got != want {
			t.Errorf("the label of %+v is %q, want %q", x, got, want)
		}
	}
}

// A warning's variable is the missing one that it names, as a playbook's
// validation and a Compose file's word it.
func TestMissingVariable(t *testing.T) {
	missing := []string{"DB", "DB_USER", "TAG"}
	for message, want := range map[string]string{
		"references the variable DB_USER, which neither the project nor the platform has: create it before running the playbook": "DB_USER",
		"neither the project nor the platform has the variable TAG: deploying fails until one does":                              "TAG",
		"container_name isn't supported by docker stack deploy, which ignores it":                                                "",
		"the TAG is a property that docker stack deploy ignores":                                                                 "",
		"neither the project nor the platform has the variable DB_HOST: deploying fails until one does":                          "",
	} {
		if got := missingVariable(message, missing); got != want {
			t.Errorf("the variable of %q is %q, want %q", message, got, want)
		}
	}
}
