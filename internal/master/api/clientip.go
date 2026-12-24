package api

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/ids"
)

// peerAddr returns the address of the connection's peer, from a request's
// RemoteAddr, or the zero Addr when it doesn't parse. An IPv4-mapped IPv6
// address becomes the IPv4 address, and a zone is dropped, so that the
// address compares as the trusted proxies' prefixes expect.
func peerAddr(remoteAddr string) netip.Addr {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return normalize(ap.Addr())
	}
	if addr, err := netip.ParseAddr(remoteAddr); err == nil {
		return normalize(addr)
	}
	return netip.Addr{}
}

func normalize(addr netip.Addr) netip.Addr {
	return addr.Unmap().WithZone("")
}

// trusted reports whether addr is in one of the trusted proxies' networks.
func trusted(addr netip.Addr, proxies []netip.Prefix) bool {
	if !addr.IsValid() {
		return false
	}
	for _, p := range proxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// clientIP returns the client's address. It's the peer's, unless the peer is
// a trusted proxy. Then X-Forwarded-For, whose values xff are, gives it: each
// proxy appends the address it got the request from, so the entries are read
// from the right, past those of trusted proxies, and the first untrusted one
// is the client's. The entries to its left are the client's to choose, and
// count for nothing.
//
// An entry that doesn't parse stops the walk at the last address read. When
// every entry is a trusted proxy's, the leftmost is the client's.
func clientIP(peer netip.Addr, xff []string, proxies []netip.Prefix) netip.Addr {
	if !trusted(peer, proxies) {
		return peer
	}
	var entries []string
	for _, v := range xff {
		entries = append(entries, strings.Split(v, ",")...)
	}
	client := peer
	for _, entry := range slices.Backward(entries) {
		addr, err := netip.ParseAddr(strings.TrimSpace(entry))
		if err != nil {
			break
		}
		client = normalize(addr)
		if !trusted(client, proxies) {
			break
		}
	}
	return client
}

// maxRequestIDLen is the length limit of a request ID from a trusted proxy.
const maxRequestIDLen = 128

// requestID returns the ID of a request: the X-Request-ID of a trusted
// proxy, whose values are given, when it's one header of 1 to 128 visible
// ASCII characters, and a new ID otherwise.
func requestID(values []string, fromTrustedProxy bool) string {
	if fromTrustedProxy && len(values) == 1 && validRequestID(values[0]) {
		return values[0]
	}
	return ids.New()
}

func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := range len(id) {
		if id[i] < 0x21 || id[i] > 0x7e {
			return false
		}
	}
	return true
}
