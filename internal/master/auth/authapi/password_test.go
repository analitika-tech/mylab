package authapi_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/auth/authapi"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// linkSession creates a session of the user, as a sign-in with a link does,
// and returns its token.
func linkSession(t *testing.T, w *testworld.World, u users.User) string {
	t.Helper()
	s := auth.New(w.DB, w.Users, w.Audit, &fakeHasher{}, slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	var tok secret.Value
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		var err error
		tok, _, err = s.CreateSession(ctx, q, u.ID, auth.MethodSignInLink)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(tok.Reveal())
}

// A user changes their password. A wrong current one is a 401 that counts
// towards the lockout, and a new one that doesn't meet the policy a 422
// about it. The right one is a 204, after which the user's other sessions
// get a 401, while the request's goes on. A user without a password gets a
// 409.
func TestChangePasswordAPI(t *testing.T) {
	h, w, _ := newAccountServer(t)
	u := withPassword(t, w)
	const ip = "192.0.2.1"
	const newPassword = "a new and better passphrase"
	first, second := signedIn(t, h, u), signedIn(t, h, u)
	var shown strings.Builder
	change := func(tok, current, next string) *httptest.ResponseRecorder {
		t.Helper()
		rec := send(t, h, http.MethodPut, authapi.MyPasswordPath, ip, tok,
			map[string]string{"current_password": current, "new_password": next})
		shown.WriteString(rec.Body.String())
		return rec
	}

	checkCode(t, change(first.Token, "wrong horse battery staple", newPassword), http.StatusUnauthorized, "invalid_credentials")
	if cur, err := w.Users.Get(t.Context(), w.DB.Read(), u.ID); err != nil || cur.Lockout().FailedSignIns != 1 {
		t.Fatalf("after a wrong password, the lockout is %+v, %v; want 1 failure", cur.Lockout(), err)
	}
	rec := change(first.Token, userPassword, "too short")
	checkCode(t, rec, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rec.Body.String(), `"location":"body.new_password"`) {
		t.Errorf("the problem with a short password is %s, want one about body.new_password", rec.Body)
	}

	if rec := change(first.Token, userPassword, newPassword); rec.Code != http.StatusNoContent {
		t.Fatalf("changing the password = %d %s, want 204", rec.Code, rec.Body)
	}
	checkCode(t, send(t, h, http.MethodGet, authapi.MePath, ip, second.Token, nil), http.StatusUnauthorized, "unauthenticated")
	var me authapi.User
	decode(t, send(t, h, http.MethodGet, authapi.MePath, ip, first.Token, nil), http.StatusOK, &me)
	checkCode(t, signIn(t, h, ip, u.Email, userPassword), http.StatusUnauthorized, "invalid_credentials")
	if rec := signIn(t, h, ip, u.Email, newPassword); rec.Code != http.StatusOK {
		t.Errorf("signing in with the new password = %d %s, want 200", rec.Code, rec.Body)
	}

	checkCode(t, change(linkSession(t, w, w.User(t)), userPassword, newPassword), http.StatusConflict, "no_password")
	checkCode(t, change("", userPassword, newPassword), http.StatusUnauthorized, "unauthenticated")
	if s := shown.String(); strings.Contains(s, userPassword) || strings.Contains(s, newPassword) ||
		strings.Contains(s, "too short") {
		t.Errorf("an answer shows a password: %s", s)
	}
}
