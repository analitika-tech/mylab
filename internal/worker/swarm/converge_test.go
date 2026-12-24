package swarm_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
)

// The output of docker stack deploy --detach=false for a global service in
// a rolling update: it counts only the nodes that run the new task, and
// so converges after the first one (DEP-08).
var convergedEarly = []string{"Updating service hello_web (id: x)", "overall progress: 1 out of 1 tasks",
	"verify: Service hello_web converged"}

// globalWeb adds hello_web, a global service on three nodes, whose
// updates roll as r says, with the current revision's config, and returns
// its ID.
func globalWeb(e *swarmtest.Engine, r swarmtest.Rollout) string {
	r.Nodes = 3
	return e.AddService(swarmtest.Service{Name: "hello_web", Stack: "hello", Global: true, Rollout: r,
		Configs: []string{"hello_app_000000000002"}})
}

// inOrder reports whether out has the lines, in that order.
func inOrder(out string, lines ...string) bool {
	at := 0
	for _, l := range lines {
		i := strings.Index(out[at:], l)
		if i < 0 {
			return false
		}
		at += i + len(l)
	}
	return true
}

// A deploy of a global service on three nodes, whose update's delay is
// longer than the CLI's monitor period, ends only once the update has
// rolled over all three, and the CLI's early "converged" doesn't end it:
// a line says each change of the update's state, not one a second. The
// objects of older revisions are removed after that.
func TestDeployWaitsForEveryNode(t *testing.T) {
	const every = 400 * time.Millisecond
	d := newDeployer(t, script{Lines: convergedEarly})
	id := globalWeb(d.engine, swarmtest.Rollout{Every: every})
	writeUpdates(t, d, []updates{{ID: id}})
	seed(d.engine)
	start := time.Now()
	out, end, err := drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v: %q", end, err, out)
	}
	if n := d.engine.Rolled(id); n != 3 {
		t.Errorf("the deploy ended when %d of the 3 nodes ran the new task", n)
	}
	if took := time.Since(start); took < 3*every {
		t.Errorf("the deploy took %v, less than the update's %v", took, 3*every)
	}
	if !inOrder(out, "verify: Service hello_web converged\n", "hello_web: updating\n", "hello_web: completed\n",
		"Removed the config hello_app_000000000001") {
		t.Errorf("the output is %q", out)
	}
	if strings.Count(out, "hello_web: updating") != 1 {
		t.Errorf("the output says the same state twice: %q", out)
	}
}

// The same deploy fails, with Swarm's message, when the update pauses on
// the second node, or rolls back there, once the rollback has ended; and
// removes nothing, so that a rollback finds the older revisions' objects.
func TestDeployFailsWhenTheUpdateStops(t *testing.T) {
	for name, c := range map[string]struct {
		rollout swarmtest.Rollout
		rolled  int
		lines   []string
		message []string
	}{
		"paused": {
			rollout: swarmtest.Rollout{Every: 300 * time.Millisecond, PauseAt: 2}, rolled: 1,
			lines: []string{"hello_web: updating\n", "hello_web: paused: update paused due to failure or early termination of task"},
			message: []string{"the update of the service hello_web didn't complete: paused: update paused due to failure",
				"of task svc"},
		},
		"rolled back": {
			rollout: swarmtest.Rollout{Every: 500 * time.Millisecond, RollbackAt: 2}, rolled: 0,
			lines: []string{"hello_web: updating\n", "hello_web: rollback_started: update rolled back due to failure",
				"hello_web: rollback_completed: rollback completed\n"},
			message: []string{"didn't complete: rollback_completed: update rolled back due to failure",
				"; rollback completed"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDeployer(t, script{Lines: convergedEarly})
			id := globalWeb(d.engine, c.rollout)
			writeUpdates(t, d, []updates{{ID: id}})
			seed(d.engine)
			out, end, err := drain(d.open(timeout(t), objectsRequest()))
			checkCode(t, "the deploy", err, protocol.CodeDockerError)
			for _, m := range c.message {
				if !strings.Contains(err.Error(), m) {
					t.Errorf("the error %q doesn't say %q", err, m)
				}
			}
			if !inOrder(out, c.lines...) {
				t.Errorf("the output is %q", out)
			}
			if n := d.engine.Rolled(id); n != c.rolled {
				t.Errorf("%d nodes run the new task", n)
			}
			if len(end.RemovedObjects) != 0 || strings.Contains(out, "Removed the") {
				t.Errorf("the deploy removed %v: %q", end.RemovedObjects, out)
			}
			if got := objectNames(d.engine.Objects("config")); !slices.Contains(got, "hello_app_000000000001") {
				t.Errorf("the older revision's config is gone: %v", got)
			}
		})
	}
}

// A deploy that changes no service's task template starts no update, and
// ends after one read of the stack's services; so does one whose service
// has an update that started before the deploy did, and still rolls.
func TestDeployWithoutChangesEndsQuickly(t *testing.T) {
	for name, older := range map[string]bool{"no update": false, "an older update": true} {
		t.Run(name, func(t *testing.T) {
			d := newDeployer(t, script{Lines: convergedEarly})
			web := globalWeb(d.engine, swarmtest.Rollout{Every: time.Hour})
			other := d.engine.AddService(swarmtest.Service{Name: "hello_worker", Stack: "hello",
				Rollout: swarmtest.Rollout{Nodes: 1, Every: time.Hour}})
			ups := []updates{{ID: web, Same: true}}
			if older {
				// hello_worker, which the deploy doesn't change, is still
				// updating since before the deploy.
				d.engine.StartUpdate(other)
			} else {
				ups = append(ups, updates{ID: other, Same: true})
			}
			writeUpdates(t, d, ups)
			out, end, err := drain(d.open(timeout(t), protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"}))
			if err != nil || end.ExitCode != 0 {
				t.Fatalf("the deploy ended with %+v, %v: %q", end, err, out)
			}
			if strings.Contains(out, "updating") {
				t.Errorf("the output is %q", out)
			}
			// One read before the deploy, one by the wait, and one by the
			// cleanup, of the previous specs.
			if n := countCalls(d.engine, "/services"); n != 3 {
				t.Errorf("the services were listed %d times: %q", n, d.engine.Calls())
			}
		})
	}
}

// The deploy's deadline covers the wait: 2 s before it, the deploy ends
// with its own deadline_exceeded, which names the service still updating,
// as its output does.
func TestDeployTimeoutCoversTheWait(t *testing.T) {
	// The deploy's margin, which the wait keeps when it starts more than
	// twice that before the deadline.
	const margin = 2 * time.Second
	// The wait starts once docker stack deploy has exited, which a loaded
	// machine may need a longer deadline for (#202).
	withRoom(t, 5*time.Second, func(timeout time.Duration) string {
		d := newDeployer(t, script{Lines: convergedEarly})
		id := globalWeb(d.engine, swarmtest.Rollout{Every: time.Hour})
		writeUpdates(t, d, []updates{{ID: id}})
		deadline := time.Now().Add(timeout)
		ctx, cancel := context.WithDeadline(t.Context(), deadline)
		defer cancel()
		out, _, err := drain(d.open(ctx, protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"}))
		left := time.Until(deadline)
		pe, ok := errors.AsType[*protocol.Error](err)
		if !ok || pe.Code != protocol.CodeDeadlineExceeded {
			t.Fatalf("the deploy ended with %v", err)
		}
		var done bool
		if !strings.Contains(pe.Message, "still updating, which may still roll: hello_web") {
			if !d.recorded("done.json", &done) {
				return "docker stack deploy hadn't exited at the deadline"
			}
			return fmt.Sprintf("the deploy ended with %v", err)
		}
		// The worker's deadline is the request's timeout from when it got
		// it, which isn't before ours.
		if left > margin {
			t.Errorf("the deploy ended %v before its deadline, more than its margin of %v", left, margin)
		}
		if !strings.HasSuffix(out, "hello_web: updating\nStill updating at the deadline: hello_web\n") {
			t.Errorf("the output is %q", out)
		}
		return ""
	})
}

// The cleanup keeps the configs and secrets of older revisions that a
// service's previous spec uses, which Swarm would let it remove, and a
// rollback needs; the next deploy, after which no previous spec uses them,
// removes them.
func TestCleanupKeepsThePreviousSpecsObjects(t *testing.T) {
	d := newDeployer(t, script{Lines: []string{"Updating service hello_web"}})
	id := d.engine.AddService(swarmtest.Service{Name: "hello_web", Stack: "hello", Rollout: swarmtest.Rollout{Nodes: 1},
		Configs: []string{"hello_app_000000000001"}, Secrets: []string{"hello_pw_00000000000a"}})
	seed(d.engine)
	writeUpdates(t, d, []updates{{ID: id, Configs: []string{"hello_app_000000000002", "hello_banner_000000000001"},
		Secrets: []string{"hello_pw_00000000000c"}}})
	out, end, err := drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v: %q", end, err, out)
	}
	if len(end.RemovedObjects) != 0 {
		t.Errorf("the deploy removed %v", end.RemovedObjects)
	}
	for _, kept := range []string{"Kept the config hello_app_000000000001, of an older revision: the previous spec of the " +
		"service hello_web uses it", "Kept the secret hello_pw_00000000000a"} {
		if !strings.Contains(out, kept) {
			t.Errorf("the output doesn't say %q: %q", kept, out)
		}
	}

	// The next deploy of the same revision: the previous spec is now the
	// revision's.
	writeUpdates(t, d, []updates{{ID: id, Same: true}})
	out, end, err = drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the second deploy ended with %+v, %v: %q", end, err, out)
	}
	want := []protocol.RemovedObject{{Kind: "config", Name: "hello_app_000000000001"}, {Kind: "secret", Name: "hello_pw_00000000000a"}}
	if !slices.Equal(end.RemovedObjects, want) {
		t.Errorf("the second deploy removed %v, want %v: %q", end.RemovedObjects, want, out)
	}
}

// writeUpdates changes the fake's script: the services' updates that it
// makes.
func writeUpdates(t *testing.T, d *deployer, u []updates) {
	t.Helper()
	d.setScript(func(s *script) { s.Updates = u })
}

// countCalls counts the engine's requests to the path.
func countCalls(e *swarmtest.Engine, path string) int {
	n := 0
	for _, c := range e.Calls() {
		if c == path {
			n++
		}
	}
	return n
}
