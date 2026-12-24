package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// managePlatformPlaybooksNotAllowed is the message of the 403 page of the
// pages below adminPlaybooksPath, which says what they take.
const managePlatformPlaybooksNotAllowed = "Managing the platform's playbooks requires the permission " +
	"platform_playbooks.manage, which only the admin role holds."

// platformPlaybookNote says who uses a platform playbook, and who reads it,
// above its form.
const platformPlaybookNote = "Every project can run the playbook, with its own servers and variables, and every signed-in " +
	"user can read it. It isn't encrypted: secrets, such as a provider's API token, belong in the projects' variables, " +
	"or in the platform's, which it references as mylab_vars.NAME. A platform variable for platform playbooks only " +
	"reaches it when it names the variable in its platform-only variables."

// platformOnlyHint is the hint of a platform playbook's platform-only
// variables (RES-10).
const platformOnlyHint = "Optional. The names of the platform variables for platform playbooks only that the " +
	"playbook may use, separated by commas, such as HCLOUD_TOKEN: such a variable reaches only the playbooks that " +
	"name it. A playbook that names any takes all of its variables from the platform alone, never a project's, and " +
	"its runs take their extra vars as data, never as templates. Use them in plays on the master only: a task on a " +
	"project's server hands the value to whoever has that server."

// literalExtraVarsHint is the hint of the extra vars of a run of a platform
// playbook that takes variables from the platform alone (RES-10).
const literalExtraVarsHint = `Optional. A JSON object, such as {"app_version": "1.2"}, up to 256 KiB. Only its keys ` +
	"are stored. The playbook takes variables from the platform alone, so the extra vars are taken as they are: they " +
	"can't reference variables, nor hold {{, {% or {#, nor set Ansible's own variables, ansible_*."

// platformOnlyFailed sets the error of f's platform-only variables, and the
// notice above f, titled title, when err is the API's refusal of them alone,
// a 422 validation_failed at body.platform_only_variables or one of its
// items, and returns the status to answer with, and true; otherwise it
// changes nothing, and returns false.
func platformOnlyFailed(err error, title string, f *playbookForm) (int, bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" || len(e.fields) == 0 || f.platformOnly == nil {
		return 0, false
	}
	for _, field := range e.fields {
		if !strings.HasPrefix(field.Location, "body.platform_only_variables") {
			return 0, false
		}
	}
	f.platformOnly.err = "Platform-only variables must be variables' names, at most 100: upper-case letters, digits " +
		"and underscores, not starting with a digit, and not reserved."
	f.notice = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	return http.StatusUnprocessableEntity, true
}

// platformOnlyNames returns the names in s, a platform playbook's
// platform-only variables as its form has them: separated by commas, white
// space or line breaks.
func platformOnlyNames(s string) []string {
	names := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	if names == nil {
		return []string{}
	}
	return names
}

// newPlatformOnlyField returns the field of a platform playbook's
// platform-only variables, with value.
func newPlatformOnlyField(value string) *formField {
	return &formField{
		id: "platform_only_variables", name: "platform_only_variables", label: "Platform-only variables", value: value,
		autocomplete: "off", verbatim: true, hint: platformOnlyHint,
	}
}

// deletePlatformPlaybookWarning says what deleting a platform playbook does,
// on its page and on the form that deletes it.
const deletePlatformPlaybookWarning = "No project can run the playbook any more. Its past runs, in every project, keep " +
	"their own copy of it, so their history stays as it was. It can't be undone."

// adminPlaybooksPath is the path of the platform's playbooks, under
// Administration, below which are their pages, and newAdminPlaybookPath that
// of the form that creates one. IDs are UUIDs, so no playbook's is new.
const (
	adminPlaybooksPath   = "/admin/playbooks"
	newAdminPlaybookPath = adminPlaybooksPath + "/new"
)

// adminPlaybookPath returns the path of the page of the platform playbook
// with id, under Administration.
func adminPlaybookPath(id string) string { return adminPlaybooksPath + "/" + url.PathEscape(id) }

// validateQuery is the query of the posts of a platform playbook's form that
// validate it, and save nothing: they go to the form's own path.
const validateQuery = "validate"

// apiPlatformPlaybook is a platform playbook, as the API returns it alone.
type apiPlatformPlaybook struct {
	apiPlaybook
	// NeedsServers is false when every play targets localhost alone, the
	// master itself.
	NeedsServers bool `json:"needs_servers"`
	// PlatformOnlyVariables are the names of the platform variables for
	// platform playbooks only that it may use: with any, it takes all of its
	// variables from the platform alone (RES-10).
	PlatformOnlyVariables []string `json:"platform_only_variables"`
}

// platformOnly returns the playbook's platform-only variables as its form
// has them.
func (p apiPlatformPlaybook) platformOnly() string {
	return strings.Join(p.PlatformOnlyVariables, ", ")
}

// path and deletePath return the paths, under Administration, of the
// playbook's page, and of the form that deletes it.
func (p apiPlatformPlaybook) path() string       { return adminPlaybookPath(p.ID) }
func (p apiPlatformPlaybook) deletePath() string { return p.path() + "/delete" }

// versionLabel says which version the playbook is: "Version 3".
func (p apiPlatformPlaybook) versionLabel() string {
	return pagePlaybook{apiPlaybook: p.apiPlaybook}.summary()
}

// servers says which servers a run of the playbook targets.
func (p apiPlatformPlaybook) servers() string {
	if p.NeedsServers {
		return "The servers of the project that runs it, or some of them"
	}
	return "None: every play runs on the master"
}

// platformPlaybooksAPIPath is the path, in the API, of the platform's
// playbooks, and platformPlaybookAPIPath returns that of the one with id.
const platformPlaybooksAPIPath = "/platform-playbooks"

func platformPlaybookAPIPath(id string) string {
	return platformPlaybooksAPIPath + "/" + url.PathEscape(id)
}

// platformPlaybooks returns the platform's playbooks, without their content,
// in the API's order, which is that of their IDs. Every signed-in user may
// read them.
func (c *apiClient) platformPlaybooks() ([]apiPlaybookSummary, error) {
	return listAll[apiPlaybookSummary](c, platformPlaybooksAPIPath)
}

// platformPlaybook returns the platform playbook with id. One that doesn't
// exist is a 404 playbook_not_found.
func (c *apiClient) platformPlaybook(id string) (apiPlatformPlaybook, error) {
	var p apiPlatformPlaybook
	err := c.call(http.MethodGet, platformPlaybookAPIPath(id), nil, &p)
	return p, err
}

// createPlatformPlaybook creates a platform playbook.
func (c *apiClient) createPlatformPlaybook(in playbookRequest) (apiPlatformPlaybook, error) {
	var p apiPlatformPlaybook
	err := c.call(http.MethodPost, platformPlaybooksAPIPath, in, &p)
	return p, err
}

// updatePlatformPlaybook changes the platform playbook with id.
func (c *apiClient) updatePlatformPlaybook(id string, in playbookRequest) error {
	return c.call(http.MethodPatch, platformPlaybookAPIPath(id), in, nil)
}

// updatePlatformPlaybookOnly changes the platform-only variables alone of the
// platform playbook with id, which the API takes while git manages it.
func (c *apiClient) updatePlatformPlaybookOnly(id string, names []string) error {
	return c.call(http.MethodPatch, platformPlaybookAPIPath(id), map[string][]string{"platform_only_variables": names}, nil)
}

// deletePlatformPlaybook deletes the platform playbook with id.
func (c *apiClient) deletePlatformPlaybook(id string) error {
	return c.call(http.MethodDelete, platformPlaybookAPIPath(id), nil, nil)
}

// validatePlatformPlaybook validates content as a platform playbook, and
// saves nothing. No project is known, so it has no warnings.
func (c *apiClient) validatePlatformPlaybook(content string) (apiPlaybookValidation, error) {
	var v apiPlaybookValidation
	err := c.call(http.MethodPost, platformPlaybooksAPIPath+"/validate", map[string]string{"content": content}, &v)
	return v, err
}

// newPlatformPlaybookForm returns the form of a platform playbook, which
// posts to action, as its Validate does: a playbook's form, whose hints are a
// platform playbook's, with its platform-only variables.
func newPlatformPlaybookForm(action, name, description, content, platformOnly string) playbookForm {
	f := newPlaybookForm(action, name, description, content)
	f.platformOnly = newPlatformOnlyField(platformOnly)
	f.validate = action + "?" + url.Values{validateQuery: {"true"}}.Encode()
	f.name.hint = "Up to 100 characters, unique on the platform."
	f.content.hint = "An Ansible playbook: one YAML document, a list of plays, up to 1 MiB. Its plays target the servers of the " +
		"project that runs it, or localhost, the master itself, such as to call a provider's API."
	return f
}

// platformPlaybookView is a platform playbook's page under Administration,
// with its form.
type platformPlaybookView struct {
	playbook apiPlatformPlaybook
	form     playbookForm
	// git is where git keeps the playbook (GIT-02), or nil. While git
	// manages it, the page has Detach in place of its form and of Delete
	// playbook.
	git *gitSourceView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
	// platformOnly is the form of its platform-only variables alone, which
	// the page has while git manages it (RES-10): they aren't in its file.
	platformOnly playbookForm
}

// platformOnlyQuery is the field that the form of a platform playbook's
// platform-only variables alone posts, so that its post changes them alone.
const platformOnlyQuery = "only"

// newPlatformPlaybookView returns the page of p, with its form, filled with
// p as it is.
func newPlatformPlaybookView(p apiPlatformPlaybook) platformPlaybookView {
	f := newPlatformPlaybookForm(p.path(), p.Name, p.Description, p.Content, p.platformOnly())
	f.playbookID = p.ID
	return platformPlaybookView{playbook: p, form: f, git: newPlaybookGitView(p.apiPlaybook, p.path()),
		platformOnly: playbookForm{action: p.path(), platformOnly: newPlatformOnlyField(p.platformOnly())}}
}

// managed reports whether git manages the playbook, which then has no form.
func (v platformPlaybookView) managed() bool { return v.playbook.ManagedByGit }

// description returns the playbook's description, as its details show it,
// or "" when its form has it.
func (v platformPlaybookView) description() string {
	if v.managed() {
		return orDash(v.playbook.Description)
	}
	return ""
}

// deletePlatformPlaybookView is the form that deletes a platform playbook,
// and what its post failed with.
type deletePlatformPlaybookView struct {
	playbook apiPlatformPlaybook
	failed   *alert
	// jobs are the jobs, of any project, that a 409 playbook_has_jobs
	// names, with their projects' names (UI-52).
	jobs []jobLink
}

// managesPlaybooks returns h, the handler of a page under adminPlaybooksPath,
// for the holders of platform_playbooks.manage. The others get the 403 page,
// without a call to the API.
func (s *server) managesPlaybooks(h viewerHandler) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !v.perms.can("platform_playbooks.manage") {
			s.notAllowed(w, r, v, managePlatformPlaybooksNotAllowed)
			return
		}
		h(w, r, v)
	})
}

// platformPlaybookList serves GET /admin/playbooks: the platform's
// playbooks, with Create playbook.
func (s *server) platformPlaybookList(w http.ResponseWriter, r *http.Request, v *viewer) {
	list, err := v.api.platformPlaybooks()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, platformPlaybookListPage(s.newPage(r, v, "Playbooks"), list))
}

// renderNewPlatformPlaybook renders f, the form that creates a platform
// playbook, with status. The theme switch of a post that failed sends the
// browser to the form, empty.
func (s *server) renderNewPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, status int, f playbookForm) {
	p := s.newPage(r, v, "Create playbook")
	p.path = newAdminPlaybookPath
	s.render(w, r, status, newPlatformPlaybookPage(p, f))
}

// renderPlatformPlaybook renders pv, a platform playbook's page, with
// status.
func (s *server) renderPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, status int, pv platformPlaybookView) {
	if pv.git != nil {
		pv.git.forge = s.playbookForge(v, pv.git.git, bindingTarget{platform: "playbooks"})
	}
	pv.notes = notesAbout(v, noteScope{}, "platform_playbook", pv.playbook.ID, "this playbook", pv.playbook.Notes)
	p := s.newPage(r, v, pv.playbook.Name)
	p.path = pv.playbook.path()
	s.render(w, r, status, platformPlaybookPage(p, pv))
}

// newPlatformPlaybook serves GET /admin/playbooks/new: the form that creates
// a platform playbook.
func (s *server) newPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.renderNewPlatformPlaybook(w, r, v, http.StatusOK, newPlatformPlaybookForm(newAdminPlaybookPath, "", "", "", ""))
}

// postPlatformPlaybook sends f, a platform playbook's form that r posted, to
// the API: to validate its content, if r's query says so, whose findings f
// then has, or with save, whose failure f then has, titled title. It returns
// the status to answer f with. When save made the change, or the answer isn't
// f, such as for a session that ended, it has answered, and answered is true.
func (s *server) postPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, f *playbookForm, title string, save func(playbookRequest) error) (status int, answered bool) {
	validate := r.URL.Query().Has(validateQuery)
	var val apiPlaybookValidation
	var err error
	if validate {
		title = "Playbook not validated."
		val, err = v.api.validatePlatformPlaybook(f.content.value)
	} else {
		in := playbookRequest{Name: f.name.value, Description: f.description.value, Content: f.content.value}
		// A new playbook has none unless the form names some; a saved one's
		// are what the form has, none included.
		if names := platformOnlyNames(f.platformOnly.value); len(names) > 0 || f.playbookID != "" {
			in.PlatformOnlyVariables = &names
		}
		err = save(in)
	}
	switch {
	case err == nil && validate:
		notice := validationNotice(val)
		if val.Valid {
			notice.message = "It has no errors. Nothing was saved."
		}
		f.notice, f.problems = &notice, &playbookProblems{}
		for _, e := range val.Errors {
			f.problems.errors = append(f.problems.errors, playbookProblem{apiPlaybookProblem: e})
		}
		return http.StatusOK, false
	case err == nil:
		return 0, true
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return 0, true
	case refused(err):
		s.failPage(w, r, v, err)
		return 0, true
	}
	if status, ok := platformOnlyFailed(err, title, f); ok {
		return status, false
	}
	return s.playbookFailed(w, r, err, title, f), false
}

// createPlatformPlaybook serves POST /admin/playbooks/new: it creates the
// playbook, and sends the browser to its page, or validates it. Should it
// fail, the form answers again, with what the API found.
func (s *server) createPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readFormMax(w, r, maxPlaybookPostBytes)
	if !ok {
		return
	}
	f := newPlatformPlaybookForm(newAdminPlaybookPath, form.Get("name"), lineFeeds(form.Get("description")),
		lineFeeds(form.Get("content")), form.Get("platform_only_variables"))
	status, answered := s.postPlatformPlaybook(w, r, v, &f, "Playbook not created.", func(in playbookRequest) error {
		p, err := v.api.createPlatformPlaybook(in)
		if err == nil {
			s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook created.", message: "Every project can run it now."})
			http.Redirect(w, r, p.path(), http.StatusSeeOther) //nolint:gosec // G710: adminPlaybookPath escapes the ID, so the path stays below /admin/playbooks/ on this site.
		}
		return err
	})
	if !answered {
		s.renderNewPlatformPlaybook(w, r, v, status, f)
	}
}

// loadPlatformPlaybook returns the platform playbook with id. Should the API
// fail, as for one that doesn't exist, it answers with failPage, and ok is
// false.
func (s *server) loadPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, id string) (p apiPlatformPlaybook, ok bool) {
	p, err := v.api.platformPlaybook(id)
	if err != nil {
		s.failPage(w, r, v, err)
		return apiPlatformPlaybook{}, false
	}
	return p, true
}

// showPlatformPlaybook serves GET /admin/playbooks/{id}: what the platform
// playbook is, its form, and the way to delete it.
func (s *server) showPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer) {
	if p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("id")); ok {
		s.renderPlatformPlaybook(w, r, v, http.StatusOK, newPlatformPlaybookView(p))
	}
}

// updatePlatformPlaybook serves POST /admin/playbooks/{id}: it changes the
// playbook, and sends the browser back to its page, or validates it. Should
// it fail, the page answers again, with what was posted.
func (s *server) updatePlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readFormMax(w, r, maxPlaybookPostBytes)
	if !ok {
		return
	}
	p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("id"))
	if !ok {
		return
	}
	pv := newPlatformPlaybookView(p)
	if form.Get(platformOnlyQuery) == "platform_only_variables" {
		s.updatePlatformOnly(w, r, v, pv, form.Get("platform_only_variables"))
		return
	}
	f := &pv.form
	f.name.value, f.description.value, f.content.value = form.Get("name"), lineFeeds(form.Get("description")),
		lineFeeds(form.Get("content"))
	f.platformOnly.value = form.Get("platform_only_variables")
	status, answered := s.postPlatformPlaybook(w, r, v, f, "Playbook not saved.", func(in playbookRequest) error {
		err := v.api.updatePlatformPlaybook(p.ID, in)
		if err == nil {
			s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook saved."})
			http.Redirect(w, r, p.path(), http.StatusSeeOther) //nolint:gosec // G710: adminPlaybookPath escapes the ID, so the path stays below /admin/playbooks/ on this site.
		}
		return err
	})
	if !answered {
		if pv.managed() && pv.git != nil {
			// Git manages the playbook (GIT-02): the page has no form,
			// and says why the API refused the post.
			pv.git.failed = f.notice
		}
		s.renderPlatformPlaybook(w, r, v, status, pv)
	}
}

// updatePlatformOnly changes the platform-only variables alone of the
// playbook of pv to those in value, the post of their own form, which the
// page has while git manages the playbook (RES-10), and sends the browser
// back to its page. Should it fail, the page answers again, with the form's
// error.
func (s *server) updatePlatformOnly(w http.ResponseWriter, r *http.Request, v *viewer, pv platformPlaybookView, value string) {
	names := platformOnlyNames(value)
	err := v.api.updatePlatformPlaybookOnly(pv.playbook.ID, names)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Platform-only variables saved."})
		http.Redirect(w, r, pv.playbook.path(), http.StatusSeeOther) //nolint:gosec // G710: adminPlaybookPath escapes the ID, so the path stays below /admin/playbooks/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	f := &pv.platformOnly
	f.platformOnly.value = value
	status, ok := platformOnlyFailed(err, "Platform-only variables not saved.", f)
	if !ok {
		status = s.playbookFailed(w, r, err, "Platform-only variables not saved.", f)
	}
	s.renderPlatformPlaybook(w, r, v, status, pv)
}

// deletePlatformPlaybookForm serves GET /admin/playbooks/{id}/delete: the
// form that deletes the platform playbook.
func (s *server) deletePlatformPlaybookForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("id")); ok {
		s.render(w, r, http.StatusOK, deletePlatformPlaybookPage(s.newPage(r, v, "Delete playbook"), deletePlatformPlaybookView{playbook: p}))
	}
}

// deletePlatformPlaybook serves POST /admin/playbooks/{id}/delete: it deletes
// the platform playbook, and sends the browser to the list.
func (s *server) deletePlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("id"))
	if !ok {
		return
	}
	err := v.api.deletePlatformPlaybook(p.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook deleted."})
		http.Redirect(w, r, adminPlaybooksPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deletePlatformPlaybookView{playbook: p, jobs: hasJobsList(err, nil)}
	status := http.StatusConflict
	if notice, managed := managedByGit(err, "Playbook not deleted."); managed {
		dv.failed = notice
	} else if notice, ok := hasJobsNotice(err, "Playbook not deleted."); ok {
		dv.failed = notice
	} else {
		dv.failed, status = s.formFailed(w, r, err, "Playbook not deleted.")
	}
	s.render(w, r, status, deletePlatformPlaybookPage(s.newPage(r, v, "Delete playbook"), dv))
}

// platformPlaybooksPath returns the path of the platform's playbooks in the
// project, below its playbooks, platformPlaybookPath that of the page of the
// one with id, and runPlatformPlaybookPath that of the form that runs it.
func (p apiProject) platformPlaybooksPath() string { return p.playbooksPath() + "/platform" }
func (p apiProject) platformPlaybookPath(id string) string {
	return p.platformPlaybooksPath() + "/" + url.PathEscape(id)
}
func (p apiProject) runPlatformPlaybookPath(id string) string {
	return p.platformPlaybookPath(id) + "/run"
}

// runsOfPlatformPlaybook returns the path of the project's runs of the
// platform playbook with id.
func (p apiProject) runsOfPlatformPlaybook(id string) string {
	return p.runsPath() + "?" + url.Values{"platform_playbook_id": {id}}.Encode()
}

// referencedVariable is a variable that a platform playbook references, in a
// project.
type referencedVariable struct {
	name string
	// missing is whether neither the project nor the platform has it, and
	// platform whether it's the platform's, as the project has none of its
	// own with the name, as far as the viewer may know. platformOnly is
	// whether the playbook takes it from the platform alone (RES-10), which
	// no project knows of, nor replaces.
	missing, platform, platformOnly bool
	// create is the path of Create variable's form, with the name filled in,
	// for a missing variable that the viewer may create, or "".
	create string
}

// referencedVariables returns the variables named names, which a platform
// playbook references, in proj, for v: those that proj lacks are the
// platform's, or missing when the platform lacks them too, if v may read the
// variables. Those of platformOnly, the playbook's platform-only variables,
// are Platform only. A playbook that has any takes every variable from the
// platform alone (RES-10): each other one is the platform's, or missing,
// whatever proj has, without a link to create it, which wouldn't apply.
// Should the API fail, none is marked, and the page still shows: starting a
// run says what's missing.
func (s *server) referencedVariables(v *viewer, proj apiProject, names, platformOnly []string) []referencedVariable {
	refs := make([]referencedVariable, len(names))
	for i, name := range names {
		refs[i].name = name
		refs[i].platformOnly = slices.Contains(platformOnly, name)
	}
	if len(names) == 0 || !v.perms.canInProject("variables.read") {
		return refs
	}
	have, err := v.api.variables(proj.ID, false)
	if err != nil {
		s.log.Warn("can't list the variables for a platform playbook's page", "error", err.Error())
		return refs
	}
	platform, err := v.api.projectPlatformVariables(proj.ID, false)
	if err != nil {
		s.log.Warn("can't list the platform's variables for a platform playbook's page", "error", err.Error())
		return refs
	}
	alone := len(platformOnly) > 0
	for i := range refs {
		ref := &refs[i]
		if ref.platformOnly || !alone && slices.ContainsFunc(have, func(x apiVariable) bool { return x.Name == ref.name }) {
			continue
		}
		ref.platform = slices.ContainsFunc(platform, func(x apiProjectPlatformVariable) bool { return x.Name == ref.name })
		ref.missing = !ref.platform
		if ref.missing && !alone && v.perms.canInProject("variables.create") {
			ref.create = proj.newVariableNamed(ref.name)
		}
	}
	return refs
}

// platformCatalogView is the platform's playbooks, in a project.
type platformCatalogView struct {
	project   apiProject
	playbooks []apiPlaybookSummary
	canManage bool
}

// empty is what the catalog says when the platform has no playbooks.
func (v platformCatalogView) empty() string {
	if v.canManage {
		return "The platform has no playbooks yet. Create one under Administration, on the platform's Playbooks page."
	}
	return "The platform has no playbooks yet. Its admins create them."
}

// projectPlatformPlaybookView is a platform playbook's page in a project:
// what it is, the variables that it references there, and its content,
// read-only; with Run for those who may run it, its runs for those who may
// read them, and the link to its form for those who may change it.
type projectPlatformPlaybookView struct {
	project                        apiProject
	playbook                       apiPlatformPlaybook
	variables                      []referencedVariable
	canRun, canReadRuns, canManage bool
	// git is where git keeps the playbook (GIT-02), or nil: the platform's
	// admins detach it under Administration.
	git *gitSourceView
	// jobs are its jobs in the project, with Schedule… (UI-52), or nil.
	jobs *playbookJobsView
}

// contentField is the read-only field of the playbook's content, which a
// code editor shows.
func (v projectPlatformPlaybookView) contentField() formField {
	return formField{
		id: "platform-content", name: "content", label: "Content", value: v.playbook.Content, code: true, readonly: true, rows: 20,
		hint: "The playbook as the platform's admins keep it, which a run copies, as it does a project's playbook.",
	}
}

// platformCatalog serves GET /projects/{id}/playbooks/platform: the
// platform's playbooks, which every signed-in user may read.
func (s *server) platformCatalog(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	list, err := v.api.platformPlaybooks()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	cv := platformCatalogView{project: proj, playbooks: list, canManage: v.perms.can("platform_playbooks.manage")}
	s.render(w, r, http.StatusOK, platformCatalogPage(s.newPage(r, v, "Platform playbooks"), cv))
}

// showProjectPlatformPlaybook serves GET
// /projects/{id}/playbooks/platform/{platform_playbook_id}: the platform
// playbook, with its content read-only in the code editor.
func (s *server) showProjectPlatformPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("platform_playbook_id"))
	if !ok {
		return
	}
	pv := projectPlatformPlaybookView{
		project: proj, playbook: p, variables: s.referencedVariables(v, proj, p.VariablesReferenced, p.PlatformOnlyVariables),
		canRun: v.perms.canInProject("playbook_runs.execute"), canReadRuns: v.perms.canInProject("playbook_runs.read"),
		canManage: v.perms.can("platform_playbooks.manage"), git: newPlaybookGitView(p.apiPlaybook, ""),
		jobs: s.playbookJobs(v, proj, playbookRef{kind: jobKindPlatform, id: p.ID}),
	}
	if pv.git != nil && pv.canManage {
		// Only those who manage the platform's playbooks read their
		// binding, and so its repository.
		pv.git.forge = s.playbookForge(v, pv.git.git, bindingTarget{platform: "playbooks"})
	}
	s.render(w, r, http.StatusOK, projectPlatformPlaybookPage(s.newPage(r, v, p.Name), pv))
}

// loadPlatformRun returns the form that starts a run of the platform playbook
// whose ID the path has, filled with form, if posted: Run playbook's form,
// without servers for a playbook that runs on the master alone. A viewer who
// may not start runs gets the 403 page. Should the API fail, it answers with
// failPage. Either way, ok is false.
func (s *server) loadPlatformRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, form url.Values, posted bool) (startRunView, startRunRequest, bool) {
	if !v.perms.canInProject("playbook_runs.execute") {
		s.notAllowed(w, r, v, startRunNotAllowed)
		return startRunView{}, startRunRequest{}, false
	}
	p, ok := s.loadPlatformPlaybook(w, r, v, r.PathValue("platform_playbook_id"))
	if !ok {
		return startRunView{}, startRunRequest{}, false
	}
	var srvs []apiServer
	if p.NeedsServers {
		var err error
		if srvs, err = s.projectServers(v, proj); err != nil {
			s.failPage(w, r, v, err)
			return startRunView{}, startRunRequest{}, false
		}
	}
	sv := startRunView{
		project: proj, name: p.Name, back: proj.platformPlaybookPath(p.ID),
		executes:  "The run executes version " + strconv.FormatInt(p.Version, 10) + " of the platform playbook",
		variables: s.referencedVariables(v, proj, p.VariablesReferenced, p.PlatformOnlyVariables),
		form:      newStartRunForm(proj.runPlatformPlaybookPath(p.ID), srvs, nil, nil, form, posted),
	}
	sv.form.platform = true
	if len(p.PlatformOnlyVariables) > 0 && sv.form.extraVars != nil {
		sv.form.extraVars.hint = literalExtraVarsHint
	}
	if !p.NeedsServers {
		sv.form.runOnMaster()
	}
	return sv, startRunRequest{PlatformPlaybookID: p.ID}, true
}

// newPlatformRun serves GET
// /projects/{id}/playbooks/platform/{platform_playbook_id}/run: the form that
// starts a run of the platform playbook.
func (s *server) newPlatformRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if sv, _, ok := s.loadPlatformRun(w, r, v, proj, url.Values{}, false); ok {
		s.render(w, r, http.StatusOK, startRunPage(s.newPage(r, v, "Run "+sv.name), sv))
	}
}

// startPlatformRun serves POST
// /projects/{id}/playbooks/platform/{platform_playbook_id}/run: it starts the
// run, as postRun does.
func (s *server) startPlatformRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if sv, in, ok := s.loadPlatformRun(w, r, v, proj, form, true); ok {
		s.postRun(w, r, v, sv, in, form)
	}
}
