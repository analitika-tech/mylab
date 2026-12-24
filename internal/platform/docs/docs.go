// Package docs loads, checks, renders and searches a bundle of the served
// docs (DOC-01, DESIGN §2.2 P28): Markdown pages, with nav.yaml for their
// order, and their images, as docs/site holds them. The master serves its
// version's bundle through the API, and internal/web's tests use the
// fixtures (Fixtures).
//
// A bundle is checked and rendered at once, when Load reads it: every page
// into HTML for the web UI, its headings, breadcrumbs and neighbors, and the
// sections that search finds. A bundle with a problem isn't rendered at all,
// and Load lists every problem, with its file and line.
package docs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Format is the version of nav.yaml's format, and of the bundle's, that this
// renderer reads. A renderer that changes the format keeps reading the
// older ones, since the master serves the bundles of earlier versions too
// (REL-04).
const Format = 1

// Values are the instance's values, which a page names as %%name%%: they're
// filled in before a page is rendered, in its HTML and its Markdown alike.
type Values struct {
	// PublicURL is %%public_url%%, MYLAB_PUBLIC_URL, without a slash at
	// its end.
	PublicURL string
	// Version is %%version%%, the master's version.
	Version string
}

// value returns the value named name, and whether there's one.
func (v Values) value(name string) (string, bool) {
	switch name {
	case "public_url":
		return strings.TrimSuffix(v.PublicURL, "/"), true
	case "version":
		return v.Version, true
	}
	return "", false
}

// Options say how Load renders a bundle.
type Options struct {
	// Slug names the bundle's version in the web UI's paths, to which
	// the links between pages go: "current", or an earlier version's
	// "X.Y" (REL-04).
	Slug string
	// Values are the instance's values.
	Values Values
}

// Problem is what a bundle's check found wrong: in a file of the bundle,
// at a line, if it has one.
type Problem struct {
	// File is the file's path in the bundle, such as "guides/deploy.md"
	// or "nav.yaml", or "" for the bundle as a whole.
	File string
	// Line counts from 1, or is 0 when the problem has no line.
	Line    int
	Message string
}

func (p Problem) String() string {
	switch {
	case p.File == "":
		return p.Message
	case p.Line == 0:
		return p.File + ": " + p.Message
	}
	return fmt.Sprintf("%s:%d: %s", p.File, p.Line, p.Message)
}

// ProblemsError is the error of a bundle that fails its checks.
type ProblemsError struct {
	// Problems are in the order of the files' paths, then of their lines.
	Problems []Problem
}

func (e *ProblemsError) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return fmt.Sprintf("docs: %d problems:\n%s", len(e.Problems), strings.Join(lines, "\n"))
}

// problems collects the problems of a check.
type problems []Problem

func (ps *problems) add(file string, line int, format string, args ...any) {
	*ps = append(*ps, Problem{File: file, Line: line, Message: fmt.Sprintf(format, args...)})
}

// err returns the problems as a *ProblemsError, sorted, or nil if there are
// none.
func (ps problems) err() error {
	if len(ps) == 0 {
		return nil
	}
	sorted := slices.Clone(ps)
	slices.SortStableFunc(sorted, func(a, b Problem) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		return a.Line - b.Line
	})
	return &ProblemsError{Problems: sorted}
}

// Check returns the problems of the bundle in fsys, which Load would
// refuse it for: make check runs it on docs/site.
func Check(fsys fs.FS) []Problem {
	_, err := Load(fsys, Options{Slug: "current", Values: Values{PublicURL: "https://mylab.example.com", Version: "0.0.0"}})
	if err == nil {
		return nil
	}
	if pe, ok := errors.AsType[*ProblemsError](err); ok {
		return pe.Problems
	}
	return []Problem{{Message: err.Error()}}
}

// Bundle is a version's docs, checked and rendered: its navigation, its
// pages, its images, and its search index.
type Bundle struct {
	nav   Nav
	pages map[string]*Page
	files map[string]File
	// hash names the bundle's rendered content, for ETags: it changes
	// whenever anything that the bundle serves does.
	hash   string
	search *index
}

// Nav is a bundle's navigation, as nav.yaml orders it.
type Nav struct {
	// Title is the docs' title, such as "myLab".
	Title    string
	Sections []NavSection
}

// NavSection is a section of the navigation: a caption, and its pages.
type NavSection struct {
	Title string
	Pages []NavPage
}

// NavPage is a page in the navigation, with its children.
type NavPage struct {
	// Path is the page's path, without .md, such as
	// "guides/deploy-a-stack".
	Path  string
	Title string
	Pages []NavPage
}

// Page is a page, rendered.
type Page struct {
	// Path is the page's path, without .md.
	Path string
	// Title is the front matter's title, or else the page's # heading.
	Title string
	// Description is the front matter's description, one sentence, or "".
	Description string
	// HTML is the page's content for the web UI, without its title: the
	// design system's markup (docs/GUIDE.md), with the links between
	// pages going to the UI's /docs/{slug}/ paths.
	HTML string
	// Markdown is the page's source, with the instance's values filled
	// in.
	Markdown []byte
	// Headings are the page's headings below its title, ## and deeper, in
	// their order.
	Headings []Heading
	// Breadcrumbs lead to the page from the top: its section, whose Path
	// is "", then the pages above it in the navigation. The page itself
	// isn't one of them.
	Breadcrumbs []Link
	// Previous and Next are the pages before and after it in the
	// navigation's order, or nil at either end.
	Previous, Next *Link
}

// Heading is a heading of a page.
type Heading struct {
	// Level is 2 for ##, and so on.
	Level int
	// ID is the heading's id, as GitHub makes it, which a link's
	// fragment names.
	ID   string
	Text string
}

// Link is a page, or a section, which has no path, as a link shows it.
type Link struct {
	Path  string
	Title string
}

// File is an image of a bundle.
type File struct {
	Data        []byte
	ContentType string
}

// Nav returns the bundle's navigation.
func (b *Bundle) Nav() Nav { return b.nav }

// Page returns the page at path, without .md, and whether there's one.
func (b *Bundle) Page(p string) (*Page, bool) {
	page, ok := b.pages[p]
	return page, ok
}

// File returns the bundle's file at path, such as "images/flow.svg", and
// whether there's one.
func (b *Bundle) File(p string) (File, bool) {
	f, ok := b.files[p]
	return f, ok
}

// Pages returns the paths of the bundle's pages, in the navigation's order.
func (b *Bundle) Pages() []string {
	var out []string
	var walk func([]NavPage)
	walk = func(pages []NavPage) {
		for _, p := range pages {
			out = append(out, p.Path)
			walk(p.Pages)
		}
	}
	for _, s := range b.nav.Sections {
		walk(s.Pages)
	}
	return out
}

// ETag returns the ETag of what the bundle answers for key, such as a
// page's path and its form: it changes whenever the bundle's content
// does.
func (b *Bundle) ETag(key string) string {
	return etag(b.hash, key)
}

// Close frees the bundle's search index.
func (b *Bundle) Close() error {
	if b.search == nil {
		return nil
	}
	return b.search.close()
}

// etag returns a strong ETag of hash and key.
func etag(hash, key string) string {
	sum := sha256.Sum256([]byte(hash + "\x00" + key))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// pagePath returns the path of the page whose file is name, without .md.
func pagePath(name string) string {
	return strings.TrimSuffix(name, ".md")
}

// imageTypes are the types of a bundle's images, by extension. Only these
// are served, and the web UI shows them with <img> only, so an SVG's
// scripts never run.
var imageTypes = map[string]string{
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".webp": "image/webp",
}

// imageDir is the directory of a bundle's images.
const imageDir = "images"

// reservedPage reports whether p, a page's path, is one that a page can't
// have, since the web UI's routes take it: /docs/{version}/search, and the
// files below /docs/{version}/files/.
func reservedPage(p string) bool {
	return p == "search" || p == "files" || strings.HasPrefix(p, "files/")
}

// isImage reports whether name is an image of the bundle's images
// directory, by its place and its extension.
func isImage(name string) bool {
	_, ok := imageTypes[path.Ext(name)]
	return ok && strings.HasPrefix(name, imageDir+"/")
}
