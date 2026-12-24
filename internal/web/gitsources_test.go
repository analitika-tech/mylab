package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The forge's page of a file at a commit, as DOC-03's forge.go makes it
// from the repository's URL.
func TestForgeFileURL(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tt := range []struct{ repo, path, want string }{
		{"ssh://git@forge.example.test:2222/example/handbook.git", "docs/a b/notes.md",
			"https://forge.example.test/example/handbook/src/commit/" + sha + "/docs/a%20b/notes.md"},
		{"git@forgejo.example:acme/infra.git", "playbooks/x.yml", "https://forgejo.example/acme/infra/src/commit/" + sha + "/playbooks/x.yml"},
		{"https://gitea.example:8443/acme/infra", "x.md", "https://gitea.example:8443/acme/infra/src/commit/" + sha + "/x.md"},
		{"https://gitea.example:443/acme/infra", "x.md", "https://gitea.example/acme/infra/src/commit/" + sha + "/x.md"},
		{"http://forgejo:3000/e2e/company.git", "a.yml", "http://forgejo:3000/e2e/company/src/commit/" + sha + "/a.yml"},
		{"https://github.com/acme/infra.git", "docs/x.md", "https://github.com/acme/infra/blob/" + sha + "/docs/x.md"},
		{"git@github.com:acme/infra.git", "x.yml", "https://github.com/acme/infra/blob/" + sha + "/x.yml"},
		{"https://gitlab.com/acme/group/infra.git", "docs/x.md", "https://gitlab.com/acme/group/infra/-/blob/" + sha + "/docs/x.md"},
		{"ssh://git@[2001:db8::1]:2222/acme/infra.git", "x", "https://[2001:db8::1]/acme/infra/src/commit/" + sha + "/x"},
	} {
		if got := forgeFileURL(tt.repo, sha, tt.path); got != tt.want {
			t.Errorf("forgeFileURL(%s, %s) = %s, want %s", tt.repo, tt.path, got, tt.want)
		}
	}
	for _, repo := range []string{"file:///tmp/x.git", "/tmp/x.git", ""} {
		if got := forgeFileURL(repo, sha, "x"); got != "" {
			t.Errorf("forgeFileURL(%s) = %s, want none", repo, got)
		}
	}
}

// A project's playbook that git manages (GIT-02, UI-42): the list tags it,
// its page shows where git keeps it, with the commit and a link to the
// forge, and Detach in place of its form and of Delete playbook; detached,
// it's a normal playbook, with Attach.
func TestPlaybookFromGit(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withPlaybooksLab(api)
	plain := api.addPlaybook(lab, "Plain", pingPlaybook)
	pb := api.addPlaybook(lab, "node-setup", pingPlaybook)
	pb.managed = true
	repo := api.addGitRepo("infra")
	b := api.addGitBinding(repo, bindingProject, lab.id, "projects/lab/")
	pb.bindingID = b.id
	gone := api.addPlaybook(lab, "old", pingPlaybook)
	gone.managed, gone.missing = true, true
	page := playbookURL(lab, pb.id)
	admin := signedInAs(t, api, adminEmail)

	rec := admin.get(playbooksURL(lab))
	checkInOrder(t, "the list", rec, ">Plain</a>", ">node-setup</a>", `<span class="tag tag-sm">Git</span>`,
		">old</a>", `<span class="tag tag-sm">Git</span>`, `<span class="tag tag-sm">Missing from git</span>`)
	if strings.Contains(strings.Split(strings.Split(rec.Body.String(), ">Plain</a>")[1], "</tr>")[0], "Git") {
		t.Error("the list: a playbook that isn't from git, tagged Git")
	}

	rec = admin.get(page)
	checkPage(t, "a playbook that git manages", rec, http.StatusOK, "Managed by git", "Add a playbook",
		"projects/lab/playbooks/node-setup.yml", "Git manages the playbook")
	checkInOrder(t, "the badge", rec, `<h1 class="text-heading-04 wrap-anywhere">node-setup</h1>`, `<span class="tag">Git</span>`,
		`<span class="font-mono text-code-02">9fceb02d0ae5</span>`, "Add a playbook")
	checkHTML(t, "a playbook that git manages", rec,
		`<a href="https://forgejo.example/acme/infra/src/commit/9fceb02d0ae598e95dc970b74767f19372d61af8/projects/lab/playbooks/node-setup.yml" class="link">View on the forge</a>`,
		`<form method="post" action="`+page+`/detach"><button type="submit" class="btn btn-secondary">Detach from git</button>`,
		`<pre id="content"`)
	for _, unwanted := range []string{`<h2 class="text-heading-03">Edit playbook</h2>`, "Delete playbook", `action="` + page + `" class="panel`} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("a playbook that git manages: %s, want Detach in its place", unwanted)
		}
	}
	checkPage(t, "a playbook whose file is gone", admin.get(playbookURL(lab, gone.id)), http.StatusOK,
		"Missing from git.", "Its file is gone from the repository")
	if strings.Contains(admin.get(playbookURL(lab, plain.id)).Body.String(), "source-git") {
		t.Error("a playbook that isn't from git: the Git section")
	}

	// A post of a stale form says why git refuses it, without a form.
	rec = admin.post(page, map[string]string{"name": "node-setup", "content": pingPlaybook})
	checkPage(t, "saving a playbook that git manages", rec, http.StatusConflict, "Playbook not saved.",
		"The playbook is managed by git")

	// Detach makes it a normal playbook, with its form, and Attach.
	checkRedirect(t, "detaching", admin.post(page+"/detach", nil), page)
	if !pb.detached || pb.managed {
		t.Errorf("detaching: %+v", pb)
	}
	rec = admin.get(page)
	checkPage(t, "a detached playbook", rec, http.StatusOK, "Playbook detached from git.", "Detached from git", "Edit playbook",
		"Delete playbook")
	checkHTML(t, "a detached playbook", rec, `<form method="post" action="`+page+`/attach"><button type="submit" class="btn btn-primary">Attach to git</button>`)
	if strings.Contains(rec.Body.String(), `<span class="tag">Git</span>`) {
		t.Error("a detached playbook: the Git badge")
	}
	checkRedirect(t, "attaching", admin.post(page+"/attach", nil), page)
	checkPage(t, "an attached playbook", admin.get(page), http.StatusOK, "Playbook attached to git.", "Managed by git")
	checkPage(t, "detaching one that isn't from git", admin.post(playbookURL(lab, plain.id)+"/detach", nil), http.StatusConflict,
		"Playbook not detached.", "The playbook didn't come from git")

	// A reader sees where git keeps it, without Detach; a post of it is the
	// 403 page, without a call.
	reader := signedInAs(t, api, playbookReaderEmail)
	rec = reader.get(page)
	checkPage(t, "a reader", rec, http.StatusOK, "Managed by git", detachPlaybookNotAllowed)
	if strings.Contains(rec.Body.String(), "/detach") {
		t.Error("a reader: Detach")
	}
	before := len(api.callsTo("/projects/" + lab.id + "/playbooks/" + pb.id + "/detach"))
	checkPage(t, "a reader's detach", reader.post(page+"/detach", nil), http.StatusForbidden, detachPlaybookNotAllowed)
	if len(api.callsTo("/projects/"+lab.id+"/playbooks/"+pb.id+"/detach")) != before {
		t.Error("a reader's detach: a call of the API")
	}
}

// A platform playbook that git manages: its page under Administration has
// Detach in place of its form, and a project's page of it shows where git
// keeps it, without Detach.
func TestPlatformPlaybookFromGit(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}, memberEmail: {"viewer"}})
	pb := api.addPlatformPlaybook("create-vm", "- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n")
	pb.managed = true
	repo := api.addGitRepo("infra")
	b := api.addGitBinding(repo, bindingPlatformPlaybooks, "", "playbooks/")
	pb.bindingID = b.id
	page := adminPlaybookPath(pb.id)
	admin := signedInAs(t, api, adminEmail)

	checkHTML(t, "the list", admin.get(adminPlaybooksPath), `>create-vm</a><span class="flex flex-wrap gap-1"><span class="tag tag-sm">Git</span>`)
	rec := admin.get(page)
	checkPage(t, "the page", rec, http.StatusOK, "Managed by git", "Content")
	checkHTML(t, "the page", rec, `action="`+page+`/detach"`, `class="link">View on the forge</a>`)
	if strings.Contains(rec.Body.String(), "Edit playbook") || strings.Contains(rec.Body.String(), "Delete playbook") {
		t.Error("the page: Edit or Delete, want Detach")
	}
	rec = admin.post(page, map[string]string{"name": "create-vm", "content": pb.content})
	checkPage(t, "saving it", rec, http.StatusConflict, "Playbook not saved.", "The playbook is managed by git")

	checkRedirect(t, "detaching", admin.post(page+"/detach", nil), page)
	checkPage(t, "detached", admin.get(page), http.StatusOK, "Playbook detached from git.", "Edit playbook", "Attach to git")
	checkRedirect(t, "attaching", admin.post(page+"/attach", nil), page)

	// In a project: the badge and where git keeps it, without Detach, and
	// without the forge's link for a member who can't read the binding.
	rec = signedInAs(t, api, memberEmail).get("/projects/" + lab.id + "/playbooks/platform/" + pb.id)
	checkPage(t, "in a project", rec, http.StatusOK, "Managed by git",
		"The platform's admins detach it, or attach it again, under Administration → Playbooks.")
	if strings.Contains(rec.Body.String(), "/detach") || strings.Contains(rec.Body.String(), "View on the forge") {
		t.Error("in a project, as a member: Detach, or the forge's link")
	}
	checkHTML(t, "the catalog", signedInAs(t, api, memberEmail).get("/projects/"+lab.id+"/playbooks/platform"),
		`<span class="tag tag-sm">Git</span>`)
}

// A stack that git manages (GIT-03, UI-42): the list tags it, its page shows
// where git keeps it, a paused auto-deploy and why, and Detach in place of
// its description's form, its Compose file's and Delete stack, while its
// deploy stays; its revisions say which came from git; a restore warns that
// it pauses the auto-deploy; detached, it has its forms, and Attach.
func TestStackFromGit(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, hello := withStacksLab(api)
	hello.managed = true
	repo := api.addGitRepo("infra")
	b := api.addGitBinding(repo, bindingProject, lab.id, "projects/lab/")
	hello.git.bindingID = b.id
	hello.addRevision(helloV2, "Caddy 2.10", "git", 0).commit = fakeGitCommit
	hello.git.paused = "ops@example.com restored revision 1, as revision 3: auto-deploy resumes with the next push that changes projects/lab/hello/compose.yaml"
	hello.addRevision(helloCompose, "", "restore", 1)
	gone := api.addStack(lab, "gone", helloCompose)
	gone.managed, gone.git.missing = true, true
	page := stackURL(lab, hello)
	admin := signedInAs(t, api, adminEmail)

	checkInOrder(t, "the list", admin.get(stacksURL(lab)), ">hello</a>", `<span class="tag tag-sm">Git</span>`,
		">gone</a>", `<span class="tag tag-sm">Git</span>`, `<span class="tag tag-sm">Missing from git</span>`)

	rec := admin.get(page)
	checkPage(t, "a stack that git manages", rec, http.StatusOK, "Managed by git", "Auto-deploy is paused.",
		"ops@example.com restored revision 1, as revision 3: auto-deploy resumes with the next push that changes projects/lab/hello/compose.yaml.",
		"Deploying and removing it from the cluster stay as they are", "projects/lab/hello/compose.yaml")
	checkInOrder(t, "the badge", rec, `<span class="tag">Git</span>`, `<span class="font-mono text-code-02">`+shortCommit(fakeGitCommit)+`</span>`)
	checkHTML(t, "a stack that git manages", rec,
		`<form method="post" action="`+page+`/detach"><button type="submit" class="btn btn-secondary">Detach from git</button>`,
		`class="link">View on the forge</a>`, `data-busy="Deploying…"`)
	for _, unwanted := range []string{"Save description", "Save revision", "Delete stack"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("a stack that git manages: %s, want Detach in its place", unwanted)
		}
	}
	checkPage(t, "a stack whose file is gone", admin.get(stackURL(lab, gone)), http.StatusOK, "Missing from git.",
		"and nothing is undeployed")

	// Its revisions say which came from git, with the commit.
	checkInOrder(t, "the revisions", admin.get(page+"/revisions"), "Revision 3", "Restored from revision 1",
		"Revision 2", `Git <span class="font-mono text-code-02">`+shortCommit(fakeGitCommit)+`</span>`)
	checkPage(t, "a revision from git", admin.get(page+"/revisions/2"), http.StatusOK, "Caddy 2.10",
		"Git manages the stack: a restore pauses its binding's auto-deploy for it")

	// A post of a form that's out of date says why, in the Git section.
	rec = admin.postValues(page, url.Values{"description": {"Mine"}})
	checkPage(t, "saving its description", rec, http.StatusConflict, "Description not saved.", "The stack is managed by git")

	// Detach makes it a normal stack, with its forms, and Attach.
	checkRedirect(t, "detaching", admin.post(page+"/detach", nil), page)
	if hello.managed || !hello.git.detached {
		t.Errorf("detaching: %+v", hello.git)
	}
	rec = admin.get(page)
	checkPage(t, "a detached stack", rec, http.StatusOK, "Stack detached from git.", "Detached from git", "Save description",
		"Save revision", "Delete stack")
	checkHTML(t, "a detached stack", rec, `action="`+page+`/attach"><button type="submit" class="btn btn-primary">Attach to git</button>`)
	checkRedirect(t, "attaching", admin.post(page+"/attach", nil), page)
	checkPage(t, "an attached stack", admin.get(page), http.StatusOK, "Stack attached to git.", "Managed by git")
	checkPage(t, "detaching one that isn't from git", admin.post(stackURL(lab, api.addStack(lab, "plain", helloCompose))+"/detach", nil),
		http.StatusConflict, "Stack not detached.")

	// A reader sees it, without Detach; a post of it is the 403 page.
	r := signedInAs(t, api, stackReaderEmail)
	rec = r.get(page)
	checkPage(t, "a reader", rec, http.StatusOK, "Managed by git", detachStackNotAllowed)
	if strings.Contains(rec.Body.String(), "/detach") {
		t.Error("a reader: Detach")
	}
	checkPage(t, "a reader's detach", r.post(page+"/detach", nil), http.StatusForbidden, detachStackNotAllowed)
}

// A resource that git manages (GIT-03, UI-42), as a stack: Detach in place
// of its details' form, its file's and Delete resource, while its deploy
// stays.
func TestResourceFromGit(t *testing.T) {
	api := newFakeAPI().withAdmin()
	shop, _, whoami := withKubeLab(api)
	whoami.managed = true
	whoami.addRevision(whoamiV2, "Two replicas", "git", 0)
	page := resourceURL(shop, whoami)
	admin := signedInAs(t, api, adminEmail)

	checkInOrder(t, "the list", admin.get(resourcesURL(shop)), `>whoami</a>`, `<span class="tag tag-sm">Git</span>`)
	rec := admin.get(page)
	checkPage(t, "a resource that git manages", rec, http.StatusOK, "Managed by git", "Default namespace",
		"whoami.yaml")
	checkHTML(t, "a resource that git manages", rec, `action="`+page+`/detach"`, `data-busy="Deploying…"`)
	for _, unwanted := range []string{"Save details", "Save revision", "Delete resource"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("a resource that git manages: %s, want Detach in its place", unwanted)
		}
	}
	checkPage(t, "a revision", admin.get(page+"/revisions/1"), http.StatusOK,
		"Git manages the resource: a restore pauses its binding's auto-deploy for it")
	checkRedirect(t, "detaching", admin.post(page+"/detach", nil), page)
	checkPage(t, "a detached resource", admin.get(page), http.StatusOK, "Resource detached from git.", "Save details", "Save revision",
		"Delete resource", "Attach to git")
}

// A project's binding's auto-deploy (GIT-03, UI-42): its state, the objects
// whose auto-deploy a restore paused, turning it on and off, which takes
// deployments.create to turn on, and creating a binding with it.
func TestAutoDeploy(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	web := api.addProject("web", map[string][]string{adminEmail: {"owner"}, memberEmail: {"maintainer"}})
	repo := api.addGitRepo("infra")
	git := "/projects/" + web.id + "/settings/git"
	admin := signedInAs(t, api, adminEmail)

	// Creating a binding with auto-deploy, which the maintainer, without
	// deployments.create, has no checkbox for.
	if strings.Contains(signedInAs(t, api, memberEmail).get(git).Body.String(), `name="auto_deploy"`) {
		t.Error("the maintainer's form: Auto-deploy")
	}
	checkHTML(t, "the owner's form", admin.get(git), `<input id="auto-deploy" name="auto_deploy" value="true" type="checkbox"`)
	checkRedirect(t, "binding with auto-deploy", admin.post(git, map[string]string{"repository_id": repo.id, "auto_deploy": "true"}), git)
	b := api.git.bindings[0]
	if !b.autoDeploy {
		t.Error("binding with auto-deploy: off")
	}
	b.paused = []map[string]any{{"kind": "stack", "id": "st-1", "name": "caddy", "path": "projects/web/caddy/compose.yaml",
		"paused_at": fakeCreated, "paused_by": "u-admin", "reason": "ops@example.com restored revision 2, as revision 4: auto-deploy resumes with the next push that changes projects/web/caddy/compose.yaml"}}
	rec := admin.get(git)
	checkPage(t, "auto-deploy on", rec, http.StatusOK, "Auto-deploy is on", "Turn auto-deploy off", "Auto-deploy paused by a restore",
		"ops@example.com restored revision 2, as revision 4")
	checkHTML(t, "auto-deploy on", rec, `<a href="/projects/`+web.id+`/stacks/st-1" class="link font-mono wrap-anywhere">caddy</a>`)

	checkRedirect(t, "turning it off", admin.post(git+"/auto-deploy", map[string]string{"auto_deploy": "false"}), git)
	checkPage(t, "auto-deploy off", admin.get(git), http.StatusOK, "Auto-deploy off.", "Turn auto-deploy on")
	if b.autoDeploy {
		t.Error("turning it off: on")
	}
	if calls := callsOf(api, http.MethodPatch, "/projects/"+web.id+"/git/binding"); len(calls) != 1 || calls[0].body != `{"auto_deploy":false}` {
		t.Errorf("turning it off: the API got %v", calls)
	}

	// The maintainer may not turn it on: no button, and a post is the 403
	// page, without a call.
	m := signedInAs(t, api, memberEmail)
	rec = m.get(git)
	checkPage(t, "the maintainer", rec, http.StatusOK, autoDeployNotAllowed)
	if strings.Contains(rec.Body.String(), "Turn auto-deploy on") {
		t.Error("the maintainer: Turn auto-deploy on")
	}
	before := len(callsOf(api, http.MethodPatch, "/projects/"+web.id+"/git/binding"))
	checkPage(t, "the maintainer's post", m.post(git+"/auto-deploy", map[string]string{"auto_deploy": "true"}), http.StatusForbidden,
		autoDeployNotAllowed)
	if len(callsOf(api, http.MethodPatch, "/projects/"+web.id+"/git/binding")) != before {
		t.Error("the maintainer's post: a call of the API")
	}
	checkRedirect(t, "turning it on", admin.post(git+"/auto-deploy", map[string]string{"auto_deploy": "true"}), git)
	checkPage(t, "auto-deploy on again", admin.get(git), http.StatusOK, "Auto-deploy on.")
}

// A deployment that a binding's auto-deploy started (GIT-03) says so in a
// stack's deployments: its trigger, gitops, as GitOps.
func TestGitOpsTrigger(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, hello := withStacksLab(api)
	d := api.addDeployment(lab, hello, actionDeploy, runSucceeded, "")
	d.trigger = "gitops"
	checkInOrder(t, "the deployments", signedInAs(t, api, adminEmail).get(stackURL(lab, hello)+"/deployments"),
		`<td class="whitespace-nowrap">GitOps</td>`)
}
