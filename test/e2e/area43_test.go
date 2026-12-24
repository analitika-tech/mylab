//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// trustSuiteCA adds the suite's CA to vm-N's trust store, which the
// worker's connection to https://mylab.test needs, as alab's add-server.sh
// does on a real VM. The dev lab serves plain HTTP, and has no CA.
func (s *suite) trustSuiteCA(t *testing.T, n int) {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "ca.crt"))
	if os.IsNotExist(err) && s.cfg.lab {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, fmt.Sprintf("vm-%d", n), ca, "sh", "-c",
		"cat > /usr/local/share/ca-certificates/mylab-e2e.crt && update-ca-certificates >/dev/null")
}

// attentionCodes returns the codes of the inventory's attention items, each
// with the name of what it's about, as code:name.
func attentionCodes(inv obj) []string {
	var out []string
	for _, it := range toObjs(inv.get("attention.items")) {
		out = append(out, it.str("code")+":"+it.str("resource.name"))
	}
	return out
}

// areaDatabaseServers: a database server, vm-7, without a container runtime,
// in no cluster (RES-09). In a project of its own, it gets its worker, and
// the inventory never expects a cluster of it; the cluster's built-in
// refuses it. In e2e, beside the swarm, swarm-cluster forms the swarm of the
// other servers alone, and the viewer may see its role, not change it.
func areaDatabaseServers(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	db := []string{"--project", "e2e-db"}
	lab := func(want int, args ...string) result {
		t.Helper()
		return s.lab2(t, admin, want, append(args, db...)...)
	}

	if _, _, code := s.shCode(t, "vm-7", "sh", "-c", "command -v docker || test -e /var/run/docker.sock"); code == 0 {
		t.Fatal("vm-7 has Docker: the suite's database server has none")
	}
	s.trustSuiteCA(t, 7)

	// A project of its own, whose one server is a database server.
	p := s.labObj(t, admin, "project", "create", "e2e-db", "--description", "The end-to-end suite's database server")
	s.setID("project", "e2e-db", p.str("id"))
	key := s.labObj(t, admin, append([]string{"ssh-key", "create", "e2e-db", "--generate"}, db...)...).str("public_key")
	s.authorize(t, 7, key)
	srv := s.labObj(t, admin, append([]string{"server", "create", "vm-7", "--address", s.vmAddress(t, 7), "--ssh-user", "root",
		"--ssh-key", "e2e-db", "--cluster-role", "database", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 7)}, db...)...)
	mustEqual(t, "server create vm-7: its cluster role", srv.str("cluster_role"), "database")
	listed := s.labObj(t, admin, append([]string{"server", "list", "--cluster-role", "database"}, db...)...).items()
	mustEqual(t, "server list --cluster-role database", strings.Join(names(listed, "name"), " "), "vm-7")

	// Its worker, which needs no container runtime.
	res := lab(0, "run", "worker-install", "--builtin", "--follow")
	mustContain(t, "worker-install's output on vm-7", res.stdout, "vm-7: connected, worker "+s.cfg.version)
	waitFor(t, time.Minute, "vm-7's worker connected", func() (bool, string) {
		w := s.activeWorkers(t, admin, db...)["vm-7"]
		return w != nil && w.str("connected") == "true", fmt.Sprint(w)
	})

	// The inventory expects no cluster of a database server: the cluster
	// doesn't answer, as there's none, and that's no item.
	inv := s.labObj(t, admin, append([]string{"inventory"}, db...)...)
	mustEqual(t, "vm-7 in e2e-db's inventory", find(toObjs(inv.get("servers.items")), "name", "vm-7").str("cluster_role"), "database")
	if codes := attentionCodes(inv); len(codes) != 0 {
		t.Errorf("e2e-db's attention: %v, want none", codes)
	}
	if strings.Contains(fmt.Sprint(inv.get("attention")), "swarm-cluster") {
		t.Errorf("e2e-db's attention suggests swarm-cluster: %v", inv.get("attention"))
	}

	// The cluster's built-in never targets it, named or not.
	res = s.labRefused(t, admin, "database_server", append([]string{"run", "swarm-cluster", "--builtin", "--server", "vm-7"}, db...)...)
	mustContain(t, "swarm-cluster on vm-7", res.stderr, "vm-7 is a database server, in no cluster")
	res = s.labRefused(t, admin, "database_server", append([]string{"run", "swarm-cluster", "--builtin"}, db...)...)
	mustContain(t, "swarm-cluster in e2e-db", res.stderr, "the project's servers are all database servers")

	lab(0, "server", "delete", "vm-7")
	lab(0, "project", "delete", "e2e-db", "--confirm", "e2e-db")

	// Beside e2e's swarm: the maintainer adds it, the viewer sees its role,
	// and may not change it.
	s.authorize(t, 7, s.labObj(t, maintainer, "ssh-key", "get", "e2e").str("public_key"))
	srv = s.labObj(t, maintainer, "server", "create", "vm-7", "--address", s.vmAddress(t, 7), "--ssh-user", "root",
		"--ssh-key", "e2e", "--cluster-role", "database", "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, 7))
	s.setID("server", "vm-7", srv.str("id"))
	mustEqual(t, "server get vm-7, as the viewer", s.labObj(t, viewer, "server", "get", "vm-7").str("cluster_role"), "database")
	s.labRefused(t, viewer, "permission_denied", "server", "update", "vm-7", "--cluster-role", "manager")
	s.labRefused(t, viewer, "permission_denied", "server", "create", "vm-9", "--address", "10.0.0.9", "--ssh-user", "root",
		"--ssh-key", "e2e", "--cluster-role", "database")

	// The operator forms the swarm of the cluster's servers alone.
	res = s.labRefused(t, operator, "database_server", "run", "swarm-cluster", "--builtin", "--server", "vm-1", "--server", "vm-7")
	mustContain(t, "swarm-cluster on vm-1 and vm-7", res.stderr, "vm-7 is a database server, in no cluster")
	res = s.lab2(t, operator, 0, "run", "swarm-cluster", "--builtin", "--follow")
	m := runStarted.FindStringSubmatch(res.stderr)
	if m == nil {
		t.Fatalf("labctl run named no run: %s", res.stderr)
	}
	run := s.labObj(t, operator, "playbook-run", "get", m[1])
	var cluster []string
	for _, name := range []string{"vm-1", "vm-2", "vm-3"} {
		cluster = append(cluster, s.id(t, "server", name))
	}
	slices.Sort(cluster)
	got := run.strs("server_ids")
	slices.Sort(got)
	mustEqual(t, "swarm-cluster's servers", strings.Join(got, " "), strings.Join(cluster, " "))
	if strings.Contains(res.stdout, "vm-7") {
		t.Errorf("swarm-cluster's output names vm-7:\n%s", res.stdout)
	}
	for _, n := range s.labObj(t, operator, "node", "list").items() {
		if n.str("hostname") == "vm-7" || n.str("server.name") == "vm-7" {
			t.Errorf("node list has vm-7: %v", n)
		}
	}
	if _, _, code := s.shCode(t, "vm-7", "sh", "-c", "command -v docker"); code == 0 {
		t.Error("swarm-cluster installed Docker on vm-7")
	}

	// The inventory asks for its worker, and never for a node.
	for _, c := range attentionCodes(s.labObj(t, maintainer, "inventory")) {
		if strings.HasSuffix(c, ":vm-7") && c != "worker_missing:vm-7" {
			t.Errorf("e2e's attention has %s", c)
		}
	}

	s.lab(t, maintainer, "server", "delete", "vm-7")
}
