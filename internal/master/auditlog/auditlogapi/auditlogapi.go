// Package auditlogapi is the HTTP API of the audit log (DESIGN §5, §6.5):
// its operations, which package auditlog serves.
package auditlogapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auditlog"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// AuditEventsPath is the path of the audit log's events.
	AuditEventsPath = api.BasePath + "/audit-events"
	// ProjectAuditEventsPath is the path of a project's audit events.
	ProjectAuditEventsPath = api.ProjectPath + "/audit-events"
)

// Event is an audit event as the API shows it.
type Event struct {
	ID         string    `json:"id" doc:"The event's ID."`
	OccurredAt time.Time `json:"occurred_at" doc:"When it occurred."`
	Actor      Actor     `json:"actor" doc:"Who did it."`
	ProjectID  *string   `json:"project_id" doc:"The ID of the project that it concerns, which may be deleted since, or null for the platform."`
	Action     string    `json:"action" doc:"What happened, such as invite.created (DESIGN §6.5)." example:"invite.created"`
	Target     Target    `json:"target" doc:"What it was done to: both of its fields are null when the event names no target."`
	Outcome    string    `json:"outcome" enum:"success,denied,failed" doc:"How it ended: success; denied, when the actor wasn't allowed to; or failed, when it was tried and failed, such as a sign-in with a wrong password."`
	IP         *string   `json:"ip" doc:"The client's IP address, when a request did it, or null."`
	UserAgent  *string   `json:"user_agent" doc:"The client's User-Agent, cut to 512 bytes, when a request did it, or null."`
	// Details is a JSON object, which never holds a secret value.
	Details map[string]any `json:"details" nullable:"false" doc:"What else the event records, which depends on its action: {} when it records nothing else. It never holds a secret value."`
}

// Actor is who did what an event records.
type Actor struct {
	Type    string  `json:"type" enum:"user,worker,system,anonymous" doc:"The actor's type: a user; a worker; system, the master itself, for work that no request did; or anonymous, a client without a valid credential, such as a failed sign-in or the holder of a join token."`
	ID      *string `json:"id" doc:"The user's or the worker's ID, or null."`
	Email   *string `json:"email" doc:"The user's email address when the event was recorded, or null."`
	TokenID *string `json:"token_id" doc:"The ID of the personal access token with which the user made the request, or null for a session, and for every other actor."`
}

// Target is what an event's action was done to.
type Target struct {
	Type *string `json:"type" doc:"The target's type, such as user or invite, or null." example:"user"`
	ID   *string `json:"id" doc:"The target's ID, or null when the event names only its type, or no target."`
}

// EventOf returns e as the API shows it. Its details must be a JSON object,
// as the audit log stores them.
func EventOf(e audit.Entry) (Event, error) {
	details := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(e.Details))
	dec.UseNumber() // numbers stay as they're stored
	if err := dec.Decode(&details); err != nil || details == nil {
		return Event{}, fmt.Errorf("auditlogapi: the details of the audit event %s aren't a JSON object", e.ID)
	}
	return Event{
		ID:         e.ID,
		OccurredAt: e.Time,
		Actor: Actor{
			Type:    string(e.Actor.Type),
			ID:      optional(e.Actor.ID),
			Email:   optional(e.Actor.Email),
			TokenID: optional(e.Actor.TokenID),
		},
		ProjectID: optional(e.ProjectID),
		Action:    string(e.Action),
		Target:    Target{Type: optional(e.TargetType), ID: optional(e.TargetID)},
		Outcome:   string(e.Outcome),
		IP:        optional(e.IP),
		UserAgent: optional(e.UserAgent),
		Details:   details,
	}, nil
}

// optional returns s, or nil when it's "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// FilterParams are the query parameters that filter both lists. They're
// exported only because huma reads the fields of exported embedded structs
// alone.
type FilterParams struct {
	ActorType  string    `query:"actor_type" enum:"user,worker,system,anonymous" doc:"Lists only the events of the actors of the type."`
	ActorID    string    `query:"actor_id" maxLength:"100" doc:"Lists only the events of the user or the worker with the ID."`
	Action     string    `query:"action" maxLength:"100" doc:"Lists only the events whose action starts with it, such as invite. or user.password_." example:"invite."`
	TargetType string    `query:"target_type" maxLength:"100" doc:"Lists only the events about the targets of the type, such as user."`
	TargetID   string    `query:"target_id" maxLength:"100" doc:"Lists only the events about the target with the ID."`
	Outcome    string    `query:"outcome" enum:"success,denied,failed" doc:"Lists only the events with the outcome."`
	Since      time.Time `query:"since" doc:"Lists only the events that occurred at or after it, an RFC 3339 time."`
	Until      time.Time `query:"until" doc:"Lists only the events that occurred before it, an RFC 3339 time, which must be later than since."`
}

// filter returns the audit.Filter of p, in the project with the ID.
func (p FilterParams) filter(projectID string) audit.Filter {
	return audit.Filter{
		ProjectID:    projectID,
		ActorType:    audit.ActorType(p.ActorType),
		ActorID:      p.ActorID,
		ActionPrefix: p.Action,
		TargetType:   p.TargetType,
		TargetID:     p.TargetID,
		Outcome:      audit.Outcome(p.Outcome),
		Since:        p.Since,
		Until:        p.Until,
	}
}

type listAuditEventsInput struct {
	api.ListParams
	ProjectID string `query:"project_id" maxLength:"100" doc:"Lists only the events of the project with the ID, which may be deleted since."`
	FilterParams
}

type listProjectAuditEventsInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
	FilterParams
}

type listAuditEventsOutput struct {
	Body api.Page[Event]
}

// filters is what the descriptions of the lists say about their filters.
const filters = "Each filter that's given narrows the list: since and until select the events from since and " +
	"before until, and action those whose action starts with it."

// RegisterAuditLog registers on a the operations of the audit log, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterAuditLog(a *api.API, s *auditlog.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-audit-events",
			Method:      http.MethodGet,
			Path:        AuditEventsPath,
			Summary:     "List the audit events",
			Description: "Lists the events of the audit log, of every project and of none, newest first. " + filters,
			Tags:        []string{"Audit"},
		},
		Permission: string(rbac.AuditReadAll),
	}, func(ctx context.Context, in *listAuditEventsInput) (*listAuditEventsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.filter(in.ProjectID), after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		return pageOf(list, in.Limit)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-project-audit-events",
			Method:      http.MethodGet,
			Path:        ProjectAuditEventsPath,
			Summary:     "List a project's audit events",
			Description: "Lists the events of the audit log that concern the project, newest first. " + filters,
			Tags:        []string{"Audit"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.AuditRead),
	}, func(ctx context.Context, in *listProjectAuditEventsInput) (*listAuditEventsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListProject(ctx, in.ProjectID, in.filter(""), after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		return pageOf(list, in.Limit)
	})
}

// pageOf returns the page of up to limit events of list, which holds up to
// limit+1.
func pageOf(list []audit.Entry, limit int) (*listAuditEventsOutput, error) {
	items := make([]Event, len(list))
	for i, e := range list {
		var err error
		if items[i], err = EventOf(e); err != nil {
			return nil, err
		}
	}
	return &listAuditEventsOutput{Body: api.NewPage(items, limit, func(e Event) string { return e.ID })}, nil
}
