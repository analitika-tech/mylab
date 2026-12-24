package platformplaybooksapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks/platformplaybooksapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// The playbooks of the tests.
const (
	// createVM runs on the master alone, and references PVE_TOKEN.
	createVM = "- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.PVE_TOKEN }}\"\n"
	// prompts is invalid, at 2:3.
	prompts = "- hosts: localhost\n  vars_prompt: []\n"
)

// server is the API with the operations of the platform playbooks, and the
// tokens of an admin and of a user without a role.
type server struct {
	t           *testing.T
	a           *api.API
	admin, user string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	platformplaybooksapi.RegisterPlatformPlaybooks(a, platformplaybooks.New(w.DB, w.RBAC, w.Audit))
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
	return &server{t: t, a: a, admin: signIn(w.User(t, rbac.AdminRole)), user: signIn(w.User(t))}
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

// checkFields fails the test unless the object has exactly the fields.
func checkFields(t *testing.T, what string, got map[string]any, want ...string) {
	t.Helper()
	slices.Sort(want)
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Errorf("%s has the fields %q, want %q", what, names, want)
	}
}

// The operations of platform playbooks, as their clients see them.
func TestPlatformPlaybooks(t *testing.T) {
	s := newServer(t)
	const base = "/api/v1/platform-playbooks"
	summary := []string{"id", "name", "description", "content_hash", "version", "managed_by_git", "missing_from_git",
		"created_at", "created_by", "updated_at", "updated_by"}
	full := append([]string{"content", "variables_referenced", "needs_servers", "platform_only_variables", "git"}, summary...)

	created := s.call(s.admin, http.MethodPost, base, map[string]any{"name": " Create a VM ", "content": createVM}, http.StatusCreated)
	checkFields(t, "the created playbook", created, full...)
	if refs, _ := json.Marshal(created["variables_referenced"]); created["name"] != "Create a VM" || created["content"] != createVM ||
		created["version"] != 1.0 || created["needs_servers"] != false || string(refs) != `["PVE_TOKEN"]` ||
		created["managed_by_git"] != false || created["missing_from_git"] != false || created["git"] != nil {
		t.Errorf("the created playbook is %v", created)
	}
	path := base + "/" + created["id"].(string)

	// Every signed-in user lists them, without their content, and reads one.
	page := s.call(s.user, http.MethodGet, base, nil, http.StatusOK)
	items := page["items"].([]any)
	if len(items) != 1 || page["next_cursor"] != nil {
		t.Fatalf("the list is %v, want the playbook", page)
	}
	checkFields(t, "the listed playbook", items[0].(map[string]any), summary...)
	if got := s.call(s.user, http.MethodGet, path, nil, http.StatusOK); got["content"] != createVM {
		t.Errorf("the playbook is %v", got)
	}
	// Its platform_only_variables, [] at first, change alone (RES-10), and
	// every signed-in user reads them.
	if got, _ := json.Marshal(created["platform_only_variables"]); string(got) != `[]` {
		t.Errorf("the created playbook's platform_only_variables are %s", got)
	}
	s.call(s.admin, http.MethodPatch, path, map[string]any{"platform_only_variables": []string{"PVE_TOKEN"}}, http.StatusOK)
	if got, _ := json.Marshal(s.call(s.user, http.MethodGet, path, nil, http.StatusOK)["platform_only_variables"]); string(got) != `["PVE_TOKEN"]` {
		t.Errorf("the updated playbook's platform_only_variables are %s", got)
	}

	// The validation's report has no warnings.
	report := s.call(s.admin, http.MethodPost, base+"/validate", map[string]any{"content": prompts}, http.StatusOK)
	checkFields(t, "the report", report, "valid", "errors", "variables_referenced")
	errs := report["errors"].([]any)
	if report["valid"] != false || len(errs) != 1 {
		t.Fatalf("the report is %v, want an error", report)
	}
	if e := errs[0].(map[string]any); e["location"] != "content[0].vars_prompt" || e["line"] != 2.0 || e["column"] != 3.0 {
		t.Errorf("the report's error is %v", e)
	}
	if report = s.call(s.admin, http.MethodPost, base+"/validate", map[string]any{"content": createVM}, http.StatusOK); report["valid"] != true {
		t.Errorf("the report of a valid playbook is %v", report)
	}

	// What's refused.
	second := s.call(s.admin, http.MethodPost, base, map[string]any{"name": "Second", "content": "- hosts: all\n"}, http.StatusCreated)
	if second["needs_servers"] != true {
		t.Errorf("a playbook for servers is %v", second)
	}
	for _, tc := range []struct {
		what, tok, method, path string
		body                    any
		status                  int
		code, location          string
	}{
		{"an invalid playbook", s.admin, http.MethodPost, base, map[string]any{"name": "New", "content": prompts},
			http.StatusUnprocessableEntity, "playbook_invalid", "content[0].vars_prompt"},
		{"invalid content", s.admin, http.MethodPatch, path, map[string]any{"content": prompts},
			http.StatusUnprocessableEntity, "playbook_invalid", "content[0].vars_prompt"},
		{"a name that's taken", s.admin, http.MethodPost, base, map[string]any{"name": "Second", "content": createVM},
			http.StatusConflict, "playbook_name_taken", "body.name"},
		{"another's name", s.admin, http.MethodPatch, path, map[string]any{"name": "Second"},
			http.StatusConflict, "playbook_name_taken", "body.name"},
		{"an unknown ID", s.user, http.MethodGet, base + "/nope", nil, http.StatusNotFound, "playbook_not_found", ""},
		{"a user who isn't an admin", s.user, http.MethodPost, base, map[string]any{"name": "New", "content": createVM},
			http.StatusForbidden, "permission_denied", "permission"},
	} {
		got := s.call(tc.tok, tc.method, tc.path, tc.body, tc.status)
		location := ""
		if errs, _ := got["errors"].([]any); len(errs) > 0 {
			location = errs[0].(map[string]any)["location"].(string)
		}
		if got["code"] != tc.code || location != tc.location {
			t.Errorf("%s: %v, want %s at %q", tc.what, got, tc.code, tc.location)
		}
	}

	updated := s.call(s.admin, http.MethodPatch, path, map[string]any{"content": createVM + "# Changed.\n"}, http.StatusOK)
	if updated["version"] != 2.0 || updated["name"] != "Create a VM" || updated["content_hash"] == created["content_hash"] {
		t.Errorf("the updated playbook is %v", updated)
	}
	s.call(s.admin, http.MethodDelete, path, nil, http.StatusNoContent)
	s.call(s.user, http.MethodGet, path, nil, http.StatusNotFound)
}

// The bodies that carry a playbook may be larger than the API's 1 MiB, as
// JSON's escapes make a content of up to 1 MiB longer.
func TestBodyLimit(t *testing.T) {
	s := newServer(t)
	content := "- hosts: localhost\n" + strings.Repeat("#\n", 500_000)
	p := s.call(s.admin, http.MethodPost, "/api/v1/platform-playbooks", map[string]any{"name": "Large", "content": content}, http.StatusCreated)
	s.call(s.admin, http.MethodPost, "/api/v1/platform-playbooks/validate", map[string]any{"content": content}, http.StatusOK)
	s.call(s.admin, http.MethodPatch, "/api/v1/platform-playbooks/"+p["id"].(string), map[string]any{"content": content + "#\n"}, http.StatusOK)
}
