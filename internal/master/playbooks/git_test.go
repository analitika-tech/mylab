package playbooks_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// The names of a folder's files, as GitFiles reads them.
func TestGitFiles(t *testing.T) {
	const folder = "projects/web/playbooks/"
	var files []gitfetch.File
	for _, p := range []string{
		"projects/web/playbooks/node-setup.yml",
		"projects/web/playbooks/backup.yaml",
		"projects/web/playbooks/twin.yml",
		"projects/web/playbooks/twin.yaml",
		"projects/web/playbooks/README.md",
		"projects/web/playbooks/notes.yml.bak",
		"projects/web/playbooks/.ansible-lint.yml",
		"projects/web/playbooks/.yml",
		"projects/web/playbooks/ padded.yml",
		"projects/web/playbooks/" + strings.Repeat("x", 101) + ".yml",
		"projects/web/playbooks/setup/cloud-init.yml",
		"projects/web/web.yml",
		"projects/web2/playbooks/other.yml",
	} {
		files = append(files, gitfetch.File{Path: p, Content: []byte("# " + p)})
	}
	found, names, problems := playbooks.GitFiles(folder, files,
		[]string{"projects/web/playbooks/linked.yml", "projects/web/playbooks/backup.yml"})

	var got []string
	for _, f := range found {
		got = append(got, f.Name+"="+f.Path)
		if f.Content != "# "+f.Path {
			t.Errorf("%s's content is %q", f.Path, f.Content)
		}
	}
	if want := []string{"node-setup=projects/web/playbooks/node-setup.yml"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if want := []string{"backup", "linked", "node-setup", "twin"}; !slices.Equal(slices.Sorted(keys(names)), want) {
		t.Errorf("the names are %q, want %q", slices.Sorted(keys(names)), want)
	}
	var paths []string
	for _, p := range problems {
		paths = append(paths, p.Path)
	}
	slices.Sort(paths)
	want := []string{
		"projects/web/playbooks/ padded.yml",
		"projects/web/playbooks/backup.yaml",
		"projects/web/playbooks/backup.yml",
		"projects/web/playbooks/twin.yaml",
		"projects/web/playbooks/twin.yml",
		"projects/web/playbooks/" + strings.Repeat("x", 101) + ".yml",
	}
	if !slices.Equal(paths, want) {
		t.Errorf("the problems are about %q, want %q", paths, want)
	}
	for _, p := range problems {
		if p.Path == "projects/web/playbooks/twin.yml" &&
			p.Message != "would be the playbook twin, as projects/web/playbooks/twin.yaml would: neither is applied until "+
				"one of them is renamed or removed" {
			t.Errorf("the clash's problem is %q", p.Message)
		}
	}
}

func keys(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// gitEnv is a world with GitOps, whose syncs run and write the projects'
// playbooks, a repository served by git itself, and project web's
// maintainer.
type gitEnv struct {
	w          *testworld.World
	git        *gitops.Service
	s          *playbooks.Service
	repo       *gitfetchtest.Repo
	admin      users.User
	maintainer users.User
	web        string
	target     gitops.Target
}

// newGitEnv returns a project, web, whose maintainer binds it to a
// repository of the files. Each of before runs once web and its maintainer
// exist, and before the binding does: creating the binding wakes the
// syncer, whose first sync may come at any time from then on.
func newGitEnv(t *testing.T, files map[string]string, before ...func(*gitEnv)) *gitEnv {
	t.Helper()
	s, w, _ := newService(t)
	g := gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: discard()},
		gitops.Config{Fetcher: &gitfetch.Client{Allowed: func(netip.Addr) bool { return true }}, Tick: 50 * time.Millisecond})
	s.FollowGit(g)
	if err := g.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Syncer().Stop(context.Background()) })
	e := &gitEnv{w: w, git: g, s: s, admin: w.User(t, rbac.AdminRole), maintainer: w.User(t)}
	e.web = w.Project(t, e.admin)
	rename(t, w, e.web, "web")
	w.Bind(t, e.web, e.maintainer, rbac.MaintainerRole)
	e.target = gitops.ProjectTarget(e.web)
	e.repo = gitfetchtest.NewRepo(t, true, files)
	srv := gitfetchtest.ServeHTTP(t, e.repo, "", "")
	r, err := g.Create(testworld.As(t.Context(), e.admin), gitops.NewRepository{URL: srv.URL + "/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range before {
		f(e)
	}
	if _, err := g.CreateBinding(e.as(e.maintainer), e.target, gitops.NewBinding{RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *gitEnv) as(u users.User) context.Context { return testworld.As(context.Background(), u) }

// sync syncs the binding's repository, and returns the binding.
func (e *gitEnv) sync(t *testing.T) gitops.Binding {
	t.Helper()
	res, err := e.git.SyncBinding(e.as(e.maintainer), e.target)
	if err != nil || !res.OK() {
		t.Fatalf("a sync = %+v, %v", res, err)
	}
	b, err := e.git.GetBinding(e.as(e.maintainer), e.target)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != gitops.StatusOK || b.LastCommit != res.Commit {
		t.Fatalf("the binding after a sync: %+v", b)
	}
	return b
}

// get returns the project's playbook called name, or fails t.
func (e *gitEnv) get(t *testing.T, name string) playbooks.Playbook {
	t.Helper()
	list, err := e.s.List(e.as(e.maintainer), e.web, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Name == name {
			pb, err := e.s.Get(e.as(e.maintainer), e.web, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			return pb
		}
	}
	t.Fatalf("the project has no playbook %s", name)
	return playbooks.Playbook{}
}

// exists reports whether the project has a playbook called name.
func (e *gitEnv) exists(t *testing.T, name string) bool {
	t.Helper()
	list, err := e.s.List(e.as(e.maintainer), e.web, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(list, func(p playbooks.Summary) bool { return p.Name == name })
}

// problems returns the binding's problems, as "path: message".
func problems(b gitops.Binding) []string {
	var out []string
	for _, p := range b.Problems {
		out = append(out, p.Path+": "+p.Message)
	}
	return out
}

func hasProblem(b gitops.Binding, path, message string) bool {
	return slices.ContainsFunc(b.Problems, func(p gitops.Problem) bool {
		return p.Path == path && strings.Contains(p.Message, message)
	})
}

func rename(t *testing.T, w *testworld.World, id, name string) {
	t.Helper()
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		p, err := q.GetProject(ctx, id)
		if err != nil {
			return err
		}
		_, err = q.UpdateProject(ctx, queries.UpdateProjectParams{
			ID: id, Name: name, Description: p.Description, ServerExec: &p.ServerExec, UpdatedAt: p.UpdatedAt, UpdatedBy: p.UpdatedBy,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func errCode(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// The playbooks of the tests from git.
var (
	gitPing   = lines("- hosts: all", "  tasks:", "    - ansible.builtin.ping:")
	gitPing2  = lines("- hosts: all", "  gather_facts: false", "  tasks:", "    - ansible.builtin.ping:")
	gitPing3  = lines("- hosts: managers", "  tasks:", "    - ansible.builtin.ping:")
	gitLocal  = lines("- hosts: localhost", "  tasks:", "    - ansible.builtin.ping:")
	gitCheck  = lines("- hosts: all", "  tasks:", "    - ansible.builtin.command: hostname")
	gitDebug  = lines("- hosts: all", "  tasks:", "    - ansible.builtin.debug:", "        msg: hello")
	gitLayout = map[string]string{
		"projects/web/playbooks/ping.yml":              gitPing,
		"projects/web/playbooks/bad.yml":               gitLocal,
		"projects/web/playbooks/adopted.yml":           gitCheck,
		"projects/web/playbooks/edited.yaml":           gitDebug,
		"projects/web/playbooks/twin.yml":              gitPing,
		"projects/web/playbooks/twin.yaml":             gitPing,
		"projects/web/playbooks/README.md":             "# The playbooks\n",
		"projects/web/playbooks/.ansible-lint.yml":     "skip_list: []\n",
		"projects/web/playbooks/setup/cloud-init.yml":  "#cloud-config\n",
		"projects/web/docs/README.md":                  "# Web\n",
		"projects/web2/playbooks/other.yml":            gitPing,
		"playbooks/platform.yml":                       gitLocal,
		"projects/web/playbooks/setup/install-node.sh": "#!/bin/sh\n",
	}
)

// A project binding's playbooks/: the first sync creates and adopts them,
// a push updates them and never runs one, what git manages can't be changed
// otherwise until it's detached, and a file that's gone marks its playbook
// missing, which stays.
func TestPlaybooksFromGit(t *testing.T) {
	// Two playbooks were there before the binding: one is the file, and one
	// isn't. They're created before it, since the syncer may sync as soon
	// as the binding exists, and would then create adopted itself.
	var adopted, edited playbooks.Playbook
	e := newGitEnv(t, gitLayout, func(e *gitEnv) {
		ctx := e.as(e.maintainer)
		var err error
		if adopted, err = e.s.Create(ctx, e.web, playbooks.NewPlaybook{Name: "adopted", Content: gitCheck, Description: "Kept"}); err != nil {
			t.Fatal(err)
		}
		if edited, err = e.s.Create(ctx, e.web, playbooks.NewPlaybook{Name: "edited", Content: gitPing}); err != nil {
			t.Fatal(err)
		}
	})
	ctx := e.as(e.maintainer)
	head := gitfetchtest.Run(t, e.repo.Work, "rev-parse", "HEAD")

	// The first sync.
	b := e.sync(t)
	ping := e.get(t, "ping")
	if ping.Version != 1 || ping.Content != gitPing || !ping.ManagedByGit() || ping.Git == nil ||
		ping.Git.Commit != head || ping.Git.Subject != "First commit" || ping.Git.Path != "projects/web/playbooks/ping.yml" ||
		ping.Git.BindingID != b.ID || ping.Git.Missing || ping.CreatedBy != e.maintainer.ID {
		t.Errorf("ping from git = %+v, %+v", ping, ping.Git)
	}
	if got := e.get(t, "adopted"); got.Version != 1 || !got.ManagedByGit() || got.Description != "Kept" || got.ID != adopted.ID {
		t.Errorf("the adopted playbook = %+v: the same version, managed by git", got)
	}
	if got := e.get(t, "edited"); got.Version != 2 || got.Content != gitDebug || !got.ManagedByGit() || got.ID != edited.ID ||
		got.Git.Path != "projects/web/playbooks/edited.yaml" {
		t.Errorf("the adopted playbook whose file differs = %+v: version 2, the file's content", got)
	}
	for _, name := range []string{"bad", "twin", "README", "cloud-init", ".ansible-lint", "other", "platform"} {
		if e.exists(t, name) {
			t.Errorf("the project has a playbook %s", name)
		}
	}
	if !hasProblem(b, "projects/web/playbooks/bad.yml", "1:10: content[0].hosts: targets localhost") ||
		!hasProblem(b, "projects/web/playbooks/twin.yml", "would be the playbook twin") ||
		!hasProblem(b, "projects/web/playbooks/twin.yaml", "would be the playbook twin") || len(b.Problems) != 3 {
		t.Errorf("the binding's problems are %q", problems(b))
	}
	if runs, err := e.w.DB.Read().ListPlaybookRuns(t.Context(), queries.ListPlaybookRunsParams{
		ProjectID: e.web, BeforeID: "~", RowLimit: 10,
	}); err != nil || len(runs) != 0 {
		t.Errorf("a sync started the runs %+v, %v", runs, err)
	}
	events, err := e.w.Audit.List(t.Context(), audit.Filter{TargetType: playbooks.TargetType, TargetID: ping.ID}, "", 10)
	if err != nil || len(events) != 1 || events[0].Action != audit.PlaybookCreated || events[0].Actor.Type != audit.ActorSystem ||
		!strings.Contains(string(events[0].Details), `"commit":"`+head+`"`) {
		t.Errorf("ping's events = %+v, %v", events, err)
	}

	// Changes through the API are refused.
	if _, err := e.s.Update(ctx, e.web, ping.ID, playbooks.Update{Description: new("Mine")}); errCode(err) != "managed_by_git" {
		t.Errorf("an update of ping = %v, want managed_by_git", err)
	}
	if err := e.s.Delete(ctx, e.web, ping.ID); errCode(err) != "managed_by_git" {
		t.Errorf("a deletion of ping = %v, want managed_by_git", err)
	}

	// A push updates ping alone; bad.yml's problem stays.
	next := e.repo.Commit(t, "Gather no facts", map[string]string{"projects/web/playbooks/ping.yml": gitPing2})
	b = e.sync(t)
	if got := e.get(t, "ping"); got.Version != 2 || got.Content != gitPing2 || got.Git.Commit != next || got.Git.Subject != "Gather no facts" {
		t.Errorf("ping after a push = %+v %+v", got, got.Git)
	}
	if got := e.get(t, "adopted"); got.Version != 1 || got.Git.Commit != head {
		t.Errorf("adopted after a push of ping = %+v %+v", got, got.Git)
	}
	if !hasProblem(b, "projects/web/playbooks/bad.yml", "targets localhost") || len(b.Problems) != 3 {
		t.Errorf("the problems after a push of ping are %q", problems(b))
	}

	// Detached, ping is a normal playbook, whose file the binding skips.
	detached, err := e.s.Detach(ctx, e.web, ping.ID)
	if err != nil || detached.ManagedByGit() || !detached.Git.Detached {
		t.Fatalf("Detach = %+v, %v", detached, err)
	}
	if again, err := e.s.Detach(ctx, e.web, ping.ID); err != nil || again.ManagedByGit() {
		t.Errorf("a second Detach = %+v, %v", again, err)
	}
	if mine, err := e.s.Update(ctx, e.web, ping.ID, playbooks.Update{Content: new(gitCheck)}); err != nil || mine.Version != 3 {
		t.Fatalf("an update of the detached ping = %+v, %v", mine, err)
	}
	e.repo.Commit(t, "Ping the managers", map[string]string{"projects/web/playbooks/ping.yml": gitPing3})
	b = e.sync(t)
	if got := e.get(t, "ping"); got.Version != 3 || got.Content != gitCheck || got.ManagedByGit() {
		t.Errorf("the detached ping after a push = %+v", got)
	}
	if !hasProblem(b, "projects/web/playbooks/ping.yml", "the playbook ping is detached from git") {
		t.Errorf("the problems with a detached ping are %q", problems(b))
	}

	// Attached again, it takes its file, at the next sync, which reads the
	// whole folder although the head hasn't moved.
	attached, err := e.s.Attach(ctx, e.web, ping.ID)
	if err != nil || !attached.ManagedByGit() || attached.Version != 3 {
		t.Fatalf("Attach = %+v, %v", attached, err)
	}
	b = e.sync(t)
	if got := e.get(t, "ping"); got.Version != 4 || got.Content != gitPing3 || !got.ManagedByGit() {
		t.Errorf("the attached ping after the sync = %+v", got)
	}
	if hasProblem(b, "projects/web/playbooks/ping.yml", "detached") {
		t.Errorf("the problems with the attached ping are %q", problems(b))
	}

	// A file that's gone marks its playbook, which stays; back, it isn't.
	gitfetchtest.Run(t, e.repo.Work, "rm", "-q", "projects/web/playbooks/ping.yml")
	e.repo.Commit(t, "Remove ping", nil)
	e.sync(t)
	if got := e.get(t, "ping"); got.Version != 4 || !got.Git.Missing || !got.ManagedByGit() {
		t.Errorf("ping without its file = %+v %+v", got, got.Git)
	}
	if list, _ := e.s.List(ctx, e.web, "", 100); !slices.ContainsFunc(list, func(p playbooks.Summary) bool {
		return p.Name == "ping" && p.MissingFromGit && p.ManagedByGit
	}) {
		t.Errorf("the list doesn't say that ping is missing from git: %+v", list)
	}
	if err := e.s.Delete(ctx, e.web, ping.ID); errCode(err) != "managed_by_git" {
		t.Errorf("a deletion of the missing ping = %v, want managed_by_git", err)
	}
	e.repo.Commit(t, "Ping again", map[string]string{"projects/web/playbooks/ping.yml": gitPing3})
	e.sync(t)
	if got := e.get(t, "ping"); got.Version != 4 || got.Git.Missing {
		t.Errorf("ping with its file back = %+v %+v", got, got.Git)
	}

	// A fixed file is created; the twins are refused until one goes.
	gitfetchtest.Run(t, e.repo.Work, "rm", "-q", "projects/web/playbooks/twin.yaml")
	e.repo.Commit(t, "Fix bad, one twin", map[string]string{"projects/web/playbooks/bad.yml": gitPing})
	b = e.sync(t)
	if got := e.get(t, "bad"); got.Version != 1 || !got.ManagedByGit() {
		t.Errorf("the fixed bad = %+v", got)
	}
	if got := e.get(t, "twin"); got.Git.Path != "projects/web/playbooks/twin.yml" {
		t.Errorf("the twin = %+v", got.Git)
	}
	if len(b.Problems) != 0 {
		t.Errorf("the problems after the fixes are %q", problems(b))
	}

	// Others than playbooks.read don't see it, and detach and attach need
	// playbooks.update; a playbook that didn't come from git has neither.
	viewer := e.w.User(t)
	e.w.Bind(t, e.web, viewer, rbac.ViewerRole)
	if _, err := e.s.Detach(e.as(viewer), e.web, ping.ID); errCode(err) != rbac.CodePermissionDenied {
		t.Errorf("Detach as a viewer = %v", err)
	}
	mine, err := e.s.Create(ctx, e.web, playbooks.NewPlaybook{Name: "mine", Content: gitPing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Detach(ctx, e.web, mine.ID); errCode(err) != "playbook_not_from_git" {
		t.Errorf("Detach of a playbook of the API's = %v", err)
	}
	if _, err := e.s.Attach(ctx, e.web, mine.ID); errCode(err) != "playbook_not_from_git" {
		t.Errorf("Attach of a playbook of the API's = %v", err)
	}

	// The binding's deletion leaves its playbooks, as normal ones.
	if err := e.git.DeleteBinding(ctx, e.target); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, "ping"); got.ManagedByGit() || got.Git != nil || got.Version != 4 {
		t.Errorf("ping without its binding = %+v", got)
	}
	if _, err := e.s.Update(ctx, e.web, ping.ID, playbooks.Update{Description: new("Mine now")}); err != nil {
		t.Errorf("an update of ping without its binding = %v", err)
	}
}

// A binding writes only what its user may: a new playbook needs
// playbooks.create, and a new version playbooks.update.
func TestPlaybooksFromGitNeedTheUsersPermissions(t *testing.T) {
	e := newGitEnv(t, map[string]string{"projects/web/playbooks/ping.yml": gitPing})
	e.sync(t)
	// The maintainer's role now holds git_bindings.manage, but neither
	// playbooks.create nor playbooks.update. The role is granted first, so
	// that the binding's user never lacks git_bindings.manage, which would
	// pause it.
	role := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.PlaybooksRead, rbac.GitBindingsManage)
	e.w.Bind(t, e.web, e.maintainer, role.Name)
	e.w.Unbind(t, e.web, e.maintainer, rbac.MaintainerRole)
	e.repo.Commit(t, "More", map[string]string{
		"projects/web/playbooks/ping.yml": gitPing2,
		"projects/web/playbooks/new.yml":  gitPing,
	})
	b := e.sync(t)
	if e.exists(t, "new") || e.get(t, "ping").Version != 1 {
		t.Errorf("a sync wrote what its user may not")
	}
	if !hasProblem(b, "projects/web/playbooks/new.yml", "doesn't hold playbooks.create in the project: the playbook new isn't created") ||
		!hasProblem(b, "projects/web/playbooks/ping.yml", "doesn't hold playbooks.update in the project: the playbook ping isn't updated") {
		t.Errorf("the problems are %q", problems(b))
	}
}
