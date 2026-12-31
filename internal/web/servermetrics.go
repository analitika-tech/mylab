package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// The metrics of a project's servers, on its overview, in every project
// type (issue #20): the totals, then a card for each server, live from the
// overview stream, as the Cluster page is. A connected cluster has no
// servers (K8S-11), and its nodes are there in their place.

// serverMetricsID is the id of the element whose content the overview's
// snapshots replace.
const serverMetricsID = "server-metrics"

// serverMetricsPath is the path of the stream of the overview's metrics.
func (p apiProject) serverMetricsPath() string { return projectPath(p.ID) + "/overview/events" }

// serverMetrics is the overview's metrics: of the project's servers, or of
// a connected cluster's nodes.
type serverMetrics struct {
	project apiProject
	// servers are the project's, or nil for a viewer who may not read them:
	// the cards are then the workers' alone.
	servers    []apiServer
	canServers bool
	// snap is the latest snapshot, or nil until the first one comes.
	snap *apiSnapshot
	// kube is a connected cluster's nodes, from its snapshot, or nil.
	kube *kubeData
}

// overviewServers returns the project's servers for its overview, and
// whether the viewer may read them, and they could be.
func (s *server) overviewServers(v *viewer, proj apiProject) ([]apiServer, bool) {
	if !v.perms.canInProject("servers.read") {
		return nil, false
	}
	list, err := v.api.servers(proj.ID)
	if err != nil {
		s.log.Warn("can't list the servers for the project's overview", "error", err.Error())
		return nil, false
	}
	return list, true
}

// serverMetricsAllowed reports whether the viewer sees the overview's
// metrics: the snapshots take monitoring.read, and the workers' vitals
// workers.read.
func serverMetricsAllowed(v *viewer) bool {
	return v.perms.canInProject("monitoring.read") && v.perms.canInProject("workers.read")
}

// newServerMetrics returns the overview's metrics before the first
// snapshot, of the servers in list, unless known is false; or nil for a
// viewer who may not see them, and in a project that has no servers yet.
func newServerMetrics(v *viewer, proj apiProject, list []apiServer, known bool) *serverMetrics {
	if !serverMetricsAllowed(v) || known && len(list) == 0 && !proj.isConnected() {
		return nil
	}
	return &serverMetrics{project: proj, servers: list, canServers: known}
}

// serverMetricsEvents serves GET /projects/{id}/overview/events: the
// stream of the overview's metrics. Each of the API's overview snapshots
// becomes the section's body, with the servers listed again at that moment.
func (s *server) serverMetricsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v == nil {
		s.endLive(w, r, sessionEnded)
		return
	}
	if !serverMetricsAllowed(v) {
		s.endLive(w, r, notAllowed)
		return
	}
	proj, err := v.api.project(r.PathValue("id"))
	switch {
	case isUnauthenticated(err):
		s.endLive(w, r, sessionEnded)
		return
	case refused(err):
		s.endLive(w, r, notAllowed)
		return
	case err != nil:
		_, status := s.failure(r, err)
		passRetryAfter(w, err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	s.serveLive(w, r, v, liveFeed{
		path: "/projects/" + proj.ID + "/monitoring",
		render: func(e apiEvent) (string, templ.Component, bool) {
			if e.name != snapshotEventName {
				return "", nil, false
			}
			m := serverMetrics{project: proj}
			if proj.isConnected() {
				ks, ok := decodeKubeSnapshot(e.data)
				if !ok {
					return "", nil, false
				}
				m.kube = new(kubeOfSnapshot(v, proj, ks))
				return snapshotEventName, serverMetricsBody(m), true
			}
			var snap apiSnapshot
			if json.Unmarshal(e.data, &snap) != nil {
				return "", nil, false
			}
			m.snap = &snap
			m.servers, m.canServers = s.overviewServers(v, proj)
			return snapshotEventName, serverMetricsBody(m), true
		},
	})
}

// workers returns the snapshot's workers: those of the cluster's servers,
// and the database servers'.
func (m serverMetrics) workers() []apiSnapshotWorker {
	if m.snap == nil {
		return nil
	}
	return slices.Concat(m.snap.Workers, m.snap.DatabaseWorkers)
}

// resourcesView returns the totals' bars, over every server whose worker
// is connected and has reported, or what shows in their place.
func (m serverMetrics) resourcesView() (*resources, string) {
	if m.snap == nil {
		return nil, waitingForSnapshot
	}
	var t resourceTotals
	for _, w := range m.workers() {
		if w.Connected && w.Vitals != nil {
			t.addVitals(*w.Vitals)
		}
	}
	if t.reporting == 0 {
		return nil, "No connected worker has reported its vitals."
	}
	note := "Over the servers whose workers are connected and have reported their vitals"
	if n := len(m.cards()); t.reporting != n {
		note += ": " + strconv.Itoa(t.reporting) + " of " + plural(n, "server", "servers")
	}
	return t.resources(note + ". Storage counts each server's filesystems once per device: its root, Docker's data root, " +
		"and its disks under /mnt, /media and /srv."), ""
}

// serverCard is a server's card on the overview, with its worker's vitals.
type serverCard struct {
	project apiProject
	// serverID is "" once the worker's server is gone.
	serverID, name string
	// address is where the master connects to the server, or "" for a viewer
	// who may not read the servers.
	address string
	// worker is the server's active worker, or nil when it has none, or
	// while waiting for the first snapshot.
	worker     *apiSnapshotWorker
	waiting    bool
	canServers bool
}

// cards returns a card for each server, by name, and for each worker of
// the snapshot whose server isn't among them.
func (m serverMetrics) cards() []serverCard {
	ws := m.workers()
	byServer := map[string]*apiSnapshotWorker{}
	for i := range ws {
		if ws[i].Server != nil {
			byServer[ws[i].Server.ID] = &ws[i]
		}
	}
	var cards []serverCard
	for _, srv := range m.servers {
		cards = append(cards, serverCard{project: m.project, serverID: srv.ID, name: srv.Name, address: srv.Address,
			worker: byServer[srv.ID], waiting: m.snap == nil, canServers: true})
		delete(byServer, srv.ID)
	}
	for i := range ws {
		w := &ws[i]
		switch {
		case w.Server == nil:
			cards = append(cards, serverCard{project: m.project, name: w.name(), worker: w})
		case byServer[w.Server.ID] != nil:
			cards = append(cards, serverCard{project: m.project, serverID: w.Server.ID, name: w.name(), worker: w,
				canServers: m.canServers})
		}
	}
	slices.SortStableFunc(cards, func(a, b serverCard) int { return strings.Compare(a.name, b.name) })
	return cards
}

// id is the card's element ID.
func (c serverCard) id() string {
	if c.serverID != "" {
		return "server-" + c.serverID
	}
	return "server-worker-" + c.worker.ID
}

// connection returns how the card shows whether the server's worker is
// connected, or ok false while waiting for the first snapshot.
func (c serverCard) connection() (st status, label string, ok bool) {
	switch {
	case c.waiting:
		return status{}, "", false
	case c.worker == nil:
		return statusInactive, "No worker", true
	case c.worker.Connected:
		return statusSuccess, "Connected", true
	}
	return statusFailed, "Disconnected", true
}

// vitalsReason says why the card has no vitals, or "" when it has.
func (c serverCard) vitalsReason() string {
	switch {
	case c.waiting:
		return waitingForSnapshot
	case c.worker == nil:
		return "The server has no worker. Install one with worker-install."
	case !c.worker.Connected:
		return "The worker isn't connected."
	case c.worker.Vitals == nil:
		return "The worker hasn't reported its vitals yet."
	}
	return ""
}

// interfaces returns the server's network interfaces, host ones first, and
// the others apart, or nil without vitals.
func (c serverCard) interfaces() (host, others []apiInterface) {
	if c.worker == nil || c.worker.Vitals == nil {
		return nil, nil
	}
	return splitInterfaces(c.worker.Vitals.Interfaces)
}
