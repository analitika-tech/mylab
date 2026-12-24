package docs

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
)

// RenderText renders Markdown that isn't a page of the docs, such as a
// note's description (UI-41), in the docs' dialect, and as safely as a
// company's pages, which myLab didn't write either:
//
//   - raw HTML isn't rendered, as on every page;
//   - a link goes to an http, https or mailto address, or to a heading of
//     the text itself; any other is its text, as is an autolink that isn't
//     one of those;
//   - an image is its description, since the text has no folder of images,
//     and the web UI's Content-Security-Policy loads none from elsewhere.
//
// Its headings start at h2, since the page has the h1: a text with #
// headings has each of its headings one level down. Their ids, and the
// links to them, start with idPrefix, such as "note-", so that they can't be
// the page's own. Text that isn't UTF-8 is rendered with � in place of what
// isn't. It returns the HTML, with the places of the web UI's icons and copy
// buttons, as a page's.
func RenderText(src []byte, idPrefix string) (string, error) {
	if !utf8.Valid(src) {
		src = []byte(strings.ToValidUTF8(string(src), "�"))
	}
	doc, _ := parse(src)
	var headings []*ast.Heading
	var codeBlocks, links, autoLinks, images []ast.Node
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			headings = append(headings, n)
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			codeBlocks = append(codeBlocks, n)
		case *ast.Link:
			links = append(links, n)
		case *ast.AutoLink:
			autoLinks = append(autoLinks, n)
		case *ast.Image:
			images = append(images, n)
		}
		return ast.WalkContinue, nil
	})

	shift := 0
	for _, h := range headings {
		if h.Level == 1 {
			shift = 1
		}
	}
	slugs := newSlugger()
	ids := map[string]bool{}
	for _, h := range headings {
		h.Level = min(h.Level+shift, 6)
		text := textOf(h, src)
		id := slugs.slug(text)
		ids[id] = true
		h.SetAttributeString("id", idPrefix+id)
		h.SetAttributeString("data-text", text)
	}
	// A heading's id never has a colon, so these can't be one.
	for i, n := range codeBlocks {
		n.SetAttributeString("id", fmt.Sprintf("code:%d", i+1))
	}

	for _, n := range links {
		l := n.(*ast.Link)
		dest := string(l.Destination)
		switch fragment, inPage := strings.CutPrefix(dest, "#"); {
		case external(dest):
		case inPage && ids[fragment]:
			l.Destination = []byte("#" + idPrefix + fragment)
		default:
			unwrap(l)
		}
	}
	for _, n := range autoLinks {
		a := n.(*ast.AutoLink)
		if a.AutoLinkType == ast.AutoLinkEmail || external(string(a.URL(src))) {
			continue
		}
		a.Parent().ReplaceChild(a.Parent(), a, ast.NewString(a.Label(src)))
	}
	for _, n := range images {
		unwrap(n)
	}
	return render(src, doc)
}

// unwrap puts the children of n, such as a link's text, in its place.
func unwrap(n ast.Node) {
	parent := n.Parent()
	for c := n.FirstChild(); c != nil; {
		next := c.NextSibling()
		parent.InsertBefore(parent, n, c)
		c = next
	}
	parent.RemoveChild(parent, n)
}
