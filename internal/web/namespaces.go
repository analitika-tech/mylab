package web

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// The 403 pages' messages of the namespaces' pages, by the permission that
// each takes.
const (
	namespacesNotAllowed       = "Seeing namespaces requires the permission namespaces.read."
	manageNamespacesNotAllowed = "Creating, changing and deleting namespaces requires the permission namespaces.manage."
)

// deleteNamespaceWarning says what deleting a namespace does.
const deleteNamespaceWarning = "Deleting the namespace deletes everything in it from the cluster: its workloads, " +
	"Services, ConfigMaps and Secrets, and its persistent volume claims, with their data. It can't be undone. " +
	"myLab waits until the cluster has deleted it, at most 5 minutes."

// apiNamespace is a namespace of a Kubernetes project, as the API lists it
// (K8S-04): one that myLab manages in the project's cluster.
type apiNamespace struct {
	ID string `json:"id"`
	// Name is its name in the cluster, which never changes.
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiNamespaceDetail is a namespace with whether the cluster has it, as a
// worker last saw it, nil when none could say, and the resources whose
// latest revisions have objects in it, which keep it from being deleted.
type apiNamespaceDetail struct {
	apiNamespace
	InCluster *bool          `json:"in_cluster"`
	Resources []apiNamedItem `json:"resources"`
}

// apiNamedItem is a resource that an answer names, by its ID and its
// name.
type apiNamedItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// namespacesAPIPath returns the path, in the API, of the project's
// namespaces, and namespaceAPIPath that of its namespace with id.
func namespacesAPIPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/namespaces"
}

func namespaceAPIPath(projectID, id string) string {
	return namespacesAPIPath(projectID) + "/" + url.PathEscape(id)
}

// namespaces returns every namespace of the project, in the API's order.
func (c *apiClient) namespaces(projectID string) ([]apiNamespace, error) {
	return listAll[apiNamespace](c, namespacesAPIPath(projectID))
}

func (c *apiClient) namespace(projectID, id string) (apiNamespaceDetail, error) {
	var ns apiNamespaceDetail
	err := c.call(http.MethodGet, namespaceAPIPath(projectID, id), nil, &ns)
	return ns, err
}

// createNamespace creates the namespace name in the project's cluster,
// through a worker, then in myLab.
func (c *apiClient) createNamespace(projectID, name, description string) (apiNamespace, error) {
	var ns apiNamespace
	err := c.call(http.MethodPost, namespacesAPIPath(projectID), map[string]string{"name": name, "description": description}, &ns)
	return ns, err
}

func (c *apiClient) updateNamespace(projectID, id, description string) error {
	return c.call(http.MethodPatch, namespaceAPIPath(projectID, id), map[string]string{"description": description}, nil)
}

// deleteNamespace deletes the namespace with id from the cluster, with
// everything in it, and waits until it's gone, then from myLab, if confirm
// is its name.
func (c *apiClient) deleteNamespace(projectID, id, confirm string) error {
	q := url.Values{"confirm": {confirm}}
	return c.call(http.MethodDelete, namespaceAPIPath(projectID, id)+"?"+q.Encode(), nil, nil)
}

// The paths of a project's namespaces' pages.
func (p apiProject) namespacesPath() string   { return projectPath(p.ID) + "/namespaces" }
func (p apiProject) newNamespacePath() string { return p.namespacesPath() + "/new" }
func (p apiProject) namespacePath(id string) string {
	return p.namespacesPath() + "/" + url.PathEscape(id)
}
func (p apiProject) deleteNamespacePath(id string) string { return p.namespacePath(id) + "/delete" }

// inClusterStatus says whether the cluster has the namespace: In the
// cluster, Not in the cluster, once it's gone from it, or Unknown, when no
// worker could say.
func inClusterStatus(in *bool) (status, string) {
	switch {
	case in == nil:
		return statusWarning, "Unknown"
	case *in:
		return statusSuccess, "In the cluster"
	}
	return statusWarning, "Not in the cluster"
}

// concurrentCalls is how many calls to the API a page makes at once when
// it asks for each item of a list, such as each namespace's details.
const concurrentCalls = 8

// eachAtOnce calls f with each index below n, concurrentCalls at a time,
// and returns once every call has.
func eachAtOnce(n int, f func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, concurrentCalls)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			f(i)
		}()
	}
	wg.Wait()
}

// namespaceRow is a namespace of the list, with its details, or without
// them, should the API fail to answer them, which the row then says.
type namespaceRow struct {
	apiNamespace
	detail *apiNamespaceDetail
}

// namespaceListView is the list of a project's namespaces: every one, each
// with whether the cluster has it, and the resources that use it.
type namespaceListView struct {
	project      apiProject
	namespaces   []namespaceRow
	canManage    bool
	canResources bool
}

// namespaceList serves GET /projects/{id}/namespaces: the project's
// namespaces, each with whether the cluster has it and the resources that
// use it, which the list asks the API for each one's details, as the
// namespaces' list doesn't have them; and Create namespace for those who
// may.
func (s *server) namespaceList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("namespaces.read") {
		s.notAllowed(w, r, v, namespacesNotAllowed)
		return
	}
	list, err := v.api.namespaces(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := namespaceListView{
		project: proj, namespaces: make([]namespaceRow, len(list)),
		canManage: v.perms.canInProject("namespaces.manage"), canResources: v.perms.canInProject("resources.read"),
	}
	eachAtOnce(len(list), func(i int) {
		lv.namespaces[i].apiNamespace = list[i]
		d, err := v.api.namespace(proj.ID, list[i].ID)
		if err != nil {
			s.log.Warn("can't get a namespace's details", "namespace", list[i].Name, "error", err.Error())
			return
		}
		lv.namespaces[i].detail = &d
	})
	s.render(w, r, http.StatusOK, namespaceListPage(s.newPage(r, v, "Namespaces"), lv))
}

// namespaceForm is Create namespace's form: the name and the description,
// and what its post failed with.
type namespaceForm struct {
	name, description formField
	failed            *alert
}

func newNamespaceForm(name, description string) namespaceForm {
	return namespaceForm{
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: name, autocomplete: "off", verbatim: true,
			required: true,
			hint: "The namespace's name in the cluster: 1 to 63 lower-case letters, digits and hyphens, starting with a " +
				"letter and ending with a letter or a digit. It never changes. default, mylab-system and the names that " +
				"start with kube- are Kubernetes' or myLab's own.",
		},
		description: formField{
			id: "description", name: "description", label: "Description", value: description,
			hint: "Optional. What the namespace is for, in Markdown. Up to 10,000 characters.",
		},
	}
}

// createNamespaceView is Create namespace's page.
type createNamespaceView struct {
	project apiProject
	form    namespaceForm
}

// renderNewNamespace renders Create namespace's form, with status, at its
// own path for the theme switch, whichever path it answers.
func (s *server) renderNewNamespace(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv createNamespaceView) {
	p := s.newPage(r, v, "Create namespace")
	p.path = nv.project.newNamespacePath()
	s.render(w, r, status, newNamespacePage(p, nv))
}

// newNamespace serves GET /projects/{id}/namespaces/new: the form that
// creates a namespace.
func (s *server) newNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("namespaces.manage") {
		s.notAllowed(w, r, v, manageNamespacesNotAllowed)
		return
	}
	s.renderNewNamespace(w, r, v, http.StatusOK, createNamespaceView{project: proj, form: newNamespaceForm("", "")})
}

// createNamespace serves POST /projects/{id}/namespaces: it creates the
// namespace in the cluster, then in myLab, and goes to its page. A name
// that's reserved, taken, or the cluster's own, or a cluster that no worker
// can reach, answers the form again, saying why.
func (s *server) createNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("namespaces.manage") {
		s.notAllowed(w, r, v, manageNamespacesNotAllowed)
		return
	}
	f := newNamespaceForm(strings.TrimSpace(form.Get("name")), lineFeeds(form.Get("description")))
	ns, err := v.api.createNamespace(proj.ID, f.name.value, f.description.value)
	status := http.StatusUnprocessableEntity
	const title = "Namespace not created."
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Namespace created.", message: "The cluster has it, with myLab's labels."})
		http.Redirect(w, r, proj.namespacePath(ns.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and namespacePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "namespace_name_reserved"):
		f.name.err = "That name is Kubernetes' or myLab's own: choose another."
		f.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	case hasCode(err, "namespace_name_taken"):
		f.name.err = "The project has a namespace with this name."
		f.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		status = http.StatusConflict
	case hasCode(err, "namespace_exists"):
		f.name.err = "The cluster has a namespace with this name that myLab doesn't manage: choose another."
		f.failed = &alert{kind: noticeError, title: title,
			message: fixBelow(1) + " myLab doesn't take over a namespace that it didn't create."}
		status = http.StatusConflict
	case hasCode(err, "cluster_unavailable"), hasCode(err, "cluster_forbidden"):
		f.failed, status = s.clusterFailed(v, err, title)
	default:
		f.failed, status = s.formFailed(w, r, err, title, &f.name, &f.description)
	}
	s.renderNewNamespace(w, r, v, status, createNamespaceView{project: proj, form: f})
}

// clusterFailed returns the notice of a call that the project's Kubernetes
// cluster couldn't answer, titled title, and its status: a 503
// cluster_unavailable, no worker with credentials connected, or
// cluster_forbidden, whose credentials don't allow it, each with the API's
// detail and what to check.
func (s *server) clusterFailed(v *viewer, err error, title string) (*alert, int) {
	e, _ := asAPIError(err)
	a := &alert{kind: noticeError, title: title, message: sentence(e.detail), requestID: e.requestID}
	switch e.code {
	case "cluster_unavailable":
		a.message += " Nothing was changed. Check that a control-plane node's worker is connected"
		if v.perms.canInProject("workers.read") {
			a.message += ", on the Workers page"
		}
		a.message += "."
	case "cluster_forbidden":
		again := "run k3s-cluster again"
		if v.project != nil && v.project.isConnected() {
			// k3s-cluster never runs there: its admin's labctl gives the
			// workers their roles (K8S-11).
			again = "the cluster's admin runs labctl cluster connect again"
		}
		a.message += " The workers' credentials don't allow it: " + again + ", which renews them."
	}
	return a, e.status
}

// namespaceView is a namespace's page: what it is, its description's form,
// for those who may manage namespaces, and the way to delete it.
type namespaceView struct {
	project   apiProject
	namespace apiNamespaceDetail
	// details is the description's field, and detailsNotice what its post
	// failed with; nil without namespaces.manage.
	details       *formField
	detailsNotice *alert
	canResources  bool
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

func newNamespaceView(v *viewer, proj apiProject, ns apiNamespaceDetail) namespaceView {
	nv := namespaceView{project: proj, namespace: ns, canResources: v.perms.canInProject("resources.read")}
	if v.perms.canInProject("namespaces.manage") {
		nv.details = &formField{
			id: "description", name: "description", label: "Description", value: ns.Description,
			hint: "Optional. What the namespace is for, in Markdown. Up to 10,000 characters.",
		}
	}
	return nv
}

// loadNamespace returns proj's namespace whose ID the path has. Should the
// API fail, as for one that doesn't exist, it answers with failPage, and ok
// is false.
func (s *server) loadNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (apiNamespaceDetail, bool) {
	ns, err := v.api.namespace(proj.ID, r.PathValue("namespace_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return apiNamespaceDetail{}, false
	}
	return ns, true
}

// renderNamespace renders nv, a namespace's page, with status, at its own
// path.
func (s *server) renderNamespace(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv namespaceView) {
	nv.notes = projectNotesAbout(v, "namespace", nv.namespace.ID, "this namespace", nv.namespace.Notes)
	p := s.newPage(r, v, nv.namespace.Name)
	p.path = nv.project.namespacePath(nv.namespace.ID)
	s.render(w, r, status, namespacePage(p, nv))
}

// showNamespace serves GET /projects/{id}/namespaces/{namespace_id}: the
// namespace, whether the cluster has it, and the resources that use it.
func (s *server) showNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("namespaces.read") {
		s.notAllowed(w, r, v, namespacesNotAllowed)
		return
	}
	ns, ok := s.loadNamespace(w, r, v, proj)
	if !ok {
		return
	}
	s.renderNamespace(w, r, v, http.StatusOK, newNamespaceView(v, proj, ns))
}

// updateNamespace serves POST /projects/{id}/namespaces/{namespace_id}: it
// saves the namespace's description.
func (s *server) updateNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("namespaces.manage") {
		s.notAllowed(w, r, v, manageNamespacesNotAllowed)
		return
	}
	ns, ok := s.loadNamespace(w, r, v, proj)
	if !ok {
		return
	}
	description := lineFeeds(form.Get("description"))
	err := v.api.updateNamespace(proj.ID, ns.ID, description)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Description saved."})
		http.Redirect(w, r, proj.namespacePath(ns.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and namespacePath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	nv := newNamespaceView(v, proj, ns)
	nv.details.value = description
	var status int
	nv.detailsNotice, status = s.formFailed(w, r, err, "Description not saved.", nv.details)
	s.renderNamespace(w, r, v, status, nv)
}

// deleteNamespaceView is the form that deletes a namespace, once its name
// is typed, with what was typed, and what its post failed with: for a
// namespace that resources use, those resources, each linked for those who
// may read them.
type deleteNamespaceView struct {
	project   apiProject
	namespace apiNamespaceDetail
	confirm   formField
	failed    *alert
	inUse     []apiNamedItem
	// canResources links the resources that use the namespace.
	canResources bool
}

func newDeleteNamespaceView(v *viewer, proj apiProject, ns apiNamespaceDetail, confirm string) deleteNamespaceView {
	return deleteNamespaceView{
		project: proj, namespace: ns, canResources: v.perms.canInProject("resources.read"),
		confirm: formField{
			id: "confirm", name: "confirm", label: "Type “" + ns.Name + "” to confirm", kind: "text", value: confirm,
			autocomplete: "off", verbatim: true, required: true,
		},
	}
}

// resourceLink returns the path of a resource's page, for those who may
// read resources, or "".
func (v deleteNamespaceView) resourceLink(id string) string {
	if !v.canResources {
		return ""
	}
	return v.project.resourcePath(id)
}

// deleteNamespaceForm serves GET /projects/{id}/namespaces/{namespace_id}/delete:
// the form that deletes the namespace, and everything in it, once its name
// is typed.
func (s *server) deleteNamespaceForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("namespaces.manage") {
		s.notAllowed(w, r, v, manageNamespacesNotAllowed)
		return
	}
	ns, ok := s.loadNamespace(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteNamespacePage(s.newPage(r, v, "Delete namespace"), newDeleteNamespaceView(v, proj, ns, "")))
}

// deleteNamespace serves POST /projects/{id}/namespaces/{namespace_id}/delete:
// it deletes the namespace from the cluster, waits until it's gone, then
// from myLab, if the name typed is the namespace's, and goes to the list. A
// namespace that resources use lists them, each linked.
func (s *server) deleteNamespace(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("namespaces.manage") {
		s.notAllowed(w, r, v, manageNamespacesNotAllowed)
		return
	}
	ns, ok := s.loadNamespace(w, r, v, proj)
	if !ok {
		return
	}
	dv := newDeleteNamespaceView(v, proj, ns, strings.TrimSpace(form.Get("confirm")))
	err := v.api.deleteNamespace(proj.ID, ns.ID, dv.confirm.value)
	const title = "Namespace not deleted."
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Namespace deleted.", message: "The cluster deleted it, with everything in it."})
		http.Redirect(w, r, proj.namespacesPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "confirmation_mismatch"):
		dv.confirm.err = "That isn't the namespace's name."
		dv.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	case hasCode(err, "namespace_in_use"):
		e, _ := asAPIError(err)
		for _, p := range e.fields {
			if id, ok := strings.CutPrefix(p.Location, "resource."); ok {
				dv.inUse = append(dv.inUse, apiNamedItem{ID: id, Name: p.Message})
			}
		}
		dv.failed = &alert{kind: noticeError, title: title,
			message: "Resources have objects in it, which the list below names: delete them first, or move their objects to another namespace."}
		status = http.StatusConflict
	case hasCode(err, "cluster_unavailable"), hasCode(err, "cluster_forbidden"):
		dv.failed, status = s.clusterFailed(v, err, title)
	case hasCode(err, "worker_timeout"):
		e, _ := asAPIError(err)
		dv.failed = &alert{kind: noticeWarning, title: "Namespace not deleted yet.",
			message:   sentence(e.detail) + " The cluster is still deleting it, and it stays in myLab until it's gone: delete it again later, which waits for it again.",
			requestID: e.requestID}
		status = e.status
	default:
		dv.failed, status = s.formFailed(w, r, err, title)
	}
	s.render(w, r, status, deleteNamespacePage(s.newPage(r, v, "Delete namespace"), dv))
}
