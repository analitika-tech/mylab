package rbac_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// checkFields fails the test unless err is the application error of the
// kind with the code, whose details are at the locations, in order.
func checkFields(t *testing.T, what string, err error, kind apperr.Kind, code string, locations ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	var got []string
	for _, d := range e.Details {
		got = append(got, d.Location)
	}
	if !slices.Equal(got, locations) {
		t.Errorf("%s: the details are at %q, want %q", what, got, locations)
	}
}

// checkInUse fails the test unless err is the role_in_use error of a role
// that the numbers of platform and project bindings grant, and that the
// number of pending invites gives.
func checkInUse(t *testing.T, what string, err error, platform, project, invites int) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != apperr.Conflict || e.Code != rbac.CodeRoleInUse {
		t.Errorf("%s: %v, want role_in_use", what, err)
		return
	}
	want := []apperr.Detail{
		{Location: "platform_bindings", Message: fmt.Sprint(platform)},
		{Location: "project_bindings", Message: fmt.Sprint(project)},
		{Location: "pending_invites", Message: fmt.Sprint(invites)},
	}
	if !slices.Equal(e.Details, want) {
		t.Errorf("%s: the details are %+v, want %+v", what, e.Details, want)
	}
}

// roleEvents returns the events about the role with the ID, newest first,
// each as a line: the action, how it ended, by whom, and the details as
// canonical JSON.
func roleEvents(t *testing.T, w *testworld.World, roleID string) []string {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{TargetType: rbac.RoleTargetType, TargetID: roleID}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{}
	for _, e := range entries {
		var v any
		if err := json.Unmarshal(e.Details, &v); err != nil {
			t.Fatalf("the details %s: %v", e.Details, err)
		}
		details, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf("%s %s by %s:%s %s", e.Action, e.Outcome, e.Actor.Type, e.Actor.ID, details))
	}
	return lines
}

// event returns the line of roleEvents of an event that the user recorded.
func event(action audit.Action, u users.User, details string) string {
	return fmt.Sprintf("%s %s by %s:%s %s", action, audit.Success, audit.ActorUser, u.ID, details)
}

// checkEvents fails the test unless the events about the role with the ID
// are the lines of want, newest first.
func checkEvents(t *testing.T, w *testworld.World, roleID string, want ...string) {
	t.Helper()
	if got := roleEvents(t, w, roleID); !slices.Equal(got, append([]string{}, want...)) {
		t.Errorf("the role's events are, newest first:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// setClock makes the authorization service of the world take its time
// from a new clock, which it returns.
func setClock(w *testworld.World) *clock {
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	rbac.SetNow(w.RBAC, c.Now)
	return c
}

// without returns ps without the permissions of drop.
func without(ps []rbac.Permission, drop ...rbac.Permission) []rbac.Permission {
	return slices.DeleteFunc(slices.Clone(ps), func(p rbac.Permission) bool { return slices.Contains(drop, p) })
}

func TestCreateRoleValidation(t *testing.T) {
	w := testworld.New(t)
	ctx := testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	// spec returns a valid spec of a project role, as change changes it.
	spec := func(change func(s *rbac.RoleSpec)) rbac.RoleSpec {
		s := rbac.RoleSpec{
			Name:        "deployer",
			Description: "Deploys the stacks.",
			Scope:       rbac.ScopeProject,
			Permissions: []rbac.Permission{rbac.ProjectRead, rbac.DeploymentsCreate},
		}
		change(&s)
		return s
	}
	named := func(name string) rbac.RoleSpec { return spec(func(s *rbac.RoleSpec) { s.Name = name }) }
	described := func(d string) rbac.RoleSpec { return spec(func(s *rbac.RoleSpec) { s.Description = d }) }
	holding := func(scope rbac.Scope, ps ...rbac.Permission) rbac.RoleSpec {
		return spec(func(s *rbac.RoleSpec) { s.Scope, s.Permissions = scope, ps })
	}
	const failed = "validation_failed"
	for _, c := range []struct {
		what      string
		spec      rbac.RoleSpec
		code      string
		locations []string
	}{
		{"a name of one letter", named("d"), failed, []string{"body.name"}},
		{"a name of 64 characters", named("d" + strings.Repeat("e", 63)), failed, []string{"body.name"}},
		{"an upper-case name", named("Deployer"), failed, []string{"body.name"}},
		{"a name with an upper-case letter", named("deploYer"), failed, []string{"body.name"}},
		{"a name that starts with a digit", named("1deployer"), failed, []string{"body.name"}},
		{"a name that starts with a hyphen", named("-deployer"), failed, []string{"body.name"}},
		{"a name with an underscore", named("deploy_er"), failed, []string{"body.name"}},
		{"a name with a line break", named("deployer\n"), failed, []string{"body.name"}},
		{"a description of 1,001 characters", described(strings.Repeat("é", 1001)), failed, []string{"body.description"}},
		{"a description that isn't UTF-8", described("Deploys\xff"), failed, []string{"body.description"}},
		{"a description with an escape", described("Deploys\x1b[31m"), failed, []string{"body.description"}},
		{"a description with a NUL", described("Deploys\x00"), failed, []string{"body.description"}},
		{"no scope", holding("", rbac.ProjectRead), failed, []string{"body.scope"}},
		{"another scope", holding("team", rbac.ProjectRead), failed, []string{"body.scope"}},
		{"no permissions", holding(rbac.ScopeProject), failed, []string{"body.permissions"}},
		{"repeated permissions", holding(rbac.ScopeProject, rbac.ProjectRead, rbac.LogsRead, rbac.ProjectRead,
			rbac.LogsRead, rbac.LogsRead), failed, []string{"body.permissions[2]", "body.permissions[3]", "body.permissions[4]"}},
		{"every field at fault", rbac.RoleSpec{Name: "D", Description: "\x00", Scope: "team"}, failed,
			[]string{"body.name", "body.description", "body.scope", "body.permissions"}},

		{"unknown permissions", holding(rbac.ScopeProject, rbac.ProjectRead, "logs.write", "Project.Read"),
			rbac.CodeUnknownPermission, []string{"body.permissions[1]", "body.permissions[2]"}},
		{"platform permissions in a project role", holding(rbac.ScopeProject, rbac.ProjectRead, rbac.ProjectsCreate,
			rbac.UsersRead), rbac.CodePermissionScopeMismatch, []string{"body.permissions[1]", "body.permissions[2]"}},
		{"a project permission in a platform role", holding(rbac.ScopePlatform, rbac.UsersRead, rbac.ProjectRead),
			rbac.CodePermissionScopeMismatch, []string{"body.permissions[1]"}},
		{"a restricted permission", holding(rbac.ScopePlatform, rbac.UsersRead, rbac.RolesManage),
			rbac.CodePermissionRestricted, []string{"body.permissions[1]"}},
		{"a project role without project.read", holding(rbac.ScopeProject, rbac.LogsRead, rbac.ServersRead),
			rbac.CodeProjectReadRequired, []string{"body.permissions"}},

		// The rules apply in order: the first that the permissions break
		// is the error.
		{"an unknown permission and a mismatched one", holding(rbac.ScopeProject, rbac.UsersRead, "nope"),
			rbac.CodeUnknownPermission, []string{"body.permissions[1]"}},
		{"a mismatched permission and a restricted one", holding(rbac.ScopePlatform, rbac.RolesManage, rbac.ProjectRead),
			rbac.CodePermissionScopeMismatch, []string{"body.permissions[1]"}},
		{"a restricted permission in a project role", holding(rbac.ScopeProject, rbac.ProjectRead, rbac.RolesManage),
			rbac.CodePermissionScopeMismatch, []string{"body.permissions[1]"}},
		{"a mismatched permission without project.read", holding(rbac.ScopeProject, rbac.UsersRead),
			rbac.CodePermissionScopeMismatch, []string{"body.permissions[0]"}},
		// The fields' errors come before the rules'.
		{"a repeated unknown permission", holding(rbac.ScopeProject, "nope", "nope"), failed,
			[]string{"body.permissions[1]"}},
		{"a bad name and an unknown permission", spec(func(s *rbac.RoleSpec) { s.Name, s.Permissions = "D", []rbac.Permission{"nope"} }),
			failed, []string{"body.name"}},
	} {
		_, err := w.RBAC.CreateRole(ctx, c.spec)
		checkFields(t, "creating a role with "+c.what, err, apperr.Validation, c.code, c.locations...)
	}
	all, err := w.RBAC.ListRoles(ctx, "", "", 100)
	if err != nil || len(all) != 6 {
		t.Errorf("after the invalid creations, there are %d roles, %v, want the 6 default ones", len(all), err)
	}

	// The limits are inclusive, and the description's counts characters.
	for _, s := range []rbac.RoleSpec{
		named("d2"),
		named("d" + strings.Repeat("-", 62)),
		spec(func(s *rbac.RoleSpec) { s.Name, s.Description = "long", strings.Repeat("é", 997)+"\t\r\n" }),
		spec(func(s *rbac.RoleSpec) { s.Name, s.Description = "terse", "" }),
		holding(rbac.ScopePlatform, rbac.UsersRead, rbac.AuditReadAll),
	} {
		if _, err := w.RBAC.CreateRole(ctx, s); err != nil {
			t.Errorf("creating a role called %q: %v", s.Name, err)
		}
	}

	// A name that another role has, of either scope, is taken.
	for _, name := range []string{rbac.OperatorRole, rbac.AdminRole, rbac.ProjectCreatorRole, "deployer"} {
		_, err := w.RBAC.CreateRole(ctx, named(name))
		checkFields(t, "creating a role called "+name, err, apperr.Conflict, "role_name_taken", "body.name")
	}
}

func TestReplaceRoleRefuses(t *testing.T) {
	w := testworld.New(t)
	ctx := testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	viewer := roleNamed(t, w, rbac.ViewerRole)
	keep := rbac.RoleSpec{Name: viewer.Name, Description: viewer.Description, Permissions: viewer.Permissions}

	// The built-in roles never change, even into what they are.
	for _, name := range []string{rbac.AdminRole, rbac.OwnerRole} {
		role := roleNamed(t, w, name)
		_, err := w.RBAC.ReplaceRole(ctx, role.ID, rbac.RoleSpec{Name: role.Name, Description: role.Description,
			Scope: role.Scope, Permissions: role.Permissions})
		checkFields(t, "replacing "+name, err, apperr.Conflict, "role_immutable")
	}

	change := func(fn func(s *rbac.RoleSpec)) rbac.RoleSpec {
		s := keep
		s.Permissions = slices.Clone(keep.Permissions)
		fn(&s)
		return s
	}
	for _, c := range []struct {
		what      string
		spec      rbac.RoleSpec
		kind      apperr.Kind
		code      string
		locations []string
	}{
		{"another scope", change(func(s *rbac.RoleSpec) { s.Scope, s.Permissions = rbac.ScopePlatform, []rbac.Permission{rbac.UsersRead} }),
			apperr.Validation, "scope_immutable", []string{"body.scope"}},
		{"a bad name", change(func(s *rbac.RoleSpec) { s.Name = "Viewer" }), apperr.Validation, "validation_failed",
			[]string{"body.name"}},
		{"no permissions", change(func(s *rbac.RoleSpec) { s.Permissions = nil }), apperr.Validation, "validation_failed",
			[]string{"body.permissions"}},
		// The rules apply in the role's own scope, which the spec needn't
		// give.
		{"a platform permission", change(func(s *rbac.RoleSpec) { s.Permissions = append(s.Permissions, rbac.UsersRead) }),
			apperr.Validation, rbac.CodePermissionScopeMismatch, []string{"body.permissions[17]"}},
		{"an unknown permission", change(func(s *rbac.RoleSpec) { s.Permissions[3] = "servers.write" }),
			apperr.Validation, rbac.CodeUnknownPermission, []string{"body.permissions[3]"}},
		{"no project.read", change(func(s *rbac.RoleSpec) { s.Permissions = s.Permissions[1:] }),
			apperr.Validation, rbac.CodeProjectReadRequired, []string{"body.permissions"}},
		{"another role's name", change(func(s *rbac.RoleSpec) { s.Name = rbac.OperatorRole }),
			apperr.Conflict, "role_name_taken", []string{"body.name"}},
	} {
		_, err := w.RBAC.ReplaceRole(ctx, viewer.ID, c.spec)
		checkFields(t, "replacing viewer with "+c.what, err, c.kind, c.code, c.locations...)
	}
	_, err := w.RBAC.ReplaceRole(ctx, ids.New(), keep)
	checkFields(t, "replacing a role that doesn't exist", err, apperr.NotFound, "role_not_found")

	// None of them changed the role, or recorded a change.
	if got := roleNamed(t, w, rbac.ViewerRole); !reflect.DeepEqual(got, viewer) {
		t.Errorf("after the refused replacements, viewer is %+v, want %+v", got, viewer)
	}
	checkEvents(t, w, viewer.ID)
}

func TestCreateRole(t *testing.T) {
	w := testworld.New(t)
	c := setClock(w)
	admin := w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	member := w.User(t)
	project := w.Project(t, w.User(t))

	role, err := w.RBAC.CreateRole(ctx, rbac.RoleSpec{
		Name:        "deployer",
		Description: "Deploys the stacks.",
		Scope:       rbac.ScopeProject,
		Permissions: []rbac.Permission{rbac.DeploymentsCreate, rbac.ProjectRead, rbac.StacksRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The role holds its permissions in catalog order.
	want := rbac.Role{
		ID:          role.ID,
		Name:        "deployer",
		Description: "Deploys the stacks.",
		Scope:       rbac.ScopeProject,
		Kind:        rbac.Custom,
		Permissions: []rbac.Permission{rbac.ProjectRead, rbac.StacksRead, rbac.DeploymentsCreate},
		CreatedAt:   c.now,
		CreatedBy:   admin.ID,
		UpdatedAt:   c.now,
		UpdatedBy:   admin.ID,
	}
	if !ids.Valid(role.ID) || !reflect.DeepEqual(role, want) {
		t.Errorf("the created role is %+v, want %+v", role, want)
	}
	if got, err := w.RBAC.GetRole(ctx, role.ID); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("getting the created role = %+v, %v, want %+v", got, err, want)
	}
	checkEvents(t, w, role.ID, event(audit.RoleCreated, admin,
		`{"name":"deployer","permissions":["project.read","stacks.read","deployments.create"],"scope":"project"}`))

	// It can be granted, and grants what it holds.
	w.Bind(t, project, member, role.Name)
	asMember := testworld.As(t.Context(), member)
	if err := w.RBAC.CheckProject(asMember, rbac.DeploymentsCreate, project); err != nil {
		t.Errorf("deploying as a deployer: %v", err)
	}
	checkDenied(t, "creating a stack as a deployer", w.RBAC.CheckProject(asMember, rbac.StacksCreate, project),
		rbac.StacksCreate)
}

// Removing logs.read from operator takes effect on the next request of a
// user who holds operator.
func TestReplaceRole(t *testing.T) {
	w := testworld.New(t)
	c := setClock(w)
	admin := w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	member := w.User(t)
	project := w.Project(t, w.User(t))
	w.Bind(t, project, member, rbac.OperatorRole)
	asMember := testworld.As(t.Context(), member)
	// The checks cache what the operator may do.
	if err := w.RBAC.CheckProject(asMember, rbac.LogsRead, project); err != nil {
		t.Fatalf("reading logs as an operator: %v", err)
	}

	operator, viewer := roleNamed(t, w, rbac.OperatorRole), roleNamed(t, w, rbac.ViewerRole)
	spec := rbac.RoleSpec{
		Name:        operator.Name,
		Description: operator.Description,
		Scope:       rbac.ScopeProject,
		Permissions: without(operator.Permissions, rbac.LogsRead),
	}
	c.now = c.now.Add(time.Minute)
	got, err := w.RBAC.ReplaceRole(ctx, operator.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	want := operator
	want.Permissions, want.UpdatedAt, want.UpdatedBy = spec.Permissions, c.now, admin.ID
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the replaced role is %+v, want %+v", got, want)
	}
	if stored := roleNamed(t, w, rbac.OperatorRole); !reflect.DeepEqual(stored, want) {
		t.Errorf("the stored role is %+v, want %+v", stored, want)
	}
	// The other roles keep what they hold.
	if stored := roleNamed(t, w, rbac.ViewerRole); !reflect.DeepEqual(stored, viewer) {
		t.Errorf("after operator's replacement, viewer is %+v, want %+v", stored, viewer)
	}
	checkDenied(t, "reading logs as an operator, after the change", w.RBAC.CheckProject(asMember, rbac.LogsRead, project),
		rbac.LogsRead)
	if err := w.RBAC.CheckProject(asMember, rbac.DeploymentsCreate, project); err != nil {
		t.Errorf("deploying as an operator, after the change: %v", err)
	}
	removed := event(audit.RoleUpdated, admin,
		`{"added":[],"fields":["permissions"],"name":"operator","removed":["logs.read"]}`)
	checkEvents(t, w, operator.ID, removed)

	// A replacement that changes nothing writes nothing, not even the time,
	// and the scope may be omitted.
	c.now = c.now.Add(time.Minute)
	spec.Scope = ""
	if again, err := w.RBAC.ReplaceRole(ctx, operator.ID, spec); err != nil || !reflect.DeepEqual(again, want) {
		t.Errorf("replacing the role with itself = %+v, %v, want %+v", again, err, want)
	}
	if stored := roleNamed(t, w, rbac.OperatorRole); !reflect.DeepEqual(stored, want) {
		t.Errorf("after replacing the role with itself, it's %+v, want %+v", stored, want)
	}
	checkEvents(t, w, operator.ID, removed)

	// The name, the description and the permissions change together.
	spec = rbac.RoleSpec{
		Name:        "runner",
		Description: "Runs playbooks.",
		Permissions: []rbac.Permission{rbac.PlaybookRunsExecute, rbac.LogsRead, rbac.ProjectRead},
	}
	got, err = w.RBAC.ReplaceRole(ctx, operator.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "runner" || got.Description != "Runs playbooks." ||
		!slices.Equal(got.Permissions, []rbac.Permission{rbac.ProjectRead, rbac.PlaybookRunsExecute, rbac.LogsRead}) {
		t.Errorf("the replaced role is %+v", got)
	}
	checkEvents(t, w, operator.ID, event(audit.RoleUpdated, admin,
		`{"added":["logs.read"],"fields":["name","description","permissions"],"name":"runner",`+
			`"removed":["members.read","ssh_keys.read","servers.read","registries.read","variables.read",`+
			`"playbooks.read","playbook_runs.read","playbook_runs.cancel","jobs.read","workers.read","stacks.read",`+
			`"deployments.read","deployments.create","deployments.cancel","monitoring.read",`+
			`"container_sessions.create","namespaces.read","resources.read","alerts.read","notes.read",`+
			`"notes.manage"]}`), removed)
	if err := w.RBAC.CheckProject(asMember, rbac.LogsRead, project); err != nil {
		t.Errorf("reading logs as a runner: %v", err)
	}
	checkDenied(t, "deploying as a runner", w.RBAC.CheckProject(asMember, rbac.DeploymentsCreate, project),
		rbac.DeploymentsCreate)

	// The name alone changes.
	spec.Name = "playbook-runner"
	if _, err := w.RBAC.ReplaceRole(ctx, operator.ID, spec); err != nil {
		t.Fatal(err)
	}
	if got := roleEvents(t, w, operator.ID)[0]; got != event(audit.RoleUpdated, admin,
		`{"added":[],"fields":["name"],"name":"playbook-runner","removed":[]}`) {
		t.Errorf("renaming the role recorded %s", got)
	}

	// The permissions alone change, by an addition, which the role's
	// holder gets on their next request.
	checkDenied(t, "reading deployments as a playbook runner",
		w.RBAC.CheckProject(asMember, rbac.DeploymentsRead, project), rbac.DeploymentsRead)
	spec.Permissions = append(spec.Permissions, rbac.DeploymentsRead)
	if _, err := w.RBAC.ReplaceRole(ctx, operator.ID, spec); err != nil {
		t.Fatal(err)
	}
	if got := roleEvents(t, w, operator.ID)[0]; got != event(audit.RoleUpdated, admin,
		`{"added":["deployments.read"],"fields":["permissions"],"name":"playbook-runner","removed":[]}`) {
		t.Errorf("adding a permission to the role recorded %s", got)
	}
	if err := w.RBAC.CheckProject(asMember, rbac.DeploymentsRead, project); err != nil {
		t.Errorf("reading deployments as a playbook runner, after the addition: %v", err)
	}
}

// Deleting a bound role gives 409 with the counts. After the binding is
// removed, the delete succeeds.
func TestDeleteRole(t *testing.T) {
	w := testworld.New(t)
	admin := w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	ada, grace := w.User(t), w.User(t)
	p1, p2 := w.Project(t, admin), w.Project(t, admin)
	deployer := w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.DeploymentsCreate)
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	w.Bind(t, p1, ada, deployer.Name)
	w.Bind(t, p2, ada, deployer.Name)
	w.Bind(t, p1, grace, deployer.Name)
	w.Grant(t, ada, reader.Name)
	w.Grant(t, grace, reader.Name)

	checkInUse(t, "deleting a project role bound three times", w.RBAC.DeleteRole(ctx, deployer.ID), 0, 3, 0)
	checkInUse(t, "deleting a platform role granted twice", w.RBAC.DeleteRole(ctx, reader.ID), 2, 0, 0)
	w.Unbind(t, p1, ada, deployer.Name)
	w.Unbind(t, p2, ada, deployer.Name)
	checkInUse(t, "deleting a project role bound once", w.RBAC.DeleteRole(ctx, deployer.ID), 0, 1, 0)
	w.Revoke(t, ada, reader.Name)
	checkInUse(t, "deleting a platform role granted once", w.RBAC.DeleteRole(ctx, reader.ID), 1, 0, 0)
	checkEvents(t, w, deployer.ID)

	w.Unbind(t, p1, grace, deployer.Name)
	if err := w.RBAC.DeleteRole(ctx, deployer.ID); err != nil {
		t.Fatalf("deleting the role, once unbound: %v", err)
	}
	_, err := w.RBAC.GetRole(ctx, deployer.ID)
	checkFields(t, "getting the deleted role", err, apperr.NotFound, "role_not_found")
	checkFields(t, "deleting the role again", w.RBAC.DeleteRole(ctx, deployer.ID), apperr.NotFound, "role_not_found")
	checkEvents(t, w, deployer.ID, event(audit.RoleDeleted, admin, fmt.Sprintf(`{"name":%q}`, deployer.Name)))
	// Its name is free again.
	if _, err := w.RBAC.CreateRole(ctx, rbac.RoleSpec{Name: deployer.Name, Scope: rbac.ScopePlatform,
		Permissions: []rbac.Permission{rbac.AuditReadAll}}); err != nil {
		t.Errorf("creating a role with the deleted one's name: %v", err)
	}

	// A seeded role may be deleted; a built-in one, bound or not, never.
	viewer := roleNamed(t, w, rbac.ViewerRole)
	if err := w.RBAC.DeleteRole(ctx, viewer.ID); err != nil {
		t.Errorf("deleting viewer: %v", err)
	}
	for _, name := range []string{rbac.AdminRole, rbac.OwnerRole} {
		checkFields(t, "deleting "+name, w.RBAC.DeleteRole(ctx, roleNamed(t, w, name).ID),
			apperr.Conflict, "role_immutable")
	}
	w.Unbind(t, p1, admin, rbac.OwnerRole)
	w.Unbind(t, p2, admin, rbac.OwnerRole)
	checkFields(t, "deleting owner, once unbound", w.RBAC.DeleteRole(ctx, roleNamed(t, w, rbac.OwnerRole).ID),
		apperr.Conflict, "role_immutable")
}

// A pending invite that gives a role keeps it from being deleted, and
// counts once, in however many projects it gives the role. At its expiry,
// the invite counts as expired, before the expiry job marks it so: deleting
// the role deletes the role's grants of the expired invites, and no others.
func TestDeleteRoleGivenByInvites(t *testing.T) {
	w := testworld.New(t)
	c := setClock(w)
	admin := w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	p1, p2 := w.Project(t, admin), w.Project(t, admin)
	deployer := w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.DeploymentsCreate)
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	// invite stores a pending invite that expires at expires, and gives the
	// roles, each in the project at the same index of projects, or on the
	// platform for "", and returns its ID.
	invite := func(expires time.Time, roles []rbac.Role, projects []string) string {
		t.Helper()
		id := ids.New()
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateInvite(ctx, queries.CreateInviteParams{
				ID:        id,
				Email:     id + "@mylab.test",
				TokenHash: id,
				ExpiresAt: store.TimeToDB(expires),
				CreatedAt: store.TimeToDB(c.now),
				CreatedBy: admin.ID,
			})
			if err != nil {
				return err
			}
			for i, r := range roles {
				g := queries.AddInviteGrantParams{InviteID: id, RoleID: r.ID, RoleScope: string(r.Scope)}
				if projects[i] != "" {
					g.ProjectID = &projects[i]
				}
				if err := q.AddInviteGrant(ctx, g); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// due expires now, and so counts as expired; soon expires a millisecond
	// later, and gives deployer twice.
	due := invite(c.now, []rbac.Role{deployer, reader}, []string{p1, ""})
	invite(c.now.Add(time.Millisecond), []rbac.Role{deployer, deployer}, []string{p1, p2})

	checkInUse(t, "deleting a role that a pending invite gives in two projects",
		w.RBAC.DeleteRole(ctx, deployer.ID), 0, 0, 1)
	if err := w.RBAC.DeleteRole(ctx, reader.ID); err != nil {
		t.Fatalf("deleting a role that only an expired invite gives: %v", err)
	}
	grants, err := w.DB.Read().ListInviteGrants(t.Context(), due)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].RoleID != deployer.ID {
		t.Errorf("deleting reader left the expired invite the grants %+v, want only its grant of deployer", grants)
	}

	c.now = c.now.Add(time.Millisecond)
	if err := w.RBAC.DeleteRole(ctx, deployer.ID); err != nil {
		t.Errorf("deleting a role that only expired invites give: %v", err)
	}
}

func TestRolesNeedPermissions(t *testing.T) {
	w := testworld.New(t)
	reader := w.Role(t, rbac.ScopePlatform, rbac.RolesRead)
	creator, readerUser, plain := w.User(t, rbac.ProjectCreatorRole), w.User(t, reader.Name), w.User(t)
	viewer := roleNamed(t, w, rbac.ViewerRole)
	spec := rbac.RoleSpec{Name: "deployer", Scope: rbac.ScopeProject, Permissions: []rbac.Permission{rbac.ProjectRead}}

	// Only roles.manage, which only admin holds, changes roles.
	for _, u := range []users.User{creator, readerUser, plain} {
		ctx := testworld.As(t.Context(), u)
		_, err := w.RBAC.CreateRole(ctx, spec)
		checkDenied(t, "creating a role", err, rbac.RolesManage)
		_, err = w.RBAC.ReplaceRole(ctx, viewer.ID, spec)
		checkDenied(t, "replacing a role", err, rbac.RolesManage)
		checkDenied(t, "deleting a role", w.RBAC.DeleteRole(ctx, viewer.ID), rbac.RolesManage)
	}
	// Every signed-in user may read the roles, the catalog and their own
	// permissions, with roles.read or without, and no one else.
	for _, u := range []users.User{creator, readerUser, plain} {
		ctx := testworld.As(t.Context(), u)
		if roles, err := w.RBAC.ListRoles(ctx, "", "", 100); err != nil || len(roles) != 7 {
			t.Errorf("listing the roles: %d roles, %v, want 7", len(roles), err)
		}
		if got, err := w.RBAC.GetRole(ctx, viewer.ID); err != nil || !reflect.DeepEqual(got, viewer) {
			t.Errorf("getting viewer = %+v, %v, want %+v", got, err, viewer)
		}
		if defs, err := w.RBAC.ListPermissions(ctx); err != nil || !reflect.DeepEqual(defs, rbac.Catalog()) {
			t.Errorf("listing the permissions: %d, %v, want the catalog", len(defs), err)
		}
		if _, err := w.RBAC.CallerPermissions(ctx, ""); err != nil {
			t.Errorf("getting their permissions: %v", err)
		}
	}
	anonymous := testworld.Anonymous(t.Context())
	_, err := w.RBAC.ListRoles(anonymous, "", "", 100)
	checkCode(t, "listing the roles anonymously", err, apperr.Unauthenticated, "unauthenticated")
	_, err = w.RBAC.GetRole(anonymous, viewer.ID)
	checkCode(t, "getting a role anonymously", err, apperr.Unauthenticated, "unauthenticated")
	_, err = w.RBAC.ListPermissions(anonymous)
	checkCode(t, "listing the permissions anonymously", err, apperr.Unauthenticated, "unauthenticated")
	_, err = w.RBAC.CallerPermissions(anonymous, "")
	checkCode(t, "getting the permissions anonymously", err, apperr.Unauthenticated, "unauthenticated")
	w.SetStatus(t, plain, users.Disabled)
	asDisabled := testworld.As(t.Context(), plain)
	_, err = w.RBAC.ListRoles(asDisabled, "", "", 100)
	checkCode(t, "listing the roles as a disabled user", err, apperr.Unauthenticated, "unauthenticated")
	_, err = w.RBAC.GetRole(asDisabled, viewer.ID)
	checkCode(t, "getting a role as a disabled user", err, apperr.Unauthenticated, "unauthenticated")
	_, err = w.RBAC.CallerPermissions(asDisabled, "")
	checkCode(t, "getting the permissions of a disabled user", err, apperr.Unauthenticated, "unauthenticated")
}

func TestListRoles(t *testing.T) {
	w := testworld.New(t)
	ctx := testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	deployer := w.Role(t, rbac.ScopeProject, rbac.DeploymentsCreate, rbac.ProjectRead)
	auditor := w.Role(t, rbac.ScopePlatform, rbac.AuditReadAll)

	all, err := w.RBAC.ListRoles(ctx, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []rbac.Role{
		roleNamed(t, w, rbac.AdminRole), roleNamed(t, w, rbac.ProjectCreatorRole), roleNamed(t, w, rbac.OwnerRole),
		roleNamed(t, w, rbac.MaintainerRole), roleNamed(t, w, rbac.OperatorRole), roleNamed(t, w, rbac.ViewerRole),
		deployer, auditor,
	}
	slices.SortFunc(want, func(a, b rbac.Role) int { return strings.Compare(a.ID, b.ID) })
	if !reflect.DeepEqual(all, want) {
		t.Errorf("the roles are %+v, want %+v", all, want)
	}
	// The built-in roles list the permissions that the catalog gives them.
	for _, r := range all {
		if r.Kind == rbac.Builtin && !slices.Equal(r.Permissions, rbac.InScope(r.Scope)) {
			t.Errorf("the built-in role %s holds %v, want every %s permission", r.Name, r.Permissions, r.Scope)
		}
	}

	// The scope selects roles, and pages follow the IDs.
	for _, scope := range []rbac.Scope{rbac.ScopePlatform, rbac.ScopeProject} {
		var of []rbac.Role
		for _, r := range want {
			if r.Scope == scope {
				of = append(of, r)
			}
		}
		var got []rbac.Role
		// At most 10 pages, so that a cursor that goes nowhere fails.
		for i, after := 0, ""; i < 10; i++ {
			page, err := w.RBAC.ListRoles(ctx, scope, after, 2)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, page...)
			if len(page) < 2 {
				break
			}
			after = page[1].ID
		}
		if !reflect.DeepEqual(got, of) {
			t.Errorf("the %s roles, by pages of 2, are %+v, want %+v", scope, got, of)
		}
	}
	_, err = w.RBAC.ListRoles(ctx, "team", "", 100)
	checkFields(t, "listing the roles of another scope", err, apperr.Validation, "validation_failed", "query.scope")
}

// normalized returns p with empty lists where it has none, to compare.
func normalized(p rbac.Permissions) rbac.Permissions {
	p.Platform = append([]rbac.Permission{}, p.Platform...)
	if p.Project != nil {
		project := *p.Project
		project.Roles = append([]string{}, project.Roles...)
		project.Permissions = append([]rbac.Permission{}, project.Permissions...)
		p.Project = &project
	}
	return p
}

func TestCallerPermissions(t *testing.T) {
	w := testworld.New(t)
	admin, creator, member, stranger := w.User(t, rbac.AdminRole), w.User(t, rbac.ProjectCreatorRole), w.User(t), w.User(t)
	project := w.Project(t, creator)
	// The custom role's name sorts before viewer's, and its ID after.
	runner := w.Role(t, rbac.ScopeProject, rbac.PlaybookRunsExecute, rbac.ProjectRead)
	w.Bind(t, project, member, rbac.ViewerRole, runner.Name)
	gone := w.Project(t, creator)
	w.Bind(t, gone, member, rbac.ViewerRole)
	asMember := testworld.As(t.Context(), member)
	// The member's permissions are cached, and the project's deletion
	// leaves them stale, as the deletion invalidates them only once it
	// commits.
	if p, err := w.RBAC.CallerPermissions(asMember, gone); err != nil || p.Project == nil ||
		!slices.Equal(p.Project.Roles, []string{rbac.ViewerRole}) {
		t.Fatalf("the member's permissions in the project = %+v, %v, want viewer's", p, err)
	}
	write(t, w, func(ctx context.Context, q *queries.Queries) error { return q.DeleteProject(ctx, gone) })

	// The member's permissions are viewer's and runner's, in catalog order.
	var memberPermissions []rbac.Permission
	for _, p := range rbac.InScope(rbac.ScopeProject) {
		if slices.Contains(viewerPermissions, p) || p == rbac.PlaybookRunsExecute {
			memberPermissions = append(memberPermissions, p)
		}
	}
	everyProject := rbac.InScope(rbac.ScopeProject)
	for _, c := range []struct {
		who       string
		u         users.User
		projectID string
		want      rbac.Permissions
	}{
		{"an admin", admin, "", rbac.Permissions{Admin: true, Platform: rbac.InScope(rbac.ScopePlatform)}},
		// An admin acts as owner without holding it.
		{"an admin, in a project", admin, project, rbac.Permissions{Admin: true, Platform: rbac.InScope(rbac.ScopePlatform),
			Project: &rbac.ProjectPermissions{ProjectID: project, Permissions: everyProject}}},
		{"an owner", creator, project, rbac.Permissions{Platform: []rbac.Permission{rbac.ProjectsCreate},
			Project: &rbac.ProjectPermissions{ProjectID: project, Roles: []string{rbac.OwnerRole}, Permissions: everyProject}}},
		{"a member", member, "", rbac.Permissions{}},
		{"a member, in their project", member, project, rbac.Permissions{Project: &rbac.ProjectPermissions{
			ProjectID: project, Roles: []string{runner.Name, rbac.ViewerRole}, Permissions: memberPermissions}}},
	} {
		got, err := w.RBAC.CallerPermissions(testworld.As(t.Context(), c.u), c.projectID)
		if err != nil {
			t.Errorf("the permissions of %s: %v", c.who, err)
			continue
		}
		if got, want := normalized(got), normalized(c.want); !reflect.DeepEqual(got, want) {
			t.Errorf("the permissions of %s are %+v %+v, want %+v %+v", c.who, got, got.Project, want, want.Project)
		}
	}

	// A project that the caller doesn't see, or that doesn't exist, isn't
	// found.
	for _, c := range []struct {
		who       string
		u         users.User
		projectID string
	}{
		{"a stranger", stranger, project},
		{"a creator", creator, ids.New()},
		{"an admin", admin, ids.New()},
		{"a member", member, gone},
	} {
		_, err := w.RBAC.CallerPermissions(testworld.As(t.Context(), c.u), c.projectID)
		checkFields(t, "the permissions of "+c.who+" in a project they don't see", err, apperr.NotFound,
			"project_not_found")
	}
}
