package streams_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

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

// world is a test's world, with the services that the guards use.
type world struct {
	*testworld.World
	sessions *auth.Service
	streams  *streams.Service
	logs     *logBuffer
}

// The origins that the tests allow, besides none.
var testOrigins = []string{"https://lab.example.com", "http://localhost:5173"}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{World: testworld.New(t), logs: &logBuffer{}}
	log := slog.New(slog.NewJSONHandler(w.logs, nil))
	w.sessions = auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	w.streams = streams.New(w.sessions, w.RBAC, testOrigins, log)
	return w
}

// session creates a session of the user, and returns its ID.
func (w *world) session(t *testing.T, u users.User) string {
	t.Helper()
	var id string
	err := w.DB.WriteTx(testworld.Anonymous(t.Context()), func(ctx context.Context, q *queries.Queries) error {
		_, s, err := w.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		id = s.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// revoke revokes the user's session with the ID.
func (w *world) revoke(t *testing.T, u users.User, sessionID string) {
	t.Helper()
	err := w.DB.WriteTx(testworld.Anonymous(t.Context()), func(ctx context.Context, q *queries.Queries) error {
		return w.sessions.RevokeSession(ctx, q, u.ID, sessionID, auth.ReasonRevokedByUser)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// watch opens a guard of a stream of the request that ctx carries, and
// watches it. It returns the guard, and the channel that gets the reason
// for which the guard ends the stream.
func (w *world) watch(ctx context.Context, t *testing.T, projectID string, p rbac.Permission) (*streams.Guard, <-chan string) {
	t.Helper()
	g, err := w.streams.Open(ctx, projectID, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ended := make(chan string, 2)
	g.Watch(ctx, func(reason string) { ended <- reason })
	return g, ended
}

// withoutSession returns a context of a request made by the user, who
// didn't sign in with a session.
func withoutSession(ctx context.Context, u users.User) context.Context {
	return request.NewContext(ctx, request.Info{ID: ids.New(), Principal: request.Principal{
		Kind: request.User, ID: u.ID, Email: u.Email,
	}})
}

// watching returns how many guards watch their streams, once the other
// goroutines of the test's bubble are blocked: the goroutines that run a
// guard's watching.
func watching(t *testing.T) int {
	t.Helper()
	synctest.Wait()
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			// The function's frame: the line of the goroutine's creator,
			// "created by ….(*Guard).Watch", doesn't match.
			return strings.Count(string(buf[:n]), "streams.(*Guard).watch(")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// checkEnds fails the test unless the guard ends the stream with the
// reason within a check's interval, and only once, and then stops
// watching. It's the only guard that the test watches.
func checkEnds(t *testing.T, ended <-chan string, reason string) {
	t.Helper()
	start := time.Now()
	select {
	case got := <-ended:
		if got != reason {
			t.Errorf("the stream ended with %q, want %q", got, reason)
		}
	case <-time.After(streams.CheckEvery + time.Second):
		t.Fatalf("the stream didn't end within %v", streams.CheckEvery)
	}
	if d := time.Since(start); d > streams.CheckEvery {
		t.Errorf("the stream ended after %v, want at most %v", d, streams.CheckEvery)
	}
	time.Sleep(3 * streams.CheckEvery)
	select {
	case got := <-ended:
		t.Errorf("the stream ended again, with %q", got)
	default:
	}
	if n := watching(t); n != 0 {
		t.Error("the guard goes on watching once it ended the stream")
	}
}

// checkNotLogged fails the test when a check couldn't be made.
func checkNotLogged(t *testing.T, w *world) {
	t.Helper()
	if logged := w.logs.records(t, "can't check a stream: it goes on until the next check"); len(logged) != 0 {
		t.Errorf("logged %v, want nothing", logged)
	}
}

// checkGoesOn fails the test when the guard ends the stream within a few
// checks.
func checkGoesOn(t *testing.T, ended <-chan string) {
	t.Helper()
	select {
	case got := <-ended:
		t.Errorf("the stream ended with %q, want it to go on", got)
	case <-time.After(3 * streams.CheckEvery):
	}
}

// A guard ends the stream with session_ended within a minute of the end of
// its session, and goes on while the session is valid, which its checks
// keep alive.
func TestGuardSessionEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		u := w.User(t)
		id := w.session(t, u)
		g, ended := w.watch(testworld.AsSession(t.Context(), u, id), t, "", "")
		defer g.Close()

		// Longer than the idle timeout: the checks are the session's
		// activity.
		for range 2 {
			checkGoesOn(t, ended)
			time.Sleep(30 * time.Minute)
		}
		w.revoke(t, u, id)
		checkEnds(t, ended, streams.SessionEnded)
		// A stream of no project has no permission to check.
		checkNotLogged(t, w)
	})
}

// A guard ends the stream of a user who didn't sign in with a session, and
// who doesn't exist, with session_ended.
func TestGuardUserGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		ctx := withoutSession(t.Context(), users.User{ID: ids.New(), Email: "gone@example.com"})
		g, ended := w.watch(ctx, t, "", "")
		defer g.Close()
		checkEnds(t, ended, streams.SessionEnded)
		checkNotLogged(t, w)
	})
}

// A guard ends the stream with session_ended when its user is disabled,
// whether the user signed in with a session or not.
func TestGuardUserDisabled(t *testing.T) {
	for _, withSession := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			u := w.User(t)
			ctx := testworld.AsSession(t.Context(), u, w.session(t, u))
			if !withSession {
				ctx = withoutSession(t.Context(), u)
			}
			g, ended := w.watch(ctx, t, "", "")
			defer g.Close()
			checkGoesOn(t, ended)
			w.SetStatus(t, u, users.Disabled)
			checkEnds(t, ended, streams.SessionEnded)
		})
	}
}

// A guard of a project's stream ends it with permission_revoked within a
// minute of the user losing the permission there, and goes on while they
// hold it.
func TestGuardPermissionRevoked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		owner, u := w.User(t), w.User(t)
		projectID := w.Project(t, owner)
		w.Bind(t, projectID, u, rbac.ViewerRole)
		g, ended := w.watch(testworld.AsSession(t.Context(), u, w.session(t, u)), t, projectID, rbac.ProjectRead)
		defer g.Close()

		checkGoesOn(t, ended)
		w.Unbind(t, projectID, u, rbac.ViewerRole)
		checkEnds(t, ended, streams.PermissionRevoked)
	})
}

// Deleting a project ends its guarded streams with project_deleted at once,
// even one whose watching hasn't started yet, and no other stream, nor one
// that was closed. A stream ends once only.
func TestGuardProjectDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		u := w.User(t)
		a, b := w.Project(t, u), w.Project(t, u)
		ctx := testworld.AsSession(t.Context(), u, w.session(t, u))
		inA, endedA := w.watch(ctx, t, a, rbac.ProjectRead)
		defer inA.Close()
		inB, endedB := w.watch(ctx, t, b, rbac.ProjectRead)
		defer inB.Close()
		none, endedNone := w.watch(ctx, t, "", "")
		defer none.Close()
		closedInA, endedClosedInA := w.watch(ctx, t, a, rbac.ProjectRead)
		closedInA.Close()
		notWatched, err := w.streams.Open(ctx, a, rbac.ProjectRead)
		if err != nil {
			t.Fatal(err)
		}
		defer notWatched.Close()

		svc := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		svc.AddDeletionHook(w.streams.ProjectDeleted)
		p, err := svc.Get(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Delete(ctx, a, p.Name); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-endedA:
			if got != streams.ProjectDeleted {
				t.Errorf("the stream of the deleted project ended with %q, want %q", got, streams.ProjectDeleted)
			}
		default:
			t.Error("the stream of the deleted project goes on")
		}
		late := make(chan string, 1)
		notWatched.Watch(ctx, func(reason string) { late <- reason })
		select {
		case got := <-late:
			if got != streams.ProjectDeleted {
				t.Errorf("the stream that started watching after the deletion ended with %q, want %q", got, streams.ProjectDeleted)
			}
		default:
			t.Error("the stream that started watching after the deletion goes on")
		}
		checkGoesOn(t, endedB)
		checkGoesOn(t, endedNone)
		// The checks since the deletion found the permission gone too.
		select {
		case got := <-endedA:
			t.Errorf("the stream of the deleted project ended again, with %q", got)
		default:
		}
		select {
		case got := <-endedClosedInA:
			t.Errorf("the stream that was closed before the deletion ended with %q", got)
		default:
		}
	})
}

// A check that can't be made, as when the database fails, is logged, and
// the stream goes on: a check of the session, of a user who didn't sign in
// with one, or of the permission.
func TestGuardCheckFails(t *testing.T) {
	for _, what := range []string{"the session", "the user", "the permission"} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				u := w.User(t)
				ctx, projectID, p := testworld.AsSession(t.Context(), u, w.session(t, u)), "", rbac.Permission("")
				switch what {
				case "the user":
					ctx = withoutSession(t.Context(), u)
				case "the permission":
					ctx, projectID, p = withoutSession(t.Context(), u), w.Project(t, u), rbac.ProjectRead
				}
				g, ended := w.watch(ctx, t, projectID, p)
				defer g.Close()
				// The checks of a user without a session, and of the
				// permission, read the user's permissions, which may be
				// cached: the check of the user fails when they aren't, and
				// that of the permission, which reads the project too, when
				// they are.
				w.RBAC.Invalidate()
				if what == "the permission" {
					if _, err := w.RBAC.Resolve(t.Context(), u.ID); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.DB.Close(); err != nil {
					t.Fatal(err)
				}
				checkGoesOn(t, ended)
				logged := w.logs.records(t, "can't check a stream: it goes on until the next check")
				if len(logged) < 2 || logged[0]["level"] != "WARN" || logged[0]["what"] != what ||
					logged[0]["user_id"] != u.ID || logged[0]["project_id"] != projectID {
					t.Errorf("logged %v, want a warning about %s at each check", logged, what)
				}
			})
		})
	}
}

// A check that fails because the stream ended, as its request may while
// the check is made, isn't logged.
func TestGuardCheckEnded(t *testing.T) {
	w := newWorld(t)
	u := w.User(t)
	ctx, cancel := context.WithCancel(testworld.AsSession(t.Context(), u, w.session(t, u)))
	g, err := w.streams.Open(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	cancel()
	if reason := g.Check(ctx); reason != "" {
		t.Errorf("the check ends the stream with %q, want it to go on", reason)
	}
	checkNotLogged(t, w)
}

// A guard stops watching once it's closed; once its request ends, which
// closes it; and once the context of its watching is done, though it's
// still open. Only an open guard counts toward its user's streams.
func TestGuardClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		u := w.User(t)
		id := w.session(t, u)
		ctx := testworld.AsSession(t.Context(), u, id)
		closed, endedClosed := w.watch(ctx, t, "", "")
		closed.Close()
		closed.Close()
		requestCtx, endRequest := context.WithCancel(ctx)
		_, endedRequest := w.watch(requestCtx, t, "", "")
		endRequest()
		open, err := w.streams.Open(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		defer open.Close()
		watchCtx, endWatch := context.WithCancel(ctx)
		endedOpen := make(chan string, 2)
		open.Watch(watchCtx, func(reason string) { endedOpen <- reason })
		endWatch()

		if n := watching(t); n != 0 {
			t.Errorf("%d of the guards go on watching, want none", n)
		}
		w.revoke(t, u, id)
		checkGoesOn(t, endedClosed)
		checkGoesOn(t, endedRequest)
		checkGoesOn(t, endedOpen)
		for range streams.MaxPerUser - 1 {
			if _, err := w.streams.Open(ctx, "", ""); err != nil {
				t.Fatalf("Open: %v", err)
			}
		}
		if _, err := w.streams.Open(ctx, "", ""); !errors.Is(err, streams.ErrStreamLimitReached) {
			t.Errorf("Open beyond the limit = %v, want ErrStreamLimitReached", err)
		}
	})
}

// A user has at most MaxPerUser guarded streams open at once: the next one
// is a 429 stream_limit_reached, until one of theirs closes. Another user's
// streams don't count.
func TestStreamLimit(t *testing.T) {
	w := newWorld(t)
	u, other := w.User(t), w.User(t)
	ctx := testworld.As(t.Context(), u)
	var guards []*streams.Guard
	for range streams.MaxPerUser {
		g, err := w.streams.Open(ctx, "", "")
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		guards = append(guards, g)
	}
	_, err := w.streams.Open(testworld.As(t.Context(), u), "", "")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.RateLimited || e.Code != "stream_limit_reached" {
		t.Fatalf("Open of stream %d = %v, want a stream_limit_reached", streams.MaxPerUser+1, err)
	}
	if _, err := w.streams.Open(testworld.As(t.Context(), other), "", ""); err != nil {
		t.Fatalf("Open of another user's stream = %v", err)
	}
	guards[0].Close()
	guards[0].Close()
	if _, err := w.streams.Open(ctx, "", ""); err != nil {
		t.Fatalf("Open after one closed = %v", err)
	}
	if _, err := w.streams.Open(ctx, "", ""); !errors.Is(err, streams.ErrStreamLimitReached) {
		t.Fatalf("Open beyond the limit again = %v, want ErrStreamLimitReached", err)
	}
}

// Only users' streams are guarded, each with a project and a project
// permission, or neither.
func TestOpenInvalid(t *testing.T) {
	w := newWorld(t)
	u := w.User(t)
	projectID := w.Project(t, u)
	for _, c := range []struct {
		name      string
		ctx       context.Context
		projectID string
		p         rbac.Permission
	}{
		{"anonymous", testworld.Anonymous(t.Context()), "", ""},
		{"worker", testworld.AsWorker(t.Context(), projectID), "", ""},
		{"a project without a permission", testworld.As(t.Context(), u), projectID, ""},
		{"a permission without a project", testworld.As(t.Context(), u), "", rbac.ProjectRead},
		{"a platform permission", testworld.As(t.Context(), u), projectID, rbac.UsersManage},
		{"no permission of the catalog", testworld.As(t.Context(), u), projectID, "projects.fly"},
	} {
		if g, err := w.streams.Open(c.ctx, c.projectID, c.p); err == nil || apperr.Is(err, apperr.RateLimited) {
			g.Close()
			t.Errorf("Open of %s = %v, want an error", c.name, err)
		}
	}
}

// A stream's Origin is allowed when it's the master's own or one of
// MYLAB_ALLOWED_ORIGINS, in the form that browsers send, and when there's
// none, as from curl. Any other is a 403 origin_not_allowed.
func TestCheckOrigin(t *testing.T) {
	w := newWorld(t)
	for _, o := range []string{"", "https://lab.example.com", "http://localhost:5173", "HTTPS://Lab.Example.com:443"} {
		if err := w.streams.CheckOrigin(o); err != nil {
			t.Errorf("CheckOrigin(%q) = %v, want nil", o, err)
		}
	}
	for _, o := range []string{
		"null",
		"https://evil.example.com",
		"http://lab.example.com",
		"https://lab.example.com:8443",
		"https://lab.example.com.evil.example.com",
		"http://localhost:5174",
		"https://lab.example.com/path",
		"lab.example.com",
		"https://*.example.com",
		"https://lab.example.com, https://evil.example.com",
		"%",
	} {
		err := w.streams.CheckOrigin(o)
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Forbidden || e.Code != "origin_not_allowed" {
			t.Errorf("CheckOrigin(%q) = %v, want an origin_not_allowed", o, err)
		}
	}
}

// tokens is a Tokens whose answer the test sets.
type tokens struct {
	mu  sync.Mutex
	err error
}

func (f *tokens) Check(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *tokens) set(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// A guard of a stream that a personal access token opened checks the token
// (LATER-01): it ends the stream with session_ended once the token is
// revoked or expired, goes on while the check can't be made, and checks
// the stream's permission within the token's limits. Without a Tokens, it
// ends such a stream at once.
func TestGuardToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		check := &tokens{}
		w.streams.SetTokens(check)
		owner := w.User(t)
		projectID := w.Project(t, owner)
		ctx := testworld.AsToken(t.Context(), owner, []rbac.Permission{rbac.ProjectRead})
		g, ended := w.watch(ctx, t, projectID, rbac.ProjectRead)
		defer g.Close()

		checkGoesOn(t, ended)
		check.set(errors.New("database is locked"))
		checkGoesOn(t, ended)
		check.set(apperr.New(apperr.Unauthenticated, "token_expired", "the personal access token has expired"))
		checkEnds(t, ended, streams.SessionEnded)
	})
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.streams.SetTokens(&tokens{})
		owner := w.User(t)
		projectID := w.Project(t, owner)
		// The token doesn't name the stream's permission, which its user
		// holds: the guard ends the stream at its first check.
		ctx := testworld.AsToken(t.Context(), owner, []rbac.Permission{rbac.ServersRead})
		g, ended := w.watch(ctx, t, projectID, rbac.ProjectRead)
		defer g.Close()
		checkEnds(t, ended, streams.PermissionRevoked)
	})
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		owner := w.User(t)
		g, ended := w.watch(testworld.AsToken(t.Context(), owner, []rbac.Permission{rbac.ProjectRead}), t, "", "")
		defer g.Close()
		checkEnds(t, ended, streams.SessionEnded)
	})
}
