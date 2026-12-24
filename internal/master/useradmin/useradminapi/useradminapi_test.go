package useradminapi_test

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
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/useradmin/useradminapi"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API with the operations of user administration,
// authenticated with sessions, and the world of its services.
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
	useradminapi.RegisterUsers(a, useradmin.New(w.DB, w.RBAC, sessions, pats.New(w.DB, w.RBAC, w.Audit, nil, nil, log), w.Audit))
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

// send serves a request with the bearer token, unless it's "", and the JSON
// of body, unless it's nil.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var b []byte
	if body != nil {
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

// checkNoContent fails the test unless the response is a 204 without a
// body.
func checkNoContent(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("%s = %d %s, want 204", what, rec.Code, rec.Body)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, and with exactly the errors, each "location:
// message": none when none are given.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location+": "+e.Message)
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are %q, want %q", what, got, errs)
	}
}

// userPath returns the path of the user with the ID, or of what the suffix
// names of theirs: "platform-roles" or "sessions".
func userPath(id string, suffix ...string) string {
	return strings.Join(append([]string{strings.Replace(useradminapi.UserPath, "{user_id}", id, 1)}, suffix...), "/")
}

// roles returns the body of a request that sets the roles with the IDs.
func roles(roleIDs ...string) map[string][]string {
	return map[string][]string{"role_ids": append([]string{}, roleIDs...)}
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

// page is a page of GET /api/v1/users.
type page struct {
	Items      []useradminapi.ManagedUser `json:"items"`
	NextCursor *string                    `json:"next_cursor"`
}

// list returns the IDs of the users of GET /api/v1/users with the query,
// and its next cursor, "" without one.
func (s *server) list(what, query, tok string) (userIDs []string, next string) {
	s.t.Helper()
	var p page
	decode(s.t, what, s.send(http.MethodGet, useradminapi.UsersPath+query, tok, nil), http.StatusOK, &p)
	userIDs = []string{}
	for _, u := range p.Items {
		userIDs = append(userIDs, u.ID)
	}
	if p.NextCursor != nil {
		next = *p.NextCursor
	}
	return userIDs, next
}

// The tags of the requests, which huma checks before the service, say what
// the service checks.
func TestRequestTags(t *testing.T) {
	f, _ := reflect.TypeFor[useradminapi.SetPlatformRolesRequest]().FieldByName("RoleIDs")
	if got, want := f.Tag.Get("maxItems"), strconv.Itoa(useradmin.MaxRoles); got != want {
		t.Errorf("role_ids holds at most %q items, want %s", got, want)
	}
	// An empty role_ids takes every platform role away.
	if _, ok := f.Tag.Lookup("minItems"); ok || f.Tag.Get("uniqueItems") != "true" {
		t.Errorf("role_ids has the tags %q, want any number of items, each once", f.Tag)
	}
	f, _ = reflect.TypeFor[useradminapi.UpdateUserRequest]().FieldByName("Status")
	if got := f.Tag.Get("enum"); got != string(users.Active)+","+string(users.Disabled) {
		t.Errorf("status is one of %q, want active or disabled", got)
	}
}

// The acceptance criteria of RBAC-05, over HTTP.
func TestUsers(t *testing.T) {
	s := newServer(t)
	w := s.w
	admin := w.User(t, rbac.AdminRole)
	reader := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	manager := w.User(t, w.Role(t, rbac.ScopePlatform, rbac.UsersRead, rbac.UsersManage).Name)
	u := w.User(t)
	p := w.Project(t, u)
	asAdmin, asManager, asU := s.signIn(admin), s.signIn(manager), s.signIn(u)
	ownerRole := role(t, w, rbac.OwnerRole)

	// A user of the list has the fields of the API's users, and their
	// platform roles; one user, also the projects in which they hold
	// roles.
	var list struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	decode(t, "listing the users", s.send(http.MethodGet, useradminapi.UsersPath, asAdmin, nil), http.StatusOK, &list)
	fields := []string{"created_at", "display_name", "email", "has_password", "id", "last_sign_in_at",
		"mfa_enabled", "platform_roles", "status"}
	if len(list.Items) != 3 {
		t.Fatalf("the list holds %d users, want 3", len(list.Items))
	}
	if got := slices.Sorted(maps.Keys(list.Items[0])); !slices.Equal(got, fields) {
		t.Errorf("a user of the list has the fields %q, want %q", got, fields)
	}
	if got, want := string(list.Items[0]["platform_roles"]),
		`[{"id":"`+role(t, w, rbac.AdminRole).ID+`","name":"admin"}]`; got != want {
		t.Errorf("the admin's platform roles are %s, want %s", got, want)
	}
	var one map[string]json.RawMessage
	decode(t, "getting the user", s.send(http.MethodGet, userPath(u.ID), asAdmin, nil), http.StatusOK, &one)
	if got, want := slices.Sorted(maps.Keys(one)), slices.Sorted(slices.Values(append(fields, "projects", "notes"))); !slices.Equal(got, want) {
		t.Errorf("a user has the fields %q, want %q", got, want)
	}
	if got, want := string(one["projects"]), `[{"project_id":"`+p+`","project_name":"Project 1","roles":[{"id":"`+
		ownerRole.ID+`","name":"owner"}]}]`; got != want {
		t.Errorf("the user's projects are %s, want %s", got, want)
	}

	// The list pages by ID, and filters by status and email prefix.
	all, next := s.list("listing the users", "", asManager)
	if !slices.Equal(all, []string{admin.ID, manager.ID, u.ID}) || next != "" {
		t.Errorf("the users are %q, then %q", all, next)
	}
	first, next := s.list("the first page", "?limit=2", asManager)
	second, last := s.list("the second page", "?limit=2&cursor="+next, asManager)
	if got := append(first, second...); !slices.Equal(got, all) || next == "" || last != "" {
		t.Errorf("the pages hold %q, then %q", got, last)
	}
	if got, _ := s.list("filtering by email", "?q=%20USER3@MyLab", asManager); !slices.Equal(got, []string{u.ID}) {
		t.Errorf("the users whose address starts with user3@mylab are %q", got)
	}

	// With one admin, disabling, removing and demoting them is a 409
	// last_admin.
	checkProblem(t, "disabling the only admin", s.send(http.MethodPatch, userPath(admin.ID), asAdmin,
		map[string]string{"status": "disabled"}), http.StatusConflict, "last_admin")
	checkProblem(t, "removing the only admin", s.send(http.MethodDelete, userPath(admin.ID), asAdmin, nil),
		http.StatusConflict, "last_admin")
	checkProblem(t, "demoting the only admin", s.send(http.MethodPut, userPath(admin.ID, "platform-roles"), asAdmin,
		roles()), http.StatusConflict, "last_admin")

	// A holder of users.manage who isn't an admin can't change an admin.
	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"renaming", http.MethodPatch, userPath(admin.ID), map[string]string{"display_name": "Mallory"}},
		{"disabling", http.MethodPatch, userPath(admin.ID), map[string]string{"status": "disabled"}},
		{"removing", http.MethodDelete, userPath(admin.ID), nil},
		{"demoting", http.MethodPut, userPath(admin.ID, "platform-roles"), roles()},
		{"revoking the sessions of", http.MethodDelete, userPath(admin.ID, "sessions"), nil},
	} {
		checkProblem(t, "the manager "+r.what+" the admin", s.send(r.method, r.path, asManager, r.body),
			http.StatusForbidden, "escalation_denied", "role: admin")
	}
	var got useradminapi.ManagedUserDetail
	decode(t, "getting the admin", s.send(http.MethodGet, userPath(admin.ID), asAdmin, nil), http.StatusOK, &got)
	if got.DisplayName != admin.DisplayName || got.Status != users.Active || len(got.PlatformRoles) != 1 {
		t.Errorf("the admin is %+v after the manager's changes", got)
	}

	// Disabling the user revokes their sessions: their next request is a
	// 401, rather than a 403 for their lack of permission, even once
	// they're enabled again.
	checkProblem(t, "the user listing the users", s.send(http.MethodGet, useradminapi.UsersPath, asU, nil),
		http.StatusForbidden, "permission_denied", "permission: users.read")
	decode(t, "the manager disabling the user", s.send(http.MethodPatch, userPath(u.ID), asManager,
		map[string]string{"status": "disabled"}), http.StatusOK, &got)
	if got.ID != u.ID || got.Status != users.Disabled {
		t.Errorf("the disabled user is %+v", got)
	}
	checkProblem(t, "the disabled user's next request", s.send(http.MethodGet, useradminapi.UsersPath, asU, nil),
		http.StatusUnauthorized, "unauthenticated")
	decode(t, "the manager enabling the user", s.send(http.MethodPatch, userPath(u.ID), asManager,
		map[string]string{"status": "active", "display_name": " Ada "}), http.StatusOK, &got)
	if got.Status != users.Active || got.DisplayName != "Ada" {
		t.Errorf("the enabled user is %+v", got)
	}
	checkProblem(t, "the enabled user's old session", s.send(http.MethodGet, useradminapi.UsersPath, asU, nil),
		http.StatusUnauthorized, "unauthenticated")

	// A platform role applies from the user's next request. An empty set
	// takes every role away.
	asU = s.signIn(u)
	decode(t, "granting the user a role", s.send(http.MethodPut, userPath(u.ID, "platform-roles"), asManager,
		roles(reader.ID)), http.StatusOK, &got)
	if want := []useradminapi.UserRole{{ID: reader.ID, Name: reader.Name}}; !reflect.DeepEqual(got.PlatformRoles, want) {
		t.Errorf("the user's platform roles are %+v, want %+v", got.PlatformRoles, want)
	}
	if got, _ := s.list("the user listing the users", "?status=active", asU); !slices.Equal(got, all) {
		t.Errorf("the user lists %q, want %q", got, all)
	}
	decode(t, "taking the user's roles away", s.send(http.MethodPut, userPath(u.ID, "platform-roles"), asManager,
		roles()), http.StatusOK, &got)
	if got.PlatformRoles == nil || len(got.PlatformRoles) != 0 {
		t.Errorf("the user's platform roles are %#v, want none", got.PlatformRoles)
	}
	checkProblem(t, "the user listing the users without the role", s.send(http.MethodGet, useradminapi.UsersPath, asU,
		nil), http.StatusForbidden, "permission_denied", "permission: users.read")

	// Revoking the user's sessions signs them out.
	checkNoContent(t, "revoking the user's sessions", s.send(http.MethodDelete, userPath(u.ID, "sessions"), asManager,
		nil))
	checkProblem(t, "the user's next request", s.send(http.MethodGet, useradminapi.UsersPath, asU, nil),
		http.StatusUnauthorized, "unauthenticated")

	// The user can't be removed while they're the project's last owner.
	checkProblem(t, "removing the project's last owner", s.send(http.MethodDelete, userPath(u.ID), asManager, nil),
		http.StatusConflict, "last_owner")
	checkProblem(t, "the admin removing the project's last owner", s.send(http.MethodDelete, userPath(u.ID), asAdmin,
		nil), http.StatusConflict, "last_owner", "project: "+p)
	w.Bind(t, p, admin, rbac.OwnerRole)
	checkNoContent(t, "removing the user", s.send(http.MethodDelete, userPath(u.ID), asManager, nil))
	decode(t, "getting the removed user", s.send(http.MethodGet, userPath(u.ID), asManager, nil), http.StatusOK, &got)
	if got.Status != users.Removed || len(got.PlatformRoles) != 0 || got.Projects == nil || len(got.Projects) != 0 {
		t.Errorf("the removed user is %+v", got)
	}
	if got, _ := s.list("listing the removed users", "?status=removed", asManager); !slices.Equal(got, []string{u.ID}) {
		t.Errorf("the removed users are %q", got)
	}
	checkProblem(t, "renaming the removed user", s.send(http.MethodPatch, userPath(u.ID), asManager,
		map[string]string{"display_name": "Ada"}), http.StatusConflict, "user_removed")

	// With a second admin, the first can go, once the project that they
	// now own alone has another owner.
	decode(t, "making the manager an admin", s.send(http.MethodPut, userPath(manager.ID, "platform-roles"), asAdmin,
		roles(role(t, w, rbac.AdminRole).ID)), http.StatusOK, &got)
	checkProblem(t, "removing the project's new last owner", s.send(http.MethodDelete, userPath(admin.ID), asManager,
		nil), http.StatusConflict, "last_owner", "project: "+p)
	w.Bind(t, p, manager, rbac.OwnerRole)
	checkNoContent(t, "removing an admin", s.send(http.MethodDelete, userPath(admin.ID), asManager, nil))
}

// The problems of the operations: their statuses, codes and errors.
func TestProblems(t *testing.T) {
	s := newServer(t)
	w := s.w
	admin, u, gone := w.User(t, rbac.AdminRole), w.User(t), w.User(t)
	w.User(t, rbac.AdminRole)
	w.SetStatus(t, gone, users.Removed)
	readerRole := w.Role(t, rbac.ScopePlatform, rbac.UsersRead)
	reader := w.User(t, readerRole.Name)
	asAdmin, asU, asReader := s.signIn(admin), s.signIn(u), s.signIn(reader)
	creator, viewer := role(t, w, rbac.ProjectCreatorRole).ID, role(t, w, rbac.ViewerRole).ID
	tooMany := make([]string, useradmin.MaxRoles+1)
	for i := range tooMany {
		tooMany[i] = ids.New()
	}
	unknown := tooMany[0]

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the users anonymously", http.MethodGet, useradminapi.UsersPath, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"listing the users without users.read", http.MethodGet, useradminapi.UsersPath, asU, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.read"}},
		{"listing the users of a status that isn't one", http.MethodGet, useradminapi.UsersPath + "?status=gone",
			asAdmin, nil, http.StatusUnprocessableEntity, "validation_failed",
			[]string{`query.status: expected value to be one of "active, disabled, removed"`}},
		{"listing with a cursor that the API didn't make", http.MethodGet, useradminapi.UsersPath + "?cursor=%21",
			asAdmin, nil, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"getting a user without users.read", http.MethodGet, userPath(admin.ID), asU, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.read"}},
		{"getting a user who doesn't exist", http.MethodGet, userPath(unknown), asAdmin, nil,
			http.StatusNotFound, "user_not_found", nil},
		{"updating a user without users.manage", http.MethodPatch, userPath(u.ID), asReader,
			map[string]string{"display_name": "Ada"}, http.StatusForbidden, "permission_denied",
			[]string{"permission: users.manage"}},
		{"updating a user without a body", http.MethodPatch, userPath(u.ID), asAdmin, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"setting the status removed", http.MethodPatch, userPath(u.ID), asAdmin, map[string]string{"status": "removed"},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{`body.status: expected value to be one of "active, disabled"`}},
		{"setting an empty display name", http.MethodPatch, userPath(u.ID), asAdmin,
			map[string]string{"display_name": " "}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.display_name: is empty"}},
		{"updating a user who doesn't exist", http.MethodPatch, userPath(unknown), asAdmin, map[string]string{},
			http.StatusNotFound, "user_not_found", nil},
		{"updating a removed user", http.MethodPatch, userPath(gone.ID), asAdmin, map[string]string{"status": "active"},
			http.StatusConflict, "user_removed", nil},
		{"disabling yourself", http.MethodPatch, userPath(admin.ID), asAdmin, map[string]string{"status": "disabled"},
			http.StatusConflict, "cannot_modify_self", nil},
		{"removing a user without users.manage", http.MethodDelete, userPath(u.ID), asReader, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.manage"}},
		{"removing yourself", http.MethodDelete, userPath(admin.ID), asAdmin, nil,
			http.StatusConflict, "cannot_modify_self", nil},
		{"removing a removed user", http.MethodDelete, userPath(gone.ID), asAdmin, nil,
			http.StatusConflict, "user_removed", nil},
		{"removing a user who doesn't exist", http.MethodDelete, userPath(unknown), asAdmin, nil,
			http.StatusNotFound, "user_not_found", nil},
		{"setting roles without users.manage", http.MethodPut, userPath(u.ID, "platform-roles"), asReader,
			roles(creator), http.StatusForbidden, "permission_denied", []string{"permission: users.manage"}},
		{"setting roles without a body", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"setting null roles", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin,
			map[string]any{"role_ids": nil}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.role_ids: expected array"}},
		{"repeating a role", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin, roles(creator, creator),
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.role_ids: expected array items to be unique"}},
		{"setting too many roles", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin, roles(tooMany...),
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.role_ids: expected array length <= 100"}},
		{"setting a role that doesn't exist", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin,
			roles(creator, unknown), http.StatusNotFound, "role_not_found", []string{"body.role_ids[1]: isn't a role"}},
		{"setting a project role", http.MethodPut, userPath(u.ID, "platform-roles"), asAdmin, roles(viewer),
			http.StatusUnprocessableEntity, "role_scope_mismatch", []string{"body.role_ids[0]: viewer is a project role"}},
		{"setting the roles of a user who doesn't exist", http.MethodPut, userPath(unknown, "platform-roles"), asAdmin,
			roles(creator), http.StatusNotFound, "user_not_found", nil},
		{"setting the roles of a removed user", http.MethodPut, userPath(gone.ID, "platform-roles"), asAdmin,
			roles(creator), http.StatusConflict, "user_removed", nil},
		{"revoking sessions without users.manage", http.MethodDelete, userPath(u.ID, "sessions"), asReader, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.manage"}},
		{"revoking the sessions of a user who doesn't exist", http.MethodDelete, userPath(unknown, "sessions"),
			asAdmin, nil, http.StatusNotFound, "user_not_found", nil},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}
	var got useradminapi.ManagedUserDetail
	decode(t, "getting the user", s.send(http.MethodGet, userPath(u.ID), asAdmin, nil), http.StatusOK, &got)
	if got.DisplayName != u.DisplayName || got.Status != users.Active || len(got.PlatformRoles) != 0 {
		t.Errorf("the user is %+v after the failed changes", got)
	}
}
