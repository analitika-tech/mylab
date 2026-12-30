package alertsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/api"
)

// The paths of the caller's own silences and view (ALR-02).
const (
	MySilencesPath = api.BasePath + "/me/alert-silences"
	MySilencePath  = MySilencesPath + "/{silence_id}"
	MyViewPath     = api.BasePath + "/me/alert-view"
)

// AlertSilence is a silence as the API shows it.
type AlertSilence struct {
	ID           string     `json:"id" doc:"The silence's ID."`
	Rule         *string    `json:"rule" doc:"The rule of the alerts that it silences, or null for any."`
	ProjectID    *string    `json:"project_id" doc:"The project of the alerts that it silences, or null for any."`
	TargetType   *string    `json:"target_type" doc:"The type of the targets of the alerts that it silences, or null for any."`
	TargetID     *string    `json:"target_id" doc:"The target of the alerts that it silences, by its ID, or null for any."`
	Severity     *string    `json:"severity" doc:"The severity of the alerts that it silences, or null for any."`
	ExpiresAt    *time.Time `json:"expires_at" doc:"When it ends; null for always, or until the alert of until_alert_id resolves."`
	UntilAlertID *string    `json:"until_alert_id" doc:"The alert until whose resolution it lasts, or null."`
	Comment      string     `json:"comment" doc:"Why, for you."`
	CreatedAt    time.Time  `json:"created_at" doc:"When it was created."`
	UpdatedAt    time.Time  `json:"updated_at" doc:"When it last changed."`
}

// SilenceOf returns s as the API shows it.
func SilenceOf(s alerts.Silence) AlertSilence {
	return AlertSilence{
		ID: s.ID, Rule: optionalString(s.Rule), ProjectID: optionalString(s.ProjectID),
		TargetType: optionalString(s.TargetType), TargetID: optionalString(s.TargetID),
		Severity: optionalString(string(s.Severity)), ExpiresAt: optionalTime(s.ExpiresAt),
		UntilAlertID: optionalString(s.UntilAlertID), Comment: s.Comment, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type silenceBody struct {
	Rule          string     `json:"rule,omitempty" enum:"worker_disconnected,node_down,cluster_unavailable,service_down,host_key_changed,disk,memory,cpu,volume_missing,container_restarting,run_failed,job_not_started,deployment_failed,custom_check,reminder_due" doc:"Silences the alerts of the rule."`
	ProjectID     string     `json:"project_id,omitempty" maxLength:"100" doc:"Silences the alerts of the project, whose alerts you may read."`
	TargetType    string     `json:"target_type,omitempty" enum:"server,node,cluster,service,workload,worker,playbook_run,deployment,check,note,job" doc:"Silences the alerts about the targets of the type."`
	TargetID      string     `json:"target_id,omitempty" maxLength:"512" doc:"Silences the alerts about the target with the ID."`
	Severity      string     `json:"severity,omitempty" enum:"warning,critical" doc:"Silences the alerts of the severity."`
	AlertID       string     `json:"alert_id,omitempty" maxLength:"100" doc:"Silences this alert, an alert that you may read: its rule, project and target become the matchers, so that none of rule, project_id, target_type, target_id and severity may be given with it."`
	ExpiresAt     *time.Time `json:"expires_at,omitempty" doc:"When it ends, a time to come. Without it, and without until_resolved, it lasts always."`
	UntilResolved bool       `json:"until_resolved,omitempty" doc:"It lasts until the alert of alert_id resolves, and then ends, without expires_at."`
	Comment       string     `json:"comment,omitempty" maxLength:"1000" doc:"Why, for you."`
}

type createSilenceInput struct {
	Body silenceBody
}

type silenceOutput struct {
	Body AlertSilence
}

type listSilencesInput struct {
	api.ListParams
}

type listSilencesOutput struct {
	Body api.Page[AlertSilence]
}

type silenceIDInput struct {
	SilenceID string `path:"silence_id" doc:"The silence's ID."`
}

type updateSilenceInput struct {
	SilenceID string `path:"silence_id" doc:"The silence's ID."`
	Body      struct {
		Comment   *string    `json:"comment,omitempty" maxLength:"1000" doc:"A new comment."`
		ExpiresAt *time.Time `json:"expires_at,omitempty" doc:"A new expiry, a time to come, which ends a silence until an alert resolves too."`
		Always    bool       `json:"always,omitempty" doc:"No expiry: it lasts always, which ends a silence until an alert resolves too."`
	}
}

// AlertView is a user's saved filters of the alerts, which the alerts page
// restores (ALR-02, UI-40, UI-45).
type AlertView struct {
	Severity   *string    `json:"severity" doc:"The severity filter, or null."`
	ProjectID  *string    `json:"project_id" doc:"The project filter, or null."`
	Rule       *string    `json:"rule" doc:"The rule filter, or null."`
	TargetType *string    `json:"target_type" doc:"The target type filter, or null."`
	TargetID   *string    `json:"target_id" doc:"The target filter, or null."`
	State      *string    `json:"state" doc:"The state filter, or null."`
	Silenced   *string    `json:"silenced" doc:"Whether silenced alerts show: hide, only or show, or null."`
	UpdatedAt  *time.Time `json:"updated_at" doc:"When the filters were last saved, or null when they never were."`
}

type viewBody struct {
	Severity   string `json:"severity,omitempty" enum:"warning,critical" doc:"The severity filter."`
	ProjectID  string `json:"project_id,omitempty" maxLength:"100" doc:"The project filter."`
	Rule       string `json:"rule,omitempty" enum:"worker_disconnected,node_down,cluster_unavailable,service_down,host_key_changed,disk,memory,cpu,volume_missing,container_restarting,run_failed,job_not_started,deployment_failed,custom_check,reminder_due" doc:"The rule filter."`
	TargetType string `json:"target_type,omitempty" enum:"server,node,cluster,service,workload,worker,playbook_run,deployment,check,note,job" doc:"The target type filter."`
	TargetID   string `json:"target_id,omitempty" maxLength:"512" doc:"The target filter."`
	State      string `json:"state,omitempty" enum:"pending,firing,resolved" doc:"The state filter."`
	Silenced   string `json:"silenced,omitempty" enum:"hide,only,show" doc:"Whether silenced alerts show."`
}

type setViewInput struct {
	Body viewBody
}

type viewOutput struct {
	Body AlertView
}

// viewOf returns a view as the API shows it.
func viewOf(v alerts.View, at time.Time) AlertView {
	get := func(name string) *string { return optionalString(v[name]) }
	return AlertView{Severity: get("severity"), ProjectID: get("project_id"), Rule: get("rule"),
		TargetType: get("target_type"), TargetID: get("target_id"), State: get("state"), Silenced: get("silenced"),
		UpdatedAt: optionalTime(at)}
}

// RegisterSilences registers on a the operations of the caller's own
// silences and saved view, which s serves, or nil, for the OpenAPI
// document.
func RegisterSilences(a *api.API, s *alerts.Service) {
	const own = " Silences are your own: they hide alerts for you alone, change nothing for anyone else, need no " +
		"permission, aren't audited, and go with your account."
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-my-alert-silences",
			Method:      http.MethodGet,
			Path:        MySilencesPath,
			Summary:     "List my alert silences",
			Description: "Lists your silences that haven't ended, in the order of their IDs: an expired one is gone." + own,
			Tags:        []string{"Alerts"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *listSilencesInput) (*listSilencesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListSilences(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]AlertSilence, len(list))
		for i, sil := range list {
			items[i] = SilenceOf(sil)
		}
		return &listSilencesOutput{Body: api.NewPage(items, in.Limit, func(sil AlertSilence) string { return sil.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "create-my-alert-silence",
			Method:        http.MethodPost,
			Path:          MySilencesPath,
			Summary:       "Silence alerts for me",
			DefaultStatus: http.StatusCreated,
			Description: "Creates a silence of yours, which silences the alerts that match each of its matchers that's " +
				"given, at least one, or the alert of alert_id: its rule on its target. It ends at expires_at, never, " +
				"or with until_resolved when the alert resolves; an alert that it no longer matches comes back to " +
				"you, if it still fires. A project or an alert that you may not read is a 404, and an alert that has " +
				"resolved a 409 alert_resolved with until_resolved. You may have 1000 silences." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *createSilenceInput) (*silenceOutput, error) {
		b := in.Body
		ns := alerts.NewSilence{
			Matchers: alerts.Matchers{Rule: b.Rule, ProjectID: b.ProjectID, TargetType: b.TargetType, TargetID: b.TargetID,
				Severity: alerts.Severity(b.Severity)},
			AlertID: b.AlertID, UntilResolved: b.UntilResolved, Comment: b.Comment,
		}
		if b.ExpiresAt != nil {
			ns.ExpiresAt = *b.ExpiresAt
		}
		sil, err := s.CreateSilence(ctx, ns)
		if err != nil {
			return nil, err
		}
		return &silenceOutput{Body: SilenceOf(sil)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-my-alert-silence",
			Method:      http.MethodGet,
			Path:        MySilencePath,
			Summary:     "Get one of my alert silences",
			Description: "Returns your silence. Another user's is a 404 alert_silence_not_found, as one that doesn't " +
				"exist, or ended." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *silenceIDInput) (*silenceOutput, error) {
		sil, err := s.GetSilence(ctx, in.SilenceID)
		if err != nil {
			return nil, err
		}
		return &silenceOutput{Body: SilenceOf(sil)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-my-alert-silence",
			Method:      http.MethodPatch,
			Path:        MySilencePath,
			Summary:     "Change one of my alert silences",
			Description: "Changes your silence's comment, and its expiry: a new one, expires_at, or none, always. " +
				"Either makes a silence until an alert resolves a silence until then. Another user's is a 404 " +
				"alert_silence_not_found." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *updateSilenceInput) (*silenceOutput, error) {
		upd := alerts.SilenceUpdate{Comment: in.Body.Comment, Always: in.Body.Always}
		if in.Body.ExpiresAt != nil {
			upd.ExpiresAt = *in.Body.ExpiresAt
		}
		sil, err := s.UpdateSilence(ctx, in.SilenceID, upd)
		if err != nil {
			return nil, err
		}
		return &silenceOutput{Body: SilenceOf(sil)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-my-alert-silence",
			Method:      http.MethodDelete,
			Path:        MySilencePath,
			Summary:     "End one of my alert silences",
			Description: "Deletes your silence: the alerts that it silenced come back to you. Another user's is a " +
				"404 alert_silence_not_found." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *silenceIDInput) (*struct{}, error) {
		return nil, s.DeleteSilence(ctx, in.SilenceID)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-my-alert-view",
			Method:      http.MethodGet,
			Path:        MyViewPath,
			Summary:     "Get my saved alert filters",
			Description: "Returns the filters of the alerts that you saved, which the web UI's Alerts page restores: each " +
				"null when it isn't set, and updated_at null when you never saved any. They're your own, and go with " +
				"your account.",
			Tags: []string{"Alerts"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, _ *struct{}) (*viewOutput, error) {
		v, at, err := s.GetView(ctx)
		if err != nil {
			return nil, err
		}
		return &viewOutput{Body: viewOf(v, at)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "set-my-alert-view",
			Method:      http.MethodPut,
			Path:        MyViewPath,
			Summary:     "Save my alert filters",
			Description: "Saves the filters of the alerts, replacing those that you saved before: a filter that isn't " +
				"given isn't set.",
			Tags: []string{"Alerts"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *setViewInput) (*viewOutput, error) {
		b := in.Body
		v, at, err := s.SetView(ctx, alerts.View{"severity": b.Severity, "project_id": b.ProjectID, "rule": b.Rule,
			"target_type": b.TargetType, "target_id": b.TargetID, "state": b.State, "silenced": b.Silenced})
		if err != nil {
			return nil, err
		}
		return &viewOutput{Body: viewOf(v, at)}, nil
	})
}
