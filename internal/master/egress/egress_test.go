package egress_test

import (
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/egress"
)

func TestAllowed(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "127.255.255.254", "::1", "::ffff:127.0.0.1",
		"169.254.169.254", "169.254.0.1", "fe80::1", "fe80::1%en0", "::ffff:169.254.169.254",
		"224.0.0.1", "239.255.255.250", "ff02::1", "ff05::1:3",
		"0.0.0.0", "::", "0.1.2.3", "0.255.255.255", "::ffff:0.1.2.3",
		"fd00:ec2::254", "fd00:ec2::254%eth0", "100.100.100.200", "::ffff:100.100.100.200",
	} {
		if egress.Allowed(netip.MustParseAddr(s)) {
			t.Errorf("Allowed(%s) = true, want false", s)
		}
	}
	// Private addresses are allowed: internal registries and chat servers are normal.
	for _, s := range []string{
		"10.0.0.1", "172.16.0.1", "192.168.1.1", "100.64.0.1", "100.100.100.199", "100.100.100.201",
		"1.0.0.0", "8.8.8.8", "128.0.0.1", "169.255.0.1", "::ffff:10.0.0.1",
		"fd00:ec2::253", "fd00:ec2::255", "fc00::1", "2001:db8::1",
	} {
		if !egress.Allowed(netip.MustParseAddr(s)) {
			t.Errorf("Allowed(%s) = false, want true", s)
		}
	}
}

// The dialer refuses an address that its check refuses, after the lookup,
// and connects to the others.
func TestDialer(t *testing.T) {
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if _, err := egress.Dialer(egress.Allowed).DialContext(t.Context(), "tcp", ln.Addr().String()); !errors.Is(err, egress.ErrNotAllowed) {
		t.Errorf("a dial of %s: %v, want ErrNotAllowed", ln.Addr(), err)
	}
	if _, err := egress.Dialer(egress.Allowed).DialContext(t.Context(), "tcp", "localhost:1"); !errors.Is(err, egress.ErrNotAllowed) {
		t.Errorf("a dial of localhost: %v, want ErrNotAllowed", err)
	}
	conn, err := egress.Dialer(func(netip.Addr) bool { return true }).DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("a dial that's allowed: %v", err)
	}
	_ = conn.Close()
}
