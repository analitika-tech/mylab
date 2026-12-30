package containers_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/containers"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/protocol"
)

func id(c string) string { return strings.Repeat(c, 64) }

// docker is the project's servers vm-1, whose containers are running, vm-2,
// whose Docker doesn't answer, and vm-3, without containers.
type docker struct {
	restarts   []string
	restartErr error
}

var vm1 = protocol.ContainerList{Truncated: true, Items: []protocol.Container{
	{ID: id("a"), Name: "zeta", State: "running"},
	{ID: id("b"), Name: "shop-web-1", State: "running", ComposeProject: "shop", ComposeService: "web"},
	{ID: id("c"), Name: "shop-db-1", State: "exited", ComposeProject: "shop", ComposeService: "db"},
	{ID: id("d"), Name: "blog-web-1", State: "running", ComposeProject: "blog", ComposeService: "web"},
}}

func (d *docker) Servers(context.Context, string) ([]orchestrator.Target, error) {
	return []orchestrator.Target{{ServerID: "s1", ServerName: "vm-1"}, {ServerID: "s2", ServerName: "vm-2"},
		{ServerID: "s3", ServerName: "vm-3"}}, nil
}

func (d *docker) Containers(_ context.Context, _, serverID string) (protocol.ContainerList, orchestrator.Target, error) {
	switch serverID {
	case "s1":
		return vm1, orchestrator.Target{ServerID: "s1", ServerName: "vm-1", WorkerID: "w1"}, nil
	case "s2":
		return protocol.ContainerList{}, orchestrator.Target{}, orchestrator.ErrDockerUnavailable
	case "s3":
		return protocol.ContainerList{Items: []protocol.Container{}}, orchestrator.Target{ServerID: "s3", ServerName: "vm-3"}, nil
	}
	return protocol.ContainerList{}, orchestrator.Target{}, orchestrator.ErrServerNotFound
}

func (d *docker) Restart(ctx context.Context, _, serverID, containerID string) (protocol.Container, orchestrator.Target, error) {
	if ctx.Err() != nil {
		return protocol.Container{}, orchestrator.Target{}, ctx.Err()
	}
	if serverID != "s1" {
		return protocol.Container{}, orchestrator.Target{}, orchestrator.ErrServerNotFound
	}
	d.restarts = append(d.restarts, containerID)
	return protocol.Container{ID: containerID, Name: "zeta", State: "running"},
		orchestrator.Target{ServerID: "s1", ServerName: "vm-1", WorkerID: "w1"}, d.restartErr
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return "none"
}

func names(l containers.List) string {
	out := []string{}
	for _, c := range l.Items {
		out = append(out, c.Name)
	}
	return strings.Join(out, " ")
}

// The list is by Compose project, those of none last, filtered and in
// pages; a server that can't answer says why, and hides no other's.
func TestList(t *testing.T) {
	w := testworld.New(t)
	owner := w.User(t)
	ctx := testworld.As(t.Context(), owner)
	p := w.ProjectOf(t, owner, "bare-metal")
	s := containers.New(containers.Deps{DB: w.DB, RBAC: w.RBAC, Projects: projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		Docker: &docker{}, Audit: w.Audit, Log: slog.New(slog.DiscardHandler)})

	l, err := s.List(ctx, p, containers.Filter{}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(l); got != "blog-web-1 shop-db-1 shop-web-1 zeta" {
		t.Errorf("the containers are %s", got)
	}
	if got := strings.Join(l.ComposeProjects, " "); got != "blog shop" {
		t.Errorf("the Compose projects are %s", got)
	}
	if len(l.Servers) != 3 || l.Servers[0].Containers != 4 || !l.Servers[0].Truncated || l.Servers[0].Failure != nil ||
		l.Servers[1].Failure == nil || l.Servers[1].Failure.Code != "docker_unavailable" ||
		l.Servers[2].Failure != nil || l.Servers[2].Containers != 0 {
		t.Errorf("the servers are %+v", l.Servers)
	}
	for _, tc := range []struct {
		f    containers.Filter
		want string
	}{
		{containers.Filter{State: "running"}, "blog-web-1 shop-web-1 zeta"},
		{containers.Filter{ComposeProject: "shop"}, "shop-db-1 shop-web-1"},
		{containers.Filter{ComposeProject: containers.NoComposeProject}, "zeta"},
		{containers.Filter{ComposeProject: "shop", State: "exited", ServerID: "s1"}, "shop-db-1"},
		{containers.Filter{ServerID: "s3"}, ""},
	} {
		l, err := s.List(ctx, p, tc.f, "", 10)
		if err != nil || names(l) != tc.want {
			t.Errorf("the filter %+v: %s, %v, want %s", tc.f, names(l), err, tc.want)
		}
		if tc.f.ServerID != "" && len(l.Servers) != 1 {
			t.Errorf("the filter %+v asked %+v", tc.f, l.Servers)
		}
	}
	first, _ := s.List(ctx, p, containers.Filter{}, "", 2)
	key := first.Items[1].Key()
	next, _ := s.List(ctx, p, containers.Filter{}, key, 2)
	if !containers.ValidKey(key) || containers.ValidKey("x") || names(first)+" "+names(next) != names(l) {
		t.Errorf("the pages are %s, %s", names(first), names(next))
	}
	if _, err := s.List(ctx, p, containers.Filter{ServerID: "elsewhere"}, "", 2); code(err) != "server_not_found" {
		t.Errorf("another project's server = %v", err)
	}
	if c, err := s.Get(ctx, p, "s1", id("c")); err != nil || c.Name != "shop-db-1" || c.ServerName != "vm-1" {
		t.Errorf("Get = %+v, %v", c, err)
	}
	if _, err := s.Get(ctx, p, "s1", id("f")); code(err) != "container_not_found" {
		t.Errorf("Get of an unknown one = %v", err)
	}
	if _, err := s.Get(ctx, p, "s2", id("a")); code(err) != "docker_unavailable" {
		t.Errorf("Get on a server whose Docker doesn't answer = %v", err)
	}
}

// A restart needs deployments.create, and is audited, failed or not; one
// that reached no Docker isn't. No other type's project has any of it.
func TestRestart(t *testing.T) {
	w := testworld.New(t)
	owner, viewer := w.User(t), w.User(t)
	ctx := testworld.As(t.Context(), owner)
	p, swarm := w.ProjectOf(t, owner, "bare-metal"), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	d := &docker{}
	s := containers.New(containers.Deps{DB: w.DB, RBAC: w.RBAC, Projects: projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		Docker: d, Audit: w.Audit, Log: slog.New(slog.DiscardHandler)})

	asViewer := testworld.As(t.Context(), viewer)
	if _, err := s.List(asViewer, p, containers.Filter{}, "", 10); err != nil {
		t.Errorf("a viewer's list = %v", err)
	}
	if _, err := s.Restart(asViewer, p, "s1", id("a")); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a viewer's restart = %v", err)
	}
	for name, err := range map[string]error{
		"list":    second(s.List(ctx, swarm, containers.Filter{}, "", 10)),
		"get":     second(s.Get(ctx, swarm, "s1", id("a"))),
		"restart": second(s.Restart(ctx, swarm, "s1", id("a"))),
	} {
		if code(err) != "cluster_type_mismatch" {
			t.Errorf("a Swarm project's %s = %v", name, err)
		}
	}
	if len(d.restarts) != 0 {
		t.Fatalf("refused restarts reached Docker: %v", d.restarts)
	}

	if c, err := s.Restart(ctx, p, "s1", id("a")); err != nil || c.Name != "zeta" || c.ServerName != "vm-1" {
		t.Fatalf("Restart = %+v, %v", c, err)
	}
	d.restartErr = apperr.New(apperr.Conflict, "docker_error", "no")
	if _, err := s.Restart(ctx, p, "s1", id("a")); code(err) != "docker_error" {
		t.Errorf("a restart that Docker refused = %v", err)
	}
	d.restartErr = orchestrator.ErrServerContainerNotRunning
	if _, err := s.Restart(ctx, p, "s1", id("c")); code(err) != "container_not_running" {
		t.Errorf("a stopped container's restart = %v", err)
	}
	if _, err := s.Restart(ctx, p, "s9", id("a")); code(err) != "server_not_found" {
		t.Errorf("another project's server's = %v", err)
	}
	got, err := w.Audit.List(testworld.As(t.Context(), w.User(t, rbac.AdminRole)), audit.Filter{ActionPrefix: string(audit.ContainerRestarted)}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[audit.Outcome]int{}
	for _, e := range got {
		outcomes[e.Outcome]++
		if e.TargetType != containers.TargetType || e.TargetID != id("a") || e.ProjectID != p {
			t.Errorf("the audit event is %+v", e)
		}
	}
	if outcomes[audit.Success] != 1 || outcomes[audit.Failed] != 1 || len(got) != 2 {
		t.Errorf("the restarts' audit events are %+v", got)
	}
}

func second[T any](_ T, err error) error { return err }
