package pats_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/platform/tokenpresets"
)

// outbox keeps the messages that the tokens enqueue.
type outbox struct {
	mu   sync.Mutex
	sent []mail.Message
	off  bool
}

func (o *outbox) Configured() bool { return !o.off }

func (o *outbox) Enqueue(_ context.Context, _ *queries.Queries, m mail.Message) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, mail.Message{Kind: m.Kind, To: m.To, Subject: m.Subject, Text: secret.New(bytes.Clone(m.Text.Reveal()))})
	return ids.New(), nil
}

func (o *outbox) messages() []mail.Message {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.sent)
}

// env is a test's tokens, with a clock that the test moves.
type env struct {
	w     *testworld.World
	s     *pats.Service
	mail  *outbox
	clock time.Time
	mu    sync.Mutex
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{w: w, mail: &outbox{}, clock: time.Now()}
	e.s = pats.New(w.DB, w.RBAC, w.Audit, e.mail, renderer, slog.New(slog.DiscardHandler))
	pats.SetClock(e.s, e.now)
	return e
}

// projectOf returns a project that u sees: their first, which the test
// creates for u when they have none.
func (e *env) projectOf(t *testing.T, u users.User) string {
	t.Helper()
	ef, err := e.w.RBAC.Resolve(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ps := ef.ProjectsWith(rbac.ProjectRead); len(ps) > 0 {
		return ps[0]
	}
	return e.w.Project(t, u)
}

func (e *env) now() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clock
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clock = e.clock.Add(d)
}

// create creates the token nt as u, with a session, and fails the test
// on an error: in the projects of u's first, when nt names none.
func (e *env) create(t *testing.T, u users.User, nt pats.NewToken) (string, pats.Token) {
	t.Helper()
	if nt.ExpiresAt.IsZero() {
		nt.ExpiresAt = e.now().Add(30 * 24 * time.Hour)
	}
	if nt.ProjectIDs == nil {
		nt.ProjectIDs = []string{e.projectOf(t, u)}
	}
	tok, pt, err := e.s.Create(testworld.As(t.Context(), u), nt)
	if err != nil {
		t.Fatalf("create %q: %v", nt.Name, err)
	}
	return string(tok.Reveal()), pt
}

// authenticate authenticates the token.
func (e *env) authenticate(ctx context.Context, tok string) (request.Principal, error) {
	return e.s.Authenticate(ctx, secret.FromString(tok))
}

// checkCode fails the test unless err is the application error with the
// code.
func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != code {
		t.Errorf("%s: %v, want %s", what, err, code)
	}
}

var tokenForm = regexp.MustCompile(`^mlp_[a-z2-7]{52}$`)

func TestCreateAndAuthenticate(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	a, b := e.w.Project(t, owner), e.w.Project(t, owner)

	tok, pt := e.create(t, owner, pats.NewToken{
		Name: "  ci  ", Permissions: []string{"servers.read", "servers.read", "playbook_runs.execute"}, ProjectIDs: []string{b, a},
	})
	if !tokenForm.MatchString(tok) {
		t.Errorf("the token %q isn't mlp_ and 52 characters", tok)
	}
	if pt.Name != "ci" || !slices.Equal(pt.Permissions, []string{"playbook_runs.execute", "servers.read"}) ||
		!slices.Equal(pt.ProjectIDs, slices.Sorted(slices.Values([]string{a, b}))) || pt.Status != pats.Active {
		t.Errorf("created %+v: want ci, its permissions and projects sorted, once each, and active", pt)
	}

	p, err := e.authenticate(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	want := request.Principal{Kind: request.User, ID: owner.ID, Email: owner.Email, Method: request.MethodPAT}
	if p.Kind != want.Kind || p.ID != want.ID || p.Email != want.Email || p.Method != want.Method || p.Token == nil ||
		p.Token.ID != pt.ID || !slices.Equal(p.Token.Permissions, pt.Permissions) ||
		!slices.Equal(p.Token.ProjectIDs, pt.ProjectIDs) || !p.Token.ExpiresAt.Equal(pt.ExpiresAt) {
		t.Errorf("Authenticate = %+v, token %+v; want the owner, by the token %+v", p, p.Token, pt)
	}

	// Its user's limits apply through rbac, from the principal.
	reqCtx := testworld.AsPrincipal(ctx, p)
	if err := e.w.RBAC.CheckProject(reqCtx, rbac.ServersRead, a); err != nil {
		t.Errorf("servers.read in A: %v", err)
	}
	checkCode(t, "servers.create in A", e.w.RBAC.CheckProject(reqCtx, rbac.ServersCreate, a), rbac.CodePermissionDenied)

	// The list and the get never show the token.
	list, err := e.s.ListOwn(testworld.As(ctx, owner), "", 10)
	if err != nil || len(list) != 1 || list[0].ID != pt.ID {
		t.Fatalf("ListOwn = %+v, %v", list, err)
	}
	if b, _ := json.Marshal(list); bytes.Contains(b, []byte(tok)) {
		t.Error("the list holds the token")
	}

	// token.created names the token by its ID, with its limits, and
	// never holds it.
	events, err := e.w.Audit.List(ctx, audit.Filter{ActionPrefix: string(audit.TokenCreated)}, "", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("token.created events: %v, %v", events, err)
	}
	ev := events[0]
	if ev.TargetType != "personal_access_token" || ev.TargetID != pt.ID || bytes.Contains(ev.Details, []byte(tok)) ||
		!bytes.Contains(ev.Details, []byte(`"name":"ci"`)) || !bytes.Contains(ev.Details, []byte(`"playbook_runs.execute"`)) {
		t.Errorf("token.created = %+v %s", ev, ev.Details)
	}

	// The database holds its hash, never the token.
	backup := filepath.Join(t.TempDir(), "backup.db")
	if err := e.w.DB.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backup) //nolint:gosec // G304: the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(tok)) || bytes.Contains(raw, []byte(strings.TrimPrefix(tok, "mlp_"))) {
		t.Error("the database file holds the token")
	}
}

func TestCreateRefusals(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	a := e.w.Project(t, owner)
	viewer := e.w.User(t)
	e.w.Bind(t, a, viewer, rbac.ViewerRole)
	other := e.w.Project(t, e.w.User(t))
	now := e.now()
	month := now.Add(30 * 24 * time.Hour)

	in := []string{a}
	for _, c := range []struct {
		name string
		u    users.User
		nt   pats.NewToken
		code string
	}{
		{"no name", owner, pats.NewToken{Name: " ", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: month}, "validation_failed"},
		{"a name too long", owner, pats.NewToken{Name: strings.Repeat("x", 101), Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: month}, "validation_failed"},
		{"a control character", owner, pats.NewToken{Name: "ci\x00", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: month}, "validation_failed"},
		{"under a day", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: now.Add(23 * time.Hour)}, "validation_failed"},
		{"over 366 days", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: now.Add(367 * 24 * time.Hour)}, "validation_failed"},
		{"no permission", owner, pats.NewToken{Name: "ci", ProjectIDs: in, ExpiresAt: month}, "validation_failed"},
		{"an unknown permission", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.*"}, ProjectIDs: in, ExpiresAt: month}, "validation_failed"},
		{"no projects", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ExpiresAt: month}, pats.CodeProjectInvalid},
		{"an empty list of projects", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: []string{}, ExpiresAt: month}, pats.CodeProjectInvalid},
		{"a platform permission", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read", "projects.create"}, ProjectIDs: in, ExpiresAt: month}, pats.CodePermissionNotAllowed},
		{"a project permission not held in a listed project", viewer, pats.NewToken{Name: "ci", Permissions: []string{"servers.create"}, ProjectIDs: []string{a}, ExpiresAt: month}, pats.CodePermissionNotHeld},
		{"a project not seen", viewer, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: []string{a, other}, ExpiresAt: month}, pats.CodeProjectInvalid},
		{"a project that doesn't exist", owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: []string{ids.New()}, ExpiresAt: month}, pats.CodeProjectInvalid},
	} {
		_, _, err := e.s.Create(testworld.As(ctx, c.u), c.nt)
		checkCode(t, c.name, err, c.code)
	}

	// The 422 for a permission names each that isn't held.
	_, _, err := e.s.Create(testworld.As(ctx, viewer), pats.NewToken{Name: "ci",
		Permissions: []string{"servers.read", "servers.create", "servers.update"}, ProjectIDs: in, ExpiresAt: month})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != pats.CodePermissionNotHeld || len(ae.Details) != 2 ||
		ae.Details[0].Message != "servers.create" || ae.Details[1].Message != "servers.update" {
		t.Errorf("the 422's details: %v, want servers.create and servers.update", err)
	}
	// Even an admin's token works per project: no platform permission,
	// and one of the platform's is named.
	_, _, err = e.s.Create(testworld.As(ctx, e.w.User(t, rbac.AdminRole)), pats.NewToken{Name: "admin",
		Permissions: []string{"users.manage", "roles.manage"}, ProjectIDs: []string{other}, ExpiresAt: month})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != pats.CodePermissionNotAllowed || len(ae.Details) != 2 {
		t.Errorf("an admin's token of platform permissions: %v, want token_permission_not_allowed naming both", err)
	}

	// A day, as a client computes it before its request arrives, is a day.
	e.create(t, owner, pats.NewToken{Name: "a day", Permissions: []string{"servers.read"}, ExpiresAt: now.Add(24*time.Hour - 5*time.Second)})

	// A name is unique among the active tokens: once revoked, it's free.
	_, first := e.create(t, owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}})
	_, _, err = e.s.Create(testworld.As(ctx, owner), pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: month})
	checkCode(t, "a name taken", err, "token_name_taken")
	if err := e.s.RevokeOwn(testworld.As(ctx, owner), first.ID); err != nil {
		t.Fatal(err)
	}
	e.create(t, owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}})

	// At most 50 active tokens.
	for i := 2; i < pats.MaxActive; i++ {
		e.create(t, owner, pats.NewToken{Name: fmt.Sprintf("t%d", i), Permissions: []string{"servers.read"}})
	}
	_, _, err = e.s.Create(testworld.As(ctx, owner), pats.NewToken{Name: "one more", Permissions: []string{"servers.read"}, ProjectIDs: in, ExpiresAt: month})
	checkCode(t, "the 51st token", err, "token_limit_reached")

	// An admin holds every project permission in every project.
	admin := e.w.User(t, rbac.AdminRole)
	e.create(t, admin, pats.NewToken{Name: "in a project", Permissions: []string{"servers.create"}, ProjectIDs: []string{other, a}})
}

func TestAuthenticateRefusals(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	e.w.Project(t, owner)

	tok, pt := e.create(t, owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"},
		ExpiresAt: e.now().Add(48 * time.Hour)})
	for _, bad := range []string{"mlp_", "mls_" + strings.TrimPrefix(tok, "mlp_"), tok[:len(tok)-1] + "a", "mlp_" + strings.Repeat("a", 52)} {
		if bad == tok {
			continue
		}
		_, err := e.authenticate(ctx, bad)
		checkCode(t, "a token that isn't one: "+bad, err, "unauthenticated")
	}
	if err := e.s.Check(ctx, pt.ID); err != nil {
		t.Errorf("Check of an active token: %v", err)
	}

	// Expired: token_expired, from the guard's check too.
	e.advance(48 * time.Hour)
	_, err := e.authenticate(ctx, tok)
	checkCode(t, "an expired token", err, "token_expired")
	checkCode(t, "Check of an expired token", e.s.Check(ctx, pt.ID), "token_expired")
	if got, err := e.s.GetOwn(testworld.As(ctx, owner), pt.ID); err != nil || got.Status != pats.Expired {
		t.Errorf("GetOwn of an expired token = %+v, %v: want expired", got, err)
	}
	checkCode(t, "revoking an expired token", e.s.RevokeOwn(testworld.As(ctx, owner), pt.ID), "token_not_found")

	// Revoked: the same 401 as an unknown token.
	tok, pt = e.create(t, owner, pats.NewToken{Name: "ci2", Permissions: []string{"servers.read"}})
	if err := e.s.RevokeOwn(testworld.As(ctx, owner), pt.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.authenticate(ctx, tok)
	checkCode(t, "a revoked token", err, "unauthenticated")
	checkCode(t, "Check of a revoked token", e.s.Check(ctx, pt.ID), "unauthenticated")
	checkCode(t, "revoking it again", e.s.RevokeOwn(testworld.As(ctx, owner), pt.ID), "token_not_found")
	got, err := e.s.GetOwn(testworld.As(ctx, owner), pt.ID)
	if err != nil || got.Status != pats.Revoked || got.RevokedBy != owner.ID || got.RevokedReason != pats.ReasonRevokedByUser {
		t.Errorf("GetOwn of a revoked token = %+v, %v", got, err)
	}

	// A disabled user's token doesn't authenticate, even before it's
	// revoked.
	tok, _ = e.create(t, owner, pats.NewToken{Name: "ci3", Permissions: []string{"servers.read"}})
	e.w.SetStatus(t, owner, users.Disabled)
	_, err = e.authenticate(ctx, tok)
	checkCode(t, "a disabled user's token", err, "unauthenticated")

	// Another user's token is theirs alone.
	stranger := e.w.User(t)
	checkCode(t, "getting another user's token", errOf(e.s.GetOwn(testworld.As(ctx, stranger), pt.ID)), "token_not_found")
	checkCode(t, "revoking another user's token", e.s.RevokeOwn(testworld.As(ctx, stranger), pt.ID), "token_not_found")
}

func errOf[T any](_ T, err error) error { return err }

// last_used_at is written at most once a minute, however many requests use
// the token at once, with the address of the request.
func TestLastUsed(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	e.w.Project(t, owner)
	tok, pt := e.create(t, owner, pats.NewToken{Name: "ci", Permissions: []string{"servers.read"}})

	lastUsed := func() pats.Token {
		t.Helper()
		got, err := e.s.GetOwn(testworld.As(ctx, owner), pt.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := lastUsed(); !got.LastUsedAt.IsZero() || got.LastUsedIP != "" {
		t.Errorf("before any use: %v from %q", got.LastUsedAt, got.LastUsedIP)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := e.authenticate(testworld.Anonymous(ctx), tok); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first := lastUsed()
	if first.LastUsedAt.IsZero() || first.LastUsedIP != "192.0.2.10" {
		t.Fatalf("after the requests: %v from %q", first.LastUsedAt, first.LastUsedIP)
	}
	updates := func() int {
		t.Helper()
		// Each write sets last_used_at to the clock, which doesn't move:
		// so the value stays, and only a write a minute later changes it.
		return int(lastUsed().LastUsedAt.UnixMilli())
	}
	before := updates()
	e.advance(30 * time.Second)
	if _, err := e.authenticate(testworld.Anonymous(ctx), tok); err != nil {
		t.Fatal(err)
	}
	if updates() != before {
		t.Error("a request within the minute wrote last_used_at")
	}
	e.advance(31 * time.Second)
	if _, err := e.authenticate(testworld.Anonymous(ctx), tok); err != nil {
		t.Fatal(err)
	}
	if updates() == before {
		t.Error("a request a minute later didn't write last_used_at")
	}
}

// Disabling or removing a user revokes their tokens, as RevokeAll does,
// each recorded as token.revoked.
func TestRevokeAll(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	e.w.Project(t, owner)
	admin := e.w.User(t, rbac.AdminRole)
	tok, _ := e.create(t, owner, pats.NewToken{Name: "one", Permissions: []string{"servers.read"}})
	e.create(t, owner, pats.NewToken{Name: "two", Permissions: []string{"servers.read"}})

	var revoked []string
	err := e.w.DB.WriteTx(testworld.As(ctx, admin), func(ctx context.Context, q *queries.Queries) error {
		var err error
		revoked, err = e.s.RevokeAll(ctx, q, owner.ID, pats.ReasonUserDisabled)
		return err
	})
	if err != nil || len(revoked) != 2 {
		t.Fatalf("RevokeAll = %v, %v", revoked, err)
	}
	if _, err := e.authenticate(ctx, tok); err == nil {
		t.Error("a revoked token still authenticates")
	}
	list, err := e.s.ListOwn(testworld.As(ctx, owner), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range list {
		if pt.Status != pats.Revoked || pt.RevokedBy != admin.ID || pt.RevokedReason != pats.ReasonUserDisabled {
			t.Errorf("%s: %s by %q for %s, want revoked by the admin, user_disabled", pt.Name, pt.Status, pt.RevokedBy, pt.RevokedReason)
		}
	}
	events, err := e.w.Audit.List(ctx, audit.Filter{ActionPrefix: string(audit.TokenRevoked)}, "", 10)
	if err != nil || len(events) != 2 || events[0].Actor.ID != admin.ID || !bytes.Contains(events[0].Details, []byte(`"reason":"user_disabled"`)) {
		t.Errorf("token.revoked events: %+v, %v", events, err)
	}
}

// A token's user is emailed once, 7 days before it expires, unless it was
// created with less than that to live; and a token that ended more than 30
// days ago is deleted.
func TestExpiryNoticeAndCleanup(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	owner := e.w.User(t)
	e.w.Project(t, owner)
	_, long := e.create(t, owner, pats.NewToken{Name: "long", Permissions: []string{"servers.read"},
		ExpiresAt: e.now().Add(10 * 24 * time.Hour)})
	e.create(t, owner, pats.NewToken{Name: "short", Permissions: []string{"servers.read"},
		ExpiresAt: e.now().Add(3 * 24 * time.Hour)})

	notify := func() int {
		t.Helper()
		n, err := e.s.NotifyExpiring(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := notify(); n != 0 {
		t.Errorf("10 days before: %d notices, want none: the short token gets none", n)
	}
	e.advance(4 * 24 * time.Hour)
	if n := notify(); n != 1 {
		t.Errorf("6 days before: %d notices, want 1", n)
	}
	if n := notify(); n != 0 {
		t.Errorf("again: %d notices, want none", n)
	}
	sent := e.mail.messages()
	if len(sent) != 1 || sent[0].Kind != mail.KindTokenExpiring || sent[0].To != owner.Email ||
		!strings.Contains(sent[0].Subject, "long") ||
		!strings.Contains(string(sent[0].Text.Reveal()), long.ExpiresAt.UTC().Format("2006-01-02 15:04")) {
		t.Errorf("the notices: %+v", sent)
	}

	// Ended 30 days ago: deleted.
	e.advance(6*24*time.Hour + 30*24*time.Hour + time.Minute)
	n, err := e.s.DeleteEnded(ctx)
	if err != nil || n != 2 {
		t.Errorf("DeleteEnded = %d, %v, want both", n, err)
	}
	checkCode(t, "a deleted token", errOf(e.s.GetOwn(testworld.As(ctx, owner), long.ID)), "token_not_found")
}

// Every preset that labctl and the web UI offer names permissions of the
// catalog, sorted, each once, of the project scope or the platform's.
func TestPresetsAreOfTheCatalog(t *testing.T) {
	for _, p := range tokenpresets.All() {
		if len(p.Permissions) == 0 || !slices.IsSorted(p.Permissions) || len(slices.Compact(slices.Clone(p.Permissions))) != len(p.Permissions) {
			t.Errorf("%s: %v aren't sorted, each once", p.Name, p.Permissions)
		}
		for _, name := range p.Permissions {
			if _, ok := rbac.Lookup(rbac.Permission(name)); !ok {
				t.Errorf("%s: %s isn't a permission of the catalog", p.Name, name)
			}
		}
	}
}

// Without email, no token is marked as told of, so that its user is once
// email is set up.
func TestExpiryNoticeWithoutEmail(t *testing.T) {
	e := newEnv(t)
	owner := e.w.User(t)
	e.w.Project(t, owner)
	e.create(t, owner, pats.NewToken{Name: "long", Permissions: []string{"servers.read"},
		ExpiresAt: e.now().Add(10 * 24 * time.Hour)})
	e.advance(4 * 24 * time.Hour)
	for _, off := range []bool{true, false} {
		e.mail.off = off
		want := 1
		if off {
			want = 0
		}
		if n, err := e.s.NotifyExpiring(t.Context()); err != nil || n != want {
			t.Errorf("without email %t: %d notices, %v, want %d", off, n, err, want)
		}
	}
}
