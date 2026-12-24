// Package companydocsapi is the HTTP API of the company docs (DOC-03,
// DESIGN §5): the platform's tree, which every signed-in user reads, a
// project's, which its members read, their pages, as JSON with their HTML
// or, with ?format=markdown or Accept: text/markdown, as Markdown, their
// images, and the search of every tree that the caller reads. None of it is
// public: the docs come from the company's git, and describe its network
// and servers.
package companydocsapi

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/companydocs"
	"github.com/analitika-tech/myLab/internal/master/docs"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	sitedocs "github.com/analitika-tech/myLab/internal/platform/docs"
)

// The paths of the operations.
const (
	TreePath        = api.BasePath + "/company-docs"
	PagePath        = TreePath + "/{path}"
	SearchPath      = TreePath + "/" + companydocs.SearchPath
	ProjectTreePath = api.ProjectPath + "/company-docs"
	ProjectPagePath = ProjectTreePath + "/{path}"
	tag             = "Company docs"
)

// SearchLimit is how often each user may search.
var SearchLimit = ratelimit.Limit{Count: 60, Per: time.Minute}

// The media types of a page.
const (
	jsonType     = "application/json"
	markdownType = "text/markdown"
)

// CompanyDocsProblem is a problem of a page.
type CompanyDocsProblem struct {
	Path    string `json:"path" doc:"The page's README.md, from the repository's root." example:"docs/decisions/x/README.md"`
	Line    int    `json:"line" doc:"The line, from 1, or 0 when the problem has none." example:"12"`
	Message string `json:"message" example:"links to notes/missing.md, which isn't in the repository at the synced commit"`
}

// CompanyDocsItem is a folder of the navigation.
type CompanyDocsItem struct {
	Path    string            `json:"path" doc:"The folder's path from the docs' top, which is its page's." example:"decisions/2026-12-13-forgejo-ssh"`
	Name    string            `json:"name" doc:"The folder's name, by which the items are sorted." example:"2026-12-13-forgejo-ssh"`
	Title   string            `json:"title" doc:"Its page's title, or its name when it has no page." example:"Forgejo over SSH"`
	HasPage bool              `json:"has_page" doc:"Whether it has a README.md, its page. A folder without one only holds its subfolders."`
	Items   []CompanyDocsItem `json:"items" doc:"Its subfolders that have a page somewhere below them, by name: as deep as the folders go."`
}

// CompanyDocsLink is a folder, as a link shows it.
type CompanyDocsLink struct {
	Path    string `json:"path" doc:"The folder's path from the docs' top, empty for the top." example:"decisions"`
	Title   string `json:"title" example:"Decisions"`
	HasPage bool   `json:"has_page" doc:"Whether it has a page."`
}

// CompanyDocsHeading is a heading of a page.
type CompanyDocsHeading struct {
	Level int    `json:"level" doc:"1 for #, 2 for ##, and so on." example:"2"`
	ID    string `json:"id" doc:"Its id, as GitHub makes it, which a link's fragment names." example:"why"`
	Text  string `json:"text" example:"Why"`
}

// CompanyDocsPage is a page of the company docs.
type CompanyDocsPage struct {
	Path        string                        `json:"path" doc:"The page's folder, from the docs' top: empty for the home page, the top's README.md." example:"decisions/2026-12-13-forgejo-ssh"`
	Title       string                        `json:"title" doc:"The front matter's title, or the page's # heading, or its folder's name." example:"Forgejo over SSH"`
	Description string                        `json:"description" doc:"The front matter's description, or empty."`
	HTML        string                        `json:"html" doc:"The page's content, without its title, as the web UI shows it: the design system's markup, with the links to the docs' pages and images going to the web UI's /docs/company/… for the platform's and /projects/{project_id}/docs/… for a project's, and those to the repository's other files going to the forge, at the synced commit. A project's pages are masked with its mask set."`
	Headings    []CompanyDocsHeading          `json:"headings" doc:"The headings below the title, in order."`
	Breadcrumbs []CompanyDocsLink             `json:"breadcrumbs" doc:"The folders above the page, from the docs' top. The home page has none."`
	Previous    api.Nullable[CompanyDocsLink] `json:"previous" doc:"The page before it in the navigation's order, or null for the first."`
	Next        api.Nullable[CompanyDocsLink] `json:"next" doc:"The page after it, or null for the last."`
	File        string                        `json:"file" doc:"Its README.md, from the repository's root." example:"docs/decisions/2026-12-13-forgejo-ssh/README.md"`
	Commit      string                        `json:"commit" doc:"The commit in which the page last changed, as the syncs saw it."`
	CommittedAt time.Time                     `json:"committed_at" doc:"That commit's time: the page's age."`
	ForgeURL    *string                       `json:"forge_url" doc:"The page's README.md on the forge, at the synced commit; null when the repository's URL doesn't tell where its forge's pages are."`
	Problems    []CompanyDocsProblem          `json:"problems" doc:"What's wrong in the page, such as a link to a file that's missing: the page is served all the same."`
}

// CompanyDocs is a tree of company docs: its navigation, and its home
// page.
type CompanyDocs struct {
	ProjectID    *string                       `json:"project_id" doc:"The project's ID, or null for the platform's docs."`
	BindingID    string                        `json:"binding_id" doc:"The binding that reads them."`
	RepositoryID string                        `json:"repository_id" doc:"The binding's repository."`
	Folder       string                        `json:"folder" doc:"The docs' folder, from the repository's root: the top of the tree." example:"docs/"`
	Commit       string                        `json:"commit" doc:"The commit that the binding's last sync read, to which the links to the forge go."`
	CommittedAt  time.Time                     `json:"committed_at" doc:"That commit's time."`
	SyncedAt     time.Time                     `json:"synced_at" doc:"When the sync read it."`
	ForgeURL     *string                       `json:"forge_url" doc:"The docs' folder on the forge, at the commit; null when the repository's URL doesn't tell where its forge's pages are."`
	Title        string                        `json:"title" doc:"The home page's title, or the folder's name." example:"Example Co"`
	Items        []CompanyDocsItem             `json:"items" doc:"The navigation: the top's folders that have a page somewhere below them, by name, with theirs."`
	Home         api.Nullable[CompanyDocsPage] `json:"home" doc:"The home page, the top's README.md, or null."`
	Problems     []CompanyDocsProblem          `json:"problems" doc:"Every page's problems, by file and line, and the README.md files that can't be pages."`
}

// CompanyDocsSearchResult is a section of a page that a search found.
type CompanyDocsSearchResult struct {
	ProjectID   *string `json:"project_id" doc:"The page's project, or null for the platform's docs."`
	ProjectName *string `json:"project_name" doc:"The project's name, or null for the platform's docs."`
	Path        string  `json:"path" doc:"The page's path, empty for the home page." example:"decisions/2026-12-13-forgejo-ssh"`
	Title       string  `json:"title" doc:"The page's title." example:"Forgejo over SSH"`
	HeadingID   string  `json:"heading_id" doc:"The section's heading's id, or empty for the part of the page above its first heading." example:"why"`
	Heading     string  `json:"heading" doc:"The section's heading, or empty." example:"Why"`
	Snippet     string  `json:"snippet" doc:"HTML: the section's text around the matches, on one line, escaped, with each match in a mark element." example:"<mark>Forgejo</mark> listens on 2222"`
}

// CompanyDocsSearchResultList is what a search found.
type CompanyDocsSearchResultList struct {
	Items []CompanyDocsSearchResult `json:"items" doc:"The sections, the best match first."`
	// NextCursor is always null: a search has one page.
	NextCursor *string `json:"next_cursor" doc:"Always null: a search answers with one page, of at most limit sections."`
}

// markdown reports whether a request asks for the Markdown.
func markdown(format, accept string) bool {
	return format == "markdown" || format == "" && docs.PrefersMarkdown(accept)
}

type treeInput struct {
	Format string `query:"format" enum:"json,markdown" doc:"json, or markdown for the Markdown. Without it, Accept: text/markdown asks for the Markdown too."`
	Accept string `header:"Accept" doc:"text/markdown for the Markdown, unless format says otherwise."`
}

type pageInput struct {
	Path   string `path:"path" doc:"The page's folder, from the docs' top, whose slashes may be sent as they are, with a slash at its end or not, or its README.md's path, which is README.md for the home page; or an image's path." example:"decisions/2026-12-13-forgejo-ssh"`
	Format string `query:"format" enum:"json,markdown" doc:"json, or markdown for the Markdown. Without it, Accept: text/markdown asks for the Markdown too."`
	Accept string `header:"Accept" doc:"text/markdown for the Markdown, unless format says otherwise."`
}

type projectTreeInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Format    string `query:"format" enum:"json,markdown" doc:"json, or markdown for the Markdown. Without it, Accept: text/markdown asks for the Markdown too."`
	Accept    string `header:"Accept" doc:"text/markdown for the Markdown, unless format says otherwise."`
}

type projectPageInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Path      string `path:"path" doc:"The page's folder, from the docs' top, whose slashes may be sent as they are, with a slash at its end or not, or its README.md's path, which is README.md for the home page; or an image's path." example:"runbooks/restore"`
	Format    string `query:"format" enum:"json,markdown" doc:"json, or markdown for the Markdown. Without it, Accept: text/markdown asks for the Markdown too."`
	Accept    string `header:"Accept" doc:"text/markdown for the Markdown, unless format says otherwise."`
}

type searchInput struct {
	Q     string `query:"q" required:"true" minLength:"1" maxLength:"200" doc:"The words to find. Each must match, and the last matches as a prefix." example:"forgejo"`
	Limit int    `query:"limit" default:"20" minimum:"1" maximum:"50" doc:"How many sections to answer with, at most."`
}

type searchOutput struct {
	Body CompanyDocsSearchResultList
}

// rawOutput answers with what the handler wrote.
type rawOutput struct {
	Body func(huma.Context)
}

// answer returns the output that answers with body, of contentType, and the
// header's fields.
func answer(contentType string, body []byte, header map[string]string) *rawOutput {
	return &rawOutput{Body: func(hctx huma.Context) {
		for k, v := range header {
			hctx.SetHeader(k, v)
		}
		hctx.SetHeader("Content-Type", contentType)
		hctx.SetHeader("Content-Length", strconv.Itoa(len(body)))
		hctx.SetStatus(http.StatusOK)
		_, _ = hctx.BodyWriter().Write(body)
	}}
}

// answerJSON returns the output that answers with v as JSON.
func answerJSON(v any, header map[string]string) (*rawOutput, error) {
	var b strings.Builder
	if err := huma.DefaultJSONFormat.Marshal(&b, v); err != nil {
		return nil, err
	}
	return answer(jsonType, []byte(b.String()), header), nil
}

// vary is the header of the answers whose form Accept decides.
var vary = map[string]string{"Vary": "Accept"}

// responses documents a 200 of T as JSON, or its Markdown, and images when
// images is set.
func responses[T any](a *api.API, description string, images bool) map[string]*huma.Response {
	content := map[string]*huma.MediaType{
		jsonType:     {Schema: a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[T](), true, "")},
		markdownType: {Schema: &huma.Schema{Type: huma.TypeString}},
	}
	if images {
		for _, t := range []string{"image/png", "image/jpeg", "image/gif", "image/webp"} {
			content[t] = &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}
		}
	}
	return map[string]*huma.Response{"200": {
		Description: description,
		Content:     content,
		Headers: map[string]*huma.Param{
			"Vary": {Description: "Accept: the answer depends on it.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
	}}
}

const privateDoc = "The company docs come from the company's git, through the bindings of GitOps (GIT-01): the " +
	"platform's from the binding of the company's docs, docs/ by default, and a project's from its binding's docs/. " +
	"The folders are the navigation, and only the files named README.md are pages, each its folder's: other " +
	"Markdown files are neither rendered, searched nor served. They're never public."

const markdownDoc = " With ?format=markdown, or Accept: text/markdown, it's Markdown instead, as text/markdown: what " +
	"an agent reads."

// RegisterCompanyDocs registers on a the operations of the company docs,
// which s serves. s is nil when a serves no requests, as for the OpenAPI
// document.
func RegisterCompanyDocs(a *api.API, s *companydocs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-company-docs", Method: http.MethodGet, Path: TreePath,
			Summary: "Get the platform's company docs",
			Description: "Returns the platform's company docs, for every signed-in user: their navigation, every folder " +
				"with a page below it, as deep as the folders go, with has_page false for a folder without a README.md, " +
				"their home page, the commit that they're at, and their pages' problems. A platform without them, " +
				"whose binding hasn't synced, is a 404 company_docs_not_found." + markdownDoc + " The Markdown lists " +
				"the pages, each a link to its Markdown. " + privateDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
			Responses: responses[CompanyDocs](a, "The docs, as JSON, or their pages' list as Markdown.", false),
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *treeInput) (*rawOutput, error) {
		t, err := s.Platform(ctx)
		if err != nil {
			return nil, err
		}
		return treeAnswer(t, TreePath, markdown(in.Format, in.Accept))
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-company-docs-page", Method: http.MethodGet, Path: PagePath,
			Summary: "Get a page of the platform's company docs",
			Description: "Returns a page of the platform's company docs, for every signed-in user: its title, its " +
				"content as HTML for the web UI, its headings and breadcrumbs, the commit in which it last changed, " +
				"with its time, its link to the forge, and its problems. A page with a problem, such as a broken link, " +
				"is served with it. {path} is the page's folder, such as decisions/2026-12-13-forgejo-ssh, or its " +
				"README.md, README.md for the home page, so that a relative link in a page's Markdown is a path of this " +
				"operation too; or the path of an image of the docs, PNG, JPEG, GIF or WebP, which it answers, with a " +
				"Content-Security-Policy that sandboxes it. Another is a 404 company_docs_page_not_found." + markdownDoc +
				" It's the page's README.md as the repository has it. " + privateDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
			Responses: responses[CompanyDocsPage](a, "The page, as JSON or Markdown, or the image.", true),
		},
		Permission: api.Authenticated,
		RestOfPath: true,
	}, func(ctx context.Context, in *pageInput) (*rawOutput, error) {
		t, err := s.Platform(ctx)
		if err != nil {
			return nil, err
		}
		return pageAnswer(t, in.Path, markdown(in.Format, in.Accept))
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "search-company-docs", Method: http.MethodGet, Path: SearchPath,
			Summary: "Search the company docs",
			Description: "Returns the sections of the caller's company docs that match q, the best first: of the " +
				"platform's, and of every project's that they're a member of, an admin's every project's. Each page " +
				"has a section per heading, and one for its part above its first heading. Every word of q must match, " +
				"in a page's title, a heading or the text, and its last word matches as a prefix. A match in a title " +
				"counts most, then one in a heading. Each user can search 60 times a minute. " + privateDoc,
			Tags: []string{tag},
		},
		Permission: api.Authenticated,
		RateLimits: []api.RateLimit{{Limit: SearchLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *searchInput) (*searchOutput, error) {
		found, err := s.Search(ctx, in.Q, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &searchOutput{Body: CompanyDocsSearchResultList{Items: []CompanyDocsSearchResult{}}}
		for _, r := range found {
			out.Body.Items = append(out.Body.Items, CompanyDocsSearchResult{
				ProjectID: nonEmpty(r.ProjectID), ProjectName: nonEmpty(r.ProjectName), Path: r.Path, Title: r.Title,
				HeadingID: r.HeadingID, Heading: r.Heading, Snippet: r.Snippet,
			})
		}
		return out, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-project-company-docs", Method: http.MethodGet, Path: ProjectTreePath,
			Summary: "Get a project's company docs",
			Description: "Returns the project's company docs, from its binding's docs/, for its members, as the " +
				"platform's are returned. A project without them is a 404 company_docs_not_found." + markdownDoc +
				" " + privateDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
			Responses: responses[CompanyDocs](a, "The docs, as JSON, or their pages' list as Markdown.", false),
		},
		Permission: string(rbac.ProjectRead),
	}, func(ctx context.Context, in *projectTreeInput) (*rawOutput, error) {
		t, err := s.Project(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		return treeAnswer(t, ProjectTreePathOf(in.ProjectID), markdown(in.Format, in.Accept))
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-project-company-docs-page", Method: http.MethodGet, Path: ProjectPagePath,
			Summary: "Get a page of a project's company docs",
			Description: "Returns a page, or an image, of the project's company docs, for its members, as a page of " +
				"the platform's is returned. Its pages are masked with the project's mask set, as its runs' output is." +
				markdownDoc + " " + privateDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
			Responses: responses[CompanyDocsPage](a, "The page, as JSON or Markdown, or the image.", true),
		},
		Permission: string(rbac.ProjectRead),
		RestOfPath: true,
	}, func(ctx context.Context, in *projectPageInput) (*rawOutput, error) {
		t, err := s.Project(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		return pageAnswer(t, in.Path, markdown(in.Format, in.Accept))
	})
}

// ProjectTreePathOf returns the path of the project's company docs.
func ProjectTreePathOf(projectID string) string {
	return api.BasePath + "/projects/" + url.PathEscape(projectID) + "/company-docs"
}

// treeAnswer answers with the tree, or with its pages' list in Markdown,
// whose links go below base.
func treeAnswer(t *companydocs.Tree, base string, asMarkdown bool) (*rawOutput, error) {
	if asMarkdown {
		return answer(markdownType+"; charset=utf-8", treeMarkdown(t, base), vary), nil
	}
	return answerJSON(TreeOf(t), vary)
}

// pageAnswer answers with the page or the image of the tree at p.
func pageAnswer(t *companydocs.Tree, p string, asMarkdown bool) (*rawOutput, error) {
	item, err := t.Find(p)
	if err != nil {
		return nil, err
	}
	if item.Image != nil {
		return answer(item.Image.ContentType, item.Image.Data, map[string]string{"Content-Security-Policy": docs.FileCSP}), nil
	}
	if asMarkdown {
		return answer(markdownType+"; charset=utf-8", item.Page.Markdown, vary), nil
	}
	return answerJSON(PageOf(t, item.Page), vary)
}

// TreeOf returns the tree as the API shows it.
func TreeOf(t *companydocs.Tree) CompanyDocs {
	out := CompanyDocs{
		ProjectID: nonEmpty(t.ProjectID), BindingID: t.BindingID, RepositoryID: t.RepositoryID, Folder: t.Folder,
		Commit: t.Commit, CommittedAt: t.CommittedAt.UTC(), SyncedAt: t.SyncedAt.UTC(), ForgeURL: nonEmpty(t.ForgeURL),
		Title: t.Title(), Items: itemsOf(t.Items()), Problems: problemsOf(t.Problems()),
	}
	if home := t.Home(); home != nil {
		out.Home = api.NullableOf(PageOf(t, home))
	}
	return out
}

func itemsOf(items []sitedocs.TreeItem) []CompanyDocsItem {
	out := []CompanyDocsItem{}
	for _, it := range items {
		out = append(out, CompanyDocsItem{Path: it.Path, Name: it.Name, Title: it.Title, HasPage: it.HasPage, Items: itemsOf(it.Items)})
	}
	return out
}

func problemsOf(ps []sitedocs.Problem) []CompanyDocsProblem {
	out := []CompanyDocsProblem{}
	for _, p := range ps {
		out = append(out, CompanyDocsProblem{Path: p.File, Line: p.Line, Message: p.Message})
	}
	return out
}

func linkOf(l sitedocs.TreeLink) CompanyDocsLink {
	return CompanyDocsLink{Path: l.Path, Title: l.Title, HasPage: l.HasPage}
}

// PageOf returns the tree's page as the API shows it.
func PageOf(t *companydocs.Tree, p *sitedocs.TreePage) CompanyDocsPage {
	out := CompanyDocsPage{
		Path: p.Path, Title: p.Title, Description: p.Description, HTML: p.HTML,
		Headings: []CompanyDocsHeading{}, Breadcrumbs: []CompanyDocsLink{},
		File: p.File, Commit: p.Commit, CommittedAt: p.CommittedAt.UTC(), ForgeURL: nonEmpty(t.FileURL(p.File)),
		Problems: problemsOf(p.Problems),
	}
	for _, h := range p.Headings {
		out.Headings = append(out.Headings, CompanyDocsHeading{Level: h.Level, ID: h.ID, Text: h.Text})
	}
	for _, l := range p.Breadcrumbs {
		out.Breadcrumbs = append(out.Breadcrumbs, linkOf(l))
	}
	if p.Previous != nil {
		out.Previous = api.NullableOf(linkOf(*p.Previous))
	}
	if p.Next != nil {
		out.Next = api.NullableOf(linkOf(*p.Next))
	}
	return out
}

// treeMarkdown returns the tree's pages' list in Markdown, for agents: the
// home page, then each folder, as deep as they go, a page's a link to its
// Markdown below base.
func treeMarkdown(t *companydocs.Tree, base string) []byte {
	var b strings.Builder
	b.WriteString("# " + inline(t.Title()) + "\n\n")
	b.WriteString("The company docs in `" + t.Folder + "`, at the commit " + t.Commit + " of " +
		t.CommittedAt.UTC().Format(time.RFC3339) + ". Each page is a folder's README.md: a link below is its " +
		"Markdown.\n\n")
	if home := t.Home(); home != nil {
		b.WriteString("- [" + inline(home.Title) + "](" + base + "/README.md)\n")
	}
	var walk func(items []sitedocs.TreeItem, indent string)
	walk = func(items []sitedocs.TreeItem, indent string) {
		for _, it := range items {
			if it.HasPage {
				b.WriteString(indent + "- [" + inline(it.Title) + "](" + base + "/" + escapePath(it.Path) + ")\n")
			} else {
				b.WriteString(indent + "- " + inline(it.Title) + "\n")
			}
			walk(it.Items, indent+"  ")
		}
	}
	walk(t.Items(), "")
	return []byte(b.String())
}

// inline returns s as a link's text: with Markdown's brackets and
// backslashes escaped.
func inline(s string) string {
	return strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`).Replace(s)
}

// escapePath escapes each segment of p for a URL's path.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
