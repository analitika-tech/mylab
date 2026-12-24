package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/platform/cliinstall"
)

const fakePublicURL = "https://lab.example.com"

// cliBrowser returns a browser of the member, who has no role anywhere.
func cliBrowser(t *testing.T, api *fakeAPI) *browser {
	t.Helper()
	b := newBrowser(t, Config{PublicURL: fakePublicURL + "/"}, api, nil)
	b.cookies[sessionCookie] = api.signIn(memberEmail)
	return b
}

// getAs gets the target as a browser with the User-Agent.
func getAs(t *testing.T, b *browser, target, userAgent string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	req.Header.Set("User-Agent", userAgent)
	return b.do(req)
}

// preOf returns the text of the page's pre with the ID.
func preOf(t *testing.T, rec *httptest.ResponseRecorder, id string) string {
	t.Helper()
	m := regexp.MustCompile(`<pre id="` + id + `"[^>]*>([^<]*)</pre>`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// Each of the six platforms shows its own command, checksum and download, to a
// user without any role, with the master's public URL in the commands, and a
// copy button for each.
func TestCLIPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	b := cliBrowser(t, api)
	for _, platform := range fakePlatforms {
		goos, arch, _ := strings.Cut(platform, "/")
		rec := b.get("/cli?os=" + goos + "&arch=" + arch)
		checkPage(t, platform, rec, http.StatusOK, "Command line", "labctl "+fakeVersion, fakeCLISum(platform))
		if got, want := preOf(t, rec, "install-command"), cliinstall.Command(fakePublicURL, goos, arch); got != want {
			t.Errorf("%s: the command is %s, want %s", platform, got, want)
		}
		if got, want := preOf(t, rec, "check-command"), cliinstall.CheckCommand(goos, fakeCLISum(platform)); got != want {
			t.Errorf("%s: the check is %s, want %s", platform, got, want)
		}
		if got := preOf(t, rec, "path-command"); (got != "") != (goos == "windows") || got != cliinstall.PathCommand(goos) {
			t.Errorf("%s: the path's command is %q", platform, got)
		}
		if got := preOf(t, rec, "login-command"); got != "labctl login "+fakePublicURL {
			t.Errorf("%s: the login is %q", platform, got)
		}
		checkHTML(t, platform, rec, `<a href="/api/v1/cli/downloads/`+platform+`" class="link" download="labctl`)
		body := rec.Body.String()
		for _, id := range []string{"install-command", "check-command", "login-command"} {
			if !strings.Contains(body, `<copy-button for="`+id+`"`) {
				t.Errorf("%s: %s has no copy button", platform, id)
			}
		}
		if got := strings.Contains(body, "macOS may block"); got != (goos == "darwin") {
			t.Errorf("%s: the warning about macOS is there: %t", platform, got)
		}
		// The switches mark the platform, and link to the others.
		if n := strings.Count(body, `class="px-2 sm:px-4" aria-current="page"`); n != 2 {
			t.Errorf("%s: %d current links in the switches, want 2", platform, n)
		}
		for _, o := range cliSystems {
			if !strings.Contains(body, `href="/cli?arch=`) || !strings.Contains(body, `&amp;os=`+o.name+`"`) {
				t.Errorf("%s: no link to %s", platform, o.label)
			}
		}
	}
	checkRedirect(t, "signed out", newBrowser(t, Config{}, api, nil).get("/cli?os=linux"), "/sign-in?next=%2Fcli%3Fos%3Dlinux")
}

// The page starts with the browser's system, as far as its User-Agent tells,
// and a platform that doesn't exist counts as none.
func TestCLIPlatform(t *testing.T) {
	const (
		mac     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
		windows = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0"
		arm     = "Mozilla/5.0 (X11; Linux aarch64; rv:133.0) Gecko/20100101 Firefox/133.0"
	)
	b := cliBrowser(t, newFakeAPI().withAdmin().withMember())
	for _, tc := range []struct{ target, userAgent, want string }{
		{"/cli", mac, "darwin/arm64"},
		{"/cli", windows, "windows/amd64"},
		{"/cli", firefoxUA, "linux/amd64"},
		{"/cli", arm, "linux/arm64"},
		{"/cli", "", "linux/amd64"},
		{"/cli?os=windows", mac, "windows/amd64"},
		{"/cli?os=linux", arm, "linux/amd64"},
		{"/cli?arch=amd64", mac, "darwin/amd64"},
		{"/cli?os=plan9&arch=mips", mac, "darwin/arm64"},
		{"/cli?os=..%2F..&arch=%22%3E", windows, "windows/amd64"},
	} {
		goos, arch, _ := strings.Cut(tc.want, "/")
		rec := getAs(t, b, tc.target, tc.userAgent)
		if got := preOf(t, rec, "install-command"); rec.Code != http.StatusOK || got != cliinstall.Command(fakePublicURL, goos, arch) {
			t.Errorf("%s as %.30s: %d %s, want %s", tc.target, tc.userAgent, rec.Code, got, tc.want)
		}
	}
}

// When the master can't serve labctl, the page says so, and whom to ask, and
// still says how to log in.
func TestCLIUnavailable(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	api.noCLI = true
	rec := cliBrowser(t, api).get("/cli")
	checkPage(t, "without binaries", rec, http.StatusOK, "This master can't serve labctl.", "An admin should check the master's log")
	if preOf(t, rec, "install-command") != "" || strings.Contains(rec.Body.String(), "/api/v1/cli/downloads") || preOf(t, rec, "login-command") == "" {
		t.Error("without binaries: the page has a command that installs labctl, or none that logs in")
	}

	api.noCLI, api.cliCode = false, "rate_limited"
	rec = cliBrowser(t, api).get("/cli")
	checkPage(t, "over the limit", rec, http.StatusTooManyRequests, "Too many attempts.", "Try again in 42 seconds.")
	if rec.Header().Get("Retry-After") != "42" {
		t.Error("over the limit: no Retry-After")
	}
}

// The account page links to the page, beside the sessions.
func TestAccountLinksToCLI(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	_, sessions, _ := strings.Cut(cliBrowser(t, api).get("/account").Body.String(), `<section id="sessions"`)
	if !strings.Contains(sessions, `<a href="/cli" class="link">`) {
		t.Error("the sessions don't link to /cli")
	}
}
