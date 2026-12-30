package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// frontendURL is where the test emails link to.
const frontendURL = "https://lab.example.com"

// linkPattern matches the line of a sign-in link's email that holds the
// link, and the token in its fragment.
var linkPattern = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(frontendURL) + `/sign-in#token=(mll_[a-z2-7]{52})$`)

// linkFixture is a SignInLinks in a world of its own, with the Service that it
// uses, the Service's fake clock, and the sender of its outbox.
type linkFixture struct {
	w      *testworld.World
	s      *auth.Service
	links  *auth.SignInLinks
	clock  *clock
	sender *mailtest.Sender
}

func newLinks(t *testing.T) *linkFixture {
	t.Helper()
	w, s, c := newService(t, password.NewHasher())
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	return &linkFixture{w: w, s: s, links: auth.NewSignInLinks(s, outbox, renderer), clock: c, sender: sender}
}

// request requests a sign-in link for the email address, anonymously,
// from testworld's address.
func (f *linkFixture) request(t *testing.T, email string) {
	t.Helper()
	if err := f.links.Request(testworld.Anonymous(t.Context()), email); err != nil {
		t.Fatalf("Request(%q): %v", email, err)
	}
}

// checkSent waits up to 5 seconds for the outbox to send every message
// enqueued so far, fails the test unless it sent n messages in all, and
// returns them. A request enqueues its message before it returns, and the
// outbox deletes a message only after its send, so once the outbox is
// empty no send is under way or still to come.
func (f *linkFixture) checkSent(t *testing.T, n int) []mailtest.Sent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		waiting, err := f.w.DB.Read().ListDueOutboxMessages(t.Context(),
			queries.ListDueOutboxMessagesParams{Now: math.MaxInt64, RowLimit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(waiting) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d messages are still in the outbox", len(waiting))
		}
		time.Sleep(5 * time.Millisecond)
	}
	sent := f.sender.Sent()
	if attempts := f.sender.Attempts(); attempts != n || len(sent) != n {
		t.Fatalf("%d sends, %d of them successful, want %d successful sends", attempts, len(sent), n)
	}
	return sent
}

// tokenOf returns the token of a sign-in link's email to the user.
func tokenOf(t *testing.T, m mailtest.Sent, u users.User) string {
	t.Helper()
	match := linkPattern.FindStringSubmatch(m.Text)
	if m.Kind != mail.KindSignInLink || m.To != u.Email || match == nil {
		t.Fatalf("the email is %+v, want a sign-in link to %s", m, u.Email)
	}
	return match[1]
}

// requestToken requests a sign-in link for the user, and returns the token
// of the email that it sends.
func (f *linkFixture) requestToken(t *testing.T, u users.User) string {
	t.Helper()
	n := len(f.sender.Sent())
	f.request(t, u.Email)
	return tokenOf(t, f.checkSent(t, n+1)[n], u)
}

// redeem redeems the token anonymously, from testworld's address.
func (f *linkFixture) redeem(t *testing.T, tok string) (auth.SignIn, error) {
	t.Helper()
	return f.links.Redeem(testworld.Anonymous(t.Context()), secret.FromString(tok))
}

// failedSignIns returns the auth.sign_in_failed events, newest first.
func failedSignIns(t *testing.T, w *testworld.World) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthSignInFailed)}, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// redeemFails fails the test unless redeeming the token fails with
// ErrInvalidLink, and records one auth.sign_in_failed for the reason,
// about the user with the ID target, or about no one when it's "".
func (f *linkFixture) redeemFails(t *testing.T, tok, target, reason string) {
	t.Helper()
	before := len(failedSignIns(t, f.w))
	if si, err := f.redeem(t, tok); !errors.Is(err, auth.ErrInvalidLink) {
		t.Fatalf("Redeem = %+v, %v; want %v", si, err, auth.ErrInvalidLink)
	}
	es := failedSignIns(t, f.w)
	if len(es) != before+1 {
		t.Fatalf("%d auth.sign_in_failed events recorded, want 1", len(es)-before)
	}
	e := es[0]
	targetType := ""
	if target != "" {
		targetType = "user"
	}
	want := `{"method":"sign_in_link","reason":"` + reason + `"}`
	if e.Outcome != audit.Failed || e.Actor.Type != audit.ActorAnonymous || e.IP != "192.0.2.10" ||
		e.TargetType != targetType || e.TargetID != target || string(e.Details) != want {
		t.Fatalf("the audit event is %+v %s; want one about %q with %s", e, e.Details, target, want)
	}
}

// databaseFiles returns the bytes of the database's files.
func databaseFiles(t *testing.T, w *testworld.World) []byte {
	t.Helper()
	var raw []byte
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(w.DB.Path() + suffix) //nolint:gosec // G304: the test's own database.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		raw = append(raw, b...)
	}
	return raw
}

// A sign-in link's email links to the frontend with the token in the
// fragment, shows the token on its own line, and says when the link
// expires. The database holds the token's hash, and not the token. The
// token signs the user in once, with a session of the method sign_in_link.
func TestSignInLink(t *testing.T) {
	t.Parallel()
	f := newLinks(t)
	u := f.w.User(t)
	start := f.clock.Now()
	f.request(t, " "+strings.ToUpper(u.Email))
	m := f.checkSent(t, 1)[0]
	tok := tokenOf(t, m, u)
	lines := strings.Split(m.Text, "\n")
	for _, line := range []string{
		tok,
		"The link works once, until 2026-03-02 09:15 UTC. A newer link replaces it.",
		"If you didn't ask to sign in to myLab, ignore this email.",
	} {
		if !slices.Contains(lines, line) {
			t.Errorf("the email has no line %q:\n%s", line, m.Text)
		}
	}
	if m.Subject != "Your myLab sign-in link" {
		t.Errorf("the email's subject is %q", m.Subject)
	}

	raw := databaseFiles(t, f.w)
	if !bytes.Contains(raw, []byte(token.Hash([]byte(tok)))) {
		t.Fatal("the database's files don't hold the token's hash: they aren't where the test looks")
	}
	if bytes.Contains(raw, []byte(tok)) {
		t.Error("the database's files hold the token")
	}
	row, err := f.w.DB.Read().GetSignInTokenByHash(t.Context(), token.Hash([]byte(tok)))
	if err != nil {
		t.Fatal(err)
	}
	if row.UserID != u.ID || row.Ip == nil || *row.Ip != "192.0.2.10" ||
		row.CreatedAt != store.TimeToDB(start) || row.ExpiresAt != store.TimeToDB(start.Add(15*time.Minute)) ||
		row.UsedAt != nil || row.SupersededAt != nil {
		t.Errorf("the stored link is %+v, want one of %s from 192.0.2.10, created now and expiring in 15 minutes", row, u.ID)
	}

	f.clock.Advance(time.Minute)
	si, err := f.redeem(t, tok)
	if err != nil {
		t.Fatal(err)
	}
	if si.User.ID != u.ID || !si.User.LastSignInAt.Equal(f.clock.Now()) ||
		si.Session.UserID != u.ID || si.Session.Method != auth.MethodSignInLink || !si.Session.CreatedAt.Equal(f.clock.Now()) {
		t.Errorf("Redeem = %+v, want a session of %s with the method sign_in_link", si, u.ID)
	}
	checkValid(t, f.s, string(si.Token.Reveal()), u, si.Session.ID)
	es := events(t, f.w)
	if e := es[len(es)-1]; e.Action != audit.AuthSignedIn || e.Actor != (audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}) ||
		e.TargetType != "session" || e.TargetID != si.Session.ID || string(e.Details) != `{"method":"sign_in_link"}` {
		t.Errorf("the audit event is %+v %s, want auth.signed_in about the session", e, e.Details)
	}

	// The token signs in once.
	f.redeemFails(t, tok, u.ID, "used")
	if n := len(liveSessions(t, f.s, u)); n != 1 {
		t.Errorf("the user has %d sessions, want 1", n)
	}
	checkNoSecrets(t, f.w, tok)
}

// Every failed redemption is the same ErrInvalidLink, and only the audit
// log tells the reasons apart.
func TestRedeemFailures(t *testing.T) {
	t.Parallel()
	f := newLinks(t)

	unknown, _ := token.New(token.SignInLink)
	f.redeemFails(t, string(unknown.Reveal()), "", "unknown_link")
	f.redeemFails(t, "not a token", "", "unknown_link")
	session, _ := token.New(token.Session)
	f.redeemFails(t, string(session.Reveal()), "", "unknown_link")

	// A newer link supersedes the user's older ones.
	u := f.w.User(t)
	older := f.requestToken(t, u)
	newer := f.requestToken(t, u)
	f.redeemFails(t, older, u.ID, "superseded")
	if _, err := f.redeem(t, newer); err != nil {
		t.Fatal(err)
	}

	// A link works for 15 minutes, to the millisecond.
	u = f.w.User(t)
	inTime := f.requestToken(t, u)
	f.clock.Advance(15*time.Minute - time.Millisecond)
	if _, err := f.redeem(t, inTime); err != nil {
		t.Fatalf("Redeem just before the expiry: %v", err)
	}
	late := f.requestToken(t, u)
	f.clock.Advance(15 * time.Minute)
	f.redeemFails(t, late, u.ID, "expired")

	// A disabled user gets no link, and a link from before they were
	// disabled doesn't sign them in: it's used up, so it doesn't once
	// they're enabled again either.
	u = f.w.User(t)
	before := f.requestToken(t, u)
	sent := len(f.sender.Sent())
	f.w.SetStatus(t, u, users.Disabled)
	f.request(t, u.Email)
	f.checkSent(t, sent)
	f.redeemFails(t, before, u.ID, "user_disabled")
	f.w.SetStatus(t, u, users.Active)
	f.redeemFails(t, before, u.ID, "used")
	if n := len(liveSessions(t, f.s, u)); n != 0 {
		t.Errorf("the user has %d sessions, want none", n)
	}

	// Nor do an unknown email address and one that isn't valid.
	f.request(t, "nobody@mylab.test")
	f.request(t, "not an address")
	f.checkSent(t, sent)
	checkNoSecrets(t, f.w, older, newer, inTime, late, before)
}

// Each email address gets 3 links at once, counted by its normalized form,
// and then one every 5 minutes: 3 per 15 minutes. A request over the limit
// does nothing: it sends no email, and doesn't supersede the last link.
// Other users are affected neither in their limits nor in their links.
func TestSignInLinkEmailLimit(t *testing.T) {
	t.Parallel()
	f := newLinks(t)
	u := f.w.User(t)
	for i, email := range []string{u.Email, strings.ToUpper(u.Email), " " + u.Email + " "} {
		f.request(t, email)
		f.checkSent(t, i+1)
	}
	third := tokenOf(t, f.sender.Sent()[2], u)
	f.request(t, u.Email)
	f.checkSent(t, 3)

	other := f.w.User(t)
	otherTok := f.requestToken(t, other)
	for _, tok := range []string{third, otherTok} {
		if _, err := f.redeem(t, tok); err != nil {
			t.Fatalf("Redeem: %v", err)
		}
	}

	f.clock.Advance(5*time.Minute - time.Millisecond)
	f.request(t, u.Email)
	f.checkSent(t, 4)
	f.clock.Advance(time.Millisecond)
	f.requestToken(t, u)
	f.request(t, u.Email)
	f.checkSent(t, 5)
}

// Of concurrent redemptions of a token, one signs in, and the others fail.
func TestRedeemConcurrently(t *testing.T) {
	t.Parallel()
	f := newLinks(t)
	u := f.w.User(t)
	tok := f.requestToken(t, u)
	const n = 8
	var signedIn, failed atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			_, err := f.links.Redeem(testworld.Anonymous(t.Context()), secret.FromString(tok))
			switch {
			case err == nil:
				signedIn.Add(1)
			case errors.Is(err, auth.ErrInvalidLink):
				failed.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if signedIn.Load() != 1 || failed.Load() != n-1 {
		t.Errorf("%d redemptions signed in and %d failed, want 1 and %d", signedIn.Load(), failed.Load(), n-1)
	}
	if got := len(liveSessions(t, f.s, u)); got != 1 {
		t.Errorf("the user has %d sessions, want 1", got)
	}
}

// The cleanup deletes the links created more than 24 hours ago, used or
// not.
func TestDeleteOldLinks(t *testing.T) {
	t.Parallel()
	f := newLinks(t)
	start := f.clock.Now()
	used := f.requestToken(t, f.w.User(t))
	if _, err := f.redeem(t, used); err != nil {
		t.Fatal(err)
	}
	f.requestToken(t, f.w.User(t))
	// More than two batches of links, which the cleanup deletes too.
	const many = 2000
	bulk := f.w.User(t)
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for i := range many {
			if err := q.CreateSignInToken(ctx, queries.CreateSignInTokenParams{
				ID:        ids.New(),
				UserID:    bulk.ID,
				TokenHash: fmt.Sprintf("%064x", i),
				CreatedAt: store.TimeToDB(start),
				ExpiresAt: store.TimeToDB(start.Add(15 * time.Minute)),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Set(start.Add(time.Hour))
	young := f.w.User(t)
	youngTok := f.requestToken(t, young)

	deleteAt := func(at time.Time, want int64) {
		t.Helper()
		f.clock.Set(at)
		if n, err := f.links.DeleteOldLinks(t.Context()); err != nil || n != want {
			t.Fatalf("DeleteOldLinks at %v = %d, %v; want %d", at.Sub(start), n, err, want)
		}
	}
	deleteAt(start.Add(24*time.Hour), 0)
	deleteAt(start.Add(24*time.Hour+time.Millisecond), 2+many)
	deleteAt(start.Add(25*time.Hour), 0)
	deleteAt(start.Add(25*time.Hour+time.Millisecond), 1)
	// A deleted link is unknown.
	f.redeemFails(t, youngTok, "", "unknown_link")
}

// ssoProvider creates an OpenID Connect provider that enforces the domains,
// a JSON array.
func (f *linkFixture) ssoProvider(t *testing.T, name, domains string, enabled int64) {
	t.Helper()
	by, now := f.w.User(t).ID, store.TimeToDB(f.clock.Now())
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateOIDCProvider(ctx, queries.CreateOIDCProviderParams{
			ID: ids.New(), Name: name, Issuer: "https://id.example.com", ClientID: "mylab", ClientSecret: []byte("sealed"),
			Scopes: `["openid"]`, EnforcedDomains: domains, Enabled: enabled, CreatedAt: now, CreatedBy: by, UpdatedAt: now, UpdatedBy: by,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A user whose email domain a provider enforces gets the notice in place of
// a link, and a link from before doesn't redeem (LATER-06).
func TestSignInLinkEnforcedDomain(t *testing.T) {
	f := newLinks(t)
	u := f.w.User(t)
	domain := u.Email[strings.LastIndexByte(u.Email, '@')+1:]
	// Neither a provider that's disabled nor a parent domain enforces it.
	f.ssoProvider(t, "Off", `["`+domain+`"]`, 0)
	f.ssoProvider(t, "Other", `["sub.`+domain+`","example.net"]`, 1)
	early := f.requestToken(t, u)

	f.ssoProvider(t, "Company SSO", `["`+domain+`"]`, 1)
	f.redeemFails(t, early, u.ID, "sso_enforced")
	f.request(t, u.Email)
	sent := f.checkSent(t, 2)
	text := sent[1].Text
	if sent[1].To != u.Email || !strings.Contains(text, "Company SSO") || strings.Contains(text, "mll_") || strings.Contains(text, "Off") {
		t.Errorf("the notice to %s is:\n%s", sent[1].To, text)
	}
	// Nobody's address gets nothing, as ever.
	f.request(t, "nobody@"+domain)
	f.checkSent(t, 2)
}
