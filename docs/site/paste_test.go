package docssite

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// shellLanguages are the languages of the blocks that a reader pastes into
// a shell. A block that shows what a command prints is text.
var shellLanguages = map[string]bool{"sh": true, "bash": true, "shell": true, "zsh": true}

// The blocks of commands, in the served docs and the README, have no #
// comments (#255): interactive zsh, macOS's shell, has interactivecomments
// off, so it passes a comment's words as arguments, and runs a line that's
// only a comment as a command. A comment's words go in the text around the
// block, and output in a text block of its own.
func TestNoShellComments(t *testing.T) {
	pages := map[string][]byte{}
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".md" {
			return err
		}
		pages[p], err = fs.ReadFile(FS, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	pages["../../README.md"] = readme
	for p, src := range pages {
		for _, line := range shellCommentLines(src) {
			t.Errorf("%s:%d: a # comment in a sh block, which interactive zsh passes as arguments: "+
				"put its words in the text around the block, or what the command prints in a text block", p, line)
		}
	}
}

// shellCommentLines returns the lines of src, counting from 1, where a
// shell block has a comment.
func shellCommentLines(src []byte) []int {
	var lines []int
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		b, ok := n.(*ast.FencedCodeBlock)
		if !entering || !ok || !shellLanguages[string(b.Language(src))] {
			return ast.WalkContinue, nil
		}
		code := make([]string, b.Lines().Len())
		for i := range code {
			seg := b.Lines().At(i)
			code[i] = strings.TrimRight(string(seg.Value(src)), "\n")
		}
		for _, i := range commentLines(code) {
			lines = append(lines, 1+bytes.Count(src[:b.Lines().At(i).Start], []byte("\n")))
		}
		return ast.WalkSkipChildren, nil
	})
	return lines
}

// commentLines returns the indexes of the lines of a shell script that
// have a comment: a # that starts a word, outside quotes and outside a
// here-document's body.
func commentLines(script []string) []int {
	var (
		found   []int
		quote   byte     // ' or ", while in a quoted string
		pending []string // here-documents that start on the next line
		body    string   // the delimiter of the here-document that this line is in
		strip   bool     // whether body is a <<- one, whose delimiter may have tabs before it
	)
	for i, line := range script {
		if body != "" {
			d := line
			if strip {
				d = strings.TrimLeft(d, "\t")
			}
			if d == body {
				body = ""
				if len(pending) > 0 {
					body, pending = pending[0], pending[1:]
					strip = strings.HasPrefix(body, "-")
					body = strings.TrimPrefix(body, "-")
				}
			}
			continue
		}
		start := true // whether a # here would start a word
		for j := 0; j < len(line); j++ {
			c := line[j]
			switch {
			case quote == '\'':
				if c == '\'' {
					quote = 0
				}
			case quote == '"':
				switch c {
				case '\\':
					j++
				case '"':
					quote = 0
				}
			case c == '\\':
				j++
			case c == '\'' || c == '"':
				quote = c
			case c == '#' && start:
				found = append(found, i)
				j = len(line)
			case strings.HasPrefix(line[j:], "<<") && !strings.HasPrefix(line[j:], "<<<"):
				if d, n := heredocDelimiter(line[j+2:]); d != "" {
					pending = append(pending, d)
					j += 1 + n
				}
			}
			start = quote == 0 && strings.IndexByte(" \t;&|()<>", c) >= 0
		}
		if quote == 0 && len(pending) > 0 {
			body, pending = pending[0], pending[1:]
			strip = strings.HasPrefix(body, "-")
			body = strings.TrimPrefix(body, "-")
		}
	}
	return found
}

// heredocDelimiter returns the delimiter of a here-document whose << s
// follows, with a - before it for <<-, and how many bytes of s it took.
func heredocDelimiter(s string) (string, int) {
	n, dash := 0, ""
	if strings.HasPrefix(s, "-") {
		n, dash = 1, "-"
	}
	for n < len(s) && (s[n] == ' ' || s[n] == '\t') {
		n++
	}
	q := byte(0)
	if n < len(s) && (s[n] == '\'' || s[n] == '"') {
		q = s[n]
		n++
	}
	end := n
	for end < len(s) && (s[end] == '_' || s[end] >= 'A' && s[end] <= 'Z' || s[end] >= 'a' && s[end] <= 'z' || end > n && s[end] >= '0' && s[end] <= '9') {
		end++
	}
	if end == n {
		return "", 0 // not a here-document, such as $((1<<2))
	}
	d := s[n:end]
	if q != 0 {
		if end >= len(s) || s[end] != q {
			return "", 0
		}
		end++
	}
	return dash + d, end
}

func TestCommentLines(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   []int
	}{
		{"labctl inventory   # the default project's", []int{0}},
		{"# A dry run on two servers\nlabctl run site --check", []int{0}},
		{"a;# b\nc &&# d\ne|#f", []int{0, 1, 2}},
		{"echo ${#name} $# a#b http://x.test/#top", nil},
		{"echo '# not' \"# not\" \\# not", nil},
		{"jq -r '.items[]\n  # inside the quotes\n  | .name'", nil},
		{"cat >f.yaml <<'EOF'\n# a YAML comment\nEOF\necho done # a comment", []int{3}},
		{"cat <<-EOF\n\t# in the body\n\tEOF\n# after it", []int{3}},
		{"cat <<EOF >a <<\"END\"\n# a\nEOF\n# b\nEND\n# c", []int{5}},
		{"tr a b <<< '# a here-string'", nil},
		{"echo $((1<<2)) # a shift, then a comment", []int{0}},
		{"labctl server create web-3 --address 10.0.0.23 \\\n  # a comment after a continuation", []int{1}},
	} {
		got := commentLines(strings.Split(tc.script, "\n"))
		if len(got) != len(tc.want) {
			t.Errorf("%q: comments on the lines %v, want %v", tc.script, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%q: comments on the lines %v, want %v", tc.script, got, tc.want)
				break
			}
		}
	}
}
