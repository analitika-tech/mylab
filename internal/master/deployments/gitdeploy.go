package deployments

import (
	"context"
	"errors"
	"fmt"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/stacks"
)

// TriggerGitOps is a git binding's auto-deploy (GIT-03): the master starts
// it, by system, on behalf of the binding's user, who is its creator.
const TriggerGitOps = "gitops"

// GitDeploy is a deploy that a git binding's sync starts, with its
// auto-deploy (GIT-03): of the latest revision of a stack, or of a
// resource, which the sync wrote, with the trigger gitops, on behalf of the
// binding's user, by system. It never replaces another deployment: it waits
// for the stack's, or the resource's, active one, in memory, as a refresh
// does (DEP-07), and a later one of the same stack or resource joins it.
type GitDeploy struct {
	// StackID or ResourceID names what it deploys, the other "".
	StackID, ResourceID string
	// BindingID is the binding's, and UserID its user's, the deployment's
	// creator, whose deployments.create the caller checked.
	BindingID, UserID string
	// Path is the file, from the repository's root, and Commit and Subject
	// the commit that the sync read, and the first line of its message.
	Path, Commit, Subject string
	// Check, when it's set, returns why the deploy may no longer start,
	// or nil: it runs before it starts, after a wait too, when the binding's
	// auto-deploy may be off, the object detached or paused, or the user
	// without the permission.
	Check func(ctx context.Context) error
}

// key is the queue of the deploy: its stack's or its resource's, which a
// refresh's waits in too.
func (g GitDeploy) key() string {
	if g.StackID != "" {
		return "stack:" + g.StackID
	}
	return "resource:" + g.ResourceID
}

// creator returns the ID of the user who creates a deployment: the
// binding's user for a git binding's, else the request's principal.
func (g *GitDeploy) creator(ctx context.Context) string {
	if g == nil {
		return request.FromContext(ctx).Principal.ID
	}
	return g.UserID
}

// translate returns errBusy for a git binding's deploy that the index of
// the active deployments refused, as one that raced it was created
// meanwhile: it waits for it. Else err.
func (g *GitDeploy) translate(err error) error {
	if ae, ok := errors.AsType[*apperr.Error](err); ok && g != nil && ae.Code == stacks.ErrDeploymentInProgress.Code {
		return errBusy
	}
	return err
}

// event returns ev, by system, with the binding, the file and the commit,
// for a git binding's deploy, which no request starts.
func (g *GitDeploy) event(ev audit.Event) audit.Event {
	if g == nil {
		return ev
	}
	ev.Actor = audit.System
	ev.Details["trigger"], ev.Details["binding_id"], ev.Details["path"], ev.Details["commit"] =
		TriggerGitOps, g.BindingID, g.Path, g.Commit
	return ev
}

// header returns the output's line that says where a git binding's deploy
// comes from.
func (g *GitDeploy) header() []string {
	if g == nil {
		return nil
	}
	commit := g.Commit
	if len(commit) > 12 {
		commit = commit[:12]
	}
	return []string{fmt.Sprintf("[mylab] auto-deploy of %s at the commit %s: %s", g.Path, commit, g.Subject)}
}

// DeployFromGit starts a git binding's deploy (GIT-03) of the project's
// stack's or resource's latest revision, and returns OutcomeStarted, with
// the deployment, queued, or OutcomeQueued: it waits for the stack's or the
// resource's active deployment, and a deploy of the same that waits
// already takes its place. Its errors are a deploy's: the plan's, the
// timeout's and the cluster's, and Check's, before it's created. It checks
// no permission: the caller checked the binding's user's deployments.create,
// and Check checks it again after a wait. A deploy that waits is kept in
// memory only: a restart of the master forgets it.
func (s *Service) DeployFromGit(ctx context.Context, projectID string, g GitDeploy) (RefreshResult, error) {
	w := &waitingRefresh{ctx: context.WithoutCancel(ctx), projectID: projectID, git: &g}
	if s.joins(g.key(), w) {
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	d, err := s.startGitDeploy(ctx, projectID, g)
	if errors.Is(err, errBusy) {
		s.wait(g.key(), w)
		return RefreshResult{Outcome: OutcomeQueued}, nil
	}
	if err != nil {
		return RefreshResult{}, err
	}
	return RefreshResult{Outcome: OutcomeStarted, Deployment: d}, nil
}

// startGitDeploy creates the git binding's deploy, queued, unless its stack
// or its resource has an active deployment (errBusy), and executes it in
// the background.
func (s *Service) startGitDeploy(ctx context.Context, projectID string, g GitDeploy) (Deployment, error) {
	if g.Check != nil {
		if err := g.Check(ctx); err != nil {
			return Deployment{}, err
		}
	}
	if g.StackID == "" {
		return s.deployResource(ctx, projectID, g.ResourceID, NewDeployment{Trigger: TriggerGitOps}, &g)
	}
	st, rev, err := s.Stacks.Current(ctx, s.DB.Read(), projectID, g.StackID)
	if err != nil {
		return Deployment{}, err
	}
	d, _, err := s.start(ctx, projectID, st, rev, 0, TriggerGitOps, nil, &g)
	return d, err
}
