package swarm_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// deployWatching starts a deploy of hello whose CLI waits until it's
// stopped, as docker stack deploy --detach=false does for a service that
// never converges, and returns its stream and hello_web's ID.
func deployWatching(t *testing.T, d *deployer) (*mux.Stream[protocol.DeployOutput, protocol.DeployEnd], string) {
	t.Helper()
	id := d.engine.AddService(swarmtest.Service{Name: "hello_web", Stack: "hello", Rollout: swarmtest.Rollout{Nodes: 1}})
	return d.open(timeout(t), protocol.DeployStackRequest{Stack: "hello", Compose: "services: {}\n"}), id
}

// waitOutput reads the deploy's output until it holds want.
func waitOutput(t *testing.T, st *mux.Stream[protocol.DeployOutput, protocol.DeployEnd], out *strings.Builder, want string) {
	t.Helper()
	for !strings.Contains(out.String(), want) {
		item, err := st.Recv()
		if err != nil {
			t.Fatalf("the deploy ended with %v before %q: %q", err, want, out.String())
		}
		out.WriteString(item.Text)
	}
}

// A slot whose tasks fail three times in a row since the deploy began
// stops the deploy, rollout_failed, naming the service and the last
// task's error; each task's state is a line of the output (DEP-10). The
// tasks that failed before the deploy began don't count.
func TestDeployTasksKeepFailing(t *testing.T) {
	d := newDeployer(t, script{Lines: []string{"Creating service hello_web"}, Hang: true})
	for i, id := range []string{"old1", "old2", "old3"} {
		d.engine.SetTask(swarmtest.Task{ID: id, ServiceID: "x", Stack: "hello", Slot: i + 1, State: "failed", Err: "old"})
	}
	st, svc := deployWatching(t, d)
	var out strings.Builder
	waitOutput(t, st, &out, "Creating service hello_web")
	task := func(id, state string) {
		d.engine.SetTask(swarmtest.Task{ID: id, ServiceID: svc, Stack: "hello", Slot: 1, State: state,
			Err: map[bool]string{true: "task: non-zero exit (1)"}[state == "failed"]})
	}
	task("t1", "starting")
	waitOutput(t, st, &out, "hello_web.1: starting\n")
	task("t1", "failed")
	waitOutput(t, st, &out, "hello_web.1: failed: task: non-zero exit (1)\n")
	task("t2", "failed")
	task("t3", "failed")
	rest, _, err := drain(st)
	out.WriteString(rest)
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok || pe.Code != protocol.CodeRolloutFailed ||
		pe.Message != "the tasks of the service hello_web keep failing: 3 of hello_web.1 failed in a row since the "+
			"deploy began, the last with: task: non-zero exit (1)" {
		t.Fatalf("the deploy ended with %v: %q", err, out.String())
	}
	if strings.Contains(out.String(), "old") {
		t.Errorf("the output has the tasks of before the deploy: %q", out.String())
	}
	if !strings.Contains(d.log.String(), "the deploy didn't finish") {
		t.Errorf("the worker's log is %q", d.log.String())
	}
}

// A task that runs stably forgets its slot's failures: two failures, a
// task that runs, and two more don't stop the deploy. A task that waits
// with Docker's error is a line; a global service's slot is its node.
func TestDeployTasksRecover(t *testing.T) {
	d := newDeployer(t, script{Lines: []string{"Creating service hello_web"}, Hang: true},
		func(o *swarm.Options) { o.TaskStableAfter = 200 * time.Millisecond })
	st, svc := deployWatching(t, d)
	var out strings.Builder
	waitOutput(t, st, &out, "Creating service hello_web")
	set := func(id string, slot int, node, state, err string) {
		d.engine.SetTask(swarmtest.Task{ID: id, ServiceID: svc, Stack: "hello", Slot: slot, NodeID: node, State: state,
			Err: err})
	}
	set("t1", 1, "", "failed", "boom")
	set("t2", 1, "", "failed", "boom")
	set("t3", 1, "", "running", "")
	waitOutput(t, st, &out, "hello_web.1: running\n")
	time.Sleep(500 * time.Millisecond)
	set("t3", 1, "", "failed", "boom")
	set("t4", 1, "", "failed", "boom")
	set("t5", 0, "n2", "pending", "no suitable node (scheduling constraints not satisfied on 3 nodes)")
	waitOutput(t, st, &out, "hello_web@n2: pending: no suitable node (scheduling constraints not satisfied on 3 nodes)\n")
	// Four failures, with a stable run between the second and the third:
	// the deploy still waits for docker stack deploy.
	time.Sleep(500 * time.Millisecond)
	if strings.Contains(out.String(), "keep failing") {
		t.Errorf("the deploy failed: %q", out.String())
	}
	for _, want := range []string{"hello_web.1: failed: boom\n", "hello_web.1: running\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output %q lacks %q", out.String(), want)
		}
	}
}

// A slot's rejected tasks count only once its rejections have lasted the
// grace (#188): three rejections, as while a node still releases a removed
// stack's network, then a task that runs, don't fail the deploy; rejections
// that go on past the grace do.
func TestDeployTasksRejections(t *testing.T) {
	const pool = "invalid pool request: Pool overlaps with other one on this address space"
	d := newDeployer(t, script{Lines: []string{"Creating service hello_web"}, Hang: true},
		func(o *swarm.Options) {
			o.TaskStableAfter, o.TaskRejectionGrace = 200*time.Millisecond, 1500*time.Millisecond
		})
	st, svc := deployWatching(t, d)
	var out strings.Builder
	waitOutput(t, st, &out, "Creating service hello_web")
	set := func(id, state, err string) {
		d.engine.SetTask(swarmtest.Task{ID: id, ServiceID: svc, Stack: "hello", Slot: 1, State: state, Err: err})
	}
	set("t1", "rejected", pool)
	set("t2", "rejected", pool)
	set("t3", "rejected", pool)
	waitOutput(t, st, &out, "hello_web.1: rejected: "+pool+"\n")
	set("t4", "running", "")
	waitOutput(t, st, &out, "hello_web.1: running\n")
	time.Sleep(2 * time.Second)
	if strings.Contains(out.String(), "keep failing") {
		t.Fatalf("transient rejections failed the deploy: %q", out.String())
	}

	// Rejections that last: they count once the grace has passed.
	set("t4", "failed", "task: non-zero exit (1)")
	start := time.Now()
	for i := 5; ; i++ {
		set(fmt.Sprintf("t%d", i), "rejected", "No such image: registry:5000/missing:1")
		item, err := st.Recv()
		if err != nil {
			pe, ok := errors.AsType[*protocol.Error](err)
			if !ok || pe.Code != protocol.CodeRolloutFailed || !strings.Contains(pe.Message, "No such image") {
				t.Fatalf("the deploy ended with %v: %q", err, out.String())
			}
			break
		}
		out.WriteString(item.Text)
		if time.Since(start) > 20*time.Second {
			t.Fatalf("lasting rejections didn't fail the deploy: %q", out.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if took := time.Since(start); took < time.Second {
		t.Errorf("the rejections failed the deploy after %s, within the grace", took)
	}
}
