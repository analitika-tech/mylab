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

// The 403 pages' messages of the resources' pages, by the permission that
// each takes.
const (
	resourcesNotAllowed        = "Seeing resources requires the permission resources.read."
	createResourceNotAllowed   = "Creating resources requires the permission resources.create."
	updateResourceNotAllowed   = "Changing resources requires the permission resources.update."
	deleteResourceNotAllowed   = "Deleting resources requires the permission resources.delete."
	deployResourceNotAllowed   = "Deploying resources, and previewing a deploy, requires the permission deployments.create."
	undeployResourceNotAllowed = "Removing resources from the cluster requires the permission resources.undeploy."
)

// maxResourcePostBytes caps the body of a resource's form's post. The API
// takes a file of 1 MiB, which a browser posts as up to 6 times as much,
// should it be all line breaks, each a CRLF, percent-encoded.
const maxResourcePostBytes = 8 << 20

// resourceContentTooLong is the content's error for a file over the API's
// 1 MiB.
const resourceContentTooLong = "File must be at most 1 MiB (1,048,576 bytes)."

// apiResource is a resource of a Kubernetes project (K8S-05), as the API
// lists it, without its content: a named YAML file of Kubernetes objects.
type apiResource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Namespace is the default namespace of its objects that name none, or
	// "" for none.
	Namespace      string         `json:"namespace"`
	LatestRevision apiRevisionRef `json:"latest_revision"`
	// ManagedByGit is a resource that git manages (GIT-03), which changes
	// only with its file, MissingFromGit one whose file is gone, and Git
	// where git keeps it, or nil.
	ManagedByGit   bool          `json:"managed_by_git"`
	MissingFromGit bool          `json:"missing_from_git"`
	Git            *apiGitSource `json:"git"`
	UpdatedAt      time.Time     `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiResourceDetail is a resource with its latest revision's content and
// objects.
type apiResourceDetail struct {
	apiResource
	Content string              `json:"content"`
	Objects []apiResourceObject `json:"objects"`
}

// apiResourceObject is an object of a resource's file, or one that the
// cluster keeps though the latest revision no longer has it: a missing CRD
// (K8S-14). A cluster-scoped object has no namespace.
type apiResourceObject struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Missing   bool   `json:"missing"`
}

// ref names the object: Kind namespace/name, or Kind name for a
// cluster-scoped one.
func (o apiResourceObject) ref() string {
	if o.Namespace == "" {
		return o.Kind + " " + o.Name
	}
	return o.Kind + " " + o.Namespace + "/" + o.Name
}

// apiVersion is the object's API version, as its file writes it: apps/v1,
// or v1 for the core group.
func (o apiResourceObject) apiVersion() string {
	if o.Group == "" {
		return o.Version
	}
	return o.Group + "/" + o.Version
}

// apiResourceVariable is a variable that a resource's file references:
// whether every reference is in a Secret's stringData, and whether deploying
// needs it.
type apiResourceVariable struct {
	Name     string `json:"name"`
	InSecret bool   `json:"in_secret"`
	Required bool   `json:"required"`
}

// apiResourceValidation is the API's report of a resource's file.
type apiResourceValidation struct {
	Valid               bool                  `json:"valid"`
	Errors              []apiPlaybookProblem  `json:"errors"`
	Warnings            []apiPlaybookProblem  `json:"warnings"`
	Objects             []apiResourceObject   `json:"objects"`
	VariablesReferenced []apiResourceVariable `json:"variables_referenced"`
	VariablesMissing    []string              `json:"variables_missing"`
}

// apiObjectRef is an object that a preview names: one that a deploy would
// prune, or a PVC that it keeps.
type apiObjectRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// label names the object: "Deployment shop/whoami".
func (o apiObjectRef) label() string { return o.Kind + " " + o.Namespace + "/" + o.Name }

// apiPreviewObject is what a deploy would do to an object of the file:
// create it, change it, with the fields that would change, or a Secret's
// keys whose values would, leave it as it is, or fail, with why.
type apiPreviewObject struct {
	apiObjectRef
	Action  string             `json:"action"`
	Changes []apiPreviewChange `json:"changes"`
	Keys    []string           `json:"keys"`
	Error   *string            `json:"error"`
	// Warnings are what the API server warned of as it dry-ran the
	// object, such as Pod Security's refusal of its pods (K8S-11).
	Warnings []string `json:"warnings"`
}

// apiPreviewChange is a field that a deploy would change, its values as
// JSON: Before "" for one that it adds, and After "" for one that it
// removes.
type apiPreviewChange struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// apiResourcePreview is K8S-06's preview of a deploy of a revision: what
// it would do to each object, what it would prune, and the PVCs that it
// would keep, with the file's warnings, as a worker observed the cluster.
type apiResourcePreview struct {
	RevisionNumber *int64               `json:"revision_number"`
	ObservedAt     time.Time            `json:"observed_at"`
	Objects        []apiPreviewObject   `json:"objects"`
	Pruned         []apiObjectRef       `json:"pruned"`
	Kept           []apiObjectRef       `json:"kept"`
	Warnings       []apiPlaybookProblem `json:"warnings"`
}

// The actions of a preview's object.
const (
	previewCreated   = "created"
	previewChanged   = "changed"
	previewUnchanged = "unchanged"
	previewFailed    = "failed"
)

// statusOf returns how the object's action shows: Created, Changed,
// Unchanged, or Fails.
func (o apiPreviewObject) statusOf() (status, string) {
	switch o.Action {
	case previewCreated:
		return statusPending, "Created"
	case previewChanged:
		return statusWarning, "Changed"
	case previewUnchanged:
		return statusInactive, "Unchanged"
	case previewFailed:
		return statusFailed, "Fails"
	}
	return statusInactive, o.Action
}

// failure is why a deploy of the object would fail, or "".
func (o apiPreviewObject) failure() string {
	if o.Error == nil {
		return ""
	}
	return *o.Error
}

// createResourceRequest is the body of POST /projects/{id}/resources.
type createResourceRequest struct {
	Name                string `json:"name"`
	Description         string `json:"description"`
	Namespace           string `json:"namespace,omitempty"`
	Content             string `json:"content"`
	RevisionDescription string `json:"revision_description,omitempty"`
}

// resourcesAPIPath returns the path, in the API, of the project's
// resources, resourceAPIPath that of its resource with id, and
// resourceRevisionAPIPath that of the resource's revision with number.
func resourcesAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/resources"
}

func resourceAPIPath(projectID, id string) string {
	return resourcesAPIPath(projectID) + "/" + url.PathEscape(id)
}

func resourceRevisionAPIPath(projectID, id string, number int64) string {
	return resourceAPIPath(projectID, id) + "/revisions/" + strconv.FormatInt(number, 10)
}

func (c *apiClient) resources(projectID, cursor string) (apiPage[apiResource], error) {
	var page apiPage[apiResource]
	err := c.call(http.MethodGet, resourcesAPIPath(projectID)+pageQuery(cursor), nil, &page)
	return page, err
}

func (c *apiClient) resource(projectID, id string) (apiResourceDetail, error) {
	var res apiResourceDetail
	err := c.call(http.MethodGet, resourceAPIPath(projectID, id), nil, &res)
	return res, err
}

func (c *apiClient) createResource(projectID string, in createResourceRequest) (apiResourceDetail, error) {
	var res apiResourceDetail
	err := c.call(http.MethodPost, resourcesAPIPath(projectID), in, &res)
	return res, err
}

// updateResource changes the resource's description and its default
// namespace, "" for none, which applies from its next revision.
func (c *apiClient) updateResource(projectID, id, description, namespace string) error {
	return c.call(http.MethodPatch, resourceAPIPath(projectID, id),
		map[string]string{"description": description, "namespace": namespace}, nil)
}

func (c *apiClient) deleteResource(projectID, id string) error {
	return c.call(http.MethodDelete, resourceAPIPath(projectID, id), nil, nil)
}

// validateResource validates content as a resource's file of the project,
// of the resource named name, whose own objects aren't another's, with the
// default namespace namespace, each when it isn't "".
func (c *apiClient) validateResource(projectID, content, name, namespace string) (apiResourceValidation, error) {
	in := map[string]string{"content": content}
	if name != "" {
		in["name"] = name
	}
	if namespace != "" {
		in["namespace"] = namespace
	}
	var val apiResourceValidation
	err := c.call(http.MethodPost, resourcesAPIPath(projectID)+"/validate", in, &val)
	return val, err
}

func (c *apiClient) resourceRevisions(projectID, id, cursor string) (apiPage[apiRevision], error) {
	var page apiPage[apiRevision]
	err := c.call(http.MethodGet, resourceAPIPath(projectID, id)+"/revisions"+pageQuery(cursor), nil, &page)
	return page, err
}

func (c *apiClient) resourceRevision(projectID, id string, number int64) (apiRevision, error) {
	var rev apiRevision
	err := c.call(http.MethodGet, resourceRevisionAPIPath(projectID, id, number), nil, &rev)
	return rev, err
}

func (c *apiClient) createResourceRevision(projectID, id string, in createRevisionRequest) (apiRevision, error) {
	var rev apiRevision
	err := c.call(http.MethodPost, resourceAPIPath(projectID, id)+"/revisions", in, &rev)
	return rev, err
}

// restoreResourceRevision saves a new revision of the resource with the
// content of its revision number, and returns it, with the idempotency key
// key, so that a post that's sent again saves no other. With deploy, it
// deploys the new revision too, adopting the file's cluster-scoped objects
// if adopt (K8S-14), and returns the deployment, or nil without (#253).
func (c *apiClient) restoreResourceRevision(projectID, id string, number int64, key, description string, deploy, adopt bool) (apiRevision, *apiDeployment, error) {
	in := map[string]any{}
	if description != "" {
		in["description"] = description
	}
	if deploy {
		in["deploy"] = true
		if adopt {
			in["adopt"] = true
		}
	}
	// The answer is the revision, with its deployment beside its fields.
	var out struct {
		apiRevision
		Deployment *apiDeployment `json:"deployment"`
	}
	err := c.callWith(http.MethodPost, resourceRevisionAPIPath(projectID, id, number)+"/restore",
		http.Header{"Idempotency-Key": {key}}, in, &out)
	return out.apiRevision, out.Deployment, err
}

// deployResource starts a deploy of the latest revision of the project's
// resource with id, which must be expected, with the idempotency key key.
func (c *apiClient) deployResource(projectID, id, key string, expected int64, adopt bool) (apiDeployment, error) {
	in := map[string]any{}
	if expected > 0 {
		in["expected_revision"] = expected
	}
	if adopt {
		// The file's cluster-scoped objects without myLab's labels
		// (K8S-14).
		in["adopt"] = true
	}
	var d apiDeployment
	err := c.callWith(http.MethodPost, resourceDeploymentsAPIPath(projectID, id), http.Header{"Idempotency-Key": {key}}, in, &d)
	return d, err
}

// previewResource asks what a deploy of the resource's revision number
// would do, which changes nothing.
func (c *apiClient) previewResource(projectID, id string, number int64) (apiResourcePreview, error) {
	var pv apiResourcePreview
	err := c.call(http.MethodPost, resourceAPIPath(projectID, id)+"/preview", map[string]int64{"revision": number}, &pv)
	return pv, err
}

// undeployResource starts the removal of the resource's objects from the
// cluster, confirmed by its name, its PVCs too if deleteVolumes, or
// records it without contacting the cluster, if forget, with the
// idempotency key key.
func (c *apiClient) undeployResource(projectID, id, key, confirm string, deleteVolumes, deleteCRDs, forget bool) (apiDeployment, error) {
	in := map[string]any{"confirm": confirm}
	if deleteVolumes {
		in["delete_volumes"] = true
	}
	if deleteCRDs {
		// An admin's (K8S-14).
		in["delete_crds"] = true
	}
	if forget {
		in["forget"] = true
	}
	var d apiDeployment
	err := c.callWith(http.MethodPost, resourceAPIPath(projectID, id)+"/undeploy", http.Header{"Idempotency-Key": {key}}, in, &d)
	return d, err
}

// The paths of a project's resources' pages.
func (p apiProject) resourcesPath() string        { return projectPath(p.ID) + "/resources" }
func (p apiProject) newResourcePath() string      { return p.resourcesPath() + "/new" }
func (p apiProject) validateResourcePath() string { return p.resourcesPath() + "/validate" }
func (p apiProject) resourcePath(id string) string {
	return p.resourcesPath() + "/" + url.PathEscape(id)
}
func (p apiProject) deleteResourcePath(id string) string    { return p.resourcePath(id) + "/delete" }
func (p apiProject) resourceRevisionsPath(id string) string { return p.resourcePath(id) + "/revisions" }
func (p apiProject) resourceRevisionPath(id string, number int64) string {
	return p.resourceRevisionsPath(id) + "/" + strconv.FormatInt(number, 10)
}
func (p apiProject) restoreResourcePath(id string, number int64) string {
	return p.resourceRevisionPath(id, number) + "/restore"
}
func (p apiProject) resourceDeploymentsPath(id string) string {
	return p.resourcePath(id) + "/deployments"
}
func (p apiProject) deployResourcePath(id string) string   { return p.resourcePath(id) + "/deploy" }
func (p apiProject) previewResourcePath(id string) string  { return p.resourcePath(id) + "/preview" }
func (p apiProject) undeployResourcePath(id string) string { return p.resourcePath(id) + "/undeploy" }

// resourceTarget is the deployTarget of proj's resource with id.
func resourceTarget(proj apiProject, id string) deployTarget {
	return deployTarget{
		revisionPath: func(n int64) string { return proj.resourceRevisionPath(id, n) },
		noun:         "resource", file: "file", invalid: "resource_invalid",
		unavailable: "No worker of the project with Kubernetes credentials is connected: deploying needs the worker of a " +
			"control-plane node, connected. Nothing was saved.",
		tooLarge: "The deploy's request is larger than the protocol's largest message: make the file's largest objects, " +
			"such as its ConfigMaps and Secrets, smaller.",
	}
}

// kindsOf returns the kinds of objects, each once, in their order, and
// namespacesOf their namespaces.
func kindsOf(objects []apiResourceObject) []string {
	var kinds []string
	for _, o := range objects {
		if !slices.Contains(kinds, o.Kind) {
			kinds = append(kinds, o.Kind)
		}
	}
	return kinds
}

func namespacesOf(objects []apiResourceObject) []string {
	var names []string
	for _, o := range objects {
		if !slices.Contains(names, o.Namespace) {
			names = append(names, o.Namespace)
		}
	}
	return names
}

// resourceRow is a resource of the list, with its latest revision's
// objects, or without them, should the API fail to answer them, which the
// row then says.
type resourceRow struct {
	apiResource
	objects []apiResourceObject
	loaded  bool
}

// resourceListView is the list of a project's resources: a page of them.
type resourceListView struct {
	project      apiProject
	resources    []resourceRow
	cursor, next string
	canCreate    bool
}

func (v resourceListView) pagePath(cursor string) string {
	if cursor == "" {
		return v.project.resourcesPath()
	}
	return v.project.resourcesPath() + "?" + url.Values{"cursor": {cursor}}.Encode()
}

// resourceList serves GET /projects/{id}/resources: a page of the project's
// resources, each with its latest revision and its objects' kinds and
// namespaces, which the list asks the API for each one, as the resources'
// list doesn't have them; and Create resource for those who may.
func (s *server) resourceList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.read") {
		s.notAllowed(w, r, v, resourcesNotAllowed)
		return
	}
	lv := resourceListView{project: proj, cursor: r.URL.Query().Get("cursor"), canCreate: v.perms.canInProject("resources.create")}
	page, err := v.api.resources(proj.ID, lv.cursor)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	lv.resources = make([]resourceRow, len(page.Items))
	eachAtOnce(len(page.Items), func(i int) {
		lv.resources[i].apiResource = page.Items[i]
		res, err := v.api.resource(proj.ID, page.Items[i].ID)
		if err != nil {
			s.log.Warn("can't get a resource's objects", "resource", page.Items[i].Name, "error", err.Error())
			return
		}
		lv.resources[i].objects, lv.resources[i].loaded = res.Objects, true
	})
	s.render(w, r, http.StatusOK, resourceListPage(s.newPage(r, v, "Resources"), lv))
}

// namespaceInput is a resource's form's default namespace: a select of the
// project's namespaces, and None, or, for a viewer who may not list them, a
// text field.
type namespaceInput struct {
	choice *selectField
	text   *formField
}

// value is the default namespace that the input holds, "" for none.
func (n namespaceInput) value() string {
	if n.choice != nil {
		return n.choice.value
	}
	return n.text.value
}

// setErr puts err under the input.
func (n namespaceInput) setErr(err string) {
	if n.choice != nil {
		n.choice.err = err
		return
	}
	n.text.err = err
}

// namespaceHint is the default namespace's hint.
const namespaceHint = "Optional. The namespace of the objects whose metadata names none: one of the project's. " +
	"It applies from the next revision that's saved."

// newNamespaceInput returns the default namespace's input, at value, for v
// in proj: a select of the project's namespaces, which it lists, when v may
// read them, or a text field.
func (s *server) newNamespaceInput(v *viewer, proj apiProject, value string) namespaceInput {
	if v.perms.canInProject("namespaces.read") {
		list, err := v.api.namespaces(proj.ID)
		if err == nil {
			f := &selectField{id: "namespace", name: "namespace", label: "Default namespace", value: value, hint: namespaceHint,
				options: []selectOption{{value: "", label: "None"}}}
			for _, ns := range list {
				f.options = append(f.options, selectOption{value: ns.Name, label: ns.Name})
			}
			// A namespace that's gone stays a choice, so that the form
			// shows what the resource has.
			if value != "" && !slices.ContainsFunc(list, func(ns apiNamespace) bool { return ns.Name == value }) {
				f.options = append(f.options, selectOption{value: value, label: value})
			}
			return namespaceInput{choice: f}
		}
		s.log.Warn("can't list the namespaces of a resource's form", "error", err.Error())
	}
	return namespaceInput{text: &formField{
		id: "namespace", name: "namespace", label: "Default namespace", kind: "text", value: value, autocomplete: "off",
		verbatim: true, hint: namespaceHint,
	}}
}

// resourceReport is what a validation found besides the problems: the
// file's objects and variables.
type resourceReport struct {
	objects   []apiResourceObject
	variables []apiResourceVariable
	missing   []string
}

// variableNames returns the names of the variables that the file
// references, each once, in its order.
func (r resourceReport) variableNames() []string {
	var names []string
	for _, v := range r.variables {
		if !slices.Contains(names, v.Name) {
			names = append(names, v.Name)
		}
	}
	return names
}

// resourceValidationNotice returns the notice of a validation of a
// resource's file, which says what it found.
func resourceValidationNotice(val apiResourceValidation) alert {
	switch {
	case !val.Valid:
		found := count(len(val.Errors), "error")
		if len(val.Warnings) > 0 {
			found += " and " + count(len(val.Warnings), "warning")
		}
		return alert{
			kind: noticeError, title: "File invalid.",
			message: "It has " + found + ", listed below. It can't be saved until its errors are fixed. Nothing was saved.",
		}
	case len(val.Warnings) > 0:
		return alert{
			kind: noticeWarning, title: "File valid, with warnings.",
			message: "It has " + count(len(val.Warnings), "warning") + ", listed below. It can be saved. Nothing was saved.",
		}
	}
	return alert{kind: noticeSuccess, title: "File valid.", message: "It has no errors or warnings. Nothing was saved."}
}

// resourceForm is the form of a resource's file: Create resource's, which
// has the resource's name, description and default namespace too, and a
// resource's page's, which saves a new revision, from its base. Its
// Validate posts it to validateResourcePath, which answers it again, with
// the report above it.
type resourceForm struct {
	action, validate string
	// resourceID is the ID of the resource whose page has the form, or ""
	// on Create resource's; resourceName is its name, which validation
	// checks, and defaultNamespace its default namespace.
	resourceID, resourceName, defaultNamespace string
	// baseRevision is the revision that the form's content started from,
	// which a save sends; 0 on Create resource's.
	baseRevision int64
	// name, description and namespace are Create resource's; revision
	// describes the revision that a save adds.
	name, description, revision, content formField
	namespace                            namespaceInput
	notice                               *alert
	problems                             *playbookProblems
	report                               *resourceReport
	// compare is the path of the page of compareFrom, the revision that
	// the content started from, which compares it with the latest, after
	// a 409 revision_conflict, or "".
	compare     string
	compareFrom int64
}

// document names the form's resource for its code editor: its ID, or new.
func (f resourceForm) document() string {
	if f.resourceID == "" {
		return "new"
	}
	return f.resourceID
}

// problemsID returns the id of the list of the problems of the form's
// content, or "" when the page lists none.
func (f resourceForm) problemsID() string {
	if f.problems == nil {
		return ""
	}
	return contentProblemsID
}

// validationNamespace is the default namespace that the form's validation
// checks the file with.
func (f resourceForm) validationNamespace() string {
	if f.resourceID == "" {
		return f.namespace.value()
	}
	return f.defaultNamespace
}

// resourceContentField is the field of a resource's file, with content.
func resourceContentField(content string) formField {
	return formField{
		id: "content", name: "content", label: "File", value: content, autocomplete: "off", code: true, rows: 20,
		hint: "YAML: one or more Kubernetes objects, separated by ---, each with apiVersion, kind and metadata.name, in " +
			"the project's namespaces, of up to 1 MiB. It isn't encrypted: reference variables, the project's or the " +
			"platform's, as ${NAME}, and secret ones only in a Secret's stringData.",
	}
}

// newResourceForm returns Create resource's form of proj, for v, with what
// was posted.
func (s *server) newResourceForm(v *viewer, proj apiProject, form url.Values) resourceForm {
	pf := newProjectForm(form.Get("name"), form.Get("description"))
	f := resourceForm{
		action: proj.resourcesPath(), name: pf.name, description: pf.description,
		revision: revisionField(form.Get("revision_description")), content: resourceContentField(form.Get("content")),
		resourceName: form.Get("name"), namespace: s.newNamespaceInput(v, proj, form.Get("namespace")),
	}
	f.name.hint = "1 to 63 lower-case letters, digits and hyphens, starting with a letter. It never changes."
	f.name.verbatim = true
	f.revision.hint = "Optional. Revision 1's description."
	if v.perms.canInProject("resources.read") {
		f.validate = proj.validateResourcePath()
	}
	return f
}

// newResourceRevisionForm returns the form of res's page that saves a new
// revision, for v, from res's latest revision, with content.
func newResourceRevisionForm(v *viewer, proj apiProject, res apiResourceDetail, revision, content string) resourceForm {
	f := resourceForm{
		action: proj.resourcePath(res.ID), resourceID: res.ID, resourceName: res.Name, defaultNamespace: res.Namespace,
		baseRevision: res.LatestRevision.Number, revision: revisionField(revision), content: resourceContentField(content),
	}
	if v.perms.canInProject("resources.read") {
		f.validate = proj.validateResourcePath()
	}
	return f
}

// resourceFailed sets the notice above f, whose post failed with err,
// titled title, and returns the status to answer with: the errors of the
// file, a 422 resource_invalid, listed at their positions; those of the
// fields, a name that's taken, and a default namespace that isn't the
// project's, under them; a resource that git manages says so (GIT-03); and
// any other error formFailed's notice.
func (s *server) resourceFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *resourceForm) int {
	if pp, ok := invalidProblemsOf(err, "resource_invalid"); ok {
		f.problems = pp
		f.notice = &alert{
			kind: noticeError, title: title,
			message: "The file has " + count(len(pp.errors), "error") + ", listed below: fix them and try again.",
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

// placeErrors puts the errors of err, the API's 422 validation_failed, its
// 409 resource_name_taken, or its 422 namespace_unknown of the default
// namespace, under f's fields, and returns how many fields have one: 0,
// changing nothing, should one be of a field that f hasn't.
func (f *resourceForm) placeErrors(err error) int {
	e, ok := asAPIError(err)
	if !ok {
		return 0
	}
	if e.code == "namespace_unknown" && f.resourceID == "" {
		f.namespace.setErr("The project has no namespace " + f.namespace.value() + ": create it first, or choose another.")
		return 1
	}
	if e.code != "validation_failed" && e.code != "resource_name_taken" {
		return 0
	}
	lone := *e
	lone.code = "validation_failed"
	errs, others, ok := validationErrors(&lone)
	if !ok || len(others) > 0 || len(errs) == 0 {
		return 0
	}
	fields := map[string]*formField{"content": &f.content, "revision_description": &f.revision}
	if f.resourceID == "" {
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
			fld.err = resourceContentTooLong
		}
	}
	return len(errs)
}

// readResourceForm reads the form of r, a post of a resource's form, whose
// body it caps at maxResourcePostBytes, with the line breaks of its texts
// as LF.
func readResourceForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	form, ok := readFormMax(w, r, maxResourcePostBytes)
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

// newResourceView is Create resource's form, in its project.
type newResourceView struct {
	project apiProject
	form    resourceForm
}

// renderNewResource renders Create resource's form, with status, at its
// own path for the theme switch, whichever path it answers.
func (s *server) renderNewResource(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newResourceView) {
	p := s.newPage(r, v, "Create resource")
	p.path = nv.project.newResourcePath()
	s.render(w, r, status, newResourcePage(p, nv))
}

// newResource serves GET /projects/{id}/resources/new: the form that
// creates a resource, with its first revision.
func (s *server) newResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.create") {
		s.notAllowed(w, r, v, createResourceNotAllowed)
		return
	}
	s.renderNewResource(w, r, v, http.StatusOK, newResourceView{project: proj, form: s.newResourceForm(v, proj, url.Values{})})
}

// createResource serves POST /projects/{id}/resources: it creates the
// resource, and goes to its page; a post that fails answers the form
// again, with what the API found.
func (s *server) createResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readResourceForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("resources.create") {
		s.notAllowed(w, r, v, createResourceNotAllowed)
		return
	}
	f := s.newResourceForm(v, proj, form)
	res, err := v.api.createResource(proj.ID, createResourceRequest{
		Name: f.name.value, Description: f.description.value, Namespace: f.namespace.value(), Content: f.content.value,
		RevisionDescription: f.revision.value,
	})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Resource created.", message: "Its file is revision 1."})
		http.Redirect(w, r, proj.resourcePath(res.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and resourcePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	status := s.resourceFailed(w, r, err, "Resource not created.", &f)
	s.renderNewResource(w, r, v, status, newResourceView{project: proj, form: f})
}

// resourceView is a resource's page: what it is, and its objects; its
// latest deployment, for those who may read them, and the form that deploys
// it, with its preview, for those who may deploy; its details' form and
// the form that saves a new revision, for those who may change it, or its
// file, read-only; and the ways to remove it from the cluster, and to
// delete it, for those who may.
type resourceView struct {
	project  apiProject
	resource apiResourceDetail
	// details are the description's field and the default namespace's
	// input, and detailsNotice what their post failed with; nil without
	// resources.update.
	details       *formField
	namespace     *namespaceInput
	detailsNotice *alert
	form          *resourceForm
	// canReadDeployments links the resource's deployments, and latest is
	// the latest of them, or nil for none.
	canReadDeployments bool
	latest             *apiDeployment
	// deploy is the form that deploys the resource, or nil without
	// deployments.create.
	deploy    *deployForm
	canRemove bool
	canDelete bool
	// git is where git keeps the resource (GIT-03), or nil. While git
	// manages it, Detach takes the place of its forms and of Delete
	// resource.
	git *gitSourceView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// managed reports whether git manages the resource, whose page then has no
// form that changes its definition.
func (v resourceView) managed() bool { return v.resource.ManagedByGit }

// contentField is the file, read-only, for those who may not change it.
func (v resourceView) contentField() formField {
	f := resourceContentField(v.resource.Content)
	f.readonly, f.hint, f.label = true, "", revisionLabel(v.resource.LatestRevision.Number)+", read-only"
	return f
}

// resourcePageView returns res's page, for v, with its latest deployment,
// if v may read them: should the API fail to list them, the page goes
// without.
func (s *server) resourcePageView(v *viewer, proj apiProject, res apiResourceDetail) resourceView {
	rv := resourceView{
		project: proj, resource: res, canDelete: v.perms.canInProject("resources.delete"),
		canRemove: v.perms.canInProject("resources.undeploy"), canReadDeployments: v.perms.canInProject("deployments.read"),
	}
	if v.perms.canInProject("deployments.create") {
		rv.deploy = &deployForm{key: newIdempotencyKey(), expected: res.LatestRevision.Number}
		if len(proj.ClusterKinds) > 0 {
			rv.deploy.adopt = adoptField(false)
		}
	}
	if v.perms.canInProject("resources.update") {
		rv.details = &formField{
			id: "description", name: "description", label: "Description", value: res.Description,
			hint: "Optional. Up to 10,000 characters.",
		}
		ns := s.newNamespaceInput(v, proj, res.Namespace)
		rv.namespace = &ns
		f := newResourceRevisionForm(v, proj, res, "", res.Content)
		rv.form = &f
	}
	base := ""
	if v.perms.canInProject("resources.update") {
		base = proj.resourcePath(res.ID)
	}
	rv.git = newGitSourceView("resource", res.Git, res.ManagedByGit, res.MissingFromGit, base)
	if res.ManagedByGit {
		// The API refuses its deletion (GIT-03).
		rv.canDelete = false
	}
	if !rv.canReadDeployments {
		return rv
	}
	page, err := v.api.deploymentsAt(resourceDeploymentsAPIPath(proj.ID, res.ID), deploymentFilter{}, recentDeployments)
	if err != nil {
		s.log.Warn("can't get the latest deployment of a resource", "error", err.Error())
		return rv
	}
	if len(page.Items) > 0 {
		rv.latest = &page.Items[0]
	}
	// A refresh (K8S-09) or a restart (DEP-12) leaves the deployed revision
	// as it was: whether the latest revision is deployed is the latest
	// deploy's or removal's.
	if i := slices.IndexFunc(page.Items, func(d apiDeployment) bool { return !d.oneTarget() }); i >= 0 && rv.deploy != nil {
		l := page.Items[i]
		rv.deploy.redeploy = !l.isRemove() && l.RevisionNumber != nil && *l.RevisionNumber == res.LatestRevision.Number
	}
	return rv
}

// loadResource returns proj's resource with id. Should the API fail, as for
// one that doesn't exist, it answers with failPage, and ok is false.
func (s *server) loadResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, id string) (apiResourceDetail, bool) {
	res, err := v.api.resource(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return apiResourceDetail{}, false
	}
	return res, true
}

// renderResource renders rv, a resource's page, with status, at its own
// path.
func (s *server) renderResource(w http.ResponseWriter, r *http.Request, v *viewer, status int, rv resourceView) {
	if rv.git != nil {
		rv.git.forge = s.playbookForge(v, rv.git.git, bindingTarget{projectID: rv.project.ID})
		if rv.managed() {
			// The page has no forms: a post of one that was out of date
			// says why in the Git section.
			var formFailed *alert
			if rv.form != nil {
				formFailed = rv.form.notice
			}
			rv.git.failed = cmp.Or(rv.detailsNotice, formFailed, rv.git.failed)
		}
	}
	rv.notes = projectNotesAbout(v, "resource", rv.resource.ID, "this resource", rv.resource.Notes)
	p := s.newPage(r, v, rv.resource.Name)
	p.path = rv.project.resourcePath(rv.resource.ID)
	s.render(w, r, status, resourcePage(p, rv))
}

// showResource serves GET /projects/{id}/resources/{resource_id}: the
// resource, with its latest revision's objects and file.
func (s *server) showResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.read") {
		s.notAllowed(w, r, v, resourcesNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	s.renderResource(w, r, v, http.StatusOK, s.resourcePageView(v, proj, res))
}

// updateResource serves POST /projects/{id}/resources/{resource_id}, which
// the resource's page's two forms post: the one with content saves a new
// revision, from its base_revision; the other the description and the
// default namespace.
func (s *server) updateResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readResourceForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("resources.update") {
		s.notAllowed(w, r, v, updateResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	if form.Has("content") {
		s.saveResourceRevision(w, r, v, proj, res, form)
		return
	}
	err := v.api.updateResource(proj.ID, res.ID, form.Get("description"), form.Get("namespace"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Details saved."})
		http.Redirect(w, r, proj.resourcePath(res.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and resourcePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	rv := s.resourcePageView(v, proj, res)
	rv.details.value = form.Get("description")
	ns := s.newNamespaceInput(v, proj, form.Get("namespace"))
	rv.namespace = &ns
	status := http.StatusUnprocessableEntity
	if hasCode(err, "namespace_unknown") {
		ns.setErr("The project has no namespace " + ns.value() + ": create it first, or choose another.")
		rv.detailsNotice = &alert{kind: noticeError, title: "Details not saved.", message: fixBelow(1)}
	} else if notice, managed := managedByGit(err, "Details not saved."); managed {
		rv.detailsNotice, status = notice, http.StatusConflict
	} else {
		rv.detailsNotice, status = s.formFailed(w, r, err, "Details not saved.", rv.details)
	}
	s.renderResource(w, r, v, status, rv)
}

// saveResourceRevision saves the file of form as a new revision of res,
// from the form's base_revision, and goes back to the resource's page, as
// a stack's page does (saveRevision): a 409 revision_conflict keeps what
// was posted, links to the comparison of the base with the latest, and
// takes the latest as the base; a 409 revision_unchanged says that nothing
// changed.
func (s *server) saveResourceRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, res apiResourceDetail, form url.Values) {
	base, _ := strconv.ParseInt(form.Get("base_revision"), 10, 64)
	rv := s.resourcePageView(v, proj, res)
	f := rv.form
	f.content.value, f.revision.value, f.baseRevision = form.Get("content"), form.Get("revision_description"), base
	rev, err := v.api.createResourceRevision(proj.ID, res.ID, createRevisionRequest{
		BaseRevision: base, Content: f.content.value, Description: f.revision.value,
	})
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: revisionLabel(rev.Number) + " saved."})
		http.Redirect(w, r, proj.resourcePath(res.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and resourcePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "revision_conflict"):
		latest := res.LatestRevision.Number
		f.notice = &alert{
			kind: noticeWarning, title: "Revision not saved: another was saved first.",
			message: revisionLabel(latest) + " is the latest now, and yours started from " + strings.ToLower(revisionLabel(base)) +
				". Your file is still below. Compare the two, then save again to save yours over " +
				strings.ToLower(revisionLabel(latest)) + ".",
		}
		f.compare, f.compareFrom, f.baseRevision = proj.resourceRevisionPath(res.ID, base), base, latest
	case hasCode(err, "revision_unchanged"):
		f.notice = &alert{
			kind: noticeInfo, title: "Nothing changed.",
			message: "The file is the latest revision's, so no revision was saved.",
		}
	default:
		status = s.resourceFailed(w, r, err, "Revision not saved.", f)
	}
	s.renderResource(w, r, v, status, rv)
}

// validateResource serves POST /projects/{id}/resources/validate, which the
// resources' forms' Validate posts: it validates the file, saves nothing,
// and answers the form again, with the report above it. Create resource's
// form posts no resource_id; a resource's form posts its resource's.
func (s *server) validateResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readResourceForm(w, r)
	if !ok {
		return
	}
	id := form.Get("resource_id")
	switch {
	case !v.perms.canInProject("resources.read"):
		s.notAllowed(w, r, v, resourcesNotAllowed)
		return
	case id == "" && !v.perms.canInProject("resources.create"):
		s.notAllowed(w, r, v, createResourceNotAllowed)
		return
	case id != "" && !v.perms.canInProject("resources.update"):
		s.notAllowed(w, r, v, updateResourceNotAllowed)
		return
	}
	var (
		rv resourceView
		f  *resourceForm
	)
	if id == "" {
		nf := s.newResourceForm(v, proj, form)
		f = &nf
	} else {
		res, ok := s.loadResource(w, r, v, proj, id)
		if !ok {
			return
		}
		rv = s.resourcePageView(v, proj, res)
		f = rv.form
		f.content.value, f.revision.value = form.Get("content"), form.Get("revision_description")
		if base, err := strconv.ParseInt(form.Get("base_revision"), 10, 64); err == nil {
			f.baseRevision = base
		}
	}
	status := http.StatusOK
	val, err := v.api.validateResource(proj.ID, f.content.value, f.resourceName, f.validationNamespace())
	switch {
	case err == nil:
		notice := resourceValidationNotice(val)
		f.notice = &notice
		f.problems = newProblems(v, proj, val.Errors, val.Warnings, func(message string) string {
			return missingVariable(message, val.VariablesMissing)
		})
		f.report = &resourceReport{objects: val.Objects, variables: val.VariablesReferenced, missing: val.VariablesMissing}
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		status = s.resourceFailed(w, r, err, "File not validated.", f)
	}
	if id == "" {
		s.renderNewResource(w, r, v, status, newResourceView{project: proj, form: *f})
		return
	}
	s.renderResource(w, r, v, status, rv)
}

// resourceRevisionListView is a page of a resource's revisions, newest
// first.
type resourceRevisionListView struct {
	project      apiProject
	resource     apiResourceDetail
	revisions    []apiRevision
	cursor, next string
}

func (v resourceRevisionListView) pagePath(cursor string) string {
	path := v.project.resourceRevisionsPath(v.resource.ID)
	if cursor == "" {
		return path
	}
	return path + "?" + url.Values{"cursor": {cursor}}.Encode()
}

// resourceRevisionList serves GET …/resources/{resource_id}/revisions: a
// page of the resource's revisions, newest first.
func (s *server) resourceRevisionList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.read") {
		s.notAllowed(w, r, v, resourcesNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	lv := resourceRevisionListView{project: proj, resource: res, cursor: r.URL.Query().Get("cursor")}
	page, err := v.api.resourceRevisions(proj.ID, res.ID, lv.cursor)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.revisions = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, http.StatusOK, resourceRevisionListPage(s.newPage(r, v, "Revisions of "+res.Name), lv))
}

// resourceRevisionView is a revision's page: the revision, read-only,
// compared with the resource's latest, and the form that restores it, for
// those who may, unless it's the latest, which deploys it too, for those
// who may deploy (UI-59).
type resourceRevisionView struct {
	project  apiProject
	resource apiResourceDetail
	revision apiRevision
	diff     []diffHunk
	// restore is the restore's description field, or nil for none, and
	// key the key that makes its post save one revision, however often
	// it's sent.
	restore   *formField
	key       string
	canDeploy bool
	// adopt is Restore and deploy's Adopt existing objects, as the
	// resource's deploy has it (K8S-14), or nil.
	adopt  *checkField
	notice *alert
	// problems are the errors that the file has now, should the restore's
	// validation refuse it.
	problems []fieldProblem
	// deployFailed is what a restore that deploys failed with.
	deployFailed deployFailure
}

// isLatest reports whether the revision is the resource's latest.
func (v resourceRevisionView) isLatest() bool {
	return v.revision.Number == v.resource.LatestRevision.Number
}

// contentField is the revision's file, read-only.
func (v resourceRevisionView) contentField() formField {
	f := resourceContentField(v.revision.Content)
	f.readonly, f.hint, f.label = true, "", revisionLabel(v.revision.Number)+", read-only"
	return f
}

// loadResourceRevision returns the revision view of the resource and
// revision that the path names, for v. Should the API fail, it answers
// with failPage, or the 404 page for a number that isn't one, and ok is
// false.
func (s *server) loadResourceRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (resourceRevisionView, bool) {
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || number < 1 {
		s.notFound(w, r, v)
		return resourceRevisionView{}, false
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return resourceRevisionView{}, false
	}
	rev, err := v.api.resourceRevision(proj.ID, res.ID, number)
	if err != nil {
		s.failPage(w, r, v, err)
		return resourceRevisionView{}, false
	}
	rv := resourceRevisionView{project: proj, resource: res, revision: rev}
	if !rv.isLatest() {
		rv.diff = lineDiff(rev.Content, res.Content)
		if v.perms.canInProject("resources.update") {
			rv.restore = &formField{
				id: "description", name: "description", label: "What the restore is for", kind: "text",
				hint: "Optional. The new revision's description.",
			}
			rv.key = newIdempotencyKey()
			rv.canDeploy = v.perms.canInProject("deployments.create")
			if rv.canDeploy && len(proj.ClusterKinds) > 0 {
				rv.adopt = adoptField(false)
				rv.adopt.hint += " Only Restore and deploy uses it."
			}
		}
	}
	return rv, true
}

// renderResourceRevision renders rv, a revision's page, with status.
func (s *server) renderResourceRevision(w http.ResponseWriter, r *http.Request, v *viewer, status int, rv resourceRevisionView) {
	p := s.newPage(r, v, revisionLabel(rv.revision.Number)+" of "+rv.resource.Name)
	p.path = rv.project.resourceRevisionPath(rv.resource.ID, rv.revision.Number)
	s.render(w, r, status, resourceRevisionPage(p, rv))
}

// showResourceRevision serves GET …/resources/{resource_id}/revisions/{number}:
// the revision's file, read-only, and how it differs from the latest's.
func (s *server) showResourceRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.read") {
		s.notAllowed(w, r, v, resourcesNotAllowed)
		return
	}
	rv, ok := s.loadResourceRevision(w, r, v, proj)
	if !ok {
		return
	}
	s.renderResourceRevision(w, r, v, http.StatusOK, rv)
}

// restoreResourceRevision serves POST …/revisions/{number}/restore: it
// saves a new revision with the revision's file, once, with the form's
// idempotency key, and goes to the resource's page; or, with deploy,
// saves it and deploys it, both or neither, in one request (#253), and
// goes to the deployment's page (UI-59). Restoring the latest's content is
// a 409 revision_unchanged, and a file that the validation refuses now, as
// when a namespace is gone, a 422 resource_invalid, which the revision's
// page says, as it does why a deploy was refused.
func (s *server) restoreResourceRevision(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	deploy := form.Get("deploy") == "true"
	switch {
	case !v.perms.canInProject("resources.update"):
		s.notAllowed(w, r, v, updateResourceNotAllowed)
		return
	case deploy && !v.perms.canInProject("deployments.create"):
		s.notAllowed(w, r, v, deployResourceNotAllowed)
		return
	}
	rv, ok := s.loadResourceRevision(w, r, v, proj)
	if !ok {
		return
	}
	if key := form.Get("idempotency_key"); key != "" {
		rv.key = key
	}
	adopt := deploy && rv.adopt != nil && form.Get("adopt") == "true"
	rev, d, err := v.api.restoreResourceRevision(proj.ID, rv.resource.ID, rv.revision.Number, rv.key, form.Get("description"), deploy, adopt)
	if rv.restore != nil {
		rv.restore.value = form.Get("description")
	}
	if rv.adopt != nil {
		rv.adopt.checked = form.Get("adopt") == "true"
	}
	switch {
	case err == nil && d != nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: revisionLabel(rv.revision.Number) + " restored, and deploying.",
			message: "Its file is " + strings.ToLower(revisionLabel(rev.Number)) + " now, which this deployment applies.",
		})
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case err == nil:
		s.setFlash(w, alert{
			kind: noticeSuccess, title: revisionLabel(rv.revision.Number) + " restored.",
			message: "Its file is " + strings.ToLower(revisionLabel(rev.Number)) + " now.",
		})
		http.Redirect(w, r, proj.resourcePath(rv.resource.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and resourcePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "revision_unchanged"):
		rv.notice = &alert{kind: noticeInfo, title: "Nothing restored.", message: "Its file is the latest revision's already."}
		s.renderResourceRevision(w, r, v, http.StatusConflict, rv)
		return
	case hasCode(err, "resource_invalid"):
		e, _ := asAPIError(err)
		rv.problems = e.fields
		rv.notice = &alert{kind: noticeError, title: "Revision not restored.",
			message: "Its file doesn't pass the validation now, as when a namespace that it uses is gone: its errors are below."}
		s.renderResourceRevision(w, r, v, http.StatusUnprocessableEntity, rv)
		return
	case deploy && !hasCode(err, "validation_failed"):
		const title = "Not restored, and not deployed."
		failed, scoped := clusterScopedFailure(err, title)
		status := statusOf(err)
		if !scoped {
			failed, status = s.deployFailedFor(w, r, v, proj, resourceTarget(proj, rv.resource.ID), 0, err, title)
		}
		rv.deployFailed = failed
		s.renderResourceRevision(w, r, v, status, rv)
		return
	}
	var fields []*formField
	if rv.restore != nil {
		fields = append(fields, rv.restore)
	}
	var status int
	rv.notice, status = s.formFailed(w, r, err, "Revision not restored.", fields...)
	s.renderResourceRevision(w, r, v, status, rv)
}

// resourceDeploymentList serves GET …/resources/{resource_id}/deployments: a
// page of the resource's deployments, newest first, filtered by its query.
func (s *server) resourceDeploymentList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.read") {
		s.notAllowed(w, r, v, deploymentsNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	lv := deploymentListView{
		project: proj, noun: "resource", name: res.Name, ownerPath: proj.resourcePath(res.ID),
		listPath: proj.resourceDeploymentsPath(res.ID), filter: deploymentFilterOf(r),
	}
	page, err := v.api.deploymentsAt(resourceDeploymentsAPIPath(proj.ID, res.ID), lv.filter, stacksPageSize)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.deployments = page.Items
	if page.NextCursor != nil {
		lv.next = *page.NextCursor
	}
	s.render(w, r, http.StatusOK, deploymentListPage(s.newPage(r, v, "Deployments of "+res.Name), lv))
}

// deployResource serves POST /projects/{id}/resources/{resource_id}/deploy:
// it starts a deploy of the resource's latest revision, which the form
// expects, once, with its idempotency key, and goes to the deployment's
// page. Should the API refuse it, the resource's page answers, with why.
func (s *server) deployResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, deployResourceNotAllowed)
		return
	}
	id := r.PathValue("resource_id")
	expected, _ := strconv.ParseInt(form.Get("expected_revision"), 10, 64)
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	adopt := form.Get("adopt") == "true"
	d, err := v.api.deployResource(proj.ID, id, key, expected, adopt)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Deployment started.", message: d.label() + "."})
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	failed, scoped := clusterScopedFailure(err, "Not deployed.")
	status := statusOf(err)
	if !scoped {
		failed, status = s.deployFailedFor(w, r, v, proj, resourceTarget(proj, id), expected, err, "Not deployed.")
	}
	res, ok := s.loadResource(w, r, v, proj, id)
	if !ok {
		return
	}
	rv := s.resourcePageView(v, proj, res)
	if rv.deploy != nil {
		// The same key: the API keeps only what succeeded, and nothing did.
		rv.deploy.key, rv.deploy.failed = key, failed
		if rv.deploy.adopt != nil {
			rv.deploy.adopt.checked = adopt
		}
	}
	s.renderResource(w, r, v, status, rv)
}

// previewView is the page of a preview of a deploy of a resource's latest
// revision: what it would do to each object, what it would prune and keep,
// or why it can't be previewed; and the form that deploys the revision,
// for those who may.
type previewView struct {
	project  apiProject
	resource apiResourceDetail
	preview  *apiResourcePreview
	failed   deployFailure
	deploy   *deployForm
}

// changed reports whether a deploy would change anything: an object
// created, changed or failing, or one pruned.
func (v previewView) changed() bool {
	if v.preview == nil {
		return false
	}
	return len(v.preview.Pruned) > 0 || slices.ContainsFunc(v.preview.Objects, func(o apiPreviewObject) bool {
		return o.Action != previewUnchanged
	})
}

// previewResource serves GET /projects/{id}/resources/{resource_id}/preview:
// what a deploy of the resource's latest revision would do, which a
// worker's dry run says, changing nothing, with the form that deploys it.
func (s *server) previewResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, deployResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	pv := previewView{project: proj, resource: res,
		deploy: &deployForm{key: newIdempotencyKey(), expected: res.LatestRevision.Number}}
	if len(proj.ClusterKinds) > 0 {
		pv.deploy.adopt = adoptField(false)
	}
	status := http.StatusOK
	preview, err := v.api.previewResource(proj.ID, res.ID, res.LatestRevision.Number)
	switch {
	case err == nil:
		pv.preview = &preview
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "worker_timeout"):
		e, _ := asAPIError(err)
		pv.failed.notice = &alert{kind: noticeError, title: "No preview.",
			message: sentence(e.detail) + " Try again: a preview changes nothing.", requestID: e.requestID}
		status = e.status
	default:
		pv.failed, status = s.deployFailedFor(w, r, v, proj, resourceTarget(proj, res.ID), res.LatestRevision.Number, err, "No preview.")
	}
	p := s.newPage(r, v, "Preview of "+res.Name)
	s.render(w, r, status, previewPage(p, pv))
}

// undeployResourceView is the form that removes a resource's objects from
// the cluster, once its name is typed, with what was typed, whether to
// delete its PVCs too, whether to forget it, the key that makes its post
// start one removal, and what its post failed with.
type undeployResourceView struct {
	project       apiProject
	resource      apiResourceDetail
	key           string
	confirm       formField
	deleteVolumes checkField
	// deleteCRDs is an admin's Also delete its CRDs, for a resource that
	// has one (K8S-14), or nil.
	deleteCRDs *checkField
	forget     checkField
	failed     deployFailure
}

func newUndeployResourceView(v *viewer, proj apiProject, res apiResourceDetail, form url.Values) undeployResourceView {
	key := form.Get("idempotency_key")
	if key == "" {
		key = newIdempotencyKey()
	}
	uv := undeployResourceView{
		project: proj, resource: res, key: key,
		confirm: formField{
			id: "confirm", name: "confirm", label: "Type “" + res.Name + "” to confirm", kind: "text",
			value: strings.TrimSpace(form.Get("confirm")), autocomplete: "off", verbatim: true, required: true,
		},
		deleteVolumes: checkField{
			id: "delete_volumes", name: "delete_volumes", value: "true", checked: form.Get("delete_volumes") == "true",
			hint: "Deletes the resource's persistent volume claims too, and the data in their volumes, which can't be " +
				"recovered. Without it, they stay, with their data.",
		},
		forget: checkField{
			id: "forget", name: "forget", value: "true", checked: form.Get("forget") == "true",
			hint: "Only for a cluster that's gone for good: the removal is recorded at once, without contacting any worker, " +
				"and nothing is removed. The resource may then be deleted.",
		},
	}
	if v.perms.IsAdmin && hasCRDs(res.Objects) {
		uv.deleteCRDs = deleteCRDsField(form.Get("delete_crds") == "true")
	}
	return uv
}

// undeployResourceForm serves GET …/resources/{resource_id}/undeploy: the
// form that removes the resource's objects from the cluster.
func (s *server) undeployResourceForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.undeploy") {
		s.notAllowed(w, r, v, undeployResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, undeployResourcePage(s.newPage(r, v, "Remove from the cluster"),
		newUndeployResourceView(v, proj, res, url.Values{})))
}

// undeployResource serves POST …/resources/{resource_id}/undeploy: it
// starts the removal of the resource's objects from the cluster, if the
// name typed is the resource's, once, with the form's idempotency key, and
// goes to its page.
func (s *server) undeployResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("resources.undeploy") {
		s.notAllowed(w, r, v, undeployResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	uv := newUndeployResourceView(v, proj, res, form)
	deleteCRDs := uv.deleteCRDs != nil && uv.deleteCRDs.checked
	d, err := v.api.undeployResource(proj.ID, res.ID, uv.key, uv.confirm.value, uv.deleteVolumes.checked, deleteCRDs, uv.forget.checked)
	const title = "Not removed."
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		a := alert{kind: noticeSuccess, title: "Removal started.", message: "The resource's objects are removed from the cluster; its PVCs stay, with their data."}
		switch {
		case uv.forget.checked:
			a = alert{kind: noticeSuccess, title: "Resource forgotten.", message: "Nothing was removed from the cluster."}
		case uv.deleteVolumes.checked:
			a.message = "The resource's objects are removed from the cluster, its PVCs and their data too."
		}
		if deleteCRDs && !uv.forget.checked {
			a.message += " Its CRDs are deleted too, with every object of their kinds."
		}
		s.setFlash(w, a)
		http.Redirect(w, r, proj.deploymentPath(d.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and deploymentPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "confirmation_mismatch"):
		uv.confirm.err = "That isn't the resource's name."
		uv.failed.notice = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	default:
		uv.failed, status = s.deployFailedFor(w, r, v, proj, resourceTarget(proj, res.ID), 0, err, title)
		if hasCode(err, "cluster_unavailable") {
			uv.failed.notice.message = "No worker of the project with Kubernetes credentials is connected: removing needs the worker " +
				"of a control-plane node, connected. If the cluster is gone for good, forget the resource instead."
		}
	}
	s.render(w, r, status, undeployResourcePage(s.newPage(r, v, "Remove from the cluster"), uv))
}

// deleteResourceView is the form that deletes a resource, and what its post
// failed with, with the path of the form that removes it from the
// cluster, if the viewer may, when it may be in it.
type deleteResourceView struct {
	project  apiProject
	resource apiResourceDetail
	failed   *alert
	remove   string
	active   string
}

// deleteResourceForm serves GET …/resources/{resource_id}/delete: the form
// that deletes the resource.
func (s *server) deleteResourceForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("resources.delete") {
		s.notAllowed(w, r, v, deleteResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteResourcePage(s.newPage(r, v, "Delete resource"), deleteResourceView{project: proj, resource: res}))
}

// deleteResource serves POST …/resources/{resource_id}/delete: it deletes
// the resource, with its revisions, and goes to the list. A resource that
// may be in the cluster, or whose deployment is under way, says to remove
// it from the cluster first: deleting never touches the cluster.
func (s *server) deleteResource(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("resources.delete") {
		s.notAllowed(w, r, v, deleteResourceNotAllowed)
		return
	}
	res, ok := s.loadResource(w, r, v, proj, r.PathValue("resource_id"))
	if !ok {
		return
	}
	err := v.api.deleteResource(proj.ID, res.ID)
	dv := deleteResourceView{project: proj, resource: res}
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Resource deleted."})
		http.Redirect(w, r, proj.resourcesPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "resource_deployed"):
		dv.failed = &alert{
			kind: noticeError, title: "Resource not deleted.",
			message: "It may be in the cluster: remove it from the cluster first. Deleting a resource never touches the cluster.",
		}
		if v.perms.canInProject("resources.undeploy") {
			dv.remove = proj.undeployResourcePath(res.ID)
		}
	case hasCode(err, "deployment_in_progress"):
		e, _ := asAPIError(err)
		for _, p := range e.fields {
			if p.Location == "deployment_id" && v.perms.canInProject("deployments.read") {
				dv.active = proj.deploymentPath(p.Message)
			}
		}
		dv.failed = &alert{
			kind: noticeError, title: "Resource not deleted.",
			message: "A deployment of it is queued or running: wait for it to end, then remove the resource from the cluster first.",
		}
	case hasCode(err, "managed_by_git"):
		dv.failed, _ = managedByGit(err, "Resource not deleted.")
	default:
		dv.failed, status = s.formFailed(w, r, err, "Resource not deleted.")
	}
	s.render(w, r, status, deleteResourcePage(s.newPage(r, v, "Delete resource"), dv))
}
