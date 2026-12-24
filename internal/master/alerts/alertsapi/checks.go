package alertsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/alerts"
	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/rbac"
)

// The paths of a project's custom checks (ALR-04), and of a check's run
// now (UI-43).
const (
	ChecksPath   = api.ProjectPath + "/alert-checks"
	CheckPath    = ChecksPath + "/{check_id}"
	CheckRunPath = CheckPath + "/run"
)

// AlertCheck is a project's custom check, as the API shows it.
type AlertCheck struct {
	ID              string     `json:"id" doc:"The check's ID: its alerts' target ID."`
	ProjectID       string     `json:"project_id" doc:"Its project's ID."`
	Name            string     `json:"name" doc:"Its name in the project: its alerts' target name."`
	Description     string     `json:"description" doc:"What it checks, for people."`
	Kind            string     `json:"kind" enum:"url,command" doc:"url: the master sends a request, and expects a status; command: a command runs on the project's servers over SSH, and must exit 0 on each."`
	Method          *string    `json:"method" doc:"A URL check's method, GET, HEAD or POST; null for a command check."`
	URL             *string    `json:"url" doc:"A URL check's URL; null for a command check."`
	ExpectedStatus  *int       `json:"expected_status" doc:"The status that a URL check expects: no redirect is followed, so a 3xx can be expected; null for a command check."`
	Command         *string    `json:"command" doc:"A command check's shell command, with its ${NAME} references; null for a URL check."`
	ServerIDs       []string   `json:"server_ids" nullable:"true" doc:"A command check's servers, or empty with all; null for a URL check."`
	All             *bool      `json:"all" doc:"Whether a command check runs on every server of the project, as it is when it runs; null for a URL check."`
	NoRoot          *bool      `json:"no_root" doc:"Whether a command check's command runs as the SSH user rather than as root; null for a URL check."`
	TimeoutSeconds  int        `json:"timeout_seconds" doc:"How long a run may take: a request, or the command on each server."`
	IntervalSeconds int        `json:"interval_seconds" doc:"How often it runs."`
	ForSeconds      int        `json:"for_seconds" doc:"How long it must fail before its custom_check alert fires, before MYLAB_ALERTS_DURATION_SCALE: 0 fires at once."`
	Severity        string     `json:"severity" enum:"warning,critical" doc:"Its alert's severity."`
	NextRunAt       time.Time  `json:"next_run_at" doc:"When it runs next: at once when it's created."`
	LastRunAt       *time.Time `json:"last_run_at" doc:"When it last ran, or null before its first run."`
	LastOK          *bool      `json:"last_ok" doc:"Whether its last run passed, or null before its first run."`
	LastSummary     *string    `json:"last_summary" doc:"What its last run said, such as Check seaweedfs: HTTP 503, expected 200, or a command's last line of output, masked; null before its first run."`
	CreatedBy       string     `json:"created_by" doc:"The ID of the user who created it."`
	CreatedAt       time.Time  `json:"created_at" doc:"When it was created."`
	SkippedAt       *time.Time `json:"skipped_at" doc:"When it was last skipped instead of run, or null: the personal access token with which it was created or last changed is revoked or expired, so it runs no more until a change with a session or another active token takes it over."`
	SkippedReason   *string    `json:"skipped_reason" doc:"Why it was last skipped, or null while it runs."`
}

// CheckOf returns c as the API shows it.
func CheckOf(c alerts.Check) AlertCheck {
	out := AlertCheck{
		ID: c.ID, ProjectID: c.ProjectID, Name: c.Name, Description: c.Description, Kind: c.Kind,
		TimeoutSeconds: int(c.Timeout / time.Second), IntervalSeconds: int(c.Interval / time.Second),
		ForSeconds: int(c.For / time.Second), Severity: string(c.Severity), NextRunAt: c.NextRunAt,
		LastRunAt: optionalTime(c.LastRunAt), LastOK: c.LastOK, LastSummary: optionalString(c.LastSummary),
		CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt, SkippedAt: optionalTime(c.SkippedAt),
		SkippedReason: optionalString(c.SkippedReason),
	}
	if c.Kind == alerts.CheckURL {
		out.Method, out.URL, out.ExpectedStatus = &c.Method, &c.URL, &c.ExpectedStatus
	} else {
		ids := c.ServerIDs
		if ids == nil {
			ids = []string{}
		}
		out.Command, out.ServerIDs, out.All, out.NoRoot = &c.Command, ids, &c.AllServers, &c.NoRoot
	}
	return out
}

type checkBody struct {
	Name            string   `json:"name" maxLength:"63" doc:"Its name in the project: a DNS label, 1 to 63 lowercase letters, digits and hyphens."`
	Description     string   `json:"description,omitempty" maxLength:"1000" doc:"What it checks, for people."`
	Kind            string   `json:"kind" enum:"url,command" doc:"url or command."`
	Method          string   `json:"method,omitempty" enum:"GET,HEAD,POST" doc:"A URL check's method: GET by default."`
	URL             string   `json:"url,omitempty" maxLength:"2048" doc:"A URL check's http:// or https:// URL. The master connects to no loopback, link-local, multicast or unspecified address, none of 0.0.0.0/8, and no cloud's metadata service, and follows no redirect; private addresses are allowed. It's shown to the project's members, and in the audit log: put no token in it."`
	ExpectedStatus  int      `json:"expected_status,omitempty" minimum:"100" maximum:"599" doc:"The status that a URL check expects: 200 by default."`
	Command         string   `json:"command,omitempty" maxLength:"16384" doc:"A command check's shell command, which must exit 0 on each of its servers, run as RUN-07's commands are: as root unless no_root, with the project's variables that it references as ${NAME}, its output masked. The project's server_exec setting applies."`
	ServerIDs       []string `json:"server_ids,omitempty" maxItems:"1000" doc:"A command check's servers, by ID: these, or all."`
	All             bool     `json:"all,omitempty" doc:"A command check runs on every server of the project, as it is when it runs."`
	NoRoot          bool     `json:"no_root,omitempty" doc:"A command check's command runs as the SSH user, rather than as root."`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty" minimum:"1" maximum:"3600" doc:"How long a run may take, up to the interval and an hour: 10 by default."`
	IntervalSeconds int      `json:"interval_seconds,omitempty" minimum:"30" maximum:"86400" doc:"How often it runs, at least every 30 s: 60 by default."`
	ForSeconds      int      `json:"for_seconds,omitempty" minimum:"0" maximum:"86400" doc:"How long it must fail before its alert fires: 0, the default, fires at once."`
	Severity        string   `json:"severity,omitempty" enum:"warning,critical" doc:"Its alert's severity: warning by default."`
}

type createCheckInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      checkBody
}

type checkOutput struct {
	Body AlertCheck
}

type listChecksInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listChecksOutput struct {
	Body api.Page[AlertCheck]
}

type checkIDInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	CheckID   string `path:"check_id" doc:"The check's ID."`
}

// checkPatch is a change of a check: each field that's given replaces the
// check's, and its kind doesn't change.
type checkPatch struct {
	Name            *string   `json:"name,omitempty" maxLength:"63" doc:"A new name in the project: a DNS label."`
	Description     *string   `json:"description,omitempty" maxLength:"1000" doc:"What it checks, for people."`
	Method          *string   `json:"method,omitempty" enum:"GET,HEAD,POST" doc:"A URL check's method."`
	URL             *string   `json:"url,omitempty" maxLength:"2048" doc:"A URL check's http:// or https:// URL, under the same rules as a new check's."`
	ExpectedStatus  *int      `json:"expected_status,omitempty" minimum:"100" maximum:"599" doc:"The status that a URL check expects."`
	Command         *string   `json:"command,omitempty" maxLength:"16384" doc:"A command check's shell command."`
	ServerIDs       *[]string `json:"server_ids,omitempty" maxItems:"1000" doc:"A command check's servers, by ID, which replace its servers, and turn all off."`
	All             *bool     `json:"all,omitempty" doc:"true runs a command check on every server of the project, and clears its servers; false needs server_ids."`
	NoRoot          *bool     `json:"no_root,omitempty" doc:"Whether a command check's command runs as the SSH user, rather than as root."`
	TimeoutSeconds  *int      `json:"timeout_seconds,omitempty" minimum:"1" maximum:"3600" doc:"How long a run may take, up to the interval and an hour."`
	IntervalSeconds *int      `json:"interval_seconds,omitempty" minimum:"30" maximum:"86400" doc:"How often it runs, at least every 30 s."`
	ForSeconds      *int      `json:"for_seconds,omitempty" minimum:"0" maximum:"86400" doc:"How long it must fail before its alert fires: 0 fires at once."`
	Severity        *string   `json:"severity,omitempty" enum:"warning,critical" doc:"Its alert's severity."`
}

type updateCheckInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	CheckID   string `path:"check_id" doc:"The check's ID."`
	Body      checkPatch
}

type runCheckInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	CheckID   string `path:"check_id" doc:"The check's ID."`
}

type runCheckOutput struct {
	Status int
	Body   AlertCheck
}

// seconds returns n seconds as a duration, or nil for nil.
func seconds(n *int) *time.Duration {
	if n == nil {
		return nil
	}
	d := time.Duration(*n) * time.Second
	return &d
}

// RegisterChecks registers on a the operations of the projects' custom
// checks, which s serves, or nil, for the OpenAPI document.
func RegisterChecks(a *api.API, s *alerts.Service) {
	const about = " A check runs at once, then every interval; one that fails fires custom_check, with the check as " +
		"its target, and the check's own duration and severity, until it passes again."
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-alert-checks",
			Method:      http.MethodGet,
			Path:        ChecksPath,
			Summary:     "List a project's custom checks",
			Description: "Lists the project's custom checks, in the order of their names, with how each one's last run " +
				"went." + about,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.AlertsRead),
	}, func(ctx context.Context, in *listChecksInput) (*listChecksOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListChecks(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]AlertCheck, len(list))
		for i, c := range list {
			items[i] = CheckOf(c)
		}
		return &listChecksOutput{Body: api.NewPage(items, in.Limit, func(c AlertCheck) string { return c.Name })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "create-alert-check",
			Method:        http.MethodPost,
			Path:          ChecksPath,
			Summary:       "Create a custom check",
			DefaultStatus: http.StatusCreated,
			Description: "Creates a check of the project: a URL that the master requests, expecting a status, or a " +
				"command that runs on the project's servers over SSH, as a command of POST …/server-execs does, " +
				"expecting exit 0 on each, 10 servers at once. A command check needs servers.exec too, since its " +
				"command runs as root unless no_root, and the project's server_exec setting must allow it (409 " +
				"server_exec_disabled); its servers must be the project's (404 server_not_found), and the variables " +
				"that it references must exist (422 variables_missing). The master runs 8 checks at once: an " +
				"overdue one waits its turn. A project has 50 checks at most (409 alert_check_limit_reached), " +
				"each with a name of its own (409 alert_check_name_taken). Recorded in the audit log as " +
				"alert_check.created." + about,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.AlertsChecksManage),
	}, func(ctx context.Context, in *createCheckInput) (*checkOutput, error) {
		b := in.Body
		c, err := s.CreateCheck(ctx, in.ProjectID, alerts.NewCheck{
			Name: b.Name, Description: b.Description, Kind: b.Kind, Method: b.Method, URL: b.URL,
			ExpectedStatus: b.ExpectedStatus, Command: b.Command, ServerIDs: b.ServerIDs, AllServers: b.All,
			NoRoot: b.NoRoot, Timeout: time.Duration(b.TimeoutSeconds) * time.Second,
			Interval: time.Duration(b.IntervalSeconds) * time.Second, For: time.Duration(b.ForSeconds) * time.Second,
			Severity: alerts.Severity(b.Severity),
		})
		if err != nil {
			return nil, err
		}
		return &checkOutput{Body: CheckOf(c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-alert-check",
			Method:      http.MethodGet,
			Path:        CheckPath,
			Summary:     "Get a custom check",
			Description: "Returns the project's check, with how its last run went: a 404 alert_check_not_found for one " +
				"that the project doesn't have." + about,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.AlertsRead),
	}, func(ctx context.Context, in *checkIDInput) (*checkOutput, error) {
		c, err := s.GetCheck(ctx, in.ProjectID, in.CheckID)
		if err != nil {
			return nil, err
		}
		return &checkOutput{Body: CheckOf(c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-alert-check",
			Method:      http.MethodPatch,
			Path:        CheckPath,
			Summary:     "Change a custom check",
			Description: "Changes the project's check (UI-43): each field that's given replaces the check's, under the " +
				"rules of a new check's, and its kind doesn't change: a URL check's fields on a command check, or a " +
				"command check's on a URL check, are a 422. server_ids replace a command check's servers and turn all " +
				"off; all true clears them. A command check's change needs servers.exec too, and is checked as a new " +
				"one is (409 server_exec_disabled, 404 server_not_found, 422 variables_missing); a name that another " +
				"check has is a 409 alert_check_name_taken. The check runs at once, then every interval: its alert, " +
				"if one fires, follows that run. Recorded in the audit log as alert_check.updated, with the fields " +
				"that changed." + about,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.AlertsChecksManage),
	}, func(ctx context.Context, in *updateCheckInput) (*checkOutput, error) {
		b := in.Body
		u := alerts.CheckUpdate{
			Name: b.Name, Description: b.Description, Method: b.Method, URL: b.URL, Command: b.Command,
			ExpectedStatus: b.ExpectedStatus, ServerIDs: b.ServerIDs, AllServers: b.All, NoRoot: b.NoRoot,
			Timeout: seconds(b.TimeoutSeconds), Interval: seconds(b.IntervalSeconds), For: seconds(b.ForSeconds),
		}
		if b.Severity != nil {
			u.Severity = new(alerts.Severity(*b.Severity))
		}
		c, err := s.UpdateCheck(ctx, in.ProjectID, in.CheckID, u)
		if err != nil {
			return nil, err
		}
		return &checkOutput{Body: CheckOf(c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "run-alert-check",
			Method:        http.MethodPost,
			Path:          CheckRunPath,
			Summary:       "Run a custom check now",
			DefaultStatus: http.StatusAccepted,
			Description: "Makes the project's check run now (UI-43), rather than at its next interval, as it runs " +
				"every interval, with the same outcome; its interval then starts again. It answers 202 with the " +
				"check, whose next_run_at is now, and whose last run is still the previous one: last_run_at at or " +
				"after next_run_at is this run's. A check that runs already runs again once it ends. Recorded in the " +
				"audit log as alert_check.run_requested.",
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.AlertsChecksManage),
	}, func(ctx context.Context, in *runCheckInput) (*runCheckOutput, error) {
		c, err := s.RunCheck(ctx, in.ProjectID, in.CheckID)
		if err != nil {
			return nil, err
		}
		return &runCheckOutput{Status: http.StatusAccepted, Body: CheckOf(c)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-alert-check",
			Method:      http.MethodDelete,
			Path:        CheckPath,
			Summary:     "Delete a custom check",
			Description: "Deletes the project's check, and resolves its alerts: nothing checks them any more. " +
				"Recorded in the audit log as alert_check.deleted.",
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.AlertsChecksManage),
	}, func(ctx context.Context, in *checkIDInput) (*struct{}, error) {
		return nil, s.DeleteCheck(ctx, in.ProjectID, in.CheckID)
	})
}
