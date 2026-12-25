package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// newGitSecretCookie carries a repository's webhook secret, which its
// creation or a rotation just made, from the form's post to the
// repository's page, which shows it once and deletes the cookie. It's
// sealed as newTokenCookie is, with its own name as the additional data.
const newGitSecretCookie = "new_git_secret"

// newGitSecret is a webhook secret that was just made, in its cookie: its
// repository, the secret, and whether a rotation made it.
type newGitSecret struct {
	RepositoryID string `json:"r"`
	Secret       string `json:"s"`
	Rotated      bool   `json:"o"`
}

// managesGit returns h, the handler of a page under adminGitPath, for the
// holders of git_repositories.manage. The others get the 403 page, without
// a call to the API.
func (s *server) managesGit(h viewerHandler) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !v.perms.can("git_repositories.manage") {
			s.notAllowed(w, r, v, gitReposNotAllowed)
			return
		}
		h(w, r, v)
	})
}

// gitRepoForm is the form that connects a repository, or changes one.
type gitRepoForm struct {
	name, url, branch, httpsUser, httpsToken, poll formField
	auth                                           radioField
	// editing is the form of a repository that exists, whose fields have
	// its values.
	editing bool
	failed  *alert
}

// gitAuthChoices are the credentials that a repository may have.
var gitAuthChoices = []radioChoice{
	{value: gitAuthSSHKey, label: "SSH key", hint: "mylab makes a key of the repository's own, whose public key you add on the forge as a read-only deploy key. The only choice for an ssh:// URL."},
	{value: gitAuthHTTPS, label: "HTTPS user and token", hint: "A user, and a token that can read the repository, such as a forge's access token."},
	{value: gitAuthNone, label: "None", hint: "A public repository, over HTTPS."},
}

// newGitRepoForm returns the form, with values, those that a post sent:
// none for Connect repository's empty form. editing is Edit repository's.
func newGitRepoForm(values url.Values, editing bool) gitRepoForm {
	f := gitRepoForm{
		editing: editing,
		url: formField{
			id: "url", name: "url", label: "URL", kind: "text", value: strings.TrimSpace(values.Get("url")), verbatim: true, required: true,
			hint: "ssh://git@host:2222/org/repo.git, git@host:org/repo.git or https://host/org/repo.git, without a password or a token.",
		},
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: strings.TrimSpace(values.Get("name")), verbatim: true,
			hint: "Optional. Lower-case letters, digits and hyphens, starting with a letter: by default, the URL's last part, without .git.",
		},
		branch: formField{
			id: "branch", name: "branch", label: "Branch", kind: "text", value: strings.TrimSpace(values.Get("branch")), verbatim: true,
			hint: "Optional. main by default.",
		},
		auth: radioField{
			id: "auth", name: "auth", label: "Credentials", choices: gitAuthChoices, value: values.Get("auth"),
			hint: "mylab stores the SSH key and the token encrypted, and no page shows them.",
		},
		httpsUser: formField{
			id: "https-username", name: "https_username", label: "HTTPS user", kind: "text", value: strings.TrimSpace(values.Get("https_username")),
			verbatim: true, autocomplete: "off", hint: "For HTTPS user and token only.",
		},
		httpsToken: formField{
			id: "https-token", name: "https_token", label: "HTTPS token", kind: "password", autocomplete: "new-password",
			hint: "For HTTPS user and token only.",
		},
		poll: formField{
			id: "poll-interval", name: "poll_interval_seconds", label: "Poll interval (seconds)", kind: "text", inputMode: "numeric",
			value: strings.TrimSpace(values.Get("poll_interval_seconds")),
			hint:  "Optional. How often mylab asks the forge for the branch's head: 300 by default, 0 for never, or 60 to 86400.",
		},
	}
	if !slices.ContainsFunc(gitAuthChoices, func(c radioChoice) bool { return c.value == f.auth.value }) {
		f.auth.value = gitAuthSSHKey
	}
	if editing {
		f.name.required, f.branch.required, f.poll.required = true, true, true
		f.name.hint = "Lower-case letters, digits and hyphens, starting with a letter."
		f.branch.hint = ""
		f.poll.hint = "How often mylab asks the forge for the branch's head: 0 for never, or 60 to 86400."
		f.auth.hint = "Changing to SSH key makes a new key, which you add on the forge again."
		f.httpsToken.hint = "Leave it empty to keep the stored one. Another host, port or scheme of the URL needs it again."
	}
	if values.Get("https_token") != "" {
		// Secrets never come back (docs/GUIDE.md).
		f.httpsToken.hint = "Type the token again: no page shows one, not even the one that you just typed."
	}
	return f
}

// gitRepoFormOf returns Edit repository's form, with repo's values.
func gitRepoFormOf(repo apiGitRepository) gitRepoForm {
	return newGitRepoForm(url.Values{
		"name": {repo.Name}, "url": {repo.URL}, "branch": {repo.Branch}, "auth": {repo.Auth},
		"https_username": {str(repo.HTTPSUsername)}, "poll_interval_seconds": {strconv.Itoa(repo.PollIntervalSeconds)},
	}, true)
}

// request returns the API's body of the form, or false, with the error
// under its field, for a poll interval that isn't a number. The HTTPS
// user and token go only with auth https, so that a user left in the field
// doesn't make the API refuse the others.
func (f *gitRepoForm) request(token string) (gitRepositoryRequest, bool) {
	in := gitRepositoryRequest{Name: f.name.value, URL: f.url.value, Branch: f.branch.value, Auth: f.auth.value}
	if f.auth.value == gitAuthHTTPS {
		user := f.httpsUser.value
		in.HTTPSUsername, in.HTTPSToken = &user, token
	}
	if f.poll.value != "" {
		n, err := strconv.Atoi(f.poll.value)
		if err != nil {
			f.poll.err = "Poll interval isn't a number of seconds: 0, for never, or 60 to 86400."
			return in, false
		}
		in.PollIntervalSeconds = &n
	}
	return in, true
}

// setErrors puts the errors of err's fields under the form's fields, and
// returns how many it put, and whether they're all of err's.
func (f *gitRepoForm) setErrors(err error) (int, bool) {
	errs, others := fieldProblems(err)
	if len(errs) == 0 || len(others) > 0 {
		return 0, false
	}
	n := setFieldErrors(errs, &f.name, &f.url, &f.branch, &f.httpsUser, &f.httpsToken, &f.poll)
	if msg, ok := errs[f.auth.name]; ok {
		f.auth.err = fieldError(f.auth.label, msg)
		n++
	}
	return n, n == len(errs)
}

// fieldProblems returns the errors of err's fields, by the name of the
// field in the request's body, whatever its code: a 422 validation_failed,
// or another problem that names a field, such as a 409
// git_repository_name_taken. Errors elsewhere are in others.
func fieldProblems(err error) (fields map[string]string, others []fieldProblem) {
	e, ok := asAPIError(err)
	if !ok || e.status != http.StatusUnprocessableEntity && e.status != http.StatusConflict {
		return nil, nil
	}
	fields = map[string]string{}
	for _, p := range e.fields {
		name, isField := strings.CutPrefix(p.Location, "body.")
		if !isField || name == "" || strings.ContainsAny(name, ".[") {
			others = append(others, p)
			continue
		}
		if _, dup := fields[name]; !dup {
			fields[name] = p.Message
		}
	}
	return fields, others
}

// failed sets the form's notice, titled title, for err, and returns the
// status to answer with: the errors of its fields under them, or the
// failure's notice.
func (s *server) gitRepoFormFailed(w http.ResponseWriter, r *http.Request, f *gitRepoForm, err error, title string) int {
	if n, all := f.setErrors(err); all {
		f.failed = &alert{kind: noticeError, title: title, message: fixBelow(n)}
		return statusOf(err)
	}
	a, status := s.gitFailure(r, err)
	if status == http.StatusConflict || status == http.StatusUnprocessableEntity {
		a.title = title
	}
	passRetryAfter(w, err)
	f.failed = &a
	return status
}

// errorCount returns how many of the form's fields have an error.
func (f gitRepoForm) errorCount() int {
	n := 0
	for _, e := range []string{f.name.err, f.url.err, f.branch.err, f.httpsUser.err, f.httpsToken.err, f.poll.err, f.auth.err} {
		if e != "" {
			n++
		}
	}
	return n
}

// gitRepoList serves GET /admin/git: the repositories, with Connect
// repository.
func (s *server) gitRepoList(w http.ResponseWriter, r *http.Request, v *viewer) {
	repos, err := v.api.gitRepositories()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, gitRepoListPage(s.newPage(r, v, "Git"), repos))
}

// newGitRepo serves GET /admin/git/new: Connect repository's form.
func (s *server) newGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.render(w, r, http.StatusOK, newGitRepoPage(s.newPage(r, v, "Connect repository"), newGitRepoForm(url.Values{}, false)))
}

// createGitRepo serves POST /admin/git/new: it connects the repository, and
// goes to its page, which shows its webhook's secret once, from a sealed
// cookie, with its deploy key and its webhook's URL.
func (s *server) createGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := newGitRepoForm(form, false)
	in, valid := f.request(form.Get("https_token"))
	status := http.StatusUnprocessableEntity
	if valid {
		repo, err := v.api.createGitRepository(in)
		if err == nil {
			if !s.setGitSecret(w, newGitSecret{RepositoryID: repo.ID, Secret: repo.WebhookSecret}) {
				return
			}
			s.setFlash(w, alert{kind: noticeSuccess, title: "Repository connected.", message: "Set it up on the forge, as below."})
			http.Redirect(w, r, gitRepoPath(repo.ID), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
			return
		}
		if isUnauthenticated(err) || refused(err) {
			s.failPage(w, r, v, err)
			return
		}
		status = s.gitRepoFormFailed(w, r, &f, err, "Repository not connected.")
	} else {
		f.failed = &alert{kind: noticeError, title: "Repository not connected.", message: fixBelow(f.errorCount())}
	}
	s.render(w, r, status, newGitRepoPage(s.newPage(r, v, "Connect repository"), f))
}

// setGitSecret puts n in its cookie, sealed, or answers a 500 and returns
// false.
func (s *server) setGitSecret(w http.ResponseWriter, n newGitSecret) bool {
	value, err := s.seal(newGitSecretCookie, n)
	if err != nil {
		s.log.Error("can't seal a webhook secret", "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, s.cookie(newGitSecretCookie, value, newTokenMaxAge))
	return true
}

// takeGitSecret returns the secret that r's cookie carries for the
// repository with id, if it has one, and deletes the cookie, so that the
// secret shows once.
func (s *server) takeGitSecret(w http.ResponseWriter, r *http.Request, id string) *newGitSecret {
	c, err := r.Cookie(s.cookieName(newGitSecretCookie))
	if err != nil {
		return nil
	}
	http.SetCookie(w, s.cookie(newGitSecretCookie, "", -1))
	var n newGitSecret
	if !s.open(newGitSecretCookie, c.Value, &n) || n.RepositoryID != id {
		return nil
	}
	return &n
}

// gitRepoView is a repository's page: the repository, its new webhook
// secret, if a post just made one, its deliveries, a page of them, the
// platform's bindings, the projects' bindings of it, and Edit
// repository's form.
type gitRepoView struct {
	repo   apiGitRepository
	secret *newGitSecret
	// failed is the notice of a post that failed, above the page.
	failed *alert
	// deliveries are a page of its deliveries, which starts at cursor, ""
	// for the first, and next is the cursor of the next, or "".
	deliveries   []apiGitDelivery
	cursor, next string
	docs         platformBindingView
	playbooks    platformBindingView
	projects     []projectBindingRow
	form         gitRepoForm
}

// platformBindingView is one of the platform's bindings on a repository's
// page: the company docs' or the platform's playbooks'.
type platformBindingView struct {
	repoID string
	// name is the binding's in the paths, docs or playbooks, and title what
	// it binds.
	name, title string
	// allowed is false for a viewer who may not set it up.
	allowed bool
	// binding is the binding, when it reads this repository; elsewhere is
	// the repository that it reads instead, or nil, and elsewhereName its
	// name, if the page could read it.
	binding       *apiGitBinding
	elsewhere     string
	elsewhereName string
	// path is the form's folder, which creates the binding, and failed the
	// notice of a post about the binding that failed.
	path   formField
	failed *alert
}

// projectBindingRow is a project's binding of the repository.
type projectBindingRow struct {
	binding               apiGitBinding
	projectID, projectRef string
}

// projectSettingsGitPath returns the path of the Git settings of the
// project with id.
func projectSettingsGitPath(id string) string { return projectPath(id) + "/settings/git" }

// platformBindingNames are the platform's bindings by their path's name:
// the binding's title, its default folder, and the permission that sets
// it up.
var platformBindingNames = map[string]struct{ title, folder, permission string }{
	"docs":      {"Company docs", "docs/", "git_repositories.manage"},
	"playbooks": {"Platform playbooks", "playbooks/", "platform_playbooks.manage"},
}

// newPlatformBindingView returns the view of the platform's binding named
// name on the page of repoID, for v.
func newPlatformBindingView(v *viewer, repoID, name string) platformBindingView {
	b := platformBindingNames[name]
	return platformBindingView{
		repoID: repoID, name: name, title: b.title, allowed: v.perms.can(b.permission),
		path: formField{
			id: "path-" + name, name: "path", label: "Folder", kind: "text", verbatim: true,
			hint: "Optional. " + b.folder + " by default, from the repository's root; / for the root itself.",
		},
	}
}

// basePath is the path of the binding's forms.
func (b platformBindingView) basePath() string {
	return gitRepoPath(b.repoID) + "/bindings/" + b.name
}

// loadGitRepoView loads what repo's page shows, for v, with the page of
// its deliveries that starts at cursor.
func (s *server) loadGitRepoView(v *viewer, repo apiGitRepository, cursor string) (gitRepoView, error) {
	gv := gitRepoView{repo: repo, cursor: cursor, form: gitRepoFormOf(repo)}
	page, err := v.api.gitDeliveries(repo.ID, cursor)
	if err != nil {
		return gv, err
	}
	gv.deliveries, gv.next = page.Items, str(page.NextCursor)
	gv.docs = newPlatformBindingView(v, repo.ID, "docs")
	gv.playbooks = newPlatformBindingView(v, repo.ID, "playbooks")
	for _, pb := range []*platformBindingView{&gv.docs, &gv.playbooks} {
		if !pb.allowed {
			continue
		}
		b, err := v.api.gitBinding(bindingTarget{platform: pb.name})
		switch {
		case hasCode(err, "git_binding_not_found"):
			continue
		case err != nil:
			return gv, err
		case b.RepositoryID == repo.ID:
			pb.binding = &b
		default:
			pb.elsewhere = b.RepositoryID
			if other, err := v.api.gitRepository(b.RepositoryID); err == nil {
				pb.elsewhereName = other.Name
			}
		}
	}
	bindings, err := v.api.gitBindings(repo.ID)
	if err != nil {
		return gv, err
	}
	names := map[string]string{}
	if projects, err := v.api.projects(); err == nil {
		for _, p := range projects {
			names[p.ID] = p.Name
		}
	} else {
		s.log.Warn("can't list the projects for a repository's bindings", "error", err.Error())
	}
	for _, b := range bindings {
		if b.Kind != bindingProject || b.ProjectID == nil {
			continue
		}
		gv.projects = append(gv.projects, projectBindingRow{binding: b, projectID: *b.ProjectID, projectRef: names[*b.ProjectID]})
	}
	return gv, nil
}

// deliveriesPath returns the path of the repository's page whose
// deliveries start at cursor.
func (v gitRepoView) deliveriesPath(cursor string) string {
	p := gitRepoPath(v.repo.ID)
	if cursor != "" {
		p += "?" + url.Values{"cursor": {cursor}}.Encode()
	}
	return p + "#deliveries"
}

// showGitRepo serves GET /admin/git/{repository_id}: the repository, with
// its webhook's new secret once, after its creation or a rotation.
func (s *server) showGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	id := r.PathValue("repository_id")
	repo, err := v.api.gitRepository(id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	gv, err := s.loadGitRepoView(v, repo, r.URL.Query().Get("cursor"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	gv.secret = s.takeGitSecret(w, r, id)
	s.render(w, r, http.StatusOK, gitRepoPage(s.newPage(r, v, repo.Name), gv))
}

// renderGitRepo renders the page of the repository with id, after a post
// that failed, with status: change sets what failed in the view. The
// theme switch goes to the page.
func (s *server) renderGitRepo(w http.ResponseWriter, r *http.Request, v *viewer, status int, change func(*gitRepoView)) {
	id := r.PathValue("repository_id")
	repo, err := v.api.gitRepository(id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	gv, err := s.loadGitRepoView(v, repo, "")
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	change(&gv)
	p := s.newPage(r, v, repo.Name)
	p.path = gitRepoPath(id)
	s.render(w, r, status, gitRepoPage(p, gv))
}

// gitPostFailed answers a post about the repository that failed with err:
// the sign-in, or the error page, for what no form fixes, and else the
// repository's page, with the failure's notice where set puts it.
func (s *server) gitPostFailed(w http.ResponseWriter, r *http.Request, v *viewer, err error, title string, set func(*gitRepoView, *alert)) {
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	if title != "" {
		a.title = title
	}
	passRetryAfter(w, err)
	s.renderGitRepo(w, r, v, status, func(gv *gitRepoView) { set(gv, &a) })
}

// atTop puts a notice above the repository's page.
func atTop(gv *gitRepoView, a *alert) { gv.failed = a }

// updateGitRepo serves POST /admin/git/{repository_id}: Edit repository's
// form, which sends every field, and changes those that differ.
func (s *server) updateGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("repository_id")
	f := newGitRepoForm(form, true)
	in, valid := f.request(form.Get("https_token"))
	status := http.StatusUnprocessableEntity
	if valid {
		_, err := v.api.updateGitRepository(id, in)
		if err == nil {
			s.setFlash(w, alert{kind: noticeSuccess, title: "Repository saved."})
			http.Redirect(w, r, gitRepoPath(id), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
			return
		}
		if isUnauthenticated(err) || refused(err) {
			s.failPage(w, r, v, err)
			return
		}
		status = s.gitRepoFormFailed(w, r, &f, err, "Repository not saved.")
	} else {
		f.failed = &alert{kind: noticeError, title: "Repository not saved.", message: fixBelow(f.errorCount())}
	}
	s.renderGitRepo(w, r, v, status, func(gv *gitRepoView) { gv.form = f })
}

// syncGitRepo serves POST /admin/git/{repository_id}/sync: Sync now, which
// answers once the sync ends, with what it read, or why it failed.
func (s *server) syncGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	id := r.PathValue("repository_id")
	res, err := v.api.syncGitRepository(id)
	if err != nil {
		s.gitPostFailed(w, r, v, err, "Not synced.", atTop)
		return
	}
	s.setFlash(w, syncFlash(res))
	http.Redirect(w, r, gitRepoPath(id), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
}

// acceptGitHostKey serves POST /admin/git/{repository_id}/host-key/accept:
// it accepts the pending host key with the fingerprint that the page
// showed, so that a key that changed again since isn't the one accepted.
func (s *server) acceptGitHostKey(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("repository_id")
	err := v.api.acceptGitHostKey(id, form.Get("fingerprint"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Host key accepted.",
			message: "mylab accepts only the new key from now on, and syncs the repository."})
		http.Redirect(w, r, gitRepoPath(id), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
	case hasCode(err, "host_key_fingerprint_mismatch"):
		s.renderGitRepo(w, r, v, http.StatusConflict, func(gv *gitRepoView) {
			gv.failed = &alert{kind: noticeError, title: "Host key not accepted.",
				message: "The forge presented yet another host key since the page showed the new one. Check this one's fingerprint on the forge."}
		})
	case hasCode(err, "host_key_not_pending"):
		s.renderGitRepo(w, r, v, http.StatusConflict, func(gv *gitRepoView) {
			gv.failed = &alert{kind: noticeError, title: "Host key not accepted.",
				message: "The repository has no new host key to accept anymore: someone accepted it, or changed the repository's URL."}
		})
	default:
		s.gitPostFailed(w, r, v, err, "Host key not accepted.", atTop)
	}
}

// rotateGitSecretForm serves GET /admin/git/{repository_id}/webhook-secret:
// the page that rotates the webhook's secret, which warns that the old
// one stops working at once.
func (s *server) rotateGitSecretForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	repo, err := v.api.gitRepository(r.PathValue("repository_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, rotateGitSecretPage(s.newPage(r, v, "Rotate webhook secret"), repo, nil))
}

// rotateGitSecret serves POST /admin/git/{repository_id}/webhook-secret: it
// makes a new secret, which the repository's page shows once.
func (s *server) rotateGitSecret(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	id := r.PathValue("repository_id")
	repo, err := v.api.rotateGitWebhookSecret(id)
	if err == nil {
		if s.setGitSecret(w, newGitSecret{RepositoryID: repo.ID, Secret: repo.WebhookSecret, Rotated: true}) {
			http.Redirect(w, r, gitRepoPath(id), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
		}
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	passRetryAfter(w, err)
	old, err := v.api.gitRepository(id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, status, rotateGitSecretPage(s.newPage(r, v, "Rotate webhook secret"), old, &a))
}

// deleteGitRepoForm serves GET /admin/git/{repository_id}/delete: the page
// that deletes the repository.
func (s *server) deleteGitRepoForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	repo, err := v.api.gitRepository(r.PathValue("repository_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, deleteGitRepoPage(s.newPage(r, v, "Delete repository"), repo, nil))
}

// deleteGitRepo serves POST /admin/git/{repository_id}/delete: it deletes
// the repository, unless bindings read it, and goes to the list.
func (s *server) deleteGitRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	id := r.PathValue("repository_id")
	err := v.api.deleteGitRepository(id)
	if err == nil {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Repository deleted."})
		http.Redirect(w, r, adminGitPath, http.StatusSeeOther)
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = "Repository not deleted."
	passRetryAfter(w, err)
	repo, err := v.api.gitRepository(id)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, status, deleteGitRepoPage(s.newPage(r, v, "Delete repository"), repo, &a))
}

// platformBinding returns the view of the platform's binding that the
// path's {kind} names, and false after it answered a name that isn't one
// with the 404 page, or a viewer who may not set it up with the 403 page.
func (s *server) platformBinding(w http.ResponseWriter, r *http.Request, v *viewer) (platformBindingView, bool) {
	name := r.PathValue("kind")
	if _, ok := platformBindingNames[name]; !ok {
		s.notFound(w, r, v)
		return platformBindingView{}, false
	}
	pb := newPlatformBindingView(v, r.PathValue("repository_id"), name)
	if !pb.allowed {
		s.notAllowed(w, r, v, gitPlaybooksNotAllowed)
		return pb, false
	}
	return pb, true
}

// pick returns the view's binding named name.
func (v *gitRepoView) pick(name string) *platformBindingView {
	if name == "docs" {
		return &v.docs
	}
	return &v.playbooks
}

// createPlatformBinding serves POST /admin/git/{repository_id}/bindings/{kind}:
// it binds the repository's folder to the company docs or the platform's
// playbooks, which a sync then reads.
func (s *server) createPlatformBinding(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	pb, ok := s.platformBinding(w, r, v)
	if !ok {
		return
	}
	path := strings.TrimSpace(form.Get("path"))
	b, err := v.api.createGitBinding(bindingTarget{platform: pb.name}, pb.repoID, path, false)
	if err == nil {
		s.setFlash(w, alert{kind: noticeSuccess, title: pb.title + " bound.", message: "A sync reads " + bindingFolder(b.Path) + " now."})
		http.Redirect(w, r, gitRepoPath(pb.repoID), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
		return
	}
	title := pb.title + " not bound."
	if errs, others := fieldProblems(err); len(errs) > 0 && len(others) == 0 && errs["path"] != "" {
		s.renderGitRepo(w, r, v, statusOf(err), func(gv *gitRepoView) {
			target := gv.pick(pb.name)
			target.path.value, target.path.err = path, fieldError(target.path.label, errs["path"])
			target.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		})
		return
	}
	s.gitPostFailed(w, r, v, err, title, func(gv *gitRepoView, a *alert) {
		target := gv.pick(pb.name)
		target.path.value, target.failed = path, a
	})
}

// platformBindingAction serves POST
// /admin/git/{repository_id}/bindings/{kind}/{action}: pause or resume the
// platform's binding.
func (s *server) platformBindingAction(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	pb, ok := s.platformBinding(w, r, v)
	if !ok {
		return
	}
	action := r.PathValue("action")
	flash, ok := bindingActionFlashes[action]
	if !ok {
		s.notFound(w, r, v)
		return
	}
	if err := v.api.changeGitBinding(bindingTarget{platform: pb.name}, action); err != nil {
		s.gitPostFailed(w, r, v, err, bindingActionFailures[action], func(gv *gitRepoView, a *alert) { gv.pick(pb.name).failed = a })
		return
	}
	s.setFlash(w, flash)
	http.Redirect(w, r, gitRepoPath(pb.repoID), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
}

// bindingActionFlashes say what pausing and resuming a binding did, and
// bindingActionFailures title their failures.
var (
	bindingActionFlashes = map[string]alert{
		"pause": {kind: noticeSuccess, title: "Binding paused.", message: "Its syncs skip it until it's resumed."},
		"resume": {kind: noticeSuccess, title: "Binding resumed.",
			message: "It acts on your behalf from now on, and a sync reads its whole folder again."},
	}
	bindingActionFailures = map[string]string{"pause": "Binding not paused.", "resume": "Binding not resumed."}
)

// deletePlatformBindingForm serves GET
// /admin/git/{repository_id}/bindings/{kind}/delete: the page that deletes
// the platform's binding.
func (s *server) deletePlatformBindingForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	pb, ok := s.platformBinding(w, r, v)
	if !ok {
		return
	}
	s.renderDeletePlatformBinding(w, r, v, pb, http.StatusOK, nil)
}

// renderDeletePlatformBinding renders the page that deletes pb's binding,
// with failed, the notice of a post that failed, if any.
func (s *server) renderDeletePlatformBinding(w http.ResponseWriter, r *http.Request, v *viewer, pb platformBindingView, status int, failed *alert) {
	repo, err := v.api.gitRepository(pb.repoID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	b, err := v.api.gitBinding(bindingTarget{platform: pb.name})
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	if b.RepositoryID != repo.ID {
		s.notFound(w, r, v)
		return
	}
	pb.binding, pb.failed = &b, failed
	p := s.newPage(r, v, "Delete binding")
	p.path = pb.basePath() + "/delete"
	s.render(w, r, status, deletePlatformBindingPage(p, repo, pb))
}

// deletePlatformBinding serves POST
// /admin/git/{repository_id}/bindings/{kind}/delete: it deletes the
// binding, with the files that it recorded, and the company docs for the
// docs' binding.
func (s *server) deletePlatformBinding(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	pb, ok := s.platformBinding(w, r, v)
	if !ok {
		return
	}
	err := v.api.deleteGitBinding(bindingTarget{platform: pb.name})
	if err == nil {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Binding deleted."})
		http.Redirect(w, r, gitRepoPath(pb.repoID), http.StatusSeeOther) //nolint:gosec // G710: gitRepoPath escapes the ID, so the path stays below /admin/git/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = "Binding not deleted."
	passRetryAfter(w, err)
	s.renderDeletePlatformBinding(w, r, v, pb, status, &a)
}

// pushLabel shows what a delivery's push moved: its branch, without
// refs/heads/, and the commit, short.
func pushLabel(d apiGitDelivery) string {
	if d.Ref == nil {
		return "—"
	}
	label := strings.TrimPrefix(*d.Ref, "refs/heads/")
	if d.After != nil {
		label += " at " + shortCommit(*d.After)
	}
	return label
}
