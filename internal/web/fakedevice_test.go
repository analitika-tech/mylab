package web

import (
	"net/http"
	"strings"
	"time"
)

// fakeDeviceLogin is a device login of fakeAPI.
type fakeDeviceLogin struct {
	// clientName, ip and userAgent are of the client that started it, each
	// null in the API when it's "".
	clientName, ip, userAgent string
	created                   time.Time
	// status is pending, approved or denied, and by the email of the user
	// who decided.
	status, by string
	expired    bool
}

// limitedCode is a user code that gets a 429, which says to try again in 42
// seconds, and brokenCode one that gets a 500.
const (
	limitedCode = "LLLL-LLLL"
	brokenCode  = "BBBB-BBBB"
)

// addDeviceLogin adds l, which a client started under the user code, such as
// BDKF-XQTM, and which waits for a decision, and returns it.
func (f *fakeAPI) addDeviceLogin(code string, l fakeDeviceLogin) *fakeDeviceLogin {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceLogins == nil {
		f.deviceLogins = map[string]*fakeDeviceLogin{}
	}
	l.status = "pending"
	if l.created.IsZero() {
		l.created = time.Now()
	}
	f.deviceLogins[fakeUserCode(code)] = &l
	return &l
}

// redeemDevice signs the client of the approved login l in, and returns its
// session's token.
func (f *fakeAPI) redeemDevice(l *fakeDeviceLogin) string {
	now := time.Now()
	token := f.signInWith(l.by, "device", now, now)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[token].clientName = l.clientName
	return token
}

// fakeUserCode returns a user code as the API reads it: case, white space
// and hyphens don't matter.
func fakeUserCode(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
}

// serveDeviceLogin answers the preview, approve or deny of a device login,
// op, by the user with email, as the API does: every code that names no
// login to decide on gets the same 404.
func (f *fakeAPI) serveDeviceLogin(w http.ResponseWriter, email, op string, in map[string]string) {
	code := fakeUserCode(in["user_code"])
	switch code {
	case fakeUserCode(limitedCode):
		w.Header().Set("Retry-After", "42")
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "too many requests: try again later")
		return
	case fakeUserCode(brokenCode):
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	l := f.deviceLogins[code]
	if l == nil || l.expired || l.status != "pending" {
		writeProblem(w, http.StatusNotFound, "device_login_not_found",
			"no device login waits for this code: it's wrong, expired or already decided on")
		return
	}
	switch op {
	case "preview":
		null := func(s string) any {
			if s == "" {
				return nil
			}
			return s
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"user_code": code[:4] + "-" + code[4:], "client_name": null(l.clientName), "ip": null(l.ip),
			"user_agent": null(l.userAgent), "created_at": l.created, "expires_at": l.created.Add(15 * time.Minute),
		})
		return
	case "approve":
		l.status = "approved"
	case "deny":
		l.status = "denied"
	}
	l.by = email
	w.WriteHeader(http.StatusNoContent)
}
