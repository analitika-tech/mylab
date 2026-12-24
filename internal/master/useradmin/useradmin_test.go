package useradmin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/invites"
	"github.com/analitika-tech/myLab/internal/master/mail"
	"github.com/analitika-tech/myLab/internal/master/mail/mailtest"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/useradmin"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/internal/platform/totp"
)

// frontendURL is where the test emails link to.
const frontendURL = "https://lab.example.com"

// linkPattern matches the line of a sign-in link's email that holds the
// link, and the token in its fragment.
var linkPattern = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(frontendURL) + `/sign-in#token=(mll_[a-z2-7]{52})$`)

// fixture is a Service of user administration in a world of its own, with
// the sessions, sign-in links and invites of that world.
type fixture struct {
	t        *testing.T
	w        *testworld.World
	s        *useradmin.Service
	sessions *auth.Service
	links    *auth.SignInLinks
	invites  *invites.Service
	sender   *mailtest.Sender
	// sent counts the emails that link had sent.
	sent int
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
	admin := useradmin.New(w.DB, w.RBAC, sessions, pats.New(w.DB, w.RBAC, w.Audit, nil, nil, log), w.Audit)
	admin.SetMFA(auth.NewMFA(sessions, w.Keyring, outbox, renderer))
	return &fixture{
		t:        t,
		w:        w,
		s:        admin,
		sessions: sessions,
		links:    auth.NewSignInLinks(sessions, outbox, renderer),
		invites:  invites.New(w.DB, w.RBAC, sessions, w.Audit, outbox, renderer, log),
		sender:   sender,
	}
}

// as returns the context of a request by the user.
func (f *fixture) as(u users.User) context.Context {
	return testworld.As(f.t.Context(), u)
}

// signIn returns the token and the ID of a new session of the user.
func (f *fixture) signIn(u users.User) (tok, id string) {
	f.t.Helper()
	err := f.w.DB.WriteTx(f.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, s, err := f.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok, id = string(v.Reveal()), s.ID
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return tok, id
}

// signedIn reports whether the session token authenticates requests.
func (f *fixture) signedIn(tok string) bool {
	f.t.Helper()
	_, err := f.sessions.Authenticate(f.t.Context(), secret.New([]byte(tok)))
	if err != nil && !apperr.Is(err, apperr.Unauthenticated) {
		f.t.Fatal(err)
	}
	return err == nil
}

// link requests a sign-in link for the user, and returns the token of the
// email that it sends.
func (f *fixture) link(u users.User) string {
	f.t.Helper()
	if err := f.links.Request(testworld.Anonymous(f.t.Context()), u.Email); err != nil {
		f.t.Fatal(err)
	}
	f.sent++
	m := f.sender.Wait(f.t, f.sent)[f.sent-1]
	match := linkPattern.FindStringSubmatch(m.Text)
	if m.Kind != mail.KindSignInLink || m.To != u.Email || match == nil {
		f.t.Fatalf("the email is %+v, want a sign-in link to %s", m, u.Email)
	}
	return match[1]
}

// redeem redeems the sign-in link's token, and returns the ID of the
// session that it creates, or "" when it doesn't sign the user in.
func (f *fixture) redeem(tok string) string {
	f.t.Helper()
	in, err := f.links.Redeem(testworld.Anonymous(f.t.Context()), secret.New([]byte(tok)))
	if apperr.Is(err, apperr.Unauthenticated) {
		return ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return in.Session.ID
}

// linkExists reports whether the sign-in link with the token is stored.
func (f *fixture) linkExists(tok string) bool {
	f.t.Helper()
	_, err := f.w.DB.Read().GetSignInTokenByHash(f.t.Context(), token.Hash([]byte(tok)))
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return true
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

// roleIDs returns the IDs of the roles called names, in order.
func roleIDs(t *testing.T, w *testworld.World, names ...string) []string {
	t.Helper()
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = role(t, w, name).ID
	}
	return out
}

// roles returns the roles called names, in order, as a user holds them.
func roles(t *testing.T, w *testworld.World, names ...string) []useradmin.Role {
	t.Helper()
	out := make([]useradmin.Role, len(names))
	for i, name := range names {
		out[i] = useradmin.Role{ID: role(t, w, name).ID, Name: name}
	}
	return out
}

// current returns the user as stored now.
func current(t *testing.T, w *testworld.World, u users.User) users.User {
	t.Helper()
	u, err := w.Users.Get(t.Context(), w.DB.Read(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// shown returns the user, as stored now, as the Service shows them: without
// the password hash, the lockout, who created them and when they were
// removed.
func shown(t *testing.T, w *testworld.World, u users.User) users.User {
	t.Helper()
	u = current(t, w, u)
	return users.User{ID: u.ID, Email: u.Email, DisplayName: u.DisplayName, Status: u.Status,
		PasswordChangedAt: u.PasswordChangedAt, LastSignInAt: u.LastSignInAt, CreatedAt: u.CreatedAt}
}

// held returns the names of the platform roles that the user holds, each
// with the ID of who granted it, sorted.
func held(t *testing.T, w *testworld.World, u users.User) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+w.DB.Path()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `
		SELECT r.name, coalesce(b.granted_by, '')
		FROM platform_role_bindings b JOIN roles r ON r.id = b.role_id
		WHERE b.user_id = ?
		ORDER BY r.name`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var name, by string
		if err := rows.Scan(&name, &by); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(name+" "+by))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// bindings returns the user's project role bindings, each "project role",
// in IDs, sorted.
func bindings(t *testing.T, w *testworld.World, u users.User) []string {
	t.Helper()
	rows, err := w.DB.Read().ListUserProjectBindings(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, b := range rows {
		out = append(out, b.ProjectID+" "+b.RoleID)
	}
	slices.Sort(out)
	return out
}

// events returns the events about the user, oldest first, each as line
// writes it: those of user administration, user.* and role_binding.*, and
// the session.revoked events of the user's sessions.
func events(t *testing.T, w *testworld.World, u users.User) []string {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{}, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range slices.Backward(entries) {
		var details map[string]any
		if err := json.Unmarshal(e.Details, &details); err != nil {
			t.Fatalf("the details %s: %v", e.Details, err)
		}
		switch {
		case e.Action == audit.SessionRevoked && details["user_id"] == u.ID,
			(strings.HasPrefix(string(e.Action), "user.") || strings.HasPrefix(string(e.Action), "role_binding.")) &&
				e.TargetType == useradmin.TargetType && e.TargetID == u.ID:
			if e.Outcome != audit.Success {
				t.Errorf("the event %s has the outcome %s", e.Action, e.Outcome)
			}
			out = append(out, line(e.Action, e.Actor.ID, e.ProjectID, e.TargetType+":"+e.TargetID, details))
		}
	}
	return out
}

// line returns an event as a line: its action, its actor's ID, its project's
// ID, its target, and its details, as canonical JSON.
func line(action audit.Action, actorID, projectID, target string, details map[string]any) string {
	b, err := json.Marshal(details)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%s by %s in %q on %s %s", action, actorID, projectID, target, b)
}

// userEvent returns the line of the action of the actor about the user.
func userEvent(action audit.Action, actor, u users.User, details map[string]any) string {
	return line(action, actor.ID, "", "user:"+u.ID, details)
}

// bindingEvent returns the line of the grant or revoke, by the actor, of
// the role to the user: on the platform when projectID is "".
func bindingEvent(action audit.Action, actor, u users.User, projectID string, r rbac.Role) string {
	details := map[string]any{"scope": "platform", "user_id": u.ID, "role_id": r.ID}
	if projectID != "" {
		details["scope"], details["project_id"] = "project", projectID
	}
	return line(action, actor.ID, projectID, "user:"+u.ID, details)
}

// sessionEvent returns the line of the revocation, by the actor, of the
// user's session with the ID, for the reason.
func sessionEvent(actor, u users.User, id string, reason auth.Reason) string {
	return line(audit.SessionRevoked, actor.ID, "", "session:"+id, map[string]any{"user_id": u.ID, "reason": reason})
}

// checkEvents fails the test unless the events about the user are the
// wanted ones, oldest first.
func checkEvents(t *testing.T, w *testworld.World, u users.User, want ...string) {
	t.Helper()
	if got := events(t, w, u); !slices.Equal(got, append([]string{}, want...)) {
		t.Errorf("the events about %s are, oldest first:\n%s\nwant:\n%s", u.Email,
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// managerRole creates a custom platform role that holds users.read and
// users.manage, and nothing else, and returns it.
func managerRole(t *testing.T, w *testworld.World) rbac.Role {
	t.Helper()
	return w.Role(t, rbac.ScopePlatform, rbac.UsersRead, rbac.UsersManage)
}

// The list holds every user, removed ones included, in the order of their
// IDs, each with what user administration shows of them and their platform
// roles, sorted by name. It filters by status and by a prefix of the email
// address.
func TestList(t *testing.T) {
	f := newFixture(t)
	w := f.w
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	admin := w.User(t, rbac.AdminRole, rbac.ProjectCreatorRole, reader.Name)
	creator := w.User(t, rbac.ProjectCreatorRole)
	disabled, removed := w.User(t, reader.Name), w.User(t)
	w.SetStatus(t, disabled, users.Disabled)
	w.SetStatus(t, removed, users.Removed)
	// The admin has a password, and signed in.
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if err := w.Users.SetPassword(ctx, q, admin.ID, secret.New([]byte("$argon2id$hash"))); err != nil {
			return err
		}
		_, err := w.Users.RecordSignIn(ctx, q, admin.ID, time.Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	asCreator := f.as(creator)
	asAdmin := f.as(admin)

	want := map[string]useradmin.User{
		admin.ID: {User: shown(t, w, admin),
			PlatformRoles: roles(t, w, rbac.AdminRole, reader.Name, rbac.ProjectCreatorRole)},
		creator.ID:  {User: shown(t, w, creator), PlatformRoles: roles(t, w, rbac.ProjectCreatorRole)},
		disabled.ID: {User: shown(t, w, disabled), PlatformRoles: roles(t, w, reader.Name)},
		removed.ID:  {User: shown(t, w, removed), PlatformRoles: roles(t, w)},
	}
	if !want[admin.ID].HasPassword() || want[admin.ID].LastSignInAt.IsZero() {
		t.Fatalf("the admin is %+v, want a password and a sign-in", want[admin.ID])
	}
	list := func(what string, filter useradmin.Filter, after string, limit int, wanted ...users.User) {
		t.Helper()
		got, err := f.s.List(asAdmin, filter, after, limit)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		wantList := []useradmin.User{}
		for _, u := range wanted {
			wantList = append(wantList, want[u.ID])
		}
		if !reflect.DeepEqual(got, wantList) {
			t.Errorf("%s: the list is\n%+v\nwant\n%+v", what, got, wantList)
		}
	}

	list("every user", useradmin.Filter{}, "", 100, admin, creator, disabled, removed)
	list("a page", useradmin.Filter{}, admin.ID, 2, creator, disabled)
	list("the last page", useradmin.Filter{}, disabled.ID, 2, removed)
	list("the active users", useradmin.Filter{Status: users.Active}, "", 100, admin, creator)
	list("the disabled users", useradmin.Filter{Status: users.Disabled}, "", 100, disabled)
	list("the removed users", useradmin.Filter{Status: users.Removed}, "", 100, removed)
	list("an email prefix", useradmin.Filter{Email: " USER2@MyLab "}, "", 100, creator)
	list("a prefix of every address", useradmin.Filter{Email: "user"}, "", 100, admin, creator, disabled, removed)
	list("an email prefix and a status", useradmin.Filter{Email: "user", Status: users.Disabled}, "", 100, disabled)
	list("a prefix that's no address's", useradmin.Filter{Email: "ser"}, "", 100)

	checkCode(t, "listing the users of a status that isn't one",
		func() error { _, err := f.s.List(asAdmin, useradmin.Filter{Status: "gone"}, "", 100); return err }(),
		apperr.Validation, "validation_failed", "query.status: isn't active, disabled or removed")
	checkCode(t, "listing the users without users.read",
		func() error { _, err := f.s.List(asCreator, useradmin.Filter{}, "", 100); return err }(),
		apperr.Forbidden, "permission_denied", "permission: users.read")
}

// A user comes with the projects in which they hold roles, with those
// roles, sorted by name: only the projects that the caller sees. Removed
// users are shown too.
func TestGet(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin := w.User(t, rbac.AdminRole)
	reader := w.User(t, w.Role(t, rbac.ScopePlatform, rbac.UsersRead).Name)
	u, removed := w.User(t, rbac.ProjectCreatorRole), w.User(t)
	p1, p2, p3 := w.Project(t, u), w.Project(t, admin), w.Project(t, admin)
	w.Bind(t, p1, u, rbac.ViewerRole, rbac.MaintainerRole)
	w.Bind(t, p3, u, rbac.OperatorRole)
	w.Bind(t, p1, reader, rbac.ViewerRole)
	w.Bind(t, p2, reader, rbac.ViewerRole)
	w.SetStatus(t, removed, users.Removed)
	// p1 sorts after p3 by name, unlike by ID.
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.UpdateProject(ctx, queries.UpdateProjectParams{ID: p1, Name: "Zeta", UpdatedBy: u.ID,
			UpdatedAt: store.TimeToDB(time.Now())})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	get := func(what string, as, u users.User, want useradmin.User) {
		t.Helper()
		got, err := f.s.Get(f.as(as), u.ID)
		if err != nil {
			t.Errorf("%s: %v", what, err)
		} else if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n%+v\nwant\n%+v", what, got, want)
		}
	}
	inP1 := useradmin.Project{ID: p1, Name: "Zeta", Roles: roles(t, w, rbac.MaintainerRole, rbac.OwnerRole, rbac.ViewerRole)}
	inP3 := useradmin.Project{ID: p3, Name: "Project 3", Roles: roles(t, w, rbac.OperatorRole)}

	get("an admin getting a user", admin, u, useradmin.User{User: shown(t, w, u),
		PlatformRoles: roles(t, w, rbac.ProjectCreatorRole), Projects: []useradmin.Project{inP3, inP1}})
	get("a reader getting a user", reader, u, useradmin.User{User: shown(t, w, u),
		PlatformRoles: roles(t, w, rbac.ProjectCreatorRole), Projects: []useradmin.Project{inP1}})
	get("a reader getting the admin", reader, admin, useradmin.User{User: shown(t, w, admin),
		PlatformRoles: roles(t, w, rbac.AdminRole),
		Projects:      []useradmin.Project{{ID: p2, Name: "Project 2", Roles: roles(t, w, rbac.OwnerRole)}}})
	get("getting a removed user", reader, removed, useradmin.User{User: shown(t, w, removed),
		PlatformRoles: roles(t, w), Projects: []useradmin.Project{}})
	if current(t, w, removed).Status != users.Removed {
		t.Error("the removed user isn't removed")
	}

	_, err = f.s.Get(f.as(reader), ids.New())
	checkCode(t, "getting a user who doesn't exist", err, apperr.NotFound, "user_not_found")
	_, err = f.s.Get(f.as(u), admin.ID)
	checkCode(t, "getting a user without users.read", err, apperr.Forbidden, "permission_denied",
		"permission: users.read")
}

// The projects that share a name are sorted by ID, however many there are:
// sorting more than 12 by name alone would mix them up.
func TestGetProjectsOfOneName(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, u := w.User(t, rbac.AdminRole), w.User(t, rbac.ProjectCreatorRole)
	var labs, ops []useradmin.Project
	for i := range 16 {
		p := useradmin.Project{ID: w.Project(t, u), Name: "Lab", Roles: roles(t, w, rbac.OwnerRole)}
		if i%2 == 0 {
			labs = append(labs, p)
		} else {
			p.Name = "Ops"
			ops = append(ops, p)
		}
	}
	want := slices.Concat(labs, ops)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for _, p := range want {
			_, err := q.UpdateProject(ctx, queries.UpdateProjectParams{ID: p.ID, Name: p.Name, UpdatedBy: u.ID,
				UpdatedAt: store.TimeToDB(time.Now())})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Get(f.as(admin), u.ID)
	if err != nil || !reflect.DeepEqual(got.Projects, want) {
		t.Errorf("the projects are %+v, %v; want %+v", got.Projects, err, want)
	}
}

// Update changes the display name and the status, and records what
// changed: nothing, when nothing does.
func TestUpdate(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, u, gone := w.User(t, rbac.AdminRole), w.User(t, rbac.ProjectCreatorRole), w.User(t)
	w.SetStatus(t, gone, users.Removed)
	asAdmin := f.as(admin)
	update := func(what string, upd useradmin.Update, name string, status users.Status) {
		t.Helper()
		got, err := f.s.Update(asAdmin, u.ID, upd)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		want := useradmin.User{User: shown(t, w, u), PlatformRoles: roles(t, w, rbac.ProjectCreatorRole),
			Projects: []useradmin.Project{}}
		if !reflect.DeepEqual(got, want) || got.DisplayName != name || got.Status != status {
			t.Errorf("%s: the user is %+v, want %+v, called %q, %s", what, got, want, name, status)
		}
	}
	updateErr := func(id string, upd useradmin.Update) error {
		_, err := f.s.Update(asAdmin, id, upd)
		return err
	}

	update("renaming the user", useradmin.Update{DisplayName: new("  Ada Lovelace ")}, "Ada Lovelace", users.Active)
	update("renaming the user to their name", useradmin.Update{DisplayName: new("Ada Lovelace")}, "Ada Lovelace",
		users.Active)
	update("changing nothing", useradmin.Update{}, "Ada Lovelace", users.Active)
	update("enabling an active user", useradmin.Update{Status: new(users.Active)}, "Ada Lovelace", users.Active)
	update("disabling and renaming the user", useradmin.Update{Status: new(users.Disabled), DisplayName: new("Ada")},
		"Ada", users.Disabled)
	update("disabling a disabled user", useradmin.Update{Status: new(users.Disabled)}, "Ada", users.Disabled)
	update("enabling and renaming the user", useradmin.Update{Status: new(users.Active), DisplayName: new("Lovelace")},
		"Lovelace", users.Active)

	checkCode(t, "an invalid status and display name", updateErr(u.ID,
		useradmin.Update{Status: new(users.Removed), DisplayName: new(" ")}), apperr.Validation, "validation_failed",
		"body.status: isn't active or disabled", "body.display_name: is empty")
	checkCode(t, "an invalid status", updateErr(u.ID, useradmin.Update{Status: new(users.Status("gone"))}),
		apperr.Validation, "validation_failed", "body.status: isn't active or disabled")
	checkCode(t, "an invalid display name", updateErr(ids.New(), useradmin.Update{DisplayName: new("")}),
		apperr.Validation, "validation_failed", "body.display_name: is empty")
	checkCode(t, "updating a user who doesn't exist", updateErr(ids.New(), useradmin.Update{}), apperr.NotFound,
		"user_not_found")
	checkCode(t, "updating a removed user", updateErr(gone.ID, useradmin.Update{}), apperr.Conflict, "user_removed")
	checkCode(t, "renaming a removed user", updateErr(gone.ID, useradmin.Update{DisplayName: new("Gone")}),
		apperr.Conflict, "user_removed")
	_, err := f.s.Update(f.as(u), admin.ID, useradmin.Update{DisplayName: new("Mallory")})
	checkCode(t, "updating a user without users.manage", err, apperr.Forbidden, "permission_denied",
		"permission: users.manage")
	if got := current(t, w, u); got.DisplayName != "Lovelace" || got.Status != users.Active {
		t.Errorf("the user is %+v after the failed updates", got)
	}

	checkEvents(t, w, u,
		userEvent(audit.UserUpdated, admin, u, map[string]any{"fields": []string{"display_name"}}),
		userEvent(audit.UserUpdated, admin, u, map[string]any{"fields": []string{"display_name"}}),
		userEvent(audit.UserDisabled, admin, u, map[string]any{"sessions_revoked": 0}),
		userEvent(audit.UserUpdated, admin, u, map[string]any{"fields": []string{"display_name", "status"}}),
	)
	checkEvents(t, w, gone)
}

// Disabling a user revokes their sessions and supersedes their sign-in
// links: their next request is a 401, and their links don't work, not even
// once they're enabled again.
func TestDisable(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, u := w.User(t, rbac.AdminRole), w.User(t)
	asAdmin, asU := f.as(admin), f.as(u)
	tok1, s1 := f.signIn(u)
	tok2, s2 := f.signIn(u)
	adminTok, _ := f.signIn(admin)
	link := f.link(u)
	// The user's permissions are cached.
	if _, err := w.RBAC.Caller(asU); err != nil {
		t.Fatal(err)
	}

	before := time.Now().Truncate(time.Millisecond)
	if _, err := f.s.Update(asAdmin, u.ID, useradmin.Update{Status: new(users.Disabled)}); err != nil {
		t.Fatalf("disabling the user: %v", err)
	}
	after := time.Now()
	if f.signedIn(tok1) || f.signedIn(tok2) {
		t.Error("the disabled user's sessions still authenticate")
	}
	if !f.signedIn(adminTok) {
		t.Error("the admin's session no longer authenticates")
	}
	// The link is superseded as the user is disabled.
	stored, err := w.DB.Read().GetSignInTokenByHash(t.Context(), token.Hash([]byte(link)))
	if err != nil {
		t.Fatal(err)
	}
	if at := store.NullTimeFromDB(stored.SupersededAt); at.Before(before) || at.After(after) {
		t.Errorf("the link is superseded at %v, want between %v and %v", at, before, after)
	}
	_, err = w.RBAC.Caller(asU)
	checkCode(t, "the disabled user's next request", err, apperr.Unauthenticated, "unauthenticated")

	// Enabled again, the user can sign in anew, but neither their old
	// sessions nor their old link work.
	if _, err := f.s.Update(asAdmin, u.ID, useradmin.Update{Status: new(users.Active)}); err != nil {
		t.Fatalf("enabling the user: %v", err)
	}
	if _, err := w.RBAC.Caller(asU); err != nil {
		t.Errorf("the enabled user's next request: %v", err)
	}
	if f.signedIn(tok1) || f.signedIn(tok2) {
		t.Error("the enabled user's old sessions authenticate")
	}
	if f.redeem(link) != "" {
		t.Error("the link from before the user was disabled signs them in")
	}
	if f.redeem(f.link(u)) == "" {
		t.Error("a new link doesn't sign the enabled user in")
	}

	checkEvents(t, w, u,
		sessionEvent(admin, u, s1, auth.ReasonUserDisabled),
		sessionEvent(admin, u, s2, auth.ReasonUserDisabled),
		userEvent(audit.UserDisabled, admin, u, map[string]any{"sessions_revoked": 2}),
		userEvent(audit.UserUpdated, admin, u, map[string]any{"fields": []string{"status"}}),
	)
}

// The last active admin can't be disabled, removed or demoted: with one
// admin, each is a 409 last_admin, and with two each works. Disabled admins
// don't count, and may go. Admins may demote themselves, while there's
// another, but neither disable nor remove themselves.
func TestLastAdmin(t *testing.T) {
	f := newFixture(t)
	w := f.w
	a := w.User(t, rbac.AdminRole)
	asA := f.as(a)
	setStatus := func(ctx context.Context, u users.User, status users.Status) error {
		_, err := f.s.Update(ctx, u.ID, useradmin.Update{Status: new(status)})
		return err
	}
	set := func(ctx context.Context, u users.User, names ...string) error {
		_, err := f.s.SetPlatformRoles(ctx, u.ID, roleIDs(t, w, names...))
		return err
	}
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	// last_admin comes before cannot_modify_self.
	checkCode(t, "the only admin disabling themselves", setStatus(asA, a, users.Disabled), apperr.Conflict,
		"last_admin")
	checkCode(t, "the only admin removing themselves", f.s.Remove(asA, a.ID), apperr.Conflict, "last_admin")
	checkCode(t, "the only admin giving up their roles", set(asA, a), apperr.Conflict, "last_admin")
	checkCode(t, "the only admin swapping admin for project-creator", set(asA, a, rbac.ProjectCreatorRole),
		apperr.Conflict, "last_admin")
	must("the only admin adding a role", set(asA, a, rbac.AdminRole, rbac.ProjectCreatorRole))

	// Disabled admins don't count, and may be demoted or removed.
	b, c := w.User(t, rbac.AdminRole), w.User(t, rbac.AdminRole)
	w.SetStatus(t, b, users.Disabled)
	w.SetStatus(t, c, users.Disabled)
	checkCode(t, "the only active admin giving up admin", set(asA, a, rbac.ProjectCreatorRole), apperr.Conflict,
		"last_admin")
	must("demoting a disabled admin", set(asA, b))
	must("removing a disabled admin", f.s.Remove(asA, c.ID))

	// With a second active admin, each works.
	d := w.User(t, rbac.AdminRole)
	asD := f.as(d)
	must("disabling an admin", setStatus(asD, a, users.Disabled))
	must("enabling an admin", setStatus(asD, a, users.Active))
	must("demoting an admin", set(asD, a, rbac.ProjectCreatorRole))
	must("promoting a user", set(asD, a, rbac.AdminRole))
	must("removing an admin", f.s.Remove(asD, a.ID))
	checkCode(t, "the last admin demoting themselves", set(asD, d), apperr.Conflict, "last_admin")

	// With another active admin, admins may demote themselves, but neither
	// disable nor remove themselves.
	e := w.User(t, rbac.AdminRole)
	checkCode(t, "an admin disabling themselves", setStatus(asD, d, users.Disabled), apperr.Conflict,
		"cannot_modify_self")
	checkCode(t, "an admin removing themselves", f.s.Remove(asD, d.ID), apperr.Conflict, "cannot_modify_self")
	must("an admin demoting themselves", set(asD, d, rbac.ProjectCreatorRole))
	// From their next request, they're no admin.
	checkCode(t, "the former admin disabling the admin", setStatus(asD, e, users.Disabled), apperr.Forbidden,
		"permission_denied", "permission: users.manage")

	for _, s := range []struct {
		u      users.User
		status users.Status
		held   []string
	}{
		{a, users.Removed, []string{}},
		{b, users.Disabled, []string{}},
		{c, users.Removed, []string{}},
		{d, users.Active, []string{rbac.ProjectCreatorRole + " " + d.ID}},
		{e, users.Active, []string{rbac.AdminRole}},
	} {
		if got := current(t, w, s.u).Status; got != s.status {
			t.Errorf("%s is %s, want %s", s.u.Email, got, s.status)
		}
		if got := held(t, w, s.u); !slices.Equal(got, s.held) {
			t.Errorf("%s holds %q, want %q", s.u.Email, got, s.held)
		}
	}
	if n, err := w.RBAC.ActiveAdmins(t.Context(), w.DB.Read()); err != nil || n != 1 {
		t.Errorf("%d active admins, %v; want 1", n, err)
	}
}

// A holder of users.manage who isn't an admin can't change an admin, nor
// anyone who holds a platform permission that they lack: each change is a
// 403 escalation_denied, which names the roles at fault, sorted, and
// changes nothing. They can change everyone else, and grant the roles whose
// permissions they hold.
func TestEscalation(t *testing.T) {
	f := newFixture(t)
	w := f.w
	manage := managerRole(t, w)
	admin, manager, creator, u := w.User(t, rbac.AdminRole), w.User(t, manage.Name),
		w.User(t, rbac.ProjectCreatorRole), w.User(t)
	asManager := f.as(manager)
	adminTok, _ := f.signIn(admin)
	setStatus := func(u users.User, status users.Status) error {
		_, err := f.s.Update(asManager, u.ID, useradmin.Update{Status: new(status)})
		return err
	}
	rename := func(u users.User) error {
		_, err := f.s.Update(asManager, u.ID, useradmin.Update{DisplayName: new("Mallory")})
		return err
	}
	set := func(u users.User, names ...string) error {
		_, err := f.s.SetPlatformRoles(asManager, u.ID, roleIDs(t, w, names...))
		return err
	}

	for _, c := range []struct {
		what string
		err  error
	}{
		{"renaming", rename(admin)},
		{"disabling", setStatus(admin, users.Disabled)},
		{"removing", f.s.Remove(asManager, admin.ID)},
		{"keeping the roles of", set(admin, rbac.AdminRole)},
		{"revoking the sessions of", f.s.RevokeSessions(asManager, admin.ID)},
	} {
		checkCode(t, "the manager "+c.what+" an admin", c.err, apperr.Forbidden, "escalation_denied", "role: admin")
	}
	disabledAdmin := w.User(t, rbac.AdminRole)
	w.SetStatus(t, disabledAdmin, users.Disabled)
	checkCode(t, "the manager enabling an admin", setStatus(disabledAdmin, users.Active), apperr.Forbidden,
		"escalation_denied", "role: admin")
	// The manager lacks projects.create, which project-creator holds.
	checkCode(t, "the manager disabling a project creator", setStatus(creator, users.Disabled), apperr.Forbidden,
		"escalation_denied", "role: project-creator")
	err := set(creator, rbac.ProjectCreatorRole, rbac.AdminRole)
	checkCode(t, "the manager making a project creator an admin", err, apperr.Forbidden, "escalation_denied",
		"role: admin", "role: project-creator")
	// The message names them too, for people.
	const message = "changing a user requires every permission of their platform roles, and of those that the " +
		"change grants, and the caller lacks some of those of admin, project-creator"
	if e, ok := errors.AsType[*apperr.Error](err); ok && e.Message != message {
		t.Errorf("the message is %q, want %q", e.Message, message)
	}
	checkCode(t, "the manager granting admin", set(u, rbac.AdminRole), apperr.Forbidden, "escalation_denied",
		"role: admin")
	checkCode(t, "the manager granting themselves project-creator", set(manager, manage.Name, rbac.ProjectCreatorRole),
		apperr.Forbidden, "escalation_denied", "role: project-creator")

	// Nothing changed.
	for _, c := range []struct {
		u      users.User
		status users.Status
		held   []string
	}{
		{admin, users.Active, []string{rbac.AdminRole}},
		{disabledAdmin, users.Disabled, []string{rbac.AdminRole}},
		{creator, users.Active, []string{rbac.ProjectCreatorRole}},
		{manager, users.Active, []string{manage.Name}},
		{u, users.Active, []string{}},
	} {
		got := current(t, w, c.u)
		if got.Status != c.status || got.DisplayName == "Mallory" {
			t.Errorf("%s is %s, called %q", got.Email, got.Status, got.DisplayName)
		}
		if h := held(t, w, c.u); !slices.Equal(h, c.held) {
			t.Errorf("%s holds %q, want %q", c.u.Email, h, c.held)
		}
	}
	if !f.signedIn(adminTok) {
		t.Error("the admin's session no longer authenticates")
	}

	// The manager may change everyone else, and grant their own role.
	for _, c := range []struct {
		what string
		err  error
	}{
		{"granting their role", set(u, manage.Name)},
		{"renaming a user", rename(u)},
		{"disabling a user", setStatus(u, users.Disabled)},
		{"enabling a user", setStatus(u, users.Active)},
		{"revoking a user's sessions", f.s.RevokeSessions(asManager, u.ID)},
		{"removing a user", f.s.Remove(asManager, u.ID)},
	} {
		if c.err != nil {
			t.Errorf("the manager %s: %v", c.what, c.err)
		}
	}
	checkEvents(t, w, u,
		bindingEvent(audit.RoleBindingGranted, manager, u, "", manage),
		userEvent(audit.UserUpdated, manager, u, map[string]any{"fields": []string{"display_name"}}),
		userEvent(audit.UserDisabled, manager, u, map[string]any{"sessions_revoked": 0}),
		userEvent(audit.UserUpdated, manager, u, map[string]any{"fields": []string{"status"}}),
		bindingEvent(audit.RoleBindingRevoked, manager, u, "", manage),
		userEvent(audit.UserRemoved, manager, u, map[string]any{"sessions_revoked": 0}),
	)
	for _, other := range []users.User{admin, disabledAdmin, creator, manager} {
		checkEvents(t, w, other)
	}
}

// Removing a user, in one transaction, sets their status to removed, and
// records when; revokes their platform and project roles, their sessions,
// and their sign-in links that aren't used, but no one else's. The removed
// user still names the projects that they created, and their email address
// is free for a new invite.
func TestRemove(t *testing.T) {
	f := newFixture(t)
	w := f.w
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	admin, owner := w.User(t, rbac.AdminRole), w.User(t)
	u := w.User(t, rbac.ProjectCreatorRole, reader.Name)
	created, p := w.Project(t, u), w.Project(t, owner)
	w.Bind(t, created, owner, rbac.OwnerRole)
	w.Bind(t, p, u, rbac.ViewerRole, rbac.OperatorRole)
	asAdmin, asU := f.as(admin), f.as(u)
	tok, s1 := f.signIn(u)
	used := f.link(u)
	s2 := f.redeem(used)
	if s2 == "" {
		t.Fatal("the link doesn't sign the user in")
	}
	superseded, pending, others := f.link(u), f.link(u), f.link(owner)
	// The user's permissions are cached.
	if _, err := w.RBAC.Caller(asU); err != nil {
		t.Fatal(err)
	}
	// While the user is there, their address isn't free.
	grants := []invites.GrantSpec{{ProjectID: p, RoleID: role(t, w, rbac.ViewerRole).ID}}
	_, err := f.invites.Create(asAdmin, u.Email, grants)
	checkCode(t, "inviting the user's address", err, apperr.Conflict, "user_exists")

	if err := f.s.Remove(asAdmin, u.ID); err != nil {
		t.Fatalf("removing the user: %v", err)
	}
	if got := current(t, w, u); got.Status != users.Removed || got.RemovedAt.IsZero() {
		t.Errorf("the user is %s, removed at %v", got.Status, got.RemovedAt)
	}
	if h, b := held(t, w, u), bindings(t, w, u); len(h) != 0 || len(b) != 0 {
		t.Errorf("the removed user holds the platform roles %q and the project roles %q", h, b)
	}
	if f.signedIn(tok) {
		t.Error("the removed user's session authenticates")
	}
	if f.linkExists(superseded) || f.linkExists(pending) || !f.linkExists(used) || !f.linkExists(others) {
		t.Errorf("the superseded link exists: %t, the pending one: %t, the used one: %t, another user's: %t; "+
			"want only the last two", f.linkExists(superseded), f.linkExists(pending), f.linkExists(used),
			f.linkExists(others))
	}
	_, err = w.RBAC.Caller(asU)
	checkCode(t, "the removed user's next request", err, apperr.Unauthenticated, "unauthenticated")

	// The project that the user created still names them, and they're
	// still there.
	project, err := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit).Get(asAdmin, created)
	if err != nil || project.CreatedBy != u.ID {
		t.Fatalf("the project %+v, %v, want it created by %s", project, err, u.ID)
	}
	got, err := f.s.Get(asAdmin, project.CreatedBy)
	want := useradmin.User{User: shown(t, w, u), PlatformRoles: roles(t, w), Projects: []useradmin.Project{}}
	if err != nil || !reflect.DeepEqual(got, want) || got.Status != users.Removed {
		t.Errorf("the project's creator is %+v, %v, want %+v, removed", got, err, want)
	}

	// The address is free.
	if _, err := f.invites.Create(asAdmin, u.Email, grants); err != nil {
		t.Errorf("inviting the removed user's address: %v", err)
	}
	checkCode(t, "removing a removed user", f.s.Remove(asAdmin, u.ID), apperr.Conflict, "user_removed")
	checkCode(t, "removing a user who doesn't exist", f.s.Remove(asAdmin, ids.New()), apperr.NotFound,
		"user_not_found")
	checkCode(t, "removing a user without users.manage", f.s.Remove(f.as(owner), admin.ID), apperr.Forbidden,
		"permission_denied", "permission: users.manage")

	// The platform roles go by name, and the project roles in the order of
	// their projects and roles, by ID.
	type binding struct {
		projectID string
		role      rbac.Role
	}
	projectRoles := []binding{
		{created, role(t, w, rbac.OwnerRole)}, {p, role(t, w, rbac.ViewerRole)}, {p, role(t, w, rbac.OperatorRole)},
	}
	slices.SortFunc(projectRoles, func(a, b binding) int {
		return strings.Compare(a.projectID+" "+a.role.ID, b.projectID+" "+b.role.ID)
	})
	want2 := []string{
		bindingEvent(audit.RoleBindingRevoked, admin, u, "", reader),
		bindingEvent(audit.RoleBindingRevoked, admin, u, "", role(t, w, rbac.ProjectCreatorRole)),
	}
	for _, b := range projectRoles {
		want2 = append(want2, bindingEvent(audit.RoleBindingRevoked, admin, u, b.projectID, b.role))
	}
	want2 = append(want2,
		sessionEvent(admin, u, s1, auth.ReasonUserRemoved),
		sessionEvent(admin, u, s2, auth.ReasonUserRemoved),
		userEvent(audit.UserRemoved, admin, u, map[string]any{"sessions_revoked": 2}),
	)
	checkEvents(t, w, u, want2...)
}

// Removing the last owner of projects is a 409 last_owner, whose details
// name, each once and in the order of their IDs, those of the projects that
// the caller sees, and changes nothing. Disabled owners count; removed ones
// don't. Removing a removed user is user_removed first.
func TestLastOwner(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, manager := w.User(t, rbac.AdminRole), w.User(t, managerRole(t, w).Name)
	u, other, gone := w.User(t), w.User(t), w.User(t)
	p1, p2, p3 := w.Project(t, other), w.Project(t, u), w.Project(t, other)
	// u becomes an owner of p1 after creating p2, and holds a second role
	// in it.
	w.Bind(t, p1, u, rbac.OwnerRole, rbac.MaintainerRole)
	w.Unbind(t, p1, other, rbac.OwnerRole)
	w.Bind(t, p3, u, rbac.OwnerRole)
	w.Bind(t, p1, gone, rbac.OwnerRole)
	w.Bind(t, p2, other, rbac.ViewerRole)
	w.Bind(t, p2, manager, rbac.ViewerRole)
	// Only a change of status behind Remove's back leaves a removed user
	// with roles: gone stays the only owner of the project that they
	// create.
	w.Project(t, gone)
	w.SetStatus(t, gone, users.Removed)
	asAdmin := f.as(admin)

	checkCode(t, "removing a removed user", f.s.Remove(asAdmin, gone.ID), apperr.Conflict, "user_removed")
	checkCode(t, "an admin removing the last owner", f.s.Remove(asAdmin, u.ID), apperr.Conflict, "last_owner",
		"project: "+p1, "project: "+p2)
	checkCode(t, "a manager who sees one of the projects removing their last owner", f.s.Remove(f.as(manager), u.ID),
		apperr.Conflict, "last_owner", "project: "+p2)
	w.Bind(t, p1, other, rbac.OwnerRole)
	w.SetStatus(t, other, users.Disabled)
	checkCode(t, "removing the last owner of a project", f.s.Remove(asAdmin, u.ID), apperr.Conflict, "last_owner",
		"project: "+p2)
	if got, b := current(t, w, u).Status, bindings(t, w, u); got != users.Active || len(b) != 4 {
		t.Errorf("the last owner is %s, with the bindings %q", got, b)
	}
	checkEvents(t, w, u)

	w.Bind(t, p2, other, rbac.OwnerRole)
	if err := f.s.Remove(asAdmin, u.ID); err != nil {
		t.Errorf("removing an owner who isn't the last: %v", err)
	}
}

// Setting a user's platform roles grants the missing ones and revokes the
// others, recording each, and applies from the user's next request.
func TestSetPlatformRoles(t *testing.T) {
	f := newFixture(t)
	w := f.w
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	admin, u, disabled, gone := w.User(t, rbac.AdminRole), w.User(t), w.User(t), w.User(t)
	w.SetStatus(t, disabled, users.Disabled)
	w.SetStatus(t, gone, users.Removed)
	asAdmin, asU := f.as(admin), f.as(u)
	set := func(what string, names ...string) {
		t.Helper()
		got, err := f.s.SetPlatformRoles(asAdmin, u.ID, roleIDs(t, w, names...))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		sorted := slices.Sorted(slices.Values(names))
		want := useradmin.User{User: shown(t, w, u), PlatformRoles: roles(t, w, sorted...),
			Projects: []useradmin.Project{}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the user is %+v, want %+v", what, got, want)
		}
		wantHeld := []string{}
		for _, name := range sorted {
			wantHeld = append(wantHeld, name+" "+admin.ID)
		}
		if h := held(t, w, u); !slices.Equal(h, wantHeld) {
			t.Errorf("%s: the user holds %q, want %q", what, h, wantHeld)
		}
	}
	setErr := func(u users.User, ids ...string) error {
		_, err := f.s.SetPlatformRoles(asAdmin, u.ID, ids)
		return err
	}
	canList := func() bool {
		t.Helper()
		_, err := f.s.List(asU, useradmin.Filter{}, "", 1)
		if err != nil && !apperr.Is(err, apperr.Forbidden) {
			t.Fatal(err)
		}
		return err == nil
	}
	// The user's permissions are cached.
	if canList() {
		t.Fatal("the user can list the users")
	}

	set("granting two roles", rbac.ProjectCreatorRole, reader.Name)
	if !canList() {
		t.Error("the user can't list the users after the grant")
	}
	set("setting the same roles", reader.Name, rbac.ProjectCreatorRole)
	set("swapping project-creator for admin", reader.Name, rbac.AdminRole)
	set("taking every role away")
	if canList() {
		t.Error("the user can list the users after the revoke")
	}

	creator, viewer := role(t, w, rbac.ProjectCreatorRole).ID, role(t, w, rbac.ViewerRole).ID
	unknown := make([]string, useradmin.MaxRoles+1)
	for i := range unknown {
		unknown[i] = ids.New()
	}
	for _, c := range []struct {
		what    string
		err     error
		kind    apperr.Kind
		code    string
		details []string
	}{
		{"setting too many roles", setErr(u, unknown...), apperr.Validation, "validation_failed",
			[]string{"body.role_ids: has more than 100 roles"}},
		{"repeating a role", setErr(u, creator, reader.ID, creator), apperr.Validation, "validation_failed",
			[]string{"body.role_ids[2]: is already in the list"}},
		{"setting as many roles as may be, none of which exists", setErr(u, unknown[:useradmin.MaxRoles]...),
			apperr.NotFound, "role_not_found", nil},
		{"setting a role that doesn't exist", setErr(u, creator, unknown[0]), apperr.NotFound, "role_not_found",
			[]string{"body.role_ids[1]: isn't a role"}},
		{"setting a project role", setErr(u, creator, viewer), apperr.Validation, "role_scope_mismatch",
			[]string{"body.role_ids[1]: viewer is a project role"}},
		{"setting a project role and a role that doesn't exist", setErr(u, viewer, unknown[0]), apperr.NotFound,
			"role_not_found", []string{"body.role_ids[1]: isn't a role"}},
		{"setting the roles of a user who doesn't exist", setErr(users.User{ID: unknown[0]}, creator),
			apperr.NotFound, "user_not_found", nil},
		{"setting the roles of a removed user", setErr(gone, creator), apperr.Conflict, "user_removed", nil},
		{"taking every role from a removed user", setErr(gone), apperr.Conflict, "user_removed", nil},
	} {
		checkCode(t, c.what, c.err, c.kind, c.code, c.details...)
	}
	_, err := f.s.SetPlatformRoles(asU, u.ID, []string{creator})
	checkCode(t, "setting roles without users.manage", err, apperr.Forbidden, "permission_denied",
		"permission: users.manage")
	if err := setErr(disabled, creator); err != nil {
		t.Errorf("setting the roles of a disabled user: %v", err)
	}
	if h := held(t, w, u); len(h) != 0 {
		t.Errorf("the user holds %q after the failed changes", h)
	}

	creatorRole, adminRole := role(t, w, rbac.ProjectCreatorRole), role(t, w, rbac.AdminRole)
	checkEvents(t, w, u,
		bindingEvent(audit.RoleBindingGranted, admin, u, "", reader),
		bindingEvent(audit.RoleBindingGranted, admin, u, "", creatorRole),
		bindingEvent(audit.RoleBindingGranted, admin, u, "", adminRole),
		bindingEvent(audit.RoleBindingRevoked, admin, u, "", creatorRole),
		bindingEvent(audit.RoleBindingRevoked, admin, u, "", adminRole),
		bindingEvent(audit.RoleBindingRevoked, admin, u, "", reader),
	)
}

// Disabling or removing a user, and revoking all of their sessions, also
// ends the device logins that they approved and that aren't redeemed yet:
// they give no session, not even once a disabled user is enabled again.
func TestDeviceLoginsEndWithSessions(t *testing.T) {
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	asAdmin := f.as(admin)
	devices := auth.NewDeviceLogins(f.sessions, frontendURL)
	setStatus := func(u users.User, status users.Status) error {
		_, err := f.s.Update(asAdmin, u.ID, useradmin.Update{Status: &status})
		return err
	}
	for name, end := range map[string]func(u users.User) error{
		"disabling": func(u users.User) error { return setStatus(u, users.Disabled) },
		"disabling and enabling": func(u users.User) error {
			return errors.Join(setStatus(u, users.Disabled), setStatus(u, users.Active))
		},
		"removing":              func(u users.User) error { return f.s.Remove(asAdmin, u.ID) },
		"revoking the sessions": func(u users.User) error { return f.s.RevokeSessions(asAdmin, u.ID) },
	} {
		u := f.w.User(t)
		l, err := devices.Start(testworld.Anonymous(t.Context()), "labctl")
		if err != nil {
			t.Fatal(err)
		}
		_, id := f.signIn(u)
		if err := devices.Approve(testworld.AsSession(t.Context(), u, id), l.UserCode); err != nil {
			t.Fatal(err)
		}
		if err := end(u); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := devices.Redeem(testworld.Anonymous(t.Context()), l.DeviceCode); !errors.Is(err, auth.ErrInvalidDeviceLogin) {
			t.Errorf("redeeming after %s the user: %v", name, err)
		}
	}
}

// Revoking a user's sessions revokes all of them, the caller's own when
// they're the user, and nothing else.
func TestRevokeSessions(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, u, gone := w.User(t, rbac.AdminRole), w.User(t), w.User(t)
	w.SetStatus(t, gone, users.Removed)
	asAdmin := f.as(admin)
	tok1, s1 := f.signIn(u)
	tok2, s2 := f.signIn(u)
	adminTok, sa := f.signIn(admin)

	if err := f.s.RevokeSessions(asAdmin, u.ID); err != nil {
		t.Fatalf("revoking the user's sessions: %v", err)
	}
	if f.signedIn(tok1) || f.signedIn(tok2) {
		t.Error("the user's sessions still authenticate")
	}
	if !f.signedIn(adminTok) {
		t.Error("the admin's session no longer authenticates")
	}
	if tok, _ := f.signIn(u); current(t, w, u).Status != users.Active || !f.signedIn(tok) {
		t.Error("the user can't sign in again")
	}
	if err := f.s.RevokeSessions(asAdmin, admin.ID); err != nil {
		t.Fatalf("revoking the admin's own sessions: %v", err)
	}
	if f.signedIn(adminTok) {
		t.Error("the admin's session still authenticates")
	}
	if err := f.s.RevokeSessions(asAdmin, gone.ID); err != nil {
		t.Errorf("revoking the sessions of a removed user: %v", err)
	}
	checkCode(t, "revoking the sessions of a user who doesn't exist", f.s.RevokeSessions(asAdmin, ids.New()),
		apperr.NotFound, "user_not_found")
	checkCode(t, "revoking sessions without users.manage", f.s.RevokeSessions(f.as(u), admin.ID), apperr.Forbidden,
		"permission_denied", "permission: users.manage")

	checkEvents(t, w, u,
		sessionEvent(admin, u, s1, auth.ReasonRevokedByAdmin),
		sessionEvent(admin, u, s2, auth.ReasonRevokedByAdmin),
	)
	checkEvents(t, w, admin, sessionEvent(admin, admin, sa, auth.ReasonRevokedByAdmin))
	checkEvents(t, w, gone)
}

// A personal access token never acts on its own user through the user
// administration: a 403 session_required, before anything else (LATER-01).
// It holds no platform permission, so another user is a permission_denied.
func TestTokenNeverManagesItsOwnUser(t *testing.T) {
	f := newFixture(t)
	admin := f.w.User(t, rbac.AdminRole)
	other := f.w.User(t)
	tok := testworld.AsToken(t.Context(), admin, []rbac.Permission{rbac.ProjectRead})
	code := func(err error) string {
		if ae, ok := errors.AsType[*apperr.Error](err); ok {
			return ae.Code
		}
		return fmt.Sprint(err)
	}
	for name, err := range map[string]error{
		"Get":              errOnly(f.s.Get(tok, admin.ID)),
		"Update":           errOnly(f.s.Update(tok, admin.ID, useradmin.Update{DisplayName: new("x")})),
		"Remove":           f.s.Remove(tok, admin.ID),
		"SetPlatformRoles": errOnly(f.s.SetPlatformRoles(tok, admin.ID, nil)),
		"RevokeSessions":   f.s.RevokeSessions(tok, admin.ID),
		"ListTokens":       errOnly(f.s.ListTokens(tok, admin.ID, "", 10)),
		"RevokeToken":      f.s.RevokeToken(tok, admin.ID, admin.ID),
	} {
		if got := code(err); got != "session_required" {
			t.Errorf("%s of the token's own user: %s, want session_required", name, got)
		}
	}
	if got := code(errOnly(f.s.Get(tok, other.ID))); got != rbac.CodePermissionDenied {
		t.Errorf("Get of another user with a token: %s, want permission_denied", got)
	}
}

func errOnly[T any](_ T, err error) error { return err }

// enableMFA turns MFA on for the user, as an enrollment does (LATER-05).
func (f *fixture) enableMFA(u users.User) {
	f.t.Helper()
	sealed, err := f.w.Keyring.Seal(f.t.Context(), encryption.Field{Table: "user_mfa", Column: "seed", RowID: u.ID}, totp.NewSecret())
	if err != nil {
		f.t.Fatal(err)
	}
	now := time.Now()
	err = f.w.DB.WriteTx(f.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.StartMFAEnrollment(ctx, queries.StartMFAEnrollmentParams{
			UserID: u.ID, PendingSeed: []byte("pending"), PendingExpiresAt: new(store.TimeToDB(now.Add(time.Minute))),
		}); err != nil {
			return err
		}
		_, err := q.ConfirmMFA(ctx, queries.ConfirmMFAParams{Seed: sealed, Now: new(store.TimeToDB(now)), Step: 1, UserID: u.ID})
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// A holder of users.manage resets the MFA of a user who lost their
// authenticator, under the escalation rule, which emails them; never their
// own (LATER-05).
func TestResetMFA(t *testing.T) {
	f := newFixture(t)
	w := f.w
	admin, manager, u := w.User(t, rbac.AdminRole), w.User(t, managerRole(t, w).Name), w.User(t)
	f.enableMFA(u)
	f.enableMFA(admin)
	f.enableMFA(manager)

	checkCode(t, "the manager resetting an admin's MFA", f.s.ResetMFA(f.as(manager), admin.ID), apperr.Forbidden,
		"escalation_denied", "role: admin")
	checkCode(t, "the manager resetting their own MFA", f.s.ResetMFA(f.as(manager), manager.ID), apperr.Conflict,
		"cannot_modify_self")
	checkCode(t, "a user without users.manage", f.s.ResetMFA(f.as(u), manager.ID), apperr.Forbidden, "permission_denied")
	if err := f.s.ResetMFA(f.as(manager), u.ID); err != nil {
		t.Fatalf("the manager resetting a user's MFA: %v", err)
	}
	checkCode(t, "resetting it again", f.s.ResetMFA(f.as(manager), u.ID), apperr.Conflict, "mfa_not_enabled")
	if got, err := f.s.Get(f.as(admin), u.ID); err != nil || got.MFAEnabled {
		t.Errorf("the user after the reset: %+v, %v, want MFA off", got, err)
	}
	if got, err := f.s.Get(f.as(admin), admin.ID); err != nil || !got.MFAEnabled {
		t.Errorf("the admin: %+v, %v, want MFA on", got, err)
	}
	if err := f.s.ResetMFA(f.as(admin), manager.ID); err != nil {
		t.Errorf("the admin resetting the manager's MFA: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(f.sender.Sent()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	sent := f.sender.Sent()
	if len(sent) != 2 || sent[0].Kind != mail.KindMFAReset || sent[0].To != u.Email ||
		!strings.Contains(sent[0].Text, manager.Email+" reset the multi-factor authentication") {
		t.Errorf("the emails are %+v, want the reset's to the user", sent)
	}
}
