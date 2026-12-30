package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/protocol"
)

// A Kubernetes project's logs and terminals (K8S-08): through any worker
// with credentials, the API server reaching every node, so no routing per
// node.

// PodLogs streams a pod's container's log lines, masked with set, to each,
// a batch at a time, as Swarm.Logs streams a service's: through k8s.logs,
// retried on the next worker only before its first item, which says that
// the worker's checks passed, and calls started then.
func (k *Kubernetes) PodLogs(ctx context.Context, projectID string, req protocol.KubeLogsRequest, set *redact.Set,
	started func(), each func([]LogLine) error) (LogTotals, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return LogTotals{}, err
	}
	return k.logs(ctx, projectID, protocol.CmdK8sLogs, payload, set, started, func(l protocol.LogLine) LogLine {
		return LogLine{TS: l.TS, Stream: l.Stream, Pod: req.Pod, Container: req.Container, Text: l.Text, Partial: l.Partial}
	}, each)
}

// WorkloadLogs streams every pod's log lines of a workload, through
// k8s.workload_logs, each with its pod and container, as PodLogs does.
func (k *Kubernetes) WorkloadLogs(ctx context.Context, projectID string, req protocol.KubeWorkloadLogsRequest,
	set *redact.Set, started func(), each func([]LogLine) error) (LogTotals, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return LogTotals{}, err
	}
	return k.logs(ctx, projectID, protocol.CmdK8sWorkloadLogs, payload, set, started, func(l protocol.LogLine) LogLine {
		return LogLine{TS: l.TS, Stream: l.Stream, Pod: l.Pod, Container: l.Container, Text: l.Text, Partial: l.Partial}
	}, each)
}

// logs streams a Kubernetes log command's lines.
func (k *Kubernetes) logs(ctx context.Context, projectID, cmd string, payload json.RawMessage, set *redact.Set,
	started func(), line func(protocol.LogLine) LogLine, each func([]LogLine) error) (LogTotals, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, LogsMaxDuration)
		defer cancel()
	}
	cands, err := k.candidates(ctx, projectID, cmd)
	if err != nil {
		return LogTotals{}, err
	}
	if len(cands) == 0 {
		return LogTotals{}, ErrNoKubernetesWorker
	}
	var lastErr error
	for i, t := range cands {
		if i > 1 {
			break
		}
		totals, began, err := k.logsOn(ctx, t, cmd, payload, set, started, line, each)
		if err == nil {
			k.answered(projectID, t.WorkerID)
			return totals, nil
		}
		if began || !kubeRetryable(err) {
			return LogTotals{}, k.logsError(ctx, err)
		}
		lastErr = err
	}
	return LogTotals{}, k.logsError(ctx, lastErr)
}

// logsOn streams a log command from the target. began reports whether its
// first item came, after which nothing is retried.
func (k *Kubernetes) logsOn(ctx context.Context, t Target, cmd string, payload json.RawMessage, set *redact.Set,
	started func(), line func(protocol.LogLine) LogLine, each func([]LogLine) error) (LogTotals, bool, error) {
	m, err := k.gw.Mux(t.WorkerID, cmd)
	if err != nil {
		return LogTotals{}, false, err
	}
	st, err := m.OpenRaw(ctx, cmd, payload)
	if err != nil {
		return LogTotals{}, false, err
	}
	defer st.Close()
	masker := &logMasker{set: set, partial: map[string]*partialLine{}}
	began := false
	for {
		raw, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := decode[protocol.LogsEnd](st.End(), cmd)
			return LogTotals{Lines: end.Lines, Bytes: end.Bytes}, true, err
		}
		if err != nil {
			return LogTotals{}, began, err
		}
		if !began {
			began = true
			if started != nil {
				started()
			}
		}
		batch, err := decode[protocol.LogBatch](raw, cmd)
		if err != nil {
			return LogTotals{}, true, err
		}
		if len(batch.Lines) == 0 {
			continue
		}
		lines := make([]LogLine, len(batch.Lines))
		for i, l := range batch.Lines {
			lines[i] = masker.mask(line(l))
		}
		if err := each(lines); err != nil {
			return LogTotals{}, true, err
		}
	}
}

// logsError maps a Kubernetes log stream's error: ctx's, or the worker's,
// as kubernetesError maps it.
func (k *Kubernetes) logsError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrWorkerTimeout
		}
		return context.Cause(ctx)
	}
	if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeCancelled {
		return context.Canceled
	}
	return kubernetesError(err)
}

// OpenKubeSession opens a terminal in a pod's container, through k8s.exec
// on any worker with credentials, and returns once the container runs,
// within SessionStartTimeout, or ErrWorkerTimeout, with the worker that
// serves it. ctx, which must have a deadline, bounds the session. The worker's not_found is the pod's or the
// container's, and conflict a container that doesn't run.
func (k *Kubernetes) OpenKubeSession(ctx context.Context, projectID string, req protocol.KubeExecRequest) (Session, Target,
	error) {
	st, t, err := KubernetesOpen(ctx, k, projectID, protocol.K8sExec, req)
	if err != nil {
		return nil, Target{}, err
	}
	errOf := func(err error) error { return k.sessionError(t.WorkerID, err) }
	type first struct {
		item protocol.SessionOutput
		err  error
	}
	got := make(chan first, 1)
	go func() {
		item, err := st.Recv()
		got <- first{item, err}
	}()
	timer := time.NewTimer(SessionStartTimeout)
	defer timer.Stop()
	select {
	case f := <-got:
		if f.err == nil && f.item.Started {
			return &streamSession{st: st, errOf: errOf}, t, nil
		}
		st.Close()
		if f.err == nil || errors.Is(f.err, io.EOF) {
			return nil, Target{}, fmt.Errorf("orchestrator: the terminal on the worker %s didn't say that it started",
				t.WorkerID)
		}
		return nil, Target{}, errOf(f.err)
	case <-timer.C:
		st.Close()
		return nil, Target{}, ErrWorkerTimeout
	}
}

// sessionError maps a Kubernetes terminal's error.
func (k *Kubernetes) sessionError(workerID string, err error) error {
	pe, ok := errors.AsType[*protocol.Error](err)
	if !ok {
		k.log.Error("a terminal failed", "worker_id", workerID, "error", err.Error())
		return fmt.Errorf("orchestrator: the terminal on the worker %s: %w", workerID, err)
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected:
		return ErrWorkerDisconnected
	case protocol.CodeBusy:
		return ErrSessionsBusy
	case protocol.CodeCancelled:
		return context.Canceled
	case protocol.CodeConflict:
		return ErrContainerNotRunning
	}
	return kubernetesError(err)
}

// The errors of a pod's container (K8S-08).
var (
	// ErrContainerNotRunning is a terminal in a pod's container that
	// doesn't run.
	ErrContainerNotRunning = apperr.New(apperr.Conflict, "container_not_running", "the pod's container isn't running")
	// ErrContainerRequired is a pod's logs, or terminal, without a
	// container, of a pod that has several: its details name them.
	ErrContainerRequired = apperr.New(apperr.Validation, "container_required",
		"the pod has several containers: name one with container")
	// ErrContainerNotFound is a container that the pod hasn't.
	ErrContainerNotFound = apperr.New(apperr.NotFound, "container_not_found", "the pod has no such container")
	// ErrNotKubernetes is a pod's logs or terminal in another type's project,
	// which the API refuses first, by the operation's x-cluster-type.
	ErrNotKubernetes = apperr.New(apperr.Validation, "cluster_type_mismatch",
		"the project isn't a kubernetes project: pods are a Kubernetes cluster's")
)

// PodContainer returns the pod's container: the one named, an app
// container or an init container, native sidecars included, as kubectl
// exec -c finds them (#221), or its only app container. A name that the pod
// hasn't is ErrContainerNotFound, and no name, of a pod of several app
// containers, ErrContainerRequired, whose details name them, in
// query.container: an init container is never the default.
func PodContainer(pod protocol.KubePodDetail, name string) (protocol.KubeContainer, error) {
	if name != "" {
		for _, c := range slices.Concat(pod.Containers, pod.InitContainers) {
			if c.Name == name {
				return c, nil
			}
		}
		return protocol.KubeContainer{}, ErrContainerNotFound
	}
	if len(pod.Containers) == 1 {
		return pod.Containers[0], nil
	}
	details := make([]apperr.Detail, len(pod.Containers))
	for i, c := range pod.Containers {
		details[i] = apperr.Detail{Location: "query.container", Message: c.Name}
	}
	return protocol.KubeContainer{}, ErrContainerRequired.WithDetails(details...)
}
