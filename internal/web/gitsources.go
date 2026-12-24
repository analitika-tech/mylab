package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// What git manages (UI-42): the projects' and the platform's playbooks
// (GIT-02), and a project's stacks and Kubernetes resources (GIT-03), that
// their bindings' folders hold show where git keeps them, with the commit,
// and, while git manages them, Detach in place of the forms that change
// them; a detached one has Attach. A stack's or a resource's page says when
// a restore paused its auto-deploy.

// The 403 pages' messages of a playbook's Detach and Attach.
const (
	detachPlaybookNotAllowed = "Detaching a playbook from git, or attaching it again, requires the permission playbooks.update."
)

// apiGitSource is where git keeps a playbook, a stack or a resource: its
// binding, its file, and the commit that its content came from, whether a
// user detached it, and, for a stack or a resource (GIT-03), whether a
// restore paused the binding's auto-deploy for it, and why.
type apiGitSource struct {
	BindingID        string     `json:"binding_id"`
	Path             string     `json:"path"`
	Commit           string     `json:"commit"`
	Subject          string     `json:"subject"`
	Detached         bool       `json:"detached"`
	AutoDeployPaused bool       `json:"auto_deploy_paused"`
	PausedAt         *time.Time `json:"paused_at"`
	PausedReason     *string    `json:"paused_reason"`
}

// gitSourceView is where git keeps a playbook, a stack or a resource, as
// its page shows it.
type gitSourceView struct {
	// noun names what it is: playbook, stack or resource.
	noun string
	git  apiGitSource
	// managed is one that git manages, and missing one whose file is gone
	// from git.
	managed, missing bool
	// restores is a stack's or a resource's, which a restore may change
	// while git manages it, pausing the binding's auto-deploy for it.
	restores bool
	// forge is the file's page on the forge, at the commit, or "".
	forge string
	// action is the path of the post that detaches the playbook, or
	// attaches it again, or "" for a viewer who may not.
	action string
	// failed is the notice of such a post that failed.
	failed *alert
}

// newPlaybookGitView returns where git keeps pb, or nil when it didn't come
// from git. base is the path of its page, below which its Detach and Attach
// post, or "" for a viewer who may not.
func newPlaybookGitView(pb apiPlaybook, base string) *gitSourceView {
	return newGitSourceView("playbook", pb.Git, pb.ManagedByGit, pb.MissingFromGit, base)
}

// newGitSourceView returns where git keeps the noun, from its git, or nil
// when it didn't come from git, as newPlaybookGitView does.
func newGitSourceView(noun string, git *apiGitSource, managed, missing bool, base string) *gitSourceView {
	if git == nil {
		return nil
	}
	g := &gitSourceView{noun: noun, git: *git, managed: managed, missing: missing, restores: noun != "playbook"}
	if base != "" {
		g.action = base + "/" + g.verb()
	}
	return g
}

// pausedText returns why an auto-deploy is paused, the API's words, which
// start with who restored, an email address, as a sentence's end: with a
// full stop, and the case it has.
func pausedText(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason != "" && !strings.HasSuffix(reason, ".") {
		reason += "."
	}
	return reason
}

// newer names what a file that differs from the content becomes: a new
// version of a playbook, or a new revision of a stack or a resource.
func (g gitSourceView) newer() string {
	if g.restores {
		return "revision"
	}
	return "version"
}

// pausedReason says why a restore paused the auto-deploy, and what resumes
// it.
func (g gitSourceView) pausedReason() string {
	if g.git.PausedReason != nil && *g.git.PausedReason != "" {
		return pausedText(*g.git.PausedReason)
	}
	return "A restore of an older revision paused it: it resumes with the next push that changes " + g.git.Path + "."
}

// verb is what the playbook's button does: detach, while git manages it,
// or attach.
func (g gitSourceView) verb() string {
	if g.git.Detached {
		return "attach"
	}
	return "detach"
}

// status is the playbook's state, as git sees it.
func (g gitSourceView) status() (status, string) {
	switch {
	case g.git.Detached:
		return statusInactive, "Detached from git"
	case g.missing:
		return statusWarning, "Missing from git"
	}
	return statusSuccess, "Managed by git"
}

// playbookForge returns the page on the forge of g's file at its commit,
// from its binding's repository's URL, as DOC-03's links to the forge are
// made, or "" when the binding at t isn't g's, or its repository can't be
// read or names no forge.
func (s *server) playbookForge(v *viewer, g apiGitSource, t bindingTarget) string {
	b, err := v.api.gitBinding(t)
	if err != nil || b.ID != g.BindingID {
		return ""
	}
	repo, err := v.api.gitRepository(b.RepositoryID)
	if err != nil {
		return ""
	}
	return forgeFileURL(repo.URL, g.Commit, g.Path)
}

// forgeFileURL returns the web page of the file at p, from the repository's
// root, at the commit, on the forge that the repository's URL names, as
// DOC-03's forge.go makes it: the URL's host, over https, or over http with
// its port for an http:// URL, without an SSH URL's port, and its path
// without .git; then GitHub's …/blob/<commit>/<path>, GitLab's
// …/-/blob/<commit>/<path>, or Forgejo's and Gitea's, any other forge's,
// …/src/commit/<commit>/<path>. It's "" for a URL that names no forge.
func forgeFileURL(repoURL, commit, p string) string {
	var host, port, repoPath string
	scheme := "https"
	if strings.Contains(repoURL, "://") {
		u, err := url.Parse(repoURL)
		if err != nil || u.Hostname() == "" {
			return ""
		}
		host, port, repoPath = u.Hostname(), u.Port(), u.Path
		switch u.Scheme {
		case "ssh":
			port = ""
		case "https":
			if port == "443" {
				port = ""
			}
		case "http":
			scheme = "http"
			if port == "80" {
				port = ""
			}
		default:
			return ""
		}
	} else {
		// SCP's [user@]host:path.
		at := strings.LastIndex(repoURL, "@")
		h, rest, ok := strings.Cut(repoURL[at+1:], ":")
		if !ok || h == "" {
			return ""
		}
		host, repoPath = h, rest
	}
	shown := host
	if strings.Contains(host, ":") {
		shown = "[" + host + "]"
	}
	if port != "" {
		if _, err := strconv.Atoi(port); err != nil {
			return ""
		}
		shown += ":" + port
	}
	base := scheme + "://" + shown + "/" + strings.TrimSuffix(strings.Trim(repoPath, "/"), ".git")
	rest := commit
	if segs := escapeSegments(strings.Trim(p, "/")); segs != "" {
		rest += "/" + segs
	}
	switch {
	case host == "github.com" || host == "www.github.com":
		return base + "/blob/" + rest
	case host == "gitlab.com" || strings.HasPrefix(host, "gitlab."):
		return base + "/-/blob/" + rest
	}
	return base + "/src/commit/" + rest
}

// playbookGitAction serves POST /projects/{id}/playbooks/{playbook_id}/detach
// and …/attach: it detaches the playbook from git, which makes it a normal
// playbook, or attaches it again, and goes back to its page.
func (s *server) playbookGitAction(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("playbooks.update") {
		s.notAllowed(w, r, v, detachPlaybookNotAllowed)
		return
	}
	id, verb := r.PathValue("playbook_id"), gitVerbOf(r)
	err := v.api.call(http.MethodPost, apiPlaybookPath(proj.ID, id)+"/"+verb, nil, nil)
	if err == nil {
		s.setFlash(w, playbookGitFlashes[verb])
		http.Redirect(w, r, proj.playbookPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and playbookPath escape the IDs, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = playbookGitFailures[verb]
	passRetryAfter(w, err)
	p, ok := s.loadPlaybook(w, r, v, proj, id)
	if !ok {
		return
	}
	pv := newPlaybookPageView(v, p)
	switch {
	case pv.git != nil:
		pv.git.failed = &a
	case pv.form != nil:
		// It didn't come from git: the page has no Git section.
		pv.form.notice = &a
	}
	s.renderPlaybook(w, r, v, status, pv)
}

// gitVerbOf returns what a post of Detach or Attach asks for, by its path.
func gitVerbOf(r *http.Request) string {
	if strings.HasSuffix(r.URL.Path, "/attach") {
		return "attach"
	}
	return "detach"
}

// playbookGitFlashes say what Detach and Attach did, and
// playbookGitFailures title their failures.
var (
	playbookGitFlashes = map[string]alert{
		"detach": {kind: noticeSuccess, title: "Playbook detached from git.",
			message: "It's a normal playbook now, which you may change and delete: its binding's syncs skip its file until you attach it again."},
		"attach": {kind: noticeSuccess, title: "Playbook attached to git.",
			message: "Git manages it again: its binding's next sync writes its file to it, as a new version when they differ."},
	}
	playbookGitFailures = map[string]string{"detach": "Playbook not detached.", "attach": "Playbook not attached."}
)

// platformPlaybookGitAction serves POST /admin/playbooks/{id}/detach and
// …/attach, as playbookGitAction does a project's playbook's.
func (s *server) platformPlaybookGitAction(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	id, verb := r.PathValue("id"), gitVerbOf(r)
	err := v.api.call(http.MethodPost, platformPlaybookAPIPath(id)+"/"+verb, nil, nil)
	if err == nil {
		s.setFlash(w, playbookGitFlashes[verb])
		http.Redirect(w, r, adminPlaybookPath(id), http.StatusSeeOther) //nolint:gosec // G710: adminPlaybookPath escapes the ID, so the path stays below /admin/playbooks/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = playbookGitFailures[verb]
	passRetryAfter(w, err)
	p, ok := s.loadPlatformPlaybook(w, r, v, id)
	if !ok {
		return
	}
	pv := newPlatformPlaybookView(p)
	if pv.git != nil {
		pv.git.failed = &a
	} else {
		pv.form.notice = &a
	}
	s.renderPlatformPlaybook(w, r, v, status, pv)
}

// The 403 pages' messages of a stack's and a resource's Detach and Attach.
const (
	detachStackNotAllowed    = "Detaching a stack from git, or attaching it again, requires the permission stacks.update."
	detachResourceNotAllowed = "Detaching a resource from git, or attaching it again, requires the permission resources.update."
)

// gitFlash says what Detach or Attach, verb, did to the noun, a stack or a
// resource.
func gitFlash(noun, verb string) alert {
	title := strings.ToUpper(noun[:1]) + noun[1:]
	if verb == "attach" {
		return alert{kind: noticeSuccess, title: title + " attached to git.",
			message: "Git manages it again: its binding's next sync writes its file as a new revision when they differ."}
	}
	return alert{kind: noticeSuccess, title: title + " detached from git.",
		message: "It's a normal " + noun + " now, which you may change and delete: its binding's syncs skip its file, and never deploy it, until you attach it again."}
}

// gitFailureTitle titles the failure of Detach or Attach, verb, of the
// noun.
func gitFailureTitle(noun, verb string) string {
	title := strings.ToUpper(noun[:1]) + noun[1:]
	if verb == "attach" {
		return title + " not attached."
	}
	return title + " not detached."
}

// stackGitAction serves POST /projects/{id}/stacks/{stack_id}/detach and
// …/attach (GIT-03): it detaches the stack from git, which makes it a
// normal stack, or attaches it again, and goes back to its page.
func (s *server) stackGitAction(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("stacks.update") {
		s.notAllowed(w, r, v, detachStackNotAllowed)
		return
	}
	id, verb := r.PathValue("stack_id"), gitVerbOf(r)
	err := v.api.call(http.MethodPost, stackAPIPath(proj.ID, id)+"/"+verb, nil, nil)
	if err == nil {
		s.setFlash(w, gitFlash("stack", verb))
		http.Redirect(w, r, proj.stackPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and stackPath escape the IDs, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = gitFailureTitle("stack", verb)
	passRetryAfter(w, err)
	st, ok := s.loadStack(w, r, v, proj, id)
	if !ok {
		return
	}
	sv := s.stackPageView(v, proj, st)
	if sv.git != nil {
		sv.git.failed = &a
	} else {
		sv.detailsNotice = &a
	}
	s.renderStack(w, r, v, status, sv)
}

// resourceGitAction serves POST
// /projects/{id}/resources/{resource_id}/detach and …/attach (GIT-03), as
// stackGitAction does a stack's.
func (s *server) resourceGitAction(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("resources.update") {
		s.notAllowed(w, r, v, detachResourceNotAllowed)
		return
	}
	id, verb := r.PathValue("resource_id"), gitVerbOf(r)
	err := v.api.call(http.MethodPost, resourceAPIPath(proj.ID, id)+"/"+verb, nil, nil)
	if err == nil {
		s.setFlash(w, gitFlash("resource", verb))
		http.Redirect(w, r, proj.resourcePath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and resourcePath escape the IDs, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = gitFailureTitle("resource", verb)
	passRetryAfter(w, err)
	res, ok := s.loadResource(w, r, v, proj, id)
	if !ok {
		return
	}
	rv := s.resourcePageView(v, proj, res)
	if rv.git != nil {
		rv.git.failed = &a
	} else {
		rv.detailsNotice = &a
	}
	s.renderResource(w, r, v, status, rv)
}
