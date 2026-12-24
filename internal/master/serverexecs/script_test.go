package serverexecs

import (
	"bytes"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/servers"
)

func serversTarget() servers.Target { return servers.Target{ID: "id", Name: "vm-1"} }

// Only an upper-case ${NAME} is a reference, in any of the shell's forms:
// a reserved name, $NAME, $$, $1 and the escape $${NAME} are the shell's.
// A form with a default, an assignment or an alternative is optional.
func TestReferences(t *testing.T) {
	tests := []struct {
		command            string
		required, optional []string
	}{
		{"df -h /", nil, nil},
		{"echo ${TOKEN}", []string{"TOKEN"}, nil},
		{`sh -c 'echo ${TOKEN} ${TOKEN}' && echo "${DB_PASSWORD}"`, []string{"DB_PASSWORD", "TOKEN"}, nil},
		{"echo ${A:-x} ${B-y} ${C:=z} ${D+w} ${E:+v}", nil, []string{"A", "B", "C", "D", "E"}},
		{"echo ${A:?unset} ${B?unset} ${C#pre} ${D%suf} ${E:0:4}", []string{"A", "B", "C", "D", "E"}, nil},
		{"echo ${A:-x} ${A}", []string{"A"}, nil},
		{"echo $TOKEN $$ $1 ${lower} ${HOME} ${PATH} ${MYLAB_X} ${DOCKER_HOST} $${ESCAPED}", nil, nil},
		{"for f in *; do echo ${f}; done", nil, nil},
	}
	for _, tt := range tests {
		r := referencesOf(tt.command)
		if !slices.Equal(r.required, tt.required) || !slices.Equal(r.optional, tt.optional) {
			t.Errorf("referencesOf(%q) = %v, %v, want %v, %v", tt.command, r.required, r.optional, tt.required, tt.optional)
		}
	}
}

func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{ //nolint:gosec // G101: commands that name a variable, not credentials.
		"echo $${HOME} $${TOKEN}": "echo ${HOME} ${TOKEN}",
		"echo ${TOKEN} $$ $${x}":  "echo ${TOKEN} $$ $${x}",
		"echo $$${TOKEN}":         "echo $${TOKEN}",
	} {
		if got := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
}

// The script exports each variable in single quotes, whatever its value
// holds, so that a real shell takes it as data: quotes, $(...), backticks
// and line breaks don't run. The command runs in a group whose stdin is
// /dev/null, and keeps its exit code.
func TestScript(t *testing.T) {
	value := "it's $(touch /tmp/x) `id` \"quoted\"\nsecond line\\"
	b, err := script(`printf '%s|' "${A}" "$B"; exit 3`, []variable{{"A", []byte(value)}, {"B", []byte("b")}})
	if err != nil {
		t.Fatal(err)
	}
	want := "export A='it'\\''s $(touch /tmp/x) `id` \"quoted\"\nsecond line\\'\nexport B='b'\n{\n" +
		"printf '%s|' \"${A}\" \"$B\"; exit 3\n} </dev/null\n"
	if string(b) != want {
		t.Errorf("script = %q, want %q", b, want)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	cmd := exec.Command(sh, "-s") //nolint:gosec,noctx // G204: the system's sh, with the test's script.
	cmd.Stdin = bytes.NewReader(b)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 3 {
		t.Fatalf("sh -s: %v, want exit status 3", err)
	}
	if got := string(out); got != value+"|b|" {
		t.Errorf("sh -s printed %q, want %q", got, value+"|b|")
	}

	if _, err := script("true", []variable{{"NUL", []byte("a\x00b")}}); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Errorf("a value with a NUL byte: %v, want a refusal", err)
	}
}

// A command that reads its stdin gets nothing of the script after it.
func TestScriptStdin(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	b, err := script("cat\necho after", nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, "-s") //nolint:gosec,noctx // G204: the system's sh, with the test's script.
	cmd.Stdin = bytes.NewReader(b)
	out, err := cmd.Output()
	if err != nil || string(out) != "after\n" {
		t.Errorf("sh -s = %q, %v, want only after", out, err)
	}
}

func TestRemoteCommand(t *testing.T) {
	for _, tt := range []struct {
		user   string
		noRoot bool
		want   string
	}{
		{"root", false, "sh -s"},
		{"root", true, "runuser -u nobody -- sh -s"},
		{"deploy", false, "sudo -n sh -s"},
		{"deploy", true, "sh -s"},
	} {
		if got := remoteCommand(tt.user, tt.noRoot); got != tt.want {
			t.Errorf("remoteCommand(%q, %v) = %q, want %q", tt.user, tt.noRoot, got, tt.want)
		}
	}
}

func TestCheckCommand(t *testing.T) {
	for _, c := range []string{"", "  \n", strings.Repeat("x", MaxCommandBytes+1), "\xff", "a\x00b"} {
		if checkCommand(c) == nil {
			t.Errorf("checkCommand(%q) passed", c)
		}
	}
	if err := checkCommand(strings.Repeat("x", MaxCommandBytes)); err != nil {
		t.Errorf("a command of %d bytes: %v", MaxCommandBytes, err)
	}
}

type lineSink struct {
	nopSink
	lines []string
}

func (s *lineSink) Output(o Output) error {
	s.lines = append(s.lines, o.Stream+":"+o.Line)
	return nil
}

type nopSink struct{}

func (nopSink) Started(Exec) error  { return nil }
func (nopSink) Output(Output) error { return nil }
func (nopSink) Result(Server) error { return nil }
func (nopSink) Ended(Exec) error    { return nil }

// Output goes out a line at a time, however it's written: a CR before the
// line break goes, a long line is split, and flush sends the last line.
func TestLines(t *testing.T) {
	s := &lineSink{}
	l := newLines(s, serversTarget(), "stdout")
	for _, p := range []string{"one\r\ntw", "o\n", "", "thr", "ee\nfour"} {
		if n, err := l.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", p, n, err)
		}
	}
	if want := []string{"stdout:one", "stdout:two", "stdout:three"}; !slices.Equal(s.lines, want) {
		t.Errorf("lines = %q, want %q", s.lines, want)
	}
	l.flush()
	if s.lines[len(s.lines)-1] != "stdout:four" {
		t.Errorf("the flushed line is %q", s.lines[len(s.lines)-1])
	}
	s.lines = nil
	long := strings.Repeat("x", MaxLineBytes+10)
	_, _ = l.Write([]byte(long + "\n"))
	if len(s.lines) != 2 || len(s.lines[0]) != len("stdout:")+MaxLineBytes || s.lines[1] != "stdout:"+strings.Repeat("x", 10) {
		t.Errorf("a long line came as %d lines", len(s.lines))
	}
}
