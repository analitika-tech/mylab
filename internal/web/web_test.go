package web

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func newHandler(cfg Config) http.Handler {
	return Handler(cfg, slog.New(slog.DiscardHandler))
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	return serve(h, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
}

// postForm returns a form post of form to target, from the UI's own page,
// as a browser sends it.
func postForm(t *testing.T, target string, form url.Values) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func TestSecurityHeaders(t *testing.T) {
	ui := newHandler(Config{Development: true})
	// The master sets its own Referrer-Policy before the UI's handler runs
	// (DESIGN §5).
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		ui.ServeHTTP(w, r)
	})
	for _, req := range []*http.Request{
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/styleguide", nil),
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/no-such-page", nil),
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, staticPath("fonts.css"), nil),
		postForm(t, "/theme", url.Values{"theme": {"dark"}}),
	} {
		name := req.Method + " " + req.URL.Path
		header := serve(h, req).Header()
		// Under no-referrer, browsers post the UI's forms with Origin: null,
		// which CrossOriginProtection refuses where they don't send
		// Sec-Fetch-Site: over plain HTTP, to a host other than localhost.
		if got := header.Values("Referrer-Policy"); len(got) != 1 || got[0] != "same-origin" {
			t.Errorf("%s: Referrer-Policy %q, want same-origin", name, got)
		}
		directives := map[string]string{}
		for d := range strings.SplitSeq(header.Get("Content-Security-Policy"), ";") {
			directive, value, _ := strings.Cut(strings.TrimSpace(d), " ")
			directives[directive] = value
		}
		// Scripts, fonts and requests fall back to default-src: the master
		// only, and never eval. Styles may also be inline, for the style
		// element that the Tailwind browser build adds.
		for directive, want := range map[string]string{
			"default-src":     "'self'",
			"style-src":       "'self' 'unsafe-inline'",
			"object-src":      "'none'",
			"base-uri":        "'none'",
			"frame-ancestors": "'none'",
			"form-action":     "'self'",
		} {
			if got := directives[directive]; got != want {
				t.Errorf("%s: Content-Security-Policy has %s %q, want %q", name, directive, got, want)
			}
		}
		for _, directive := range []string{"script-src", "font-src", "connect-src", "img-src"} {
			if got, ok := directives[directive]; ok {
				t.Errorf("%s: Content-Security-Policy has %s %q, want default-src's", name, directive, got)
			}
		}
	}
}

// TestPages checks the pages that anyone may see, for a browser that isn't
// signed in, which call no API. TestRedirects and TestSignedOutPages check
// the others.
func TestPages(t *testing.T) {
	for _, tc := range []struct {
		dev    bool
		target string
		status int
		text   string
	}{
		{true, "/styleguide", http.StatusOK, "<h1 class=\"text-heading-04\">Styleguide</h1>"},
		{false, "/styleguide", http.StatusNotFound, "Page not found"},
		{true, "/no-such-page", http.StatusNotFound, "Page not found"},
		{false, "/no-such-page", http.StatusNotFound, "Page not found"},
	} {
		rec := get(t, newHandler(Config{Development: tc.dev}), tc.target)
		name := tc.target
		if tc.dev {
			name += " in development"
		}
		if rec.Code != tc.status {
			t.Errorf("GET %s: status %d, want %d", name, rec.Code, tc.status)
		}
		for header, want := range map[string]string{
			"Content-Type":  "text/html; charset=utf-8",
			"Cache-Control": "no-store",
		} {
			if got := rec.Header().Get(header); got != want {
				t.Errorf("GET %s: %s = %q, want %q", name, header, got, want)
			}
		}
		if body := rec.Body.String(); !strings.Contains(body, tc.text) {
			t.Errorf("GET %s: the page doesn't contain %q", name, tc.text)
		}
	}
}

func TestPageTheme(t *testing.T) {
	h := newHandler(Config{Development: true})
	for cookie, want := range map[string]theme{
		"":      themeSystem,
		"light": themeLight,
		"dark":  themeDark,
		"blue":  themeSystem,
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/styleguide?x=1", nil)
		if cookie != "" {
			req.Header.Set("Cookie", themeCookie+"="+cookie)
		}
		body := serve(h, req).Body.String()
		for _, html := range []string{
			`<html lang="en" data-theme="` + string(want) + `">`,
			`<meta name="color-scheme" content="` + want.colorScheme() + `">`,
			`<input type="hidden" name="next" value="/styleguide?x=1">`,
			`value="` + string(want) + `" aria-pressed="true"`,
		} {
			if !strings.Contains(body, html) {
				t.Errorf("theme cookie %q: the page doesn't contain %s", cookie, html)
			}
		}
		// The inlined app.css has the attribute too, in a selector.
		if n := strings.Count(body, `aria-pressed="true">`); n != 1 {
			t.Errorf("theme cookie %q: %d theme buttons are pressed, want 1", cookie, n)
		}
	}
}

func TestSetTheme(t *testing.T) {
	for _, secure := range []bool{false, true} {
		h := newHandler(Config{SecureCookies: secure})
		for _, tc := range []struct {
			theme  string
			value  string
			maxAge int
		}{
			{"light", "light", themeMaxAge},
			{"dark", "dark", themeMaxAge},
			// The system's theme deletes the cookie.
			{"system", "", 0},
		} {
			rec := serve(h, postForm(t, "/theme", url.Values{"theme": {tc.theme}, "next": {"/styleguide?x=1"}}))
			if rec.Code != http.StatusSeeOther {
				t.Errorf("theme %s: status %d, want %d", tc.theme, rec.Code, http.StatusSeeOther)
			}
			if got := rec.Header().Get("Location"); got != "/styleguide?x=1" {
				t.Errorf("theme %s: Location %q, want /styleguide?x=1", tc.theme, got)
			}
			want := fmt.Sprintf("%s=%s; Path=/; Max-Age=%d; HttpOnly", themeCookie, tc.value, tc.maxAge)
			if secure {
				want += "; Secure"
			}
			want += "; SameSite=Lax"
			if got := rec.Header().Get("Set-Cookie"); got != want {
				t.Errorf("theme %s: Set-Cookie %q, want %q", tc.theme, got, want)
			}
		}
	}
}

func TestSetThemeRejects(t *testing.T) {
	h := newHandler(Config{})
	for name, req := range map[string]*http.Request{
		"an unknown theme":  postForm(t, "/theme", url.Values{"theme": {"blue"}}),
		"no theme":          postForm(t, "/theme", url.Values{"next": {"/"}}),
		"a body over 64KiB": postForm(t, "/theme", url.Values{"theme": {"dark"}, "next": {"/" + strings.Repeat("a", maxFormBytes)}}),
	} {
		rec := serve(h, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want %d", name, rec.Code, http.StatusBadRequest)
		}
		if got := rec.Header().Get("Set-Cookie"); got != "" {
			t.Errorf("%s: Set-Cookie %q, want none", name, got)
		}
	}
}

// TestCrossOriginFormPost checks that a form on another site can't post to
// the UI, which would change the user's settings, and later act as them.
func TestCrossOriginFormPost(t *testing.T) {
	h := newHandler(Config{})
	for _, tc := range []struct {
		name, header, value string
		status              int
	}{
		{"a same-origin post", "Sec-Fetch-Site", "same-origin", http.StatusSeeOther},
		{"a cross-site post", "Sec-Fetch-Site", "cross-site", http.StatusForbidden},
		{"a post from another subdomain", "Sec-Fetch-Site", "same-site", http.StatusForbidden},
		// Browsers without Sec-Fetch-Site send Origin.
		{"a post from the same origin, without Sec-Fetch-Site", "Origin", "http://example.com", http.StatusSeeOther},
		{"a post from another origin, without Sec-Fetch-Site", "Origin", "https://evil.example", http.StatusForbidden},
	} {
		req := postForm(t, "/theme", url.Values{"theme": {"dark"}})
		req.Header.Del("Sec-Fetch-Site")
		req.Header.Set(tc.header, tc.value)
		rec := serve(h, req)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
		}
		if got := rec.Header().Get("Set-Cookie"); tc.status == http.StatusForbidden && got != "" {
			t.Errorf("%s: Set-Cookie %q, want none", tc.name, got)
		}
	}
}

func TestLocalPath(t *testing.T) {
	for next, want := range map[string]string{
		"/":                   "/",
		"/styleguide":         "/styleguide",
		"/styleguide?a=1&b=2": "/styleguide?a=1&b=2",
		"/a%20b":              "/a%20b",
		"":                    "/",
		"styleguide":          "/",
		"/%zz":                "/",
		// Each of these names another site.
		"//evil.example/":       "/",
		"/\\evil.example/":      "/",
		"/\t/evil.example/":     "/",
		"/\n/evil.example/":     "/",
		"https://evil.example/": "/",
		"javascript:alert(1)":   "/",
		"/\x7f":                 "/",
	} {
		if got := localPath(next); got != want {
			t.Errorf("localPath(%q) = %q, want %q", next, got, want)
		}
	}
}

func TestStatic(t *testing.T) {
	h := newHandler(Config{})
	files := 0
	err := fs.WalkDir(staticFS, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		want, err := fs.ReadFile(staticFS, name)
		if err != nil {
			return err
		}
		ctype, ok := contentTypes[path.Ext(name)]
		if !ok {
			t.Errorf("static/%s: contentTypes has no type for %s files", name, path.Ext(name))
		}
		rec := get(t, h, staticPath(name))
		if rec.Code != http.StatusOK || rec.Body.String() != string(want) {
			t.Errorf("GET %s: status %d and %d bytes, want 200 and static/%s", staticPath(name), rec.Code, rec.Body.Len(), name)
		}
		for header, want := range map[string]string{
			"Content-Type":  ctype,
			"Cache-Control": "public, max-age=31536000, immutable",
		} {
			if got := rec.Header().Get(header); got != want {
				t.Errorf("GET %s: %s = %q, want %q", staticPath(name), header, got, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("static has no files")
	}

	for _, target := range []string{
		// Another version's files.
		"/static/0123456789abcdef/fonts.css",
		// Directories, and files that don't exist.
		"/static/" + staticHash + "/",
		"/static/" + staticHash + "/fonts",
		"/static/" + staticHash + "/fonts/",
		"/static/" + staticHash + "/missing.css",
	} {
		if rec := get(t, h, target); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", target, rec.Code)
		}
	}
}

func TestHashFiles(t *testing.T) {
	a := hashFiles(fstest.MapFS{"a.css": {Data: []byte("ab")}, "b.css": {Data: []byte("c")}})
	for name, fsys := range map[string]fstest.MapFS{
		"a changed file":            {"a.css": {Data: []byte("ax")}, "b.css": {Data: []byte("c")}},
		"bytes moved between files": {"a.css": {Data: []byte("a")}, "b.css": {Data: []byte("bc")}},
		"a renamed file":            {"a.css": {Data: []byte("ab")}, "c.css": {Data: []byte("c")}},
		"a new file":                {"a.css": {Data: []byte("ab")}, "b.css": {Data: []byte("c")}, "c.css": {}},
	} {
		if hashFiles(fsys) == a {
			t.Errorf("%s doesn't change the hash", name)
		}
	}
	if b := hashFiles(fstest.MapFS{"b.css": {Data: []byte("c")}, "a.css": {Data: []byte("ab")}}); b != a {
		t.Errorf("the same files hash to %s and %s", a, b)
	}
}

// TestFontsCSS checks that fonts.css declares every font file of static/,
// and only those.
func TestFontsCSS(t *testing.T) {
	css, err := fs.ReadFile(staticFS, "fonts.css")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`url\("([^"]+)"\)`).FindAllStringSubmatch(string(css), -1) {
		declared[m[1]] = true
		if _, err := fs.Stat(staticFS, m[1]); err != nil {
			t.Errorf("fonts.css: %s: %v", m[1], err)
		}
	}
	fonts, _ := fs.Glob(staticFS, "fonts/*.woff2")
	for _, f := range fonts {
		if !declared[f] {
			t.Errorf("fonts.css doesn't declare static/%s", f)
		}
	}
	if len(fonts) == 0 {
		t.Error("static/fonts has no fonts")
	}
}

// TestScripts checks the UI's scripts against the Content-Security-Policy,
// which refuses eval and its kin (DESIGN §13): no script, the CodeMirror
// bundle and xterm.js included, evaluates strings as code, or starts a
// worker, but htmx, whose eval is behind its allowEval, which live pages
// turn off. It checks too that the vendored scripts that pages load are
// there, with xterm.js's and the licenses of the CodeMirror bundle's
// packages, each of which vendor.sh pins.
func TestScripts(t *testing.T) {
	// evals are the scripts that may have eval's kin, each behind a
	// setting that turns it off.
	evals := map[string]bool{"vendor/htmx.min.js": true}
	if !strings.Contains(htmxConfig, `"allowEval":false`) || !strings.Contains(htmxConfig, `"selfRequestsOnly":true`) ||
		!strings.Contains(htmxConfig, `"allowScriptTags":false`) {
		t.Errorf("htmx's configuration %s doesn't turn eval and scripts off, and keep requests to the master", htmxConfig)
	}
	for _, name := range []string{"vendor/htmx.min.js", "vendor/htmx-ext-sse.min.js", "vendor/htmx-LICENSE.txt", "vendor/htmx-ext-sse-LICENSE.txt"} {
		if _, err := fs.Stat(staticFS, name); err != nil {
			t.Errorf("static/%s: %v; run make web-vendor", name, err)
		}
	}
	forbidden := regexp.MustCompile(`\beval\(|new Function\(|\bFunction\(\s*["'\x60]|new (Shared)?Worker\(|importScripts\(|` +
		`setTimeout\(\s*["'\x60]|setInterval\(\s*["'\x60]`)
	scripts := 0
	err := fs.WalkDir(staticFS, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(name) != ".js" {
			return err
		}
		scripts++
		b, err := fs.ReadFile(staticFS, name)
		if err != nil {
			return err
		}
		if m := forbidden.Find(b); m != nil && !evals[name] {
			t.Errorf("static/%s has %q, which the Content-Security-Policy refuses", name, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scripts == 0 {
		t.Fatal("static has no scripts")
	}

	// xterm.js and its fit addon, which the terminal imports, with their
	// stylesheet and licenses.
	for _, name := range []string{"vendor/xterm.js", "vendor/xterm-addon-fit.js", "vendor/xterm.css", "vendor/xterm-LICENSE.txt",
		"vendor/xterm-addon-fit-LICENSE.txt"} {
		if b, err := fs.ReadFile(staticFS, name); err != nil || len(b) == 0 {
			t.Errorf("static/%s: %v; run make web-vendor", name, err)
		}
	}
	terminal, _ := fs.ReadFile(staticFS, "container-terminal.js")
	if !bytes.Contains(terminal, []byte(`from "./vendor/xterm.js";`)) || !bytes.Contains(terminal, []byte(`from "./vendor/xterm-addon-fit.js";`)) {
		t.Error("container-terminal.js doesn't import ./vendor/xterm.js and ./vendor/xterm-addon-fit.js")
	}

	bundle, err := fs.ReadFile(staticFS, "vendor/codemirror.js")
	if err != nil || len(bundle) == 0 {
		t.Fatalf("static/vendor/codemirror.js, which code-editor.js imports: %v; run make web-vendor", err)
	}
	editor, _ := fs.ReadFile(staticFS, "code-editor.js")
	if !bytes.Contains(editor, []byte(`from "./vendor/codemirror.js";`)) {
		t.Error("code-editor.js doesn't import ./vendor/codemirror.js")
	}
	licenses, err := fs.ReadFile(staticFS, "vendor/codemirror-LICENSE.txt")
	if err != nil {
		t.Fatalf("static/vendor/codemirror-LICENSE.txt: %v", err)
	}
	script, err := os.ReadFile("vendor.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, pins, _ := strings.Cut(string(script), "codemirror='\n")
	pins, _, _ = strings.Cut(pins, "'")
	n := 0
	for line := range strings.Lines(pins) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		n++
		if !bytes.Contains(licenses, []byte(fields[0]+" "+fields[1]+"\n")) {
			t.Errorf("codemirror-LICENSE.txt has no license of %s %s", fields[0], fields[1])
		}
	}
	if n == 0 {
		t.Error("vendor.sh pins no CodeMirror packages")
	}
}

func TestIcons(t *testing.T) {
	files, _ := fs.Glob(iconFiles, "icons/*.svg")
	if len(icons) != len(files) {
		t.Errorf("%d of the %d icon files match svgFile", len(icons), len(files))
	}
	named := map[iconName]bool{}
	for _, name := range iconNames {
		named[name] = true
		if _, ok := icons[name]; !ok {
			t.Errorf("icon %s: icons/%s.svg is missing, or doesn't match svgFile", name, name)
		}
	}
	for name := range icons {
		if !named[name] {
			t.Errorf("icons/%s.svg: iconNames doesn't have it", name)
		}
	}
	if err := icon("no-such-icon", "").Render(t.Context(), io.Discard); err == nil {
		t.Error("rendering an icon that doesn't exist succeeded, want an error")
	}
}

// TestAppCSS checks that app.css can sit in the style element that pages
// inline it in.
func TestAppCSS(t *testing.T) {
	if strings.Contains(strings.ToLower(appCSS), "</style") {
		t.Error(`app.css contains "</style", which would end the page's style element`)
	}
	if !strings.HasPrefix(appCSS, tailwindImport) {
		t.Errorf("app.css doesn't start with %q", tailwindImport)
	}
	// Browsers would fetch an @import of the style element, and the
	// Tailwind browser build imports Tailwind only into styles with none.
	if strings.Contains(tailwindStyle, "@import") {
		t.Error(`the page's style element contains "@import"`)
	}
}

// TestStyleBeforeTailwind checks that pages have the whole design system
// before the Tailwind browser build runs. After it, a page that arrives in
// pieces, as on a phone's network, would stay without styles.
func TestStyleBeforeTailwind(t *testing.T) {
	body := get(t, newHandler(Config{Development: true}), "/styleguide").Body.String()
	script := `<script src="` + staticPath("vendor/tailwindcss-browser.js") + `"></script>`
	before, _, ok := strings.Cut(body, script)
	if !ok {
		t.Fatalf("the page doesn't contain %s", script)
	}
	if !strings.Contains(before, tailwindStyle) {
		t.Error("the page's style element isn't before the Tailwind browser build")
	}
	if n := strings.Count(body, `<style type="text/tailwindcss">`); n != 1 {
		t.Errorf("the page has %d styles for the Tailwind browser build, want 1", n)
	}
}

// Every page's footer links the licence and the master's source, which
// AGPL-3.0 asks it to offer its users (REL-09); none without a source.
func TestSourceFooter(t *testing.T) {
	const source = "https://github.com/analitika-tech/myLab/tree/v1.4.0"
	footer := `<footer class="px-8 py-4 text-label-01 text-muted"><a href="/docs/current/reference/licences" class="link">AGPL-3.0</a> · ` +
		`<a href="` + source + `" class="link">Source code</a></footer>`
	for _, target := range []string{"/styleguide", "/no-such-page"} {
		rec := get(t, newHandler(Config{Development: true, SourceURL: source}), target)
		checkHTML(t, target, rec, footer)
		rec = get(t, newHandler(Config{Development: true}), target)
		if strings.Contains(rec.Body.String(), "<footer") {
			t.Errorf("%s without a source: a footer", target)
		}
	}
}
