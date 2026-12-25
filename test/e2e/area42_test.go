//go:build e2e

package e2e

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238's HMAC-SHA-1, as authenticator apps compute it.
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// totpStep and totpCode are RFC 6238's time step and 6-digit code, as an
// authenticator app computes them: the suite's own, since it imports none
// of mylab's packages.
func totpStep(t time.Time) int64 { return t.Unix() / 30 }

func totpCode(seed []byte, step int64) string {
	mac := hmac.New(sha1.New, seed)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) //nolint:gosec // G115: time steps are positive.
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:offset+4])&0x7fffffff)%1000000)
}

// mfaSecret is an enrolled user's authenticator: its secret, and the last
// time step whose code was used, which a code must come after.
type mfaSecret struct {
	seed []byte
	last int64
}

// code returns a code that the master hasn't accepted yet: of the current
// time step, once it's after the last one used, waiting for it if it must.
func (m *mfaSecret) code(t *testing.T) string {
	t.Helper()
	for totpStep(time.Now()) <= m.last {
		time.Sleep(time.Second)
	}
	m.last = totpStep(time.Now())
	return totpCode(m.seed, m.last)
}

// wrong returns a code that's certainly wrong now: one of a step far ahead.
func (m *mfaSecret) wrong() string {
	return totpCode(m.seed, totpStep(time.Now())+100)
}

// mfaUser invites a user of area 42's own into e2e as a viewer, and returns
// them, with the session that the invite's acceptance gave.
func (s *suite) mfaUser(t *testing.T, admin *user, name string) *user {
	t.Helper()
	if u := s.st.Users[name]; u != nil {
		return u
	}
	email := name + "@example.test"
	s.labObj(t, admin, "invite", "create", email, "--grant", "e2e=viewer")
	tok := linkToken(t, s.waitMails(t, email, "You're invited to mylab", 1), "/accept-invite")
	s.secret(name+"'s invite", tok)
	accepted := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/invites/accept",
		body: map[string]string{"token": tok, "display_name": "E2E " + name}, want: http.StatusOK}).obj(t)
	u := &user{Name: name, Email: email, ID: accepted.str("user.id"), Token: accepted.str("token")}
	s.secret(name+"'s session from the invite", u.Token)
	s.st.Users[u.Name] = u
	return u
}

// enroll turns MFA on for u through the API, as the web UI's account page
// does, and returns the authenticator and the recovery codes.
func (s *suite) enroll(t *testing.T, u *user) (*mfaSecret, []string) {
	t.Helper()
	e := s.api(t, apiCall{user: u, method: http.MethodPost, path: "/api/v1/me/mfa/totp", want: http.StatusOK}).obj(t)
	s.secret(u.Name+"'s TOTP secret", e.str("secret"))
	mustContain(t, "the enrollment's URI", e.str("otpauth_uri"), "otpauth://totp/my-lab:", "issuer=my-lab")
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(e.str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	m := &mfaSecret{seed: seed}
	s.api(t, apiCall{user: u, method: http.MethodPost, path: "/api/v1/me/mfa/totp/confirm",
		body: map[string]string{"code": m.wrong()}, want: http.StatusUnauthorized, code: "invalid_mfa_code"})
	codes := s.api(t, apiCall{user: u, method: http.MethodPost, path: "/api/v1/me/mfa/totp/confirm",
		body: map[string]string{"code": m.code(t)}, want: http.StatusOK}).obj(t).strs("recovery_codes")
	if len(codes) != 10 {
		t.Fatalf("%d recovery codes, want 10", len(codes))
	}
	for i, c := range codes {
		s.secret(u.Name+"'s recovery code", c)
		_ = i
	}
	return m, codes
}

// challenge signs u in with the n-th sign-in link that they asked for, which
// must answer the second step, and returns its token.
func (s *suite) challenge(t *testing.T, u *user, n int) string {
	t.Helper()
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links",
		body: map[string]string{"email": u.Email}, want: http.StatusAccepted})
	link := linkToken(t, s.waitMails(t, u.Email, "Your mylab sign-in link", n), "/sign-in")
	s.secret(u.Name+"'s sign-in link", link)
	res := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links/redeem",
		body: map[string]string{"token": link}, want: http.StatusOK}).obj(t)
	if res.get("mfa_required") != true || res.str("token") != "" || res.str("challenge_token") == "" {
		t.Fatalf("a link of a user with MFA answered %v, want a second step and no session", res)
	}
	s.secret(u.Name+"'s second step", res.str("challenge_token"))
	return res.str("challenge_token")
}

// secondStep sends the challenge with the code or the recovery code, and
// returns the answer, which has the status and code.
func (s *suite) secondStep(t *testing.T, challenge, field, value string, want int, code string) obj {
	t.Helper()
	res := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/mfa",
		body: map[string]string{"challenge_token": challenge, field: value}, want: want, code: code})
	if want != http.StatusOK {
		return nil
	}
	o := res.obj(t)
	s.secret("a session from a second step", o.str("token"))
	return o
}

// areaMFA: MFA with TOTP (LATER-05), with M and L, two users of the area's
// own whom it invites into e2e: M enrolls, signs in with codes and a
// recovery code, approves labctl's login, and turns MFA off; L locks their
// second step, which an admin's reset ends.
func areaMFA(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainerB := s.user(t, "maintainer-b")
	m := s.mfaUser(t, admin, "mfa-user")
	l := s.mfaUser(t, admin, "mfa-locked")

	// 1. M enrolls, and the admin sees MFA on.
	mSecret, mCodes := s.enroll(t, m)
	mustEqual(t, "M's MFA as the admin sees it", s.labObj(t, admin, "user", "get", m.Email).get("mfa_enabled"), any(true))
	s.api(t, apiCall{user: m, method: http.MethodPost, path: "/api/v1/me/mfa/totp", want: http.StatusConflict,
		code: "mfa_already_enabled"})

	// 2. A link answers the second step, and a code signs in, once.
	ch := s.challenge(t, m, 1)
	code := mSecret.code(t)
	signedIn := s.secondStep(t, ch, "code", code, http.StatusOK, "")
	mustEqual(t, "the second step's session method", signedIn.str("session.method"), "sign_in_link")
	mustEqual(t, "the second step's session MFA", signedIn.get("session.mfa"), any(true))
	m.Token = signedIn.str("token")
	s.secondStep(t, ch, "code", code, http.StatusUnauthorized, "invalid_or_expired_challenge")

	// 3. The same code in a new second step fails; a recovery code signs in
	// once, and is emailed about.
	ch = s.challenge(t, m, 2)
	s.secondStep(t, ch, "code", code, http.StatusUnauthorized, "invalid_mfa_code")
	s.secondStep(t, ch, "recovery_code", strings.ToUpper(mCodes[0]), http.StatusOK, "")
	mustContain(t, "the recovery code's email", s.waitMails(t, m.Email, "A recovery code of yours was used in mylab", 1),
		"9 of yours are left")
	ch = s.challenge(t, m, 3)
	s.secondStep(t, ch, "recovery_code", mCodes[0], http.StatusUnauthorized, "invalid_mfa_code")

	// 4. M approves labctl's login from the session that passed MFA:
	// labctl asks for no code, and says MFA is on.
	s.login(t, m)
	mustEqual(t, "M's labctl account", s.labObj(t, m, "account", "get").get("mfa.enabled"), any(true))

	// 5. A token can't manage MFA: it's session only.
	tok := s.api(t, apiCall{user: m, method: http.MethodPost, path: "/api/v1/me/tokens", want: http.StatusCreated,
		body: map[string]any{"name": "mfa-check", "permissions": []string{"servers.read"},
			"project_ids": []string{s.id(t, "project", "e2e")},
			"expires_at":  time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}}).obj(t)
	s.secret("M's token", tok.str("token"))
	s.api(t, apiCall{token: tok.str("token"), method: http.MethodPost, path: "/api/v1/me/mfa/totp",
		want: http.StatusForbidden, code: "session_required"})
	s.api(t, apiCall{user: m, method: http.MethodDelete, path: "/api/v1/me/tokens/" + tok.str("id"), want: http.StatusNoContent})

	// 6. New recovery codes with a code, then MFA off with one of them.
	fresh := s.api(t, apiCall{user: m, method: http.MethodPost, path: "/api/v1/me/mfa/recovery-codes",
		body: map[string]string{"code": mSecret.code(t)}, want: http.StatusOK}).obj(t).strs("recovery_codes")
	for _, c := range fresh {
		s.secret("M's new recovery code", c)
	}
	s.api(t, apiCall{user: m, method: http.MethodDelete, path: "/api/v1/me/mfa/totp",
		body: map[string]string{"recovery_code": mCodes[1]}, want: http.StatusUnauthorized, code: "invalid_mfa_code"})
	s.api(t, apiCall{user: m, method: http.MethodDelete, path: "/api/v1/me/mfa/totp",
		body: map[string]string{"recovery_code": fresh[0]}, want: http.StatusNoContent})
	mustEqual(t, "M's MFA after turning it off", s.labObj(t, admin, "user", "get", m.Email).get("mfa_enabled"), any(false))

	// 7. Five wrong codes lock L's second step, even for the right code, and
	// email L.
	lSecret, _ := s.enroll(t, l)
	ch = s.challenge(t, l, 1)
	for range 4 {
		s.secondStep(t, ch, "code", lSecret.wrong(), http.StatusUnauthorized, "invalid_mfa_code")
	}
	s.secondStep(t, ch, "code", lSecret.wrong(), http.StatusTooManyRequests, "mfa_locked")
	mustContain(t, "the lockout's email", s.waitMails(t, l.Email, "Your mylab sign-in's second step is locked", 1),
		"five wrong codes")
	ch = s.challenge(t, l, 2)
	s.secondStep(t, ch, "code", lSecret.code(t), http.StatusTooManyRequests, "mfa_locked")

	// 8. Only an admin resets an admin's MFA; the admin resets L's, which
	// ends the lockout: L signs in without a code, and is emailed.
	s.labRefused(t, maintainerB, "permission_denied", "user", "mfa", "reset", admin.Email)
	s.labRefused(t, admin, "cannot_modify_self", "user", "mfa", "reset", admin.Email)
	s.lab(t, admin, "user", "mfa", "reset", l.Email)
	s.labRefused(t, admin, "mfa_not_enabled", "user", "mfa", "reset", l.Email)
	s.waitMails(t, l.Email, "Your mylab account's MFA was reset", 1)
	s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links",
		body: map[string]string{"email": l.Email}, want: http.StatusAccepted})
	link := linkToken(t, s.waitMails(t, l.Email, "Your mylab sign-in link", 3), "/sign-in")
	s.secret("L's sign-in link", link)
	res := s.api(t, apiCall{method: http.MethodPost, path: "/api/v1/auth/sign-in-links/redeem",
		body: map[string]string{"token": link}, want: http.StatusOK}).obj(t)
	s.secret("L's session", res.str("token"))
	if res.get("mfa_required") != false || res.str("token") == "" {
		t.Errorf("L's link after the reset answered %v, want a session", res)
	}

	// The audit log has the area's MFA events.
	events := s.labObj(t, admin, "audit", "list", "--platform", "--action", "mfa.", "--limit", "100").items()
	for _, action := range []string{"mfa.enrolled", "mfa.recovery_code_used", "mfa.recovery_codes_regenerated",
		"mfa.disabled", "mfa.reset"} {
		if find(events, "action", action) == nil {
			t.Errorf("the audit log has no %s", action)
		}
	}
}
