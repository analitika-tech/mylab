package auth_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// wrongPassword is a password that no test user has.
const wrongPassword = "wrong horse battery staple"

// signIn signs in anonymously, from testworld's address, with the email
// address and the password.
func signIn(t *testing.T, s *auth.Service, email, pw string) (auth.SignIn, error) {
	t.Helper()
	return s.SignInWithPassword(testworld.Anonymous(t.Context()), email, secret.FromString(pw))
}

// signInFails fails the test unless signing in with the email address and
// the password fails with ErrInvalidCredentials.
func signInFails(t *testing.T, s *auth.Service, email, pw string) {
	t.Helper()
	if si, err := signIn(t, s, email, pw); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("SignInWithPassword(%q) = %+v, %v; want %v", email, si, err, auth.ErrInvalidCredentials)
	}
}

// failures returns the auth.sign_in_failed events, newest first.
func failures(t *testing.T, w *testworld.World) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthSignInFailed)}, "", 100)
	if err != nil || len(es) == 0 {
		t.Fatalf("%d auth.sign_in_failed events, %v", len(es), err)
	}
	return es
}

// checkLockout fails the test unless the user's lockout is want.
func checkLockout(t *testing.T, w *testworld.World, u users.User, want users.Lockout) {
	t.Helper()
	got := lockout(t, w, u)
	if got.FailedSignIns != want.FailedSignIns || !got.FailedSignInsSince.Equal(want.FailedSignInsSince) ||
		!got.LockedUntil.Equal(want.LockedUntil) {
		t.Fatalf("the lockout is %+v, want %+v", got, want)
	}
}

// Every failed sign-in gets the same error, and runs one verification:
// against the user's hash, or the dummy one without a hash. Only the audit
// log tells the reasons apart, and leaves out an email address that isn't
// valid, which could be a password typed into the wrong field.
func TestSignInFailures(t *testing.T) {
	t.Parallel()
	hasher := &countingHasher{Hasher: password.NewHasher()}
	w, s, c := newService(t, hasher)
	u := userWithPassword(t, w)
	noPassword := w.User(t)
	disabled := userWithPassword(t, w)
	w.SetStatus(t, disabled, users.Disabled)
	details := func(email, reason string) string {
		return `{"email":"` + email + `","method":"password","reason":"` + reason + `"}`
	}

	for _, tc := range []struct {
		name, email, password string
		// target is the ID of the user whom the event is about, if any.
		target  string
		details string
		// verify and dummy are how many verifications against a user's
		// hash, and how many dummy ones, the attempt runs.
		verify, dummy int64
	}{
		{"unknown email", "nobody@mylab.test", adminPassword, "", details("nobody@mylab.test", "unknown_email"), 0, 1},
		{"invalid email", adminPassword, adminPassword, "", `{"method":"password","reason":"unknown_email"}`, 0, 1},
		{"no password", noPassword.Email, adminPassword, noPassword.ID, details(noPassword.Email, "no_password"), 0, 1},
		{"wrong password", " " + strings.ToUpper(u.Email), wrongPassword, u.ID, details(u.Email, "wrong_password"), 1, 0},
		{"disabled user", disabled.Email, adminPassword, disabled.ID, details(disabled.Email, "user_disabled"), 1, 0},
	} {
		signInFails(t, s, tc.email, tc.password)
		if verify, dummy := hasher.counts(); verify != tc.verify || dummy != tc.dummy {
			t.Errorf("%s: %d verifications and %d dummy ones, want %d and %d", tc.name, verify, dummy, tc.verify, tc.dummy)
		}
		e := failures(t, w)[0]
		targetType := ""
		if tc.target != "" {
			targetType = "user"
		}
		if e.Outcome != audit.Failed || e.Actor.Type != audit.ActorAnonymous || e.IP != "192.0.2.10" ||
			e.TargetType != targetType || e.TargetID != tc.target || string(e.Details) != tc.details {
			t.Errorf("%s: the audit event is %+v %s; want one about %q with %s", tc.name, e, e.Details, tc.target, tc.details)
		}
	}
	// Only the wrong password counts towards the lockout.
	checkLockout(t, w, u, users.Lockout{FailedSignIns: 1, FailedSignInsSince: c.Now()})
	checkNoSecrets(t, w, adminPassword, wrongPassword)
}

// Five wrong passwords within 15 minutes lock the account for 15 minutes,
// during which even the right password fails, without counting or extending
// the lockout. Then the right password works, and resets the count.
func TestLockout(t *testing.T) {
	t.Parallel()
	w, s, c := newService(t, password.NewHasher())
	u := userWithPassword(t, w)

	// Failures from 15 minutes ago no longer count: the count starts over.
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return w.Users.SetLockout(ctx, q, u.ID, users.Lockout{FailedSignIns: 4, FailedSignInsSince: c.Now().Add(-15 * time.Minute)})
	})
	if err != nil {
		t.Fatal(err)
	}
	signInFails(t, s, u.Email, wrongPassword)
	checkLockout(t, w, u, users.Lockout{FailedSignIns: 1, FailedSignInsSince: c.Now()})

	// Four more, concurrent ones, make five within the window, which lock
	// the account.
	c.Advance(15*time.Minute - time.Millisecond)
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = signIn(t, s, u.Email, wrongPassword) })
	}
	wg.Wait()
	for _, err := range errs {
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("a wrong password: %v, want %v", err, auth.ErrInvalidCredentials)
		}
	}
	lockedUntil := c.Now().Add(15 * time.Minute)
	checkLockout(t, w, u, users.Lockout{LockedUntil: lockedUntil})
	locked := 0
	for _, e := range failures(t, w) {
		if strings.Contains(string(e.Details), `"locked":true`) {
			locked++
		}
	}
	if locked != 1 {
		t.Errorf("%d failures record that they locked the account, want 1", locked)
	}

	// Until the lockout ends, the right password fails too.
	c.Set(lockedUntil.Add(-time.Millisecond))
	signInFails(t, s, u.Email, adminPassword)
	if e := failures(t, w)[0]; string(e.Details) != `{"email":"`+u.Email+`","method":"password","reason":"locked"}` {
		t.Errorf("the failure during the lockout records %s", e.Details)
	}
	checkLockout(t, w, u, users.Lockout{LockedUntil: lockedUntil})

	// Then it works, and resets the lockout.
	c.Set(lockedUntil)
	si, err := signIn(t, s, u.Email, adminPassword)
	if err != nil {
		t.Fatalf("SignInWithPassword after the lockout: %v", err)
	}
	checkLockout(t, w, u, users.Lockout{})
	tok := string(si.Token.Reveal())
	checkValid(t, s, tok, u, si.Session.ID)
	if si.Session.UserID != u.ID || si.Session.Method != auth.MethodPassword || !si.Session.CreatedAt.Equal(c.Now()) ||
		si.User.ID != u.ID || !si.User.LastSignInAt.Equal(c.Now()) {
		t.Errorf("the sign-in is %+v, %+v", si.Session, si.User)
	}
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthSignedIn)}, "", 10)
	if err != nil || len(es) != 1 {
		t.Fatalf("%d auth.signed_in events, %v; want 1", len(es), err)
	}
	if e := es[0]; e.Outcome != audit.Success || e.Actor != (audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}) ||
		e.TargetType != "session" || e.TargetID != si.Session.ID || string(e.Details) != `{"method":"password"}` {
		t.Errorf("the auth.signed_in event is %+v %s", e, e.Details)
	}
	checkNoSecrets(t, w, tok, adminPassword, wrongPassword)
}

// weakHash returns the PHC string of a hash of pw with weaker parameters
// than the current ones, as an older master could have made.
func weakHash(t *testing.T, pw string) string {
	t.Helper()
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key := argon2.IDKey([]byte(pw), salt, 1, 1024, 1, 32)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=1024,t=1,p=1$%s$%s", argon2.Version, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// A sign-in replaces a hash with old parameters by one with the current
// ones, which isn't a password change.
func TestSignInRehash(t *testing.T) {
	t.Parallel()
	w, s, _ := newService(t, password.NewHasher())
	weak := weakHash(t, adminPassword)
	u := setPassword(t, w, w.User(t), secret.FromString(weak))
	if _, err := signIn(t, s, u.Email, adminPassword); err != nil {
		t.Fatalf("SignInWithPassword with a weak hash: %v", err)
	}
	cur, err := w.Users.Get(t.Context(), w.DB.Read(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(cur.PasswordHash.Reveal()) == weak || !cur.PasswordChangedAt.Equal(u.PasswordChangedAt) {
		t.Fatalf("after the sign-in, the hash is the old one, or the password changed at %v", cur.PasswordChangedAt)
	}
	match, rehash, err := password.NewHasher().Verify(t.Context(), secret.FromString(adminPassword), cur.PasswordHash)
	if err != nil || !match || rehash {
		t.Errorf("the new hash: match %v, rehash %v, %v; want a match with the current parameters", match, rehash, err)
	}
}
