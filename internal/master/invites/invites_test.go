package invites_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/invites"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// frontendURL is where the test emails link to.
const frontendURL = "https://lab.example.com"

// inviteLink matches the line of an invite's email that holds the link, and
// the token in its fragment.
var inviteLink = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(frontendURL) + `/accept-invite#token=(mli_[a-z2-7]{52})$`)

// clock is a fake clock, which only the test moves. It starts on a whole
// millisecond, as the database stores times, at the real time, since the
// sessions and the permission checks keep the real one.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

// Now returns the clock's time.
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward by d.
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Set sets the clock to t.
func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// fixture is a Service of invites in a world of its own, with the sessions
// that it creates, its fake clock, and the sender of its outbox.
type fixture struct {
	w        *testworld.World
	s        *invites.Service
	sessions *auth.Service
	clock    *clock
	sender   *mailtest.Sender
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	s := invites.New(w.DB, w.RBAC, sessions, w.Audit, outbox, renderer, log)
	c := &clock{now: time.Now().UTC().Truncate(time.Millisecond)}
	invites.SetClock(s, c.Now)
	return &fixture{w: w, s: s, sessions: sessions, clock: c, sender: sender}
}

// create invites the email address with the grants, as the inviter, and
// returns the invite.
func (f *fixture) create(t *testing.T, inviter users.User, email string, grants ...invites.GrantSpec) invites.Invite {
	t.Helper()
	inv, err := f.s.Create(testworld.As(t.Context(), inviter), email, grants)
	if err != nil {
		t.Fatalf("inviting %s: %v", email, err)
	}
	return inv
}

// invite is create, which also returns the token of the invite's email.
func (f *fixture) invite(t *testing.T, inviter users.User, email string, grants ...invites.GrantSpec) (invites.Invite, string) {
	t.Helper()
	n := len(f.drain(t))
	inv := f.create(t, inviter, email, grants...)
	return inv, tokenOf(t, f.checkSent(t, n+1)[n], inv.Email)
}

// resend resends the invite with the ID, as the user, and returns the
// invite and the token of its new email.
func (f *fixture) resend(t *testing.T, u users.User, id string) (invites.Invite, string) {
	t.Helper()
	n := len(f.drain(t))
	inv, err := f.s.Resend(testworld.As(t.Context(), u), id)
	if err != nil {
		t.Fatalf("resending the invite %s: %v", id, err)
	}
	return inv, tokenOf(t, f.checkSent(t, n+1)[n], inv.Email)
}

// revoke revokes the invite with the ID, as the user.
func (f *fixture) revoke(t *testing.T, u users.User, id string) {
	t.Helper()
	if err := f.s.Revoke(testworld.As(t.Context(), u), id); err != nil {
		t.Fatalf("revoking the invite %s: %v", id, err)
	}
}

// accept accepts the invite of the token anonymously, from testworld's
// address, as Ada Lovelace.
func (f *fixture) accept(t *testing.T, tok string) invites.Acceptance {
	t.Helper()
	acc, err := f.s.Accept(testworld.Anonymous(t.Context()), secret.FromString(tok), "Ada Lovelace")
	if err != nil {
		t.Fatalf("accepting an invite: %v", err)
	}
	return acc
}

// preview previews the invite of the token anonymously.
func (f *fixture) preview(t *testing.T, tok string) invites.Preview {
	t.Helper()
	p, err := f.s.Preview(testworld.Anonymous(t.Context()), secret.FromString(tok))
	if err != nil {
		t.Fatalf("previewing an invite: %v", err)
	}
	return p
}

// list lists the invites of the status, as the user.
func (f *fixture) list(t *testing.T, u users.User, status invites.Status) []invites.Invite {
	t.Helper()
	list, err := f.s.List(testworld.As(t.Context(), u), status, "", 100)
	if err != nil {
		t.Fatalf("listing the invites: %v", err)
	}
	return list
}

// find returns the invite with the ID from the list of every invite, as
// the user.
func (f *fixture) find(t *testing.T, u users.User, id string) invites.Invite {
	t.Helper()
	for _, inv := range f.list(t, u, "") {
		if inv.ID == id {
			return inv
		}
	}
	t.Fatalf("there's no invite %s", id)
	return invites.Invite{}
}

// drain waits up to 5 seconds for the outbox to send every message enqueued
// so far, and returns the messages sent. A change enqueues its message
// before it returns, and the outbox deletes a message only after its send,
// so once the outbox is empty no send is under way or still to come.
func (f *fixture) drain(t *testing.T) []mailtest.Sent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		waiting, err := f.w.DB.Read().ListDueOutboxMessages(t.Context(),
			queries.ListDueOutboxMessagesParams{Now: math.MaxInt64, RowLimit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(waiting) == 0 {
			return f.sender.Sent()
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d messages are still in the outbox", len(waiting))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// checkSent is drain, which fails the test unless the outbox sent n
// messages in all.
func (f *fixture) checkSent(t *testing.T, n int) []mailtest.Sent {
	t.Helper()
	sent := f.drain(t)
	if attempts := f.sender.Attempts(); attempts != n || len(sent) != n {
		t.Fatalf("%d sends, %d of them successful, want %d successful sends", attempts, len(sent), n)
	}
	return sent
}

// tokenOf returns the token of an invite's email to the address.
func tokenOf(t *testing.T, m mailtest.Sent, email string) string {
	t.Helper()
	match := inviteLink.FindStringSubmatch(m.Text)
	if m.Kind != mail.KindInvite || m.To != email || match == nil {
		t.Fatalf("the email is %+v, want an invite to %s", m, email)
	}
	return match[1]
}

// acceptFails fails the test unless previewing the token fails with
// ErrInvalidInvite, and records nothing, and accepting it fails with
// ErrInvalidInvite, and records one auth.sign_in_failed for the reason,
// about the invite with the ID, or about none when it's "".
func (f *fixture) acceptFails(t *testing.T, tok, inviteID, reason string) {
	t.Helper()
	before := len(entries(t, f.w, audit.Filter{}))
	ctx := testworld.Anonymous(t.Context())
	if p, err := f.s.Preview(ctx, secret.FromString(tok)); !errors.Is(err, invites.ErrInvalidInvite) {
		t.Fatalf("Preview = %+v, %v; want %v", p, err, invites.ErrInvalidInvite)
	}
	if n := len(entries(t, f.w, audit.Filter{})); n != before {
		t.Fatalf("a failed preview recorded %d audit events, want none", n-before)
	}
	if acc, err := f.s.Accept(ctx, secret.FromString(tok), "Ada Lovelace"); !errors.Is(err, invites.ErrInvalidInvite) {
		t.Fatalf("Accept = %+v, %v; want %v", acc, err, invites.ErrInvalidInvite)
	}
	es := entries(t, f.w, audit.Filter{})
	if len(es) != before+1 {
		t.Fatalf("a failed acceptance recorded %d audit events, want 1", len(es)-before)
	}
	e := es[0]
	targetType := ""
	if inviteID != "" {
		targetType = invites.TargetType
	}
	want := `{"method":"invite","reason":"` + reason + `"}`
	if e.Action != audit.AuthSignInFailed || e.Outcome != audit.Failed || e.Actor.Type != audit.ActorAnonymous ||
		e.IP != "192.0.2.10" || e.TargetType != targetType || e.TargetID != inviteID || string(e.Details) != want {
		t.Fatalf("the audit event is %+v %s; want auth.sign_in_failed about %q with %s", e, e.Details, inviteID, want)
	}
}

// entries returns the audit events of the filter, newest first.
func entries(t *testing.T, w *testworld.World, filter audit.Filter) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), filter, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// events returns the audit events of the filter, oldest first, each as a
// line: the action, how it ended, by whom, in which project, about what,
// and the details.
func events(t *testing.T, w *testworld.World, filter audit.Filter) []string {
	t.Helper()
	es := entries(t, w, filter)
	slices.Reverse(es)
	lines := make([]string, len(es))
	for i, e := range es {
		lines[i] = fmt.Sprintf("%s %s by %s:%s in %q on %s:%s %s",
			e.Action, e.Outcome, e.Actor.Type, e.Actor.ID, e.ProjectID, e.TargetType, e.TargetID, e.Details)
	}
	return lines
}

// checkEvents fails the test unless the audit events of the filter are the
// wanted ones, oldest first, as events shows them.
func checkEvents(t *testing.T, w *testworld.World, filter audit.Filter, want ...string) {
	t.Helper()
	if got := events(t, w, filter); !slices.Equal(got, want) {
		t.Errorf("the audit events are, oldest first:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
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

// grantedByQueries are the queries of grantedBy, by table.
var grantedByQueries = map[string]string{
	"platform_role_bindings": "SELECT ifnull(granted_by, '') FROM platform_role_bindings WHERE user_id = ? ORDER BY 1",
	"project_role_bindings":  "SELECT ifnull(granted_by, '') FROM project_role_bindings WHERE user_id = ? ORDER BY 1",
}

// grantedBy returns who granted the user's bindings, in the table, of
// platform or project role bindings: the IDs, sorted, "" for none.
func grantedBy(t *testing.T, w *testworld.World, table string, u users.User) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+w.DB.Path()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), grantedByQueries[table], u.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// checkCode fails the test unless err is the application error of the kind
// with the code, with the details, each "location: message", when any are
// given.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	if len(details) == 0 {
		return
	}
	var got []string
	for _, d := range e.Details {
		got = append(got, d.Location+": "+d.Message)
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s: the details are %q, want %q", what, got, details)
	}
}

// role returns the role called name.
func role(t *testing.T, w *testworld.World, name string) rbac.Role {
	t.Helper()
	r, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// managerRole creates a custom project role that holds members.manage and
// the permissions of viewer, but none of the others of operator, such as
// deployments.create, and returns it.
func managerRole(t *testing.T, w *testworld.World) rbac.Role {
	t.Helper()
	return w.Role(t, rbac.ScopeProject, append(slices.Clone(role(t, w, rbac.ViewerRole).Permissions), rbac.MembersManage)...)
}

// effective returns the user's effective permissions.
func effective(t *testing.T, w *testworld.World, u users.User) rbac.Effective {
	t.Helper()
	e, err := w.RBAC.EffectiveIn(t.Context(), w.DB.Read(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// grantsOf returns the stored grants of the invite with the ID.
func grantsOf(t *testing.T, w *testworld.World, id string) []queries.ListInviteGrantsRow {
	t.Helper()
	rows, err := w.DB.Read().ListInviteGrants(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// stored returns the stored invite with the ID.
func stored(t *testing.T, w *testworld.World, id string) queries.Invite {
	t.Helper()
	row, err := w.DB.Read().GetInvite(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// sameInvite reports whether a and b are the same invite, at the same
// times.
func sameInvite(a, b invites.Invite) bool {
	return a.ID == b.ID && a.Email == b.Email && a.Status == b.Status && slices.Equal(a.Grants, b.Grants) &&
		a.ExpiresAt.Equal(b.ExpiresAt) && a.ResentCount == b.ResentCount && a.CreatedAt.Equal(b.CreatedAt) &&
		a.CreatedBy == b.CreatedBy
}

// idsOf returns the IDs of the invites.
func idsOf(list []invites.Invite) []string {
	out := make([]string, len(list))
	for i, inv := range list {
		out[i] = inv.ID
	}
	return out
}

// addPermission adds the permission to the role, as an admin who edits it
// does.
func addPermission(t *testing.T, w *testworld.World, r rbac.Role, p rbac.Permission) {
	t.Helper()
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return q.AddRolePermission(ctx, queries.AddRolePermissionParams{RoleID: r.ID, Permission: string(p)})
	})
	if err != nil {
		t.Fatal(err)
	}
	w.RBAC.Invalidate()
}

// deleteProject deletes the project with the ID, with its role bindings and
// the invites' grants in it.
func deleteProject(t *testing.T, w *testworld.World, id string) {
	t.Helper()
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return q.DeleteProject(ctx, id)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.RBAC.Invalidate()
}

// An invite gives roles in projects and on the platform. Its email links
// to the frontend with the token, which it also shows on a line of its own,
// and lists the roles. The token previews the invite, and accepts it, which
// creates the account, active, without a password, created by the inviter,
// with the roles, granted by the inviter, and signs in with a session of
// the method invite.
func TestAcceptInvite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	inviter := f.w.User(t)
	f.w.Grant(t, inviter, f.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite, rbac.ProjectsCreate).Name)
	a := f.w.Project(t, inviter)
	operator, creator := role(t, f.w, rbac.OperatorRole), role(t, f.w, rbac.ProjectCreatorRole)
	start := f.clock.Now()
	expires := start.Add(7 * 24 * time.Hour)

	inv := f.create(t, inviter, " Ada@Example.COM ",
		invites.GrantSpec{ProjectID: a, RoleID: operator.ID}, invites.GrantSpec{RoleID: creator.ID})
	grants := []invites.Grant{
		{RoleID: creator.ID, RoleName: rbac.ProjectCreatorRole},
		{ProjectID: a, ProjectName: "Project 1", RoleID: operator.ID, RoleName: rbac.OperatorRole},
	}
	want := invites.Invite{ID: inv.ID, Email: "ada@example.com", Status: invites.Pending, Grants: grants,
		ExpiresAt: expires, CreatedAt: start, CreatedBy: inviter.ID}
	if !sameInvite(inv, want) {
		t.Errorf("Create = %+v, want %+v", inv, want)
	}
	if got := f.find(t, inviter, inv.ID); !sameInvite(got, want) {
		t.Errorf("the invite is listed as %+v, want %+v", got, want)
	}

	m := f.checkSent(t, 1)[0]
	tok := tokenOf(t, m, "ada@example.com")
	if m.Subject != "You're invited to myLab" {
		t.Errorf("the email's subject is %q", m.Subject)
	}
	lines := strings.Split(m.Text, "\n")
	for _, line := range []string{
		"User 1 invited you to myLab, with these roles:",
		"- project-creator on the platform",
		"- operator in the project Project 1",
		tok,
		"The invite works once, until " + expires.Format("2006-01-02 15:04") + " UTC. If it's sent again, only the newest email works.",
	} {
		if !slices.Contains(lines, line) {
			t.Errorf("the email has no line %q:\n%s", line, m.Text)
		}
	}
	if slices.Index(lines, "- project-creator on the platform") > slices.Index(lines, "- operator in the project Project 1") {
		t.Errorf("the email lists the roles out of order:\n%s", m.Text)
	}

	p := f.preview(t, tok)
	if p.Email != "ada@example.com" || p.InviterDisplayName != "User 1" || !slices.Equal(p.Grants, grants) ||
		!p.ExpiresAt.Equal(expires) {
		t.Errorf("Preview = %+v", p)
	}

	f.clock.Advance(time.Hour)
	acc, err := f.s.Accept(testworld.Anonymous(ctx), secret.FromString(tok), " Ada Lovelace ")
	if err != nil {
		t.Fatal(err)
	}
	u := acc.User
	if u.Email != "ada@example.com" || u.DisplayName != "Ada Lovelace" || u.Status != users.Active || u.HasPassword() ||
		u.CreatedBy != inviter.ID || !u.LastSignInAt.Equal(f.clock.Now()) {
		t.Errorf("the new user is %+v", u)
	}
	if acc.Session.UserID != u.ID || acc.Session.Method != auth.MethodInvite || len(acc.Dropped) != 0 {
		t.Errorf("the acceptance is %+v", acc)
	}
	principal, err := f.sessions.Authenticate(ctx, acc.Token)
	if err != nil || principal.ID != u.ID || principal.SessionID != acc.Session.ID {
		t.Errorf("Authenticate(the new session's token) = %+v, %v", principal, err)
	}
	if got, err := f.w.Users.Get(ctx, f.w.DB.Read(), u.ID); err != nil || got.Email != u.Email || got.HasPassword() {
		t.Errorf("the stored user is %+v, %v", got, err)
	}

	e := effective(t, f.w, u)
	if roles := e.ProjectRoles(a); !slices.Equal(roles, []string{rbac.OperatorRole}) {
		t.Errorf("the new user holds %q in the project, want operator", roles)
	}
	if got := e.Platform(); !slices.Equal(got, creator.Permissions) || e.Admin {
		t.Errorf("the new user holds %q on the platform, want project-creator's %q", got, creator.Permissions)
	}
	for _, table := range []string{"platform_role_bindings", "project_role_bindings"} {
		if got := grantedBy(t, f.w, table, u); !slices.Equal(got, []string{inviter.ID}) {
			t.Errorf("the new user's %s were granted by %q, want the inviter %s", table, got, inviter.ID)
		}
	}

	row := stored(t, f.w, inv.ID)
	if row.Status != string(invites.Accepted) || row.AcceptedBy == nil || *row.AcceptedBy != u.ID ||
		row.AcceptedAt == nil || *row.AcceptedAt != store.TimeToDB(f.clock.Now()) {
		t.Errorf("the accepted invite is stored as %+v", row)
	}
	if got := grantsOf(t, f.w, inv.ID); len(got) != 0 {
		t.Errorf("the accepted invite keeps the grants %+v", got)
	}
	want.Status, want.Grants = invites.Accepted, nil
	if got := f.find(t, inviter, inv.ID); !sameInvite(got, want) {
		t.Errorf("the accepted invite is listed as %+v, want %+v", got, want)
	}

	checkEvents(t, f.w, audit.Filter{ActorID: inviter.ID},
		fmt.Sprintf(`invite.created success by user:%s in "" on invite:%s `+
			`{"email":"ada@example.com","grants":[{"project_id":null,"role_id":"%s"},{"project_id":"%s","role_id":"%s"}]}`,
			inviter.ID, inv.ID, creator.ID, a, operator.ID))
	checkEvents(t, f.w, audit.Filter{ActorID: u.ID},
		fmt.Sprintf(`role_binding.granted success by user:%s in "" on user:%s `+
			`{"invite_id":"%s","role_id":"%s","scope":"platform","user_id":"%s"}`, u.ID, u.ID, inv.ID, creator.ID, u.ID),
		fmt.Sprintf(`role_binding.granted success by user:%s in %q on user:%s `+
			`{"invite_id":"%s","project_id":"%s","role_id":"%s","scope":"project","user_id":"%s"}`,
			u.ID, a, u.ID, inv.ID, a, operator.ID, u.ID),
		fmt.Sprintf(`invite.accepted success by user:%s in "" on invite:%s {"dropped_grants":[],"user_id":"%s"}`,
			u.ID, inv.ID, u.ID),
		fmt.Sprintf(`auth.signed_in success by user:%s in "" on session:%s {"method":"invite"}`, u.ID, acc.Session.ID))
}

// Inviting takes users.invite, and members.manage in each project of a
// grant. A project that the inviter doesn't see is a 404 that names the
// grant. The inviter must hold every permission of each role, where it's
// given: only an admin invites an admin. Nothing that's refused is stored
// or sent.
func TestCreateChecksTheInviter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	admin := f.w.User(t, rbac.AdminRole)
	p, p2, hidden := f.w.Project(t, admin), f.w.Project(t, admin), f.w.Project(t, admin)
	viewer, operator, adminRole := role(t, f.w, rbac.ViewerRole), role(t, f.w, rbac.OperatorRole), role(t, f.w, rbac.AdminRole)
	inviting := f.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite)
	reader := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	manager := managerRole(t, f.w)
	create := func(u users.User, grants ...invites.GrantSpec) error {
		_, err := f.s.Create(testworld.As(ctx, u), "ada@example.com", grants)
		return err
	}

	owner := f.w.User(t)
	f.w.Bind(t, p, owner, rbac.OwnerRole)
	checkCode(t, "an owner without users.invite invites", create(owner, invites.GrantSpec{ProjectID: p, RoleID: viewer.ID}),
		apperr.Forbidden, "permission_denied")
	_, err := f.s.List(testworld.As(ctx, owner), "", "", 10)
	checkCode(t, "an owner without users.invite lists the invites", err, apperr.Forbidden, "permission_denied")

	inviter := f.w.User(t, inviting.Name)
	f.w.Bind(t, p, inviter, rbac.OperatorRole)
	checkCode(t, "an operator invites to the project", create(inviter, invites.GrantSpec{ProjectID: p, RoleID: viewer.ID}),
		apperr.Forbidden, "permission_denied")
	checkCode(t, "inviting to a project that the inviter doesn't see",
		create(inviter, invites.GrantSpec{RoleID: inviting.ID}, invites.GrantSpec{ProjectID: hidden, RoleID: viewer.ID}),
		apperr.NotFound, "project_not_found", "body.grants[1].project_id: isn't a project that you see")
	checkCode(t, "inviting to a project that doesn't exist",
		create(inviter, invites.GrantSpec{ProjectID: ids.New(), RoleID: viewer.ID}),
		apperr.NotFound, "project_not_found", "body.grants[0].project_id: isn't a project that you see")

	// With a role that manages the members of p and p2, but lacks
	// operator's deployments.create, the inviter invites a viewer, and not
	// an operator; and they invite on the platform only with the roles
	// whose permissions they hold.
	f.w.Unbind(t, p, inviter, rbac.OperatorRole)
	f.w.Bind(t, p, inviter, manager.Name)
	f.w.Bind(t, p2, inviter, manager.Name)
	checkCode(t, "a manager invites an operator",
		create(inviter, invites.GrantSpec{ProjectID: p, RoleID: viewer.ID}, invites.GrantSpec{ProjectID: p, RoleID: operator.ID},
			invites.GrantSpec{ProjectID: p2, RoleID: operator.ID}),
		apperr.Forbidden, "escalation_denied", "role: operator")
	checkCode(t, "a manager invites an admin and a reader",
		create(inviter, invites.GrantSpec{ProjectID: p2, RoleID: operator.ID}, invites.GrantSpec{RoleID: reader.ID},
			invites.GrantSpec{RoleID: adminRole.ID}, invites.GrantSpec{RoleID: inviting.ID}),
		apperr.Forbidden, "escalation_denied", "role: admin", "role: "+reader.Name, "role: operator")
	f.checkSent(t, 0)
	if list := f.list(t, admin, ""); len(list) != 0 {
		t.Fatalf("the refused invites stored %+v", list)
	}

	f.create(t, inviter, "ada@example.com", invites.GrantSpec{ProjectID: p, RoleID: viewer.ID},
		invites.GrantSpec{ProjectID: p2, RoleID: manager.ID}, invites.GrantSpec{RoleID: inviting.ID})
	f.create(t, admin, "grace@example.com", invites.GrantSpec{RoleID: adminRole.ID})
	f.checkSent(t, 2)
}

// An invite's address and grants are checked before anything else: the
// errors name each field at fault. Its roles must exist, and have the scope
// of their grants, and its projects still exist when it's stored.
func TestCreateValidates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	p := f.w.Project(t, admin)
	viewer, operator, creator := role(t, f.w, rbac.ViewerRole), role(t, f.w, rbac.OperatorRole),
		role(t, f.w, rbac.ProjectCreatorRole)
	g := invites.GrantSpec{ProjectID: p, RoleID: viewer.ID}
	unknown := make([]invites.GrantSpec, invites.MaxGrants+1)
	for i := range unknown {
		unknown[i] = invites.GrantSpec{RoleID: ids.New()}
	}
	for _, c := range []struct {
		what    string
		email   string
		grants  []invites.GrantSpec
		details []string
	}{
		{"an invalid address", "ada", []invites.GrantSpec{g}, []string{"body.email: isn't an email address, such as ann@example.com"}},
		{"no grants", "ada@example.com", nil, []string{"body.grants: is empty"}},
		{"too many grants", "ada@example.com", unknown, []string{"body.grants: has more than 100 grants"}},
		{"repeated grants", "ada@example.com", []invites.GrantSpec{g, {RoleID: viewer.ID}, g, g},
			[]string{"body.grants[2]: is already in the list", "body.grants[3]: is already in the list"}},
		{"no address and no grants", " ", []invites.GrantSpec{}, []string{"body.email: is empty", "body.grants: is empty"}},
	} {
		_, err := f.s.Create(ctx, c.email, c.grants)
		checkCode(t, c.what, err, apperr.Validation, "validation_failed", c.details...)
	}

	// 100 grants are allowed: these fail since their roles don't exist.
	_, err := f.s.Create(ctx, "ada@example.com", unknown[:invites.MaxGrants])
	checkCode(t, "100 grants of unknown roles", err, apperr.NotFound, "role_not_found")
	_, err = f.s.Create(ctx, "ada@example.com", []invites.GrantSpec{{RoleID: creator.ID}, unknown[0],
		{ProjectID: p, RoleID: unknown[1].RoleID}, {RoleID: viewer.ID}})
	checkCode(t, "grants of unknown roles", err, apperr.NotFound, "role_not_found",
		"body.grants[1].role_id: isn't a role", "body.grants[2].role_id: isn't a role")
	_, err = f.s.Create(ctx, "ada@example.com", []invites.GrantSpec{{RoleID: viewer.ID}, {ProjectID: p, RoleID: creator.ID}, g})
	checkCode(t, "grants of roles of the wrong scope", err, apperr.Validation, "role_scope_mismatch",
		"body.grants[0].role_id: viewer is a project role", "body.grants[1].role_id: project-creator is a platform role")

	// Projects deleted between the checks and the transaction: their
	// grants fail, unless an unknown role or one of the wrong scope does.
	for _, c := range []struct {
		what    string
		grants  func(gone string) []invites.GrantSpec
		code    string
		details []string
	}{
		{"grants in a deleted project", func(gone string) []invites.GrantSpec {
			return []invites.GrantSpec{g, {ProjectID: gone, RoleID: viewer.ID}, {ProjectID: gone, RoleID: operator.ID}}
		}, "project_not_found", []string{"body.grants[1].project_id: isn't a project", "body.grants[2].project_id: isn't a project"}},
		{"a grant in a deleted project and one of the wrong scope", func(gone string) []invites.GrantSpec {
			return []invites.GrantSpec{{ProjectID: gone, RoleID: viewer.ID}, {RoleID: viewer.ID}}
		}, "role_scope_mismatch", []string{"body.grants[1].role_id: viewer is a project role"}},
		{"a grant in a deleted project and one of an unknown role", func(gone string) []invites.GrantSpec {
			return []invites.GrantSpec{{ProjectID: gone, RoleID: viewer.ID}, unknown[0]}
		}, "role_not_found", []string{"body.grants[1].role_id: isn't a role"}},
	} {
		gone := f.w.Project(t, admin)
		invites.AfterChecks(f.s, func() { deleteProject(t, f.w, gone) })
		_, err := f.s.Create(ctx, "ada@example.com", c.grants(gone))
		e, _ := errors.AsType[*apperr.Error](err)
		kind := apperr.NotFound
		if c.code == "role_scope_mismatch" {
			kind = apperr.Validation
		}
		checkCode(t, c.what, err, kind, c.code, c.details...)
		if e != nil && e.Kind != kind {
			t.Errorf("%s: the error's kind is %s", c.what, e.Kind)
		}
	}
	invites.AfterChecks(f.s, nil)
	f.checkSent(t, 0)
	if list := f.list(t, admin, ""); len(list) != 0 {
		t.Fatalf("the refused invites stored %+v", list)
	}
}

// The address of a user who isn't removed can't be invited, nor one that
// has a pending invite, until that invite expires, which frees it and
// deletes its grants: those of that invite only. A revoked invite frees its
// address at once, and stays revoked.
func TestCreateChecksTheAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	g := invites.GrantSpec{ProjectID: f.w.Project(t, admin), RoleID: role(t, f.w, rbac.ViewerRole).ID}
	create := func(email string) error {
		_, err := f.s.Create(ctx, email, []invites.GrantSpec{g})
		return err
	}

	disabled, removed := f.w.User(t), f.w.User(t)
	f.w.SetStatus(t, disabled, users.Disabled)
	f.w.SetStatus(t, removed, users.Removed)
	for _, email := range []string{" " + strings.ToUpper(admin.Email), disabled.Email} {
		checkCode(t, "inviting "+email, create(email), apperr.Conflict, "user_exists", "body.email: is a user's")
	}
	other := f.create(t, admin, removed.Email, g)

	first := f.create(t, admin, "ada@example.com", g)
	checkCode(t, "inviting an address with a pending invite", create("ADA@example.com"),
		apperr.Conflict, "invite_pending", "body.email: has a pending invite")
	f.clock.Set(first.ExpiresAt.Add(-time.Millisecond))
	checkCode(t, "inviting an address whose pending invite expires in a millisecond", create("ada@example.com"),
		apperr.Conflict, "invite_pending", "body.email: has a pending invite")
	if got := grantsOf(t, f.w, first.ID); len(got) != 1 {
		t.Fatalf("the pending invite has the grants %+v, want 1", got)
	}

	f.clock.Set(first.ExpiresAt)
	second := f.create(t, admin, "ada@example.com", g)
	if row := stored(t, f.w, first.ID); row.Status != string(invites.Expired) {
		t.Errorf("the replaced invite is stored as %s, want expired", row.Status)
	}
	if got := grantsOf(t, f.w, first.ID); len(got) != 0 {
		t.Errorf("the expired invite keeps the grants %+v", got)
	}
	if got := grantsOf(t, f.w, second.ID); len(got) != 1 {
		t.Errorf("the new invite has the grants %+v, want 1", got)
	}
	// The other invite past its expiry waits for the job.
	if row, got := stored(t, f.w, other.ID), grantsOf(t, f.w, other.ID); row.Status != string(invites.Pending) || len(got) != 1 {
		t.Errorf("another address's invite past its expiry is stored as %s with the grants %+v, want pending with 1",
			row.Status, got)
	}

	f.revoke(t, admin, second.ID)
	third := f.create(t, admin, "ada@example.com", g)
	// Once the revoked invite is past its expiry too, the next invite of its
	// address leaves it revoked.
	f.clock.Set(third.ExpiresAt)
	f.create(t, admin, "ada@example.com", g)
	if row := stored(t, f.w, second.ID); row.Status != string(invites.Revoked) {
		t.Errorf("the revoked invite is stored as %s, want revoked", row.Status)
	}
	f.checkSent(t, 5)
}

// A token works only for a pending invite that hasn't expired, and whose
// inviter is active: otherwise previewing it, and accepting it, fail with
// one error, whatever the reason, which only the audit event of the failed
// acceptance records. An invite whose inviter isn't active stays pending,
// and works again once they're enabled.
func TestTokensThatDontWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	g := invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID}

	unknown, _ := token.New(token.Invite)
	session, _ := token.New(token.Session)
	for _, tok := range []string{"", "mli_", "an invite", string(session.Reveal()), string(unknown.Reveal())} {
		f.acceptFails(t, tok, "", "unknown_invite")
	}

	resent, old := f.invite(t, admin, "resent@example.com", g)
	f.resend(t, admin, resent.ID)
	f.acceptFails(t, old, "", "unknown_invite")
	f.acceptFails(t, strings.ToUpper(old[:4])+old[4:], "", "unknown_invite")

	revoked, tok := f.invite(t, admin, "revoked@example.com", g)
	f.revoke(t, admin, revoked.ID)
	f.acceptFails(t, tok, revoked.ID, "revoked")

	accepted, tok := f.invite(t, admin, "accepted@example.com", g)
	f.accept(t, tok)
	f.acceptFails(t, tok, accepted.ID, "accepted")

	expired, tok := f.invite(t, admin, "expired@example.com", g)
	f.clock.Set(expired.ExpiresAt.Add(-time.Millisecond))
	f.preview(t, tok)
	f.clock.Set(expired.ExpiresAt)
	f.acceptFails(t, tok, expired.ID, "expired")
	if _, err := f.s.ExpireDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if row := stored(t, f.w, expired.ID); row.Status != string(invites.Expired) {
		t.Fatalf("the expired invite is stored as %s", row.Status)
	}
	f.acceptFails(t, tok, expired.ID, "expired")

	inviter := f.w.User(t, rbac.AdminRole)
	inv, tok := f.invite(t, inviter, "ada@example.com", g)
	f.w.SetStatus(t, inviter, users.Disabled)
	f.acceptFails(t, tok, inv.ID, "inviter_not_active")
	if got := f.find(t, admin, inv.ID); got.Status != invites.Pending || len(got.Grants) != 1 {
		t.Errorf("the invite of a disabled inviter is %+v, want pending with its grant", got)
	}
	if u, err := f.w.Users.GetByEmail(t.Context(), f.w.DB.Read(), "ada@example.com"); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("the failed acceptance created the user %+v, %v", u, err)
	}
	f.w.SetStatus(t, inviter, users.Active)
	if p := f.preview(t, tok); p.InviterDisplayName != inviter.DisplayName {
		t.Errorf("the preview is %+v", p)
	}
	if acc := f.accept(t, tok); acc.User.CreatedBy != inviter.ID {
		t.Errorf("the new user is %+v", acc.User)
	}

	removed := f.w.User(t, rbac.AdminRole)
	inv, tok = f.invite(t, removed, "grace@example.com", g)
	f.w.SetStatus(t, removed, users.Removed)
	f.acceptFails(t, tok, inv.ID, "inviter_not_active")
}

// Accepting an invite checks its grants again against the inviter's
// permissions as they are by then, read in its transaction: the grants that
// the inviter can no longer give are dropped, which the acceptance shows,
// and the audit log records.
func TestAcceptChecksTheInviterAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	p1, p2 := f.w.Project(t, admin), f.w.Project(t, admin)
	manager := managerRole(t, f.w)
	inviting := f.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite)
	reader := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	looker := f.w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	viewer := role(t, f.w, rbac.ViewerRole)
	inviter := f.w.User(t, inviting.Name, reader.Name)
	f.w.Bind(t, p1, inviter, manager.Name)
	f.w.Bind(t, p2, inviter, manager.Name)
	inv, tok := f.invite(t, inviter, "ada@example.com",
		invites.GrantSpec{ProjectID: p1, RoleID: viewer.ID}, invites.GrantSpec{ProjectID: p2, RoleID: viewer.ID},
		invites.GrantSpec{ProjectID: p2, RoleID: looker.ID}, invites.GrantSpec{RoleID: reader.ID},
		invites.GrantSpec{RoleID: inviting.ID})

	// Since then, the inviter lost members.manage in p1, though they still
	// see it, and users.read; and looker gained deployments.create, which
	// the inviter lacks in p2.
	f.w.Unbind(t, p1, inviter, manager.Name)
	f.w.Bind(t, p1, inviter, rbac.ViewerRole)
	f.w.Revoke(t, inviter, reader.Name)
	addPermission(t, f.w, looker, rbac.DeploymentsCreate)

	acc := f.accept(t, tok)
	u := acc.User
	dropped := []invites.Grant{
		{RoleID: reader.ID, RoleName: reader.Name},
		{ProjectID: p1, ProjectName: "Project 1", RoleID: viewer.ID, RoleName: rbac.ViewerRole},
		{ProjectID: p2, ProjectName: "Project 2", RoleID: looker.ID, RoleName: looker.Name},
	}
	if !slices.Equal(acc.Dropped, dropped) {
		t.Errorf("the dropped grants are %+v, want %+v", acc.Dropped, dropped)
	}
	e := effective(t, f.w, u)
	if got := e.ProjectRoles(p1); len(got) != 0 {
		t.Errorf("the new user holds %q in p1, want nothing", got)
	}
	if got := e.ProjectRoles(p2); !slices.Equal(got, []string{rbac.ViewerRole}) {
		t.Errorf("the new user holds %q in p2, want viewer", got)
	}
	if got := e.Platform(); !slices.Equal(got, []rbac.Permission{rbac.UsersInvite}) {
		t.Errorf("the new user holds %q on the platform, want users.invite", got)
	}
	checkEvents(t, f.w, audit.Filter{ActorID: u.ID},
		fmt.Sprintf(`role_binding.granted success by user:%s in "" on user:%s `+
			`{"invite_id":"%s","role_id":"%s","scope":"platform","user_id":"%s"}`, u.ID, u.ID, inv.ID, inviting.ID, u.ID),
		fmt.Sprintf(`role_binding.granted success by user:%s in %q on user:%s `+
			`{"invite_id":"%s","project_id":"%s","role_id":"%s","scope":"project","user_id":"%s"}`,
			u.ID, p2, u.ID, inv.ID, p2, viewer.ID, u.ID),
		fmt.Sprintf(`invite.accepted success by user:%s in "" on invite:%s {"dropped_grants":[`+
			`{"project_id":null,"role_id":"%s"},{"project_id":"%s","role_id":"%s"},{"project_id":"%s","role_id":"%s"}],"user_id":"%s"}`,
			u.ID, inv.ID, reader.ID, p1, viewer.ID, p2, looker.ID, u.ID),
		fmt.Sprintf(`auth.signed_in success by user:%s in "" on session:%s {"method":"invite"}`, u.ID, acc.Session.ID))

	// An admin's invite of an admin gives nothing once they're no longer
	// one.
	former := f.w.User(t, rbac.AdminRole)
	adminRole := role(t, f.w, rbac.AdminRole)
	_, tok = f.invite(t, former, "grace@example.com", invites.GrantSpec{RoleID: adminRole.ID})
	f.w.Revoke(t, former, rbac.AdminRole)
	acc = f.accept(t, tok)
	if want := []invites.Grant{{RoleID: adminRole.ID, RoleName: rbac.AdminRole}}; !slices.Equal(acc.Dropped, want) {
		t.Errorf("the dropped grants are %+v, want %+v", acc.Dropped, want)
	}
	if e := effective(t, f.w, acc.User); e.Admin || len(e.Platform()) != 0 {
		t.Errorf("the new user holds %q on the platform, want nothing", e.Platform())
	}

	// The check reads the inviter's permissions in the acceptance's
	// transaction, not from the cache, which a change that has committed
	// may not have invalidated yet: here, one by which the inviter no longer
	// manages the members of p2.
	_, tok = f.invite(t, inviter, "linus@example.com", invites.GrantSpec{ProjectID: p2, RoleID: viewer.ID})
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteProjectRoleBinding(ctx, queries.DeleteProjectRoleBindingParams{
			ProjectID: p2, UserID: inviter.ID, RoleID: manager.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if cached, err := f.w.RBAC.Resolve(t.Context(), inviter.ID); err != nil || !cached.HasProject(p2, rbac.MembersManage) {
		t.Fatalf("the cache holds %q in p2 for the inviter, %v, want members.manage", cached.Project(p2), err)
	}
	acc = f.accept(t, tok)
	want := []invites.Grant{{ProjectID: p2, ProjectName: "Project 2", RoleID: viewer.ID, RoleName: rbac.ViewerRole}}
	if !slices.Equal(acc.Dropped, want) {
		t.Errorf("the dropped grants are %+v, want %+v", acc.Dropped, want)
	}
}

// Deleting a project deletes the invites' grants in it: an invite no longer
// shows them, and accepting it gives its other grants, and drops none.
func TestGrantsGoWithTheirProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	p1, p2 := f.w.Project(t, admin), f.w.Project(t, admin)
	viewer := role(t, f.w, rbac.ViewerRole)
	inv, tok := f.invite(t, admin, "ada@example.com",
		invites.GrantSpec{ProjectID: p1, RoleID: viewer.ID}, invites.GrantSpec{ProjectID: p2, RoleID: viewer.ID})

	deleteProject(t, f.w, p1)
	if got := grantsOf(t, f.w, inv.ID); len(got) != 1 || got[0].ProjectID == nil || *got[0].ProjectID != p2 {
		t.Errorf("the invite's stored grants are %+v, want the one in p2", got)
	}
	want := []invites.Grant{{ProjectID: p2, ProjectName: "Project 2", RoleID: viewer.ID, RoleName: rbac.ViewerRole}}
	if got := f.find(t, admin, inv.ID); !slices.Equal(got.Grants, want) {
		t.Errorf("the invite's grants are %+v, want %+v", got.Grants, want)
	}
	acc := f.accept(t, tok)
	if len(acc.Dropped) != 0 {
		t.Errorf("the dropped grants are %+v, want none", acc.Dropped)
	}
	if got := effective(t, f.w, acc.User).ProjectRoles(p2); !slices.Equal(got, []string{rbac.ViewerRole}) {
		t.Errorf("the new user holds %q in p2, want viewer", got)
	}
}

// The master keeps an invite's token only as its hash: neither the
// database's files nor the audit log hold a token, once its email is sent.
func TestTokensAreNotStored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	inv, first := f.invite(t, admin, "ada@example.com", invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID})
	_, second := f.resend(t, admin, inv.ID)

	raw := databaseFiles(t, f.w)
	if !bytes.Contains(raw, []byte(token.Hash([]byte(second)))) {
		t.Fatal("the database's files don't hold the token's hash: they aren't where the test looks")
	}
	for _, tok := range []string{first, second} {
		if bytes.Contains(raw, []byte(tok)) {
			t.Errorf("the database's files hold the token %s", tok)
		}
	}

	acc := f.accept(t, second)
	secrets := []string{first, second, string(acc.Token.Reveal()), string(token.Invite), string(token.Session)}
	for _, e := range entries(t, f.w, audit.Filter{}) {
		shown := fmt.Sprintf("%+v %s", e, e.Details)
		for _, s := range secrets {
			if strings.Contains(shown, s) {
				t.Errorf("the audit event %s shows %q", shown, s)
			}
		}
	}
}

// checkInUse fails the test unless err is the role_in_use conflict, with
// the counts of the role's platform bindings, project bindings and pending
// invites.
func checkInUse(t *testing.T, what string, err error, platform, project, invites int) {
	t.Helper()
	checkCode(t, what, err, apperr.Conflict, rbac.CodeRoleInUse, fmt.Sprintf("platform_bindings: %d", platform),
		fmt.Sprintf("project_bindings: %d", project), fmt.Sprintf("pending_invites: %d", invites))
}

// A role that a pending invite gives can't be deleted, until the invite
// stops being pending: once it's revoked, or past its expiry.
func TestRolesOfPendingInvites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	looker := f.w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	reader := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	inv := f.create(t, admin, "ada@example.com",
		invites.GrantSpec{ProjectID: f.w.Project(t, admin), RoleID: looker.ID}, invites.GrantSpec{RoleID: reader.ID})
	checkInUse(t, "deleting a project role that a pending invite gives", f.w.RBAC.DeleteRole(ctx, looker.ID), 0, 0, 1)
	checkInUse(t, "deleting a platform role that a pending invite gives", f.w.RBAC.DeleteRole(ctx, reader.ID), 0, 0, 1)

	f.revoke(t, admin, inv.ID)
	if err := f.w.RBAC.DeleteRole(ctx, looker.ID); err != nil {
		t.Errorf("deleting a role that a revoked invite gave: %v", err)
	}

	// The permission checks keep the real time, at which an invite created
	// 8 days ago is past its expiry, though no job marked it so.
	f.clock.Set(f.clock.Now().Add(-8 * 24 * time.Hour))
	old := f.create(t, admin, "grace@example.com", invites.GrantSpec{RoleID: reader.ID})
	if err := f.w.RBAC.DeleteRole(ctx, reader.ID); err != nil {
		t.Errorf("deleting a role that only an expired invite gives: %v", err)
	}
	if row := stored(t, f.w, old.ID); row.Status != string(invites.Pending) {
		t.Errorf("the expired invite is stored as %s, want pending, which only the job changes", row.Status)
	}
}

// A resend gives the pending invite a new token, which works for 7 days
// from then, in an email like the first, and stops the old one. Each invite
// is resent at most 5 times a day, and the limit never hides the 404 of an
// unknown invite, nor the 409 of one that isn't pending.
func TestResend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	g := invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID}
	start := f.clock.Now()
	inv, first := f.invite(t, admin, "ada@example.com", g)

	f.clock.Advance(3 * 24 * time.Hour)
	resent, second := f.resend(t, admin, inv.ID)
	want := inv
	want.ExpiresAt, want.ResentCount = f.clock.Now().Add(7*24*time.Hour), 1
	if !sameInvite(resent, want) {
		t.Errorf("Resend = %+v, want %+v", resent, want)
	}
	if got := f.find(t, admin, inv.ID); !sameInvite(got, want) {
		t.Errorf("the resent invite is listed as %+v, want %+v", got, want)
	}
	m := f.drain(t)[1]
	lines := strings.Split(m.Text, "\n")
	for _, line := range []string{
		"User 1 invited you to myLab, with these roles:",
		"- project-creator on the platform",
		"The invite works once, until " + want.ExpiresAt.Format("2006-01-02 15:04") +
			" UTC. If it's sent again, only the newest email works.",
	} {
		if !slices.Contains(lines, line) {
			t.Errorf("the resent email has no line %q:\n%s", line, m.Text)
		}
	}
	f.acceptFails(t, first, "", "unknown_invite")
	f.clock.Set(start.Add(7 * 24 * time.Hour))
	if p := f.preview(t, second); !p.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("the preview of the resent invite is %+v", p)
	}
	checkEvents(t, f.w, audit.Filter{ActionPrefix: string(audit.InviteResent)},
		fmt.Sprintf(`invite.resent success by user:%s in "" on invite:%s {"resent_count":1}`, admin.ID, inv.ID))

	// The resend of 4 days ago no longer counts: 5 pass at once, and the
	// sixth waits for a fifth of a day.
	for range 5 {
		f.resend(t, admin, inv.ID)
	}
	_, err := f.s.Resend(ctx, inv.ID)
	checkCode(t, "the sixth resend in a day", err, apperr.RateLimited, "rate_limited")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.RetryAfter != 24*time.Hour/5 {
		t.Errorf("the sixth resend in a day: %v, want a retry after %v", err, 24*time.Hour/5)
	}
	f.clock.Advance(24*time.Hour/5 - time.Millisecond)
	_, err = f.s.Resend(ctx, inv.ID)
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != "rate_limited" || e.RetryAfter != time.Millisecond {
		t.Errorf("a resend a millisecond too early: %v, want a retry after 1ms", err)
	}
	f.clock.Advance(time.Millisecond)
	if resent, _ := f.resend(t, admin, inv.ID); resent.ResentCount != 7 {
		t.Errorf("the invite was resent %d times, want 7", resent.ResentCount)
	}

	// The limit is the invite's: another is resent at once.
	other := f.create(t, admin, "grace@example.com", g)
	f.resend(t, admin, other.ID)

	_, err = f.s.Resend(ctx, ids.New())
	checkCode(t, "resending an unknown invite", err, apperr.NotFound, "invite_not_found")
	f.revoke(t, admin, inv.ID)
	_, err = f.s.Resend(ctx, inv.ID)
	checkCode(t, "resending a revoked invite over the limit", err, apperr.Conflict, "invite_not_pending")
	f.clock.Set(f.find(t, admin, other.ID).ExpiresAt)
	_, err = f.s.Resend(ctx, other.ID)
	checkCode(t, "resending an expired invite", err, apperr.Conflict, "invite_not_pending")
	f.checkSent(t, 10)
}

// Revoking a pending invite stops its token, deletes its grants, and is
// recorded. An invite that isn't pending, or past its expiry, can't be
// revoked.
func TestRevoke(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	g := invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID}
	inv := f.create(t, admin, "ada@example.com", g)
	revoker := f.w.User(t, f.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite).Name)

	f.clock.Advance(time.Minute)
	f.revoke(t, revoker, inv.ID)
	row := stored(t, f.w, inv.ID)
	if row.Status != string(invites.Revoked) || row.RevokedBy == nil || *row.RevokedBy != revoker.ID ||
		row.RevokedAt == nil || *row.RevokedAt != store.TimeToDB(f.clock.Now()) {
		t.Errorf("the revoked invite is stored as %+v", row)
	}
	if got := grantsOf(t, f.w, inv.ID); len(got) != 0 {
		t.Errorf("the revoked invite keeps the grants %+v", got)
	}
	if got := f.find(t, admin, inv.ID); got.Status != invites.Revoked || got.Grants != nil {
		t.Errorf("the revoked invite is listed as %+v", got)
	}
	checkEvents(t, f.w, audit.Filter{ActionPrefix: string(audit.InviteRevoked)},
		fmt.Sprintf(`invite.revoked success by user:%s in "" on invite:%s {}`, revoker.ID, inv.ID))

	checkCode(t, "revoking a revoked invite", f.s.Revoke(ctx, inv.ID), apperr.Conflict, "invite_not_pending")
	checkCode(t, "revoking an unknown invite", f.s.Revoke(ctx, ids.New()), apperr.NotFound, "invite_not_found")
	expired := f.create(t, admin, "grace@example.com", g)
	f.clock.Set(expired.ExpiresAt)
	checkCode(t, "revoking an expired invite", f.s.Revoke(ctx, expired.ID), apperr.Conflict, "invite_not_pending")
	if row := stored(t, f.w, expired.ID); row.Status != string(invites.Pending) || row.RevokedAt != nil {
		t.Errorf("the expired invite is stored as %+v", row)
	}
	owner := f.w.User(t)
	checkCode(t, "an owner without users.invite revokes", f.s.Revoke(testworld.As(t.Context(), owner), expired.ID),
		apperr.Forbidden, "permission_denied")
	_, err := f.s.Resend(testworld.As(t.Context(), owner), expired.ID)
	checkCode(t, "an owner without users.invite resends", err, apperr.Forbidden, "permission_denied")
}

// The expiry marks the pending invites at or past their expiry as
// expired, and deletes their grants, in batches, however many there are.
// The expiry job runs it at its start.
func TestExpireDue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := t.Context()
	reader := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	g := invites.GrantSpec{RoleID: reader.ID}
	start := f.clock.Now()
	due := f.create(t, admin, "due@example.com", g)
	f.clock.Advance(time.Millisecond)
	later := f.create(t, admin, "later@example.com", g)
	revoked := f.create(t, admin, "revoked@example.com", g)
	f.revoke(t, admin, revoked.ID)

	// More due invites than two batches.
	const bulk = 2001
	bulkIDs := make([]string, bulk)
	err := f.w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		for i := range bulk {
			bulkIDs[i] = ids.New()
			if _, err := q.CreateInvite(ctx, queries.CreateInviteParams{
				ID:        bulkIDs[i],
				Email:     fmt.Sprintf("bulk%d@example.com", i),
				TokenHash: fmt.Sprintf("%064x", i),
				ExpiresAt: store.TimeToDB(start.Add(-time.Duration(i) * time.Millisecond)),
				CreatedAt: store.TimeToDB(start),
				CreatedBy: admin.ID,
			}); err != nil {
				return err
			}
			err := q.AddInviteGrant(ctx, queries.AddInviteGrantParams{InviteID: bulkIDs[i], RoleID: reader.ID, RoleScope: string(rbac.ScopePlatform)})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	f.clock.Set(start.Add(invites.Lifetime))
	if n, err := f.s.ExpireDue(ctx); err != nil || n != bulk+1 {
		t.Fatalf("ExpireDue = %d, %v; want %d", n, err, bulk+1)
	}
	for _, id := range append([]string{due.ID}, bulkIDs...) {
		if row := stored(t, f.w, id); row.Status != string(invites.Expired) {
			t.Fatalf("the due invite %s is stored as %s", id, row.Status)
		}
		if got := grantsOf(t, f.w, id); len(got) != 0 {
			t.Fatalf("the expired invite %s keeps the grants %+v", id, got)
		}
	}
	if row := stored(t, f.w, later.ID); row.Status != string(invites.Pending) || len(grantsOf(t, f.w, later.ID)) != 1 {
		t.Errorf("the invite that's due a millisecond later is stored as %+v", row)
	}
	if row := stored(t, f.w, revoked.ID); row.Status != string(invites.Revoked) {
		t.Errorf("the revoked invite is stored as %+v", row)
	}
	if n, err := f.s.ExpireDue(ctx); err != nil || n != 0 {
		t.Errorf("ExpireDue again = %d, %v; want 0", n, err)
	}

	f.clock.Advance(time.Millisecond)
	job := f.s.ExpiryJob()
	if err := job.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := job.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for stored(t, f.w, later.ID).Status != string(invites.Expired) {
		if time.Now().After(deadline) {
			t.Fatal("the expiry job didn't expire the due invite")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Of concurrent acceptances of a token, one creates the user, and the
// others fail, as acceptances of an accepted invite.
func TestAcceptConcurrently(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	_, tok := f.invite(t, admin, "ada@example.com", invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID})
	const n = 8
	var accepted, failed atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			_, err := f.s.Accept(testworld.Anonymous(t.Context()), secret.FromString(tok), "Ada Lovelace")
			switch {
			case err == nil:
				accepted.Add(1)
			case errors.Is(err, invites.ErrInvalidInvite):
				failed.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if accepted.Load() != 1 || failed.Load() != n-1 {
		t.Errorf("%d acceptances succeeded and %d failed, want 1 and %d", accepted.Load(), failed.Load(), n-1)
	}
	es := entries(t, f.w, audit.Filter{ActionPrefix: string(audit.AuthSignInFailed)})
	for _, e := range es {
		if string(e.Details) != `{"method":"invite","reason":"accepted"}` {
			t.Errorf("a failed acceptance recorded %s", e.Details)
		}
	}
	if len(es) != n-1 {
		t.Errorf("%d failed acceptances recorded, want %d", len(es), n-1)
	}
}

// An acceptance with an invalid display name fails before it looks at the
// token, and records nothing. One for an address that a user has by now
// fails, and leaves the invite pending, until that user is removed.
func TestAcceptRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.Anonymous(t.Context())
	inv, tok := f.invite(t, admin, "ada@example.com", invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID})

	before := len(entries(t, f.w, audit.Filter{}))
	for _, name := range []string{" ", strings.Repeat("a", users.MaxDisplayNameLength+1)} {
		_, err := f.s.Accept(ctx, secret.FromString(tok), name)
		checkCode(t, fmt.Sprintf("accepting as %q", name), err, apperr.Validation, "validation_failed")
		_, err = f.s.Accept(ctx, secret.FromString("an invite"), name)
		checkCode(t, fmt.Sprintf("accepting a bad token as %q", name), err, apperr.Validation, "validation_failed")
	}
	if n := len(entries(t, f.w, audit.Filter{})); n != before {
		t.Errorf("the acceptances with invalid display names recorded %d events", n-before)
	}

	var existing users.User
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		var err error
		existing, err = f.w.Users.Create(ctx, q, users.NewUser{Email: "ada@example.com", DisplayName: "Ada"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Accept(ctx, secret.FromString(tok), "Ada Lovelace")
	checkCode(t, "accepting an invite of a user's address", err, apperr.Conflict, "user_exists")
	if e, ok := errors.AsType[*apperr.Error](err); ok && len(e.Details) != 0 {
		t.Errorf("the conflict has the details %+v, which name no field of the request", e.Details)
	}
	if got := f.find(t, admin, inv.ID); got.Status != invites.Pending || len(got.Grants) != 1 {
		t.Errorf("the invite is %+v, want pending with its grant", got)
	}
	if n := len(entries(t, f.w, audit.Filter{})); n != before {
		t.Errorf("the refused acceptance recorded %d events", n-before)
	}
	f.w.SetStatus(t, existing, users.Removed)
	if acc := f.accept(t, tok); acc.User.ID == existing.ID || acc.User.Email != "ada@example.com" {
		t.Errorf("the new user is %+v", acc.User)
	}
}

// The invites are listed in the order of their IDs, of a status or every
// one, where a pending invite at or past its expiry is expired. The grants
// in projects that the caller doesn't see are left out, as from a resend.
func TestList(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	p := f.w.Project(t, admin)
	viewer, creator := role(t, f.w, rbac.ViewerRole), role(t, f.w, rbac.ProjectCreatorRole)
	g := invites.GrantSpec{RoleID: creator.ID}
	now := f.clock.Now()

	f.clock.Set(now.Add(-8 * 24 * time.Hour))
	expired := f.create(t, admin, "expired@example.com", g)
	f.clock.Set(now.Add(-invites.Lifetime))
	due := f.create(t, admin, "due@example.com", g)
	f.clock.Set(now)
	pending := f.create(t, admin, "pending@example.com", invites.GrantSpec{ProjectID: p, RoleID: viewer.ID}, g)
	accepted, tok := f.invite(t, admin, "accepted@example.com", g)
	f.accept(t, tok)
	revoked := f.create(t, admin, "revoked@example.com", g)
	f.revoke(t, admin, revoked.ID)

	all := []string{expired.ID, due.ID, pending.ID, accepted.ID, revoked.ID}
	for status, want := range map[invites.Status][]string{
		"":               all,
		invites.Pending:  {pending.ID},
		invites.Accepted: {accepted.ID},
		invites.Revoked:  {revoked.ID},
		invites.Expired:  {expired.ID, due.ID},
	} {
		list := f.list(t, admin, status)
		if got := idsOf(list); !slices.Equal(got, want) {
			t.Errorf("the invites of the status %q are %q, want %q", status, got, want)
		}
		for _, inv := range list {
			if status != "" && inv.Status != status {
				t.Errorf("the invite %s is listed as %s, among the %s ones", inv.ID, inv.Status, status)
			}
		}
	}
	for _, inv := range f.list(t, admin, "") {
		wantStatus := map[string]invites.Status{expired.ID: invites.Expired, due.ID: invites.Expired,
			pending.ID: invites.Pending, accepted.ID: invites.Accepted, revoked.ID: invites.Revoked}[inv.ID]
		if inv.Status != wantStatus || (inv.Status == invites.Pending) != (inv.Grants != nil) {
			t.Errorf("the invite %s is listed as %+v, want %s, with grants only when it's pending", inv.ID, inv, wantStatus)
		}
	}
	list, err := f.s.List(ctx, "", all[1], 2)
	if err != nil || !slices.Equal(idsOf(list), all[2:4]) {
		t.Errorf("List(after the second, 2) = %q, %v; want %q", idsOf(list), err, all[2:4])
	}
	_, err = f.s.List(ctx, "unknown", "", 10)
	checkCode(t, "listing the invites of an unknown status", err, apperr.Validation, "validation_failed",
		"query.status: isn't pending, accepted, revoked or expired")

	platformOnly := []invites.Grant{{RoleID: creator.ID, RoleName: rbac.ProjectCreatorRole}}
	if got := f.find(t, admin, pending.ID).Grants; len(got) != 2 {
		t.Errorf("an admin sees the grants %+v, want both", got)
	}
	other := f.w.User(t, f.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite).Name)
	if got := f.find(t, other, pending.ID).Grants; !slices.Equal(got, platformOnly) {
		t.Errorf("a user who doesn't see the project sees the grants %+v, want %+v", got, platformOnly)
	}
	resent, _ := f.resend(t, other, pending.ID)
	if !slices.Equal(resent.Grants, platformOnly) {
		t.Errorf("a user who doesn't see the project resent the grants %+v, want %+v", resent.Grants, platformOnly)
	}
	f.w.Bind(t, p, other, rbac.ViewerRole)
	if got := f.find(t, other, pending.ID).Grants; len(got) != 2 {
		t.Errorf("a viewer of the project sees the grants %+v, want both", got)
	}
}

// Grants are sorted wherever they're shown: the platform ones first, and
// then by project name, project ID, since two projects may share a name,
// and role name.
func TestGrantsAreSorted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin, inviter := f.w.User(t, rbac.AdminRole), f.w.User(t, rbac.AdminRole)
	reader := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	p1, p2, p3 := f.w.Project(t, admin), f.w.Project(t, admin), f.w.Project(t, admin)
	rename := func(id, name string) {
		t.Helper()
		err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.UpdateProject(ctx, queries.UpdateProjectParams{Name: name, UpdatedAt: store.TimeToDB(time.Now()),
				UpdatedBy: admin.ID, ID: id})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// By name, p1 comes last, and p2 and p3 tie, which their IDs break.
	rename(p1, "Zeta")
	rename(p3, "Project 2")
	viewer, operator, maintainer := role(t, f.w, rbac.ViewerRole), role(t, f.w, rbac.OperatorRole),
		role(t, f.w, rbac.MaintainerRole)
	creator := role(t, f.w, rbac.ProjectCreatorRole)
	inv, tok := f.invite(t, inviter, "ada@example.com",
		invites.GrantSpec{ProjectID: p1, RoleID: viewer.ID}, invites.GrantSpec{ProjectID: p3, RoleID: viewer.ID},
		invites.GrantSpec{ProjectID: p2, RoleID: viewer.ID}, invites.GrantSpec{ProjectID: p3, RoleID: operator.ID},
		invites.GrantSpec{RoleID: creator.ID}, invites.GrantSpec{ProjectID: p3, RoleID: maintainer.ID},
		invites.GrantSpec{RoleID: reader.ID})
	want := []invites.Grant{
		{RoleID: reader.ID, RoleName: reader.Name},
		{RoleID: creator.ID, RoleName: rbac.ProjectCreatorRole},
		{ProjectID: p2, ProjectName: "Project 2", RoleID: viewer.ID, RoleName: rbac.ViewerRole},
		{ProjectID: p3, ProjectName: "Project 2", RoleID: maintainer.ID, RoleName: rbac.MaintainerRole},
		{ProjectID: p3, ProjectName: "Project 2", RoleID: operator.ID, RoleName: rbac.OperatorRole},
		{ProjectID: p3, ProjectName: "Project 2", RoleID: viewer.ID, RoleName: rbac.ViewerRole},
		{ProjectID: p1, ProjectName: "Zeta", RoleID: viewer.ID, RoleName: rbac.ViewerRole},
	}
	if !slices.Equal(inv.Grants, want) {
		t.Errorf("Create shows the grants %+v, want %+v", inv.Grants, want)
	}
	if got := f.find(t, admin, inv.ID).Grants; !slices.Equal(got, want) {
		t.Errorf("List shows the grants %+v, want %+v", got, want)
	}
	if got := f.preview(t, tok).Grants; !slices.Equal(got, want) {
		t.Errorf("Preview shows the grants %+v, want %+v", got, want)
	}
	var lines []string
	for line := range strings.SplitSeq(f.drain(t)[0].Text, "\n") {
		if strings.HasPrefix(line, "- ") {
			lines = append(lines, line)
		}
	}
	wantLines := []string{
		"- " + reader.Name + " on the platform",
		"- project-creator on the platform",
		"- viewer in the project Project 2",
		"- maintainer in the project Project 2",
		"- operator in the project Project 2",
		"- viewer in the project Project 2",
		"- viewer in the project Zeta",
	}
	if !slices.Equal(lines, wantLines) {
		t.Errorf("the email lists the roles:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(wantLines, "\n"))
	}
	resent, tok := f.resend(t, inviter, inv.ID)
	if !slices.Equal(resent.Grants, want) {
		t.Errorf("Resend shows the grants %+v, want %+v", resent.Grants, want)
	}
	// The inviter, who's in none of the projects, can now give only
	// project-creator.
	f.w.Revoke(t, inviter, rbac.AdminRole)
	f.w.Grant(t, inviter, rbac.ProjectCreatorRole)
	if acc := f.accept(t, tok); !slices.Equal(acc.Dropped, slices.Delete(slices.Clone(want), 1, 2)) {
		t.Errorf("the acceptance dropped the grants %+v, want all but project-creator", acc.Dropped)
	}
}

// On a master without email, an invite is refused, and so is a resend, which
// leaves the invite's token as it is; a pending one can still be accepted.
func TestInvitesWithoutEmail(t *testing.T) {
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	grant := invites.GrantSpec{RoleID: role(t, f.w, rbac.ProjectCreatorRole).ID}
	inv, tok := f.invite(t, admin, "ann@example.com", grant)
	renderer, err := mail.NewRenderer(frontendURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	f.s = invites.New(f.w.DB, f.w.RBAC, f.sessions, f.w.Audit, mailtest.NoEmail(f.w.DB, f.w.Keyring, f.w.Audit), renderer,
		slog.New(slog.DiscardHandler))
	invites.SetClock(f.s, f.clock.Now)

	as := testworld.As(t.Context(), admin)
	_, err = f.s.Create(as, "bob@example.com", []invites.GrantSpec{grant})
	checkCode(t, "an invite", err, apperr.Conflict, "email_not_configured")
	_, err = f.s.Resend(as, inv.ID)
	checkCode(t, "a resend", err, apperr.Conflict, "email_not_configured")
	// Who may not invite doesn't learn it.
	_, err = f.s.Create(testworld.As(t.Context(), f.w.User(t)), "bob@example.com", []invites.GrantSpec{grant})
	checkCode(t, "an invite without the permission", err, apperr.Forbidden, "permission_denied", "permission: users.invite")
	if list := f.list(t, admin, ""); len(list) != 1 {
		t.Errorf("%d invites, want only the first", len(list))
	}
	f.accept(t, tok)
}
