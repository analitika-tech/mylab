// Package events is the master's event broker (DESIGN §7.3): the services
// publish what changes in a project once the change has committed, and the
// streams that subscribe send it on, each to a subscriber who holds the
// event's permission in its project when it's sent. The broker is in
// process, and keeps the latest events, so that a stream can resume where
// its client left off.
//
// Each package declares the types of its events with NewType, with the
// permission that they need and the Go type of their data, and publishes
// them from its write transactions with Type.Publish. The broker numbers
// the events as it publishes them: an event's ID is the broker's epoch, a
// random string chosen at startup, and the event's number, which goes up by
// one per event. A stream subscribes with a filter, and with the ID of the
// last event that its client got, if any; it reads the kept events after
// that one, and then the live ones. A subscription that falls behind, or
// that resumes from an ID whose next events the broker doesn't have, misses
// events: it gets a reset, after which it's live, and its client fetches
// the state again.
package events

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

const (
	// Kept is how many of the latest events the broker keeps, for the
	// streams that resume.
	Kept = 2048
	// Buffered is how many events a subscription holds that its stream
	// hasn't read yet. When it holds that many, it lags.
	Buffered = 256
)

// The reasons of a reset.
const (
	// Lagged is the reset of a subscription that fell behind: it missed
	// the events that came while it held Buffered events.
	Lagged = "lagged"
	// UnknownID is the reset of a subscription that resumes from an ID
	// whose next events the broker doesn't have: an ID of another epoch,
	// such as one from before the master restarted, an ID older than the
	// kept events, or one that the broker never gave.
	UnknownID = "unknown_id"
)

// Event is a change in a project, as the broker publishes it.
type Event struct {
	// ID is the event's ID, <epoch>-<number>, such as k3f9a2qd-1842,
	// which the broker gives it.
	ID string
	// Type is the event's type, such as playbook_run.updated.
	Type string
	// ProjectID is the project in which the change happened, or "" for a
	// platform event, which PublishPlatform publishes.
	ProjectID string
	// Permission is what a subscriber must hold in the project to get the
	// event (DESIGN §7.3).
	Permission rbac.Permission
	// Data is the event's data in JSON: the resource that changed, as the
	// API shows it.
	Data json.RawMessage
	// Time is when the broker published the event.
	Time time.Time
}

// Type is a type of event, whose data is a D. Packages declare their types
// with NewType, as package variables, and publish events of them with
// Publish.
type Type[D any] struct {
	name       string
	permission rbac.Permission
}

// TypeInfo describes a declared type of event.
type TypeInfo struct {
	// Name is the type's name, such as playbook_run.updated.
	Name string
	// Permission is what a subscriber must hold in an event's project to
	// get it.
	Permission rbac.Permission
	// Data is the Go type of the events' data.
	Data reflect.Type
}

// The declared types of events, by name.
var (
	typesMu sync.Mutex
	types   = map[string]TypeInfo{}
)

// typeName matches the names of the types of events: resource.change in
// snake_case, such as playbook_run.updated. The events that a stream sends
// of its own, such as reset and closed, have names without a dot.
var typeName = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

// NewType declares the type of event with the name, such as
// playbook_run.updated, whose events need the project permission p, and
// whose data is a D: the resource that changed, as the API shows it.
// Packages declare their types as package variables, so that every type is
// declared before the master serves.
//
// It panics when the name isn't resource.change in snake_case, or is
// declared already, when p isn't a project permission of the catalog, and
// when a D could hold a secret value (FND-01): when it has a secret.Value,
// through fields, elements and pointers, even in an unexported field or in
// one that JSON skips, or an interface, which could hold one. The data of
// an event never holds a secret, not even redacted.
func NewType[D any](name string, p rbac.Permission) Type[D] {
	data := reflect.TypeFor[D]()
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("events: the event type %s: %s", name, fmt.Sprintf(format, args...)))
	}
	if !typeName.MatchString(name) {
		fail("the name isn't resource.change in snake_case")
	}
	if def, ok := rbac.Lookup(p); !ok || def.Scope != rbac.ScopeProject {
		fail("%q isn't a project permission of the catalog", p)
	}
	if path, what := secretIn(data); what != "" {
		fail("its data, of type %v, could hold a secret value: %s is %s", data, path, what)
	}
	typesMu.Lock()
	defer typesMu.Unlock()
	if _, ok := types[name]; ok {
		fail("it's declared already")
	}
	types[name] = TypeInfo{Name: name, Permission: p, Data: data}
	return Type[D]{name: name, permission: p}
}

// Types returns the declared types of events, in the order of their names.
func Types() []TypeInfo {
	typesMu.Lock()
	defer typesMu.Unlock()
	infos := make([]TypeInfo, 0, len(types))
	for _, info := range types {
		infos = append(infos, info)
	}
	slices.SortFunc(infos, func(a, b TypeInfo) int { return strings.Compare(a.Name, b.Name) })
	return infos
}

// secretType is the type of secret values.
var secretType = reflect.TypeFor[secret.Value]()

// secretIn returns where a value of the type t could hold a secret value,
// as a path from data, such as data.Owner.Token, and what's there: "a
// secret.Value", or "an interface", which could hold one. It returns "", ""
// when a value of t can't hold one. It looks into every field, the
// unexported ones too, and into pointers, slices, arrays and maps, keys
// included.
func secretIn(t reflect.Type) (path, what string) {
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type, path string) (string, string)
	walk = func(t reflect.Type, path string) (string, string) {
		if t == secretType {
			return path, "a secret.Value"
		}
		if seen[t] {
			return "", ""
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Interface:
			return path, "an interface"
		case reflect.Pointer:
			return walk(t.Elem(), path)
		case reflect.Slice, reflect.Array:
			return walk(t.Elem(), path+"[]")
		case reflect.Map:
			if p, w := walk(t.Key(), path+"{key}"); w != "" {
				return p, w
			}
			return walk(t.Elem(), path+"[]")
		case reflect.Struct:
			for i := range t.NumField() {
				f := t.Field(i)
				if p, w := walk(f.Type, path+"."+f.Name); w != "" {
					return p, w
				}
			}
		}
		return "", ""
	}
	return walk(t, "data")
}

// Name returns the type's name.
func (t Type[D]) Name() string {
	return t.name
}

// Permission returns the permission that a subscriber must hold in an
// event's project to get it.
func (t Type[D]) Permission() rbac.Permission {
	return t.permission
}

// Publish publishes an event of the type in the project with the ID, with
// data, through b, once the write transaction that ctx is in commits: when
// the transaction rolls back, nothing is published. It returns an error,
// which should roll the transaction back, when ctx isn't in a write
// transaction, when the project ID is "", and when data doesn't marshal to
// JSON, which it does at once.
func (t Type[D]) Publish(ctx context.Context, b *Broker, projectID string, data D) error {
	if t.name == "" {
		return errors.New("events: publish of an undeclared type: declare it with NewType")
	}
	if projectID == "" {
		return fmt.Errorf("events: a %s event without a project", t.name)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("events: the data of a %s event: %w", t.name, err)
	}
	ev := Event{Type: t.name, ProjectID: projectID, Permission: t.permission, Data: raw}
	if err := store.AfterCommit(ctx, func() { b.publish(ev) }); err != nil {
		return fmt.Errorf("events: publish a %s event: %w", t.name, err)
	}
	return nil
}

// PublishPlatform publishes an event of the type that's of no project, as
// Publish does: a platform note's alert (NOTE-02). The events stream never
// sends one, since no project permission covers it: the stream of its own
// kind sends it, and checks who may read it, as the alerts' stream checks
// alerts.read_all. A filter of projects never selects one.
func (t Type[D]) PublishPlatform(ctx context.Context, b *Broker, data D) error {
	if t.name == "" {
		return errors.New("events: publish of an undeclared type: declare it with NewType")
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("events: the data of a %s event: %w", t.name, err)
	}
	ev := Event{Type: t.name, Permission: t.permission, Data: raw}
	if err := store.AfterCommit(ctx, func() { b.publish(ev) }); err != nil {
		return fmt.Errorf("events: publish a %s event: %w", t.name, err)
	}
	return nil
}

// Broker publishes events to the subscriptions whose filters select them,
// and keeps the latest Kept. It's safe for concurrent use.
type Broker struct {
	epoch string

	mu sync.Mutex
	// seq is the number of the latest event: 0 before the first.
	seq uint64
	// kept holds the latest events: the one numbered n at n % Kept.
	kept [Kept]Event
	subs map[*Subscription]struct{}
}

// New returns a broker with a new epoch: random, 8 characters long.
func New() *Broker {
	return &Broker{
		// The base32 of 40 random bits, in lowercase.
		epoch: strings.ToLower(rand.Text()[:8]),
		subs:  map[*Subscription]struct{}{},
	}
}

// id returns the ID of the event with the number.
func (b *Broker) id(seq uint64) string {
	return b.epoch + "-" + strconv.FormatUint(seq, 10)
}

// publish numbers the event, keeps it, and offers it to the subscriptions.
// It never waits for a subscription: one that holds Buffered events lags
// instead.
func (b *Broker) publish(ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	ev.ID, ev.Time = b.id(b.seq), time.Now()
	b.kept[b.seq%Kept] = ev
	for s := range b.subs {
		s.offer(&ev)
	}
}

// Filter selects events: those in any of the projects of ProjectIDs, when
// it has any, whose types start with any of TypePrefixes, when it has any,
// such as playbook_run. for the events of playbook runs.
type Filter struct {
	ProjectIDs   []string
	TypePrefixes []string
}

// Subscribe returns a subscription to the events that f selects that the
// broker publishes from now on.
//
// With a lastEventID, the ID of the last event that a stream's client got,
// the subscription delivers the kept events after that one that f selects
// first, when the ID is of the broker's epoch, and the broker keeps every
// event after it. Otherwise, it delivers a reset first, UnknownID.
//
// The stream must close the subscription when it ends.
func (b *Broker) Subscribe(f Filter, lastEventID string) *Subscription {
	s := &Subscription{b: b, prefixes: slices.Clone(f.TypePrefixes), events: make(chan Event, Buffered)}
	if len(f.ProjectIDs) > 0 {
		s.projects = make(map[string]bool, len(f.ProjectIDs))
		for _, id := range f.ProjectIDs {
			s.projects[id] = true
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if lastEventID != "" {
		if after, ok := b.resumable(lastEventID); ok {
			for seq := after + 1; seq <= b.seq; seq++ {
				if ev := &b.kept[seq%Kept]; s.selects(ev) {
					s.replay = append(s.replay, *ev)
				}
			}
		} else {
			s.reset, s.resetSeq = UnknownID, b.seq
		}
	}
	b.subs[s] = struct{}{}
	return s
}

// resumable returns the number of the event with the ID, when the ID is one
// that the broker gives, of its epoch, and the broker keeps every event
// after it. That's the case for the ID of the event just older than the
// kept ones too, and for the ID numbered 0 until the broker drops its first
// event.
func (b *Broker) resumable(id string) (uint64, bool) {
	epoch, n, ok := strings.Cut(id, "-")
	if !ok || epoch != b.epoch {
		return 0, false
	}
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || strconv.FormatUint(seq, 10) != n || seq > b.seq || b.seq-seq > Kept {
		return 0, false
	}
	return seq, true
}

// Subscriptions returns how many subscriptions are open: those that the
// streams haven't closed yet.
func (b *Broker) Subscriptions() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Subscription is a stream's subscription to the events that its filter
// selects. Its stream reads it with Next, and closes it with Close.
type Subscription struct {
	b *Broker
	// projects are the projects of the events that the filter selects,
	// and prefixes the prefixes of their types: nil for any.
	projects map[string]bool
	prefixes []string
	// events holds the live events that the stream hasn't read yet.
	events chan Event

	// The fields below are guarded by b.mu. lagged is set when the
	// subscription missed a live event. reset is the reason of the reset
	// to deliver before the rest, if any, of the events up to the one
	// numbered resetSeq, and replay holds the kept events to deliver
	// before the live ones.
	lagged   bool
	reset    string
	resetSeq uint64
	replay   []Event
}

// Message is what a subscription delivers: an event, or a reset.
type Message struct {
	// Event is the event. A reset has only an ID, from which a client
	// resumes once it has fetched the state again: the subscription
	// delivers none of the events up to that one, and the later ones
	// live.
	Event
	// Reset is the reason of a reset, Lagged or UnknownID, and "" for an
	// event. A reset says that the subscription missed events, so its
	// client must fetch the state again. The events after it are live.
	Reset string
}

// Next returns the subscription's next message: the reset of a
// subscription that missed events, the kept events to replay, and then the
// live events. When there's none, it waits for one until ctx is done, and
// then returns ctx's cause.
//
// A subscription that lags drops the events that it holds too, and
// delivers the reset next: its client fetches the state again, which the
// events that it held changed.
func (s *Subscription) Next(ctx context.Context) (Message, error) {
	if m, ok := s.pending(); ok {
		return m, nil
	}
	select {
	case ev := <-s.events:
		return Message{Event: ev}, nil
	case <-ctx.Done():
		return Message{}, context.Cause(ctx)
	}
}

// pending returns the message that comes before the live events, if any:
// a reset, or an event to replay.
func (s *Subscription) pending() (Message, bool) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	switch {
	case s.lagged:
		for len(s.events) > 0 {
			<-s.events
		}
		s.lagged, s.reset, s.replay = false, "", nil
		return Message{Event: Event{ID: s.b.id(s.b.seq)}, Reset: Lagged}, true
	case s.reset != "":
		m := Message{Event: Event{ID: s.b.id(s.resetSeq)}, Reset: s.reset}
		s.reset = ""
		return m, true
	case len(s.replay) > 0:
		ev := s.replay[0]
		s.replay = s.replay[1:]
		return Message{Event: ev}, true
	}
	return Message{}, false
}

// Close ends the subscription: the broker forgets it. It may be called more
// than once.
func (s *Subscription) Close() {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	delete(s.b.subs, s)
}

// offer offers the event to the subscription, when its filter selects it.
// It never waits: a subscription that holds Buffered events lags instead,
// and misses the events until its stream reads the reset. b.mu is held.
func (s *Subscription) offer(ev *Event) {
	if s.lagged || !s.selects(ev) {
		return
	}
	select {
	case s.events <- *ev:
	default:
		s.lagged = true
	}
}

// selects reports whether the subscription's filter selects the event.
func (s *Subscription) selects(ev *Event) bool {
	return (s.projects == nil || s.projects[ev.ProjectID]) &&
		(len(s.prefixes) == 0 || slices.ContainsFunc(s.prefixes, func(p string) bool {
			return strings.HasPrefix(ev.Type, p)
		}))
}
