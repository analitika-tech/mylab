package deployments

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/protocol"
)

// WorkloadRefresh is a refresh of a resource's workload (K8S-09): its
// images pinned to the digests that their tags name now, as a deployment
// of its resource, as Refresh is of a stack's service.
type WorkloadRefresh struct {
	// ResourceID and ResourceName are the resource that the workload's
	// label mylab.resource_id names, which the caller checked.
	ResourceID, ResourceName string
	// Namespace, Kind, in lower case, and Name name the workload.
	Namespace, Kind, Name string
	// Images are the workload's images, as the cluster has them, whose
	// registries' credentials the refresh hands to the worker.
	Images []string
	// Trigger is TriggerAPI, TriggerCLI or TriggerWebhook, and TokenID the
	// webhook token's, for TriggerWebhook.
	Trigger, TokenID string
	// Action is stacks.ActionRefresh, which "" is too, or
	// stacks.ActionRestart, which RestartWorkload sets (DEP-12): a restart
	// starts the workload's pods again, needs no Images, and is never a
	// webhook's.
	Action string
}

// action returns the refresh's action: refresh, or restart.
func (r WorkloadRefresh) action() string { return cmp.Or(r.Action, stacks.ActionRefresh) }

// RestartWorkload restarts the project's resource's workload (DEP-12): as
// RefreshWorkload, with the action restart, which starts its pods again,
// as kubectl rollout restart does. Without a worker that serves
// k8s.restart_workload, it's a 503 cluster_unavailable.
func (s *Service) RestartWorkload(ctx context.Context, projectID string, r WorkloadRefresh) (RefreshResult, error) {
	r.Action = stacks.ActionRestart
	return s.RefreshWorkload(ctx, projectID, r)
}

// key is the queue of the refresh: its resource's.
func (r WorkloadRefresh) key() string { return "resource:" + r.ResourceID }

// String names the workload, as the output and the logs do.
func (r WorkloadRefresh) String() string { return r.Kind + " " + r.Namespace + "/" + r.Name }

// RefreshWorkload refreshes the project's resource's workload: it creates
// its deployment, queued, with the action refresh and the workload, and
// executes it in the background, or, while another deployment of the
// resource is queued or running, waits for it to end, as Refresh does for
// a stack's service, and joins a refresh of the same workload that already
// waits. A webhook's refresh is the master's, by system; another needs the
// caller's deployments.create. Without a worker that serves
// k8s.refresh_workload, it's a 503 cluster_unavailable. A refresh that
// waits is kept in memory only.
func (s *Service) RefreshWorkload(ctx context.Context, projectID string, r WorkloadRefresh) (RefreshResult, error) {
	restart := r.action() == stacks.ActionRestart
	if restart && r.Trigger == TriggerWebhook {
		return RefreshResult{}, errWebhookRestart
	}
	if r.Trigger != TriggerWebhook {
		if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
			return RefreshResult{}, err
		}
	}
	if s.Kubernetes == nil {
		return RefreshResult{}, orchestrator.ErrKubernetesUnsupported
	}
	available := s.Kubernetes.RefreshWorkloadAvailable
	if restart {
		available = s.Kubernetes.RestartWorkloadAvailable
	}
	if err := available(ctx, projectID); err != nil {
		return RefreshResult{}, err
	}
	w := &waitingRefresh{ctx: context.WithoutCancel(ctx), projectID: projectID, workload: &r}
	if s.joins(r.key(), w) {
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	d, err := s.startWorkloadRefresh(ctx, projectID, r)
	if errors.Is(err, errBusy) {
		s.wait(r.key(), w)
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	if err != nil {
		return RefreshResult{}, err
	}
	return RefreshResult{Outcome: OutcomeStarted, Deployment: d}, nil
}

// startWorkloadRefresh creates the refresh's deployment, or the
// restart's, queued, unless the resource has an active deployment
// (errBusy), and executes it in the background.
func (s *Service) startWorkloadRefresh(ctx context.Context, projectID string, r WorkloadRefresh) (Deployment, error) {
	action := r.action()
	var auth []plan.Auth
	if action == stacks.ActionRefresh {
		var err error
		if auth, err = s.Planner.ImagesAuth(ctx, projectID, r.Images); err != nil {
			return Deployment{}, err
		}
	}
	wipe := func() {
		for _, a := range auth {
			a.Password.Wipe()
		}
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		wipe()
		return Deployment{}, err
	}

	id := ids.New()
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	a := &active{stream: output.NewStream(), cancel: cancel}
	s.mu.Lock()
	s.active[id] = a
	s.mu.Unlock()
	abandon := func() {
		s.abandon(id, cancel)
		wipe()
	}

	var d Deployment
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		active, err := q.ActiveResourceDeployments(ctx, queries.ActiveResourceDeploymentsParams{ProjectID: projectID,
			ResourceID: &r.ResourceID})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			return errBusy
		}
		// A webhook's refresh is the master's.
		var createdBy *string
		actor := audit.System
		details := audit.Details{"resource_id": r.ResourceID, "action": action, "namespace": r.Namespace,
			"kind": r.Kind, "name": r.Name, "trigger": r.Trigger}
		if r.Trigger == TriggerWebhook {
			details["webhook_token_id"] = r.TokenID
		} else {
			createdBy, actor = new(request.FromContext(ctx).Principal.ID), audit.Actor{}
		}
		row, err := q.CreateResourceDeployment(ctx, queries.CreateResourceDeploymentParams{
			ID: id, ProjectID: projectID, ResourceID: &r.ResourceID, Action: action,
			WorkloadNamespace: &r.Namespace, WorkloadKind: &r.Kind, WorkloadName: &r.Name, Trigger: r.Trigger,
			VariablesUsed: "[]", TimeoutSeconds: int64(s.defaultTimeout() / time.Second), CreatedAt: store.TimeToDB(s.now()),
			CreatedBy: createdBy,
		})
		if err != nil {
			if ae, ok := errors.AsType[*apperr.Error](deploymentErrors.Translate(err)); ok &&
				ae.Code == stacks.ErrDeploymentInProgress.Code {
				return errBusy
			}
			return deploymentErrors.Translate(err)
		}
		if d, err = deploymentOf(row, nil); err != nil {
			return err
		}
		if err := s.Audit.Record(ctx, q, audit.Event{
			Action: audit.DeploymentStarted, Actor: actor, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: details,
		}); err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		abandon()
		if errors.Is(err, errBusy) {
			return Deployment{}, errBusy
		}
		return Deployment{}, fmt.Errorf("deployments: %s the workload %s: %w", action, r, err)
	}

	if action == stacks.ActionRestart {
		payload, err := json.Marshal(protocol.KubeRestartRequest{ProjectID: projectID, ResourceID: r.ResourceID,
			Namespace: r.Namespace, Kind: r.Kind, Name: r.Name})
		if err != nil {
			abandon()
			return Deployment{}, err
		}
		s.wg.Add(1)
		go s.execute(runCtx, a, d, operation{
			header: []string{fmt.Sprintf("[mylab] restarting the %s of the resource %s: its pods start again", r,
				r.ResourceName)},
			run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
				return s.Kubernetes.RestartWorkload(ctx, projectID, payload, run)
			},
		}, set)
		return d, nil
	}

	req := protocol.KubeRefreshRequest{ProjectID: projectID, ResourceID: r.ResourceID, Namespace: r.Namespace,
		Kind: r.Kind, Name: r.Name}
	for _, au := range auth {
		req.Registries = append(req.Registries, protocol.KubeRegistry{Host: au.Host, Insecure: au.Insecure,
			Username: au.Username, Password: string(au.Password.Reveal())})
	}
	payload, err := json.Marshal(req)
	req.Registries = nil
	if err != nil {
		abandon()
		return Deployment{}, err
	}
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: []string{fmt.Sprintf("[mylab] refreshing the %s of the resource %s: the images that its tags name now",
			r, r.ResourceName)},
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			return s.Kubernetes.RefreshWorkload(ctx, projectID, payload, run)
		},
		done: func() {
			clear(payload)
			wipe()
		},
	}, set)
	return d, nil
}
