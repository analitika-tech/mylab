package oidc_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/pats/patsapi"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// lab is f's service behind the API of a master that requires MFA, with one
// more operation, GET /api/v1/probe, which any signed-in user may call.
type lab struct {
	*fixture
	h http.Handler
}

func newLab(t *testing.T) *lab {
	t.Helper()
	f := newFixture(t)
	log := slog.New(slog.DiscardHandler)
	s := auth.New(f.w.DB, f.w.Users, f.w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour, MFARequired: true})
	tokens := pats.New(f.w.DB, f.w.RBAC, f.w.Audit, nil, nil, log)
	a := api.New(api.Config{MFARequired: true, Authenticators: map[string]api.Authenticator{
		string(token.Session): s, string(token.PAT): tokens,
	}}, log)
	authapi.RegisterAccount(a, s)
	authapi.RegisterDeviceLogins(a, auth.NewDeviceLogins(s, "https://lab.example.com/"))
	patsapi.RegisterTokens(a, tokens)
	api.Register(a, api.Operation{
		Operation:  huma.Operation{OperationID: "probe", Method: http.MethodGet, Path: "/api/v1/probe"},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	return &lab{fixture: f, h: a}
}

func (l *lab) as(tok string) *apiClient { return &apiClient{h: l.h, tok: tok} }

// sso signs the idp's user in through p, and returns the session's token.
func (l *lab) sso(t *testing.T, p oidc.Provider) string {
	t.Helper()
	si, err := l.signIn(t, p)
	if err != nil {
		t.Fatal(err)
	}
	return string(si.Token.Reveal())
}

// session creates a session of u's of another method.
func (l *lab) session(t *testing.T, u users.User, m auth.Method) string {
	t.Helper()
	var tok string
	if err := l.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := l.s.Sessions.CreateSession(ctx, q, u.ID, m)
		tok = string(v.Reveal())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return tok
}

// startDevice starts a device login, and approve approves it with a session.
func (l *lab) startDevice(t *testing.T) (deviceCode, userCode string) {
	t.Helper()
	var st struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	if code := l.as("").call(t, "POST", "/api/v1/auth/device-logins", `{"client_name":"labctl"}`, &st); code >= 300 {
		t.Fatalf("starting a device login = %d", code)
	}
	return st.DeviceCode, st.UserCode
}

func (l *lab) approve(t *testing.T, tok, userCode string) int {
	t.Helper()
	return l.as(tok).call(t, "POST", "/api/v1/auth/device-logins/approve", `{"user_code":"`+userCode+`"}`, nil)
}

func (l *lab) redeem(t *testing.T, deviceCode string) (string, int) {
	t.Helper()
	var si struct {
		Token string `json:"token"`
	}
	code := l.as("").call(t, "POST", "/api/v1/auth/device-logins/redeem", `{"device_code":"`+deviceCode+`"}`, &si)
	return si.Token, code
}

// device logs a client in, approved with the session.
func (l *lab) device(t *testing.T, tok string) string {
	t.Helper()
	deviceCode, userCode := l.startDevice(t)
	if code := l.approve(t, tok, userCode); code != http.StatusNoContent {
		t.Fatalf("approving a device login = %d", code)
	}
	got, code := l.redeem(t, deviceCode)
	if code != http.StatusOK {
		t.Fatalf("redeeming a device login = %d", code)
	}
	return got
}

// pat creates a personal access token with the session, and returns the
// answer's status too.
func (l *lab) pat(t *testing.T, tok, name, projectID string) (string, int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "permissions": []string{"project.read"}, "project_ids": []string{projectID},
		"expires_at": time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)})
	var pat struct {
		Token string `json:"token"`
	}
	code := l.as(tok).call(t, "POST", "/api/v1/me/tokens", string(body), &pat)
	return pat.Token, code
}

// checkProbe checks what the credential gets from an operation for users.
func (l *lab) checkProbe(t *testing.T, what, tok string, want int) {
	t.Helper()
	if code := l.as(tok).call(t, "GET", "/api/v1/probe", "", nil); code != want {
		t.Errorf("%s: %d, want %d", what, code, want)
	}
}

func (l *lab) checkRequired(t *testing.T, what, tok string, want bool) {
	t.Helper()
	var me struct {
		MFA struct {
			Enabled  bool `json:"enabled"`
			Required bool `json:"required"`
		} `json:"mfa"`
	}
	if code := l.as(tok).call(t, "GET", "/api/v1/me", "", &me); code != http.StatusOK || me.MFA.Enabled || me.MFA.Required != want {
		t.Errorf("%s: GET /me = %d %+v, want required %v", what, code, me.MFA, want)
	}
}

// With MFA required, a session of single sign-on doesn't have its user
// enroll, and neither do the device logins and the tokens that it makes. The
// same user's other sessions do.
func TestMFARequiredIsTheProviders(t *testing.T) {
	l := newLab(t)
	p := l.provider(t, "Company SSO")
	u := l.user(t, "ann@example.com")
	project := l.w.Project(t, u)
	sso := l.sso(t, p)
	l.checkProbe(t, "single sign-on", sso, http.StatusNoContent)
	l.checkRequired(t, "single sign-on", sso, false)

	device := l.device(t, sso)
	l.checkProbe(t, "a device login", device, http.StatusNoContent)
	l.checkRequired(t, "a device login", device, false)
	l.checkProbe(t, "a device login that a device login approved", l.device(t, device), http.StatusNoContent)
	pat, code := l.pat(t, sso, "ci", project)
	if code != http.StatusCreated {
		t.Fatalf("creating a token = %d", code)
	}
	l.checkProbe(t, "a token", pat, http.StatusNoContent)
	l.checkRequired(t, "a token", pat, false)

	for _, m := range []auth.Method{auth.MethodPassword, auth.MethodSignInLink, auth.MethodInvite} {
		tok := l.session(t, u, m)
		l.checkProbe(t, string(m), tok, http.StatusForbidden)
		l.checkRequired(t, string(m), tok, true)
		_, userCode := l.startDevice(t)
		if code := l.approve(t, tok, userCode); code != http.StatusForbidden {
			t.Errorf("%s: approving a device login = %d, want 403", m, code)
		}
		if _, code := l.pat(t, tok, "more", project); code != http.StatusForbidden {
			t.Errorf("%s: creating a token = %d, want 403", m, code)
		}
	}
	// A login that an enrolled user approves without single sign-on, and a
	// token that they create so, don't outlive their MFA.
	l.exec(t, "INSERT INTO user_mfa (user_id, seed, confirmed_at) VALUES (?, x'00', 1)", u.ID)
	link := l.session(t, u, auth.MethodSignInLink)
	device = l.device(t, link)
	if pat, code = l.pat(t, link, "enrolled", project); code != http.StatusCreated {
		t.Fatalf("creating a token = %d", code)
	}
	l.checkProbe(t, "an enrolled user's device login", device, http.StatusNoContent)
	l.exec(t, "DELETE FROM user_mfa")
	l.checkProbe(t, "a device login of a link's session", device, http.StatusForbidden)
	l.checkProbe(t, "a token of a link's session", pat, http.StatusForbidden)
	l.checkProbe(t, "single sign-on, still", sso, http.StatusNoContent)
}

// What takes a provider from its users ends the sessions that it started,
// and no others, in the change's transaction, each on record.
func TestProviderSessionsEnd(t *testing.T) {
	moved := newIDP(t)
	for _, tc := range []struct {
		name   string
		reason string
		// everyone is whether the change is the whole provider's, not Ann's
		// alone.
		everyone bool
		action   audit.Action
		change   func(l *lab, p oidc.Provider, u users.User) error
	}{
		{"disable", "provider_disabled", true, audit.OIDCProviderUpdated, func(l *lab, p oidc.Provider, _ users.User) error {
			_, err := l.s.Update(l.admin, p.ID, oidc.Update{Enabled: new(false)})
			return err
		}},
		{"delete", "provider_deleted", true, audit.OIDCProviderDeleted, func(l *lab, p oidc.Provider, _ users.User) error {
			return l.s.Delete(l.admin, p.ID)
		}},
		{"issuer", "provider_issuer_changed", true, audit.OIDCProviderUpdated, func(l *lab, p oidc.Provider, _ users.User) error {
			_, err := l.s.Update(l.admin, p.ID, oidc.Update{Issuer: &moved.URL, ClientSecret: secret.FromString(clientSecret)})
			return err
		}},
		{"unlink", "oidc_unlinked", false, "", func(l *lab, _ oidc.Provider, u users.User) error {
			return l.w.DB.WriteTx(l.admin, func(ctx context.Context, q *queries.Queries) error {
				i := slices.IndexFunc(l.links(t, u.ID), func(x oidc.Link) bool { return x.Provider.Name == "Company SSO" })
				return l.s.Unlink(ctx, q, u.ID, l.links(t, u.ID)[i].ID)
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t)
			roots := l.idp.roots()
			roots.AddCert(moved.Certificate())
			oidc.AllowLoopback(l.s, roots)
			p, other := l.provider(t, "Company SSO"), l.provider(t, "Other")
			ann, bob := l.user(t, "ann@example.com"), l.user(t, "bob@example.com")
			project := l.w.Project(t, ann)
			sso, sso2, elsewhere := l.sso(t, p), l.sso(t, p), l.sso(t, other)
			device := l.device(t, sso)
			pat, code := l.pat(t, sso, "ci", project)
			if code != http.StatusCreated {
				t.Fatalf("creating a token = %d", code)
			}
			approved, userCode := l.startDevice(t)
			approvedElsewhere, userCodeElsewhere := l.startDevice(t)
			l.approve(t, sso, userCode)
			l.approve(t, elsewhere, userCodeElsewhere)
			l.idp.claims = func(c map[string]any) { c["sub"], c["email"] = "subject-bob", "bob@example.com" }
			bobs := l.sso(t, p)
			// With MFA on, a link's session gets past the enrollment.
			l.exec(t, "INSERT INTO user_mfa (user_id, seed, confirmed_at) VALUES (?, x'00', 1)", ann.ID)
			link := l.session(t, ann, auth.MethodSignInLink)

			// A change that takes nobody's sign-in ends no session.
			if _, err := l.s.Update(l.admin, p.ID, oidc.Update{Name: new("Renamed"), EnforcedDomains: &[]string{"example.net"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := l.s.Update(l.admin, p.ID, oidc.Update{Name: new("Company SSO")}); err != nil {
				t.Fatal(err)
			}
			l.checkProbe(t, "after a rename", sso, http.StatusNoContent)

			if err := tc.change(l, p, ann); err != nil {
				t.Fatal(err)
			}
			l.checkProbe(t, "the provider's session", sso, http.StatusUnauthorized)
			l.checkProbe(t, "the provider's other session", sso2, http.StatusUnauthorized)
			want, ended := http.StatusNoContent, 2
			if tc.everyone {
				want, ended = http.StatusUnauthorized, 3
			}
			l.checkProbe(t, "another user's session", bobs, want)
			l.checkProbe(t, "another provider's session", elsewhere, http.StatusNoContent)
			l.checkProbe(t, "a link's session", link, http.StatusNoContent)
			// As when a user revokes one session.
			l.checkProbe(t, "the device login that the session approved", device, http.StatusNoContent)
			l.checkProbe(t, "the token that the session created", pat, http.StatusNoContent)
			if _, code := l.redeem(t, approved); code != http.StatusUnauthorized {
				t.Errorf("redeeming what the ended session approved = %d, want 401", code)
			}
			if _, code := l.redeem(t, approvedElsewhere); code != http.StatusOK {
				t.Errorf("redeeming what another session approved = %d, want 200", code)
			}

			list, err := l.w.Audit.List(l.admin, audit.Filter{ActionPrefix: string(audit.SessionRevoked)}, "", 10)
			if err != nil || len(list) != ended {
				t.Fatalf("%d session.revoked, %v, want %d", len(list), err, ended)
			}
			for _, e := range list {
				var d map[string]any
				if err := json.Unmarshal(e.Details, &d); err != nil {
					t.Fatal(err)
				}
				if d["reason"] != tc.reason || (d["user_id"] != ann.ID && d["user_id"] != bob.ID) || e.Actor.Type != audit.ActorUser {
					t.Errorf("session.revoked by %+v: %v, want the reason %s", e.Actor, d, tc.reason)
				}
			}
			if tc.action != "" {
				if e := l.lastEvent(t, tc.action); e.Details["sessions_revoked"] != float64(ended) {
					t.Errorf("%s has %v, want %d sessions_revoked", tc.action, e.Details, ended)
				}
			}
		})
	}
}

// A change that fails ends no session: they're one transaction.
func TestFailedUnlinkEndsNoSession(t *testing.T) {
	l := newLab(t)
	p := l.provider(t, "Company SSO")
	u := l.user(t, "ann@example.com")
	sso := l.sso(t, p)
	err := l.w.DB.WriteTx(l.admin, func(ctx context.Context, q *queries.Queries) error {
		if err := l.s.Unlink(ctx, q, u.ID, l.links(t, u.ID)[0].ID); err != nil {
			t.Error(err)
		}
		return context.Canceled
	})
	if err == nil || len(l.links(t, u.ID)) != 1 {
		t.Fatalf("the change went through: %v", err)
	}
	l.checkProbe(t, "the session", sso, http.StatusNoContent)
}
