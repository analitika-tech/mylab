// Package linediff compares two texts line by line, as the web UI shows a
// stack's or a job's playbook's change, and labctl prints one: hunks of
// changed lines, with a few unchanged lines of context around each.
package linediff

import "strings"

// The kinds of a diff's lines.
const (
	Same    = ' '
	Removed = '-'
	Added   = '+'
)

// Context is how many unchanged lines a hunk shows around its changes.
const Context = 3

// maxCells bounds the table that Hunks fills for the lines that differ,
// past what their shared start and end trim: a part of more lines than
// that shows as removed, then added, whole, rather than take the memory of
// a longest common subsequence.
const maxCells = 4 << 20

// Line is a line of a diff: unchanged, removed from the old text, or added
// in the new, with its numbers in each, from 1, or 0 where it has none.
type Line struct {
	Kind     byte
	Old, New int
	Text     string
}

// Hunk is a run of changed lines, with their context.
type Hunk struct {
	Lines []Line
}

// Span returns the first and the last line numbers of the hunk, in the new
// text, or in the old one for a line that only it has.
func (h Hunk) Span() (first, last int) {
	for _, l := range h.Lines {
		n := l.New
		if n == 0 {
			n = l.Old
		}
		if first == 0 {
			first = n
		}
		last = n
	}
	return first, last
}

// SplitLines returns text's lines, without their line breaks; a final line
// break ends the last line, rather than start an empty one.
func SplitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// Hunks returns how text b differs from text a, line by line, as hunks of
// changes with Context lines of context around them; none when their lines
// are the same. It trims the lines that they share at their start and end,
// and finds the longest common subsequence of the rest.
func Hunks(a, b string) []Hunk {
	x, y := SplitLines(a), SplitLines(b)
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	var lines []Line
	for i := range pre {
		lines = append(lines, Line{Kind: Same, Old: i + 1, New: i + 1, Text: x[i]})
	}
	lines = append(lines, middle(x[pre:len(x)-suf], y[pre:len(y)-suf], pre+1, pre+1)...)
	for i := range suf {
		oi, ni := len(x)-suf+i, len(y)-suf+i
		lines = append(lines, Line{Kind: Same, Old: oi + 1, New: ni + 1, Text: x[oi]})
	}
	return hunks(lines)
}

// middle returns the diff of x and y, whose first lines are numbered
// oldFrom and newFrom: the lines of their longest common subsequence
// unchanged, and the others removed or added, or, for parts too long for
// maxCells, x removed and y added.
func middle(x, y []string, oldFrom, newFrom int) []Line {
	var out []Line
	if len(x)*len(y) > maxCells {
		for i, t := range x {
			out = append(out, Line{Kind: Removed, Old: oldFrom + i, Text: t})
		}
		for j, t := range y {
			out = append(out, Line{Kind: Added, New: newFrom + j, Text: t})
		}
		return out
	}
	// lcs[i][j] is the length of the longest common subsequence of x[i:]
	// and y[j:].
	lcs := make([][]int32, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, Line{Kind: Same, Old: oldFrom + i, New: newFrom + j, Text: x[i]})
			i++
			j++
		case i < len(x) && (j == len(y) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, Line{Kind: Removed, Old: oldFrom + i, Text: x[i]})
			i++
		default:
			out = append(out, Line{Kind: Added, New: newFrom + j, Text: y[j]})
			j++
		}
	}
	return out
}

// hunks groups lines into hunks: each change with Context unchanged lines
// around it, hunks that would touch merged.
func hunks(lines []Line) []Hunk {
	var out []Hunk
	var cur *Hunk
	lastChange := -1
	for i, l := range lines {
		if l.Kind == Same {
			continue
		}
		start := lastChange + 1
		if cur == nil || i-lastChange > 2*Context+1 {
			if cur != nil {
				end := min(lastChange+Context+1, len(lines))
				cur.Lines = append(cur.Lines, lines[lastChange+1:end]...)
			}
			out = append(out, Hunk{})
			cur = &out[len(out)-1]
			start = max(i-Context, 0)
		}
		cur.Lines = append(cur.Lines, lines[start:i+1]...)
		lastChange = i
	}
	if cur != nil {
		end := min(lastChange+Context+1, len(lines))
		cur.Lines = append(cur.Lines, lines[lastChange+1:end]...)
	}
	return out
}
