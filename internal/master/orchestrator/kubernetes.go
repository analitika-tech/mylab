package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The codes of the Kubernetes orchestrator's failures.
const (
	// CodeClusterForbidden is a request that the workers' Kubernetes
	// credentials may not make: re-running k3s-cluster, or labctl cluster
	// connect in a connected cluster, gives them their roles again.
	CodeClusterForbidden = "cluster_forbidden"
)

// ErrNoKubernetesWorker is a Kubernetes project with no connected worker
// that advertises the command: none has credentials whose API server
// answers.
var ErrNoKubernetesWorker = apperr.New(apperr.Unavailable, CodeClusterUnavailable,
	"no worker of the project is connected with Kubernetes credentials whose API server answers: run k3s-cluster, "+
		"which gives the workers of the control-plane nodes their credentials, or, to connect a cluster that exists "+
		"already, labctl cluster connect, which runs the workers inside it")

// Kubernetes is the orchestrator of the projects whose cluster is a
// Kubernetes cluster (K8S-03). Every k8s.* command goes to any connected
// worker of the project that advertises it, with no routing per node,
// preferring the worker that answered last (DESIGN §9.5): the master never
// reaches the cluster itself. The operations of Swarm's shape, deploys,
// stacks, services, tasks and their sessions, answer ErrKubernetesUnsupported:
// a Kubernetes project deploys its resources through Apply, DryRun and
// RemoveResource (K8S-06), and K8S-07 and K8S-08 give it its own views.
type Kubernetes struct {
	gw      Gateway
	servers Servers
	log     *slog.Logger
	// queryTimeout is QueryTimeout, which tests shorten.
	queryTimeout time.Duration

	mu sync.Mutex
	// last is the worker of each project that answered last.
	last map[string]string
}

var _ Orchestrator = (*Kubernetes)(nil)

// NewKubernetes returns the Kubernetes orchestrator, which reaches the
// workers through gw.
func NewKubernetes(gw Gateway, srv Servers, log *slog.Logger) *Kubernetes {
	return &Kubernetes{gw: gw, servers: srv, log: log, queryTimeout: QueryTimeout, last: map[string]string{}}
}

// candidates returns the project's connected workers that advertise the
// command, and whose facts say that their Kubernetes is ready, but for the
// workers of database servers, which are in no cluster (RES-09): the one
// that answered last first, then by their servers' names.
func (k *Kubernetes) candidates(ctx context.Context, projectID, cmd string) ([]Target, error) {
	infos := k.gw.ProjectWhere(projectID, func(i gateway.Info) bool {
		return i.Facts.Kubernetes.State == protocol.KubernetesReady && slices.Contains(i.Capabilities, cmd)
	})
	if len(infos) == 0 {
		return nil, nil
	}
	targets, err := k.servers.ProjectTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	outside := map[string]bool{}
	for _, t := range targets {
		names[t.ID] = t.Name
		outside[t.ID] = !servers.InCluster(t.ClusterRole)
	}
	out := make([]Target, 0, len(infos))
	for _, i := range infos {
		if outside[i.ServerID] {
			continue
		}
		out = append(out, Target{WorkerID: i.WorkerID, ServerID: i.ServerID, ServerName: names[i.ServerID]})
	}
	k.mu.Lock()
	last := k.last[projectID]
	k.mu.Unlock()
	slices.SortFunc(out, func(a, b Target) int {
		if (a.WorkerID == last) != (b.WorkerID == last) {
			if a.WorkerID == last {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(a.ServerName, b.ServerName), strings.Compare(a.WorkerID, b.WorkerID))
	})
	return out, nil
}

// answered remembers the worker that answered last.
func (k *Kubernetes) answered(projectID, workerID string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.last[projectID] = workerID
}

// KubernetesCall asks the project's cluster the read c, through the first
// candidate that answers, within QueryTimeout. A worker that disconnected,
// is busy, or can't reach the API server, is skipped once for the next
// one. It returns the answer, and the worker that gave it.
func KubernetesCall[Req, Resp any](ctx context.Context, k *Kubernetes, projectID string, c protocol.Unary[Req, Resp],
	req Req) (Resp, Target, error) {
	return KubernetesCallFor(ctx, k, projectID, c, req, 0)
}

// KubernetesCallFor is KubernetesCall with the timeout, which the worker
// gets as its deadline, as for a namespace's deletion, which waits until
// the namespace is gone (K8S-04): QueryTimeout when 0.
func KubernetesCallFor[Req, Resp any](ctx context.Context, k *Kubernetes, projectID string, c protocol.Unary[Req, Resp],
	req Req, timeout time.Duration) (Resp, Target, error) {
	var zero Resp
	payload, err := json.Marshal(req)
	if err != nil {
		return zero, Target{}, err
	}
	cands, err := k.candidates(ctx, projectID, c.Name)
	if err != nil {
		return zero, Target{}, err
	}
	if len(cands) == 0 {
		return zero, Target{}, ErrNoKubernetesWorker
	}
	var lastErr error
	for i, t := range cands {
		if i > 1 {
			break
		}
		raw, err := k.callOne(ctx, t, c.Name, payload, timeout)
		if err == nil {
			var resp Resp
			if err := json.Unmarshal(raw, &resp); err != nil {
				return zero, t, fmt.Errorf("orchestrator: the answer of %s doesn't decode: %w", c.Name, err)
			}
			k.answered(projectID, t.WorkerID)
			return resp, t, nil
		}
		lastErr = err
		if !kubeRetryable(err) {
			return zero, t, kubernetesError(err)
		}
		k.log.Info("a worker couldn't answer a Kubernetes read: asking the next one", "worker_id", t.WorkerID,
			"cmd", c.Name, "error", err.Error())
	}
	return zero, Target{}, kubernetesError(lastErr)
}

// KubernetesOpen opens the project's streaming command c, such as k8s.logs
// or k8s.exec, on the first candidate that takes it. ctx, which must have
// a deadline, bounds the stream.
func KubernetesOpen[Req, Item, End any](ctx context.Context, k *Kubernetes, projectID string,
	c protocol.Streaming[Req, Item, End], req Req) (*mux.Stream[Item, End], Target, error) {
	cands, err := k.candidates(ctx, projectID, c.Name)
	if err != nil {
		return nil, Target{}, err
	}
	if len(cands) == 0 {
		return nil, Target{}, ErrNoKubernetesWorker
	}
	var lastErr error
	for i, t := range cands {
		if i > 1 {
			break
		}
		m, err := k.gw.Mux(t.WorkerID, c.Name)
		if err != nil {
			lastErr = err
			continue
		}
		st, err := mux.Open(ctx, m, c, req)
		if err != nil {
			lastErr = err
			if kubeRetryable(err) {
				continue
			}
			return nil, t, kubernetesError(err)
		}
		k.answered(projectID, t.WorkerID)
		return st, t, nil
	}
	return nil, Target{}, kubernetesError(lastErr)
}

// callOne calls the command on the target, with the timeout, or
// QueryTimeout when it's 0.
func (k *Kubernetes) callOne(ctx context.Context, t Target, cmd string, payload json.RawMessage,
	timeout time.Duration) (json.RawMessage, error) {
	m, err := k.gw.Mux(t.WorkerID, cmd)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(timeout, k.queryTimeout))
	defer cancel()
	raw, err := m.CallRaw(ctx, cmd, payload)
	if err != nil && ctx.Err() != nil {
		return nil, context.DeadlineExceeded
	}
	return raw, err
}

// kubeRetryable reports whether another worker may answer what one
// couldn't.
func kubeRetryable(err error) bool {
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		return false
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable, protocol.CodeBusy,
		protocol.CodeClusterUnavailable, protocol.CodeUnsupportedCommand:
		return true
	}
	return false
}

// kubernetesError maps a worker's error of a Kubernetes command to the
// API's: cluster_unavailable, cluster_forbidden, not_found, or the
// request's validation, with the worker's message, which it masked.
func kubernetesError(err error) error {
	if err == nil {
		return ErrNoKubernetesWorker
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrWorkerTimeout
	}
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		return err
	}
	switch pe.Code {
	case protocol.CodeClusterUnavailable:
		return clusterUnavailable(pe.Message)
	case protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable, protocol.CodeBusy, protocol.CodeUnsupportedCommand:
		return ErrNoKubernetesWorker
	case protocol.CodeClusterForbidden:
		return apperr.New(apperr.Unavailable, CodeClusterForbidden, pe.Message)
	case protocol.CodeNotFound:
		return apperr.New(apperr.NotFound, "not_found", pe.Message)
	case protocol.CodeBadRequest:
		return apperr.New(apperr.Validation, "validation_failed", pe.Message)
	case protocol.CodeConflict:
		return apperr.New(apperr.Conflict, "conflict", pe.Message)
	case protocol.CodeDeadlineExceeded:
		// The worker's own, before the deadline, which says why.
		return apperr.New(apperr.Timeout, ErrWorkerTimeout.Code, pe.Message)
	default:
		return fmt.Errorf("orchestrator: a Kubernetes command: %w", pe)
	}
}

// The operations of Swarm's shape, which a Kubernetes project hasn't.

// Available answers ErrKubernetesUnsupported: a Kubernetes project's
// deploys check ApplyAvailable (K8S-06).
func (k *Kubernetes) Available(context.Context, string) error { return ErrKubernetesUnsupported }

// Deploy answers ErrKubernetesUnsupported.
func (k *Kubernetes) Deploy(context.Context, string, json.RawMessage, Run) (Result, error) {
	return Result{}, ErrKubernetesUnsupported
}

// Remove answers ErrKubernetesUnsupported.
func (k *Kubernetes) Remove(context.Context, string, string, Run) (Result, error) {
	return Result{}, ErrKubernetesUnsupported
}

// RefreshAvailable answers ErrKubernetesUnsupported.
func (k *Kubernetes) RefreshAvailable(context.Context, string) error { return ErrKubernetesUnsupported }

// Refresh answers ErrKubernetesUnsupported.
func (k *Kubernetes) Refresh(context.Context, string, json.RawMessage, Run) (Result, error) {
	return Result{}, ErrKubernetesUnsupported
}

// RestartAvailable answers ErrKubernetesUnsupported: a workload's restart
// checks RestartWorkloadAvailable (DEP-12).
func (k *Kubernetes) RestartAvailable(context.Context, string) error { return ErrKubernetesUnsupported }

// Restart answers ErrKubernetesUnsupported.
func (k *Kubernetes) Restart(context.Context, string, json.RawMessage, Run) (Result, error) {
	return Result{}, ErrKubernetesUnsupported
}

// Preview answers ErrKubernetesUnsupported.
func (k *Kubernetes) Preview(context.Context, string, json.RawMessage) (protocol.StackPreview, error) {
	return protocol.StackPreview{}, ErrKubernetesUnsupported
}

// ClusterHealth answers ErrKubernetesUnsupported: a Kubernetes project's
// views of its cluster are K8S-07's.
func (k *Kubernetes) ClusterHealth(context.Context, string) (ClusterHealth, error) {
	return ClusterHealth{}, ErrKubernetesUnsupported
}

// Nodes answers ErrKubernetesUnsupported.
func (k *Kubernetes) Nodes(context.Context, string) (NodeList, error) {
	return NodeList{}, ErrKubernetesUnsupported
}

// Stacks answers ErrKubernetesUnsupported.
func (k *Kubernetes) Stacks(context.Context, string) (StackList, error) {
	return StackList{}, ErrKubernetesUnsupported
}

// Services answers ErrKubernetesUnsupported.
func (k *Kubernetes) Services(context.Context, string, string) (ServiceList, error) {
	return ServiceList{}, ErrKubernetesUnsupported
}

// Service answers ErrKubernetesUnsupported.
func (k *Kubernetes) Service(context.Context, string, string) (ServiceDetail, error) {
	return ServiceDetail{}, ErrKubernetesUnsupported
}

// Tasks answers ErrKubernetesUnsupported.
func (k *Kubernetes) Tasks(context.Context, string, string, bool) (TaskList, error) {
	return TaskList{}, ErrKubernetesUnsupported
}

// Task answers ErrKubernetesUnsupported: a Kubernetes project's terminals
// are K8S-08's.
func (k *Kubernetes) Task(context.Context, string, string) (TaskInfo, error) {
	return TaskInfo{}, ErrKubernetesUnsupported
}

// OpenSession answers ErrKubernetesUnsupported.
func (k *Kubernetes) OpenSession(context.Context, string, SessionRequest) (Session, error) {
	return nil, ErrKubernetesUnsupported
}

// Logs answers ErrKubernetesUnsupported: a Kubernetes project's logs are
// K8S-08's.
func (k *Kubernetes) Logs(context.Context, string, string, LogOptions, *redact.Set, func(), func([]LogLine) error) (LogTotals, error) {
	return LogTotals{}, ErrKubernetesUnsupported
}
