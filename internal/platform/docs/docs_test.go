package docs

import (
	"bytes"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

var testValues = Values{PublicURL: "https://lab.example.com/", Version: "0.3.1"}

// load loads the current fixtures.
func load(t *testing.T) *Bundle {
	t.Helper()
	b, err := Load(FixtureSources("0.3.1")[0].FS, Options{Slug: CurrentSlug, Values: testValues})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func page(t *testing.T, b *Bundle, p string) *Page {
	t.Helper()
	pg, ok := b.Page(p)
	if !ok {
		t.Fatalf("no page %s", p)
	}
	return pg
}

// The fixtures load: the navigation in nav.yaml's order, with a page's
// children, and each page's title, from its front matter or its # heading,
// breadcrumbs, neighbors and headings.
func TestFixtures(t *testing.T) {
	b := load(t)
	nav := b.Nav()
	if nav.Title != "myLab" || len(nav.Sections) != 3 || nav.Sections[1].Title != "Guides" {
		t.Fatalf("nav = %+v", nav)
	}
	playbooks := nav.Sections[1].Pages[1]
	if playbooks.Path != "guides/playbooks" || len(playbooks.Pages) != 1 || playbooks.Pages[0].Title != "Platform playbooks" {
		t.Errorf("the guides = %+v", nav.Sections[1].Pages)
	}
	want := []string{"index", "getting-started/install", "guides/deploy-a-stack", "guides/playbooks", "guides/platform-playbooks", "reference/notices"}
	if got := b.Pages(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("Pages() = %v", got)
	}
	index := page(t, b, "index")
	if index.Title != "Introduction" || index.Description != "What myLab is, and where to start." || index.Previous != nil ||
		index.Next == nil || index.Next.Path != "getting-started/install" {
		t.Errorf("index = %+v", index)
	}
	child := page(t, b, "guides/platform-playbooks")
	if len(child.Breadcrumbs) != 2 || child.Breadcrumbs[0] != (Link{Title: "Guides"}) ||
		child.Breadcrumbs[1] != (Link{Path: "guides/playbooks", Title: "Playbooks"}) {
		t.Errorf("the child's breadcrumbs = %+v", child.Breadcrumbs)
	}
	deploy := page(t, b, "guides/deploy-a-stack")
	if deploy.Title != "Deploy a stack" || strings.Contains(deploy.HTML, "<h1") {
		t.Errorf("deploy's title = %q; its HTML has its # heading: %v", deploy.Title, strings.Contains(deploy.HTML, "<h1"))
	}
	if len(deploy.Headings) != 4 || deploy.Headings[2] != (Heading{Level: 2, ID: "deploy", Text: "Deploy"}) {
		t.Errorf("deploy's headings = %+v", deploy.Headings)
	}
	for _, s := range []string{
		`<h2 id="deploy">Deploy<a href="#deploy" class="doc-anchor" aria-label="Permalink: Deploy">#</a></h2>`,
		`<a href="/docs/current/getting-started/install#on-linux">`,
		`<a href="#before-you-start">`,
		`<img src="/docs/current/files/images/deploy-flow.svg" alt="The flow of a deploy">`,
		`<div class="panel overflow-x-auto">`,
		`<pre id="code:1" tabindex="0"><code data-language="yaml"><span class="hl-tag">services</span>`,
		`<copy-button for="code:2"></copy-button>`,
		`<del>Polling</del>`,
	} {
		if !strings.Contains(deploy.HTML, s) {
			t.Errorf("deploy's HTML lacks %s:\n%s", s, deploy.HTML)
		}
	}
	notices := page(t, b, "reference/notices")
	for _, s := range []string{
		`<div class="notice notice-info doc-notice" role="note"><span data-icon="information--filled" class="text-info"></span><div><p class="doc-notice-title">Note</p>`,
		`<p class="doc-notice-title">Tip</p>`, `<p class="doc-notice-title">Important</p>`,
		`<div class="notice notice-warning doc-notice"`, `<div class="notice notice-error doc-notice"`,
		"<li>two</li>",
	} {
		if !strings.Contains(notices.HTML, s) {
			t.Errorf("the notices' HTML lacks %s:\n%s", s, notices.HTML)
		}
	}
	if strings.Contains(notices.HTML, "[!") || strings.Contains(notices.HTML, "blockquote") {
		t.Errorf("a notice kept its marker or its quote:\n%s", notices.HTML)
	}
	if f, ok := b.File("images/deploy-flow.svg"); !ok || f.ContentType != "image/svg+xml" || !bytes.HasPrefix(f.Data, []byte("<svg")) {
		t.Errorf("the image = %v %+v", ok, f.ContentType)
	}
}

// %%public_url%% and %%version%% are the instance's, in the HTML and in the
// Markdown, and the links between pages go to the slug's paths.
func TestValues(t *testing.T) {
	b, err := Load(FixtureSources("0.3.1")[0].FS, Options{Slug: "0.2", Values: testValues})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	install := page(t, b, "getting-started/install")
	for _, s := range []string{"https://lab.example.com/api/v1/cli/downloads/linux/amd64", "its own version, 0.3.1."} {
		if !strings.Contains(install.HTML, s) || !bytes.Contains(install.Markdown, []byte(s)) {
			t.Errorf("the page lacks %q:\nHTML %s\nMarkdown %s", s, install.HTML, install.Markdown)
		}
	}
	if strings.Contains(install.HTML+string(install.Markdown), "%%") {
		t.Errorf("a value wasn't filled in")
	}
	if !strings.Contains(install.HTML, `<a href="/docs/0.2/guides/deploy-a-stack">`) {
		t.Errorf("the link isn't the slug's:\n%s", install.HTML)
	}
	index := page(t, b, "index")
	if !bytes.HasPrefix(index.Markdown, []byte("---\ntitle: Introduction\n")) {
		t.Errorf("the Markdown lost its front matter:\n%s", index.Markdown)
	}
}

// bundle returns a bundle of files, with nav.yaml listing pages in a
// section, unless files has its own.
func bundle(files map[string]string, pages ...string) fs.FS {
	m := fstest.MapFS{}
	nav := "format: 1\ntitle: Test\nsections:\n  - title: Pages\n    pages:\n"
	for _, p := range pages {
		nav += "      - " + p + "\n"
	}
	m["nav.yaml"] = &fstest.MapFile{Data: []byte(nav)}
	for name, data := range files {
		m[name] = &fstest.MapFile{Data: []byte(data)}
	}
	return m
}

// Each problem fails the checks, with its file and line, along with any
// problem that it causes.
func TestChecks(t *testing.T) {
	const index = "# Home\n\nText.\n"
	tests := []struct {
		name  string
		fsys  fs.FS
		want  string
		wantN int
	}{
		{"a page missing from nav.yaml", bundle(map[string]string{"index.md": index, "lost.md": "# Lost\n"}, "index.md"),
			"lost.md: is missing from nav.yaml: every page is in the navigation", 1},
		{"an entry without a page", bundle(map[string]string{"index.md": index}, "index.md", "gone.md"),
			"nav.yaml:7: lists gone.md, which isn't a page of the docs", 1},
		{"a page listed twice", bundle(map[string]string{"index.md": index}, "index.md", "index.md"),
			"nav.yaml:7: lists index.md again: it's already on line 6", 1},
		{"a link to a missing page", bundle(map[string]string{"index.md": "# Home\n\nSee\n[it](missing.md).\n"}, "index.md"),
			"index.md:4: links to missing.md, which isn't a page of the docs", 1},
		{"a link to a missing heading", bundle(map[string]string{
			"index.md": index, "a.md": "# A\n\n## Here\n\n[x](index.md#nowhere) [y](#here) [z](#there)\n",
		}, "index.md", "a.md"), "a.md:5: links to index.md#nowhere, but index.md has no heading #nowhere", 2},
		{"raw HTML", bundle(map[string]string{"index.md": "# Home\n\nText <b>bold</b>.\n\n<div>\nblock\n</div>\n"}, "index.md"),
			"index.md:3: has raw HTML, which the docs don't render: use Markdown", 3},
		{"an unknown value", bundle(map[string]string{"index.md": "# Home\n\nAt %%public_url%%, %%secret%%.\n"}, "index.md"),
			"index.md:3: names %%secret%%, which isn't one of the instance's values: %%public_url%% and %%version%%", 1},
		{"an image outside images/", bundle(map[string]string{"index.md": "# Home\n\n![x](pic.png)\n", "pic.png": "png"}, "index.md"),
			"index.md:3: shows the image pic.png, which isn't an image in images/", 2},
		{"a missing image", bundle(map[string]string{"index.md": "# Home\n\n![x](images/none.png)\n"}, "index.md"),
			"index.md:3: shows the image images/none.png, which isn't an image in images/", 1},
		{"an image from the web", bundle(map[string]string{"index.md": "# Home\n\n![x](https://example.com/x.png)\n"}, "index.md"),
			"index.md:3: shows the image https://example.com/x.png, from outside the docs: images are in images/", 1},
		{"a javascript: link", bundle(map[string]string{"index.md": "# Home\n\n[x](javascript:alert(1))\n"}, "index.md"),
			"index.md:3: links to javascript:alert(1), which isn't an http, https or mailto address", 1},
		{"an unknown format", fstest.MapFS{"nav.yaml": {Data: []byte("format: 2\ntitle: T\n")}, "index.md": {Data: []byte(index)}},
			`nav.yaml:1: has format "2", which this renderer doesn't read: it reads format 1`, 1},
		{"no nav.yaml", fstest.MapFS{"index.md": {Data: []byte(index)}}, "nav.yaml: is missing: it lists the pages, in their order", 1},
		{"no index", bundle(map[string]string{"a.md": "# A\n"}, "a.md"), "index.md: is missing: it's the docs' first page, which /docs opens", 1},
		{"a reserved path", bundle(map[string]string{"index.md": index, "search.md": "# S\n"}, "index.md"),
			"search.md: can't be a page: the web UI's paths /docs/{version}/search and /docs/{version}/files/ take its path", 1},
		{"another kind of file", bundle(map[string]string{"index.md": index, "notes.txt": "x"}, "index.md"),
			"notes.txt: is neither a page (.md), an image of images/ (.png, .svg or .webp), nor nav.yaml", 1},
		{"an SVG with a script", bundle(map[string]string{"index.md": index, "images/x.svg": `<svg><script>alert(1)</script></svg>`}, "index.md"),
			"images/x.svg: is an SVG with a script, an event handler or a javascript: link, which images can't have", 1},
		{"a # heading below the top", bundle(map[string]string{"index.md": "# Home\n\n# Again\n"}, "index.md"),
			"index.md:3: has a # heading below its top: only the title is one, and sections are ## headings", 1},
		{"no title", bundle(map[string]string{"index.md": "Text.\n"}, "index.md"),
			"index.md:1: has no title: the front matter's title, or a # heading at its top", 1},
		{"an unknown front matter key", bundle(map[string]string{"index.md": "---\ntitle: Home\nauthor: me\n---\nText.\n"}, "index.md"),
			`index.md:3: has the front matter key "author", which isn't title or description`, 1},
		{"pages too deep", fstest.MapFS{
			"nav.yaml": {Data: []byte("format: 1\ntitle: T\nsections:\n  - title: S\n    pages:\n      - path: index.md\n        pages:\n" +
				"          - path: a.md\n            pages:\n              - path: b.md\n                pages:\n                  - c.md\n")},
			"index.md": {Data: []byte(index)}, "a.md": {Data: []byte("# A\n")}, "b.md": {Data: []byte("# B\n")}, "c.md": {Data: []byte("# C\n")},
		}, "nav.yaml:12: the pages of b.md are too deep: pages nest 3 levels at most", 2},
		{"a link outside the docs", bundle(map[string]string{"index.md": "# Home\n\n[x](../README.md)\n"}, "index.md"),
			"index.md:3: links to ../README.md, which is outside the docs", 1},
		{"a group of one tab", bundle(map[string]string{"index.md": "# Home\n\n#### [Web UI](#tab/ui)\n\nText.\n"}, "index.md"),
			`index.md:3: has a group of one tab, "Web UI": tabs come two or more to a group`, 1},
		{"two tabs with one id", bundle(map[string]string{"index.md": tabs("ui", "ui")}, "index.md"),
			"index.md:7: has a second tab #tab/ui in a group: each tab of a group has an id of its own", 1},
		{"an empty tab", bundle(map[string]string{"index.md": "# Home\n\n#### [A](#tab/a)\n#### [B](#tab/b)\n\nText.\n"}, "index.md"),
			`index.md:3: has a tab, "A", with nothing in it`, 1},
		{"a heading in a tab", bundle(map[string]string{"index.md": "# Home\n\n#### [A](#tab/a)\n\nx\n\n##### More\n\n#### [B](#tab/b)\n\ny\n"}, "index.md"),
			`index.md:7: has a heading inside the tab "A": a tab holds no headings, so end the tabs before it, with a line of ---`, 1},
		{"tabs in a tab", bundle(map[string]string{"index.md": "# Home\n\n#### [A](#tab/a)\n\nx\n\n##### [C](#tab/c)\n\nz\n\n#### [B](#tab/b)\n\ny\n"}, "index.md"),
			`index.md:7: has tabs inside the tab "A", which the docs don't nest`, 2},
		{"a tab's id", bundle(map[string]string{"index.md": tabs("Web_UI", "b")}, "index.md"),
			"index.md:3: has a tab #tab/Web_UI, whose id isn't lowercase letters, digits and hyphens", 1},
		{"a tab's heading with more", bundle(map[string]string{"index.md": "# Home\n\n#### [A](#tab/a), and more\n\nx\n\n#### [B](#tab/b)\n\ny\n"}, "index.md"),
			"index.md:3: has a heading with a link to #tab/a and more: a tab's heading is the link alone, such as [Web UI](#tab/ui)", 1},
		{"a tab without a label", bundle(map[string]string{"index.md": "# Home\n\n#### [](#tab/a)\n\nx\n\n#### [B](#tab/b)\n\ny\n"}, "index.md"),
			"index.md:3: has a tab #tab/a without a label: the link's text is the tab's label", 1},
		{"a tab with a # heading", bundle(map[string]string{"index.md": "# Home\n\n# [A](#tab/a)\n\nx\n\n# [B](#tab/b)\n\ny\n"}, "index.md"),
			"index.md:3: has a tab with a # heading, which only the title is: a tab's heading is ## or below", 2},
		{"a tab in a list", bundle(map[string]string{"index.md": "# Home\n\n- #### [A](#tab/a)\n\n  x\n"}, "index.md"),
			"index.md:3: links to #tab/a, which only a tab's heading may: a heading of the page's own, not in a list or a quote, whose only content is the link", 1},
		{"tabs that a paragraph's --- doesn't end", bundle(map[string]string{"index.md": "# Home\n\n#### [A](#tab/a)\n\nx\n\n#### [B](#tab/b)\n\ny\n---\n"}, "index.md"),
			"index.md:9: ends the tabs with a heading, which the line of --- right below a paragraph makes: leave a blank line before the --- that ends the tabs", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := Check(tt.fsys)
			var got []string
			for _, p := range ps {
				got = append(got, p.String())
			}
			if len(ps) != tt.wantN || !slices.Contains(got, tt.want) {
				t.Errorf("problems =\n%s\nwant %d, with:\n%s", strings.Join(got, "\n"), tt.wantN, tt.want)
			}
		})
	}
}

// tabs returns a page with a group of two tabs, with the ids a and b, on
// lines 3 and 7.
func tabs(a, b string) string {
	return "# Home\n\n#### [A](#tab/" + a + ")\n\nx\n\n#### [B](#tab/" + b + ")\n\ny\n"
}

// Tabs: each group's list of tabs, hidden, named by the heading above it,
// then its panels, each with its label and its content. A group ends at a
// line of ---, which it takes, or at a heading of its level or higher. The
// tabs' headings aren't the page's, and search finds what the tabs hold.
func TestTabs(t *testing.T) {
	b := load(t)
	p := page(t, b, "guides/playbooks")
	var headings []string
	for _, h := range p.Headings {
		headings = append(headings, h.ID)
	}
	if strings.Join(headings, " ") != "run-one add-it-to-the-project start-a-run modes" {
		t.Errorf("headings = %+v", p.Headings)
	}
	for _, s := range []string{
		`<doc-tabs class="doc-tabs"><div role="tablist" class="doc-tablist" aria-label="Add it to the project" hidden>` +
			`<button type="button" role="tab" id="tab:1:ui:tab" aria-controls="tab:1:ui" data-tab="ui">Web UI</button>` +
			`<button type="button" role="tab" id="tab:1:cli:tab" aria-controls="tab:1:cli" data-tab="cli">labctl</button></div>` + "\n" +
			`<div id="tab:1:ui" class="doc-tab" data-tab="ui"><p class="doc-tab-label">Web UI</p>` + "\n<ol>\n<li>Open <strong>Playbooks</strong>",
		`<div id="tab:1:cli" class="doc-tab" data-tab="cli"><p class="doc-tab-label">labctl</p>` + "\n" +
			`<div class="doc-code"><pre id="code:2" tabindex="0"><code data-language="sh">`,
		`<copy-button for="code:2"></copy-button></div>` + "\n</div>\n</doc-tabs>\n<p>Both add the same playbook.</p>",
		`<div id="tab:2:ui" class="doc-tab" data-tab="ui"><p class="doc-tab-label">Web UI</p>` + "\n<p>On the playbook",
		`<p class="doc-notice-title">Tip</p>`,
		"</div>\n</doc-tabs>\n" + `<h2 id="modes">`,
		`aria-label="Modes" hidden><button type="button" role="tab" id="tab:3:run:tab" aria-controls="tab:3:run" data-tab="run">Run</button>`,
	} {
		if !strings.Contains(p.HTML, s) {
			t.Errorf("the HTML lacks %s:\n%s", s, p.HTML)
		}
	}
	if strings.Contains(p.HTML, "<hr") || strings.Contains(p.HTML, "#tab/") || strings.Count(p.HTML, "<doc-tabs") != 3 {
		t.Errorf("the tabs' headings or rules are left:\n%s", p.HTML)
	}
	rs, err := b.Search(t.Context(), "playbook create", 20)
	if err != nil || len(rs) == 0 || rs[0].Path != "guides/playbooks" || rs[0].HeadingID != "add-it-to-the-project" {
		t.Errorf("search = %+v, %v", rs, err)
	}
	if rs, _ := b.Search(t.Context(), "nothing", 20); len(rs) != 1 || rs[0].HeadingID != "modes" || !strings.Contains(rs[0].Snippet, "Check") {
		t.Errorf("search = %+v", rs)
	}
}

// The fixtures, and a bundle that only links out, pass the checks.
func TestChecksPass(t *testing.T) {
	for _, s := range FixtureSources("0.3.1") {
		if ps := Check(s.FS); len(ps) != 0 {
			t.Errorf("the fixtures %s: %v", s.Slug, ps)
		}
	}
	ok := bundle(map[string]string{"index.md": "# Home\n\n<https://example.com> [mail](mailto:a@example.com) [app](/cli) www.example.com\n"}, "index.md")
	if ps := Check(ok); len(ps) != 0 {
		t.Errorf("problems = %v", ps)
	}
}

// Searching "deplo" finds the heading about deploying first, with a
// snippet whose matches are marked, and its page's title. The snippet is
// escaped; a query without words finds nothing, and FTS5's syntax is text.
func TestSearch(t *testing.T) {
	b := load(t)
	rs, err := b.Search(t.Context(), "deplo", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) == 0 || rs[0].Path != "guides/deploy-a-stack" || rs[0].HeadingID != "deploy" || rs[0].Heading != "Deploy" ||
		rs[0].Title != "Deploy a stack" || !strings.Contains(rs[0].Snippet, "<mark>Deploying</mark> a stack starts") {
		t.Fatalf("results = %+v", rs)
	}
	if rs, _ := b.Search(t.Context(), "chmod usr", 20); len(rs) != 1 || rs[0].HeadingID != "on-linux" {
		t.Errorf("a command in a code block: %+v", rs)
	}
	if rs, _ := b.Search(t.Context(), "deploy", 2); len(rs) != 2 {
		t.Errorf("the limit: %d results", len(rs))
	}
	for _, q := range []string{"", "  ", `"*:()`, "NEAR(a b)", "title:x OR"} {
		if _, err := b.Search(t.Context(), q, 20); err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
	esc, err := Load(bundle(map[string]string{"index.md": "# Home\n\n```html\n<script>alert('x')</script>\n```\n"}, "index.md"),
		Options{Slug: CurrentSlug, Values: testValues})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = esc.Close() }()
	rs, _ = esc.Search(t.Context(), "alert", 20)
	if len(rs) != 1 || strings.Contains(rs[0].Snippet, "<script") || !strings.Contains(rs[0].Snippet, "&lt;script&gt;<mark>alert</mark>") {
		t.Errorf("results = %+v", rs)
	}
}

// Headings get GitHub's ids.
func TestSlug(t *testing.T) {
	s := newSlugger()
	for _, tt := range []struct{ text, want string }{
		{"Hello World", "hello-world"},
		{"API: /v1 & more", "api-v1--more"},
		{"Hello World", "hello-world-1"},
		{"hello-world-1", "hello-world-1-1"},
		{"Café crème", "café-crème"},
		{"snake_case and 42", "snake_case-and-42"},
		{"What's new?", "whats-new"},
	} {
		if got := s.slug(tt.text); got != tt.want {
			t.Errorf("slug(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestIsDev(t *testing.T) {
	for v, want := range map[string]bool{
		"0.0.0-dev": true, "0.2.0-dev.14": true, "0.1.0-rc.1.dev.3": true, "0.1.1-dev.0.dirty": true,
		"0.1.0": false, "0.1.1-rc.2": false, "1.0.0+dev": false,
	} {
		if IsDev(v) != want {
			t.Errorf("IsDev(%q) = %v", v, !want)
		}
	}
}

// The library lists the versions that load, the current first, and logs
// and leaves out one that fails its checks.
func TestLibrary(t *testing.T) {
	var log bytes.Buffer
	broken := bundle(map[string]string{"index.md": "# Home\n\n[x](gone.md)\n"}, "index.md")
	sources := append(FixtureSources("0.3.0-dev.4"), Source{Slug: "0.0", Version: "0.0.9", FS: broken})
	l := NewLibrary(slog.New(slog.NewJSONHandler(&log, nil)), testValues, sources...)
	defer func() { _ = l.Close() }()
	vs := l.Versions()
	if len(vs) != 2 || vs[0].Slug != CurrentSlug || !vs[0].Current || !vs[0].Dev || vs[1].Slug != "0.1" || vs[1].Version != FixtureVersion ||
		vs[1].Current || vs[1].Dev {
		t.Fatalf("versions = %+v", vs)
	}
	if _, ok := l.Get("0.0"); ok {
		t.Error("the broken version is served")
	}
	if !strings.Contains(log.String(), `"level":"ERROR","msg":"the docs of a version fail their checks, and aren't served","slug":"0.0","version":"0.0.9","problems":["index.md:3: links to gone.md`) {
		t.Errorf("log = %s", log.String())
	}
	if l.ETag() == "" || vs[0].ETag("page") == vs[1].ETag("page") || vs[0].ETag("a") == vs[0].ETag("b") {
		t.Error("the ETags don't tell versions and keys apart")
	}
}

// A code block of a language that chroma knows is highlighted; another is
// plain, and escaped.
func TestHighlight(t *testing.T) {
	b, err := Load(bundle(map[string]string{"index.md": "# Home\n\n```go\nfunc main() {}\n```\n\n```nosuchlang\n<b>\n```\n"}, "index.md"),
		Options{Slug: CurrentSlug, Values: testValues})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	html := page(t, b, "index").HTML
	if !strings.Contains(html, `<span class="hl-keyword">func</span> <span class="hl-function">main</span>`) ||
		!strings.Contains(html, `<code data-language="nosuchlang">&lt;b&gt;`) {
		t.Errorf("HTML = %s", html)
	}
}
