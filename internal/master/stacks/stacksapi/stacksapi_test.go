package stacksapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/stacksapi"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
)

// Lists of stacks and revisions show no content; a stack and a revision
// do. A create, a new revision and a restore answer with no deployment,
// unless they asked for one (#244). A stack's name never changes.
func TestAPI(t *testing.T) {
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	s := stacks.New(w.DB, w.RBAC, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), nil, w.Audit, log, stacks.Config{})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	stacksapi.RegisterStacks(a, s, nil)
	owner := w.User(t)
	p := w.Project(t, owner)
	var session string
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		session = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var b bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&b).Encode(body)
		}
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/projects/"+p+path, &b)
		req.Header.Set("Authorization", "Bearer "+session)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	const v1 = "services:\n  web:\n    image: registry:5000/whoami\n"
	status, st := call(http.MethodPost, "/stacks", map[string]any{"name": "hello", "content": v1, "revision_description": "first"})
	if dep, ok := st["deployment"]; status != http.StatusCreated || st["content"] != v1 ||
		st["latest_revision"].(map[string]any)["number"] != 1.0 || !ok || dep != nil {
		t.Fatalf("POST stacks = %d %v", status, st)
	}
	id := st["id"].(string)
	status, saved := call(http.MethodPost, "/stacks/"+id+"/revisions", map[string]any{"content": v1 + "# 2\n", "base_revision": 1})
	if dep, ok := saved["deployment"]; status != http.StatusCreated || saved["number"] != 2.0 || !ok || dep != nil {
		t.Fatalf("POST revisions = %d %v", status, saved)
	}
	status, list := call(http.MethodGet, "/stacks", nil)
	items, _ := list["items"].([]any)
	if status != http.StatusOK || len(items) != 1 {
		t.Fatalf("GET stacks = %d %v", status, list)
	}
	if _, ok := items[0].(map[string]any)["content"]; ok {
		t.Errorf("a listed stack has content: %v", items[0])
	}
	status, revs := call(http.MethodGet, "/stacks/"+id+"/revisions?limit=1", nil)
	items, _ = revs["items"].([]any)
	if status != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["number"] != 2.0 || revs["next_cursor"] == nil {
		t.Fatalf("GET revisions = %d %v", status, revs)
	}
	if _, ok := items[0].(map[string]any)["content"]; ok {
		t.Errorf("a listed revision has content: %v", items[0])
	}
	status, revs = call(http.MethodGet, "/stacks/"+id+"/revisions?limit=1&cursor="+revs["next_cursor"].(string), nil)
	if items, _ = revs["items"].([]any); status != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["number"] != 1.0 {
		t.Errorf("the second page of revisions = %d %v", status, revs)
	}
	if status, r := call(http.MethodGet, "/stacks/"+id+"/revisions/1", nil); status != http.StatusOK || r["content"] != v1 ||
		r["restored_from"] != nil || r["description"] != "first" {
		t.Errorf("GET revision 1 = %d %v", status, r)
	}
	status, restored := call(http.MethodPost, "/stacks/"+id+"/revisions/1/restore", nil)
	rev, _ := restored["revision"].(map[string]any)
	if status != http.StatusCreated || rev["number"] != 3.0 || rev["restored_from"] != 1.0 || rev["source"] != "restore" ||
		restored["deployment"] != nil {
		t.Errorf("POST restore = %d %v", status, restored)
	}
	if status, _ := call(http.MethodPatch, "/stacks/"+id, map[string]any{"name": "bye"}); status != http.StatusUnprocessableEntity {
		t.Errorf("PATCH of the name = %d, want 422", status)
	}
	if status, got := call(http.MethodGet, "/stacks/"+id, nil); status != http.StatusOK || got["name"] != "hello" ||
		got["content"] != v1 || got["latest_revision"].(map[string]any)["number"] != 3.0 {
		t.Errorf("GET stack = %d %v", status, got)
	}
	if status, _ := call(http.MethodDelete, "/stacks/"+id, nil); status != http.StatusNoContent {
		t.Errorf("DELETE stack = %d", status)
	}
}
