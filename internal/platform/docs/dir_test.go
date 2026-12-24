package docs

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeVersion lays out an earlier release's docs in dir/slug, as make
// docs-versions does: the earlier fixtures, or the files, and VERSION,
// unless version is "".
func writeVersion(t *testing.T, dir, slug, version string, files map[string]string) {
	t.Helper()
	d := filepath.Join(dir, slug)
	if files == nil {
		if err := os.CopyFS(d, FixtureSources("")[1].FS); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.CopyFS(d, bundle(files, "index.md")); err != nil {
			t.Fatal(err)
		}
	}
	if version != "" {
		if err := os.WriteFile(filepath.Join(d, VersionFile), []byte(version+"\n"), 0o600); err != nil { //nolint:gosec // G703: in the test's temporary directory.
			t.Fatal(err)
		}
	}
}

// The docs of the earlier releases in MYLAB_DOCS_DIR (REL-04): each
// directory X.Y with a VERSION of its line is a version, newest first, and
// its VERSION isn't the bundle's. What isn't one is logged and left out, and
// NewLibrary leaves out a bundle that fails its checks, beside those that
// pass.
func TestDirSources(t *testing.T) {
	dir := t.TempDir()
	writeVersion(t, dir, "0.2", "0.2.3", nil)
	writeVersion(t, dir, "0.10", "0.10.0", nil)
	writeVersion(t, dir, "1.0", "1.0.1", map[string]string{"index.md": "# Home\n\n[x](gone.md)\n"})
	writeVersion(t, dir, "0.3", "", nil)
	writeVersion(t, dir, "0.4", "0.5.0", nil)
	writeVersion(t, dir, "0.5", "0.5.0-rc.1", nil)
	writeVersion(t, dir, "latest", "0.6.0", nil)
	writeVersion(t, dir, "00.7", "0.7.0", nil)
	writeVersion(t, dir, ".partial", "0.8.0", nil)
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	sources := DirSources(logger, dir)
	var got []string
	for _, s := range sources {
		got = append(got, s.Slug+" "+s.Version)
	}
	if want := []string{"1.0 1.0.1", "0.10 0.10.0", "0.2 0.2.3"}; !slices.Equal(got, want) {
		t.Fatalf("sources = %q, want %q", got, want)
	}
	for _, want := range []string{
		`"level":"ERROR","msg":"the docs of an earlier release have no VERSION, and aren't served","slug":"0.3"`,
		`"level":"ERROR","msg":"the docs of an earlier release have a VERSION that isn't a release of their line, X.Y.Z, and aren't served","slug":"0.4","version":"0.5.0"`,
		`"slug":"0.5","version":"0.5.0-rc.1"`,
		`"level":"ERROR","msg":"the docs of the earlier releases have an entry that isn't a version's directory, X.Y, which isn't served","dir":"` + dir + `","name":"00.7"`,
		`"name":"README"`,
		`"name":"latest"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log.String())
		}
	}
	if strings.Contains(log.String(), "partial") {
		t.Errorf("a hidden entry was logged:\n%s", log.String())
	}

	log.Reset()
	l := NewLibrary(logger, testValues, append([]Source{FixtureSources("0.11.0")[0]}, sources...)...)
	defer func() { _ = l.Close() }()
	var slugs []string
	for _, v := range l.Versions() {
		slugs = append(slugs, v.Slug+" "+v.Version)
	}
	if want := []string{"current 0.11.0", "0.10 0.10.0", "0.2 0.2.3"}; !slices.Equal(slugs, want) {
		t.Errorf("the library's versions = %q, want %q", slugs, want)
	}
	if !strings.Contains(log.String(), `"level":"ERROR","msg":"the docs of a version fail their checks, and aren't served","slug":"1.0","version":"1.0.1","problems":["index.md:3: links to gone.md`) {
		t.Errorf("the broken version isn't logged:\n%s", log.String())
	}
	v, _ := l.Get("0.2")
	if _, ok := v.File(VersionFile); ok || slices.Contains(v.Pages(), VersionFile) {
		t.Error("VERSION is in the bundle")
	}
	if p, ok := v.Page("guides/deploy-a-stack"); !ok || !strings.Contains(p.HTML, `<a href="/docs/0.2/getting-started/install`) {
		t.Errorf("the page of 0.2 = %v %+v", ok, p)
	}
}

// A directory that doesn't exist holds no versions, which isn't an error.
func TestDirSourcesNone(t *testing.T) {
	var log bytes.Buffer
	if s := DirSources(slog.New(slog.NewJSONHandler(&log, nil)), filepath.Join(t.TempDir(), "docs")); len(s) != 0 {
		t.Errorf("sources = %+v", s)
	}
	if !strings.Contains(log.String(), `"level":"INFO","msg":"no docs of earlier releases: their directory doesn't exist"`) {
		t.Errorf("log = %s", log.String())
	}
}
