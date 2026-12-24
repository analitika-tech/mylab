package members_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/members"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// newService returns a Service of the members of the projects of a new
// world, and the world.
func newService(t *testing.T) (*members.Service, *testworld.World) {
	t.Helper()
	w := testworld.New(t)
	return members.New(w.DB, w.RBAC, w.Audit), w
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

// memberRoles returns the roles called names, in order, as a member holds
// them.
func memberRoles(t *testing.T, w *testworld.World, names ...string) []members.Role {
	t.Helper()
	out := make([]members.Role, len(names))
	for i, name := range names {
		out[i] = members.Role{ID: role(t, w, name).ID, Name: name}
	}
	return out
}

// memberOf returns the user as a member who holds the roles called names,
// which are sorted by name.
func memberOf(t *testing.T, w *testworld.World, u users.User, status users.Status, names ...string) members.Member {
	t.Helper()
	return members.Member{UserID: u.ID, Email: u.Email, DisplayName: u.DisplayName, Status: status,
		Roles: memberRoles(t, w, names...)}
}

// checkHeld fails the test unless the user holds, in the project, the
// roles called names, and no other.
func checkHeld(t *testing.T, w *testworld.World, projectID string, u users.User, names ...string) {
	t.Helper()
	rows, err := w.DB.Read().ListProjectRoleBindings(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, b := range rows {
		if b.UserID != u.ID {
			continue
		}
		r, err := w.RBAC.Role(t.Context(), w.DB.Read(), b.RoleID)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, r.Name)
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(names)); !slices.Equal(got, want) {
		t.Errorf("%s holds %q in the project, want %q", u.Email, got, want)
	}
}

// event is a role_binding.* event, as checkEvents wants it.
type event struct {
	action audit.Action
	// actor acted on the target, by granting or revoking the role called
	// role.
	actor, target users.User
	role          string
}

// checkEvents fails the test unless the role_binding.* events of the
// project are the wanted ones, in the order of their recording.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "role_binding."}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(entries)
	// Each event as a line: what, how it ended, by whom, in which project,
	// to what, and the details as canonical JSON.
	line := func(action audit.Action, outcome audit.Outcome, actor audit.Actor, projectID, targetType, targetID string, details []byte) string {
		var v any
		if err := json.Unmarshal(details, &v); err != nil {
			t.Fatalf("the details %s: %v", details, err)
		}
		canonical, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %s by %s:%s in %s on %s:%s %s",
			action, outcome, actor.Type, actor.ID, projectID, targetType, targetID, canonical)
	}
	var got, wanted []string
	for _, e := range entries {
		got = append(got, line(e.Action, e.Outcome, audit.Actor{Type: e.Actor.Type, ID: e.Actor.ID},
			e.ProjectID, e.TargetType, e.TargetID, e.Details))
	}
	for _, e := range want {
		details := fmt.Sprintf(`{"scope": "project", "project_id": %q, "user_id": %q, "role_id": %q}`,
			projectID, e.target.ID, role(t, w, e.role).ID)
		wanted = append(wanted, line(e.action, audit.Success, audit.Actor{Type: audit.ActorUser, ID: e.actor.ID},
			projectID, "user", e.target.ID, []byte(details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's role_binding.* events are, oldest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// managerRole creates a custom project role that holds members.manage and
// the permissions of viewer, but none of the others of operator, such as
// deployments.create, and returns it.
func managerRole(t *testing.T, w *testworld.World) rbac.Role {
	t.Helper()
	return w.Role(t, rbac.ScopeProject, append(slices.Clone(role(t, w, rbac.ViewerRole).Permissions), rbac.MembersManage)...)
}

// The members of a project are the users who hold a role in it, in the
// order of their IDs, each with their roles there, sorted by name.
func TestList(t *testing.T) {
	s, w := newService(t)
	owner, a, b := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	// A custom role's ID comes after the seeded roles', and its name,
	// custom-1, before viewer's.
	custom := w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	w.Bind(t, p, a, rbac.ViewerRole, custom.Name)
	w.Bind(t, p, b, rbac.MaintainerRole)
	w.SetStatus(t, b, users.Disabled)
	// The members of other projects aren't, nor are the roles there.
	other := w.Project(t, w.User(t))
	w.Bind(t, other, a, rbac.OperatorRole)
	asOwner := testworld.As(t.Context(), owner)

	want := []members.Member{
		memberOf(t, w, owner, users.Active, rbac.OwnerRole),
		memberOf(t, w, a, users.Active, custom.Name, rbac.ViewerRole),
		memberOf(t, w, b, users.Disabled, rbac.MaintainerRole),
	}
	got, err := s.List(asOwner, p, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the members are %+v, want %+v", got, want)
	}
	first, err := s.List(asOwner, p, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	rest, err := s.List(asOwner, p, owner.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, want[:2]) || !reflect.DeepEqual(rest, want[1:]) {
		t.Errorf("the pages are %+v and, after the owner, %+v", first, rest)
	}

	// Listing them takes members.read in the project.
	reader := w.User(t)
	w.Bind(t, p, reader, w.Role(t, rbac.ScopeProject, rbac.ProjectRead).Name)
	_, err = s.List(testworld.As(t.Context(), reader), p, "", 10)
	checkCode(t, "listing the members without members.read", err, apperr.Forbidden, "permission_denied",
		"permission: members.read")
	_, err = s.List(testworld.As(t.Context(), a), other, "", 10)
	if err != nil {
		t.Errorf("an operator listing the members: %v", err)
	}
	_, err = s.List(testworld.As(t.Context(), w.User(t)), p, "", 10)
	checkCode(t, "listing the members of a project that the caller doesn't see", err, apperr.NotFound,
		"project_not_found")
}

// Setting a user's roles in a project makes them hold those there, and no
// other, recording each grant and revoke.
func TestSetRoles(t *testing.T) {
	s, w := newService(t)
	owner, u := w.User(t), w.User(t)
	p := w.Project(t, owner)
	other := w.Project(t, owner)
	w.Bind(t, other, u, rbac.OperatorRole)
	custom := w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	asOwner := testworld.As(t.Context(), owner)
	set := func(what string, names ...string) members.Member {
		t.Helper()
		m, err := s.SetRoles(asOwner, p, u.ID, roleIDs(t, w, names...))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return m
	}

	// A user who holds no role becomes a member, of the roles sorted by
	// name, which the owner granted.
	m := set("making the user a member", rbac.ViewerRole, rbac.OperatorRole)
	if want := memberOf(t, w, u, users.Active, rbac.OperatorRole, rbac.ViewerRole); !reflect.DeepEqual(m, want) {
		t.Errorf("the member is %+v, want %+v", m, want)
	}
	checkHeld(t, w, p, u, rbac.OperatorRole, rbac.ViewerRole)
	bindings, err := w.DB.Read().ListProjectRoleBindings(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bindings {
		if b.UserID == u.ID && (b.GrantedBy == nil || *b.GrantedBy != owner.ID) {
			t.Errorf("the binding %+v wasn't granted by the owner", b)
		}
	}

	// The roles replace those that the user held: viewer stays.
	m = set("changing the roles", custom.Name, rbac.ViewerRole, rbac.MaintainerRole)
	if want := memberOf(t, w, u, users.Active, custom.Name, rbac.MaintainerRole, rbac.ViewerRole); !reflect.DeepEqual(m, want) {
		t.Errorf("the member is %+v, want %+v", m, want)
	}
	checkHeld(t, w, p, u, custom.Name, rbac.MaintainerRole, rbac.ViewerRole)
	// Setting the roles that the user holds changes nothing.
	set("setting the same roles", rbac.MaintainerRole, rbac.ViewerRole, custom.Name)
	// The roles revoked together are revoked in the order of their names,
	// and not of their IDs.
	set("revoking roles", rbac.ViewerRole)
	checkHeld(t, w, p, u, rbac.ViewerRole)
	checkHeld(t, w, other, u, rbac.OperatorRole)

	checkEvents(t, w, p,
		event{audit.RoleBindingGranted, owner, u, rbac.OperatorRole},
		event{audit.RoleBindingGranted, owner, u, rbac.ViewerRole},
		event{audit.RoleBindingGranted, owner, u, custom.Name},
		event{audit.RoleBindingGranted, owner, u, rbac.MaintainerRole},
		event{audit.RoleBindingRevoked, owner, u, rbac.OperatorRole},
		event{audit.RoleBindingRevoked, owner, u, custom.Name},
		event{audit.RoleBindingRevoked, owner, u, rbac.MaintainerRole},
	)
	checkEvents(t, w, other)
}

// The roles must be 1 to MaxRoles project roles, each once, and the user
// active. A change that fails changes nothing.
func TestSetRolesChecks(t *testing.T) {
	s, w := newService(t)
	owner, u, maintainer := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	removed, disabled := w.User(t), w.User(t)
	w.SetStatus(t, removed, users.Removed)
	w.SetStatus(t, disabled, users.Disabled)
	viewer := role(t, w, rbac.ViewerRole).ID
	creator, admin := role(t, w, rbac.ProjectCreatorRole).ID, role(t, w, rbac.AdminRole).ID
	asOwner := testworld.As(t.Context(), owner)
	set := func(ctx context.Context, userID string, roleIDs ...string) error {
		_, err := s.SetRoles(ctx, p, userID, roleIDs)
		return err
	}
	unknown := make([]string, members.MaxRoles+1)
	for i := range unknown {
		unknown[i] = ids.New()
	}

	checkCode(t, "setting no roles", set(asOwner, u.ID), apperr.Validation, "validation_failed",
		"body.role_ids: is empty")
	checkCode(t, "setting too many roles", set(asOwner, u.ID, unknown...), apperr.Validation, "validation_failed",
		"body.role_ids: has more than 100 roles")
	err := set(asOwner, u.ID, unknown[:members.MaxRoles]...)
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != "role_not_found" || len(e.Details) != members.MaxRoles {
		t.Errorf("setting %d roles that don't exist: %v, want role_not_found about each", members.MaxRoles, err)
	}
	checkCode(t, "repeating roles", set(asOwner, u.ID, viewer, creator, viewer, viewer), apperr.Validation,
		"validation_failed", "body.role_ids[2]: is already in the list", "body.role_ids[3]: is already in the list")
	checkCode(t, "setting a role that doesn't exist", set(asOwner, u.ID, viewer, unknown[0], creator),
		apperr.NotFound, "role_not_found", "body.role_ids[1]: isn't a role")
	checkCode(t, "setting platform roles", set(asOwner, u.ID, creator, viewer, admin), apperr.Validation,
		"role_scope_mismatch", "body.role_ids[0]: project-creator is a platform role",
		"body.role_ids[2]: admin is a platform role")
	checkCode(t, "setting the roles of a user who doesn't exist", set(asOwner, ids.New(), viewer),
		apperr.NotFound, "user_not_found")
	checkCode(t, "setting the roles of a removed user", set(asOwner, removed.ID, viewer), apperr.NotFound,
		"user_not_found")
	checkCode(t, "setting the roles of a disabled user", set(asOwner, disabled.ID, viewer), apperr.Conflict,
		"user_not_active")
	// The user is checked before the escalation rule: a manager who may not
	// grant operator learns first that the user doesn't exist, or isn't
	// active.
	manager := w.User(t)
	w.Bind(t, p, manager, managerRole(t, w).Name)
	asManager, operator := testworld.As(t.Context(), manager), role(t, w, rbac.OperatorRole).ID
	checkCode(t, "a manager granting operator to a user who doesn't exist", set(asManager, ids.New(), operator),
		apperr.NotFound, "user_not_found")
	checkCode(t, "a manager granting operator to a disabled user", set(asManager, disabled.ID, operator),
		apperr.Conflict, "user_not_active")
	checkCode(t, "a manager granting operator", set(asManager, u.ID, operator), apperr.Forbidden,
		"escalation_denied", "role: operator")

	// It takes members.manage in the project, which maintainer lacks.
	checkCode(t, "a maintainer setting roles", set(testworld.As(t.Context(), maintainer), u.ID, viewer),
		apperr.Forbidden, "permission_denied", "permission: members.manage")
	checkCode(t, "setting roles in a project that the caller doesn't see",
		set(testworld.As(t.Context(), w.User(t)), u.ID, viewer), apperr.NotFound, "project_not_found")
	checkCode(t, "setting roles anonymously", set(testworld.Anonymous(t.Context()), u.ID, viewer),
		apperr.Unauthenticated, "unauthenticated")

	for _, user := range []users.User{u, removed, disabled} {
		checkHeld(t, w, p, user)
	}
	checkEvents(t, w, p)
}

// Granting or revoking a role takes members.manage and every permission of
// the role in the project (DESIGN §7.3), for the roles that the change
// grants or revokes, and only those. Users change their own roles under
// the same rules.
func TestEscalation(t *testing.T) {
	s, w := newService(t)
	owner, admin, manager, u := w.User(t), w.User(t, rbac.AdminRole), w.User(t), w.User(t)
	p := w.Project(t, owner)
	manage := managerRole(t, w)
	w.Bind(t, p, manager, manage.Name)
	asOwner, asAdmin, asManager := testworld.As(t.Context(), owner), testworld.As(t.Context(), admin),
		testworld.As(t.Context(), manager)
	set := func(ctx context.Context, userID string, names ...string) error {
		_, err := s.SetRoles(ctx, p, userID, roleIDs(t, w, names...))
		return err
	}

	// The manager may grant viewer, whose permissions they hold, but not
	// operator, which holds deployments.create, nor maintainer: the error
	// names each, by name.
	if err := set(asManager, u.ID, rbac.ViewerRole); err != nil {
		t.Fatalf("the manager granting viewer: %v", err)
	}
	checkCode(t, "the manager granting operator and maintainer",
		set(asManager, u.ID, rbac.ViewerRole, rbac.OperatorRole, rbac.MaintainerRole), apperr.Forbidden,
		"escalation_denied", "role: maintainer", "role: operator")
	checkHeld(t, w, p, u, rbac.ViewerRole)

	// The owner may grant operator. Then the manager may neither revoke it
	// nor remove the user, but may change the user's other roles.
	if err := set(asOwner, u.ID, rbac.ViewerRole, rbac.OperatorRole); err != nil {
		t.Fatalf("the owner granting operator: %v", err)
	}
	checkCode(t, "the manager revoking operator", set(asManager, u.ID, rbac.ViewerRole), apperr.Forbidden,
		"escalation_denied", "role: operator")
	checkCode(t, "the manager removing an operator", s.Remove(asManager, p, u.ID), apperr.Forbidden,
		"escalation_denied", "role: operator")
	if err := set(asManager, u.ID, rbac.OperatorRole, manage.Name); err != nil {
		t.Errorf("the manager changing the roles besides operator: %v", err)
	}
	checkHeld(t, w, p, u, rbac.OperatorRole, manage.Name)

	// An admin who holds no role in the project may grant any role there.
	if err := set(asAdmin, u.ID, rbac.OwnerRole); err != nil {
		t.Errorf("an admin granting owner: %v", err)
	}
	checkHeld(t, w, p, u, rbac.OwnerRole)

	// The manager may not grant themselves operator, but may give up their
	// role for viewer, and then manage no one.
	checkCode(t, "the manager granting themselves operator", set(asManager, manager.ID, manage.Name, rbac.OperatorRole),
		apperr.Forbidden, "escalation_denied", "role: operator")
	if err := set(asManager, manager.ID, rbac.ViewerRole); err != nil {
		t.Errorf("the manager giving up their role: %v", err)
	}
	checkCode(t, "the former manager setting roles", set(asManager, u.ID, rbac.ViewerRole), apperr.Forbidden,
		"permission_denied", "permission: members.manage")

	checkEvents(t, w, p,
		event{audit.RoleBindingGranted, manager, u, rbac.ViewerRole},
		event{audit.RoleBindingGranted, owner, u, rbac.OperatorRole},
		event{audit.RoleBindingGranted, manager, u, manage.Name},
		event{audit.RoleBindingRevoked, manager, u, rbac.ViewerRole},
		event{audit.RoleBindingGranted, admin, u, rbac.OwnerRole},
		event{audit.RoleBindingRevoked, admin, u, manage.Name},
		event{audit.RoleBindingRevoked, admin, u, rbac.OperatorRole},
		event{audit.RoleBindingGranted, manager, manager, rbac.ViewerRole},
		event{audit.RoleBindingRevoked, manager, manager, manage.Name},
	)
}

// No change may leave a project without an owner binding held by a user
// who isn't removed: an admin's implicit ownership doesn't count, nor does
// owner in another project.
func TestLastOwner(t *testing.T) {
	s, w := newService(t)
	owner, admin, second := w.User(t), w.User(t, rbac.AdminRole), w.User(t)
	p := w.Project(t, owner)
	w.Project(t, second)
	viewer, gone := w.User(t), w.User(t)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, gone, rbac.OwnerRole)
	w.SetStatus(t, gone, users.Removed)
	asOwner, asAdmin := testworld.As(t.Context(), owner), testworld.As(t.Context(), admin)
	set := func(ctx context.Context, u users.User, names ...string) error {
		_, err := s.SetRoles(ctx, p, u.ID, roleIDs(t, w, names...))
		return err
	}

	checkCode(t, "the last owner giving up owner", set(asOwner, owner, rbac.ViewerRole), apperr.Conflict,
		"last_owner")
	checkCode(t, "the last owner leaving", s.Remove(asOwner, p, owner.ID), apperr.Conflict, "last_owner")
	checkCode(t, "an admin removing the last owner", s.Remove(asAdmin, p, owner.ID), apperr.Conflict, "last_owner")
	// Keeping owner is fine.
	if err := set(asOwner, owner, rbac.OwnerRole, rbac.ViewerRole); err != nil {
		t.Errorf("the last owner adding a role: %v", err)
	}
	checkHeld(t, w, p, owner, rbac.OwnerRole, rbac.ViewerRole)

	// Once there's a second owner, even a disabled one, the first may go.
	if err := set(asOwner, second, rbac.OwnerRole); err != nil {
		t.Fatalf("granting a second owner: %v", err)
	}
	w.SetStatus(t, second, users.Disabled)
	if err := set(asOwner, owner, rbac.ViewerRole); err != nil {
		t.Errorf("an owner giving up owner: %v", err)
	}
	checkHeld(t, w, p, owner, rbac.ViewerRole)
	checkCode(t, "an admin removing the last owner, who is disabled", s.Remove(asAdmin, p, second.ID),
		apperr.Conflict, "last_owner")
	if err := set(asAdmin, owner, rbac.OwnerRole); err != nil {
		t.Fatalf("an admin granting owner: %v", err)
	}
	if err := s.Remove(asOwner, p, second.ID); err != nil {
		t.Errorf("an owner removing another: %v", err)
	}
	checkHeld(t, w, p, second)
}

// Removing a member revokes every role that they hold in the project, and
// only there, recording each revoke.
func TestRemove(t *testing.T) {
	s, w := newService(t)
	owner, maintainer, u := w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	custom := w.Role(t, rbac.ScopeProject, rbac.ProjectRead)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, u, rbac.ViewerRole, custom.Name, rbac.OperatorRole)
	w.Bind(t, other, u, rbac.ViewerRole)
	// A disabled member may be removed.
	w.SetStatus(t, u, users.Disabled)
	asOwner := testworld.As(t.Context(), owner)

	checkCode(t, "a maintainer removing a member", s.Remove(testworld.As(t.Context(), maintainer), p, u.ID),
		apperr.Forbidden, "permission_denied", "permission: members.manage")
	checkCode(t, "removing a member of a project that the caller doesn't see",
		s.Remove(testworld.As(t.Context(), w.User(t)), p, u.ID), apperr.NotFound, "project_not_found")
	if err := s.Remove(asOwner, p, u.ID); err != nil {
		t.Fatalf("removing a member: %v", err)
	}
	checkHeld(t, w, p, u)
	checkHeld(t, w, other, u, rbac.ViewerRole)
	checkCode(t, "removing a user who isn't a member", s.Remove(asOwner, p, u.ID), apperr.NotFound,
		"member_not_found")
	checkCode(t, "removing a user who doesn't exist", s.Remove(asOwner, p, ids.New()), apperr.NotFound,
		"member_not_found")

	checkEvents(t, w, p,
		event{audit.RoleBindingRevoked, owner, u, custom.Name},
		event{audit.RoleBindingRevoked, owner, u, rbac.OperatorRole},
		event{audit.RoleBindingRevoked, owner, u, rbac.ViewerRole},
	)
	checkEvents(t, w, other)
}

// A change applies from the target's next request, even when their
// permissions are cached.
func TestChangesApplyFromTheNextRequest(t *testing.T) {
	s, w := newService(t)
	owner, u := w.User(t), w.User(t)
	p := w.Project(t, owner)
	asOwner, asUser := testworld.As(t.Context(), owner), testworld.As(t.Context(), u)
	check := func() error { return w.RBAC.CheckProject(asUser, rbac.LogsRead, p) }
	set := func(name string) {
		t.Helper()
		if _, err := s.SetRoles(asOwner, p, u.ID, roleIDs(t, w, name)); err != nil {
			t.Fatalf("granting %s: %v", name, err)
		}
	}

	checkCode(t, "a check before the grant", check(), apperr.NotFound, "project_not_found")
	set(rbac.ViewerRole)
	checkCode(t, "a check as a viewer", check(), apperr.Forbidden, "permission_denied", "permission: logs.read")
	set(rbac.OperatorRole)
	if err := check(); err != nil {
		t.Errorf("a check as an operator: %v", err)
	}
	set(rbac.ViewerRole)
	checkCode(t, "a check as a viewer again", check(), apperr.Forbidden, "permission_denied", "permission: logs.read")
	if err := s.Remove(asOwner, p, u.ID); err != nil {
		t.Fatal(err)
	}
	checkCode(t, "a check after the removal", check(), apperr.NotFound, "project_not_found")
}
