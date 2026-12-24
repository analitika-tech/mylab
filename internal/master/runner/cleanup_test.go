package runner

import (
	"io"
	"strings"
	"testing"
)

// limitedBuffer keeps the first max bytes that it gets, from Write and from
// io.Copy, which os/exec copies a command's output with.
func TestLimitedBuffer(t *testing.T) {
	b := &limitedBuffer{max: 10}
	// A reader without WriteTo, as a pipe is to io.Copy.
	src := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", 25))}
	if n, err := io.Copy(b, src); n != 25 || err != nil {
		t.Errorf("io.Copy = %d, %v; want 25, nil", n, err)
	}
	if n, err := b.Write([]byte("yy")); n != 2 || err != nil {
		t.Errorf("Write = %d, %v; want 2, nil", n, err)
	}
	if got, want := b.String(), strings.Repeat("x", 10); got != want {
		t.Errorf("the buffer has %q, want %q", got, want)
	}
}
