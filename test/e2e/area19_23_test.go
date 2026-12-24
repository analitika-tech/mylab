//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// sseFirst opens a server-sent events stream as u, as the web UI does, and
// returns the data of its first event.
func (s *suite) sseFirst(t *testing.T, u *user, path string) obj {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, masterURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+u.Token)
	res, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = res.Body.Close() }()
	s.rec.write(s.rec.api, apiRecord{Step: s.step, User: u.Name, Method: http.MethodGet, Path: path, Status: res.StatusCode, Want: 200,
		OK: res.StatusCode == http.StatusOK, At: time.Now().UTC()})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", path, res.StatusCode)
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var o obj
			if err := json.Unmarshal([]byte(data), &o); err != nil {
				t.Fatalf("GET %s: an event's data: %v", path, err)
			}
			return o
		}
	}
	t.Fatalf("GET %s: no event: %v", path, sc.Err())
	return nil
}

// auditHas checks that an audit list has an event of the action, by the
// actor: an email address, or an actor type such as system.
func auditHas(t *testing.T, where string, items []obj, action, actor string) {
	t.Helper()
	for _, e := range items {
		if e.str("action") == action && (e.str("actor.email") == actor || e.str("actor.type") == actor) {
			return
		}
	}
	t.Fatalf("%s has no %s by %s", where, action, actor)
}

// formAt is the form of page that starts with tag, its opening tag, up to
// its end.
func formAt(t *testing.T, what, page, tag string) string {
	t.Helper()
	i := strings.Index(page, tag)
	if i < 0 {
		t.Fatalf("%s: no %q in:\n%s", what, tag, page)
	}
	n := strings.Index(page[i:], "</form>")
	if n < 0 {
		t.Fatalf("%s: the form %q has no end", what, tag)
	}
	return page[i : i+n+len("</form>")]
}

// areaInventory: the project's inventory, the overview stream, and the audit
// logs, the platform's and e2e's.
func areaInventory(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	auditor := s.user(t, "auditor")
	viewer := s.user(t, "viewer")

	s.failedDeploy(t, maintainer)

	md := s.lab(t, maintainer, "inventory")
	mustContain(t, "the inventory's Markdown", md, "## Attention", "vm-1", "vm-2", "vm-3", "alpha", "beta", "beta_ticker")
	inv := s.labObj(t, maintainer, "inventory")
	mustEqual(t, "the inventory's servers", strings.Join(names(toObjs(inv.get("servers.items")), "name"), " "), "vm-1 vm-2 vm-3")
	for _, srv := range toObjs(inv.get("servers.items")) {
		mustEqual(t, srv.str("name")+"'s worker, connected", srv.str("worker.connected"), "true")
		mustEqual(t, srv.str("name")+"'s worker's version", srv.str("worker.version"), s.cfg.version)
	}
	stacks := toObjs(inv.get("stacks.items"))
	mustEqual(t, "the inventory's stacks", strings.Join(names(stacks, "name"), " "), "alpha beta")
	for _, st := range stacks {
		mustEqual(t, st.str("name")+" deployed", st.str("deployed"), "true")
	}
	// INV-02 and INV-03 change what Attention says of stacks that run
	// unmanaged and of outdated workers: neither is here, so it has nothing
	// about the stacks or the workers either way.
	for _, it := range toObjs(inv.get("attention.items")) {
		b, _ := json.Marshal(it)
		if c := it.str("code"); strings.HasPrefix(c, "stack") || strings.HasPrefix(c, "worker") || strings.Contains(string(b), `"alpha"`) || strings.Contains(string(b), `"beta"`) {
			t.Fatalf("Attention has an item about a deployed stack or the workers: %s", b)
		}
	}

	// The overview stream, which the web UI's Cluster page shows.
	o := s.sseFirst(t, maintainer, "/api/v1/projects/"+s.id(t, "project", "e2e")+"/monitoring")
	mustEqual(t, "the overview: the cluster", o.str("cluster.status"), "available")
	mustEqual(t, "the overview: the nodes ready", o.str("cluster.health.nodes.ready"), "3")
	mustEqual(t, "the overview: the services", o.str("services"), `{"ok":5}`)
	mustEqual(t, "the overview: the stacks", o.str("stacks"), `{"ok":2}`)
	mustEqual(t, "the overview: the attention", o.str("attention_total"), "0")
	workers := toObjs(o.get("workers"))
	mustEqual(t, "the overview: the workers", strings.Join(names(workers, "server.name"), " "), "vm-1 vm-2 vm-3")
	for _, w := range workers {
		mustEqual(t, "the overview: "+w.str("server.name")+"'s worker", w.str("connected"), "true")
	}

	// The platform's audit log: the setup, the invites and the roles'
	// changes, with their actors. The setup's is the client that had the
	// setup token, without a session.
	platform := s.labObj(t, admin, "audit", "list-all", "--limit", "200", "--action", "setup.admin_created").items()
	auditHas(t, "the platform's audit log", platform, "setup.admin_created", "anonymous")
	mustEqual(t, "the setup's target", platform[0].str("target.id"), admin.ID)
	for _, a := range []string{"invite.created", "invite.revoked", "invite.resent", "role.created", "role.updated", "role.deleted", "user.disabled"} {
		auditHas(t, "the platform's audit log", s.labObj(t, admin, "audit", "list-all", "--limit", "200", "--action", a).items(), a, admin.Email)
	}
	for _, name := range []string{"maintainer", "operator", "viewer", "auditor", "maintainer-b", "throwaway"} {
		u := s.user(t, name)
		accepted := s.labObj(t, admin, "audit", "list-all", "--limit", "200", "--action", "invite.accepted", "--actor", u.ID).items()
		auditHas(t, "the platform's audit log", accepted, "invite.accepted", u.Email)
	}

	// e2e's, as the auditor, whose role reads it: the variables' changes,
	// the deployments, the worker's revocation and the role bindings.
	e2e := func(action string) []obj {
		return s.labObj(t, auditor, "audit", "list", "--limit", "200", "--action", action).items()
	}
	auditHas(t, "e2e's audit log", e2e("variable.created"), "variable.created", maintainer.Email)
	auditHas(t, "e2e's audit log", e2e("variable.updated"), "variable.updated", maintainer.Email)
	auditHas(t, "e2e's audit log", e2e("deployment.started"), "deployment.started", s.user(t, "operator").Email)
	auditHas(t, "e2e's audit log", e2e("deployment.finished"), "deployment.finished", "system")
	auditHas(t, "e2e's audit log", e2e("stack.undeployed"), "stack.undeployed", "system")
	auditHas(t, "e2e's audit log", e2e("worker.revoked"), "worker.revoked", maintainer.Email)
	auditHas(t, "e2e's audit log", e2e("worker.registered"), "worker.registered", "worker")
	auditHas(t, "e2e's audit log", e2e("role_binding.granted"), "role_binding.granted", admin.Email)
	if find(e2e("worker.revoked"), "target.id", s.id(t, "worker", "vm-3 revoked")) == nil {
		t.Fatal("e2e's audit log doesn't have vm-3's first worker revoked")
	}

	// The refusal: the viewer's role doesn't read the audit log.
	s.labRefused(t, viewer, "permission_denied", "audit", "list")

	s.unmanagedStacks(t, maintainer)
}

// failedDeploy: a deploy of a stack's latest revision that fails, after
// revision 1 deployed (#243). labctl prints the restore of revision 1 after
// the output, and the inventory has no stack_outdated, which would suggest
// deploying the revision that failed again: its deployment_failed says that
// revision 1 is the last that deployed (#254), suggests the restore, and has
// the output's command in its message, as the web UI's Inventory page
// shows; the stack's page offers Restore revision 1 and deploy in place of
// the deploy's form, with Deploy revision 2 again, a secondary button that
// posts the stack's deploy, under it (UI-59). A revision saved since is
// outdated again, and the stack's page deploys it. The restore leaves
// nothing to attend to, and the stack is gone afterwards.
func (s *suite) failedDeploy(t *testing.T, maintainer *user) {
	t.Helper()
	project := s.id(t, "project", "e2e")
	s.waitRemovedNetworks(t)
	s.lab2(t, maintainer, 0, "stack", "apply", "-f", stacksDir+"inv-fail/compose.yaml", "--deploy", "--follow")
	res := s.lab2(t, maintainer, 1, "stack", "apply", "-f", stacksDir+"inv-fail-broken/compose.yaml", "--stack", "inv-fail",
		"--deploy", "--follow")
	failed := s.labObj(t, maintainer, "deployment", "list", "inv-fail").items()[0]
	mustEqual(t, "the failed deployment's revision", failed.str("revision_number"), "2")
	mustEqual(t, "the failed deployment's status", failed.str("status"), "failed")
	output := "labctl deployment output " + failed.str("id") + " --project " + project
	message := "Revision 2 failed to deploy; revision 1 is the last that deployed. " + output + " says why. The next deploy " +
		"takes revision 2 again, unless a restore of revision 1 makes it the latest."
	restore := "labctl revision restore inv-fail 1 --deploy --follow --project " + project
	mustContain(t, "the failed apply's restore", res.stderr, "The deployment "+failed.str("id")+": failed.\n"+message+"\n"+
		"Restore it with: "+restore+"\n")

	items := func(inv obj) map[string]obj {
		t.Helper()
		out := map[string]obj{}
		for _, it := range toObjs(inv.get("attention.items")) {
			if it.str("resource.name") == "inv-fail" {
				out[it.str("code")] = it
			}
		}
		return out
	}
	got := items(s.labObj(t, maintainer, "inventory"))
	if got["stack_outdated"] != nil {
		t.Fatalf("after the failed deploy, the inventory suggests deploying it again: %v", got["stack_outdated"])
	}
	it := got["deployment_failed"]
	if it == nil {
		t.Fatalf("the inventory has no deployment_failed about inv-fail: %v", got)
	}
	mustEqual(t, "deployment_failed's message", it.str("message"), message)
	mustEqual(t, "deployment_failed's command", it.str("command"), restore)
	mustEqual(t, "deployment_failed's permission", it.str("permission"), "stacks.update")
	mustContain(t, "the inventory's Markdown", s.lab(t, maintainer, "inventory"),
		"| deployment_failed | stack `inv-fail` | "+message+" | `"+restore+"` | `stacks.update` |")
	mustContain(t, "the web UI's Inventory page", s.webBody(t, maintainer, "/projects/"+project+"/inventory"),
		">"+message+"</td>", "<code>"+restore+"</code>")
	stackPage := "/projects/" + project + "/stacks/" + s.labObj(t, maintainer, "stack", "get", "inv-fail").str("id")
	page := s.webBody(t, maintainer, stackPage)
	mustContain(t, "the web UI's stack page", page, "Revision 2 failed to deploy; revision 1 is the last that deployed.")
	restoreAt := `<form method="post" action="` + stackPage + `/revisions/1/restore" class="panel space-y-4 p-4">`
	retryAt := `<form method="post" action="` + stackPage + `/deploy" class="space-y-2">`
	mustContain(t, "the web UI's stack page's restore", formAt(t, "the web UI's stack page", page, restoreAt),
		`<input type="hidden" name="deploy" value="true">`,
		`<button type="submit" class="btn btn-primary" data-busy="Deploying…">Restore revision 1 and deploy</button>`)
	mustContain(t, "the web UI's stack page's retry", formAt(t, "the web UI's stack page", page, retryAt),
		`<input type="hidden" name="expected_revision" value="2">`,
		`<button type="submit" class="btn btn-ghost" data-busy="Deploying…">Deploy revision 2 again</button>`)
	if strings.Index(page, retryAt) < strings.Index(page, restoreAt) {
		t.Fatal("after the failed deploy, the web UI's stack page has Deploy revision 2 again before the restore, want it under it")
	}
	if n := strings.Count(page, `action="`+stackPage+`/deploy"`); n != 1 {
		t.Fatalf("after the failed deploy, the web UI's stack page has %d forms that deploy, want Deploy revision 2 again alone", n)
	}

	// A revision saved since is a file that nobody has tried yet.
	file, err := os.ReadFile(filepath.Join("testdata", "stacks", "inv-fail", "compose.yaml")) //nolint:gosec // G304: the suite's own fixtures.
	if err != nil {
		t.Fatal(err)
	}
	s.run(t, call{user: maintainer, args: []string{"stack", "apply", "-f", "-", "--stack", "inv-fail", "--message", "inv-fail 3"},
		stdin: append(file, "# saved after the failed deploy\n"...)})
	got = items(s.labObj(t, maintainer, "inventory"))
	if it := got["stack_outdated"]; it == nil || it.str("message") != "Revision 3 is the latest, and revision 1 is deployed." ||
		it.str("command") != "labctl deploy inv-fail --follow --project "+project {
		t.Fatalf("after revision 3, stack_outdated is %v", it)
	}
	if it := got["deployment_failed"]; it == nil || it.str("message") != "The latest deployment failed, a deploy: its output says why." ||
		it.str("command") != output {
		t.Fatalf("after revision 3, deployment_failed is %v", it)
	}
	page = s.webBody(t, maintainer, stackPage)
	mustContain(t, "the web UI's stack page after revision 3", formAt(t, "the web UI's stack page after revision 3", page,
		`<form method="post" action="`+stackPage+`/deploy" class="panel space-y-4 p-4">`),
		`<button type="submit" class="btn btn-primary" data-busy="Deploying…">Deploy revision 3</button>`)
	if strings.Contains(page, "Restore revision") || strings.Contains(page, " again</button>") {
		t.Fatal("after revision 3, the web UI's stack page offers a restore, or a deploy again")
	}

	// The restore, revision 4, leaves nothing to attend to.
	s.lab2(t, maintainer, 0, "revision", "restore", "inv-fail", "1", "--deploy", "--follow")
	waitFor(t, time.Minute, "no attention item about inv-fail", func() (bool, string) {
		got := items(s.labObj(t, maintainer, "inventory"))
		return len(got) == 0, fmt.Sprint(got)
	})

	s.lab2(t, maintainer, 0, "stack", "undeploy", "inv-fail", "--confirm", "inv-fail", "--follow")
	mustEqual(t, "stack delete inv-fail", s.lab(t, maintainer, "stack", "delete", "inv-fail"), "Stack deleted.\n")
	s.waitRemovedNetworks(t)
}

// unmanagedStacks: stacks that run in the cluster, but that myLab didn't
// deploy (INV-02). As when a running stack is taken over, they're deployed
// by hand with docker stack deploy on vm-1, as an operator would, since
// it's the situation under test; then saved with labctl stack apply, without --deploy. The inventory
// reports them as stack_running_unmanaged, never stack_not_deployed, and a
// stack of jobs gets no command; a saved stack that isn't in the cluster is
// stack_not_deployed, with the deploy, as before. They're gone afterwards.
func (s *suite) unmanagedStacks(t *testing.T, maintainer *user) {
	t.Helper()
	pw, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-1", pw, "sh", "-c", "docker login registry:5000 --username lab --password-stdin >/dev/null 2>&1")
	for _, name := range []string{"takeover", "importer"} {
		file, err := os.ReadFile(filepath.Join("testdata", "stacks", name, "compose.yaml")) //nolint:gosec // G304: the suite's own fixtures.
		if err != nil {
			t.Fatal(err)
		}
		s.shIn(t, "vm-1", file, "docker", "stack", "deploy", "--with-registry-auth", "--detach=true", "--compose-file", "-", name)
		s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+name+"/compose.yaml")
	}
	s.vm(t, 1, "docker", "logout", "registry:5000")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"takeover/compose.yaml", "--stack", "idle")
	waitFor(t, 2*time.Minute, "takeover and importer in the cluster's stacks", func() (bool, string) {
		list := names(s.labObj(t, maintainer, "cluster", "stacks").items(), "name")
		slices.Sort(list)
		return strings.Join(list, " ") == "alpha beta importer takeover", strings.Join(list, " ")
	})

	inv := s.labObj(t, maintainer, "inventory")
	item := func(stack string) obj {
		t.Helper()
		var found obj
		for _, it := range toObjs(inv.get("attention.items")) {
			if it.str("resource.name") != stack {
				continue
			}
			if found != nil {
				t.Fatalf("Attention has two items about %s", stack)
			}
			found = it
		}
		if found == nil {
			t.Fatalf("Attention has no item about %s", stack)
		}
		return found
	}
	project := s.id(t, "project", "e2e")
	for stack, want := range map[string]struct{ message, command, permission string }{
		// The preview of a deploy that would take it over (DEP-09).
		"takeover": {"It runs in the cluster, but was never deployed from myLab.",
			"labctl stack diff takeover --project " + project, "deployments.create"},
		"importer": {"It runs in the cluster, but was never deployed from myLab. Its latest revision has job services, " +
			"which a deploy runs again, so no command is suggested.", "", ""},
	} {
		it := item(stack)
		mustEqual(t, stack+"'s item", it.str("code"), "stack_running_unmanaged")
		mustEqual(t, stack+"'s message", it.str("message"), want.message)
		mustEqual(t, stack+"'s command", it.str("command"), want.command)
		mustEqual(t, stack+"'s permission", it.str("permission"), want.permission)
	}
	idle := item("idle")
	mustEqual(t, "idle's item", idle.str("code"), "stack_not_deployed")
	mustEqual(t, "idle's message", idle.str("message"), "The stack isn't deployed: it never was, or it was removed.")
	mustEqual(t, "idle's command", idle.str("command"), "labctl deploy idle --follow --project "+project)
	for _, it := range toObjs(inv.get("attention.items")) {
		if strings.Contains(it.str("command"), "importer") {
			t.Fatalf("Attention suggests a command that runs importer's job: %s", it.str("command"))
		}
	}
	mustContain(t, "the inventory's Markdown", s.lab(t, maintainer, "inventory"),
		"| stack_running_unmanaged | stack `takeover` | It runs in the cluster, but was never deployed from myLab. | "+
			"`labctl stack diff takeover --project "+project+"` | `deployments.create` |")
	// Its command previews the deploy that would take it over: the file
	// that was saved is the one that runs, so it would change nothing.
	res := s.lab2(t, maintainer, 0, "stack", "diff", "takeover")
	mustContain(t, "stack diff takeover", res.stdout, "takeover_web: unchanged, restart no\n", "A deploy would change nothing.\n")

	for _, name := range []string{"takeover", "importer"} {
		s.lab2(t, maintainer, 0, "stack", "undeploy", name, "--confirm", name, "--follow")
	}
	for _, name := range []string{"takeover", "importer", "idle"} {
		mustEqual(t, "stack delete "+name, s.lab(t, maintainer, "stack", "delete", name), "Stack deleted.\n")
	}
	mustEqual(t, "docker stack ls after the unmanaged stacks", sortedLines(s.vm(t, 1, "docker", "stack", "ls", "--format", "{{.Name}}")),
		"alpha\nbeta")
}

// areaIsolation: what one project has, the other's users don't see.
func areaIsolation(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	operator := s.user(t, "operator")
	e2e, e2eB := s.id(t, "project", "e2e"), s.id(t, "project", "e2e-b")

	alpha := s.id(t, "stack", "alpha")
	deployment := s.labObj(t, operator, "deployment", "list", "alpha").items()[0].str("id")
	// maintainer-b asks for e2e's, by name and by ID, in e2e: it isn't
	// there for them.
	for _, args := range [][]string{
		{"project", "get", e2e},
		{"stack", "get", "alpha"}, {"stack", "get", alpha},
		{"server", "get", "vm-1"}, {"server", "get", s.id(t, "server", "vm-1")},
		{"variable", "get", "E2E_PLAIN"}, {"variable", "list"},
		{"deployment", "get", deployment}, {"deployment", "list", alpha},
	} {
		s.labRefused(t, maintainerB, "project_not_found", append(args, "--project", e2e)...)
	}
	// And in e2e-b, with e2e's IDs.
	s.labRefused(t, maintainerB, "stack_not_found", "stack", "get", alpha, "--project", e2eB)
	s.labRefused(t, maintainerB, "server_not_found", "server", "get", s.id(t, "server", "vm-1"), "--project", e2eB)
	s.labRefused(t, maintainerB, "deployment_not_found", "deployment", "get", deployment, "--project", e2eB)

	// The other way round.
	vm4 := s.id(t, "server", "vm-4")
	for _, args := range [][]string{
		{"project", "get", e2eB}, {"server", "get", "vm-4"}, {"server", "get", vm4},
		{"variable", "get", "DB_PASSWORD"}, {"playbook", "list"}, {"playbook-run", "list"},
	} {
		s.labRefused(t, maintainer, "project_not_found", append(args, "--project", e2eB)...)
	}
	s.labRefused(t, maintainer, "server_not_found", "server", "get", vm4, "--project", e2e)

	// e2e-k8s (K8S-10): a member of e2e only sees none of its namespaces,
	// resources, pods or logs. And its workers serve no other project's
	// k8s.* commands: a Kubernetes project without a worker of its own has
	// no cluster to read.
	k8s := s.id(t, "project", "e2e-k8s")
	admin := s.user(t, "admin")
	pod := tickerPod(t, s)
	ticker := s.labObj(t, admin, "resource", "get", "ticker", "--project", k8s).str("id")
	for _, args := range [][]string{
		{"namespace", "list"}, {"resource", "list"}, {"resource", "get", "ticker"}, {"cluster", "namespaces"},
		{"cluster", "tree", "--namespace", "shop"}, {"pod", "get", "shop/" + pod}, {"inventory"},
		{"logs", "deployment/ticker", "--namespace", "shop", "--tail", "1"},
		{"exec", "pod/" + pod, "--namespace", "shop", "-c", "ticker", "--", "true"},
	} {
		s.labRefused(t, maintainer, "project_not_found", withProject(args, k8s)...)
	}
	s.labRefused(t, maintainer, "cluster_type_mismatch", "resource", "get", ticker, "--project", e2e)
	empty := s.labObj(t, admin, "project", "create", "isolation-k8s", "--cluster-type", "kubernetes").str("id")
	for _, args := range [][]string{{"cluster", "namespaces"}, {"cluster", "tree", "--namespace", "shop"},
		{"logs", "deployment/ticker", "--namespace", "shop", "--tail", "1"}} {
		s.labRefused(t, admin, "cluster_unavailable", append(args, "--project", empty)...)
	}
	mustEqual(t, "project delete isolation-k8s", s.lab(t, admin, "project", "delete", "isolation-k8s", "--confirm", "isolation-k8s"),
		"Project deleted.\n")

	// maintainer-b's events show nothing of e2e: e2e's deploy ends before
	// e2e-b's run starts, and the stream's events come in order.
	b := s.startStream(t, call{user: maintainerB, args: []string{"events", "-o", "json", "--debug"}, want: 130}, "/api/v1/events")
	s.lab2(t, operator, 0, "deploy", "beta", "--follow")
	s.lab2(t, maintainerB, 0, "run", "extra", "--server", "vm-4", "-e", "key=isolation", "--follow")
	var before []string
	deadline := time.After(2 * time.Minute)
	for done := false; !done; {
		select {
		case line, ok := <-b.lines:
			if !ok {
				t.Fatalf("labctl events ended: %s", b.stderr())
			}
			before = append(before, line)
			var e struct {
				Event string `json:"event"`
				Data  obj    `json:"data"`
			}
			done = json.Unmarshal([]byte(line), &e) == nil && e.Event == "playbook_run.updated" && e.Data.str("resource.status") == "succeeded"
		case <-deadline:
			t.Fatalf("maintainer-b's events never showed e2e-b's run: %v", before)
		}
	}
	for _, line := range before {
		if strings.Contains(line, e2e) {
			t.Fatalf("maintainer-b got an event of e2e: %s", line)
		}
	}
	b.interrupt()
	b.wait(t, 30*time.Second)
}

// waitMaster waits until the master answers /readyz through Caddy.
func (s *suite) waitMaster(t *testing.T) {
	t.Helper()
	waitFor(t, 3*time.Minute, "the master ready through Caddy", func() (bool, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, masterURL+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.http.Do(req)
		if err != nil {
			return false, err.Error()
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK, res.Status
	})
}

// afterRestart checks what must survive a restart: every context's session,
// the workers, the stacks, and the logs.
func (s *suite) afterRestart(t *testing.T) {
	t.Helper()
	s.waitMaster(t)
	for _, name := range []string{"admin", "maintainer", "operator", "viewer", "auditor", "maintainer-b", "throwaway"} {
		u := s.user(t, name)
		mustEqual(t, name+"'s auth status after the restart", s.labObj(t, u, "auth", "status").str("user.email"), u.Email)
	}
	maintainer := s.user(t, "maintainer")
	s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	mustEqual(t, "docker stack ls after the restart", s.dockerStacks(t), "alpha\nbeta")
	mustEqual(t, "cluster stacks after the restart", strings.Join(names(s.labObj(t, maintainer, "cluster", "stacks").items(), "name"), " "), "alpha beta")
	mustContain(t, "logs after the restart", s.lab(t, maintainer, "logs", "beta_ticker", "--tail", "1"), "tick ")
}

// composeOK runs docker compose in the environment, which must succeed.
func (s *suite) composeOK(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	out, errOut, code, err := s.compose(ctx, nil, args...)
	if err != nil || code != 0 {
		t.Fatalf("docker compose %s: %v %d %s%s", strings.Join(args, " "), err, code, out, errOut)
	}
}

// kubeState is what e2e-k8s has that a restart must keep (K8S-10): its
// resources, ticker's deployments and its webhooks, as JSON.
func (s *suite) kubeState(t *testing.T) string {
	t.Helper()
	admin := s.user(t, "admin")
	var out []string
	for _, args := range [][]string{{"resource", "list"}, {"deployment", "list", "ticker"}, {"webhook", "list"}} {
		out = append(out, s.lab(t, admin, append(args, "--project", "e2e-k8s", "-o", "json")...))
	}
	return strings.Join(out, "\n")
}

// afterKubeRestart checks e2e-k8s after a restart: its state as before,
// and vm-5's worker connected with k8s.* again.
func (s *suite) afterKubeRestart(t *testing.T, before string) {
	t.Helper()
	admin := s.user(t, "admin")
	waitFor(t, 2*time.Minute, "vm-5's worker serving k8s.* after the restart", func() (bool, string) {
		w := s.activeWorkers(t, admin, "--project", "e2e-k8s")["vm-5"]
		return w != nil && w.str("connected") == "true" && slices.Contains(w.strs("capabilities"), "k8s.apply"),
			fmt.Sprint(w)
	})
	mustEqual(t, "e2e-k8s's resources, deployments and webhooks after the restart", s.kubeState(t), before)
	mustContain(t, "ticker's logs after the restart", s.lab(t, admin, "logs", "deployment/ticker", "--namespace", "shop",
		"--tail", "1", "--project", "e2e-k8s"), "tick ")
}

// areaRestart: the master restarted, and recreated with its volumes, keeps
// everything, a Kubernetes project's too (K8S-10).
func areaRestart(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	s.lab(t, admin, "webhook", "create", "deployment/ticker", "--namespace", "shop", "--project", "e2e-k8s")
	kube := s.kubeState(t)
	s.composeOK(t, "restart", "master")
	s.afterRestart(t)
	s.afterKubeRestart(t, kube)
	// As the smoke test does: the deployment's containers go, its volumes
	// stay. The VMs are servers that the platform manages, not part of it.
	// Its log goes with the container: the secrets area reads it too.
	if err := os.WriteFile(filepath.Join(s.cfg.out, "master-before-recreate.log"), []byte(s.masterLog(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	s.composeOK(t, "down", "--timeout", "45", "master", "caddy")
	s.composeOK(t, "up", "--detach", "--wait", "--wait-timeout", "300", "master", "caddy")
	s.afterRestart(t)
	s.afterKubeRestart(t, kube)
	mustEqual(t, "webhook revoke deployment/ticker", s.lab(t, admin, "webhook", "revoke", "deployment/ticker", "--namespace", "shop",
		"--project", "e2e-k8s"), "Webhook revoked.\n")
	// The refusal: the viewer's role still doesn't deploy.
	s.labRefused(t, s.user(t, "viewer"), "permission_denied", "deploy", "beta")
}

// encodings returns the forms in which a secret could show: raw,
// JSON-escaped and base64.
func encodings(v string) map[string]string {
	j, _ := json.Marshal(v)
	return map[string]string{
		"raw":             v,
		"JSON-escaped":    strings.Trim(string(j), `"`),
		"base64":          base64.StdEncoding.EncodeToString([]byte(v)),
		"base64 (raw)":    base64.RawStdEncoding.EncodeToString([]byte(v)),
		"base64url":       base64.URLEncoding.EncodeToString([]byte(v)),
		"base64url (raw)": base64.RawURLEncoding.EncodeToString([]byte(v)),
	}
}

// maskedBase64 returns what masking leaves of the base64 of before+value,
// in enc, with the value labeled label: the characters that hold bits of
// before, then [masked:<label>] up to the end. A base64 character holds 6
// bits, and the value's start at bit 8*len(before).
func maskedBase64(enc *base64.Encoding, before, value, label string) string {
	return enc.EncodeToString([]byte(before + value))[:(8*len(before)+5)/6] + "[masked:" + label + "]"
}

// secretsInBase64: a secret variable's value in base64 (#249), after 0, 1
// and 2 bytes of a longer encoded string, and URL-safe, shows as
// [masked:B64_SECRET], with nothing of the encoded value left, in a server
// command's output, a playbook run's, and a service's logs.
func secretsInBase64(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	e2e := []string{"--project", "e2e"}
	// 24 bytes, whose base64 has + and / at some offsets.
	value := newSecret(t)[:16] + "~~~???>>"
	s.secret("B64_SECRET's value", value)
	s.run(t, call{user: admin, args: append([]string{"variable", "create", "B64_SECRET", "--secret", "--value-file", "-"}, e2e...),
		stdin: []byte(value + "\n")})
	std, url := base64.StdEncoding, base64.RawURLEncoding
	const label = "B64_SECRET"

	// A server command: printf with no newline, and echo's, whose newline
	// is encoded after the value's characters.
	out := s.lab(t, admin, append(append([]string{"server", "exec", "vm-1"}, e2e...), "--", "sh", "-c",
		`printf %s "${B64_SECRET}" | base64; printf x%s "${B64_SECRET}" | base64; printf xy%s "${B64_SECRET}" | base64; `+
			`printf x%s "${B64_SECRET}" | base64 | tr '+/' '-_' | tr -d =; echo "${B64_SECRET}" | base64`)...)
	want := []string{maskedBase64(std, "", value, label), maskedBase64(std, "x", value, label), maskedBase64(std, "xy", value, label),
		maskedBase64(url, "x", value, label), maskedBase64(std, "", value, label) + std.EncodeToString([]byte("\n"))}
	var lines []string
	for line := range strings.SplitSeq(out, "\n") {
		if l, ok := strings.CutPrefix(line, "vm-1 | "); ok {
			lines = append(lines, l)
		}
	}
	mustEqual(t, "server exec: the value in base64", strings.Join(lines, "\n"), strings.Join(want, "\n"))

	// A playbook run's output.
	s.labObj(t, maintainer, append([]string{"playbook", "create", "e2e-base64", "-f", "/e2e/playbooks/base64.yaml"}, e2e...)...)
	res := s.lab2(t, maintainer, 0, append([]string{"run", "e2e-base64", "--server", "vm-1", "--follow"}, e2e...)...)
	for _, w := range []string{maskedBase64(std, "", value, label), maskedBase64(std, "x", value, label),
		maskedBase64(std, "xy", value, label), maskedBase64(url, "x", value, label)} {
		mustContain(t, "run e2e-base64", res.stdout, `"`+w+`"`)
	}
	mustEqual(t, "playbook delete e2e-base64", s.lab(t, maintainer, append([]string{"playbook", "delete", "e2e-base64"}, e2e...)...),
		"Playbook deleted.\n")

	// A service's logs: the secret in a file, which its command prints.
	s.labObj(t, maintainer, append([]string{"stack", "apply", "-f", stacksDir + "base64/compose.yaml", "--message", "base64 1"}, e2e...)...)
	s.lab2(t, maintainer, 0, append([]string{"deploy", "base64", "--follow"}, e2e...)...)
	want = []string{maskedBase64(std, "", value, label), maskedBase64(std, "x", value, label), maskedBase64(std, "xy", value, label)}
	waitFor(t, 2*time.Minute, "base64_printer's three lines", func() (bool, string) {
		r := s.run(t, call{user: maintainer, args: append([]string{"logs", "base64_printer", "--tail", "20"}, e2e...), poll: true})
		return r.exit == 0 && r.stdout == strings.Join(want, "\n")+"\n", r.stdout + r.stderr
	})
	s.lab2(t, maintainer, 0, append([]string{"stack", "undeploy", "base64", "--confirm", "base64", "--follow"}, e2e...)...)
	mustEqual(t, "stack delete base64", s.lab(t, maintainer, append([]string{"stack", "delete", "base64"}, e2e...)...), "Stack deleted.\n")
	mustEqual(t, "variable delete B64_SECRET", s.lab(t, admin, append([]string{"variable", "delete", "B64_SECRET"}, e2e...)...),
		"Variable deleted.\n")
}

// areaSecrets: no secret in what users see: the recording of every labctl
// call, and the master's log. A secret in base64 is masked first, so that
// the recording has it too.
func areaSecrets(t *testing.T, s *suite) {
	secretsInBase64(t, s)

	// A run whose extra var holds a template (#230), which once failed to
	// template, and showed the lines of the run's extra-vars file, is
	// refused up front now, since a run's parameters are plain text
	// (RUN-12): the refusal shows no part of DB_PASSWORD's value, which the
	// extra var references. The recording, which the checks below read,
	// has its output too.
	maintainer := s.user(t, "maintainer")
	password := s.st.Values["DB_PASSWORD"]
	if len(password) < 8 {
		t.Fatal("DB_PASSWORD's value isn't known: the check would mean nothing")
	}
	s.labObj(t, maintainer, "playbook", "create", "e2e-extra", "-f", "/e2e/playbooks/extra.yaml", "--project", "e2e")
	res := s.labRefused(t, maintainer, "extra_vars_templated", "run", "e2e-extra", "--server", "vm-1", "--project", "e2e",
		"-e", "key={{ undefined_on_purpose }} {{ mylab_vars.DB_PASSWORD }}")
	mustContain(t, "a run whose extra var holds a template", res.stderr, "extra_vars.key")
	for i := 0; i+8 <= len(password); i++ {
		if strings.Contains(res.stdout+res.stderr, password[i:i+8]) {
			t.Fatalf("a run whose extra var fails to template shows characters %d to %d of DB_PASSWORD's value", i+1, i+8)
		}
	}
	mustEqual(t, "playbook delete e2e-extra", s.lab(t, maintainer, "playbook", "delete", "e2e-extra", "--project", "e2e"),
		"Playbook deleted.\n")

	// The Kubernetes path's (K8S-10): the k3s cluster's token, and the
	// ServiceAccount token of vm-5's worker's kubeconfig.
	s.secret("the k3s cluster's token", strings.TrimSpace(s.vm(t, 5, "cat", "/var/lib/rancher/k3s/server/token")))
	kubeconfig := s.vm(t, 5, "cat", "/var/lib/mylab-worker/kubeconfig")
	if m := regexp.MustCompile(`(?m)^\s*token:\s*(\S+)`).FindStringSubmatch(kubeconfig); m != nil {
		s.secret("vm-5's worker's Kubernetes token", m[1])
	} else {
		t.Error("vm-5's worker's kubeconfig has no token")
	}
	if len(s.st.Secrets) < 10 {
		t.Fatalf("only %d secrets recorded: the earlier areas record them", len(s.st.Secrets))
	}
	recording, err := os.ReadFile(filepath.Join(s.cfg.out, "labctl.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The master shows the setup token in its log, which is how its
	// operator gets it: that line alone is allowed.
	before, err := os.ReadFile(filepath.Join(s.cfg.out, "master-before-recreate.log"))
	if err != nil {
		t.Fatalf("the master's log from before area 21 recreated it: %v", err)
	}
	var log []string
	for line := range strings.SplitSeq(string(before)+"\n"+s.masterLog(t), "\n") {
		if !setupTokenRE.MatchString(jsonMsg(line)) {
			log = append(log, line)
		}
	}
	places := map[string]string{"the recording of the labctl calls": string(recording), "the master's log": strings.Join(log, "\n")}
	for label, value := range s.st.Secrets {
		for place, text := range places {
			for form, enc := range encodings(value) {
				if strings.Contains(text, enc) {
					t.Errorf("%s has %s, %s", place, label, form)
				}
			}
		}
	}
	t.Logf("%d secrets looked for in %d bytes of labctl's recording and %d lines of the master's log", len(s.st.Secrets), len(recording), len(log))

	// The refusal: values take variables.read_values, which the viewer's
	// role doesn't hold, a secret's or not.
	s.labRefused(t, s.user(t, "viewer"), "permission_denied", "variable", "get", "DB_PASSWORD", "--include-values")
	s.labRefused(t, s.user(t, "viewer"), "permission_denied", "variable", "get", "E2E_PLAIN", "--include-values")
}

// jsonMsg returns the msg of a JSON log line, or "".
func jsonMsg(line string) string {
	var l struct {
		Msg string `json:"msg"`
	}
	if json.Unmarshal([]byte(line), &l) != nil {
		return ""
	}
	return l.Msg
}

// areaCleanUp: everything goes, and no project is left.
func areaCleanUp(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	operator := s.user(t, "operator")
	throwaway := s.user(t, "throwaway")

	for _, name := range []string{"alpha", "beta"} {
		s.lab2(t, maintainer, 0, "stack", "undeploy", name, "--confirm", name, "--follow")
		mustEqual(t, "stack delete "+name, s.lab(t, maintainer, "stack", "delete", name), "Stack deleted.\n")
	}
	mustEqual(t, "docker stack ls after the clean-up", s.dockerStacks(t), "")
	for name, w := range s.activeWorkers(t, maintainer) {
		mustEqual(t, "worker revoke "+name, s.lab(t, maintainer, "worker", "revoke", w.str("id")), "Worker revoked.\n")
	}
	waitFor(t, time.Minute, "every worker disconnected", func() (bool, string) {
		for _, w := range s.labObj(t, maintainer, "worker", "list").items() {
			if w.str("connected") == "true" {
				return false, w.str("server_name")
			}
		}
		return true, ""
	})
	mustEqual(t, "server delete vm-4", s.lab(t, maintainerB, "server", "delete", "vm-4"), "Server deleted.\n")
	mustEqual(t, "user remove", s.lab(t, admin, "user", "remove", throwaway.Email), "User removed.\n")
	mustEqual(t, "the removed user", s.labObj(t, admin, "user", "get", throwaway.ID).str("status"), "removed")
	res := s.labExit(t, throwaway, 3, "project", "list")
	mustContain(t, "the removed user's labctl", res.stderr, "your session has ended, or was revoked")

	// The refusal: deleting a project takes project.delete, which only its
	// owner holds.
	s.labRefused(t, maintainer, "permission_denied", "project", "delete", "e2e", "--confirm", "e2e")
	s.labRefused(t, admin, "role_in_use", "role", "delete", "e2e-reader")
	// e2e-k8s, the Kubernetes project, needs its namespaces deleted first
	// (K8S-04), each with what's in it.
	s.labRefused(t, admin, "project_has_namespaces", "project", "delete", "e2e-k8s", "--confirm", "e2e-k8s")
	// Every resource undeployed, with its volumes, and deleted; then every
	// namespace, which the cluster deletes too (K8S-10).
	k8s := []string{"--project", "e2e-k8s"}
	for _, r := range s.labObj(t, admin, append([]string{"resource", "list"}, k8s...)...).items() {
		name := r.str("name")
		s.lab2(t, admin, 0, append([]string{"resource", "undeploy", name, "--confirm", name, "--delete-volumes", "--follow"}, k8s...)...)
		mustEqual(t, "resource delete "+name, s.lab(t, admin, append([]string{"resource", "delete", name}, k8s...)...),
			"Resource deleted.\n")
	}
	for _, n := range s.labObj(t, admin, append([]string{"namespace", "list"}, k8s...)...).items() {
		name := n.str("name")
		mustEqual(t, "namespace delete "+name, s.lab(t, admin, append([]string{"namespace", "delete", name, "--confirm", name}, k8s...)...),
			"Namespace deleted.\n")
		if _, errOut, code := s.shCode(t, "vm-5", "k3s", "kubectl", "get", "namespace", name); code == 0 || !strings.Contains(errOut, "NotFound") {
			waitFor(t, 2*time.Minute, "the namespace "+name+" gone from the cluster", func() (bool, string) {
				_, errOut, code := s.shCode(t, "vm-5", "k3s", "kubectl", "get", "namespace", name)
				return code != 0 && strings.Contains(errOut, "NotFound"), errOut
			})
		}
	}
	for _, name := range []string{"e2e", "e2e-b", "e2e-k8s"} {
		mustEqual(t, "project delete "+name, s.lab(t, admin, "project", "delete", name, "--confirm", name), "Project deleted.\n")
	}
	mustEqual(t, "project delete e2e-operator", s.lab(t, operator, "project", "delete", "e2e-operator", "--confirm", "e2e-operator"), "Project deleted.\n")
	mustEqual(t, "role delete e2e-reader", s.lab(t, admin, "role", "delete", "e2e-reader"), "Role deleted.\n")
	mustEqual(t, "platform-variable delete", s.lab(t, admin, "platform-variable", "delete", "APP_GREETING"), "Platform variable deleted.\n")
	mustEqual(t, "project list after the clean-up", len(s.labObj(t, admin, "project", "list").items()), 0)
}
