package docs

import (
	"bytes"
	"fmt"
	"html"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	extast "github.com/yuin/goldmark/extension/ast"
)

// markdown is the dialect of the docs: CommonMark with GitHub's tables,
// strikethrough, autolinks and task lists, GitHub's alerts, which
// alertTransformer finds, and Microsoft Learn's tabs, which tabsTransformer
// finds (tabs.go). It runs without html.WithUnsafe, so raw HTML is never
// rendered, nor are javascript:, vbscript: and data: links, whatever a page
// holds; the checks refuse them anyway.
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithASTTransformers(
		util.Prioritized(alertTransformer{}, 100), util.Prioritized(tabsTransformer{}, 90))),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(docRenderer{}, 100))),
)

// parse parses a page's source, and returns the problems that parsing
// found, such as a tab without content.
func parse(src []byte) (ast.Node, []parseProblem) {
	pc := parser.NewContext()
	doc := markdown.Parser().Parse(text.NewReader(src), parser.WithContext(pc))
	ps, _ := pc.Get(parseProblemsKey).([]parseProblem)
	return doc, ps
}

// render renders a page's tree, which prepare and resolve made ready.
func render(src []byte, doc ast.Node) (string, error) {
	var b bytes.Buffer
	if err := markdown.Renderer().Render(&b, src, doc); err != nil {
		return "", fmt.Errorf("docs: render: %w", err)
	}
	return b.String(), nil
}

// alertKind is a kind of GitHub's alerts, and the design system's notice
// that shows it (docs/GUIDE.md).
type alertKind struct {
	// title is what the notice says first, such as "Note".
	title string
	// class is the notice's class, such as notice-info.
	class string
	// icon names the notice's icon, Carbon's, and iconClass its color:
	// the web UI puts the icon where the HTML has its placeholder.
	icon, iconClass string
}

// alertKinds are GitHub's alerts, by their marker.
var alertKinds = map[string]alertKind{
	"[!NOTE]":      {title: "Note", class: "notice-info", icon: "information--filled", iconClass: "text-info"},
	"[!TIP]":       {title: "Tip", class: "notice-success", icon: "checkmark--filled", iconClass: "text-success"},
	"[!IMPORTANT]": {title: "Important", class: "notice-info", icon: "information--filled", iconClass: "text-info"},
	"[!WARNING]":   {title: "Warning", class: "notice-warning", icon: "warning--alt--filled", iconClass: "text-warning"},
	"[!CAUTION]":   {title: "Caution", class: "notice-error", icon: "error--filled", iconClass: "text-danger"},
}

// kindAlert is the kind of an alert's node.
var kindAlert = ast.NewNodeKind("Alert")

// alertNode is a GitHub alert: a block quote whose first line is a marker,
// such as [!NOTE], which the node holds in place of the quote, with the
// quote's content but the marker.
type alertNode struct {
	ast.BaseBlock
	kind alertKind
}

func (n *alertNode) Kind() ast.NodeKind { return kindAlert }

func (n *alertNode) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// alertTransformer turns the block quotes that are GitHub's alerts into
// alertNodes. A marker is the quote's first line, alone on it.
type alertTransformer struct{}

func (alertTransformer) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	src := reader.Source()
	var quotes []*ast.Blockquote
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if q, ok := n.(*ast.Blockquote); ok && entering {
			quotes = append(quotes, q)
		}
		return ast.WalkContinue, nil
	})
	for _, q := range quotes {
		p, ok := q.FirstChild().(*ast.Paragraph)
		if !ok || p.Lines().Len() == 0 {
			continue
		}
		first := p.Lines().At(0)
		kind, ok := alertKinds[strings.ToUpper(strings.TrimSpace(string(first.Value(src))))]
		if !ok {
			continue
		}
		// The marker's inline nodes are those that start on its line.
		for c := p.FirstChild(); c != nil; {
			next := c.NextSibling()
			if start := startOf(c); start >= 0 && start >= first.Stop {
				break
			}
			p.RemoveChild(p, c)
			c = next
		}
		if p.ChildCount() == 0 {
			q.RemoveChild(q, p)
		} else {
			// The paragraph's lines start after the marker's.
			lines := text.NewSegments()
			for i := 1; i < p.Lines().Len(); i++ {
				lines.Append(p.Lines().At(i))
			}
			p.SetLines(lines)
		}
		alert := &alertNode{kind: kind}
		for c := q.FirstChild(); c != nil; {
			next := c.NextSibling()
			alert.AppendChild(alert, c)
			c = next
		}
		q.Parent().ReplaceChild(q.Parent(), q, alert)
	}
}

// startOf returns where n starts in the source, or -1 when it can't tell.
func startOf(n ast.Node) int {
	if t, ok := n.(*ast.Text); ok {
		return t.Segment.Start
	}
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		return n.Lines().At(0).Start
	}
	if p := n.Pos(); p >= 0 {
		return p
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if p := startOf(c); p >= 0 {
			return p
		}
	}
	return -1
}

// positionOf returns where n starts, or where the nearest node around it
// does.
func positionOf(n ast.Node) int {
	for ; n != nil; n = n.Parent() {
		if p := startOf(n); p >= 0 {
			return p
		}
	}
	return 0
}

// docRenderer renders what the docs render otherwise than goldmark: their
// headings, with their links to themselves; code blocks, highlighted, with
// the place of their copy button; tables, on a panel that scrolls; alerts,
// as notices; tabs (tabs.go); and raw HTML, not at all.
type docRenderer struct{}

func (r docRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, r.heading)
	reg.Register(ast.KindFencedCodeBlock, r.codeBlock)
	reg.Register(ast.KindCodeBlock, r.codeBlock)
	reg.Register(ast.KindRawHTML, r.nothing)
	reg.Register(ast.KindHTMLBlock, r.nothing)
	reg.Register(extast.KindTable, r.table)
	reg.Register(kindAlert, r.alert)
	reg.Register(kindTabs, r.tabs)
	reg.Register(kindTab, r.tab)
}

// heading renders a heading with its id, and a link to itself, which the
// design system shows on hover and on focus.
func (docRenderer) heading(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	h := n.(*ast.Heading)
	id, _ := h.AttributeString("id")
	ids, _ := id.(string)
	if entering {
		_, _ = fmt.Fprintf(w, `<h%d id="%s">`, h.Level, html.EscapeString(ids))
		return ast.WalkContinue, nil
	}
	label, _ := h.AttributeString("data-text")
	labels, _ := label.(string)
	_, _ = fmt.Fprintf(w, `<a href="#%s" class="doc-anchor" aria-label="Permalink: %s">#</a></h%d>`+"\n",
		html.EscapeString(ids), html.EscapeString(labels), h.Level)
	return ast.WalkContinue, nil
}

// codeBlock renders a code block, highlighted for its language, with its
// id, which its copy button names: the web UI puts the button where the
// empty copy-button element is.
func (docRenderer) codeBlock(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	id, _ := n.AttributeString("id")
	ids, _ := id.(string)
	lang := ""
	if f, ok := n.(*ast.FencedCodeBlock); ok {
		lang = string(f.Language(src))
	}
	var code strings.Builder
	for i := range n.Lines().Len() {
		line := n.Lines().At(i)
		code.Write(line.Value(src))
	}
	_, _ = fmt.Fprintf(w, `<div class="doc-code"><pre id="%s" tabindex="0"><code`, html.EscapeString(ids))
	if lang != "" {
		_, _ = fmt.Fprintf(w, ` data-language="%s"`, html.EscapeString(lang))
	}
	_, _ = w.WriteString(">")
	highlight(w, lang, code.String())
	_, _ = fmt.Fprintf(w, "</code></pre><copy-button for=\"%s\"></copy-button></div>\n", html.EscapeString(ids))
	return ast.WalkSkipChildren, nil
}

// table renders a table as the design system's data table, on a panel of
// its own, which scrolls when the table is wider than the page.
func (docRenderer) table(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<div class=\"panel overflow-x-auto\">\n<table class=\"table\">\n")
	} else {
		_, _ = w.WriteString("</table>\n</div>\n")
	}
	return ast.WalkContinue, nil
}

// alert renders an alert as the design system's notice: its icon's
// placeholder, which the web UI fills, then its title and its content.
func (docRenderer) alert(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	a := n.(*alertNode)
	if entering {
		_, _ = fmt.Fprintf(w, `<div class="notice %s doc-notice" role="note"><span data-icon="%s" class="%s"></span><div><p class="doc-notice-title">%s</p>`+"\n",
			a.kind.class, a.kind.icon, a.kind.iconClass, a.kind.title)
	} else {
		_, _ = w.WriteString("</div></div>\n")
	}
	return ast.WalkContinue, nil
}

// nothing leaves raw HTML out. The checks refuse it, so a bundle that
// renders has none.
func (docRenderer) nothing(util.BufWriter, []byte, ast.Node, bool) (ast.WalkStatus, error) {
	return ast.WalkSkipChildren, nil
}

// textOf returns the text of n, as search indexes it and a heading's id is
// made of: its words, without markup, with each block on lines of its own.
func textOf(n ast.Node, src []byte) string {
	var b strings.Builder
	writeText(&b, n, src)
	return strings.TrimSpace(b.String())
}

func writeText(b *strings.Builder, n ast.Node, src []byte) {
	switch n := n.(type) {
	case *ast.Text:
		b.Write(n.Segment.Value(src))
		if n.SoftLineBreak() || n.HardLineBreak() {
			b.WriteByte(' ')
		}
		return
	case *ast.String:
		b.Write(n.Value)
		return
	case *ast.AutoLink:
		b.Write(n.Label(src))
		return
	case *ast.RawHTML, *ast.HTMLBlock:
		return
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		for i := range n.Lines().Len() {
			line := n.Lines().At(i)
			b.Write(line.Value(src))
		}
		b.WriteByte('\n')
		return
	case *tabNode:
		b.WriteString(n.label)
		b.WriteByte('\n')
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		writeText(b, c, src)
		if c.Type() == ast.TypeBlock {
			b.WriteByte('\n')
		} else if _, ok := c.(*extast.TableCell); ok {
			b.WriteByte(' ')
		}
	}
}
