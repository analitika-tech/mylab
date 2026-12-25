package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
)

// A company's docs (DOC-03) are a tree of folders in a git repository: a
// binding's docs folder is its top, the folders are the navigation, and the
// files named README.md are the pages, each its folder's. Other Markdown
// files aren't pages: they're neither rendered, searched nor served. Unlike
// a bundle of myLab's own docs, which myLab wrote, a tree renders whatever
// it holds: a page with a problem, such as a broken link, is rendered and
// served with its problems, and the other pages aren't affected.

// PageFile is the name of the files that are a tree's pages.
const PageFile = "README.md"

// treeImageTypes are the types of the images that a tree serves, by their
// extensions in lower case. An SVG isn't one: it can hold a script.
var treeImageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// TreeImageType returns the content type of the image at path, by its
// extension, and whether a tree serves it.
func TreeImageType(p string) (string, bool) {
	t, ok := treeImageTypes[strings.ToLower(path.Ext(p))]
	return t, ok
}

// TreeSource is what LoadTree renders: the files of a binding's folder at a
// commit.
type TreeSource struct {
	// Root is the docs' folder, from the repository's root, ending in "/",
	// or "" for the root itself: docs/, or projects/web/docs/.
	Root string
	// Folder is the binding's folder, which holds Root, in the same form:
	// Files are its files, so that a link to a file in it that's missing is
	// a problem. A link elsewhere in the repository goes to the forge
	// unchecked.
	Folder string
	// Files are the binding's files: the pages and the images of Root with
	// their content, and the others without.
	Files []TreeFile
	// Reserved are the paths of the tree that can't be pages, with why:
	// their README.md files aren't rendered, and are a problem.
	Reserved map[string]string
}

// TreeFile is a file of a binding's folder.
type TreeFile struct {
	// Path is the file's path from the repository's root.
	Path    string
	Content []byte
	// Commit is the commit in which the file last changed, as the syncs
	// saw it, and CommittedAt that commit's time.
	Commit      string
	CommittedAt time.Time
}

// TreeOptions say how LoadTree renders a tree.
type TreeOptions struct {
	// Link returns the web UI's path of the tree's page, or image, at p,
	// from the tree's top, "" for the home page, to which the links of the
	// pages' HTML go.
	Link func(p string) string
	// Forge returns the URL on the forge of the file at p, from the
	// repository's root, or of the folder when dir is set, at the synced
	// commit, or "" when it can't tell.
	Forge func(p string, dir bool) string
	// Mask masks a page's Markdown before it's read, or is nil: the
	// page's HTML, Markdown and search index have only what it returns.
	Mask func([]byte) []byte
}

// Tree is a company's docs, rendered: its navigation, its pages, its
// images, its problems and its search index.
type Tree struct {
	title    string
	home     *TreePage
	items    []TreeItem
	pages    map[string]*TreePage
	images   map[string]File
	problems []Problem
	search   *index
	hash     string
}

// TreeItem is a folder of the navigation: its page, if it has a
// README.md, and its subfolders that have a page somewhere below them.
type TreeItem struct {
	// Path is the folder's path from the tree's top, without a trailing
	// slash, such as decisions/2026-12-13-forgejo-ssh.
	Path string
	// Name is the folder's name, by which items are sorted.
	Name string
	// Title is its page's title, or its name when it has no page.
	Title   string
	HasPage bool
	Items   []TreeItem
}

// TreeLink is a folder of the tree as a link shows it.
type TreeLink struct {
	Path, Title string
	HasPage     bool
}

// TreePage is a page of a tree, rendered.
type TreePage struct {
	// Path is its folder's path from the tree's top, "" for the home
	// page.
	Path string
	// Title is the front matter's title, else the page's # heading, else
	// its folder's name.
	Title string
	// Description is the front matter's description, or "".
	Description string
	// HTML is the page's content for the web UI, without its title, in
	// the design system's markup, as a bundle's: the links to the tree's
	// pages and images go to TreeOptions.Link's paths, and those to other
	// files to the forge.
	HTML string
	// Markdown is the page's source, masked.
	Markdown []byte
	// Headings are the page's headings below its title, in their order.
	Headings []Heading
	// Breadcrumbs lead to the page from the tree's top, which is first: the
	// folders above it. The home page has none.
	Breadcrumbs []TreeLink
	// Previous and Next are the pages before and after it in the
	// navigation's order, or nil at either end.
	Previous, Next *TreeLink
	// File is its README.md's path from the repository's root, and Commit
	// and CommittedAt the commit in which it last changed, as the syncs saw
	// it.
	File        string
	Commit      string
	CommittedAt time.Time
	// Problems are the page's, in the order of their lines.
	Problems []Problem
}

// Title returns the tree's title: its home page's, or its top folder's
// name.
func (t *Tree) Title() string { return t.title }

// Home returns the home page, the top's README.md, or nil.
func (t *Tree) Home() *TreePage { return t.home }

// Items returns the navigation: the top's folders that have a page
// somewhere below them, by name.
func (t *Tree) Items() []TreeItem { return t.items }

// Page returns the page at p, from the tree's top, and whether there's one.
func (t *Tree) Page(p string) (*TreePage, bool) {
	page, ok := t.pages[p]
	return page, ok
}

// Image returns the image at p, from the tree's top, and whether there's
// one.
func (t *Tree) Image(p string) (File, bool) {
	f, ok := t.images[p]
	return f, ok
}

// Problems returns every problem of the tree, by file and line: its pages'
// and the reserved paths'.
func (t *Tree) Problems() []Problem { return t.problems }

// Hash names the tree's rendered content: it changes whenever anything that
// the tree serves does.
func (t *Tree) Hash() string { return t.hash }

// Search returns at most limit sections of the tree's pages that match q,
// the best first, as Bundle.Search does.
func (t *Tree) Search(ctx context.Context, q string, limit int) ([]Result, error) {
	return t.search.find(ctx, q, limit)
}

// Close frees the tree's search index.
func (t *Tree) Close() error {
	if t.search == nil {
		return nil
	}
	return t.search.close()
}

// treePage is a page while LoadTree reads it.
type treePage struct {
	src  *pageSource
	file TreeFile
	ps   problems
}

// LoadTree renders the tree of src. Its error is the renderer's own
// failure: a page's problems are on the page, which is rendered all the
// same.
func LoadTree(src TreeSource, opts TreeOptions) (*Tree, error) {
	r := &treeResolver{
		root: src.Root, folder: src.Folder, opts: opts,
		files: map[string]bool{}, dirs: map[string]bool{}, pages: map[string]*treePage{}, images: map[string]File{},
	}
	t := &Tree{pages: map[string]*TreePage{}, images: r.images}
	var reserved problems
	for _, f := range src.Files {
		r.files[f.Path] = true
		for d := path.Dir(f.Path); d != "." && !r.dirs[d]; d = path.Dir(d) {
			r.dirs[d] = true
		}
		rel, ok := r.inRoot(f.Path)
		if !ok {
			continue
		}
		if path.Base(rel) == PageFile {
			p := pagePathOf(rel)
			if why, ok := src.Reserved[p]; ok {
				reserved.add(f.Path, 0, "isn't a page: %s", why)
				continue
			}
			r.pages[p] = &treePage{src: &pageSource{file: f.Path, path: p, markdown: f.Content, lenient: true}, file: f}
		} else if ct, ok := TreeImageType(rel); ok {
			r.images[rel] = File{Data: f.Content, ContentType: ct}
		}
	}
	paths := slices.Sorted(maps.Keys(r.pages))
	for _, p := range paths {
		tp := r.pages[p]
		s := tp.src
		if !utf8.Valid(s.markdown) {
			tp.ps.add(s.file, 0, "isn't UTF-8: what isn't is shown as �")
			s.markdown = []byte(strings.ToValidUTF8(string(s.markdown), "�"))
		}
		if opts.Mask != nil {
			s.markdown = opts.Mask(s.markdown)
		}
		s.parseSource(&tp.ps)
		if s.title == "" {
			s.title = firstHeading(s.headings)
		}
		if s.title == "" {
			s.title = folderName(src.Root, p)
		}
	}
	for _, p := range paths {
		r.resolveLinks(r.pages[p])
	}

	for _, p := range paths {
		tp := r.pages[p]
		html, err := render(tp.src.src, tp.src.doc)
		if err != nil {
			return nil, err
		}
		t.pages[p] = &TreePage{
			Path: p, Title: tp.src.title, Description: tp.src.description, HTML: html, Markdown: tp.src.markdown,
			Headings: tp.src.headings, File: tp.file.Path, Commit: tp.file.Commit, CommittedAt: tp.file.CommittedAt,
			Problems: sortedProblems(tp.ps),
		}
		t.problems = append(t.problems, tp.ps...)
	}
	t.problems = sortedProblems(append(t.problems, reserved...))
	t.home = t.pages[""]
	t.title = folderName(src.Root, "")
	if t.home != nil {
		t.title = t.home.Title
	}
	t.items = r.items(t)
	t.link()

	var sections []section
	for _, p := range paths {
		sections = append(sections, sectionsOf(r.pages[p].src)...)
	}
	ix, err := newIndex(sections)
	if err != nil {
		return nil, err
	}
	t.search = ix
	t.hash = t.contentHash()
	return t, nil
}

// pagePathOf returns the path of the page whose README.md is at rel, from
// the tree's top: its folder's.
func pagePathOf(rel string) string {
	d := path.Dir(rel)
	if d == "." {
		return ""
	}
	return d
}

// folderName returns the name of the folder at p, from the tree's top,
// whose folder is root: the top's own name for "".
func folderName(root, p string) string {
	if p == "" {
		if root = strings.TrimSuffix(root, "/"); root == "" {
			return "docs"
		}
		return path.Base(root)
	}
	return path.Base(p)
}

// firstHeading returns the text of the first # heading, or "".
func firstHeading(hs []Heading) string {
	for _, h := range hs {
		if h.Level == 1 {
			return h.Text
		}
	}
	return ""
}

// sortedProblems returns ps by file, then line, or an empty slice.
func sortedProblems(ps problems) []Problem {
	out := slices.Clone([]Problem(ps))
	slices.SortStableFunc(out, func(a, b Problem) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		return a.Line - b.Line
	})
	if out == nil {
		out = []Problem{}
	}
	return out
}

// items returns the tree's navigation: each folder below the top that has
// a page, or a folder below it with one.
func (r *treeResolver) items(t *Tree) []TreeItem {
	children := map[string][]string{}
	seen := map[string]bool{}
	for p := range r.pages {
		for p != "" && !seen[p] {
			seen[p] = true
			parent := pagePathOf(p)
			children[parent] = append(children[parent], p)
			p = parent
		}
	}
	var build func(parent string) []TreeItem
	build = func(parent string) []TreeItem {
		kids := children[parent]
		slices.SortFunc(kids, func(a, b string) int { return strings.Compare(path.Base(a), path.Base(b)) })
		out := []TreeItem{}
		for _, k := range kids {
			it := TreeItem{Path: k, Name: path.Base(k), Title: path.Base(k), Items: build(k)}
			if page, ok := t.pages[k]; ok {
				it.Title, it.HasPage = page.Title, true
			}
			out = append(out, it)
		}
		return out
	}
	return build("")
}

// link gives each page its breadcrumbs, and the pages before and after it
// in the navigation's order: the home page, then each folder's page before
// its subfolders'.
func (t *Tree) link() {
	var order []*TreePage
	if t.home != nil {
		order = append(order, t.home)
	}
	byPath := map[string]TreeItem{}
	var walk func([]TreeItem)
	walk = func(items []TreeItem) {
		for _, it := range items {
			byPath[it.Path] = it
			if p, ok := t.pages[it.Path]; ok {
				order = append(order, p)
			}
			walk(it.Items)
		}
	}
	walk(t.items)
	top := TreeLink{Title: t.title, HasPage: t.home != nil}
	for i, p := range order {
		if p.Path != "" {
			p.Breadcrumbs = []TreeLink{top}
			parts := strings.Split(p.Path, "/")
			for j := 1; j < len(parts); j++ {
				it := byPath[strings.Join(parts[:j], "/")]
				p.Breadcrumbs = append(p.Breadcrumbs, TreeLink{Path: it.Path, Title: it.Title, HasPage: it.HasPage})
			}
		}
		if i > 0 {
			p.Previous = &TreeLink{Path: order[i-1].Path, Title: order[i-1].Title, HasPage: true}
		}
		if i+1 < len(order) {
			p.Next = &TreeLink{Path: order[i+1].Path, Title: order[i+1].Title, HasPage: true}
		}
	}
}

// contentHash returns a hash of everything that the tree serves.
func (t *Tree) contentHash() string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, s := range parts {
			_, _ = fmt.Fprintf(h, "%d:%s", len(s), s)
		}
	}
	var walk func([]TreeItem)
	walk = func(items []TreeItem) {
		write("[")
		for _, it := range items {
			write(it.Path, it.Title, fmt.Sprint(it.HasPage))
			walk(it.Items)
		}
		write("]")
	}
	walk(t.items)
	for _, name := range slices.Sorted(maps.Keys(t.pages)) {
		p := t.pages[name]
		write(p.Path, p.Title, p.Description, p.HTML, string(p.Markdown), p.Commit)
		for _, pr := range p.Problems {
			write(pr.String())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.images)) {
		write(name, string(t.images[name].Data))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// treeResolver checks the links and images of a tree's pages, and points
// them at the web UI's paths, or at the forge.
type treeResolver struct {
	root, folder string
	opts         TreeOptions
	// files and dirs are the binding's files and folders, from the
	// repository's root.
	files, dirs map[string]bool
	pages       map[string]*treePage
	images      map[string]File
}

// inRoot returns the path from the tree's top of p, a path from the
// repository's root, and whether it's in the tree.
func (r *treeResolver) inRoot(p string) (string, bool) {
	if r.root == "" {
		if p == "." {
			return "", true
		}
		return p, true
	}
	if p == strings.TrimSuffix(r.root, "/") {
		return "", true
	}
	if rel, ok := strings.CutPrefix(p, r.root); ok {
		return rel, true
	}
	return "", false
}

// inFolder reports whether p, from the repository's root, is in the
// binding's folder, whose files the resolver knows.
func (r *treeResolver) inFolder(p string) bool {
	return r.folder == "" || p+"/" == r.folder || strings.HasPrefix(p, r.folder)
}

// link returns the web UI's path of the tree's page or image at rel.
func (r *treeResolver) link(rel string) string {
	if r.opts.Link == nil {
		return ""
	}
	return r.opts.Link(rel)
}

// forge returns the forge's URL of the file or folder at p.
func (r *treeResolver) forge(p string, dir bool) string {
	if r.opts.Forge == nil {
		return ""
	}
	return r.opts.Forge(p, dir)
}

// resolveLinks checks the page's links and images, and points them at the
// web UI's paths, or the forge.
func (r *treeResolver) resolveLinks(tp *treePage) {
	p := tp.src
	_ = ast.Walk(p.doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		line := func() int { return p.line(positionOf(n)) }
		switch n := n.(type) {
		case *ast.Link:
			href, problem := r.resolve(p, string(n.Destination), false)
			if problem != "" {
				tp.ps.add(p.file, line(), "%s", problem)
			}
			n.Destination = []byte(href)
		case *ast.Image:
			href, problem := r.resolve(p, string(n.Destination), true)
			if problem != "" {
				tp.ps.add(p.file, line(), "%s", problem)
			}
			n.Destination = []byte(href)
		case *ast.AutoLink:
			if u := string(n.URL(p.src)); !external(u) {
				tp.ps.add(p.file, line(), "links to %s, which isn't an http, https or mailto address", u)
			}
		}
		return ast.WalkContinue, nil
	})
}

// withFragment returns href with the fragment, if there's one.
func withFragment(href, fragment string) string {
	if fragment == "" || href == "" {
		return href
	}
	return href + "#" + fragment
}

// resolve returns where a link or an image of the page with dest goes, and
// a problem, or "". A broken link still goes where it would be on the forge,
// if anywhere; a broken image goes nowhere.
func (r *treeResolver) resolve(p *pageSource, dest string, image bool) (string, string) {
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
			return "", fmt.Sprintf("shows the image %s, from outside the repository: the docs show the images of their folder", dest)
		}
		if !external(dest) {
			return "", fmt.Sprintf("links to %s, which isn't an http, https or mailto address", dest)
		}
		return dest, ""
	case u.Path == "" && strings.HasPrefix(dest, tabPrefix):
		return "", fmt.Sprintf("links to %s, which only a tab's heading may: a heading of the page's own, "+
			"not in a list or a quote, whose only content is the link", dest)
	case u.Path == "":
		if !p.ids[u.Fragment] {
			return "", fmt.Sprintf("links to #%s, which isn't a heading of this page", u.Fragment)
		}
		return "#" + u.Fragment, ""
	}
	// A path from the repository's root, as on the forges, or relative to
	// the page's folder.
	var target string
	if strings.HasPrefix(u.Path, "/") {
		target = path.Clean(strings.TrimLeft(u.Path, "/"))
	} else {
		target = path.Join(path.Dir(p.file), u.Path)
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		return "", fmt.Sprintf("%s %s, which is outside the repository", what, dest)
	}
	if image {
		return r.image(dest, target)
	}
	rel, inTree := r.inRoot(target)
	if inTree {
		page := rel
		if path.Base(rel) == PageFile {
			page = pagePathOf(rel)
		}
		if tp, ok := r.pages[page]; ok {
			if u.Fragment != "" && !tp.src.ids[u.Fragment] {
				return withFragment(r.link(page), u.Fragment),
					fmt.Sprintf("links to %s, but %s has no heading #%s", dest, tp.src.file, u.Fragment)
			}
			return withFragment(r.link(page), u.Fragment), ""
		}
		if _, ok := r.images[rel]; ok {
			return r.link(rel), ""
		}
	}
	switch {
	case target == ".":
		return r.forge("", true), ""
	case r.files[target]:
		return withFragment(r.forge(target, false), u.Fragment), ""
	case r.dirs[target]:
		return r.forge(target, true), ""
	case r.inFolder(target):
		return r.forge(target, strings.HasSuffix(u.Path, "/")),
			fmt.Sprintf("links to %s, which isn't in the repository at the synced commit", dest)
	}
	// Elsewhere in the repository, which the binding doesn't read.
	return withFragment(r.forge(target, strings.HasSuffix(u.Path, "/")), u.Fragment), ""
}

// image returns where an image of the tree goes, and a problem, or "".
func (r *treeResolver) image(dest, target string) (string, string) {
	rel, inTree := r.inRoot(target)
	_, served := TreeImageType(target)
	switch {
	case strings.EqualFold(path.Ext(target), ".svg"):
		return "", fmt.Sprintf("shows the image %s, an SVG, which the docs don't show: use PNG, JPEG, GIF or WebP", dest)
	case !inTree:
		return "", fmt.Sprintf("shows the image %s, which isn't in the docs' folder %s", dest, r.root)
	case !served:
		return "", fmt.Sprintf("shows the image %s, which isn't PNG, JPEG, GIF or WebP", dest)
	}
	if _, ok := r.images[rel]; !ok {
		return "", fmt.Sprintf("shows the image %s, which isn't in the repository at the synced commit", dest)
	}
	return r.link(rel), ""
}
