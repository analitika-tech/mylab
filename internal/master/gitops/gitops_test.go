package gitops_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// env is a test's world, with GitOps, whose syncs run, and an admin.
type env struct {
	w     *testworld.World
	s     *gitops.Service
	admin users.User
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	s := gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: discard()},
		gitops.Config{Fetcher: &gitfetch.Client{Allowed: func(netip.Addr) bool { return true }}, Tick: 50 * time.Millisecond})
	if err := s.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Syncer().Stop(context.Background()) })
	return &env{w: w, s: s, admin: w.User(t, rbac.AdminRole)}
}

func (e *env) as(u users.User) context.Context { return testworld.As(context.Background(), u) }

// project creates a project of the admin's, and renames it to name.
func (e *env) project(t *testing.T, name string) string {
	t.Helper()
	id := e.w.Project(t, e.admin)
	gitops.RenameProject(t, e.w.DB, id, name)
	return id
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func (e *env) httpRepo(t *testing.T, url string) gitops.CreatedRepository {
	t.Helper()
	r, err := e.s.Create(e.as(e.admin), gitops.NewRepository{URL: url})
	if err != nil {
		t.Fatalf("creating the repository: %v", err)
	}
	return r
}

var layout = map[string]string{
	"docs/README.md":                  "# Company\n",
	"projects/web/docs/README.md":     "# Web\n",
	"projects/web/playbooks/a.yml":    "- hosts: all\n",
	"projects/web/caddy/compose.yaml": "services: {}\n",
	"projects/web/link":               "->docs/README.md",
	"projects/web2/secret.yml":        "web2's\n",
	"projects/db/docs/README.md":      "# DB\n",
}

func TestRepositories(t *testing.T) {
	e := newEnv(t)
	ctx := e.as(e.admin)

	r, err := e.s.Create(ctx, gitops.NewRepository{URL: "ssh://git@forgejo.example:2222/acme/infra.git"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "infra" || r.Branch != "main" || r.Auth != gitops.AuthSSHKey || r.PollInterval != 5*time.Minute ||
		!strings.HasPrefix(r.DeployKey, "ssh-ed25519 ") || !strings.HasSuffix(r.DeployKey, " mylab-git:"+r.ID) ||
		len(r.WebhookSecret) != 64 || r.NextPollAt.IsZero() {
		t.Errorf("created %+v", r)
	}
	if _, err := e.s.Create(ctx, gitops.NewRepository{URL: "git@forgejo.example:acme/infra.git"}); code(err) != "git_repository_name_taken" {
		t.Errorf("a second infra = %v, want git_repository_name_taken", err)
	}
	for _, bad := range []gitops.NewRepository{
		{URL: "file:///tmp/r.git"},
		{URL: "https://forgejo.example/r.git", Auth: gitops.AuthSSHKey},
		{URL: "ssh://forgejo.example/r.git", Auth: gitops.AuthNone},
		{URL: "https://forgejo.example/r.git", Auth: gitops.AuthHTTPS},
		{URL: "https://forgejo.example/r.git", Branch: "a..b"},
		{URL: "https://forgejo.example/r.git", Name: "Not A Label"},
		{URL: "https://forgejo.example/r.git", PollInterval: ptr(30 * time.Second)},
	} {
		if _, err := e.s.Create(ctx, bad); code(err) != "validation_failed" {
			t.Errorf("Create(%+v) = %v, want validation_failed", bad, err)
		}
	}

	// HTTPS: a change of host needs the token again.
	h, err := e.s.Create(ctx, gitops.NewRepository{
		URL: "https://forgejo.example/acme/docs.git", Auth: gitops.AuthHTTPS, HTTPSUsername: "bot",
		HTTPSToken: secret.FromString("t0ken"), PollInterval: ptr(time.Duration(0)),
	})
	if err != nil || h.Auth != gitops.AuthHTTPS || h.HTTPSUsername != "bot" || !h.NextPollAt.IsZero() {
		t.Fatalf("Create https = %+v, %v", h, err)
	}
	if _, err := e.s.Update(ctx, h.ID, gitops.RepositoryUpdate{URL: ptr("https://elsewhere.example/acme/docs.git")}); code(err) != "validation_failed" {
		t.Errorf("another host without the token = %v, want validation_failed", err)
	}
	u, err := e.s.Update(ctx, h.ID, gitops.RepositoryUpdate{
		URL: ptr("https://elsewhere.example/acme/docs.git"), HTTPSToken: secret.FromString("n3w"), Branch: ptr("release/1"),
	})
	if err != nil || u.URL != "https://elsewhere.example/acme/docs.git" || u.Branch != "release/1" {
		t.Errorf("Update = %+v, %v", u, err)
	}

	// Others read repositories, and don't manage them.
	member := e.w.User(t)
	if list, err := e.s.List(e.as(member), "", 10); err != nil || len(list) != 2 {
		t.Errorf("List as a member = %v, %v", list, err)
	}
	if _, err := e.s.Create(e.as(member), gitops.NewRepository{URL: "https://x.example/r.git"}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("Create as a member = %v, want permission_denied", err)
	}

	if err := e.s.Delete(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Get(ctx, h.ID); code(err) != "git_repository_not_found" {
		t.Errorf("Get after Delete = %v", err)
	}
}

func TestBindingPaths(t *testing.T) {
	e := newEnv(t)
	web, db := e.project(t, "web"), e.project(t, "db")
	maintainer := e.w.User(t)
	e.w.Bind(t, web, maintainer, rbac.MaintainerRole)
	viewer := e.w.User(t)
	e.w.Bind(t, web, viewer, rbac.ViewerRole)
	repo := e.httpRepo(t, "https://forgejo.example/acme/infra.git")

	_, err := e.s.CreateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID, Path: "projects/db/"})
	if code(err) != "git_path_outside_project" {
		t.Errorf("a maintainer binding another project's folder = %v, want git_path_outside_project", err)
	}
	if _, err := e.s.CreateBinding(e.as(viewer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a viewer binding = %v, want permission_denied", err)
	}
	b, err := e.s.CreateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID})
	if err != nil || b.Path != "projects/web/" || b.Status != gitops.StatusPending || b.UserID != maintainer.ID {
		t.Fatalf("a maintainer's binding = %+v, %v", b, err)
	}
	if _, err := e.s.CreateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); code(err) != "git_binding_exists" {
		t.Errorf("a second binding = %v, want git_binding_exists", err)
	}
	// An admin binds any folder, but not one that another project's binding
	// of the repository reads.
	if _, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(db), gitops.NewBinding{RepositoryID: repo.ID, Path: "projects/"}); code(err) != "git_path_taken" {
		t.Errorf("a folder that holds web's = %v, want git_path_taken", err)
	}
	if _, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(db), gitops.NewBinding{RepositoryID: repo.ID, Path: "/srv/db/../x"}); code(err) != "validation_failed" {
		t.Errorf("a path with .. = %v, want validation_failed", err)
	}
	d, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(db), gitops.NewBinding{RepositoryID: repo.ID, Path: "/srv/db"})
	if err != nil || d.Path != "srv/db/" {
		t.Errorf("an admin's binding of another folder = %+v, %v", d, err)
	}
	if got, err := e.s.GetBinding(e.as(viewer), gitops.ProjectTarget(web)); err != nil || got.ID != b.ID {
		t.Errorf("a viewer's GetBinding = %+v, %v", got, err)
	}
	if list, err := e.s.ListBindings(e.as(viewer), ""); err != nil || len(list) != 1 || list[0].ID != b.ID {
		t.Errorf("a viewer's ListBindings = %+v, %v; want web's alone", list, err)
	}
	if err := e.s.Delete(e.as(e.admin), repo.ID); code(err) != "git_repository_in_use" {
		t.Errorf("Delete of a bound repository = %v, want git_repository_in_use", err)
	}

	// The platform's docs are an admin's.
	if _, err := e.s.CreateBinding(e.as(maintainer), gitops.PlatformTarget(gitops.KindPlatformDocs), gitops.NewBinding{RepositoryID: repo.ID}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a maintainer's platform docs = %v, want permission_denied", err)
	}
	p, err := e.s.CreateBinding(e.as(e.admin), gitops.PlatformTarget(gitops.KindPlatformDocs), gitops.NewBinding{RepositoryID: repo.ID})
	if err != nil || p.Path != "docs/" || p.ProjectID != "" {
		t.Errorf("the platform's docs = %+v, %v", p, err)
	}
}

// waitFor polls the binding until ok, for up to 10 s.
func (e *env) waitFor(t *testing.T, target gitops.Target, ok func(gitops.Binding) bool) gitops.Binding {
	t.Helper()
	var b gitops.Binding
	for range 200 {
		var err error
		if b, err = e.s.GetBinding(e.as(e.admin), target); err != nil {
			t.Fatal(err)
		}
		if ok(b) {
			return b
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the binding is %+v", b)
	return b
}

func TestSync(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	maintainer := e.w.User(t)
	e.w.Bind(t, web, maintainer, rbac.MaintainerRole)
	r := gitfetchtest.NewRepo(t, true, layout)
	srv := gitfetchtest.ServeHTTP(t, r, "", "")
	repo := e.httpRepo(t, srv.URL+"/infra.git")
	head := gitfetchtest.Run(t, r.Work, "rev-parse", "HEAD")

	// The new binding's sync reads its folder, and only it.
	if _, err := e.s.CreateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	b := e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.Status == gitops.StatusOK })
	if b.LastCommit != head || b.FileCount != 3 || len(b.Problems) != 1 || b.Problems[0].Path != "projects/web/link" {
		t.Errorf("after the first sync: %+v", b)
	}
	files, err := e.s.BindingFiles(e.as(maintainer), gitops.ProjectTarget(web), "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	want := []string{"projects/web/caddy/compose.yaml", "projects/web/docs/README.md", "projects/web/playbooks/a.yml"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v: never web2's", got, want)
	}

	// Nothing new: nothing fetched.
	posts := srv.Posts.Load()
	if _, err := e.s.Sync(e.as(maintainer), repo.ID); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a maintainer's sync of the repository = %v, want permission_denied", err)
	}
	res, err := e.s.SyncBinding(e.as(maintainer), gitops.ProjectTarget(web))
	if err != nil || !res.OK() || !res.Unchanged || srv.Posts.Load() != posts || res.Trigger != gitops.TriggerUser {
		t.Errorf("a sync without a push = %+v, %v; %d packs", res, err, srv.Posts.Load()-posts)
	}

	// A push.
	r.Commit(t, "Change web", map[string]string{
		"projects/web/playbooks/a.yml": "- hosts: web\n",
		"projects/web/playbooks/b.yml": "- hosts: db\n",
		"docs/README.md":               "# Company, again\n",
	})
	gitfetchtest.Run(t, r.Work, "rm", "-q", "projects/web/docs/README.md")
	next := r.Commit(t, "Remove the docs", nil)
	res, err = e.s.Sync(e.as(e.admin), repo.ID)
	if err != nil || !res.OK() || res.Commit != next || len(res.Bindings) != 1 {
		t.Fatalf("a sync after a push = %+v, %v", res, err)
	}
	if res.EndedAt.Before(res.StartedAt) {
		t.Errorf("the sync ended at %s, before it started at %s", res.EndedAt, res.StartedAt)
	}
	if br := res.Bindings[0]; br.Added != 1 || br.Changed != 1 || br.Removed != 1 || br.Status != gitops.StatusOK {
		t.Errorf("the binding's result = %+v, want 1 added, changed and removed", br)
	}
	if b, _ := e.s.GetBinding(e.as(e.admin), gitops.ProjectTarget(web)); b.LastCommit != next || b.FileCount != 3 {
		t.Errorf("after the push: %+v", b)
	}

	// The folder goes, with its last files: the binding reads none, and
	// says so, and the handlers see every file removed.
	gitfetchtest.Run(t, r.Work, "rm", "-rq", "projects/web")
	next = r.Commit(t, "Remove web", nil)
	res, err = e.s.SyncBinding(e.as(maintainer), gitops.ProjectTarget(web))
	if err != nil || !res.OK() || res.Commit != next || res.Bindings[0].Removed != 3 || res.Bindings[0].Status != gitops.StatusOK {
		t.Fatalf("a sync after the folder went = %+v, %v; want 3 files removed, and ok", res, err)
	}
	if b, _ := e.s.GetBinding(e.as(e.admin), gitops.ProjectTarget(web)); b.FileCount != 0 ||
		!slices.ContainsFunc(b.Problems, func(p gitops.Problem) bool { return p.Path == "projects/web/" }) {
		t.Errorf("after the folder went: %+v, want no file, and the folder among the problems", b)
	}

	// The forge goes away: the binding fails, and comes back.
	srv.Close()
	res, err = e.s.Sync(e.as(e.admin), repo.ID)
	if err != nil || res.OK() || res.ErrorCode != gitfetch.CodeUnreachable || res.Bindings[0].Status != gitops.StatusError {
		t.Errorf("a sync of a forge that's gone = %+v, %v", res, err)
	}
	if got, _ := e.s.Get(e.as(e.admin), repo.ID); got.LastErrorCode != gitfetch.CodeUnreachable || got.LastCommit != next {
		t.Errorf("the repository after the failure: %+v", got)
	}
}

func TestPermissionLossPauses(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	maintainer := e.w.User(t)
	e.w.Bind(t, web, maintainer, rbac.MaintainerRole)
	repo := e.httpRepo(t, "https://forgejo.example/acme/infra.git")
	if _, err := e.s.CreateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	e.w.Unbind(t, web, maintainer, rbac.MaintainerRole)
	e.w.Bind(t, web, maintainer, rbac.ViewerRole)
	b := e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.Status == gitops.StatusPaused })
	if b.PausedPermission != string(rbac.GitBindingsManage) || !strings.Contains(b.PausedReason, "git_bindings.manage") {
		t.Errorf("the paused binding = %+v", b)
	}
	if _, err := e.s.ResumeBinding(e.as(maintainer), gitops.ProjectTarget(web)); code(err) != rbac.CodePermissionDenied {
		t.Errorf("Resume as a viewer = %v, want permission_denied", err)
	}
	r, err := e.s.ResumeBinding(e.as(e.admin), gitops.ProjectTarget(web))
	if err != nil || r.Status != gitops.StatusPending || r.UserID != e.admin.ID {
		t.Errorf("Resume as an admin = %+v, %v", r, err)
	}
	if _, err := e.s.ResumeBinding(e.as(e.admin), gitops.ProjectTarget(web)); code(err) != "git_binding_not_paused" {
		t.Errorf("a second Resume = %v", err)
	}
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestWebhook(t *testing.T) {
	e := newEnv(t)
	repo := e.httpRepo(t, "https://forgejo.example/acme/infra.git")
	ctx := context.Background()
	push := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `"}`)
	other := []byte(`{"ref":"refs/heads/dev","after":"` + strings.Repeat("b", 40) + `"}`)
	forgejo := func(body []byte, sig string) forge.Delivery {
		return forge.Delivery{ContentType: "application/json", Body: body, Headers: map[string]string{
			forge.HeaderForgejoEvent: "push", forge.HeaderForgejoDelivery: "d-1", forge.HeaderForgejoSig: sig,
		}}
	}
	tests := []struct {
		name    string
		d       forge.Delivery
		code    string
		outcome string
		reason  string
	}{
		{"unsigned", forgejo(push, ""), gitops.ReasonMissingSignature, gitops.OutcomeRejected, gitops.ReasonMissingSignature},
		{"wrong secret", forgejo(push, sign("nope", push)), gitops.ReasonBadSignature, gitops.OutcomeRejected, gitops.ReasonBadSignature},
		{"other branch", forgejo(other, sign(repo.WebhookSecret, other)), "", gitops.OutcomeIgnored, gitops.ReasonOtherBranch},
		{"github ping", forge.Delivery{Body: []byte(`{}`), Headers: map[string]string{
			forge.HeaderGitHubEvent: "ping", forge.HeaderHubSignature: "sha256=" + sign(repo.WebhookSecret, []byte(`{}`)),
		}}, "", gitops.OutcomeIgnored, gitops.ReasonPing},
		{"gitlab", forge.Delivery{Body: push, Headers: map[string]string{
			forge.HeaderGitLabEvent: "Push Hook", forge.HeaderGitLabToken: repo.WebhookSecret,
		}}, "", gitops.OutcomeAccepted, gitops.ReasonSyncRequested},
		{"forgejo", forgejo(push, sign(repo.WebhookSecret, push)), "", gitops.OutcomeAccepted, gitops.ReasonSyncRequested},
	}
	for _, tt := range tests {
		res, err := e.s.Receive(ctx, repo.ID, tt.d)
		if code(err) != tt.code || err == nil && (res.Outcome != tt.outcome || res.Reason != tt.reason) {
			t.Errorf("%s: Receive = %+v, %v; want %s %s %s", tt.name, res, err, tt.code, tt.outcome, tt.reason)
		}
	}
	list, err := e.s.Deliveries(e.as(e.admin), repo.ID, "", 50)
	if err != nil || len(list) != len(tests) {
		t.Fatalf("Deliveries = %d, %v; want %d", len(list), err, len(tests))
	}
	if d := list[0]; d.Forge != gitops.ForgeForgejo || d.Outcome != gitops.OutcomeAccepted || d.Status != 202 ||
		d.Ref != "refs/heads/main" || d.Delivery != "d-1" {
		t.Errorf("the most recent delivery = %+v", d)
	}
	if d := list[len(list)-1]; d.Outcome != gitops.OutcomeRejected || d.Status != 401 {
		t.Errorf("the first delivery = %+v", d)
	}
	if _, err := e.s.Receive(ctx, "01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f", forgejo(push, "x")); code(err) != "git_repository_not_found" {
		t.Errorf("a delivery to no repository = %v", err)
	}
}

func TestHostKeys(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	r := gitfetchtest.NewRepo(t, true, layout)
	ctx := e.as(e.admin)
	repo, err := e.s.Create(ctx, gitops.NewRepository{URL: "ssh://git@127.0.0.1:" + strconv.Itoa(sshtest.ClosedPort(t)) + "/infra.git"})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gitops.DeploySigner(t, e.s, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	srv := gitfetchtest.ServeSSH(t, r, signer.PublicKey())
	if _, err := e.s.Update(ctx, repo.ID, gitops.RepositoryUpdate{
		URL: ptr("ssh://git@" + srv.Address() + ":" + strconv.Itoa(srv.Port()) + "/infra.git"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateBinding(ctx, gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.Status == gitops.StatusOK })
	got, _ := e.s.Get(ctx, repo.ID)
	if got.HostKey == nil || got.HostKey.Fingerprint != ssh.FingerprintSHA256(srv.HostKey()) {
		t.Fatalf("the first sync pinned %+v, want the server's key", got.HostKey)
	}

	other := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	srv.SetHostKeys(other)
	gitfetchtest.Run(t, r.Work, "commit", "-q", "--allow-empty", "-m", "Next")
	gitfetchtest.Run(t, r.Work, "push", "-q", "origin", "HEAD:main")
	res, err := e.s.Sync(ctx, repo.ID)
	if err != nil || res.ErrorCode != gitfetch.CodeHostKeyChanged {
		t.Fatalf("a sync after the key changed = %+v, %v", res, err)
	}
	got, _ = e.s.Get(ctx, repo.ID)
	fp := ssh.FingerprintSHA256(other.PublicKey())
	if got.PendingHostKey == nil || got.PendingHostKey.Fingerprint != fp {
		t.Fatalf("pending = %+v, want %s", got.PendingHostKey, fp)
	}
	if _, err := e.s.AcceptHostKey(ctx, repo.ID, "SHA256:nope"); code(err) != "host_key_fingerprint_mismatch" {
		t.Errorf("accepting another fingerprint = %v", err)
	}
	if _, err := e.s.AcceptHostKey(ctx, repo.ID, fp); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.AcceptHostKey(ctx, repo.ID, fp); code(err) != "host_key_not_pending" {
		t.Errorf("accepting twice = %v", err)
	}
	if res, err := e.s.Sync(ctx, repo.ID); err != nil || !res.OK() {
		t.Errorf("a sync after the accept = %+v, %v", res, err)
	}
}

func ptr[T any](v T) *T { return &v }

// recorder is a handler that records what it gets.
type recorder struct {
	mu   sync.Mutex
	seen []gitops.Changes
}

func (r *recorder) Apply(_ context.Context, _ gitops.Binding, _ gitops.SyncedCommit, c gitops.Changes) ([]gitops.Problem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, c)
	return nil, nil
}

func (r *recorder) last() gitops.Changes {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[len(r.seen)-1]
}

func paths(files []gitfetch.File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

// A handler gets the binding's whole folder besides what changed (GIT-02),
// and Reread hands it the folder again although the head hasn't moved.
func TestHandlersGetTheFolder(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	rec := &recorder{}
	e.s.AddHandler(gitops.KindProject, rec)
	r := gitfetchtest.NewRepo(t, true, layout)
	srv := gitfetchtest.ServeHTTP(t, r, "", "")
	repo := e.httpRepo(t, srv.URL+"/infra.git")
	b, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.Status == gitops.StatusOK })
	all := []string{"projects/web/caddy/compose.yaml", "projects/web/docs/README.md", "projects/web/playbooks/a.yml"}
	if c := rec.last(); !slices.Equal(paths(c.Files), all) || !slices.Equal(paths(c.Added), all) ||
		!slices.Equal(c.Skipped, []string{"projects/web/link"}) {
		t.Errorf("the first sync's changes = %+v", c)
	}

	r.Commit(t, "Change a.yml", map[string]string{"projects/web/playbooks/a.yml": "- hosts: db\n"})
	if _, err := e.s.Sync(e.as(e.admin), repo.ID); err != nil {
		t.Fatal(err)
	}
	if c := rec.last(); !slices.Equal(paths(c.Files), all) || !slices.Equal(paths(c.Changed), []string{"projects/web/playbooks/a.yml"}) ||
		len(c.Added) != 0 {
		t.Errorf("a push's changes = %+v", c)
	}

	n := len(rec.seen)
	err = e.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return e.s.Reread(ctx, q, b.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.LastCommit != "" })
	if len(rec.seen) != n+1 || !slices.Equal(paths(rec.last().Files), all) {
		t.Errorf("a reread handed %d more changes: %+v", len(rec.seen)-n, rec.last())
	}
}

// rereader is a handler that asks, once, for a reread of the binding while
// its sync runs, as an attach of a playbook may (GIT-02).
type rereader struct {
	recorder
	s    *gitops.Service
	db   func(context.Context, func(context.Context, *queries.Queries) error) error
	done bool
}

func (r *rereader) Apply(ctx context.Context, b gitops.Binding, c gitops.SyncedCommit, ch gitops.Changes) ([]gitops.Problem, error) {
	if !r.done {
		r.done = true
		if err := r.db(ctx, func(ctx context.Context, q *queries.Queries) error { return r.s.Reread(ctx, q, b.ID) }); err != nil {
			return nil, err
		}
	}
	return r.recorder.Apply(ctx, b, c, ch)
}

// A reread that comes while the binding's sync runs isn't lost: the sync
// doesn't record the head as the binding's, so the next sync reads the
// folder again.
func TestRereadDuringASync(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	rr := &rereader{s: e.s, db: e.w.DB.WriteTx}
	e.s.AddHandler(gitops.KindProject, rr)
	r := gitfetchtest.NewRepo(t, true, layout)
	srv := gitfetchtest.ServeHTTP(t, r, "", "")
	repo := e.httpRepo(t, srv.URL+"/infra.git")
	if _, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	head := gitfetchtest.Run(t, r.Work, "rev-parse", "HEAD")
	b := e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.LastCommit == head })
	rr.mu.Lock()
	n := len(rr.seen)
	rr.mu.Unlock()
	if n != 2 || b.Status != gitops.StatusOK {
		t.Errorf("the handler ran %d times, want 2: the first sync, and the reread's; the binding is %+v", n, b)
	}
}

// holder is a handler that records the commits that it gets, and holds the
// first sync that reaches it until release closes.
type holder struct {
	entered, release chan struct{}
	mu               sync.Mutex
	commits          []string
}

func (h *holder) Apply(ctx context.Context, _ gitops.Binding, c gitops.SyncedCommit, _ gitops.Changes) ([]gitops.Problem, error) {
	h.mu.Lock()
	h.commits = append(h.commits, c.Commit)
	first := len(h.commits) == 1
	h.mu.Unlock()
	if first {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
		}
	}
	return nil, nil
}

// A sync that's asked for while a sync of an older commit runs answers for
// every commit pushed before it was asked for: it gets the result of the
// sync that follows the running one, never the running one's (#228).
func TestSyncDuringASync(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	h := &holder{entered: make(chan struct{}), release: make(chan struct{})}
	e.s.AddHandler(gitops.KindProject, h)
	r := gitfetchtest.NewRepo(t, true, layout)
	srv := gitfetchtest.ServeHTTP(t, r, "", "")
	repo := e.httpRepo(t, srv.URL+"/infra.git")
	first := gitfetchtest.Run(t, r.Work, "rev-parse", "HEAD")
	if _, err := e.s.CreateBinding(e.as(e.admin), gitops.ProjectTarget(web), gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the binding's first sync never reached the handler")
	}

	// The first sync, of the first commit, runs: a push, and a sync asked
	// for after it.
	next := r.Commit(t, "Change a.yml", map[string]string{"projects/web/playbooks/a.yml": "- hosts: db\n"})
	type answer struct {
		res gitops.SyncResult
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		res, err := e.s.Sync(e.as(e.admin), repo.ID)
		answered <- answer{res, err}
	}()
	// The first sync claimed the binding's request: the repository's sync
	// is asked for again only by Sync, once it waits. Then the first sync
	// may end.
	deadline := time.Now().Add(10 * time.Second)
	for {
		row, err := e.w.DB.Read().GetGitRepository(t.Context(), repo.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.SyncRequestedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sync was never asked for")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(h.release)

	var a answer
	select {
	case a = <-answered:
	case <-time.After(10 * time.Second):
		t.Fatal("the sync never answered")
	}
	if a.err != nil || !a.res.OK() || a.res.Commit != next || a.res.Trigger != gitops.TriggerUser ||
		len(a.res.Bindings) != 1 || a.res.Bindings[0].Changed != 1 {
		t.Errorf("a sync asked for during the first one = %+v, %v; want the push, %s, with a.yml changed", a.res, a.err, next)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.commits, []string{first, next}) {
		t.Errorf("the handler got %v, want the first commit, %s, then the push, %s", h.commits, first, next)
	}
}

// A binding that a personal access token created syncs while the token is
// active, and pauses once it's revoked, saying why: a revoked token does
// nothing more (the user's rule of 2026-12-17, LATER-01). A resume with a
// session takes it over.
func TestTokenBindingStopsWithItsToken(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	maintainer := e.w.User(t)
	e.w.Bind(t, web, maintainer, rbac.MaintainerRole)
	repo := e.httpRepo(t, "https://forgejo.example/acme/infra.git")
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, discard())
	tok, pt, err := tokens.Create(e.as(maintainer), pats.NewToken{Name: "ci", Permissions: []string{string(rbac.GitBindingsManage)},
		ProjectIDs: []string{web}, ExpiresAt: time.Now().Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateBinding(testworld.AsPrincipal(context.Background(), p), gitops.ProjectTarget(web),
		gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatalf("a token's binding: %v", err)
	}
	if err := tokens.RevokeOwn(e.as(maintainer), pt.ID); err != nil {
		t.Fatal(err)
	}
	b := e.waitFor(t, gitops.ProjectTarget(web), func(b gitops.Binding) bool { return b.Status == gitops.StatusPaused })
	if b.PausedPermission != "" || !strings.Contains(b.PausedReason, "personal access token that set it up was revoked") {
		t.Errorf("the paused binding = %+v, want paused for its token", b)
	}
	r, err := e.s.ResumeBinding(e.as(maintainer), gitops.ProjectTarget(web))
	if err != nil || r.Status != gitops.StatusPending {
		t.Fatalf("a session's resume = %+v, %v", r, err)
	}
	time.Sleep(300 * time.Millisecond)
	if b, err := e.s.GetBinding(e.as(e.admin), gitops.ProjectTarget(web)); err != nil || b.Status == gitops.StatusPaused {
		t.Errorf("after a session took it over, the binding = %+v, %v", b, err)
	}
}

// A change of a binding's auto-deploy takes it over: with a session, the
// token that created it no longer pauses it when it's revoked (LATER-01).
func TestSessionChangeTakesOverABinding(t *testing.T) {
	e := newEnv(t)
	web := e.project(t, "web")
	maintainer := e.w.User(t)
	e.w.Bind(t, web, maintainer, rbac.MaintainerRole)
	repo := e.httpRepo(t, "https://forgejo.example/acme/infra.git")
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, discard())
	tok, pt, err := tokens.Create(e.as(maintainer), pats.NewToken{Name: "ci", Permissions: []string{string(rbac.GitBindingsManage)},
		ProjectIDs: []string{web}, ExpiresAt: time.Now().Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateBinding(testworld.AsPrincipal(context.Background(), p), gitops.ProjectTarget(web),
		gitops.NewBinding{RepositoryID: repo.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.UpdateBinding(e.as(maintainer), gitops.ProjectTarget(web), gitops.BindingUpdate{AutoDeploy: new(true)}); err != nil {
		t.Fatalf("a session's change of the auto-deploy: %v", err)
	}
	if err := tokens.RevokeOwn(e.as(maintainer), pt.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if b, err := e.s.GetBinding(e.as(e.admin), gitops.ProjectTarget(web)); err != nil || b.Status == gitops.StatusPaused {
		t.Errorf("after a session's change, the token's revocation paused the binding: %+v, %v", b, err)
	}
}
