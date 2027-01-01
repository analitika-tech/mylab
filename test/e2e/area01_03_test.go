//go:build e2e

package e2e

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newSecret returns a new random secret: the only random values of the
// suite, which it checks only by their absence or their hash.
func newSecret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// The suite's users, by their short names. The admin sets up the master;
// the others accept invites (area 6).
var userEmails = map[string]string{
	"admin":        "admin@example.test",
	"maintainer":   "maintainer@example.test",
	"operator":     "operator@example.test",
	"viewer":       "viewer@example.test",
	"auditor":      "auditor@example.test",
	"maintainer-b": "maintainer-b@example.test",
	"throwaway":    "throwaway@example.test",
}

// areaInstall: the platform answers, reports its version, and serves the
// labctl that the client installs, as users install it.
func areaInstall(t *testing.T, s *suite) {
	if s.st.Users["admin"] == nil {
		s.st.Users["admin"] = &user{Name: "admin", Email: userEmails["admin"]}
	}
	admin := s.st.Users["admin"]

	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/ping", want: http.StatusOK})
	code, body, _ := s.raw(t, http.MethodGet, "/readyz")
	mustEqual(t, "/readyz's status", code, http.StatusOK)
	mustContain(t, "/readyz", string(body), `"status":"ok"`)
	doc := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/openapi.json", want: http.StatusOK}).body
	ops, err := operations(doc)
	if err != nil {
		t.Fatalf("/api/v1/openapi.json: %v", err)
	}
	repoDoc, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	repoOps, err := operations(repoDoc)
	if err != nil {
		t.Fatal(err)
	}
	mustEqual(t, "the operations that the master serves, and api/openapi.json's", len(ops), len(repoOps))

	// The version of the master, its worker binaries and labctl.
	code, body, _ = s.raw(t, http.MethodGet, "/version")
	mustEqual(t, "/version's status", code, http.StatusOK)
	var version obj
	if err := json.Unmarshal(body, &version); err != nil {
		t.Fatalf("/version: %v", err)
	}
	for _, f := range []string{"version", "worker_version", "cli_version"} {
		mustEqual(t, "/version's "+f, version.str(f), s.cfg.version)
	}
	s.st.Values["commit"] = version.str("commit")
	// The master offers its users its source, as AGPL-3.0 asks (REL-09): the
	// tree of its release tag in myLab's repository, or of its commit.
	repo := "https://github.com/analitika-tech/mylab/tree/"
	if src := version.str("source"); src != repo+"v"+s.cfg.version && src != repo+version.str("commit") {
		t.Errorf("/version's source is %q, want the tree of v%s or of %s", src, s.cfg.version, version.str("commit"))
	}
	// The image carries myLab's licence, NOTICE, and the notice of the
	// programs that it ships beside the binaries.
	mustContain(t, "the image's LICENSE", s.imageFile(t, "/usr/share/doc/mylab/LICENSE"), "GNU AFFERO GENERAL PUBLIC LICENSE")
	mustContain(t, "the image's NOTICE", s.imageFile(t, "/usr/share/doc/mylab/NOTICE"), "The myLab authors", "k8s.io/client-go")
	mustContain(t, "the image's THIRD-PARTY.md", s.imageFile(t, "/usr/share/doc/mylab/THIRD-PARTY.md"), "ansible-core")
	s.st.Values["built_at"] = version.str("built_at")
	if err := os.WriteFile(filepath.Join(s.cfg.out, "version.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	// The image's checksums of the worker binaries and of labctl, which the
	// release compares with the pushed image's.
	for _, kind := range []string{"worker", "cli"} {
		sums := s.imageFile(t, "/usr/share/mylab/"+kind+"/SHA256SUMS")
		s.st.Values[kind+" SHA256SUMS"] = sums
		if err := os.WriteFile(filepath.Join(s.cfg.out, kind+"-SHA256SUMS"), []byte(sums), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The client installs labctl for its platform, without a credential.
	arch := strings.TrimSpace(s.sh(t, "client", "uname", "-m"))
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	default:
		t.Fatalf("the client's machine is %s", arch)
	}
	download := masterURL + "/api/v1/cli/downloads/linux/" + arch
	s.sh(t, "client", "curl", "-fsS", "-o", "/usr/local/bin/labctl", download)
	s.sh(t, "client", "chmod", "0755", "/usr/local/bin/labctl")
	sum := strings.Fields(s.sh(t, "client", "sha256sum", "/usr/local/bin/labctl"))[0]
	mustEqual(t, "the checksum that the master serves", s.sh(t, "client", "curl", "-fsS", download+"/sha256"), sum+"  labctl\n")
	mustContain(t, "the image's SHA256SUMS", s.st.Values["cli SHA256SUMS"], sum+"  linux/"+arch+"/labctl\n")
	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/cli/downloads/plan9/" + arch, want: http.StatusNotFound, code: "platform_unsupported"})

	// labctl is the master's version.
	mustEqual(t, "labctl version", s.lab(t, admin, "version"),
		fmt.Sprintf("version: %s\ncommit: %s\nbuilt_at: %s\n", s.cfg.version, version.str("commit"), version.str("built_at")))

	// The docs, without a session (DOC-01): the image's own version's, with
	// this instance's URL and version filled in, as HTML for the web UI, as
	// Markdown for an agent, which asks with ?format=markdown or with
	// Accept, and searched. The docs have no images yet. Then those of the
	// earlier releases that the image carries (REL-04), newest first.
	versions := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/versions", want: http.StatusOK}).obj(t).items()
	carried := s.imageDocsVersions(t)
	mustEqual(t, "the versions of the docs: current, and the image's earlier releases' "+fmt.Sprint(carried), len(versions), 1+len(carried))
	mustEqual(t, "the current docs' slug", versions[0].str("slug"), "current")
	mustEqual(t, "the current docs' version", versions[0].str("version"), s.cfg.version)
	nav := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/nav", want: http.StatusOK}).obj(t)
	mustEqual(t, "the docs' title", nav.str("title"), "mylab")
	index := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/pages/index", want: http.StatusOK}).obj(t)
	mustContain(t, "the docs' index", index.str("html"), `This instance is <a href="`+masterURL+`">`, "runs mylab\n"+s.cfg.version)
	markdown := string(s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/pages/index?format=markdown", want: http.StatusOK}).body)
	mustContain(t, "the index's Markdown", markdown, "This instance is "+masterURL+", and runs mylab\n"+s.cfg.version+".")
	mustEqual(t, "the index's Markdown, for Accept: text/markdown",
		s.sh(t, "client", "curl", "-fsS", "-H", "Accept: text/markdown", masterURL+"/api/v1/docs/current/pages/index"), markdown)
	found := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/search?q=checksum+each+downl", want: http.StatusOK}).obj(t).items()
	if len(found) == 0 {
		t.Fatal("the docs' search finds nothing")
	}
	// The best comes first, however many other sections have the words too.
	mustEqual(t, "the page that a search finds first", found[0].str("path")+"#"+found[0].str("heading_id"), "cli/install#check-the-download")
	mustContain(t, "the search's snippet", found[0].str("snippet"), "<mark>checksum</mark> of <mark>each</mark> <mark>download</mark>")
	// Every word must match: one that no page has leaves nothing.
	none := s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/search?q=checksum+each+nosuchword", want: http.StatusOK}).obj(t).items()
	mustEqual(t, "the sections that a search with an unknown word finds", len(none), 0)
	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/current/files/images/none.png", want: http.StatusNotFound, code: "docs_file_not_found"})
	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/0.0/nav", want: http.StatusNotFound, code: "docs_version_not_found"})

	// labctl reads the same docs, before anyone has logged in: from
	// MYLAB_URL, or --url, without a token.
	docsEnv := []string{"MYLAB_URL=" + masterURL}
	mustEqual(t, "labctl docs index", s.run(t, call{user: admin, env: docsEnv, args: []string{"docs", "index"}}).stdout, markdown)
	mustContain(t, "labctl docs", s.run(t, call{user: admin, env: docsEnv, args: []string{"docs"}}).stdout,
		"Getting started\n  index ", "  cli/install ")
	mustContain(t, "labctl docs search", s.run(t, call{user: admin, args: []string{"docs", "search", "checksum", "each", "downl", "--url", masterURL}}).stdout,
		"cli/install#check-the-download")
	docsVersions := s.lab(t, admin, "docs", "versions", "--url", masterURL)
	mustContain(t, "labctl docs versions", docsVersions, "current  "+s.cfg.version)
	// Each earlier release's docs, after the current ones, with their
	// index, which labctl reads with --version.
	for i, v := range carried {
		got := versions[i+1]
		mustEqual(t, "the docs' version "+fmt.Sprint(i+1), got.str("slug")+" "+got.str("version")+" "+got.str("current"), v[0]+" "+v[1]+" false")
		earlier := string(s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/docs/" + v[0] + "/pages/index?format=markdown", want: http.StatusOK}).body)
		mustEqual(t, "labctl docs index --version "+v[0], s.run(t, call{user: admin, env: docsEnv, args: []string{"docs", "index", "--version", v[0]}}).stdout, earlier)
		if !slices.ContainsFunc(strings.Split(docsVersions, "\n"), func(line string) bool {
			f := strings.Fields(line)
			return len(f) >= 2 && f[0] == v[0] && f[1] == v[1]
		}) {
			t.Fatalf("labctl docs versions has no line for %s, %s:\n%s", v[0], v[1], docsVersions)
		}
	}
	s.run(t, call{user: admin, env: docsEnv, args: []string{"docs", "no-such-page"}, want: 3, code: "docs_page_not_found"})
	mustContain(t, "labctl docs reference/licences", s.run(t, call{user: admin, env: docsEnv, args: []string{"docs", "reference/licences"}}).stdout,
		"AGPL-3.0", "MYLAB_SOURCE_URL")

	// The refusal: the worker binaries take a join token or a session, which
	// an anonymous caller hasn't.
	s.api(t, apiCall{method: http.MethodGet, path: "/api/v1/worker/downloads/linux/" + arch + "/sha256", want: http.StatusUnauthorized, code: "unauthenticated"})
}

// imageDocsVersions returns the docs of the earlier releases that the image
// under test carries (REL-04): each one's directory in /usr/share/mylab/docs,
// its slug X.Y, and its VERSION, newest first, as the master lists them.
func (s *suite) imageDocsVersions(t *testing.T) [][2]string {
	t.Helper()
	out, err := runDocker(t, "run", "--rm", "--network", "none", "--entrypoint", "sh", s.cfg.image, "-c",
		`for f in /usr/share/mylab/docs/*/VERSION; do [ -f "$f" ] && echo "$(basename "$(dirname "$f")") $(cat "$f")"; done; true`)
	if err != nil {
		t.Fatalf("the docs in %s: %v", s.cfg.image, err)
	}
	var carried [][2]string
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Fatalf("the docs in %s: %q", s.cfg.image, line)
		}
		carried = append(carried, [2]string{f[0], f[1]})
	}
	// line returns a slug's major and minor versions.
	line := func(slug string) (int, int) {
		x, y, _ := strings.Cut(slug, ".")
		major, err1 := strconv.Atoi(x)
		minor, err2 := strconv.Atoi(y)
		if err1 != nil || err2 != nil {
			t.Fatalf("the docs in %s have the directory %q, which isn't X.Y", s.cfg.image, slug)
		}
		return major, minor
	}
	slices.SortFunc(carried, func(a, b [2]string) int {
		ax, ay := line(a[0])
		bx, by := line(b[0])
		return cmp.Or(cmp.Compare(bx, ax), cmp.Compare(by, ay))
	})
	return carried
}

// imageFile returns a file of the image under test.
func (s *suite) imageFile(t *testing.T, path string) string {
	t.Helper()
	out, err := runDocker(t, "run", "--rm", "--network", "none", "--entrypoint", "cat", s.cfg.image, path)
	if err != nil {
		t.Fatalf("docker run %s cat %s: %v", s.cfg.image, path, err)
	}
	return out
}

var setupTokenRE = regexp.MustCompile(`setup token (mlb_\S+)$`)

// setupToken returns the setup token from the master's log, where
// production mode shows it.
func (s *suite) setupToken(t *testing.T) string {
	t.Helper()
	token := ""
	for line := range strings.SplitSeq(s.masterLog(t), "\n") {
		var l struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &l) != nil || l.Level != "WARN" {
			continue
		}
		if m := setupTokenRE.FindStringSubmatch(l.Msg); m != nil {
			token = m[1]
		}
	}
	if token == "" {
		t.Fatal("the master's log shows no setup token")
	}
	return token
}

// signIn signs u in with a password, as the web UI does, and returns the
// session's token.
func (s *suite) signIn(t *testing.T, u *user, password string) string {
	t.Helper()
	o := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/password",
		body: map[string]string{"email": u.Email, "password": password}, want: http.StatusOK}).obj(t)
	mustEqual(t, "the signed-in user", o.str("user.email"), u.Email)
	s.secret(u.Name+"'s session from a password sign-in", o.str("token"))
	return o.str("token")
}

// areaSetup: the admin's setup, sign-in, labctl's device login, approved
// and denied, its contexts, and logout.
func areaSetup(t *testing.T, s *suite) {
	admin := s.user(t, "admin")

	mustEqual(t, "setup is open", s.get(t, nil, "/api/v1/setup").str("open"), "true")
	token := s.setupToken(t)
	s.secret("the setup token", token)
	password := newSecret(t)
	s.secret("the admin's first password", password)
	s.st.Values["admin password"] = password
	setup := map[string]string{"setup_token": token, "email": admin.Email, "display_name": "E2E Admin", "password": password}
	o := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/setup/admin", body: setup, want: http.StatusCreated}).obj(t)
	admin.ID = o.str("id")
	mustEqual(t, "the admin's email", o.str("email"), admin.Email)
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/setup/admin", body: setup, want: http.StatusConflict, code: "setup_closed"})
	mustEqual(t, "setup is closed", s.get(t, nil, "/api/v1/setup").str("open"), "false")

	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/password",
		body: map[string]string{"email": admin.Email, "password": "not " + password}, want: http.StatusUnauthorized, code: "invalid_credentials"})
	admin.Token = s.signIn(t, admin, password)

	// labctl logs in, approved in the "web UI".
	s.login(t, admin)
	status := s.labObj(t, admin, "auth", "status")
	mustEqual(t, "auth status: the context", status.str("context"), masterHost)
	mustEqual(t, "auth status: the user", status.str("user.email"), admin.Email)
	mustEqual(t, "auth status: an admin", status.str("permissions.is_admin"), "true")
	platform := status.strs("permissions.platform")
	for _, p := range []string{"projects.create", "users.manage", "roles.manage", "platform_variables.manage"} {
		if !slices.Contains(platform, p) {
			t.Fatalf("auth status: the admin's platform permissions %v lack %s", platform, p)
		}
	}
	if status.str("session.expires_at") == "" || status.str("session.client_name") != "labctl on client" {
		t.Fatalf("auth status: the session %v", status.get("session"))
	}

	// A login that the user denies stores nothing.
	config := s.sh(t, "client", "cat", admin.home()+"/.config/labctl/config.json")
	b := s.startLogin(t, admin, 3, "", "--context", "denied")
	code := b.waitLine(t, time.Minute, codeLine)[1]
	s.api(t, apiCall{user: admin, method: http.MethodPost, path: "/api/v1/auth/device-logins/deny",
		body: map[string]string{"user_code": code}, want: http.StatusNoContent})
	res := b.wait(t, time.Minute)
	mustContain(t, "the denied login", res.stderr, "the login was denied. Nothing was stored")
	mustEqual(t, "labctl's config after the denied login", s.sh(t, "client", "cat", admin.home()+"/.config/labctl/config.json"), config)

	// Contexts.
	s.login(t, admin, "--context", "second")
	contexts := s.labObj(t, admin, "context", "list").items()
	mustEqual(t, "the contexts", strings.Join(names(contexts, "name"), " "), masterHost+" second")
	mustEqual(t, "the current context", find(contexts, "current", "true").str("name"), "second")
	mustEqual(t, "context use", s.lab(t, admin, "context", "use", masterHost), "The current context is "+masterHost+".\n")
	s.labExit(t, admin, 3, "context", "delete", "second") // logged in: log out first
	mustEqual(t, "logout --context second", s.lab(t, admin, "logout", "--context", "second"), "Logged out of "+masterURL+".\n")
	mustEqual(t, "context delete", s.lab(t, admin, "context", "delete", "second"), "Context deleted.\n")
	contexts = s.labObj(t, admin, "context", "list").items()
	mustEqual(t, "the contexts after the delete", strings.Join(names(contexts, "name"), " "), masterHost)

	// Logged out, every command says to log in.
	mustEqual(t, "logout", s.lab(t, admin, "logout"), "Logged out of "+masterURL+".\n")
	for _, args := range [][]string{{"auth", "status"}, {"project", "list"}, {"user", "list"}} {
		res := s.labExit(t, admin, 3, args...)
		mustContain(t, "labctl "+strings.Join(args, " ")+" when logged out", res.stderr, "run labctl login "+masterURL)
	}
	s.login(t, admin)
}

// areaAccount: the user's own account, password and sessions.
func areaAccount(t *testing.T, s *suite) {
	admin := s.user(t, "admin")

	me := s.labObj(t, admin, "account", "get")
	mustEqual(t, "account get", me.str("email"), admin.Email)
	mustEqual(t, "account get: a password", me.str("has_password"), "true")
	me = s.labObj(t, admin, "account", "update", "--display-name", "E2E Admin Renamed")
	mustEqual(t, "account update", me.str("display_name"), "E2E Admin Renamed")
	mustEqual(t, "account get after the update", s.labObj(t, admin, "account", "get").str("display_name"), "E2E Admin Renamed")

	// Sessions: labctl's own, and another context's, which revoking ends.
	s.login(t, admin, "--context", "other")
	s.lab(t, admin, "context", "use", masterHost)
	sessions := s.labObj(t, admin, "session", "list").items()
	var other obj
	n := 0
	for _, it := range sessions {
		if it.str("client_name") == "labctl on client" {
			n++
			if it.str("current") != "true" {
				other = it
			}
		}
	}
	mustEqual(t, "labctl's sessions in session list", n, 2)
	if other == nil {
		t.Fatal("session list doesn't show the other context's session")
	}
	mustEqual(t, "session revoke", s.lab(t, admin, "session", "revoke", other.str("id")), "Session revoked.\n")
	res := s.labExit(t, admin, 3, "project", "list", "--context", "other")
	mustContain(t, "the revoked session's next command", res.stderr, "your session has ended, or was revoked")
	s.labRefused(t, admin, "session_not_found", "session", "revoke", other.str("id"))
	s.lab(t, admin, "logout", "--context", "other")
	s.lab(t, admin, "context", "delete", "other")

	// A new password: the old one is refused, the new one works, and the
	// user's other sessions end, labctl's among them.
	old := s.st.Values["admin password"]
	next := newSecret(t)
	s.secret("the admin's second password", next)
	s.api(t, apiCall{user: admin, method: http.MethodPut, path: "/api/v1/me/password",
		body: map[string]string{"current_password": "not " + old, "new_password": next}, want: http.StatusUnauthorized, code: "invalid_credentials"})
	s.api(t, apiCall{user: admin, method: http.MethodPut, path: "/api/v1/me/password",
		body: map[string]string{"current_password": old, "new_password": next}, want: http.StatusNoContent})
	s.st.Values["admin password"] = next
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/password",
		body: map[string]string{"email": admin.Email, "password": old}, want: http.StatusUnauthorized, code: "invalid_credentials"})
	admin.Token = s.signIn(t, admin, next)
	res = s.labExit(t, admin, 3, "account", "get")
	mustContain(t, "labctl after the password change", res.stderr, "your session has ended, or was revoked")
	s.login(t, admin)
	mustEqual(t, "account get after logging in again", s.labObj(t, admin, "account", "get").str("email"), admin.Email)
}
