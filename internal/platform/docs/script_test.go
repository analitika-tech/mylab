package docs

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scriptRepo is a git repository in a temporary directory with
// build/docs-versions.sh in it (REL-04), whose commits change docs/site.
type scriptRepo struct {
	t   *testing.T
	dir string
}

func newScriptRepo(t *testing.T) *scriptRepo {
	t.Helper()
	for _, cmd := range []string{"git", "bash", "tar"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skipf("%s not found: %v", cmd, err)
		}
	}
	r := &scriptRepo{t: t, dir: filepath.Join(t.TempDir(), "repo")}
	r.copyScript(r.dir)
	r.write("README", "before the served docs\n")
	r.git("init", "--quiet", "--initial-branch=main")
	return r
}

// copyScript copies build/docs-versions.sh into dir/build.
func (r *scriptRepo) copyScript(dir string) {
	r.t.Helper()
	script, err := os.ReadFile("../../../build/docs-versions.sh")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "build"), 0o750); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build", "docs-versions.sh"), script, 0o600); err != nil { //nolint:gosec // G703: in the test's temporary directory.
		r.t.Fatal(err)
	}
}

func (r *scriptRepo) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil { //nolint:gosec // G703: in the test's temporary directory.
		r.t.Fatal(err)
	}
}

// command returns a command in dir, with none of the user's git
// configuration or environment.
func (r *scriptRepo) command(dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(r.t.Context(), name, args...) //nolint:gosec // G204: the test's own commands.
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + r.dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
	return cmd
}

func (r *scriptRepo) git(args ...string) {
	r.t.Helper()
	if out, err := r.command(r.dir, "git", args...).CombinedOutput(); err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// release commits docs/site as of the release, with its Go files, and
// tags the commit with tag, annotated or not.
func (r *scriptRepo) release(tag string, annotated bool) {
	r.t.Helper()
	r.write("docs/site/nav.yaml", "format: 1\ntitle: myLab\nsections:\n  - title: Start\n    pages:\n      - index.md\n")
	r.write("docs/site/index.md", "# myLab\n\nThe docs of "+tag+".\n")
	r.write("docs/site/embed.go", "package docssite\n")
	r.git("add", ".")
	r.git("commit", "--quiet", "--message="+tag)
	if annotated {
		r.git("tag", "--annotate", "--message="+tag, tag)
	} else {
		r.git("tag", tag)
	}
}

// run runs the script in dir for the version, into dir/out, and returns its
// exit code and its standard error.
func (r *scriptRepo) run(dir, version string) (int, string) {
	r.t.Helper()
	var stderr bytes.Buffer
	cmd := r.command(dir, "bash", "build/docs-versions.sh", version, "out")
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	err := cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode(), stderr.String()
	} else if err != nil {
		r.t.Fatal(err)
	}
	return 0, stderr.String()
}

// carried runs the script in the repository for the version, and returns
// what it wrote: each directory's name and VERSION, and the first line of
// its index.md that names a tag.
func (r *scriptRepo) carried(version string) []string {
	r.t.Helper()
	if code, stderr := r.run(r.dir, version); code != 0 {
		r.t.Fatalf("for %s, the script exited with %d:\n%s", version, code, stderr)
	}
	out := filepath.Join(r.dir, "out")
	entries, err := os.ReadDir(out)
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		version, err := os.ReadFile(filepath.Join(out, e.Name(), VersionFile)) //nolint:gosec // G304: the test's own output.
		if err != nil {
			r.t.Fatal(err)
		}
		index, err := os.ReadFile(filepath.Join(out, e.Name(), "index.md")) //nolint:gosec // G304: the test's own output.
		if err != nil {
			r.t.Fatal(err)
		}
		_, of, _ := strings.Cut(string(index), "The docs of ")
		of, _, _ = strings.Cut(of, ".\n")
		got = append(got, e.Name()+" "+strings.TrimSpace(string(version))+" "+of)
		if _, err := os.Stat(filepath.Join(out, e.Name(), "embed.go")); err == nil {
			r.t.Errorf("for %s, %s has the Go files", version, e.Name())
		}
	}
	return got
}

// make docs-versions (build/docs-versions.sh) takes the newest patch of
// each minor line older than the build's own, of the release tags merged
// into HEAD, without the pre-releases, and skips a tag without
// docs/site/nav.yaml. What it writes loads as the master loads it.
func TestDocsVersionsScript(t *testing.T) {
	r := newScriptRepo(t)
	r.git("add", ".")
	r.git("commit", "--quiet", "--message=start")
	r.git("tag", "v0.0.1")
	r.release("v0.1.0-rc.1", true)
	r.release("v0.1.0", false)
	r.release("v0.1.1", true)
	r.release("v0.2.0", false)
	// A patch on a branch that isn't merged: build/version.sh doesn't count
	// it, and neither does this.
	r.git("checkout", "--quiet", "-b", "side")
	r.release("v0.2.5", false)
	r.git("checkout", "--quiet", "main")
	r.release("v0.2.1-rc.1", true)
	r.release("v0.3.0-rc.1", true)
	r.git("tag", "nightly")
	r.git("tag", "v0.9")

	if got, want := r.carried("0.3.0-dev.4"), []string{"0.1 0.1.1 v0.1.1", "0.2 0.2.0 v0.2.0"}; !slices.Equal(got, want) {
		t.Errorf("for 0.3.0-dev.4: %q, want %q", got, want)
	}
	if _, stderr := r.run(r.dir, "0.3.0-dev.4"); !strings.Contains(stderr, "v0.0.1 has no docs/site/nav.yaml, from before the served docs: 0.0 isn't carried") {
		t.Errorf("the skipped tag isn't said:\n%s", stderr)
	}
	// What it writes loads with the master's checks, newest first.
	var log bytes.Buffer
	l := NewLibrary(slog.New(slog.NewJSONHandler(&log, nil)), testValues,
		append([]Source{FixtureSources("0.3.0-dev.4")[0]}, DirSources(slog.New(slog.NewJSONHandler(&log, nil)), filepath.Join(r.dir, "out"))...)...)
	defer func() { _ = l.Close() }()
	var versions []string
	for _, v := range l.Versions() {
		versions = append(versions, v.Slug+" "+v.Version)
	}
	if want := []string{"current 0.3.0-dev.4", "0.2 0.2.0", "0.1 0.1.1"}; !slices.Equal(versions, want) {
		t.Errorf("the library's versions = %q, want %q; log:\n%s", versions, want, log.String())
	}

	for _, tt := range []struct {
		version string
		want    []string
	}{
		{"0.3.0-rc.1.dev.2", []string{"0.1 0.1.1 v0.1.1", "0.2 0.2.0 v0.2.0"}},
		{"1.0.0", []string{"0.1 0.1.1 v0.1.1", "0.2 0.2.0 v0.2.0"}},
		{"0.2.1-dev.1.dirty", []string{"0.1 0.1.1 v0.1.1"}},
		{"0.2.0", []string{"0.1 0.1.1 v0.1.1"}},
		{"0.1.2", nil},
		{"0.0.0-dev", nil},
	} {
		if got := r.carried(tt.version); !slices.Equal(got, tt.want) {
			t.Errorf("for %s: %q, want %q", tt.version, got, tt.want)
		}
	}

	// It empties the directory first.
	r.write("out/0.9/VERSION", "0.9.0\n")
	if got := r.carried("0.2.0"); !slices.Equal(got, []string{"0.1 0.1.1 v0.1.1"}) {
		t.Errorf("over an earlier output: %q", got)
	}

	if code, stderr := r.run(r.dir, "latest"); code != 2 || !strings.Contains(stderr, "latest isn't a version") {
		t.Errorf("for latest: %d %s", code, stderr)
	}

	// A shallow clone has none of the tags' trees: it fails, unless there's
	// no earlier line to carry.
	shallow := filepath.Join(t.TempDir(), "shallow")
	if out, err := r.command(r.dir, "git", "clone", "--quiet", "--depth=1", "file://"+r.dir, shallow).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	if code, stderr := r.run(shallow, "0.3.0-dev.4"); code != 1 || !strings.Contains(stderr, "the clone is shallow") {
		t.Errorf("in a shallow clone: %d %s", code, stderr)
	}
	if code, stderr := r.run(shallow, "0.0.0-dev"); code != 0 {
		t.Errorf("in a shallow clone, for 0.0.0-dev: %d %s", code, stderr)
	}

	// Without git's history, as in a source tarball, it carries none.
	tarball := filepath.Join(t.TempDir(), "tarball")
	r.copyScript(tarball)
	if code, stderr := r.run(tarball, "0.3.0"); code != 0 || !strings.Contains(stderr, "no git history: no earlier docs") {
		t.Errorf("without git: %d %s", code, stderr)
	}
	if entries, err := os.ReadDir(filepath.Join(tarball, "out")); err != nil || len(entries) != 0 {
		t.Errorf("without git, it wrote %v: %v", entries, err)
	}
}
