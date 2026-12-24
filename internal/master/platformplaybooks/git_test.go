package platformplaybooks_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/myLab/internal/master/platformplaybooks"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/rbac"
)

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

// byName returns the platform playbook called name, or fails t.
func (e *env) byName(name string) platformplaybooks.Playbook {
	e.t.Helper()
	list, err := e.s.List(e.user, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, p := range list {
		if p.Name == name {
			pb, err := e.s.Get(e.user, p.ID)
			if err != nil {
				e.t.Fatal(err)
			}
			return pb
		}
	}
	e.t.Fatalf("the platform has no playbook %s", name)
	return platformplaybooks.Playbook{}
}

// The platform's playbooks' binding writes its folder's *.yml and *.yaml
// files to the platform playbooks, which may run on the master, adopts one
// that has a file's name, and refuses what git manages to the API, until
// it's detached.
func TestPlatformPlaybooksFromGit(t *testing.T) {
	e := newEnv(t)
	g := gitops.New(gitops.Deps{DB: e.w.DB, RBAC: e.w.RBAC, Keyring: e.w.Keyring, Audit: e.w.Audit, Log: slog.New(slog.DiscardHandler)},
		gitops.Config{Fetcher: &gitfetch.Client{Allowed: func(netip.Addr) bool { return true }}, Tick: 50 * time.Millisecond})
	e.s.FollowGit(g)
	if err := g.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Syncer().Stop(context.Background()) })
	// A playbook made by hand, which declares a platform-only variable: the
	// sync that adopts it clears that (RES-10).
	existing, err := e.s.Create(e.admin, platformplaybooks.NewPlaybook{Name: "ping", Content: ping,
		PlatformOnlyVariables: []string{"HCLOUD_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	repo := gitfetchtest.NewRepo(t, true, map[string]string{
		"playbooks/create-vm.yml":          createVM,
		"playbooks/ping.yaml":              ping,
		"playbooks/prompts.yml":            prompts,
		"playbooks/setup/cloud-init.yml":   "#cloud-config\n",
		"projects/web/playbooks/local.yml": ping,
	})
	srv := gitfetchtest.ServeHTTP(t, repo, "", "")
	r, err := g.Create(e.admin, gitops.NewRepository{URL: srv.URL + "/infra.git", PollInterval: new(time.Duration(0))})
	if err != nil {
		t.Fatal(err)
	}
	target := gitops.PlatformTarget(gitops.KindPlatformPlaybooks)
	if _, err := g.CreateBinding(e.admin, target, gitops.NewBinding{RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	sync := func() gitops.Binding {
		t.Helper()
		res, err := g.SyncBinding(e.admin, target)
		if err != nil || !res.OK() {
			t.Fatalf("a sync = %+v, %v", res, err)
		}
		b, err := g.GetBinding(e.admin, target)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	head := gitfetchtest.Run(t, repo.Work, "rev-parse", "HEAD")

	b := sync()
	vm := e.byName("create-vm")
	if vm.Version != 1 || vm.Content != createVM || !vm.ManagedByGit() || vm.NeedsServers || vm.Git.Commit != head ||
		vm.Git.Path != "playbooks/create-vm.yml" || vm.CreatedBy != e.adminID {
		t.Errorf("create-vm from git = %+v %+v", vm, vm.Git)
	}
	if got := e.byName("ping"); got.ID != existing.ID || got.Version != 1 || !got.ManagedByGit() || got.PlatformOnlyVariables != nil {
		t.Errorf("the adopted ping = %+v", got)
	}
	if events := e.events(); !slices.ContainsFunc(events, func(ev string) bool {
		return strings.Contains(ev, existing.ID) && strings.Contains(ev, `"adopted":true`) &&
			strings.Contains(ev, `"fields":["git","platform_only_variables"]`) && strings.Contains(ev, `"platform_only_variables":[]`)
	}) {
		t.Errorf("no event says that the adoption cleared ping's platform_only_variables:\n%s", strings.Join(events, "\n"))
	}
	if len(b.Problems) != 1 || b.Problems[0].Path != "playbooks/prompts.yml" || !strings.Contains(b.Problems[0].Message, "vars_prompt") {
		t.Errorf("the problems are %+v", b.Problems)
	}
	if list, _ := e.s.List(e.user, "", 100); len(list) != 2 {
		t.Errorf("the platform playbooks are %+v: create-vm and ping alone", list)
	}

	if _, err := e.s.Update(e.admin, vm.ID, platformplaybooks.Update{Description: new("Mine")}); code(err) != playbooks.CodeManagedByGit {
		t.Errorf("an update of create-vm = %v, want managed_by_git", err)
	}
	// Its platform_only_variables aren't in its file (RES-10): they change
	// alone, and with nothing else.
	declared := []string{"PVE_TOKEN"}
	if _, err := e.s.Update(e.admin, vm.ID, platformplaybooks.Update{Description: new("Mine"), PlatformOnlyVariables: &declared}); code(err) != playbooks.CodeManagedByGit {
		t.Errorf("an update of create-vm's description and declaration = %v, want managed_by_git", err)
	}
	if p, err := e.s.Update(e.admin, vm.ID, platformplaybooks.Update{PlatformOnlyVariables: &declared}); err != nil ||
		!slices.Equal(p.PlatformOnlyVariables, declared) || !p.ManagedByGit() || p.Version != 1 {
		t.Errorf("an update of create-vm's declaration = %+v, %v", p, err)
	}
	if err := e.s.Delete(e.admin, vm.ID); code(err) != playbooks.CodeManagedByGit {
		t.Errorf("a deletion of create-vm = %v, want managed_by_git", err)
	}
	if _, err := e.s.Detach(e.user, vm.ID); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a user's Detach = %v, want permission_denied", err)
	}

	// Detached, it's the admins' again; attached, it's the file's.
	if p, err := e.s.Detach(e.admin, vm.ID); err != nil || p.ManagedByGit() || !p.Git.Detached {
		t.Fatalf("Detach = %+v, %v", p, err)
	}
	if p, err := e.s.Update(e.admin, vm.ID, platformplaybooks.Update{Content: new(ping)}); err != nil || p.Version != 2 {
		t.Fatalf("an update of the detached create-vm = %+v, %v", p, err)
	}
	if p, err := e.s.Attach(e.admin, vm.ID); err != nil || !p.ManagedByGit() {
		t.Fatalf("Attach = %+v, %v", p, err)
	}
	sync()
	if got := e.byName("create-vm"); got.Version != 3 || got.Content != createVM || got.NeedsServers {
		t.Errorf("the attached create-vm = %+v", got)
	}
	// A sync that writes its file keeps its platform_only_variables.
	if got := e.byName("create-vm"); !slices.Equal(got.PlatformOnlyVariables, declared) {
		t.Errorf("the synced create-vm's platform_only_variables = %q, want %q", got.PlatformOnlyVariables, declared)
	}

	// A file that's gone marks its playbook.
	gitfetchtest.Run(t, repo.Work, "rm", "-q", "playbooks/ping.yaml")
	repo.Commit(t, "Remove ping", nil)
	sync()
	if got := e.byName("ping"); !got.Git.Missing || got.Version != 1 {
		t.Errorf("ping without its file = %+v %+v", got, got.Git)
	}
	if list, _ := e.s.List(e.user, "", 100); !slices.ContainsFunc(list, func(p platformplaybooks.Summary) bool {
		return p.Name == "ping" && p.MissingFromGit
	}) {
		t.Errorf("the list doesn't say that ping is missing: %+v", list)
	}
	own := e.create("own", ping)
	if _, err := e.s.Attach(e.admin, own.ID); code(err) != playbooks.CodeNotFromGit {
		t.Errorf("Attach of a playbook of the API's = %v", err)
	}
}
