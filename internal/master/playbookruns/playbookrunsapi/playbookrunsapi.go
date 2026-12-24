// Package playbookrunsapi is the HTTP API of the runs of the projects'
// playbooks (DESIGN §5, §6.6, §6.7): their operations, which package
// playbookruns serves, the stream of a run's output, and the event of a run
// that changed, playbook_run.updated, which it publishes for the service.
package playbookrunsapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/runner"
	"github.com/analitika-tech/myLab/internal/master/streams"
)

// The paths of the operations.
const (
	// RunsPath is the path of a project's runs.
	RunsPath = api.ProjectPath + "/playbook-runs"
	// RunPath is the path of a run of a project.
	RunPath = RunsPath + "/{run_id}"
	// OutputPath is the path of a run's output.
	OutputPath = RunPath + "/output"
	// CancelPath is the path of a run's cancellation.
	CancelPath = RunPath + "/cancel"
)

// RunPlaybook is the playbook that a run copied, as the API shows it.
type RunPlaybook struct {
	ID                 *string `json:"id" doc:"The ID of the project's playbook; null for a platform playbook and a built-in one, and once the playbook is deleted: the run keeps its copy."`
	PlatformPlaybookID *string `json:"platform_playbook_id" doc:"The platform playbook's ID; null for a project's playbook and a built-in one, and once the platform playbook is deleted: the run keeps its copy."`
	BuiltinKey         *string `json:"builtin_key" doc:"The built-in playbook's key; null for a saved playbook."`
	Name               string  `json:"name" doc:"The playbook's name when the run was created."`
	Version            *int64  `json:"version" doc:"The saved playbook's version when the run was created; null for a built-in playbook." example:"3"`
	ContentHash        string  `json:"content_hash" doc:"The SHA-256 of the content that the run executes, in lower-case hex." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
}

// VariableUsed is a variable that a run used, as the API shows it: never its
// value.
type VariableUsed struct {
	Name    string `json:"name" doc:"The variable's name." example:"DB_PASSWORD"`
	Version int64  `json:"version" doc:"The version of its value that the run used." example:"2"`
	Secret  bool   `json:"secret" doc:"Whether the variable is secret, and so masked in the run's output."`
	Scope   string `json:"scope" enum:"project,platform" doc:"Whose variable it was: the project's own, or the platform's, which the project had none of its own in place of."`
}

// RunError is why a run failed, as the API shows it.
type RunError struct {
	Code    string `json:"code" enum:"ansible_failed,timeout,master_restarted,output_persist_failed,runner_error,verification_failed" doc:"Why the run failed: ansible-playbook exited with another status than 0, which exit_code is (ansible_failed); the run took longer than its timeout (timeout); the master stopped during the run (master_restarted); the master couldn't store the run's output, so it cancelled the run (output_persist_failed); the master couldn't execute the run, which its log explains (runner_error); or the check that a built-in playbook runs after it failed (verification_failed)."`
	Message string `json:"message" doc:"What happened, for people."`
}

// RunJob is the job that started a run (RUN-10), as the API shows it.
type RunJob struct {
	ID   string `json:"id" doc:"The job's ID."`
	Name string `json:"name" doc:"The job's name now." example:"nightly"`
}

// PlaybookRun is a run as the API shows it, without its playbook's
// content: in lists, and as the data of playbook_run.updated.
type PlaybookRun struct {
	ID              string                 `json:"id" doc:"The run's ID."`
	Playbook        RunPlaybook            `json:"playbook" doc:"The playbook that the run copied when it was created."`
	Mode            string                 `json:"mode" enum:"run,check" doc:"run runs the playbook; check is a dry run, with --check --diff, which still runs code on the master, and the tasks with check_mode: false."`
	Status          string                 `json:"status" enum:"queued,running,succeeded,failed,cancelled" doc:"queued until the master has a uid for the run, then running, then succeeded when ansible-playbook exited with 0, failed, with error, or cancelled."`
	ServerIDs       []string               `json:"server_ids" nullable:"false" doc:"The IDs of the servers that the run targets, in the order of their names when it was created: those that the request named, or every server of the project. Empty for a platform playbook whose plays all run on the master."`
	ExtraVarKeys    []string               `json:"extra_var_keys" nullable:"false" doc:"The top-level keys of the run's extra vars, sorted. Their values aren't stored." example:"[\"app_version\"]"`
	VariablesUsed   []VariableUsed         `json:"variables_used" nullable:"false" doc:"The variables that the run used, the project's and the platform's, never their values."`
	TimeoutSeconds  int64                  `json:"timeout_seconds" doc:"How long ansible-playbook may execute, in seconds." example:"7200"`
	ExitCode        *int                   `json:"exit_code" doc:"ansible-playbook's exit status; null until it exits, and when it never started, or a signal ended it." example:"0"`
	Error           api.Nullable[RunError] `json:"error" doc:"Why the run failed; null unless it failed."`
	OutputBytes     int64                  `json:"output_bytes" doc:"The size of the stored output, in bytes."`
	OutputTruncated bool                   `json:"output_truncated" doc:"Whether the output reached 32 MiB, the most that's stored: the rest isn't, and the run goes on."`
	CreatedAt       time.Time              `json:"created_at" doc:"When the run was created."`
	CreatedBy       string                 `json:"created_by" doc:"The ID of the user who started it."`
	StartedAt       *time.Time             `json:"started_at" doc:"When it started to execute; null while it's queued, and for a run cancelled then."`
	FinishedAt      *time.Time             `json:"finished_at" doc:"When it finished; null while it's queued or running."`
	CancelledBy     *string                `json:"cancelled_by" doc:"The ID of the user who cancelled it; null when nobody did."`
	Job             api.Nullable[RunJob]   `json:"job" doc:"The job that started the run, at its time, as its owner, or by Run now, as whoever asked (RUN-10); null for a run that someone started, and once the job is deleted."`
}

// PlaybookRunOf returns r as the API shows it, without its playbook's
// content.
func PlaybookRunOf(r playbookruns.Run) PlaybookRun {
	out := PlaybookRun{
		ID: r.ID,
		Playbook: RunPlaybook{
			ID:                 nonZero(r.Playbook.ID),
			PlatformPlaybookID: nonZero(r.Playbook.PlatformID),
			BuiltinKey:         nonZero(r.Playbook.BuiltinKey),
			Name:               r.Playbook.Name,
			Version:            nonZero(r.Playbook.Version),
			ContentHash:        r.Playbook.ContentHash,
		},
		Mode:            string(r.Mode),
		Status:          string(r.Status),
		ServerIDs:       nonNil(r.ServerIDs),
		ExtraVarKeys:    nonNil(r.ExtraVarKeys),
		VariablesUsed:   make([]VariableUsed, len(r.VariablesUsed)),
		TimeoutSeconds:  int64(r.Timeout / time.Second),
		ExitCode:        r.ExitCode,
		OutputBytes:     r.OutputBytes,
		OutputTruncated: r.OutputTruncated,
		CreatedAt:       r.CreatedAt.UTC(),
		CreatedBy:       r.CreatedBy,
		StartedAt:       timeOrNil(r.StartedAt),
		FinishedAt:      timeOrNil(r.FinishedAt),
		CancelledBy:     nonZero(r.CancelledBy),
	}
	for i, v := range r.VariablesUsed {
		out.VariablesUsed[i] = VariableUsed{Name: v.Name, Version: v.Version, Secret: v.Secret, Scope: string(v.Scope)}
	}
	if r.Error != nil {
		out.Error = api.NullableOf(RunError{Code: r.Error.Code, Message: r.Error.Message})
	}
	if r.Job != nil {
		out.Job = api.NullableOf(RunJob{ID: r.Job.ID, Name: r.Job.Name})
	}
	return out
}

// PlaybookRunDetail is a run as the API shows it alone: with its
// playbook's content.
type PlaybookRunDetail struct {
	PlaybookRun
	PlaybookContent string `json:"playbook_content" doc:"The playbook that the run executes, as it was when the run was created." example:"- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"`
}

// PlaybookRunDetailOf returns r as the API shows it alone.
func PlaybookRunDetailOf(r playbookruns.Run) PlaybookRunDetail {
	return PlaybookRunDetail{PlaybookRun: PlaybookRunOf(r), PlaybookContent: r.Content}
}

// nonZero returns a pointer to v, or nil when it's the zero value.
func nonZero[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// timeOrNil returns t in UTC, or nil when it's zero.
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// nonNil returns s, or an empty slice when it's nil, which JSON shows as
// [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// RunUpdated is the event of a run that changed: it was created, it
// started, someone cancelled it, or it finished. Its data is the run.
var RunUpdated = events.NewType[PlaybookRun]("playbook_run.updated", rbac.PlaybookRunsRead)

// Publisher publishes the changes of runs as RunUpdated events, for the
// service (playbookruns.Publisher).
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the run, once the transaction that ctx is in commits.
func (p *Publisher) Updated(ctx context.Context, r playbookruns.Run) error {
	return RunUpdated.Publish(ctx, p.broker, r.ProjectID, PlaybookRunOf(r))
}

// ExtraVars are a run's extra vars: a JSON object, which the API keeps as
// it was sent, so that its numbers keep their precision.
type ExtraVars []byte

// UnmarshalJSON keeps a copy of the JSON.
func (e *ExtraVars) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*e = nil
		return nil
	}
	*e = append((*e)[:0], data...)
	return nil
}

// Schema returns the schema of extra vars, for huma: an object.
func (ExtraVars) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, AdditionalProperties: true}
}

// StartRunRequest is the body of POST
// /api/v1/projects/{project_id}/playbook-runs.
type StartRunRequest struct {
	PlaybookID         string    `json:"playbook_id,omitempty" required:"false" doc:"The ID of the project's playbook to run. Give it, platform_playbook_id or builtin."`
	PlatformPlaybookID string    `json:"platform_playbook_id,omitempty" required:"false" doc:"The ID of the platform playbook to run, in place of playbook_id: GET /api/v1/platform-playbooks lists them. It runs with the project's servers and variables."`
	Builtin            string    `json:"builtin,omitempty" required:"false" doc:"The key of the built-in playbook to run, such as swarm-cluster, in place of playbook_id: GET /api/v1/builtin-playbooks lists them. Its extra_vars are its parameters, and nothing else (422 unknown_parameter), each of its type, as GET /api/v1/builtin-playbooks/{key} lists them, with a 422 validation_failed at each field that isn't, such as body.extra_vars.databases[1].name; those that they don't set have their defaults. Its strings are taken as they are: one that holds {{, {% or {# is refused, and a secret goes in a secret variable, which a parameter of the type secret names (422 secret_reference_invalid for a variable that neither the project nor the platform has, or that isn't secret)." example:"swarm-cluster"`
	Mode               string    `json:"mode,omitempty" required:"false" enum:"run,check" default:"run" doc:"run runs the playbook; check is a dry run, with --check --diff. Both need playbook_runs.execute: a dry run still runs code on the master, and the tasks with check_mode: false."`
	ServerIDs          []string  `json:"server_ids,omitempty" required:"false" maxItems:"1000" doc:"The IDs of the project's servers to target, which limits the run to them. Without them, the run targets every server of the project. A platform playbook's plays on localhost run either way; one whose needs_servers is false targets no servers, and takes no server_ids (422 validation_failed)."`
	ExtraVars          ExtraVars `json:"extra_vars,omitempty" required:"false" doc:"Extra vars for ansible-playbook: a JSON object of up to 256 KiB. Only its top-level keys are stored. A string in them, at any depth, may reference the project's variables, and the platform's, as the playbook does, as mylab_vars.NAME, mylab_vars['NAME'] or mylab_vars[\"NAME\"], and any other use of mylab_vars is a 422 unsupported_variable_reference. mylab_vars, the top-level keys that start with mylab_, and those of the connection, ansible_host, ansible_port, ansible_user, ansible_connection, ansible_private_key_file and those that start with ansible_ssh_, are reserved: 422 extra_var_reserved. Values given here aren't masked in the output: secrets belong in variables, the project's or the platform's, which are."`
	TimeoutSeconds     int       `json:"timeout_seconds,omitempty" required:"false" minimum:"60" doc:"How long ansible-playbook may execute, in seconds: from 60 to MYLAB_RUN_MAX_DURATION, which is also the default. A run that takes longer fails with timeout." example:"600"`
}

type listRunsInput struct {
	ProjectID          string `path:"project_id" doc:"The project's ID."`
	PlaybookID         string `query:"playbook_id" doc:"Lists only the runs of the project's playbook with the ID."`
	PlatformPlaybookID string `query:"platform_playbook_id" doc:"Lists only the runs of the platform playbook with the ID."`
	BuiltinKey         string `query:"builtin_key" doc:"Lists only the runs of the built-in playbook with the key."`
	JobID              string `query:"job_id" doc:"Lists only the runs that the job with the ID started (RUN-10)."`
	Status             string `query:"status" enum:"queued,running,succeeded,failed,cancelled" doc:"Lists only the runs with the status."`
	api.ListParams
}

type listRunsOutput struct {
	Body api.Page[PlaybookRun]
}

type startRunInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      StartRunRequest
}

type runInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	RunID     string `path:"run_id" doc:"The run's ID."`
}

type runOutput struct {
	Body PlaybookRunDetail
}

type outputInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	RunID       string `path:"run_id" doc:"The run's ID."`
	Format      string `query:"format" enum:"text" doc:"text returns the output stored so far as plain text, in place of the stream."`
	Origin      string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed. Clients other than browsers leave it out."`
	LastEventID int64  `header:"Last-Event-ID" minimum:"0" doc:"The ID of the last event that the client got, the number of a chunk, from which the stream resumes, as browsers send it when they reconnect."`
}

// outputData is the data of an output event.
type outputData struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

// endData is the data of the end event.
type endData struct {
	Status   string                 `json:"status"`
	ExitCode *int                   `json:"exit_code"`
	Error    api.Nullable[RunError] `json:"error"`
}

// outputDoc describes the stream of a run's output.
var outputDoc = fmt.Sprintf("Streams the run's output, stdout and stderr merged, as server-sent events: the output "+
	"stored so far first, then the rest as the run makes it, until the run finishes. The master masks the output "+
	"before it stores it, with the secret variables of the project and the platform, and the project's registry "+
	"passwords and SSH keys, as they were when the run was created, and the master's tokens. It cuts it into chunks of valid UTF-8, of up to %d KiB, every "+
	"second or when a chunk is full, and stores up to %d MiB of it. Each chunk is one event, the same live and "+
	"when it's replayed.\n\n"+
	"output, whose ID is the chunk's number, from 1, with the data {\"seq\": …, \"text\": …}: a chunk of the "+
	"output. To resume, send the ID of the last one that you got as Last-Event-ID, as browsers do when they "+
	"reconnect: the stream sends the chunks after it, without a gap or a repeat.\n\n"+
	"end, with the data {\"status\": …, \"exit_code\": …, \"error\": …}, as the run shows them: the run "+
	"finished, and its output is complete. The stream ends after it. Its ID is the last chunk's.\n\n"+
	"closed, with the data {\"reason\": %q | %q | %q | %q}, and no ID: the stream ends early, because your "+
	"session ended, or you're no longer active (%s), you no longer hold playbook_runs.read in the project (%s), "+
	"the project was deleted (%s), or the master shuts down (%s).\n\n"+
	"A stream from a page whose Origin is neither the master's own nor one of MYLAB_ALLOWED_ORIGINS is a 403 "+
	"origin_not_allowed, and one beyond the %d that you may have open at once a 429 stream_limit_reached. With "+
	"?format=text, the answer is the output stored so far, as plain text, in place of the stream.",
	output.MaxChunkBytes>>10, output.MaxBytes>>20,
	streams.SessionEnded, streams.PermissionRevoked, streams.ProjectDeleted, api.ShuttingDown,
	streams.SessionEnded, streams.PermissionRevoked, streams.ProjectDeleted, api.ShuttingDown, streams.MaxPerUser)

// RegisterPlaybookRuns registers on a the operations of the runs of the
// projects' playbooks, which s serves, and whose output streams guards
// guard. They're nil when a serves no requests, as for the OpenAPI
// document.
func RegisterPlaybookRuns(a *api.API, s *playbookruns.Service, guards *streams.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-playbook-runs",
			Method:      http.MethodGet,
			Path:        RunsPath,
			Summary:     "List a project's playbook runs",
			Description: "Lists the project's runs, newest first, without their playbooks' content.",
			Tags:        []string{"Playbook runs"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlaybookRunsRead),
	}, func(ctx context.Context, in *listRunsInput) (*listRunsOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, playbookruns.Filter{
			PlaybookID:         in.PlaybookID,
			PlatformPlaybookID: in.PlatformPlaybookID,
			BuiltinKey:         in.BuiltinKey,
			JobID:              in.JobID,
			Status:             playbookruns.Status(in.Status),
		}, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]PlaybookRun, len(list))
		for i, r := range list {
			items[i] = PlaybookRunOf(r)
		}
		return &listRunsOutput{Body: api.NewPage(items, in.Limit, func(r PlaybookRun) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-playbook-run",
			Method:      http.MethodPost,
			Path:        RunsPath,
			Summary:     "Start a playbook run",
			Description: "Starts a run of the project's playbook, of a platform playbook or of a built-in playbook, " +
				"which executes in the background, and answers " +
				"202 with the run, queued: follow it with GET .../output, or the playbook_run.updated events. A " +
				"project runs one run of each playbook at a time (RUN-09): while another run of the same playbook is " +
				"queued or running in the project, the answer is a 409 run_in_progress, whose errors name it; other " +
				"playbooks run beside it. Before the run is created, the master checks, in this " +
				"order: the playbook, which must be the project's or the platform's (404 playbook_not_found), or a built-in (404 " +
				"builtin_playbook_not_found), whose extra permissions the caller holds (403), and whose cluster " +
				"type is the project's, if it has one (422 builtin_cluster_type_mismatch), which doesn't form the " +
				"nodes of a connected cluster (422 builtin_cluster_source_mismatch), and pass the " +
				"validation again (422 playbook_invalid); the targets: the project has servers (422 no_servers), " +
				"server_ids are all the project's (422 unknown_servers), a built-in that forms the cluster targets " +
				"the cluster's servers alone, never a database server (422 database_server, at the server_ids entry " +
				"that names one, or at builtin when the project's servers are all database servers), and none of " +
				"the servers that the run " +
				"targets has a new host key that waits to be accepted (409 host_key_pending, whose errors name " +
				"them), none of which applies to a platform playbook whose needs_servers is false; for a platform " +
				"playbook, no server of the project is called localhost, which Ansible would take for the master " +
				"(409 server_named_localhost); then the mode, the extra vars (422 extra_var_reserved, 422 " +
				"unsupported_variable_reference, and for a built-in 422 unknown_parameter) and the timeout (422 " +
				"validation_failed); a built-in's secret references, each a secret variable of the project or the " +
				"platform (422 secret_reference_invalid); then the variables that the playbook and the extra vars " +
				"reference, every one of " +
				"which the project or the platform must have (422 variables_missing, whose errors list them all), and " +
				"a built-in's secrets of their least lengths (422 validation_failed); that the master can run " +
				"playbooks (503 runner_unavailable); and the built-in's own checks of its targets, such as " +
				"postgres-server's one database server without Docker (422 one_server_required, " +
				"database_server_required, server_has_docker). The run gets exactly the variables that it references, as mylab_vars.NAME, " +
				"literally: Ansible never templates their values, and variables_used records their versions. It " +
				"executes as a uid of its own, against the servers' pinned host keys only.",
			Tags:          []string{"Playbook runs"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusAccepted,
		},
		Permission: string(rbac.PlaybookRunsExecute),
		Idempotent: true,
	}, func(ctx context.Context, in *startRunInput) (*runOutput, error) {
		r, err := s.Create(ctx, in.ProjectID, playbookruns.NewRun{
			PlaybookID:         in.Body.PlaybookID,
			PlatformPlaybookID: in.Body.PlatformPlaybookID,
			Builtin:            in.Body.Builtin,
			Mode:               runner.Mode(in.Body.Mode),
			ServerIDs:          in.Body.ServerIDs,
			ExtraVars:          in.Body.ExtraVars,
			Timeout:            time.Duration(in.Body.TimeoutSeconds) * time.Second,
		})
		if err != nil {
			return nil, err
		}
		return &runOutput{Body: PlaybookRunDetailOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-playbook-run",
			Method:      http.MethodGet,
			Path:        RunPath,
			Summary:     "Get a playbook run",
			Description: "Returns the run, with the playbook that it executes. A run of another project is a 404 " +
				"run_not_found, as is one that doesn't exist.",
			Tags:   []string{"Playbook runs"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlaybookRunsRead),
	}, func(ctx context.Context, in *runInput) (*runOutput, error) {
		r, err := s.Get(ctx, in.ProjectID, in.RunID)
		if err != nil {
			return nil, err
		}
		return &runOutput{Body: PlaybookRunDetailOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-playbook-run-output",
			Method:      http.MethodGet,
			Path:        OutputPath,
			Summary:     "Stream a playbook run's output",
			Description: outputDoc,
			Tags:        []string{"Playbook runs"},
			Errors:      []int{http.StatusNotFound, http.StatusTooManyRequests},
		},
		Permission: string(rbac.PlaybookRunsRead),
		Text:       "the output stored so far, for ?format=text.",
	}, func(ctx context.Context, in *outputInput) (*api.SSEOutput, error) {
		out, err := s.Output(ctx, in.ProjectID, in.RunID)
		if err != nil {
			return nil, err
		}
		if in.Format == "text" {
			return api.ServeText(out.WriteText), nil
		}
		if err := guards.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		g, err := guards.Open(ctx, in.ProjectID, rbac.PlaybookRunsRead)
		if err != nil {
			return nil, err
		}
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			defer g.Close()
			g.Watch(ctx, sse.Close)
			last := in.LastEventID
			st, err := out.Follow(ctx, in.LastEventID, func(c output.Chunk) error {
				last = c.Seq
				return sse.Send(strconv.FormatInt(c.Seq, 10), "output", outputData{Seq: c.Seq, Text: c.Text})
			})
			if err != nil {
				return err
			}
			end := endData{Status: string(st.Status), ExitCode: st.ExitCode}
			if st.Error != nil {
				end.Error = api.NullableOf(RunError{Code: st.Error.Code, Message: st.Error.Message})
			}
			return sse.Send(strconv.FormatInt(last, 10), "end", end)
		}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "cancel-playbook-run",
			Method:      http.MethodPost,
			Path:        CancelPath,
			Summary:     "Cancel a playbook run",
			Description: "Cancels the run, and answers 202 with it. A queued run is cancelled at once. A running " +
				"one gets SIGTERM, and what's left of it is killed 10 seconds later: its status is cancelled once " +
				"its processes are gone, unless it finished first. A run that finished is a 409 run_finished.",
			Tags:          []string{"Playbook runs"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusAccepted,
		},
		Permission: string(rbac.PlaybookRunsCancel),
	}, func(ctx context.Context, in *runInput) (*runOutput, error) {
		r, err := s.Cancel(ctx, in.ProjectID, in.RunID)
		if err != nil {
			return nil, err
		}
		return &runOutput{Body: PlaybookRunDetailOf(r)}, nil
	})
}
