// Package clibin is the labctl binaries that the master serves (P27,
// REL-03): those of its own version, for each platform, which its image
// carries in MYLAB_CLI_BINARIES_DIR, as make cli-binaries lays them out:
// VERSION, SHA256SUMS, and <os>/<arch>/labctl, or labctl.exe for Windows.
//
// The master checks them once, at startup, each against SHA256SUMS. Unlike
// the worker's two (package workerbin), it doesn't keep the six in memory,
// and serves them from disk. In its image, they can't change after the
// check: only root can write to them, and the master isn't root.
package clibin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/workerbin"
)

// Platform is an OS and an architecture, as Go names them.
type Platform struct {
	OS, Arch string
}

func (p Platform) String() string { return p.OS + "/" + p.Arch }

// BinaryName is the name of the platform's binary: labctl, or labctl.exe for
// Windows.
func (p Platform) BinaryName() string {
	if p.OS == "windows" {
		return "labctl.exe"
	}
	return "labctl"
}

// Platforms are the platforms that the master serves labctl for.
var Platforms = []Platform{
	{"darwin", "amd64"}, {"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"},
}

// The errors of a download.
var (
	// ErrPlatformUnsupported is a platform that the master serves no labctl
	// for. Its message lists those that it does.
	ErrPlatformUnsupported = apperr.New(apperr.NotFound, "platform_unsupported", "the master serves labctl for "+platformList()+" only")
	// ErrUnavailable is a download while the master has no labctl binaries
	// that it trusts.
	ErrUnavailable = apperr.New(apperr.Unavailable, "cli_binaries_unavailable",
		"the master has no labctl binaries that it can serve: its log says why")
)

// platformList returns the platforms as a sentence lists them.
func platformList() string {
	names := make([]string, len(Platforms))
	for i, p := range Platforms {
		names[i] = p.String()
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// binary is a binary that was checked: where it is, and its SHA-256, in hex.
type binary struct {
	path, sha256 string
}

// File is an open binary, whose reader closes it.
type File struct {
	*os.File
	// Name is the name that the binary is downloaded as, Size its length in
	// bytes, and SHA256 its SHA-256, in hex.
	Name   string
	Size   int64
	SHA256 string
}

// Service serves the labctl binaries. It's safe for concurrent use: it
// changes nothing after New.
type Service struct {
	version  string
	binaries map[Platform]binary
	log      *slog.Logger
	// dir, in development, is checked again for each download, so that the
	// lab serves what make cli-binaries built last.
	dir string
}

// New checks the binaries in dir: every platform's against SHA256SUMS, and
// VERSION against the master's version. In production, a problem is logged
// as an error, and every download is ErrUnavailable. It doesn't make the
// master unready, as a problem with the worker's binaries does: servers
// depend on the worker, and nothing that runs depends on these. In
// development, it's a warning, and the service serves what it found, with
// the checksums of what it read.
func New(dir, masterVersion string, development bool, log *slog.Logger) *Service {
	s, problems := check(dir)
	s.log = log
	if s.version != "" && s.version != masterVersion {
		problems = append(problems, fmt.Errorf("VERSION is %s, not the master's version, %s", s.version, masterVersion))
	}
	if development {
		s.dir = dir
	}
	if len(problems) == 0 {
		log.Info("labctl binaries ready", "dir", dir, "version", s.version)
		return s
	}
	err := fmt.Errorf("clibin: the labctl binaries in %s: %w", dir, errors.Join(problems...))
	if development {
		log.Warn("the labctl binaries have problems, which development mode allows", "error", err.Error())
		return s
	}
	log.Error("the labctl binaries can't be served: their downloads answer 503 cli_binaries_unavailable", "error", err.Error())
	return &Service{log: log}
}

// check reads dir. It returns what it found, with the problems.
func check(dir string) (*Service, []error) {
	s := &Service{binaries: map[Platform]binary{}}
	var problems []error
	if b, err := os.ReadFile(filepath.Join(dir, "VERSION")); err != nil { //nolint:gosec // G304: MYLAB_CLI_BINARIES_DIR's.
		problems = append(problems, err)
	} else {
		s.version = strings.TrimSpace(string(b))
	}
	sums, err := workerbin.ReadSums(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		problems = append(problems, err)
	}
	for _, p := range Platforms {
		rel := p.String() + "/" + p.BinaryName()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		f, err := open(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		got, err := sum(f)
		_ = f.Close()
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if want, ok := sums[rel]; sums != nil && !ok {
			problems = append(problems, fmt.Errorf("SHA256SUMS doesn't list %s", rel))
		} else if ok && want != got {
			problems = append(problems, fmt.Errorf("%s doesn't match its checksum in SHA256SUMS", rel))
		}
		s.binaries[p] = binary{path: path, sha256: got}
	}
	return s, problems
}

// open opens a binary, which must be a regular file.
func open(path string) (*os.File, error) {
	f, err := os.Open(path) //nolint:gosec // G304: MYLAB_CLI_BINARIES_DIR's.
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s isn't a regular file", path)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// sum returns the SHA-256 of what r reads, in hex, without holding it in
// memory.
func sum(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Version returns the binaries' version, from VERSION: "" when they can't be
// served.
func (s *Service) Version() string { return s.version }

// SHA256 returns the SHA-256 of the platform's binary, in hex, and the name
// that it's downloaded as. Its errors are Open's.
func (s *Service) SHA256(goos, arch string) (hexSum, name string, err error) {
	b, p, err := s.find(goos, arch)
	return b.sha256, p.BinaryName(), err
}

// Open opens the binary of the platform: ErrPlatformUnsupported for a
// platform that the master serves no labctl for, and ErrUnavailable while the
// binaries can't be served, or the platform's is missing. In development, it
// checks the binary again.
func (s *Service) Open(goos, arch string) (*File, error) {
	b, p, err := s.find(goos, arch)
	if err != nil {
		return nil, err
	}
	f, err := open(b.path)
	if err != nil {
		s.log.Error("can't open a labctl binary", "platform", p.String(), "error", err.Error())
		return nil, ErrUnavailable
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("clibin: %w", err)
	}
	return &File{File: f, Name: p.BinaryName(), Size: fi.Size(), SHA256: b.sha256}, nil
}

// find returns the platform's binary.
func (s *Service) find(goos, arch string) (binary, Platform, error) {
	p := Platform{OS: goos, Arch: arch}
	if !slices.Contains(Platforms, p) {
		return binary{}, p, ErrPlatformUnsupported
	}
	binaries := s.binaries
	if s.dir != "" {
		fresh, _ := check(s.dir)
		binaries = fresh.binaries
	}
	b, ok := binaries[p]
	if !ok {
		return binary{}, p, ErrUnavailable
	}
	return b, p, nil
}
