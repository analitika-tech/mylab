package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	sitedocs "github.com/analitika-tech/myLab/internal/platform/docs"
)

// fakeGit is GitOps' part of fakeAPI (GIT-01, DOC-03): the repositories,
// the bindings, and the company docs that they read.
type fakeGit struct {
	// repos are the repositories, and bindings the bindings, in the
	// order of their IDs.
	repos    []*fakeGitRepo
	bindings []*fakeGitBinding
	// docs are the company docs' files, by the project's ID, "" for the
	// platform's, which the fake renders as the API does.
	docs map[string]*fakeDocsTree
	// syncCode makes every sync fail with this code.
	syncCode string
}

// fakeGitRepo is a repository of fakeAPI.
type fakeGitRepo struct {
	id, name, url, branch, auth string
	httpsUser                   string
	hasToken                    bool
	poll                        int
	// hostKey and pending are fingerprints, or "".
	hostKey, pending string
	// lastCommit is the branch's head that the last good sync saw, and
	// lastCode why the last sync failed.
	lastCommit, lastCode, lastError string
	lastSync                        time.Time
	secret                          string
	// deliveries are its webhook's, the most recent first.
	deliveries []map[string]any
}

// fakeGitBinding is a binding of fakeAPI.
type fakeGitBinding struct {
	id, repoID, kind, projectID, path string
	status, reason, permission        string
	lastCommit, lastError             string
	errors                            []apiGitProblem
	files                             int
	// autoDeploy is a project's binding's auto-deploy (GIT-03), and paused
	// the objects whose auto-deploy a restore paused, as the API shows
	// them.
	autoDeploy bool
	paused     []map[string]any
}

// fakeDocsTree is a binding's company docs: the files of its docs folder,
// by their path from the repository's root, at a commit.
type fakeDocsTree struct {
	folder      string
	files       map[string]string
	commit      string
	committedAt time.Time
}

// fakeCommit is the commit that the fake's syncs read.
const fakeGitCommit = "3f2a9c1e0b7d4a5b6c7d8e9f0a1b2c3d4e5f6a7b"

func (r *fakeGitRepo) json() map[string]any {
	out := map[string]any{
		"id": r.id, "name": r.name, "url": r.url, "branch": r.branch, "auth": r.auth,
		"deploy_key": nil, "https_username": nil, "has_https_token": r.hasToken, "insecure": strings.HasPrefix(r.url, "http://"),
		"webhook_url": fakePublicURL + "/api/v1/git/hooks/" + r.id, "poll_interval_seconds": r.poll,
		"host_key": nil, "pending_host_key": nil, "next_poll_at": nil, "sync_requested": false,
		"last_sync_at": nil, "last_commit": nil, "last_error_code": nil, "last_error": nil,
		"created_at": fakeCreated, "created_by": "u-admin", "updated_at": fakeCreated, "updated_by": "u-admin",
	}
	if r.auth == gitAuthSSHKey {
		out["deploy_key"] = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFake mylab-git:" + r.id
	}
	if r.auth == gitAuthHTTPS {
		out["https_username"] = r.httpsUser
	}
	if r.poll > 0 {
		out["next_poll_at"] = fakeCreated.Add(time.Duration(r.poll) * time.Second)
	}
	if r.hostKey != "" {
		out["host_key"] = map[string]any{"type": "ssh-ed25519", "fingerprint": r.hostKey, "public_key": "ssh-ed25519 AAAAhost"}
	}
	if r.pending != "" {
		out["pending_host_key"] = map[string]any{"type": "ssh-ed25519", "fingerprint": r.pending, "public_key": "ssh-ed25519 AAAAnew",
			"seen_at": fakeCreated.Add(time.Hour)}
	}
	if !r.lastSync.IsZero() {
		out["last_sync_at"] = r.lastSync
	}
	if r.lastCommit != "" {
		out["last_commit"] = r.lastCommit
	}
	if r.lastCode != "" {
		out["last_error_code"], out["last_error"] = r.lastCode, r.lastError
	}
	return out
}

func (b *fakeGitBinding) json() map[string]any {
	out := map[string]any{
		"id": b.id, "repository_id": b.repoID, "kind": b.kind, "project_id": nil, "path": b.path, "user_id": "u-admin",
		"status": b.status, "reason": nil, "permission": nil, "last_commit": nil, "last_synced_at": nil, "last_error": nil,
		"errors": append([]apiGitProblem{}, b.errors...), "file_count": b.files, "created_at": fakeCreated, "updated_at": fakeCreated,
		"auto_deploy": b.autoDeploy, "auto_deploy_paused": append([]map[string]any{}, b.paused...),
	}
	if b.projectID != "" {
		out["project_id"] = b.projectID
	}
	if b.reason != "" {
		out["reason"] = b.reason
	}
	if b.permission != "" {
		out["permission"] = b.permission
	}
	if b.lastCommit != "" {
		out["last_commit"], out["last_synced_at"] = b.lastCommit, fakeCreated.Add(2*time.Hour)
	}
	if b.lastError != "" {
		out["last_error"] = b.lastError
	}
	return out
}

// addGitRepo adds an ssh_key repository named name, and returns it.
func (f *fakeAPI) addGitRepo(name string) *fakeGitRepo {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	r := &fakeGitRepo{
		id: fmt.Sprintf("repo-%04d", f.nextID), name: name, url: "ssh://git@forgejo.example:2222/acme/" + name + ".git",
		branch: "main", auth: gitAuthSSHKey, poll: 300, secret: "whsec-" + name,
	}
	f.git.repos = append(f.git.repos, r)
	return r
}

// addGitBinding binds repo's folder to the target: a project, by its ID,
// or the platform's docs or playbooks, by their kind, and returns it.
func (f *fakeAPI) addGitBinding(repo *fakeGitRepo, kind, projectID, folder string) *fakeGitBinding {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	b := &fakeGitBinding{
		id: fmt.Sprintf("bind-%04d", f.nextID), repoID: repo.id, kind: kind, projectID: projectID, path: folder,
		status: "ok", lastCommit: fakeGitCommit, files: 3,
	}
	f.git.bindings = append(f.git.bindings, b)
	return b
}

// setCompanyDocs gives the project with projectID, or the platform for "",
// company docs: files, by their path from the docs' folder.
func (f *fakeAPI) setCompanyDocs(projectID, folder string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.git.docs == nil {
		f.git.docs = map[string]*fakeDocsTree{}
	}
	t := &fakeDocsTree{folder: folder, files: map[string]string{}, commit: fakeGitCommit, committedAt: fakeCreated.Add(-48 * time.Hour)}
	for p, content := range files {
		t.files[folder+p] = content
	}
	f.git.docs[projectID] = t
}

// gitRepoLocked returns the repository with id, or nil.
func (f *fakeAPI) gitRepoLocked(id string) *fakeGitRepo {
	for _, r := range f.git.repos {
		if r.id == id {
			return r
		}
	}
	return nil
}

// gitBindingLocked returns the binding of the kind, of the project with
// projectID, or nil.
func (f *fakeAPI) gitBindingLocked(kind, projectID string) *fakeGitBinding {
	for _, b := range f.git.bindings {
		if b.kind == kind && b.projectID == projectID {
			return b
		}
	}
	return nil
}

// managesGitLocked reports whether the user with email holds
// git_repositories.manage.
func (f *fakeAPI) managesGitLocked(email string) bool {
	return slices.Contains(f.platformPermissionsLocked(email), "git_repositories.manage")
}

// serveGit answers the operations below /git/, as the user with email:
// rest is the path below /git/.
func (f *fakeAPI) serveGit(w http.ResponseWriter, r *http.Request, email, rest string, body []byte) {
	var in map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	parts := strings.Split(rest, "/")
	switch {
	case rest == "repositories" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, repo := range f.git.repos {
			items = append(items, repo.json())
		}
		writePage(w, r, items)
	case rest == "repositories" && r.Method == http.MethodPost:
		if !f.managesGitLocked(email) {
			writePermissionDenied(w, "git_repositories.manage")
			return
		}
		f.createGitRepoLocked(w, in)
	case parts[0] == "repositories" && len(parts) >= 2:
		repo := f.gitRepoLocked(parts[1])
		if repo == nil {
			writeProblem(w, http.StatusNotFound, "git_repository_not_found", "the git repository doesn't exist")
			return
		}
		op := r.Method + " " + strings.Join(parts[2:], "/")
		if op != "GET " && !f.managesGitLocked(email) {
			writePermissionDenied(w, "git_repositories.manage")
			return
		}
		f.serveGitRepoLocked(w, r, repo, op, in)
	case rest == "bindings" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, b := range f.git.bindings {
			if q := r.URL.Query().Get("repository_id"); q != "" && b.repoID != q {
				continue
			}
			if b.kind == bindingProject && f.visibleProjectLocked(email, b.projectID) == nil && !f.managesGitLocked(email) {
				continue
			}
			items = append(items, b.json())
		}
		writePage(w, r, items)
	case parts[0] == "platform-bindings" && len(parts) >= 2:
		kind, perm := bindingPlatformDocs, "git_repositories.manage"
		if parts[1] == "playbooks" {
			kind, perm = bindingPlatformPlaybooks, "platform_playbooks.manage"
		}
		if !slices.Contains(f.platformPermissionsLocked(email), perm) {
			writePermissionDenied(w, perm)
			return
		}
		f.serveBindingLocked(w, r, email, kind, "", strings.Join(parts[2:], "/"), in)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// jsonStr returns in's string at key, or "".
func jsonStr(in map[string]any, key string) string {
	s, _ := in[key].(string)
	return s
}

// createGitRepoLocked answers POST /git/repositories, checking a part of
// what the API does: the URL, the name, which defaults to the URL's last
// part, the credentials and the poll interval.
func (f *fakeAPI) createGitRepoLocked(w http.ResponseWriter, in map[string]any) {
	u := jsonStr(in, "url")
	ssh := strings.HasPrefix(u, "ssh://") || !strings.Contains(u, "://") && strings.Contains(u, ":")
	if u == "" || !ssh && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.url", Message: "isn't a git URL: ssh://, user@host:path, https:// or http://"})
		return
	}
	name := cmp.Or(jsonStr(in, "name"), strings.TrimSuffix(path.Base(u), ".git"))
	for _, r := range f.git.repos {
		if r.name == name {
			writeProblem(w, http.StatusConflict, "git_repository_name_taken", "another git repository has this name",
				fieldProblem{Location: "body.name", Message: "is taken"})
			return
		}
	}
	auth := jsonStr(in, "auth")
	if auth == "" {
		auth = gitAuthNone
		if ssh {
			auth = gitAuthSSHKey
		}
	}
	var errs []fieldProblem
	switch {
	case ssh && auth != gitAuthSSHKey:
		errs = append(errs, fieldProblem{Location: "body.auth", Message: "must be ssh_key for an ssh:// URL: the repository's own SSH key, as a deploy key"})
	case !ssh && auth == gitAuthSSHKey:
		errs = append(errs, fieldProblem{Location: "body.auth", Message: "can't be ssh_key for an HTTP URL: none, or https with a user and a token"})
	}
	if auth == gitAuthHTTPS && jsonStr(in, "https_username") == "" {
		errs = append(errs, fieldProblem{Location: "body.https_username", Message: "is required for auth https"})
	}
	if auth == gitAuthHTTPS && jsonStr(in, "https_token") == "" {
		errs = append(errs, fieldProblem{Location: "body.https_token", Message: "is required for auth https"})
	}
	poll := 300
	if p, ok := in["poll_interval_seconds"].(float64); ok {
		poll = int(p)
		if poll != 0 && (poll < 60 || poll > 86400) {
			errs = append(errs, fieldProblem{Location: "body.poll_interval_seconds", Message: "isn't 0, for never, or 60 to 86400 seconds"})
		}
	}
	if len(errs) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return
	}
	f.nextID++
	repo := &fakeGitRepo{
		id: fmt.Sprintf("repo-%04d", f.nextID), name: name, url: u, branch: cmp.Or(jsonStr(in, "branch"), "main"), auth: auth,
		httpsUser: jsonStr(in, "https_username"), hasToken: jsonStr(in, "https_token") != "", poll: poll,
		secret: fmt.Sprintf("whsec-%04d", f.nextID),
	}
	f.git.repos = append(f.git.repos, repo)
	out := repo.json()
	out["webhook_secret"] = repo.secret
	writeJSON(w, http.StatusCreated, out)
}

// serveGitRepoLocked answers op, the method and the path below the
// repository's, on repo.
func (f *fakeAPI) serveGitRepoLocked(w http.ResponseWriter, r *http.Request, repo *fakeGitRepo, op string, in map[string]any) {
	switch op {
	case "GET ":
		writeJSON(w, http.StatusOK, repo.json())
	case "PATCH ":
		for key, field := range map[string]*string{"name": &repo.name, "url": &repo.url, "branch": &repo.branch, "auth": &repo.auth} {
			if v := jsonStr(in, key); v != "" {
				*field = v
			}
		}
		if repo.auth == gitAuthHTTPS {
			repo.httpsUser = jsonStr(in, "https_username")
			repo.hasToken = repo.hasToken || jsonStr(in, "https_token") != ""
		}
		if p, ok := in["poll_interval_seconds"].(float64); ok {
			if p != 0 && (p < 60 || p > 86400) {
				writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
					fieldProblem{Location: "body.poll_interval_seconds", Message: "isn't 0, for never, or 60 to 86400 seconds"})
				return
			}
			repo.poll = int(p)
		}
		writeJSON(w, http.StatusOK, repo.json())
	case "DELETE ":
		n := 0
		for _, b := range f.git.bindings {
			if b.repoID == repo.id {
				n++
			}
		}
		if n > 0 {
			writeProblem(w, http.StatusConflict, "git_repository_in_use", fmt.Sprintf("the repository has %d binding(s): delete them first", n),
				fieldProblem{Location: "bindings", Message: strconv.Itoa(n)})
			return
		}
		f.git.repos = slices.DeleteFunc(f.git.repos, func(x *fakeGitRepo) bool { return x == repo })
		w.WriteHeader(http.StatusNoContent)
	case "POST sync":
		f.syncLocked(w, repo)
	case "POST host-key/accept":
		switch {
		case repo.pending == "":
			writeProblem(w, http.StatusConflict, "host_key_not_pending", "the repository has no host key that waits to be accepted")
		case jsonStr(in, "fingerprint") != repo.pending:
			writeProblem(w, http.StatusConflict, "host_key_fingerprint_mismatch",
				"the pending host key doesn't have this fingerprint: it may have changed again",
				fieldProblem{Location: "body.fingerprint", Message: "isn't the pending host key's"})
		default:
			repo.hostKey, repo.pending, repo.lastCode, repo.lastError = repo.pending, "", "", ""
			writeJSON(w, http.StatusOK, repo.json())
		}
	case "POST webhook-secret":
		f.nextID++
		repo.secret = fmt.Sprintf("whsec-rotated-%04d", f.nextID)
		out := repo.json()
		out["webhook_secret"] = repo.secret
		writeJSON(w, http.StatusOK, out)
	case "GET deliveries":
		writeOrderedPage(w, r, repo.deliveries, "id", true)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// syncLocked answers a sync of repo: it fails with f.git.syncCode, if it's
// set, and else reads fakeGitCommit for each of its bindings.
func (f *fakeAPI) syncLocked(w http.ResponseWriter, repo *fakeGitRepo) {
	res := map[string]any{"repository_id": repo.id, "trigger": "user", "ok": true, "commit": fakeGitCommit,
		"unchanged": repo.lastCommit == fakeGitCommit, "error_code": nil, "error": nil, "bindings": []any{},
		"started_at": fakeCreated, "ended_at": fakeCreated}
	if code := f.git.syncCode; code != "" {
		res["ok"], res["commit"], res["unchanged"] = false, nil, false
		res["error_code"], res["error"] = code, "the forge refused the deploy key"
		repo.lastCode, repo.lastError = code, "the forge refused the deploy key"
		writeJSON(w, http.StatusOK, res)
		return
	}
	repo.lastCommit, repo.lastCode, repo.lastError, repo.lastSync = fakeGitCommit, "", "", fakeCreated.Add(time.Hour)
	writeJSON(w, http.StatusOK, res)
}

// serveProjectGit answers the operations below /projects/{id}/git/binding,
// as the user with email: rest is the path below the binding's.
func (f *fakeAPI) serveProjectGit(w http.ResponseWriter, r *http.Request, email, id, rest string, body []byte) {
	p := f.visibleProjectLocked(email, id)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	if r.Method != http.MethodGet && !slices.Contains(f.projectPermissionsLocked(email, p), "git_bindings.manage") {
		writePermissionDenied(w, "git_bindings.manage")
		return
	}
	var in map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	f.serveBindingLocked(w, r, email, bindingProject, p.id, rest, in)
}

// serveBindingLocked answers the operations of the binding of the kind,
// of the project with projectID: rest is the path below the binding's.
func (f *fakeAPI) serveBindingLocked(w http.ResponseWriter, r *http.Request, email, kind, projectID, rest string, in map[string]any) {
	b := f.gitBindingLocked(kind, projectID)
	if b == nil && (r.Method != http.MethodPost || rest != "") {
		writeProblem(w, http.StatusNotFound, "git_binding_not_found", "the binding doesn't exist")
		return
	}
	switch r.Method + " " + rest {
	case "GET ":
		writeJSON(w, http.StatusOK, b.json())
	case "POST ":
		if b != nil {
			writeProblem(w, http.StatusConflict, "git_binding_exists",
				"a binding of this kind exists already: the platform has one of each kind, and each project one")
			return
		}
		f.createBindingLocked(w, email, kind, projectID, in)
	case "PATCH ":
		on, ok := in["auto_deploy"].(bool)
		if !ok {
			writeJSON(w, http.StatusOK, b.json())
			return
		}
		if on && !f.mayDeployLocked(email, projectID) {
			writePermissionDenied(w, "deployments.create")
			return
		}
		b.autoDeploy = on
		writeJSON(w, http.StatusOK, b.json())
	case "POST pause":
		b.status, b.reason = "paused", "paused by a user"
		writeJSON(w, http.StatusOK, b.json())
	case "POST resume":
		if b.status != "paused" {
			writeProblem(w, http.StatusConflict, "git_binding_not_paused", "the binding isn't paused")
			return
		}
		b.status, b.reason, b.permission = "pending", "", ""
		writeJSON(w, http.StatusOK, b.json())
	case "POST sync":
		f.syncLocked(w, f.gitRepoLocked(b.repoID))
	case "DELETE ":
		f.git.bindings = slices.DeleteFunc(f.git.bindings, func(x *fakeGitBinding) bool { return x == b })
		delete(f.git.docs, projectID)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
}

// createBindingLocked creates the binding of the kind, of the project with
// projectID, as the user with email: its folder defaults to the kind's,
// and a project's maintainer binds only the project's own.
func (f *fakeAPI) createBindingLocked(w http.ResponseWriter, email, kind, projectID string, in map[string]any) {
	repoID := jsonStr(in, "repository_id")
	if repoID == "" || f.gitRepoLocked(repoID) == nil {
		msg := "is required"
		if repoID != "" {
			msg = "isn't a git repository"
		}
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.repository_id", Message: msg})
		return
	}
	folder := map[string]string{bindingPlatformDocs: "docs/", bindingPlatformPlaybooks: "playbooks/"}[kind]
	own := ""
	if kind == bindingProject {
		for _, p := range f.projects {
			if p.id == projectID {
				own = "projects/" + p.name + "/"
			}
		}
		folder = own
	}
	if p := strings.Trim(jsonStr(in, "path"), "/"); p != "" {
		folder = p + "/"
	} else if jsonStr(in, "path") == "/" {
		folder = ""
	}
	if kind == bindingProject && !strings.HasPrefix(folder, own) && !f.managesGitLocked(email) {
		writeProblem(w, http.StatusUnprocessableEntity, "git_path_outside_project",
			"a maintainer binds only the project's own folder, projects/<project's name>/, or one below it: an admin binds any folder",
			fieldProblem{Location: "body.path", Message: "isn't in " + own})
		return
	}
	f.nextID++
	autoDeploy, _ := in["auto_deploy"].(bool)
	if autoDeploy && !f.mayDeployLocked(email, projectID) {
		writePermissionDenied(w, "deployments.create")
		return
	}
	b := &fakeGitBinding{id: fmt.Sprintf("bind-%04d", f.nextID), repoID: repoID, kind: kind, projectID: projectID, path: folder,
		status: "pending", autoDeploy: autoDeploy}
	f.git.bindings = append(f.git.bindings, b)
	writeJSON(w, http.StatusCreated, b.json())
}

// tree renders the company docs of the project with projectID, or the
// platform's for "", as the API does, with the UI's links, or returns nil
// when there are none.
func (f *fakeAPI) treeLocked(projectID string) (*sitedocs.Tree, *fakeDocsTree, error) {
	d := f.git.docs[projectID]
	if d == nil {
		return nil, nil, nil
	}
	src := sitedocs.TreeSource{Root: d.folder, Folder: d.folder}
	if projectID == "" {
		src.Reserved = map[string]string{"search": "its path, search, is the company docs' search's"}
	}
	for p, content := range d.files {
		src.Files = append(src.Files, sitedocs.TreeFile{Path: p, Content: []byte(content), Commit: d.commit, CommittedAt: d.committedAt})
	}
	prefix := "/docs/company/"
	if projectID != "" {
		prefix = "/projects/" + projectID + "/docs/"
	}
	t, err := sitedocs.LoadTree(src, sitedocs.TreeOptions{
		Link: func(p string) string {
			var segs []string
			for _, s := range strings.Split(p, "/") {
				if s != "" {
					segs = append(segs, url.PathEscape(s))
				}
			}
			return prefix + strings.Join(segs, "/")
		},
		Forge: func(p string, _ bool) string {
			return "https://forgejo.example/acme/infra/src/commit/" + d.commit + "/" + p
		},
	})
	return t, d, err
}

// serveCompanyDocs answers the company docs' operations, as the user with
// email: the platform's for projectID "", and else the project's, which
// only its members read. rest is the path below company-docs.
func (f *fakeAPI) serveCompanyDocs(w http.ResponseWriter, r *http.Request, email, projectID, rest string) {
	if projectID != "" && f.visibleProjectLocked(email, projectID) == nil {
		writeProjectNotFound(w)
		return
	}
	if projectID == "" && rest == "search" {
		f.searchCompanyDocsLocked(w, r, email)
		return
	}
	t, d, err := f.treeLocked(projectID)
	switch {
	case err != nil:
		writeProblem(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	case t == nil:
		writeProblem(w, http.StatusNotFound, "company_docs_not_found",
			"there are no company docs here: no binding reads them, or its first sync hasn't ended yet")
		return
	}
	defer func() { _ = t.Close() }()
	if rest == "" {
		out := map[string]any{
			"project_id": nil, "binding_id": "bind-docs", "repository_id": "repo-docs", "folder": d.folder,
			"commit": d.commit, "committed_at": d.committedAt, "synced_at": d.committedAt,
			"forge_url": "https://forgejo.example/acme/infra/src/commit/" + d.commit + "/" + strings.TrimSuffix(d.folder, "/"),
			"title":     t.Title(), "items": fakeTreeItems(t.Items()), "home": nil, "problems": fakeProblems(t.Problems()),
		}
		if projectID != "" {
			out["project_id"] = projectID
		}
		if home := t.Home(); home != nil {
			out["home"] = fakeTreePage(home, t)
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if img, ok := t.Image(strings.Trim(rest, "/")); ok {
		w.Header().Set("Content-Type", img.ContentType)
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
		_, _ = w.Write(img.Data)
		return
	}
	p := strings.TrimSuffix(strings.Trim(rest, "/"), "README.md")
	page, ok := t.Page(strings.TrimSuffix(p, "/"))
	if !ok {
		writeProblem(w, http.StatusNotFound, "company_docs_page_not_found",
			"the company docs have no such page: a page is a folder with a README.md, by its path from the docs' top")
		return
	}
	writeJSON(w, http.StatusOK, fakeTreePage(page, t))
}

// searchCompanyDocsLocked answers GET /company-docs/search, as the user with
// email: the platform's docs' sections, then those of the projects that
// they see.
func (f *fakeAPI) searchCompanyDocsLocked(w http.ResponseWriter, r *http.Request, email string) {
	q := r.URL.Query().Get("q")
	items := []map[string]any{}
	ids := []string{""}
	for _, p := range f.projects {
		if f.visibleProjectLocked(email, p.id) != nil {
			ids = append(ids, p.id)
		}
	}
	for _, id := range ids {
		t, _, err := f.treeLocked(id)
		if err != nil || t == nil {
			continue
		}
		found, err := t.Search(r.Context(), q, 20)
		_ = t.Close()
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		for _, res := range found {
			item := map[string]any{"project_id": nil, "project_name": nil, "path": res.Path, "title": res.Title,
				"heading_id": res.HeadingID, "heading": res.Heading, "snippet": res.Snippet}
			if id != "" {
				item["project_id"] = id
				for _, p := range f.projects {
					if p.id == id {
						item["project_name"] = p.name
					}
				}
			}
			items = append(items, item)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
}

func fakeTreeItems(items []sitedocs.TreeItem) []map[string]any {
	out := []map[string]any{}
	for _, it := range items {
		out = append(out, map[string]any{"path": it.Path, "name": it.Name, "title": it.Title, "has_page": it.HasPage,
			"items": fakeTreeItems(it.Items)})
	}
	return out
}

func fakeProblems(ps []sitedocs.Problem) []map[string]any {
	out := []map[string]any{}
	for _, p := range ps {
		out = append(out, map[string]any{"path": p.File, "line": p.Line, "message": p.Message})
	}
	return out
}

func fakeTreeLink(l *sitedocs.TreeLink) any {
	if l == nil {
		return nil
	}
	return map[string]any{"path": l.Path, "title": l.Title, "has_page": l.HasPage}
}

// fakeTreePage returns the page as the API shows it.
func fakeTreePage(p *sitedocs.TreePage, t *sitedocs.Tree) map[string]any {
	headings := []map[string]any{}
	for _, h := range p.Headings {
		headings = append(headings, map[string]any{"level": h.Level, "id": h.ID, "text": h.Text})
	}
	crumbs := []any{}
	for _, l := range p.Breadcrumbs {
		crumbs = append(crumbs, fakeTreeLink(&l))
	}
	_ = t
	return map[string]any{
		"path": p.Path, "title": p.Title, "description": p.Description, "html": p.HTML, "headings": headings,
		"breadcrumbs": crumbs, "previous": fakeTreeLink(p.Previous), "next": fakeTreeLink(p.Next), "file": p.File,
		"commit": p.Commit, "committed_at": p.CommittedAt,
		"forge_url": "https://forgejo.example/acme/infra/src/commit/" + p.Commit + "/" + p.File,
		"problems":  fakeProblems(p.Problems),
	}
}

// fakeGitSource is where git keeps a fake stack or resource (GIT-03): a
// stack or a resource managed by git, or one that came from git and that
// a user detached, with its file missing from git, and the auto-deploy
// that a restore paused, with why.
type fakeGitSource struct {
	detached, missing bool
	// bindingID is the binding's: b-0001 when it's "".
	bindingID string
	// paused is why a restore paused the auto-deploy, or "".
	paused string
}

// into adds to j, a stack or a resource as the API shows it, what git says
// of it: managed while managed, and where git keeps it, at path, while
// it's managed or detached.
func (g fakeGitSource) into(j map[string]any, managed bool, path string) {
	j["managed_by_git"], j["missing_from_git"], j["git"] = managed, g.missing, nil
	if !managed && !g.detached {
		return
	}
	src := map[string]any{
		"binding_id": cmp.Or(g.bindingID, "b-0001"), "path": path, "commit": fakeGitCommit, "subject": "Caddy 2.10",
		"detached": g.detached, "auto_deploy_paused": g.paused != "", "paused_at": nil, "paused_by": nil, "paused_reason": nil,
	}
	if g.paused != "" {
		src["paused_at"], src["paused_by"], src["paused_reason"] = fakeCreated, "u-admin", g.paused
	}
	j["git"] = src
}

// gitAction answers POST …/detach and …/attach, action, of a stack or a
// resource that managed says git manages, as the API does: one that didn't
// come from git is a 409 not_from_git. It reports whether it changed it.
func (g *fakeGitSource) gitAction(w http.ResponseWriter, managed *bool, action string) bool {
	switch {
	case !*managed && !g.detached:
		writeProblem(w, http.StatusConflict, "not_from_git", "it didn't come from git, or its binding was deleted")
		return false
	case action == "detach":
		*managed, g.detached = false, true
	default:
		*managed, g.detached = true, false
	}
	return true
}

// mayDeployLocked reports whether the user with email holds
// deployments.create in the project with projectID.
func (f *fakeAPI) mayDeployLocked(email, projectID string) bool {
	p := f.visibleProjectLocked(email, projectID)
	return p != nil && slices.Contains(f.projectPermissionsLocked(email, p), "deployments.create")
}
