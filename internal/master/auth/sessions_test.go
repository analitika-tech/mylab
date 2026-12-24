package auth_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// session creates a session of the user, as a sign-in does, and returns its
// token and the session.
func session(t *testing.T, w *testworld.World, s *auth.Service, u users.User) (string, auth.Session) {
	t.Helper()
	var tok secret.Value
	var se auth.Session
	err := w.DB.WriteTx(testworld.Anonymous(t.Context()), func(ctx context.Context, q *queries.Queries) error {
		var err error
		tok, se, err = s.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(tok.Reveal()), se
}

// checkValid fails the test unless the token authenticates the user, with
// the session with the ID.
func checkValid(t *testing.T, s *auth.Service, tok string, u users.User, sessionID string) {
	t.Helper()
	p, err := s.Authenticate(t.Context(), secret.FromString(tok))
	want := request.Principal{Kind: request.User, ID: u.ID, Email: u.Email, Method: request.MethodSession, SessionID: sessionID}
	if err != nil || p != want {
		t.Fatalf("Authenticate = %+v, %v; want %+v", p, err, want)
	}
}

// checkInvalid fails the test unless the token authenticates no one, with
// the one error for every reason.
func checkInvalid(t *testing.T, s *auth.Service, tok string) {
	t.Helper()
	if p, err := s.Authenticate(t.Context(), secret.FromString(tok)); !errors.Is(err, auth.ErrSessionInvalid) {
		t.Fatalf("Authenticate = %+v, %v; want %v", p, err, auth.ErrSessionInvalid)
	}
}

// liveSessions returns the user's live sessions.
func liveSessions(t *testing.T, s *auth.Service, u users.User) []auth.Session {
	t.Helper()
	sessions, err := s.ListOwnSessions(testworld.As(t.Context(), u), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return sessions
}

// A new session lives until the idle timeout after a request last used it,
// which each request at least a minute after the last write moves: it ends
// on the millisecond.
func TestSessionIdleTimeout(t *testing.T) {
	w, s, c := newService(t, password.NewHasher())
	u := w.User(t)
	created := c.Now()
	tok, se := session(t, w, s, u)
	if se.UserID != u.ID || se.Method != auth.MethodPassword || !se.CreatedAt.Equal(created) || !se.LastSeenAt.Equal(created) ||
		!se.ExpiresAt.Equal(created.Add(maxAge)) || !se.IdleExpiresAt.Equal(created.Add(idleTimeout)) {
		t.Fatalf("the new session is %+v", se)
	}

	c.Advance(idleTimeout - time.Millisecond)
	checkValid(t, s, tok, u, se.ID)
	seen := c.Now()
	if got := liveSessions(t, s, u); len(got) != 1 || !got[0].LastSeenAt.Equal(seen) || !got[0].IdleExpiresAt.Equal(seen.Add(idleTimeout)) {
		t.Fatalf("after a request, the sessions are %+v; want the one, last seen at %v", got, seen)
	}

	c.Set(seen.Add(idleTimeout - time.Millisecond))
	checkValid(t, s, tok, u, se.ID)
	// Unused for the idle timeout, it ends.
	c.Advance(idleTimeout)
	checkInvalid(t, s, tok)
	if got := liveSessions(t, s, u); len(got) != 0 {
		t.Errorf("an idle session is listed: %+v", got)
	}
}

// A session that requests keep using ends at its maximum age, on the
// millisecond.
func TestSessionMaxAge(t *testing.T) {
	w, s, c := newService(t, password.NewHasher())
	u := w.User(t)
	created := c.Now()
	tok, se := session(t, w, s, u)
	for c.Now().Before(created.Add(maxAge - idleTimeout)) {
		c.Advance(idleTimeout - time.Hour)
		checkValid(t, s, tok, u, se.ID)
	}
	c.Set(created.Add(maxAge - time.Millisecond))
	checkValid(t, s, tok, u, se.ID)
	c.Advance(time.Millisecond)
	checkInvalid(t, s, tok)
	if got := liveSessions(t, s, u); len(got) != 0 {
		t.Errorf("an expired session is listed: %+v", got)
	}
}

// Only the token of a live session of an active user authenticates. A token
// that isn't a session's, and the token of a disabled user, get the same
// error.
func TestAuthenticateInvalid(t *testing.T) {
	w, s, _ := newService(t, password.NewHasher())
	u := w.User(t)
	tok, se := session(t, w, s, u)
	checkValid(t, s, tok, u, se.ID)

	unknown, _ := token.New(token.Session)
	link, _ := token.New(token.SignInLink)
	for _, bad := range []string{
		"", "mls_", tok + "a", tok[:len(tok)-1], strings.ToUpper(tok),
		string(unknown.Reveal()), string(link.Reveal()), "mls_" + strings.Repeat("a", 52),
	} {
		checkInvalid(t, s, bad)
	}

	// Disabling the user ends their sessions at once.
	w.SetStatus(t, u, users.Disabled)
	checkInvalid(t, s, tok)
}

// authenticateConcurrently authenticates n requests with the token at once,
// and fails the test unless each succeeds.
func authenticateConcurrently(t *testing.T, s *auth.Service, tok string, n int) {
	t.Helper()
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = s.Authenticate(t.Context(), secret.FromString(tok))
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// A session's last_seen_at is written at most once a minute, however many
// requests use it, concurrently or not.
func TestAuthenticateTouch(t *testing.T) {
	w, s, c := newService(t, password.NewHasher())
	var writes atomic.Int64
	auth.OnTouch(s, func(string) { writes.Add(1) })
	u := w.User(t)
	tok, _ := session(t, w, s, u)
	checkWrites := func(want int64) {
		t.Helper()
		if got := writes.Load(); got != want {
			t.Fatalf("last_seen_at was written %d times, want %d", got, want)
		}
	}

	// Within a minute of the sign-in, which set it, no request writes it.
	c.Advance(time.Minute - time.Millisecond)
	authenticateConcurrently(t, s, tok, 100)
	checkWrites(0)

	// A minute after, one of 100 concurrent requests writes it.
	c.Advance(time.Millisecond)
	authenticateConcurrently(t, s, tok, 100)
	checkWrites(1)
	seen := c.Now()

	// So do none of 100 requests within the next minute.
	for range 100 {
		c.Advance(590 * time.Millisecond)
		if _, err := s.Authenticate(t.Context(), secret.FromString(tok)); err != nil {
			t.Fatal(err)
		}
	}
	checkWrites(1)
	if got := liveSessions(t, s, u); len(got) != 1 || !got[0].LastSeenAt.Equal(seen) {
		t.Fatalf("the sessions are %+v, want the one, last seen at %v", got, seen)
	}

	// The first request a minute after the write writes it again.
	c.Set(seen.Add(time.Minute))
	authenticateConcurrently(t, s, tok, 1)
	checkWrites(2)
}

// The guard of a stream checks the stream's session with CheckSession, by
// the rules of Authenticate: the session is live until it's revoked, its
// user isn't active, it's idle for the idle timeout or it's past its
// maximum age, on the millisecond, and every reason gets the one error.
// Like a request, a check counts as the session's activity: checks alone
// keep it from idling, and write last_seen_at at most once a minute.
func TestCheckSession(t *testing.T) {
	w, s, c := newService(t, password.NewHasher())
	var writes atomic.Int64
	auth.OnTouch(s, func(string) { writes.Add(1) })
	check := func(sessionID string, want error) {
		t.Helper()
		if err := s.CheckSession(t.Context(), sessionID); !errors.Is(err, want) {
			t.Fatalf("CheckSession at %v = %v, want %v", c.Now(), err, want)
		}
	}
	u := w.User(t)
	tok, se := session(t, w, s, u)

	c.Advance(idleTimeout - time.Millisecond)
	check(se.ID, nil)
	seen := c.Now()
	for range 100 {
		c.Advance(590 * time.Millisecond)
		check(se.ID, nil)
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("last_seen_at was written %d times, want once", n)
	}
	c.Set(seen.Add(idleTimeout - time.Millisecond))
	check(se.ID, nil)
	c.Advance(idleTimeout)
	check(se.ID, auth.ErrSessionInvalid)
	checkInvalid(t, s, tok)

	start := c.Now()
	_, aged := session(t, w, s, u)
	for c.Now().Before(start.Add(maxAge - idleTimeout)) {
		c.Advance(idleTimeout - time.Hour)
		check(aged.ID, nil)
	}
	c.Set(start.Add(maxAge - time.Millisecond))
	check(aged.ID, nil)
	c.Advance(time.Millisecond)
	check(aged.ID, auth.ErrSessionInvalid)

	// A revoked session, a session of a user who isn't active, and an ID
	// that isn't a session's.
	_, revoked := session(t, w, s, u)
	other := w.User(t)
	_, ofDisabled := session(t, w, s, other)
	check(revoked.ID, nil)
	check(ofDisabled.ID, nil)
	err := w.DB.WriteTx(testworld.As(t.Context(), u), func(ctx context.Context, q *queries.Queries) error {
		return s.RevokeSession(ctx, q, u.ID, revoked.ID, auth.ReasonRevokedByUser)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.SetStatus(t, other, users.Disabled)
	for _, id := range []string{revoked.ID, ofDisabled.ID, ids.New(), ""} {
		check(id, auth.ErrSessionInvalid)
	}
}

// checkRevoked fails the test unless the audit event records the action
// about the session, revoked for the reason, by the actor.
func checkRevoked(t *testing.T, e audit.Entry, action audit.Action, sessionID string, reason auth.Reason, u, actor users.User) {
	t.Helper()
	if e.Action != action || e.Outcome != audit.Success || e.TargetType != "session" || e.TargetID != sessionID ||
		e.Actor.Type != audit.ActorUser || e.Actor.ID != actor.ID ||
		string(e.Details) != `{"reason":"`+string(reason)+`","user_id":"`+u.ID+`"}` {
		t.Errorf("the audit event is %+v %s; want %s about the session %s, for %s, by %s", e, e.Details, action, sessionID, reason, actor.ID)
	}
}

// Users revoke their own sessions, and nobody else's. RevokeSessions revokes
// all of a user's sessions but one. Each revocation is recorded.
func TestRevokeSessions(t *testing.T) {
	w, s, _ := newService(t, password.NewHasher())
	u, other := w.User(t), w.User(t)
	tokA, a := session(t, w, s, u)
	tokB, b := session(t, w, s, u)
	tokC, c := session(t, w, s, u)
	tokD, d := session(t, w, s, other)
	asU := testworld.As(t.Context(), u)

	// Another user's session is as missing as one that doesn't exist.
	for _, id := range []string{d.ID, ids.New()} {
		if err := s.RevokeOwnSession(asU, id); !errors.Is(err, auth.ErrSessionNotFound) {
			t.Fatalf("RevokeOwnSession(%s) = %v, want %v", id, err, auth.ErrSessionNotFound)
		}
	}
	checkValid(t, s, tokD, other, d.ID)

	if err := s.RevokeOwnSession(asU, a.ID); err != nil {
		t.Fatal(err)
	}
	checkInvalid(t, s, tokA)
	if err := s.RevokeOwnSession(asU, a.ID); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Fatalf("RevokeOwnSession of a revoked session = %v, want %v", err, auth.ErrSessionNotFound)
	}

	// As after a password change: every other session of the user that
	// isn't revoked already.
	var revoked []string
	err := w.DB.WriteTx(asU, func(ctx context.Context, q *queries.Queries) error {
		var err error
		revoked, err = s.RevokeSessions(ctx, q, u.ID, b.ID, auth.ReasonPasswordChanged)
		return err
	})
	if err != nil || !slices.Equal(revoked, []string{c.ID}) {
		t.Fatalf("RevokeSessions = %v, %v; want [%s]", revoked, err, c.ID)
	}
	checkValid(t, s, tokB, u, b.ID)
	checkInvalid(t, s, tokC)
	checkValid(t, s, tokD, other, d.ID)

	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: "session."}, "", 10)
	if err != nil || len(es) != 2 {
		t.Fatalf("%d session events, %v; want 2", len(es), err)
	}
	checkRevoked(t, es[1], audit.SessionRevoked, a.ID, auth.ReasonRevokedByUser, u, u)
	checkRevoked(t, es[0], audit.SessionRevoked, c.ID, auth.ReasonPasswordChanged, u, u)
	checkNoSecrets(t, w, tokA, tokB, tokC, tokD)
}

// Signing out revokes the request's session, and records auth.signed_out,
// once: signing out of a session that's revoked already does nothing.
func TestSignOut(t *testing.T) {
	w, s, _ := newService(t, password.NewHasher())
	u := w.User(t)
	tok, se := session(t, w, s, u)
	other, otherSession := session(t, w, s, u)
	p, err := s.Authenticate(t.Context(), secret.FromString(tok))
	if err != nil {
		t.Fatal(err)
	}
	ctx := request.NewContext(t.Context(), request.Info{ID: ids.New(), Principal: p})
	for range 2 {
		if err := s.SignOut(ctx); err != nil {
			t.Fatalf("SignOut = %v", err)
		}
	}
	checkInvalid(t, s, tok)
	checkValid(t, s, other, u, otherSession.ID)

	es, err := w.Audit.List(t.Context(), audit.Filter{ActorID: u.ID}, "", 10)
	if err != nil || len(es) != 1 {
		t.Fatalf("%d events by the user, %v; want the one auth.signed_out", len(es), err)
	}
	checkRevoked(t, es[0], audit.AuthSignedOut, se.ID, auth.ReasonSignedOut, u, u)
}

// The cleanup deletes the sessions that ended more than 30 days ago, by
// revocation, expiry or idling, and no other.
func TestDeleteEndedSessions(t *testing.T) {
	w, s, c := newService(t, password.NewHasher())
	u := w.User(t)
	start := c.Now()
	_, revoked := session(t, w, s, u)
	expiringTok, expiring := session(t, w, s, u)
	session(t, w, s, u) // idles from the start
	if err := s.RevokeOwnSession(testworld.As(t.Context(), u), revoked.ID); err != nil {
		t.Fatal(err)
	}
	// expiring is used until a little before it expires.
	for range 4 {
		c.Advance(6 * 24 * time.Hour)
		checkValid(t, s, expiringTok, u, expiring.ID)
	}
	deleteAt := func(at time.Time, want int64) {
		t.Helper()
		c.Set(at)
		if n, err := s.DeleteEndedSessions(t.Context()); err != nil || n != want {
			t.Fatalf("DeleteEndedSessions at %v = %d, %v; want %d", at.Sub(start), n, err, want)
		}
	}
	const retention = 30 * 24 * time.Hour

	// The revoked session ended at the start.
	deleteAt(start.Add(retention), 0)
	deleteAt(start.Add(retention+time.Millisecond), 1)
	// The idle one ended an idle timeout after the start.
	deleteAt(start.Add(idleTimeout+retention), 0)
	deleteAt(start.Add(idleTimeout+retention+time.Millisecond), 1)
	// The expiring one ended at its maximum age, while a new one lives on.
	c.Set(start.Add(maxAge + retention - time.Hour))
	liveTok, live := session(t, w, s, u)
	deleteAt(start.Add(maxAge+retention), 0)
	deleteAt(start.Add(maxAge+retention+time.Millisecond), 1)
	checkValid(t, s, liveTok, u, live.ID)
	if n, err := s.DeleteEndedSessions(t.Context()); err != nil || n != 0 {
		t.Fatalf("DeleteEndedSessions again = %d, %v; want 0", n, err)
	}
}
