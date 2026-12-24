package registries_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// testCAs is a pool of the CA of httptest's TLS servers, which all have the
// same certificate.
var testCAs = sync.OnceValue(func() *x509.CertPool {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return pool
})

// newService returns a Service of the registries of a new world, the world,
// and the Service's clock. Its tests connect to loopback addresses too,
// where the tests' servers listen, and trust httptest's TLS servers.
func newService(t *testing.T) (*registries.Service, *testworld.World, *clock) {
	t.Helper()
	w := testworld.New(t)
	s := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	registries.SetNow(s, c.Now)
	registries.AllowLoopback(s, testCAs(), 5*time.Second)
	return s, w, c
}

// create creates a registry called name, at the URL, in the project, as the
// user, with the username lab and the password "password of <name>".
func create(t *testing.T, s *registries.Service, u users.User, projectID, name, url string) registries.Registry {
	t.Helper()
	r, err := s.Create(testworld.As(t.Context(), u), projectID, registries.NewRegistry{
		Name: name, URL: url, Username: "lab", Password: secret.New([]byte("password of " + name)),
	})
	if err != nil {
		t.Fatalf("creating the registry %s: %v", name, err)
	}
	return r
}

// password returns a new secret of s.
func password(s string) secret.Value {
	return secret.New([]byte(s))
}

// ptr returns a pointer to s.
func ptr(s string) *string {
	return &s
}

// checkCode fails the test unless err is the application error of the kind
// with the code.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
	}
}

// checkError fails the test unless err is the application error of the
// kind with the code and the details, each "location: message", or the
// location alone when the message doesn't matter.
func checkError(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	got := []string{}
	for i, d := range e.Details {
		if i < len(details) && details[i] == d.Location {
			got = append(got, d.Location)
		} else {
			got = append(got, d.Location+": "+d.Message)
		}
	}
	if details == nil {
		details = []string{}
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s: the details of %s are %q, want %q", what, code, got, details)
	}
}

// event is an audit event about a registry, as checkEvents wants it.
type event struct {
	action  audit.Action
	outcome audit.Outcome
	// actorID is the ID of the user who acted.
	actorID string
	// registryID is the ID of the registry, or "" for a test of one that
	// isn't saved.
	registryID string
	// details is the JSON of the event's details.
	details string
}

// done returns a successful event.
func done(action audit.Action, actorID, registryID, details string) event {
	return event{action, audit.Success, actorID, registryID, details}
}

// checkEvents fails the test unless the registry.* events of the project
// are the wanted ones, newest first.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "registry."}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Each event as a line: what, how it ended, by whom, in which project,
	// to what, and the details as canonical JSON.
	line := func(action audit.Action, outcome audit.Outcome, actor audit.Actor, projectID, targetType, targetID string, details []byte) string {
		var v any
		if err := json.Unmarshal(details, &v); err != nil {
			t.Fatalf("the details %s: %v", details, err)
		}
		canonical, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %s by %s:%s in %s on %s:%s %s",
			action, outcome, actor.Type, actor.ID, projectID, targetType, targetID, canonical)
	}
	got, wanted := []string{}, []string{}
	for _, e := range entries {
		got = append(got, line(e.Action, e.Outcome, audit.Actor{Type: e.Actor.Type, ID: e.Actor.ID},
			e.ProjectID, e.TargetType, e.TargetID, e.Details))
	}
	for _, e := range want {
		wanted = append(wanted, line(e.action, e.outcome, audit.Actor{Type: audit.ActorUser, ID: e.actorID},
			projectID, registries.TargetType, e.registryID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's registry.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// checkPasswords fails the test unless the passwords of the project's
// registries are the wanted ones, in the order of the registries' IDs.
func checkPasswords(t *testing.T, s *registries.Service, projectID string, want ...string) {
	t.Helper()
	passwords, err := s.ProjectPasswords(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, p := range passwords {
		got = append(got, string(p.Reveal()))
		p.Wipe()
	}
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the passwords of the project's registries are %q, want %q", got, want)
	}
}

// databaseFiles returns the bytes of the database's files.
func databaseFiles(t *testing.T, w *testworld.World) []byte {
	t.Helper()
	var raw []byte
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(w.DB.Path() + suffix) //nolint:gosec // G304: the test's own database.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		raw = append(raw, b...)
	}
	return raw
}

func TestCreate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)

	const description = "Pulls the **lab**'s images."
	r, err := s.Create(ctx, p, registries.NewRegistry{
		Name: " lab\t", Description: description, URL: " HTTP://Registry:5000/Lab/ ", Username: "lab",
		Password: password("correct horse"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := registries.Registry{
		ID: r.ID, ProjectID: p, Name: "lab", Description: description, URL: "http://registry:5000/Lab",
		Host: "registry:5000", Username: "lab",
		CreatedAt: c.now, CreatedBy: maintainer.ID, UpdatedAt: c.now, UpdatedBy: maintainer.ID,
	}
	if r != want || !ids.Valid(r.ID) || !r.Insecure() {
		t.Errorf("Create = %+v, insecure %t, want %+v, insecure", r, r.Insecure(), want)
	}
	if got, err := s.Get(ctx, p, r.ID); err != nil || got != want {
		t.Errorf("Get = %+v, %v, want %+v", got, err, want)
	}

	// An https:// registry isn't insecure. A password is any bytes, such
	// as the JSON key of a Google service account, up to 4 KiB.
	key := "{\n  \"type\": \"service_account\",\n  \"private_key\": \"-----BEGIN PRIVATE KEY-----\\n\"\n}\n\x00\xff" //nolint:gosec // G101: the shape of a key, without one.
	gar, err := s.Create(ctx, p, registries.NewRegistry{
		Name: "gar", URL: "europe-docker.pkg.dev/project/repository", Username: "_json_key", Password: password(key),
	})
	if err != nil || gar.Insecure() || gar.URL != "https://europe-docker.pkg.dev/project/repository" ||
		gar.Host != "europe-docker.pkg.dev" {
		t.Errorf("Create = %+v, %v, want an https:// registry", gar, err)
	}
	long := strings.Repeat("p", registries.MaxPasswordBytes)
	user := strings.Repeat("é", registries.MaxUsernameLength)
	longest, err := s.Create(ctx, p, registries.NewRegistry{
		Name: "longest", URL: "ghcr.io", Username: user, Password: password(long),
	})
	if err != nil || longest.Username != user {
		t.Errorf("Create with the longest username and password = %+v, %v", longest, err)
	}
	passwords := map[string]string{r.ID: "correct horse", gar.ID: key, longest.ID: long}
	var wantPasswords []string
	for _, id := range slices.Sorted(maps.Keys(passwords)) {
		wantPasswords = append(wantPasswords, passwords[id])
	}
	checkPasswords(t, s, p, wantPasswords...)
	checkEvents(t, w, p,
		done(audit.RegistryCreated, maintainer.ID, longest.ID, `{"host": "ghcr.io", "insecure": false}`),
		done(audit.RegistryCreated, maintainer.ID, gar.ID, `{"host": "europe-docker.pkg.dev", "insecure": false}`),
		done(audit.RegistryCreated, maintainer.ID, r.ID, `{"host": "registry:5000", "insecure": true}`),
	)
}

func TestCreateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, stranger := w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)
	valid := func() registries.NewRegistry {
		return registries.NewRegistry{Name: "new", URL: "quay.io", Username: "lab", Password: password("password")}
	}

	// Each field is checked, all at once.
	_, err := s.Create(ctx, p, registries.NewRegistry{
		Name: " ", Description: "a\x00b", URL: "ftp://quay.io", Username: "", Password: secret.New([]byte{}),
	})
	checkError(t, "every field invalid", err, apperr.Validation, "validation_failed",
		"body.name", "body.description", "body.url: has a scheme other than https:// and http://",
		"body.username: is empty", "body.password: is empty")
	for _, tc := range []struct {
		username, problem string
	}{
		{strings.Repeat("é", registries.MaxUsernameLength+1), "is longer than 256 characters"},
		{"lab\n", "has a control character"},
		{"\x7flab", "has a control character"},
		{"lab:admin", "has a colon, which basic authentication can't send in a username"},
		{" lab", "starts or ends with whitespace"},
		{"lab ", "starts or ends with whitespace"},
		{"lab\xff", "must be valid UTF-8"},
	} {
		nr := valid()
		nr.Username = tc.username
		_, err := s.Create(ctx, p, nr)
		checkError(t, fmt.Sprintf("the username %q", tc.username), err, apperr.Validation, "validation_failed",
			"body.username: "+tc.problem)
	}
	for _, pw := range []secret.Value{{}, password(strings.Repeat("p", registries.MaxPasswordBytes+1))} {
		nr := valid()
		nr.Password = pw
		_, err := s.Create(ctx, p, nr)
		problem := "is empty"
		if len(pw.Reveal()) > 0 {
			problem = "is longer than 4096 bytes"
		}
		checkError(t, "a password that "+problem, err, apperr.Validation, "validation_failed", "body.password: "+problem)
	}

	// A project has one registry of each name, and one of each host:
	// Docker Hub's hosts are one, and neither the scheme nor the path of
	// a URL counts.
	create(t, s, owner, p, "hub", "docker.io")
	create(t, s, owner, p, "ghcr", "https://ghcr.io/example-org")
	for _, tc := range []struct{ name, url, code, detail string }{
		{"hub", "quay.io", "registry_name_taken", "body.name: is taken"},
		{"index", "index.docker.io", "registry_host_taken", "body.url: has a host that another registry of the project has"},
		{"registry-1", "https://registry-1.docker.io/v2", "registry_host_taken", "body.url"},
		{"ghcr-http", "http://GHCR.io/other", "registry_host_taken", "body.url"},
	} {
		nr := valid()
		nr.Name, nr.URL = tc.name, tc.url
		_, err := s.Create(ctx, p, nr)
		checkError(t, "the registry "+tc.name, err, apperr.Conflict, tc.code, tc.detail)
	}
	// Another port is another host.
	create(t, s, owner, p, "hub-443", "docker.io:443")
	// Another project has its own names and hosts.
	create(t, s, owner, other, "hub", "index.docker.io")

	_, err = s.Create(testworld.As(t.Context(), viewer), p, valid())
	checkCode(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied)
	_, err = s.Create(testworld.As(t.Context(), stranger), p, valid())
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")
	list, err := s.List(ctx, p, "", 10)
	if err != nil || len(list) != 3 {
		t.Errorf("List = %+v, %v, want the 3 registries created", list, err)
	}
	events, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: p, ActionPrefix: "registry."}, "", 100)
	if err != nil || len(events) != 3 {
		t.Errorf("the project has %d registry.* events, %v, want 3", len(events), err)
	}
}

func TestUpdate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer, viewer := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	created := create(t, s, owner, p, "lab", "http://registry:5000")
	asMaintainer := testworld.As(t.Context(), maintainer)

	want := created
	wantPassword := "password of lab"
	events := []event{done(audit.RegistryCreated, owner.ID, created.ID, `{"host": "registry:5000", "insecure": true}`)}
	for _, step := range []struct {
		upd registries.Update
		// change changes want.
		change func(r *registries.Registry)
		// fields are the JSON of the fields that change, as the event gives
		// them, or "" when none do.
		fields string
	}{
		{registries.Update{Name: ptr(" lab-2 ")}, func(r *registries.Registry) { r.Name = "lab-2" }, `["name"]`},
		{registries.Update{Description: ptr("The lab's.")},
			func(r *registries.Registry) { r.Description = "The lab's." }, `["description"]`},
		{registries.Update{Username: ptr("admin")}, func(r *registries.Registry) { r.Username = "admin" }, `["username"]`},
		{registries.Update{Password: password("new password")}, func(*registries.Registry) {
			wantPassword = "new password"
		}, `["password"]`},
		// The path isn't where requests go, so it changes without the
		// password, as does the scheme from http:// to https://.
		{registries.Update{URL: ptr("http://registry:5000/lab")},
			func(r *registries.Registry) { r.URL = "http://registry:5000/lab" }, `["url"]`},
		{registries.Update{URL: ptr("Registry:5000/lab")},
			func(r *registries.Registry) { r.URL = "https://registry:5000/lab" }, `["url"]`},
		// The host changes with the password.
		{registries.Update{URL: ptr("other:5000"), Password: password("other password")},
			func(r *registries.Registry) {
				r.URL, r.Host = "https://other:5000", "other:5000"
				wantPassword = "other password"
			}, `["url", "password"]`},
		// An update that changes nothing writes nothing.
		{registries.Update{
			Name: ptr("\tlab-2 "), Description: ptr("The lab's."), URL: ptr("HTTPS://OTHER:5000/"), Username: ptr("admin"),
		}, func(*registries.Registry) {}, ""},
		{registries.Update{}, func(*registries.Registry) {}, ""},
		{registries.Update{Description: ptr("")}, func(r *registries.Registry) { r.Description = "" }, `["description"]`},
		{registries.Update{
			Name: ptr("lab"), Description: ptr("Again."), URL: ptr("http://registry:5000"), Username: ptr("lab"),
			Password: password("password of lab"),
		}, func(r *registries.Registry) {
			r.Name, r.Description, r.URL, r.Host, r.Username = "lab", "Again.", "http://registry:5000", "registry:5000", "lab"
			wantPassword = "password of lab"
		}, `["name", "description", "url", "username", "password"]`},
	} {
		c.now = c.now.Add(time.Hour)
		got, err := s.Update(asMaintainer, p, created.ID, step.upd)
		step.change(&want)
		if step.fields != "" {
			want.UpdatedAt, want.UpdatedBy = c.now, maintainer.ID
			events = append([]event{done(audit.RegistryUpdated, maintainer.ID, created.ID, `{"fields": `+step.fields+`}`)},
				events...)
		}
		if err != nil || got != want {
			t.Errorf("Update(%+v) = %+v, %v, want %+v", step.upd, got, err, want)
		}
		if got, err := s.Get(asMaintainer, p, created.ID); err != nil || got != want {
			t.Errorf("Get after Update(%+v) = %+v, %v, want %+v", step.upd, got, err, want)
		}
		checkPasswords(t, s, p, wantPassword)
	}
	checkEvents(t, w, p, events...)
}

// A change of a registry's host, or of its scheme to http://, needs the
// password again: otherwise, whoever may update registries could send the
// stored password to a server of theirs, or in the clear.
func TestUpdateNeedsPassword(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	ghcr := create(t, s, owner, p, "ghcr", "https://ghcr.io")
	hub := create(t, s, owner, p, "hub", "docker.io")

	for _, url := range []string{"https://evil.example", "https://ghcr.io:8443", "http://ghcr.io", "http://ghcr.io/x"} {
		_, err := s.Update(ctx, p, ghcr.ID, registries.Update{URL: ptr(url)})
		checkError(t, "Update to "+url, err, apperr.Validation, "validation_failed",
			"body.password: is required when the URL's host, or its scheme to http://, changes")
		// An empty password isn't one.
		_, err = s.Update(ctx, p, ghcr.ID, registries.Update{URL: ptr(url), Password: secret.New([]byte{})})
		checkError(t, "Update to "+url+" with an empty password", err, apperr.Validation, "validation_failed",
			"body.password: is empty")
	}
	// Docker Hub's hosts are one host.
	got, err := s.Update(ctx, p, hub.ID, registries.Update{URL: ptr("https://index.docker.io/v1/")})
	if err != nil || got.URL != "https://index.docker.io/v1" || got.Host != registries.DockerHub {
		t.Errorf("Update to index.docker.io = %+v, %v", got, err)
	}
	checkPasswords(t, s, p, func() []string {
		if ghcr.ID < hub.ID {
			return []string{"password of ghcr", "password of hub"}
		}
		return []string{"password of hub", "password of ghcr"}
	}()...)
	checkEvents(t, w, p,
		done(audit.RegistryUpdated, owner.ID, hub.ID, `{"fields": ["url"]}`),
		done(audit.RegistryCreated, owner.ID, hub.ID, `{"host": "docker.io", "insecure": false}`),
		done(audit.RegistryCreated, owner.ID, ghcr.ID, `{"host": "ghcr.io", "insecure": false}`),
	)
}

func TestUpdateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)
	lab := create(t, s, owner, p, "lab", "http://registry:5000")
	create(t, s, owner, p, "ghcr", "ghcr.io")

	_, err := s.Update(ctx, p, lab.ID, registries.Update{
		Name: ptr(""), Description: ptr("\x1b[31m"), URL: ptr("registry:5000?x"), Username: ptr("a:b"),
		Password: password(strings.Repeat("p", registries.MaxPasswordBytes+1)),
	})
	checkError(t, "every field invalid", err, apperr.Validation, "validation_failed",
		"body.name", "body.description", "body.url: has a query", "body.username", "body.password: is longer than 4096 bytes")
	_, err = s.Update(ctx, p, lab.ID, registries.Update{
		Description: ptr(strings.Repeat("é", projects.MaxDescriptionLength+1)),
	})
	checkError(t, "a long description", err, apperr.Validation, "validation_failed", "body.description")
	_, err = s.Update(ctx, p, lab.ID, registries.Update{Name: ptr("ghcr")})
	checkError(t, "a name that's taken", err, apperr.Conflict, "registry_name_taken", "body.name: is taken")
	_, err = s.Update(ctx, p, lab.ID, registries.Update{URL: ptr("https://ghcr.io/x"), Password: password("x")})
	checkError(t, "a host that's taken", err, apperr.Conflict, "registry_host_taken", "body.url")
	_, err = s.Update(ctx, p, ids.New(), registries.Update{Name: ptr("other")})
	checkError(t, "a registry that doesn't exist", err, apperr.NotFound, "registry_not_found")
	_, err = s.Update(testworld.As(t.Context(), viewer), p, lab.ID, registries.Update{Name: ptr("other")})
	checkCode(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied)
	if got, err := s.Get(ctx, p, lab.ID); err != nil || got != lab {
		t.Errorf("after the refused updates, Get = %+v, %v, want %+v", got, err, lab)
	}
}

// The database itself keeps each URL https:// or http://, with something
// after it, whatever the service checks first.
func TestURLChecked(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	lab := create(t, s, owner, p, "lab", "http://registry:5000")
	for _, url := range []string{"registry:5000", "ftp://registry:5000", "HTTPS://registry:5000", "https://", "http://"} {
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			row, err := q.GetRegistry(ctx, queries.GetRegistryParams{ProjectID: p, ID: lab.ID})
			if err != nil {
				return err
			}
			_, err = q.UpdateRegistry(ctx, queries.UpdateRegistryParams{
				Name: row.Name, Description: row.Description, Url: url, Host: row.Host, Username: row.Username,
				Password: row.Password, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, ProjectID: p, ID: lab.ID,
			})
			return err
		})
		if serr, ok := errors.AsType[*sqlite.Error](err); !ok || serr.Code() != sqlite3.SQLITE_CONSTRAINT_CHECK {
			t.Errorf("giving lab the URL %q: %v, want the violation of a CHECK", url, err)
		}
	}
	if got, err := s.Get(testworld.As(t.Context(), owner), p, lab.ID); err != nil || got != lab {
		t.Errorf("Get = %+v, %v, want %+v", got, err, lab)
	}
}

func TestDelete(t *testing.T) {
	s, w, _ := newService(t)
	owner, maintainer, viewer := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), maintainer)
	lab := create(t, s, owner, p, "lab", "http://registry:5000")
	hub := create(t, s, owner, p, "hub", "index.docker.io")

	err := s.Delete(testworld.As(t.Context(), viewer), p, lab.ID)
	checkCode(t, "a viewer deleting a registry", err, apperr.Forbidden, rbac.CodePermissionDenied)
	if err := s.Delete(ctx, p, lab.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.Get(ctx, p, lab.ID)
	checkError(t, "getting the deleted registry", err, apperr.NotFound, "registry_not_found")
	err = s.Delete(ctx, p, lab.ID)
	checkError(t, "deleting the deleted registry", err, apperr.NotFound, "registry_not_found")
	if list, err := s.List(ctx, p, "", 10); err != nil || !slices.Equal(list, []registries.Registry{hub}) {
		t.Errorf("List = %+v, %v, want the hub registry alone", list, err)
	}
	checkPasswords(t, s, p, "password of hub")
	// Its host is free again.
	lab2 := create(t, s, owner, p, "lab-2", "http://registry:5000")
	checkEvents(t, w, p,
		done(audit.RegistryCreated, owner.ID, lab2.ID, `{"host": "registry:5000", "insecure": true}`),
		done(audit.RegistryDeleted, maintainer.ID, lab.ID, `{"name": "lab", "host": "registry:5000"}`),
		done(audit.RegistryCreated, owner.ID, hub.ID, `{"host": "docker.io", "insecure": false}`),
		done(audit.RegistryCreated, owner.ID, lab.ID, `{"host": "registry:5000", "insecure": true}`),
	)

	// Deleting the project deletes its registries.
	ps := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	asOwner := testworld.As(t.Context(), owner)
	project, err := ps.Get(asOwner, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Delete(asOwner, p, project.Name); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.DB.Read().ListRegistryPasswords(t.Context(), p); err != nil || len(rows) != 0 {
		t.Errorf("the deleted project has %d registries, %v", len(rows), err)
	}
}

func TestVisibility(t *testing.T) {
	s, w, _ := newService(t)
	alice, bob := w.User(t), w.User(t)
	a, b := w.Project(t, alice), w.Project(t, bob)
	ra := create(t, s, alice, a, "lab", "http://registry:5000")
	rb := create(t, s, bob, b, "lab", "http://registry:5000")
	asAlice := testworld.As(t.Context(), alice)

	for _, id := range []string{rb.ID, ids.New(), "not-an-id"} {
		_, err := s.Get(asAlice, a, id)
		checkError(t, "Get("+id+")", err, apperr.NotFound, "registry_not_found")
		_, err = s.Update(asAlice, a, id, registries.Update{Name: ptr("stolen")})
		checkError(t, "Update("+id+")", err, apperr.NotFound, "registry_not_found")
		err = s.Delete(asAlice, a, id)
		checkError(t, "Delete("+id+")", err, apperr.NotFound, "registry_not_found")
		_, err = s.TestSaved(asAlice, a, id)
		checkError(t, "TestSaved("+id+")", err, apperr.NotFound, "registry_not_found")
	}
	_, err := s.Get(asAlice, b, rb.ID)
	checkCode(t, "Alice getting a registry of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.List(asAlice, b, "", 10)
	checkCode(t, "Alice listing the registries of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.TestSaved(asAlice, b, rb.ID)
	checkCode(t, "Alice testing a registry of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Test(asAlice, b, registries.Credentials{URL: "ghcr.io", Username: "lab", Password: password("x")})
	checkCode(t, "Alice testing in Bob's project", err, apperr.NotFound, "project_not_found")

	if got, err := s.Get(testworld.As(t.Context(), bob), b, rb.ID); err != nil || got != rb {
		t.Errorf("Bob's registry is %+v, %v, want %+v", got, err, rb)
	}
	if list, err := s.List(asAlice, a, "", 10); err != nil || !slices.Equal(list, []registries.Registry{ra}) {
		t.Errorf("List = %+v, %v, want Alice's registry alone", list, err)
	}
	creds, err := s.Credentials(t.Context(), a, []string{"registry:5000"})
	if err != nil || len(creds) != 1 || creds["registry:5000"].RegistryID != ra.ID {
		t.Errorf("Credentials = %+v, %v, want Alice's registry's", creds, err)
	}
	for _, c := range creds {
		c.Password.Wipe()
	}
}

func TestList(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	var created []registries.Registry
	for i := range 5 {
		created = append(created, create(t, s, owner, p, fmt.Sprintf("r%d", i), fmt.Sprintf("registry-%d.example", i)))
	}
	slices.SortFunc(created, func(x, y registries.Registry) int { return strings.Compare(x.ID, y.ID) })
	ctx := testworld.As(t.Context(), viewer)
	first, err := s.List(ctx, p, "", 2)
	if err != nil || !slices.Equal(first, created[:2]) {
		t.Errorf("the first page is %+v, %v, want %+v", first, err, created[:2])
	}
	rest, err := s.List(ctx, p, created[1].ID, 10)
	if err != nil || !slices.Equal(rest, created[2:]) {
		t.Errorf("the rest is %+v, %v, want %+v", rest, err, created[2:])
	}
}

func TestCredentials(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p, other, empty := w.Project(t, owner), w.Project(t, owner), w.Project(t, owner)
	hub := create(t, s, owner, p, "hub", "https://index.docker.io/v1/")
	ghcr := create(t, s, owner, p, "ghcr", "ghcr.io/example-org")
	lab := create(t, s, owner, p, "lab", "http://registry:5000")
	create(t, s, owner, other, "quay", "quay.io")
	create(t, s, owner, other, "ghcr", "ghcr.io")

	// It checks no permission: the context carries no principal.
	hosts := []string{
		"docker.io", "index.docker.io", "Registry-1.Docker.IO", "GHCR.io", "registry:5000", "quay.io",
		"registry", "registry:05000", "not a host", "",
	}
	creds, err := s.Credentials(t.Context(), p, hosts)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]registries.Registry{
		"docker.io": hub, "index.docker.io": hub, "Registry-1.Docker.IO": hub, "GHCR.io": ghcr, "registry:5000": lab,
	}
	if len(creds) != len(want) {
		t.Errorf("Credentials returned %d credentials, want %d", len(creds), len(want))
	}
	for host, r := range want {
		c, ok := creds[host]
		if !ok || c.RegistryID != r.ID || c.Host != r.Host || c.Username != "lab" ||
			string(c.Password.Reveal()) != "password of "+r.Name {
			t.Errorf("the credential for %s is %+v, %t, want the registry %s's", host, c, ok, r.Name)
		}
	}
	// Each password is its own, even for the same registry.
	creds["docker.io"].Password.Wipe()
	if got := string(creds["index.docker.io"].Password.Reveal()); got != "password of hub" {
		t.Errorf("after wiping another credential's password, the password is %q", got)
	}
	for _, c := range creds {
		c.Password.Wipe()
	}

	for _, tc := range []struct {
		projectID string
		hosts     []string
	}{{p, nil}, {p, []string{"quay.io", "not a host"}}, {empty, []string{"docker.io"}}} {
		if creds, err := s.Credentials(t.Context(), tc.projectID, tc.hosts); err != nil || len(creds) != 0 {
			t.Errorf("Credentials(%q) = %+v, %v, want none", tc.hosts, creds, err)
		}
	}
}

func TestProjectPasswords(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b, empty := w.Project(t, owner), w.Project(t, owner), w.Project(t, owner)
	var created []registries.Registry
	for _, name := range []string{"one", "two", "three"} {
		created = append(created, create(t, s, owner, a, name, name+".example"))
	}
	create(t, s, owner, b, "elsewhere", "elsewhere.example")
	slices.SortFunc(created, func(x, y registries.Registry) int { return strings.Compare(x.ID, y.ID) })
	var want []string
	for _, r := range created {
		want = append(want, "password of "+r.Name)
	}
	// It checks no permission: the context carries no principal.
	checkPasswords(t, s, a, want...)
	checkPasswords(t, s, empty)
}

// The database never holds a password in the clear. Each is sealed for its
// own row, where alone it opens.
func TestPasswordsSealed(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	secrets := []string{"correct horse battery staple", "dckr_pat_0123456789abcdef", "updated password"}
	lab, err := s.Create(ctx, a, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: password(secrets[0]),
	})
	if err != nil {
		t.Fatal(err)
	}
	hub, err := s.Create(ctx, b, registries.NewRegistry{
		Name: "hub", URL: "docker.io", Username: "lab", Password: password(secrets[1]),
	})
	if err != nil {
		t.Fatal(err)
	}
	ghcr := create(t, s, owner, a, "ghcr", "ghcr.io")
	if _, err := s.Update(ctx, a, ghcr.ID, registries.Update{Password: password(secrets[2])}); err != nil {
		t.Fatal(err)
	}
	files := databaseFiles(t, w)
	for _, secret := range append(secrets, "password of ghcr") {
		if bytes.Contains(files, []byte(secret)) {
			t.Errorf("the database's files hold %q", secret)
		}
	}

	// A sealed password moved to another row, of its project or of
	// another, doesn't open there.
	read := func(projectID, id string) queries.Registry {
		t.Helper()
		row, err := w.DB.Read().GetRegistry(t.Context(), queries.GetRegistryParams{ProjectID: projectID, ID: id})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	targets := []string{a, w.Project(t, owner)}
	for i, from := range []registries.Registry{lab, hub} {
		row := read(from.ProjectID, from.ID)
		target := targets[i]
		id := ids.New()
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateRegistry(ctx, queries.CreateRegistryParams{
				ID: id, ProjectID: target, Name: "moved " + id, Description: row.Description, Url: row.Url,
				Host: "moved-" + strings.ToLower(id) + ".example", Username: row.Username, Password: row.Password,
				CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.TestSaved(ctx, target, id); err == nil {
			t.Errorf("the password of %s opened in another row of project %s", from.Name, target)
		}
		if passwords, err := s.ProjectPasswords(t.Context(), target); err == nil || passwords != nil {
			t.Errorf("ProjectPasswords of %s = %d passwords, %v, want an error", target, len(passwords), err)
		}
	}
}
