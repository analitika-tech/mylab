package rbac_test

import (
	"slices"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/testworld"
)

// A personal access token limits its user to the permissions that it
// names, and, with a list of projects, to those (LATER-01): every check of
// the caller applies the limits, a project outside them is a 404, and a
// permission outside them a 403.
func TestTokenLimitsTheChecks(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	a, b := w.Project(t, owner), w.Project(t, owner)

	// The owner's token for servers.read in A only.
	tok := testworld.AsToken(ctx, owner, []rbac.Permission{rbac.ServersRead}, a)
	if err := w.RBAC.CheckProject(tok, rbac.ServersRead, a); err != nil {
		t.Errorf("servers.read in A: %v", err)
	}
	checkDenied(t, "servers.create in A", w.RBAC.CheckProject(tok, rbac.ServersCreate, a), rbac.ServersCreate)
	if err := w.RBAC.CheckProject(tok, rbac.ServersRead, b); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("servers.read in B, outside the token's projects: %v, want project_not_found", err)
	}
	// Its user's platform permission isn't the token's.
	checkDenied(t, "projects.create", w.RBAC.CheckPlatform(tok, rbac.ProjectsCreate), rbac.ProjectsCreate)

	// Without a list of projects, it works in every project that its user
	// sees.
	everywhere := testworld.AsToken(ctx, owner, []rbac.Permission{rbac.ServersRead, rbac.ProjectsCreate})
	for _, p := range []string{a, b} {
		if err := w.RBAC.CheckProject(everywhere, rbac.ServersRead, p); err != nil {
			t.Errorf("servers.read without a list of projects: %v", err)
		}
	}
	if err := w.RBAC.CheckPlatform(everywhere, rbac.ProjectsCreate); err != nil {
		t.Errorf("projects.create, which the token names: %v", err)
	}

	// A token never allows more than its user holds now: once the owner
	// loses project_creator, the token that names projects.create is
	// refused it at the next check.
	w.Revoke(t, owner, rbac.ProjectCreatorRole)
	checkDenied(t, "projects.create after the role is gone", w.RBAC.CheckPlatform(everywhere, rbac.ProjectsCreate),
		rbac.ProjectsCreate)

	// Caller's effective permissions are the limited ones too.
	e, err := w.RBAC.Caller(tok)
	if err != nil {
		t.Fatal(err)
	}
	if e.SeesProject(b) || !e.SeesProject(a) || !slices.Equal(e.Project(a), []rbac.Permission{rbac.ServersRead}) {
		t.Errorf("Caller: sees A %v, B %v, permissions in A %v; want A alone, with servers.read",
			e.SeesProject(a), e.SeesProject(b), e.Project(a))
	}
}

// An admin's token holds what it names, in the projects that it allows,
// and never admin itself: a check that reads Admin sees an ordinary user.
func TestAdminTokenIsNotAdmin(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	admin := w.User(t, rbac.AdminRole)
	creator := w.User(t)
	a, b := w.Project(t, creator), w.Project(t, creator)

	e, err := w.RBAC.Caller(testworld.AsToken(ctx, admin, []rbac.Permission{rbac.ServersRead, rbac.UsersRead}, a))
	if err != nil {
		t.Fatal(err)
	}
	if e.Admin {
		t.Error("an admin's token holds admin")
	}
	if !e.HasPlatform(rbac.UsersRead) || e.HasPlatform(rbac.UsersManage) {
		t.Errorf("platform permissions %v, want users.read alone", e.Platform())
	}
	if !e.SeesProject(a) || e.SeesProject(b) || !e.HasProject(a, rbac.ServersRead) || e.HasProject(a, rbac.ServersCreate) {
		t.Errorf("sees A %v, B %v, permissions in A %v: want A alone, with servers.read", e.SeesProject(a),
			e.SeesProject(b), e.Project(a))
	}
	if got := e.ProjectsWith(rbac.ServersRead); !slices.Equal(got, []string{a}) {
		t.Errorf("ProjectsWith(servers.read) = %v, want A, which a check of admin would have answered with none", got)
	}

	// Without a list, every project, as for the admin.
	e, err = w.RBAC.Caller(testworld.AsToken(ctx, admin, []rbac.Permission{rbac.ServersRead}))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.ProjectsWith(rbac.ServersRead); !slices.Equal(got, slices.Sorted(slices.Values([]string{a, b}))) {
		t.Errorf("without a list, ProjectsWith(servers.read) = %v, want A and B", got)
	}
}

// HoldsAs and ResolveAs, for the checks that act for a request's
// principal without refusing it, apply its token's limits.
func TestHoldsAsAppliesTheToken(t *testing.T) {
	ctx := t.Context()
	w := testworld.New(t)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	tok := request.FromContext(testworld.AsToken(ctx, owner, []rbac.Permission{rbac.AlertsRead}, a)).Principal
	session := request.FromContext(testworld.As(ctx, owner)).Principal

	for _, c := range []struct {
		name    string
		p       request.Principal
		perm    rbac.Permission
		project string
		want    bool
	}{
		{"the token's permission in its project", tok, rbac.AlertsRead, a, true},
		{"the token's permission in another project", tok, rbac.AlertsRead, b, false},
		{"another permission of the owner", tok, rbac.WorkersRead, a, false},
		{"a session, the same permission", session, rbac.WorkersRead, a, true},
	} {
		got, err := w.RBAC.HoldsAs(ctx, c.p, c.perm, c.project)
		if err != nil || got != c.want {
			t.Errorf("%s: HoldsAs = %v, %v, want %v", c.name, got, err, c.want)
		}
	}
	e, err := w.RBAC.ResolveAs(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if e.SeesProject(b) || !e.HasProject(a, rbac.AlertsRead) || e.HasProject(a, rbac.WorkersRead) {
		t.Errorf("ResolveAs: %v in A, sees B %v", e.Project(a), e.SeesProject(b))
	}
}
