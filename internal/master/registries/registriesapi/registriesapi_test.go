package registriesapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/registries/registriesapi"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// clock is the API's clock, which moves only when the test moves it: the
// rate limits count requests against it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// server is the API with the operations of the registries, authenticated
// with sessions, and the world of its services. It keeps the bodies of its
// responses, none of which may hold a password that the test sent: it
// checks them when the test ends.
type server struct {
	t        *testing.T
	a        *api.API
	w        *testworld.World
	sessions *auth.Service
	clock    *clock
	// bodies are the bodies of the responses.
	bodies [][]byte
	// secrets are the passwords that the test sent, which no response may
	// hold.
	secrets []string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	c := &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a := api.New(api.Config{
		Authenticators: map[string]api.Authenticator{string(token.Session): sessions},
		Now:            c.Now,
	}, log)
	registriesapi.RegisterRegistries(a, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	s := &server{t: t, a: a, w: w, sessions: sessions, clock: c}
	t.Cleanup(s.checkBodies)
	return s
}

// signIn returns the token of a new session of the user.
func (s *server) signIn(u users.User) string {
	s.t.Helper()
	var tok string
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return tok
}

// raw is a request body that send sends as it is, rather than as JSON.
type raw string

// send serves a request with the bearer token, unless it's "", and the
// body, unless it's nil: a raw body as it is, and any other as JSON.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var b []byte
	switch body := body.(type) {
	case nil:
	case raw:
		b = []byte(body)
	default:
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(b))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	s.bodies = append(s.bodies, rec.Body.Bytes())
	return rec
}

// secret returns p, a password that the test sends, which no response may
// hold. It's text that JSON doesn't escape, so that a response would hold
// it as it is.
func (s *server) secret(p string) string {
	s.secrets = append(s.secrets, p)
	return p
}

// checkBodies fails the test if a response held a password that the test
// sent.
func (s *server) checkBodies() {
	for _, b := range s.bodies {
		for _, p := range s.secrets {
			if bytes.Contains(b, []byte(p)) {
				s.t.Errorf("the response %s holds the password %q", b, p)
			}
		}
	}
}

// create creates a registry in the project, with the token and the body,
// and returns it.
func (s *server) create(tok, projectID string, body map[string]any) registriesapi.Registry {
	s.t.Helper()
	var r registriesapi.Registry
	decode(s.t, fmt.Sprintf("creating %v", body["name"]), s.send(http.MethodPost,
		at(registriesapi.RegistriesPath, projectID, ""), tok, body), http.StatusCreated, &r)
	return r
}

// get returns the registry with the ID of the project, with the token.
func (s *server) get(tok, projectID, id string) registriesapi.Registry {
	s.t.Helper()
	var r registriesapi.Registry
	decode(s.t, "getting "+id, s.send(http.MethodGet, at(registriesapi.RegistryPath, projectID, id), tok, nil),
		http.StatusOK, &r)
	return r
}

// page is a page of GET /api/v1/projects/{project_id}/registries.
type page struct {
	Items      []registriesapi.Registry `json:"items"`
	NextCursor *string                  `json:"next_cursor"`
}

// list returns a page of the registries of the project, with the token and
// the query, such as "?limit=1", or "" for none.
func (s *server) list(tok, projectID, query string) page {
	s.t.Helper()
	var p page
	decode(s.t, "listing the registries"+query, s.send(http.MethodGet,
		at(registriesapi.RegistriesPath, projectID, "")+query, tok, nil), http.StatusOK, &p)
	return p
}

// at returns the path of an operation, with the path template, of the
// project and the registry, whose ID is "" for the operations without one.
func at(template, projectID, registryID string) string {
	return strings.NewReplacer("{project_id}", projectID, "{registry_id}", registryID).Replace(template)
}

// registry is the body of a request that creates a registry, or tests
// credentials without a name.
func registry(name, url, username, password string) map[string]any {
	body := map[string]any{"url": url, "username": username, "password": password}
	if name != "" {
		body["name"] = name
	}
	return body
}

// refused is the result of a test of the registry at hostport, which tests
// don't connect to.
func refused(hostport string, insecure bool) registriesapi.RegistryTestResult {
	return registriesapi.RegistryTestResult{
		Code: registries.CodeAddressNotAllowed,
		Message: "the registry at " + hostport + " is at an address that tests don't connect to: a loopback, " +
			"link-local, multicast or unspecified address, one of 0.0.0.0/8, or a cloud's metadata service",
		Insecure: insecure,
	}
}

// The fields of the objects of the responses.
var (
	registryFields = []string{
		"created_at", "created_by", "description", "has_password", "host", "id", "insecure", "name", "updated_at",
		"updated_by", "url", "username",
	}
	resultFields = []string{"code", "insecure", "message", "ok"}
)

// passwordRequired is the error of a change of a registry's host, or of its
// scheme to http://, without a password.
const passwordRequired = "body.password: is required when the URL's host, or its scheme to http://, changes"

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
}

// checkFields fails the test unless the JSON object in the body of the
// response has the fields, sorted.
func checkFields(t *testing.T, what string, rec *httptest.ResponseRecorder, want []string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
	if got := slices.Sorted(maps.Keys(obj)); !slices.Equal(got, want) {
		t.Errorf("%s: the body has the fields %q, want %q", what, got, want)
	}
}

// checkResult fails the test unless the response is a 200 with the result
// of a test, with all of its fields.
func checkResult(t *testing.T, what string, rec *httptest.ResponseRecorder, want registriesapi.RegistryTestResult) {
	t.Helper()
	var got registriesapi.RegistryTestResult
	decode(t, what, rec, http.StatusOK, &got)
	checkFields(t, what, rec, resultFields)
	if got != want {
		t.Errorf("%s = %s, want %+v", what, rec.Body, want)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, with the errors, each "location: message", when any
// are given.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	if len(errs) == 0 {
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location+": "+e.Message)
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are %q, want %q", what, got, errs)
	}
}

// The acceptance criteria of RES-03 that the API shows: the registries'
// fields, their URLs and hosts, the uniqueness of their names and hosts,
// and their passwords, which no response holds.
func TestRegistries(t *testing.T) {
	s := newServer(t)
	owner, maintainer, viewer := s.w.User(t), s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asMaintainer, asViewer := s.signIn(owner), s.signIn(maintainer), s.signIn(viewer)
	registriesPath := at(registriesapi.RegistriesPath, p, "")

	// A registry shows its URL as the master stores it, https:// unless
	// http:// is given, its host, and that it has a password, which it
	// never shows.
	rec := s.send(http.MethodPost, registriesPath, asOwner, map[string]any{
		"name": " GitHub ", "description": "Pulls the **app**'s images.", "url": " GHCR.io/example-org/ ",
		"username": "deploy-bot", "password": s.secret("correct horse battery staple, GitHub"),
	})
	checkFields(t, "creating GitHub", rec, registryFields)
	var github registriesapi.Registry
	decode(t, "creating GitHub", rec, http.StatusCreated, &github)
	if !ids.Valid(github.ID) || github.Name != "GitHub" || github.Description != "Pulls the **app**'s images." ||
		github.URL != "https://ghcr.io/example-org" || github.Host != "ghcr.io" || github.Username != "deploy-bot" ||
		!github.HasPassword || github.Insecure || github.CreatedBy != owner.ID || github.UpdatedBy != owner.ID ||
		github.CreatedAt.IsZero() || !github.UpdatedAt.Equal(github.CreatedAt) {
		t.Errorf("GitHub is %+v", github)
	}
	lab := s.create(asOwner, p, registry("lab", "HTTP://Registry:5000", "lab", s.secret("correct horse battery staple, lab")))
	if lab.URL != "http://registry:5000" || lab.Host != "registry:5000" || !lab.Insecure || !lab.HasPassword ||
		lab.Description != "" {
		t.Errorf("lab is %+v", lab)
	}

	// docker.io, index.docker.io and registry-1.docker.io are all Docker
	// Hub, for which a project has one registry, as for any host.
	hub := s.create(asOwner, p, registry("Docker Hub", "docker.io", "octocat",
		s.secret("correct horse battery staple, Docker Hub")))
	if hub.URL != "https://docker.io" || hub.Host != registries.DockerHub || hub.Insecure {
		t.Errorf("Docker Hub is %+v", hub)
	}
	for _, url := range []string{"index.docker.io", "https://registry-1.docker.io/library", "ghcr.io/other"} {
		checkProblem(t, "creating a registry at "+url, s.send(http.MethodPost, registriesPath, asOwner,
			registry("Elsewhere", url, "octocat", s.secret("correct horse battery staple, elsewhere"))),
			http.StatusConflict, "registry_host_taken", "body.url: has a host that another registry of the project has")
	}
	checkProblem(t, "creating a second GitHub", s.send(http.MethodPost, registriesPath, asOwner,
		registry("GitHub\t", "gitlab.com", "deploy-bot", s.secret("correct horse battery staple, GitLab"))),
		http.StatusConflict, "registry_name_taken", "body.name: is taken")

	// A viewer sees the registries, in the order of their IDs, a page at a
	// time, and each registry; they can't create one.
	all := s.list(asViewer, p, "")
	if want := []registriesapi.Registry{github, lab, hub}; !slices.Equal(all.Items, want) || all.NextCursor != nil {
		t.Errorf("the registries are %+v, next %v; want %+v", all.Items, all.NextCursor, want)
	}
	first := s.list(asViewer, p, "?limit=2")
	if first.NextCursor == nil {
		t.Fatalf("the first page %+v has no next cursor", first)
	}
	second := s.list(asViewer, p, "?limit=2&cursor="+*first.NextCursor)
	if got := append(first.Items, second.Items...); !slices.Equal(got, all.Items) || second.NextCursor != nil {
		t.Errorf("the pages hold %+v, then the next cursor %v", got, second.NextCursor)
	}
	for _, r := range all.Items {
		if got := s.get(asViewer, p, r.ID); got != r {
			t.Errorf("the viewer got %+v, want %+v", got, r)
		}
	}
	checkProblem(t, "the viewer creating a registry", s.send(http.MethodPost, registriesPath, asViewer,
		registry("mine", "quay.io", "viewer", s.secret("correct horse battery staple, viewer"))),
		http.StatusForbidden, "permission_denied", "permission: registries.create")

	// A registry's name, description and username change without its
	// password, as does its URL's path, and its scheme to https://. The
	// registry shows who changed it last, besides who created it.
	var updated registriesapi.Registry
	decode(t, "renaming GitHub", s.send(http.MethodPatch, at(registriesapi.RegistryPath, p, github.ID), asMaintainer,
		map[string]any{"name": "GHCR", "description": "", "username": "release-bot", "url": "ghcr.io/release"}),
		http.StatusOK, &updated)
	want := github
	want.Name, want.Description, want.Username, want.URL = "GHCR", "", "release-bot", "https://ghcr.io/release"
	want.UpdatedAt, want.UpdatedBy = updated.UpdatedAt, maintainer.ID
	if updated != want || updated.UpdatedAt.Before(github.UpdatedAt) {
		t.Errorf("the renamed GitHub is %+v, want %+v", updated, want)
	}
	decode(t, "making lab https://", s.send(http.MethodPatch, at(registriesapi.RegistryPath, p, lab.ID), asOwner,
		map[string]any{"url": "registry:5000"}), http.StatusOK, &updated)
	if updated.URL != "https://registry:5000" || updated.Insecure {
		t.Errorf("lab over https:// is %+v", updated)
	}

	// A change of the URL's host, or of its scheme to http://, needs the
	// password too, so that the stored one goes only where, and how, it
	// was given for.
	for _, r := range []struct {
		what, id, url string
	}{
		{"moving GHCR to another host", github.ID, "registry.gitlab.com"},
		{"moving GHCR to another port", github.ID, "ghcr.io:8443/release"},
		{"making lab http://", lab.ID, "http://registry:5000"},
	} {
		checkProblem(t, r.what+" without the password", s.send(http.MethodPatch,
			at(registriesapi.RegistryPath, p, r.id), asOwner, map[string]any{"url": r.url}),
			http.StatusUnprocessableEntity, "validation_failed", passwordRequired)
	}
	if got := s.get(asOwner, p, lab.ID); got != updated {
		t.Errorf("lab is %+v after the refused change, want %+v", got, updated)
	}
	decode(t, "making lab http:// with the password", s.send(http.MethodPatch, at(registriesapi.RegistryPath, p, lab.ID),
		asOwner, map[string]any{"url": "http://registry:5000", "password": s.secret("correct horse battery staple, lab 2")}),
		http.StatusOK, &updated)
	if updated.URL != "http://registry:5000" || !updated.Insecure || !updated.HasPassword {
		t.Errorf("lab over http:// is %+v", updated)
	}

	// A deleted registry is gone, and its host is free.
	rec = s.send(http.MethodDelete, at(registriesapi.RegistryPath, p, hub.ID), asOwner, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("deleting Docker Hub = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "getting Docker Hub once deleted", s.send(http.MethodGet,
		at(registriesapi.RegistryPath, p, hub.ID), asOwner, nil), http.StatusNotFound, "registry_not_found")
	checkProblem(t, "deleting Docker Hub again", s.send(http.MethodDelete, at(registriesapi.RegistryPath, p, hub.ID),
		asOwner, nil), http.StatusNotFound, "registry_not_found")
	index := s.create(asOwner, p, registry("Docker Hub", "index.docker.io", "octocat",
		s.secret("correct horse battery staple, Docker Hub 2")))
	if index.Host != registries.DockerHub {
		t.Errorf("the registry at index.docker.io is %+v", index)
	}
}

// A test of credentials, saved or not, is a 200 that says how it went,
// even when it failed. Tests connect to no loopback address, whatever the
// URL's host, so a registry that listens on one gets no request.
func TestTests(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asViewer := s.signIn(owner), s.signIn(viewer)
	var requests atomic.Int64
	reg := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(reg.Close)
	hostport := strings.TrimPrefix(reg.URL, "http://")
	_, port, _ := strings.Cut(hostport, ":")
	testPath := at(registriesapi.TestPath, p, "")
	labPassword := s.secret("correct horse battery staple, lab")

	checkResult(t, "testing credentials at "+reg.URL, s.send(http.MethodPost, testPath, asOwner,
		registry("", reg.URL, "lab", labPassword)), refused(hostport, true))
	checkResult(t, "testing credentials at localhost", s.send(http.MethodPost, testPath, asOwner,
		registry("", "localhost:"+port, "lab", labPassword)), refused("localhost:"+port, false))
	if got := s.list(asOwner, p, ""); len(got.Items) != 0 {
		t.Errorf("the tests saved %+v", got.Items)
	}

	// A saved registry is tested with its saved credentials, by anyone who
	// sees it; only those who can create registries test other credentials.
	lab := s.create(asOwner, p, registry("lab", reg.URL, "lab", labPassword))
	for _, tok := range []string{asOwner, asViewer} {
		checkResult(t, "testing lab", s.send(http.MethodPost, at(registriesapi.TestRegistryPath, p, lab.ID), tok, nil),
			refused(hostport, true))
	}
	checkProblem(t, "the viewer testing credentials", s.send(http.MethodPost, testPath, asViewer,
		registry("", reg.URL, "lab", labPassword)), http.StatusForbidden, "permission_denied",
		"permission: registries.create")
	if n := requests.Load(); n != 0 {
		t.Errorf("the registry on a loopback address got %d requests", n)
	}
}

// A registry's view has each of its fields, its times in UTC, and never its
// password, which it always has. Over HTTP, an update's time could be its
// creation's, to the millisecond that the database keeps.
func TestRegistryOf(t *testing.T) {
	cet := time.FixedZone("CET", 60*60)
	r := registries.Registry{
		ID: ids.New(), ProjectID: ids.New(), Name: "lab", Description: "The lab's.",
		URL: "http://registry:5000/lab", Host: "registry:5000", Username: "deploy-bot",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, cet), CreatedBy: ids.New(),
		UpdatedAt: time.Date(2026, 2, 3, 4, 5, 6, 7_000_000, cet), UpdatedBy: ids.New(),
	}
	want := registriesapi.Registry{
		ID: r.ID, Name: "lab", Description: "The lab's.", URL: "http://registry:5000/lab", Host: "registry:5000",
		Username: "deploy-bot", HasPassword: true, Insecure: true,
		CreatedAt: time.Date(2026, 1, 2, 2, 4, 5, 6_000_000, time.UTC), CreatedBy: r.CreatedBy,
		UpdatedAt: time.Date(2026, 2, 3, 3, 5, 6, 7_000_000, time.UTC), UpdatedBy: r.UpdatedBy,
	}
	if got := registriesapi.RegistryOf(r); got != want {
		t.Errorf("RegistryOf(%+v) = %+v, want %+v", r, got, want)
	}
}

// A result is ok when its code is. No test over HTTP here is: the tests'
// registries listen on loopback addresses, which tests don't connect to.
func TestRegistryTestResultOf(t *testing.T) {
	const accepted, denied = "the registry at registry:5000 accepted the credentials",
		"the registry at ghcr.io refused the credentials"
	for _, tc := range []struct {
		in   registries.Result
		want registriesapi.RegistryTestResult
	}{
		{
			registries.Result{Code: registries.CodeOK, Message: accepted, Insecure: true},
			registriesapi.RegistryTestResult{OK: true, Code: "ok", Message: accepted, Insecure: true},
		},
		{
			registries.Result{Code: registries.CodeAuthFailed, Message: denied},
			registriesapi.RegistryTestResult{OK: false, Code: "auth_failed", Message: denied},
		},
	} {
		if got := registriesapi.RegistryTestResultOf(tc.in); got != tc.want {
			t.Errorf("RegistryTestResultOf(%+v) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

// Each user can test credentials 10 times a minute, saved or not,
// together, whatever the tests' outcomes. A test over the limit is a 429
// that says when to try again. Each user has their own count, which
// refills over time.
func TestRateLimits(t *testing.T) {
	s := newServer(t)
	owner, maintainer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	asOwner, asMaintainer := s.signIn(owner), s.signIn(maintainer)
	credentials := registry("", "http://127.0.0.1:5000", "lab", s.secret("correct horse battery staple, lab"))
	lab := s.create(asOwner, p, registry("lab", "http://127.0.0.1:5000", "lab",
		s.secret("correct horse battery staple, lab")))
	tests := []struct {
		name, path string
		body       any
	}{
		{"test of credentials", at(registriesapi.TestPath, p, ""), credentials},
		{"test of lab", at(registriesapi.TestRegistryPath, p, lab.ID), nil},
	}

	if registriesapi.TestRateLimit != (ratelimit.Limit{Count: 10, Per: time.Minute}) {
		t.Errorf("the limit of the tests is %v, want 10 a minute", registriesapi.TestRateLimit)
	}
	for i := range registriesapi.TestRateLimit.Count {
		op := tests[i%len(tests)]
		checkResult(t, fmt.Sprintf("the owner's %s, test %d", op.name, i+1), s.send(http.MethodPost, op.path, asOwner,
			op.body), refused("127.0.0.1:5000", true))
	}
	for _, op := range tests {
		rec := s.send(http.MethodPost, op.path, asOwner, op.body)
		checkProblem(t, "the owner's "+op.name+" over the limit", rec, http.StatusTooManyRequests, "rate_limited")
		if got := rec.Header().Get("Retry-After"); got != "6" {
			t.Errorf("the owner's %s over the limit has the Retry-After %q, want 6", op.name, got)
		}
	}
	for _, op := range tests {
		checkResult(t, "the maintainer's "+op.name, s.send(http.MethodPost, op.path, asMaintainer, op.body),
			refused("127.0.0.1:5000", true))
	}

	// 6 s later, the owner can test once more, either way.
	s.clock.now = s.clock.now.Add(6 * time.Second)
	checkResult(t, "the owner's test of lab 6 s later", s.send(http.MethodPost, tests[1].path, asOwner, nil),
		refused("127.0.0.1:5000", true))
	checkProblem(t, "the owner's test of credentials 6 s later", s.send(http.MethodPost, tests[0].path, asOwner,
		tests[0].body), http.StatusTooManyRequests, "rate_limited")
}

// The registry endpoints of a project answer 404 about a registry of
// another project, which they leave as it is, and those of a project that
// the caller doesn't see answer 404 about it.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	mine, alsoMine, theirs := s.w.Project(t, owner), s.w.Project(t, owner), s.w.Project(t, other)
	asOwner, asOther := s.signIn(owner), s.signIn(other)
	password := s.secret("correct horse battery staple, lab")
	lab := s.create(asOwner, alsoMine, registry("lab", "http://registry:5000", "lab", password))

	for _, r := range []struct {
		what, method, template string
		body                   any
	}{
		{"getting", http.MethodGet, registriesapi.RegistryPath, nil},
		{"renaming", http.MethodPatch, registriesapi.RegistryPath, map[string]any{"name": "renamed"}},
		{"deleting", http.MethodDelete, registriesapi.RegistryPath, nil},
		{"testing", http.MethodPost, registriesapi.TestRegistryPath, nil},
	} {
		checkProblem(t, r.what+" the registry of another project", s.send(r.method, at(r.template, mine, lab.ID),
			asOwner, r.body), http.StatusNotFound, "registry_not_found")
		checkProblem(t, r.what+" a registry of a project that the user doesn't see", s.send(r.method,
			at(r.template, alsoMine, lab.ID), asOther, r.body), http.StatusNotFound, "project_not_found")
	}
	for _, r := range []struct {
		what, method, template string
		body                   any
	}{
		{"listing the registries", http.MethodGet, registriesapi.RegistriesPath, nil},
		{"creating a registry", http.MethodPost, registriesapi.RegistriesPath,
			registry("lab", "http://registry:5000", "lab", password)},
		{"testing credentials", http.MethodPost, registriesapi.TestPath,
			registry("", "http://registry:5000", "lab", password)},
	} {
		checkProblem(t, r.what+" of a project that the user doesn't see", s.send(r.method, at(r.template, theirs, ""),
			asOwner, r.body), http.StatusNotFound, "project_not_found")
	}

	if got := s.get(asOwner, alsoMine, lab.ID); got != lab {
		t.Errorf("the registry is %+v, want %+v", got, lab)
	}
}

// The problems of the operations: their statuses, codes and errors. Each
// request's fields are checked all at once.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	labPassword := s.secret("correct horse battery staple, lab")
	lab := s.create(asOwner, p, registry("lab", "http://registry:5000", "lab", labPassword))
	registriesPath, testPath := at(registriesapi.RegistriesPath, p, ""), at(registriesapi.TestPath, p, "")
	labPath, unknown := at(registriesapi.RegistryPath, p, lab.ID), at(registriesapi.RegistryPath, p, ids.New())
	// The passwords that are too long: by a byte, in fewer characters.
	tooLong := s.secret(strings.Repeat("é", registries.MaxPasswordBytes/2) + "!")
	longURL := "ghcr.io/" + strings.Repeat("a", registries.MaxURLLength-len("ghcr.io/")+1)

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the registries anonymously", http.MethodGet, registriesPath, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"listing the registries with a cursor that the API didn't make", http.MethodGet, registriesPath + "?cursor=%21",
			asOwner, nil, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"creating a registry with every field invalid", http.MethodPost, registriesPath, asOwner, map[string]any{
			"name": " ", "description": "a\x00b", "url": "https://deploy@ghcr.io", "username": "deploy:bot", "password": "",
		}, http.StatusUnprocessableEntity, "validation_failed", []string{
			"body.name: is empty",
			"body.description: has a control character other than a tab or a line break",
			"body.url: has user info: give the username and the password apart",
			"body.username: has a colon, which basic authentication can't send in a username",
			"body.password: is empty",
		}},
		{"creating a registry with a URL and a password that are too long", http.MethodPost, registriesPath, asOwner,
			registry("ghcr", longURL, "deploy", tooLong), http.StatusUnprocessableEntity, "validation_failed", []string{
				fmt.Sprintf("body.url: is longer than %d bytes", registries.MaxURLLength),
				fmt.Sprintf("body.password: is longer than %d bytes", registries.MaxPasswordBytes),
			}},
		{"creating a registry with a username that's too long", http.MethodPost, registriesPath, asOwner,
			registry("ghcr", "ghcr.io", strings.Repeat("u", registries.MaxUsernameLength+1), labPassword),
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{fmt.Sprintf("body.username: is longer than %d characters", registries.MaxUsernameLength)}},
		{"creating a registry at an ftp:// URL", http.MethodPost, registriesPath, asOwner,
			registry("ghcr", "ftp://ghcr.io", " deploy", labPassword), http.StatusUnprocessableEntity,
			"validation_failed", []string{
				"body.url: has a scheme other than https:// and http://",
				"body.username: starts or ends with whitespace",
			}},
		{"creating a registry without a password", http.MethodPost, registriesPath, asOwner,
			map[string]any{"name": "ghcr", "url": "ghcr.io", "username": "deploy"},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: expected required property password to be present"}},
		{"creating a registry with a password that isn't a string", http.MethodPost, registriesPath, asOwner,
			map[string]any{"name": "ghcr", "url": "ghcr.io", "username": "deploy", "password": 42},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.password: expected string"}},
		{"creating a registry with a password that isn't UTF-8", http.MethodPost, registriesPath, asOwner,
			raw(`{"name":"ghcr","url":"ghcr.io","username":"deploy","password":"correct horse` + "\xff" + `"}`),
			http.StatusUnprocessableEntity, "validation_failed", []string{"body: holds a secret that isn't valid UTF-8"}},
		{"creating a registry without a body", http.MethodPost, registriesPath, asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"testing credentials with every field invalid", http.MethodPost, testPath, asOwner,
			registry("", "ghcr.io?tag=latest", "", ""), http.StatusUnprocessableEntity, "validation_failed", []string{
				"body.url: has a query",
				"body.username: is empty",
				"body.password: is empty",
			}},
		{"testing credentials without a password", http.MethodPost, testPath, asOwner,
			map[string]any{"url": "ghcr.io", "username": "deploy"}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: expected required property password to be present"}},
		{"updating a registry with every field invalid", http.MethodPatch, labPath, asOwner, map[string]any{
			"name": "", "url": "registry:5000#v2", "username": "lab\tci", "password": "",
		}, http.StatusUnprocessableEntity, "validation_failed", []string{
			"body.name: is empty",
			"body.url: has a fragment",
			"body.username: has a control character",
			"body.password: is empty",
		}},
		{"moving a registry to another host without the password", http.MethodPatch, labPath, asOwner,
			map[string]any{"url": "http://registry:5001"}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{passwordRequired}},
		{"getting a registry that doesn't exist", http.MethodGet, unknown, asOwner, nil,
			http.StatusNotFound, "registry_not_found", nil},
		{"renaming a registry that doesn't exist", http.MethodPatch, unknown, asOwner, map[string]any{"name": "renamed"},
			http.StatusNotFound, "registry_not_found", nil},
		{"deleting a registry that doesn't exist", http.MethodDelete, unknown, asOwner, nil,
			http.StatusNotFound, "registry_not_found", nil},
		{"testing a registry that doesn't exist", http.MethodPost, unknown + "/test", asOwner, nil,
			http.StatusNotFound, "registry_not_found", nil},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}

	// The refused requests changed nothing.
	if got := s.list(asOwner, p, ""); !slices.Equal(got.Items, []registriesapi.Registry{lab}) {
		t.Errorf("the registries are %+v, want lab alone", got.Items)
	}
}

// The OpenAPI document gives the limits of the fields and of the tests,
// and the codes of the tests' results.
func TestOpenAPI(t *testing.T) {
	s := newServer(t)
	oapi := s.a.OpenAPI()
	schemas := oapi.Components.Schemas.Map()

	code := schemas["RegistryTestResult"].Properties["code"]
	if want := []any{
		registries.CodeOK, registries.CodeAuthFailed, registries.CodeUnreachable, registries.CodeTLSError,
		registries.CodeTimeout, registries.CodeAddressNotAllowed, registries.CodeUnexpectedResponse,
	}; !slices.Equal(code.Enum, want) {
		t.Errorf("the codes of the results are %q, want %q", code.Enum, want)
	}
	for _, want := range []string{
		fmt.Sprintf("within %d s", registries.TestTimeout/time.Second),
		fmt.Sprintf("more than %d times", registries.MaxRedirects),
	} {
		if !strings.Contains(code.Description, want) {
			t.Errorf("the description of the codes doesn't say %q", want)
		}
	}

	for _, name := range []string{"CreateRegistryRequest", "TestRegistryCredentialsRequest"} {
		schema := schemas[name]
		for field, want := range map[string]string{
			"url":      fmt.Sprintf("of up to %d bytes", registries.MaxURLLength),
			"username": fmt.Sprintf("1 to %d characters", registries.MaxUsernameLength),
			"password": fmt.Sprintf("1 to %d bytes", registries.MaxPasswordBytes),
		} {
			if !strings.Contains(schema.Properties[field].Description, want) {
				t.Errorf("the description of %s's %s doesn't say %q", name, field, want)
			}
		}
		if !slices.Contains(schema.Required, "password") {
			t.Errorf("%s doesn't require a password", name)
		}
	}
	if slices.Contains(schemas["UpdateRegistryRequest"].Required, "password") {
		t.Error("UpdateRegistryRequest requires a password")
	}

	for _, op := range []struct {
		name string
		op   *huma.Operation
	}{
		{"test-registry-credentials", oapi.Paths[registriesapi.TestPath].Post},
		{"test-registry", oapi.Paths[registriesapi.TestRegistryPath].Post},
	} {
		for _, want := range []string{
			fmt.Sprintf("takes up to %d s", registries.TestTimeout/time.Second),
			fmt.Sprintf("up to %d redirects", registries.MaxRedirects),
			fmt.Sprintf("%d times a minute", registriesapi.TestRateLimit.Count),
		} {
			if !strings.Contains(op.op.Description, want) {
				t.Errorf("the description of %s doesn't say %q", op.name, want)
			}
		}
		if op.op.Responses["429"] == nil {
			t.Errorf("%s has no 429", op.name)
		}
	}
}
