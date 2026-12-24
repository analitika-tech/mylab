package buildinfo

import (
	"bytes"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGetUnstamped(t *testing.T) {
	want := Info{Version: DevVersion, Commit: "unknown", BuiltAt: "unknown"}
	if got := Get(); got != want {
		t.Errorf("Get() = %+v, want %+v", got, want)
	}
}

func TestWriteTo(t *testing.T) {
	var b strings.Builder
	info := Info{Version: "1.2.3", Commit: "0123abc", BuiltAt: "2026-01-02T03:04:05Z"}
	n, err := info.WriteTo(&b)
	if err != nil {
		t.Fatal(err)
	}
	want := "version: 1.2.3\ncommit: 0123abc\nbuilt_at: 2026-01-02T03:04:05Z\n"
	if b.String() != want {
		t.Errorf("WriteTo wrote %q, want %q", b.String(), want)
	}
	if n != int64(len(want)) {
		t.Errorf("WriteTo returned %d, want %d", n, len(want))
	}
}

func TestLogValue(t *testing.T) {
	var b bytes.Buffer
	info := Info{Version: "1.2.3", Commit: "0123abc", BuiltAt: "2026-01-02T03:04:05Z"}
	slog.New(slog.NewJSONHandler(&b, nil)).Info("starting", "build", info)
	want := `"build":{"version":"1.2.3","commit":"0123abc","built_at":"2026-01-02T03:04:05Z"}`
	if !strings.Contains(b.String(), want) {
		t.Errorf("logged %s, want it to contain %s", b.String(), want)
	}
}

// TestLinkerStamping builds a small program with the same -X flags as the
// Makefile and checks what it prints. The linker silently ignores -X for a
// variable that doesn't exist, so a rename would otherwise go unnoticed.
func TestLinkerStamping(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go command not found: %v", err)
	}

	pkg := reflect.TypeFor[Info]().PkgPath()
	ldflags := fmt.Sprintf("-X %[1]s.version=1.2.3-rc.1 -X %[1]s.commit=0123abc -X %[1]s.builtAt=2026-01-02T03:04:05Z", pkg)
	bin := filepath.Join(t.TempDir(), "stamp")
	// The test runs only the command lines it builds itself.
	build := exec.CommandContext(t.Context(), gocmd, "build", "-ldflags", ldflags, "-o", bin, "./testdata/stamp") //nolint:gosec // G204: see above
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	out, err := exec.CommandContext(t.Context(), bin).Output() //nolint:gosec // G204: see above
	if err != nil {
		t.Fatalf("running the stamped binary: %v", err)
	}
	want := "version: 1.2.3-rc.1\ncommit: 0123abc\nbuilt_at: 2026-01-02T03:04:05Z\n"
	if string(out) != want {
		t.Errorf("stamped binary printed %q, want %q", out, want)
	}
}

func TestSource(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		version, commit, want string
	}{
		{"1.0.0", sha, Repository + "/tree/v1.0.0"},
		{"1.0.0-rc.1", sha, Repository + "/tree/v1.0.0-rc.1"},
		{"0.7.0-rc.1", "unknown", Repository + "/tree/v0.7.0-rc.1"},
		// A commit after a tag, or with uncommitted changes: its commit.
		{"1.0.1-dev.5", sha, Repository + "/tree/" + sha},
		{"1.0.0-rc.1.dev.3", sha, Repository + "/tree/" + sha},
		{"0.1.0-dev.312", sha, Repository + "/tree/" + sha},
		{"1.0.0-rc.1.dirty", sha, Repository + "/tree/" + sha},
		{"1.0.1-dev.0.dirty", sha, Repository + "/tree/" + sha},
		// Not a tag's version: its commit, or the repository.
		{DevVersion, sha, Repository + "/tree/" + sha},
		{"v1.0.0", sha, Repository + "/tree/" + sha},
		{"1.0.0+build.1", sha, Repository + "/tree/" + sha},
		{"not a version", "0123abc", Repository + "/tree/0123abc"},
		{DevVersion, "unknown", Repository},
		{"1.0.1-dev.5", "", Repository},
		{"1.0.1-dev.5", "0123AB", Repository},
		{"1.0.1-dev.5", "../../x", Repository},
	} {
		if got := (Info{Version: tc.version, Commit: tc.commit}).Source(); got != tc.want {
			t.Errorf("Info{%q, %q}.Source() = %q, want %q", tc.version, tc.commit, got, tc.want)
		}
	}
}
