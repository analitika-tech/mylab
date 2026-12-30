package protocol

import "time"

// The bounds of the vitals' interval, which welcome sets: the worker clamps
// what it gets to them (WRK-04).
const (
	MinTelemetryInterval = 2 * time.Second
	MaxTelemetryInterval = 5 * time.Minute
)

// MaxTelemetryReportBytes bounds a telemetry.report's payload: the master
// drops a larger one. It was 16 KiB before the filesystems and the missing
// volumes of #204.
const MaxTelemetryReportBytes = 32 << 10

// The bounds of a report's interfaces (WRK-07), which keep the largest
// report under MaxTelemetryReportBytes: what's over is left out, from the
// end of their order.
const (
	MaxInterfaces         = 16
	MaxInterfaceAddresses = 8
)

// The bounds of a report's filesystems and missing volumes (#204), which
// keep the largest report under MaxTelemetryReportBytes too: what's over
// is left out, as is a filesystem or a volume whose path, device or name
// is longer than MaxStoragePathBytes.
const (
	MaxFilesystems      = 10
	MaxMissingVolumes   = 8
	MaxStoragePathBytes = 256
)

// The containers that keep restarting, in a bare-metal project's reports:
// one that Docker restarted RestartingCount times within RestartingWithin,
// by its restart policy, at most MaxRestartingContainers of them, by name.
const (
	RestartingCount         = 3
	RestartingWithin        = 10 * time.Minute
	MaxRestartingContainers = 8
)

// The kinds of network interfaces.
const (
	// InterfaceHost is the host's own interface, such as eth0.
	InterfaceHost = "host"
	// InterfaceDocker is one of Docker's bridges: docker0,
	// docker_gwbridge, and br-* for a user-defined network.
	InterfaceDocker = "docker"
	// InterfaceLoopback is loopback, lo.
	InterfaceLoopback = "loopback"
)

// TelemetryReport is the payload of the telemetry.report event: the host's
// vitals, which the worker sends at welcome's interval, and the master keeps
// in memory only, the latest of each worker (P18). Each field that a
// collector fills is null when the collector failed, and Errors says why:
// a failure never drops the report.
type TelemetryReport struct {
	CollectedAt   time.Time `json:"collected_at"`
	UptimeSeconds *int64    `json:"uptime_seconds"`
	CPU           *CPU      `json:"cpu"`
	Memory        *Memory   `json:"memory"`
	Swap          *Swap     `json:"swap"`
	// Filesystems are the root filesystem's, Docker's data root's, and
	// each local disk's that's mounted under StorageDirs, once per device
	// (#204), at most MaxFilesystems.
	Filesystems []Filesystem `json:"filesystems"`
	// MissingVolumes are the stacks' local bind volumes whose directory,
	// under StorageDirs, doesn't exist (#204), at most MaxMissingVolumes:
	// empty without any, and null without Docker, when their collector
	// failed, and from a worker older than #204.
	MissingVolumes []MissingVolume `json:"missing_volumes"`
	Network        *Network        `json:"network"`
	// Interfaces are the host's network interfaces, but the veths, which
	// are containers' links without addresses on the host: host, then
	// docker, then loopback, each by name, at most MaxInterfaces.
	// InterfacesOmitted counts those left out. Both are null when their
	// collector failed, and from a worker older than WRK-07, which leaves
	// them out.
	Interfaces        []Interface `json:"interfaces"`
	InterfacesOmitted *int        `json:"interfaces_omitted"`
	// Containers are Docker's, null when Docker doesn't answer.
	Containers *Containers `json:"containers"`
	// RestartingContainers are the containers that keep restarting, in a
	// bare-metal project: empty without any, and null in another type's,
	// when Docker doesn't answer, and from an older worker.
	RestartingContainers []RestartingContainer `json:"restarting_containers,omitzero"`
	Errors               []CollectorError      `json:"errors"`
}

// CPU is the host's processors: how many, how busy since the previous
// report, in percent of all of them, and the load averages.
type CPU struct {
	Cores   int     `json:"cores"`
	Percent float64 `json:"percent"`
	Load1   float64 `json:"load1"`
	Load5   float64 `json:"load5"`
	Load15  float64 `json:"load15"`
}

// Memory is the host's memory, in bytes.
type Memory struct {
	Total     uint64 `json:"total"`
	Used      uint64 `json:"used"`
	Available uint64 `json:"available"`
}

// Swap is the host's swap, in bytes.
type Swap struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
}

// StorageDirs are the directories that a worker looks for more disks in
// (#204), by the Filesystem Hierarchy Standard: /mnt and /media are where
// filesystems are mounted, and /srv holds the data that the server serves.
// A disk mounted anywhere else, but on / or Docker's data root, isn't in
// the vitals.
var StorageDirs = []string{"/mnt", "/media", "/srv"}

// Filesystem is a filesystem's space, in bytes, by a path on it: its mount
// point, or the root's or Docker's data root's path.
type Filesystem struct {
	Path  string `json:"path"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
	// Device is the filesystem's source, as /proc/self/mountinfo says,
	// such as /dev/sdb1, a ZFS dataset, or overlay for a container's root,
	// and Type its type, such as ext4 (#204). Both are empty from a worker
	// older than #204, which reports the root's and Docker's data root's
	// only, and when the worker can't read its mounts.
	Device string `json:"device"`
	Type   string `json:"type"`
	// DockerDataRoot reports whether Docker's data root is on it. Always
	// false from a worker older than #204, whose data root is the second
	// filesystem.
	DockerDataRoot bool `json:"docker_data_root"`
}

// MissingVolume is a stack's local bind volume, on the host, whose
// directory doesn't exist (#204), as when the disk that held it is gone.
type MissingVolume struct {
	// Name is the volume's, such as media_config, and Stack its stack's.
	Name  string `json:"name"`
	Stack string `json:"stack"`
	// Device is its directory, the bind's device option.
	Device string `json:"device"`
}

// Network is the traffic of the host's interfaces of the kind host, since
// the previous report: not Docker's bridges, the veths or loopback, which
// a container's traffic crosses again on its way to a host interface.
type Network struct {
	RxBytesPerSec float64 `json:"rx_bytes_per_sec"`
	TxBytesPerSec float64 `json:"tx_bytes_per_sec"`
}

// Interface is a network interface of the host.
type Interface struct {
	Name string `json:"name"`
	// MAC is its hardware address, "" without one, such as lo's.
	MAC string `json:"mac"`
	// Kind is InterfaceHost, InterfaceDocker or InterfaceLoopback.
	Kind string `json:"kind"`
	// Up is its flag.
	Up bool `json:"up"`
	// Addresses are in CIDR form, such as 10.0.0.11/24, IPv4 first, at
	// most MaxInterfaceAddresses; empty, never null, without any.
	Addresses []string `json:"addresses"`
	// The rates cover the time since the previous report, from
	// /proc/net/dev, as Network's.
	RxBytesPerSec float64 `json:"rx_bytes_per_sec"`
	TxBytesPerSec float64 `json:"tx_bytes_per_sec"`
}

// Containers are the Docker engine's containers.
type Containers struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

// RestartingContainer is a container that Docker restarts again and again,
// as its process ends each time.
type RestartingContainer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CollectorError is a collector that failed, such as cpu, and why.
type CollectorError struct {
	Collector string `json:"collector"`
	Message   string `json:"message"`
}
