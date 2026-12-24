package variables_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// others are the services that a Service of the variables is built with,
// besides the world's.
type others struct {
	projects   *projects.Service
	registries *registries.Service
	keys       *sshkeys.Service
}

// newServices returns a Service of the variables of a new world, the
// world, the Service's clock, and the services that it's built with.
func newServices(t *testing.T) (*variables.Service, *testworld.World, *clock, others) {
	t.Helper()
	w := testworld.New(t)
	o := others{
		projects:   projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		registries: registries.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		keys:       sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit),
	}
	s := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, o.projects, o.registries, o.keys)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	variables.SetNow(s, c.Now)
	return s, w, c, o
}

// newService returns a Service of the variables of a new world, the world,
// and the Service's clock.
func newService(t *testing.T) (*variables.Service, *testworld.World, *clock) {
	t.Helper()
	s, w, c, _ := newServices(t)
	return s, w, c
}

// value returns a new secret of v.
func value(v string) secret.Value {
	return secret.New([]byte(v))
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
}

// create creates a variable called name, with the value v, in the project,
// as the user: a secret one when isSecret is set.
func create(t *testing.T, s *variables.Service, u users.User, projectID, name, v string, isSecret bool) variables.Variable {
	t.Helper()
	created, err := s.Create(testworld.As(t.Context(), u), projectID, variables.NewVariable{
		Name: name, Secret: isSecret, Value: value(v),
	})
	if err != nil {
		t.Fatalf("creating the variable %s: %v", name, err)
	}
	return created
}

// withValue returns v with the value.
func withValue(v variables.Variable, value string) variables.Variable {
	v.Value = &value
	return v
}

// describe returns v as text, with its value rather than the value's
// address.
func describe(v variables.Variable) string {
	value := "nil"
	if v.Value != nil {
		value = strconv.Quote(*v.Value)
	}
	v.Value = nil
	return fmt.Sprintf("%+v with the value %s", v, value)
}

// same reports whether a and b are the same variable, with the same value
// or none.
func same(a, b variables.Variable) bool {
	return reflect.DeepEqual(a, b)
}

// checkVariable fails the test unless got and err are want and nil.
func checkVariable(t *testing.T, what string, got variables.Variable, err error, want variables.Variable) {
	t.Helper()
	if err != nil || !same(got, want) {
		t.Errorf("%s = %s, %v, want %s", what, describe(got), err, describe(want))
	}
}

// checkList fails the test unless got and err are want and nil.
func checkList(t *testing.T, what string, got []variables.Variable, err error, want ...variables.Variable) {
	t.Helper()
	if err == nil && slices.EqualFunc(got, want, same) {
		return
	}
	var gotText, wantText []string
	for _, v := range got {
		gotText = append(gotText, describe(v))
	}
	for _, v := range want {
		wantText = append(wantText, describe(v))
	}
	t.Errorf("%s = %v:\n%s\nwant:\n%s", what, err, strings.Join(gotText, "\n"), strings.Join(wantText, "\n"))
}

// storedValue returns the stored value of the project's variable with the
// name, as Resolve gives it.
func storedValue(t *testing.T, s *variables.Service, projectID, name string) string {
	t.Helper()
	resolved, err := s.Resolve(t.Context(), projectID, []string{name}, nil)
	if err != nil || len(resolved) != 1 {
		t.Fatalf("resolving %s: %d variables, %v", name, len(resolved), err)
	}
	defer resolved[0].Value.Wipe()
	return string(resolved[0].Value.Reveal())
}

// resolved returns the variable v as Resolve gives it, with the value.
func resolved(v variables.Variable, value string) variables.Resolved {
	scope := variables.ScopeProject
	if v.ProjectID == "" {
		scope = variables.ScopePlatform
	}
	return variables.Resolved{
		ID: v.ID, Scope: scope, Name: v.Name, Version: v.Version, Secret: v.Secret, Value: secret.New([]byte(value)),
	}
}

// checkResolved fails the test unless got and err are want, with their
// values, and nil. It wipes the values of got.
func checkResolved(t *testing.T, what string, got []variables.Resolved, err error, want ...variables.Resolved) {
	t.Helper()
	line := func(r variables.Resolved) string {
		return fmt.Sprintf("the %s's %s %s version %d secret %t %q", r.Scope, r.ID, r.Name, r.Version, r.Secret, r.Value.Reveal())
	}
	gotLines, wantLines := []string{}, []string{}
	for _, r := range got {
		gotLines = append(gotLines, line(r))
		r.Value.Wipe()
	}
	for _, r := range want {
		wantLines = append(wantLines, line(r))
	}
	if err != nil || !slices.Equal(gotLines, wantLines) {
		t.Errorf("%s = %q, %v, want %q", what, gotLines, err, wantLines)
	}
}

// maskSet returns the project's mask set, or fails the test.
func maskSet(t *testing.T, s *variables.Service, projectID string) *redact.Set {
	t.Helper()
	set, err := s.MaskSet(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// checkMasks fails the test unless the set masks each of the values masked,
// and none of the values unmasked.
func checkMasks(t *testing.T, what string, set *redact.Set, masked, unmasked []string) {
	t.Helper()
	for _, v := range masked {
		if set.MaskString(v) == v {
			t.Errorf("%s doesn't mask %q", what, v)
		}
	}
	for _, v := range unmasked {
		if got := set.MaskString(v); got != v {
			t.Errorf("%s masks %q as %q", what, v, got)
		}
	}
}

// privateKey returns the private key of the project's SSH key with the ID.
func privateKey(t *testing.T, keys *sshkeys.Service, projectID, id string) string {
	t.Helper()
	k, err := keys.PrivateKey(t.Context(), projectID, id)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Wipe()
	return string(k.Reveal())
}

// deleteProject deletes the project, as the user.
func deleteProject(t *testing.T, ps *projects.Service, u users.User, projectID string) {
	t.Helper()
	ctx := testworld.As(t.Context(), u)
	project, err := ps.Get(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Delete(ctx, projectID, project.Name); err != nil {
		t.Fatal(err)
	}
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

// checkMessage fails the test unless err is an application error with the
// message.
func checkMessage(t *testing.T, what string, err error, want string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Message != want {
		t.Errorf("%s: %v, want the message %q", what, err, want)
	}
}

// event is a successful audit event about a variable, as checkEvents wants
// it.
type event struct {
	action audit.Action
	// actorID is the ID of the user who acted.
	actorID string
	// variableID is the ID of the variable.
	variableID string
	// details is the JSON of the event's details.
	details string
}

// done returns a successful event.
func done(action audit.Action, actorID, variableID, details string) event {
	return event{action, actorID, variableID, details}
}

// details returns the JSON of the details of an event about the variable
// called name, which is secret or not and has the version, with the fields
// that an update changed.
func details(name string, isSecret bool, version int64, fields ...string) string {
	d := map[string]any{"name": name, "secret": isSecret, "version": version}
	if fields != nil {
		d["fields"] = fields
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// checkEvents fails the test unless the variable.* events of the project
// are the wanted ones, newest first.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "variable."}, "", 100)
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
		// The target type is the one that the audit log's readers filter on.
		wanted = append(wanted, line(e.action, audit.Success, audit.Actor{Type: audit.ActorUser, ID: e.actorID},
			projectID, "variable", e.variableID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's variable.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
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

// The error messages of the checks of names and values.
const (
	invalidName = "body.name: must be 1 to 128 upper-case letters, digits and underscores, not starting with a digit"
	tooShort    = "body.value: is shorter than 8 characters, without the white space around it"
	// storedTooShort is the error of the secret flag turned on while the
	// stored value is too short for a secret.
	storedTooShort = "body.secret: can't be turned on while the value is shorter than 8 characters, without the " +
		"white space around it: give a longer one with it"
	irreversible = "body.secret: can't be turned off"
)

// The limits are those that the API documents.
func TestLimits(t *testing.T) {
	if variables.MaxValueBytes != 65536 || variables.MinSecretLength != 8 || variables.MaxPerProject != 1000 {
		t.Errorf("the limits are %d bytes a value, %d characters a secret and %d variables a project, "+
			"want 65536, 8 and 1000", variables.MaxValueBytes, variables.MinSecretLength, variables.MaxPerProject)
	}
}

func TestCreate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)

	// A variable comes without its value, which only Get and List give,
	// when it isn't secret.
	const description = "The **database**'s password."
	dbPassword, err := s.Create(ctx, p, variables.NewVariable{
		Name: "DB_PASSWORD", Description: description, Secret: true, Value: value("correct horse battery staple"),
	})
	want := variables.Variable{
		ID: dbPassword.ID, ProjectID: p, Name: "DB_PASSWORD", Description: description, Secret: true, Version: 1,
		CreatedAt: c.now, CreatedBy: maintainer.ID, UpdatedAt: c.now, UpdatedBy: maintainer.ID,
	}
	checkVariable(t, "Create of a secret variable", dbPassword, err, want)
	if !ids.Valid(dbPassword.ID) {
		t.Errorf("the variable's ID %q isn't valid", dbPassword.ID)
	}
	got, err := s.Get(ctx, p, "DB_PASSWORD", true)
	checkVariable(t, "Get of the secret variable with the values", got, err, want)
	events := []event{done(audit.VariableCreated, maintainer.ID, dbPassword.ID, details("DB_PASSWORD", true, 1))}

	c.now = c.now.Add(time.Hour)
	greeting, err := s.Create(ctx, p, variables.NewVariable{Name: "GREETING", Value: value("Hello from the lab")})
	want = variables.Variable{
		ID: greeting.ID, ProjectID: p, Name: "GREETING", Version: 1,
		CreatedAt: c.now, CreatedBy: maintainer.ID, UpdatedAt: c.now, UpdatedBy: maintainer.ID,
	}
	checkVariable(t, "Create of a plain variable", greeting, err, want)
	got, err = s.Get(ctx, p, "GREETING", true)
	checkVariable(t, "Get of the plain variable with the values", got, err, withValue(want, "Hello from the lab"))
	got, err = s.Get(ctx, p, "GREETING", false)
	checkVariable(t, "Get of the plain variable without the values", got, err, want)
	events = append([]event{done(audit.VariableCreated, maintainer.ID, greeting.ID, details("GREETING", false, 1))}, events...)

	// The edges of names and values. A plain value may be empty, or up to
	// 64 KiB of any UTF-8 text, and a secret one is at least 8 characters
	// without the white space around it, which it keeps. The reserved names
	// are these exactly, or start with MYLAB_ or DOCKER_.
	for _, tc := range []struct {
		name, value string
		secret      bool
	}{
		{"_", "", false},
		{strings.Repeat("Z", 128), strings.Repeat("é", variables.MaxValueBytes/2), false},
		{"A1_B2", "line one\n\tline two\r\n", false},
		{"EIGHT", "éééééééé", true},
		{"PADDED", " \t12345678\n ", true},
		{"MYLAB", "x", false},
		{"DOCKER", "x", false},
		{"XMYLAB_", "x", false},
		{"PATHS", "x", false},
		{"_PATH", "x", false},
		{"HOME_DIR", "x", false},
		{"USERNAME", "x", false},
		{"SHELLS", "x", false},
	} {
		v, err := s.Create(ctx, p, variables.NewVariable{Name: tc.name, Secret: tc.secret, Value: value(tc.value)})
		if err != nil || v.Name != tc.name || v.Secret != tc.secret || v.Version != 1 || v.Value != nil {
			t.Errorf("Create(%s) = %s, %v", tc.name, describe(v), err)
			continue
		}
		if got := storedValue(t, s, p, tc.name); got != tc.value {
			t.Errorf("the value of %s is %q, want %q", tc.name, got, tc.value)
		}
		events = append([]event{done(audit.VariableCreated, maintainer.ID, v.ID, details(tc.name, tc.secret, 1))}, events...)
	}
	checkEvents(t, w, p, events...)
}

func TestCreateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, stranger := w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)

	// Each field is checked, all at once.
	_, err := s.Create(ctx, p, variables.NewVariable{Name: "db-password", Description: "a\x00b", Value: value("a\x00b")})
	checkError(t, "every field invalid", err, apperr.Validation, "validation_failed", invalidName,
		"body.description: has a control character other than a tab or a line break", "body.value: has a NUL byte")
	_, err = s.Create(ctx, p, variables.NewVariable{Name: "PATH", Secret: true, Value: value("short")})
	checkError(t, "a reserved name and a short secret", err, apperr.Validation, "validation_failed",
		"body.name: is reserved", tooShort)

	for _, name := range []string{
		"", "db_password", "Db_PASSWORD", "1PASSWORD", "DB-PASSWORD", "DB PASSWORD", " DB", "DB\n", "PASSWORDÉ",
		strings.Repeat("A", 129),
	} {
		_, err := s.Create(ctx, p, variables.NewVariable{Name: name, Value: value("x")})
		checkError(t, fmt.Sprintf("the name %q", name), err, apperr.Validation, "validation_failed", invalidName)
	}
	for _, name := range []string{"MYLAB_", "MYLAB_TOKEN", "DOCKER_", "DOCKER_HOST", "PATH", "HOME", "USER", "SHELL"} {
		_, err := s.Create(ctx, p, variables.NewVariable{Name: name, Value: value("x")})
		checkError(t, "the name "+name, err, apperr.Validation, "variable_name_reserved", "body.name: is reserved")
	}

	for _, tc := range []struct {
		what         string
		value        secret.Value
		secret       bool
		code, detail string
	}{
		{"no value", secret.Value{}, false, "validation_failed", "body.value: is required"},
		{"no secret value", secret.Value{}, true, "validation_failed", "body.value: is required"},
		{"a value that's too long", value(strings.Repeat("v", variables.MaxValueBytes+1)), false,
			"validation_failed", "body.value: is longer than 65536 bytes"},
		{"a secret that's too long, in fewer characters", value(strings.Repeat("é", variables.MaxValueBytes/2) + "!"),
			true, "validation_failed", "body.value: is longer than 65536 bytes"},
		{"a value that isn't UTF-8", value("caf\xe9"), false, "validation_failed", "body.value: must be valid UTF-8"},
		{"a value with a NUL byte", value("a\x00b"), false, "validation_failed", "body.value: has a NUL byte"},
		{"an empty secret", value(""), true, variables.CodeSecretTooShort, tooShort},
		{"a secret of 7 characters", value("1234567"), true, variables.CodeSecretTooShort, tooShort},
		{"a secret of 7 characters in 14 bytes", value("ééééééé"), true, variables.CodeSecretTooShort, tooShort},
		{"a secret of 7 characters and white space", value("\t 1234567 \n"), true, variables.CodeSecretTooShort, tooShort},
	} {
		_, err := s.Create(ctx, p, variables.NewVariable{Name: "NEW", Secret: tc.secret, Value: tc.value})
		checkError(t, tc.what, err, apperr.Validation, tc.code, tc.detail)
	}

	// A project has one variable of each name, and another project has its
	// own names.
	dbPassword := create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	_, err = s.Create(ctx, p, variables.NewVariable{Name: "DB_PASSWORD", Value: value("another value")})
	checkError(t, "a name that's taken", err, apperr.Conflict, "variable_name_taken", "body.name: is taken")
	create(t, s, owner, other, "DB_PASSWORD", "another project's password", true)

	_, err = s.Create(testworld.As(t.Context(), viewer), p, variables.NewVariable{Name: "NEW", Value: value("x")})
	checkError(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied, "permission: variables.create")
	_, err = s.Create(testworld.As(t.Context(), stranger), p, variables.NewVariable{Name: "NEW", Value: value("x")})
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	list, err := s.List(ctx, p, "", 10, false)
	checkList(t, "List after the refused variables", list, err, dbPassword)
	checkEvents(t, w, p, done(audit.VariableCreated, owner.ID, dbPassword.ID, details("DB_PASSWORD", true, 1)))
}

// A project has up to MaxPerProject variables. Create counts them in the
// transaction that adds one.
func TestLimit(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	// All but one at once. Their values aren't sealed, as nothing opens
	// them.
	now := store.TimeToDB(time.Now())
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for i := range variables.MaxPerProject - 1 {
			_, err := q.CreateVariable(ctx, queries.CreateVariableParams{
				ID: ids.New(), ProjectID: p, Name: fmt.Sprintf("V%04d", i), Value: []byte("not sealed"),
				CreatedAt: now, CreatedBy: owner.ID, UpdatedAt: now, UpdatedBy: owner.ID,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	create(t, s, owner, p, "LAST", "the last one", false)
	_, err = s.Create(ctx, p, variables.NewVariable{Name: "ONE_MORE", Value: value("one more")})
	checkError(t, "a variable past the limit", err, apperr.Validation, "variable_limit_reached")
	checkMessage(t, "a variable past the limit", err, "the project has 1000 variables, the most that it can have")

	// Another project has its own limit, and a deleted variable makes room
	// for another.
	create(t, s, owner, other, "ONE_MORE", "one more", false)
	if err := s.Delete(ctx, p, "LAST"); err != nil {
		t.Fatal(err)
	}
	create(t, s, owner, p, "ONE_MORE", "one more", false)
	if n, err := w.DB.Read().CountVariables(t.Context(), p); err != nil || n != variables.MaxPerProject {
		t.Errorf("the project has %d variables, %v, want %d", n, err, variables.MaxPerProject)
	}
}

func TestUpdate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)
	created := create(t, s, owner, p, "GREETING", "hello", false)

	want, wantValue := created, "hello"
	events := []event{done(audit.VariableCreated, owner.ID, created.ID, details("GREETING", false, 1))}
	for _, step := range []struct {
		what string
		upd  variables.Update
		// change changes the wanted variable and value.
		change func(v *variables.Variable, value *string)
		// fields are those that change, or nil when none do.
		fields []string
	}{
		{"a new description", variables.Update{Description: ptr("Greets the visitors.")},
			func(v *variables.Variable, _ *string) { v.Description = "Greets the visitors." }, []string{"description"}},
		// A new value adds 1 to the version.
		{"a new value", variables.Update{Value: value("hello, world")},
			func(v *variables.Variable, value *string) { v.Version, *value = 2, "hello, world" }, []string{"value"}},
		// An update that changes nothing writes nothing: the stored
		// value, the stored description, a variable that isn't secret
		// kept so, or nothing at all.
		{"the stored fields", variables.Update{
			Description: ptr("Greets the visitors."), Secret: ptr(false), Value: value("hello, world"),
		}, nil, nil},
		{"nothing", variables.Update{}, nil, nil},
		// A value that isn't secret may be empty.
		{"an empty value", variables.Update{Value: value("")},
			func(v *variables.Variable, value *string) { v.Version, *value = 3, "" }, []string{"value"}},
		{"a new value and no description", variables.Update{Description: ptr(""), Value: value("hello again")},
			func(v *variables.Variable, value *string) { v.Description, v.Version, *value = "", 4, "hello again" },
			[]string{"description", "value"}},
		// The secret flag turns on with a new value.
		{"the secret flag with a new value", variables.Update{Secret: ptr(true), Value: value("a secret greeting")},
			func(v *variables.Variable, value *string) { v.Secret, v.Version, *value = true, 5, "a secret greeting" },
			[]string{"secret", "value"}},
		{"the secret flag of a secret variable, with the stored value",
			variables.Update{Secret: ptr(true), Value: value("a secret greeting")}, nil, nil},
		// The white space around a value is part of it.
		{"the stored value with white space around it", variables.Update{Value: value(" a secret greeting ")},
			func(v *variables.Variable, value *string) { v.Version, *value = 6, " a secret greeting " }, []string{"value"}},
	} {
		c.now = c.now.Add(time.Hour)
		got, err := s.Update(ctx, p, "GREETING", step.upd)
		if step.change != nil {
			step.change(&want, &wantValue)
			want.UpdatedAt, want.UpdatedBy = c.now, maintainer.ID
			events = append([]event{done(audit.VariableUpdated, maintainer.ID, created.ID,
				details("GREETING", want.Secret, want.Version, step.fields...))}, events...)
		}
		checkVariable(t, "Update with "+step.what, got, err, want)
		wantGet := want
		if !want.Secret {
			wantGet = withValue(want, wantValue)
		}
		got, err = s.Get(ctx, p, "GREETING", true)
		checkVariable(t, "Get after the update with "+step.what, got, err, wantGet)
		if got := storedValue(t, s, p, "GREETING"); got != wantValue {
			t.Errorf("after the update with %s, the value is %q, want %q", step.what, got, wantValue)
		}
	}

	// The secret flag turns on with the stored value, when it's long
	// enough, which keeps its version.
	token := create(t, s, owner, p, "TOKEN", "a long enough value", false)
	c.now = c.now.Add(time.Hour)
	got, err := s.Update(ctx, p, "TOKEN", variables.Update{Secret: ptr(true)})
	wantToken := token
	wantToken.Secret, wantToken.UpdatedAt, wantToken.UpdatedBy = true, c.now, maintainer.ID
	checkVariable(t, "Update with the secret flag", got, err, wantToken)
	if got := storedValue(t, s, p, "TOKEN"); got != "a long enough value" {
		t.Errorf("the value of the variable that turned secret is %q", got)
	}
	events = append([]event{
		done(audit.VariableUpdated, maintainer.ID, token.ID, details("TOKEN", true, 1, "secret")),
		done(audit.VariableCreated, owner.ID, token.ID, details("TOKEN", false, 1)),
	}, events...)
	checkEvents(t, w, p, events...)
}

func TestUpdateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, stranger := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)
	short := create(t, s, owner, p, "SHORT", "short", false)
	dbPassword := create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)

	// Each field is checked, all at once.
	for _, tc := range []struct {
		what, name string
		upd        variables.Update
		code       string
		details    []string
	}{
		{"every field invalid", "DB_PASSWORD", variables.Update{
			Description: ptr("a\x00b"), Secret: ptr(false), Value: value(strings.Repeat("v", variables.MaxValueBytes+1)),
		}, "validation_failed", []string{"body.description", irreversible, "body.value: is longer than 65536 bytes"}},
		{"the secret flag turned off", "DB_PASSWORD", variables.Update{Secret: ptr(false)},
			"secret_flag_irreversible", []string{irreversible}},
		{"the secret flag turned off with a new value", "DB_PASSWORD",
			variables.Update{Secret: ptr(false), Value: value("a new long value")},
			"secret_flag_irreversible", []string{irreversible}},
		{"a short secret value", "DB_PASSWORD", variables.Update{Value: value("1234567")},
			variables.CodeSecretTooShort, []string{tooShort}},
		{"the secret flag turned on with a short value", "SHORT", variables.Update{Secret: ptr(true)},
			variables.CodeSecretTooShort, []string{storedTooShort}},
		{"the secret flag turned on with a short new value", "SHORT",
			variables.Update{Secret: ptr(true), Value: value(" 1234567 ")}, variables.CodeSecretTooShort, []string{tooShort}},
		{"the secret flag turned on with a short value, and an invalid description", "SHORT",
			variables.Update{Secret: ptr(true), Description: ptr("\x1b[31m")},
			"validation_failed", []string{"body.description", storedTooShort}},
		{"a value that isn't UTF-8", "SHORT", variables.Update{Value: value("caf\xe9")},
			"validation_failed", []string{"body.value: must be valid UTF-8"}},
		{"a value with a NUL byte", "SHORT", variables.Update{Value: value("a\x00b")},
			"validation_failed", []string{"body.value: has a NUL byte"}},
		{"a long description", "SHORT",
			variables.Update{Description: ptr(strings.Repeat("é", projects.MaxDescriptionLength+1))},
			"validation_failed", []string{"body.description: is longer than 10000 characters"}},
	} {
		_, err := s.Update(ctx, p, tc.name, tc.upd)
		checkError(t, tc.what, err, apperr.Validation, tc.code, tc.details...)
	}
	for _, name := range []string{"MISSING", "short", "PATH", "MYLAB_TOKEN", ""} {
		_, err := s.Update(ctx, p, name, variables.Update{Description: ptr("x")})
		checkError(t, fmt.Sprintf("updating %q", name), err, apperr.NotFound, "variable_not_found")
	}
	_, err := s.Update(testworld.As(t.Context(), viewer), p, "SHORT", variables.Update{Description: ptr("x")})
	checkError(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied, "permission: variables.update")
	_, err = s.Update(testworld.As(t.Context(), stranger), p, "SHORT", variables.Update{Description: ptr("x")})
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	// The refused updates changed nothing.
	for _, want := range []variables.Variable{short, dbPassword} {
		got, err := s.Get(ctx, p, want.Name, false)
		checkVariable(t, "Get of "+want.Name+" after the refused updates", got, err, want)
	}
	for name, want := range map[string]string{"SHORT": "short", "DB_PASSWORD": "correct horse battery staple"} {
		if got := storedValue(t, s, p, name); got != want {
			t.Errorf("after the refused updates, the value of %s is %q, want %q", name, got, want)
		}
	}
	checkEvents(t, w, p,
		done(audit.VariableCreated, owner.ID, dbPassword.ID, details("DB_PASSWORD", true, 1)),
		done(audit.VariableCreated, owner.ID, short.ID, details("SHORT", false, 1)),
	)
}

// Updates of a variable are serialized: each one reads what the one before
// it wrote, so none is lost.
func TestConcurrentUpdates(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	create(t, s, owner, p, "COUNTER", "value 0", false)

	const n = 20
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = s.Update(ctx, p, "COUNTER", variables.Update{Value: value(fmt.Sprintf("value %d", i+1))})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, p, "COUNTER", false); err != nil || got.Version != n+1 {
		t.Errorf("after %d updates, the variable is %s, %v, want the version %d", n, describe(got), err, n+1)
	}
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: p, ActionPrefix: "variable.updated"}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, e := range entries {
		var d struct{ Version int64 }
		if err := json.Unmarshal(e.Details, &d); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, strconv.FormatInt(d.Version, 10))
	}
	var want []string
	for v := n + 1; v > 1; v-- {
		want = append(want, strconv.Itoa(v))
	}
	if !slices.Equal(versions, want) {
		t.Errorf("the updates recorded the versions %q, newest first, want %q", versions, want)
	}
}

func TestDelete(t *testing.T) {
	s, w, _, o := newServices(t)
	owner, maintainer, viewer := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), maintainer)
	greeting := create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	dbPassword := create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	if _, err := s.Update(ctx, p, "DB_PASSWORD", variables.Update{Value: value("correct horse battery staple 2")}); err != nil {
		t.Fatal(err)
	}

	err := s.Delete(testworld.As(t.Context(), viewer), p, "DB_PASSWORD")
	checkError(t, "a viewer deleting a variable", err, apperr.Forbidden, rbac.CodePermissionDenied,
		"permission: variables.delete")
	if err := s.Delete(ctx, p, "DB_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Get(ctx, p, "DB_PASSWORD", false)
	checkError(t, "getting the deleted variable", err, apperr.NotFound, "variable_not_found")
	for _, name := range []string{"DB_PASSWORD", "MISSING", "lower", "PATH", ""} {
		err := s.Delete(ctx, p, name)
		checkError(t, fmt.Sprintf("deleting %q", name), err, apperr.NotFound, "variable_not_found")
	}
	list, err := s.List(ctx, p, "", 10, false)
	checkList(t, "List after the deletion", list, err, greeting)
	_, err = s.Resolve(t.Context(), p, []string{"DB_PASSWORD"}, nil)
	checkError(t, "resolving the deleted variable", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: DB_PASSWORD")
	checkMasks(t, "the mask set after the deletion", maskSet(t, s, p), nil, []string{"correct horse battery staple 2"})

	// Its name is free again.
	again := create(t, s, owner, p, "DB_PASSWORD", "a new password", true)
	if again.ID == dbPassword.ID || again.Version != 1 {
		t.Errorf("the variable created again is %s, want a new one", describe(again))
	}
	checkEvents(t, w, p,
		done(audit.VariableCreated, owner.ID, again.ID, details("DB_PASSWORD", true, 1)),
		done(audit.VariableDeleted, maintainer.ID, dbPassword.ID, details("DB_PASSWORD", true, 2)),
		done(audit.VariableUpdated, maintainer.ID, dbPassword.ID, details("DB_PASSWORD", true, 2, "value")),
		done(audit.VariableCreated, owner.ID, dbPassword.ID, details("DB_PASSWORD", true, 1)),
		done(audit.VariableCreated, owner.ID, greeting.ID, details("GREETING", false, 1)),
	)

	// Deleting the project deletes its variables.
	deleteProject(t, o.projects, owner, p)
	if n, err := w.DB.Read().CountVariables(t.Context(), p); err != nil || n != 0 {
		t.Errorf("the deleted project has %d variables, %v", n, err)
	}
}

// Whoever holds variables.read_values in a project reads the values of its
// variables that aren't secret, and nobody reads a secret one.
func TestValues(t *testing.T) {
	s, w, _ := newService(t)
	owner, maintainer, viewer, reader, unreader, stranger := w.User(t), w.User(t), w.User(t), w.User(t), w.User(t), w.User(t)
	onlooker, admin := w.User(t), w.User(t, rbac.AdminRole)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, reader, w.Role(t, rbac.ScopeProject, rbac.VariablesRead, rbac.VariablesReadValues).Name)
	w.Bind(t, p, unreader, w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.VariablesReadValues).Name)
	w.Bind(t, p, onlooker, w.Role(t, rbac.ScopeProject, rbac.ProjectRead).Name)
	dbPassword := create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	greeting := create(t, s, owner, p, "GREETING", "Hello from the lab", false)

	for _, u := range []users.User{owner, maintainer, reader, admin} {
		ctx := testworld.As(t.Context(), u)
		list, err := s.List(ctx, p, "", 10, true)
		checkList(t, "List with the values", list, err, dbPassword, withValue(greeting, "Hello from the lab"))
		got, err := s.Get(ctx, p, "GREETING", true)
		checkVariable(t, "Get of GREETING with the values", got, err, withValue(greeting, "Hello from the lab"))
		got, err = s.Get(ctx, p, "DB_PASSWORD", true)
		checkVariable(t, "Get of DB_PASSWORD with the values", got, err, dbPassword)
		list, err = s.List(ctx, p, "", 10, false)
		checkList(t, "List without the values", list, err, dbPassword, greeting)
	}

	// A viewer reads the variables without their values. variables.read
	// is checked first: whoever lacks it is refused it, with the values or
	// without, even when they lack variables.read_values too.
	asViewer := testworld.As(t.Context(), viewer)
	list, err := s.List(asViewer, p, "", 10, false)
	checkList(t, "the viewer's List", list, err, dbPassword, greeting)
	got, err := s.Get(asViewer, p, "GREETING", false)
	checkVariable(t, "the viewer's Get", got, err, greeting)
	for _, tc := range []struct {
		u          users.User
		values     bool
		permission string
	}{
		{viewer, true, "variables.read_values"},
		{unreader, true, "variables.read"},
		{unreader, false, "variables.read"},
		{onlooker, true, "variables.read"},
		{onlooker, false, "variables.read"},
	} {
		ctx := testworld.As(t.Context(), tc.u)
		_, err := s.List(ctx, p, "", 10, tc.values)
		checkError(t, "List without "+tc.permission, err, apperr.Forbidden, rbac.CodePermissionDenied,
			"permission: "+tc.permission)
		_, err = s.Get(ctx, p, "GREETING", tc.values)
		checkError(t, "Get without "+tc.permission, err, apperr.Forbidden, rbac.CodePermissionDenied,
			"permission: "+tc.permission)
	}
	asStranger := testworld.As(t.Context(), stranger)
	for _, values := range []bool{false, true} {
		_, err := s.List(asStranger, p, "", 10, values)
		checkCode(t, "a stranger's List", err, apperr.NotFound, "project_not_found")
		_, err = s.Get(asStranger, p, "GREETING", values)
		checkCode(t, "a stranger's Get", err, apperr.NotFound, "project_not_found")
	}

	// No variables permission is sensitive: a refusal records no event.
	denied, err := w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthzDenied)}, "", 100)
	if err != nil || len(denied) != 0 {
		t.Errorf("the refusals recorded %d %s events, %v", len(denied), audit.AuthzDenied, err)
	}
}

// A project's variables are its own: another project's are found nowhere
// in it, and nothing finds a name that isn't a variable's.
func TestVisibility(t *testing.T) {
	s, w, _ := newService(t)
	alice, bob := w.User(t), w.User(t)
	a, b := w.Project(t, alice), w.Project(t, bob)
	greeting := create(t, s, alice, a, "GREETING", "Alice's greeting", false)
	bobs := create(t, s, bob, b, "BOBS_SECRET", "Bob's secret value", true)
	asAlice, asBob := testworld.As(t.Context(), alice), testworld.As(t.Context(), bob)

	for _, name := range []string{"BOBS_SECRET", "MISSING", "lower", "1A", "PATH", "MYLAB_TOKEN", ""} {
		_, err := s.Get(asAlice, a, name, false)
		checkError(t, fmt.Sprintf("Get(%q)", name), err, apperr.NotFound, "variable_not_found")
		_, err = s.Update(asAlice, a, name, variables.Update{Description: ptr("stolen")})
		checkError(t, fmt.Sprintf("Update(%q)", name), err, apperr.NotFound, "variable_not_found")
		err = s.Delete(asAlice, a, name)
		checkError(t, fmt.Sprintf("Delete(%q)", name), err, apperr.NotFound, "variable_not_found")
	}
	_, err := s.List(asAlice, b, "", 10, false)
	checkCode(t, "Alice listing the variables of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Get(asAlice, b, "BOBS_SECRET", false)
	checkCode(t, "Alice getting a variable of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Create(asAlice, b, variables.NewVariable{Name: "ALICES", Value: value("Alice's")})
	checkCode(t, "Alice creating a variable in Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Update(asAlice, b, "BOBS_SECRET", variables.Update{Description: ptr("stolen")})
	checkCode(t, "Alice updating a variable of Bob's project", err, apperr.NotFound, "project_not_found")
	err = s.Delete(asAlice, b, "BOBS_SECRET")
	checkCode(t, "Alice deleting a variable of Bob's project", err, apperr.NotFound, "project_not_found")

	list, err := s.List(asAlice, a, "", 10, true)
	checkList(t, "Alice's variables", list, err, withValue(greeting, "Alice's greeting"))
	list, err = s.List(asBob, b, "", 10, false)
	checkList(t, "Bob's variables", list, err, bobs)
	checkMasks(t, "the mask set of Alice's project", maskSet(t, s, a), nil, []string{"Bob's secret value"})
	checkMasks(t, "the mask set of Bob's project", maskSet(t, s, b), []string{"Bob's secret value"}, nil)
}

// A project's variables are listed in the order of their names' bytes, a
// page at a time.
func TestList(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	byName := map[string]variables.Variable{}
	for i, name := range []string{"C_VAR", "_UNDER", "A_VAR", "Z9", "AB", "A1", "B"} {
		byName[name] = create(t, s, owner, p, name, "the value of "+name, i%2 == 0)
	}
	order := []string{"A1", "AB", "A_VAR", "B", "C_VAR", "Z9", "_UNDER"}
	var want, withValues []variables.Variable
	for _, name := range order {
		v := byName[name]
		want = append(want, v)
		if !v.Secret {
			v = withValue(v, "the value of "+name)
		}
		withValues = append(withValues, v)
	}

	for _, tc := range []struct {
		u      users.User
		values bool
		want   []variables.Variable
	}{{viewer, false, want}, {owner, true, withValues}} {
		ctx := testworld.As(t.Context(), tc.u)
		var got []variables.Variable
		after := ""
		for range len(order) {
			page, err := s.List(ctx, p, after, 3, tc.values)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, page...)
			if len(page) < 3 {
				break
			}
			after = page[len(page)-1].Name
		}
		checkList(t, fmt.Sprintf("the pages of 3, with the values %t,", tc.values), got, nil, tc.want...)
	}
	list, err := s.List(testworld.As(t.Context(), viewer), p, "B", 2, false)
	checkList(t, "the page after B", list, err, want[4:6]...)
	list, err = s.List(testworld.As(t.Context(), viewer), p, "_UNDER", 2, false)
	checkList(t, "the page after the last variable", list, err)
}

func TestResolve(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	dbPassword := create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	empty := create(t, s, owner, p, "EMPTY", "", false)
	create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	create(t, s, owner, other, "ELSEWHERE", "another project's value", false)
	greeting, err := s.Update(testworld.As(t.Context(), owner), p, "GREETING", variables.Update{Value: value("Hello again")})
	if err != nil {
		t.Fatal(err)
	}

	// It checks no permission: the context carries no principal. The
	// variables come in the order of their names, each once, and the
	// optional names that are missing are skipped.
	got, err := s.Resolve(t.Context(), p, []string{"GREETING", "DB_PASSWORD", "GREETING"},
		[]string{"EMPTY", "MISSING", "DB_PASSWORD", "ELSEWHERE"})
	checkResolved(t, "Resolve", got, err,
		resolved(dbPassword, "correct horse battery staple"), resolved(empty, ""), resolved(greeting, "Hello again"))
	got, err = s.Resolve(t.Context(), p, nil, []string{"MISSING", "GREETING"})
	checkResolved(t, "Resolve of optional names", got, err, resolved(greeting, "Hello again"))
	got, err = s.Resolve(t.Context(), p, nil, nil)
	checkResolved(t, "Resolve of no names", got, err)

	// The required names that are missing make one error, which lists
	// them in order. A name that's required and optional is required.
	_, err = s.Resolve(t.Context(), p, []string{"X_TWO", "GREETING", "X_ONE"}, []string{"X_THREE", "X_ONE"})
	checkError(t, "two missing names", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: X_ONE", "variables[1].name: X_TWO")
	checkMessage(t, "two missing names", err, "neither the project nor the platform has the variables X_ONE, X_TWO")
	// Another project's variables aren't the project's.
	_, err = s.Resolve(t.Context(), p, []string{"ELSEWHERE"}, nil)
	checkError(t, "another project's variable", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: ELSEWHERE")
	checkMessage(t, "another project's variable", err, "neither the project nor the platform has the variable ELSEWHERE")

	// Any number of names is looked up, in batches: more than SQLite takes
	// in one statement. The variables are created out of the order of their
	// names, which is the result's, in a batch and across batches.
	var names []string
	for i := range 40_000 {
		names = append(names, fmt.Sprintf("B%05d", i))
	}
	batched := map[string]variables.Resolved{}
	for _, name := range []string{"B00499", "B39999", "B00500", "B00000"} {
		batched[name] = resolved(create(t, s, owner, p, name, "the value of "+name, false), "the value of "+name)
	}
	got, err = s.Resolve(t.Context(), p, []string{"B39999", "B00000"}, names)
	checkResolved(t, "Resolve of 40,000 names", got, err,
		batched["B00000"], batched["B00499"], batched["B00500"], batched["B39999"])
	_, err = s.Resolve(t.Context(), p, []string{"B39998", "B00001", "B00500"}, names)
	checkError(t, "two missing names of 40,000", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: B00001", "variables[1].name: B39998")
}

func TestMissing(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	create(t, s, owner, other, "ELSEWHERE", "another project's value", false)

	// It checks no permission: the context carries no principal. The
	// missing names come sorted, each once, and another project's
	// variables aren't the project's.
	got, err := s.Missing(t.Context(), p, []string{"X_TWO", "GREETING", "ELSEWHERE", "X_ONE", "DB_PASSWORD", "X_TWO"})
	if want := []string{"ELSEWHERE", "X_ONE", "X_TWO"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("Missing = %q, %v, want %q", got, err, want)
	}
	for _, names := range [][]string{nil, {"GREETING", "DB_PASSWORD", "GREETING"}} {
		if got, err := s.Missing(t.Context(), p, names); err != nil || len(got) != 0 {
			t.Errorf("Missing(%q) = %q, %v, want none", names, got, err)
		}
	}

	// Any number of names is looked up, in batches, as for Resolve.
	var names []string
	for i := range 40_000 {
		names = append(names, fmt.Sprintf("B%05d", i))
	}
	for _, name := range []string{"B00499", "B39999", "B00500", "B00000"} {
		create(t, s, owner, p, name, "the value of "+name, false)
	}
	got, err = s.Missing(t.Context(), p, names)
	if err != nil || len(got) != len(names)-4 || slices.Contains(got, "B00000") || slices.Contains(got, "B00499") ||
		slices.Contains(got, "B00500") || slices.Contains(got, "B39999") || !slices.IsSorted(got) ||
		got[0] != "B00001" || got[len(got)-1] != "B39998" {
		t.Errorf("Missing of 40,000 names = %d names, %v, want the 39,996 that the project doesn't have, sorted",
			len(got), err)
	}
}

// A project's mask set masks the values of its secret variables, each
// labeled with the variable's name, its registries' passwords and its SSH
// keys' private keys: nothing of its other variables, or of other
// projects.
func TestMaskSet(t *testing.T) {
	s, w, _, o := newServices(t)
	owner := w.User(t)
	p, other, empty := w.Project(t, owner), w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	create(t, s, owner, p, "API_TOKEN", " \t0123456789abcdef\n", true)
	create(t, s, owner, p, "GREETING", "Hello from the lab, in the clear", false)
	// When values are the same, the first one's label masks them: the
	// variables come first, in the order of their names.
	create(t, s, owner, p, "SHARED", "the registry's password, shared", true)
	create(t, s, owner, p, "B_COPY", "the same value twice", true)
	create(t, s, owner, p, "A_COPY", "the same value twice", true)
	for _, r := range []registries.NewRegistry{
		{Name: "lab", URL: "http://registry:5000", Username: "lab", Password: value("the lab registry's password")},
		{Name: "shared", URL: "ghcr.io", Username: "lab", Password: value("the registry's password, shared")},
	} {
		if _, err := o.registries.Create(ctx, p, r); err != nil {
			t.Fatal(err)
		}
	}
	key, err := o.keys.Create(ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pem := strings.TrimSpace(privateKey(t, o.keys, p, key.ID))
	pemLines := strings.Split(pem, "\n")
	// A secret variable's value and a registry's password that are lines of
	// the key: the variables come before the registries, and both before
	// the SSH keys.
	create(t, s, owner, p, "KEY_LINE", pemLines[2], true)
	_, err = o.registries.Create(ctx, p, registries.NewRegistry{
		Name: "key-line", URL: "quay.io", Username: "lab", Password: value(pemLines[3]),
	})
	if err != nil {
		t.Fatal(err)
	}
	create(t, s, owner, other, "ELSEWHERE", "another project's secret", true)
	_, err = o.registries.Create(ctx, other, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: value("another project's password"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// It checks no permission: the context carries no principal.
	set, err := s.MaskSet(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{ //nolint:gosec // G101: made up, for a project that no run uses.
		"db=correct horse battery staple;":   "db=[masked:DB_PASSWORD];",
		"token=0123456789abcdef":             "token=[masked:API_TOKEN]",
		"Hello from the lab, in the clear":   "Hello from the lab, in the clear",
		"the registry's password, shared":    "[masked:SHARED]",
		"the same value twice":               "[masked:A_COPY]",
		"login: the lab registry's password": "login: [masked:registry]",
		pem:                                  "[masked:ssh_key]",
		"a line: " + pemLines[1]:             "a line: [masked:ssh_key]",
		"a line: " + pemLines[2]:             "a line: [masked:KEY_LINE]",
		"a line: " + pemLines[3]:             "a line: [masked:registry]",
		"another project's secret":           "another project's secret",
		"another project's password":         "another project's password",
	} {
		if got := set.MaskString(in); got != want {
			t.Errorf("the mask set masks %q as %q, want %q", in, got, want)
		}
	}

	// A stream masks a value that its writes split.
	var out bytes.Buffer
	stream := redact.NewWriter(&out, set)
	for _, chunk := range []string{"connecting with corr", "ect horse batt", "ery staple, done\n"} {
		if _, err := stream.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "connecting with [masked:DB_PASSWORD], done\n"; got != want {
		t.Errorf("the stream wrote %q, want %q", got, want)
	}

	if set := maskSet(t, s, empty); set.Len() != 0 {
		t.Errorf("the mask set of a project without secrets has %d patterns", set.Len())
	}
}

// A project's mask set is cached until a change to what it holds commits:
// to its variables, its registries or its SSH keys. The next set holds the
// change, and the one that a stream started with stays as it was.
func TestMaskSetCache(t *testing.T) {
	s, w, _, o := newServices(t)
	owner := w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	create(t, s, owner, p, "DB_PASSWORD", "correct horse battery staple", true)
	create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	lab, err := o.registries.Create(ctx, p, registries.NewRegistry{
		Name: "lab", URL: "http://registry:5000", Username: "lab", Password: value("registry password one"),
	})
	if err != nil {
		t.Fatal(err)
	}

	first := maskSet(t, s, p)
	if again := maskSet(t, s, p); again != first || !variables.Cached(s, p) {
		t.Error("the second mask set isn't the cached first one")
	}

	// change commits a change to what the project's mask set holds, checks
	// that the set was dropped, and returns the set from before, which a
	// stream that started then keeps, and the next one.
	change := func(what string, commit func() error) (before, after *redact.Set) {
		t.Helper()
		before = maskSet(t, s, p)
		if err := commit(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if variables.Cached(s, p) {
			t.Errorf("after %s, the project's mask set is still cached", what)
		}
		return before, maskSet(t, s, p)
	}

	before, after := change("a registry's new password", func() error {
		_, err := o.registries.Update(ctx, p, lab.ID, registries.Update{Password: value("registry password two")})
		return err
	})
	checkMasks(t, "the next mask set", after, []string{"registry password two"}, []string{"registry password one"})
	checkMasks(t, "the mask set from before", before, []string{"registry password one"}, []string{"registry password two"})

	var hub registries.Registry
	for _, step := range []struct {
		what   string
		commit func() error
		// masked are values that the next set masks, and unmasked
		// values that it doesn't.
		masked, unmasked []string
	}{
		{"a registry's new name", func() error {
			_, err := o.registries.Update(ctx, p, lab.ID, registries.Update{Name: ptr("lab-2")})
			return err
		}, []string{"registry password two"}, nil},
		{"a new registry", func() (err error) {
			hub, err = o.registries.Create(ctx, p, registries.NewRegistry{
				Name: "hub", URL: "docker.io", Username: "lab", Password: value("registry password three"),
			})
			return err
		}, []string{"registry password two", "registry password three"}, nil},
		{"a deleted registry", func() error { return o.registries.Delete(ctx, p, lab.ID) },
			[]string{"registry password three"}, []string{"registry password two"}},
		{"a new secret variable", func() error {
			_, err := s.Create(ctx, p, variables.NewVariable{Name: "API_TOKEN", Secret: true, Value: value("api token one")})
			return err
		}, []string{"api token one", "correct horse battery staple"}, nil},
		{"a secret variable's new value", func() error {
			_, err := s.Update(ctx, p, "API_TOKEN", variables.Update{Value: value("api token two")})
			return err
		}, []string{"api token two"}, []string{"api token one"}},
		{"a variable turned secret", func() error {
			_, err := s.Update(ctx, p, "GREETING", variables.Update{Secret: ptr(true)})
			return err
		}, []string{"Hello from the lab"}, nil},
		{"a deleted secret variable", func() error { return s.Delete(ctx, p, "DB_PASSWORD") },
			nil, []string{"correct horse battery staple"}},
		{"a new variable that isn't secret", func() error {
			_, err := s.Create(ctx, p, variables.NewVariable{Name: "PLAIN", Value: value("a plain value")})
			return err
		}, []string{"api token two"}, []string{"a plain value"}},
	} {
		_, after := change(step.what, step.commit)
		checkMasks(t, "after "+step.what+", the next mask set", after, step.masked, step.unmasked)
	}

	var deploy sshkeys.Key
	before, after = change("a new SSH key", func() error {
		deploy, err = o.keys.Create(ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true})
		return err
	})
	pem := strings.TrimSpace(privateKey(t, o.keys, p, deploy.ID))
	checkMasks(t, "after a new SSH key, the next mask set", after, []string{pem}, nil)
	checkMasks(t, "the mask set from before the new SSH key", before, nil, []string{pem})
	change("an SSH key's new name", func() error {
		_, err := o.keys.Update(ctx, p, deploy.ID, sshkeys.Update{Name: ptr("deploy-2")})
		return err
	})
	_, after = change("a deleted SSH key", func() error { return o.keys.Delete(ctx, p, deploy.ID) })
	checkMasks(t, "after a deleted SSH key, the next mask set", after, nil, []string{pem})

	// The changes that don't commit, and those that change nothing, leave
	// the set cached, as do the changes to other projects.
	build, err := o.keys.Create(ctx, p, sshkeys.NewKey{Name: "build", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	cached := maskSet(t, s, p)
	for _, step := range []struct {
		what    string
		attempt func() error
		// refused is whether the attempt fails.
		refused bool
	}{
		{"a refused variable", func() error {
			_, err := s.Create(ctx, p, variables.NewVariable{Name: "PATH", Value: value("x")})
			return err
		}, true},
		{"a variable whose name is taken", func() error {
			_, err := s.Create(ctx, p, variables.NewVariable{Name: "PLAIN", Value: value("x")})
			return err
		}, true},
		{"an update that changes nothing", func() error {
			_, err := s.Update(ctx, p, "API_TOKEN", variables.Update{Value: value("api token two"), Secret: ptr(true)})
			return err
		}, false},
		{"a refused update", func() error {
			_, err := s.Update(ctx, p, "API_TOKEN", variables.Update{Secret: ptr(false)})
			return err
		}, true},
		{"a refused deletion", func() error { return s.Delete(ctx, p, "MISSING") }, true},
		{"a registry update that changes nothing", func() error {
			_, err := o.registries.Update(ctx, p, hub.ID, registries.Update{Name: ptr("hub")})
			return err
		}, false},
		{"a refused registry update", func() error {
			_, err := o.registries.Update(ctx, p, lab.ID, registries.Update{Name: ptr("lab-3")})
			return err
		}, true},
		{"a refused registry", func() error {
			_, err := o.registries.Create(ctx, p, registries.NewRegistry{
				Name: "hub", URL: "quay.io", Username: "lab", Password: value("registry password four"),
			})
			return err
		}, true},
		{"an SSH key update that changes nothing", func() error {
			_, err := o.keys.Update(ctx, p, build.ID, sshkeys.Update{Name: ptr("build")})
			return err
		}, false},
		{"a refused SSH key update", func() error {
			_, err := o.keys.Update(ctx, p, deploy.ID, sshkeys.Update{Name: ptr("deploy-3")})
			return err
		}, true},
		{"a variable of another project", func() error {
			_, err := s.Create(ctx, other, variables.NewVariable{Name: "OTHER", Secret: true, Value: value("another secret")})
			return err
		}, false},
		{"a registry of another project", func() error {
			_, err := o.registries.Create(ctx, other, registries.NewRegistry{
				Name: "hub", URL: "docker.io", Username: "lab", Password: value("another password"),
			})
			return err
		}, false},
		{"an SSH key of another project", func() error {
			_, err := o.keys.Create(ctx, other, sshkeys.NewKey{Name: "build", Generate: true})
			return err
		}, false},
	} {
		if err := step.attempt(); (err != nil) != step.refused {
			t.Errorf("%s: %v, want it refused %t", step.what, err, step.refused)
		}
		if !variables.Cached(s, p) || maskSet(t, s, p) != cached {
			t.Errorf("after %s, the project's mask set isn't the cached one", step.what)
			cached = maskSet(t, s, p)
		}
	}
	// Invalidating a project without a set keeps no entry for it.
	if n := variables.Entries(s); n != 1 {
		t.Errorf("the service keeps %d entries, want the project's alone", n)
	}
	s.Invalidate(ids.New())
	if n := variables.Entries(s); n != 1 {
		t.Errorf("after invalidating another project, the service keeps %d entries, want 1", n)
	}

	// A set that was built while a change committed isn't cached: it may
	// lack the change. One built without a change meanwhile is.
	s.Invalidate(p)
	raced, err := variables.MaskSetThen(t.Context(), s, p, func() {
		create(t, s, owner, p, "RACED", "a secret that raced the set", true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if variables.Cached(s, p) {
		t.Error("the mask set built while a change committed is cached")
	}
	checkMasks(t, "the mask set built while a change committed", raced, nil, []string{"a secret that raced the set"})
	checkMasks(t, "the next mask set", maskSet(t, s, p), []string{"a secret that raced the set"}, nil)
	s.Invalidate(p)
	quiet, err := variables.MaskSetThen(t.Context(), s, p, func() {})
	if err != nil || !variables.Cached(s, p) || maskSet(t, s, p) != quiet {
		t.Errorf("the mask set built without a change meanwhile isn't cached, %v", err)
	}

	// A deleted project's entry goes, even while its set is being built.
	maskSet(t, s, other)
	if n := variables.Entries(s); n != 2 {
		t.Errorf("the service keeps %d entries, want 2", n)
	}
	deleteProject(t, o.projects, owner, other)
	if n := variables.Entries(s); n != 1 || variables.Cached(s, other) {
		t.Errorf("after the deletion of a project, the service keeps %d entries, want 1", n)
	}
	s.Invalidate(p)
	if _, err := variables.MaskSetThen(t.Context(), s, p, func() { deleteProject(t, o.projects, owner, p) }); err != nil {
		t.Fatal(err)
	}
	if n := variables.Entries(s); n != 0 {
		t.Errorf("after the deletion of a project while its set was built, the service keeps %d entries", n)
	}
}

// A change drops the project's mask set once it has committed, not before:
// a set built in between would lack the change, and stay cached. Here the
// set is built as each change drops it, and holds the change.
func TestMaskSetDroppedAfterCommit(t *testing.T) {
	s, w, _, o := newServices(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	maskSet(t, s, p)

	// sets are the sets built as the change of the step dropped the
	// project's.
	var sets []*redact.Set
	variables.OnInvalidate(s, func(projectID string) {
		sets = append(sets, maskSet(t, s, projectID))
	})
	for _, step := range []struct {
		what   string
		change func() error
		// masked are values that the set built then masks, and unmasked
		// values that it doesn't.
		masked, unmasked []string
	}{
		{"a new secret variable", func() error {
			_, err := s.Create(ctx, p, variables.NewVariable{
				Name: "DB_PASSWORD", Secret: true, Value: value("correct horse battery staple"),
			})
			return err
		}, []string{"correct horse battery staple"}, nil},
		{"a new value", func() error {
			_, err := s.Update(ctx, p, "DB_PASSWORD", variables.Update{Value: value("correct horse battery staple 2")})
			return err
		}, []string{"correct horse battery staple 2"}, []string{"correct horse battery staple"}},
		{"a variable turned secret", func() error {
			_, err := s.Update(ctx, p, "GREETING", variables.Update{Secret: ptr(true)})
			return err
		}, []string{"Hello from the lab"}, nil},
		{"a deletion", func() error { return s.Delete(ctx, p, "DB_PASSWORD") },
			[]string{"Hello from the lab"}, []string{"correct horse battery staple 2"}},
		{"a new registry", func() error {
			_, err := o.registries.Create(ctx, p, registries.NewRegistry{
				Name: "lab", URL: "http://registry:5000", Username: "lab", Password: value("registry password"),
			})
			return err
		}, []string{"registry password"}, nil},
	} {
		sets = nil
		if err := step.change(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if len(sets) != 1 {
			t.Fatalf("%s dropped the mask set %d times, want once", step.what, len(sets))
		}
		checkMasks(t, "the set built as "+step.what+" dropped the project's", sets[0], step.masked, step.unmasked)
		if !variables.Cached(s, p) || maskSet(t, s, p) != sets[0] {
			t.Errorf("after %s, the cached set isn't the one built as it dropped the project's", step.what)
		}
	}
}

// The database never holds a value in the clear, secret or not. Each is
// sealed for its own row, where alone it opens.
func TestValuesSealed(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	values := []string{
		"correct horse battery staple", "Hello from the lab, in the clear", "the first token value",
		"the second token value", "the first plain value", "the second plain value",
	}
	create(t, s, owner, a, "DB_PASSWORD", values[0], true)
	create(t, s, owner, b, "GREETING", values[1], false)
	create(t, s, owner, a, "TOKEN", values[2], true)
	create(t, s, owner, a, "PLAIN", values[4], false)
	for name, v := range map[string]string{"TOKEN": values[3], "PLAIN": values[5]} {
		if _, err := s.Update(ctx, a, name, variables.Update{Value: value(v)}); err != nil {
			t.Fatal(err)
		}
	}
	files := databaseFiles(t, w)
	for _, v := range values {
		if bytes.Contains(files, []byte(v)) {
			t.Errorf("the database's files hold %q", v)
		}
	}

	// A sealed value moved to another row, of its project or of another,
	// doesn't open there.
	for _, tc := range []struct {
		from, name, to string
	}{{a, "DB_PASSWORD", a}, {b, "GREETING", w.Project(t, owner)}} {
		row, err := w.DB.Read().GetVariable(t.Context(), queries.GetVariableParams{ProjectID: tc.from, Name: tc.name})
		if err != nil {
			t.Fatal(err)
		}
		err = w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateVariable(ctx, queries.CreateVariableParams{
				ID: ids.New(), ProjectID: tc.to, Name: "MOVED", Description: row.Description, Secret: row.Secret,
				Value: row.Value, CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy, UpdatedAt: row.UpdatedAt,
				UpdatedBy: row.UpdatedBy,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Resolve(t.Context(), tc.to, []string{"MOVED"}, nil); !errors.Is(err, encryption.ErrCannotOpen) {
			t.Errorf("resolving the value of %s in another row: %v, want %v", tc.name, err, encryption.ErrCannotOpen)
		}
		if row.Secret == 1 {
			if _, err := s.MaskSet(t.Context(), tc.to); !errors.Is(err, encryption.ErrCannotOpen) {
				t.Errorf("the mask set with the value of %s in another row: %v, want %v", tc.name, err,
					encryption.ErrCannotOpen)
			}
		} else {
			if _, err := s.Get(ctx, tc.to, "MOVED", true); !errors.Is(err, encryption.ErrCannotOpen) {
				t.Errorf("getting the value of %s in another row: %v, want %v", tc.name, err, encryption.ErrCannotOpen)
			}
		}
	}
}

// The database itself keeps each name in the form of NamePattern, each
// secret flag 0 or 1, and each version from 1, whatever the service checks
// first.
func TestColumnsChecked(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	create(t, s, owner, p, "GREETING", "Hello from the lab", false)
	now := store.TimeToDB(time.Now())
	insert := func(name string, secretFlag int64) error {
		return w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateVariable(ctx, queries.CreateVariableParams{
				ID: ids.New(), ProjectID: p, Name: name, Secret: secretFlag, Value: []byte("not sealed"),
				CreatedAt: now, CreatedBy: owner.ID, UpdatedAt: now, UpdatedBy: owner.ID,
			})
			return err
		})
	}
	checkViolation := func(what string, err error) {
		t.Helper()
		if serr, ok := errors.AsType[*sqlite.Error](err); !ok || serr.Code() != sqlite3.SQLITE_CONSTRAINT_CHECK {
			t.Errorf("%s: %v, want the violation of a CHECK", what, err)
		}
	}

	for _, name := range []string{"", "greeting", "1GREETING", "GREETING-2", "GREETING 2", "É", "GREETING\n",
		strings.Repeat("A", 129)} {
		checkViolation(fmt.Sprintf("the name %q", name), insert(name, 0))
	}
	for _, name := range []string{"_", "A_9", strings.Repeat("Z", 128)} {
		if err := insert(name, 1); err != nil {
			t.Errorf("the name %q: %v", name, err)
		}
	}
	checkViolation("the secret flag 2", insert("TWO", 2))
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetVariable(ctx, queries.GetVariableParams{ProjectID: p, Name: "GREETING"})
		if err != nil {
			return err
		}
		_, err = q.UpdateVariable(ctx, queries.UpdateVariableParams{
			Description: row.Description, Secret: row.Secret, Value: row.Value, Version: 0,
			UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, ProjectID: p, ID: row.ID,
		})
		return err
	})
	checkViolation("the version 0", err)
}
