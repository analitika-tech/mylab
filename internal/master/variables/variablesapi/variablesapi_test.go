package variablesapi_test

import (
	"bytes"
	"context"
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

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/variables/variablesapi"
)

// server is the API with the operations of the variables, authenticated
// with sessions, and the world of its services. It keeps the bodies of its
// responses, none of which may hold a secret value that the test sent: it
// checks them when the test ends.
type server struct {
	t        *testing.T
	a        *api.API
	w        *testworld.World
	sessions *auth.Service
	// bodies are the bodies of the responses.
	bodies [][]byte
	// secrets are the secret values that the test sent, which no response
	// may hold.
	secrets []string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	variablesapi.RegisterVariables(a, variables.New(w.DB, w.RBAC, w.Keyring, w.Audit,
		projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), registries.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)))
	s := &server{t: t, a: a, w: w, sessions: sessions}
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

// secret returns v, a secret value that the test sends, which no response
// may hold. It's text that JSON doesn't escape, so that a response would
// hold it as it is.
func (s *server) secret(v string) string {
	s.secrets = append(s.secrets, v)
	return v
}

// checkBodies fails the test if a response held a secret value that the
// test sent.
func (s *server) checkBodies() {
	for _, b := range s.bodies {
		for _, v := range s.secrets {
			if bytes.Contains(b, []byte(v)) {
				s.t.Errorf("the response %s holds the secret value %q", b, v)
			}
		}
	}
}

// create creates a variable in the project, with the token and the body,
// and returns it.
func (s *server) create(tok, projectID string, body map[string]any) variablesapi.Variable {
	s.t.Helper()
	var v variablesapi.Variable
	decode(s.t, fmt.Sprintf("creating %v", body["name"]), s.send(http.MethodPost,
		at(variablesapi.VariablesPath, projectID, ""), tok, body), http.StatusCreated, &v)
	return v
}

// update updates the project's variable called name, with the token and
// the body, and returns it.
func (s *server) update(tok, projectID, name string, body map[string]any) variablesapi.Variable {
	s.t.Helper()
	var v variablesapi.Variable
	decode(s.t, fmt.Sprintf("updating %s with %v", name, body), s.send(http.MethodPatch,
		at(variablesapi.VariablePath, projectID, name), tok, body), http.StatusOK, &v)
	return v
}

// get returns the project's variable called name, with the token and the
// query, such as "?include_values=true", or "" for none.
func (s *server) get(tok, projectID, name, query string) variablesapi.Variable {
	s.t.Helper()
	var v variablesapi.Variable
	decode(s.t, "getting "+name+query, s.send(http.MethodGet, at(variablesapi.VariablePath, projectID, name)+query,
		tok, nil), http.StatusOK, &v)
	return v
}

// page is a page of GET /api/v1/projects/{project_id}/variables.
type page struct {
	Items      []variablesapi.Variable `json:"items"`
	NextCursor *string                 `json:"next_cursor"`
}

// list returns a page of the variables of the project, with the token and
// the query, such as "?limit=1", or "" for none.
func (s *server) list(tok, projectID, query string) page {
	s.t.Helper()
	var p page
	decode(s.t, "listing the variables"+query, s.send(http.MethodGet,
		at(variablesapi.VariablesPath, projectID, "")+query, tok, nil), http.StatusOK, &p)
	return p
}

// at returns the path of an operation, with the path template, of the
// project and the variable, whose name is "" for the operations without
// one.
func at(template, projectID, name string) string {
	return strings.NewReplacer("{project_id}", projectID, "{name}", name).Replace(template)
}

// variable is the body of a request that creates a variable: a secret one
// when isSecret is set.
func variable(name, value string, isSecret bool) map[string]any {
	return map[string]any{"name": name, "value": value, "secret": isSecret}
}

// withValue returns v with the value.
func withValue(v variablesapi.Variable, value string) variablesapi.Variable {
	v.Value = &value
	return v
}

// describe returns v as text, with its value rather than the value's
// address.
func describe(v variablesapi.Variable) string {
	value := "none"
	if v.Value != nil {
		value = strconv.Quote(*v.Value)
	}
	v.Value = nil
	return fmt.Sprintf("%+v with the value %s", v, value)
}

// checkVariables fails the test unless got are want, with the same values
// or none.
func checkVariables(t *testing.T, what string, got []variablesapi.Variable, want ...variablesapi.Variable) {
	t.Helper()
	if slices.EqualFunc(got, want, func(a, b variablesapi.Variable) bool { return reflect.DeepEqual(a, b) }) {
		return
	}
	var gotText, wantText []string
	for _, v := range got {
		gotText = append(gotText, describe(v))
	}
	for _, v := range want {
		wantText = append(wantText, describe(v))
	}
	t.Errorf("%s are:\n%s\nwant:\n%s", what, strings.Join(gotText, "\n"), strings.Join(wantText, "\n"))
}

// The fields of a variable, without its value and with it.
var (
	variableFields = []string{
		"created_at", "created_by", "description", "id", "name", "secret", "updated_at", "updated_by", "version",
	}
	valueFields = []string{
		"created_at", "created_by", "description", "id", "name", "secret", "updated_at", "updated_by", "value", "version",
	}
)

// The error messages of the checks of names and values.
const (
	tooShort = "body.value: is shorter than 8 characters, without the white space around it"
	// storedTooShort is the error of the secret flag turned on while the
	// stored value is too short for a secret.
	storedTooShort = "body.secret: can't be turned on while the value is shorter than 8 characters, without the " +
		"white space around it: give a longer one with it"
	irreversible = "body.secret: can't be turned off"
)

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

// fields returns the fields of the JSON object, sorted.
func fields(t *testing.T, what string, obj []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(obj, &m); err != nil {
		t.Fatalf("%s: the object %s: %v", what, obj, err)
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

// checkItemFields fails the test unless the items of the page in the body
// of the response have the fields, sorted, of their names in want, which
// has a name for each.
func checkItemFields(t *testing.T, what string, rec *httptest.ResponseRecorder, want map[string][]string) {
	t.Helper()
	var p struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
	if len(p.Items) != len(want) {
		t.Errorf("%s: the page has %d items, want %d", what, len(p.Items), len(want))
	}
	for _, item := range p.Items {
		var v struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &v); err != nil {
			t.Fatalf("%s: the item %s: %v", what, item, err)
		}
		if got := fields(t, what, item); !slices.Equal(got, want[v.Name]) {
			t.Errorf("%s: %s has the fields %q, want %q", what, v.Name, got, want[v.Name])
		}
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

// The acceptance criteria of RES-04 that the API shows: the variables'
// fields, and their values, which only the users who hold
// variables.read_values read, and only when the variable isn't secret.
// No response holds a secret value, whoever asks.
func TestVariables(t *testing.T) {
	s := newServer(t)
	owner, maintainer, viewer := s.w.User(t), s.w.User(t), s.w.User(t)
	admin := s.w.User(t, rbac.AdminRole)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asMaintainer, asViewer, asAdmin := s.signIn(owner), s.signIn(maintainer), s.signIn(viewer), s.signIn(admin)
	variablesPath := at(variablesapi.VariablesPath, p, "")

	// A new variable comes without its value, secret or not, and with its
	// ID, which notes reference it by (NOTE-01): its name is its key.
	rec := s.send(http.MethodPost, variablesPath, asMaintainer, map[string]any{
		"name": "DB_PASSWORD", "description": "The **database**'s password.", "secret": true,
		"value": s.secret("correct horse battery staple"),
	})
	checkFields(t, "creating DB_PASSWORD", rec, variableFields)
	var dbPassword variablesapi.Variable
	decode(t, "creating DB_PASSWORD", rec, http.StatusCreated, &dbPassword)
	if dbPassword.Name != "DB_PASSWORD" || dbPassword.Description != "The **database**'s password." ||
		!dbPassword.Secret || dbPassword.Version != 1 || dbPassword.Value != nil ||
		dbPassword.CreatedBy != maintainer.ID || dbPassword.UpdatedBy != maintainer.ID ||
		dbPassword.CreatedAt.IsZero() || !dbPassword.UpdatedAt.Equal(dbPassword.CreatedAt) {
		t.Errorf("DB_PASSWORD is %s", describe(dbPassword))
	}
	rec = s.send(http.MethodPost, variablesPath, asMaintainer, map[string]any{
		"name": "GREETING", "value": "Hello from the lab",
	})
	checkFields(t, "creating GREETING", rec, variableFields)
	var greeting variablesapi.Variable
	decode(t, "creating GREETING", rec, http.StatusCreated, &greeting)
	if greeting.Name != "GREETING" || greeting.Description != "" || greeting.Secret || greeting.Version != 1 ||
		greeting.Value != nil || greeting.CreatedBy != maintainer.ID {
		t.Errorf("GREETING is %s", describe(greeting))
	}
	empty := s.create(asMaintainer, p, variable("EMPTY", "", false))

	// Whoever holds variables.read_values reads the values of the variables
	// that aren't secret, empty ones too, and never a secret one: the
	// owner, a maintainer, and an admin. A get has the notes that
	// reference the variable too (NOTE-03).
	withValues := []variablesapi.Variable{dbPassword, withValue(empty, ""), withValue(greeting, "Hello from the lab")}
	for who, tok := range map[string]string{"the owner": asOwner, "the maintainer": asMaintainer, "the admin": asAdmin} {
		rec := s.send(http.MethodGet, variablesPath+"?include_values=true", tok, nil)
		checkItemFields(t, who+" listing the variables with their values", rec, map[string][]string{
			"DB_PASSWORD": variableFields, "EMPTY": valueFields, "GREETING": valueFields,
		})
		var got page
		decode(t, who+" listing the variables with their values", rec, http.StatusOK, &got)
		checkVariables(t, who+"'s variables with their values", got.Items, withValues...)
		for _, want := range withValues {
			rec := s.send(http.MethodGet, at(variablesapi.VariablePath, p, want.Name)+"?include_values=true", tok, nil)
			wantFields := variableFields
			if want.Value != nil {
				wantFields = valueFields
			}
			wantFields = slices.Sorted(slices.Values(append(slices.Clone(wantFields), "notes")))
			checkFields(t, who+" getting "+want.Name+" with its value", rec, wantFields)
			var v variablesapi.Variable
			decode(t, who+" getting "+want.Name+" with its value", rec, http.StatusOK, &v)
			checkVariables(t, who+"'s "+want.Name, []variablesapi.Variable{v}, want)
		}
	}

	// A viewer reads the variables without their values, and can't change
	// them.
	rec = s.send(http.MethodGet, variablesPath, asViewer, nil)
	checkItemFields(t, "the viewer listing the variables", rec, map[string][]string{
		"DB_PASSWORD": variableFields, "EMPTY": variableFields, "GREETING": variableFields,
	})
	var viewed page
	decode(t, "the viewer listing the variables", rec, http.StatusOK, &viewed)
	checkVariables(t, "the viewer's variables", viewed.Items, dbPassword, empty, greeting)
	if viewed.NextCursor != nil {
		t.Errorf("the only page has the next cursor %q", *viewed.NextCursor)
	}
	checkVariables(t, "the viewer's GREETING", []variablesapi.Variable{s.get(asViewer, p, "GREETING", "")}, greeting)
	checkVariables(t, "the viewer's GREETING with include_values=false",
		[]variablesapi.Variable{s.get(asViewer, p, "GREETING", "?include_values=false")}, greeting)
	for _, r := range []struct {
		what, method, path string
		body               any
		permission         string
	}{
		{"listing the values", http.MethodGet, variablesPath + "?include_values=true", nil, "variables.read_values"},
		{"getting a value", http.MethodGet, at(variablesapi.VariablePath, p, "GREETING") + "?include_values=true", nil,
			"variables.read_values"},
		{"creating a variable", http.MethodPost, variablesPath, variable("MINE", "mine", false), "variables.create"},
		{"updating a variable", http.MethodPatch, at(variablesapi.VariablePath, p, "GREETING"),
			map[string]any{"value": "mine"}, "variables.update"},
		{"deleting a variable", http.MethodDelete, at(variablesapi.VariablePath, p, "GREETING"), nil, "variables.delete"},
	} {
		checkProblem(t, "the viewer "+r.what, s.send(r.method, r.path, asViewer, r.body),
			http.StatusForbidden, "permission_denied", "permission: "+r.permission)
	}

	// A new value adds 1 to the version, and the variable shows who
	// changed it last. A value of null, like none, keeps the stored one.
	updated := s.update(asOwner, p, "DB_PASSWORD", map[string]any{"value": s.secret("correct horse battery staple 2")})
	want := dbPassword
	want.Version, want.UpdatedAt, want.UpdatedBy = 2, updated.UpdatedAt, owner.ID
	checkVariables(t, "DB_PASSWORD with a new value", []variablesapi.Variable{updated}, want)
	updated = s.update(asMaintainer, p, "GREETING", map[string]any{"description": "Greets.", "value": nil})
	want = greeting
	want.Description, want.UpdatedAt = "Greets.", updated.UpdatedAt
	checkVariables(t, "GREETING with a new description", []variablesapi.Variable{updated}, want)
	checkVariables(t, "GREETING with its value", []variablesapi.Variable{s.get(asOwner, p, "GREETING",
		"?include_values=true")}, withValue(want, "Hello from the lab"))
	// An empty value, unlike null, is a value.
	updated = s.update(asMaintainer, p, "GREETING", map[string]any{"value": ""})
	want.Version, want.UpdatedAt = 2, updated.UpdatedAt
	checkVariables(t, "GREETING with an empty value", []variablesapi.Variable{updated}, want)
	checkVariables(t, "GREETING's empty value", []variablesapi.Variable{s.get(asOwner, p, "GREETING",
		"?include_values=true")}, withValue(want, ""))

	// A variable turns secret, and stays so. Its value is then never
	// shown.
	rec = s.send(http.MethodPatch, at(variablesapi.VariablePath, p, "GREETING"), asMaintainer, map[string]any{
		"secret": true, "value": s.secret("a secret greeting"),
	})
	checkFields(t, "turning GREETING secret", rec, variableFields)
	decode(t, "turning GREETING secret", rec, http.StatusOK, &updated)
	want.Secret, want.Version, want.UpdatedAt = true, 3, updated.UpdatedAt
	checkVariables(t, "the secret GREETING", []variablesapi.Variable{updated}, want)
	checkVariables(t, "the secret GREETING, with include_values=true",
		[]variablesapi.Variable{s.get(asAdmin, p, "GREETING", "?include_values=true")}, want)
	checkProblem(t, "turning GREETING's secret flag off", s.send(http.MethodPatch,
		at(variablesapi.VariablePath, p, "GREETING"), asOwner, map[string]any{"secret": false}),
		http.StatusUnprocessableEntity, "secret_flag_irreversible", irreversible)

	// A deleted variable is gone, and its name is free.
	rec = s.send(http.MethodDelete, at(variablesapi.VariablePath, p, "GREETING"), asMaintainer, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("deleting GREETING = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "getting GREETING once deleted", s.send(http.MethodGet,
		at(variablesapi.VariablePath, p, "GREETING"), asOwner, nil), http.StatusNotFound, "variable_not_found")
	checkProblem(t, "deleting GREETING again", s.send(http.MethodDelete,
		at(variablesapi.VariablePath, p, "GREETING"), asOwner, nil), http.StatusNotFound, "variable_not_found")
	again := s.create(asOwner, p, variable("GREETING", "Hello again", false))
	if again.Version != 1 || again.Secret {
		t.Errorf("the new GREETING is %s", describe(again))
	}
}

// The variables are listed in the order of the bytes of their names, a page
// at a time. A cursor is a name, which needn't be a variable's.
func TestPages(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	byName := map[string]variablesapi.Variable{}
	for _, name := range []string{"C", "_Z", "A", "B_2", "B"} {
		byName[name] = s.create(asOwner, p, variable(name, "the value of "+name, false))
	}
	names := []string{"A", "B", "B_2", "C", "_Z"}

	for _, query := range []string{"", "&include_values=true"} {
		var got []variablesapi.Variable
		cursor := ""
		for range names {
			page := s.list(asOwner, p, "?limit=2"+cursor+query)
			got = append(got, page.Items...)
			if page.NextCursor == nil {
				break
			}
			cursor = "&cursor=" + *page.NextCursor
		}
		var want []variablesapi.Variable
		for _, name := range names {
			v := byName[name]
			if query != "" {
				v = withValue(v, "the value of "+name)
			}
			want = append(want, v)
		}
		checkVariables(t, "the pages of 2"+query, got, want...)
	}
	after := s.list(asOwner, p, "?limit=2&cursor="+api.EncodeCursor("BA"))
	checkVariables(t, "the page after BA", after.Items, byName["B_2"], byName["C"])
	last := s.list(asOwner, p, "?cursor="+api.EncodeCursor("_Z"))
	if len(last.Items) != 0 || last.NextCursor != nil {
		t.Errorf("the page after the last variable is %+v", last)
	}
}

// The variable endpoints of a project answer 404 about a variable of
// another project, which they leave as it is, and those of a project that
// the caller doesn't see answer 404 about it.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	mine, alsoMine, theirs := s.w.Project(t, owner), s.w.Project(t, owner), s.w.Project(t, other)
	asOwner, asOther := s.signIn(owner), s.signIn(other)
	dbPassword := s.create(asOwner, alsoMine, variable("DB_PASSWORD", s.secret("correct horse battery staple"), true))

	for _, r := range []struct {
		what, method, query string
		body                any
	}{
		{"getting", http.MethodGet, "", nil},
		{"getting with the value", http.MethodGet, "?include_values=true", nil},
		{"updating", http.MethodPatch, "", map[string]any{"description": "stolen"}},
		{"deleting", http.MethodDelete, "", nil},
	} {
		checkProblem(t, r.what+" the variable of another project", s.send(r.method,
			at(variablesapi.VariablePath, mine, "DB_PASSWORD")+r.query, asOwner, r.body),
			http.StatusNotFound, "variable_not_found")
		checkProblem(t, r.what+" a variable of a project that the user doesn't see", s.send(r.method,
			at(variablesapi.VariablePath, alsoMine, "DB_PASSWORD")+r.query, asOther, r.body),
			http.StatusNotFound, "project_not_found")
	}
	for _, r := range []struct {
		what, method, query string
		body                any
	}{
		{"listing the variables", http.MethodGet, "", nil},
		{"listing the values", http.MethodGet, "?include_values=true", nil},
		{"creating a variable", http.MethodPost, "", variable("MINE", "mine", false)},
	} {
		checkProblem(t, r.what+" of a project that the user doesn't see", s.send(r.method,
			at(variablesapi.VariablesPath, theirs, "")+r.query, asOwner, r.body), http.StatusNotFound, "project_not_found")
	}

	checkVariables(t, "the variable", []variablesapi.Variable{s.get(asOwner, alsoMine, "DB_PASSWORD", "")}, dbPassword)
	if got := s.list(asOwner, mine, ""); len(got.Items) != 0 {
		t.Errorf("the project without variables has %+v", got.Items)
	}
}

// The problems of the operations: their statuses, codes and errors. Each
// request's fields are checked all at once.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	dbPassword := s.create(asOwner, p, variable("DB_PASSWORD", s.secret("correct horse battery staple"), true))
	short := s.create(asOwner, p, variable("SHORT", "short", false))
	variablesPath, dbPasswordPath := at(variablesapi.VariablesPath, p, ""), at(variablesapi.VariablePath, p, "DB_PASSWORD")
	tooLong := strings.Repeat("v", variables.MaxValueBytes+1)

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the variables anonymously", http.MethodGet, variablesPath, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"listing the variables with a cursor that the API didn't make", http.MethodGet, variablesPath + "?cursor=%21",
			asOwner, nil, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"listing the variables after a name that no variable can have", http.MethodGet,
			variablesPath + "?cursor=" + api.EncodeCursor("db_password"), asOwner, nil,
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"query.cursor: isn't a next_cursor that the API returned"}},
		{"creating a variable with a name that isn't of the pattern", http.MethodPost, variablesPath, asOwner,
			map[string]any{"name": "db-password", "value": "x"}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.name: expected string to match pattern " + variables.NamePattern}},
		{"creating a variable with every other field invalid", http.MethodPost, variablesPath, asOwner,
			map[string]any{"name": "PATH", "description": "a\x00b", "value": "a\x00b"},
			http.StatusUnprocessableEntity, "validation_failed", []string{
				"body.name: is reserved",
				"body.description: has a control character other than a tab or a line break",
				"body.value: has a NUL byte",
			}},
		{"creating a variable with a reserved name", http.MethodPost, variablesPath, asOwner,
			variable("MYLAB_TOKEN", "x", false), http.StatusUnprocessableEntity, "variable_name_reserved",
			[]string{"body.name: is reserved"}},
		{"creating a variable whose name is taken", http.MethodPost, variablesPath, asOwner,
			variable("SHORT", "x", false), http.StatusConflict, "variable_name_taken", []string{"body.name: is taken"}},
		{"creating a secret variable with a short value", http.MethodPost, variablesPath, asOwner,
			variable("NEW", s.secret("s3cr3t!"), true), http.StatusUnprocessableEntity, variables.CodeSecretTooShort,
			[]string{tooShort}},
		{"creating a variable with a value that's too long", http.MethodPost, variablesPath, asOwner,
			variable("NEW", tooLong, false), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.value: is longer than 65536 bytes"}},
		{"creating a variable without a value", http.MethodPost, variablesPath, asOwner, map[string]any{"name": "NEW"},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: expected required property value to be present"}},
		// A null value, which an update takes for none, is no value on
		// create.
		{"creating a variable with a value of null", http.MethodPost, variablesPath, asOwner,
			map[string]any{"name": "NEW", "value": nil}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.value: expected string"}},
		{"creating a variable with a value that isn't a string", http.MethodPost, variablesPath, asOwner,
			map[string]any{"name": "NEW", "value": 42}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.value: expected string"}},
		{"creating a variable with a value that isn't UTF-8", http.MethodPost, variablesPath, asOwner,
			raw(`{"name":"NEW","value":"caf` + "\xff" + `"}`), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: holds a secret that isn't valid UTF-8"}},
		{"creating a variable without a body", http.MethodPost, variablesPath, asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"updating a variable with every field invalid", http.MethodPatch, dbPasswordPath, asOwner,
			map[string]any{"description": "a\x00b", "secret": false, "value": tooLong},
			http.StatusUnprocessableEntity, "validation_failed", []string{
				"body.description: has a control character other than a tab or a line break",
				irreversible,
				"body.value: is longer than 65536 bytes",
			}},
		{"turning a secret variable's flag off", http.MethodPatch, dbPasswordPath, asOwner,
			map[string]any{"secret": false}, http.StatusUnprocessableEntity, "secret_flag_irreversible",
			[]string{irreversible}},
		{"giving a secret variable a short value", http.MethodPatch, dbPasswordPath, asOwner,
			map[string]any{"value": s.secret("s3cr3t?")}, http.StatusUnprocessableEntity, variables.CodeSecretTooShort,
			[]string{tooShort}},
		{"turning a variable with a short value secret", http.MethodPatch, at(variablesapi.VariablePath, p, "SHORT"),
			asOwner, map[string]any{"secret": true}, http.StatusUnprocessableEntity, variables.CodeSecretTooShort,
			[]string{storedTooShort}},
		{"updating a variable with a value that isn't UTF-8", http.MethodPatch, dbPasswordPath, asOwner,
			raw(`{"value":"caf` + "\xff" + `"}`), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: holds a secret that isn't valid UTF-8"}},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}

	// A name that no variable has, or can have, is a 404 alike.
	for _, name := range []string{"MISSING", "db_password", "PATH", "MYLAB_TOKEN", "A%20B", "%C3%89"} {
		for _, r := range []struct {
			method string
			body   any
		}{
			{http.MethodGet, nil},
			{http.MethodPatch, map[string]any{"description": "x"}},
			{http.MethodDelete, nil},
		} {
			checkProblem(t, r.method+" "+name, s.send(r.method, at(variablesapi.VariablePath, p, name), asOwner, r.body),
				http.StatusNotFound, "variable_not_found")
		}
	}

	// The refused requests changed nothing.
	if got := s.list(asOwner, p, "?include_values=true"); !reflect.DeepEqual(got.Items,
		[]variablesapi.Variable{dbPassword, withValue(short, "short")}) {
		t.Errorf("the variables are %+v", got.Items)
	}
}

// A variable shows in UTC, and a secret one without its value, whatever it
// holds.
func TestVariableOf(t *testing.T) {
	cet := time.FixedZone("CET", 60*60)
	value := "Hello from the lab"
	v := variables.Variable{
		ID: ids.New(), ProjectID: ids.New(), Name: "GREETING", Description: "Greets.", Version: 3, Value: &value,
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, cet), CreatedBy: ids.New(),
		UpdatedAt: time.Date(2026, 2, 3, 4, 5, 6, 7_000_000, cet), UpdatedBy: ids.New(),
	}
	want := variablesapi.Variable{
		ID: v.ID, Name: "GREETING", Description: "Greets.", Version: 3, Value: &value,
		CreatedAt: time.Date(2026, 1, 2, 2, 4, 5, 6_000_000, time.UTC), CreatedBy: v.CreatedBy,
		UpdatedAt: time.Date(2026, 2, 3, 3, 5, 6, 7_000_000, time.UTC), UpdatedBy: v.UpdatedBy,
	}
	checkVariables(t, "VariableOf of a variable that isn't secret", []variablesapi.Variable{variablesapi.VariableOf(v)},
		want)
	v.Secret = true
	want.Secret, want.Value = true, nil
	checkVariables(t, "VariableOf of a secret variable", []variablesapi.Variable{variablesapi.VariableOf(v)}, want)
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

// The OpenAPI document gives the pattern of the names, the limits of the
// values and of the variables, the fields that the requests require, and
// how the output of runs and deploys masks the secret values.
func TestOpenAPI(t *testing.T) {
	s := newServer(t)
	oapi := s.a.OpenAPI()
	schemas := oapi.Components.Schemas.Map()
	create, update := schemas["CreateVariableRequest"], schemas["UpdateVariableRequest"]

	if got := create.Properties["name"].Pattern; got != variables.NamePattern {
		t.Errorf("the pattern of a new variable's name is %q, want %q", got, variables.NamePattern)
	}
	if got := slices.Sorted(slices.Values(create.Required)); !slices.Equal(got, []string{"name", "value"}) {
		t.Errorf("CreateVariableRequest requires %q, want the name and the value", got)
	}
	if len(update.Required) != 0 {
		t.Errorf("UpdateVariableRequest requires %q", update.Required)
	}
	if slices.Contains(schemas["Variable"].Required, "value") {
		t.Error("a Variable requires a value")
	}
	for _, want := range []string{
		fmt.Sprintf("up to %s bytes", thousands(variables.MaxValueBytes)),
		fmt.Sprintf("at least %d characters", variables.MinSecretLength),
	} {
		if !strings.Contains(create.Properties["value"].Description, want) {
			t.Errorf("the description of a new variable's value doesn't say %q", want)
		}
	}
	for _, want := range []string{"MYLAB_", "DOCKER_", "PATH, HOME, USER and SHELL"} {
		if !strings.Contains(create.Properties["name"].Description, want) {
			t.Errorf("the description of a new variable's name doesn't say %q", want)
		}
	}

	paths := oapi.Paths
	createOp, updateOp := paths[variablesapi.VariablesPath].Post, paths[variablesapi.VariablePath].Patch
	if want := fmt.Sprintf("up to %s variables", thousands(variables.MaxPerProject)); !strings.Contains(
		createOp.Description, want) {
		t.Errorf("the description of create-variable doesn't say %q", want)
	}
	for _, op := range []*huma.Operation{createOp, updateOp} {
		if !strings.Contains(op.Description, "a value that becomes secret while it runs, new or changed, isn't masked") {
			t.Errorf("the description of %s doesn't say which values the output streams mask", op.OperationID)
		}
	}
}
