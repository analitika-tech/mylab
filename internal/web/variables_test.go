package web

import (
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// The users of the variables' tests, besides the fake's admin, who holds
// no role in Lab, but may do anything in it, and its member, who maintains
// it, and the viewer of the SSH keys' tests, neither of whom sees its
// variables in the fake: one who holds variableReader, a custom project
// role that sees the variables, with their values, but changes nothing;
// one who holds variableWriter, which changes them, without seeing their
// values, but neither creates nor deletes one; and one who holds
// variableCreator, which creates them, without seeing their values, but
// changes none.
const (
	variableReaderEmail  = "vera@lab.test"
	variableWriterEmail  = "wade@lab.test"
	variableCreatorEmail = "cora@lab.test"
	variableReader       = "variable-reader"
	variableWriter       = "variable-writer"
	variableCreator      = "variable-creator"
)

// The secret values of the variables' tests, which no page may show: the
// lab database's password, the one that replaces it, and one too short for
// a secret.
const (
	labDBPassword     = "lab-database-secret-one"
	rotatedDBPassword = "lab-database-secret-two"
	shortSecret       = "pw-1234"
)

// The hints under the value of a variable's form that answers a post with
// a secret value, which no page shows: Create variable's, and a variable's
// page's.
const (
	typeValueAgainHint    = "Type the value again: no page shows a secret one, not even the one that you just typed."
	typeNewValueAgainHint = "Type the new value again, if you're changing it: no page shows a secret one, not even the one that you just typed."
)

// withVariablesLab adds the users of the variables' tests, and their roles,
// to api, which has the fake's admin and member, and returns Lab, a project
// without variables.
func withVariablesLab(api *fakeAPI) *fakeProject {
	api.addUser(viewerEmail, "Vic Viewer", "")
	api.addUser(variableReaderEmail, "Vera Reader", "")
	api.addUser(variableWriterEmail, "Wade Writer", "")
	api.addUser(variableCreatorEmail, "Cora Creator", "")
	api.addRole(variableReader, "project", []string{"project.read", "variables.read", "variables.read_values"})
	api.addRole(variableWriter, "project", []string{"project.read", "variables.read", "variables.update"})
	api.addRole(variableCreator, "project", []string{"project.read", "variables.read", "variables.create"})
	return api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, viewerEmail: {"viewer"}, variableReaderEmail: {variableReader},
		variableWriterEmail: {variableWriter}, variableCreatorEmail: {variableCreator},
	})
}

func variablesURL(p *fakeProject) string             { return "/projects/" + p.id + "/variables" }
func variableURL(p *fakeProject, name string) string { return variablesURL(p) + "/" + name }

// apiVariableCall returns the path, in the API, of the variable of p named
// name.
func apiVariableCall(p *fakeProject, name string) string { return apiVariablePath(p.id, name) }

// variablesNavCurrent is the side navigation's Variables link, current.
func variablesNavCurrent(p *fakeProject) string {
	return `<a href="` + variablesURL(p) + `" class="sidenav-link" aria-current="page">`
}

// variableNameInput returns the HTML of the name field of Create variable's
// form, whose value is value, up to rest, its last attributes, such as
// `required aria-describedby="name-hint">`, or the start of them.
func variableNameInput(value, rest string) string {
	return nameFieldPrefix + html.EscapeString(value) + `" class="field" autocomplete="off" autocapitalize="none" spellcheck="false" ` + rest
}

// valueArea returns the HTML of the value field of a variable's form: its
// last attributes, rest, such as `aria-describedby="value-hint">`, and its
// text, value.
func valueArea(rest, value string) string {
	return `<textarea id="value" name="value" rows="4" class="field font-mono text-code-02" spellcheck="false" autocomplete="off" ` +
		rest + "\n" + html.EscapeString(value) + "</textarea>"
}

// The value field of a variable's form, empty, with its hint, and with its
// error.
var (
	emptyValueArea   = valueArea(`aria-describedby="value-hint">`, "")
	invalidValueArea = valueArea(`aria-invalid="true" aria-describedby="value-error">`, "")
)

// secretBox returns the HTML of the box that makes a variable secret,
// checked if checked.
func secretBox(checked bool) string {
	state := ""
	if checked {
		state = " checked"
	}
	return `<input id="secret" name="secret" value="true" type="checkbox" class="peer checkbox"` + state + ` aria-describedby="secret-hint">`
}

// checkNoSecret fails the test if rec's page shows value, a secret one,
// which no page may, not even the form that posted it.
func checkNoSecret(t *testing.T, name string, rec *httptest.ResponseRecorder, value string) {
	t.Helper()
	if body := rec.Body.String(); strings.Contains(body, value) || strings.Contains(body, html.EscapeString(value)) {
		t.Errorf("%s: the page shows the secret value %q", name, value)
	}
}

// checkInOrder checks that rec's page has each of snippets, which are HTML,
// in their order.
func checkInOrder(t *testing.T, name string, rec *httptest.ResponseRecorder, snippets ...string) {
	t.Helper()
	body := rec.Body.String()
	for _, s := range snippets {
		_, after, found := strings.Cut(body, s)
		if !found {
			t.Errorf("%s: the page doesn't contain %s after what comes before it", name, s)
			return
		}
		body = after
	}
}

// valuesAsked returns, for each of the UI's GETs of path after the first
// skip, whether it asked for the values of the variables.
func valuesAsked(t *testing.T, api *fakeAPI, path string, skip int) []bool {
	t.Helper()
	var asked []bool
	for _, c := range callsOf(api, http.MethodGet, path)[skip:] {
		q, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatalf("the query of a call to %s: %v", path, err)
		}
		asked = append(asked, q.Get("include_values") == "true")
	}
	return asked
}

func TestVariablesSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	api.addVariable(lab, "DB_PASSWORD", labDBPassword, true)
	b := newBrowser(t, Config{}, api, nil)
	page := variableURL(lab, "DB_PASSWORD")
	for _, target := range []string{variablesURL(lab), variablesURL(lab) + "/new", page, page + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"Create variable": b.post(variablesURL(lab), map[string]string{"name": "DB_HOST", "description": "", "value": "db.lab.test"}),
		"a variable":      b.post(page, map[string]string{"description": "", "value": rotatedDBPassword}),
		"delete":          b.post(page+"/delete", nil),
	} {
		checkRedirect(t, "POST "+name+", signed out", rec, "/sign-in")
	}
	calls := len(api.callsTo(apiVariablesPath(lab.id))) + len(api.callsTo(apiVariableCall(lab, "DB_PASSWORD")))
	if x := lab.variables; calls > 0 || len(x) != 1 || x[0].value != labDBPassword {
		t.Errorf("the requests of a browser that's signed out: %d calls of the variables, and %d variables; want none, and DB_PASSWORD as it was", calls, len(x))
	}
}

func TestVariableList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	admin := signedInAs(t, api, adminEmail)
	list, listCall := variablesURL(lab), apiVariablesPath(lab.id)
	createLink := `<a href="` + list + `/new" class="btn btn-primary">Create variable</a>`
	valuesNeeded := "Seeing the others' values requires the permission variables.read_values."

	// Without variables, the list says so, and what to do for those who may
	// create one.
	rec := admin.get(list)
	checkPage(t, "GET the variables, without any", rec, http.StatusOK,
		"The environment variables that the project's stacks and playbooks reference by name. "+
			"The master keeps their values encrypted, and no page shows a secret one.",
		"The project has no variables yet. Create one for each value that its stacks and playbooks need, such as a database's password.")
	checkHTML(t, "GET the variables, without any", rec,
		`<title>Variables · Lab · mylab</title>`, `<h1 class="text-heading-04">Variables</h1>`, createLink, variablesNavCurrent(lab))
	if strings.Contains(rec.Body.String(), "<table") {
		t.Error("GET the variables, without any: a table, want none")
	}

	// The list follows the API's pages, in the order of the names. Each name
	// links to its variable's page. For those who may read the values, the
	// list asks for them, and shows each as it is, in code, or Empty; for
	// the others, it doesn't, shows Hidden, and says what seeing them
	// takes. A secret value is Secret: no page shows it.
	password := api.addVariable(lab, "DB_PASSWORD", labDBPassword, true)
	password.description = "The lab database's password."
	api.addVariable(lab, "FEATURE_FLAGS", "", false)
	host := api.addVariable(lab, "DB_HOST", "db.lab.test", false)
	host.description = "The database's host,\non the lab network."
	names := []string{"DB_HOST", "DB_PASSWORD", "FEATURE_FLAGS"}
	descriptions := []string{html.EscapeString(host.description), html.EscapeString(password.description), "—"}
	shown := `<span class="font-mono text-code-02 whitespace-pre-wrap wrap-anywhere line-clamp-3">db.lab.test</span>`
	writeOnly, hidden, empty := `<span class="tag">Secret</span>`, `<span class="text-muted">Hidden</span>`, `<span class="text-muted">Empty</span>`
	for _, tc := range []struct {
		email  string
		values []string
		asked  bool
	}{
		{adminEmail, []string{shown, writeOnly, empty}, true},
		{variableReaderEmail, []string{shown, writeOnly, empty}, true},
		{variableWriterEmail, []string{hidden, writeOnly, hidden}, false},
	} {
		name := "GET the variables, as " + tc.email
		gets := len(callsOf(api, http.MethodGet, listCall))
		rec := signedInAs(t, api, tc.email).get(list)
		checkPage(t, name, rec, http.StatusOK)
		checkHTML(t, name, rec, `<th scope="col" class="min-w-48">Name</th>`, `<th scope="col" class="min-w-48">Value</th>`,
			`<th scope="col" class="min-w-48">Description</th>`, variablesNavCurrent(lab))
		if got, want := valuesAsked(t, api, listCall, gets), []bool{tc.asked, tc.asked}; !slices.Equal(got, want) {
			t.Errorf("%s: the calls of the list asked for the values %v, want %v: 2 calls for 3 variables, 2 a page", name, got, want)
		}
		if got := contains(rec, valuesNeeded); got == tc.asked {
			t.Errorf("%s: it says what seeing the values takes: %t, want %t", name, got, !tc.asked)
		}
		rows := tableRows(rec)
		if len(rows) != len(names) {
			t.Fatalf("%s: %d rows, want %d", name, len(rows), len(names))
		}
		for i, n := range names {
			for _, w := range []string{
				`<td class="wrap-anywhere"><a href="` + variableURL(lab, n) + `" class="link font-mono text-code-02">` + n + `</a></td>`,
				`<td class="max-w-md">` + tc.values[i] + `</td>`,
				`<td class="max-w-md"><span class="line-clamp-3 whitespace-pre-wrap wrap-anywhere">` + descriptions[i] + `</span></td>`,
			} {
				if !strings.Contains(rows[i], w) {
					t.Errorf("%s: variable %d doesn't contain %s", name, i+1, w)
				}
			}
		}
		checkNoSecret(t, name, rec, labDBPassword)
	}

	// Creating a variable requires variables.create: a reader and a writer
	// get no Create variable, and the list of a project without variables
	// only says that it has none.
	for _, email := range []string{variableReaderEmail, variableWriterEmail} {
		if strings.Contains(signedInAs(t, api, email).get(list).Body.String(), createLink) {
			t.Errorf("GET the variables, as %s: Create variable, want it only for those who may create one", email)
		}
	}
	checkHTML(t, "GET the variables, as a variable creator", signedInAs(t, api, variableCreatorEmail).get(list), createLink)
	none := api.addProject("Empty", map[string][]string{variableReaderEmail: {variableReader}})
	rec = signedInAs(t, api, variableReaderEmail).get(variablesURL(none))
	checkPage(t, "GET the variables of a project without any, as a variable reader", rec, http.StatusOK, "The project has no variables yet.")
	if contains(rec, "Create one") {
		t.Error("GET the variables of a project without any, as a variable reader: it says to create one")
	}

	// Seeing the variables requires variables.read, which the fake's
	// maintainer and viewer lack: they get no Variables link, and the 403
	// page says what the list takes. A project that the user doesn't see is
	// the 404 page.
	for _, email := range []string{memberEmail, viewerEmail} {
		u := signedInAs(t, api, email)
		checkPage(t, "GET the variables, as "+email, u.get(list), http.StatusForbidden, "Not allowed", variablesNotAllowed)
		if strings.Contains(u.get("/projects/"+lab.id).Body.String(), `href="`+list+`"`) {
			t.Errorf("GET the project, as %s: a Variables link, want none", email)
		}
	}
	for _, email := range []string{adminEmail, variableWriterEmail} {
		if !strings.Contains(signedInAs(t, api, email).get("/projects/"+lab.id).Body.String(), `<a href="`+list+`" class="sidenav-link">`) {
			t.Errorf("GET the project, as %s: no Variables link", email)
		}
	}
	unseen := api.addProject("Hidden", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET the variables of a project that the user doesn't see", signedInAs(t, api, variableReaderEmail).get(variablesURL(unseen)),
		http.StatusNotFound, "Page not found", "The project doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, listCall), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET the variables when the API fails", fails.get(list), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestCreateVariable(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	api.addVariable(lab, "DB_HOST", "db.lab.test", false)
	admin := signedInAs(t, api, adminEmail)
	list, form := variablesURL(lab), variablesURL(lab)+"/new"
	createCall := apiVariablesPath(lab.id)
	title := `<title>Create variable · Lab · mylab</title>`
	formStart := `<form method="post" action="` + list + `" class="panel space-y-8 p-4">`

	// The form asks for the variable's name, its description, its value,
	// and whether it's secret, and posts to the list.
	rec := admin.get(form)
	checkPage(t, "GET Create variable", rec, http.StatusOK,
		"1 to 128 upper-case letters, digits and underscores, not starting with a digit, such as DB_PASSWORD, unique in the project. It never changes.",
		"Up to 64 KiB of text, or empty.",
		"No page shows a secret value, and the output of the project's runs and deploys masks it. "+
			"It must be at least 8 characters, without the white space around it. A secret variable stays secret.")
	checkHTML(t, "GET Create variable", rec,
		"The project's stacks and playbooks reference a variable by its name. The master keeps its value encrypted, and no page shows a secret one.",
		title, `<h1 class="text-heading-04">Create variable</h1>`,
		`<label for="secret" class="flex min-h-5 cursor-pointer flex-wrap items-center gap-x-2 text-body-compact-01">Secret</label>`,
		`<a href="`+list+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-primary">Create variable</button>`,
		themeBackTo(form),
		variablesNavCurrent(lab))
	checkInOrder(t, "GET Create variable", rec,
		formStart,
		variableNameInput("", `required aria-describedby="name-hint">`),
		descriptionPrefix+"</textarea>",
		`<label for="value" class="label">Value</label>`,
		emptyValueArea,
		secretBox(false))

	// Create variable creates the variable, and goes to its page, which says
	// that it was created, once. The API gets the form, with the line breaks
	// of the description and the value as LF.
	rec = admin.post(list, map[string]string{
		"name": "GREETING", "description": "Shown at sign-in.\r\nOn every page.", "value": "Welcome to the lab.\r\nBe kind.",
	})
	page := variableURL(lab, "GREETING")
	checkRedirect(t, "POST Create variable", rec, page)
	want := map[string]string{
		"name": `"GREETING"`, "description": `"Shown at sign-in.\nOn every page."`, "secret": "false", "value": `"Welcome to the lab.\nBe kind."`,
	}
	if got := lastBodyOf(t, api, http.MethodPost, createCall); !maps.Equal(got, want) {
		t.Errorf("POST Create variable: the API got %v, want %v", got, want)
	}
	if len(lab.variables) != 2 {
		t.Fatalf("POST Create variable: %d variables, want 2", len(lab.variables))
	}
	if x := lab.variables[1]; x.name != "GREETING" || x.secret || x.value != "Welcome to the lab.\nBe kind." || x.description != "Shown at sign-in.\nOn every page." {
		t.Errorf("POST Create variable: the variable %s, %q, secret %t, with %q", x.name, x.description, x.secret, x.value)
	}
	rec = admin.get(page)
	checkPage(t, "GET the variable after it", rec, http.StatusOK, "Variable created.")
	checkHTML(t, "GET the variable after it", rec, successNotice, `<h1 class="text-heading-04 wrap-anywhere">GREETING</h1>`,
		valueArea(`aria-describedby="value-hint">`, "Welcome to the lab.\nBe kind."))
	if contains(admin.get(page), "Variable created.") {
		t.Error("GET the variable again: it says again that it was created")
	}

	// A secret variable's page says that it is, and no page shows its
	// value.
	rec = admin.post(list, map[string]string{"name": "DB_PASSWORD", "description": "", "value": labDBPassword, "secret": "true"})
	secretPage := variableURL(lab, "DB_PASSWORD")
	checkRedirect(t, "POST Create variable, secret", rec, secretPage)
	want = map[string]string{"name": `"DB_PASSWORD"`, "description": `""`, "secret": "true", "value": `"` + labDBPassword + `"`}
	if got := lastBodyOf(t, api, http.MethodPost, createCall); !maps.Equal(got, want) {
		t.Errorf("POST Create variable, secret: the API got %v, want %v", got, want)
	}
	if x := lab.variables[len(lab.variables)-1]; x.name != "DB_PASSWORD" || !x.secret || x.value != labDBPassword {
		t.Errorf("POST Create variable, secret: the variable %s, secret %t", x.name, x.secret)
	}
	rec = admin.get(secretPage)
	checkPage(t, "GET the secret variable after it", rec, http.StatusOK, "Variable created.")
	checkHTML(t, "GET the secret variable after it", rec, `<dt class="label">Value</dt><dd class="text-body-compact-01"><span class="tag">Secret</span></dd>`)
	checkNoSecret(t, "GET the secret variable after it", rec, labDBPassword)
	variables := len(lab.variables)

	// A form that the API refuses keeps what was posted, and says what's
	// wrong, under the fields.
	base := map[string]string{"name": "API_URL", "description": "", "value": "https://api.lab.test"}
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		texts   []string
		html    []string
	}{
		{"a name that's taken", map[string]string{"name": "DB_HOST"}, http.StatusConflict,
			[]string{"Variable not created.", "Fix the error below and try again.", "Name is taken."},
			[]string{variableNameInput("DB_HOST", `required aria-invalid="true" aria-describedby="name-error">`),
				`<p id="name-error" class="error">Name is taken.</p>`}},
		{"a name that starts with MYLAB_", map[string]string{"name": "MYLAB_URL"}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Fix the error below and try again.", reservedNameError}, nil},
		{"the shell's PATH", map[string]string{"name": "PATH"}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", reservedNameError}, nil},
		{"a name in lower case", map[string]string{"name": "api_url"}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Fix the error below and try again.", variableNameError},
			[]string{variableNameInput("api_url", `required aria-invalid="true" aria-describedby="name-error">`)}},
		{"a name that starts with a digit", map[string]string{"name": "1_URL"}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", variableNameError}, nil},
		{"a description that's too long", map[string]string{"description": strings.Repeat("a", 10001)}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Description must be at most 10,000 characters."}, nil},
		{"a value that's too long", map[string]string{"value": strings.Repeat("v", 65537)}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Value is longer than 65536 bytes."},
			[]string{valueArea(`aria-invalid="true" aria-describedby="value-error">`, strings.Repeat("v", 65537))}},
		{"a reserved name and a description that's too long", map[string]string{"name": "DOCKER_HOST", "description": strings.Repeat("a", 10001)},
			http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Fix the errors below and try again.", reservedNameError, "Description must be at most 10,000 characters."}, nil},
		{"a name that the API fails", map[string]string{"name": brokenName}, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal"}, nil},
	} {
		name := "POST Create variable with " + tc.name
		values := maps.Clone(base)
		maps.Copy(values, tc.changes)
		rec := admin.post(list, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec, append([]string{
			title, errorNotice, formStart,
			variableNameInput(values["name"], "required"),
			"\n" + values["description"] + "</textarea>",
			"\n" + values["value"] + "</textarea>",
			secretBox(false),
			themeBackTo(form),
		}, tc.html...)...)
		if contains(rec, typeValueAgainHint) {
			t.Errorf("%s: it says to type the value again, which the form has", name)
		}
		if len(lab.variables) != variables {
			t.Errorf("%s: %d variables, want %d", name, len(lab.variables), variables)
		}
	}

	// A secret value is never in the form again: should the post fail, the
	// field is empty, and says to type the value again, after what's wrong
	// with it, if anything. The box stays checked.
	secretBase := map[string]string{"name": "API_KEY", "description": "", "value": labDBPassword, "secret": "true"}
	for _, tc := range []struct {
		name    string
		changes map[string]string
		status  int
		texts   []string
		value   string
	}{
		{"a secret whose name is taken", map[string]string{"name": "DB_HOST"}, http.StatusConflict,
			[]string{"Variable not created.", "Fix the error below and try again.", "Name is taken.", typeValueAgainHint}, emptyValueArea},
		{"a secret value that's too short", map[string]string{"value": shortSecret}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", "Fix the error below and try again.", secretTooShortError + " " + typeValueAgainHint}, invalidValueArea},
		{"an empty secret value", map[string]string{"value": ""}, http.StatusUnprocessableEntity,
			[]string{"Variable not created.", secretTooShortError}, invalidValueArea},
		{"a secret that the API fails", map[string]string{"name": brokenName}, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal", typeValueAgainHint}, emptyValueArea},
	} {
		name := "POST Create variable with " + tc.name
		values := maps.Clone(secretBase)
		maps.Copy(values, tc.changes)
		rec := admin.post(list, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec, title, errorNotice, formStart, variableNameInput(values["name"], "required"), tc.value, secretBox(true), themeBackTo(form))
		if values["value"] == "" {
			if contains(rec, typeValueAgainHint) {
				t.Errorf("%s: it says to type the value again, which the post hadn't", name)
			}
		} else {
			checkNoSecret(t, name, rec, values["value"])
		}
		if len(lab.variables) != variables {
			t.Errorf("%s: %d variables, want %d", name, len(lab.variables), variables)
		}
	}

	// Any other failure gets its notice, above the form, and a 429 the API's
	// Retry-After; a project that has as many variables as it can says so.
	// A permission that the user lost, or a project that's gone, is the
	// error page.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the project has as many variables as it can", refusing(api, http.MethodPost, createCall, http.StatusUnprocessableEntity,
			"variable_limit_reached", "the project has 1000 variables, the most that it can have"), http.StatusUnprocessableEntity,
			[]string{"Variable not created.", variableLimitMessage, typeValueAgainHint}},
		{"the API limits the posts", limiting(api, http.MethodPost, createCall, 42), http.StatusTooManyRequests,
			[]string{"Too many attempts.", "Try again in 42 seconds.", typeValueAgainHint}},
		{"the user lost variables.create", refusing(api, http.MethodPost, createCall, http.StatusForbidden, "permission_denied",
			"the operation requires the permission variables.create"), http.StatusForbidden,
			[]string{"Not allowed", "The operation requires the permission variables.create."}},
		{"the project is gone", refusing(api, http.MethodPost, createCall, http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		name := "POST Create variable when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.post(list, secretBase)
		checkPage(t, name, rec, tc.status, tc.texts...)
		if tc.status == http.StatusUnprocessableEntity || tc.status == http.StatusTooManyRequests {
			checkHTML(t, name, rec, title, formStart, variableNameInput("API_KEY", "required"), emptyValueArea, secretBox(true))
		}
		checkNoSecret(t, name, rec, labDBPassword)
		retryAfter := ""
		if tc.status == http.StatusTooManyRequests {
			retryAfter = "42"
		}
		if got := rec.Header().Get("Retry-After"); got != retryAfter {
			t.Errorf("%s: Retry-After %q, want %q", name, got, retryAfter)
		}
	}

	// Creating a variable requires variables.create, which a reader, a
	// writer, and the fake's maintainer and viewer lack: the 403 page says
	// so, and the API isn't asked to create one.
	posts := len(callsOf(api, http.MethodPost, createCall))
	for _, email := range []string{variableReaderEmail, variableWriterEmail, memberEmail, viewerEmail} {
		u := signedInAs(t, api, email)
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"GET Create variable":  u.get(form),
			"POST Create variable": u.post(list, base),
		} {
			checkPage(t, name+", as "+email, rec, http.StatusForbidden, "Not allowed", createVariableNotAllowed)
		}
	}
	if n := len(callsOf(api, http.MethodPost, createCall)) - posts; n != 0 {
		t.Errorf("POST Create variable, as those who may not create variables: %d calls to create one, want none", n)
	}

	// A creator may create one. The longest post that the form makes isn't
	// too large: a name of 128 characters, a description of 10,000
	// characters of 4 bytes, and a value of 64 KiB of line breaks, which a
	// browser posts as CRLF, as this post does, 6 bytes each, escaped.
	creator := signedInAs(t, api, variableCreatorEmail)
	checkPage(t, "GET Create variable, as a variable creator", creator.get(form), http.StatusOK)
	checkRedirect(t, "POST Create variable, as a variable creator", creator.post(list, base), variableURL(lab, "API_URL"))
	longestName := strings.Repeat("L", 128)
	longest := map[string]string{"name": longestName, "description": strings.Repeat("😀", 10000), "value": strings.Repeat("\r\n", 65536)}
	checkRedirect(t, "POST Create variable, as long as it gets", admin.post(list, longest), variableURL(lab, longestName))
	if x := lab.variables[len(lab.variables)-1]; x.name != longestName || x.value != strings.Repeat("\n", 65536) {
		t.Errorf("POST Create variable, as long as it gets: the variable %s, with %d bytes", x.name, len(x.value))
	}
}

func TestVariablePage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	host := api.addVariable(lab, "DB_HOST", "db.lab.test", false)
	host.description = "The database's host."
	api.addVariable(lab, "DB_PASSWORD", labDBPassword, true)
	api.addVariable(lab, "FEATURE_FLAGS", "", false)
	admin := signedInAs(t, api, adminEmail)
	page, call := variableURL(lab, "DB_HOST"), apiVariableCall(lab, "DB_HOST")
	formStart := `<form method="post" action="` + page + `" class="panel space-y-8 p-4">`
	description := `<dt class="label">Description</dt><dd class="text-body-01 whitespace-pre-wrap wrap-anywhere">The database&#39;s host.</dd>`
	hiddenValue := `<dt class="label">Value</dt><dd class="text-body-compact-01"><span class="text-muted">Hidden</span></dd>` +
		`<dd class="helper">Seeing it requires the permission variables.read_values.</dd>`

	// The page shows the variable; for those who may change it, its form,
	// which has its value, and the page then shows it only there; and for
	// those who may delete it, the way to. It asks for the value, which the
	// admin may see.
	gets := len(callsOf(api, http.MethodGet, call))
	rec := admin.get(page)
	checkPage(t, "GET a variable", rec, http.StatusOK,
		"The project's stacks and playbooks reference the variable by its name, which never changes.",
		"Up to 64 KiB of text, or empty.",
		"No page shows the value again, and the output of the project's runs and deploys that start from then on masks it: "+
			"earlier output keeps it. It must be at least 8 characters, without the white space around it. A secret variable stays secret.",
		deleteVariableWarning)
	checkHTML(t, "GET a variable", rec,
		`<title>DB_HOST · Lab · mylab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">DB_HOST</h1>`,
		`<dt class="label">Version</dt><dd class="font-mono text-code-02">1</dd><dd class="helper">1 at first, and 1 more on each change of the value.</dd>`,
		`<dt class="label">Created (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<dt class="label">Updated (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<h2 class="text-heading-03">Edit variable</h2>`,
		`<button type="submit" class="btn btn-primary">Save</button>`,
		`<h2 class="text-heading-03">Delete variable</h2>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete variable</a>`,
		themeBackTo(page),
		variablesNavCurrent(lab))
	checkInOrder(t, "GET a variable", rec,
		formStart,
		descriptionPrefix+"The database&#39;s host.</textarea>",
		`<label for="value" class="label">Value</label>`,
		valueArea(`aria-describedby="value-hint">`, "db.lab.test"),
		secretBox(false))
	for _, s := range []string{`id="name"`, `<dt class="label">Description</dt>`, `<dt class="label">Value</dt>`} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a variable: the page contains %s, want the variable's fields only in its form", s)
		}
	}
	if got := valuesAsked(t, api, call, gets); !slices.Equal(got, []bool{true}) {
		t.Errorf("GET a variable: the calls of the variable asked for its value %v, want [true]", got)
	}

	// A secret variable's page says that it is, and its form asks for a new
	// value, which keeps the stored one if it's empty, without the box: a
	// secret variable stays secret. No page shows the value.
	secretPage := variableURL(lab, "DB_PASSWORD")
	rec = admin.get(secretPage)
	checkPage(t, "GET a secret variable", rec, http.StatusOK,
		"The project's stacks and playbooks reference the variable by its name, which never changes. "+
			"Its value is secret: no page shows it, and the output of the project's runs and deploys masks it.",
		"Leave it empty to keep the stored one, which no page shows.")
	checkHTML(t, "GET a secret variable", rec,
		`<dt class="label">Value</dt><dd class="text-body-compact-01"><span class="tag">Secret</span></dd>`+
			`<dd class="helper">The master keeps it encrypted, and no page shows it.</dd>`,
		`<label for="value" class="label">New value</label>`,
		emptyValueArea)
	if strings.Contains(rec.Body.String(), `id="secret"`) {
		t.Error("GET a secret variable: the box that makes it secret, want none")
	}
	checkNoSecret(t, "GET a secret variable", rec, labDBPassword)

	// A reader sees the variable, with its description and its value, but
	// changes nothing. An empty value says that it is.
	reader := signedInAs(t, api, variableReaderEmail)
	rec = reader.get(page)
	checkPage(t, "GET a variable, as a variable reader", rec, http.StatusOK)
	checkHTML(t, "GET a variable, as a variable reader", rec, description,
		`<dt class="label">Value</dt><dd class="text-body-compact-01">`+
			`<span class="font-mono text-code-02 whitespace-pre-wrap wrap-anywhere block max-h-96 overflow-y-auto">db.lab.test</span></dd></div>`)
	for _, s := range []string{`<form method="post" action="` + page + `"`, `href="` + page + `/delete"`, "Edit variable", `id="value"`} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a variable, as a variable reader: the page contains %s, want it only for those who may", s)
		}
	}
	checkHTML(t, "GET an empty variable, as a variable reader", reader.get(variableURL(lab, "FEATURE_FLAGS")),
		`<dt class="label">Value</dt><dd class="text-body-compact-01"><span class="text-muted">Empty</span></dd></div>`)
	rec = reader.get(secretPage)
	checkHTML(t, "GET a secret variable, as a variable reader", rec, `<span class="tag">Secret</span>`)
	checkNoSecret(t, "GET a secret variable, as a variable reader", rec, labDBPassword)

	// A writer, who may change the variable without seeing its value, gets
	// its form, with a new value, which keeps the stored one if it's empty,
	// and no way to delete it. The page doesn't ask for the value.
	gets = len(callsOf(api, http.MethodGet, call))
	rec = signedInAs(t, api, variableWriterEmail).get(page)
	checkPage(t, "GET a variable, as a variable writer", rec, http.StatusOK,
		"Leave it empty to keep the stored one. Seeing it requires the permission variables.read_values.")
	checkHTML(t, "GET a variable, as a variable writer", rec, hiddenValue, formStart,
		`<label for="value" class="label">New value</label>`, emptyValueArea, secretBox(false))
	if s := rec.Body.String(); strings.Contains(s, `href="`+page+`/delete"`) || strings.Contains(s, "db.lab.test") {
		t.Error("GET a variable, as a variable writer: the way to delete it, or its value; want neither")
	}
	if got := valuesAsked(t, api, call, gets); !slices.Equal(got, []bool{false}) {
		t.Errorf("GET a variable, as a variable writer: the calls of the variable asked for its value %v, want [false]", got)
	}

	// A creator, who may neither see the value nor change the variable,
	// sees its description, and what seeing its value takes.
	rec = signedInAs(t, api, variableCreatorEmail).get(page)
	checkHTML(t, "GET a variable, as a variable creator", rec, description, hiddenValue)
	if strings.Contains(rec.Body.String(), `<form method="post" action="`+page+`"`) {
		t.Error("GET a variable, as a variable creator: its form, want it only for those who may change it")
	}

	// Seeing a variable requires variables.read. A variable that doesn't
	// exist, or that's another project's, is the 404 page.
	for _, email := range []string{memberEmail, viewerEmail} {
		checkPage(t, "GET a variable, as "+email, signedInAs(t, api, email).get(page), http.StatusForbidden, "Not allowed", variablesNotAllowed)
	}
	other := api.addProject("Other", nil)
	api.addVariable(other, "OTHER_HOST", "db.other.test", false)
	for name, target := range map[string]string{
		"a variable that doesn't exist": variablesURL(lab) + "/DB_NAME",
		"another project's variable":    variablesURL(lab) + "/OTHER_HOST",
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found", "The variable doesn't exist.")
	}

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, call), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET a variable when the API fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestSaveVariable(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	host := api.addVariable(lab, "DB_HOST", "db.lab.test", false)
	password := api.addVariable(lab, "DB_PASSWORD", labDBPassword, true)
	apiURL := api.addVariable(lab, "API_URL", "https://api.lab.test", false)
	pin := api.addVariable(lab, "PIN", "4821", false)
	admin, writer := signedInAs(t, api, adminEmail), signedInAs(t, api, variableWriterEmail)
	page, call := variableURL(lab, "DB_HOST"), apiVariableCall(lab, "DB_HOST")
	secretPage, secretCall := variableURL(lab, "DB_PASSWORD"), apiVariableCall(lab, "DB_PASSWORD")
	apiURLPage, apiURLCall := variableURL(lab, "API_URL"), apiVariableCall(lab, "API_URL")
	pinPage, pinCall := variableURL(lab, "PIN"), apiVariableCall(lab, "PIN")

	// checkBody checks the body of the UI's last call to change the
	// variable at call: each of its fields' JSON.
	checkBody := func(name, call string, want map[string]string) {
		t.Helper()
		if got := lastBodyOf(t, api, http.MethodPatch, call); !maps.Equal(got, want) {
			t.Errorf("%s: the API got %v, want %v", name, got, want)
		}
	}

	// The API gets the description, with its line breaks as LF, and the
	// value, which the form shows: a change of it adds 1 to the version.
	// The page says that the variable is saved. The post asks for the
	// value, which the admin may see.
	gets := len(callsOf(api, http.MethodGet, call))
	rec := admin.post(page, map[string]string{"description": "The database's host.\r\nOn the lab network.", "value": "db-2.lab.test"})
	checkRedirect(t, "POST a variable", rec, page)
	checkBody("POST a variable", call, map[string]string{"description": `"The database's host.\nOn the lab network."`, "value": `"db-2.lab.test"`})
	if host.value != "db-2.lab.test" || host.version != 2 || host.description != "The database's host.\nOn the lab network." {
		t.Errorf("POST a variable: the variable %q, with %q, version %d", host.description, host.value, host.version)
	}
	if got := valuesAsked(t, api, call, gets); !slices.Equal(got, []bool{true}) {
		t.Errorf("POST a variable: the calls of the variable asked for its value %v, want [true]", got)
	}
	rec = admin.get(page)
	checkPage(t, "GET the variable after it", rec, http.StatusOK, "Variable saved.")
	checkHTML(t, "GET the variable after it", rec, successNotice,
		descriptionPrefix+"The database&#39;s host.\nOn the lab network.</textarea>",
		valueArea(`aria-describedby="value-hint">`, "db-2.lab.test"),
		`<dt class="label">Version</dt><dd class="font-mono text-code-02">2</dd>`)

	// A writer, who doesn't see the value, gives a new one, which the post
	// sends only if it isn't empty: the variable keeps its stored one
	// otherwise. The post doesn't ask for the value.
	gets = len(callsOf(api, http.MethodGet, call))
	checkRedirect(t, "POST a variable, as a variable writer", writer.post(page, map[string]string{"description": "Edited.", "value": ""}), page)
	checkBody("POST a variable, as a variable writer", call, map[string]string{"description": `"Edited."`})
	if host.value != "db-2.lab.test" || host.version != 2 || host.description != "Edited." {
		t.Errorf("POST a variable, as a variable writer: the variable %q, with %q, version %d", host.description, host.value, host.version)
	}
	checkRedirect(t, "POST a variable with a new value, as a variable writer",
		writer.post(page, map[string]string{"description": "Edited.", "value": "db-3.lab.test"}), page)
	checkBody("POST a variable with a new value, as a variable writer", call, map[string]string{"description": `"Edited."`, "value": `"db-3.lab.test"`})
	if host.value != "db-3.lab.test" || host.version != 3 {
		t.Errorf("POST a variable with a new value, as a variable writer: the variable has %q, version %d", host.value, host.version)
	}
	if got := valuesAsked(t, api, call, gets); !slices.Equal(got, []bool{false, false}) {
		t.Errorf("POST a variable, as a variable writer: the calls of the variable asked for its value %v, want [false false]", got)
	}

	// The value that the form shows is the value, which the post always
	// sends: an empty one empties the variable.
	checkRedirect(t, "POST a variable with an empty value", admin.post(page, map[string]string{"description": "", "value": ""}), page)
	checkBody("POST a variable with an empty value", call, map[string]string{"description": `""`, "value": `""`})
	if host.value != "" || host.version != 4 {
		t.Errorf("POST a variable with an empty value: the variable has %q, version %d", host.value, host.version)
	}

	// A secret variable's field is a new value too: if it's empty, the
	// variable keeps its stored one, and otherwise the new one replaces it.
	// The post never sends the flag, which can't turn off, even with the
	// box's field. No page shows either value.
	checkRedirect(t, "POST a secret variable",
		admin.post(secretPage, map[string]string{"description": "Rotated monthly.", "value": "", "secret": "true"}), secretPage)
	checkBody("POST a secret variable", secretCall, map[string]string{"description": `"Rotated monthly."`})
	if password.value != labDBPassword || password.version != 1 || password.description != "Rotated monthly." {
		t.Errorf("POST a secret variable: the variable %q, version %d, with its stored value: %t", password.description, password.version, password.value == labDBPassword)
	}
	checkRedirect(t, "POST a secret variable with a new value",
		admin.post(secretPage, map[string]string{"description": "Rotated monthly.", "value": rotatedDBPassword}), secretPage)
	checkBody("POST a secret variable with a new value", secretCall,
		map[string]string{"description": `"Rotated monthly."`, "value": `"` + rotatedDBPassword + `"`})
	if password.value != rotatedDBPassword || password.version != 2 || !password.secret {
		t.Errorf("POST a secret variable with a new value: version %d, secret %t, with the new value: %t", password.version, password.secret, password.value == rotatedDBPassword)
	}
	rec = admin.get(secretPage)
	checkPage(t, "GET the secret variable after it", rec, http.StatusOK, "Variable saved.")
	checkHTML(t, "GET the secret variable after it", rec, `<dt class="label">Version</dt><dd class="font-mono text-code-02">2</dd>`, emptyValueArea)
	checkNoSecret(t, "GET the secret variable after it", rec, labDBPassword)
	checkNoSecret(t, "GET the secret variable after it", rec, rotatedDBPassword)

	// The box makes the variable secret: the API gets the flag, with the
	// value that the form shows, which doesn't change the version if it's
	// the stored one. The page then says that the variable is secret, and
	// shows its value no more.
	checkRedirect(t, "POST a variable, secret", admin.post(apiURLPage, map[string]string{
		"description": "", "value": "https://api.lab.test", "secret": "true",
	}), apiURLPage)
	checkBody("POST a variable, secret", apiURLCall, map[string]string{"description": `""`, "secret": "true", "value": `"https://api.lab.test"`})
	if !apiURL.secret || apiURL.value != "https://api.lab.test" || apiURL.version != 1 {
		t.Errorf("POST a variable, secret: the variable is secret: %t, with %q, version %d", apiURL.secret, apiURL.value, apiURL.version)
	}
	rec = admin.get(apiURLPage)
	checkPage(t, "GET the variable after it", rec, http.StatusOK, "Variable saved.")
	checkHTML(t, "GET the variable after it", rec, `<span class="tag">Secret</span>`, `<label for="value" class="label">New value</label>`, emptyValueArea)
	if strings.Contains(rec.Body.String(), `id="secret"`) {
		t.Error("GET the variable after it: the box that makes it secret, want none")
	}
	checkNoSecret(t, "GET the variable after it", rec, "https://api.lab.test")

	// A value too short for a secret says so, under the field, which keeps
	// the stored value, and the box stays checked. Should the post have had
	// another value, which no page shows, since it was to be secret, the
	// error says to type it again.
	rec = admin.post(pinPage, map[string]string{"description": "", "value": "4821", "secret": "true"})
	checkBody("POST a variable, secret, with a short value", pinCall, map[string]string{"description": `""`, "secret": "true", "value": `"4821"`})
	checkPage(t, "POST a variable, secret, with a short value", rec, http.StatusUnprocessableEntity,
		"Variable not saved.", "Fix the error below and try again.", secretTooShortError)
	checkHTML(t, "POST a variable, secret, with a short value", rec,
		`<title>PIN · Lab · mylab</title>`, errorNotice,
		valueArea(`aria-invalid="true" aria-describedby="value-error">`, "4821"),
		`<p id="value-error" class="error">`+secretTooShortError+`</p>`,
		secretBox(true), themeBackTo(pinPage))
	rec = admin.post(pinPage, map[string]string{"description": "", "value": shortSecret, "secret": "true"})
	checkPage(t, "POST a variable, secret, with another short value", rec, http.StatusUnprocessableEntity,
		"Variable not saved.", secretTooShortError+" "+typeNewValueAgainHint)
	checkHTML(t, "POST a variable, secret, with another short value", rec,
		valueArea(`aria-invalid="true" aria-describedby="value-error">`, "4821"), secretBox(true))
	checkNoSecret(t, "POST a variable, secret, with another short value", rec, shortSecret)

	// A writer, who doesn't see the value, makes the variable secret with
	// its stored value, if the field is empty: the API's error about it goes
	// under the field.
	rec = writer.post(pinPage, map[string]string{"description": "", "value": "", "secret": "true"})
	checkBody("POST a variable, secret, as a variable writer", pinCall, map[string]string{"description": `""`, "secret": "true"})
	checkPage(t, "POST a variable, secret, as a variable writer", rec, http.StatusUnprocessableEntity,
		"Variable not saved.", "Fix the error below and try again.", storedTooShortError)
	checkHTML(t, "POST a variable, secret, as a variable writer", rec,
		`<label for="value" class="label">New value</label>`, invalidValueArea, secretBox(true))
	if strings.Contains(rec.Body.String(), "4821") {
		t.Error("POST a variable, secret, as a variable writer: the page shows the value, which the writer may not see")
	}
	if pin.secret || pin.value != "4821" || pin.version != 1 {
		t.Errorf("the posts that make PIN secret, with a short value: it's secret: %t, with %q, version %d", pin.secret, pin.value, pin.version)
	}
	longPIN := "4821-7730-1964"
	checkRedirect(t, "POST a variable, secret, with a long value",
		admin.post(pinPage, map[string]string{"description": "", "value": longPIN, "secret": "true"}), pinPage)
	if !pin.secret || pin.value != longPIN || pin.version != 2 {
		t.Errorf("POST a variable, secret, with a long value: it's secret: %t, version %d", pin.secret, pin.version)
	}
	checkNoSecret(t, "GET the variable after it", admin.get(pinPage), longPIN)

	// A form that the API refuses keeps what was posted, but a value that's
	// secret, or was to be, and says what's wrong, beside the variable as
	// it is. A variable whose value the page shows keeps the stored one in
	// the field, since the post was to make it secret: DB_HOST's is
	// db.lab.test again, which an empty field couldn't pass for.
	host.value = "db.lab.test"
	vars := []*fakeVariable{host, password, apiURL, pin}
	for _, tc := range []struct {
		name   string
		target string
		values map[string]string
		status int
		texts  []string
		html   []string
	}{
		{"a description that's too long", page, map[string]string{"description": strings.Repeat("a", 10001), "value": "db-4.lab.test"},
			http.StatusUnprocessableEntity, []string{"Variable not saved.", "Fix the error below and try again.", "Description must be at most 10,000 characters."},
			[]string{valueArea(`aria-describedby="value-hint">`, "db-4.lab.test"), secretBox(false)}},
		{"a value that's too long", page, map[string]string{"description": "", "value": strings.Repeat("v", 65537)},
			http.StatusUnprocessableEntity, []string{"Variable not saved.", "Value is longer than 65536 bytes."},
			[]string{valueArea(`aria-invalid="true" aria-describedby="value-error">`, strings.Repeat("v", 65537))}},
		{"a description that the API fails", page, map[string]string{"description": brokenName, "value": "db-4.lab.test"},
			http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"},
			[]string{valueArea(`aria-describedby="value-hint">`, "db-4.lab.test")}},
		{"a new value, secret, and a description that's too long", page,
			map[string]string{"description": strings.Repeat("a", 10001), "value": labDBPassword, "secret": "true"},
			http.StatusUnprocessableEntity, []string{"Variable not saved.", "Description must be at most 10,000 characters.", typeNewValueAgainHint},
			[]string{valueArea(`aria-describedby="value-hint">`, "db.lab.test"), secretBox(true)}},
		{"a secret's new value that's too short", secretPage, map[string]string{"description": "", "value": shortSecret},
			http.StatusUnprocessableEntity, []string{"Variable not saved.", "Fix the error below and try again.", secretTooShortError + " " + typeNewValueAgainHint},
			[]string{invalidValueArea}},
		{"a secret's new value and a description that's too long", secretPage,
			map[string]string{"description": strings.Repeat("a", 10001), "value": labDBPassword},
			http.StatusUnprocessableEntity, []string{"Variable not saved.", "Description must be at most 10,000 characters.", typeNewValueAgainHint},
			[]string{emptyValueArea}},
		{"a secret's new value and a description that the API fails", secretPage, map[string]string{"description": brokenName, "value": labDBPassword},
			http.StatusInternalServerError, []string{"Something went wrong.", "req-internal", typeNewValueAgainHint},
			[]string{emptyValueArea}},
	} {
		name := "POST a variable with " + tc.name
		before := make([]fakeVariable, len(vars))
		for i, x := range vars {
			before[i] = *x
		}
		rec := admin.post(tc.target, tc.values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec, append([]string{
			errorNotice, `<form method="post" action="` + tc.target + `" class="panel space-y-8 p-4">`,
			"\n" + tc.values["description"] + "</textarea>", themeBackTo(tc.target),
		}, tc.html...)...)
		if tc.target == secretPage || tc.values["secret"] != "" {
			checkNoSecret(t, name, rec, tc.values["value"])
		} else if contains(rec, typeNewValueAgainHint) {
			t.Errorf("%s: it says to type the value again, which the form has", name)
		}
		for i, x := range vars {
			if *x != before[i] {
				t.Errorf("%s: %s changed", name, x.name)
			}
		}
	}

	// A post that the API limits answers the form, with the API's
	// Retry-After.
	limited := newBrowser(t, Config{}, limiting(api, http.MethodPatch, secretCall, 42), nil)
	limited.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = limited.post(secretPage, map[string]string{"description": "", "value": labDBPassword})
	checkPage(t, "POST a variable, too often", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.", typeNewValueAgainHint)
	checkHTML(t, "POST a variable, too often", rec, `<title>DB_PASSWORD · Lab · mylab</title>`, emptyValueArea, themeBackTo(secretPage))
	checkNoSecret(t, "POST a variable, too often", rec, labDBPassword)
	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Errorf("POST a variable, too often: Retry-After %q, want 42", got)
	}

	// Changing a variable requires variables.update, which a reader, a
	// creator, and the fake's maintainer and viewer lack. A variable that
	// doesn't exist, or that's gone by the time of the post, is the 404
	// page, and a permission that the user lost the 403 page.
	patches := len(callsOf(api, http.MethodPatch, call))
	for _, email := range []string{variableReaderEmail, variableCreatorEmail, memberEmail, viewerEmail} {
		checkPage(t, "POST a variable, as "+email, signedInAs(t, api, email).post(page, map[string]string{"description": "", "value": ""}),
			http.StatusForbidden, "Not allowed", updateVariableNotAllowed)
	}
	if n := len(callsOf(api, http.MethodPatch, call)) - patches; n != 0 {
		t.Errorf("POST a variable, as those who may not change it: %d calls to change it, want none", n)
	}
	checkPage(t, "POST a variable that doesn't exist", admin.post(variablesURL(lab)+"/DB_NAME", map[string]string{"description": "", "value": ""}),
		http.StatusNotFound, "Page not found", "The variable doesn't exist.")
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"that's gone", refusing(api, http.MethodPatch, call, http.StatusNotFound, "variable_not_found", "the variable doesn't exist"),
			http.StatusNotFound, []string{"Page not found", "The variable doesn't exist."}},
		{"whose user lost variables.update", refusing(api, http.MethodPatch, call, http.StatusForbidden, "permission_denied",
			"the operation requires the permission variables.update"), http.StatusForbidden,
			[]string{"Not allowed", "The operation requires the permission variables.update."}},
	} {
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		checkPage(t, "POST a variable "+tc.name, b.post(page, map[string]string{"description": "", "value": ""}), tc.status, tc.texts...)
	}
}

func TestDeleteVariable(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	api.addVariable(lab, "DB_PASSWORD", labDBPassword, true)
	api.addVariable(lab, "DB_HOST", "db.lab.test", false)
	admin := signedInAs(t, api, adminEmail)
	page := variableURL(lab, "DB_PASSWORD")
	target := page + "/delete"
	call := apiVariableCall(lab, "DB_PASSWORD")
	formStart := `<form method="post" action="` + target + `" class="panel space-y-8 p-4">`

	// The form names the variable, and says what it is, without asking for
	// its value.
	gets := len(callsOf(api, http.MethodGet, call))
	rec := admin.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK, deleteVariableWarning)
	checkHTML(t, "GET delete", rec,
		`<title>Delete variable · Lab · mylab</title>`,
		`<h1 class="text-heading-04">Delete variable</h1>`,
		formStart,
		`<dt class="label">Variable</dt><dd class="text-body-compact-01 wrap-anywhere">DB_PASSWORD</dd><dd class="helper">Secret value, version 1</dd>`,
		`<a href="`+page+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost">Delete variable</button>`,
		themeBackTo(target),
		variablesNavCurrent(lab))
	checkNoSecret(t, "GET delete", rec, labDBPassword)
	if got := valuesAsked(t, api, call, gets); !slices.Equal(got, []bool{false}) {
		t.Errorf("GET delete: the calls of the variable asked for its value %v, want [false]", got)
	}
	checkHTML(t, "GET delete of a plain variable", admin.get(variableURL(lab, "DB_HOST")+"/delete"),
		`<dd class="text-body-compact-01 wrap-anywhere">DB_HOST</dd><dd class="helper">Plain value, version 1</dd>`)

	// Deleting a variable requires variables.delete, which a reader, a
	// writer and a creator lack.
	for _, email := range []string{variableReaderEmail, variableWriterEmail, variableCreatorEmail} {
		u := signedInAs(t, api, email)
		for name, rec := range map[string]*httptest.ResponseRecorder{"GET": u.get(target), "POST": u.post(target, nil)} {
			checkPage(t, name+" delete, as "+email, rec, http.StatusForbidden, "Not allowed", deleteVariableNotAllowed)
		}
	}

	// A failure gets its notice, on the form; a permission that the user
	// lost is the 403 page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, call), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(target, nil)
	checkPage(t, "POST delete when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST delete when the API fails", rec, `<title>Delete variable · Lab · mylab</title>`, errorNotice, formStart, themeBackTo(target))
	lost := newBrowser(t, Config{}, refusing(api, http.MethodDelete, call, http.StatusForbidden, "permission_denied",
		"the operation requires the permission variables.delete"), nil)
	lost.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST delete when the user lost variables.delete", lost.post(target, nil), http.StatusForbidden,
		"Not allowed", "The operation requires the permission variables.delete.")
	if n := len(callsOf(api, http.MethodDelete, call)); n != 0 || len(lab.variables) != 2 {
		t.Errorf("the posts that failed: %d calls to delete the variable, and %d variables; want none, and 2", n, len(lab.variables))
	}

	// Once deleted, the variable is gone from the list, which says so, and
	// its page is the 404 page.
	checkRedirect(t, "POST delete", admin.post(target, nil), variablesURL(lab))
	if n := len(callsOf(api, http.MethodDelete, call)); n != 1 || len(lab.variables) != 1 || lab.variables[0].name != "DB_HOST" {
		t.Errorf("POST delete: %d calls to delete it, and %d variables left; want 1, and DB_HOST", n, len(lab.variables))
	}
	rec = admin.get(variablesURL(lab))
	checkPage(t, "GET the variables after it", rec, http.StatusOK, "Variable deleted.")
	if rows := tableRows(rec); len(rows) != 1 || !strings.Contains(rows[0], ">DB_HOST</a>") {
		t.Errorf("GET the variables after it: %d rows, want DB_HOST's alone", len(rows))
	}
	checkPage(t, "GET the variable's page after it", admin.get(page), http.StatusNotFound, "Page not found", "The variable doesn't exist.")
	checkPage(t, "POST delete it again", admin.post(target, nil), http.StatusNotFound, "Page not found")
}

// TestVariableLifecycle is the issue's acceptance, against the fake: create
// a plain variable and a secret one, edit both, and delete them, posting
// what the pages' forms post. The secret's values, the first and the one
// that replaces it, appear in no page, whoever views it, nor in a form
// that answers a post that failed.
func TestVariableLifecycle(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	b := signedInAs(t, api, adminEmail)
	list := variablesURL(lab)
	plain, secret := variableURL(lab, "DB_HOST"), variableURL(lab, "DB_PASSWORD")
	pages := map[string]*httptest.ResponseRecorder{}

	checkRedirect(t, "POST Create variable, plain", b.post(list, map[string]string{"name": "DB_HOST", "description": "", "value": "db.lab.test"}), plain)
	pages["the plain variable"] = b.get(plain)
	checkPage(t, "GET the plain variable", pages["the plain variable"], http.StatusOK, "Variable created.")
	checkRedirect(t, "POST Create variable, secret",
		b.post(list, map[string]string{"name": "DB_PASSWORD", "description": "", "value": labDBPassword, "secret": "true"}), secret)
	pages["the secret variable"] = b.get(secret)
	checkPage(t, "GET the secret variable", pages["the secret variable"], http.StatusOK, "Variable created.")
	pages["Create variable, with a name that's taken"] = b.post(list,
		map[string]string{"name": "DB_PASSWORD", "description": "", "value": labDBPassword, "secret": "true"})
	checkPage(t, "POST Create variable with a name that's taken", pages["Create variable, with a name that's taken"],
		http.StatusConflict, "Name is taken.", typeValueAgainHint)
	pages["the variables"] = b.get(list)
	rows := tableRows(pages["the variables"])
	if len(rows) != 2 || !strings.Contains(rows[0], ">db.lab.test</span>") || !strings.Contains(rows[1], `<span class="tag">Secret</span>`) {
		t.Errorf("GET the variables: %d rows, want DB_HOST's value, then DB_PASSWORD's Secret", len(rows))
	}

	checkRedirect(t, "POST the plain variable", b.post(plain, map[string]string{"description": "The database's host.", "value": "db-2.lab.test"}), plain)
	pages["the plain variable, edited"] = b.get(plain)
	checkHTML(t, "GET the plain variable after it", pages["the plain variable, edited"], valueArea(`aria-describedby="value-hint">`, "db-2.lab.test"))
	pages["the secret variable, with a value too short"] = b.post(secret, map[string]string{"description": "", "value": shortSecret})
	checkPage(t, "POST the secret variable with a value too short", pages["the secret variable, with a value too short"],
		http.StatusUnprocessableEntity, secretTooShortError+" "+typeNewValueAgainHint)
	checkRedirect(t, "POST the secret variable", b.post(secret, map[string]string{"description": "Rotated monthly.", "value": rotatedDBPassword}), secret)
	pages["the secret variable, edited"] = b.get(secret)
	checkPage(t, "GET the secret variable after it", pages["the secret variable, edited"], http.StatusOK, "Variable saved.", "Rotated monthly.")
	pages["delete the secret variable"] = b.get(secret + "/delete")
	for _, email := range []string{variableReaderEmail, variableWriterEmail, variableCreatorEmail} {
		u := signedInAs(t, api, email)
		pages["the variables, as "+email] = u.get(list)
		pages["the secret variable, as "+email] = u.get(secret)
	}
	if x := lab.variables; len(x) != 2 || x[0].value != "db-2.lab.test" || x[0].version != 2 ||
		!x[1].secret || x[1].value != rotatedDBPassword || x[1].version != 2 {
		t.Errorf("the variables after the edits: %d, want DB_HOST at db-2.lab.test, and DB_PASSWORD with the new value, both at version 2", len(x))
	}
	for name, rec := range pages {
		for _, value := range []string{labDBPassword, rotatedDBPassword, shortSecret} {
			checkNoSecret(t, name, rec, value)
		}
	}

	checkRedirect(t, "POST delete the plain variable", b.post(plain+"/delete", nil), list)
	checkRedirect(t, "POST delete the secret variable", b.post(secret+"/delete", nil), list)
	checkPage(t, "GET the variables after it", b.get(list), http.StatusOK, "Variable deleted.", "The project has no variables yet.")
	if len(lab.variables) != 0 {
		t.Errorf("POST delete: %d variables, want none", len(lab.variables))
	}
}
