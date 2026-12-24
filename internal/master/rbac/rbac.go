// Package rbac is the master's authorization (DESIGN §7): the permission
// catalog, the roles, the platform and project role bindings, the seeding
// of the default roles at startup, and the permission check, with its cache
// of the users' effective permissions.
//
// Every service operation starts with the check for its permission
// (DESIGN §3): CheckPlatform for a platform permission, CheckProject for a
// project one. The check takes the principal from the request that the
// context carries (package request). A user who authenticated with a
// personal access token holds only what both they and the token allow
// (LATER-01). Anonymous callers get a 401, workers
// and join tokens a 403, and users who aren't active a 401. A project that
// doesn't exist, or that the user doesn't see, is a 404 project_not_found.
// A user who lacks the permission gets a 403 permission_denied, and the
// denial of a sensitive permission is recorded in the audit log as
// authz.denied.
//
// Effective permissions are cached per user. Every change to roles, role
// permissions, bindings or a user's status is followed by Invalidate, once
// its transaction commits, so that the next check sees it.
package rbac

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// Service checks permissions, and stores roles and role bindings. It's safe
// for concurrent use.
type Service struct {
	db    *store.DB
	audit *audit.Recorder
	users *users.Service
	now   func() time.Time
	// load reads a user's effective permissions from the database:
	// loadEffective, which tests wrap.
	load func(ctx context.Context, userID string) (Effective, error)

	mu sync.Mutex
	// generation counts the invalidations. A cache entry loaded at an
	// older generation is stale.
	generation uint64
	// cache holds the users' effective permissions, by user ID.
	cache map[string]cacheEntry
	// invalidationHooks run after each Invalidate.
	invalidationHooks []func()
}

// cacheEntry is a user's effective permissions, and the generation that
// was current when they were loaded.
type cacheEntry struct {
	generation uint64
	effective  Effective
}

// New returns a Service of the roles in db, which records denials with
// recorder.
func New(db *store.DB, recorder *audit.Recorder) *Service {
	s := &Service{
		db:    db,
		audit: recorder,
		users: users.NewService(),
		now:   time.Now,
		cache: map[string]cacheEntry{},
	}
	s.load = s.loadEffective
	return s
}

// Effective is what a user may do: their status, whether they hold the
// built-in admin role, the platform permissions that their platform roles
// grant, and the permissions that their roles grant in each project in
// which they hold one.
type Effective struct {
	// Status is the user's status. Only active users pass a check.
	Status users.Status
	// Admin is whether the user holds the built-in admin role, which holds
	// every platform permission, restricted ones included, and acts as
	// owner in every project. It's false for an admin who authenticated
	// with a personal access token, whose permissions and projects are
	// listed instead (LATER-01).
	Admin bool
	// platform is the union of the permissions of the user's platform
	// roles. projects holds, by project ID, the union of the permissions
	// of the user's roles in each project in which they hold one: every
	// project permission for owner. projectRoles holds, by project ID, the
	// names of those roles, sorted. They're shared by the copies of the
	// Effective, and never change.
	platform     set
	projects     map[string]set
	projectRoles map[string][]string
}

// HasPlatform reports whether the user holds the platform permission p.
func (e Effective) HasPlatform(p Permission) bool {
	if e.Admin {
		def, ok := Lookup(p)
		return ok && def.Scope == ScopePlatform
	}
	return e.platform.has(p)
}

// Platform returns the platform permissions that the user holds, in catalog
// order: every one for an admin.
func (e Effective) Platform() []Permission {
	if e.Admin {
		return InScope(ScopePlatform)
	}
	return e.platform.sorted()
}

// SeesProject reports whether the user sees the project with the ID: whether
// they hold a role in it, or admin. It doesn't know whether the project
// exists, which CheckProject checks.
func (e Effective) SeesProject(projectID string) bool {
	_, ok := e.projects[projectID]
	return e.Admin || ok
}

// HasProject reports whether the user holds the project permission p in the
// project with the ID: every one for an admin, who acts as owner in every
// project. It doesn't know whether the project exists, which CheckProject
// checks.
func (e Effective) HasProject(projectID string, p Permission) bool {
	if e.Admin {
		def, ok := Lookup(p)
		return ok && def.Scope == ScopeProject
	}
	return e.projects[projectID].has(p)
}

// Project returns the project permissions that the user holds in the
// project with the ID, in catalog order: every one for an admin. It doesn't
// know whether the project exists.
func (e Effective) Project(projectID string) []Permission {
	if e.Admin {
		return InScope(ScopeProject)
	}
	return e.projects[projectID].sorted()
}

// ProjectsWith returns the IDs of the projects in which the user holds a
// role that grants the project permission p, sorted: none for an admin, who
// holds it in every project without a role, which HasProject says.
func (e Effective) ProjectsWith(p Permission) []string {
	var out []string
	for id, ps := range e.projects {
		if ps.has(p) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// ProjectRoles returns the names of the roles that the user holds in the
// project with the ID, sorted. An admin who holds none there acts as owner
// without holding it: they get none.
func (e Effective) ProjectRoles(projectID string) []string {
	return slices.Clone(e.projectRoles[projectID])
}

// Resolve returns the effective permissions of the user with the ID, from
// the cache when they were loaded since the last Invalidate. A user who
// doesn't exist is users.ErrNotFound.
func (s *Service) Resolve(ctx context.Context, userID string) (Effective, error) {
	s.mu.Lock()
	generation := s.generation
	entry, ok := s.cache[userID]
	s.mu.Unlock()
	if ok && entry.generation == generation {
		return entry.effective, nil
	}

	e, err := s.load(ctx, userID)
	if err != nil {
		return Effective{}, err
	}
	// A change that committed during the load, and invalidated, may have
	// made what it read stale: it's cached only when the generation is
	// still the one that was current before the load.
	s.mu.Lock()
	if s.generation == generation {
		s.cache[userID] = cacheEntry{generation: generation, effective: e}
	}
	s.mu.Unlock()
	return e, nil
}

// loadEffective reads the effective permissions of the user with the ID, in
// one statement, so that they're consistent.
func (s *Service) loadEffective(ctx context.Context, userID string) (Effective, error) {
	return effectiveOf(ctx, s.db.Read(), userID)
}

// EffectiveIn returns the effective permissions of the user with the ID,
// read through q, the queries of the caller's transaction, and never from
// the cache: for a check of someone other than the caller that must agree
// with what the transaction writes next, such as the inviter's right to
// give the roles of an invite when it's accepted. A user who doesn't exist
// is users.ErrNotFound.
func (s *Service) EffectiveIn(ctx context.Context, q *queries.Queries, userID string) (Effective, error) {
	return effectiveOf(ctx, q, userID)
}

// effectiveOf reads the effective permissions of the user with the ID
// through q, in one statement, so that they're consistent.
func effectiveOf(ctx context.Context, q *queries.Queries, userID string) (Effective, error) {
	rows, err := q.ListUserGrants(ctx, userID)
	if err != nil {
		return Effective{}, err
	}
	if len(rows) == 0 {
		return Effective{}, users.ErrNotFound
	}
	e := Effective{
		Status:       users.Status(rows[0].Status),
		platform:     set{},
		projects:     map[string]set{},
		projectRoles: map[string][]string{},
	}
	for _, r := range rows {
		if r.RoleName == nil {
			continue // no platform roles
		}
		// The role is a platform one, unless it's bound in a project. The
		// built-in roles store no permissions: admin's are the platform's,
		// and owner's every project permission.
		builtin := Kind(deref(r.RoleKind)) == Builtin
		scope, granted := ScopePlatform, e.platform
		if r.ProjectID != nil {
			scope, granted = ScopeProject, e.projects[*r.ProjectID]
			if granted == nil {
				granted = set{}
				e.projects[*r.ProjectID] = granted
			}
			// A role has a row for each permission that it stores.
			if names := e.projectRoles[*r.ProjectID]; !slices.Contains(names, *r.RoleName) {
				e.projectRoles[*r.ProjectID] = append(names, *r.RoleName)
			}
			if builtin && *r.RoleName == OwnerRole {
				for _, p := range builtinPermissions(ScopeProject) {
					granted[p] = struct{}{}
				}
			}
		} else if builtin && *r.RoleName == AdminRole {
			e.Admin = true
		}
		if r.Permission == nil {
			continue
		}
		// A permission that a newer master removed from the catalog
		// grants nothing.
		if def, ok := Lookup(Permission(*r.Permission)); ok && def.Scope == scope {
			granted[def.Name] = struct{}{}
		}
	}
	for _, names := range e.projectRoles {
		slices.Sort(names)
	}
	return e, nil
}

// Invalidate makes every cached effective permission stale, so that the
// next check of each user reads them again. Every change to roles, role
// permissions, bindings or a user's status calls it once its transaction
// commits: called before, a check between the call and the commit could
// cache what's about to change.
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.generation++
	clear(s.cache)
	hooks := s.invalidationHooks
	s.mu.Unlock()
	for _, h := range hooks {
		h()
	}
}

// AddInvalidationHook adds h to the hooks that Invalidate runs, after the
// cache is stale, in the order of their addition: a service that acts on
// behalf of users, such as GitOps' bindings (GIT-01), learns that someone
// may have lost a permission. A hook must be quick and must not block, nor
// check permissions itself.
func (s *Service) AddInvalidationHook(h func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidationHooks = append(s.invalidationHooks, h)
}

// The errors of the check, besides permission_denied.
var (
	// errNoCredential is an anonymous principal.
	errNoCredential = apperr.New(apperr.Unauthenticated, "unauthenticated",
		"the operation requires a bearer token")
	// errInactive is a user who isn't active, or doesn't exist. Disabling
	// or removing a user revokes their sessions too, so this is a second
	// line.
	errInactive = apperr.New(apperr.Unauthenticated, "unauthenticated",
		"the user isn't active")
	// ErrProjectNotFound is a project that doesn't exist, or that the
	// caller can't see.
	ErrProjectNotFound = apperr.New(apperr.NotFound, "project_not_found", "the project doesn't exist")
)

// CodePermissionDenied is the code of the error for a user who lacks a
// permission, a 403 whose details name the permission.
const CodePermissionDenied = "permission_denied"

// CheckPlatform checks that the principal of the request that ctx carries
// holds the platform permission p. It returns nil when they do, and
// otherwise an application error:
//   - unauthenticated, a 401, for an anonymous principal, and for a user
//     who isn't active or doesn't exist;
//   - forbidden, a 403, for a worker or a join token;
//   - permission_denied, a 403 whose details name p, for a user without p.
//     The denial of a sensitive permission is recorded as authz.denied.
//
// A p that isn't a platform permission of the catalog is a programming
// error, which isn't an application error. The check records denials in a
// transaction of its own, so it never runs inside a write transaction:
// it's the first thing that an operation does.
func (s *Service) CheckPlatform(ctx context.Context, p Permission) error {
	def, err := checkScope(p, ScopePlatform)
	if err != nil {
		return err
	}
	e, err := s.resolveCaller(ctx)
	if err != nil {
		return err
	}
	if e.HasPlatform(p) {
		return nil
	}
	return s.deny(ctx, def, "")
}

// CheckProject checks that the principal of the request that ctx carries
// holds the project permission p in the project with the ID (DESIGN §7.3),
// with the errors of CheckPlatform, and ErrProjectNotFound, a 404, for a
// project that doesn't exist or that the user doesn't see: one in which
// they hold no role. An admin sees every project, and acts as owner in
// each. The user's permissions in the project are the union of those of
// their roles in it, where owner holds every project permission.
//
// Visibility is checked before the permission, so a project that the user
// doesn't see is never a 403, and the caller is checked before the
// project, so that an anonymous caller doesn't learn which projects exist.
func (s *Service) CheckProject(ctx context.Context, p Permission, projectID string) error {
	def, err := checkScope(p, ScopeProject)
	if err != nil {
		return err
	}
	if projectID == "" {
		return errors.New("rbac: CheckProject needs a project ID")
	}
	e, err := s.resolveCaller(ctx)
	if err != nil {
		return err
	}
	if err := s.checkSees(ctx, e, projectID); err != nil {
		return err
	}
	if e.HasProject(projectID, p) {
		return nil
	}
	return s.deny(ctx, def, projectID)
}

// checkSees returns nil when the user whose effective permissions are e
// sees the project with the ID, and it exists, and otherwise
// ErrProjectNotFound.
func (s *Service) checkSees(ctx context.Context, e Effective, projectID string) error {
	if !e.SeesProject(projectID) {
		return ErrProjectNotFound
	}
	// The bindings of a deleted project go with it, but the cache may
	// hold them until the deletion invalidates it.
	exists, err := s.db.Read().ProjectExists(ctx, projectID)
	if err != nil {
		return err
	}
	if !exists {
		return ErrProjectNotFound
	}
	return nil
}

// Holds reports whether the user with the ID holds the project permission p
// in the project with the ID. It answers as CheckProject would for a
// request of theirs, without the side effects: it records no audit event,
// not even for a sensitive permission, so it's for the checks that the user
// didn't ask for, such as whether a stream may send them an event (DESIGN
// §7.3). A user who isn't active, or doesn't exist, holds nothing, and so
// does anyone in a project that they don't see or that doesn't exist.
//
// A p that isn't a project permission of the catalog, or an empty project
// ID, is a programming error.
func (s *Service) Holds(ctx context.Context, userID string, p Permission, projectID string) (bool, error) {
	if _, err := checkScope(p, ScopeProject); err != nil {
		return false, err
	}
	if projectID == "" {
		return false, errors.New("rbac: Holds needs a project ID")
	}
	e, err := s.Resolve(ctx, userID)
	if apperr.Is(err, apperr.NotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if e.Status != users.Active || !e.HasProject(projectID, p) {
		return false, nil
	}
	// As in checkSees: the cache may hold the bindings of a project that
	// was deleted, until the deletion invalidates it.
	return s.db.Read().ProjectExists(ctx, projectID)
}

// Caller returns the effective permissions of the principal of the request
// that ctx carries, who must be an active user, with the errors of
// CheckPlatform for any other. It's the check of the operations open to
// every signed-in user, such as listing the projects that they see. For a
// user who authenticated with a personal access token, they're limited to
// what the token allows (LATER-01), as every check of the caller is.
func (s *Service) Caller(ctx context.Context) (Effective, error) {
	return s.resolveCaller(ctx)
}

// checkScope returns the definition of p, and an error unless it's a
// permission of the catalog of the scope.
func checkScope(p Permission, scope Scope) (Definition, error) {
	def, ok := Lookup(p)
	if !ok {
		return def, fmt.Errorf("rbac: check of %q, which isn't a permission of the catalog", p)
	}
	if def.Scope != scope {
		return def, fmt.Errorf("rbac: check of the %s permission %s in the %s scope", def.Scope, p, scope)
	}
	return def, nil
}

// resolveCaller returns the effective permissions of the request's
// principal, limited to what their personal access token allows when they
// authenticated with one, or the error for a principal that isn't an
// active user.
func (s *Service) resolveCaller(ctx context.Context) (Effective, error) {
	p := request.FromContext(ctx).Principal
	switch p.Kind {
	case request.User:
	case request.Anonymous:
		return Effective{}, errNoCredential
	default:
		return Effective{}, apperr.New(apperr.Forbidden, "forbidden",
			"the operation isn't available to a "+strings.ReplaceAll(p.Kind.String(), "_", " "))
	}
	e, err := s.Resolve(ctx, p.ID)
	if apperr.Is(err, apperr.NotFound) {
		return Effective{}, errInactive
	}
	if err != nil {
		return Effective{}, err
	}
	if e.Status != users.Active {
		return Effective{}, errInactive
	}
	if p.Token != nil {
		return s.narrow(ctx, e, p.Token)
	}
	return e, nil
}

// narrow returns e, a user's effective permissions, limited to what their
// personal access token t allows (LATER-01): of the user's platform
// permissions, those that t names; and of the projects that the user sees,
// those that t allows, each with those of the user's permissions there
// that t names. A project that t allows and the user sees stays visible,
// even when t names none of their permissions there: so a token is
// refused there with a 403, and in the other projects with a 404.
//
// The result never holds admin, even for an admin: it lists the
// permissions and the projects that an admin's token holds, every project
// that t allows, so that no check that reads Admin lets a token past its
// limits.
func (s *Service) narrow(ctx context.Context, e Effective, t *request.Token) (Effective, error) {
	out := Effective{
		Status:       e.Status,
		platform:     set{},
		projects:     map[string]set{},
		projectRoles: map[string][]string{},
	}
	for _, p := range e.Platform() {
		if t.Allows(string(p)) {
			out.platform[p] = struct{}{}
		}
	}
	var seen []string
	if e.Admin {
		all, err := s.db.Read().ListProjectIDs(ctx)
		if err != nil {
			return Effective{}, fmt.Errorf("rbac: list the projects of an admin's token: %w", err)
		}
		seen = all
	} else {
		for id := range e.projects {
			seen = append(seen, id)
		}
	}
	for _, id := range seen {
		if !t.AllowsProject(id) {
			continue
		}
		granted := set{}
		for _, p := range e.Project(id) {
			if t.Allows(string(p)) {
				granted[p] = struct{}{}
			}
		}
		out.projects[id] = granted
		if roles := e.projectRoles[id]; roles != nil {
			out.projectRoles[id] = roles
		}
	}
	return out, nil
}

// ResolveAs returns the effective permissions of the principal p, a user,
// as Resolve does, limited to what their personal access token allows when
// they authenticated with one (LATER-01). It's for the checks that act for
// a principal whose request has begun already, such as each event that a
// stream sends: a user who isn't active, or doesn't exist, is as Resolve
// returns them.
func (s *Service) ResolveAs(ctx context.Context, p request.Principal) (Effective, error) {
	e, err := s.Resolve(ctx, p.ID)
	if err != nil || p.Token == nil || e.Status != users.Active {
		return e, err
	}
	return s.narrow(ctx, e, p.Token)
}

// HoldsAs is Holds for the principal p, a user, limited to what their
// personal access token allows when they authenticated with one (LATER-01):
// for the checks that act for the request's own principal without
// refusing it, such as whether a stream may send them an event, or whether
// they see everyone's commands. It records nothing, as Holds doesn't.
func (s *Service) HoldsAs(ctx context.Context, p request.Principal, perm Permission, projectID string) (bool, error) {
	if p.Token != nil {
		if _, err := checkScope(perm, ScopeProject); err != nil {
			return false, err
		}
		if !p.Token.Allows(string(perm)) || !p.Token.AllowsProject(projectID) {
			return false, nil
		}
	}
	return s.Holds(ctx, p.ID, perm, projectID)
}

// deny returns the permission_denied error for def, after recording the
// denial in the audit log when def is sensitive. When the record fails, it
// returns that error instead, which is an internal one: the operation is
// refused either way, and no denial of a sensitive permission goes
// unrecorded silently.
func (s *Service) deny(ctx context.Context, def Definition, projectID string) error {
	if def.Sensitive {
		err := s.audit.RecordNow(ctx, audit.Event{
			Action:    audit.AuthzDenied,
			Outcome:   audit.Denied,
			ProjectID: projectID,
			Details:   audit.Details{"permission": string(def.Name)},
		})
		if err != nil {
			return fmt.Errorf("rbac: record the denial of %s: %w", def.Name, err)
		}
	}
	return apperr.New(apperr.Forbidden, CodePermissionDenied,
		"the operation requires the permission "+string(def.Name)).
		WithDetails(apperr.Detail{Location: "permission", Message: string(def.Name)})
}
