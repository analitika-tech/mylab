package vitals_test

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
)

// proc is a fake procfs, whose counters a test advances.
type proc struct {
	t   *testing.T
	dir string
}

func newProc(t *testing.T) *proc {
	p := &proc{t: t, dir: t.TempDir()}
	for _, dir := range []string{"net", "self"} {
		if err := os.MkdirAll(filepath.Join(p.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	p.mounts(rootMount, dataMount)
	p.write("uptime", "86400.52 300000.00\n")
	p.write("loadavg", "0.50 0.25 0.12 1/200 1234\n")
	p.write("meminfo", "MemTotal:        8000000 kB\nMemFree:         1000000 kB\nMemAvailable:    6000000 kB\n"+
		"SwapTotal:       1000000 kB\nSwapFree:         750000 kB\n")
	p.cpu(1000, 900)
	p.net(1000, 500)
	return p
}

func (p *proc) write(name, content string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(content), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// cpu writes /proc/stat with the jiffies in all and idle, over two cores.
func (p *proc) cpu(total, idle uint64) {
	busy := total - idle
	// user nice system idle iowait irq softirq steal guest guest_nice;
	// guest is in user already.
	p.write("stat", "cpu  "+itoa(busy)+" 0 0 "+itoa(idle)+" 0 0 0 0 7 0\n"+
		"cpu0 1 0 0 1 0 0 0 0 0 0\ncpu1 1 0 0 1 0 0 0 0 0 0\nintr 1 2 3\nctxt 42\n")
}

// net writes /proc/net/dev with the bytes of eth0, and of lo, which
// network doesn't count.
func (p *proc) net(rx, tx uint64) {
	p.write("net/dev", "Inter-|   Receive                                                |  Transmit\n"+
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"+
		"    lo: 999999 10 0 0 0 0 0 0 999999 10 0 0 0 0 0 0\n"+
		"  eth0: "+itoa(rx)+" 10 0 0 0 0 0 0 "+itoa(tx)+" 10 0 0 0 0 0 0\n")
}

// The mounts of a host whose root is on one disk, and whose Docker's data
// root, /data/docker, on another, mounted at /data.
const (
	rootMount = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw"
	dataMount = "40 22 8:17 / /data rw,relatime shared:20 - ext4 /dev/sdb1 rw"
)

// mounts writes /proc/self/mountinfo, with the lines.
func (p *proc) mounts(lines ...string) {
	p.write("self/mountinfo", strings.Join(lines, "\n")+"\n")
}

func itoa(n uint64) string {
	b := []byte{}
	for {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
		if n == 0 {
			return string(b)
		}
	}
}

// docker is a fake engine: absent when absent is set, with its data root,
// /data/docker by default, and its bind volumes.
type docker struct {
	err      error
	absent   bool
	dataRoot string
	volumes  []vitals.BindVolume
	volErr   error
	// restarts returns the containers' restart counts.
	restarts func() ([]vitals.ContainerRestarts, error)
}

func (d docker) Present(context.Context) bool { return !d.absent }

func (d docker) Engine(context.Context) (protocol.Containers, string, error) {
	if d.absent {
		panic("the vitals asked an absent engine")
	}
	return protocol.Containers{Running: 3, Total: 5}, cmp.Or(d.dataRoot, "/data/docker"), d.err
}

func (d docker) BindVolumes(context.Context) ([]vitals.BindVolume, error) {
	if d.absent {
		panic("the vitals asked an absent engine")
	}
	return d.volumes, d.volErr
}

func (d docker) Restarts(context.Context) ([]vitals.ContainerRestarts, error) {
	if d.absent || d.restarts == nil {
		panic("the vitals asked for the restarts of an engine that has none")
	}
	return d.restarts()
}

// clock is a test's clock.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newCollector(p *proc, d vitals.Docker, c *clock, statfs func(string) (vitals.Space, error)) *vitals.Collector {
	if statfs == nil {
		statfs = func(path string) (vitals.Space, error) {
			return vitals.Space{Total: 100, Used: 40, Free: 55}, nil
		}
	}
	return vitals.New(vitals.Options{Proc: p.dir, Statfs: statfs, Docker: d, Now: c.Now,
		Interfaces: func() ([]vitals.NetInterface, error) {
			return []vitals.NetInterface{{Name: "eth0", Up: true}, {Name: "lo", Up: true, Loopback: true}}, nil
		}})
}

// The CPU's percent and the network's rates cover the time since the
// previous report; the rest is read as it is.
func TestCollect(t *testing.T) {
	p := newProc(t)
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	col := newCollector(p, docker{}, c, nil)
	col.Prime()

	c.now = c.now.Add(10 * time.Second)
	p.cpu(2000, 1650) // 1,000 jiffies, 250 busy: 25%.
	p.net(11000, 3000)
	r := col.Collect(t.Context())
	if len(r.Errors) != 0 {
		t.Errorf("errors: %+v", r.Errors)
	}
	if *r.UptimeSeconds != 86400 || !r.CollectedAt.Equal(c.now) {
		t.Errorf("uptime %d, collected at %v", *r.UptimeSeconds, r.CollectedAt)
	}
	if *r.CPU != (protocol.CPU{Cores: 2, Percent: 25, Load1: 0.5, Load5: 0.25, Load15: 0.12}) {
		t.Errorf("cpu = %+v", *r.CPU)
	}
	if *r.Memory != (protocol.Memory{Total: 8_000_000 * 1024, Used: 2_000_000 * 1024, Available: 6_000_000 * 1024}) {
		t.Errorf("memory = %+v", *r.Memory)
	}
	if *r.Swap != (protocol.Swap{Total: 1_000_000 * 1024, Used: 250_000 * 1024}) {
		t.Errorf("swap = %+v", *r.Swap)
	}
	if *r.Network != (protocol.Network{RxBytesPerSec: 1000, TxBytesPerSec: 250}) {
		t.Errorf("network = %+v", *r.Network)
	}
	if len(r.Interfaces) != 2 || r.Interfaces[0].Name != "eth0" || r.Interfaces[0].RxBytesPerSec != 1000 ||
		r.Interfaces[1].Kind != "loopback" || r.Interfaces[1].RxBytesPerSec != 0 {
		t.Errorf("interfaces = %+v", r.Interfaces)
	}
	if *r.Containers != (protocol.Containers{Running: 3, Total: 5}) {
		t.Errorf("containers = %+v", *r.Containers)
	}
	want := []protocol.Filesystem{
		{Path: "/", Total: 100, Used: 40, Free: 55, Device: "/dev/sda1", Type: "ext4"},
		{Path: "/data/docker", Total: 100, Used: 40, Free: 55, Device: "/dev/sdb1", Type: "ext4", DockerDataRoot: true},
	}
	if !slices.Equal(r.Filesystems, want) {
		t.Errorf("filesystems = %+v", r.Filesystems)
	}
	if r.MissingVolumes == nil || len(r.MissingVolumes) != 0 {
		t.Errorf("missing volumes = %#v, want none", r.MissingVolumes)
	}

	// The next report covers the time since this one: an idle CPU.
	c.now = c.now.Add(5 * time.Second)
	p.cpu(3000, 2650)
	if r := col.Collect(t.Context()); r.CPU.Percent != 0 || r.Network.RxBytesPerSec != 0 {
		t.Errorf("an idle interval = %v%%, %v B/s", r.CPU.Percent, r.Network.RxBytesPerSec)
	}
}

// A failing collector leaves its field null, says why in errors, and the
// others are filled in still. Without the mounts, the filesystems are the
// root's and the data root's, as before #204.
func TestCollectorsFail(t *testing.T) {
	p := newProc(t)
	for _, name := range []string{"meminfo", "self/mountinfo"} {
		if err := os.Remove(filepath.Join(p.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	p.write("loadavg", "garbage\n")
	c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	col := newCollector(p, docker{err: errors.New("docker: the engine doesn't answer"),
		volErr: errors.New("docker: the engine doesn't answer")}, c,
		func(path string) (vitals.Space, error) {
			if path == "/" {
				return vitals.Space{Total: 100, Used: 40, Free: 55}, nil
			}
			return vitals.Space{}, errors.New("permission denied")
		})
	col.Prime()
	r := col.Collect(t.Context())
	failed := map[string]bool{}
	for _, e := range r.Errors {
		failed[e.Collector] = true
		if e.Message == "" {
			t.Errorf("%s failed without a message", e.Collector)
		}
	}
	for _, name := range []string{"cpu", "memory", "swap", "containers", "filesystems", "volumes"} {
		if !failed[name] {
			t.Errorf("%s isn't among the errors: %+v", name, r.Errors)
		}
	}
	if r.CPU != nil || r.Memory != nil || r.Swap != nil || r.Containers != nil || r.MissingVolumes != nil {
		t.Errorf("a failed collector's field is set: %+v", r)
	}
	// The default data root, which the engine didn't tell, fails; the
	// root filesystem doesn't.
	if r.UptimeSeconds == nil || r.Network == nil || len(r.Filesystems) != 1 || r.Filesystems[0].Path != "/" {
		t.Errorf("the collectors that work are missing: %+v", r)
	}
}

// Without Docker, the report holds the host's vitals alone: no containers,
// no data root of Docker's, and no error for either (WRK-08). The engine
// isn't asked.
func TestCollectWithoutDocker(t *testing.T) {
	for name, d := range map[string]vitals.Docker{"absent": docker{absent: true}, "none": nil} {
		p := newProc(t)
		c := &clock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
		col := newCollector(p, d, c, nil)
		col.Prime()
		c.now = c.now.Add(10 * time.Second)
		r := col.Collect(t.Context())
		if len(r.Errors) != 0 {
			t.Errorf("%s: errors: %+v", name, r.Errors)
		}
		if r.Containers != nil || r.MissingVolumes != nil {
			t.Errorf("%s: containers = %+v, missing volumes %+v, want null", name, r.Containers, r.MissingVolumes)
		}
		if len(r.Filesystems) != 1 || r.Filesystems[0].Path != "/" {
			t.Errorf("%s: filesystems = %+v, want the root's alone", name, r.Filesystems)
		}
		if r.CPU == nil || r.Memory == nil || r.Network == nil || r.UptimeSeconds == nil {
			t.Errorf("%s: the host's vitals are missing: %+v", name, r)
		}
	}
}

// statfs reads a real filesystem's space.
func TestStatfs(t *testing.T) {
	col := vitals.New(vitals.Options{Proc: t.TempDir(), Root: t.TempDir()})
	r := col.Collect(t.Context())
	if len(r.Filesystems) == 0 || r.Filesystems[0].Total == 0 || r.Filesystems[0].Free > r.Filesystems[0].Total {
		t.Errorf("the temporary directory's filesystem is %+v", r.Filesystems)
	}
}
