package companydocs_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/companydocs"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// masks are the projects' mask sets, which a test changes.
type masks struct {
	mu   sync.Mutex
	sets map[string]*redact.Set
}

func (m *masks) MaskSet(_ context.Context, projectID string) (*redact.Set, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sets[projectID]; ok {
		return s, nil
	}
	s := redact.NewSet()
	m.sets[projectID] = s
	return s, nil
}

func (m *masks) set(projectID string, secrets ...redact.Secret) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets[projectID] = redact.NewSet(secrets...)
}

// env is a test's world, with GitOps, whose syncs don't run unless a test
// starts them, and the company docs, its handler.
type env struct {
	w        *testworld.World
	g        *gitops.Service
	s        *companydocs.Service
	masks    *masks
	projects *projects.Service
	admin    users.User
	repo     string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	e := &env{w: w, masks: &masks{sets: map[string]*redact.Set{}}, admin: w.User(t, rbac.AdminRole)}
	e.g = gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: log},
		gitops.Config{Fetcher: &gitfetch.Client{Allowed: func(netip.Addr) bool { return true }}, Tick: 50 * time.Millisecond})
	e.s = e.newService(t)
	e.projects = projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	e.projects.AddDeletionHook(e.s.ProjectDeleted)
	r, err := e.g.Create(e.as(e.admin), gitops.NewRepository{URL: "https://forgejo.example/acme/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	e.repo = r.ID
	return e
}

// newService returns a service of the env's database, which renders its
// trees as the master's start does.
func (e *env) newService(t *testing.T) *companydocs.Service {
	t.Helper()
	s := companydocs.New(companydocs.Deps{DB: e.w.DB, RBAC: e.w.RBAC, MaskSets: e.masks, Log: slog.New(slog.DiscardHandler)})
	s.Register(e.g)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s
}

func (e *env) as(u users.User) context.Context { return testworld.As(context.Background(), u) }

// bind binds the target to the env's repository, as the admin.
func (e *env) bind(t *testing.T, target gitops.Target, path string) gitops.Binding {
	t.Helper()
	b, err := e.g.CreateBinding(e.as(e.admin), target, gitops.NewBinding{RepositoryID: e.repo, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const (
	commit1 = "1111111111111111111111111111111111111111"
	commit2 = "2222222222222222222222222222222222222222"
)

func files(m map[string]string) []gitfetch.File {
	var out []gitfetch.File
	for _, p := range slices.Sorted(maps.Keys(m)) {
		out = append(out, gitfetch.File{Path: p, Hash: strings.Repeat("0", 40), Content: []byte(m[p])})
	}
	return out
}

func (e *env) apply(t *testing.T, b gitops.Binding, commit string, ch gitops.Changes) []gitops.Problem {
	t.Helper()
	ps, err := e.s.Apply(t.Context(), b, gitops.SyncedCommit{Commit: commit, CommittedAt: time.UnixMilli(1765800000000)}, ch)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

func TestPlatformDocs(t *testing.T) {
	e := newEnv(t)
	viewer := e.w.User(t)
	if _, err := e.s.Platform(e.as(viewer)); code(err) != "company_docs_not_found" {
		t.Errorf("Platform before a sync = %v, want company_docs_not_found", err)
	}
	b := e.bind(t, gitops.PlatformTarget(gitops.KindPlatformDocs), "")
	ps := e.apply(t, b, commit1, gitops.Changes{Added: files(map[string]string{
		"docs/README.md":             "# Example Co\n\nSee [decisions](decisions/) and [notes](decisions/notes.md) and [gone](gone.md).\n",
		"docs/decisions/README.md":   "# Decisions\n",
		"docs/decisions/b/README.md": "# B\n\nzanzibar\n",
		"docs/decisions/notes.md":    "# Notes\n\nquokka\n",
		"docs/site/master/README.md": "# Master\n",
		"docs/search/README.md":      "# Search\n",
		"docs/images/a.png":          "\x89PNG",
	})})
	if len(ps) != 2 || ps[0].Path != "docs/README.md" || !strings.HasPrefix(ps[0].Message, "line 3: links to gone.md") ||
		ps[1].Path != "docs/search/README.md" {
		t.Errorf("the problems = %+v", ps)
	}

	tree, err := e.s.Platform(e.as(viewer))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Commit != commit1 || tree.Folder != "docs/" || tree.ForgeURL != "https://forgejo.example/acme/infra/src/commit/"+commit1+"/docs" ||
		tree.Title() != "Example Co" || tree.BindingID != b.ID || tree.ProjectID != "" {
		t.Errorf("the tree: %+v", tree)
	}
	var top []string
	for _, it := range tree.Items() {
		top = append(top, it.Path)
	}
	if !slices.Equal(top, []string{"decisions", "site"}) || tree.Items()[1].HasPage {
		t.Errorf("the top items = %v", tree.Items())
	}
	home := tree.Home()
	for _, want := range []string{
		`href="/docs/company/decisions"`,
		`href="https://forgejo.example/acme/infra/src/commit/` + commit1 + `/docs/decisions/notes.md"`,
	} {
		if !strings.Contains(home.HTML, want) {
			t.Errorf("the home page lacks %s: %s", want, home.HTML)
		}
	}
	if tree.FileURL(home.File) != "https://forgejo.example/acme/infra/src/commit/"+commit1+"/docs/README.md" {
		t.Errorf("the home page's forge URL = %q", tree.FileURL(home.File))
	}
	for _, p := range []string{"decisions/b", "decisions/b/", "decisions/b/README.md"} {
		if it, err := tree.Find(p); err != nil || it.Page == nil || it.Page.Title != "B" {
			t.Errorf("Find(%s) = %+v, %v", p, it, err)
		}
	}
	if it, err := tree.Find("README.md"); err != nil || it.Page != home {
		t.Errorf("Find(README.md) = %+v, %v", it, err)
	}
	if it, err := tree.Find("images/a.png"); err != nil || it.Image == nil || it.Image.ContentType != "image/png" {
		t.Errorf("Find(images/a.png) = %+v, %v", it, err)
	}
	for _, p := range []string{"decisions/notes", "decisions/notes.md", "search", "nope"} {
		if _, err := tree.Find(p); code(err) != "company_docs_page_not_found" {
			t.Errorf("Find(%s) = %v, want company_docs_page_not_found", p, err)
		}
	}

	// A change, and a removal: the new tree replaces the old at once.
	e.apply(t, b, commit2, gitops.Changes{
		Changed: files(map[string]string{"docs/decisions/b/README.md": "# B\n\nnew text\n"}),
		Removed: []string{"docs/site/master/README.md"},
	})
	tree, _ = e.s.Platform(e.as(viewer))
	page, _ := tree.Page("decisions/b")
	if !strings.Contains(page.HTML, "new text") || page.Commit != commit2 || tree.Commit != commit2 {
		t.Errorf("the changed page: %+v", page)
	}
	if d, _ := tree.Page("decisions"); d.Commit != commit1 {
		t.Errorf("an unchanged page's commit = %s", d.Commit)
	}
	if len(tree.Items()) != 1 {
		t.Errorf("site, without a page below it, is still an item: %+v", tree.Items())
	}

	// The master's restart renders it from the database.
	again := e.newService(t)
	tree, err = again.Platform(e.as(viewer))
	if err != nil || tree.Commit != commit2 {
		t.Fatalf("after a restart: %+v, %v", tree, err)
	}
	if page, _ := tree.Page("decisions/b"); !strings.Contains(page.HTML, "new text") {
		t.Errorf("after a restart: %s", page.HTML)
	}

	// The binding's deletion takes its docs.
	if err := e.g.DeleteBinding(e.as(e.admin), gitops.PlatformTarget(gitops.KindPlatformDocs)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Platform(e.as(viewer)); code(err) != "company_docs_not_found" {
		t.Errorf("Platform after the binding's deletion = %v", err)
	}
	if _, err := e.s.Platform(testworld.Anonymous(context.Background())); err == nil {
		t.Error("an anonymous caller reads the platform's docs")
	}
}

func TestProjectDocs(t *testing.T) {
	e := newEnv(t)
	web := e.w.Project(t, e.admin)
	member, outsider := e.w.User(t), e.w.User(t)
	e.w.Bind(t, web, member, rbac.ViewerRole)
	b := e.bind(t, gitops.ProjectTarget(web), "projects/web/")
	e.apply(t, b, commit1, gitops.Changes{Added: files(map[string]string{
		"projects/web/docs/README.md":     "# Web\n\nThe password is hunter2hunter2. [stack](../caddy/compose.yaml)\n",
		"projects/web/docs/notes.md":      "# Notes\n",
		"projects/web/caddy/compose.yaml": "services: {}\n",
		"projects/web/playbooks/a.yml":    "- hosts: all\n",
	})})
	tree, err := e.s.Project(e.as(member), web)
	if err != nil {
		t.Fatal(err)
	}
	home := tree.Home()
	if tree.Folder != "projects/web/docs/" || !strings.Contains(home.HTML, "hunter2hunter2") ||
		!strings.Contains(home.HTML, `href="https://forgejo.example/acme/infra/src/commit/`+commit1+`/projects/web/caddy/compose.yaml"`) {
		t.Errorf("the project's home page: %s", home.HTML)
	}
	if _, err := e.s.Project(e.as(outsider), web); code(err) != "project_not_found" {
		t.Errorf("an outsider's read = %v, want project_not_found", err)
	}

	// A new secret of the project: the next read masks it.
	e.masks.set(web, redact.Secret{Label: "PASSWORD", Value: secret.FromString("hunter2hunter2")})
	tree, err = e.s.Project(e.as(member), web)
	if err != nil {
		t.Fatal(err)
	}
	if home := tree.Home(); strings.Contains(home.HTML, "hunter2") || !strings.Contains(string(home.Markdown), "[masked:PASSWORD]") {
		t.Errorf("the masked home page: %s", home.Markdown)
	}

	// The search: the platform's, and the projects' that the caller reads.
	pb := e.bind(t, gitops.PlatformTarget(gitops.KindPlatformDocs), "")
	e.apply(t, pb, commit1, gitops.Changes{Added: files(map[string]string{"docs/README.md": "# Company\n\npassword policy\n"})})
	found, err := e.s.Search(e.as(member), "password", 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range found {
		got = append(got, r.ProjectID+"|"+r.ProjectName+"|"+r.Path)
	}
	slices.Sort(got)
	if len(got) != 2 || got[1] != "||" || !strings.HasPrefix(got[0], web+"|Project ") {
		t.Errorf("a member's search = %v", got)
	}
	found, err = e.s.Search(e.as(outsider), "password", 10)
	if err != nil || len(found) != 1 || found[0].ProjectID != "" {
		t.Errorf("an outsider's search = %+v, %v", found, err)
	}
	if found, _ := e.s.Search(e.as(member), "hunter2hunter2", 10); len(found) != 0 {
		t.Errorf("a search finds a masked value: %+v", found)
	}

	// The project's deletion takes its docs.
	if err := e.projects.Delete(e.as(e.admin), web, mustName(t, e, web)); err != nil {
		t.Fatal(err)
	}
	if found, _ := e.s.Search(e.as(e.admin), "password", 10); len(found) != 1 {
		t.Errorf("the search after the project's deletion = %+v", found)
	}
}

func mustName(t *testing.T, e *env, projectID string) string {
	t.Helper()
	p, err := e.w.DB.Read().GetProject(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return p.Name
}

// A sync of a real repository, as the master runs them: the docs follow
// each push.
func TestSync(t *testing.T) {
	e := newEnv(t)
	if err := e.g.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.g.Syncer().Stop(context.Background()) })
	r := gitfetchtest.NewRepo(t, true, map[string]string{
		"docs/README.md":             "# Company\n",
		"docs/decisions/x/README.md": "# X\n\nold text\n",
		"docs/decisions/notes.md":    "# Notes\n",
	})
	srv := gitfetchtest.ServeHTTP(t, r, "", "")
	repo, err := e.g.Create(e.as(e.admin), gitops.NewRepository{Name: "served", URL: srv.URL + "/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.CreateBinding(e.as(e.admin), gitops.PlatformTarget(gitops.KindPlatformDocs), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	read := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if tree, err := e.s.Platform(e.as(e.admin)); err == nil {
				if p, ok := tree.Page("decisions/x"); ok && strings.Contains(p.HTML, want) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("the docs never had %q", want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	read("old text")
	r.Commit(t, "Change x", map[string]string{"docs/decisions/x/README.md": "# X\n\nnew text\n"})
	if res, err := e.g.SyncBinding(e.as(e.admin), gitops.PlatformTarget(gitops.KindPlatformDocs)); err != nil || !res.OK() {
		t.Fatalf("the sync: %+v, %v", res, err)
	}
	read("new text")
}
