package docs

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Tabs are Microsoft Learn's, DocFX's syntax: a heading whose only content
// is a link to #tab/<id> starts a tab, whose label is the link's text, such
// as "#### [Web UI](#tab/ui)". The tab headings of one level that follow
// each other, each with its content, make a group, which ends at a line of
// "---", which the group takes, at a heading of its level or higher, or at
// the page's end. On GitHub, a group reads as its headings, then a rule.
// Only the page's own blocks are tabs: not those in a list or a quote.

// tabPrefix starts the destination of a tab heading's link.
const tabPrefix = "#tab/"

// tabID is what a tab's id may be.
var tabID = regexp.MustCompile(`^[a-z0-9-]+$`)

// kindTabs and kindTab are the kinds of a group of tabs and of a tab.
var (
	kindTabs = ast.NewNodeKind("Tabs")
	kindTab  = ast.NewNodeKind("Tab")
)

// tabsNode is a group of tabs: its children are its tabNodes.
type tabsNode struct {
	ast.BaseBlock
	// index counts the page's groups from 1, which the ids of its tabs'
	// elements have.
	index int
	// heading is the heading above the group, whose text names its list
	// of tabs, or nil.
	heading *ast.Heading
}

func (n *tabsNode) Kind() ast.NodeKind { return kindTabs }

func (n *tabsNode) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// tabNode is a tab, whose children are its content's blocks.
type tabNode struct {
	ast.BaseBlock
	// id is the tab's id, "ui" for #tab/ui, and label its link's text.
	id, label string
	// pos is where its heading starts in the source.
	pos int
}

func (n *tabNode) Kind() ast.NodeKind { return kindTab }

func (n *tabNode) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// parseProblem is a problem that parsing found, at a position of the
// source; read adds it with its line.
type parseProblem struct {
	pos int
	msg string
}

// parseProblemsKey holds a parse's problems in its parser.Context.
var parseProblemsKey = parser.NewContextKey()

// addParseProblem adds a problem at pos to the parse's context.
func addParseProblem(pc parser.Context, pos int, format string, args ...any) {
	ps, _ := pc.Get(parseProblemsKey).([]parseProblem)
	pc.Set(parseProblemsKey, append(ps, parseProblem{pos: pos, msg: fmt.Sprintf(format, args...)}))
}

// tabHeading returns the link to #tab/ of a heading, if it has one, and
// whether the link is all that the heading holds.
func tabHeading(h *ast.Heading) (link *ast.Link, alone bool) {
	for c := h.FirstChild(); c != nil; c = c.NextSibling() {
		if l, ok := c.(*ast.Link); ok && strings.HasPrefix(string(l.Destination), tabPrefix) {
			return l, h.ChildCount() == 1
		}
	}
	return nil, false
}

// tabsTransformer turns the page's tab headings, with what follows each,
// into groups of tabs, and adds a problem for each mistake in them.
type tabsTransformer struct{}

func (tabsTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	var (
		group   *tabsNode
		tab     *tabNode
		level   int
		ids     map[string]bool
		heading *ast.Heading
		groups  int
	)
	checkEmpty := func() {
		if tab != nil && tab.ChildCount() == 0 {
			addParseProblem(pc, tab.pos, "has a tab, %q, with nothing in it", tab.label)
		}
	}
	end := func() {
		if group == nil {
			return
		}
		checkEmpty()
		if group.ChildCount() == 1 {
			only := group.FirstChild().(*tabNode)
			addParseProblem(pc, only.pos, "has a group of one tab, %q: tabs come two or more to a group", only.label)
		}
		group, tab = nil, nil
	}
	for n := doc.FirstChild(); n != nil; {
		next := n.NextSibling()
		h, isHeading := n.(*ast.Heading)
		var link *ast.Link
		alone := false
		if isHeading {
			link, alone = tabHeading(h)
		}
		switch {
		case link != nil && group != nil && h.Level > level:
			addParseProblem(pc, startOf(h), "has tabs inside the tab %q, which the docs don't nest", tab.label)
			tab.AppendChild(tab, n)
		case link != nil:
			if group == nil || h.Level < level {
				end()
				groups++
				group = &tabsNode{index: groups, heading: heading}
				level, ids = h.Level, map[string]bool{}
				doc.InsertBefore(doc, h, group)
			} else {
				checkEmpty()
			}
			tab = newTab(h, link, alone, ids, src, pc)
			group.AppendChild(group, tab)
			doc.RemoveChild(doc, h)
		case group != nil && n.Kind() == ast.KindThematicBreak:
			end()
			doc.RemoveChild(doc, n)
		case group != nil && isHeading && h.Level <= level:
			if h.Level == 2 && setext(h, src) {
				addParseProblem(pc, startOf(h), "ends the tabs with a heading, which the line of --- right below a paragraph makes: "+
					"leave a blank line before the --- that ends the tabs")
			}
			end()
			heading = h
		case group != nil:
			if isHeading {
				addParseProblem(pc, startOf(h), "has a heading inside the tab %q: a tab holds no headings, so end the tabs before it, with a line of ---", tab.label)
			}
			tab.AppendChild(tab, n)
		case isHeading:
			heading = h
		}
		n = next
	}
	end()
}

// newTab returns the tab that the heading h starts, with link, and adds
// the problems of its heading.
func newTab(h *ast.Heading, link *ast.Link, alone bool, ids map[string]bool, src []byte, pc parser.Context) *tabNode {
	id := strings.TrimPrefix(string(link.Destination), tabPrefix)
	t := &tabNode{id: id, label: textOf(link, src), pos: startOf(h)}
	switch {
	case h.Level == 1:
		addParseProblem(pc, t.pos, "has a tab with a # heading, which only the title is: a tab's heading is ## or below")
	case !alone:
		addParseProblem(pc, t.pos, "has a heading with a link to %s%s and more: a tab's heading is the link alone, such as [Web UI](#tab/ui)", tabPrefix, id)
	case !tabID.MatchString(id):
		addParseProblem(pc, t.pos, "has a tab %s%s, whose id isn't lowercase letters, digits and hyphens", tabPrefix, id)
	case t.label == "":
		addParseProblem(pc, t.pos, "has a tab %s%s without a label: the link's text is the tab's label", tabPrefix, id)
	case ids[id]:
		addParseProblem(pc, t.pos, "has a second tab %s%s in a group: each tab of a group has an id of its own", tabPrefix, id)
	}
	ids[id] = true
	return t
}

// setext reports whether h is a setext heading, a paragraph underlined
// with --- or ===, rather than one that starts with #.
func setext(h *ast.Heading, src []byte) bool {
	if h.Lines().Len() == 0 {
		return false
	}
	start := h.Lines().At(0).Start
	lineStart := bytes.LastIndexByte(src[:start], '\n') + 1
	return !bytes.HasPrefix(bytes.TrimLeft(src[lineStart:start], " "), []byte("#"))
}

// tabs renders a group of tabs: the list of its tabs, hidden, which
// the doc-tabs element (the web UI's script) shows; then each tab's panel,
// with its label above its content. Without the script, every panel shows,
// one after the other, each under its label.
func (docRenderer) tabs(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	g := n.(*tabsNode)
	if !entering {
		_, _ = w.WriteString("</doc-tabs>\n")
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString(`<doc-tabs class="doc-tabs"><div role="tablist" class="doc-tablist"`)
	if g.heading != nil {
		if label, ok := g.heading.AttributeString("data-text"); ok {
			if s, ok := label.(string); ok && s != "" {
				_, _ = fmt.Fprintf(w, ` aria-label="%s"`, html.EscapeString(s))
			}
		}
	}
	_, _ = w.WriteString(" hidden>")
	for c := g.FirstChild(); c != nil; c = c.NextSibling() {
		t := c.(*tabNode)
		id := tabElementID(g, t)
		_, _ = fmt.Fprintf(w, `<button type="button" role="tab" id="%s:tab" aria-controls="%s" data-tab="%s">%s</button>`,
			html.EscapeString(id), html.EscapeString(id), html.EscapeString(t.id), html.EscapeString(t.label))
	}
	_, _ = w.WriteString("</div>\n")
	return ast.WalkContinue, nil
}

// tab renders a tab's panel, with its label, which the script hides.
func (docRenderer) tab(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	t := n.(*tabNode)
	if !entering {
		_, _ = w.WriteString("</div>\n")
		return ast.WalkContinue, nil
	}
	g := t.Parent().(*tabsNode)
	_, _ = fmt.Fprintf(w, `<div id="%s" class="doc-tab" data-tab="%s"><p class="doc-tab-label">%s</p>`+"\n",
		html.EscapeString(tabElementID(g, t)), html.EscapeString(t.id), html.EscapeString(t.label))
	return ast.WalkContinue, nil
}

// tabElementID returns the id of a tab's panel, "tab:1:ui"; its tab's is
// the same with ":tab". A heading's id never has a colon, so they can't
// clash.
func tabElementID(g *tabsNode, t *tabNode) string {
	return fmt.Sprintf("tab:%d:%s", g.index, t.id)
}
