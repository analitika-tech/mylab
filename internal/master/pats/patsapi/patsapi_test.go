package patsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/pats/patsapi"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API of the account and the tokens, as the master serves
// them, with a session of a user.
type server struct {
	h       http.Handler
	w       *testworld.World
	user    users.User
	project string
	session string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, nil, log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	tokens := pats.New(w.DB, w.RBAC, w.Audit, nil, nil, log)
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{
		string(token.Session): sessions, string(token.PAT): tokens,
	}}, log)
	authapi.RegisterAccount(a, sessions)
	patsapi.RegisterTokens(a, tokens)
	s := &server{h: a, w: w, user: w.User(t)}
	s.project = w.Project(t, s.user)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		tok, _, err := sessions.CreateSession(ctx, q, s.user.ID, auth.MethodPassword)
		s.session = string(tok.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// call makes a request with the bearer token, and returns the response.
func (s *server) call(t *testing.T, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequestWithContext(t.Context(), method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return v
}

// The tokens' life through the API: created with a session, the answer
// holds the token once; the token authenticates, and GET /me says what it
// allows; it can't manage tokens or the account; revoked, it's a 401.
func TestTokensThroughTheAPI(t *testing.T) {
	s := newServer(t)
	expires := time.Now().Add(7 * 24 * time.Hour).UTC().Truncate(time.Second)
	rec := s.call(t, http.MethodPost, "/api/v1/me/tokens", s.session, map[string]any{
		"name": "ci", "permissions": []string{"servers.read"}, "project_ids": []string{s.project}, "expires_at": expires,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	created := decode[patsapi.CreatedToken](t, rec)
	if !strings.HasPrefix(created.Secret, "mlp_") || created.Name != "ci" || created.Status != "active" ||
		len(created.ProjectIDs) != 1 || !created.ExpiresAt.Equal(expires) {
		t.Errorf("created %+v", created)
	}

	// The list never holds it.
	rec = s.call(t, http.MethodGet, "/api/v1/me/tokens", s.session, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), created.Secret) ||
		!strings.Contains(rec.Body.String(), `"project_ids":["`+s.project+`"]`) {
		t.Errorf("list = %d %s", rec.Code, rec.Body)
	}

	// GET /me as the token says what it allows.
	rec = s.call(t, http.MethodGet, "/api/v1/me", created.Secret, nil)
	me := decode[authapi.Me](t, rec)
	if rec.Code != http.StatusOK || me.ID != s.user.ID || me.Auth.Method != "pat" || me.Auth.TokenID == nil ||
		*me.Auth.TokenID != created.ID || len(me.Auth.Permissions) != 1 || me.Auth.ExpiresAt == nil {
		t.Errorf("GET /me with the token = %d %s", rec.Code, rec.Body)
	}
	rec = s.call(t, http.MethodGet, "/api/v1/me", s.session, nil)
	if me := decode[authapi.Me](t, rec); me.Auth.Method != "session" || me.Auth.TokenID != nil {
		t.Errorf("GET /me with the session = %s", rec.Body)
	}

	// Session only: a token manages neither tokens nor the account.
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/me/tokens"},
		{http.MethodPost, "/api/v1/me/tokens"},
		{http.MethodGet, "/api/v1/me/tokens/" + created.ID},
		{http.MethodDelete, "/api/v1/me/tokens/" + created.ID},
		{http.MethodGet, "/api/v1/me/sessions"},
		{http.MethodPatch, "/api/v1/me"},
		{http.MethodPost, "/api/v1/auth/sign-out"},
	} {
		var body any
		if c.method == http.MethodPost || c.method == http.MethodPatch {
			body = map[string]any{}
		}
		rec := s.call(t, c.method, c.path, created.Secret, body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"session_required"`) {
			t.Errorf("%s %s with a token = %d %s, want 403 session_required", c.method, c.path, rec.Code, rec.Body)
		}
	}

	// Revoked, it's a 401 at once.
	if rec := s.call(t, http.MethodDelete, "/api/v1/me/tokens/"+created.ID, s.session, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	if rec := s.call(t, http.MethodGet, "/api/v1/me", created.Secret, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /me with a revoked token = %d %s", rec.Code, rec.Body)
	}
	rec = s.call(t, http.MethodGet, "/api/v1/me/tokens/"+created.ID, s.session, nil)
	if got := decode[patsapi.Token](t, rec); got.Status != "revoked" || got.RevokedBy == nil || *got.RevokedBy != s.user.ID ||
		got.RevokedReason == nil || *got.RevokedReason != "revoked_by_user" {
		t.Errorf("the revoked token = %s", rec.Body)
	}
}
