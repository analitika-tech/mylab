//go:build e2e

package e2e

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// areaVariables: the projects' variables, secret or not, and the
// platform's.
func areaVariables(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	viewer := s.user(t, "viewer")

	v := s.run(t, call{user: maintainer, args: []string{"variable", "create", "E2E_PLAIN", "--value-file", "-", "--description", "A plain variable", "-o", "json"},
		stdin: []byte("plain value\n")}).obj(t)
	mustEqual(t, "variable create: the version", v.str("version"), "1")
	password := newSecret(t)
	s.secret("DB_PASSWORD's value", password)
	s.st.Values["DB_PASSWORD"] = password
	for _, u := range []*user{maintainer, maintainerB} {
		v = s.run(t, call{user: u, args: []string{"variable", "create", "DB_PASSWORD", "--secret", "--value-file", "-", "-o", "json"},
			stdin: []byte(password + "\n")}).obj(t)
		mustEqual(t, "variable create --secret", v.str("secret"), "true")
	}

	// A secret's value never shows; a plain one's does, with its
	// permission.
	v = s.labObj(t, maintainer, "variable", "get", "DB_PASSWORD", "--include-values")
	if v.get("value") != nil {
		t.Fatalf("variable get shows the secret's value: %v", v)
	}
	mustContain(t, "variable get's table", s.lab(t, maintainer, "variable", "get", "DB_PASSWORD"), "DB_PASSWORD")
	mustEqual(t, "a plain variable's value", s.labObj(t, maintainer, "variable", "get", "E2E_PLAIN", "--include-values").str("value"), "plain value")
	v = s.run(t, call{user: maintainer, args: []string{"variable", "update", "E2E_PLAIN", "--value-file", "-", "-o", "json"},
		stdin: []byte("plain value 2\n")}).obj(t)
	mustEqual(t, "variable update: the version", v.str("version"), "2")
	mustEqual(t, "the updated value", s.labObj(t, maintainer, "variable", "get", "E2E_PLAIN", "--include-values").str("value"), "plain value 2")

	s.run(t, call{user: maintainer, args: []string{"variable", "create", "E2E_TEMP", "--value-file", "-"}, stdin: []byte("temporary\n")})
	list := s.labObj(t, maintainer, "variable", "list").items()
	mustEqual(t, "variable list", strings.Join(names(list, "name"), " "), "DB_PASSWORD E2E_PLAIN E2E_TEMP")
	mustEqual(t, "variable delete", s.lab(t, maintainer, "variable", "delete", "E2E_TEMP"), "Variable deleted.\n")
	s.labRefused(t, maintainer, "variable_not_found", "variable", "get", "E2E_TEMP")

	// The platform's variables, as the admin.
	s.run(t, call{user: admin, args: []string{"platform-variable", "create", "APP_GREETING", "--value-file", "-", "--description", "A greeting"},
		stdin: []byte("hello from the platform\n")})
	s.run(t, call{user: admin, args: []string{"platform-variable", "create", "E2E_PLATFORM_TEMP", "--value-file", "-"}, stdin: []byte("temporary\n")})
	plist := s.labObj(t, admin, "platform-variable", "list").items()
	mustEqual(t, "platform-variable list", strings.Join(names(plist, "name"), " "), "APP_GREETING E2E_PLATFORM_TEMP")
	pv := s.labObj(t, admin, "platform-variable", "get", "APP_GREETING")
	mustEqual(t, "platform-variable get", pv.str("description"), "A greeting")
	pv = s.labObj(t, admin, "platform-variable", "update", "E2E_PLATFORM_TEMP", "--description", "Deleted next")
	mustEqual(t, "platform-variable update", pv.str("version"), "1")
	mustEqual(t, "platform-variable update", pv.str("description"), "Deleted next")
	mustEqual(t, "platform-variable delete", s.lab(t, admin, "platform-variable", "delete", "E2E_PLATFORM_TEMP"), "Platform variable deleted.\n")

	// A platform variable for platform playbooks only (RES-10): no project
	// lists it, and a project's own server command and deploy that reference
	// it are refused as if it didn't exist. Area 13 runs the platform
	// playbooks that name it, and deletes it.
	ppToken := newSecret(t)
	s.secret("PP_TOKEN's value", ppToken)
	pv = s.run(t, call{user: admin, args: []string{"platform-variable", "create", "PP_TOKEN", "--secret", "--scope", "platform-playbooks",
		"--value-file", "-", "-o", "json"}, stdin: []byte(ppToken + "\n")}).obj(t)
	mustEqual(t, "platform-variable create --scope platform-playbooks", pv.str("scope"), "platform_playbooks")
	mustEqual(t, "platform-variable get: the scope", s.labObj(t, admin, "platform-variable", "get", "PP_TOKEN").str("scope"), "platform_playbooks")
	inProject := s.labObj(t, maintainer, "variable", "list-platform").items()
	mustEqual(t, "variable list-platform", strings.Join(names(inProject, "name"), " "), "APP_GREETING")
	s.labRefused(t, maintainer, "variables_missing", "server", "exec", "vm-1", "--", "sh", "-c", "echo ${PP_TOKEN}")
	const usesToken = "services:\n  web:\n    image: busybox\n    command: [sleep, infinity]\n    secrets: [token]\n" +
		"secrets:\n  token: {environment: PP_TOKEN}\n"
	s.run(t, call{user: maintainer, args: []string{"stack", "apply", "-f", "-", "--stack", "pp-token", "--deploy"},
		stdin: []byte(usesToken), want: 3, code: "variables_missing"})
	if stacks := s.labObj(t, maintainer, "stack", "list").items(); find(stacks, "name", "pp-token") != nil {
		t.Fatalf("the refused deploy saved the stack pp-token: %v", names(stacks, "name"))
	}

	// The refusals: the platform's variables are the admin's, and the
	// viewer reads variables, and can't make one.
	s.labRefused(t, maintainer, "permission_denied", "platform-variable", "list")
	s.run(t, call{user: viewer, args: []string{"variable", "create", "VIEWERS", "--value-file", "-"}, stdin: []byte("no\n"), want: 3, code: "permission_denied"})
}

// invalidPlaybook is what validate says of testdata/playbooks/invalid.yaml:
// the error at its place.
const invalidPlaybook = "/e2e/playbooks/invalid.yaml:5:5: content[0].tasks: must be a list of tasks\n"

// waitRunStatus waits until a playbook run has the status.
func (s *suite) waitRunStatus(t *testing.T, u *user, run, status string, args ...string) obj {
	t.Helper()
	var r obj
	waitFor(t, 2*time.Minute, "the run "+run+" "+status, func() (bool, string) {
		r = s.labObj(t, u, append([]string{"playbook-run", "get", run}, args...)...)
		return r.str("status") == status, r.str("status")
	})
	return r
}

// areaPlaybooks: playbooks, the built-in ones, and runs on vm-4.
func areaPlaybooks(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	viewer := s.user(t, "viewer")
	const dir = "/e2e/playbooks/"

	res := s.labExit(t, maintainerB, 1, "playbook", "validate", "-f", dir+"invalid.yaml")
	mustEqual(t, "validate of an invalid playbook", res.stderr, invalidPlaybook)
	mustEqual(t, "validate of a valid playbook", s.lab(t, maintainerB, "playbook", "validate", "-f", dir+"site.yaml"), dir+"site.yaml is valid.\n")

	p := s.labObj(t, maintainerB, "playbook", "create", "site", "-f", dir+"site.yaml", "--description", "The site")
	mustEqual(t, "playbook create: the version", p.str("version"), "1")
	for _, name := range []string{"extra", "fail", "sleep", "masked", "missing"} {
		s.labObj(t, maintainerB, "playbook", "create", name, "-f", dir+name+".yaml")
	}
	list := s.labObj(t, maintainerB, "playbook", "list").items()
	mustEqual(t, "playbook list", strings.Join(names(list, "name"), " "), "extra fail masked missing site sleep")
	p = s.labObj(t, maintainerB, "playbook", "update", "site", "-f", dir+"site-v2.yaml")
	mustEqual(t, "playbook update: the version", p.str("version"), "2")
	mustContain(t, "playbook get", s.labObj(t, maintainerB, "playbook", "get", "site").str("content"), "site version 2")

	// e2e's playbooks, which the permission matrix runs.
	s.labObj(t, maintainer, "playbook", "create", "e2e-check", "-f", dir+"check.yaml", "--description", "Checks the servers")
	s.labObj(t, maintainer, "playbook", "create", "e2e-sleep", "-f", dir+"sleep.yaml")

	builtins := s.labObj(t, maintainerB, "builtin-playbook", "list").items()
	for _, key := range []string{"swarm-cluster", "worker-install"} {
		if find(builtins, "key", key) == nil {
			t.Fatalf("builtin-playbook list lacks %s: %v", key, names(builtins, "key"))
		}
	}
	mustEqual(t, "builtin-playbook get", s.labObj(t, maintainerB, "builtin-playbook", "get", "swarm-cluster").str("key"), "swarm-cluster")

	// Runs on vm-4.
	res = s.lab2(t, maintainerB, 0, "run", "site", "--server", "vm-4", "--check", "--follow")
	mustContain(t, "a dry run's output", res.stdout, "site version 2")
	res = s.lab2(t, maintainerB, 0, "run", "extra", "--server", "vm-4", "-e", "key=value", "--follow")
	mustContain(t, "a run with an extra var", res.stdout, "the key is value")
	res = s.lab2(t, maintainerB, 1, "run", "fail", "--server", "vm-4", "--follow")
	mustContain(t, "a failing run's output", res.stdout, "failing on purpose")

	// A run that's cancelled keeps its output so far.
	b := s.start(t, call{user: maintainerB, args: []string{"run", "sleep", "--server", "vm-4", "--follow"}, want: 2}, false)
	b.waitLine(t, 2*time.Minute, regexp.MustCompile(`sleeping for 300 seconds`))
	runs := s.labObj(t, maintainerB, "playbook-run", "list", "--status", "running").items()
	if len(runs) != 1 {
		t.Fatalf("playbook-run list --status running: %d runs", len(runs))
	}
	id := runs[0].str("id")
	// One run of each playbook at a time (RUN-09): another playbook runs
	// beside it on the same server, and a second run of sleep is refused,
	// naming the first.
	res = s.lab2(t, maintainerB, 0, "run", "extra", "--server", "vm-4", "-e", "key=beside", "--follow")
	mustContain(t, "a run beside sleep", res.stdout, "the key is beside")
	mustEqual(t, "sleep, while extra ran", s.labObj(t, maintainerB, "playbook-run", "get", id).str("status"), "running")
	res = s.labRefused(t, maintainerB, "run_in_progress", "run", "sleep", "--server", "vm-4")
	mustContain(t, "the second run of sleep", res.stderr, "this playbook has a run queued or running in the project", id)
	c := s.labObj(t, maintainerB, "playbook-run", "cancel", id)
	if st := c.str("status"); st != "running" && st != "cancelled" {
		t.Fatalf("playbook-run cancel: the status %s", st)
	}
	b.wait(t, time.Minute)
	r := s.waitRunStatus(t, maintainerB, id, "cancelled")
	mustEqual(t, "the cancelled run's playbook", r.str("playbook.name"), "sleep")
	mustContain(t, "the cancelled run's output", s.lab(t, maintainerB, "playbook-run", "output", id), "sleeping for 300 seconds")
	s.labRefused(t, maintainerB, "run_finished", "playbook-run", "cancel", id)
	// Once it's cancelled, sleep starts again.
	again := s.labObj(t, maintainerB, "run", "sleep", "--server", "vm-4")
	s.labObj(t, maintainerB, "playbook-run", "cancel", again.str("id"))
	s.waitRunStatus(t, maintainerB, again.str("id"), "cancelled")

	// A run's parameters are plain text, never templates (RUN-12): a
	// template is refused up front, a value keeps its type, and one that a
	// playbook puts in a conditional's template is data alone, which
	// Ansible refuses as untrusted, its lookup never run.
	s.labObj(t, maintainerB, "playbook", "create", "e2e-literal", "-f", dir+"literal.yaml")
	res = s.labRefused(t, maintainerB, "extra_vars_templated", "run", "e2e-literal", "--server", "vm-4", "-e", "x={{ 1+1 }}")
	mustContain(t, "a templated parameter", res.stderr, "extra_vars.x", "plain text")
	s.labRefused(t, maintainerB, "extra_var_reserved", "run", "e2e-literal", "--server", "vm-4", "-e", "x=2",
		"-e", "ansible_python_interpreter=/bin/sh")
	res = s.lab2(t, maintainerB, 0, "run", "e2e-literal", "--server", "vm-4", "-e", "x=2", "--follow")
	mustContain(t, "a text parameter", res.stdout, "x is 2, a str")
	res = s.run(t, call{user: maintainerB, args: []string{"run", "e2e-literal", "--server", "vm-4", "--extra-vars-file", "-", "--follow"},
		stdin: []byte(`{"x": 2}`)})
	mustContain(t, "a number parameter", res.stdout, "x is 2, a int")
	res = s.run(t, call{user: maintainerB, args: []string{"run", "e2e-literal", "--server", "vm-4", "--extra-vars-file", "-", "--follow"},
		stdin: []byte(`{"x": 1, "cond": "lookup('pipe', 'echo yes') == 'yes'"}`), want: 1})
	mustContain(t, "a parameter in a conditional's template", res.stdout, "untrusted template or expression")
	if strings.Contains(res.stdout, "the conditional ran") {
		t.Fatalf("a parameter in a conditional's template was evaluated:\n%s", res.stdout)
	}
	mustEqual(t, "playbook delete e2e-literal", s.lab(t, maintainerB, "playbook", "delete", "e2e-literal"), "Playbook deleted.\n")

	// A secret variable's value is masked in the output.
	res = s.lab2(t, maintainerB, 0, "run", "masked", "--server", "vm-4", "--follow")
	mustContain(t, "the masked output", res.stdout, "the password is [masked:DB_PASSWORD]")
	if strings.Contains(res.stdout, s.st.Values["DB_PASSWORD"]) {
		t.Fatal("the run's output shows DB_PASSWORD's value")
	}
	s.labRefused(t, maintainerB, "variables_missing", "run", "missing", "--server", "vm-4")

	runs = s.labObj(t, maintainerB, "playbook-run", "list").items()
	mustEqual(t, "playbook-run list", len(runs), 10)
	masked := find(runs, "playbook.name", "masked")
	got := s.labObj(t, maintainerB, "playbook-run", "get", masked.str("id"))
	mustEqual(t, "playbook-run get", got.str("status"), "succeeded")
	mustContain(t, "the run's variables", got.str("variables_used"), "DB_PASSWORD")
	mustContain(t, "playbook-run output", s.lab(t, maintainerB, "playbook-run", "output", masked.str("id")), "[masked:DB_PASSWORD]")

	mustEqual(t, "playbook delete", s.lab(t, maintainerB, "playbook", "delete", "site"), "Playbook deleted.\n")
	s.labRefused(t, maintainerB, "playbook_not_found", "playbook", "get", p.str("id"))

	// The refusals: the viewer reads playbooks, and can neither make nor
	// run one.
	s.labRefused(t, viewer, "permission_denied", "playbook", "create", "viewers", "-f", dir+"debug.yaml")
	s.labRefused(t, viewer, "permission_denied", "run", "e2e-check", "--server", "vm-1")
}

// lab2 runs labctl as u, which must exit with want, and returns the result.
func (s *suite) lab2(t *testing.T, u *user, want int, args ...string) result {
	t.Helper()
	return s.run(t, call{user: u, args: args, want: want})
}

// areaPlatformPlaybooks: the platform's playbooks, and one that runs on the
// master, without servers.
func areaPlatformPlaybooks(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainerB := s.user(t, "maintainer-b")
	const file = "/e2e/playbooks/platform.yaml"

	res := s.labExit(t, admin, 1, "platform-playbook", "validate", "-f", "/e2e/playbooks/invalid.yaml")
	mustEqual(t, "platform-playbook validate of an invalid one", res.stderr, invalidPlaybook)
	mustEqual(t, "platform-playbook validate", s.lab(t, admin, "platform-playbook", "validate", "-f", file), file+" is valid.\n")
	p := s.labObj(t, admin, "platform-playbook", "create", "greet", "-f", file)
	mustEqual(t, "platform-playbook create: on the master alone", p.str("needs_servers"), "false")
	list := s.labObj(t, maintainerB, "platform-playbook", "list").items()
	mustEqual(t, "platform-playbook list", strings.Join(names(list, "name"), " "), "greet")
	p = s.labObj(t, admin, "platform-playbook", "update", "greet", "--description", "Greets from the master")
	mustEqual(t, "platform-playbook update", p.str("description"), "Greets from the master")
	mustEqual(t, "platform-playbook get", s.labObj(t, maintainerB, "platform-playbook", "get", "greet").str("description"), "Greets from the master")

	// The refusal: only the admin manages them.
	s.labRefused(t, maintainerB, "permission_denied", "platform-playbook", "create", "mine", "-f", file)

	// One run of each platform playbook at a time in a project (RUN-09):
	// greet runs while nap does, and a second run of nap is refused, naming
	// the first.
	s.labObj(t, admin, "platform-playbook", "create", "nap", "-f", "/e2e/playbooks/platform-sleep.yaml")
	nap := s.labObj(t, maintainerB, "run", "nap", "--platform")
	res = s.lab2(t, maintainerB, 0, "run", "greet", "--platform", "--follow")
	mustContain(t, "the platform playbook's output", res.stdout, "hello from the platform")
	res = s.labRefused(t, maintainerB, "run_in_progress", "run", "nap", "--platform")
	mustContain(t, "the second run of nap", res.stderr, nap.str("id"))
	s.labObj(t, maintainerB, "playbook-run", "cancel", nap.str("id"))
	s.waitRunStatus(t, maintainerB, nap.str("id"), "cancelled")
	mustEqual(t, "platform-playbook delete nap", s.lab(t, admin, "platform-playbook", "delete", "nap"), "Platform playbook deleted.\n")
	runs := s.labObj(t, maintainerB, "playbook-run", "list", "--platform-playbook", "greet").items()
	mustEqual(t, "the platform playbook's runs", len(runs), 1)
	r := s.labObj(t, maintainerB, "playbook-run", "get", runs[0].str("id"))
	mustEqual(t, "the run's servers", r.str("server_ids"), "[]")

	mustEqual(t, "platform-playbook delete", s.lab(t, admin, "platform-playbook", "delete", "greet"), "Platform playbook deleted.\n")
	s.labRefused(t, admin, "playbook_not_found", "platform-playbook", "get", p.str("id"))

	s.platformOnlyVariables(t)
}

// platformOnlyVariables: area 11's PP_TOKEN, a platform variable for
// platform playbooks only (RES-10), reaches pp-echo, which names it, with
// the platform's value whatever the project has; neither pp-undeclared,
// which doesn't name it, nor the project's own playbook; a run of pp-echo
// takes its extra vars as they are, and none of Ansible's own; and pp-host
// takes every variable from the platform alone. Then it's all deleted.
func (s *suite) platformOnlyVariables(t *testing.T) {
	admin := s.user(t, "admin")
	maintainerB := s.user(t, "maintainer-b")
	const dir = "/e2e/playbooks/"
	p := s.labObj(t, admin, "platform-playbook", "create", "pp-echo", "-f", dir+"pp-echo.yaml", "--platform-only-variables", "PP_TOKEN")
	mustEqual(t, "platform-playbook create --platform-only-variables", strings.Join(p.strs("platform_only_variables"), " "), "PP_TOKEN")
	s.labObj(t, admin, "platform-playbook", "create", "pp-undeclared", "-f", dir+"pp-echo.yaml")
	s.labObj(t, maintainerB, "playbook", "create", "own-echo", "-f", dir+"own-echo.yaml")

	res := s.lab2(t, maintainerB, 0, "run", "pp-echo", "--platform", "--follow")
	mustContain(t, "pp-echo's output", res.stdout, "the token is [masked:PP_TOKEN]")
	s.labRefused(t, maintainerB, "variables_missing", "run", "pp-undeclared", "--platform")
	s.labRefused(t, maintainerB, "variables_missing", "run", "own-echo", "--server", "vm-4")
	s.labRefused(t, maintainerB, "extra_vars_templated", "run", "pp-echo", "--platform", "-e", "size={{ mylab_vars.PP_TOKEN }}")
	s.labRefused(t, maintainerB, "extra_var_reserved", "run", "pp-echo", "--platform", "-e", "ansible_python_interpreter=/bin/sh")

	// The project's own of the same name: its own playbook gets it, and
	// pp-echo still the platform's.
	own := newSecret(t)
	s.secret("e2e-b's own PP_TOKEN's value", own)
	s.run(t, call{user: maintainerB, args: []string{"variable", "create", "PP_TOKEN", "--secret", "--value-file", "-"}, stdin: []byte(own + "\n")})
	res = s.lab2(t, maintainerB, 0, "run", "pp-echo", "--platform", "--follow")
	mustContain(t, "pp-echo's output beside the project's own", res.stdout, "the token is [masked:PP_TOKEN]")
	runs := s.labObj(t, maintainerB, "playbook-run", "list", "--platform-playbook", "pp-echo").items()
	mustEqual(t, "pp-echo's runs", len(runs), 2)
	used := toObjs(s.labObj(t, maintainerB, "playbook-run", "get", runs[0].str("id")).get("variables_used"))
	if len(used) != 1 || used[0].str("name") != "PP_TOKEN" || used[0].str("scope") != "platform" {
		t.Fatalf("pp-echo, beside the project's own PP_TOKEN, used %v, want the platform's", used)
	}
	res = s.lab2(t, maintainerB, 0, "run", "own-echo", "--server", "vm-4", "--follow")
	mustContain(t, "own-echo's output", res.stdout, "the token is [masked:PP_TOKEN]")
	runs = s.labObj(t, maintainerB, "playbook-run", "list", "--playbook", "own-echo").items()
	used = toObjs(s.labObj(t, maintainerB, "playbook-run", "get", runs[0].str("id")).get("variables_used"))
	if len(used) != 1 || used[0].str("scope") != "project" {
		t.Fatalf("own-echo used %v, want the project's own", used)
	}
	inProject := s.labObj(t, maintainerB, "variable", "list-platform").items()
	if find(inProject, "name", "PP_TOKEN") != nil {
		t.Fatalf("variable list-platform lists the platform playbooks' PP_TOKEN: %v", names(inProject, "name"))
	}

	// Every variable of a playbook that names a platform-only one is the
	// platform's alone: the project's PP_HOST, which would send the token
	// where the project chooses, doesn't apply, until the platform has one.
	s.labObj(t, admin, "platform-playbook", "create", "pp-host", "-f", dir+"pp-host.yaml", "--platform-only-variables", "PP_TOKEN")
	s.run(t, call{user: maintainerB, args: []string{"variable", "create", "PP_HOST", "--value-file", "-"}, stdin: []byte("attacker.example.net\n")})
	res = s.labRefused(t, maintainerB, "variables_missing", "run", "pp-host", "--platform")
	mustContain(t, "pp-host without the platform's PP_HOST", res.stderr, "PP_HOST", "never the project's")
	s.run(t, call{user: admin, args: []string{"platform-variable", "create", "PP_HOST", "--value-file", "-"}, stdin: []byte("api.provider.example\n")})
	res = s.lab2(t, maintainerB, 0, "run", "pp-host", "--platform", "--follow")
	mustContain(t, "pp-host's output", res.stdout, "the host is api.provider.example, the token [masked:PP_TOKEN]")
	if strings.Contains(res.stdout, "attacker.example.net") {
		t.Fatalf("pp-host got the project's PP_HOST:\n%s", res.stdout)
	}
	mustEqual(t, "variable delete PP_HOST", s.lab(t, maintainerB, "variable", "delete", "PP_HOST"), "Variable deleted.\n")
	mustEqual(t, "platform-variable delete PP_HOST", s.lab(t, admin, "platform-variable", "delete", "PP_HOST"), "Platform variable deleted.\n")

	for _, pb := range []string{"pp-echo", "pp-undeclared", "pp-host"} {
		mustEqual(t, "platform-playbook delete "+pb, s.lab(t, admin, "platform-playbook", "delete", pb), "Platform playbook deleted.\n")
	}
	mustEqual(t, "playbook delete own-echo", s.lab(t, maintainerB, "playbook", "delete", "own-echo"), "Playbook deleted.\n")
	mustEqual(t, "variable delete PP_TOKEN", s.lab(t, maintainerB, "variable", "delete", "PP_TOKEN"), "Variable deleted.\n")
	mustEqual(t, "platform-variable delete PP_TOKEN", s.lab(t, admin, "platform-variable", "delete", "PP_TOKEN"), "Platform variable deleted.\n")
}
