package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// docsPath is where the docs are: the current version's, which the
// navigation links to (UI-36).
const docsPath = "/docs"

// currentDocs is the slug of the master's own version's docs.
const currentDocs = "current"

// docsVersionPath returns the path of a version's index.
func docsVersionPath(slug string) string {
	return docsPath + "/" + slug + "/"
}

// docsPagePath returns the path of a page of a version, by its path in the
// docs, such as guides/deploy-a-stack: the version's own path for its
// index.
func docsPagePath(slug, p string) string {
	if p == "" || p == "index" {
		return docsVersionPath(slug)
	}
	return docsVersionPath(slug) + p
}

// docsSearchPath returns the path of a version's search, for q, if it's
// not "".
func docsSearchPath(slug, q string) string {
	if q == "" {
		return docsVersionPath(slug) + "search"
	}
	return docsVersionPath(slug) + "search?q=" + url.QueryEscape(q)
}

// apiDocsVersion is a version of the docs that the master serves.
type apiDocsVersion struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
	Current bool   `json:"current"`
	Dev     bool   `json:"dev"`
}

// apiDocsNav is a version's navigation.
type apiDocsNav struct {
	Title    string           `json:"title"`
	Sections []apiDocsSection `json:"sections"`
}

type apiDocsSection struct {
	Title string           `json:"title"`
	Pages []apiDocsNavPage `json:"pages"`
}

type apiDocsNavPage struct {
	Path  string           `json:"path"`
	Title string           `json:"title"`
	Pages []apiDocsNavPage `json:"pages"`
}

type apiDocsHeading struct {
	Level int    `json:"level"`
	ID    string `json:"id"`
	Text  string `json:"text"`
}

type apiDocsLink struct {
	Path  string `json:"path"`
	Title string `json:"title"`
}

// apiDocsPage is a page of the docs, with its content as HTML.
type apiDocsPage struct {
	Path        string           `json:"path"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	HTML        string           `json:"html"`
	Headings    []apiDocsHeading `json:"headings"`
	Breadcrumbs []apiDocsLink    `json:"breadcrumbs"`
	Previous    *apiDocsLink     `json:"previous"`
	Next        *apiDocsLink     `json:"next"`
}

// apiDocsResult is a section that a search found.
type apiDocsResult struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	HeadingID string `json:"heading_id"`
	Heading   string `json:"heading"`
	Snippet   string `json:"snippet"`
}

// apiBuild is the master's build, from GET /version.
type apiBuild struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"built_at"`
	Source  string `json:"source"`
}

// docsAPIPath returns the API's path of a version's resource, below
// /docs/{version}/, with rest, a path in the docs, escaped segment by
// segment.
func docsAPIPath(slug, kind, rest string) string {
	p := "/docs/" + url.PathEscape(slug) + "/" + kind
	if rest != "" {
		segs := strings.Split(rest, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		p += "/" + strings.Join(segs, "/")
	}
	return p
}

func (c *apiClient) docsVersions() ([]apiDocsVersion, error) {
	var page apiPage[apiDocsVersion]
	err := c.call(http.MethodGet, "/docs/versions", nil, &page)
	return page.Items, err
}

func (c *apiClient) docsNav(slug string) (apiDocsNav, error) {
	var nav apiDocsNav
	err := c.call(http.MethodGet, docsAPIPath(slug, "nav", ""), nil, &nav)
	return nav, err
}

func (c *apiClient) docsPage(slug, p string) (apiDocsPage, error) {
	var page apiDocsPage
	err := c.call(http.MethodGet, docsAPIPath(slug, "pages", p), nil, &page)
	return page, err
}

func (c *apiClient) docsMarkdown(slug, p string) ([]byte, error) {
	b, _, err := c.raw(docsAPIPath(slug, "pages", p), "text/markdown")
	return b, err
}

func (c *apiClient) docsFile(slug, p string) ([]byte, http.Header, error) {
	return c.raw(docsAPIPath(slug, "files", p), "*/*")
}

func (c *apiClient) docsSearch(slug, q string) ([]apiDocsResult, error) {
	var page apiPage[apiDocsResult]
	err := c.call(http.MethodGet, docsAPIPath(slug, "search", "")+"?q="+url.QueryEscape(q), nil, &page)
	return page.Items, err
}

// build returns the master's build, from GET /version, which is beside the
// API, and public.
func (c *apiClient) build() (apiBuild, error) {
	var b apiBuild
	req, err := c.requestTo(c.from.Context(), http.MethodGet, "/version", nil)
	if err != nil {
		return b, err
	}
	rec := &recorder{header: http.Header{}}
	if err := serveInProcess(c.h, rec, req); err != nil {
		return b, err
	}
	if rec.status != 0 && rec.status != http.StatusOK {
		return b, newAPIError(http.MethodGet, "/version", rec)
	}
	if err := json.Unmarshal(rec.body.Bytes(), &b); err != nil {
		return b, fmt.Errorf("web: can't decode the answer of GET /version: %w", err)
	}
	return b, nil
}

// docsView is what a docs page shows around its content: the versions, the
// one that's read, its navigation, and the page's place in it.
type docsView struct {
	versions []apiDocsVersion
	// version is the version that's read, and current the master's own,
	// whose Slug is "" when the master serves none.
	version, current apiDocsVersion
	nav              apiDocsNav
	// path is the page's path in the docs, "index" for the index, or ""
	// on the search page.
	path string
	// page is the page, or nil on the search page and the 404 page.
	page *apiDocsPage
	// html is the page's content, with the UI's icons and copy buttons.
	html string
	// source shows the page's Markdown, markdown, rather than its content.
	source   bool
	markdown string
	// build is the master's, for the footer, or nil when /version failed.
	build *apiBuild
	// search is the search page's, or nil.
	search *docsSearchView
	// missing is the title to search for on the 404 page of a page that
	// the version lacks.
	missing string
	// company is a signed-in user's, whose left column has the switch to
	// the company docs (UI-42).
	company bool
}

// docsSearchView is a search: its words, and what it found.
type docsSearchView struct {
	q       string
	results []apiDocsResult
}

// title is the docs' title, as the left column shows it.
func (v docsView) title() string {
	if v.nav.Title == "" {
		return "Docs"
	}
	return v.nav.Title + " docs"
}

// earlier reports whether the version that's read isn't the master's own.
func (v docsView) earlier() bool {
	return !v.version.Current && v.current.Slug != ""
}

// switchPath returns the path of what the page shows, in the version with
// slug: the same page, or the same search.
func (v docsView) switchPath(slug string) string {
	if v.search != nil {
		return docsSearchPath(slug, v.search.q)
	}
	return docsPagePath(slug, v.path)
}

// versionLabel returns how the switcher labels a version.
func versionLabel(ver apiDocsVersion) string {
	switch {
	case ver.Current && ver.Dev:
		return ver.Version + " · this instance, dev build"
	case ver.Current:
		return ver.Version + " · this instance"
	case ver.Dev:
		return ver.Version + " · dev build"
	}
	return ver.Version
}

// docsIndent returns the class that indents a link of the navigation at
// depth: 16px at the top, as a section's title, and 16px more for each level
// below, down to the headings of a page at the served docs' deepest, 4. The
// company docs' folders go deeper: 8px more for each level from there, and
// no more from 12 on, where half of the column is left for the text.
func docsIndent(depth int) string {
	px := 16 + 16*min(depth, 4) + 8*max(min(depth, 12)-4, 0)
	return "pl-" + strconv.Itoa(px/4)
}

// toc returns the page's ## and ### headings, which "On this page" lists.
func (v docsView) toc() []apiDocsHeading {
	if v.page == nil {
		return nil
	}
	var out []apiDocsHeading
	for _, h := range v.page.Headings {
		if h.Level == 2 || h.Level == 3 {
			out = append(out, h)
		}
	}
	return out
}

// sections returns the page's ## headings, which the left column lists
// below the page's link.
func (v docsView) sections() []apiDocsHeading {
	if v.page == nil {
		return nil
	}
	var out []apiDocsHeading
	for _, h := range v.page.Headings {
		if h.Level == 2 {
			out = append(out, h)
		}
	}
	return out
}

// footer returns the footer's line: the version, the commit and the day of
// the build, those that /version has.
func (v docsView) footer() string {
	if v.build == nil {
		return ""
	}
	parts := []string{"myLab " + v.build.Version}
	if c := v.build.Commit; c != "" && c != "unknown" {
		parts = append(parts, c[:min(len(c), 7)])
	}
	if d := v.build.BuiltAt; len(d) >= len("2006-01-02") && d != "unknown" {
		parts = append(parts, d[:len("2006-01-02")])
	}
	return strings.Join(parts, " · ")
}

// docsIndex redirects GET /docs to the current version's index, or to the
// company docs (UI-42) for a signed-in browser whose user read them last.
func (s *server) docsIndex(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(docsChoiceCookie); err == nil && c.Value == docsChoiceCompany && s.sessionToken(r) != "" {
		http.Redirect(w, r, companyDocsPath, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, docsVersionPath(currentDocs), http.StatusSeeOther)
}

// validDocsPath reports whether p, a path in the docs from the browser, is
// one that the API may be asked for: segments, none empty, "." or "..".
func validDocsPath(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// loadDocs loads what every docs page of the version with slug shows: the
// versions, and the version's navigation. ok is false when it answered the
// request itself: with the 404 page for a version that the master doesn't
// serve, or the error page.
func (s *server) loadDocs(w http.ResponseWriter, r *http.Request, v *viewer, slug string) (docsView, bool) {
	c := s.api(r, "")
	dv := docsView{company: v != nil}
	if v != nil {
		// /docs opens myLab's docs again, as the user reads them.
		s.rememberDocs(w, r, "")
	}
	versions, err := c.docsVersions()
	if err != nil {
		s.failPage(w, r, v, err)
		return dv, false
	}
	dv.versions = versions
	found := false
	for _, ver := range versions {
		if ver.Current {
			dv.current = ver
		}
		if ver.Slug == slug {
			dv.version, found = ver, true
		}
	}
	if !found {
		p := s.newPage(r, v, "Docs not found")
		p.docs = true
		s.render(w, r, http.StatusNotFound, docsUnknownVersionPage(p, slug, versions))
		return dv, false
	}
	if dv.nav, err = c.docsNav(slug); err != nil {
		s.failPage(w, r, v, err)
		return dv, false
	}
	if b, err := c.build(); err == nil {
		dv.build = &b
	} else {
		s.log.Warn("can't read the master's build for the docs' footer", "error", err.Error())
	}
	return dv, true
}

// docsPage serves GET /docs/{version}/{path...}: a page of a version of the
// docs, its index for an empty path, or with ?view=source its Markdown.
// Anyone may read the docs (P30). A path that ends in .md, as a link copied
// from GitHub does, goes to the page's path.
func (s *server) docsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	slug, p := r.PathValue("version"), r.PathValue("path")
	if trimmed, ok := strings.CutSuffix(p, ".md"); ok {
		// The request's own path, escaped as it came, without .md: it's
		// below /docs/{version}/, as the route is.
		target := strings.TrimSuffix(r.URL.EscapedPath(), ".md")
		if trimmed == "index" {
			target = strings.TrimSuffix(target, "index")
		}
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently) //nolint:gosec // G710: the request's own path, below /docs/.
		return
	}
	if p == "" {
		p = "index"
	}
	if !validDocsPath(p) {
		s.notFound(w, r, v)
		return
	}
	dv, ok := s.loadDocs(w, r, v, slug)
	if !ok {
		return
	}
	dv.path = p
	c := s.api(r, "")
	page, err := c.docsPage(slug, p)
	if hasCode(err, "docs_page_not_found") {
		s.docsNotFound(w, r, v, dv)
		return
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	dv.page = &page
	if r.URL.Query().Get("view") == sourceView {
		dv.source = true
		md, err := c.docsMarkdown(slug, p)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		dv.markdown = string(md)
	} else if dv.html, err = decorateDocs(r.Context(), page.HTML); err != nil {
		s.failPage(w, r, v, err)
		return
	}
	pg := s.newPage(r, v, page.Title+" · Docs")
	pg.docs = true
	s.render(w, r, http.StatusOK, docsPageView(pg, dv))
}

// docsNotFound answers a page that the version lacks: the 404 page, in the
// docs' layout, with a link to the version's index, and a search for the
// page's title in another version, if one has it.
func (s *server) docsNotFound(w http.ResponseWriter, r *http.Request, v *viewer, dv docsView) {
	dv.missing = strings.ReplaceAll(dv.path[strings.LastIndex(dv.path, "/")+1:], "-", " ")
	if dv.current.Slug != "" && dv.current.Slug != dv.version.Slug {
		if page, err := s.api(r, "").docsPage(dv.current.Slug, dv.path); err == nil {
			dv.missing = page.Title
		}
	}
	pg := s.newPage(r, v, "Page not found · Docs")
	pg.docs = true
	s.render(w, r, http.StatusNotFound, docsNotFoundPage(pg, dv))
}

// docsSearch serves GET /docs/{version}/search: the sections of the
// version's pages that ?q= finds, or the field alone without it.
func (s *server) docsSearch(w http.ResponseWriter, r *http.Request, v *viewer) {
	slug := r.PathValue("version")
	dv, ok := s.loadDocs(w, r, v, slug)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		q = q[:200]
	}
	dv.search = &docsSearchView{q: q}
	if q != "" {
		results, err := s.api(r, "").docsSearch(slug, q)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		dv.search.results = results
	}
	title := "Search · Docs"
	if q != "" {
		title = q + " · Search · Docs"
	}
	pg := s.newPage(r, v, title)
	pg.docs = true
	s.render(w, r, http.StatusOK, docsSearchPage(pg, dv))
}

// docsFile serves GET /docs/{version}/files/{path...}: an image of the
// docs, as the API answers it, with its type, its ETag, and its
// Content-Security-Policy, which sandboxes it.
func (s *server) docsFile(w http.ResponseWriter, r *http.Request) {
	slug, p := r.PathValue("version"), r.PathValue("path")
	if !validDocsPath(p) {
		http.NotFound(w, r)
		return
	}
	b, header, err := s.api(r, "").docsFile(slug, p)
	if err != nil {
		status := statusOf(err)
		if status == 0 {
			s.log.Error("can't get a file of the docs", "path", r.URL.Path, "error", err.Error())
			status = http.StatusInternalServerError
		}
		passRetryAfter(w, err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	h := w.Header()
	for _, name := range []string{"Content-Type", "ETag", "Content-Security-Policy"} {
		if value := header.Get(name); value != "" {
			h.Set(name, value)
		}
	}
	h.Set("Cache-Control", "no-cache")
	if etag := header.Get("ETag"); etag != "" && matchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(b) //nolint:gosec // G705: an image of the docs, with its type and a CSP that sandboxes it.
}

// matchesETag reports whether an If-None-Match header names the ETag, or
// any.
func matchesETag(ifNoneMatch, etag string) bool {
	for t := range strings.SplitSeq(ifNoneMatch, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || t == etag {
			return true
		}
	}
	return false
}

// The places in a page's HTML where the UI puts its own markup: an icon,
// such as a notice's, and a code block's copy button.
var (
	docsIcon       = regexp.MustCompile(`<span data-icon="([a-z0-9-]+)" class="([a-z0-9 -]*)"></span>`)
	docsCopyButton = regexp.MustCompile(`<copy-button for="(code:[0-9]+)"></copy-button>`)
)

// decorateDocs returns a page's HTML, as the API renders it, with the UI's
// icons and copy buttons in their places. An icon that the UI doesn't have
// is left out.
func decorateDocs(ctx context.Context, h string) (string, error) {
	var errs []error
	render := func(c templ.Component) string {
		var b bytes.Buffer
		if err := c.Render(ctx, &b); err != nil {
			errs = append(errs, err)
		}
		return b.String()
	}
	h = docsIcon.ReplaceAllStringFunc(h, func(m string) string {
		sub := docsIcon.FindStringSubmatch(m)
		if _, ok := icons[iconName(sub[1])]; !ok {
			return ""
		}
		return render(icon(iconName(sub[1]), sub[2]))
	})
	h = docsCopyButton.ReplaceAllStringFunc(h, func(m string) string {
		return render(copyButtonElement(docsCopyButton.FindStringSubmatch(m)[1], "the code"))
	})
	return h, errors.Join(errs...)
}

// snippetHTML returns a search result's snippet as HTML: its text, escaped,
// with its matches marked, whatever else the API's answer holds.
func snippetHTML(snippet string) string {
	text := html.UnescapeString(snippet)
	var b strings.Builder
	for i, part := range strings.Split(text, "<mark>") {
		if i == 0 {
			b.WriteString(html.EscapeString(part))
			continue
		}
		marked, rest, ok := strings.Cut(part, "</mark>")
		if !ok {
			b.WriteString(html.EscapeString(part))
			continue
		}
		b.WriteString("<mark>" + html.EscapeString(marked) + "</mark>" + html.EscapeString(rest))
	}
	return b.String()
}

// resultLabel returns a search result's link's text: its page's title, and
// its heading.
func resultLabel(res apiDocsResult) string {
	if res.Heading == "" {
		return res.Title
	}
	return res.Title + " › " + res.Heading
}

// resultPath returns the path of a search result's section.
func (v docsView) resultPath(res apiDocsResult) string {
	p := docsPagePath(v.version.Slug, res.Path)
	if res.HeadingID != "" {
		p += "#" + res.HeadingID
	}
	return p
}
