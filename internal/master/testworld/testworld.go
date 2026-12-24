// Package testworld gives tests a world to authorize in: a database of their
// own, seeded with the default roles as the master seeds it at startup, the
// services that authorization needs, and helpers that create users with
// platform roles, projects with their owners, project role bindings and
// custom roles, and act as the users.
package testworld

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// World is a test's database, seeded, with the services that use it.
type World struct {
	DB    *store.DB
	Audit *audit.Recorder
	Users *users.Service
	RBAC  *rbac.Service
	// Keyring holds the DEKs, under a random KEK. The platform DEK
	// exists, and each project that Project creates has one.
	Keyring *encryption.Keyring

	// users, projects and roles count what User, Project and Role
	// created, to name them.
	users, projects, roles int
}

// New returns a World with a migrated database of its own, in which the
// default roles are seeded.
func New(tb testing.TB) *World {
	tb.Helper()
	db := storetest.New(tb)
	recorder := audit.NewRecorder(db)
	kek := make([]byte, encryption.KeyLen)
	_, _ = rand.Read(kek) // crypto/rand.Read never returns an error
	keyring, err := encryption.New(db, slog.New(slog.DiscardHandler), secret.New(kek), nil)
	if err != nil {
		tb.Fatal(err)
	}
	if err := keyring.Init(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	w := &World{DB: db, Audit: recorder, Users: users.NewService(), RBAC: rbac.New(db, recorder), Keyring: keyring}
	if _, err := w.RBAC.Seed(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	return w
}

// User creates an active user who holds the platform roles, given by name,
// such as rbac.AdminRole, and returns them.
func (w *World) User(tb testing.TB, platformRoles ...string) users.User {
	tb.Helper()
	w.users++
	var u users.User
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		var err error
		u, err = w.Users.Create(ctx, q, users.NewUser{
			Email:       fmt.Sprintf("user%d@mylab.test", w.users),
			DisplayName: fmt.Sprintf("User %d", w.users),
		})
		if err != nil {
			return err
		}
		for _, name := range platformRoles {
			if err := w.grant(ctx, q, u.ID, name); err != nil {
				return err
			}
		}
		return nil
	})
	return u
}

// Grant grants the user the platform role called name.
func (w *World) Grant(tb testing.TB, u users.User, name string) {
	tb.Helper()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		return w.grant(ctx, q, u.ID, name)
	})
}

func (w *World) grant(ctx context.Context, q *queries.Queries, userID, name string) error {
	role, err := w.RBAC.RoleByName(ctx, q, name)
	if err != nil {
		return fmt.Errorf("the role %s: %w", name, err)
	}
	return w.RBAC.GrantPlatformRole(ctx, q, userID, role.ID, "")
}

// Revoke revokes the platform role called name from the user.
func (w *World) Revoke(tb testing.TB, u users.User, name string) {
	tb.Helper()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		role, err := w.RBAC.RoleByName(ctx, q, name)
		if err != nil {
			return fmt.Errorf("the role %s: %w", name, err)
		}
		return w.RBAC.RevokePlatformRole(ctx, q, u.ID, role.ID)
	})
}

// SetStatus sets the user's status.
func (w *World) SetStatus(tb testing.TB, u users.User, status users.Status) {
	tb.Helper()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		_, err := w.Users.SetStatus(ctx, q, u.ID, status)
		return err
	})
}

// Project creates a Swarm project, created by the user, who holds owner in
// it, and returns its ID. Like the projects that the master creates, it has
// a DEK.
func (w *World) Project(tb testing.TB, creator users.User) string {
	tb.Helper()
	return w.ProjectOf(tb, creator, "swarm")
}

// ProjectOf creates a project of the cluster type, swarm or kubernetes,
// whose cluster myLab forms, as Project does (K8S-01).
func (w *World) ProjectOf(tb testing.TB, creator users.User, clusterType string) string {
	tb.Helper()
	return w.project(tb, creator, clusterType, "formed")
}

// ConnectedProject creates a Kubernetes project whose cluster exists
// already, and is connected (K8S-11), as Project does.
func (w *World) ConnectedProject(tb testing.TB, creator users.User) string {
	tb.Helper()
	return w.project(tb, creator, "kubernetes", "connected")
}

// project creates a project of the cluster type and source, which the
// creator owns.
func (w *World) project(tb testing.TB, creator users.User, clusterType, clusterSource string) string {
	tb.Helper()
	w.projects++
	id := ids.New()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		_, err := q.CreateProject(ctx, queries.CreateProjectParams{
			ID:            id,
			Name:          fmt.Sprintf("Project %d", w.projects),
			ClusterType:   clusterType,
			ClusterSource: clusterSource,
			CreatedAt:     now,
			CreatedBy:     creator.ID,
			UpdatedAt:     now,
			UpdatedBy:     creator.ID,
		})
		if err != nil {
			return err
		}
		if err := w.Keyring.EnsureProjectKey(ctx, q, id); err != nil {
			return err
		}
		return w.bind(ctx, q, id, creator.ID, rbac.OwnerRole, creator.ID)
	})
	return id
}

// Bind grants the user the project roles, given by name, such as
// rbac.ViewerRole, in the project with the ID.
func (w *World) Bind(tb testing.TB, projectID string, u users.User, projectRoles ...string) {
	tb.Helper()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		for _, name := range projectRoles {
			if err := w.bind(ctx, q, projectID, u.ID, name, ""); err != nil {
				return err
			}
		}
		return nil
	})
}

// Unbind revokes the project roles, given by name, from the user in the
// project with the ID.
func (w *World) Unbind(tb testing.TB, projectID string, u users.User, projectRoles ...string) {
	tb.Helper()
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		for _, name := range projectRoles {
			role, err := w.RBAC.RoleByName(ctx, q, name)
			if err != nil {
				return fmt.Errorf("the role %s: %w", name, err)
			}
			if err := w.RBAC.RevokeProjectRole(ctx, q, projectID, u.ID, role.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *World) bind(ctx context.Context, q *queries.Queries, projectID, userID, name, grantedBy string) error {
	role, err := w.RBAC.RoleByName(ctx, q, name)
	if err != nil {
		return fmt.Errorf("the role %s: %w", name, err)
	}
	return w.RBAC.GrantProjectRole(ctx, q, projectID, userID, role.ID, grantedBy)
}

// Role creates a custom role of the scope that holds the permissions, and
// returns it. Like the roles that admins create, it can be bound by name.
func (w *World) Role(tb testing.TB, scope rbac.Scope, permissions ...rbac.Permission) rbac.Role {
	tb.Helper()
	w.roles++
	var role rbac.Role
	w.write(tb, func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		row, err := q.CreateRole(ctx, queries.CreateRoleParams{
			ID:        ids.New(),
			Name:      fmt.Sprintf("custom-%d", w.roles),
			Scope:     string(scope),
			Kind:      string(rbac.Custom),
			CreatedAt: now,
			UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		for _, p := range permissions {
			err := q.AddRolePermission(ctx, queries.AddRolePermissionParams{RoleID: row.ID, Permission: string(p)})
			if err != nil {
				return err
			}
		}
		role, err = w.RBAC.Role(ctx, q, row.ID)
		return err
	})
	return role
}

// write runs fn in a write transaction, fails the test when it fails, and
// then invalidates the cached permissions, as every change to roles,
// bindings or users does.
func (w *World) write(tb testing.TB, fn func(ctx context.Context, q *queries.Queries) error) {
	tb.Helper()
	if err := w.DB.WriteTx(tb.Context(), fn); err != nil {
		tb.Fatal(err)
	}
	w.RBAC.Invalidate()
}

// As returns a context of a request made by the user, signed in with a
// session.
func As(ctx context.Context, u users.User) context.Context {
	return AsSession(ctx, u, ids.New())
}

// AsSession returns a context of a request made by the user, signed in with
// the session with the ID.
func AsSession(ctx context.Context, u users.User, sessionID string) context.Context {
	return asPrincipal(ctx, request.Principal{
		Kind:      request.User,
		ID:        u.ID,
		Email:     u.Email,
		Method:    request.MethodSession,
		SessionID: sessionID,
	})
}

// AsToken returns a context of a request made by the user with a personal
// access token (LATER-01) that allows the permissions, in the projects with
// the IDs, or in every project when there are none. The token's ID is new,
// and it expires in a day.
func AsToken(ctx context.Context, u users.User, permissions []rbac.Permission, projectIDs ...string) context.Context {
	t := &request.Token{ID: ids.New(), ExpiresAt: time.Now().Add(24 * time.Hour)}
	for _, p := range permissions {
		t.Permissions = append(t.Permissions, string(p))
	}
	slices.Sort(t.Permissions)
	if len(projectIDs) > 0 {
		t.ProjectIDs = slices.Sorted(slices.Values(projectIDs))
	}
	return asPrincipal(ctx, request.Principal{
		Kind:   request.User,
		ID:     u.ID,
		Email:  u.Email,
		Method: request.MethodPAT,
		Token:  t,
	})
}

// Anonymous returns a context of a request without a credential.
func Anonymous(ctx context.Context) context.Context {
	return asPrincipal(ctx, request.Principal{})
}

// AsWorker returns a context of a request made by a worker of the project
// with the ID.
func AsWorker(ctx context.Context, projectID string) context.Context {
	return asPrincipal(ctx, request.Principal{
		Kind:      request.Worker,
		ID:        ids.New(),
		ProjectID: projectID,
		ServerID:  ids.New(),
	})
}

// AsJoinToken returns a context of a request made with a join token of the
// project with the ID.
func AsJoinToken(ctx context.Context, projectID string) context.Context {
	return asPrincipal(ctx, request.Principal{Kind: request.JoinToken, ID: ids.New(), ProjectID: projectID})
}

// AsPrincipal returns a context of a request made by p, such as a join
// token with its ID, from a fixed address, with a request ID of its own.
func AsPrincipal(ctx context.Context, p request.Principal) context.Context {
	return asPrincipal(ctx, p)
}

// asPrincipal returns a context of a request made by p, from a fixed
// address, with a request ID of its own.
func asPrincipal(ctx context.Context, p request.Principal) context.Context {
	return request.NewContext(ctx, request.Info{
		ID:        ids.New(),
		ClientIP:  netip.MustParseAddr("192.0.2.10"),
		UserAgent: "testworld",
		Principal: p,
	})
}
