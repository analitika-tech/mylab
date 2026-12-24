package playbooks

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// source is a playbook's text, with what its positions need: where its
// lines start, and two cursors, which make the positions that Validate
// asks for in the order of the text cost no more than one pass over it.
//
// Positions are those of the YAML parser: lines and columns count from 1,
// and columns count characters, a tab as one. Lines end at LF, CR, CRLF,
// NEL (U+0085), LS (U+2028) and PS (U+2029). A byte order mark at the start
// of the text isn't a column of the first line; one elsewhere is a
// character like the others.
type source struct {
	text string
	// lineStarts are the offsets of the starts of the lines, in bytes.
	lineStarts []int
	// offsetCursor is where offset found its last answer, and
	// positionCursor where position did.
	offsetCursor, positionCursor cursor
}

// cursor is a position in a source, and its offset.
type cursor struct {
	// line is 0 when the cursor hasn't moved yet.
	line, column, offset int
}

// newSource returns the source of text.
func newSource(text string) *source {
	s := &source{text: text}
	start := 0
	if strings.HasPrefix(text, "\uFEFF") {
		start = len("\uFEFF")
	}
	s.lineStarts = append(s.lineStarts, start)
	for i := start; i < len(text); {
		if n := breakWidth(text, i); n > 0 {
			i += n
			s.lineStarts = append(s.lineStarts, i)
			continue
		}
		i++
	}
	return s
}

// breakWidth returns the length in bytes of the line break at the offset i
// of s, or 0 when there's none.
func breakWidth(s string, i int) int {
	switch s[i] {
	case '\n':
		return 1
	case '\r':
		if i+1 < len(s) && s[i+1] == '\n' {
			return 2
		}
		return 1
	case 0xC2: // NEL
		if i+1 < len(s) && s[i+1] == 0x85 {
			return 2
		}
	case 0xE2: // LS and PS
		if i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xA8 || s[i+2] == 0xA9) {
			return 3
		}
	}
	return 0
}

// offset returns the offset of the position at the line and the column, or
// of the end of the line when the line is shorter. A line past the last is
// the end of the text.
func (s *source) offset(line, column int) int {
	if line > len(s.lineStarts) {
		return len(s.text)
	}
	line, column = max(line, 1), max(column, 1)
	c := &s.offsetCursor
	if c.line != line || c.column > column {
		*c = cursor{line: line, column: 1, offset: s.lineStarts[line-1]}
	}
	for c.column < column && c.offset < len(s.text) && breakWidth(s.text, c.offset) == 0 {
		_, n := utf8.DecodeRuneInString(s.text[c.offset:])
		c.offset += n
		c.column++
	}
	return c.offset
}

// position returns the line and the column of the character at the
// offset.
func (s *source) position(offset int) (line, column int) {
	offset = min(max(offset, s.lineStarts[0]), len(s.text))
	c := &s.positionCursor
	if c.line == 0 || offset < c.offset {
		*c = cursor{line: 1, column: 1, offset: s.lineStarts[0]}
	}
	if c.line < len(s.lineStarts) && s.lineStarts[c.line] <= offset {
		// The offset is on a later line: the first that starts after it
		// follows it.
		next := c.line + sort.SearchInts(s.lineStarts[c.line:], offset+1)
		*c = cursor{line: next, column: 1, offset: s.lineStarts[next-1]}
	}
	c.column += utf8.RuneCountInString(s.text[c.offset:offset])
	c.offset = offset
	return c.line, c.column
}

// lineEnd returns the offset of the end of the line that the offset i is
// on: of its break, or of the end of the text.
func (s *source) lineEnd(i int) int {
	for i < len(s.text) && breakWidth(s.text, i) == 0 {
		i++
	}
	return i
}

// contentStart returns the offset at which the content of the node that
// starts at the offset i starts: after its properties, an anchor and a
// tag, and the white space and the comments around them. The content of a
// literal or a folded scalar, whose node starts at its | or >, starts at
// the break of the line of that header.
func (s *source) contentStart(i int, blockScalar bool) int {
	t := s.text
loop:
	for i < len(t) {
		switch t[i] {
		case ' ', '\t':
			i++
		case '#':
			i = s.lineEnd(i)
		case '&':
			i = propertyEnd(t, i)
		case '!':
			if strings.HasPrefix(t[i:], "!<") {
				if j := strings.IndexByte(t[i:], '>'); j >= 0 {
					i += j + 1
					continue
				}
			}
			i = propertyEnd(t, i)
		default:
			n := breakWidth(t, i)
			if n == 0 {
				break loop
			}
			i += n
		}
	}
	if blockScalar && i < len(t) && (t[i] == '|' || t[i] == '>') {
		i = s.lineEnd(i)
	}
	return i
}

// propertyEnd returns the offset of the end of the anchor or the tag that
// starts at the offset i of t: of the white space, the line break or the
// flow indicator after it.
func propertyEnd(t string, i int) int {
	for i++; i < len(t); i++ {
		switch t[i] {
		case ' ', '\t', ',', '[', ']', '{', '}':
			return i
		}
		if breakWidth(t, i) > 0 {
			return i
		}
	}
	return i
}
