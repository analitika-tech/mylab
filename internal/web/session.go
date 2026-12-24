package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	// sessionCookie holds the session's token, an mls_ token, which the UI
	// sends to the API as a bearer token (P5). It expires with the
	// session, at its expires_at. A session that ends before, because it
	// was idle or revoked, gets a 401 from the API, and the UI deletes the
	// cookie then.
	sessionCookie = "session"
	// hostPrefix starts the names of the session's and the flash's cookies
	// when cookies are Secure (P25). Browsers take a __Host- cookie only
	// from a secure origin, with Path=/ and no Domain, so no other site of
	// the domain, and no answer over plain HTTP, can set one.
	hostPrefix = "__Host-"
)

// cookieName returns the name of the UI's cookie name, with hostPrefix
// when cookies are Secure.
func (s *server) cookieName(name string) string {
	if s.cfg.SecureCookies {
		return hostPrefix + name
	}
	return name
}

// cookie returns the UI's cookie name, with value, for maxAge seconds: 0
// keeps it until the browser closes, and a negative maxAge deletes it.
// It's HttpOnly and SameSite=Lax, and Secure, with hostPrefix, when
// cookies are (P25).
func (s *server) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows MYLAB_PUBLIC_URL, which only development may make plain HTTP.
		Name:     s.cookieName(name),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   s.cfg.SecureCookies,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// sessionToken returns the token of r's session cookie, or "".
func (s *server) sessionToken(r *http.Request) string {
	c, err := r.Cookie(s.cookieName(sessionCookie))
	if err != nil {
		return ""
	}
	return c.Value
}

// apiUser is a user, as the API shows one.
type apiUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	HasPassword bool   `json:"has_password"`
	// MFA is the user's MFA (LATER-05), as GET /me has it.
	MFA apiMFA `json:"mfa"`
}

// apiSession is a session, as the API shows one.
type apiSession struct {
	ID string `json:"id"`
	// ExpiresAt is when the session ends, however active it is.
	ExpiresAt time.Time `json:"expires_at"`
}

// signInResponse is the API's answer to a sign-in: the new session, its
// token, and its user.
type signInResponse struct {
	Token   string     `json:"token"`
	Session apiSession `json:"session"`
	User    apiUser    `json:"user"`
	// MFARequired says that the user has MFA on: the answer has no session
	// yet, but ChallengeToken, which the second step sends with the code
	// (LATER-05).
	MFARequired    bool   `json:"mfa_required"`
	ChallengeToken string `json:"challenge_token"`
}

// myPermissions is what the signed-in user may do on the platform, and in
// a project, when the page is in one.
type myPermissions struct {
	// IsAdmin is whether they hold the built-in admin role.
	IsAdmin bool `json:"is_admin"`
	// Platform are their platform permissions, in the catalog's order.
	Platform []string `json:"platform"`
	// Project is what they may do in the project of the page, or nil on a
	// page that isn't in one.
	Project *projectPermissions `json:"project"`
}

// projectPermissions is what the signed-in user may do in a project.
type projectPermissions struct {
	ProjectID string `json:"project_id"`
	// Roles are the roles that they hold in the project, which an admin
	// may not; and Permissions are what the roles allow, in the catalog's
	// order. An owner, and an admin, have every project permission.
	Roles       []string `json:"roles"`
	Permissions []string `json:"permissions"`
}

// can reports whether the user holds the platform permission perm, such as
// projects.create.
func (p myPermissions) can(perm string) bool {
	return slices.Contains(p.Platform, perm)
}

// canInProject reports whether the user holds the project permission perm,
// such as project.update, in the page's project.
func (p myPermissions) canInProject(perm string) bool {
	return p.Project != nil && slices.Contains(p.Project.Permissions, perm)
}

// me returns the signed-in user.
func (c *apiClient) me() (apiUser, error) {
	var u apiUser
	err := c.call(http.MethodGet, "/me", nil, &u)
	return u, err
}

// myPermissions returns what the signed-in user may do on the platform,
// and in the project with projectID unless it's "". A project that they
// don't see is a 404 project_not_found.
func (c *apiClient) myPermissions(projectID string) (myPermissions, error) {
	path := "/me/permissions"
	if projectID != "" {
		path += "?" + url.Values{"project_id": {projectID}}.Encode()
	}
	var p myPermissions
	err := c.call(http.MethodGet, path, nil, &p)
	return p, err
}

// signOut revokes the client's session.
func (c *apiClient) signOut() error {
	return c.call(http.MethodPost, "/auth/sign-out", nil, nil)
}

// viewer is the signed-in user whom a page is for.
type viewer struct {
	// api calls the API with the viewer's session.
	api   *apiClient
	user  apiUser
	perms myPermissions
	// project is the project that the page is in, which inProject loads,
	// or nil on a page that isn't in one.
	project *apiProject
	// mustEnroll says that myLab requires MFA, which the viewer hasn't set
	// up: they may only use the MFA pages and sign out, and have no
	// permissions until they do (LATER-05).
	mustEnroll bool
}

// viewerHandler is the handler of a page or a form that needs to know who
// is signed in: v, or nil for a browser that isn't.
type viewerHandler func(w http.ResponseWriter, r *http.Request, v *viewer)

// loadViewer returns the user of the session that r's cookie holds, with
// what they may do on the platform, and in the project with projectID
// unless it's "". It returns nil if r has no session. When only their
// permissions can't be read, it returns the viewer with the error, so that
// the error page still shows who is signed in.
func (s *server) loadViewer(r *http.Request, projectID string) (*viewer, error) {
	token := s.sessionToken(r)
	if token == "" {
		return nil, nil
	}
	api := s.api(r, token)
	user, err := api.me()
	if err != nil {
		return nil, err
	}
	v := &viewer{api: api, user: user}
	if user.MFA.Required && !user.MFA.Enabled {
		// The API answers nothing else until they set it up.
		v.mustEnroll = true
		return v, nil
	}
	v.perms, err = api.myPermissions(projectID)
	return v, err
}

// toEnrollment sends a viewer who must set up MFA to its page: a page or a
// form with a redirect, and an htmx request with HX-Redirect, which sends the
// browser there rather than swap the page into the one that asked, as
// toSignIn does.
func (s *server) toEnrollment(w http.ResponseWriter, r *http.Request) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", mfaPath)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, mfaPath, http.StatusSeeOther)
}

// beforeEnrollment reports whether a viewer who must set up MFA may use the
// page or form at the path: the MFA pages alone.
func beforeEnrollment(path string) bool {
	return path == mfaPath || strings.HasPrefix(path, mfaPath+"/")
}

// signedIn returns the handler of a page or a form for signed-in users,
// which calls h with the viewer. A browser that isn't signed in, or whose
// session has ended, goes to sign in, and then back to the page.
func (s *server) signedIn(h viewerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.loadViewer(r, "")
		switch {
		case err != nil:
			s.failPage(w, r, v, err)
		case v == nil:
			s.toSignIn(w, r, false)
		case v.mustEnroll && !beforeEnrollment(r.URL.Path):
			s.toEnrollment(w, r)
		default:
			h(w, r, v)
		}
	}
}

// anyone returns the handler of a page that anyone may see, which calls h
// with the viewer, or with nil for a browser that isn't signed in. A
// signed-in user gets the page in the app's frame. The cookie of a session
// that has ended goes, and the page then renders as for anyone else, as it
// does when the API can't say who the viewer is.
func (s *server) anyone(h viewerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.loadViewer(r, "")
		switch {
		case isUnauthenticated(err):
			s.deleteSession(w)
		case err != nil:
			s.log.Warn("can't tell who is signed in", "path", r.URL.Path, "error", err.Error())
		}
		if err != nil {
			v = nil
		}
		h(w, r, v)
	}
}

// toSignIn sends the browser to sign in, and back to this page afterwards
// when the request is a GET for a page; a request of htmx's, for a part of
// a page, goes to sign in alone. ended says that the browser's session has
// ended: then the session's cookie goes, and the sign-in page says why.
func (s *server) toSignIn(w http.ResponseWriter, r *http.Request, ended bool) {
	if ended {
		s.endSession(w)
	}
	target := "/sign-in"
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		target += "?next=" + url.QueryEscape(r.URL.RequestURI())
	}
	if isHTMX(r) {
		// htmx would follow a redirect itself, and swap the sign-in page
		// into this one: HX-Redirect sends the browser there instead.
		w.Header().Set("HX-Redirect", "/sign-in")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// startSession keeps the session that a sign-in created, in, in the
// session's cookie. A session that the browser had before, perhaps
// another user's, is signed out first, so that no session outlives its
// cookie.
func (s *server) startSession(w http.ResponseWriter, r *http.Request, in signInResponse) {
	if old := s.sessionToken(r); old != "" && old != in.Token {
		if err := s.api(r, old).signOut(); err != nil && !isUnauthenticated(err) {
			s.log.Warn("can't sign out the browser's previous session", "error", err.Error())
		}
	}
	maxAge := int(time.Until(in.Session.ExpiresAt) / time.Second)
	if maxAge < 1 {
		// The session has no end, or the clocks disagree: the cookie lasts
		// until the browser closes, and the API still ends the session.
		maxAge = 0
	}
	http.SetCookie(w, s.cookie(sessionCookie, in.Token, maxAge))
}

// endSession deletes the cookie of a session that has ended, and leaves the
// notice that says so for the sign-in page.
func (s *server) endSession(w http.ResponseWriter) {
	s.deleteSession(w)
	s.setFlash(w, alert{kind: noticeInfo, title: "Your session has ended.", message: "Sign in again."})
}

// deleteSession deletes the session's cookie.
func (s *server) deleteSession(w http.ResponseWriter) {
	http.SetCookie(w, s.cookie(sessionCookie, "", -1))
}

// signOut serves POST /sign-out: it revokes the session, deletes its
// cookie, and sends the browser to sign in. The cookie goes even when the
// API can't revoke the session, and the sign-in page then says so.
func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	done := alert{kind: noticeSuccess, title: "You're signed out."}
	if token := s.sessionToken(r); token != "" {
		if err := s.api(r, token).signOut(); err != nil && !isUnauthenticated(err) {
			failed, _ := s.failure(r, err)
			done = alert{
				kind:      noticeWarning,
				title:     "You're signed out of this browser.",
				message:   "But the master couldn't end the session, which stays valid until it expires. Sign in and out again to end it.",
				requestID: failed.requestID,
			}
		}
	}
	s.deleteSession(w)
	s.setFlash(w, done)
	http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
}
