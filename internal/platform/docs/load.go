package docs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"go.yaml.in/yaml/v4"
)

// fileName is what a page's or an image's path may be: segments of
// letters, digits, ".", "_" and "-", none of which starts with a dot, so
// that a path is a URL's path as it is.
var fileName = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*/)*[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// valueName finds the names of the instance's values in a page: %%name%%.
var valueName = regexp.MustCompile(`%%([A-Za-z0-9_]+)%%`)

// pageSource is a page while Load reads it.
type pageSource struct {
	// file is the page's file, such as "guides/deploy.md", and path the
	// same without .md.
	file, path string
	// markdown is the source with the values filled in, and src the same
	// with its front matter blanked, as goldmark parses it: the lines
	// stay where they are.
	markdown, src []byte
	// lineStarts are where each line of src starts.
	lineStarts         []int
	title, description string
	doc                ast.Node
	headings           []Heading
	ids                map[string]bool
	// lenient reads a page of a company's docs (DOC-03, tree.go), which
	// mylab didn't write: its front matter may have other keys, which are
	// ignored, it may have no title, and # headings below its top.
	lenient bool
}

// line returns the line of the position pos in the page.
func (p *pageSource) line(pos int) int {
	return sort.SearchInts(p.lineStarts, pos+1)
}

// Load reads, checks and renders the bundle in fsys, as docs/site holds
// it. It returns a *ProblemsError that lists every problem, with its file
// and line, when the bundle has any:
//
//   - nav.yaml isn't valid, or has a format that this renderer doesn't
//     read;
//   - a page is missing from nav.yaml, an entry has no page, or a page is
//     listed twice; there's no index.md;
//   - a link goes to a page or a heading that the bundle doesn't have, or
//     outside of it, or to a scheme other than http, https and mailto;
//   - a page has raw HTML, an unknown %%name%%, or an image that isn't in
//     images/;
//   - a page's tabs are wrong (tabs.go): a group of one tab, two tabs of a
//     group with one id, an id that isn't lowercase letters, digits and
//     hyphens, a tab without a label or without content, a heading inside a
//     tab, or a link to #tab/ that isn't a tab's heading;
//   - a file is neither a page, an image of images/, nor nav.yaml.
func Load(fsys fs.FS, opts Options) (*Bundle, error) {
	var ps problems
	pages := map[string]*pageSource{}
	files := map[string]File{}
	var navSrc []byte
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := path.Base(name)
		if strings.HasPrefix(base, ".") && name != "." {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || path.Ext(name) == ".go" {
			// embed.go, which embeds the bundle.
			return nil
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		switch {
		case name == navFile:
			navSrc = b
		case path.Ext(name) == ".md":
			if !fileName.MatchString(name) {
				ps.add(name, 0, "isn't a page's name: its path has letters, digits, '.', '_' and '-'")
				return nil
			}
			if reservedPage(pagePath(name)) {
				ps.add(name, 0, "can't be a page: the web UI's paths /docs/{version}/search and /docs/{version}/files/ take its path")
				return nil
			}
			pages[pagePath(name)] = &pageSource{file: name, path: pagePath(name), markdown: b}
		case isImage(name):
			if !fileName.MatchString(name) {
				ps.add(name, 0, "isn't an image's name: its path has letters, digits, '.', '_' and '-'")
				return nil
			}
			if path.Ext(name) == ".svg" && unsafeSVG(b) {
				ps.add(name, 0, "is an SVG with a script, an event handler or a javascript: link, which images can't have")
				return nil
			}
			files[name] = File{Data: b, ContentType: imageTypes[path.Ext(name)]}
		default:
			ps.add(name, 0, "is neither a page (.md), an image of %s/ (.png, .svg or .webp), nor %s", imageDir, navFile)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("docs: read the bundle: %w", err)
	}
	if navSrc == nil {
		ps.add(navFile, 0, "is missing: it lists the pages, in their order")
		return nil, ps.err()
	}
	nav := parseNav(navSrc, &ps)
	if nav == nil {
		return nil, ps.err()
	}
	checkEntries(nav, pages, &ps)
	for _, p := range sortedPages(pages) {
		p.read(opts.Values, &ps)
	}
	r := &resolver{slug: opts.Slug, pages: pages, files: files}
	for _, p := range sortedPages(pages) {
		if p.doc != nil {
			r.resolveLinks(p, &ps)
		}
	}
	if err := ps.err(); err != nil {
		return nil, err
	}
	return build(nav, pages, files)
}

// sortedPages returns the pages by path, so that problems come in order.
func sortedPages(pages map[string]*pageSource) []*pageSource {
	out := make([]*pageSource, 0, len(pages))
	for _, p := range pages {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *pageSource) int { return strings.Compare(a.path, b.path) })
	return out
}

// checkEntries checks that nav.yaml lists every page once, and only pages.
func checkEntries(nav *navSource, pages map[string]*pageSource, ps *problems) {
	listed := map[string]int{}
	for _, e := range nav.entries {
		if first, ok := listed[e.file]; ok {
			ps.add(navFile, e.line, "lists %s again: it's already on line %d", e.file, first)
			continue
		}
		listed[e.file] = e.line
		if _, ok := pages[pagePath(e.file)]; !ok {
			ps.add(navFile, e.line, "lists %s, which isn't a page of the docs", e.file)
		}
	}
	for _, p := range sortedPages(pages) {
		if _, ok := listed[p.file]; !ok {
			ps.add(p.file, 0, "is missing from %s: every page is in the navigation", navFile)
		}
	}
	if _, ok := pages["index"]; !ok {
		ps.add("index.md", 0, "is missing: it's the docs' first page, which /docs opens")
	}
}

// read fills in the page's values, reads its front matter, and parses it:
// its title, its headings' ids and its code blocks' ids. It adds the
// page's problems to ps.
func (p *pageSource) read(values Values, ps *problems) {
	if !utf8.Valid(p.markdown) {
		ps.add(p.file, 0, "isn't UTF-8")
		return
	}
	p.lineStarts = lineStarts(p.markdown)
	var filled []byte
	last := 0
	for _, m := range valueName.FindAllSubmatchIndex(p.markdown, -1) {
		filled = append(filled, p.markdown[last:m[0]]...)
		last = m[1]
		name := string(p.markdown[m[2]:m[3]])
		v, ok := values.value(name)
		if !ok {
			ps.add(p.file, p.line(m[0]), "names %%%%%s%%%%, which isn't one of the instance's values: %%%%public_url%%%% and %%%%version%%%%", name)
			v = string(p.markdown[m[0]:m[1]])
		}
		filled = append(filled, v...)
	}
	p.markdown = append(filled, p.markdown[last:]...)
	// A value has no line break, so lines stay where they were.
	p.parseSource(ps)
}

// parseSource reads the page's front matter, and parses it: its title, its
// headings' ids and its code blocks' ids. It adds the page's problems to ps.
func (p *pageSource) parseSource(ps *problems) {
	p.lineStarts = lineStarts(p.markdown)
	p.src = p.frontMatter(ps)
	var parsed []parseProblem
	p.doc, parsed = parse(p.src)
	for _, pp := range parsed {
		ps.add(p.file, p.line(pp.pos), "%s", pp.msg)
	}
	p.prepare(ps)
}

// lineStarts returns where each line of b starts.
func lineStarts(b []byte) []int {
	starts := []int{0}
	for i, c := range b {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// frontMatter reads the page's front matter, if it has one, between lines
// of "---" at its top: title and description. It returns the page's source
// with the front matter blanked, so that goldmark reads the rest at the
// same lines.
func (p *pageSource) frontMatter(ps *problems) []byte {
	src := bytes.Clone(p.markdown)
	rest, ok := bytes.CutPrefix(src, []byte("---\n"))
	if !ok {
		return src
	}
	end := bytes.Index(rest, []byte("\n---\n"))
	closing := len("\n---\n")
	if end < 0 && bytes.HasSuffix(rest, []byte("\n---")) {
		end, closing = len(rest)-len("\n---"), len("\n---")
	}
	if end < 0 {
		ps.add(p.file, 1, "has front matter that doesn't end: a line of --- ends it")
		return src
	}
	var node yaml.Node
	if err := yaml.Unmarshal(rest[:end], &node); err != nil {
		ps.add(p.file, 1+yamlErrorLine(err), "has front matter that isn't valid YAML: %v", err)
	} else if len(node.Content) == 1 && node.Content[0].Kind == yaml.MappingNode {
		m := node.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			k, v := m.Content[i], m.Content[i+1]
			known := k.Value == "title" || k.Value == "description"
			switch {
			case !known && p.lenient:
				// A company's page may say more of itself.
				continue
			case v.Kind != yaml.ScalarNode:
				ps.add(p.file, 1+k.Line, "has a front matter %s that isn't text", k.Value)
				continue
			}
			switch k.Value {
			case "title":
				p.title = strings.TrimSpace(v.Value)
			case "description":
				p.description = strings.TrimSpace(v.Value)
			default:
				ps.add(p.file, 1+k.Line, "has the front matter key %q, which isn't title or description", k.Value)
			}
		}
	} else if len(node.Content) > 0 {
		ps.add(p.file, 2, "has front matter that isn't a mapping of title and description")
	}
	n := len("---\n") + end + closing
	for i := range n {
		if src[i] != '\n' {
			src[i] = ' '
		}
	}
	return src
}

// prepare takes the page's title from its # heading, if its front matter
// has none, and gives its headings and its code blocks their ids. It adds a
// problem for raw HTML, and for a # heading other than the title.
func (p *pageSource) prepare(ps *problems) {
	if h, ok := p.doc.FirstChild().(*ast.Heading); ok && h.Level == 1 {
		if p.title == "" {
			p.title = textOf(h, p.src)
		}
		p.doc.RemoveChild(p.doc, h)
	}
	if p.title == "" && !p.lenient {
		ps.add(p.file, 1, "has no title: the front matter's title, or a # heading at its top")
	}
	if strings.ContainsAny(p.title, "\n\r") {
		ps.add(p.file, 1, "has a title of more than one line")
	}
	slugs := newSlugger()
	p.ids = map[string]bool{}
	var codeBlocks []ast.Node
	_ = ast.Walk(p.doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			if n.Level == 1 && !p.lenient {
				ps.add(p.file, p.line(positionOf(n)), "has a # heading below its top: only the title is one, and sections are ## headings")
			}
			text := textOf(n, p.src)
			id := slugs.slug(text)
			n.SetAttributeString("id", id)
			n.SetAttributeString("data-text", text)
			p.ids[id] = true
			p.headings = append(p.headings, Heading{Level: n.Level, ID: id, Text: text})
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			codeBlocks = append(codeBlocks, n)
		case *ast.RawHTML, *ast.HTMLBlock:
			ps.add(p.file, p.line(positionOf(n)), "has raw HTML, which the docs don't render: use Markdown")
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	// A heading's id never has a colon, so these can't be one.
	for i, n := range codeBlocks {
		n.SetAttributeString("id", fmt.Sprintf("code:%d", i+1))
	}
}

// resolver checks the links and images of the pages, and points them at
// the web UI's paths.
type resolver struct {
	slug  string
	pages map[string]*pageSource
	files map[string]File
}

// pageURL returns the web UI's path of the page at path, without .md.
func (r *resolver) pageURL(p string) string {
	if p == "index" {
		return "/docs/" + r.slug + "/"
	}
	return "/docs/" + r.slug + "/" + p
}

// fileURL returns the web UI's path of the file at path.
func (r *resolver) fileURL(p string) string {
	return "/docs/" + r.slug + "/files/" + p
}

// resolveLinks checks the page's links and images, and points them at the
// web UI's paths.
func (r *resolver) resolveLinks(p *pageSource, ps *problems) {
	_ = ast.Walk(p.doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		line := func() int { return p.line(positionOf(n)) }
		switch n := n.(type) {
		case *ast.Link:
			href, problem := r.link(p, string(n.Destination), false)
			if problem != "" {
				ps.add(p.file, line(), "%s", problem)
			}
			n.Destination = []byte(href)
		case *ast.Image:
			href, problem := r.link(p, string(n.Destination), true)
			if problem != "" {
				ps.add(p.file, line(), "%s", problem)
			}
			n.Destination = []byte(href)
		case *ast.AutoLink:
			if u := string(n.URL(p.src)); !external(u) {
				ps.add(p.file, line(), "links to %s, which isn't an http, https or mailto address", u)
			}
		}
		return ast.WalkContinue, nil
	})
}

// external reports whether u is a link out of the docs that they allow:
// http, https or mailto.
func external(u string) bool {
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return parsed.Host != ""
	case "mailto":
		return parsed.Opaque != ""
	}
	return false
}

// link returns where a link or an image of the page with dest goes in the
// web UI, and a problem, or "".
func (r *resolver) link(p *pageSource, dest string, image bool) (string, string) {
	what := "links to"
	if image {
		what = "shows the image"
	}
	u, err := url.Parse(dest)
	switch {
	case dest == "":
		return "", what + " nothing: its destination is empty"
	case err != nil:
		return "", fmt.Sprintf("%s %s, which isn't a valid URL", what, dest)
	case u.Scheme != "" || strings.HasPrefix(dest, "//"):
		if image {
			return "", fmt.Sprintf("shows the image %s, from outside the docs: images are in %s/", dest, imageDir)
		}
		if !external(dest) {
			return "", fmt.Sprintf("links to %s, which isn't an http, https or mailto address", dest)
		}
		return dest, ""
	case strings.HasPrefix(dest, "/"):
		if image {
			return "", fmt.Sprintf("shows the image %s, from outside the docs: images are in %s/", dest, imageDir)
		}
		// A page of the web UI, such as /cli.
		return dest, ""
	case u.Path == "" && strings.HasPrefix(dest, tabPrefix):
		return "", fmt.Sprintf("links to %s, which only a tab's heading may: a heading of the page's own, "+
			"not in a list or a quote, whose only content is the link", dest)
	case u.Path == "":
		// A heading of the page itself.
		if !p.ids[u.Fragment] {
			return "", fmt.Sprintf("links to #%s, which isn't a heading of this page", u.Fragment)
		}
		return "#" + u.Fragment, ""
	case u.RawQuery != "":
		return "", fmt.Sprintf("%s %s, with a query, which the docs' paths don't take", what, dest)
	}
	target := path.Join(path.Dir(p.file), u.Path)
	if target == ".." || strings.HasPrefix(target, "../") {
		return "", fmt.Sprintf("%s %s, which is outside the docs", what, dest)
	}
	if image || isImage(target) {
		if _, ok := r.files[target]; !ok {
			return "", fmt.Sprintf("%s %s, which isn't an image in %s/", what, dest, imageDir)
		}
		return r.fileURL(target), ""
	}
	if path.Ext(target) != ".md" {
		return "", fmt.Sprintf("links to %s, which is neither a page (.md) nor an image of the docs", dest)
	}
	tp, ok := r.pages[pagePath(target)]
	if !ok {
		return "", fmt.Sprintf("links to %s, which isn't a page of the docs", dest)
	}
	href := r.pageURL(tp.path)
	if u.Fragment != "" {
		if !tp.ids[u.Fragment] {
			return "", fmt.Sprintf("links to %s, but %s has no heading #%s", dest, tp.file, u.Fragment)
		}
		href += "#" + u.Fragment
	}
	return href, ""
}

// svgScript finds what could run as a script in an SVG.
var svgScript = regexp.MustCompile(`(?i)<script|\son[a-z]+\s*=|javascript:|<foreignobject`)

// unsafeSVG reports whether an SVG has what could run as a script, were it
// opened by itself rather than shown with <img>.
func unsafeSVG(b []byte) bool {
	return svgScript.Match(b)
}

// build renders the pages, and makes the bundle: its navigation, each
// page's breadcrumbs and neighbors, its search index, and its hash.
func build(nav *navSource, sources map[string]*pageSource, files map[string]File) (*Bundle, error) {
	b := &Bundle{pages: map[string]*Page{}, files: files}
	for _, s := range sources {
		html, err := render(s.src, s.doc)
		if err != nil {
			return nil, err
		}
		b.pages[s.path] = &Page{
			Path: s.path, Title: s.title, Description: s.description,
			HTML: html, Markdown: s.markdown, Headings: s.headings,
		}
	}
	link := func(file string) Link {
		p := b.pages[pagePath(file)]
		return Link{Path: p.Path, Title: p.Title}
	}
	var toNav func([]*navEntry) []NavPage
	toNav = func(entries []*navEntry) []NavPage {
		var out []NavPage
		for _, e := range entries {
			l := link(e.file)
			out = append(out, NavPage{Path: l.Path, Title: l.Title, Pages: toNav(e.children)})
		}
		return out
	}
	b.nav.Title = nav.title
	for _, s := range nav.sections {
		b.nav.Sections = append(b.nav.Sections, NavSection{Title: s.title, Pages: toNav(s.pages)})
	}
	for i, e := range nav.entries {
		page := b.pages[pagePath(e.file)]
		page.Breadcrumbs = []Link{{Title: nav.sections[e.section].title}}
		for _, parent := range e.parents {
			page.Breadcrumbs = append(page.Breadcrumbs, link(parent))
		}
		if i > 0 {
			prev := link(nav.entries[i-1].file)
			page.Previous = &prev
		}
		if i+1 < len(nav.entries) {
			next := link(nav.entries[i+1].file)
			page.Next = &next
		}
	}
	var sections []section
	for _, s := range sortedPages(sources) {
		sections = append(sections, sectionsOf(s)...)
	}
	ix, err := newIndex(sections)
	if err != nil {
		return nil, err
	}
	b.search = ix
	b.hash = b.contentHash()
	return b, nil
}

// sectionsOf returns the sections of a page: the text from each heading to
// the next, and that above its first heading.
func sectionsOf(p *pageSource) []section {
	cur := section{path: p.path, title: p.title}
	var text strings.Builder
	var out []section
	flush := func() {
		cur.text = strings.TrimSpace(text.String())
		if cur.heading != "" || cur.text != "" {
			out = append(out, cur)
		}
		text.Reset()
	}
	for n := p.doc.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*ast.Heading); ok {
			flush()
			id, _ := h.AttributeString("id")
			cur = section{path: p.path, title: p.title, heading: textOf(h, p.src)}
			cur.headingID, _ = id.(string)
			continue
		}
		text.WriteString(textOf(n, p.src))
		text.WriteByte('\n')
	}
	flush()
	return out
}

// contentHash returns a hash of everything that the bundle serves.
func (b *Bundle) contentHash() string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, s := range parts {
			_, _ = fmt.Fprintf(h, "%d:%s", len(s), s)
		}
	}
	write(b.nav.Title)
	var walk func([]NavPage)
	walk = func(pages []NavPage) {
		write("[")
		for _, p := range pages {
			write(p.Path, p.Title)
			walk(p.Pages)
		}
		write("]")
	}
	for _, s := range b.nav.Sections {
		write(s.Title)
		walk(s.Pages)
	}
	for _, name := range slices.Sorted(maps.Keys(b.pages)) {
		p := b.pages[name]
		write(p.Path, p.Title, p.Description, p.HTML, string(p.Markdown))
	}
	for _, name := range slices.Sorted(maps.Keys(b.files)) {
		write(name, string(b.files[name].Data))
	}
	return hex.EncodeToString(h.Sum(nil))
}
