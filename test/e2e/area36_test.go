//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// forgejoAPI is the environment's Forgejo, the forge of GitOps (GIT-01): its
// user e2e, an admin, and a token of theirs for its API, which the suite
// calls with curl inside its container.
type forgejoAPI struct {
	s     *suite
	token string
}

// forgejoPassword is the password of Forgejo's user e2e, which nothing but
// its creation uses.
const forgejoPassword = "e2e-Forgejo-1" //nolint:gosec // G101: the environment's own forge.

// forgejo makes Forgejo's user e2e, unless a run before did, and a token.
func (s *suite) forgejo(t *testing.T) *forgejoAPI {
	t.Helper()
	if _, errOut, code := s.shCode(t, "forgejo", "forgejo", "admin", "user", "create", "--admin", "--username", "e2e",
		"--password", forgejoPassword, "--email", "e2e@forgejo.test", "--must-change-password=false"); code != 0 &&
		!strings.Contains(errOut, "already exists") {
		t.Fatalf("creating Forgejo's user: %s", errOut)
	}
	token := strings.TrimSpace(s.sh(t, "forgejo", "forgejo", "admin", "user", "generate-access-token", "--username", "e2e",
		"--token-name", fmt.Sprintf("e2e-%d", time.Now().UnixNano()), "--scopes", "all", "--raw"))
	return &forgejoAPI{s: s, token: token}
}

// call calls Forgejo's API, and returns the status and the body.
func (f *forgejoAPI) call(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var in []byte
	if body != nil {
		var err error
		if in, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"curl", "-sS", "-X", method, "-H", "Authorization: token " + f.token, "-H",
		"Content-Type: application/json", "-w", "\n%{http_code}"}
	if in != nil {
		args = append(args, "--data-binary", "@-")
	}
	out := f.s.shIn(t, "forgejo", in, append(args, "http://127.0.0.1:3000/api/v1"+path)...)
	cut := strings.LastIndexByte(strings.TrimRight(out, "\n"), '\n')
	status, err := strconv.Atoi(strings.TrimSpace(out[cut+1:]))
	if err != nil {
		t.Fatalf("Forgejo's %s %s: %q", method, path, out)
	}
	return status, []byte(out[:max(cut, 0)])
}

// must calls Forgejo's API, fails t unless the status is want, and returns
// the body as an object.
func (f *forgejoAPI) must(t *testing.T, want int, method, path string, body any) obj {
	t.Helper()
	status, out := f.call(t, method, path, body)
	if status != want {
		t.Fatalf("Forgejo's %s %s: %d, want %d: %s", method, path, status, want, out)
	}
	var o obj
	_ = json.Unmarshal(out, &o)
	return o
}

// push commits the files to e2e/infra's main through Forgejo's API, a new
// file a commit, and returns the last commit's ID.
func (f *forgejoAPI) push(t *testing.T, files ...string) string {
	t.Helper()
	var sha string
	for _, path := range files {
		o := f.must(t, 201, "POST", "/repos/e2e/infra/contents/"+path, map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte("# " + path + "\n")), "message": "Add " + path,
		})
		sha = o.str("commit.sha")
	}
	return sha
}

// hostKeyFingerprint returns the SHA-256 fingerprint of Forgejo's SSH host
// key, as ssh-keygen -l prints it.
func (s *suite) forgejoFingerprint(t *testing.T) string {
	t.Helper()
	fields := strings.Fields(s.sh(t, "forgejo", "cat", "/var/lib/gitea/ssh/gitea.rsa.pub"))
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// areaGitOps: GitOps (GIT-01), with the environment's Forgejo. The admin
// connects e2e/infra over SSH, with its deploy key, and e2e's maintainer
// binds the project's folder, projects/e2e/, which never reads
// projects/e2e-b/. A push syncs it through the webhook, and, with the
// webhook gone, through polling. A changed host key stops the syncs until
// it's accepted; a maintainer who loses the role pauses the binding; and
// the platform's docs and playbooks bind their folders too.
func areaGitOps(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	fj := s.forgejo(t)

	// A rerun starts from no binding or repository of the area's, and a new
	// e2e/infra.
	s.run(t, call{user: admin, args: []string{"git", "binding", "delete", "--project", "e2e"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "docs-binding", "delete"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "playbooks-binding", "delete"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "repo", "delete", "infra"}, poll: true})
	if status, out := fj.call(t, "DELETE", "/repos/e2e/infra", nil); status != 204 && status != 404 {
		t.Fatalf("deleting e2e/infra: %d %s", status, out)
	}
	fj.must(t, 201, "POST", "/user/repos", map[string]any{"name": "infra", "private": true, "auto_init": true,
		"default_branch": "main"})
	head := fj.push(t, "docs/README.md", "playbooks/hello.yml", "projects/e2e/docs/README.md",
		"projects/e2e/playbooks/ping.yml", "projects/e2e-b/docs/README.md")

	// 1. The admin connects the repository over SSH: its deploy key, and its
	// webhook's secret, shown once. A maintainer can't.
	repo := s.labObj(t, admin, "git", "repo", "create", "--url", "ssh://git@forgejo:2222/e2e/infra.git", "--branch", "main")
	mustEqual(t, "the repository's name", repo.str("name"), "infra")
	mustEqual(t, "the repository's credentials", repo.str("auth"), "ssh_key")
	mustEqual(t, "the repository's webhook URL", repo.str("webhook_url"), "https://mylab.test/api/v1/git/hooks/"+repo.str("id"))
	mustContain(t, "the deploy key", repo.str("deploy_key"), "ssh-ed25519 ", " mylab-git:"+repo.str("id"))
	mustEqual(t, "the webhook secret's length", len(repo.str("webhook_secret")), 64)
	if repo.get("host_key") != nil {
		t.Errorf("a new repository's host key: %v", repo.get("host_key"))
	}
	s.labRefused(t, maintainer, "permission_denied", "git", "repo", "create", "--url", "ssh://git@forgejo:2222/e2e/other.git")
	fj.must(t, 201, "POST", "/repos/e2e/infra/keys", map[string]any{"title": "mylab", "key": repo.str("deploy_key"),
		"read_only": true})

	// 2. The maintainer binds e2e's folder, and no other. Its sync reads
	// projects/e2e/ at the head, pins Forgejo's host key, and records the
	// files, never projects/e2e-b/'s.
	s.labRefused(t, maintainer, "git_path_outside_project", "git", "binding", "create", "--repo", "infra",
		"--project", "e2e", "--path", "projects/e2e-b/")
	b := s.labObj(t, maintainer, "git", "binding", "create", "--repo", "infra", "--project", "e2e")
	mustEqual(t, "the binding's folder", b.str("path"), "projects/e2e/")
	mustEqual(t, "the binding's user", b.str("user_id"), maintainer.ID)
	synced := s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	mustEqual(t, "the binding's sync", fmt.Sprint(synced.get("ok")), "true")
	mustEqual(t, "the binding's sync's commit", synced.str("commit"), head)
	b = s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
	mustEqual(t, "the binding's status", b.str("status"), "ok")
	mustEqual(t, "the binding's last commit", b.str("last_commit"), head)
	mustEqual(t, "the binding's files", b.str("file_count"), "2")
	files := names(s.labObj(t, maintainer, "git", "binding", "files", "--project", "e2e").items(), "path")
	if !slices.Equal(files, []string{"projects/e2e/docs/README.md", "projects/e2e/playbooks/ping.yml"}) {
		t.Errorf("the binding's files = %v: never projects/e2e-b/'s", files)
	}
	pinned := s.forgejoFingerprint(t)
	mustEqual(t, "the pinned host key", s.labObj(t, admin, "git", "repo", "get", "infra").str("host_key.fingerprint"), pinned)
	if find(s.labObj(t, admin, "git", "binding", "list").items(), "id", b.str("id")) == nil {
		t.Errorf("the admin's binding list lacks e2e's")
	}
	s.labRefused(t, maintainer, "permission_denied", "git", "repo", "sync", "infra")

	// 3. Forgejo's webhook: a push syncs within seconds. A delivery with a
	// bad signature is a 401, and recorded.
	hook := fj.must(t, 201, "POST", "/repos/e2e/infra/hooks", map[string]any{
		"type": "forgejo", "active": true, "events": []string{"push"},
		"config": map[string]any{"url": repo.str("webhook_url"), "content_type": "json", "secret": repo.str("webhook_secret")},
	})
	head = fj.push(t, "projects/e2e/docs/network/README.md")
	waitFor(t, time.Minute, "the webhook's sync of "+head, func() (bool, string) {
		got := s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
		return got.str("last_commit") == head && got.str("file_count") == "3", got.str("last_commit")
	})
	code := strings.TrimSpace(s.sh(t, "client", "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}",
		"-H", "Content-Type: application/json", "-H", "X-Forgejo-Event: push", "-H", "X-Forgejo-Signature: 00",
		"--data", `{"ref":"refs/heads/main"}`, repo.str("webhook_url")))
	mustEqual(t, "a delivery with a bad signature", code, "401")
	deliveries := s.labObj(t, admin, "git", "delivery", "list", "infra").items()
	if d := find(deliveries, "reason", "bad_signature"); d == nil || d.str("status") != "401" || d.str("outcome") != "rejected" {
		t.Errorf("the bad delivery: %v", d)
	}
	if d := find(deliveries, "reason", "sync_requested"); d == nil || d.str("forge") != "forgejo" || d.str("after") != head {
		t.Errorf("Forgejo's delivery: %v", d)
	}

	// 4. Polling, with the webhook gone: within a minute.
	fj.must(t, 204, "DELETE", "/repos/e2e/infra/hooks/"+hook.str("id"), nil)
	updated := s.labObj(t, admin, "git", "repo", "update", "infra", "--poll-interval-seconds", "60")
	mustEqual(t, "the poll interval", updated.str("poll_interval_seconds"), "60")
	head = fj.push(t, "projects/e2e/playbooks/check.yml")
	waitFor(t, 2*time.Minute, "the poll's sync of "+head, func() (bool, string) {
		got := s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
		return got.str("last_commit") == head, got.str("last_commit")
	})

	// 5. Another host key stops the syncs until it's accepted.
	s.sh(t, "forgejo", "rm", "-f", "/var/lib/gitea/ssh/gitea.rsa", "/var/lib/gitea/ssh/gitea.rsa.pub")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, errOut, code, err := s.compose(ctx, nil, "restart", "forgejo"); err != nil || code != 0 {
		t.Fatalf("restarting Forgejo: %d %v %s", code, err, errOut)
	}
	waitFor(t, time.Minute, "Forgejo's new host key", func() (bool, string) {
		_, _, code := s.shCode(t, "forgejo", "test", "-s", "/var/lib/gitea/ssh/gitea.rsa.pub")
		return code == 0, "none yet"
	})
	changed := s.forgejoFingerprint(t)
	failed := s.labObj(t, admin, "git", "repo", "sync", "infra")
	mustEqual(t, "a sync after the host key changed", failed.str("error_code"), "host_key_changed")
	mustEqual(t, "the pending host key", s.labObj(t, admin, "git", "repo", "get", "infra").str("pending_host_key.fingerprint"), changed)
	s.labRefused(t, admin, "host_key_fingerprint_mismatch", "git", "repo", "host-key", "accept", "infra", "--fingerprint", pinned)
	accepted := s.labObj(t, admin, "git", "repo", "host-key", "accept", "infra", "--fingerprint", changed)
	mustEqual(t, "the accepted host key", accepted.str("host_key.fingerprint"), changed)
	mustEqual(t, "a sync after the accept", fmt.Sprint(s.labObj(t, admin, "git", "repo", "sync", "infra").get("ok")), "true")

	// 6. A maintainer who loses the role pauses the binding, which says
	// why. Resumed, it syncs on their behalf again. A pause by hand too.
	s.lab(t, admin, "member", "set", maintainer.ID, "--role", "viewer", "--project", "e2e")
	waitFor(t, 30*time.Second, "the binding paused", func() (bool, string) {
		got := s.labObj(t, admin, "git", "binding", "get", "--project", "e2e")
		return got.str("status") == "paused", got.str("status")
	})
	paused := s.labObj(t, admin, "git", "binding", "get", "--project", "e2e")
	mustEqual(t, "the lost permission", paused.str("permission"), "git_bindings.manage")
	mustContain(t, "why the binding is paused", paused.str("reason"), "git_bindings.manage")
	s.lab(t, admin, "member", "set", maintainer.ID, "--role", "maintainer", "--project", "e2e")
	mustEqual(t, "the resumed binding", s.labObj(t, maintainer, "git", "binding", "resume", "--project", "e2e").str("status"), "pending")
	waitFor(t, time.Minute, "the resumed binding's sync", func() (bool, string) {
		got := s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
		return got.str("status") == "ok" && got.str("last_commit") == head, got.str("status")
	})
	mustContain(t, "a pause's reason", s.labObj(t, maintainer, "git", "binding", "pause", "--project", "e2e").str("reason"),
		"paused by "+maintainer.Email)
	s.labObj(t, maintainer, "git", "binding", "resume", "--project", "e2e")

	// 7. The platform's bindings: the company's docs, docs/, and its
	// playbooks, playbooks/, the admin's alone.
	for _, kind := range []string{"docs", "playbooks"} {
		group := kind + "-binding"
		s.labRefused(t, maintainer, "permission_denied", "git", group, "get")
		pb := s.labObj(t, admin, "git", group, "create", "--repo", "infra")
		mustEqual(t, "the "+kind+" binding's folder", pb.str("path"), kind+"/")
		mustEqual(t, "the "+kind+" binding's sync", fmt.Sprint(s.labObj(t, admin, "git", group, "sync").get("ok")), "true")
		got := s.labObj(t, admin, "git", group, "get")
		mustEqual(t, "the "+kind+" binding's status", got.str("status"), "ok")
		mustEqual(t, "the "+kind+" binding's files", got.str("file_count"), "1")
		mustEqual(t, "the "+kind+" binding's file", strings.Join(names(s.labObj(t, admin, "git", group, "files").items(), "path"), " "),
			map[string]string{"docs": "docs/README.md", "playbooks": "playbooks/hello.yml"}[kind])
		mustEqual(t, "the paused "+kind+" binding", s.labObj(t, admin, "git", group, "pause").str("status"), "paused")
		mustEqual(t, "the resumed "+kind+" binding", s.labObj(t, admin, "git", group, "resume").str("status"), "pending")
		s.lab(t, admin, "git", group, "delete")
	}

	// 8. A new webhook secret, and the repository, which its binding keeps
	// until it's deleted.
	rotated := s.labObj(t, admin, "git", "repo", "rotate-secret", "infra")
	if rotated.str("webhook_secret") == repo.str("webhook_secret") || len(rotated.str("webhook_secret")) != 64 {
		t.Errorf("the rotated secret: %q", rotated.str("webhook_secret"))
	}
	if find(s.labObj(t, maintainer, "git", "repo", "list").items(), "name", "infra") == nil {
		t.Errorf("the maintainer's repository list lacks infra")
	}
	s.labRefused(t, admin, "git_repository_in_use", "git", "repo", "delete", "infra")
	s.lab(t, maintainer, "git", "binding", "delete", "--project", "e2e")
	s.lab(t, admin, "git", "repo", "delete", "infra")
}
