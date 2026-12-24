package playbooksapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/playbooks/playbooksapi"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// server is the API with the operations of the playbooks, authenticated
// with sessions, and the world of its services.
type server struct {
	t         *testing.T
	a         *api.API
	w         *testworld.World
	sessions  *auth.Service
	variables *variables.Service
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	playbooksapi.RegisterPlaybooks(a, playbooks.New(w.DB, w.RBAC, vars, w.Audit))
	return &server{t: t, a: a, w: w, sessions: sessions, variables: vars}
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
	return rec
}

// createVariable creates a variable called name in the project, as the
// user.
func (s *server) createVariable(u users.User, projectID, name string) {
	s.t.Helper()
	_, err := s.variables.Create(testworld.As(s.t.Context(), u), projectID, variables.NewVariable{
		Name: name, Value: secret.New([]byte("the value of " + name)),
	})
	if err != nil {
		s.t.Fatalf("creating the variable %s: %v", name, err)
	}
}

// create creates a playbook in the project, with the token and the body,
// and returns it.
func (s *server) create(tok, projectID string, body map[string]any) playbooksapi.Playbook {
	s.t.Helper()
	var p playbooksapi.Playbook
	decode(s.t, fmt.Sprintf("creating %v", body["name"]), s.send(http.MethodPost,
		at(playbooksapi.PlaybooksPath, projectID, ""), tok, body), http.StatusCreated, &p)
	return p
}

// update updates the project's playbook with the ID, with the token and the
// body, and returns it.
func (s *server) update(tok, projectID, id string, body map[string]any) playbooksapi.Playbook {
	s.t.Helper()
	var p playbooksapi.Playbook
	decode(s.t, fmt.Sprintf("updating %s with %.100v", id, body), s.send(http.MethodPatch,
		at(playbooksapi.PlaybookPath, projectID, id), tok, body), http.StatusOK, &p)
	return p
}

// get returns the project's playbook with the ID, with the token.
func (s *server) get(tok, projectID, id string) playbooksapi.Playbook {
	s.t.Helper()
	var p playbooksapi.Playbook
	decode(s.t, "getting "+id, s.send(http.MethodGet, at(playbooksapi.PlaybookPath, projectID, id), tok, nil),
		http.StatusOK, &p)
	return p
}

// validate returns the validation of the content in the project, with the
// token.
func (s *server) validate(tok, projectID, content string) playbooksapi.PlaybookValidation {
	s.t.Helper()
	var v playbooksapi.PlaybookValidation
	rec := s.send(http.MethodPost, at(playbooksapi.ValidatePath, projectID, ""), tok, map[string]any{"content": content})
	checkFields(s.t, "validating a playbook", rec, validationFields)
	decode(s.t, "validating a playbook", rec, http.StatusOK, &v)
	return v
}

// page is a page of GET /api/v1/projects/{project_id}/playbooks.
type page struct {
	Items      []playbooksapi.PlaybookSummary `json:"items"`
	NextCursor *string                        `json:"next_cursor"`
}

// list returns a page of the playbooks of the project, with the token and
// the query, such as "?limit=1", or "" for none.
func (s *server) list(tok, projectID, query string) page {
	s.t.Helper()
	var p page
	decode(s.t, "listing the playbooks"+query, s.send(http.MethodGet,
		at(playbooksapi.PlaybooksPath, projectID, "")+query, tok, nil), http.StatusOK, &p)
	return p
}

// at returns the path of an operation, with the path template, of the
// project and the playbook, whose ID is "" for the operations without one.
func at(template, projectID, playbookID string) string {
	return strings.NewReplacer("{project_id}", projectID, "{playbook_id}", playbookID).Replace(template)
}

// lines returns the lines as text, each ending with a line feed.
func lines(ls ...string) string {
	return strings.Join(ls, "\n") + "\n"
}

// The playbooks of the tests.
var (
	// ping references no variable.
	ping = lines(
		"- hosts: all",
		"  tasks:",
		"    - ansible.builtin.ping:",
	)
	// greet references GREETING, at 5:18, and TARGET, at 5:45.
	greet = lines(
		"- hosts: web",
		"  tasks:",
		"    - name: Greet",
		"      ansible.builtin.debug:",
		`        msg: "{{ mylab_vars.GREETING }}, {{ mylab_vars['TARGET'] }}"`,
	)
	// local targets the master, at 1:10, and delegates to it, at 4:20.
	local = lines(
		"- hosts: localhost",
		"  tasks:",
		"    - ansible.builtin.ping:",
		"      delegate_to: 127.0.0.1",
	)
	// unclosed isn't YAML: its quote isn't closed.
	unclosed = lines(
		"- hosts: all",
		"  tasks:",
		`    - name: "unclosed`,
	)
)

// greetLocation is where greet references its variables.
const greetLocation = `content[0].tasks[0]["ansible.builtin.debug"].msg`

// The errors of local and of unclosed, as problem gives them.
var (
	localErrors = []string{
		problem(1, 10, "content[0].hosts",
			"targets localhost, which is the master itself: plays run only on the project's servers"),
		problem(4, 20, "content[0].tasks[0].delegate_to",
			"delegates to 127.0.0.1, which is the master itself: tasks run only on the project's servers"),
	}
	unclosedErrors = []string{
		problem(4, 1, "content", "isn't valid YAML: found unexpected end of stream, while scanning a quoted scalar "+
			"that starts at line 3, column 13"),
	}
)

// tooLong is the error about content that's longer than MaxContentBytes.
const tooLong = "body.content: is longer than 1048576 bytes"

// largest returns a valid playbook of MaxContentBytes and extra bytes more.
func largest(extra int) string {
	const play = "- hosts: all\n#"
	return play + strings.Repeat("x", playbooks.MaxContentBytes-len(play)+extra)
}

// hash returns the SHA-256 of the content, in lower-case hex.
func hash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// missing is the message of the warning about a reference to the variable
// called name, which the project doesn't have.
func missing(name string) string {
	return "references the variable " + name + ", which neither the project nor the platform has: create it before running the " +
		"playbook"
}

// summaryOf returns p as a list shows it.
func summaryOf(p playbooksapi.Playbook) playbooksapi.PlaybookSummary {
	return playbooksapi.PlaybookSummary{
		ID: p.ID, Name: p.Name, Description: p.Description, ContentHash: p.ContentHash, Version: p.Version,
		ManagedByGit: p.ManagedByGit, MissingFromGit: p.MissingFromGit,
		CreatedAt: p.CreatedAt, CreatedBy: p.CreatedBy, UpdatedAt: p.UpdatedAt, UpdatedBy: p.UpdatedBy,
	}
}

// byID returns the summaries of the playbooks, in the order of their IDs,
// as lists give them.
func byID(ps ...playbooksapi.Playbook) []playbooksapi.PlaybookSummary {
	summaries := []playbooksapi.PlaybookSummary{}
	for _, p := range ps {
		summaries = append(summaries, summaryOf(p))
	}
	slices.SortFunc(summaries, func(a, b playbooksapi.PlaybookSummary) int { return strings.Compare(a.ID, b.ID) })
	return summaries
}

// checkPlaybook fails the test unless got is want.
func checkPlaybook(t *testing.T, what string, got, want playbooksapi.Playbook) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s is %+v, want %+v", what, got, want)
	}
}

// checkSummaries fails the test unless got are want.
func checkSummaries(t *testing.T, what string, got, want []playbooksapi.PlaybookSummary) {
	t.Helper()
	if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("%s are %+v, want %+v", what, got, want)
	}
}

// The fields of a playbook, of a playbook in a list, of a validation and of
// its problems.
var (
	playbookFields = []string{
		"content", "content_hash", "created_at", "created_by", "description", "git", "id", "managed_by_git",
		"missing_from_git", "name", "updated_at", "updated_by", "variables_referenced", "version",
	}
	summaryFields = []string{
		"content_hash", "created_at", "created_by", "description", "id", "managed_by_git", "missing_from_git", "name",
		"updated_at", "updated_by", "version",
	}
	validationFields = []string{"errors", "valid", "variables_missing", "variables_referenced", "warnings"}
	problemFields    = []string{"column", "line", "location", "message"}
)

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %.1000s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %.1000s: %v", what, rec.Body, err)
	}
}

// fields returns the fields of the JSON object, sorted.
func fields(t *testing.T, what string, obj []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(obj, &m); err != nil {
		t.Fatalf("%s: the object %.1000s: %v", what, obj, err)
	}
	return slices.Sorted(maps.Keys(m))
}

// checkFields fails the test unless the JSON object in the body of the
// response has the fields, sorted.
func checkFields(t *testing.T, what string, rec *httptest.ResponseRecorder, want []string) {
	t.Helper()
	if got := fields(t, what, rec.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("%s: the body has the fields %q, want %q", what, got, want)
	}
}

// checkListFields fails the test unless the objects of the list, in the
// body of the response under the key, are n, and each has the fields,
// sorted.
func checkListFields(t *testing.T, what string, rec *httptest.ResponseRecorder, key string, n int, want []string) {
	t.Helper()
	var body map[string]json.RawMessage
	var items []json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || json.Unmarshal(body[key], &items) != nil {
		t.Fatalf("%s: the body %.1000s has no list %s", what, rec.Body, key)
	}
	if len(items) != n {
		t.Errorf("%s: %s has %d objects, want %d", what, key, len(items), n)
	}
	for _, item := range items {
		if got := fields(t, what, item); !slices.Equal(got, want) {
			t.Errorf("%s: %s has an object with the fields %q, want %q", what, key, got, want)
		}
	}
}

// problem is an error of a problem, or a problem of a validation, as
// checkProblem and problemsOf give them: its line, its column, its location
// and its message.
func problem(line, column int, location, message string) string {
	return fmt.Sprintf("%d:%d %s: %s", line, column, location, message)
}

// problemsOf returns the problems of a validation, as problem gives them.
func problemsOf(problems []playbooksapi.PlaybookProblem) []string {
	got := []string{}
	for _, p := range problems {
		got = append(got, problem(p.Line, p.Column, p.Location, p.Message))
	}
	return got
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, with the errors, when any are given: each
// "location: message", or as problem gives it when it has a line.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
			Line     int    `json:"line"`
			Column   int    `json:"column"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %.1000s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	if len(errs) == 0 {
		return
	}
	got := []string{}
	for _, e := range p.Errors {
		if e.Line != 0 || e.Column != 0 {
			got = append(got, problem(e.Line, e.Column, e.Location, e.Message))
		} else {
			got = append(got, e.Location+": "+e.Message)
		}
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(errs, "\n"))
	}
}

// The acceptance criteria of RES-05 that the API shows: a playbook's fields
// and versions, the list without the content, and the validation, which
// warns about the variables that the project doesn't have, while saving the
// playbook doesn't.
func TestPlaybooks(t *testing.T) {
	s := newServer(t)
	owner, maintainer, viewer := s.w.User(t), s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	s.createVariable(owner, p, "GREETING")
	asOwner, asMaintainer, asViewer := s.signIn(owner), s.signIn(maintainer), s.signIn(viewer)
	playbooksPath := at(playbooksapi.PlaybooksPath, p, "")

	// The project doesn't have TARGET, which the playbook references: it
	// saves all the same.
	rec := s.send(http.MethodPost, playbooksPath, asMaintainer, map[string]any{
		"name": "Greet", "description": "Greets the **visitors**.", "content": greet,
	})
	checkFields(t, "creating Greet", rec, playbookFields)
	var greeting playbooksapi.Playbook
	decode(t, "creating Greet", rec, http.StatusCreated, &greeting)
	if !ids.Valid(greeting.ID) || greeting.Name != "Greet" || greeting.Description != "Greets the **visitors**." ||
		greeting.Content != greet || greeting.ContentHash != hash(greet) || greeting.Version != 1 ||
		!slices.Equal(greeting.VariablesReferenced, []string{"GREETING", "TARGET"}) ||
		greeting.CreatedBy != maintainer.ID || greeting.UpdatedBy != maintainer.ID || greeting.CreatedAt.IsZero() ||
		!greeting.UpdatedAt.Equal(greeting.CreatedAt) {
		t.Errorf("Greet is %+v", greeting)
	}
	// A playbook that references no variable shows an empty list of them.
	rec = s.send(http.MethodPost, playbooksPath, asOwner, map[string]any{"name": "Ping", "content": ping})
	var pinging playbooksapi.Playbook
	decode(t, "creating Ping", rec, http.StatusCreated, &pinging)
	if !strings.Contains(rec.Body.String(), `"variables_referenced":[]`) {
		t.Errorf("Ping is %s, want no variables referenced", rec.Body)
	}

	// A viewer lists the playbooks without their content, nor the variables
	// that they reference, and gets each with them, and with the notes that
	// reference it (NOTE-03).
	rec = s.send(http.MethodGet, playbooksPath, asViewer, nil)
	checkListFields(t, "the viewer listing the playbooks", rec, "items", 2, summaryFields)
	var listed page
	decode(t, "the viewer listing the playbooks", rec, http.StatusOK, &listed)
	checkSummaries(t, "the viewer's playbooks", listed.Items, byID(greeting, pinging))
	if listed.NextCursor != nil {
		t.Errorf("the only page has the next cursor %q", *listed.NextCursor)
	}
	for _, want := range []playbooksapi.Playbook{greeting, pinging} {
		rec := s.send(http.MethodGet, at(playbooksapi.PlaybookPath, p, want.ID), asViewer, nil)
		checkFields(t, "the viewer getting "+want.Name, rec, slices.Sorted(slices.Values(append(slices.Clone(playbookFields), "notes"))))
		var got playbooksapi.Playbook
		decode(t, "the viewer getting "+want.Name, rec, http.StatusOK, &got)
		checkPlaybook(t, "the viewer's "+want.Name, got, want)
	}

	// A viewer validates a playbook, which warns at each reference to a
	// variable that the project doesn't have.
	rec = s.send(http.MethodPost, at(playbooksapi.ValidatePath, p, ""), asViewer, map[string]any{"content": greet})
	checkFields(t, "validating Greet", rec, validationFields)
	checkListFields(t, "validating Greet", rec, "warnings", 1, problemFields)
	var report playbooksapi.PlaybookValidation
	decode(t, "validating Greet", rec, http.StatusOK, &report)
	want := playbooksapi.PlaybookValidation{
		Valid: true, Errors: []playbooksapi.PlaybookProblem{},
		Warnings: []playbooksapi.PlaybookProblem{
			{Location: greetLocation, Message: missing("TARGET"), Line: 5, Column: 45},
		},
		VariablesReferenced: []string{"GREETING", "TARGET"}, VariablesMissing: []string{"TARGET"},
	}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("the validation of Greet is %+v, want %+v", report, want)
	}
	// An invalid playbook is a validation with errors, at their positions.
	rec = s.send(http.MethodPost, at(playbooksapi.ValidatePath, p, ""), asViewer, map[string]any{"content": local})
	checkListFields(t, "validating a playbook that targets the master", rec, "errors", 2, problemFields)
	decode(t, "validating a playbook that targets the master", rec, http.StatusOK, &report)
	if got := problemsOf(report.Errors); report.Valid || !slices.Equal(got, localErrors) ||
		len(report.Warnings) != 0 || len(report.VariablesReferenced) != 0 || len(report.VariablesMissing) != 0 {
		t.Errorf("the validation of a playbook that targets the master is %+v, with the errors:\n%s\nwant:\n%s",
			report, strings.Join(got, "\n"), strings.Join(localErrors, "\n"))
	}

	// The viewer changes nothing.
	for _, r := range []struct {
		what, method, path string
		body               any
		permission         string
	}{
		{"creating a playbook", http.MethodPost, playbooksPath, map[string]any{"name": "Mine", "content": ping},
			"playbooks.create"},
		{"updating a playbook", http.MethodPatch, at(playbooksapi.PlaybookPath, p, greeting.ID),
			map[string]any{"description": "Mine."}, "playbooks.update"},
		{"deleting a playbook", http.MethodDelete, at(playbooksapi.PlaybookPath, p, greeting.ID), nil,
			"playbooks.delete"},
	} {
		checkProblem(t, "the viewer "+r.what, s.send(r.method, r.path, asViewer, r.body),
			http.StatusForbidden, "permission_denied", "permission: "+r.permission)
	}

	// The stored content changes nothing, and writes nothing.
	checkPlaybook(t, "Greet updated with its own content",
		s.update(asOwner, p, greeting.ID, map[string]any{"content": greet}), greeting)
	// New content adds 1 to the version, and has its own references. A
	// description of null, like none, keeps the stored one.
	updated := s.update(asOwner, p, greeting.ID, map[string]any{"content": ping, "description": nil})
	wantPlaybook := greeting
	wantPlaybook.Content, wantPlaybook.ContentHash, wantPlaybook.Version = ping, hash(ping), 2
	wantPlaybook.VariablesReferenced = []string{}
	wantPlaybook.UpdatedAt, wantPlaybook.UpdatedBy = updated.UpdatedAt, owner.ID
	checkPlaybook(t, "Greet with new content", updated, wantPlaybook)
	if updated.UpdatedAt.Before(greeting.UpdatedAt) {
		t.Errorf("Greet changed at %v, before it was created at %v", updated.UpdatedAt, greeting.UpdatedAt)
	}
	// A new name keeps the version.
	updated = s.update(asMaintainer, p, greeting.ID, map[string]any{"name": " Greet again\n"})
	wantPlaybook.Name, wantPlaybook.UpdatedAt, wantPlaybook.UpdatedBy = "Greet again", updated.UpdatedAt, maintainer.ID
	checkPlaybook(t, "Greet with a new name", updated, wantPlaybook)
	checkPlaybook(t, "Greet again", s.get(asViewer, p, greeting.ID), wantPlaybook)

	// A deleted playbook is gone, and its name is free.
	rec = s.send(http.MethodDelete, at(playbooksapi.PlaybookPath, p, greeting.ID), asMaintainer, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("deleting Greet = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "getting Greet once deleted", s.send(http.MethodGet,
		at(playbooksapi.PlaybookPath, p, greeting.ID), asOwner, nil), http.StatusNotFound, "playbook_not_found")
	checkProblem(t, "deleting Greet again", s.send(http.MethodDelete,
		at(playbooksapi.PlaybookPath, p, greeting.ID), asOwner, nil), http.StatusNotFound, "playbook_not_found")
	checkSummaries(t, "the playbooks after the deletion", s.list(asViewer, p, "").Items, byID(pinging))
	again := s.create(asOwner, p, map[string]any{"name": "Greet again", "content": greet})
	if again.ID == greeting.ID || again.Version != 1 {
		t.Errorf("the new Greet again is %+v", again)
	}
}

// The validation's report of the acceptance criteria of RES-05, as the API
// shows it: the references, and the uses of mylab_vars that aren't, and
// the errors of content that isn't YAML, each at its position.
func TestValidate(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	s.createVariable(owner, p, "A")
	asOwner := s.signIn(owner)
	const debug = `content[0].tasks[%d]["ansible.builtin.debug"].msg`

	report := s.validate(asOwner, p, lines(
		"- hosts: all",
		"  tasks:",
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars.A }} and {{ mylab_vars['B'] }}"`,
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars[x] }}"`,
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars | to_json }}"`,
	))
	want := playbooksapi.PlaybookValidation{
		Errors: []playbooksapi.PlaybookProblem{
			{Location: fmt.Sprintf(debug, 1), Message: "uses mylab_vars with a key that isn't a variable's name in " +
				`quotes: reference a variable as mylab_vars['NAME'] or mylab_vars["NAME"]`, Line: 6, Column: 18},
			{Location: fmt.Sprintf(debug, 2), Message: "uses mylab_vars other than to reference a variable: " +
				`reference one as mylab_vars.NAME, mylab_vars['NAME'] or mylab_vars["NAME"]`, Line: 8, Column: 18},
		},
		Warnings: []playbooksapi.PlaybookProblem{
			{Location: fmt.Sprintf(debug, 0), Message: missing("B"), Line: 4, Column: 41},
		},
		VariablesReferenced: []string{"A", "B"}, VariablesMissing: []string{"B"},
	}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("the validation of the references of RES-05 is %+v, want %+v", report, want)
	}

	report = s.validate(asOwner, p, unclosed)
	if got := problemsOf(report.Errors); report.Valid || !slices.Equal(got, unclosedErrors) {
		t.Errorf("the validation of a playbook that isn't YAML is %+v, with the errors:\n%s\nwant:\n%s", report,
			strings.Join(got, "\n"), strings.Join(unclosedErrors, "\n"))
	}

	// The content's limit counts bytes.
	report = s.validate(asOwner, p, largest(0))
	if !report.Valid || len(report.Errors) != 0 || len(report.Warnings) != 0 {
		t.Errorf("the validation of a playbook of 1 MiB is %+v", report)
	}
	for what, content := range map[string]string{
		"a playbook of 1 MiB and a byte":                   largest(1),
		"a playbook of 1 MiB and a byte, in fewer letters": "- hosts: all\n#" + strings.Repeat("é", playbooks.MaxContentBytes/2),
	} {
		checkProblem(t, what, s.send(http.MethodPost, at(playbooksapi.ValidatePath, p, ""), asOwner,
			map[string]any{"content": content}), http.StatusUnprocessableEntity, "validation_failed", tooLong)
	}
}

// The problems of the operations: their statuses, codes and errors. Each
// request's fields are checked all at once, and only then the content.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	greeting := s.create(asOwner, p, map[string]any{"name": "Greet", "content": greet})
	pinging := s.create(asOwner, p, map[string]any{"name": "Ping", "content": ping})
	playbooksPath, validatePath := at(playbooksapi.PlaybooksPath, p, ""), at(playbooksapi.ValidatePath, p, "")
	greetPath := at(playbooksapi.PlaybookPath, p, greeting.ID)
	const controlCharacter = "body.description: has a control character other than a tab or a line break"

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the playbooks anonymously", http.MethodGet, playbooksPath, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"listing the playbooks with a cursor that the API didn't make", http.MethodGet, playbooksPath + "?cursor=%21",
			asOwner, nil, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"listing the playbooks after a name rather than an ID", http.MethodGet,
			playbooksPath + "?cursor=" + api.EncodeCursor("Greet"), asOwner, nil,
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"creating a playbook with every field invalid", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": " ", "description": "a\x00b", "content": largest(1)},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.name: is empty", controlCharacter, tooLong}},
		{"creating a playbook with a long name and invalid content", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": strings.Repeat("n", projects.MaxNameLength+1), "content": local},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.name: is longer than 100 characters"}},
		{"creating a playbook of 1 MiB and a byte", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "Large", "content": largest(1)}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{tooLong}},
		{"creating a playbook that targets the master", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "Local", "content": local}, http.StatusUnprocessableEntity, "playbook_invalid",
			localErrors},
		{"creating a playbook that isn't YAML", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "Unclosed", "content": unclosed}, http.StatusUnprocessableEntity, "playbook_invalid",
			unclosedErrors},
		{"creating an empty playbook", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "Empty", "content": ""}, http.StatusUnprocessableEntity, "playbook_invalid",
			[]string{problem(1, 1, "content", "is empty: a playbook is a list of plays")}},
		// JSON's escapes reach the validator, which finds the character
		// where it is.
		{"creating a playbook with a NUL byte", http.MethodPost, playbooksPath, asOwner,
			raw(`{"name":"NUL","content":"- hosts: all\n  name: a\u0000b\n"}`), http.StatusUnprocessableEntity,
			"playbook_invalid", []string{problem(2, 10, "content", "has the character U+0000, which YAML doesn't allow")}},
		{"creating a playbook whose name is taken", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": " Greet ", "content": ping}, http.StatusConflict, "playbook_name_taken",
			[]string{"body.name: is taken"}},
		{"creating a playbook without content", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "New"}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: expected required property content to be present"}},
		{"creating a playbook with content of null", http.MethodPost, playbooksPath, asOwner,
			map[string]any{"name": "New", "content": nil}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.content: expected string"}},
		{"creating a playbook without a body", http.MethodPost, playbooksPath, asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"updating a playbook with every field invalid", http.MethodPatch, greetPath, asOwner,
			map[string]any{"name": "", "description": "\x1b[31m", "content": largest(1)},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.name: is empty", controlCharacter, tooLong}},
		{"updating a playbook with content that targets the master", http.MethodPatch, greetPath, asOwner,
			map[string]any{"description": "Local.", "content": local}, http.StatusUnprocessableEntity,
			"playbook_invalid", localErrors},
		{"updating a playbook with content that isn't YAML", http.MethodPatch, greetPath, asOwner,
			map[string]any{"content": unclosed}, http.StatusUnprocessableEntity, "playbook_invalid", unclosedErrors},
		{"updating a playbook with a name that's taken", http.MethodPatch, greetPath, asOwner,
			map[string]any{"name": "Ping"}, http.StatusConflict, "playbook_name_taken", []string{"body.name: is taken"}},
		{"validating a playbook of 1 MiB and a byte", http.MethodPost, validatePath, asOwner,
			map[string]any{"content": largest(1)}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{tooLong}},
		{"validating without content", http.MethodPost, validatePath, asOwner, map[string]any{},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: expected required property content to be present"}},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}

	// An ID that no playbook of the project has, or can have, is a 404
	// alike.
	other := s.w.Project(t, owner)
	elsewhere := s.create(asOwner, other, map[string]any{"name": "Elsewhere", "content": ping})
	for _, id := range []string{ids.New(), elsewhere.ID, "not-an-id", "%C3%89"} {
		for _, r := range []struct {
			method string
			body   any
		}{
			{http.MethodGet, nil},
			{http.MethodPatch, map[string]any{"description": "x"}},
			{http.MethodDelete, nil},
		} {
			checkProblem(t, r.method+" "+id, s.send(r.method, at(playbooksapi.PlaybookPath, p, id), asOwner, r.body),
				http.StatusNotFound, "playbook_not_found")
		}
	}

	// The refused requests changed nothing.
	checkSummaries(t, "the playbooks after the refused requests", s.list(asOwner, p, "").Items,
		byID(greeting, pinging))
	checkPlaybook(t, "Greet after the refused requests", s.get(asOwner, p, greeting.ID), greeting)
	checkPlaybook(t, "the other project's playbook after the refused requests", s.get(asOwner, other, elsewhere.ID),
		elsewhere)
}

// The operations of a project that the caller doesn't see answer 404 about
// the project, and leave its playbooks as they are.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	theirs := s.w.Project(t, other)
	asOwner, asOther := s.signIn(owner), s.signIn(other)
	pinging := s.create(asOther, theirs, map[string]any{"name": "Ping", "content": ping})
	pingPath := at(playbooksapi.PlaybookPath, theirs, pinging.ID)

	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"listing the playbooks", http.MethodGet, at(playbooksapi.PlaybooksPath, theirs, ""), nil},
		{"creating a playbook", http.MethodPost, at(playbooksapi.PlaybooksPath, theirs, ""),
			map[string]any{"name": "Mine", "content": ping}},
		{"validating a playbook", http.MethodPost, at(playbooksapi.ValidatePath, theirs, ""),
			map[string]any{"content": ping}},
		{"getting a playbook", http.MethodGet, pingPath, nil},
		{"updating a playbook", http.MethodPatch, pingPath, map[string]any{"content": greet}},
		{"deleting a playbook", http.MethodDelete, pingPath, nil},
	} {
		checkProblem(t, r.what+" of a project that the user doesn't see", s.send(r.method, r.path, asOwner, r.body),
			http.StatusNotFound, "project_not_found")
	}
	checkPlaybook(t, "the playbook", s.get(asOther, theirs, pinging.ID), pinging)
	checkSummaries(t, "the playbooks", s.list(asOther, theirs, "").Items, byID(pinging))
}

// The playbooks are listed in the order of their IDs, a page at a time.
func TestPages(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	var created []playbooksapi.Playbook
	for _, name := range []string{"C", "A", "E", "B", "D"} {
		created = append(created, s.create(asOwner, p, map[string]any{"name": name, "content": ping}))
	}
	want := byID(created...)

	var got []playbooksapi.PlaybookSummary
	cursor := ""
	for range want {
		page := s.list(asOwner, p, "?limit=2"+cursor)
		got = append(got, page.Items...)
		if page.NextCursor == nil {
			break
		}
		cursor = "&cursor=" + *page.NextCursor
	}
	checkSummaries(t, "the pages of 2", got, want)
	checkSummaries(t, "the page after the second playbook",
		s.list(asOwner, p, "?limit=2&cursor="+api.EncodeCursor(want[1].ID)).Items, want[2:4])
	last := s.list(asOwner, p, "?cursor="+api.EncodeCursor(want[4].ID))
	if len(last.Items) != 0 || last.NextCursor != nil {
		t.Errorf("the page after the last playbook is %+v", last)
	}
}

// A body of up to MaxBodyBytes reaches the operations that take a
// playbook, whose content is then checked: a larger one is a 413.
func TestBodyLimit(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	pinging := s.create(asOwner, p, map[string]any{"name": "Ping", "content": ping})

	// padded returns the JSON of the object, padded with spaces to the
	// size.
	padded := func(object map[string]string, size int) raw {
		b, err := json.Marshal(object)
		if err != nil || len(b) > size {
			t.Fatalf("the object of %d bytes, %v, doesn't fit in %d", len(b), err, size)
		}
		return raw(string(b[:len(b)-1]) + strings.Repeat(" ", size-len(b)) + "}")
	}
	for _, op := range []struct {
		what, method, path string
		// object is the body, of content that the operation takes.
		object map[string]string
		status int
	}{
		{"creating a playbook", http.MethodPost, at(playbooksapi.PlaybooksPath, p, ""),
			map[string]string{"name": "Largest", "content": largest(0)}, http.StatusCreated},
		{"updating a playbook", http.MethodPatch, at(playbooksapi.PlaybookPath, p, pinging.ID),
			map[string]string{"content": largest(0)}, http.StatusOK},
		{"validating a playbook", http.MethodPost, at(playbooksapi.ValidatePath, p, ""),
			map[string]string{"content": largest(0)}, http.StatusOK},
	} {
		checkProblem(t, op.what+" with a body of 2 MiB and a byte", s.send(op.method, op.path, asOwner,
			padded(op.object, playbooksapi.MaxBodyBytes+1)), http.StatusRequestEntityTooLarge, "body_too_large")
		if rec := s.send(op.method, op.path, asOwner, padded(op.object, playbooksapi.MaxBodyBytes)); rec.Code != op.status {
			t.Errorf("%s with a body of 2 MiB = %d %.1000s, want %d", op.what, rec.Code, rec.Body, op.status)
		}
	}
}

// A playbook shows in UTC, and an empty list as [], never null.
func TestPlaybookOf(t *testing.T) {
	cet := time.FixedZone("CET", 60*60)
	pb := playbooks.Playbook{
		ID: ids.New(), ProjectID: ids.New(), Name: "Ping", Description: "Pings.", Content: ping, ContentHash: hash(ping),
		Version: 3, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, cet), CreatedBy: ids.New(),
		UpdatedAt: time.Date(2026, 2, 3, 4, 5, 6, 7_000_000, cet), UpdatedBy: ids.New(),
	}
	want := playbooksapi.Playbook{
		ID: pb.ID, Name: "Ping", Description: "Pings.", Content: ping, ContentHash: hash(ping), Version: 3,
		VariablesReferenced: []string{}, CreatedAt: time.Date(2026, 1, 2, 2, 4, 5, 6_000_000, time.UTC),
		CreatedBy: pb.CreatedBy, UpdatedAt: time.Date(2026, 2, 3, 3, 5, 6, 7_000_000, time.UTC), UpdatedBy: pb.UpdatedBy,
	}
	checkPlaybook(t, "PlaybookOf of a playbook without references", playbooksapi.PlaybookOf(pb), want)
	summary := playbooksapi.PlaybookSummaryOf(playbooks.Summary{
		ID: pb.ID, ProjectID: pb.ProjectID, Name: pb.Name, Description: pb.Description, ContentHash: pb.ContentHash,
		Version: pb.Version, CreatedAt: pb.CreatedAt, CreatedBy: pb.CreatedBy, UpdatedAt: pb.UpdatedAt,
		UpdatedBy: pb.UpdatedBy,
	})
	if summary != summaryOf(want) {
		t.Errorf("PlaybookSummaryOf = %+v, want %+v", summary, summaryOf(want))
	}

	b, err := json.Marshal(playbooksapi.PlaybookValidationOf(playbooks.Report{}))
	if want := `{"valid":true,"errors":[],"warnings":[],"variables_referenced":[],"variables_missing":[]}`; err != nil ||
		string(b) != want {
		t.Errorf("the validation of nothing is %s, %v, want %s", b, err, want)
	}
}

// thousands returns n in decimal, with a comma between each group of three
// digits, as the documentation writes numbers.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// The OpenAPI document gives the fields that the requests require, the
// limit of the content, the fields of a problem of a validation, and what
// the validation refuses.
func TestOpenAPI(t *testing.T) {
	s := newServer(t)
	oapi := s.a.OpenAPI()
	schemas := oapi.Components.Schemas.Map()

	for name, want := range map[string][]string{
		"CreatePlaybookRequest":   {"content", "name"},
		"UpdatePlaybookRequest":   nil,
		"ValidatePlaybookRequest": {"content"},
		"PlaybookProblem":         problemFields,
		"PlaybookValidation":      validationFields,
		"PlaybookSummary":         summaryFields,
		"Playbook":                playbookFields,
	} {
		if got := slices.Sorted(slices.Values(schemas[name].Required)); !slices.Equal(got, want) {
			t.Errorf("%s requires %q, want %q", name, got, want)
		}
	}
	if _, ok := schemas["PlaybookSummary"].Properties["content"]; ok {
		t.Error("a PlaybookSummary has the content")
	}
	for _, name := range []string{"line", "column"} {
		if m := schemas["PlaybookProblem"].Properties[name].Minimum; m == nil || *m != 1 {
			t.Errorf("the minimum of a problem's %s is %v, want 1", name, m)
		}
	}
	limit := fmt.Sprintf("up to 1 MiB (%s bytes)", thousands(playbooks.MaxContentBytes))
	for _, name := range []string{"CreatePlaybookRequest", "ValidatePlaybookRequest"} {
		if !strings.Contains(schemas[name].Properties["content"].Description, limit) {
			t.Errorf("the description of the content of a %s doesn't say %q", name, limit)
		}
	}

	paths := oapi.Paths
	for _, op := range []*huma.Operation{paths[playbooksapi.PlaybooksPath].Post, paths[playbooksapi.ValidatePath].Post} {
		for _, want := range []string{
			"localhost, 127.0.0.1 or ::1",
			"vars_prompt, vars_files, import_playbook, include_tasks, import_tasks, include_vars and include",
			"mylab_vars.NAME, mylab_vars['NAME'] or mylab_vars[\"NAME\"]",
			fmt.Sprintf("the first %d are reported", playbooks.MaxProblems),
		} {
			if !strings.Contains(op.Description, want) {
				t.Errorf("the description of %s doesn't say %q", op.OperationID, want)
			}
		}
	}
}
