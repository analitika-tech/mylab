// Package cijobsapi is the HTTP API of a bare-metal project's CI jobs
// (P46, DESIGN §5): the runs that its connections' webhooks told of, with
// their jobs, the connections, and the webhook itself, which package cijobs
// serves. No operation returns a webhook's secret, but the ones that make
// it.
package cijobsapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/forge/forgeapi"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	Path            = api.ProjectPath + "/ci-jobs"
	RunsPath        = Path + "/runs"
	RunPath         = RunsPath + "/{run_id}"
	JobsPath        = RunPath + "/jobs"
	ConnectionsPath = Path + "/connections"
	ConnectionPath  = ConnectionsPath + "/{connection_id}"
	SecretPath      = ConnectionPath + "/secret"
	HookPath        = api.BasePath + "/ci-jobs/hooks/{connection_id}"
	tag             = "CI jobs"
)

// HookIPLimit is how often each client IP address may deliver, signed or
// not: a forge's deliveries all come from a few.
var HookIPLimit = ratelimit.Limit{Count: 6000, Per: time.Minute}

// CIRunConnection is the connection through which a run came.
type CIRunConnection struct {
	ID   string `json:"id"`
	Name string `json:"name" example:"GitHub"`
}

// CIRun is a run of a workflow, one for all of its attempts.
type CIRun struct {
	ID               string          `json:"id" doc:"The run's ID in myLab."`
	Connection       CIRunConnection `json:"connection"`
	Forge            string          `json:"forge" enum:"github,forgejo"`
	Repository       string          `json:"repository" doc:"The repository's full name." example:"acme/shop"`
	Workflow         *string         `json:"workflow" doc:"The workflow's name, or its file's, which is what Forgejo sends; null until the forge tells." example:"CI"`
	Branch           *string         `json:"branch" doc:"The branch, or what the forge names in its place, such as a tag, or #12 for a pull request in Forgejo; null when it says none." example:"main"`
	Event            *string         `json:"event" doc:"What started it, as the forge names it, such as push, pull_request or schedule; null when the forge didn't say: GitHub says it in the event workflow_run alone." example:"push"`
	URL              *string         `json:"url" doc:"The run on the forge; null for a link that isn't one to the connection's forge_url."`
	Attempt          int             `json:"attempt" doc:"The latest attempt: 2 after the first rerun, of all of its jobs or of some."`
	Status           string          `json:"status" enum:"waiting,running,completed,unknown" doc:"waiting until one of its jobs starts; running until the last has ended; completed; or unknown, when it hasn't ended and no delivery has told of it for 24 hours: a delivery was lost, and a later one brings it back."`
	Result           *string         `json:"result" enum:"success,failure,cancelled,skipped,timed_out,other" doc:"A completed run's result, null before: the forge's own where it sends one, or its jobs' worst."`
	JobsTotal        int             `json:"jobs_total" doc:"Its jobs that the forge has told of, each counted once, whatever its attempts."`
	JobsDone         int             `json:"jobs_done" doc:"Those that have ended."`
	StartedAt        *time.Time      `json:"started_at" doc:"When the first job of the latest attempt started; null when that's unknown, or it hasn't."`
	EndedAt          *time.Time      `json:"ended_at" doc:"When its last job ended; null until the run is completed."`
	DurationSeconds  *int64          `json:"duration_seconds" doc:"From started_at to ended_at; null without either."`
	TimesApproximate bool            `json:"times_approximate" doc:"Whether the times are when the forge's deliveries came, a few seconds late, since the forge sends none: Forgejo's."`
	CreatedAt        time.Time       `json:"created_at" doc:"When the first delivery about it came. The list is in this order."`
	UpdatedAt        time.Time       `json:"updated_at" doc:"When the last delivery about it came. The run is deleted 30 days later."`
}

// CIStep is a step of a job.
type CIStep struct {
	Number          int        `json:"number"`
	Name            string     `json:"name" example:"Run tests"`
	Status          string     `json:"status" enum:"blocked,waiting,running,completed,unknown"`
	Result          *string    `json:"result" enum:"success,failure,cancelled,skipped,timed_out,other"`
	StartedAt       *time.Time `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
	DurationSeconds *int64     `json:"duration_seconds"`
}

// CIJob is an attempt of a run's job.
type CIJob struct {
	ID               string     `json:"id"`
	Name             string     `json:"name" example:"test (1.27)"`
	Attempt          int        `json:"attempt"`
	Superseded       bool       `json:"superseded" doc:"Whether a later attempt of the job replaced this one: the run doesn't count it."`
	Labels           []string   `json:"labels" nullable:"false" doc:"The labels of the runner that it asked for." example:"[\"self-hosted\",\"linux\"]"`
	Runner           *string    `json:"runner" doc:"The runner's name; null while it has none, and where the forge doesn't say, as Forgejo."`
	URL              *string    `json:"url" doc:"The job on the forge, where its log is; null for a link that isn't one to the connection's forge_url."`
	Status           string     `json:"status" enum:"blocked,waiting,running,completed,unknown" doc:"blocked waits for other jobs, or for an approval; waiting waits for a runner; unknown never told its end."`
	Result           *string    `json:"result" enum:"success,failure,cancelled,skipped,timed_out,other" doc:"A completed job's result: other is one that's none of these, such as GitHub's neutral."`
	QueuedAt         *time.Time `json:"queued_at"`
	StartedAt        *time.Time `json:"started_at" doc:"Null for a job that never started, and for one whose start myLab didn't hear of."`
	EndedAt          *time.Time `json:"ended_at"`
	DurationSeconds  *int64     `json:"duration_seconds" doc:"From started_at to ended_at; null without either."`
	TimesApproximate bool       `json:"times_approximate" doc:"Whether the times are when the forge's deliveries came, since it sends none."`
	Steps            []CIStep   `json:"steps" nullable:"false" doc:"Its steps, up to 200, where the forge sends them: GitHub's. Empty otherwise."`
}

// CIConnection is a project's webhook of a forge.
type CIConnection struct {
	ID              string     `json:"id"`
	Name            string     `json:"name" example:"GitHub"`
	Forge           string     `json:"forge" enum:"github,forgejo"`
	ForgeURL        string     `json:"forge_url" doc:"The forge's address: myLab shows no link to another." example:"https://github.com"`
	WebhookURL      string     `json:"webhook_url" doc:"The URL to give the forge's webhook, with the secret." example:"https://mylab.example.com/api/v1/ci-jobs/hooks/01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f"`
	Status          string     `json:"status" enum:"waiting,connected,no_jobs" doc:"waiting until the first delivery with a valid signature; connected once one has told of a job or a run, or was GitHub's ping; no_jobs when deliveries come, but none of a job: the webhook's events are the wrong ones."`
	LastDeliveryAt  *time.Time `json:"last_delivery_at" doc:"When the last delivery with a valid signature came."`
	LastEvent       *string    `json:"last_event" doc:"That delivery's event." example:"workflow_job"`
	LastJobAt       *time.Time `json:"last_job_at" doc:"When the last delivery that told of a job or a run came."`
	LastProblem     *string    `json:"last_problem" enum:"missing_signature,bad_signature,wrong_forge,invalid_payload,rate_limited" doc:"Why a delivery was last refused, since the secret was made; null when none was."`
	LastProblemAt   *time.Time `json:"last_problem_at" doc:"When that was, to within a minute."`
	SecretChangedAt time.Time  `json:"secret_changed_at" doc:"When the secret was made."`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// CIConnectionWithSecret is a connection with its webhook's secret, which
// only its creation and a replacement of the secret return.
type CIConnectionWithSecret struct {
	CIConnection
	WebhookSecret string `json:"webhook_secret" doc:"The secret to give the forge's webhook, shown once: the master stores it encrypted, and never returns it again."`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// seconds returns how long it took, or nil when that's unknown.
func seconds(from, to time.Time) *int64 {
	if from.IsZero() || to.IsZero() {
		return nil
	}
	return new(max(int64(to.Sub(from)/time.Second), 0))
}

// RunOf returns the API's form of a run.
func RunOf(r cijobs.Run) CIRun {
	return CIRun{
		ID: r.ID, Connection: CIRunConnection{ID: r.ConnectionID, Name: r.ConnectionName}, Forge: r.Forge,
		Repository: r.Repository, Workflow: optional(r.Workflow), Branch: optional(r.Branch), Event: optional(r.Event),
		URL: optional(r.URL), Attempt: r.Attempt, Status: r.Status, Result: optional(r.Result),
		JobsTotal: r.JobsTotal, JobsDone: r.JobsDone, StartedAt: moment(r.StartedAt), EndedAt: moment(r.EndedAt),
		DurationSeconds: seconds(r.StartedAt, r.EndedAt), TimesApproximate: r.TimesApproximate,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

func jobOf(j cijobs.Job) CIJob {
	out := CIJob{
		ID: j.ID, Name: j.Name, Attempt: j.Attempt, Superseded: j.Superseded, Labels: j.Labels, Runner: optional(j.Runner),
		URL: optional(j.URL), Status: j.Status, Result: optional(j.Result), QueuedAt: moment(j.QueuedAt),
		StartedAt: moment(j.StartedAt), EndedAt: moment(j.EndedAt), DurationSeconds: seconds(j.StartedAt, j.EndedAt),
		TimesApproximate: j.TimesApproximate, Steps: make([]CIStep, len(j.Steps)),
	}
	for i, s := range j.Steps {
		out.Steps[i] = CIStep{Number: s.Number, Name: s.Name, Status: s.Status, Result: optional(s.Result),
			StartedAt: moment(s.StartedAt), EndedAt: moment(s.EndedAt), DurationSeconds: seconds(s.StartedAt, s.EndedAt)}
	}
	return out
}

func connectionOf(s *cijobs.Service, c cijobs.Connection) CIConnection {
	status := "no_jobs"
	switch {
	case c.LastDeliveryAt.IsZero():
		status = "waiting"
	case !c.LastJobAt.IsZero(), c.LastEvent == "ping":
		status = "connected"
	}
	return CIConnection{
		ID: c.ID, Name: c.Name, Forge: c.Forge, ForgeURL: c.ForgeURL, WebhookURL: s.WebhookURL(c.ID), Status: status,
		LastDeliveryAt: moment(c.LastDeliveryAt), LastEvent: optional(c.LastEvent), LastJobAt: moment(c.LastJobAt),
		LastProblem: optional(c.LastProblem), LastProblemAt: moment(c.LastProblemAt), SecretChangedAt: c.SecretSetAt.UTC(),
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
	}
}

// RunUpdated is the event of a run that a delivery changed, or one of its
// jobs. Its data is the run.
var RunUpdated = events.NewType[CIRun]("ci_run.updated", rbac.ProjectRead)

// Publisher publishes the changes of runs as RunUpdated events, for the
// service (cijobs.Publisher).
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the run, once the transaction that ctx is in commits.
func (p *Publisher) Updated(ctx context.Context, r cijobs.Run) error {
	return RunUpdated.Publish(ctx, p.broker, r.ProjectID, RunOf(r))
}

type (
	runsInput struct {
		api.ListParams
		ProjectID    string    `path:"project_id" doc:"The project's ID."`
		Status       string    `query:"status" enum:"waiting,running,completed,unknown" doc:"Only the runs with the status."`
		Result       string    `query:"result" enum:"success,failure,cancelled,skipped,timed_out,other" doc:"Only the completed runs with the result."`
		Forge        string    `query:"forge" enum:"github,forgejo" doc:"Only the runs of the forge."`
		ConnectionID string    `query:"connection_id" doc:"Only the runs that came through the connection."`
		Repository   string    `query:"repository" maxLength:"255" doc:"Only the runs of the repositories whose full names contain this, in any case." example:"acme/shop"`
		Since        time.Time `query:"since" doc:"Only the runs first heard of at this time or later."`
		Until        time.Time `query:"until" doc:"Only the runs first heard of before this time."`
	}
	runInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
		RunID     string `path:"run_id" doc:"The run's ID in myLab."`
	}
	jobsInput struct {
		api.ListParams
		ProjectID string `path:"project_id" doc:"The project's ID."`
		RunID     string `path:"run_id" doc:"The run's ID in myLab."`
	}
	connectionsInput struct {
		api.ListParams
		ProjectID string `path:"project_id" doc:"The project's ID."`
	}
	connectionInput struct {
		ProjectID    string `path:"project_id" doc:"The project's ID."`
		ConnectionID string `path:"connection_id" doc:"The connection's ID."`
	}
	createInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
		Body      struct {
			Forge    string `json:"forge" enum:"github,forgejo" doc:"The forge that sends the jobs. Forgejo needs version 17 or newer."`
			ForgeURL string `json:"forge_url,omitempty" maxLength:"2048" doc:"The address at which people open the forge, http:// or https://, as its links have it: for Forgejo, its ROOT_URL. Without it, GitHub's is https://github.com; Forgejo's is required." example:"https://forgejo.example.com"`
			Name     string `json:"name,omitempty" maxLength:"100" doc:"Its name in the project (409 ci_connection_name_taken for one that another has). Without it, the forge's name." example:"GitHub"`
		}
	}
	updateInput struct {
		ProjectID    string `path:"project_id" doc:"The project's ID."`
		ConnectionID string `path:"connection_id" doc:"The connection's ID."`
		Body         struct {
			ForgeURL *string `json:"forge_url,omitempty" maxLength:"2048" doc:"The forge's new address, which counts for the links of the deliveries from now on."`
			Name     *string `json:"name,omitempty" maxLength:"100" doc:"Its new name."`
		}
	}
	hookInput struct {
		ConnectionID string `path:"connection_id" doc:"The connection's ID: the URL is public, and the signature is the credential."`
		forgeapi.Delivery
	}

	runsOutput        struct{ Body api.Page[CIRun] }
	runOutput         struct{ Body CIRun }
	jobsOutput        struct{ Body api.Page[CIJob] }
	connectionsOutput struct{ Body api.Page[CIConnection] }
	connectionOutput  struct{ Body CIConnection }
	secretOutput      struct{ Body CIConnectionWithSecret }
	hookOutput        struct{ Body CIHookResult }
)

// CIHookResult is what the webhook did with a delivery.
type CIHookResult struct {
	Outcome string `json:"outcome" enum:"accepted,ignored" doc:"accepted told of a job or a run; ignored is a ping, or an event that tells of neither."`
}

const (
	about = " The CI jobs are a bare-metal project's: the workflow runs that GitHub and Forgejo 17 or newer told the " +
		"project's connections of, by their webhooks. myLab asks a forge for nothing, so what a forge doesn't send is " +
		"null, and nothing from before the connection is there. They have nothing to do with the project's jobs, " +
		"its playbooks on a schedule."
	secretDoc = " The secret is stored encrypted, and no other operation returns it."
)

// RegisterCIJobs registers the CI jobs' operations, served by s.
func RegisterCIJobs(a *api.API, s *cijobs.Service) {
	registerRuns(a, s)
	registerConnections(a, s)
	registerHook(a, s)
}

func registerRuns(a *api.API, s *cijobs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-ci-runs", Method: http.MethodGet, Path: RunsPath,
			Summary: "List a project's CI runs",
			Description: "Lists the runs of every connection of the project, the one first heard of last first: a rerun " +
				"keeps its run's place. Each is kept for 30 days after the last delivery about it." + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *runsInput) (*runsOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		runs, err := s.Runs(ctx, in.ProjectID, cijobs.Filter{
			Status: in.Status, Result: in.Result, Forge: in.Forge, ConnectionID: in.ConnectionID,
			Repository: strings.TrimSpace(in.Repository), Since: in.Since, Until: in.Until,
		}, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]CIRun, len(runs))
		for i, r := range runs {
			items[i] = RunOf(r)
		}
		return &runsOutput{Body: api.NewPage(items, in.Limit, func(r CIRun) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-ci-run", Method: http.MethodGet, Path: RunPath,
			Summary:     "Get a CI run",
			Description: "Returns the run, without its jobs, which GET …/jobs lists." + about,
			Tags:        []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *runInput) (*runOutput, error) {
		r, err := s.Run(ctx, in.ProjectID, in.RunID)
		if err != nil {
			return nil, err
		}
		return &runOutput{Body: RunOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-ci-jobs", Method: http.MethodGet, Path: JobsPath,
			Summary: "List a CI run's jobs",
			Description: "Lists the run's jobs in the order that they came, with their steps where the forge sends them, " +
				"then the attempts that later ones replaced, whose superseded is true." + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *jobsInput) (*jobsOutput, error) {
		after, err := in.AfterKey(validJobKey)
		if err != nil {
			return nil, err
		}
		jobs, err := s.Jobs(ctx, in.ProjectID, in.RunID, jobKeyOf(after), in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]CIJob, len(jobs))
		for i, j := range jobs {
			items[i] = jobOf(j)
		}
		return &jobsOutput{Body: api.NewPage(items, in.Limit, func(j CIJob) string {
			if j.Superseded {
				return "1" + j.ID
			}
			return "0" + j.ID
		})}, nil
	})
}

// A page of jobs ends at a key: 1 for a superseded attempt, or 0, and the
// job's ID.
func validJobKey(key string) bool {
	return len(key) > 1 && (key[0] == '0' || key[0] == '1') && ids.Valid(key[1:])
}

func jobKeyOf(key string) cijobs.JobKey {
	if key == "" {
		return cijobs.JobKey{}
	}
	return cijobs.JobKey{Superseded: key[0] == '1', ID: key[1:]}
}

func registerConnections(a *api.API, s *cijobs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-ci-connections", Method: http.MethodGet, Path: ConnectionsPath,
			Summary: "List a project's CI connections",
			Description: "Lists the connections in the order that they were made, with whether deliveries come, and why " +
				"the last one that was refused was." + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *connectionsInput) (*connectionsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.Connections(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]CIConnection, len(list))
		for i, c := range list {
			items[i] = connectionOf(s, c)
		}
		return &connectionsOutput{Body: api.NewPage(items, in.Limit, func(c CIConnection) string { return c.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-ci-connection", Method: http.MethodPost, Path: ConnectionsPath,
			Summary: "Connect a forge's CI jobs",
			Description: "Makes a webhook for the project, and returns its webhook_url and, once, its webhook_secret. Add " +
				"both to the webhooks of a repository or an organization on the forge, with JSON as the content type: for " +
				"GitHub with the events Workflow jobs and Workflow runs, for Forgejo with every one of Workflow job events. An " +
				"organization's sends the jobs of all its repositories, whose names every member of the project then " +
				"sees. The forge must reach the URL, GitHub from the internet." + secretDoc + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusConflict}, DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.GitBindingsManage), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *createInput) (*secretOutput, error) {
		c, secret, err := s.Connect(ctx, in.ProjectID, cijobs.NewConnection{Name: in.Body.Name, Forge: in.Body.Forge, ForgeURL: in.Body.ForgeURL})
		if err != nil {
			return nil, err
		}
		return &secretOutput{Body: CIConnectionWithSecret{CIConnection: connectionOf(s, c), WebhookSecret: secret}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-ci-connection", Method: http.MethodGet, Path: ConnectionPath,
			Summary:     "Get a CI connection",
			Description: "Returns the connection, without its secret." + about,
			Tags:        []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *connectionInput) (*connectionOutput, error) {
		c, err := s.Connection(ctx, in.ProjectID, in.ConnectionID)
		if err != nil {
			return nil, err
		}
		return &connectionOutput{Body: connectionOf(s, c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-ci-connection", Method: http.MethodPatch, Path: ConnectionPath,
			Summary:     "Change a CI connection",
			Description: "Changes the connection's name, or its forge's address: the fields that are given." + about,
			Tags:        []string{tag}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.GitBindingsManage), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *updateInput) (*connectionOutput, error) {
		c, err := s.UpdateConnection(ctx, in.ProjectID, in.ConnectionID, cijobs.Update{Name: in.Body.Name, ForgeURL: in.Body.ForgeURL})
		if err != nil {
			return nil, err
		}
		return &connectionOutput{Body: connectionOf(s, c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "replace-ci-connection-secret", Method: http.MethodPost, Path: SecretPath,
			Summary: "Replace a CI connection's secret",
			Description: "Makes a new secret, which the answer shows once. Deliveries signed with the old one are refused " +
				"from now on, so give the forge's webhook the new one at once: a forge sends a refused delivery again only " +
				"when someone asks it to." + secretDoc + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.GitBindingsManage), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *connectionInput) (*secretOutput, error) {
		c, secret, err := s.ReplaceSecret(ctx, in.ProjectID, in.ConnectionID)
		if err != nil {
			return nil, err
		}
		return &secretOutput{Body: CIConnectionWithSecret{CIConnection: connectionOf(s, c), WebhookSecret: secret}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-ci-connection", Method: http.MethodDelete, Path: ConnectionPath,
			Summary: "Delete a CI connection",
			Description: "Deletes the connection, with every run that came through it. Delete its webhook on the forge too: " +
				"the URL refuses what it still sends." + about,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.GitBindingsManage), ClusterType: api.ClusterBareMetal,
	}, func(ctx context.Context, in *connectionInput) (*struct{}, error) {
		return nil, s.Disconnect(ctx, in.ProjectID, in.ConnectionID)
	})
}

func registerHook(a *api.API, s *cijobs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "receive-ci-webhook", Method: http.MethodPost, Path: HookPath,
			Summary: "Receive a forge's CI jobs",
			Description: "The webhook of a CI connection, for GitHub's events workflow_job and workflow_run, and Forgejo's " +
				"workflow_job_<status>. The URL is public, and no session or token is needed: the signature is the " +
				"credential, the HMAC-SHA256 of the body with the connection's secret, in GitHub's X-Hub-Signature-256 or " +
				"Forgejo's X-Forgejo-Signature. Without a valid one, or for a connection that doesn't exist, the answer is " +
				"the same 401 bad_signature. A ping, or an event that tells of no job, is a 200 ignored. Another forge's " +
				"delivery than the connection's is a 422 wrong_forge, and one that can't be read a 422 invalid_payload. " +
				"Deliveries may come twice, late, or out of order: a finished job never runs again, and a rerun is an " +
				"attempt of its own. A connection takes 3000 a minute, and each client IP address 6000, else a 429. The " +
				"body, of up to 4 MiB, is JSON, or a form whose payload holds it. Only the fields that the API shows are kept.",
			Tags: []string{tag}, Errors: []int{http.StatusUnauthorized, http.StatusRequestEntityTooLarge},
			DefaultStatus: http.StatusOK, MaxBodyBytes: forgeapi.MaxBytes, RequestBody: forgeapi.RequestBody(),
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: HookIPLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *hookInput) (*hookOutput, error) {
		d, err := in.Read()
		if err != nil {
			return nil, err
		}
		if !ids.Valid(in.ConnectionID) {
			return nil, cijobs.ErrRefused
		}
		outcome, err := s.Receive(ctx, in.ConnectionID, d)
		if err != nil {
			return nil, err
		}
		return &hookOutput{Body: CIHookResult{Outcome: outcome}}, nil
	})
}
