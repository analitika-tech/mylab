package vitals

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/analitika-tech/mylab/protocol"
)

// NetInterface is a network interface, as the host lists it.
type NetInterface struct {
	Name string
	// MAC is its hardware address, "" without one, such as lo's.
	MAC string
	// Up is the interface's flag; Loopback too.
	Up, Loopback bool
	// Addresses are its addresses, with their prefix lengths.
	Addresses []netip.Prefix
}

// hostInterfaces lists the host's interfaces, but veths, with their
// addresses.
func hostInterfaces() ([]NetInterface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]NetInterface, 0, len(ifs))
	for _, i := range ifs {
		if veth(i.Name) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return nil, fmt.Errorf("the addresses of %s: %w", i.Name, err)
		}
		ni := NetInterface{Name: i.Name, MAC: i.HardwareAddr.String(), Up: i.Flags&net.FlagUp != 0,
			Loopback: i.Flags&net.FlagLoopback != 0}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ones, _ := ipn.Mask.Size()
			ni.Addresses = append(ni.Addresses, netip.PrefixFrom(ip.Unmap(), ones))
		}
		out = append(out, ni)
	}
	return out, nil
}

// veth reports whether the interface is a veth: a container's link, which
// has no address on the host, and which the vitals leave out.
func veth(name string) bool {
	return strings.HasPrefix(name, "veth")
}

// kindOf returns the interface's kind: loopback, docker for Docker's
// bridges (docker0, docker_gwbridge and the user-defined br-*) on a host
// with Docker, or host.
func kindOf(name string, loopback, docker bool) string {
	switch {
	case loopback || name == "lo":
		return protocol.InterfaceLoopback
	case docker && (name == "docker0" || name == "docker_gwbridge" || strings.HasPrefix(name, "br-")):
		return protocol.InterfaceDocker
	default:
		return protocol.InterfaceHost
	}
}

// kindRank orders the kinds: host, then docker, then loopback.
func kindRank(kind string) int {
	switch kind {
	case protocol.InterfaceHost:
		return 0
	case protocol.InterfaceDocker:
		return 1
	default:
		return 2
	}
}

// interfaces returns the report's interfaces: the list's, but veths, in the
// order host, docker, loopback, each by name, with their rates, from the
// counters, since the previous ones, over the seconds. Docker's bridges
// are of the docker kind only on a host with Docker. It keeps at most
// protocol.MaxInterfaces, and protocol.MaxInterfaceAddresses addresses of
// each, IPv4 first, and returns how many interfaces it left out.
func interfaces(list []NetInterface, prev, cur map[string]netBytes, seconds float64, docker bool) ([]protocol.Interface, int) {
	out := make([]protocol.Interface, 0, len(list))
	for _, ni := range list {
		if veth(ni.Name) {
			continue
		}
		addrs := slices.Clone(ni.Addresses)
		slices.SortStableFunc(addrs, func(a, b netip.Prefix) int {
			return cmp.Compare(family(a), family(b))
		})
		i := protocol.Interface{Name: ni.Name, MAC: ni.MAC, Kind: kindOf(ni.Name, ni.Loopback, docker), Up: ni.Up,
			Addresses: make([]string, 0, min(len(addrs), protocol.MaxInterfaceAddresses))}
		for _, a := range addrs[:min(len(addrs), protocol.MaxInterfaceAddresses)] {
			i.Addresses = append(i.Addresses, a.String())
		}
		if c, ok := cur[ni.Name]; ok && seconds > 0 {
			if p, ok := prev[ni.Name]; ok {
				i.RxBytesPerSec, i.TxBytesPerSec = rate(p.rx, c.rx, seconds), rate(p.tx, c.tx, seconds)
			}
		}
		out = append(out, i)
	}
	slices.SortFunc(out, func(a, b protocol.Interface) int {
		return cmp.Or(cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)), strings.Compare(a.Name, b.Name))
	})
	omitted := max(len(out)-protocol.MaxInterfaces, 0)
	return out[:len(out)-omitted], omitted
}

// family is 4 for an IPv4 address, and 6 for an IPv6 one.
func family(p netip.Prefix) int {
	if p.Addr().Is4() {
		return 4
	}
	return 6
}
