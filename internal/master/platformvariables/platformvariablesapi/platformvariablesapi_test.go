package platformvariablesapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/platformvariables"
	"github.com/analitika-tech/myLab/internal/master/platformvariables/platformvariablesapi"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/variables/variablesapi"
)

// platformPath is the path of the platform variables.
const platformPath = "/api/v1/platform-variables"

// server is the API with the operations of the platform's and the projects'
// variables, the tokens of an admin, and of the owner and a viewer of a
// project, and the bodies of every answer.
type server struct {
	t                    *testing.T
	a                    *api.API
	admin, owner, viewer string
	project              string
	bodies               bytes.Buffer
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	variablesapi.RegisterVariables(a, vars)
	platformvariablesapi.RegisterPlatformVariables(a, platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars))
	signIn := func(u users.User) string {
		var tok string
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			v, _, err := sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
			tok = string(v.Reveal())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	owner, viewer := w.User(t), w.User(t)
	s := &server{t: t, a: a, admin: signIn(w.User(t, rbac.AdminRole)), owner: signIn(owner), viewer: signIn(viewer)}
	s.project = w.Project(t, owner)
	w.Bind(t, s.project, viewer, rbac.ViewerRole)
	return s
}

// call serves a request with the token and the JSON body, unless it's nil,
// fails the test unless the answer has the status, and returns its fields.
func (s *server) call(tok, method, path string, body any, status int) map[string]any {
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
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	s.bodies.Write(rec.Body.Bytes())
	if rec.Code != status {
		s.t.Fatalf("%s %s = %d %.500s, want %d", method, path, rec.Code, rec.Body, status)
	}
	var got map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			s.t.Fatalf("%s %s answered %.500s: %v", method, path, rec.Body, err)
		}
	}
	return got
}

// items returns a list's items, each as "<name> <fields>": the named fields
// that it has.
func (s *server) items(tok, path string, fields ...string) []string {
	s.t.Helper()
	list, _ := s.call(tok, http.MethodGet, path, nil, http.StatusOK)["items"].([]any)
	lines := []string{}
	for _, item := range list {
		v, _ := item.(map[string]any)
		line := fmt.Sprint(v["name"])
		for _, f := range fields {
			if got, ok := v[f]; ok {
				line += fmt.Sprintf(" %s=%v", f, got)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func checkEqual(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// An admin manages the platform's variables, which a project's members see
// in their project. No answer has a secret value, whoever asks.
func TestPlatformVariables(t *testing.T) {
	s := newServer(t)
	const first, second = "the first platform secret", "the second platform secret"
	host := s.call(s.admin, http.MethodPost, platformPath,
		map[string]any{"name": "SMTP_HOST", "value": "smtp.one.test", "description": "The relay."}, http.StatusCreated)
	base := []string{"created_at", "created_by", "description", "id", "name", "scope", "secret", "updated_at", "updated_by", "version"}
	checkEqual(t, "the fields of a new variable", slices.Sorted(maps.Keys(host)), base)
	s.call(s.admin, http.MethodPost, platformPath, map[string]any{"name": "API_TOKEN", "value": first, "secret": true}, http.StatusCreated)

	got := s.call(s.admin, http.MethodPatch, platformPath+"/API_TOKEN", map[string]any{"value": second}, http.StatusOK)
	if got["version"] != 2.0 || got["secret"] != true {
		t.Errorf("the updated variable is %v", got)
	}
	if got := s.call(s.admin, http.MethodGet, platformPath+"/SMTP_HOST?include_values=true", nil, http.StatusOK); got["value"] != "smtp.one.test" {
		t.Errorf("the plain variable, with its value, is %v", got)
	}
	if got := s.call(s.admin, http.MethodGet, platformPath+"/SMTP_HOST", nil, http.StatusOK); got["value"] != nil {
		t.Errorf("the plain variable, without include_values, is %v", got)
	}
	if got := s.call(s.admin, http.MethodGet, platformPath+"/API_TOKEN?include_values=true", nil, http.StatusOK); got["value"] != nil {
		t.Errorf("the secret variable is %v", got)
	}
	checkEqual(t, "the admin's list", s.items(s.admin, platformPath+"?include_values=true", "value"),
		[]string{"API_TOKEN", "SMTP_HOST value=smtp.one.test"})

	// In the project, with its own SMTP_HOST. P/variables lists that one
	// alone.
	inProject := "/api/v1/projects/" + s.project + "/platform-variables"
	own := "/api/v1/projects/" + s.project + "/variables"
	checkEqual(t, "the viewer's list", s.items(s.viewer, inProject, "overridden", "value"),
		[]string{"API_TOKEN overridden=false", "SMTP_HOST overridden=false"})
	s.call(s.owner, http.MethodPost, own, map[string]any{"name": "SMTP_HOST", "value": "smtp.own.test"}, http.StatusCreated)
	checkEqual(t, "the owner's list", s.items(s.owner, inProject+"?include_values=true", "overridden", "value"),
		[]string{"API_TOKEN overridden=false", "SMTP_HOST overridden=true value=smtp.one.test"})
	checkEqual(t, "the project's own", s.items(s.owner, own+"?include_values=true", "overridden", "value"),
		[]string{"SMTP_HOST value=smtp.own.test"})
	s.call(s.viewer, http.MethodGet, inProject+"?include_values=true", nil, http.StatusForbidden)
	page := s.call(s.viewer, http.MethodGet, inProject+"?limit=1", nil, http.StatusOK)
	checkEqual(t, "the second page", s.items(s.viewer, fmt.Sprintf("%s?limit=1&cursor=%s", inProject, page["next_cursor"])), []string{"SMTP_HOST"})
	s.call(s.viewer, http.MethodGet, inProject+"?cursor=x", nil, http.StatusUnprocessableEntity)

	// The project's owner can't manage them.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, platformPath, nil}, {http.MethodGet, platformPath + "/SMTP_HOST", nil},
		{http.MethodPost, platformPath, map[string]any{"name": "NEW", "value": "x"}},
		{http.MethodPatch, platformPath + "/SMTP_HOST", map[string]any{"value": "x"}},
		{http.MethodDelete, platformPath + "/SMTP_HOST", nil},
	} {
		if got := s.call(s.owner, c.method, c.path, c.body, http.StatusForbidden); got["code"] != "permission_denied" {
			t.Errorf("%s %s by an owner is %v", c.method, c.path, got)
		}
	}

	if got := s.call(s.admin, http.MethodPost, platformPath, map[string]any{"name": "SMTP_HOST", "value": "x"},
		http.StatusConflict); got["code"] != "variable_name_taken" {
		t.Errorf("a second SMTP_HOST is %v", got)
	}
	s.call(s.admin, http.MethodDelete, platformPath+"/API_TOKEN", nil, http.StatusNoContent)
	if got := s.call(s.admin, http.MethodGet, platformPath+"/API_TOKEN", nil, http.StatusNotFound); got["code"] != "variable_not_found" {
		t.Errorf("the deleted variable is %v", got)
	}
	for _, v := range []string{first, second} {
		if strings.Contains(s.bodies.String(), v) {
			t.Errorf("an answer has the secret value %q", v)
		}
	}
}

// A variable of the platform playbooks (RES-10) shows its scope to the
// admin, and isn't in a project's list; an unknown scope is refused, and the
// scope changes either way.
func TestScope(t *testing.T) {
	s := newServer(t)
	created := s.call(s.admin, http.MethodPost, platformPath,
		map[string]any{"name": "PP_TOKEN", "value": "the platform playbooks' token", "secret": true, "scope": "platform_playbooks"},
		http.StatusCreated)
	if created["scope"] != "platform_playbooks" {
		t.Errorf("the created variable is %v", created)
	}
	s.call(s.admin, http.MethodPost, platformPath, map[string]any{"name": "SMTP_HOST", "value": "smtp.one.test"}, http.StatusCreated)
	checkEqual(t, "the admin's list", s.items(s.admin, platformPath, "scope"),
		[]string{"PP_TOKEN scope=platform_playbooks", "SMTP_HOST scope=every_project"})
	inProject := "/api/v1/projects/" + s.project + "/platform-variables"
	checkEqual(t, "the project's list", s.items(s.owner, inProject), []string{"SMTP_HOST"})
	if got := s.call(s.admin, http.MethodPost, platformPath, map[string]any{"name": "X", "value": "x", "scope": "projects"},
		http.StatusUnprocessableEntity); got["code"] != "validation_failed" {
		t.Errorf("an unknown scope is %v", got)
	}
	if got := s.call(s.admin, http.MethodPatch, platformPath+"/PP_TOKEN", map[string]any{"scope": "every_project"},
		http.StatusOK); got["scope"] != "every_project" {
		t.Errorf("the variable with every project's scope is %v", got)
	}
	checkEqual(t, "the project's list once every project may use it", s.items(s.owner, inProject), []string{"PP_TOKEN", "SMTP_HOST"})
	if strings.Contains(s.bodies.String(), "the platform playbooks' token") {
		t.Error("an answer has the secret value")
	}
}

// The view never shows a secret value, even when the service returned it.
func TestViews(t *testing.T) {
	v := "a secret value"
	secretOne := variables.Variable{Name: "API_TOKEN", Secret: true, Value: &v}
	if got := platformvariablesapi.PlatformVariableOf(secretOne); got.Value != nil {
		t.Errorf("the view of a secret variable has the value %q", *got.Value)
	}
	got := platformvariablesapi.ProjectPlatformVariableOf(platformvariables.InProject{Variable: secretOne, Overridden: true})
	if got.Value != nil || !got.Overridden {
		t.Errorf("a project's view of a secret variable is %+v", got)
	}
}

// The descriptions of secret, on create and on update, say who can read it.
func TestSecretDescriptions(t *testing.T) {
	schemas := newServer(t).a.OpenAPI().Components.Schemas.Map()
	for _, name := range []string{"CreatePlatformVariableRequest", "UpdatePlatformVariableRequest"} {
		want := "Anyone who can deploy or run playbooks in any project can read the value"
		if got := schemas[name].Properties["secret"].Description; !strings.Contains(got, want) {
			t.Errorf("the description of secret in %s is %q, which doesn't say %q", name, got, want)
		}
	}
}
