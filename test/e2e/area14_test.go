//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// connectedWorkers returns the project's active workers by server name,
// connected or not.
func (s *suite) activeWorkers(t *testing.T, u *user, args ...string) map[string]obj {
	t.Helper()
	out := map[string]obj{}
	for _, w := range s.labObj(t, u, append([]string{"worker", "list"}, args...)...).items() {
		if w.str("status") == "active" {
			out[w.str("server_name")] = w
		}
	}
	return out
}

// waitWorkers waits until the servers' active workers are connected, and
// returns them.
func (s *suite) waitWorkers(t *testing.T, u *user, within time.Duration, servers ...string) map[string]obj {
	t.Helper()
	var ws map[string]obj
	waitFor(t, within, "connected workers on "+strings.Join(servers, ", "), func() (bool, string) {
		ws = s.activeWorkers(t, u)
		var saw []string
		ok := true
		for _, name := range servers {
			w := ws[name]
			if w == nil || w.str("connected") != "true" {
				ok = false
			}
			if w != nil {
				saw = append(saw, name+" "+w.str("connected"))
			}
		}
		return ok, strings.Join(saw, ", ")
	})
	return ws
}

// areaCluster: the workers that worker-install installs first, on servers
// without a container runtime too (WRK-08), the cluster that swarm-cluster
// forms after them, join tokens, and a worker revoked and installed again.
func areaCluster(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")

	s.bareWorkers(t)

	// Join tokens.
	token := strings.TrimSpace(s.lab(t, maintainer, "join-token", "create", "--description", "by hand", "--max-uses", "1"))
	if !strings.HasPrefix(token, "mlj_") {
		t.Fatalf("join-token create printed %q, not the token alone", token)
	}
	tokens := s.labObj(t, maintainer, "join-token", "list").items()
	jt := find(tokens, "description", "by hand")
	if jt == nil || jt.str("status") != "active" {
		t.Fatalf("join-token list: %v", tokens)
	}
	mustEqual(t, "join-token revoke", s.lab(t, maintainer, "join-token", "revoke", jt.str("id")), "Join token revoked.\n")
	tokens = s.labObj(t, maintainer, "join-token", "list", "--include-revoked").items()
	mustEqual(t, "the revoked join token", find(tokens, "id", jt.str("id")).str("status"), "revoked")
	s.api(t, apiCall{token: token, method: http.MethodGet, path: "/api/v1/worker/downloads/linux/amd64/sha256", want: http.StatusUnauthorized, code: "join_token_invalid"})

	// The refusals: worker-install mints a join token, which the operator
	// may not, and the viewer manages no join tokens.
	s.labRefused(t, operator, "permission_denied", "run", "worker-install", "--builtin")
	s.labRefused(t, viewer, "permission_denied", "join-token", "list")

	// The maintainer installs the workers first, of the master's version
	// (WRK-08). The VMs have Docker, whose socket the workers can't use
	// before swarm-cluster adds them to the docker group: they advertise
	// Swarm's commands, and Docker is unreachable.
	res := s.lab2(t, maintainer, 0, "run", "worker-install", "--builtin", "--follow")
	mustContain(t, "worker-install's output", res.stdout, "PLAY RECAP")
	ws := s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	mustEqual(t, "the active workers", len(ws), 3)
	for name, w := range ws {
		mustEqual(t, name+"'s worker's version", w.str("worker_version"), s.cfg.version)
		mustEqual(t, name+"'s Docker before swarm-cluster", w.str("facts.docker.state"), "unreachable")
		s.setID("worker", name, w.str("id"))
	}
	if out := s.vm(t, 1, "id", "-nG", "mylab-worker"); strings.Contains(out, "docker") {
		t.Fatalf("worker-install put mylab-worker in the docker group: %s", out)
	}

	s.networkChecks(t, operator)

	// The operator forms the cluster, after the workers: swarm-cluster adds
	// them to the docker group, restarts them, and waits until they've
	// reconnected with Docker. The network check's run formed it already,
	// so this run changes nothing in the swarm.
	res = s.lab2(t, operator, 0, "run", "swarm-cluster", "--builtin", "--follow")
	mustContain(t, "swarm-cluster's output", res.stdout, "PLAY RECAP")
	nodes := s.vm(t, 1, "docker", "node", "ls", "--format", "{{.Hostname}} {{.ManagerStatus}}")
	mustEqual(t, "docker node ls on vm-1", sortedLines(nodes), "vm-1 Leader\nvm-2\nvm-3")
	if out := s.vm(t, 4, "docker", "info", "--format", "{{.Swarm.LocalNodeState}}"); strings.TrimSpace(out) != "inactive" {
		t.Fatalf("vm-4 is in a swarm: %s", out)
	}
	for _, name := range []string{"vm-1", "vm-2", "vm-3"} {
		mustContain(t, "swarm-cluster's verification", res.stdout, name+": the worker is connected, with Docker")
	}
	ws = s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	for name, w := range ws {
		mustEqual(t, name+"'s Docker after swarm-cluster", w.str("facts.docker.state"), "ready")
		if !slices.Contains(w.strs("capabilities"), "swarm.list_nodes") {
			t.Errorf("%s's worker advertises %v, without Swarm's commands", name, w.strs("capabilities"))
		}
		mustEqual(t, name+"'s worker after swarm-cluster", w.str("id"), s.id(t, "worker", name))
	}
	mustContain(t, "mylab-worker's groups after swarm-cluster", s.vm(t, 1, "id", "-nG", "mylab-worker"), "docker")

	// The worker's own view, as its operator asks for it on the server.
	var whoami obj
	if err := json.Unmarshal([]byte(s.vm(t, 1, "runuser", "-u", "mylab-worker", "--", "mylab-worker", "whoami")), &whoami); err != nil {
		t.Fatalf("mylab-worker whoami: %v", err)
	}
	mustEqual(t, "mylab-worker whoami on vm-1", whoami.str("worker_id"), ws["vm-1"].str("id"))
	mustEqual(t, "mylab-worker whoami: the project", whoami.str("project_id"), s.id(t, "project", "e2e"))
	w := s.labObj(t, maintainer, "worker", "get", "vm-1")
	mustEqual(t, "worker get vm-1: a manager", w.str("facts.swarm.is_manager"), "true")
	mustEqual(t, "worker get vm-1: its server", w.str("server_name"), "vm-1")
	var vitals obj
	waitFor(t, 2*time.Minute, "vm-2's vitals", func() (bool, string) {
		r := s.run(t, call{user: maintainer, args: []string{"worker", "vitals", "vm-2", "-o", "json"}, poll: true})
		if r.exit != 0 {
			if !refusedWith(r.stderr, "worker_unavailable") {
				t.Fatalf("worker vitals: %s", r.stderr)
			}
			return false, r.stderr
		}
		vitals = r.obj(t)
		return vitals.str("cpu.cores") != "", r.stdout
	})
	if vitals.str("memory.total") == "" || vitals.str("memory.total") == "0" || vitals.str("cpu.cores") == "0" {
		t.Fatalf("worker vitals: %v", vitals)
	}

	// The worker binaries that the master serves are the image's.
	arch := strings.TrimSpace(s.vm(t, 1, "dpkg", "--print-architecture"))
	sum := s.api(t, apiCall{user: admin, method: http.MethodGet, path: "/api/v1/worker/downloads/linux/" + arch + "/sha256", want: http.StatusOK}).body
	mustContain(t, "the image's SHA256SUMS", s.st.Values["worker SHA256SUMS"], strings.Fields(string(sum))[0]+"  linux/"+arch+"/mylab-worker\n")

	// The cluster, as a manager's worker sees it.
	c := s.labObj(t, maintainer, "cluster", "get")
	mustEqual(t, "cluster get: the nodes", c.str("nodes.total"), "3")
	mustEqual(t, "cluster get: ready", c.str("nodes.ready"), "3")
	mustEqual(t, "cluster get: the leader", c.str("leader.hostname"), "vm-1")
	nl := s.labObj(t, maintainer, "node", "list").items()
	mustEqual(t, "node list", strings.Join(names(nl, "server.name"), " "), "vm-1 vm-2 vm-3")
	for _, n := range nl {
		mustEqual(t, "node "+n.str("hostname")+"'s server", n.str("server.name"), n.str("hostname"))
	}
	mustEqual(t, "cluster stacks", len(s.labObj(t, maintainer, "cluster", "stacks").items()), 0)

	// vm-3's worker revoked is disconnected; worker-install connects a new
	// one.
	old := ws["vm-3"].str("id")
	mustEqual(t, "worker revoke", s.lab(t, maintainer, "worker", "revoke", old), "Worker revoked.\n")
	s.setID("worker", "vm-3 revoked", old)
	waitFor(t, time.Minute, "the revoked worker disconnected", func() (bool, string) {
		w := s.labObj(t, maintainer, "worker", "get", old)
		return w.str("status") == "revoked" && w.str("connected") == "false", w.str("status") + " " + w.str("connected")
	})
	s.lab2(t, maintainer, 0, "run", "worker-install", "--builtin", "--server", "vm-3", "--follow")
	ws = s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	if ws["vm-3"].str("id") == old {
		t.Fatal("vm-3's worker is the revoked one")
	}
	s.setID("worker", "vm-3", ws["vm-3"].str("id"))
	mustContain(t, "vm-3's worker in systemd", s.vm(t, 3, "systemctl", "is-active", "mylab-worker"), "active")

	s.outdatedWorker(t, maintainer)
}

// bareWorkers: worker-install on vm-5, a server without a container runtime,
// in e2e-b (WRK-08). Its worker connects with core.* alone, says that Docker
// is absent, and reports the host's vitals without containers. vm-6, as a
// VM cloned from vm-5 would be, has vm-5's machine ID: its worker registers,
// and the master refuses its connection with 4403, as one host's second
// worker. With a machine ID of its own, it connects. Both servers leave
// e2e-b at the end, for the Kubernetes project (K8S-02).
func (s *suite) bareWorkers(t *testing.T) {
	t.Helper()
	admin := s.user(t, "admin")
	maintainerB := s.user(t, "maintainer-b")
	keyB := s.labObj(t, maintainerB, "ssh-key", "get", "e2e-b").str("public_key")
	ca, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{5, 6} {
		vm := fmt.Sprintf("vm-%d", n)
		if _, _, code := s.shCode(t, vm, "sh", "-c", "command -v docker || test -e /var/run/docker.sock"); code == 0 {
			t.Fatalf("%s has Docker: the suite's VMs without a container runtime have none", vm)
		}
		s.authorize(t, n, keyB)
		s.shIn(t, vm, ca, "sh", "-c", "cat > /usr/local/share/ca-certificates/mylab-e2e.crt && update-ca-certificates >/dev/null")
	}

	srv := s.labObj(t, maintainerB, "server", "create", "vm-5", "--address", s.vmAddress(t, 5), "--ssh-user", "root",
		"--ssh-key", "e2e-b", "--cluster-role", "manager", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 5))
	s.setID("server", "vm-5", srv.str("id"))
	res := s.lab2(t, maintainerB, 0, "run", "worker-install", "--builtin", "--server", "vm-5", "--follow")
	mustContain(t, "worker-install's output on vm-5", res.stdout, "vm-5: connected, worker "+s.cfg.version)
	w := s.waitWorkers(t, maintainerB, time.Minute, "vm-5")["vm-5"]
	w = s.labObj(t, maintainerB, "worker", "get", w.str("id"))
	mustEqual(t, "vm-5's Docker", w.str("facts.docker.state"), "absent")
	if id := w.str("facts.machine_id"); len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Errorf("vm-5's machine ID is %q, want a SHA-256 in lower-case hex", id)
	}
	mustEqual(t, "vm-5's capabilities", strings.Join(w.strs("capabilities"), " "), "core.get_capabilities")
	mustEqual(t, "vm-5's engine", w.str("facts.engine_id"), "")
	unit := s.vm(t, 5, "systemctl", "cat", "mylab-worker")
	if strings.Contains(strings.ToLower(unit), "docker") {
		t.Errorf("vm-5's worker unit names Docker:\n%s", unit)
	}
	if groups := s.vm(t, 5, "id", "-nG", "mylab-worker"); strings.Contains(groups, "docker") {
		t.Errorf("mylab-worker on vm-5 is in the docker group: %s", groups)
	}
	var vitals obj
	waitFor(t, 2*time.Minute, "vm-5's vitals", func() (bool, string) {
		r := s.run(t, call{user: maintainerB, args: []string{"worker", "vitals", "vm-5", "-o", "json"}, poll: true})
		if r.exit != 0 {
			if !refusedWith(r.stderr, "worker_unavailable") {
				t.Fatalf("worker vitals: %s", r.stderr)
			}
			return false, r.stderr
		}
		vitals = r.obj(t)
		return vitals.str("cpu.cores") != "", r.stdout
	})
	if vitals.str("memory.total") == "" || len(toObjs(vitals.get("filesystems"))) == 0 || vitals.get("containers") != nil {
		t.Errorf("vm-5's vitals: %v, want the host's CPU, memory and storage, and no containers", vitals)
	}
	for _, e := range toObjs(vitals.get("errors")) {
		if e.str("collector") == "containers" {
			t.Errorf("vm-5's vitals say the containers failed: %s", e.str("message"))
		}
	}

	// vm-6 as a clone of vm-5: its machine ID is vm-5's.
	own := strings.TrimSpace(s.vm(t, 6, "cat", "/etc/machine-id"))
	cloned := strings.TrimSpace(s.vm(t, 5, "cat", "/etc/machine-id"))
	s.shIn(t, "vm-6", []byte(cloned+"\n"), "sh", "-c", "cat > /etc/machine-id")
	srv = s.labObj(t, maintainerB, "server", "create", "vm-6", "--address", s.vmAddress(t, 6), "--ssh-user", "root",
		"--ssh-key", "e2e-b", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 6))
	s.setID("server", "vm-6", srv.str("id"))
	res = s.lab2(t, maintainerB, 1, "run", "worker-install", "--builtin", "--server", "vm-6", "--follow")
	mustContain(t, "worker-install's output on the clone", res.stdout, "vm-6: no worker connected")
	clone := s.activeWorkers(t, maintainerB)["vm-6"]
	if clone == nil || clone.str("connected") != "false" {
		t.Fatalf("vm-6's worker: %v, want registered, and not connected", clone)
	}
	rejected := s.labObj(t, admin, "audit", "list", "--project", s.id(t, "project", "e2e-b"), "--action", "worker.rejected").items()
	var refused bool
	for _, e := range rejected {
		if e.str("target.id") == clone.str("id") && e.str("details.reason") == "machine_in_use" {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("the audit log has no worker.rejected of vm-6's worker for machine_in_use: %v", rejected)
	}
	// Its own machine ID back, the worker connects.
	s.shIn(t, "vm-6", []byte(own+"\n"), "sh", "-c", "cat > /etc/machine-id && systemctl restart mylab-worker")
	s.waitWorkers(t, maintainerB, time.Minute, "vm-6")
	journal := s.vm(t, 6, "journalctl", "--no-pager", "-u", "mylab-worker")
	mustContain(t, "vm-6's worker's journal", journal, "the master refused the host")
	mustContain(t, "vm-6's worker's journal", journal, "4403")

	// Both leave e2e-b.
	for _, name := range []string{"vm-6", "vm-5"} {
		id := s.activeWorkers(t, maintainerB)[name].str("id")
		mustEqual(t, "worker revoke of "+name, s.lab(t, maintainerB, "worker", "revoke", id), "Worker revoked.\n")
		s.lab(t, maintainerB, "server", "delete", name)
	}
	if left := s.labObj(t, maintainerB, "server", "list").items(); find(left, "name", "vm-5") != nil || find(left, "name", "vm-6") != nil {
		t.Fatalf("vm-5 or vm-6 is still a server of e2e-b: %v", left)
	}
}

// outdatedWorker: a worker older than the master gives worker_outdated in
// the inventory, which names both versions (INV-03), and the item's
// command, worker-install, installs the master's version again. The suite
// builds the worker, as make does, stamped with an older version,
// 0.1.0-dev.1: the item depends on the version alone. It replaces vm-3's
// binary, as an older install would have left it.
func (s *suite) outdatedWorker(t *testing.T, maintainer *user) {
	t.Helper()
	const old = "0.1.0-dev.1"
	arch := strings.TrimSpace(s.vm(t, 3, "dpkg", "--print-architecture"))
	bin := filepath.Join(t.TempDir(), "mylab-worker")
	build := exec.Command("go", "build", "-trimpath", "-ldflags", //nolint:gosec,noctx // G204: go build of the worker, with the suite's own arguments.
		"-X github.com/analitika-tech/mylab/internal/platform/buildinfo.version="+old, "-o", bin, "./cmd/mylab-worker")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build of the older worker: %v: %s", err, out)
	}
	data, err := os.ReadFile(bin) //nolint:gosec // G304: the step's own build.
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-3", data, "sh", "-c", "cat > /usr/local/bin/mylab-worker.old && chmod 755 /usr/local/bin/mylab-worker.old && "+
		"mv /usr/local/bin/mylab-worker.old /usr/local/bin/mylab-worker && systemctl restart mylab-worker")
	waitFor(t, time.Minute, "vm-3's worker connected as "+old, func() (bool, string) {
		w := s.activeWorkers(t, maintainer)["vm-3"]
		return w != nil && w.str("connected") == "true" && w.str("worker_version") == old, w.str("connected") + " " + w.str("worker_version")
	})

	inv := s.labObj(t, maintainer, "inventory")
	var items []obj
	for _, it := range toObjs(inv.get("attention.items")) {
		if it.str("code") == "worker_outdated" {
			items = append(items, it)
		}
	}
	if len(items) != 1 {
		t.Fatalf("Attention has %d worker_outdated items, want 1", len(items))
	}
	mustEqual(t, "worker_outdated's message", items[0].str("message"), "The worker of vm-3 ("+old+") is older than the master, "+
		s.cfg.version+": what newer workers send, such as the services' ports and networks, may be unknown until worker-install "+
		"installs the master's version.")
	mustEqual(t, "worker_outdated's command", items[0].str("command"),
		"labctl run worker-install --builtin --follow --project "+s.id(t, "project", "e2e"))
	mustEqual(t, "worker_outdated's permission", items[0].str("permission"), "playbook_runs.execute")

	// The item's command installs the master's version on vm-3, whose
	// worker keeps its ID, and the item goes.
	s.lab2(t, maintainer, 0, "run", "worker-install", "--builtin", "--follow")
	ws := s.waitWorkers(t, maintainer, time.Minute, "vm-1", "vm-2", "vm-3")
	for name, w := range ws {
		mustEqual(t, name+"'s worker's version after worker-install", w.str("worker_version"), s.cfg.version)
	}
	mustEqual(t, "vm-3's worker after worker-install", ws["vm-3"].str("id"), s.id(t, "worker", "vm-3"))
	for _, it := range toObjs(s.labObj(t, maintainer, "inventory").get("attention.items")) {
		if it.str("code") == "worker_outdated" {
			t.Fatalf("Attention still has worker_outdated: %s", it.str("message"))
		}
	}
}

// sortedLines returns the lines of s, trimmed and sorted.
func sortedLines(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// networkChecks: swarm-cluster checks the paths between the servers before
// it changes the swarm, shows why a join failed without its token, and
// resets a server left in a failed join (RUN-06). It ends with the swarm
// formed of vm-1, vm-2 and vm-3.
func (s *suite) networkChecks(t *testing.T, operator *user) {
	t.Helper()
	states := func() string {
		var out []string
		for n := 1; n <= 3; n++ {
			out = append(out, strings.TrimSpace(s.vm(t, n, "docker", "info", "--format", "{{.Swarm.LocalNodeState}}")))
		}
		return strings.Join(out, " ")
	}
	noToken := func(what string, res result) {
		t.Helper()
		if strings.Contains(res.stdout+res.stderr, "SWMTKN-") {
			t.Fatalf("%s: the output holds a join token", what)
		}
	}

	// A path blocked: vm-2 drops 7946/udp. The run and its dry run fail
	// before docker swarm init, naming the path, and nothing changes.
	s.vm(t, 2, "iptables", "-I", "INPUT", "-p", "udp", "--dport", "7946", "-j", "DROP")
	for _, args := range [][]string{{"run", "swarm-cluster", "--builtin", "--follow"},
		{"run", "swarm-cluster", "--builtin", "--check", "--follow"}} {
		res := s.lab2(t, operator, 1, args...)
		noToken(strings.Join(args, " "), res)
		mustContain(t, strings.Join(args, " ")+": the blocked path", res.stdout, "The network blocks what Swarm needs",
			"to vm-2 ("+s.vmAddress(t, 2)+") 7946/udp: no datagram arrived")
		if strings.Contains(res.stdout, "TASK [Start the swarm on the leader]") {
			t.Fatalf("%s: the run reached the swarm's start", strings.Join(args, " "))
		}
		mustEqual(t, "the swarm states after "+strings.Join(args, " "), states(), "inactive inactive inactive")
	}
	s.vm(t, 2, "iptables", "-D", "INPUT", "-p", "udp", "--dport", "7946", "-j", "DROP")

	// A join that fails: once the network check passed and the swarm
	// starts, vm-1 drops vm-3's 2377/tcp. The run says why, without the
	// token, and leaves vm-3 pending.
	rule := []string{"INPUT", "-p", "tcp", "--dport", "2377", "-s", s.vmAddress(t, 3), "-j", "DROP"}
	b := s.start(t, call{user: operator, args: []string{"run", "swarm-cluster", "--builtin", "--follow"}, want: 1}, false)
	b.waitLine(t, 3*time.Minute, regexp.MustCompile(`TASK \[Start the swarm on the leader\]`))
	s.vm(t, 1, append([]string{"iptables", "-I"}, rule...)...)
	res := b.wait(t, 5*time.Minute)
	noToken("the run whose join fails", res)
	mustContain(t, "the failed join", res.stdout, "vm-3 couldn't join the swarm of vm-1 at "+s.vmAddress(t, 1)+
		":2377: docker swarm join exited with 1:", "reset_failed_joins true")
	vm3 := strings.TrimSpace(s.vm(t, 3, "docker", "info", "--format", "{{.Swarm.LocalNodeState}}"))
	if vm3 != "pending" && vm3 != "error" {
		t.Fatalf("vm-3's swarm state after the failed join: %s", vm3)
	}

	// Without reset_failed_joins, vm-3 is refused, by name; with it, it's
	// reset, and joins.
	res = s.lab2(t, operator, 1, "run", "swarm-cluster", "--builtin", "--follow")
	noToken("the run that refuses vm-3", res)
	mustContain(t, "the refusal of vm-3", res.stdout, "vm-3: left in a failed join. Run swarm-cluster again with "+
		"reset_failed_joins true")
	s.vm(t, 1, append([]string{"iptables", "-D"}, rule...)...)
	res = s.run(t, call{user: operator, args: []string{"run", "swarm-cluster", "--builtin", "--follow", "--extra-vars-file", "-"},
		stdin: []byte(`{"reset_failed_joins": true}`)})
	noToken("the run that resets vm-3", res)
	mustEqual(t, "the swarm states once vm-3 was reset", states(), "active active active")
}
