package workerbinapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/health"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/workerbin"
	"github.com/analitika-tech/myLab/internal/master/workerbin/workerbinapi"
	"github.com/analitika-tech/myLab/internal/master/workerbin/workerbintest"
	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// joinToken is the join token that the fake authenticator accepts.
const joinToken = "mlj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" //nolint:gosec // G101: made up, for a fake authenticator.

// master returns a master's mux, with /readyz and /version, and the
// downloads of the binaries in dir, as a production master serves them.
func master(t *testing.T, dir string) *http.ServeMux {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	version := buildinfo.Get().Version
	s := workerbin.New(dir, version, false, log)
	checks := &health.Checks{}
	checks.Register("worker_binaries", s.Check)
	mux := http.NewServeMux()
	health.Register(mux, log, checks, health.Version{
		Info: buildinfo.Get(), WorkerVersion: s.Version(), MinWorkerVersion: gateway.MinWorkerVersion,
	})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{
		string(token.Join): api.AuthenticatorFunc(func(_ context.Context, tok secret.Value) (request.Principal, error) {
			if string(tok.Reveal()) != joinToken {
				return request.Principal{}, &api.Problem{Status: http.StatusUnauthorized, Code: "join_token_invalid"}
			}
			return request.Principal{Kind: request.JoinToken, ID: "t", ProjectID: "p"}, nil
		}),
	}}, log)
	workerbinapi.RegisterDownloads(a, s)
	mux.Handle(api.BasePath+"/", a)
	return mux
}

// response is a response, read.
type response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// get gets the path, with the bearer token unless it's "", and the header.
func get(t *testing.T, h http.Handler, path, bearer string, header http.Header) response {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return response{StatusCode: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

// A join token downloads the binary, whose SHA-256 is the checksum's, with
// its length and its ETag, which If-None-Match matches; another platform is
// a 404, and no credential a 401.
func TestDownload(t *testing.T) {
	mux := master(t, workerbintest.Dir(t, buildinfo.Get().Version))
	resp := get(t, mux, "/api/v1/worker/downloads/linux/amd64", joinToken, nil)
	bin := resp.Body
	sum := sha256.Sum256(bin)
	hexSum := hex.EncodeToString(sum[:])
	if resp.StatusCode != http.StatusOK || string(bin) != "a worker for linux/amd64\n" ||
		resp.Header.Get("Content-Type") != "application/octet-stream" ||
		resp.Header.Get("Content-Length") != strconv.Itoa(len(bin)) ||
		resp.Header.Get("ETag") != `"`+hexSum+`"` || resp.Header.Get("X-Checksum-Sha256") != hexSum {
		t.Fatalf("the download = %d %q, headers %v", resp.StatusCode, bin, resp.Header)
	}
	resp = get(t, mux, "/api/v1/worker/downloads/linux/amd64/sha256", joinToken, nil)
	if b := resp.Body; resp.StatusCode != http.StatusOK || string(b) != hexSum+"  mylab-worker\n" ||
		resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("the checksum = %d %q %s", resp.StatusCode, b, resp.Header.Get("Content-Type"))
	}

	resp = get(t, mux, "/api/v1/worker/downloads/linux/amd64", joinToken, http.Header{"If-None-Match": {`"other", "` + hexSum + `"`}})
	if b := resp.Body; resp.StatusCode != http.StatusNotModified || len(b) != 0 || resp.Header.Get("ETag") == "" {
		t.Errorf("a conditional download of the current copy = %d, %d bytes", resp.StatusCode, len(b))
	}
	resp = get(t, mux, "/api/v1/worker/downloads/linux/amd64", joinToken, http.Header{"If-None-Match": {`"old"`}})
	if b := resp.Body; resp.StatusCode != http.StatusOK || len(b) != len(bin) {
		t.Errorf("a conditional download of an old copy = %d, %d bytes", resp.StatusCode, len(b))
	}

	for path, want := range map[string]int{
		"/api/v1/worker/downloads/windows/amd64":        http.StatusNotFound,
		"/api/v1/worker/downloads/linux/riscv64/sha256": http.StatusNotFound,
	} {
		resp := get(t, mux, path, joinToken, nil)
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(resp.Body, &p)
		if resp.StatusCode != want || p.Code != "platform_unsupported" {
			t.Errorf("%s = %d %s, want %d platform_unsupported", path, resp.StatusCode, p.Code, want)
		}
	}
	if resp := get(t, mux, "/api/v1/worker/downloads/linux/amd64", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a credential = %d, want 401", resp.StatusCode)
	}

	var v map[string]any
	_ = json.Unmarshal(get(t, mux, "/version", "", nil).Body, &v)
	if v["worker_version"] != buildinfo.Get().Version || v["min_worker_version"] != gateway.MinWorkerVersion {
		t.Errorf("/version = %v", v)
	}
}

// A production master with a tampered binary isn't ready, its check
// worker_binaries says so, and downloads are a 503.
func TestTampered(t *testing.T) {
	dir := workerbintest.Dir(t, buildinfo.Get().Version)
	workerbintest.Write(t, dir, "linux/arm64/mylab-worker", []byte("tampered"))
	mux := master(t, dir)

	resp := get(t, mux, "/readyz", "", nil)
	var ready struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	_ = json.Unmarshal(resp.Body, &ready)
	if resp.StatusCode != http.StatusServiceUnavailable || ready.Status != "failed" || ready.Checks["worker_binaries"] != "failed" {
		t.Errorf("/readyz = %d %+v", resp.StatusCode, ready)
	}
	for _, path := range []string{"/api/v1/worker/downloads/linux/amd64", "/api/v1/worker/downloads/linux/arm64/sha256"} {
		resp := get(t, mux, path, joinToken, nil)
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(resp.Body, &p)
		if resp.StatusCode != http.StatusServiceUnavailable || p.Code != "worker_binaries_unavailable" {
			t.Errorf("%s = %d %s, want 503 worker_binaries_unavailable", path, resp.StatusCode, p.Code)
		}
	}
}
