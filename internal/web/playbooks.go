package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The messages of the 403 pages of the playbooks' pages, which say what
// each takes.
const (
	playbooksNotAllowed        = "Seeing the project's playbooks requires the permission playbooks.read."
	createPlaybookNotAllowed   = "Creating a playbook requires the permission playbooks.create."
	updatePlaybookNotAllowed   = "Changing a playbook requires the permission playbooks.update."
	deletePlaybookNotAllowed   = "Deleting a playbook requires the permission playbooks.delete."
	validatePlaybookNotAllowed = "Validating a playbook requires the permission playbooks.read."
)

// deletePlaybookWarning says what deleting a playbook does, on its page and
// on the form that deletes it.
const deletePlaybookWarning = "The master forgets the playbook. Its runs keep their own copy of it, " +
	"so their history stays as it was. It can't be undone."

// contentTooLongError is the error of a playbook's content that's longer
// than the API takes, which the UI words itself.
const contentTooLongError = "Content must be at most 1 MiB (1,048,576 bytes)."

// maxPlaybookPostBytes caps the body of the posts of a playbook's forms,
// which the API takes up to 2 MiB of (DESIGN §5): a content of 1 MiB,
// which a browser may post as 6 MiB, should it be all line breaks, since
// it posts each as CRLF, escaped as 6 bytes; a description of 10,000
// characters, up to 120,000 bytes; and a name of 100 characters. Other
// forms keep maxPostBytes.
const maxPlaybookPostBytes = 7 << 20

// apiPlaybookSummary is a playbook as the API lists it: without its
// content. The UI leaves out who created and last changed it, as it does
// for variables: they're user IDs.
type apiPlaybookSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// ContentHash is the SHA-256 of the content, in lower-case hex.
	ContentHash string `json:"content_hash"`
	// Version is 1 at first, and 1 more on each change of the content.
	Version int64 `json:"version"`
	// ManagedByGit is a playbook that git manages (GIT-02), which changes
	// only with its file, and MissingFromGit one whose file is gone.
	ManagedByGit   bool      `json:"managed_by_git"`
	MissingFromGit bool      `json:"missing_from_git"`
	CreatedAt      time.Time `json:"created_at"`
	// UpdatedAt is when the playbook last changed, its name included.
	UpdatedAt time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiPlaybook is a playbook as the API returns it alone: with its content,
// the names of the variables that the content references, sorted, and
// where git keeps it, if it came from git.
type apiPlaybook struct {
	apiPlaybookSummary
	Content             string        `json:"content"`
	VariablesReferenced []string      `json:"variables_referenced"`
	Git                 *apiGitSource `json:"git"`
}

// apiPlaybookProblem is an error or a warning of a playbook's validation,
// at its position, which counts lines and characters from 1.
type apiPlaybookProblem struct {
	// Location is where the problem is in the playbook, such as
	// content[0].tasks[2].delegate_to.
	Location string `json:"location"`
	// Message says what's wrong, as a phrase that Location would start.
	Message string `json:"message"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
}

// apiPlaybookValidation is what the API's validation of a playbook found.
type apiPlaybookValidation struct {
	Valid    bool                 `json:"valid"`
	Errors   []apiPlaybookProblem `json:"errors"`
	Warnings []apiPlaybookProblem `json:"warnings"`
	// VariablesMissing are the names, among those that the playbook
	// references, that neither the project nor the platform has.
	VariablesMissing []string `json:"variables_missing"`
}

// playbookRequest is the body of POST /projects/{id}/playbooks, and of
// PATCH /projects/{id}/playbooks/{playbook_id}, to which the UI sends every
// field, since its form has them all: content that's the same as the
// stored one adds nothing to the version.
type playbookRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	// PlatformOnlyVariables are a platform playbook's (RES-10), and nil for
	// a project's playbook.
	PlatformOnlyVariables *[]string `json:"platform_only_variables,omitempty"`
}

// playbooksPath returns the path of the project's playbooks, below which
// are their pages, and playbookPath that of the page of its playbook with
// id.
func (p apiProject) playbooksPath() string { return projectPath(p.ID) + "/playbooks" }
func (p apiProject) playbookPath(id string) string {
	return p.playbooksPath() + "/" + url.PathEscape(id)
}

// newPlaybookPath returns the path of Create playbook's form, which posts
// to playbooksPath, and validatePlaybookPath that of the post of the
// Validate buttons of the playbooks' forms. IDs are UUIDs, so no playbook's
// is new or validate.
func (p apiProject) newPlaybookPath() string      { return p.playbooksPath() + "/new" }
func (p apiProject) validatePlaybookPath() string { return p.playbooksPath() + "/validate" }

// newVariableNamed returns the path of Create variable's form, with its
// name filled in with name.
func (p apiProject) newVariableNamed(name string) string {
	return p.newVariablePath() + "?" + url.Values{"name": {name}}.Encode()
}

// apiPlaybooksPath returns the path, in the API, of the playbooks of the
// project with id, and apiPlaybookPath that of its playbook with
// playbookID.
func apiPlaybooksPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/playbooks"
}

func apiPlaybookPath(projectID, playbookID string) string {
	return apiPlaybooksPath(projectID) + "/" + url.PathEscape(playbookID)
}

// playbookSummaries returns the playbooks of the project with projectID,
// without their content, in the API's order, which is that of their IDs.
func (c *apiClient) playbookSummaries(projectID string) ([]apiPlaybookSummary, error) {
	return listAll[apiPlaybookSummary](c, apiPlaybooksPath(projectID))
}

// playbook returns the playbook of the project with projectID with
// playbookID. One that doesn't exist is a 404 playbook_not_found.
func (c *apiClient) playbook(projectID, playbookID string) (apiPlaybook, error) {
	var p apiPlaybook
	err := c.call(http.MethodGet, apiPlaybookPath(projectID, playbookID), nil, &p)
	return p, err
}

// playbooks returns the playbooks of the project with projectID, in the
// API's order, each with the variables that it references. The API's list
// leaves out the content, from which the API reads them, so it gets each
// playbook. One that's deleted meanwhile is left out.
func (c *apiClient) playbooks(projectID string) ([]apiPlaybook, error) {
	summaries, err := c.playbookSummaries(projectID)
	if err != nil {
		return nil, err
	}
	list := make([]apiPlaybook, 0, len(summaries))
	for _, s := range summaries {
		p, err := c.playbook(projectID, s.ID)
		switch {
		case hasCode(err, "playbook_not_found"):
			continue
		case err != nil:
			return nil, err
		}
		list = append(list, p)
	}
	return list, nil
}

// createPlaybook creates a playbook in the project with projectID.
func (c *apiClient) createPlaybook(projectID string, in playbookRequest) (apiPlaybook, error) {
	var p apiPlaybook
	err := c.call(http.MethodPost, apiPlaybooksPath(projectID), in, &p)
	return p, err
}

// updatePlaybook changes the playbook of the project with projectID with
// playbookID.
func (c *apiClient) updatePlaybook(projectID, playbookID string, in playbookRequest) error {
	return c.call(http.MethodPatch, apiPlaybookPath(projectID, playbookID), in, nil)
}

// deletePlaybook deletes the playbook of the project with projectID with
// playbookID.
func (c *apiClient) deletePlaybook(projectID, playbookID string) error {
	return c.call(http.MethodDelete, apiPlaybookPath(projectID, playbookID), nil, nil)
}

// validatePlaybook validates content as a playbook of the project with
// projectID, and saves nothing.
func (c *apiClient) validatePlaybook(projectID, content string) (apiPlaybookValidation, error) {
	var v apiPlaybookValidation
	err := c.call(http.MethodPost, apiPlaybooksPath(projectID)+"/validate", map[string]string{"content": content}, &v)
	return v, err
}

// pagePlaybook is the playbook that a playbook's page, or the form that
// deletes it, is about.
type pagePlaybook struct {
	apiPlaybook
	project apiProject
}

// path and deletePath return the paths of the playbook's page, and of the
// form that deletes it.
func (p pagePlaybook) path() string       { return p.project.playbookPath(p.ID) }
func (p pagePlaybook) deletePath() string { return p.path() + "/delete" }

// summary says what the playbook is, on the form that deletes it:
// "Version 3".
func (p pagePlaybook) summary() string {
	return "Version " + strconv.FormatInt(p.Version, 10)
}

// playbookProblem is an error or a warning about a playbook, as a list
// shows it: with the way to create the variable that a warning says is
// missing, for those who may.
type playbookProblem struct {
	apiPlaybookProblem
	// variable is the name of the missing variable that a warning is
	// about, or "".
	variable string
	// createVariable is the path of Create variable's form, with the name
	// filled in, or "" for none.
	createVariable string
}

// position says where the problem is: "Line 4, column 20".
func (p playbookProblem) position() string {
	return fmt.Sprintf("Line %d, column %d", p.Line, p.Column)
}

// message returns what's wrong, as a sentence: "Delegates to 127.0.0.1, …".
func (p playbookProblem) message() string { return sentence(p.Message) }

// playbookProblems are the errors and the warnings that a playbook's form
// lists above it, each sorted by position, as the API sorts them.
type playbookProblems struct {
	errors, warnings []playbookProblem
}

// missingVariable returns the name of the variable among missing that a
// warning's message, of a playbook's validation or a Compose file's, is
// about, or "": the one that the message names after "variable", such as "the
// variable DB_USER", however the API words the rest.
func missingVariable(message string, missing []string) string {
	words := strings.FieldsFunc(message, func(r rune) bool {
		return r != '_' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	})
	for i, word := range words {
		if i > 0 && words[i-1] == "variable" && slices.Contains(missing, word) {
			return word
		}
	}
	return ""
}

// newPlaybookProblems returns the problems of the validation val of a
// playbook of proj, for v: each warning about a variable that's missing
// links to Create variable, with its name filled in, if v may create one.
func newPlaybookProblems(v *viewer, proj apiProject, val apiPlaybookValidation) *playbookProblems {
	return newProblems(v, proj, val.Errors, val.Warnings, func(message string) string {
		return missingVariable(message, val.VariablesMissing)
	})
}

// newProblems returns the problems that a validation of a document of proj
// found, for v, as newPlaybookProblems does: variable names the missing
// variable that a warning's message is about, or "".
func newProblems(v *viewer, proj apiProject, errs, warnings []apiPlaybookProblem, variable func(message string) string) *playbookProblems {
	canCreate := v.perms.canInProject("variables.create")
	pp := &playbookProblems{}
	for _, e := range errs {
		pp.errors = append(pp.errors, playbookProblem{apiPlaybookProblem: e})
	}
	for _, w := range warnings {
		p := playbookProblem{apiPlaybookProblem: w, variable: variable(w.Message)}
		if canCreate && p.variable != "" {
			p.createVariable = proj.newVariableNamed(p.variable)
		}
		pp.warnings = append(pp.warnings, p)
	}
	return pp
}

// invalidProblems returns the errors of err, if it's the API's 422
// playbook_invalid: the errors of the content, at their positions.
func invalidProblems(err error) (*playbookProblems, bool) {
	return invalidProblemsOf(err, "playbook_invalid")
}

// invalidProblemsOf returns the errors of err, if it's the API's 422 with
// code, such as stack_invalid, whose errors are a document's, at their
// positions.
func invalidProblemsOf(err error, code string) (*playbookProblems, bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != code {
		return nil, false
	}
	pp := &playbookProblems{}
	for _, f := range e.fields {
		pp.errors = append(pp.errors, playbookProblem{apiPlaybookProblem: apiPlaybookProblem(f)})
	}
	return pp, true
}

// count says how many of things there are: "1 error", "3 warnings".
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return strconv.Itoa(n) + " " + thing + "s"
}

// validationNotice returns the notice above a playbook's form that answers
// its Validate, which says what the validation val found.
func validationNotice(val apiPlaybookValidation) alert {
	switch {
	case !val.Valid:
		found := count(len(val.Errors), "error")
		if len(val.Warnings) > 0 {
			found += " and " + count(len(val.Warnings), "warning")
		}
		return alert{
			kind: noticeError, title: "Playbook invalid.",
			message: "It has " + found + ", listed below. It can't be saved until its errors are fixed. Nothing was saved.",
		}
	case len(val.Warnings) > 0:
		return alert{
			kind: noticeWarning, title: "Playbook valid, with warnings.",
			message: "It has " + count(len(val.Warnings), "warning") + ", listed below. It can be saved, " +
				"but its runs fail until the project or the platform has the variables that it references. Nothing was saved.",
		}
	}
	return alert{kind: noticeSuccess, title: "Playbook valid.", message: "It has no errors or warnings. Nothing was saved."}
}

// playbookListView is the list of a project's playbooks, with Create
// playbook for those who may create one.
type playbookListView struct {
	project   apiProject
	playbooks []apiPlaybook
	canCreate bool
}

// empty is what the list says when it has no playbooks.
func (v playbookListView) empty() string {
	if v.canCreate {
		return "The project has no playbooks yet. Create one to run Ansible on the project's servers."
	}
	return "The project has no playbooks yet."
}

// playbookForm is the form of a playbook: Create playbook's, and a
// playbook's page's, which changes it, for those who may. Its Validate,
// for those who may read playbooks, posts its fields to
// validatePlaybookPath, which answers it again, with the validation above
// it.
type playbookForm struct {
	// action is the path that the form posts to.
	action string
	// validate is the path that Validate posts to, or "" for none.
	validate string
	// playbookID is the ID of the playbook whose page has the form, which
	// Validate posts, or "" on Create playbook's.
	playbookID                 string
	name, description, content formField
	// platformOnly is a platform playbook's platform-only variables
	// (RES-10), or nil for a project's playbook.
	platformOnly *formField
	// notice is what the form's post failed with, or what its validation
	// found, or nil.
	notice *alert
	// problems are the errors and warnings that the API found in the
	// content, or nil.
	problems *playbookProblems
}

// contentProblemsID is the id of the list of the problems of a playbook's
// content, which its code editor shows as markers.
const contentProblemsID = "content-problems"

// document names the form's playbook for its code editor: its ID, or new.
func (f playbookForm) document() string {
	if f.playbookID == "" {
		return "new"
	}
	return f.playbookID
}

// problemsID returns the id of the list of the problems of the form's
// content, or "" when the page lists none.
func (f playbookForm) problemsID() string {
	if f.problems == nil {
		return ""
	}
	return contentProblemsID
}

// newPlaybookForm returns a playbook's form, which posts to action, with
// name, description and content.
func newPlaybookForm(action, name, description, content string) playbookForm {
	pf := newProjectForm(name, description)
	f := playbookForm{
		action:      action,
		name:        pf.name,
		description: pf.description,
		content: formField{
			id: "content", name: "content", label: "Content", value: content, autocomplete: "off", code: true, rows: 20,
			hint: "An Ansible playbook: one YAML document, a list of plays, each with the hosts or groups of the " +
				"project's servers that it targets, up to 1 MiB. It isn't encrypted: reference secrets as " +
				"variables, the project's or the platform's, mylab_vars.NAME.",
		},
	}
	f.name.hint = "Up to 100 characters, unique in the project."
	return f
}

// placeErrors puts errs, the errors of the fields of the API's refusal of
// f's post, under f's fields, and returns how many fields have one. If one
// is of a field that f hasn't, it changes nothing, and returns 0.
func (f *playbookForm) placeErrors(errs map[string]string) int {
	for name := range errs {
		if name != "name" && name != "description" && name != "content" {
			return 0
		}
	}
	n := setFieldErrors(errs, &f.name, &f.description, &f.content)
	if msg, ok := errs["content"]; ok && strings.HasPrefix(msg, "is longer than ") {
		f.content.err = contentTooLongError
	}
	return n
}

// playbookErrors returns the errors of the fields of err, as
// validationErrors does, if it's the API's refusal of a playbook's fields:
// a 422 validation_failed, or the 409 playbook_name_taken, which is the
// lone error of the name.
func playbookErrors(err error) (fields map[string]string, others []fieldProblem, ok bool) {
	e, ok := asAPIError(err)
	if !ok {
		return nil, nil, false
	}
	if e.code == "playbook_name_taken" {
		lone := *e
		lone.code = "validation_failed"
		return validationErrors(&lone)
	}
	return validationErrors(err)
}

// managedByGit returns the notice above a form whose post the API refused
// with a 409 managed_by_git, titled title: the playbook, a project's or the
// platform's, came from git (GIT-02), and changes only with its file, or
// once it's detached; so do a stack and a resource (GIT-03). UI-42 gives
// such an object pages of its own.
func managedByGit(err error, title string) (*alert, bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != "managed_by_git" {
		return nil, false
	}
	return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, true
}

// playbookFailed sets the notice above f, a playbook's form whose post
// failed with err, titled title, such as "Playbook not created.", and returns the
// status to answer with. The errors of the content, a 422
// playbook_invalid, are listed below the notice, at their positions; those
// of the other fields, and a name that's taken, go under them. A playbook
// that git manages says so. Any other error gets formFailed's notice.
func (s *server) playbookFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *playbookForm) int {
	if pp, ok := invalidProblems(err); ok {
		f.problems = pp
		f.notice = &alert{
			kind: noticeError, title: title,
			message: "Its content has " + count(len(pp.errors), "error") + ", listed below: fix them and try again.",
		}
		return http.StatusUnprocessableEntity
	}
	if errs, others, ok := playbookErrors(err); ok && len(others) == 0 && len(errs) > 0 {
		if n := f.placeErrors(errs); n > 0 {
			f.notice = &alert{kind: noticeError, title: title, message: fixBelow(n)}
			return statusOf(err)
		}
	}
	if notice, ok := managedByGit(err, title); ok {
		f.notice = notice
		return http.StatusConflict
	}
	var status int
	f.notice, status = s.formFailed(w, r, err, title)
	return status
}

// newPlaybookView is Create playbook's form, in its project.
type newPlaybookView struct {
	project apiProject
	form    playbookForm
}

// playbookView is a playbook's page: what the playbook is, with its
// content, for every reader; the form of the playbook, for those who may
// change it, which then has the content; and the way to delete it, for
// those who may.
type playbookView struct {
	playbook pagePlaybook
	// form is the playbook's form, or nil for those who may only see it.
	form      *playbookForm
	canDelete bool
	// canRun links to the form that starts a run, and canReadRuns to the
	// playbook's runs.
	canRun, canReadRuns bool
	// git is where git keeps the playbook (GIT-02), or nil.
	git *gitSourceView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
	// jobs are its jobs, with Schedule… (UI-52), or nil.
	jobs *playbookJobsView
}

// description returns the playbook's description, as the page shows it, or ""
// when its form has it.
func (v playbookView) description() string {
	if v.form != nil {
		return ""
	}
	return orDash(v.playbook.Description)
}

// newPlaybookPageView returns the page of p, for v, with its form, filled
// with p as it is, if v may change it.
func newPlaybookPageView(v *viewer, p pagePlaybook) playbookView {
	pv := playbookView{
		playbook: p, canDelete: v.perms.canInProject("playbooks.delete"),
		canRun: v.perms.canInProject("playbook_runs.execute"), canReadRuns: v.perms.canInProject("playbook_runs.read"),
	}
	base := ""
	if v.perms.canInProject("playbooks.update") {
		base = p.path()
	}
	pv.git = newPlaybookGitView(p.apiPlaybook, base)
	if p.ManagedByGit {
		// Git manages it: Detach takes the place of its form and of
		// Delete playbook, which the API refuses (GIT-02).
		pv.canDelete = false
		return pv
	}
	if v.perms.canInProject("playbooks.update") {
		f := newPlaybookForm(p.path(), p.Name, p.Description, p.Content)
		f.playbookID = p.ID
		if v.perms.canInProject("playbooks.read") {
			f.validate = p.project.validatePlaybookPath()
		}
		pv.form = &f
	}
	return pv
}

// deletePlaybookView is the form that deletes a playbook, and what its post
// failed with.
type deletePlaybookView struct {
	playbook pagePlaybook
	failed   *alert
	// jobs are the jobs that a 409 playbook_has_jobs names (UI-52).
	jobs []jobLink
}

// loadPlaybook returns the playbook of proj with the ID id. Should the API
// fail, as for a playbook that doesn't exist, it answers with failPage,
// and ok is false.
func (s *server) loadPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, id string) (p pagePlaybook, ok bool) {
	got, err := v.api.playbook(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return pagePlaybook{}, false
	}
	return pagePlaybook{apiPlaybook: got, project: proj}, true
}

// readPlaybookForm reads the form of r, a post of a playbook's form, whose
// body it caps at maxPlaybookPostBytes, and returns its fields, with the
// line breaks of the description and the content as LF.
func readPlaybookForm(w http.ResponseWriter, r *http.Request) (name, description, content string, ok bool) {
	form, ok := readFormMax(w, r, maxPlaybookPostBytes)
	if !ok {
		return "", "", "", false
	}
	return form.Get("name"), lineFeeds(form.Get("description")), lineFeeds(form.Get("content")), true
}

// renderNewPlaybook renders nv, Create playbook's form, with status. A post
// renders it too, at the path of the playbooks or of their validation: the
// theme switch sends the browser to the form instead, empty.
func (s *server) renderNewPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newPlaybookView) {
	p := s.newPage(r, v, "Create playbook")
	p.path = nv.project.newPlaybookPath()
	s.render(w, r, status, newPlaybookPage(p, nv))
}

// renderPlaybook renders pv, a playbook's page, with status.
func (s *server) renderPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, status int, pv playbookView) {
	if pv.git != nil {
		pv.git.forge = s.playbookForge(v, pv.git.git, bindingTarget{projectID: pv.playbook.project.ID})
	}
	pv.notes = projectNotesAbout(v, "playbook", pv.playbook.ID, "this playbook", pv.playbook.Notes)
	pv.jobs = s.playbookJobs(v, pv.playbook.project, playbookRef{kind: jobKindProject, id: pv.playbook.ID})
	p := s.newPage(r, v, pv.playbook.Name)
	p.path = pv.playbook.path()
	s.render(w, r, status, playbookPage(p, pv))
}

// playbookList serves GET /projects/{id}/playbooks: the project's
// playbooks, with the variables that each references, and Create playbook
// for those who may create one.
func (s *server) playbookList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbooks.read") {
		s.notAllowed(w, r, v, playbooksNotAllowed)
		return
	}
	list, err := v.api.playbooks(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := playbookListView{project: proj, playbooks: list, canCreate: v.perms.canInProject("playbooks.create")}
	s.render(w, r, http.StatusOK, playbookListPage(s.newPage(r, v, "Playbooks"), lv))
}

// newCreateForm returns Create playbook's form of proj, for v, with name,
// description and content.
func newCreateForm(v *viewer, proj apiProject, name, description, content string) playbookForm {
	f := newPlaybookForm(proj.playbooksPath(), name, description, content)
	if v.perms.canInProject("playbooks.read") {
		f.validate = proj.validatePlaybookPath()
	}
	return f
}

// newPlaybook serves GET /projects/{id}/playbooks/new: the form that
// creates a playbook.
func (s *server) newPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbooks.create") {
		s.notAllowed(w, r, v, createPlaybookNotAllowed)
		return
	}
	f := newCreateForm(v, proj, "", "", "")
	s.renderNewPlaybook(w, r, v, http.StatusOK, newPlaybookView{project: proj, form: f})
}

// createPlaybook serves POST /projects/{id}/playbooks: it creates the
// playbook, and sends the browser to its page. Should the post fail, the
// form answers again, with what the API found.
func (s *server) createPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	name, description, content, ok := readPlaybookForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("playbooks.create") {
		s.notAllowed(w, r, v, createPlaybookNotAllowed)
		return
	}
	f := newCreateForm(v, proj, name, description, content)
	p, err := v.api.createPlaybook(proj.ID, playbookRequest{Name: name, Description: description, Content: content})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook created."})
		http.Redirect(w, r, proj.playbookPath(p.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and playbookPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.playbookFailed(w, r, err, "Playbook not created.", &f)
	s.renderNewPlaybook(w, r, v, status, newPlaybookView{project: proj, form: f})
}

// validatePlaybook serves POST /projects/{id}/playbooks/validate, which the
// Validate buttons of the playbooks' forms post: it validates the content,
// saves nothing, and answers the form again, with what the validation
// found above it. Create playbook's form posts no playbook_id; a
// playbook's form posts its playbook's, whose page answers.
func (s *server) validatePlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	name, description, content, ok := readPlaybookForm(w, r)
	if !ok {
		return
	}
	id := r.PostForm.Get("playbook_id")
	switch {
	case !v.perms.canInProject("playbooks.read"):
		s.notAllowed(w, r, v, validatePlaybookNotAllowed)
		return
	case id == "" && !v.perms.canInProject("playbooks.create"):
		s.notAllowed(w, r, v, createPlaybookNotAllowed)
		return
	case id != "" && !v.perms.canInProject("playbooks.update"):
		s.notAllowed(w, r, v, updatePlaybookNotAllowed)
		return
	}
	var (
		pv playbookView
		f  *playbookForm
	)
	if id == "" {
		cf := newCreateForm(v, proj, name, description, content)
		f = &cf
	} else {
		p, ok := s.loadPlaybook(w, r, v, proj, id)
		if !ok {
			return
		}
		pv = newPlaybookPageView(v, p)
		f = pv.form
		f.name.value, f.description.value, f.content.value = name, description, content
	}
	status := http.StatusOK
	val, err := v.api.validatePlaybook(proj.ID, content)
	switch {
	case err == nil:
		notice := validationNotice(val)
		f.notice, f.problems = &notice, newPlaybookProblems(v, proj, val)
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		status = s.playbookFailed(w, r, err, "Playbook not validated.", f)
	}
	if id == "" {
		s.renderNewPlaybook(w, r, v, status, newPlaybookView{project: proj, form: *f})
		return
	}
	s.renderPlaybook(w, r, v, status, pv)
}

// showPlaybook serves GET /projects/{id}/playbooks/{playbook_id}: what the
// playbook is, with its content; its form, for the holders of
// playbooks.update; and the way to delete it, for those of
// playbooks.delete.
func (s *server) showPlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbooks.read") {
		s.notAllowed(w, r, v, playbooksNotAllowed)
		return
	}
	p, ok := s.loadPlaybook(w, r, v, proj, r.PathValue("playbook_id"))
	if !ok {
		return
	}
	s.renderPlaybook(w, r, v, http.StatusOK, newPlaybookPageView(v, p))
}

// updatePlaybook serves POST /projects/{id}/playbooks/{playbook_id}: it
// changes the playbook, and sends the browser back to its page. Should the
// post fail, the form answers again, with what was posted.
func (s *server) updatePlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	name, description, content, ok := readPlaybookForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("playbooks.update") {
		s.notAllowed(w, r, v, updatePlaybookNotAllowed)
		return
	}
	p, ok := s.loadPlaybook(w, r, v, proj, r.PathValue("playbook_id"))
	if !ok {
		return
	}
	pv := newPlaybookPageView(v, p)
	f := pv.form
	if f == nil {
		// Git manages the playbook (GIT-02): the page has no form, and the
		// API refuses the post, which the page says.
		form := newPlaybookForm(p.path(), p.Name, p.Description, p.Content)
		f = &form
	}
	f.name.value, f.description.value, f.content.value = name, description, content
	err := v.api.updatePlaybook(proj.ID, p.ID, playbookRequest{Name: name, Description: description, Content: content})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook saved."})
		http.Redirect(w, r, p.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and playbookPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.playbookFailed(w, r, err, "Playbook not saved.", f)
	if pv.form == nil && pv.git != nil {
		pv.git.failed = f.notice
	}
	s.renderPlaybook(w, r, v, status, pv)
}

// deletePlaybookForm serves GET /projects/{id}/playbooks/{playbook_id}/delete:
// the form that deletes the playbook.
func (s *server) deletePlaybookForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("playbooks.delete") {
		s.notAllowed(w, r, v, deletePlaybookNotAllowed)
		return
	}
	p, ok := s.loadPlaybook(w, r, v, proj, r.PathValue("playbook_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deletePlaybookPage(s.newPage(r, v, "Delete playbook"), deletePlaybookView{playbook: p}))
}

// deletePlaybook serves POST /projects/{id}/playbooks/{playbook_id}/delete:
// it deletes the playbook, and sends the browser to the list of playbooks.
func (s *server) deletePlaybook(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("playbooks.delete") {
		s.notAllowed(w, r, v, deletePlaybookNotAllowed)
		return
	}
	p, ok := s.loadPlaybook(w, r, v, proj, r.PathValue("playbook_id"))
	if !ok {
		return
	}
	err := v.api.deletePlaybook(proj.ID, p.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Playbook deleted."})
		http.Redirect(w, r, proj.playbooksPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deletePlaybookView{playbook: p, jobs: hasJobsList(err, &proj)}
	status := http.StatusConflict
	if notice, managed := managedByGit(err, "Playbook not deleted."); managed {
		dv.failed = notice
	} else if notice, ok := hasJobsNotice(err, "Playbook not deleted."); ok {
		dv.failed = notice
	} else {
		dv.failed, status = s.formFailed(w, r, err, "Playbook not deleted.")
	}
	s.render(w, r, status, deletePlaybookPage(s.newPage(r, v, "Delete playbook"), dv))
}
