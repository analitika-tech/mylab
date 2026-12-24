package linediff_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/platform/linediff"
)

// render returns hunks as text: each hunk's span, then its lines, each with
// its marker, its text and its numbers.
func render(hunks []linediff.Hunk) string {
	var b strings.Builder
	for _, h := range hunks {
		first, last := h.Span()
		b.WriteString("@ " + strconv.Itoa(first) + "-" + strconv.Itoa(last) + "\n")
		for _, l := range h.Lines {
			b.WriteString(string(l.Kind) + l.Text + " " + strconv.Itoa(l.Old) + "/" + strconv.Itoa(l.New) + "\n")
		}
	}
	return b.String()
}

func TestHunks(t *testing.T) {
	for _, tc := range []struct{ name, a, b, want string }{
		{"the same", "a\nb\n", "a\nb", ""},
		{"a changed line, with its context", "1\n2\n3\n4\n5\n6\n7\n8\n9\n", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n",
			"@ 2-8\n 2 2/2\n 3 3/3\n 4 4/4\n-5 5/0\n+five 0/5\n 6 6/6\n 7 7/7\n 8 8/8\n"},
		{"an added line at the end", "a\n", "a\nb\n", "@ 1-2\n a 1/1\n+b 0/2\n"},
		{"two changes far apart, two hunks", "a\n1\n2\n3\n4\n5\n6\n7\n8\nb\n", "A\n1\n2\n3\n4\n5\n6\n7\n8\nB\n",
			"@ 1-4\n-a 1/0\n+A 0/1\n 1 2/2\n 2 3/3\n 3 4/4\n@ 7-10\n 6 7/7\n 7 8/8\n 8 9/9\n-b 10/0\n+B 0/10\n"},
	} {
		if got := render(linediff.Hunks(tc.a, tc.b)); got != tc.want {
			t.Errorf("%s: got\n%s\nwant\n%s", tc.name, got, tc.want)
		}
	}
}
