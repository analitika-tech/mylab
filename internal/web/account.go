package web

import (
	"net/http"
	"net/url"
	"time"
)

// changePasswordRequest is the body of PUT /me/password.
type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ownSession is one of the signed-in user's sessions, as the API lists it.
type ownSession struct {
	ID string `json:"id"`
	// Current marks the session of the call that listed the sessions: the
	// browser's own.
	Current bool `json:"current"`
	// Method is how the user signed in: password, sign_in_link, invite,
	// device or oidc.
	Method string `json:"method"`
	// Provider is the OpenID Connect provider of a single sign-on, or nil.
	Provider *struct {
		Name string `json:"name"`
	} `json:"provider"`
	// ClientName is what the client of a device login calls itself, which
	// nothing checks, or "".
	ClientName string `json:"client_name"`
	// CreatedAt is when the user signed in, and LastSeenAt when a request
	// last used the session, which the API writes at most once a minute.
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	// ExpiresAt is when the session ends, however active it is, and
	// IdleExpiresAt when it ends unless a request uses it before then.
	ExpiresAt     time.Time `json:"expires_at"`
	IdleExpiresAt time.Time `json:"idle_expires_at"`
}

// methodLabel says how the session signed in.
func (o ownSession) methodLabel() string {
	switch o.Method {
	case "password":
		return "Password"
	case "sign_in_link":
		return "Sign-in link"
	case "invite":
		return "Invite"
	case "device":
		return "Device login"
	case "oidc":
		if o.Provider != nil {
			return "Single sign-on, " + o.Provider.Name
		}
		return "Single sign-on"
	}
	return o.Method
}

// clientName returns what the client of a device login calls itself, cut to
// what the page shows, or "".
func (o ownSession) clientName() string {
	return clientText(o.ClientName, maxClientName)
}

// endsAt returns when the session ends unless a request uses it before
// then: the earlier of its two expiries.
func (o ownSession) endsAt() time.Time {
	if o.IdleExpiresAt.Before(o.ExpiresAt) {
		return o.IdleExpiresAt
	}
	return o.ExpiresAt
}

// revokePath returns the path that the session's Revoke button posts to.
func (o ownSession) revokePath() string {
	return "/account/sessions/" + url.PathEscape(o.ID) + "/revoke"
}

// rowName is what screen readers read after the label of the row's
// Revoke button, which tells the rows' buttons apart (docs/GUIDE.md).
func (o ownSession) rowName() string {
	if o.Current {
		return " this browser's session"
	}
	if name := o.clientName(); name != "" {
		return " the session of " + name + ", created " + formatTime(o.CreatedAt) + " UTC"
	}
	return " the session created " + formatTime(o.CreatedAt) + " UTC"
}

// updateMe changes the signed-in user's display name.
func (c *apiClient) updateMe(displayName string) error {
	return c.call(http.MethodPatch, "/me", map[string]string{"display_name": displayName}, nil)
}

// changePassword changes the signed-in user's password, which revokes
// their other sessions.
func (c *apiClient) changePassword(current, next string) error {
	return c.call(http.MethodPut, "/me/password", changePasswordRequest{CurrentPassword: current, NewPassword: next}, nil)
}

// mySessions returns the signed-in user's live sessions, in the order that
// they were created.
func (c *apiClient) mySessions() ([]ownSession, error) {
	return listAll[ownSession](c, "/me/sessions")
}

// revokeMySession revokes the signed-in user's session with id, which may
// be the client's own.
func (c *apiClient) revokeMySession(id string) error {
	return c.call(http.MethodDelete, "/me/sessions/"+url.PathEscape(id), nil, nil)
}

// accountView is the account page: the signed-in user's profile, their
// password and their sessions, with the values of a post that failed, and
// what it failed with.
type accountView struct {
	user     apiUser
	sessions []ownSession
	// tokens is the Tokens section: the user's personal access tokens,
	// and the one that was just created, once (UI-46).
	tokens tokensView
	// profileFailed, passwordFailed and sessionsFailed are what went wrong
	// with the post of each section, or nil.
	profileFailed, passwordFailed, sessionsFailed *alert
	// mfa is the section of the user's MFA (UI-47).
	mfa mfaAccountView
	// displayName is the profile's field, and currentPassword, newPassword
	// and confirmPassword the password's.
	displayName                                   formField
	currentPassword, newPassword, confirmPassword formField
}

func newAccountView(u apiUser) accountView {
	return accountView{
		user: u,
		mfa:  newMFAAccountView(u.MFA),
		displayName: formField{
			id: "display-name", name: "display_name", label: "Display name", kind: "text", value: u.DisplayName,
			autocomplete: "name", hint: "The name that people see, up to 100 characters.", required: true,
		},
		currentPassword: formField{
			id: "current-password", name: "current_password", label: "Current password", kind: "password",
			autocomplete: "current-password", required: true,
		},
		newPassword: formField{
			id: "new-password", name: "new_password", label: "New password", kind: "password",
			autocomplete: "new-password", hint: "12 to 128 characters.", required: true,
		},
		confirmPassword: formField{
			id: "confirm-password", name: "confirm_password", label: "Confirm new password", kind: "password",
			autocomplete: "new-password", required: true,
		},
	}
}

// account serves GET /account: the signed-in user's profile, their
// password, their sessions and their tokens, with the token that was just
// created, once.
func (s *server) account(w http.ResponseWriter, r *http.Request, v *viewer) {
	av := newAccountView(v.user)
	av.tokens.created = s.takeNewPAT(w, r, v.user)
	s.renderAccount(w, r, v, http.StatusOK, av)
}

// renderAccount renders the account page av with status, and the user's
// sessions and tokens, with their projects' names. A post that failed
// renders it too, at the post's path, which has no page: the theme switch
// sends the browser back to GET /account instead.
func (s *server) renderAccount(w http.ResponseWriter, r *http.Request, v *viewer, status int, av accountView) {
	sessions, err := v.api.mySessions()
	var tokens []apiPAT
	if err == nil {
		tokens, err = v.api.myTokens()
	}
	var projects []apiProject
	if err == nil && len(tokens) > 0 {
		projects, err = v.api.projects()
	}
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	av.sessions = sessions
	av.tokens.rows = tokenRows(tokens, projectNames(projects), func(t apiPAT) string { return myTokenRevokePath(t.ID) })
	av.tokens.publicURL = s.cfg.PublicURL
	p := s.newPage(r, v, "Account")
	p.path = "/account"
	s.render(w, r, status, accountPage(p, av))
}

// updateProfile serves POST /account/profile: it changes the user's
// display name. The email address can't change.
func (s *server) updateProfile(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	name := form.Get("display_name")
	if err := v.api.updateMe(name); err != nil {
		if isUnauthenticated(err) {
			s.toSignIn(w, r, true)
			return
		}
		av := newAccountView(v.user)
		av.displayName.value = name
		var status int
		av.profileFailed, status = s.formFailed(w, r, err, "Profile not saved.", &av.displayName)
		s.renderAccount(w, r, v, status, av)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Profile saved."})
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// changePassword serves POST /account/password: it changes the user's
// password, which signs out their other sessions. The page checks only
// that the new password was entered the same twice, and the API checks
// the rest. A form that fails comes back without its passwords.
func (s *server) changePassword(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.user.HasPassword {
		// The page has no form to show an error on: a user without a
		// password, such as one whom an invite added, signs in with links.
		s.setFlash(w, alert{kind: noticeError, title: "Password not changed.", message: "You have no password: you sign in with links."})
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	av := newAccountView(v.user)
	status := http.StatusUnprocessableEntity
	next := form.Get("new_password")
	if next != form.Get("confirm_password") {
		av.confirmPassword.err = fieldError(av.confirmPassword.label, "doesn't match the new password")
		av.passwordFailed = &alert{kind: noticeError, title: "Password not changed.", message: fixBelow(1)}
		s.renderAccount(w, r, v, status, av)
		return
	}
	err := v.api.changePassword(form.Get("current_password"), next)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Password changed.", message: "Your other sessions are signed out."})
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "invalid_credentials"):
		// A locked account refuses the right password too, with the same
		// answer.
		av.currentPassword.err = "Current password is wrong, or your account is locked: after 5 wrong passwords, it's locked for 15 minutes."
		av.passwordFailed = &alert{kind: noticeError, title: "Password not changed.", message: fixBelow(1)}
	default:
		av.passwordFailed, status = s.formFailed(w, r, err, "Password not changed.", &av.currentPassword, &av.newPassword)
	}
	s.renderAccount(w, r, v, status, av)
}

// revokeSession serves POST /account/sessions/{id}/revoke: it revokes one
// of the user's sessions. Revoking the browser's own signs it out, and the
// browser goes to sign in.
func (s *server) revokeSession(w http.ResponseWriter, r *http.Request, v *viewer) {
	err := v.api.revokeMySession(r.PathValue("id"))
	switch {
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "session_not_found"):
		s.setFlash(w, alert{kind: noticeInfo, title: "That session has already ended."})
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	case err != nil:
		av := newAccountView(v.user)
		a, status := s.failure(r, err)
		av.sessionsFailed = &a
		passRetryAfter(w, err)
		s.renderAccount(w, r, v, status, av)
		return
	}
	// The API no longer knows the token of a session that's revoked, which
	// tells whether it was the browser's own.
	if _, err := v.api.me(); isUnauthenticated(err) {
		s.deleteSession(w)
		s.setFlash(w, alert{kind: noticeSuccess, title: "You're signed out.", message: "You revoked this browser's session."})
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Session revoked."})
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}
