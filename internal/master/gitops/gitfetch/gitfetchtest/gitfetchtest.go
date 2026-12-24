// Package gitfetchtest serves git repositories for tests, with git itself,
// as a forge does: over smart HTTP, with git http-backend, and over SSH,
// with git upload-pack behind an sshtest server. Its tests skip when git
// isn't installed.
package gitfetchtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/cgi" //nolint:gosec // G504: Httpoxy is fixed since Go 1.6.3, and git http-backend serves tests alone.
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
)

// GitBinary returns git's path, or skips the test: the tests serve their
// repositories with git itself, as a forge does.
func GitBinary(t testing.TB) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git isn't installed")
	}
	return p
}

// Env isolates git from the user's and the system's configuration.
func Env() []string {
	return append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@lab.test",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@lab.test")
}

// Run runs git in dir, isolated from the user's configuration, fails t
// unless it exits 0, and returns its output, trimmed.
func Run(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), GitBinary(t), args...) //nolint:gosec // G204: a test runs git with its own arguments.
	cmd.Dir, cmd.Env = dir, Env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Repo is a repository that the tests fetch from, in root/name.git.
type Repo struct {
	// Root holds the bare repository, Dir, as infra.git, and Work its clone,
	// which Commit pushes from.
	Root, Dir, Work string
}

// NewRepo creates a bare repository whose main branch has the files, and
// lets it serve blobs by their IDs and filter when partial is true, as
// Forgejo does.
func NewRepo(t testing.TB, partial bool, files map[string]string) *Repo {
	t.Helper()
	root := t.TempDir()
	r := &Repo{Root: root, Dir: filepath.Join(root, "infra.git"), Work: filepath.Join(root, "work")}
	Run(t, root, "init", "--bare", "-b", "main", r.Dir)
	if partial {
		Run(t, r.Dir, "config", "uploadpack.allowFilter", "true")
		Run(t, r.Dir, "config", "uploadpack.allowAnySHA1InWant", "true")
	}
	Run(t, root, "clone", r.Dir, r.Work)
	r.Commit(t, "First commit\n\nWith a body.", files)
	return r
}

// Commit writes the files, a value "->target" as a symbolic link, commits
// them and pushes, and returns the commit's ID.
func (r *Repo) Commit(t testing.TB, message string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(r.Work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(p)
		if target, ok := strings.CutPrefix(content, "->"); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	Run(t, r.Work, "add", "-A")
	Run(t, r.Work, "commit", "-q", "-m", message)
	Run(t, r.Work, "push", "-q", "origin", "HEAD:main")
	return Run(t, r.Work, "rev-parse", "HEAD")
}

// HTTPServer serves the repository with git http-backend, asks for the
// credentials when user is set, and counts the requests.
type HTTPServer struct {
	*httptest.Server
	// Gets and Posts count the requests.
	Gets, Posts atomic.Int32
}

// ServeHTTP serves the repository with git http-backend, as a forge's smart
// HTTP does, asks for user and token as basic authentication when user is
// set, and counts the requests.
func ServeHTTP(t testing.TB, r *Repo, user, token string) *HTTPServer {
	t.Helper()
	backend := &cgi.Handler{
		Path: GitBinary(t),
		Args: []string{"http-backend"},
		Env:  append(Env(), "GIT_PROJECT_ROOT="+r.Root, "GIT_HTTP_EXPORT_ALL=1"),
	}
	s := &HTTPServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if user != "" {
			u, p, ok := req.BasicAuth()
			if !ok || u != user || p != token {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if req.Method == http.MethodPost {
			s.Posts.Add(1)
		} else {
			s.Gets.Add(1)
		}
		backend.ServeHTTP(w, req)
	}))
	t.Cleanup(s.Close)
	return s
}

// ServeSSH serves the repository's git-upload-pack over SSH, to the key.
func ServeSSH(t testing.TB, r *Repo, key ssh.PublicKey) *sshtest.Server {
	t.Helper()
	git := GitBinary(t)
	s := sshtest.Start(t)
	s.Authorize("git", key)
	s.HandleStream(func(e sshtest.Exec) (uint32, bool) {
		quoted, ok := strings.CutPrefix(e.Command, "git-upload-pack ")
		if !ok {
			return 127, true
		}
		path := strings.Trim(quoted, "'")
		cmd := exec.CommandContext(t.Context(), git, "upload-pack", filepath.Join(r.Root, filepath.FromSlash(path))) //nolint:gosec // G204: a test serves its own repository.
		cmd.Env, cmd.Stdout, cmd.Stderr = Env(), e.Stdout, e.Stderr
		// The channel's input ends only when the client closes it, which
		// Wait would wait for: git's input is copied apart.
		in, err := cmd.StdinPipe()
		if err != nil {
			return 127, true
		}
		go func() {
			_, _ = io.Copy(in, e.Stdin)
			_ = in.Close()
		}()
		if err := cmd.Run(); err != nil {
			return 128, true
		}
		return 0, true
	})
	return s
}

// NewSigner returns a new Ed25519 SSH key.
func NewSigner(t testing.TB) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}
