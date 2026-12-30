package web

import (
	"net/http"
	"net/url"
	"strings"
)

// newCISecretCookie carries a connection's webhook secret, which its
// creation or a replacement just made, to its page, which shows it once and
// deletes the cookie, as newGitSecretCookie does a repository's.
const newCISecretCookie = "new_ci_secret"

// newCISecret is a secret that was just made, in its cookie.
type newCISecret struct {
	ConnectionID string `json:"c"`
	Secret       string `json:"s"`
	Replaced     bool   `json:"r"`
}

// ciConnectionForm is the form that connects a forge, or changes a
// connection.
type ciConnectionForm struct {
	forge          string
	name, forgeURL formField
	failed         *alert
}

func newCIConnectionForm(forge string, values url.Values) ciConnectionForm {
	f := ciConnectionForm{
		forge: forge,
		forgeURL: formField{id: "forge-url", name: "forge_url", label: forgeLabel(forge) + "'s address", kind: "text",
			value: strings.TrimSpace(values.Get("forge_url")), verbatim: true, required: true,
			hint: "The address at which you open it in a browser, such as https://forgejo.example.com. The links to runs and jobs go only there."},
		name: formField{id: "name", name: "name", label: "Name", kind: "text", value: strings.TrimSpace(values.Get("name")),
			hint: "Optional: " + forgeLabel(forge) + " by default. A second connection of the forge needs another."},
	}
	if forge == forgeGitHub {
		f.forgeURL.hint = "https://github.com, or your GitHub Enterprise Server's address. The links to runs and jobs go only there."
		if !values.Has("forge_url") {
			f.forgeURL.value = "https://github.com"
		}
	}
	return f
}

// ciFormFailed puts err in the form, and returns the status to answer with.
func (s *server) ciFormFailed(w http.ResponseWriter, r *http.Request, f *ciConnectionForm, err error, title string) int {
	if errs, others := fieldProblems(err); len(errs) > 0 && len(others) == 0 {
		if n := setFieldErrors(errs, &f.name, &f.forgeURL); n == len(errs) {
			f.failed = &alert{kind: noticeError, title: title, message: fixBelow(n)}
			return statusOf(err)
		}
	}
	a, status := s.gitFailure(r, err)
	a.title = title
	passRetryAfter(w, err)
	f.failed = &a
	return status
}

// ciConnectionsView is the list of the connections.
type ciConnectionsView struct {
	project     apiProject
	connections []apiCIConnection
	canManage   bool
}

// ciConnectionView is a connection's page: the connection, its secret, once,
// after a post made it, and the form that changes it.
type ciConnectionView struct {
	project    apiProject
	connection apiCIConnection
	secret     *newCISecret
	form       ciConnectionForm
	canManage  bool
}

func (v ciConnectionView) path() string { return v.project.ciConnectionPath(v.connection.ID) }

// ciConnectionList serves GET /projects/{id}/ci-jobs/connections.
func (s *server) ciConnectionList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	list, err := v.api.ciConnections(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, ciConnectionsPage(s.newPage(r, v, "CI connections"),
		ciConnectionsView{project: proj, connections: list, canManage: v.perms.canInProject("git_bindings.manage")}))
}

// newCIConnection serves GET …/ci-jobs/connections/new?forge=: the form that
// connects the forge, GitHub unless the query names Forgejo.
func (s *server) newCIConnection(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	forge := forgeOfForm(r.URL.Query())
	s.render(w, r, http.StatusOK, newCIConnectionPage(s.newPage(r, v, "Connect "+forgeLabel(forge)), proj, newCIConnectionForm(forge, url.Values{})))
}

func forgeOfForm(values url.Values) string {
	if values.Get("forge") == forgeForgejo {
		return forgeForgejo
	}
	return forgeGitHub
}

// createCIConnection serves POST …/ci-jobs/connections/new: it makes the
// connection, and goes to its page, which shows its secret once.
func (s *server) createCIConnection(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := newCIConnectionForm(forgeOfForm(form), form)
	var c apiCIConnectionWithSecret
	err := v.api.call(http.MethodPost, ciAPIPath(proj.ID, "connections"),
		ciConnectionRequest{Forge: f.forge, ForgeURL: f.forgeURL.value, Name: f.name.value}, &c)
	switch {
	case err == nil:
		if s.setCISecret(w, newCISecret{ConnectionID: c.ID, Secret: c.WebhookSecret}) {
			http.Redirect(w, r, proj.ciConnectionPath(c.ID), http.StatusSeeOther) //nolint:gosec // G710: ciConnectionPath escapes the IDs, so the path stays below /projects/ on this site.
		}
	case isUnauthenticated(err) || refused(err):
		s.failPage(w, r, v, err)
	default:
		status := s.ciFormFailed(w, r, &f, err, forgeLabel(f.forge)+" not connected.")
		p := s.newPage(r, v, "Connect "+forgeLabel(f.forge))
		p.path = proj.newCIConnectionPath(f.forge)
		s.render(w, r, status, newCIConnectionPage(p, proj, f))
	}
}

// setCISecret puts n in its cookie, sealed, or answers a 500 and returns
// false.
func (s *server) setCISecret(w http.ResponseWriter, n newCISecret) bool {
	value, err := s.seal(newCISecretCookie, n)
	if err != nil {
		s.log.Error("can't seal a webhook secret", "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, s.cookie(newCISecretCookie, value, newTokenMaxAge))
	return true
}

// takeCISecret returns the secret that r's cookie carries for the
// connection with id, if it has one, and deletes the cookie.
func (s *server) takeCISecret(w http.ResponseWriter, r *http.Request, id string) *newCISecret {
	c, err := r.Cookie(s.cookieName(newCISecretCookie))
	if err != nil {
		return nil
	}
	http.SetCookie(w, s.cookie(newCISecretCookie, "", -1))
	var n newCISecret
	if !s.open(newCISecretCookie, c.Value, &n) || n.ConnectionID != id {
		return nil
	}
	return &n
}

// showCIConnection serves GET …/ci-jobs/connections/{connection_id}.
func (s *server) showCIConnection(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	c, err := v.api.ciConnection(proj.ID, r.PathValue("connection_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	cv := ciConnectionView{project: proj, connection: c, canManage: v.perms.canInProject("git_bindings.manage"),
		form: newCIConnectionForm(c.Forge, url.Values{"name": {c.Name}, "forge_url": {c.ForgeURL}})}
	if cv.canManage {
		cv.secret = s.takeCISecret(w, r, c.ID)
	}
	s.render(w, r, http.StatusOK, ciConnectionPage(s.newPage(r, v, c.Name), cv))
}

// updateCIConnection serves POST …/ci-jobs/connections/{connection_id}.
func (s *server) updateCIConnection(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("connection_id")
	c, err := v.api.ciConnection(proj.ID, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	f := newCIConnectionForm(c.Forge, form)
	err = v.api.call(http.MethodPatch, ciConnectionAPIPath(proj.ID, id), ciConnectionRequest{ForgeURL: f.forgeURL.value, Name: f.name.value}, nil)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Connection saved."})
		http.Redirect(w, r, proj.ciConnectionPath(id), http.StatusSeeOther) //nolint:gosec // G710: ciConnectionPath escapes the IDs, so the path stays below /projects/ on this site.
	case isUnauthenticated(err) || refused(err):
		s.failPage(w, r, v, err)
	default:
		status := s.ciFormFailed(w, r, &f, err, "Connection not saved.")
		s.render(w, r, status, ciConnectionPage(s.newPage(r, v, c.Name), ciConnectionView{project: proj, connection: c, form: f, canManage: true}))
	}
}

// ciConfirm is a page that asks before it changes a connection for good:
// replacing its secret, or deleting it.
type ciConfirm struct {
	title, action string
	danger        bool
	path          string
	project       apiProject
	connection    apiCIConnection
	failed        *alert
}

func replaceCISecret(proj apiProject, c apiCIConnection) ciConfirm {
	return ciConfirm{title: "Replace secret", action: "Replace secret", path: proj.ciConnectionPath(c.ID) + "/secret", project: proj, connection: c}
}

func deleteCIConnection(proj apiProject, c apiCIConnection) ciConfirm {
	return ciConfirm{title: "Delete connection", action: "Delete connection", danger: true, path: proj.ciConnectionPath(c.ID) + "/delete",
		project: proj, connection: c}
}

// ciConfirmForm returns the handler that serves the page of the change.
func (s *server) ciConfirmForm(change func(apiProject, apiCIConnection) ciConfirm) projectHandler {
	return func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		s.renderCIConfirm(w, r, v, proj, change, http.StatusOK, nil)
	}
}

func (s *server) renderCIConfirm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject,
	change func(apiProject, apiCIConnection) ciConfirm, status int, failed *alert) {
	c, err := v.api.ciConnection(proj.ID, r.PathValue("connection_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	cv := change(proj, c)
	cv.failed = failed
	s.render(w, r, status, ciConfirmPage(s.newPage(r, v, cv.title), cv))
}

// ciConfirmFailed answers a post of the change that failed with err.
func (s *server) ciConfirmFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject,
	change func(apiProject, apiCIConnection) ciConfirm, err error, title string) {
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = title
	passRetryAfter(w, err)
	s.renderCIConfirm(w, r, v, proj, change, status, &a)
}

// replaceCIConnectionSecret serves POST …/{connection_id}/secret: it makes a
// new secret, which the connection's page shows once.
func (s *server) replaceCIConnectionSecret(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	id := r.PathValue("connection_id")
	var c apiCIConnectionWithSecret
	if err := v.api.call(http.MethodPost, ciConnectionAPIPath(proj.ID, id)+"/secret", nil, &c); err != nil {
		s.ciConfirmFailed(w, r, v, proj, replaceCISecret, err, "Secret not replaced.")
		return
	}
	if s.setCISecret(w, newCISecret{ConnectionID: c.ID, Secret: c.WebhookSecret, Replaced: true}) {
		http.Redirect(w, r, proj.ciConnectionPath(id), http.StatusSeeOther) //nolint:gosec // G710: ciConnectionPath escapes the IDs, so the path stays below /projects/ on this site.
	}
}

// removeCIConnection serves POST …/{connection_id}/delete: it deletes the
// connection, with its runs.
func (s *server) removeCIConnection(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if err := v.api.call(http.MethodDelete, ciConnectionAPIPath(proj.ID, r.PathValue("connection_id")), nil, nil); err != nil {
		s.ciConfirmFailed(w, r, v, proj, deleteCIConnection, err, "Connection not deleted.")
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Connection deleted.", message: "Delete its webhook on the forge too."})
	http.Redirect(w, r, proj.ciConnectionsPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
}
