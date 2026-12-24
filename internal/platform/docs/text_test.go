package docs

import (
	"strings"
	"testing"
)

// RenderText renders a text in the docs' dialect: its headings one level
// down when it has # headings, with prefixed ids that its own links follow;
// external links; and neither raw HTML, nor images, nor links elsewhere.
func TestRenderText(t *testing.T) {
	src := "# Rotate\n\nSee [the steps](#steps), [the storage](https://storage.example.com/access-keys), " +
		"[a file](notes.md), [mail](mailto:ops@example.com) and [js](javascript:alert(1)).\n\n" +
		"## Steps\n\n1. Run `sync.sh`.\n\n<script>alert(1)</script>\n\n<b>bold</b> ![the diagram](https://example.com/x.png)\n\n" +
		"> [!WARNING]\n> It expires.\n\n```sh\nsync.sh --now\n```\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\n" +
		"Visit https://example.com/page or ftp://example.com/file.\n"
	html, err := RenderText([]byte(src), "note-")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<h2 id="note-rotate">Rotate<a href="#note-rotate" class="doc-anchor" aria-label="Permalink: Rotate">#</a></h2>`,
		`<h3 id="note-steps">Steps<a href="#note-steps"`,
		`<a href="#note-steps">the steps</a>`,
		`<a href="https://storage.example.com/access-keys">the storage</a>`,
		`<a href="mailto:ops@example.com">mail</a>`,
		` a file, `,
		` and js.`,
		`<code>sync.sh</code>`,
		`<div class="notice notice-warning doc-notice" role="note"><span data-icon="warning--alt--filled"`,
		`<pre id="code:1" tabindex="0"><code data-language="sh">`,
		`<copy-button for="code:1"></copy-button>`,
		`<div class="panel overflow-x-auto">`,
		` the diagram</p>`,
		`<a href="https://example.com/page">https://example.com/page</a>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the HTML lacks %s:\n%s", want, html)
		}
	}
	for _, unwanted := range []string{"<script", "alert(1)</script>", "<b>", "<img", "javascript:", `href="notes.md"`, `href="ftp:`} {
		if strings.Contains(html, unwanted) {
			t.Errorf("the HTML has %s:\n%s", unwanted, html)
		}
	}

	// Without # headings, ## headings are h2, as on a page of the docs.
	html, err = RenderText([]byte("## Steps\n\n### More\n"), "x-")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, `<h2 id="x-steps">`) || !strings.Contains(html, `<h3 id="x-more">`) {
		t.Errorf("the headings of a text without # headings:\n%s", html)
	}
	// Front matter is text: a description isn't a page.
	html, err = RenderText([]byte("---\ntitle: x\n---\nBody\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "title: x") {
		t.Errorf("the front matter isn't shown:\n%s", html)
	}
	// Text that isn't UTF-8.
	if html, err = RenderText([]byte("a\xffb"), ""); err != nil || !strings.Contains(html, "a�b") {
		t.Errorf("text that isn't UTF-8: %q, %v", html, err)
	}
}
