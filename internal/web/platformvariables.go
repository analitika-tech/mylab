package web

import (
	"cmp"
	"net/http"
	"net/url"
)

// The notes about platform variables, in the words of the API's descriptions
// (DESIGN §10): what a change does to the projects, and whose value wins. The
// pages show them as text, wherever the platform's variables are listed,
// created, changed or deleted, and the second one where a project's own is
// created.
const (
	platformChangeNote = "Changing or deleting a platform variable affects every project that uses it. Running services " +
		"keep the old value until each stack is redeployed, and after a deletion, runs and deploys that need the " +
		"variable are refused."
	overrideNote = "If a project has its own variable with the same name, the project's value wins."
	// scopeNote is the API's ScopeNote (RES-10).
	scopeNote = "A variable whose scope is platform_playbooks reaches only the platform playbooks that name it in " +
		"their platform_only_variables, and only in their runs, where no project's variable replaces it: no project's " +
		"own playbook, stack, Kubernetes resource or server command can resolve it, and no project lists it."
)

// The scopes of platform variables (RES-10).
const (
	scopeEveryProject      = "every_project"
	scopePlatformPlaybooks = "platform_playbooks"
)

// variableScopeLabel returns what a platform variable's scope is called, and
// variableScopeHint what it means.
func variableScopeLabel(scope string) string {
	if scope == scopePlatformPlaybooks {
		return "Platform playbooks only"
	}
	return "Every project"
}

func variableScopeHint(scope string) string {
	if scope == scopePlatformPlaybooks {
		return "Only the runs of the platform playbooks that name it in their platform-only variables can use it, " +
			"always with this value. No project can read it, list it, or replace it with its own."
	}
	return "Every project's stacks, playbooks, resources and server commands can use it, unless the project has its " +
		"own of the same name, which wins."
}

// newScopeField returns the radio group of a platform variable's scope, with
// value checked, or every project for "". hint is the group's.
func newScopeField(value, hint string) *radioField {
	return &radioField{
		id: "scope", name: "scope", label: "Scope", value: cmp.Or(value, scopeEveryProject), hint: hint,
		choices: []radioChoice{
			{value: scopeEveryProject, label: variableScopeLabel(scopeEveryProject), hint: variableScopeHint(scopeEveryProject)},
			{value: scopePlatformPlaybooks, label: variableScopeLabel(scopePlatformPlaybooks), hint: variableScopeHint(scopePlatformPlaybooks)},
		},
	}
}

// scopeChangeHint is the hint of the scope on a platform variable's page.
const scopeChangeHint = "Every project can read the value from the moment it's every project's. Platform playbooks " +
	"only doesn't take back what projects read before: give it a new value too."

// managePlatformVariablesNotAllowed is the message of the 403 page of the
// pages below adminVariablesPath, which says what they take.
const managePlatformVariablesNotAllowed = "Managing the platform's variables requires the permission " +
	"platform_variables.manage, which only the admin role holds."

// platformSecretReaders says who can read a secret platform variable's value,
// in the hint of the box that makes one secret, and on a secret one's page,
// unless its scope is the platform playbooks', whose readers
// platformPlaybooksReaders says.
const (
	platformSecretReaders    = "Anyone who can deploy or run playbooks in any project can read the value."
	platformPlaybooksReaders = "Only the platform playbooks that name it can use the value: no project can."
	scopedSecretReaders      = "Anyone who can deploy or run playbooks in any project can read the value, unless its " +
		"scope is platform playbooks only."
)

// platformVariableLimitMessage is the message of the notice of a platform
// variable that the API didn't create: there are as many as there can be.
const platformVariableLimitMessage = "The platform has 1,000 variables, the most that it can have: " +
	"delete one that no project needs first."

// deletePlatformVariableWarning says what deleting a platform variable does,
// on its page and on the form that deletes it, besides platformChangeNote.
const deletePlatformVariableWarning = "The master forgets the variable and its value. It can't be undone."

// adminVariablesPath is the path of the platform's variables, under
// Administration, below which are their pages, and to which the form at
// newAdminVariablePath posts. No variable is named new: names are upper-case.
const (
	adminVariablesPath   = "/admin/variables"
	newAdminVariablePath = adminVariablesPath + "/new"
)

// adminVariablePath returns the path of the page of the platform variable
// named name, under Administration.
func adminVariablePath(name string) string { return adminVariablesPath + "/" + url.PathEscape(name) }

// apiProjectPlatformVariable is a platform variable, as the API returns it in
// a project.
type apiProjectPlatformVariable struct {
	apiVariable
	// Overridden is whether the project has its own variable with the name.
	Overridden bool `json:"overridden"`
}

// platformVariablesAPIPath is the path, in the API, of the platform's
// variables, and platformVariableAPIPath returns that of the one named name.
const platformVariablesAPIPath = "/platform-variables"

func platformVariableAPIPath(name string) string {
	return platformVariablesAPIPath + "/" + url.PathEscape(name)
}

// projectPlatformVariablesAPIPath returns the path, in the API, of the
// platform's variables as the project with projectID sees them.
func projectPlatformVariablesAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + platformVariablesAPIPath
}

// platformVariables returns the platform's variables, in the order of their
// names, with the values of those that aren't secret.
func (c *apiClient) platformVariables() ([]apiVariable, error) {
	return listAll[apiVariable](c, withValues(platformVariablesAPIPath, true))
}

// projectPlatformVariables returns the platform's variables as the project
// with projectID sees them, in the order of their names, with the values of
// those that aren't secret if values, which needs variables.read_values.
func (c *apiClient) projectPlatformVariables(projectID string, values bool) ([]apiProjectPlatformVariable, error) {
	return listAll[apiProjectPlatformVariable](c, withValues(projectPlatformVariablesAPIPath(projectID), values))
}

// platformVariable returns the platform variable named name, with its value
// unless it's secret. One that doesn't exist is a 404 variable_not_found.
func (c *apiClient) platformVariable(name string) (apiVariable, error) {
	var x apiVariable
	err := c.call(http.MethodGet, withValues(platformVariableAPIPath(name), true), nil, &x)
	return x, err
}

// createPlatformVariable creates a platform variable.
func (c *apiClient) createPlatformVariable(in createVariableRequest) (apiVariable, error) {
	var x apiVariable
	err := c.call(http.MethodPost, platformVariablesAPIPath, in, &x)
	return x, err
}

// updatePlatformVariable changes the platform variable named name.
func (c *apiClient) updatePlatformVariable(name string, in updateVariableRequest) error {
	return c.call(http.MethodPatch, platformVariableAPIPath(name), in, nil)
}

// deletePlatformVariable deletes the platform variable named name.
func (c *apiClient) deletePlatformVariable(name string) error {
	return c.call(http.MethodDelete, platformVariableAPIPath(name), nil, nil)
}

// newPlatformVariableForm returns the form that creates a platform variable,
// as newVariableForm does a project's, with the hints of a platform one.
func newPlatformVariableForm(name, description, value string, secret bool) variableForm {
	f := newVariableForm(adminVariablesPath, name, description, value, secret)
	f.limit = platformVariableLimitMessage
	f.name.hint = "1 to 128 upper-case letters, digits and underscores, not starting with a digit, such as SMTP_HOST, " +
		"unique on the platform. It never changes."
	f.secret.hint = scopedSecretReaders + " No page shows a secret value, and the output of every project's runs and " +
		"deploys masks it. It must be at least 8 characters, without the white space around it. " +
		"A secret variable stays secret."
	f.scope = newScopeField("", "")
	return f
}

// readNewPlatformVariable reads form, the post of the form that creates a
// platform variable, as readNewVariable does, with its scope.
func readNewPlatformVariable(form url.Values) (variableForm, createVariableRequest) {
	f, in := readNewVariable(form, newPlatformVariableForm)
	in.Scope = form.Get("scope")
	f.scope.value = cmp.Or(in.Scope, scopeEveryProject)
	return f, in
}

// platformVariableView is a platform variable's page, with its form.
type platformVariableView struct {
	variable apiVariable
	form     variableForm
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// newPlatformVariableView returns the page of x, with its form, filled with x
// as it is.
func newPlatformVariableView(x apiVariable) platformVariableView {
	f := newVariableEditForm(adminVariablePath(x.Name), x)
	if f.secret != nil {
		f.secret.hint = scopedSecretReaders + " No page shows the value again, and the output of every project's runs " +
			"and deploys that start from then on masks it: earlier output keeps it. It must be at least 8 characters, " +
			"without the white space around it. A secret variable stays secret."
	}
	f.scope = newScopeField(x.Scope, scopeChangeHint)
	return platformVariableView{variable: x, form: f}
}

// intro says what the variable is, under its name on its page.
func (v platformVariableView) intro() string {
	intro := "Every project's stacks and playbooks can reference the variable by its name, which never changes."
	readers := platformSecretReaders
	if v.variable.Scope == scopePlatformPlaybooks {
		intro = "Only the platform playbooks that name it in their platform-only variables can reference the variable, " +
			"by its name, which never changes. No project can read it, list it, or replace it with its own."
		readers = platformPlaybooksReaders
	}
	if v.variable.Secret {
		intro += " Its value is secret: no page shows it, and the output of every project's runs and deploys masks it. " +
			readers
	}
	return intro
}

// deletePlatformVariableView is the form that deletes a platform variable,
// and what its post failed with.
type deletePlatformVariableView struct {
	variable apiVariable
	failed   *alert
}

// managesVariables returns h, the handler of a page under adminVariablesPath,
// for the holders of platform_variables.manage. The others get the 403 page,
// without a call to the API.
func (s *server) managesVariables(h viewerHandler) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !v.perms.can("platform_variables.manage") {
			s.notAllowed(w, r, v, managePlatformVariablesNotAllowed)
			return
		}
		h(w, r, v)
	})
}

// platformVariableList serves GET /admin/variables: the platform's variables,
// with the values of those that aren't secret, and Create variable.
func (s *server) platformVariableList(w http.ResponseWriter, r *http.Request, v *viewer) {
	list, err := v.api.platformVariables()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, platformVariableListPage(s.newPage(r, v, "Variables"), list))
}

// renderNewPlatformVariable renders f, the form that creates a platform
// variable, with status. A post renders it too, at the path of the list: the
// theme switch sends the browser to the form instead, empty.
func (s *server) renderNewPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer, status int, f variableForm) {
	p := s.newPage(r, v, "Create variable")
	p.path = newAdminVariablePath
	s.render(w, r, status, newPlatformVariablePage(p, f))
}

// renderPlatformVariable renders pv, a platform variable's page, with status.
func (s *server) renderPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer, status int, pv platformVariableView) {
	pv.notes = notesAbout(v, noteScope{}, "platform_variable", pv.variable.ID, "this variable", pv.variable.Notes)
	p := s.newPage(r, v, pv.variable.Name)
	p.path = adminVariablePath(pv.variable.Name)
	s.render(w, r, status, platformVariablePage(p, pv))
}

// newPlatformVariable serves GET /admin/variables/new: the form that creates
// a platform variable.
func (s *server) newPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.renderNewPlatformVariable(w, r, v, http.StatusOK, newPlatformVariableForm("", "", "", false))
}

// createPlatformVariable serves POST /admin/variables: it creates the
// variable, and sends the browser to its page. Should the post fail, the form
// that answers has the value again, unless it's secret.
func (s *server) createPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f, in := readNewPlatformVariable(form)
	x, err := v.api.createPlatformVariable(in)
	switch {
	case err == nil:
		created := "Every project can use it now."
		if x.Scope == scopePlatformPlaybooks {
			created = "The platform playbooks that name it in their platform-only variables can use it now."
		}
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable created.", message: created})
		http.Redirect(w, r, adminVariablePath(x.Name), http.StatusSeeOther) //nolint:gosec // G710: adminVariablePath escapes the name, so the path stays below /admin/variables/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.failed, status = s.variableFailed(w, r, err, "Variable not created.", &f)
	if in.Secret {
		f.typeAgain(in.Value)
	}
	s.renderNewPlatformVariable(w, r, v, status, f)
}

// loadPlatformVariable returns the platform variable whose name the path has,
// with its value unless it's secret. Should the API fail, as for one that
// doesn't exist, it answers with failPage, and ok is false.
func (s *server) loadPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) (x apiVariable, ok bool) {
	x, err := v.api.platformVariable(r.PathValue("name"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiVariable{}, false
	}
	return x, true
}

// showPlatformVariable serves GET /admin/variables/{name}: what the platform
// variable is, its form, and the way to delete it.
func (s *server) showPlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) {
	if x, ok := s.loadPlatformVariable(w, r, v); ok {
		s.renderPlatformVariable(w, r, v, http.StatusOK, newPlatformVariableView(x))
	}
}

// updatePlatformVariable serves POST /admin/variables/{name}: it changes the
// variable, as readEdit reads the post, and sends the browser back to its
// page. Should the post fail, the form that answers has the posted value
// again only if it isn't secret, nor about to be.
func (s *server) updatePlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	x, ok := s.loadPlatformVariable(w, r, v)
	if !ok {
		return
	}
	pv := newPlatformVariableView(x)
	in, unshown := pv.form.readEdit(form, x)
	if scope := form.Get("scope"); scope != "" && scope != x.Scope {
		in.Scope = &scope
		pv.form.scope.value = scope
	}
	err := v.api.updatePlatformVariable(x.Name, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable saved."})
		http.Redirect(w, r, adminVariablePath(x.Name), http.StatusSeeOther) //nolint:gosec // G710: adminVariablePath escapes the name, so the path stays below /admin/variables/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	pv.form.failed, status = s.variableFailed(w, r, err, "Variable not saved.", &pv.form)
	pv.form.typeAgain(unshown)
	s.renderPlatformVariable(w, r, v, status, pv)
}

// deletePlatformVariableForm serves GET /admin/variables/{name}/delete: the
// form that deletes the platform variable.
func (s *server) deletePlatformVariableForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	if x, ok := s.loadPlatformVariable(w, r, v); ok {
		s.render(w, r, http.StatusOK, deletePlatformVariablePage(s.newPage(r, v, "Delete variable"), deletePlatformVariableView{variable: x}))
	}
}

// deletePlatformVariable serves POST /admin/variables/{name}/delete: it
// deletes the platform variable, and sends the browser to the list.
func (s *server) deletePlatformVariable(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	x, ok := s.loadPlatformVariable(w, r, v)
	if !ok {
		return
	}
	err := v.api.deletePlatformVariable(x.Name)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable deleted."})
		http.Redirect(w, r, adminVariablesPath, http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deletePlatformVariableView{variable: x}
	var status int
	dv.failed, status = s.formFailed(w, r, err, "Variable not deleted.")
	s.render(w, r, status, deletePlatformVariablePage(s.newPage(r, v, "Delete variable"), dv))
}

// platformVariablesView is the platform's variables on a project's Variables
// page, read-only: each with whether the project overrides it, and the way to
// its own, or to create it for those who may, and to the variable's page in
// Administration, for those who manage them.
type platformVariablesView struct {
	project              apiProject
	variables            []apiProjectPlatformVariable
	canCreate, canManage bool
	// failed is why the list isn't there, or nil.
	failed *alert
}

// empty is what the list says when the platform has no variables.
func (v platformVariablesView) empty() string {
	if v.canManage {
		return "The platform has no variables yet. Create one under Administration, on the platform's Variables page."
	}
	return "The platform has no variables yet. Its admins create them."
}

// platformVariablesIn returns the platform's variables in proj, for v, with
// the values of those that aren't secret if values. Should the API fail, the
// view has a notice in their place.
func (s *server) platformVariablesIn(r *http.Request, v *viewer, proj apiProject, values bool) platformVariablesView {
	pv := platformVariablesView{
		project: proj, canCreate: v.perms.canInProject("variables.create"), canManage: v.perms.can("platform_variables.manage"),
	}
	var err error
	if pv.variables, err = v.api.projectPlatformVariables(proj.ID, values); err != nil {
		a, _ := s.failure(r, err)
		a.title = "The platform's variables can't be shown."
		pv.failed = &a
	}
	return pv
}
