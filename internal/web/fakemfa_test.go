package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The fake's MFA (UI-47): the code of every user's app is fakeMFACode, and
// fakeLockingCode gets a 429 mfa_locked, as if it locked the second step.
const (
	fakeMFACode     = "123456"
	fakeLockingCode = "999999"
	fakeMFASecret   = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP" //nolint:gosec // G101: the fake's test secret, not a credential.
)

// fakeMFA is the MFA state of fakeAPI.
type fakeMFA struct {
	// required is MYLAB_MFA_REQUIRED.
	required bool
	// challenges are the emails of the second steps, by token; pending the
	// users with a pending enrollment; and codes each user's unused
	// recovery codes.
	challenges map[string]string
	pending    map[string]bool
	codes      map[string][]string
	// next numbers the challenges and the codes.
	next int
}

// writeChallenge answers a first factor of the user with email, who has MFA
// on, with a second step.
func (f *fakeAPI) writeChallenge(w http.ResponseWriter, email string) {
	if f.mfa.challenges == nil {
		f.mfa.challenges = map[string]string{}
	}
	f.mfa.next++
	tok := fmt.Sprintf("mlc_challenge%d", f.mfa.next)
	f.mfa.challenges[tok] = email
	writeJSON(w, http.StatusOK, map[string]any{
		"mfa_required": true, "challenge_token": tok, "expires_at": time.Now().Add(5 * time.Minute),
	})
}

// newRecoveryCodes gives the user with email 10 new recovery codes, and
// returns them.
func (f *fakeAPI) newRecoveryCodes(email string) []string {
	if f.mfa.codes == nil {
		f.mfa.codes = map[string][]string{}
	}
	var codes []string
	for range 10 {
		f.mfa.next++
		codes = append(codes, fmt.Sprintf("code-%04d-abcd-efgh", f.mfa.next))
	}
	f.mfa.codes[email] = codes
	return codes
}

// useProof checks the code, or recovery code, of the user with email, and
// uses a recovery code up. It answers a refusal itself, and reports
// whether the proof is good.
func (f *fakeAPI) useProof(w http.ResponseWriter, email string, in map[string]string) bool {
	code, recovery := in["code"], in["recovery_code"]
	switch {
	case code == fakeLockingCode:
		w.Header().Set("Retry-After", "900")
		writeProblem(w, http.StatusTooManyRequests, "mfa_locked", "too many wrong codes: the second step is locked for 15 minutes")
		return false
	case code == fakeMFACode:
		return true
	case recovery != "" && slices.Contains(f.mfa.codes[email], strings.ToLower(recovery)):
		f.mfa.codes[email] = slices.DeleteFunc(f.mfa.codes[email], func(c string) bool { return c == strings.ToLower(recovery) })
		return true
	}
	writeProblem(w, http.StatusUnauthorized, "invalid_mfa_code", "the code is wrong")
	return false
}

// serveMFA answers the MFA operations, and reports whether op is one.
func (f *fakeAPI) serveMFA(w http.ResponseWriter, op, session string, in map[string]string) bool {
	if id, ok := strings.CutPrefix(op, "DELETE /users/"); ok && strings.HasSuffix(id, "/mfa") {
		f.resetMFA(w, session, fakeUserEmail(strings.TrimSuffix(id, "/mfa")))
		return true
	}
	if op == "POST /auth/mfa" {
		email, ok := f.mfa.challenges[in["challenge_token"]]
		if !ok {
			writeProblem(w, http.StatusUnauthorized, "invalid_or_expired_challenge", "the sign-in's second step ended: sign in again")
			return true
		}
		if f.useProof(w, email, in) {
			delete(f.mfa.challenges, in["challenge_token"])
			f.writeSession(w, email)
		}
		return true
	}
	if !strings.HasPrefix(op, "POST /me/mfa/") && !strings.HasPrefix(op, "DELETE /me/mfa/") {
		return false
	}
	if session == "" {
		writeUnauthenticated(w)
		return true
	}
	u := f.users[session]
	switch op {
	case "POST /me/mfa/totp":
		if u.mfa {
			writeProblem(w, http.StatusConflict, "mfa_already_enabled", "MFA is on already")
			return true
		}
		if f.mfa.pending == nil {
			f.mfa.pending = map[string]bool{}
		}
		f.mfa.pending[session] = true
		writeJSON(w, http.StatusOK, map[string]any{
			"secret": fakeMFASecret, "expires_at": time.Now().Add(10 * time.Minute),
			"otpauth_uri": "otpauth://totp/my-lab:" + session + "?secret=" + fakeMFASecret + "&issuer=my-lab",
		})
	case "POST /me/mfa/totp/confirm":
		switch {
		case !f.mfa.pending[session]:
			writeProblem(w, http.StatusConflict, "mfa_enrollment_not_started", "no enrollment is pending")
		case in["code"] != fakeMFACode:
			writeProblem(w, http.StatusUnauthorized, "invalid_mfa_code", "the code is wrong")
		default:
			delete(f.mfa.pending, session)
			u.mfa = true
			f.users[session] = u
			writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": f.newRecoveryCodes(session)})
		}
	case "DELETE /me/mfa/totp", "POST /me/mfa/recovery-codes":
		switch {
		case !u.mfa:
			writeProblem(w, http.StatusConflict, "mfa_not_enabled", "MFA isn't on")
		case !f.useProof(w, session, in):
		case op == "DELETE /me/mfa/totp":
			u.mfa = false
			f.users[session] = u
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": f.newRecoveryCodes(session)})
		}
	default:
		writeProblem(w, http.StatusNotFound, "not_found", "no such operation")
	}
	return true
}

// resetMFA answers DELETE /users/{id}/mfa of the admin with the email
// session, of the user with email.
func (f *fakeAPI) resetMFA(w http.ResponseWriter, session, email string) {
	u, ok := f.users[email]
	switch {
	case session == "":
		writeUnauthenticated(w)
	case !f.users[session].admin:
		writeProblem(w, http.StatusForbidden, "permission_denied", "you lack users.manage")
	case !ok:
		writeProblem(w, http.StatusNotFound, "user_not_found", "the user doesn't exist")
	case email == session:
		writeProblem(w, http.StatusConflict, "cannot_modify_self", "you can't change yourself")
	case !u.mfa:
		writeProblem(w, http.StatusConflict, "mfa_not_enabled", "MFA isn't on")
	default:
		u.mfa = false
		f.users[email] = u
		w.WriteHeader(http.StatusNoContent)
	}
}
