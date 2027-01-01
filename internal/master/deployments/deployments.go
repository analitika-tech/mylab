// Package deployments is the deployments of the projects' stacks (DESIGN
// §5, §8, §9.5, §11, P21, P22): the service that starts a deploy of a
// stack's latest revision, or of a revision that it restores, lists and
// reads the deployments, cancels one, and streams and replays their output.
//
// A deployment is created queued, once the deploy planner (DEP-04) has
// planned it and a manager's worker is connected. It runs in the
// background: the project's orchestrator routes it to a manager, which
// makes it running, on that worker, and it ends succeeded when docker
// stack deploy exits 0, failed, or cancelled. Its output goes through the
// pipeline that playbook runs use (output), masked with the project's mask
// set as it was when the deployment started, on top of the worker's own
// masking. A failed deployment explains itself in its output's last line:
// [mylab] failed: <code>: <message>.
package deployments

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/resources"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

// TargetType is the target type of the audit events about deployments.
const TargetType = "deployment"

// The timeouts of deploys: DefaultTimeout is a deployment's that sets
// none, unless MYLAB_DEPLOY_DEFAULT_TIMEOUT, Deps.DefaultTimeout, says
// otherwise (DEP-10).
const (
	MinTimeout     = 60 * time.Second
	MaxTimeout     = 3600 * time.Second
	DefaultTimeout = 300 * time.Second
)

// The triggers of deployments: what started one.
const (
	// TriggerAPI is the API's, by a user's request.
	TriggerAPI = "api"
	// TriggerCLI is the CLI's, which the request names (DEP-07, LATER-02).
	// Anyone may name it: it informs, and isn't a security boundary.
	TriggerCLI = "cli"
	// TriggerWebhook is a service webhook's refresh, which the master
	// creates: it has no user as its creator (DEP-07).
	TriggerWebhook = "webhook"
)

// The codes of a failed deployment's last line of output, besides the
// orchestrator's.
const (
	// CodeDeployFailed is docker stack deploy's exit with a status other
	// than 0.
	CodeDeployFailed = "deploy_failed"
	// CodeMasterRestarted is a deployment that the master's restart, or
	// stop, interrupted.
	CodeMasterRestarted = "master_restarted"
	// CodeOutputPersistFailed is a deployment whose output the master
	// couldn't store, which it then cancelled.
	CodeOutputPersistFailed = "output_persist_failed"
)

// FailureCodes are the codes of a failed deployment's last line, in the
// order of the API's documentation.
var FailureCodes = []string{
	CodeDeployFailed, orchestrator.CodeClusterUnavailable, orchestrator.CodeWorkerDisconnected,
	orchestrator.CodeTimeout, orchestrator.CodeNotManager, orchestrator.CodeDockerUnavailable,
	orchestrator.CodeDockerError, orchestrator.CodeRolloutFailed, CodeMasterRestarted, CodeOutputPersistFailed,
}

// ResourceFailureCodes are the codes of a resource's failed deployment's
// last line (K8S-06), in the order of the API's documentation.
var ResourceFailureCodes = append([]string{orchestrator.CodeClusterUnavailable, orchestrator.CodeWorkerDisconnected,
	orchestrator.CodeTimeout}, append(orchestrator.KubeFailureCodes, CodeMasterRestarted, CodeOutputPersistFailed)...)

// FailedPrefix starts a failed deployment's last line of output, which
// the code and the message follow: [mylab] failed: <code>: <message>.
const FailedPrefix = "[mylab] failed: "

// RestartedLine is the last line of a deployment that a restart of the
// master interrupted.
const RestartedLine = FailedPrefix + CodeMasterRestarted + ": the outcome is unknown"

var (
	// ErrNotFound is a deployment that doesn't exist, or another
	// project's.
	ErrNotFound = apperr.New(apperr.NotFound, "deployment_not_found", "the deployment doesn't exist")
	// ErrFinished is a cancel of a deployment that has finished.
	ErrFinished = apperr.New(apperr.Conflict, "deployment_finished",
		"the deployment has finished: there's nothing to cancel")
	// errStaleRevision is a deploy whose expected_revision isn't the
	// stack's latest.
	errStaleRevision = apperr.New(apperr.Conflict, "stale_revision",
		"expected_revision isn't the stack's latest revision, which a deployment always applies: another revision "+
			"was saved since; to deploy an older one, restore it with deploy: true")
)

// staleRevision returns errStaleRevision, naming the latest revision.
func staleRevision(latest int64) error {
	return errStaleRevision.WithDetails(apperr.Detail{
		Location: "body.expected_revision", Message: fmt.Sprintf("the latest revision is %d", latest),
	})
}

// inProgress returns the stack's error of a deployment that's queued or
// running, naming it.
func inProgress(id string) error {
	return stacks.ErrDeploymentInProgress.WithDetails(apperr.Detail{Location: "deployment_id", Message: id})
}

// deploymentErrors translates the errors of the deployments' queries.
var deploymentErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		// The index of the active deployments: the check in the same
		// transaction comes first, and names the deployment.
		"stack_deployments.stack_id":    stacks.ErrDeploymentInProgress,
		"stack_deployments.resource_id": resources.ErrDeploymentInProgress,
	},
}

// Deployment is a deployment of a stack, or of a resource (K8S-06): it
// names one of them.
type Deployment struct {
	ID        string
	ProjectID string
	// StackID is the stack's, or "" for a resource's deployment.
	StackID string
	// ResourceID is the resource's, or "" for a stack's deployment.
	ResourceID string
	// Action is stacks.ActionDeploy, stacks.ActionRemove (DEP-06), or
	// stacks.ActionRefresh (DEP-07).
	Action string
	// ServiceName is the service that a stack's refresh updates; ""
	// otherwise.
	ServiceName string
	// WorkloadNamespace, WorkloadKind and WorkloadName are the workload
	// that a resource's refresh updates (K8S-09); "" otherwise.
	WorkloadNamespace, WorkloadKind, WorkloadName string
	// RevisionID and RevisionNumber are the revision that a deploy
	// applies; empty for a remove.
	RevisionID     string
	RevisionNumber int64
	Status         string
	Trigger        string
	// WorkerID is the worker that ran it, once it has started, until the
	// worker's record is deleted.
	WorkerID        string
	VariablesUsed   []plan.Used
	Timeout         time.Duration
	OutputBytes     int64
	OutputTruncated bool
	CreatedAt       time.Time
	// CreatedBy is the user who started it; "" for a webhook's refresh,
	// which the master started.
	CreatedBy   string
	StartedAt   time.Time
	FinishedAt  time.Time
	CancelledBy string
}

// Finished reports whether the deployment has finished.
func (d Deployment) Finished() bool {
	return d.Status != stacks.StatusQueued && d.Status != stacks.StatusRunning
}

func deploymentOf(row queries.StackDeployment, revisionNumber *int64) (Deployment, error) {
	d := Deployment{
		ID: row.ID, ProjectID: row.ProjectID, StackID: deref(row.StackID), ResourceID: deref(row.ResourceID), Action: row.Action,
		RevisionID:     deref(row.RevisionID),
		RevisionNumber: deref(revisionNumber), Status: row.Status, Trigger: row.Trigger, WorkerID: deref(row.WorkerID),
		Timeout: time.Duration(row.TimeoutSeconds) * time.Second, OutputBytes: row.OutputBytes,
		OutputTruncated: row.OutputTruncated != 0, CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: deref(row.CreatedBy),
		CancelledBy: deref(row.CancelledBy), ServiceName: deref(row.ServiceName),
		WorkloadNamespace: deref(row.WorkloadNamespace), WorkloadKind: deref(row.WorkloadKind),
		WorkloadName: deref(row.WorkloadName),
	}
	if row.StartedAt != nil {
		d.StartedAt = store.TimeFromDB(*row.StartedAt)
	}
	if row.FinishedAt != nil {
		d.FinishedAt = store.TimeFromDB(*row.FinishedAt)
	}
	if err := json.Unmarshal([]byte(row.VariablesUsed), &d.VariablesUsed); err != nil {
		return Deployment{}, fmt.Errorf("deployments: the variables of the deployment %s: %w", row.ID, err)
	}
	return d, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// Publisher publishes the changes of deployments.
type Publisher interface {
	// Updated publishes the deployment, once the transaction that ctx is
	// in commits.
	Updated(ctx context.Context, d Deployment) error
}

// MaskSets returns the projects' mask sets.
type MaskSets interface {
	MaskSet(ctx context.Context, projectID string) (*redact.Set, error)
}

// Planner plans deploys (DEP-04), and finds a refresh's registry
// credentials (DEP-07), and a workload's refresh's (K8S-09).
type Planner interface {
	Plan(ctx context.Context, projectID, stack string, rev stacks.Revision) (*plan.Plan, error)
	RegistryAuth(ctx context.Context, projectID, image string) ([]plan.Auth, error)
	ImagesAuth(ctx context.Context, projectID string, images []string) ([]plan.Auth, error)
}

// Deps are the services that the deployments use.
type Deps struct {
	DB            *store.DB
	RBAC          *rbac.Service
	Projects      *projects.Service
	Stacks        *stacks.Service
	MaskSets      MaskSets
	Planner       Planner
	Orchestrators *orchestrator.Orchestrators
	// Resources, ResourcePlanner and Kubernetes deploy a Kubernetes
	// project's resources (K8S-06).
	Resources       *resources.Service
	ResourcePlanner ResourcePlanner
	Kubernetes      KubeDeployer
	Audit           *audit.Recorder
	Publisher       Publisher
	// DefaultTimeout is a deployment's timeout when it sets none
	// (MYLAB_DEPLOY_DEFAULT_TIMEOUT, DEP-10): DefaultTimeout when 0.
	DefaultTimeout time.Duration
	Log            *slog.Logger
}

// defaultTimeout is a deployment's timeout when it sets none.
func (s *Service) defaultTimeout() time.Duration {
	return cmp.Or(s.Deps.DefaultTimeout, DefaultTimeout) //nolint:staticcheck // QF1008: Deps names the field beside the constant.
}

// Service is the deployments' service.
type Service struct {
	Deps
	now func() time.Time

	mu     sync.Mutex
	active map[string]*active
	// waiting are the refreshes that wait for their stack's or their
	// resource's active deployment to end, by waitKey, in the order they
	// came (DEP-07, K8S-09), and stopping says that the master stops, so
	// that none starts.
	waiting  map[string][]*waitingRefresh
	stopping bool
	wg       sync.WaitGroup
	// appendHook, when set, runs before each chunk is stored: tests fail
	// the store with it.
	appendHook func(output.Chunk) error
}

// active is a deployment that this process executes.
type active struct {
	stream *output.Stream
	cancel context.CancelCauseFunc
}

var (
	// errCancelled is the cause of a deployment that someone cancelled.
	errCancelled = errors.New("deployments: the deployment was cancelled")
	// errShuttingDown is the cause of the deployments that the master's
	// stop interrupts.
	errShuttingDown = errors.New("deployments: the master stops")
)

// New returns the deployments' service. The stacks' delete guard refuses
// to delete a project with a deployment queued or running.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now, active: map[string]*active{}, waiting: map[string][]*waitingRefresh{}}
}

// NewDeployment is what Create needs.
type NewDeployment struct {
	// ExpectedRevision, when set, must be the stack's latest revision's
	// number.
	ExpectedRevision *int64
	// Timeout is between MinTimeout and MaxTimeout; the default timeout,
	// MYLAB_DEPLOY_DEFAULT_TIMEOUT's, when 0.
	Timeout time.Duration
	// Trigger is TriggerCLI, or TriggerAPI, which "" is too.
	Trigger string
	// Adopt takes over a resource's cluster-scoped objects that the
	// cluster has without myLab's labels (K8S-14); a stack has none.
	Adopt bool
}

// checkTimeout returns the timeout, def for 0, or a validation error.
func checkTimeout(t, def time.Duration) (time.Duration, error) {
	if t == 0 {
		return def, nil
	}
	if t < MinTimeout || t > MaxTimeout || t%time.Second != 0 {
		return 0, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(apperr.Detail{
			Location: "body.timeout_seconds",
			Message:  fmt.Sprintf("is between %d and %d", int(MinTimeout.Seconds()), int(MaxTimeout.Seconds())),
		})
	}
	return t, nil
}

// Create starts a deploy of the project's stack's latest revision, and
// returns the deployment, queued. The caller needs deployments.create.
// Before it's created, in this order: the stack must exist (404), and
// its latest revision be expected_revision, when that's set (409
// stale_revision); the plan (422 stack_invalid, variables_missing,
// deploy_payload_too_large); the timeout (422); a manager's worker must
// be connected (503 cluster_unavailable). Another deployment of the stack
// queued or running is replaced (DEP-10): cancelled, and waited for, which
// needs deployments.cancel, else it's a 409 deployment_in_progress, as is
// one that a racing request created meanwhile.
func (s *Service) Create(ctx context.Context, projectID, stackID string, nd NewDeployment) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return Deployment{}, err
	}
	st, rev, err := s.Stacks.Current(ctx, s.DB.Read(), projectID, stackID)
	if err != nil {
		return Deployment{}, err
	}
	if nd.ExpectedRevision != nil && *nd.ExpectedRevision != rev.Number {
		return Deployment{}, staleRevision(rev.Number)
	}
	d, _, err := s.start(ctx, projectID, st, rev, nd.Timeout, nd.Trigger, nil, nil)
	return d, err
}

// RestoreAndDeploy restores the project's stack's revision with the number,
// as stacks.Service.Restore does, and deploys the new revision, with the
// checks of Create against the content that it restores, and returns
// both. The revision and the deployment are saved in one transaction:
// both are, or neither. The trigger is the deployment's, as
// NewDeployment's. The caller needs stacks.update and deployments.create.
func (s *Service) RestoreAndDeploy(ctx context.Context, projectID, stackID string, number int64, description string,
	timeout time.Duration, trigger string) (stacks.Revision, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.StacksUpdate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return stacks.Revision{}, Deployment{}, err
		}
	}
	if err := stacks.CheckRevisionDescription(description); err != nil {
		return stacks.Revision{}, Deployment{}, err
	}
	st, src, err := s.Stacks.RestoreSource(ctx, s.DB.Read(), projectID, stackID, number)
	if err != nil {
		return stacks.Revision{}, Deployment{}, err
	}
	d, rev, err := s.start(ctx, projectID, st, src, timeout, trigger, func(ctx context.Context, q *queries.Queries) (stacks.Revision, error) {
		_, src, err := s.Stacks.RestoreSource(ctx, q, projectID, stackID, number)
		if err != nil {
			return stacks.Revision{}, err
		}
		return s.Stacks.RestoreTx(ctx, q, projectID, stackID, src, description)
	}, nil)
	return rev, d, err
}

// AddRevisionAndDeploy saves a new revision of the project's stack, as
// stacks.Service.AddRevision does, and deploys it, with the checks of Create
// against its content, and returns both (#244). The revision and the
// deployment are saved in one transaction: both are, or neither. The
// trigger is the deployment's, as NewDeployment's. The caller needs
// stacks.update and deployments.create.
func (s *Service) AddRevisionAndDeploy(ctx context.Context, projectID, stackID string, nr stacks.NewRevision,
	timeout time.Duration, trigger string) (stacks.Revision, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.StacksUpdate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return stacks.Revision{}, Deployment{}, err
		}
	}
	if err := stacks.CheckNewRevision(nr); err != nil {
		return stacks.Revision{}, Deployment{}, err
	}
	st, err := s.Stacks.RevisionBase(ctx, s.DB.Read(), projectID, stackID, nr)
	if err != nil {
		return stacks.Revision{}, Deployment{}, err
	}
	// The plan validates the content, as saving it does.
	d, rev, err := s.start(ctx, projectID, st, stacks.Revision{StackID: st.ID, Content: nr.Content}, timeout, trigger,
		func(ctx context.Context, q *queries.Queries) (stacks.Revision, error) {
			return s.Stacks.AddRevisionTx(ctx, q, projectID, stackID, nr)
		}, nil)
	return rev, d, err
}

// CreateAndDeploy creates a stack in the project, as stacks.Service.Create
// does, and deploys its revision 1, with the checks of Create against its
// content, and returns the stack, the revision and the deployment (#244).
// They're saved in one transaction: all of them are, or none. The trigger
// is the deployment's, as NewDeployment's. The caller needs stacks.create
// and deployments.create.
func (s *Service) CreateAndDeploy(ctx context.Context, projectID string, ns stacks.NewStack, timeout time.Duration,
	trigger string) (stacks.Stack, stacks.Revision, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.StacksCreate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return stacks.Stack{}, stacks.Revision{}, Deployment{}, err
		}
	}
	if err := stacks.CheckNewStack(ns); err != nil {
		return stacks.Stack{}, stacks.Revision{}, Deployment{}, err
	}
	if err := s.Stacks.CheckNameFree(ctx, s.DB.Read(), projectID, ns.Name); err != nil {
		return stacks.Stack{}, stacks.Revision{}, Deployment{}, err
	}
	// The new stack has its ID before it's saved, so that the plan and the
	// deployment name it; the plan validates the content, as saving it does.
	st := stacks.Stack{ID: ids.New(), ProjectID: projectID, Name: ns.Name}
	d, rev, err := s.start(ctx, projectID, st, stacks.Revision{StackID: st.ID, Content: ns.Content}, timeout, trigger,
		func(ctx context.Context, q *queries.Queries) (stacks.Revision, error) {
			created, rev, err := s.Stacks.CreateTx(ctx, q, projectID, st.ID, ns)
			st = created
			return rev, err
		}, nil)
	if err != nil {
		return stacks.Stack{}, stacks.Revision{}, Deployment{}, err
	}
	return st, rev, d, nil
}

// start plans the deploy of the revision of the stack, checks the
// timeout and the cluster, and creates the deployment, queued, after
// save, when it's set, has saved the revision to deploy in the same
// transaction: a restore's (DEP-05), a new revision's, or a new stack's
// (#244); then it executes it in the background. A git binding's deploy,
// from, replaces no deployment: errBusy says that the stack has an active
// one, which it waits for (GIT-03).
func (s *Service) start(ctx context.Context, projectID string, st stacks.Stack, rev stacks.Revision, timeout time.Duration,
	trigger string, save func(context.Context, *queries.Queries) (stacks.Revision, error), from *GitDeploy,
) (Deployment, stacks.Revision, error) {
	p, err := s.Planner.Plan(ctx, projectID, st.Name, rev)
	if err != nil {
		return Deployment{}, stacks.Revision{}, err
	}
	planned := false
	defer func() {
		if !planned {
			p.Wipe()
		}
	}()
	if timeout, err = checkTimeout(timeout, s.defaultTimeout()); err != nil {
		return Deployment{}, stacks.Revision{}, err
	}
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return Deployment{}, stacks.Revision{}, err
	}
	if err := orc.Available(ctx, projectID); err != nil {
		return Deployment{}, stacks.Revision{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return Deployment{}, stacks.Revision{}, err
	}
	var replaced string
	if from == nil {
		if replaced, err = s.replace(ctx, projectID, st.ID); err != nil {
			return Deployment{}, stacks.Revision{}, err
		}
	}

	// The deployment is active before it's created, so that a follower
	// that finds it finds its stream. Its context outlives the request.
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
	}

	// A file without variables used none: [], never null.
	used, err := json.Marshal(append([]plan.Used{}, p.VariablesUsed...))
	if err != nil {
		abandon()
		return Deployment{}, stacks.Revision{}, err
	}
	names := make([]string, len(p.VariablesUsed))
	for i, u := range p.VariablesUsed {
		names[i] = u.Name
	}
	var d Deployment
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if save != nil {
			if rev, err = save(ctx, q); err != nil {
				return err
			}
		}
		active, err := q.ActiveStackDeployments(ctx, queries.ActiveStackDeploymentsParams{ProjectID: projectID, StackID: &st.ID})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			if from != nil {
				return errBusy
			}
			return inProgress(active[0])
		}
		row, err := q.CreateStackDeployment(ctx, queries.CreateStackDeploymentParams{
			ID: id, ProjectID: projectID, StackID: &st.ID, Action: stacks.ActionDeploy, RevisionID: &rev.ID,
			Trigger: cmp.Or(trigger, TriggerAPI), VariablesUsed: string(used), TimeoutSeconds: int64(timeout / time.Second),
			CreatedAt: store.TimeToDB(s.now()), CreatedBy: new(from.creator(ctx)),
		})
		if err != nil {
			return from.translate(deploymentErrors.Translate(err))
		}
		if d, err = deploymentOf(row, &rev.Number); err != nil {
			return err
		}
		err = s.Audit.Record(ctx, q, from.event(audit.Event{
			Action: audit.DeploymentStarted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"stack_id": st.ID, "action": stacks.ActionDeploy, "revision_number": rev.Number,
				"variables": names},
		}))
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		abandon()
		return Deployment{}, stacks.Revision{}, fmt.Errorf("deployments: deploy the stack %s: %w", st.ID, err)
	}
	p.RevisionNumber, p.ContentHash = rev.Number, rev.ContentHash
	planned = true
	header := []string{fmt.Sprintf("[mylab] deploying revision %d of the stack %s", rev.Number, st.Name),
		"[mylab] variables: none"}
	if len(names) > 0 {
		header[1] = "[mylab] variables: " + strings.Join(names, ", ")
	}
	if replaced != "" {
		header = append(header, fmt.Sprintf("[mylab] replaces the deployment %s, which it cancelled", replaced))
	}
	header = append(header, from.header()...)
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: header,
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			payload, err := p.Payload()
			if err != nil {
				return orchestrator.Result{}, err
			}
			defer clear(payload)
			return orc.Deploy(ctx, projectID, payload, run)
		},
		done: p.Wipe,
	}, set)
	return d, rev, nil
}

// ReplaceWait is how long a deploy waits for the stack's active deployment,
// which it cancelled, to end (DEP-10): for the master's record of it. Its
// worker may still be stopping docker stack deploy then, with SIGTERM, and
// SIGKILL 10 s later, and makes the new deploy wait until it has.
var ReplaceWait = time.Minute

// replace cancels the stack's active deployment, queued or running, whose
// place a new deploy takes (DEP-10), and returns its ID once it has ended,
// or "" when there's none. A caller without deployments.cancel can't
// replace it: that's deployment_in_progress, which names it, as is one
// that doesn't end within ReplaceWait. Racing deploys may still find
// another one active in their transaction: deployment_in_progress too.
func (s *Service) replace(ctx context.Context, projectID, stackID string) (string, error) {
	active, err := s.DB.Read().ActiveStackDeployments(ctx,
		queries.ActiveStackDeploymentsParams{ProjectID: projectID, StackID: &stackID})
	if err != nil || len(active) == 0 {
		return "", err
	}
	id := active[0]
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCancel, projectID); err != nil {
		return "", inProgress(id)
	}
	if _, err := s.Cancel(ctx, projectID, id); err != nil && !errors.Is(err, ErrFinished) {
		return "", err
	}
	deadline := time.Now().Add(ReplaceWait)
	for {
		d, err := s.get(ctx, s.DB.Read(), projectID, id)
		if err != nil {
			return "", err
		}
		if d.Finished() {
			return id, nil
		}
		if time.Now().After(deadline) {
			return "", inProgress(id)
		}
		select {
		case <-ctx.Done():
			return "", context.Cause(ctx)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// operation is what a deployment runs: a deploy or a removal.
type operation struct {
	// header are the master's lines that start the output.
	header []string
	// run runs it through the orchestrator.
	run func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error)
	// done, when set, runs once it has ended, whatever happened.
	done func()
	// succeeded, when set, records what a successful one did, in the
	// transaction that ends it.
	succeeded func(ctx context.Context, q *queries.Queries, d Deployment) error
}

// orchestrator returns the project's orchestrator, by its cluster type.
func (s *Service) orchestrator(ctx context.Context, projectID string) (orchestrator.Orchestrator, error) {
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return s.Orchestrators.For(ct)
}

// lineWriter remembers whether what's written to it ended a line.
type lineWriter struct {
	w io.Writer
	// open is whether the last byte written wasn't a line break.
	open bool
}

func (l *lineWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		l.open = p[len(p)-1] != '\n'
	}
	return l.w.Write(p)
}

// line writes a line of the master's, on a line of its own.
func (l *lineWriter) line(format string, args ...any) {
	text := fmt.Sprintf(format, args...) + "\n"
	if l.open {
		text = "\n" + text
	}
	_, _ = io.WriteString(l, text)
}

// execute executes the deployment, which start created, in the
// background: it sends the plan's request through the orchestrator, with
// the deployment's timeout, and the output through the pipeline into its
// store and its stream; then it records how the deployment ended, and ends
// the stream.
//
// ctx is cancelled when someone cancels the deployment (errCancelled), as
// the master stops (errShuttingDown), and when its output can't be stored
// (output.ErrStoreFailed): a deploy that nobody can observe must not go on.
func (s *Service) execute(ctx context.Context, a *active, d Deployment, op operation, set *redact.Set) {
	defer s.wg.Done()
	defer a.cancel(nil)
	if op.done != nil {
		defer op.done()
	}
	log := s.Log.With("deployment_id", d.ID, "project_id", d.ProjectID, "stack_id", d.StackID, "resource_id", d.ResourceID)

	// The output's store goes on as the deployment is cancelled, so that
	// its last words are kept.
	w := output.NewWriter(context.WithoutCancel(ctx), set, s.outputStore(d.ProjectID, d.ID), a.stream,
		func(err error) { a.cancel(err) })
	out := &lineWriter{w: w}
	for _, l := range op.header {
		out.line("%s", l)
	}

	runCtx, cancel := context.WithTimeout(ctx, d.Timeout)
	first := true
	res, err := op.run(runCtx, orchestrator.Run{
		Dispatched: func(t orchestrator.Target) {
			s.dispatched(d, t, first, log)
			first = false
			if t.ServerName == "" {
				// A worker inside a connected cluster has no server (K8S-11).
				out.line("[mylab] inside the cluster, by the worker %s", t.WorkerID)
			} else {
				out.line("[mylab] on the server %s, by its worker %s", t.ServerName, t.WorkerID)
			}
		},
		Output: out,
	})
	cancel()

	o := outcomeOf(res, err, context.Cause(ctx))
	switch {
	case o.code == CodeOutputPersistFailed:
		log.Error("the output of a deployment can't be stored: the deploy is cancelled", "error", context.Cause(ctx).Error())
	case o.code == orchestrator.CodeDockerError && err != nil:
		if _, ok := orchestrator.AsFailure(err); !ok {
			log.Error("a deployment couldn't run", "error", err.Error())
		}
	}
	if o.code != "" && o.code != CodeOutputPersistFailed {
		out.line("%s%s: %s", FailedPrefix, o.code, o.message)
	}
	if closeErr := w.Close(); errors.Is(closeErr, output.ErrStoreFailed) && o.code != CodeOutputPersistFailed {
		log.Error("the output of a deployment can't be stored", "error", closeErr.Error())
		o = outcome{status: stacks.StatusFailed, code: CodeOutputPersistFailed}
	}
	if o.code == CodeOutputPersistFailed {
		// The line goes straight to the store, if it can.
		o.message = "the master couldn't store the deployment's output, so it cancelled it, which nobody could " +
			"follow: the stack may be partly changed"
		s.finishWithLine(d, o, FailedPrefix+o.code+": "+o.message, log)
	} else {
		s.finish(d, o, op.succeeded, log)
	}
	a.stream.End()
	s.mu.Lock()
	delete(s.active, d.ID)
	s.mu.Unlock()
	// A refresh that waited for this deployment may start now.
	s.startWaiting(waitKey(d))
}

// outcome is how a deployment ended: its status, and, for a failed one,
// its code and message.
type outcome struct {
	status  string
	code    string
	message string
}

// outcomeOf returns the outcome of a deploy that returned res and err,
// whose context's cause is cause.
func outcomeOf(res orchestrator.Result, err, cause error) outcome {
	switch {
	case errors.Is(cause, output.ErrStoreFailed) || errors.Is(err, output.ErrStoreFailed):
		return outcome{status: stacks.StatusFailed, code: CodeOutputPersistFailed}
	case errors.Is(cause, errShuttingDown):
		return outcome{status: stacks.StatusFailed, code: CodeMasterRestarted,
			message: "the master stopped during the deploy: the outcome is unknown"}
	case errors.Is(cause, errCancelled):
		return outcome{status: stacks.StatusCancelled}
	case err != nil:
		if f, ok := orchestrator.AsFailure(err); ok {
			return outcome{status: stacks.StatusFailed, code: f.Code, message: f.Message}
		}
		return outcome{status: stacks.StatusFailed, code: orchestrator.CodeDockerError,
			message: "the master couldn't run the deploy: its log says why"}
	case res.ExitCode == 0:
		return outcome{status: stacks.StatusSucceeded}
	default:
		return outcome{status: stacks.StatusFailed, code: CodeDeployFailed,
			message: fmt.Sprintf("docker stack deploy exited with the status %d", res.ExitCode)}
	}
}

// dispatched records that the deployment went to the worker: the first
// time, it's running, from now; after a retry, on another worker. A
// deployment cancelled while it was queued stays as it is.
func (s *Service) dispatched(d Deployment, t orchestrator.Target, first bool, log *slog.Logger) {
	err := s.DB.WriteTx(context.Background(), func(ctx context.Context, q *queries.Queries) error {
		var row queries.StackDeployment
		var err error
		if first {
			row, err = q.StartStackDeployment(ctx, queries.StartStackDeploymentParams{
				ProjectID: d.ProjectID, ID: d.ID, WorkerID: &t.WorkerID, StartedAt: new(store.TimeToDB(s.now())),
			})
		} else {
			row, err = q.MoveStackDeployment(ctx, queries.MoveStackDeploymentParams{
				ProjectID: d.ProjectID, ID: d.ID, WorkerID: &t.WorkerID,
			})
		}
		if noRows(err) {
			// Cancelled while it was queued.
			return nil
		}
		if err != nil {
			return err
		}
		updated, err := deploymentOf(row, &d.RevisionNumber)
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, updated)
	})
	if err != nil {
		log.Error("can't record the worker of a deployment", "worker_id", t.WorkerID, "error", err.Error())
	}
}

// finish records how the deployment ended, unless it had finished
// already, as one cancelled while it was queued has, and, when it
// succeeded, what succeeded records.
func (s *Service) finish(d Deployment, o outcome, succeeded func(context.Context, *queries.Queries, Deployment) error,
	log *slog.Logger) {
	err := s.DB.WriteTx(context.Background(), func(ctx context.Context, q *queries.Queries) error {
		if err := s.end(ctx, q, d.ProjectID, d.ID, o); err != nil {
			return err
		}
		if o.status == stacks.StatusSucceeded && succeeded != nil {
			return succeeded(ctx, q, d)
		}
		return nil
	})
	if err != nil {
		log.Error("can't record how a deployment ended", "status", o.status, "error", err.Error())
	}
}

// finishWithLine appends the line to the deployment's output, and records
// how it ended, in one transaction.
func (s *Service) finishWithLine(d Deployment, o outcome, line string, log *slog.Logger) {
	err := s.DB.WriteTx(context.Background(), func(ctx context.Context, q *queries.Queries) error {
		if err := appendLine(ctx, q, d.ProjectID, d.ID, line); err != nil {
			log.Error("can't store the last line of a deployment", "error", err.Error())
		}
		return s.end(ctx, q, d.ProjectID, d.ID, o)
	})
	if err != nil {
		log.Error("can't record how a deployment ended", "status", o.status, "error", err.Error())
	}
}

// end records the outcome of the project's deployment with the ID, through
// q, unless it had finished already, records deployment.finished, by the
// master, and publishes it.
func (s *Service) end(ctx context.Context, q *queries.Queries, projectID, id string, o outcome) error {
	row, err := q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
		ProjectID: projectID, ID: id, Status: o.status, FinishedAt: new(store.TimeToDB(s.now())),
	})
	if noRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	d, err := s.withRevision(ctx, q, row)
	if err != nil {
		return err
	}
	if err := s.recordFinished(ctx, q, d, audit.System); err != nil {
		return err
	}
	return s.Publisher.Updated(ctx, d)
}

// withRevision returns the deployment of the row, with its revision's
// number.
func (s *Service) withRevision(ctx context.Context, q *queries.Queries, row queries.StackDeployment) (Deployment, error) {
	full, err := q.GetStackDeployment(ctx, queries.GetStackDeploymentParams{ProjectID: row.ProjectID, ID: row.ID})
	if err != nil {
		return Deployment{}, err
	}
	return deploymentOf(rowOf(full), revisionNumberOf(full))
}

// recordFinished records deployment.finished, by the actor.
func (s *Service) recordFinished(ctx context.Context, q *queries.Queries, d Deployment, actor audit.Actor) error {
	start := d.StartedAt
	if start.IsZero() {
		start = d.CreatedAt
	}
	return s.Audit.Record(ctx, q, audit.Event{
		Action: audit.DeploymentFinished, Actor: actor, ProjectID: d.ProjectID, TargetType: TargetType, TargetID: d.ID,
		Details: audit.Details{"status": d.Status, "duration_ms": d.FinishedAt.Sub(start).Milliseconds()},
	})
}

// revisionNumberOf returns the number of a row's revision: its stack's,
// or its resource's.
func revisionNumberOf(r queries.GetStackDeploymentRow) *int64 {
	return cmp.Or(r.RevisionNumber, r.ResourceRevisionNumber)
}

// rowOf returns the deployment's columns of a row with its revision's
// number.
func rowOf(r queries.GetStackDeploymentRow) queries.StackDeployment {
	return queries.StackDeployment{
		ID: r.ID, ProjectID: r.ProjectID, StackID: r.StackID, ResourceID: r.ResourceID, Action: r.Action, RevisionID: r.RevisionID,
		ServiceName: r.ServiceName, WorkloadNamespace: r.WorkloadNamespace, WorkloadKind: r.WorkloadKind,
		WorkloadName: r.WorkloadName, Status: r.Status,
		Trigger: r.Trigger, WorkerID: r.WorkerID, VariablesUsed: r.VariablesUsed, TimeoutSeconds: r.TimeoutSeconds,
		OutputBytes: r.OutputBytes, OutputTruncated: r.OutputTruncated, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, CancelledBy: r.CancelledBy,
	}
}

// Get returns the project's deployment with the ID. The caller needs
// deployments.read. Another project's is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return Deployment{}, err
	}
	return s.get(ctx, s.DB.Read(), projectID, id)
}

func (s *Service) get(ctx context.Context, q *queries.Queries, projectID, id string) (Deployment, error) {
	row, err := q.GetStackDeployment(ctx, queries.GetStackDeploymentParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Deployment{}, deploymentErrors.Translate(err)
	}
	return deploymentOf(rowOf(row), revisionNumberOf(row))
}

// State is what a stack's deployments say of it, those that are kept
// (MYLAB_RUN_RETENTION).
type State struct {
	// Latest is the newest deployment, whatever its action, or nil.
	Latest *Deployment
	// Deployed is whether the stack may be deployed, by the rule of
	// stacks.MayBeDeployed: its most recent started deployment is anything
	// but a removal that succeeded.
	Deployed bool
	// Removed is whether it isn't, because that removal succeeded; a
	// stack that isn't deployed, and wasn't removed, never was (INV-02).
	Removed bool
	// Revision is the number of the revision that's deployed: the one that
	// the last deploy that succeeded applied, since the stack was last
	// removed. It's 0 when the stack isn't deployed, and when no such
	// deploy is kept, so that the revision is unknown.
	Revision int64
}

// States returns the states of the project's stacks, by the stacks' IDs,
// for a caller with deployments.read. A stack without a deployment isn't
// among them: its state is the zero State.
func (s *Service) States(ctx context.Context, projectID string) (map[string]State, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListStackDeploymentStates(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("deployments: the states of the stacks of the project %s: %w", projectID, err)
	}
	byStack := map[string][]Deployment{}
	for _, r := range rows {
		d, err := deploymentOf(rowOf(queries.GetStackDeploymentRow(r)), r.RevisionNumber)
		if err != nil {
			return nil, err
		}
		byStack[d.StackID] = append(byStack[d.StackID], d)
	}
	out := make(map[string]State, len(byStack))
	for id, ds := range byStack {
		out[id] = stateOf(ds)
	}
	return out, nil
}

// ResourceStates returns the states of the project's resources, by the
// resources' IDs, as States does the stacks' (K8S-10): a resource whose
// latest started deployment is a removal that succeeded isn't deployed,
// and a refresh is neither a deploy nor a removal.
func (s *Service) ResourceStates(ctx context.Context, projectID string) (map[string]State, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListResourceDeploymentStates(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("deployments: the states of the resources of the project %s: %w", projectID, err)
	}
	byResource := map[string][]Deployment{}
	for _, r := range rows {
		d, err := deploymentOf(queries.StackDeployment{
			ID: r.ID, ProjectID: r.ProjectID, StackID: r.StackID, ResourceID: r.ResourceID, Action: r.Action,
			RevisionID: r.RevisionID, Status: r.Status, Trigger: r.Trigger, WorkerID: r.WorkerID,
			VariablesUsed: r.VariablesUsed, TimeoutSeconds: r.TimeoutSeconds, OutputBytes: r.OutputBytes,
			OutputTruncated: r.OutputTruncated, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, StartedAt: r.StartedAt,
			FinishedAt: r.FinishedAt, CancelledBy: r.CancelledBy, ServiceName: r.ServiceName,
			WorkloadNamespace: r.WorkloadNamespace, WorkloadKind: r.WorkloadKind, WorkloadName: r.WorkloadName,
		}, r.RevisionNumber)
		if err != nil {
			return nil, err
		}
		byResource[d.ResourceID] = append(byResource[d.ResourceID], d)
	}
	out := make(map[string]State, len(byResource))
	for id, ds := range byResource {
		out[id] = stateOf(ds)
	}
	return out, nil
}

// stateOf returns the state of a stack, of whose deployments ds, newest
// first, has the newest and those that say what's deployed.
func stateOf(ds []Deployment) State {
	st := State{Latest: &ds[0]}
	started := slices.DeleteFunc(slices.Clone(ds), func(d Deployment) bool { return d.StartedAt.IsZero() })
	slices.SortStableFunc(started, func(a, b Deployment) int { return b.StartedAt.Compare(a.StartedAt) })
	for i, d := range started {
		removed := d.Action == stacks.ActionRemove && d.Status == stacks.StatusSucceeded
		if i == 0 {
			st.Deployed, st.Removed = !removed, removed
		}
		if removed {
			break
		}
		if d.Action == stacks.ActionDeploy && d.Status == stacks.StatusSucceeded {
			st.Revision = d.RevisionNumber
			break
		}
	}
	return st
}

// Filter filters a stack's deployments.
type Filter struct {
	// Status and Action, when set, are the only ones listed.
	Status string
	Action string
}

// List returns up to limit of the project's stack's deployments, newest
// first, before the one with the ID before, when it's set. The caller
// needs deployments.read. A stack that doesn't exist is stacks.ErrNotFound.
func (s *Service) List(ctx context.Context, projectID, stackID string, f Filter, before string, limit int) ([]Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return nil, err
	}
	q := s.DB.Read()
	if _, _, err := s.Stacks.Current(ctx, q, projectID, stackID); err != nil {
		return nil, err
	}
	params := queries.ListStackDeploymentsParams{ProjectID: projectID, StackID: &stackID, RowLimit: int64(limit)}
	if before != "" {
		params.BeforeID = before
	}
	if f.Status != "" {
		params.Status = f.Status
	}
	if f.Action != "" {
		params.Action = f.Action
	}
	rows, err := q.ListStackDeployments(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("deployments: list the deployments of the stack %s: %w", stackID, err)
	}
	out := make([]Deployment, len(rows))
	for i, r := range rows {
		if out[i], err = deploymentOf(queries.StackDeployment{
			ID: r.ID, ProjectID: r.ProjectID, StackID: r.StackID, Action: r.Action, RevisionID: r.RevisionID,
			Status: r.Status, Trigger: r.Trigger, WorkerID: r.WorkerID, VariablesUsed: r.VariablesUsed,
			TimeoutSeconds: r.TimeoutSeconds, OutputBytes: r.OutputBytes, OutputTruncated: r.OutputTruncated,
			CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
			CancelledBy: r.CancelledBy, ServiceName: r.ServiceName,
			WorkloadNamespace: r.WorkloadNamespace, WorkloadKind: r.WorkloadKind, WorkloadName: r.WorkloadName,
		}, r.RevisionNumber); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Cancel cancels the project's deployment with the ID, and returns it. The
// caller needs deployments.cancel. A queued deployment is cancelled at
// once. A running one gets cancel, on which the worker stops docker stack
// deploy: it's cancelled as soon as the cancel is sent, without waiting for
// the worker, unless it finished first. A deployment that has finished is
// ErrFinished.
func (s *Service) Cancel(ctx context.Context, projectID, id string) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCancel, projectID); err != nil {
		return Deployment{}, err
	}
	by := request.FromContext(ctx).Principal.ID
	var (
		d         Deployment
		cancelled bool
	)
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := s.get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		switch {
		case cur.Finished():
			return ErrFinished
		case cur.CancelledBy != "":
			// Cancelled already, and still running: the worker is
			// stopping it.
			d = cur
			return nil
		}
		var row queries.StackDeployment
		if cur.Status == stacks.StatusQueued {
			row, err = q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
				ProjectID: projectID, ID: id, Status: stacks.StatusCancelled, FinishedAt: new(store.TimeToDB(s.now())),
				CancelledBy: &by,
			})
		} else {
			row, err = q.CancelStackDeployment(ctx, queries.CancelStackDeploymentParams{
				ProjectID: projectID, ID: id, CancelledBy: &by,
			})
		}
		if err != nil {
			return deploymentErrors.Translate(err)
		}
		if d, err = deploymentOf(row, &cur.RevisionNumber); err != nil {
			return err
		}
		cancelled = true
		err = s.Audit.Record(ctx, q, audit.Event{
			Action: audit.DeploymentCancelled, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"status": cur.Status},
		})
		if err == nil && d.Finished() {
			err = s.recordFinished(ctx, q, d, audit.Actor{})
		}
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		return Deployment{}, fmt.Errorf("deployments: cancel the deployment %s: %w", id, err)
	}
	if cancelled {
		s.mu.Lock()
		a := s.active[id]
		s.mu.Unlock()
		if a != nil {
			a.cancel(errCancelled)
		}
	}
	return d, nil
}

// Start ends the deployments that a restart interrupted, before the API
// serves (DESIGN §4): those still queued or running fail, with
// RestartedLine at the end of their output.
func (s *Service) Start(ctx context.Context) error {
	n, err := s.Recover(ctx)
	if n > 0 {
		s.Log.Warn("ended the deployments that a restart interrupted", "count", n)
	}
	if err != nil {
		return fmt.Errorf("end the deployments that a restart interrupted: %w", err)
	}
	return nil
}

// Recover ends the deployments still queued or running, of every project,
// as failed, each in a transaction of its own, which appends RestartedLine
// to its output, records deployment.finished, by the master, and publishes
// it. It returns how many it ended. It's for startup, when no deployment
// executes.
func (s *Service) Recover(ctx context.Context) (int, error) {
	rows, err := s.DB.Read().ListUnfinishedStackDeployments(ctx)
	if err != nil {
		return 0, err
	}
	o := outcome{status: stacks.StatusFailed, code: CodeMasterRestarted}
	for i, row := range rows {
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if err := appendLine(ctx, q, row.ProjectID, row.ID, RestartedLine); err != nil {
				return err
			}
			return s.end(ctx, q, row.ProjectID, row.ID, o)
		})
		if err != nil {
			return i, fmt.Errorf("the deployment %s: %w", row.ID, err)
		}
	}
	return len(rows), nil
}

// Stop cancels the deployments in flight, as the master stops, and waits
// until they've recorded how they ended, or ctx is done. Each fails with
// master_restarted: the worker stops docker stack deploy, and the stack
// may be partly updated.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	for _, a := range s.active {
		a.cancel(errShuttingDown)
	}
	clear(s.waiting)
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("deployments: deployments are still ending: %w", context.Cause(ctx))
	}
}

// DefaultRemoveTimeout is how long a removal may take, unless it says
// otherwise (DEP-06).
const DefaultRemoveTimeout = 300 * time.Second

// ForgottenLine is the output of a removal that forgets a stack whose
// cluster is gone.
const ForgottenLine = "[mylab] forgotten: nothing was removed from the cluster"

// ErrConfirmationMismatch is a removal whose confirm isn't the stack's
// name.
var ErrConfirmationMismatch = apperr.New(apperr.Validation, "confirmation_mismatch",
	"confirm isn't the stack's name: send the stack's name to confirm its removal from the cluster").
	WithDetails(apperr.Detail{Location: "body.confirm", Message: "isn't the stack's name"})

// Undeploy is what Service.Undeploy needs.
type Undeploy struct {
	// Confirm must be the stack's name.
	Confirm string
	// Forget records a removal without contacting a worker, for a stack
	// whose cluster is gone for good.
	Forget bool
	// Timeout is between MinTimeout and MaxTimeout; DefaultRemoveTimeout
	// when 0.
	Timeout time.Duration
	// Trigger is TriggerCLI, or TriggerAPI, which "" is too.
	Trigger string
}

// Undeploy starts the removal of the project's stack from the cluster, a
// deployment with the action remove and no revision, and returns it,
// queued (P21, DEP-06). The caller needs stacks.undeploy. In order: the
// stack (404), the confirmation, its name (422 confirmation_mismatch), the
// timeout (422), and the cluster (503 cluster_unavailable); another
// deployment of the stack queued or running is a 409
// deployment_in_progress. The worker removes the stack's services, then
// its networks, then its configs and secrets, waiting until each is gone;
// a successful removal records stack.undeployed. With Forget, the removal
// contacts no worker: it's created succeeded, with ForgottenLine as its
// output, so that the stack no longer counts as deployed.
func (s *Service) Undeploy(ctx context.Context, projectID, stackID string, u Undeploy) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.StacksUndeploy, projectID); err != nil {
		return Deployment{}, err
	}
	st, _, err := s.Stacks.Current(ctx, s.DB.Read(), projectID, stackID)
	if err != nil {
		return Deployment{}, err
	}
	if u.Confirm != st.Name {
		return Deployment{}, ErrConfirmationMismatch
	}
	timeout, err := checkTimeout(u.Timeout, DefaultRemoveTimeout)
	if err != nil {
		return Deployment{}, err
	}
	if u.Forget {
		return s.forget(ctx, projectID, st, timeout, u.Trigger)
	}
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return Deployment{}, err
	}
	if err := orc.Available(ctx, projectID); err != nil {
		return Deployment{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return Deployment{}, err
	}
	id := ids.New()
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	a := &active{stream: output.NewStream(), cancel: cancel}
	s.mu.Lock()
	s.active[id] = a
	s.mu.Unlock()
	var d Deployment
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		d, err = s.insertRemove(ctx, q, projectID, st, id, timeout, u.Trigger, false)
		return err
	})
	if err != nil {
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		cancel(nil)
		return Deployment{}, fmt.Errorf("deployments: undeploy the stack %s: %w", st.ID, err)
	}
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: []string{"[mylab] removing the stack " + st.Name + " from the cluster: its services, networks, " +
			"configs and secrets; volumes stay"},
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			return orc.Remove(ctx, projectID, st.Name, run)
		},
		succeeded: func(ctx context.Context, q *queries.Queries, d Deployment) error {
			// The removal ends in its own goroutine, after the request:
			// the master is the actor, as of deployment.finished.
			return s.recordUndeployed(ctx, q, st, d.ID, false, audit.System)
		},
	}, set)
	return d, nil
}

// insertRemove stores a removal of the stack, queued, through q, records
// deployment.started, and publishes it. Another deployment of the stack
// queued or running is deployment_in_progress.
func (s *Service) insertRemove(ctx context.Context, q *queries.Queries, projectID string, st stacks.Stack, id string,
	timeout time.Duration, trigger string, forgotten bool) (Deployment, error) {
	active, err := q.ActiveStackDeployments(ctx, queries.ActiveStackDeploymentsParams{ProjectID: projectID, StackID: &st.ID})
	if err != nil {
		return Deployment{}, err
	}
	if len(active) > 0 {
		return Deployment{}, inProgress(active[0])
	}
	row, err := q.CreateStackDeployment(ctx, queries.CreateStackDeploymentParams{
		ID: id, ProjectID: projectID, StackID: &st.ID, Action: stacks.ActionRemove, Trigger: cmp.Or(trigger, TriggerAPI),
		VariablesUsed: "[]", TimeoutSeconds: int64(timeout / time.Second), CreatedAt: store.TimeToDB(s.now()),
		CreatedBy: new(request.FromContext(ctx).Principal.ID),
	})
	if err != nil {
		return Deployment{}, deploymentErrors.Translate(err)
	}
	d, err := deploymentOf(row, nil)
	if err != nil {
		return Deployment{}, err
	}
	err = s.Audit.Record(ctx, q, audit.Event{
		Action: audit.DeploymentStarted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
		Details: audit.Details{"stack_id": st.ID, "action": stacks.ActionRemove, "forgotten": forgotten},
	})
	if err != nil {
		return Deployment{}, err
	}
	return d, s.Publisher.Updated(ctx, d)
}

// recordUndeployed records stack.undeployed, for the removal with the ID,
// by the actor: the zero Actor is the request's principal.
func (s *Service) recordUndeployed(ctx context.Context, q *queries.Queries, st stacks.Stack, deploymentID string,
	forgotten bool, actor audit.Actor) error {
	return s.Audit.Record(ctx, q, audit.Event{
		Action: audit.StackUndeployed, Actor: actor, ProjectID: st.ProjectID, TargetType: stacks.TargetType, TargetID: st.ID,
		Details: audit.Details{"deployment_id": deploymentID, "forgotten": forgotten},
	})
}

// forget records the removal of the stack without contacting a worker,
// for a stack whose cluster is gone for good: created, started and
// succeeded at once, in one transaction, with ForgottenLine as its output,
// so that the stack no longer counts as deployed.
func (s *Service) forget(ctx context.Context, projectID string, st stacks.Stack, timeout time.Duration, trigger string) (Deployment, error) {
	id := ids.New()
	var d Deployment
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, err := s.insertRemove(ctx, q, projectID, st, id, timeout, trigger, true); err != nil {
			return err
		}
		now := new(store.TimeToDB(s.now()))
		if _, err := q.StartStackDeployment(ctx, queries.StartStackDeploymentParams{
			ProjectID: projectID, ID: id, StartedAt: now,
		}); err != nil {
			return err
		}
		if err := appendLine(ctx, q, projectID, id, ForgottenLine); err != nil {
			return err
		}
		row, err := q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
			ProjectID: projectID, ID: id, Status: stacks.StatusSucceeded, FinishedAt: now,
		})
		if err != nil {
			return err
		}
		if d, err = s.withRevision(ctx, q, row); err != nil {
			return err
		}
		if err := s.recordFinished(ctx, q, d, audit.Actor{}); err != nil {
			return err
		}
		if err := s.recordUndeployed(ctx, q, st, id, true, audit.Actor{}); err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		return Deployment{}, fmt.Errorf("deployments: forget the stack %s: %w", st.ID, err)
	}
	return d, nil
}
