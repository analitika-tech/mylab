package clibin_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/clibin"
	"github.com/analitika-tech/mylab/internal/master/clibin/clibintest"
)

const version = "1.4.0"

func newService(t *testing.T, dir string, development bool) (*clibin.Service, string) {
	t.Helper()
	var logs bytes.Buffer
	s := clibin.New(dir, version, development, slog.New(slog.NewTextHandler(&logs, nil)))
	return s, logs.String()
}

func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != code {
		t.Errorf("%s = %v, want %s", what, err, code)
	}
}

// read returns the platform's binary, and checks that it matches its size and
// its checksum.
func read(t *testing.T, s *clibin.Service, p clibin.Platform) []byte {
	t.Helper()
	f, err := s.Open(p.OS, p.Arch)
	if err != nil {
		t.Fatalf("Open(%s): %v", p, err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	hexSum, name, err := s.SHA256(p.OS, p.Arch)
	if err != nil || f.SHA256 != hex.EncodeToString(sum[:]) || hexSum != f.SHA256 || f.Size != int64(len(b)) || f.Name != name || name != p.BinaryName() {
		t.Errorf("Open(%s) = %+v, and SHA256 %s %s, %v, for %d bytes", p, f, hexSum, name, err, len(b))
	}
	return b
}

// Good binaries are served, with their checksums, for the six platforms only,
// and the error of any other lists those.
func TestServe(t *testing.T) {
	s, logs := newService(t, clibintest.Dir(t, version), false)
	if s.Version() != version || !strings.Contains(logs, "level=INFO") {
		t.Errorf("the version is %q, and the log:\n%s", s.Version(), logs)
	}
	if len(clibin.Platforms) != 6 {
		t.Errorf("%d platforms, want 6", len(clibin.Platforms))
	}
	for _, p := range clibin.Platforms {
		if b := read(t, s, p); !bytes.Equal(b, clibintest.Content(p)) {
			t.Errorf("%s is %q", p, b)
		}
		if !strings.Contains(clibin.ErrPlatformUnsupported.Message, p.String()) {
			t.Errorf("the error doesn't list %s: %s", p, clibin.ErrPlatformUnsupported.Message)
		}
	}
	for _, p := range [][2]string{{"freebsd", "amd64"}, {"linux", "386"}, {"macos", "arm64"}, {"..", ".."}, {"", ""}} {
		_, err := s.Open(p[0], p[1])
		checkCode(t, p[0]+"/"+p[1], err, "platform_unsupported")
		_, _, err = s.SHA256(p[0], p[1])
		checkCode(t, "the checksum of "+p[0]+"/"+p[1], err, "platform_unsupported")
	}
}

// In production, any problem is an error in the log, and makes every download
// unavailable, with no version; in development, it's a warning.
func TestProblems(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"a missing directory": func(dir string) { _ = os.RemoveAll(dir) },
		"a tampered binary":   func(dir string) { clibintest.Write(t, dir, "darwin/arm64/labctl", []byte("tampered")) },
		"another version":     func(dir string) { clibintest.Write(t, dir, "VERSION", []byte("1.3.9\n")) },
		"no SHA256SUMS":       func(dir string) { _ = os.Remove(filepath.Join(dir, "SHA256SUMS")) },
		"a missing binary":    func(dir string) { _ = os.Remove(filepath.Join(dir, "windows/arm64/labctl.exe")) },
		"an unlisted binary": func(dir string) {
			clibintest.Write(t, dir, "SHA256SUMS", []byte(strings.Repeat("a", 64)+"  linux/amd64/labctl\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := clibintest.Dir(t, version)
			setup(dir)
			s, logs := newService(t, dir, false)
			_, err := s.Open("linux", "amd64")
			checkCode(t, "a download", err, "cli_binaries_unavailable")
			_, _, err = s.SHA256("linux", "amd64")
			checkCode(t, "a checksum", err, "cli_binaries_unavailable")
			_, err = s.Open("freebsd", "amd64")
			checkCode(t, "another platform", err, "platform_unsupported")
			if s.Version() != "" || !strings.Contains(logs, "level=ERROR") {
				t.Errorf("the version is %q, and the log:\n%s", s.Version(), logs)
			}
			if _, logs := newService(t, dir, true); !strings.Contains(logs, "level=WARN") || strings.Contains(logs, "level=ERROR") {
				t.Errorf("in development, the log:\n%s", logs)
			}
		})
	}
}

// In development, a download is of the binary that make cli-binaries built
// last, with its own checksum, whatever SHA256SUMS and VERSION say.
func TestRebuilt(t *testing.T) {
	dir := clibintest.Dir(t, "0.0.1-other")
	dev, _ := newService(t, dir, true)
	p := clibin.Platform{OS: "darwin", Arch: "arm64"}
	read(t, dev, p)
	clibintest.Write(t, dir, "darwin/arm64/labctl", []byte("rebuilt"))
	if b := read(t, dev, p); string(b) != "rebuilt" {
		t.Errorf("after a rebuild, the download is %q", b)
	}
	if err := os.Remove(filepath.Join(dir, "darwin/arm64/labctl")); err != nil {
		t.Fatal(err)
	}
	_, err := dev.Open(p.OS, p.Arch)
	checkCode(t, "a binary that's gone", err, "cli_binaries_unavailable")
}
