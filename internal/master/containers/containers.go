// Package containers is the containers of a bare-metal project's servers
// (P45): the list of what runs, and has run, on each, read live from its
// Docker through its own worker, and the restart of one that runs. Nothing
// is stored, and nothing here creates, starts, stops, changes or deletes a
// container: whoever runs the server does. A container's logs are package
// servicelogs', and a terminal in one package containersessions'.
//
// What a container says of itself, its name, image and Compose labels, is
// whatever its author wrote: untrusted text.
package containers

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/protocol"
)

// TargetType is the audit events' target type.
const TargetType = "container"

// NoComposeProject is the filter of the containers that no Compose project
// has: no project's name starts with a hyphen.
const NoComposeProject = "-"

// asking is how many servers are asked at once.
const asking = 16

// States are the states of a container, as Docker names them, for the
// filter.
var States = []string{"created", "running", "paused", "restarting", "removing", "exited", "dead"}

// Docker reaches the servers' containers: orchestrator.Docker.
type Docker interface {
	Servers(ctx context.Context, projectID string) ([]orchestrator.Target, error)
	Containers(ctx context.Context, projectID, serverID string) (protocol.ContainerList, orchestrator.Target, error)
	Restart(ctx context.Context, projectID, serverID, containerID string) (protocol.Container, orchestrator.Target, error)
}

// Deps are what the containers use.
type Deps struct {
	DB       *store.DB
	RBAC     *rbac.Service
	Projects *projects.Service
	Docker   Docker
	Audit    *audit.Recorder
	Log      *slog.Logger
}

// Service is the containers' service.
type Service struct {
	Deps
	now func() time.Time
}

// New returns the containers' service.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now}
}

// Container is a container of a server.
type Container struct {
	protocol.Container
	ServerID, ServerName string
}

// Key orders the containers: by server, by Compose project, those of none
// last, by Compose service, and by name.
func (c Container) Key() string {
	group := "0" + c.ComposeProject
	if c.ComposeProject == "" {
		group = "1"
	}
	return strings.Join([]string{c.ServerName, c.ServerID, group, c.ComposeService, c.Name, c.ID}, "\x00")
}

// ValidKey reports whether the key is a Key's.
func ValidKey(key string) bool { return strings.Count(key, "\x00") == 5 }

// Server is a server that a list asked: how many containers it has, or
// Failure, why it can't say.
type Server struct {
	ID, Name string
	// Containers counts the server's, before the filters.
	Containers int
	// Truncated says that the server has more than its worker's answer
	// holds.
	Truncated bool
	Failure   *apperr.Error
}

// Filter narrows a list. The empty ones don't.
type Filter struct {
	ServerID, State string
	// ComposeProject is a Compose project's name, or NoComposeProject.
	ComposeProject string
}

func (f Filter) matches(c Container) bool {
	if f.State != "" && c.State != f.State {
		return false
	}
	switch f.ComposeProject {
	case "":
		return true
	case NoComposeProject:
		return c.ComposeProject == ""
	}
	return c.ComposeProject == f.ComposeProject
}

// List is a page of the containers of a project's servers.
type List struct {
	Items []Container
	// Servers are the servers that were asked, by name: all of the
	// project's, or the filter's. One that can't say what it runs says why.
	Servers []Server
	// ComposeProjects are the names of the servers' Compose projects,
	// before the filters.
	ComposeProjects []string
	ObservedAt      time.Time
}

// List returns up to limit of the containers of the project's servers that
// the filter matches, after the one with the key, under monitoring.read.
// Every server is asked at once, live; one that can't answer is in Servers
// with its failure, and never hides the others' containers.
func (s *Service) List(ctx context.Context, projectID string, f Filter, after string, limit int) (List, error) {
	if err := s.check(ctx, rbac.MonitoringRead, projectID); err != nil {
		return List{}, err
	}
	targets, err := s.Docker.Servers(ctx, projectID)
	if err != nil {
		return List{}, err
	}
	if f.ServerID != "" {
		targets = slices.DeleteFunc(targets, func(t orchestrator.Target) bool { return t.ServerID != f.ServerID })
		if len(targets) == 0 {
			return List{}, orchestrator.ErrServerNotFound
		}
	}
	found := make([][]Container, len(targets))
	out := List{Items: []Container{}, Servers: make([]Server, len(targets)), ComposeProjects: []string{}, ObservedAt: s.now()}
	errs := make([]error, len(targets))
	slots := make(chan struct{}, asking)
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			found[i], out.Servers[i], errs[i] = s.ask(ctx, projectID, t)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return List{}, err
	}
	for _, c := range slices.Concat(found...) {
		if c.ComposeProject != "" {
			out.ComposeProjects = append(out.ComposeProjects, c.ComposeProject)
		}
		if f.matches(c) && (after == "" || c.Key() > after) {
			out.Items = append(out.Items, c)
		}
	}
	slices.Sort(out.ComposeProjects)
	out.ComposeProjects = slices.Compact(out.ComposeProjects)
	slices.SortFunc(out.Items, func(a, b Container) int { return cmp.Compare(a.Key(), b.Key()) })
	out.Items = out.Items[:min(len(out.Items), limit)]
	return out, nil
}

// ask asks a server for its containers: what keeps it from answering is
// its Failure, and an error only what's the master's own.
func (s *Service) ask(ctx context.Context, projectID string, t orchestrator.Target) ([]Container, Server, error) {
	srv := Server{ID: t.ServerID, Name: t.ServerName}
	l, _, err := s.Docker.Containers(ctx, projectID, t.ServerID)
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		srv.Failure = e
		return nil, srv, nil
	}
	if err != nil {
		return nil, srv, err
	}
	srv.Containers, srv.Truncated = len(l.Items), l.Truncated
	out := make([]Container, len(l.Items))
	for i, c := range l.Items {
		out[i] = Container{Container: c, ServerID: t.ServerID, ServerName: t.ServerName}
	}
	return out, srv, nil
}

// Get returns the container of the project's server with the full ID, live,
// under monitoring.read.
func (s *Service) Get(ctx context.Context, projectID, serverID, containerID string) (Container, error) {
	if err := s.check(ctx, rbac.MonitoringRead, projectID); err != nil {
		return Container{}, err
	}
	if !orchestrator.ValidContainerID(containerID) {
		return Container{}, orchestrator.ErrServerContainerNotFound
	}
	l, t, err := s.Docker.Containers(ctx, projectID, serverID)
	if err != nil {
		return Container{}, err
	}
	i := slices.IndexFunc(l.Items, func(c protocol.Container) bool { return c.ID == containerID })
	if i < 0 {
		return Container{}, orchestrator.ErrServerContainerNotFound
	}
	return Container{Container: l.Items[i], ServerID: t.ServerID, ServerName: t.ServerName}, nil
}

// Restart restarts the running container of the project's server, as docker
// restart does, and returns it once it runs again, under
// deployments.create. A container that doesn't run is a 409, since a restart
// would start it. The restart goes on, and is audited, whether the caller
// waits for it or not; so is one that Docker, or the worker, failed.
func (s *Service) Restart(ctx context.Context, projectID, serverID, containerID string) (Container, error) {
	if err := s.check(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return Container{}, err
	}
	ctx = context.WithoutCancel(ctx)
	c, t, err := s.Docker.Restart(ctx, projectID, serverID, containerID)
	// Without a target, or a container to restart, nothing was asked of
	// Docker.
	if err != nil && (t.WorkerID == "" || errors.Is(err, orchestrator.ErrServerContainerNotFound) ||
		errors.Is(err, orchestrator.ErrServerContainerNotRunning)) {
		return Container{}, err
	}
	e := audit.Event{Action: audit.ContainerRestarted, ProjectID: projectID, TargetType: TargetType, TargetID: containerID,
		Details: audit.Details{"server_id": serverID, "server_name": t.ServerName}}
	if err != nil {
		e.Outcome = audit.Failed
		e.Details["error_code"] = "internal_error"
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			e.Details["error_code"] = ae.Code
		}
	} else {
		e.Details["container_name"], e.Details["compose_project"] = c.Name, c.ComposeProject
	}
	if aerr := s.Audit.RecordNow(ctx, e); aerr != nil {
		s.Log.Error("can't audit a container's restart", "project_id", projectID, "container_id", containerID, "error", aerr.Error())
		if err == nil {
			err = aerr
		}
	}
	if err != nil {
		return Container{}, err
	}
	return Container{Container: c, ServerID: t.ServerID, ServerName: t.ServerName}, nil
}

// check checks the permission in the project, and that it's a bare-metal
// one.
func (s *Service) check(ctx context.Context, p rbac.Permission, projectID string) error {
	if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
		return err
	}
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return err
	}
	if ct != projects.BareMetal {
		return orchestrator.ErrNotBareMetal
	}
	return nil
}
