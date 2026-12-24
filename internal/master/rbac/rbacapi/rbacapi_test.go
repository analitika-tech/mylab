package rbacapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/rbac/rbacapi"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API with the authorization operations, authenticated with
// sessions, and the world of its services.
type server struct {
	t        *testing.T
	h        http.Handler
	w        *testworld.World
	sessions *auth.Service
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	rbacapi.RegisterRBAC(a, w.RBAC)
	return &server{t: t, h: a, w: w, sessions: sessions}
}

// signIn returns the token of a new session of the user.
func (s *server) signIn(u users.User) string {
	s.t.Helper()
	var tok string
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return tok
}

// send serves a request with the bearer token, unless it's "", and the
// body, unless it's nil: JSON, or the bytes of a json.RawMessage.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	b, ok := body.(json.RawMessage)
	if !ok && body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(b))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)
	return rec
}

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
}

// problem is the part of a problem that the tests check.
type problem struct {
	Code   string `json:"code"`
	Errors []struct {
		Location string `json:"location"`
		Message  string `json:"message"`
	} `json:"errors"`
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, whose errors are at the locations, when there are
// any.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, locations ...string) {
	t.Helper()
	var p problem
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	if len(locations) == 0 {
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location)
	}
	if !slices.Equal(got, locations) {
		t.Errorf("%s: the errors are at %q, want %q", what, got, locations)
	}
}

// keys returns the sorted keys of the JSON object of a response's body.
func keys(t *testing.T, what string, rec *httptest.ResponseRecorder, status int) []string {
	t.Helper()
	var fields map[string]json.RawMessage
	decode(t, what, rec, status, &fields)
	return slices.Sorted(maps.Keys(fields))
}

// rolePage is a page of GET /api/v1/roles.
type rolePage struct {
	Items      []rbacapi.Role `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}

// The tags of the requests, which huma checks before the service, say
// what the service checks.
func TestRequestTags(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[rbacapi.CreateRoleRequest](), reflect.TypeFor[rbacapi.ReplaceRoleRequest]()} {
		name, _ := typ.FieldByName("Name")
		if got := name.Tag.Get("pattern"); got != rbac.RoleNamePattern {
			t.Errorf("the name of a %s has the pattern %q, want %q", typ.Name(), got, rbac.RoleNamePattern)
		}
		description, _ := typ.FieldByName("Description")
		if got, want := description.Tag.Get("maxLength"), strconv.Itoa(rbac.MaxRoleDescriptionLength); got != want {
			t.Errorf("the description of a %s has the maximum length %q, want %s", typ.Name(), got, want)
		}
	}
}

func TestPermissions(t *testing.T) {
	s := newServer(t)
	tok := s.signIn(s.w.User(t))

	var page struct {
		Items      []rbacapi.Permission `json:"items"`
		NextCursor *string              `json:"next_cursor"`
	}
	decode(t, "listing the permissions", s.send(http.MethodGet, rbacapi.PermissionsPath, tok, nil), http.StatusOK, &page)
	var want []rbacapi.Permission
	for _, d := range rbac.Catalog() {
		want = append(want, rbacapi.Permission{Name: d.Name, Scope: d.Scope, Description: d.Description,
			Sensitive: d.Sensitive, Restricted: d.Restricted})
	}
	if !slices.Equal(page.Items, want) || page.NextCursor != nil {
		t.Errorf("the permissions are %+v, next %v, want the catalog in one page", page.Items, page.NextCursor)
	}
	checkProblem(t, "listing the permissions anonymously", s.send(http.MethodGet, rbacapi.PermissionsPath, "", nil),
		http.StatusUnauthorized, "unauthenticated")
}

func TestMyPermissions(t *testing.T) {
	s := newServer(t)
	admin, member, stranger := s.w.User(t, rbac.AdminRole), s.w.User(t), s.w.User(t, rbac.ProjectCreatorRole)
	project := s.w.Project(t, admin)
	s.w.Bind(t, project, member, rbac.ViewerRole)
	asAdmin, asMember, asStranger := s.signIn(admin), s.signIn(member), s.signIn(stranger)
	in := func(projectID string) string { return rbacapi.MePermissionsPath + "?project_id=" + projectID }

	// Without a project, the body has no project.
	rec := s.send(http.MethodGet, rbacapi.MePermissionsPath, asStranger, nil)
	if got := keys(t, "getting a creator's permissions", rec, http.StatusOK); !slices.Equal(got, []string{"is_admin", "platform"}) {
		t.Errorf("a creator's permissions have the fields %q", got)
	}
	var p rbacapi.MyPermissions
	decode(t, "getting a creator's permissions", rec, http.StatusOK, &p)
	if p.IsAdmin || !slices.Equal(p.Platform, []rbac.Permission{rbac.ProjectsCreate}) || p.Project != nil {
		t.Errorf("a creator's permissions are %+v", p)
	}
	rec = s.send(http.MethodGet, rbacapi.MePermissionsPath, asMember, nil)
	if !strings.Contains(rec.Body.String(), `"platform":[]`) {
		t.Errorf("a member's permissions are %s, want an empty platform list", rec.Body)
	}

	// With one, it has the caller's roles and permissions there: none and
	// every one for an admin who doesn't hold a role in it.
	s.w.Unbind(t, project, admin, rbac.OwnerRole)
	rec = s.send(http.MethodGet, in(project), asAdmin, nil)
	if got := keys(t, "getting an admin's permissions in a project", rec, http.StatusOK); !slices.Equal(got,
		[]string{"is_admin", "platform", "project"}) {
		t.Errorf("an admin's permissions in a project have the fields %q", got)
	}
	decode(t, "getting an admin's permissions in a project", rec, http.StatusOK, &p)
	if !p.IsAdmin || !slices.Equal(p.Platform, rbac.InScope(rbac.ScopePlatform)) || p.Project == nil ||
		p.Project.ProjectID != project || p.Project.Roles == nil || len(p.Project.Roles) != 0 ||
		!slices.Equal(p.Project.Permissions, rbac.InScope(rbac.ScopeProject)) {
		t.Errorf("an admin's permissions in a project are %+v %+v", p, p.Project)
	}
	decode(t, "getting a member's permissions in their project", s.send(http.MethodGet, in(project), asMember, nil),
		http.StatusOK, &p)
	if p.IsAdmin || len(p.Platform) != 0 || p.Project == nil || !slices.Equal(p.Project.Roles, []string{rbac.ViewerRole}) ||
		!slices.Equal(p.Project.Permissions, roleNamed(t, s, asAdmin, rbac.ViewerRole).Permissions) {
		t.Errorf("a member's permissions in their project are %+v %+v", p, p.Project)
	}

	// A project that the caller doesn't see isn't found.
	checkProblem(t, "getting the permissions in a project that the caller doesn't see",
		s.send(http.MethodGet, in(project), asStranger, nil), http.StatusNotFound, "project_not_found")
}

// roleNamed returns the role called name, as the user of the token lists
// it.
func roleNamed(t *testing.T, s *server, tok, name string) rbacapi.Role {
	t.Helper()
	var page rolePage
	decode(t, "listing the roles", s.send(http.MethodGet, rbacapi.RolesPath+"?limit=200", tok, nil), http.StatusOK, &page)
	for _, r := range page.Items {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("there's no role called %s", name)
	return rbacapi.Role{}
}

func TestRoles(t *testing.T) {
	s := newServer(t)
	admin, creator, member := s.w.User(t, rbac.AdminRole), s.w.User(t, rbac.ProjectCreatorRole), s.w.User(t)
	asAdmin, asCreator := s.signIn(admin), s.signIn(creator)
	project := s.w.Project(t, creator)
	path := func(r rbacapi.Role) string { return rbacapi.RolesPath + "/" + r.ID }
	body := map[string]any{
		"name":        "deployer",
		"description": "Deploys the stacks.",
		"scope":       "project",
		"permissions": []string{"deployments.create", "project.read"},
	}

	// A creator may not create roles.
	checkProblem(t, "creating a role as a creator", s.send(http.MethodPost, rbacapi.RolesPath, asCreator, body),
		http.StatusForbidden, rbac.CodePermissionDenied, "permission")

	// An admin may: the creation is a 201 with the role.
	rec := s.send(http.MethodPost, rbacapi.RolesPath, asAdmin, body)
	if got := keys(t, "creating a role", rec, http.StatusCreated); !slices.Equal(got, []string{"created_at", "created_by",
		"description", "id", "kind", "name", "permissions", "scope", "updated_at", "updated_by"}) {
		t.Errorf("a role has the fields %q", got)
	}
	var deployer rbacapi.Role
	decode(t, "creating a role", rec, http.StatusCreated, &deployer)
	if deployer.Name != "deployer" || deployer.Description != "Deploys the stacks." || deployer.Scope != rbac.ScopeProject ||
		deployer.Kind != rbac.Custom || deployer.CreatedBy == nil || *deployer.CreatedBy != admin.ID ||
		deployer.UpdatedBy == nil || *deployer.UpdatedBy != admin.ID ||
		!slices.Equal(deployer.Permissions, []rbac.Permission{rbac.ProjectRead, rbac.DeploymentsCreate}) {
		t.Errorf("the created role is %+v", deployer)
	}
	var got rbacapi.Role
	decode(t, "getting the created role", s.send(http.MethodGet, path(deployer), asAdmin, nil), http.StatusOK, &got)
	if !got.CreatedAt.Equal(deployer.CreatedAt) || got.ID != deployer.ID || !slices.Equal(got.Permissions, deployer.Permissions) {
		t.Errorf("the role is %+v, want %+v", got, deployer)
	}

	// The requests at fault, and their codes.
	with := func(key string, value any) map[string]any {
		b := maps.Clone(body)
		b["name"] = "other"
		b[key] = value
		return b
	}
	for _, c := range []struct {
		what      string
		body      any
		status    int
		code      string
		locations []string
	}{
		{"a bad name", with("name", "Deployer"), http.StatusUnprocessableEntity, "validation_failed", []string{"body.name"}},
		{"no scope", with("scope", nil), http.StatusUnprocessableEntity, "validation_failed", []string{"body.scope"}},
		{"another scope", with("scope", "team"), http.StatusUnprocessableEntity, "validation_failed", []string{"body.scope"}},
		{"no permissions", with("permissions", []string{}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.permissions"}},
		{"null permissions", with("permissions", nil), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.permissions"}},
		{"a repeated permission", with("permissions", []string{"project.read", "project.read"}),
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.permissions"}},
		{"a long description", with("description", strings.Repeat("é", 1001)), http.StatusUnprocessableEntity,
			"validation_failed", []string{"body.description"}},
		{"an unknown permission", with("permissions", []string{"project.read", "logs.write"}),
			http.StatusUnprocessableEntity, rbac.CodeUnknownPermission, []string{"body.permissions[1]"}},
		{"a platform permission", with("permissions", []string{"project.read", "users.read"}),
			http.StatusUnprocessableEntity, rbac.CodePermissionScopeMismatch, []string{"body.permissions[1]"}},
		{"a restricted permission", map[string]any{"name": "other", "scope": "platform", "permissions": []string{"roles.manage"}},
			http.StatusUnprocessableEntity, rbac.CodePermissionRestricted, []string{"body.permissions[0]"}},
		{"no project.read", with("permissions", []string{"logs.read"}), http.StatusUnprocessableEntity,
			rbac.CodeProjectReadRequired, []string{"body.permissions"}},
		{"a taken name", body, http.StatusConflict, "role_name_taken", []string{"body.name"}},
	} {
		checkProblem(t, "creating a role with "+c.what, s.send(http.MethodPost, rbacapi.RolesPath, asAdmin, c.body),
			c.status, c.code, c.locations...)
	}
	// The description's limit counts characters, not bytes.
	rec = s.send(http.MethodPost, rbacapi.RolesPath, asAdmin, with("description", strings.Repeat("é", 1000)))
	if rec.Code != http.StatusCreated {
		t.Errorf("creating a role with a description of 1,000 characters = %d %s", rec.Code, rec.Body)
	}

	// The scope selects the roles, and the built-in ones show their
	// permissions. Seeded roles were created by no one.
	var page rolePage
	decode(t, "listing the platform roles", s.send(http.MethodGet, rbacapi.RolesPath+"?scope=platform", asAdmin, nil),
		http.StatusOK, &page)
	var names []string
	for _, r := range page.Items {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{rbac.AdminRole, rbac.ProjectCreatorRole}) || page.NextCursor != nil {
		t.Errorf("the platform roles are %q, next %v", names, page.NextCursor)
	}
	if admin := page.Items[0]; admin.Kind != rbac.Builtin || admin.CreatedBy != nil || admin.UpdatedBy != nil ||
		!slices.Equal(admin.Permissions, rbac.InScope(rbac.ScopePlatform)) {
		t.Errorf("the admin role is %+v", admin)
	}
	checkProblem(t, "listing the roles of another scope", s.send(http.MethodGet, rbacapi.RolesPath+"?scope=team", asAdmin, nil),
		http.StatusUnprocessableEntity, "validation_failed", "query.scope")

	// The roles come in pages, which the cursors chain.
	var all, paged rolePage
	decode(t, "listing the roles", s.send(http.MethodGet, rbacapi.RolesPath+"?limit=200", asAdmin, nil), http.StatusOK, &all)
	query := "?limit=3"
	for range 10 {
		var page rolePage
		decode(t, "listing a page of the roles", s.send(http.MethodGet, rbacapi.RolesPath+query, asAdmin, nil),
			http.StatusOK, &page)
		paged.Items = append(paged.Items, page.Items...)
		if page.NextCursor == nil {
			break
		}
		query = "?limit=3&cursor=" + *page.NextCursor
	}
	if len(all.Items) != 8 || !slices.EqualFunc(paged.Items, all.Items, func(a, b rbacapi.Role) bool { return a.ID == b.ID }) {
		t.Errorf("by pages of 3, there are %d roles, want the %d of one page, in order", len(paged.Items), len(all.Items))
	}
	// Every signed-in user reads the roles, as an admin does.
	var creatorPage rolePage
	decode(t, "listing the roles as a creator", s.send(http.MethodGet, rbacapi.RolesPath+"?limit=200", asCreator, nil),
		http.StatusOK, &creatorPage)
	if !slices.EqualFunc(creatorPage.Items, all.Items, func(a, b rbacapi.Role) bool { return a.ID == b.ID }) {
		t.Errorf("a creator lists %d roles, want the admin's %d", len(creatorPage.Items), len(all.Items))
	}
	var creatorRole rbacapi.Role
	decode(t, "getting a role as a creator", s.send(http.MethodGet, path(all.Items[0]), asCreator, nil), http.StatusOK, &creatorRole)
	if creatorRole.ID != all.Items[0].ID {
		t.Errorf("a creator gets the role %s, want %s", creatorRole.ID, all.Items[0].ID)
	}
	checkProblem(t, "getting a role that doesn't exist", s.send(http.MethodGet, rbacapi.RolesPath+"/"+ids.New(), asAdmin, nil), http.StatusNotFound, "role_not_found")

	// The replacement changes the name, the description and the
	// permissions, never the scope, and never a built-in role.
	replacement := map[string]any{"name": "shipper", "description": "Ships the stacks.",
		"permissions": []string{"project.read", "stacks.read"}}
	var replaced rbacapi.Role
	decode(t, "replacing the role", s.send(http.MethodPut, path(deployer), asAdmin, replacement), http.StatusOK, &replaced)
	if replaced.Name != "shipper" || replaced.Description != "Ships the stacks." || replaced.Scope != rbac.ScopeProject ||
		!slices.Equal(replaced.Permissions, []rbac.Permission{rbac.ProjectRead, rbac.StacksRead}) {
		t.Errorf("the replaced role is %+v", replaced)
	}
	// Without a description, the role has none.
	delete(replacement, "description")
	decode(t, "replacing the role without a description", s.send(http.MethodPut, path(deployer), asAdmin, replacement),
		http.StatusOK, &replaced)
	if replaced.Name != "shipper" || replaced.Description != "" {
		t.Errorf("replaced without a description, the role is %+v", replaced)
	}
	replacement["scope"] = "platform"
	checkProblem(t, "moving the role to the platform", s.send(http.MethodPut, path(deployer), asAdmin, replacement),
		http.StatusUnprocessableEntity, "scope_immutable", "body.scope")
	owner := roleNamed(t, s, asAdmin, rbac.OwnerRole)
	checkProblem(t, "replacing owner", s.send(http.MethodPut, path(owner), asAdmin,
		map[string]any{"name": "owner", "permissions": owner.Permissions}), http.StatusConflict, "role_immutable")
	checkProblem(t, "deleting owner", s.send(http.MethodDelete, path(owner), asAdmin, nil),
		http.StatusConflict, "role_immutable")
	checkProblem(t, "replacing a role as a creator", s.send(http.MethodPut, path(deployer), asCreator,
		map[string]any{"name": "shipper", "permissions": []string{"project.read"}}), http.StatusForbidden, rbac.CodePermissionDenied)

	// A bound role can't be deleted until it's unbound.
	s.w.Bind(t, project, member, "shipper")
	rec = s.send(http.MethodDelete, path(deployer), asAdmin, nil)
	checkProblem(t, "deleting a bound role", rec, http.StatusConflict, rbac.CodeRoleInUse,
		"platform_bindings", "project_bindings", "pending_invites")
	var p problem
	if json.Unmarshal(rec.Body.Bytes(), &p) != nil || len(p.Errors) != 3 ||
		p.Errors[0].Message != "0" || p.Errors[1].Message != "1" || p.Errors[2].Message != "0" {
		t.Errorf("deleting a bound role = %s, want the counts 0, 1 and 0", rec.Body)
	}
	checkProblem(t, "deleting a role as a creator", s.send(http.MethodDelete, path(deployer), asCreator, nil),
		http.StatusForbidden, rbac.CodePermissionDenied)
	s.w.Unbind(t, project, member, "shipper")
	if rec := s.send(http.MethodDelete, path(deployer), asAdmin, nil); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("deleting the unbound role = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "getting the deleted role", s.send(http.MethodGet, path(deployer), asAdmin, nil),
		http.StatusNotFound, "role_not_found")
}
