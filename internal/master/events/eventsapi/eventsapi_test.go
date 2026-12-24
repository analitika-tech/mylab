package eventsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/api/ssetest"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/events/eventsapi"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// thing is the data of the tests' thing.changed events.
type thing struct {
	Name string `json:"name"`
}

// The tests' types of events, which this package's tests declare apart
// from the master's own. A viewer holds servers.read, and not logs.read.
var (
	thingChanged = events.NewType[thing]("thing.changed", rbac.ServersRead)
	lineAppended = events.NewType[[]string]("log_line.appended", rbac.LogsRead)
)

// The origin that the tests allow, besides none.
const testOrigin = "https://lab.example.com"

// logBuffer collects a log's JSON lines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// records returns the log records with the message msg.
func (l *logBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var recs []map[string]any
	for line := range strings.Lines(l.b.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			recs = append(recs, rec)
		}
	}
	return recs
}

// server is the API with the events stream, authenticated with sessions,
// and the world of its services, which log to logs.
type server struct {
	*testworld.World
	api      *api.API
	broker   *events.Broker
	sessions *auth.Service
	logs     *logBuffer
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	logs := &logBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	b := events.New()
	eventsapi.RegisterEvents(a, b, streams.New(sessions, w.RBAC, []string{testOrigin}, log), w.RBAC)
	return &server{World: w, api: a, broker: b, sessions: sessions, logs: logs}
}

// signIn returns the token of a new session of the user, and the session's
// ID.
func (s *server) signIn(t *testing.T, u users.User) (tok, sessionID string) {
	t.Helper()
	err := s.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, session, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok, sessionID = string(v.Reveal()), session.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok, sessionID
}

// publish publishes an event of the type in the project, with the data,
// from a write transaction, which commits.
func publish[D any](t *testing.T, s *server, typ events.Type[D], projectID string, data D) {
	t.Helper()
	err := s.DB.WriteTx(t.Context(), func(ctx context.Context, _ *queries.Queries) error {
		return typ.Publish(ctx, s.broker, projectID, data)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// stream is a request for the events stream, which a test serves in the
// background.
type stream struct {
	*ssetest.Conn
	// leave makes the client go away.
	leave context.CancelFunc
	// done is closed once the request has been served.
	done chan struct{}
}

// open serves a request for the events stream with the token, the query,
// such as ?project_id=…, and the headers, given as names and values, in
// the background, and waits until it streams, or has been served. It runs
// in a synctest bubble.
func (s *server) open(t *testing.T, tok, query string, header ...string) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, eventsapi.EventsPath+query, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	st := &stream{Conn: ssetest.NewConn(), leave: cancel, done: make(chan struct{})}
	go func() {
		defer close(st.done)
		// As net/http does once the request has been served.
		defer cancel()
		s.api.ServeHTTP(st.Conn, req)
	}()
	synctest.Wait()
	return st
}

// checkStreams fails the test unless the stream streams: a 200 that started
// with retry, and still goes on.
func checkStreams(t *testing.T, st *stream) {
	t.Helper()
	if st.Status() != http.StatusOK || !slices.Equal(st.Frames()[:min(1, len(st.Frames()))], []string{"retry: 3000\n\n"}) {
		t.Fatalf("the stream is a %d %q, want a 200 that starts with retry", st.Status(), st.Body())
	}
	select {
	case <-st.done:
		t.Fatalf("the stream ended: %q", st.Body())
	default:
	}
}

// checkProblem fails the test unless the request was refused with a
// problem of the status and the code, and returns the problem's errors.
func checkProblem(t *testing.T, st *stream, status int, code string) []api.ProblemError {
	t.Helper()
	<-st.done
	var p struct {
		Code   string             `json:"code"`
		Errors []api.ProblemError `json:"errors"`
	}
	if st.Status() != status || st.SentHeader().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal([]byte(st.Body()), &p) != nil || p.Code != code {
		t.Errorf("the request got %d %v %q, want a %d %s problem", st.Status(), st.SentHeader(), st.Body(), status, code)
	}
	return p.Errors
}

// checkEvents fails the test unless the stream sent the events, and no
// others.
func checkEvents(t *testing.T, st *stream, want ...ssetest.Event) {
	t.Helper()
	if got := st.Events(); !slices.Equal(got, want) {
		t.Errorf("the stream sent the events\n%+v\nwant\n%+v", got, want)
	}
}

// event returns an event of a project, as the stream sends it: the ID of
// the epoch and the number, the type, and the data, which holds the
// project's ID and the resource.
func event(epoch string, n int, typ, projectID, resource string) ssetest.Event {
	return ssetest.Event{
		ID:   epoch + "-" + itoa(n),
		Name: typ,
		Data: `{"project_id":"` + projectID + `","resource":` + resource + `}`,
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// epochOf returns the broker's epoch, from the ID of the first event that
// the stream sent.
func epochOf(t *testing.T, st *stream) string {
	t.Helper()
	evs := st.Events()
	if len(evs) == 0 {
		t.Fatal("the stream sent no event")
	}
	epoch, _, _ := strings.Cut(evs[0].ID, "-")
	return epoch
}

// A user gets the events of the projects in which they hold the events'
// permissions, as they hold them when each is sent: none from a project
// without a binding of theirs, even one that they ask for, none whose
// permission they lack, and, once their grant is revoked, none from the
// next event on, without a reconnect.
func TestEventsPermissions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner, viewer := s.User(t), s.User(t)
		a, b, c := s.Project(t, owner), s.Project(t, owner), s.Project(t, owner)
		s.Bind(t, a, viewer, rbac.ViewerRole)
		s.Bind(t, c, viewer, rbac.ViewerRole)
		ownerTok, _ := s.signIn(t, owner)
		viewerTok, _ := s.signIn(t, viewer)
		ofOwner := s.open(t, ownerTok, "")
		ofViewer := s.open(t, viewerTok, "")
		ofViewerInB := s.open(t, viewerTok, "?project_id="+b)

		publish(t, s, thingChanged, b, thing{Name: "b1"})
		publish(t, s, thingChanged, a, thing{Name: "a2"})
		publish(t, s, lineAppended, a, []string{"a3"})
		// The stream checks the permission of an event when it sends it:
		// those before the revocation have to be sent first.
		synctest.Wait()
		s.Unbind(t, a, viewer, rbac.ViewerRole)
		publish(t, s, thingChanged, a, thing{Name: "a4"})
		publish(t, s, thingChanged, c, thing{Name: "c5"})
		synctest.Wait()

		epoch := epochOf(t, ofOwner)
		checkEvents(t, ofOwner,
			event(epoch, 1, "thing.changed", b, `{"name":"b1"}`),
			event(epoch, 2, "thing.changed", a, `{"name":"a2"}`),
			event(epoch, 3, "log_line.appended", a, `["a3"]`),
			event(epoch, 4, "thing.changed", a, `{"name":"a4"}`),
			event(epoch, 5, "thing.changed", c, `{"name":"c5"}`),
		)
		checkEvents(t, ofViewer,
			event(epoch, 2, "thing.changed", a, `{"name":"a2"}`),
			event(epoch, 5, "thing.changed", c, `{"name":"c5"}`),
		)
		checkEvents(t, ofViewerInB)
		for _, st := range []*stream{ofOwner, ofViewer, ofViewerInB} {
			checkStreams(t, st)
		}
	})
}

// A platform event, of no project, such as a platform note's alert, isn't
// the events stream's: it leaves it out, and goes on (NOTE-02).
func TestEventsPlatformLeftOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner := s.User(t)
		a := s.Project(t, owner)
		tok, _ := s.signIn(t, owner)
		st := s.open(t, tok, "")
		err := s.DB.WriteTx(t.Context(), func(ctx context.Context, _ *queries.Queries) error {
			return thingChanged.PublishPlatform(ctx, s.broker, thing{Name: "platform"})
		})
		if err != nil {
			t.Fatal(err)
		}
		publish(t, s, thingChanged, a, thing{Name: "a2"})
		synctest.Wait()
		checkEvents(t, st, event(epochOf(t, st), 2, "thing.changed", a, `{"name":"a2"}`))
		checkStreams(t, st)
	})
}

// A stream whose check of an event's permission fails, as when the
// database does, ends without a closed event, so that its client
// reconnects, and resumes from the event before. The failure is logged.
func TestEventsCheckFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner := s.User(t)
		a := s.Project(t, owner)
		tok, _ := s.signIn(t, owner)
		st := s.open(t, tok, "")
		// The first event's check caches the owner's permissions: the
		// second's reads only that the project exists, which fails.
		publish(t, s, thingChanged, a, thing{Name: "1"})
		synctest.Wait()
		if err := s.DB.Close(); err != nil {
			t.Fatal(err)
		}
		// Published from a write transaction of another database: the
		// broker doesn't mind.
		err := storetest.New(t).WriteTx(t.Context(), func(ctx context.Context, _ *queries.Queries) error {
			return thingChanged.Publish(ctx, s.broker, a, thing{Name: "2"})
		})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		select {
		case <-st.done:
		default:
			t.Fatal("the stream goes on")
		}
		epoch := epochOf(t, st)
		checkEvents(t, st, event(epoch, 1, "thing.changed", a, `{"name":"1"}`))
		logged := s.logs.records(t, "SSE stream failed")
		if len(logged) != 1 {
			t.Fatalf("logged %v, want the failure", logged)
		}
		want := "eventsapi: check the permission of the event " + epoch + "-2: "
		if msg, _ := logged[0]["error"].(string); !strings.HasPrefix(msg, want) {
			t.Errorf("the failure is %q, want one that starts with %q", msg, want)
		}
	})
}

// project_id and type narrow the stream, each when given once or more: to
// the events of those projects, and to those whose type starts with one of
// the prefixes. A type that isn't a prefix of a type's name is a 422.
func TestEventsFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner := s.User(t)
		a, b, c := s.Project(t, owner), s.Project(t, owner), s.Project(t, owner)
		tok, _ := s.signIn(t, owner)
		all := s.open(t, tok, "")
		inAC := s.open(t, tok, "?project_id="+a+"&project_id="+c)
		lines := s.open(t, tok, "?type=log_line.")
		inB := s.open(t, tok, "?project_id="+b+"&type=thing.&type=log_line.appended")

		publish(t, s, thingChanged, a, thing{Name: "a1"})
		publish(t, s, lineAppended, b, []string{"b2"})
		publish(t, s, thingChanged, c, thing{Name: "c3"})
		publish(t, s, thingChanged, b, thing{Name: "b4"})
		publish(t, s, lineAppended, a, []string{"a5"})
		synctest.Wait()

		epoch := epochOf(t, all)
		a1 := event(epoch, 1, "thing.changed", a, `{"name":"a1"}`)
		b2 := event(epoch, 2, "log_line.appended", b, `["b2"]`)
		c3 := event(epoch, 3, "thing.changed", c, `{"name":"c3"}`)
		b4 := event(epoch, 4, "thing.changed", b, `{"name":"b4"}`)
		a5 := event(epoch, 5, "log_line.appended", a, `["a5"]`)
		checkEvents(t, all, a1, b2, c3, b4, a5)
		checkEvents(t, inAC, a1, c3, a5)
		checkEvents(t, lines, b2, a5)
		checkEvents(t, inB, b2, b4)

		// An empty value is one too, wherever it comes: it isn't taken for
		// the filter's absence.
		for query, location := range map[string]string{
			"?type=Thing.":                      "query.type[0]",
			"?type=thing%20changed":             "query.type[0]",
			"?type=":                            "query.type[0]",
			"?type=thing.&type=":                "query.type[1]",
			"?project_id=":                      "query.project_id[0]",
			"?project_id=&project_id=" + a:      "query.project_id[0]",
			"?project_id=" + a + "&project_id=": "query.project_id[1]",
		} {
			errs := checkProblem(t, s.open(t, tok, query), http.StatusUnprocessableEntity, "validation_failed")
			if len(errs) != 1 || errs[0].Location != location {
				t.Errorf("%s: the errors are %+v, want one at %s", query, errs, location)
			}
		}
	})
}

// A client that went away after an event, and reconnects with the event's
// ID as Last-Event-ID, gets the events after it that it may see, each
// once, and then the live ones. An ID that the stream can't resume from,
// such as one from before the master restarted, gets a reset first,
// unknown_id, whose ID is the latest event's, from which a later stream
// resumes.
func TestEventsResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner, viewer := s.User(t), s.User(t)
		a, b := s.Project(t, owner), s.Project(t, owner)
		s.Bind(t, a, viewer, rbac.ViewerRole)
		tok, _ := s.signIn(t, viewer)

		first := s.open(t, tok, "")
		publish(t, s, thingChanged, a, thing{Name: "1"})
		publish(t, s, thingChanged, a, thing{Name: "2"})
		synctest.Wait()
		epoch := epochOf(t, first)
		checkEvents(t, first,
			event(epoch, 1, "thing.changed", a, `{"name":"1"}`),
			event(epoch, 2, "thing.changed", a, `{"name":"2"}`),
		)
		first.leave()
		<-first.done

		publish(t, s, thingChanged, a, thing{Name: "3"})
		publish(t, s, thingChanged, b, thing{Name: "4"})
		publish(t, s, lineAppended, a, []string{"5"})
		publish(t, s, thingChanged, a, thing{Name: "6"})
		again := s.open(t, tok, "", "Last-Event-ID", epoch+"-2")
		publish(t, s, thingChanged, a, thing{Name: "7"})
		synctest.Wait()
		checkEvents(t, again,
			event(epoch, 3, "thing.changed", a, `{"name":"3"}`),
			event(epoch, 6, "thing.changed", a, `{"name":"6"}`),
			event(epoch, 7, "thing.changed", a, `{"name":"7"}`),
		)

		// Another epoch's ID, an ID beyond the latest event, and one without
		// an epoch.
		for _, id := range []string{"a0b1c2d3-6", epoch + "-99", "6"} {
			st := s.open(t, tok, "", "Last-Event-ID", id)
			publish(t, s, thingChanged, a, thing{Name: "live"})
			synctest.Wait()
			evs := st.Events()
			if len(evs) != 2 {
				t.Fatalf("Last-Event-ID %s: the stream sent %+v, want a reset and an event", id, evs)
			}
			_, n, _ := strings.Cut(evs[1].ID, "-")
			reset := ssetest.Event{ID: epoch + "-" + itoa(atoi(t, n)-1), Name: "reset", Data: `{"reason":"unknown_id"}`}
			if evs[0] != reset || evs[1].Name != "thing.changed" {
				t.Errorf("Last-Event-ID %s: the stream sent %+v, want %+v and the live event", id, evs, reset)
			}

			// A later stream resumes from the reset's ID.
			later := s.open(t, tok, "", "Last-Event-ID", reset.ID)
			checkEvents(t, later, evs[1])
		}
	})
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	var n int
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		t.Fatalf("the number %q: %v", s, err)
	}
	return n
}

// A stream whose session ends is closed, session_ended, at the next check,
// within a minute.
func TestEventsSessionEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		u := s.User(t)
		tok, sessionID := s.signIn(t, u)
		st := s.open(t, tok, "")
		time.Sleep(25 * time.Second)
		err := s.DB.WriteTx(testworld.Anonymous(t.Context()), func(ctx context.Context, q *queries.Queries) error {
			return s.sessions.RevokeSession(ctx, q, u.ID, sessionID, auth.ReasonRevokedByUser)
		})
		if err != nil {
			t.Fatal(err)
		}
		revoked := time.Now()
		select {
		case <-st.done:
		case <-time.After(time.Hour):
			t.Fatal("the stream goes on")
		}
		if d := time.Since(revoked); d > streams.CheckEvery {
			t.Errorf("the stream ended %v after the session, want at most %v", d, streams.CheckEvery)
		}
		checkEvents(t, st, ssetest.Event{Name: "closed", Data: `{"reason":"session_ended"}`})
		if n := s.broker.Subscriptions(); n != 0 {
			t.Errorf("%d subscriptions are open, want none", n)
		}
	})
}

// A stream's subscription is released, and its guard closed, whatever ends
// it: the client going away, or a response that can't stream, which fails
// with a 500 before the stream starts.
func TestEventsReleased(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		u := s.User(t)
		tok, _ := s.signIn(t, u)
		st := s.open(t, tok, "")
		if n := s.broker.Subscriptions(); n != 1 {
			t.Errorf("%d subscriptions are open, want 1", n)
		}
		st.leave()
		<-st.done
		synctest.Wait()
		if n := s.broker.Subscriptions(); n != 0 {
			t.Errorf("%d subscriptions are open once the client went away, want none", n)
		}

		// An httptest.ResponseRecorder can't take a write deadline. More
		// such requests than a user may have streams: none counts once it
		// has ended, which releases its guard and its subscription, each in
		// a goroutine of its own (context.AfterFunc) that synctest.Wait
		// waits for.
		for range streams.MaxPerUser + 1 {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, eventsapi.EventsPath, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			rec := httptest.NewRecorder()
			s.api.ServeHTTP(rec, req)
			cancel()
			synctest.Wait()
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("the stream that can't stream is a %d %s, want a 500", rec.Code, rec.Body)
			}
		}
		if n := s.broker.Subscriptions(); n != 0 {
			t.Errorf("%d subscriptions are open after the 500s, want none", n)
		}
		checkStreams(t, s.open(t, tok, ""))
	})
}

// A stream from a page of an origin that isn't allowed is a 403, before it
// counts. A user's stream beyond the 20 that they may have open is a 429,
// until one of theirs ends, and doesn't limit other users. A stream without
// an Origin, as from curl, isn't refused.
func TestEventsLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		u, other := s.User(t), s.User(t)
		tok, _ := s.signIn(t, u)
		otherTok, _ := s.signIn(t, other)
		for _, origin := range []string{
			"https://evil.example.com", "null", "http://lab.example.com", "https://lab.example.com.evil.example.com",
			"https://lab.example.com:8443", "https://lab.example.com/path", "lab.example.com",
		} {
			checkProblem(t, s.open(t, tok, "", "Origin", origin), http.StatusForbidden, "origin_not_allowed")
		}

		var open []*stream
		for _, origin := range []string{"", testOrigin, "HTTPS://Lab.Example.com:443"} {
			open = append(open, s.open(t, tok, "", "Origin", origin))
		}
		for len(open) < streams.MaxPerUser {
			open = append(open, s.open(t, tok, ""))
		}
		for _, st := range open {
			checkStreams(t, st)
		}
		refused := s.open(t, tok, "")
		checkProblem(t, refused, http.StatusTooManyRequests, "stream_limit_reached")
		if got := refused.SentHeader().Get("Retry-After"); got != "1" {
			t.Errorf("Retry-After = %q, want 1", got)
		}
		checkStreams(t, s.open(t, otherTok, ""))

		open[0].leave()
		<-open[0].done
		checkStreams(t, s.open(t, tok, ""))
	})
}

// A stream stops counting toward its user's 20, and its subscription is
// released, as soon as it ends, though its closed event may still wait for
// a client that's slow to take it, which then gets it.
func TestEventsSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		u := s.User(t)
		slowTok, slowSession := s.signIn(t, u)
		tok, _ := s.signIn(t, u)
		slow := s.open(t, slowTok, "")
		for range streams.MaxPerUser - 1 {
			checkStreams(t, s.open(t, tok, ""))
		}
		checkProblem(t, s.open(t, tok, ""), http.StatusTooManyRequests, "stream_limit_reached")

		// The slow client stops reading, and the session of its stream
		// ends, just before the check that ends the stream.
		time.Sleep(streams.CheckEvery - time.Second)
		slow.Stall()
		err := s.DB.WriteTx(testworld.Anonymous(t.Context()), func(ctx context.Context, q *queries.Queries) error {
			return s.sessions.RevokeSession(ctx, q, u.ID, slowSession, auth.ReasonRevokedByUser)
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		select {
		case <-slow.done:
			t.Fatalf("the slow client's stream was served: %q", slow.Body())
		default:
		}
		if n := s.broker.Subscriptions(); n != streams.MaxPerUser-1 {
			t.Errorf("%d subscriptions are open, want %d: the slow client's is released too", n, streams.MaxPerUser-1)
		}
		checkStreams(t, s.open(t, tok, ""))

		slow.Resume()
		<-slow.done
		checkEvents(t, slow, ssetest.Event{Name: "closed", Data: `{"reason":"session_ended"}`})
	})
}

// The events stream is documented as a stream of server-sent events of
// the signed-in users, whose description lists its events: reset, closed,
// and those of each declared type, with the permission that it needs and
// the schema of its data.
func TestEventsDocumented(t *testing.T) {
	a := api.New(api.Config{}, slog.New(slog.DiscardHandler))
	eventsapi.RegisterEvents(a, nil, nil, nil)
	doc := a.OpenAPI()
	op := doc.Paths[eventsapi.EventsPath].Get
	if op == nil || op.OperationID != "stream-events" || !slices.Equal(op.Tags, []string{"Events"}) ||
		op.Extensions["x-permission"] != api.Authenticated {
		t.Fatalf("the operation is %+v, want stream-events, of the signed-in users", op)
	}
	if ok := op.Responses["200"]; ok == nil || ok.Content["text/event-stream"] == nil {
		t.Errorf("the 200 is %+v, want a stream of server-sent events", ok)
	}
	if op.Responses["429"] == nil || op.Responses["403"] == nil {
		t.Errorf("the responses are %v, want a 403 and a 429 among them", op.Responses)
	}
	for _, want := range []string{
		`reset, with the data {"reason": "lagged" | "unknown_id"}`,
		`closed, with the data {"reason": "session_ended" | "shutting_down"}, and no ID`,
		"\n\nlog_line.appended, which needs logs.read: the resource is " + `{"items":{"type":"string"},"type":["array","null"]}.`,
		"\n\nthing.changed, which needs servers.read: the resource is a Thing (#/components/schemas/Thing).",
		"every 60 seconds", "the latest 2048 events", "the 20 that you may have open",
	} {
		if !strings.Contains(op.Description, want) {
			t.Errorf("the description doesn't have %q:\n%s", want, op.Description)
		}
	}
	if !strings.HasSuffix(op.Description, ".") || strings.Contains(op.Description, "none yet") {
		t.Errorf("the description lists no types:\n%s", op.Description)
	}
	if s := doc.Components.Schemas.Map()["Thing"]; s == nil || s.Properties["name"] == nil {
		t.Errorf("the schema Thing is %+v, want the data of thing.changed", s)
	}
}
