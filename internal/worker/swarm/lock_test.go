package swarm_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/worker/swarm"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// stopping returns a worker with a deploy of the stack that the master has
// cancelled, and whose docker CLI, with the PID, ignores SIGTERM: it runs
// until SIGKILL, after killAfter. The next deploy's CLI just exits. The
// engine has the stack hello's objects, or the recorded ones of rec.
func stopping(t *testing.T, name string, killAfter time.Duration) (*deployer, int) {
	t.Helper()
	d := newDeployer(t, script{Hang: true, IgnoreTerm: true}, func(o *swarm.Options) { o.KillAfter = killAfter })
	if name == "hello" {
		stack(d.engine)
	} else if err := d.engine.Replay("swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(timeout(t))
	defer cancel()
	st := d.open(ctx, protocol.DeployStackRequest{Stack: name, Compose: "services: {}\n"})
	var pid int
	if !eventually(func() bool { return d.recorded("pid.json", &pid) }) {
		t.Fatal("the fake didn't start")
	}
	d.setScript(func(s *script) { *s = script{Version: s.Version, Record: s.Record, Lines: []string{"deployed"}} })
	cancel()
	if _, _, err := drain(st); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled deploy ended with %v", err)
	}
	// The master's call has ended, and its cancel is on its way to the
	// worker, before any later request.
	if !eventually(func() bool {
		for _, f := range d.conn.Sent() {
			if bytes.Contains(f, []byte(`"`+protocol.TypeCancel+`"`)) {
				return true
			}
		}
		return false
	}) {
		t.Fatal("the master sent no cancel")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the cancelled deploy's command is gone already: %v", err)
	}
	return d, pid
}

// after runs the command, which must succeed, and say nothing before the
// process is gone.
func after[Req, End any](t *testing.T, d *deployer, pid int, cmd protocol.Streaming[Req, protocol.DeployOutput, End], req Req) {
	t.Helper()
	st, err := mux.Open(timeout(t), d.master, cmd, req)
	if err != nil {
		t.Fatal(err)
	}
	for first := true; ; first = false {
		_, err := st.Recv()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("it failed while the cancelled deploy stopped: %v", err)
		}
		if first && syscall.Kill(pid, 0) == nil {
			t.Fatal("it ran while the cancelled deploy's command did")
		}
	}
}

// Whatever follows a cancelled deploy of the stack, such as the deploy that
// replaces it, waits until the worker has stopped it, and then runs (#43).
func TestAfterCancelledDeploy(t *testing.T) {
	for name, next := range map[string]func(*testing.T, *deployer, int){
		"a deploy": func(t *testing.T, d *deployer, pid int) {
			after(t, d, pid, protocol.DeployStack, protocol.DeployStackRequest{Stack: "rec", Compose: "services: {}\n"})
		},
		"a removal": func(t *testing.T, d *deployer, pid int) {
			after(t, d, pid, protocol.RemoveStack, protocol.RemoveStackRequest{Stack: "hello"})
		},
		"a refresh": func(t *testing.T, d *deployer, pid int) {
			d.engine.SetDigest("registry:5000/whoami:v1.12.0", newDigest)
			after(t, d, pid, protocol.RefreshService, protocol.RefreshServiceRequest{ServiceID: webID})
		},
		"a restart": func(t *testing.T, d *deployer, pid int) {
			after(t, d, pid, protocol.RestartService, protocol.RestartServiceRequest{ServiceID: webID})
		},
	} {
		t.Run(name, func(t *testing.T) {
			on := "rec"
			if name == "a removal" {
				on = "hello"
			}
			d, pid := stopping(t, on, time.Second)
			next(t, d, pid)
		})
	}
}

// A deploy that waits for a cancelled one can be cancelled itself, and
// never runs then.
func TestCancelWaitingDeploy(t *testing.T) {
	d, pid := stopping(t, "rec", 2*time.Second)
	ctx, cancel := context.WithCancel(timeout(t))
	defer cancel()
	st := d.open(ctx, protocol.DeployStackRequest{Stack: "rec", Compose: "services: {}\n"})
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, _, err := drain(st); !errors.Is(err, context.Canceled) {
		t.Errorf("the waiting deploy ended with %v", err)
	}
	// The next one finds the stack free, and is the only one that ran since.
	after(t, d, pid, protocol.DeployStack, protocol.DeployStackRequest{Stack: "rec", Compose: "services: {}\n"})
	if n := strings.Count(d.log.String(), `msg="deploying a stack"`); n != 2 {
		t.Errorf("%d deploys ran, want the first and the last:\n%s", n, d.log)
	}
}
