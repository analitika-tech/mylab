package rbac_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// checkDenied fails the test unless err is the permission_denied error for
// p: a 403 whose details name p.
func checkDenied(t *testing.T, what string, err error, p rbac.Permission) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != apperr.Forbidden || e.Code != rbac.CodePermissionDenied {
		t.Errorf("%s: %v, want permission_denied", what, err)
		return
	}
	if len(e.Details) != 1 || e.Details[0] != (apperr.Detail{Location: "permission", Message: string(p)}) {
		t.Errorf("%s: the details are %+v, want the permission %s", what, e.Details, p)
	}
}

func TestCheckPlatformPrincipals(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	admin := w.User(t, rbac.AdminRole)
	plain := w.User(t)
	disabled := w.User(t, rbac.AdminRole)
	w.SetStatus(t, disabled, users.Disabled)
	removed := w.User(t, rbac.AdminRole)
	w.SetStatus(t, removed, users.Removed)
	ghost := users.User{ID: ids.New(), Email: "ghost@mylab.test"}

	tests := []struct {
		name string
		ctx  context.Context
		kind apperr.Kind
		code string
	}{
		{"anonymous", testworld.Anonymous(ctx), apperr.Unauthenticated, "unauthenticated"},
		{"worker", testworld.AsWorker(ctx, ids.New()), apperr.Forbidden, "forbidden"},
		{"join token", testworld.AsJoinToken(ctx, ids.New()), apperr.Forbidden, "forbidden"},
		{"user without the permission", testworld.As(ctx, plain), apperr.Forbidden, rbac.CodePermissionDenied},
		{"disabled admin", testworld.As(ctx, disabled), apperr.Unauthenticated, "unauthenticated"},
		{"removed admin", testworld.As(ctx, removed), apperr.Unauthenticated, "unauthenticated"},
		{"user who doesn't exist", testworld.As(ctx, ghost), apperr.Unauthenticated, "unauthenticated"},
		{"admin", testworld.As(ctx, admin), 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := w.RBAC.CheckPlatform(tt.ctx, rbac.UsersRead)
			if tt.code == "" {
				if err != nil {
					t.Errorf("CheckPlatform: %v, want nil", err)
				}
				return
			}
			checkCode(t, "CheckPlatform", err, tt.kind, tt.code)
			if tt.code == rbac.CodePermissionDenied {
				checkDenied(t, "CheckPlatform", err, rbac.UsersRead)
			}
		})
	}
}

func TestCheckPlatformPermissions(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	admin := testworld.As(ctx, w.User(t, rbac.AdminRole))
	creator := testworld.As(ctx, w.User(t, rbac.ProjectCreatorRole))
	// admin holds every platform permission, the restricted roles.manage
	// included. project-creator holds projects.create only.
	for _, p := range rbac.InScope(rbac.ScopePlatform) {
		if err := w.RBAC.CheckPlatform(admin, p); err != nil {
			t.Errorf("admin: CheckPlatform(%s): %v", p, err)
		}
		err := w.RBAC.CheckPlatform(creator, p)
		if p == rbac.ProjectsCreate {
			if err != nil {
				t.Errorf("project-creator: CheckPlatform(%s): %v", p, err)
			}
		} else {
			checkDenied(t, "project-creator: CheckPlatform("+string(p)+")", err, p)
		}
	}
}

func TestChecksSeeChangesAtTheNextCheck(t *testing.T) {
	w := testworld.New(t)
	u := w.User(t)
	ctx := testworld.As(t.Context(), u)

	checkDenied(t, "before the grant", w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate), rbac.ProjectsCreate)
	w.Grant(t, u, rbac.ProjectCreatorRole)
	if err := w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate); err != nil {
		t.Errorf("after the grant: %v", err)
	}
	w.Revoke(t, u, rbac.ProjectCreatorRole)
	checkDenied(t, "after the revoke", w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate), rbac.ProjectsCreate)
	w.Grant(t, u, rbac.AdminRole)
	if err := w.RBAC.CheckPlatform(ctx, rbac.RolesManage); err != nil {
		t.Errorf("after granting admin: %v", err)
	}
	w.SetStatus(t, u, users.Disabled)
	checkCode(t, "after disabling the user", w.RBAC.CheckPlatform(ctx, rbac.RolesManage), apperr.Unauthenticated, "unauthenticated")
}

func TestCacheServesUntilInvalidated(t *testing.T) {
	w := testworld.New(t)
	u := w.User(t)
	ctx := testworld.As(t.Context(), u)
	creator := roleNamed(t, w, rbac.ProjectCreatorRole)

	checkDenied(t, "before the grant", w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate), rbac.ProjectsCreate)
	// A grant that isn't followed by Invalidate isn't seen: the check
	// reads the cache.
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		return w.RBAC.GrantPlatformRole(ctx, q, u.ID, creator.ID, "")
	})
	checkDenied(t, "before the invalidation", w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate), rbac.ProjectsCreate)
	w.RBAC.Invalidate()
	if err := w.RBAC.CheckPlatform(ctx, rbac.ProjectsCreate); err != nil {
		t.Errorf("after the invalidation: %v", err)
	}
}

// A change that commits while a check loads the user's permissions, after
// the load read them, mustn't leave the cache with what the load read.
func TestCacheDropsLoadsThatRaceAnInvalidation(t *testing.T) {
	w := testworld.New(t)
	u := w.User(t)
	ctx := testworld.As(t.Context(), u)
	creator := roleNamed(t, w, rbac.ProjectCreatorRole)

	s := rbac.New(w.DB, w.Audit)
	granted := false
	rbac.AfterLoad(s, func() {
		if granted {
			return
		}
		granted = true
		write(t, w, func(ctx context.Context, q *queries.Queries) error {
			return s.GrantPlatformRole(ctx, q, u.ID, creator.ID, "")
		})
		s.Invalidate()
	})
	// The load read the permissions before the grant.
	checkDenied(t, "the check that raced the grant", s.CheckPlatform(ctx, rbac.ProjectsCreate), rbac.ProjectsCreate)
	if err := s.CheckPlatform(ctx, rbac.ProjectsCreate); err != nil {
		t.Errorf("the next check: %v, want the grant seen", err)
	}
}

// EffectiveIn reads through the caller's transaction, which sees what it
// wrote before, and never from the cache.
func TestEffectiveInReadsTheTransaction(t *testing.T) {
	w := testworld.New(t)
	u := w.User(t)
	creator := roleNamed(t, w, rbac.ProjectCreatorRole)
	if e, err := w.RBAC.Resolve(t.Context(), u.ID); err != nil || e.HasPlatform(rbac.ProjectsCreate) {
		t.Fatalf("Resolve before the grant = %q, %v, want nothing", e.Platform(), err)
	}
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		if err := w.RBAC.GrantPlatformRole(ctx, q, u.ID, creator.ID, ""); err != nil {
			return err
		}
		e, err := w.RBAC.EffectiveIn(ctx, q, u.ID)
		if err != nil {
			return err
		}
		if !e.HasPlatform(rbac.ProjectsCreate) {
			t.Errorf("EffectiveIn in the transaction of the grant holds %q, want %s", e.Platform(), rbac.ProjectsCreate)
		}
		return nil
	})
	// The grant isn't followed by Invalidate, so the cache still serves
	// what it had.
	if e, err := w.RBAC.Resolve(t.Context(), u.ID); err != nil || e.HasPlatform(rbac.ProjectsCreate) {
		t.Fatalf("Resolve after the grant = %q, %v, want the cache's nothing", e.Platform(), err)
	}
	if e, err := w.RBAC.EffectiveIn(t.Context(), w.DB.Read(), u.ID); err != nil || !e.HasPlatform(rbac.ProjectsCreate) {
		t.Errorf("EffectiveIn after the grant = %q, %v, want %s", e.Platform(), err, rbac.ProjectsCreate)
	}
}

func TestSensitiveDenialsAreAudited(t *testing.T) {
	w := testworld.New(t)
	owner := w.User(t)
	projectID := w.Project(t, owner)
	u := w.User(t)
	w.Bind(t, projectID, u, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), u)
	events := func() []audit.Entry {
		t.Helper()
		entries, err := w.Audit.List(t.Context(), audit.Filter{}, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}

	checkDenied(t, "project.delete", w.RBAC.CheckProject(ctx, rbac.ProjectDelete, projectID), rbac.ProjectDelete)
	got := events()
	if len(got) != 1 {
		t.Fatalf("the audit log has %d events, want the denial", len(got))
	}
	e := got[0]
	var details map[string]any
	if err := json.Unmarshal(e.Details, &details); err != nil {
		t.Fatal(err)
	}
	if e.Action != audit.AuthzDenied || e.Outcome != audit.Denied || e.ProjectID != projectID ||
		e.Actor != (audit.Actor{Type: audit.ActorUser, ID: u.ID, Email: u.Email}) ||
		!maps.Equal(details, map[string]any{"permission": "project.delete"}) {
		t.Errorf("the denial was recorded as %+v, details %s", e, e.Details)
	}

	// Ordinary denials record nothing, in either scope, and nor does a
	// check in a project that the user doesn't see, which isn't a denial.
	checkDenied(t, "users.manage", w.RBAC.CheckPlatform(ctx, rbac.UsersManage), rbac.UsersManage)
	checkDenied(t, "servers.delete", w.RBAC.CheckProject(ctx, rbac.ServersDelete, projectID), rbac.ServersDelete)
	checkCode(t, "another project", w.RBAC.CheckProject(ctx, rbac.ProjectDelete, w.Project(t, owner)),
		apperr.NotFound, "project_not_found")
	if got := events(); len(got) != 1 {
		t.Errorf("the audit log has %d events, want the first denial only", len(got))
	}

	// When the denial can't be recorded, the check fails as an internal
	// error, not as a denial.
	bad := testworld.As(t.Context(), users.User{ID: "not-an-id", Email: "bad@mylab.test"})
	err := rbac.Deny(bad, w.RBAC, rbac.ProjectDelete, projectID)
	if _, ok := errors.AsType[*apperr.Error](err); ok || err == nil {
		t.Errorf("a denial that isn't recorded: %v, want an internal error", err)
	}
}

func TestCheckProjectPrincipals(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	owner := w.User(t)
	projectID := w.Project(t, owner)
	disabled := w.User(t)
	w.Bind(t, projectID, disabled, rbac.OwnerRole)
	w.SetStatus(t, disabled, users.Disabled)
	admin := w.User(t, rbac.AdminRole)
	unbound := w.User(t)
	missing := ids.New()

	tests := []struct {
		name      string
		ctx       context.Context
		projectID string
		kind      apperr.Kind
		code      string
	}{
		// The caller is checked before the project, so an anonymous
		// caller can't tell the projects that exist.
		{"anonymous", testworld.Anonymous(ctx), projectID, apperr.Unauthenticated, "unauthenticated"},
		{"anonymous, a missing project", testworld.Anonymous(ctx), missing, apperr.Unauthenticated, "unauthenticated"},
		{"the project's worker", testworld.AsWorker(ctx, projectID), projectID, apperr.Forbidden, "forbidden"},
		{"the project's join token", testworld.AsJoinToken(ctx, projectID), projectID, apperr.Forbidden, "forbidden"},
		{"disabled owner", testworld.As(ctx, disabled), projectID, apperr.Unauthenticated, "unauthenticated"},
		{"user without a binding", testworld.As(ctx, unbound), projectID, apperr.NotFound, "project_not_found"},
		{"owner, a missing project", testworld.As(ctx, owner), missing, apperr.NotFound, "project_not_found"},
		{"admin, a missing project", testworld.As(ctx, admin), missing, apperr.NotFound, "project_not_found"},
		{"owner", testworld.As(ctx, owner), projectID, 0, ""},
		{"admin without a binding", testworld.As(ctx, admin), projectID, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := w.RBAC.CheckProject(tt.ctx, rbac.ProjectRead, tt.projectID)
			if tt.code == "" {
				if err != nil {
					t.Errorf("CheckProject: %v, want nil", err)
				}
				return
			}
			checkCode(t, "CheckProject", err, tt.kind, tt.code)
		})
	}
}

func TestCheckProjectPermissions(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	creator := w.User(t)
	projectID := w.Project(t, creator)
	admin := w.User(t, rbac.AdminRole)
	// The viewer owns another project, which grants nothing in this one.
	viewer := w.User(t)
	w.Bind(t, projectID, viewer, rbac.ViewerRole)
	w.Project(t, viewer)
	// The seeded roles nest, so the union of two of them is one of them:
	// a custom role makes a union that's neither.
	custom := w.Role(t, rbac.ScopeProject, rbac.ServersDelete)
	both := w.User(t)
	w.Bind(t, projectID, both, rbac.ViewerRole, custom.Name)
	// A role without permissions shows the project, and grants nothing.
	bare := w.User(t)
	w.Bind(t, projectID, bare, w.Role(t, rbac.ScopeProject).Name)

	for _, p := range rbac.InScope(rbac.ScopeProject) {
		for _, tt := range []struct {
			name string
			u    users.User
			want bool
		}{
			// The creator holds owner, and admin acts as owner: both
			// hold every project permission, though owner stores none.
			{"creator", creator, true},
			{"admin", admin, true},
			{"viewer", viewer, slices.Contains(viewerPermissions, p)},
			{"viewer and custom", both, slices.Contains(viewerPermissions, p) || p == rbac.ServersDelete},
			{"empty role", bare, false},
		} {
			err := w.RBAC.CheckProject(testworld.As(ctx, tt.u), p, projectID)
			switch {
			case tt.want && err != nil:
				t.Errorf("%s: CheckProject(%s): %v", tt.name, p, err)
			case !tt.want:
				checkDenied(t, tt.name+": CheckProject("+string(p)+")", err, p)
			}
		}
	}
}

// A role stores permissions of its own scope only: the others, and those
// that aren't in the catalog, grant nothing, in either scope.
func TestEffectiveKeepsTheRolesScope(t *testing.T) {
	w := testworld.New(t)
	owner := w.User(t)
	projectID := w.Project(t, owner)
	u := w.User(t)
	w.Grant(t, u, w.Role(t, rbac.ScopePlatform, rbac.ProjectRead, rbac.UsersRead).Name)
	w.Bind(t, projectID, u, w.Role(t, rbac.ScopeProject, rbac.UsersManage, "servers.reboot", rbac.ServersRead).Name)

	e, err := w.RBAC.Resolve(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sorted(e.Platform()); !slices.Equal(got, []string{"users.read"}) {
		t.Errorf("the platform permissions are %v, want users.read", got)
	}
	if e.HasPlatform(rbac.ProjectRead) {
		t.Error("a platform role grants the project permission that it stores")
	}
	if e.HasProject(projectID, rbac.UsersManage) || e.HasProject(projectID, "servers.reboot") {
		t.Error("a project role grants the permission of another scope, or not in the catalog, that it stores")
	}
	if !e.HasProject(projectID, rbac.ServersRead) || !e.SeesProject(projectID) {
		t.Error("the project role grants nothing")
	}

	// An admin holds every project permission, and no platform one, in
	// every project, which they see.
	a, err := w.RBAC.Resolve(t.Context(), w.User(t, rbac.AdminRole).ID)
	if err != nil {
		t.Fatal(err)
	}
	other := ids.New()
	if !a.SeesProject(other) || !a.HasProject(other, rbac.ProjectDelete) || a.HasProject(other, rbac.UsersRead) {
		t.Errorf("an admin sees %v, holds project.delete %v and users.read %v in a project, want true, true, false",
			a.SeesProject(other), a.HasProject(other, rbac.ProjectDelete), a.HasProject(other, rbac.UsersRead))
	}
	if e.SeesProject(other) {
		t.Error("a user sees a project in which they hold no role")
	}
}

// Bindings are cached like the platform ones. A deleted project is gone at
// once, though, even while the cache holds the bindings that went with it.
func TestCheckProjectSeesChanges(t *testing.T) {
	w := testworld.New(t)
	owner := w.User(t)
	projectID := w.Project(t, owner)
	u := w.User(t)
	ctx := testworld.As(t.Context(), u)
	viewer := roleNamed(t, w, rbac.ViewerRole)

	checkCode(t, "before the binding", w.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID),
		apperr.NotFound, "project_not_found")
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		return w.RBAC.GrantProjectRole(ctx, q, projectID, u.ID, viewer.ID, owner.ID)
	})
	checkCode(t, "before the invalidation", w.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID),
		apperr.NotFound, "project_not_found")
	w.RBAC.Invalidate()
	if err := w.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		t.Errorf("after the invalidation: %v", err)
	}
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		return q.DeleteProject(ctx, projectID)
	})
	checkCode(t, "after the project's deletion", w.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID),
		apperr.NotFound, "project_not_found")
}

// Holds answers as CheckProject does for a request of the user's, for every
// project permission, without recording anything: not even the denial of a
// sensitive permission, which CheckProject audits. A user who isn't
// active, or doesn't exist, holds nothing, and nor does anyone in a project
// that they don't see, or that doesn't exist.
func TestHolds(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	creator := w.User(t)
	projectID, other := w.Project(t, creator), w.Project(t, creator)
	admin := w.User(t, rbac.AdminRole)
	viewer := w.User(t)
	w.Bind(t, projectID, viewer, rbac.ViewerRole)
	disabled := w.User(t)
	w.Bind(t, projectID, disabled, rbac.OwnerRole)
	w.SetStatus(t, disabled, users.Disabled)
	ghost := users.User{ID: ids.New(), Email: "ghost@mylab.test"}
	auditEvents := func() int {
		t.Helper()
		entries, err := w.Audit.List(ctx, audit.Filter{}, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := auditEvents()

	all := func(rbac.Permission) bool { return true }
	none := func(rbac.Permission) bool { return false }
	cases := []struct {
		name      string
		u         users.User
		projectID string
		holds     func(rbac.Permission) bool
	}{
		{"creator", creator, projectID, all},
		{"admin without a binding", admin, projectID, all},
		{"viewer", viewer, projectID, func(p rbac.Permission) bool { return slices.Contains(viewerPermissions, p) }},
		{"viewer, another project", viewer, other, none},
		{"disabled owner", disabled, projectID, none},
		{"user who doesn't exist", ghost, projectID, none},
		{"admin, a missing project", admin, ids.New(), none},
	}
	for _, c := range cases {
		for _, p := range rbac.InScope(rbac.ScopeProject) {
			if got, err := w.RBAC.Holds(ctx, c.u.ID, p, c.projectID); err != nil || got != c.holds(p) {
				t.Errorf("%s: Holds(%s) = %v, %v, want %v", c.name, p, got, err, c.holds(p))
			}
		}
	}
	if n := auditEvents() - before; n != 0 {
		t.Errorf("Holds recorded %d audit events, want none", n)
	}
	for _, c := range cases {
		for _, p := range rbac.InScope(rbac.ScopeProject) {
			if err := w.RBAC.CheckProject(testworld.As(ctx, c.u), p, c.projectID); (err == nil) != c.holds(p) {
				t.Errorf("%s: CheckProject(%s) = %v, but Holds = %v", c.name, p, err, c.holds(p))
			}
		}
	}
	// What makes the check above meaningful: among the permissions that
	// Holds denied were sensitive ones, whose denial CheckProject audits.
	if auditEvents() == before {
		t.Error("CheckProject recorded no denial either")
	}

	// Like CheckProject, it sees a change at the next call, and a deleted
	// project is gone at once, even while the cache holds its bindings.
	u := w.User(t)
	holds := func() bool {
		t.Helper()
		ok, err := w.RBAC.Holds(ctx, u.ID, rbac.ProjectRead, other)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	w.Bind(t, other, u, rbac.ViewerRole)
	if !holds() {
		t.Error("after the binding, Holds = false")
	}
	w.Unbind(t, other, u, rbac.ViewerRole)
	if holds() {
		t.Error("after the unbinding, Holds = true")
	}
	w.Bind(t, other, u, rbac.ViewerRole)
	write(t, w, func(ctx context.Context, q *queries.Queries) error {
		return q.DeleteProject(ctx, other)
	})
	if holds() {
		t.Error("after the project's deletion, Holds = true")
	}
}

// A check of a permission that isn't in the catalog, or of the wrong
// scope, is a bug in the master: an internal error, never a denial.
func TestCheckRejectsMisuse(t *testing.T) {
	w := testworld.New(t)
	admin := w.User(t, rbac.AdminRole)
	ctx := testworld.As(t.Context(), admin)
	holds := func(_ bool, err error) error { return err }
	for name, err := range map[string]error{
		"unknown permission":                    w.RBAC.CheckPlatform(ctx, "servers.reboot"),
		"project permission, platform":          w.RBAC.CheckPlatform(ctx, rbac.ServersRead),
		"platform permission, project":          w.RBAC.CheckProject(ctx, rbac.UsersRead, ids.New()),
		"project permission, no project":        w.RBAC.CheckProject(ctx, rbac.ServersRead, ""),
		"Holds, unknown permission":             holds(w.RBAC.Holds(ctx, admin.ID, "servers.reboot", ids.New())),
		"Holds, platform permission":            holds(w.RBAC.Holds(ctx, admin.ID, rbac.UsersRead, ids.New())),
		"Holds, project permission, no project": holds(w.RBAC.Holds(ctx, admin.ID, rbac.ServersRead, "")),
	} {
		if _, ok := errors.AsType[*apperr.Error](err); ok || err == nil {
			t.Errorf("%s: %v, want an internal error", name, err)
		}
	}
}
