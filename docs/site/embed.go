// Package docssite embeds the served docs (DOC-01): the Markdown pages of
// this directory, nav.yaml, which orders them, and their images in images/.
// The master serves them, rendered, at /docs and through the API, in its
// own version. CONTRIBUTING.md says how to write a page.
package docssite

import "embed"

// FS is the docs' bundle. Go files are in it too, which the renderer
// ignores: a pattern that names the directories would fail for one that's
// still empty, such as images/.
//
//go:embed *
var FS embed.FS
