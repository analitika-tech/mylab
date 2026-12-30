// Package containersapi is the API of the containers of a bare-metal
// project's servers (P45): their list, one of them, and its restart.
package containersapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/containers"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the containers.
const (
	ContainersPath = api.ProjectPath + "/containers"
	ContainerPath  = api.ProjectPath + "/servers/{server_id}/containers/{container_id}"
	RestartPath    = ContainerPath + "/restart"
)

// Tag groups the operations.
const Tag = "Containers"

// Port is a port of a container.
type Port struct {
	HostIP        string `json:"host_ip" doc:"The server's address that it's published on; empty for a port that's only exposed."`
	HostPort      int    `json:"host_port" doc:"The server's port; 0 for a port that's only exposed."`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// ContainerServer is a container's server.
type ContainerServer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Compose is a container's Compose project and service.
type Compose struct {
	Project string `json:"project"`
	Service string `json:"service"`
}

// Container is a container of a server, as its Docker has it now: never its
// environment, its command or its mounts.
type Container struct {
	ID           string          `json:"id" doc:"Its full ID, 64 hex digits, which the other operations take."`
	Name         string          `json:"name"`
	Image        string          `json:"image" doc:"The image's reference that it was created with."`
	Server       ContainerServer `json:"server"`
	Compose      *Compose        `json:"compose" doc:"The Compose project and service that docker compose labelled it with; null for another container."`
	State        string          `json:"state" doc:"Docker's: created, running, paused, restarting, removing, exited or dead."`
	Health       *string         `json:"health" doc:"Its health check's: starting, healthy or unhealthy; null without one."`
	ExitCode     *int            `json:"exit_code" doc:"Its last process's; null while it runs, or before it ever did."`
	Ports        []Port          `json:"ports" nullable:"false"`
	RestartCount *int            `json:"restart_count" doc:"How often Docker restarted it by its restart policy, not counting the restarts that someone asked for; null when Docker didn't say."`
	CreatedAt    time.Time       `json:"created_at"`
	StartedAt    *time.Time      `json:"started_at" doc:"When it last started; null before it ever did."`
	FinishedAt   *time.Time      `json:"finished_at" doc:"When it last ended; null before it ever did."`
}

// ContainerOf returns the API's form of a container.
func ContainerOf(c containers.Container) Container {
	out := Container{ID: c.ID, Name: c.Name, Image: c.Image, Server: ContainerServer{ID: c.ServerID, Name: c.ServerName},
		State: c.State, ExitCode: c.ExitCode, Ports: make([]Port, len(c.Ports)), RestartCount: c.RestartCount,
		CreatedAt: c.CreatedAt, StartedAt: c.StartedAt, FinishedAt: c.FinishedAt}
	if c.ComposeProject != "" {
		out.Compose = &Compose{Project: c.ComposeProject, Service: c.ComposeService}
	}
	if c.Health != "" {
		out.Health = &c.Health
	}
	for i, p := range c.Ports {
		out.Ports[i] = Port(p)
	}
	return out
}

// ServerError is why a server can't say what it runs.
type ServerError struct {
	Code    string `json:"code" doc:"worker_missing, worker_disconnected, worker_outdated, worker_busy, worker_timeout, docker_missing, docker_access_off, docker_unavailable or docker_error."`
	Message string `json:"message" doc:"What it means, and what to do about it."`
}

// ListServer is a server that a list asked.
type ListServer struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Containers int          `json:"containers" doc:"How many containers it has, before the filters; 0 with an error."`
	Truncated  bool         `json:"truncated" doc:"It has more containers than its worker's answer holds: the list leaves some out."`
	Error      *ServerError `json:"error" doc:"Why the server can't say what it runs; null when it answered."`
}

// List is a page of containers, with the servers that were asked.
type List struct {
	api.Page[Container]
	Servers         []ListServer `json:"servers" nullable:"false" doc:"The servers that were asked, by name. One with an error isn't one without containers."`
	ComposeProjects []string     `json:"compose_projects" nullable:"false" doc:"The names of the servers' Compose projects, before the filters."`
	ObservedAt      time.Time    `json:"observed_at" doc:"When the servers were asked."`
}

type listInput struct {
	api.ListParams
	ProjectID      string `path:"project_id" doc:"The project's ID."`
	ServerID       string `query:"server_id" doc:"Only the server's containers, and only that server is asked."`
	ComposeProject string `query:"compose_project" maxLength:"512" doc:"Only the Compose project's containers, or, with -, those of no Compose project."`
	State          string `query:"state" enum:"created,running,paused,restarting,removing,exited,dead" doc:"Only the containers in the state."`
}

type listOutput struct {
	Body List
}

type containerInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServerID    string `path:"server_id" doc:"The ID of the container's server, of the project."`
	ContainerID string `path:"container_id" doc:"The container's full ID, 64 hex digits: never its name, or a prefix of its ID."`
}

type containerOutput struct {
	Body Container
}

// failures are what a server that can't answer answers, for the operations
// on one container.
const failures = "A server that can't answer is a 503: worker_missing, worker_disconnected, worker_outdated, a worker " +
	"older than the containers, docker_missing, docker_access_off, a worker that may not use the server's Docker, or " +
	"docker_unavailable, each with what to do about it, or a 504 worker_timeout."

// RegisterContainers registers on a the operations of the containers, which
// s serves. It's nil when a serves no requests, as for the OpenAPI document.
func RegisterContainers(a *api.API, s *containers.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-containers",
			Method:      http.MethodGet,
			Path:        ContainersPath,
			Summary:     "List the containers of the servers",
			Description: "Lists the containers of a bare-metal project's servers, stopped ones included, as each " +
				"server's Docker has them now: by server, Compose project, those of none last, Compose service and name. " +
				"Every server is asked at once, through its own worker, and servers says how each answered: a server " +
				"that can't say what it runs has an error, with why and what to do, so that it's never taken for one " +
				"without containers, and the others' containers are listed all the same. A container's names, image " +
				"and labels are its author's text. Its environment, command and mounts are never answered. myLab " +
				"doesn't create, start, stop, change or delete containers: there's no operation that does.",
			Tags:   []string{Tag},
			Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
		},
		Permission:  string(rbac.MonitoringRead),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		after, err := in.AfterKey(containers.ValidKey)
		if err != nil {
			return nil, err
		}
		l, err := s.List(ctx, in.ProjectID, containers.Filter{ServerID: in.ServerID, State: in.State,
			ComposeProject: in.ComposeProject}, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		page := api.NewPage(l.Items, in.Limit, containers.Container.Key)
		out := List{Servers: make([]ListServer, len(l.Servers)), ComposeProjects: l.ComposeProjects, ObservedAt: l.ObservedAt.UTC()}
		out.Items, out.NextCursor = make([]Container, len(page.Items)), page.NextCursor
		for i, c := range page.Items {
			out.Items[i] = ContainerOf(c)
		}
		for i, srv := range l.Servers {
			out.Servers[i] = ListServer{ID: srv.ID, Name: srv.Name, Containers: srv.Containers, Truncated: srv.Truncated}
			if srv.Failure != nil {
				out.Servers[i].Error = &ServerError{Code: srv.Failure.Code, Message: srv.Failure.Message}
			}
		}
		return &listOutput{Body: out}, nil
	})

	one := []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-container",
			Method:      http.MethodGet,
			Path:        ContainerPath,
			Summary:     "Get a container",
			Description: "Returns a container of a bare-metal project's server, as its Docker has it now, as the list has it. " + failures,
			Tags:        []string{Tag},
			Errors:      one,
		},
		Permission:  string(rbac.MonitoringRead),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *containerInput) (*containerOutput, error) {
		c, err := s.Get(ctx, in.ProjectID, in.ServerID, in.ContainerID)
		if err != nil {
			return nil, err
		}
		return &containerOutput{Body: ContainerOf(c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "restart-container",
			Method:      http.MethodPost,
			Path:        RestartPath,
			Summary:     "Restart a container",
			Description: "Restarts a running container of a bare-metal project's server, as docker restart does, and answers " +
				"it once it runs again: Docker asks its process to end, waits as long as the container's stop timeout " +
				"says, 10 seconds by default, and starts it again. Nothing about the container changes. One that doesn't " +
				"run is a 409 container_not_running: myLab doesn't start a stopped container. Docker's own refusal is a " +
				"409 docker_error. The restart is audited as container.restarted. A restart that takes over a minute is a " +
				"504 worker_timeout, and may still end. " + failures,
			Tags:          []string{Tag},
			DefaultStatus: http.StatusOK,
			Errors:        one,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *containerInput) (*containerOutput, error) {
		c, err := s.Restart(ctx, in.ProjectID, in.ServerID, in.ContainerID)
		if err != nil {
			return nil, err
		}
		return &containerOutput{Body: ContainerOf(c)}, nil
	})
}
