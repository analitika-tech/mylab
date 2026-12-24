package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

// PreviewTimeout is how long a preview waits for a manager's answer: it
// resolves each image's tag with its registry, which a deploy does too
// (DEP-09).
const PreviewTimeout = 60 * time.Second

// Preview sends the preview's request, swarm.preview_stack's, encoded, to
// the first candidate that serves the command and confirms that it's a
// manager, as Deploy does, since it carries the registries' credentials,
// and returns its answer. not_manager, worker_disconnected and busy are
// retried once, on the next candidate. Its errors: ErrClusterUnavailable
// without a candidate, or with Docker's message; ErrWorkerTimeout; the
// worker's bad_request, a *protocol.Error, when it can't load the file as
// docker stack deploy would; or internal ones.
func (s *Swarm) Preview(ctx context.Context, projectID string, payload json.RawMessage) (protocol.StackPreview, error) {
	cands, err := s.candidates(ctx, projectID, protocol.CmdSwarmPreviewStack)
	if err != nil {
		return protocol.StackPreview{}, err
	}
	if len(cands) == 0 {
		// Managers' workers that are connected, and don't serve it, are
		// older than the command.
		if old, err := s.candidates(ctx, projectID, ""); err == nil && len(old) > 0 {
			return protocol.StackPreview{}, clusterUnavailable("no manager's worker serves " + protocol.CmdSwarmPreviewStack +
				": they're older than the master, and labctl run worker-install --builtin --follow installs its version")
		}
	}
	retried := false
	for _, t := range cands {
		if !s.confirm(ctx, t, protocol.CmdSwarmPreviewStack) {
			continue
		}
		raw, err := s.previewOn(ctx, t, payload)
		if err == nil {
			return decode[protocol.StackPreview](raw, protocol.CmdSwarmPreviewStack)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return protocol.StackPreview{}, ErrWorkerTimeout
		}
		pe, ok := errors.AsType[*protocol.Error](err)
		if !ok {
			return protocol.StackPreview{}, err
		}
		switch pe.Code {
		case protocol.CodeNotManager, protocol.CodeWorkerDisconnected, protocol.CodeWorkerUnavailable, protocol.CodeBusy,
			protocol.CodeDockerUnavailable:
			if !retried {
				retried = true
				continue
			}
			return protocol.StackPreview{}, ErrClusterUnavailable
		case protocol.CodeDeadlineExceeded:
			return protocol.StackPreview{}, ErrWorkerTimeout
		case protocol.CodeDockerError:
			return protocol.StackPreview{}, clusterUnavailable(pe.Message)
		case protocol.CodeBadRequest:
			return protocol.StackPreview{}, pe
		default:
			s.log.Error("a preview failed", "worker_id", t.WorkerID, "code", pe.Code, "error", pe.Message)
			return protocol.StackPreview{}, pe
		}
	}
	return protocol.StackPreview{}, ErrClusterUnavailable
}

// previewOn calls swarm.preview_stack on the target, with PreviewTimeout.
func (s *Swarm) previewOn(ctx context.Context, t Target, payload json.RawMessage) (json.RawMessage, error) {
	m, err := s.gw.Mux(t.WorkerID, protocol.CmdSwarmPreviewStack)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, PreviewTimeout)
	defer cancel()
	raw, err := m.CallRaw(ctx, protocol.CmdSwarmPreviewStack, payload)
	if err != nil && ctx.Err() != nil {
		return nil, context.DeadlineExceeded
	}
	return raw, err
}
