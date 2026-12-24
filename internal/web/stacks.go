package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The 403 pages' messages of the stacks' pages, by the permission that
// each takes.
const (
	stacksNotAllowed      = "Seeing stacks requires the permission stacks.read."
	createStackNotAllowed = "Creating stacks requires the permission stacks.create."
	updateStackNotAllowed = "Changing stacks requires the permission stacks.update."
	deleteStackNotAllowed = "Deleting stacks requires the permission stacks.delete."
)

// maxStackPostBytes caps the body of a stack's form's post. The API takes
// a Compose file of 256 KiB, which a browser posts as up to 6 times as
// much, should it be all line breaks, each a CRLF, percent-encoded.
const maxStackPostBytes = 2 << 20

// stackContentTooLong is the content's error for a file over the API's
// 256 KiB.
const stackContentTooLong = "Content must be at most 256 KiB (262,144 bytes)."

// stacksPageSize is how many stacks, or revisions, a list shows at a time.
const stacksPageSize = 50

// apiRevisionRef is a stack's revision, as its stack names its latest.
type apiRevisionRef struct {
	Number      int64     `json:"number"`
	ContentHash string    `json:"content_hash"`
	CreatedAt   time.Time `json:"created_at"`
}

// apiStack is a project's stack, as the API lists it, without its
// content.
type apiStack struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	LatestRevision apiRevisionRef `json:"latest_revision"`
	// ManagedByGit is a stack that git manages (GIT-03), which changes only
	// with its file, MissingFromGit one whose file is gone, and Git where
	// git keeps it, or nil.
	ManagedByGit   bool          `json:"managed_by_git"`
	MissingFromGit bool          `json:"missing_from_git"`
	Git            *apiGitSource `json:"git"`
	UpdatedAt      time.Time     `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiStackDetail is a stack with its latest revision's content.
type apiStackDetail struct {
	apiStack
	Content string `json:"content"`
}

// apiRevision is a revision of a stack: its content, which never changes,
// and how it came: source api, a save, or restore, of the revision
// RestoredFrom.
type apiRevision struct {
	Number       int64  `json:"number"`
	Description  string `json:"description"`
	ContentHash  string `json:"content_hash"`
	Source       string `json:"source"`
	RestoredFrom *int64 `json:"restored_from"`
	// Git is the commit that a sync of the project's git binding wrote the
	// revision from (GIT-03), or nil for another source.
	Git       *apiRevisionGit `json:"git"`
	CreatedAt time.Time       `json:"created_at"`
	Content   string          `json:"content"`
}

// apiRevisionGit is the commit that a revision came from, and its
// subject.
type apiRevisionGit struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
}

// apiVariableReference is a variable that a Compose file references: how,
// in a value, a secret's environment or a config's content, and whether
// deploying needs it.
type apiVariableReference struct {
	Name     string `json:"name"`
	Usage    string `json:"usage"`
	Required bool   `json:"required"`
}

// apiStackValidation is the API's report of a Compose file.
type apiStackValidation struct {
	Valid               bool                   `json:"valid"`
	Errors              []apiPlaybookProblem   `json:"errors"`
	Warnings            []apiPlaybookProblem   `json:"warnings"`
	Services            []string               `json:"services"`
	Images              []string               `json:"images"`
	VariablesReferenced []apiVariableReference `json:"variables_referenced"`
	VariablesMissing    []string               `json:"variables_missing"`
}

// createStackRequest is the body of POST /projects/{id}/stacks.
type createStackRequest struct {
	Name                string `json:"name"`
	Description         string `json:"description"`
	Content             string `json:"content"`
	RevisionDescription string `json:"revision_description,omitempty"`
}

// createRevisionRequest is the body of POST …/stacks/{id}/revisions.
type createRevisionRequest struct {
	BaseRevision int64  `json:"base_revision,omitempty"`
	Content      string `json:"content"`
	Description  string `json:"description,omitempty"`
}

// stacksAPIPath returns the path, in the API, of the project's stacks,
// stackAPIPath that of its stack with id, and revisionAPIPath that of the
// stack's revision with number.
func stacksAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/stacks"
}

func stackAPIPath(projectID, id string) string {
	return stacksAPIPath(projectID) + "/" + url.PathEscape(id)
}

func revisionAPIPath(projectID, id string, number int64) string {
	return stackAPIPath(projectID, id) + "/revisions/" + strconv.FormatInt(number, 10)
}

// pageQuery returns the query of a list's page from cursor.
func pageQuery(cursor string) string {
	q := url.Values{"limit": {strconv.Itoa(stacksPageSize)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return "?" + q.Encode()
}

func (c *apiClient) stacks(projectID, cursor string) (apiPage[apiStack], error) {
	var page apiPage[apiStack]
	err := c.call(http.MethodGet, stacksAPIPath(projectID)+pageQuery(cursor), nil, &page)
	return page, err
}

func (c *apiClient) stack(projectID, id string) (apiStackDetail, error) {
	var st apiStackDetail
	err := c.call(http.MethodGet, stackAPIPath(projectID, id), nil, &st)
	return st, err
}

func (c *apiClient) createStack(projectID string, in createStackRequest) (apiStackDetail, error) {
	var st apiStackDetail
	err := c.call(http.MethodPost, stacksAPIPath(projectID), in, &st)
	return st, err
}

func (c *apiClient) updateStack(projectID, id, description string) error {
	return c.call(http.MethodPatch, stackAPIPath(projectID, id), map[string]string{"description": description}, nil)
}

func (c *apiClient) deleteStack(projectID, id string) error {
	return c.call(http.MethodDelete, stackAPIPath(projectID, id), nil, nil)
}

// validateStack validates content as a Compose file of the project, for
// the stack named name, which checks the lengths of the names that Swarm
// derives from it, if it isn't "".
func (c *apiClient) validateStack(projectID, content, name string) (apiStackValidation, error) {
	in := map[string]string{"content": content}
	if name != "" {
		in["stack_name"] = name
	}
	var val apiStackValidation
	err := c.call(http.MethodPost, stacksAPIPath(projectID)+"/validate", in, &val)
	return val, err
}

func (c *apiClient) revisions(projectID, id, cursor string) (apiPage[apiRevision], error) {
	var page apiPage[apiRevision]
	err := c.call(http.MethodGet, stackAPIPath(projectID, id)+"/revisions"+pageQuery(cursor), nil, &page)
	return page, err
}

func (c *apiClient) revision(projectID, id string, number int64) (apiRevision, error) {
	var rev apiRevision
	err := c.call(http.MethodGet, revisionAPIPath(projectID, id, number), nil, &rev)
	return rev, err
}

func (c *apiClient) createRevision(projectID, id string, in createRevisionRequest) (apiRevision, error) {
	var rev apiRevision
	err := c.call(http.MethodPost, stackAPIPath(projectID, id)+"/revisions", in, &rev)
	return rev, err
}

// restoreRevision saves a new revision of the stack with the content of
// its revision number, and returns it, with the idempotency key key, so
// that a post that's sent again saves no other. With deploy, it deploys
// the new revision too, and returns the deployment, or nil without.
func (c *apiClient) restoreRevision(projectID, id string, number int64, key, description string, deploy bool) (apiRevision, *apiDeployment, error) {
	var out struct {
		Revision   apiRevision    `json:"revision"`
		Deployment *apiDeployment `json:"deployment"`
	}
	in := map[string]any{}
	if description != "" {
		in["description"] = description
	}
	if deploy {
		in["deploy"] = true
	}
	err := c.callWith(http.MethodPost, revisionAPIPath(projectID, id, number)+"/restore", http.Header{"Idempotency-Key": {key}}, in, &out)
	return out.Revision, out.Deployment, err
}

// The paths of a project's stacks' pages.
func (p apiProject) stacksPath() string        { return projectPath(p.ID) + "/stacks" }
func (p apiProject) newStackPath() string      { return p.stacksPath() + "/new" }
func (p apiProject) validateStackPath() string { return p.stacksPath() + "/validate" }
func (p apiProject) stackPath(id string) string {
	return p.stacksPath() + "/" + url.PathEscape(id)
}
func (p apiProject) deleteStackPath(id string) string { return p.stackPath(id) + "/delete" }
func (p apiProject) revisionsPath(id string) string   { return p.stackPath(id) + "/revisions" }
func (p apiProject) revisionPath(id string, number int64) string {
	return p.revisionsPath(id) + "/" + strconv.FormatInt(number, 10)
}
func (p apiProject) restorePath(id string, number int64) string {
	return p.revisionPath(id, number) + "/restore"
}

// revisionLabel names a revision: "Revision 3".
func revisionLabel(number int64) string { return "Revision " + strconv.FormatInt(number, 10) }

// sourceLabel says how a revision came: saved, or restored from another,
// which restoredPath links to.
func (r apiRevision) sourceLabel() string {
	switch {
	case r.Source == "restore" && r.RestoredFrom != nil:
		return "Restored from " + strings.ToLower(revisionLabel(*r.RestoredFrom))
	case r.Git != nil, r.Source == "git":
		return "Git"
	}
	return "Saved"
}

// stackReport is what a validation found besides the problems: the file's
// services, images and variables.
type stackReport struct {
	services, images []string
	variables        []apiVariableReference
	missing          []string
}

// variableNames returns the names of the variables that the file
// references, each once, in its order.
func (r stackReport) variableNames() []string {
	var names []string
	for _, v := range r.variables {
		if !slices.Contains(names, v.Name) {
			names = append(names, v.Name)
		}
	}
	return names
}

// stackValidationNotice returns the notice of a validation of a Compose
// file, which says what it found.
func stackValidationNotice(val apiStackValidation) alert {
	switch {
	case !val.Valid:
		found := count(len(val.Errors), "error")
		if len(val.Warnings) > 0 {
			found += " and " + count(len(val.Warnings), "warning")
		}
		return alert{
			kind: noticeError, title: "Compose file invalid.",
			message: "It has " + found + ", listed below. It can't be saved until its errors are fixed. Nothing was saved.",
		}
	case len(val.Warnings) > 0:
		return alert{
			kind: noticeWarning, title: "Compose file valid, with warnings.",
			message: "It has " + count(len(val.Warnings), "warning") + ", listed below. It can be saved. Nothing was saved.",
		}
	}
	return alert{kind: noticeSuccess, title: "Compose file valid.", message: "It has no errors or warnings. Nothing was saved."}
}

// stackForm is the form of a stack's Compose file: Create stack's, which
// has the stack's name and description too, and a stack's page's, which
// saves a new revision, from its base. Its Validate posts it to
// validateStackPath, which answers it again, with the report above it.
type stackForm struct {
	action, validate string
	// stackID is the ID of the stack whose page has the form, or "" on
	// Create stack's; stackName is its name, which validation checks.
	stackID, stackName string
	// baseRevision is the revision that the form's content started from,
	// which a save sends, so that the API refuses it if another came
	// since; 0 on Create stack's.
	baseRevision int64
	// name and description are Create stack's; revision describes the
	// revision that a save adds.
	name, description, revision, content formField
	notice                               *alert
	problems                             *playbookProblems
	report                               *stackReport
	// compare is the path of the page of compareFrom, the revision that
	// the content started from, which compares it with the latest, after
	// a 409 revision_conflict, or "".
	compare     string
	compareFrom int64
}

// document names the form's stack for its code editor: its ID, or new.
func (f stackForm) document() string {
	if f.stackID == "" {
		return "new"
	}
	return f.stackID
}

// problemsID returns the id of the list of the problems of the form's
// content, or "" when the page lists none.
func (f stackForm) problemsID() string {
	if f.problems == nil {
		return ""
	}
	return contentProblemsID
}

// stackContentField is the field of a Compose file, with content.
func stackContentField(content string) formField {
	return formField{
		id: "content", name: "content", label: "Compose file", value: content, autocomplete: "off", code: true, rows: 20,
		hint: "A Compose file, as docker stack deploy takes one, of up to 256 KiB: each service with an image, which the " +
			"workers pull. It isn't encrypted: reference variables, the project's or the platform's, as ${NAME}, and secrets with " +
			"secrets: {key: {environment: NAME}}.",
	}
}

// revisionField is the field that describes a revision.
func revisionField(value string) formField {
	return formField{
		id: "revision_description", name: "revision_description", label: "What this revision changes", kind: "text",
		value: value, hint: "Optional.",
	}
}

// newStackForm returns Create stack's form of proj, for v, with what was
// posted.
func newStackForm(v *viewer, proj apiProject, name, description, revision, content string) stackForm {
	pf := newProjectForm(name, description)
	f := stackForm{
		action: proj.stacksPath(), name: pf.name, description: pf.description, revision: revisionField(revision),
		content: stackContentField(content), stackName: name,
	}
	f.name.hint = "1 to 24 lower-case letters, digits and hyphens, starting and ending with a letter or a digit. " +
		"It's the stack's namespace in the cluster, and never changes."
	f.name.verbatim = true
	f.revision.hint = "Optional. Revision 1's description."
	if v.perms.canInProject("stacks.read") {
		f.validate = proj.validateStackPath()
	}
	return f
}

// newRevisionForm returns the form of st's page that saves a new revision,
// for v, from st's latest revision, with content.
func newRevisionForm(v *viewer, proj apiProject, st apiStackDetail, revision, content string) stackForm {
	f := stackForm{
		action: proj.stackPath(st.ID), stackID: st.ID, stackName: st.Name, baseRevision: st.LatestRevision.Number,
		revision: revisionField(revision), content: stackContentField(content),
	}
	if v.perms.canInProject("stacks.read") {
		f.validate = proj.validateStackPath()
	}
	return f
}

// stackFailed sets the notice above f, whose post failed with err, titled
// title, and returns the status to answer with: the errors of the content,
// a 422 stack_invalid, listed at their positions; those of the fields,
// and a name that's taken, under them; a stack that git manages says so
// (GIT-03); and any other error formFailed's notice.
func (s *server) stackFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *stackForm) int {
	if pp, ok := invalidProblemsOf(err, "stack_invalid"); ok {
		f.problems = pp
		f.notice = &alert{
			kind: noticeError, title: title,
			message: "The Compose file has " + count(len(pp.errors), "error") + ", listed below: fix them and try again.",
		}
		return http.StatusUnprocessableEntity
	}
	if n := f.placeErrors(err); n > 0 {
		f.notice = &alert{kind: noticeError, title: title, message: fixBelow(n)}
		return statusOf(err)
	}
	if notice, ok := managedByGit(err, title); ok {
		f.notice = notice
		return http.StatusConflict
	}
	var status int
	f.notice, status = s.formFailed(w, r, err, title)
	return status
}

// placeErrors puts the errors of err, the API's 422 validation_failed, or
// its 409 stack_name_taken, under f's fields, and returns how many fields
// have one: 0, changing nothing, should one be of a field that f hasn't.
// The API's description is the stack's on Create stack's form, and the
// revision's on a stack's.
func (f *stackForm) placeErrors(err error) int {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" && e.code != "stack_name_taken" {
		return 0
	}
	lone := *e
	lone.code = "validation_failed"
	errs, others, ok := validationErrors(&lone)
	if !ok || len(others) > 0 || len(errs) == 0 {
		return 0
	}
	fields := map[string]*formField{"content": &f.content, "revision_description": &f.revision}
	if f.stackID == "" {
		fields["name"], fields["description"] = &f.name, &f.description
	} else {
		fields["description"] = &f.revision
	}
	for name := range errs {
		if fields[name] == nil {
			return 0
		}
	}
	for name, msg := range errs {
		fld := fields[name]
		fld.err = fieldError(fld.label, msg)
		if name == "content" && strings.HasPrefix(msg, "is longer than ") {
			fld.err = stackContentTooLong
		}
	}
	return len(errs)
}

// readStackForm reads the form of r, a post of a stack's form, whose body
// it caps at maxStackPostBytes, with the line breaks of its texts as LF.
func readStackForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	form, ok := readFormMax(w, r, maxStackPostBytes)
	if !ok {
		return nil, false
	}
	for _, name := range []string{"description", "content"} {
		if form.Has(name) {
			form.Set(name, lineFeeds(form.Get(name)))
		}
	}
	return form, true
}

// stackListView is the list of a project's stacks: a page of them.
type stackListView struct {
	project      apiProject
	stacks       []apiStack
	cursor, next string
	canCreate    bool
}

func (v stackListView) pagePath(cursor string) string {
	if cursor == "" {
		return v.project.stacksPath()
	}
	return v.project.stacksPath() + "?" + url.Values{"cursor": {cursor}}.Encode()
}

// stackList serves GET /projects/{id}/stacks: a page of the project's
// stacks, each with its latest revision, and Create stack for those who
// may.
func (s *server) stackList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.read") {
		s.notAllowed(w, r, v, stacksNotAllowed)
		return
	}
	lv := stackListView{project: proj, cursor: r.URL.Query().Get("cursor"), canCreate: v.perms.canInProject("stacks.create")}
	page, err := v.api.stacks(proj.ID, lv.cursor)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.stacks = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, http.StatusOK, stackListPage(s.newPage(r, v, "Stacks"), lv))
}

// newStackView is Create stack's form, in its project.
type newStackView struct {
	project apiProject
	form    stackForm
}

// renderNewStack renders Create stack's form, with status, at its own path
// for the theme switch, whichever path it answers.
func (s *server) renderNewStack(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newStackView) {
	p := s.newPage(r, v, "Create stack")
	p.path = nv.project.newStackPath()
	s.render(w, r, status, newStackPage(p, nv))
}

// newStack serves GET /projects/{id}/stacks/new: the form that creates a
// stack, with its first revision.
func (s *server) newStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.create") {
		s.notAllowed(w, r, v, createStackNotAllowed)
		return
	}
	s.renderNewStack(w, r, v, http.StatusOK, newStackView{project: proj, form: newStackForm(v, proj, "", "", "", "")})
}

// createStack serves POST /projects/{id}/stacks: it creates the stack, and
// goes to its page; a post that fails answers the form again, with what
// the API found.
func (s *server) createStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readStackForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("stacks.create") {
		s.notAllowed(w, r, v, createStackNotAllowed)
		return
	}
	f := newStackForm(v, proj, form.Get("name"), form.Get("description"), form.Get("revision_description"), form.Get("content"))
	st, err := v.api.createStack(proj.ID, createStackRequest{
		Name: f.name.value, Description: f.description.value, Content: f.content.value, RevisionDescription: f.revision.value,
	})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Stack created.", message: "Its Compose file is revision 1."})
		http.Redirect(w, r, proj.stackPath(st.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and stackPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.stackFailed(w, r, err, "Stack not created.", &f)
	s.renderNewStack(w, r, v, status, newStackView{project: proj, form: f})
}

// stackView is a stack's page: what it is; its latest deployment, for
// those who may read them, and the form that deploys it, for those who may
// deploy; its description's form and the form that saves a new revision,
// for those who may change it, or its Compose file, read-only; and the
// ways to remove it from the cluster, and to delete it, for those who may.
type stackView struct {
	project apiProject
	stack   apiStackDetail
	// details is the description's field, and detailsNotice what its post
	// failed with; nil without stacks.update.
	details       *formField
	detailsNotice *alert
	form          *stackForm
	// canReadDeployments links the stack's deployments, and latest is the
	// latest of them, or nil for none.
	canReadDeployments bool
	latest             *apiDeployment
	// deploy is the form that deploys the stack, or nil without
	// deployments.create.
	deploy *deployForm
	// restore is Restore revision M and deploy, which takes the deploy's
	// form's place after a failed deploy of the latest revision (#254), or
	// nil.
	restore   *restoreOffer
	canRemove bool
	canDelete bool
	// canMonitor links the stack's services in the cluster.
	canMonitor bool
	// git is where git keeps the stack (GIT-03), or nil. While git manages
	// it, Detach takes the place of its forms and of Delete stack.
	git *gitSourceView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// managed reports whether git manages the stack, whose page then has no
// form that changes its definition.
func (v stackView) managed() bool { return v.stack.ManagedByGit }

// contentField is the Compose file, read-only, for those who may not
// change it.
func (v stackView) contentField() formField {
	f := stackContentField(v.stack.Content)
	f.readonly, f.hint, f.label = true, "", revisionLabel(v.stack.LatestRevision.Number)+", read-only"
	return f
}

// recentDeployments is how many of a stack's latest deployments its page
// looks through for its latest deploy or removal, past its refreshes.
const recentDeployments = 20

// stackPageView returns st's page, for v, with its latest deployment, if v
// may read them: should the API fail to list them, the page goes without.
func (s *server) stackPageView(v *viewer, proj apiProject, st apiStackDetail) stackView {
	sv := newStackPageView(v, proj, st)
	if !sv.canReadDeployments {
		return sv
	}
	page, err := v.api.deployments(proj.ID, st.ID, deploymentFilter{}, recentDeployments)
	if err != nil {
		s.log.Warn("can't get the latest deployment of a stack", "error", err.Error())
		return sv
	}
	if len(page.Items) > 0 {
		sv.latest = &page.Items[0]
	}
	// A refresh (DEP-07) or a restart (DEP-12) leaves the deployed revision
	// as it was: whether the latest revision is deployed is the latest
	// deploy's or removal's.
	if i := slices.IndexFunc(page.Items, func(d apiDeployment) bool { return !d.oneTarget() }); i >= 0 && sv.deploy != nil {
		l := page.Items[i]
		sv.deploy.redeploy = !l.isRemove() && l.RevisionNumber != nil && *l.RevisionNumber == st.LatestRevision.Number
	}
	if sv.deploy != nil && v.perms.canInProject("stacks.update") && failedLatestDeploy(sv.latest, st) {
		sv.restore = s.suggestedRestore(v, proj, st)
	}
	return sv
}

// restoreOffer is a stack's page's Restore revision M and deploy (#254):
// after its latest revision, failed, failed to deploy, the restore of last,
// the last revision that deployed, which saves last's Compose file as the
// latest revision and deploys it, as the project's inventory suggests, with
// the key that makes its post save one revision and start one deployment,
// however often it's sent.
type restoreOffer struct {
	failed, last int64
	key          string
}

// what says which revision failed to deploy, and which is the last that
// deployed, in the inventory's words.
func (o restoreOffer) what() string {
	return revisionLabel(o.failed) + " failed to deploy; " + strings.ToLower(revisionLabel(o.last)) + " is the last that deployed."
}

// failedLatestDeploy reports whether a stack's latest deployment, latest,
// is a deploy of its latest revision that failed, as the inventory's
// restore after a failed deploy needs (#243). It's only whether the page
// asks the inventory, which makes its answer for each call, and reads the
// cluster: the inventory decides whether, and which, restore it suggests.
func failedLatestDeploy(latest *apiDeployment, st apiStackDetail) bool {
	return latest != nil && latest.Action == actionDeploy && latest.Status == runFailed && latest.RevisionNumber != nil &&
		*latest.RevisionNumber == st.LatestRevision.Number
}

// suggestedRestore returns the stack's page's Restore revision M and deploy
// for v, when the project's inventory, in its deployment_failed of the
// stack, suggests restoring revision M, the last that deployed, after a
// failed deploy of the latest revision: its command, labctl revision
// restore <stack> <M> --deploy --follow, names M, as labctl takes the
// restore from it too (#243). The inventory makes the rules: no restore when
// M has job services, which a deploy runs again, or when M is the revision
// that failed, and none once a revision is saved after the failed one. It's
// nil when the inventory suggests none, and when it can't be read: the page
// then offers the deploy, as before.
func (s *server) suggestedRestore(v *viewer, proj apiProject, st apiStackDetail) *restoreOffer {
	items, err := v.api.attention(proj.ID)
	if err != nil {
		s.log.Warn("can't get the inventory's restore of a stack", "error", err.Error())
		return nil
	}
	prefix := "labctl revision restore " + st.Name + " "
	for _, it := range items {
		if it.Code != "deployment_failed" || it.Resource == nil || it.Resource.Type != "stack" || it.Resource.ID != st.ID ||
			it.Command == nil {
			continue
		}
		rest, ok := strings.CutPrefix(*it.Command, prefix)
		if !ok {
			return nil
		}
		number, _, _ := strings.Cut(rest, " ")
		last, err := strconv.ParseInt(number, 10, 64)
		if err != nil || last < 1 || last >= st.LatestRevision.Number {
			return nil
		}
		return &restoreOffer{failed: st.LatestRevision.Number, last: last, key: newIdempotencyKey()}
	}
	return nil
}

// newStackPageView returns st's page, for v, without its latest
// deployment.
func newStackPageView(v *viewer, proj apiProject, st apiStackDetail) stackView {
	sv := stackView{
		project: proj, stack: st, canDelete: v.perms.canInProject("stacks.delete"),
		canRemove: v.perms.canInProject("stacks.undeploy"), canReadDeployments: v.perms.canInProject("deployments.read"),
		canMonitor: v.perms.canInProject("monitoring.read"),
	}
	if v.perms.canInProject("deployments.create") {
		sv.deploy = &deployForm{key: newIdempotencyKey(), expected: st.LatestRevision.Number}
	}
	base := ""
	if v.perms.canInProject("stacks.update") {
		d := formField{
			id: "description", name: "description", label: "Description", value: st.Description,
			hint: "Optional. Up to 10,000 characters.",
		}
		sv.details = &d
		f := newRevisionForm(v, proj, st, "", st.Content)
		sv.form = &f
		base = proj.stackPath(st.ID)
	}
	sv.git = newGitSourceView("stack", st.Git, st.ManagedByGit, st.MissingFromGit, base)
	if st.ManagedByGit {
		// The API refuses its deletion (GIT-03).
		sv.canDelete = false
	}
	return sv
}

// loadStack returns proj's stack whose ID the path has. Should the API
// fail, as for one that doesn't exist, it answers with failPage, and ok
// is false.
func (s *server) loadStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, id string) (apiStackDetail, bool) {
	st, err := v.api.stack(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return apiStackDetail{}, false
	}
	return st, true
}

// renderStack renders sv, a stack's page, with status, at its own path.
func (s *server) renderStack(w http.ResponseWriter, r *http.Request, v *viewer, status int, sv stackView) {
	if sv.git != nil {
		sv.git.forge = s.playbookForge(v, sv.git.git, bindingTarget{projectID: sv.project.ID})
		if sv.managed() {
			// The page has no forms: a post of one that was out of date
			// says why in the Git section.
			var formFailed *alert
			if sv.form != nil {
				formFailed = sv.form.notice
			}
			sv.git.failed = cmp.Or(sv.detailsNotice, formFailed, sv.git.failed)
		}
	}
	sv.notes = projectNotesAbout(v, "stack", sv.stack.ID, "this stack", sv.stack.Notes)
	p := s.newPage(r, v, sv.stack.Name)
	p.path = sv.project.stackPath(sv.stack.ID)
	s.render(w, r, status, stackPage(p, sv))
}

// showStack serves GET /projects/{id}/stacks/{stack_id}: the stack, with
// its latest revision's Compose file.
func (s *server) showStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.read") {
		s.notAllowed(w, r, v, stacksNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	s.renderStack(w, r, v, http.StatusOK, s.stackPageView(v, proj, st))
}

// updateStack serves POST /projects/{id}/stacks/{stack_id}, which the
// stack's page's two forms post: the one with content saves a new
// revision, from its base_revision; the other the description.
func (s *server) updateStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readStackForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("stacks.update") {
		s.notAllowed(w, r, v, updateStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	if form.Has("content") {
		s.saveRevision(w, r, v, proj, st, form)
		return
	}
	sv := s.stackPageView(v, proj, st)
	err := v.api.updateStack(proj.ID, st.ID, form.Get("description"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Description saved."})
		http.Redirect(w, r, proj.stackPath(st.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and stackPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	sv.details.value = form.Get("description")
	status := http.StatusConflict
	if notice, managed := managedByGit(err, "Description not saved."); managed {
		sv.detailsNotice = notice
	} else {
		sv.detailsNotice, status = s.formFailed(w, r, err, "Description not saved.", sv.details)
	}
	s.renderStack(w, r, v, status, sv)
}

// saveRevision saves the Compose file of form as a new revision of st,
// from the form's base_revision, and goes back to the stack's page. A 409
// revision_conflict, another revision saved since, keeps what was posted,
// links to the comparison of the base with the latest, and takes the
// latest as the base, so that saving again saves it over it; a 409
// revision_unchanged says that nothing changed.
func (s *server) saveRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, st apiStackDetail, form url.Values) {
	base, _ := strconv.ParseInt(form.Get("base_revision"), 10, 64)
	sv := s.stackPageView(v, proj, st)
	f := sv.form
	f.content.value, f.revision.value, f.baseRevision = form.Get("content"), form.Get("revision_description"), base
	rev, err := v.api.createRevision(proj.ID, st.ID, createRevisionRequest{
		BaseRevision: base, Content: f.content.value, Description: f.revision.value,
	})
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: revisionLabel(rev.Number) + " saved."})
		http.Redirect(w, r, proj.stackPath(st.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and stackPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "revision_conflict"):
		latest := st.LatestRevision.Number
		f.notice = &alert{
			kind: noticeWarning, title: "Revision not saved: another was saved first.",
			message: revisionLabel(latest) + " is the latest now, and yours started from " + strings.ToLower(revisionLabel(base)) +
				". Your Compose file is still below. Compare the two, then save again to save yours over " +
				strings.ToLower(revisionLabel(latest)) + ".",
		}
		f.compare, f.compareFrom, f.baseRevision = proj.revisionPath(st.ID, base), base, latest
	case hasCode(err, "revision_unchanged"):
		f.notice = &alert{
			kind: noticeInfo, title: "Nothing changed.",
			message: "The Compose file is the latest revision's, so no revision was saved.",
		}
	default:
		status = s.stackFailed(w, r, err, "Revision not saved.", f)
	}
	s.renderStack(w, r, v, status, sv)
}

// validateStack serves POST /projects/{id}/stacks/validate, which the
// stacks' forms' Validate posts: it validates the Compose file, saves
// nothing, and answers the form again, with the report above it. Create
// stack's form posts no stack_id; a stack's form posts its stack's.
func (s *server) validateStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readStackForm(w, r)
	if !ok {
		return
	}
	id := form.Get("stack_id")
	switch {
	case !v.perms.canInProject("stacks.read"):
		s.notAllowed(w, r, v, stacksNotAllowed)
		return
	case id == "" && !v.perms.canInProject("stacks.create"):
		s.notAllowed(w, r, v, createStackNotAllowed)
		return
	case id != "" && !v.perms.canInProject("stacks.update"):
		s.notAllowed(w, r, v, updateStackNotAllowed)
		return
	}
	var (
		sv stackView
		f  *stackForm
	)
	if id == "" {
		nf := newStackForm(v, proj, form.Get("name"), form.Get("description"), form.Get("revision_description"), form.Get("content"))
		f = &nf
	} else {
		st, ok := s.loadStack(w, r, v, proj, id)
		if !ok {
			return
		}
		sv = s.stackPageView(v, proj, st)
		f = sv.form
		f.content.value, f.revision.value = form.Get("content"), form.Get("revision_description")
		if base, err := strconv.ParseInt(form.Get("base_revision"), 10, 64); err == nil {
			f.baseRevision = base
		}
	}
	status := http.StatusOK
	val, err := v.api.validateStack(proj.ID, f.content.value, f.stackName)
	switch {
	case err == nil:
		notice := stackValidationNotice(val)
		f.notice = &notice
		f.problems = newProblems(v, proj, val.Errors, val.Warnings, func(message string) string {
			return missingVariable(message, val.VariablesMissing)
		})
		f.report = &stackReport{services: val.Services, images: val.Images, variables: val.VariablesReferenced, missing: val.VariablesMissing}
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		status = s.stackFailed(w, r, err, "Compose file not validated.", f)
	}
	if id == "" {
		s.renderNewStack(w, r, v, status, newStackView{project: proj, form: *f})
		return
	}
	s.renderStack(w, r, v, status, sv)
}

// revisionListView is a page of a stack's revisions, newest first.
type revisionListView struct {
	project      apiProject
	stack        apiStackDetail
	revisions    []apiRevision
	cursor, next string
}

func (v revisionListView) pagePath(cursor string) string {
	path := v.project.revisionsPath(v.stack.ID)
	if cursor == "" {
		return path
	}
	return path + "?" + url.Values{"cursor": {cursor}}.Encode()
}

// revisionList serves GET /projects/{id}/stacks/{stack_id}/revisions: a
// page of the stack's revisions, newest first.
func (s *server) revisionList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.read") {
		s.notAllowed(w, r, v, stacksNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	lv := revisionListView{project: proj, stack: st, cursor: r.URL.Query().Get("cursor")}
	page, err := v.api.revisions(proj.ID, st.ID, lv.cursor)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.revisions = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, http.StatusOK, revisionListPage(s.newPage(r, v, "Revisions of "+st.Name), lv))
}

// revisionView is a revision's page: the revision, read-only, compared
// with the stack's latest, and the form that restores it, for those who
// may, unless it's the latest, which deploys it too, for those who may
// deploy.
type revisionView struct {
	project  apiProject
	stack    apiStackDetail
	revision apiRevision
	diff     []diffHunk
	// restore is the restore's description field, or nil for none, and
	// key the key that makes its post save one revision, however often
	// it's sent.
	restore   *formField
	key       string
	canDeploy bool
	notice    *alert
	// deployFailed is what a restore that deploys failed with.
	deployFailed deployFailure
}

// isLatest reports whether the revision is the stack's latest.
func (v revisionView) isLatest() bool { return v.revision.Number == v.stack.LatestRevision.Number }

// contentField is the revision's Compose file, read-only.
func (v revisionView) contentField() formField {
	f := stackContentField(v.revision.Content)
	f.readonly, f.hint, f.label = true, "", revisionLabel(v.revision.Number)+", read-only"
	return f
}

// loadRevision returns the revision view of the stack and revision that
// the path names, for v. Should the API fail, it answers with failPage,
// or the 404 page for a number that isn't one, and ok is false.
func (s *server) loadRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (revisionView, bool) {
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || number < 1 {
		s.notFound(w, r, v)
		return revisionView{}, false
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return revisionView{}, false
	}
	rev, err := v.api.revision(proj.ID, st.ID, number)
	if err != nil {
		s.failPage(w, r, v, err)
		return revisionView{}, false
	}
	rv := revisionView{project: proj, stack: st, revision: rev}
	if !rv.isLatest() {
		rv.diff = lineDiff(rev.Content, st.Content)
		if v.perms.canInProject("stacks.update") {
			rv.restore = &formField{
				id: "description", name: "description", label: "What the restore is for", kind: "text",
				hint: "Optional. The new revision's description.",
			}
			rv.key = newIdempotencyKey()
			rv.canDeploy = v.perms.canInProject("deployments.create")
		}
	}
	return rv, true
}

// renderRevision renders rv, a revision's page, with status.
func (s *server) renderRevision(w http.ResponseWriter, r *http.Request, v *viewer, status int, rv revisionView) {
	p := s.newPage(r, v, revisionLabel(rv.revision.Number)+" of "+rv.stack.Name)
	p.path = rv.project.revisionPath(rv.stack.ID, rv.revision.Number)
	s.render(w, r, status, revisionPage(p, rv))
}

// showRevision serves GET /projects/{id}/stacks/{stack_id}/revisions/{number}:
// the revision's Compose file, read-only, and how it differs from the
// latest's.
func (s *server) showRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.read") {
		s.notAllowed(w, r, v, stacksNotAllowed)
		return
	}
	rv, ok := s.loadRevision(w, r, v, proj)
	if !ok {
		return
	}
	s.renderRevision(w, r, v, http.StatusOK, rv)
}

// restoreRevision serves POST …/stacks/{stack_id}/revisions/{number}/restore:
// it saves a new revision with the revision's Compose file, once, with the
// form's idempotency key, and goes to the stack's page; or, with deploy,
// saves it and deploys it, both or neither, and goes to the deployment's
// page. Restoring the latest's content is a 409 revision_unchanged, which
// the revision's page says, as it does why a deploy was refused.
func (s *server) restoreRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	deploy := form.Get("deploy") == "true"
	switch {
	case !v.perms.canInProject("stacks.update"):
		s.notAllowed(w, r, v, updateStackNotAllowed)
		return
	case deploy && !v.perms.canInProject("deployments.create"):
		s.notAllowed(w, r, v, deployNotAllowed)
		return
	}
	rv, ok := s.loadRevision(w, r, v, proj)
	if !ok {
		return
	}
	if key := form.Get("idempotency_key"); key != "" {
		rv.key = key
	}
	rev, d, err := v.api.restoreRevision(proj.ID, rv.stack.ID, rv.revision.Number, rv.key, form.Get("description"), deploy)
	switch {
	case err == nil && d != nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: revisionLabel(rv.revision.Number) + " restored, and deploying.",
			message: "Its Compose file is " + strings.ToLower(revisionLabel(rev.Number)) + " now, which this deployment applies.",
		})
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: revisionLabel(rv.revision.Number) + " restored.",
			message: "Its Compose file is " + strings.ToLower(revisionLabel(rev.Number)) + " now.",
		})
		http.Redirect(w, r, proj.stackPath(rv.stack.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and stackPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "revision_unchanged"):
		rv.notice = &alert{kind: noticeInfo, title: "Nothing restored.", message: "Its Compose file is the latest revision's already."}
		s.renderRevision(w, r, v, http.StatusConflict, rv)
		return
	case deploy && !hasCode(err, "validation_failed"):
		var status int
		if rv.restore != nil {
			rv.restore.value = form.Get("description")
		}
		rv.deployFailed, status = s.deployFailed(w, r, v, proj, rv.stack.ID, 0, err, "Not restored, and not deployed.")
		s.renderRevision(w, r, v, status, rv)
		return
	}
	var (
		status int
		fields []*formField
	)
	if rv.restore != nil {
		rv.restore.value = form.Get("description")
		fields = append(fields, rv.restore)
	}
	rv.notice, status = s.formFailed(w, r, err, "Revision not restored.", fields...)
	s.renderRevision(w, r, v, status, rv)
}

// deleteStackView is the form that deletes a stack, and what its post
// failed with, with the path of the form that removes the stack from the
// cluster, if the viewer may, when it may be in it.
type deleteStackView struct {
	project apiProject
	stack   apiStackDetail
	failed  *alert
	remove  string
}

// deleteStackForm serves GET /projects/{id}/stacks/{stack_id}/delete: the
// form that deletes the stack.
func (s *server) deleteStackForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("stacks.delete") {
		s.notAllowed(w, r, v, deleteStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteStackPage(s.newPage(r, v, "Delete stack"), deleteStackView{project: proj, stack: st}))
}

// deleteStack serves POST /projects/{id}/stacks/{stack_id}/delete: it
// deletes the stack's definition, and goes to the list. A stack that may
// be in the cluster, or whose deployment is under way, says to remove it
// from the cluster first: deleting never touches the cluster.
func (s *server) deleteStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("stacks.delete") {
		s.notAllowed(w, r, v, deleteStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	err := v.api.deleteStack(proj.ID, st.ID)
	dv := deleteStackView{project: proj, stack: st}
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Stack deleted."})
		http.Redirect(w, r, proj.stacksPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "stack_deployed"):
		dv.failed = &alert{
			kind: noticeError, title: "Stack not deleted.",
			message: "It may be in the cluster: remove it from the cluster first. Deleting a stack never touches the cluster.",
		}
		if v.perms.canInProject("stacks.undeploy") {
			dv.remove = proj.removeStackPath(st.ID)
		}
	case hasCode(err, "deployment_in_progress"):
		dv.failed = &alert{
			kind: noticeError, title: "Stack not deleted.",
			message: "A deployment of it is queued or running: wait for it to end, then remove the stack from the cluster first.",
		}
	case hasCode(err, "managed_by_git"):
		dv.failed, _ = managedByGit(err, "Stack not deleted.")
	default:
		dv.failed, status = s.formFailed(w, r, err, "Stack not deleted.")
	}
	s.render(w, r, status, deleteStackPage(s.newPage(r, v, "Delete stack"), dv))
}
