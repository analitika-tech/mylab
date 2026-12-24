package auth_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// newPassword is what the tests change and reset passwords to.
const newPassword = "a new and better passphrase"

// changePassword changes the password of the user, who signed in with the
// session with the ID, from current to next.
func changePassword(t *testing.T, s *auth.Service, u users.User, sessionID, current, next string) error {
	t.Helper()
	return s.ChangePassword(testworld.AsSession(t.Context(), u, sessionID), secret.FromString(current), secret.FromString(next))
}

// changeFails fails the test unless changing the password of the user, who
// signed in with the session with the ID, from current to next fails with
// ErrWrongPassword.
func changeFails(t *testing.T, s *auth.Service, u users.User, sessionID, current, next string) {
	t.Helper()
	if err := changePassword(t, s, u, sessionID, current, next); !errors.Is(err, auth.ErrWrongPassword) {
		t.Fatalf("ChangePassword from %q = %v, want %v", current, err, auth.ErrWrongPassword)
	}
}

// passwordEvents returns the user.password_changed and user.password_reset
// events, newest first.
func passwordEvents(t *testing.T, w *testworld.World) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: "user.password_"}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// sessionEvents returns the session.revoked events, newest first.
func sessionEvents(t *testing.T, w *testworld.World) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.SessionRevoked)}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// checkEvent fails the test unless the audit event records the action of
// the actor about the user, with the outcome and the details.
func checkEvent(t *testing.T, e audit.Entry, action audit.Action, outcome audit.Outcome, actor audit.Actor, u users.User, details string) {
	t.Helper()
	if e.Action != action || e.Outcome != outcome || e.Actor != actor || e.TargetType != "user" || e.TargetID != u.ID ||
		string(e.Details) != details {
		t.Errorf("the audit event is %+v %s; want %s %s by %+v about the user %s, with %s",
			e, e.Details, action, outcome, actor, u.ID, details)
	}
}

// actorOf returns the audit actor of the user's requests.
func actorOf(u users.User) audit.Actor {
	return audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}
}

// checkPassword fails the test unless pw is the user's password.
func checkPassword(t *testing.T, w *testworld.World, u users.User, pw string) {
	t.Helper()
	cur, err := w.Users.Get(t.Context(), w.DB.Read(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	match, _, err := password.NewHasher().Verify(t.Context(), secret.FromString(pw), cur.PasswordHash)
	if err != nil || !match {
		t.Fatalf("%q isn't the user's password: %v", pw, err)
	}
}

// A wrong current password counts towards the lockout, and changes nothing.
// The right one changes the password, resets the lockout and revokes the
// user's other sessions, while the request's goes on.
func TestChangePassword(t *testing.T) {
	t.Parallel()
	w, s, c := newService(t, password.NewHasher())
	u := userWithPassword(t, w)
	tokA, a := session(t, w, s, u)
	tokB, b := session(t, w, s, u)
	other := userWithPassword(t, w)
	tokO, o := session(t, w, s, other)

	changeFails(t, s, u, a.ID, wrongPassword, newPassword)
	checkLockout(t, w, u, users.Lockout{FailedSignIns: 1, FailedSignInsSince: c.Now()})
	checkEvent(t, passwordEvents(t, w)[0], audit.UserPasswordChanged, audit.Failed, actorOf(u), u, `{"reason":"wrong_password"}`)
	checkPassword(t, w, u, adminPassword)
	checkValid(t, s, tokB, u, b.ID)

	c.Advance(time.Minute)
	if err := changePassword(t, s, u, a.ID, adminPassword, newPassword); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	checkPassword(t, w, u, newPassword)
	checkLockout(t, w, u, users.Lockout{})
	checkValid(t, s, tokA, u, a.ID)
	checkInvalid(t, s, tokB)
	checkValid(t, s, tokO, other, o.ID)
	checkEvent(t, passwordEvents(t, w)[0], audit.UserPasswordChanged, audit.Success, actorOf(u), u, `{"sessions_revoked":1}`)
	if es := sessionEvents(t, w); len(es) != 1 {
		t.Fatalf("%d session.revoked events, want 1", len(es))
	} else {
		checkRevoked(t, es[0], audit.SessionRevoked, b.ID, auth.ReasonPasswordChanged, u, u)
	}
	checkNoSecrets(t, w, tokA, tokB, tokO, adminPassword, wrongPassword, newPassword)
}

// Wrong current passwords lock the account as failed sign-ins do, and
// together with them. During the lockout, even the right password fails,
// without a verification, and failures don't count.
func TestChangePasswordLockout(t *testing.T) {
	t.Parallel()
	h := &countingHasher{Hasher: password.NewHasher()}
	w, s, c := newService(t, h)
	u := userWithPassword(t, w)
	_, a := session(t, w, s, u)

	signInFails(t, s, u.Email, wrongPassword)
	for range 4 {
		changeFails(t, s, u, a.ID, wrongPassword, newPassword)
	}
	lockedUntil := c.Now().Add(15 * time.Minute)
	checkLockout(t, w, u, users.Lockout{LockedUntil: lockedUntil})
	es := passwordEvents(t, w)
	checkEvent(t, es[0], audit.UserPasswordChanged, audit.Failed, actorOf(u), u, `{"locked":true,"reason":"wrong_password"}`)
	checkEvent(t, es[1], audit.UserPasswordChanged, audit.Failed, actorOf(u), u, `{"reason":"wrong_password"}`)

	h.counts()
	c.Set(lockedUntil.Add(-time.Millisecond))
	changeFails(t, s, u, a.ID, adminPassword, newPassword)
	if verify, dummy := h.counts(); verify != 0 || dummy != 0 {
		t.Errorf("a change during the lockout ran %d verifications and %d dummy ones, want none", verify, dummy)
	}
	checkLockout(t, w, u, users.Lockout{LockedUntil: lockedUntil})
	checkEvent(t, passwordEvents(t, w)[0], audit.UserPasswordChanged, audit.Failed, actorOf(u), u, `{"reason":"locked"}`)

	c.Set(lockedUntil)
	if err := changePassword(t, s, u, a.ID, adminPassword, newPassword); err != nil {
		t.Fatalf("ChangePassword after the lockout: %v", err)
	}
	checkLockout(t, w, u, users.Lockout{})
}

// A user without a password can't change it, and the new password must
// meet the policy. Neither verifies the current password, counts towards
// the lockout or records anything.
func TestChangePasswordRejected(t *testing.T) {
	t.Parallel()
	h := &countingHasher{Hasher: password.NewHasher()}
	w, s, _ := newService(t, h)
	invited, u := w.User(t), userWithPassword(t, w)

	if err := changePassword(t, s, invited, ids.New(), adminPassword, newPassword); !errors.Is(err, auth.ErrNoPassword) {
		t.Errorf("ChangePassword of a user without a password = %v, want %v", err, auth.ErrNoPassword)
	}
	err := changePassword(t, s, u, ids.New(), adminPassword, "too short")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Validation || len(e.Details) != 1 ||
		e.Details[0].Location != "body.new_password" {
		t.Errorf("ChangePassword to a short password = %v, want a validation error about body.new_password", err)
	}
	if verify, dummy := h.counts(); verify != 0 || dummy != 0 {
		t.Errorf("the changes ran %d verifications and %d dummy ones, want none", verify, dummy)
	}
	checkLockout(t, w, u, users.Lockout{})
	checkPassword(t, w, u, adminPassword)
	if es := passwordEvents(t, w); len(es) != 0 {
		t.Errorf("the changes recorded %d events, want none", len(es))
	}
}

// hookHasher is a Hasher that calls beforeHash before each hash: as though
// it happened while ChangePassword hashed the new password, after it
// verified the current one.
type hookHasher struct {
	auth.Hasher
	beforeHash func()
}

func (h *hookHasher) Hash(ctx context.Context, pw secret.Value) (secret.Value, error) {
	h.beforeHash()
	return h.Hasher.Hash(ctx, pw)
}

// A change fails, without counting, when the user was disabled, locked out
// or given another password after the verification.
func TestChangePasswordRace(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		reason string
		change func(t *testing.T, w *testworld.World, u users.User, now time.Time)
		// want is the user's password afterwards, and lockout their
		// lockout.
		want    string
		lockout func(now time.Time) users.Lockout
	}{{
		reason:  "user_disabled",
		change:  func(t *testing.T, w *testworld.World, u users.User, _ time.Time) { w.SetStatus(t, u, users.Disabled) },
		want:    adminPassword,
		lockout: func(time.Time) users.Lockout { return users.Lockout{} },
	}, {
		reason: "locked",
		change: func(t *testing.T, w *testworld.World, u users.User, now time.Time) {
			err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
				return w.Users.SetLockout(ctx, q, u.ID, users.Lockout{LockedUntil: now.Add(time.Minute)})
			})
			if err != nil {
				t.Fatal(err)
			}
		},
		want:    adminPassword,
		lockout: func(now time.Time) users.Lockout { return users.Lockout{LockedUntil: now.Add(time.Minute)} },
	}, {
		reason: "password_changed",
		change: func(t *testing.T, w *testworld.World, u users.User, _ time.Time) {
			hash, err := password.NewHasher().Hash(t.Context(), secret.FromString(wrongPassword))
			if err != nil {
				t.Fatal(err)
			}
			setPassword(t, w, u, hash)
		},
		want:    wrongPassword,
		lockout: func(time.Time) users.Lockout { return users.Lockout{} },
	}} {
		t.Run(tt.reason, func(t *testing.T) {
			t.Parallel()
			h := &hookHasher{Hasher: password.NewHasher()}
			w, s, c := newService(t, h)
			u := userWithPassword(t, w)
			_, a := session(t, w, s, u)
			session(t, w, s, u)
			h.beforeHash = func() { tt.change(t, w, u, c.Now()) }

			changeFails(t, s, u, a.ID, adminPassword, newPassword)
			checkPassword(t, w, u, tt.want)
			checkLockout(t, w, u, tt.lockout(c.Now()))
			if es := sessionEvents(t, w); len(es) != 0 {
				t.Errorf("the change revoked %d sessions, want none", len(es))
			}
			checkEvent(t, passwordEvents(t, w)[0], audit.UserPasswordChanged, audit.Failed, actorOf(u), u,
				`{"reason":"`+tt.reason+`"}`)
		})
	}
}

// A reset sets the password, clears the lockout and revokes every session of
// the user, as the system.
func TestResetPassword(t *testing.T) {
	t.Parallel()
	w, s, c := newService(t, password.NewHasher())
	u := userWithPassword(t, w)
	tokA, a := session(t, w, s, u)
	tokB, b := session(t, w, s, u)
	other := userWithPassword(t, w)
	tokO, o := session(t, w, s, other)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return w.Users.SetLockout(ctx, q, u.ID, users.Lockout{LockedUntil: c.Now().Add(10 * time.Minute)})
	})
	if err != nil {
		t.Fatal(err)
	}

	revoked, err := s.ResetPassword(t.Context(), u.ID, secret.FromString(newPassword))
	if err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}
	want := []string{a.ID, b.ID}
	slices.Sort(want)
	slices.Sort(revoked)
	if !slices.Equal(revoked, want) {
		t.Fatalf("ResetPassword revoked %v, want %v", revoked, want)
	}
	checkPassword(t, w, u, newPassword)
	checkLockout(t, w, u, users.Lockout{})
	checkInvalid(t, s, tokA)
	checkInvalid(t, s, tokB)
	checkValid(t, s, tokO, other, o.ID)
	checkEvent(t, passwordEvents(t, w)[0], audit.UserPasswordReset, audit.Success, audit.System, u, `{"sessions_revoked":2}`)
	es := sessionEvents(t, w)
	var targets []string
	for _, e := range es {
		targets = append(targets, e.TargetID)
		if e.Actor != audit.System || string(e.Details) != `{"reason":"password_changed","user_id":"`+u.ID+`"}` {
			t.Errorf("the session.revoked event is %+v %s; want one by the system, for password_changed", e, e.Details)
		}
	}
	slices.Sort(targets)
	if !slices.Equal(targets, want) {
		t.Errorf("session.revoked events about %v, want %v", targets, want)
	}
	if _, err := signIn(t, s, u.Email, newPassword); err != nil {
		t.Errorf("signing in with the new password: %v", err)
	}
	checkNoSecrets(t, w, tokA, tokB, tokO, adminPassword, newPassword)
}

// A reset fails, and changes nothing, for a user without a password, a user
// who doesn't exist, and a password that doesn't meet the policy.
func TestResetPasswordRejected(t *testing.T) {
	t.Parallel()
	w, s, _ := newService(t, password.NewHasher())
	invited, u := w.User(t), userWithPassword(t, w)
	tok, se := session(t, w, s, invited)

	if _, err := s.ResetPassword(t.Context(), invited.ID, secret.FromString(newPassword)); !errors.Is(err, auth.ErrNoPassword) {
		t.Errorf("ResetPassword of a user without a password = %v, want %v", err, auth.ErrNoPassword)
	}
	if cur, err := w.Users.Get(t.Context(), w.DB.Read(), invited.ID); err != nil || cur.HasPassword() {
		t.Errorf("after the reset, the user without a password has one: %v", err)
	}
	checkValid(t, s, tok, invited, se.ID)
	if _, err := s.ResetPassword(t.Context(), ids.New(), secret.FromString(newPassword)); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("ResetPassword of a user who doesn't exist = %v, want %v", err, users.ErrNotFound)
	}
	_, err := s.ResetPassword(t.Context(), u.ID, secret.FromString("too short"))
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Validation || len(e.Details) != 1 ||
		e.Details[0].Location != "password" {
		t.Errorf("ResetPassword to a short password = %v, want a validation error about password", err)
	}
	checkPassword(t, w, u, adminPassword)
	if es := passwordEvents(t, w); len(es) != 0 {
		t.Errorf("the resets recorded %d events, want none", len(es))
	}
}
