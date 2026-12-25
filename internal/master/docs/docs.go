// Package docs is the API of the served docs (DOC-01): the versions that the
// master serves, and for each, its navigation, its pages, as HTML for the
// web UI or as Markdown, its images, and search. The docs are public, as
// /version is: whoever installs a master or labctl needs them before they
// have an account (DESIGN §6.9). Package docs of internal/platform loads,
// renders and searches them.
package docs

import (
	"context"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
)

// The paths of the docs' operations.
const (
	VersionsPath = api.BasePath + "/docs/versions"
	versionPath  = api.BasePath + "/docs/{version}"
	NavPath      = versionPath + "/nav"
	PagePath     = versionPath + "/pages/{path}"
	FilePath     = versionPath + "/files/{path}"
	SearchPath   = versionPath + "/search"
)

// The rate limits of the docs, per client IP address: the reads of the
// versions, the navigation, the pages and the images count together.
var (
	ReadRateLimit   = ratelimit.Limit{Count: 600, Per: time.Minute}
	SearchRateLimit = ratelimit.Limit{Count: 60, Per: time.Minute}
)

// readLimit is the shared limit of the reads.
var readLimit = api.RateLimit{Limit: ReadRateLimit, By: api.PerClientIP, Shared: "docs"}

// The media types of a page.
const (
	jsonType     = "application/json"
	markdownType = "text/markdown"
)

// The errors of the docs.
var (
	errPageNotFound = apperr.New(apperr.NotFound, "docs_page_not_found", "the docs of this version have no such page")
	errFileNotFound = apperr.New(apperr.NotFound, "docs_file_not_found", "the docs of this version have no such file")
)

// errVersionNotFound returns the error of a version that the master doesn't
// serve, which lists those that it does.
func errVersionNotFound(lib *sitedocs.Library) error {
	var slugs, details = []string{}, []apperr.Detail{}
	for i, v := range lib.Versions() {
		slugs = append(slugs, v.Slug)
		details = append(details, apperr.Detail{Location: "versions[" + strconv.Itoa(i) + "]", Message: v.Slug})
	}
	msg := "the master serves no docs"
	if len(slugs) > 0 {
		msg = "the master serves the docs of " + strings.Join(slugs, ", ") + " only"
	}
	return apperr.New(apperr.NotFound, "docs_version_not_found", msg).WithDetails(details...)
}

// docsVersion is a version of the docs.
type docsVersion struct {
	Slug    string `json:"slug" doc:"What names the version in paths: current for the master's own version, or X.Y for an earlier minor release, whose newest patch's docs the master carries." example:"current"`
	Version string `json:"version" doc:"The exact version that the docs describe." example:"0.3.1"`
	Current bool   `json:"current" doc:"Whether these are the docs of the master's own version."`
	Dev     bool   `json:"dev" doc:"Whether the version is a development build's, whose docs can describe what no release has yet."`
}

// docsVersionList is the versions of the docs.
type docsVersionList struct {
	Items []docsVersion `json:"items" doc:"The versions, the master's own first."`
	// NextCursor is always null: every version is on the one page.
	NextCursor *string `json:"next_cursor" doc:"Always null: the list has one page."`
}

// docsNav is a version's navigation.
type docsNav struct {
	Title    string           `json:"title" doc:"The docs' title." example:"myLab"`
	Sections []docsNavSection `json:"sections" doc:"The sections, in order."`
}

// docsNavSection is a section of the navigation.
type docsNavSection struct {
	Title string        `json:"title" doc:"The section's caption." example:"Guides"`
	Pages []docsNavPage `json:"pages" doc:"Its pages, in order."`
}

// docsNavPage is a page in the navigation.
type docsNavPage struct {
	Path  string        `json:"path" doc:"The page's path, without .md." example:"guides/deploy-a-stack"`
	Title string        `json:"title" example:"Deploy a stack"`
	Pages []docsNavPage `json:"pages" doc:"The page's children, in order: three levels at most."`
}

// docsHeading is a heading of a page.
type docsHeading struct {
	Level int    `json:"level" doc:"2 for ##, and so on." example:"2"`
	ID    string `json:"id" doc:"The heading's id, as GitHub makes it, which a link's fragment names." example:"before-you-start"`
	Text  string `json:"text" example:"Before you start"`
}

// docsLink is a page, or a section, which has no path.
type docsLink struct {
	Path  string `json:"path" doc:"The page's path, without .md, or empty for a section." example:"guides/playbooks"`
	Title string `json:"title" example:"Playbooks"`
}

// docsPage is a page of the docs.
type docsPage struct {
	Path        string                 `json:"path" doc:"The page's path, without .md." example:"guides/deploy-a-stack"`
	Title       string                 `json:"title" example:"Deploy a stack"`
	Description string                 `json:"description" doc:"One sentence about the page, or empty."`
	HTML        string                 `json:"html" doc:"The page's content, without its title, as the web UI shows it: the design system's markup, with links between pages to /docs/{version}/…, and the places of the UI's icons and copy buttons."`
	Headings    []docsHeading          `json:"headings" doc:"The headings below the title, in order."`
	Breadcrumbs []docsLink             `json:"breadcrumbs" doc:"What leads to the page from the top: its section, then the pages above it."`
	Previous    api.Nullable[docsLink] `json:"previous" doc:"The page before it in the navigation, or null for the first."`
	Next        api.Nullable[docsLink] `json:"next" doc:"The page after it, or null for the last."`
}

// docsSearchResult is a section of a page that a search found.
type docsSearchResult struct {
	Path      string `json:"path" doc:"The page's path, without .md." example:"guides/deploy-a-stack"`
	Title     string `json:"title" doc:"The page's title." example:"Deploy a stack"`
	HeadingID string `json:"heading_id" doc:"The section's heading's id, or empty for the part of the page above its first heading." example:"deploy"`
	Heading   string `json:"heading" doc:"The section's heading, or empty." example:"Deploy"`
	Snippet   string `json:"snippet" doc:"HTML: the section's text around the matches, on one line, escaped, with each match in a mark element." example:"<mark>Deploying</mark> a stack starts a deployment"`
}

// docsSearchResultList is what a search found.
type docsSearchResultList struct {
	Items []docsSearchResult `json:"items" doc:"The sections, the best match first."`
	// NextCursor is always null: a search has one page.
	NextCursor *string `json:"next_cursor" doc:"Always null: a search answers with one page, of at most limit sections."`
}

type versionsInput struct {
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type navInput struct {
	Version     string `path:"version" doc:"current, or an earlier version's slug." example:"current"`
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type pageInput struct {
	Version     string `path:"version" doc:"current, or an earlier version's slug." example:"current"`
	Path        string `path:"path" doc:"The page's path, without .md, whose slashes may be sent as they are." example:"guides/deploy-a-stack"`
	Format      string `query:"format" enum:"json,markdown" doc:"json, or markdown for the page's Markdown. Without it, Accept: text/markdown asks for the Markdown too."`
	Accept      string `header:"Accept" doc:"text/markdown for the page's Markdown, unless format says otherwise."`
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type fileInput struct {
	Version     string `path:"version" doc:"current, or an earlier version's slug." example:"current"`
	Path        string `path:"path" doc:"The file's path in the docs, whose slashes may be sent as they are." example:"images/deploy-flow.svg"`
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type searchInput struct {
	Version string `path:"version" doc:"current, or an earlier version's slug." example:"current"`
	Q       string `query:"q" required:"true" minLength:"1" maxLength:"200" doc:"The words to find. Each must match, and the last matches as a prefix." example:"deplo"`
	Limit   int    `query:"limit" default:"20" minimum:"1" maximum:"50" doc:"How many sections to answer with, at most."`
}

// cachedOutput answers with what doesn't change while the master runs: with
// its ETag, or a 304 when the client's copy is current.
type cachedOutput struct {
	Body func(huma.Context)
}

type searchOutput struct {
	Body docsSearchResultList
}

// cached returns the output that answers with body, of contentType, and
// etag, or with a 304 when ifNoneMatch names etag. header has more of the
// answer's fields.
func cached(ifNoneMatch, etag, contentType string, body []byte, header map[string]string) *cachedOutput {
	return &cachedOutput{Body: func(hctx huma.Context) {
		for k, v := range header {
			hctx.SetHeader(k, v)
		}
		hctx.SetHeader("ETag", etag)
		hctx.SetHeader("Cache-Control", "no-cache")
		if ifNoneMatch != "" && api.MatchesETag(ifNoneMatch, etag) {
			hctx.SetStatus(http.StatusNotModified)
			return
		}
		hctx.SetHeader("Content-Type", contentType)
		hctx.SetHeader("Content-Length", strconv.Itoa(len(body)))
		hctx.SetStatus(http.StatusOK)
		_, _ = hctx.BodyWriter().Write(body)
	}}
}

// cachedJSON returns the output that answers with v as JSON.
func cachedJSON(ifNoneMatch, etag string, v any, header map[string]string) (*cachedOutput, error) {
	var b strings.Builder
	if err := huma.DefaultJSONFormat.Marshal(&b, v); err != nil {
		return nil, err
	}
	return cached(ifNoneMatch, etag, jsonType, []byte(b.String()), header), nil
}

// The headers of the cached answers.
var (
	etagHeader        = &huma.Param{Description: "The answer's version: If-None-Match with it gets a 304 while it's current.", Schema: &huma.Schema{Type: huma.TypeString}}
	notModified       = &huma.Response{Description: "Not Modified: the client's copy, which If-None-Match names, is current."}
	cachedDescription = "The answer has an ETag, since the docs don't change while the master runs, and If-None-Match " +
		"gets a 304 when the copy is current."
)

// jsonResponse documents a 200 of T as JSON.
func jsonResponse[T any](a *api.API, description string) map[string]*huma.Response {
	return map[string]*huma.Response{
		"200": {
			Description: description,
			Content:     map[string]*huma.MediaType{jsonType: {Schema: a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[T](), true, "")}},
			Headers:     map[string]*huma.Param{"ETag": etagHeader},
		},
		"304": notModified,
	}
}

// RegisterDocs registers the docs' operations on a, which serve lib. lib is
// nil when a serves no requests, as for the OpenAPI document.
func RegisterDocs(a *api.API, lib *sitedocs.Library) {
	version := func(slug string) (*sitedocs.Version, error) {
		v, ok := lib.Get(slug)
		if !ok {
			return nil, errVersionNotFound(lib)
		}
		return v, nil
	}

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-docs-versions",
			Method:      http.MethodGet,
			Path:        VersionsPath,
			Summary:     "List the versions of the docs",
			Description: "Returns the versions of the docs that the master serves: its own, current, first, then the newest " +
				"patch of each earlier minor release that its image carries. Every instance of a version lists the same. " +
				"The docs are public, as /version is. " + cachedDescription,
			Tags:      []string{"Docs"},
			Responses: jsonResponse[docsVersionList](a, "The versions."),
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{readLimit},
	}, func(_ context.Context, in *versionsInput) (*cachedOutput, error) {
		out := docsVersionList{Items: []docsVersion{}}
		for _, v := range lib.Versions() {
			out.Items = append(out.Items, docsVersion{Slug: v.Slug, Version: v.Version, Current: v.Current, Dev: v.Dev})
		}
		return cachedJSON(in.IfNoneMatch, lib.ETag(), out, nil)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-docs-nav",
			Method:      http.MethodGet,
			Path:        NavPath,
			Summary:     "Get the navigation of a version of the docs",
			Description: "Returns the version's navigation: its sections, in order, and their pages, with their paths and " +
				"titles, and a page's children. {version} is current, or an earlier version's slug; another is a 404 " +
				"docs_version_not_found, which lists them. " + cachedDescription,
			Tags:      []string{"Docs"},
			Errors:    []int{http.StatusNotFound},
			Responses: jsonResponse[docsNav](a, "The navigation."),
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{readLimit},
	}, func(_ context.Context, in *navInput) (*cachedOutput, error) {
		v, err := version(in.Version)
		if err != nil {
			return nil, err
		}
		return cachedJSON(in.IfNoneMatch, v.ETag("nav"), navOf(v.Nav()), nil)
	})

	pageResponses := jsonResponse[docsPage](a, "The page, as JSON, or its Markdown.")
	pageResponses["200"].Content[markdownType] = &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString}}
	pageResponses["200"].Headers["Vary"] = &huma.Param{Description: "Accept: the answer depends on it.", Schema: &huma.Schema{Type: huma.TypeString}}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-docs-page",
			Method:      http.MethodGet,
			Path:        PagePath,
			Summary:     "Get a page of the docs",
			Description: "Returns a page of the version's docs: its title, its description, its content as HTML for the web " +
				"UI, its headings, its breadcrumbs, and the pages before and after it. With ?format=markdown, or Accept: " +
				"text/markdown, it's the page's Markdown instead, as text/markdown, with this instance's values filled " +
				"in, such as its URL: what an agent reads to learn how myLab works. {path} is the page's path without " +
				".md, such as guides/deploy-a-stack; a page that the version doesn't have is a 404 docs_page_not_found. " +
				cachedDescription,
			Tags:      []string{"Docs"},
			Errors:    []int{http.StatusNotFound},
			Responses: pageResponses,
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{readLimit},
		RestOfPath: true,
	}, func(_ context.Context, in *pageInput) (*cachedOutput, error) {
		v, err := version(in.Version)
		if err != nil {
			return nil, err
		}
		p, ok := v.Page(in.Path)
		if !ok {
			return nil, errPageNotFound
		}
		vary := map[string]string{"Vary": "Accept"}
		if in.Format == "markdown" || in.Format == "" && PrefersMarkdown(in.Accept) {
			return cached(in.IfNoneMatch, v.ETag("page.md:"+p.Path), markdownType+"; charset=utf-8", p.Markdown, vary), nil
		}
		return cachedJSON(in.IfNoneMatch, v.ETag("page.json:"+p.Path), pageOf(p), vary)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-docs-file",
			Method:      http.MethodGet,
			Path:        FilePath,
			Summary:     "Get an image of the docs",
			Description: "Returns an image of the version's docs, which its pages show: PNG, WebP or SVG, from the docs' " +
				"images/, such as images/deploy-flow.svg. One that the version doesn't have is a 404 docs_file_not_found. " +
				"Its Content-Security-Policy sandboxes it, so an SVG opened by itself runs nothing. " + cachedDescription,
			Tags:   []string{"Docs"},
			Errors: []int{http.StatusNotFound},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The image.",
					Content: map[string]*huma.MediaType{
						"image/png":     {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
						"image/svg+xml": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
						"image/webp":    {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
					},
					Headers: map[string]*huma.Param{"ETag": etagHeader},
				},
				"304": notModified,
			},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{readLimit},
		RestOfPath: true,
	}, func(_ context.Context, in *fileInput) (*cachedOutput, error) {
		v, err := version(in.Version)
		if err != nil {
			return nil, err
		}
		f, ok := v.File(in.Path)
		if !ok {
			return nil, errFileNotFound
		}
		return cached(in.IfNoneMatch, v.ETag("file:"+in.Path), f.ContentType, f.Data,
			map[string]string{"Content-Security-Policy": FileCSP}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "search-docs",
			Method:      http.MethodGet,
			Path:        SearchPath,
			Summary:     "Search a version of the docs",
			Description: "Returns the sections of the version's pages that match q, the best first: one per heading, and one " +
				"for the part of a page above its first heading. Every word of q must match, in a page's title, a " +
				"heading or the text, code included, and its last word matches as a prefix, so results come while " +
				"someone types. A match in a title counts most, then one in a heading. Each client IP address can " +
				"search 60 times a minute.",
			Tags:   []string{"Docs"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: SearchRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *searchInput) (*searchOutput, error) {
		v, err := version(in.Version)
		if err != nil {
			return nil, err
		}
		results, err := v.Search(ctx, in.Q, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &searchOutput{Body: docsSearchResultList{Items: []docsSearchResult{}}}
		for _, r := range results {
			out.Body.Items = append(out.Body.Items, docsSearchResult{
				Path: r.Path, Title: r.Title, HeadingID: r.HeadingID, Heading: r.Heading, Snippet: r.Snippet,
			})
		}
		return out, nil
	})
}

// FileCSP is the Content-Security-Policy of the docs' images: an SVG
// opened by itself, rather than with <img>, runs no script and loads
// nothing.
const FileCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// PrefersMarkdown reports whether an Accept header asks for text/markdown
// over JSON: it lists text/markdown, and JSON not at all, or with a lower
// quality.
func PrefersMarkdown(accept string) bool {
	md, js := -1.0, -1.0
	for r := range strings.SplitSeq(accept, ",") {
		mt, params, err := mime.ParseMediaType(strings.TrimSpace(r))
		if err != nil {
			continue
		}
		q := 1.0
		if s, ok := params["q"]; ok {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				q = f
			}
		}
		switch mt {
		case markdownType:
			md = max(md, q)
		case jsonType:
			js = max(js, q)
		}
	}
	return md > 0 && md > js
}

func navOf(n sitedocs.Nav) docsNav {
	out := docsNav{Title: n.Title, Sections: []docsNavSection{}}
	var pages func([]sitedocs.NavPage) []docsNavPage
	pages = func(ps []sitedocs.NavPage) []docsNavPage {
		out := []docsNavPage{}
		for _, p := range ps {
			out = append(out, docsNavPage{Path: p.Path, Title: p.Title, Pages: pages(p.Pages)})
		}
		return out
	}
	for _, s := range n.Sections {
		out.Sections = append(out.Sections, docsNavSection{Title: s.Title, Pages: pages(s.Pages)})
	}
	return out
}

func pageOf(p *sitedocs.Page) docsPage {
	out := docsPage{
		Path: p.Path, Title: p.Title, Description: p.Description, HTML: p.HTML,
		Headings: []docsHeading{}, Breadcrumbs: []docsLink{},
	}
	for _, h := range p.Headings {
		out.Headings = append(out.Headings, docsHeading{Level: h.Level, ID: h.ID, Text: h.Text})
	}
	for _, l := range p.Breadcrumbs {
		out.Breadcrumbs = append(out.Breadcrumbs, docsLink(l))
	}
	if p.Previous != nil {
		out.Previous = api.NullableOf(docsLink(*p.Previous))
	}
	if p.Next != nil {
		out.Next = api.NullableOf(docsLink(*p.Next))
	}
	return out
}
