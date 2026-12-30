package projectsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/projects/projectsapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API with the projects operations, authenticated with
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
	projectsapi.RegisterProjects(a, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit))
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
// status and the code.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
	}
}

// page is a page of GET /api/v1/projects.
type page struct {
	Items      []projectsapi.Project `json:"items"`
	NextCursor *string               `json:"next_cursor"`
}

// idsOf returns the IDs of the projects.
func idsOf(ps []projectsapi.Project) []string {
	ids := []string{}
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestProjects(t *testing.T) {
	s := newServer(t)
	creator := s.w.User(t, rbac.ProjectCreatorRole)
	viewer := s.w.User(t)
	stranger := s.w.User(t)
	admin := s.w.User(t, rbac.AdminRole)
	asCreator, asViewer, asStranger, asAdmin := s.signIn(creator), s.signIn(viewer), s.signIn(stranger), s.signIn(admin)

	// The creation is a 201 with the project, in the swarm cluster by
	// default.
	rec := s.send(http.MethodPost, projectsapi.ProjectsPath, asCreator,
		map[string]string{"name": "Payments", "description": "The payments team."})
	var fields map[string]any
	decode(t, "creating a project", rec, http.StatusCreated, &fields)
	keys := slices.Sorted(maps.Keys(fields))
	if want := []string{"cluster_kinds", "cluster_source", "cluster_type", "created_at", "created_by", "description", "id", "name", "server_exec", "updated_at", "updated_by"}; !slices.Equal(keys, want) {
		t.Errorf("the project has the fields %v, want %v", keys, want)
	}
	var p projectsapi.Project
	decode(t, "creating a project", rec, http.StatusCreated, &p)
	if p.Name != "Payments" || p.Description != "The payments team." || p.ClusterType != projects.Swarm ||
		p.CreatedBy != creator.ID || p.UpdatedBy != creator.ID || p.CreatedAt.IsZero() || !p.UpdatedAt.Equal(p.CreatedAt) {
		t.Errorf("the created project is %+v", p)
	}
	path := api.BasePath + "/projects/" + p.ID

	for _, tt := range []struct {
		name   string
		tok    string
		body   any
		status int
		code   string
	}{
		{"a connected Swarm", asCreator, map[string]string{"name": "ext", "cluster_source": "connected"},
			http.StatusUnprocessableEntity, "validation_failed"},
		{"another cluster source", asCreator, map[string]string{"name": "ext", "cluster_source": "imported"},
			http.StatusUnprocessableEntity, "validation_failed"},
		{"another cluster type", asCreator, map[string]string{"name": "nomad", "cluster_type": "nomad"},
			http.StatusUnprocessableEntity, "cluster_type_unsupported"},
		{"no name", asCreator, map[string]string{}, http.StatusUnprocessableEntity, "validation_failed"},
		{"a blank name", asCreator, map[string]string{"name": " "}, http.StatusUnprocessableEntity, "validation_failed"},
		{"a user without projects.create", asViewer, map[string]string{"name": "Payments"},
			http.StatusForbidden, rbac.CodePermissionDenied},
		{"anonymous", "", map[string]string{"name": "Payments"}, http.StatusUnauthorized, "unauthenticated"},
	} {
		checkProblem(t, "creating with "+tt.name, s.send(http.MethodPost, projectsapi.ProjectsPath, tt.tok, tt.body),
			tt.status, tt.code)
	}

	// A user sees the projects in which they hold a role: any other is a
	// 404. An admin sees and updates every project.
	s.w.Bind(t, p.ID, viewer, rbac.ViewerRole)
	for _, tok := range []string{asCreator, asViewer, asAdmin} {
		var got projectsapi.Project
		decode(t, "getting the project", s.send(http.MethodGet, path, tok, nil), http.StatusOK, &got)
		if !reflect.DeepEqual(got, p) {
			t.Errorf("the project is %+v, want %+v", got, p)
		}
	}
	checkProblem(t, "a stranger's get", s.send(http.MethodGet, path, asStranger, nil), http.StatusNotFound, "project_not_found")
	checkProblem(t, "anonymous get", s.send(http.MethodGet, path, "", nil), http.StatusUnauthorized, "unauthenticated")
	checkProblem(t, "a viewer's update", s.send(http.MethodPatch, path, asViewer, map[string]string{"name": "Billing"}),
		http.StatusForbidden, rbac.CodePermissionDenied)
	checkProblem(t, "a stranger's update", s.send(http.MethodPatch, path, asStranger, map[string]string{"name": "Billing"}),
		http.StatusNotFound, "project_not_found")
	checkProblem(t, "changing the cluster type", s.send(http.MethodPatch, path, asCreator, map[string]string{"cluster_type": "swarm"}),
		http.StatusUnprocessableEntity, "cluster_type_immutable")
	decode(t, "renaming", s.send(http.MethodPatch, path, asCreator, map[string]string{"name": "Billing"}), http.StatusOK, &p)
	if p.Name != "Billing" || p.Description != "The payments team." {
		t.Errorf("the renamed project is %+v", p)
	}
	decode(t, "the admin's update", s.send(http.MethodPatch, path, asAdmin, map[string]string{"description": ""}), http.StatusOK, &p)
	if p.Name != "Billing" || p.Description != "" || p.UpdatedBy != admin.ID {
		t.Errorf("the project that the admin updated is %+v", p)
	}

	// The list is filtered, in the order of the IDs, a page at a time.
	var more []string
	for _, name := range []string{"Payments", "Payments"} {
		var q projectsapi.Project
		decode(t, "the admin's creation", s.send(http.MethodPost, projectsapi.ProjectsPath, asAdmin, map[string]string{"name": name}),
			http.StatusCreated, &q)
		more = append(more, q.ID)
	}
	all := append([]string{p.ID}, more...)
	slices.Sort(all)
	for _, tt := range []struct {
		name string
		tok  string
		want []string
	}{
		{"the creator", asCreator, []string{p.ID}},
		{"the viewer", asViewer, []string{p.ID}},
		{"a stranger", asStranger, []string{}},
		{"the admin", asAdmin, all},
	} {
		var got page
		decode(t, tt.name+"'s list", s.send(http.MethodGet, projectsapi.ProjectsPath, tt.tok, nil), http.StatusOK, &got)
		if ids := idsOf(got.Items); !slices.Equal(ids, tt.want) || got.NextCursor != nil {
			t.Errorf("%s lists %v, next %v, want %v", tt.name, ids, got.NextCursor, tt.want)
		}
	}
	var first, second page
	decode(t, "the first page", s.send(http.MethodGet, projectsapi.ProjectsPath+"?limit=2", asAdmin, nil), http.StatusOK, &first)
	if first.NextCursor == nil {
		t.Fatalf("the first page %+v has no next cursor", first)
	}
	decode(t, "the second page", s.send(http.MethodGet, projectsapi.ProjectsPath+"?limit=2&cursor="+*first.NextCursor, asAdmin, nil),
		http.StatusOK, &second)
	if ids := append(idsOf(first.Items), idsOf(second.Items)...); !slices.Equal(ids, all) || second.NextCursor != nil {
		t.Errorf("the pages hold %v, then the next cursor %v, want %v and none", ids, second.NextCursor, all)
	}
	checkProblem(t, "anonymous list", s.send(http.MethodGet, projectsapi.ProjectsPath, "", nil), http.StatusUnauthorized, "unauthenticated")

	// The deletion needs the project's current name.
	checkProblem(t, "a deletion without confirm", s.send(http.MethodDelete, path, asCreator, nil),
		http.StatusUnprocessableEntity, "validation_failed")
	checkProblem(t, "a deletion with the former name", s.send(http.MethodDelete, path+"?confirm=Payments", asCreator, nil),
		http.StatusUnprocessableEntity, "confirmation_mismatch")
	checkProblem(t, "a viewer's deletion", s.send(http.MethodDelete, path+"?confirm=Billing", asViewer, nil),
		http.StatusForbidden, rbac.CodePermissionDenied)
	rec = s.send(http.MethodDelete, path+"?confirm="+url.QueryEscape("Billing"), asCreator, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("the deletion = %d %s, want 204 without a body", rec.Code, rec.Body)
	}
	for _, tok := range []string{asCreator, asAdmin} {
		checkProblem(t, "getting the deleted project", s.send(http.MethodGet, path, tok, nil), http.StatusNotFound, "project_not_found")
	}
	var got page
	decode(t, "the creator's list", s.send(http.MethodGet, projectsapi.ProjectsPath, asCreator, nil), http.StatusOK, &got)
	if len(got.Items) != 0 {
		t.Errorf("the creator lists %v after the deletion", idsOf(got.Items))
	}
}

// The document's enum of cluster_type is the project types that the service
// takes.
func TestClusterTypeEnum(t *testing.T) {
	want := make([]any, len(projects.ClusterTypes))
	for i, ct := range projects.ClusterTypes {
		want[i] = string(ct)
	}
	doc, err := os.ReadFile("../../../../api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Enum []any }
			}
		}
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	if got := d.Components.Schemas["Project"].Properties["cluster_type"].Enum; !slices.Equal(got, want) {
		t.Errorf("Project's cluster_type is %v, want %v", got, want)
	}
}
