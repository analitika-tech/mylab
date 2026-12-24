// Package egress guards the master's own connections to the URLs that users
// give it (DESIGN §6.4): a registry's, which its test signs in to (REG-02),
// and an alert notification's webhook (ALR-03). They connect to no
// loopback, link-local, multicast or unspecified address, none of
// 0.0.0.0/8, and no cloud's metadata service, all of which such a URL never
// needs but the master's own host and network have; private addresses are
// allowed, since internal registries and chat servers are normal. The check
// runs for each connection, after the DNS lookup, so that a name can't
// resolve to another address after a check.
package egress

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
)

// ErrNotAllowed is a connection to an address that Allowed refuses.
var ErrNotAllowed = errors.New("egress: the master doesn't connect to the address")

// NotAllowed describes the addresses that Allowed refuses, for messages.
const NotAllowed = "a loopback, link-local, multicast or unspecified address, one of 0.0.0.0/8, or a cloud's " +
	"metadata service"

var (
	// thisNetwork is 0.0.0.0/8, whose addresses some systems connect to as
	// the host itself.
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// metadataServices are the addresses of the clouds' metadata services
	// that aren't link-local: AWS's IPv6 one and Alibaba Cloud's. The
	// others are at link-local addresses, such as 169.254.169.254.
	metadataServices = []netip.Addr{
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("100.100.100.200"),
	}
)

// Allowed reports whether the master may connect to the address: not to a
// loopback, link-local, multicast or unspecified address, nor to one of
// 0.0.0.0/8, nor to a cloud's metadata service. An IPv4 address mapped to
// IPv6 counts as itself. Private addresses are allowed.
func Allowed(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsMulticast() && !a.IsUnspecified() &&
		!thisNetwork.Contains(a) && !slices.Contains(metadataServices, a)
}

// Dialer returns a dialer that connects only to the addresses that allowed
// accepts, such as Allowed, which it checks for each connection, after the
// DNS lookup. A refused connection fails with ErrNotAllowed.
func Dialer(allowed func(netip.Addr) bool) *net.Dialer {
	return &net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allowed(ap.Addr()) {
				return ErrNotAllowed
			}
			return nil
		},
	}
}
