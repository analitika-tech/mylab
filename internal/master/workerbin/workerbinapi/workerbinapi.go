// Package workerbinapi is the HTTP API of workerbin: the downloads of the
// worker binaries, which worker-install fetches with a join token, and
// users with their session.
package workerbinapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/workerbin"
)

// The paths of the downloads.
const (
	DownloadPath = api.BasePath + "/worker/downloads/{os}/{arch}"
	ChecksumPath = DownloadPath + "/sha256"
)

// DownloadRateLimit limits each principal's downloads, binaries and
// checksums alike.
var DownloadRateLimit = ratelimit.Limit{Count: 30, Per: time.Minute}

type platformInput struct {
	OS   string `path:"os" doc:"The OS, as Go names it: linux." example:"linux"`
	Arch string `path:"arch" doc:"The architecture, as Go names it: amd64 or arm64." example:"amd64"`
}

type downloadInput struct {
	OS          string `path:"os" doc:"The OS, as Go names it: linux." example:"linux"`
	Arch        string `path:"arch" doc:"The architecture, as Go names it: amd64 or arm64." example:"amd64"`
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type downloadOutput struct {
	Status             int
	ContentType        string `header:"Content-Type"`
	ContentLength      string `header:"Content-Length"`
	ContentDisposition string `header:"Content-Disposition"`
	ETag               string `header:"ETag" doc:"The binary's SHA-256, in quotes."`
	Checksum           string `header:"X-Checksum-Sha256" doc:"The binary's SHA-256, in hex."`
	CacheControl       string `header:"Cache-Control"`
	Body               []byte
}

type checksumOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// etag returns the binary's ETag: its SHA-256, quoted.
func etag(b workerbin.Binary) string {
	return `"` + b.SHA256 + `"`
}

// RegisterDownloads registers on a the downloads of the binaries that s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterDownloads(a *api.API, s *workerbin.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-worker",
			Method:      http.MethodGet,
			Path:        DownloadPath,
			Summary:     "Download the worker",
			Description: "Returns the worker binary of the platform, linux/amd64 or linux/arm64, of the master's " +
				"own version, which its image carries: another platform is a 404 platform_unsupported. ETag and " +
				"X-Checksum-Sha256 carry its SHA-256, which `…/sha256` gives too, and If-None-Match gets a 304 " +
				"when the copy is current. A master that can't trust its binaries answers 503 " +
				"worker_binaries_unavailable, and its readiness check worker_binaries fails. Each principal may " +
				"download 30 times a minute; downloads aren't audited.",
			Tags:   []string{"Worker"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The binary.",
					Content:     map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
				},
				"304": {Description: "Not Modified: the client's copy, which If-None-Match names, is current."},
			},
		},
		Permission: api.JoinTokenOrAuthenticated,
		RateLimits: []api.RateLimit{{Limit: DownloadRateLimit, By: api.PerPrincipal}},
	}, func(_ context.Context, in *downloadInput) (*downloadOutput, error) {
		b, err := s.Get(in.OS, in.Arch)
		if err != nil {
			return nil, err
		}
		out := &downloadOutput{ETag: etag(b), Checksum: b.SHA256, CacheControl: "no-cache"}
		if in.IfNoneMatch != "" && api.MatchesETag(in.IfNoneMatch, out.ETag) {
			out.Status = http.StatusNotModified
			return out, nil
		}
		out.Status = http.StatusOK
		out.ContentType = "application/octet-stream"
		out.ContentLength = strconv.Itoa(len(b.Data))
		out.ContentDisposition = `attachment; filename="` + workerbin.BinaryName + `"`
		out.Body = b.Data
		return out, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-worker-checksum",
			Method:      http.MethodGet,
			Path:        ChecksumPath,
			Summary:     "Get the worker's checksum",
			Description: "Returns the SHA-256 of the platform's worker binary, as sha256sum prints it: " +
				"`<hex>  mylab-worker`. The errors and the limit are those of the download.",
			Tags:   []string{"Worker"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The checksum.",
					Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}},
				},
			},
		},
		Permission: api.JoinTokenOrAuthenticated,
		RateLimits: []api.RateLimit{{Limit: DownloadRateLimit, By: api.PerPrincipal}},
	}, func(_ context.Context, in *platformInput) (*checksumOutput, error) {
		b, err := s.Get(in.OS, in.Arch)
		if err != nil {
			return nil, err
		}
		return &checksumOutput{
			ContentType: "text/plain; charset=utf-8",
			Body:        []byte(b.SHA256 + "  " + workerbin.BinaryName + "\n"),
		}, nil
	})
}
