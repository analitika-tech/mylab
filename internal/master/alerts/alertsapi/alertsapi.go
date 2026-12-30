// Package alertsapi is the HTTP API of the alerts (ALR-01, DESIGN §5): the
// built-in rules, the alerts of the projects that the caller may read, as a
// list and as a live stream, and an alert with its history.
package alertsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/streams"
)

// The paths of the operations.
const (
	RulesPath  = api.BasePath + "/alert-rules"
	AlertsPath = api.BasePath + "/alerts"
	AlertPath  = AlertsPath + "/{alert_id}"
	StreamPath = AlertsPath + "/stream"
)

// ScopePlatform is the scope of a caller's list or stream that asks for
// every project's alerts.
const ScopePlatform = "platform"

// AlertTarget is what an alert is about, as the API shows it.
type AlertTarget struct {
	Type string `json:"type" enum:"server,node,cluster,service,workload,worker,playbook_run,deployment,check,note,job" doc:"What it is: a server; a cluster's node; the project's cluster, whose ID is the project's; a Swarm service; a Kubernetes workload, whose ID is namespace/kind/name; a worker without a server, inside a connected cluster; a playbook run; a deployment; a project's custom check (ALR-04); a note, of a project or of the platform, whose date is due (NOTE-02); or a job that started no run (RUN-10)."`
	ID   string `json:"id" doc:"Its ID: a server's, a node's, a service's, a run's, a deployment's, a check's, a note's or a job's, the project's for its cluster, or namespace/kind/name for a workload, such as shop/deployment/web."`
	Name string `json:"name" doc:"Its name when the alert was raised, such as a server's or a service's, a playbook's for a run, or a note's title."`
}

// Alert is an alert as the API shows it.
type Alert struct {
	ID         string      `json:"id" doc:"The alert's ID."`
	Rule       string      `json:"rule" doc:"The built-in rule that raised it, such as service_down: GET /api/v1/alert-rules lists them." example:"service_down"`
	Severity   string      `json:"severity" enum:"warning,critical" doc:"How serious it is. A disk alert's goes up from warning to critical once its higher threshold held for the rule's duration, and never down."`
	ProjectID  string      `json:"project_id" doc:"The ID of the project that it's of, which may be deleted since: a deletion resolves the project's alerts. Empty for a platform alert, a platform note's reminder_due (NOTE-02), which only holders of alerts.read_all see."`
	Target     AlertTarget `json:"target" doc:"What it's about."`
	State      string      `json:"state" enum:"pending,firing,resolved" doc:"pending while its condition holds for less than its rule's duration; firing once it held that long; resolved once it ended. One that fires again is a new alert."`
	Summary    string      `json:"summary" doc:"What it says, as of its latest change, such as Disk / on web-2 at 91%." example:"Disk / on web-2 at 91%"`
	Value      *float64    `json:"value" doc:"Its figure as of its latest change, such as a percent of a vitals rule, the tasks or pods that run of a service_down, or the lead time, in seconds, that a reminder_due reached, 0 once the date has passed; null for the others."`
	StartedAt  time.Time   `json:"started_at" doc:"When its condition was first seen to hold."`
	FiredAt    *time.Time  `json:"fired_at" doc:"When it fired, or null while it's pending."`
	ResolvedAt *time.Time  `json:"resolved_at" doc:"When it resolved, or null."`
	Silenced   bool        `json:"silenced" doc:"Whether one of your silences matches it (ALR-02): yours alone, which changes nothing for anyone else."`
}

// AlertHistoryEntry is a change of an alert's state, as the API shows it.
type AlertHistoryEntry struct {
	State    string    `json:"state" enum:"pending,firing,resolved" doc:"The alert's state after the change: firing again when its severity went up."`
	Severity string    `json:"severity" enum:"warning,critical" doc:"Its severity after the change."`
	Summary  string    `json:"summary" doc:"Its summary at the change."`
	Value    *float64  `json:"value" doc:"Its figure at the change, or null."`
	At       time.Time `json:"at" doc:"When it changed."`
}

// AlertDetail is an alert with its history.
type AlertDetail struct {
	Alert
	History   []AlertHistoryEntry `json:"history" nullable:"false" doc:"Its changes, in order: pending, firing, resolved."`
	Silences  []AlertSilence      `json:"silences" nullable:"false" doc:"Your silences that match it."`
	Threshold *AlertThreshold     `json:"threshold" doc:"Your threshold that applies to it, of a vitals rule (ALR-05): the most specific of yours that match it, or null."`
	Hidden    bool                `json:"hidden" doc:"Whether your threshold hides it from you: its value isn't above your threshold, or hasn't been for its duration. A hidden alert is left out of your list, your stream and your notifications, and its page still shows it."`
}

// AlertChange is a change of an alert, which the stream sends, and the
// data of the alert.changed events.
type AlertChange struct {
	Change string `json:"change" enum:"pending,firing,resolved,cleared" doc:"What changed: pending, a new alert; firing, an alert that fired, or a firing one whose severity went up; resolved; cleared, a pending alert whose condition ended before its rule's duration, which never fired, and is gone."`
	Alert  Alert  `json:"alert" doc:"The alert after the change."`
}

// AlertRuleThreshold is a vitals rule's level, as the API shows it.
type AlertRuleThreshold struct {
	Severity string  `json:"severity" enum:"warning,critical" doc:"The severity of an alert above it."`
	Above    float64 `json:"above" doc:"The percent above which it holds." example:"85"`
}

// AlertRule is a built-in rule, as the API shows it.
type AlertRule struct {
	Name       string               `json:"name" doc:"The rule's name." example:"disk"`
	Source     string               `json:"source" enum:"attention,vitals,event,check,note" doc:"Where its condition comes from: the projects' attention items, which the master evaluates every MYLAB_ALERTS_INTERVAL; the workers' vitals, on each report; the end of a run or a deployment; a project's custom check, on its own interval (ALR-04); or the notes' dates, every MYLAB_ALERTS_INTERVAL and on each change of a note (NOTE-02)."`
	Condition  string               `json:"condition" doc:"When it holds."`
	ForSeconds float64              `json:"for_seconds" doc:"How long, in seconds, its condition must hold before its alert fires, as the master applies it, MYLAB_ALERTS_DURATION_SCALE included: 0 fires at once. custom_check's is each check's own."`
	Severity   string               `json:"severity" enum:"warning,critical" doc:"Its alerts' severity: the lowest of a vitals rule's thresholds."`
	Thresholds []AlertRuleThreshold `json:"thresholds" nullable:"false" doc:"A vitals rule's levels, the lowest first; empty for the others."`
}

// AlertOf returns a as the API shows it.
func AlertOf(a alerts.Alert) Alert {
	return Alert{
		ID: a.ID, Rule: a.Rule, Severity: string(a.Severity), ProjectID: a.ProjectID,
		Target: AlertTarget{Type: a.Target.Type, ID: a.Target.ID, Name: a.Target.Name},
		State:  string(a.State), Summary: a.Summary, Value: a.Value, StartedAt: a.StartedAt,
		FiredAt: optionalTime(a.FiredAt), ResolvedAt: optionalTime(a.ResolvedAt), Silenced: a.Silenced,
	}
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// AlertChanged is the event of a change of an alert, which needs
// alerts.read in its project: the stream checks alerts.read_all too.
var AlertChanged = events.NewType[AlertChange]("alert.changed", rbac.AlertsRead)

// NewPublisher returns the alerts' publisher, which publishes their changes
// to b as alert.changed events.
func NewPublisher(b *events.Broker) alerts.Publisher {
	return publisher{b: b}
}

type publisher struct{ b *events.Broker }

func (p publisher) Changed(ctx context.Context, c alerts.Change, a alerts.Alert) error {
	change := AlertChange{Change: string(c), Alert: AlertOf(a)}
	if a.ProjectID == "" {
		// A platform note's (NOTE-02), which the stream sends to the
		// holders of alerts.read_all alone.
		return AlertChanged.PublishPlatform(ctx, p.b, change)
	}
	return AlertChanged.Publish(ctx, p.b, a.ProjectID, change)
}

// Filters are the query parameters that filter the list and the stream.
// They're exported only because huma reads the fields of exported embedded
// structs alone.
type Filters struct {
	ProjectID  string `query:"project_id" maxLength:"100" doc:"Only the alerts of the project with the ID: one that you don't see is a 404."`
	Rule       string `query:"rule" enum:"worker_disconnected,node_down,cluster_unavailable,service_down,host_key_changed,disk,memory,cpu,volume_missing,container_restarting,run_failed,job_not_started,deployment_failed,custom_check,reminder_due" doc:"Only the alerts of the rule."`
	Severity   string `query:"severity" enum:"warning,critical" doc:"Only the alerts of the severity."`
	State      string `query:"state" enum:"pending,firing,resolved" doc:"Only the alerts in the state."`
	TargetType string `query:"target_type" enum:"server,node,cluster,service,workload,worker,playbook_run,deployment,check,note,job" doc:"Only the alerts about the targets of the type."`
	TargetID   string `query:"target_id" maxLength:"512" doc:"Only the alerts about the target with the ID."`
	Silenced   string `query:"silenced" enum:"hide,only,show" default:"show" doc:"hide leaves out the alerts that one of your silences matches, only lists those alone, and show lists both, marked with silenced."`
	Scope      string `query:"scope" enum:"platform" doc:"platform: every project's alerts, deleted projects' too, which needs alerts.read_all, rather than a 403. Without it, a holder of alerts.read_all gets every project's all the same, and anyone else those of the projects in which they hold alerts.read."`
}

// filter returns the alerts.Filter of f.
func (f Filters) filter() alerts.Filter {
	return alerts.Filter{
		ProjectID: f.ProjectID, Rule: f.Rule, Severity: alerts.Severity(f.Severity), State: alerts.State(f.State),
		TargetType: f.TargetType, TargetID: f.TargetID, Platform: f.Scope == ScopePlatform, Silenced: f.Silenced,
	}
}

type listRulesOutput struct {
	Body api.Page[AlertRule]
}

type listAlertsInput struct {
	api.ListParams
	Filters
	Since time.Time `query:"since" doc:"Only the alerts that were pending or firing at or after it, an RFC 3339 time: every one that's pending or firing now, and those that resolved since."`
}

type listAlertsOutput struct {
	Body api.Page[Alert]
}

type getAlertInput struct {
	AlertID string `path:"alert_id" doc:"The alert's ID."`
}

type getAlertOutput struct {
	Body AlertDetail
}

type streamAlertsInput struct {
	Origin      string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed. Clients other than browsers leave it out."`
	LastEventID string `header:"Last-Event-ID" doc:"The ID of the last event that the client got, from which the stream resumes, as browsers send it when they reconnect."`
	Filters
}

// resetData is the data of a reset event.
type resetData struct {
	Reason string `json:"reason"`
}

// RegisterAlerts registers on a the operations of the alerts, which s
// serves, under the guards of guards, sending the changes that b publishes.
// They're nil when a serves no requests, as for the OpenAPI document.
func RegisterAlerts(a *api.API, s *alerts.Service, b *events.Broker, guards *streams.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-alert-rules",
			Method:      http.MethodGet,
			Path:        RulesPath,
			Summary:     "List the alert rules",
			Description: "Lists the built-in rules that raise alerts, in their order, in one page, with their " +
				"durations as the master applies them. They're the same for every project, and aren't configurable.",
			Tags: []string{"Alerts"},
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*listRulesOutput, error) {
		rules := s.Rules()
		items := make([]AlertRule, len(rules))
		for i, r := range rules {
			items[i] = AlertRule{Name: r.Name, Source: string(r.Source), Condition: r.Condition,
				ForSeconds: r.For.Seconds(), Severity: string(r.Severity), Thresholds: make([]AlertRuleThreshold, len(r.Thresholds))}
			for j, t := range r.Thresholds {
				items[i].Thresholds[j] = AlertRuleThreshold{Severity: string(t.Severity), Above: t.Above}
			}
		}
		return &listRulesOutput{Body: api.Page[AlertRule]{Items: items}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-alerts",
			Method:      http.MethodGet,
			Path:        AlertsPath,
			Summary:     "List the alerts",
			Description: "Lists the alerts of the projects in which you hold alerts.read, or of every project, " +
				"deleted ones' too, with alerts.read_all, newest first. Each filter that's given narrows the list. " +
				"scope=platform asks for every project's, and is a 403 without alerts.read_all. An alert that one of " +
				"your thresholds hides (ALR-05) is left out: GET /api/v1/me/alert-thresholds lists them.",
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *listAlertsInput) (*listAlertsOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		f := in.filter()
		f.Since = in.Since
		list, err := s.List(ctx, f, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Alert, len(list))
		for i, al := range list {
			items[i] = AlertOf(al)
		}
		return &listAlertsOutput{Body: api.NewPage(items, in.Limit, func(al Alert) string { return al.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-alerts",
			Method:      http.MethodGet,
			Path:        StreamPath,
			Summary:     "Stream the changes of the alerts",
			Description: streamDescription(a.OpenAPI().Components.Schemas),
			Tags:        []string{"Alerts"},
			Errors:      []int{http.StatusNotFound, http.StatusTooManyRequests},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *streamAlertsInput) (*api.SSEOutput, error) {
		f := in.filter()
		if err := s.CheckRead(ctx, f); err != nil {
			return nil, err
		}
		if err := guards.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		// A stream of no project: it checks the caller's access to each
		// change's.
		g, err := guards.Open(ctx, "", "")
		if err != nil {
			return nil, err
		}
		// Subscribed before the stream starts, so that a client that
		// lists the alerts once it has started misses nothing.
		var projects []string
		if f.ProjectID != "" {
			projects = []string{f.ProjectID}
		}
		sub := b.Subscribe(events.Filter{ProjectIDs: projects, TypePrefixes: []string{AlertChanged.Name()}}, in.LastEventID)
		context.AfterFunc(ctx, sub.Close)
		principal := request.FromContext(ctx).Principal
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			defer g.Close()
			defer sub.Close()
			g.Watch(ctx, sse.Close)
			return send(ctx, sse, sub, s, principal, f)
		}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-alert",
			Method:      http.MethodGet,
			Path:        AlertPath,
			Summary:     "Get an alert",
			Description: "Returns the alert, with its history. One of a project in which you don't hold alerts.read, " +
				"without alerts.read_all, is a 404 alert_not_found, as one that doesn't exist.",
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *getAlertInput) (*getAlertOutput, error) {
		d, err := s.Get(ctx, in.AlertID)
		if err != nil {
			return nil, err
		}
		out := AlertDetail{Alert: AlertOf(d.Alert), History: make([]AlertHistoryEntry, len(d.History)),
			Silences: make([]AlertSilence, len(d.Silences)), Hidden: d.Hidden}
		if d.Threshold != nil {
			out.Threshold = new(ThresholdOf(*d.Threshold))
		}
		for i, sil := range d.Silences {
			out.Silences[i] = SilenceOf(sil)
		}
		for i, h := range d.History {
			out.History[i] = AlertHistoryEntry{State: string(h.State), Severity: string(h.Severity), Summary: h.Summary,
				Value: h.Value, At: h.At}
		}
		return &getAlertOutput{Body: out}, nil
	})
}

// silencesData is the data of a silences event.
type silencesData struct{}

// send sends the subscription's messages on the stream until its context is
// done: its resets, and the changes that f selects of the alerts that the
// user with the ID may read when each is sent, and that no threshold of
// theirs hides then (ALR-05), each with silenced as the user's silences
// are then; and a silences event whenever those change, or their
// thresholds, or what their thresholds hide.
func send(ctx context.Context, sse *api.SSE, sub *events.Subscription, s *alerts.Service, principal request.Principal,
	f alerts.Filter) error {
	userID := principal.ID
	changed, stop := s.WatchSilences(userID)
	defer stop()
	silences, err := s.ActiveSilences(ctx, userID)
	if err != nil {
		return err
	}
	msgs, failed := make(chan events.Message), make(chan error, 1)
	go func() {
		for {
			m, err := sub.Next(ctx)
			if err != nil {
				failed <- err
				return
			}
			select {
			case msgs <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		var m events.Message
		select {
		case err := <-failed:
			return err
		case <-changed:
			if silences, err = s.ActiveSilences(ctx, userID); err != nil {
				return err
			}
			// Without an ID: a client that reconnects lists the alerts
			// again, with their silenced as they are then.
			if err := sse.Send("", "silences", silencesData{}); err != nil {
				return err
			}
			continue
		case m = <-msgs:
		}
		if m.Reset != "" {
			if err := sse.Send(m.ID, "reset", resetData{Reason: m.Reset}); err != nil {
				return err
			}
			continue
		}
		var c AlertChange
		if err := json.Unmarshal(m.Data, &c); err != nil {
			return fmt.Errorf("alertsapi: the change %s doesn't decode: %w", m.ID, err)
		}
		if !selects(f, c.Alert) {
			continue
		}
		ok, err := s.ReadableAs(ctx, principal, m.ProjectID)
		if err != nil {
			// The stream ends without a closed event: its client
			// reconnects, and resumes from the event before.
			return fmt.Errorf("alertsapi: check the access to the change %s: %w", m.ID, err)
		}
		if !ok {
			continue
		}
		hidden, err := s.HiddenFor(ctx, userID, c.Alert.ID)
		if err != nil {
			return fmt.Errorf("alertsapi: check the thresholds of the change %s: %w", m.ID, err)
		}
		if hidden {
			continue
		}
		c.Alert.Silenced = alerts.Silenced(silences, alertOfAPI(c.Alert), time.Now())
		if (f.Silenced == alerts.SilencedHide && c.Alert.Silenced) || (f.Silenced == alerts.SilencedOnly && !c.Alert.Silenced) {
			continue
		}
		if err := sse.Send(m.ID, "alert", c); err != nil {
			return err
		}
	}
}

// alertOfAPI returns what silences match of an alert as the API shows it.
func alertOfAPI(a Alert) alerts.Alert {
	return alerts.Alert{ID: a.ID, ProjectID: a.ProjectID, Rule: a.Rule, Severity: alerts.Severity(a.Severity),
		Target: alerts.Target{Type: a.Target.Type, ID: a.Target.ID, Name: a.Target.Name}, State: alerts.State(a.State)}
}

// selects reports whether f selects the alert.
func selects(f alerts.Filter, a Alert) bool {
	match := func(want, got string) bool { return want == "" || want == got }
	return match(f.ProjectID, a.ProjectID) && match(f.Rule, a.Rule) && match(string(f.Severity), a.Severity) &&
		match(string(f.State), a.State) && match(f.TargetType, a.Target.Type) && match(f.TargetID, a.Target.ID)
}

// streamDescription returns the description of the stream, which links to
// the schema of its alert events' data, AlertChange, which it adds to
// registry.
func streamDescription(registry huma.Registry) string {
	change := registry.Schema(reflect.TypeFor[AlertChange](), true, "").Ref
	return fmt.Sprintf("Streams, as server-sent events, the changes of the alerts that you may read: those of the "+
		"projects in which you hold alerts.read, or of every project with alerts.read_all, each checked when it's "+
		"sent, so that access that you lose applies from the next change. The filters are the list's, but since: "+
		"state selects the changes after which the alert is in the state. The stream sends changes only: list the "+
		"alerts once it has started. Your session is checked every %d seconds, which counts as its activity.\n\n"+
		"alert, with the data {\"change\": \"pending\" | \"firing\" | \"resolved\" | \"cleared\", \"alert\": …}: "+
		"an AlertChange (%s), whose silenced is as your silences are when it's sent. An alert that one of your "+
		"thresholds hides then (ALR-05) isn't sent.\n\n"+
		"silences, with the data {}, and no ID: your silences changed, were created, changed, deleted, or ended, "+
		"by their expiry or with their alert, or your thresholds changed, or one of them showed or hid an alert, "+
		"so that the alerts' silenced, or which alerts you see, may have changed: list them again.\n\n"+
		"To resume, send the ID of the last event that you got as Last-Event-ID, as browsers do when they "+
		"reconnect. The master keeps the latest %d events of every kind until it restarts: when the ID isn't one "+
		"of them, the stream starts with a reset.\n\n"+
		"reset, with the data {\"reason\": %q | %q}: the stream missed changes, because you didn't read them as "+
		"fast as they came, or because it can't resume from Last-Event-ID. List the alerts again: the changes "+
		"after it are live.\n\n"+
		"closed, with the data {\"reason\": %q | %q}, and no ID: the stream ends, because your session ended, or "+
		"you're no longer active, or because the master shuts down, after which you may reconnect.\n\n"+
		"A stream from a page whose Origin is neither the master's own nor one of MYLAB_ALLOWED_ORIGINS is a 403 "+
		"origin_not_allowed, and one beyond the %d that you may have open at once a 429 stream_limit_reached.",
		int(streams.CheckEvery.Seconds()), change, events.Kept, events.Lagged, events.UnknownID, streams.SessionEnded,
		api.ShuttingDown, streams.MaxPerUser)
}
