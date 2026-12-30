package oidc_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/oidc/oidcapi"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// apiClient calls f's service over HTTP, as the client with the bearer token.
type apiClient struct {
	h   http.Handler
	tok string
	// answers are the bodies of every answer.
	answers strings.Builder
}

func (c *apiClient) call(t *testing.T, method, path, body string, out any) int {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.tok != "" {
		r.Header.Set("Authorization", "Bearer "+c.tok)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, r)
	c.answers.WriteString(rec.Body.String())
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s = %d %s: %v", method, path, rec.Code, rec.Body, err)
		}
	}
	return rec.Code
}

// TestAPI signs in over the API with a provider that it creates there, and
// checks that no answer has the client secret.
func TestAPI(t *testing.T) {
	f := newFixture(t)
	log := slog.New(slog.DiscardHandler)
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): f.s.Sessions}}, log)
	oidcapi.RegisterSignIns(a, f.s)
	oidcapi.RegisterProviders(a, f.s)
	authapi.RegisterAccount(a, f.s.Sessions)

	adminUser := f.w.User(t, rbac.AdminRole)
	var adminToken string
	err := f.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := f.s.Sessions.CreateSession(ctx, q, adminUser.ID, auth.MethodPassword)
		adminToken = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.user(t, "ann@example.com")
	admin, anyone := &apiClient{h: a, tok: adminToken}, &apiClient{h: a}

	const settings = "/api/v1/settings/oidc-providers"
	create, _ := json.Marshal(map[string]any{
		"name": "Company SSO", "issuer": f.idp.URL, "client_id": clientID, "client_secret": clientSecret, "enforced_domains": []string{"example.net"},
	})
	if code := anyone.call(t, "GET", settings, "", nil); code != http.StatusUnauthorized {
		t.Errorf("the settings without a session = %d, want 401", code)
	}
	var p oidcapi.OIDCProvider
	if code := admin.call(t, "POST", settings, string(create), &p); code != http.StatusCreated || p.RedirectURI != redirectURI || !p.Enabled {
		t.Fatalf("create = %d, %+v", code, p)
	}
	if code := admin.call(t, "PATCH", settings+"/"+p.ID, `{"scopes":["openid","email","profile"],"enforced_domains":[]}`, &p); code != http.StatusOK ||
		len(p.Scopes) != 3 || len(p.EnforcedDomains) != 0 {
		t.Errorf("update = %d, %+v", code, p)
	}
	admin.call(t, "GET", settings, "", nil)
	admin.call(t, "GET", settings+"/"+p.ID, "", nil)

	var offered struct {
		Items []map[string]any `json:"items"`
	}
	anyone.call(t, "GET", "/api/v1/auth/oidc/providers", "", &offered)
	if len(offered.Items) != 1 || len(offered.Items[0]) != 2 || offered.Items[0]["name"] != "Company SSO" {
		t.Errorf("the sign-in page's providers are %v, want the ID and the name alone", offered.Items)
	}
	var st oidcapi.StartedOIDCSignIn
	if code := anyone.call(t, "POST", "/api/v1/auth/oidc/"+p.ID+"/start", "", &st); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	code, state := f.idp.signIn(t, st.AuthorizationURL)
	body, _ := json.Marshal(oidcapi.OIDCCallbackRequest{Code: code, State: state, AttemptToken: st.AttemptToken})
	var in struct {
		Token   string `json:"token"`
		Session struct {
			Method   string                   `json:"method"`
			Provider *authapi.SessionProvider `json:"provider"`
		} `json:"session"`
	}
	path := "/api/v1/auth/oidc/" + p.ID + "/callback"
	if code := anyone.call(t, "POST", path, string(body), &in); code != http.StatusOK || in.Session.Method != "oidc" ||
		in.Session.Provider == nil || in.Session.Provider.Name != "Company SSO" {
		t.Fatalf("callback = %d, %+v", code, in)
	}
	var problem struct {
		Code string `json:"code"`
	}
	if code := anyone.call(t, "POST", path, string(body), &problem); code != http.StatusUnauthorized || problem.Code != "invalid_or_expired_oidc_attempt" {
		t.Errorf("a second callback = %d %s", code, problem.Code)
	}
	ann := &apiClient{h: a, tok: in.Token}
	if code := ann.call(t, "GET", "/api/v1/me", "", nil); code != http.StatusOK {
		t.Errorf("GET /me with the new session = %d", code)
	}
	if code := ann.call(t, "GET", settings, "", nil); code != http.StatusForbidden {
		t.Errorf("the settings as a member = %d, want 403", code)
	}
	if code := admin.call(t, "DELETE", settings+"/"+p.ID, "", nil); code != http.StatusNoContent {
		t.Errorf("delete = %d", code)
	}
	for _, c := range []*apiClient{admin, anyone, ann} {
		if strings.Contains(c.answers.String(), clientSecret) || strings.Contains(c.answers.String(), "client_secret") {
			t.Errorf("an answer has the client secret:\n%s", c.answers.String())
		}
	}
}

// TestUserLinks checks the user administration's part: who may list and
// delete a user's links, and that a removal deletes them.
func TestUserLinks(t *testing.T) {
	f := newFixture(t)
	p := f.provider(t, "Company SSO")
	ua := useradmin.New(f.w.DB, f.w.RBAC, f.s.Sessions, pats.New(f.w.DB, f.w.RBAC, f.w.Audit, nil, nil, f.s.Log), f.w.Audit)
	ua.SetSSO(f.s)
	u := f.user(t, "ann@example.com")
	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	list, err := ua.ListOIDCLinks(f.admin, u.ID, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListOIDCLinks = %v, %v", list, err)
	}

	manager := f.w.User(t)
	role := f.w.Role(t, rbac.ScopePlatform, rbac.UsersRead, rbac.UsersManage)
	f.w.Grant(t, manager, role.Name)
	asManager, asMember := testworld.As(t.Context(), manager), testworld.As(t.Context(), f.w.User(t))
	if _, err := ua.ListOIDCLinks(asMember, u.ID, "", 10); !hasCode(err, "permission_denied") {
		t.Errorf("ListOIDCLinks as a member: %v", err)
	}
	if err := ua.UnlinkOIDC(asMember, u.ID, list[0].ID); !hasCode(err, "permission_denied") {
		t.Errorf("UnlinkOIDC as a member: %v", err)
	}
	// Only an admin unlinks an admin: the next account with their address
	// would be linked.
	f.w.Grant(t, u, rbac.AdminRole)
	if err := ua.UnlinkOIDC(asManager, u.ID, list[0].ID); !hasCode(err, "escalation_denied") {
		t.Errorf("UnlinkOIDC of an admin as a manager: %v", err)
	}
	f.w.Revoke(t, u, rbac.AdminRole)
	if err := ua.UnlinkOIDC(asManager, u.ID, list[0].ID); err != nil {
		t.Errorf("UnlinkOIDC as a manager: %v", err)
	}
	if err := ua.UnlinkOIDC(asManager, u.ID, list[0].ID); !errors.Is(err, oidc.ErrLinkNotFound) {
		t.Errorf("a second UnlinkOIDC: %v", err)
	}

	if _, err := f.signIn(t, p); err != nil {
		t.Fatal(err)
	}
	if err := ua.Remove(f.admin, u.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, "SELECT count(*) FROM oidc_links"); n != 0 {
		t.Errorf("%d links of a removed user, want none", n)
	}
	if _, err := f.signIn(t, p); !errors.Is(err, oidc.ErrUserNotFound) {
		t.Errorf("a removed user's sign-in: %v", err)
	}
	if _, err := f.w.Users.GetByEmail(t.Context(), f.w.DB.Read(), "ann@example.com"); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("the sign-in made a user: %v", err)
	}
}

func hasCode(err error, code string) bool {
	e, ok := errors.AsType[*apperr.Error](err)
	return ok && e.Code == code
}
