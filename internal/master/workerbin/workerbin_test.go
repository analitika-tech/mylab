package workerbin_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/workerbin"
	"github.com/analitika-tech/mylab/internal/master/workerbin/workerbintest"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
)

const version = "1.4.0"

func newService(t *testing.T, dir string, development bool) (*workerbin.Service, string) {
	t.Helper()
	var logs bytes.Buffer
	s := workerbin.New(dir, version, development, slog.New(slog.NewTextHandler(&logs, nil)))
	return s, logs.String()
}

func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != code {
		t.Errorf("%s = %v, want %s", what, err, code)
	}
}

// Good binaries are served, with their checksums, for the supported
// platforms only.
func TestServe(t *testing.T) {
	s, _ := newService(t, workerbintest.Dir(t, version), false)
	if err := s.Check(t.Context()); err != nil || s.Version() != version {
		t.Fatalf("Check = %v, version %q", err, s.Version())
	}
	for _, p := range workerbin.Platforms {
		b, err := s.Get(p.OS, p.Arch)
		sum := sha256.Sum256(b.Data)
		if err != nil || b.SHA256 != hex.EncodeToString(sum[:]) || !strings.Contains(string(b.Data), p.String()) {
			t.Errorf("Get(%s) = %+v, %v", p, b, err)
		}
	}
	for _, p := range [][2]string{{"windows", "amd64"}, {"linux", "386"}, {"darwin", "arm64"}, {"", ""}} {
		_, err := s.Get(p[0], p[1])
		checkCode(t, p[0]+"/"+p[1], err, "platform_unsupported")
	}
}

// In production, a missing directory, a binary that doesn't match its
// checksum, or another version fails the readiness check, and downloads
// are unavailable; in development, they're warnings.
func TestProblems(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"a missing directory": func(dir string) { _ = os.RemoveAll(dir) },
		"a tampered binary": func(dir string) {
			workerbintest.Write(t, dir, "linux/amd64/mylab-worker", []byte("tampered"))
		},
		"another version":  func(dir string) { workerbintest.Write(t, dir, "VERSION", []byte("1.3.9\n")) },
		"no SHA256SUMS":    func(dir string) { _ = os.Remove(filepath.Join(dir, "SHA256SUMS")) },
		"a missing binary": func(dir string) { _ = os.Remove(filepath.Join(dir, "linux/arm64/mylab-worker")) },
		"an unlisted binary": func(dir string) {
			workerbintest.Write(t, dir, "SHA256SUMS", []byte(strings.Repeat("a", 64)+"  linux/amd64/mylab-worker\n"))
		},
		"a bad SHA256SUMS line": func(dir string) { workerbintest.Write(t, dir, "SHA256SUMS", []byte("nonsense\n")) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := workerbintest.Dir(t, version)
			setup(dir)
			s, logs := newService(t, dir, false)
			if s.Check(t.Context()) == nil {
				t.Error("the readiness check passes")
			}
			_, err := s.Get("linux", "amd64")
			checkCode(t, "a download", err, "worker_binaries_unavailable")
			if !strings.Contains(logs, "level=ERROR") {
				t.Errorf("no error logged:\n%s", logs)
			}

			dev, logs := newService(t, dir, true)
			if err := dev.Check(t.Context()); err != nil {
				t.Errorf("in development, the check = %v", err)
			}
			if !strings.Contains(logs, "level=WARN") {
				t.Errorf("no warning logged in development:\n%s", logs)
			}
		})
	}
	// In development, the binaries that were read are served, with the
	// checksums of what was read.
	dir := workerbintest.Dir(t, version)
	workerbintest.Write(t, dir, "linux/amd64/mylab-worker", []byte("rebuilt"))
	dev, _ := newService(t, dir, true)
	b, err := dev.Get("linux", "amd64")
	sum := sha256.Sum256([]byte("rebuilt"))
	if err != nil || b.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("in development, Get = %+v, %v", b, err)
	}
}

// In development, a download reads the binary again, so that the lab
// serves what make worker-binaries built after the master started; in
// production, the master serves what it checked at startup.
func TestRebuilt(t *testing.T) {
	dir := workerbintest.Dir(t, version)
	dev, _ := newService(t, dir, true)
	prod, _ := newService(t, dir, false)
	workerbintest.Write(t, dir, "linux/arm64/mylab-worker", []byte("rebuilt"))
	if b, err := dev.Get("linux", "arm64"); err != nil || string(b.Data) != "rebuilt" {
		t.Errorf("in development, the download after a rebuild = %q, %v", b.Data, err)
	}
	if b, err := prod.Get("linux", "arm64"); err != nil || string(b.Data) != "a worker for linux/arm64\n" {
		t.Errorf("in production, the download after a change = %q, %v", b.Data, err)
	}
}

// A bundled version below gateway.MinWorkerVersion is served when it's the
// master's own, as the gateway accepts it: main's builds are older than the
// minimum once it's raised to the next release.
func TestBelowMinimum(t *testing.T) {
	const old = "0.0.9-dev.7"
	if ok, err := buildinfo.AtLeast(old, gateway.MinWorkerVersion); err != nil || ok {
		t.Fatalf("AtLeast(%q, %q) = %v, %v; want false", old, gateway.MinWorkerVersion, ok, err)
	}
	s := workerbin.New(workerbintest.Dir(t, old), old, false, slog.New(slog.DiscardHandler))
	if err := s.Check(t.Context()); err != nil {
		t.Errorf("the master's own version, below the minimum: Check = %v", err)
	}
}
