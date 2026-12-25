package deployments

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	"github.com/analitika-tech/mylab/internal/master/resources/manifest"
	resplan "github.com/analitika-tech/mylab/internal/master/resources/plan"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// KubeDeployer deploys, previews and removes a Kubernetes project's
// resources: the Kubernetes orchestrator (K8S-06).
type KubeDeployer interface {
	// ApplyAvailable returns a 503 cluster_unavailable unless a worker of
	// the project serves k8s.apply.
	ApplyAvailable(ctx context.Context, projectID string) error
	// Apply runs k8s.apply's request, as the planner encoded it.
	Apply(ctx context.Context, projectID string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error)
	// RemoveResource runs k8s.remove's request.
	RemoveResource(ctx context.Context, projectID string, req protocol.KubeRemoveRequest, run orchestrator.Run) (orchestrator.Result, error)
	// DryRun answers k8s.dry_run's request, as the planner encoded it.
	DryRun(ctx context.Context, projectID string, payload json.RawMessage) (protocol.KubePreview, error)
	// ObjectOwners answers k8s.object_owners' request (K8S-14).
	ObjectOwners(ctx context.Context, projectID string, req protocol.KubeObjectOwnersRequest) (protocol.KubeObjectOwners, error)
	// RefreshWorkloadAvailable returns a 503 cluster_unavailable unless a
	// worker of the project serves k8s.refresh_workload (K8S-09).
	RefreshWorkloadAvailable(ctx context.Context, projectID string) error
	// RefreshWorkload runs k8s.refresh_workload's request, encoded.
	RefreshWorkload(ctx context.Context, projectID string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error)
	// RestartWorkloadAvailable returns a 503 cluster_unavailable unless a
	// worker of the project serves k8s.restart_workload (DEP-12).
	RestartWorkloadAvailable(ctx context.Context, projectID string) error
	// RestartWorkload runs k8s.restart_workload's request, encoded.
	RestartWorkload(ctx context.Context, projectID string, payload json.RawMessage, run orchestrator.Run) (orchestrator.Result, error)
}

// ResourcePlanner plans a resource's deploys (K8S-06).
type ResourcePlanner interface {
	Plan(ctx context.Context, t resplan.Target, number int64, hash, content string) (*resplan.Plan, error)
}

// errResourceStaleRevision is a deploy whose expected_revision isn't the
// resource's latest.
var errResourceStaleRevision = apperr.New(apperr.Conflict, "stale_revision",
	"expected_revision isn't the resource's latest revision, which a deployment always applies: another revision "+
		"was saved since")

// resourceInProgress returns the resource's error of a deployment that's
// queued or running, naming it.
func resourceInProgress(id string) error {
	return resources.ErrDeploymentInProgress.WithDetails(apperr.Detail{Location: "deployment_id", Message: id})
}

// The errors of a deploy's cluster-scoped objects (K8S-14), whose details
// name them.
var (
	// errOwnedByAnotherProject is a cluster-scoped object that another
	// project's resource deployed, or that myLab itself applied, by its
	// labels.
	errOwnedByAnotherProject = apperr.New(apperr.Conflict, "owned_by_another_project",
		"a cluster-scoped object of the file is another project's, by its label mylab.project_id, or myLab's own: a "+
			"deploy never changes it; the details name it")
	// errObjectNotManaged is a cluster-scoped object that the cluster has
	// without myLab's labels, which a deploy takes over only with adopt.
	errObjectNotManaged = apperr.New(apperr.Conflict, "object_not_managed",
		"a cluster-scoped object of the file is in the cluster already, without myLab's labels: deploy with adopt "+
			"(labctl resource deploy --adopt) to take it over; the details name it")
	// errClusterScopedNotPermitted is a cluster-scoped kind that the
	// workers' credentials may not create or patch: a connected cluster's
	// admin didn't opt in, or a formed cluster's role predates the kind.
	errClusterScopedNotPermitted = apperr.New(apperr.Conflict, protocol.CodeClusterScopedNotPermitted,
		"the workers' credentials may not change a cluster-scoped kind of the file: a connected cluster's admin gives "+
			"them with labctl cluster connect --cluster-scoped; a formed cluster's, k3s-cluster run again; the details "+
			"name the kinds")
	// errDeleteCRDsAdmin refuses an undeploy that deletes the resource's
	// CustomResourceDefinitions to anyone but an admin.
	errDeleteCRDsAdmin = apperr.New(apperr.Forbidden, rbac.CodePermissionDenied,
		"only an admin deletes a resource's CustomResourceDefinitions, which deletes every object of their kinds").
		WithDetails(apperr.Detail{Location: "body.delete_crds", Message: "only an admin sets it"})
)

// checkOwners refuses a deploy of the plan whose cluster-scoped objects,
// which the worker finds by discovery, are of kinds that the workers'
// credentials may not change, as a connected cluster's without its
// admin's opt-in (409 cluster_scoped_not_permitted), or that the cluster
// has, and whose labels make them another project's, or no project's,
// unless the deploy adopts those (K8S-14). A project that allows no
// cluster-scoped kind deploys none, which the worker refuses: no worker is
// asked.
func (s *Service) checkOwners(ctx context.Context, projectID string, p *resplan.Plan, adopt bool) error {
	if len(p.ClusterKinds) == 0 {
		return nil
	}
	owners, err := s.Kubernetes.ObjectOwners(ctx, projectID, protocol.KubeObjectOwnersRequest{ProjectID: projectID, Objects: p.IDs()})
	if err != nil {
		return err
	}
	if len(owners.NotPermitted) > 0 {
		grants := "k3s-cluster, run again, gives them the kinds that the cluster serves now"
		if _, src, err := s.Projects.Cluster(ctx, projectID); err == nil && src == projects.Connected {
			grants = "the cluster's admin gives them with labctl cluster connect --cluster-scoped"
		}
		details := make([]apperr.Detail, len(owners.NotPermitted))
		for i, k := range owners.NotPermitted {
			name := k.Kind
			if k.Group != "" {
				name = k.Group + "/" + k.Kind
			}
			details[i] = apperr.Detail{Location: "objects", Message: "the workers may not create or patch a " + name + ": " + grants}
		}
		return errClusterScopedNotPermitted.WithDetails(details...)
	}
	var others, unmanaged []apperr.Detail
	for _, o := range owners.Objects {
		switch {
		case o.ProjectID == projectID:
		case o.ProjectID != "" || o.Managed:
			others = append(others, apperr.Detail{Location: "objects", Message: "the " + o.String() + " is another project's"})
		case !adopt:
			unmanaged = append(unmanaged, apperr.Detail{Location: "objects",
				Message: "the " + o.String() + " has no label of myLab's: adopt takes it over"})
		}
	}
	if len(others) > 0 {
		return errOwnedByAnotherProject.WithDetails(others...)
	}
	if len(unmanaged) > 0 {
		return errObjectNotManaged.WithDetails(unmanaged...)
	}
	return nil
}

// keptKinds returns the kinds of the objects that a deploy or a removal
// kept in the cluster: the PVCs, and the CustomResourceDefinitions
// (K8S-14).
func keptKinds(kept []protocol.KubeObjectID) []protocol.KubeGroupKind {
	var out []protocol.KubeGroupKind
	for _, o := range kept {
		out = append(out, protocol.KubeGroupKind{Group: o.Group, Kind: o.Kind})
	}
	return unionKinds(out, nil)
}

// deployedKinds returns the kinds that the resource's row records.
func deployedKinds(row queries.Resource) ([]protocol.KubeGroupKind, error) {
	var kinds []protocol.KubeGroupKind
	if err := json.Unmarshal([]byte(row.DeployedKinds), &kinds); err != nil {
		return nil, fmt.Errorf("deployments: the deployed kinds of the resource %s: %w", row.ID, err)
	}
	return kinds, nil
}

// unionKinds returns the kinds of a and b, each once, sorted.
func unionKinds(a, b []protocol.KubeGroupKind) []protocol.KubeGroupKind {
	out := slices.Concat(a, b)
	resplan.SortKinds(out)
	return slices.Compact(out)
}

// setDeployedKinds records the kinds that the resource's deploys may have
// left in the cluster.
func setDeployedKinds(ctx context.Context, q *queries.Queries, projectID, resourceID string, kinds []protocol.KubeGroupKind) error {
	b, err := json.Marshal(append([]protocol.KubeGroupKind{}, kinds...))
	if err != nil {
		return err
	}
	return q.SetResourceDeployedKinds(ctx, queries.SetResourceDeployedKindsParams{
		ProjectID: projectID, ID: resourceID, DeployedKinds: string(b),
	})
}

// DeployResource starts a deploy of the project's resource's latest
// revision, and returns the deployment, queued (K8S-06). The caller needs
// deployments.create. Before it's created, in DEP-05's order: the resource
// must exist (404 resource_not_found), and its latest revision be
// expected_revision, when that's set (409 stale_revision); the plan (422
// resource_invalid, variables_missing, deploy_payload_too_large); the
// timeout (422); a worker that serves k8s.apply must be connected (503
// cluster_unavailable); and the plan's cluster-scoped objects that the
// cluster has must be the project's, by their labels (409
// owned_by_another_project), or have none and be adopted (409
// object_not_managed) (K8S-14). Another deployment of the resource queued
// or running is a 409 deployment_in_progress. The transaction that creates
// it adds the revision's kinds to those that the resource's deploys may
// have left, which pruning lists. One that succeeds records the
// cluster-scoped objects that the cluster kept, which the revision hasn't,
// as the resource's missing ones.
func (s *Service) DeployResource(ctx context.Context, projectID, resourceID string, nd NewDeployment) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return Deployment{}, err
	}
	return s.deployResource(ctx, projectID, resourceID, nd, nil)
}

// deployResource deploys the resource's latest revision, as DeployResource
// does, or, for a git binding's deploy, from, as its binding's user, by
// system: then errBusy says that the resource has an active deployment,
// which it waits for (GIT-03).
func (s *Service) deployResource(ctx context.Context, projectID, resourceID string, nd NewDeployment, from *GitDeploy) (Deployment, error) {
	res, rev, err := s.Resources.Find(ctx, s.DB.Read(), projectID, resourceID, 0)
	if err != nil {
		return Deployment{}, err
	}
	if nd.ExpectedRevision != nil && *nd.ExpectedRevision != rev.Number {
		return Deployment{}, errResourceStaleRevision.WithDetails(apperr.Detail{
			Location: "body.expected_revision", Message: fmt.Sprintf("the latest revision is %d", rev.Number),
		})
	}
	d, _, err := s.startResource(ctx, projectID, res, rev, nd, from, nil)
	return d, err
}

// AddResourceRevisionAndDeploy saves a new revision of the project's
// resource, as resources.Service.AddRevision does, and deploys it, with the
// checks of DeployResource against its content, and returns both (#244).
// The revision and the deployment are saved in one transaction: both are,
// or neither. nd's ExpectedRevision is left out: the revision's base is.
// The caller needs resources.update and deployments.create.
func (s *Service) AddResourceRevisionAndDeploy(ctx context.Context, projectID, resourceID string, nr resources.NewRevision,
	nd NewDeployment) (resources.Revision, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.ResourcesUpdate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return resources.Revision{}, Deployment{}, err
		}
	}
	pending, err := s.Resources.PrepareRevision(ctx, projectID, resourceID, nr)
	if err != nil {
		return resources.Revision{}, Deployment{}, err
	}
	nd.ExpectedRevision = nil
	d, rev, err := s.startResource(ctx, projectID, pending.Resource, resources.Revision{Content: nr.Content}, nd, nil,
		func(ctx context.Context, q *queries.Queries) (resources.Revision, error) {
			return s.Resources.SaveTx(ctx, q, pending)
		})
	return rev, d, err
}

// RestoreResourceAndDeploy restores the project's resource's revision with
// the number, as resources.Service.Restore does, and deploys the new
// revision, with the checks of DeployResource against the content that it
// restores, and returns both (#253), as RestoreAndDeploy does a stack's. The
// revision and the deployment are saved in one transaction: both are, or
// neither. nd's ExpectedRevision is left out. The caller needs
// resources.update and deployments.create.
func (s *Service) RestoreResourceAndDeploy(ctx context.Context, projectID, resourceID string, number int64, description string,
	nd NewDeployment) (resources.Revision, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.ResourcesUpdate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return resources.Revision{}, Deployment{}, err
		}
	}
	pending, err := s.Resources.PrepareRestore(ctx, projectID, resourceID, number, description)
	if err != nil {
		return resources.Revision{}, Deployment{}, err
	}
	nd.ExpectedRevision = nil
	d, rev, err := s.startResource(ctx, projectID, pending.Resource, resources.Revision{Content: pending.Content}, nd, nil,
		func(ctx context.Context, q *queries.Queries) (resources.Revision, error) {
			return s.Resources.SaveTx(ctx, q, pending)
		})
	return rev, d, err
}

// CreateResourceAndDeploy creates a resource in the project, as
// resources.Service.Create does, and deploys its revision 1, with the checks
// of DeployResource against its content, and returns the resource, the
// revision, its objects and the deployment (#244). They're saved in one
// transaction: all of them are, or none. nd's ExpectedRevision is left out.
// The caller needs resources.create and deployments.create.
func (s *Service) CreateResourceAndDeploy(ctx context.Context, projectID string, nr resources.NewResource, nd NewDeployment) (
	resources.Resource, resources.Revision, []resources.Object, Deployment, error) {
	for _, p := range []rbac.Permission{rbac.ResourcesCreate, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return resources.Resource{}, resources.Revision{}, nil, Deployment{}, err
		}
	}
	pending, err := s.Resources.PrepareResource(ctx, projectID, nr)
	if err != nil {
		return resources.Resource{}, resources.Revision{}, nil, Deployment{}, err
	}
	// The new resource has its ID before it's saved, so that the plan, whose
	// objects its labels name, and the deployment name it.
	res := resources.Resource{ID: ids.New(), ProjectID: projectID, Name: nr.Name, Namespace: nr.Namespace}
	var objs []resources.Object
	nd.ExpectedRevision = nil
	d, rev, err := s.startResource(ctx, projectID, res, resources.Revision{Content: nr.Content}, nd, nil,
		func(ctx context.Context, q *queries.Queries) (resources.Revision, error) {
			created, rev, createdObjs, err := s.Resources.CreateTx(ctx, q, projectID, res.ID, pending)
			res, objs = created, createdObjs
			return rev, err
		})
	if err != nil {
		return resources.Resource{}, resources.Revision{}, nil, Deployment{}, err
	}
	return res, rev, objs, d, nil
}

// startResource plans the deploy of the resource's revision, checks the
// timeout, the cluster and the cluster-scoped objects' owners, and creates
// the deployment, queued, after save, when it's set, has saved the revision
// to deploy in the same transaction: a new revision's, or a new resource's
// (#244), or a restore's (#253); then it executes it in the background. A git binding's deploy,
// from, is as deployResource says.
func (s *Service) startResource(ctx context.Context, projectID string, res resources.Resource, rev resources.Revision,
	nd NewDeployment, from *GitDeploy, save func(context.Context, *queries.Queries) (resources.Revision, error),
) (Deployment, resources.Revision, error) {
	p, err := s.ResourcePlanner.Plan(ctx, targetOf(res), rev.Number, rev.ContentHash, rev.Content)
	if err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	planned := false
	defer func() {
		if !planned {
			p.Wipe()
		}
	}()
	timeout, err := checkTimeout(nd.Timeout, s.defaultTimeout())
	if err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	if err := s.Kubernetes.ApplyAvailable(ctx, projectID); err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	p.Adopt = nd.Adopt
	if err := s.checkOwners(ctx, projectID, p, nd.Adopt); err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	used, err := json.Marshal(append([]plan.Used{}, p.VariablesUsed...))
	if err != nil {
		return Deployment{}, resources.Revision{}, err
	}
	names := make([]string, len(p.VariablesUsed))
	for i, u := range p.VariablesUsed {
		names[i] = u.Name
	}

	id := ids.New()
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	a := &active{stream: output.NewStream(), cancel: cancel}
	s.mu.Lock()
	s.active[id] = a
	s.mu.Unlock()
	var (
		d     Deployment
		kinds []protocol.KubeGroupKind
		// kept are the objects that the deploy kept: its run sets them,
		// before its succeeded runs, in the same goroutine.
		kept []protocol.KubeObjectID
	)
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if save != nil {
			if rev, err = save(ctx, q); err != nil {
				return err
			}
		}
		row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: res.ID})
		if err != nil {
			return deploymentErrors.Translate(err)
		}
		active, err := q.ActiveResourceDeployments(ctx, queries.ActiveResourceDeploymentsParams{ProjectID: projectID, ResourceID: &res.ID})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			if from != nil {
				return errBusy
			}
			return resourceInProgress(active[0])
		}
		before, err := deployedKinds(row)
		if err != nil {
			return err
		}
		kinds = unionKinds(before, p.Kinds)
		if err := setDeployedKinds(ctx, q, projectID, res.ID, kinds); err != nil {
			return err
		}
		created, err := q.CreateResourceDeployment(ctx, queries.CreateResourceDeploymentParams{
			ID: id, ProjectID: projectID, ResourceID: &res.ID, Action: stacks.ActionDeploy, RevisionID: &rev.ID,
			Trigger: cmp.Or(nd.Trigger, TriggerAPI), VariablesUsed: string(used), TimeoutSeconds: int64(timeout / time.Second),
			CreatedAt: store.TimeToDB(s.now()), CreatedBy: new(from.creator(ctx)),
		})
		if err != nil {
			return from.translate(deploymentErrors.Translate(err))
		}
		if d, err = deploymentOf(created, &rev.Number); err != nil {
			return err
		}
		details := audit.Details{"resource_id": res.ID, "action": stacks.ActionDeploy, "revision_number": rev.Number,
			"variables": names}
		if nd.Adopt {
			details["adopt"] = true
		}
		err = s.Audit.Record(ctx, q, from.event(audit.Event{
			Action: audit.DeploymentStarted, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		}))
		if err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		s.abandon(id, cancel)
		return Deployment{}, resources.Revision{}, fmt.Errorf("deployments: deploy the resource %s: %w", res.ID, err)
	}
	p.RevisionNumber, p.ContentHash = rev.Number, rev.ContentHash
	planned = true
	header := []string{fmt.Sprintf("[mylab] deploying revision %d of the resource %s", rev.Number, res.Name),
		"[mylab] variables: none"}
	if len(names) > 0 {
		header[1] = "[mylab] variables: " + strings.Join(names, ", ")
	}
	if len(p.PullSecrets) > 0 {
		header = append(header, "[mylab] pull secrets of the registries: "+strings.Join(p.PullSecrets, ", "))
	}
	if nd.Adopt {
		header = append(header, "[mylab] adopting the cluster-scoped objects that the cluster has without myLab's labels")
	}
	header = append(header, from.header()...)
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: header,
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			payload, err := p.Request(kinds)
			if err != nil {
				return orchestrator.Result{}, err
			}
			defer clear(payload)
			res, err := s.Kubernetes.Apply(ctx, projectID, payload, run)
			if err == nil {
				kept = res.Applied.Kept
			}
			return res, err
		},
		succeeded: func(ctx context.Context, q *queries.Queries, _ Deployment) error {
			return resources.SetMissing(ctx, q, projectID, res.ID, kept)
		},
		done: p.Wipe,
	}, set)
	return d, rev, nil
}

// abandon forgets a deployment that wasn't created.
func (s *Service) abandon(id string, cancel context.CancelCauseFunc) {
	s.mu.Lock()
	delete(s.active, id)
	s.mu.Unlock()
	cancel(nil)
}

// targetOf returns the plan's target of the resource.
func targetOf(r resources.Resource) resplan.Target {
	return resplan.Target{ProjectID: r.ProjectID, ResourceID: r.ID, Name: r.Name, Namespace: r.Namespace}
}

// ListResource returns up to limit of the project's resource's
// deployments, newest first, before the one with the ID before, when it's
// set. The caller needs deployments.read. A resource that doesn't exist is
// resources.ErrNotFound.
func (s *Service) ListResource(ctx context.Context, projectID, resourceID string, f Filter, before string, limit int) ([]Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return nil, err
	}
	q := s.DB.Read()
	if _, _, err := s.Resources.Find(ctx, q, projectID, resourceID, 0); err != nil {
		return nil, err
	}
	params := queries.ListResourceDeploymentsParams{ProjectID: projectID, ResourceID: &resourceID, RowLimit: int64(limit)}
	if before != "" {
		params.BeforeID = before
	}
	if f.Status != "" {
		params.Status = f.Status
	}
	if f.Action != "" {
		params.Action = f.Action
	}
	rows, err := q.ListResourceDeployments(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("deployments: list the deployments of the resource %s: %w", resourceID, err)
	}
	out := make([]Deployment, len(rows))
	for i, r := range rows {
		if out[i], err = deploymentOf(queries.StackDeployment{
			ID: r.ID, ProjectID: r.ProjectID, StackID: r.StackID, ResourceID: r.ResourceID, Action: r.Action,
			RevisionID: r.RevisionID, Status: r.Status, Trigger: r.Trigger, WorkerID: r.WorkerID,
			VariablesUsed: r.VariablesUsed, TimeoutSeconds: r.TimeoutSeconds, OutputBytes: r.OutputBytes,
			OutputTruncated: r.OutputTruncated, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, StartedAt: r.StartedAt,
			FinishedAt: r.FinishedAt, CancelledBy: r.CancelledBy, ServiceName: r.ServiceName,
			WorkloadNamespace: r.WorkloadNamespace, WorkloadKind: r.WorkloadKind, WorkloadName: r.WorkloadName,
		}, r.RevisionNumber); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ResourcePreview is what a deploy would do to a resource's objects, as a
// worker answered it (K8S-06).
type ResourcePreview struct {
	protocol.KubePreview
	// RevisionNumber is the revision that it previews, or 0 for a file
	// that isn't saved.
	RevisionNumber int64
	// Warnings are the validation's warnings of the file.
	Warnings []manifest.Problem
	// ObservedAt is when the worker answered.
	ObservedAt time.Time
}

// PreviewResource says what a deploy of the project's resource's revision
// with the number, its latest when it's 0, or of content, a file that
// isn't saved, when it's set, would do, and changes nothing (K8S-06,
// DEP-09's counterpart). The caller needs deployments.create, as a deploy
// does. The resource must exist (404), and the revision (404
// revision_not_found); the file is planned as a deploy plans it, with its
// errors (422 resource_invalid, variables_missing,
// deploy_payload_too_large); and a worker that serves k8s.dry_run answers
// (503 cluster_unavailable, 504 worker_timeout). A preview isn't audited,
// since it changes nothing: it's logged, as a query is. Its answer goes
// through the project's mask set, though the worker answered without a
// Secret's values.
func (s *Service) PreviewResource(ctx context.Context, projectID, resourceID string, number int64, content *string) (ResourcePreview, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return ResourcePreview{}, err
	}
	start := time.Now()
	q := s.DB.Read()
	res, rev, err := s.Resources.Find(ctx, q, projectID, resourceID, number)
	if err != nil {
		return ResourcePreview{}, err
	}
	if content != nil {
		if len(*content) > resources.MaxContentBytes {
			return ResourcePreview{}, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(
				apperr.Detail{Location: "body.content", Message: fmt.Sprintf("is longer than %d bytes", resources.MaxContentBytes)})
		}
		sum := sha256.Sum256([]byte(*content))
		rev = resources.Revision{Content: *content, ContentHash: hex.EncodeToString(sum[:])}
	}
	p, err := s.ResourcePlanner.Plan(ctx, targetOf(res), rev.Number, rev.ContentHash, rev.Content)
	if err != nil {
		return ResourcePreview{}, err
	}
	defer p.Wipe()
	row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: res.ID})
	if err != nil {
		return ResourcePreview{}, deploymentErrors.Translate(err)
	}
	before, err := deployedKinds(row)
	if err != nil {
		return ResourcePreview{}, err
	}
	payload, err := p.Request(unionKinds(before, p.Kinds))
	if err != nil {
		return ResourcePreview{}, err
	}
	answer, err := s.Kubernetes.DryRun(ctx, projectID, payload)
	clear(payload)
	if pe, ok := errors.AsType[*protocol.Error](err); ok && pe.Code == protocol.CodeBadRequest {
		return ResourcePreview{}, resources.ErrInvalid.WithDetails(apperr.Detail{Location: "content", Message: pe.Message})
	}
	if err != nil {
		return ResourcePreview{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return ResourcePreview{}, err
	}
	masked, err := json.Marshal(answer)
	if err != nil {
		return ResourcePreview{}, err
	}
	out := ResourcePreview{RevisionNumber: rev.Number, Warnings: p.Warnings, ObservedAt: s.now().UTC()}
	if err := json.Unmarshal(set.Mask(masked), &out.KubePreview); err != nil {
		return ResourcePreview{}, fmt.Errorf("deployments: the preview, masked: %w", err)
	}
	s.Log.Info("previewed a deploy", "project_id", projectID, "resource_id", res.ID, "resource", res.Name,
		"revision_number", rev.Number, "duration", time.Since(start).String())
	return out, nil
}

// ResourceUndeploy is what Service.UndeployResource needs.
type ResourceUndeploy struct {
	// Confirm must be the resource's name.
	Confirm string
	// Forget records a removal without contacting a worker, for a resource
	// whose cluster is gone for good.
	Forget bool
	// DeleteVolumes removes the resource's PVCs too, with their data.
	DeleteVolumes bool
	// DeleteCRDs removes the resource's CustomResourceDefinitions too,
	// missing ones included, with every object of their kinds, which only
	// an admin may ask for (K8S-14).
	DeleteCRDs bool
	// Timeout is between MinTimeout and MaxTimeout; DefaultRemoveTimeout
	// when 0.
	Timeout time.Duration
	// Trigger is TriggerCLI, or TriggerAPI, which "" is too.
	Trigger string
}

// errResourceConfirmationMismatch is a removal whose confirm isn't the
// resource's name.
var errResourceConfirmationMismatch = apperr.New(apperr.Validation, "confirmation_mismatch",
	"confirm isn't the resource's name: send the resource's name to confirm its removal from the cluster").
	WithDetails(apperr.Detail{Location: "body.confirm", Message: "isn't the resource's name"})

// UndeployResource starts the removal of the project's resource's objects
// from the cluster, a deployment with the action remove and no revision,
// and returns it, queued (K8S-06, DEP-06's counterpart). The caller needs
// resources.undeploy. In order: the resource (404), the confirmation, its
// name (422 confirmation_mismatch), the timeout (422), and the cluster
// (503 cluster_unavailable); another deployment of the resource queued or
// running is a 409 deployment_in_progress. The worker deletes the
// resource's objects, of the kinds that its deploys may have left, and of
// its latest revision, but its PVCs unless DeleteVolumes, and waits until
// they're gone; its CustomResourceDefinitions stay too, unless DeleteCRDs,
// which takes the admin role (403 permission_denied, recorded as
// authz.denied) (K8S-14). One that succeeds records resource.undeployed,
// leaves the kept objects' kinds alone among the deployed kinds, and the
// kept cluster-scoped ones as the resource's missing objects. With Forget,
// it contacts no worker: it's created succeeded, with ForgottenLine as its
// output.
func (s *Service) UndeployResource(ctx context.Context, projectID, resourceID string, u ResourceUndeploy) (Deployment, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ResourcesUndeploy, projectID); err != nil {
		return Deployment{}, err
	}
	if u.DeleteCRDs {
		e, err := s.RBAC.Caller(ctx)
		if err != nil {
			return Deployment{}, err
		}
		if !e.Admin {
			if err := s.Audit.RecordNow(ctx, audit.Event{
				Action: audit.AuthzDenied, Outcome: audit.Denied, ProjectID: projectID, TargetType: resources.TargetType,
				TargetID: resourceID, Details: audit.Details{"role": rbac.AdminRole, "field": "delete_crds"},
			}); err != nil {
				return Deployment{}, fmt.Errorf("deployments: record the denial of delete_crds: %w", err)
			}
			return Deployment{}, errDeleteCRDsAdmin
		}
	}
	q := s.DB.Read()
	res, _, err := s.Resources.Find(ctx, q, projectID, resourceID, 0)
	if err != nil {
		return Deployment{}, err
	}
	if u.Confirm != res.Name {
		return Deployment{}, errResourceConfirmationMismatch
	}
	timeout, err := checkTimeout(u.Timeout, DefaultRemoveTimeout)
	if err != nil {
		return Deployment{}, err
	}
	if u.Forget {
		return s.forgetResource(ctx, res, timeout, u)
	}
	if err := s.Kubernetes.ApplyAvailable(ctx, projectID); err != nil {
		return Deployment{}, err
	}
	set, err := s.MaskSets.MaskSet(ctx, projectID)
	if err != nil {
		return Deployment{}, err
	}
	namespaces, err := s.Resources.Namespaces(ctx, projectID)
	if err != nil {
		return Deployment{}, err
	}
	id := ids.New()
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	a := &active{stream: output.NewStream(), cancel: cancel}
	s.mu.Lock()
	s.active[id] = a
	s.mu.Unlock()
	var (
		d     Deployment
		kinds []protocol.KubeGroupKind
		// kept are the objects that the removal kept, PVCs and CRDs: its run
		// sets them, before its succeeded runs, in the same goroutine.
		kept []protocol.KubeObjectID
	)
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if kinds, err = removalKinds(ctx, q, projectID, res.ID); err != nil {
			return err
		}
		d, err = s.insertResourceRemove(ctx, q, res, id, timeout, u, false)
		return err
	})
	if err != nil {
		s.abandon(id, cancel)
		return Deployment{}, fmt.Errorf("deployments: undeploy the resource %s: %w", res.ID, err)
	}
	header := "[mylab] removing the resource " + res.Name + "'s objects from the cluster; PVCs stay, with their data"
	if u.DeleteVolumes {
		header = "[mylab] removing the resource " + res.Name + "'s objects from the cluster, and its PVCs, with their data"
	}
	headers := []string{header}
	if u.DeleteCRDs {
		headers = append(headers, "[mylab] deleting the resource's CustomResourceDefinitions too, with every object of their kinds")
	}
	s.wg.Add(1)
	go s.execute(runCtx, a, d, operation{
		header: headers,
		run: func(ctx context.Context, run orchestrator.Run) (orchestrator.Result, error) {
			res, err := s.Kubernetes.RemoveResource(ctx, projectID, protocol.KubeRemoveRequest{
				ProjectID: projectID, ResourceID: res.ID, Namespaces: namespaces, Kinds: kinds, DeleteVolumes: u.DeleteVolumes,
				DeleteCRDs: u.DeleteCRDs,
			}, run)
			if err == nil {
				kept = res.KubeRemoved.Kept
			}
			return res, err
		},
		succeeded: func(ctx context.Context, q *queries.Queries, d Deployment) error {
			if err := setDeployedKinds(ctx, q, projectID, res.ID, keptKinds(kept)); err != nil {
				return err
			}
			if err := resources.SetMissing(ctx, q, projectID, res.ID, kept); err != nil {
				return err
			}
			// The removal ends in its own goroutine, after the request:
			// the master is the actor, as of deployment.finished.
			return s.recordResourceUndeployed(ctx, q, res, d.ID, u, audit.System)
		},
	}, set)
	return d, nil
}

// removalKinds returns the kinds that a removal of the resource lists:
// those that its deploys may have left, and its latest revision's.
func removalKinds(ctx context.Context, q *queries.Queries, projectID, resourceID string) ([]protocol.KubeGroupKind, error) {
	row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID})
	if err != nil {
		return nil, deploymentErrors.Translate(err)
	}
	kinds, err := deployedKinds(row)
	if err != nil {
		return nil, err
	}
	objs, err := q.ListResourceObjects(ctx, queries.ListResourceObjectsParams{ProjectID: projectID, ResourceID: resourceID})
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		kinds = append(kinds, protocol.KubeGroupKind{Group: o.ApiGroup, Kind: o.Kind})
	}
	return unionKinds(kinds, nil), nil
}

// insertResourceRemove stores a removal of the resource, queued, through
// q, records deployment.started, and publishes it. Another deployment of
// the resource queued or running is deployment_in_progress.
func (s *Service) insertResourceRemove(ctx context.Context, q *queries.Queries, res resources.Resource, id string,
	timeout time.Duration, u ResourceUndeploy, forgotten bool) (Deployment, error) {
	active, err := q.ActiveResourceDeployments(ctx, queries.ActiveResourceDeploymentsParams{ProjectID: res.ProjectID, ResourceID: &res.ID})
	if err != nil {
		return Deployment{}, err
	}
	if len(active) > 0 {
		return Deployment{}, resourceInProgress(active[0])
	}
	row, err := q.CreateResourceDeployment(ctx, queries.CreateResourceDeploymentParams{
		ID: id, ProjectID: res.ProjectID, ResourceID: &res.ID, Action: stacks.ActionRemove, Trigger: cmp.Or(u.Trigger, TriggerAPI),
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
		Action: audit.DeploymentStarted, ProjectID: res.ProjectID, TargetType: TargetType, TargetID: id,
		Details: audit.Details{"resource_id": res.ID, "action": stacks.ActionRemove, "forgotten": forgotten,
			"delete_volumes": u.DeleteVolumes, "delete_crds": u.DeleteCRDs},
	})
	if err != nil {
		return Deployment{}, err
	}
	return d, s.Publisher.Updated(ctx, d)
}

// recordResourceUndeployed records resource.undeployed, for the removal
// with the ID, by the actor: the zero Actor is the request's principal.
func (s *Service) recordResourceUndeployed(ctx context.Context, q *queries.Queries, res resources.Resource, deploymentID string,
	u ResourceUndeploy, actor audit.Actor) error {
	return s.Audit.Record(ctx, q, audit.Event{
		Action: audit.ResourceUndeployed, Actor: actor, ProjectID: res.ProjectID, TargetType: resources.TargetType, TargetID: res.ID,
		Details: audit.Details{"deployment_id": deploymentID, "forgotten": u.Forget, "delete_volumes": u.DeleteVolumes,
			"delete_crds": u.DeleteCRDs},
	})
}

// forgetResource records the removal of the resource without contacting a
// worker, for a resource whose cluster is gone for good: created, started
// and succeeded at once, in one transaction, with ForgottenLine as its
// output, and no kinds left deployed.
func (s *Service) forgetResource(ctx context.Context, res resources.Resource, timeout time.Duration, u ResourceUndeploy) (Deployment, error) {
	id := ids.New()
	var d Deployment
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, err := s.insertResourceRemove(ctx, q, res, id, timeout, u, true); err != nil {
			return err
		}
		now := new(store.TimeToDB(s.now()))
		if _, err := q.StartStackDeployment(ctx, queries.StartStackDeploymentParams{
			ProjectID: res.ProjectID, ID: id, StartedAt: now,
		}); err != nil {
			return err
		}
		if err := appendLine(ctx, q, res.ProjectID, id, ForgottenLine); err != nil {
			return err
		}
		row, err := q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
			ProjectID: res.ProjectID, ID: id, Status: stacks.StatusSucceeded, FinishedAt: now,
		})
		if err != nil {
			return err
		}
		if d, err = s.withRevision(ctx, q, row); err != nil {
			return err
		}
		if err := setDeployedKinds(ctx, q, res.ProjectID, res.ID, nil); err != nil {
			return err
		}
		if err := resources.SetMissing(ctx, q, res.ProjectID, res.ID, nil); err != nil {
			return err
		}
		if err := s.recordFinished(ctx, q, d, audit.Actor{}); err != nil {
			return err
		}
		if err := s.recordResourceUndeployed(ctx, q, res, id, u, audit.Actor{}); err != nil {
			return err
		}
		return s.Publisher.Updated(ctx, d)
	})
	if err != nil {
		return Deployment{}, fmt.Errorf("deployments: forget the resource %s: %w", res.ID, err)
	}
	return d, nil
}
