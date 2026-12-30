package oidc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"time"

	goidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/egress"
)

const (
	// requestTimeout bounds each request to a provider.
	requestTimeout = 10 * time.Second
	// maxAnswerBytes is the size of the largest answer of a provider that
	// the master reads, and of its headers.
	maxAnswerBytes = 1 << 20
	// discoveryTTL is how long a discovery document is used. The keys that
	// sign the ID tokens are fetched again as soon as a token names a new
	// one.
	discoveryTTL = time.Hour
)

// errNotHTTPS is a request to a provider that isn't over HTTPS.
var errNotHTTPS = errors.New("oidc: the URL isn't https")

// guardedClient returns the client of every request to a provider: of the
// discovery documents, the keys and the tokens. It trusts rootCAs, or the
// system's CAs when it's nil. It speaks only HTTPS, connects to no proxy,
// and only to the addresses that allowed accepts, checked for each
// connection, after the DNS lookup; it follows no redirect, and bounds the
// time and the size of each answer. It logs a request that fails to connect
// in the master's own words, since the libraries' errors lose the reason.
func guardedClient(allowed func(netip.Addr) bool, rootCAs *x509.CertPool, log *slog.Logger) *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		Transport: guardedTransport{log: log, next: &http.Transport{
			Proxy:                  nil,
			DialContext:            egress.Dialer(allowed).DialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: rootCAs},
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxAnswerBytes,
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type guardedTransport struct {
	next http.RoundTripper
	log  *slog.Logger
}

func (t guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errNotHTTPS
	}
	res, err := t.next.RoundTrip(r)
	if err != nil {
		t.log.Warn("a request to an OpenID Connect provider failed", "host", r.URL.Host, "path", r.URL.Path,
			"reason", egress.Describe(err, requestTimeout))
		return nil, err
	}
	res.Body = http.MaxBytesReader(nil, res.Body, maxAnswerBytes)
	return res, nil
}

// discovery is a provider's discovery document.
type discovery struct {
	*goidc.Provider
	endpoint oauth2.Endpoint
	at       time.Time
}

// discoveryError is a provider that the master can't use, with why, in its
// own words.
type discoveryError struct {
	problem string
	// unreachable is a provider that didn't answer.
	unreachable bool
}

func (e *discoveryError) Error() string { return "oidc: discovery: " + e.problem }

// discover returns the discovery document of the issuer, from the cache, or
// fetched and checked. What's wrong with it is a *discoveryError.
func (s *Service) discover(ctx context.Context, issuer string) (discovery, error) {
	now := s.now()
	s.discoveredMu.Lock()
	d, ok := s.discovered[issuer]
	s.discoveredMu.Unlock()
	if ok && now.Sub(d.at) < discoveryTTL {
		return d, nil
	}
	p, err := goidc.NewProvider(goidc.ClientContext(ctx, s.client), issuer)
	if err != nil {
		if ctx.Err() != nil {
			return discovery{}, ctx.Err()
		}
		if m, ok := errors.AsType[*goidc.IssuerMismatchError](err); ok {
			return discovery{}, &discoveryError{problem: "its discovery document names another issuer, " +
				quoted(m.Discovered) + ": give exactly that one, if it's the provider's"}
		}
		if _, ok := errors.AsType[*url.Error](err); ok {
			return discovery{}, &discoveryError{problem: egress.Describe(err, requestTimeout), unreachable: true}
		}
		return discovery{}, &discoveryError{problem: "it has no valid discovery document at " +
			"/.well-known/openid-configuration below it"}
	}
	d, err = checkDiscovery(p)
	if err != nil {
		return discovery{}, err
	}
	d.at = now
	s.discoveredMu.Lock()
	defer s.discoveredMu.Unlock()
	// Issuers that no provider has any more go with their documents.
	for i, old := range s.discovered {
		if now.Sub(old.at) >= discoveryTTL {
			delete(s.discovered, i)
		}
	}
	s.discovered[issuer] = d
	return d, nil
}

// forget has the next discover fetch the issuer's document again.
func (s *Service) forget(issuer string) {
	s.discoveredMu.Lock()
	defer s.discoveredMu.Unlock()
	delete(s.discovered, issuer)
}

// checkDiscovery checks that the master can sign users in through the
// provider: that its endpoints are at https URLs, and that it doesn't
// say that it lacks PKCE with S256, or both ways to send a client secret.
func checkDiscovery(p *goidc.Provider) (discovery, error) {
	var doc struct {
		JWKS       string   `json:"jwks_uri"`
		Challenges []string `json:"code_challenge_methods_supported"`
		Auth       []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := p.Claims(&doc); err != nil {
		return discovery{}, &discoveryError{problem: "its discovery document is malformed"}
	}
	endpoint := p.Endpoint()
	for _, e := range []struct{ name, url string }{
		{"authorization_endpoint", endpoint.AuthURL}, {"token_endpoint", endpoint.TokenURL}, {"jwks_uri", doc.JWKS},
	} {
		if u, err := url.Parse(e.url); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return discovery{}, &discoveryError{problem: "the " + e.name + " of its discovery document isn't an https URL"}
		}
	}
	if len(doc.Challenges) > 0 && !slices.Contains(doc.Challenges, "S256") {
		return discovery{}, &discoveryError{problem: "it doesn't support PKCE with S256"}
	}
	// Set, so that no code is sent twice to find out. Without the list, it's
	// client_secret_basic (OpenID Connect Discovery 1.0, section 3).
	switch {
	case len(doc.Auth) == 0 || slices.Contains(doc.Auth, "client_secret_basic"):
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	case slices.Contains(doc.Auth, "client_secret_post"):
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	default:
		return discovery{}, &discoveryError{problem: "it takes a client secret neither with client_secret_basic nor with client_secret_post"}
	}
	return discovery{Provider: p, endpoint: endpoint}, nil
}

// quoted quotes what a provider sent, cut to a length that fits a message.
func quoted(s string) string {
	const most = 200
	if len(s) > most {
		s = s[:most] + "…"
	}
	return strconv.QuoteToASCII(s)
}

// discoveryFailed returns the answer to an admin whose provider discover
// refused with err.
func discoveryFailed(err error) error {
	d, ok := errors.AsType[*discoveryError](err)
	if !ok {
		return err
	}
	return apperr.New(apperr.Validation, "oidc_discovery_failed", "the master can't use the issuer: "+d.problem).
		WithDetails(apperr.Detail{Location: "body.issuer", Message: d.problem})
}
