package registries_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The credentials that the tests' registries accept.
const (
	labUser     = "lab"
	labPassword = "correct horse"
)

// The messages of the results that don't name a host.
const (
	tokenService = "the registry's token service"
	notAllowed   = " is at an address that tests don't connect to: " +
		"a loopback, link-local, multicast or unspecified address, one of 0.0.0.0/8, or a cloud's metadata service"
	realmNotUsed = "the registry named a token service whose URL the master doesn't use: " +
		"it must be an https:// URL, or for an http:// registry an http:// one"
)

// basic returns the Authorization header of basic authentication with the
// username and the password.
func basic(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

// recorded is a request that a test's server received, as the tests check
// it.
type recorded struct {
	path, query, authorization string
	// close reports whether the client asked to close the connection after
	// the request.
	close bool
}

// recorder records the requests that a test's server receives.
type recorder struct {
	mu       sync.Mutex
	requests []recorded
}

func (rec *recorder) record(r *http.Request) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.requests = append(rec.requests, recorded{
		path: r.URL.Path, query: r.URL.RawQuery, authorization: r.Header.Get("Authorization"), close: r.Close,
	})
}

// all returns the requests that the server received, in order.
func (rec *recorder) all() []recorded {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.requests)
}

// serve starts a server for the test, a TLS one, or a plain HTTP one when
// plain, that records the requests that it receives and answers them with
// h.
func serve(t *testing.T, plain bool, h http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		h(w, r)
	}))
	// The handshakes that the tests fail on purpose aren't news.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	if plain {
		srv.Start()
	} else {
		srv.StartTLS()
	}
	t.Cleanup(srv.Close)
	return srv, rec
}

// hostport returns the address of the server: its host and its port.
func hostport(srv *httptest.Server) string {
	return srv.Listener.Addr().String()
}

// abandon waits until r's client hangs up, and then drops the connection
// without an answer. A handler that returns without writing answers 200,
// and that answer can reach the client: a client that gives up sends TLS's
// close_notify, which ends r's context, before it closes the connection,
// and net/http's client keeps an answer that races with its own close.
func abandon(r *http.Request) {
	<-r.Context().Done()
	panic(http.ErrAbortHandler)
}

// basicRegistry starts a registry, a TLS one, or a plain HTTP one when
// plain, that signs in with basic authentication, as the lab's does: it
// answers /v2/ with 200 to lab and the password, and others with 401.
func basicRegistry(t *testing.T, plain bool, password string) (*httptest.Server, *recorder) {
	t.Helper()
	return serve(t, plain, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" && r.Header.Get("Authorization") == basic(labUser, password) {
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Registry Realm"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
}

// listen listens on a loopback port for the test.
func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// silent starts a TCP server that accepts connections and never writes to
// them, and returns its address.
func silent(t *testing.T) string {
	t.Helper()
	ln := listen(t)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				// Until the client hangs up.
				_, _ = io.Copy(io.Discard, c)
				_ = c.Close()
			}()
		}
	}()
	return ln.Addr().String()
}

// reply starts a TCP server that reads what each connection sends first,
// writes the answer, if any, and closes the connection, and returns its
// address.
func reply(t *testing.T, answer string) string {
	t.Helper()
	ln := listen(t)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 64<<10))
			_, _ = io.WriteString(c, answer)
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

// env is a project, its owner, and a Service whose tests connect to
// loopback addresses too, and trust httptest's TLS servers.
type env struct {
	s     *registries.Service
	w     *testworld.World
	owner users.User
	p     string
	// ctx is the owner's.
	ctx context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	return &env{s: s, w: w, owner: owner, p: p, ctx: testworld.As(t.Context(), owner)}
}

// test tests the tests' credentials against the registry at url, as the
// project's owner, and returns the result.
func (e *env) test(t *testing.T, url string) registries.Result {
	t.Helper()
	return e.testAs(t, url, labUser, labPassword)
}

// testAs tests the username and the password against the registry at url,
// as the project's owner, and returns the result.
func (e *env) testAs(t *testing.T, url, username, password string) registries.Result {
	t.Helper()
	r, err := e.s.Test(e.ctx, e.p, registries.Credentials{
		URL: url, Username: username, Password: secret.New([]byte(password)),
	})
	if err != nil {
		t.Fatalf("Test(%s) as %s: %v", url, username, err)
	}
	return r
}

// checkResult fails the test unless got is want.
func checkResult(t *testing.T, what string, got, want registries.Result) {
	t.Helper()
	if got != want {
		t.Errorf("%s: the result is %+v,\nwant %+v", what, got, want)
	}
}

// A registry that signs in with basic authentication, such as the lab's,
// answers /v2/ with 200 to the credentials that it accepts, and others with
// 401.
func TestTestBasic(t *testing.T) {
	e := newEnv(t)
	srv, rec := basicRegistry(t, false, labPassword)
	registry := "the registry at " + hostport(srv)
	// The URL's path is for people: the test asks for /v2/ at the root of
	// the host, as Docker does.
	checkResult(t, "the right password", e.test(t, srv.URL+"/Example-Org/"), registries.Result{
		Code: registries.CodeOK, Message: registry + " accepted the credentials",
	})
	checkResult(t, "a wrong password", e.testAs(t, srv.URL, labUser, "wrong horse"), registries.Result{
		Code: registries.CodeAuthFailed, Message: registry + " refused the credentials",
	})

	// Each test sends the credentials with basic authentication, once, on
	// a connection that it closes.
	want := []recorded{
		{path: "/v2/", authorization: basic(labUser, labPassword), close: true},
		{path: "/v2/", authorization: basic(labUser, "wrong horse"), close: true},
	}
	if got := rec.all(); !slices.Equal(got, want) {
		t.Errorf("the registry received %+v, want %+v", got, want)
	}
	// Tests of credentials that aren't saved have no target ID.
	details := `{"host": "` + hostport(srv) + `", "code": "%s"}`
	checkEvents(t, e.w, e.p,
		event{audit.RegistryTested, audit.Failed, e.owner.ID, "", fmt.Sprintf(details, "auth_failed")},
		event{audit.RegistryTested, audit.Success, e.owner.ID, "", fmt.Sprintf(details, "ok")},
	)
}

// Over http://, the credentials go in the clear, which the result says.
func TestTestInsecure(t *testing.T) {
	e := newEnv(t)
	srv, _ := basicRegistry(t, true, labPassword)
	registry := "the registry at " + hostport(srv)
	checkResult(t, "the right password", e.test(t, srv.URL), registries.Result{
		Code: registries.CodeOK, Message: registry + " accepted the credentials", Insecure: true,
	})
	checkResult(t, "a wrong password", e.testAs(t, srv.URL, labUser, "wrong horse"), registries.Result{
		Code: registries.CodeAuthFailed, Message: registry + " refused the credentials", Insecure: true,
	})
}

// A registry answers /v2/ with 200 or 401, or refuses with 403; other
// answers aren't a registry's.
func TestTestStatuses(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		status    int
		challenge string
		code      string
		// message is the message after "the registry at <host> ".
		message string
	}{
		{http.StatusOK, "", registries.CodeOK, "accepted the credentials"},
		{http.StatusUnauthorized, "", registries.CodeAuthFailed, "refused the credentials"},
		{http.StatusUnauthorized, `Basic realm="r", Digest realm="d", nonce="n"`, registries.CodeAuthFailed,
			"refused the credentials"},
		{http.StatusForbidden, "", registries.CodeAuthFailed, "refused the credentials"},
		{http.StatusNoContent, "", registries.CodeUnexpectedResponse,
			"answered /v2/ with the HTTP status 204, where a registry answers 200 or 401"},
		{http.StatusNotFound, "", registries.CodeUnexpectedResponse,
			"answered /v2/ with the HTTP status 404, where a registry answers 200 or 401"},
		{http.StatusInternalServerError, "", registries.CodeUnexpectedResponse,
			"answered /v2/ with the HTTP status 500, where a registry answers 200 or 401"},
	} {
		srv, _ := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
			if tc.challenge != "" {
				w.Header().Set("WWW-Authenticate", tc.challenge)
			}
			w.WriteHeader(tc.status)
		})
		checkResult(t, fmt.Sprintf("%d %s", tc.status, tc.challenge), e.test(t, srv.URL), registries.Result{
			Code: tc.code, Message: "the registry at " + hostport(srv) + " " + tc.message,
		})
	}
}

// A registry that signs in with tokens answers /v2/ with 401 and a Bearer
// challenge, and its token service answers the credentials, with a token
// when it accepts them.
func TestTestBearer(t *testing.T) {
	e := newEnv(t)
	// padded returns a token service's answer of n bytes.
	padded := func(n int) string {
		const answer = `{"token": "t"}`
		return answer + strings.Repeat(" ", n-len(answer))
	}
	type answer struct {
		status int
		body   string
	}
	// The token service tells the cases apart by their usernames, and
	// answers each with its answer to the right password.
	answers := map[string]answer{
		"token":        {http.StatusOK, `{"token": "t", "expires_in": 300}`},
		"access-token": {http.StatusOK, `{"access_token": "a"}`},
		"longest":      {http.StatusOK, padded(registries.MaxBodyBytes)},
		"too-long":     {http.StatusOK, padded(registries.MaxBodyBytes + 1)},
		"no-token":     {http.StatusOK, `{"token": "", "access_token": ""}`},
		"not-json":     {http.StatusOK, `token=t`},
		"number":       {http.StatusOK, `{"token": 5}`},
		"cut-short":    {http.StatusOK, `{"token": "t"}`},
		"forbidden":    {http.StatusForbidden, ""},
		"not-found":    {http.StatusNotFound, ""},
		"error":        {http.StatusInternalServerError, `{"token": "t"}`},
	}
	tokens, tokenRec := serve(t, false, func(w http.ResponseWriter, r *http.Request) {
		username, password, _ := r.BasicAuth()
		a, ok := answers[username]
		if !ok || password != labPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if username == "cut-short" {
			// The connection closes a byte before the end of the answer,
			// whose token reads as one.
			w.Header().Set("Content-Length", strconv.Itoa(len(a.body)+1))
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	})
	// The registry names its token service in its second challenge, with a
	// query of the token service's own, whose service and account give way
	// to the challenge's service and the username.
	reg, regRec := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("WWW-Authenticate", `Basic realm="basic"`)
		w.Header().Add("WWW-Authenticate", `Bearer realm="`+tokens.URL+
			`/token?client=mylab&service=elsewhere&account=someone",service="registry.example",scope="registry:catalog:*"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	registry := "the registry at " + hostport(reg)
	const statuses = ", where it answers 200, or 401 or 403 to credentials that it refuses"
	cases := []struct {
		username, password, code, message string
	}{
		{"token", labPassword, registries.CodeOK, registry + " accepted the credentials"},
		{"access-token", labPassword, registries.CodeOK, registry + " accepted the credentials"},
		{"longest", labPassword, registries.CodeOK, registry + " accepted the credentials"},
		{"token", "wrong horse", registries.CodeAuthFailed, tokenService + " refused the credentials"},
		{"forbidden", labPassword, registries.CodeAuthFailed, tokenService + " refused the credentials"},
		{"too-long", labPassword, registries.CodeUnexpectedResponse, tokenService + " answered without a token"},
		{"no-token", labPassword, registries.CodeUnexpectedResponse, tokenService + " answered without a token"},
		{"not-json", labPassword, registries.CodeUnexpectedResponse, tokenService + " answered without a token"},
		{"number", labPassword, registries.CodeUnexpectedResponse, tokenService + " answered without a token"},
		{"cut-short", labPassword, registries.CodeUnexpectedResponse,
			tokenService + " closed the connection, or didn't answer with HTTP"},
		{"not-found", labPassword, registries.CodeUnexpectedResponse,
			tokenService + " answered with the HTTP status 404" + statuses},
		{"error", labPassword, registries.CodeUnexpectedResponse,
			tokenService + " answered with the HTTP status 500" + statuses},
	}
	for _, tc := range cases {
		checkResult(t, tc.username+":"+tc.password, e.testAs(t, reg.URL, tc.username, tc.password),
			registries.Result{Code: tc.code, Message: tc.message})
	}

	// Each test asked the registry for /v2/ once, and then the token
	// service for a token, with the credentials, for the challenge's
	// service and scope, as the account of the username, with the rest of
	// the realm's own query.
	regs, toks := regRec.all(), tokenRec.all()
	if len(regs) != len(cases) || len(toks) != len(cases) {
		t.Fatalf("the registry received %d requests, and the token service %d, want %d each",
			len(regs), len(toks), len(cases))
	}
	for i, tc := range cases {
		auth := basic(tc.username, tc.password)
		if want := (recorded{path: "/v2/", authorization: auth, close: true}); regs[i] != want {
			t.Errorf("the registry received %+v, want %+v", regs[i], want)
		}
		query := url.Values{
			"client": {"mylab"}, "service": {"registry.example"}, "scope": {"registry:catalog:*"},
			"account": {tc.username},
		}
		got, err := url.ParseQuery(toks[i].query)
		if toks[i].path != "/token" || err != nil || got.Encode() != query.Encode() ||
			toks[i].authorization != auth || !toks[i].close {
			t.Errorf("the token service received %+v, want /token?%s, with %s", toks[i], query.Encode(), auth)
		}
	}
}

// The token request has the challenge's service and scope when it gives
// them.
func TestTestBearerParameters(t *testing.T) {
	e := newEnv(t)
	tokens, tokenRec := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"token": "t"}`)
	})
	realm := tokens.URL + "/token"
	for _, tc := range []struct{ params, query string }{
		{`realm="` + realm + `",service="s"`, "account=lab%2Bci%40example.com&service=s"},
		{`realm="` + realm + `"`, "account=lab%2Bci%40example.com"},
		{`realm="` + realm + `",service="",scope=""`, "account=lab%2Bci%40example.com"},
	} {
		reg, _ := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", "Bearer "+tc.params)
			w.WriteHeader(http.StatusUnauthorized)
		})
		got := e.testAs(t, reg.URL, "lab+ci@example.com", labPassword)
		if !got.OK() {
			t.Errorf("Bearer %s: the result is %+v, want ok", tc.params, got)
		}
		toks := tokenRec.all()
		if q := toks[len(toks)-1].query; q != tc.query {
			t.Errorf("Bearer %s: the token request's query is %s, want %s", tc.params, q, tc.query)
		}
	}
}

// The master asks for tokens only at an https:// token service, or at an
// http:// one for an http:// registry, without user info, and at an address
// that tests connect to.
func TestTestRealm(t *testing.T) {
	e := newEnv(t)
	issue := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"token": "t"}`) }
	tokens, tokenRec := serve(t, false, issue)
	plainTokens, plainRec := serve(t, true, issue)
	th, ph := hostport(tokens), hostport(plainTokens)
	// The registries name the realm of the username.
	realms := map[string]string{
		"https":      "https://" + th + "/token",
		"http":       "http://" + ph + "/token",
		"user-info":  "https://lab:secret@" + th + "/token",
		"relative":   "/token",
		"no-host":    "https:///token",
		"ftp":        "ftp://" + th + "/token",
		"invalid":    "https://" + th + "/%zz",
		"link-local": "https://169.254.169.254/token",
		"metadata":   "https://[fd00:ec2::254]/token",
	}
	challenge := func(w http.ResponseWriter, r *http.Request) {
		username, _, _ := r.BasicAuth()
		if realm, ok := realms[username]; ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+realm+`",service="registry.example"`)
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer service="registry.example"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
	reg, _ := serve(t, false, challenge)
	plainReg, _ := serve(t, true, challenge)
	for _, tc := range []struct {
		// plain is whether the registry is http://.
		plain             bool
		username          string
		code, message     string
		insecureAndPlain  bool
		namesTokenService bool
	}{
		{false, "https", registries.CodeOK, "the registry at " + hostport(reg) + " accepted the credentials", false, false},
		{false, "http", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{true, "http", registries.CodeOK, "the registry at " + hostport(plainReg) + " accepted the credentials", true, false},
		{true, "https", registries.CodeOK, "the registry at " + hostport(plainReg) + " accepted the credentials", true, false},
		{false, "user-info", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{false, "relative", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{false, "no-host", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{false, "ftp", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{true, "ftp", registries.CodeUnexpectedResponse, realmNotUsed, true, false},
		{false, "invalid", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{false, "none", registries.CodeUnexpectedResponse, realmNotUsed, false, false},
		{false, "link-local", registries.CodeAddressNotAllowed, tokenService + notAllowed, false, true},
		{false, "metadata", registries.CodeAddressNotAllowed, tokenService + notAllowed, false, true},
	} {
		u := reg.URL
		if tc.plain {
			u = plainReg.URL
		}
		checkResult(t, fmt.Sprintf("the realm %s, from %s", tc.username, u), e.testAs(t, u, tc.username, labPassword),
			registries.Result{Code: tc.code, Message: tc.message, Insecure: tc.insecureAndPlain})
	}
	if n, m := len(tokenRec.all()), len(plainRec.all()); n != 2 || m != 1 {
		t.Errorf("the token services received %d and %d requests, want 2 and 1", n, m)
	}
}

// A test follows up to 3 redirects, none from https:// to http://, and the
// credentials go only to the registry's own host.
func TestTestRedirects(t *testing.T) {
	e := newEnv(t)
	// The registry redirects as many times as the username says, and then
	// answers 200.
	hops, hopsRec := serve(t, false, func(w http.ResponseWriter, r *http.Request) {
		username, _, _ := r.BasicAuth()
		n, _ := strconv.Atoi(strings.TrimPrefix(username, "hops-"))
		if hop, _ := strconv.Atoi(r.URL.Query().Get("hop")); hop < n {
			http.Redirect(w, r, "/v2/?hop="+strconv.Itoa(hop+1), http.StatusFound)
		}
	})
	registry := "the registry at " + hostport(hops)
	checkResult(t, "3 redirects", e.testAs(t, hops.URL, "hops-3", labPassword), registries.Result{
		Code: registries.CodeOK, Message: registry + " accepted the credentials",
	})
	checkResult(t, "4 redirects", e.testAs(t, hops.URL, "hops-4", labPassword), registries.Result{
		Code: registries.CodeUnexpectedResponse, Message: registry + " redirected the master more than 3 times",
	})
	var want []recorded
	for _, username := range []string{"hops-3", "hops-4"} {
		for hop := range registries.MaxRedirects + 1 {
			query := ""
			if hop > 0 {
				query = "hop=" + strconv.Itoa(hop)
			}
			want = append(want, recorded{path: "/v2/", query: query, authorization: basic(username, labPassword), close: true})
		}
	}
	if got := hopsRec.all(); !slices.Equal(got, want) {
		t.Errorf("the registry received %+v,\nwant %+v", got, want)
	}

	// No redirect goes from https:// to http://: neither the first, nor
	// one after a redirect from http:// to https://.
	insecure, insecureRec := basicRegistry(t, true, labPassword)
	toHTTP, _ := serve(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, insecure.URL+"/v2/", http.StatusFound)
	})
	checkResult(t, "from https:// to http://", e.test(t, toHTTP.URL), registries.Result{
		Code:    registries.CodeUnexpectedResponse,
		Message: "the registry at " + hostport(toHTTP) + " redirected the master from https:// to http://",
	})
	toHTTPS, toHTTPSRec := serve(t, true, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, toHTTP.URL+"/v2/", http.StatusFound)
	})
	checkResult(t, "from http:// to https://, and back", e.test(t, toHTTPS.URL), registries.Result{
		Code:     registries.CodeUnexpectedResponse,
		Message:  "the registry at " + hostport(toHTTPS) + " redirected the master from https:// to http://",
		Insecure: true,
	})
	if n, m := len(insecureRec.all()), len(toHTTPSRec.all()); n != 0 || m != 1 {
		t.Errorf("the servers received %d and %d requests, want 0 and 1", n, m)
	}

	// To another host, the credentials don't go.
	elsewhere, elsewhereRec := basicRegistry(t, true, labPassword)
	_, port, err := net.SplitHostPort(hostport(elsewhere))
	if err != nil {
		t.Fatal(err)
	}
	toElsewhere, _ := serve(t, true, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:"+port+"/v2/", http.StatusFound)
	})
	checkResult(t, "to another host", e.test(t, toElsewhere.URL), registries.Result{
		Code: registries.CodeAuthFailed, Message: "the registry at " + hostport(toElsewhere) + " refused the credentials",
		Insecure: true,
	})
	if got, want := elsewhereRec.all(), []recorded{{path: "/v2/", close: true}}; !slices.Equal(got, want) {
		t.Errorf("the other host received %+v, want %+v", got, want)
	}
}

// A test that doesn't finish in time is a timeout, whichever request it
// waits for: it has one deadline, for all its requests.
func TestTestTimeout(t *testing.T) {
	e := newEnv(t)
	registries.AllowLoopback(e.s, testCAs(), time.Second)
	const late = "the test didn't finish within 1s: "

	hung, _ := serve(t, false, func(_ http.ResponseWriter, r *http.Request) { abandon(r) })
	checkResult(t, "a registry that doesn't answer", e.test(t, hung.URL), registries.Result{
		Code: registries.CodeTimeout, Message: late + "the registry at " + hostport(hung) + " didn't answer in time",
	})
	// A handshake that doesn't finish in time is a timeout too, not a TLS
	// error.
	addr := silent(t)
	checkResult(t, "a server that doesn't answer the handshake", e.test(t, "https://"+addr), registries.Result{
		Code: registries.CodeTimeout, Message: late + "the registry at " + addr + " didn't answer in time",
	})

	// The registry and its token service each answer within the deadline,
	// but not both. The deadline is longer here, so that the registry's
	// answer is in time even on a busy machine.
	registries.AllowLoopback(e.s, testCAs(), 2*time.Second)
	const delay = 1200 * time.Millisecond
	// wait waits for delay. When r's client hangs up first, it drops the
	// connection without an answer, as abandon does.
	wait := func(r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			panic(http.ErrAbortHandler)
		}
	}
	tokens, _ := serve(t, false, func(w http.ResponseWriter, r *http.Request) {
		wait(r)
		_, _ = io.WriteString(w, `{"token": "t"}`)
	})
	reg, _ := serve(t, false, func(w http.ResponseWriter, r *http.Request) {
		wait(r)
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+tokens.URL+`/token"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	checkResult(t, "a registry and a token service that take their time", e.test(t, reg.URL), registries.Result{
		Code: registries.CodeTimeout, Message: "the test didn't finish within 2s: " + tokenService + " didn't answer in time",
	})
}

// Out of the tests, a test takes 10 s at most, as the API documents.
func TestTestTimeoutOfNew(t *testing.T) {
	w := testworld.New(t)
	if got := registries.Timeout(registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)); got != 10*time.Second {
		t.Errorf("New's tests take up to %v, want 10s", got)
	}
}

// A TLS handshake that fails is a tls_error, whose message says why when it
// can.
func TestTestTLS(t *testing.T) {
	e := newEnv(t)
	srv, _ := basicRegistry(t, false, labPassword)
	hp := hostport(srv)
	const certificate = " isn't valid for its host, or a CA that the master trusts didn't issue it"

	// The system's CAs didn't issue httptest's certificate.
	system := registries.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit)
	registries.AllowLoopback(system, nil, 5*time.Second)
	got, err := system.Test(e.ctx, e.p, registries.Credentials{URL: srv.URL, Username: labUser, Password: password(labPassword)})
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, "an untrusted certificate", got, registries.Result{
		Code: registries.CodeTLSError, Message: "the certificate of the registry at " + hp + certificate,
	})
	// httptest's certificate is for 127.0.0.1, ::1 and example.com.
	_, port, err := net.SplitHostPort(hp)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, "a certificate for other hosts", e.test(t, "https://localhost:"+port), registries.Result{
		Code: registries.CodeTLSError, Message: "the certificate of the registry at localhost:" + port + certificate,
	})

	plain, _ := basicRegistry(t, true, labPassword)
	checkResult(t, "an http:// server", e.test(t, "https://"+hostport(plain)), registries.Result{
		Code:    registries.CodeTLSError,
		Message: "the registry at " + hostport(plain) + " didn't answer with TLS: it may serve http:// only",
	})
	ssh := reply(t, "SSH-2.0-OpenSSH_9.6\r\n")
	checkResult(t, "a server that speaks another protocol", e.test(t, "https://"+ssh), registries.Result{
		Code: registries.CodeTLSError, Message: "the registry at " + ssh + " didn't answer with TLS: it may serve http:// only",
	})
	addr := reply(t, "")
	checkResult(t, "a server that hangs up", e.test(t, "https://"+addr), registries.Result{
		Code: registries.CodeTLSError, Message: "the TLS handshake with the registry at " + addr + " failed",
	})
	old := httptest.NewUnstartedServer(http.NotFoundHandler())
	old.Config.ErrorLog = log.New(io.Discard, "", 0)
	old.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11} //nolint:gosec // G402: a server that the master refuses.
	old.StartTLS()
	t.Cleanup(old.Close)
	checkResult(t, "a server of TLS 1.1", e.test(t, old.URL), registries.Result{
		Code: registries.CodeTLSError, Message: "the TLS handshake with the registry at " + hostport(old) + " failed",
	})

	// The token service's handshake, too.
	reg, _ := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+hostport(plain)+`/token"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	checkResult(t, "an http:// token service", e.test(t, reg.URL), registries.Result{
		Code: registries.CodeTLSError, Message: tokenService + " didn't answer with TLS: it may serve http:// only",
	})
}

// A registry that can't be reached, or that doesn't answer with HTTP.
func TestTestFailures(t *testing.T) {
	e := newEnv(t)
	ln := listen(t)
	closed := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	checkResult(t, "a port that nothing listens on", e.test(t, "http://"+closed), registries.Result{
		Code:    registries.CodeUnreachable,
		Message: "the registry at " + closed + " refused the connection: nothing listens on the port", Insecure: true,
	})
	for what, addr := range map[string]string{
		"a server that hangs up":                reply(t, ""),
		"a server that speaks another protocol": reply(t, "SSH-2.0-OpenSSH_9.6\r\n"),
	} {
		checkResult(t, what, e.test(t, "http://"+addr), registries.Result{
			Code:    registries.CodeUnexpectedResponse,
			Message: "the registry at " + addr + " closed the connection, or didn't answer with HTTP", Insecure: true,
		})
	}
	// The headers of an answer are read up to 64 KiB.
	for size, code := range map[int]string{60 << 10: registries.CodeOK, 64 << 10: registries.CodeUnexpectedResponse} {
		srv, _ := serve(t, false, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Padding", strings.Repeat("x", size))
		})
		if got := e.test(t, srv.URL); got.Code != code {
			t.Errorf("headers of %d bytes: the result is %+v, want %s", size, got, code)
		}
	}
}

// A test whose caller stops waiting ends without a result, and records
// nothing.
func TestTestCanceled(t *testing.T) {
	e := newEnv(t)
	arrived := make(chan struct{}, 2)
	srv, _ := serve(t, false, func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		abandon(r)
	})
	saved := create(t, e.s, e.owner, e.p, "saved", srv.URL)
	for what, run := range map[string]func(ctx context.Context) error{
		"Test": func(ctx context.Context) error {
			_, err := e.s.Test(ctx, e.p, registries.Credentials{URL: srv.URL, Username: labUser, Password: password(labPassword)})
			return err
		},
		"TestSaved": func(ctx context.Context) error {
			_, err := e.s.TestSaved(ctx, e.p, saved.ID)
			return err
		},
	} {
		ctx, cancel := context.WithCancel(e.ctx)
		go func() {
			select {
			case <-arrived:
			case <-ctx.Done():
			}
			cancel()
		}()
		if err := run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("%s, canceled: %v, want context.Canceled", what, err)
		}
		cancel()
	}
	checkEvents(t, e.w, e.p,
		done(audit.RegistryCreated, e.owner.ID, saved.ID, `{"host": "`+hostport(srv)+`", "insecure": false}`))
}

// A saved registry is tested with its saved credentials, by whoever may
// read it.
func TestTestSaved(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, stranger := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	srv, rec := basicRegistry(t, false, "password of team")
	plain, _ := basicRegistry(t, true, "password of lab")
	team := create(t, s, owner, p, "team", srv.URL+"/team")
	lab := create(t, s, owner, p, "lab", plain.URL)
	asViewer := testworld.As(t.Context(), viewer)
	hp, php := hostport(srv), hostport(plain)

	for _, tc := range []struct {
		r    registries.Registry
		want registries.Result
	}{
		{team, registries.Result{Code: registries.CodeOK, Message: "the registry at " + hp + " accepted the credentials"}},
		{lab, registries.Result{
			Code: registries.CodeOK, Message: "the registry at " + php + " accepted the credentials", Insecure: true,
		}},
	} {
		got, err := s.TestSaved(asViewer, p, tc.r.ID)
		if err != nil {
			t.Fatal(err)
		}
		checkResult(t, "TestSaved("+tc.r.Name+")", got, tc.want)
	}
	// It tests the password that's saved now.
	if _, err := s.Update(testworld.As(t.Context(), owner), p, team.ID, registries.Update{
		Password: password("new password"),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.TestSaved(asViewer, p, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, "TestSaved(team) after a new password", got, registries.Result{
		Code: registries.CodeAuthFailed, Message: "the registry at " + hp + " refused the credentials",
	})
	_, err = s.TestSaved(testworld.As(t.Context(), stranger), p, team.ID)
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	want := []recorded{
		{path: "/v2/", authorization: basic(labUser, "password of team"), close: true},
		{path: "/v2/", authorization: basic(labUser, "new password"), close: true},
	}
	if got := rec.all(); !slices.Equal(got, want) {
		t.Errorf("the registry received %+v, want %+v", got, want)
	}
	checkEvents(t, w, p,
		event{audit.RegistryTested, audit.Failed, viewer.ID, team.ID, `{"host": "` + hp + `", "code": "auth_failed"}`},
		done(audit.RegistryUpdated, owner.ID, team.ID, `{"fields": ["password"]}`),
		done(audit.RegistryTested, viewer.ID, lab.ID, `{"host": "`+php+`", "code": "ok"}`),
		done(audit.RegistryTested, viewer.ID, team.ID, `{"host": "`+hp+`", "code": "ok"}`),
		done(audit.RegistryCreated, owner.ID, lab.ID, `{"host": "`+php+`", "insecure": true}`),
		done(audit.RegistryCreated, owner.ID, team.ID, `{"host": "`+hp+`", "insecure": false}`),
	)
}

// Testing credentials that aren't saved sends them where the caller
// chooses, so it needs registries.create; the fields are checked first, all
// at once.
func TestTestRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, stranger := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	srv, rec := basicRegistry(t, false, labPassword)
	ctx := testworld.As(t.Context(), owner)

	_, err := s.Test(ctx, p, registries.Credentials{URL: srv.URL + "/?x", Username: "lab:admin", Password: secret.New([]byte{})})
	checkError(t, "every field invalid", err, apperr.Validation, "validation_failed",
		"body.url: has a query", "body.username: has a colon, which basic authentication can't send in a username",
		"body.password: is empty")
	_, err = s.Test(ctx, p, registries.Credentials{URL: srv.URL, Username: labUser})
	checkError(t, "no password", err, apperr.Validation, "validation_failed", "body.password: is empty")
	valid := registries.Credentials{URL: srv.URL, Username: labUser, Password: password(labPassword)}
	_, err = s.Test(testworld.As(t.Context(), viewer), p, valid)
	checkCode(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied)
	_, err = s.Test(testworld.As(t.Context(), stranger), p, valid)
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")
	if got := rec.all(); len(got) != 0 {
		t.Errorf("the registry received %+v, want nothing", got)
	}
	checkEvents(t, w, p)
}

// Out of the tests, a test connects to no loopback, link-local, multicast
// or unspecified address, nor to a cloud's metadata service, whatever its
// URL names.
func TestTestAddressNotAllowed(t *testing.T) {
	w := testworld.New(t)
	s := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	srv, rec := basicRegistry(t, true, labPassword)
	_, port, err := net.SplitHostPort(hostport(srv))
	if err != nil {
		t.Fatal(err)
	}
	for _, hostport := range []string{
		"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port, "0.0.0.0:" + port, "[::]:" + port,
		"169.254.169.254", "[fe80::1]", "224.0.0.1", "[ff02::1]", "100.100.100.200", "[fd00:ec2::254]",
	} {
		got, err := s.Test(ctx, p, registries.Credentials{
			URL: "http://" + hostport, Username: labUser, Password: password(labPassword),
		})
		if err != nil {
			t.Fatal(err)
		}
		checkResult(t, hostport, got, registries.Result{
			Code: registries.CodeAddressNotAllowed, Message: "the registry at " + hostport + notAllowed, Insecure: true,
		})
	}
	if got := rec.all(); len(got) != 0 {
		t.Errorf("the registry received %+v, want nothing", got)
	}
}

// proxied is the variable of the environment that tells TestTestNoProxy
// that it runs in the process that it started.
const proxied = "MYLAB_TEST_PROXIED"

// A test connects to the registry itself, never to a proxy that the
// environment names, as net/http's clients otherwise do: the master would
// then check the proxy's address alone, and the proxy would connect to any.
func TestTestNoProxy(t *testing.T) {
	if os.Getenv(proxied) != "" {
		e := newEnv(t)
		checkResult(t, "169.254.169.254, with a proxy", e.test(t, "http://169.254.169.254"), registries.Result{
			Code: registries.CodeAddressNotAllowed, Message: "the registry at 169.254.169.254" + notAllowed, Insecure: true,
		})
		return
	}
	// The proxy is at a loopback address, which the tests connect to, and
	// answers any request as a registry that accepts the credentials.
	proxy, rec := serve(t, true, func(http.ResponseWriter, *http.Request) {})
	// net/http reads the environment's proxy once in a process, so the test
	// runs again, alone, in a process whose environment names the proxy.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTestNoProxy$", "-test.count=1", "-test.v", "-test.timeout=1m") //nolint:gosec // G204: the test's own binary.
	cmd.Env = append(os.Environ(), proxied+"=1",
		"HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "https_proxy="+proxy.URL,
		"NO_PROXY=", "no_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestTestNoProxy ") {
		t.Errorf("the test with a proxy in the environment = %v, want it to pass:\n%s", err, out)
	}
	if got := rec.all(); len(got) != 0 {
		t.Errorf("the proxy received %+v, want nothing", got)
	}
}

func TestBearer(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		// want is nil for no Bearer challenge.
		want map[string]string
	}{
		// Docker Hub's, whose scope has a comma.
		{[]string{`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",` +
			`scope="repository:library/alpine:pull,push"`},
			map[string]string{
				"realm": "https://auth.docker.io/token", "service": "registry.docker.io",
				"scope": "repository:library/alpine:pull,push",
			}},
		// Schemes and the names of parameters are in any case, with
		// whitespace around =.
		{[]string{"BEARER Realm = \"r\" ,\tSERVICE=s"}, map[string]string{"realm": "r", "service": "s"}},
		// The first Bearer challenge, of a header or of several.
		{[]string{`Basic realm="basic", Bearer realm="first", Bearer realm="second"`}, map[string]string{"realm": "first"}},
		{[]string{`Basic realm="basic"`, `Bearer realm="first"`, `Bearer realm="second"`}, map[string]string{"realm": "first"}},
		// A token68, padded or not, isn't parameters.
		{[]string{`Negotiate abc+/9==, Bearer realm="r"`}, map[string]string{"realm": "r"}},
		{[]string{`Negotiate abc, Bearer realm="r"`}, map[string]string{"realm": "r"}},
		{[]string{`Bearer realm="r", Negotiate abc==`}, map[string]string{"realm": "r"}},
		// Quoted strings' escapes.
		{[]string{`Bearer realm="a\"b\\c", service=""`}, map[string]string{"realm": `a"b\c`, "service": ""}},
		// The characters of tokens.
		{[]string{"Bearer x=!#$%&'*+-.^_`|~azAZ09"}, map[string]string{"x": "!#$%&'*+-.^_`|~azAZ09"}},
		// A challenge without parameters has none, and parameters that stop
		// being parsable leave the ones before.
		{[]string{`Bearer`}, map[string]string{}},
		{[]string{`Bearer realm="r", scope="unterminated`}, map[string]string{"realm": "r"}},
		{[]string{`Bearer realm="r", scope="escaped end\`}, map[string]string{"realm": "r"}},
		{[]string{`Bearer realm="r", scope=, service="s"`}, map[string]string{"realm": "r"}},
		{[]string{`Bearer realm=r:x, service="s"`}, map[string]string{"realm": "r"}},
		// No Bearer challenge.
		{nil, nil},
		{[]string{""}, nil},
		{[]string{", ,"}, nil},
		{[]string{`Basic realm="Registry Realm"`}, nil},
		{[]string{`Basic realm="Bearer"`}, nil},
		{[]string{`Bearerx realm="r"`}, nil},
		{[]string{`"Bearer" realm="r"`}, nil},
		{[]string{`realm="r", Bearer realm="b"`}, nil},
	} {
		got, ok := registries.Bearer(tc.headers)
		if ok != (tc.want != nil) || !mapsEqual(got, tc.want) {
			t.Errorf("Bearer(%q) = %q, %t, want %q", tc.headers, got, ok, tc.want)
		}
	}
}

// mapsEqual reports whether a and b have the same keys and values, nil and
// empty maps alike.
func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestBasicAuth(t *testing.T) {
	pw := []byte("p\x00ss:wörd\xff")
	orig := bytes.Clone(pw)
	want := "Basic " + base64.StdEncoding.EncodeToString(append([]byte("lab:"), orig...))
	if got := registries.BasicAuth("lab", pw); got != want {
		t.Errorf("BasicAuth = %q, want %q", got, want)
	}
	if !bytes.Equal(pw, orig) {
		t.Errorf("BasicAuth changed the password to %q", pw)
	}
}

// A request that fails is a Result that says why, from what the error is,
// never from its text.
func TestFailure(t *testing.T) {
	const registry = "the registry at registry.example"
	request := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://registry.example/v2/", Err: err}
	}
	dial := func(err error) error {
		return request(&net.OpError{Op: "dial", Net: "tcp", Err: err})
	}
	read := func(err error) error {
		return request(&net.OpError{Op: "read", Net: "tcp", Err: err})
	}
	notFound := &net.DNSError{Err: "no such host", Name: "registry.example", IsNotFound: true}
	dnsTimeout := &net.DNSError{Err: "i/o timeout", Name: "registry.example", IsTimeout: true}
	for _, tc := range []struct {
		what string
		err  error
		// late is whether the test's deadline has passed.
		late          bool
		code, message string
	}{
		{"a name that doesn't resolve", dial(notFound), false, registries.CodeUnreachable,
			"the host of " + registry + " doesn't resolve"},
		{"a DNS lookup that timed out", dial(dnsTimeout), false, registries.CodeTimeout,
			"the DNS lookup of the host of " + registry + " timed out"},
		{"a DNS lookup that timed out at the deadline", dial(dnsTimeout), true, registries.CodeTimeout,
			"the DNS lookup of the host of " + registry + " timed out"},
		{"a refused connection", dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), false,
			registries.CodeUnreachable, registry + " refused the connection: nothing listens on the port"},
		{"an unreachable host", dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), false,
			registries.CodeUnreachable, "the master can't connect to " + registry},
		{"a connection that timed out", dial(os.ErrDeadlineExceeded), false, registries.CodeTimeout,
			"the test didn't finish within 10s: " + registry + " didn't answer in time"},
		{"a read that timed out", read(os.ErrDeadlineExceeded), false, registries.CodeTimeout,
			"the test didn't finish within 10s: " + registry + " didn't answer in time"},
		{"a reset connection", read(os.NewSyscallError("read", syscall.ECONNRESET)), false,
			registries.CodeUnexpectedResponse, registry + " closed the connection, or didn't answer with HTTP"},
		{"a malformed answer", request(errors.New(`net/http: malformed HTTP response "SSH-2.0-OpenSSH_9.6"`)), false,
			registries.CodeUnexpectedResponse, registry + " closed the connection, or didn't answer with HTTP"},
		{"an error at the deadline", request(io.ErrUnexpectedEOF), true, registries.CodeTimeout,
			"the test didn't finish within 10s: " + registry + " didn't answer in time"},
	} {
		checkResult(t, tc.what, registries.Failure(tc.err, tc.late), registries.Result{Code: tc.code, Message: tc.message})
	}
}
