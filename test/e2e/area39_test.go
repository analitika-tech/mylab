//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The Compose files of area 39's stacks: a service that sleeps, and its
// changes.
var (
	gitWebV1 = "services:\n  app:\n    image: registry:5000/busybox:1.38.0\n    command: [sleep, \"86400\"]\n"
	gitWebV2 = gitWebV1 + "    environment:\n      REV: \"2\"\n"
	gitWebV3 = gitWebV1 + "    environment:\n      REV: \"3\"\n"
	gitDocs  = "# e2e\n"
	gitShell = "#!/bin/sh\nlabctl stack apply -f web/compose.yaml\n"
)

// gitDeployment returns the newest of a stack's, or a resource's,
// deployments that the binding's auto-deploy started, trigger gitops, or
// nil: args name it, and its project.
func (s *suite) gitDeployment(t *testing.T, u *user, args ...string) obj {
	t.Helper()
	for _, d := range s.labObj(t, u, append([]string{"deployment", "list"}, args...)...).items() {
		if d.str("trigger") == "gitops" {
			return d
		}
	}
	return nil
}

// areaStacksFromGit: stacks and Kubernetes resources from git, with
// auto-deploy (GIT-03), with the environment's Forgejo and a repository of
// the area's own, e2e/stacks. e2e's maintainer binds the project's folder
// with --auto-deploy: a push of web/compose.yaml creates the stack web,
// whose revision comes from git, and deploys it, with the trigger gitops; a
// stack of a folder's name is adopted, without a revision; scripts/ and
// docs/ are no stacks, and a bad name is the binding's error. Without
// auto-deploy, a push is a revision, and no deployment. What git manages
// refuses labctl stack apply; a restore pauses its auto-deploy, until the
// next push that changes its file, which deploys; a stack can be detached
// and attached again. A file that's gone marks its stack, whose services
// keep running. The admin does the same in e2e-k8s with
// shop/whoami.yaml, a resource in the namespace shop.
func areaStacksFromGit(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	k8s := []string{"--project", "e2e-k8s"}
	fj := s.forgejo(t)
	const repo = "stacks"

	// A rerun starts from no binding, stack or resource of the area's, and
	// a new e2e/stacks. A binding's deletion leaves its stacks and
	// resources as normal ones, which can be undeployed and deleted.
	s.run(t, call{user: admin, args: []string{"git", "binding", "delete", "--project", "e2e"}, poll: true})
	s.run(t, call{user: admin, args: append([]string{"git", "binding", "delete"}, k8s...), poll: true})
	s.run(t, call{user: maintainer, args: []string{"stack", "undeploy", "web", "--confirm", "web", "--follow"}, poll: true})
	for _, name := range []string{"web", "adopted"} {
		s.run(t, call{user: maintainer, args: []string{"stack", "delete", name}, poll: true})
	}
	s.run(t, call{user: admin, args: append([]string{"resource", "undeploy", "whoami", "--confirm", "whoami",
		"--delete-volumes", "--follow"}, k8s...), poll: true})
	s.run(t, call{user: admin, args: append([]string{"resource", "delete", "whoami"}, k8s...), poll: true})
	s.run(t, call{user: admin, args: []string{"git", "repo", "delete", repo}, poll: true})
	if status, out := fj.call(t, "DELETE", "/repos/e2e/"+repo, nil); status != 204 && status != 404 {
		t.Fatalf("deleting e2e/%s: %d %s", repo, status, out)
	}
	fj.must(t, 201, "POST", "/user/repos", map[string]any{"name": repo, "private": true, "auto_init": true,
		"default_branch": "main"})

	// A stack that's there before its folder, with the same file.
	adopted := s.run(t, call{user: maintainer, args: []string{"stack", "apply", "-f", "-", "--stack", "adopted", "-o", "json"},
		stdin: []byte(gitWebV1)}).obj(t)
	head := fj.commit(t, repo, "Add the stacks", map[string]*string{
		"projects/e2e/web/compose.yaml":      &gitWebV1,
		"projects/e2e/adopted/compose.yaml":  &gitWebV1,
		"projects/e2e/Bad_Name/compose.yaml": &gitWebV1,
		"projects/e2e/scripts/deploy.sh":     &gitShell,
		"projects/e2e/docs/README.md":        &gitDocs,
		"projects/e2e/docs/compose.yaml":     &gitWebV1,
	})
	r := s.labObj(t, admin, "git", "repo", "create", "--url", "ssh://git@forgejo:2222/e2e/"+repo+".git", "--branch", "main")
	fj.must(t, 201, "POST", "/repos/e2e/"+repo+"/keys", map[string]any{"title": "mylab", "key": r.str("deploy_key"),
		"read_only": true})

	// 1. Bound with --auto-deploy, the sync creates web, from git, and
	// deploys it, with the trigger gitops. adopted is adopted, without a
	// revision, and isn't deployed; scripts/ and docs/ are no stacks, and
	// Bad_Name is an error of the binding.
	b := s.labObj(t, maintainer, "git", "binding", "create", "--repo", repo, "--project", "e2e", "--auto-deploy")
	mustEqual(t, "the binding's auto-deploy", b.str("auto_deploy"), "true")
	synced := s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	mustEqual(t, "the first sync", fmt.Sprint(synced.get("ok")), "true")
	mustEqual(t, "the first sync's commit", synced.str("commit"), head)
	web := s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web's commit", web.str("git.commit"), head)
	mustEqual(t, "web's subject", web.str("git.subject"), "Add the stacks")
	mustEqual(t, "web's file", web.str("git.path"), "projects/e2e/web/compose.yaml")
	mustEqual(t, "web managed by git", web.str("managed_by_git"), "true")
	mustEqual(t, "web's revision", web.str("latest_revision.number"), "1")
	mustEqual(t, "web's content", web.str("content"), gitWebV1)
	revs := s.labObj(t, maintainer, "revision", "list", "web").items()
	mustEqual(t, "web's revision's source", revs[0].str("source"), "git")
	mustEqual(t, "web's revision's commit", revs[0].str("git.commit"), head)
	d := s.gitDeployment(t, maintainer, "web")
	if d == nil {
		t.Fatal("deployment list web has no deployment with the trigger gitops")
	}
	mustEqual(t, "web's deployment's revision", d.str("revision_number"), "1")
	s.lab2(t, maintainer, 0, "deployment", "output", d.str("id"), "--follow")
	got := s.labObj(t, maintainer, "stack", "get", "adopted")
	mustEqual(t, "the adopted stack managed by git", got.str("managed_by_git"), "true")
	mustEqual(t, "the adopted stack's revision", got.str("latest_revision.number"), adopted.str("latest_revision.number"))
	if s.gitDeployment(t, maintainer, "adopted") != nil {
		t.Error("the adopted stack, whose file is its revision, was deployed")
	}
	listed := names(s.labObj(t, maintainer, "stack", "list").items(), "name")
	for _, name := range []string{"scripts", "docs", "Bad_Name", "bad_name"} {
		if slices.Contains(listed, name) {
			t.Errorf("e2e has a stack %s: %v", name, listed)
		}
	}
	b = s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
	if got := gitErrorPaths(b); !slices.Equal(got, []string{"projects/e2e/Bad_Name/compose.yaml"}) {
		t.Errorf("the binding's errors are about %v: %v", got, b.get("errors"))
	}

	// 2. Without auto-deploy, a push is a revision, and no deployment.
	b = s.labObj(t, maintainer, "git", "binding", "update", "--project", "e2e", "--auto-deploy=false")
	mustEqual(t, "the binding's auto-deploy, turned off", b.str("auto_deploy"), "false")
	before := len(s.labObj(t, maintainer, "deployment", "list", "web").items())
	head = fj.commit(t, repo, "web, revision 2", map[string]*string{"projects/e2e/web/compose.yaml": &gitWebV2})
	mustEqual(t, "the sync of web's change", s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e").str("commit"), head)
	web = s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web's revision without auto-deploy", web.str("latest_revision.number"), "2")
	mustEqual(t, "web's commit without auto-deploy", web.str("git.commit"), head)
	mustEqual(t, "web's deployments without auto-deploy", len(s.labObj(t, maintainer, "deployment", "list", "web").items()), before)

	// 3. What git manages refuses labctl stack apply. A restore, deployed,
	// pauses web's auto-deploy, which the binding and web say; the next
	// push that changes its file writes it, resumes the auto-deploy and
	// deploys it. Detached, web is a normal stack; attached, git's again.
	s.run(t, call{user: maintainer, args: []string{"stack", "apply", "-f", "-", "--stack", "web"}, stdin: []byte(gitWebV3),
		want: 3, code: "managed_by_git"})
	s.lab2(t, maintainer, 0, "revision", "restore", "web", "1", "--deploy", "--follow")
	b = s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e")
	paused := toObjs(b.get("auto_deploy_paused"))
	if len(paused) != 1 || paused[0].str("name") != "web" || paused[0].str("kind") != "stack" {
		t.Fatalf("the binding's paused objects are %v", b.get("auto_deploy_paused"))
	}
	mustContain(t, "why web's auto-deploy is paused", paused[0].str("reason"), maintainer.Email, "restored revision 1, as revision 3",
		"projects/e2e/web/compose.yaml")
	web = s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web's auto-deploy after a restore", web.str("git.auto_deploy_paused"), "true")
	mustEqual(t, "web's revision after a restore", web.str("latest_revision.number"), "3")
	s.labObj(t, maintainer, "git", "binding", "update", "--project", "e2e", "--auto-deploy")
	head = fj.commit(t, repo, "web, revision 3", map[string]*string{"projects/e2e/web/compose.yaml": &gitWebV3})
	s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e")
	web = s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web's revision after a push that changes it", web.str("latest_revision.number"), "4")
	mustEqual(t, "web's auto-deploy after a push that changes it", web.str("git.auto_deploy_paused"), "false")
	mustEqual(t, "web's commit after a push that changes it", web.str("git.commit"), head)
	d = s.gitDeployment(t, maintainer, "web")
	mustEqual(t, "the resumed deployment's revision", d.str("revision_number"), "4")
	s.lab2(t, maintainer, 0, "deployment", "output", d.str("id"), "--follow")
	if paused := toObjs(s.labObj(t, maintainer, "git", "binding", "get", "--project", "e2e").get("auto_deploy_paused")); len(paused) != 0 {
		t.Errorf("the binding's paused objects after the push are %v", paused)
	}
	detached := s.labObj(t, maintainer, "stack", "detach", "web")
	mustEqual(t, "the detached web managed by git", detached.str("managed_by_git"), "false")
	mustEqual(t, "the detached web", detached.str("git.detached"), "true")
	mustEqual(t, "the detached web's description",
		s.labObj(t, maintainer, "stack", "update", "web", "--description", "Mine").str("description"), "Mine")
	mustEqual(t, "the attached web managed by git", s.labObj(t, maintainer, "stack", "attach", "web").str("managed_by_git"), "true")
	s.labRefused(t, maintainer, "managed_by_git", "stack", "delete", "web")
	auditHas(t, "e2e's audit log", s.labObj(t, maintainer, "audit", "list", "--action", "stack.detached").items(),
		"stack.detached", maintainer.Email)
	auditHas(t, "e2e's audit log", s.labObj(t, maintainer, "audit", "list", "--action", "stack.created").items(),
		"stack.created", "system")

	// 4. A file that's gone marks its stack, whose services keep running.
	head = fj.commit(t, repo, "Remove web", map[string]*string{"projects/e2e/web/compose.yaml": nil})
	mustEqual(t, "the sync after the removal", s.labObj(t, maintainer, "git", "binding", "sync", "--project", "e2e").str("commit"), head)
	web = s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web missing from git", web.str("missing_from_git"), "true")
	mustEqual(t, "the missing web's revision", web.str("latest_revision.number"), "4")
	waitFor(t, time.Minute, "web's service running", func() (bool, string) {
		svcs := s.labObj(t, maintainer, "stack", "services", "web").items()
		return len(svcs) == 1 && svcs[0].str("replicas.running") == "1", fmt.Sprint(svcs)
	})

	// 5. The same in e2e-k8s: shop/whoami.yaml, whose objects name no
	// namespace, is the resource whoami in shop, which deploys; gone from
	// git, it's marked, and its Deployment keeps running.
	whoami := strings.ReplaceAll(s.sh(t, "client", "cat", whoamiFile), "  namespace: shop\n", "")
	head = fj.commit(t, repo, "Add whoami", map[string]*string{"projects/e2e-k8s/shop/whoami.yaml": &whoami})
	s.labObj(t, admin, append([]string{"git", "binding", "create", "--repo", repo, "--auto-deploy"}, k8s...)...)
	mustEqual(t, "e2e-k8s's sync", s.labObj(t, admin, append([]string{"git", "binding", "sync"}, k8s...)...).str("commit"), head)
	res := s.labObj(t, admin, append([]string{"resource", "get", "whoami"}, k8s...)...)
	mustEqual(t, "whoami's commit", res.str("git.commit"), head)
	mustEqual(t, "whoami's namespace", res.str("namespace"), "shop")
	mustEqual(t, "whoami managed by git", res.str("managed_by_git"), "true")
	d = s.gitDeployment(t, admin, append([]string{"whoami"}, k8s...)...)
	if d == nil {
		t.Fatal("deployment list whoami has no deployment with the trigger gitops")
	}
	s.lab2(t, admin, 0, append([]string{"deployment", "output", d.str("id"), "--follow"}, k8s...)...)
	mustEqual(t, "the detached whoami",
		s.labObj(t, admin, append([]string{"resource", "detach", "whoami"}, k8s...)...).str("managed_by_git"), "false")
	mustEqual(t, "the attached whoami",
		s.labObj(t, admin, append([]string{"resource", "attach", "whoami"}, k8s...)...).str("managed_by_git"), "true")
	head = fj.commit(t, repo, "Remove whoami", map[string]*string{"projects/e2e-k8s/shop/whoami.yaml": nil})
	mustEqual(t, "e2e-k8s's sync after the removal",
		s.labObj(t, admin, append([]string{"git", "binding", "sync"}, k8s...)...).str("commit"), head)
	mustEqual(t, "whoami missing from git",
		s.labObj(t, admin, append([]string{"resource", "get", "whoami"}, k8s...)...).str("missing_from_git"), "true")
	mustEqual(t, "whoami's Deployment after the removal", strings.TrimSpace(s.vm(t, 5, "k3s", "kubectl", "-n", "shop",
		"get", "deployment", "whoami", "-o", "jsonpath={.status.readyReplicas}")), "1")

	// The bindings' deletion leaves their stacks and resources, as normal
	// ones, which the area undeploys and deletes.
	s.lab(t, maintainer, "git", "binding", "delete", "--project", "e2e")
	s.lab(t, admin, append([]string{"git", "binding", "delete"}, k8s...)...)
	web = s.labObj(t, maintainer, "stack", "get", "web")
	mustEqual(t, "web without its binding", web.str("managed_by_git"), "false")
	s.lab2(t, maintainer, 0, "stack", "undeploy", "web", "--confirm", "web", "--follow")
	for _, name := range []string{"web", "adopted"} {
		s.lab(t, maintainer, "stack", "delete", name)
	}
	s.lab2(t, admin, 0, append([]string{"resource", "undeploy", "whoami", "--confirm", "whoami", "--delete-volumes", "--follow"}, k8s...)...)
	s.lab(t, admin, append([]string{"resource", "delete", "whoami"}, k8s...)...)
	s.lab(t, admin, "git", "repo", "delete", repo)
}
