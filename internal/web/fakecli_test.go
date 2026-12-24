package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
)

// fakeVersion is the version of the fake master, and of its labctl, and
// fakeCommit, fakeBuiltAt and fakeSource its build's.
const (
	fakeVersion = "1.4.0"
	fakeCommit  = "dad3eb8c0ffee1234567890abcdef0123456789a"
	fakeBuiltAt = "2026-12-10T09:30:00Z"
	fakeSource  = "https://github.com/analitika-tech/mylab/tree/v1.4.0"
)

// fakePlatforms are the platforms of the fake master's labctl.
var fakePlatforms = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}

// fakeCLISum returns the SHA-256 of the fake master's labctl for the platform.
func fakeCLISum(platform string) string {
	sum := sha256.Sum256([]byte("labctl for " + platform))
	return hex.EncodeToString(sum[:])
}

// serveCLIChecksum answers GET /cli/downloads/{os}/{arch}/sha256 as the API
// does, without a credential.
func (f *fakeAPI) serveCLIChecksum(w http.ResponseWriter, rest string) {
	platform, ok := strings.CutSuffix(rest, "/sha256")
	switch {
	case !ok || !slices.Contains(fakePlatforms, platform):
		writeProblem(w, http.StatusNotFound, "platform_unsupported", "the master serves labctl for "+strings.Join(fakePlatforms, ", ")+" only")
	case f.noCLI:
		writeProblem(w, http.StatusServiceUnavailable, "cli_binaries_unavailable", "the master has no labctl binaries that it can serve: its log says why")
	case f.cliCode == "rate_limited":
		w.Header().Set("Retry-After", "42")
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
	default:
		name := "labctl"
		if strings.HasPrefix(platform, "windows/") {
			name = "labctl.exe"
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(fakeCLISum(platform) + "  " + name + "\n")) //nolint:gosec // G705: plain text, of a platform from the list.
	}
}
