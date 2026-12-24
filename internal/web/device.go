package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// devicePath is the page that decides on device logins, such as labctl
	// login's, which the API's verification URLs name.
	devicePath = "/device"
	// deviceRequestCookie holds the page of the device login that a browser
	// opened before it was signed in, a path below devicePath, such as
	// /device?code=BDKF-XQTM. A sign-in that has no next of its own goes
	// there: an emailed link opens /sign-in without one.
	deviceRequestCookie = "device_request"
	// deviceRequestMaxAge is how long the browser remembers it, in seconds:
	// as long as a login's codes work.
	deviceRequestMaxAge = 15 * 60
	// maxRememberedCode is the length of the longest code that the cookie
	// takes, in bytes. A code has 9 characters, and people may type a few
	// more.
	maxRememberedCode = 64
	// maxClientName and maxUserAgent are how much of what a client says
	// about itself the pages show, in characters.
	maxClientName = 100
	maxUserAgent  = 160
)

// apiDeviceLogin is a device login that waits for a decision, as the API
// previews it. ClientName and UserAgent are what the client says about
// itself, which nothing checks.
type apiDeviceLogin struct {
	UserCode   string    `json:"user_code"`
	ClientName string    `json:"client_name"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// previewDeviceLogin returns the device login that waits for a decision
// under the user code, which the API reads as people type it.
func (c *apiClient) previewDeviceLogin(code string) (apiDeviceLogin, error) {
	var l apiDeviceLogin
	err := c.call(http.MethodPost, "/auth/device-logins/preview", map[string]string{"user_code": code}, &l)
	return l, err
}

// approveDeviceLogin signs the client of the device login in as the caller,
// and denyDeviceLogin refuses it.
func (c *apiClient) approveDeviceLogin(code string) error {
	return c.call(http.MethodPost, "/auth/device-logins/approve", map[string]string{"user_code": code}, nil)
}

func (c *apiClient) denyDeviceLogin(code string) error {
	return c.call(http.MethodPost, "/auth/device-logins/deny", map[string]string{"user_code": code}, nil)
}

// The notices of a decision, each the flash of the page that the decision's
// post goes to, which tells by them what to show.
var (
	deviceApproved = alert{
		kind: noticeSuccess, title: "Login approved.",
		message: "You can go back to your terminal: the client signs in within a few seconds.",
	}
	deviceDenied = alert{
		kind: noticeInfo, title: "Login denied.",
		message: "The client gets no session. You can close this page.",
	}
)

// deviceNotFound is the notice of a code that names no login to decide on.
// The API doesn't say which of the reasons it is.
var deviceNotFound = alert{
	kind: noticeError, title: "This code doesn't work.",
	message: "It's mistyped or expired, or the login was already approved or denied. Run labctl login again, and use its new code.",
}

// deviceView is the page that asks for a device login's code, or that shows
// what became of one.
type deviceView struct {
	// approved and denied say that the browser comes from a decision.
	approved, denied bool
	// failed is what went wrong with the code, or nil.
	failed *alert
	code   formField
}

func newDeviceView(code string) deviceView {
	return deviceView{code: formField{
		id: "code", name: "code", label: "Code", kind: "text", value: code, autocomplete: "off",
		hint: "8 letters, such as BDKF-XQTM, which your terminal shows.", required: true, verbatim: true,
	}}
}

// deviceRequestView is the page of a device login that waits for a decision
// by user, whom its client would be signed in as.
type deviceRequestView struct {
	login apiDeviceLogin
	user  apiUser
}

// clientName and userAgent return what the client says about itself, cut to
// what the page shows.
func (v deviceRequestView) clientName() string {
	return orNone(clientText(v.login.ClientName, maxClientName))
}
func (v deviceRequestView) userAgent() string {
	return orNone(clientText(v.login.UserAgent, maxUserAgent))
}
func (v deviceRequestView) ip() string { return orNone(v.login.IP) }

// signsInAs names the user whom the client would be signed in as.
func (v deviceRequestView) signsInAs() string { return v.user.DisplayName + " (" + v.user.Email + ")" }

// orNone returns s, or what stands for nothing.
func orNone(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// clientText returns s, which a client says about itself, as the pages show
// it: cut to n characters, with an ellipsis for the rest, and with the
// replacement character for each control character, and for each that changes
// the direction of the text.
func clientText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return utf8.RuneError
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n])) + "…"
}

// deviceHandler is the handler of a page or a post about the device login
// with the code, which is "" when the browser sends none, for the signed-in
// user v.
type deviceHandler func(w http.ResponseWriter, r *http.Request, v *viewer, code string)

// aboutDevice returns the handler of a page or a post about a device login,
// which calls h. As signedIn does, it sends a browser that isn't signed in
// to sign in first; and then back to the login, after a post too, whose
// form has the code, and after a sign-in with an emailed link.
func (s *server) aboutDevice(h deviceHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		if r.Method == http.MethodPost {
			form, ok := readForm(w, r)
			if !ok {
				return
			}
			code = form.Get("code")
		}
		code = strings.TrimSpace(code)
		v, err := s.loadViewer(r, "")
		switch {
		case isUnauthenticated(err), v == nil && err == nil:
			s.deviceToSignIn(w, r, code, err != nil)
		case err != nil:
			s.failPage(w, r, v, err)
		case v.mustEnroll:
			// A session that hasn't set up MFA can't approve a login.
			s.toEnrollment(w, r)
		default:
			h(w, r, v, code)
		}
	}
}

// deviceRequestPath returns the path of the page of the device login with
// the code, or of the page that asks for one when it's "".
func deviceRequestPath(code string) string {
	if code == "" {
		return devicePath
	}
	return devicePath + "?" + url.Values{"code": {code}}.Encode()
}

// deviceToSignIn sends the browser to sign in, and then back to the device
// login with the code: with next, and with a cookie, for a sign-in with an
// emailed link, which opens the sign-in page without next. ended says that
// the browser's session has ended, as toSignIn's does.
func (s *server) deviceToSignIn(w http.ResponseWriter, r *http.Request, code string, ended bool) {
	if ended {
		s.endSession(w)
	}
	path := deviceRequestPath(code)
	if len(code) <= maxRememberedCode {
		http.SetCookie(w, s.cookie(deviceRequestCookie, path, deviceRequestMaxAge))
	}
	http.Redirect(w, r, signInPath(path), http.StatusSeeOther)
}

// deviceRequest returns the page of the device login that r's cookie
// remembers, or "". The cookie holds only a page below devicePath: anything
// else, which this UI didn't set, is nothing.
func (s *server) deviceRequest(r *http.Request) string {
	c, err := r.Cookie(s.cookieName(deviceRequestCookie))
	if err != nil {
		return ""
	}
	path := localPath(c.Value)
	if path != devicePath && !strings.HasPrefix(path, devicePath+"?") {
		return ""
	}
	return path
}

// forgetDeviceRequest deletes the cookie of the device login that the
// browser remembers, if r has one.
func (s *server) forgetDeviceRequest(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(s.cookieName(deviceRequestCookie)); err == nil {
		http.SetCookie(w, s.cookie(deviceRequestCookie, "", -1))
	}
}

// afterSignIn returns where a sign-in sends the browser: to next, or, when
// that's only the home page, to the device login that the browser remembers,
// if it does. Either way, the browser forgets the login.
func (s *server) afterSignIn(w http.ResponseWriter, r *http.Request, next string) string {
	path := s.deviceRequest(r)
	s.forgetDeviceRequest(w, r)
	if next == "/" && path != "" {
		return path
	}
	return next
}

// devicePage serves GET /device: the form that asks for the code of a device
// login; or, with ?code=, the login's page, which shows who asks to sign in,
// and has Approve and Deny. Getting the page decides nothing. After a
// decision, whose post leaves its notice as the flash, the page says what
// happens next.
func (s *server) devicePage(w http.ResponseWriter, r *http.Request, v *viewer, code string) {
	s.forgetDeviceRequest(w, r)
	if code == "" {
		p, dv := s.newPage(r, v, "Device login"), newDeviceView("")
		dv.approved = p.flash != nil && *p.flash == deviceApproved
		dv.denied = p.flash != nil && *p.flash == deviceDenied
		s.render(w, r, http.StatusOK, devicePageOf(p, dv))
		return
	}
	login, err := v.api.previewDeviceLogin(code)
	if err != nil {
		s.deviceFailed(w, r, v, code, err)
		return
	}
	s.render(w, r, http.StatusOK, deviceRequestPage(s.newPage(r, v, "Approve device login"), deviceRequestView{login: login, user: v.user}))
}

// approveDevice serves POST /device/approve: it signs the client of the
// device login in as the user.
func (s *server) approveDevice(w http.ResponseWriter, r *http.Request, v *viewer, code string) {
	s.decided(w, r, v, code, v.api.approveDeviceLogin(code), deviceApproved)
}

// denyDevice serves POST /device/deny: it refuses the device login.
func (s *server) denyDevice(w http.ResponseWriter, r *http.Request, v *viewer, code string) {
	s.decided(w, r, v, code, v.api.denyDeviceLogin(code), deviceDenied)
}

// decided answers the post of a decision on the device login with the code,
// whose call to the API returned err: the browser goes to the page that says
// what happens next, with done as its flash.
func (s *server) decided(w http.ResponseWriter, r *http.Request, v *viewer, code string, err error, done alert) {
	if err != nil {
		s.deviceFailed(w, r, v, code, err)
		return
	}
	s.setFlash(w, done)
	http.Redirect(w, r, devicePath, http.StatusSeeOther)
}

// deviceFailed answers a page or a post about the device login with the
// code, whose call to the API failed with err: with the form that asks for
// the code, filled in, and what to do next.
func (s *server) deviceFailed(w http.ResponseWriter, r *http.Request, v *viewer, code string, err error) {
	if isUnauthenticated(err) {
		s.deviceToSignIn(w, r, code, true)
		return
	}
	dv := newDeviceView(code)
	status := http.StatusNotFound
	if hasCode(err, "device_login_not_found") {
		dv.failed = &deviceNotFound
	} else {
		var a alert
		a, status = s.failure(r, err)
		dv.failed = &a
		passRetryAfter(w, err)
	}
	p := s.newPage(r, v, "Device login")
	p.path = deviceRequestPath(code)
	s.render(w, r, status, devicePageOf(p, dv))
}
