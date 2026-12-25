package gitfetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
)

// userAgent is the User-Agent of the master's requests to forges.
const userAgent = "myLab-gitops"

// The media types of git's smart HTTP protocol.
const (
	advertisementType = "application/x-git-upload-pack-advertisement"
	requestType       = "application/x-git-upload-pack-request"
	resultType        = "application/x-git-upload-pack-result"
)

// httpConn speaks git's smart HTTP protocol, which is stateless: each
// exchange is a request of its own.
type httpConn struct {
	client *http.Client
	host   string
	// base is the repository's URL, without a trailing slash.
	base     string
	username string
	token    []byte
}

// newHTTPClient returns the client of the HTTP fetches: through no proxy,
// following no redirect, TLS 1.2 or later, and to no address that allowed
// refuses, which it checks for each connection.
func (c *Client) newHTTPClient() *http.Client {
	dialer := c.dialer()
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.RootCAs},
			TLSHandshakeTimeout:   c.handshakeTimeout(),
			ResponseHeaderTimeout: c.timeout(),
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          1,
			DisableCompression:    true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *Client) openHTTP(req Request) *httpConn {
	ep := req.Endpoint
	return &httpConn{
		client:   c.newHTTPClient(),
		host:     ep.Host,
		base:     strings.TrimSuffix(ep.String(), "/"),
		username: req.Credentials.Username,
		token:    req.Credentials.Token.Reveal(),
	}
}

func (h *httpConn) do(ctx context.Context, method, url, contentType string, body []byte, accept string) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, fail(CodeProtocolError, "the request can't be made", err)
	}
	r.Header.Set("User-Agent", userAgent)
	r.Header.Set("Accept", accept)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if h.username != "" || len(h.token) > 0 {
		r.SetBasicAuth(h.username, string(h.token))
	}
	resp, err := h.client.Do(r)
	if err != nil {
		return nil, connectionError(ctx, h.host, err)
	}
	if err := h.checkStatus(resp); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// checkStatus describes a status that isn't a 200, from the status alone.
func (h *httpConn) checkStatus(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fail(CodeAuthFailed, h.host+" refused the credentials (HTTP "+strconv.Itoa(resp.StatusCode)+")", nil)
	case resp.StatusCode == http.StatusNotFound:
		return fail(CodeRepositoryUnavailable, h.host+" doesn't serve the repository (HTTP 404): it doesn't exist, "+
			"or the credentials can't read it", nil)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fail(CodeUnexpectedResponse, h.host+" redirected the request (HTTP "+strconv.Itoa(resp.StatusCode)+
			"), which a fetch doesn't follow: use the repository's URL that the forge shows", nil)
	}
	return fail(CodeUnexpectedResponse, h.host+" answered HTTP "+strconv.Itoa(resp.StatusCode), nil)
}

func (h *httpConn) checkType(resp *http.Response, want string) error {
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mt != want {
		return fail(CodeProtocolError, h.host+" doesn't speak git's smart HTTP protocol", err)
	}
	return nil
}

func (h *httpConn) refs(ctx context.Context) (*packp.AdvRefs, error) {
	resp, err := h.do(ctx, http.MethodGet, h.base+"/info/refs?service=git-upload-pack", "", nil, advertisementType)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := h.checkType(resp, advertisementType); err != nil {
		return nil, err
	}
	adv := packp.NewAdvRefs()
	if err := adv.Decode(io.LimitReader(resp.Body, maxAdvertisement)); err != nil {
		switch {
		case errors.Is(err, packp.ErrEmptyAdvRefs):
			return nil, fail(CodeBranchNotFound, "the repository is empty", err)
		case ctx.Err() != nil:
			return nil, fail(CodeTimeout, "the fetch from "+h.host+" took too long", err)
		}
		return nil, fail(CodeProtocolError, "the server's answer isn't git's", err)
	}
	return adv, nil
}

func (h *httpConn) uploadPack(ctx context.Context, req *packp.UploadPackRequest) (io.ReadCloser, error) {
	var body bytes.Buffer
	if err := encodeRequest(&body, req, false); err != nil {
		return nil, fail(CodeProtocolError, "the request can't be encoded", err)
	}
	resp, err := h.do(ctx, http.MethodPost, h.base+"/git-upload-pack", requestType, body.Bytes(), resultType)
	if err != nil {
		return nil, err
	}
	if err := h.checkType(resp, resultType); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

func (h *httpConn) close() {
	h.client.CloseIdleConnections()
}
