package authapi_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/auth/authapi"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// linkToken matches the link of a sign-in link's email, and its token.
var linkToken = regexp.MustCompile(`(?m)^https://lab\.example\.com/sign-in#token=(mll_[a-z2-7]{52})$`)

// newLinkServer returns the API with the operations of sign-in links and
// of the caller's account, which an outbox and a Service serve, the world
// that they use, and the outbox's sender.
func newLinkServer(t *testing.T) (http.Handler, *testworld.World, *mailtest.Sender) {
	t.Helper()
	w := testworld.New(t)
	s := auth.New(w.DB, w.Users, w.Audit, &fakeHasher{}, slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): s}}, slog.New(slog.DiscardHandler))
	authapi.RegisterAccount(a, s)
	authapi.RegisterSignInLinks(a, auth.NewSignInLinks(s, outbox, renderer))
	return a, w, sender
}

// requestLink requests a sign-in link for the email address from the client
// IP address.
func requestLink(t *testing.T, h http.Handler, ip, email string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, h, http.MethodPost, authapi.SignInLinksPath, ip, map[string]string{"email": email})
}

// redeemLink redeems the token from the client IP address.
func redeemLink(t *testing.T, h http.Handler, ip, tok string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, h, http.MethodPost, authapi.RedeemSignInLinkPath, ip, map[string]string{"token": tok})
}

// A user requests a link, reads its token in the email, and redeems it for
// a session, which authenticates them. The token signs in once.
func TestSignInLinkAPI(t *testing.T) {
	h, w, sender := newLinkServer(t)
	u := w.User(t)
	const ip = "192.0.2.1"
	if rec := requestLink(t, h, ip, u.Email); rec.Code != http.StatusAccepted || rec.Body.String() != "{}\n" {
		t.Fatalf("requesting a link = %d %q, want 202 {}", rec.Code, rec.Body)
	}
	m := sender.Wait(t, 1)[0]
	match := linkToken.FindStringSubmatch(m.Text)
	if m.To != u.Email || match == nil {
		t.Fatalf("the email is %+v, want a sign-in link to %s", m, u.Email)
	}

	var si authapi.SignInResponse
	decode(t, redeemLink(t, h, ip, match[1]), http.StatusOK, &si)
	if !sessionToken.MatchString(si.Token) || si.Session.Method != auth.MethodSignInLink || si.User.ID != u.ID {
		t.Fatalf("redeeming = %+v, want a session token, and a session of the user with the method sign_in_link", si)
	}
	var me authapi.User
	decode(t, send(t, h, http.MethodGet, authapi.MePath, ip, si.Token, nil), http.StatusOK, &me)
	if me.ID != u.ID {
		t.Errorf("GET /me = %+v, want the user", me)
	}
	checkCode(t, redeemLink(t, h, ip, match[1]), http.StatusUnauthorized, "invalid_or_expired_link")
}

// A request for a link gets the same answer, byte for byte, whatever the
// email address: an active user's, an unknown one, a disabled user's, one
// that isn't valid, or one over its limit. Only the request ID differs.
func TestRequestSignInLinkAnswer(t *testing.T) {
	h, w, sender := newLinkServer(t)
	active := w.User(t)
	disabled := w.User(t)
	w.SetStatus(t, disabled, users.Disabled)
	limited := w.User(t)
	for range auth.LinkEmailLimit.Count {
		requestLink(t, h, "192.0.2.99", limited.Email)
	}
	sender.Wait(t, auth.LinkEmailLimit.Count)

	var first *httptest.ResponseRecorder
	for i, email := range []string{active.Email, "nobody@mylab.test", disabled.Email, "not an address", limited.Email} {
		rec := requestLink(t, h, fmt.Sprintf("192.0.2.%d", i+1), email)
		if rec.Header().Get("X-Request-ID") == "" {
			t.Fatalf("the answer for %q has no X-Request-ID", email)
		}
		rec.Header().Del("X-Request-ID")
		if first == nil {
			first = rec
			if rec.Code != http.StatusAccepted || rec.Body.String() != "{}\n" {
				t.Fatalf("the answer for %q is %d %q, want 202 {}", email, rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != first.Code || !bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) ||
			!maps.EqualFunc(rec.Header(), first.Header(), func(a, b []string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
			t.Errorf("the answer for %q is %d %v %q; for %q it's %d %v %q",
				email, rec.Code, rec.Header(), rec.Body, active.Email, first.Code, first.Header(), first.Body)
		}
	}
	// Only the active user got an email.
	if sent := sender.Wait(t, auth.LinkEmailLimit.Count+1); len(sent) != auth.LinkEmailLimit.Count+1 || sent[len(sent)-1].To != active.Email {
		t.Errorf("the emails are %+v, want one more, to %s", sent, active.Email)
	}
}

// Each client IP address can make 10 requests for links a minute, and 20
// redemptions.
func TestSignInLinkRateLimits(t *testing.T) {
	h, _, _ := newLinkServer(t)
	const ip = "192.0.2.1"
	for i := range 10 {
		if rec := requestLink(t, h, ip, fmt.Sprintf("user%d@mylab.test", i)); rec.Code != http.StatusAccepted {
			t.Fatalf("request %d = %d %s, want 202", i+1, rec.Code, rec.Body)
		}
	}
	rec := requestLink(t, h, ip, "another@mylab.test")
	checkCode(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	// Another address isn't limited.
	if rec := requestLink(t, h, "192.0.2.2", "another@mylab.test"); rec.Code != http.StatusAccepted {
		t.Errorf("a request from another address = %d %s, want 202", rec.Code, rec.Body)
	}

	unknown, _ := token.New(token.SignInLink)
	for range 20 {
		checkCode(t, redeemLink(t, h, ip, string(unknown.Reveal())), http.StatusUnauthorized, "invalid_or_expired_link")
	}
	checkCode(t, redeemLink(t, h, ip, string(unknown.Reveal())), http.StatusTooManyRequests, "rate_limited")
}

// On a master without email, every request for a link gets the same refusal,
// whatever the address, so that it tells no one who has an account.
func TestRequestSignInLinkWithoutEmail(t *testing.T) {
	w := testworld.New(t)
	s := auth.New(w.DB, w.Users, w.Audit, &fakeHasher{}, slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{}, slog.New(slog.DiscardHandler))
	authapi.RegisterSignInLinks(a, auth.NewSignInLinks(s, mailtest.NoEmail(w.DB, w.Keyring, w.Audit), renderer))
	disabled := w.User(t)
	w.SetStatus(t, disabled, users.Disabled)
	requestID := regexp.MustCompile(`"instance":"[^"]*"`)
	var first string
	for i, email := range []string{w.User(t).Email, "nobody@mylab.test", disabled.Email, "not an address", ""} {
		rec := requestLink(t, a, fmt.Sprintf("192.0.2.%d", i+1), email)
		body := requestID.ReplaceAllString(rec.Body.String(), "")
		if first == "" {
			first = body
		}
		if body != first {
			t.Errorf("the answer for %q is %s, want the others' %s", email, body, first)
		}
		checkCode(t, rec, http.StatusConflict, "email_not_configured")
	}
}
