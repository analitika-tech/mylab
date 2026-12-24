package alertsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/alerts"
	"github.com/analitika-tech/myLab/internal/master/api"
)

// The paths of the caller's own thresholds (ALR-05).
const (
	MyThresholdsPath = api.BasePath + "/me/alert-thresholds"
	MyThresholdPath  = MyThresholdsPath + "/{threshold_id}"
)

// AlertThreshold is a threshold as the API shows it.
type AlertThreshold struct {
	ID         string    `json:"id" doc:"The threshold's ID."`
	Rule       string    `json:"rule" enum:"disk,memory,cpu" doc:"The vitals rule whose alerts it applies to."`
	Above      float64   `json:"above" doc:"The percent above which the rule's alerts show to you: at or above the rule's default." example:"100"`
	ForSeconds int64     `json:"for_seconds" doc:"How long, in seconds, the value must stay above it before an alert shows to you, which MYLAB_ALERTS_DURATION_SCALE scales as the rules' durations."`
	ProjectID  *string   `json:"project_id" doc:"The project of the alerts that it applies to, or null for any."`
	TargetType *string   `json:"target_type" enum:"server,worker" doc:"The type of the target of the alerts that it applies to, or null for any of the project's."`
	TargetID   *string   `json:"target_id" doc:"The target of the alerts that it applies to, by its ID, or null."`
	CreatedAt  time.Time `json:"created_at" doc:"When it was created."`
	UpdatedAt  time.Time `json:"updated_at" doc:"When it last changed."`
}

// ThresholdOf returns t as the API shows it.
func ThresholdOf(t alerts.PersonalThreshold) AlertThreshold {
	return AlertThreshold{
		ID: t.ID, Rule: t.Rule, Above: t.Above, ForSeconds: int64(t.For / time.Second),
		ProjectID: optionalString(t.ProjectID), TargetType: optionalString(t.TargetType),
		TargetID: optionalString(t.TargetID), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

type setThresholdInput struct {
	Body struct {
		Rule       string  `json:"rule" enum:"disk,memory,cpu" doc:"The vitals rule."`
		Above      float64 `json:"above" maximum:"100" doc:"The percent above which the rule's alerts show to you, from the rule's default (disk 85, memory 90, cpu 90) to 100: 100 hides them always." example:"100"`
		ForSeconds *int64  `json:"for_seconds,omitempty" minimum:"0" maximum:"604800" doc:"How long, in seconds, the value must stay above it before an alert shows to you: the rule's own duration without it."`
		ProjectID  string  `json:"project_id,omitempty" maxLength:"100" doc:"Only the alerts of the project, whose alerts you may read."`
		TargetType string  `json:"target_type,omitempty" enum:"server,worker" doc:"Only the alerts about the target of the type, with target_id and project_id: a server, or a worker without one, as in a connected cluster."`
		TargetID   string  `json:"target_id,omitempty" maxLength:"512" doc:"Only the alerts about the target with the ID."`
	}
}

type thresholdOutput struct {
	Body AlertThreshold
}

type listThresholdsInput struct {
	api.ListParams
}

type listThresholdsOutput struct {
	Body api.Page[AlertThreshold]
}

type thresholdIDInput struct {
	ThresholdID string `path:"threshold_id" doc:"The threshold's ID."`
}

// RegisterThresholds registers on a the operations of the caller's own
// thresholds, which s serves, or nil, for the OpenAPI document.
func RegisterThresholds(a *api.API, s *alerts.Service) {
	const own = " Thresholds are your own: they hide alerts for you alone, change nothing for anyone else, need no " +
		"permission, aren't audited, and go with your account."
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-my-alert-thresholds",
			Method:      http.MethodGet,
			Path:        MyThresholdsPath,
			Summary:     "List my alert thresholds",
			Description: "Lists your thresholds of the vitals rules, in the order of their IDs." + own,
			Tags:        []string{"Alerts"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *listThresholdsInput) (*listThresholdsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListThresholds(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]AlertThreshold, len(list))
		for i, t := range list {
			items[i] = ThresholdOf(t)
		}
		return &listThresholdsOutput{Body: api.NewPage(items, in.Limit, func(t AlertThreshold) string { return t.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "set-my-alert-threshold",
			Method:      http.MethodPost,
			Path:        MyThresholdsPath,
			Summary:     "Set one of my alert thresholds",
			Description: "Sets your threshold of a vitals rule, cpu, memory or disk, for every server, a project's " +
				"(project_id), or one (target_type and target_id, with project_id): it creates it, or replaces the " +
				"level and the duration of the one that you have for the same rule, project and target. The rule's " +
				"alerts stay hidden from you, in your list, your stream and your notifications, until their value " +
				"has been above it for for_seconds; the most specific of your thresholds that match an alert " +
				"applies, a target's, then a project's, then the rule's. It's at or above the rule's default, up to " +
				"100: one below is a 422 validation_failed. It applies at once to the rule's pending and firing " +
				"alerts, whose time above it starts again; a resolved one stays as it was. A project that you may " +
				"not read is a 404. You may have 1000 thresholds." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *setThresholdInput) (*thresholdOutput, error) {
		b := in.Body
		nt := alerts.NewThreshold{Rule: b.Rule, Above: b.Above, ProjectID: b.ProjectID, TargetType: b.TargetType,
			TargetID: b.TargetID}
		if b.ForSeconds != nil {
			nt.For = new(time.Duration(*b.ForSeconds) * time.Second)
		}
		t, _, err := s.SetThreshold(ctx, nt)
		if err != nil {
			return nil, err
		}
		return &thresholdOutput{Body: ThresholdOf(t)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-my-alert-threshold",
			Method:      http.MethodDelete,
			Path:        MyThresholdPath,
			Summary:     "Delete one of my alert thresholds",
			Description: "Deletes your threshold: the alerts that it hid come back to you, and a firing one is sent " +
				"to your notification rules, unless a less specific threshold of yours applies to them, whose time " +
				"starts then. Another user's is a 404 alert_threshold_not_found." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *thresholdIDInput) (*struct{}, error) {
		return nil, s.DeleteThreshold(ctx, in.ThresholdID)
	})
}
