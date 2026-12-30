//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// apiCall is a call of the harness's to the API: for what a person does in a
// browser, which labctl has no command for.
type apiCall struct {
	user   *user  // whose session, or nil for none
	token  string // a token other than the user's session, such as a join token's
	method string
	path   string
	body   any
	// header are more of the request's, such as a forge's signature.
	header map[string]string
	// want is the status that the step expects, and code the API's error
	// code of a refusal.
	want int
	code string
}

// apiResult is the API's answer.
type apiResult struct {
	status int
	body   []byte
}

func (r apiResult) obj(t *testing.T) obj {
	t.Helper()
	var o obj
	if err := json.Unmarshal(r.body, &o); err != nil {
		t.Fatalf("the API's answer isn't a JSON object: %v: %s", err, r.body)
	}
	return o
}

// api calls the API at the master's public URL through Caddy, records the
// call, and fails t unless the answer has the status that it wants, and for
// a refusal, the code.
func (s *suite) api(t *testing.T, c apiCall) apiResult {
	t.Helper()
	var body io.Reader
	var reqBody []byte
	if c.body != nil {
		b, err := json.Marshal(c.body)
		if err != nil {
			t.Fatal(err)
		}
		reqBody, body = b, bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, c.method, masterURL+c.path, body)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range c.header {
		req.Header.Set(name, value)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token := c.token
	if token == "" && c.user != nil {
		token = c.user.Token
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("User-Agent", "mylab-e2e")
	res, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", c.method, c.path, err)
	}
	b, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatalf("%s %s: %v", c.method, c.path, err)
	}
	code := ""
	if res.StatusCode >= 400 {
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(b, &p)
		code = p.Code
	}
	ok := res.StatusCode == c.want && (c.code == "" || c.code == code)
	who := ""
	if c.user != nil {
		who = c.user.Name
	}
	resp := scrub(b)
	if len(resp) > 4096 {
		resp = resp[:4096] + "…"
	}
	var request json.RawMessage
	if reqBody != nil {
		request = json.RawMessage(scrub(reqBody))
	}
	s.rec.write(s.rec.api, apiRecord{
		Step: s.step, User: who, Method: c.method, Path: c.path, Status: res.StatusCode, Want: c.want, OK: ok,
		Request: request, Response: resp, At: time.Now().UTC(),
	})
	if !ok {
		t.Fatalf("%s %s as %q: want %d %s, got %d: %s", c.method, c.path, who, c.want, c.code, res.StatusCode, scrub(b))
	}
	return apiResult{status: res.StatusCode, body: b}
}

// get calls GET path as u, which must answer 200, and returns the object.
func (s *suite) get(t *testing.T, u *user, path string) obj {
	t.Helper()
	return s.api(t, apiCall{user: u, method: http.MethodGet, path: path, want: http.StatusOK}).obj(t)
}

// raw calls the master's public URL without recording it, for what isn't
// the API, such as /readyz and /version.
func (s *suite) raw(t *testing.T, method, path string) (int, []byte, http.Header) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, masterURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, b, res.Header
}

// ---- Mailpit

// mailMessage is a message in Mailpit.
type mailMessage struct {
	ID      string `json:"ID"`
	Subject string `json:"Subject"`
	To      []struct {
		Address string `json:"Address"`
	} `json:"To"`
	Created time.Time `json:"Created"`
}

// mailpit calls Mailpit's API, on 127.0.0.1.
func (s *suite) mailpit(t *testing.T, method, path string, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+s.cfg.mailPort+"/api/v1"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Mailpit: %s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("Mailpit: %s %s: %d %s", method, path, res.StatusCode, b)
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("Mailpit: %s %s: %v", method, path, err)
		}
	}
}

// mails returns the messages to an address with a subject, newest first.
func (s *suite) mails(t *testing.T, to, subject string) []mailMessage {
	t.Helper()
	var res struct {
		Messages []mailMessage `json:"messages"`
	}
	q := url.Values{"query": {fmt.Sprintf("to:%q subject:%q", to, subject)}}
	s.mailpit(t, http.MethodGet, "/search?"+q.Encode(), &res)
	return res.Messages
}

// waitMails waits until there are n messages to the address with the
// subject, and returns the newest one's text.
func (s *suite) waitMails(t *testing.T, to, subject string, n int) string {
	t.Helper()
	var got []mailMessage
	waitFor(t, time.Minute, fmt.Sprintf("%d emails %q to %s", n, subject, to), func() (bool, string) {
		got = s.mails(t, to, subject)
		return len(got) >= n, fmt.Sprintf("%d", len(got))
	})
	if len(got) != n {
		t.Fatalf("%d emails %q to %s, want %d", len(got), subject, to, n)
	}
	var msg struct {
		Text string `json:"Text"`
	}
	s.mailpit(t, http.MethodGet, "/message/"+got[0].ID, &msg)
	return strings.ReplaceAll(msg.Text, "\r\n", "\n")
}

// linkToken returns the token of the link to path in an email's text.
func linkToken(t *testing.T, text, path string) string {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(masterURL+path) + `#token=(\S+)`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no link to %s in the email:\n%s", path, text)
	}
	return m[1]
}

// ---- labctl login

// loginLimiter keeps labctl's device logins within the master's limit of
// device logins that a client IP address starts: a bucket of 10, which gains
// one every 6 s (DeviceStartRateLimit). Every login of the suite's comes
// from the client's address, and the scenario has more than 10 users and
// contexts, so a login waits for a token rather than get a 429.
type loginLimiter struct {
	mu   sync.Mutex
	full time.Time // when the bucket is full again
}

const (
	loginBurst    = 10
	loginInterval = 6 * time.Second
)

// take waits until the bucket has a token, with a second to spare, and
// takes it.
func (l *loginLimiter) take(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.full.Before(now) {
		l.full = now
	}
	// A token is there while the bucket is less than its burst away from
	// full.
	if wait := l.full.Add(loginInterval + time.Second).Sub(now.Add(loginBurst * loginInterval)); wait > 0 {
		t.Logf("waiting %s for the master's limit of device logins", wait.Round(time.Second))
		time.Sleep(wait)
	}
	l.full = l.full.Add(loginInterval)
}

var codeLine = regexp.MustCompile(`^\s+Code:\s+(\S+)$`)

// login logs u's labctl in to the master, with --no-browser: it reads the
// code from labctl's output, and approves it as u, with u's session, as
// the user does in the web UI. args are more flags, such as --context.
func (s *suite) login(t *testing.T, u *user, args ...string) {
	t.Helper()
	b := s.startLogin(t, u, 0, "", args...)
	code := b.waitLine(t, time.Minute, codeLine)[1]
	preview := s.api(t, apiCall{user: u, method: http.MethodPost, path: "/api/v1/auth/device-logins/preview",
		body: map[string]string{"user_code": code}, want: http.StatusOK}).obj(t)
	mustEqual(t, "the device login's client", preview.str("client_name"), "labctl on client")
	s.api(t, apiCall{user: u, method: http.MethodPost, path: "/api/v1/auth/device-logins/approve",
		body: map[string]string{"user_code": code}, want: http.StatusNoContent})
	res := b.wait(t, time.Minute)
	mustEqual(t, "labctl login's output", res.stdout, fmt.Sprintf("Logged in to %s as %s.\n", masterURL, u.Email))
}

// startLogin starts labctl login as u, which must exit with want.
func (s *suite) startLogin(t *testing.T, u *user, want int, code string, args ...string) *background {
	t.Helper()
	s.logins.take(t)
	s.sh(t, "client", "mkdir", "-p", u.home())
	return s.start(t, call{user: u, args: append([]string{"login", masterURL, "--no-browser"}, args...), want: want, code: code}, true)
}

// ---- the master's log

// masterLog returns the master's log, as docker compose logs has it.
func (s *suite) masterLog(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, errOut, code, err := s.compose(ctx, nil, "logs", "--no-color", "--no-log-prefix", "master")
	if err != nil || code != 0 {
		t.Fatalf("docker compose logs master: %v %d %s", err, code, errOut)
	}
	return out
}
