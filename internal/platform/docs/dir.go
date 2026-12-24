package docs

import (
	"cmp"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// VersionFile is the file of an earlier release's docs that holds its exact
// version, beside its bundle (REL-04).
const VersionFile = "VERSION"

// lineSlug is the slug of an earlier release's docs, its minor line, X.Y,
// and patchVersion the rest of its exact version, after "X.Y.".
var (
	lineSlug     = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	patchVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

// DirSources returns the sources of the docs of the earlier releases in
// dir, as make docs-versions lays them out (REL-04, build/docs-versions.sh)
// and the image carries them in MYLAB_DOCS_DIR: a directory for each minor
// line, named X.Y, which is its slug, with the bundle of its newest patch,
// and VersionFile, which holds that patch's version, X.Y.Z. They're newest
// first, for NewLibrary, which checks each bundle.
//
// An entry that isn't such a directory, or whose VersionFile is missing or
// isn't of its line, is logged as an error and left out, as NewLibrary
// leaves out a bundle that fails its checks: the docs never keep the master
// from starting. A dir that doesn't exist holds no versions.
func DirSources(log *slog.Logger, dir string) []Source {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		log.Info("no docs of earlier releases: their directory doesn't exist", "dir", dir)
		return nil
	}
	if err != nil {
		log.Error("the docs of the earlier releases can't be read, and aren't served", "dir", dir, "error", err.Error())
		return nil
	}
	type line struct {
		major, minor int
		src          Source
	}
	var lines []line
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		m := lineSlug.FindStringSubmatch(name)
		if m == nil || !e.IsDir() {
			log.Error("the docs of the earlier releases have an entry that isn't a version's directory, X.Y, which isn't served",
				"dir", dir, "name", name)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name, VersionFile)) //nolint:gosec // G304: the image's own directory, which only root writes.
		if err != nil {
			log.Error("the docs of an earlier release have no "+VersionFile+", and aren't served", "slug", name, "error", err.Error())
			continue
		}
		version := strings.TrimSpace(string(b))
		patch, ok := strings.CutPrefix(version, name+".")
		if !ok || !patchVersion.MatchString(patch) {
			log.Error("the docs of an earlier release have a "+VersionFile+" that isn't a release of their line, X.Y.Z, and aren't served",
				"slug", name, "version", version)
			continue
		}
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		lines = append(lines, line{major, minor, Source{Slug: name, Version: version, FS: bundleFS{os.DirFS(filepath.Join(dir, name))}}})
	}
	slices.SortFunc(lines, func(a, b line) int {
		return cmp.Or(cmp.Compare(b.major, a.major), cmp.Compare(b.minor, a.minor))
	})
	sources := make([]Source, len(lines))
	for i, l := range lines {
		sources[i] = l.src
	}
	return sources
}

// bundleFS is an earlier release's directory without its VersionFile, which
// isn't the bundle's: Load refuses a file that's neither a page, an image
// nor nav.yaml.
type bundleFS struct{ fsys fs.FS }

func (b bundleFS) Open(name string) (fs.File, error) {
	if name == VersionFile {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return b.fsys.Open(name)
}

func (b bundleFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(b.fsys, name)
	if name == "." {
		entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return e.Name() == VersionFile })
	}
	return entries, err
}
