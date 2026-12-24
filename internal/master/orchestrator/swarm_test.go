package orchestrator_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
	"github.com/analitika-tech/myLab/protocol/mux/muxtest"
)

// fakeWorker is a connected worker whose answers a test sets.
type fakeWorker struct {
	id, serverID string
	// claims is what the worker's latest facts say: control available.
	claims bool
	// control is what core.get_capabilities says, fresh.
	control bool
	serves  []string
	// docker is its facts' Docker state, and kube their Kubernetes state.
	docker, kube string
	// deploy serves swarm.deploy_stack.
	deploy func(ctx context.Context, req protocol.DeployStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error)
	master *mux.Mux
	conn   *muxtest.Conn
	calls  int
	// queries serve the query commands, by name.
	queries map[string]func(ctx context.Context, payload json.RawMessage) (any, error)
	// logs, when set, serves swarm.service_logs.
	logs func(ctx context.Context, req protocol.ServiceLogsRequest, items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error)
	// extra, when set, registers other handlers.
	extra  func(m *mux.Mux)
	qmu    sync.Mutex
	qcalls int
}

// fakeGateway reaches the fake workers.
type fakeGateway struct {
	mu      sync.Mutex
	workers []*fakeWorker
}

func (g *fakeGateway) Mux(workerID, cmd string) (*mux.Mux, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, w := range g.workers {
		if w.id == workerID {
			if !slices.Contains(w.serves, cmd) && cmd != protocol.CmdCoreGetCapabilities {
				return nil, protocol.Errorf(protocol.CodeUnsupportedCommand, "no %s", cmd)
			}
			return w.master, nil
		}
	}
	return nil, protocol.Errorf(protocol.CodeWorkerUnavailable, "not connected")
}

func (g *fakeGateway) ProjectWhere(_ string, match func(gateway.Info) bool) []gateway.Info {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []gateway.Info
	for _, w := range g.workers {
		i := gateway.Info{WorkerID: w.id, ServerID: w.serverID, Capabilities: w.serves}
		i.Facts.Swarm.ControlAvailable = w.claims
		i.Facts.Docker.State = w.docker
		i.Facts.Kubernetes.State = w.kube
		if match(i) {
			out = append(out, i)
		}
	}
	return out
}

// fakeServers are the project's servers, in the order of their names.
type fakeServers []servers.Target

func (f fakeServers) ProjectTargets(context.Context, string) ([]servers.Target, error) {
	return f, nil
}

// connect connects the worker.
func connect(t *testing.T, w *fakeWorker) {
	t.Helper()
	a, b := muxtest.Pipe()
	wm, mm := mux.New(a, mux.Options{}), mux.New(b, mux.Options{})
	mux.Handle(wm, protocol.GetCapabilities, func(context.Context, protocol.GetCapabilitiesRequest) (protocol.Capabilities, error) {
		var c protocol.Capabilities
		c.Capabilities = w.serves
		c.Facts.Swarm.ControlAvailable = w.control
		return c, nil
	})
	mux.HandleStream(wm, protocol.DeployStack, func(ctx context.Context, req protocol.DeployStackRequest,
		items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
		w.calls++
		return w.deploy(ctx, req, items)
	})
	if w.logs != nil {
		mux.HandleStream(wm, protocol.ServiceLogs, w.logs)
	}
	if w.extra != nil {
		w.extra(wm)
	}
	for name, h := range w.queries {
		wm.HandleRaw(name, func(ctx context.Context, req mux.Request) (any, error) {
			w.qmu.Lock()
			w.qcalls++
			w.qmu.Unlock()
			return h(ctx, req.Payload)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = wm.Run(ctx) }()
	go func() { _ = mm.Run(ctx) }()
	t.Cleanup(cancel)
	w.master, w.conn = mm, b
}

// succeed is a deploy that prints its stack, and exits 0.
func succeed(_ context.Context, req protocol.DeployStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
	if err := items.Send(protocol.DeployOutput{Text: "deployed " + req.Stack + "\n"}); err != nil {
		return protocol.DeployEnd{}, err
	}
	return protocol.DeployEnd{ExitCode: 0}, nil
}

// notManager is a deploy that a node that isn't a manager answers.
func notManager(context.Context, protocol.DeployStackRequest, mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
	e := protocol.Errorf(protocol.CodeNotManager, "this node isn't a manager")
	e.Retryable = true
	return protocol.DeployEnd{}, e
}

// cluster is a project of three servers, vm-1 and vm-2 managers and vm-3
// a worker node, whose workers the test describes, in the servers' order.
func cluster(t *testing.T, ws ...*fakeWorker) (*orchestrator.Swarm, *fakeGateway) {
	t.Helper()
	srv := fakeServers{
		{ID: "s1", Name: "vm-1", ClusterRole: servers.ClusterRoleManager},
		{ID: "s2", Name: "vm-2", ClusterRole: servers.ClusterRoleManager},
		{ID: "s3", Name: "vm-3", ClusterRole: servers.ClusterRoleWorker},
	}
	g := &fakeGateway{}
	for _, w := range ws {
		connect(t, w)
		// The gateway lists them in another order than the servers'.
		g.workers = append([]*fakeWorker{w}, g.workers...)
	}
	return orchestrator.NewSwarm(g, srv, slog.New(slog.DiscardHandler)), g
}

func worker(id, serverID string, deploy func(context.Context, protocol.DeployStackRequest, mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error)) *fakeWorker {
	return &fakeWorker{id: id, serverID: serverID, claims: true, control: true, deploy: deploy,
		serves: []string{protocol.CmdSwarmDeployStack}}
}

// deploy runs a deploy, and returns the workers that it was dispatched to,
// and its output.
func deploy(ctx context.Context, t *testing.T, s *orchestrator.Swarm) ([]string, string, orchestrator.Result, error) {
	t.Helper()
	var to []string
	var out bytes.Buffer
	payload, _ := json.Marshal(protocol.DeployStackRequest{Stack: "hello"})
	// A deploy has its timeout's deadline.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	res, err := s.Deploy(ctx, "p", payload, orchestrator.Run{
		Dispatched: func(tg orchestrator.Target) { to = append(to, tg.ServerName) },
		Output:     &out,
	})
	return to, out.String(), res, err
}

func failure(t *testing.T, err error, code string) {
	t.Helper()
	if f, ok := orchestrator.AsFailure(err); !ok || f.Code != code {
		t.Errorf("the deploy ended with %v, want %s", err, code)
	}
}

// The first manager, by name, whose worker is connected with control
// available, runs the deploy; a worker node never does, whatever its
// facts claim.
func TestRouting(t *testing.T) {
	w1, w2, w3 := worker("w1", "s1", succeed), worker("w2", "s2", succeed), worker("w3", "s3", succeed)
	s, _ := cluster(t, w3, w2, w1)
	to, out, res, err := deploy(t.Context(), t, s)
	if err != nil || res.ExitCode != 0 || !slices.Equal(to, []string{"vm-1"}) || out != "deployed hello\n" {
		t.Errorf("the deploy went to %v with %q, and ended %+v, %v", to, out, res, err)
	}

	// vm-1's worker doesn't claim control: vm-2's runs it; vm-3's
	// worker, which claims it, never does.
	w1.claims = false
	if to, _, _, err := deploy(t.Context(), t, s); err != nil || !slices.Equal(to, []string{"vm-2"}) {
		t.Errorf("without vm-1, the deploy went to %v, %v", to, err)
	}
	w2.claims = false
	if err := s.Available(t.Context(), "p"); !errors.Is(err, orchestrator.ErrClusterUnavailable) {
		t.Errorf("with only a worker node, Available = %v", err)
	}
	_, _, _, err = deploy(t.Context(), t, s)
	failure(t, err, orchestrator.CodeClusterUnavailable)
	if w3.calls != 0 {
		t.Errorf("the worker node ran %d deploys", w3.calls)
	}
}

// A project whose managers' workers have no container runtime advertise no
// swarm.* command: Available, a deploy and a query are cluster_unavailable,
// whose message says that no worker can run them (WRK-08). A worker node
// without Docker doesn't count.
func TestNoRuntime(t *testing.T) {
	bare := func(id, serverID string) *fakeWorker {
		return &fakeWorker{id: id, serverID: serverID, docker: protocol.DockerAbsent,
			serves: []string{protocol.CmdCoreGetCapabilities}}
	}
	s, _ := cluster(t, bare("w1", "s1"), bare("w2", "s2"))
	err := s.Available(t.Context(), "p")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != orchestrator.CodeClusterUnavailable ||
		!strings.Contains(e.Message, "no worker of the project can run swarm.deploy_stack") ||
		!strings.Contains(e.Message, "without a container runtime") {
		t.Errorf("Available = %v, want cluster_unavailable, without a runtime", err)
	}
	_, _, _, err = deploy(t.Context(), t, s)
	failure(t, err, orchestrator.CodeClusterUnavailable)
	if f, ok := orchestrator.AsFailure(err); !ok || !strings.Contains(f.Message, "no worker of the project can run swarm.deploy_stack") {
		t.Errorf("the deploy's failure = %v", err)
	}
	if _, err := s.Nodes(t.Context(), "p"); !strings.Contains(errString(err), "no worker of the project can run swarm.list_nodes") {
		t.Errorf("Nodes = %v", err)
	}

	// Only a worker node without Docker: the usual message.
	s, _ = cluster(t, bare("w3", "s3"))
	if err := s.Available(t.Context(), "p"); !errors.Is(err, orchestrator.ErrClusterUnavailable) {
		t.Errorf("with only a worker node, Available = %v, want ErrClusterUnavailable", err)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The check before the deploy skips a candidate that isn't a manager any
// more, or doesn't serve the command.
func TestCheck(t *testing.T) {
	w1, w2 := worker("w1", "s1", succeed), worker("w2", "s2", succeed)
	w1.control = false
	s, _ := cluster(t, w1, w2)
	if to, _, _, err := deploy(t.Context(), t, s); err != nil || !slices.Equal(to, []string{"vm-2"}) || w1.calls != 0 {
		t.Errorf("the deploy went to %v, %v", to, err)
	}
	w1.control, w2.serves = true, nil
	w1.serves = nil
	_, _, _, err := deploy(t.Context(), t, s)
	failure(t, err, orchestrator.CodeClusterUnavailable)
}

// not_manager before the command started is retried once, on the next
// candidate; a second one isn't.
func TestNotManagerRetry(t *testing.T) {
	w1, w2 := worker("w1", "s1", notManager), worker("w2", "s2", succeed)
	s, _ := cluster(t, w1, w2)
	to, _, res, err := deploy(t.Context(), t, s)
	if err != nil || res.ExitCode != 0 || !slices.Equal(to, []string{"vm-1", "vm-2"}) {
		t.Errorf("the retried deploy went to %v, and ended %+v, %v", to, res, err)
	}
	w2.deploy = notManager
	_, _, _, err = deploy(t.Context(), t, s)
	failure(t, err, orchestrator.CodeNotManager)
}

// not_manager after output isn't retried.
func TestNotManagerAfterOutput(t *testing.T) {
	late := func(ctx context.Context, req protocol.DeployStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
		_ = items.Send(protocol.DeployOutput{Text: "Creating service hello_web\n"})
		return notManager(ctx, req, items)
	}
	w1, w2 := worker("w1", "s1", late), worker("w2", "s2", succeed)
	s, _ := cluster(t, w1, w2)
	to, out, _, err := deploy(t.Context(), t, s)
	failure(t, err, orchestrator.CodeNotManager)
	if !slices.Equal(to, []string{"vm-1"}) || w2.calls != 0 || out != "Creating service hello_web\n" {
		t.Errorf("the deploy went to %v, with %q", to, out)
	}
}

// A deploy's failures: a non-zero exit is a result; a dropped connection
// is worker_disconnected; the deadline is timeout; the worker's errors keep
// their codes; a cancel is the context's cause.
func TestFailures(t *testing.T) {
	hang := func(ctx context.Context, _ protocol.DeployStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
		_ = items.Send(protocol.DeployOutput{Text: "waiting\n"})
		<-ctx.Done()
		return protocol.DeployEnd{}, ctx.Err()
	}
	t.Run("exit 1", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", func(context.Context, protocol.DeployStackRequest,
			mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
			return protocol.DeployEnd{ExitCode: 1}, nil
		}))
		if _, _, res, err := deploy(t.Context(), t, s); err != nil || res.ExitCode != 1 {
			t.Errorf("the deploy ended %+v, %v", res, err)
		}
	})
	t.Run("docker unavailable", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", func(context.Context, protocol.DeployStackRequest,
			mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
			return protocol.DeployEnd{}, protocol.Errorf(protocol.CodeDockerUnavailable, "the docker CLI isn't installed")
		}))
		_, _, _, err := deploy(t.Context(), t, s)
		failure(t, err, orchestrator.CodeDockerUnavailable)
	})
	t.Run("tasks that keep failing", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", func(context.Context, protocol.DeployStackRequest,
			mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
			return protocol.DeployEnd{}, protocol.Errorf(protocol.CodeRolloutFailed, "the tasks of the service hello_web keep failing")
		}))
		_, _, _, err := deploy(t.Context(), t, s)
		failure(t, err, orchestrator.CodeRolloutFailed)
		if f, _ := orchestrator.AsFailure(err); f == nil || !strings.HasPrefix(f.Message,
			"the tasks of the service hello_web keep failing. The stack stays as it is") {
			t.Errorf("the failure is %v", err)
		}
	})
	t.Run("a dropped connection", func(t *testing.T) {
		w1 := worker("w1", "s1", hang)
		s, _ := cluster(t, w1)
		done := make(chan error, 1)
		go func() {
			_, _, _, err := deploy(t.Context(), t, s)
			done <- err
		}()
		time.Sleep(200 * time.Millisecond)
		w1.conn.Drop()
		failure(t, <-done, orchestrator.CodeWorkerDisconnected)
	})
	t.Run("the deadline", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", hang))
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		_, _, _, err := deploy(ctx, t, s)
		failure(t, err, orchestrator.CodeTimeout)
	})
	t.Run("the worker's deadline, while services update", func(t *testing.T) {
		const msg = "the deploy took longer than its timeout, while services were still updating, which may still roll: hello_web"
		s, _ := cluster(t, worker("w1", "s1", func(context.Context, protocol.DeployStackRequest,
			mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
			return protocol.DeployEnd{}, protocol.Errorf(protocol.CodeDeadlineExceeded, "%s", msg)
		}))
		_, _, _, err := deploy(t.Context(), t, s)
		if f, ok := orchestrator.AsFailure(err); !ok || f.Code != orchestrator.CodeTimeout || f.Message != msg {
			t.Errorf("the deploy ended with %v", err)
		}
	})
	t.Run("a cancel", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", hang))
		cause := errors.New("cancelled by someone")
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(300*time.Millisecond, func() { cancel(cause) })
		if _, _, _, err := deploy(ctx, t, s); !errors.Is(err, cause) {
			t.Errorf("the cancelled deploy ended with %v", err)
		}
	})
}
