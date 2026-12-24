package docs

import (
	"strconv"
	"strings"
	"unicode"
)

// slugger makes the ids of a page's headings as GitHub does
// (github-slugger), so that a link to page.md#some-heading works on GitHub
// and in the served docs alike: the heading's text in lowercase, without
// what isn't a letter, a digit, a mark, an underscore, a hyphen or a space,
// with each space a hyphen. A heading whose id is taken gets -1, -2 and so
// on after it.
type slugger struct {
	seen map[string]int
}

func newSlugger() *slugger { return &slugger{seen: map[string]int{}} }

// slug returns the next heading's id for its text.
func (s *slugger) slug(text string) string {
	base := slugOf(text)
	id := base
	for {
		if _, taken := s.seen[id]; !taken {
			break
		}
		s.seen[base]++
		id = base + "-" + strconv.Itoa(s.seen[base])
	}
	s.seen[id] = 0
	return id
}

// slugOf returns text as an id, before the duplicates are counted.
func slugOf(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r) ||
			unicode.Is(unicode.M, r) || unicode.Is(unicode.Pc, r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
