package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/analitika-tech/myLab/protocol"
)

// The codes of a resource's failed deployment's last line (K8S-06),
// besides cluster_unavailable, worker_disconnected and timeout.
const (
	// CodeRolloutFailed is a workload whose pod didn't come up, with its
	// reason, such as ImagePullBackOff.
	CodeRolloutFailed = protocol.CodeRolloutFailed
	// CodeApplyConflict is an object's fields that another field manager
	// owns, which a deploy never takes over.
	CodeApplyConflict = "apply_conflict"
	// CodeApplyRejected is an object that the API server refused: invalid,
	// refused by admission, or of a kind that the cluster doesn't serve.
	CodeApplyRejected = "apply_rejected"
	// CodeKubernetesError is any other error of the API server's.
	CodeKubernetesError = "kubernetes_error"
	// CodeRegistryError is an image's registry that refused, or couldn't
	// answer, the digest of a tag that a refresh resolves (K8S-09).
	CodeRegistryError = protocol.CodeRegistryError
)

// KubeFailureCodes are the codes of a resource's failed deployment's last
// line that are the Kubernetes orchestrator's.
var KubeFailureCodes = []string{CodeRolloutFailed, CodeApplyConflict, CodeApplyRejected, CodeClusterForbidden,
	CodeKubernetesError, CodeRegistryError}

// DryRunTimeout is how long a preview of a resource may take: a server-side
// dry run of each object, then the lists that pruning would make.
const DryRunTimeout = 60 * time.Second

// ApplyAvailable returns ErrNoKubernetesWorker unless a worker of the
// project that serves k8s.apply is connected, with its Kubernetes ready.
func (k *Kubernetes) ApplyAvailable(ctx context.Context, projectID string) error {
	cands, err := k.candidates(ctx, projectID, protocol.CmdK8sApply)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return ErrNoKubernetesWorker
	}
	return nil
}

// Apply sends a resource's deploy, k8s.apply's request as the planner
// encoded it, to the first candidate that takes it, the next one when the
// first can't, before any output, and hands its output to run until it
// ends or ctx is done, whose deadline is the deploy's timeout, which the
// worker gets. It returns the worker's end, or a *Failure, or ctx's cause.
func (k *Kubernetes) Apply(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return k.stream(ctx, projectID, protocol.CmdK8sApply, "deploy", payload, run, func(raw json.RawMessage) (Result, error) {
		var end protocol.KubeApplyEnd
		err := json.Unmarshal(raw, &end)
		return Result{Applied: end}, err
	})
}

// RefreshWorkloadAvailable is ApplyAvailable for k8s.refresh_workload (K8S-09):
// ErrNoKubernetesWorker unless a worker of the project serves it.
func (k *Kubernetes) RefreshWorkloadAvailable(ctx context.Context, projectID string) error {
	cands, err := k.candidates(ctx, projectID, protocol.CmdK8sRefreshWorkload)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return ErrNoKubernetesWorker
	}
	return nil
}

// RefreshWorkload sends a workload's refresh, k8s.refresh_workload's
// request, encoded, as Apply sends a deploy (K8S-09).
func (k *Kubernetes) RefreshWorkload(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return k.stream(ctx, projectID, protocol.CmdK8sRefreshWorkload, "refresh", payload, run, func(raw json.RawMessage) (Result, error) {
		var end protocol.KubeRefreshEnd
		err := json.Unmarshal(raw, &end)
		return Result{KubeRefreshed: end}, err
	})
}

// RestartWorkloadAvailable is ApplyAvailable for k8s.restart_workload
// (DEP-12): ErrNoKubernetesWorker unless a worker of the project serves it.
func (k *Kubernetes) RestartWorkloadAvailable(ctx context.Context, projectID string) error {
	cands, err := k.candidates(ctx, projectID, protocol.CmdK8sRestartWorkload)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return ErrNoKubernetesWorker
	}
	return nil
}

// RestartWorkload sends a workload's restart, k8s.restart_workload's
// request, encoded, as Apply sends a deploy (DEP-12).
func (k *Kubernetes) RestartWorkload(ctx context.Context, projectID string, payload json.RawMessage, run Run) (Result, error) {
	return k.stream(ctx, projectID, protocol.CmdK8sRestartWorkload, "restart", payload, run, func(raw json.RawMessage) (Result, error) {
		var end protocol.KubeRestartEnd
		err := json.Unmarshal(raw, &end)
		return Result{KubeRestarted: end}, err
	})
}

// RemoveResource sends a resource's removal, k8s.remove's request, as Apply
// sends a deploy.
func (k *Kubernetes) RemoveResource(ctx context.Context, projectID string, req protocol.KubeRemoveRequest, run Run) (Result, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return Result{}, err
	}
	return k.stream(ctx, projectID, protocol.CmdK8sRemove, "removal", payload, run, func(raw json.RawMessage) (Result, error) {
		var end protocol.KubeRemoveEnd
		err := json.Unmarshal(raw, &end)
		return Result{KubeRemoved: end}, err
	})
}

// DryRun asks the first candidate that serves k8s.dry_run what a deploy of
// the request, as the planner encoded it, would do, within DryRunTimeout,
// the next one when the first can't. The worker's bad_request goes back as
// it is; its other errors are mapped as a read's.
func (k *Kubernetes) DryRun(ctx context.Context, projectID string, payload json.RawMessage) (protocol.KubePreview, error) {
	cands, err := k.candidates(ctx, projectID, protocol.CmdK8sDryRun)
	if err != nil {
		return protocol.KubePreview{}, err
	}
	if len(cands) == 0 {
		return protocol.KubePreview{}, ErrNoKubernetesWorker
	}
	var lastErr error
	for i, t := range cands {
		if i > 1 {
			break
		}
		raw, err := k.callOne(ctx, t, protocol.CmdK8sDryRun, payload, DryRunTimeout)
		if err == nil {
			var out protocol.KubePreview
			if err := json.Unmarshal(raw, &out); err != nil {
				return protocol.KubePreview{}, fmt.Errorf("orchestrator: the answer of k8s.dry_run doesn't decode: %w", err)
			}
			k.answered(projectID, t.WorkerID)
			return out, nil
		}
		lastErr = err
		if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeBadRequest {
			return protocol.KubePreview{}, pe
		}
		if !kubeRetryable(err) {
			return protocol.KubePreview{}, kubernetesError(err)
		}
	}
	return protocol.KubePreview{}, kubernetesError(lastErr)
}

// ObjectOwners asks the first candidate that serves k8s.object_owners whose
// the cluster-scoped objects of a deploy are, by their labels (K8S-14), the
// next one when the first can't, as a read: ErrNoKubernetesWorker when none
// serves it, as a worker older than K8S-14 doesn't.
func (k *Kubernetes) ObjectOwners(ctx context.Context, projectID string, req protocol.KubeObjectOwnersRequest) (protocol.KubeObjectOwners, error) {
	out, _, err := KubernetesCall(ctx, k, projectID, protocol.K8sObjectOwners, req)
	return out, err
}

// stream runs the streaming command cmd on the first candidate that takes
// it: one that can't be opened, or that fails as a worker that can't
// answer before any output, gives way to the next one, once.
func (k *Kubernetes) stream(ctx context.Context, projectID, cmd, what string, payload json.RawMessage, run Run,
	end func(json.RawMessage) (Result, error)) (Result, error) {
	cands, err := k.candidates(ctx, projectID, cmd)
	if err != nil {
		return Result{}, err
	}
	if len(cands) == 0 {
		return Result{}, &Failure{Code: CodeClusterUnavailable, Message: ErrNoKubernetesWorker.Message}
	}
	var lastErr error
	for i, t := range cands {
		if i > 1 {
			break
		}
		res, started, err := k.streamOn(ctx, t, cmd, what, payload, run, end)
		if err == nil {
			k.answered(projectID, t.WorkerID)
			return res, nil
		}
		lastErr = err
		if started || ctx.Err() != nil {
			return Result{}, err
		}
		if f, ok := AsFailure(err); !ok || (f.Code != CodeWorkerDisconnected && f.Code != CodeClusterUnavailable) {
			return Result{}, err
		}
		k.log.Info("a worker couldn't take a Kubernetes "+what+": trying the next one", "worker_id", t.WorkerID,
			"error", err.Error())
	}
	return Result{}, lastErr
}

// streamOn runs cmd on the target, and reports whether any output came.
func (k *Kubernetes) streamOn(ctx context.Context, t Target, cmd, what string, payload json.RawMessage, run Run,
	end func(json.RawMessage) (Result, error)) (Result, bool, error) {
	m, err := k.gw.Mux(t.WorkerID, cmd)
	if err != nil {
		return Result{}, false, kubeFailureOf(ctx, what, err)
	}
	st, err := m.OpenRaw(ctx, cmd, payload)
	if err != nil {
		return Result{}, false, kubeFailureOf(ctx, what, err)
	}
	defer st.Close()
	if run.Dispatched != nil {
		run.Dispatched(t)
	}
	started := false
	for {
		p, err := st.Recv()
		if errors.Is(err, io.EOF) {
			res, err := end(st.End())
			if err != nil {
				return Result{}, true, &Failure{Code: CodeKubernetesError, Message: "the worker's end doesn't decode: " + err.Error()}
			}
			return res, true, nil
		}
		if err != nil {
			return Result{}, started, kubeFailureOf(ctx, what, err)
		}
		var item protocol.DeployOutput
		if err := json.Unmarshal(p, &item); err != nil {
			return Result{}, true, &Failure{Code: CodeKubernetesError, Message: "the worker's output doesn't decode: " + err.Error()}
		}
		started = true
		if _, err := io.WriteString(run.Output, item.Text); err != nil {
			// The output can't be stored: the caller cancels ctx.
			return Result{}, true, err
		}
	}
}

// kubeFailureOf returns the Failure of a Kubernetes deploy's or removal's
// error: ctx's cause when ctx was cancelled, a timeout when its deadline
// passed, with the worker's message when it ended first, and otherwise
// the worker's error by its code. what names the operation.
func kubeFailureOf(ctx context.Context, what string, err error) error {
	timedOut := &Failure{Code: CodeTimeout, Message: "the " + what + " took longer than its timeout: the resource may be " +
		"partly applied; nothing is rolled back"}
	switch what {
	case "removal":
		timedOut.Message = "the removal took longer than its timeout: the resource's objects may be partly removed"
	case "refresh", "restart":
		timedOut.Message = "the " + what + " took longer than its timeout: the workload may be partly rolled out; " +
			"nothing is rolled back"
	}
	pe, isProtocol := errors.AsType[*protocol.Error](err)
	if isProtocol && pe.Code == protocol.CodeDeadlineExceeded && ctx.Err() == nil {
		// The worker's own, before the deadline, which names what's still
		// rolling out, or what's left.
		timedOut.Message = pe.Message
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return timedOut
		}
		return context.Cause(ctx)
	}
	if !isProtocol {
		return &Failure{Code: CodeKubernetesError, Message: err.Error()}
	}
	switch pe.Code {
	case protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable:
		return &Failure{Code: CodeWorkerDisconnected, Message: "the worker's connection dropped during the " + what +
			", whose outcome is unknown: check the resource's objects before trying again"}
	case protocol.CodeBusy, protocol.CodeUnsupportedCommand:
		return &Failure{Code: CodeWorkerDisconnected, Message: "the worker couldn't take the " + what + ": " + pe.Message}
	case protocol.CodeDeadlineExceeded:
		return timedOut
	case protocol.CodeRolloutFailed:
		return &Failure{Code: CodeRolloutFailed, Message: pe.Message}
	case protocol.CodeConflict:
		return &Failure{Code: CodeApplyConflict, Message: pe.Message}
	case protocol.CodeBadRequest, protocol.CodeNotFound:
		return &Failure{Code: CodeApplyRejected, Message: pe.Message}
	case protocol.CodeClusterForbidden:
		return &Failure{Code: CodeClusterForbidden, Message: pe.Message}
	case protocol.CodeRegistryError:
		return &Failure{Code: CodeRegistryError, Message: pe.Message}
	case protocol.CodeClusterUnavailable:
		return &Failure{Code: CodeClusterUnavailable, Message: pe.Message}
	default:
		return &Failure{Code: CodeKubernetesError, Message: fmt.Sprintf("%s: %s", pe.Code, pe.Message)}
	}
}
