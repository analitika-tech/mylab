package auth_test

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/platform/totp"
)

// mfaFixture signs users in with links, and serves their MFA.
type mfaFixture struct {
	*linkFixture
	mfa *auth.MFA
}

func newMFA(t *testing.T) *mfaFixture {
	t.Helper()
	w, s, c := newService(t, password.NewHasher())
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	f := &linkFixture{w: w, s: s, links: auth.NewSignInLinks(s, outbox, renderer), clock: c, sender: sender}
	return &mfaFixture{linkFixture: f, mfa: auth.NewMFA(s, w.Keyring, outbox, renderer)}
}

// session creates a session of u's, and returns a context of a request
// that it makes, and its ID.
func (f *mfaFixture) session(t *testing.T, u users.User) (context.Context, string) {
	t.Helper()
	var id string
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		tok, se, err := f.s.CreateSession(ctx, q, u.ID, auth.MethodSignInLink)
		tok.Wipe()
		id = se.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return testworld.AsSession(t.Context(), u, id), id
}

// enroll turns MFA on for u, and returns the secret, the recovery codes, and
// the context of the session in which u enrolled.
func (f *mfaFixture) enroll(t *testing.T, u users.User) ([]byte, []string, context.Context) {
	t.Helper()
	ctx, _ := f.session(t, u)
	e, err := f.mfa.StartEnrollment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := totp.Decode(e.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.URI, "otpauth://totp/my-lab:") || !strings.Contains(e.URI, "secret="+e.Secret) {
		t.Errorf("the enrollment's URI is %s", e.URI)
	}
	codes, err := f.mfa.ConfirmEnrollment(ctx, f.code(seed, 0))
	if err != nil {
		t.Fatal(err)
	}
	return seed, codes, ctx
}

// code returns the code of the secret at the clock's time, plus steps.
func (f *mfaFixture) code(seed []byte, steps int64) string {
	return totp.Code(seed, totp.Step(f.clock.Now())+steps)
}

// challenge signs u, whose password is adminPassword, in with it, which
// must answer a second step, and returns its token. (Links are limited to 3
// an address in 15 minutes.)
func (f *mfaFixture) challenge(t *testing.T, u users.User) string {
	t.Helper()
	si, err := f.s.SignInWithPassword(testworld.Anonymous(t.Context()), u.Email, secret.FromString(adminPassword))
	if err != nil {
		t.Fatal(err)
	}
	if si.Challenge == nil || len(si.Token.Reveal()) != 0 || si.Session.ID != "" {
		t.Fatalf("a link of a user with MFA answered %+v, want a second step and no session", si)
	}
	return string(si.Challenge.Token.Reveal())
}

func (f *mfaFixture) complete(t *testing.T, challenge, code, recovery string) (auth.SignIn, error) {
	t.Helper()
	return f.mfa.Complete(testworld.Anonymous(t.Context()), secret.FromString(challenge),
		secret.FromString(code), secret.FromString(recovery))
}

func actions(t *testing.T, w *testworld.World, prefix string) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: prefix}, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

var recoveryCodePattern = regexp.MustCompile(`^[a-z2-7]{4}-[a-z2-7]{4}-[a-z2-7]{4}-[a-z2-7]{4}$`)

func TestEnrollment(t *testing.T) {
	f := newMFA(t)
	u := f.w.User(t)
	other, otherID := f.session(t, u)
	_ = other

	ctx, current := f.session(t, u)
	if _, err := f.mfa.ConfirmEnrollment(ctx, "123456"); !errors.Is(err, auth.ErrNoEnrollment) {
		t.Errorf("a confirmation without an enrollment: %v, want ErrNoEnrollment", err)
	}
	e, err := f.mfa.StartEnrollment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := totp.Decode(e.Secret)
	if len(seed) != totp.SecretLen {
		t.Errorf("the secret has %d bytes, want %d", len(seed), totp.SecretLen)
	}
	if _, err := f.mfa.ConfirmEnrollment(ctx, f.code(seed, 3)); !errors.Is(err, auth.ErrInvalidMFACode) {
		t.Errorf("a wrong code: %v, want ErrInvalidMFACode", err)
	}
	codes, err := f.mfa.ConfirmEnrollment(ctx, f.code(seed, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 10 {
		t.Errorf("%d recovery codes, want 10", len(codes))
	}
	for _, c := range codes {
		if !recoveryCodePattern.MatchString(c) {
			t.Errorf("the recovery code %q isn't of 16 base32 letters in groups of 4", c)
		}
	}
	if _, err := f.mfa.StartEnrollment(ctx); !errors.Is(err, auth.ErrMFAAlreadyEnabled) {
		t.Errorf("a second enrollment: %v, want ErrMFAAlreadyEnabled", err)
	}

	// The other session is revoked, and the current one passed MFA.
	if err := f.s.CheckSession(t.Context(), otherID); err == nil {
		t.Error("the user's other session is still valid after the enrollment")
	}
	sessions, err := f.s.ListOwnSessions(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != current || !sessions[0].MFA {
		t.Errorf("the sessions are %+v, want only the current one, as having passed MFA", sessions)
	}
	if es := actions(t, f.w, string(audit.MFAEnrolled)); len(es) != 1 || !strings.Contains(string(es[0].Details), `"sessions_revoked":1`) {
		t.Errorf("the mfa.enrolled events are %+v", es)
	}

	// Neither the secret nor a recovery code is in the database's files.
	files := databaseFiles(t, f.w)
	if bytes.Contains(files, []byte(e.Secret)) || bytes.Contains(files, seed) {
		t.Error("the database holds the secret in the clear")
	}
	for _, c := range codes {
		if bytes.Contains(files, []byte(c)) || bytes.Contains(files, []byte(strings.ReplaceAll(c, "-", ""))) {
			t.Errorf("the database holds the recovery code %s", c)
		}
	}
}

func TestEnrollmentExpires(t *testing.T) {
	f := newMFA(t)
	u := f.w.User(t)
	ctx, _ := f.session(t, u)
	e, err := f.mfa.StartEnrollment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := totp.Decode(e.Secret)
	f.clock.Advance(10 * time.Minute)
	if _, err := f.mfa.ConfirmEnrollment(ctx, f.code(seed, 0)); !errors.Is(err, auth.ErrNoEnrollment) {
		t.Errorf("a confirmation after 10 minutes: %v, want ErrNoEnrollment", err)
	}
}

func TestSecondStep(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)

	// A link answers a second step, and is used up all the same.
	link := f.requestToken(t, u)
	si, err := f.redeem(t, link)
	if err != nil || si.Challenge == nil {
		t.Fatalf("the link answered %+v, %v, want a second step", si, err)
	}
	if !strings.HasPrefix(string(si.Challenge.Token.Reveal()), "mlc_") || !si.Challenge.ExpiresAt.Equal(f.clock.Now().Add(5*time.Minute)) {
		t.Errorf("the second step is %s, expiring at %s", si.Challenge.Token.Reveal(), si.Challenge.ExpiresAt)
	}
	if _, err := f.redeem(t, link); !errors.Is(err, auth.ErrInvalidLink) {
		t.Errorf("the link a second time: %v, want ErrInvalidLink", err)
	}

	f.clock.Advance(time.Minute)
	code := f.code(seed, 0)
	done, err := f.complete(t, string(si.Challenge.Token.Reveal()), code, "")
	if err != nil {
		t.Fatal(err)
	}
	if done.Session.Method != auth.MethodSignInLink || !done.Session.MFA || !strings.HasPrefix(string(done.Token.Reveal()), "mls_") {
		t.Errorf("the second step signed in with %+v", done.Session)
	}
	// A challenge works once, and a code too.
	if _, err := f.complete(t, string(si.Challenge.Token.Reveal()), code, ""); !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("the challenge a second time: %v, want ErrInvalidChallenge", err)
	}
	if _, err := f.complete(t, f.challenge(t, u), code, ""); !errors.Is(err, auth.ErrInvalidMFACode) {
		t.Errorf("the same code in a new challenge: %v, want ErrInvalidMFACode", err)
	}
	// Exactly one of a code and a recovery code.
	if _, err := f.complete(t, f.challenge(t, u), "", ""); err == nil {
		t.Error("a second step without a code: no error")
	}
	// An expired challenge.
	ch := f.challenge(t, u)
	f.clock.Advance(5 * time.Minute)
	if _, err := f.complete(t, ch, f.code(seed, 0), ""); !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("an expired challenge: %v, want ErrInvalidChallenge", err)
	}
	signedIn := actions(t, f.w, string(audit.AuthSignedIn))
	if len(signedIn) != 1 || !strings.Contains(string(signedIn[0].Details), `"mfa":"totp"`) ||
		!strings.Contains(string(signedIn[0].Details), `"method":"sign_in_link"`) {
		t.Errorf("the auth.signed_in events are %+v", signedIn)
	}
	checkNoSecrets(t, f.w, code, string(si.Challenge.Token.Reveal()))
}

func TestSecondStepLockout(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	f.clock.Advance(time.Minute)
	n := len(f.sender.Sent())

	ch := f.challenge(t, u)
	wrong := f.code(seed, 5)
	for i := range 4 {
		if _, err := f.complete(t, ch, wrong, ""); !errors.Is(err, auth.ErrInvalidMFACode) {
			t.Fatalf("wrong code %d: %v, want ErrInvalidMFACode", i+1, err)
		}
	}
	// The fifth ends the challenge and locks the second step.
	if _, err := f.complete(t, ch, wrong, ""); !errors.Is(err, auth.ErrMFALocked) {
		t.Fatalf("the fifth wrong code: %v, want ErrMFALocked", err)
	}
	if _, err := f.complete(t, ch, f.code(seed, 0), ""); !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("the ended challenge: %v, want ErrInvalidChallenge", err)
	}
	// The right code fails during the lockout, in a new challenge too.
	if _, err := f.complete(t, f.challenge(t, u), f.code(seed, 0), ""); !errors.Is(err, auth.ErrMFALocked) {
		t.Errorf("the right code during the lockout: %v, want ErrMFALocked", err)
	}
	sent := f.checkSent(t, n+1)
	if locked := sent[n]; locked.Kind != mail.KindMFALocked || locked.To != u.Email {
		t.Errorf("the emails are %+v, want the lockout's", sent[n:])
	}
	if es := actions(t, f.w, string(audit.AuthMFALocked)); len(es) != 1 {
		t.Errorf("%d auth.mfa_locked events, want 1", len(es))
	}

	f.clock.Advance(15 * time.Minute)
	if _, err := f.complete(t, f.challenge(t, u), f.code(seed, 0), ""); err != nil {
		t.Errorf("the right code after the lockout: %v", err)
	}
}

func TestRecoveryCodes(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, codes, ctx := f.enroll(t, u)
	n := len(f.sender.Sent())

	// In capitals, without hyphens: it still works, once.
	code := strings.ToUpper(strings.ReplaceAll(codes[3], "-", ""))
	si, err := f.complete(t, f.challenge(t, u), "", code)
	if err != nil {
		t.Fatal(err)
	}
	if !si.Session.MFA {
		t.Error("the recovery code's session didn't pass MFA")
	}
	if _, err := f.complete(t, f.challenge(t, u), "", codes[3]); !errors.Is(err, auth.ErrInvalidMFACode) {
		t.Errorf("a used recovery code: %v, want ErrInvalidMFACode", err)
	}
	sent := f.checkSent(t, n+1)
	if m := sent[n]; m.Kind != mail.KindMFARecoveryCodeUsed || !strings.Contains(m.Text, "9 of yours are left") {
		t.Errorf("the email after the recovery code is %+v", m)
	}

	// New codes replace the old ones.
	f.clock.Advance(time.Minute)
	fresh, err := f.mfa.RegenerateRecoveryCodes(ctx, f.code(seed, 0), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.complete(t, f.challenge(t, u), "", codes[4]); !errors.Is(err, auth.ErrInvalidMFACode) {
		t.Errorf("an old recovery code: %v, want ErrInvalidMFACode", err)
	}
	if _, err := f.complete(t, f.challenge(t, u), "", fresh[0]); err != nil {
		t.Errorf("a new recovery code: %v", err)
	}
	checkNoSecrets(t, f.w, codes[3], fresh[0], strings.ReplaceAll(fresh[0], "-", ""))
}

func TestDisableAndReset(t *testing.T) {
	f := newMFA(t)
	u := f.w.User(t)
	seed, codes, ctx := f.enroll(t, u)
	f.clock.Advance(time.Minute)

	if err := f.mfa.Disable(ctx, f.code(seed, 4), ""); !errors.Is(err, auth.ErrInvalidMFACode) {
		t.Errorf("turning MFA off with a wrong code: %v, want ErrInvalidMFACode", err)
	}
	if err := f.mfa.Disable(ctx, "", codes[0]); err != nil {
		t.Fatalf("turning MFA off with a recovery code: %v", err)
	}
	// The recovery code's email.
	if m := f.checkSent(t, 1)[0]; m.Kind != mail.KindMFARecoveryCodeUsed {
		t.Errorf("the email after turning MFA off with a recovery code is %+v", m)
	}
	if err := f.mfa.Disable(ctx, f.code(seed, 0), ""); !errors.Is(err, auth.ErrMFANotEnabled) {
		t.Errorf("turning MFA off again: %v, want ErrMFANotEnabled", err)
	}
	// A link signs in at once again.
	if si, err := f.redeem(t, f.requestToken(t, u)); err != nil || si.Challenge != nil {
		t.Errorf("a link after MFA is off: %+v, %v, want a session", si, err)
	}

	// The host's reset.
	f.enroll(t, u)
	on, err := f.s.ResetMFA(t.Context(), u.ID)
	if err != nil || !on {
		t.Fatalf("ResetMFA = %t, %v", on, err)
	}
	if si, err := f.redeem(t, f.requestToken(t, u)); err != nil || si.Challenge != nil {
		t.Errorf("a link after the reset: %+v, %v, want a session", si, err)
	}
	if on, err := f.s.ResetMFA(t.Context(), u.ID); err != nil || on {
		t.Errorf("ResetMFA of a user without MFA = %t, %v", on, err)
	}
	if es := actions(t, f.w, string(audit.MFAReset)); len(es) != 1 || es[0].Actor.Type != audit.ActorSystem {
		t.Errorf("the mfa.reset events are %+v", es)
	}
}

func TestSecondStepOfDisabledUser(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	ch := f.challenge(t, u)
	f.w.SetStatus(t, u, users.Disabled)
	if _, err := f.complete(t, ch, f.code(seed, 1), ""); !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("a disabled user's second step: %v, want ErrInvalidChallenge", err)
	}
}

// gateSealer holds the first Open after it's armed until release closes:
// the Open of prove, which comes after the check of the lockout outside the
// write transaction, and before it. (From the review of LATER-05.)
type gateSealer struct {
	auth.Sealer
	mu      sync.Mutex
	armed   bool
	reached chan struct{}
	release chan struct{}
}

func (g *gateSealer) Open(ctx context.Context, f encryption.Field, c []byte) (secret.Value, error) {
	g.mu.Lock()
	hold := g.armed
	g.armed = false
	g.mu.Unlock()
	if hold {
		close(g.reached)
		<-g.release
	}
	return g.Sealer.Open(ctx, f, c)
}

func (g *gateSealer) arm() {
	g.mu.Lock()
	g.armed = true
	g.mu.Unlock()
}

func newGatedMFA(t *testing.T) (*mfaFixture, *gateSealer) {
	t.Helper()
	w, s, c := newService(t, password.NewHasher())
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	g := &gateSealer{Sealer: w.Keyring, reached: make(chan struct{}), release: make(chan struct{})}
	lf := &linkFixture{w: w, s: s, links: auth.NewSignInLinks(s, outbox, renderer), clock: c, sender: sender}
	return &mfaFixture{linkFixture: lf, mfa: auth.NewMFA(s, g, outbox, renderer)}, g
}

// lockWhileHeld locks u's second step with five wrong codes while the
// gated call is held, and checks that it's locked.
func (f *mfaFixture) lockWhileHeld(t *testing.T, u users.User, seed []byte) {
	t.Helper()
	ch := f.challenge(t, u)
	for range 5 {
		_, _ = f.complete(t, ch, f.code(seed, 5), "")
	}
	if _, err := f.complete(t, f.challenge(t, u), f.code(seed, 0), ""); !errors.Is(err, auth.ErrMFALocked) {
		t.Fatalf("the second step isn't locked: %v", err)
	}
}

// A right code checked before a concurrent wrong code locked the second step
// doesn't sign in once the lock is there, nor clears it.
func TestCompleteDuringLockout(t *testing.T) {
	f, g := newGatedMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	f.clock.Advance(time.Minute)

	right := f.challenge(t, u)
	g.arm()
	done := make(chan error, 1)
	go func() {
		_, err := f.mfa.Complete(testworld.Anonymous(context.Background()), secret.FromString(right),
			secret.FromString(f.code(seed, 0)), secret.Value{})
		done <- err
	}()
	<-g.reached
	f.lockWhileHeld(t, u, seed)
	close(g.release)
	if err := <-done; !errors.Is(err, auth.ErrMFALocked) {
		t.Errorf("the right code in flight during the lockout: %v, want ErrMFALocked", err)
	}
	if _, err := f.complete(t, f.challenge(t, u), f.code(seed, 1), ""); !errors.Is(err, auth.ErrMFALocked) {
		t.Errorf("a right code after it: %v, want the lock to stand", err)
	}
}

// Nor does it turn MFA off.
func TestDisableDuringLockout(t *testing.T) {
	f, g := newGatedMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, ctx := f.enroll(t, u)
	f.clock.Advance(time.Minute)

	g.arm()
	done := make(chan error, 1)
	go func() { done <- f.mfa.Disable(ctx, f.code(seed, 0), "") }()
	<-g.reached
	f.lockWhileHeld(t, u, seed)
	close(g.release)
	if err := <-done; !errors.Is(err, auth.ErrMFALocked) {
		t.Errorf("turning MFA off with a code in flight during the lockout: %v, want ErrMFALocked", err)
	}
	if on, err := f.s.MFAEnabledAt(t.Context(), u.ID); err != nil || on == nil {
		t.Errorf("MFA after it: %v, %v, want on", on, err)
	}
}

// Every use of a recovery code emails the user and records
// mfa.recovery_code_used: to make new codes and to turn MFA off too.
func TestRecoveryCodeUsedOutsideSignIn(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	_, codes, ctx := f.enroll(t, u)
	n := len(f.sender.Sent())
	fresh, err := f.mfa.RegenerateRecoveryCodes(ctx, "", codes[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := f.mfa.Disable(ctx, "", fresh[0]); err != nil {
		t.Fatal(err)
	}
	sent := f.checkSent(t, n+2)
	for i, want := range []string{"make new recovery codes", "turn off your MFA"} {
		if m := sent[n+i]; m.Kind != mail.KindMFARecoveryCodeUsed || !strings.Contains(m.Text, "was used to "+want) {
			t.Errorf("email %d is %+v, want one about a recovery code used to %s", i, m, want)
		}
	}
	es := actions(t, f.w, string(audit.MFARecoveryCodeUsed))
	if len(es) != 2 || !strings.Contains(string(es[0].Details), "turn_off_mfa") ||
		!strings.Contains(string(es[1].Details), "regenerate_recovery_codes") {
		t.Errorf("the mfa.recovery_code_used events are %+v", es)
	}
}

// What ends a user's sessions deletes their pending second steps too: a
// password change, a reset, an admin's revocation.
func TestSessionsEndChallenges(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	f.clock.Advance(time.Minute)
	ch := f.challenge(t, u)
	if err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := f.s.RevokeSessions(ctx, q, u.ID, "", auth.ReasonRevokedByAdmin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.complete(t, ch, f.code(seed, 0), ""); !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("a second step after the sessions were revoked: %v, want ErrInvalidChallenge", err)
	}
}

// A wrong code of a challenge that was deleted meanwhile is an ended
// challenge, not a failure of the master's.
func TestWrongCodeOfDeletedChallenge(t *testing.T) {
	f, g := newGatedMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	f.clock.Advance(time.Minute)
	ch := f.challenge(t, u)
	g.arm()
	done := make(chan error, 1)
	go func() {
		_, err := f.mfa.Complete(testworld.Anonymous(context.Background()), secret.FromString(ch),
			secret.FromString(f.code(seed, 5)), secret.Value{})
		done <- err
	}()
	<-g.reached
	if err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return q.DeleteUserMFAChallenges(ctx, u.ID)
	}); err != nil {
		t.Fatal(err)
	}
	close(g.release)
	if err := <-done; !errors.Is(err, auth.ErrInvalidChallenge) {
		t.Errorf("a wrong code of a deleted challenge: %v, want ErrInvalidChallenge", err)
	}
}

// On a master without email, a lockout works, and is audited, without an
// email.
func TestSecondStepLockoutWithoutEmail(t *testing.T) {
	f := newMFA(t)
	u := userWithPassword(t, f.w)
	seed, _, _ := f.enroll(t, u)
	f.clock.Advance(time.Minute)
	n := len(f.sender.Sent())
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	f.mfa = auth.NewMFA(f.s, f.w.Keyring, mailtest.NoEmail(f.w.DB, f.w.Keyring, f.w.Audit), renderer)
	ch := f.challenge(t, u)
	for i := range 5 {
		_, err = f.complete(t, ch, f.code(seed, 5), "")
		if i < 4 && !errors.Is(err, auth.ErrInvalidMFACode) {
			t.Fatalf("wrong code %d = %v, want ErrInvalidMFACode", i+1, err)
		}
	}
	if !errors.Is(err, auth.ErrMFALocked) {
		t.Errorf("the fifth wrong code = %v, want ErrMFALocked", err)
	}
	if got := actions(t, f.w, string(audit.AuthMFALocked)); len(got) != 1 {
		t.Errorf("%d auth.mfa_locked events, want 1", len(got))
	}
	f.checkSent(t, n)
}
