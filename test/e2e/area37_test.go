//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// pushFiles commits the files to e2e/<repo>'s main through Forgejo's API,
// in one commit, creating each or updating it, and returns the commit's ID.
func (f *forgejoAPI) pushFiles(t *testing.T, repo, message string, files map[string]string) string {
	t.Helper()
	var ops []map[string]any
	for _, path := range slices.Sorted(maps.Keys(files)) {
		op := map[string]any{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString([]byte(files[path]))}
		if status, out := f.call(t, "GET", "/repos/e2e/"+repo+"/contents/"+path, nil); status == http.StatusOK {
			var o obj
			if err := json.Unmarshal(out, &o); err != nil {
				t.Fatalf("Forgejo's %s: %v", path, err)
			}
			op["operation"], op["sha"] = "update", o.str("sha")
		}
		ops = append(ops, op)
	}
	o := f.must(t, http.StatusCreated, "POST", "/repos/e2e/"+repo+"/contents", map[string]any{
		"files": ops, "message": message, "branch": "main",
	})
	return o.str("commit.sha")
}

// companyItem returns the item of the docs' navigation at path, below
// items, or nil.
func companyItem(items []obj, path string) obj {
	for _, it := range items {
		if it.str("path") == path {
			return it
		}
		if found := companyItem(toObjs(it.get("items")), path); found != nil {
			return found
		}
	}
	return nil
}

// areaCompanyDocs: the company's docs from git (DOC-03), with the
// environment's Forgejo, as area 36 has it. The admin binds e2e/company's
// docs/, and e2e's maintainer the project's folder, whose docs/ are the
// project's docs. The folders are the navigation, and README.md files the
// pages: every signed-in user reads the platform's, and e2e's members its
// own, which nobody else finds. A push shows within seconds, a broken link
// is a problem of its page alone, and without a session nothing is read.
func areaCompanyDocs(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	viewer := s.user(t, "viewer")
	outsider := s.user(t, "maintainer-b")
	project := s.id(t, "project", "e2e")
	fj := s.forgejo(t)

	// A rerun starts from no binding of the area's, and a new e2e/company.
	s.run(t, call{user: admin, args: []string{"git", "binding", "delete", "--project", "e2e"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "docs-binding", "delete"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "repo", "delete", "company"}, poll: true})
	if status, out := fj.call(t, "DELETE", "/repos/e2e/company", nil); status != 204 && status != 404 {
		t.Fatalf("deleting e2e/company: %d %s", status, out)
	}
	fj.must(t, 201, "POST", "/user/repos", map[string]any{"name": "company", "private": true, "auto_init": true,
		"default_branch": "main"})

	// 1. The docs, pushed, and bound: docs/ for the platform, and
	// projects/e2e/ for e2e, whose docs/ are its docs.
	png := "\x89PNG\r\n\x1a\ne2e"
	head := fj.pushFiles(t, "company", "Add the docs", map[string]string{
		"docs/README.md":              "# Company\n\nThe [decisions](decisions/), and [the notes](decisions/notes.md).\n",
		"docs/decisions/README.md":    "# Decisions\n\nEvery decision.\n",
		"docs/decisions/b/README.md":  "# Decision B\n\nWe chose the first option.\n\n![The flow](flow.png)\n",
		"docs/decisions/b/flow.png":   png,
		"docs/decisions/notes.md":     "# Notes\n\nwombat\n",
		"docs/site/master/README.md":  "# The master\n\nIt runs in Docker.\n",
		"projects/e2e/docs/README.md": "# e2e\n\nThe project's runbook: capybara.\n",
	})
	repo := s.labObj(t, admin, "git", "repo", "create", "--url", "ssh://git@forgejo:2222/e2e/company.git", "--branch", "main")
	fj.must(t, 201, "POST", "/repos/e2e/company/keys", map[string]any{"title": "mylab", "key": repo.str("deploy_key"),
		"read_only": true})
	fj.must(t, 201, "POST", "/repos/e2e/company/hooks", map[string]any{
		"type": "forgejo", "active": true, "events": []string{"push"},
		"config": map[string]any{"url": repo.str("webhook_url"), "content_type": "json", "secret": repo.str("webhook_secret")},
	})
	s.labObj(t, admin, "git", "docs-binding", "create", "--repo", "company")
	s.labObj(t, maintainer, "git", "binding", "create", "--repo", "company", "--project", "e2e")
	synced := s.labObj(t, admin, "git", "repo", "sync", "company")
	mustEqual(t, "the sync", fmt.Sprint(synced.get("ok")), "true")
	mustEqual(t, "the sync's commit", synced.str("commit"), head)

	// 2. The tree: the folders, as deep as they go, site without a page,
	// and no notes, which isn't a README.md. A page has its commit.
	tree := s.labObj(t, viewer, "docs", "--company")
	mustEqual(t, "the docs' folder", tree.str("folder"), "docs/")
	mustEqual(t, "the docs' commit", tree.str("commit"), head)
	mustEqual(t, "the top's folders", strings.Join(names(tree.items(), "path"), " "), "decisions site")
	for path, hasPage := range map[string]string{"decisions": "true", "decisions/b": "true", "site": "false", "site/master": "true"} {
		it := companyItem(tree.items(), path)
		if it == nil {
			t.Fatalf("the tree lacks %s: %v", path, tree.get("items"))
		}
		mustEqual(t, path+"'s has_page", it.str("has_page"), hasPage)
	}
	mustEqual(t, "site's subfolders", strings.Join(names(toObjs(companyItem(tree.items(), "site").get("items")), "path"), " "), "site/master")
	if it := companyItem(tree.items(), "decisions/notes"); it != nil {
		t.Errorf("notes.md is in the tree: %v", it)
	}
	b := s.labObj(t, viewer, "docs", "--company", "decisions/b")
	mustEqual(t, "decisions/b's commit", b.str("commit"), head)
	mustEqual(t, "decisions/b's file", b.str("file"), "docs/decisions/b/README.md")
	mustContain(t, "decisions/b's image", b.str("html"), `src="/docs/company/decisions/b/flow.png"`)
	mustContain(t, "decisions/b's Markdown", s.lab(t, viewer, "docs", "--company", "decisions/b"), "We chose the first option.")
	mustEqual(t, "the image", s.lab(t, viewer, "docs", "--company", "decisions/b/flow.png"), png)

	// 3. The home page's links: a folder opens its page, and another
	// Markdown file goes to the forge, at the synced commit. notes.md isn't
	// served.
	home := tree.str("home.html")
	mustContain(t, "the home page's link to decisions/", home, `href="/docs/company/decisions"`)
	mustContain(t, "the home page's link to notes.md", home,
		`href="https://forgejo/e2e/company/src/commit/`+head+`/docs/decisions/notes.md"`)
	s.labRefused(t, viewer, "company_docs_page_not_found", "docs", "--company", "decisions/notes.md")

	// 4. The search: not notes.md's words; the project's for its members
	// alone, who read its docs, and nobody else (404).
	if found := s.labObj(t, viewer, "docs", "search", "--company", "wombat").items(); len(found) != 0 {
		t.Errorf("the search finds notes.md: %v", found)
	}
	found := s.labObj(t, viewer, "docs", "search", "--company", "capybara").items()
	if len(found) != 1 || found[0].str("project_id") != project || found[0].str("project_name") != "e2e" || found[0].str("path") != "" {
		t.Errorf("a member's search for the project's word: %v", found)
	}
	if found := s.labObj(t, outsider, "docs", "search", "--company", "capybara").items(); len(found) != 0 {
		t.Errorf("a non-member's search finds the project's docs: %v", found)
	}
	mustEqual(t, "the project's docs' folder", s.labObj(t, viewer, "docs", "--company", "--project", "e2e").str("folder"),
		"projects/e2e/docs/")
	mustContain(t, "the project's home page", s.lab(t, viewer, "docs", "--company", "--project", "e2e", "/"), "capybara")
	s.labRefused(t, outsider, "project_not_found", "docs", "--company", "--project", project)
	s.labRefused(t, outsider, "project_not_found", "docs", "--company", "--project", project, "/")

	// 5. A push shows within seconds, through the webhook. A page with a
	// link to a missing file names it, and the others are still served.
	fj.pushFiles(t, "company", "Change b", map[string]string{"docs/decisions/b/README.md": "# Decision B\n\nWe chose the second option.\n"})
	waitFor(t, 10*time.Second, "decisions/b's new text", func() (bool, string) {
		res := s.run(t, call{user: viewer, args: []string{"docs", "--company", "decisions/b"}, poll: true})
		return strings.Contains(res.stdout, "second option"), res.stdout + res.stderr
	})
	head = fj.pushFiles(t, "company", "Add c", map[string]string{"docs/decisions/c/README.md": "# Decision C\n\nSee [the plan](plan.md).\n"})
	var binding obj
	waitFor(t, time.Minute, "the sync of "+head, func() (bool, string) {
		binding = s.labObj(t, admin, "git", "docs-binding", "get")
		return binding.str("last_commit") == head, binding.str("last_commit")
	})
	if e := find(toObjs(binding.get("errors")), "path", "docs/decisions/c/README.md"); e == nil {
		t.Errorf("the binding's errors lack decisions/c's problem: %v", binding.get("errors"))
	}
	c := s.labObj(t, viewer, "docs", "--company", "decisions/c")
	problems := toObjs(c.get("problems"))
	if len(problems) != 1 || problems[0].str("path") != "docs/decisions/c/README.md" || problems[0].str("line") != "3" {
		t.Fatalf("decisions/c's problems: %v", c.get("problems"))
	}
	mustContain(t, "decisions/c's problem", problems[0].str("message"), "plan.md")
	mustContain(t, "decisions/b, beside the broken page", s.lab(t, viewer, "docs", "--company", "decisions/b"), "second option")

	// 6. Without a session, the master refuses (401), and the API too.
	nobody := &user{Name: "nobody"}
	res := s.run(t, call{user: nobody, env: []string{"MYLAB_URL=" + masterURL}, args: []string{"docs", "--company", "--debug"}, want: 3})
	mustContain(t, "labctl docs --company without a session", res.stderr, "GET /api/v1/company-docs: 401 in ", "need a session")
	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/company-docs", want: http.StatusUnauthorized, code: "unauthenticated"})

	// The docs go with their bindings.
	s.lab(t, maintainer, "git", "binding", "delete", "--project", "e2e")
	s.lab(t, admin, "git", "docs-binding", "delete")
	s.labRefused(t, viewer, "company_docs_not_found", "docs", "--company")
	s.lab(t, admin, "git", "repo", "delete", "company")
}
