package web

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// The Cluster page's stream event, a snapshot of the API's overview
// stream, and the id of the element whose content it replaces.
const (
	snapshotEventName = "snapshot"
	clusterBodyID     = "cluster"
)

// apiSnapshot is a snapshot of the API's overview stream: the cluster's
// health, all nil while the cluster can't answer; and the workers, each
// with its latest vitals, nil for a subscriber without workers.read.
type apiSnapshot struct {
	ClusterType string    `json:"cluster_type"`
	ObservedAt  time.Time `json:"observed_at"`
	Cluster     struct {
		// Status is available or unavailable.
		Status string `json:"status"`
	} `json:"cluster"`
	Workers []apiSnapshotWorker `json:"workers"`
	// DatabaseWorkers are the database servers' workers, which are in no
	// cluster: the project's overview shows them, and the Cluster page
	// doesn't.
	DatabaseWorkers []apiSnapshotWorker `json:"database_workers"`
}

// apiSnapshotWorker is a worker of the project, with its server, whether
// it's connected, and its latest vitals, or nil.
type apiSnapshotWorker struct {
	ID        string     `json:"id"`
	Server    *apiRef    `json:"server"`
	Connected bool       `json:"connected"`
	Vitals    *apiVitals `json:"vitals"`
}

// name names w: its server's name, or its ID once the server is gone.
func (w apiSnapshotWorker) name() string {
	if w.Server != nil {
		return w.Server.Name
	}
	return w.ID
}

// clusterData is what the Cluster page shows: the cluster's stacks, its
// services and its nodes, live from a manager, or why it couldn't answer;
// and the latest snapshot of the overview stream, with the workers'
// vitals, nil until the first one comes.
type clusterData struct {
	project  apiProject
	stacks   apiClusterList[apiClusterStack]
	services apiClusterList[apiClusterService]
	nodes    apiClusterList[apiClusterNode]
	down     *alert
	snap     *apiSnapshot
	// canReadServers, canReadWorkers and canReadStacks link the nodes'
	// servers and workers, and the stacks' definitions, to their pages;
	// without workers.read, the resources and the nodes' vitals are left
	// out. canLogs gives each service's row its Logs (UI-56).
	canReadServers, canReadWorkers, canReadStacks, canLogs bool
}

// loadCluster returns the Cluster page's data, live: the stacks, the
// services and the nodes, or, when the cluster can't answer, the notice of
// why. err is any other error.
func loadCluster(v *viewer, proj apiProject) (clusterData, error) {
	d := clusterData{project: proj, canReadServers: v.perms.canInProject("servers.read"),
		canReadWorkers: v.perms.canInProject("workers.read"), canReadStacks: v.perms.canInProject("stacks.read"),
		canLogs: v.perms.canInProject("logs.read")}
	var err error
	if d.stacks, err = v.api.clusterStacks(proj.ID); err == nil {
		if d.services, err = v.api.clusterServices(proj.ID, ""); err == nil {
			d.nodes, err = v.api.clusterNodes(proj.ID)
		}
	}
	if err != nil {
		if d.down = clusterDown(err); d.down == nil {
			return d, err
		}
	}
	return d, nil
}

// toCluster serves the pages that the Cluster page replaced (UI-28): the
// live overview, and the cluster's stacks and services, which go to it.
func (s *server) toCluster(w http.ResponseWriter, r *http.Request, _ *viewer, proj apiProject) {
	http.Redirect(w, r, proj.clusterPath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
}

// clusterPage serves GET /projects/{id}/cluster: the cluster's resources,
// its stacks with their services, and its nodes, live: the overview
// stream's snapshots, every 5 seconds, refresh the page.
func (s *server) clusterPage(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	s.renderCluster(w, r, v, proj, nil, "Cluster")
}

// renderCluster renders the Cluster page, with the service's drawer open
// when drawer is set, titled title.
func (s *server) renderCluster(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, drawer *serviceDrawer,
	title string) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	if proj.isKubernetes() {
		// A Kubernetes project's Cluster page (UI-38).
		s.renderKubeCluster(w, r, v, proj, nil, title, http.StatusOK)
		return
	}
	d, err := loadCluster(v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, title)
	// The Cluster page takes the full width, and makes room for a drawer
	// (UI-57).
	p.live, p.wide, p.drawer = true, true, drawer != nil
	status := http.StatusOK
	if drawer != nil && drawer.status != 0 {
		// A post that failed: the theme switch goes to the drawer.
		status, p.path = drawer.status, proj.servicePath(drawer.id, false)
	}
	s.render(w, r, status, clusterPageView(p, d, drawer))
}

// clusterEvents serves GET /projects/{id}/monitoring/events: the stream of
// the Cluster page. Each of the API's overview snapshots becomes the
// page's body, with the stacks, the services and the nodes fetched again
// at that moment, so that the page refreshes as a whole every 5 seconds.
func (s *server) clusterEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v != nil && !v.perms.canInProject("monitoring.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	proj := apiProject{ID: r.PathValue("id")}
	s.serveLive(w, r, v, liveFeed{
		path: "/projects/" + proj.ID + "/monitoring",
		render: func(e apiEvent) (string, templ.Component, bool) {
			if e.name != snapshotEventName {
				return "", nil, false
			}
			// A Kubernetes project's snapshot (UI-38) has its own body.
			if ks, ok := decodeKubeSnapshot(e.data); ok {
				d, err := loadKube(v, proj, &ks)
				if err != nil {
					d.down = &alert{kind: noticeError, title: "The cluster's views failed.", message: s.failureText(err)}
				}
				return snapshotEventName, kubeBody(d), true
			}
			var snap apiSnapshot
			if json.Unmarshal(e.data, &snap) != nil {
				return "", nil, false
			}
			// A project without a cluster has no Cluster page (P44).
			if !(apiProject{ClusterType: snap.ClusterType}).hasCluster() {
				return "", nil, false
			}
			d, err := loadCluster(v, proj)
			if err != nil {
				d.down = &alert{kind: noticeError, title: "The cluster's views failed.", message: s.failureText(err)}
			}
			d.snap = &snap
			return snapshotEventName, clusterBody(d), true
		},
	})
}

// failureText says what went wrong with err, for a region that can't show
// the error page.
func (s *server) failureText(err error) string {
	if e, ok := asAPIError(err); ok && e.detail != "" {
		return sentence(e.detail)
	}
	return "Something went wrong. Try again later."
}

// stackGroup is a stack of the Cluster page, with its services: a stack in
// the cluster, or the services of no stack.
type stackGroup struct {
	// stack is nil for the services of no stack.
	stack    *apiClusterStack
	services []apiClusterService
}

// key is the group's key, which its details keep across refreshes, and its
// anchor.
func (g stackGroup) key() string {
	if g.stack == nil {
		return "no-stack"
	}
	return stackAnchor(g.stack.Name)
}

// stackAnchor is the id of the stack named name on the Cluster page.
func stackAnchor(name string) string { return "stack-" + name }

// stackGroups returns the stacks, by name, each with its services, then
// the services of no stack, if there are any.
func (d clusterData) stackGroups() []stackGroup {
	var groups []stackGroup
	for i := range d.stacks.Items {
		st := &d.stacks.Items[i]
		g := stackGroup{stack: st}
		for _, svc := range d.services.Items {
			if svc.stackName() == st.Name {
				g.services = append(g.services, svc)
			}
		}
		groups = append(groups, g)
	}
	var none []apiClusterService
	for _, svc := range d.services.Items {
		if svc.stackName() == "" || !slices.ContainsFunc(d.stacks.Items, func(st apiClusterStack) bool { return st.Name == svc.stackName() }) {
			none = append(none, svc)
		}
	}
	if len(none) > 0 {
		groups = append(groups, stackGroup{services: none})
	}
	return groups
}

// workers returns the snapshot's workers, or nil without one, or without
// workers.read.
func (d clusterData) workers() []apiSnapshotWorker {
	if d.snap == nil {
		return nil
	}
	return d.snap.Workers
}

// showsVitals reports whether the page shows the resources and the nodes'
// vitals: for those who may read the workers.
func (d clusterData) showsVitals() bool {
	return d.canReadWorkers && (d.snap == nil || d.snap.Workers != nil)
}

// resources are the cluster's resources, as the Resources section shows
// them (UI-28, UI-55): CPU, memory and storage bars, over the nodes or
// workers that reporting counts, and the note that says what they cover.
type resources struct {
	reporting   int
	cpu, memory usage
	storage     *usage
	note        string
}

// resourceTotals adds up a cluster's resources, node by node or worker by
// worker: CPU, weighted by each one's cores, memory, used of total, and
// every filesystem that a worker reports, once per device (#216). Both
// Cluster pages share it.
type resourceTotals struct {
	cores, busy                      float64
	memUsed, memTotal                uint64
	stUsed, stFree, stTotal          uint64
	filesystems, reporting, storages int
}

// addCPU counts a node's CPU: percent busy, of cores.
func (t *resourceTotals) addCPU(percent, cores float64) {
	t.cores, t.busy = t.cores+cores, t.busy+percent*cores
}

// addMemory counts a node's memory: used, of total.
func (t *resourceTotals) addMemory(used, total uint64) {
	t.memUsed, t.memTotal = t.memUsed+used, t.memTotal+total
}

// addVitals counts a worker's vitals: its CPU, its memory, and the
// filesystems that the cluster's storage counts (countedFilesystems).
func (t *resourceTotals) addVitals(v apiVitals) {
	t.reporting++
	if c := v.CPU; c != nil {
		t.addCPU(c.Percent, float64(c.Cores))
	}
	if m := v.Memory; m != nil {
		t.addMemory(m.Used, m.Total)
	}
	counted := countedFilesystems(v)
	if len(counted) > 0 {
		t.storages++
	}
	for _, fs := range counted {
		t.stUsed, t.stFree, t.stTotal, t.filesystems = t.stUsed+fs.Used, t.stFree+fs.Free, t.stTotal+fs.Total, t.filesystems+1
	}
}

// resources returns the totals' bars, with note: the storage's only when a
// filesystem counts, labelled with how many (#216).
func (t resourceTotals) resources(note string) *resources {
	res := &resources{reporting: t.reporting, note: note, cpu: cpuUsage("resources-cpu", t.busy, t.cores),
		memory: usage{id: "resources-memory", label: "Memory", used: t.memUsed, total: t.memTotal}}
	if t.filesystems > 0 {
		// The bar says what it counts (#216).
		res.storage = &usage{id: "resources-storage", label: "Storage of " + plural(t.filesystems, "filesystem", "filesystems"),
			used: t.stUsed, free: t.stFree, total: t.stTotal, storage: true}
	}
	return res
}

// resources returns the cluster's resources, over the connected workers
// that have reported: CPU, weighted by each worker's cores, memory, and
// every filesystem that they report, once per device (#216); or nil until
// a snapshot comes.
func (d clusterData) resources() *resources {
	if d.snap == nil || d.snap.Workers == nil {
		return nil
	}
	var t resourceTotals
	for _, w := range d.snap.Workers {
		if w.Connected && w.Vitals != nil {
			t.addVitals(*w.Vitals)
		}
	}
	return t.resources(swarmResourcesNote(t.reporting, len(d.snap.Workers)))
}

// resourcesView returns the Resources section's bars, or what it says in
// their place: that the first snapshot is coming, or that no worker has
// reported.
func (d clusterData) resourcesView() (*resources, string) {
	res := d.resources()
	switch {
	case res == nil:
		return nil, waitingForSnapshot
	case res.reporting == 0:
		return nil, "No connected worker has reported its vitals."
	}
	return res, ""
}

// waitingForSnapshot says that the first snapshot is coming.
const waitingForSnapshot = "Waiting for the first snapshot, which comes within 5 seconds."

// swarmResourcesNote says what a Swarm cluster's resources cover: the
// connected workers that have reported, "2 of 3 workers" when that's not
// all of them, and each node's filesystems, once per device.
func swarmResourcesNote(reporting, workers int) string {
	s := "Over the connected workers that have reported their vitals"
	if reporting != workers {
		s += ": " + strconv.Itoa(reporting) + " of " + strconv.Itoa(workers) + " workers"
	}
	return s + ". Storage counts each node's filesystems once per device: its root, Docker's data root, and its disks " +
		"under /mnt, /media and /srv."
}

// nodesUnavailable says why the nodes have no Swarm details.
const nodesUnavailable = "The nodes' Swarm details are unavailable while the cluster can't answer."

// cpuUsage returns the CPU's bar: busy, the cores' percents summed, of
// cores, as "37 % of 12 cores". A Kubernetes node's capacity may give its
// cores in fractions, which count as they are, and show rounded.
func cpuUsage(id string, busy, cores float64) usage {
	u := usage{id: id, label: "CPU", total: 1000}
	if cores > 0 {
		u.used = uint64(math.Round(busy / cores * 10))
	}
	u.textOverride = formatPercent(u.percent()) + " of " + plural(int(math.Round(cores)), "core", "cores")
	return u
}

// countedFilesystems returns the report's filesystems that the cluster's
// storage counts (#216): every one, from a worker of #204 or later, which
// lists each device once, by the major and minor numbers of its mounts.
// From an older worker, which lists the root's and Docker's data root's
// whether they share a disk or not, and from one that couldn't read its
// mounts, neither says a type: then it's the data root's alone, as before.
func countedFilesystems(v apiVitals) []apiFilesystem {
	if slices.ContainsFunc(v.Filesystems, func(f apiFilesystem) bool { return f.Type != "" }) {
		return v.Filesystems
	}
	if fs := olderDataRoot(v); fs != nil {
		return []apiFilesystem{*fs}
	}
	return nil
}

// olderDataRoot returns the filesystem of Docker's data root in a report
// that says no filesystem's type, or nil. The root's comes first, then the
// data root's, so it's the last one; or the only one, the root's of a host
// without Docker, unless the other one failed.
func olderDataRoot(v apiVitals) *apiFilesystem {
	switch len(v.Filesystems) {
	case 0:
		return nil
	case 1:
		if !slices.ContainsFunc(v.Errors, func(e apiCollectorError) bool { return e.Collector == collectorFilesystems }) {
			return &v.Filesystems[0]
		}
		return nil
	}
	return &v.Filesystems[len(v.Filesystems)-1]
}

// nodeCard is a card of the Cluster page's nodes: a Swarm node, with its
// worker's vitals, or a connected worker whose host isn't a node.
type nodeCard struct {
	project apiProject
	// node is nil for a worker that isn't a node, or while the cluster
	// can't answer.
	node *apiClusterNode
	// worker is the node's server's worker, from the snapshot, or nil.
	worker *apiSnapshotWorker
	// notInCluster marks a connected worker whose host isn't a node.
	notInCluster          bool
	showsVitals           bool
	waiting               bool
	canServers, canWorker bool
}

// nodeCards returns the cards of the nodes, by host name, then of the
// connected workers whose hosts aren't nodes; while the cluster can't
// answer, of the connected workers alone.
func (d clusterData) nodeCards() []nodeCard {
	byID := map[string]*apiSnapshotWorker{}
	ws := d.workers()
	for i := range ws {
		byID[ws[i].ID] = &ws[i]
	}
	card := func(n *apiClusterNode, w *apiSnapshotWorker) nodeCard {
		return nodeCard{project: d.project, node: n, worker: w, showsVitals: d.showsVitals(), waiting: d.snap == nil,
			canServers: d.canReadServers, canWorker: d.canReadWorkers}
	}
	var cards []nodeCard
	used := map[string]bool{}
	if d.down == nil {
		for i := range d.nodes.Items {
			n := &d.nodes.Items[i]
			var w *apiSnapshotWorker
			if n.Worker != nil {
				w, used[n.Worker.ID] = byID[n.Worker.ID], true
			}
			cards = append(cards, card(n, w))
		}
	}
	var others []nodeCard
	for i := range ws {
		if w := &ws[i]; w.Connected && !used[w.ID] {
			c := card(nil, w)
			c.notInCluster = d.down == nil
			others = append(others, c)
		}
	}
	slices.SortFunc(others, func(a, b nodeCard) int { return strings.Compare(a.worker.name(), b.worker.name()) })
	return append(cards, others...)
}

// id is the card's element ID.
func (c nodeCard) id() string {
	if c.node != nil {
		return "node-" + c.node.ID
	}
	return "node-worker-" + c.worker.ID
}

// name is the card's title: the node's host name, or the worker's server's
// name.
func (c nodeCard) name() string {
	if c.node != nil {
		return c.node.Hostname
	}
	return c.worker.name()
}

// role is the node's role: Leader, Manager or Worker.
func (c nodeCard) role() string {
	switch {
	case c.node == nil:
		return ""
	case c.node.Leader:
		return "Leader"
	case c.node.Role == "manager":
		return "Manager"
	}
	return "Worker"
}

// workerID is the ID of the card's worker, or "".
func (c nodeCard) workerID() string {
	switch {
	case c.worker != nil:
		return c.worker.ID
	case c.node != nil && c.node.Worker != nil:
		return c.node.Worker.ID
	}
	return ""
}

// vitalsReason says why the card has no vitals, or "" when it has.
func (c nodeCard) vitalsReason() string {
	switch {
	case c.node != nil && c.node.Server == nil:
		return "The node is none of the project's servers, so it has no worker."
	case c.workerID() == "":
		return "The node's server has no worker."
	case c.waiting:
		return waitingForSnapshot
	case c.worker == nil || !c.worker.Connected:
		return "The worker isn't connected."
	case c.worker.Vitals == nil:
		return "The worker hasn't reported its vitals yet."
	}
	return ""
}

// bars returns the card's CPU and memory bars, and its filesystems', from
// its worker's vitals.
func (c nodeCard) bars() []usage { return vitalBars(c.id(), *c.worker.Vitals) }

// vitalBars returns a host's CPU and memory bars, then a bar for each
// filesystem, labelled with its path, as the worker's page has them
// (filesystemBars, #216), from its worker's vitals v, whose element IDs
// start with id: a Swarm node's card (UI-28), or a Kubernetes node's
// (UI-38).
func vitalBars(id string, v apiVitals) []usage {
	cpu := usage{id: id + "-cpu", label: "CPU", unavailable: vitalsFailed(v, collectorCPU)}
	if v.CPU != nil {
		cpu = cpuUsage(id+"-cpu", v.CPU.Percent*float64(v.CPU.Cores), float64(v.CPU.Cores))
	}
	mem := usage{id: id + "-memory", label: "Memory", unavailable: vitalsFailed(v, collectorMemory)}
	if v.Memory != nil {
		mem = usage{id: id + "-memory", label: "Memory", used: v.Memory.Used, total: v.Memory.Total}
	}
	return append([]usage{cpu, mem}, filesystemBars(id, v)...)
}

// vitalsFailed says why the collector failed, from the report's errors.
func vitalsFailed(v apiVitals, collector string) string {
	return vitalsView{report: &v}.failed(collector)
}

// interfaces returns the card's worker's interfaces, host ones first, as
// the worker orders them, and the others, Docker's bridges and loopback,
// apart: nil for a worker too old to send them.
func (c nodeCard) interfaces() (host, others []apiInterface) {
	if c.worker == nil || c.worker.Vitals == nil {
		return nil, nil
	}
	return splitInterfaces(c.worker.Vitals.Interfaces)
}

// splitInterfaces returns the host interfaces, and the others, Docker's
// bridges and loopback, apart, each in the worker's order. A host
// interface that's down and has no address, such as a kernel's tunnel
// device, goes with the others: it holds none of the host's addresses.
func splitInterfaces(ifaces []apiInterface) (host, others []apiInterface) {
	for _, i := range ifaces {
		if i.Kind == interfaceHost && (i.Up || len(i.Addresses) > 0) {
			host = append(host, i)
		} else {
			others = append(others, i)
		}
	}
	return host, others
}

// moreInterfaces names the interfaces under N more: "3 more: Docker's
// bridges and loopback".
func moreInterfaces(others []apiInterface) string {
	var docker, loopback, down bool
	for _, i := range others {
		switch i.Kind {
		case interfaceDocker:
			docker = true
		case interfaceHost:
			down = true
		default:
			loopback = true
		}
	}
	var kinds []string
	if docker {
		kinds = append(kinds, "Docker's bridges")
	}
	if loopback {
		kinds = append(kinds, "loopback")
	}
	if down {
		kinds = append(kinds, "interfaces that are down without addresses")
	}
	s := strconv.Itoa(len(others)) + " more"
	switch len(kinds) {
	case 0:
		return s
	case 1:
		return s + ": " + kinds[0]
	}
	return s + ": " + strings.Join(kinds[:len(kinds)-1], ", ") + " and " + kinds[len(kinds)-1]
}

// workerLinkText says whether the card's worker is connected: its link's
// text.
func (c nodeCard) workerLinkText() string {
	if c.worker != nil && c.worker.Connected || c.worker == nil && c.node != nil && c.node.Worker != nil && c.node.Worker.Connected {
		return "Connected"
	}
	return "Disconnected"
}

// stateNotes are the node's availability and state, when they aren't
// active and ready.
func (c nodeCard) stateNotes() []string {
	if c.node == nil {
		return nil
	}
	var notes []string
	if c.node.Availability != "active" {
		notes = append(notes, availabilityLabel(c.node.Availability))
	}
	if c.node.State != "ready" {
		notes = append(notes, capitalized(c.node.State))
	}
	return notes
}

// observed is when the page's views were observed, and by which worker:
// the nodes', or the stacks' when the nodes failed.
func (d clusterData) observed() observedView {
	return observedOf(cmp.Or(d.nodes.apiObserved, d.stacks.apiObserved))
}
