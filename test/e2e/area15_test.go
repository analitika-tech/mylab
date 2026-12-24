//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const stacksDir = "/e2e/stacks/"

// waitLogs waits until a service's recent logs have a line that contains
// what's wanted.
func (s *suite) waitLogs(t *testing.T, u *user, service, want string) {
	t.Helper()
	waitFor(t, 2*time.Minute, service+"'s logs show "+want, func() (bool, string) {
		r := s.run(t, call{user: u, args: []string{"logs", service, "--tail", "20"}, poll: true})
		return r.exit == 0 && strings.Contains(r.stdout, want), r.stdout + r.stderr
	})
}

// waitNoStackDeploy waits until no docker stack deploy runs on vm-1, the
// manager, where the workers run deploys: a cancelled deploy's worker holds
// the stack until its process is gone.
func (s *suite) waitNoStackDeploy(t *testing.T) {
	t.Helper()
	waitFor(t, time.Minute, "no docker stack deploy running on vm-1", func() (bool, string) {
		out, _, code := s.shCode(t, "vm-1", "pgrep", "-af", "docker stack deploy")
		return code == 1, out
	})
}

// stackOnVM1 lists the stacks that docker stack ls shows on vm-1.
func (s *suite) dockerStacks(t *testing.T) string {
	t.Helper()
	return sortedLines(s.vm(t, 1, "docker", "stack", "ls", "--format", "{{.Name}}"))
}

// areaStacks: stacks, their revisions and deployments, on the real Swarm:
// E2E-01's deployment checks, through labctl.
func areaStacks(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	greeting := "hello from the platform"

	// A file that isn't valid.
	res := s.labExit(t, maintainer, 1, "stack", "validate", "-f", stacksDir+"invalid/compose.yaml")
	mustEqual(t, "stack validate of an invalid file", res.stderr, invalidStack)
	mustEqual(t, "stack validate of a valid file", s.lab(t, maintainer, "stack", "validate", "-f", stacksDir+"alpha/compose.yaml"),
		stacksDir+"alpha/compose.yaml is valid.\n")

	// One path: the maintainer defines three stacks, and the operator
	// deploys them.
	s.run(t, call{user: maintainer, args: []string{"variable", "create", "VM_2_SERVER_ID", "--value-file", "-", "--description", "Where beta's pinned runs"},
		stdin: []byte(s.id(t, "server", "vm-2") + "\n")})
	for _, st := range []struct{ name, description string }{
		{"alpha", "The suite's first stack"}, {"beta", "Secrets, placement and logs"}, {"solo", "One service"},
	} {
		o := s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+st.name+"/compose.yaml", "--description", st.description,
			"--message", st.name+" 1")
		s.setID("stack", st.name, o.str("id"))
	}
	for _, name := range []string{"alpha", "beta", "solo"} {
		res := s.lab2(t, operator, 0, "deploy", name, "--follow")
		mustContain(t, "deploy "+name, res.stdout, fmt.Sprintf("[mylab] deploying revision 1 of the stack %s", name))
	}
	mustEqual(t, "docker stack ls on vm-1", s.dockerStacks(t), "alpha\nbeta\nsolo")
	mustEqual(t, "cluster stacks", strings.Join(names(s.labObj(t, operator, "cluster", "stacks").items(), "name"), " "), "alpha beta solo")

	// The default command: solo's app answers on 8081, through the routing
	// mesh, from vm-2.
	waitFor(t, 2*time.Minute, "solo's app answering on vm-2:8081", func() (bool, string) {
		out, errOut, code := s.shCode(t, "vm-2", "curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8081/")
		return code == 0 && strings.Contains(out, "Hostname:"), out + errOut
	})

	// The overridden command prints its config, which interpolates the
	// platform's variable.
	s.waitLogs(t, operator, "alpha_printer", "alpha 1: "+greeting)

	// Configs: a new revision's config is a new object. The older one stays
	// while the service's previous spec uses it, which a rollback goes back
	// to (DEP-08), and the next deploy removes it, below.
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"alpha-v2/compose.yaml", "--stack", "alpha", "--message", "alpha 2")
	res = s.lab2(t, operator, 0, "deploy", "alpha", "--follow")
	mustContain(t, "alpha 2's deployment", res.stdout, "Kept the config alpha_greeting_",
		"of an older revision: the previous spec of the service alpha_printer uses it")
	s.waitLogs(t, operator, "alpha_printer", "alpha 2: "+greeting)
	s.stackConfigs(t, "alpha", "alpha 1: "+greeting+"\n", "alpha 2: "+greeting+"\n")

	// Restore: revision 1 again, as revision 3, deployed.
	res = s.lab2(t, maintainer, 0, "revision", "restore", "alpha", "1", "--deploy", "--follow", "--description", "Back to alpha 1")
	mustContain(t, "the restore's deployment", res.stdout, "[mylab] deploying revision 3 of the stack alpha")
	revs := s.labObj(t, maintainer, "revision", "list", "alpha").items()
	mustEqual(t, "revision list alpha", len(revs), 3)
	r3 := s.labObj(t, maintainer, "revision", "get", "alpha", "3")
	mustEqual(t, "revision 3's origin", r3.str("restored_from"), "1")
	mustEqual(t, "revision 3's content", r3.str("content"), s.labObj(t, maintainer, "revision", "get", "alpha", "1").str("content"))
	s.waitLogs(t, operator, "alpha_printer", "alpha 1: "+greeting)
	s.stackConfigs(t, "alpha", "alpha 1: "+greeting+"\n", "alpha 2: "+greeting+"\n")
	// Deployed again, revision 3 is the previous spec too, and alpha 2's
	// config goes.
	res = s.lab2(t, operator, 0, "deploy", "alpha", "--follow")
	mustContain(t, "alpha's deployment again", res.stdout, "Removed the config alpha_greeting_")
	s.onlyConfig(t, "alpha", "alpha 1: "+greeting+"\n")

	// Descriptions, as each revision was saved with it.
	for _, want := range []struct{ number, description string }{{"1", "alpha 1"}, {"2", "alpha 2"}, {"3", "Back to alpha 1"}} {
		mustEqual(t, "revision "+want.number+"'s description", find(revs, "number", want.number).str("description"), want.description)
	}

	// apply --deploy saves the revision and its deployment together, or
	// neither (#244): a timeout out of the master's range is refused before
	// anything is sent, and a deploy that the master refuses, here for a
	// variable that neither the project nor the platform has, saves no
	// revision. (A deploy while another one runs replaces it, for the
	// maintainer, who may cancel it: area 18 has the 409 of one who may not.)
	res = s.labExit(t, maintainer, 3, "stack", "apply", "-f", stacksDir+"alpha-v2/compose.yaml", "--stack", "alpha", "--deploy",
		"--timeout", "45s")
	mustContain(t, "stack apply --deploy --timeout 45s", res.stderr, "--timeout must be from 60s to 1h")
	s.run(t, call{user: maintainer, args: []string{"stack", "apply", "-f", "-", "--stack", "alpha", "--deploy", "--timeout", "90s"},
		stdin: []byte(unsetVariableStack), want: 3, code: "variables_missing"})
	mustEqual(t, "alpha's revisions after the refused applies", len(s.labObj(t, maintainer, "revision", "list", "alpha").items()), len(revs))

	// Secrets, by their hash: the value arrived, and shows nowhere.
	sum := sha256.Sum256([]byte(s.st.Values["DB_PASSWORD"]))
	s.waitLogs(t, operator, "beta_vault", hex.EncodeToString(sum[:])+"  /run/secrets/db_password")

	// Placement, by vm-2's server label.
	mustEqual(t, "beta_pinned's node", strings.TrimSpace(s.vm(t, 1, "docker", "service", "ps", "beta_pinned",
		"--filter", "desired-state=running", "--format", "{{.Node}}")), "vm-2")

	// A deploy while one runs replaces it, and a cancel: gamma turns
	// healthy only after 120 s (DEP-10).
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"gamma/compose.yaml", "--message", "gamma 1")
	runningGamma := func() string {
		t.Helper()
		var id string
		waitFor(t, time.Minute, "gamma's running deployment", func() (bool, string) {
			running := s.labObj(t, operator, "deployment", "list", "gamma", "--status", "running").items()
			if len(running) != 1 {
				return false, fmt.Sprint(running)
			}
			id = running[0].str("id")
			return true, ""
		})
		return id
	}
	b := s.start(t, call{user: operator, args: []string{"deploy", "gamma", "--follow"}, want: 2}, false)
	b.waitLine(t, time.Minute, regexp.MustCompile(`^\[mylab\] deploying revision 1 of the stack gamma`))
	replaced := runningGamma()
	b2 := s.start(t, call{user: operator, args: []string{"deploy", "gamma", "--follow"}, want: 2}, false)
	b2.waitLine(t, 2*time.Minute, regexp.MustCompile(`^\[mylab\] replaces the deployment `+replaced+`, which it cancelled$`))
	res = b.wait(t, time.Minute)
	mustContain(t, "the replaced deployment's output so far", res.stdout, "[mylab] deploying revision 1 of the stack gamma")
	mustEqual(t, "the replaced deployment", s.labObj(t, operator, "deployment", "get", replaced).str("status"), "cancelled")
	gamma := runningGamma()
	s.labObj(t, operator, "deployment", "cancel", gamma)
	res = b2.wait(t, time.Minute)
	mustContain(t, "the cancelled deployment's output so far", res.stdout, "[mylab] deploying revision 1 of the stack gamma")
	mustEqual(t, "the cancelled deployment", s.labObj(t, operator, "deployment", "get", gamma).str("status"), "cancelled")
	mustContain(t, "deployment output of the cancelled one", s.lab(t, operator, "deployment", "output", gamma),
		"[mylab] replaces the deployment "+replaced)
	s.labRefused(t, operator, "deployment_finished", "deployment", "cancel", gamma)
	s.waitNoStackDeploy(t)

	// A service that exits at every start fails its deploy once 3 of its
	// tasks failed, each a line of the output (DEP-10).
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"crashing/compose.yaml", "--message", "crashing 1")
	res = s.lab2(t, operator, 1, "deploy", "crashing", "--follow")
	mustContain(t, "the crashing deploy's output", res.stdout, "crashing_app.1: failed: task: non-zero exit (1)")
	crashLines := strings.Split(strings.TrimRight(res.stdout, "\n"), "\n")
	if last := crashLines[len(crashLines)-1]; !strings.HasPrefix(last, "[mylab] failed: rollout_failed: the tasks of the "+
		"service crashing_app keep failing: 3 of crashing_app.1 failed in a row since the deploy began, the last with: "+
		"task: non-zero exit (1)") {
		t.Fatalf("the crashing deploy's output ends with %q", last)
	}

	// A missing external network fails the deploy.
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"broken/compose.yaml", "--message", "broken 1")
	res = s.lab2(t, operator, 1, "deploy", "broken", "--follow")
	lines := strings.Split(strings.TrimRight(res.stdout, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "[mylab] failed: deploy_failed") {
		t.Fatalf("the failed deploy's output ends with %q", last)
	}

	// Stacks, revisions and deployments.
	list := s.labObj(t, operator, "stack", "list").items()
	mustEqual(t, "stack list", strings.Join(names(list, "name"), " "), "alpha beta broken crashing gamma solo")
	got := s.labObj(t, operator, "stack", "get", "alpha")
	mustEqual(t, "stack get: the latest revision", got.str("latest_revision.number"), "3")
	got = s.labObj(t, maintainer, "stack", "update", "beta", "--description", "Secrets, placement and logs, on three nodes")
	mustEqual(t, "stack update", got.str("description"), "Secrets, placement and logs, on three nodes")
	services := s.labObj(t, operator, "stack", "services", "beta").items()
	mustEqual(t, "stack services beta", strings.Join(names(services, "name"), " "), "beta_pinned beta_ticker beta_vault")
	deps := s.labObj(t, operator, "deployment", "list", "alpha").items()
	mustEqual(t, "deployment list alpha", len(deps), 4)
	d := s.labObj(t, operator, "deployment", "get", deps[0].str("id"))
	mustEqual(t, "deployment get: the newest", d.str("revision_number"), "3")
	mustEqual(t, "its trigger", d.str("trigger"), "cli")

	// The refusals: the viewer may not deploy, nor the operator undeploy.
	s.labRefused(t, viewer, "permission_denied", "deploy", "alpha")
	s.labRefused(t, operator, "permission_denied", "stack", "undeploy", "solo", "--confirm", "solo")

	// Undeploy, with its confirmation, and the definition stays until it's
	// deleted.
	s.labRefused(t, maintainer, "confirmation_mismatch", "stack", "undeploy", "solo", "--confirm", "alpha")
	s.lab2(t, maintainer, 0, "stack", "undeploy", "solo", "--confirm", "solo", "--follow")
	mustEqual(t, "docker stack ls after solo's undeploy", s.dockerStacks(t), "alpha\nbeta\ncrashing\ngamma")
	mustEqual(t, "solo's definition", s.labObj(t, maintainer, "stack", "get", "solo").str("name"), "solo")
	for _, name := range []string{"gamma", "broken", "crashing"} {
		s.lab2(t, maintainer, 0, "stack", "undeploy", name, "--confirm", name, "--follow")
	}
	mustEqual(t, "docker stack ls after the undeploys", s.dockerStacks(t), "alpha\nbeta")

	// Every attempt is recorded, with its final status, its output, and
	// the variables that its revision references.
	want := map[string]struct{ statuses, variables string }{
		"alpha":    {"succeeded succeeded succeeded succeeded", `["APP_GREETING"]`},
		"beta":     {"succeeded", `["DB_PASSWORD","VM_2_SERVER_ID"]`},
		"solo":     {"succeeded succeeded", `[]`},
		"gamma":    {"cancelled cancelled succeeded", `[]`},
		"broken":   {"failed succeeded", `[]`},
		"crashing": {"failed succeeded", `[]`},
	}
	for name, w := range want {
		var statuses []string
		for _, dep := range s.labObj(t, operator, "deployment", "list", name).items() {
			full := s.labObj(t, operator, "deployment", "get", dep.str("id"))
			statuses = append(statuses, full.str("status"))
			if strings.TrimSpace(s.lab(t, operator, "deployment", "output", dep.str("id"))) == "" {
				t.Fatalf("%s's deployment %s has no output", name, dep.str("id"))
			}
			vars := nameList(full, "variables_used")
			if full.str("action") == "deploy" && vars != w.variables {
				t.Fatalf("%s's deployment %s used the variables %s, want %s", name, dep.str("id"), vars, w.variables)
			}
		}
		mustEqual(t, name+"'s deployments, oldest last", strings.Join(statuses, " "), reverseWords(w.statuses))
	}

	for _, name := range []string{"solo", "gamma", "broken", "crashing"} {
		mustEqual(t, "stack delete "+name, s.lab(t, maintainer, "stack", "delete", name), "Stack deleted.\n")
	}
	s.labRefused(t, maintainer, "stack_not_found", "stack", "get", s.id(t, "stack", "solo"))

	s.globalUpdates(t, maintainer, operator)
	s.previews(t, maintainer, operator, viewer)
	s.safeUpdates(t, maintainer, operator)
}

// safeUpdates: the preview warns of each replicated service with more than
// one replica that a bad version would hurt, by its name: one that updates
// stop-first, whose failed update doesn't roll back, or that has no
// healthcheck, in the file or in its image, which the worker reads from
// the suite's registry; and of nothing for one that's protected (DEP-13).
func (s *suite) safeUpdates(t *testing.T, maintainer, operator *user) {
	t.Helper()
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"unsafe/compose.yaml", "--message", "unsafe 1")
	ours := func(p obj) string {
		var out []string
		for _, w := range p.strs("warnings") {
			if strings.Contains(w, "unsafe_app") {
				out = append(out, w)
			}
		}
		return strings.Join(out, "\n")
	}
	p := s.run(t, call{user: operator, args: []string{"stack", "diff", "unsafe", "-o", "json"}, want: 2}).obj(t)
	mustEqual(t, "unsafe's warnings", ours(p), strings.Join([]string{
		"the service unsafe_app updates stop-first: a failed update takes one of its 2 replicas away. Set update_config's " +
			"order: start-first, which starts each new task before its old one stops",
		"the service unsafe_app pauses a failed update, which leaves the replicas that it updated on the failed version " +
			"(failure_action: pause). Set update_config's failure_action: rollback, with a monitor long enough for a bad " +
			"version to fail, such as 30s, to go back to the version that runs",
		"the service unsafe_app has no healthcheck, in the file or in its image: Swarm counts a task that starts as " +
			"running, even when its app fails, so a bad version's update doesn't fail. Add a healthcheck",
	}, "\n"))
	res := s.lab2(t, operator, 2, "stack", "diff", "unsafe")
	mustContain(t, "stack diff unsafe", res.stdout, "warning: the service unsafe_app has no healthcheck")

	p = s.run(t, call{user: operator, args: []string{"stack", "diff", "unsafe", "-f", stacksDir + "safe/compose.yaml", "-o", "json"},
		want: 2}).obj(t)
	mustEqual(t, "the safe file's warnings", ours(p), "")
	mustEqual(t, "stack delete unsafe", s.lab(t, maintainer, "stack", "delete", "unsafe"), "Stack deleted.\n")
}

// globalUpdates: a global service on the three nodes, whose update rolls
// one node every 10 s, longer than the monitor period after which docker
// stack deploy --detach=false reports a global service converged, after
// its first node: the deploy ends only once all three run the new task,
// and fails when the update pauses (DEP-08).
func (s *suite) globalUpdates(t *testing.T, maintainer, operator *user) {
	t.Helper()
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"delta/compose.yaml", "--message", "delta 1")
	s.lab2(t, operator, 0, "deploy", "delta", "--follow")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"delta-v2/compose.yaml", "--stack", "delta", "--message", "delta 2")
	res := s.lab2(t, operator, 0, "deploy", "delta", "--follow")
	converged, completed := strings.Index(res.stdout, "converged"), strings.Index(res.stdout, "delta_web: completed\n")
	if !strings.Contains(res.stdout, "delta_web: updating\n") || converged < 0 || completed < converged {
		t.Fatalf("delta 2's deployment doesn't wait for the update after the CLI's convergence:\n%s", res.stdout)
	}
	mustEqual(t, "delta_web's update when the deploy ended", s.updateState(t, "delta_web"), "completed")
	mustEqual(t, "delta_web's running tasks when the deploy ended", s.runningTasks(t, "delta_web"),
		"REV=2 running\nREV=2 running\nREV=2 running")

	// The third revision's task fails when it starts later than
	// DELTA_FAIL_AFTER, which is 8 s from now: the first node's starts
	// sooner, and runs, and the second's starts at least the update's 10 s
	// delay later, whichever node Swarm takes first. The update pauses on
	// the second node, after the CLI has reported its convergence.
	now, err := strconv.ParseInt(strings.TrimSpace(s.vm(t, 1, "date", "+%s")), 10, 64)
	if err != nil {
		t.Fatalf("vm-1's time: %v", err)
	}
	s.run(t, call{user: maintainer, args: []string{"variable", "create", "DELTA_FAIL_AFTER", "--value-file", "-"},
		stdin: []byte(strconv.FormatInt(now+8, 10) + "\n")})
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"delta-paused/compose.yaml", "--stack", "delta", "--message", "delta 3")
	res = s.lab2(t, operator, 1, "deploy", "delta", "--follow")
	lines := strings.Split(strings.TrimRight(res.stdout, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "[mylab] failed: docker_error: ") ||
		!strings.Contains(last, "the update of the service delta_web didn't complete: paused: ") {
		t.Fatalf("the paused update's deployment ends with %q", last)
	}
	mustContain(t, "the paused update's deployment", res.stdout, "converged", "delta_web: updating\n", "delta_web: paused: ")
	mustEqual(t, "delta_web's update", s.updateState(t, "delta_web"), "paused")
	// The third node wasn't updated: it still runs revision 2.
	mustContain(t, "delta_web's tasks after the pause", s.runningTasks(t, "delta_web"), "REV=2 running")

	s.lab2(t, maintainer, 0, "stack", "undeploy", "delta", "--confirm", "delta", "--follow")
	mustEqual(t, "stack delete delta", s.lab(t, maintainer, "stack", "delete", "delta"), "Stack deleted.\n")
	s.lab(t, maintainer, "variable", "delete", "DELTA_FAIL_AFTER")
}

// updateState returns the state of the service's latest update, as vm-1
// shows it.
func (s *suite) updateState(t *testing.T, service string) string {
	t.Helper()
	return strings.TrimSpace(s.vm(t, 1, "docker", "service", "inspect", "--format", "{{.UpdateStatus.State}}", service))
}

// runningTasks returns, of the service's tasks that are to run, the REV of
// each one's environment and its state, sorted, a line each.
func (s *suite) runningTasks(t *testing.T, service string) string {
	t.Helper()
	ids := strings.Fields(s.vm(t, 1, "docker", "service", "ps", "--quiet", "--filter", "desired-state=running", service))
	var lines []string
	for _, id := range ids {
		lines = append(lines, strings.TrimSpace(s.vm(t, 1, "docker", "inspect", "--format",
			`{{range .Spec.ContainerSpec.Env}}{{if eq (index (split . "=") 0) "REV"}}{{.}}{{end}}{{end}} {{.Status.State}}`, id)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// stackConfigs checks that the stack has exactly the configs with the
// contents on vm-1.
func (s *suite) stackConfigs(t *testing.T, stack string, contents ...string) {
	t.Helper()
	ids := strings.Fields(s.vm(t, 1, "docker", "config", "ls", "--quiet", "--filter", "label=com.docker.stack.namespace="+stack))
	var got []string
	for _, id := range ids {
		data := strings.TrimSpace(s.vm(t, 1, "docker", "config", "inspect", "--format", "{{json .Spec.Data}}", id))
		b, err := base64.StdEncoding.DecodeString(strings.Trim(data, `"`))
		if err != nil {
			t.Fatalf("%s's config: %v", stack, err)
		}
		got = append(got, string(b))
	}
	slices.Sort(got)
	mustEqual(t, stack+"'s configs", strings.Join(got, "|"), strings.Join(contents, "|"))
}

// reverseWords returns the words of s, newest first, as the lists are.
func reverseWords(s string) string {
	w := strings.Fields(s)
	for i, j := 0, len(w)-1; i < j; i, j = i+1, j-1 {
		w[i], w[j] = w[j], w[i]
	}
	return strings.Join(w, " ")
}

// onlyConfig checks that the stack has one config on vm-1, with the content:
// a successful deploy removes those of older revisions (DEP-04).
func (s *suite) onlyConfig(t *testing.T, stack, content string) {
	t.Helper()
	ids := strings.Fields(s.vm(t, 1, "docker", "config", "ls", "--quiet", "--filter", "label=com.docker.stack.namespace="+stack))
	if len(ids) != 1 {
		t.Fatalf("%s has %d configs on vm-1, want 1: older revisions' must go", stack, len(ids))
	}
	data := strings.TrimSpace(s.vm(t, 1, "docker", "config", "inspect", "--format", "{{json .Spec.Data}}", ids[0]))
	b, err := base64.StdEncoding.DecodeString(strings.Trim(data, `"`))
	if err != nil {
		t.Fatalf("%s's config: %v", stack, err)
	}
	mustEqual(t, stack+"'s config", string(b), content)
}

// unsetVariableStack is a Compose file that requires a variable that neither
// e2e nor the platform has: it would save, with a warning, and its deploy is
// refused with variables_missing.
const unsetVariableStack = "services:\n  printer:\n    image: registry:5000/busybox:1.38.0\n" +
	"    command: [\"sh\", \"-c\", \"echo ${E2E_UNSET}; sleep 3600\"]\n"

// invalidStack is what stack validate says of testdata/stacks/invalid.
const invalidStack = "/e2e/stacks/invalid/compose.yaml:4:5: services.web.build: the servers build nothing: build and push the image, then set image\n"

// previews: labctl stack diff and stack apply --dry-run, which preview a
// deploy, and change nothing in the cluster (DEP-09). epsilon pins two of
// its images by the digests that alpha runs, which the suite's registry
// has for the VMs' architecture, through variables; its third runs the tag
// busybox:moving, which the step pushes as an index, as Docker Hub's
// images are, and then moves.
func (s *suite) previews(t *testing.T, maintainer, operator, viewer *user) {
	t.Helper()
	digest := func(service string) string {
		t.Helper()
		for _, svc := range s.labObj(t, operator, "stack", "services", "alpha").items() {
			if svc.str("name") == service && svc.str("image_digest") != "" {
				return svc.str("image_digest")
			}
		}
		t.Fatalf("alpha has no %s pinned by a digest", service)
		return ""
	}
	for name, service := range map[string]string{"EPSILON_WHOAMI": "alpha_web", "EPSILON_BUSYBOX": "alpha_printer"} {
		s.run(t, call{user: maintainer, args: []string{"variable", "create", name, "--value-file", "-"}, stdin: []byte(digest(service) + "\n")})
	}
	s.pushIndex(t, "registry:5000/busybox:1.38.0", "registry:5000/busybox:moving")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"epsilon/compose.yaml", "--message", "epsilon 1")
	s.lab2(t, operator, 0, "deploy", "epsilon", "--follow")
	// The deploy placed mover on its index's platforms, as docker stack
	// deploy does with an image's (#242).
	platforms := strings.TrimSpace(s.vm(t, 1, "docker", "service", "inspect", "epsilon_mover", "--format",
		"{{json .Spec.TaskTemplate.Placement.Platforms}}"))
	if !strings.Contains(platforms, `"OS":"linux"`) {
		t.Fatalf("epsilon_mover isn't placed on its image's platforms: %s", platforms)
	}
	revisions := len(s.labObj(t, maintainer, "revision", "list", "epsilon").items())
	since := strings.TrimSpace(s.vm(t, 1, "date", "+%s"))

	// An unchanged file with pinned digests shows no changes.
	res := s.lab2(t, operator, 0, "stack", "diff", "epsilon")
	mustContain(t, "stack diff of the unchanged stack", res.stdout, "epsilon_extra: unchanged, restart no\n",
		"epsilon_mover: unchanged, restart no\n", "epsilon_web: unchanged, restart no\n", "A deploy would change nothing.\n")
	// The preview places mover on its image's platforms too: no placement
	// change that the deploy wouldn't make (#242).
	for _, svc := range toObjs(s.labObj(t, operator, "stack", "diff", "epsilon").get("services")) {
		for _, c := range toObjs(svc.get("changes")) {
			if c.str("field") == "placement" {
				t.Fatalf("%s's preview changes its placement: %v", svc.str("name"), c)
			}
		}
	}

	// A moved tag shows the digest that runs, and the one that the deploy
	// would pin.
	moved := s.pushAs(t, "registry:5000/whoami:v1.12.0", "registry:5000/busybox:moving")
	p := s.run(t, call{user: operator, args: []string{"stack", "diff", "epsilon", "-o", "json"}, want: 2}).obj(t)
	mover := find(toObjs(p.get("services")), "name", "epsilon_mover")
	if mover == nil {
		t.Fatalf("the preview has no epsilon_mover: %v", p)
	}
	mustEqual(t, "epsilon_mover's action", mover.str("action"), "update")
	mustEqual(t, "epsilon_mover's restart", mover.str("restart"), "yes")
	mustEqual(t, "epsilon_mover's tag moved", mover.str("image.tag_moved"), "true")
	mustEqual(t, "epsilon_mover's new digest", mover.str("image.digest"), moved)
	if old := mover.str("image.running_digest"); old == "" || old == moved {
		t.Fatalf("epsilon_mover's running digest is %q", old)
	}

	// A service that the file no longer has is removed.
	res = s.lab2(t, operator, 2, "stack", "diff", "epsilon", "-f", stacksDir+"epsilon-less/compose.yaml")
	mustContain(t, "stack diff without extra", res.stdout, "epsilon_extra: remove, restart no\n")

	// A placement constraint that web's node doesn't satisfy restarts it.
	res = s.lab2(t, operator, 2, "stack", "diff", "epsilon", "-f", stacksDir+"epsilon-placed/compose.yaml")
	mustContain(t, "stack diff with a constraint", res.stdout, "epsilon_web: update, restart yes",
		"  placement\n    + constraint node.labels.preview==yes\n")

	// stack apply --dry-run previews the file, and saves nothing.
	res = s.lab2(t, maintainer, 2, "stack", "apply", "-f", stacksDir+"epsilon-less/compose.yaml", "--stack", "epsilon", "--dry-run")
	mustContain(t, "stack apply --dry-run", res.stdout, "epsilon_extra: remove, restart no\n")
	mustContain(t, "stack apply --dry-run's note", res.stderr, "Nothing was saved.")
	mustEqual(t, "epsilon's revisions after the dry run", len(s.labObj(t, maintainer, "revision", "list", "epsilon").items()), revisions)

	// Nothing in the cluster changed meanwhile: no service, network,
	// config, secret or container of vm-1's had an event.
	until := strings.TrimSpace(s.vm(t, 1, "date", "+%s"))
	events := s.vm(t, 1, "docker", "events", "--since", since, "--until", until, "--filter", "type=service",
		"--filter", "type=network", "--filter", "type=config", "--filter", "type=secret", "--filter", "type=container",
		"--format", "{{.Type}} {{.Action}} {{.Actor.Attributes.name}}")
	mustEqual(t, "docker events on vm-1 during the previews", strings.TrimSpace(events), "")

	// No secret value is in the preview: epsilon's web has DB_PASSWORD.
	full := s.run(t, call{user: operator, args: []string{"stack", "diff", "epsilon", "-f", stacksDir + "epsilon-placed/compose.yaml",
		"-o", "json"}, want: 2}).stdout
	password := s.st.Values["DB_PASSWORD"]
	if password == "" {
		t.Fatal("DB_PASSWORD's value isn't known: the check would mean nothing")
	}
	for label, v := range encodings(password) {
		if strings.Contains(full, v) {
			t.Fatalf("the preview has DB_PASSWORD's value, %s", label)
		}
	}

	// The refusal: the viewer may not preview a deploy, as they may not
	// deploy.
	s.labRefused(t, viewer, "permission_denied", "stack", "diff", "epsilon")

	s.lab2(t, maintainer, 0, "stack", "undeploy", "epsilon", "--confirm", "epsilon", "--follow")
	mustEqual(t, "stack delete epsilon", s.lab(t, maintainer, "stack", "delete", "epsilon"), "Stack deleted.\n")
	for _, name := range []string{"EPSILON_WHOAMI", "EPSILON_BUSYBOX"} {
		s.lab(t, maintainer, "variable", "delete", name)
	}
}

// registryLogin logs vm-1's docker in to the suite's registry, with its
// credentials, until logout is called.
func (s *suite) registryLogin(t *testing.T) (logout func()) {
	t.Helper()
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-1", password, "sh", "-c", "docker login registry:5000 --username lab --password-stdin >/dev/null 2>&1")
	return func() { s.vm(t, 1, "docker", "logout", "registry:5000") }
}

// pushIndex pushes an index of the image from, which the suite's registry
// has, as the image to, from vm-1, and returns the index's digest. The
// suite's registry has the VMs' platform's image alone, as vm-1 pulled it,
// and Docker Hub's images are indexes of their platforms' (#242).
func (s *suite) pushIndex(t *testing.T, from, to string) string {
	t.Helper()
	defer s.registryLogin(t)()
	s.vm(t, 1, "docker", "manifest", "create", "--insecure", "--amend", to, from)
	out := s.vm(t, 1, "docker", "manifest", "push", "--insecure", "--purge", to)
	d := regexp.MustCompile(`sha256:[0-9a-f]{64}`).FindString(out)
	if d == "" {
		t.Fatalf("docker manifest push printed no digest: %s", out)
	}
	return d
}

// pushAs pushes the image from as the image to, on vm-1, with the suite's
// registry's credentials, and returns the pushed digest.
func (s *suite) pushAs(t *testing.T, from, to string) string {
	t.Helper()
	defer s.registryLogin(t)()
	s.vm(t, 1, "docker", "pull", "--quiet", from)
	s.vm(t, 1, "docker", "tag", from, to)
	out := s.vm(t, 1, "docker", "push", to)
	m := regexp.MustCompile(`digest: (sha256:[0-9a-f]{64})`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("docker push printed no digest: %s", out)
	}
	return m[1]
}
