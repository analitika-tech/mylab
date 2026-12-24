//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// areaServerCommands: commands on e2e's servers (RUN-07), over SSH: on
// every server and on one, as root and not, with a secret, a timeout, beside
// a run that hangs, refused by the permission and by the project's setting,
// ended by Ctrl-C, and in the audit log.
func areaServerCommands(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	vms := []string{"vm-1", "vm-2", "vm-3"}
	results := func(res result) []obj { return toObjs(res.obj(t).get("servers")) }

	// 1. On every server, as root: each server's exit code, and each line
	// after its server's name.
	res := s.run(t, call{user: admin, args: []string{"server", "exec", "--all", "-o", "json", "--", "df", "-h", "/"}})
	all := res.obj(t)
	got := results(res)
	mustEqual(t, "server exec --all: the servers", strings.Join(names(got, "name"), " "), strings.Join(vms, " "))
	for _, r := range got {
		mustEqual(t, "server exec --all: "+r.str("name")+"'s exit code", r.str("exit_code"), "0")
	}
	table := s.lab(t, admin, "server", "exec", "--all", "--", "df", "-h", "/")
	for _, vm := range vms {
		if !regexp.MustCompile(`(?m)^` + vm + ` +\| Filesystem`).MatchString(table) {
			t.Fatalf("server exec --all has no line of %s:\n%s", vm, table)
		}
	}
	mustContain(t, "server exec --all: the results", table, "SERVER  EXIT")

	// 2. An exit code that isn't 0 is the server's, and labctl's 1.
	res = s.run(t, call{user: admin, args: []string{"server", "exec", "vm-1", "-o", "json", "--", "sh", "-c", "exit 3"}, want: 1})
	mustEqual(t, "sh -c 'exit 3': the exit code", results(res)[0].str("exit_code"), "3")

	// 3. As root, and with --no-root as nobody, since the SSH user is root.
	uid := regexp.MustCompile(`(?m)^vm-1 \| (\d+)$`)
	asRoot := uid.FindStringSubmatch(s.lab(t, admin, "server", "exec", "vm-1", "--", "id", "-u"))
	if asRoot == nil || asRoot[1] != "0" {
		t.Fatalf("id -u as root: %q", asRoot)
	}
	out := s.lab(t, admin, "server", "exec", "vm-1", "--no-root", "--", "id", "-u")
	if m := uid.FindStringSubmatch(out); m == nil || m[1] == "0" {
		t.Fatalf("id -u with --no-root: %q", out)
	}

	// 4. A secret variable: its value is exported to the server's shell, and
	// masked in the output; the audit log has the reference.
	token := newSecret(t)
	s.secret("TOKEN's value", token)
	s.run(t, call{user: admin, args: []string{"variable", "create", "TOKEN", "--secret", "--value-file", "-"}, stdin: []byte(token + "\n")})
	out = s.lab(t, admin, "server", "exec", "vm-1", "--", "sh", "-c", "echo ${TOKEN}")
	mustContain(t, "echo ${TOKEN}", out, "vm-1 | [masked:TOKEN]")
	if strings.Contains(out, token) {
		t.Fatalf("server exec printed the secret's value: %s", out)
	}
	events := s.labObj(t, admin, "audit", "list", "--action", "server_exec", "--limit", "200").items()
	if find(events, "details.command", "sh -c 'echo ${TOKEN}'") == nil {
		t.Fatalf("the audit log has no command with ${TOKEN}: %v", events)
	}
	for _, e := range events {
		if strings.Contains(fmt.Sprint(e), token) {
			t.Fatalf("the audit log has the secret's value: %v", e)
		}
	}
	s.lab(t, admin, "variable", "delete", "TOKEN")

	// 5. At its timeout, the session closes: timeout, within 10 seconds.
	start := time.Now()
	res = s.run(t, call{user: admin, args: []string{"server", "exec", "vm-1", "--timeout", "5s", "-o", "json", "--", "sleep", "60"}, want: 1})
	mustEqual(t, "sleep 60 past --timeout 5s", results(res)[0].str("error"), "timeout")
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("--timeout 5s took %s", d)
	}

	// 6. While a run of the project hangs, a command runs: it takes no run
	// slot.
	run := s.labObj(t, maintainer, "run", "e2e-sleep", "--server", "vm-1").str("id")
	s.waitRunStatus(t, maintainer, run, "running")
	s.lab(t, admin, "server", "exec", "vm-1", "--", "true")
	s.labObj(t, maintainer, "playbook-run", "cancel", run)
	s.waitRunStatus(t, maintainer, run, "cancelled")

	// 7. An operator lacks servers.exec: 403, audited as denied.
	s.labRefused(t, operator, "permission_denied", "server", "exec", "vm-1", "--", "true")
	denied := s.labObj(t, admin, "audit", "list", "--outcome", "denied", "--actor", operator.ID, "--limit", "200").items()
	if find(denied, "details.permission", "servers.exec") == nil {
		t.Fatalf("the audit log has no denial of servers.exec to the operator: %v", denied)
	}

	// 8. The project's setting: only members.manage changes it. off refuses
	// every command; reads those as root.
	s.labRefused(t, maintainer, "permission_denied", "project", "update", "e2e", "--server-exec", "off")
	mustEqual(t, "project update --server-exec off", s.labObj(t, admin, "project", "update", "e2e", "--server-exec", "off").str("server_exec"), "off")
	mustEqual(t, "project get: server_exec", s.labObj(t, admin, "project", "get", "e2e").str("server_exec"), "off")
	s.labRefused(t, admin, "server_exec_disabled", "server", "exec", "vm-1", "--", "true")
	s.labRefused(t, admin, "server_exec_disabled", "server", "exec", "vm-1", "--no-root", "--", "true")
	s.labObj(t, admin, "project", "update", "e2e", "--server-exec", "reads")
	s.labRefused(t, admin, "server_exec_disabled", "server", "exec", "vm-1", "--", "true")
	s.lab(t, admin, "server", "exec", "vm-1", "--no-root", "--", "true")
	s.labObj(t, admin, "project", "update", "e2e", "--server-exec", "on")

	// Ctrl-C ends the command on the server: cancelled, client_closed.
	b := s.start(t, call{user: admin, args: []string{"server", "exec", "vm-2", "--", "sleep", "300"}, want: 130}, false)
	var running obj
	waitFor(t, time.Minute, "the running command", func() (bool, string) {
		for _, it := range s.labObj(t, admin, "server-exec", "list", "--status", "running").items() {
			if it.str("command") == "sleep 300" {
				running = it
				return true, ""
			}
		}
		return false, "none"
	})
	b.interrupt()
	b.wait(t, time.Minute)
	var ended obj
	waitFor(t, 30*time.Second, "the interrupted command's end", func() (bool, string) {
		ended = s.labObj(t, admin, "server-exec", "get", running.str("id"))
		return ended.str("status") == "ended", ended.str("status")
	})
	mustEqual(t, "the interrupted command's end", ended.str("end_reason"), "client_closed")
	mustEqual(t, "the interrupted command's server", toObjs(ended.get("servers"))[0].str("error"), "cancelled")

	// 9. The audit log has each command's start and end, with the servers
	// and their exit codes.
	events = s.labObj(t, admin, "audit", "list", "--action", "server_exec", "--limit", "200").items()
	var startedAll, endedAll obj
	for _, e := range events {
		if e.str("target.id") == all.str("id") {
			switch e.str("action") {
			case "server_exec.started":
				startedAll = e
			case "server_exec.ended":
				endedAll = e
			}
		}
	}
	if startedAll == nil || endedAll == nil {
		t.Fatalf("the audit log lacks the start or the end of the first command: %v", events)
	}
	mustEqual(t, "server_exec.started: the command", startedAll.str("details.command"), "df -h /")
	mustEqual(t, "server_exec.started: the servers", strings.Join(names(toObjs(startedAll.get("details.servers")), "name"), " "), strings.Join(vms, " "))
	mustEqual(t, "server_exec.started: by", startedAll.str("actor.email"), admin.Email)
	for _, r := range toObjs(endedAll.get("details.servers")) {
		mustEqual(t, "server_exec.ended: "+r.str("name")+"'s exit code", r.str("exit_code"), "0")
	}
	mustEqual(t, "server_exec.ended: the reason", endedAll.str("details.end_reason"), "finished")
	mine := s.labObj(t, admin, "server-exec", "list", "--server", "vm-3").items()
	if find(mine, "id", all.str("id")) == nil {
		t.Fatalf("server-exec list --server vm-3 lacks the first command: %v", mine)
	}
}
