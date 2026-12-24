package playbooks_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// others are the services that the tests of a Service of the playbooks use,
// besides the world's.
type others struct {
	projects  *projects.Service
	variables *variables.Service
}

// newServices returns a Service of the playbooks of a new world, the
// world, the Service's clock, and the services that the tests use.
func newServices(t *testing.T) (*playbooks.Service, *testworld.World, *clock, others) {
	t.Helper()
	w := testworld.New(t)
	o := others{projects: projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)}
	o.variables = variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, o.projects,
		registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	s := playbooks.New(w.DB, w.RBAC, o.variables, w.Audit)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	playbooks.SetNow(s, c.Now)
	return s, w, c, o
}

// newService returns a Service of the playbooks of a new world, the world,
// and the Service's clock.
func newService(t *testing.T) (*playbooks.Service, *testworld.World, *clock) {
	t.Helper()
	s, w, c, _ := newServices(t)
	return s, w, c
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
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

// The errors of local and of unclosed, as at gives them.
var (
	localErrors = []string{
		at(1, 10, "content[0].hosts", targets("localhost")),
		at(4, 20, "content[0].tasks[0].delegate_to", delegates("127.0.0.1")),
	}
	unclosedErrors = []string{
		at(4, 1, "content", "isn't valid YAML: found unexpected end of stream, while scanning a quoted scalar that "+
			"starts at line 3, column 13"),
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

// create creates a playbook called name, with the content, in the project,
// as the user.
func create(t *testing.T, s *playbooks.Service, u users.User, projectID, name, content string) playbooks.Playbook {
	t.Helper()
	created, err := s.Create(testworld.As(t.Context(), u), projectID, playbooks.NewPlaybook{Name: name, Content: content})
	if err != nil {
		t.Fatalf("creating the playbook %s: %v", name, err)
	}
	return created
}

// createVariable creates a variable called name in the project, as the
// user.
func createVariable(t *testing.T, vs *variables.Service, u users.User, projectID, name string) {
	t.Helper()
	_, err := vs.Create(testworld.As(t.Context(), u), projectID, variables.NewVariable{
		Name: name, Value: secret.New([]byte("the value of " + name)),
	})
	if err != nil {
		t.Fatalf("creating the variable %s: %v", name, err)
	}
}

// same reports whether a and b are the same playbook. No references is no
// references, as a nil slice or an empty one.
func same(a, b playbooks.Playbook) bool {
	if !slices.Equal(a.VariablesReferenced, b.VariablesReferenced) {
		return false
	}
	a.VariablesReferenced, b.VariablesReferenced = nil, nil
	return reflect.DeepEqual(a, b)
}

// checkPlaybook fails the test unless got and err are want and nil.
func checkPlaybook(t *testing.T, what string, got playbooks.Playbook, err error, want playbooks.Playbook) {
	t.Helper()
	if err != nil || !same(got, want) {
		t.Errorf("%s = %+v, %v, want %+v", what, got, err, want)
	}
}

// summaryOf returns p as List gives it, without its content.
func summaryOf(p playbooks.Playbook) playbooks.Summary {
	return playbooks.Summary{
		ID: p.ID, ProjectID: p.ProjectID, Name: p.Name, Description: p.Description, ContentHash: p.ContentHash,
		Version: p.Version, CreatedAt: p.CreatedAt, CreatedBy: p.CreatedBy, UpdatedAt: p.UpdatedAt,
		UpdatedBy: p.UpdatedBy,
	}
}

// checkList fails the test unless got and err are the summaries of want and
// nil.
func checkList(t *testing.T, what string, got []playbooks.Summary, err error, want ...playbooks.Playbook) {
	t.Helper()
	summaries := []playbooks.Summary{}
	for _, p := range want {
		summaries = append(summaries, summaryOf(p))
	}
	if err != nil || len(got) != len(summaries) || len(got) > 0 && !reflect.DeepEqual(got, summaries) {
		t.Errorf("%s = %+v, %v, want %+v", what, got, err, summaries)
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

// checkInvalid fails the test unless err is ErrInvalid with the errors, as
// at gives them, as its details.
func checkInvalid(t *testing.T, what string, err error, want ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != apperr.Validation || e.Code != "playbook_invalid" || e.Message != "the playbook is invalid" {
		t.Errorf("%s: %v, want the playbook_invalid error", what, err)
		return
	}
	got := []string{}
	for _, d := range e.Details {
		got = append(got, at(d.Line, d.Column, d.Location, d.Message))
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: the errors are:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// event is a successful audit event about a playbook, as checkEvents wants
// it.
type event struct {
	action audit.Action
	// actorID is the ID of the user who acted.
	actorID string
	// playbookID is the ID of the playbook.
	playbookID string
	// details is the JSON of the event's details.
	details string
}

// done returns a successful event.
func done(action audit.Action, actorID, playbookID, details string) event {
	return event{action, actorID, playbookID, details}
}

// details returns the JSON of the details of an event about the playbook
// called name, which has the version, with the fields that an update
// changed.
func details(name string, version int64, fields ...string) string {
	d := map[string]any{"name": name, "version": version}
	if fields != nil {
		d["fields"] = fields
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// checkEvents fails the test unless the playbook.* events of the project
// are the wanted ones, newest first.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "playbook."}, "", 100)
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
			projectID, "playbook", e.playbookID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's playbook.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// storedPlaybooks returns the number of the project's playbooks in the
// database.
func storedPlaybooks(t *testing.T, w *testworld.World, projectID string) int {
	t.Helper()
	rows, err := w.DB.Read().ListPlaybooks(t.Context(), queries.ListPlaybooksParams{ProjectID: projectID, RowLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func TestCreate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)

	// The name is trimmed; the description and the content are kept as
	// they are. The project has neither of the variables that the
	// playbook references, which isn't an error: it saves.
	const description = "Greets the **visitors**.\n\tPolitely.\n"
	greeting, err := s.Create(ctx, p, playbooks.NewPlaybook{Name: " \tGreet the visitors \n", Description: description,
		Content: greet})
	want := playbooks.Playbook{
		ID: greeting.ID, ProjectID: p, Name: "Greet the visitors", Description: description, Content: greet,
		ContentHash: hash(greet), Version: 1, VariablesReferenced: []string{"GREETING", "TARGET"},
		CreatedAt: c.now, CreatedBy: maintainer.ID, UpdatedAt: c.now, UpdatedBy: maintainer.ID,
	}
	checkPlaybook(t, "Create of a playbook that references missing variables", greeting, err, want)
	if !ids.Valid(greeting.ID) {
		t.Errorf("the playbook's ID %q isn't valid", greeting.ID)
	}
	got, err := s.Get(ctx, p, greeting.ID)
	checkPlaybook(t, "Get of the playbook", got, err, want)
	events := []event{done(audit.PlaybookCreated, maintainer.ID, greeting.ID, details("Greet the visitors", 1))}

	// The old dContainer playbook that forms a swarm saves as it is.
	content, err := os.ReadFile("testdata/init-swarm-managers.yml")
	if err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Hour)
	swarm, err := s.Create(ctx, p, playbooks.NewPlaybook{Name: "Initialize the swarm", Content: string(content)})
	want = playbooks.Playbook{
		ID: swarm.ID, ProjectID: p, Name: "Initialize the swarm", Content: string(content),
		ContentHash: hash(string(content)), Version: 1, CreatedAt: c.now, CreatedBy: maintainer.ID,
		UpdatedAt: c.now, UpdatedBy: maintainer.ID,
	}
	checkPlaybook(t, "Create of init-swarm-managers.yml", swarm, err, want)
	got, err = s.Get(ctx, p, swarm.ID)
	checkPlaybook(t, "Get of init-swarm-managers.yml", got, err, want)
	events = append([]event{done(audit.PlaybookCreated, maintainer.ID, swarm.ID, details("Initialize the swarm", 1))},
		events...)

	// The edges of names and contents: the longest name, a name that
	// differs only in case, and the largest playbook.
	for _, tc := range []struct{ name, content string }{
		{strings.Repeat("é", projects.MaxNameLength), ping},
		{"greet the visitors", ping},
		{"x", largest(0)},
	} {
		created, err := s.Create(ctx, p, playbooks.NewPlaybook{Name: tc.name, Content: tc.content})
		if err != nil || created.Name != tc.name || created.Content != tc.content || created.Version != 1 ||
			created.ContentHash != hash(tc.content) {
			t.Errorf("Create(%.20s…) = %.200v, %v", tc.name, created, err)
			continue
		}
		events = append([]event{done(audit.PlaybookCreated, maintainer.ID, created.ID, details(tc.name, 1))}, events...)
	}
	checkEvents(t, w, p, events...)
}

func TestCreateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, operator, stranger := w.User(t), w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, operator, rbac.OperatorRole)
	ctx := testworld.As(t.Context(), owner)

	// Each field is checked, all at once, and only then is the content
	// validated.
	_, err := s.Create(ctx, p, playbooks.NewPlaybook{Name: " \t", Description: "a\x00b", Content: largest(1)})
	checkError(t, "every field invalid", err, apperr.Validation, "validation_failed", "body.name: is empty",
		"body.description: has a control character other than a tab or a line break", tooLong)
	_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: strings.Repeat("é", projects.MaxNameLength+1), Content: local})
	checkError(t, "a long name and invalid content", err, apperr.Validation, "validation_failed",
		"body.name: is longer than 100 characters")
	_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: "Too large", Content: largest(1)})
	checkError(t, "a playbook of 1 MiB and a byte", err, apperr.Validation, "validation_failed", tooLong)

	// Content that Validate refuses is ErrInvalid, with every error at its
	// position.
	_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: "Local", Content: local})
	checkInvalid(t, "a playbook that targets the master", err, localErrors...)
	_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: "Unclosed", Content: unclosed})
	checkInvalid(t, "a playbook that isn't YAML", err, unclosedErrors...)
	_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: "Empty"})
	checkInvalid(t, "an empty playbook", err, at(1, 1, "content", "is empty: a playbook is a list of plays"))

	// A project has one playbook of each name, trimmed, and another
	// project has its own names.
	deploy := create(t, s, owner, p, "Deploy", ping)
	for _, name := range []string{"Deploy", " Deploy\n"} {
		_, err = s.Create(ctx, p, playbooks.NewPlaybook{Name: name, Content: greet})
		checkError(t, fmt.Sprintf("the name %q, which is taken", name), err, apperr.Conflict, "playbook_name_taken",
			"body.name: is taken")
	}
	create(t, s, owner, other, "Deploy", ping)

	// Only who holds playbooks.create creates a playbook.
	for _, u := range []users.User{viewer, operator} {
		_, err = s.Create(testworld.As(t.Context(), u), p, playbooks.NewPlaybook{Name: "New", Content: ping})
		checkError(t, "a project member without playbooks.create", err, apperr.Forbidden, rbac.CodePermissionDenied,
			"permission: playbooks.create")
	}
	_, err = s.Create(testworld.As(t.Context(), stranger), p, playbooks.NewPlaybook{Name: "New", Content: ping})
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	list, err := s.List(ctx, p, "", 10)
	checkList(t, "List after the refused playbooks", list, err, deploy)
	checkEvents(t, w, p, done(audit.PlaybookCreated, owner.ID, deploy.ID, details("Deploy", 1)))
}

func TestUpdate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)
	created := create(t, s, owner, p, "Ping", ping)

	want := created
	events := []event{done(audit.PlaybookCreated, owner.ID, created.ID, details("Ping", 1))}
	pong := strings.Replace(ping, "ping", "pong", 1)
	for _, step := range []struct {
		what string
		upd  playbooks.Update
		// change changes the wanted playbook.
		change func(p *playbooks.Playbook)
		// fields are those that change, or nil when none do.
		fields []string
	}{
		{"a new description", playbooks.Update{Description: ptr("Pings the servers.")},
			func(p *playbooks.Playbook) { p.Description = "Pings the servers." }, []string{"description"}},
		// New content adds 1 to the version, and has its own references.
		{"new content", playbooks.Update{Content: ptr(greet)},
			func(p *playbooks.Playbook) {
				p.Content, p.ContentHash, p.Version = greet, hash(greet), 2
				p.VariablesReferenced = []string{"GREETING", "TARGET"}
			}, []string{"content"}},
		// An update that changes nothing writes nothing: the stored name,
		// trimmed or not, description and content, or nothing at all.
		{"the stored fields", playbooks.Update{Name: ptr(" Ping\t"), Description: ptr("Pings the servers."),
			Content: ptr(greet)}, nil, nil},
		{"nothing", playbooks.Update{}, nil, nil},
		{"a new name, trimmed", playbooks.Update{Name: ptr("  Greet  ")},
			func(p *playbooks.Playbook) { p.Name = "Greet" }, []string{"name"}},
		{"every field", playbooks.Update{Name: ptr("Pong"), Description: ptr(""), Content: ptr(pong)},
			func(p *playbooks.Playbook) {
				p.Name, p.Description, p.Content, p.ContentHash, p.Version = "Pong", "", pong, hash(pong), 3
				p.VariablesReferenced = nil
			}, []string{"name", "description", "content"}},
		// The content is kept as it is: a line break more is a change.
		{"the stored content and a line break", playbooks.Update{Content: ptr(pong + "\n")},
			func(p *playbooks.Playbook) { p.Content, p.ContentHash, p.Version = pong+"\n", hash(pong+"\n"), 4 },
			[]string{"content"}},
	} {
		c.now = c.now.Add(time.Hour)
		got, err := s.Update(ctx, p, created.ID, step.upd)
		if step.change != nil {
			step.change(&want)
			want.UpdatedAt, want.UpdatedBy = c.now, maintainer.ID
			events = append([]event{done(audit.PlaybookUpdated, maintainer.ID, created.ID,
				details(want.Name, want.Version, step.fields...))}, events...)
		}
		checkPlaybook(t, "Update with "+step.what, got, err, want)
		got, err = s.Get(ctx, p, created.ID)
		checkPlaybook(t, "Get after the update with "+step.what, got, err, want)
	}
	checkEvents(t, w, p, events...)
}

func TestUpdateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, operator, stranger := w.User(t), w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, operator, rbac.OperatorRole)
	ctx := testworld.As(t.Context(), owner)
	pinging := create(t, s, owner, p, "Ping", ping)
	greeting := create(t, s, owner, p, "Greet", greet)
	elsewhere := create(t, s, owner, other, "Elsewhere", pinging.Content)

	// Each field is checked, all at once, and only then is the content
	// validated.
	for _, tc := range []struct {
		what    string
		upd     playbooks.Update
		details []string
	}{
		{"every field invalid", playbooks.Update{Name: ptr(""), Description: ptr("\x1b[31m"), Content: ptr(largest(1))},
			[]string{"body.name: is empty", "body.description", tooLong}},
		{"an invalid name and invalid content", playbooks.Update{Name: ptr("a\x00b"), Content: ptr(local)},
			[]string{"body.name: has a control character"}},
		{"a playbook of 1 MiB and a byte", playbooks.Update{Content: ptr(largest(1))}, []string{tooLong}},
		{"a long description", playbooks.Update{Description: ptr(strings.Repeat("é", projects.MaxDescriptionLength+1))},
			[]string{"body.description: is longer than 10000 characters"}},
	} {
		_, err := s.Update(ctx, p, pinging.ID, tc.upd)
		checkError(t, tc.what, err, apperr.Validation, "validation_failed", tc.details...)
	}
	_, err := s.Update(ctx, p, pinging.ID, playbooks.Update{Description: ptr("Targets the master."), Content: ptr(local)})
	checkInvalid(t, "content that targets the master", err, localErrors...)
	_, err = s.Update(ctx, p, pinging.ID, playbooks.Update{Content: ptr(unclosed)})
	checkInvalid(t, "content that isn't YAML", err, unclosedErrors...)

	// Another playbook's name is taken, and so is a playbook's own name
	// when another playbook has it.
	for _, name := range []string{"Greet", "\tGreet "} {
		_, err := s.Update(ctx, p, pinging.ID, playbooks.Update{Name: ptr(name), Description: ptr("Greets.")})
		checkError(t, fmt.Sprintf("the name %q, which is taken", name), err, apperr.Conflict, "playbook_name_taken",
			"body.name: is taken")
	}

	// Only the project's playbooks are found.
	for _, id := range []string{ids.New(), elsewhere.ID, "not an ID", ""} {
		_, err := s.Update(ctx, p, id, playbooks.Update{Description: ptr("x")})
		checkError(t, fmt.Sprintf("updating %q", id), err, apperr.NotFound, "playbook_not_found")
	}

	// Only who holds playbooks.update updates a playbook.
	for _, u := range []users.User{viewer, operator} {
		_, err := s.Update(testworld.As(t.Context(), u), p, pinging.ID, playbooks.Update{Description: ptr("x")})
		checkError(t, "a project member without playbooks.update", err, apperr.Forbidden, rbac.CodePermissionDenied,
			"permission: playbooks.update")
	}
	_, err = s.Update(testworld.As(t.Context(), stranger), p, pinging.ID, playbooks.Update{Description: ptr("x")})
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	// The refused updates changed nothing.
	for _, want := range []playbooks.Playbook{pinging, greeting} {
		got, err := s.Get(ctx, p, want.ID)
		checkPlaybook(t, "Get of "+want.Name+" after the refused updates", got, err, want)
	}
	got, err := s.Get(ctx, other, elsewhere.ID)
	checkPlaybook(t, "Get of the other project's playbook after the refused updates", got, err, elsewhere)
	checkEvents(t, w, p,
		done(audit.PlaybookCreated, owner.ID, greeting.ID, details("Greet", 1)),
		done(audit.PlaybookCreated, owner.ID, pinging.ID, details("Ping", 1)),
	)
}

// Updates of a playbook are serialized: each one reads what the one before
// it wrote, so none is lost.
func TestConcurrentUpdates(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	counter := create(t, s, owner, p, "Counter", ping)

	const n = 20
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			content := fmt.Sprintf("%s# update %d\n", ping, i+1)
			_, errs[i] = s.Update(ctx, p, counter.ID, playbooks.Update{Content: &content})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, p, counter.ID); err != nil || got.Version != n+1 {
		t.Errorf("after %d updates, the playbook is %+v, %v, want the version %d", n, got, err, n+1)
	}
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: p, ActionPrefix: "playbook.updated"}, "", 100)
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
	owner, maintainer, viewer, operator := w.User(t), w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, operator, rbac.OperatorRole)
	ctx := testworld.As(t.Context(), maintainer)
	pinging := create(t, s, owner, p, "Ping", ping)
	greeting := create(t, s, owner, p, "Greet", ping)
	if _, err := s.Update(ctx, p, greeting.ID, playbooks.Update{Content: ptr(greet)}); err != nil {
		t.Fatal(err)
	}

	for _, u := range []users.User{viewer, operator} {
		err := s.Delete(testworld.As(t.Context(), u), p, greeting.ID)
		checkError(t, "a project member without playbooks.delete", err, apperr.Forbidden, rbac.CodePermissionDenied,
			"permission: playbooks.delete")
	}
	if err := s.Delete(ctx, p, greeting.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.Get(ctx, p, greeting.ID)
	checkError(t, "getting the deleted playbook", err, apperr.NotFound, "playbook_not_found")
	_, err = s.Update(ctx, p, greeting.ID, playbooks.Update{Description: ptr("x")})
	checkError(t, "updating the deleted playbook", err, apperr.NotFound, "playbook_not_found")
	for _, id := range []string{greeting.ID, ids.New(), "not an ID", ""} {
		err := s.Delete(ctx, p, id)
		checkError(t, fmt.Sprintf("deleting %q", id), err, apperr.NotFound, "playbook_not_found")
	}
	list, err := s.List(ctx, p, "", 10)
	checkList(t, "List after the deletion", list, err, pinging)

	// Its name is free again.
	again := create(t, s, owner, p, "Greet", greet)
	if again.ID == greeting.ID || again.Version != 1 {
		t.Errorf("the playbook created again is %+v, want a new one", again)
	}
	checkEvents(t, w, p,
		done(audit.PlaybookCreated, owner.ID, again.ID, details("Greet", 1)),
		done(audit.PlaybookDeleted, maintainer.ID, greeting.ID, details("Greet", 2)),
		done(audit.PlaybookUpdated, maintainer.ID, greeting.ID, details("Greet", 2, "content")),
		done(audit.PlaybookCreated, owner.ID, greeting.ID, details("Greet", 1)),
		done(audit.PlaybookCreated, owner.ID, pinging.ID, details("Ping", 1)),
	)

	// Deleting the project deletes its playbooks.
	project, err := o.projects.Get(testworld.As(t.Context(), owner), p)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.projects.Delete(testworld.As(t.Context(), owner), p, project.Name); err != nil {
		t.Fatal(err)
	}
	if n := storedPlaybooks(t, w, p); n != 0 {
		t.Errorf("the deleted project has %d playbooks", n)
	}
}

// A project's playbooks are its own: another project's are found nowhere
// in it.
func TestVisibility(t *testing.T) {
	s, w, _ := newService(t)
	alice, bob := w.User(t), w.User(t)
	a, b := w.Project(t, alice), w.Project(t, bob)
	alices := create(t, s, alice, a, "Ping", ping)
	bobs := create(t, s, bob, b, "Greet", greet)
	asAlice, asBob := testworld.As(t.Context(), alice), testworld.As(t.Context(), bob)

	// Bob's playbook isn't in Alice's project.
	_, err := s.Get(asAlice, a, bobs.ID)
	checkError(t, "Get of Bob's playbook in Alice's project", err, apperr.NotFound, "playbook_not_found")
	_, err = s.Update(asAlice, a, bobs.ID, playbooks.Update{Content: ptr(ping)})
	checkError(t, "Update of Bob's playbook in Alice's project", err, apperr.NotFound, "playbook_not_found")
	err = s.Delete(asAlice, a, bobs.ID)
	checkError(t, "Delete of Bob's playbook in Alice's project", err, apperr.NotFound, "playbook_not_found")

	// Alice isn't in Bob's project.
	_, err = s.List(asAlice, b, "", 10)
	checkCode(t, "Alice listing the playbooks of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Get(asAlice, b, bobs.ID)
	checkCode(t, "Alice getting a playbook of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Create(asAlice, b, playbooks.NewPlaybook{Name: "Alice's", Content: ping})
	checkCode(t, "Alice creating a playbook in Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Update(asAlice, b, bobs.ID, playbooks.Update{Content: ptr(ping)})
	checkCode(t, "Alice updating a playbook of Bob's project", err, apperr.NotFound, "project_not_found")
	err = s.Delete(asAlice, b, bobs.ID)
	checkCode(t, "Alice deleting a playbook of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.Validate(asAlice, b, greet)
	checkCode(t, "Alice validating a playbook for Bob's project", err, apperr.NotFound, "project_not_found")

	list, err := s.List(asAlice, a, "", 10)
	checkList(t, "Alice's playbooks", list, err, alices)
	list, err = s.List(asBob, b, "", 10)
	checkList(t, "Bob's playbooks", list, err, bobs)
	got, err := s.Get(asBob, b, bobs.ID)
	checkPlaybook(t, "Bob's playbook", got, err, bobs)

	// A run's copy needs no permission, and stays in its project.
	got, err = s.ForRun(t.Context(), a, alices.ID)
	checkPlaybook(t, "ForRun of Alice's playbook", got, err, alices)
	_, err = s.ForRun(t.Context(), a, bobs.ID)
	checkError(t, "ForRun of Bob's playbook in Alice's project", err, apperr.NotFound, "playbook_not_found")
}

// A project's playbooks are listed without their content, in the order of
// their IDs, a page at a time, to whoever holds playbooks.read, each as it
// was last updated, and by whom.
func TestList(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer, viewer, onlooker := w.User(t), w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, onlooker, w.Role(t, rbac.ScopeProject, rbac.ProjectRead).Name)
	var want []playbooks.Playbook
	for _, name := range []string{"C", "A", "B", "E", "D", "G", "F"} {
		want = append(want, create(t, s, owner, p, name, ping))
	}
	c.now = c.now.Add(time.Hour)
	updated, err := s.Update(testworld.As(t.Context(), maintainer), p, want[2].ID,
		playbooks.Update{Description: ptr("Updated."), Content: ptr(greet)})
	if err != nil {
		t.Fatal(err)
	}
	want[2] = updated
	slices.SortFunc(want, func(a, b playbooks.Playbook) int { return strings.Compare(a.ID, b.ID) })

	ctx := testworld.As(t.Context(), viewer)
	var got []playbooks.Summary
	after := ""
	for range len(want) {
		page, err := s.List(ctx, p, after, 3)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page...)
		if len(page) < 3 {
			break
		}
		after = page[len(page)-1].ID
	}
	checkList(t, "the pages of 3", got, nil, want...)
	list, err := s.List(ctx, p, want[3].ID, 2)
	checkList(t, "the page after the fourth playbook", list, err, want[4:6]...)
	list, err = s.List(ctx, p, want[6].ID, 2)
	checkList(t, "the page after the last playbook", list, err)

	_, err = s.List(testworld.As(t.Context(), onlooker), p, "", 10)
	checkError(t, "List without playbooks.read", err, apperr.Forbidden, rbac.CodePermissionDenied,
		"permission: playbooks.read")
	_, err = s.Get(testworld.As(t.Context(), onlooker), p, want[0].ID)
	checkError(t, "Get without playbooks.read", err, apperr.Forbidden, rbac.CodePermissionDenied,
		"permission: playbooks.read")
}

// problemsOf returns the problems, as at gives them.
func problemsOf(problems []playbooks.Problem) []string {
	got := []string{}
	for _, p := range problems {
		got = append(got, at(p.Line, p.Column, p.Location, p.Message))
	}
	return got
}

// missing is the message of the warning about a reference to the variable
// called name, which the project doesn't have.
func missing(name string) string {
	return "references the variable " + name + ", which neither the project nor the platform has: create it before running the " +
		"playbook"
}

// checkReport fails the test unless the report and err are the errors, the
// references, the missing variables and the warnings, as at gives them, and
// nil.
func checkReport(t *testing.T, what string, r playbooks.Report, err error, errs, refs, names, warnings []string) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	for _, c := range []struct {
		what      string
		got, want []string
	}{
		{"errors", problemsOf(r.Errors), errs},
		{"references", referencesOf(r.Result), refs},
		{"missing variables", r.Missing, names},
		{"warnings", problemsOf(r.Warnings), warnings},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: the %s are:\n%s\nwant:\n%s", what, c.what, strings.Join(c.got, "\n"),
				strings.Join(c.want, "\n"))
		}
	}
}

// Validate validates a playbook as Create would, without saving it, and
// warns about each reference to a variable that the project doesn't have,
// for whoever holds playbooks.read.
func TestValidate(t *testing.T) {
	s, w, _, o := newServices(t)
	owner, viewer, onlooker, stranger := w.User(t), w.User(t), w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	w.Bind(t, p, onlooker, w.Role(t, rbac.ScopeProject, rbac.ProjectRead).Name)
	createVariable(t, o.variables, owner, p, "GREETING")
	createVariable(t, o.variables, owner, other, "TARGET")
	ctx := testworld.As(t.Context(), viewer)

	// The project has GREETING, but not TARGET, which another project has.
	r, err := s.Validate(ctx, p, greet)
	refs := []string{at(5, 18, greetLocation, "GREETING"), at(5, 45, greetLocation, "TARGET")}
	checkReport(t, "a valid playbook", r, err, []string{}, refs, []string{"TARGET"},
		[]string{at(5, 45, greetLocation, missing("TARGET"))})
	if !r.Valid() {
		t.Error("the valid playbook isn't valid")
	}

	// Invalid content is a report with errors, and its references count.
	content := local + lines(
		"- hosts: all",
		"  vars:",
		`    a: "{{ mylab_vars.TARGET }} {{ mylab_vars.MISSING }} {{ mylab_vars.TARGET }} {{ mylab_vars.GREETING }}"`,
		`    b: "{{ mylab_vars[target] }}"`,
	)
	r, err = s.Validate(ctx, p, content)
	checkReport(t, "an invalid playbook", r, err,
		append(slices.Clone(localErrors), at(8, 12, "content[1].vars.b", badKey)),
		[]string{
			at(7, 12, "content[1].vars.a", "TARGET"), at(7, 36, "content[1].vars.a", "MISSING"),
			at(7, 61, "content[1].vars.a", "TARGET"), at(7, 85, "content[1].vars.a", "GREETING"),
		},
		[]string{"MISSING", "TARGET"},
		[]string{
			at(7, 12, "content[1].vars.a", missing("TARGET")), at(7, 36, "content[1].vars.a", missing("MISSING")),
			at(7, 61, "content[1].vars.a", missing("TARGET")),
		})
	if r.Valid() {
		t.Error("the invalid playbook is valid")
	}
	r, err = s.Validate(ctx, p, unclosed)
	checkReport(t, "a playbook that isn't YAML", r, err, unclosedErrors, []string{}, []string{}, []string{})

	// The first MaxProblems warnings are reported, of any number.
	var b strings.Builder
	b.WriteString("- hosts: all\n  vars:\n")
	for i := range 1500 {
		fmt.Fprintf(&b, "    v%d: '{{ mylab_vars.MISSING }}'\n", i)
	}
	r, err = s.Validate(ctx, p, b.String())
	if err != nil || len(r.References) != 1500 || len(r.Warnings) != playbooks.MaxProblems ||
		!slices.Equal(r.Missing, []string{"MISSING"}) {
		t.Errorf("the validation of 1500 references to a missing variable found %d references, %d warnings and "+
			"the missing variables %q, %v", len(r.References), len(r.Warnings), r.Missing, err)
	} else if got, want := r.Warnings[999], (playbooks.Problem{Location: "content[0].vars.v999",
		Message: missing("MISSING"), Line: 1002, Column: 15}); got != want {
		t.Errorf("the last warning is %+v, want %+v", got, want)
	}

	// Content longer than MaxContentBytes is refused, as Create refuses
	// it; the largest playbook isn't.
	_, err = s.Validate(ctx, p, largest(1))
	checkError(t, "a playbook of 1 MiB and a byte", err, apperr.Validation, "validation_failed", tooLong)
	r, err = s.Validate(ctx, p, largest(0))
	checkReport(t, "a playbook of 1 MiB", r, err, []string{}, []string{}, []string{}, []string{})

	// Only who holds playbooks.read validates a playbook.
	_, err = s.Validate(testworld.As(t.Context(), onlooker), p, greet)
	checkError(t, "Validate without playbooks.read", err, apperr.Forbidden, rbac.CodePermissionDenied,
		"permission: playbooks.read")
	_, err = s.Validate(testworld.As(t.Context(), stranger), p, greet)
	checkCode(t, "a stranger", err, apperr.NotFound, "project_not_found")

	// Nothing was saved, nor recorded.
	if n := storedPlaybooks(t, w, p); n != 0 {
		t.Errorf("the validations saved %d playbooks", n)
	}
	checkEvents(t, w, p)
}

// A playbook's references are read from its content as it's stored, even
// when the validator of the day finds errors in it, which RUN-02 reports.
func TestStoredContent(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	content := local + lines(
		"- hosts: all",
		"  vars:",
		`    a: "{{ mylab_vars.B }} {{ mylab_vars.A }}"`,
	)
	id := ids.New()
	now := store.TimeToDB(c.now)
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreatePlaybook(ctx, queries.CreatePlaybookParams{
			ID: id, ProjectID: p, Name: "Saved before a stricter validator", Content: content,
			ContentHash: hash(content), CreatedAt: now, CreatedBy: owner.ID, UpdatedAt: now, UpdatedBy: owner.ID,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(testworld.As(t.Context(), owner), p, id)
	checkPlaybook(t, "Get of a playbook that the validator refuses", got, err, playbooks.Playbook{
		ID: id, ProjectID: p, Name: "Saved before a stricter validator", Content: content, ContentHash: hash(content),
		Version: 1, VariablesReferenced: []string{"A", "B"}, CreatedAt: c.now, CreatedBy: owner.ID,
		UpdatedAt: c.now, UpdatedBy: owner.ID,
	})
}

// The database itself keeps each content at most 1 MiB, each hash 64
// lower-case hex digits and each version from 1, whatever the service
// checks first.
func TestColumnsChecked(t *testing.T) {
	_, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	now := store.TimeToDB(time.Now())
	insert := func(name, content, contentHash string) error {
		return w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreatePlaybook(ctx, queries.CreatePlaybookParams{
				ID: ids.New(), ProjectID: p, Name: name, Content: content, ContentHash: contentHash,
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

	// The limit counts bytes, not characters.
	if err := insert("largest", largest(0), hash(largest(0))); err != nil {
		t.Errorf("the largest content: %v", err)
	}
	checkViolation("content of 1 MiB and a byte", insert("too large", largest(1), hash(ping)))
	checkViolation("content of 1 MiB and a byte, in fewer characters",
		insert("too large", strings.Repeat("é", playbooks.MaxContentBytes/2)+"!", hash(ping)))
	for _, h := range []string{"", strings.ToUpper(hash(ping)), hash(ping)[:63], hash(ping) + "0",
		strings.Repeat("g", 64)} {
		checkViolation(fmt.Sprintf("the hash %q", h), insert("bad hash", ping, h))
	}
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		rows, err := q.ListPlaybooks(ctx, queries.ListPlaybooksParams{ProjectID: p, RowLimit: 1})
		if err != nil || len(rows) != 1 {
			return fmt.Errorf("%d playbooks, %w", len(rows), err)
		}
		row, err := q.GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: p, ID: rows[0].ID})
		if err != nil {
			return err
		}
		_, err = q.UpdatePlaybook(ctx, queries.UpdatePlaybookParams{
			Name: row.Name, Description: row.Description, Content: row.Content, ContentHash: row.ContentHash,
			Version: 0, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, ProjectID: p, ID: row.ID,
		})
		return err
	})
	checkViolation("the version 0", err)
}
