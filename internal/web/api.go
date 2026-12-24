package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// apiPath is the path under which the master serves the JSON API (DESIGN
// §4). Every path that apiClient calls starts with it.
const apiPath = "/api/v1"

// apiClient calls the JSON API in process, through the master's handler, on
// behalf of the browser's request (DESIGN §13). Each call carries the
// browser's address, X-Forwarded-For, X-Request-ID and User-Agent, so the
// API's rate limits, sessions and audit events see the browser's client, as
// they would if it called the API itself. The API trusts the forwarded
// headers only from the proxies that it trusts, as it always does.
type apiClient struct {
	h http.Handler
	// from is the browser's request, whose context the calls share.
	from *http.Request
	// token is the session's token, which each call sends as a bearer
	// token, or "" for the calls of a signed-out browser.
	token string
}

// api returns the client of the API for the browser's request r, which
// calls it with token: the session's, or "" for a signed-out browser.
func (s *server) api(r *http.Request, token string) *apiClient {
	return &apiClient{h: s.cfg.API, from: r, token: token}
}

// apiError is an answer of the API that isn't a success: the problem
// (RFC 9457) of its body, which every error of the API has.
type apiError struct {
	// method and path are the call's, for the log.
	method, path string
	status       int
	// code tells problems apart, such as "invalid_credentials", and
	// detail says what went wrong, in a lowercase phrase.
	code, detail string
	// requestID is the ID that the API gave the call, which its log has.
	requestID string
	// fields are the problem's errors: the fields at fault, if any.
	fields []fieldProblem
	// retryAfter is when a 429 says to try again, or 0.
	retryAfter time.Duration
}

// fieldProblem is a field at fault in a problem.
type fieldProblem struct {
	// Location is where the field is, such as "body.email".
	Location string `json:"location"`
	// Message says what's wrong with it, as a phrase that the field's
	// name would start: "is empty".
	Message string `json:"message"`
	// Line and Column are where the problem is in a document, such as a
	// playbook's content, counting from 1, or 0 for a problem that has no
	// position.
	Line   int `json:"line,omitempty"`
	Column int `json:"column,omitempty"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("web: %s %s: %d %s: %s (request %s)", e.method, e.path, e.status, e.code, e.detail, e.requestID)
}

// asAPIError returns err's apiError, if it's one.
func asAPIError(err error) (*apiError, bool) {
	var e *apiError
	ok := errors.As(err, &e)
	return e, ok
}

// hasCode reports whether err is the API's problem with code.
func hasCode(err error, code string) bool {
	e, ok := asAPIError(err)
	return ok && e.code == code
}

// statusOf returns the status of err, if it's the API's answer, or 0.
func statusOf(err error) int {
	if e, ok := asAPIError(err); ok {
		return e.status
	}
	return 0
}

// isUnauthenticated reports whether err is a 401 for a session that the
// API doesn't know, or no longer does: a sign-out, or one that expired or
// was revoked.
func isUnauthenticated(err error) bool {
	e, ok := asAPIError(err)
	return ok && e.status == http.StatusUnauthorized && e.code == "unauthenticated"
}

// call sends method and path, below apiPath, to the API, with in as the
// JSON body unless it's nil. It decodes a 2xx answer's body into out unless
// out is nil, and returns any other answer as an *apiError. A segment of
// path that comes from the browser, such as an ID, is escaped with
// url.PathEscape, so that it stays one segment.
func (c *apiClient) call(method, path string, in, out any) error {
	return c.callWith(method, path, nil, in, out)
}

// callWith calls the API as call does, with header's fields too, such as an
// Idempotency-Key.
func (c *apiClient) callWith(method, path string, header http.Header, in, out any) error {
	req, err := c.request(c.from.Context(), method, path, in)
	if err != nil {
		return err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	rec := &recorder{header: http.Header{}}
	if err := serveInProcess(c.h, rec, req); err != nil {
		return fmt.Errorf("web: %s %s: %w", method, path, err)
	}
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	if rec.status >= 200 && rec.status < 300 {
		if out == nil || rec.status == http.StatusNoContent {
			return nil
		}
		if err := json.Unmarshal(rec.body.Bytes(), out); err != nil {
			return fmt.Errorf("web: can't decode the answer of %s %s: %w", method, path, err)
		}
		return nil
	}
	return newAPIError(method, path, rec)
}

// text gets path, below apiPath, whose answer is plain text, such as a
// run's output, and returns it. Any other answer than a 2xx is an
// *apiError.
func (c *apiClient) text(path string) ([]byte, error) {
	b, _, err := c.raw(path, "text/plain")
	return b, err
}

// raw gets path, below apiPath, accepting accept, and returns its answer's
// body and headers, such as a worker binary's. Any other answer than a 2xx
// is an *apiError.
func (c *apiClient) raw(path, accept string) ([]byte, http.Header, error) {
	req, err := c.request(c.from.Context(), http.MethodGet, path, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", accept)
	rec := &recorder{header: http.Header{}}
	if err := serveInProcess(c.h, rec, req); err != nil {
		return nil, nil, fmt.Errorf("web: GET %s: %w", path, err)
	}
	if rec.status == 0 || rec.status >= 200 && rec.status < 300 {
		return rec.body.Bytes(), rec.header, nil
	}
	return nil, nil, newAPIError(http.MethodGet, path, rec)
}

// request returns the request of a call of method and path, below apiPath,
// under ctx, with in as its JSON body unless it's nil: with the browser's
// address, X-Forwarded-For, X-Request-ID and User-Agent, and the session's
// token, as call and stream send them.
func (c *apiClient) request(ctx context.Context, method, path string, in any) (*http.Request, error) {
	return c.requestTo(ctx, method, apiPath+path, in)
}

// requestTo is request, for a path of the master that isn't below apiPath,
// such as /version.
func (c *apiClient) requestTo(ctx context.Context, method, path string, in any) (*http.Request, error) {
	if c.h == nil {
		return nil, errors.New("web: the UI has no API handler")
	}
	var body io.Reader = http.NoBody
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("web: can't encode the body of %s %s: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, body) //nolint:gosec // G704: no network: the API's handler serves it in process, with the caller's own token.
	if err != nil {
		return nil, fmt.Errorf("web: can't build %s %s: %w", method, path, err)
	}
	// As the server sets them for the requests it reads.
	req.RequestURI = req.URL.RequestURI()
	req.Host = c.from.Host
	req.RemoteAddr = c.from.RemoteAddr
	h := req.Header
	h.Set("Accept", "application/json")
	if in != nil {
		h.Set("Content-Type", "application/json")
	}
	if ua := c.from.UserAgent(); ua != "" {
		h.Set("User-Agent", ua)
	}
	for _, name := range []string{"X-Forwarded-For", "X-Request-ID"} {
		for _, v := range c.from.Header.Values(name) {
			h.Add(name, v)
		}
	}
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

const (
	// pageLimit is how many items listAll asks for on each page: the most
	// that the API gives.
	pageLimit = 200
	// maxListPages is how many pages listAll reads at most: 10,000 items.
	maxListPages = 50
)

// apiPage is a page of a list that the API returns: its items, and the
// cursor of the next page, which is null on the last.
type apiPage[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// listAll returns every item of the list at path, page by page, as the
// API orders them. A list of more than maxListPages pages is an error,
// rather than a list that a page would show cut short.
func listAll[T any](c *apiClient, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var items []T
	cursor := ""
	for range maxListPages {
		q := url.Values{"limit": {strconv.Itoa(pageLimit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page apiPage[T]
		if err := c.call(http.MethodGet, path+sep+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			return items, nil
		}
		cursor = *page.NextCursor
	}
	return nil, fmt.Errorf("web: the list at %s has more than %d pages", path, maxListPages)
}

// newAPIError returns the error of rec, an answer that isn't a success.
// Should its body not be a problem, the error has the status's text as its
// detail.
func newAPIError(method, path string, rec *recorder) *apiError {
	e := &apiError{method: method, path: path, status: rec.status, requestID: rec.header.Get("X-Request-ID")}
	var p struct {
		Code     string         `json:"code"`
		Detail   string         `json:"detail"`
		Instance string         `json:"instance"`
		Errors   []fieldProblem `json:"errors"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &p); err == nil {
		e.code, e.detail, e.fields = p.Code, p.Detail, p.Errors
		if e.requestID == "" {
			e.requestID = p.Instance
		}
	}
	if e.detail == "" {
		e.detail = http.StatusText(rec.status)
	}
	if s, err := strconv.Atoi(rec.header.Get("Retry-After")); err == nil && s > 0 {
		e.retryAfter = time.Duration(s) * time.Second
	}
	return e
}

// errAborted is the error of a call whose answer the API aborted.
var errAborted = errors.New("the API aborted its answer")

// serveInProcess serves req with h into rec. The API aborts an answer that
// fails once it has begun, with http.ErrAbortHandler, which is an error
// here rather than the abort of the browser's request.
func serveInProcess(h http.Handler, rec http.ResponseWriter, req *http.Request) (err error) {
	defer func() {
		if v := recover(); v != nil {
			if e, ok := v.(error); ok && errors.Is(e, http.ErrAbortHandler) {
				err = errAborted
				return
			}
			panic(v)
		}
	}()
	h.ServeHTTP(rec, req)
	return nil
}

// recorder is the http.ResponseWriter of an API call, which keeps the
// answer.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (rec *recorder) Header() http.Header {
	return rec.header
}

func (rec *recorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
}

func (rec *recorder) Write(b []byte) (int, error) {
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	return rec.body.Write(b)
}
