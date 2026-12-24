package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// lastJSON returns the body of the UI's last call to path, as JSON.
func lastJSON(t *testing.T, api *fakeAPI, path string) map[string]any {
	t.Helper()
	calls := api.callsTo(path)
	if len(calls) == 0 {
		t.Fatalf("no call to %s", path)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(calls[len(calls)-1].body), &body); err != nil {
		t.Fatalf("the body of the call to %s: %v", path, err)
	}
	return body
}

func TestGitRepositoryList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	admin := signedInAs(t, api, adminEmail)

	// An admin finds Git under Administration, and an empty list.
	rec := admin.get(adminGitPath)
	checkPage(t, "the empty list", rec, http.StatusOK, "No repository is connected yet.")
	checkHTML(t, "the empty list", rec,
		`<title>Git · myLab</title>`,
		`<a href="/admin/git" class="sidenav-link" aria-current="page">`,
		`<a href="/admin/git/new" class="btn btn-primary">Connect repository</a>`,
		`<a href="/docs/current/guides/gitops" class="link">How GitOps works</a>`)

	// The list: each repository, its URL, its branch and its last sync.
	infra := api.addGitRepo("infra")
	infra.lastSync, infra.lastCommit = fakeCreated, fakeGitCommit
	broken := api.addGitRepo("broken")
	broken.lastSync, broken.lastCode, broken.lastError = fakeCreated, "auth_failed", "the forge refused the deploy key"
	api.addGitRepo("fresh")
	rec = admin.get(adminGitPath)
	checkInOrder(t, "the list", rec, "Repository", "Branch", "Last sync",
		`<a href="/admin/git/`+infra.id+`" class="link block wrap-anywhere">infra</a>`, "ssh://git@forgejo.example:2222/acme/infra.git", "Synced",
		"broken", "Failed", "fresh", "Not synced yet")
	checkHTML(t, "the list", rec, `<li class="git-repo-cols grid border-t border-line py-3 text-muted first:border-t-0 lg:items-center lg:py-2">`,
		`<span class="block text-label-01 lg:sr-only">Repository</span>`)

	// A member gets the 403 page, without a call, and no link.
	m := signedInAs(t, api, memberEmail)
	before := len(api.callsTo("/git/repositories"))
	checkPage(t, "the list, as a member", m.get(adminGitPath), http.StatusForbidden, gitReposNotAllowed)
	checkPage(t, "a repository, as a member", m.get(gitRepoPath(infra.id)), http.StatusForbidden, gitReposNotAllowed)
	if len(api.callsTo("/git/repositories")) != before {
		t.Error("the list, as a member: a call of the API")
	}
	if strings.Contains(m.get("/").Body.String(), `href="/admin/git"`) {
		t.Error("a member's navigation: Git")
	}
}

func TestConnectGitRepository(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	checkHTML(t, "the form", admin.get(adminGitPath+"/new"),
		`<input id="url" name="url" type="text" value="" class="field" autocapitalize="none" spellcheck="false" required`,
		`<input id="auth-ssh_key" name="auth" value="ssh_key" type="radio" class="peer radio" checked aria-describedby="auth-ssh_key-hint">`,
		`<input id="https-token" name="https_token" type="password" value="" class="field" autocomplete="new-password"`)

	// What the API refuses shows under its fields, without the token, and
	// a poll interval that isn't a number is the form's own error.
	rec := admin.post(adminGitPath+"/new", map[string]string{"url": "https://forgejo.example/acme/web.git", "auth": "ssh_key",
		"https_token": "tok-secret"})
	checkPage(t, "an SSH key for an HTTPS URL", rec, http.StatusUnprocessableEntity, "Repository not connected.",
		"Credentials can't be ssh_key for an HTTP URL: none, or https with a user and a token.",
		"Type the token again: no page shows one, not even the one that you just typed.")
	if strings.Contains(rec.Body.String(), "tok-secret") {
		t.Error("a failed post: the token, on the page")
	}
	rec = admin.post(adminGitPath+"/new", map[string]string{"url": "ssh://git@forgejo.example/acme/web.git", "poll_interval_seconds": "often"})
	checkPage(t, "a poll interval that isn't a number", rec, http.StatusUnprocessableEntity,
		"Poll interval isn't a number of seconds: 0, for never, or 60 to 86400.")
	api.addGitRepo("web")
	rec = admin.post(adminGitPath+"/new", map[string]string{"url": "ssh://git@forgejo.example/acme/web.git"})
	checkPage(t, "a name that's taken", rec, http.StatusConflict, "Name is taken.", "Fix the error below and try again.")

	// Connecting sends what the form has, and goes to the repository's
	// page, which shows the deploy key, the webhook's URL and its secret,
	// once.
	rec = admin.post(adminGitPath+"/new", map[string]string{"url": "https://forgejo.example/acme/infra.git", "name": "infra", "branch": "prod",
		"auth": "https", "https_username": "deploy-bot", "https_token": "tok-1", "poll_interval_seconds": "60"})
	repo := api.git.repos[len(api.git.repos)-1]
	checkRedirect(t, "connecting", rec, gitRepoPath(repo.id))
	body := lastJSON(t, api, "/git/repositories")
	if body["url"] != "https://forgejo.example/acme/infra.git" || body["name"] != "infra" || body["branch"] != "prod" || body["auth"] != "https" ||
		body["https_username"] != "deploy-bot" || body["https_token"] != "tok-1" || body["poll_interval_seconds"] != float64(60) {
		t.Errorf("connecting: the API got %v", body)
	}
	if strings.Contains(rec.Header().Get("Location"), repo.secret) || admin.cookies[newGitSecretCookie] == "" ||
		strings.Contains(admin.cookies[newGitSecretCookie], repo.secret) {
		t.Error("connecting: the secret in the URL, or a cookie that isn't sealed")
	}
	rec = admin.get(gitRepoPath(repo.id))
	checkPage(t, "the new repository", rec, http.StatusOK, "Repository connected.", "Copy the webhook's secret now.")
	checkHTML(t, "the new repository", rec,
		`<dd id="new-webhook-secret" class="font-mono text-code-02 break-all">`+repo.secret+`</dd>`,
		`<dd id="new-webhook-url" class="font-mono text-code-02 break-all">`+fakePublicURL+`/api/v1/git/hooks/`+repo.id+`</dd>`,
		`<dd class="font-mono text-code-02 wrap-anywhere">deploy-bot</dd>`)
	if strings.Contains(admin.get(gitRepoPath(repo.id)).Body.String(), repo.secret) {
		t.Error("the repository's page, again: the secret, want it once")
	}

	// An SSH repository's page has its deploy key to copy, numbered first.
	admin.post(adminGitPath+"/new", map[string]string{"url": "ssh://git@forgejo.example:2222/acme/skills.git"})
	skills := api.git.repos[len(api.git.repos)-1]
	checkHTML(t, "an SSH repository", admin.get(gitRepoPath(skills.id)),
		`<dt class="label">1. Deploy key</dt>`, `<dt class="label">2. Webhook</dt>`,
		`<dd id="new-deploy-key" class="font-mono text-code-02 break-all">ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFake mylab-git:`+skills.id+`</dd>`,
		`<dd id="deploy-key" class="font-mono text-code-02 break-all">`)

	// A cookie that the UI didn't seal, or another repository's, shows
	// nothing.
	admin.cookies[newGitSecretCookie] = "forged"
	if strings.Contains(admin.get(gitRepoPath(skills.id)).Body.String(), "new-webhook-secret") {
		t.Error("a forged cookie: a secret")
	}
}

func TestGitRepositoryPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	repo := api.addGitRepo("infra")
	repo.hostKey, repo.pending = "SHA256:old", "SHA256:new"
	repo.lastCode, repo.lastError = "host_key_changed", "the forge presented another host key"
	for i := range 3 {
		ref, after := "refs/heads/main", fmt.Sprintf("%d%039d", i, 0)
		repo.deliveries = append([]map[string]any{{
			"id": fmt.Sprintf("dlv-%d", i), "received_at": fakeCreated.Add(time.Duration(i) * time.Minute), "forge": "forgejo",
			"event": "push", "delivery": "d", "ref": ref, "after": after, "outcome": "accepted", "reason": "sync_requested",
			"status": 202, "ip": "10.0.0.7",
		}}, repo.deliveries...)
	}
	repo.deliveries = append(repo.deliveries, map[string]any{"id": "dlv-0-bad", "received_at": fakeCreated, "forge": "github",
		"event": "push", "delivery": "", "ref": nil, "after": nil, "outcome": "rejected", "reason": "bad_signature", "status": 401, "ip": "10.0.0.9"})
	page := gitRepoPath(repo.id)

	// The page: the pending host key, the last sync's failure, the
	// details, and the deliveries, the most recent first, a page at a time.
	rec := admin.get(page)
	checkPage(t, "the repository", rec, http.StatusOK, "Host key changed.", "The last sync failed.",
		"The forge presented another host key.", "host_key_changed", "Every 5 min")
	checkInOrder(t, "the repository", rec, "SHA256:old", `<input type="hidden" name="fingerprint" value="SHA256:new">`,
		`<section id="deliveries"`, "2026-03-14 09:28", "Forgejo", "main at 200000000000", "Accepted", "202",
		"A push to the branch: a sync was asked for.", "10.0.0.7", "2026-03-14 09:27")
	checkHTML(t, "the repository", rec, `<a href="`+page+`?cursor=`)
	if strings.Contains(rec.Body.String(), "main at 000000000000") {
		t.Error("the first page of deliveries: the third, want two a page")
	}
	older := admin.get(page + "?cursor=" + strings.Split(strings.Split(rec.Body.String(), page+"?cursor=")[1], "#")[0])
	checkPage(t, "older deliveries", older, http.StatusOK, "Rejected", "Signed with another secret.", "Most recent deliveries")

	// Accepting the host key posts the fingerprint that the page showed:
	// another one changed since.
	rec = admin.post(page+"/host-key/accept", map[string]string{"fingerprint": "SHA256:other"})
	checkPage(t, "accepting another key", rec, http.StatusConflict, "Host key not accepted.", "yet another host key")
	checkRedirect(t, "accepting", admin.post(page+"/host-key/accept", map[string]string{"fingerprint": "SHA256:new"}), page)
	rec = admin.get(page)
	checkPage(t, "after accepting", rec, http.StatusOK, "Host key accepted.")
	if strings.Contains(rec.Body.String(), "Host key changed.") {
		t.Error("after accepting: the pending key")
	}
	checkPage(t, "accepting again", admin.post(page+"/host-key/accept", map[string]string{"fingerprint": "SHA256:new"}),
		http.StatusConflict, "no new host key to accept anymore")

	// Sync now says what the sync read, or why it failed, with its code.
	checkRedirect(t, "syncing", admin.post(page+"/sync", nil), page)
	checkPage(t, "after syncing", admin.get(page), http.StatusOK, "Synced.", "The bindings read 3f2a9c1e0b7d.")
	admin.post(page+"/sync", nil)
	checkPage(t, "after syncing again", admin.get(page), http.StatusOK, "Nothing new: the bindings had read 3f2a9c1e0b7d already.")
	api.git.syncCode = "auth_failed"
	admin.post(page+"/sync", nil)
	checkPage(t, "after a sync that failed", admin.get(page), http.StatusOK, "Sync failed.", "The forge refused the deploy key.", "auth_failed")
	api.git.syncCode = ""

	// Edit repository sends every field, and what the API refuses shows
	// under its field.
	rec = admin.post(page, map[string]string{"name": "infra", "url": repo.url, "branch": "prod", "auth": "ssh_key", "poll_interval_seconds": "30"})
	checkPage(t, "saving a short poll", rec, http.StatusUnprocessableEntity, "Repository not saved.",
		"Poll interval (seconds) isn't 0, for never, or 60 to 86400 seconds.")
	checkHTML(t, "saving a short poll", rec, `<input type="hidden" name="next" value="`+page+`">`)
	checkRedirect(t, "saving", admin.post(page, map[string]string{"name": "infra", "url": repo.url, "branch": "prod", "auth": "ssh_key",
		"https_username": "left-over", "poll_interval_seconds": "0"}), page)
	body := lastJSON(t, api, "/git/repositories/"+repo.id)
	if body["branch"] != "prod" || body["poll_interval_seconds"] != float64(0) || body["https_username"] != nil {
		t.Errorf("saving: the API got %v", body)
	}
	checkPage(t, "after saving", admin.get(page), http.StatusOK, "Repository saved.", "Never: only the webhook and Sync now sync it")

	// Rotating the secret shows the new one once.
	checkPage(t, "the rotation's page", admin.get(page+"/webhook-secret"), http.StatusOK,
		"Deliveries signed with the old one are refused from then on")
	checkRedirect(t, "rotating", admin.post(page+"/webhook-secret", nil), page)
	checkPage(t, "after rotating", admin.get(page), http.StatusOK, "Webhook secret rotated.", repo.secret)

	// A repository that a binding reads can't be deleted.
	b := api.addGitBinding(repo, bindingPlatformDocs, "", "docs/")
	checkPage(t, "the delete page", admin.get(page+"/delete"), http.StatusOK, "Delete repository")
	checkPage(t, "deleting one in use", admin.post(page+"/delete", nil), http.StatusConflict,
		"Repository not deleted.", "The repository has 1 binding(s): delete them first.")
	api.git.bindings = nil
	_ = b
	checkRedirect(t, "deleting", admin.post(page+"/delete", nil), adminGitPath)
	checkPage(t, "after deleting", admin.get(adminGitPath), http.StatusOK, "Repository deleted.")
	checkPage(t, "a repository that's gone", admin.get(page), http.StatusNotFound)
}

func TestPlatformBindings(t *testing.T) {
	api := newFakeAPI().withAdmin()
	admin := signedInAs(t, api, adminEmail)
	infra := api.addGitRepo("infra")
	other := api.addGitRepo("other")
	web := api.addProject("web", map[string][]string{adminEmail: {"owner"}})
	page := gitRepoPath(infra.id)

	// Neither is bound: each has its form.
	rec := admin.get(page)
	checkHTML(t, "unbound", rec,
		`<form method="post" action="`+page+`/bindings/docs" class="space-y-4">`,
		`<input id="path-docs" name="path" type="text" value="" class="field" autocapitalize="none" spellcheck="false" aria-describedby="path-docs-hint">`,
		`<form method="post" action="`+page+`/bindings/playbooks" class="space-y-4">`)
	checkPage(t, "unbound", rec, http.StatusOK, "No project reads the repository.")

	// Binding the docs, and a folder that the API refuses.
	checkRedirect(t, "binding the docs", admin.post(page+"/bindings/docs", map[string]string{"path": ""}), page)
	if body := lastJSON(t, api, "/git/platform-bindings/docs"); body["repository_id"] != infra.id || body["path"] != "" {
		t.Errorf("binding the docs: the API got %v", body)
	}
	rec = admin.get(page)
	checkPage(t, "bound", rec, http.StatusOK, "Company docs bound.", "A sync reads docs/ now.", "Pending")
	checkHTML(t, "bound", rec, `<a href="`+page+`/bindings/docs/delete" class="btn btn-danger-ghost btn-sm">Delete binding`)
	checkPage(t, "binding again", admin.post(page+"/bindings/docs", nil), http.StatusConflict,
		"Company docs not bound.", "A binding of this kind exists already")

	// The other repository's page says where they're bound.
	checkHTML(t, "bound elsewhere", admin.get(gitRepoPath(other.id)),
		`Bound to another repository: <a href="`+page+`" class="link wrap-anywhere">infra</a>`)

	// Pause and Resume.
	checkRedirect(t, "pausing", admin.post(page+"/bindings/docs/pause", nil), page)
	checkPage(t, "paused", admin.get(page), http.StatusOK, "Binding paused.", "Paused by a user.")
	checkRedirect(t, "resuming", admin.post(page+"/bindings/docs/resume", nil), page)
	checkPage(t, "resuming again", admin.post(page+"/bindings/docs/resume", nil), http.StatusConflict, "Binding not resumed.",
		"The binding isn't paused.")
	checkPage(t, "an action that isn't one", admin.post(page+"/bindings/docs/explode", nil), http.StatusNotFound)
	checkPage(t, "a binding that isn't one", admin.post(page+"/bindings/secrets", nil), http.StatusNotFound)

	// The projects' bindings of the repository.
	pb := api.addGitBinding(infra, bindingProject, web.id, "projects/web/")
	pb.errors = []apiGitProblem{{Path: "projects/web/big.iso", Message: "is over 1 MB"}}
	checkInOrder(t, "a project's binding", admin.get(page), "Projects' bindings",
		`<a href="/projects/`+web.id+`/settings/git" class="link wrap-anywhere">web</a>`, "projects/web/", "Synced", "3f2a9c1e0b7d")

	// Deleting takes a page of its own.
	rec = admin.get(page + "/bindings/docs/delete")
	checkPage(t, "the delete page", rec, http.StatusOK, "Delete binding")
	checkHTML(t, "the delete page", rec, "they're gone from Docs until a binding reads them again")
	checkRedirect(t, "deleting", admin.post(page+"/bindings/docs/delete", nil), page)
	checkPage(t, "deleted", admin.get(page), http.StatusOK, "Binding deleted.")
	checkPage(t, "deleting another's", admin.get(gitRepoPath(other.id)+"/bindings/docs/delete"), http.StatusNotFound)
}

func TestProjectGitSettings(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	web := api.addProject("web", map[string][]string{adminEmail: {"owner"}, memberEmail: {"maintainer"}})
	settings := "/projects/" + web.id + "/settings"
	git := settings + "/git"
	m := signedInAs(t, api, memberEmail)

	// Without repositories, the page says who connects one.
	rec := m.get(git)
	checkPage(t, "no repositories", rec, http.StatusOK, "No git repository is connected yet.", "Ask an admin to connect one")
	checkHTML(t, "no repositories", rec,
		`<a href="`+settings+`" class="px-2 sm:px-4">General</a><a href="`+git+`" class="px-2 sm:px-4" aria-current="page">Git</a>`,
		`<a href="`+settings+`" class="sidenav-link" aria-current="page">`)
	checkHTML(t, "the General tab", m.get(settings), `<a href="`+git+`" class="px-2 sm:px-4">Git</a>`)

	// The form: the repositories to choose from, and the folder, whose
	// default the hint names.
	infra := api.addGitRepo("infra")
	rec = m.get(git)
	checkHTML(t, "the form", rec,
		`<option value="`+infra.id+`">infra (ssh://git@forgejo.example:2222/acme/infra.git, main)</option>`,
		"projects/web/ by default")

	// A maintainer binds only the project's own folder.
	rec = m.post(git, map[string]string{"repository_id": infra.id, "path": "projects/other/"})
	checkPage(t, "another folder", rec, http.StatusUnprocessableEntity, "Binding not created.", "Folder isn't in projects/web/.")
	checkHTML(t, "another folder", rec, `value="projects/other/"`, `<option value="`+infra.id+`" selected>`)
	checkRedirect(t, "binding", m.post(git, map[string]string{"repository_id": infra.id}), git)

	// The binding: its repository, which links nowhere for a maintainer,
	// its folder, status, last commit and errors, and its actions.
	b := api.git.bindings[0]
	b.status, b.lastCommit, b.files = "ok", fakeGitCommit, 7
	b.errors = []apiGitProblem{{Path: "projects/web/link", Message: "is a symbolic link"}}
	rec = m.get(git)
	checkPage(t, "the binding", rec, http.StatusOK, "Binding created.", "A sync reads projects/web/ now.", "Synced", fakeGitCommit,
		"projects/web/link", "Is a symbolic link.", "Errors")
	checkHTML(t, "the binding", rec, `<button type="submit" class="btn btn-primary" data-busy="Syncing…">Sync now</button>`,
		`<form method="post" action="`+git+`/pause">`)
	if strings.Contains(rec.Body.String(), `href="/admin/git/`) {
		t.Error("the binding, as a maintainer: a link to the repository's page")
	}
	checkHTML(t, "the binding, as an admin", signedInAs(t, api, adminEmail).get(git), `<a href="/admin/git/`+infra.id+`" class="link">infra</a>`)

	// Sync now, Pause, and a pause for a lost permission, which says why.
	checkRedirect(t, "syncing", m.post(git+"/sync", nil), git)
	checkPage(t, "synced", m.get(git), http.StatusOK, "Synced.")
	checkRedirect(t, "pausing", m.post(git+"/pause", nil), git)
	b.reason, b.permission = "its user no longer holds git_bindings.manage in the project", "git_bindings.manage"
	rec = m.get(git)
	checkPage(t, "paused", rec, http.StatusOK, "The binding is paused.", "Its user no longer holds git_bindings.manage in the project.")
	checkHTML(t, "paused", rec, `<form method="post" action="`+git+`/resume">`)
	checkRedirect(t, "resuming", m.post(git+"/resume", nil), git)

	// Deleting takes a page of its own.
	checkPage(t, "the delete page", m.get(git+"/delete"), http.StatusOK, "Delete binding", "infra", "projects/web/")
	checkRedirect(t, "deleting", m.post(git+"/delete", nil), git)
	checkPage(t, "deleted", m.get(git), http.StatusOK, "Binding deleted.", "Bind a folder")

	// A viewer gets the 403 page, without a call, and no Settings.
	api.project(web.id).roles[memberEmail] = []string{"viewer"}
	before := len(api.callsTo("/projects/" + web.id + "/git/binding"))
	checkPage(t, "as a viewer", m.get(git), http.StatusForbidden, gitBindingNotAllowed)
	checkPage(t, "posting as a viewer", m.post(git+"/sync", nil), http.StatusForbidden, gitBindingNotAllowed)
	if len(api.callsTo("/projects/"+web.id+"/git/binding")) != before {
		t.Error("as a viewer: a call of the API")
	}
}
