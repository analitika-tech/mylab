package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The messages of the 403 pages of the registries' pages, which say what
// each takes.
const (
	registriesNotAllowed     = "Seeing the project's registries requires the permission registries.read."
	addRegistryNotAllowed    = "Adding a registry requires the permission registries.create."
	updateRegistryNotAllowed = "Changing a registry requires the permission registries.update."
	deleteRegistryNotAllowed = "Deleting a registry requires the permission registries.delete."
)

// The codes of how a test of a registry's credentials went.
const (
	registryTestOK                 = "ok"
	registryTestAuthFailed         = "auth_failed"
	registryTestUnreachable        = "unreachable"
	registryTestTLSError           = "tls_error"
	registryTestTimeout            = "timeout"
	registryTestAddressNotAllowed  = "address_not_allowed"
	registryTestUnexpectedResponse = "unexpected_response"
)

// deleteRegistryWarning says what deleting a registry does, on its page and
// on the form that deletes it.
const deleteRegistryWarning = "The master forgets the registry and its password, and the project's deploys " +
	"no longer sign in to its host. It can't be undone."

// apiRegistry is a container registry of a project, whose credentials the
// master keeps for the project's deploys, as the API returns it: never with
// its password, which no page shows. The UI leaves out who created and last
// changed it: they're user IDs, which only the holders of users.read can
// look up.
type apiRegistry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// URL is https://, or http:// when it was given so, then the host and
	// the port, in lower case, and the path, if any, without a trailing
	// slash. Host is the URL's host, with its port if it has one, unique
	// in the project: what deploys match the registries of images with,
	// docker.io for Docker Hub's.
	URL      string `json:"url"`
	Host     string `json:"host"`
	Username string `json:"username"`
	// HasPassword says whether the registry has a password, which the
	// master keeps encrypted: always, since every registry is saved with
	// one.
	HasPassword bool `json:"has_password"`
	// Insecure says whether the URL is http://, over which the credentials
	// go in the clear.
	Insecure  bool      `json:"insecure"`
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is when the registry last changed, its password included.
	UpdatedAt time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiRegistryTest is how a test of a registry's credentials went: its
// code, such as ok or auth_failed, and what happened, for people, which
// never quotes what the registry sent. The API answers a test that failed
// with a 200 too.
type apiRegistryTest struct {
	OK      bool   `json:"ok"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// Insecure says whether the URL is http://, over which the credentials
	// went in the clear.
	Insecure bool `json:"insecure"`
}

// registryRequest is the body of POST /projects/{id}/registries, and of
// PATCH /projects/{id}/registries/{registry_id}, which the UI sends whole.
type registryRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Username    string `json:"username"`
	// Password is nil for a PATCH that keeps the stored password. A POST
	// always has one, even "", which the API refuses as empty.
	Password *string `json:"password,omitempty"`
}

// credentialsRequest is the body of POST /projects/{id}/registries/test:
// the credentials to test, as a registry would have them.
type credentialsRequest struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// registriesPath returns the path of the project's registries, below which
// are their pages, and registryPath that of the page of the registry with
// id.
func (p apiProject) registriesPath() string { return projectPath(p.ID) + "/registries" }
func (p apiProject) registryPath(id string) string {
	return p.registriesPath() + "/" + url.PathEscape(id)
}

// newRegistryPath returns the path of Add registry's form, which posts to
// registriesPath.
func (p apiProject) newRegistryPath() string { return p.registriesPath() + "/new" }

// apiRegistriesPath returns the path, in the API, of the registries of the
// project with id, and apiRegistryPath that of its registry with
// registryID.
func apiRegistriesPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/registries"
}

func apiRegistryPath(projectID, registryID string) string {
	return apiRegistriesPath(projectID) + "/" + url.PathEscape(registryID)
}

// registries returns the registries of the project with id, in the order
// of their IDs, which is the order that they were added in.
func (c *apiClient) registries(projectID string) ([]apiRegistry, error) {
	return listAll[apiRegistry](c, apiRegistriesPath(projectID))
}

// registry returns the registry with registryID of the project with
// projectID. One that doesn't exist, or that's another project's, is a 404
// registry_not_found.
func (c *apiClient) registry(projectID, registryID string) (apiRegistry, error) {
	var g apiRegistry
	err := c.call(http.MethodGet, apiRegistryPath(projectID, registryID), nil, &g)
	return g, err
}

// createRegistry adds a registry to the project with projectID. It doesn't
// test the credentials.
func (c *apiClient) createRegistry(projectID string, in registryRequest) (apiRegistry, error) {
	var g apiRegistry
	err := c.call(http.MethodPost, apiRegistriesPath(projectID), in, &g)
	return g, err
}

// testCredentials signs in to a registry with credentials, as the project
// with projectID would have them, and returns how it went. It saves
// nothing.
func (c *apiClient) testCredentials(projectID string, in credentialsRequest) (apiRegistryTest, error) {
	var res apiRegistryTest
	err := c.call(http.MethodPost, apiRegistriesPath(projectID)+"/test", in, &res)
	return res, err
}

// updateRegistry changes the registry with registryID of the project with
// projectID.
func (c *apiClient) updateRegistry(projectID, registryID string, in registryRequest) error {
	return c.call(http.MethodPatch, apiRegistryPath(projectID, registryID), in, nil)
}

// testRegistry signs in to the registry with registryID of the project with
// projectID, with its stored credentials, and returns how it went.
func (c *apiClient) testRegistry(projectID, registryID string) (apiRegistryTest, error) {
	var res apiRegistryTest
	err := c.call(http.MethodPost, apiRegistryPath(projectID, registryID)+"/test", nil, &res)
	return res, err
}

// deleteRegistry deletes the registry with registryID of the project with
// projectID.
func (c *apiClient) deleteRegistry(projectID, registryID string) error {
	return c.call(http.MethodDelete, apiRegistryPath(projectID, registryID), nil, nil)
}

// connectionHint says how the registry's credentials go over the network,
// under its connection's status on its page.
func (g apiRegistry) connectionHint() string {
	if g.Insecure {
		return "Its URL is http://, so the credentials go over the network in the clear: " +
			"fit only for a registry on a network that the master trusts."
	}
	return "Its URL is https://, so the credentials go over the network encrypted."
}

// passwordState says whether a registry has a password: "Set" or "Not
// set".
func passwordState(has bool) string {
	if has {
		return "Set"
	}
	return "Not set"
}

// pageRegistry is the registry that a registry's page, or the form that
// deletes it, is about.
type pageRegistry struct {
	apiRegistry
	project apiProject
}

// path, testPath and deletePath return the paths of the registry's page, of
// the form that tests it, and of the form that deletes it.
func (g pageRegistry) path() string       { return g.project.registryPath(g.ID) }
func (g pageRegistry) testPath() string   { return g.path() + "/test" }
func (g pageRegistry) deletePath() string { return g.path() + "/delete" }

// summary says what the registry is, under its name on the form that
// deletes it: "https://ghcr.io/example-org, as deploy-bot".
func (g pageRegistry) summary() string {
	return g.URL + ", as " + g.Username
}

// registryListView is the list of a project's registries, with Add registry
// for those who may add one.
type registryListView struct {
	project    apiProject
	registries []apiRegistry
	canAdd     bool
}

// empty is what the list says when it has no registries.
func (v registryListView) empty() string {
	if v.canAdd {
		return "The project has no registries yet. Add one for each private registry that the project's deploys pull images from."
	}
	return "The project has no registries yet."
}

// registryForm is the form of a registry: Add registry's, which tests the
// credentials or adds the registry, and a registry's page's, which changes
// it, for those who may. Its password field is always empty: no page shows
// a password, not even one that the form posted.
type registryForm struct {
	// action is the path that the form posts to.
	action                                     string
	name, description, url, username, password formField
	// notice is how the test of the form's credentials went, or what the
	// form's post failed with, or nil.
	notice *alert
}

// newRegistryForm returns the form of a registry, which posts to action,
// with name, description, rawURL and username: Add registry's, whose
// password is required, or, if saved, a registry's page's, whose password
// is a new one, which the API needs only for some changes of the URL.
func newRegistryForm(action string, saved bool, name, description, rawURL, username string) registryForm {
	pf := newProjectForm(name, description)
	f := registryForm{
		action:      action,
		name:        pf.name,
		description: pf.description,
		url: formField{
			id: "url", name: "url", label: "URL", kind: "text", value: rawURL,
			autocomplete: "off", verbatim: true, inputMode: "url", required: true,
			hint: "The registry's host, with its port if it has one, and a path if you like, such as ghcr.io/example-org. " +
				"Without a scheme, it's https://; http:// sends the credentials in the clear.",
		},
		username: formField{
			id: "username", name: "username", label: "Username", kind: "text", value: username,
			autocomplete: "off", verbatim: true, required: true,
			hint: "The user that the master signs in to the registry as.",
		},
		password: formField{
			id: "password", name: "password", label: "Password", kind: "password",
			autocomplete: "new-password", required: true,
			hint: "The password, or an access token, that the master signs in with. It's stored encrypted, and no page shows it.",
		},
	}
	f.name.hint = "Up to 100 characters, unique in the project."
	if saved {
		f.password.label = "New password"
		f.password.required = false
		f.password.hint = "Leave it empty to keep the stored one. A change of the URL's host or port, or of its scheme to http://, needs it again."
	}
	return f
}

// typeAgain says, under the form's password, to type it again, if the post
// that the form answers had one, posted: the page doesn't show it.
func (f *registryForm) typeAgain(posted string) {
	if posted == "" {
		return
	}
	if f.password.required {
		f.password.hint = "Type the password again: no page shows one, not even the one that you just typed."
		return
	}
	f.password.hint = "Type the new password again, if you're changing it: no page shows one, not even the one that you just typed."
}

// fields returns the form's fields, whose names are those of the API's
// body.
func (f *registryForm) fields() []*formField {
	return []*formField{&f.name, &f.description, &f.url, &f.username, &f.password}
}

// newRegistryView is Add registry's form, in its project.
type newRegistryView struct {
	project apiProject
	form    registryForm
}

// registryView is a registry's page: Test registry, which everyone who
// sees the page may use; what the registry is; the form of the registry,
// for those who may change it; and the way to delete it, for those who
// may.
type registryView struct {
	registry pageRegistry
	// form is the registry's form, or nil for those who may only see it.
	form      *registryForm
	canDelete bool
	// failed is what a post of Test registry failed with, or nil.
	failed *alert
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// newRegistryPageView returns the page of g, for v: with its form, filled
// with name, description, rawURL and username, if v may change it.
func newRegistryPageView(v *viewer, g pageRegistry, name, description, rawURL, username string) registryView {
	rv := registryView{registry: g, canDelete: v.perms.canInProject("registries.delete")}
	if v.perms.canInProject("registries.update") {
		f := newRegistryForm(g.path(), true, name, description, rawURL, username)
		rv.form = &f
	}
	return rv
}

// newRegistryPageViewOf returns the page of g, for v, with its form, if v
// may change it, filled with the registry as it is.
func newRegistryPageViewOf(v *viewer, g pageRegistry) registryView {
	return newRegistryPageView(v, g, g.Name, g.Description, g.URL, g.Username)
}

// deleteRegistryView is the form that deletes a registry, and what its post
// failed with.
type deleteRegistryView struct {
	registry pageRegistry
	failed   *alert
}

// registryTestTitles are the titles of the notices of a registry's test, by
// its code.
var registryTestTitles = map[string]string{
	registryTestOK:                 "Credentials accepted.",
	registryTestAuthFailed:         "Credentials refused.",
	registryTestUnreachable:        "Registry unreachable.",
	registryTestTLSError:           "TLS handshake failed.",
	registryTestTimeout:            "Registry timed out.",
	registryTestAddressNotAllowed:  "Address not allowed.",
	registryTestUnexpectedResponse: "Unexpected answer.",
}

// registryTestAdvice says what to check after a registry's test that
// failed, by its code.
var registryTestAdvice = map[string]string{
	registryTestAuthFailed:  "Check the username, and the password or access token.",
	registryTestUnreachable: "Check the URL's host and port, and that the master can reach the registry.",
	registryTestTLSError: "Check the registry's certificate. A registry that serves only http:// needs a URL " +
		"that starts with http://.",
	registryTestTimeout:            "Check the URL's host and port, and that no firewall drops the master's connections.",
	registryTestAddressNotAllowed:  "Give the registry's address on the network, such as its host name, rather than localhost.",
	registryTestUnexpectedResponse: "Check that the URL is a container registry's, which answers /v2/.",
}

// tested returns the notice of a registry's test that answered with res:
// titled by its code, with what happened, what to check should it have
// failed, and its code. A test of an http:// registry that sent the
// credentials, which the registry then accepted or refused, says that they
// went in the clear; one that succeeded is a warning then.
func tested(res apiRegistryTest) alert {
	a := alert{kind: noticeSuccess, title: registryTestTitles[res.Code], message: sentence(res.Message), code: res.Code}
	switch {
	case !res.OK:
		a.kind = noticeError
		if a.title == "" || res.Code == registryTestOK {
			a.title = "Credentials not accepted."
		}
		if advice := registryTestAdvice[res.Code]; advice != "" {
			a.message = strings.TrimSpace(a.message + " " + advice)
		}
	case res.Insecure:
		a.kind = noticeWarning
	}
	if a.title == "" {
		a.title = registryTestTitles[registryTestOK]
	}
	if res.Insecure && (res.OK || res.Code == registryTestAuthFailed) {
		a.message = strings.TrimSpace(a.message + " The URL is http://, so the credentials went over the network in the clear.")
	}
	return a
}

// registryFailed returns the notice above f, a registry's form whose post
// failed with err, titled title, and the status to answer with. It puts the
// errors of the form's fields under them: a name, or a URL's host, that
// another registry of the project has, and the errors of the API's
// validation, among them the password's that a change of the URL needs.
// Any other error gets formFailed's notice: the API refuses a registry for
// nothing else.
func (s *server) registryFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *registryForm) (*alert, int) {
	switch {
	case hasCode(err, "registry_name_taken"):
		f.name.err = fieldError(f.name.label, "is taken")
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusConflict
	case hasCode(err, "registry_host_taken"):
		f.url.err = fieldError(f.url.label, "has a host that another registry of the project has")
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusConflict
	}
	return s.formFailed(w, r, err, title, f.fields()...)
}

// loadRegistry returns the registry of proj whose ID the path has. Should
// the API fail, as for a registry that doesn't exist, it answers with
// failPage, and ok is false.
func (s *server) loadRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (g pageRegistry, ok bool) {
	got, err := v.api.registry(proj.ID, r.PathValue("registry_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return pageRegistry{}, false
	}
	return pageRegistry{apiRegistry: got, project: proj}, true
}

// renderNewRegistry renders nv, Add registry's form, with status. A post
// renders it too, at the path of the registries, whose page is their list:
// the theme switch sends the browser to the form instead, empty.
func (s *server) renderNewRegistry(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newRegistryView) {
	p := s.newPage(r, v, "Add registry")
	p.path = nv.project.newRegistryPath()
	s.render(w, r, status, newRegistryPage(p, nv))
}

// renderRegistry renders rv, a registry's page, with status. A post that
// failed renders it too, at the post's path, which may have no page: the
// theme switch sends the browser back to the registry's page instead.
func (s *server) renderRegistry(w http.ResponseWriter, r *http.Request, v *viewer, status int, rv registryView) {
	rv.notes = projectNotesAbout(v, "registry", rv.registry.ID, "this registry", rv.registry.Notes)
	p := s.newPage(r, v, rv.registry.Name)
	p.path = rv.registry.path()
	s.render(w, r, status, registryPage(p, rv))
}

// registryList serves GET /projects/{id}/registries: the project's
// registries, with Add registry for those who may add one.
func (s *server) registryList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("registries.read") {
		s.notAllowed(w, r, v, registriesNotAllowed)
		return
	}
	list, err := v.api.registries(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := registryListView{project: proj, registries: list, canAdd: v.perms.canInProject("registries.create")}
	s.render(w, r, http.StatusOK, registryListPage(s.newPage(r, v, "Registries"), lv))
}

// newRegistry serves GET /projects/{id}/registries/new: the form that adds
// a registry.
func (s *server) newRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("registries.create") {
		s.notAllowed(w, r, v, addRegistryNotAllowed)
		return
	}
	f := newRegistryForm(proj.registriesPath(), false, "", "", "", "")
	s.renderNewRegistry(w, r, v, http.StatusOK, newRegistryView{project: proj, form: f})
}

// createRegistry serves POST /projects/{id}/registries, which Add
// registry's form posts with one of its buttons. Test credentials, the
// form's first, which Enter presses too, tests the credentials, and
// answers the form again, with how it went. Add registry adds the
// registry, and sends the browser to its page. The password goes to the
// API, and nowhere else: the form that answers is without it.
func (s *server) createRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("registries.create") {
		s.notAllowed(w, r, v, addRegistryNotAllowed)
		return
	}
	f := newRegistryForm(proj.registriesPath(), false,
		form.Get("name"), lineFeeds(form.Get("description")), form.Get("url"), form.Get("username"))
	password := form.Get("password")
	f.typeAgain(password)
	if form.Has("test") {
		s.testNewRegistry(w, r, v, proj, f, password)
		return
	}
	g, err := v.api.createRegistry(proj.ID, registryRequest{
		Name: f.name.value, Description: f.description.value, URL: f.url.value, Username: f.username.value, Password: &password,
	})
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Registry added."})
		http.Redirect(w, r, proj.registryPath(g.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and registryPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	f.notice, status = s.registryFailed(w, r, err, "Registry not added.", &f)
	s.renderNewRegistry(w, r, v, status, newRegistryView{project: proj, form: f})
}

// testNewRegistry answers f, Add registry's form, which Test credentials
// posted with password, with how the test of its credentials went, above
// it.
func (s *server) testNewRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, f registryForm, password string) {
	res, err := v.api.testCredentials(proj.ID, credentialsRequest{URL: f.url.value, Username: f.username.value, Password: password})
	status := http.StatusOK
	switch {
	case err == nil:
		a := tested(res)
		f.notice = &a
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		f.notice, status = s.registryFailed(w, r, err, "Credentials not tested.", &f)
	}
	s.renderNewRegistry(w, r, v, status, newRegistryView{project: proj, form: f})
}

// showRegistry serves GET /projects/{id}/registries/{registry_id}: what the
// registry is, without its password; Test registry; the form of the
// registry, for the holders of registries.update; and the way to delete
// it, for those of registries.delete.
func (s *server) showRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("registries.read") {
		s.notAllowed(w, r, v, registriesNotAllowed)
		return
	}
	g, ok := s.loadRegistry(w, r, v, proj)
	if !ok {
		return
	}
	s.renderRegistry(w, r, v, http.StatusOK, newRegistryPageViewOf(v, g))
}

// updateRegistry serves POST /projects/{id}/registries/{registry_id}: it
// changes the registry, with the new password, if the form has one, and
// sends the browser back to its page. Without one, the registry keeps its
// stored password, unless the URL's host changes, or its scheme to
// http://, which the API refuses.
func (s *server) updateRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("registries.update") {
		s.notAllowed(w, r, v, updateRegistryNotAllowed)
		return
	}
	g, ok := s.loadRegistry(w, r, v, proj)
	if !ok {
		return
	}
	rv := newRegistryPageView(v, g, form.Get("name"), lineFeeds(form.Get("description")), form.Get("url"), form.Get("username"))
	f := rv.form
	in := registryRequest{Name: f.name.value, Description: f.description.value, URL: f.url.value, Username: f.username.value}
	password := form.Get("password")
	if password != "" {
		in.Password = &password
	}
	err := v.api.updateRegistry(proj.ID, g.ID, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Registry saved."})
		http.Redirect(w, r, g.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and registryPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	f.typeAgain(password)
	var status int
	f.notice, status = s.registryFailed(w, r, err, "Registry not saved.", f)
	s.renderRegistry(w, r, v, status, rv)
}

// testRegistry serves POST /projects/{id}/registries/{registry_id}/test: it
// tests the registry's stored credentials, and sends the browser back to
// its page, with a notice of how it went.
func (s *server) testRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("registries.read") {
		s.notAllowed(w, r, v, registriesNotAllowed)
		return
	}
	id := r.PathValue("registry_id")
	res, err := v.api.testRegistry(proj.ID, id)
	switch {
	case err == nil:
		s.setFlash(w, tested(res))
		http.Redirect(w, r, proj.registryPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and registryPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	g, ok := s.loadRegistry(w, r, v, proj)
	if !ok {
		return
	}
	rv := newRegistryPageViewOf(v, g)
	rv.failed = &a
	s.renderRegistry(w, r, v, status, rv)
}

// deleteRegistryForm serves GET
// /projects/{id}/registries/{registry_id}/delete: the form that deletes the
// registry.
func (s *server) deleteRegistryForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("registries.delete") {
		s.notAllowed(w, r, v, deleteRegistryNotAllowed)
		return
	}
	g, ok := s.loadRegistry(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteRegistryPage(s.newPage(r, v, "Delete registry"), deleteRegistryView{registry: g}))
}

// deleteRegistry serves POST /projects/{id}/registries/{registry_id}/delete:
// it deletes the registry, and sends the browser to the list of
// registries.
func (s *server) deleteRegistry(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("registries.delete") {
		s.notAllowed(w, r, v, deleteRegistryNotAllowed)
		return
	}
	g, ok := s.loadRegistry(w, r, v, proj)
	if !ok {
		return
	}
	err := v.api.deleteRegistry(proj.ID, g.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Registry deleted."})
		http.Redirect(w, r, proj.registriesPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deleteRegistryView{registry: g}
	var status int
	dv.failed, status = s.formFailed(w, r, err, "Registry not deleted.")
	s.render(w, r, status, deleteRegistryPage(s.newPage(r, v, "Delete registry"), dv))
}
