// Package clibinapi is the HTTP API of clibin: the public downloads of
// labctl, with which a user installs it from the master that they'll use it
// with (REL-03).
package clibinapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/clibin"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
)

// The paths of the downloads.
const (
	DownloadPath = api.BasePath + "/cli/downloads/{os}/{arch}"
	ChecksumPath = DownloadPath + "/sha256"
)

// DownloadRateLimit limits each client IP address's downloads, and its
// checksums.
var DownloadRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}

// writeTimeout is how long a write of a download may take, so that a client
// that stops reading is dropped, and its file closed: anyone can download.
const writeTimeout = 30 * time.Second

type downloadInput struct {
	OS          string `path:"os" doc:"The OS, as Go names it: linux, darwin for macOS, or windows." example:"darwin"`
	Arch        string `path:"arch" doc:"The architecture, as Go names it: amd64 or arm64." example:"arm64"`
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of a copy that the client has: a 304 when it's current."`
}

type platformInput struct {
	OS   string `path:"os" doc:"The OS, as Go names it: linux, darwin for macOS, or windows." example:"darwin"`
	Arch string `path:"arch" doc:"The architecture, as Go names it: amd64 or arm64." example:"arm64"`
}

type downloadOutput struct {
	Body func(huma.Context)
}

type checksumOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// RegisterDownloads registers on a the downloads of the binaries that s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterDownloads(a *api.API, s *clibin.Service) {
	header := func(doc string) *huma.Param {
		return &huma.Param{Description: doc, Schema: &huma.Schema{Type: huma.TypeString}}
	}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-cli",
			Method:      http.MethodGet,
			Path:        DownloadPath,
			Summary:     "Download labctl",
			Description: "Returns the command-line client, labctl, for the platform: linux, darwin (macOS) or windows, on " +
				"amd64 or arm64. It's of the master's own version, which its image carries, so it fits this master. " +
				"Another platform is a 404 platform_unsupported, which lists them.\n\n" +
				"It's public: whoever installs labctl has no credential in their terminal yet, and the binary holds no " +
				"secret. ETag and X-Checksum-Sha256 carry its SHA-256, which `…/sha256` gives too, and If-None-Match " +
				"gets a 304 when the copy is current. A master that can't trust its binaries answers 503 " +
				"cli_binaries_unavailable, and its log says why. Each client IP address can download 20 times a " +
				"minute; downloads aren't audited.",
			Tags:   []string{"CLI"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The binary.",
					Content:     map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
					Headers: map[string]*huma.Param{
						"Content-Disposition": header("Names the file labctl, or labctl.exe for Windows."),
						"ETag":                header("The binary's SHA-256, in quotes."),
						"X-Checksum-Sha256":   header("The binary's SHA-256, in hex."),
					},
				},
				"304": {Description: "Not Modified: the client's copy, which If-None-Match names, is current."},
			},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: DownloadRateLimit, By: api.PerClientIP}},
	}, func(_ context.Context, in *downloadInput) (*downloadOutput, error) {
		f, err := s.Open(in.OS, in.Arch)
		if err != nil {
			return nil, err
		}
		return &downloadOutput{Body: func(hctx huma.Context) {
			defer func() { _ = f.Close() }()
			r, w := humago.Unwrap(hctx)
			serve(w, r, f, in.IfNoneMatch)
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "download-cli-checksum",
			Method:      http.MethodGet,
			Path:        ChecksumPath,
			Summary:     "Get labctl's checksum",
			Description: "Returns the SHA-256 of the platform's labctl, as sha256sum prints it: `<hex>  labctl`, or " +
				"`labctl.exe` for Windows, so that sha256sum -c checks a download with it. The errors are the " +
				"download's, and the limit is as high.",
			Tags:   []string{"CLI"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The checksum.",
					Content:     map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}},
				},
			},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: DownloadRateLimit, By: api.PerClientIP}},
	}, func(_ context.Context, in *platformInput) (*checksumOutput, error) {
		sum, name, err := s.SHA256(in.OS, in.Arch)
		if err != nil {
			return nil, err
		}
		return &checksumOutput{ContentType: "text/plain; charset=utf-8", Body: []byte(sum + "  " + name + "\n")}, nil
	})
}

// serve answers the request with the file, from disk, or with a 304 when the
// client's copy, which ifNoneMatch names, is the same.
func serve(w http.ResponseWriter, r *http.Request, f *clibin.File, ifNoneMatch string) {
	h := w.Header()
	etag := `"` + f.SHA256 + `"`
	h.Set("ETag", etag)
	h.Set("X-Checksum-Sha256", f.SHA256)
	h.Set("Cache-Control", "no-cache")
	if ifNoneMatch != "" && api.MatchesETag(ifNoneMatch, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	h.Set("Content-Disposition", `attachment; filename="`+f.Name+`"`)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	// A download that fails ends short of its Content-Length, which the
	// client notices.
	_, _ = io.CopyN(&deadlineWriter{w: w, rc: http.NewResponseController(w)}, f, f.Size)
}

// deadlineWriter gives each write writeTimeout.
type deadlineWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (d *deadlineWriter) Write(b []byte) (int, error) {
	if err := d.rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return d.w.Write(b)
}
