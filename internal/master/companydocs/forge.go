package companydocs

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
)

// The forges' styles of the web pages of a file at a commit.
const (
	// styleGitea is Forgejo's and Gitea's, and any forge that the URL
	// doesn't name: <repo>/src/commit/<sha>/<path>, for a file or a
	// folder.
	styleGitea = iota
	// styleGitHub is GitHub's: <repo>/blob/<sha>/<path> for a file, and
	// <repo>/tree/<sha>/<path> for a folder.
	styleGitHub
	// styleGitLab is GitLab's: <repo>/-/blob/<sha>/<path> and
	// <repo>/-/tree/<sha>/<path>.
	styleGitLab
)

// forge is where a repository's web pages are, as its URL tells: the URL's
// host, with its path but without .git, over https, or over http with its
// port for an http:// URL. An SSH URL's port is SSH's, never the web's, so
// it's left out.
type forge struct {
	base  string
	style int
}

// forgeOf returns the forge of the repository at the URL, and whether its
// URL tells one.
func forgeOf(repoURL string) (forge, bool) {
	ep, err := gitfetch.ParseURL(repoURL)
	if err != nil {
		return forge{}, false
	}
	host := ep.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	scheme := "https"
	switch ep.Scheme {
	case gitfetch.SchemeHTTP:
		scheme = "http"
		if ep.Port != 80 {
			host += ":" + strconv.Itoa(ep.Port)
		}
	case gitfetch.SchemeHTTPS:
		if ep.Port != 443 {
			host += ":" + strconv.Itoa(ep.Port)
		}
	}
	p := strings.TrimSuffix(strings.Trim(ep.Path, "/"), ".git")
	f := forge{base: scheme + "://" + host + "/" + p, style: styleGitea}
	switch {
	case ep.Host == "github.com" || ep.Host == "www.github.com":
		f.style = styleGitHub
	case ep.Host == "gitlab.com" || strings.HasPrefix(ep.Host, "gitlab."):
		f.style = styleGitLab
	}
	return f, true
}

// url returns the web page of the file, or of the folder when dir is set,
// at p from the repository's root, at the commit.
func (f forge) url(commit, p string, dir bool) string {
	var segs []string
	for s := range strings.SplitSeq(strings.Trim(p, "/"), "/") {
		if s != "" {
			segs = append(segs, url.PathEscape(s))
		}
	}
	rest := commit
	if len(segs) > 0 {
		rest += "/" + strings.Join(segs, "/")
	}
	kind := "blob"
	if dir {
		kind = "tree"
	}
	switch f.style {
	case styleGitHub:
		return f.base + "/" + kind + "/" + rest
	case styleGitLab:
		return f.base + "/-/" + kind + "/" + rest
	}
	return f.base + "/src/commit/" + rest
}
