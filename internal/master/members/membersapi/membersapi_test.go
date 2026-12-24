package membersapi_test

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
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/members"
	"github.com/analitika-tech/mylab/internal/master/members/membersapi"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API with the members operations, authenticated with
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
	membersapi.RegisterMembers(a, members.New(w.DB, w.RBAC, w.Audit))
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

// checkProblem fails the test unless the response is a problem with the
// status and the code, with the errors, each "location: message", when any
// are given.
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
	if len(errs) == 0 {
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

// path returns the path of the members of the project, or, with a user's
// ID, of that member.
func path(projectID string, userID ...string) string {
	return strings.Join(append([]string{strings.Replace(membersapi.MembersPath, "{project_id}", projectID, 1)},
		userID...), "/")
}

// roles returns the body of a request that sets the roles with the IDs.
func roles(roleIDs ...string) map[string][]string {
	return map[string][]string{"role_ids": append([]string{}, roleIDs...)}
}

// roleID returns the ID of the role called name.
func roleID(t *testing.T, w *testworld.World, name string) string {
	t.Helper()
	r, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// page is a page of GET /api/v1/projects/{project_id}/members.
type page struct {
	Items      []membersapi.Member `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

// userIDs returns the user IDs of the members.
func userIDs(ms []membersapi.Member) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.UserID)
	}
	return out
}

// The tags of the requests, which huma checks before the service, say what
// the service checks.
func TestRequestTags(t *testing.T) {
	f, _ := reflect.TypeFor[membersapi.SetMemberRolesRequest]().FieldByName("RoleIDs")
	if got, want := f.Tag.Get("maxItems"), strconv.Itoa(members.MaxRoles); got != want {
		t.Errorf("role_ids holds at most %q items, want %s", got, want)
	}
	if f.Tag.Get("minItems") != "1" || f.Tag.Get("uniqueItems") != "true" {
		t.Errorf("role_ids has the tags %q, want 1 item at least, each once", f.Tag)
	}
}

// The acceptance criteria of RBAC-03, over HTTP.
func TestMembers(t *testing.T) {
	s := newServer(t)
	owner, maintainer, u, manager := s.w.User(t), s.w.User(t), s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	viewerRole, err := s.w.RBAC.RoleByName(t.Context(), s.w.DB.Read(), rbac.ViewerRole)
	if err != nil {
		t.Fatal(err)
	}
	// The manager holds members.manage and viewer's permissions, but not
	// operator's deployments.create.
	s.w.Bind(t, p, manager, s.w.Role(t, rbac.ScopeProject,
		append(slices.Clone(viewerRole.Permissions), rbac.MembersManage)...).Name)
	asOwner, asMaintainer, asUser, asManager := s.signIn(owner), s.signIn(maintainer), s.signIn(u), s.signIn(manager)
	viewer, operator, ownerRole := viewerRole.ID, roleID(t, s.w, rbac.OperatorRole), roleID(t, s.w, rbac.OwnerRole)

	// The user doesn't see the project until they hold a role in it.
	checkProblem(t, "the user listing the members before the grant", s.send(http.MethodGet, path(p), asUser, nil),
		http.StatusNotFound, "project_not_found")

	// A maintainer can't change roles: they lack members.manage.
	checkProblem(t, "a maintainer granting viewer", s.send(http.MethodPut, path(p, u.ID), asMaintainer, roles(viewer)),
		http.StatusForbidden, "permission_denied", "permission: members.manage")

	// An owner can grant operator. The response is the member.
	rec := s.send(http.MethodPut, path(p, u.ID), asOwner, roles(viewer, operator))
	var fields map[string]json.RawMessage
	decode(t, "the owner granting operator", rec, http.StatusOK, &fields)
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, []string{"display_name", "email", "roles", "status", "user_id"}) {
		t.Errorf("a member has the fields %q", got)
	}
	if string(fields["roles"]) != `[{"id":"`+operator+`","name":"operator"},{"id":"`+viewer+`","name":"viewer"}]` {
		t.Errorf("the member's roles are %s", fields["roles"])
	}
	var m membersapi.Member
	decode(t, "the owner granting operator", rec, http.StatusOK, &m)
	want := membersapi.Member{UserID: u.ID, Email: u.Email, DisplayName: u.DisplayName, Status: users.Active,
		Roles: []membersapi.MemberRole{{ID: operator, Name: rbac.OperatorRole}, {ID: viewer, Name: rbac.ViewerRole}}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("the member is %+v, want %+v", m, want)
	}

	// The grant applies from the user's next request: they see the
	// members, paginated by user ID.
	var all, first, second page
	decode(t, "the user listing the members", s.send(http.MethodGet, path(p), asUser, nil), http.StatusOK, &all)
	if got := userIDs(all.Items); !slices.Equal(got, []string{owner.ID, maintainer.ID, u.ID, manager.ID}) ||
		all.NextCursor != nil || !reflect.DeepEqual(all.Items[2], want) {
		t.Errorf("the members are %+v, next %v", all.Items, all.NextCursor)
	}
	decode(t, "the first page", s.send(http.MethodGet, path(p)+"?limit=3", asUser, nil), http.StatusOK, &first)
	if first.NextCursor == nil {
		t.Fatalf("the first page %+v has no next cursor", first)
	}
	decode(t, "the second page", s.send(http.MethodGet, path(p)+"?limit=3&cursor="+*first.NextCursor, asUser, nil),
		http.StatusOK, &second)
	if got := append(userIDs(first.Items), userIDs(second.Items)...); !slices.Equal(got, userIDs(all.Items)) ||
		second.NextCursor != nil {
		t.Errorf("the pages hold %q, then the next cursor %v", got, second.NextCursor)
	}

	// The manager can't grant operator, nor revoke maintainer, whose
	// permissions they lack. The errors name the roles.
	checkProblem(t, "the manager granting operator", s.send(http.MethodPut, path(p, s.w.User(t).ID), asManager,
		roles(operator)), http.StatusForbidden, "escalation_denied", "role: operator")
	checkProblem(t, "the manager making the maintainer an operator", s.send(http.MethodPut, path(p, maintainer.ID),
		asManager, roles(operator)), http.StatusForbidden, "escalation_denied", "role: maintainer", "role: operator")

	// The last owner can't be removed. Once a second owner is granted, they
	// can, and their next request no longer sees the project.
	checkProblem(t, "removing the last owner", s.send(http.MethodDelete, path(p, owner.ID), asOwner, nil),
		http.StatusConflict, "last_owner")
	decode(t, "granting a second owner", s.send(http.MethodPut, path(p, u.ID), asOwner, roles(ownerRole)),
		http.StatusOK, &m)
	rec = s.send(http.MethodDelete, path(p, owner.ID), asUser, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("the second owner removing the first = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "the removed owner listing the members", s.send(http.MethodGet, path(p), asOwner, nil),
		http.StatusNotFound, "project_not_found")

	// Each grant and revoke is in the audit log.
	entries, err := s.w.Audit.List(t.Context(), audit.Filter{ProjectID: p, ActionPrefix: "role_binding."}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range slices.Backward(entries) {
		var d struct {
			RoleID string `json:"role_id"`
		}
		if err := json.Unmarshal(e.Details, &d); err != nil {
			t.Fatal(err)
		}
		got = append(got, string(e.Action)+" "+e.TargetID+" "+d.RoleID)
	}
	if wantEvents := []string{
		"role_binding.granted " + u.ID + " " + operator,
		"role_binding.granted " + u.ID + " " + viewer,
		"role_binding.granted " + u.ID + " " + ownerRole,
		"role_binding.revoked " + u.ID + " " + operator,
		"role_binding.revoked " + u.ID + " " + viewer,
		"role_binding.revoked " + owner.ID + " " + ownerRole,
	}; !slices.Equal(got, wantEvents) {
		t.Errorf("the role_binding.* events are, oldest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wantEvents, "\n"))
	}
}

// The member endpoints of a project that the caller doesn't see answer
// 404, even about its members, and change nothing.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	s.w.Project(t, owner)
	theirs := s.w.Project(t, other)
	asOwner := s.signIn(owner)
	viewer := roleID(t, s.w, rbac.ViewerRole)

	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"listing the members", http.MethodGet, path(theirs), nil},
		{"setting a member's roles", http.MethodPut, path(theirs, other.ID), roles(viewer)},
		{"setting their own roles", http.MethodPut, path(theirs, owner.ID), roles(viewer)},
		{"removing a member", http.MethodDelete, path(theirs, other.ID), nil},
	} {
		checkProblem(t, r.what+" of another project", s.send(r.method, r.path, asOwner, r.body),
			http.StatusNotFound, "project_not_found")
	}
	bindings, err := s.w.DB.Read().ListProjectRoleBindings(t.Context(), theirs)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].UserID != other.ID {
		t.Errorf("the other project's bindings are %+v", bindings)
	}
}

// The problems of the operations: their statuses, codes and errors.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner, u, disabled := s.w.User(t), s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.SetStatus(t, disabled, users.Disabled)
	asOwner := s.signIn(owner)
	viewer, creator := roleID(t, s.w, rbac.ViewerRole), roleID(t, s.w, rbac.ProjectCreatorRole)
	tooMany := make([]string, members.MaxRoles+1)
	for i := range tooMany {
		tooMany[i] = ids.New()
	}

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the members anonymously", http.MethodGet, path(p), "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"setting no roles", http.MethodPut, path(p, u.ID), asOwner, roles(),
			http.StatusUnprocessableEntity, "validation_failed", nil},
		{"setting roles without a body", http.MethodPut, path(p, u.ID), asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"repeating a role", http.MethodPut, path(p, u.ID), asOwner, roles(viewer, viewer),
			http.StatusUnprocessableEntity, "validation_failed", nil},
		{"setting too many roles", http.MethodPut, path(p, u.ID), asOwner, roles(tooMany...),
			http.StatusUnprocessableEntity, "validation_failed", nil},
		{"setting a role that doesn't exist", http.MethodPut, path(p, u.ID), asOwner, roles(viewer, tooMany[0]),
			http.StatusNotFound, "role_not_found", []string{"body.role_ids[1]: isn't a role"}},
		{"setting a platform role", http.MethodPut, path(p, u.ID), asOwner, roles(creator),
			http.StatusUnprocessableEntity, "role_scope_mismatch", []string{"body.role_ids[0]: project-creator is a platform role"}},
		{"setting the roles of a user who doesn't exist", http.MethodPut, path(p, tooMany[0]), asOwner, roles(viewer),
			http.StatusNotFound, "user_not_found", nil},
		{"setting the roles of a disabled user", http.MethodPut, path(p, disabled.ID), asOwner, roles(viewer),
			http.StatusConflict, "user_not_active", nil},
		{"removing a user who isn't a member", http.MethodDelete, path(p, u.ID), asOwner, nil,
			http.StatusNotFound, "member_not_found", nil},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}
}
