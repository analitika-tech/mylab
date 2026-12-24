// Package jobsapi is the HTTP API of a project's jobs (RUN-10): its
// playbooks on a schedule, which package jobs serves.
package jobsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/jobs"
	"github.com/analitika-tech/mylab/internal/master/playbookruns/playbookrunsapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/runner"
)

// The paths of the operations.
const (
	JobsPath    = api.ProjectPath + "/jobs"
	JobPath     = JobsPath + "/{job_id}"
	PausePath   = JobPath + "/pause"
	ResumePath  = JobPath + "/resume"
	RunPath     = JobPath + "/run"
	PreviewPath = JobsPath + "/schedule-preview"
	tag         = "Jobs"
)

// about says what a job is, in each operation's description.
const about = " A job is a saved run with a schedule: at each time that its schedule names, in its time zone, the master " +
	"starts the run that POST …/playbook-runs would start, with the same body and the same checks, as the job's " +
	"owner, who created it, or last changed or resumed it. A fire finds a run of the same playbook in flight " +
	"(RUN-09) and waits, without moving its next time: once the run starts, the next time is counted from then, " +
	"so the times that passed are skipped, not stacked. A refused fire moves on, and fires job_not_started. A job " +
	"runs its playbook as its owner approved it: a fire whose playbook's content changed since is refused with " +
	"playbook_changed, until someone who may read the playbook reviews the change and approves the content as it is, " +
	"by naming its SHA-256 as approve_content_hash in a resume or a change. A job runs with the project's variables " +
	"and servers as they are at each fire, as any run does: only its playbook is pinned."

// ExtraVars are a job's extra vars: a JSON object, which the API keeps as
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

// MarshalJSON returns the JSON object, or {} for none.
func (e ExtraVars) MarshalJSON() ([]byte, error) {
	if len(e) == 0 {
		return []byte("{}"), nil
	}
	return e, nil
}

// Schema returns the schema of extra vars, for huma: an object.
func (ExtraVars) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, AdditionalProperties: true}
}

// JobPlaybook is a job's playbook, as the API shows it.
type JobPlaybook struct {
	Kind               string  `json:"kind" enum:"project,platform,builtin" doc:"Whose playbook it is: the project's, a platform playbook, or a built-in one."`
	ID                 *string `json:"id" doc:"The ID of the project's playbook; null for the other kinds."`
	PlatformPlaybookID *string `json:"platform_playbook_id" doc:"The platform playbook's ID; null for the other kinds."`
	BuiltinKey         *string `json:"builtin_key" doc:"The built-in playbook's key; null for the other kinds." example:"swarm-cluster"`
	Name               string  `json:"name" doc:"The playbook's name now." example:"backup"`
	Version            *int64  `json:"version" doc:"The version of the saved playbook that the job's owner approved; null for a built-in." example:"3"`
	ContentHash        string  `json:"content_hash" doc:"The SHA-256 of the content that the job's owner approved, in lower-case hex: a fire whose playbook's content differs is refused with playbook_changed, until a resume or a change of the job approves the content as it is by its hash, approve_content_hash." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
}

// JobOwner is whom a job's runs act for.
type JobOwner struct {
	ID    string `json:"id" doc:"The owner's ID."`
	Email string `json:"email" doc:"The owner's email address." example:"ada@example.com"`
}

// JobError is why a fire started no run.
type JobError struct {
	Code    string `json:"code" doc:"playbook_changed, when the playbook's content isn't what the job's owner approved; or the start's error code, such as variables_missing, unknown_servers, host_key_pending, playbook_invalid or runner_unavailable." example:"variables_missing"`
	Message string `json:"message" doc:"What it means, for people."`
}

// JobFire is how a job last fired.
type JobFire struct {
	At      time.Time              `json:"at" doc:"When it fired."`
	Outcome string                 `json:"outcome" enum:"started,waiting,refused" doc:"started a run; waiting, while a run of the same playbook was in flight in the project, which run_id names, so it tries again at the next tick; or refused, with error, and its next time moved on."`
	RunID   *string                `json:"run_id" doc:"The run that it started, or waited for; null for a refusal. Runs go with their retention."`
	Error   api.Nullable[JobError] `json:"error" doc:"Why it started no run; null unless it was refused."`
}

// Job is a project's job, as the API shows it in a list.
type Job struct {
	ID             string                `json:"id" doc:"The job's ID: its alerts' target ID."`
	Name           string                `json:"name" doc:"Its name in the project, a DNS label." example:"nightly"`
	Description    string                `json:"description" doc:"What it does, for people: Markdown."`
	Playbook       JobPlaybook           `json:"playbook" doc:"The playbook that each run copies when it's created."`
	ServerIDs      []string              `json:"server_ids" nullable:"false" doc:"The servers that each run targets; empty for every server of the project as it is at each run."`
	Mode           string                `json:"mode" enum:"run,check" doc:"run, or check for a dry run, with --check --diff."`
	ExtraVarKeys   []string              `json:"extra_var_keys" nullable:"false" doc:"The top-level keys of the extra vars, sorted." example:"[\"retain_days\"]"`
	TimeoutSeconds *int64                `json:"timeout_seconds" doc:"Each run's timeout, in seconds; null for MYLAB_RUN_MAX_DURATION at each run." example:"1800"`
	Schedule       string                `json:"schedule" doc:"Its cron expression." example:"0 2 * * *"`
	TimeZone       string                `json:"time_zone" doc:"The IANA time zone in which it runs." example:"Europe/Sarajevo"`
	Paused         bool                  `json:"paused" doc:"Whether it's paused: it fires no more until it's resumed."`
	PausedAt       *time.Time            `json:"paused_at" doc:"When it paused; null while it runs."`
	PausedBy       *string               `json:"paused_by" doc:"The ID of the user who paused it; null while it runs, and when the master did."`
	PausedReason   *string               `json:"paused_reason" enum:"user,permission_lost,token_ended" doc:"Why it's paused: a user paused it; its owner no longer holds jobs.manage, playbook_runs.execute or a built-in's extra permissions in the project (permission_lost); or the personal access token with which they set it up was revoked or expired (token_ended). Null while it runs. A resume by someone who holds them takes it over."`
	NextRunAt      *time.Time            `json:"next_run_at" doc:"When it fires next, in UTC; null while it's paused."`
	LastFire       api.Nullable[JobFire] `json:"last_fire" doc:"How it last fired; null before its first fire."`
	Owner          JobOwner              `json:"owner" doc:"On whose behalf its runs start, with their permissions as they are at each fire: who created it, or last changed or resumed it."`
	CreatedAt      time.Time             `json:"created_at" doc:"When it was created."`
	CreatedBy      string                `json:"created_by" doc:"The ID of the user who created it."`
	UpdatedAt      time.Time             `json:"updated_at" doc:"When it was last changed, or resumed."`
	UpdatedBy      string                `json:"updated_by" doc:"The ID of the user who last changed or resumed it."`
}

// JobDetail is a job as the API shows it alone.
type JobDetail struct {
	Job
	ExtraVars ExtraVars   `json:"extra_vars,omitempty" doc:"The extra vars, a JSON object: only for holders of jobs.manage, and left out for every other reader, who gets their keys alone."`
	NextRuns  []time.Time `json:"next_runs" nullable:"false" doc:"The next 5 times of its schedule, in UTC; empty while it's paused."`
}

// JobOf returns j as the API shows it in a list.
func JobOf(j jobs.Job) Job {
	out := Job{
		ID: j.ID, Name: j.Name, Description: j.Description,
		Playbook: JobPlaybook{
			Kind: j.Playbook.Kind, ID: nonZero(j.Playbook.ID), PlatformPlaybookID: nonZero(j.Playbook.PlatformID),
			BuiltinKey: nonZero(j.Playbook.BuiltinKey), Name: j.Playbook.Name, Version: nonZero(j.Playbook.Version),
			ContentHash: j.Playbook.ContentHash,
		},
		ServerIDs: nonNil(j.ServerIDs), Mode: string(j.Mode), ExtraVarKeys: nonNil(j.ExtraVarKeys),
		Schedule: j.Schedule, TimeZone: j.TimeZone, Paused: j.Paused(), PausedAt: timeOrNil(j.PausedAt),
		PausedBy: nonZero(j.PausedBy), PausedReason: nonZero(j.PausedReason), NextRunAt: timeOrNil(j.NextRunAt),
		Owner: JobOwner{ID: j.OwnerID, Email: j.OwnerEmail}, CreatedAt: j.CreatedAt.UTC(), CreatedBy: j.CreatedBy,
		UpdatedAt: j.UpdatedAt.UTC(), UpdatedBy: j.UpdatedBy,
	}
	if j.Timeout != 0 {
		out.TimeoutSeconds = new(int64(j.Timeout / time.Second))
	}
	if f := j.LastFire; f != nil {
		fire := JobFire{At: f.At.UTC(), Outcome: f.Outcome, RunID: nonZero(f.RunID)}
		if f.ErrorCode != "" {
			fire.Error = api.NullableOf(JobError{Code: f.ErrorCode, Message: f.ErrorMessage})
		}
		out.LastFire = api.NullableOf(fire)
	}
	return out
}

// JobDetailOf returns j as the API shows it alone.
func JobDetailOf(j jobs.Job) JobDetail {
	d := JobDetail{Job: JobOf(j), ExtraVars: ExtraVars(j.ExtraVars), NextRuns: make([]time.Time, len(j.NextRuns))}
	for i, t := range j.NextRuns {
		d.NextRuns[i] = t.UTC()
	}
	return d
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

// nonNil returns s, or [] for nil.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// jobBody is the body of a new job.
type jobBody struct {
	Name               string    `json:"name" maxLength:"63" doc:"Its name in the project: a DNS label, 1 to 63 lowercase letters, digits and hyphens (409 job_name_taken for one that another job has)." example:"nightly"`
	Description        string    `json:"description,omitempty" maxLength:"10000" doc:"What it does, for people: Markdown."`
	PlaybookID         string    `json:"playbook_id,omitempty" required:"false" doc:"The ID of the project's playbook to run. Give it, platform_playbook_id or builtin_key: exactly one, as a run's."`
	PlatformPlaybookID string    `json:"platform_playbook_id,omitempty" required:"false" doc:"The ID of the platform playbook to run, in place of playbook_id."`
	BuiltinKey         string    `json:"builtin_key,omitempty" required:"false" doc:"The key of the built-in playbook to run, in place of playbook_id: its extra_vars are its parameters." example:"swarm-cluster"`
	ServerIDs          []string  `json:"server_ids,omitempty" required:"false" maxItems:"1000" doc:"The IDs of the project's servers that each run targets. Without them, each run targets every server of the project as it is then, so servers added later are included."`
	Mode               string    `json:"mode,omitempty" required:"false" enum:"run,check" default:"run" doc:"run runs the playbook; check is a dry run, with --check --diff."`
	ExtraVars          ExtraVars `json:"extra_vars,omitempty" required:"false" doc:"Extra vars for each run, as a run's: a JSON object of up to 256 KiB, under the same rules (422 extra_var_reserved, 422 unsupported_variable_reference, and a built-in's 422 unknown_parameter). The master keeps them sealed, and shows their values only to holders of jobs.manage: a secret belongs in a secret variable, referenced as {{ mylab_vars.NAME }}."`
	TimeoutSeconds     int       `json:"timeout_seconds,omitempty" required:"false" minimum:"60" doc:"Each run's timeout, in seconds: from 60 to MYLAB_RUN_MAX_DURATION, which is the default at each run." example:"1800"`
	Schedule           string    `json:"schedule" maxLength:"200" doc:"A standard cron expression of 5 fields, minute, hour, day of the month, month and day of the week, such as 0 2 * * * for 02:00 every day, or @hourly, @daily, @weekly, @monthly or @yearly: no seconds field, no @every and no time zone of its own (422 schedule_invalid). It runs in time_zone, and never twice for one wall-clock time: a time that a clock change repeats comes once, the first time, and one that it skips comes once, right after the jump." example:"0 2 * * *"`
	TimeZone           string    `json:"time_zone,omitempty" required:"false" maxLength:"100" doc:"The IANA time zone in which the schedule runs, such as Europe/Sarajevo: UTC when it's left out (422 time_zone_invalid)." example:"Europe/Sarajevo"`
	Paused             bool      `json:"paused,omitempty" required:"false" doc:"Creates it paused, for the reason user: it fires once it's resumed."`
}

// jobPatch is a change of a job: each field that's given replaces the
// job's.
type jobPatch struct {
	Name               *string    `json:"name,omitempty" maxLength:"63" doc:"A new name in the project: a DNS label."`
	Description        *string    `json:"description,omitempty" maxLength:"10000" doc:"What it does, for people: Markdown."`
	PlaybookID         *string    `json:"playbook_id,omitempty" doc:"The ID of the project's playbook to run instead. One of playbook_id, platform_playbook_id and builtin_key replaces the playbook, whichever kind it was."`
	PlatformPlaybookID *string    `json:"platform_playbook_id,omitempty" doc:"The ID of the platform playbook to run instead."`
	BuiltinKey         *string    `json:"builtin_key,omitempty" doc:"The key of the built-in playbook to run instead."`
	ServerIDs          *[]string  `json:"server_ids,omitempty" maxItems:"1000" doc:"The servers that each run targets, which replace the job's: empty for every server of the project."`
	Mode               *string    `json:"mode,omitempty" enum:"run,check" doc:"run, or check for a dry run."`
	ExtraVars          *ExtraVars `json:"extra_vars,omitempty" doc:"The extra vars, which replace the job's: {} for none. Extra vars for each run, as a run's: a JSON object of up to 256 KiB, under the same rules (422 extra_var_reserved, 422 unsupported_variable_reference, and a built-in's 422 unknown_parameter). The master keeps them sealed, and shows their values only to holders of jobs.manage: a secret belongs in a secret variable, referenced as {{ mylab_vars.NAME }}."`
	TimeoutSeconds     *int       `json:"timeout_seconds,omitempty" minimum:"60" doc:"Each run's timeout, in seconds: from 60 to MYLAB_RUN_MAX_DURATION."`
	Schedule           *string    `json:"schedule,omitempty" maxLength:"200" doc:"A standard cron expression of 5 fields, minute, hour, day of the month, month and day of the week, such as 0 2 * * * for 02:00 every day, or @hourly, @daily, @weekly, @monthly or @yearly: no seconds field, no @every and no time zone of its own (422 schedule_invalid). It runs in time_zone, and never twice for one wall-clock time: a time that a clock change repeats comes once, the first time, and one that it skips comes once, right after the jump."`
	TimeZone           *string    `json:"time_zone,omitempty" maxLength:"100" doc:"The IANA time zone in which the schedule runs, such as Europe/Sarajevo: UTC when it's left out (422 time_zone_invalid)."`
	ApproveContentHash string     `json:"approve_content_hash,omitempty" pattern:"^[0-9a-f]{64}$" doc:"Approves the content of the job's playbook as it is now, by its SHA-256 in lower-case hex, which the playbook's content_hash gives: 409 playbook_changed when it isn't the content now, whose hash the problem's details give. Without it, the content that was approved stays, unless the change names another playbook, which it approves as it is. Approving needs playbooks.read for a project's playbook." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
}

// ResumeJobRequest is what a resume of a job may approve.
type ResumeJobRequest struct {
	ApproveContentHash string `json:"approve_content_hash,omitempty" pattern:"^[0-9a-f]{64}$" doc:"Approves the content of the job's playbook as it is now, by its SHA-256 in lower-case hex, which the playbook's content_hash gives: needed once the playbook changed since the job's owner approved it, and 409 playbook_changed when it isn't the content now, whose hash the problem's details give. Approving needs playbooks.read for a project's playbook." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
}

type resumeJobInput struct {
	ProjectID string            `path:"project_id" doc:"The project's ID."`
	JobID     string            `path:"job_id" doc:"The job's ID."`
	Body      *ResumeJobRequest `required:"false"`
}

type listJobsInput struct {
	ProjectID          string `path:"project_id" doc:"The project's ID."`
	PlaybookID         string `query:"playbook_id" doc:"Lists only the jobs of the project's playbook with the ID."`
	PlatformPlaybookID string `query:"platform_playbook_id" doc:"Lists only the jobs of the platform playbook with the ID."`
	BuiltinKey         string `query:"builtin_key" doc:"Lists only the jobs of the built-in playbook with the key."`
	Paused             string `query:"paused" enum:"true,false" doc:"true lists only the paused jobs, and false only those that run."`
	api.ListParams
}

type listJobsOutput struct {
	Body api.Page[Job]
}

type createJobInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      jobBody
}

type jobInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	JobID     string `path:"job_id" doc:"The job's ID."`
}

type updateJobInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	JobID     string `path:"job_id" doc:"The job's ID."`
	Body      jobPatch
}

type jobOutput struct {
	Body JobDetail
}

type runOutput struct {
	Status int
	Body   playbookrunsapi.PlaybookRunDetail
}

type previewInput struct {
	ProjectID string    `path:"project_id" doc:"The project's ID."`
	Schedule  string    `query:"schedule" required:"true" maxLength:"200" doc:"The cron expression: 5 fields, or @hourly, @daily, @weekly, @monthly or @yearly." example:"0 2 * * 1-5"`
	TimeZone  string    `query:"time_zone" maxLength:"100" doc:"The IANA time zone: UTC when it's left out." example:"Europe/Sarajevo"`
	After     time.Time `query:"after" doc:"The times after this RFC 3339 time, rather than after now: to check what the schedule does around a clock change." example:"2026-10-02T00:00:00Z"`
}

// Preview is a schedule's next times.
type Preview struct {
	Schedule string      `json:"schedule" doc:"The cron expression." example:"0 2 * * 1-5"`
	TimeZone string      `json:"time_zone" doc:"The time zone." example:"Europe/Sarajevo"`
	Times    []time.Time `json:"times" nullable:"false" doc:"The next 5 times, in UTC."`
}

type previewOutput struct {
	Body Preview
}

// RegisterJobs registers on a the operations of the projects' jobs, which s
// serves, or nil, for the OpenAPI document.
func RegisterJobs(a *api.API, s *jobs.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-jobs",
			Method:      http.MethodGet,
			Path:        JobsPath,
			Summary:     "List a project's jobs",
			Description: "Lists the project's jobs, in the order of their names, with their next time and how each last " +
				"fired, and their extra vars' keys alone." + about,
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JobsRead),
	}, func(ctx context.Context, in *listJobsInput) (*listJobsOutput, error) {
		after, err := in.AfterKey(jobs.ValidName)
		if err != nil {
			return nil, err
		}
		f := jobs.Filter{PlaybookID: in.PlaybookID, PlatformPlaybookID: in.PlatformPlaybookID, BuiltinKey: in.BuiltinKey}
		if in.Paused != "" {
			f.Paused = new(in.Paused == "true")
		}
		list, err := s.List(ctx, in.ProjectID, f, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Job, len(list))
		for i, j := range list {
			items[i] = JobOf(j)
		}
		return &listJobsOutput{Body: api.NewPage(items, in.Limit, func(j Job) string { return j.Name })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "create-job",
			Method:        http.MethodPost,
			Path:          JobsPath,
			Summary:       "Create a job",
			DefaultStatus: http.StatusCreated,
			Description: "Creates a job of the project: a playbook on a schedule. Its body is a run's, as POST " +
				"…/playbook-runs takes it, and it needs playbook_runs.execute too, and a built-in's extra permissions " +
				"(403). The start's checks run on it at once, with their own errors, so that a broken job fails now: " +
				"the playbook (404 playbook_not_found, 422 playbook_invalid), a built-in's cluster type, the servers " +
				"(422 no_servers, 422 unknown_servers), the inputs (422 extra_var_reserved, 422 validation_failed) and " +
				"the variables that it references (422 variables_missing); not the runner, a run in progress or a " +
				"pending host key, which are about the moment of a run. You become its owner, with the personal access " +
				"token you use, if any, and approve its playbook as it is now, which you must be able to read: " +
				"playbooks.read, for a project's playbook (403). A project has 50 jobs at most (409 job_limit_reached). " +
				"Recorded in the audit log as job.created, without the extra vars' values." + about,
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.JobsManage),
	}, func(ctx context.Context, in *createJobInput) (*jobOutput, error) {
		b := in.Body
		j, err := s.Create(ctx, in.ProjectID, jobs.NewJob{
			Name: b.Name, Description: b.Description, PlaybookID: b.PlaybookID, PlatformPlaybookID: b.PlatformPlaybookID,
			BuiltinKey: b.BuiltinKey, ServerIDs: b.ServerIDs, Mode: runner.Mode(b.Mode), ExtraVars: b.ExtraVars,
			Timeout: time.Duration(b.TimeoutSeconds) * time.Second, Schedule: b.Schedule, TimeZone: b.TimeZone,
			Paused: b.Paused,
		})
		if err != nil {
			return nil, err
		}
		return &jobOutput{Body: JobDetailOf(j)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "preview-job-schedule",
			Method:      http.MethodGet,
			Path:        PreviewPath,
			Summary:     "Preview a job's schedule",
			Description: "Returns the next 5 times of a schedule, in a time zone, as a job would fire, after now or " +
				"after the time after: 422 schedule_invalid or time_zone_invalid when it couldn't be a job's. The web " +
				"UI's form uses it.",
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JobsRead),
	}, func(ctx context.Context, in *previewInput) (*previewOutput, error) {
		times, err := s.Preview(ctx, in.ProjectID, in.Schedule, in.TimeZone, in.After)
		if err != nil {
			return nil, err
		}
		zone := in.TimeZone
		if zone == "" {
			zone = jobs.DefaultTimeZone
		}
		for i := range times {
			times[i] = times[i].UTC()
		}
		return &previewOutput{Body: Preview{Schedule: in.Schedule, TimeZone: zone, Times: times}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-job",
			Method:      http.MethodGet,
			Path:        JobPath,
			Summary:     "Get a job",
			Description: "Returns the project's job, with the next 5 times of its schedule, and its extra vars' values " +
				"for holders of jobs.manage alone: a 404 job_not_found for one that the project doesn't have." + about,
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JobsRead),
	}, func(ctx context.Context, in *jobInput) (*jobOutput, error) {
		j, err := s.Get(ctx, in.ProjectID, in.JobID)
		if err != nil {
			return nil, err
		}
		return &jobOutput{Body: JobDetailOf(j)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-job",
			Method:      http.MethodPatch,
			Path:        JobPath,
			Summary:     "Change a job",
			Description: "Changes the project's job: each field that's given replaces the job's, under the rules of a " +
				"new job's, and the start's checks run on its whole new body, as a creation's do, with playbook_runs." +
				"execute and a built-in's extra permissions too. You take it over: its runs start as you from then on, " +
				"with the personal access token you use, if any. The content of its playbook that was approved stays " +
				"approved, unless the change names another playbook, which you approve as it is, or approves the " +
				"content now with approve_content_hash (409 playbook_changed when it isn't the content now). A paused " +
				"job stays paused; one that runs fires next at its schedule's next time from now. Its job_not_started " +
				"resolves. A change of a job that someone changed meanwhile is a 409 job_changed. Recorded in the " +
				"audit log as job.updated, with the fields that changed." + about,
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.JobsManage),
	}, func(ctx context.Context, in *updateJobInput) (*jobOutput, error) {
		b := in.Body
		u := jobs.Update{
			Name: b.Name, Description: b.Description, PlaybookID: b.PlaybookID, PlatformPlaybookID: b.PlatformPlaybookID,
			BuiltinKey: b.BuiltinKey, ServerIDs: b.ServerIDs, Schedule: b.Schedule, TimeZone: b.TimeZone,
			ApproveContentHash: b.ApproveContentHash,
		}
		if b.Mode != nil {
			u.Mode = new(runner.Mode(*b.Mode))
		}
		if b.ExtraVars != nil {
			u.ExtraVars = new([]byte(*b.ExtraVars))
		}
		if b.TimeoutSeconds != nil {
			u.Timeout = new(time.Duration(*b.TimeoutSeconds) * time.Second)
		}
		j, err := s.Update(ctx, in.ProjectID, in.JobID, u)
		if err != nil {
			return nil, err
		}
		return &jobOutput{Body: JobDetailOf(j)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-job",
			Method:      http.MethodDelete,
			Path:        JobPath,
			Summary:     "Delete a job",
			Description: "Deletes the project's job. Its runs stay, as runs of no job: their job is null. Its " +
				"job_not_started resolves. Recorded in the audit log as job.deleted.",
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JobsManage),
	}, func(ctx context.Context, in *jobInput) (*struct{}, error) {
		return nil, s.Delete(ctx, in.ProjectID, in.JobID)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "pause-job",
			Method:      http.MethodPost,
			Path:        PausePath,
			Summary:     "Pause a job",
			Description: "Pauses the project's job, for the reason user: it fires no more until it's resumed, and its " +
				"next_run_at is null. A job that the master paused gets the reason user too. Anyone with jobs.manage " +
				"may pause a job, which doesn't take it over. Its job_not_started resolves. Recorded in the audit log " +
				"as job.paused.",
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.JobsManage),
	}, func(ctx context.Context, in *jobInput) (*jobOutput, error) {
		j, err := s.Pause(ctx, in.ProjectID, in.JobID)
		if err != nil {
			return nil, err
		}
		return &jobOutput{Body: JobDetailOf(j)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "resume-job",
			Method:      http.MethodPost,
			Path:        ResumePath,
			Summary:     "Resume a job",
			Description: "Resumes the project's job: it fires next at its schedule's next time from now, and the times " +
				"that passed while it was paused are skipped. It needs playbook_runs.execute too, and a built-in's " +
				"extra permissions, and the start's checks run on its body as a change's do. You take it over: its " +
				"runs start as you from then on, with the personal access token you use, if any. A job whose playbook " +
				"changed since its owner approved it, paused or not, resumes only once you approve the content as it " +
				"is now, by its SHA-256, approve_content_hash, after you review the change: without it, or when it " +
				"isn't the content now, a 409 playbook_changed, whose details give the hash now. Approving needs " +
				"playbooks.read for a project's playbook. A job that isn't paused, whose playbook changed, runs again " +
				"once it's approved, at its next time. Its job_not_started resolves. A job that someone changed " +
				"meanwhile is a 409 job_changed. Recorded in the audit log as job.resumed, with the approved content's " +
				"hash.",
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.JobsManage),
	}, func(ctx context.Context, in *resumeJobInput) (*jobOutput, error) {
		approve := ""
		if in.Body != nil {
			approve = in.Body.ApproveContentHash
		}
		j, err := s.Resume(ctx, in.ProjectID, in.JobID, approve)
		if err != nil {
			return nil, err
		}
		return &jobOutput{Body: JobDetailOf(j)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "run-job",
			Method:        http.MethodPost,
			Path:          RunPath,
			Summary:       "Run a job now",
			DefaultStatus: http.StatusAccepted,
			Description: "Starts a run of the project's job now, as you, not its owner: the run that POST " +
				"…/playbook-runs would start with the job's body, and its answer, 202 with the run, queued, or the " +
				"start's errors, such as 409 run_in_progress while a run of the same playbook is in flight. It runs " +
				"the playbook as it is now, which you approve by running it. The run is the job's: GET …/playbook-runs?job_id= lists it. It doesn't move the job's next time, and works " +
				"while the job is paused. A built-in needs its extra permissions too. Recorded in the audit log as " +
				"job.run_requested, and playbook_run.started.",
			Tags:   []string{tag},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
		},
		Permission: string(rbac.PlaybookRunsExecute),
		Idempotent: true,
	}, func(ctx context.Context, in *jobInput) (*runOutput, error) {
		r, err := s.RunNow(ctx, in.ProjectID, in.JobID)
		if err != nil {
			return nil, err
		}
		return &runOutput{Status: http.StatusAccepted, Body: playbookrunsapi.PlaybookRunDetailOf(r)}, nil
	})
}
