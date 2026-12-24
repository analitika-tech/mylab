// Package clibintest lays out labctl binaries for tests, as make
// cli-binaries does: VERSION, SHA256SUMS, and a fake binary for each
// platform.
package clibintest

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/clibin"
)

// Content returns the fake binary of the platform: a few bytes that name it.
func Content(p clibin.Platform) []byte { return []byte("labctl for " + p.String() + "\n") }

// Dir returns a new directory of labctl binaries of the version.
func Dir(tb testing.TB, version string) string {
	tb.Helper()
	dir := tb.TempDir()
	var sums strings.Builder
	for _, p := range clibin.Platforms {
		rel := p.String() + "/" + p.BinaryName()
		Write(tb, dir, rel, Content(p))
		sum := sha256.Sum256(Content(p))
		sums.WriteString(hex.EncodeToString(sum[:]) + "  " + rel + "\n")
	}
	Write(tb, dir, "SHA256SUMS", []byte(sums.String()))
	Write(tb, dir, "VERSION", []byte(version+"\n"))
	return dir
}

// Write writes the file, at the slash-separated path in dir.
func Write(tb testing.TB, dir, rel string, data []byte) {
	tb.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatal(err)
	}
}
