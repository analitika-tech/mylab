package platformvariables_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// env is a Service of the platform variables of a new world, its clock, the
// projects' variables, and an admin, with their context.
type env struct {
	t       *testing.T
	s       *platformvariables.Service
	vars    *variables.Service
	w       *testworld.World
	c       *clock
	adminID string
	admin   context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	e := &env{
		t: t, w: w, vars: vars, s: platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars),
		c: &clock{store.TimeFromDB(1_767_225_600_000)},
	}
	platformvariables.SetNow(e.s, e.c.Now)
	admin := w.User(t, rbac.AdminRole)
	e.adminID, e.admin = admin.ID, testworld.As(t.Context(), admin)
	return e
}

func value(v string) secret.Value { return secret.New([]byte(v)) }

// create creates a platform variable as the admin.
func (e *env) create(name, v string, isSecret bool) variables.Variable {
	e.t.Helper()
	created, err := e.s.Create(e.admin, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: name, Secret: isSecret, Value: value(v)}})
	if err != nil {
		e.t.Fatalf("creating the variable %s: %v", name, err)
	}
	return created
}

// createOwn creates a variable of the project, as the user.
func (e *env) createOwn(u users.User, projectID, name, v string) {
	e.t.Helper()
	_, err := e.vars.Create(testworld.As(e.t.Context(), u), projectID, variables.NewVariable{Name: name, Value: value(v)})
	if err != nil {
		e.t.Fatalf("creating the project's variable %s: %v", name, err)
	}
}

// with returns v with the value.
func with(v variables.Variable, value string) variables.Variable {
	v.Value = &value
	return v
}

// check fails the test unless got and err are want and nil.
func check[T any](t *testing.T, what string, got T, err error, want T) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %+v, %v, want %+v", what, got, err, want)
	}
}

// checkEvents fails the test unless the platform_variable.* events are the
// wanted ones, oldest first: "<change> <details>". Each is the admin's,
// about the variable with the ID, and the platform's: in no project.
func (e *env) checkEvents(id string, want ...string) {
	e.t.Helper()
	entries, err := e.w.Audit.List(e.t.Context(), audit.Filter{ActionPrefix: "platform_variable."}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	got := []string{}
	for _, en := range slices.Backward(entries) {
		var v any
		if err := json.Unmarshal(en.Details, &v); err != nil {
			e.t.Fatal(err)
		}
		canonical, _ := json.Marshal(v)
		if en.Outcome != audit.Success || en.Actor.ID != e.adminID || en.ProjectID != "" ||
			en.TargetType != "platform_variable" || en.TargetID != id {
			e.t.Errorf("the event %+v isn't the admin's about the platform variable %s", en, id)
		}
		got = append(got, strings.TrimPrefix(string(en.Action), "platform_variable.")+" "+string(canonical))
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("the events are:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// checkError fails the test unless err is the application error with the
// code and the details, each "location: message".
func checkError(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	var got []string
	for _, d := range e.Details {
		got = append(got, d.Location+": "+d.Message)
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s: the details of %s are %q, want %q", what, code, got, details)
	}
}

// An admin creates, changes and deletes a platform variable, by the rules of
// a project's, and each change is recorded, never with a value.
func TestLifecycle(t *testing.T) {
	e := newEnv(t)
	created, err := e.s.Create(e.admin, platformvariables.NewVariable{NewVariable: variables.NewVariable{
		Name: "API_TOKEN", Description: "The provider's.", Value: value("token one"),
	}})
	want := variables.Variable{
		ID: created.ID, Name: "API_TOKEN", Description: "The provider's.", Scope: variables.EveryProject, Version: 1,
		CreatedAt: e.c.now, CreatedBy: e.adminID, UpdatedAt: e.c.now, UpdatedBy: e.adminID,
	}
	check(t, "Create", created, err, want)
	if !ids.Valid(created.ID) {
		t.Errorf("the ID is %q", created.ID)
	}
	got, err := e.s.Get(e.admin, "API_TOKEN", false)
	check(t, "Get", got, err, want)
	got, err = e.s.Get(e.admin, "API_TOKEN", true)
	check(t, "Get with the value", got, err, with(want, "token one"))

	// Each step is an hour after the one before.
	scoped := func(what string, upd platformvariables.Update, change func(*variables.Variable)) {
		t.Helper()
		e.c.now = e.c.now.Add(time.Hour)
		if change != nil {
			change(&want)
			want.UpdatedAt = e.c.now
		}
		got, err := e.s.Update(e.admin, "API_TOKEN", upd)
		check(t, what, got, err, want)
	}
	step := func(what string, upd variables.Update, change func(*variables.Variable)) {
		t.Helper()
		scoped(what, platformvariables.Update{Update: upd}, change)
	}
	step("the same value", variables.Update{Value: value("token one"), Description: new("The provider's.")}, nil)
	step("a new value", variables.Update{Value: value("token two")}, func(v *variables.Variable) { v.Version = 2 })
	step("a new description", variables.Update{Description: new("")}, func(v *variables.Variable) { v.Description = "" })
	step("the secret flag", variables.Update{Secret: new(true)}, func(v *variables.Variable) { v.Secret = true })
	step("a new secret value", variables.Update{Value: value("token three")}, func(v *variables.Variable) { v.Version = 3 })
	// The scope changes either way, and the same scope is no change
	// (RES-10).
	scoped("the platform playbooks' scope", platformvariables.Update{Scope: new(variables.PlatformPlaybooks)},
		func(v *variables.Variable) { v.Scope = variables.PlatformPlaybooks })
	scoped("the same scope", platformvariables.Update{Scope: new(variables.PlatformPlaybooks)}, nil)
	scoped("every project's scope", platformvariables.Update{Scope: new(variables.EveryProject)},
		func(v *variables.Variable) { v.Scope = variables.EveryProject })
	// A secret value is returned to no one.
	got, err = e.s.Get(e.admin, "API_TOKEN", true)
	check(t, "Get of the secret one with the value", got, err, want)
	list, err := e.s.List(e.admin, "", 10, true)
	check(t, "List of the secret one with the values", list, err, []variables.Variable{want})

	if err := e.s.Delete(e.admin, "API_TOKEN"); err != nil {
		t.Fatal(err)
	}
	_, getErr := e.s.Get(e.admin, "API_TOKEN", false)
	_, updateErr := e.s.Update(e.admin, "API_TOKEN", platformvariables.Update{Update: variables.Update{Description: new("x")}})
	for what, err := range map[string]error{"Get": getErr, "Update": updateErr, "Delete": e.s.Delete(e.admin, "API_TOKEN")} {
		checkError(t, what+" of the deleted variable", err, apperr.NotFound, "variable_not_found")
	}
	e.checkEvents(created.ID,
		`created {"name":"API_TOKEN","scope":"every_project","secret":false,"version":1}`,
		`updated {"fields":["value"],"name":"API_TOKEN","scope":"every_project","secret":false,"version":2}`,
		`updated {"fields":["description"],"name":"API_TOKEN","scope":"every_project","secret":false,"version":2}`,
		`updated {"fields":["secret"],"name":"API_TOKEN","scope":"every_project","secret":true,"version":2}`,
		`updated {"fields":["value"],"name":"API_TOKEN","scope":"every_project","secret":true,"version":3}`,
		`updated {"fields":["scope"],"name":"API_TOKEN","scope":"platform_playbooks","secret":true,"version":3}`,
		`updated {"fields":["scope"],"name":"API_TOKEN","scope":"every_project","secret":true,"version":3}`,
		`deleted {"name":"API_TOKEN","scope":"every_project","secret":true,"version":3}`)
}

// The rules are a project's variables', with their codes. A name is unique
// among the platform's, and may be a project's.
func TestRefused(t *testing.T) {
	e := newEnv(t)
	owner := e.w.User(t)
	p := e.w.Project(t, owner)
	e.createOwn(owner, p, "SMTP_HOST", "the project's")
	e.create("SMTP_HOST", "short", false)
	e.create("API_TOKEN", "the platform's token", true)
	// The other way around, the project can create one of the platform's.
	e.createOwn(owner, p, "API_TOKEN", "the project's")

	const badName = "body.name: must be 1 to 128 upper-case letters, digits and underscores, not starting with a digit"
	const tooShort = "body.value: is shorter than 8 characters, without the white space around it"
	for _, tc := range []struct {
		what    string
		nv      variables.NewVariable
		kind    apperr.Kind
		code    string
		details []string
	}{
		{"a taken name", variables.NewVariable{Name: "SMTP_HOST", Value: value("x")}, apperr.Conflict, "variable_name_taken",
			[]string{"body.name: is taken"}},
		{"a reserved name", variables.NewVariable{Name: "DOCKER_HOST", Value: value("x")}, apperr.Validation,
			"variable_name_reserved", []string{"body.name: is reserved"}},
		{"a name and no value", variables.NewVariable{Name: "smtp"}, apperr.Validation, "validation_failed",
			[]string{badName, "body.value: is required"}},
		{"a short secret", variables.NewVariable{Name: "S", Secret: true, Value: value(" 1234567 ")}, apperr.Validation,
			"secret_too_short", []string{tooShort}},
		{"a long value", variables.NewVariable{Name: "S", Value: value(strings.Repeat("x", 65537))}, apperr.Validation,
			"validation_failed", []string{"body.value: is longer than 65536 bytes"}},
	} {
		_, err := e.s.Create(e.admin, platformvariables.NewVariable{NewVariable: tc.nv})
		checkError(t, tc.what, err, tc.kind, tc.code, tc.details...)
	}
	_, err := e.s.Update(e.admin, "API_TOKEN", platformvariables.Update{Update: variables.Update{Secret: new(false)}})
	checkError(t, "the secret flag off", err, apperr.Validation, "secret_flag_irreversible", "body.secret: can't be turned off")
	_, err = e.s.Update(e.admin, "API_TOKEN", platformvariables.Update{Update: variables.Update{Value: value("short")}})
	checkError(t, "a short new value of a secret", err, apperr.Validation, "secret_too_short", tooShort)
	_, err = e.s.Update(e.admin, "SMTP_HOST", platformvariables.Update{Update: variables.Update{Secret: new(true)}})
	checkError(t, "the secret flag on a short value", err, apperr.Validation, "secret_too_short", "body.secret: can't be turned on "+
		"while the value is shorter than 8 characters, without the white space around it: give a longer one with it")

	// A scope is one of the two, on create and on update (RES-10).
	const badScope = "body.scope: must be every_project or platform_playbooks"
	_, err = e.s.Create(e.admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "SCOPED", Value: value("x")}, Scope: "projects"})
	checkError(t, "an unknown scope", err, apperr.Validation, "validation_failed", badScope)
	_, err = e.s.Create(e.admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "smtp", Value: value("x")}, Scope: "projects"})
	checkError(t, "a bad name and an unknown scope", err, apperr.Validation, "validation_failed", badName, badScope)
	_, err = e.s.Update(e.admin, "SMTP_HOST", platformvariables.Update{Scope: new(variables.PlatformScope("none"))})
	checkError(t, "an update to an unknown scope", err, apperr.Validation, "validation_failed", badScope)
}

// The platform has at most 1,000 variables, whatever the projects have.
func TestLimit(t *testing.T) {
	e := newEnv(t)
	owner := e.w.User(t)
	e.createOwn(owner, e.w.Project(t, owner), "OWN", "the project's")
	now := store.TimeToDB(e.c.now)
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for i := range platformvariables.MaxVariables - 1 {
			if _, err := q.CreatePlatformVariable(ctx, queries.CreatePlatformVariableParams{
				ID: ids.New(), Name: fmt.Sprintf("V%d", i), Scope: string(variables.EveryProject), Value: []byte("not sealed"),
				CreatedAt: now, CreatedBy: e.adminID, UpdatedAt: now, UpdatedBy: e.adminID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e.create("THE_LAST", "fits", false)
	_, err = e.s.Create(e.admin, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: "ONE_MORE", Value: value("x")}})
	checkError(t, "the 1,001st variable", err, apperr.Validation, "variable_limit_reached")
	if err := e.s.Delete(e.admin, "V0"); err != nil {
		t.Fatal(err)
	}
	e.create("ONE_MORE", "fits again", false)
}

// Only an admin reads or changes platform variables, however many of the
// other roles a user holds, and no custom role can give it to them. The
// denials are recorded.
func TestPermissions(t *testing.T) {
	e := newEnv(t)
	v := e.create("API_TOKEN", "the platform's token", true)
	owner := e.w.User(t, rbac.ProjectCreatorRole)
	e.w.Project(t, owner)
	for _, u := range []users.User{owner, e.w.User(t)} {
		ctx := testworld.As(t.Context(), u)
		_, listErr := e.s.List(ctx, "", 10, false)
		_, getErr := e.s.Get(ctx, "API_TOKEN", false)
		_, createErr := e.s.Create(ctx, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: "NEW", Value: value("x")}})
		_, updateErr := e.s.Update(ctx, "API_TOKEN", platformvariables.Update{Update: variables.Update{Description: new("x")}})
		for what, err := range map[string]error{
			"List": listErr, "Get": getErr, "Create": createErr, "Update": updateErr, "Delete": e.s.Delete(ctx, "API_TOKEN"),
		} {
			checkError(t, what+" by a user who isn't an admin", err, apperr.Forbidden, rbac.CodePermissionDenied,
				"permission: platform_variables.manage")
		}
	}
	denied, err := e.w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthzDenied)}, "", 100)
	if err != nil || len(denied) != 10 {
		t.Errorf("%d denials are recorded, %v, want 10", len(denied), err)
	}
	_, err = e.w.RBAC.CreateRole(e.admin, rbac.RoleSpec{
		Name: "keeper", Scope: rbac.ScopePlatform, Permissions: []rbac.Permission{rbac.PlatformVariablesManage},
	})
	checkError(t, "a custom role with platform_variables.manage", err, apperr.Validation, rbac.CodePermissionRestricted,
		"body.permissions[0]: platform_variables.manage belongs to the built-in admin role only")
	got, err := e.s.Get(e.admin, "API_TOKEN", false)
	check(t, "Get after the denied changes", got, err, v)
}

// In a project, a reader of its variables lists the platform's, by pages, in
// the order of their names, each with whether the project overrides it. The
// values take variables.read_values, and a secret one is never returned.
func TestListInProject(t *testing.T) {
	e := newEnv(t)
	owner, viewer, outsider := e.w.User(t), e.w.User(t), e.w.User(t)
	a, b := e.w.Project(t, owner), e.w.Project(t, owner)
	e.w.Bind(t, a, viewer, rbac.ViewerRole)
	host := e.create("SMTP_HOST", "smtp.platform.test", false)
	token := e.create("API_TOKEN", "the platform's token", true)
	color := e.create("COLOR", "blue", false)
	e.createOwn(owner, a, "SMTP_HOST", "a's")
	e.createOwn(owner, a, "ONLY_A", "a's alone")
	e.createOwn(owner, b, "COLOR", "b's")

	in := func(v variables.Variable, overridden bool) platformvariables.InProject {
		return platformvariables.InProject{Variable: v, Overridden: overridden}
	}
	ownerCtx, viewerCtx := testworld.As(t.Context(), owner), testworld.As(t.Context(), viewer)
	list, err := e.s.ListInProject(viewerCtx, a, "", 10, false)
	check(t, "a's list", list, err, []platformvariables.InProject{in(token, false), in(color, false), in(host, true)})
	list, err = e.s.ListInProject(ownerCtx, b, "", 10, true)
	check(t, "b's list, with the values", list, err, []platformvariables.InProject{
		in(token, false), in(with(color, "blue"), true), in(with(host, "smtp.platform.test"), false),
	})
	list, err = e.s.ListInProject(viewerCtx, a, "API_TOKEN", 1, false)
	check(t, "the page after API_TOKEN", list, err, []platformvariables.InProject{in(color, false)})

	_, err = e.s.ListInProject(viewerCtx, a, "", 10, true)
	checkError(t, "the values, to a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied, "permission: variables.read_values")
	_, err = e.s.ListInProject(testworld.As(t.Context(), outsider), a, "", 10, false)
	if !errors.Is(err, rbac.ErrProjectNotFound) {
		t.Errorf("the list, to an outsider: %v, want %v", err, rbac.ErrProjectNotFound)
	}
}

// The database never holds a value in the clear, secret or not. Each is
// sealed with the platform's DEK for its own row, where alone it opens: not
// in another row of the platform, nor as a project's.
func TestValuesSealed(t *testing.T) {
	e := newEnv(t)
	owner := e.w.User(t)
	p := e.w.Project(t, owner)
	values := []string{"the platform's first token", "the platform's second token", "the platform's plain host", "another plain host"}
	e.create("API_TOKEN", values[0], true)
	e.create("SMTP_HOST", values[2], false)
	for name, v := range map[string]string{"API_TOKEN": values[1], "SMTP_HOST": values[3]} {
		if _, err := e.s.Update(e.admin, name, platformvariables.Update{Update: variables.Update{Value: value(v)}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		raw, err := os.ReadFile(e.w.DB.Path() + suffix) //nolint:gosec // G304: the test's own database.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, v := range values {
			if bytes.Contains(raw, []byte(v)) {
				t.Errorf("the database's file %q holds %q", suffix, v)
			}
		}
	}

	row, err := e.w.DB.Read().GetPlatformVariable(t.Context(), "SMTP_HOST")
	if err != nil {
		t.Fatal(err)
	}
	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreatePlatformVariable(ctx, queries.CreatePlatformVariableParams{
			ID: ids.New(), Name: "MOVED", Scope: string(variables.EveryProject), Value: row.Value, CreatedAt: 1,
			CreatedBy: owner.ID, UpdatedAt: 1, UpdatedBy: owner.ID,
		})
		if err != nil {
			return err
		}
		_, err = q.CreateVariable(ctx, queries.CreateVariableParams{
			ID: row.ID, ProjectID: p, Name: "MOVED", Value: row.Value, CreatedAt: 1, CreatedBy: owner.ID, UpdatedAt: 1,
			UpdatedBy: owner.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	_, getErr := e.s.Get(e.admin, "MOVED", true)
	_, resolveErr := e.vars.Resolve(t.Context(), p, []string{"MOVED"}, nil)
	for what, err := range map[string]error{"another row": getErr, "a project's variable": resolveErr} {
		if !errors.Is(err, encryption.ErrCannotOpen) {
			t.Errorf("the value moved to %s: %v, want %v", what, err, encryption.ErrCannotOpen)
		}
	}
}
