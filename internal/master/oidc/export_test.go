package oidc

import (
	"crypto/x509"
	"net/netip"
	"time"

	"github.com/analitika-tech/mylab/internal/master/egress"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) { s.now = now }

// AllowLoopback makes s connect to loopback addresses too, where the tests'
// providers listen, and trust rootCAs. The other addresses that the guard
// refuses, such as link-local ones, stay refused.
func AllowLoopback(s *Service, rootCAs *x509.CertPool) {
	s.client = guardedClient(func(a netip.Addr) bool { return a.Unmap().IsLoopback() || egress.Allowed(a) }, rootCAs, s.Log)
}

// Guarded makes s connect as it does in production, trusting rootCAs, with
// what it knows of the providers so far.
func Guarded(s *Service, rootCAs *x509.CertPool) {
	s.client = guardedClient(egress.Allowed, rootCAs, s.Log)
}

// DropDiscovery makes s forget the discovery documents.
func DropDiscovery(s *Service) {
	s.discoveredMu.Lock()
	defer s.discoveredMu.Unlock()
	clear(s.discovered)
}
