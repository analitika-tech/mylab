package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/analitika-tech/mylab/internal/platform/totp"
)

// MFA's pages (UI-47, LATER-05): the sign-in's second step, setting up an
// authenticator app on the account page, the recovery codes, turning MFA
// off, and an admin's reset of a user's MFA.

const (
	// newRecoveryCodesCookie carries the recovery codes that the API just
	// made, from the post that made them to the page that shows them once
	// and deletes the cookie. It's sealed (seal), as a new join token's is.
	newRecoveryCodesCookie = "new_recovery_codes"
	// newRecoveryCodesMaxAge is how long the codes wait for their page, in
	// seconds: the browser follows the redirect at once.
	newRecoveryCodesMaxAge = 60
	// mfaPath is the page of the account's MFA, where a user who must
	// enroll lands from every other page.
	mfaPath = "/account/mfa"
)

// apiMFA is the signed-in user's MFA, as GET /me shows it.
type apiMFA struct {
	Enabled  bool `json:"enabled"`
	Required bool `json:"required"`
	// EnabledAt is when the user turned MFA on, or nil.
	EnabledAt *time.Time `json:"enabled_at"`
}

// mfaEnrollment is a started enrollment: the secret, for the app.
type mfaEnrollment struct {
	Secret     string    `json:"secret"`
	OTPAuthURI string    `json:"otpauth_uri"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// mfaProof is the body of the operations that take a code: a code of the
// app, or a recovery code, whichever value looks like.
func mfaProof(value string) map[string]string {
	if totp.LooksLikeCode(value) {
		return map[string]string{"code": totp.Normalize(value)}
	}
	return map[string]string{"recovery_code": strings.TrimSpace(value)}
}

func (c *apiClient) startMFAEnrollment() (mfaEnrollment, error) {
	var e mfaEnrollment
	err := c.call(http.MethodPost, "/me/mfa/totp", nil, &e)
	return e, err
}

func (c *apiClient) confirmMFA(code string) ([]string, error) {
	var res struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	err := c.call(http.MethodPost, "/me/mfa/totp/confirm", map[string]string{"code": totp.Normalize(code)}, &res)
	return res.RecoveryCodes, err
}

func (c *apiClient) disableMFA(value string) error {
	return c.call(http.MethodDelete, "/me/mfa/totp", mfaProof(value), nil)
}

func (c *apiClient) regenerateRecoveryCodes(value string) ([]string, error) {
	var res struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	err := c.call(http.MethodPost, "/me/mfa/recovery-codes", mfaProof(value), &res)
	return res.RecoveryCodes, err
}

func (c *apiClient) completeMFA(challenge, field, value string) (signInResponse, error) {
	var res signInResponse
	body := map[string]string{"challenge_token": challenge, field: strings.TrimSpace(value)}
	err := c.call(http.MethodPost, "/auth/mfa", body, &res)
	return res, err
}

func (c *apiClient) resetUserMFA(id string) error {
	return c.call(http.MethodDelete, "/users/"+url.PathEscape(id)+"/mfa", nil, nil)
}

// noStore keeps a page that shows a secret out of the browser's cache.
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// ---- The sign-in's second step

// mfaStepView is the page that asks for the code after the first factor:
// the second step's token, which the forms post back, never in a URL.
type mfaStepView struct {
	next, challenge string
	failed          *alert
	code, recovery  formField
}

func newMFAStepView(next, challenge string) mfaStepView {
	return mfaStepView{
		next:      next,
		challenge: challenge,
		code: formField{
			id: "mfa-code", name: "code", label: "Code", kind: "text", autocomplete: "one-time-code",
			inputMode: "numeric", verbatim: true, required: true,
			hint: "The 6-digit code that your authenticator app shows now.",
		},
		recovery: formField{
			id: "recovery-code", name: "recovery_code", label: "Recovery code", kind: "text", autocomplete: "off",
			verbatim: true, required: true, hint: "One of the codes that you saved when you set up MFA. It works once.",
		},
	}
}

// renderMFAStep renders the second step's page, at the post's path, which
// has no page of its own: the theme switch goes back to sign in.
func (s *server) renderMFAStep(w http.ResponseWriter, r *http.Request, status int, v mfaStepView) {
	noStore(w)
	p := s.newPage(r, nil, "Sign in")
	p.path = signInPath(v.next)
	s.render(w, r, status, mfaStepPage(p, v))
}

// completeSignIn serves POST /sign-in/mfa: it finishes the sign-in with the
// code, or the recovery code, and the second step's token. A wrong code asks
// again; a second step that ended, or a locked one, goes back to sign in,
// saying why.
func (s *server) completeSignIn(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	next := localPath(form.Get("next"))
	challenge := form.Get("challenge_token")
	field, value := "code", form.Get("code")
	if form.Has("recovery_code") {
		field, value = "recovery_code", form.Get("recovery_code")
	}
	res, err := s.api(r, "").completeMFA(challenge, field, value)
	if err == nil {
		s.startSession(w, r, res)
		http.Redirect(w, r, s.afterSignIn(w, r, next), http.StatusSeeOther) //nolint:gosec // G710: localPath allows only paths on this site.
		return
	}
	v := newSignInView(next)
	switch {
	case hasCode(err, "invalid_mfa_code"):
		sv := newMFAStepView(next, challenge)
		msg := "Type the code that your app shows now: each code works once."
		if field == "recovery_code" {
			msg = "That recovery code isn't one of yours, or it was used already."
		}
		sv.failed = &alert{kind: noticeError, title: "That code didn't work.",
			message: msg + " After 5 wrong codes, you sign in again from the start."}
		s.renderMFAStep(w, r, http.StatusUnprocessableEntity, sv)
		return
	case hasCode(err, "mfa_locked"):
		emailed := ", and you've been emailed"
		if s.emailOff(r) {
			emailed = ""
		}
		v.failed = &alert{kind: noticeError, title: "Too many wrong codes.",
			message: "The second step of your sign-in is locked for 15 minutes" + emailed + ". Try again later, and check that your phone's clock is right."}
		passRetryAfter(w, err)
		s.renderSignIn(w, r, http.StatusTooManyRequests, v)
	case hasCode(err, "invalid_or_expired_challenge"):
		v.failed = &alert{kind: noticeError, title: "Sign in again.",
			message: "The code wasn't entered within 5 minutes, or 5 wrong codes ended this sign-in."}
		s.renderSignIn(w, r, http.StatusUnprocessableEntity, v)
	default:
		a, st := s.failure(r, err)
		v.failed = &a
		passRetryAfter(w, err)
		s.renderSignIn(w, r, st, v)
	}
}

// ---- The account's MFA

// mfaAccountView is the MFA section of the account page, and the MFA page.
type mfaAccountView struct {
	mfa    apiMFA
	failed *alert
	// regenerate and disable are the fields of the forms that make new
	// recovery codes and turn MFA off.
	regenerate, disable formField
}

func newMFAAccountView(m apiMFA) mfaAccountView {
	field := func(id string) formField {
		return formField{
			id: id, name: "code", label: "Code from your app, or a recovery code", kind: "text",
			autocomplete: "one-time-code", verbatim: true, required: true,
		}
	}
	return mfaAccountView{mfa: m, regenerate: field("regenerate-code"), disable: field("disable-code")}
}

// mfaPage serves GET /account/mfa: where a user sets up MFA, and where one
// who must lands from every other page.
func (s *server) mfaPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v.user.MFA.Enabled {
		http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
		return
	}
	p := s.newPage(r, v, "Two-factor authentication")
	p.path = mfaPath
	s.render(w, r, http.StatusOK, mfaSetupIntroPage(p, v.user.MFA))
}

// mfaSetupView is the page that shows a new secret, as a QR code and as
// text, with the form that confirms it.
type mfaSetupView struct {
	secret, uri string
	failed      *alert
	code        formField
}

func newMFASetupView(secret, uri string) mfaSetupView {
	return mfaSetupView{
		secret: secret, uri: uri,
		code: formField{
			id: "setup-code", name: "code", label: "Code", kind: "text", autocomplete: "one-time-code",
			inputMode: "numeric", verbatim: true, required: true,
			hint: "The 6-digit code that the app shows for myLab, within 10 minutes.",
		},
	}
}

// keyGroups returns the secret in groups of four, for typing.
func (v mfaSetupView) keyGroups() string {
	var b strings.Builder
	for i, r := range v.secret {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *server) renderMFASetup(w http.ResponseWriter, r *http.Request, v *viewer, status int, sv mfaSetupView) {
	noStore(w)
	p := s.newPage(r, v, "Set up an authenticator")
	p.path = mfaPath
	s.render(w, r, status, mfaSetupPage(p, sv))
}

// startMFA serves POST /account/mfa/setup: it starts an enrollment, and
// shows its secret.
func (s *server) startMFA(w http.ResponseWriter, r *http.Request, v *viewer) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	e, err := v.api.startMFAEnrollment()
	switch {
	case err == nil:
		s.renderMFASetup(w, r, v, http.StatusOK, newMFASetupView(e.Secret, e.OTPAuthURI))
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
	case hasCode(err, "mfa_already_enabled"):
		s.setFlash(w, alert{kind: noticeInfo, title: "MFA is on already."})
		http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
	default:
		s.failPage(w, r, v, err)
	}
}

// confirmMFA serves POST /account/mfa/confirm: it turns MFA on with the
// code, and sends the browser to the recovery codes, which a sealed cookie
// carries there. A wrong code shows the secret again, which the form
// carries back for that alone: the API keeps the enrollment's own.
func (s *server) confirmMFA(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	codes, err := v.api.confirmMFA(form.Get("code"))
	switch {
	case err == nil:
		if !s.sendRecoveryCodes(w, r, v, codes) {
			return
		}
		http.Redirect(w, r, mfaPath+"/recovery-codes", http.StatusSeeOther)
	case hasCode(err, "invalid_mfa_code"):
		sv := newMFASetupView(form.Get("secret"), form.Get("otpauth_uri"))
		sv.code.err = "The code is wrong. Type the one that the app shows now for myLab."
		sv.failed = &alert{kind: noticeError, title: "MFA isn't on yet.", message: fixBelow(1)}
		s.renderMFASetup(w, r, v, http.StatusUnprocessableEntity, sv)
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
	case hasCode(err, "mfa_enrollment_not_started"):
		s.setFlash(w, alert{kind: noticeError, title: "MFA isn't on yet.",
			message: "The set-up waited more than 10 minutes for a code. Start it again."})
		http.Redirect(w, r, mfaPath, http.StatusSeeOther)
	case hasCode(err, "mfa_already_enabled"):
		http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
	default:
		s.failPage(w, r, v, err)
	}
}

// newRecoveryCodes are the recovery codes in their sealed cookie: whose
// they are, and when they were sealed, so that the page shows them only to
// that user, and only within newRecoveryCodesMaxAge.
type newRecoveryCodes struct {
	UserID string   `json:"u"`
	Codes  []string `json:"c"`
	At     int64    `json:"t"`
}

// sendRecoveryCodes sets the sealed cookie of the new codes. It reports
// false once it answered with a failure.
func (s *server) sendRecoveryCodes(w http.ResponseWriter, r *http.Request, v *viewer, codes []string) bool {
	value, err := s.seal(newRecoveryCodesCookie, newRecoveryCodes{UserID: v.user.ID, Codes: codes, At: s.cfg.Now().Unix()})
	if err != nil {
		s.failPage(w, r, v, err)
		return false
	}
	http.SetCookie(w, s.cookie(newRecoveryCodesCookie, value, newRecoveryCodesMaxAge))
	return true
}

// recoveryCodesPage serves GET /account/mfa/recovery-codes: it shows the new
// recovery codes once, from their cookie, which it deletes. Without it, or
// with one of another user's, or older than newRecoveryCodesMaxAge, the
// browser goes to the account page.
func (s *server) recoveryCodesPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	var sealed newRecoveryCodes
	c, err := r.Cookie(s.cookieName(newRecoveryCodesCookie))
	if err == nil {
		http.SetCookie(w, s.cookie(newRecoveryCodesCookie, "", -1))
	}
	opened := err == nil && s.open(newRecoveryCodesCookie, c.Value, &sealed)
	age := s.cfg.Now().Sub(time.Unix(sealed.At, 0))
	if !opened || sealed.UserID != v.user.ID || len(sealed.Codes) == 0 ||
		age < 0 || age > newRecoveryCodesMaxAge*time.Second {
		http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
		return
	}
	codes := sealed.Codes
	noStore(w)
	p := s.newPage(r, v, "Recovery codes")
	p.path = mfaPath
	s.render(w, r, http.StatusOK, recoveryCodesPage(p, codes))
}

// regenerateRecoveryCodes serves POST /account/mfa/recovery-codes.
func (s *server) regenerateRecoveryCodes(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	codes, err := v.api.regenerateRecoveryCodes(form.Get("code"))
	if err == nil {
		if s.sendRecoveryCodes(w, r, v, codes) {
			http.Redirect(w, r, mfaPath+"/recovery-codes", http.StatusSeeOther)
		}
		return
	}
	s.mfaFormFailed(w, r, v, err, "No new recovery codes.", func(mv *mfaAccountView) *formField { return &mv.regenerate })
}

// disableMFA serves POST /account/mfa/disable.
func (s *server) disableMFA(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if err := v.api.disableMFA(form.Get("code")); err != nil {
		s.mfaFormFailed(w, r, v, err, "MFA is still on.", func(mv *mfaAccountView) *formField { return &mv.disable })
		return
	}
	msg := "Sign-ins need no code now."
	if v.user.MFA.Required {
		msg = "myLab requires MFA: set it up again before you go on."
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "MFA is off.", message: msg})
	http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
}

// mfaFormFailed renders the account page with what a form of its MFA
// section failed with, at the field that field returns.
func (s *server) mfaFormFailed(w http.ResponseWriter, r *http.Request, v *viewer, err error, title string,
	field func(*mfaAccountView) *formField) {
	av := newAccountView(v.user)
	status := http.StatusUnprocessableEntity
	switch {
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "invalid_mfa_code"):
		field(&av.mfa).err = "The code is wrong, or the recovery code was used. Wrong codes count towards a 15-minute lockout."
		av.mfa.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
	case hasCode(err, "mfa_locked"):
		av.mfa.failed = &alert{kind: noticeError, title: title,
			message: "Too many wrong codes: your second step is locked for 15 minutes."}
		status = http.StatusTooManyRequests
		passRetryAfter(w, err)
	case hasCode(err, "mfa_not_enabled"):
		s.setFlash(w, alert{kind: noticeInfo, title: "MFA is off already."})
		http.Redirect(w, r, "/account#mfa", http.StatusSeeOther)
		return
	default:
		a, st := s.failure(r, err)
		av.mfa.failed, status = &a, st
		passRetryAfter(w, err)
	}
	s.renderAccount(w, r, v, status, av)
}

// ---- An admin's reset

// resetUserMFA serves POST /admin/users/{id}/mfa/reset: it turns off the MFA
// of a user who lost their app, once the form's box says that the admin
// checked who asks.
func (s *server) resetUserMFA(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.can("users.manage") {
		s.notAllowed(w, r, v, manageUsersNotAllowed)
		return
	}
	id := r.PathValue("id")
	var err error
	if form.Get("confirm") != "yes" {
		err = errMFAResetUnconfirmed
	} else {
		err = v.api.resetUserMFA(id)
	}
	switch {
	case err == nil:
		emailed := "and has been emailed"
		if s.emailOff(r) {
			emailed = "but hasn't been emailed, since email isn't set up: tell them"
		}
		s.setFlash(w, alert{kind: noticeSuccess, title: "MFA reset.",
			message: "The user signs in without a code now, " + emailed + ". They can set up their app again on their account page."})
		http.Redirect(w, r, userPath(id), http.StatusSeeOther) //nolint:gosec // G710: userPath escapes the ID, so the path stays below /admin/users/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "mfa_not_enabled"):
		s.setFlash(w, alert{kind: noticeInfo, title: "The user's MFA is off already."})
		http.Redirect(w, r, userPath(id), http.StatusSeeOther) //nolint:gosec // G710: as above.
		return
	case !errors.Is(err, errMFAResetUnconfirmed) && refused(err) && !isUserProblem(err):
		s.failPage(w, r, v, err)
		return
	}
	uv, ok := s.loadUserView(w, r, v, nil)
	if !ok {
		return
	}
	status := http.StatusUnprocessableEntity
	if errors.Is(err, errMFAResetUnconfirmed) {
		uv.failed = &alert{kind: noticeError, title: "MFA not reset.",
			message: "Check the box, once you're sure who asks: the reset lets them sign in with their password or a link alone."}
	} else {
		uv.failed, status = s.userFailed(w, r, err, "MFA not reset.", "Resetting the MFA of a user who holds", uv.user)
	}
	uv.failedIn = userSectionMFA
	s.renderUser(w, r, v, status, uv)
}

// errMFAResetUnconfirmed is a reset whose box wasn't checked.
var errMFAResetUnconfirmed = errors.New("web: the MFA reset wasn't confirmed")

// mfaResetPath returns the path that resets the user's MFA.
func (u apiManagedUser) mfaResetPath() string { return u.path() + "/mfa/reset" }

// ---- The QR code

// qrSVG returns the SVG of a QR code of text, with a quiet zone of 4
// modules, black on white whatever the theme, so that phones' cameras read
// it; or "" when text can't be encoded.
func qrSVG(text string) string {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	const quiet = 4
	size := code.Size + 2*quiet
	var path strings.Builder
	for y := range code.Size {
		for x := range code.Size {
			if code.Black(x, y) {
				fmt.Fprintf(&path, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" `+
		`class="size-56" role="img" aria-label="QR code of the authenticator's secret">`+
		`<rect width="%d" height="%d" fill="#fff"/><path d="%s" fill="#000"/></svg>`, size, size, size, size, path.String())
}
