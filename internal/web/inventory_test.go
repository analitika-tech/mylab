package web

import (
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// tags matches the tags of HTML, with their attributes.
var (
	tags       = regexp.MustCompile(`<(/?)([a-zA-Z!][a-zA-Z0-9]*)([^>]*)>`)
	attributes = regexp.MustCompile(`\s([a-z-]+)="([^"]*)"`)
)

// checkDocument checks that the rendered document has only the elements and
// the attributes that renderMarkdown makes, and returns how many there are of
// each element.
func checkDocument(t *testing.T, name, rendered string) map[string]int {
	t.Helper()
	count := map[string]int{}
	for _, m := range tags.FindAllStringSubmatch(rendered, -1) {
		if m[1] != "" {
			continue
		}
		count[m[2]]++
		if !slices.Contains([]string{"h2", "h3", "h4", "h5", "h6", "p", "ul", "ol", "li", "code", "pre", "em", "strong", "a", "div", "table",
			"thead", "tbody", "tr", "th", "td", "br", "hr", "blockquote"}, m[2]) {
			t.Errorf("%s: the document has a %s element: %s", name, m[2], m[0])
		}
		for _, a := range attributes.FindAllStringSubmatch(m[3], -1) {
			ok := a[1] == "class" || a[1] == "scope" && a[2] == "col" ||
				a[1] == "href" && regexp.MustCompile(`^(https?://|#)`).MatchString(html.UnescapeString(a[2]))
			if !ok {
				t.Errorf("%s: the document has the attribute %s", name, a[0])
			}
		}
		if strings.Contains(attributes.ReplaceAllString(m[3], ""), "=") {
			t.Errorf("%s: the document has the tag %s", name, m[0])
		}
	}
	return count
}

// Whatever a document holds, raw HTML and images aren't rendered, and a link is
// one only to http, https, or the page's own.
func TestRenderMarkdownSafe(t *testing.T) {
	for md, want := range map[string]string{
		"# A\n\n## B\n\n### C\n\n###### F":       "<h2>A</h2>\n<h3>B</h3>\n<h4>C</h4>\n<h6>F</h6>\n",
		"<script>alert(1)</script>\n":            "",
		"a <b onclick=\"x()\">bold</b> c":        "<p>a bold c</p>\n",
		"<!-- c --> x":                           "",
		"<iframe src=\"https://evil.test\">":     "",
		"![an image](https://evil.test/x.png)":   "<p>an image</p>\n",
		"[![x](y.png)](https://lab.example.com)": `<p><a href="https://lab.example.com" class="link">x</a></p>` + "\n",
		"[ok](https://lab.example.com/?a=1&b=2)": `<p><a href="https://lab.example.com/?a=1&amp;b=2" class="link">ok</a></p>` + "\n",
		"[ok](http://lab.example.com \"title\")": `<p><a href="http://lab.example.com" class="link">ok</a></p>` + "\n",
		"[here](#servers)":                       `<p><a href="#servers" class="link">here</a></p>` + "\n",
		"[x](javascript:alert(1))":               "<p>x</p>\n",
		"[x](JaVaScRiPt:alert(1))":               "<p>x</p>\n",
		"[x](java&#115;cript:alert(1))":          "<p>x</p>\n",
		"[x](&#1;javascript:alert(1))":           "<p>x</p>\n",
		"[x](data:text/html,x)":                  "<p>x</p>\n",
		"[x](data:image/png;base64,AAAA)":        "<p>x</p>\n",
		"[x](vbscript:x)":                        "<p>x</p>\n",
		"[x](mailto:me@evil.test)":               "<p>x</p>\n",
		"[x](//evil.test)":                       "<p>x</p>\n",
		"[x](/projects/new)":                     "<p>x</p>\n",
		"[x](https:evil.test)":                   "<p>x</p>\n",
		"[x][r]\n\n[r]: javascript:alert(1)":     "<p>x</p>\n",
		"<https://lab.example.com>":              `<p><a href="https://lab.example.com" class="link">https://lab.example.com</a></p>` + "\n",
		"<javascript:alert(1)>":                  "<p>javascript:alert(1)</p>\n",
		"<me@evil.test>":                         "<p>me@evil.test</p>\n",
		"https://evil.test www.evil.test":        "<p>https://evil.test www.evil.test</p>\n",
		"`<img src=x>`":                          "<p><code>&lt;img src=x&gt;</code></p>\n",
		"&lt;script&gt; \"q\"":                   "<p>&lt;script&gt; &quot;q&quot;</p>\n",
	} {
		got, err := renderMarkdown([]byte(md))
		if err != nil || got != want {
			t.Errorf("%q renders %q, %v; want %q", md, got, err, want)
		}
		checkDocument(t, md, got)
	}
	// A table is on a panel of its own, its header cells name their columns,
	// and a sentence's column doesn't shrink to a word.
	got, err := renderMarkdown([]byte("| A | B |\n| --- | --- |\n| `x`\\|`y` | " + strings.Repeat("word ", 10) + "|\n"))
	if err != nil || !strings.HasPrefix(got, `<div class="panel overflow-x-auto">`+"\n"+`<table class="table">`) ||
		!strings.Contains(got, `<th scope="col">A</th>`) || !strings.Contains(got, "<td><code>x</code>|<code>y</code></td>") ||
		!strings.Contains(got, `<td class="min-w-64 whitespace-normal">word`) || !strings.HasSuffix(got, "</tbody>\n</table>\n</div>\n") {
		t.Errorf("a table renders %s, %v", got, err)
	}
	if checkDocument(t, "the styleguide's", sampleDocument())["table"] != 1 {
		t.Error("the styleguide's document doesn't render")
	}
}

// The inventory whose texts are markup renders as the one whose texts aren't
// does: the same elements, but for the code of the texts, and no link. The
// texts show as they are.
func TestRenderHostileInventory(t *testing.T) {
	full, err := renderMarkdown([]byte(goldenInventory(t, "full.md")))
	if err != nil {
		t.Fatal(err)
	}
	hostile, err := renderMarkdown([]byte(goldenInventory(t, "hostile.md")))
	if err != nil {
		t.Fatal(err)
	}
	want, got := checkDocument(t, "full.md", full), checkDocument(t, "hostile.md", hostile)
	if want["table"] != 14 || want["h2"] != 1 {
		t.Errorf("the full document has %v", want)
	}
	for _, tag := range []string{"h2", "h3", "h4", "p", "ul", "li", "table", "tr", "th", "td", "a", "em", "strong", "br", "hr", "pre"} {
		if got[tag] != want[tag] {
			t.Errorf("with markup in its texts, the document has %d %s, want %d", got[tag], tag, want[tag])
		}
	}
	if got["a"] != 0 || !strings.Contains(hostile, "[link](https://evil.test) ![image](https://evil.test/x.png) &lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("the texts don't show as they are:\n%s", hostile)
	}
}

// Everyone who sees a project reads its inventory, rendered, or as its
// Markdown, byte for byte as the API sent it, which both views' copy button
// copies, and the download has.
func TestInventory(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := api.addProject("Lab", map[string][]string{adminEmail: {"owner"}, memberEmail: {"viewer"}})
	lab.inventory = goldenInventory(t, "full.md")
	lab.inventoryForbidden = goldenInventory(t, "unavailable.md") + "\nNot shown: you need `webhooks.manage`.\n"
	b := newBrowser(t, Config{}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	path := "/projects/" + lab.id + "/inventory"

	rec := b.get(path)
	checkPage(t, "the preview", rec, http.StatusOK, "Inventory", "Servers", "vm-1")
	checkHTML(t, "the preview", rec,
		`<title>Inventory · Lab · myLab</title>`,
		`<a href="`+path+`" class="sidenav-link" aria-current="page">`,
		`Generated <time datetime="2026-12-10T10:07:08Z">2026-12-10 10:07:08 UTC</time>`,
		`<a href="`+path+`" class="link">Refresh</a>`,
		`<a href="`+path+`.md" download="Lab-inventory.md" class="btn btn-ghost btn-sm">Download</a>`,
		`<copy-button for="inventory-markdown" exact `,
		`<article aria-label="Project inventory" class="document">`,
		`<h3>Servers</h3>`,
		`<pre id="inventory-markdown" hidden>`,
	)
	if got := rec.Header().Get("Content-Security-Policy"); got != csp {
		t.Errorf("the page's policy is %q", got)
	}
	if got := preOf(t, rec, "inventory-markdown"); got != lab.inventory {
		t.Errorf("the preview's copy button copies %q", got)
	}

	rec = b.get(path + "?view=source")
	checkHTML(t, "the Markdown", rec, `<a href="`+path+`?view=source" class="link">Refresh</a>`, `<copy-button for="inventory-markdown" exact `)
	if got := preOf(t, rec, "inventory-markdown"); got != lab.inventory || strings.Contains(rec.Body.String(), "<article") {
		t.Errorf("the Markdown's view shows %q", got)
	}

	rec = b.get(path + ".md")
	if h := rec.Header(); rec.Code != http.StatusOK || rec.Body.String() != lab.inventory || h.Get("Content-Type") != "text/markdown; charset=utf-8" ||
		h.Get("Content-Disposition") != "attachment; filename=Lab-inventory.md" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("the download is %d, %v", rec.Code, h)
	}

	// A viewer, who lacks webhooks.manage, reads it in the document, as that
	// the cluster doesn't answer.
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	checkHTML(t, "a viewer's", b.get(path), `Not shown: you need <code>webhooks.manage</code>.`, `Unavailable: <code>cluster_unavailable</code>`)

	// Who doesn't see the project gets the 404 page, and a call that fails the
	// error page, as everywhere.
	hidden := api.addProject("Hidden", nil)
	hidden.inventory = lab.inventory
	for _, p := range []string{"/inventory", "/inventory.md", "/inventory?view=source"} {
		checkPage(t, "an outsider's "+p, b.get("/projects/"+hidden.id+p), http.StatusNotFound, "Page not found")
	}
	lab.inventory, lab.inventoryForbidden = "", ""
	for _, p := range []string{"", ".md"} {
		checkPage(t, "a failed call's "+p, b.get(path+p), http.StatusInternalServerError, "Something went wrong")
	}
}

func TestInventoryFileName(t *testing.T) {
	for name, want := range map[string]string{
		"Lab": "Lab-inventory.md", "Genomics EU": "Genomics EU-inventory.md", "Ćevapi": "Ćevapi-inventory.md",
		`../../etc/hosts`: "etc-hosts-inventory.md", `a/b\c:d*e?f"g<h>i|j`: "a-b-c-d-e-f-g-h-i-j-inventory.md", "...": "inventory.md",
		"x\u202Egnp.exe": "xgnp.exe-inventory.md",
	} {
		if got := inventoryFileName(name); got != want {
			t.Errorf("the file of %q is %q, want %q", name, got, want)
		}
	}
}
