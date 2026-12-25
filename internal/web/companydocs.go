package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The company docs (UI-42, DOC-03): the company's own docs, from git,
// beside myLab's. The platform's are at /docs/company/, in the docs'
// layout, with a switch between myLab's docs and the company's; a
// project's are at /projects/{id}/docs/, in the project's pages. The pages'
// HTML, which the API renders, links to both paths, and an image of the
// docs is at its own path below them.

const (
	// companyDocsPath is the home page of the platform's company docs.
	companyDocsPath = docsPath + "/company/"
	// docsChoiceCookie remembers which docs /docs opens for a signed-in
	// user: company for the company's, or none for myLab's, the default.
	// The docs' pages set it, as the user reads one or the other.
	docsChoiceCookie  = "docs"
	docsChoiceCompany = "company"
	// docsChoiceMaxAge is how long the choice lasts, in seconds: a year,
	// as the theme's.
	docsChoiceMaxAge = 365 * 24 * 60 * 60
	// companySearchLimit is how many sections a search of the company docs
	// shows, the most that the API gives.
	companySearchLimit = 50
)

// apiCompanyDocsProblem is a problem of a page of the company docs.
type apiCompanyDocsProblem struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// apiCompanyDocsItem is a folder of the company docs' navigation.
type apiCompanyDocsItem struct {
	Path    string               `json:"path"`
	Name    string               `json:"name"`
	Title   string               `json:"title"`
	HasPage bool                 `json:"has_page"`
	Items   []apiCompanyDocsItem `json:"items"`
}

// apiCompanyDocsLink is a folder, as a link shows it.
type apiCompanyDocsLink struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	HasPage bool   `json:"has_page"`
}

// apiCompanyDocsPage is a page of the company docs, with its content as
// HTML, whose links go to the UI's paths of the company docs.
type apiCompanyDocsPage struct {
	Path        string                  `json:"path"`
	Title       string                  `json:"title"`
	Description string                  `json:"description"`
	HTML        string                  `json:"html"`
	Headings    []apiDocsHeading        `json:"headings"`
	Breadcrumbs []apiCompanyDocsLink    `json:"breadcrumbs"`
	Previous    *apiCompanyDocsLink     `json:"previous"`
	Next        *apiCompanyDocsLink     `json:"next"`
	File        string                  `json:"file"`
	Commit      string                  `json:"commit"`
	CommittedAt time.Time               `json:"committed_at"`
	ForgeURL    *string                 `json:"forge_url"`
	Problems    []apiCompanyDocsProblem `json:"problems"`
}

// apiCompanyDocs is a tree of company docs: its navigation, and its home
// page, if it has one.
type apiCompanyDocs struct {
	ProjectID   *string                 `json:"project_id"`
	Folder      string                  `json:"folder"`
	Commit      string                  `json:"commit"`
	CommittedAt time.Time               `json:"committed_at"`
	SyncedAt    time.Time               `json:"synced_at"`
	ForgeURL    *string                 `json:"forge_url"`
	Title       string                  `json:"title"`
	Items       []apiCompanyDocsItem    `json:"items"`
	Home        *apiCompanyDocsPage     `json:"home"`
	Problems    []apiCompanyDocsProblem `json:"problems"`
}

// apiCompanyDocsResult is a section of a page of the company docs that a
// search found: the platform's, or a project's.
type apiCompanyDocsResult struct {
	ProjectID   *string `json:"project_id"`
	ProjectName *string `json:"project_name"`
	Path        string  `json:"path"`
	Title       string  `json:"title"`
	HeadingID   string  `json:"heading_id"`
	Heading     string  `json:"heading"`
	Snippet     string  `json:"snippet"`
}

// companyDocsAPIPath returns the API's path of the company docs of the
// project with projectID, or of the platform's for "", with rest, a path
// in the docs, escaped segment by segment, unless it's "".
func companyDocsAPIPath(projectID, rest string) string {
	p := "/company-docs"
	if projectID != "" {
		p = "/projects/" + url.PathEscape(projectID) + p
	}
	if rest != "" {
		p += "/" + escapeSegments(rest)
	}
	return p
}

// escapeSegments escapes each segment of p for a URL's path.
func escapeSegments(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func (c *apiClient) companyDocs(projectID string) (apiCompanyDocs, error) {
	var t apiCompanyDocs
	err := c.call(http.MethodGet, companyDocsAPIPath(projectID, ""), nil, &t)
	return t, err
}

// companyDocsItem returns the page of the company docs at p, or the image,
// with its headers, when p is an image's path.
func (c *apiClient) companyDocsItem(projectID, p string) (*apiCompanyDocsPage, []byte, http.Header, error) {
	path := companyDocsAPIPath(projectID, p)
	b, header, err := c.raw(path, "application/json")
	if err != nil {
		return nil, nil, nil, err
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return nil, b, header, nil
	}
	var page apiCompanyDocsPage
	if err := json.Unmarshal(b, &page); err != nil {
		return nil, nil, nil, fmt.Errorf("web: can't decode the answer of GET %s: %w", path, err)
	}
	return &page, nil, nil, nil
}

func (c *apiClient) companyDocsSearch(q string) ([]apiCompanyDocsResult, error) {
	var page apiPage[apiCompanyDocsResult]
	query := url.Values{"q": {q}, "limit": {fmt.Sprint(companySearchLimit)}}
	err := c.call(http.MethodGet, companyDocsAPIPath("", "search")+"?"+query.Encode(), nil, &page)
	return page.Items, err
}

// companyDocsView is what a page of the company docs shows: the tree, for
// its navigation, and the page, or a search, or that there are none.
type companyDocsView struct {
	// project is the project whose docs these are, or nil for the
	// platform's.
	project *apiProject
	// tree is the docs, or nil when there are none, as no binding reads
	// them.
	tree *apiCompanyDocs
	// path is the page's path in the docs, "" for the home page.
	path string
	// page is the page, or nil on the search page, and on the home page of
	// docs without a README.md at their top, or of none.
	page *apiCompanyDocsPage
	// html is the page's content, with the UI's icons and copy buttons.
	html string
	// search is the search page's, or nil.
	search *companySearchView
	// missing is a page that the docs lack: the 404 page.
	missing bool
	// canBind is a viewer who may bind a folder to the docs: an admin for
	// the platform's, or a holder of git_bindings.manage for a project's.
	canBind bool
}

// companySearchView is a search of the company docs: its words, and what
// it found.
type companySearchView struct {
	q       string
	results []apiCompanyDocsResult
}

// base returns the path of the docs' home page.
func (v companyDocsView) base() string {
	if v.project != nil {
		return projectDocsPath(v.project.ID, "")
	}
	return companyDocsPath
}

// pagePath returns the path of the docs' page at p.
func (v companyDocsView) pagePath(p string) string {
	if p == "" {
		return v.base()
	}
	return v.base() + escapeSegments(p)
}

// searchPath returns the path of a search of the docs: the platform's
// search page, or a project's docs' home page with the words, since a
// project's docs may have a page named search.
func (v companyDocsView) searchPath() string {
	if v.project != nil {
		return v.base()
	}
	return companyDocsPath + companySearchSlug
}

// title is the docs' title, as their navigation shows it.
func (v companyDocsView) title() string {
	switch {
	case v.tree != nil && v.tree.Title != "":
		return v.tree.Title
	case v.project != nil:
		return v.project.Name + " docs"
	}
	return "Company docs"
}

// source says where the docs come from: their folder, at the commit that
// the last sync read.
func (v companyDocsView) source() string {
	if v.tree == nil {
		return ""
	}
	return v.tree.Folder + " at " + shortCommit(v.tree.Commit)
}

// current reports whether the item at p is the page that's read.
func (v companyDocsView) current(p string) bool {
	return v.page != nil && p == v.path
}

// opens reports whether the item at p holds the page that's read, or is
// it, so that the navigation shows its children.
func (v companyDocsView) opens(p string) bool {
	return v.page != nil && (v.path == p || strings.HasPrefix(v.path, p+"/"))
}

// toc returns the page's ## and ### headings, which "On this page" lists.
func (v companyDocsView) toc() []apiDocsHeading {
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

// sections returns the page's ## headings, which the navigation lists
// below the page's link.
func (v companyDocsView) sections() []apiDocsHeading {
	var out []apiDocsHeading
	for _, h := range v.toc() {
		if h.Level == 2 {
			out = append(out, h)
		}
	}
	return out
}

// problems returns what the page shows of the docs' problems: the home
// page, every page's, and the others their own.
func (v companyDocsView) problems() []apiCompanyDocsProblem {
	if v.page == nil {
		return nil
	}
	if v.path == "" && v.tree != nil {
		return v.tree.Problems
	}
	return v.page.Problems
}

// problemPlace says where a problem is: its file, and its line, if it has
// one.
func problemPlace(p apiCompanyDocsProblem) string {
	if p.Line > 0 {
		return fmt.Sprintf("%s, line %d", p.Path, p.Line)
	}
	return p.Path
}

// resultPath returns the path of a search result's section: in the
// platform's docs, or in its project's.
func (v companyDocsView) resultPath(res apiCompanyDocsResult) string {
	p := companyDocsView{}.pagePath(res.Path)
	if res.ProjectID != nil {
		p = projectDocsPath(*res.ProjectID, res.Path)
	}
	if res.HeadingID != "" {
		p += "#" + res.HeadingID
	}
	return p
}

// companyResultLabel returns a search result's link's text: its project's
// name, for a project's page, its page's title, and its heading.
func companyResultLabel(res apiCompanyDocsResult) string {
	label := resultLabel(apiDocsResult{Title: res.Title, Heading: res.Heading})
	if res.ProjectName != nil {
		label = *res.ProjectName + " › " + label
	}
	return label
}

// projectDocsPath returns the path of the page at p of the docs of the
// project with id: its home page for "".
func projectDocsPath(id, p string) string {
	base := projectPath(id) + "/docs/"
	if p == "" {
		return base
	}
	return base + escapeSegments(p)
}

// rememberDocs keeps which docs a signed-in user reads, company or myLab,
// "", for /docs, unless r's cookie has it already.
func (s *server) rememberDocs(w http.ResponseWriter, r *http.Request, choice string) {
	had := ""
	if c, err := r.Cookie(docsChoiceCookie); err == nil {
		had = c.Value
	}
	switch {
	case had == choice:
	case choice == "":
		http.SetCookie(w, s.plainCookie(docsChoiceCookie, "", -1))
	default:
		http.SetCookie(w, s.plainCookie(docsChoiceCookie, choice, docsChoiceMaxAge))
	}
}

// plainCookie is s.cookie, without the __Host- prefix that it doesn't
// need: as the theme's, the cookie holds a preference, not a secret.
func (s *server) plainCookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows MYLAB_PUBLIC_URL, which only development may make plain HTTP.
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   s.cfg.SecureCookies,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// companyDocsSlug is the name below /docs of the platform's company docs,
// which no version of myLab's docs can have.
const companyDocsSlug = "company"

// docsRoute returns h, the handler of a route of myLab's docs, below
// /docs/{version}/, which hands the company docs' paths, whose {version}
// is company, to theirs: a pattern of their own would clash with myLab's
// docs' search and files in ServeMux.
func (s *server) docsRoute(h http.HandlerFunc) http.HandlerFunc {
	company := s.signedIn(s.companyDocsRoute)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("version") == companyDocsSlug {
			company(w, r)
			return
		}
		h(w, r)
	}
}

// companyDocsRoute serves the platform's company docs, for every signed-in
// user: GET /docs/company/search, their search, and GET
// /docs/company/{path...}, a page, or an image, or the home page for an
// empty path.
func (s *server) companyDocsRoute(w http.ResponseWriter, r *http.Request, v *viewer) {
	p := strings.TrimPrefix(r.URL.Path, companyDocsPath)
	if p == companySearchSlug {
		s.companyDocsSearch(w, r, v, companyDocsView{canBind: v.perms.can("git_repositories.manage")})
		return
	}
	s.serveCompanyDocs(w, r, v, nil, p)
}

// companySearchSlug is the path of the platform's company docs' search,
// which their top folder can't have as a page (DOC-03).
const companySearchSlug = "search"

// projectDocsIndex serves GET /projects/{id}/docs, which goes to the
// project's docs' home page.
func (s *server) projectDocsIndex(w http.ResponseWriter, r *http.Request, _ *viewer, proj apiProject) {
	http.Redirect(w, r, projectDocsPath(proj.ID, ""), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
}

// projectDocsPage serves GET /projects/{id}/docs/{path...}: a page of the
// project's company docs, or an image, for its members; its home page,
// for an empty path, with ?q= a search of them.
func (s *server) projectDocsPage(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	s.serveCompanyDocs(w, r, v, &proj, r.PathValue("path"))
}

// serveCompanyDocs serves the page of the company docs at p, of proj, or
// of the platform's for nil: an image as the API answers it, the home page
// for "", a search for the home page with ?q= of a project's docs, and the
// 404 page of a page that they lack.
func (s *server) serveCompanyDocs(w http.ResponseWriter, r *http.Request, v *viewer, proj *apiProject, p string) {
	projectID := ""
	cv := companyDocsView{project: proj, path: p}
	if proj != nil {
		projectID = proj.ID
		cv.canBind = v.perms.canInProject("git_bindings.manage")
	} else {
		cv.canBind = v.perms.can("git_repositories.manage")
	}
	if p != "" && !validDocsPath(p) {
		s.notFound(w, r, v)
		return
	}
	if proj != nil && p == "" && r.URL.Query().Has("q") {
		s.companyDocsSearch(w, r, v, cv)
		return
	}
	var page *apiCompanyDocsPage
	if p != "" {
		var img []byte
		var header http.Header
		var err error
		page, img, header, err = v.api.companyDocsItem(projectID, p)
		switch {
		case img != nil:
			serveCompanyImage(w, img, header)
			return
		case hasCode(err, "company_docs_page_not_found"), hasCode(err, "company_docs_not_found"):
			cv.missing = true
		case err != nil:
			s.failPage(w, r, v, err)
			return
		}
	}
	tree, err := v.api.companyDocs(projectID)
	switch {
	case err == nil:
		cv.tree = &tree
		if p == "" {
			page = tree.Home
		}
	case hasCode(err, "company_docs_not_found"):
	default:
		s.failPage(w, r, v, err)
		return
	}
	status := http.StatusOK
	title := cv.title()
	if cv.missing {
		status, title = http.StatusNotFound, "Page not found"
	} else if page != nil {
		cv.page = page
		if cv.html, err = decorateDocs(r.Context(), page.HTML); err != nil {
			s.failPage(w, r, v, err)
			return
		}
		title = page.Title
	}
	s.renderCompanyDocs(w, r, v, cv, status, title)
}

// renderCompanyDocs renders cv, titled title: the platform's in the docs'
// layout, and a project's in the project's.
func (s *server) renderCompanyDocs(w http.ResponseWriter, r *http.Request, v *viewer, cv companyDocsView, status int, title string) {
	if cv.project != nil {
		s.render(w, r, status, projectDocsView(s.newPage(r, v, title+" · Docs"), cv))
		return
	}
	s.rememberDocs(w, r, docsChoiceCompany)
	pg := s.newPage(r, v, title+" · Company docs")
	pg.docs = true
	s.render(w, r, status, companyDocsPageView(pg, cv))
}

// serveCompanyImage answers an image of the company docs as the API
// answered it, with its type and its Content-Security-Policy, which
// sandboxes it, and no cache, since the docs are private.
func serveCompanyImage(w http.ResponseWriter, img []byte, header http.Header) {
	h := w.Header()
	for _, name := range []string{"Content-Type", "Content-Security-Policy"} {
		if value := header.Get(name); value != "" {
			h.Set(name, value)
		}
	}
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(img) //nolint:gosec // G705: an image of the docs, with its type and a CSP that sandboxes it.
}

// companyDocsSearch answers a search of cv's docs: of a project's, the
// sections of its own pages.
func (s *server) companyDocsSearch(w http.ResponseWriter, r *http.Request, v *viewer, cv companyDocsView) {
	projectID := ""
	if cv.project != nil {
		projectID = cv.project.ID
	}
	tree, err := v.api.companyDocs(projectID)
	switch {
	case err == nil:
		cv.tree = &tree
	case hasCode(err, "company_docs_not_found"):
	default:
		s.failPage(w, r, v, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		q = q[:200]
	}
	cv.search = &companySearchView{q: q}
	if q != "" {
		results, err := v.api.companyDocsSearch(q)
		if err != nil {
			s.failPage(w, r, v, err)
			return
		}
		if cv.project != nil {
			results = slices.DeleteFunc(results, func(res apiCompanyDocsResult) bool {
				return res.ProjectID == nil || *res.ProjectID != projectID
			})
		}
		cv.search.results = results
	}
	title := "Search"
	if q != "" {
		title = q + " · Search"
	}
	s.renderCompanyDocs(w, r, v, cv, http.StatusOK, title)
}
