package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// event returns an event of the type in the project, whose data is n.
func event(typ, projectID string, n int) events.Event {
	return events.Event{Type: typ, ProjectID: projectID, Permission: rbac.ProjectRead, Data: json.RawMessage(strconv.Itoa(n))}
}

// publish publishes n events of thing.changed in the project p, whose data
// are their numbers, from the broker's next one.
func publish(b *events.Broker, n int) {
	for range n {
		b.PublishNow(event("thing.changed", "p", 0))
	}
}

// id returns the ID of the broker's event with the number.
func id(b *events.Broker, seq int) string {
	return b.Epoch() + "-" + strconv.Itoa(seq)
}

// next returns the subscription's next message, which it must have.
func next(t *testing.T, sub *events.Subscription) events.Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m, err := sub.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return m
}

// checkNone fails the test when the subscription has a message. It's for
// a synctest bubble, whose clock moves at once.
func checkNone(t *testing.T, sub *events.Subscription) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if m, err := sub.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Next = %+v, %v, want none", m, err)
	}
}

// checkEvents fails the test unless the subscription's next messages are
// the events with the numbers, in order, and then none.
func checkEvents(t *testing.T, b *events.Broker, sub *events.Subscription, seqs ...int) {
	t.Helper()
	for _, seq := range seqs {
		if m := next(t, sub); m.Reset != "" || m.ID != id(b, seq) {
			t.Fatalf("Next = %s %s, want the event %s", m.ID, m.Reset, id(b, seq))
		}
	}
	checkNone(t, sub)
}

// checkReset fails the test unless the subscription's next message is a
// reset for the reason, at the event with the number.
func checkReset(t *testing.T, b *events.Broker, sub *events.Subscription, reason string, seq int) {
	t.Helper()
	m := next(t, sub)
	if m.Reset != reason || m.ID != id(b, seq) {
		t.Fatalf("Next = %q %q, want a reset %q at %s", m.ID, m.Reset, reason, id(b, seq))
	}
	if m.Type != "" || m.ProjectID != "" || m.Data != nil {
		t.Errorf("the reset is %+v, want only an ID", m)
	}
}

func seqs(from, to int) []int {
	var s []int
	for seq := from; seq <= to; seq++ {
		s = append(s, seq)
	}
	return s
}

// A broker's epoch is random: 8 characters of lowercase base32. Its events'
// IDs are <epoch>-<number>, from 1, and each has the time when it was
// published.
func TestIDs(t *testing.T) {
	epochs := map[string]bool{}
	for range 100 {
		b := events.New()
		if !regexp.MustCompile(`^[a-z2-7]{8}$`).MatchString(b.Epoch()) {
			t.Fatalf("epoch %q, want 8 characters of [a-z2-7]", b.Epoch())
		}
		epochs[b.Epoch()] = true
	}
	if len(epochs) != 100 {
		t.Errorf("%d epochs of 100 brokers, want 100", len(epochs))
	}
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		defer sub.Close()
		time.Sleep(time.Hour)
		publish(b, 2)
		for seq := 1; seq <= 2; seq++ {
			if m := next(t, sub); m.ID != id(b, seq) || !m.Time.Equal(time.Now()) {
				t.Errorf("event %d: %s at %v, want %s at %v", seq, m.ID, m.Time, id(b, seq), time.Now())
			}
		}
	})
}

// Every subscription gets every event, once and in order, however many
// there are; one that doesn't read its events lags instead of holding the
// publisher up: it gets a reset at the latest event, and then the live
// events.
func TestFanOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const readers, n = 1000, 3 * events.Buffered
		b := events.New()
		stalled := b.Subscribe(events.Filter{}, "")
		defer stalled.Close()
		ctx, cancel := context.WithCancel(t.Context())
		got := make([][]events.Message, readers)
		var wg sync.WaitGroup
		for i := range readers {
			sub := b.Subscribe(events.Filter{}, "")
			wg.Go(func() {
				defer sub.Close()
				for {
					m, err := sub.Next(ctx)
					if err != nil {
						return
					}
					got[i] = append(got[i], m)
				}
			})
		}
		for seq := 1; seq <= n; seq++ {
			b.PublishNow(event("thing.changed", "p", seq))
			// The readers catch up, so that none lags.
			if seq%(events.Buffered/2) == 0 {
				synctest.Wait()
			}
		}
		synctest.Wait()
		cancel()
		wg.Wait()
		for i, msgs := range got {
			if len(msgs) != n {
				t.Fatalf("reader %d got %d messages, want %d", i, len(msgs), n)
			}
			for j, m := range msgs {
				if m.Reset != "" || m.ID != id(b, j+1) || string(m.Data) != strconv.Itoa(j+1) {
					t.Fatalf("reader %d's message %d is %s %s %s, want the event %s", i, j, m.ID, m.Reset, m.Data, id(b, j+1))
				}
			}
		}

		checkReset(t, b, stalled, events.Lagged, n)
		publish(b, 1)
		checkEvents(t, b, stalled, n+1)
	})
}

// A subscription that lags drops the events that it holds, and those to
// replay, for the reset, after which it's live.
func TestLagged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		publish(b, 10)
		sub := b.Subscribe(events.Filter{}, id(b, 2))
		defer sub.Close()
		if m := next(t, sub); m.ID != id(b, 3) {
			t.Fatalf("Next = %s, want %s", m.ID, id(b, 3))
		}
		publish(b, events.Buffered+1)
		checkReset(t, b, sub, events.Lagged, 11+events.Buffered)
		publish(b, 2)
		checkEvents(t, b, sub, 12+events.Buffered, 13+events.Buffered)
	})
}

// A subscription holds up to 256 events (DESIGN §3): with one more, it
// lags.
func TestBuffered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		defer sub.Close()
		publish(b, 256)
		checkEvents(t, b, sub, seqs(1, 256)...)
		publish(b, 257)
		checkReset(t, b, sub, events.Lagged, 513)
		checkNone(t, sub)
	})
}

// A subscription that resumes from the ID of a kept event gets the kept
// events after it that its filter selects, once each, and then the live
// ones.
func TestResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		publish(b, 10)
		for _, c := range []struct {
			from int
			want []int
		}{
			{4, seqs(5, 10)},
			{0, seqs(1, 10)},
			{9, []int{10}},
			{10, nil},
		} {
			sub := b.Subscribe(events.Filter{}, id(b, c.from))
			checkEvents(t, b, sub, c.want...)
			sub.Close()
		}

		sub := b.Subscribe(events.Filter{}, id(b, 4))
		defer sub.Close()
		publish(b, 2)
		checkEvents(t, b, sub, seqs(5, 12)...)
	})
}

// A subscription resumes from the ID of the event just older than the kept
// ones, and from no older one: it gets a reset.
func TestResumeKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		publish(b, events.Kept+5)
		oldest := b.Subscribe(events.Filter{}, id(b, 5))
		defer oldest.Close()
		checkEvents(t, b, oldest, seqs(6, events.Kept+5)...)
		older := b.Subscribe(events.Filter{}, id(b, 4))
		defer older.Close()
		checkReset(t, b, older, events.UnknownID, events.Kept+5)
		checkNone(t, older)
	})
}

// A subscription that resumes from an ID that the broker didn't give, or
// that's of another epoch, as from before the master restarted, gets a
// reset at the latest event first, and then the live events.
func TestResumeUnknown(t *testing.T) {
	other := events.New().Epoch()
	for _, c := range []struct {
		name string
		id   func(epoch string) string
	}{
		{"another epoch", func(string) string { return other + "-5" }},
		{"another epoch, in uppercase", func(e string) string { return strings.ToUpper(e) + "-5" }},
		{"a later event", func(e string) string { return e + "-11" }},
		{"the largest number", func(e string) string { return e + "-" + strconv.FormatUint(math.MaxUint64, 10) }},
		{"an epoch alone", func(e string) string { return e }},
		{"no number", func(e string) string { return e + "-" }},
		{"a leading zero", func(e string) string { return e + "-05" }},
		{"a sign", func(e string) string { return e + "-+5" }},
		{"a space", func(e string) string { return e + "- 5" }},
		{"a negative number", func(e string) string { return e + "--5" }},
		{"two numbers", func(e string) string { return e + "-5-5" }},
		{"an overflow", func(e string) string { return e + "-18446744073709551621" }},
		{"no epoch", func(string) string { return "-5" }},
		{"garbage", func(string) string { return "garbage" }},
	} {
		synctest.Test(t, func(t *testing.T) {
			b := events.New()
			if b.Epoch() == other {
				t.Skip("the brokers have the same epoch")
			}
			publish(b, 10)
			sub := b.Subscribe(events.Filter{}, c.id(b.Epoch()))
			defer sub.Close()
			checkReset(t, b, sub, events.UnknownID, 10)
			publish(b, 1)
			checkEvents(t, b, sub, 11)
		})
	}

	// Before the first event, the reset is at 0, from which a later
	// subscription resumes.
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		sub := b.Subscribe(events.Filter{}, other+"-5")
		defer sub.Close()
		checkReset(t, b, sub, events.UnknownID, 0)
		publish(b, 1)
		checkEvents(t, b, sub, 1)
		resumed := b.Subscribe(events.Filter{}, id(b, 0))
		defer resumed.Close()
		checkEvents(t, b, resumed, 1)
	})
}

// A subscription gets the events of its filter's projects whose types
// start with one of its prefixes, live and replayed.
func TestFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		all := b.Subscribe(events.Filter{}, "")
		defer all.Close()
		f := events.Filter{ProjectIDs: []string{"a", "b"}, TypePrefixes: []string{"run.", "server.upd"}}
		live := b.Subscribe(f, "")
		defer live.Close()
		var want []int
		seq := 0
		for _, projectID := range []string{"a", "b", "c", "ab", ""} {
			for _, typ := range []string{"run.started", "run.updated", "server.updated", "server.deleted", "runner.started", "servers.updated", "run"} {
				seq++
				b.PublishNow(events.Event{Type: typ, ProjectID: projectID, Permission: rbac.ProjectRead})
				if (projectID == "a" || projectID == "b") && (strings.HasPrefix(typ, "run.") || typ == "server.updated") {
					want = append(want, seq)
				}
			}
		}
		if len(want) != 6 {
			t.Fatalf("the test wants %v", want)
		}
		checkEvents(t, b, live, want...)
		checkEvents(t, b, all, seqs(1, seq)...)
		replayed := b.Subscribe(f, id(b, 0))
		defer replayed.Close()
		checkEvents(t, b, replayed, want...)
		byProject := b.Subscribe(events.Filter{ProjectIDs: []string{"c"}}, id(b, 0))
		defer byProject.Close()
		checkEvents(t, b, byProject, seqs(15, 21)...)
		byType := b.Subscribe(events.Filter{TypePrefixes: []string{"server.deleted"}}, id(b, 0))
		defer byType.Close()
		checkEvents(t, b, byType, 4, 11, 18, 25, 32)
	})
}

// Next waits for a message until its context is done, and then returns the
// context's cause.
func TestNextDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		defer sub.Close()
		cause := errors.New("the stream ended")
		ctx, cancel := context.WithCancelCause(t.Context())
		go func() {
			time.Sleep(time.Minute)
			cancel(cause)
		}()
		if _, err := sub.Next(ctx); !errors.Is(err, cause) {
			t.Errorf("Next = %v, want %v", err, cause)
		}
		if time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) != time.Minute {
			t.Errorf("Next returned at %v, want a minute in", time.Now())
		}
	})
}

// A closed subscription gets no more events, no longer counts among the
// broker's, and may be closed again.
func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		other := b.Subscribe(events.Filter{}, "")
		defer other.Close()
		if n := b.Subscriptions(); n != 2 {
			t.Errorf("Subscriptions = %d, want 2", n)
		}
		publish(b, 1)
		sub.Close()
		sub.Close()
		if n := b.Subscriptions(); n != 1 {
			t.Errorf("Subscriptions = %d after Close, want 1", n)
		}
		publish(b, 1)
		checkEvents(t, b, sub, 1)
	})
}

// runData is the data of the tests' event types.
type runData struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// The tests' types of events. Like the packages' types, they're declared
// once, as package variables: a test that runs again, as with -count,
// couldn't declare them again.
var (
	aType       = events.NewType[runData]("evtest_a.updated", rbac.ProjectRead)
	_           = events.NewType[struct{ N int }]("evtest_z.updated", rbac.ServersRead)
	publishType = events.NewType[runData]("evtest_publish.updated", rbac.ServersRead)
	invalidType = events.NewType[runData]("evtest_invalid.updated", rbac.ProjectRead)
	nanType     = events.NewType[struct{ F float64 }]("evtest_nan.updated", rbac.ProjectRead)
	// A valid name, and data without secret values, which TestNewType
	// finds declared.
	_ = events.NewType[runData]("evtest_2nd_run.up_dated2", rbac.ProjectRead)
	_ = events.NewType[tree]("evtest_tree.updated", rbac.ProjectRead)
	_ = events.NewType[withoutSecrets]("evtest_without_secrets.updated", rbac.ProjectRead)
	_ = events.NewType[[]runData]("evtest_runs.updated", rbac.ProjectRead)
)

// A declared type has its name and permission, and Types lists it with
// its data's type, in the order of the names.
func TestNewType(t *testing.T) {
	if aType.Name() != "evtest_a.updated" || aType.Permission() != rbac.ProjectRead {
		t.Errorf("the type is %s, under %s, want evtest_a.updated under %s", aType.Name(), aType.Permission(), rbac.ProjectRead)
	}
	infos := events.Types()
	if !slices.IsSortedFunc(infos, func(a, b events.TypeInfo) int { return strings.Compare(a.Name, b.Name) }) {
		t.Errorf("Types = %v, want them in the order of their names", infos)
	}
	want := map[string]events.TypeInfo{}
	for _, info := range []events.TypeInfo{
		{Name: "evtest_a.updated", Permission: rbac.ProjectRead, Data: reflect.TypeFor[runData]()},
		{Name: "evtest_z.updated", Permission: rbac.ServersRead, Data: reflect.TypeFor[struct{ N int }]()},
		{Name: "evtest_2nd_run.up_dated2", Permission: rbac.ProjectRead, Data: reflect.TypeFor[runData]()},
		{Name: "evtest_tree.updated", Permission: rbac.ProjectRead, Data: reflect.TypeFor[tree]()},
		{Name: "evtest_without_secrets.updated", Permission: rbac.ProjectRead, Data: reflect.TypeFor[withoutSecrets]()},
		{Name: "evtest_runs.updated", Permission: rbac.ProjectRead, Data: reflect.TypeFor[[]runData]()},
	} {
		want[info.Name] = info
	}
	for _, info := range infos {
		if w, ok := want[info.Name]; ok {
			if info != w {
				t.Errorf("Types has %+v, want %+v", info, w)
			}
			delete(want, info.Name)
		}
	}
	if len(want) > 0 {
		t.Errorf("Types = %v, without %v", infos, want)
	}
}

// panics returns the value of the panic of f, as a string, or "" when f
// returns.
func panics(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

// A type's name is resource.change in snake_case, declared once, and its
// permission is a project permission of the catalog.
func TestNewTypeInvalid(t *testing.T) {
	for _, name := range []string{
		"", "run", "run.", ".updated", "run..updated", "run.updated.now", "Run.updated", "run.Updated",
		"1run.updated", "run.1updated", "_run.updated", "run._updated", "run-x.updated", "run.up-dated",
		" run.updated", "run.updated ", "run.updated\n", "run.updatéd",
	} {
		msg := panics(func() { events.NewType[runData](name, rbac.ProjectRead) })
		if want := "events: the event type " + name + ": the name isn't resource.change in snake_case"; msg != want {
			t.Errorf("NewType(%q) panics with %q, want %q", name, msg, want)
		}
	}
	if msg := panics(func() { events.NewType[runData]("evtest_a.updated", rbac.ServersRead) }); !strings.HasSuffix(msg, ": it's declared already") {
		t.Errorf("NewType of a declared type panics with %q, want it declared already", msg)
	}
	for _, p := range []rbac.Permission{"", rbac.UsersRead, rbac.ProjectsCreate, "projects.fly"} {
		msg := panics(func() { events.NewType[runData]("evtest_permission.updated", p) })
		if want := fmt.Sprintf("events: the event type evtest_permission.updated: %q isn't a project permission of the catalog", p); msg != want {
			t.Errorf("NewType under %q panics with %q, want %q", p, msg, want)
		}
	}
}

type (
	withSecret struct{ ID, Token secret.Value }
	unexported struct{ token secret.Value } //nolint:unused // Only NewType looks at it, to refuse it.
	skipped    struct {
		Token secret.Value `json:"-"`
	}
	pointer       struct{ Token *secret.Value }
	nested        struct{ Owner struct{ Key *withSecret } }
	embedded      struct{ withSecret }
	inSlice       struct{ Tokens []secret.Value }
	inArray       struct{ Tokens [2]secret.Value }
	mapKey        struct{ Tokens map[secret.Value]bool }
	mapValue      struct{ Tokens map[string][]*secret.Value }
	withAny       struct{ Extra any }
	withInterface struct{ Name fmt.Stringer }
	chain         struct {
		Next  *chain
		Token secret.Value
	}
	tree struct {
		Name     string
		Children []tree
		Parent   *tree
		Index    map[string]*tree
	}
	withoutSecrets struct {
		At    time.Time
		Raw   json.RawMessage
		N     *int
		Tags  map[string][]string
		Owner runData
		Run   *runData
	}
)

// A type's data can't hold a secret value: a type whose data has one
// anywhere, or an interface, which could hold one, panics. (The types
// without one are declared above, and TestNewType finds them.)
func TestNewTypeSecret(t *testing.T) {
	for _, c := range []struct {
		declare func(name string)
		want    string
	}{
		{func(n string) { events.NewType[secret.Value](n, rbac.ProjectRead) }, "secret.Value: data is a secret.Value"},
		{func(n string) { events.NewType[*secret.Value](n, rbac.ProjectRead) }, "*secret.Value: data is a secret.Value"},
		{func(n string) { events.NewType[withSecret](n, rbac.ProjectRead) }, "events_test.withSecret: data.ID is a secret.Value"},
		{func(n string) { events.NewType[unexported](n, rbac.ProjectRead) }, "events_test.unexported: data.token is a secret.Value"},
		{func(n string) { events.NewType[skipped](n, rbac.ProjectRead) }, "events_test.skipped: data.Token is a secret.Value"},
		{func(n string) { events.NewType[pointer](n, rbac.ProjectRead) }, "events_test.pointer: data.Token is a secret.Value"},
		{func(n string) { events.NewType[nested](n, rbac.ProjectRead) }, "events_test.nested: data.Owner.Key.ID is a secret.Value"},
		{func(n string) { events.NewType[embedded](n, rbac.ProjectRead) }, "events_test.embedded: data.withSecret.ID is a secret.Value"},
		{func(n string) { events.NewType[inSlice](n, rbac.ProjectRead) }, "events_test.inSlice: data.Tokens[] is a secret.Value"},
		{func(n string) { events.NewType[inArray](n, rbac.ProjectRead) }, "events_test.inArray: data.Tokens[] is a secret.Value"},
		{func(n string) { events.NewType[mapKey](n, rbac.ProjectRead) }, "events_test.mapKey: data.Tokens{key} is a secret.Value"},
		{func(n string) { events.NewType[mapValue](n, rbac.ProjectRead) }, "events_test.mapValue: data.Tokens[][] is a secret.Value"},
		{func(n string) { events.NewType[[]withSecret](n, rbac.ProjectRead) }, "[]events_test.withSecret: data[].ID is a secret.Value"},
		{func(n string) { events.NewType[chain](n, rbac.ProjectRead) }, "events_test.chain: data.Token is a secret.Value"},
		{func(n string) { events.NewType[withAny](n, rbac.ProjectRead) }, "events_test.withAny: data.Extra is an interface"},
		{func(n string) { events.NewType[withInterface](n, rbac.ProjectRead) }, "events_test.withInterface: data.Name is an interface"},
		{func(n string) { events.NewType[any](n, rbac.ProjectRead) }, "interface {}: data is an interface"},
		{func(n string) { events.NewType[map[string]any](n, rbac.ProjectRead) }, "map[string]interface {}: data[] is an interface"},
	} {
		msg := panics(func() { c.declare("evtest_secret.updated") })
		typ, where, _ := strings.Cut(c.want, ": ")
		if want := "events: the event type evtest_secret.updated: its data, of type " + typ +
			", could hold a secret value: " + where; msg != want {
			t.Errorf("NewType panics with %q, want %q", msg, want)
		}
	}
}

// An event is published once its transaction commits, with its type's
// name and permission, its project, and its data in JSON. A transaction
// that rolls back publishes nothing.
func TestPublish(t *testing.T) {
	typ := publishType
	synctest.Test(t, func(t *testing.T) {
		db := storetest.New(t)
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		defer sub.Close()
		err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			if err := typ.Publish(ctx, b, "p1", runData{ID: "r1", Status: "running"}); err != nil {
				return err
			}
			checkNone(t, sub)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		m := next(t, sub)
		want := events.Event{
			ID: id(b, 1), Type: "evtest_publish.updated", ProjectID: "p1", Permission: rbac.ServersRead,
			Data: json.RawMessage(`{"id":"r1","status":"running"}`), Time: time.Now(),
		}
		if !reflect.DeepEqual(m, events.Message{Event: want}) {
			t.Errorf("Next = %+v, want %+v", m, want)
		}

		rollback := errors.New("roll back")
		err = db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			if err := typ.Publish(ctx, b, "p1", runData{ID: "r2"}); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("WriteTx = %v, want %v", err, rollback)
		}
		checkNone(t, sub)
	})
}

// Publish fails outside a write transaction, for an undeclared type, an
// event without a project, and data that doesn't marshal.
func TestPublishInvalid(t *testing.T) {
	typ, nan := invalidType, nanType
	synctest.Test(t, func(t *testing.T) {
		db := storetest.New(t)
		b := events.New()
		sub := b.Subscribe(events.Filter{}, "")
		defer sub.Close()
		if err := typ.Publish(t.Context(), b, "p1", runData{}); err == nil {
			t.Error("Publish outside a transaction = nil, want an error")
		}
		for name, publish := range map[string]func(ctx context.Context) error{
			"undeclared": func(ctx context.Context) error {
				return events.Type[runData]{}.Publish(ctx, b, "p1", runData{})
			},
			"without a project": func(ctx context.Context) error { return typ.Publish(ctx, b, "", runData{}) },
			"of NaN":            func(ctx context.Context) error { return nan.Publish(ctx, b, "p1", struct{ F float64 }{math.NaN()}) },
		} {
			err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
				err := publish(ctx)
				if err == nil {
					t.Errorf("Publish of an event %s = nil, want an error", name)
				}
				return err
			})
			if err == nil {
				t.Errorf("WriteTx of an event %s = nil, want an error", name)
			}
		}
		checkNone(t, sub)
	})
}

// A platform event, of no project, is published once its transaction
// commits, as a project's: a subscription of projects never gets it
// (NOTE-02).
func TestPublishPlatform(t *testing.T) {
	typ := publishType
	synctest.Test(t, func(t *testing.T) {
		db := storetest.New(t)
		b := events.New()
		all := b.Subscribe(events.Filter{}, "")
		defer all.Close()
		projects := b.Subscribe(events.Filter{ProjectIDs: []string{"p1"}}, "")
		defer projects.Close()
		err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			return typ.PublishPlatform(ctx, b, runData{ID: "r1", Status: "running"})
		})
		if err != nil {
			t.Fatal(err)
		}
		if m := next(t, all); m.ProjectID != "" || m.Type != "evtest_publish.updated" || string(m.Data) != `{"id":"r1","status":"running"}` {
			t.Errorf("Next = %+v", m)
		}
		checkNone(t, projects)
		if err := typ.PublishPlatform(t.Context(), b, runData{}); err == nil {
			t.Error("PublishPlatform outside a transaction = nil, want an error")
		}
	})
}
