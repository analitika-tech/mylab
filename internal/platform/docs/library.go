package docs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
)

// CurrentSlug is the slug of the master's own version's docs.
const CurrentSlug = "current"

// Source is a version's bundle, which NewLibrary loads.
type Source struct {
	// Slug names the version in paths: CurrentSlug for the master's own,
	// and "X.Y" for an earlier minor release's (REL-04).
	Slug string
	// Version is the exact version that the docs describe, such as
	// "0.2.4".
	Version string
	FS      fs.FS
}

// Version is a version's docs, loaded.
type Version struct {
	*Bundle
	Slug, Version string
	// Current is set for the master's own version's docs.
	Current bool
	// Dev is set for the docs of a development build, whose version is
	// SemVer's with "dev", such as 0.2.0-dev.14: they can describe what no
	// release has yet.
	Dev bool
}

// Library is the versions of the docs that a master serves: its own first,
// then the earlier ones, in their sources' order.
type Library struct {
	versions []*Version
	bySlug   map[string]*Version
	hash     string
}

// NewLibrary loads each source's bundle, with values, and returns the
// versions that load. A bundle that fails is logged as an error, with its
// problems, and left out: nothing that runs depends on the docs, so they
// never keep the master from starting, nor from being ready.
func NewLibrary(log *slog.Logger, values Values, sources ...Source) *Library {
	l := &Library{bySlug: map[string]*Version{}}
	h := sha256.New()
	for _, s := range sources {
		if _, ok := l.bySlug[s.Slug]; ok {
			log.Error("the docs have the same version twice: this one is left out", "slug", s.Slug, "version", s.Version)
			continue
		}
		b, err := Load(s.FS, Options{Slug: s.Slug, Values: values})
		if err != nil {
			attrs := []any{"slug", s.Slug, "version", s.Version}
			if pe, ok := errors.AsType[*ProblemsError](err); ok {
				lines := make([]string, len(pe.Problems))
				for i, p := range pe.Problems {
					lines[i] = p.String()
				}
				attrs = append(attrs, "problems", lines)
			} else {
				attrs = append(attrs, "error", err.Error())
			}
			log.Error("the docs of a version fail their checks, and aren't served", attrs...)
			continue
		}
		v := &Version{Bundle: b, Slug: s.Slug, Version: s.Version, Current: s.Slug == CurrentSlug, Dev: IsDev(s.Version)}
		l.versions = append(l.versions, v)
		l.bySlug[s.Slug] = v
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00", s.Slug, s.Version, b.hash)
	}
	l.hash = hex.EncodeToString(h.Sum(nil))
	return l
}

// Versions returns the versions, the current one first.
func (l *Library) Versions() []*Version {
	return l.versions
}

// Get returns the version with slug, and whether there's one.
func (l *Library) Get(slug string) (*Version, bool) {
	v, ok := l.bySlug[slug]
	return v, ok
}

// ETag returns the ETag of the list of versions.
func (l *Library) ETag() string {
	return etag(l.hash, "versions")
}

// Close frees the versions' search indexes.
func (l *Library) Close() error {
	var errs []error
	for _, v := range l.versions {
		errs = append(errs, v.Close())
	}
	return errors.Join(errs...)
}

// IsDev reports whether version is a development build's: SemVer whose
// pre-release has the identifier dev, as build/version.sh makes them
// between releases (0.2.0-dev.14, 0.1.0-rc.1.dev.3) and buildinfo for a
// build that it didn't stamp (0.0.0-dev).
func IsDev(version string) bool {
	_, pre, ok := strings.Cut(version, "-")
	if !ok {
		return false
	}
	pre, _, _ = strings.Cut(pre, "+")
	for id := range strings.SplitSeq(pre, ".") {
		if id == "dev" {
			return true
		}
	}
	return false
}
