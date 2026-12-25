package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// fakePNG is an image of the company docs: the fake serves it by its
// extension, as the API does.
const fakePNG = "\x89PNG\r\n\x1a\nfake image"

// withCompanyDocs gives api the platform's company docs: the home page,
// decisions with a page below it, site without a page, whose master has
// one with an image and a broken link, and a file that isn't a page.
func withCompanyDocs(api *fakeAPI) {
	api.setCompanyDocs("", "docs/", map[string]string{
		"README.md":                   "# Example Co\n\nWelcome. Read the [decisions](decisions/).\n\n## Start here\n\nThe <servers> are listed below.\n",
		"decisions/README.md":         "# Decisions\n\n## Why\n\nWe record why.\n\n## How\n\nAs folders.\n",
		"decisions/notes.md":          "# Notes\n\nzanzibar is not a page.\n",
		"decisions/forgejo/README.md": "---\ntitle: Forgejo over SSH\n---\n\nForgejo listens on 2222.\n",
		"site/master/README.md":       "# The master\n\n![The network](network.png)\n\nSee [the missing](missing/).\n",
		"site/master/network.png":     fakePNG,
	})
}

func TestCompanyDocs(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withCompanyDocs(api)
	m := signedInAs(t, api, memberEmail)

	// Without a session, the company docs go to sign in.
	checkRedirect(t, "GET the company docs, signed out", newBrowser(t, Config{}, api, nil).get("/docs/company/"),
		"/sign-in?next="+url.QueryEscape("/docs/company/"))

	// The home page: the docs' layout, with the switch, Company current,
	// the docs' title, folder and commit, the navigation, the page's
	// commit, age and forge link, and the docs' problems.
	rec := m.get("/docs/company/")
	checkPage(t, "the home page", rec, http.StatusOK, "Welcome.", "are listed below.")
	checkHTML(t, "the home page", rec,
		`<title>Example Co · Company docs · mylab</title>`,
		`<div role="group" aria-label="Docs" class="switch w-fit max-w-full overflow-x-auto"><a href="/docs/current/" class="px-2 sm:px-4">mylab</a><a href="/docs/company/" class="px-2 sm:px-4" aria-current="page">Company</a></div>`,
		`<a href="/docs/company/" class="block text-heading-compact-01 text-fg hover:underline wrap-anywhere">Example Co</a>`,
		`<p class="font-mono text-code-01 text-muted wrap-anywhere">docs/ at 3f2a9c1e0b7d</p>`,
		`<form method="get" action="/docs/company/search" role="search" class="px-4">`,
		`<a href="/docs/company/" class="docs-link pl-4" aria-current="page">Example Co</a>`,
		`<a href="#start-here" class="docs-link text-muted pl-8">Start here</a>`,
		`<a href="/docs/company/decisions" class="docs-link pl-4">Decisions</a>`,
		`<details class="docs-folder group"><summary class="pl-4"><span class="min-w-0 wrap-anywhere">site</span>`,
		`<a href="/docs/company/decisions">decisions</a>`,
		`In commit <span class="font-mono text-code-02">3f2a9c1e0b7d</span>`,
		`<a href="https://forgejo.example/acme/infra/src/commit/`+fakeGitCommit+`/docs/README.md" class="link print:hidden">View on the forge</a>`,
		`<b class="text-heading-compact-01">The docs have problems.</b>`,
		`<span class="font-mono text-code-02">docs/site/master/README.md, line 5</span>`,
		`<relative-time><time datetime="2026-03-12T09:26:00Z"`,
	)
	if strings.Contains(rec.Body.String(), "Notes") || strings.Contains(rec.Body.String(), `class="sidenav"`) {
		t.Error("the home page: a file that isn't a page, or the app's side navigation")
	}
	if c, ok := m.cookies[docsChoiceCookie]; !ok || c != docsChoiceCompany {
		t.Errorf("the home page: the docs cookie is %q, want company", c)
	}

	// A page: its breadcrumbs from the top, its folder's pages, which open
	// below it, its headings, and Previous and Next.
	rec = m.get("/docs/company/decisions")
	checkPage(t, "a page", rec, http.StatusOK, "We record why.")
	checkHTML(t, "a page", rec,
		`<title>Decisions · Company docs · mylab</title>`,
		`<li><a href="/docs/company/" class="link">Example Co</a></li><li aria-hidden="true">›</li><li aria-current="page" class="text-fg">Decisions</li>`,
		`<a href="/docs/company/decisions" class="docs-link pl-4" aria-current="page">Decisions</a>`,
		`<a href="#why" class="docs-link text-muted pl-8">Why</a>`,
		`<a href="/docs/company/decisions/forgejo" class="docs-link pl-8">Forgejo over SSH</a>`,
		`<aside class="docs-toc max-xl:hidden print:hidden" aria-label="On this page">`,
		`<a href="/docs/company/" rel="prev" class="docs-pager">`,
		`<a href="/docs/company/decisions/forgejo" rel="next" class="docs-pager sm:items-end sm:text-right">`,
	)
	if strings.Contains(rec.Body.String(), "The docs have problems.") {
		t.Error("a page without problems: the docs' problems, want the home page's only")
	}

	// A page below a folder without a page: the folder is open, the page's
	// problems show, and its image goes to its own path.
	rec = m.get("/docs/company/site/master")
	checkPage(t, "a page below a folder", rec, http.StatusOK, "The master")
	checkHTML(t, "a page below a folder", rec,
		`<details class="docs-folder group" open><summary class="pl-4"><span class="min-w-0 wrap-anywhere">site</span>`,
		`<a href="/docs/company/site/master" class="docs-link pl-8" aria-current="page">The master</a>`,
		`<li>site</li>`,
		`<b class="text-heading-compact-01">This page has problems.</b>`,
		`src="/docs/company/site/master/network.png"`,
	)
	img := m.get("/docs/company/site/master/network.png")
	if img.Code != http.StatusOK || img.Body.String() != fakePNG || img.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(img.Header().Get("Content-Security-Policy"), "sandbox") || img.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the image: %d %q, %v", img.Code, img.Body.String(), img.Header())
	}

	// A page that the docs lack.
	checkPage(t, "a missing page", m.get("/docs/company/decisions/nope"), http.StatusNotFound,
		"Page not found", "The docs have no page at this address")

	// mylab's docs have the switch too, with mylab current, and reading
	// them makes /docs open them again; a browser that isn't signed in
	// gets neither.
	checkRedirect(t, "/docs, after the company docs", m.get("/docs"), "/docs/company/")
	rec = m.get("/docs/current/")
	checkHTML(t, "mylab's docs, signed in", rec,
		`<a href="/docs/current/" class="px-2 sm:px-4" aria-current="page">mylab</a><a href="/docs/company/" class="px-2 sm:px-4">Company</a>`)
	if _, ok := m.cookies[docsChoiceCookie]; ok {
		t.Error("mylab's docs: the docs cookie stays, want it deleted")
	}
	checkRedirect(t, "/docs, after mylab's docs", m.get("/docs"), "/docs/current/")
	anon := docsBrowser(t, api)
	anon.cookies[docsChoiceCookie] = docsChoiceCompany
	checkRedirect(t, "/docs, signed out", anon.get("/docs"), "/docs/current/")
	if strings.Contains(anon.get("/docs/current/").Body.String(), `aria-label="Docs" class="switch`) {
		t.Error("mylab's docs, signed out: the switch, want none")
	}
}

func TestCompanyDocsSearch(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	withCompanyDocs(api)
	web := api.addProject("web", map[string][]string{memberEmail: {"viewer"}})
	secret := api.addProject("secret", map[string][]string{adminEmail: {"owner"}})
	api.setCompanyDocs(web.id, "projects/web/docs/", map[string]string{"README.md": "# Web\n\n## Forgejo\n\nThe web's forgejo runner.\n"})
	api.setCompanyDocs(secret.id, "projects/secret/docs/", map[string]string{"README.md": "# Secret\n\nThe secret forgejo.\n"})
	m := signedInAs(t, api, memberEmail)

	rec := m.get("/docs/company/search")
	checkPage(t, "the search without words", rec, http.StatusOK, "Type the words to find in the company docs")
	rec = m.get("/docs/company/search?q=forgejo")
	checkPage(t, "a search", rec, http.StatusOK, "listens on 2222.")
	checkHTML(t, "a search", rec,
		`<title>forgejo · Search · Company docs · mylab</title>`,
		`<a href="/docs/company/decisions/forgejo" class="link text-heading-compact-01 wrap-anywhere">Forgejo over SSH</a>`,
		`<a href="/projects/`+web.id+`/docs/#forgejo" class="link text-heading-compact-01 wrap-anywhere">web › Web › Forgejo</a>`,
		`<mark>forgejo</mark>`,
		`<input id="docs:search-side" name="q" type="search" class="field" placeholder="Search docs" value="forgejo">`,
	)
	if strings.Contains(rec.Body.String(), "secret") {
		t.Error("a search: another project's docs")
	}
	checkPage(t, "a search without results", m.get("/docs/company/search?q=zanzibar"), http.StatusOK,
		"Nothing in the docs matches “zanzibar”.")

	// A project's search is its home page's, with its own sections only.
	rec = m.get("/projects/" + web.id + "/docs/?q=forgejo")
	checkPage(t, "a project's search", rec, http.StatusOK, "web › Web › Forgejo")
	if strings.Contains(rec.Body.String(), "Forgejo over SSH") {
		t.Error("a project's search: the platform's docs")
	}
}

func TestCompanyDocsMissing(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}, memberEmail: {"viewer"}})

	// No binding reads the platform's docs: a member is told who binds
	// them, and an admin gets the link.
	checkPage(t, "no company docs, as a member", signedInAs(t, api, memberEmail).get("/docs/company/"), http.StatusOK,
		"There are no company docs yet.")
	admin := signedInAs(t, api, adminEmail)
	checkHTML(t, "no company docs, as an admin", admin.get("/docs/company/"),
		`<a href="/admin/git" class="link">Bind a repository's folder under Administration → Git</a>`)
	checkHTML(t, "no project docs, as an owner", admin.get("/projects/"+lab.id+"/docs/"),
		`<a href="/projects/`+lab.id+`/settings/git" class="link">Bind a folder in Settings → Git</a>`)
	rec := signedInAs(t, api, memberEmail).get("/projects/" + lab.id + "/docs/")
	checkPage(t, "no project docs, as a viewer", rec, http.StatusOK, "The project has no docs yet.")
	if strings.Contains(rec.Body.String(), "/settings/git") {
		t.Error("no project docs, as a viewer: the link to Settings → Git")
	}

	// A binding without docs/ has an empty tree; one without a README.md
	// at the top lists its pages.
	api.setCompanyDocs(lab.id, "projects/Lab/docs/", map[string]string{})
	checkPage(t, "an empty tree", admin.get("/projects/"+lab.id+"/docs/"), http.StatusOK, "has no pages yet")
	api.setCompanyDocs(lab.id, "projects/Lab/docs/", map[string]string{"runbooks/README.md": "# Runbooks\n"})
	checkHTML(t, "no home page", admin.get("/projects/"+lab.id+"/docs/"),
		`<a href="/projects/`+lab.id+`/docs/runbooks" class="link">Runbooks</a>`)
}

func TestProjectDocs(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}, memberEmail: {"viewer"}})
	other := api.addProject("Other", map[string][]string{adminEmail: {"owner"}})
	api.setCompanyDocs(lab.id, "projects/Lab/docs/", map[string]string{
		"README.md":                  "# Lab\n\nSee the [restore](runbooks/restore/).\n",
		"runbooks/restore/README.md": "# Restore\n\n## Steps\n\n![Flow](flow.png)\n",
		"runbooks/restore/flow.png":  fakePNG,
	})
	docs := "/projects/" + lab.id + "/docs/"
	m := signedInAs(t, api, memberEmail)

	checkRedirect(t, "GET the docs without a slash", m.get("/projects/"+lab.id+"/docs"), docs)

	// The project's pages, with its side navigation, whose Docs is
	// current, and the page in main's width, under Menu, which has the
	// docs' navigation and search at every width (UI-45): no panel beside
	// the page.
	rec := m.get(docs)
	checkPage(t, "the project's docs", rec, http.StatusOK, "See the")
	checkHTML(t, "the project's docs", rec,
		`<title>Lab · Docs · Lab · mylab</title>`,
		`<a href="`+docs+`" class="sidenav-link" aria-current="page">`,
		`<main class="w-full max-w-4xl min-w-0 p-8"><div class="space-y-12"><div class="space-y-8"><details class="docs-menu panel print:hidden"><summary>Menu`,
		`<a href="`+docs+`runbooks/restore">restore</a>`,
		`<details class="docs-folder group"><summary class="pl-4"><span class="min-w-0 wrap-anywhere">runbooks</span>`,
		`<form method="get" action="`+docs+`" role="search" class="px-4">`,
		`<input id="docs:search-menu"`,
	)
	if body := rec.Body.String(); strings.Contains(body, `aria-label="Docs" class="switch`) ||
		strings.Contains(body, `aria-label="Docs">`) || strings.Contains(body, `docs:search-side`) {
		t.Error("the project's docs: the switch of the platform's, or a panel of the docs' navigation beside the page")
	}
	if strings.Contains(rec.Body.String(), `aria-label="On this page"`) {
		t.Error("the project's docs: On this page, for a page without headings")
	}
	rec = m.get(docs + "runbooks/restore")
	checkPage(t, "a page of the project's docs", rec, http.StatusOK, "Restore")
	// "On this page" is a column at the right of main from xl up, and
	// folded above the content below.
	checkHTML(t, "a page of the project's docs", rec,
		`<a href="`+docs+`runbooks/restore" class="docs-link pl-8" aria-current="page">Restore</a>`,
		`<details class="docs-menu panel xl:hidden print:hidden"><summary>On this page`,
		`</main><aside class="docs-toc pr-8 max-xl:hidden print:hidden" aria-label="On this page"><p class="docs-caption mb-2">On this page</p>`,
		`<a href="#steps" class="link block text-body-compact-01">Steps</a>`,
		`src="`+docs+`runbooks/restore/flow.png"`,
		`<a href="`+docs+`" class="sidenav-link" aria-current="page">`,
	)
	if img := m.get(docs + "runbooks/restore/flow.png"); img.Code != http.StatusOK || img.Body.String() != fakePNG {
		t.Errorf("the project's image: %d", img.Code)
	}

	// A project that the user doesn't see is the 404 page, whatever its
	// docs.
	api.setCompanyDocs(other.id, "projects/Other/docs/", map[string]string{"README.md": "# Other\n\nHidden words.\n"})
	rec = m.get("/projects/" + other.id + "/docs/")
	checkPage(t, "another project's docs", rec, http.StatusNotFound)
	if strings.Contains(rec.Body.String(), "Hidden words") {
		t.Error("another project's docs: its words")
	}
}
