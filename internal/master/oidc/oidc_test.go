package oidc_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

const (
	clientID     = "mylab"
	clientSecret = "sesame-client-secret-5f1d"
	redirectURI  = "https://lab.example.com/sign-in/oidc/callback"
)

var signingKey, otherKey = newKey(), newKey()

func newKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// idp is a fake provider, over HTTPS on a loopback address.
type idp struct {
	*httptest.Server
	mu sync.Mutex
	// doc changes the discovery document, claims those of the ID token, and
	// key signs it.
	doc    func(map[string]any)
	claims func(map[string]any)
	key    *rsa.PrivateKey
	alg    string
	// tokenError is the token endpoint's error, and noIDToken an answer
	// without an ID token.
	tokenError string
	noIDToken  bool
	// codes are the challenge and the nonce of each code.
	codes map[string][2]string
	// hits are the paths asked for.
	hits []string
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	p := &idp{key: signingKey, alg: "RS256", codes: map[string][2]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		doc := map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
			"code_challenge_methods_supported": []string{"S256"},
		}
		if p.doc != nil {
			p.doc(doc)
		}
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": b64(signingKey.N.Bytes()), "e": b64(big.NewInt(int64(signingKey.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", p.token)
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.hits = append(p.hits, r.URL.Path)
		mux.ServeHTTP(w, r)
	}))
	p.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	t.Cleanup(p.Close)
	return p
}

// token exchanges a code, once, for its client, redirect URI and PKCE
// verifier alone.
func (p *idp) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	refuse := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": "words of the provider"})
	}
	id, pass, _ := r.BasicAuth()
	code := r.PostFormValue("code")
	grant, ok := p.codes[code]
	delete(p.codes, code)
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	switch {
	case p.tokenError != "":
		refuse(p.tokenError)
		return
	case id != clientID || pass != clientSecret:
		refuse("invalid_client")
		return
	case !ok || grant[0] != base64.RawURLEncoding.EncodeToString(sum[:]) || r.PostFormValue("redirect_uri") != redirectURI:
		refuse("invalid_grant")
		return
	}
	res := map[string]any{"access_token": "access", "token_type": "Bearer"}
	if !p.noIDToken {
		claims := map[string]any{
			"iss": p.URL, "aud": clientID, "sub": "subject-1", "nonce": grant[1], "email": "ann@example.com", "email_verified": true,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		}
		if p.claims != nil {
			p.claims(claims)
		}
		b, _ := json.Marshal(claims)
		res["id_token"] = oidctest.SignIDToken(p.key, "k1", p.alg, string(b))
	}
	_ = json.NewEncoder(w).Encode(res)
}

// signIn is what the provider does with a browser at the URL: it returns the
// callback's code and state.
func (p *idp) signIn(t *testing.T, authURL string) (code, state string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/authorize" || q.Get("client_id") != clientID || q.Get("redirect_uri") != redirectURI ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		q.Get("nonce") == "" || q.Get("state") == "" || !strings.Contains(q.Get("scope"), "openid") {
		t.Errorf("the authorization URL is %s", authURL)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	code = rand.Text()
	p.codes[code] = [2]string{q.Get("code_challenge"), q.Get("nonce")}
	return code, q.Get("state")
}

func (p *idp) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.Certificate())
	return pool
}

// fixture is a Service in a world of its own.
type fixture struct {
	w     *testworld.World
	s     *oidc.Service
	idp   *idp
	admin context.Context
	logs  *syncBuffer
	db    *sql.DB

	mu  sync.Mutex
	now time.Time
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	w := testworld.New(t)
	f := &fixture{w: w, idp: newIDP(t), logs: &syncBuffer{}, now: time.Now()}
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	f.s = oidc.New(oidc.Deps{
		DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Sessions: sessions, Audit: w.Audit, FrontendURL: "https://lab.example.com/", Log: log,
	})
	oidc.AllowLoopback(f.s, f.idp.roots())
	oidc.SetNow(f.s, f.clock)
	f.admin = testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	return f
}

// provider creates an enabled provider at f's idp, changed by with.
func (f *fixture) provider(t *testing.T, name string, with ...func(*oidc.NewProvider)) oidc.Provider {
	t.Helper()
	np := oidc.NewProvider{Name: name, Issuer: f.idp.URL, ClientID: clientID, ClientSecret: secret.FromString(clientSecret), Enabled: true}
	for _, w := range with {
		w(&np)
	}
	p, err := f.s.Create(f.admin, np)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return p
}

// user creates an active user with the email address.
func (f *fixture) user(t *testing.T, email string) users.User {
	t.Helper()
	u := f.w.User(t)
	f.exec(t, "UPDATE users SET email = ? WHERE id = ?", email, u.ID)
	u.Email = email
	return u
}

// sql returns a connection of the test's own to the database.
func (f *fixture) sql(t *testing.T) *sql.DB {
	t.Helper()
	if f.db == nil {
		db, err := sql.Open("sqlite", "file:"+f.w.DB.Path()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		f.db = db
	}
	return f.db
}

func (f *fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.sql(t).ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.sql(t).QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// start starts a sign-in at p, signs in there, and returns the callback.
func (f *fixture) start(t *testing.T, p oidc.Provider) oidc.CallbackRequest {
	t.Helper()
	st, err := f.s.Start(testworld.Anonymous(t.Context()), p.ID)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if strings.Contains(st.AuthorizationURL, string(st.AttemptToken.Reveal())) || strings.Contains(st.AuthorizationURL, clientSecret) {
		t.Error("the authorization URL has a secret")
	}
	code, state := f.idp.signIn(t, st.AuthorizationURL)
	return oidc.CallbackRequest{ProviderID: p.ID, Code: code, State: state, AttemptToken: st.AttemptToken}
}

func (f *fixture) callback(t *testing.T, r oidc.CallbackRequest) (auth.SignIn, error) {
	t.Helper()
	return f.s.Callback(testworld.Anonymous(t.Context()), r)
}

// signIn signs in through p.
func (f *fixture) signIn(t *testing.T, p oidc.Provider) (auth.SignIn, error) {
	t.Helper()
	return f.callback(t, f.start(t, p))
}

// event is an event of the audit log, with its details decoded.
type event struct {
	audit.Entry
	Details map[string]any
}

// lastEvent returns the newest event of the action, or a zero one.
func (f *fixture) lastEvent(t *testing.T, action audit.Action) event {
	t.Helper()
	list, err := f.w.Audit.List(f.admin, audit.Filter{ActionPrefix: string(action)}, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		return event{}
	}
	e := event{Entry: list[0]}
	if err := json.Unmarshal(e.Entry.Details, &e.Details); err != nil {
		t.Fatal(err)
	}
	return e
}

// checkRefused checks that a sign-in failed with want, and that the audit log
// has the reason, and that it made no session.
func (f *fixture) checkRefused(t *testing.T, name string, err error, want *apperr.Error, reason string) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: error %v, want %v", name, err, want)
	}
	if e := f.lastEvent(t, audit.AuthSignInFailed); e.Details["reason"] != reason || e.Details["method"] != "oidc" {
		t.Errorf("%s: the event's details are %v, want the reason %s", name, e.Details, reason)
	}
	if n := f.count(t, "SELECT count(*) FROM sessions"); n != 0 {
		t.Errorf("%s: %d sessions, want none", name, n)
	}
}

// An invited user signs in, is linked by the verified email address, and
// later by the subject, whatever the address is by then.
func TestSignIn(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	before := f.count(t, "SELECT count(*) FROM users")
	// MFA is the provider's to ask for (§6.3).
	si, err := f.signIn(t, p)
	if err != nil {
		t.Fatal(err)
	}
	if si.User.ID != u.ID || si.Session.Method != auth.MethodOIDC || si.Session.Provider == nil ||
		*si.Session.Provider != (auth.Provider{ID: p.ID, Name: "Company SSO"}) || si.Challenge != nil {
		t.Errorf("the sign-in is %+v", si)
	}
	if e := f.lastEvent(t, audit.AuthSignedIn); e.Details["method"] != "oidc" || e.Details["provider"] != "Company SSO" || e.Actor.ID != u.ID {
		t.Errorf("auth.signed_in is %+v", e)
	}
	if e := f.lastEvent(t, audit.UserOIDCLinked); e.TargetID != u.ID || e.Details["provider_id"] != p.ID {
		t.Errorf("user.oidc_linked is %+v", e)
	}

	f.idp.claims = func(c map[string]any) { c["email"] = "ann.married@example.com" }
	if si, err = f.signIn(t, p); err != nil || si.User.ID != u.ID {
		t.Errorf("a linked identity with another address: user %s, error %v, want %s", si.User.ID, err, u.ID)
	}
	if n := f.count(t, "SELECT count(*) FROM oidc_links"); n != 1 {
		t.Errorf("%d links, want 1", n)
	}
	if n := f.count(t, "SELECT count(*) FROM users"); n != before {
		t.Errorf("%d users, want %d as before", n, before)
	}
}

// A user with MFA on gets no second step.
func TestSignInSkipsMFA(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	f.exec(t, "INSERT INTO user_mfa (user_id, seed, confirmed_at) VALUES (?, x'00', 1)", u.ID)
	si, err := f.signIn(t, p)
	if err != nil || si.Challenge != nil || si.Session.ID == "" {
		t.Errorf("the sign-in is %+v, error %v, want a session", si, err)
	}
}

// TestAttempts checks what a state is good for: one callback, within 10
// minutes, at its provider, from the browser that started it.
func TestAttempts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		do     func(t *testing.T, f *fixture, p oidc.Provider, r oidc.CallbackRequest) error
	}{
		{"a tampered state", "unknown_state", func(t *testing.T, f *fixture, _ oidc.Provider, r oidc.CallbackRequest) error {
			last := "a"
			if strings.HasSuffix(r.State, last) {
				last = "b"
			}
			r.State = r.State[:len(r.State)-1] + last
			_, err := f.callback(t, r)
			return err
		}},
		{"no state", "unknown_state", func(t *testing.T, f *fixture, _ oidc.Provider, r oidc.CallbackRequest) error {
			r.State = ""
			_, err := f.callback(t, r)
			return err
		}},
		{"an expired state", "expired", func(t *testing.T, f *fixture, _ oidc.Provider, r oidc.CallbackRequest) error {
			f.advance(10*time.Minute + time.Second)
			_, err := f.callback(t, r)
			return err
		}},
		{"another provider's state", "started_at_another_provider", func(t *testing.T, f *fixture, _ oidc.Provider, r oidc.CallbackRequest) error {
			r.ProviderID = f.provider(t, "Other").ID
			_, err := f.callback(t, r)
			return err
		}},
		{"another browser's state", "started_in_another_browser", func(t *testing.T, f *fixture, p oidc.Provider, r oidc.CallbackRequest) error {
			r.AttemptToken = f.start(t, p).AttemptToken
			_, err := f.callback(t, r)
			return err
		}},
		{"no attempt token", "started_in_another_browser", func(t *testing.T, f *fixture, _ oidc.Provider, r oidc.CallbackRequest) error {
			r.AttemptToken = secret.Value{}
			_, err := f.callback(t, r)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			p := f.provider(t, "Company SSO")
			f.user(t, "ann@example.com")
			r := f.start(t, p)
			f.checkRefused(t, tc.name, tc.do(t, f, p, r), oidc.ErrInvalidAttempt, tc.reason)
			if slices.Contains(f.idp.hits, "/token") {
				t.Error("the master exchanged the code")
			}
		})
	}
}

// A state that was used, or that failed, is used up.
func TestStateReuse(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	f.user(t, "ann@example.com")
	r := f.start(t, p)
	wrong := r
	wrong.AttemptToken = secret.FromString("mla_wrong")
	_, err := f.callback(t, wrong)
	f.checkRefused(t, "another browser's", err, oidc.ErrInvalidAttempt, "started_in_another_browser")
	_, err = f.callback(t, r)
	f.checkRefused(t, "the right one after it", err, oidc.ErrInvalidAttempt, "used")

	// Of callbacks that race, one wins.
	r = f.start(t, p)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 5 {
		wg.Go(func() {
			if _, err := f.s.Callback(testworld.Anonymous(t.Context()), r); err == nil {
				mu.Lock()
				defer mu.Unlock()
				won++
			} else if !errors.Is(err, oidc.ErrInvalidAttempt) {
				t.Errorf("a callback that raced: %v", err)
			}
		})
	}
	wg.Wait()
	if n := f.count(t, "SELECT count(*) FROM sessions"); won != 1 || n != 1 {
		t.Errorf("%d callbacks won, with %d sessions, want 1", won, n)
	}
}

// TestIDTokens checks that an ID token signs in only when it proves an
// identity with a verified address, for this client and this attempt.
func TestIDTokens(t *testing.T) {
	set := func(name string, value any) func(*idp) {
		return func(p *idp) {
			p.claims = func(c map[string]any) {
				if value == nil {
					delete(c, name)
					return
				}
				c[name] = value
			}
		}
	}
	for name, tc := range map[string]struct {
		do     func(*idp)
		reason string
	}{
		"another nonce":             {set("nonce", "other"), "nonce_mismatch"},
		"no nonce":                  {set("nonce", nil), "nonce_mismatch"},
		"an unverified address":     {set("email_verified", false), "email_not_verified"},
		"no email_verified":         {set("email_verified", nil), "email_not_verified"},
		"email_verified as a text":  {set("email_verified", "true"), "email_not_verified"},
		"no address":                {set("email", nil), "email_not_verified"},
		"an address that isn't one": {set("email", "ann"), "email_not_verified"},
		"the Kelvin sign":           {set("email", "ann@example.com\u212a"), "email_not_verified"},
		"another audience":          {set("aud", "other"), "invalid_id_token"},
		"another issuer":            {set("iss", "https://other.example.com"), "invalid_id_token"},
		"an expired token":          {set("exp", time.Now().Add(-time.Hour).Unix()), "id_token_expired"},
		"no subject":                {set("sub", ""), "invalid_id_token"},
		"another authorized party":  {set("azp", "other"), "invalid_id_token"},
		"two audiences":             {set("aud", []string{clientID, "other"}), "invalid_id_token"},
		"another key":               {func(p *idp) { p.key = otherKey }, "invalid_id_token"},
		"another algorithm":         {func(p *idp) { p.alg = "PS256" }, "invalid_id_token"},
		"no ID token":               {func(p *idp) { p.noIDToken = true }, "no_id_token"},
		"a code that's refused":     {func(p *idp) { p.tokenError = "invalid_grant" }, "code_refused"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := f.provider(t, "Company SSO")
			f.user(t, "ann@example.com")
			tc.do(f.idp)
			_, err := f.signIn(t, p)
			f.checkRefused(t, name, err, oidc.ErrSignInFailed, tc.reason)
			if n := f.count(t, "SELECT count(*) FROM oidc_links"); n != 0 {
				t.Errorf("%d links, want none", n)
			}
			for _, words := range []string{"words of the provider", "ey"} {
				if strings.Contains(fmt.Sprint(f.lastEvent(t, audit.AuthSignInFailed).Details), words) {
					t.Errorf("the event quotes %q", words)
				}
			}
		})
	}
}

func TestNoUser(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	before := f.count(t, "SELECT count(*) FROM users")
	_, err := f.signIn(t, p)
	f.checkRefused(t, "an address of nobody's", err, oidc.ErrUserNotFound, "user_not_found")
	if n := f.count(t, "SELECT count(*) FROM users"); n != before {
		t.Errorf("%d users, want %d: a sign-in creates none", n, before)
	}
	if !strings.Contains(oidc.ErrUserNotFound.Error(), "invite") {
		t.Error("the answer doesn't say to ask for an invite")
	}

	u := f.user(t, "ann@example.com")
	f.w.SetStatus(t, u, users.Disabled)
	_, err = f.signIn(t, p)
	f.checkRefused(t, "a disabled user, without a link", err, oidc.ErrUserNotFound, "user_disabled")
	f.w.SetStatus(t, u, users.Active)
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "DELETE FROM sessions")
	f.w.SetStatus(t, u, users.Disabled)
	_, err = f.signIn(t, p)
	f.checkRefused(t, "a disabled user, linked", err, oidc.ErrUserNotFound, "user_disabled")
}

// A removed user's links go: their identity is nobody's.
func TestRemovedUser(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return f.s.UserRemoved(ctx, q, u.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.w.SetStatus(t, u, users.Removed)
	f.exec(t, "DELETE FROM sessions")
	_, err = f.signIn(t, p)
	if !errors.Is(err, oidc.ErrUserNotFound) || f.count(t, "SELECT count(*) FROM oidc_links") != 0 {
		t.Errorf("a removed user: error %v, want sso_user_not_found and no link", err)
	}
}

// Another identity with a linked user's address, as after the provider gave
// the address to someone else, doesn't get the user, until an admin unlinks.
func TestLinkIsUnique(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "DELETE FROM sessions")
	f.idp.claims = func(c map[string]any) { c["sub"] = "subject-2" }
	_, err := f.signIn(t, p)
	f.checkRefused(t, "another identity", err, oidc.ErrAlreadyLinked, "linked_to_another_identity")

	list := f.links(t, u.ID)
	if len(list) != 1 || list[0].Subject != "subject-1" || list[0].Provider.Name != "Company SSO" {
		t.Fatalf("the links are %+v", list)
	}
	unlink := func(userID string) error {
		return f.w.DB.WriteTx(f.admin, func(ctx context.Context, q *queries.Queries) error {
			return f.s.Unlink(ctx, q, userID, list[0].ID)
		})
	}
	if err := unlink(f.w.User(t).ID); !errors.Is(err, oidc.ErrLinkNotFound) {
		t.Errorf("Unlink of another user's link: %v, want ErrLinkNotFound", err)
	}
	if err := unlink(u.ID); err != nil {
		t.Fatal(err)
	}
	if e := f.lastEvent(t, audit.UserOIDCUnlinked); e.TargetID != u.ID {
		t.Errorf("user.oidc_unlinked is %+v", e)
	}
	if si, err := f.signIn(t, p); err != nil || si.User.ID != u.ID {
		t.Errorf("after the unlink: user %s, error %v", si.User.ID, err)
	}
	if list = f.links(t, u.ID); len(list) != 1 || list[0].Subject != "subject-2" {
		t.Errorf("after the unlink, the links are %+v", list)
	}
}

func (f *fixture) links(t *testing.T, userID string) []oidc.Link {
	t.Helper()
	list, err := f.s.ListUserLinks(t.Context(), f.w.DB.Read(), userID, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A user whose domain a provider enforces signs in through no other.
func TestEnforcedDomain(t *testing.T) {
	f := newFixture(t)
	f.user(t, "ann@example.com")
	enforcing := f.provider(t, "Company SSO", func(np *oidc.NewProvider) { np.EnforcedDomains = []string{"Example.com "} })
	if !slices.Equal(enforcing.EnforcedDomains, []string{"example.com"}) {
		t.Errorf("the domains are %q", enforcing.EnforcedDomains)
	}
	other := f.provider(t, "Other")
	_, err := f.signIn(t, other)
	f.checkRefused(t, "another provider", err, oidc.ErrOtherProvider, "domain_enforced_by_another_provider")
	if _, err := f.signIn(t, enforcing); err != nil {
		t.Errorf("the enforcing provider: %v", err)
	}
	if _, err := f.s.Update(f.admin, enforcing.ID, oidc.Update{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.signIn(t, other); err != nil {
		t.Errorf("another provider once the enforcing one is disabled: %v", err)
	}
}

// Disabling a provider, or changing its client, ends the sign-ins under way.
func TestProviderChangesMeanwhile(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	f.user(t, "ann@example.com")
	r := f.start(t, p)
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	_, err := f.callback(t, r)
	f.checkRefused(t, "a disabled provider", err, oidc.ErrProviderNotFound, "provider_disabled")
	if _, err := f.s.Start(t.Context(), p.ID); !errors.Is(err, oidc.ErrProviderNotFound) {
		t.Errorf("Start at a disabled provider: %v", err)
	}
	if list, err := f.s.ListEnabled(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("ListEnabled = %v, %v, want none", list, err)
	}
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	r = f.start(t, p)
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{ClientSecret: secret.FromString("another secret")}); err != nil {
		t.Fatal(err)
	}
	_, err = f.callback(t, r)
	f.checkRefused(t, "a new client secret", err, oidc.ErrInvalidAttempt, "unknown_state")
}

func TestMovedIssuer(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	other := newIDP(t)
	roots := f.idp.roots()
	roots.AddCert(other.Certificate())
	oidc.AllowLoopback(f.s, roots)
	to := other.URL
	_, err := f.s.Update(f.admin, p.ID, oidc.Update{Issuer: &to})
	checkDetail(t, "a new issuer without the secret", err, "body.client_secret")
	if len(other.hits) != 0 {
		t.Errorf("the refused update asked the new issuer for %q", other.hits)
	}
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{Issuer: &to, ClientSecret: secret.FromString(clientSecret)}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.links(t, u.ID)); n != 0 {
		t.Errorf("%d links after the issuer changed, want none", n)
	}
	if e := f.lastEvent(t, audit.UserOIDCUnlinked); e.TargetID != u.ID {
		t.Errorf("user.oidc_unlinked is %+v", e)
	}
}

// checkDetail checks that err is a validation error with a detail at the
// location.
func checkDetail(t *testing.T, name string, err error, location string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || !slices.ContainsFunc(e.Details, func(d apperr.Detail) bool { return d.Location == location }) {
		t.Errorf("%s: error %v, want one at %s", name, err, location)
	}
}

func TestProviderValidation(t *testing.T) {
	f := newFixture(t)
	f.provider(t, "Taken")
	for name, tc := range map[string]struct {
		do       func(*oidc.NewProvider)
		location string
	}{
		"no name":           {func(p *oidc.NewProvider) { p.Name = " " }, "body.name"},
		"a taken name":      {func(p *oidc.NewProvider) { p.Name = "taken" }, "body.name"},
		"plain HTTP":        {func(p *oidc.NewProvider) { p.Issuer = "http://id.example.com" }, "body.issuer"},
		"a file":            {func(p *oidc.NewProvider) { p.Issuer = "file:///etc/passwd" }, "body.issuer"},
		"a user":            {func(p *oidc.NewProvider) { p.Issuer = "https://a:b@id.example.com" }, "body.issuer"},
		"a query":           {func(p *oidc.NewProvider) { p.Issuer += "?x=1" }, "body.issuer"},
		"no client":         {func(p *oidc.NewProvider) { p.ClientID = "" }, "body.client_id"},
		"no secret":         {func(p *oidc.NewProvider) { p.ClientSecret = secret.Value{} }, "body.client_secret"},
		"no openid":         {func(p *oidc.NewProvider) { p.Scopes = []string{"email"} }, "body.scopes"},
		"a wildcard domain": {func(p *oidc.NewProvider) { p.EnforcedDomains = []string{"*.example.com"} }, "body.enforced_domains[0]"},
	} {
		np := oidc.NewProvider{Name: "New", Issuer: f.idp.URL, ClientID: clientID, ClientSecret: secret.FromString(clientSecret)}
		tc.do(&np)
		_, err := f.s.Create(f.admin, np)
		checkDetail(t, name, err, tc.location)
		if err != nil && strings.Contains(err.Error(), clientSecret) {
			t.Errorf("%s: the error quotes the secret", name)
		}
	}
}

func TestDiscoveryProblems(t *testing.T) {
	f := newFixture(t)
	for name, tc := range map[string]struct {
		doc  func(map[string]any)
		want string
	}{
		"another issuer":      {func(d map[string]any) { d["issuer"] = "https://other.example.com" }, "names another issuer"},
		"a plain token URL":   {func(d map[string]any) { d["token_endpoint"] = "http://id.example.com/token" }, "token_endpoint"},
		"a plain JWKS URL":    {func(d map[string]any) { d["jwks_uri"] = "http://id.example.com/keys" }, "jwks_uri"},
		"a script to sign in": {func(d map[string]any) { d["authorization_endpoint"] = "javascript:alert(1)" }, "authorization_endpoint"},
		"no S256":             {func(d map[string]any) { d["code_challenge_methods_supported"] = []string{"plain"} }, "S256"},
		"no client secret":    {func(d map[string]any) { d["token_endpoint_auth_methods_supported"] = []string{"none"} }, "client_secret_basic"},
	} {
		f.idp.doc = tc.doc
		_, err := f.s.Create(f.admin, oidc.NewProvider{Name: name, Issuer: f.idp.URL, ClientID: clientID, ClientSecret: secret.FromString(clientSecret)})
		e, ok := errors.AsType[*apperr.Error](err)
		if !ok || e.Code != "oidc_discovery_failed" || !strings.Contains(e.Message, tc.want) {
			t.Errorf("%s: error %v, want oidc_discovery_failed about %s", name, err, tc.want)
		}
	}
	if n := f.count(t, "SELECT count(*) FROM oidc_providers"); n != 0 {
		t.Errorf("%d providers, want none", n)
	}
}

// TestGuard checks that the egress guard covers each kind of request: the
// discovery, the token and the keys, by turning it on just before each.
func TestGuard(t *testing.T) {
	t.Run("discovery", func(t *testing.T) {
		f := newFixture(t)
		oidc.Guarded(f.s, f.idp.roots())
		for _, issuer := range []string{f.idp.URL, "https://169.254.169.254", "https://[::1]:1"} {
			_, err := f.s.Create(f.admin, oidc.NewProvider{Name: "X", Issuer: issuer, ClientID: clientID, ClientSecret: secret.FromString(clientSecret)})
			if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != "oidc_discovery_failed" {
				t.Errorf("Create at %s: %v, want oidc_discovery_failed", issuer, err)
			}
		}
		if len(f.idp.hits) != 0 {
			t.Errorf("the provider got %q, want nothing", f.idp.hits)
		}
	})
	t.Run("token", func(t *testing.T) {
		f := newFixture(t)
		p := f.provider(t, "Company SSO")
		f.user(t, "ann@example.com")
		r := f.start(t, p)
		oidc.Guarded(f.s, f.idp.roots())
		_, err := f.callback(t, r)
		f.checkRefused(t, "the token's request", err, oidc.ErrProviderUnavailable, "provider_unavailable")
		if slices.Contains(f.idp.hits, "/token") {
			t.Error("the token endpoint got the code")
		}
	})
	t.Run("keys", func(t *testing.T) {
		// The document names its keys at an address that the guard refuses,
		// which the client that allows loopback refuses too.
		f := newFixture(t)
		f.idp.doc = func(d map[string]any) { d["jwks_uri"] = "https://169.254.169.254/keys" }
		p := f.provider(t, "Company SSO")
		f.user(t, "ann@example.com")
		began := time.Now()
		_, err := f.signIn(t, p)
		f.checkRefused(t, "the keys' request", err, oidc.ErrSignInFailed, "invalid_id_token")
		if time.Since(began) > 5*time.Second || !strings.Contains(f.logs.String(), "host=169.254.169.254") {
			t.Errorf("the guard didn't refuse the keys' address at once:\n%s", f.logs)
		}
	})
	t.Run("redirects", func(t *testing.T) {
		f := newFixture(t)
		target := newIDP(t)
		f.idp.Config.Handler = http.RedirectHandler(target.URL, http.StatusFound)
		_, err := f.s.Create(f.admin, oidc.NewProvider{Name: "X", Issuer: f.idp.URL, ClientID: clientID, ClientSecret: secret.FromString(clientSecret)})
		if err == nil || len(target.hits) != 0 {
			t.Errorf("Create at an issuer that redirects: %v, with the requests %q there", err, target.hits)
		}
	})
}

// Renaming and disabling a provider work while it's down; a sign-in says so.
func TestProviderDown(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	f.idp.Close()
	oidc.DropDiscovery(f.s)
	if _, err := f.s.Start(t.Context(), p.ID); !errors.Is(err, oidc.ErrProviderUnavailable) {
		t.Errorf("Start: %v, want ErrProviderUnavailable", err)
	}
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{Scopes: &[]string{"openid", "email", "profile"}}); err == nil {
		t.Error("Update of the scopes: no error, want oidc_discovery_failed")
	}
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{Name: new("Renamed"), Enabled: new(false)}); err != nil {
		t.Errorf("Update to rename and disable: %v", err)
	}
}

func TestPermissions(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	member := testworld.As(t.Context(), f.w.User(t))
	for name, call := range map[string]func() error{
		"List": func() error { _, err := f.s.List(member, "", 10); return err },
		"Get":  func() error { _, err := f.s.Get(member, p.ID); return err },
		"Create": func() error {
			_, err := f.s.Create(member, oidc.NewProvider{})
			return err
		},
		"Update": func() error { _, err := f.s.Update(member, p.ID, oidc.Update{}); return err },
		"Delete": func() error { return f.s.Delete(member, p.ID) },
	} {
		if e, ok := errors.AsType[*apperr.Error](call()); !ok || e.Code != "permission_denied" {
			t.Errorf("%s without a permission: %v, want permission_denied", name, e)
		}
	}
}

func TestLimitAndDelete(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	u := f.user(t, "ann@example.com")
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Delete(f.admin, p.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.links(t, u.ID)) != 0 || f.count(t, "SELECT count(*) FROM oidc_attempts") != 0 {
		t.Error("the links and the attempts outlive the provider")
	}
	if n := f.count(t, "SELECT count(*) FROM sessions WHERE revoked_at IS NULL AND provider_name = 'Company SSO'"); n != 1 {
		t.Errorf("%d sessions of the deleted provider, want 1 that goes on", n)
	}
	if err := f.s.Delete(f.admin, p.ID); !errors.Is(err, oidc.ErrProviderNotFound) {
		t.Errorf("a second Delete: %v", err)
	}
	for i := range oidc.MaxProviders {
		f.provider(t, fmt.Sprintf("Provider %d", i))
	}
	_, err := f.s.Create(f.admin, oidc.NewProvider{Name: "One more", Issuer: f.idp.URL, ClientID: clientID, ClientSecret: secret.FromString(clientSecret)})
	if !errors.Is(err, oidc.ErrLimitReached) {
		t.Errorf("a provider more than the limit: %v", err)
	}
}

func TestCleanup(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	f.start(t, p)
	f.advance(23 * time.Hour)
	f.start(t, p)
	f.advance(2 * time.Hour)
	if n, err := f.s.DeleteOldAttempts(t.Context()); n != 1 || err != nil {
		t.Errorf("DeleteOldAttempts = %d, %v, want 1", n, err)
	}
}

// TestSecretStaysSecret checks that the client secret, the attempts' tokens,
// the nonces, the verifiers and the codes are in neither the log, nor the
// audit log, nor the database's files.
func TestSecretStaysSecret(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	f.user(t, "ann@example.com")
	r := f.start(t, p)
	if _, err := f.callback(t, r); err != nil {
		t.Fatal(err)
	}
	f.idp.tokenError = "invalid_client"
	if _, err := f.signIn(t, p); err == nil {
		t.Fatal("no error")
	}
	if _, err := f.s.Update(f.admin, p.ID, oidc.Update{ClientSecret: secret.FromString(clientSecret + "2")}); err != nil {
		t.Fatal(err)
	}
	places := map[string]string{"the log": f.logs.String()}
	list, err := f.w.Audit.List(f.admin, audit.Filter{}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var events strings.Builder
	for _, e := range list {
		events.Write(e.Details)
	}
	places["the audit log"] = events.String()
	files, err := filepath.Glob(f.w.DB.Path() + "*")
	if err != nil || len(files) == 0 {
		t.Fatalf("the database's files are %q, %v", files, err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name) //nolint:gosec // G304: the test's own database.
		if err != nil {
			t.Fatal(err)
		}
		places[filepath.Base(name)] = string(b)
	}
	for place, text := range places {
		for what, s := range map[string]string{
			"client secret": clientSecret, "state": r.State, "attempt token": string(r.AttemptToken.Reveal()), "code": r.Code,
		} {
			if strings.Contains(text, s) {
				t.Errorf("%s has the %s", place, what)
			}
		}
	}
}
