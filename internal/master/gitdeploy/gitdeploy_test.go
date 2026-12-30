package gitdeploy_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/gitdeploy"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/protocol"
)

// The Compose files of the tests' stacks.
const (
	calmV1 = "services:\n  app:\n    image: registry:5000/busybox:1.38.0\n    command: [sleep, \"86400\"]\n"
	calmV2 = calmV1 + "    environment:\n      REV: \"2\"\n"
	calmV3 = calmV1 + "    environment:\n      REV: \"3\"\n"
)

// configMap returns a ConfigMap named name, in no namespace, with the
// value.
func configMap(name, value string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\ndata:\n  value: \"" + value + "\"\n"
}

// deployer is the deployments' fake, which records each binding's deploy,
// once its check passes.
type deployer struct {
	mu      sync.Mutex
	deploys []deployments.GitDeploy
}

func (d *deployer) DeployFromGit(ctx context.Context, _ string, g deployments.GitDeploy) (deployments.RefreshResult, error) {
	if g.Check != nil {
		if err := g.Check(ctx); err != nil {
			return deployments.RefreshResult{}, err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deploys = append(d.deploys, g)
	return deployments.RefreshResult{Outcome: deployments.OutcomeStarted}, nil
}

// take returns the deploys since the last take.
func (d *deployer) take() []deployments.GitDeploy {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.deploys
	d.deploys = nil
	return out
}

type cluster struct{}

func (cluster) Create(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (cluster) Delete(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (cluster) Namespaces(context.Context, string) (map[string]string, error) { return nil, nil }

type nopNamespaces struct{}

func (nopNamespaces) Updated(context.Context, namespaces.Namespace, bool) error { return nil }

type nopResources struct{}

func (nopResources) Updated(context.Context, resources.Resource, bool) error { return nil }

// env is a project, Swarm's or Kubernetes', named web or kube, whose
// maintainer binds its folder of a repository served by git itself, with
// GitOps' syncs running, and the stacks and resources following them.
type env struct {
	w          *testworld.World
	git        *gitops.Service
	stacks     *stacks.Service
	resources  *resources.Service
	dep        *deployer
	repo       *gitfetchtest.Repo
	repoID     string
	admin      users.User
	maintainer users.User
	project    string
	target     gitops.Target
}

func newEnv(t *testing.T, clusterType projects.ClusterType, name string, files map[string]string) *env {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	e := &env{w: w, admin: w.User(t, rbac.AdminRole), maintainer: w.User(t), dep: &deployer{}}
	e.stacks = stacks.New(w.DB, w.RBAC, prj, nil, w.Audit, log, stacks.Config{Retention: time.Hour})
	e.resources = resources.New(w.DB, w.RBAC, nil, w.Audit, nopResources{})
	e.git = gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: log},
		gitops.Config{Fetcher: &gitfetch.Client{Allowed: func(netip.Addr) bool { return true }}, Tick: 50 * time.Millisecond})
	gitdeploy.New(gitdeploy.Deps{DB: w.DB, Git: e.git, Projects: prj, Stacks: e.stacks, Resources: e.resources,
		Deployments: e.dep, Log: log}).Follow()
	if err := e.git.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.git.Syncer().Stop(context.Background()) })

	e.project = w.ProjectOf(t, e.admin, string(clusterType))
	rename(t, w, e.project, name)
	w.Bind(t, e.project, e.maintainer, rbac.MaintainerRole)
	if clusterType == projects.Kubernetes {
		ns := namespaces.New(w.DB, w.RBAC, prj, w.Audit, cluster{}, nopNamespaces{})
		if _, err := ns.Create(e.as(e.admin), e.project, namespaces.NewNamespace{Name: "shop"}); err != nil {
			t.Fatal(err)
		}
	}
	e.target = gitops.ProjectTarget(e.project)
	e.repo = gitfetchtest.NewRepo(t, true, files)
	srv := gitfetchtest.ServeHTTP(t, e.repo, "", "")
	r, err := e.git.Create(e.as(e.admin), gitops.NewRepository{URL: srv.URL + "/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	e.repoID = r.ID
	return e
}

func (e *env) as(u users.User) context.Context { return testworld.As(context.Background(), u) }

// bind binds the project's folder, as its maintainer, and syncs.
func (e *env) bind(t *testing.T, autoDeploy bool) gitops.Binding {
	t.Helper()
	if _, err := e.git.CreateBinding(e.as(e.maintainer), e.target, gitops.NewBinding{RepositoryID: e.repoID,
		AutoDeploy: autoDeploy}); err != nil {
		t.Fatal(err)
	}
	return e.sync(t)
}

// sync syncs the binding's repository, and returns the binding.
func (e *env) sync(t *testing.T) gitops.Binding {
	t.Helper()
	res, err := e.git.SyncBinding(e.as(e.admin), e.target)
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

// push commits the files, a nil one removed, and syncs.
func (e *env) push(t *testing.T, message string, files map[string]*string) (string, gitops.Binding) {
	t.Helper()
	write := map[string]string{}
	for path, content := range files {
		if content == nil {
			if err := os.Remove(filepath.Join(e.repo.Work, filepath.FromSlash(path))); err != nil {
				t.Fatal(err)
			}
			continue
		}
		write[path] = *content
	}
	head := e.repo.Commit(t, message, write)
	return head, e.sync(t)
}

// stack returns the project's stack called name, with its latest revision.
func (e *env) stack(t *testing.T, name string) (stacks.Stack, stacks.Revision) {
	t.Helper()
	list, err := e.stacks.List(e.as(e.maintainer), e.project, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range list {
		if st.Name == name {
			st, rev, err := e.stacks.Get(e.as(e.maintainer), e.project, st.ID)
			if err != nil {
				t.Fatal(err)
			}
			return st, rev
		}
	}
	t.Fatalf("the project has no stack %s", name)
	return stacks.Stack{}, stacks.Revision{}
}

// resource returns the project's resource called name, with its latest
// revision and its objects.
func (e *env) resource(t *testing.T, name string) (resources.Resource, resources.Revision, []resources.Object) {
	t.Helper()
	list, err := e.resources.List(e.as(e.maintainer), e.project, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.Name == name {
			r, rev, objs, err := e.resources.Get(e.as(e.maintainer), e.project, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			return r, rev, objs
		}
	}
	t.Fatalf("the project has no resource %s", name)
	return resources.Resource{}, resources.Revision{}, nil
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

func errCode(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

// The folders that the names of a Swarm project's stacks come from.
func TestStackNamer(t *testing.T) {
	name := gitdeploy.StackNamer("projects/web/")
	for path, want := range map[string]string{
		"projects/web/caddy-stack/compose.yaml": "caddy-stack",
		"projects/web/web/compose.yaml":         "web",
		"projects/web/web/compose.yml":          "",
		"projects/web/web/other.yaml":           "",
		"projects/web/compose.yaml":             "",
		"projects/web/a/b/compose.yaml":         "",
		"projects/web/docs/compose.yaml":        "",
		"projects/web/playbooks/compose.yaml":   "",
		"projects/web/.github/compose.yaml":     "",
		"projects/web2/web/compose.yaml":        "",
	} {
		got, problem, ok := name(path)
		if got != want || ok != (want != "") || problem != "" {
			t.Errorf("%s names %q, %q, %v; want %q", path, got, problem, ok, want)
		}
	}
	if got, problem, ok := name("projects/web/Bad_Name/compose.yaml"); got != "Bad_Name" || !ok ||
		!strings.Contains(problem, "isn't a stack's name") {
		t.Errorf("Bad_Name names %q, %q, %v", got, problem, ok)
	}
}

// The files that the names of a Kubernetes project's resources come from.
func TestResourceNamer(t *testing.T) {
	name := gitdeploy.ResourceNamer("")
	for path, want := range map[string]string{
		"shop/whoami.yaml":     "whoami",
		"shop/whoami.yml":      "whoami",
		"shop/README.md":       "",
		"shop/.lint.yaml":      "",
		"shop/sub/x.yaml":      "",
		"whoami.yaml":          "",
		"docs/x.yaml":          "",
		"playbooks/setup.yaml": "",
	} {
		got, problem, ok := name(path)
		if got != want || ok != (want != "") || problem != "" {
			t.Errorf("%s names %q, %q, %v; want %q", path, got, problem, ok, want)
		}
	}
	if _, problem, ok := name("shop/Web.yaml"); !ok || !strings.Contains(problem, "isn't a resource's name") {
		t.Errorf("Web.yaml's problem is %q, %v", problem, ok)
	}
}

// A Swarm project's folder: each <stack>/compose.yaml is a stack, which a
// push creates and changes, with revisions of the source git, which the
// auto-deploy deploys; a stack of that name is adopted, with no revision
// when the file is the same; docs/, scripts/ and the other files aren't
// stacks; a bad name and an invalid file are the binding's problems. What
// git manages refuses the API's changes; a restore pauses its auto-deploy,
// until its file changes; a file that's gone marks its stack, which stays.
func TestStacksFromGit(t *testing.T) {
	e := newEnv(t, projects.Swarm, "web", map[string]string{
		"projects/web/web/compose.yaml":           calmV1,
		"projects/web/adopted/compose.yaml":       calmV1,
		"projects/web/Bad_Name/compose.yaml":      calmV1,
		"projects/web/broken/compose.yaml":        "services:\n  app: {}\n",
		"projects/web/scripts/deploy.sh":          "#!/bin/sh\n",
		"projects/web/docs/README.md":             "# web\n",
		"projects/web/docs/compose.yaml":          calmV1,
		"projects/web/compose.yaml":               calmV1,
		"projects/web/deep/inner/compose.yaml":    calmV1,
		"projects/web/.devcontainer/compose.yaml": calmV1,
	})
	adopted, _, err := e.stacks.Create(e.as(e.maintainer), e.project, stacks.NewStack{Name: "adopted", Content: calmV1})
	if err != nil {
		t.Fatal(err)
	}
	head := gitfetchtest.Run(t, e.repo.Work, "rev-parse", "HEAD")
	b := e.bind(t, true)

	web, rev := e.stack(t, "web")
	if rev.Number != 1 || rev.Source != stacks.SourceGit || rev.GitCommit != head || rev.GitSubject != "First commit" ||
		rev.Content != calmV1 || rev.Description != "First commit" {
		t.Errorf("web's revision = %+v", rev)
	}
	// The revisions' list has the commit too.
	if list, err := e.stacks.Revisions(e.as(e.maintainer), e.project, web.ID, 0, 10); err != nil || len(list) != 1 ||
		list[0].GitCommit != head || list[0].GitSubject != "First commit" {
		t.Errorf("web's revisions = %+v, %v; want the commit", list, err)
	}
	if !web.ManagedByGit() || web.Git.Path != "projects/web/web/compose.yaml" || web.Git.Commit != head ||
		web.CreatedBy != e.maintainer.ID {
		t.Errorf("web = %+v, %+v", web, web.Git)
	}
	got, rev := e.stack(t, "adopted")
	if !got.ManagedByGit() || rev.Number != 1 || rev.Source != stacks.SourceAPI || got.ID != adopted.ID {
		t.Errorf("the adopted stack = %+v, its revision %+v", got.Git, rev)
	}
	list, _ := e.stacks.List(e.as(e.maintainer), e.project, "", 100)
	if len(list) != 2 {
		t.Errorf("the project has %d stacks: %+v", len(list), list)
	}
	if want := []string{"projects/web/Bad_Name/compose.yaml", "projects/web/broken/compose.yaml"}; !slices.Equal(
		slices.Compact(slices.Sorted(slices.Values(paths(b)))), want) {
		t.Errorf("the binding's problems are %q", problems(b))
	}
	if !hasProblem(b, "projects/web/broken/compose.yaml", "image") {
		t.Errorf("broken's problems are %q", problems(b))
	}
	deploys := e.dep.take()
	if len(deploys) != 1 || deploys[0].StackID != web.ID || deploys[0].UserID != e.maintainer.ID ||
		deploys[0].BindingID != b.ID || deploys[0].Commit != head || deploys[0].Path != "projects/web/web/compose.yaml" {
		t.Errorf("the first sync's deploys = %+v", deploys)
	}

	// A push of the docs alone writes and deploys nothing.
	docs := "# web, again\n"
	e.push(t, "Docs", map[string]*string{"projects/web/docs/README.md": &docs})
	if _, rev := e.stack(t, "web"); rev.Number != 1 {
		t.Errorf("web's revision after a push of the docs = %d", rev.Number)
	}
	if d := e.dep.take(); len(d) != 0 {
		t.Errorf("a push of the docs deployed %+v", d)
	}

	// A change is a revision of the source git, which deploys.
	v2 := calmV2
	head, _ = e.push(t, "REV 2", map[string]*string{"projects/web/web/compose.yaml": &v2})
	if _, rev := e.stack(t, "web"); rev.Number != 2 || rev.GitCommit != head || rev.GitSubject != "REV 2" || rev.Content != calmV2 {
		t.Errorf("web's revision after a push = %+v", rev)
	}
	if d := e.dep.take(); len(d) != 1 || d[0].StackID != web.ID || d[0].Subject != "REV 2" {
		t.Errorf("a push's deploys = %+v", d)
	}
	// The list of the revisions has their commits too (UI-42).
	revs, err := e.stacks.Revisions(e.as(e.maintainer), e.project, web.ID, 0, 10)
	if err != nil || len(revs) != 2 || revs[0].GitCommit != head || revs[0].GitSubject != "REV 2" {
		t.Errorf("web's revisions = %+v, %v", revs, err)
	}

	// What git manages refuses the API's changes.
	ctx := e.as(e.maintainer)
	if _, err := e.stacks.AddRevision(ctx, e.project, web.ID, stacks.NewRevision{Content: calmV3}); errCode(err) != "managed_by_git" {
		t.Errorf("a revision through the API = %v", err)
	}
	if _, err := e.stacks.Update(ctx, e.project, web.ID, new("Mine")); errCode(err) != "managed_by_git" {
		t.Errorf("an update through the API = %v", err)
	}
	if err := e.stacks.Delete(ctx, e.project, web.ID); errCode(err) != "managed_by_git" {
		t.Errorf("a deletion through the API = %v", err)
	}

	// A restore pauses web's auto-deploy, and says so, on the stack and
	// on the binding; a push that doesn't change its file leaves it as
	// the restore did.
	restored, err := e.stacks.Restore(ctx, e.project, web.ID, 1, "")
	if err != nil || restored.Number != 3 {
		t.Fatalf("a restore = %+v, %v", restored, err)
	}
	web, _ = e.stack(t, "web")
	if !web.Git.AutoDeployPaused() || web.Git.PausedBy != e.maintainer.ID ||
		!strings.Contains(web.Git.PausedReason, "restored revision 1, as revision 3") {
		t.Errorf("web after a restore = %+v", web.Git)
	}
	b, _ = e.git.GetBinding(ctx, e.target)
	if len(b.AutoDeployPaused) != 1 || b.AutoDeployPaused[0].Name != "web" || b.AutoDeployPaused[0].Kind != "stack" ||
		!strings.Contains(b.AutoDeployPaused[0].Reason, e.maintainer.Email) {
		t.Errorf("the binding's paused objects = %+v", b.AutoDeployPaused)
	}
	docs = "# web, a third time\n"
	e.push(t, "Docs again", map[string]*string{"projects/web/docs/README.md": &docs})
	if web, rev := e.stack(t, "web"); rev.Number != 3 || !web.Git.AutoDeployPaused() {
		t.Errorf("web after a push that doesn't change it = %d, %+v", rev.Number, web.Git)
	}
	if d := e.dep.take(); len(d) != 0 {
		t.Errorf("a push while web is paused deployed %+v", d)
	}

	// The next push that changes its file writes it, resumes the
	// auto-deploy, and deploys it.
	v3 := calmV3
	e.push(t, "REV 3", map[string]*string{"projects/web/web/compose.yaml": &v3})
	web, rev = e.stack(t, "web")
	if rev.Number != 4 || rev.Content != calmV3 || web.Git.AutoDeployPaused() {
		t.Errorf("web after a push that changes it = %d, %+v", rev.Number, web.Git)
	}
	if d := e.dep.take(); len(d) != 1 || d[0].StackID != web.ID {
		t.Errorf("the resumed web's deploys = %+v", d)
	}
	if b, _ = e.git.GetBinding(ctx, e.target); len(b.AutoDeployPaused) != 0 {
		t.Errorf("the binding's paused objects after the push = %+v", b.AutoDeployPaused)
	}

	// Without auto-deploy, a push writes a revision, and deploys nothing.
	if _, err := e.git.UpdateBinding(ctx, e.target, gitops.BindingUpdate{AutoDeploy: new(false)}); err != nil {
		t.Fatal(err)
	}
	v2 = calmV2
	e.push(t, "Adopted 2", map[string]*string{"projects/web/adopted/compose.yaml": &v2})
	if _, rev := e.stack(t, "adopted"); rev.Number != 2 || rev.Source != stacks.SourceGit {
		t.Errorf("adopted's revision without auto-deploy = %+v", rev)
	}
	if d := e.dep.take(); len(d) != 0 {
		t.Errorf("a push without auto-deploy deployed %+v", d)
	}

	// A file that's gone marks its stack, which stays.
	e.push(t, "Remove web", map[string]*string{"projects/web/web/compose.yaml": nil})
	web, rev = e.stack(t, "web")
	if !web.Git.Missing || !web.ManagedByGit() || rev.Number != 4 {
		t.Errorf("web without its file = %+v, revision %d", web.Git, rev.Number)
	}

	// The audit log has the sync's writes, by system.
	events, err := e.w.Audit.List(e.as(e.admin), audit.Filter{ProjectID: e.project, TargetID: web.ID}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, ev := range events {
		actions = append(actions, string(ev.Action)+" "+string(ev.Actor.Type))
	}
	for _, want := range []string{"stack.created system", "stack.revision_created system", "stack.revision_created user",
		"stack.updated system"} {
		if !slices.Contains(actions, want) {
			t.Errorf("the audit log of web has %q, not %q", actions, want)
		}
	}

	// A deleted binding leaves normal stacks.
	if err := e.git.DeleteBinding(ctx, e.target); err != nil {
		t.Fatal(err)
	}
	if web, _ := e.stack(t, "web"); web.Git != nil || web.ManagedByGit() {
		t.Errorf("web without its binding = %+v", web.Git)
	}
}

func paths(b gitops.Binding) []string {
	var out []string
	for _, p := range b.Problems {
		out = append(out, p.Path)
	}
	return out
}

// A detached stack is a normal one, whose file the binding skips; attached
// again, the sync that the attach asks for writes its file as a revision,
// which deploys.
func TestDetachAndAttachStack(t *testing.T) {
	e := newEnv(t, projects.Swarm, "web", map[string]string{"projects/web/web/compose.yaml": calmV1})
	e.bind(t, true)
	e.dep.take()
	ctx := e.as(e.maintainer)
	web, _ := e.stack(t, "web")
	if _, err := e.stacks.Detach(ctx, e.project, web.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.stacks.AddRevision(ctx, e.project, web.ID, stacks.NewRevision{Content: calmV3}); err != nil {
		t.Fatalf("a revision of a detached stack = %v", err)
	}
	v2 := calmV2
	_, b := e.push(t, "REV 2", map[string]*string{"projects/web/web/compose.yaml": &v2})
	if !hasProblem(b, "projects/web/web/compose.yaml", "detached from git") {
		t.Errorf("the binding's problems = %q", problems(b))
	}
	if _, rev := e.stack(t, "web"); rev.Number != 2 || rev.Content != calmV3 {
		t.Errorf("the detached web's revision = %+v", rev)
	}
	if d := e.dep.take(); len(d) != 0 {
		t.Errorf("a detached stack deployed %+v", d)
	}
	if _, err := e.stacks.Attach(ctx, e.project, web.ID); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	web, rev := e.stack(t, "web")
	if rev.Number != 3 || rev.Content != calmV2 || !web.ManagedByGit() {
		t.Errorf("the attached web = %+v, revision %+v", web.Git, rev)
	}
	if d := e.dep.take(); len(d) != 1 {
		t.Errorf("the attached web's deploys = %+v", d)
	}
	other, _, err := e.stacks.Create(ctx, e.project, stacks.NewStack{Name: "other", Content: calmV1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.stacks.Detach(ctx, e.project, other.ID); errCode(err) != "stack_not_from_git" {
		t.Errorf("the detach of a stack that didn't come from git = %v", err)
	}
}

// A binding whose user lacks deployments.create saves the revisions, and
// deploys none: its problems name the permission. Turning the auto-deploy
// on needs the caller's deployments.create.
func TestAutoDeployWithoutPermission(t *testing.T) {
	e := newEnv(t, projects.Swarm, "web", map[string]string{"projects/web/web/compose.yaml": calmV1})
	role := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.GitBindingsManage, rbac.StacksRead, rbac.StacksCreate,
		rbac.StacksUpdate)
	writer := e.w.User(t)
	e.w.Bind(t, e.project, writer, role.Name)
	if _, err := e.git.CreateBinding(e.as(writer), e.target, gitops.NewBinding{RepositoryID: e.repoID, AutoDeploy: true}); errCode(err) != "permission_denied" {
		t.Fatalf("a binding with auto-deploy, without deployments.create = %v", err)
	}
	if _, err := e.git.CreateBinding(e.as(writer), e.target, gitops.NewBinding{RepositoryID: e.repoID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.git.UpdateBinding(e.as(writer), e.target, gitops.BindingUpdate{AutoDeploy: new(true)}); errCode(err) != "permission_denied" {
		t.Fatalf("turning the auto-deploy on, without deployments.create = %v", err)
	}
	b, err := e.git.UpdateBinding(e.as(e.maintainer), e.target, gitops.BindingUpdate{AutoDeploy: new(true)})
	if err != nil || !b.AutoDeploy || b.UserID != writer.ID {
		t.Fatalf("the maintainer's update = %+v, %v", b, err)
	}
	// The binding's first sync saves web's revision 1 before the push, or
	// the push's sync would be the first one, and save REV 2 as the
	// revision 1 (#228). A sync waited for after the update reads the
	// binding as it is now, as every one after it does.
	e.sync(t)
	if _, rev := e.stack(t, "web"); rev.Number != 1 {
		t.Fatalf("web's revision before the push = %d", rev.Number)
	}
	v2 := calmV2
	_, b = e.push(t, "REV 2", map[string]*string{"projects/web/web/compose.yaml": &v2})
	if _, rev := e.stack(t, "web"); rev.Number != 2 {
		t.Errorf("web's revision = %d", rev.Number)
	}
	if d := e.dep.take(); len(d) != 0 {
		t.Errorf("a binding without deployments.create deployed %+v", d)
	}
	if !hasProblem(b, "projects/web/web/compose.yaml", "doesn't hold deployments.create in the project: the revision 2 of the stack web isn't deployed") {
		t.Errorf("the binding's problems = %q", problems(b))
	}
	if b.Status != gitops.StatusOK {
		t.Errorf("the binding's status = %s", b.Status)
	}
}

// A Kubernetes project's folder: each <namespace>/<name>.yaml is a
// resource, whose default namespace is its folder, one of the project's;
// another folder is namespace_unknown; two files of one name are both
// refused; a restore pauses the auto-deploy until the file changes; a file
// that's gone marks its resource, which stays.
func TestResourcesFromGit(t *testing.T) {
	e := newEnv(t, projects.Kubernetes, "kube", map[string]string{
		"projects/kube/shop/whoami.yaml": configMap("whoami", "1"),
		"projects/kube/apps/web.yaml":    configMap("web", "1"),
		"projects/kube/shop/twin.yaml":   configMap("twin", "1"),
		"projects/kube/shop/twin.yml":    configMap("twin", "1"),
		"projects/kube/shop/Bad.yaml":    configMap("bad", "1"),
		"projects/kube/shop/notes.txt":   "notes\n",
		"projects/kube/shop/sub/x.yaml":  configMap("x", "1"),
		"projects/kube/scripts/run.sh":   "#!/bin/sh\n",
	})
	head := gitfetchtest.Run(t, e.repo.Work, "rev-parse", "HEAD")
	b := e.bind(t, true)
	whoami, rev, objs := e.resource(t, "whoami")
	if whoami.Namespace != "shop" || rev.Source != resources.SourceGit || rev.GitCommit != head || !whoami.ManagedByGit() ||
		len(objs) != 1 || objs[0].Namespace != "shop" || objs[0].Name != "whoami" {
		t.Errorf("whoami = %+v, %+v, %+v", whoami, rev, objs)
	}
	for path, message := range map[string]string{
		"projects/kube/apps/web.yaml":  "namespace_unknown: the folder apps isn't one of the project's namespaces",
		"projects/kube/shop/twin.yaml": "would be the resource twin, as projects/kube/shop/twin.yml would",
		"projects/kube/shop/twin.yml":  "would be the resource twin",
		"projects/kube/shop/Bad.yaml":  "isn't a resource's name",
	} {
		if !hasProblem(b, path, message) {
			t.Errorf("the binding has no problem %s: %s: %q", path, message, problems(b))
		}
	}
	if len(b.Problems) != 4 {
		t.Errorf("the binding's problems = %q", problems(b))
	}
	list, _ := e.resources.List(e.as(e.maintainer), e.project, "", "", 100)
	if len(list) != 1 {
		t.Errorf("the project has %d resources", len(list))
	}
	if d := e.dep.take(); len(d) != 1 || d[0].ResourceID != whoami.ID || d[0].StackID != "" {
		t.Errorf("the first sync's deploys = %+v", d)
	}

	ctx := e.as(e.maintainer)
	if _, err := e.resources.AddRevision(ctx, e.project, whoami.ID, resources.NewRevision{Content: configMap("whoami", "9"),
		BaseRevision: 1}); errCode(err) != "managed_by_git" {
		t.Errorf("a revision through the API = %v", err)
	}
	if _, err := e.resources.Update(ctx, e.project, whoami.ID, resources.Update{Description: new("Mine")}); errCode(err) != "managed_by_git" {
		t.Errorf("an update through the API = %v", err)
	}
	if err := e.resources.Delete(ctx, e.project, whoami.ID); errCode(err) != "managed_by_git" {
		t.Errorf("a deletion through the API = %v", err)
	}

	two := configMap("whoami", "2")
	e.push(t, "Two", map[string]*string{"projects/kube/shop/whoami.yaml": &two})
	if _, rev, _ := e.resource(t, "whoami"); rev.Number != 2 {
		t.Errorf("whoami's revision after a push = %d", rev.Number)
	}
	if d := e.dep.take(); len(d) != 1 {
		t.Errorf("a push's deploys = %+v", d)
	}
	if _, err := e.resources.Restore(ctx, e.project, whoami.ID, 1, ""); err != nil {
		t.Fatal(err)
	}
	b, _ = e.git.GetBinding(ctx, e.target)
	if len(b.AutoDeployPaused) != 1 || b.AutoDeployPaused[0].Kind != "resource" {
		t.Errorf("the binding's paused objects = %+v", b.AutoDeployPaused)
	}
	three := configMap("whoami", "3")
	e.push(t, "Three", map[string]*string{"projects/kube/shop/whoami.yaml": &three})
	whoami, rev, _ = e.resource(t, "whoami")
	if rev.Number != 4 || whoami.Git.AutoDeployPaused() {
		t.Errorf("whoami after a push that changes it = %d, %+v", rev.Number, whoami.Git)
	}
	if d := e.dep.take(); len(d) != 1 {
		t.Errorf("the resumed whoami's deploys = %+v", d)
	}

	e.push(t, "Remove whoami", map[string]*string{"projects/kube/shop/whoami.yaml": nil})
	if whoami, rev, _ := e.resource(t, "whoami"); !whoami.Git.Missing || rev.Number != 4 {
		t.Errorf("whoami without its file = %+v, revision %d", whoami.Git, rev.Number)
	}
}

// A project of a type without a cluster (P44) deploys nothing from git: its
// folder's compose files and manifests are left alone, without a problem.
func TestNothingFromGitWithoutCluster(t *testing.T) {
	e := newEnv(t, projects.BareMetal, "runners", map[string]string{
		"projects/runners/web/compose.yaml": calmV1,
		"projects/runners/shop/app.yaml":    "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n",
	})
	b := e.bind(t, true)
	if got := paths(b); len(got) != 0 {
		t.Errorf("the binding's problems are about %v, want none", got)
	}
	if list, err := e.stacks.List(e.as(e.maintainer), e.project, "", 100); err != nil || len(list) != 0 {
		t.Errorf("the project has the stacks %+v, %v", list, err)
	}
}
