package registries

import (
	"context"
	"crypto/x509"
	"net/netip"
	"time"

	"github.com/analitika-tech/myLab/internal/master/egress"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// AllowLoopback makes the tests of s connect to loopback addresses too,
// where the tests' servers listen, trust rootCAs, and end after timeout.
// The other addresses that tests don't connect to, such as link-local
// ones, stay refused.
func AllowLoopback(s *Service, rootCAs *x509.CertPool, timeout time.Duration) {
	s.checker = checker{
		allowed: func(a netip.Addr) bool { return a.Unmap().IsLoopback() || egress.Allowed(a) },
		timeout: timeout,
		rootCAs: rootCAs,
	}
}

// Timeout returns how long the tests of s may take.
func Timeout(s *Service) time.Duration {
	return s.checker.timeout
}

// MaxBodyBytes is the size of the largest body of an answer that a test
// reads.
const MaxBodyBytes = maxBodyBytes

var (
	// Bearer returns the parameters of the first Bearer challenge of
	// WWW-Authenticate headers.
	Bearer = bearer
	// BasicAuth returns the Authorization header of basic authentication.
	BasicAuth = basicAuth
)

// URL is a registry's URL, parsed.
type URL struct {
	// URL is the URL as the master stores it.
	URL string
	// Host is the host that the registry has.
	Host string
	// Base is the root of the registry's API, without a trailing slash.
	Base     string
	Insecure bool
}

// ParseURL parses s, a registry's URL, as Create does.
func ParseURL(s string) (URL, error) {
	u, err := parseURL(s, "body.url")
	if err != nil {
		return URL{}, err
	}
	return URL{URL: u.url, Host: u.host, Base: u.base(), Insecure: u.insecure()}, nil
}

// Failure returns the Result of a request to the registry at
// registry.example that failed with err, during a test whose caller is
// still waiting, and whose deadline has passed when late.
func Failure(err error, late bool) Result {
	parent := context.Background()
	ctx := parent
	if late {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(parent, time.Time{})
		defer cancel()
	}
	t := &test{parent: parent, ctx: ctx, url: registryURL{host: "registry.example", hostport: "registry.example"},
		timeout: TestTimeout}
	r, _ := t.failure(err, "the registry at registry.example")
	return r
}
