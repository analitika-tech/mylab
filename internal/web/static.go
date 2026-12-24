package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"time"
)

// staticFiles are the files that pages load: fonts.css and the fonts; the
// Tailwind browser build, htmx and its SSE extension, the CodeMirror
// bundle, and xterm.js, its fit addon and its stylesheet, each with its
// license, and the license of the icons, which pages inline; and the web
// components' scripts. vendor.sh copies the vendored files and the fonts.
//
//go:embed static
var staticFiles embed.FS

// staticFS is the static directory itself, whose files serveStatic serves.
var staticFS = func() fs.FS {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic("web: " + err.Error()) // only an invalid name fails
	}
	return sub
}()

// staticHash names the version of the static files, and is part of every
// static URL. Any change to the files changes it, so browsers may keep them
// for good.
var staticHash = hashFiles(staticFS)

// staticCacheControl lets browsers keep a static file for a year, the most
// that HTTP asks a cache to keep anything, without asking again.
const staticCacheControl = "public, max-age=31536000, immutable"

// contentTypes are the types of the static files, by extension. They're set
// here rather than looked up, since each system's MIME table differs, and
// the master forbids sniffing (X-Content-Type-Options), so a script or a
// stylesheet of the wrong type wouldn't load. A file with another extension
// isn't served, and a test checks that every file has one of these.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".txt":   "text/plain; charset=utf-8",
	".woff2": "font/woff2",
}

// staticPath returns the URL path of the static file name, such as
// "fonts.css".
func staticPath(name string) string {
	return "/static/" + staticHash + "/" + name
}

// serveStatic serves GET /static/{hash}/{path...}: a file of the static
// directory, which browsers may keep for a year. A request with another hash
// gets a 404: it comes from a page of another version, which these files
// may not suit.
func serveStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	ctype, ok := contentTypes[path.Ext(name)]
	if r.PathValue("hash") != staticHash || !ok {
		http.NotFound(w, r)
		return
	}
	// ReadFile fails for directories, and for names that aren't valid.
	b, err := fs.ReadFile(staticFS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", staticCacheControl)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}

// hashFiles returns a hash of the names and the contents of the files in
// fsys: the first 64 bits of their SHA-256, in hex.
func hashFiles(fsys fs.FS) string {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		// The name and the size delimit each file, so that bytes moved
		// from one file to the next change the hash.
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", name, len(b))
		_, _ = h.Write(b)
		return nil
	})
	if err != nil {
		panic("web: can't hash the static files: " + err.Error()) // they're embedded
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
