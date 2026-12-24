// Package workersapi is the HTTP API of the workers (DESIGN §5, §6.1,
// §7.3): a project's join tokens and workers, which package workers serves,
// and the operations of the workers themselves: registration, with a join
// token, and whoami, with a worker's credential.
package workersapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/workers"
	"github.com/analitika-tech/myLab/protocol"
)

// The paths of the operations.
const (
	JoinTokensPath = api.ProjectPath + "/join-tokens"
	JoinTokenPath  = JoinTokensPath + "/{join_token_id}"
	WorkersPath    = api.ProjectPath + "/workers"
	WorkerPath     = WorkersPath + "/{worker_id}"
	RegisterPath   = api.BasePath + "/worker/register"
	WhoamiPath     = api.BasePath + "/worker/whoami"
	// ConnectPath and DisconnectPath are a connected Kubernetes cluster's
	// (K8S-11).
	ConnectPath    = api.ProjectPath + "/cluster/connect"
	DisconnectPath = api.ProjectPath + "/cluster/disconnect"
)

// RegisterRateLimit limits the registrations, per client IP address.
var RegisterRateLimit = ratelimit.Limit{Count: 10, Per: time.Minute}

// JoinToken is a join token as the API shows it: never its token.
type JoinToken struct {
	ID            string     `json:"id" doc:"The token's ID."`
	Description   string     `json:"description" doc:"What the token is for; empty for nothing."`
	Status        string     `json:"status" enum:"active,expired,exhausted,revoked" doc:"active while it registers workers; then expired, exhausted once it registered max_uses of them, or revoked."`
	ExpiresAt     time.Time  `json:"expires_at" doc:"When it stops working."`
	MaxUses       *int64     `json:"max_uses" doc:"How many workers it may register; null for as many as it's used for until it expires." example:"3"`
	Uses          int64      `json:"uses" doc:"How many workers it registered."`
	LastUsedAt    *time.Time `json:"last_used_at" doc:"When it last registered one; null until then."`
	PlaybookRunID *string    `json:"playbook_run_id" doc:"The playbook run that minted it, as worker-install does; null otherwise, and once the run is deleted."`
	CreatedAt     time.Time  `json:"created_at" doc:"When it was created."`
	CreatedBy     string     `json:"created_by" doc:"The ID of the user who created it."`
	RevokedAt     *time.Time `json:"revoked_at" doc:"When it was revoked; null unless it was."`
}

// JoinTokenOf returns t as the API shows it.
func JoinTokenOf(t workers.JoinToken) JoinToken {
	out := JoinToken{
		ID:            t.ID,
		Description:   t.Description,
		Status:        string(t.Status),
		ExpiresAt:     t.ExpiresAt.UTC(),
		Uses:          t.Uses,
		LastUsedAt:    timeOrNil(t.LastUsedAt),
		PlaybookRunID: nonEmpty(t.PlaybookRunID),
		CreatedAt:     t.CreatedAt.UTC(),
		CreatedBy:     t.CreatedBy,
		RevokedAt:     timeOrNil(t.RevokedAt),
	}
	if t.MaxUses > 0 {
		out.MaxUses = &t.MaxUses
	}
	return out
}

// CreatedJoinToken is a new join token, with its token, which no other
// answer shows.
type CreatedJoinToken struct {
	JoinToken
	Token string `json:"token" doc:"The join token, an mlj_ token, which the master doesn't keep: it's shown this once. Pipe it to mylab-worker register on the server's stdin, never on a command line." example:"mlj_aaaa..."`
}

// Worker is a worker as the API shows it: never its credential.
type Worker struct {
	ID              string          `json:"id" doc:"The worker's ID."`
	ServerID        *string         `json:"server_id" doc:"The server that it registered for; null once the server is deleted."`
	ServerName      *string         `json:"server_name" doc:"The server's current name; null once it's deleted."`
	Status          string          `json:"status" enum:"active,revoked" doc:"active until it's revoked, which keeps it as history."`
	Hostname        string          `json:"hostname" doc:"The host's name, as the worker said at registration."`
	OS              string          `json:"os" doc:"The host's OS, such as linux."`
	Arch            string          `json:"arch" doc:"The host's architecture, such as amd64."`
	WorkerVersion   string          `json:"worker_version" doc:"The worker's version, at registration."`
	EngineID        *string         `json:"engine_id" doc:"The host's Docker engine ID, which one active worker has, in one project; null if the worker didn't say."`
	InCluster       bool            `json:"in_cluster" doc:"Whether it runs inside the project's connected Kubernetes cluster, as labctl cluster connect runs it (K8S-11): it has no server, and its machine_id is the cluster's and its pod's."`
	MachineID       *string         `json:"machine_id" doc:"The SHA-256 of the host's machine ID, as its latest connection said, which one active worker has, in one project; null for a worker older than WRK-08, or a host without one."`
	RegisteredAt    time.Time       `json:"registered_at" doc:"When it registered."`
	LastConnectedAt *time.Time      `json:"last_connected_at" doc:"When it last connected; null until then."`
	RevokedAt       *time.Time      `json:"revoked_at" doc:"When it was revoked; null unless it was."`
	RevokedReason   *string         `json:"revoked_reason" enum:"manual,replaced,server_deleted,disconnected" doc:"Why it was revoked: by hand, replaced by a new registration of its server or its cluster's pod, as its server was deleted, or as labctl cluster disconnect removed it from its connected cluster; null unless it was."`
	Connected       bool            `json:"connected" doc:"Whether the worker is connected to the master now."`
	ConnectedSince  *time.Time      `json:"connected_since" doc:"When its connection started; null while it isn't connected."`
	Capabilities    []string        `json:"capabilities" doc:"The commands that the worker's connection advertises: core.* always, and those of the runtimes that its host has: swarm.* with Docker, and k8s.* with Kubernetes credentials whose API server answers; null while it isn't connected."`
	Facts           *protocol.Facts `json:"facts" doc:"What the connected worker says of its host, its Docker engine and its Kubernetes cluster, as it changes: docker.state is absent without Docker's socket or CLI, unreachable when the engine doesn't answer, or ready, and the swarm's fields are empty unless it's ready; kubernetes.state is absent without credentials, unreachable when their API server doesn't answer /readyz, or ready, with the server's version, whether the worker supports it, and the node of the worker's server; null while it isn't connected, since the master doesn't keep them."`
}

// WorkerOf returns w, whose connection is p, as the API shows it.
func WorkerOf(w workers.Worker, p gateway.Presence) Worker {
	return Worker{
		Connected:       p.Connected,
		ConnectedSince:  timeOrNil(p.Since),
		Facts:           p.Facts,
		Capabilities:    p.Capabilities,
		ID:              w.ID,
		ServerID:        nonEmpty(w.ServerID),
		ServerName:      nonEmpty(w.ServerName),
		Status:          string(w.Status),
		Hostname:        w.Hostname,
		OS:              w.OS,
		Arch:            w.Arch,
		WorkerVersion:   w.WorkerVersion,
		EngineID:        nonEmpty(w.EngineID),
		MachineID:       nonEmpty(w.MachineID),
		InCluster:       w.InCluster,
		RegisteredAt:    w.RegisteredAt.UTC(),
		LastConnectedAt: timeOrNil(w.LastConnectedAt),
		RevokedAt:       timeOrNil(w.RevokedAt),
		RevokedReason:   nonEmpty(string(w.RevokedReason)),
	}
}

// WorkerUpdated is the event of a worker whose connection changed: it
// connected, disconnected, or its facts changed.
var WorkerUpdated = events.NewType[Worker]("worker.updated", rbac.WorkersRead)

// Publisher publishes the workers' worker.updated events through a broker.
// It's the gateway's Publisher.
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher that publishes through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the worker, whose connection is pr, once the
// transaction that ctx is in commits.
func (p *Publisher) Updated(ctx context.Context, w workers.Worker, pr gateway.Presence) error {
	return WorkerUpdated.Publish(ctx, p.broker, w.ProjectID, WorkerOf(w, pr))
}

// Connections tell the workers' connections, and their latest vitals: the
// gateway's.
type Connections interface {
	Presence(workerID string) gateway.Presence
	Vitals(workerID string) (gateway.Vitals, bool)
}

// noConnections are the connections of an API that serves no requests.
type noConnections struct{}

func (noConnections) Presence(string) gateway.Presence     { return gateway.Presence{} }
func (noConnections) Vitals(string) (gateway.Vitals, bool) { return gateway.Vitals{}, false }

// VitalsPath is the path of a worker's vitals.
const VitalsPath = WorkerPath + "/vitals"

// ErrWorkerUnavailable answers for the vitals of a worker that isn't
// connected, or hasn't reported yet.
var ErrWorkerUnavailable = apperr.New(apperr.Unavailable, "worker_unavailable",
	"the worker isn't connected, or hasn't reported its vitals yet")

// Vitals are a worker's latest vitals, as it reported them, which the
// master keeps in memory only (P18).
type Vitals struct {
	protocol.TelemetryReport
	ReceivedAt time.Time `json:"received_at" doc:"When the master got the report."`
	AgeMS      int64     `json:"age_ms" doc:"How old the report is, in milliseconds, since the master got it."`
}

type vitalsOutput struct {
	Body Vitals
}

// nonEmpty returns a pointer to s, or nil when it's "".
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// timeOrNil returns t in UTC, or nil when it's zero.
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// CreateJoinTokenRequest is the body of POST
// /api/v1/projects/{project_id}/join-tokens.
type CreateJoinTokenRequest struct {
	Description      string `json:"description,omitempty" required:"false" doc:"What the token is for, up to 10,000 characters."`
	ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty" required:"false" minimum:"60" maximum:"2592000" doc:"How long the token works, in seconds: from 60 to 30 days. 86,400, a day, by default." example:"3600"`
	MaxUses          int64  `json:"max_uses,omitempty" required:"false" minimum:"1" doc:"How many workers the token may register. Without it, the token works until it expires or is revoked." example:"3"`
}

// RegisterRequest is the body of POST /api/v1/worker/register.
type RegisterRequest struct {
	ServerID      string   `json:"server_id,omitempty" required:"false" doc:"The ID of the server, of the join token's project, that the worker runs on; none for a worker in_cluster."`
	Hostname      string   `json:"hostname" doc:"The host's name." example:"vm-1"`
	OS            string   `json:"os" doc:"The host's OS, as Go names it." example:"linux"`
	Arch          string   `json:"arch" doc:"The host's architecture, as Go names it." example:"amd64"`
	WorkerVersion string   `json:"worker_version" doc:"The worker's version." example:"1.4.0"`
	EngineID      string   `json:"engine_id,omitempty" required:"false" doc:"The host's Docker engine ID. An engine is one active worker's, in one project: one of another project is a 409 host_in_other_project."`
	InCluster     bool     `json:"in_cluster,omitempty" required:"false" doc:"Set by a worker that runs inside the join token's project's connected Kubernetes cluster (K8S-11), which gives no server_id, host_keys or engine_id, but machine_id. A project whose cluster isn't connected is a 422 cluster_not_connected."`
	MachineID     string   `json:"machine_id,omitempty" required:"false" doc:"A worker in_cluster's identity: the SHA-256, in lower-case hex, of its cluster's kube-system namespace's UID and its pod's ordinal. A pod of another project's cluster is a 409 host_in_other_project; the project's own active worker of the pod, which lost its state, is revoked as replaced." example:"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"`
	HostKeys      []string `json:"host_keys,omitempty" required:"false" maxItems:"16" doc:"The host's public SSH host keys, the lines of its /etc/ssh/ssh_host_*_key.pub files: one must be the server's pinned host key, or it's a 422 host_key_mismatch. That catches a wrong server ID; the join token is the proof." example:"[\"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI... root@vm-1\"]"`
}

// Registered is a registered worker, with its credential, which no other
// answer shows.
type Registered struct {
	WorkerID   string  `json:"worker_id" doc:"The worker's ID."`
	ProjectID  string  `json:"project_id" doc:"Its project's ID."`
	ServerID   *string `json:"server_id" doc:"Its server's ID; null for a worker in_cluster."`
	Credential string  `json:"credential" doc:"The worker's credential, an mlw_ token, which the master doesn't keep: it's shown this once. The worker keeps it in a 0600 file, and sends it as its bearer token."`
}

// Whoami is who a worker is.
type Whoami struct {
	WorkerID   string `json:"worker_id" doc:"The worker's ID."`
	ProjectID  string `json:"project_id" doc:"Its project's ID."`
	ServerID   string `json:"server_id" doc:"Its server's ID."`
	ServerName string `json:"server_name" doc:"Its server's name."`
}

type listJoinTokensInput struct {
	ProjectID      string `path:"project_id" doc:"The project's ID."`
	IncludeRevoked bool   `query:"include_revoked" doc:"Lists the revoked tokens too."`
	api.ListParams
}

type listJoinTokensOutput struct {
	Body api.Page[JoinToken]
}

type createJoinTokenInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateJoinTokenRequest
}

type createJoinTokenOutput struct {
	Body CreatedJoinToken
}

type joinTokenInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	JoinTokenID string `path:"join_token_id" doc:"The join token's ID."`
}

type registerInput struct {
	Body RegisterRequest
}

type registerOutput struct {
	Body Registered
}

type whoamiOutput struct {
	Body Whoami
}

type listWorkersInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Status    string `query:"status" enum:"active,revoked" doc:"Lists only the workers with the status."`
	ServerID  string `query:"server_id" doc:"Lists only the workers of the server."`
	api.ListParams
}

type listWorkersOutput struct {
	Body api.Page[Worker]
}

type workerInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	WorkerID  string `path:"worker_id" doc:"The worker's ID."`
}

// WorkerWithNotes is a worker as its get shows it: with the notes that reference it, the project's and the platform's (NOTE-03).
type WorkerWithNotes struct {
	Worker
	api.Notes
}

type workerWithNotesOutput struct {
	Body WorkerWithNotes
}

// RegisterWorkers registers on a the operations of the join tokens and the
// workers, which s serves, with their connections and vitals from conns.
// Both are nil when a serves no requests, as for the OpenAPI document.
func RegisterWorkers(a *api.API, s *workers.Service, conns Connections) {
	if conns == nil {
		conns = noConnections{}
	}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-join-tokens",
			Method:      http.MethodGet,
			Path:        JoinTokensPath,
			Summary:     "List a project's join tokens",
			Description: "Lists the project's join tokens, in the order of their IDs, never with their tokens: the " +
				"revoked ones only with include_revoked.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JoinTokensManage),
	}, func(ctx context.Context, in *listJoinTokensInput) (*listJoinTokensOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListJoinTokens(ctx, in.ProjectID, in.IncludeRevoked, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]JoinToken, len(list))
		for i, t := range list {
			items[i] = JoinTokenOf(t)
		}
		return &listJoinTokensOutput{Body: api.NewPage(items, in.Limit, func(t JoinToken) string { return t.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-join-token",
			Method:      http.MethodPost,
			Path:        JoinTokensPath,
			Summary:     "Create a join token",
			Description: "Creates a join token, with which the project's servers register their workers, and answers " +
				"201 with it, and its token, shown this once: the master keeps only its hash. It works for a day, " +
				"or expires_in_seconds, up to 30 days, and registers as many workers as it's used for, or max_uses. " +
				"Holding it lets a host join the project, so it's for the worker-install playbook, or a person who " +
				"installs a worker by hand.",
			Tags:          []string{"Workers"},
			Errors:        []int{http.StatusNotFound},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.JoinTokensManage),
	}, func(ctx context.Context, in *createJoinTokenInput) (*createJoinTokenOutput, error) {
		t, tok, err := s.CreateJoinToken(ctx, in.ProjectID, workers.NewJoinToken{
			Description: in.Body.Description,
			ExpiresIn:   time.Duration(in.Body.ExpiresInSeconds) * time.Second,
			MaxUses:     in.Body.MaxUses,
		})
		if err != nil {
			return nil, err
		}
		defer tok.Wipe()
		return &createJoinTokenOutput{Body: CreatedJoinToken{JoinToken: JoinTokenOf(t), Token: string(tok.Reveal())}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-join-token",
			Method:      http.MethodDelete,
			Path:        JoinTokenPath,
			Summary:     "Revoke a join token",
			Description: "Revokes the join token, which registers no more workers, and answers 204. The workers that it " +
				"registered stay. Revoking a revoked token does nothing.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JoinTokensManage),
	}, func(ctx context.Context, in *joinTokenInput) (*struct{}, error) {
		if err := s.RevokeJoinToken(ctx, in.ProjectID, in.JoinTokenID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "register-worker",
			Method:      http.MethodPost,
			Path:        RegisterPath,
			Summary:     "Register a worker",
			Description: "Registers a worker for a server of the join token's project, with the join token as the " +
				"bearer token, and answers 201 with the worker's credential, shown this once. A token that's " +
				"unknown, revoked, expired or used up is a 401 join_token_invalid. The server must be the " +
				"token's project's (422 unknown_server), one of host_keys must be its pinned host key (422 " +
				"host_key_mismatch), and the host's Docker engine must have no active worker in another project " +
				"(409 host_in_other_project). The server's active worker, if any, is revoked: its credential then " +
				"gets a 401 worker_revoked. A worker inside a connected Kubernetes cluster (K8S-11) sets in_cluster " +
				"and machine_id instead of server_id, host_keys and engine_id. Each client IP address may register " +
				"10 workers a minute.",
			Tags:          []string{"Worker"},
			Errors:        []int{http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: api.JoinToken,
		RateLimits: []api.RateLimit{{Limit: RegisterRateLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *registerInput) (*registerOutput, error) {
		w, cred, err := s.Register(ctx, workers.Registration{
			ServerID:      in.Body.ServerID,
			Hostname:      in.Body.Hostname,
			OS:            in.Body.OS,
			Arch:          in.Body.Arch,
			WorkerVersion: in.Body.WorkerVersion,
			EngineID:      in.Body.EngineID,
			HostKeys:      in.Body.HostKeys,
			InCluster:     in.Body.InCluster,
			MachineID:     in.Body.MachineID,
		})
		if err != nil {
			return nil, err
		}
		defer cred.Wipe()
		return &registerOutput{Body: Registered{
			WorkerID: w.ID, ProjectID: w.ProjectID, ServerID: nonEmpty(w.ServerID), Credential: string(cred.Reveal()),
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "worker-whoami",
			Method:      http.MethodGet,
			Path:        WhoamiPath,
			Summary:     "Who the worker is",
			Description: "Returns the calling worker's identity, with its credential as the bearer token. A revoked " +
				"worker's credential is a 401 worker_revoked, after which the worker stops; an unknown one a 401 " +
				"unauthorized.",
			Tags: []string{"Worker"},
		},
		Permission: api.Worker,
	}, func(ctx context.Context, _ *struct{}) (*whoamiOutput, error) {
		id, err := s.Whoami(ctx)
		if err != nil {
			return nil, err
		}
		return &whoamiOutput{Body: Whoami{
			WorkerID: id.WorkerID, ProjectID: id.ProjectID, ServerID: id.ServerID, ServerName: id.ServerName,
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-workers",
			Method:      http.MethodGet,
			Path:        WorkersPath,
			Summary:     "List a project's workers",
			Description: "Lists the project's workers, revoked ones too, as history, in the order of their IDs, with " +
				"whether each is connected now, and its host's facts while it is.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.WorkersRead),
	}, func(ctx context.Context, in *listWorkersInput) (*listWorkersOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, workers.Filter{Status: workers.Status(in.Status), ServerID: in.ServerID}, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Worker, len(list))
		for i, w := range list {
			items[i] = WorkerOf(w, conns.Presence(w.ID))
		}
		return &listWorkersOutput{Body: api.NewPage(items, in.Limit, func(w Worker) string { return w.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-worker",
			Method:      http.MethodGet,
			Path:        WorkerPath,
			Summary:     "Get a worker",
			Description: "Returns the worker, with whether it's connected now, its host's facts while it is, and the " +
				"notes that reference it: the project's, and the platform's for those who read them. A worker of " +
				"another project is a 404 worker_not_found.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.WorkersRead),
	}, func(ctx context.Context, in *workerInput) (*workerWithNotesOutput, error) {
		w, err := s.Get(ctx, in.ProjectID, in.WorkerID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, workers.WorkerTargetType, w.ID)
		if err != nil {
			return nil, err
		}
		return &workerWithNotesOutput{Body: WorkerWithNotes{Worker: WorkerOf(w, conns.Presence(w.ID)), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-worker-vitals",
			Method:      http.MethodGet,
			Path:        VitalsPath,
			Summary:     "Get a worker's vitals",
			Description: "Returns the latest vitals that the worker reported, which it does every 10 s while it's " +
				"connected: its host's uptime, CPU, memory, swap, filesystems, network and Docker's containers, " +
				"when the master got them, and how old they are. A collector that failed leaves its field null, " +
				"and errors says why. The master keeps the latest report of each connected worker in memory only, " +
				"with no history: a worker that isn't connected, or hasn't reported yet, is a 503 worker_unavailable.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
		},
		Permission: string(rbac.WorkersRead),
	}, func(ctx context.Context, in *workerInput) (*vitalsOutput, error) {
		if _, err := s.Get(ctx, in.ProjectID, in.WorkerID); err != nil {
			return nil, err
		}
		v, ok := conns.Vitals(in.WorkerID)
		if !ok {
			return nil, ErrWorkerUnavailable
		}
		return &vitalsOutput{Body: Vitals{
			TelemetryReport: v.Report, ReceivedAt: v.ReceivedAt.UTC(), AgeMS: time.Since(v.ReceivedAt).Milliseconds(),
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-worker",
			Method:      http.MethodDelete,
			Path:        WorkerPath,
			Summary:     "Revoke a worker",
			Description: "Revokes the worker, whose credential then gets a 401 worker_revoked, and answers 204. It " +
				"stays listed, as history. Revoking a revoked worker does nothing.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.WorkersManage),
	}, func(ctx context.Context, in *workerInput) (*struct{}, error) {
		if err := s.Revoke(ctx, in.ProjectID, in.WorkerID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}

// ConnectConfig is what labctl cluster connect needs of the master, besides
// the join token (K8S-11).
type ConnectConfig struct {
	// WorkerURL is MYLAB_WORKER_URL: the master's URL for the workers.
	WorkerURL string
	// WorkerImage is MYLAB_WORKER_IMAGE, the repository of the worker's
	// image, and WorkerVersion the version of the workers that the master
	// serves, the image's tag.
	WorkerImage, WorkerVersion string
	// AllowInsecure lets the workers use an http:// WorkerURL: only in
	// development.
	AllowInsecure bool
}

// ConnectRequest is the body of POST P/cluster/connect.
type ConnectRequest struct {
	ReplacesJoinTokenID string `json:"replaces_join_token_id,omitempty" required:"false" doc:"The join token that the cluster held so far, which labctl cluster connect reads from its Secret: it's revoked. One that's gone already is fine."`
}

// Connection is what labctl cluster connect applies in the cluster, with
// the join token, shown this once.
type Connection struct {
	JoinToken     CreatedJoinToken `json:"join_token" doc:"The join token with which the workers inside the cluster register, shown this once: it works for a day, for as many workers as use it, and the next connect or a disconnect revokes it."`
	WorkerURL     string           `json:"worker_url" doc:"The master's URL for the workers, MYLAB_WORKER_URL, which the cluster's pods must reach." example:"https://mylab.example.com"`
	WorkerImage   string           `json:"worker_image" doc:"The worker's image, MYLAB_WORKER_IMAGE, tagged with worker_version: static, non-root, with a read-only root filesystem, which meets Pod Security's restricted profile." example:"forgejo.internal.analitika.tech/analitika-tech/mylab/worker:1.4.0"`
	WorkerVersion string           `json:"worker_version" doc:"The version of the workers that the master serves." example:"1.4.0"`
	AllowInsecure bool             `json:"allow_insecure" doc:"Whether the workers may use an http:// worker_url, as in development only."`
}

// Disconnected is the answer of POST P/cluster/disconnect.
type Disconnected struct {
	RevokedWorkerIDs []string `json:"revoked_worker_ids" nullable:"false" doc:"The workers inside the cluster that it revoked, as disconnected."`
}

type connectInput struct {
	ProjectID string          `path:"project_id" doc:"The project's ID."`
	Body      *ConnectRequest `required:"false"`
}

type connectOutput struct {
	Body Connection
}

type disconnectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
}

type disconnectOutput struct {
	Body Disconnected
}

// RegisterClusterConnection registers on a the operations of a connected
// Kubernetes cluster's workers (K8S-11), which s serves, with what cfg
// says of the master.
func RegisterClusterConnection(a *api.API, s *workers.Service, cfg ConnectConfig) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "connect-cluster",
			Method:      http.MethodPost,
			Path:        ConnectPath,
			Summary:     "Connect the project's cluster",
			Description: "Answers what labctl cluster connect applies in the project's connected Kubernetes cluster, " +
				"with the admin's own kubeconfig, which never reaches the master: a new join token, shown this " +
				"once, the master's URL for the workers, and the worker's image of the master's version. The " +
				"token that the cluster held so far, replaces_join_token_id, is revoked. A project whose cluster " +
				"myLab forms is a 422 cluster_not_connected.",
			Tags:          []string{"Workers"},
			Errors:        []int{http.StatusNotFound},
			DefaultStatus: http.StatusCreated,
		},
		Permission:  string(rbac.JoinTokensManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *connectInput) (*connectOutput, error) {
		var replaces string
		if in.Body != nil {
			replaces = in.Body.ReplacesJoinTokenID
		}
		t, tok, err := s.ConnectCluster(ctx, in.ProjectID, replaces)
		if err != nil {
			return nil, err
		}
		defer tok.Wipe()
		return &connectOutput{Body: Connection{
			JoinToken:     CreatedJoinToken{JoinToken: JoinTokenOf(t), Token: string(tok.Reveal())},
			WorkerURL:     strings.TrimSuffix(cfg.WorkerURL, "/"),
			WorkerImage:   cfg.WorkerImage + ":" + cfg.WorkerVersion,
			WorkerVersion: cfg.WorkerVersion,
			AllowInsecure: cfg.AllowInsecure,
		}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "disconnect-cluster",
			Method:      http.MethodPost,
			Path:        DisconnectPath,
			Summary:     "Disconnect the project's cluster",
			Description: "Revokes the workers inside the project's connected Kubernetes cluster, as disconnected, " +
				"and answers their IDs: labctl cluster disconnect then deletes them from the cluster, with the " +
				"admin's kubeconfig. Their credentials then get a 401 worker_revoked. A project whose cluster " +
				"myLab forms is a 422 cluster_not_connected.",
			Tags:   []string{"Workers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.WorkersManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *disconnectInput) (*disconnectOutput, error) {
		ids, err := s.DisconnectCluster(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		return &disconnectOutput{Body: Disconnected{RevokedWorkerIDs: append([]string{}, ids...)}}, nil
	})
}
