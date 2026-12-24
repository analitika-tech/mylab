package web

import (
	"strconv"

	"github.com/analitika-tech/mylab/internal/platform/linediff"
)

// The kinds of a diff's lines.
const (
	diffSame    = linediff.Same
	diffRemoved = linediff.Removed
	diffAdded   = linediff.Added
)

// diffLine is a line of a diff: unchanged, removed from the old text, or
// added in the new, with its numbers in each, from 1, or 0 where it has
// none.
type diffLine struct {
	kind     byte
	old, new int
	text     string
}

// marker returns the line's marker: "-", "+" or " ".
func (l diffLine) marker() string { return string(l.kind) }

// diffMarker returns the marker that a line of kind shows: a minus sign
// for a removed line, a plus for an added one.
func diffMarker(kind byte) string {
	switch kind {
	case diffRemoved:
		return "−"
	case diffAdded:
		return "+"
	}
	return ""
}

// srKind says what the line is, for screen readers.
func (l diffLine) srKind() string {
	switch l.kind {
	case diffRemoved:
		return "Removed: "
	case diffAdded:
		return "Added: "
	}
	return ""
}

// number returns n as a line number, or "" for none.
func number(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// diffHunk is a run of changed lines, with their context.
type diffHunk struct {
	lines []diffLine
	span  linediff.Hunk
}

// header says where the hunk is: "Lines 4 to 12".
func (h diffHunk) header() string {
	first, last := h.span.Span()
	if first == last {
		return "Line " + strconv.Itoa(first)
	}
	return "Lines " + strconv.Itoa(first) + " to " + strconv.Itoa(last)
}

// lineDiff returns how text b differs from text a, line by line, as hunks
// of changes with their context, as linediff.Hunks finds them; none when
// they're the same.
func lineDiff(a, b string) []diffHunk {
	hunks := linediff.Hunks(a, b)
	out := make([]diffHunk, len(hunks))
	for i, h := range hunks {
		out[i].span = h
		for _, l := range h.Lines {
			out[i].lines = append(out[i].lines, diffLine{kind: l.Kind, old: l.Old, new: l.New, text: l.Text})
		}
	}
	return out
}
