package vitals_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
)

// devLine is a line of /proc/net/dev with the interface's bytes.
func devLine(name string, rx, tx uint64) string {
	return fmt.Sprintf("%6s: %d 10 0 0 0 0 0 0 %d 10 0 0 0 0 0 0\n", name, rx, tx)
}

// devHeader is /proc/net/dev's header.
const devHeader = "Inter-|   Receive                                                |  Transmit\n" +
	" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"

// labInterfaces are a lab VM's interfaces, as the host lists them, out of
// order, with a veth.
func labInterfaces() []vitals.NetInterface {
	return []vitals.NetInterface{
		{Name: "lo", Up: true, Loopback: true, Addresses: []netip.Prefix{
			netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("127.0.0.1/8")}},
		{Name: "docker_gwbridge", MAC: "02:42:0a:00:00:01", Up: true,
			Addresses: []netip.Prefix{netip.MustParsePrefix("172.18.0.1/16")}},
		{Name: "veth1a2b3c4", MAC: "6e:1f:00:00:00:01", Up: true},
		{Name: "eth0", MAC: "02:42:0a:d5:00:0b", Up: true, Addresses: []netip.Prefix{
			netip.MustParsePrefix("fe80::42:aff:fed5:b/64"), netip.MustParsePrefix("10.213.0.11/24")}},
		{Name: "docker0", MAC: "02:42:ac:11:00:01", Addresses: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
		{Name: "br-5f1e2d3c4b5a", MAC: "02:42:ac:12:00:01", Up: true},
		{Name: "eth1", MAC: "02:42:0a:d6:00:0b", Up: true},
	}
}

// labDev writes /proc/net/dev for the lab's interfaces: what eth0 and
// eth1 received and sent, and the bridges, the veth and lo each the same.
func labDev(p *proc, eth0rx, eth0tx, bridges uint64) {
	p.write("net/dev", devHeader+devLine("lo", bridges, bridges)+devLine("eth0", eth0rx, eth0tx)+
		devLine("eth1", 100, 100)+devLine("docker0", bridges, bridges)+devLine("docker_gwbridge", bridges, bridges)+
		devLine("br-5f1e2d3c4b5a", bridges, bridges)+devLine("veth1a2b3c4", bridges, bridges))
}

// The interfaces are host, then docker, then loopback, each by name,
// without the veths, with their addresses, IPv4 first, and their rates;
// network sums only the host interfaces, so that a container's traffic
// through Docker's bridges and its veth isn't counted again.
func TestInterfaces(t *testing.T) {
	p := newProc(t)
	labDev(p, 1000, 500, 0)
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	col := vitals.New(vitals.Options{Proc: p.dir, Now: c.Now, Docker: docker{},
		Statfs:     func(string) (vitals.Space, error) { return vitals.Space{}, nil },
		Interfaces: func() ([]vitals.NetInterface, error) { return labInterfaces(), nil }})
	col.Prime()
	c.now = c.now.Add(10 * time.Second)
	// A container downloads 100 kB: eth0, the bridge and the veth each
	// see it.
	labDev(p, 101000, 3000, 100000)
	r := col.Collect(t.Context())
	if len(r.Errors) != 0 {
		t.Errorf("errors: %+v", r.Errors)
	}
	want := []protocol.Interface{
		{Name: "eth0", MAC: "02:42:0a:d5:00:0b", Kind: "host", Up: true,
			Addresses: []string{"10.213.0.11/24", "fe80::42:aff:fed5:b/64"}, RxBytesPerSec: 10000, TxBytesPerSec: 250},
		{Name: "eth1", MAC: "02:42:0a:d6:00:0b", Kind: "host", Up: true, Addresses: []string{}},
		{Name: "br-5f1e2d3c4b5a", MAC: "02:42:ac:12:00:01", Kind: "docker", Up: true, Addresses: []string{},
			RxBytesPerSec: 10000, TxBytesPerSec: 10000},
		{Name: "docker0", MAC: "02:42:ac:11:00:01", Kind: "docker", Addresses: []string{"172.17.0.1/16"},
			RxBytesPerSec: 10000, TxBytesPerSec: 10000},
		{Name: "docker_gwbridge", MAC: "02:42:0a:00:00:01", Kind: "docker", Up: true, Addresses: []string{"172.18.0.1/16"},
			RxBytesPerSec: 10000, TxBytesPerSec: 10000},
		{Name: "lo", Kind: "loopback", Up: true, Addresses: []string{"127.0.0.1/8", "::1/128"},
			RxBytesPerSec: 10000, TxBytesPerSec: 10000},
	}
	if !equalInterfaces(r.Interfaces, want) {
		t.Errorf("the interfaces are\n%+v\nwant\n%+v", r.Interfaces, want)
	}
	if r.InterfacesOmitted == nil || *r.InterfacesOmitted != 0 {
		t.Errorf("interfaces_omitted = %v, want 0", r.InterfacesOmitted)
	}
	// eth0's traffic, once: not the bridges', the veth's or lo's.
	if *r.Network != (protocol.Network{RxBytesPerSec: 10000, TxBytesPerSec: 250}) {
		t.Errorf("network = %+v, want eth0's", *r.Network)
	}
}

// Without Docker, bridges named as Docker's are host interfaces: Docker's
// interfaces are its part of the vitals (WRK-08). The network's sum still
// leaves them out.
func TestInterfacesWithoutDocker(t *testing.T) {
	p := newProc(t)
	labDev(p, 1000, 500, 0)
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	col := vitals.New(vitals.Options{Proc: p.dir, Now: c.Now, Docker: docker{absent: true},
		Statfs:     func(string) (vitals.Space, error) { return vitals.Space{}, nil },
		Interfaces: func() ([]vitals.NetInterface, error) { return labInterfaces(), nil }})
	col.Prime()
	c.now = c.now.Add(10 * time.Second)
	labDev(p, 101000, 3000, 100000)
	r := col.Collect(t.Context())
	for _, i := range r.Interfaces {
		if i.Kind == "docker" {
			t.Errorf("%s is of the docker kind on a host without Docker", i.Name)
		}
	}
	if *r.Network != (protocol.Network{RxBytesPerSec: 10000, TxBytesPerSec: 250}) {
		t.Errorf("network = %+v, want eth0's", *r.Network)
	}
}

func equalInterfaces(a, b []protocol.Interface) bool {
	return slices.EqualFunc(a, b, func(x, y protocol.Interface) bool {
		return x.Name == y.Name && x.MAC == y.MAC && x.Kind == y.Kind && x.Up == y.Up &&
			slices.Equal(x.Addresses, y.Addresses) && x.RxBytesPerSec == y.RxBytesPerSec && x.TxBytesPerSec == y.TxBytesPerSec
	})
}

// When the interface list fails, or /proc/net/dev does, the interfaces are
// null, and errors says why; the rest of the report stays.
func TestInterfacesFail(t *testing.T) {
	p := newProc(t)
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	col := vitals.New(vitals.Options{Proc: p.dir, Now: c.Now, Docker: docker{},
		Statfs: func(string) (vitals.Space, error) { return vitals.Space{}, nil },
		Interfaces: func() ([]vitals.NetInterface, error) {
			return nil, errors.New("netlink: permission denied")
		}})
	col.Prime()
	r := col.Collect(t.Context())
	if r.Interfaces != nil || r.InterfacesOmitted != nil || r.Network == nil || r.CPU == nil ||
		len(r.Errors) != 1 || r.Errors[0] != (protocol.CollectorError{Collector: "interfaces", Message: "netlink: permission denied"}) {
		t.Errorf("a failed interface list gives %+v", r)
	}

	p.write("net/dev", devHeader+"  eth0: x 10 0 0 0 0 0 0 y 10 0 0 0 0 0 0\n")
	col = vitals.New(vitals.Options{Proc: p.dir, Now: c.Now, Docker: docker{},
		Statfs:     func(string) (vitals.Space, error) { return vitals.Space{}, nil },
		Interfaces: func() ([]vitals.NetInterface, error) { return labInterfaces(), nil }})
	r = col.Collect(t.Context())
	failed := map[string]bool{}
	for _, e := range r.Errors {
		failed[e.Collector] = true
	}
	if r.Interfaces != nil || r.InterfacesOmitted != nil || r.Network != nil || !failed["interfaces"] || !failed["network"] {
		t.Errorf("a bad /proc/net/dev gives %+v", r)
	}
}

// The largest possible report, with the most interfaces, the most
// addresses and the longest names, MACs, addresses and rates, and the most
// filesystems and missing volumes, with the longest paths (#204), stays
// under protocol.MaxTelemetryReportBytes: what's over the bounds is left
// out, and interfaces_omitted counts the interfaces.
func TestLargestReport(t *testing.T) {
	p := newProc(t)
	long := func(prefix string, i int) string {
		return fmt.Sprintf("%s/%0*d", prefix, protocol.MaxStoragePathBytes-len(prefix)-1, i)
	}
	mounts := []string{"22 1 8:1 / / rw - ext4 " + long("/dev/disk/by-id", 0) + " rw"}
	var volumes []vitals.BindVolume
	for i := range protocol.MaxFilesystems + 2 {
		mounts = append(mounts, fmt.Sprintf("%d 22 8:%d / %s rw - ext4 %s rw", 30+i, 30+i, long("/srv", i),
			long("/dev/disk/by-id", i+1)))
		// Too long: left out.
		mounts = append(mounts, fmt.Sprintf("%d 22 9:%d / %s0 rw - ext4 /dev/sdz rw", 60+i, 60+i, long("/srv", i)))
	}
	for i := range protocol.MaxMissingVolumes + 2 {
		name := fmt.Sprintf("%0*d", protocol.MaxStoragePathBytes, i)
		volumes = append(volumes, vitals.BindVolume{Name: name, Stack: name, Device: long("/srv/gone", i)})
	}
	p.mounts(mounts...)
	var list []vitals.NetInterface
	dev := devHeader
	for i := range protocol.MaxInterfaces + 5 {
		// IFNAMSIZ: 15 characters; a hardware address: 32 bytes.
		name := fmt.Sprintf("eth%012d", i)
		ni := vitals.NetInterface{Name: name, MAC: strings.TrimSuffix(strings.Repeat("ff:", 32), ":"), Up: true}
		for a := range protocol.MaxInterfaceAddresses + 3 {
			ni.Addresses = append(ni.Addresses,
				netip.MustParsePrefix(fmt.Sprintf("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ff%02x/128", a)))
		}
		list = append(list, ni)
		dev += devLine(name, 0, 0)
	}
	p.write("net/dev", dev)
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	count := 0
	restarts := func() ([]vitals.ContainerRestarts, error) {
		var out []vitals.ContainerRestarts
		for i := range protocol.MaxRestartingContainers + 2 {
			out = append(out, vitals.ContainerRestarts{ID: fmt.Sprintf("%064x", i), Count: count,
				Name: fmt.Sprintf("%0*d", protocol.MaxStoragePathBytes, i)})
		}
		count += protocol.RestartingCount
		return out, nil
	}
	col := vitals.New(vitals.Options{Proc: p.dir, Now: c.Now,
		Docker: docker{dataRoot: long("/srv", 99), volumes: volumes, restarts: restarts},
		Statfs: func(path string) (vitals.Space, error) {
			return vitals.Space{Total: math.MaxUint64, Used: math.MaxUint64, Free: math.MaxUint64}, nil
		},
		Stat:       func(string) error { return fs.ErrNotExist },
		Interfaces: func() ([]vitals.NetInterface, error) { return list, nil }})
	col.Prime()
	col.WatchRestarts(true)
	if r := col.Collect(t.Context()); r.RestartingContainers == nil || len(r.RestartingContainers) != 0 {
		t.Errorf("the first report names the containers %+v, want none", r.RestartingContainers)
	}
	// The largest counters, over a nanosecond: the longest rates.
	dev = devHeader
	for _, ni := range list {
		dev += devLine(ni.Name, math.MaxUint64, math.MaxUint64)
	}
	p.write("net/dev", dev)
	c.now = c.now.Add(time.Nanosecond)
	r := col.Collect(t.Context())
	if len(r.Interfaces) != protocol.MaxInterfaces || r.InterfacesOmitted == nil || *r.InterfacesOmitted != 5 {
		t.Fatalf("%d interfaces, %v omitted", len(r.Interfaces), r.InterfacesOmitted)
	}
	for _, i := range r.Interfaces {
		if len(i.Addresses) != protocol.MaxInterfaceAddresses || i.RxBytesPerSec < 1e27 {
			t.Errorf("%s has %d addresses, and %v B/s", i.Name, len(i.Addresses), i.RxBytesPerSec)
		}
	}
	if r.Interfaces[0].Name != "eth000000000000" || r.Interfaces[15].Name != "eth000000000015" {
		t.Errorf("the interfaces kept are %s to %s, not the first ones by name", r.Interfaces[0].Name, r.Interfaces[15].Name)
	}
	if len(r.Filesystems) != protocol.MaxFilesystems || len(r.MissingVolumes) != protocol.MaxMissingVolumes {
		t.Errorf("%d filesystems, %d missing volumes", len(r.Filesystems), len(r.MissingVolumes))
	}
	if len(r.RestartingContainers) != protocol.MaxRestartingContainers {
		t.Errorf("%d restarting containers", len(r.RestartingContainers))
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > protocol.MaxTelemetryReportBytes {
		t.Errorf("the largest report is %d bytes, over %d", len(b), protocol.MaxTelemetryReportBytes)
	}
	t.Logf("the largest report is %d bytes of %d", len(b), protocol.MaxTelemetryReportBytes)
}
