package authapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// fakeHasher is a fast Hasher, whose hash of a password is the password
// with a prefix. It counts the verifications that it runs.
type fakeHasher struct {
	verify, dummy atomic.Int64
}

// fakePrefix starts the hashes of fakeHasher.
const fakePrefix = "fake:"

func (h *fakeHasher) Hash(_ context.Context, pw secret.Value) (secret.Value, error) {
	return secret.FromString(fakePrefix + string(pw.Reveal())), nil
}

func (h *fakeHasher) Verify(_ context.Context, pw, hash secret.Value) (match, rehash bool, err error) {
	h.verify.Add(1)
	return string(hash.Reveal()) == fakePrefix+string(pw.Reveal()), false, nil
}

func (h *fakeHasher) VerifyDummy(context.Context, secret.Value) error {
	h.dummy.Add(1)
	return nil
}

// userPassword is the password of the users that withPassword creates.
const userPassword = "correct horse battery staple"

// newAccountServer returns the API with the account operations, which a
// Service with a fake hasher serves and authenticates, the world that the
// Service uses, and the hasher.
func newAccountServer(t *testing.T) (http.Handler, *testworld.World, *fakeHasher) {
	t.Helper()
	w := testworld.New(t)
	hasher := &fakeHasher{}
	s := auth.New(w.DB, w.Users, w.Audit, hasher, slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): s}}, slog.New(slog.DiscardHandler))
	authapi.RegisterAccount(a, s)
	return a, w, hasher
}

// withPassword creates an active user whose password is userPassword.
func withPassword(t *testing.T, w *testworld.World) users.User {
	t.Helper()
	u := w.User(t)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return w.Users.SetPassword(ctx, q, u.ID, secret.FromString(fakePrefix+userPassword))
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// signIn tries to sign in with the email address and the password, from the
// client IP address.
func signIn(t *testing.T, h http.Handler, ip, email, pw string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, h, http.MethodPost, authapi.SignInPath, ip, map[string]string{"email": email, "password": pw})
}

// signedIn signs the user in, and returns the answer.
func signedIn(t *testing.T, h http.Handler, u users.User) authapi.SignInResponse {
	t.Helper()
	rec := signIn(t, h, "192.0.2.1", u.Email, userPassword)
	var si authapi.SignInResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &si) != nil {
		t.Fatalf("signing in = %d %s, want 200 and a session", rec.Code, rec.Body)
	}
	return si
}

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("the response is %d %s, want %d", rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("the body %s: %v", rec.Body, err)
	}
}

// sessionToken matches a session token.
var sessionToken = regexp.MustCompile(`^mls_[a-z2-7]{52}$`)

// ownSessions is a page of GET /api/v1/me/sessions.
type ownSessions struct {
	Items []struct {
		ID      string `json:"id"`
		Current bool   `json:"current"`
	} `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// String returns the IDs of the page's sessions, with a * for the current
// one.
func (p ownSessions) String() string {
	var ids []string
	for _, s := range p.Items {
		ids = append(ids, s.ID+map[bool]string{true: "*"}[s.Current])
	}
	return fmt.Sprint(ids)
}

// The account operations, as a user goes through them: they sign in, see
// and update their account, list their sessions, revoke one, and sign out,
// after which the token gets a 401. Nobody revokes another user's session.
func TestAccountAPI(t *testing.T) {
	h, w, _ := newAccountServer(t)
	u := withPassword(t, w)
	const ip = "192.0.2.1"

	rec := signIn(t, h, ip, " "+strings.ToUpper(u.Email)+" ", userPassword)
	var body map[string]json.RawMessage
	decode(t, rec, http.StatusOK, &body)
	var session, user map[string]any
	if json.Unmarshal(body["session"], &session) != nil || json.Unmarshal(body["user"], &user) != nil {
		t.Fatalf("the sign-in's body is %s", rec.Body)
	}
	wantSession := []string{"client_name", "created_at", "expires_at", "id", "idle_expires_at", "last_seen_at", "method", "mfa", "provider"}
	if keys := slices.Sorted(maps.Keys(session)); !slices.Equal(keys, wantSession) || session["method"] != "password" {
		t.Errorf("the session is %s, want the fields %v", body["session"], wantSession)
	}
	if user["id"] != u.ID || user["last_sign_in_at"] == nil {
		t.Errorf("the user is %s", body["user"])
	}
	var first authapi.SignInResponse
	decode(t, rec, http.StatusOK, &first)
	if !sessionToken.MatchString(first.Token) {
		t.Fatalf("the token %q isn't a session token", first.Token)
	}

	var me authapi.User
	decode(t, send(t, h, http.MethodGet, authapi.MePath, ip, first.Token, nil), http.StatusOK, &me)
	if me.ID != u.ID || me.Email != u.Email || !me.HasPassword {
		t.Errorf("GET /me = %+v, want the user", me)
	}
	decode(t, send(t, h, http.MethodPatch, authapi.MePath, ip, first.Token, map[string]string{"display_name": "  Grace Hopper "}),
		http.StatusOK, &me)
	if me.ID != u.ID || me.DisplayName != "Grace Hopper" {
		t.Errorf("PATCH /me = %+v, want the user called Grace Hopper", me)
	}

	// The list shows the user's sessions, in the order of their creation,
	// and which one is the request's.
	second := signedIn(t, h, u)
	var page ownSessions
	decode(t, send(t, h, http.MethodGet, authapi.MySessionsPath, ip, first.Token, nil), http.StatusOK, &page)
	if want := fmt.Sprint([]string{first.Session.ID + "*", second.Session.ID}); page.String() != want || page.NextCursor != nil {
		t.Fatalf("the sessions are %v, want %s on one page", page, want)
	}
	decode(t, send(t, h, http.MethodGet, authapi.MySessionsPath+"?limit=1", ip, second.Token, nil), http.StatusOK, &page)
	if want := fmt.Sprint([]string{first.Session.ID}); page.String() != want || page.NextCursor == nil {
		t.Fatalf("the first page of one session is %v, want %s and a cursor", page, want)
	}
	decode(t, send(t, h, http.MethodGet, authapi.MySessionsPath+"?limit=1&cursor="+*page.NextCursor, ip, second.Token, nil),
		http.StatusOK, &page)
	if want := fmt.Sprint([]string{second.Session.ID + "*"}); page.String() != want || page.NextCursor != nil {
		t.Fatalf("the second page of one session is %v, want %s and no cursor", page, want)
	}

	// Another user's session is as missing as one that doesn't exist.
	other := signedIn(t, h, withPassword(t, w))
	rec = send(t, h, http.MethodDelete, authapi.MySessionsPath+"/"+second.Session.ID, ip, other.Token, nil)
	checkCode(t, rec, http.StatusNotFound, "session_not_found")
	decode(t, send(t, h, http.MethodGet, authapi.MePath, ip, second.Token, nil), http.StatusOK, &me)

	// Revoking a session, and signing out of one, end them.
	rec = send(t, h, http.MethodDelete, authapi.MySessionsPath+"/"+second.Session.ID, ip, first.Token, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoking a session = %d %s, want 204", rec.Code, rec.Body)
	}
	checkCode(t, send(t, h, http.MethodGet, authapi.MePath, ip, second.Token, nil), http.StatusUnauthorized, "unauthenticated")
	if rec = send(t, h, http.MethodPost, authapi.SignOutPath, ip, first.Token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("signing out = %d %s, want 204", rec.Code, rec.Body)
	}
	checkCode(t, send(t, h, http.MethodGet, authapi.MePath, ip, first.Token, nil), http.StatusUnauthorized, "unauthenticated")
	checkCode(t, send(t, h, http.MethodPost, authapi.SignOutPath, ip, first.Token, nil), http.StatusUnauthorized, "unauthenticated")
	checkCode(t, do(t, h, http.MethodGet, authapi.MePath, ip, nil), http.StatusUnauthorized, "unauthenticated")
	decode(t, send(t, h, http.MethodGet, authapi.MePath, ip, other.Token, nil), http.StatusOK, &me)

	es, err := w.Audit.List(t.Context(), audit.Filter{}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		shown := fmt.Sprintf("%+v %s", e, e.Details)
		if strings.Contains(shown, "mls_") || strings.Contains(shown, userPassword) {
			t.Errorf("the audit event %s shows a token or the password", shown)
		}
	}
}

// withoutInstance returns the problem of the response without its instance,
// the request's ID, which differs for each request.
func withoutInstance(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p["instance"] == nil {
		t.Fatalf("the problem %s has no instance: %v", rec.Body, err)
	}
	delete(p, "instance")
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An unknown email address and a wrong password get the same answer, but
// for the request's ID, and each runs one verification.
func TestSignInFailuresAlike(t *testing.T) {
	h, w, hasher := newAccountServer(t)
	u := withPassword(t, w)
	unknown := signIn(t, h, "192.0.2.1", "nobody@mylab.test", userPassword)
	if verify, dummy := hasher.verify.Load(), hasher.dummy.Load(); verify != 0 || dummy != 1 {
		t.Errorf("an unknown email address ran %d verifications and %d dummy ones, want the dummy one", verify, dummy)
	}
	wrong := signIn(t, h, "192.0.2.1", u.Email, "wrong horse battery staple")
	if verify, dummy := hasher.verify.Load(), hasher.dummy.Load(); verify != 1 || dummy != 1 {
		t.Errorf("after a wrong password, %d verifications and %d dummy ones in all, want 1 of each", verify, dummy)
	}
	checkCode(t, unknown, http.StatusUnauthorized, "invalid_credentials")
	checkCode(t, wrong, http.StatusUnauthorized, "invalid_credentials")
	if a, b := withoutInstance(t, unknown), withoutInstance(t, wrong); a != b {
		t.Errorf("an unknown email address gets %s, and a wrong password %s", a, b)
	}
}

// Each client IP address can make 20 sign-in attempts a minute: the 21st
// gets a 429, even with the right password, while another address can sign
// in.
func TestSignInRateLimit(t *testing.T) {
	h, w, _ := newAccountServer(t)
	u := withPassword(t, w)
	for i := range 20 {
		rec := signIn(t, h, "192.0.2.1", fmt.Sprintf("nobody%d@mylab.test", i), userPassword)
		checkCode(t, rec, http.StatusUnauthorized, "invalid_credentials")
	}
	rec := signIn(t, h, "192.0.2.1", u.Email, userPassword)
	checkCode(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	if rec := signIn(t, h, "192.0.2.2", u.Email, userPassword); rec.Code != http.StatusOK {
		t.Errorf("signing in from another address = %d %s, want 200", rec.Code, rec.Body)
	}
}
