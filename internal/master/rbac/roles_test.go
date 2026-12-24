package rbac_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// viewerPermissions are the viewer role's permissions (DESIGN §7.2).
var viewerPermissions = []rbac.Permission{
	rbac.ProjectRead, rbac.MembersRead, rbac.SSHKeysRead, rbac.ServersRead, rbac.RegistriesRead,
	rbac.VariablesRead, rbac.PlaybooksRead, rbac.PlaybookRunsRead, rbac.WorkersRead, rbac.StacksRead,
	rbac.DeploymentsRead, rbac.MonitoringRead, rbac.NamespacesRead, rbac.ResourcesRead, rbac.AlertsRead,
	rbac.NotesRead, rbac.JobsRead,
}

// sorted returns the names of ps, sorted.
func sorted(ps []rbac.Permission) []string {
	var names []string
	for _, p := range ps {
		names = append(names, string(p))
	}
	slices.Sort(names)
	return names
}

func TestSeedCreatesDefaultRoles(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	s := rbac.New(db, audit.NewRecorder(db))
	created, err := s.Seed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"admin", "project-creator", "owner", "maintainer", "operator", "viewer"}; !slices.Equal(created, want) {
		t.Errorf("Seed created %v, want %v", created, want)
	}

	var maintainer []rbac.Permission
	for _, p := range rbac.InScope(rbac.ScopeProject) {
		if p != rbac.ProjectDelete && p != rbac.MembersManage {
			maintainer = append(maintainer, p)
		}
	}
	operator := append(slices.Clone(viewerPermissions), rbac.LogsRead, rbac.PlaybookRunsExecute,
		rbac.PlaybookRunsCancel, rbac.DeploymentsCreate, rbac.DeploymentsCancel, rbac.ContainerSessionsCreate,
		rbac.NotesManage)
	tests := []struct {
		name        string
		scope       rbac.Scope
		kind        rbac.Kind
		permissions []rbac.Permission
	}{
		{"admin", rbac.ScopePlatform, rbac.Builtin, rbac.InScope(rbac.ScopePlatform)},
		{"project-creator", rbac.ScopePlatform, rbac.Seeded, []rbac.Permission{rbac.ProjectsCreate}},
		{"owner", rbac.ScopeProject, rbac.Builtin, rbac.InScope(rbac.ScopeProject)},
		{"maintainer", rbac.ScopeProject, rbac.Seeded, maintainer},
		{"operator", rbac.ScopeProject, rbac.Seeded, operator},
		{"viewer", rbac.ScopeProject, rbac.Seeded, viewerPermissions},
	}
	for _, tt := range tests {
		role, err := s.RoleByName(ctx, db.Read(), tt.name)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if role.Scope != tt.scope || role.Kind != tt.kind || role.CreatedBy != "" || role.UpdatedBy != "" {
			t.Errorf("%s is %+v, want a %s %s role that the master created", tt.name, role, tt.kind, tt.scope)
		}
		if got, want := sorted(role.Permissions), sorted(tt.permissions); !slices.Equal(got, want) {
			t.Errorf("%s holds %v, want %v", tt.name, got, want)
		}
		// A built-in role's permissions are computed from the catalog,
		// and never stored.
		stored, err := db.Read().ListRolePermissions(ctx, role.ID)
		if err != nil {
			t.Fatal(err)
		}
		if tt.kind == rbac.Builtin && len(stored) != 0 {
			t.Errorf("the built-in %s role stores %v", tt.name, stored)
		}
		for _, p := range role.Permissions {
			def, _ := rbac.Lookup(p)
			if def.Scope != role.Scope {
				t.Errorf("the %s role, of the %s scope, holds %s, of the %s scope", tt.name, role.Scope, p, def.Scope)
			}
			if def.Restricted && tt.name != rbac.AdminRole {
				t.Errorf("the %s role holds the restricted %s", tt.name, p)
			}
		}
	}
}

func TestSeedKeepsChangesAcrossRestarts(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	q := w.DB.Read()
	// restart seeds the roles as a restarted master does, with a new
	// service, and returns the roles it created.
	restart := func() []string {
		t.Helper()
		created, err := rbac.New(w.DB, w.Audit).Seed(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	roleIDs := func() []string {
		t.Helper()
		roles, err := q.ListRoles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range roles {
			ids = append(ids, r.Name+" "+r.ID)
		}
		return ids
	}

	seeded := roleIDs()
	for i := range 2 {
		if created := restart(); len(created) != 0 {
			t.Errorf("restart %d created %v", i+1, created)
		}
	}
	if got := roleIDs(); !slices.Equal(got, seeded) {
		t.Errorf("after two restarts, the roles are %v, want %v", got, seeded)
	}

	// An admin edits operator and deletes viewer. The built-in owner,
	// which no one can delete through the API, goes missing too.
	operator := roleNamed(t, w, rbac.OperatorRole)
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.RemoveRolePermission(ctx, queries.RemoveRolePermissionParams{RoleID: operator.ID, Permission: string(rbac.LogsRead)}); err != nil {
			return err
		}
		if err := q.AddRolePermission(ctx, queries.AddRolePermissionParams{RoleID: operator.ID, Permission: string(rbac.ServersUpdate)}); err != nil {
			return err
		}
		for _, name := range []string{rbac.ViewerRole, rbac.OwnerRole} {
			if _, err := q.DeleteRole(ctx, roleNamed(t, w, name).ID); err != nil {
				return err
			}
		}
		return nil
	})

	// Restarting creates the missing built-in role, and keeps the edits.
	if created := restart(); !slices.Equal(created, []string{rbac.OwnerRole}) {
		t.Errorf("the restart created %v, want the built-in owner role only", created)
	}
	if created := restart(); len(created) != 0 {
		t.Errorf("the second restart created %v", created)
	}
	got := roleNamed(t, w, rbac.OperatorRole).Permissions
	if slices.Contains(got, rbac.LogsRead) || !slices.Contains(got, rbac.ServersUpdate) {
		t.Errorf("after the restarts, operator holds %v, want the edit kept", got)
	}
	_, err := w.RBAC.RoleByName(ctx, q, rbac.ViewerRole)
	checkCode(t, "after the restarts, the deleted viewer", err, apperr.NotFound, "role_not_found")
}

func TestPlatformRoleBindings(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	u := w.User(t, rbac.ProjectCreatorRole)
	creator := roleNamed(t, w, rbac.ProjectCreatorRole)
	grant := func(roleID string) error {
		return w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			return w.RBAC.GrantPlatformRole(ctx, q, u.ID, roleID, "")
		})
	}
	revoke := func(roleID string) error {
		return w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			return w.RBAC.RevokePlatformRole(ctx, q, u.ID, roleID)
		})
	}
	deleteRole := func(roleID string) error {
		return w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			_, err := q.DeleteRole(ctx, roleID)
			return store.ErrorMap{}.Translate(err)
		})
	}

	// A user holds each platform role at most once, and holds only
	// platform roles in the platform.
	checkCode(t, "a second grant", grant(creator.ID), apperr.Conflict, "role_already_granted")
	checkCode(t, "a project role", grant(roleNamed(t, w, rbac.ViewerRole).ID), apperr.Validation, rbac.CodeRoleScopeMismatch)
	checkCode(t, "a role that doesn't exist", grant("0190a0e0-0000-7000-8000-000000000000"), apperr.NotFound, "role_not_found")

	// A bound role can't be deleted: RBAC-02 answers role_in_use.
	checkCode(t, "deleting a bound role", deleteRole(creator.ID), apperr.Conflict, "in_use")
	if err := revoke(creator.ID); err != nil {
		t.Fatal(err)
	}
	checkCode(t, "revoking a role twice", revoke(creator.ID), apperr.NotFound, "role_not_granted")
	if err := deleteRole(creator.ID); err != nil {
		t.Errorf("deleting the role once it's unbound: %v", err)
	}
}

func TestProjectRoleBindings(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	owner := w.User(t)
	projectID := w.Project(t, owner)
	u := w.User(t)
	removed := w.User(t)
	w.SetStatus(t, removed, users.Removed)
	viewer := roleNamed(t, w, rbac.ViewerRole)
	grant := func(projectID, userID, roleID, grantedBy string) error {
		return w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			return w.RBAC.GrantProjectRole(ctx, q, projectID, userID, roleID, grantedBy)
		})
	}

	if err := grant(projectID, u.ID, viewer.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	bindings, err := w.DB.Read().ListProjectRoleBindings(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range bindings {
		got = append(got, b.UserID+" "+b.RoleID+" "+*b.GrantedBy)
	}
	want := []string{owner.ID + " " + roleNamed(t, w, rbac.OwnerRole).ID + " " + owner.ID, u.ID + " " + viewer.ID + " " + owner.ID}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the bindings are %v, want %v", got, want)
	}

	// A user holds each project role at most once in a project, and holds
	// only project roles in projects. Every reference is checked.
	checkCode(t, "a second grant", grant(projectID, u.ID, viewer.ID, ""), apperr.Conflict, "role_already_granted")
	checkCode(t, "a platform role", grant(projectID, u.ID, roleNamed(t, w, rbac.AdminRole).ID, ""),
		apperr.Validation, rbac.CodeRoleScopeMismatch)
	checkCode(t, "a role that doesn't exist", grant(projectID, u.ID, ids.New(), ""), apperr.NotFound, "role_not_found")
	checkCode(t, "a project that doesn't exist", grant(ids.New(), u.ID, viewer.ID, ""),
		apperr.NotFound, "project_not_found")
	checkCode(t, "a user who doesn't exist", grant(projectID, ids.New(), viewer.ID, ""), apperr.NotFound, "user_not_found")
	checkCode(t, "a removed user", grant(projectID, removed.ID, viewer.ID, ""), apperr.Conflict, "user_removed")

	// A role that's bound in a project can't be deleted: RBAC-02 answers
	// role_in_use.
	err = w.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteRole(ctx, viewer.ID)
		return store.ErrorMap{}.Translate(err)
	})
	checkCode(t, "deleting a bound role", err, apperr.Conflict, "in_use")
}

func TestRevokeProjectRole(t *testing.T) {
	w := testworld.New(t)
	owner, u, other := w.User(t), w.User(t), w.User(t)
	p1, p2 := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p1, u, rbac.ViewerRole, rbac.OperatorRole)
	w.Bind(t, p2, u, rbac.ViewerRole)
	w.Bind(t, p1, other, rbac.ViewerRole)
	viewer := roleNamed(t, w, rbac.ViewerRole)
	revoke := func(projectID string, u users.User) error {
		return w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			return w.RBAC.RevokeProjectRole(ctx, q, projectID, u.ID, viewer.ID)
		})
	}
	// bindings returns the bindings of the project, as "user role".
	bindings := func(projectID string) []string {
		t.Helper()
		rows, err := w.DB.Read().ListProjectRoleBindings(t.Context(), projectID)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, b := range rows {
			got = append(got, b.UserID+" "+b.RoleID)
		}
		return got
	}
	// binding returns the binding of the role to the user, as bindings has
	// it.
	binding := func(u users.User, name string) string { return u.ID + " " + roleNamed(t, w, name).ID }
	sortedOf := func(bs ...string) []string { slices.Sort(bs); return bs }

	if err := revoke(p1, u); err != nil {
		t.Fatal(err)
	}
	// Only the binding of that role, to that user, in that project, is
	// gone.
	if got, want := bindings(p1), sortedOf(binding(owner, rbac.OwnerRole), binding(u, rbac.OperatorRole),
		binding(other, rbac.ViewerRole)); !slices.Equal(got, want) {
		t.Errorf("after the revocation, the bindings of the project are %v, want %v", got, want)
	}
	if got, want := bindings(p2), sortedOf(binding(owner, rbac.OwnerRole), binding(u, rbac.ViewerRole)); !slices.Equal(got, want) {
		t.Errorf("after the revocation, the bindings of the other project are %v, want %v", got, want)
	}

	// A binding that the user doesn't hold can't be revoked.
	checkCode(t, "revoking the role again", revoke(p1, u), apperr.NotFound, "role_not_granted")
	checkCode(t, "revoking the role in a project that doesn't exist", revoke(ids.New(), u),
		apperr.NotFound, "role_not_granted")
	checkCode(t, "revoking the role from the project's owner", revoke(p1, owner), apperr.NotFound, "role_not_granted")
}

// roleNamed returns the role called name.
func roleNamed(t *testing.T, w *testworld.World, name string) rbac.Role {
	t.Helper()
	role, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
	if err != nil {
		t.Fatalf("the role %s: %v", name, err)
	}
	return role
}

// write runs fn in a write transaction, and fails the test when it fails.
func write(t *testing.T, w *testworld.World, fn func(ctx context.Context, q *queries.Queries) error) {
	t.Helper()
	if err := w.DB.WriteTx(t.Context(), fn); err != nil {
		t.Fatal(err)
	}
}

// checkCode fails the test unless err is an application error of the kind,
// with the code.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
	}
}
