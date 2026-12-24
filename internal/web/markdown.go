package web

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// markdown renders the Markdown documents that the API makes, such as a
// project's inventory, CommonMark with tables, for the class document
// (docs/GUIDE.md). Whatever a document holds, raw HTML and images aren't
// rendered, and a link is one only to http, https, or a place in the page
// itself: the rest stays text, or is left out. It links nothing by itself, such
// as an address in the text.
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.Table),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(
		// Before goldmark's own, at 1000, and its tables', at 500.
		util.Prioritized(documentRenderer{}, 100),
	)),
)

// renderMarkdown returns the document as HTML.
func renderMarkdown(md []byte) (string, error) {
	var b bytes.Buffer
	if err := markdown.Convert(md, &b); err != nil {
		return "", fmt.Errorf("web: render a Markdown document: %w", err)
	}
	return b.String(), nil
}

// documentRenderer renders what goldmark renders otherwise, or not at all.
type documentRenderer struct{}

func (r documentRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, r.heading)
	reg.Register(ast.KindLink, r.link)
	reg.Register(ast.KindAutoLink, r.autoLink)
	reg.Register(ast.KindImage, r.image)
	reg.Register(ast.KindRawHTML, r.nothing)
	reg.Register(ast.KindHTMLBlock, r.nothing)
	reg.Register(extast.KindTable, r.table)
	reg.Register(extast.KindTableCell, r.cell)
}

// heading renders a heading one level down: the page has the h1.
func (documentRenderer) heading(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	level := min(n.(*ast.Heading).Level+1, 6)
	if entering {
		_, _ = fmt.Fprintf(w, "<h%d>", level)
	} else {
		_, _ = fmt.Fprintf(w, "</h%d>\n", level)
	}
	return ast.WalkContinue, nil
}

// allowedLink returns the link's destination, for an href, and whether the
// document may link there: to http, https, or the page's own.
func allowedLink(dest []byte) (string, bool) {
	s := string(util.URLEscape(dest, true))
	if strings.HasPrefix(s, "#") {
		return s, true
	}
	u, err := url.Parse(s)
	return s, err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// link renders a link, or its text alone when the document may not link there.
func (documentRenderer) link(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	href, ok := allowedLink(n.(*ast.Link).Destination)
	switch {
	case !ok:
	case entering:
		_, _ = fmt.Fprintf(w, `<a href="%s" class="link">`, util.EscapeHTML([]byte(href)))
	default:
		_, _ = w.WriteString("</a>")
	}
	return ast.WalkContinue, nil
}

// autoLink renders an address in angle brackets, as link does.
func (documentRenderer) autoLink(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	a := n.(*ast.AutoLink)
	label := util.EscapeHTML(a.Label(source))
	if href, ok := allowedLink(a.URL(source)); ok && a.AutoLinkType == ast.AutoLinkURL {
		_, _ = fmt.Fprintf(w, `<a href="%s" class="link">%s</a>`, util.EscapeHTML([]byte(href)), label)
	} else {
		_, _ = w.Write(label)
	}
	return ast.WalkContinue, nil
}

// image renders an image's description, which is its children, as text.
func (documentRenderer) image(util.BufWriter, []byte, ast.Node, bool) (ast.WalkStatus, error) {
	return ast.WalkContinue, nil
}

// nothing leaves raw HTML out.
func (documentRenderer) nothing(util.BufWriter, []byte, ast.Node, bool) (ast.WalkStatus, error) {
	return ast.WalkSkipChildren, nil
}

// table renders a table on a panel of its own, which scrolls when the table is
// wider.
func (documentRenderer) table(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<div class=\"panel overflow-x-auto\">\n<table class=\"table\">\n")
	} else {
		_, _ = w.WriteString("</table>\n</div>\n")
	}
	return ast.WalkContinue, nil
}

// proseLength is from how many characters on a cell with text, and not only
// code, wraps, as a sentence or a list of names does, in a column that doesn't
// shrink to its longest word. A shorter one stays on one line.
const proseLength = 40

// isProse reports whether a cell has text, beside its code, and is that long.
func isProse(cell ast.Node, source []byte) bool {
	length, text := 0, false
	_ = ast.Walk(cell, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := n.(*ast.Text); ok && entering {
			length += len(t.Segment.Value(source))
			text = text || n.Parent().Kind() != ast.KindCodeSpan
		}
		return ast.WalkContinue, nil
	})
	return text && length >= proseLength
}

// cell renders a cell of a table: one of the header names its column.
func (documentRenderer) cell(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	header := n.Parent().Kind() == extast.KindTableHeader
	switch {
	case entering && header:
		_, _ = w.WriteString(`<th scope="col">`)
	case entering && isProse(n, source):
		_, _ = w.WriteString(`<td class="min-w-64 whitespace-normal">`)
	case entering:
		_, _ = w.WriteString("<td>")
	case header:
		_, _ = w.WriteString("</th>\n")
	default:
		_, _ = w.WriteString("</td>\n")
	}
	return ast.WalkContinue, nil
}
