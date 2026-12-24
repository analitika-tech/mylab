package authapi_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
)

// newDeviceServer returns the API with the operations of device logins and
// of the caller's account, the world that they use, and the log that the API
// and the service write.
func newDeviceServer(t *testing.T) (http.Handler, *testworld.World, *bytes.Buffer) {
	t.Helper()
	w := testworld.New(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := auth.New(w.DB, w.Users, w.Audit, &fakeHasher{}, log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): s}}, log)
	authapi.RegisterAccount(a, s)
	authapi.RegisterDeviceLogins(a, auth.NewDeviceLogins(s, "https://lab.example.com"))
	return a, w, &buf
}

// The addresses of the tests' client and browser.
const (
	clientIP  = "198.51.100.7"
	browserIP = "192.0.2.1"
)

// startLogin starts a device login from the client's address.
func startLogin(t *testing.T, h http.Handler) authapi.StartedDeviceLogin {
	t.Helper()
	var l authapi.StartedDeviceLogin
	decode(t, do(t, h, http.MethodPost, authapi.DeviceLoginsPath, clientIP, map[string]string{"client_name": "labctl on build-01"}),
		http.StatusCreated, &l)
	return l
}

// A client starts a login and polls, a signed-in user previews and approves
// it, and the client gets a session, which the user's list shows with the
// method device and the client's name. Only the first answer, and no log,
// shows the device code, which isn't a bearer token.
func TestDeviceLoginAPI(t *testing.T) {
	h, w, log := newDeviceServer(t)
	u := withPassword(t, w)
	var browser authapi.SignInResponse
	decode(t, signIn(t, h, browserIP, u.Email, userPassword), http.StatusOK, &browser)
	if browser.Session.ClientName != nil {
		t.Errorf("a password's session has the client %q", *browser.Session.ClientName)
	}

	l := startLogin(t, h)
	if !token.DeviceCode.Valid([]byte(l.DeviceCode)) || l.IntervalSeconds != 5 ||
		l.VerificationURL != "https://lab.example.com/device" || l.VerificationURLComplete != l.VerificationURL+"?code="+l.UserCode {
		t.Fatalf("the login is %+v", l)
	}
	var later bytes.Buffer
	call := func(path, ip, tok string, body any, status int, code string) []byte {
		t.Helper()
		rec := send(t, h, http.MethodPost, path, ip, tok, body)
		later.Write(rec.Body.Bytes())
		if code != "" {
			checkCode(t, rec, status, code)
		} else if rec.Code != status {
			t.Fatalf("POST %s = %d %s, want %d", path, rec.Code, rec.Body, status)
		}
		return rec.Body.Bytes()
	}
	device, user := map[string]string{"device_code": l.DeviceCode}, map[string]string{"user_code": l.UserCode}
	call(authapi.RedeemDeviceLoginPath, clientIP, "", device, http.StatusConflict, "device_login_pending")
	for _, path := range []string{authapi.PreviewDeviceLoginPath, authapi.ApproveDeviceLoginPath, authapi.DenyDeviceLoginPath} {
		call(path, clientIP, "", user, http.StatusUnauthorized, "unauthenticated")
		call(path, clientIP, l.DeviceCode, user, http.StatusUnauthorized, "unauthenticated")
	}
	call(authapi.RedeemDeviceLoginPath, clientIP, l.DeviceCode, device, http.StatusUnauthorized, "unauthenticated")

	var p authapi.DeviceLogin
	if err := json.Unmarshal(call(authapi.PreviewDeviceLoginPath, browserIP, browser.Token, user, http.StatusOK, ""), &p); err != nil {
		t.Fatal(err)
	}
	if p.UserCode != l.UserCode || p.ClientName == nil || *p.ClientName != "labctl on build-01" || p.IP == nil || *p.IP != clientIP ||
		p.UserAgent != nil || !p.ExpiresAt.Equal(l.ExpiresAt) {
		t.Errorf("the preview is %+v", p)
	}
	call(authapi.ApproveDeviceLoginPath, browserIP, browser.Token, user, http.StatusNoContent, "")
	call(authapi.DenyDeviceLoginPath, browserIP, browser.Token, user, http.StatusNotFound, "device_login_not_found")

	var si authapi.SignInResponse
	if err := json.Unmarshal(call(authapi.RedeemDeviceLoginPath, clientIP, "", device, http.StatusOK, ""), &si); err != nil {
		t.Fatal(err)
	}
	if !sessionToken.MatchString(si.Token) || si.User.ID != u.ID || si.Session.Method != auth.MethodDevice ||
		si.Session.ClientName == nil || *si.Session.ClientName != "labctl on build-01" {
		t.Fatalf("redeeming = %+v, want a device session of the user", si)
	}
	call(authapi.RedeemDeviceLoginPath, clientIP, "", device, http.StatusUnauthorized, "invalid_or_expired_device_login")

	var list api.Page[authapi.OwnSession]
	decode(t, send(t, h, http.MethodGet, authapi.MySessionsPath, clientIP, si.Token, nil), http.StatusOK, &list)
	if len(list.Items) != 2 || list.Items[1].ID != si.Session.ID || !list.Items[1].Current || list.Items[1].Method != auth.MethodDevice ||
		list.Items[1].ClientName == nil || *list.Items[1].ClientName != "labctl on build-01" || list.Items[0].ClientName != nil {
		t.Errorf("the user's sessions are %+v", list.Items)
	}

	if strings.Contains(later.String(), l.DeviceCode) {
		t.Error("a later answer shows the device code")
	}
	for _, s := range []string{l.DeviceCode, l.UserCode, si.Token} {
		if strings.Contains(log.String(), s) {
			t.Errorf("the log shows %q", s)
		}
	}

	denied := startLogin(t, h)
	call(authapi.DenyDeviceLoginPath, browserIP, browser.Token, map[string]string{"user_code": denied.UserCode}, http.StatusNoContent, "")
	call(authapi.RedeemDeviceLoginPath, clientIP, "", map[string]string{"device_code": denied.DeviceCode},
		http.StatusForbidden, "device_login_denied")
	checkCode(t, do(t, h, http.MethodPost, authapi.DeviceLoginsPath, clientIP, map[string]string{"client_name": "lab\nctl"}),
		http.StatusUnprocessableEntity, "validation_failed")
}

// A login needs no body fields, and a client without a name has none.
func TestDeviceLoginWithoutName(t *testing.T) {
	h, w, _ := newDeviceServer(t)
	u := withPassword(t, w)
	var browser authapi.SignInResponse
	decode(t, signIn(t, h, browserIP, u.Email, userPassword), http.StatusOK, &browser)
	var l authapi.StartedDeviceLogin
	decode(t, do(t, h, http.MethodPost, authapi.DeviceLoginsPath, clientIP, map[string]string{}), http.StatusCreated, &l)
	rec := send(t, h, http.MethodPost, authapi.PreviewDeviceLoginPath, browserIP, browser.Token, map[string]string{"user_code": l.UserCode})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"client_name":null`) {
		t.Errorf("the preview is %d %s, want a null client_name", rec.Code, rec.Body)
	}
}

// Each client IP address starts 10 logins and redeems 60 times a minute.
func TestDeviceLoginClientRateLimits(t *testing.T) {
	h, _, _ := newDeviceServer(t)
	for range 10 {
		startLogin(t, h)
	}
	rec := do(t, h, http.MethodPost, authapi.DeviceLoginsPath, clientIP, map[string]string{})
	checkCode(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	// Another address isn't limited.
	var l authapi.StartedDeviceLogin
	decode(t, do(t, h, http.MethodPost, authapi.DeviceLoginsPath, browserIP, map[string]string{}), http.StatusCreated, &l)

	redeem := func(ip string, status int, code string) {
		t.Helper()
		checkCode(t, do(t, h, http.MethodPost, authapi.RedeemDeviceLoginPath, ip, map[string]string{"device_code": l.DeviceCode}), status, code)
	}
	for range 60 {
		redeem(clientIP, http.StatusConflict, "device_login_pending")
	}
	redeem(clientIP, http.StatusTooManyRequests, "rate_limited")
	redeem(browserIP, http.StatusConflict, "device_login_pending")
}

// Each user previews, approves and denies 20 times a minute, together,
// whatever address they do it from.
func TestDeviceLoginDecideRateLimit(t *testing.T) {
	h, w, _ := newDeviceServer(t)
	u, other := withPassword(t, w), withPassword(t, w)
	var mine, others authapi.SignInResponse
	decode(t, signIn(t, h, browserIP, u.Email, userPassword), http.StatusOK, &mine)
	decode(t, signIn(t, h, browserIP, other.Email, userPassword), http.StatusOK, &others)
	paths := []string{authapi.PreviewDeviceLoginPath, authapi.ApproveDeviceLoginPath, authapi.DenyDeviceLoginPath}
	guess := map[string]string{"user_code": "BBBB-BBBB"}
	for i := range 20 {
		ip := browserIP
		if i%2 == 1 {
			ip = clientIP
		}
		checkCode(t, send(t, h, http.MethodPost, paths[i%3], ip, mine.Token, guess), http.StatusNotFound, "device_login_not_found")
	}
	for _, path := range paths {
		checkCode(t, send(t, h, http.MethodPost, path, browserIP, mine.Token, guess), http.StatusTooManyRequests, "rate_limited")
		checkCode(t, send(t, h, http.MethodPost, path, browserIP, others.Token, guess), http.StatusNotFound, "device_login_not_found")
	}
}
