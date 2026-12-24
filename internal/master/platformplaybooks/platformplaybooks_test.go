package platformplaybooks_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

// The playbooks of the tests.
const (
	// createVM runs on the master alone, and references PVE_TOKEN.
	createVM = "- hosts: localhost\n  tasks:\n    - ansible.builtin.uri:\n        url: https://pve.lab.test:8006\n" +
		"        headers: {Authorization: \"{{ mylab_vars.PVE_TOKEN }}\"}\n"
	// ping runs on the project's servers.
	ping = "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"
	// prompts can't run: a run has no terminal.
	prompts = "- hosts: localhost\n  vars_prompt: []\n"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// env is a Service of the platform playbooks of a new world, its clock, and
// the contexts of an admin and of a user without a role.
type env struct {
	t               *testing.T
	s               *platformplaybooks.Service
	w               *testworld.World
	c               *clock
	adminID, userID string
	admin, user     context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	e := &env{t: t, w: w, s: platformplaybooks.New(w.DB, w.RBAC, w.Audit), c: &clock{store.TimeFromDB(1_767_225_600_000)}}
	platformplaybooks.SetNow(e.s, e.c.Now)
	admin, user := w.User(t, rbac.AdminRole), w.User(t)
	e.adminID, e.userID = admin.ID, user.ID
	e.admin, e.user = testworld.As(t.Context(), admin), testworld.As(t.Context(), user)
	return e
}

// create creates a platform playbook as the admin.
func (e *env) create(name, content string) platformplaybooks.Playbook {
	e.t.Helper()
	p, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: name, Content: content})
	if err != nil {
		e.t.Fatalf("creating the playbook %s: %v", name, err)
	}
	return p
}

// check fails the test unless got and err are want and nil, and Get returns
// want to every signed-in user.
func (e *env) check(what string, got platformplaybooks.Playbook, err error, want platformplaybooks.Playbook) {
	e.t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		e.t.Errorf("%s = %+v, %v, want %+v", what, got, err, want)
	}
	if got, err := e.s.Get(e.user, want.ID); err != nil || !reflect.DeepEqual(got, want) {
		e.t.Errorf("Get after %s = %+v, %v, want %+v", what, got, err, want)
	}
}

// events returns the platform_playbook.* events, oldest first, each as a
// line. They're the platform's: none is a project's.
func (e *env) events() []string {
	e.t.Helper()
	entries, err := e.w.Audit.List(e.t.Context(), audit.Filter{ActionPrefix: "platform_playbook."}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	lines := []string{}
	for _, en := range slices.Backward(entries) {
		var v any
		if err := json.Unmarshal(en.Details, &v); err != nil {
			e.t.Fatal(err)
		}
		canonical, _ := json.Marshal(v)
		lines = append(lines, fmt.Sprintf("%s %s by %s in %q on %s:%s %s", en.Action, en.Outcome, en.Actor.ID, en.ProjectID,
			en.TargetType, en.TargetID, canonical))
	}
	return lines
}

// checkEvents fails the test unless the events are the wanted ones.
func (e *env) checkEvents(want ...string) {
	e.t.Helper()
	if got := e.events(); !slices.Equal(got, want) {
		e.t.Errorf("the events are:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// event returns the line of an event about the playbook, by the admin.
func (e *env) event(change, id, details string) string {
	return fmt.Sprintf(`platform_playbook.%s success by %s in "" on platform_playbook:%s %s`, change, e.adminID, id, details)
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

func hash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// An admin creates, changes and deletes a platform playbook, which every
// signed-in user reads.
func TestLifecycle(t *testing.T) {
	e := newEnv(t)
	got, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: " Create a VM\n", Description: "On **Proxmox**.", Content: createVM})
	want := platformplaybooks.Playbook{
		ID: got.ID, Name: "Create a VM", Description: "On **Proxmox**.", Content: createVM, ContentHash: hash(createVM),
		Version: 1, VariablesReferenced: []string{"PVE_TOKEN"}, NeedsServers: false,
		CreatedAt: e.c.now, CreatedBy: e.adminID, UpdatedAt: e.c.now, UpdatedBy: e.adminID,
	}
	e.check("Create", got, err, want)
	if !ids.Valid(got.ID) {
		t.Errorf("the playbook's ID %q isn't valid", got.ID)
	}
	events := []string{e.event("created", want.ID, `{"name":"Create a VM","version":1}`)}

	for _, step := range []struct {
		what   string
		upd    platformplaybooks.Update
		change func(p *platformplaybooks.Playbook)
		// fields are those that change, in JSON, or "" when none do.
		fields string
	}{
		{"new content", platformplaybooks.Update{Content: new(ping)}, func(p *platformplaybooks.Playbook) {
			p.Content, p.ContentHash, p.Version = ping, hash(ping), 2
			p.VariablesReferenced, p.NeedsServers = []string{}, true
		}, `["content"]`},
		// An update that changes nothing writes nothing.
		{"the stored fields", platformplaybooks.Update{Name: new("Create a VM "), Description: new("On **Proxmox**."), Content: new(ping)}, nil, ""},
		{"a new name and description", platformplaybooks.Update{Name: new("Ping"), Description: new("")}, func(p *platformplaybooks.Playbook) {
			p.Name, p.Description = "Ping", ""
		}, `["name","description"]`},
	} {
		e.c.now = e.c.now.Add(time.Hour)
		got, err := e.s.Update(e.admin, want.ID, step.upd)
		if step.change != nil {
			step.change(&want)
			want.UpdatedAt = e.c.now
			events = append(events, e.event("updated", want.ID,
				fmt.Sprintf(`{"fields":%s,"name":%q,"version":%d}`, step.fields, want.Name, want.Version)))
		}
		e.check("Update with "+step.what, got, err, want)
	}

	if err := e.s.Delete(e.admin, want.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Get(e.user, want.ID)
	checkError(t, "Get of the deleted playbook", err, apperr.NotFound, "playbook_not_found")
	checkError(t, "Delete of the deleted playbook", e.s.Delete(e.admin, want.ID), apperr.NotFound, "playbook_not_found")
	e.checkEvents(append(events, e.event("deleted", want.ID, `{"name":"Ping","version":2}`))...)
}

// The limits, the names and the validation are those of a project's
// playbook, besides what may run on the master.
func TestRefused(t *testing.T) {
	e := newEnv(t)
	taken, other := e.create("Taken", createVM), e.create("Other", ping)
	tooLong := ping + "#" + strings.Repeat("x", playbooks.MaxContentBytes)
	const longDetail = "body.content: is longer than 1048576 bytes"

	for _, tc := range []struct {
		what                       string
		name, description, content string
		kind                       apperr.Kind
		code                       string
		details                    []string
	}{
		{"every field invalid", "\t", "a\x00b", tooLong, apperr.Validation, "validation_failed", []string{"body.name: is empty",
			"body.description: has a control character other than a tab or a line break", longDetail}},
		{"a long name", strings.Repeat("é", projects.MaxNameLength+1), "", prompts, apperr.Validation, "validation_failed",
			[]string{"body.name: is longer than 100 characters"}},
		{"content that can't run", "New", "", prompts, apperr.Validation, "playbook_invalid",
			[]string{"content[0].vars_prompt: prompts for variables, which runs can't answer, since they have no terminal: " +
				"use the project's variables"}},
		{"a name that's taken", " Taken", "", ping, apperr.Conflict, "playbook_name_taken", []string{"body.name: is taken"}},
	} {
		_, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: tc.name, Description: tc.description, Content: tc.content})
		checkError(t, "Create with "+tc.what, err, tc.kind, tc.code, tc.details...)
		_, err = e.s.Update(e.admin, other.ID, platformplaybooks.Update{Name: &tc.name, Description: &tc.description, Content: &tc.content})
		checkError(t, "Update with "+tc.what, err, tc.kind, tc.code, tc.details...)
	}
	for _, id := range []string{ids.New(), "not an ID", ""} {
		_, err := e.s.Update(e.admin, id, platformplaybooks.Update{Name: new("x")})
		checkError(t, fmt.Sprintf("Update of %q", id), err, apperr.NotFound, "playbook_not_found")
	}

	e.check("the refused changes", taken, nil, taken)
	e.check("the refused changes", other, nil, other)
	e.checkEvents(e.event("created", taken.ID, `{"name":"Taken","version":1}`), e.event("created", other.ID, `{"name":"Other","version":1}`))
}

// Validate reports what saving would refuse, and saves nothing.
func TestValidate(t *testing.T) {
	e := newEnv(t)
	r, err := e.s.Validate(e.admin, createVM)
	if err != nil || !r.Valid() || r.NeedsServers || !slices.Equal(r.Variables(), []string{"PVE_TOKEN"}) {
		t.Errorf("Validate of a playbook for the master = %+v, %v, want a valid one that needs no servers", r, err)
	}
	r, err = e.s.Validate(e.admin, prompts)
	if err != nil || len(r.Errors) != 1 || r.Errors[0].Line != 2 || r.Errors[0].Column != 3 {
		t.Errorf("Validate of a playbook that prompts = %+v, %v, want an error at 2:3", r, err)
	}
	_, err = e.s.Validate(e.admin, strings.Repeat("#", playbooks.MaxContentBytes+1))
	checkError(t, "Validate of content that's too long", err, apperr.Validation, "validation_failed",
		"body.content: is longer than 1048576 bytes")
	if list, err := e.s.List(e.user, "", 10); err != nil || len(list) != 0 {
		t.Errorf("List after the validations = %+v, %v, want none", list, err)
	}
}

// Only an admin changes or validates platform playbooks, however many of the
// other roles a user holds, and no custom role can give it to them. The
// denials are recorded. Reading takes a signed-in user.
func TestPermissions(t *testing.T) {
	e := newEnv(t)
	p := e.create("Create a VM", createVM)
	owner := e.w.User(t, rbac.ProjectCreatorRole)
	e.w.Project(t, owner)
	for _, ctx := range []context.Context{e.user, testworld.As(t.Context(), owner)} {
		_, createErr := e.s.Create(ctx, platformplaybooks.NewPlaybook{Name: "New", Content: ping})
		_, updateErr := e.s.Update(ctx, p.ID, platformplaybooks.Update{Content: new(ping)})
		_, validateErr := e.s.Validate(ctx, ping)
		for what, err := range map[string]error{
			"Create": createErr, "Update": updateErr, "Validate": validateErr, "Delete": e.s.Delete(ctx, p.ID),
		} {
			checkError(t, what+" by a user who isn't an admin", err, apperr.Forbidden, rbac.CodePermissionDenied,
				"permission: platform_playbooks.manage")
		}
		list, err := e.s.List(ctx, "", 10)
		if err != nil || len(list) != 1 || list[0].ID != p.ID {
			t.Errorf("List by a user who isn't an admin = %+v, %v, want the playbook", list, err)
		}
	}
	denied, err := e.w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthzDenied)}, "", 100)
	if err != nil || len(denied) != 8 {
		t.Errorf("%d denials are recorded, %v, want 8", len(denied), err)
	}
	_, err = e.w.RBAC.CreateRole(e.admin, rbac.RoleSpec{
		Name: "provisioner", Scope: rbac.ScopePlatform, Permissions: []rbac.Permission{rbac.PlatformPlaybooksManage},
	})
	checkError(t, "a custom role with platform_playbooks.manage", err, apperr.Validation, rbac.CodePermissionRestricted,
		"body.permissions[0]: platform_playbooks.manage belongs to the built-in admin role only")

	_, err = e.s.List(testworld.Anonymous(t.Context()), "", 10)
	checkError(t, "List by an anonymous caller", err, apperr.Unauthenticated, "unauthenticated")
	_, err = e.s.Get(testworld.Anonymous(t.Context()), p.ID)
	checkError(t, "Get by an anonymous caller", err, apperr.Unauthenticated, "unauthenticated")
	e.check("the denied changes", p, nil, p)
}

// The list has the playbooks in the order of their IDs, by pages, without
// their content.
func TestList(t *testing.T) {
	e := newEnv(t)
	var want []platformplaybooks.Summary
	for i := range 3 {
		p := e.create(fmt.Sprintf("Playbook %d", i), ping)
		want = append(want, platformplaybooks.Summary{
			ID: p.ID, Name: p.Name, ContentHash: p.ContentHash, Version: 1, CreatedAt: p.CreatedAt, CreatedBy: p.CreatedBy,
			UpdatedAt: p.UpdatedAt, UpdatedBy: p.UpdatedBy,
		})
	}
	slices.SortFunc(want, func(a, b platformplaybooks.Summary) int { return strings.Compare(a.ID, b.ID) })
	for _, tc := range []struct {
		after string
		limit int
		want  []platformplaybooks.Summary
	}{{"", 10, want}, {"", 2, want[:2]}, {want[1].ID, 2, want[2:]}, {want[2].ID, 2, want[3:]}} {
		got, err := e.s.List(e.user, tc.after, tc.limit)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("List(%q, %d) = %+v, %v, want %+v", tc.after, tc.limit, got, err, tc.want)
		}
	}
}

// Content that a later validator refuses is still read, with its
// references: its runs report the errors.
func TestStoredContent(t *testing.T) {
	e := newEnv(t)
	p := e.create("Stale", ping)
	content := prompts + "  vars: {x: \"{{ mylab_vars.PVE_TOKEN }}\"}\n"
	err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.UpdatePlatformPlaybook(ctx, queries.UpdatePlatformPlaybookParams{
			ID: p.ID, Name: p.Name, Content: content, ContentHash: hash(content), Version: 2, PlatformOnlyVariables: "[]",
			UpdatedBy: e.adminID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(e.user, p.ID)
	if err != nil || got.Content != content || got.NeedsServers || !slices.Equal(got.VariablesReferenced, []string{"PVE_TOKEN"}) {
		t.Errorf("Get of the stale playbook = %+v, %v", got, err)
	}
}

// A playbook declares the platform variables that it takes from the
// platform alone (RES-10): on create and on update, sorted, each once, each a
// variable's name, and recorded; [] clears them, and the same ones are no
// change.
func TestPlatformOnlyVariables(t *testing.T) {
	e := newEnv(t)
	got, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: "Create a VM", Content: createVM,
		PlatformOnlyVariables: []string{"PVE_TOKEN", "HCLOUD_TOKEN", "PVE_TOKEN"}})
	want := got
	want.PlatformOnlyVariables = []string{"HCLOUD_TOKEN", "PVE_TOKEN"}
	e.check("Create", got, err, want)

	got, err = e.s.Update(e.admin, want.ID, platformplaybooks.Update{PlatformOnlyVariables: &[]string{"PVE_TOKEN", "HCLOUD_TOKEN"}})
	e.check("the same ones", got, err, want)
	e.c.now = e.c.now.Add(time.Hour)
	got, err = e.s.Update(e.admin, want.ID, platformplaybooks.Update{PlatformOnlyVariables: &[]string{"PVE_TOKEN"}})
	want.PlatformOnlyVariables, want.UpdatedAt = []string{"PVE_TOKEN"}, e.c.now
	e.check("one fewer", got, err, want)
	e.c.now = e.c.now.Add(time.Hour)
	got, err = e.s.Update(e.admin, want.ID, platformplaybooks.Update{PlatformOnlyVariables: &[]string{}})
	want.PlatformOnlyVariables, want.UpdatedAt = nil, e.c.now
	e.check("none", got, err, want)

	many := make([]string, platformplaybooks.MaxPlatformOnlyVariables+1)
	for i := range many {
		many[i] = fmt.Sprintf("V%d", i)
	}
	for _, tc := range []struct {
		what    string
		names   []string
		details []string
	}{
		{"names that aren't a variable's", []string{"OK", "lower", "MYLAB_X", ""}, []string{
			"body.platform_only_variables[1]: isn't a variable's name: 1 to 128 upper-case letters, digits and underscores, " +
				"not starting with a digit, and not reserved",
			"body.platform_only_variables[2]: isn't a variable's name: 1 to 128 upper-case letters, digits and underscores, " +
				"not starting with a digit, and not reserved",
			"body.platform_only_variables[3]: isn't a variable's name: 1 to 128 upper-case letters, digits and underscores, " +
				"not starting with a digit, and not reserved",
		}},
		{"too many", many, []string{"body.platform_only_variables: has more than 100 names"}},
	} {
		_, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: "New", Content: ping, PlatformOnlyVariables: tc.names})
		checkError(t, "Create with "+tc.what, err, apperr.Validation, "validation_failed", tc.details...)
		_, err = e.s.Update(e.admin, want.ID, platformplaybooks.Update{PlatformOnlyVariables: &tc.names})
		checkError(t, "Update with "+tc.what, err, apperr.Validation, "validation_failed", tc.details...)
	}
	e.check("the refused changes", want, nil, want)
	e.checkEvents(
		e.event("created", want.ID, `{"name":"Create a VM","platform_only_variables":["HCLOUD_TOKEN","PVE_TOKEN"],"version":1}`),
		e.event("updated", want.ID, `{"fields":["platform_only_variables"],"name":"Create a VM","platform_only_variables":["PVE_TOKEN"],"version":1}`),
		e.event("updated", want.ID, `{"fields":["platform_only_variables"],"name":"Create a VM","platform_only_variables":[],"version":1}`),
	)
}
