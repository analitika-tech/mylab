// Package containersessionsapi is the HTTP API of the container sessions
// (SES-02): the WebSocket operations that open a session, in a Swarm
// task's container or a service's, a Kubernetes pod's (K8S-08), or a
// bare-metal project's server's container, and the list and the end of the
// sessions.
package containersessionsapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/containersessions"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/streams"
)

// The paths of the sessions.
const (
	TaskSessionPath    = api.ProjectPath + "/tasks/{task_id}/session"
	ServiceSessionPath = api.ProjectPath + "/services/{service_id}/session"
	PodSessionPath     = api.ProjectPath + "/cluster/namespaces/{namespace}/pods/{pod}/session"
	// ContainerSessionPath is a server's container's, in a bare-metal
	// project.
	ContainerSessionPath = api.ProjectPath + "/servers/{server_id}/containers/{container_id}/session"
	SessionsPath         = api.ProjectPath + "/container-sessions"
	SessionPath          = SessionsPath + "/{session_id}"
)

// SessionService is a session's service.
type SessionService struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SessionPod is a Kubernetes session's pod and container (K8S-08).
type SessionPod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Container string `json:"container"`
}

// SessionContainer is a session's container of a bare-metal project's
// server, which its worker's is.
type SessionContainer struct {
	ID   string `json:"id"`
	Name string `json:"name" doc:"Its name when the session opened."`
}

// SessionWorker is the worker that served a session, and its server.
type SessionWorker struct {
	ID         string  `json:"id"`
	ServerID   *string `json:"server_id" doc:"Null once the server is deleted."`
	ServerName *string `json:"server_name"`
}

// ContainerSession is a session's record: never its input or output.
type ContainerSession struct {
	ID        string            `json:"id"`
	UserID    string            `json:"user_id" doc:"Who opened it."`
	Service   *SessionService   `json:"service" doc:"A Swarm session's service; null for another's."`
	TaskID    *string           `json:"task_id" doc:"A Swarm session's task; null for another's."`
	NodeID    *string           `json:"node_id" doc:"A Swarm session's task's node; null for another's."`
	Pod       *SessionPod       `json:"pod" doc:"A Kubernetes session's namespace, pod and container; null for another's."`
	Container *SessionContainer `json:"container" doc:"The container of a bare-metal project's server, which worker names; null for another's."`
	Worker    *SessionWorker    `json:"worker" doc:"Null once the worker is deleted. A Kubernetes session's is the worker whose credentials ran it, through the API server."`
	Program   string            `json:"program" doc:"The command's first element: never its arguments, which can hold credentials."`
	TTY       bool              `json:"tty"`
	Status    string            `json:"status" enum:"active,ended"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   *time.Time        `json:"ended_at"`
	EndReason *string           `json:"end_reason" enum:"exited,client_closed,idle_timeout,max_duration,terminated,permission_revoked,session_ended,project_deleted,worker_disconnected,master_restarted,error"`
	ExitCode  *int              `json:"exit_code" doc:"The process's, when it exited."`
	BytesIn   int64             `json:"bytes_in"`
	BytesOut  int64             `json:"bytes_out"`
	EndedBy   *string           `json:"ended_by" doc:"The user who ended it, when one did."`
}

// SessionOf returns the API's form of a session.
func SessionOf(s containersessions.Session) ContainerSession {
	out := ContainerSession{ID: s.ID, UserID: s.UserID, Program: s.Program, TTY: s.TTY, Status: s.Status,
		StartedAt: s.StartedAt.UTC(), EndReason: s.EndReason, ExitCode: s.ExitCode, BytesIn: s.BytesIn,
		BytesOut: s.BytesOut, EndedBy: s.EndedBy}
	switch {
	case s.Pod != "":
		out.Pod = &SessionPod{Namespace: s.Namespace, Name: s.Pod, Container: s.Container}
	case s.TaskID == "":
		out.Container = &SessionContainer{ID: s.ContainerID, Name: s.Container}
	default:
		out.Service = &SessionService{ID: s.ServiceID, Name: s.ServiceName}
		out.TaskID, out.NodeID = new(s.TaskID), new(s.NodeID)
	}
	if s.WorkerID != nil {
		out.Worker = &SessionWorker{ID: *s.WorkerID, ServerID: s.ServerID, ServerName: s.ServerName}
	}
	if s.EndedAt != nil {
		out.EndedAt = new(s.EndedAt.UTC())
	}
	return out
}

// SessionUpdated is the event of a session that opened or ended. Its data
// is the session.
var SessionUpdated = events.NewType[ContainerSession]("container_session.updated", rbac.ContainerSessionsManage)

// Publisher publishes the changes of sessions as SessionUpdated events,
// for the service (containersessions.Publisher).
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the session, once the transaction that ctx is in
// commits.
func (p *Publisher) Updated(ctx context.Context, s containersessions.Session) error {
	return SessionUpdated.Publish(ctx, p.broker, s.ProjectID, SessionOf(s))
}

type taskSessionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	TaskID    string `path:"task_id" doc:"The task's ID, 25 lower-case letters and digits: never a prefix of it."`
	Origin    string `header:"Origin" doc:"The origin of the page that opens the session, which browsers send: the master's own, or one of MYLAB_ALLOWED_ORIGINS, or a 403 origin_not_allowed."`
	Protocol  string `header:"Sec-WebSocket-Protocol" doc:"Must offer mylab.session.v1, or a 400 subprotocol_required."`
}

type serviceSessionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServiceID string `path:"service_id" doc:"The service's ID, 25 lower-case letters and digits: never its name."`
	Origin    string `header:"Origin" doc:"The origin of the page that opens the session, which browsers send: the master's own, or one of MYLAB_ALLOWED_ORIGINS, or a 403 origin_not_allowed."`
	Protocol  string `header:"Sec-WebSocket-Protocol" doc:"Must offer mylab.session.v1, or a 400 subprotocol_required."`
}

type podSessionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The pod's namespace, which myLab must manage for the project, or a 403 namespace_not_managed."`
	Pod       string `path:"pod" doc:"The pod's name."`
	Container string `query:"container" doc:"The container's name, an app container's or an init container's, native sidecars included, which a pod of several app containers needs: without it, such a pod is a 422 container_required, whose details name its app containers."`
	Origin    string `header:"Origin" doc:"The origin of the page that opens the session, which browsers send: the master's own, or one of MYLAB_ALLOWED_ORIGINS, or a 403 origin_not_allowed."`
	Protocol  string `header:"Sec-WebSocket-Protocol" doc:"Must offer mylab.session.v1, or a 400 subprotocol_required."`
}

type containerSessionInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServerID    string `path:"server_id" doc:"The ID of the container's server, of the project."`
	ContainerID string `path:"container_id" doc:"The container's full ID, 64 hex digits: never its name, or a prefix of its ID."`
	Origin      string `header:"Origin" doc:"The origin of the page that opens the session, which browsers send: the master's own, or one of MYLAB_ALLOWED_ORIGINS, or a 403 origin_not_allowed."`
	Protocol    string `header:"Sec-WebSocket-Protocol" doc:"Must offer mylab.session.v1, or a 400 subprotocol_required."`
}

type listInput struct {
	api.ListParams
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Status    string `query:"status" enum:"active,ended" doc:"Only the sessions with the status."`
	UserID    string `query:"user_id" doc:"Only the user's sessions: with container_sessions.manage only, or a 403 permission_denied."`
}

type listOutput struct {
	Body api.Page[ContainerSession]
}

type sessionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	SessionID string `path:"session_id" doc:"The session's ID."`
}

// sessionDoc describes the WebSocket of a session.
var sessionDoc = fmt.Sprintf("Opens an interactive session in a running container, over a WebSocket of the "+
	"subprotocol %s: a shell, or a single command, run as Docker's exec, on the worker of the container's node, "+
	"which the master trusts only once a manager's node list maps the node to that worker's server. These checks "+
	"come before the upgrade, in order, as problems: the permission, container_sessions.create, which is "+
	"root-equivalent, and whose denial is audited; the Origin, which must be the master's own or one of "+
	"MYLAB_ALLOWED_ORIGINS (403 origin_not_allowed); the subprotocol (400 subprotocol_required); %d active sessions "+
	"per user, across projects (429 session_limit_reached), and the user's %d streams (429 stream_limit_reached); "+
	"then the target: 404 task_not_found or service_not_found, also for an ID that isn't Swarm's, 409 "+
	"task_not_running or no_running_task, 503 cluster_unavailable or worker_unavailable, 504 worker_timeout.\n\n"+
	"The messages: the client's first, within %d seconds, or the master closes with 1008 open_timeout, is a text "+
	"{\"type\":\"open\",\"command\":[\"/bin/sh\"],\"tty\":true,\"cols\":80,\"rows\":24}, where every field is "+
	"optional, with these defaults, and user and workdir may be given too: the command runs as it is, never "+
	"through a shell. Then the client sends text {\"type\":\"resize\",\"cols\":120,\"rows\":40} or {\"type\":\"eof\"}, "+
	"and binary frames of the byte 0x00 and stdin data, at most 32 KiB. The master sends text "+
	"{\"type\":\"started\",\"session_id\":\"…\"} once the process runs, binary frames of 0x01 and stdout data, or 0x02 "+
	"and stderr data, which a TTY doesn't have, and, last, text {\"type\":\"end\",\"reason\":…,\"exit_code\":0 | "+
	"null,\"error\":{code, message} | null}, then it closes the connection: 1000, 1001 when the master shuts down, "+
	"1008 for an unknown message, a second open, or a bad one, and 1009 for a message too big. The reasons: %s. "+
	"The output isn't masked, since it isn't stored or logged, and masking would hold the echo of what's typed "+
	"back: anyone who may open a session can read the container's secrets anyway. Neither input nor output is "+
	"kept anywhere, and the command is recorded only by its program.\n\n"+
	"A session without input from its client for MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT ends with idle_timeout: "+
	"output alone doesn't keep it alive. One that lasts MYLAB_CONTAINER_SESSION_MAX_DURATION ends with "+
	"max_duration. The master pings every 15 seconds, and a client that doesn't answer for 45 is gone. Docker "+
	"can't stop an exec: closing a session hangs up a TTY, which ends shells and their foreground jobs, but a "+
	"process that ignores the hangup, or one without a TTY that doesn't read its stdin, runs on until it exits or "+
	"the container stops.", containersessions.Subprotocol, containersessions.MaxPerUser, streams.MaxPerUser,
	int(containersessions.OpenTimeout.Seconds()), strings.Join(containersessions.Reasons, ", "))

// RegisterSessions registers on a the operations of the sessions, which s
// serves. It's nil when a serves no requests, as for the OpenAPI document.
func RegisterSessions(a *api.API, s *containersessions.Service) {
	open := func(ctx context.Context, projectID, origin, protocols string, t containersessions.Target) (*api.UpgradeOutput, error) {
		if err := s.Authorize(ctx, projectID); err != nil {
			return nil, err
		}
		if err := s.Streams.CheckOrigin(origin); err != nil {
			return nil, err
		}
		if err := api.CheckSubprotocol(protocols, containersessions.Subprotocol); err != nil {
			return nil, err
		}
		p, err := s.Prepare(ctx, projectID, t)
		if err != nil {
			return nil, err
		}
		return api.UpgradeChecked(p.Serve), nil
	}
	errs := []int{http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "open-task-session",
			Method:      http.MethodGet,
			Path:        TaskSessionPath,
			Summary:     "Open a session in a task's container",
			Description: "In the task's container, which must run. " + sessionDoc,
			Tags:        []string{"Container sessions"},
			Errors:      errs,
		},
		Permission:  string(rbac.ContainerSessionsCreate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *taskSessionInput) (*api.UpgradeOutput, error) {
		return open(ctx, in.ProjectID, in.Origin, in.Protocol, containersessions.Target{TaskID: in.TaskID})
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "open-service-session",
			Method:      http.MethodGet,
			Path:        ServiceSessionPath,
			Summary:     "Open a session in a service's container",
			Description: "In a running task's container of the service: the one with the lowest slot, or, for a " +
				"global service, the one on the first node by hostname. " + sessionDoc,
			Tags:   []string{"Container sessions"},
			Errors: errs,
		},
		Permission:  string(rbac.ContainerSessionsCreate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *serviceSessionInput) (*api.UpgradeOutput, error) {
		return open(ctx, in.ProjectID, in.Origin, in.Protocol, containersessions.Target{ServiceID: in.ServiceID})
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "open-pod-session",
			Method:      http.MethodGet,
			Path:        PodSessionPath,
			Summary:     "Open a session in a pod's container",
			Description: "In a Kubernetes project's pod's container, which must run (409 container_not_running, as " +
				"an init container that ended), the one named, an app container or an init container, native " +
				"sidecars included, as kubectl exec -c finds them, or the pod's only app container: a pod of " +
				"several app containers without container is a 422 container_required, which names them, and a " +
				"container that it hasn't a 404 container_not_found. " +
				"Only in a namespace that myLab manages for the project (K8S-04): anywhere else, such as " +
				"kube-system, it's a 403 namespace_not_managed, since a shell there is cluster-admin's power over " +
				"the node, while reading what runs there is fine. The command runs through the API server's exec, " +
				"from any worker of the project with Kubernetes credentials, as the container's user, in its " +
				"working directory: an open with user or workdir closes with 1008 invalid_open. As with Docker, " +
				"closing a session hangs up a TTY, and a process that ignores it runs on. Otherwise, the WebSocket, its checks, messages, limits, " +
				"timeouts and record are a Swarm container's session's, as open-task-session describes them: " +
				"a pod that the cluster hasn't is a 404 not_found, no worker with credentials a 503 " +
				"cluster_unavailable.",
			Tags: []string{"Container sessions"},
			Errors: []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		},
		Permission:  string(rbac.ContainerSessionsCreate),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *podSessionInput) (*api.UpgradeOutput, error) {
		return open(ctx, in.ProjectID, in.Origin, in.Protocol, containersessions.Target{Namespace: in.Namespace,
			Pod: in.Pod, Container: in.Container})
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "open-container-session",
			Method:      http.MethodGet,
			Path:        ContainerSessionPath,
			Summary:     "Open a session in a server's container",
			Description: "In a container of a bare-metal project's server, which must run (409 container_not_running), by " +
				"its full ID: one that the server hasn't is a 404 container_not_found, and a server of another project " +
				"a 404 server_not_found. The command runs as Docker's exec, through the server's own worker. A server " +
				"that can't answer is a 503 that says why: worker_missing, worker_disconnected, worker_outdated, " +
				"docker_missing, docker_access_off or docker_unavailable. Otherwise, the WebSocket, its checks, " +
				"messages, limits, timeouts and record are a Swarm container's session's, as open-task-session " +
				"describes them.",
			Tags:   []string{"Container sessions"},
			Errors: errs,
		},
		Permission:  string(rbac.ContainerSessionsCreate),
		ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *containerSessionInput) (*api.UpgradeOutput, error) {
		return open(ctx, in.ProjectID, in.Origin, in.Protocol, containersessions.Target{ServerID: in.ServerID,
			ContainerID: in.ContainerID})
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-container-sessions",
			Method:      http.MethodGet,
			Path:        SessionsPath,
			Summary:     "List the container sessions",
			Description: "Lists the project's container sessions, newest first: everyone's with " +
				"container_sessions.manage, and otherwise your own, with container_sessions.create. A session holds " +
				"who opened it, in which container, when, how it ended, and how many bytes went in and out: never " +
				"its input or output. A Swarm session names its service, task and node; a Kubernetes one its pod, " +
				"with its namespace and container; and a bare-metal project's its container, with its worker's server. " +
				"The filters work for all.",
			Tags:   []string{"Container sessions"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ContainerSessionsCreate),
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, containersessions.Filter{Status: in.Status, UserID: in.UserID}, before,
			in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]ContainerSession, len(list))
		for i, sess := range list {
			items[i] = SessionOf(sess)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(c ContainerSession) string { return c.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "end-container-session",
			Method:        http.MethodDelete,
			Path:          SessionPath,
			Summary:       "End a container session",
			Description:   "Ends an active session, with terminated, and returns once it ended; one that ended already is left as it is. Your own, with container_sessions.create, or anyone's, with container_sessions.manage: another's is a 404 container_session_not_found.",
			Tags:          []string{"Container sessions"},
			DefaultStatus: http.StatusNoContent,
			Errors:        []int{http.StatusNotFound},
		},
		Permission: string(rbac.ContainerSessionsCreate),
	}, func(ctx context.Context, in *sessionInput) (*struct{}, error) {
		return nil, s.End(ctx, in.ProjectID, in.SessionID)
	})
}
