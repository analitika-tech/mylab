// Package workerbintest lays out worker binaries for tests, as make
// worker-binaries does: VERSION, SHA256SUMS, and a fake binary for each
// platform.
package workerbintest

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/workerbin"
)

// Dir returns a new directory of worker binaries of the version, each a
// few bytes that name its platform.
func Dir(tb testing.TB, version string) string {
	tb.Helper()
	dir := tb.TempDir()
	var sums strings.Builder
	for _, p := range workerbin.Platforms {
		rel := p.OS + "/" + p.Arch + "/" + workerbin.BinaryName
		data := []byte("a worker for " + p.String() + "\n")
		Write(tb, dir, rel, data)
		sum := sha256.Sum256(data)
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
