package buildinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// versionRepo is a temporary directory with build/version.sh in it, and
// build/base-version, 0.1.0, which is a git repository once init has run.
type versionRepo struct {
	t   *testing.T
	dir string
}

func newVersionRepo(t *testing.T, dir string) *versionRepo {
	t.Helper()
	for _, cmd := range []string{"git", "bash"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skipf("%s not found: %v", cmd, err)
		}
	}
	script, err := os.ReadFile("../../../build/version.sh")
	if err != nil {
		t.Fatal(err)
	}
	r := &versionRepo{t: t, dir: dir}
	if err := os.MkdirAll(filepath.Join(dir, "build"), 0o750); err != nil {
		t.Fatal(err)
	}
	r.write("build/version.sh", string(script))
	r.write("build/base-version", "0.1.0\n")
	return r
}

func (r *versionRepo) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil { //nolint:gosec // G703: in the test's temporary directory.
		r.t.Fatal(err)
	}
}

// run runs a command in the repository, with none of the user's git
// configuration or environment, and returns its output.
func (r *versionRepo) run(name string, args ...string) string {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), name, args...) //nolint:gosec // G204: the test's own commands.
	cmd.Dir = r.dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + r.dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func (r *versionRepo) init() {
	r.t.Helper()
	r.run("git", "init", "--quiet", "--initial-branch=main")
	r.run("git", "add", ".")
}

func (r *versionRepo) commit(n int) {
	r.t.Helper()
	for range n {
		r.run("git", "commit", "--quiet", "--allow-empty", "--message=change")
	}
}

// fails checks that the script fails, with an error that says want.
func (r *versionRepo) fails(when, want string) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "bash", "build/version.sh")
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), want) {
		r.t.Errorf("%s: the script printed %q, %v; want a failure that says %q", when, out, err, want)
	}
}

// want checks the version that the script prints.
func (r *versionRepo) want(when, want string) {
	r.t.Helper()
	if got := r.run("bash", "build/version.sh"); got != want {
		r.t.Errorf("%s: the version is %q, want %q", when, got, want)
	}
}

// wantDirty checks the version with an uncommitted change, staged or not,
// and takes the change back. An untracked file isn't one.
func (r *versionRepo) wantDirty(when, want string) {
	r.t.Helper()
	r.write("file", "changed")
	r.want(when+", with a change", want)
	r.run("git", "add", "file")
	r.want(when+", with a staged change", want)
	r.run("git", "reset", "--quiet", "--hard")
}

// The versions of a history, from its first commit to the patch after its
// first release (REL-02).
func TestVersionScript(t *testing.T) {
	r := newVersionRepo(t, t.TempDir())
	r.write("file", "content")
	r.init()
	r.commit(3)
	r.want("without a tag", "0.1.0-dev.3")
	r.wantDirty("without a tag", "0.1.0-dev.3.dirty")
	r.write("untracked", "")
	r.want("with an untracked file", "0.1.0-dev.3")

	// Tags that aren't a release's.
	for _, tag := range []string{"nightly", "v1", "v1.2", "1.2.3", "v1.2.3.4", "v01.2.3", "v1.2.3-01", "v1.2.3+build", "v1x2x3", "web/v9.0.0"} {
		r.run("git", "tag", tag)
	}
	r.want("with other tags", "0.1.0-dev.3")
	r.commit(1)
	r.want("after other tags", "0.1.0-dev.4")

	r.run("git", "tag", "--annotate", "--message=rc", "v0.1.0-rc.1")
	r.want("at a pre-release", "0.1.0-rc.1")
	r.wantDirty("at a pre-release", "0.1.0-rc.1.dirty")
	r.commit(3)
	r.want("after a pre-release", "0.1.0-rc.1.dev.3")
	r.wantDirty("after a pre-release", "0.1.0-rc.1.dev.3.dirty")

	// Numbers order as numbers, and a release after its pre-releases, also
	// on one commit.
	r.run("git", "tag", "v0.1.0-rc.2")
	r.run("git", "tag", "v0.1.0-rc.10")
	r.want("at two pre-releases", "0.1.0-rc.10")
	r.run("git", "tag", "v0.1.0")
	r.want("at a release", "0.1.0")
	r.wantDirty("at a release", "0.1.1-dev.0.dirty")
	r.commit(5)
	r.want("after a release", "0.1.1-dev.5")
	r.wantDirty("after a release", "0.1.1-dev.5.dirty")

	// A patch of an older release doesn't take the versions back.
	r.run("git", "tag", "v0.9.9")
	r.commit(1)
	r.run("git", "tag", "v0.1.1")
	r.want("at a patch of an older release", "0.1.1")
	r.commit(1)
	r.want("after a patch of an older release", "0.9.10-dev.2")

	// A tag of a commit that isn't in the history.
	r.run("git", "switch", "--quiet", "--create", "other")
	r.commit(1)
	r.run("git", "tag", "v2.0.0")
	r.run("git", "switch", "--quiet", "main")
	r.want("with a release on another branch", "0.9.10-dev.2")
}

// A history without a release tag counts from build/base-version: the
// repository on GitHub, whose history has none of the release tags before
// it. Once a release tag is in the history, the base no longer counts.
func TestVersionScriptBase(t *testing.T) {
	r := newVersionRepo(t, t.TempDir())
	r.write("build/base-version", "0.8.0\n")
	r.write("file", "content")
	r.init()
	r.commit(2)
	r.want("from the base 0.8.0", "0.8.0-dev.2")
	r.wantDirty("from the base 0.8.0", "0.8.0-dev.2.dirty")
	r.run("git", "tag", "v0.8.0-rc.1")
	r.commit(1)
	r.want("after a release tag", "0.8.0-rc.1.dev.1")
	r.run("git", "tag", "v0.9.0")
	r.commit(1)
	r.want("after a stable release", "0.9.1-dev.1")

	for _, base := range []string{"", "0.8", "v0.8.0", "0.8.0-rc.1", "08.0.0", "0.8.0.1"} {
		r := newVersionRepo(t, t.TempDir())
		r.write("build/base-version", base)
		r.init()
		r.commit(1)
		r.fails("with the base "+base, "build/base-version must hold a version, X.Y.Z")
	}
	r = newVersionRepo(t, t.TempDir())
	r.init()
	r.commit(1)
	r.run("git", "rm", "--quiet", "build/base-version")
	r.run("git", "commit", "--quiet", "--message=no base")
	r.fails("without a base", "it's missing or empty")
}

// The repository's base is a stable version, and its builds sort after
// every worker version that the protocol's since tags name from the history
// before the repository on GitHub, the newest of which is 0.7.0-rc.1.dev.16.
func TestBaseVersion(t *testing.T) {
	b, err := os.ReadFile("../../../build/base-version")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSpace(string(b))
	if v, err := parseSemver(base); err != nil || v.pre != nil {
		t.Fatalf("build/base-version is %q, want a stable version, X.Y.Z: %v", base, err)
	}
	for _, older := range []string{"0.7.0-rc.1.dev.16", "0.7.0"} {
		if newer, err := AtLeast(base+"-dev.1", older); err != nil || !newer {
			t.Errorf("%s-dev.1 doesn't sort after %s: %v", base, older, err)
		}
	}
}

// Without the history that the version is computed from, it's DevVersion.
func TestVersionScriptWithoutHistory(t *testing.T) {
	outer := newVersionRepo(t, t.TempDir())
	outer.want("without a repository", DevVersion)
	outer.run("git", "init", "--quiet", "--initial-branch=main")
	outer.want("without a commit", DevVersion)
	outer.init()
	outer.commit(2)
	outer.want("with a commit", "0.1.0-dev.2")

	// A source tarball, unpacked in another project's repository.
	newVersionRepo(t, filepath.Join(outer.dir, "vendored")).want("inside another repository", DevVersion)

	// A shallow clone can't count the commits, but has its commit's tag.
	shallow := &versionRepo{t: t, dir: filepath.Join(t.TempDir(), "clone")}
	outer.run("git", "clone", "--quiet", "--depth=1", "file://"+outer.dir, shallow.dir)
	shallow.want("in a shallow clone", DevVersion)
	shallow.run("git", "tag", "v0.1.0")
	shallow.want("in a shallow clone of a release", "0.1.0")
}
