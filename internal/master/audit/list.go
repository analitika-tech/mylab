package audit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// maxID sorts after every ID: List starts before it when it starts at the
// newest event.
const maxID = "ffffffff-ffff-ffff-ffff-ffffffffffff"

// Filter selects audit events. The zero Filter selects every event, and
// each field that's set narrows the selection.
type Filter struct {
	// ProjectID selects the project's events.
	ProjectID string
	// ActorType and ActorID select the events of an actor, or of a type of
	// actors.
	ActorType ActorType
	ActorID   string
	// ActionPrefix selects the events whose action starts with it, such as
	// auth. or user.password_.
	ActionPrefix string
	// TargetType and TargetID select the events about a target, or about a
	// type of targets.
	TargetType, TargetID string
	// Outcome selects the events with the outcome.
	Outcome Outcome
	// Since and Until select the events that occurred from Since, and
	// before Until.
	Since, Until time.Time
}

// Entry is a recorded audit event.
type Entry struct {
	ID        string
	Time      time.Time
	Actor     Actor
	ProjectID string
	Action    Action
	// TargetType and TargetID name what the action was done to, when the
	// event names it.
	TargetType, TargetID string
	Outcome              Outcome
	// IP is the client's IP address, and UserAgent its User-Agent, when a
	// request recorded the event.
	IP, UserAgent string
	// Details is the JSON object of the event's details.
	Details json.RawMessage
}

// List returns up to limit of the events that f selects, newest first: in
// the reverse order of their recording. It starts at the newest event when
// after is "", and otherwise after the event with that ID, the last of the
// previous page (api.ListParams.After).
func (r *Recorder) List(ctx context.Context, f Filter, after string, limit int) ([]Entry, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("audit: list with limit %d", limit)
	}
	if after != "" && !ids.Valid(after) {
		return nil, errors.New("audit: list after an invalid ID")
	}
	before := cmp.Or(after, maxID)
	q := r.db.Read()
	var rows []queries.AuditEvent
	var err error
	if f.ProjectID != "" {
		rows, err = q.ListProjectAuditEvents(ctx, queries.ListProjectAuditEventsParams{
			ProjectID:    &f.ProjectID,
			BeforeID:     before,
			ActorType:    nullable(string(f.ActorType)),
			ActorID:      nullable(f.ActorID),
			ActionPrefix: nullable(f.ActionPrefix),
			TargetType:   nullable(f.TargetType),
			TargetID:     nullable(f.TargetID),
			Outcome:      nullable(string(f.Outcome)),
			Since:        nullableTime(f.Since),
			Until:        nullableTime(f.Until),
			RowLimit:     int64(limit),
		})
	} else {
		rows, err = q.ListAuditEvents(ctx, queries.ListAuditEventsParams{
			BeforeID:     before,
			ActorType:    nullable(string(f.ActorType)),
			ActorID:      nullable(f.ActorID),
			ActionPrefix: nullable(f.ActionPrefix),
			TargetType:   nullable(f.TargetType),
			TargetID:     nullable(f.TargetID),
			Outcome:      nullable(string(f.Outcome)),
			Since:        nullableTime(f.Since),
			Until:        nullableTime(f.Until),
			RowLimit:     int64(limit),
		})
	}
	if err != nil {
		return nil, fmt.Errorf("audit: list events: %w", err)
	}
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = entryOf(row)
	}
	return entries, nil
}

// entryOf returns the event that a row stores.
func entryOf(row queries.AuditEvent) Entry {
	return Entry{
		ID:   row.ID,
		Time: store.TimeFromDB(row.OccurredAt),
		Actor: Actor{
			Type:    ActorType(row.ActorType),
			ID:      deref(row.ActorID),
			Email:   deref(row.ActorEmail),
			TokenID: deref(row.ActorTokenID),
		},
		ProjectID:  deref(row.ProjectID),
		Action:     Action(row.Action),
		TargetType: deref(row.TargetType),
		TargetID:   deref(row.TargetID),
		Outcome:    Outcome(row.Outcome),
		IP:         deref(row.Ip),
		UserAgent:  deref(row.UserAgent),
		Details:    json.RawMessage(row.Details),
	}
}

// Target is what events are about: a type, such as variable, and an ID.
type Target struct {
	Type, ID string
}

// About returns up to limit of the successful events about the targets,
// newest first, as List orders them: from the newest when after is "", and
// otherwise from the one after the event with that ID. They're the events
// of the project, or of every project and of none for "". A note's timeline
// (NOTE-03) is the events about the note and about the resources that it
// references, which the retention job deletes as it does every event.
func (r *Recorder) About(ctx context.Context, projectID string, targets []Target, after string, limit int) ([]Entry, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("audit: list with limit %d", limit)
	}
	if after != "" && !ids.Valid(after) {
		return nil, errors.New("audit: list after an invalid ID")
	}
	before := cmp.Or(after, maxID)
	q := r.db.Read()
	var rows []queries.AuditEvent
	// Each target's newest events, through the index of the targets: the
	// newest limit of them all are among them.
	for _, t := range targets {
		var got []queries.AuditEvent
		var err error
		if projectID != "" {
			got, err = q.ListProjectTargetAuditEvents(ctx, queries.ListProjectTargetAuditEventsParams{
				ProjectID: &projectID, TargetType: &t.Type, TargetID: &t.ID, BeforeID: before, RowLimit: int64(limit),
			})
		} else {
			got, err = q.ListTargetAuditEvents(ctx, queries.ListTargetAuditEventsParams{
				TargetType: &t.Type, TargetID: &t.ID, BeforeID: before, RowLimit: int64(limit),
			})
		}
		if err != nil {
			return nil, fmt.Errorf("audit: list the events about the %s %s: %w", t.Type, t.ID, err)
		}
		rows = append(rows, got...)
	}
	slices.SortFunc(rows, func(a, b queries.AuditEvent) int { return strings.Compare(b.ID, a.ID) })
	rows = slices.CompactFunc(rows, func(a, b queries.AuditEvent) bool { return a.ID == b.ID })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = entryOf(row)
	}
	return entries, nil
}

// nullable returns s as an optional filter: "" is NULL, which doesn't
// filter.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableTime is nullable for a time: the zero time is NULL.
func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return store.TimeToDB(t)
}

// deref returns the value of a nullable column: NULL is "".
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
