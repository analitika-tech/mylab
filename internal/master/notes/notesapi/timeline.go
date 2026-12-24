package notesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auditlog/auditlogapi"
	"github.com/analitika-tech/myLab/internal/master/notes"
	"github.com/analitika-tech/myLab/internal/master/rbac"
)

// What NOTE-03 adds: a note's timeline, and the notes that each resource's
// get shows.

// TimelineEvent is an event of a note's timeline: an audit event about the
// note, or about a resource that it references.
type TimelineEvent struct {
	ID         string            `json:"id" doc:"The audit event's ID."`
	OccurredAt time.Time         `json:"occurred_at" doc:"When it occurred."`
	Actor      auditlogapi.Actor `json:"actor" doc:"Who did it."`
	Action     string            `json:"action" doc:"What happened, such as note.created, or variable.updated about a referenced variable (DESIGN §6.5)." example:"variable.updated"`
	Target     TimelineTarget    `json:"target" doc:"What it was done to: the note, or a resource that it references."`
	Details    map[string]any    `json:"details" nullable:"false" doc:"What else the audit event records, which depends on its action: {} when it records nothing else. It never holds a secret value."`
}

// TimelineTarget is what an event of a timeline is about.
type TimelineTarget struct {
	Type string  `json:"type" doc:"note, or the type of a resource that the note references, as its refs name it." example:"variable"`
	ID   string  `json:"id" doc:"The note's ID, or the resource's."`
	Name *string `json:"name" doc:"The note's title, or the resource's name now, as the note's reference shows it: null when it's deleted."`
}

// TimelineEventOf returns ev as the API shows it.
func TimelineEventOf(ev notes.Event) (TimelineEvent, error) {
	e, err := auditlogapi.EventOf(ev.Entry)
	if err != nil {
		return TimelineEvent{}, err
	}
	return TimelineEvent{
		ID: e.ID, OccurredAt: e.OccurredAt.UTC(), Actor: e.Actor, Action: e.Action,
		Target:  TimelineTarget{Type: ev.TargetType, ID: ev.TargetID, Name: optional(ev.TargetName)},
		Details: e.Details,
	}, nil
}

type timelineOutput struct {
	Body api.Page[TimelineEvent]
}

type timelineProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	NoteID    string `path:"note_id" doc:"The note's ID."`
	api.ListParams
}

type timelinePlatformInput struct {
	NoteID string `path:"note_id" doc:"The note's ID."`
	api.ListParams
}

// timelineDoc describes both timelines; who reads the resources' events
// follows.
const timelineDoc = "Lists what happened to the note and to the resources that it references, newest first, from the " +
	"audit log as it is now, within its retention: the note's own events, created, updated, done, archived and " +
	"reopened; and the successful events whose target is one of its references, such as variable.updated or " +
	"variable.deleted, with who did it, and when. A reference that's deleted keeps its events; one whose type you " +
	"may not read has none."

// registerTimelines registers on a the timelines of the notes, which s
// serves.
func registerTimelines(a *api.API, s *notes.Service) {
	tags := []string{"Notes"}
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-project-note-timeline", Method: http.MethodGet, Path: ProjectNotePath + "/timeline",
			Summary: "List a project's note's timeline",
			Description: timelineDoc + " The resources' events need audit.read in the project too: without it, the " +
				"timeline has the note's own. One that the project doesn't have is a 404 note_not_found.",
			Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.NotesRead),
	}, func(ctx context.Context, in *timelineProjectInput) (*timelineOutput, error) {
		return timeline(ctx, s, in.ProjectID, in.NoteID, in.ListParams)
	})
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-platform-note-timeline", Method: http.MethodGet, Path: PlatformNotePath + "/timeline",
			Summary: "List a platform note's timeline",
			Description: timelineDoc + " The resources' events, of any project and of the platform, need " +
				"audit.read_all too: without it, the timeline has the note's own. One that the platform doesn't have " +
				"is a 404 note_not_found.",
			Tags: tags, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformNotesRead),
	}, func(ctx context.Context, in *timelinePlatformInput) (*timelineOutput, error) {
		return timeline(ctx, s, "", in.NoteID, in.ListParams)
	})
}

// timeline returns the page of the timeline of the note of the project, or
// of the platform for "".
func timeline(ctx context.Context, s *notes.Service, projectID, noteID string, p api.ListParams) (*timelineOutput, error) {
	after, err := p.After()
	if err != nil {
		return nil, err
	}
	list, err := s.Timeline(ctx, projectID, noteID, after, p.Limit+1)
	if err != nil {
		return nil, err
	}
	items := make([]TimelineEvent, len(list))
	for i, ev := range list {
		if items[i], err = TimelineEventOf(ev); err != nil {
			return nil, err
		}
	}
	return &timelineOutput{Body: api.NewPage(items, p.Limit, func(e TimelineEvent) string { return e.ID })}, nil
}

// Links returns what the API's gets ask of the notes (api.Config.Notes):
// the notes that reference a resource, as s finds them.
func Links(s *notes.Service) api.NoteLinks { return links{s} }

type links struct{ s *notes.Service }

func (l links) LinkedNotes(ctx context.Context, projectID, refType, refID string) ([]api.LinkedNote, error) {
	list, err := l.s.Linking(ctx, projectID, refType, refID)
	if err != nil {
		return nil, err
	}
	out := make([]api.LinkedNote, len(list))
	for i, n := range list {
		out[i] = api.LinkedNote{ID: n.ID, Scope: "platform", Title: n.Title, State: string(n.State), DueAt: optionalTime(n.DueAt)}
		if n.ProjectID != "" {
			out[i].Scope = "project"
		}
	}
	return out, nil
}
