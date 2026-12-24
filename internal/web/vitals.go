package web

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// defaultVitalsInterval is how often the workers report their vitals,
// unless Config says otherwise: the master's gateway's interval.
const defaultVitalsInterval = 10 * time.Second

// The collectors of a vitals report, which its errors name.
const (
	collectorUptime      = "uptime"
	collectorCPU         = "cpu"
	collectorMemory      = "memory"
	collectorSwap        = "swap"
	collectorFilesystems = "filesystems"
	collectorNetwork     = "network"
	collectorContainers  = "containers"
	collectorInterfaces  = "interfaces"
)

// The levels of a usage bar, by how full it is: warning from 80 %, danger
// from 90 %.
const (
	usageWarning = 80
	usageDanger  = 90
)

// workerUnavailable is why a worker has no vitals, which the API's 503
// worker_unavailable answers.
const workerUnavailable = "The worker isn't connected, or hasn't reported its vitals yet."

// apiVitals are a worker's latest vitals, as GET
// /projects/{id}/workers/{worker_id}/vitals returns them. A collector that
// failed leaves its field null, and Errors says why.
type apiVitals struct {
	ReceivedAt    time.Time       `json:"received_at"`
	AgeMS         int64           `json:"age_ms"`
	CollectedAt   time.Time       `json:"collected_at"`
	UptimeSeconds *int64          `json:"uptime_seconds"`
	CPU           *apiCPU         `json:"cpu"`
	Memory        *apiMemory      `json:"memory"`
	Swap          *apiSwap        `json:"swap"`
	Filesystems   []apiFilesystem `json:"filesystems"`
	Network       *apiNetwork     `json:"network"`
	// Interfaces are the host's network interfaces (WRK-07): host, then
	// docker, then loopback, each by name. A worker too old to send them,
	// and a collector that failed, leave them nil; InterfacesOmitted
	// counts those that the report left out.
	Interfaces        []apiInterface `json:"interfaces"`
	InterfacesOmitted *int           `json:"interfaces_omitted"`
	Containers        *apiContainers `json:"containers"`
	// MissingVolumes are the stacks' bind volumes whose directory is
	// missing (#204): nil from an older worker, without Docker, and when
	// their collector failed.
	MissingVolumes []apiMissingVolume  `json:"missing_volumes"`
	Errors         []apiCollectorError `json:"errors"`
}

// apiMissingVolume is a stack's local bind volume whose directory, under
// /mnt, /media or /srv, doesn't exist on the host (#204).
type apiMissingVolume struct {
	Name   string `json:"name"`
	Stack  string `json:"stack"`
	Device string `json:"device"`
}

// The kinds of a host's network interfaces.
const (
	interfaceHost   = "host"
	interfaceDocker = "docker"
)

// apiInterface is a network interface of a host: its name, its MAC, "" for
// none, its kind, whether it's up, its addresses in CIDR form, IPv4
// first, and its traffic since the previous report.
type apiInterface struct {
	Name          string   `json:"name"`
	MAC           string   `json:"mac"`
	Kind          string   `json:"kind"`
	Up            bool     `json:"up"`
	Addresses     []string `json:"addresses"`
	RxBytesPerSec float64  `json:"rx_bytes_per_sec"`
	TxBytesPerSec float64  `json:"tx_bytes_per_sec"`
}

// apiCPU is the host's processors: how many, how busy since the previous
// report, in percent of all of them, and the load averages.
type apiCPU struct {
	Cores   int     `json:"cores"`
	Percent float64 `json:"percent"`
	Load1   float64 `json:"load1"`
	Load5   float64 `json:"load5"`
	Load15  float64 `json:"load15"`
}

// apiMemory is the host's memory, and apiSwap its swap, in bytes.
type apiMemory struct {
	Total     uint64 `json:"total"`
	Used      uint64 `json:"used"`
	Available uint64 `json:"available"`
}

type apiSwap struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
}

// apiFilesystem is a filesystem's space, in bytes, by a path on it: Free is
// what's free to users, as df's Avail. Device, its source, and Type, such
// as ext4, are empty from a worker older than #204, whose second
// filesystem is Docker's data root; a newer one says DockerDataRoot.
type apiFilesystem struct {
	Path           string `json:"path"`
	Total          uint64 `json:"total"`
	Used           uint64 `json:"used"`
	Free           uint64 `json:"free"`
	Device         string `json:"device"`
	Type           string `json:"type"`
	DockerDataRoot bool   `json:"docker_data_root"`
}

// apiNetwork is the traffic of the host's interfaces but loopback.
type apiNetwork struct {
	RxBytesPerSec float64 `json:"rx_bytes_per_sec"`
	TxBytesPerSec float64 `json:"tx_bytes_per_sec"`
}

// apiContainers are the host's Docker containers.
type apiContainers struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

// apiCollectorError is a collector that failed, such as cpu, and why.
type apiCollectorError struct {
	Collector string `json:"collector"`
	Message   string `json:"message"`
}

// vitalsAPIPath returns the path, in the API, of the vitals of the
// project's worker with workerID.
func vitalsAPIPath(projectID, workerID string) string {
	return workerAPIPath(projectID, workerID) + "/vitals"
}

// vitals returns the latest vitals of the project's worker with workerID:
// a 503 worker_unavailable while it isn't connected, or hasn't reported.
func (c *apiClient) vitals(projectID, workerID string) (apiVitals, error) {
	var v apiVitals
	err := c.call(http.MethodGet, vitalsAPIPath(projectID, workerID), nil, &v)
	return v, err
}

// formatBytes returns n bytes in IEC units, as the vitals show them: "512 B",
// "3.1 GiB", "64 GiB". Below 10 of a unit, it keeps a decimal, unless it's
// 0; from 10, it's whole.
func formatBytes(n float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	i := 0
	for i < len(units)-1 && math.Round(n*10)/10 >= 1024 {
		n /= 1024
		i++
	}
	if i == 0 || n >= 9.95 {
		return strconv.FormatFloat(math.Round(n), 'f', 0, 64) + " " + units[i]
	}
	s := strings.TrimSuffix(strconv.FormatFloat(n, 'f', 1, 64), ".0")
	return s + " " + units[i]
}

// formatRate returns a rate of bytes per second: "1.5 MiB/s".
func formatRate(perSecond float64) string { return formatBytes(max(perSecond, 0)) + "/s" }

// formatPercent returns a percent, whole, as the vitals show it: "37 %".
func formatPercent(p int) string { return strconv.Itoa(p) + " %" }

// formatPeriod returns how long a period is, such as a host's uptime, to
// its two largest units, the second unless it's 0: "3 days, 4 hours",
// "1 hour", "12 minutes".
func formatPeriod(seconds int64) string {
	d, h, m := seconds/86400, seconds%86400/3600, seconds%3600/60
	both := func(n int64, unit string, then int64, next string) string {
		s := count(int(n), unit)
		if then > 0 {
			s += ", " + count(int(then), next)
		}
		return s
	}
	switch {
	case d > 0:
		return both(d, "day", h, "hour")
	case h > 0:
		return both(h, "hour", m, "minute")
	case m > 0:
		return count(int(m), "minute")
	}
	return count(int(max(seconds, 0)), "second")
}

// formatLoad returns a load average, to two decimals.
func formatLoad(l float64) string { return strconv.FormatFloat(l, 'f', 2, 64) }

// usage is a usage bar of the vitals (docs/GUIDE.md): how much of a host's
// memory, swap or filesystem is used, as text and as a bar.
type usage struct {
	// id is the bar's element ID, and label what it measures: Memory,
	// Swap, or a filesystem's path.
	id, label   string
	used, total uint64
	// free is a filesystem's free space, which its text shows, and which
	// its percent counts, as df's does: used of used and free.
	free    uint64
	storage bool
	// path marks a label that's a filesystem's path, in font-mono.
	path bool
	// thin draws the bar thinner: swap's, below memory's.
	thin bool
	// unavailable says why the field is null, when its collector failed:
	// it shows instead of the bar.
	unavailable string
	// textOverride, when it's set, is the bar's text, such as the CPU's
	// "37 % of 12 cores", whose used and total are tenths of a percent.
	textOverride string
	// detail is a filesystem's device and type, under its bar, and
	// whether Docker's data root is on it (#204).
	detail string
}

// percent returns how full the bar is, whole, from 0 to 100.
func (u usage) percent() int {
	whole := u.total
	if u.storage {
		whole = u.used + u.free
	}
	if whole == 0 {
		return 0
	}
	return min(int(math.Round(float64(u.used)*100/float64(whole))), 100)
}

// text says how full the bar is: "3.1 GiB of 8 GiB (39 %)", and a
// filesystem's "16 GiB of 64 GiB (48 GiB free)".
func (u usage) text() string {
	if u.textOverride != "" {
		return u.textOverride
	}
	s := formatBytes(float64(u.used)) + " of " + formatBytes(float64(u.total))
	if u.storage {
		return s + " (" + formatBytes(float64(u.free)) + " free)"
	}
	return s + " (" + formatPercent(u.percent()) + ")"
}

// valueText is the bar's aria-valuetext: its text, with its percent.
func (u usage) valueText() string {
	if u.storage {
		return formatPercent(u.percent()) + " used: " + u.text()
	}
	return u.text()
}

// level returns the bar's status: nil while it's below 80 %, then
// statusWarning, and statusFailed from 90 %.
func (u usage) level() *status {
	switch p := u.percent(); {
	case p >= usageDanger:
		return &statusFailed
	case p >= usageWarning:
		return &statusWarning
	}
	return nil
}

// levelLabel names the bar's level, beside its text: "" below 80 %.
func (u usage) levelLabel() string {
	switch p := u.percent(); {
	case p >= usageDanger:
		return "Critical"
	case p >= usageWarning:
		return "High"
	}
	return ""
}

// fillClass colors the bar's fill by its level.
func (u usage) fillClass() string {
	switch p := u.percent(); {
	case p >= usageDanger:
		return "fill-danger"
	case p >= usageWarning:
		return "fill-warning"
	}
	return "fill-accent"
}

// labelID is the ID of the bar's label, which names it.
func (u usage) labelID() string { return u.id + "-label" }

// cpuPoint is a point of the CPU chart, which a cpu-point element gives
// it: the report's key, its collected_at, which the chart plots once, how
// old it is, and its percent, or nil for a gap.
type cpuPoint struct {
	key     string
	ageMS   int64
	percent *float64
}

// vitalsView is a host's vitals, as the vitals panel shows them
// (docs/GUIDE.md).
type vitalsView struct {
	// id is the panel's element ID, which its parts' IDs start with.
	id string
	// poll is the path that htmx gets the panel from, fresh, every
	// interval, or "" for a panel that doesn't update.
	poll     string
	interval time.Duration
	// report is the latest report, or nil while there's none: reason
	// says why.
	report *apiVitals
	reason string
	// history are earlier points of the CPU chart, before the report's,
	// which only the styleguide has: a page's chart starts empty.
	history []cpuPoint
}

// trigger is the panel's hx-trigger: every interval.
func (v vitalsView) trigger() string {
	return "every " + strconv.FormatInt(max(v.interval.Milliseconds(), 1000), 10) + "ms"
}

// intervalSeconds is the interval, in seconds, which the chart breaks its
// line by.
func (v vitalsView) intervalSeconds() string {
	return strconv.FormatFloat(v.interval.Seconds(), 'f', -1, 64)
}

// stale reports whether the report is older than two intervals.
func (v vitalsView) stale() bool {
	return v.report != nil && time.Duration(v.report.AgeMS)*time.Millisecond > 2*v.interval
}

// staleText says what a stale report means.
func (v vitalsView) staleText() string {
	return "No report for over " + formatPeriod(int64((2 * v.interval).Seconds())) + ": these vitals may be out of date."
}

// failed returns why the collector failed, from the report's errors: their
// messages, or, should the report have none, that it's missing.
func (v vitalsView) failed(collector string) string {
	var msgs []string
	if v.report != nil {
		for _, e := range v.report.Errors {
			if e.Collector == collector {
				msgs = append(msgs, e.Message)
			}
		}
	}
	if len(msgs) == 0 {
		return "The worker didn't report it."
	}
	return strings.Join(msgs, "; ")
}

// hasError reports whether the report's errors name the collector.
func (v vitalsView) hasError(collector string) bool {
	if v.report == nil {
		return false
	}
	for _, e := range v.report.Errors {
		if e.Collector == collector {
			return true
		}
	}
	return false
}

// chartID is the ID of the panel's CPU chart.
func (v vitalsView) chartID() string { return v.id + "-cpu" }

// points returns the points that the panel gives the CPU chart: the
// history, then the report's, a gap while there's no report or its cpu is
// null.
func (v vitalsView) points() []cpuPoint {
	pts := v.history
	if v.report == nil {
		return append(pts, cpuPoint{})
	}
	pt := cpuPoint{key: v.report.CollectedAt.UTC().Format(time.RFC3339Nano), ageMS: max(v.report.AgeMS, 0)}
	if v.report.CPU != nil {
		pt.percent = &v.report.CPU.Percent
	}
	return append(pts, pt)
}

// cpuPercent returns the CPU's use, whole, or "" without one.
func (v vitalsView) cpuPercent() string {
	if v.report == nil || v.report.CPU == nil {
		return ""
	}
	return formatPercent(int(math.Round(v.report.CPU.Percent)))
}

// cpuDetails are the load averages, over 1, 5 and 15 minutes, and the
// core count, beside the CPU's use.
func (v vitalsView) cpuDetails() []vitalsFact {
	cpu := v.report.CPU
	return []vitalsFact{
		{label: "Load (1, 5, 15 min)", value: formatLoad(cpu.Load1) + ", " + formatLoad(cpu.Load5) + ", " + formatLoad(cpu.Load15)},
		{label: "Cores", value: strconv.Itoa(cpu.Cores)},
	}
}

// memoryBars returns the memory's bar, and swap's, below it, when the host
// has swap.
func (v vitalsView) memoryBars() []usage {
	r := v.report
	mem := usage{id: v.id + "-memory", label: "Memory"}
	if r.Memory == nil {
		mem.unavailable = v.failed(collectorMemory)
	} else {
		mem.used, mem.total = r.Memory.Used, r.Memory.Total
	}
	bars := []usage{mem}
	swap := usage{id: v.id + "-swap", label: "Swap", thin: true}
	switch {
	case r.Swap == nil:
		swap.unavailable = v.failed(collectorSwap)
	case r.Swap.Total == 0:
		return bars
	default:
		swap.used, swap.total = r.Swap.Used, r.Swap.Total
	}
	return append(bars, swap)
}

// storageBars returns the panel's bar for each filesystem
// (filesystemBars).
func (v vitalsView) storageBars() []usage { return filesystemBars(v.id, *v.report) }

// filesystemBars returns a bar for each filesystem that the report v lists,
// whose element IDs start with id: the root's, Docker's data root's, and
// each local disk's under /mnt, /media or /srv (#204), each labelled with
// its path, with its device and type under it, and Docker's data root on
// the one that holds it. The worker's page has them, and so do the Cluster
// page's node cards (#216). A filesystem that failed has no bar: Other
// storage, after the others, says why; while none has one, Storage is
// unavailable.
func filesystemBars(id string, v apiVitals) []usage {
	var bars []usage
	for i, fs := range v.Filesystems {
		var detail []string
		for _, s := range []string{fs.Device, fs.Type} {
			if s != "" {
				detail = append(detail, s)
			}
		}
		if fs.DockerDataRoot {
			detail = append(detail, "Docker's data root")
		}
		bars = append(bars, usage{
			id: id + "-fs-" + strconv.Itoa(i), label: fs.Path, used: fs.Used, total: fs.Total, free: fs.Free, storage: true,
			path: true, detail: strings.Join(detail, " · "),
		})
	}
	why := vitalsFailed(v, collectorFilesystems)
	switch {
	case len(bars) == 0:
		bars = append(bars, usage{id: id + "-fs", label: "Storage", unavailable: why})
	case (vitalsView{report: &v}).hasError(collectorFilesystems):
		bars = append(bars, usage{id: id + "-fs-other", label: "Other storage", unavailable: why})
	}
	return bars
}

// vitalsFact is a fact of the vitals, by its label: its value, or why it's
// unavailable.
type vitalsFact struct {
	label, value, unavailable string
}

// facts are the host's uptime, its network's traffic and its containers,
// which a host without Docker reports none of, without an error: they're
// left out then (WRK-08).
func (v vitalsView) facts() []vitalsFact {
	r := v.report
	up := vitalsFact{label: "Uptime"}
	if r.UptimeSeconds == nil {
		up.unavailable = v.failed(collectorUptime)
	} else {
		up.value = formatPeriod(*r.UptimeSeconds)
	}
	network := vitalsFact{label: "Network"}
	if r.Network == nil {
		network.unavailable = v.failed(collectorNetwork)
	} else {
		network.value = formatRate(r.Network.RxBytesPerSec) + " in, " + formatRate(r.Network.TxBytesPerSec) + " out"
	}
	if r.Containers == nil && !v.hasError(collectorContainers) {
		return []vitalsFact{up, network}
	}
	containers := vitalsFact{label: "Containers"}
	if r.Containers == nil {
		containers.unavailable = v.failed(collectorContainers)
	} else {
		containers.value = strconv.Itoa(r.Containers.Running) + " running of " + strconv.Itoa(r.Containers.Total)
	}
	return []vitalsFact{up, network, containers}
}
