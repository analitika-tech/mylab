//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// areaServerContainers: the containers of a bare-metal project's servers
// (P45). vm-4, whose Docker is in no swarm and which leaves e2e-b first,
// unless the clean-up took it out already, runs a Compose project and a
// stopped container. worker-install gives its worker
// access to Docker, and doesn't with manage_containers off, when the list
// says why it has none. Each role does what it may, and no other project
// reaches the server's containers.
func areaServerContainers(t *testing.T, s *suite) {
	admin, operator, viewer := s.user(t, "admin"), s.user(t, "operator"), s.user(t, "viewer")
	const name, other = "e2e-containers", "e2e-containers-other"
	// in names the project after the command's two words, before any --.
	in := func(args ...string) []string {
		return slices.Concat(args[:2], []string{"--project", name}, args[2:])
	}

	// Without the clean-up, as on a pull request, e2e-b still has vm-4.
	projects := s.labObj(t, admin, "project", "list", "--limit", "200").items()
	if find(projects, "name", "e2e-b") != nil &&
		find(s.labObj(t, admin, "server", "list", "--project", "e2e-b").items(), "name", "vm-4") != nil {
		s.lab(t, admin, "server", "delete", "vm-4", "--project", "e2e-b")
	}

	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-4", password, "sh", "-c", "docker login registry:5000 --username lab --password-stdin >/dev/null 2>&1")
	s.vm(t, 4, "docker", "pull", "--quiet", "registry:5000/busybox:1.38.0")
	s.vm(t, 4, "docker", "logout", "registry:5000")
	s.shIn(t, "vm-4", []byte(serverComposeFile), "sh", "-c",
		"mkdir -p /srv/shop && cat > /srv/shop/compose.yaml && docker compose -f /srv/shop/compose.yaml up -d 2>&1")
	if out, errOut, code := s.shCode(t, "vm-4", "docker", "run", "--name", "backup", "registry:5000/busybox:1.38.0", "sh", "-c",
		"echo backup done; exit 3"); code != 3 {
		t.Fatalf("docker run backup exited with %d: %s%s", code, out, errOut)
	}

	for _, p := range []string{name, other} {
		s.labObj(t, admin, "project", "create", p, "--cluster-type", "bare-metal")
	}
	s.lab(t, admin, "member", "set", operator.Email, "--role", "operator", "--project", name)
	s.lab(t, admin, "member", "set", viewer.Email, "--role", "viewer", "--project", name)
	s.trustSuiteCA(t, 4)
	s.authorize(t, 4, s.labObj(t, admin, "ssh-key", "create", name, "--generate", "--project", name).str("public_key"))
	key := strings.Fields(s.vm(t, 4, "ssh-keygen", "-lf", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if len(key) < 2 {
		t.Fatalf("vm-4's host key: %q", key)
	}
	server := s.labObj(t, admin, "server", "create", "vm-4", "--address", s.vmAddress(t, 4), "--ssh-user", "root",
		"--ssh-key", name, "--expected-host-key-fingerprint", key[1], "--project", name).str("id")

	// Without a worker, then without the access, the list says why it has no
	// containers; with the access, which is the default, it has them.
	list := []string{"container", "list", "--project", name}
	r := s.labExit(t, viewer, 3, list...)
	mustContain(t, "container list without a worker", r.stderr, "vm-4: worker_missing")
	s.run(t, call{user: admin, args: []string{"run", "worker-install", "--builtin", "--extra-vars-file", "-", "--follow", "--project", name},
		stdin: []byte("manage_containers: false\n")})
	r = s.labExit(t, viewer, 3, list...)
	mustContain(t, "container list without the access", r.stderr, "vm-4: docker_access_off")
	s.lab(t, admin, "run", "worker-install", "--builtin", "--follow", "--project", name)
	waitFor(t, 90*time.Second, "vm-4's containers", func() (bool, string) {
		servers := toObjs(s.labObj(t, viewer, list...).get("servers"))
		return len(servers) == 1 && servers[0].get("error") == nil, "vm-4 hasn't answered yet"
	})

	mustContain(t, "container list", s.lab(t, viewer, list...), "shop-ticker-1", "backup", "exited")
	if all := s.lab(t, viewer, append(list, "-o", "json")...); strings.Contains(all, "e2e-never-shown") {
		t.Fatalf("container list shows an environment variable: %s", all)
	}
	shop := s.labObj(t, viewer, append(list, "--compose-project", "shop")...).items()
	if len(shop) != 1 || shop[0].str("name") != "shop-ticker-1" || shop[0].str("server.name") != "vm-4" {
		t.Fatalf("the Compose project shop's containers: %v", shop)
	}
	ticker := s.labObj(t, viewer, in("container", "get", "shop-ticker-1")...)
	mustEqual(t, "shop-ticker-1's service", ticker.str("compose.service"), "ticker")
	mustEqual(t, "backup's exit code", s.labObj(t, viewer, in("container", "get", "backup")...).str("exit_code"), "3")

	// The logs.
	mustEqual(t, "a stopped container's logs", s.lab(t, operator, in("container", "logs", "backup")...), "backup done\n")
	mustContain(t, "container logs --download", s.lab(t, operator, in("container", "logs", "shop-ticker-1", "--download")...), "tick ")
	b := s.start(t, call{user: operator, args: in("container", "logs", "shop-ticker-1", "--follow", "--tail", "0"), want: 130}, false)
	b.waitLine(t, 15*time.Second, regexp.MustCompile(`^tick \d+$`))
	b.interrupt()
	b.wait(t, 30*time.Second)

	// A session, and its record.
	mustEqual(t, "container exec hostname", s.lab(t, operator, in("container", "exec", "shop-ticker-1", "--", "hostname")...),
		ticker.str("id")[:12]+"\n")
	s.lab2(t, operator, 7, in("container", "exec", "shop-ticker-1", "--", "sh", "-c", "exit 7")...)
	sessions := s.labObj(t, operator, in("container-session", "list")...).items()
	if len(sessions) != 2 || sessions[0].str("container.id") != ticker.str("id") {
		t.Fatalf("the container sessions: %v", sessions)
	}

	// A restart, never of a stopped container.
	after := s.labObj(t, operator, in("container", "restart", "shop-ticker-1")...)
	if after.str("id") != ticker.str("id") || after.str("started_at") == ticker.str("started_at") {
		t.Fatalf("the restarted container: %v, before %v", after, ticker)
	}
	s.labRefused(t, operator, "container_not_running", in("container", "restart", "backup")...)
	s.labRefused(t, operator, "container_not_running", in("container", "exec", "backup", "--", "true")...)
	events := s.labObj(t, admin, in("audit", "list", "--action", "container.restarted")...).items()
	if len(events) != 1 || events[0].str("target.id") != ticker.str("id") {
		t.Fatalf("the restarts in the audit log: %v", events)
	}

	// A viewer sees the containers, and no more; another project, nothing.
	s.labRefused(t, viewer, "permission_denied", in("container", "logs", "shop-ticker-1")...)
	s.labRefused(t, viewer, "permission_denied", in("container", "restart", "shop-ticker-1")...)
	s.labRefused(t, viewer, "permission_denied", in("container", "exec", "shop-ticker-1", "--", "true")...)
	s.api(t, apiCall{user: admin, method: "POST", want: 404, code: "server_not_found",
		path: "/api/v1/projects/" + s.labObj(t, admin, "project", "get", other).str("id") + "/servers/" + server +
			"/containers/" + ticker.str("id") + "/restart"})

	s.vm(t, 4, "docker", "compose", "-f", "/srv/shop/compose.yaml", "down")
	s.vm(t, 4, "docker", "container", "rm", "backup")
	s.lab(t, admin, "server", "delete", "vm-4", "--project", name)
	for _, p := range []string{name, other} {
		s.lab(t, admin, "project", "delete", p, "--confirm", p)
	}
}

// serverComposeFile is the Compose project that vm-4 runs, with a variable
// that mylab never shows.
const serverComposeFile = `name: shop
services:
  ticker:
    image: registry:5000/busybox:1.38.0
    command: ["sh", "-c", "i=0; while :; do i=$$((i+1)); echo tick $$i; sleep 1; done"]
    init: true
    environment: {SHOP_SECRET: e2e-never-shown}
`
