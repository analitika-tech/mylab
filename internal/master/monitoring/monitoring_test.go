package monitoring_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Health has its table: replicated, global, job and scaled-to-zero
// services, a paused update or rollback making a service degraded at best
// (#245), and stacks.
func TestHealth(t *testing.T) {
	for _, tt := range []struct {
		mode             string
		running, desired uint64
		update           string
		want             monitoring.Health
	}{
		{"replicated", 2, 2, "", monitoring.HealthOK},
		{"replicated", 3, 2, "", monitoring.HealthOK}, // a rolling update's extra task
		{"replicated", 1, 2, "", monitoring.HealthDegraded},
		{"replicated", 0, 2, "", monitoring.HealthDown},
		{"replicated", 0, 0, "", monitoring.HealthScaledToZero},
		{"global", 3, 3, "", monitoring.HealthOK},
		{"global", 2, 3, "", monitoring.HealthDegraded},
		{"global", 0, 3, "", monitoring.HealthDown},
		{"replicated-job", 0, 1, "", monitoring.HealthJob},
		{"global-job", 3, 3, "", monitoring.HealthJob},
		{"replicated", 2, 2, "paused", monitoring.HealthDegraded}, // a start-first update whose new task failed
		{"replicated", 2, 2, "rollback_paused", monitoring.HealthDegraded},
		{"replicated", 1, 2, "paused", monitoring.HealthDegraded},
		{"replicated", 0, 2, "paused", monitoring.HealthDown},
		{"replicated", 0, 0, "paused", monitoring.HealthDegraded},
		{"global", 3, 3, "paused", monitoring.HealthDegraded},
		{"replicated", 2, 2, "updating", monitoring.HealthOK},
		{"replicated", 2, 2, "completed", monitoring.HealthOK},
		{"replicated", 2, 2, "rollback_started", monitoring.HealthOK},
		{"replicated", 2, 2, "rollback_completed", monitoring.HealthOK},
		{"replicated-job", 0, 1, "paused", monitoring.HealthJob},
	} {
		s := orchestrator.Service{Mode: tt.mode, Running: tt.running, Desired: tt.desired}
		if tt.update != "" {
			s.Update = &orchestrator.UpdateStatus{State: tt.update}
		}
		if got := monitoring.ServiceHealth(s); got != tt.want {
			t.Errorf("a %s service with %d of %d tasks, its update %q, is %s, want %s", tt.mode, tt.running, tt.desired,
				tt.update, got, tt.want)
		}
	}
	for _, tt := range []struct {
		services []monitoring.Health
		want     monitoring.Health
	}{
		{nil, monitoring.HealthEmpty},
		{[]monitoring.Health{monitoring.HealthOK, monitoring.HealthJob}, monitoring.HealthOK},
		{[]monitoring.Health{monitoring.HealthScaledToZero, monitoring.HealthJob}, monitoring.HealthScaledToZero},
		{[]monitoring.Health{monitoring.HealthOK, monitoring.HealthDegraded, monitoring.HealthScaledToZero}, monitoring.HealthDegraded},
		{[]monitoring.Health{monitoring.HealthDegraded, monitoring.HealthDown}, monitoring.HealthDown},
		{[]monitoring.Health{monitoring.HealthJob}, monitoring.HealthJob},
	} {
		if got := monitoring.StackHealth(tt.services); got != tt.want {
			t.Errorf("a stack of %v is %s, want %s", tt.services, got, tt.want)
		}
	}
}

// fakeCluster answers the views as the test sets them, and counts the
// queries.
type fakeCluster struct {
	orchestrator.Orchestrator
	nodes    []orchestrator.Node
	stacks   []orchestrator.Stack
	services []orchestrator.Service
	detail   orchestrator.ServiceDetail
	queries  atomic.Int32
}

func (f *fakeCluster) observed() orchestrator.Observed {
	return orchestrator.Observed{At: time.Now(), Source: orchestrator.Target{WorkerID: "w", ServerName: "vm-1"}}
}

func (f *fakeCluster) Nodes(context.Context, string) (orchestrator.NodeList, error) {
	f.queries.Add(1)
	return orchestrator.NodeList{Observed: f.observed(), Items: f.nodes}, nil
}

func (f *fakeCluster) Stacks(context.Context, string) (orchestrator.StackList, error) {
	f.queries.Add(1)
	return orchestrator.StackList{Observed: f.observed(), Items: f.stacks}, nil
}

func (f *fakeCluster) Services(context.Context, string, string) (orchestrator.ServiceList, error) {
	f.queries.Add(1)
	return orchestrator.ServiceList{Observed: f.observed(), Items: f.services}, nil
}

func (f *fakeCluster) Service(_ context.Context, _, id string) (orchestrator.ServiceDetail, error) {
	f.queries.Add(1)
	return f.detail, nil
}

func (f *fakeCluster) Tasks(context.Context, string, string, bool) (orchestrator.TaskList, error) {
	f.queries.Add(1)
	return orchestrator.TaskList{}, nil
}

// fakeConnections are the connected workers.
type fakeConnections []gateway.Info

func (f fakeConnections) Lookup(id string) (gateway.Info, bool) {
	for _, i := range f {
		if i.WorkerID == id {
			return i, true
		}
	}
	return gateway.Info{}, false
}

func (f fakeConnections) ProjectWhere(projectID string, match func(gateway.Info) bool) []gateway.Info {
	var out []gateway.Info
	for _, i := range f {
		if i.ProjectID == projectID && match(i) {
			out = append(out, i)
		}
	}
	return out
}

// env is a project with two servers, vm-1 with a connected worker and vm-2
// with one that isn't, a stack hello, a secret variable, and the views on
// a fake cluster.
type env struct {
	t                *testing.T
	w                *testworld.World
	s                *monitoring.Service
	cluster          *fakeCluster
	project, other   string
	vm1, vm2         string
	worker1, worker2 string
	stack            string
	keyID            string
	conns            fakeConnections
	ctx              context.Context
	prj              *projects.Service
	servers          *servers.Service
	stacks           *stacks.Service
	vars             *variables.Service
	log              *slog.Logger
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, slog.New(slog.DiscardHandler), stacks.Config{Retention: time.Hour})
	owner := w.User(t)
	e := &env{t: t, w: w, cluster: &fakeCluster{}, ctx: testworld.As(t.Context(), owner), prj: prj, servers: srv,
		stacks: st, vars: vars, log: slog.New(slog.DiscardHandler)}
	e.project, e.other = w.Project(t, owner), w.Project(t, owner)
	k, err := keys.Create(e.ctx, e.project, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	e.keyID = k.ID
	e.vm1, e.worker1 = e.server(k.ID, "vm-1", "manager")
	e.vm2, e.worker2 = e.server(k.ID, "vm-2", "worker")
	e.conns = fakeConnections{{WorkerID: e.worker1, ServerID: e.vm1, ProjectID: e.project}}
	if _, err := vars.Create(e.ctx, e.project, variables.NewVariable{Name: "DB_PASSWORD", Secret: true,
		Value: secret.FromString("correct horse battery staple")}); err != nil {
		t.Fatal(err)
	}
	s, _, err := st.Create(e.ctx, e.project, stacks.NewStack{Name: "hello", Content: "services:\n  web:\n    image: nginx\n"})
	if err != nil {
		t.Fatal(err)
	}
	e.stack = s.ID
	e.s = monitoring.New(monitoring.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(e.cluster), Servers: srv, Workers: workerStore{w},
		Connections: &e.conns, StackNames: st, MaskSets: vars, Log: slog.New(slog.DiscardHandler),
	})
	return e
}

// workerStore reads the active workers as the workers' service does.
type workerStore struct{ w *testworld.World }

func (s workerStore) ActiveWorkers(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.w.DB.Read().ActiveWorkersOfProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[*r.ServerID] = r.ID
	}
	return out, nil
}

// server stores a server of the project, with its worker, and returns
// their IDs.
func (e *env) server(keyID, name, role string) (string, string) {
	e.t.Helper()
	serverID, workerID := ids.New(), ids.New()
	err := e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := time.Now().UnixMilli()
		if _, err := q.CreateServer(ctx, queries.CreateServerParams{
			ID: serverID, ProjectID: e.project, Name: name, Address: "192.0.2.1", Port: 22, SSHUser: "root", SSHKeyID: keyID,
			ClusterRole: role, HostKeyType: "ssh-ed25519", HostKey: "AAAA" + name, HostKeyFingerprint: "SHA256:" + name,
			CreatedAt: now, CreatedBy: creatorOf(ctx, q, e.project), UpdatedAt: now, UpdatedBy: creatorOf(ctx, q, e.project),
		}); err != nil {
			return err
		}
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: workerID, ProjectID: e.project, CredentialHash: strings.Repeat(name[len(name)-1:], 64), ServerID: &serverID,
			Hostname: name, OS: "linux", Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: now,
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return serverID, workerID
}

// creatorOf returns the ID of the project's creator.
func creatorOf(ctx context.Context, q *queries.Queries, projectID string) string {
	p, err := q.GetProject(ctx, projectID)
	if err != nil {
		panic(err)
	}
	return p.CreatedBy
}

// node returns a node with the labels.
func node(id, hostname string, labels map[string]string) orchestrator.Node {
	return orchestrator.Node{ID: id, Hostname: hostname, Labels: labels}
}

// A node maps to the server that its labels name, whatever its host name;
// without the labels, or with another project's, it has none.
func TestNodes(t *testing.T) {
	e := newEnv(t)
	e.cluster.nodes = []orchestrator.Node{
		node("n1", "renamed-host", map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: e.vm1}),
		node("n2", "vm-2", map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: e.vm2}),
		node("n3", "vm-1", nil),
		node("n4", "vm-1", map[string]string{monitoring.LabelProjectID: e.other, monitoring.LabelServerID: e.vm1}),
		node("n5", "vm-1", map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: ids.New()}),
	}
	l, err := e.s.Nodes(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	if n := l.Items[0]; n.Server == nil || n.Server.Name != "vm-1" || n.Worker == nil || n.Worker.ID != e.worker1 ||
		!n.Worker.Connected {
		t.Errorf("the renamed node is %+v, %+v", n.Server, n.Worker)
	}
	if n := l.Items[1]; n.Server == nil || n.Server.Name != "vm-2" || n.Worker == nil || n.Worker.Connected {
		t.Errorf("vm-2's node is %+v, %+v", n.Server, n.Worker)
	}
	for _, n := range l.Items[2:] {
		if n.Server != nil || n.Worker != nil {
			t.Errorf("the node %s maps to %+v", n.ID, n.Server)
		}
	}
}

// The verified node-to-worker resolution accepts a worker's claim only
// when a manager maps the node to the worker's own server.
func TestNodeWorker(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		name   string
		labels map[string]string
		listed bool
		ok     bool
	}{
		{"a matching label", map[string]string{monitoring.LabelProjectID: "P", monitoring.LabelServerID: "VM1"}, true, true},
		{"no label", nil, true, false},
		{"a label naming another server", map[string]string{monitoring.LabelProjectID: "P", monitoring.LabelServerID: "VM2"}, true, false},
		{"a label naming another project", map[string]string{monitoring.LabelProjectID: "OTHER", monitoring.LabelServerID: "VM1"}, true, false},
		{"a node that the manager doesn't list", map[string]string{monitoring.LabelProjectID: "P", monitoring.LabelServerID: "VM1"}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			labels := map[string]string{}
			for k, v := range tt.labels {
				labels[k] = strings.NewReplacer("P", e.project, "OTHER", e.other, "VM1", e.vm1, "VM2", e.vm2).Replace(v)
			}
			e.cluster.nodes = nil
			if tt.listed {
				e.cluster.nodes = []orchestrator.Node{node("node-1", "vm-1", labels)}
			}
			claim := gateway.Info{WorkerID: e.worker1, ServerID: e.vm1, ProjectID: e.project}
			claim.Facts.Swarm.NodeID = "node-1"
			e.conns = fakeConnections{claim}
			got, err := e.s.NodeWorker(t.Context(), e.project, "node-1")
			if tt.ok && (err != nil || got.WorkerID != e.worker1 || got.ServerID == "" || got.ServerName == "") || !tt.ok && !errors.Is(err, monitoring.ErrWorkerUnavailable) {
				t.Errorf("NodeWorker = %q, %v", got, err)
			}
		})
	}
	if _, err := e.s.NodeWorker(t.Context(), e.project, "unclaimed"); !errors.Is(err, monitoring.ErrWorkerUnavailable) {
		t.Errorf("a node that no worker claims = %v", err)
	}
}

// A user who holds only monitoring.read sees the servers' names on the
// nodes, and the definitions on the stacks.
func TestMonitoringReadOnly(t *testing.T) {
	e := newEnv(t)
	admin := e.w.User(t, rbac.AdminRole)
	role, err := e.w.RBAC.CreateRole(testworld.As(t.Context(), admin), rbac.RoleSpec{
		Name: "watcher", Scope: rbac.ScopeProject, Permissions: []rbac.Permission{rbac.ProjectRead, rbac.MonitoringRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	watcher := e.w.User(t)
	if err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return e.w.RBAC.GrantProjectRole(ctx, q, e.project, watcher.ID, role.ID, admin.ID)
	}); err != nil {
		t.Fatal(err)
	}
	ctx := testworld.As(t.Context(), watcher)
	e.cluster.nodes = []orchestrator.Node{
		node("n1", "vm-1", map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: e.vm1}),
	}
	e.cluster.stacks = []orchestrator.Stack{{Name: "hello", Services: 1}, {Name: "outside", Networks: 1}}
	e.cluster.services = []orchestrator.Service{{ID: "s", Name: "hello_web", Stack: new("hello"), Mode: "replicated",
		Running: 1, Desired: 2}}
	nodes, err := e.s.Nodes(ctx, e.project)
	if err != nil || nodes.Items[0].Server == nil || nodes.Items[0].Server.Name != "vm-1" {
		t.Errorf("the watcher's nodes are %+v, %v", nodes, err)
	}
	st, err := e.s.Stacks(ctx, e.project)
	if err != nil || st.Items[0].Definition == nil || st.Items[0].Definition.ID != e.stack ||
		st.Items[0].Health != monitoring.HealthDegraded || st.Items[1].Definition != nil || st.Items[1].Health != monitoring.HealthEmpty {
		t.Errorf("the watcher's stacks are %+v, %v", st, err)
	}
	if _, err := e.s.Nodes(testworld.As(t.Context(), e.w.User(t)), e.project); err == nil {
		t.Error("a stranger sees the nodes")
	}
}

// A service is named by its ID only: a name or a prefix is a 404, without
// a query; a service's spec's strings are masked.
func TestService(t *testing.T) {
	e := newEnv(t)
	for _, ref := range []string{"hello_web", "9uw3nzucftmt", "9UW3NZUCFTMTIKNWWDCFA4F44"} {
		if _, err := e.s.Service(e.ctx, e.project, ref); !errors.Is(err, orchestrator.ErrServiceNotFound) {
			t.Errorf("the service %q = %v", ref, err)
		}
		if _, err := e.s.Tasks(e.ctx, e.project, ref, true); !errors.Is(err, orchestrator.ErrServiceNotFound) {
			t.Errorf("the tasks of %q = %v", ref, err)
		}
	}
	if n := e.cluster.queries.Load(); n != 0 {
		t.Errorf("the bad IDs made %d queries", n)
	}
	e.cluster.detail = orchestrator.ServiceDetail{
		Service: orchestrator.Service{ID: "9uw3nzucftmtiknwwdcfa4f44", Mode: "replicated", Running: 1, Desired: 1},
		Command: []string{"sh", "-c", "echo correct horse battery staple"}, Args: []string{"--password=correct horse battery staple"},
		Labels: map[string]string{"note": "the password is correct horse battery staple"}, EnvNames: []string{"DB_PASSWORD"},
	}
	d, err := e.s.Service(e.ctx, e.project, "9uw3nzucftmtiknwwdcfa4f44")
	if err != nil {
		t.Fatal(err)
	}
	if d.Command[2] != "echo [masked:DB_PASSWORD]" || d.Args[0] != "--password=[masked:DB_PASSWORD]" ||
		d.Labels["note"] != "the password is [masked:DB_PASSWORD]" || d.Health != monitoring.HealthOK {
		t.Errorf("the service's detail is %+v", d)
	}
	if _, err := e.s.StackServices(e.ctx, e.project, ids.New()); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("another stack's services = %v", err)
	}
	if l, err := e.s.StackServices(e.ctx, e.project, e.stack); err != nil || l.At.IsZero() {
		t.Errorf("hello's services = %+v, %v", l, err)
	}
}
