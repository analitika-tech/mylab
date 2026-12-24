// Package ansibletest lays out what an operator installed for playbook runs
// (package ansible), for the tests of other packages, without the tools that
// install it.
package ansibletest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/ids"
)

// Install makes a generation current in dir, a directory as ansible.Dir is,
// that holds the files, by their paths in the generation, and returns its
// path. Every uid may read them. They're gone when the test ends.
func Install(tb testing.TB, dir string, files map[string]string) string {
	tb.Helper()
	must := func(err error) {
		if err != nil {
			tb.Helper()
			tb.Fatal(err)
		}
	}
	target := filepath.Join("generations", ids.New())
	gen := filepath.Join(dir, target)
	must(os.MkdirAll(gen, 0o755)) //nolint:gosec // G301: run uids read what's installed.
	link := filepath.Join(dir, "current")
	must(os.Symlink(target, link))
	tb.Cleanup(func() {
		must(os.Remove(link))
		must(os.RemoveAll(filepath.Join(dir, "generations")))
	})
	for name, content := range files {
		path := filepath.Join(gen, name)
		must(os.MkdirAll(filepath.Dir(path), 0o755))     //nolint:gosec // G301: see above.
		must(os.WriteFile(path, []byte(content), 0o644)) //nolint:gosec // G306: see above.
	}
	return gen
}
