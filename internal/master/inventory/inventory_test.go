package inventory_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/inventory/inventoryapi"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
)

const webID = "9uw3nzucftmtiknwwdcfa4f44"

// fakeCluster answers the views as the test sets them.
type fakeCluster struct {
	orchestrator.Orchestrator
	mu     sync.Mutex
	err    error
	health orchestrator.ClusterHealth
	nodes  []orchestrator.Node
	stacks []orchestrator.Stack
	// stacksCut says that the answer of the stacks was cut short.
	stacksCut bool
	services  []orchestrator.Service
	queries   int
	// meet, when it's set, holds the first query of each view until all four
	// wait.
	meet *meeting
}

// meeting is where the first queries of the four views wait for each other.
type meeting struct {
	waiting map[string]bool
	all     chan struct{}
}

func (f *fakeCluster) answer(ctx context.Context, view string) (orchestrator.Observed, error) {
	f.mu.Lock()
	f.queries++
	m, err := f.meet, f.err
	if m != nil && !m.waiting[view] {
		if m.waiting[view] = true; len(m.waiting) == 4 {
			close(m.all)
		}
	}
	f.mu.Unlock()
	if m != nil {
		select {
		case <-m.all:
		case <-time.After(5 * time.Second):
			return orchestrator.Observed{}, errors.New("the other views weren't asked at the same time")
		case <-ctx.Done():
			return orchestrator.Observed{}, ctx.Err()
		}
	}
	return orchestrator.Observed{At: time.Now(), Source: orchestrator.Target{WorkerID: "w", ServerName: "vm-1"}}, err
}

func (f *fakeCluster) ClusterHealth(ctx context.Context, _ string) (orchestrator.ClusterHealth, error) {
	o, err := f.answer(ctx, "health")
	h := f.health
	h.Observed = o
	return h, err
}

func (f *fakeCluster) Nodes(ctx context.Context, _ string) (orchestrator.NodeList, error) {
	o, err := f.answer(ctx, "nodes")
	return orchestrator.NodeList{Observed: o, Items: f.nodes}, err
}

func (f *fakeCluster) Stacks(ctx context.Context, _ string) (orchestrator.StackList, error) {
	o, err := f.answer(ctx, "stacks")
	return orchestrator.StackList{Observed: o, Items: f.stacks, Truncated: f.stacksCut}, err
}

func (f *fakeCluster) Services(ctx context.Context, _, _ string) (orchestrator.ServiceList, error) {
	o, err := f.answer(ctx, "services")
	return orchestrator.ServiceList{Observed: o, Items: f.services}, err
}

func (f *fakeCluster) Service(_ context.Context, _, id string) (orchestrator.ServiceDetail, error) {
	for _, s := range f.services {
		if s.ID == id {
			return orchestrator.ServiceDetail{Service: s, Labels: map[string]string{
				"com.docker.stack.namespace": "hello", "com.docker.stack.image": s.Image}}, nil
		}
	}
	return orchestrator.ServiceDetail{}, orchestrator.ErrServiceNotFound
}

// connections are the connected workers, by ID.
type connections map[string]gateway.Info

func (c connections) Lookup(id string) (gateway.Info, bool) {
	i, ok := c[id]
	return i, ok
}

func (c connections) ProjectWhere(string, func(gateway.Info) bool) []gateway.Info { return nil }

type noEvents struct{}

func (noEvents) Updated(context.Context, deployments.Deployment) error { return nil }

// env is a project in which everything is as it should be: a server, vm-1,
// whose worker is connected, and which is a ready node, and a stack, hello,
// whose latest revision is deployed, and whose service runs.
type env struct {
	t              *testing.T
	w              *testworld.World
	s              *inventory.Service
	cluster        *fakeCluster
	conns          connections
	owner, admin   users.User
	ctx            context.Context
	project        string
	key            sshkeys.Key
	server, worker string
	stack          string
	keys           *sshkeys.Service
	stacks         *stacks.Service
	variables      *variables.Service
	platformVars   *platformvariables.Service
	playbooks      *playbooks.Service
	registries     *registries.Service
	workers        *workers.Service
	webhooks       *webhooks.Service
	// kube, namespaces and resources are a Kubernetes project's (K8S-10).
	kube       *fakeKube
	namespaces *namespaces.Service
	resources  *resources.Service
	// notes are the project's notes, whose dates are due (NOTE-02).
	notes *notes.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	e := &env{t: t, w: w, cluster: &fakeCluster{}, conns: connections{}, owner: w.User(t), admin: w.User(t, rbac.AdminRole),
		kube: &fakeKube{}}
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	e.keys = sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, e.keys, w.Audit)
	e.registries = registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	e.variables = variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, e.registries, e.keys)
	e.platformVars = platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, e.variables)
	e.playbooks = playbooks.New(w.DB, w.RBAC, e.variables, w.Audit)
	platform := platformplaybooks.New(w.DB, w.RBAC, w.Audit)
	e.workers = workers.New(w.DB, w.RBAC, srv, w.Audit, log)
	e.stacks = stacks.New(w.DB, w.RBAC, prj, e.variables, w.Audit, log, stacks.Config{Retention: time.Hour})
	orch := orchestrator.New(e.cluster)
	e.namespaces = namespaces.New(w.DB, w.RBAC, prj, w.Audit, nsCluster{}, nsEvents{})
	e.resources = resources.New(w.DB, w.RBAC, e.variables, w.Audit, resourceEvents{})
	deploys := deployments.New(deployments.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: e.stacks, MaskSets: e.variables, Planner: plan.New(e.variables, e.registries, 0),
		Orchestrators: orch, Resources: e.resources, Audit: w.Audit, Publisher: noEvents{}, Log: log,
	})
	mon := monitoring.New(monitoring.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orch, Servers: srv, Workers: e.workers, Connections: e.conns, StackNames: e.stacks,
		MaskSets: e.variables, Kubernetes: e.kube, Namespaces: e.namespaces, Resources: e.resources, Log: log,
	})
	e.webhooks = webhooks.New(webhooks.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: e.stacks, Orchestrators: orch, Deployments: deploys, Audit: w.Audit,
		PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: log,
	})
	runs := playbookruns.New(playbookruns.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Playbooks: e.playbooks, PlatformPlaybooks: platform, Servers: srv, SSHKeys: e.keys,
		Variables: e.variables, Audit: w.Audit, Builtins: builtins.Default(), Log: log,
	}, playbookruns.Config{MaxDuration: time.Hour, Retention: time.Hour})
	e.notes = notes.New(w.DB, w.RBAC, w.Audit)
	e.s = inventory.New(inventory.Deps{
		RBAC: w.RBAC, Projects: prj, Servers: srv, SSHKeys: e.keys, Workers: e.workers, Connections: e.conns, Registries: e.registries,
		Variables: e.variables, PlatformVariables: e.platformVars, Playbooks: e.playbooks, PlatformPlaybooks: platform,
		Builtins: builtins.Default(), Runs: runs, Stacks: e.stacks, Deployments: deploys, Monitoring: mon, Webhooks: e.webhooks,
		Resources: e.resources, Notes: e.notes, MasterVersion: "1.4.0", Log: log,
	})

	e.project, e.ctx = w.Project(t, e.owner), testworld.As(t.Context(), e.owner)
	var err error
	if e.key, err = e.keys.Create(e.ctx, e.project, sshkeys.NewKey{Name: "deploy", Generate: true}); err != nil {
		t.Fatal(err)
	}
	e.server = e.addServer("vm-1", "manager")
	e.worker = e.addWorker(e.server, "a")
	e.conns[e.worker] = gateway.Info{WorkerID: e.worker, ServerID: e.server, Facts: protocol.Facts{Swarm: protocol.SwarmFacts{State: "active"}}}
	e.stack = e.addStack("hello", "services:\n  web:\n    image: registry:5000/whoami\n")
	e.deployment(e.stack, stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	e.cluster.health = orchestrator.ClusterHealth{Quorum: true, Nodes: orchestrator.NodeCounts{Total: 1, Ready: 1},
		Managers: orchestrator.ManagerCounts{Total: 1, Reachable: 1}}
	e.cluster.nodes = []orchestrator.Node{{ID: "n1", Hostname: "vm-1", Role: "manager", State: "ready", Availability: "active", Leader: true,
		Labels: map[string]string{monitoring.LabelProjectID: e.project, monitoring.LabelServerID: e.server}}}
	e.cluster.stacks = []orchestrator.Stack{{Name: "hello", Services: 1, Running: 1, Desired: 1}}
	e.cluster.services = []orchestrator.Service{{ID: webID, Name: "hello_web", Stack: new("hello"), Image: "registry:5000/whoami",
		Mode: "replicated", Running: 1, Desired: 1, Networks: []string{"hello_default"},
		Ports: []orchestrator.Port{{Protocol: "tcp", TargetPort: 80, PublishedPort: 8000, PublishMode: "ingress"}}}}
	return e
}

func (e *env) write(fn func(ctx context.Context, q *queries.Queries) error) {
	e.t.Helper()
	if err := e.w.DB.WriteTx(e.t.Context(), fn); err != nil {
		e.t.Fatal(err)
	}
}

// exec changes the database by hand, as no service does.
func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(e.t.Context(), query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) addServer(name, role string) string {
	e.t.Helper()
	id, now := ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateServer(ctx, queries.CreateServerParams{
			ID: id, ProjectID: e.project, Name: name, Address: "192.0.2.1", Port: 22, SSHUser: "root", SSHKeyID: e.key.ID, ClusterRole: role,
			HostKeyType: "ssh-ed25519", HostKey: "AAAA" + name, HostKeyFingerprint: "SHA256:" + name,
			CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		})
		return err
	})
	return id
}

func (e *env) addWorker(serverID, hash string) string {
	e.t.Helper()
	id := ids.New()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: id, ProjectID: e.project, CredentialHash: strings.Repeat(hash, 64), ServerID: &serverID, Hostname: "vm", OS: "linux",
			Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: time.Now().UnixMilli(),
		})
		return err
	})
	return id
}

func (e *env) addStack(name, content string) string {
	e.t.Helper()
	st, _, err := e.stacks.Create(e.ctx, e.project, stacks.NewStack{Name: name, Content: content})
	if err != nil {
		e.t.Fatal(err)
	}
	return st.ID
}

// deployment stores a deployment of the stack, and returns its ID.
func (e *env) deployment(stackID, action string, revision int64, status string) string {
	e.t.Helper()
	id, now := ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		params := queries.CreateStackDeploymentParams{ID: id, ProjectID: e.project, StackID: &stackID, Action: action, Trigger: "api",
			VariablesUsed: "[]", TimeoutSeconds: 60, CreatedAt: now, CreatedBy: &e.owner.ID}
		if action == stacks.ActionDeploy {
			rev, err := q.GetStackRevision(ctx, queries.GetStackRevisionParams{ProjectID: e.project, StackID: stackID, Number: revision})
			if err != nil {
				return err
			}
			params.RevisionID = &rev.ID
		}
		if action == stacks.ActionRefresh {
			params.ServiceName = new("hello_web")
		}
		if _, err := q.CreateStackDeployment(ctx, params); err != nil || status == stacks.StatusQueued {
			return err
		}
		if _, err := q.StartStackDeployment(ctx, queries.StartStackDeploymentParams{ProjectID: e.project, ID: id, StartedAt: &now}); err != nil ||
			status == stacks.StatusRunning {
			return err
		}
		_, err := q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{ProjectID: e.project, ID: id, Status: status, FinishedAt: &now})
		return err
	})
	// The next one is a later one.
	time.Sleep(2 * time.Millisecond)
	return id
}

// run stores a run of a built-in playbook, running, and returns its ID.
func (e *env) run() string {
	e.t.Helper()
	id, now := ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.CreatePlaybookRun(ctx, queries.CreatePlaybookRunParams{
			ID: id, ProjectID: e.project, BuiltinKey: new("swarm-cluster"), PlaybookName: "Swarm cluster", PlaybookContent: "- hosts: all\n",
			PlaybookContentHash: strings.Repeat("a", 64), Mode: "run", ServerIDs: `["` + e.server + `","gone"]`, ExtraVarKeys: "[]",
			VariablesUsed: "[]", TimeoutSeconds: 60, CreatedAt: now, CreatedBy: e.owner.ID,
		}); err != nil {
			return err
		}
		_, err := q.StartPlaybookRun(ctx, queries.StartPlaybookRunParams{ProjectID: e.project, ID: id, StartedAt: &now})
		return err
	})
	return id
}

// without returns the context of a member who holds every permission in the
// project but those.
func (e *env) without(ps ...rbac.Permission) context.Context {
	e.t.Helper()
	return e.with(slices.DeleteFunc(rbac.InScope(rbac.ScopeProject), func(p rbac.Permission) bool { return slices.Contains(ps, p) })...)
}

// with returns the context of a member who holds the permissions.
func (e *env) with(ps ...rbac.Permission) context.Context {
	e.t.Helper()
	u := e.w.User(e.t)
	e.w.Bind(e.t, e.project, u, e.w.Role(e.t, rbac.ScopeProject, ps...).Name)
	return testworld.As(e.t.Context(), u)
}

func (e *env) get(ctx context.Context) inventory.Inventory {
	e.t.Helper()
	inv, err := e.s.Get(ctx, e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return inv
}

// render returns the inventory as the API answers it: its JSON, and its
// Markdown.
func render(t *testing.T, inv inventory.Inventory) (string, string) {
	t.Helper()
	body := inventoryapi.Of(inv)
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), string(inventoryapi.Markdown(body))
}

func codes(a inventory.Attention) []inventory.Code {
	out := []inventory.Code{}
	for _, it := range a.Items {
		out = append(out, it.Code)
	}
	return out
}

// checkCommands checks that labctl has the commands, with their flags: with -h
// after them, it parses them, and prints the command's usage.
func checkCommands(t *testing.T, commands string) {
	t.Helper()
	for _, c := range strings.Split(commands, " && ") {
		args := strings.Fields(c)
		var out bytes.Buffer
		if args[0] != "labctl" || labctl.Run(t.Context(), append(args[1:], "-h"), labctl.Env{Stdout: &out, Stderr: &out}) != 0 {
			t.Errorf("labctl doesn't take %q:\n%s", c, out.String())
		}
	}
}

// denials returns how many denials the audit log has.
func (e *env) denials() int {
	e.t.Helper()
	events, err := e.w.Audit.List(e.t.Context(), audit.Filter{ActionPrefix: "authz.denied"}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	return len(events)
}

// Each code of the attention items has a state of the project that produces
// it, and that nothing else does, and each is left out for a caller without
// one of the permissions of what it's derived from, whose items are then
// partial.
func TestAttention(t *testing.T) {
	const missing = "services:\n  web:\n    image: whoami:${TAG}\n    secrets: [pw]\nsecrets:\n  pw:\n    environment: DB_PASSWORD\n"
	tests := map[inventory.Code]struct {
		spoil func(e *env)
		// also are the codes of the other items that the state has.
		also       []inventory.Code
		resource   string
		command    string
		permission rbac.Permission
	}{
		inventory.NoServers: {
			spoil: func(e *env) {
				e.exec("DELETE FROM workers")
				e.exec("DELETE FROM servers")
				e.cluster.nodes = nil
			},
			command:    "labctl server create <name> --address <address> --ssh-user <user> --ssh-key <ssh-key> --cluster-role manager",
			permission: rbac.ServersCreate,
		},
		inventory.HostKeyChanged: {
			spoil: func(e *env) {
				e.exec("UPDATE servers SET pending_host_key_type = 'ssh-ed25519', pending_host_key = 'AAAAnew', " +
					"pending_host_key_fingerprint = 'SHA256:new', pending_host_key_seen_at = 1")
			},
			resource: "server vm-1", command: "labctl server accept-host-key vm-1 --fingerprint <fingerprint>", permission: rbac.ServersUpdate,
		},
		inventory.WorkerMissing: {
			spoil:    func(e *env) { e.exec("DELETE FROM workers") },
			resource: "server vm-1", command: "labctl run worker-install --builtin --server vm-1 --follow", permission: rbac.PlaybookRunsExecute,
		},
		inventory.WorkerDisconnected: {
			spoil:    func(e *env) { delete(e.conns, e.worker) },
			resource: "server vm-1", command: "labctl run worker-install --builtin --server vm-1 --follow", permission: rbac.PlaybookRunsExecute,
		},
		inventory.WorkerOutdated: {
			spoil:   func(e *env) { e.exec("UPDATE workers SET worker_version = '1.3.2'") },
			command: "labctl run worker-install --builtin --follow", permission: rbac.PlaybookRunsExecute,
		},
		inventory.ClusterUnavailable: {
			spoil: func(e *env) { e.cluster.err = orchestrator.ErrClusterUnavailable },
		},
		inventory.NodeMissing: {
			spoil:    func(e *env) { e.cluster.nodes[0].Labels = nil },
			resource: "server vm-1", command: "labctl run swarm-cluster --builtin --follow", permission: rbac.PlaybookRunsExecute,
		},
		inventory.NodeNotReady: {
			spoil:    func(e *env) { e.cluster.nodes[0].State = "down" },
			resource: "node vm-1", command: "labctl server ping vm-1", permission: rbac.ServersRead,
		},
		inventory.VariablesMissing: {
			spoil: func(e *env) {
				e.addStack("needy", missing)
				e.deployment(e.stackID("needy"), stacks.ActionDeploy, 1, stacks.StatusSucceeded)
			},
			resource: "stack needy", command: "labctl variable create DB_PASSWORD --secret --project {project} && labctl variable create TAG",
			permission: rbac.VariablesCreate,
		},
		inventory.StackNotDeployed: {
			spoil: func(e *env) {
				e.deployment(e.stack, stacks.ActionRemove, 0, stacks.StatusSucceeded)
				e.cluster.stacks, e.cluster.services = nil, nil
			},
			resource: "stack hello", command: "labctl deploy hello --follow", permission: rbac.DeploymentsCreate,
		},
		inventory.StackRunningUnmanaged: {
			// Saved, never deployed from myLab, and in the cluster: its
			// command is the preview of a deploy (DEP-09).
			spoil: func(e *env) {
				e.addStack("spotdl", "services:\n  web:\n    image: registry:5000/whoami\n")
				e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "spotdl", Services: 1, Running: 1, Desired: 1})
			},
			resource: "stack spotdl", command: "labctl stack diff spotdl", permission: rbac.DeploymentsCreate,
		},
		inventory.StackOutdated: {
			spoil: func(e *env) {
				if _, err := e.stacks.AddRevision(e.ctx, e.project, e.stack, stacks.NewRevision{
					Content: "services:\n  web:\n    image: registry:5000/whoami:v2\n"}); err != nil {
					e.t.Fatal(err)
				}
			},
			resource: "stack hello", command: "labctl deploy hello --follow", permission: rbac.DeploymentsCreate,
		},
		inventory.DeploymentFailed: {
			spoil:    func(e *env) { e.deployment(e.stack, stacks.ActionRefresh, 0, stacks.StatusFailed) },
			resource: "stack hello", command: "labctl deployment output {deployment}", permission: rbac.DeploymentsRead,
		},
		inventory.ServiceUnhealthy: {
			spoil:    func(e *env) { e.cluster.services[0].Running = 0 },
			resource: "service hello_web", command: "labctl service tasks " + webID, permission: rbac.MonitoringRead,
		},
		inventory.RunInProgress: {
			spoil:    func(e *env) { e.run() },
			resource: "playbook_run Swarm cluster", command: "labctl playbook-run output {run} --follow", permission: rbac.PlaybookRunsRead,
		},
		inventory.DeploymentInProgress: {
			spoil:    func(e *env) { e.deployment(e.stack, stacks.ActionDeploy, 1, stacks.StatusRunning) },
			resource: "deployment hello", command: "labctl deployment output {deployment} --follow", permission: rbac.DeploymentsRead,
		},
		// A note in its lead time; another, without its alert, and a third,
		// before its lead time, aren't (NOTE-02).
		inventory.ReminderDue: {
			spoil: func(e *env) {
				for _, nn := range []notes.NewNote{
					{Title: "Rotate the token", DueAt: time.Now().Add(48 * time.Hour), Alert: true},
					{Title: "Without its alert", DueAt: time.Now().Add(time.Hour)},
					{Title: "Later", DueAt: time.Now().Add(48 * time.Hour), Alert: true, Lead: []string{"1d"}},
				} {
					if _, err := e.notes.Create(e.ctx, e.project, nn); err != nil {
						e.t.Fatal(err)
					}
				}
			},
			resource: "note Rotate the token", command: "labctl note done {note} --comment <comment>", permission: rbac.NotesManage,
		},
	}
	if e := newEnv(t); len(e.get(e.ctx).Attention.Items) != 0 {
		t.Errorf("a project in order has %+v", e.get(e.ctx).Attention.Items)
	}
	// A Kubernetes project's codes are TestKubernetesProject's.
	swarm := inventory.CodesOf(projects.Swarm)
	for _, c := range swarm {
		t.Run(string(c.Code), func(t *testing.T) {
			tt, ok := tests[c.Code]
			if !ok {
				t.Fatal("no state produces the code")
			}
			e := newEnv(t)
			tt.spoil(e)
			inv := e.get(e.ctx)
			if got := codes(inv.Attention); !slices.Equal(got, append([]inventory.Code{c.Code}, tt.also...)) {
				t.Fatalf("the items are %v", got)
			}
			if len(inv.Attention.Missing) != 0 {
				t.Errorf("the owner lacks %v", inv.Attention.Missing)
			}
			it, resource := inv.Attention.Items[0], ""
			if it.Resource != nil {
				resource = it.Resource.Type + " " + it.Resource.Name
			}
			want := tt.command
			if want != "" {
				want = strings.ReplaceAll(want+" --project {project}", "{project}", e.project)
				if it.Resource != nil {
					want = strings.ReplaceAll(want, "{run}", it.Resource.ID)
					want = strings.ReplaceAll(want, "{note}", it.Resource.ID)
				}
				if l := inv.Stacks.Items[0].State.Latest; l != nil {
					want = strings.ReplaceAll(want, "{deployment}", l.ID)
				}
			}
			if resource != tt.resource || it.Command != want || it.Permission != tt.permission || it.Message == "" {
				t.Errorf("the item is %+v, about %q\nwant the command %s", it, resource, want)
			}
			if it.Command != "" {
				checkCommands(t, it.Command)
			}
			if _, md := render(t, inv); !strings.Contains(md, "\n| "+string(c.Code)+" | ") {
				t.Errorf("the document doesn't have the item:\n%s", md)
			}
			for _, p := range c.Needs {
				inv := e.get(e.without(p))
				if slices.Contains(codes(inv.Attention), c.Code) || !slices.Contains(inv.Attention.Missing, p) {
					t.Errorf("without %s, the items are %v, and what's missing %v", p, codes(inv.Attention), inv.Attention.Missing)
				}
				if js, md := render(t, inv); !strings.Contains(js, `"partial":true`) || !strings.Contains(md, "This is partial") {
					t.Errorf("without %s, nothing says that the items are partial", p)
				}
			}
		})
	}
	if len(tests) != len(swarm) {
		t.Errorf("%d states for %d codes", len(tests), len(swarm))
	}
}

// stackID returns the ID of the stack with the name.
func (e *env) stackID(name string) string {
	e.t.Helper()
	names, err := e.stacks.Names(e.t.Context(), e.project)
	if err != nil {
		e.t.Fatal(err)
	}
	return names[name]
}

// A command that needs several permissions names one that the caller lacks:
// installing a worker takes join_tokens.manage too, which operators lack.
func TestAttentionPermission(t *testing.T) {
	e := newEnv(t)
	delete(e.conns, e.worker)
	operator := e.w.User(t)
	e.w.Bind(t, e.project, operator, rbac.OperatorRole)
	inv := e.get(testworld.As(t.Context(), operator))
	if got := inv.Attention.Items[0]; got.Code != inventory.WorkerDisconnected || got.Permission != rbac.JoinTokensManage {
		t.Errorf("an operator's item is %+v", got)
	}
	if _, md := render(t, inv); !strings.Contains(md, "`join_tokens.manage`, which you don't have") {
		t.Errorf("the document doesn't say that the operator can't:\n%s", md)
	}
}

// A cluster that doesn't answer because it was never formed has the command
// that forms it, and a node that isn't active has none.
func TestAttentionCommands(t *testing.T) {
	e := newEnv(t)
	e.cluster.err = orchestrator.ErrClusterUnavailable
	e.conns[e.worker] = gateway.Info{WorkerID: e.worker, Facts: protocol.Facts{Swarm: protocol.SwarmFacts{State: "inactive"}}}
	if it := e.get(e.ctx).Attention.Items[0]; it.Code != inventory.ClusterUnavailable ||
		it.Command != "labctl run swarm-cluster --builtin --follow --project "+e.project || it.Permission != rbac.PlaybookRunsExecute {
		t.Errorf("the item is %+v", it)
	}
	e.cluster.err = nil
	e.cluster.nodes[0].Availability = "drain"
	if it := e.get(e.ctx).Attention.Items[0]; it.Code != inventory.NodeNotReady || it.Command != "" || it.Permission != "" {
		t.Errorf("the item is %+v", it)
	}
	// A paused update makes a service degraded, though its tasks run (#245),
	// and the message says why.
	e.cluster.nodes[0].Availability = "active"
	e.cluster.services[0].Update = &orchestrator.UpdateStatus{State: "paused", Message: "update paused due to failure"}
	if it := e.get(e.ctx).Attention.Items[0]; it.Code != inventory.ServiceUnhealthy ||
		it.Message != "The service is degraded: 1 of 1 tasks run, and its update is paused." ||
		it.Command != "labctl service tasks "+webID+" --project "+e.project {
		t.Errorf("the item is %+v", it)
	}
	e.cluster.services[0].Update.State = "rollback_paused"
	if it := e.get(e.ctx).Attention.Items[0]; it.Message != "The service is degraded: 1 of 1 tasks run, and its rollback is paused." {
		t.Errorf("the item is %+v", it)
	}
	// A service's ID that isn't Swarm's never gets into a command.
	e.cluster.services[0].Update = nil
	e.cluster.services[0].ID, e.cluster.services[0].Running = "x; reboot", 0
	if it := e.get(e.ctx).Attention.Items[0]; it.Code != inventory.ServiceUnhealthy || it.Command != "" {
		t.Errorf("the item is %+v", it)
	}
}

// What's deployed of a stack comes from the deployments that are kept.
func TestDeployed(t *testing.T) {
	const deploy, remove, refresh = stacks.ActionDeploy, stacks.ActionRemove, stacks.ActionRefresh
	type d struct {
		action   string
		revision int64
		status   string
	}
	for name, tt := range map[string]struct {
		deployments []d
		deployed    bool
		revision    int64
		codes       []inventory.Code
	}{
		"never":                             {nil, false, 0, []inventory.Code{inventory.StackNotDeployed}},
		"never started":                     {[]d{{deploy, 2, "queued"}}, false, 0, []inventory.Code{inventory.StackNotDeployed, inventory.DeploymentInProgress}},
		"the latest":                        {[]d{{deploy, 1, "succeeded"}, {deploy, 2, "succeeded"}}, true, 2, nil},
		"an older one":                      {[]d{{deploy, 2, "succeeded"}, {deploy, 1, "succeeded"}}, true, 1, []inventory.Code{inventory.StackOutdated}},
		"a refresh after it":                {[]d{{deploy, 2, "succeeded"}, {refresh, 0, "succeeded"}}, true, 2, nil},
		"the latest failed":                 {[]d{{deploy, 1, "succeeded"}, {deploy, 2, "failed"}}, true, 1, []inventory.Code{inventory.DeploymentFailed}},
		"an older one failed":               {[]d{{deploy, 2, "succeeded"}, {deploy, 1, "failed"}}, true, 2, []inventory.Code{inventory.DeploymentFailed}},
		"removed":                           {[]d{{deploy, 2, "succeeded"}, {remove, 0, "succeeded"}}, false, 0, []inventory.Code{inventory.StackNotDeployed}},
		"a removal failed":                  {[]d{{deploy, 2, "succeeded"}, {remove, 0, "failed"}}, true, 2, []inventory.Code{inventory.DeploymentFailed}},
		"removed, and then a deploy failed": {[]d{{deploy, 2, "succeeded"}, {remove, 0, "succeeded"}, {deploy, 2, "failed"}}, true, 0, []inventory.Code{inventory.DeploymentFailed}},
		// Retention deleted the deploy, and kept the most recent started
		// deployment: the revision is unknown, and not outdated.
		"a deploy that isn't kept": {[]d{{refresh, 0, "succeeded"}}, true, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			// The stack isn't in the cluster: TestRunningUnmanaged has one
			// that is.
			e.cluster.stacks = nil
			e.exec("DELETE FROM stack_deployments")
			if _, err := e.stacks.AddRevision(e.ctx, e.project, e.stack, stacks.NewRevision{Content: "services:\n  web:\n    image: whoami:2\n"}); err != nil {
				t.Fatal(err)
			}
			for _, v := range tt.deployments {
				e.deployment(e.stack, v.action, v.revision, v.status)
			}
			inv := e.get(e.ctx)
			st := inv.Stacks.Items[0].State
			// Only a removal that succeeded, and that no later started
			// deployment followed, makes it removed (INV-02).
			if st.Deployed != tt.deployed || st.Removed != (name == "removed") || st.Revision != tt.revision ||
				(st.Latest == nil) != (len(tt.deployments) == 0) {
				t.Errorf("the state is %+v", st)
			}
			if n := len(tt.deployments); n > 0 && (st.Latest.Action != tt.deployments[n-1].action || st.Latest.Status != tt.deployments[n-1].status) {
				t.Errorf("the latest deployment is %+v", st.Latest)
			}
			if got := codes(inv.Attention); !slices.Equal(got, append([]inventory.Code{}, tt.codes...)) {
				t.Errorf("the items are %v, want %v", got, tt.codes)
			}
			want := "| `hello` | 2 | not deployed |"
			if tt.deployed {
				want = "| `hello` | 2 | unknown |"
			}
			if tt.revision != 0 {
				want = fmt.Sprintf("| `hello` | 2 | %d |", tt.revision)
			}
			if _, md := render(t, inv); !strings.Contains(md, want) {
				t.Errorf("the document doesn't have %q:\n%s", want, md)
			}
		})
	}
}

// A failed deploy of a stack's latest revision, after an older revision
// deployed, isn't stack_outdated: a deploy would take the failed revision
// again. Its deployment_failed says which revision is the last that
// deployed, suggests restoring it, and has its output's command in its
// message (#243, #254). A revision saved since is outdated again, the deploy
// that failed then is as any other failed deployment, and so is a failed
// deploy of the last revision that deployed. A last revision that deployed
// with job services, which a deploy runs again, gets no restore (INV-02).
func TestFailedDeploy(t *testing.T) {
	const (
		v1   = "services:\n  web:\n    image: registry:5000/whoami:1\n"
		v2   = "services:\n  web:\n    image: registry:5000/whoami:does-not-exist\n"
		v3   = "services:\n  web:\n    image: registry:5000/whoami:3\n"
		jobs = "services:\n  web:\n    image: registry:5000/whoami:1\n  migrate:\n    image: registry:5000/busybox\n" +
			"    deploy:\n      mode: replicated-job\n"
	)
	// about returns the items about the stack.
	about := func(inv inventory.Inventory, stack string) []inventory.Item {
		var out []inventory.Item
		for _, it := range inv.Attention.Items {
			if it.Resource != nil && it.Resource.Name == stack {
				out = append(out, it)
			}
		}
		return out
	}
	e := newEnv(t)
	addRevision := func(stackID, content string) {
		t.Helper()
		if _, err := e.stacks.AddRevision(e.ctx, e.project, stackID, stacks.NewRevision{Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	output := func(id string) string { return "labctl deployment output " + id + " --project " + e.project }
	plainFailure := func(t *testing.T, it inventory.Item, deployment string) {
		t.Helper()
		if it.Code != inventory.DeploymentFailed || it.Message != "The latest deployment failed, a deploy: its output says why." ||
			it.Command != output(deployment) || it.Permission != rbac.DeploymentsRead {
			t.Errorf("the item is %+v", it)
		}
	}

	app := e.addStack("app", v1)
	e.deployment(app, stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	addRevision(app, v2)
	failed := e.deployment(app, stacks.ActionDeploy, 2, stacks.StatusFailed)
	inv := e.get(e.ctx)
	items := about(inv, "app")
	restore := "labctl revision restore app 1 --deploy --follow --project " + e.project
	message := "Revision 2 failed to deploy; revision 1 is the last that deployed. " + output(failed) + " says why. The next " +
		"deploy takes revision 2 again, unless a restore of revision 1 makes it the latest."
	if len(items) != 1 || items[0].Code != inventory.DeploymentFailed || items[0].Message != message ||
		items[0].Command != restore || items[0].Permission != rbac.StacksUpdate {
		t.Fatalf("the items are %+v\nwant the message %s", items, message)
	}
	checkCommands(t, items[0].Command)
	if _, md := render(t, inv); !strings.Contains(md, "| deployment_failed | stack `app` | "+message+" | `"+restore+"` | `stacks.update` |") {
		t.Errorf("the document doesn't have the item:\n%s", md)
	}
	// Of the permissions that the restore needs, the one that the caller
	// lacks.
	if it := about(e.get(e.without(rbac.DeploymentsCreate)), "app"); len(it) != 1 || it[0].Command != restore ||
		it[0].Permission != rbac.DeploymentsCreate {
		t.Errorf("without deployments.create, the items are %+v", it)
	}

	// A revision saved since: nobody has tried it yet.
	addRevision(app, v3)
	items = about(e.get(e.ctx), "app")
	if len(items) != 2 || items[0].Code != inventory.StackOutdated ||
		items[0].Message != "Revision 3 is the latest, and revision 1 is deployed." ||
		items[0].Command != "labctl deploy app --follow --project "+e.project {
		t.Fatalf("after a new revision, the items are %+v", items)
	}
	plainFailure(t, items[1], failed)

	// A deploy of the last revision that deployed, which failed: a deploy
	// takes it again, as it would anyway.
	same := e.addStack("same", v1)
	e.deployment(same, stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	sameFailed := e.deployment(same, stacks.ActionDeploy, 1, stacks.StatusFailed)
	items = about(e.get(e.ctx), "same")
	if len(items) != 1 {
		t.Fatalf("a failed deploy of the last revision that deployed has %+v", items)
	}
	plainFailure(t, items[0], sameFailed)

	// The last revision that deployed has a job service.
	batch := e.addStack("batch", jobs)
	e.deployment(batch, stacks.ActionDeploy, 1, stacks.StatusSucceeded)
	addRevision(batch, v2)
	batchFailed := e.deployment(batch, stacks.ActionDeploy, 2, stacks.StatusFailed)
	items = about(e.get(e.ctx), "batch")
	if len(items) != 1 || items[0].Code != inventory.DeploymentFailed || items[0].Message != "Revision 2 failed to deploy; revision "+
		"1 is the last that deployed. The failed deploy's output says why. Revision 1 has job services, which a deploy runs "+
		"again, so no restore is suggested." ||
		items[0].Command != output(batchFailed) || items[0].Permission != rbac.DeploymentsRead {
		t.Errorf("with job services, the items are %+v", items)
	}
}

// Each section shows what its own endpoint does, with what it refers to.
func TestSections(t *testing.T) {
	e := newEnv(t)
	e.addServer("vm-2", "worker")
	run := e.run()
	if _, err := e.playbooks.Create(e.ctx, e.project, playbooks.NewPlaybook{Name: "site", Content: "- hosts: all\n  tasks: []\n"}); err != nil {
		t.Fatal(err)
	}
	e.cluster.stacks = append(e.cluster.stacks, orchestrator.Stack{Name: "outside", Services: 1})
	e.cluster.services = append(e.cluster.services, orchestrator.Service{ID: "i78f5aql10k3nyqh0wjhbjsmz", Name: "outside_x", Stack: new("outside"),
		Mode: "replicated", Running: 1, Desired: 1}, orchestrator.Service{ID: "1l1xgvewft41kft0ke6uqefem", Name: "plain", Mode: "global",
		Running: 1, Desired: 1, Ports: []orchestrator.Port{}, Networks: []string{}})
	adminCtx := testworld.As(t.Context(), e.admin)
	for _, name := range []string{"SHARED", "SMTP_HOST"} {
		if _, err := e.platformVars.Create(adminCtx, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: name, Value: secret.FromString("x")}}); err != nil {
			t.Fatal(err)
		}
	}
	// A variable of the platform playbooks doesn't exist for the project,
	// so its inventory doesn't list it (RES-10).
	if _, err := e.platformVars.Create(adminCtx, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_TOKEN", Value: secret.FromString("the platform playbooks'")},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.variables.Create(e.ctx, e.project, variables.NewVariable{Name: "SHARED", Value: secret.FromString("y")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.webhooks.Create(e.ctx, e.project, webhooks.Target{Service: "hello_web"}); err != nil {
		t.Fatal(err)
	}

	inv := e.get(e.ctx)
	if inv.Project.ID != e.project || time.Since(inv.GeneratedAt) > time.Minute || !slices.Equal(inv.Caller.Project.Roles, []string{rbac.OwnerRole}) {
		t.Errorf("the project is %+v, for %+v", inv.Project, inv.Caller)
	}
	sv := inv.Servers.Items
	if len(sv) != 2 || sv[0].Name != "vm-1" || sv[0].SSHKey != (inventory.Named{ID: e.key.ID, Name: "deploy"}) || sv[0].Worker == nil ||
		!sv[0].Worker.Connected || sv[0].Node == nil || sv[0].Node.ID != "n1" || sv[1].Worker != nil || sv[1].Node != nil {
		t.Errorf("the servers are %+v", sv)
	}
	if k := inv.SSHKeys.Items; len(k) != 1 || len(k[0].Servers) != 2 || k[0].Servers[0].Name != "vm-1" {
		t.Errorf("the SSH keys are %+v", k)
	}
	if r := inv.Runs.Items; len(r) != 1 || r[0].ID != run || inventory.SourceOf(r[0].Playbook) != inventory.SourceBuiltin ||
		!slices.Equal(r[0].Servers, []inventory.Named{{ID: e.server, Name: "vm-1"}, {ID: "gone"}}) {
		t.Errorf("the runs are %+v", r)
	}
	var books []string
	for _, p := range inv.Playbooks.Items {
		books = append(books, string(p.Source)+" "+p.Name)
	}
	if !slices.Equal(books, []string{"project site", "builtin PostgreSQL server", "builtin Swarm cluster", "builtin Worker install"}) ||
		len(inv.Playbooks.Items[2].Parameters) == 0 {
		t.Errorf("the playbooks are %v", books)
	}
	var vars []string
	for _, v := range inv.Variables.Items {
		vars = append(vars, fmt.Sprintf("%s %t %t", v.Name, v.Platform, v.Overridden))
	}
	if !slices.Equal(vars, []string{"SHARED false false", "SHARED true true", "SMTP_HOST true false"}) {
		t.Errorf("the variables are %v", vars)
	}
	svcs := inv.Services.Items
	if len(svcs) != 3 || svcs[0].Definition == nil || svcs[0].Definition.ID != e.stack || svcs[1].Definition != nil || svcs[2].Definition != nil ||
		svcs[1].Ports != nil || inv.ClusterStacks.Items[1].Definition != nil || inv.ServicesObservedAt.IsZero() {
		t.Errorf("the services are %+v, and the stacks in the cluster %+v", svcs, inv.ClusterStacks.Items)
	}
	if w := inv.Webhooks.Items; len(w) != 1 || w[0].InCluster == nil || !*w[0].InCluster {
		t.Errorf("the webhooks are %+v", w)
	}
	for _, l := range inv.Lookups {
		if l.Status != inventory.Available || !strings.HasPrefix(l.Path, "/api/v1/") || (l.Command == "") != (l.Topic == "openapi") {
			t.Errorf("where to look has %+v", l)
		}
		if l.Command != "" {
			checkCommands(t, l.Command)
		}
	}
	// An older worker's ports are unknown, and none are none.
	_, md := render(t, inv)
	for _, want := range []string{"| `8000:80/tcp` | `hello_default` |", "| unknown | unknown |", "| none | none |"} {
		if !strings.Contains(md, want) {
			t.Errorf("the document has no %q:\n%s", want, md)
		}
	}
}

// A section that the caller may not see is forbidden, and names the
// permission, and isn't a denied request; nor is the cluster asked for it.
// Nothing in the rest gives away what it hides.
func TestForbidden(t *testing.T) {
	e := newEnv(t)
	if _, err := e.webhooks.Create(e.ctx, e.project, webhooks.Target{Service: "hello_web"}); err != nil {
		t.Fatal(err)
	}
	viewer := e.w.User(t)
	e.w.Bind(t, e.project, viewer, rbac.ViewerRole)
	inv := e.get(testworld.As(t.Context(), viewer))
	if w := inv.Webhooks; w.Status != inventory.Forbidden || w.Permission != rbac.WebhooksManage || w.Items != nil {
		t.Errorf("a viewer's webhooks are %+v", w)
	}
	js, md := render(t, inv)
	if !strings.Contains(js, `"webhooks":{"status":"forbidden","permission":"webhooks.manage","error":null,"items":null,"total":null,`) ||
		!strings.Contains(md, "## Webhooks\n\nNot shown: you need `webhooks.manage`.\n") || !strings.Contains(md, "not shown: you need `logs.read`") {
		t.Errorf("a viewer gets %s\n%s", js, md)
	}

	asked := e.cluster.queries
	inv = e.get(e.with(rbac.ProjectRead))
	for name, p := range map[string]struct {
		part inventory.Part
		want rbac.Permission
	}{
		"servers": {inv.Servers.Part, rbac.ServersRead}, "workers": {inv.ServerWorkers, rbac.WorkersRead},
		"nodes": {inv.ServerNodes, rbac.MonitoringRead}, "keys": {inv.SSHKeys.Part, rbac.SSHKeysRead},
		"runs": {inv.Runs.Part, rbac.PlaybookRunsRead}, "playbooks": {inv.ProjectPlaybooks, rbac.PlaybooksRead},
		"registries": {inv.Registries.Part, rbac.RegistriesRead}, "variables": {inv.Variables.Part, rbac.VariablesRead},
		"cluster": {inv.Cluster, rbac.MonitoringRead}, "stacks": {inv.Stacks.Part, rbac.StacksRead},
		"deployments": {inv.StackDeployments, rbac.DeploymentsRead}, "cluster stacks": {inv.ClusterStacks.Part, rbac.MonitoringRead},
		"services": {inv.Services.Part, rbac.MonitoringRead}, "webhooks": {inv.Webhooks.Part, rbac.WebhooksManage},
	} {
		if p.part.Status != inventory.Forbidden || p.part.Permission != p.want {
			t.Errorf("with project.read alone, the %s are %+v", name, p.part)
		}
	}
	if len(inv.Attention.Items) != 0 || len(inv.Attention.Missing) == 0 || inv.Playbooks.Status != inventory.Available {
		t.Errorf("with project.read alone, the items are %+v, and the playbooks %+v", inv.Attention, inv.Playbooks)
	}
	js, md = render(t, inv)
	for _, hidden := range []string{"vm-1", "hello", "deploy\"", e.key.ID, e.server, e.worker} {
		if strings.Contains(js, hidden) || strings.Contains(md, "`"+hidden) {
			t.Errorf("with project.read alone, the inventory has %q", hidden)
		}
	}
	if e.cluster.queries != asked {
		t.Errorf("with project.read alone, the cluster was asked %d times", e.cluster.queries-asked)
	}

	// A server's key and a key's servers are named only for those who may
	// read both.
	if k := e.get(e.without(rbac.SSHKeysRead)).Servers.Items[0].SSHKey; k.ID != e.key.ID || k.Name != "" {
		t.Errorf("without ssh_keys.read, the server's key is %+v", k)
	}
	if js, md := render(t, e.get(e.with(rbac.ProjectRead, rbac.SSHKeysRead))); strings.Contains(js+md, "vm-1") ||
		!strings.Contains(js, `"servers":null`) || !strings.Contains(md, "The servers that use them aren't shown: you need `servers.read`.") {
		t.Errorf("without servers.read, the keys are %s", js)
	}
	// With monitoring.read alone, the cluster's stacks and services are there.
	if inv := e.get(e.with(rbac.ProjectRead, rbac.MonitoringRead)); inv.Stacks.Status != inventory.Forbidden || len(inv.Services.Items) != 1 ||
		len(inv.ClusterStacks.Items) != 1 {
		t.Errorf("with monitoring.read, the stacks are %+v, and the services %+v", inv.Stacks, inv.Services)
	}
	if n := e.denials(); n != 0 {
		t.Errorf("the hidden sections recorded %d denials", n)
	}

	// Who doesn't see the project gets a 404.
	if _, err := e.s.Get(testworld.As(t.Context(), e.w.User(t)), e.project); !errors.Is(err, rbac.ErrProjectNotFound) {
		t.Errorf("an outsider gets %v", err)
	}
	if _, err := e.s.Get(testworld.Anonymous(t.Context()), e.project); err == nil {
		t.Error("an anonymous caller gets the inventory")
	}
}

// Without a manager, the live parts are unavailable, with the error's code
// and message, and never what the cluster said before; the rest is there. An
// answer that can't be read is the same.
func TestUnavailable(t *testing.T) {
	e := newEnv(t)
	e.get(e.ctx)
	for code, err := range map[string]error{
		"cluster_unavailable": orchestrator.ErrClusterUnavailable, "worker_timeout": orchestrator.ErrWorkerTimeout,
		"internal_error": errors.New("the answer doesn't decode: correct horse"),
	} {
		e.cluster.err = err
		inv := e.get(e.ctx)
		for name, p := range map[string]inventory.Part{"cluster": inv.Cluster, "nodes": inv.ServerNodes, "stacks": inv.ClusterStacks.Part, "services": inv.Services.Part} {
			if p.Status != inventory.Unavailable || p.Failure == nil || p.Failure.Code != code || p.Failure.Message == "" {
				t.Errorf("%s: the %s are %+v", code, name, p)
			}
		}
		if !slices.Equal(codes(inv.Attention), []inventory.Code{inventory.ClusterUnavailable}) {
			t.Errorf("%s: the items are %v", code, codes(inv.Attention))
		}
		if inv.Servers.Status != inventory.Available || len(inv.Servers.Items) != 1 || len(inv.Stacks.Items) != 1 || inv.Stacks.Items[0].State.Revision != 1 {
			t.Errorf("%s: the stored sections are %+v, %+v", code, inv.Servers, inv.Stacks)
		}
		js, md := render(t, inv)
		for _, gone := range []string{"hello_web", "hello_default", "correct horse"} {
			if strings.Contains(js+md, gone) {
				t.Errorf("%s: the inventory has %q", code, gone)
			}
		}
		if !strings.Contains(md, "## Cluster\n\nUnavailable: `"+code+"`, `") {
			t.Errorf("%s: the document is\n%s", code, md)
		}
	}
}

// A database server is in no cluster (RES-09): it's no node that's missing,
// and a project whose servers are all database servers has no cluster that
// could be unavailable, nor any command that would form one.
func TestDatabaseServers(t *testing.T) {
	e := newEnv(t)
	pg := e.addServer("pg", "database")
	w := e.addWorker(pg, "b")
	e.conns[w] = gateway.Info{WorkerID: w, ServerID: pg, Facts: protocol.Facts{Swarm: protocol.SwarmFacts{State: "inactive"},
		Docker: protocol.DockerFacts{State: protocol.DockerAbsent}}}
	inv := e.get(e.ctx)
	if len(inv.Attention.Items) != 0 || inv.Servers.Items[0].Name != "pg" || inv.Servers.Items[0].ClusterRole != "database" {
		t.Errorf("with a database server, the items are %+v, and the servers %+v", inv.Attention.Items, inv.Servers.Items)
	}

	// Its cluster doesn't answer: with a manager, that's an item; with
	// database servers alone, there's no cluster.
	e.cluster.err = orchestrator.ErrClusterUnavailable
	if got := codes(e.get(e.ctx).Attention); !slices.Equal(got, []inventory.Code{inventory.ClusterUnavailable}) {
		t.Errorf("with a manager, the items are %v", got)
	}
	e.exec(`UPDATE servers SET cluster_role = 'database' WHERE id = ?`, e.server)
	inv = e.get(e.ctx)
	if len(inv.Attention.Items) != 0 || inv.Cluster.Status != inventory.Unavailable {
		t.Errorf("with database servers alone, the items are %+v, and the cluster %+v", inv.Attention.Items, inv.Cluster)
	}
	// Before the first swarm-cluster, with a manager, its command comes
	// with the item; never for a database server's worker alone.
	e.cluster.err = orchestrator.ErrClusterUnavailable
	e.conns[e.worker] = gateway.Info{WorkerID: e.worker, ServerID: e.server, Facts: protocol.Facts{
		Swarm: protocol.SwarmFacts{State: "inactive"}, Docker: protocol.DockerFacts{State: protocol.DockerAbsent}}}
	if items := e.get(e.ctx).Attention.Items; len(items) != 0 {
		t.Errorf("with database servers alone, never formed, the items are %+v", items)
	}
	e.exec(`UPDATE servers SET cluster_role = 'manager' WHERE id = ?`, e.server)
	if items := e.get(e.ctx).Attention.Items; len(items) != 1 || items[0].Code != inventory.ClusterUnavailable ||
		!strings.Contains(items[0].Command, "run swarm-cluster --builtin") {
		t.Errorf("with a manager, never formed, the items are %+v", items)
	}
}

// The cluster is asked for its views at the same time.
func TestLiveReadsAtOnce(t *testing.T) {
	e := newEnv(t)
	e.cluster.meet = &meeting{waiting: map[string]bool{}, all: make(chan struct{})}
	if inv := e.get(e.ctx); !inv.Cluster.OK() || !inv.ServerNodes.OK() || !inv.ClusterStacks.OK() || !inv.Services.OK() {
		t.Errorf("the live parts are %+v, %+v, %+v, %+v", inv.Cluster, inv.ServerNodes, inv.ClusterStacks.Part, inv.Services.Part)
	}
}

// A list has at most 200 items, and says how many there are, and the document
// where they all are.
func TestTruncated(t *testing.T) {
	e := newEnv(t)
	for i := range 201 {
		e.addServer(fmt.Sprintf("w-%03d", i), "worker")
	}
	inv := e.get(e.ctx)
	if l := inv.Servers; len(l.Items) != 200 || l.Total != 202 || !l.Truncated {
		t.Errorf("the list has %d of %d servers, truncated %t", len(l.Items), l.Total, l.Truncated)
	}
	// vm-1 is in order, and the others have neither a worker nor a node.
	if a := inv.Attention; len(a.Items) != 200 || a.Total != 402 || !a.Truncated {
		t.Errorf("the attention has %d of %d items, truncated %t", len(a.Items), a.Total, a.Truncated)
	}
	js, md := render(t, inv)
	if want := "These are the first 200 of 202. `GET /api/v1/projects/" + e.project + "/servers` and `labctl server list --project " + e.project +
		"` list them all."; !strings.Contains(md, want) || !strings.Contains(js, `"total":202,"truncated":true`) {
		t.Errorf("the document doesn't say where the servers are")
	}
}

// No secret of the project or the platform, and no variable's value at all, is
// in the inventory.
func TestNoSecrets(t *testing.T) {
	e := newEnv(t)
	secrets := map[string]string{
		"secret variable": "secret-variable-7f3a91", "variable": "plain-variable-7f3a91", "registry password": "registry-password-7f3a91",
		"platform secret": "platform-secret-7f3a91", "platform variable": "platform-plain-7f3a91",
		"platform playbooks' variable": "platform-playbooks-plain-7f3a91",
	}
	adminCtx := testworld.As(t.Context(), e.admin)
	for name, v := range map[string]string{"A_SECRET": "secret variable", "A_PLAIN": "variable"} {
		if _, err := e.variables.Create(e.ctx, e.project, variables.NewVariable{Name: name, Secret: name == "A_SECRET",
			Value: secret.FromString(secrets[v])}); err != nil {
			t.Fatal(err)
		}
	}
	for name, v := range map[string]string{"P_SECRET": "platform secret", "P_PLAIN": "platform variable", "PP_PLAIN": "platform playbooks' variable"} {
		scope := variables.EveryProject
		if name == "PP_PLAIN" {
			scope = variables.PlatformPlaybooks
		}
		if _, err := e.platformVars.Create(adminCtx, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: name, Secret: name == "P_SECRET",
			Value: secret.FromString(secrets[v])}, Scope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.registries.Create(e.ctx, e.project, registries.NewRegistry{Name: "lab", URL: "http://registry:5000", Username: "lab",
		Password: secret.FromString(secrets["registry password"])}); err != nil {
		t.Fatal(err)
	}
	private, err := e.keys.PrivateKey(t.Context(), e.project, e.key.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.TrimSpace(string(private.Reveal())), "\n") {
		if !strings.HasPrefix(line, "-----") {
			secrets[fmt.Sprintf("line %d of the private key", i)] = line
		}
	}
	_, join, err := e.workers.CreateJoinToken(e.ctx, e.project, workers.NewJoinToken{Description: "x"})
	if err != nil {
		t.Fatal(err)
	}
	secrets["join token"] = string(join.Reveal())
	hook, err := e.webhooks.Create(e.ctx, e.project, webhooks.Target{Service: "hello_web"})
	if err != nil {
		t.Fatal(err)
	}
	secrets["webhook's URL"] = string(hook.URL.Reveal())
	secrets["webhook's token"] = secrets["webhook's URL"][strings.LastIndex(secrets["webhook's URL"], "/")+1:]
	secrets["worker's credential"] = strings.Repeat("a", 64)

	js, md := render(t, e.get(e.ctx))
	for what, v := range secrets {
		if strings.Contains(js, v) || strings.Contains(md, v) {
			t.Errorf("the inventory has the %s", what)
		}
	}
	for _, there := range []string{"A_SECRET", "A_PLAIN", "P_SECRET", "P_PLAIN", "registry:5000", "deploy", "hello_web"} {
		if !strings.Contains(js, there) || !strings.Contains(md, there) {
			t.Errorf("the inventory doesn't have %s", there)
		}
	}
	// A variable of the platform playbooks isn't the project's to know of
	// (RES-10).
	if strings.Contains(js, "PP_PLAIN") || strings.Contains(md, "PP_PLAIN") {
		t.Error("the inventory names the platform playbooks' variable")
	}
}

// Watch, the alerts' (ALR-01), reads the attention items of the servers,
// workers, cluster, nodes and services with no principal, checking no
// permission and recording no denial, and leaves the other parts out; it
// says when the cluster was never formed.
func TestWatch(t *testing.T) {
	e := newEnv(t)
	delete(e.conns, e.worker)
	e.cluster.nodes[0].State = "down"
	e.cluster.services[0].Running = 0
	before := e.denials()
	p, err := projects.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit).Get(e.ctx, e.project)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := e.s.Watch(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(inv.Attention); !slices.Equal(got, []inventory.Code{inventory.WorkerDisconnected,
		inventory.NodeNotReady, inventory.ServiceUnhealthy}) {
		t.Errorf("Watch's items are %v", got)
	}
	if !inv.Servers.OK() || !inv.ServerWorkers.OK() || !inv.Nodes.OK() || !inv.Services.OK() || inv.Stacks.OK() ||
		inv.Runs.OK() || inv.Variables.OK() || inv.Unformed {
		t.Errorf("Watch's parts: servers %v, workers %v, nodes %v, services %v, stacks %v, runs %v, variables %v, unformed %v",
			inv.Servers.Status, inv.ServerWorkers.Status, inv.Nodes.Status, inv.Services.Status, inv.Stacks.Status,
			inv.Runs.Status, inv.Variables.Status, inv.Unformed)
	}
	if len(inv.Nodes.Items) != 1 || inv.Nodes.Items[0].State != "down" {
		t.Errorf("Watch's nodes are %+v", inv.Nodes.Items)
	}
	if n := e.denials() - before; n != 0 {
		t.Errorf("Watch recorded %d denials", n)
	}

	// A worker connected outside a swarm: the cluster was never formed,
	// whatever its server's role.
	e.exec("UPDATE servers SET cluster_role = 'worker'")
	e.conns[e.worker] = gateway.Info{WorkerID: e.worker, ServerID: e.server, Facts: protocol.Facts{Swarm: protocol.SwarmFacts{State: "inactive"}}}
	e.cluster.err = orchestrator.ErrClusterUnavailable
	if inv, err = e.s.Watch(t.Context(), p); err != nil || !inv.Unformed || inv.Services.Status != inventory.Unavailable {
		t.Errorf("a cluster never formed: unformed %v, services %v, %v", inv.Unformed, inv.Services.Status, err)
	}
}

// A project of a type without a cluster (P44) expects none: no worker is
// asked for one, its parts don't apply, and nothing that needs attention, nor
// a lookup, is about a cluster, though its server is no node, and its worker
// isn't in a swarm. The alerts' watch reads the same.
func TestWithoutCluster(t *testing.T) {
	for _, ct := range []projects.ClusterType{projects.BareMetal, projects.Database} {
		e := newEnv(t)
		e.exec(`UPDATE projects SET cluster_type = ? WHERE id = ?`, string(ct), e.project)
		e.exec(`DELETE FROM stacks`)
		e.conns[e.worker] = gateway.Info{WorkerID: e.worker, ServerID: e.server, Facts: protocol.Facts{
			Swarm: protocol.SwarmFacts{State: "inactive"}}}
		e.cluster.err = orchestrator.ErrClusterUnavailable
		e.cluster.queries = 0
		inv := e.get(e.ctx)
		if len(inv.Attention.Items) != 0 || inv.Unformed || inv.Kube != nil {
			t.Errorf("%s: the items are %+v, unformed %v, Kubernetes %v", ct, inv.Attention.Items, inv.Unformed, inv.Kube)
		}
		for name, p := range map[string]inventory.Part{"cluster": inv.Cluster, "server nodes": inv.ServerNodes,
			"nodes": inv.Nodes.Part, "cluster stacks": inv.ClusterStacks.Part, "services": inv.Services.Part,
			"stacks": inv.Stacks.Part, "stack deployments": inv.StackDeployments, "webhooks": inv.Webhooks.Part} {
			if p.Status != inventory.NotApplicable {
				t.Errorf("%s: the part %s is %s, want not_applicable", ct, name, p.Status)
			}
		}
		if !inv.Servers.OK() || len(inv.Servers.Items) != 1 || !inv.ServerWorkers.OK() || inv.Servers.Items[0].Worker == nil {
			t.Errorf("%s: the servers are %+v", ct, inv.Servers)
		}
		for _, l := range inv.Lookups {
			if l.Topic == "cluster_health" || strings.HasPrefix(l.Topic, "service_") || l.Topic == "deployment_output" {
				t.Errorf("%s: a lookup of %s", ct, l.Topic)
			}
		}

		p, err := projects.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit).Get(e.ctx, e.project)
		if err != nil {
			t.Fatal(err)
		}
		watched, err := e.s.Watch(t.Context(), p)
		if err != nil || len(watched.Attention.Items) != 0 || watched.Unformed || !watched.Servers.OK() {
			t.Errorf("%s: Watch = %+v, %v", ct, watched.Attention.Items, err)
		}
		// What isn't a cluster's still needs attention.
		delete(e.conns, e.worker)
		if watched, _ = e.s.Watch(t.Context(), p); !slices.Equal(codes(watched.Attention), []inventory.Code{inventory.WorkerDisconnected}) {
			t.Errorf("%s: without its worker, Watch's items are %v", ct, codes(watched.Attention))
		}
		if e.cluster.queries != 0 {
			t.Errorf("%s: the cluster was asked %d times", ct, e.cluster.queries)
		}

		// Without a server, the command creates one of the type's.
		e.exec(`DELETE FROM workers`)
		e.exec(`DELETE FROM servers`)
		items := e.get(e.ctx).Attention.Items
		if len(items) != 1 || items[0].Code != inventory.NoServers || strings.Contains(items[0].Command, "manager") ||
			strings.Contains(items[0].Command, "--cluster-role database") != (ct == projects.Database) {
			t.Errorf("%s: without servers, the items are %+v", ct, items)
		}
	}
}
