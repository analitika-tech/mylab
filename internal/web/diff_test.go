package web

import (
	"strings"
	"testing"
)

// render returns hunks as text: each hunk's header, then each line, its
// marker and text.
func render(hunks []diffHunk) string {
	var b strings.Builder
	for _, h := range hunks {
		b.WriteString("@ " + h.header() + "\n")
		for _, l := range h.lines {
			b.WriteString(l.marker() + l.text + " " + number(l.old) + "/" + number(l.new) + "\n")
		}
	}
	return b.String()
}

func TestLineDiff(t *testing.T) {
	lines := func(n int, prefix string) string {
		var b strings.Builder
		for i := 1; i <= n; i++ {
			b.WriteString(prefix + strings.Repeat("x", i) + "\n")
		}
		return b.String()
	}
	base := lines(20, "l")
	for _, tc := range []struct {
		name, a, b, want string
	}{
		{"the same", base, base, ""},
		{"both empty", "", "", ""},
		{"from nothing", "", "a\nb\n", "@ Lines 1 to 2\n+a /1\n+b /2\n"},
		{"to nothing", "a\n", "", "@ Line 1\n-a 1/\n"},
		{"a line changed", "a\nb\nc\n", "a\nB\nc\n", "@ Lines 1 to 3\n a 1/1\n-b 2/\n+B /2\n c 3/3\n"},
		{"a line added at the end, without a final line break", "a\nb", "a\nb\nc", "@ Lines 1 to 3\n a 1/1\n b 2/2\n+c /3\n"},
		{
			"two changes far apart, in two hunks, each with 3 lines of context",
			"1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\nB\n3\n4\n5\n6\n7\n8\n9\n10\nK\n12\n",
			"@ Lines 1 to 5\n 1 1/1\n-2 2/\n+B /2\n 3 3/3\n 4 4/4\n 5 5/5\n" +
				"@ Lines 8 to 12\n 8 8/8\n 9 9/9\n 10 10/10\n-11 11/\n+K /11\n 12 12/12\n",
		},
		{
			"two changes 7 lines apart, in one hunk",
			"1\n2\n3\n4\n5\n6\n7\n8\n9\n", "A\n2\n3\n4\n5\n6\n7\nH\n9\n",
			"@ Lines 1 to 9\n-1 1/\n+A /1\n 2 2/2\n 3 3/3\n 4 4/4\n 5 5/5\n 6 6/6\n 7 7/7\n-8 8/\n+H /8\n 9 9/9\n",
		},
	} {
		if got := render(lineDiff(tc.a, tc.b)); got != tc.want {
			t.Errorf("%s: got\n%s\nwant\n%s", tc.name, render(lineDiff(tc.a, tc.b)), tc.want)
		}
	}

	// A part too long for the table is removed, then added, whole, and the
	// shared start and end stay.
	long := lines(3000, "a")
	other := "first\n" + lines(3000, "b") + "last\n"
	h := lineDiff("first\n"+long+"last\n", other)
	removed, added := 0, 0
	for _, hk := range h {
		for _, l := range hk.lines {
			switch l.kind {
			case diffRemoved:
				removed++
			case diffAdded:
				added++
			}
		}
	}
	if removed != 3000 || added != 3000 || h[0].lines[0].text != "first" {
		t.Errorf("a long diff: %d removed, %d added, first line %q", removed, added, h[0].lines[0].text)
	}
}
