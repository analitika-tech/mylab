package stacks_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

const v1 = "services:\n  web:\n    image: registry:5000/whoami\n    ports: [\"8000:80\"]\n"

// env is two projects, A and B, of one owner, and the stacks service.
type env struct {
	t        *testing.T
	w        *testworld.World
	s        *stacks.Service
	projects *projects.Service
	owner    users.User
	ctx      context.Context
	a, b     string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	owner := w.User(t)
	return &env{
		t: t, w: w, projects: prj, owner: owner, ctx: testworld.As(t.Context(), owner),
		s: stacks.New(w.DB, w.RBAC, prj, nil, w.Audit, slog.New(slog.DiscardHandler), stacks.Config{Retention: time.Hour}),
		a: w.Project(t, owner), b: w.Project(t, owner),
	}
}

func (e *env) create(projectID, name, content string) stacks.Stack {
	e.t.Helper()
	st, _, err := e.s.Create(e.ctx, projectID, stacks.NewStack{Name: name, Content: content})
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func checkCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != code {
		t.Errorf("%s = %v, want %s", what, err, code)
	}
}

// Names are unique in a project, and of the cluster's form.
func TestNames(t *testing.T) {
	e := newEnv(t)
	e.create(e.a, "hello", v1)
	_, _, err := e.s.Create(e.ctx, e.a, stacks.NewStack{Name: "hello", Content: v1})
	checkCode(t, "the same name in the project", err, "stack_name_taken")
	e.create(e.b, "hello", v1)
	for _, name := range []string{"", "Hello", "-a", "a-", "a_b", strings.Repeat("a", 25), "a b"} {
		_, _, err := e.s.Create(e.ctx, e.a, stacks.NewStack{Name: name, Content: v1})
		checkCode(t, "the name "+name, err, "validation_failed")
	}
	e.create(e.a, strings.Repeat("a", 24), v1)
	e.create(e.a, "0", v1)
	for _, content := range []string{"", "- a\n- b\n", "just text", "{", "services: {}\n"} {
		_, _, err := e.s.Create(e.ctx, e.a, stacks.NewStack{Name: "c-" + ids.New()[30:], Content: content})
		checkCode(t, "content "+content[:min(len(content), 10)], err, "stack_invalid")
	}
	_, _, err = e.s.Create(e.ctx, e.a, stacks.NewStack{Name: "big", Content: strings.Repeat("#", stacks.MaxContentBytes) + "\na: 1\n"})
	checkCode(t, "content over 256 KiB", err, "validation_failed")
}

// A stack's first revision, and a later one, have the source that their
// request names.
func TestRevisionSource(t *testing.T) {
	e := newEnv(t)
	st, r1, err := e.s.Create(e.ctx, e.a, stacks.NewStack{Name: "cli", Content: v1, Source: stacks.SourceCLI})
	if err != nil || r1.Source != stacks.SourceCLI {
		t.Fatalf("revision 1 = %+v, %v; want the source cli", r1, err)
	}
	r2, err := e.s.AddRevision(e.ctx, e.a, st.ID, stacks.NewRevision{Content: v1 + "#\n", Source: stacks.SourceCLI})
	if err != nil || r2.Source != stacks.SourceCLI || r2.SourceReference != "" {
		t.Errorf("revision 2 = %+v, %v; want the source cli", r2, err)
	}
}

// Revisions are numbered from 1 per stack, never change, and a restore
// copies an older one into a new one.
func TestRevisions(t *testing.T) {
	e := newEnv(t)
	st := e.create(e.a, "hello", v1)
	if st.Latest.Number != 1 {
		t.Fatalf("the new stack's latest revision is %d", st.Latest.Number)
	}
	v2 := strings.Replace(v1, "    ports", "    deploy: {replicas: 2}\n    ports", 1)
	r2, err := e.s.AddRevision(e.ctx, e.a, st.ID, stacks.NewRevision{Content: v2, BaseRevision: new(int64(1))})
	if err != nil || r2.Number != 2 || r2.Source != stacks.SourceAPI {
		t.Fatalf("revision 2 = %+v, %v", r2, err)
	}
	_, err = e.s.AddRevision(e.ctx, e.a, st.ID, stacks.NewRevision{Content: v1 + "#\n", BaseRevision: new(int64(1))})
	checkCode(t, "a stale base revision", err, "revision_conflict")
	if ae, _ := errors.AsType[*apperr.Error](err); ae == nil || len(ae.Details) != 1 || !strings.Contains(ae.Details[0].Message, "2") {
		t.Errorf("the conflict's details are %+v, want the latest number", ae)
	}
	_, err = e.s.AddRevision(e.ctx, e.a, st.ID, stacks.NewRevision{Content: v2})
	checkCode(t, "the latest content", err, "revision_unchanged")

	r3, err := e.s.Restore(e.ctx, e.a, st.ID, 1, "back to one")
	if err != nil || r3.Number != 3 || r3.Content != v1 || r3.Source != stacks.SourceRestore || r3.RestoredFrom != 1 ||
		r3.Description != "back to one" {
		t.Fatalf("the restore = %+v, %v", r3, err)
	}
	_, err = e.s.Restore(e.ctx, e.a, st.ID, 1, "")
	checkCode(t, "restoring the latest content", err, "revision_unchanged")
	_, err = e.s.Restore(e.ctx, e.a, st.ID, 9, "")
	checkCode(t, "restoring a missing revision", err, "revision_not_found")
	for n, want := range map[int64]string{1: v1, 2: v2} {
		r, err := e.s.Revision(e.ctx, e.a, st.ID, n)
		if err != nil || r.Content != want || r.RestoredFrom != 0 {
			t.Errorf("revision %d is %+v, %v", n, r, err)
		}
	}
	list, err := e.s.Revisions(e.ctx, e.a, st.ID, 0, 10)
	if err != nil || len(list) != 3 || list[0].Number != 3 || list[2].Number != 1 || list[0].Content != "" {
		t.Errorf("the revisions are %+v, %v", list, err)
	}
	if page, _ := e.s.Revisions(e.ctx, e.a, st.ID, 3, 1); len(page) != 1 || page[0].Number != 2 {
		t.Errorf("the revisions before 3 are %+v", page)
	}
	if got, latest, err := e.s.Get(e.ctx, e.a, st.ID); err != nil || got.Latest.Number != 3 || latest.Content != v1 {
		t.Errorf("Get = %+v, %+v, %v", got, latest, err)
	}

	// The database refuses to change a stored revision.
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(t.Context(), "UPDATE stack_revisions SET content = 'x: 1' WHERE stack_id = ? AND number = 1", st.ID)
	if err == nil || !strings.Contains(err.Error(), "stack revisions are immutable") {
		t.Errorf("a direct update of a revision = %v", err)
	}

	entries, _ := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.a, ActionPrefix: "stack.revision_created"}, "", 10)
	if len(entries) != 3 || !strings.Contains(string(entries[0].Details), `"restored_from":1`) ||
		!strings.Contains(string(entries[0].Details), `"source":"restore"`) || !strings.Contains(string(entries[0].Details), `"number":3`) {
		t.Errorf("the revisions' events are %d, the newest %s", len(entries), entries[0].Details)
	}
}

// Concurrent revisions get different numbers.
func TestConcurrentRevisions(t *testing.T) {
	e := newEnv(t)
	st := e.create(e.a, "hello", v1)
	var wg sync.WaitGroup
	numbers := make(chan int64, 8)
	for i := range 8 {
		wg.Go(func() {
			r, err := e.s.AddRevision(e.ctx, e.a, st.ID, stacks.NewRevision{Content: v1 + "# " + strconv.Itoa(i) + "\n"})
			if err != nil {
				t.Error(err)
				return
			}
			numbers <- r.Number
		})
	}
	wg.Wait()
	close(numbers)
	seen := map[int64]bool{}
	for n := range numbers {
		if seen[n] || n < 2 || n > 9 {
			t.Errorf("the number %d is repeated or out of 2 to 9", n)
		}
		seen[n] = true
	}
	if len(seen) != 8 {
		t.Errorf("%d distinct numbers, want 8", len(seen))
	}
}

// deployment is a step of a deployment history: an action, a status, and
// whether it reached a worker.
type deployment struct {
	action, status string
	started        bool
}

// record stores the deployments of the stack, in order, a second apart,
// finished at the time, and returns their IDs.
func (e *env) record(projectID, stackID string, at time.Time, history ...deployment) []string {
	e.t.Helper()
	var out []string
	err := e.w.DB.WriteTx(e.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		rev, err := q.LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: stackID})
		if err != nil {
			return err
		}
		for i, d := range history {
			when := at.Add(time.Duration(i) * time.Second)
			params := queries.CreateStackDeploymentParams{
				ID: ids.New(), ProjectID: projectID, StackID: &stackID, Action: d.action, Trigger: "api",
				VariablesUsed: "[]", TimeoutSeconds: 600, CreatedAt: store.TimeToDB(when), CreatedBy: &e.owner.ID,
			}
			if d.action == stacks.ActionDeploy {
				params.RevisionID = &rev.ID
			}
			if d.action == stacks.ActionRefresh {
				params.ServiceName = new("hello_web")
			}
			row, err := q.CreateStackDeployment(ctx, params)
			if err != nil {
				return err
			}
			out = append(out, row.ID)
			if d.started {
				if _, err := q.StartStackDeployment(ctx, queries.StartStackDeploymentParams{
					ProjectID: projectID, ID: row.ID, StartedAt: new(store.TimeToDB(when)),
				}); err != nil {
					return err
				}
			}
			if d.status != stacks.StatusQueued && d.status != stacks.StatusRunning {
				if _, err := q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
					ProjectID: projectID, ID: row.ID, Status: d.status, FinishedAt: new(store.TimeToDB(when)),
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// Whether a stack may be deployed, by its history of deployments.
func TestMayBeDeployed(t *testing.T) {
	e := newEnv(t)
	deploy := func(status string) deployment { return deployment{stacks.ActionDeploy, status, true} }
	remove := func(status string) deployment { return deployment{stacks.ActionRemove, status, true} }
	for name, tt := range map[string]struct {
		history []deployment
		want    bool
	}{
		"none":                               {nil, false},
		"a failed deploy":                    {[]deployment{deploy(stacks.StatusFailed)}, true},
		"a succeeded deploy":                 {[]deployment{deploy(stacks.StatusSucceeded)}, true},
		"a cancelled deploy that started":    {[]deployment{deploy(stacks.StatusCancelled)}, true},
		"a succeeded remove after a deploy":  {[]deployment{deploy(stacks.StatusSucceeded), remove(stacks.StatusSucceeded)}, false},
		"a failed remove":                    {[]deployment{deploy(stacks.StatusSucceeded), remove(stacks.StatusFailed)}, true},
		"a queued deploy that never started": {[]deployment{{stacks.ActionDeploy, stacks.StatusQueued, false}}, false},
		"a cancelled deploy that never started": {[]deployment{
			deploy(stacks.StatusSucceeded), remove(stacks.StatusSucceeded), {stacks.ActionDeploy, stacks.StatusCancelled, false},
		}, false},
		"a deploy running": {[]deployment{{stacks.ActionDeploy, stacks.StatusRunning, true}}, true},
		// A service's refresh (DEP-07) leaves the stack deployed.
		"a refresh after a deploy": {[]deployment{deploy(stacks.StatusSucceeded),
			{stacks.ActionRefresh, stacks.StatusSucceeded, true}}, true},
	} {
		st := e.create(e.a, "s-"+ids.New()[24:], v1)
		e.record(e.a, st.ID, time.Now(), tt.history...)
		var got bool
		err := e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			var err error
			got, err = stacks.MayBeDeployed(ctx, q, e.a, st.ID)
			return err
		})
		if err != nil || got != tt.want {
			t.Errorf("%s: MayBeDeployed = %v, %v; want %v", name, got, err, tt.want)
		}
	}
}

// A stack that may be deployed, or has a deployment in progress, can't be
// deleted, and neither can its project; one that was removed can.
func TestDeleteGuards(t *testing.T) {
	e := newEnv(t)
	deployed := e.create(e.a, "deployed", v1)
	e.record(e.a, deployed.ID, time.Now(), deployment{stacks.ActionDeploy, stacks.StatusSucceeded, true})
	err := e.s.Delete(e.ctx, e.a, deployed.ID)
	checkCode(t, "deleting a deployed stack", err, "stack_deployed")
	p, _ := e.projects.Get(e.ctx, e.a)
	err = e.projects.Delete(e.ctx, e.a, p.Name)
	checkCode(t, "deleting a project with a deployed stack", err, "stacks_deployed")
	if ae, _ := errors.AsType[*apperr.Error](err); ae == nil || len(ae.Details) != 1 ||
		ae.Details[0].Location != "stack."+deployed.ID || ae.Details[0].Message != "deployed" {
		t.Errorf("the project's refusal names %+v", ae)
	}

	busy := e.create(e.a, "busy", v1)
	e.record(e.a, busy.ID, time.Now(), deployment{stacks.ActionDeploy, stacks.StatusQueued, false})
	checkCode(t, "deleting a stack with a queued deployment", e.s.Delete(e.ctx, e.a, busy.ID), "deployment_in_progress")

	removed := e.create(e.a, "removed", v1)
	e.record(e.a, removed.ID, time.Now(), deployment{stacks.ActionDeploy, stacks.StatusSucceeded, true},
		deployment{stacks.ActionRemove, stacks.StatusSucceeded, true})
	if err := e.s.Delete(e.ctx, e.a, removed.ID); err != nil {
		t.Errorf("deleting a removed stack = %v", err)
	}
	if _, _, err := e.s.Get(e.ctx, e.a, removed.ID); !errors.Is(err, stacks.ErrNotFound) {
		t.Errorf("the deleted stack = %v", err)
	}
	checkCode(t, "deleting A's stack through B", e.s.Delete(e.ctx, e.b, deployed.ID), "stack_not_found")

	// A project whose stacks were never deployed is deleted, with them.
	e.create(e.b, "never", v1)
	pb, _ := e.projects.Get(e.ctx, e.b)
	if err := e.projects.Delete(e.ctx, e.b, pb.Name); err != nil {
		t.Errorf("deleting a project without deployed stacks = %v", err)
	}
}

// Retention deletes the old finished deployments, but each stack's most
// recent started one, however old.
func TestPrune(t *testing.T) {
	e := newEnv(t)
	st := e.create(e.a, "hello", v1)
	old := time.Now().Add(-1000 * time.Hour)
	ids := e.record(e.a, st.ID, old,
		deployment{stacks.ActionDeploy, stacks.StatusFailed, true},
		deployment{stacks.ActionDeploy, stacks.StatusSucceeded, true},
		deployment{stacks.ActionDeploy, stacks.StatusCancelled, false})
	other := e.create(e.a, "other", v1)
	recent := e.record(e.a, other.ID, time.Now(), deployment{stacks.ActionDeploy, stacks.StatusSucceeded, true})

	n, err := e.s.Prune(t.Context(), time.Now().Add(-time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("Prune = %d, %v; want the 2 old deployments that aren't the most recent started", n, err)
	}
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var left []string
	for _, id := range append(ids, recent...) {
		var got string
		_ = db.QueryRowContext(t.Context(), "SELECT id FROM stack_deployments WHERE id = ?", id).Scan(&got)
		if got != "" {
			left = append(left, got)
		}
	}
	if len(left) != 2 || left[0] != ids[1] || left[1] != recent[0] {
		t.Errorf("the deployments left are %v, want %v and %v", left, ids[1], recent[0])
	}
	// MayBeDeployed still knows.
	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		got, err := stacks.MayBeDeployed(ctx, q, e.a, st.ID)
		if err == nil && !got {
			t.Error("after the retention, the stack doesn't count as deployed")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Updating changes the description only, and records stack.updated.
func TestUpdate(t *testing.T) {
	e := newEnv(t)
	st := e.create(e.a, "hello", v1)
	got, err := e.s.Update(e.ctx, e.a, st.ID, new("the greeting"))
	if err != nil || got.Description != "the greeting" || got.Name != "hello" || got.Latest.Number != 1 {
		t.Errorf("Update = %+v, %v", got, err)
	}
	entries, _ := e.w.Audit.List(t.Context(), audit.Filter{ProjectID: e.a, ActionPrefix: "stack."}, "", 10)
	var actions []string
	for _, en := range entries {
		actions = append(actions, string(en.Action))
	}
	if strings.Join(actions, ",") != "stack.updated,stack.revision_created,stack.created" {
		t.Errorf("the events are %v", actions)
	}
	var d map[string]any
	_ = json.Unmarshal(entries[0].Details, &d)
	if f, _ := d["fields"].([]any); len(f) != 1 || f[0] != "description" {
		t.Errorf("stack.updated's details are %s", entries[0].Details)
	}
}

// Saving validates the file against the project's variables: a missing
// variable is only a warning, and the revision saves; a secret one
// interpolated refuses it, at its line and column.
func TestSaveValidates(t *testing.T) {
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), keys)
	s := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, slog.New(slog.DiscardHandler), stacks.Config{})
	owner := w.User(t)
	ctx := testworld.As(t.Context(), owner)
	p := w.Project(t, owner)
	if _, err := vars.Create(ctx, p, variables.NewVariable{Name: "DB_PASSWORD", Secret: true,
		Value: secret.FromString("correct horse battery")}); err != nil {
		t.Fatal(err)
	}

	st, _, err := s.Create(ctx, p, stacks.NewStack{Name: "hello", Content: "services:\n  web:\n    image: app:${TAG}\n"})
	if err != nil {
		t.Fatalf("a file with a missing variable = %v", err)
	}
	report, err := s.Validate(ctx, p, "services:\n  web:\n    image: app:${TAG}\n", "hello")
	if err != nil || !report.Valid || len(report.Warnings) != 1 || !slices.Equal(report.Missing, []string{"TAG"}) {
		t.Errorf("its report = %+v, %v", report, err)
	}
	_, err = s.AddRevision(ctx, p, st.ID, stacks.NewRevision{
		Content: "services:\n  web:\n    image: app\n    environment:\n      PW: ${DB_PASSWORD}\n",
	})
	checkCode(t, "a secret variable interpolated", err, "stack_invalid")
	if ae, _ := errors.AsType[*apperr.Error](err); ae == nil || len(ae.Details) != 1 || ae.Details[0].Line != 5 ||
		ae.Details[0].Column != 11 || ae.Details[0].Location != "services.web.environment.PW" {
		t.Errorf("the refusal's details are %+v", ae)
	}
	_, err = s.AddRevision(ctx, p, st.ID, stacks.NewRevision{
		Content: "services:\n  web:\n    image: app\n    secrets: [pw]\nsecrets:\n  pw:\n    environment: DB_PASSWORD\n",
	})
	if err != nil {
		t.Errorf("a secret variable as a secret = %v", err)
	}
	_, err = s.Validate(ctx, p, "services: {}", "Not A Name")
	checkCode(t, "an invalid stack name", err, "validation_failed")
}

// Missing has the variables that the latest revisions need and nobody has, and
// whether each is only ever a Swarm secret.
func TestMissing(t *testing.T) {
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), keys)
	s := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, slog.New(slog.DiscardHandler), stacks.Config{})
	owner := w.User(t)
	ctx, p := testworld.As(t.Context(), owner), w.Project(t, owner)
	if _, err := vars.Create(ctx, p, variables.NewVariable{Name: "TAG", Value: secret.FromString("1")}); err != nil {
		t.Fatal(err)
	}
	create := func(name, content string) string {
		st, _, err := s.Create(ctx, p, stacks.NewStack{Name: name, Content: content})
		if err != nil {
			t.Fatal(err)
		}
		return st.ID
	}
	create("fine", "services:\n  web:\n    image: app:${TAG}-${SUFFIX:-x}\n")
	needy := create("needy", "services:\n  web:\n    image: app:${OTHER}\n    secrets: [pw, both]\n    environment:\n      X: ${BOTH}\n"+
		"secrets:\n  pw:\n    environment: PW\n  both:\n    environment: BOTH\n")
	fixed := create("fixed", "services:\n  web:\n    image: app:${OTHER}\n")
	if _, err := s.AddRevision(ctx, p, fixed, stacks.NewRevision{Content: "services:\n  web:\n    image: app\n"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Missing(ctx, p)
	if err != nil || len(got) != 1 || !slices.Equal(got[needy], []stacks.MissingVariable{{Name: "BOTH"}, {Name: "OTHER"}, {Name: "PW", Secret: true}}) {
		t.Errorf("the missing variables are %+v, %v", got, err)
	}
	_, err = s.Missing(testworld.As(t.Context(), w.User(t)), p)
	checkCode(t, "an outsider's Missing", err, "project_not_found")
}
