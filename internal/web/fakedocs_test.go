package web

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"

	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
)

// fakeDocs are the docs that the fake master serves: the fixtures of
// DOC-01, the current version as fakeVersion, with an earlier one, 0.1,
// which lacks some of its pages.
var fakeDocs = sync.OnceValue(func() *sitedocs.Library {
	return sitedocs.NewLibrary(slog.New(slog.DiscardHandler), sitedocs.Values{PublicURL: fakePublicURL, Version: fakeVersion},
		sitedocs.FixtureSources(fakeVersion)...)
})

// serveDocs answers the docs' operations, below /docs/, as the API does,
// without a credential: rest is the path below /docs/.
func (f *fakeAPI) serveDocs(w http.ResponseWriter, r *http.Request, rest string) {
	lib := fakeDocs()
	if f.docsCode == "internal_error" {
		writeProblem(w, http.StatusInternalServerError, "internal_error", "internal error")
		return
	}
	if rest == "versions" {
		items := []apiDocsVersion{}
		for _, v := range lib.Versions() {
			items = append(items, apiDocsVersion{Slug: v.Slug, Version: v.Version, Current: v.Current, Dev: v.Dev})
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
		return
	}
	slug, rest, _ := strings.Cut(rest, "/")
	v, ok := lib.Get(slug)
	if !ok {
		writeProblem(w, http.StatusNotFound, "docs_version_not_found", "the master serves the docs of current, 0.1 only")
		return
	}
	kind, p, _ := strings.Cut(rest, "/")
	switch kind {
	case "nav":
		nav := v.Nav()
		out := apiDocsNav{Title: nav.Title, Sections: []apiDocsSection{}}
		for _, s := range nav.Sections {
			out.Sections = append(out.Sections, apiDocsSection{Title: s.Title, Pages: fakeNavPages(s.Pages)})
		}
		writeJSON(w, http.StatusOK, out)
	case "pages":
		page, ok := v.Page(p)
		if !ok {
			writeProblem(w, http.StatusNotFound, "docs_page_not_found", "the docs of this version have no such page")
			return
		}
		if r.URL.Query().Get("format") == "markdown" || r.Header.Get("Accept") == "text/markdown" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = w.Write(page.Markdown) //nolint:gosec // G705: Markdown of the fixtures, as text/markdown.
			return
		}
		out := apiDocsPage{Path: page.Path, Title: page.Title, Description: page.Description, HTML: page.HTML,
			Headings: []apiDocsHeading{}, Breadcrumbs: []apiDocsLink{}}
		for _, h := range page.Headings {
			out.Headings = append(out.Headings, apiDocsHeading{Level: h.Level, ID: h.ID, Text: h.Text})
		}
		for _, l := range page.Breadcrumbs {
			out.Breadcrumbs = append(out.Breadcrumbs, apiDocsLink(l))
		}
		if page.Previous != nil {
			out.Previous = &apiDocsLink{Path: page.Previous.Path, Title: page.Previous.Title}
		}
		if page.Next != nil {
			out.Next = &apiDocsLink{Path: page.Next.Path, Title: page.Next.Title}
		}
		writeJSON(w, http.StatusOK, out)
	case "files":
		file, ok := v.File(p)
		if !ok {
			writeProblem(w, http.StatusNotFound, "docs_file_not_found", "the docs of this version have no such file")
			return
		}
		h := w.Header()
		h.Set("Content-Type", file.ContentType)
		h.Set("ETag", v.ETag("file:"+p))
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
		_, _ = w.Write(file.Data)
	case "search":
		if f.docsCode == "rate_limited" {
			w.Header().Set("Retry-After", "42")
			writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
			return
		}
		results, err := v.Search(r.Context(), r.URL.Query().Get("q"), 20)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		items := []apiDocsResult{}
		for _, res := range results {
			items = append(items, apiDocsResult{Path: res.Path, Title: res.Title, HeadingID: res.HeadingID, Heading: res.Heading, Snippet: res.Snippet})
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such path")
	}
}

func fakeNavPages(pages []sitedocs.NavPage) []apiDocsNavPage {
	out := []apiDocsNavPage{}
	for _, p := range pages {
		out = append(out, apiDocsNavPage{Path: p.Path, Title: p.Title, Pages: fakeNavPages(p.Pages)})
	}
	return out
}
