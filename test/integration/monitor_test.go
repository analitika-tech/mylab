package integration_test

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // The backup's driver.

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/monitoring"
	"github.com/analitika-tech/myLab/internal/master/monitoring/monitoringapi"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/workers/workersapi"
)

// monitorLab is a lab whose master serves the views of the cluster, and
// whose worker's engine replays the dev lab's recorded JSON, with the
// project's stack rec defined.
func monitorLab(t *testing.T) *lab {
	t.Helper()
	l := newLabWith(t, func(l *lab, a *api.API) {
		log := slog.New(slog.DiscardHandler)
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
		srv := servers.New(w.DB, w.RBAC, l.keys, w.Audit)
		mon := monitoring.New(monitoring.Deps{
			RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(orchestrator.NewSwarm(l.gw, srv, log)),
			Servers: srv, Workers: l.ws, Connections: l.gw, StackNames: st, MaskSets: vars, Log: log,
		})
		monitoringapi.RegisterMonitoring(a, mon)
		monitoringapi.RegisterOverview(a, mon.NewOverviews(l.gw), streams.New(l.sessions, w.RBAC, nil, log), w.RBAC)
		if l.stackID == "" {
			s, _, err := st.Create(testworld.As(t.Context(), l.owner), l.project, stacks.NewStack{Name: "rec",
				Content: "services:\n  web:\n    image: registry:5000/whoami\n"})
			if err != nil {
				t.Fatal(err)
			}
			l.stackID = s.ID
		}
	})
	if err := l.engine.Replay("../../internal/worker/swarm/swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return l
}

// rows counts the rows of every table, in a backup of the database.
func rows(t *testing.T, l *lab) map[string]int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := l.w.DB.Backup(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tables := func() []string {
		rs, err := db.QueryContext(t.Context(), "SELECT name FROM sqlite_master WHERE type = 'table'")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rs.Close() }()
		var out []string
		for rs.Next() {
			var name string
			if err := rs.Scan(&name); err != nil {
				t.Fatal(err)
			}
			out = append(out, name)
		}
		return out
	}()
	out := map[string]int{}
	for _, table := range tables {
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil { //nolint:gosec // G202: sqlite_master's names.
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

// The recorded services of the dev lab.
const (
	recWeb   = "9uw3nzucftmtiknwwdcfa4f44"
	recAgent = "1l1xgvewft41kft0ke6uqefem"
)

// views are the paths of every view, with the dev lab's recorded IDs.
func views(l *lab) []string {
	return []string{
		"/cluster", "/cluster/nodes", "/cluster/stacks", "/stacks/" + l.stackID + "/services", "/services",
		"/services?stack=rec", "/services/" + recWeb, "/services/" + recWeb + "/tasks",
		"/services/" + recWeb + "/tasks?history=true",
	}
}

// Every view answers from the worker, live, and adds no row to any table;
// once the worker has stopped, and the 2 s reuse has passed, every one is
// a 503 cluster_unavailable, at once.
func TestViewsEndToEnd(t *testing.T) {
	l := monitorLab(t)
	before := rows(t, l)
	bodies := map[string]string{}
	for _, path := range views(l) {
		code, body := l.call(http.MethodGet, path, nil)
		if code != http.StatusOK {
			t.Errorf("GET %s = %d, %s", path, code, body)
		}
		bodies[path] = string(body)
		if strings.Contains(string(body), "recorded-env-value-7f3a") {
			t.Errorf("GET %s holds an environment variable's value", path)
		}
	}
	var health monitoringapi.ClusterHealth
	if err := json.Unmarshal([]byte(bodies["/cluster"]), &health); err != nil || !health.Quorum || health.Leader == nil ||
		health.Leader.Hostname != "vm-1" || health.Nodes.Ready != 3 || health.Source.WorkerID != l.workerID ||
		health.Source.ServerName != "vm-1" || health.ObservedAt.IsZero() {
		t.Errorf("the cluster is %+v, %v", health, err)
	}
	var st monitoringapi.ClusterStackList
	if err := json.Unmarshal([]byte(bodies["/cluster/stacks"]), &st); err != nil || len(st.Items) != 2 ||
		st.Items[1].Name != "rec" || st.Items[1].Definition == nil || st.Items[1].Definition.ID != l.stackID ||
		st.Items[1].Health != "ok" || st.Items[0].Health != "empty" || st.NextCursor != nil {
		t.Errorf("the stacks are %+v, %v", st, err)
	}
	var svc monitoringapi.ClusterServiceList
	if err := json.Unmarshal([]byte(bodies["/stacks/"+l.stackID+"/services"]), &svc); err != nil || len(svc.Items) != 2 {
		t.Errorf("rec's services are %+v, %v", svc, err)
	}
	// The image digest that the lab's rec_web is pinned to (MON-04).
	const digest = "sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300"
	for _, s := range svc.Items {
		if s.Name == "rec_web" && (s.Image != "registry:5000/whoami:v1.12.0" || s.ImageDigest == nil || *s.ImageDigest != digest) {
			t.Errorf("rec_web's image is %q, %v", s.Image, s.ImageDigest)
		}
	}
	var detail monitoringapi.ClusterServiceDetail
	if err := json.Unmarshal([]byte(bodies["/services/"+recWeb]), &detail); err != nil || detail.ImageDigest == nil ||
		*detail.ImageDigest != digest || detail.PreviousImage == nil || *detail.PreviousImage != "registry:5000/whoami:v1.12.0" ||
		detail.PreviousImageDigest == nil || *detail.PreviousImageDigest != digest {
		t.Errorf("rec_web's detail is %+v, %v", detail, err)
	}
	// The lists have the ports and the networks that the detail has
	// (MON-05), and a service with none has empty lists.
	var all monitoringapi.ClusterServiceList
	if err := json.Unmarshal([]byte(bodies["/services"]), &all); err != nil || len(all.Items) != 3 {
		t.Errorf("the services are %+v, %v", all, err)
	}
	if len(detail.Ports) != 1 || detail.Ports[0].PublishedPort != 8001 || !slices.Equal(detail.Networks, []string{"rec_default"}) {
		t.Errorf("rec_web publishes %+v, on the networks %v", detail.Ports, detail.Networks)
	}
	for _, s := range slices.Concat(all.Items, svc.Items) {
		switch {
		case s.Name == "rec_web" && (!slices.Equal(s.Ports, detail.Ports) || !slices.Equal(s.Networks, detail.Networks)):
			t.Errorf("in a list, rec_web publishes %+v, on the networks %v", s.Ports, s.Networks)
		case s.Name == "plain" && (s.Ports == nil || len(s.Ports) != 0 || s.Networks == nil || len(s.Networks) != 0):
			t.Errorf("in a list, plain publishes %#v, on the networks %#v", s.Ports, s.Networks)
		}
	}
	var tasks monitoringapi.ClusterTaskList
	if err := json.Unmarshal([]byte(bodies["/services/"+recWeb+"/tasks?history=true"]), &tasks); err != nil || len(tasks.Items) != 4 {
		t.Errorf("rec_web's tasks with history are %+v, %v", tasks, err)
	}
	for _, task := range tasks.Items {
		if task.ImageDigest == nil || *task.ImageDigest != digest {
			t.Errorf("rec_web's task %s runs %v", task.ID, task.ImageDigest)
		}
	}
	for _, path := range []string{"/services/rec_web", "/services/" + recWeb[:12], "/services/" + recAgent[:24] + "z/tasks"} {
		if code, body := l.call(http.MethodGet, path, nil); code != http.StatusNotFound ||
			!strings.Contains(string(body), "service_not_found") {
			t.Errorf("GET %s = %d, %s", path, code, body)
		}
	}
	after := rows(t, l)
	for table, n := range after {
		if before[table] != n {
			t.Errorf("the table %s had %d rows, and %d after the views", table, before[table], n)
		}
	}

	l.stopWorker()
	l.waitFor(5*time.Second, "disconnected", func(w workersapi.Worker) bool { return !w.Connected })
	time.Sleep(orchestrator.ShareFor)
	for _, path := range views(l) {
		start := time.Now()
		code, body := l.call(http.MethodGet, path, nil)
		if code != http.StatusServiceUnavailable || !strings.Contains(string(body), "cluster_unavailable") {
			t.Errorf("GET %s without the worker = %d, %s", path, code, body)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("GET %s without the worker took %s", path, took)
		}
	}
}

// The overview stream sends snapshots of the live cluster, and adds no row
// to any table while it runs; once the worker has stopped, a snapshot says
// unavailable within two intervals, with the workers still in it.
func TestOverviewEndToEnd(t *testing.T) {
	l := monitorLab(t)
	before := rows(t, l)
	resp := l.do(http.MethodGet, "/monitoring", nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET monitoring = %d", resp.StatusCode)
	}
	snapshots := make(chan monitoringapi.Snapshot, 16)
	go func() {
		defer close(snapshots)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok && strings.Contains(data, "observed_at") {
				var s monitoringapi.Snapshot
				if json.Unmarshal([]byte(data), &s) == nil {
					snapshots <- s
				}
			}
		}
	}()
	next := func() monitoringapi.Snapshot {
		t.Helper()
		select {
		case s, ok := <-snapshots:
			if !ok {
				t.Fatal("the stream ended")
			}
			return s
		case <-time.After(15 * time.Second):
			t.Fatal("no snapshot came")
			return monitoringapi.Snapshot{}
		}
	}
	first := next()
	if first.Cluster.Status != "available" || first.Cluster.Health == nil || !first.Cluster.Health.Quorum ||
		first.Services["ok"] != 3 || first.Stacks["ok"] != 1 || first.Stacks["empty"] != 1 || len(first.Workers) != 1 ||
		!first.Workers[0].Connected {
		t.Errorf("the first snapshot is %+v", first)
	}
	if after := rows(t, l); !maps.Equal(before, after) {
		t.Errorf("the tables changed while the stream ran: %v, then %v", before, after)
	}
	stopped := time.Now()
	l.stopWorker()
	for {
		s := next()
		if s.Cluster.Status == "unavailable" {
			if s.Cluster.Error == nil || s.Cluster.Error.Code != "cluster_unavailable" || s.Services != nil ||
				s.Cluster.Health != nil || len(s.Workers) != 1 || s.Workers[0].Connected {
				t.Errorf("the unavailable snapshot is %+v", s)
			}
			break
		}
	}
	if took := time.Since(stopped); took > 2*monitoring.OverviewEvery {
		t.Errorf("the snapshot said unavailable %s after the worker stopped", took)
	}
}
