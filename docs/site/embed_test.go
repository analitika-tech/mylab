package docssite

import (
	"testing"

	"github.com/analitika-tech/mylab/internal/platform/docs"
)

// The docs pass the checks that the master runs when it loads them, which
// make check runs here: each problem names its file and line.
func TestCheck(t *testing.T) {
	for _, p := range docs.Check(FS) {
		t.Error(p)
	}
}
