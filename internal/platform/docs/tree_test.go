package docs_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/docs"
)

// companyFiles are a binding's folder, projects/web/, whose docs are
// projects/web/docs/.
var companyFiles = map[string]string{
	"projects/web/docs/README.md": "---\ntitle: Web\nstatus: accepted\ntags: [a, b]\n---\n\nThe web project. See [decisions](decisions/), " +
		"[a decision](decisions/b/README.md#why), [the notes](decisions/notes.md), [the stack](../caddy/compose.yaml), " +
		"[the site](site/), [the master](site/master), [elsewhere](/playbooks/x.yml), [up](../../../../outside.md) and " +
		"[nothing](decisions/missing.md).\n\n![Flow](images/flow.png)\n",
	"projects/web/docs/decisions/README.md":       "# Decisions\n\nEvery decision.\n",
	"projects/web/docs/decisions/b/README.md":     "Text without a title.\n\n## Why\n\nBecause zanzibar.\n\n# Second\n",
	"projects/web/docs/decisions/notes.md":        "# Notes\n\nquokka\n",
	"projects/web/docs/decisions/_template.md":    "# Template\n",
	"projects/web/docs/site/master/README.md":     "# Master\n\n![Bad](diagram.svg) ![Gone](gone.png) [broken](#nowhere)\n",
	"projects/web/docs/site/master/diagram.svg":   "<svg/>",
	"projects/web/docs/empty/notes.md":            "# Not a page\n",
	"projects/web/docs/images/flow.png":           "\x89PNG",
	"projects/web/docs/search/README.md":          "# Search\n",
	"projects/web/caddy/compose.yaml":             "services: {}\n",
	"projects/web/docs/decisions/c d/README.md":   "# C D\n\nhunter2hunter2\n",
	"projects/web/docs/decisions/b/sub/README.md": "# Sub\n",
}

func loadCompany(t *testing.T) *docs.Tree {
	t.Helper()
	var files []docs.TreeFile
	for p, c := range companyFiles {
		f := docs.TreeFile{Path: p, Commit: strings.Repeat("a", 40), CommittedAt: time.Unix(1700000000, 0)}
		if strings.HasSuffix(p, "/README.md") || strings.HasSuffix(p, ".png") {
			f.Content = []byte(c)
		}
		files = append(files, f)
	}
	tree, err := docs.LoadTree(docs.TreeSource{
		Root: "projects/web/docs/", Folder: "projects/web/", Files: files,
		Reserved: map[string]string{"search": "its path is the search's"},
	}, docs.TreeOptions{
		Link: func(p string) string { return "/ui/" + p },
		Forge: func(p string, dir bool) string {
			if dir {
				return "https://forge/tree/" + p
			}
			return "https://forge/blob/" + p
		},
		Mask: func(b []byte) []byte {
			return bytes.ReplaceAll(b, []byte("hunter2hunter2"), []byte("[masked:PASSWORD]"))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tree.Close() })
	return tree
}

func TestTreeNavigation(t *testing.T) {
	tree := loadCompany(t)
	var got []string
	var walk func([]docs.TreeItem, string)
	walk = func(items []docs.TreeItem, indent string) {
		for _, it := range items {
			got = append(got, indent+it.Path+"|"+it.Title+"|"+map[bool]string{true: "page", false: "none"}[it.HasPage])
			walk(it.Items, indent+"  ")
		}
	}
	walk(tree.Items(), "")
	want := []string{
		"decisions|Decisions|page",
		"  decisions/b|Second|page",
		"    decisions/b/sub|Sub|page",
		"  decisions/c d|C D|page",
		"site|site|none",
		"  site/master|Master|page",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the navigation:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if tree.Title() != "Web" || tree.Home() == nil || tree.Home().Path != "" {
		t.Errorf("the top: %q, %+v", tree.Title(), tree.Home())
	}
	for _, p := range []string{"decisions/notes", "empty", "search", "decisions/_template"} {
		if _, ok := tree.Page(p); ok {
			t.Errorf("%s is a page", p)
		}
	}
}

func TestTreeTitles(t *testing.T) {
	tree := loadCompany(t)
	b, _ := tree.Page("decisions/b")
	// No front matter's title and no # heading at the top: the first #
	// heading, which stays in the page.
	if b.Title != "Second" || !strings.Contains(b.HTML, ">Second<") {
		t.Errorf("decisions/b's title = %q:\n%s", b.Title, b.HTML)
	}
	if len(b.Problems) != 0 {
		t.Errorf("decisions/b's problems: %v", b.Problems)
	}
	tree2, err := docs.LoadTree(docs.TreeSource{Root: "docs/", Folder: "docs/", Files: []docs.TreeFile{
		{Path: "docs/x/README.md", Content: []byte("Just text.\n")},
	}}, docs.TreeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree2.Close() }()
	if x, _ := tree2.Page("x"); x == nil || x.Title != "x" {
		t.Errorf("a page without a heading: %+v", x)
	}
	if tree2.Title() != "docs" || tree2.Home() != nil {
		t.Errorf("a tree without a home page: %q", tree2.Title())
	}
}

func TestTreeLinks(t *testing.T) {
	tree := loadCompany(t)
	home := tree.Home()
	for _, want := range []string{
		`<a href="/ui/decisions">decisions</a>`,
		`<a href="/ui/decisions/b#why">a decision</a>`,
		`<a href="https://forge/blob/projects/web/docs/decisions/notes.md">the notes</a>`,
		`<a href="https://forge/blob/projects/web/caddy/compose.yaml">the stack</a>`,
		`<a href="https://forge/tree/projects/web/docs/site">the site</a>`,
		`<a href="/ui/site/master">the master</a>`,
		`<a href="https://forge/blob/playbooks/x.yml">elsewhere</a>`,
		`<img src="/ui/images/flow.png" alt="Flow">`,
	} {
		if !strings.Contains(home.HTML, want) {
			t.Errorf("the home page lacks %s:\n%s", want, home.HTML)
		}
	}
	var problems []string
	for _, p := range home.Problems {
		problems = append(problems, p.String())
	}
	want := []string{
		"projects/web/docs/README.md:7: links to ../../../../outside.md, which is outside the repository",
		"projects/web/docs/README.md:7: links to decisions/missing.md, which isn't in the repository at the synced commit",
	}
	if !slices.Equal(problems, want) {
		t.Errorf("the home page's problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
	}
	if home.Description != "" || home.File != "projects/web/docs/README.md" || home.Commit != strings.Repeat("a", 40) {
		t.Errorf("the home page: %+v", home)
	}

	// A broken page is served with its problems.
	master, ok := tree.Page("site/master")
	if !ok {
		t.Fatal("site/master isn't served")
	}
	problems = nil
	for _, p := range master.Problems {
		problems = append(problems, p.String())
	}
	want = []string{
		"projects/web/docs/site/master/README.md:3: shows the image diagram.svg, an SVG, which the docs don't show: use PNG, JPEG, GIF or WebP",
		"projects/web/docs/site/master/README.md:3: shows the image gone.png, which isn't in the repository at the synced commit",
		"projects/web/docs/site/master/README.md:3: links to #nowhere, which isn't a heading of this page",
	}
	if !slices.Equal(problems, want) {
		t.Errorf("site/master's problems:\n%s\nwant:\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
	}
	all := tree.Problems()
	if len(all) != 6 || all[len(all)-1].String() != "projects/web/docs/site/master/README.md:3: links to #nowhere, which isn't a heading of this page" ||
		all[2].File != "projects/web/docs/search/README.md" || all[2].Message != "isn't a page: its path is the search's" {
		t.Errorf("the tree's problems: %v", all)
	}
	if img, ok := tree.Image("images/flow.png"); !ok || img.ContentType != "image/png" || string(img.Data) != "\x89PNG" {
		t.Errorf("the image: %+v", img)
	}
	if _, ok := tree.Image("site/master/diagram.svg"); ok {
		t.Error("an SVG is served")
	}
}

func TestTreeBreadcrumbsAndOrder(t *testing.T) {
	tree := loadCompany(t)
	sub, _ := tree.Page("decisions/b/sub")
	var crumbs []string
	for _, l := range sub.Breadcrumbs {
		crumbs = append(crumbs, l.Path+"|"+l.Title)
	}
	if !slices.Equal(crumbs, []string{"|Web", "decisions|Decisions", "decisions/b|Second"}) {
		t.Errorf("the breadcrumbs: %v", crumbs)
	}
	if sub.Previous == nil || sub.Previous.Path != "decisions/b" || sub.Next == nil || sub.Next.Path != "decisions/c d" {
		t.Errorf("the neighbors: %+v %+v", sub.Previous, sub.Next)
	}
	if home := tree.Home(); home.Previous != nil || home.Next == nil || home.Next.Path != "decisions" || len(home.Breadcrumbs) != 0 {
		t.Errorf("the home page's neighbors: %+v", home)
	}
}

func TestTreeMaskAndSearch(t *testing.T) {
	tree := loadCompany(t)
	cd, _ := tree.Page("decisions/c d")
	if strings.Contains(string(cd.Markdown), "hunter2") || !strings.Contains(cd.HTML, "[masked:PASSWORD]") {
		t.Errorf("the masked page: %s\n%s", cd.Markdown, cd.HTML)
	}
	found, err := tree.Search(t.Context(), "zanzib", 10)
	if err != nil || len(found) != 1 || found[0].Path != "decisions/b" || found[0].HeadingID != "why" {
		t.Errorf("Search(zanzib) = %+v, %v", found, err)
	}
	for _, q := range []string{"quokka", "hunter2hunter2", "Template"} {
		if found, err := tree.Search(t.Context(), q, 10); err != nil || len(found) != 0 {
			t.Errorf("Search(%s) = %+v, %v: what isn't a page, or is masked, isn't found", q, found, err)
		}
	}
	if found, err := tree.Search(t.Context(), "web project", 10); err != nil || len(found) != 1 || found[0].Path != "" {
		t.Errorf("Search(web project) = %+v, %v", found, err)
	}
}

func TestTreeAtRepositoryRoot(t *testing.T) {
	tree, err := docs.LoadTree(docs.TreeSource{Files: []docs.TreeFile{
		{Path: "README.md", Content: []byte("# Top\n\n[a](a/) [missing](b.md) [top](/)\n")},
		{Path: "a/README.md", Content: []byte("# A\n\n[home](../README.md)\n")},
	}}, docs.TreeOptions{Link: func(p string) string { return "/ui/" + p }, Forge: func(p string, dir bool) string { return "https://f/" + p }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	home := tree.Home()
	if !strings.Contains(home.HTML, `href="/ui/a"`) || !strings.Contains(home.HTML, `href="/ui/"`) || len(home.Problems) != 1 {
		t.Errorf("the root's home: %s %v", home.HTML, home.Problems)
	}
	if a, _ := tree.Page("a"); !strings.Contains(a.HTML, `href="/ui/"`) {
		t.Errorf("a: %s", a.HTML)
	}
}
