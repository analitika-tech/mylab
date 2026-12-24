package web

import (
	"net/http"
	"net/url"
	"strings"
)

// theme is the color theme that the user chose: light, dark, or the
// system's, which follows the operating system's preference.
type theme string

const (
	themeSystem theme = "system"
	themeLight  theme = "light"
	themeDark   theme = "dark"
)

// themes are the choices of the theme switch, in its order.
var themes = []struct {
	value theme
	label string
}{
	{themeSystem, "System"},
	{themeLight, "Light"},
	{themeDark, "Dark"},
}

const (
	// themeCookie keeps the theme that the user chose. Without it, the
	// theme is the system's.
	themeCookie = "theme"
	// themeMaxAge is how long the cookie lasts, in seconds: a year.
	themeMaxAge = 365 * 24 * 60 * 60
	// maxFormBytes caps the body of the theme switch's post. Its next is
	// a request URI, which the request line already caps at 64 KiB.
	maxFormBytes = 64 << 10
)

// themeOf returns the theme that r's cookie names, or the system's.
func themeOf(r *http.Request) theme {
	c, err := r.Cookie(themeCookie)
	if err != nil {
		return themeSystem
	}
	switch t := theme(c.Value); t {
	case themeLight, themeDark:
		return t
	}
	return themeSystem
}

// colorScheme is the value of the page's color-scheme meta element, which
// browsers apply before the styles load. app.css sets the same.
func (t theme) colorScheme() string {
	if t == themeSystem {
		return "light dark"
	}
	return string(t)
}

// setTheme serves POST /theme, the theme switch's form: it keeps the chosen
// theme in the cookie, or deletes the cookie for the system's, and sends the
// browser back to the form's next with a 303.
func (s *server) setTheme(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request: the form can't be read.", http.StatusBadRequest)
		return
	}
	c := &http.Cookie{ //nolint:gosec // G124: Secure follows MYLAB_PUBLIC_URL, which only development may make plain HTTP.
		Name:     themeCookie,
		Path:     "/",
		Secure:   s.cfg.SecureCookies,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	switch t := theme(r.PostForm.Get("theme")); t {
	case themeLight, themeDark:
		c.Value = string(t)
		c.MaxAge = themeMaxAge
	case themeSystem:
		c.MaxAge = -1
	default:
		http.Error(w, "Bad request: the theme must be system, light or dark.", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, c)
	http.Redirect(w, r, localPath(r.PostForm.Get("next")), http.StatusSeeOther) //nolint:gosec // G710: localPath allows only paths on this site.
}

// localPath returns next if it's a path on this site, and "/" otherwise, so
// that a form can't send the browser elsewhere. Browsers read a backslash as
// a slash and drop tabs and newlines, so "/\host" and "/<tab>/host" would
// name another host, as "//host" does.
func localPath(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsFunc(next, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }) {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return next
}
