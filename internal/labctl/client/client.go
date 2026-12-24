// Package client calls the master's API for labctl: the operations of package
// api, with the session's token of one context, over HTTP.
//
// A request that fails before its answer came back may or may not have been
// applied. The client sends it again only when that can't apply a change
// twice (Retry), and otherwise says that its outcome is unknown.
package client

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/config"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
)

const (
	// maxBody bounds the JSON answers that the client reads. The largest is
	// a page of 200 playbooks' or stacks' contents.
	maxBody = 64 << 20
	// maxAttempts is how often a request is sent at most, and firstDelay
	// the wait before the second, which doubles for each after it.
	maxAttempts = 4
	firstDelay  = 500 * time.Millisecond
	// inProgressAttempts is how often a request waits for the first one
	// with its Idempotency-Key, which the master still works on.
	inProgressAttempts = 30
)

// Config is a Client's configuration.
type Config struct {
	// URL is the master's, as config.ParseURL returns it.
	URL *url.URL
	// Token is the session's, which that master issued, or "".
	Token config.Token
	// Debug, when it's set, gets a line about each request: never a header,
	// a query or a body, which may hold secrets.
	Debug func(format string, args ...any)
	// Sleep waits for d, or until ctx ends. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client calls the API of one master.
type Client struct {
	cfg  Config
	http *http.Client
}

// New returns a Client.
func New(cfg Config) *Client {
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	if cfg.Debug == nil {
		cfg.Debug = func(string, ...any) {}
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	// A probe of a server may take a while.
	t.ResponseHeaderTimeout = 90 * time.Second
	return &Client{cfg: cfg, http: &http.Client{
		Transport: t,
		// The API never redirects. Following one could send the token to
		// another master than the one that issued it.
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirected },
	}}
}

var errRedirected = errors.New("the server redirected, which a master never does: check its URL")

// UserAgent is labctl's.
func UserAgent() string {
	return "labctl/" + buildinfo.Get().Version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Request is a call of an operation.
type Request struct {
	Op     api.Operation
	Params map[string]string
	Query  url.Values
	// Body is the JSON body, or nil for none.
	Body any
	// Check is the command that shows whether the request was applied, such
	// as "labctl ssh-key list", for a request whose outcome is unknown.
	Check string
}

// Response is an answer of a 2xx status.
type Response struct {
	Status int
	Header http.Header
	// Body is the answer's body, as the API sent it.
	Body []byte
}

// Decode decodes the JSON body into v.
func (r Response) Decode(v any) error {
	if err := json.Unmarshal(r.Body, v); err != nil {
		return fmt.Errorf("the master's answer isn't what labctl expects: %w", err)
	}
	return nil
}

// Problem is the API's refusal of a request (RFC 9457).
type Problem struct {
	Status    int
	Code      string
	Detail    string
	Errors    []ProblemItem
	RequestID string
	// RetryAfter is how long to wait before trying again, or 0.
	RetryAfter time.Duration
}

// ProblemItem is about one field of a request, or one place in its file.
type ProblemItem struct {
	Location string `json:"location"`
	Message  string `json:"message"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
}

func (p *Problem) Error() string { return p.Code + ": " + p.Detail }

// HasCode reports whether err is a Problem with the code.
func HasCode(err error, code string) bool {
	p, ok := errors.AsType[*Problem](err)
	return ok && p.Code == code
}

// SessionEnded reports whether err says that the session's token is no longer
// valid.
func SessionEnded(err error) bool { return HasCode(err, "unauthenticated") }

// UnreachableError is a request that never reached the master, or whose
// answer was lost, but which applied nothing, or may be repeated.
type UnreachableError struct {
	Host string
	Err  error
}

func (e *UnreachableError) Error() string {
	return "can't reach the master at " + e.Host + ": " + reason(e.Err)
}
func (e *UnreachableError) Unwrap() error { return e.Err }

// UnknownOutcomeError is a request that was sent, and whose answer was lost:
// the master may or may not have applied it, and sending it again could apply
// it twice.
type UnknownOutcomeError struct {
	Op    api.Operation
	Check string
	// Retried is whether it was sent again, with the same Idempotency-Key.
	Retried bool
	Err     error
}

func (e *UnknownOutcomeError) Error() string {
	s := "the connection was lost before the master answered (" + reason(e.Err) + "), so it's unknown whether it did this: " +
		e.Op.Summary + "."
	if e.Retried {
		s += " labctl tried again, and got no answer either."
	} else {
		s += " labctl didn't try again, since that could do it twice."
	}
	if e.Check != "" {
		s += " Check with: " + e.Check
	}
	return s
}
func (e *UnknownOutcomeError) Unwrap() error { return e.Err }

// reason returns why a request failed, without its URL, whose query may hold
// what the user typed.
func reason(err error) string {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	return err.Error()
}

// Retry is whether a request whose answer was lost is sent again.
type Retry uint8

// The kinds of retries.
const (
	// Never: sending it again could apply a change twice.
	Never Retry = iota
	// WithKey: the Idempotency-Key, which stays the same, keeps the master
	// from applying it again.
	WithKey
	// Harmless: repeating it changes nothing more.
	Harmless
)

// harmlessPosts are the POSTs that only read or check, or that end what they
// name, and change nothing more when they're repeated.
var harmlessPosts = map[string]bool{
	"cancel-deployment": true, "cancel-playbook-run": true, "ping-server": true, "probe-server": true, "test-registry": true,
	"test-registry-credentials": true, "validate-platform-playbook": true, "validate-playbook": true, "validate-stack": true,
}

// RetryOf returns whether a request of the operation is sent again when its
// answer is lost. A GET reads, a PUT sets the same again, and a DELETE finds
// what it deletes gone. A PATCH may add a version, and a POST creates.
func RetryOf(op api.Operation) Retry {
	switch {
	case op.Idempotent:
		return WithKey
	case op.Method == http.MethodGet, op.Method == http.MethodPut, op.Method == http.MethodDelete, harmlessPosts[op.ID]:
		return Harmless
	}
	return Never
}

// Call sends the request, and returns the answer. A refusal is a *Problem, a
// master that can't be reached an *UnreachableError, and a change whose
// answer was lost an *UnknownOutcomeError.
func (c *Client) Call(ctx context.Context, r Request) (Response, error) {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = json.Marshal(r.Body); err != nil {
			return Response{}, err
		}
		defer clear(body)
	}
	retry := RetryOf(r.Op)
	key := ""
	if retry == WithKey {
		key = rand.Text()
	}
	var (
		lost       bool // a request was sent, and its answer lost
		failed     int
		inProgress int
	)
	for {
		res, sent, err := c.once(ctx, r, body, key)
		lost = lost || sent
		if err == nil {
			return res, nil
		}
		if p, ok := errors.AsType[*Problem](err); ok {
			switch {
			case lost && p.Code == "idempotency_key_in_progress" && inProgress < inProgressAttempts:
				// The first request is still at work: wait for its answer.
				inProgress++
				if err := c.cfg.Sleep(ctx, time.Second); err != nil {
					return Response{}, err
				}
				continue
			case lost && r.Op.Method == http.MethodDelete && p.Status == http.StatusNotFound:
				// The request whose answer was lost deleted it.
				return Response{Status: http.StatusNoContent}, nil
			}
			return Response{}, err
		}
		if ctx.Err() != nil {
			if sent && retry == Never && r.Op.Method != http.MethodGet {
				return Response{}, &UnknownOutcomeError{Op: r.Op, Check: r.Check, Err: ctx.Err()}
			}
			return Response{}, ctx.Err()
		}
		if sent && retry == Never {
			return Response{}, &UnknownOutcomeError{Op: r.Op, Check: r.Check, Err: err}
		}
		if failed++; failed == maxAttempts || errors.Is(err, errRedirected) || isTLS(err) {
			if lost && retry == WithKey {
				return Response{}, &UnknownOutcomeError{Op: r.Op, Check: r.Check, Retried: true, Err: err}
			}
			return Response{}, &UnreachableError{Host: c.cfg.URL.Host, Err: err}
		}
		d := firstDelay << (failed - 1)
		c.cfg.Debug("%s %s: %s; trying again in %s", r.Op.Method, r.Op.Path, reason(err), d)
		if err := c.cfg.Sleep(ctx, d); err != nil {
			return Response{}, err
		}
	}
}

// isTLS reports whether err is about the server's certificate, which trying
// again doesn't change.
func isTLS(err error) bool {
	_, ok := errors.AsType[*tls.CertificateVerificationError](err)
	return ok
}

// once sends the request once. sent is whether the master may have got it
// when err isn't nil and isn't a *Problem.
func (c *Client) once(ctx context.Context, r Request, body []byte, key string) (_ Response, sent bool, _ error) {
	res, sent, err := c.send(ctx, r, body, key, nil)
	if err != nil {
		return Response{}, sent, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return Response{}, true, err
	}
	if len(b) > maxBody {
		return Response{}, false, &Problem{Status: res.StatusCode, Code: "answer_too_large", Detail: "the master's answer is too large for labctl"}
	}
	return Response{Status: res.StatusCode, Header: res.Header, Body: b}, false, nil
}

// send sends the request, and returns the answer once its header is there, if
// its status is a 2xx.
func (c *Client) send(ctx context.Context, r Request, body []byte, key string, header http.Header) (*http.Response, bool, error) {
	req, err := c.newRequest(ctx, r, body, key, header)
	if err != nil {
		return nil, false, err
	}
	var wrote atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteHeaders: func() { wrote.Store(true) },
	}))
	start := time.Now()
	res, err := c.http.Do(req)
	if err != nil {
		c.cfg.Debug("%s %s: %s", r.Op.Method, r.Op.Path, reason(err))
		return nil, wrote.Load() && !errors.Is(err, errRedirected), err
	}
	c.cfg.Debug("%s %s: %d in %s, request ID %s", r.Op.Method, r.Op.Path, res.StatusCode,
		time.Since(start).Round(time.Millisecond), cmp.Or(res.Header.Get("X-Request-ID"), "unknown"))
	if res.StatusCode/100 == 2 {
		return res, false, nil
	}
	defer func() { _ = res.Body.Close() }()
	p, isProblem := problemOf(res)
	if !isProblem && res.StatusCode >= 500 {
		// A proxy's: the master may have got the request, or not.
		return nil, true, fmt.Errorf("the server answered %s", res.Status)
	}
	return nil, false, p
}

func (c *Client) newRequest(ctx context.Context, r Request, body []byte, key string, header http.Header) (*http.Request, error) {
	u := *c.cfg.URL
	path := r.Op.URLPath(r.Params)
	raw := u.Path + path
	var err error
	if u.Path, err = url.PathUnescape(raw); err != nil {
		return nil, err
	}
	u.RawPath = raw
	u.RawQuery = r.Query.Encode()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Op.Method, u.String(), rd)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", UserAgent())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token.Reveal())
	}
	return req, nil
}

// problemOf returns the problem of an answer that isn't a 2xx, and whether
// the master made it: a proxy's error page isn't one.
func problemOf(res *http.Response) (*Problem, bool) {
	p := &Problem{Status: res.StatusCode, RequestID: res.Header.Get("X-Request-ID")}
	if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 {
		p.RetryAfter = time.Duration(s) * time.Second
	}
	var in struct {
		Code   string        `json:"code"`
		Detail string        `json:"detail"`
		Errors []ProblemItem `json:"errors"`
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err == nil && strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") && json.Unmarshal(b, &in) == nil && in.Code != "" {
		p.Code, p.Detail, p.Errors = in.Code, in.Detail, in.Errors
		return p, true
	}
	p.Code = "http_" + strconv.Itoa(res.StatusCode)
	p.Detail = "the server answered " + res.Status + ", which isn't a master's answer: check the URL, and the proxy in front of it"
	return p, false
}

// Version is what GET /version says of the master.
type Version struct {
	Version string `json:"version"`
	// CLIVersion is the version of the labctl that the master serves, or ""
	// when it serves none.
	CLIVersion string `json:"cli_version"`
}

// Version returns the master's version. It sends no token.
func (c *Client) Version(ctx context.Context) (Version, error) {
	u := *c.cfg.URL
	u.Path += "/version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Version{}, err
	}
	req.Header.Set("User-Agent", UserAgent())
	res, err := c.http.Do(req)
	if err != nil {
		return Version{}, err
	}
	defer func() { _ = res.Body.Close() }()
	var v Version
	if res.StatusCode != http.StatusOK {
		return Version{}, fmt.Errorf("the server answered %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v); err != nil {
		return Version{}, err
	}
	return v, nil
}
