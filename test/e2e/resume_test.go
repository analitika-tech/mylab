//go:build e2e

package e2e

import (
	"os"
	"testing"
	"time"
)

// TestE2EResume isn't an area: test/e2e/snapshot.sh runs it once the
// environment's VMs started again, after it took a snapshot of the setup's
// state, or restored one (E2E_RESTORED=1). It waits until the workers and the
// Swarm are back, as area 14 left them.
//
// The snapshot is of an earlier commit: the labctl and the workers that it
// holds are replaced with the ones that the master under test serves, as a
// user's are after an upgrade, by area 1, which notes the new version's
// checksums too, and by worker-install.
func TestE2EResume(t *testing.T) {
	s := newSuite(t)
	s.copyTestdata(t)
	s.step = "resume"
	defer s.saveState(t)
	maintainer := s.user(t, "maintainer")
	restored := os.Getenv("E2E_RESTORED") == "1"
	if restored {
		areaInstall(t, s)
	}

	servers := []string{"vm-1", "vm-2", "vm-3"}
	s.waitWorkers(t, maintainer, 2*time.Minute, servers...)
	waitFor(t, 2*time.Minute, "the swarm's three nodes ready", func() (bool, string) {
		r := s.run(t, call{user: maintainer, args: []string{"cluster", "get", "-o", "json"}, poll: true})
		if r.exit != 0 {
			return false, r.stderr
		}
		return r.obj(t).str("nodes.ready") == "3", r.stdout
	})
	if !restored {
		return
	}
	s.lab2(t, maintainer, 0, "run", "worker-install", "--builtin", "--follow")
	for name, w := range s.waitWorkers(t, maintainer, time.Minute, servers...) {
		mustEqual(t, name+"'s worker's version", w.str("worker_version"), s.cfg.version)
		mustEqual(t, name+"'s Docker", w.str("facts.docker.state"), "ready")
		mustEqual(t, name+"'s worker", w.str("id"), s.id(t, "worker", name))
	}
}
