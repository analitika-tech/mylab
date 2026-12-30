package alerts_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/alerts/alertsapi"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/protocol"
)

// recorder records the changes that the service publishes, as "change rule
// target_type:target_id state severity".
type recorder struct {
	mu      sync.Mutex
	changes []string
}

func (r *recorder) Changed(_ context.Context, c alerts.Change, a alerts.Alert) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changes = append(r.changes, fmt.Sprintf("%s %s %s:%s %s %s", c, a.Rule, a.Target.Type, a.Target.ID, a.State, a.Severity))
	return nil
}

// take returns the changes recorded since the last take.
func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.changes
	r.changes = nil
	return out
}

// fakes of what the engine reads.
type (
	serverTargets map[string][]servers.Target
	names         map[string]map[string]string
	playbookSet   map[string]bool
)

func (f serverTargets) ProjectTargets(_ context.Context, projectID string) ([]servers.Target, error) {
	return f[projectID], nil
}

func (f names) Names(_ context.Context, projectID string) (map[string]string, error) {
	return f[projectID], nil
}

func (f playbookSet) ForRun(_ context.Context, _, id string) (playbooks.Playbook, error) {
	if f[id] {
		return playbooks.Playbook{}, nil
	}
	return playbooks.Playbook{}, playbooks.ErrNotFound
}

type platformPlaybookSet map[string]bool

func (f platformPlaybookSet) ForRun(_ context.Context, id string) (platformplaybooks.Playbook, error) {
	if f[id] {
		return platformplaybooks.Playbook{}, nil
	}
	return platformplaybooks.Playbook{}, apperr.New(apperr.NotFound, "platform_playbook_not_found", "gone")
}

// env is a service with a clock that the test moves.
type env struct {
	w   *testworld.World
	s   *alerts.Service
	rec *recorder
	now time.Time
	ctx context.Context
	// stacks, resources and playbooks are the fakes' contents.
	stacks, resources names
	playbooks         playbookSet
	// mail is what the notifications enqueued in the outbox.
	mail *outbox
}

func newEnv(t *testing.T, scale float64) *env {
	t.Helper()
	w := testworld.New(t)
	e := &env{w: w, rec: &recorder{}, now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), ctx: t.Context(),
		stacks: names{}, resources: names{}, playbooks: playbookSet{}, mail: &outbox{}}
	e.s = e.service(t, scale)
	return e
}

// service returns a new service of the env's database, as after a restart.
func (e *env) service(t *testing.T, scale float64) *alerts.Service {
	t.Helper()
	s := alerts.New(alerts.Deps{
		DB: e.w.DB, RBAC: e.w.RBAC, Servers: serverTargets{"p1": {{ID: "srv-1", Name: "vm-1"}}},
		Stacks: e.stacks, Resources: e.resources, Playbooks: e.playbooks, PlatformPlaybooks: platformPlaybookSet{},
		Publisher: e.rec, Keyring: e.w.Keyring, Renderer: renderer(t), Outbox: e.mail, APIAlert: alertsapi.APIAlert,
		Log: slog.New(slog.DiscardHandler),
	}, alerts.Config{Interval: time.Minute, Retention: 24 * time.Hour, Scale: scale})
	s.SetClock(func() time.Time { return e.now })
	if err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) advance(d time.Duration) { e.now = e.now.Add(d) }

func available() inventory.Part { return inventory.Part{Status: inventory.Available} }

func unavailable(code string) inventory.Part {
	return inventory.Part{Status: inventory.Unavailable, Failure: &inventory.Failure{Code: code}}
}

var swarm = projects.Project{ID: "p1", Name: "shop", ClusterType: projects.Swarm}

// swarmInventory returns a Swarm project's inventory with the server vm-1,
// whose worker is connected, and the service web, whose tasks run as given.
func swarmInventory(running, desired uint64) inventory.Inventory {
	inv := inventory.Inventory{
		Servers: inventory.List[inventory.Server]{Part: available(), Items: []inventory.Server{{
			Server: servers.Server{ID: "srv-1", Name: "vm-1"},
			Worker: &inventory.Worker{Connected: true},
		}}},
		ServerWorkers: available(), ServerNodes: available(), Cluster: available(),
		Nodes: inventory.List[monitoring.Node]{Part: available(), Items: []monitoring.Node{
			{Node: orchestrator.Node{ID: "node-1", Hostname: "vm-1", State: "ready", Availability: "active"}},
		}},
		Services: inventory.List[inventory.ClusterService]{Part: available(), Items: []inventory.ClusterService{{
			ServiceView: monitoring.ServiceView{Service: orchestrator.Service{ID: "svc-web", Name: "shop_web",
				Running: running, Desired: desired}},
		}}},
	}
	if running < desired {
		inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.ServiceUnhealthy,
			Resource: &inventory.Resource{Type: "service", Named: inventory.Named{ID: "svc-web", Name: "shop_web"}}})
	}
	return inv
}

func check(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: the changes are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A service with fewer tasks than it desires starts a pending service_down,
// which fires once that held for the rule's duration, and resolves once the
// service runs again, with its history; one that fires again is a new
// alert.
func TestServiceDown(t *testing.T) {
	e := newEnv(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	check(t, "a healthy service", e.rec.take())

	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "a service down", e.rec.take(), "pending service_down service:svc-web pending critical")
	e.advance(2*time.Minute + 59*time.Second)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "before 3 min", e.rec.take())
	// A watch a few milliseconds sooner than 3 min is one of 3 min.
	e.advance(time.Second - 3*time.Millisecond)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "at 3 min", e.rec.take(), "firing service_down service:svc-web firing critical")
	e.advance(3 * time.Millisecond)
	e.advance(time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "still down", e.rec.take())
	e.advance(time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	check(t, "up again", e.rec.take(), "resolved service_down service:svc-web resolved critical")

	admin := e.w.User(t, rbac.AdminRole)
	list, err := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("the list is %+v, %v", list, err)
	}
	a := list[0]
	if a.Summary != "Service shop_web: 0 of 1 tasks run" || a.Value == nil || *a.Value != 0 || a.Target.Name != "shop_web" ||
		!a.FiredAt.Equal(a.StartedAt.Add(3*time.Minute-3*time.Millisecond)) || !a.ResolvedAt.Equal(a.StartedAt.Add(5*time.Minute)) {
		t.Errorf("the alert is %+v", a)
	}
	d, err := e.s.Get(testworld.As(e.ctx, admin), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, h := range d.History {
		states = append(states, string(h.State)+"@"+h.At.Sub(a.StartedAt).String())
	}
	if !slices.Equal(states, []string{"pending@0s", "firing@2m59.997s", "resolved@5m0s"}) {
		t.Errorf("the history is %v", states)
	}

	// Down again: a new alert.
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "down again", e.rec.take(), "pending service_down service:svc-web pending critical")
	list, _ = e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10)
	if len(list) != 2 || list[0].ID == a.ID || list[0].State != alerts.Pending {
		t.Errorf("after it went down again, the list is %+v", list)
	}
}

// A service whose update is paused is degraded, and listed under Attention
// (#245), but raises no service_down while it runs the tasks that it
// desires, as a start-first update whose new task failed leaves it: the
// rule is about the tasks that run, and the failed deployment raises its
// own alert. Once fewer run, it does.
func TestServiceDownPausedUpdate(t *testing.T) {
	e := newEnv(t, 1)
	inv := swarmInventory(1, 1)
	inv.Services.Items[0].Update = &orchestrator.UpdateStatus{State: "paused"}
	inv.Services.Items[0].Health = monitoring.HealthDegraded
	inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.ServiceUnhealthy,
		Resource: &inventory.Resource{Type: "service", Named: inventory.Named{ID: "svc-web", Name: "shop_web"}}})
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a paused update, its tasks running", e.rec.take())
	inv = swarmInventory(1, 2)
	inv.Services.Items[0].Update = &orchestrator.UpdateStatus{State: "paused"}
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a paused update, a task missing", e.rec.take(), "pending service_down service:svc-web pending critical")
}

// A pending alert whose condition ends before its rule's duration never
// fired: it's cleared, and gone, as a deploy's restarts are.
func TestPendingCleared(t *testing.T) {
	e := newEnv(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	check(t, "a restart", e.rec.take(), "pending service_down service:svc-web pending critical",
		"cleared service_down service:svc-web pending critical")
	admin := e.w.User(t, rbac.AdminRole)
	if list, err := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10); err != nil || len(list) != 0 {
		t.Errorf("after a restart, the list is %+v, %v", list, err)
	}
}

// A part that the watch couldn't read leaves its alerts as they are: a
// cluster that doesn't answer doesn't resolve its services' alerts, nor
// start their durations.
func TestUnknownPartKeepsAlerts(t *testing.T) {
	e := newEnv(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.rec.take()
	inv := swarmInventory(1, 1)
	inv.Services, inv.Cluster, inv.ServerNodes = inventory.List[inventory.ClusterService]{Part: unavailable("cluster_unavailable")},
		unavailable("cluster_unavailable"), unavailable("cluster_unavailable")
	inv.Nodes = inventory.List[monitoring.Node]{Part: unavailable("cluster_unavailable")}
	e.advance(time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a cluster that doesn't answer", e.rec.take())
}

// After a restart, the pending and firing alerts continue from the
// database: a firing one doesn't fire again, and a pending one fires once
// its duration since it started has passed.
func TestRestart(t *testing.T) {
	e := newEnv(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	inv := swarmInventory(0, 1)
	inv.Servers.Items[0].Worker.Connected = false
	inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.WorkerDisconnected,
		Resource: &inventory.Resource{Type: "server", Named: inventory.Named{ID: "srv-1", Name: "vm-1"}}})
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "before the restart", e.rec.take(), "pending service_down service:svc-web pending critical",
		"firing service_down service:svc-web firing critical", "pending worker_disconnected server:srv-1 pending critical")

	// The master is down for a minute: nothing changes meanwhile.
	e.advance(time.Minute)
	e.s = e.service(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a minute after the restart", e.rec.take())
	e.advance(time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "2 min after the worker went", e.rec.take(), "firing worker_disconnected server:srv-1 firing critical")
}

// The rules' durations are as MYLAB_ALERTS_DURATION_SCALE scales them.
func TestDurationScale(t *testing.T) {
	e := newEnv(t, 0.1)
	for _, r := range e.s.Rules() {
		if r.Name == alerts.RuleServiceDown && r.For != 18*time.Second || r.Name == alerts.RuleCPU && r.For != 90*time.Second ||
			r.Name == alerts.RuleRunFailed && r.For != 0 {
			t.Errorf("%s holds for %s", r.Name, r.For)
		}
	}
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(18 * time.Second)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	check(t, "18 s, scaled by 0.1", e.rec.take(), "pending service_down service:svc-web pending critical",
		"firing service_down service:svc-web firing critical")
}

// A Swarm node that isn't ready fires node_down, but a drained one, which
// someone chose, doesn't; a server that isn't a node does; a cluster that
// doesn't answer fires cluster_unavailable, unless it was never formed.
func TestSwarmClusterRules(t *testing.T) {
	e := newEnv(t, 1)
	inv := swarmInventory(1, 1)
	inv.Nodes.Items = append(inv.Nodes.Items,
		monitoring.Node{Node: orchestrator.Node{ID: "node-2", Hostname: "vm-2", State: "down", Availability: "active"}},
		monitoring.Node{Node: orchestrator.Node{ID: "node-3", Hostname: "vm-3", State: "ready", Availability: "drain"}})
	for _, n := range []string{"node-2", "node-3"} {
		inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.NodeNotReady,
			Resource: &inventory.Resource{Type: "node", Named: inventory.Named{ID: n, Name: n}}})
	}
	inv.Attention.Items = append(inv.Attention.Items,
		inventory.Item{Code: inventory.NodeMissing, Resource: &inventory.Resource{Type: "server",
			Named: inventory.Named{ID: "srv-1", Name: "vm-1"}}},
		inventory.Item{Code: inventory.ClusterUnavailable})
	inv.Cluster = unavailable("worker_disconnected")
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a node down", e.rec.take(), "pending node_down node:node-2 pending critical",
		"pending node_down server:srv-1 pending critical", "pending cluster_unavailable cluster:p1 pending critical")

	// Never formed: no cluster_unavailable.
	inv.Unformed = true
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a cluster never formed", e.rec.take(), "cleared cluster_unavailable cluster:p1 pending critical")
}

// A Kubernetes workload with fewer pods ready than it desires fires
// service_down, with its namespace in its target's ID, and a node that
// isn't ready fires node_down.
func TestKubernetesRules(t *testing.T) {
	e := newEnv(t, 1)
	k8s := projects.Project{ID: "p1", Name: "k", ClusterType: projects.Kubernetes}
	inv := inventory.Inventory{
		Servers:       inventory.List[inventory.Server]{Part: available()},
		ServerWorkers: available(),
		Kube: &inventory.Kube{
			Health: available(),
			Nodes: inventory.List[monitoring.KubeNode]{Part: available(), Items: []monitoring.KubeNode{
				{KubeNode: protocol.KubeNode{Name: "vm-5"}}}},
			Namespaces: inventory.List[monitoring.KubeNamespace]{Part: available()},
			Trees: inventory.List[monitoring.KubeTree]{Part: available(), Items: []monitoring.KubeTree{{
				KubeNamespaceTree: protocol.KubeNamespaceTree{Namespace: "shop", Workloads: []protocol.KubeWorkload{
					{Kind: "Deployment", KubeMeta: protocol.KubeMeta{Name: "web"}, Ready: 0, Desired: 2},
					{Kind: "Deployment", KubeMeta: protocol.KubeMeta{Name: "api"}, Ready: 2, Desired: 2},
				}},
			}}},
		},
		Attention: inventory.Attention{List: inventory.List[inventory.Item]{Items: []inventory.Item{
			{Code: inventory.WorkloadNotReady, Resource: &inventory.Resource{Type: "workload",
				Named: inventory.Named{ID: "deployment/web", Name: "shop/web"}}},
			// Ready, while a pod of its rollout fails: its deployment does.
			{Code: inventory.WorkloadNotReady, Resource: &inventory.Resource{Type: "workload",
				Named: inventory.Named{ID: "deployment/api", Name: "shop/api"}}},
			{Code: inventory.NodeNotReady, Resource: &inventory.Resource{Type: "node",
				Named: inventory.Named{ID: "vm-5", Name: "vm-5"}}},
		}}},
	}
	e.s.ApplyWatch(e.ctx, k8s, inv)
	check(t, "a workload down", e.rec.take(), "pending service_down workload:shop/deployment/web pending critical",
		"pending node_down node:vm-5 pending critical")
	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleServiceDown}, "", 10)
	if len(list) != 1 || list[0].Summary != "Deployment shop/web: 0 of 2 ready" || list[0].Target.Name != "shop/web" {
		t.Errorf("the alerts are %+v", list)
	}
}

// report checks a report of the worker of srv-1.
func (e *env) report(cpu, memory float64, disks ...float64) {
	info, v := vitals(cpu, memory, disks...)
	e.s.ApplyVitals(e.ctx, info, v)
}

// vitals returns a report of the worker of srv-1.
func vitals(cpu, memory float64, disks ...float64) (gateway.Info, gateway.Vitals) {
	r := protocol.TelemetryReport{CPU: &protocol.CPU{Percent: cpu}, Memory: &protocol.Memory{Total: 1000, Used: uint64(memory * 10)}}
	paths := []string{"/", "/var/lib/docker"}
	for i, d := range disks {
		used := uint64(d * 10)
		r.Filesystems = append(r.Filesystems, protocol.Filesystem{Path: paths[i], Total: 1000 + uint64(i), Used: used,
			Free: 1000 - used})
	}
	return gateway.Info{WorkerID: "w1", ServerID: "srv-1", ProjectID: "p1"}, gateway.Vitals{Report: r}
}

// The vitals rules: a disk over 85% fires a warning after 5 min, which goes
// up to critical once it's been over 95% for 5 min; the root filesystem and
// Docker's data root are told apart; a collector that failed leaves its
// rule's alerts as they are; and a disk that's freed resolves its alert.
func TestVitals(t *testing.T) {
	e := newEnv(t, 1)
	e.report(50, 50, 87, 20)
	check(t, "a disk at 87%", e.rec.take(), "pending disk server:srv-1 pending warning")
	e.advance(5 * time.Minute)
	e.report(50, 50, 96, 20)
	check(t, "5 min later, at 96%", e.rec.take(), "firing disk server:srv-1 firing warning")
	e.advance(4 * time.Minute)
	e.report(50, 50, 97, 20)
	check(t, "4 min over 95%", e.rec.take())
	e.advance(time.Minute)
	e.report(50, 50, 97, 20)
	check(t, "5 min over 95%", e.rec.take(), "firing disk server:srv-1 firing critical")

	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleDisk}, "", 10)
	if len(list) != 1 || list[0].Summary != "Disk / on vm-1 at 97%" || list[0].Severity != alerts.Critical ||
		list[0].Value == nil || *list[0].Value != 97 {
		t.Errorf("the disk alert is %+v", list)
	}

	// A report without the filesystems: the disk alert stays.
	info, v := vitals(50, 50)
	v.Report.Filesystems = nil
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "no filesystems", e.rec.take())
	// Docker's data root fills too: a second alert.
	e.report(50, 50, 97, 90)
	check(t, "the data root at 90%", e.rec.take(), "pending disk server:srv-1 pending warning")
	e.report(95, 95, 50, 50)
	check(t, "both freed, CPU and memory up", e.rec.take(), "pending memory server:srv-1 pending warning",
		"pending cpu server:srv-1 pending warning", "resolved disk server:srv-1 resolved critical",
		"cleared disk server:srv-1 pending warning")
}

// A disk under /srv is a disk of its own, with its path in its alert
// (#204). A stack's bind volume whose directory is missing fires
// volume_missing, critical, after a minute, one alert per volume; a report
// without the missing volumes, as an older worker's, leaves them as they
// are, and one where the directory is back resolves them.
func TestVolumeMissing(t *testing.T) {
	e := newEnv(t, 1)
	info, v := vitals(10, 10)
	v.Report.Filesystems = []protocol.Filesystem{{Path: "/", Total: 1000, Used: 110, Free: 890},
		{Path: "/srv/media-cluster", Total: 1001, Used: 900, Free: 101, Device: "/dev/sdb", Type: "ext4"}}
	v.Report.MissingVolumes = []protocol.MissingVolume{}
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "a /srv disk at 90%", e.rec.take(), "pending disk server:srv-1 pending warning")
	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleDisk}, "", 10)
	if len(list) != 1 || list[0].Summary != "Disk /srv/media-cluster on vm-1 at 90%" {
		t.Errorf("the disk alert is %+v", list)
	}

	missing := []protocol.MissingVolume{{Name: "media_config", Stack: "media", Device: "/srv/media-cluster/config"},
		{Name: "media_cache", Stack: "media", Device: "/srv/media-cluster/cache"}}
	v.Report.Filesystems = v.Report.Filesystems[:1]
	v.Report.MissingVolumes = missing
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "the disk gone", e.rec.take(), "pending volume_missing server:srv-1 pending critical",
		"pending volume_missing server:srv-1 pending critical", "cleared disk server:srv-1 pending warning")
	e.advance(time.Minute)
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "a minute later", e.rec.take(), "firing volume_missing server:srv-1 firing critical",
		"firing volume_missing server:srv-1 firing critical")
	list, _ = e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleVolumeMissing}, "", 10)
	summaries := []string{}
	for _, a := range list {
		summaries = append(summaries, a.Summary)
		if a.Value != nil {
			t.Errorf("%s has a value, %v", a.Summary, *a.Value)
		}
	}
	slices.Sort(summaries)
	if want := []string{
		"Volume media_cache of the stack media on vm-1: its directory /srv/media-cluster/cache doesn't exist",
		"Volume media_config of the stack media on vm-1: its directory /srv/media-cluster/config doesn't exist",
	}; !slices.Equal(summaries, want) {
		t.Errorf("the alerts say %q", summaries)
	}

	v.Report.MissingVolumes = nil
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "a report without the missing volumes", e.rec.take())
	v.Report.MissingVolumes = missing[:1]
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "the cache back", e.rec.take(), "resolved volume_missing server:srv-1 resolved critical")
	v.Report.MissingVolumes = []protocol.MissingVolume{}
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "the disk back", e.rec.take(), "resolved volume_missing server:srv-1 resolved critical")
}

// A container that keeps restarting, in a bare-metal project's report,
// fires container_restarting, a warning, at once. A report without the
// field, as another type's, or while Docker doesn't answer, leaves it, and
// one that no longer names the container resolves it.
func TestContainerRestarting(t *testing.T) {
	e := newEnv(t, 1)
	info, v := vitals(10, 10)
	v.Report.RestartingContainers = []protocol.RestartingContainer{{ID: "c1", Name: "shop-web-1"}}
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "a container restarting", e.rec.take(), "firing container_restarting server:srv-1 firing warning")
	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{Rule: alerts.RuleContainerRestarting}, "", 10)
	if len(list) != 1 || list[0].Summary != "Container shop-web-1 on vm-1 keeps restarting" {
		t.Errorf("the alert is %+v", list)
	}
	v.Report.RestartingContainers = nil
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "a report without them", e.rec.take())
	v.Report.RestartingContainers = []protocol.RestartingContainer{}
	e.s.ApplyVitals(e.ctx, info, v)
	check(t, "none restarting", e.rec.take(), "resolved container_restarting server:srv-1 resolved warning")
}

// A run that failed fires run_failed at once, and the next successful run
// of the same playbook resolves it, while another playbook's doesn't.
func TestRunFailed(t *testing.T) {
	e := newEnv(t, 1)
	e.playbooks["pb-1"] = true
	failed := playbookruns.Run{ID: "run-1", ProjectID: "p1", Status: playbookruns.Failed, ExitCode: new(2),
		Playbook: playbookruns.PlaybookRef{ID: "pb-1", Name: "backup"}}
	publish := func(r playbookruns.Run) {
		pub := e.s.RunPublisher(nopRunPublisher{})
		err := e.w.DB.WriteTx(e.ctx, func(ctx context.Context, _ *queries.Queries) error { return pub.Updated(ctx, r) })
		if err != nil {
			t.Fatal(err)
		}
		e.s.Drain(e.ctx)
	}
	publish(failed)
	check(t, "a failed run", e.rec.take(), "firing run_failed playbook_run:run-1 firing warning")
	publish(playbookruns.Run{ID: "run-2", ProjectID: "p1", Status: playbookruns.Running,
		Playbook: playbookruns.PlaybookRef{ID: "pb-1", Name: "backup"}})
	publish(playbookruns.Run{ID: "run-3", ProjectID: "p1", Status: playbookruns.Succeeded,
		Playbook: playbookruns.PlaybookRef{BuiltinKey: "swarm-cluster", Name: "Swarm cluster"}})
	check(t, "a running run, and another playbook's success", e.rec.take())
	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10)
	if len(list) != 1 || list[0].Summary != "Run of backup failed with exit code 2" {
		t.Errorf("the alerts are %+v", list)
	}
	publish(playbookruns.Run{ID: "run-4", ProjectID: "p1", Status: playbookruns.Succeeded,
		Playbook: playbookruns.PlaybookRef{ID: "pb-1", Name: "backup"}})
	check(t, "the playbook's success", e.rec.take(), "resolved run_failed playbook_run:run-1 resolved warning")

	// A playbook that's deleted can't succeed again: its alerts resolve.
	timedOut := failed
	timedOut.ID, timedOut.ExitCode, timedOut.Error = "run-5", nil, &playbookruns.Error{Code: playbookruns.ErrorTimeout}
	publish(timedOut)
	delete(e.playbooks, "pb-1")
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	check(t, "a deleted playbook", e.rec.take(), "firing run_failed playbook_run:run-5 firing warning",
		"resolved run_failed playbook_run:run-5 resolved warning")
}

type nopRunPublisher struct{}

func (nopRunPublisher) Updated(context.Context, playbookruns.Run) error { return nil }

type nopDeploymentPublisher struct{}

func (nopDeploymentPublisher) Updated(context.Context, deployments.Deployment) error { return nil }

// A deployment that failed fires deployment_failed, named after its stack
// or resource, and the next successful deployment of the same resolves it.
func TestDeploymentFailed(t *testing.T) {
	e := newEnv(t, 1)
	e.stacks["p1"] = map[string]string{"shop": "st-1"}
	e.resources["p1"] = map[string]string{"res-1": "web"}
	publish := func(d deployments.Deployment) {
		pub := e.s.DeploymentPublisher(nopDeploymentPublisher{})
		err := e.w.DB.WriteTx(e.ctx, func(ctx context.Context, _ *queries.Queries) error { return pub.Updated(ctx, d) })
		if err != nil {
			t.Fatal(err)
		}
		e.s.Drain(e.ctx)
	}
	publish(deployments.Deployment{ID: "d-1", ProjectID: "p1", StackID: "st-1", Action: stacks.ActionDeploy, Status: stacks.StatusFailed})
	publish(deployments.Deployment{ID: "d-2", ProjectID: "p1", ResourceID: "res-1", Action: stacks.ActionDeploy, Status: stacks.StatusFailed})
	check(t, "two failed deployments", e.rec.take(), "firing deployment_failed deployment:d-1 firing critical",
		"firing deployment_failed deployment:d-2 firing critical")
	admin := e.w.User(t, rbac.AdminRole)
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10)
	if len(list) != 2 || list[1].Summary != "Deploy of stack shop failed" || list[1].Target.Name != "shop" ||
		list[0].Summary != "Deploy of resource web failed" {
		t.Errorf("the alerts are %+v", list)
	}
	publish(deployments.Deployment{ID: "d-3", ProjectID: "p1", StackID: "st-1", Action: stacks.ActionDeploy, Status: stacks.StatusSucceeded})
	check(t, "the stack's success", e.rec.take(), "resolved deployment_failed deployment:d-1 resolved critical")
	// The resource is deleted: its alert resolves.
	delete(e.resources["p1"], "res-1")
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	check(t, "a deleted resource", e.rec.take(), "resolved deployment_failed deployment:d-2 resolved critical")
}

// A project's deletion resolves its alerts, which are kept as history; the
// vitals' alerts of a server without a worker any more resolve.
func TestGoneTargets(t *testing.T) {
	e := newEnv(t, 1)
	e.report(95, 50, 50)
	inv := swarmInventory(1, 1)
	inv.Servers.Items[0].Worker = nil
	e.s.ApplyWatch(e.ctx, swarm, inv)
	check(t, "a server without a worker", e.rec.take(), "pending cpu server:srv-1 pending warning",
		"cleared cpu server:srv-1 pending warning")

	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.rec.take()
	e.s.ProjectDeleted(e.ctx, "p1")
	e.s.Drain(e.ctx)
	check(t, "the project's deletion", e.rec.take(), "resolved service_down service:svc-web resolved critical")
}

// A user lists and gets the alerts of the projects in which they hold
// alerts.read; another project's are a 404, not a 403; scope=platform needs
// alerts.read_all; and an admin reads every project's, deleted ones' too.
func TestReadAccess(t *testing.T) {
	e := newEnv(t, 1)
	owner, viewer, outsider := e.w.User(t), e.w.User(t), e.w.User(t)
	a, b := e.w.Project(t, owner), e.w.Project(t, owner)
	e.w.Bind(t, a, viewer, rbac.ViewerRole)
	noAlerts := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	e.w.Bind(t, b, viewer, noAlerts.Name)
	for _, p := range []string{a, b} {
		e.s.ApplyWatch(e.ctx, projects.Project{ID: p, ClusterType: projects.Swarm}, swarmInventory(0, 1))
	}
	ids := func(u users.User, f alerts.Filter) ([]string, error) {
		list, err := e.s.List(testworld.As(e.ctx, u), f, "", 10)
		var out []string
		for _, al := range list {
			out = append(out, al.ProjectID)
		}
		return out, err
	}
	if got, err := ids(viewer, alerts.Filter{}); err != nil || !slices.Equal(got, []string{a}) {
		t.Errorf("the viewer's alerts are of %v, %v; want %s's", got, err, a)
	}
	if _, err := ids(viewer, alerts.Filter{ProjectID: b}); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the viewer's alerts of b, without alerts.read: %v, want a 403", err)
	}
	if _, err := ids(outsider, alerts.Filter{ProjectID: a}); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("an outsider's alerts of a: %v, want a 404", err)
	}
	if got, err := ids(outsider, alerts.Filter{}); err != nil || len(got) != 0 {
		t.Errorf("an outsider's alerts are %v, %v", got, err)
	}
	if _, err := ids(viewer, alerts.Filter{Platform: true}); !apperr.Is(err, apperr.Forbidden) {
		t.Errorf("the viewer's platform list: %v, want a 403", err)
	}
	admin := e.w.User(t, rbac.AdminRole)
	if got, err := ids(admin, alerts.Filter{Platform: true}); err != nil || len(got) != 2 {
		t.Errorf("the admin's platform list is %v, %v", got, err)
	}
	list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{ProjectID: b}, "", 10)
	if _, err := e.s.Get(testworld.As(e.ctx, viewer), list[0].ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("the viewer's get of b's alert: %v, want a 404", err)
	}
	for _, c := range []struct {
		u    users.User
		p    string
		want bool
	}{{viewer, a, true}, {viewer, b, false}, {outsider, a, false}, {admin, b, true}} {
		if got, err := e.s.Readable(e.ctx, c.u.ID, c.p); err != nil || got != c.want {
			t.Errorf("Readable(%s, %s) = %v, %v, want %v", c.u.Email, c.p, got, err, c.want)
		}
	}
	// Pages, newest first.
	page, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 1)
	next, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, page[0].ID, 1)
	if len(page) != 1 || len(next) != 1 || page[0].ProjectID != b || next[0].ProjectID != a {
		t.Errorf("the pages are %+v and %+v", page, next)
	}
}

// The retention job deletes the alerts that resolved before the time, with
// their history, and keeps the pending and firing ones.
func TestPrune(t *testing.T) {
	e := newEnv(t, 1)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(0, 1))
	e.s.ApplyWatch(e.ctx, swarm, swarmInventory(1, 1))
	e.report(95, 50)
	n, err := e.s.Prune(e.ctx, e.now.Add(time.Second))
	if err != nil || n != 1 {
		t.Errorf("Prune deleted %d, %v; want 1", n, err)
	}
	admin := e.w.User(t, rbac.AdminRole)
	if list, _ := e.s.List(testworld.As(e.ctx, admin), alerts.Filter{}, "", 10); len(list) != 1 || list[0].Rule != alerts.RuleCPU {
		t.Errorf("after the prune, the alerts are %+v", list)
	}
}

// projectList and watcher are fakes of the engine's watches.
type projectList []projects.Project

func (f projectList) All(context.Context) ([]projects.Project, error) { return f, nil }

type watcher struct{ inv inventory.Inventory }

func (f watcher) Watch(context.Context, projects.Project) (inventory.Inventory, error) {
	return f.inv, nil
}

// The engine watches every project every interval, checks the vitals that
// the gateway hands it, and, as it stops, does what's queued: the alert of
// a run that just failed.
func TestEngine(t *testing.T) {
	e := newEnv(t, 1)
	s := alerts.New(alerts.Deps{
		DB: e.w.DB, RBAC: e.w.RBAC, Projects: projectList{swarm}, Inventory: watcher{inv: swarmInventory(0, 1)},
		Servers: serverTargets{"p1": {{ID: "srv-1", Name: "vm-1"}}}, Publisher: e.rec, Log: slog.New(slog.DiscardHandler),
	}, alerts.Config{Interval: 20 * time.Millisecond, Retention: time.Hour})
	if err := s.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	info, v := vitals(95, 50)
	s.ObserveVitals(info, v)
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.rec.mu.Lock()
		got := slices.Clone(e.rec.changes)
		e.rec.mu.Unlock()
		if slices.Contains(got, "pending service_down service:svc-web pending critical") &&
			slices.Contains(got, "pending cpu server:srv-1 pending warning") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the engine published %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	pub := s.RunPublisher(nopRunPublisher{})
	err := e.w.DB.WriteTx(e.ctx, func(ctx context.Context, _ *queries.Queries) error {
		return pub.Updated(ctx, playbookruns.Run{ID: "run-1", ProjectID: "p1", Status: playbookruns.Failed,
			Playbook: playbookruns.PlaybookRef{BuiltinKey: "swarm-cluster", Name: "Swarm cluster"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.rec.take(); !slices.Contains(got, "firing run_failed playbook_run:run-1 firing warning") {
		t.Errorf("after the stop, the changes are %v", got)
	}
}

// A project of a type without a cluster (P44) fires what its servers do,
// and nothing about a cluster.
func TestWithoutClusterRules(t *testing.T) {
	e := newEnv(t, 1)
	na := inventory.Part{Status: inventory.NotApplicable}
	inv := swarmInventory(1, 1)
	inv.Cluster, inv.ServerNodes, inv.Nodes.Part, inv.Services = na, na, na, inventory.List[inventory.ClusterService]{Part: na}
	inv.Nodes.Items = nil
	inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.WorkerDisconnected,
		Resource: &inventory.Resource{Type: "server", Named: inventory.Named{ID: "srv-1", Name: "vm-1"}}})
	bare := swarm
	bare.ClusterType = projects.BareMetal
	e.s.ApplyWatch(e.ctx, bare, inv)
	check(t, "a disconnected worker", e.rec.take(), "pending worker_disconnected server:srv-1 pending critical")
}
