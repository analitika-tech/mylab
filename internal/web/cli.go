package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/analitika-tech/myLab/internal/platform/cliinstall"
)

// cliPath is the page that installs labctl, the command-line client.
const cliPath = "/cli"

// cliOS is an operating system that the master has a labctl for: as Go names
// it, and as people do, with its architectures, the likelier one first.
type cliOS struct {
	name, label string
	archs       []cliArch
}

// cliArch is an architecture, as Go names it, and as the system's users do.
type cliArch struct{ name, label string }

// cliSystems are the platforms of labctl (REL-03), in the order of the page's
// switch.
var cliSystems = []cliOS{
	{"darwin", "macOS", []cliArch{{"arm64", "Apple silicon"}, {"amd64", "Intel"}}},
	{"linux", "Linux", []cliArch{{"amd64", "amd64"}, {"arm64", "arm64"}}},
	{"windows", "Windows", []cliArch{{"amd64", "amd64"}, {"arm64", "arm64"}}},
}

// cliPlatform returns the platform that the page shows: that of its query, or
// else the browser's, as far as its User-Agent tells. Browsers on a Mac always
// say Intel, and those on Windows x64, so the architecture is the likelier one
// of the system, unless a Linux browser names it.
func cliPlatform(q url.Values, userAgent string) (cliOS, cliArch) {
	i := slices.IndexFunc(cliSystems, func(o cliOS) bool { return o.name == q.Get("os") })
	guessed := i < 0
	if guessed {
		name := "linux"
		switch {
		case strings.Contains(userAgent, "Windows"):
			name = "windows"
		case strings.Contains(userAgent, "Macintosh"):
			name = "darwin"
		}
		i = slices.IndexFunc(cliSystems, func(o cliOS) bool { return o.name == name })
	}
	system := cliSystems[i]
	arch := q.Get("arch")
	if guessed && arch == "" && system.name == "linux" && strings.Contains(userAgent, "aarch64") {
		arch = "arm64"
	}
	if j := slices.IndexFunc(system.archs, func(a cliArch) bool { return a.name == arch }); j >= 0 {
		return system, system.archs[j]
	}
	return system, system.archs[0]
}

// cliPagePath returns the path of the page for a platform.
func cliPagePath(goos, arch string) string {
	return cliPath + "?" + url.Values{"os": {goos}, "arch": {arch}}.Encode()
}

// cliVersion returns the version of the labctl that the master serves, from
// GET /version, which is beside the API, and public.
func (c *apiClient) cliVersion() (string, error) {
	req, err := c.requestTo(c.from.Context(), http.MethodGet, "/version", nil)
	if err != nil {
		return "", err
	}
	rec := &recorder{header: http.Header{}}
	if err := serveInProcess(c.h, rec, req); err != nil {
		return "", fmt.Errorf("web: GET /version: %w", err)
	}
	if rec.status != 0 && rec.status != http.StatusOK {
		return "", newAPIError(http.MethodGet, "/version", rec)
	}
	var v struct {
		CLIVersion string `json:"cli_version"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &v); err != nil {
		return "", fmt.Errorf("web: GET /version: %w", err)
	}
	return v.CLIVersion, nil
}

// cliChecksum returns the SHA-256 of the master's labctl for the platform, in
// hex.
func (c *apiClient) cliChecksum(goos, arch string) (string, error) {
	b, err := c.text("/cli/downloads/" + url.PathEscape(goos) + "/" + url.PathEscape(arch) + "/sha256")
	if err != nil {
		return "", err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	return sum, nil
}

// cliView is the page that installs labctl, for one platform.
type cliView struct {
	os   cliOS
	arch cliArch
	// failed is why the master can't serve labctl, or nil. The page then has
	// no commands that install it.
	failed *alert
	// version and sha256 are of the master's labctl for the platform.
	version, sha256 string
	// masterURL is the master's public URL, which the commands name.
	masterURL string
}

// systems and archs are the links of the page's two switches. Another system
// starts with its likelier architecture.
func (v cliView) systems() []switchLink {
	links := make([]switchLink, len(cliSystems))
	for i, o := range cliSystems {
		links[i] = switchLink{label: o.label, href: cliPagePath(o.name, o.archs[0].name), current: o.name == v.os.name}
		if o.name == v.os.name {
			links[i].href = cliPagePath(o.name, v.arch.name)
		}
	}
	return links
}

func (v cliView) archs() []switchLink {
	links := make([]switchLink, len(v.os.archs))
	for i, a := range v.os.archs {
		links[i] = switchLink{label: a.label, href: cliPagePath(v.os.name, a.name), current: a == v.arch}
	}
	return links
}

// platform names the chosen platform: "macOS on Apple silicon".
func (v cliView) platform() string { return v.os.label + " on " + v.arch.label }

// installHint says what the command that installs labctl does, and where to
// run it.
func (v cliView) installHint() string {
	shell := "a terminal"
	if v.os.name == "windows" {
		shell = "PowerShell"
	}
	return "Run this in " + shell + ". It installs labctl " + v.version + " for " + v.platform() + ". Run it again to update."
}

// downloadLabel is the link that downloads the file in the browser.
func (v cliView) downloadLabel() string { return "Download " + v.fileName() + " for " + v.platform() }

// install, path and check are the commands that install labctl, that add its
// directory to the Path, for Windows only, and that check what's installed.
func (v cliView) install() string { return cliinstall.Command(v.masterURL, v.os.name, v.arch.name) }
func (v cliView) path() string    { return cliinstall.PathCommand(v.os.name) }
func (v cliView) check() string   { return cliinstall.CheckCommand(v.os.name, v.sha256) }

// login is the command that logs in to this master.
func (v cliView) login() string { return "labctl login " + v.masterURL }

// download is the path of the file, which the API serves to anyone.
func (v cliView) download() string { return cliinstall.DownloadPath(v.os.name, v.arch.name) }

// fileName is the name that the browser saves the file as.
func (v cliView) fileName() string {
	if v.os.name == "windows" {
		return "labctl.exe"
	}
	return "labctl"
}

// cli serves GET /cli: how to install labctl from this master, for the
// platform of the query, or the browser's, and how to log in with it.
func (s *server) cli(w http.ResponseWriter, r *http.Request, v *viewer) {
	cv := cliView{masterURL: strings.TrimSuffix(s.cfg.PublicURL, "/")}
	cv.os, cv.arch = cliPlatform(r.URL.Query(), r.UserAgent())
	status := http.StatusOK
	var err error
	if cv.sha256, err = v.api.cliChecksum(cv.os.name, cv.arch.name); err == nil {
		cv.version, err = v.api.cliVersion()
	}
	switch {
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "cli_binaries_unavailable"):
		// The page itself works: it says what doesn't.
		cv.failed = &alert{
			kind: noticeWarning, title: "This master can't serve labctl.",
			message: "An admin should check the master's log, which says why.",
		}
	case err != nil:
		var a alert
		a, status = s.failure(r, err)
		cv.failed = &a
		passRetryAfter(w, err)
	}
	s.render(w, r, status, cliPage(s.newPage(r, v, "Command line"), cv))
}
