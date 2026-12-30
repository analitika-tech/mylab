//go:build e2e

package e2e

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dexIssuer is Dex's issuer URL, for the master and for the client
// (compose.test.yaml, and dev/compose.yaml in the lab).
const dexIssuer = "https://dex.localhost:5556"

// workSecret reads a secret that env.sh or make lab-secrets created.
func (s *suite) workSecret(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", name)) //nolint:gosec // G304: the suite's own secrets.
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// ssoAttempt is a sign-in that a browser started: its token, which the
// browser keeps, and what the provider answered.
type ssoAttempt struct {
	token, code, state string
}

// dexCurl runs curl in the client, in place of a browser at Dex, with the
// cookies of the attempt's jar. curl takes *.localhost for the loopback
// address, so --connect-to names Dex's service. Dex's certificate isn't
// what's tested here: the master checks it.
func (s *suite) dexCurl(t *testing.T, jar string, stdin []byte, args ...string) string {
	t.Helper()
	return strings.TrimSpace(s.shIn(t, "client", stdin, append([]string{"curl", "-sS", "-k", "-o", "/dev/null",
		"--connect-to", "dex.localhost:5556:dex:5556", "-c", jar, "-b", jar}, args...)...))
}

// ssoStart starts a sign-in through the provider, and signs email in at Dex,
// as a browser does, up to Dex's redirect to the web UI's callback page,
// which it doesn't follow.
func (s *suite) ssoStart(t *testing.T, provider, email string) ssoAttempt {
	t.Helper()
	started := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/oidc/" + provider + "/start",
		want: http.StatusOK}).obj(t)
	a := ssoAttempt{token: started.str("attempt_token")}
	s.secret("a single sign-on's attempt", a.token)
	authorize := started.str("authorization_url")
	mustContain(t, "the authorization URL", authorize, dexIssuer+"/auth?", "code_challenge_method=S256", "nonce=", "state=")

	jar := strings.TrimSpace(s.sh(t, "client", "mktemp"))
	defer s.sh(t, "client", "rm", "-f", jar)
	form := s.dexCurl(t, jar, nil, "-L", "-w", "%{url_effective}", authorize)
	next := s.dexCurl(t, jar, []byte(s.workSecret(t, "dex-password")), "-w", "%{redirect_url}",
		"--data-urlencode", "login="+email, "--data-urlencode", "password@-", form)
	callback := masterURL + "/sign-in/oidc/callback?"
	for range 5 {
		if next == "" || strings.HasPrefix(next, callback) {
			break
		}
		next = s.dexCurl(t, jar, nil, "-w", "%{redirect_url}", next)
	}
	u, err := url.Parse(next)
	if err != nil || !strings.HasPrefix(next, callback) {
		t.Fatalf("Dex didn't send %s back to the callback page, but to %q (%v)", email, next, err)
	}
	a.code, a.state = u.Query().Get("code"), u.Query().Get("state")
	if a.code == "" || a.state == "" {
		t.Fatalf("Dex sent %s back without a code and a state", email)
	}
	return a
}

// ssoFinish posts the attempt to the provider's callback endpoint, as the
// web UI's callback page does. It returns the answer of a 200.
func (s *suite) ssoFinish(t *testing.T, provider string, a ssoAttempt, want int, code string) obj {
	t.Helper()
	res := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/oidc/" + provider + "/callback",
		body: map[string]string{"code": a.code, "state": a.state, "attempt_token": a.token}, want: want, code: code})
	if want != http.StatusOK {
		return nil
	}
	o := res.obj(t)
	s.secret("a session from single sign-on", o.str("token"))
	return o
}

// areaSSO: single sign-on with OpenID Connect (LATER-06), through Dex, with
// a user of the area's own whom it invites into e2e, one whose address Dex
// doesn't vouch for, and one of Dex's whom nobody invited.
func areaSSO(t *testing.T, s *suite) {
	const enforced = "example.test"
	admin := s.user(t, "admin")
	maintainerB := s.user(t, "maintainer-b")
	secret := s.workSecret(t, "dex-client-secret")
	s.secret("Dex's client secret", secret)
	s.secret("the password of Dex's users", s.workSecret(t, "dex-password"))
	user := s.mfaUser(t, admin, "sso-user")
	s.mfaUser(t, admin, "unverified")

	// 1. The admin saves Dex as a provider, which the master discovers. An
	// issuer without a discovery document isn't saved, and a project's
	// maintainer sees no provider.
	create := func(name, issuer string, want int, code string) result {
		return s.run(t, call{user: admin, args: []string{"oidc-provider", "create", name, "--issuer", issuer,
			"--client-id", "mylab", "--client-secret-file", "-", "-o", "json"}, stdin: []byte(secret), want: want, code: code})
	}
	create("nowhere", dexIssuer+"/nowhere", 3, "oidc_discovery_failed")
	dex := create("dex", dexIssuer, 0, "").obj(t)
	id := dex.str("id")
	mustEqual(t, "the redirect URI", dex.str("redirect_uri"), masterURL+"/sign-in/oidc/callback")
	s.labRefused(t, maintainerB, "permission_denied", "oidc-provider", "list")
	if find(s.labObj(t, admin, "oidc-provider", "list").items(), "id", id) == nil {
		t.Error("the list lacks the provider")
	}
	if out := s.lab(t, admin, "oidc-provider", "get", "dex", "-o", "json"); strings.Contains(out, secret) {
		t.Error("the provider's answer has its client secret")
	}
	if p := find(s.get(t, nil, "/api/v1/auth/oidc/providers").items(), "id", id); p == nil || p.str("name") != "dex" {
		t.Errorf("the sign-in page's provider is %v, want dex", p)
	}
	if _, body, _ := s.raw(t, http.MethodGet, "/sign-in"); !strings.Contains(string(body), "Continue with dex") {
		t.Error("the sign-in page has no button for the provider")
	}

	// 2. The invited user signs in, which links them, and signs in again.
	a := s.ssoStart(t, id, user.Email)
	signedIn := s.ssoFinish(t, id, a, http.StatusOK, "")
	mustEqual(t, "the user who signed in", signedIn.str("user.id"), user.ID)
	mustEqual(t, "the session's method", signedIn.str("session.method"), "oidc")
	mustEqual(t, "the session's provider", signedIn.str("session.provider.name"), "dex")
	user.Token = signedIn.str("token")
	s.get(t, user, "/api/v1/me")
	s.ssoFinish(t, id, s.ssoStart(t, id, user.Email), http.StatusOK, "")
	links := s.labObj(t, admin, "user", "oidc-link", "list", user.Email).items()
	if len(links) != 1 || links[0].str("email") != user.Email {
		t.Fatalf("the user's links are %v, want one", links)
	}

	// 3. A used state, a changed one and another browser's fail, and use the
	// attempt up.
	s.ssoFinish(t, id, a, http.StatusUnauthorized, "invalid_or_expired_oidc_attempt")
	changed, other := s.ssoStart(t, id, user.Email), s.ssoStart(t, id, user.Email)
	s.ssoFinish(t, id, ssoAttempt{token: changed.token, code: changed.code, state: changed.state + "x"},
		http.StatusUnauthorized, "invalid_or_expired_oidc_attempt")
	s.ssoFinish(t, id, ssoAttempt{token: changed.token, code: other.code, state: other.state},
		http.StatusUnauthorized, "invalid_or_expired_oidc_attempt")
	s.ssoFinish(t, id, other, http.StatusUnauthorized, "invalid_or_expired_oidc_attempt")

	// 4. An address that Dex doesn't vouch for signs nobody in, and neither
	// does one that no user has, for whom no user is created.
	s.ssoFinish(t, id, s.ssoStart(t, id, "unverified@example.test"), http.StatusUnauthorized, "oidc_sign_in_failed")
	s.ssoFinish(t, id, s.ssoStart(t, id, "nobody@lab.test"), http.StatusForbidden, "sso_user_not_found")
	if find(s.labObj(t, admin, "user", "list", "--limit", "200").items(), "email", "nobody@lab.test") != nil {
		t.Error("a sign-in created a user")
	}

	// 5. A disabled user can't sign in.
	s.lab(t, admin, "user", "disable", user.Email)
	s.ssoFinish(t, id, s.ssoStart(t, id, user.Email), http.StatusForbidden, "sso_user_not_found")
	s.lab(t, admin, "user", "enable", user.Email)

	// A session of another method, which nothing below ends.
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links",
		body: map[string]string{"email": user.Email}, want: http.StatusAccepted})
	link := linkToken(t, s.waitMails(t, user.Email, "Your myLab sign-in link", 1), "/sign-in")
	s.secret(user.Name+"'s sign-in link", link)
	user.Token = s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links/redeem",
		body: map[string]string{"token": link}, want: http.StatusOK}).obj(t).str("token")
	s.secret(user.Name+"'s session from a link", user.Token)
	// signIn signs the user in through Dex, and ended checks that the
	// session has ended, and that the link's goes on.
	signIn := func() string {
		return s.ssoFinish(t, id, s.ssoStart(t, id, user.Email), http.StatusOK, "").str("token")
	}
	ended := func(session string) {
		s.api(t, apiCall{token: session, method: http.MethodGet, path: "/api/v1/me", want: http.StatusUnauthorized})
		s.get(t, user, "/api/v1/me")
	}

	// 6. The users of an enforced domain get no sign-in link, but an email
	// that says to use the provider.
	before := len(s.mails(t, user.Email, "Your myLab sign-in link"))
	s.lab(t, admin, "oidc-provider", "update", "dex", "--enforced-domains", enforced)
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links",
		body: map[string]string{"email": user.Email}, want: http.StatusAccepted})
	mustContain(t, "the email of an enforced domain", s.waitMails(t, user.Email, "Sign in to myLab with single sign-on", 1),
		"dex", masterURL+"/sign-in")
	mustEqual(t, "the sign-in links after enforcing", len(s.mails(t, user.Email, "Your myLab sign-in link")), before)

	// 7. A disabled provider starts no sign-in, enforces nothing, and its
	// sessions end.
	session := signIn()
	s.lab(t, admin, "oidc-provider", "disable", "dex")
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/oidc/" + id + "/start", want: http.StatusNotFound})
	ended(session)
	s.lab(t, admin, "oidc-provider", "enable", "dex")

	// 8. The admin unlinks the user, whose next sign-in links them again,
	// then deletes the provider. Each ends the provider's sessions.
	session = signIn()
	s.lab(t, admin, "user", "oidc-link", "delete", user.Email, links[0].str("id"))
	ended(session)
	session = signIn()
	s.lab(t, admin, "oidc-provider", "delete", "dex")
	ended(session)
	mustEqual(t, "the links after the provider's deletion",
		len(s.labObj(t, admin, "user", "oidc-link", "list", user.Email).items()), 0)

	// The audit log has the area's events, without the secret.
	for _, action := range []string{"oidc_provider.created", "oidc_provider.updated", "oidc_provider.deleted",
		"user.oidc_linked", "user.oidc_unlinked", "session.revoked", "auth.sign_in_failed"} {
		out := s.lab(t, admin, "audit", "list", "--platform", "--action", action, "--limit", "100", "-o", "json")
		if !strings.Contains(out, `"`+action+`"`) {
			t.Errorf("the audit log has no %s", action)
		}
		if strings.Contains(out, secret) {
			t.Errorf("the audit log's %s has the client secret", action)
		}
	}
}
