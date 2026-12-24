package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// userCodeForm is the form of a user code, as people see it.
var userCodeForm = regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`)

// deviceFixture is a DeviceLogins in a world of its own, with the Service
// that it uses and the Service's fake clock.
type deviceFixture struct {
	w       *testworld.World
	s       *auth.Service
	devices *auth.DeviceLogins
	clock   *clock
}

func newDevices(t *testing.T) *deviceFixture {
	t.Helper()
	w, s, c := newService(t, password.NewHasher())
	return &deviceFixture{w: w, s: s, devices: auth.NewDeviceLogins(s, frontendURL+"/"), clock: c}
}

// client returns the context of an anonymous request of the client that
// signs in, which has an address and a User-Agent of its own.
func client(ctx context.Context) context.Context {
	return request.NewContext(ctx, request.Info{
		ID:        ids.New(),
		ClientIP:  netip.MustParseAddr("198.51.100.7"),
		UserAgent: "labctl/test",
	})
}

// start starts a login of a client that's called labctl on build-01.
func (f *deviceFixture) start(t *testing.T) auth.StartedDeviceLogin {
	t.Helper()
	l, err := f.devices.Start(client(t.Context()), "labctl on build-01")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// browser returns the context of a request by the user, in a new session.
func (f *deviceFixture) browser(t *testing.T, u users.User) context.Context {
	t.Helper()
	_, se := session(t, f.w, f.s, u)
	return testworld.AsSession(t.Context(), u, se.ID)
}

// approved starts a login that the user approves.
func (f *deviceFixture) approved(t *testing.T, u users.User) auth.StartedDeviceLogin {
	t.Helper()
	l := f.start(t)
	if err := f.devices.Approve(f.browser(t, u), l.UserCode); err != nil {
		t.Fatal(err)
	}
	return l
}

// redeem redeems the device code of l, as the client.
func (f *deviceFixture) redeem(t *testing.T, l auth.StartedDeviceLogin) (auth.SignIn, error) {
	t.Helper()
	return f.devices.Redeem(client(t.Context()), l.DeviceCode)
}

// row returns the stored login of l.
func (f *deviceFixture) row(t *testing.T, l auth.StartedDeviceLogin) queries.DeviceLogin {
	t.Helper()
	row, err := f.w.DB.Read().GetDeviceLoginByHash(t.Context(), token.Hash(l.DeviceCode.Reveal()))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// redeemFails fails the test unless redeeming the device code fails with
// want, and records one auth.sign_in_failed for the reason, about the login
// with the ID target, or about nothing when it's "".
func (f *deviceFixture) redeemFails(t *testing.T, code secret.Value, target, reason string, want error) {
	t.Helper()
	before := len(failedSignIns(t, f.w))
	if si, err := f.devices.Redeem(client(t.Context()), code); !errors.Is(err, want) {
		t.Fatalf("Redeem = %+v, %v; want %v", si, err, want)
	}
	es := failedSignIns(t, f.w)
	if len(es) != before+1 {
		t.Fatalf("%d auth.sign_in_failed events recorded, want 1", len(es)-before)
	}
	e, targetType := es[0], ""
	if target != "" {
		targetType = "device_login"
	}
	details := `{"method":"device","reason":"` + reason + `"}`
	if e.Outcome != audit.Failed || e.Actor.Type != audit.ActorAnonymous || e.IP != "198.51.100.7" ||
		e.TargetType != targetType || e.TargetID != target || string(e.Details) != details {
		t.Fatalf("the audit event is %+v %s; want one about %q with %s", e, e.Details, target, details)
	}
}

// A client starts a login and polls, a user previews and approves it in
// their own session, and the client gets a session of that user, once. The
// session has the client's name, address and User-Agent, not the browser's.
// Neither the database nor the audit log holds the device code.
func TestDeviceLogin(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	u := f.w.User(t)
	start := f.clock.Now()
	l := f.start(t)
	code := string(l.DeviceCode.Reveal())
	if !token.DeviceCode.Valid(l.DeviceCode.Reveal()) || !strings.HasPrefix(code, "mld_") {
		t.Errorf("the device code is %q, want an mld_ token", code)
	}
	if !userCodeForm.MatchString(l.UserCode) || l.VerificationURL != frontendURL+"/device" ||
		l.VerificationURLComplete != frontendURL+"/device?code="+l.UserCode || !l.ExpiresAt.Equal(start.Add(15*time.Minute)) {
		t.Errorf("the login is %+v", l)
	}

	// Polling a pending login records nothing.
	recorded := len(events(t, f.w))
	for range 3 {
		if _, err := f.redeem(t, l); !errors.Is(err, auth.ErrDeviceLoginPending) {
			t.Fatalf("redeeming a pending login: %v", err)
		}
	}
	if n := len(events(t, f.w)); n != recorded {
		t.Errorf("polling recorded %d events", n-recorded)
	}

	f.clock.Advance(time.Minute)
	browser := f.browser(t, u)
	before := f.row(t, l)
	want := auth.DeviceLogin{
		UserCode: l.UserCode, ClientName: "labctl on build-01", IP: "198.51.100.7", UserAgent: "labctl/test",
		CreatedAt: start, ExpiresAt: start.Add(15 * time.Minute),
	}
	// Case, white space and hyphens don't matter.
	half := len(l.UserCode) / 2
	for _, typed := range []string{
		l.UserCode, strings.ToLower(l.UserCode), strings.ReplaceAll(l.UserCode, "-", ""),
		" " + l.UserCode[:2] + " " + l.UserCode[2:half] + "\u2013" + l.UserCode[half+1:] + "\n",
	} {
		got, err := f.devices.Preview(browser, typed)
		got.CreatedAt, got.ExpiresAt = got.CreatedAt.UTC(), got.ExpiresAt.UTC()
		if err != nil || got != want {
			t.Errorf("Preview(%q) = %+v, %v; want %+v", typed, got, err, want)
		}
	}
	if after := f.row(t, l); after.Status != before.Status || after.DecidedAt != nil {
		t.Errorf("the previews changed the login to %+v", after)
	}

	if err := f.devices.Approve(browser, strings.ToLower(l.UserCode)); err != nil {
		t.Fatal(err)
	}
	row := f.row(t, l)
	es := events(t, f.w)
	if e := es[len(es)-1]; e.Action != audit.DeviceLoginApproved || e.Actor.ID != u.ID || e.IP != "192.0.2.10" ||
		e.TargetType != "device_login" || e.TargetID != row.ID ||
		string(e.Details) != `{"client_ip":"198.51.100.7","client_name":"labctl on build-01"}` {
		t.Errorf("the audit event is %+v %s, want device_login.approved", e, e.Details)
	}

	f.clock.Advance(time.Minute)
	si, err := f.redeem(t, l)
	if err != nil {
		t.Fatal(err)
	}
	if si.User.ID != u.ID || !si.User.LastSignInAt.Equal(f.clock.Now()) || si.Session.UserID != u.ID ||
		si.Session.Method != auth.MethodDevice || si.Session.ClientName != "labctl on build-01" {
		t.Errorf("Redeem = %+v, want a device session of %s", si, u.ID)
	}
	checkValid(t, f.s, string(si.Token.Reveal()), u, si.Session.ID)
	es = events(t, f.w)
	if e := es[len(es)-1]; e.Action != audit.AuthSignedIn || e.Actor != (audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}) ||
		e.TargetType != "session" || e.TargetID != si.Session.ID || e.IP != "198.51.100.7" || e.UserAgent != "labctl/test" ||
		string(e.Details) != `{"method":"device"}` {
		t.Errorf("the audit event is %+v %s, want auth.signed_in about the session", e, e.Details)
	}
	write, err := f.w.DB.Read().ListLiveUserSessions(t.Context(), queries.ListLiveUserSessionsParams{UserID: u.ID, RowLimit: 10})
	if err != nil || len(write) != 2 {
		t.Fatalf("the user's sessions are %+v, %v; want the browser's and the client's", write, err)
	}
	if b, c := write[0], write[1]; b.ClientName != nil || c.ID != si.Session.ID || c.Ip == nil || *c.Ip != "198.51.100.7" ||
		c.UserAgent == nil || *c.UserAgent != "labctl/test" {
		t.Errorf("the sessions are %+v and %+v, want the client's address and User-Agent on the second", b, c)
	}

	f.redeemFails(t, l.DeviceCode, row.ID, "redeemed", auth.ErrInvalidDeviceLogin)
	raw := databaseFiles(t, f.w)
	if !bytes.Contains(raw, []byte(token.Hash([]byte(code)))) {
		t.Fatal("the database's files don't hold the device code's hash: they aren't where the test looks")
	}
	if bytes.Contains(raw, []byte(code)) {
		t.Error("the database's files hold the device code")
	}
	checkNoSecrets(t, f.w, code, l.UserCode, strings.ReplaceAll(l.UserCode, "-", ""))
}

// A redemption that fails says whether the login was denied, and otherwise
// the same for every reason, which only the audit log tells apart.
func TestRedeemDeviceLoginFailures(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	u := f.w.User(t)

	unknown, _ := token.New(token.DeviceCode)
	link, _ := token.New(token.SignInLink)
	for _, code := range []secret.Value{unknown, link, secret.FromString("not a code")} {
		f.redeemFails(t, code, "", "unknown_device_login", auth.ErrInvalidDeviceLogin)
	}

	denied := f.start(t)
	if err := f.devices.Deny(f.browser(t, u), denied.UserCode); err != nil {
		t.Fatal(err)
	}
	es := events(t, f.w)
	if e := es[len(es)-1]; e.Action != audit.DeviceLoginDenied || e.Actor.ID != u.ID || e.TargetID != f.row(t, denied).ID ||
		string(e.Details) != `{"client_ip":"198.51.100.7","client_name":"labctl on build-01"}` {
		t.Errorf("the audit event is %+v %s, want device_login.denied", e, e.Details)
	}
	f.redeemFails(t, denied.DeviceCode, f.row(t, denied).ID, "denied", auth.ErrDeviceLoginDenied)

	// Both codes work for 15 minutes, to the millisecond, approved or not.
	inTime, late, pending := f.approved(t, u), f.approved(t, u), f.start(t)
	f.clock.Advance(15*time.Minute - time.Millisecond)
	browser := f.browser(t, u)
	if _, err := f.redeem(t, inTime); err != nil {
		t.Fatalf("redeeming just before the expiry: %v", err)
	}
	if _, err := f.devices.Preview(browser, pending.UserCode); err != nil {
		t.Fatalf("previewing just before the expiry: %v", err)
	}
	f.clock.Advance(time.Millisecond)
	for _, l := range []auth.StartedDeviceLogin{late, pending, denied} {
		f.redeemFails(t, l.DeviceCode, f.row(t, l).ID, "expired", auth.ErrInvalidDeviceLogin)
	}
	f.undecidable(browser, t, pending.UserCode)
}

// undecidable fails the test unless the user code can't be previewed,
// approved or denied, with the one error for every reason.
func (f *deviceFixture) undecidable(ctx context.Context, t *testing.T, userCode string) {
	t.Helper()
	_, preview := f.devices.Preview(ctx, userCode)
	for name, err := range map[string]error{
		"Preview": preview, "Approve": f.devices.Approve(ctx, userCode), "Deny": f.devices.Deny(ctx, userCode),
	} {
		if !errors.Is(err, auth.ErrDeviceLoginNotFound) {
			t.Errorf("%s(%q) = %v, want %v", name, userCode, err, auth.ErrDeviceLoginNotFound)
		}
	}
}

// Only a session of a user decides, only on a pending login, and the first
// decision stands.
func TestDecideDeviceLogin(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	u, other := f.w.User(t), f.w.User(t)
	browser := f.browser(t, u)

	for _, code := range []string{"", "BDKF", "BDKF-XQT", "BDKF-XQTMM", "ADKF-XQTM", "BDKF-XQT1", "BDKF_XQTM", "BDKF-XQTM", "ΒDKF-XQTM"} {
		f.undecidable(browser, t, code)
	}

	approved, denied := f.start(t), f.start(t)
	if err := f.devices.Approve(browser, approved.UserCode); err != nil {
		t.Fatal(err)
	}
	if err := f.devices.Deny(browser, denied.UserCode); err != nil {
		t.Fatal(err)
	}
	for _, l := range []auth.StartedDeviceLogin{approved, denied} {
		f.undecidable(browser, t, l.UserCode)
		f.undecidable(f.browser(t, other), t, l.UserCode)
	}
	if si, err := f.redeem(t, approved); err != nil || si.User.ID != u.ID {
		t.Errorf("redeeming the approved login = %+v, %v; want a session of the first user", si, err)
	}

	// Neither an anonymous caller, nor a credential of the user that isn't
	// a session, nor a session that ended since the request authenticated.
	l := f.start(t)
	_, ended := session(t, f.w, f.s, u)
	if err := f.s.RevokeOwnSession(browser, ended.ID); err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]context.Context{
		"an anonymous caller": testworld.Anonymous(t.Context()),
		"a worker":            testworld.AsWorker(t.Context(), ids.New()),
		"a token":             testworld.AsPrincipal(t.Context(), request.Principal{Kind: request.User, ID: u.ID, Email: u.Email}),
		"an ended session":    testworld.AsSession(t.Context(), u, ended.ID),
		"no session":          testworld.AsSession(t.Context(), u, ids.New()),
	} {
		if err := f.devices.Approve(ctx, l.UserCode); err == nil {
			t.Errorf("%s approved the login", name)
		}
		if err := f.devices.Deny(ctx, l.UserCode); err == nil {
			t.Errorf("%s denied the login", name)
		}
	}
	if _, err := f.devices.Preview(testworld.Anonymous(t.Context()), l.UserCode); !apperr.Is(err, apperr.Unauthenticated) {
		t.Errorf("an anonymous preview: %v", err)
	}
	if _, err := f.redeem(t, l); !errors.Is(err, auth.ErrDeviceLoginPending) {
		t.Errorf("the login isn't pending any more: %v", err)
	}
}

// What ends a user's sessions also ends the logins that they approved and
// that aren't redeemed yet: nobody else's, and not the pending ones. A login
// of a user who isn't active gives no session either.
func TestApprovalsEndWithSessions(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	u, other := userWithPassword(t, f.w), f.w.User(t)

	mine, others, pending := f.approved(t, u), f.approved(t, other), f.start(t)
	browser := f.browser(t, u)
	err := f.s.ChangePassword(browser, secret.FromString(adminPassword), secret.FromString("a new and better passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	f.redeemFails(t, mine.DeviceCode, f.row(t, mine).ID, "revoked", auth.ErrInvalidDeviceLogin)
	if _, err := f.redeem(t, others); err != nil {
		t.Errorf("another user's login: %v", err)
	}
	// The session that changed the password goes on, and still approves.
	if err := f.devices.Approve(browser, pending.UserCode); err != nil {
		t.Fatal(err)
	}

	// The reset of mylab-master admin reset-password.
	if _, err := f.s.ResetPassword(t.Context(), u.ID, secret.FromString("another new passphrase")); err != nil {
		t.Fatal(err)
	}
	f.redeemFails(t, pending.DeviceCode, f.row(t, pending).ID, "revoked", auth.ErrInvalidDeviceLogin)

	// Revoking one session isn't that.
	kept := f.approved(t, u)
	_, one := session(t, f.w, f.s, u)
	if err := f.s.RevokeOwnSession(testworld.AsSession(t.Context(), u, one.ID), one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.redeem(t, kept); err != nil {
		t.Errorf("a login after one session was revoked: %v", err)
	}

	// The redemption checks the user too, and uses the login up.
	l := f.approved(t, u)
	f.w.SetStatus(t, u, users.Disabled)
	f.redeemFails(t, l.DeviceCode, f.row(t, l).ID, "user_disabled", auth.ErrInvalidDeviceLogin)
	f.w.SetStatus(t, u, users.Active)
	f.redeemFails(t, l.DeviceCode, f.row(t, l).ID, "redeemed", auth.ErrInvalidDeviceLogin)
}

// Of 20 concurrent redemptions of an approved login, one gets a session.
func TestRedeemDeviceLoginConcurrently(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	u := f.w.User(t)
	l := f.start(t)
	browser := f.browser(t, u)
	if err := f.devices.Approve(browser, l.UserCode); err != nil {
		t.Fatal(err)
	}
	const n = 20
	var signedIn, failed atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			_, err := f.devices.Redeem(client(t.Context()), l.DeviceCode)
			switch {
			case err == nil:
				signedIn.Add(1)
			case errors.Is(err, auth.ErrInvalidDeviceLogin):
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
	// The browser's session, and the client's.
	if got := len(liveSessions(t, f.s, u)); got != 2 {
		t.Errorf("the user has %d sessions, want 2", got)
	}
}

// A user code names one pending login: a new login draws another code when
// its first is taken, and a code is free again once its login is decided on.
func TestUserCodesAreUnique(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	codes := []string{"BBBBBBBB", "BBBBBBBB", "BBBBBBBB", "CCCCCCCC", "BBBBBBBB"}
	auth.SetUserCodes(f.devices, func() string {
		c := codes[0]
		codes = codes[1:]
		return c
	})
	first, second := f.start(t), f.start(t)
	if first.UserCode != "BBBB-BBBB" || second.UserCode != "CCCC-CCCC" {
		t.Fatalf("the user codes are %s and %s", first.UserCode, second.UserCode)
	}
	u := f.w.User(t)
	if err := f.devices.Deny(f.browser(t, u), first.UserCode); err != nil {
		t.Fatal(err)
	}
	third := f.start(t)
	if third.UserCode != first.UserCode {
		t.Fatalf("the user code is %s, want the free one", third.UserCode)
	}
	if err := f.devices.Approve(f.browser(t, u), third.UserCode); err != nil {
		t.Fatal(err)
	}
	if _, err := f.redeem(t, first); !errors.Is(err, auth.ErrDeviceLoginDenied) {
		t.Errorf("the first login with the code: %v", err)
	}
	if _, err := f.redeem(t, third); err != nil {
		t.Errorf("the last login with the code: %v", err)
	}
}

// A client's name is trimmed, and at most 100 characters without control
// characters. A client needs none.
func TestDeviceClientName(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	browser := f.browser(t, f.w.User(t))
	long := strings.Repeat("é", 100)
	for name, want := range map[string]string{"": "", "  ": "", " labctl ": "labctl", long: long, "<b>labctl</b>": "<b>labctl</b>"} {
		l, err := f.devices.Start(client(t.Context()), name)
		if err != nil {
			t.Errorf("Start(%q): %v", name, err)
			continue
		}
		if p, err := f.devices.Preview(browser, l.UserCode); err != nil || p.ClientName != want {
			t.Errorf("the client %q is %q, %v", name, p.ClientName, err)
		}
	}
	for _, name := range []string{long + "é", "lab\nctl", "lab\x1b[31mctl", "lab\u0085ctl", "lab\u202ectl", "lab\xffctl"} {
		_, err := f.devices.Start(client(t.Context()), name)
		e, ok := errors.AsType[*apperr.Error](err)
		if !ok || e.Kind != apperr.Validation || len(e.Details) != 1 || e.Details[0].Location != "body.client_name" {
			t.Errorf("Start(%q) = %v, want a validation error about body.client_name", name, err)
		}
	}
}

// The cleanup deletes the logins created more than 24 hours ago, whatever
// became of them.
func TestDeleteOldDeviceLogins(t *testing.T) {
	t.Parallel()
	f := newDevices(t)
	start := f.clock.Now()
	u := f.w.User(t)
	redeemed := f.approved(t, u)
	if _, err := f.redeem(t, redeemed); err != nil {
		t.Fatal(err)
	}
	f.approved(t, u)
	f.start(t)
	// More than two batches of logins, which the cleanup deletes too.
	const many = 2000
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for i := range many {
			code := []byte("BBBBBBBB")
			for j, n := 0, i; n > 0; j, n = j+1, n/20 {
				code[j] = "BCDFGHJKLMNPQRSTVWXZ"[n%20]
			}
			if err := q.CreateDeviceLogin(ctx, queries.CreateDeviceLoginParams{
				ID: ids.New(), DeviceCodeHash: fmt.Sprintf("%064x", i), UserCode: string(code),
				CreatedAt: store.TimeToDB(start), ExpiresAt: store.TimeToDB(start.Add(15 * time.Minute)),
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
	young := f.start(t)

	deleteAt := func(at time.Time, want int64) {
		t.Helper()
		f.clock.Set(at)
		if n, err := f.devices.DeleteOldLogins(t.Context()); err != nil || n != want {
			t.Fatalf("DeleteOldLogins at %v = %d, %v; want %d", at.Sub(start), n, err, want)
		}
	}
	deleteAt(start.Add(24*time.Hour), 0)
	deleteAt(start.Add(24*time.Hour+time.Millisecond), 3+many)
	deleteAt(start.Add(25*time.Hour), 0)
	deleteAt(start.Add(25*time.Hour+time.Millisecond), 1)
	// A deleted login is unknown.
	f.redeemFails(t, young.DeviceCode, "", "unknown_device_login", auth.ErrInvalidDeviceLogin)
}
