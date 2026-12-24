// Package workerbin is the worker binaries that the master serves (P13,
// WRK-05): those of its own version, which its image carries in
// MYLAB_WORKER_BINARIES_DIR, as make worker-binaries lays them out: VERSION,
// SHA256SUMS, and <os>/<arch>/mylab-worker. The master reads them once, at
// startup, and checks each against SHA256SUMS; it serves the bytes that it
// checked, from memory, so that a download always matches its checksum.
package workerbin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// BinaryName is the worker binary's file name.
const BinaryName = "mylab-worker"

// maxBinary bounds a binary that the master reads into memory.
const maxBinary = 256 << 20

// Platform is an OS and an architecture, as Go names them.
type Platform struct {
	OS, Arch string
}

func (p Platform) String() string { return p.OS + "/" + p.Arch }

// Platforms are the platforms that the master serves workers for.
var Platforms = []Platform{{"linux", "amd64"}, {"linux", "arm64"}}

// The errors of a download.
var (
	// ErrPlatformUnsupported is a platform that the master serves no
	// worker for.
	ErrPlatformUnsupported = apperr.New(apperr.NotFound, "platform_unsupported",
		"the master serves workers for linux/amd64 and linux/arm64 only")
	// ErrUnavailable is a download while the master has no worker
	// binaries that it trusts.
	ErrUnavailable = apperr.New(apperr.Unavailable, "worker_binaries_unavailable",
		"the master has no worker binaries that it can serve: its readiness check says why")
)

// Binary is a worker binary.
type Binary struct {
	Platform Platform
	Data     []byte
	// SHA256 is the binary's SHA-256, in hex.
	SHA256 string
}

// Service serves the worker binaries. It's safe for concurrent use: it
// changes nothing after New.
type Service struct {
	version  string
	binaries map[Platform]Binary
	// err is why the binaries can't be trusted, or nil.
	err error
	// dir, in development, is read again for each download, so that the
	// lab serves what make worker-binaries built last.
	dir string
}

// New reads the binaries in dir, and checks them: every platform's binary
// against SHA256SUMS, and VERSION against the master's version, whose
// workers the gateway accepts whatever the minimum worker version (REL-02).
// In production, a problem makes the service unavailable, and its readiness
// check fail; in development, it's logged as a warning, and the service
// serves what it found, with the checksums of what it read.
func New(dir, masterVersion string, development bool, log *slog.Logger) *Service {
	s, problems := load(dir)
	if s.version != "" && s.version != masterVersion {
		problems = append(problems, fmt.Errorf("VERSION is %s, not the master's version, %s", s.version, masterVersion))
	}
	if development {
		s.dir = dir
	}
	if len(problems) == 0 {
		log.Info("worker binaries ready", "dir", dir, "version", s.version)
		return s
	}
	err := fmt.Errorf("workerbin: the worker binaries in %s: %w", dir, errors.Join(problems...))
	if development {
		log.Warn("the worker binaries have problems, which development mode allows", "error", err.Error())
		return s
	}
	log.Error("the worker binaries can't be served", "error", err.Error())
	return &Service{err: err}
}

// load reads dir. It returns what it read, with the problems that it found.
func load(dir string) (*Service, []error) {
	s := &Service{binaries: map[Platform]Binary{}}
	var problems []error
	if b, err := os.ReadFile(filepath.Join(dir, "VERSION")); err != nil { //nolint:gosec // G304: MYLAB_WORKER_BINARIES_DIR's.
		problems = append(problems, err)
	} else {
		s.version = strings.TrimSpace(string(b))
	}
	sums, err := ReadSums(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		problems = append(problems, err)
	}
	for _, p := range Platforms {
		rel := p.OS + "/" + p.Arch + "/" + BinaryName
		data, err := readBinary(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if want, ok := sums[rel]; sums != nil && !ok {
			problems = append(problems, fmt.Errorf("SHA256SUMS doesn't list %s", rel))
		} else if ok && want != got {
			problems = append(problems, fmt.Errorf("%s doesn't match its checksum in SHA256SUMS", rel))
		}
		s.binaries[p] = Binary{Platform: p, Data: data, SHA256: got}
	}
	return s, problems
}

// ReadSums reads a SHA256SUMS file, "<hex>  <path>" lines, as make
// worker-binaries and make cli-binaries write it.
func ReadSums(path string) (map[string]string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: MYLAB_WORKER_BINARIES_DIR's.
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		sum, name, ok := strings.Cut(strings.TrimSpace(sc.Text()), "  ")
		if !ok || len(sum) != sha256.Size*2 {
			return nil, fmt.Errorf("%s: a line isn't \"<sha256>  <path>\"", path)
		}
		sums[strings.TrimPrefix(name, "*")] = strings.ToLower(sum)
	}
	return sums, nil
}

// readBinary reads a binary, of at most maxBinary bytes.
func readBinary(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxBinary {
		return nil, fmt.Errorf("%s isn't a regular file of at most 256 MiB", path)
	}
	return os.ReadFile(path) //nolint:gosec // G304: MYLAB_WORKER_BINARIES_DIR's.
}

// Check is the readiness check worker_binaries: it fails while the
// binaries can't be served.
func (s *Service) Check(context.Context) error {
	return s.err
}

// Version returns the binaries' version, from VERSION: "" when they can't
// be served.
func (s *Service) Version() string {
	return s.version
}

// Get returns the binary of the platform: ErrPlatformUnsupported for a
// platform that the master serves no worker for, and ErrUnavailable while
// the binaries can't be served, or the platform's is missing. In
// development, it reads the binary again.
func (s *Service) Get(os, arch string) (Binary, error) {
	p := Platform{OS: os, Arch: arch}
	if !slices.Contains(Platforms, p) {
		return Binary{}, ErrPlatformUnsupported
	}
	binaries := s.binaries
	if s.dir != "" {
		fresh, _ := load(s.dir)
		binaries = fresh.binaries
	}
	b, ok := binaries[p]
	if s.err != nil || !ok {
		return Binary{}, ErrUnavailable
	}
	return b, nil
}
