package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The messages of the 403 pages of the variables' pages, which say what
// each takes.
const (
	variablesNotAllowed      = "Seeing the project's variables requires the permission variables.read."
	createVariableNotAllowed = "Creating a variable requires the permission variables.create."
	updateVariableNotAllowed = "Changing a variable requires the permission variables.update."
	deleteVariableNotAllowed = "Deleting a variable requires the permission variables.delete."
)

// What deleting a variable does, on its page and on the form that deletes
// it: deleteVariableWarning when the platform has no variable with its name,
// deleteOverrideWarning when it has one, which the project's overrides, and
// deleteUnknownWarning when the UI couldn't find out.
const (
	deleteVariableWarning = "The master forgets the variable and its value, and the project's deploys and runs " +
		"that reference it fail before they start, unless a Compose default stands in for it. It can't be undone."
	deleteOverrideWarning = "The master forgets the project's variable and its value. The platform has a variable with " +
		"the same name, so the project gets the platform's value from its next run or deploy. It can't be undone."
	deleteUnknownWarning = "The master forgets the variable and its value. If the platform has a variable with the same " +
		"name, the project gets the platform's value from its next run or deploy. Otherwise, the project's deploys and " +
		"runs that reference the variable fail before they start, unless a Compose default stands in for it. " +
		"It can't be undone."
)

// The errors of a variable's fields that the UI words itself, rather than
// with the API's messages.
const (
	variableNameError   = "Name must be 1 to 128 upper-case letters, digits and underscores, not starting with a digit."
	reservedNameError   = "Name is reserved, as are those that start with MYLAB_ or DOCKER_, and PATH, HOME, USER and SHELL."
	secretTooShortError = "A secret value must be at least 8 characters, without the white space around it."
	storedTooShortError = "The stored value is shorter than 8 characters, without the white space around it: " +
		"give a longer one to make the variable secret."
)

// variableLimitMessage is the message of the notice of a variable that the
// API didn't create: its project has as many as it can.
const variableLimitMessage = "The project has 1,000 variables, the most that it can have: " +
	"delete one that it no longer needs first."

// maxVariableDescription is the most characters that a variable's
// description may have.
const maxVariableDescription = 10000

// apiVariable is an environment variable of a project, or of the platform,
// as the API returns it: with its value only when the UI asked for the
// values, which needs variables.read_values in a project, and never when
// it's secret. The UI leaves out who
// created and last changed it: they're user IDs, which only the holders of
// users.read can look up.
type apiVariable struct {
	// ID is what notes reference the variable by (NOTE-01).
	ID string `json:"id"`
	// Name is unique in the project, or on the platform, and never changes:
	// stacks and playbooks reference the variable by it.
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// Secret says whether the value is write-only: no page shows it, and
	// the output of the project's runs and deploys masks it. A secret
	// variable stays secret.
	Secret bool `json:"secret"`
	// Scope is a platform variable's, every_project or platform_playbooks
	// (RES-10), and "" for a project's.
	Scope string `json:"scope"`
	// Version is 1 at first, and 1 more on each change of the value.
	Version int64 `json:"version"`
	// Value is nil unless the UI asked for the values and the variable
	// isn't secret.
	Value     *string   `json:"value"`
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is when the variable last changed, its value included.
	UpdatedAt time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// createVariableRequest is the body of POST /projects/{id}/variables.
type createVariableRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Secret      bool   `json:"secret"`
	// Value is required, and may be "" for a variable that isn't secret.
	Value string `json:"value"`
	// Scope is a platform variable's, or "" for the API's default (RES-10).
	Scope string `json:"scope,omitempty"`
}

// updateVariableRequest is the body of PATCH
// /projects/{id}/variables/{name}: the fields that it holds change, and the
// others stay as they are. The UI always sends the description, which its
// form has.
type updateVariableRequest struct {
	Description string `json:"description"`
	// Secret is nil but for a post that makes the variable secret: the API
	// never turns the flag off.
	Secret *bool `json:"secret,omitempty"`
	// Value is nil for a post that keeps the stored value.
	Value *string `json:"value,omitempty"`
	// Scope is a platform variable's new scope, or nil to keep it (RES-10).
	Scope *string `json:"scope,omitempty"`
}

// variablesPath returns the path of the project's variables, below which
// are their pages, and variablePath that of the page of its variable named
// name.
func (p apiProject) variablesPath() string { return projectPath(p.ID) + "/variables" }
func (p apiProject) variablePath(name string) string {
	return p.variablesPath() + "/" + url.PathEscape(name)
}

// newVariablePath returns the path of Create variable's form, which posts
// to variablesPath. No variable is named new: names are upper-case.
func (p apiProject) newVariablePath() string { return p.variablesPath() + "/new" }

// apiVariablesPath returns the path, in the API, of the variables of the
// project with id, and apiVariablePath that of its variable named name.
func apiVariablesPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/variables"
}

func apiVariablePath(projectID, name string) string {
	return apiVariablesPath(projectID) + "/" + url.PathEscape(name)
}

// withValues returns path, in the API, asking for the values of the
// variables that aren't secret, if values: which needs
// variables.read_values too, without which the API refuses the call.
func withValues(path string, values bool) string {
	if values {
		return path + "?include_values=true"
	}
	return path
}

// variables returns the variables of the project with projectID, in the
// order of their names, with the values of those that aren't secret if
// values.
func (c *apiClient) variables(projectID string, values bool) ([]apiVariable, error) {
	return listAll[apiVariable](c, withValues(apiVariablesPath(projectID), values))
}

// variable returns the variable named name of the project with projectID,
// with its value if values and it isn't secret. A variable that doesn't
// exist is a 404 variable_not_found.
func (c *apiClient) variable(projectID, name string, values bool) (apiVariable, error) {
	var x apiVariable
	err := c.call(http.MethodGet, withValues(apiVariablePath(projectID, name), values), nil, &x)
	return x, err
}

// createVariable creates a variable in the project with projectID.
func (c *apiClient) createVariable(projectID string, in createVariableRequest) (apiVariable, error) {
	var x apiVariable
	err := c.call(http.MethodPost, apiVariablesPath(projectID), in, &x)
	return x, err
}

// updateVariable changes the variable named name of the project with
// projectID.
func (c *apiClient) updateVariable(projectID, name string, in updateVariableRequest) error {
	return c.call(http.MethodPatch, apiVariablePath(projectID, name), in, nil)
}

// deleteVariable deletes the variable named name of the project with
// projectID.
func (c *apiClient) deleteVariable(projectID, name string) error {
	return c.call(http.MethodDelete, apiVariablePath(projectID, name), nil, nil)
}

// valueHint says, under a variable's value on its page, why the page
// doesn't show it, or "" when it does.
func (x apiVariable) valueHint() string {
	switch {
	case x.Secret:
		return "The master keeps it encrypted, and no page shows it."
	case x.Value == nil:
		return "Seeing it requires the permission variables.read_values."
	}
	return ""
}

// summary says what the variable is, under its name on the form that
// deletes it: "Secret value, version 3".
func (x apiVariable) summary() string {
	kind := "Plain value"
	if x.Secret {
		kind = "Secret value"
	}
	return kind + ", version " + strconv.FormatInt(x.Version, 10)
}

// pageVariable is the variable that a variable's page, or the form that
// deletes it, is about.
type pageVariable struct {
	apiVariable
	project apiProject
	// overrides is whether the platform has a variable with its name, which
	// it overrides, or nil when the UI doesn't know.
	overrides *bool
}

// deleteWarning says what deleting the variable does.
func (x pageVariable) deleteWarning() string {
	switch {
	case x.overrides == nil:
		return deleteUnknownWarning
	case *x.overrides:
		return deleteOverrideWarning
	}
	return deleteVariableWarning
}

// path and deletePath return the paths of the variable's page, and of the
// form that deletes it.
func (x pageVariable) path() string       { return x.project.variablePath(x.Name) }
func (x pageVariable) deletePath() string { return x.path() + "/delete" }

// intro says what the variable is, under its name on its page.
func (x pageVariable) intro() string {
	intro := "The project's stacks and playbooks reference the variable by its name, which never changes."
	if x.Secret {
		intro += " Its value is secret: no page shows it, and the output of the project's runs and deploys masks it."
	}
	return intro
}

// variableListView is the list of a project's variables, with Create
// variable for those who may create one, and the platform's below.
type variableListView struct {
	project   apiProject
	variables []apiVariable
	canCreate bool
	// hasValues says whether the list has the values of the variables
	// that aren't secret, which the viewer may read.
	hasValues bool
	platform  platformVariablesView
}

// intro says what the list is, under its title.
func (v variableListView) intro() string {
	intro := "The environment variables that the project's stacks and playbooks reference by name. " +
		"The master keeps their values encrypted, and no page shows a secret one."
	if !v.hasValues {
		intro += " Seeing the others' values requires the permission variables.read_values."
	}
	return intro
}

// empty is what the list says when it has no variables.
func (v variableListView) empty() string {
	if v.canCreate {
		return "The project has no variables yet. Create one for each value that its stacks and playbooks need, such as a database's password."
	}
	return "The project has no variables yet."
}

// variableForm is the form of a variable: Create variable's, and a
// variable's page's, which changes it, for those who may. A secret value
// is never in it: should a post that has one fail, its field is empty
// again, and its hint says to type the value again.
type variableForm struct {
	// action is the path that the form posts to.
	action string
	// name is nil on a variable's page: a name never changes.
	name               *formField
	description, value formField
	// secret is the checkbox that makes the value secret, or nil for a
	// secret variable's form: a secret variable stays secret.
	secret *checkField
	// scope is a platform variable's scope (RES-10), or nil for a project's
	// variable.
	scope *radioField
	// limit is the message of the notice of a post that the API refused
	// because there are as many variables as there can be.
	limit string
	// failed is what the form's post failed with, or nil.
	failed *alert
}

// newVariableForm returns Create variable's form, which posts to action,
// with name, description and value, and its secret box checked if secret.
func newVariableForm(action, name, description, value string, secret bool) variableForm {
	pf := newProjectForm(name, description)
	f := variableForm{
		action:      action,
		name:        &pf.name,
		description: pf.description,
		limit:       variableLimitMessage,
		value: formField{
			id: "value", name: "value", label: "Value", value: value, autocomplete: "off", code: true,
			hint: "Up to 64 KiB of text, or empty.",
		},
		secret: &checkField{
			id: "secret", name: "secret", value: "true", checked: secret,
			hint: "No page shows a secret value, and the output of the project's runs and deploys masks it. " +
				"It must be at least 8 characters, without the white space around it. A secret variable stays secret.",
		},
	}
	f.name.verbatim = true
	f.name.hint = "1 to 128 upper-case letters, digits and underscores, not starting with a digit, such as DB_PASSWORD, " +
		"unique in the project. It never changes."
	return f
}

// newVariableEditForm returns the form of x, which its page posts to action,
// filled with x as it is: its description; its value, if the page has it, or
// else a new value, empty; and the box that makes it secret, unless it is.
func newVariableEditForm(action string, x apiVariable) variableForm {
	pf := newProjectForm("", x.Description)
	f := variableForm{
		action:      action,
		description: pf.description,
		value: formField{
			id: "value", name: "value", label: "Value", autocomplete: "off", code: true,
			hint: "Up to 64 KiB of text, or empty.",
		},
	}
	switch {
	case x.Value != nil:
		f.value.value = *x.Value
	case x.Secret:
		f.value.label = "New value"
		f.value.hint = "Leave it empty to keep the stored one, which no page shows."
	default:
		f.value.label = "New value"
		f.value.hint = "Leave it empty to keep the stored one. Seeing it requires the permission variables.read_values."
	}
	if !x.Secret {
		f.secret = &checkField{
			id: "secret", name: "secret", value: "true",
			hint: "No page shows the value again, and the output of the project's runs and deploys that start " +
				"from then on masks it: earlier output keeps it. It must be at least 8 characters, " +
				"without the white space around it. A secret variable stays secret.",
		}
	}
	return f
}

// readNewVariable reads form, the post of Create variable's form. It returns
// the form, which newForm makes, as it answers should the post fail, with the
// value again, unless it's secret, and the body of the call to the API.
func readNewVariable(form url.Values, newForm func(name, description, value string, secret bool) variableForm) (variableForm, createVariableRequest) {
	in := createVariableRequest{
		Name: form.Get("name"), Description: lineFeeds(form.Get("description")), Secret: form.Has("secret"),
		Value: lineFeeds(form.Get("value")),
	}
	shown := in.Value
	if in.Secret {
		shown = ""
	}
	return newForm(in.Name, in.Description, shown, in.Secret), in
}

// readEdit reads form, the post of f, the form of x. It returns the body of
// the call to the API, and makes f as it answers should the post fail, with
// the posted value again only if it isn't secret, nor about to be: otherwise
// unshown is that value, which f doesn't have. A value that the page shows is
// the value, which the call sends as it is, even empty; a new one, of a secret
// variable or for those who may not read the value, is sent only if it isn't
// empty, and otherwise the variable keeps its stored one.
func (f *variableForm) readEdit(form url.Values, x apiVariable) (in updateVariableRequest, unshown string) {
	f.description.value = lineFeeds(form.Get("description"))
	value := lineFeeds(form.Get("value"))
	in.Description = f.description.value
	if x.Value != nil || value != "" {
		in.Value = &value
	}
	switch {
	case x.Secret:
		return in, value
	case form.Has("secret"):
		on := true
		in.Secret = &on
		f.secret.checked = true
		// The field keeps the stored value, if the page has it, which the
		// viewer may see: a value that was to be secret isn't shown.
		if x.Value == nil || value != *x.Value {
			return in, value
		}
	default:
		f.value.value = value
	}
	return in, ""
}

// typeAgain says, under the form's value, to type it again, if the post
// that the form answers had one, posted, which the field doesn't have: the
// page doesn't show it, since it's secret, or would have been. The value's
// error, if it has one, says so after what's wrong, since it replaces the
// hint.
func (f *variableForm) typeAgain(posted string) {
	if posted == "" {
		return
	}
	again := "Type the new value again, if you're changing it: no page shows a secret one, not even the one that you just typed."
	if f.name != nil {
		again = "Type the value again: no page shows a secret one, not even the one that you just typed."
	}
	if f.value.err != "" {
		f.value.err += " " + again
		return
	}
	f.value.hint = again
}

// placeErrors puts errs, the errors of the fields of the API's refusal of
// f's post, under f's fields, and returns how many fields have one. If one
// is of a field that f hasn't, it changes nothing, and returns 0. The
// messages of the API's schema are its own, such as "expected string to
// match pattern …", so the form says what the name takes instead, and
// what's reserved. The secret flag's error, about a stored value too short
// for a secret, goes under the value, which the form posts with the flag.
func (f *variableForm) placeErrors(errs map[string]string) int {
	for name := range errs {
		known := name == "description" || name == "value" || name == "secret" || name == "name" && f.name != nil ||
			name == "scope" && f.scope != nil
		if !known {
			return 0
		}
	}
	n := 0
	if msg, ok := errs["name"]; ok {
		switch msg {
		case "is taken":
			f.name.err = fieldError(f.name.label, msg)
		case "is reserved":
			f.name.err = reservedNameError
		default:
			f.name.err = variableNameError
		}
		n++
	}
	if msg, ok := errs["description"]; ok {
		f.description.err = fieldError(f.description.label, msg)
		if utf8.RuneCountInString(f.description.value) > maxVariableDescription {
			f.description.err = "Description must be at most 10,000 characters."
		}
		n++
	}
	if msg, ok := errs["value"]; ok {
		f.value.err = fieldError(f.value.label, msg)
		if strings.HasPrefix(msg, "is shorter than ") {
			f.value.err = secretTooShortError
		}
		n++
	} else if msg, ok := errs["secret"]; ok {
		f.value.err = fieldError("Secret", msg)
		if strings.HasPrefix(msg, "can't be turned on ") {
			f.value.err = storedTooShortError
		}
		n++
	}
	if _, ok := errs["scope"]; ok {
		f.scope.err = "Choose every project or platform playbooks only."
		n++
	}
	return n
}

// variableErrors returns the errors of the fields of err, as
// validationErrors does, if it's the API's refusal of a variable's fields:
// a 422 validation_failed, or the lone error of a field with its own code,
// which the API gives when the field is the only one at fault.
func variableErrors(err error) (fields map[string]string, others []fieldProblem, ok bool) {
	e, ok := asAPIError(err)
	if !ok {
		return nil, nil, false
	}
	switch e.code {
	case "variable_name_taken", "variable_name_reserved", "secret_too_short", "secret_flag_irreversible":
		lone := *e
		lone.code = "validation_failed"
		return validationErrors(&lone)
	}
	return validationErrors(err)
}

// variableFailed returns the notice above f, a variable's form whose post
// failed with err, titled title, and the status to answer with. It puts
// the errors of the form's fields under them: a name that another variable
// has, or that's reserved; a secret value that's too short, new or stored;
// and the errors of the API's validation. When there are as many variables
// as there can be, the notice says so, and any other error gets
// formFailed's.
func (s *server) variableFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *variableForm) (*alert, int) {
	if hasCode(err, "variable_limit_reached") {
		return &alert{kind: noticeError, title: title, message: f.limit}, http.StatusUnprocessableEntity
	}
	if errs, others, ok := variableErrors(err); ok && len(others) == 0 && len(errs) > 0 {
		if n := f.placeErrors(errs); n > 0 {
			return &alert{kind: noticeError, title: title, message: fixBelow(n)}, statusOf(err)
		}
	}
	return s.formFailed(w, r, err, title)
}

// newVariableView is Create variable's form, in its project.
type newVariableView struct {
	project apiProject
	form    variableForm
}

// variableView is a variable's page: what the variable is, with its value,
// unless it's secret, for those who may read it; the form of the variable,
// for those who may change it; and the way to delete it, for those who
// may.
type variableView struct {
	variable pageVariable
	// form is the variable's form, or nil for those who may only see it.
	form      *variableForm
	canDelete bool
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// newVariablePageView returns the page of x, for v, with its form, filled
// with x as it is, if v may change it.
func newVariablePageView(v *viewer, x pageVariable) variableView {
	vv := variableView{variable: x, canDelete: v.perms.canInProject("variables.delete")}
	if v.perms.canInProject("variables.update") {
		f := newVariableEditForm(x.path(), x.apiVariable)
		vv.form = &f
	}
	return vv
}

// deleteVariableView is the form that deletes a variable, and what its post
// failed with.
type deleteVariableView struct {
	variable pageVariable
	failed   *alert
}

// loadVariable returns the variable of proj whose name the path has, with
// its value if values and it isn't secret. Should the API fail, as for a
// variable that doesn't exist, it answers with failPage, and ok is false.
func (s *server) loadVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, values bool) (x pageVariable, ok bool) {
	got, err := v.api.variable(proj.ID, r.PathValue("name"), values)
	if err != nil {
		s.failPage(w, r, v, err)
		return pageVariable{}, false
	}
	return pageVariable{apiVariable: got, project: proj}, true
}

// overridesPlatform reports whether the platform has a variable named name,
// which proj's own overrides. Should the API fail, it returns nil: the page
// still shows, and says what deleting does either way.
func (s *server) overridesPlatform(v *viewer, proj apiProject, name string) *bool {
	list, err := v.api.projectPlatformVariables(proj.ID, false)
	if err != nil {
		s.log.Warn("can't list the platform's variables for a variable's page", "error", err.Error())
		return nil
	}
	has := slices.ContainsFunc(list, func(x apiProjectPlatformVariable) bool { return x.Name == name })
	return &has
}

// renderNewVariable renders nv, Create variable's form, with status. A post
// renders it too, at the path of the variables, whose page is their list:
// the theme switch sends the browser to the form instead, empty.
func (s *server) renderNewVariable(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newVariableView) {
	p := s.newPage(r, v, "Create variable")
	p.path = nv.project.newVariablePath()
	s.render(w, r, status, newVariablePage(p, nv))
}

// renderVariable renders vv, a variable's page, with status. For those who
// may delete the variable, it says what that does.
func (s *server) renderVariable(w http.ResponseWriter, r *http.Request, v *viewer, status int, vv variableView) {
	if vv.canDelete {
		vv.variable.overrides = s.overridesPlatform(v, vv.variable.project, vv.variable.Name)
	}
	vv.notes = projectNotesAbout(v, "variable", vv.variable.ID, "this variable", vv.variable.Notes)
	p := s.newPage(r, v, vv.variable.Name)
	p.path = vv.variable.path()
	s.render(w, r, status, variablePage(p, vv))
}

// variableList serves GET /projects/{id}/variables: the project's
// variables, with the values of those that aren't secret for the holders
// of variables.read_values, and Create variable for those who may create
// one; and below them, the platform's. Should the call for the platform's
// fail, the project's own still show, with a notice.
func (s *server) variableList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("variables.read") {
		s.notAllowed(w, r, v, variablesNotAllowed)
		return
	}
	values := v.perms.canInProject("variables.read_values")
	list, err := v.api.variables(proj.ID, values)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := variableListView{
		project: proj, variables: list, canCreate: v.perms.canInProject("variables.create"), hasValues: values,
	}
	lv.platform = s.platformVariablesIn(r, v, proj, values)
	s.render(w, r, http.StatusOK, variableListPage(s.newPage(r, v, "Variables"), lv))
}

// newVariable serves GET /projects/{id}/variables/new: the form that
// creates a variable, with its name filled in from the query's name, if
// it has one, as a playbook's warning about a variable that the project
// doesn't have links to it.
func (s *server) newVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("variables.create") {
		s.notAllowed(w, r, v, createVariableNotAllowed)
		return
	}
	f := newVariableForm(proj.variablesPath(), r.URL.Query().Get("name"), "", "", false)
	s.renderNewVariable(w, r, v, http.StatusOK, newVariableView{project: proj, form: f})
}

// createVariable serves POST /projects/{id}/variables: it creates the
// variable, and sends the browser to its page. Should the post fail, the
// form that answers has the value again, unless it's secret.
func (s *server) createVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("variables.create") {
		s.notAllowed(w, r, v, createVariableNotAllowed)
		return
	}
	f, in := readNewVariable(form, func(name, description, value string, secret bool) variableForm {
		return newVariableForm(proj.variablesPath(), name, description, value, secret)
	})
	x, err := v.api.createVariable(proj.ID, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable created."})
		http.Redirect(w, r, proj.variablePath(x.Name), http.StatusSeeOther) //nolint:gosec // G710: projectPath and variablePath escape the ID and the name, so the path stays below /projects/ on this site.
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
	s.renderNewVariable(w, r, v, status, newVariableView{project: proj, form: f})
}

// showVariable serves GET /projects/{id}/variables/{name}: what the
// variable is, with its value, unless it's secret, for the holders of
// variables.read_values; the form of the variable, for those of
// variables.update; and the way to delete it, for those of
// variables.delete.
func (s *server) showVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("variables.read") {
		s.notAllowed(w, r, v, variablesNotAllowed)
		return
	}
	x, ok := s.loadVariable(w, r, v, proj, v.perms.canInProject("variables.read_values"))
	if !ok {
		return
	}
	s.renderVariable(w, r, v, http.StatusOK, newVariablePageView(v, x))
}

// updateVariable serves POST /projects/{id}/variables/{name}: it changes
// the variable, as readEdit reads the post, and sends the browser back to its
// page. Should the post fail, the form that answers has the posted value
// again only if it isn't secret, nor about to be.
func (s *server) updateVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("variables.update") {
		s.notAllowed(w, r, v, updateVariableNotAllowed)
		return
	}
	x, ok := s.loadVariable(w, r, v, proj, v.perms.canInProject("variables.read_values"))
	if !ok {
		return
	}
	vv := newVariablePageView(v, x)
	f := vv.form
	in, unshown := f.readEdit(form, x.apiVariable)
	err := v.api.updateVariable(proj.ID, x.Name, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable saved."})
		http.Redirect(w, r, x.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and variablePath escape the ID and the name, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.failed, status = s.variableFailed(w, r, err, "Variable not saved.", f)
	f.typeAgain(unshown)
	s.renderVariable(w, r, v, status, vv)
}

// deleteVariableForm serves GET /projects/{id}/variables/{name}/delete: the
// form that deletes the variable.
func (s *server) deleteVariableForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("variables.delete") {
		s.notAllowed(w, r, v, deleteVariableNotAllowed)
		return
	}
	x, ok := s.loadVariable(w, r, v, proj, false)
	if !ok {
		return
	}
	x.overrides = s.overridesPlatform(v, proj, x.Name)
	s.render(w, r, http.StatusOK, deleteVariablePage(s.newPage(r, v, "Delete variable"), deleteVariableView{variable: x}))
}

// deleteVariable serves POST /projects/{id}/variables/{name}/delete: it
// deletes the variable, and sends the browser to the list of variables.
func (s *server) deleteVariable(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("variables.delete") {
		s.notAllowed(w, r, v, deleteVariableNotAllowed)
		return
	}
	x, ok := s.loadVariable(w, r, v, proj, false)
	if !ok {
		return
	}
	err := v.api.deleteVariable(proj.ID, x.Name)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Variable deleted."})
		http.Redirect(w, r, proj.variablesPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	x.overrides = s.overridesPlatform(v, proj, x.Name)
	dv := deleteVariableView{variable: x}
	var status int
	dv.failed, status = s.formFailed(w, r, err, "Variable not deleted.")
	s.render(w, r, status, deleteVariablePage(s.newPage(r, v, "Delete variable"), dv))
}
