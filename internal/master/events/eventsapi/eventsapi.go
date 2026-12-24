// Package eventsapi is the HTTP API of the event broker (DESIGN §5, §7.3):
// the events stream, which sends each signed-in user the events of the
// projects in which they hold the events' permissions.
package eventsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/streams"
)

// EventsPath is the path of the events stream.
const EventsPath = api.BasePath + "/events"

type streamEventsInput struct {
	Origin      string   `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed. Clients other than browsers leave it out."`
	LastEventID string   `header:"Last-Event-ID" doc:"The ID of the last event that the client got, from which the stream resumes, as browsers send it when they reconnect."`
	ProjectIDs  []string `query:"project_id,explode" maxItems:"100" minLength:"1" maxLength:"100" doc:"Sends only the events of the projects with the IDs: give it once per project."`
	Types       []string `query:"type,explode" maxItems:"20" maxLength:"64" pattern:"^[a-z0-9_.]+$" doc:"Sends only the events whose type starts with one of the prefixes, such as playbook_run.: give it once per prefix." example:"playbook_run."`
}

// Resolve refuses a filter whose first value is empty, such as
// ?project_id=, for huma. huma reads a parameter's first value to find out
// whether it's there, so it would take the filter for absent, and the stream
// would send the events of every project, or of every type. Its validation
// refuses the other empty values.
func (*streamEventsInput) Resolve(ctx huma.Context) []error {
	u := ctx.URL()
	query := u.Query()
	var errs []error
	for _, name := range []string{"project_id", "type"} {
		if values := query[name]; len(values) > 0 && values[0] == "" {
			errs = append(errs, &huma.ErrorDetail{Location: "query." + name + "[0]", Message: "is empty"})
		}
	}
	return errs
}

// resetData is the data of a reset event.
type resetData struct {
	Reason string `json:"reason"`
}

// eventData is the data of an event of a project.
type eventData struct {
	ProjectID string          `json:"project_id"`
	Resource  json.RawMessage `json:"resource"`
}

// RegisterEvents registers on a the events stream, which sends the events
// that b publishes, under the guards of guards, to the users who hold their
// permissions, as roles answers. They're nil when a serves no requests, as
// for the OpenAPI document.
func RegisterEvents(a *api.API, b *events.Broker, guards *streams.Service, roles *rbac.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-events",
			Method:      http.MethodGet,
			Path:        EventsPath,
			Summary:     "Stream the events",
			Description: describe(a.OpenAPI().Components.Schemas, events.Types()),
			Tags:        []string{"Events"},
			Errors:      []int{http.StatusTooManyRequests},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *streamEventsInput) (*api.SSEOutput, error) {
		if err := guards.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		// A stream of no project: it checks the permission of each event.
		g, err := guards.Open(ctx, "", "")
		if err != nil {
			return nil, err
		}
		// Subscribed before the stream starts, so that a client that
		// fetches the state once the stream has started misses nothing.
		// The request's end releases it, should the stream not start.
		sub := b.Subscribe(events.Filter{ProjectIDs: in.ProjectIDs, TypePrefixes: in.Types}, in.LastEventID)
		context.AfterFunc(ctx, sub.Close)
		principal := request.FromContext(ctx).Principal
		return api.ServeSSE(func(ctx context.Context, s *api.SSE) error {
			defer g.Close()
			defer sub.Close()
			g.Watch(ctx, s.Close)
			return send(ctx, s, sub, roles, principal)
		}), nil
	})
}

// send sends the subscription's messages on the stream until its context
// is done: its resets, and those of its events whose permissions the
// principal holds in their projects, within the limits of their personal
// access token, as they are when each is sent.
func send(ctx context.Context, s *api.SSE, sub *events.Subscription, roles *rbac.Service, principal request.Principal) error {
	for {
		m, err := sub.Next(ctx)
		if err != nil {
			return err
		}
		if m.Reset != "" {
			if err := s.Send(m.ID, "reset", resetData{Reason: m.Reset}); err != nil {
				return err
			}
			continue
		}
		if m.ProjectID == "" {
			// A platform event, such as a platform note's alert, which
			// the stream of its own kind sends.
			continue
		}
		holds, err := roles.HoldsAs(ctx, principal, m.Permission, m.ProjectID)
		if err != nil {
			// The stream ends without a closed event: its client
			// reconnects, and resumes from the event before.
			return fmt.Errorf("eventsapi: check the permission of the event %s: %w", m.ID, err)
		}
		if !holds {
			continue
		}
		if err := s.Send(m.ID, m.Type, eventData{ProjectID: m.ProjectID, Resource: m.Data}); err != nil {
			return err
		}
	}
}

// describe returns the description of the events stream, which lists its
// events: reset, closed, and those of the declared types, whose data's
// schemas it adds to registry.
func describe(registry huma.Registry, types []events.TypeInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Streams, as server-sent events, the events of the projects in which you hold the events' "+
		"permissions: an event goes to you only if you hold its permission in its project when it's sent, so a "+
		"permission that you lose applies from the next event. project_id and type, which may each be given more "+
		"than once, narrow the stream to the events of those projects, and to those whose type starts with one of "+
		"the prefixes. Your session is checked every %d seconds, which counts as its activity.\n\n",
		int(streams.CheckEvery.Seconds()))
	fmt.Fprintf(&b, "To resume, send the ID of the last event that you got as Last-Event-ID, as browsers do when "+
		"they reconnect: the stream sends the events after it that you may see first, and then the live ones. The "+
		"master keeps the latest %d events until it restarts: when the ID isn't one of them, or of the one just "+
		"before, the stream starts with a reset. A stream from a page whose Origin is neither the master's own nor "+
		"one of MYLAB_ALLOWED_ORIGINS is a 403 origin_not_allowed, and one beyond the %d that you may have open at "+
		"once a 429 stream_limit_reached.\n\n", events.Kept, streams.MaxPerUser)
	fmt.Fprintf(&b, "reset, with the data {\"reason\": %q | %q}: the stream missed events, because you didn't "+
		"read them as fast as they came (%s), or because it can't resume from Last-Event-ID (%s). Fetch the state "+
		"again: the events after the reset are live. Its ID is the one from which a later stream resumes.\n\n",
		events.Lagged, events.UnknownID, events.Lagged, events.UnknownID)
	fmt.Fprintf(&b, "closed, with the data {\"reason\": %q | %q}, and no ID: the stream ends, because your "+
		"session ended, or you're no longer active (%s), or because the master shuts down (%s), after which you "+
		"may reconnect.\n\n", streams.SessionEnded, api.ShuttingDown, streams.SessionEnded, api.ShuttingDown)
	b.WriteString("The other events are changes in projects, each with the data {\"project_id\": …, \"resource\": " +
		"…}, the resource that changed, as the API shows it, and each goes to those who hold its permission in " +
		"the project.")
	if len(types) == 0 {
		b.WriteString(" The master has none yet.")
	}
	for _, t := range types {
		fmt.Fprintf(&b, "\n\n%s, which needs %s: the resource is %s.", t.Name, t.Permission, schemaName(registry, t))
	}
	return b.String()
}

// schemaName returns the name of the schema of the data of the events of
// the type, which it adds to registry, such as a PlaybookRun
// (#/components/schemas/PlaybookRun), or the schema itself, in JSON, when
// it has no name.
func schemaName(registry huma.Registry, t events.TypeInfo) string {
	s := registry.Schema(t.Data, true, "")
	if s.Ref != "" {
		name := s.Ref[strings.LastIndex(s.Ref, "/")+1:]
		return "a " + name + " (" + s.Ref + ")"
	}
	raw, err := json.Marshal(s)
	if err != nil {
		panic(fmt.Sprintf("eventsapi: the schema of the data of the event type %s: %v", t.Name, err))
	}
	return string(raw)
}
