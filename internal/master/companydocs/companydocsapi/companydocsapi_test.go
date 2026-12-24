package companydocsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/companydocs"
	"github.com/analitika-tech/myLab/internal/master/companydocs/companydocsapi"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/redact"
)

type noMasks struct{}

func (noMasks) MaskSet(context.Context, string) (*redact.Set, error) { return emptySet, nil }

var emptySet = redact.NewSet()

const commit = "1111111111111111111111111111111111111111"

// server is the API with the company docs' operations, which hold the
// platform's docs and a project's, and the tokens of an admin, of a member
// of the project and of an outsider.
type server struct {
	t                       *testing.T
	a                       *api.API
	project                 string
	admin, member, outsider string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	g := gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: log}, gitops.Config{})
	s := companydocs.New(companydocs.Deps{DB: w.DB, RBAC: w.RBAC, MaskSets: noMasks{}, Log: log})
	s.Register(g)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	companydocsapi.RegisterCompanyDocs(a, s)
	signIn := func(u users.User) string {
		var tok string
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			v, _, err := sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
			tok = string(v.Reveal())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	admin, member, outsider := w.User(t, rbac.AdminRole), w.User(t), w.User(t)
	project := w.Project(t, admin)
	w.Bind(t, project, member, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), admin)
	repo, err := g.Create(ctx, gitops.NewRepository{URL: "https://github.com/acme/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(target gitops.Target, path string, files map[string]string) {
		b, err := g.CreateBinding(ctx, target, gitops.NewBinding{RepositoryID: repo.ID, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		var ch gitops.Changes
		for p, c := range files {
			ch.Added = append(ch.Added, gitfetch.File{Path: p, Content: []byte(c)})
		}
		if _, err := s.Apply(ctx, b, gitops.SyncedCommit{Commit: commit, CommittedAt: time.UnixMilli(1765800000000)}, ch); err != nil {
			t.Fatal(err)
		}
	}
	apply(gitops.PlatformTarget(gitops.KindPlatformDocs), "", map[string]string{
		"docs/README.md":             "# Company\n\n[B](decisions/b/)\n",
		"docs/decisions/b/README.md": "---\ntitle: B\n---\n\nThe [b] decision: zanzibar.\n",
		"docs/site/master/README.md": "# Master\n",
		"docs/images/a.png":          "\x89PNG",
	})
	apply(gitops.ProjectTarget(project), "projects/web/", map[string]string{
		"projects/web/docs/README.md": "# Web\n\nzanzibar too.\n",
	})
	return &server{t: t, a: a, project: project, admin: signIn(admin), member: signIn(member), outsider: signIn(outsider)}
}

// call serves a GET with the token, unless it's "", and the headers, fails
// the test unless the answer has the status, and returns it.
func (s *server) call(tok, path string, headers map[string]string, status int) *httptest.ResponseRecorder {
	s.t.Helper()
	r := httptest.NewRequestWithContext(s.t.Context(), http.MethodGet, path, nil)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	if rec.Code != status {
		s.t.Fatalf("GET %s = %d %.500s, want %d", path, rec.Code, rec.Body, status)
	}
	return rec
}

func TestCompanyDocs(t *testing.T) {
	s := newServer(t)
	s.call("", companydocsapi.TreePath, nil, http.StatusUnauthorized)

	var tree companydocsapi.CompanyDocs
	rec := s.call(s.outsider, companydocsapi.TreePath, nil, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	if tree.Title != "Company" || tree.Commit != commit || tree.ProjectID != nil || tree.Home.Value == nil ||
		len(tree.Items) != 2 || tree.Items[1].Path != "site" || tree.Items[1].HasPage || tree.Items[1].Items[0].Path != "site/master" ||
		*tree.ForgeURL != "https://github.com/acme/infra/tree/"+commit+"/docs" {
		t.Errorf("the tree: %s", rec.Body)
	}
	if !strings.Contains(tree.Home.Value.HTML, `href="/docs/company/decisions/b"`) {
		t.Errorf("the home page's link: %s", tree.Home.Value.HTML)
	}
	md := s.call(s.outsider, companydocsapi.TreePath+"?format=markdown", nil, http.StatusOK).Body.String()
	want := "- [Company](/api/v1/company-docs/README.md)\n- decisions\n  - [B](/api/v1/company-docs/decisions/b)\n" +
		"- site\n  - [Master](/api/v1/company-docs/site/master)\n"
	if !strings.HasPrefix(md, "# Company\n") || !strings.HasSuffix(md, want) {
		t.Errorf("the tree's Markdown:\n%s", md)
	}

	// A page, as JSON or Markdown, by Accept or ?format.
	var page companydocsapi.CompanyDocsPage
	rec = s.call(s.member, companydocsapi.TreePath+"/decisions/b", nil, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Title != "B" || page.Commit != commit || page.File != "docs/decisions/b/README.md" || len(page.Breadcrumbs) != 2 ||
		*page.ForgeURL != "https://github.com/acme/infra/blob/"+commit+"/docs/decisions/b/README.md" || rec.Header().Get("Vary") != "Accept" {
		t.Errorf("the page: %s", rec.Body)
	}
	rec = s.call(s.member, companydocsapi.TreePath+"/decisions/b/README.md", map[string]string{"Accept": "text/markdown"}, http.StatusOK)
	if rec.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || !strings.HasPrefix(rec.Body.String(), "---\ntitle: B\n") {
		t.Errorf("the page's Markdown: %s %s", rec.Header().Get("Content-Type"), rec.Body)
	}
	if body := s.call(s.member, companydocsapi.TreePath+"/README.md?format=markdown", nil, http.StatusOK).Body.String(); body != "# Company\n\n[B](decisions/b/)\n" {
		t.Errorf("the home page's Markdown: %q", body)
	}
	rec = s.call(s.member, companydocsapi.TreePath+"/images/a.png", nil, http.StatusOK)
	if rec.Header().Get("Content-Type") != "image/png" || rec.Body.String() != "\x89PNG" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("the image: %v %q", rec.Header(), rec.Body)
	}
	s.call(s.member, companydocsapi.TreePath+"/decisions", nil, http.StatusNotFound)

	// A project's: its members', and nobody else's.
	project := companydocsapi.ProjectTreePathOf(s.project)
	s.call(s.outsider, project, nil, http.StatusNotFound)
	s.call(s.outsider, project+"/README.md", nil, http.StatusNotFound)
	if body := s.call(s.member, project+"/README.md?format=markdown", nil, http.StatusOK).Body.String(); body != "# Web\n\nzanzibar too.\n" {
		t.Errorf("the project's home page: %q", body)
	}
	if body := s.call(s.member, project, nil, http.StatusOK).Body.Bytes(); !bytes.Contains(body, []byte(`"folder":"projects/web/docs/"`)) {
		t.Errorf("the project's tree: %s", body)
	}

	// The search: what each caller reads.
	var found companydocsapi.CompanyDocsSearchResultList
	for tok, n := range map[string]int{s.member: 2, s.outsider: 1, s.admin: 2} {
		if err := json.Unmarshal(s.call(tok, companydocsapi.SearchPath+"?q=zanzib", nil, http.StatusOK).Body.Bytes(), &found); err != nil {
			t.Fatal(err)
		}
		if len(found.Items) != n {
			t.Errorf("a search finds %d sections, want %d: %+v", len(found.Items), n, found.Items)
		}
	}
	s.call(s.member, companydocsapi.SearchPath, nil, http.StatusUnprocessableEntity)
}
