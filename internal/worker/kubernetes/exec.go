package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The protocols of an exec's stream.
const (
	protocolWebSocket = "websocket"
	protocolSPDY      = "spdy"
)

// exec serves k8s.exec: a command in a running container of a pod, never
// through a shell, whose input, output, resizes and exit code the stream
// relays, with the limits, inputs, items and end of
// swarm.container_session (SES-01). It dials the API server over WebSocket,
// v5.channel.k8s.io, and over SPDY when the API server refuses the
// WebSocket's upgrade. It neither stores nor logs the input or the output.
//
// Kubernetes doesn't say when the process has started: the first item says
// so once the container runs, and the exec is dialled.
func (d *Driver) exec(ctx context.Context, req protocol.KubeExecRequest, items mux.Items[protocol.SessionOutput]) (protocol.SessionEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.SessionEnd{}, err
	}
	if err := checkExec(req); err != nil {
		return protocol.SessionEnd{}, err
	}
	if n := d.sessions.Add(1); n > MaxSessions {
		d.sessions.Add(-1)
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker runs %d sessions already", MaxSessions)
	}
	defer d.sessions.Add(-1)
	if err := d.checkContainer(ctx, clients, req); err != nil {
		return protocol.SessionEnd{}, apiError(err, mask, "pod "+req.Namespace+"/"+req.Pod)
	}
	if clients.Config == nil {
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeInternal, "the driver has no credentials to exec with")
	}
	u := clients.Typed.CoreV1().RESTClient().Post().Resource("pods").Namespace(req.Namespace).Name(req.Pod).
		SubResource("exec").VersionedParams(&corev1.PodExecOptions{
		Container: req.Container, Command: req.Command, Stdin: true, Stdout: true, Stderr: !req.TTY, TTY: req.TTY,
	}, scheme.ParameterCodec).URL()
	used := protocolWebSocket
	executor, err := newExecutor(clients, u, func(err error) bool {
		fallback := shouldFallback(err)
		if fallback {
			used = protocolSPDY
		}
		return fallback
	})
	if err != nil {
		return protocol.SessionEnd{}, protocol.Errorf(protocol.CodeInternal, "the exec's client: %s", mask.MaskString(err.Error()))
	}

	log := d.opts.Log.With("namespace", req.Namespace, "pod", req.Pod, "container", req.Container)
	if err := items.Send(protocol.SessionOutput{Started: true}); err != nil {
		return protocol.SessionEnd{}, err
	}
	log.Info("container session started", "tty", req.TTY)

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdin, stdinW := io.Pipe()
	sizes := newSizeQueue(req.Size)
	inputErr := make(chan error, 1)
	go func() {
		err := relayExecInput(items, stdinW, sizes)
		inputErr <- err
		if err != nil {
			cancel()
		}
	}()
	defer sizes.close()
	// Closing the writing end ends the exec's stdin with EOF, which
	// client-go's copy takes quietly.
	defer func() { _ = stdinW.Close() }()

	opts := remotecommand.StreamOptions{Stdin: stdin, Stdout: &outputWriter{items: items, stream: protocol.SessionStdout},
		Tty: req.TTY}
	if !req.TTY {
		opts.Stderr = &outputWriter{items: items, stream: protocol.SessionStderr}
	} else {
		opts.TerminalSizeQueue = sizes
	}
	err = executor.StreamWithContext(sctx, opts)
	log.Debug("the exec's stream ended", "protocol", used)
	select {
	case ierr := <-inputErr:
		if ierr != nil {
			log.Info("container session ended", "error", ierr.Error())
			return protocol.SessionEnd{}, ierr
		}
	default:
	}
	if ctx.Err() != nil {
		log.Info("container session ended", "error", context.Cause(ctx).Error())
		return protocol.SessionEnd{}, ctx.Err()
	}
	if code, ok := errors.AsType[exec.CodeExitError](err); ok {
		log.Info("container session ended", "exit_code", code.ExitStatus())
		return protocol.SessionEnd{ExitCode: code.ExitStatus()}, nil
	}
	if err != nil {
		log.Info("container session ended", "error", mask.MaskString(err.Error()))
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return protocol.SessionEnd{}, pe
		}
		return protocol.SessionEnd{}, execError(upgradeCause(err), mask)
	}
	log.Info("container session ended", "exit_code", 0)
	return protocol.SessionEnd{}, nil
}

// execError maps an exec's error: a command that the container's runtime
// couldn't start, such as a program that the image hasn't, is bad_request,
// with the runtime's message (K8S-08), since the cluster answered; the
// others as apiError maps them. The kubelet's streaming server says
// "error executing command in container", which the stream's decoder
// passes on as the status's message, without its reason.
func execError(err error, mask *redact.Set) error {
	if strings.Contains(err.Error(), "error executing command in container") {
		return protocol.Errorf(protocol.CodeBadRequest, "the command can't start in the container: %s",
			mask.MaskString(err.Error()))
	}
	return apiError(err, mask, "")
}

// newExecutor returns client-go's fallback executor: WebSocket first, then
// SPDY when shouldFallback says so of the WebSocket's error.
func newExecutor(c *Clients, u *url.URL, shouldFallback func(error) bool) (remotecommand.Executor, error) {
	ws, err := remotecommand.NewWebSocketExecutor(c.Config, http.MethodGet, u.String())
	if err != nil {
		return nil, err
	}
	spdy, err := remotecommand.NewSPDYExecutor(c.Config, http.MethodPost, u)
	if err != nil {
		return nil, err
	}
	return remotecommand.NewFallbackExecutor(ws, spdy, shouldFallback)
}

// shouldFallback reports whether an exec that WebSocket couldn't dial may
// try SPDY: an API server that refused the WebSocket's upgrade, but not one
// that answered it with an error of its own, such as a forbidden request,
// which SPDY would get too.
func shouldFallback(err error) bool {
	if !httpstream.IsUpgradeFailure(err) && !httpstream.IsHTTPSProxyError(err) {
		return false
	}
	cause := upgradeCause(err)
	return !apierrors.IsForbidden(cause) && !apierrors.IsUnauthorized(cause) && !apierrors.IsNotFound(cause)
}

// upgradeCause returns the cause of a failed upgrade, such as the API
// server's own error, which the upgrade's error doesn't unwrap to; or err.
func upgradeCause(err error) error {
	if u, ok := errors.AsType[*httpstream.UpgradeFailureError](err); ok && u.Cause != nil {
		return u.Cause
	}
	return err
}

// checkExec checks an exec's request, before anything reaches the API
// server.
func checkExec(req protocol.KubeExecRequest) error {
	if err := checkNames(req.Namespace, req.Pod, req.Container); err != nil {
		return err
	}
	if req.Pod == "" || req.Container == "" {
		return protocol.Errorf(protocol.CodeBadRequest, "name the pod and its container")
	}
	return protocol.CheckSessionCommand(req.Command, req.TTY, req.Size)
}

// checkContainer checks that the pod has the container, an app container
// or an init container, native sidecars included, as kubectl exec -c
// finds them, and that it runs (#221): a missing pod or container is
// not_found, a stopped one, such as an init container that ended, conflict.
func (d *Driver) checkContainer(ctx context.Context, c *Clients, req protocol.KubeExecRequest) error {
	ctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
	defer cancel()
	p, err := c.Typed.CoreV1().Pods(req.Namespace).Get(ctx, req.Pod, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, s := range slices.Concat(p.Status.ContainerStatuses, p.Status.InitContainerStatuses) {
		if s.Name != req.Container {
			continue
		}
		if s.State.Running == nil {
			return protocol.Errorf(protocol.CodeConflict, "the container %s of the pod %s/%s isn't running", req.Container,
				req.Namespace, req.Pod)
		}
		return nil
	}
	return protocol.Errorf(protocol.CodeNotFound, "the pod %s/%s has no container %s", req.Namespace, req.Pod, req.Container)
}

// relayExecInput writes the session's input to the exec's stdin, resizes
// its TTY, or closes its stdin, one input at a time: the mux grants input
// credits as the relay takes inputs, so that a process that doesn't read
// slows the master's input down. It returns nil when the input ends.
func relayExecInput(items mux.Items[protocol.SessionOutput], stdin *io.PipeWriter, sizes *sizeQueue) error {
	eof := false
	for {
		raw, err := items.Recv()
		if err != nil {
			_ = stdin.Close()
			return nil
		}
		var in protocol.SessionInput
		if err := json.Unmarshal(raw, &in); err != nil {
			_ = stdin.Close()
			return protocol.Errorf(protocol.CodeBadRequest, "an input doesn't decode: %v", err)
		}
		switch {
		case in.Resize != nil:
			if !sizes.tty {
				_ = stdin.Close()
				return protocol.Errorf(protocol.CodeBadRequest, "only a session with a TTY resizes")
			}
			if err := protocol.CheckTermSize(*in.Resize); err != nil {
				_ = stdin.Close()
				return err
			}
			sizes.push(*in.Resize)
		case in.EOF:
			if !eof {
				eof = true
				_ = stdin.Close()
			}
		case len(in.Data) > protocol.MaxSessionData:
			_ = stdin.Close()
			return protocol.Errorf(protocol.CodeBadRequest, "an input of %d bytes, over %d", len(in.Data),
				protocol.MaxSessionData)
		case len(in.Data) > 0 && !eof:
			if _, err := stdin.Write(in.Data); err != nil {
				return nil
			}
		}
	}
}

// outputWriter sends what an exec writes to one of its streams as items,
// each of at most protocol.MaxSessionData: at zero credits, its writes
// block, and the exec's stream stops being read.
type outputWriter struct {
	items  mux.Items[protocol.SessionOutput]
	stream string
	mu     sync.Mutex
}

func (w *outputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for len(p) > 0 {
		chunk := p[:min(len(p), protocol.MaxSessionData)]
		data := append([]byte(nil), chunk...)
		if err := w.items.Send(protocol.SessionOutput{Stream: w.stream, Data: data}); err != nil {
			return n, err
		}
		n += len(chunk)
		p = p[len(chunk):]
	}
	return n, nil
}

// sizeQueue is the exec's terminal size queue: its first size, then each
// resize, the latest only when the stream hasn't taken the one before.
type sizeQueue struct {
	tty    bool
	ch     chan remotecommand.TerminalSize
	done   chan struct{}
	closed atomic.Bool
	once   sync.Once
}

func newSizeQueue(first *protocol.TermSize) *sizeQueue {
	q := &sizeQueue{tty: first != nil, ch: make(chan remotecommand.TerminalSize, 1), done: make(chan struct{})}
	if first != nil {
		q.push(*first)
	}
	return q
}

// push queues a size, replacing one that the stream hasn't taken.
func (q *sizeQueue) push(s protocol.TermSize) {
	if q.closed.Load() {
		return
	}
	size := remotecommand.TerminalSize{Width: uint16(s.Cols), Height: uint16(s.Rows)} //nolint:gosec // G115: checked to be 1 to 1,000.
	for {
		select {
		case q.ch <- size:
			return
		default:
		}
		select {
		case <-q.ch:
		default:
		}
	}
}

// Next returns the next size, or nil once the session ended.
func (q *sizeQueue) Next() *remotecommand.TerminalSize {
	select {
	case s := <-q.ch:
		return &s
	case <-q.done:
		return nil
	}
}

func (q *sizeQueue) close() {
	q.once.Do(func() {
		q.closed.Store(true)
		close(q.done)
	})
}
