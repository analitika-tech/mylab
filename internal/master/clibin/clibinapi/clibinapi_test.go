package clibinapi_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/clibin"
	"github.com/analitika-tech/myLab/internal/master/clibin/clibinapi"
	"github.com/analitika-tech/myLab/internal/master/clibin/clibintest"
	"github.com/analitika-tech/myLab/internal/master/health"
	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
)

// master returns the URL of a master, with /readyz and /version, and the
// downloads of the binaries in dir, as a production master serves them.
func master(t *testing.T, dir string) string {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	s := clibin.New(dir, buildinfo.Get().Version, false, log)
	mux := http.NewServeMux()
	health.Register(mux, log, &health.Checks{}, health.Version{Info: buildinfo.Get(), CLIVersion: s.Version()})
	a := api.New(api.Config{}, log)
	clibinapi.RegisterDownloads(a, s)
	mux.Handle(api.BasePath+"/", a)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// response is a response, read.
type response struct {
	StatusCode int
	Header     http.Header
	Body       string
}

// do sends a request without a credential, with the header.
func do(t *testing.T, method, url string, header http.Header) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{StatusCode: res.StatusCode, Header: res.Header, Body: string(b)}
}

func code(r response) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(r.Body), &p)
	return p.Code
}

// Anyone downloads each platform's binary, whose SHA-256 is its checksum's,
// with its length, its name and an ETag that If-None-Match matches. Another
// platform is a 404 that lists them, and /version has the binaries' version.
func TestDownload(t *testing.T) {
	url := master(t, clibintest.Dir(t, buildinfo.Get().Version))
	for _, p := range clibin.Platforms {
		path := url + "/api/v1/cli/downloads/" + p.String()
		r := do(t, http.MethodGet, path, nil)
		sum := sha256.Sum256([]byte(r.Body))
		hexSum := hex.EncodeToString(sum[:])
		if r.StatusCode != http.StatusOK || r.Body != string(clibintest.Content(p)) ||
			r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("Content-Length") != strconv.Itoa(len(r.Body)) ||
			r.Header.Get("Content-Disposition") != `attachment; filename="`+p.BinaryName()+`"` ||
			r.Header.Get("ETag") != `"`+hexSum+`"` || r.Header.Get("X-Checksum-Sha256") != hexSum {
			t.Errorf("%s = %d %q, headers %v", p, r.StatusCode, r.Body, r.Header)
		}
		if r := do(t, http.MethodGet, path+"/sha256", nil); r.StatusCode != http.StatusOK || r.Body != hexSum+"  "+p.BinaryName()+"\n" ||
			r.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("the checksum of %s = %d %q", p, r.StatusCode, r.Body)
		}
		if p.OS != "darwin" {
			continue
		}
		if r := do(t, http.MethodHead, path, nil); r.StatusCode != http.StatusOK || r.Body != "" || r.Header.Get("Content-Length") == "0" {
			t.Errorf("HEAD %s = %d %q %v", p, r.StatusCode, r.Body, r.Header)
		}
		if r := do(t, http.MethodGet, path, http.Header{"If-None-Match": {`"other", W/"` + hexSum + `"`}}); r.StatusCode != http.StatusNotModified ||
			r.Body != "" || r.Header.Get("ETag") == "" {
			t.Errorf("%s with a current copy = %d %q", p, r.StatusCode, r.Body)
		}
		if r := do(t, http.MethodGet, path, http.Header{"If-None-Match": {`"old"`}}); r.StatusCode != http.StatusOK || r.Body == "" {
			t.Errorf("%s with an old copy = %d %q", p, r.StatusCode, r.Body)
		}
	}
	for _, path := range []string{"/api/v1/cli/downloads/freebsd/amd64", "/api/v1/cli/downloads/linux/riscv64/sha256"} {
		if r := do(t, http.MethodGet, url+path, nil); r.StatusCode != http.StatusNotFound || code(r) != "platform_unsupported" ||
			!strings.Contains(r.Body, "darwin/arm64") {
			t.Errorf("%s = %d %s", path, r.StatusCode, r.Body)
		}
	}
	if r := do(t, http.MethodGet, url+"/version", nil); !strings.Contains(r.Body, `"cli_version":"`+buildinfo.Get().Version+`"`) {
		t.Errorf("/version = %s", r.Body)
	}
}

// With a tampered binary, every download is a 503, and the master stays ready.
func TestTampered(t *testing.T) {
	dir := clibintest.Dir(t, buildinfo.Get().Version)
	clibintest.Write(t, dir, "linux/arm64/labctl", []byte("tampered"))
	url := master(t, dir)
	for _, path := range []string{"/api/v1/cli/downloads/linux/amd64", "/api/v1/cli/downloads/linux/arm64/sha256"} {
		if r := do(t, http.MethodGet, url+path, nil); r.StatusCode != http.StatusServiceUnavailable || code(r) != "cli_binaries_unavailable" {
			t.Errorf("%s = %d %s", path, r.StatusCode, r.Body)
		}
	}
	if r := do(t, http.MethodGet, url+"/readyz", nil); r.StatusCode != http.StatusOK {
		t.Errorf("/readyz = %d %s", r.StatusCode, r.Body)
	}
	if r := do(t, http.MethodGet, url+"/version", nil); !strings.Contains(r.Body, `"cli_version":""`) {
		t.Errorf("/version = %s", r.Body)
	}
}

// Each client IP address downloads 20 times a minute.
func TestRateLimit(t *testing.T) {
	url := master(t, clibintest.Dir(t, buildinfo.Get().Version)) + "/api/v1/cli/downloads/linux/amd64"
	for i := range 20 {
		if r := do(t, http.MethodGet, url, nil); r.StatusCode != http.StatusOK {
			t.Fatalf("download %d = %d", i+1, r.StatusCode)
		}
	}
	if r := do(t, http.MethodGet, url, nil); r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Errorf("download 21 = %d %v", r.StatusCode, r.Header)
	}
}
