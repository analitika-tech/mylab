package web

import (
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A platform variable's scope (RES-10): Create variable's form has it, every
// project by default, and posts it; the list tags a variable for platform
// playbooks only, and its page says what it is, and changes it; a project's
// Variables page doesn't list it.
func TestPlatformVariableScope(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withVariablesLab(api)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(newAdminVariablePath)
	checkHTML(t, "Create variable", rec, `<legend class="label mb-0">Scope</legend>`,
		`id="scope-every_project" name="scope" value="every_project" type="radio" class="peer radio" checked`,
		`id="scope-platform_playbooks" name="scope" value="platform_playbooks" type="radio" class="peer radio"`)
	checkRedirect(t, "POST Create variable", admin.post(adminVariablesPath, map[string]string{
		"name": "PP_TOKEN", "value": "the platform playbooks' token", "secret": "true", "scope": "platform_playbooks",
	}), adminVariablePath("PP_TOKEN"))
	if got := lastBodyOf(t, api, http.MethodPost, platformVariablesAPIPath); got["scope"] != `"platform_playbooks"` {
		t.Errorf("POST Create variable: the API got %v", got)
	}
	checkPage(t, "its page", admin.get(adminVariablePath("PP_TOKEN")), http.StatusOK, "Variable created.",
		"The platform playbooks that name it in their platform-only variables can use it now.",
		"Only the platform playbooks that name it in their platform-only variables can reference the variable",
		"Platform playbooks only", platformPlaybooksReaders)
	checkHTML(t, "the list", admin.get(adminVariablesPath), `>PP_TOKEN</a> <span class="tag">Platform playbooks only</span>`)
	if strings.Contains(admin.get(variablesURL(lab)).Body.String(), "PP_TOKEN") {
		t.Error("a project's Variables page lists the platform playbooks' variable")
	}

	// Its page changes the scope, and sends it only when it changes.
	checkRedirect(t, "POST the same scope", admin.post(adminVariablePath("PP_TOKEN"), map[string]string{"scope": "platform_playbooks"}),
		adminVariablePath("PP_TOKEN"))
	if got := lastBodyOf(t, api, http.MethodPatch, platformVariableAPIPath("PP_TOKEN")); got["scope"] != "" {
		t.Errorf("POST the same scope: the API got %v", got)
	}
	checkRedirect(t, "POST every project", admin.post(adminVariablePath("PP_TOKEN"), map[string]string{"scope": "every_project"}),
		adminVariablePath("PP_TOKEN"))
	if got := lastBodyOf(t, api, http.MethodPatch, platformVariableAPIPath("PP_TOKEN")); got["scope"] != `"every_project"` {
		t.Errorf("POST every project: the API got %v", got)
	}
	if !strings.Contains(admin.get(variablesURL(lab)).Body.String(), "PP_TOKEN") {
		t.Error("a project's Variables page doesn't list the variable that every project may use now")
	}
}

// A platform playbook's platform-only variables (RES-10): its form has them,
// and posts them; its page shows them; while git manages it, a form of their
// own changes them alone; a project's page marks them Platform only, without
// a link to create one; and a run of it takes its extra vars as they are.
func TestPlatformOnlyVariablesPages(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	admin := signedInAs(t, api, adminEmail)
	checkHTML(t, "Create playbook", admin.get(newAdminPlaybookPath), `id="platform_only_variables" name="platform_only_variables"`)
	rec := admin.post(newAdminPlaybookPath, map[string]string{"name": "Create a VM", "content": masterPlaybook,
		"platform_only_variables": "TOKEN, OTHER\nTHIRD"})
	if len(api.platform.playbooks) != 1 {
		t.Fatalf("POST Create playbook: %d playbooks; the page: %s", len(api.platform.playbooks), rec.Body)
	}
	pb := api.platform.playbooks[0]
	if got := lastBodyOf(t, api, http.MethodPost, platformPlaybooksAPIPath); got["platform_only_variables"] != `["TOKEN","OTHER","THIRD"]` {
		t.Errorf("POST Create playbook: the API got %v", got)
	}
	page := adminPlaybookPath(pb.id)
	checkHTML(t, "its page", admin.get(page), `value="OTHER, THIRD, TOKEN"`)
	rec = admin.post(page, map[string]string{"name": "Create a VM", "content": masterPlaybook, "platform_only_variables": "lower"})
	checkPage(t, "a bad name", rec, http.StatusUnprocessableEntity, "Playbook not saved.", "Fix the error below",
		"Platform-only variables must be variables' names")
	checkRedirect(t, "clearing them", admin.post(page, map[string]string{"name": "Create a VM", "content": masterPlaybook}), page)
	if got := lastBodyOf(t, api, http.MethodPatch, platformPlaybookAPIPath(pb.id)); got["platform_only_variables"] != `[]` {
		t.Errorf("clearing them: the API got %v", got)
	}

	// While git manages it, they change alone.
	pb.managed = true
	rec = admin.get(page)
	checkHTML(t, "its page while git manages it", rec, `<input type="hidden" name="only" value="platform_only_variables">`)
	checkRedirect(t, "saving them", admin.post(page, map[string]string{"only": "platform_only_variables", "platform_only_variables": "TOKEN"}), page)
	if got := lastBodyOf(t, api, http.MethodPatch, platformPlaybookAPIPath(pb.id)); !maps.Equal(got, map[string]string{"platform_only_variables": `["TOKEN"]`}) {
		t.Errorf("saving them while git manages it: the API got %v", got)
	}
	checkPage(t, "after it", admin.get(page), http.StatusOK, "Platform-only variables saved.")
	pb.managed = false

	// In a project, TOKEN is the platform's alone, and so is GREETING,
	// which the playbook takes from the platform too: missing, without a
	// link to create the project's own, which wouldn't apply.
	withRunsLab(api)
	empty := api.addProject("Empty", map[string][]string{runStarterEmail: {runStarter}, runReaderEmail: {runReader}})
	starter := signedInAs(t, api, runStarterEmail)
	rec = starter.get(platformURL(empty, pb.id))
	checkHTML(t, "in a project", rec, `<span class="tag font-mono wrap-anywhere">TOKEN</span> <span class="tag">Platform only</span> </li>`)
	if strings.Contains(rec.Body.String(), "name=TOKEN") || strings.Contains(rec.Body.String(), "name=GREETING") {
		t.Error("in a project: a link to create TOKEN or GREETING, which the playbook takes from the platform alone")
	}

	// A run takes its extra vars as they are, and needs the platform's
	// GREETING, whatever the project has.
	api.addVariable(empty, "GREETING", "Hello", false)
	api.addPlatformVariable("GREETING", "Hello from the platform", false)
	api.addPlatformPlaybooksVariable("TOKEN", "the platform's t0ken", true)
	form := platformURL(empty, pb.id) + "/run"
	checkPage(t, "the run's form", starter.get(form), http.StatusOK, "Its values are plain text, never templates")
	rec = starter.postValues(form, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"run"},
		"extra_vars": {`{"size": "{{ mylab_vars.TOKEN }}"}`}})
	checkPage(t, "a templated extra var", rec, http.StatusUnprocessableEntity, "Run not started.",
		"Extra vars: size holds {{, {% or {#, or starts with #jinja2:.")
	rec = starter.postValues(form, url.Values{"idempotency_key": {newIdempotencyKey()}, "mode": {"run"}, "extra_vars": {`{"size": 2}`}})
	if len(empty.runs) != 1 {
		t.Fatalf("POST the run: %d runs; the page: %s", len(empty.runs), rec.Body)
	}
}
