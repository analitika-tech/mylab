package web

import (
	"net/http"
	"strings"
)

// settingsTabs are the links of a project's settings' switch: General, the
// project's own, and Git, its binding (UI-42).
func settingsTabs(p apiProject, git bool) []switchLink {
	return []switchLink{
		{label: "General", href: p.settingsPath(), current: !git},
		{label: "Git", href: projectSettingsGitPath(p.ID), current: git},
	}
}

// projectGitView is a project's Settings → Git: its binding, with its
// repository, or the form that creates one, with the repositories to
// choose from.
type projectGitView struct {
	project apiProject
	// general says that the viewer may open the settings' General tab
	// too, so the page has the switch.
	general bool
	// managesRepos is a holder of git_repositories.manage, whose
	// repository links to its page.
	managesRepos bool
	binding      *apiGitBinding
	// repo is the binding's repository, or nil when it can't be read.
	repo *apiGitRepository
	// repos are the repositories to choose from, for the form.
	repos []apiGitRepository
	form  projectBindingForm
	// failed is the notice of a post about the binding that failed.
	failed *alert
	// canDeploy is a holder of deployments.create, who may turn the
	// binding's auto-deploy on (GIT-03).
	canDeploy bool
}

// projectBindingForm is the form that binds a repository's folder to the
// project.
type projectBindingForm struct {
	repo selectField
	path formField
	// autoDeploy is the binding's auto-deploy (GIT-03), for a viewer who
	// may deploy, or nil.
	autoDeploy *checkField
	failed     *alert
}

// newProjectBindingForm returns the form, for the project, with repos to
// choose from, and the values that a post sent, repoID and path.
func newProjectBindingForm(proj apiProject, repos []apiGitRepository, repoID, path string) projectBindingForm {
	f := projectBindingForm{
		repo: selectField{id: "repository", name: "repository_id", label: "Repository", value: repoID,
			hint: "An admin connects repositories, under Administration → Git."},
		path: formField{
			id: "path", name: "path", label: "Folder", kind: "text", value: path, verbatim: true,
			hint: "Optional. projects/" + proj.Name + "/ by default, the project's own folder: a maintainer binds only that one, or one below it, and an admin any, such as / for a repository of the project's own.",
		},
	}
	for _, r := range repos {
		f.repo.options = append(f.repo.options, selectOption{value: r.ID, label: r.Name + " (" + r.URL + ", " + r.Branch + ")"})
	}
	return f
}

// withAutoDeploy returns f with the auto-deploy's checkbox, checked if on.
func (f projectBindingForm) withAutoDeploy(on bool) projectBindingForm {
	f.autoDeploy = &checkField{id: "auto-deploy", name: "auto_deploy", value: "true", checked: on, hint: autoDeployHint}
	return f
}

// autoDeployHint says what a binding's auto-deploy does.
const autoDeployHint = "Deploys each revision of a stack or a resource that the binding's syncs write, with the trigger " +
	"GitOps, on behalf of the binding's user, who needs deployments.create. A restore pauses it for one stack or " +
	"resource, until the next push that changes its file."

// autoDeployNotAllowed says why a viewer can't turn auto-deploy on.
const autoDeployNotAllowed = "Turning auto-deploy on requires the permission deployments.create."

// projectGitSettings serves GET /projects/{id}/settings/git: the project's
// binding, or the form that creates one, for the holders of
// git_bindings.manage.
func (s *server) projectGitSettings(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("git_bindings.manage") {
		s.notAllowed(w, r, v, gitBindingNotAllowed)
		return
	}
	s.renderProjectGit(w, r, v, proj, http.StatusOK, func(*projectGitView) {})
}

// renderProjectGit renders the project's Settings → Git with status, after
// change, which sets what a post that failed left. The theme switch goes
// to the page.
func (s *server) renderProjectGit(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, status int, change func(*projectGitView)) {
	gv := projectGitView{
		project:      proj,
		general:      v.perms.canInProject("project.update") || v.perms.canInProject("project.delete"),
		managesRepos: v.perms.can("git_repositories.manage"),
		canDeploy:    v.perms.canInProject("deployments.create"),
	}
	b, err := v.api.gitBinding(bindingTarget{projectID: proj.ID})
	switch {
	case err == nil:
		gv.binding = &b
		if repo, err := v.api.gitRepository(b.RepositoryID); err == nil {
			gv.repo = &repo
		} else {
			s.log.Warn("can't read a binding's repository", "error", err.Error())
		}
	case hasCode(err, "git_binding_not_found"):
		if gv.repos, err = v.api.gitRepositories(); err != nil {
			s.failPage(w, r, v, err)
			return
		}
		gv.form = newProjectBindingForm(proj, gv.repos, "", "")
		if gv.canDeploy {
			gv.form = gv.form.withAutoDeploy(false)
		}
	default:
		s.failPage(w, r, v, err)
		return
	}
	change(&gv)
	p := s.newPage(r, v, "Settings")
	p.path = projectSettingsGitPath(proj.ID)
	s.render(w, r, status, projectGitPage(p, gv))
}

// createProjectBinding serves POST /projects/{id}/settings/git: it binds
// the repository's folder to the project, which a sync then reads.
func (s *server) createProjectBinding(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("git_bindings.manage") {
		s.notAllowed(w, r, v, gitBindingNotAllowed)
		return
	}
	repoID, path := form.Get("repository_id"), strings.TrimSpace(form.Get("path"))
	autoDeploy := form.Get("auto_deploy") == "true"
	b, err := v.api.createGitBinding(bindingTarget{projectID: proj.ID}, repoID, path, autoDeploy)
	if err == nil {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Binding created.", message: "A sync reads " + bindingFolder(b.Path) + " now."})
		http.Redirect(w, r, projectSettingsGitPath(proj.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	status := statusOf(err)
	s.renderProjectGit(w, r, v, proj, status, func(gv *projectGitView) {
		f := newProjectBindingForm(proj, gv.repos, repoID, path)
		if gv.canDeploy {
			f = f.withAutoDeploy(autoDeploy)
		}
		errs, others := fieldProblems(err)
		n := setFieldErrors(errs, &f.path)
		if msg, ok := errs[f.repo.name]; ok {
			f.repo.err = fieldError(f.repo.label, msg)
			n++
		}
		if n > 0 && n == len(errs) && len(others) == 0 {
			f.failed = &alert{kind: noticeError, title: "Binding not created.", message: fixBelow(n)}
		} else {
			a, _ := s.gitFailure(r, err)
			a.title = "Binding not created."
			f.failed = &a
		}
		gv.form = f
		if gv.binding != nil {
			// Someone bound the project meanwhile: the page shows the
			// binding, with why the form's post failed.
			gv.failed = f.failed
		}
	})
}

// projectBindingAction serves POST /projects/{id}/settings/git/{action}:
// Sync now, which answers once the sync ends, Pause and Resume.
func (s *server) projectBindingAction(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("git_bindings.manage") {
		s.notAllowed(w, r, v, gitBindingNotAllowed)
		return
	}
	t := bindingTarget{projectID: proj.ID}
	action := r.PathValue("action")
	var err error
	title := bindingActionFailures[action]
	switch action {
	case "sync":
		var res apiGitSyncResult
		if res, err = v.api.syncGitBinding(t); err == nil {
			s.setFlash(w, syncFlash(res))
		}
		title = "Not synced."
	case "pause", "resume":
		if err = v.api.changeGitBinding(t, action); err == nil {
			s.setFlash(w, bindingActionFlashes[action])
		}
	case "auto-deploy":
		// Auto-deploy on or off (GIT-03): turning it on takes
		// deployments.create, which the API checks too.
		on := r.PostForm.Get("auto_deploy") == "true"
		if on && !v.perms.canInProject("deployments.create") {
			s.notAllowed(w, r, v, autoDeployNotAllowed)
			return
		}
		if err = v.api.setAutoDeploy(t, on); err == nil {
			s.setFlash(w, autoDeployFlash(on))
		}
		title = "Auto-deploy not changed."
	default:
		s.notFound(w, r, v)
		return
	}
	if err == nil {
		http.Redirect(w, r, projectSettingsGitPath(proj.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = title
	passRetryAfter(w, err)
	s.renderProjectGit(w, r, v, proj, status, func(gv *projectGitView) { gv.failed = &a })
}

// deleteProjectBindingForm serves GET /projects/{id}/settings/git/delete:
// the page that deletes the project's binding.
func (s *server) deleteProjectBindingForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("git_bindings.manage") {
		s.notAllowed(w, r, v, gitBindingNotAllowed)
		return
	}
	s.renderDeleteProjectBinding(w, r, v, proj, http.StatusOK, nil)
}

// renderDeleteProjectBinding renders the page that deletes the project's
// binding, with failed, the notice of a post that failed, if any.
func (s *server) renderDeleteProjectBinding(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, status int, failed *alert) {
	b, err := v.api.gitBinding(bindingTarget{projectID: proj.ID})
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	repo := b.RepositoryID
	if rp, err := v.api.gitRepository(b.RepositoryID); err == nil {
		repo = rp.Name
	}
	s.render(w, r, status, deleteProjectBindingPage(s.newPage(r, v, "Delete binding"), proj, b, repo, failed))
}

// deleteProjectBinding serves POST /projects/{id}/settings/git/delete: it
// deletes the binding, with the files that it recorded, and the project's
// docs.
func (s *server) deleteProjectBinding(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("git_bindings.manage") {
		s.notAllowed(w, r, v, gitBindingNotAllowed)
		return
	}
	err := v.api.deleteGitBinding(bindingTarget{projectID: proj.ID})
	if err == nil {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Binding deleted."})
		http.Redirect(w, r, projectSettingsGitPath(proj.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	}
	if isUnauthenticated(err) || refused(err) {
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.gitFailure(r, err)
	a.title = "Binding not deleted."
	passRetryAfter(w, err)
	s.renderDeleteProjectBinding(w, r, v, proj, status, &a)
}

// autoDeployFlash says what turning a binding's auto-deploy on or off did.
func autoDeployFlash(on bool) alert {
	if on {
		return alert{kind: noticeSuccess, title: "Auto-deploy on.",
			message: "Each revision of a stack or a resource that the binding's syncs write is deployed, on behalf of its user."}
	}
	return alert{kind: noticeSuccess, title: "Auto-deploy off.", message: "The binding's syncs save the revisions, and deploy none."}
}
