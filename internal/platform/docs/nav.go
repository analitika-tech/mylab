package docs

import (
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// navFile is the name of a bundle's navigation.
const navFile = "nav.yaml"

// maxDepth is how deep pages nest in the navigation: a page, its children,
// and theirs.
const maxDepth = 3

// navEntry is a page that nav.yaml lists, before the page is read.
type navEntry struct {
	// file is the page's file, such as "guides/deploy.md".
	file string
	line int
	// parents are the files of the pages above it, from the top.
	parents []string
	// section is the index of its section.
	section  int
	children []*navEntry
}

// navSource is nav.yaml, read: the title, the sections' titles, and their
// pages, in order.
type navSource struct {
	title    string
	sections []navSectionSource
	// entries are every page that it lists, in the navigation's order.
	entries []*navEntry
}

type navSectionSource struct {
	title string
	pages []*navEntry
}

// parseNav reads nav.yaml, and adds its problems to ps. It returns nil when
// the file can't be read as a navigation at all.
func parseNav(src []byte, ps *problems) *navSource {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		ps.add(navFile, yamlErrorLine(err), "isn't valid YAML: %v", err)
		return nil
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		ps.add(navFile, 1, "must be a mapping with format, title and sections")
		return nil
	}
	root := doc.Content[0]
	fields := mapping(root, ps, "format", "title", "sections")
	format, ok := fields["format"]
	switch {
	case !ok:
		ps.add(navFile, root.Line, "has no format: it starts with format: %d", Format)
		return nil
	case format.Kind != yaml.ScalarNode || format.Value != strconv.Itoa(Format):
		ps.add(navFile, format.Line, "has format %q, which this renderer doesn't read: it reads format %d", format.Value, Format)
		return nil
	}
	nav := &navSource{}
	if t, ok := fields["title"]; !ok || t.Kind != yaml.ScalarNode || strings.TrimSpace(t.Value) == "" {
		ps.add(navFile, root.Line, "has no title, such as title: myLab")
	} else {
		nav.title = strings.TrimSpace(t.Value)
	}
	sections, ok := fields["sections"]
	if !ok || sections.Kind != yaml.SequenceNode || len(sections.Content) == 0 {
		ps.add(navFile, root.Line, "has no sections: a list of sections, each with a title and its pages")
		return nav
	}
	for i, s := range sections.Content {
		if s.Kind != yaml.MappingNode {
			ps.add(navFile, s.Line, "a section must be a mapping with a title and pages")
			continue
		}
		sf := mapping(s, ps, "title", "pages")
		sec := navSectionSource{}
		if t, ok := sf["title"]; !ok || t.Kind != yaml.ScalarNode || strings.TrimSpace(t.Value) == "" {
			ps.add(navFile, s.Line, "a section has no title")
		} else {
			sec.title = strings.TrimSpace(t.Value)
		}
		pages, ok := sf["pages"]
		if !ok || pages.Kind != yaml.SequenceNode || len(pages.Content) == 0 {
			ps.add(navFile, s.Line, "the section %q has no pages", sec.title)
		} else {
			sec.pages = nav.entriesOf(pages, nil, i, ps)
		}
		nav.sections = append(nav.sections, sec)
	}
	return nav
}

// entriesOf reads the pages of a sequence, below parents, in the section
// with index section.
func (nav *navSource) entriesOf(seq *yaml.Node, parents []string, section int, ps *problems) []*navEntry {
	var out []*navEntry
	for _, n := range seq.Content {
		e := &navEntry{line: n.Line, parents: parents, section: section}
		var children *yaml.Node
		switch n.Kind {
		case yaml.ScalarNode:
			e.file = n.Value
		case yaml.MappingNode:
			f := mapping(n, ps, "path", "pages")
			p, ok := f["path"]
			if !ok || p.Kind != yaml.ScalarNode {
				ps.add(navFile, n.Line, "an entry with children has a path: the page's file")
				continue
			}
			e.file = p.Value
			if c, ok := f["pages"]; ok {
				if c.Kind != yaml.SequenceNode || len(c.Content) == 0 {
					ps.add(navFile, c.Line, "the pages of %s must be a list of pages", e.file)
				} else {
					children = c
				}
			}
		default:
			ps.add(navFile, n.Line, "an entry must be a page's file, or a mapping with path and pages")
			continue
		}
		if !strings.HasSuffix(e.file, ".md") {
			ps.add(navFile, n.Line, "the entry %q isn't a page: a page's file ends in .md", e.file)
			continue
		}
		nav.entries = append(nav.entries, e)
		if children != nil {
			if len(parents)+1 >= maxDepth {
				ps.add(navFile, children.Line, "the pages of %s are too deep: pages nest %d levels at most", e.file, maxDepth)
			} else {
				e.children = nav.entriesOf(children, append(slicesClone(parents), e.file), section, ps)
			}
		}
		out = append(out, e)
	}
	return out
}

// mapping returns the values of a mapping's keys, and adds a problem for a
// key that isn't one of known.
func mapping(n *yaml.Node, ps *problems, known ...string) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		ok := false
		for _, name := range known {
			ok = ok || k.Value == name
		}
		if !ok {
			ps.add(navFile, k.Line, "has the key %q, which isn't one of %s", k.Value, strings.Join(known, ", "))
			continue
		}
		out[k.Value] = v
	}
	return out
}

func slicesClone(s []string) []string {
	return append([]string(nil), s...)
}

// yamlErrorLine returns the line that a YAML error names, or 0.
func yamlErrorLine(err error) int {
	msg := err.Error()
	_, after, ok := strings.Cut(msg, "line ")
	if !ok {
		return 0
	}
	end := strings.IndexFunc(after, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(after)
	}
	n, _ := strconv.Atoi(after[:end])
	return n
}
