//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
)

// commit commits the files to e2e/<repo>'s main through Forgejo's API, in
// one commit, and returns its ID: a file with content is created or
// changed, and one without, nil, deleted.
func (f *forgejoAPI) commit(t *testing.T, repo, message string, files map[string]*string) string {
	t.Helper()
	var ops []map[string]any
	for _, path := range slices.Sorted(maps.Keys(files)) {
		status, out := f.call(t, "GET", "/repos/e2e/"+repo+"/contents/"+path+"?ref=main", nil)
		var existing obj
		switch status {
		case 200:
			if err := json.Unmarshal(out, &existing); err != nil {
				t.Fatalf("Forgejo's %s: %v: %s", path, err, out)
			}
		case 404:
		default:
			t.Fatalf("Forgejo's %s: %d %s", path, status, out)
		}
		op := map[string]any{"path": path, "operation": "create"}
		if existing != nil {
			op["operation"], op["sha"] = "update", existing.str("sha")
		}
		if content := files[path]; content != nil {
			op["content"] = base64.StdEncoding.EncodeToString([]byte(*content))
		} else {
			op["operation"] = "delete"
		}
		ops = append(ops, op)
	}
	o := f.must(t, 201, "POST", "/repos/e2e/"+repo+"/contents", map[string]any{
		"branch": "main", "message": message, "files": ops,
	})
	return o.str("commit.sha")
}

// The playbooks of area 38.
var (
	gitPingV1 = "- name: Ping\n  hosts: all\n  gather_facts: false\n  tasks:\n    - ansible.builtin.ping:\n"
	gitPingV2 = gitPingV1 + "    - ansible.builtin.debug:\n        msg: pinged\n"
	// gitLocal targets the master, which a project's playbook may not.
	gitLocal  = "- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n"
	gitHello  = "- hosts: localhost\n  gather_facts: false\n  tasks:\n    - ansible.builtin.debug:\n        msg: hello from git\n"
	gitHello2 = gitHello + "    - ansible.builtin.debug:\n        msg: again\n"
)

// gitErrorPaths returns the paths of a binding's errors.
func gitErrorPaths(b obj) []string {
	return names(toObjs(b.get("errors")), "path")
}

// areaPlaybooksFromGit: playbooks from git (GIT-02), with the environment's
// Forgejo and a repository of the area's own, e2e/playbooks. e2e's
// maintainer binds the project's folder, whose playbooks/ become the
// project's playbooks: a push creates and updates them, and never runs one;
// a broken file shows its errors and keeps no other from syncing; an
// existing playbook of a file's name is adopted; a file in a subfolder is
// ignored. What git manages can't be changed through the API until it's
// detached, and a file that's gone marks its playbook, which stays. The
// admin binds the platform's playbooks, playbooks/, the same way.
func areaPlaybooksFromGit(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	fj := s.forgejo(t)
	const repo = "playbooks"

	// A rerun starts from no binding or playbook of the area's, and a new
	// e2e/playbooks. A binding's deletion leaves its playbooks as normal
	// ones, which can be deleted.
	s.run(t, call{user: admin, args: []string{"git", "binding", "delete", "--project", "e2e"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "playbooks-binding", "delete"}, poll: true})
	for _, name := range []string{"ping", "adopted", "bad", "twin"} {
		s.run(t, call{user: maintainer, args: []string{"playbook", "delete", name}, poll: true})
	}
	s.run(t, call{user: admin, args: []string{"platform-playbook", "delete", "git-hello"}, poll: true})
	s.run(t, call{user: admin, args: []string{"git", "repo", "delete", repo}, poll: true})
	if status, out := fj.call(t, "DELETE", "/repos/e2e/"+repo, nil); status != 204 && status != 404 {
		t.Fatalf("deleting e2e/%s: %d %s", repo, status, out)
	}
	fj.must(t, 201, "POST", "/user/repos", map[string]any{"name": repo, "private": true, "auto_init": true,
		"default_branch": "main"})

	// A playbook that's there before its file, with the same content.
	adopted := s.labObj(t, maintainer, "playbook", "create", "adopted", "-f", "/e2e/playbooks/check.yaml")
	runsBefore := names(s.labObj(t, maintainer, "playbook-run", "list").items(), "id")
	head := fj.commit(t, repo, "Add the playbooks", map[string]*string{
		"projects/e2e/playbooks/ping.yml":             new(gitPingV1),
		"projects/e2e/playbooks/bad.yml":              new(gitLocal),
		"projects/e2e/playbooks/adopted.yml":          new(adopted.str("content")),
		"projects/e2e/playbooks/twin.yml":             new(gitPingV1),
		"projects/e2e/playbooks/twin.yaml":            new(gitPingV1),
		"projects/e2e/playbooks/README.md":            new("# e2e's playbooks\n"),
		"projects/e2e/playbooks/setup/cloud-init.yml": new("#cloud-config\n"),
		"playbooks/git-hello.yml":                     new(gitHello),
	})

	// The admin connects the repository, and e2e's maintainer binds the
	// project's folder.
	r := s.labObj(t, admin, "git", "repo", "create", "--url", "ssh://git@forgejo:2222/e2e/"+repo+".git", "--branch", "main")
	fj.must(t, 201, "POST", "/repos/e2e/"+repo+"/keys", map[string]any{"title": "mylab", "key": r.str("deploy_key"),
		"read_only": true})
	s.labObj(t, maintainer, "git", "binding", "create", "--repo", repo, "--project", "e2e")

	// 1. The sync creates ping, at version 1, with the commit, and shows
	// bad.yml's errors, and the twins', on the binding. adopted is adopted,
	// at the version it had; the subfolder's file and the README are no
	// playbooks, nor errors.
	synced := s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	mustEqual(t, "the first sync", fmt.Sprint(synced.get("ok")), "true")
	mustEqual(t, "the first sync's commit", synced.str("commit"), head)
	ping := s.labObj(t, maintainer, "playbook", "get", "ping")
	mustEqual(t, "ping's version", ping.str("version"), "1")
	mustEqual(t, "ping's commit", ping.str("git.commit"), head)
	mustEqual(t, "ping's subject", ping.str("git.subject"), "Add the playbooks")
	mustEqual(t, "ping's file", ping.str("git.path"), "projects/e2e/playbooks/ping.yml")
	mustEqual(t, "ping managed by git", ping.str("managed_by_git"), "true")
	mustEqual(t, "ping missing from git", ping.str("missing_from_git"), "false")
	mustEqual(t, "ping's content", ping.str("content"), gitPingV1)
	b := s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
	if got, want := gitErrorPaths(b), []string{
		"projects/e2e/playbooks/bad.yml", "projects/e2e/playbooks/twin.yaml", "projects/e2e/playbooks/twin.yml",
	}; !slices.Equal(slices.Compact(got), want) {
		t.Fatalf("the binding's errors are about %v, want %v: %v", got, want, b.get("errors"))
	}
	mustContain(t, "bad.yml's error", fmt.Sprint(b.get("errors")), "targets localhost")
	got := s.labObj(t, maintainer, "playbook", "get", "adopted")
	mustEqual(t, "the adopted playbook's version", got.str("version"), adopted.str("version"))
	mustEqual(t, "the adopted playbook managed by git", got.str("managed_by_git"), "true")
	listed := names(s.labObj(t, maintainer, "playbook", "list").items(), "name")
	for _, name := range []string{"bad", "twin", "cloud-init", "README"} {
		if slices.Contains(listed, name) {
			t.Errorf("e2e has a playbook %s: %v", name, listed)
		}
	}

	// 2. A push changes ping: version 2, with the commit. No run starts.
	head = fj.commit(t, repo, "Ping, then say so", map[string]*string{"projects/e2e/playbooks/ping.yml": new(gitPingV2)})
	s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	ping = s.labObj(t, maintainer, "playbook", "get", "ping")
	mustEqual(t, "ping's version after a push", ping.str("version"), "2")
	mustEqual(t, "ping's commit after a push", ping.str("git.commit"), head)
	mustEqual(t, "ping's content after a push", ping.str("content"), gitPingV2)
	if after := names(s.labObj(t, maintainer, "playbook-run", "list").items(), "id"); !slices.Equal(after, runsBefore) {
		t.Fatalf("the runs after the pushes are %v, want %v: a push never runs a playbook", after, runsBefore)
	}

	// 3. What git manages can't be changed through the API, until it's
	// detached. Attached again, it takes its file at the next sync.
	s.labRefused(t, maintainer, "managed_by_git", "playbook", "update", "ping", "--description", "Mine")
	s.labRefused(t, maintainer, "managed_by_git", "playbook", "delete", "ping")
	detached := s.labObj(t, maintainer, "playbook", "detach", "ping")
	mustEqual(t, "the detached ping managed by git", detached.str("managed_by_git"), "false")
	mustEqual(t, "the detached ping", detached.str("git.detached"), "true")
	updated := s.labObj(t, maintainer, "playbook", "update", "ping", "-f", "/e2e/playbooks/debug.yaml")
	mustEqual(t, "the detached ping's update", updated.str("version"), "3")
	attached := s.labObj(t, maintainer, "playbook", "attach", "ping")
	mustEqual(t, "the attached ping managed by git", attached.str("managed_by_git"), "true")
	s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	ping = s.labObj(t, maintainer, "playbook", "get", "ping")
	mustEqual(t, "the attached ping's version", ping.str("version"), "4")
	mustEqual(t, "the attached ping's content", ping.str("content"), gitPingV2)
	auditHas(t, "e2e's audit log", s.labObj(t, maintainer, "audit", "list", "--action", "playbook.detached").items(),
		"playbook.detached", maintainer.Email)
	auditHas(t, "e2e's audit log", s.labObj(t, maintainer, "audit", "list", "--action", "playbook.created").items(),
		"playbook.created", "system")

	// 4. A file that's gone marks its playbook, which stays.
	head = fj.commit(t, repo, "Remove ping", map[string]*string{"projects/e2e/playbooks/ping.yml": nil})
	mustEqual(t, "the sync after the removal", s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e").str("commit"), head)
	ping = s.labObj(t, maintainer, "playbook", "get", "ping")
	mustEqual(t, "ping missing from git", ping.str("missing_from_git"), "true")
	mustEqual(t, "the missing ping's version", ping.str("version"), "4")

	// 5. The same with a platform playbook, as the admin.
	s.labObj(t, admin, "git", "playbooks-binding", "create", "--repo", repo)
	mustEqual(t, "the platform's sync", fmt.Sprint(s.labObj(t, admin, "git", "playbooks-binding", "sync").get("ok")), "true")
	hello := s.labObj(t, admin, "platform-playbook", "get", "git-hello")
	mustEqual(t, "git-hello's version", hello.str("version"), "1")
	mustEqual(t, "git-hello's commit", hello.str("git.commit"), head)
	mustEqual(t, "git-hello managed by git", hello.str("managed_by_git"), "true")
	mustEqual(t, "git-hello on the master alone", hello.str("needs_servers"), "false")
	head = fj.commit(t, repo, "Say hello again", map[string]*string{"playbooks/git-hello.yml": new(gitHello2)})
	s.labObj(t, admin, "git", "playbooks-binding", "sync")
	hello = s.labObj(t, admin, "platform-playbook", "get", "git-hello")
	mustEqual(t, "git-hello's version after a push", hello.str("version"), "2")
	mustEqual(t, "git-hello's commit after a push", hello.str("git.commit"), head)
	s.labRefused(t, admin, "managed_by_git", "platform-playbook", "update", "git-hello", "--description", "Mine")
	mustEqual(t, "the detached git-hello", s.labObj(t, admin, "platform-playbook", "detach", "git-hello").str("managed_by_git"), "false")
	mustEqual(t, "the detached git-hello's update",
		s.labObj(t, admin, "platform-playbook", "update", "git-hello", "--description", "Mine").str("description"), "Mine")
	mustEqual(t, "the attached git-hello", s.labObj(t, admin, "platform-playbook", "attach", "git-hello").str("managed_by_git"), "true")
	s.labObj(t, admin, "git", "playbooks-binding", "sync")
	fj.commit(t, repo, "Remove git-hello", map[string]*string{"playbooks/git-hello.yml": nil})
	s.labObj(t, admin, "git", "playbooks-binding", "sync")
	hello = s.labObj(t, admin, "platform-playbook", "get", "git-hello")
	mustEqual(t, "git-hello missing from git", hello.str("missing_from_git"), "true")
	mustEqual(t, "the missing git-hello's version", hello.str("version"), "2")

	// The bindings' deletion leaves their playbooks, as normal ones.
	s.lab(t, maintainer, "git", "binding", "delete", "--project", "e2e")
	s.lab(t, admin, "git", "playbooks-binding", "delete")
	ping = s.labObj(t, maintainer, "playbook", "get", "ping")
	mustEqual(t, "ping without its binding", ping.str("managed_by_git"), "false")
	if ping.get("git") != nil {
		t.Errorf("ping without its binding comes from %v", ping.get("git"))
	}
	for _, name := range []string{"ping", "adopted"} {
		s.lab(t, maintainer, "playbook", "delete", name)
	}
	s.lab(t, admin, "platform-playbook", "delete", "git-hello")
	s.lab(t, admin, "git", "repo", "delete", repo)
}
