// Package vitals collects the host's vitals for the worker's telemetry.report
// (WRK-04): uptime, CPU, memory and swap from /proc, the space of the root
// filesystem, of Docker's data root, and of each local disk mounted under
// protocol.StorageDirs (#204), the network's traffic, the host's network
// interfaces (WRK-07), Docker's containers, and the stacks' bind volumes
// whose directory is missing (#204), and, in a bare-metal project, the
// containers that keep restarting. Docker's part, its containers, its
// data root, its bridges and its volumes, is there only while the host has
// Docker (WRK-08): without it, the report holds the host's vitals alone,
// and no docker command runs. Each collector fails on its own: its field
// stays null, and the report's errors say why. The
// CPU's percent and the network's and the interfaces' rates cover the time
// since the previous report, or since Prime.
package vitals

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/analitika-tech/mylab/protocol"
)

// DefaultDataRoot is Docker's data root, when the engine doesn't say.
const DefaultDataRoot = "/var/lib/docker"

// The collectors' names, in the report's errors.
const (
	CollectorUptime      = "uptime"
	CollectorCPU         = "cpu"
	CollectorMemory      = "memory"
	CollectorSwap        = "swap"
	CollectorFilesystems = "filesystems"
	CollectorNetwork     = "network"
	CollectorInterfaces  = "interfaces"
	CollectorContainers  = "containers"
	// CollectorVolumes is the stacks' missing volumes' (#204).
	CollectorVolumes = "volumes"
	// CollectorRestarts is the containers' that keep restarting.
	CollectorRestarts = "restarts"
)

// Docker is the engine's part of the vitals: the Swarm driver.
type Docker interface {
	// Present reports whether the host has Docker now, its socket and its
	// CLI, without asking the engine.
	Present(ctx context.Context) bool
	// Engine returns the engine's containers and its data root, or an
	// error when the engine doesn't answer.
	Engine(ctx context.Context) (protocol.Containers, string, error)
	// BindVolumes returns the stacks' local volumes of the bind kind on
	// the host (#204).
	BindVolumes(ctx context.Context) ([]BindVolume, error)
	// Restarts returns how often Docker restarted each running container,
	// by its restart policy: none for a worker without access to Docker.
	Restarts(ctx context.Context) ([]ContainerRestarts, error)
}

// Space is a filesystem's space, in bytes: Free is what an unprivileged
// user may still use.
type Space struct {
	Total, Used, Free uint64
}

// Options say where the host's vitals are. The zero value is the host's.
type Options struct {
	// Proc is procfs's mount point, /proc when empty.
	Proc string
	// Root is the root filesystem's path, / when empty.
	Root string
	// Statfs returns the space of the filesystem of the path; statfs(2)
	// when nil.
	Statfs func(path string) (Space, error)
	// Stat returns os.Stat's error for the path, which a volume's
	// directory is checked with (#204); os.Stat's when nil.
	Stat func(path string) error
	// Docker is the engine; nil, or one that isn't present, reports no
	// containers, no data root of Docker's, and no interface of the docker
	// kind, without an error.
	Docker Docker
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// Interfaces lists the host's network interfaces; the host's, from
	// net.Interfaces, but veths, when nil.
	Interfaces func() ([]NetInterface, error)
}

// Collector collects the vitals. It's safe for concurrent use.
type Collector struct {
	opts Options

	mu sync.Mutex
	// The previous counters, and when they were read: the interfaces',
	// by name.
	cpu    cpuTimes
	net    map[string]netBytes
	at     time.Time
	primed bool
	// restarts are the containers' that watchRestarts watches.
	restarts restarts

	// watchRestarts says whether the reports name the containers that keep
	// restarting.
	watchRestarts atomic.Bool
}

// New returns a Collector of the options.
func New(opts Options) *Collector {
	opts.Proc = cmp.Or(opts.Proc, "/proc")
	opts.Root = cmp.Or(opts.Root, "/")
	if opts.Statfs == nil {
		opts.Statfs = statfs
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Stat == nil {
		opts.Stat = func(path string) error {
			_, err := os.Stat(path)
			return err
		}
	}
	if opts.Interfaces == nil {
		opts.Interfaces = hostInterfaces
	}
	return &Collector{opts: opts}
}

// Prime reads the counters, so that the next report's CPU percent and
// network rates cover the time since.
func (c *Collector) Prime() {
	cpu, _, cpuErr := c.readCPU()
	net, netErr := c.readNet()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.primed = c.opts.Now(), true
	if cpuErr == nil {
		c.cpu = cpu
	}
	if netErr == nil {
		c.net = net
	}
}

// WatchRestarts says whether the reports name the containers that keep
// restarting: a bare-metal project's do.
func (c *Collector) WatchRestarts(on bool) { c.watchRestarts.Store(on) }

// Collect returns the host's vitals.
func (c *Collector) Collect(ctx context.Context) protocol.TelemetryReport {
	r := protocol.TelemetryReport{CollectedAt: c.opts.Now().UTC(), Errors: []protocol.CollectorError{}}
	fail := func(collector string, err error) {
		r.Errors = append(r.Errors, protocol.CollectorError{Collector: collector, Message: err.Error()})
	}

	if up, err := c.uptime(); err != nil {
		fail(CollectorUptime, err)
	} else {
		r.UptimeSeconds = &up
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.opts.Now()
	elapsed := now.Sub(c.at).Seconds()
	if cpu, err := c.cpuVitals(); err != nil {
		fail(CollectorCPU, err)
	} else {
		r.CPU = cpu
	}
	// The network and the interfaces share /proc/net/dev's counters. The
	// rates are since the previous report, or 0 before one.
	prev := c.net
	if !c.primed || elapsed <= 0 {
		prev = nil
	}
	counters, netErr := c.readNet()
	if netErr != nil {
		fail(CollectorNetwork, netErr)
	} else {
		r.Network = network(prev, counters, elapsed)
	}
	docker := c.opts.Docker != nil && c.opts.Docker.Present(ctx)
	if list, err := c.opts.Interfaces(); err != nil {
		fail(CollectorInterfaces, err)
	} else if netErr != nil {
		fail(CollectorInterfaces, netErr)
	} else {
		var omitted int
		r.Interfaces, omitted = interfaces(list, prev, counters, elapsed, docker)
		r.InterfacesOmitted = &omitted
	}
	if netErr == nil {
		c.net = counters
	}
	c.at, c.primed = now, true

	if mem, swap, err := c.memory(); err != nil {
		fail(CollectorMemory, err)
		fail(CollectorSwap, err)
	} else {
		r.Memory, r.Swap = mem, swap
	}

	var dataRoot string
	if docker {
		dataRoot = DefaultDataRoot
		containers, root, err := c.opts.Docker.Engine(ctx)
		if err != nil {
			fail(CollectorContainers, err)
		} else {
			r.Containers = &containers
			dataRoot = cmp.Or(root, dataRoot)
		}
		if missing, err := c.missingVolumes(ctx); err != nil {
			fail(CollectorVolumes, err)
		} else {
			r.MissingVolumes = missing
		}
	}
	if c.watchRestarts.Load() {
		// Without Docker, or access to it, there's none to watch, so that
		// the alerts of those that were end.
		var list []ContainerRestarts
		var err error
		if docker {
			list, err = c.opts.Docker.Restarts(ctx)
		}
		if err != nil {
			fail(CollectorRestarts, err)
		} else {
			r.RestartingContainers = c.restarts.observe(list, now)
		}
	}
	var errs []error
	r.Filesystems, errs = c.filesystems(dataRoot)
	for _, err := range errs {
		fail(CollectorFilesystems, err)
	}
	return r
}

// rate returns the rate of a counter that went from prev to cur in the
// seconds: 0 when it went back, as when an interface went away.
func rate(prev, cur uint64, seconds float64) float64 {
	if cur < prev {
		return 0
	}
	return float64(cur-prev) / seconds
}

// read returns a file of procfs.
func (c *Collector) read(name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(c.opts.Proc, name)) //nolint:gosec // G304: a fixed file of procfs.
	if err != nil {
		return nil, err
	}
	return b, nil
}

// uptime returns the seconds since the host booted, from /proc/uptime.
func (c *Collector) uptime() (int64, error) {
	b, err := c.read("uptime")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, errors.New("/proc/uptime is empty")
	}
	up, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, fmt.Errorf("/proc/uptime: %w", err)
	}
	return int64(up), nil
}

// cpuTimes are the CPU's jiffies since boot: in all, and idle.
type cpuTimes struct {
	total, idle uint64
}

// readCPU returns the CPU's times and its cores, from /proc/stat.
func (c *Collector) readCPU() (cpuTimes, int, error) {
	b, err := c.read("stat")
	if err != nil {
		return cpuTimes{}, 0, err
	}
	var (
		t     cpuTimes
		cores int
		found bool
	)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) > 0 && f[0] == "cpu":
			// user nice system idle iowait irq softirq steal: guest and
			// guest_nice are in user and nice already.
			if len(f) < 5 {
				return cpuTimes{}, 0, errors.New("/proc/stat: a short cpu line")
			}
			for i, v := range f[1:min(len(f), 9)] {
				n, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return cpuTimes{}, 0, fmt.Errorf("/proc/stat: %w", err)
				}
				t.total += n
				if i == 3 || i == 4 {
					t.idle += n
				}
			}
			found = true
		case len(f) > 0 && strings.HasPrefix(f[0], "cpu"):
			cores++
		}
	}
	if !found {
		return cpuTimes{}, 0, errors.New("/proc/stat has no cpu line")
	}
	return t, cores, nil
}

// cpuVitals returns the CPU's vitals: its percent since the previous
// read, and the load averages. The caller holds the lock.
func (c *Collector) cpuVitals() (*protocol.CPU, error) {
	t, cores, err := c.readCPU()
	if err != nil {
		return nil, err
	}
	b, err := c.read("loadavg")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return nil, errors.New("/proc/loadavg is short")
	}
	var load [3]float64
	for i := range load {
		if load[i], err = strconv.ParseFloat(f[i], 64); err != nil {
			return nil, fmt.Errorf("/proc/loadavg: %w", err)
		}
	}
	prev := c.cpu
	if !c.primed {
		prev = cpuTimes{}
	}
	cpu := &protocol.CPU{Cores: cores, Load1: load[0], Load5: load[1], Load15: load[2]}
	if dt := t.total - prev.total; t.total > prev.total {
		busy := dt - min(t.idle-prev.idle, dt)
		cpu.Percent = 100 * float64(busy) / float64(dt)
	}
	c.cpu = t
	return cpu, nil
}

// memory returns the memory and the swap, from /proc/meminfo.
func (c *Collector) memory() (*protocol.Memory, *protocol.Swap, error) {
	b, err := c.read("meminfo")
	if err != nil {
		return nil, nil, err
	}
	kb := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
			kb[name] = n
		}
	}
	for _, name := range []string{"MemTotal", "MemAvailable", "SwapTotal", "SwapFree"} {
		if _, ok := kb[name]; !ok {
			return nil, nil, fmt.Errorf("/proc/meminfo has no %s", name)
		}
	}
	total, avail := kb["MemTotal"]*1024, kb["MemAvailable"]*1024
	swapTotal, swapFree := kb["SwapTotal"]*1024, kb["SwapFree"]*1024
	return &protocol.Memory{Total: total, Used: total - min(avail, total), Available: avail},
		&protocol.Swap{Total: swapTotal, Used: swapTotal - min(swapFree, swapTotal)}, nil
}

// netBytes are the bytes that an interface received and sent since boot.
type netBytes struct {
	rx, tx uint64
}

// readNet returns each interface's bytes, by name, from /proc/net/dev.
func (c *Collector) readNet() (map[string]netBytes, error) {
	b, err := c.read("net/dev")
	if err != nil {
		return nil, err
	}
	n := map[string]netBytes{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		// Receive: bytes packets errs drop fifo frame compressed
		// multicast; then transmit's bytes.
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		name = strings.TrimSpace(name)
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("/proc/net/dev: a bad line for %s", name)
		}
		n[name] = netBytes{rx: rx, tx: tx}
	}
	return n, nil
}

// network returns the traffic of the host interfaces, since the previous
// counters, over the seconds: not Docker's bridges, the veths or loopback,
// which a container's traffic crosses again on its way to a host
// interface, whether the host has Docker now or not. It's 0 without
// previous counters.
func network(prev, cur map[string]netBytes, seconds float64) *protocol.Network {
	n := &protocol.Network{}
	for name, c := range cur {
		p, ok := prev[name]
		if !ok || veth(name) || kindOf(name, false, true) != protocol.InterfaceHost {
			continue
		}
		n.RxBytesPerSec += rate(p.rx, c.rx, seconds)
		n.TxBytesPerSec += rate(p.tx, c.tx, seconds)
	}
	return n
}

// statfs returns the space of the path's filesystem, from statfs(2).
func statfs(path string) (Space, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return Space{}, err
	}
	bs := uint64(st.Bsize) //nolint:gosec // G115: a block size is positive.
	return Space{
		Total: st.Blocks * bs,
		Used:  (st.Blocks - min(st.Bfree, st.Blocks)) * bs,
		Free:  st.Bavail * bs,
	}, nil
}
