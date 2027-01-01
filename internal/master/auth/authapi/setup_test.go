package authapi_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
)

// newServer returns the API with the setup operations, the world that
// serves them, and the setup token of the open setup.
func newServer(t *testing.T) (http.Handler, *testworld.World, string) {
	t.Helper()
	w := testworld.New(t)
	s := auth.NewSetup(w.DB, w.Users, w.RBAC, w.Audit, password.NewHasher())
	configured, _ := token.New(token.Setup)
	tok := string(configured.Reveal())
	if err := s.Open(t.Context(), slog.New(slog.DiscardHandler), configured); err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{}, slog.New(slog.DiscardHandler))
	authapi.RegisterSetup(a, s, true)
	return a, w, tok
}

// do serves a request with the JSON of body, unless it's nil, from the
// client IP address.
func do(t *testing.T, h http.Handler, method, path, ip string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, method, path, ip, "", body)
}

// send is do with the bearer token, unless it's "".
func send(t *testing.T, h http.Handler, method, path, ip, tok string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(b))
	r.RemoteAddr = ip + ":40000"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// checkCode fails the test unless the response is a problem with the
// status and the code.
func checkCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Fatalf("the response is %d %s, want a %d %s problem", rec.Code, rec.Body, status, code)
	}
}

// checkSetupOpen fails the test unless GET /api/v1/setup answers want.
func checkSetupOpen(t *testing.T, h http.Handler, want bool) {
	t.Helper()
	rec := do(t, h, http.MethodGet, api.BasePath+"/setup", "192.0.2.9", nil)
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != `{"open":`+map[bool]string{true: "true", false: "false"}[want]+`,"email_configured":true}` {
		t.Fatalf("GET /api/v1/setup = %d %s, want {\"open\":%v,\"email_configured\":true}", rec.Code, body, want)
	}
}

// adminRequest is a valid request to create the admin, with the token.
func adminRequest(tok string) map[string]string {
	return map[string]string{
		"setup_token":  tok,
		"email":        "admin@example.com",
		"display_name": "Ada Lovelace",
		"password":     "correct horse battery staple",
	}
}

// The API of setup: wrong tokens get 401s, and a client IP address that
// makes more than 5 requests in a minute a 429; the right token gets 201
// and the user, and then setup is closed.
func TestSetupAPI(t *testing.T) {
	h, w, tok := newServer(t)
	checkSetupOpen(t, h, true)

	wrong, _ := token.New(token.Setup)
	for range 5 {
		rec := do(t, h, http.MethodPost, authapi.SetupAdminPath, "192.0.2.1", adminRequest(string(wrong.Reveal())))
		checkCode(t, rec, http.StatusUnauthorized, "invalid_setup_token")
	}
	rec := do(t, h, http.MethodPost, authapi.SetupAdminPath, "192.0.2.1", adminRequest(tok))
	checkCode(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	failed, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthSignInFailed)}, "", 10)
	if err != nil || len(failed) != 5 {
		t.Fatalf("%d auth.sign_in_failed events, %v; want one for each of the 5 wrong tokens", len(failed), err)
	}

	rec = do(t, h, http.MethodPost, authapi.SetupAdminPath, "192.0.2.2", adminRequest(tok))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST with the token = %d %s, want 201", rec.Code, rec.Body)
	}
	var user map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	want := []string{"created_at", "display_name", "email", "has_password", "id", "last_sign_in_at", "status"}
	if keys := slices.Sorted(maps.Keys(user)); !slices.Equal(keys, want) {
		t.Errorf("the user has the fields %v, want %v", keys, want)
	}
	if user["email"] != "admin@example.com" || user["status"] != "active" || user["has_password"] != true || user["last_sign_in_at"] != nil {
		t.Errorf("the user is %s", rec.Body)
	}

	checkSetupOpen(t, h, false)
	rec = do(t, h, http.MethodPost, authapi.SetupAdminPath, "192.0.2.3", adminRequest(tok))
	checkCode(t, rec, http.StatusConflict, "setup_closed")
}

// The WARN line that tells the operator how to create the admin names the
// operation's path.
func TestSetupOpenMessage(t *testing.T) {
	if !strings.Contains(auth.SetupOpenMessage, "POST "+authapi.SetupAdminPath+" ") {
		t.Errorf("%q doesn't name POST %s", auth.SetupOpenMessage, authapi.SetupAdminPath)
	}
}
