package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	docssite "github.com/analitika-tech/mylab/docs/site"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
)

// docsBrowser returns a browser that isn't signed in.
func docsBrowser(t *testing.T, api *fakeAPI) *browser {
	t.Helper()
	return newBrowser(t, Config{PublicURL: fakePublicURL + "/"}, api, nil)
}

// inlineScript finds a script element without a src: the
// Content-Security-Policy refuses those.
var inlineScript = regexp.MustCompile(`<script(?:\s+type="[^"]*")?>`)

// checkDocsPage checks a page in the docs' layout: the left column, with
// the title, the version that's read, search and the switcher, and no
// inline script.
func checkDocsPage(t *testing.T, name string, rec *httptest.ResponseRecorder, slug, version string) {
	t.Helper()
	checkHTML(t, name, rec,
		`<aside class="docs-sidebar max-lg:hidden print:hidden" aria-label="Docs">`,
		`<a href="/docs/`+slug+`/" class="block text-heading-compact-01 text-fg hover:underline">myLab docs</a>`,
		`<form method="get" action="/docs/`+slug+`/search" role="search" class="px-4">`,
		`<input id="docs:search-side" name="q" type="search" class="field" placeholder="Search docs"`,
		`<details class="docs-menu panel mb-8 lg:hidden print:hidden"><summary>Menu`,
		`<span class="min-w-0 flex-1 truncate">v: `+version+`</span>`,
		`>`+fakeVersion+` · this instance</a>`,
		`>0.1.4</a>`,
		`<footer class="text-label-01 text-muted">myLab 1.4.0 · dad3eb8 · 2026-12-10 · `+
			`<a href="/docs/current/reference/licences" class="link">AGPL-3.0</a> · `+
			`<a href="`+fakeSource+`" class="link">Source code</a></footer>`,
	)
	// The docs' own footer has the source's link, so the page's doesn't.
	if n := strings.Count(rec.Body.String(), "<footer"); n != 1 {
		t.Errorf("%s: %d footers, want 1", name, n)
	}
	if inlineScript.MatchString(rec.Body.String()) {
		t.Errorf("%s: the page has an inline script", name)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != csp {
		t.Errorf("%s: CSP %q", name, got)
	}
}

// checkLocation checks that rec redirects to location with status.
func checkLocation(t *testing.T, name string, rec *httptest.ResponseRecorder, status int, location string) {
	t.Helper()
	if rec.Code != status || rec.Header().Get("Location") != location {
		t.Errorf("%s: %d to %q, want %d to %q", name, rec.Code, rec.Header().Get("Location"), status, location)
	}
}

// Without signing in, /docs opens the current version's index, in the
// docs' layout, with the header's Sign in, which comes back, and its
// navigation: sections as captions, pages and a page's children.
func TestDocsIndex(t *testing.T) {
	b := docsBrowser(t, newFakeAPI().withAdmin())
	checkLocation(t, "/docs", b.get("/docs"), http.StatusSeeOther, "/docs/current/")
	rec := b.get("/docs/current/")
	checkPage(t, "the index", rec, http.StatusOK, "Introduction", "What myLab is, and where to start.",
		"and runs myLab "+fakeVersion+".")
	checkDocsPage(t, "the index", rec, "current", fakeVersion)
	checkHTML(t, "the index", rec,
		`<title>Introduction · Docs · myLab</title>`,
		`<a href="/" class="shell-name">mylab</a>`,
		`<a href="/sign-in?next=%2Fdocs%2Fcurrent%2F" class="shell-action">Sign in</a>`,
		`<p class="docs-caption px-4">Getting started</p>`,
		`<a href="/docs/current/" class="docs-link pl-8" aria-current="page">Introduction</a>`,
		`<a href="/docs/current/guides/playbooks" class="docs-link pl-8">Playbooks</a>`,
		`<a href="/docs/current/guides/platform-playbooks" class="docs-link pl-12">Platform playbooks</a>`,
		`<a href="/docs/current/guides/deploy-a-stack#deploy">deploy a stack</a>`,
		`This instance is at <a href="`+fakePublicURL+`">`+fakePublicURL+`</a>`,
	)
	if strings.Contains(rec.Body.String(), "Sign out") || strings.Contains(rec.Body.String(), `class="sidenav"`) {
		t.Error("the docs have the app's side navigation, or Sign out")
	}
	// Both themes.
	b.cookies[themeCookie] = "dark"
	checkHTML(t, "dark", b.get("/docs/current/"), `<html lang="en" data-theme="dark">`)
}

// Each level of the navigation is indented further than the one above it:
// the served docs' five, from a section's title to the headings of a page
// at the deepest, by 16px, and the company docs' deeper folders by 8px, until
// half of the column is left.
func TestDocsIndent(t *testing.T) {
	for depth, want := range []string{
		"pl-4", "pl-8", "pl-12", "pl-16", "pl-20",
		"pl-22", "pl-24", "pl-26", "pl-28", "pl-30", "pl-32", "pl-34", "pl-36", "pl-36",
	} {
		if got := docsIndent(depth); got != want {
			t.Errorf("docsIndent(%d) = %q, want %q", depth, got, want)
		}
	}
}

// A page has its breadcrumbs, Previous and Next, its headings on the right
// and in the left column, below its link, each a link to itself, its
// notices with their icons, its code blocks with their copy buttons, its
// image, and its tabs, with their script.
func TestDocsPage(t *testing.T) {
	b := docsBrowser(t, newFakeAPI().withAdmin())
	rec := b.get("/docs/current/guides/platform-playbooks")
	checkPage(t, "a child", rec, http.StatusOK, "Platform playbooks")
	checkDocsPage(t, "a child", rec, "current", fakeVersion)
	checkHTML(t, "a child", rec,
		`<li><a href="/docs/current/" class="link">Docs</a></li><li aria-hidden="true">›</li><li>Guides</li><li aria-hidden="true">›</li>`+
			`<li><a href="/docs/current/guides/playbooks" class="link">Playbooks</a></li><li aria-hidden="true">›</li>`+
			`<li aria-current="page" class="text-fg">Platform playbooks</li>`,
		`<a href="/docs/current/guides/playbooks" rel="prev" class="docs-pager">`,
		`<a href="/docs/current/reference/notices" rel="next" class="docs-pager sm:items-end sm:text-right">`,
		`<a href="/docs/current/guides/platform-playbooks" class="docs-link pl-12" aria-current="page">Platform playbooks</a> <ul><li><a href="#who-sees-them" class="docs-link text-muted pl-16">Who sees them</a></li></ul>`,
		`<aside class="docs-toc max-xl:hidden print:hidden" aria-label="On this page">`,
		`<a href="#who-sees-them" class="link block text-body-compact-01">Who sees them</a>`,
		`<h2 id="who-sees-them">Who sees them<a href="#who-sees-them" class="doc-anchor" aria-label="Permalink: Who sees them">#</a></h2>`,
		`<a href="/docs/current/guides/platform-playbooks?view=source" class="link text-body-compact-01 print:hidden">View source</a>`,
	)
	deploy := b.get("/docs/current/guides/deploy-a-stack")
	checkHTML(t, "deploy", deploy,
		`<img src="/docs/current/files/images/deploy-flow.svg" alt="The flow of a deploy">`,
		`<copy-button for="code:1" class="flex flex-wrap items-center gap-x-2" hidden><button type="button" class="btn btn-ghost btn-sm gap-2">Copy<span class="sr-only"> the code</span>`,
		`<script type="module" src="`+staticPath("copy-button.js")+`"></script>`,
		`<a href="#write-the-stack" class="link block text-body-compact-01">Write the stack</a>`,
		`<details class="docs-menu panel xl:hidden print:hidden"><summary>On this page`,
	)
	playbooks := b.get("/docs/current/guides/playbooks")
	checkHTML(t, "tabs", playbooks,
		`<script type="module" src="`+staticPath("doc-tabs.js")+`"></script>`,
		`<doc-tabs class="doc-tabs"><div role="tablist" class="doc-tablist" aria-label="Add it to the project" hidden>`,
		`<div id="tab:1:cli" class="doc-tab" data-tab="cli"><p class="doc-tab-label">labctl</p>`,
		`<copy-button for="code:2" class="flex flex-wrap items-center gap-x-2" hidden>`,
	)
	notices := b.get("/docs/current/reference/notices")
	if body := notices.Body.String(); strings.Contains(body, "data-icon") || strings.Count(body, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32" class="text-`) < 3 {
		t.Errorf("the notices' icons aren't in place:\n%s", body)
	}
	if strings.Contains(notices.Body.String(), `rel="next"`) {
		t.Error("the last page has Next")
	}
}

// A code block's copy button copies the command, with this instance's URL.
func TestDocsCopyCommand(t *testing.T) {
	rec := docsBrowser(t, newFakeAPI()).get("/docs/current/getting-started/install")
	m := regexp.MustCompile(`(?s)<pre id="code:1" tabindex="0"><code[^>]*>(.*?)</code></pre>`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no code block:\n%s", rec.Body.String())
	}
	text := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], "")
	if !strings.HasPrefix(text, "curl -fsSL "+fakePublicURL+"/api/v1/cli/downloads/linux/amd64 -o labctl\n") {
		t.Errorf("the code block's text = %q", text)
	}
	checkHTML(t, "install", rec, `<copy-button for="code:1" class=`, `<copy-button for="code:2" class=`)
}

// ?view=source shows the page's Markdown, with the instance's values, and
// its copy button; a link copied from GitHub, with .md, goes to the page.
func TestDocsSource(t *testing.T) {
	b := docsBrowser(t, newFakeAPI())
	rec := b.get("/docs/current/getting-started/install?view=source")
	checkPage(t, "the source", rec, http.StatusOK, "Install labctl")
	checkHTML(t, "the source", rec,
		`<copy-button for="docs:markdown" exact`,
		`<a href="/docs/current/getting-started/install" class="link text-body-compact-01 print:hidden">View page</a>`,
	)
	if got := preOf(t, rec, "docs:markdown"); !strings.HasPrefix(got, "# Install labctl\n") || !strings.Contains(got, fakePublicURL+"/api/v1/cli") {
		t.Errorf("the Markdown = %q", got)
	}
	checkLocation(t, ".md", b.get("/docs/current/guides/playbooks.md"), http.StatusMovedPermanently, "/docs/current/guides/playbooks")
	checkLocation(t, ".md with a query", b.get("/docs/0.1/index.md?view=source"), http.StatusMovedPermanently, "/docs/0.1/?view=source")
}

// Another version's page has the notice, with a link to the page in the
// current version, and the switcher goes to the same page in each version;
// a page that the version lacks is the docs' 404 page.
func TestDocsVersions(t *testing.T) {
	b := docsBrowser(t, newFakeAPI())
	rec := b.get("/docs/0.1/guides/deploy-a-stack")
	checkPage(t, "0.1", rec, http.StatusOK, "Deploy a stack")
	checkDocsPage(t, "0.1", rec, "0.1", "0.1.4")
	checkHTML(t, "0.1", rec,
		"You're reading the docs of 0.1.4. This instance runs "+fakeVersion+".",
		`<a href="/docs/current/guides/deploy-a-stack" class="link">Read this page in `+fakeVersion+`</a>`,
		`<a href="/docs/current/guides/deploy-a-stack" class="docs-link pl-8">`+fakeVersion+` · this instance</a>`,
		`<a href="/docs/0.1/guides/deploy-a-stack" class="docs-link pl-8" aria-current="true">0.1.4</a>`,
		`<a href="/docs/0.1/getting-started/install#on-linux">`,
	)
	if strings.Contains(b.get("/docs/current/guides/deploy-a-stack").Body.String(), "You're reading the docs of") {
		t.Error("the current version has the notice")
	}
	missing := b.get("/docs/0.1/guides/platform-playbooks")
	checkPage(t, "a page that 0.1 lacks", missing, http.StatusNotFound, "Page not found", "The docs of 0.1.4 have no page at this address.")
	checkDocsPage(t, "a page that 0.1 lacks", missing, "0.1", "0.1.4")
	checkHTML(t, "a page that 0.1 lacks", missing,
		`<a href="/docs/0.1/" class="link">Go to the first page of the docs of 0.1.4</a>`,
		`<a href="/docs/0.1/search?q=Platform+playbooks" class="link">Search them for “Platform playbooks”</a>`,
		`<a href="/docs/current/guides/platform-playbooks" class="docs-link pl-8">`+fakeVersion+` · this instance</a>`,
	)
	unknown := b.get("/docs/9.9/")
	checkPage(t, "an unknown version", unknown, http.StatusNotFound, "Docs not found", `This instance has no docs of “9.9”.`)
	checkHTML(t, "an unknown version", unknown, `<a href="/docs/0.1/" class="link">0.1.4</a>`)
	for _, path := range []string{"/docs/current/a/%2E%2E/b", "/docs/current/a//b"} {
		if rec := b.get(path); rec.Code == http.StatusOK {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
}

// A development build's index says that its docs can describe what no
// release has yet.
func TestDocsDevBuild(t *testing.T) {
	if !sitedocs.IsDev("0.0.0-dev") {
		t.Fatal("0.0.0-dev isn't a dev build")
	}
	v := docsView{version: apiDocsVersion{Slug: "current", Version: "0.2.0-dev.3", Current: true, Dev: true}, path: "index"}
	var b strings.Builder
	if err := docsVersionNotice(v).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "These docs describe a development build, 0.2.0-dev.3, which can have changes that no release has yet.") {
		t.Errorf("the notice = %s", b.String())
	}
	if versionLabel(v.version) != "0.2.0-dev.3 · this instance, dev build" || versionLabel(apiDocsVersion{Version: "0.1.0-dev.2", Dev: true}) != "0.1.0-dev.2 · dev build" {
		t.Error("the switcher's labels")
	}
}

// Search lists the sections that match, each a link to its heading, with
// its marked snippet; without words, or without results, it says so and
// keeps the field.
func TestDocsSearch(t *testing.T) {
	api := newFakeAPI()
	b := docsBrowser(t, api)
	rec := b.get("/docs/current/search?q=deplo")
	checkPage(t, "a search", rec, http.StatusOK, "Search")
	checkDocsPage(t, "a search", rec, "current", fakeVersion)
	checkHTML(t, "a search", rec,
		`<a href="/docs/current/guides/deploy-a-stack#deploy" class="link text-heading-compact-01">Deploy a stack › Deploy</a>`,
		`<mark>Deploying</mark> a stack starts a <mark>deployment</mark>`,
		`<input id="docs:search-page" name="q" type="search" value="deplo" class="field">`,
		`<input id="docs:search-side" name="q" type="search" class="field" placeholder="Search docs" value="deplo">`,
		`<a href="/docs/0.1/search?q=deplo" class="docs-link pl-8">0.1.4</a>`,
	)
	checkPage(t, "no words", b.get("/docs/current/search"), http.StatusOK, "Type the words to find in the docs of "+fakeVersion+".")
	checkPage(t, "no results", b.get("/docs/0.1/search?q=platform"), http.StatusOK, "Nothing in the docs of 0.1.4 matches “platform”.")
	api.docsCode = "rate_limited"
	rec = b.get("/docs/current/search?q=deplo")
	checkPage(t, "rate limited", rec, http.StatusTooManyRequests, "Too many requests")
	if rec.Header().Get("Retry-After") != "42" {
		t.Errorf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	api.docsCode = "internal_error"
	checkPage(t, "the API fails", b.get("/docs/current/"), http.StatusInternalServerError, "Something went wrong")
}

// An image comes with its type, its ETag, which gets a 304, and the
// Content-Security-Policy that sandboxes it.
func TestDocsFile(t *testing.T) {
	b := docsBrowser(t, newFakeAPI())
	rec := b.get("/docs/current/files/images/deploy-flow.svg")
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" || etag == "" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") || !strings.HasPrefix(rec.Body.String(), "<svg") {
		t.Errorf("the image = %d %v", rec.Code, rec.Header())
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/docs/current/files/images/deploy-flow.svg", nil)
	req.Header.Set("If-None-Match", etag)
	if rec := b.do(req); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("with a current copy = %d", rec.Code)
	}
	if rec := b.get("/docs/current/files/images/none.png"); rec.Code != http.StatusNotFound {
		t.Errorf("a missing image = %d", rec.Code)
	}
}

// A signed-in user reads the docs with the app's header, and the platform's
// side navigation links to them after Command line. The pages of a browser
// that isn't signed in, such as sign-in, link to them in the header.
func TestDocsLinks(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	b := cliBrowser(t, api)
	rec := b.get("/docs/current/")
	checkPage(t, "signed in", rec, http.StatusOK, memberName, "Sign out")
	if strings.Contains(rec.Body.String(), ">Sign in</a>") {
		t.Error("a signed-in user has Sign in")
	}
	cli := b.get("/cli").Body.String()
	if i, j := strings.Index(cli, ">Command line"), strings.Index(cli, `<a href="/docs" class="sidenav-link">`); i < 0 || j < i {
		t.Errorf("the side navigation's Docs isn't after Command line")
	}
	for _, path := range []string{"/sign-in", "/accept-invite"} {
		checkHTML(t, path, docsBrowser(t, api).get(path), `<a href="/docs" class="shell-action">Docs</a>`)
	}
	checkHTML(t, "setup", docsBrowser(t, newFakeAPI()).get("/setup"), `<a href="/docs" class="shell-action">Docs</a>`)
}

// docsLinkCall finds the pages that the app's pages link to with docsLink.
var docsLinkCall = regexp.MustCompile(`docsLink\("([^"]*)"`)

// Every page of the docs that a page of the app links to (docsLink), and
// its heading, is in the docs that the master embeds.
func TestDocsLinkTargets(t *testing.T) {
	if m := docsLinkCall.FindStringSubmatch(`@docsLink("guides/x#y", "About")`); m == nil || m[1] != "guides/x#y" {
		t.Fatalf("the pattern finds %v", m)
	}
	lib := sitedocs.NewLibrary(slog.New(slog.DiscardHandler), sitedocs.Values{}, sitedocs.Source{Slug: sitedocs.CurrentSlug, FS: docssite.FS})
	defer func() { _ = lib.Close() }()
	v, ok := lib.Get(sitedocs.CurrentSlug)
	if !ok {
		t.Fatal("the embedded docs don't load")
	}
	files, err := filepath.Glob("*.templ")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // G304: the package's own templates.
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range docsLinkCall.FindAllStringSubmatch(string(b), -1) {
			if f == "components.templ" && m[1] == "" {
				continue
			}
			p, id, _ := strings.Cut(m[1], "#")
			page, ok := v.Page(p)
			if !ok {
				t.Errorf("%s links to the docs' %s, which has no such page", f, m[1])
				continue
			}
			found := id == ""
			for _, h := range page.Headings {
				found = found || h.ID == id
			}
			if !found {
				t.Errorf("%s links to the docs' %s, whose page has no heading #%s", f, m[1], id)
			}
		}
	}
}

// Icons that the UI doesn't have are left out, and the copy buttons are
// the UI's.
func TestDecorateDocs(t *testing.T) {
	got, err := decorateDocs(t.Context(), `<span data-icon="no-such-icon" class="x"></span><copy-button for="code:7"></copy-button>`)
	if err != nil || strings.Contains(got, "no-such-icon") || !strings.Contains(got, `<copy-button for="code:7" class="flex flex-wrap items-center gap-x-2" hidden>`) {
		t.Errorf("decorateDocs = %q, %v", got, err)
	}
	if got := snippetHTML(`a &lt;b&gt; <mark>c</mark> <script>`); got != `a &lt;b&gt; <mark>c</mark> &lt;script&gt;` {
		t.Errorf("snippetHTML = %q", got)
	}
}
