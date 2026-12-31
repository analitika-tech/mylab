//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// areaProjectTypes: the project types without a cluster, bare-metal and
// database (P44): each is created formed, never connected, and never changes
// its type; what belongs to a cluster refuses it, and so do the built-ins
// that form one, before a run starts; and its inventory expects no cluster.
// A database project's server is a database server, whatever creates it. In
// the bare-metal project, worker-install runs on vm-7, whose worker
// connects; area 45 runs it, and postgres-server, in a database project.
func areaProjectTypes(t *testing.T, s *suite) {
	admin := s.user(t, "admin")

	for _, typ := range []string{"bare-metal", "database"} {
		name := "e2e-" + typ
		in := []string{"--project", name}
		p := s.labObj(t, admin, "project", "create", name, "--cluster-type", typ, "--description", "The end-to-end suite's "+typ+" project")
		s.setID("project", name, p.str("id"))
		mustEqual(t, name+"'s cluster_type", p.str("cluster_type"), typ)
		mustEqual(t, name+"'s cluster_source", p.str("cluster_source"), "formed")
		mustContain(t, "project get "+name, s.lab(t, admin, "project", "get", name), typ, "formed")
		s.labRefused(t, admin, "validation_failed", "project", "create", name+"-ext", "--cluster-type", typ, "--cluster-source", "connected")

		// What belongs to one type of cluster, and what serves both.
		for _, args := range [][]string{
			{"stack", "list"}, {"service", "list"}, {"cluster", "stacks"}, {"namespace", "list"}, {"resource", "list"},
			{"cluster", "get"}, {"node", "list"},
		} {
			r := s.labRefused(t, admin, "cluster_type_mismatch", append(args, in...)...)
			mustContain(t, "labctl "+strings.Join(args, " ")+" in "+name, r.stderr, "is "+typ)
		}
		for _, builtin := range []string{"swarm-cluster", "k3s-cluster"} {
			s.labRefused(t, admin, "builtin_cluster_type_mismatch", append([]string{"run", builtin, "--builtin"}, in...)...)
		}
		if runs := s.labObj(t, admin, append([]string{"playbook-run", "list"}, in...)...).items(); len(runs) != 0 {
			t.Errorf("%s has runs of the refused built-ins: %v", name, runs)
		}

		// Without a server, that's the one item, and nothing is a cluster's.
		inv := s.labObj(t, admin, append([]string{"inventory"}, in...)...)
		mustEqual(t, name+"'s attention", strings.Join(attentionCodes(inv), " "), "no_servers:")
		mustEqual(t, name+"'s inventory's cluster", inv.str("cluster.status"), "not_applicable")
	}

	// The type never changes, to one of these or from it: labctl project
	// update has no flag for it, so the API is asked.
	for name, typ := range map[string]string{"e2e-bare-metal": "swarm", "e2e-database": "bare-metal", "e2e": "database"} {
		s.api(t, apiCall{user: admin, method: http.MethodPatch, path: "/api/v1/projects/" + s.id(t, "project", name),
			body: map[string]string{"cluster_type": typ}, want: http.StatusUnprocessableEntity, code: "cluster_type_immutable"})
	}

	// A database project's server gets the role database without one, and no
	// other, on create or later.
	db := []string{"--project", "e2e-database"}
	// Read on vm-7 itself: area 45's firewall there lets SSH in from the
	// master alone, so vm-1 can't ask for the key.
	key := strings.Fields(s.vm(t, 7, "ssh-keygen", "-lf", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if len(key) < 2 {
		t.Fatalf("vm-7's host key: %q", key)
	}
	fingerprint := key[1]
	s.trustSuiteCA(t, 7)
	s.authorize(t, 7, s.labObj(t, admin, append([]string{"ssh-key", "create", "e2e-database", "--generate"}, db...)...).str("public_key"))
	create := append([]string{"server", "create", "vm-7", "--address", s.vmAddress(t, 7), "--ssh-user", "root",
		"--ssh-key", "e2e-database", "--expected-host-key-fingerprint", fingerprint}, db...)
	for _, role := range []string{"manager", "worker"} {
		r := s.labRefused(t, admin, "validation_failed", append(slices.Clip(create), "--cluster-role", role)...)
		mustContain(t, "server create --cluster-role "+role+" in e2e-database", r.stderr, "database")
	}
	mustEqual(t, "a database project's server's role", s.labObj(t, admin, create...).str("cluster_role"), "database")
	s.labRefused(t, admin, "validation_failed", append([]string{"server", "update", "vm-7", "--cluster-role", "worker"}, db...)...)
	s.lab(t, admin, append([]string{"server", "delete", "vm-7"}, db...)...)

	// The bare-metal project's server gets its worker, and is expected in no
	// cluster.
	in := []string{"--project", "e2e-bare-metal"}
	s.authorize(t, 7, s.labObj(t, admin, append([]string{"ssh-key", "create", "e2e-bare-metal", "--generate"}, in...)...).str("public_key"))
	s.labObj(t, admin, append([]string{"server", "create", "vm-7", "--address", s.vmAddress(t, 7), "--ssh-user", "root",
		"--ssh-key", "e2e-bare-metal", "--expected-host-key-fingerprint", fingerprint}, in...)...)
	mustContain(t, "worker-install's output on vm-7", s.lab(t, admin, append([]string{"run", "worker-install", "--builtin", "--follow"}, in...)...),
		"vm-7: connected, worker "+s.cfg.version)
	waitFor(t, time.Minute, "vm-7's worker connected", func() (bool, string) {
		w := s.activeWorkers(t, admin, in...)["vm-7"]
		return w != nil && w.str("connected") == "true", fmt.Sprint(w)
	})
	// Its overview streams the server's metrics, without a cluster, which the
	// web UI's overview page shows.
	waitFor(t, time.Minute, "vm-7's vitals in e2e-bare-metal's overview", func() (bool, string) {
		o := s.sseFirst(t, admin, "/api/v1/projects/"+s.id(t, "project", "e2e-bare-metal")+"/monitoring")
		mustEqual(t, "e2e-bare-metal's overview's type", o.str("cluster_type"), "bare-metal")
		w := find(toObjs(o.get("workers")), "server.name", "vm-7")
		return w != nil && w.get("vitals.cpu") != nil && w.get("vitals.memory") != nil, fmt.Sprint(o)
	})
	mustContain(t, "labctl cluster watch in e2e-bare-metal", s.lab(t, admin, append([]string{"cluster", "watch", "--count", "1"}, in...)...),
		"bare-metal: 1 of 1 workers connected")
	inv := s.labObj(t, admin, append([]string{"inventory"}, in...)...)
	mustEqual(t, "vm-7 in e2e-bare-metal's inventory", find(toObjs(inv.get("servers.items")), "name", "vm-7").str("name"), "vm-7")
	if codes := attentionCodes(inv); len(codes) != 0 {
		t.Errorf("e2e-bare-metal's attention: %v, want none", codes)
	}

	s.lab(t, admin, append([]string{"server", "delete", "vm-7"}, in...)...)
	for _, name := range []string{"e2e-bare-metal", "e2e-database"} {
		s.lab(t, admin, "project", "delete", name, "--confirm", name)
	}
}
