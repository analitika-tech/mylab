package deployments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/protocol"
)

// Preview is what a deploy would do to a stack's services, networks,
// configs and secrets, as a manager's worker answered it (DEP-09).
type Preview struct {
	protocol.StackPreview
	// RevisionNumber is the revision that it previews, or 0 for a file
	// that isn't saved.
	RevisionNumber int64
	// ObservedAt is when the worker answered.
	ObservedAt time.Time
}

// Preview says what a deploy of the project's stack's latest revision, or
// of content, a file that isn't saved, when it's set, would do, and
// changes nothing (DEP-09). The caller needs deployments.create, as a
// deploy does. The stack must exist (404); the file is planned as a deploy
// plans it, with its errors (422 stack_invalid, variables_missing,
// deploy_payload_too_large); and a manager's worker that serves
// swarm.preview_stack answers (503 cluster_unavailable, 504
// worker_timeout). The worker gets the plan without the configs' and
// secrets' data. A preview isn't audited, since it changes nothing: it's
// logged with the stack and the duration, as a query is. Its answer goes
// through the project's mask set, though it has no value of a variable.
func (s *Service) Preview(ctx context.Context, projectID, stackID string, content *string) (Preview, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return Preview{}, err
	}
	start := time.Now()
	st, rev, err := s.Stacks.Current(ctx, s.DB.Read(), projectID, stackID)
	if err != nil {
		return Preview{}, err
	}
	if content != nil {
		if len(*content) > stacks.MaxContentBytes {
			return Preview{}, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(
				apperr.Detail{Location: "body.content", Message: fmt.Sprintf("is longer than %d bytes", stacks.MaxContentBytes)})
		}
		sum := sha256.Sum256([]byte(*content))
		rev = stacks.Revision{Content: *content, ContentHash: hex.EncodeToString(sum[:])}
	}
	p, err := s.Planner.Plan(ctx, projectID, st.Name, rev)
	if err != nil {
		return Preview{}, err
	}
	defer p.Wipe()
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return Preview{}, err
	}
	payload, err := previewPayload(p)
	if err != nil {
		return Preview{}, err
	}
	answer, err := orc.Preview(ctx, projectID, payload)
	clear(payload)
	if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeBadRequest {
		// The worker loads the file as docker stack deploy would, which
		// may refuse what the master's validation passed.
		return Preview{}, stacks.ErrInvalid.WithDetails(apperr.Detail{Location: "content", Message: pe.Message})
	}
	if err != nil {
		return Preview{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return Preview{}, err
	}
	masked, err := json.Marshal(answer)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{RevisionNumber: rev.Number, ObservedAt: s.now().UTC()}
	if err := json.Unmarshal(set.Mask(masked), &out.StackPreview); err != nil {
		return Preview{}, fmt.Errorf("deployments: the preview, masked: %w", err)
	}
	s.Log.Info("previewed a deploy", "project_id", projectID, "stack_id", st.ID, "stack", st.Name,
		"revision_number", rev.Number, "duration", time.Since(start).String())
	return out, nil
}

// previewPayload returns the request of swarm.preview_stack of the plan,
// encoded: the deploy's, without the configs' and secrets' data. It holds
// the registries' passwords: the caller clears it once it's sent.
func previewPayload(p *plan.Plan) (json.RawMessage, error) {
	req := protocol.PreviewStackRequest{Stack: p.Stack, Compose: p.Compose, Env: make(map[string]string, len(p.Env))}
	for _, v := range p.Env {
		req.Env[v.Name] = string(v.Value.Reveal())
	}
	for _, o := range p.Objects {
		req.Objects = append(req.Objects, protocol.PreviewObject{Kind: o.Kind, Key: o.Key, Name: o.Name})
	}
	for _, a := range p.Auth {
		req.RegistryAuth = append(req.RegistryAuth, protocol.RegistryAuth{
			Host: a.Host, Username: a.Username, Password: string(a.Password.Reveal()),
		})
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("deployments: encode the preview's request: %w", err)
	}
	return b, nil
}
