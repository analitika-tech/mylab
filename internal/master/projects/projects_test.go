package projects_test

import (
	"context"
	"database/sql"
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
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/protocol"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// newService returns a Service of the projects of a new world, the world,
// and the Service's clock.
func newService(t *testing.T) (*projects.Service, *testworld.World, *clock) {
	t.Helper()
	w := testworld.New(t)
	s := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	projects.SetNow(s, c.Now)
	return s, w, c
}

// create creates a project called name, as the user.
func create(t *testing.T, s *projects.Service, u users.User, name string) projects.Project {
	t.Helper()
	p, err := s.Create(testworld.As(t.Context(), u), projects.NewProject{Name: name})
	if err != nil {
		t.Fatalf("creating the project %s: %v", name, err)
	}
	return p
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

// roleID returns the ID of the role called name.
func roleID(t *testing.T, w *testworld.World, name string) string {
	t.Helper()
	r, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// checkBindings fails the test unless the project's role bindings are the
// wanted ones, each "user role granted_by" in IDs.
func checkBindings(t *testing.T, w *testworld.World, projectID string, want ...string) {
	t.Helper()
	rows, err := w.DB.Read().ListProjectRoleBindings(t.Context(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, b := range rows {
		var by string
		if b.GrantedBy != nil {
			by = *b.GrantedBy
		}
		got = append(got, b.UserID+" "+b.RoleID+" "+by)
	}
	want = append([]string{}, want...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the bindings of the project are %q, want %q", got, want)
	}
}

// event is an audit event about a project, as checkEvents wants it.
type event struct {
	action audit.Action
	// actorID is the ID of the user who acted.
	actorID string
	// details is the JSON of the event's details.
	details string
}

// checkEvents fails the test unless the project.* events about the project
// are the wanted ones, newest first, each targeting the project.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "project."}, "", 100)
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
	var got, wanted []string
	for _, e := range entries {
		got = append(got, line(e.Action, e.Outcome, audit.Actor{Type: e.Actor.Type, ID: e.Actor.ID},
			e.ProjectID, e.TargetType, e.TargetID, e.Details))
	}
	for _, e := range want {
		wanted = append(wanted, line(e.action, audit.Success, audit.Actor{Type: audit.ActorUser, ID: e.actorID},
			projectID, projects.TargetType, projectID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's project.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// The creator of a project holds owner in it, and so every project
// permission. The project has a DEK of its own, and its creation is
// recorded.
func TestCreate(t *testing.T) {
	s, w, c := newService(t)
	creator := w.User(t, rbac.ProjectCreatorRole)
	ctx := testworld.As(t.Context(), creator)

	const description = "The **payments** team.\n\n\tIt keeps line breaks\r\nof either kind, and tabs."
	p, err := s.Create(ctx, projects.NewProject{Name: " Payments\t", Description: description})
	if err != nil {
		t.Fatal(err)
	}
	want := projects.Project{
		ID: p.ID, Name: "Payments", Description: description, ClusterType: projects.Swarm, ClusterSource: projects.Formed, ServerExec: projects.ServerExecOn,
		ClusterKinds: []protocol.KubeGroupKind{}, CreatedAt: c.now, CreatedBy: creator.ID, UpdatedAt: c.now, UpdatedBy: creator.ID,
	}
	if !reflect.DeepEqual(p, want) || !ids.Valid(p.ID) {
		t.Errorf("Create = %+v, want %+v", p, want)
	}
	if got, err := s.Get(ctx, p.ID); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Get = %+v, %v, want %+v", got, err, want)
	}
	for _, perm := range rbac.InScope(rbac.ScopeProject) {
		if err := w.RBAC.CheckProject(ctx, perm, p.ID); err != nil {
			t.Errorf("the creator: CheckProject(%s): %v", perm, err)
		}
	}
	checkBindings(t, w, p.ID, creator.ID+" "+roleID(t, w, rbac.OwnerRole)+" "+creator.ID)
	key, err := w.DB.Read().GetProjectEncryptionKey(ctx, &p.ID)
	if err != nil {
		t.Fatalf("the project's DEK: %v", err)
	}
	checkEvents(t, w, p.ID, event{audit.ProjectCreated, creator.ID, `{"name": "Payments", "cluster_type": "swarm", "cluster_source": "formed"}`})

	// Two projects may share a name, and each has a DEK of its own.
	other, err := s.Create(ctx, projects.NewProject{Name: "Payments", ClusterType: projects.Swarm})
	if err != nil {
		t.Fatalf("creating a second project called Payments: %v", err)
	}
	otherKey, err := w.DB.Read().GetProjectEncryptionKey(ctx, &other.ID)
	if err != nil || other.ID == p.ID || otherKey.ID == key.ID {
		t.Errorf("the second project %s has the DEK %s, %v; the first %s has %s", other.ID, otherKey.ID, err, p.ID, key.ID)
	}

	// A Kubernetes project, whose cluster myLab forms (K8S-01).
	k8s, err := s.Create(ctx, projects.NewProject{Name: "Shop", ClusterType: projects.Kubernetes})
	if err != nil || k8s.ClusterType != projects.Kubernetes || k8s.ClusterSource != projects.Formed {
		t.Errorf("Create of a Kubernetes project = %+v, %v", k8s, err)
	}
	if got, err := s.ClusterType(ctx, k8s.ID); err != nil || got != projects.Kubernetes {
		t.Errorf("ClusterType = %q, %v, want kubernetes", got, err)
	}

	// A connected one, a cluster that exists already (K8S-11).
	ext, err := s.Create(ctx, projects.NewProject{Name: "Ext", ClusterType: projects.Kubernetes,
		ClusterSource: projects.Connected})
	if err != nil || ext.ClusterType != projects.Kubernetes || ext.ClusterSource != projects.Connected {
		t.Errorf("Create of a connected Kubernetes project = %+v, %v", ext, err)
	}
	if ct, src, err := s.Cluster(ctx, ext.ID); err != nil || ct != projects.Kubernetes || src != projects.Connected {
		t.Errorf("Cluster = %q, %q, %v, want kubernetes and connected", ct, src, err)
	}

	// The types without a cluster (P44), formed whether the caller says so
	// or not.
	for _, ct := range []projects.ClusterType{projects.BareMetal, projects.Database} {
		for _, src := range []projects.ClusterSource{"", projects.Formed} {
			got, err := s.Create(ctx, projects.NewProject{Name: "Runners", ClusterType: ct, ClusterSource: src})
			if err != nil || got.ClusterType != ct || got.ClusterSource != projects.Formed {
				t.Errorf("Create of a %s project with the source %q = %+v, %v", ct, src, got, err)
			}
			if stored, err := s.ClusterType(ctx, got.ID); err != nil || stored != ct || stored.HasCluster() {
				t.Errorf("ClusterType = %q, %v, want %s, without a cluster", stored, err, ct)
			}
		}
	}
	if !projects.Swarm.HasCluster() || !projects.Kubernetes.HasCluster() {
		t.Error("a Swarm or a Kubernetes project has no cluster")
	}
}

func TestCreateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	creator := w.User(t, rbac.ProjectCreatorRole)
	ctx := testworld.As(t.Context(), creator)

	tests := []struct {
		name string
		ctx  context.Context
		np   projects.NewProject
		kind apperr.Kind
		code string
		// location is the field that the error is about, if any.
		location string
	}{
		{"a connected Swarm", ctx, projects.NewProject{Name: "ext", ClusterSource: projects.Connected},
			apperr.Validation, "validation_failed", "body.cluster_source"},
		{"a connected bare-metal project", ctx, projects.NewProject{Name: "ext", ClusterType: projects.BareMetal,
			ClusterSource: projects.Connected}, apperr.Validation, "validation_failed", "body.cluster_source"},
		{"a connected database project", ctx, projects.NewProject{Name: "ext", ClusterType: projects.Database,
			ClusterSource: projects.Connected}, apperr.Validation, "validation_failed", "body.cluster_source"},
		{"another cluster source", ctx, projects.NewProject{Name: "ext", ClusterSource: "imported"},
			apperr.Validation, "validation_failed", "body.cluster_source"},
		{"another cluster type", ctx, projects.NewProject{Name: "nomad", ClusterType: "nomad"},
			apperr.Validation, "cluster_type_unsupported", "body.cluster_type"},
		{"no name", ctx, projects.NewProject{}, apperr.Validation, "validation_failed", "body.name"},
		{"a blank name", ctx, projects.NewProject{Name: " \t\n"}, apperr.Validation, "validation_failed", "body.name"},
		{"a long name", ctx, projects.NewProject{Name: strings.Repeat("é", projects.MaxNameLength+1)},
			apperr.Validation, "validation_failed", "body.name"},
		{"a name with a line break", ctx, projects.NewProject{Name: "Pay\nments"},
			apperr.Validation, "validation_failed", "body.name"},
		{"a name with a NUL", ctx, projects.NewProject{Name: "Payments\x00"},
			apperr.Validation, "validation_failed", "body.name"},
		{"a name that isn't UTF-8", ctx, projects.NewProject{Name: "Pay\xffments"},
			apperr.Validation, "validation_failed", "body.name"},
		{"a long description", ctx,
			projects.NewProject{Name: "Payments", Description: strings.Repeat("é", projects.MaxDescriptionLength+1)},
			apperr.Validation, "validation_failed", "body.description"},
		{"a description with a bell", ctx, projects.NewProject{Name: "Payments", Description: "ding\a"},
			apperr.Validation, "validation_failed", "body.description"},
		{"a description that isn't UTF-8", ctx, projects.NewProject{Name: "Payments", Description: "\xff"},
			apperr.Validation, "validation_failed", "body.description"},
		{"a user without projects.create", testworld.As(t.Context(), w.User(t)), projects.NewProject{Name: "Payments"},
			apperr.Forbidden, rbac.CodePermissionDenied, ""},
		{"anonymous", testworld.Anonymous(t.Context()), projects.NewProject{Name: "Payments"},
			apperr.Unauthenticated, "unauthenticated", ""},
	}
	for _, tt := range tests {
		_, err := s.Create(tt.ctx, tt.np)
		e, ok := errors.AsType[*apperr.Error](err)
		if !ok || e.Kind != tt.kind || e.Code != tt.code ||
			tt.location != "" && (len(e.Details) != 1 || e.Details[0].Location != tt.location) {
			t.Errorf("%s: Create = %v, want the %s error %s about %q", tt.name, err, tt.kind, tt.code, tt.location)
		}
	}
	rows, err := w.DB.Read().ListProjects(t.Context(), queries.ListProjectsParams{RowLimit: 10})
	if err != nil || len(rows) != 0 {
		t.Errorf("the refused creations left %d projects, %v", len(rows), err)
	}

	// The limits are in code points, not bytes, and whitespace is trimmed
	// before they apply.
	for _, np := range []projects.NewProject{
		{Name: strings.Repeat("é", projects.MaxNameLength), Description: strings.Repeat("é", projects.MaxDescriptionLength)},
		{Name: " " + strings.Repeat("x", projects.MaxNameLength) + " "},
		{Name: "👩‍💻 Ðorđe", Description: "tab\tline feed\ncarriage return\r"},
	} {
		if _, err := s.Create(ctx, np); err != nil {
			t.Errorf("Create(%.20q…): %v", np.Name, err)
		}
	}
}

// When the creation's transaction fails after the project's DEK exists,
// neither the project nor its DEK remains, nor the creator's binding.
func TestCreateRollsBack(t *testing.T) {
	s, w, _ := newService(t)
	creator := w.User(t, rbac.ProjectCreatorRole)
	ctx := testworld.As(t.Context(), creator)
	failure := errors.New("the disk is full")
	var projectID string
	projects.AfterKey(s, func(ctx context.Context, q *queries.Queries, id string) error {
		projectID = id
		if _, err := q.GetProject(ctx, id); err != nil {
			t.Errorf("the project in the transaction: %v", err)
		}
		if _, err := q.GetProjectEncryptionKey(ctx, &id); err != nil {
			t.Errorf("the DEK in the transaction: %v", err)
		}
		return failure
	})

	if _, err := s.Create(ctx, projects.NewProject{Name: "Payments"}); !errors.Is(err, failure) {
		t.Fatalf("Create = %v, want the failure", err)
	}
	if projectID == "" {
		t.Fatal("the creation didn't get as far as the DEK")
	}
	if _, err := w.DB.Read().GetProject(ctx, projectID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the project after the rollback: %v, want none", err)
	}
	if _, err := w.DB.Read().GetProjectEncryptionKey(ctx, &projectID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the DEK after the rollback: %v, want none", err)
	}
	checkBindings(t, w, projectID)
	checkEvents(t, w, projectID)
	checkCode(t, "Get", projectsGet(t, s, creator, projectID), apperr.NotFound, "project_not_found")
}

// projectsGet returns the error of Get of the project, as the user.
func projectsGet(t *testing.T, s *projects.Service, u users.User, projectID string) error {
	t.Helper()
	_, err := s.Get(testworld.As(t.Context(), u), projectID)
	return err
}

// A user sees the projects in which they hold a role, and an admin every
// project, which they read and update as an owner does. Any other project is
// a 404, as is one that doesn't exist, and a viewer can't update.
func TestVisibility(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	admin := w.User(t, rbac.AdminRole)
	viewer := w.User(t)
	stranger := w.User(t, rbac.ProjectCreatorRole)
	p := create(t, s, owner, "Payments")
	w.Bind(t, p.ID, viewer, rbac.ViewerRole)
	// The stranger owns a project of their own, which shows them nothing
	// else.
	create(t, s, stranger, "Billing")

	for _, u := range []users.User{owner, admin, viewer} {
		if got, err := s.Get(testworld.As(t.Context(), u), p.ID); err != nil || !reflect.DeepEqual(got, p) {
			t.Errorf("Get as %s = %+v, %v, want %+v", u.Email, got, err, p)
		}
	}
	checkCode(t, "Get as a stranger", projectsGet(t, s, stranger, p.ID), apperr.NotFound, "project_not_found")
	checkCode(t, "Get of a missing project", projectsGet(t, s, admin, ids.New()), apperr.NotFound, "project_not_found")

	update := func(u users.User, projectID string) error {
		_, err := s.Update(testworld.As(t.Context(), u), projectID, projects.Update{Name: new("Renamed")})
		return err
	}
	checkCode(t, "Update as a viewer", update(viewer, p.ID), apperr.Forbidden, rbac.CodePermissionDenied)
	checkCode(t, "Update as a stranger", update(stranger, p.ID), apperr.NotFound, "project_not_found")
	checkCode(t, "Update of a missing project", update(admin, ids.New()), apperr.NotFound, "project_not_found")
	got, err := s.Update(testworld.As(t.Context(), admin), p.ID, projects.Update{Name: new("Renamed")})
	if err != nil || got.Name != "Renamed" || got.UpdatedBy != admin.ID {
		t.Errorf("Update as an admin = %+v, %v, want the project renamed by the admin", got, err)
	}
}

// The list holds the projects that the caller sees, once each, in the order
// of their IDs, a page at a time.
func TestList(t *testing.T) {
	s, w, _ := newService(t)
	alice := w.User(t, rbac.ProjectCreatorRole)
	bob := w.User(t, rbac.ProjectCreatorRole)
	admin := w.User(t, rbac.AdminRole)
	nobody := w.User(t)
	var all, alices, bobs []string
	for i := range 5 {
		creator := alice
		if i%2 == 1 {
			creator = bob
		}
		p := create(t, s, creator, fmt.Sprintf("Project %d", i))
		all = append(all, p.ID)
		if creator.ID == alice.ID {
			alices = append(alices, p.ID)
		} else {
			bobs = append(bobs, p.ID)
		}
	}
	// Alice also views one of Bob's projects, where Bob holds a second
	// role.
	w.Bind(t, bobs[0], alice, rbac.ViewerRole)
	w.Bind(t, bobs[0], bob, rbac.ViewerRole)
	alices = append(alices, bobs[0])
	for _, l := range [][]string{all, alices, bobs} {
		slices.Sort(l)
	}

	for _, tt := range []struct {
		name string
		u    users.User
		want []string
	}{
		{"alice", alice, alices},
		{"bob", bob, bobs},
		{"admin", admin, all},
		{"a user without bindings", nobody, []string{}},
	} {
		got := []string{}
		after := ""
		for pages := 0; ; pages++ {
			if pages > len(all) {
				t.Fatalf("%s: the list doesn't end", tt.name)
			}
			page, err := s.List(testworld.As(t.Context(), tt.u), after, 2)
			if err != nil {
				t.Fatalf("%s: List: %v", tt.name, err)
			}
			for _, p := range page {
				got = append(got, p.ID)
			}
			if len(page) < 2 {
				break
			}
			after = page[len(page)-1].ID
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s lists %v, want %v", tt.name, got, tt.want)
		}
	}
	_, err := s.List(testworld.Anonymous(t.Context()), "", 10)
	checkCode(t, "List as anonymous", err, apperr.Unauthenticated, "unauthenticated")
}

// An update changes the fields that it sets, and records those that
// changed. One that changes nothing writes nothing, and no update changes
// the cluster type.
func TestUpdate(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	maintainer := w.User(t)
	p := create(t, s, owner, "Payments")
	created := c.now
	w.Bind(t, p.ID, maintainer, rbac.MaintainerRole)
	ctx := testworld.As(t.Context(), maintainer)
	c.now = c.now.Add(time.Hour)

	got, err := s.Update(ctx, p.ID, projects.Update{Name: new("  Billing ")})
	want := p
	want.Name, want.UpdatedAt, want.UpdatedBy = "Billing", c.now, maintainer.ID
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("renaming = %+v, %v, want %+v", got, err, want)
	}
	// The name doesn't change below, so only the description is recorded.
	c.now = c.now.Add(time.Hour)
	got, err = s.Update(ctx, p.ID, projects.Update{Name: new("Billing"), Description: new("Bills.")})
	want.Description, want.UpdatedAt = "Bills.", c.now
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("describing = %+v, %v, want %+v", got, err, want)
	}

	// Updates that change nothing, and those that fail, write nothing.
	c.now = c.now.Add(time.Hour)
	for _, upd := range []projects.Update{{}, {Name: new("Billing"), Description: new("Bills.")}} {
		if got, err := s.Update(ctx, p.ID, upd); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Update(%+v) = %+v, %v, want the project unchanged", upd, got, err)
		}
	}
	for _, tt := range []struct {
		name string
		upd  projects.Update
		code string
	}{
		{"the same cluster type", projects.Update{ClusterType: new("swarm")}, "cluster_type_immutable"},
		{"another cluster type", projects.Update{Name: new("K8s"), ClusterType: new("kubernetes")}, "cluster_type_immutable"},
		{"a blank name", projects.Update{Name: new(" ")}, "validation_failed"},
		{"a long description", projects.Update{Description: new(strings.Repeat("x", projects.MaxDescriptionLength+1))},
			"validation_failed"},
	} {
		_, err := s.Update(ctx, p.ID, tt.upd)
		checkCode(t, tt.name, err, apperr.Validation, tt.code)
	}
	// want keeps the creation's time and creator.
	if got, err := s.Get(ctx, p.ID); err != nil || !reflect.DeepEqual(got, want) || got.CreatedAt != created {
		t.Errorf("Get = %+v, %v, want %+v", got, err, want)
	}
	checkEvents(t, w, p.ID,
		event{audit.ProjectUpdated, maintainer.ID, `{"fields": ["description"]}`},
		event{audit.ProjectUpdated, maintainer.ID, `{"fields": ["name"]}`},
		event{audit.ProjectCreated, owner.ID, `{"name": "Payments", "cluster_type": "swarm", "cluster_source": "formed"}`},
	)
}

// The server_exec setting is on for a new project. Changing it takes
// members.manage besides project.update: a maintainer may send the value
// that it has, which changes nothing, but not another. The owner's change
// records its new value.
func TestUpdateServerExec(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	maintainer := w.User(t)
	p := create(t, s, owner, "Payments")
	if p.ServerExec != projects.ServerExecOn {
		t.Fatalf("a new project's server_exec is %q, want on", p.ServerExec)
	}
	w.Bind(t, p.ID, maintainer, rbac.MaintainerRole)
	asMaintainer, asOwner := testworld.As(t.Context(), maintainer), testworld.As(t.Context(), owner)
	c.now = c.now.Add(time.Hour)

	if got, err := s.Update(asMaintainer, p.ID, projects.Update{ServerExec: new("on")}); err != nil || !reflect.DeepEqual(got, p) {
		t.Errorf("the maintainer's update to the same value = %+v, %v, want the project unchanged", got, err)
	}
	_, err := s.Update(asMaintainer, p.ID, projects.Update{ServerExec: new("off")})
	checkCode(t, "the maintainer's change", err, apperr.Forbidden, "permission_denied")
	_, err = s.Update(asOwner, p.ID, projects.Update{ServerExec: new("sometimes")})
	checkCode(t, "an unknown value", err, apperr.Validation, "validation_failed")

	got, err := s.Update(asOwner, p.ID, projects.Update{ServerExec: new("reads")})
	want := p
	want.ServerExec, want.UpdatedAt, want.UpdatedBy = projects.ServerExecReads, c.now, owner.ID
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the owner's change = %+v, %v, want %+v", got, err, want)
	}
	if got, err := s.Get(asMaintainer, p.ID); err != nil || got.ServerExec != projects.ServerExecReads {
		t.Errorf("Get = %+v, %v, want server_exec reads", got, err)
	}
	checkEvents(t, w, p.ID,
		event{audit.ProjectUpdated, owner.ID, `{"fields": ["server_exec"], "server_exec": "reads"}`},
		event{audit.ProjectCreated, owner.ID, `{"name": "Payments", "cluster_type": "swarm", "cluster_source": "formed"}`},
	)
}

// A Kubernetes project allows no cluster-scoped kind at first. Only an admin
// changes its cluster_kinds, which are sorted, each once; anyone else's
// change is refused, and recorded as authz.denied, though the same list
// changes nothing. A Namespace, and a Swarm project, have none (K8S-14).
func TestUpdateClusterKinds(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	admin := w.User(t, rbac.AdminRole)
	k8s, err := s.Create(testworld.As(t.Context(), owner), projects.NewProject{Name: "Shop", ClusterType: projects.Kubernetes})
	if err != nil {
		t.Fatal(err)
	}
	if len(k8s.ClusterKinds) != 0 || k8s.ClusterKinds == nil {
		t.Fatalf("a new project's cluster kinds are %#v, want none", k8s.ClusterKinds)
	}
	asOwner, asAdmin := testworld.As(t.Context(), owner), testworld.As(t.Context(), admin)
	c.now = c.now.Add(time.Hour)
	crd := protocol.KubeGroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}
	role := protocol.KubeGroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}

	if got, err := s.Update(asOwner, k8s.ID, projects.Update{ClusterKinds: &[]protocol.KubeGroupKind{}}); err != nil ||
		!reflect.DeepEqual(got, k8s) {
		t.Errorf("the owner's update to the same list = %+v, %v", got, err)
	}
	_, err = s.Update(asOwner, k8s.ID, projects.Update{ClusterKinds: &[]protocol.KubeGroupKind{crd}})
	checkCode(t, "the owner's change", err, apperr.Forbidden, "permission_denied")
	denials, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: k8s.ID, ActionPrefix: "authz."}, "", 10)
	if err != nil || len(denials) != 1 || denials[0].Actor.ID != owner.ID || !strings.Contains(string(denials[0].Details), "cluster_kinds") {
		t.Errorf("the denials are %+v, %v", denials, err)
	}
	for _, bad := range [][]protocol.KubeGroupKind{{{Kind: "Namespace"}}, {{Group: "Bad_Group", Kind: "X"}}, {{Group: "a.io", Kind: "two words"}},
		{{Group: "a.io"}}} {
		_, err := s.Update(asAdmin, k8s.ID, projects.Update{ClusterKinds: &bad})
		checkCode(t, fmt.Sprintf("the kinds %v", bad), err, apperr.Validation, "validation_failed")
	}

	got, err := s.Update(asAdmin, k8s.ID, projects.Update{ClusterKinds: &[]protocol.KubeGroupKind{role, crd, role,
		{Group: "*", Kind: "*"}}})
	want := k8s
	want.ClusterKinds = []protocol.KubeGroupKind{{Group: "*", Kind: "*"}, crd, role}
	want.UpdatedAt, want.UpdatedBy = c.now, admin.ID
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the admin's change = %+v, %v, want %+v", got, err, want)
	}
	if kinds, err := s.ClusterKinds(t.Context(), k8s.ID); err != nil || !reflect.DeepEqual(kinds, want.ClusterKinds) {
		t.Errorf("ClusterKinds = %v, %v", kinds, err)
	}
	checkEvents(t, w, k8s.ID,
		event{audit.ProjectUpdated, admin.ID, `{"fields": ["cluster_kinds"], "cluster_kinds": [{"group": "*", "kind": "*"}, ` +
			`{"group": "apiextensions.k8s.io", "kind": "CustomResourceDefinition"}, ` +
			`{"group": "rbac.authorization.k8s.io", "kind": "ClusterRole"}]}`},
		event{audit.ProjectCreated, owner.ID, `{"name": "Shop", "cluster_type": "kubernetes", "cluster_source": "formed"}`},
	)

	swarm := create(t, s, owner, "Payments")
	_, err = s.Update(asAdmin, swarm.ID, projects.Update{ClusterKinds: &[]protocol.KubeGroupKind{crd}})
	checkCode(t, "a Swarm project's kinds", err, apperr.Validation, "validation_failed")
}

// A deletion needs the project's current name, and every guard's consent.
// It deletes the project, with its bindings and its DEK, records
// project.deleted, and then runs the hooks. The project's audit events stay.
func TestDelete(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t, rbac.ProjectCreatorRole)
	viewer := w.User(t)
	admin := w.User(t, rbac.AdminRole)
	p := create(t, s, owner, "Payments")
	kept := create(t, s, owner, "Payments")
	w.Bind(t, p.ID, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)

	refuse := true
	errRunActive := apperr.New(apperr.Conflict, "run_active", "a run is active")
	var guarded []string
	guard := func(name string, refusal error) projects.DeleteGuard {
		return func(ctx context.Context, q *queries.Queries, projectID string) error {
			guarded = append(guarded, name+" "+projectID)
			// The guard runs in the deletion's transaction, before the
			// deletion.
			if exists, err := q.ProjectExists(ctx, projectID); err != nil || !exists {
				t.Errorf("%s: the project exists: %v, %v", name, exists, err)
			}
			if refuse {
				return refusal
			}
			return nil
		}
	}
	s.AddDeleteGuard(guard("first", nil))
	s.AddDeleteGuard(guard("second", errRunActive))
	s.AddDeleteGuard(guard("third", apperr.New(apperr.Conflict, "stacks_deployed", "stacks are deployed")))
	var hooked []string
	hook := func(name string) projects.DeletionHook {
		return func(ctx context.Context, projectID string) {
			hooked = append(hooked, name+" "+projectID)
			// The deletion has committed, and the request's end doesn't
			// cancel the hook.
			if exists, err := w.DB.Read().ProjectExists(ctx, projectID); err != nil || exists {
				t.Errorf("%s: the project exists: %v, %v", name, exists, err)
			}
			if ctx.Done() != nil {
				t.Errorf("%s: the hook's context can be canceled", name)
			}
		}
	}
	s.AddDeletionHook(hook("first"))
	s.AddDeletionHook(hook("second"))

	for _, confirm := range []string{"", "payments", "Payments ", kept.ID} {
		checkCode(t, fmt.Sprintf("the confirmation %q", confirm), s.Delete(ctx, p.ID, confirm),
			apperr.Validation, "confirmation_mismatch")
	}
	checkCode(t, "a viewer's deletion", s.Delete(testworld.As(t.Context(), viewer), p.ID, "Payments"),
		apperr.Forbidden, rbac.CodePermissionDenied)
	checkCode(t, "a missing project's deletion", s.Delete(ctx, ids.New(), "Payments"),
		apperr.NotFound, "project_not_found")
	// The first refusal is the answer: the third guard doesn't run.
	if err := s.Delete(ctx, p.ID, "Payments"); !errors.Is(err, errRunActive) {
		t.Errorf("the refused deletion: %v, want the second guard's refusal", err)
	}
	if want := []string{"first " + p.ID, "second " + p.ID}; !slices.Equal(guarded, want) {
		t.Errorf("the guards that ran are %q, want %q", guarded, want)
	}
	if len(hooked) != 0 {
		t.Errorf("the hooks %q ran without a deletion", hooked)
	}
	if got, err := s.Get(ctx, p.ID); err != nil || !reflect.DeepEqual(got, p) {
		t.Errorf("after the refusals, Get = %+v, %v, want the project", got, err)
	}

	// Once the project is renamed, the confirmation is the new name.
	if _, err := s.Update(ctx, p.ID, projects.Update{Name: new("Billing")}); err != nil {
		t.Fatal(err)
	}
	refuse, guarded = false, nil
	checkCode(t, "the former name", s.Delete(ctx, p.ID, "Payments"), apperr.Validation, "confirmation_mismatch")
	if err := s.Delete(ctx, p.ID, "Billing"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if want := []string{"first " + p.ID, "second " + p.ID, "third " + p.ID}; !slices.Equal(guarded, want) {
		t.Errorf("the guards that ran are %q, want %q", guarded, want)
	}
	if want := []string{"first " + p.ID, "second " + p.ID}; !slices.Equal(hooked, want) {
		t.Errorf("the hooks that ran are %q, want %q", hooked, want)
	}

	if _, err := w.DB.Read().GetProject(ctx, p.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the deleted project: %v, want none", err)
	}
	if _, err := w.DB.Read().GetProjectEncryptionKey(ctx, &p.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the deleted project's DEK: %v, want none", err)
	}
	checkBindings(t, w, p.ID)
	// The deletion invalidated the cached permissions, whose bindings in
	// the project went with it.
	for _, u := range []users.User{owner, viewer} {
		if e, err := w.RBAC.Resolve(t.Context(), u.ID); err != nil || e.SeesProject(p.ID) {
			t.Errorf("after the deletion, %s sees the project: %v", u.Email, err)
		}
	}
	for _, u := range []users.User{owner, viewer, admin} {
		checkCode(t, "Get as "+u.Email, projectsGet(t, s, u, p.ID), apperr.NotFound, "project_not_found")
	}
	checkCode(t, "a second deletion", s.Delete(ctx, p.ID, "Billing"), apperr.NotFound, "project_not_found")
	checkEvents(t, w, p.ID,
		event{audit.ProjectDeleted, owner.ID, `{"name": "Billing"}`},
		event{audit.ProjectUpdated, owner.ID, `{"fields": ["name"]}`},
		event{audit.ProjectCreated, owner.ID, `{"name": "Payments", "cluster_type": "swarm", "cluster_source": "formed"}`},
	)
	// The viewer's denial stays too.
	denials, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: p.ID, ActionPrefix: "authz."}, "", 10)
	if err != nil || len(denials) != 1 || denials[0].Actor.ID != viewer.ID {
		t.Errorf("the project's denials are %+v, %v, want the viewer's", denials, err)
	}

	// The other project, with the same name, is untouched.
	if got, err := s.Get(ctx, kept.ID); err != nil || !reflect.DeepEqual(got, kept) {
		t.Errorf("the other project: %+v, %v", got, err)
	}
	if _, err := w.DB.Read().GetProjectEncryptionKey(ctx, &kept.ID); err != nil {
		t.Errorf("the other project's DEK: %v", err)
	}
}
