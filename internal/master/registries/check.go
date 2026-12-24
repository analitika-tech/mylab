package registries

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/analitika-tech/myLab/internal/master/egress"
)

// The codes of the results of tests.
const (
	// CodeOK is a test whose credentials the registry accepted.
	CodeOK = "ok"
	// CodeAuthFailed is a test whose credentials the registry, or its token
	// service, refused.
	CodeAuthFailed = "auth_failed"
	// CodeUnreachable is a test that couldn't connect: the host doesn't
	// resolve, refuses the connection or can't be reached.
	CodeUnreachable = "unreachable"
	// CodeTLSError is a TLS handshake that failed, such as with a
	// certificate that the master doesn't trust, or with a server that
	// doesn't speak TLS.
	CodeTLSError = "tls_error"
	// CodeTimeout is a test that didn't finish in time.
	CodeTimeout = "timeout"
	// CodeAddressNotAllowed is a connection to an address that tests don't
	// connect to (see egress.Allowed).
	CodeAddressNotAllowed = "address_not_allowed"
	// CodeUnexpectedResponse is an answer that a registry, or its token
	// service, doesn't give, or a redirect that tests don't follow.
	CodeUnexpectedResponse = "unexpected_response"
)

// The limits of a test.
const (
	// TestTimeout is how long a test may take, from its first connection to
	// its last answer, redirects included.
	TestTimeout = 10 * time.Second
	// MaxRedirects is how many redirects each request of a test follows.
	MaxRedirects = 3
	// maxHeaderBytes is the size of the largest headers of an answer that a
	// test reads.
	maxHeaderBytes = 64 << 10
	// maxBodyBytes is the size of the largest body of an answer that a test
	// reads.
	maxBodyBytes = 1 << 20
)

// tokenService is what the messages call the token service that a
// registry names: never by its host, which the registry picked.
const tokenService = "the registry's token service"

// Result is how a test of a registry went. A test that fails is a Result
// whose Code says why, not an error.
type Result struct {
	// Code is one of the codes, such as CodeOK or CodeAuthFailed.
	Code string
	// Message says how it went, for people. It's the master's own: it may
	// name the host of the registry's URL, but never quotes what a server
	// sent, nor names the token service that the registry named.
	Message string
	// Insecure reports whether the registry's URL is http://, over which
	// the credentials went in the clear.
	Insecure bool
}

// OK reports whether the registry accepted the credentials.
func (r Result) OK() bool {
	return r.Code == CodeOK
}

var (
	// errTooManyRedirects is a redirect after MaxRedirects.
	errTooManyRedirects = errors.New("registries: too many redirects")
	// errInsecureRedirect is a redirect from https:// to http://.
	errInsecureRedirect = errors.New("registries: a redirect from https:// to http://")
)

// checker tests the credentials of registries.
type checker struct {
	// allowed reports whether tests may connect to an address.
	allowed func(netip.Addr) bool
	// timeout is how long a test may take.
	timeout time.Duration
	// rootCAs are the CAs that tests trust, or nil for the system's.
	rootCAs *x509.CertPool
}

// client returns a client for one test. It connects to no proxy, only to
// the addresses that c allows, which it checks for each connection, after
// the DNS lookup, so that a name can't resolve to another address after a
// check. It keeps no connection, so each connection is checked. It follows
// up to MaxRedirects redirects, none from https:// to http://; to another
// domain than the request's own, or a subdomain of it, a redirect doesn't
// carry the credentials, as net/http drops them.
func (c checker) client() *http.Client {
	dialer := egress.Dialer(c.allowed)
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.rootCAs},
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxHeaderBytes,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			switch {
			case len(via) > MaxRedirects:
				return errTooManyRedirects
			case req.URL.Scheme != "https" && via[len(via)-1].URL.Scheme == "https":
				return errInsecureRedirect
			}
			return nil
		},
	}
}

// check signs in to the registry at u with the username and the password,
// as Docker does, and returns how it went: it asks the registry for its
// API's root, /v2/, with them, and when the registry asks for a token
// instead, it asks the registry's token service for one with them. The
// whole test, redirects included, has c.timeout. The error is for ctx's end
// alone.
func (c checker) check(ctx context.Context, u registryURL, username string, password []byte) (Result, error) {
	testCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	t := &test{
		parent:        ctx,
		client:        c.client(),
		url:           u,
		username:      username,
		authorization: basicAuth(username, password),
		timeout:       c.timeout,
	}
	t.ctx = httptrace.WithClientTrace(testCtx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil {
				t.tlsFailed.Store(true)
			}
		},
	})
	r, err := t.run()
	if err != nil {
		return Result{}, err
	}
	r.Insecure = u.insecure()
	return r, nil
}

// test is a test of a registry's credentials, under way.
type test struct {
	// parent is the caller's context, whose end ends the test without a
	// Result.
	parent context.Context
	// ctx is parent, with the test's deadline, and with the trace that
	// sets tlsFailed.
	ctx      context.Context
	client   *http.Client
	url      registryURL
	username string
	// authorization is the Authorization header that sends the
	// credentials.
	authorization string
	timeout       time.Duration
	// tlsFailed is set when a TLS handshake of the test failed. That fails
	// the request whose handshake it was, which ends the test, so the flag
	// is about the request that failed.
	tlsFailed atomic.Bool
}

// run runs the test.
func (t *test) run() (Result, error) {
	registry := "the registry at " + t.url.hostport
	resp, r, err := t.get(t.url.base()+"/v2/", registry)
	if resp == nil {
		return r, err
	}
	// The answer's status is all that counts.
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return result(CodeOK, registry+" accepted the credentials"), nil
	case http.StatusForbidden:
		return result(CodeAuthFailed, registry+" refused the credentials"), nil
	case http.StatusUnauthorized:
		params, ok := bearer(resp.Header.Values("WWW-Authenticate"))
		if !ok {
			// The registry signs in with basic authentication, such as
			// the lab's, and refused the credentials.
			return result(CodeAuthFailed, registry+" refused the credentials"), nil
		}
		return t.token(params)
	}
	return result(CodeUnexpectedResponse, fmt.Sprintf(
		"%s answered /v2/ with the HTTP status %d, where a registry answers 200 or 401", registry, resp.StatusCode)), nil
}

// token asks the registry's token service for a token with the
// credentials, as the parameters of the registry's Bearer challenge say:
// at its realm, for its service and its scope. A token is all the test
// needs: the token service checked the credentials to issue it.
func (t *test) token(params map[string]string) (Result, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" || realm.User != nil ||
		realm.Scheme != "https" && (realm.Scheme != "http" || !t.url.insecure()) {
		return result(CodeUnexpectedResponse, "the registry named a token service whose URL the master doesn't use: "+
			"it must be an https:// URL, or for an http:// registry an http:// one"), nil
	}
	q := realm.Query()
	for _, name := range []string{"service", "scope"} {
		if v := params[name]; v != "" {
			q.Set(name, v)
		}
	}
	q.Set("account", t.username)
	realm.RawQuery = q.Encode()

	resp, r, err := t.get(realm.String(), tokenService)
	if resp == nil {
		return r, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return result(CodeAuthFailed, tokenService+" refused the credentials"), nil
	default:
		return result(CodeUnexpectedResponse, fmt.Sprintf(
			"%s answered with the HTTP status %d, where it answers 200, or 401 or 403 to credentials that it refuses",
			tokenService, resp.StatusCode)), nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return t.failure(err, tokenService)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if len(body) > maxBodyBytes || json.Unmarshal(body, &tok) != nil || tok.Token == "" && tok.AccessToken == "" {
		return result(CodeUnexpectedResponse, tokenService+" answered without a token"), nil
	}
	return result(CodeOK, "the registry at "+t.url.hostport+" accepted the credentials"), nil
}

// get asks the server at rawURL, which the messages call subject, for it,
// with the credentials, and returns its answer. When there's none, it
// returns the Result that says why, or the error of the caller's context's
// end.
func (t *test) get(rawURL, subject string) (*http.Response, Result, error) {
	req, err := http.NewRequestWithContext(t.ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, Result{}, fmt.Errorf("registries: a request to %s: %w", subject, err)
	}
	req.Header.Set("Authorization", t.authorization)
	resp, err := t.client.Do(req)
	if err != nil {
		r, err := t.failure(err, subject)
		return nil, r, err
	}
	return resp, Result{}, nil
}

// failure returns the Result of a request to subject that failed with err,
// or the error of the caller's context's end. It never reads err's text,
// which may quote what a server sent.
func (t *test) failure(err error, subject string) (Result, error) {
	if t.parent.Err() != nil {
		return Result{}, fmt.Errorf("registries: test %s: %w", t.url.host, context.Cause(t.parent))
	}
	switch {
	case errors.Is(err, egress.ErrNotAllowed):
		return result(CodeAddressNotAllowed, subject+" is at an address that tests don't connect to: "+
			egress.NotAllowed), nil
	case errors.Is(err, errTooManyRedirects):
		return result(CodeUnexpectedResponse,
			subject+" redirected the master more than "+strconv.Itoa(MaxRedirects)+" times"), nil
	case errors.Is(err, errInsecureRedirect):
		return result(CodeUnexpectedResponse, subject+" redirected the master from https:// to http://"), nil
	case isDNS(err) && isTimeout(err):
		return result(CodeTimeout, "the DNS lookup of the host of "+subject+" timed out"), nil
	case t.ctx.Err() != nil || isTimeout(err):
		return result(CodeTimeout, "the test didn't finish within "+t.timeout.String()+": "+
			subject+" didn't answer in time"), nil
	case t.tlsFailed.Load():
		return result(CodeTLSError, tlsFailure(err, subject)), nil
	case isDNS(err):
		return result(CodeUnreachable, "the host of "+subject+" doesn't resolve"), nil
	case errors.Is(err, syscall.ECONNREFUSED):
		return result(CodeUnreachable, subject+" refused the connection: nothing listens on the port"), nil
	case isDial(err):
		return result(CodeUnreachable, "the master can't connect to "+subject), nil
	}
	return result(CodeUnexpectedResponse, subject+" closed the connection, or didn't answer with HTTP"), nil
}

// tlsFailure returns the message of a TLS handshake with subject that
// failed with err.
func tlsFailure(err error, subject string) string {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "the certificate of " + subject + " isn't valid for its host, " +
			"or a CA that the master trusts didn't issue it"
	}
	// net/http reports a handshake that a server answered with HTTP as
	// http.ErrSchemeMismatch, and other answers that aren't TLS as a
	// tls.RecordHeaderError.
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok || errors.Is(err, http.ErrSchemeMismatch) {
		return subject + " didn't answer with TLS: it may serve http:// only"
	}
	return "the TLS handshake with " + subject + " failed"
}

// isTimeout reports whether err is a network operation that timed out.
func isTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// isDNS reports whether err is a failed lookup of a DNS name.
func isDNS(err error) bool {
	_, ok := errors.AsType[*net.DNSError](err)
	return ok
}

// isDial reports whether err is a connection that failed.
func isDial(err error) bool {
	oe, ok := errors.AsType[*net.OpError](err)
	return ok && oe.Op == "dial"
}

// result returns the Result with the code and the message.
func result(code, message string) Result {
	return Result{Code: code, Message: message}
}

// basicAuth returns the value of the Authorization header that sends the
// username and the password with basic authentication. It's a string,
// which nothing can wipe, as net/http takes no other; the buffers that it
// builds it in are wiped, and the password is in no other string.
func basicAuth(username string, password []byte) string {
	const prefix = "Basic "
	plain := make([]byte, 0, len(username)+1+len(password))
	plain = append(append(append(plain, username...), ':'), password...)
	encoded := make([]byte, len(prefix)+base64.StdEncoding.EncodedLen(len(plain)))
	copy(encoded, prefix)
	base64.StdEncoding.Encode(encoded[len(prefix):], plain)
	header := string(encoded)
	clear(plain)
	clear(encoded)
	return header
}

// bearer returns the parameters of the first Bearer challenge of the
// WWW-Authenticate headers, by their names in lower case, and whether there
// is one.
func bearer(headers []string) (map[string]string, bool) {
	for _, h := range headers {
		for _, c := range parseChallenges(h) {
			if c.scheme == "bearer" {
				return c.params, true
			}
		}
	}
	return nil, false
}

// challenge is a challenge of a WWW-Authenticate header (RFC 9110,
// §11.6.1): its scheme and its parameters, by their names, in lower case.
type challenge struct {
	scheme string
	params map[string]string
}

// token68 is the token68 that a challenge may have instead of parameters,
// up to the comma or the end that follows it.
var token68 = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*[ \t]*(,|$)`)

// parseChallenges parses the challenges of a WWW-Authenticate header's
// value: each a scheme, then a token68 or parameters, name=value with the
// value a token or a quoted string, after commas. It stops at what it can't
// parse, with the challenges before it.
func parseChallenges(h string) []challenge {
	var challenges []challenge
	s := h
	for {
		s = strings.TrimLeft(s, " \t,")
		name, rest := cutToken(s)
		if name == "" {
			return challenges
		}
		value, isParam := strings.CutPrefix(strings.TrimLeft(rest, " \t"), "=")
		if !isParam || len(challenges) == 0 {
			challenges = append(challenges, challenge{scheme: lowerASCII(name), params: map[string]string{}})
			s = strings.TrimLeft(rest, " \t")
			if m := token68.FindString(s); m != "" {
				s = s[len(m):]
			}
			continue
		}
		v, rest, ok := cutValue(strings.TrimLeft(value, " \t"))
		if !ok {
			return challenges
		}
		challenges[len(challenges)-1].params[lowerASCII(name)] = v
		s = rest
	}
}

// cutValue cuts a parameter's value, a token or a quoted string, from the
// start of s, and returns it, unquoted, the rest of s, and whether there
// was one.
func cutValue(s string) (value, rest string, ok bool) {
	if !strings.HasPrefix(s, `"`) {
		value, rest = cutToken(s)
		return value, rest, value != ""
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '"':
			return b.String(), s[i+1:], true
		case '\\':
			if i++; i == len(s) {
				return "", "", false
			}
		}
		b.WriteByte(s[i])
	}
	return "", "", false
}

// cutToken cuts a token (RFC 9110, §5.6.2) from the start of s, and returns
// it, or "" when s doesn't start with one, and the rest of s.
func cutToken(s string) (token, rest string) {
	i := strings.IndexFunc(s, func(r rune) bool { return !isTokenChar(r) })
	if i < 0 {
		return s, ""
	}
	return s[:i], s[i:]
}

// isTokenChar reports whether r is a character of a token (RFC 9110,
// §5.6.2).
func isTokenChar(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		strings.ContainsRune("!#$%&'*+-.^_`|~", r)
}
