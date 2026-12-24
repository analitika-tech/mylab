// Package buildinfo reports the version, commit and build time that the build
// stamped into the binary, and compares versions by SemVer rules.
//
// The values are stamped with the linker. The Makefile does it for every
// build:
//
//	go build -ldflags "\
//	  -X github.com/analitika-tech/myLab/internal/platform/buildinfo.version=1.2.3 \
//	  -X github.com/analitika-tech/myLab/internal/platform/buildinfo.commit=<sha> \
//	  -X github.com/analitika-tech/myLab/internal/platform/buildinfo.builtAt=<RFC 3339 time>"
//
// A binary built without them, for example by go run, reports DevVersion.
package buildinfo

import (
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
)

// DevVersion is the version of a binary that the build didn't stamp, or that
// was built without git's history. build/version.sh computes the others from
// the commit's release tags, and prints this one when it can't.
const DevVersion = "0.0.0-dev"

// Repository is where myLab's source is published: GitHub's mirror of the
// forge that it's developed on. Info.Source links into it.
const Repository = "https://github.com/analitika-tech/myLab"

// devBuild matches the versions that build/version.sh gives a commit after
// a release tag, X.Y.Z-dev.N and X.Y.Z-pre.dev.N: no tag names them.
var devBuild = regexp.MustCompile(`[-.]dev\.(0|[1-9][0-9]*)$`)

// Stamped by the linker with -X, so they must stay string variables
// initialized to constants. Renaming them breaks the Makefile's ldflags;
// TestLinkerStamping catches that.
var (
	version = DevVersion
	commit  = "unknown"
	builtAt = "unknown"
)

// Info is the build information of the running binary.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"built_at"`
}

// Get returns the build information of the running binary.
func Get() Info {
	return Info{Version: version, Commit: commit, BuiltAt: builtAt}
}

// Source returns the URL of the build's source in Repository, which
// AGPL-3.0 asks a master to offer its users (REL-09): the tree of its
// release tag, vX.Y.Z or vX.Y.Z-pre, when the version is a tag's; the tree
// of its commit for any other build, such as a commit after a tag or one
// with uncommitted changes, the nearest there is; and the repository
// itself when the build doesn't know its commit.
func (i Info) Source() string {
	// A tag's version, as build/version.sh prints it: SemVer without the
	// tag's v or build metadata.
	v := i.Version
	if v != DevVersion && !strings.HasPrefix(v, "v") && !strings.ContainsAny(v, "+") &&
		!strings.HasSuffix(v, ".dirty") && !devBuild.MatchString(v) {
		if _, err := parseSemver(v); err == nil {
			return Repository + "/tree/v" + v
		}
	}
	if isHex(i.Commit) {
		return Repository + "/tree/" + i.Commit
	}
	return Repository
}

// isHex reports whether s is a commit's name: hexadecimal digits, at least
// seven of them, as git abbreviates.
func isHex(s string) bool {
	if len(s) < 7 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// WriteTo writes the information as "key: value" lines, which is what each
// binary's version subcommand prints.
func (i Info) WriteTo(w io.Writer) (int64, error) {
	n, err := fmt.Fprintf(w, "version: %s\ncommit: %s\nbuilt_at: %s\n", i.Version, i.Commit, i.BuiltAt)
	return int64(n), err
}

// LogValue implements [slog.LogValuer]: the information logs as a group with
// the keys version, commit and built_at.
func (i Info) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("version", i.Version),
		slog.String("commit", i.Commit),
		slog.String("built_at", i.BuiltAt),
	)
}
