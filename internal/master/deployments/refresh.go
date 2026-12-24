package deployments

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// Refresh is a refresh of a stack's service (DEP-07): an update of the
// service to its own image, which pins it to the digest that its tag
// names now, as a deployment of its stack.
type Refresh struct {
	// StackID and StackName are the project's stack that the service's
	// namespace label names.
	StackID, StackName string
	// Service is the service's name, and ServiceID its ID, which the
	// caller resolved from the exact name.
	Service, ServiceID string
	// Image is the service's com.docker.stack.image label, whose
	// registry's credentials the refresh hands to the Swarm. The worker
	// reads the label itself.
	Image string
	// Trigger is TriggerAPI, TriggerCLI or TriggerWebhook.
	Trigger string
	// TokenID is the webhook token's, for TriggerWebhook, which the audit
	// events name.
	TokenID string
	// Action is stacks.ActionRefresh, which "" is too, or
	// stacks.ActionRestart, which Restart sets (DEP-12): a restart starts
	// the service's tasks again, needs no Image, and is never a webhook's.
	Action string
}

// action returns the refresh's action: refresh, or restart.
func (r Refresh) action() string { return cmp.Or(r.Action, stacks.ActionRefresh) }

// The outcomes of a refresh.
const (
	// OutcomeStarted is a refresh whose deployment was created, queued.
	OutcomeStarted = "started"
	// OutcomeQueued is a refresh that waits for its stack's active
	// deployment to end, in memory, and that a refresh of the same
	// service, which comes while it waits, joins.
	OutcomeQueued = "queued"
)

// RefreshResult is how Refresh went: OutcomeStarted, with the deployment,
// or OutcomeQueued, without one yet.
type RefreshResult struct {
	Outcome    string
	Deployment Deployment
}

// waitingRefresh is a refresh that waits for its stack's, or its
// resource's, active deployment to end: a service's, r, or a workload's;
// or a git binding's deploy, git (GIT-03).
type waitingRefresh struct {
	// ctx is its first request's, without its cancel and deadline: its
	// principal, IP address and user agent, which the audit records once
	// it starts.
	ctx       context.Context
	projectID string
	r         Refresh
	workload  *WorkloadRefresh
	git       *GitDeploy
}

// same reports whether two refreshes refresh the same target, or two
// restarts restart it, or two git binding's deploys deploy it.
func (w *waitingRefresh) same(o *waitingRefresh) bool {
	if w.projectID != o.projectID || (w.git == nil) != (o.git == nil) {
		return false
	}
	if w.git != nil {
		return w.git.key() == o.git.key()
	}
	if (w.workload == nil) != (o.workload == nil) {
		return false
	}
	if w.workload != nil {
		return w.workload.String() == o.workload.String() && w.workload.action() == o.workload.action()
	}
	return w.r.Service == o.r.Service && w.r.action() == o.r.action()
}

// waitKey is the queue of a deployment's refreshes: its stack's, or its
// resource's.
func waitKey(d Deployment) string {
	if d.StackID != "" {
		return "stack:" + d.StackID
	}
	return "resource:" + d.ResourceID
}

// key is the queue of a service's refresh: its stack's.
func (r Refresh) key() string { return "stack:" + r.StackID }

// errBusy is a refresh whose stack has a deployment queued or running.
var errBusy = errors.New("deployments: the stack has an active deployment")

// errWebhookRestart is a restart that names a webhook as its trigger: only
// a refresh may be a webhook's.
var errWebhookRestart = errors.New("deployments: a restart is never a webhook's")

// Restart restarts the project's stack's service (DEP-12): as Refresh,
// with the action restart, which starts the service's tasks again, as
// docker service update --force does, and changes nothing else. Without a
// manager's worker that serves swarm.restart_service, it's a 503
// cluster_unavailable.
func (s *Service) Restart(ctx context.Context, projectID string, r Refresh) (RefreshResult, error) {
	r.Action = stacks.ActionRestart
	return s.Refresh(ctx, projectID, r)
}

// Refresh refreshes the project's stack's service: it creates its
// deployment, queued, and executes it in the background, as Create does,
// with the action refresh, the service's name and the trigger, or, while
// another deployment of the stack is queued or running, waits for it to
// end, and joins a refresh of the same service that already waits. A
// webhook's refresh is the master's, by system; another needs the
// caller's deployments.create. Without a manager's worker that serves
// swarm.refresh_service, it's a 503 cluster_unavailable. A refresh that
// waits is kept in memory only: a restart of the master forgets it.
func (s *Service) Refresh(ctx context.Context, projectID string, r Refresh) (RefreshResult, error) {
	restart := r.action() == stacks.ActionRestart
	if restart && r.Trigger == TriggerWebhook {
		return RefreshResult{}, errWebhookRestart
	}
	if r.Trigger != TriggerWebhook {
		if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
			return RefreshResult{}, err
		}
	}
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return RefreshResult{}, err
	}
	available := orc.RefreshAvailable
	if restart {
		available = orc.RestartAvailable
	}
	if err := available(ctx, projectID); err != nil {
		return RefreshResult{}, err
	}
	w := &waitingRefresh{ctx: context.WithoutCancel(ctx), projectID: projectID, r: r}
	if s.joins(r.key(), w) {
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	d, err := s.startRefresh(ctx, projectID, r, orc)
	if errors.Is(err, errBusy) {
		s.wait(r.key(), w)
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	if err != nil {
		return RefreshResult{}, err
	}
	return RefreshResult{Outcome: OutcomeStarted, Deployment: d}, nil
}

// joins reports whether a refresh of the same target waits already in the
// queue, which the refresh joins.
func (s *Service) joins(key string, w *waitingRefresh) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.waiting[key] {
		if o.same(w) {
			return true
		}
	}
	return false
}

// wait queues the refresh behind its stack's or resource's active
// deployment, unless a refresh of the same target waits already. The
// deployment may have ended between the refresh's check and now, so it
// tries to start the queue's waiting refreshes at once.
func (s *Service) wait(key string, w *waitingRefresh) {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	for _, o := range s.waiting[key] {
		if o.same(w) {
			s.mu.Unlock()
			return
		}
	}
	s.waiting[key] = append(s.waiting[key], w)
	s.mu.Unlock()
	s.startWaiting(key)
}

// startWaiting starts the queue's first waiting refresh, unless its stack,
// or resource, has an active deployment still, which keeps it waiting
// until that one ends. One that can't start any more, as when the stack or
// the cluster is gone, is dropped, with a warning.
func (s *Service) startWaiting(key string) {
	s.mu.Lock()
	queue := s.waiting[key]
	if s.stopping || len(queue) == 0 {
		s.mu.Unlock()
		return
	}
	w := queue[0]
	s.waiting[key] = queue[1:]
	if len(queue) == 1 {
		delete(s.waiting, key)
	}
	s.mu.Unlock()

	var err error
	log := s.Log.With("project_id", w.projectID, "queue", key)
	why, err := s.tokenEnded(w)
	switch {
	case err != nil:
	case why != "":
		err = fmt.Errorf("deployments: it may not start: %s", why)
	case w.git != nil:
		log = log.With("git_binding_id", w.git.BindingID, "path", w.git.Path)
		_, err = s.startGitDeploy(w.ctx, w.projectID, *w.git)
	case w.workload != nil:
		log = log.With("workload", w.workload.String())
		_, err = s.startWorkloadRefresh(w.ctx, w.projectID, *w.workload)
	default:
		log = log.With("service", w.r.Service)
		var orc orchestrator.Orchestrator
		if orc, err = s.orchestrator(w.ctx, w.projectID); err == nil {
			_, err = s.startRefresh(w.ctx, w.projectID, w.r, orc)
		}
	}
	switch {
	case errors.Is(err, errBusy):
		s.mu.Lock()
		if !s.stopping {
			s.waiting[key] = append([]*waitingRefresh{w}, s.waiting[key]...)
		}
		s.mu.Unlock()
	case err != nil:
		log.Warn("a refresh, or an auto-deploy, that waited for a deployment couldn't start", "error", err.Error())
		s.startWaiting(key)
	}
}

// tokenEnded returns why the waiting refresh may no longer start, when the
// personal access token behind it ended while it waited, by its expiry too
// (LATER-01): the token of its request, or the one that created or last
// rotated its webhook; or "". A git binding's deploy has its own check.
func (s *Service) tokenEnded(w *waitingRefresh) (string, error) {
	var patID, webhook string
	if t := request.FromContext(w.ctx).Principal.Token; t != nil {
		patID = t.ID
	}
	switch {
	case w.git != nil:
		return "", nil
	case w.workload != nil && w.workload.Trigger == TriggerWebhook:
		webhook = w.workload.TokenID
	case w.workload == nil && w.r.Trigger == TriggerWebhook:
		webhook = w.r.TokenID
	}
	if webhook != "" {
		id, err := s.DB.Read().GetWebhookTokenPAT(w.ctx, queries.GetWebhookTokenPATParams{ProjectID: w.projectID, ID: webhook})
		switch {
		case err == nil && id != nil:
			patID = *id
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return "", err
		}
	}
	if patID == "" {
		return "", nil
	}
	ended, err := pats.Ended(w.ctx, s.DB.Read(), patID, s.now())
	if err != nil || ended == "" {
		return "", err
	}
	return pats.Stopped(ended), nil
}

// startRefresh creates the refresh's deployment, or the restart's,
// queued, unless the stack has an active deployment (errBusy), and
// executes it in the background.
func (s *Service) startRefresh(ctx context.Context, projectID string, r Refresh, orc orchestrator.Orchestrator) (Deployment, error) {
	action := r.action()
	var auth []plan.Auth
	if action == stacks.ActionRefresh {
		var err error
		if auth, err = s.Planner.RegistryAuth(ctx, projectID, r.Image); err != nil {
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
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		cancel(nil)
		wipe()
	}

	var d Deployment
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		active, err := q.ActiveStackDeployments(ctx, queries.ActiveStackDeploymentsParams{ProjectID: projectID, StackID: &r.StackID})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			return errBusy
		}
		// A webhook's refresh is the master's.
		var createdBy *string
		actor := audit.System
		details := audit.Details{"stack_id": r.StackID, "action": action, "service_name": r.Service,
			"trigger": r.Trigger}
		if r.Trigger == TriggerWebhook {
			details["webhook_token_id"] = r.TokenID
		} else {
			createdBy, actor = new(request.FromContext(ctx).Principal.ID), audit.Actor{}
		}
		row, err := q.CreateStackDeployment(ctx, queries.CreateStackDeploymentParams{
			ID: id, ProjectID: projectID, StackID: &r.StackID, Action: action, ServiceName: &r.Service,
			Trigger: r.Trigger, VariablesUsed: "[]", TimeoutSeconds: int64(s.defaultTimeout() / time.Second),
			CreatedAt: store.TimeToDB(s.now()), CreatedBy: createdBy,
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
		return Deployment{}, fmt.Errorf("deployments: %s the service %s: %w", action, r.Service, err)
	}

	if action == stacks.ActionRestart {
		payload, err := json.Marshal(protocol.RestartServiceRequest{ServiceID: r.ServiceID})
		if err != nil {
			abandon()
			return Deployment{}, err
		}
		s.wg.Add(1)
		go s.execute(runCtx, a, d, operation{
			header: []string{fmt.Sprintf("[mylab] restarting the service %s of the stack %s: its tasks start again",
				r.Service, r.StackName)},
			run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
				return orc.Restart(ctx, projectID, payload, run)
			},
		}, set)
		return d, nil
	}
	req := protocol.RefreshServiceRequest{ServiceID: r.ServiceID}
	for _, au := range auth {
		req.RegistryAuth = append(req.RegistryAuth, protocol.RegistryAuth{Host: au.Host, Username: au.Username,
			Password: string(au.Password.Reveal())})
	}
	payload, err := json.Marshal(req)
	req.RegistryAuth = nil
	if err != nil {
		abandon()
		return Deployment{}, err
	}
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: []string{fmt.Sprintf("[mylab] refreshing the service %s of the stack %s: the image that %s names now",
			r.Service, r.StackName, r.Image)},
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			return orc.Refresh(ctx, projectID, payload, run)
		},
		done: func() {
			clear(payload)
			wipe()
		},
	}, set)
	return d, nil
}
