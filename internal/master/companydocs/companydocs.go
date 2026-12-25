// Package companydocs is a company's own docs, from git (DOC-03, DESIGN
// §6.9): the platform's, from the binding of the company's docs
// (platform_docs, docs/ by default), which every signed-in user reads, and
// each project's, from the docs/ folder of its binding (project,
// projects/<p>/docs/), which its members read. They're never public, and
// never part of mylab's own docs (package docs).
//
// A binding's docs folder is the top of its tree: the folders are the
// navigation, and only the files named README.md are pages, each its
// folder's (package docs of internal/platform renders them). The service is
// GitOps' handler of both kinds of bindings: each sync hands it the files
// that changed, which it stores, with the pages' and the images' content,
// and then it renders the binding's whole tree again into memory, with a
// search index of its own, and swaps it in at once. At startup, it renders
// every binding's tree from the database. A project's pages are masked with
// its mask set (DESIGN §6.6), which a read checks is still the project's
// current one, and renders the tree again when it isn't.
package companydocs

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

// The errors of the company docs.
var (
	ErrNotFound = apperr.New(apperr.NotFound, "company_docs_not_found",
		"there are no company docs here: no binding reads them, or its first sync hasn't ended yet")
	ErrPageNotFound = apperr.New(apperr.NotFound, "company_docs_page_not_found",
		"the company docs have no such page: a page is a folder with a README.md, by its path from the docs' top")
)

// The web UI's paths of the company docs (UI-42), to which the links of the
// pages' HTML go: the platform's at /docs/company/<path>, and a project's
// at /projects/<project ID>/docs/<path>, where the home page is the path
// that ends in a slash, and an image is at its own path.
const (
	PlatformLinkPrefix = "/docs/company/"
	projectLinkPrefix  = "/projects/"
	projectLinkSuffix  = "/docs/"
)

// SearchPath is the path that the platform's tree can't have as a page:
// GET /api/v1/company-docs/search is the search.
const SearchPath = "search"

// MaskSets returns the mask sets of the projects (DESIGN §6.6): package
// variables.
type MaskSets interface {
	MaskSet(ctx context.Context, projectID string) (*redact.Set, error)
}

// Deps are what the service uses.
type Deps struct {
	DB       *store.DB
	RBAC     *rbac.Service
	MaskSets MaskSets
	Log      *slog.Logger
}

// Tree is a binding's docs, rendered.
type Tree struct {
	*sitedocs.Tree
	BindingID    string
	RepositoryID string
	// ProjectID is a project's, or "" for the platform's.
	ProjectID string
	// Folder is the docs' folder, from the repository's root: docs/, or
	// projects/<p>/docs/.
	Folder string
	// Commit is the commit that the binding's last sync read, at
	// CommittedAt, and SyncedAt is when.
	Commit      string
	CommittedAt time.Time
	SyncedAt    time.Time
	// ForgeURL is the docs' folder on the forge at Commit, or "".
	ForgeURL string
	// forge returns the URL on the forge of a file, or "".
	forge func(p string, dir bool) string

	// mask is the mask set that the tree was rendered with.
	mask *redact.Set
	// use guards the search index, which a newer tree's swap closes once
	// the searches in flight end.
	use    sync.RWMutex
	closed bool
}

// FileURL returns the URL on the forge of the file at p, from the
// repository's root, at the tree's commit, or "".
func (t *Tree) FileURL(p string) string {
	if t.forge == nil {
		return ""
	}
	return t.forge(p, false)
}

// search searches the tree, and reports false when it was closed
// meanwhile.
func (t *Tree) search(ctx context.Context, q string, limit int) ([]sitedocs.Result, bool, error) {
	t.use.RLock()
	defer t.use.RUnlock()
	if t.closed {
		return nil, false, nil
	}
	r, err := t.Search(ctx, q, limit)
	return r, true, err
}

// close frees the tree's search index, once the searches in flight end.
func (t *Tree) close() {
	t.use.Lock()
	defer t.use.Unlock()
	if !t.closed {
		t.closed = true
		_ = t.Close()
	}
}

// Service is the company docs. It's safe for concurrent use.
type Service struct {
	Deps
	now func() time.Time

	// renders serializes the renders, each of which reads a binding's docs
	// as the database has them: the last one to swap in is the latest.
	renders sync.Mutex

	mu sync.RWMutex
	// trees are the rendered trees, by their projects' IDs, "" for the
	// platform's.
	trees map[string]*Tree
}

// New returns the service. Register makes it GitOps' handler, and the
// master adds ProjectDeleted to the projects' deletion hooks.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now, trees: map[string]*Tree{}}
}

// Register makes s GitOps' handler of the bindings of the company's docs
// and of the projects, and drops a binding's docs from memory once it's
// deleted.
func (s *Service) Register(g *gitops.Service) {
	g.AddHandler(gitops.KindPlatformDocs, s)
	g.AddHandler(gitops.KindProject, s)
	g.AddDeletionHook(s.bindingDeleted)
}

// Start renders every binding's docs from the database. A tree that fails
// to render is logged, and left out until the binding's next sync.
func (s *Service) Start(ctx context.Context) error {
	rows, err := s.DB.Read().ListCompanyDocs(ctx, nil)
	if err != nil {
		return fmt.Errorf("companydocs: list the docs: %w", err)
	}
	for _, row := range rows {
		if _, err := s.render(ctx, row.BindingID); err != nil {
			s.Log.Error("the company docs of a binding fail to render: they're left out until its next sync",
				"binding_id", row.BindingID, "error", err.Error())
		}
	}
	return nil
}

// Stop frees the trees' search indexes.
func (s *Service) Stop(context.Context) error {
	s.mu.Lock()
	trees := s.trees
	s.trees = map[string]*Tree{}
	s.mu.Unlock()
	for _, t := range trees {
		t.close()
	}
	return nil
}

// Root returns the docs' folder of the binding, from the repository's
// root: the folder of the company's docs, and a project folder's docs/.
func Root(b gitops.Binding) string {
	if b.Kind == gitops.KindProject {
		return b.Path + "docs/"
	}
	return b.Path
}

// keeps reports whether the docs store the content of the file at p, from
// the repository's root, of the docs whose folder is root: a page, or an
// image that they serve.
func keeps(root, p string) bool {
	rel, ok := strings.CutPrefix(p, root)
	if !ok {
		return false
	}
	if rel == sitedocs.PageFile || strings.HasSuffix(rel, "/"+sitedocs.PageFile) {
		return true
	}
	_, image := sitedocs.TreeImageType(rel)
	return image
}

// Apply stores the binding's files that the sync found changed, renders
// the binding's docs again, and swaps them in. It returns every problem of
// the docs' pages, which the binding shows.
func (s *Service) Apply(ctx context.Context, b gitops.Binding, c gitops.SyncedCommit, ch gitops.Changes) ([]gitops.Problem, error) {
	if b.Kind != gitops.KindPlatformDocs && b.Kind != gitops.KindProject {
		return nil, nil
	}
	root := Root(b)
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := q.SetCompanyDocs(ctx, queries.SetCompanyDocsParams{
			BindingID: b.ID, CommitID: c.Commit, CommittedAt: store.TimeToDB(c.CommittedAt), SyncedAt: store.TimeToDB(s.now()),
		}); err != nil {
			return err
		}
		for _, f := range slices.Concat(ch.Added, ch.Changed) {
			var content []byte
			if keeps(root, f.Path) {
				content = f.Content
			}
			if err := q.UpsertCompanyDocsFile(ctx, queries.UpsertCompanyDocsFileParams{
				BindingID: b.ID, Path: f.Path, Content: content, CommitID: c.Commit, CommittedAt: store.TimeToDB(c.CommittedAt),
			}); err != nil {
				return err
			}
		}
		for _, p := range ch.Removed {
			if err := q.DeleteCompanyDocsFile(ctx, queries.DeleteCompanyDocsFileParams{BindingID: b.ID, Path: p}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("companydocs: store the files of the binding %s: %w", b.ID, err)
	}
	t, err := s.render(ctx, b.ID)
	if err != nil || t == nil {
		return nil, err
	}
	var out []gitops.Problem
	for _, p := range t.Problems() {
		msg := p.Message
		if p.Line > 0 {
			msg = fmt.Sprintf("line %d: %s", p.Line, msg)
		}
		out = append(out, gitops.Problem{Path: p.File, Message: msg})
	}
	return out, nil
}

// render renders the binding's docs from the database, and swaps them in,
// in place of the tree of its project, or the platform's. It drops the tree
// of a binding that has none.
func (s *Service) render(ctx context.Context, bindingID string) (*Tree, error) {
	s.renders.Lock()
	defer s.renders.Unlock()
	rows, err := s.DB.Read().ListCompanyDocs(ctx, &bindingID)
	if err != nil {
		return nil, fmt.Errorf("companydocs: read the docs of the binding %s: %w", bindingID, err)
	}
	if len(rows) == 0 {
		s.drop(func(t *Tree) bool { return t.BindingID == bindingID })
		return nil, nil
	}
	row := rows[0]
	files, err := s.DB.Read().ListCompanyDocsFiles(ctx, bindingID)
	if err != nil {
		return nil, fmt.Errorf("companydocs: read the files of the binding %s: %w", bindingID, err)
	}
	projectID := deref(row.ProjectID)
	mask := redact.NewSet()
	if projectID != "" {
		if mask, err = s.MaskSets.MaskSet(ctx, projectID); err != nil {
			return nil, fmt.Errorf("companydocs: the mask set of the project %s: %w", projectID, err)
		}
	}
	b := gitops.Binding{ID: row.BindingID, Kind: row.Kind, ProjectID: projectID, Path: row.Path}
	t := &Tree{
		BindingID: row.BindingID, RepositoryID: row.RepositoryID, ProjectID: projectID, Folder: Root(b),
		Commit: row.CommitID, CommittedAt: store.TimeFromDB(row.CommittedAt), SyncedAt: store.TimeFromDB(row.SyncedAt),
		mask: mask,
	}
	if f, ok := forgeOf(row.RepositoryUrl); ok {
		t.forge = func(p string, dir bool) string { return f.url(row.CommitID, p, dir) }
		t.ForgeURL = t.forge(t.Folder, true)
	}
	src := sitedocs.TreeSource{Root: t.Folder, Folder: row.Path}
	for _, f := range files {
		src.Files = append(src.Files, sitedocs.TreeFile{
			Path: f.Path, Content: f.Content, Commit: f.CommitID, CommittedAt: store.TimeFromDB(f.CommittedAt),
		})
	}
	if projectID == "" {
		src.Reserved = map[string]string{SearchPath: "its path, search, is the company docs' search's"}
	}
	t.Tree, err = sitedocs.LoadTree(src, sitedocs.TreeOptions{
		Link: linker(projectID), Forge: t.forge, Mask: mask.Mask,
	})
	if err != nil {
		return nil, fmt.Errorf("companydocs: render the docs of the binding %s: %w", bindingID, err)
	}
	s.mu.Lock()
	old := s.trees[projectID]
	s.trees[projectID] = t
	s.mu.Unlock()
	if old != nil {
		go old.close()
	}
	return t, nil
}

// linker returns the web UI's path of a page or an image of the platform's
// tree, or of the project's.
func linker(projectID string) func(p string) string {
	prefix := PlatformLinkPrefix
	if projectID != "" {
		prefix = projectLinkPrefix + url.PathEscape(projectID) + projectLinkSuffix
	}
	return func(p string) string {
		var segs []string
		for s := range strings.SplitSeq(p, "/") {
			if s != "" {
				segs = append(segs, url.PathEscape(s))
			}
		}
		return prefix + strings.Join(segs, "/")
	}
}

// drop drops the trees that match, and frees them.
func (s *Service) drop(match func(t *Tree) bool) {
	s.mu.Lock()
	var gone []*Tree
	for k, t := range s.trees {
		if match(t) {
			gone = append(gone, t)
			delete(s.trees, k)
		}
	}
	s.mu.Unlock()
	for _, t := range gone {
		go t.close()
	}
}

// bindingDeleted drops the deleted binding's docs: GitOps' deletion hook.
// The database deleted them with it.
func (s *Service) bindingDeleted(_ context.Context, b gitops.Binding) {
	s.renders.Lock()
	defer s.renders.Unlock()
	s.drop(func(t *Tree) bool { return t.BindingID == b.ID })
}

// ProjectDeleted drops the deleted project's docs: the projects' deletion
// hook. The database deleted them with its binding.
func (s *Service) ProjectDeleted(_ context.Context, projectID string) {
	s.renders.Lock()
	defer s.renders.Unlock()
	s.drop(func(t *Tree) bool { return t.ProjectID == projectID })
}

// current returns the tree of the project, or the platform's for "", or
// nil: rendered again first when the project's mask set changed since it
// was rendered, so that a new secret's value is masked, and an old one's
// isn't any more.
func (s *Service) current(ctx context.Context, projectID string) (*Tree, error) {
	s.mu.RLock()
	t := s.trees[projectID]
	s.mu.RUnlock()
	if t == nil || projectID == "" {
		return t, nil
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("companydocs: the mask set of the project %s: %w", projectID, err)
	}
	if set == t.mask {
		return t, nil
	}
	return s.render(ctx, t.BindingID)
}

// Platform returns the platform's company docs, for every signed-in user
// but a personal access token, which works per project (LATER-01): it gets
// ErrNotFound, as if there were none.
func (s *Service) Platform(ctx context.Context) (*Tree, error) {
	if _, err := s.RBAC.Caller(ctx); err != nil {
		return nil, err
	}
	if request.FromContext(ctx).Principal.Token != nil {
		return nil, ErrNotFound
	}
	return s.tree(ctx, "")
}

// Project returns the project's company docs, for its members (404
// project_not_found for anyone else).
func (s *Service) Project(ctx context.Context, projectID string) (*Tree, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return nil, err
	}
	return s.tree(ctx, projectID)
}

func (s *Service) tree(ctx context.Context, projectID string) (*Tree, error) {
	t, err := s.current(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, ErrNotFound
	}
	return t, nil
}

// PagePath returns the path of the page, from the tree's top, that p names:
// its folder's path, with a slash at its end or not, or its README.md's.
func PagePath(p string) string {
	p = strings.Trim(p, "/")
	if p == sitedocs.PageFile {
		return ""
	}
	p = strings.TrimSuffix(p, "/"+sitedocs.PageFile)
	return strings.TrimSuffix(p, "/")
}

// Item is what a path of a tree names: a page, or an image.
type Item struct {
	Page  *sitedocs.TreePage
	Image *sitedocs.File
}

// Find returns the page or the image of the tree at p: an image by its own
// path, and a page by PagePath's.
func (t *Tree) Find(p string) (Item, error) {
	if img, ok := t.Image(strings.Trim(p, "/")); ok {
		return Item{Image: &img}, nil
	}
	if page, ok := t.Page(PagePath(p)); ok {
		return Item{Page: page}, nil
	}
	return Item{}, ErrPageNotFound
}

// Result is a section of a page that a search found.
type Result struct {
	sitedocs.Result
	// ProjectID and ProjectName are the page's project's, or "" for the
	// platform's docs.
	ProjectID, ProjectName string
}

// Search returns at most limit sections of the caller's company docs that
// match q, the best first: of the platform's, and of every project's that
// they read. Each tree is searched as mylab's docs are, and their results
// merged by rank.
func (s *Service) Search(ctx context.Context, q string, limit int) ([]Result, error) {
	e, err := s.RBAC.Caller(ctx)
	if err != nil {
		return nil, err
	}
	// A personal access token searches its projects' alone (LATER-01).
	platform := request.FromContext(ctx).Principal.Token == nil
	s.mu.RLock()
	var projects []string
	for id := range s.trees {
		if id == "" && platform || id != "" && e.HasProject(id, rbac.ProjectRead) {
			projects = append(projects, id)
		}
	}
	s.mu.RUnlock()
	slices.Sort(projects)
	var out []Result
	for _, id := range projects {
		found, err := s.searchTree(ctx, id, q, limit)
		if err != nil {
			return nil, err
		}
		for _, r := range found {
			out = append(out, Result{Result: r, ProjectID: id})
		}
	}
	slices.SortStableFunc(out, func(a, b Result) int { return cmp.Compare(a.Rank, b.Rank) })
	if len(out) > limit {
		out = out[:limit]
	}
	names := map[string]string{}
	for i, r := range out {
		if r.ProjectID == "" {
			continue
		}
		name, ok := names[r.ProjectID]
		if !ok {
			// A project deleted meanwhile has no name.
			if p, err := s.DB.Read().GetProject(ctx, r.ProjectID); err == nil {
				name = p.Name
			}
			names[r.ProjectID] = name
		}
		out[i].ProjectName = name
	}
	return out, nil
}

// searchTree searches the tree of the project, or the platform's, as it is
// now: a tree that a newer one replaced meanwhile is searched again.
func (s *Service) searchTree(ctx context.Context, projectID, q string, limit int) ([]sitedocs.Result, error) {
	for range 3 {
		t, err := s.current(ctx, projectID)
		if err != nil || t == nil {
			return nil, err
		}
		found, ok, err := t.search(ctx, q, limit)
		if ok || err != nil {
			return found, err
		}
	}
	return nil, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
