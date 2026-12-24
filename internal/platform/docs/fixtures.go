package docs

import (
	"embed"
	"io/fs"
)

// fixtures are the bundles of testdata/fixtures: current, which uses every
// feature of the format, and 0.1, an earlier version that lacks some of its
// pages.
//
//go:embed testdata/fixtures
var fixtures embed.FS

// FixtureVersion is the version of the earlier fixtures, whose slug is
// "0.1".
const FixtureVersion = "0.1.4"

// FixtureSources returns the sources of the fixtures, the current one with
// version: the bundles that internal/web's fake API serves, and the dev
// lab's master with MYLAB_DOCS_FIXTURES=1, so that the docs' pages can be
// built and checked before there are docs.
func FixtureSources(version string) []Source {
	sub := func(dir string) fs.FS {
		f, err := fs.Sub(fixtures, "testdata/fixtures/"+dir)
		if err != nil {
			panic("docs: " + err.Error()) // only an invalid name fails
		}
		return f
	}
	return []Source{
		{Slug: CurrentSlug, Version: version, FS: sub("current")},
		{Slug: "0.1", Version: FixtureVersion, FS: sub("0.1")},
	}
}
