package deploymentsapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/protocol"
)

// The paths of a resource's deployments (K8S-06), below resourcesapi's
// ResourcePath, which imports this package, for a new revision that's
// deployed too (#244).
const (
	resourcePath            = api.ProjectPath + "/resources/{resource_id}"
	ResourceDeploymentsPath = resourcePath + "/deployments"
	ResourcePreviewPath     = resourcePath + "/preview"
	ResourceUndeployPath    = resourcePath + "/undeploy"
)

// resourceBodyBytes bounds a resource's preview's body, which carries a
// file of at most resources.MaxContentBytes, escaped in JSON, as
// resourcesapi.MaxBodyBytes does.
const resourceBodyBytes = 3 << 20

// ResourceFailuresDoc lists the codes of a resource's failed deployment's
// last line.
var ResourceFailuresDoc = "A resource's failed deployment's output ends with the line " + deployments.FailedPrefix +
	"<code>: <message>, whose code is one of: " + strings.Join(deployments.ResourceFailureCodes, ", ") + ". " +
	"rollout_failed is a workload whose pod doesn't come up, with its reason and the event's message, such as " +
	"ImagePullBackOff, CrashLoopBackOff or FailedScheduling; apply_conflict an object's fields that another field " +
	"manager owns; apply_rejected an object that the API server refused, or of a kind that it doesn't serve; " +
	"timeout a rollout still going at the deadline, which names the workloads. Nothing is rolled back."

// ResourceStartDoc describes starting a resource's deployment, and its
// checks.
const ResourceStartDoc = "Before the deployment is created, the master checks, in this order: the resource, which must " +
	"be the project's (404 resource_not_found), and whose latest revision must be expected_revision, when it's given " +
	"(409 stale_revision); the plan: the file must pass the validation again, since variables may have become secret " +
	"(422 resource_invalid), the project or the platform must have every variable that it requires (422 " +
	"variables_missing, whose errors list them all), and the request must fit the protocol's largest message (422 " +
	"deploy_payload_too_large); the timeout (422 validation_failed); a worker of the project with Kubernetes " +
	"credentials must be connected (503 cluster_unavailable: nothing is created); and, for a project that allows " +
	"cluster-scoped kinds (K8S-14), the workers' credentials must be allowed to change the file's cluster-scoped " +
	"kinds, which a connected cluster's are only once its admin ran labctl cluster connect --cluster-scoped, and a " +
	"formed cluster's for the kinds that it served when k3s-cluster last ran (409 cluster_scoped_not_permitted), and " +
	"the file's cluster-scoped objects that the cluster has already must be the project's, by their label " +
	"mylab.project_id (409 owned_by_another_project), or, without mylab's labels, be adopted with adopt: true (409 " +
	"object_not_managed); the details name them. Another deployment of the resource, " +
	"queued or running, is a 409 deployment_in_progress, which names it, however many requests race.\n\n" +
	"The worker applies the objects with server-side apply, as the field manager mylab, in order: Namespaces and " +
	"CustomResourceDefinitions, each of which it waits for until the API server says it's Established, then " +
	"ServiceAccounts, Roles and ClusterRoles, RoleBindings and ClusterRoleBindings, ConfigMaps, Secrets and PVCs, then " +
	"Services, then the workloads, then the rest; an object whose fields another field manager owns fails the deploy " +
	"(apply_conflict), which never forces. " +
	"It then prunes the resource's objects, by their label mylab.resource_id, that the revision no longer has, but " +
	"PVCs, which only an undeploy with delete_volumes removes, and CustomResourceDefinitions, which no deploy " +
	"deletes, since deleting one deletes every object of its kind: the resource lists them as missing. It waits for " +
	"each Deployment's, StatefulSet's and DaemonSet's rollout, " +
	"reporting as it goes; a pod that doesn't come up fails it (rollout_failed). A Job doesn't hold it up. Each object " +
	"and pod template gets the labels app.kubernetes.io/managed-by: mylab, mylab.project_id and mylab.resource_id; " +
	"each pod template that uses a ConfigMap or a Secret of the file, the annotation mylab.config_hash, so that a " +
	"changed value rolls its pods out; and the images' registries that the project has credentials for, a pull " +
	"secret mylab-pull-<hash> in each namespace concerned, in imagePullSecrets after the template's own. Secret " +
	"variables' values reach the cluster only in Secrets' stringData."

// ResourcePreviewRequest is the body of POST …/resources/{resource_id}/preview.
type ResourcePreviewRequest struct {
	Revision *int64  `json:"revision,omitempty" required:"false" minimum:"1" doc:"The number of the revision to preview; the latest when it and content are left out."`
	Content  *string `json:"content,omitempty" required:"false" doc:"A file to preview, which isn't saved, in place of a revision."`
}

// ResourceChange is a field of an object that a deploy would change.
type ResourceChange struct {
	Path   string `json:"path" doc:"The field's path, such as spec.replicas or spec.template.spec.containers[0].image."`
	Before string `json:"before" doc:"Its value now, as JSON; \"\" for a field that the deploy would add."`
	After  string `json:"after" doc:"Its value after the deploy, as JSON; \"\" for a field that it would remove."`
}

// ResourcePreviewObject is what a deploy would do to an object.
type ResourcePreviewObject struct {
	Group     string           `json:"group" doc:"The object's API group; \"\" for the core group."`
	Kind      string           `json:"kind" doc:"Its kind."`
	Namespace string           `json:"namespace" doc:"Its namespace; empty for a cluster-scoped object (K8S-14)."`
	Name      string           `json:"name" doc:"Its name."`
	Action    string           `json:"action" enum:"created,changed,unchanged,failed" doc:"What the deploy would do: create it, change it, leave it as it is, or fail, with the API server's message, such as an admission's refusal, or a kind that the cluster doesn't serve."`
	Changes   []ResourceChange `json:"changes" doc:"The fields that would change, without managedFields, status and the server's own; [] for a Secret, whose keys say what changes, and for an object that isn't changed."`
	Keys      []string         `json:"keys" doc:"A changed Secret's keys whose values would change, compared by the hashes of their sources, never by their values."`
	Error     *string          `json:"error" doc:"Why it would fail; null otherwise."`
	Warnings  []string         `json:"warnings" nullable:"false" doc:"What the API server warned of as it dry-ran the object, such as Pod Security's refusals of a workload's pods, which the namespace's policy wouldn't admit (K8S-11): the deploy creates the workload, and its pods never start."`
}

// ResourceObjectRef names an object of the cluster.
type ResourceObjectRef struct {
	Group     string `json:"group" doc:"The object's API group; \"\" for the core group."`
	Kind      string `json:"kind" doc:"Its kind."`
	Namespace string `json:"namespace" doc:"Its namespace."`
	Name      string `json:"name" doc:"Its name."`
}

// ResourceWarning is a warning of the file's validation.
type ResourceWarning struct {
	Code     string `json:"code" doc:"The warning's code, such as image_unpinned."`
	Location string `json:"location" doc:"Where it is in the file."`
	Message  string `json:"message" doc:"What it is."`
}

// ResourceDeployPreview is what a deploy would do to a resource's objects
// (K8S-06).
type ResourceDeployPreview struct {
	ResourceID     string                  `json:"resource_id" doc:"The resource's ID."`
	RevisionNumber *int64                  `json:"revision_number" doc:"The revision that it previews; null for a file that isn't saved."`
	ObservedAt     time.Time               `json:"observed_at" doc:"When the worker answered."`
	Objects        []ResourcePreviewObject `json:"objects" doc:"The file's objects, and the pull secrets that the deploy adds, in the order that it applies them."`
	Pruned         []ResourceObjectRef     `json:"pruned" doc:"The resource's objects that the deploy would delete, since the file no longer has them."`
	Kept           []ResourceObjectRef     `json:"kept" doc:"The resource's PVCs that the file no longer has, which the deploy keeps, with their data, and its CustomResourceDefinitions, which no deploy deletes (K8S-14)."`
	Warnings       []ResourceWarning       `json:"warnings" doc:"The file's validation's warnings."`
}

// ResourcePreviewOf returns the API's form of a resource's preview.
func ResourcePreviewOf(resourceID string, p deployments.ResourcePreview) ResourceDeployPreview {
	out := ResourceDeployPreview{ResourceID: resourceID, ObservedAt: p.ObservedAt,
		Objects: make([]ResourcePreviewObject, len(p.Objects)), Pruned: refsOf(p.Pruned), Kept: refsOf(p.Kept),
		Warnings: make([]ResourceWarning, len(p.Warnings))}
	if p.RevisionNumber > 0 {
		out.RevisionNumber = new(p.RevisionNumber)
	}
	for i, o := range p.Objects {
		po := ResourcePreviewObject{Group: o.Group, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name, Action: o.Action,
			Changes: make([]ResourceChange, len(o.Changes)), Keys: append([]string{}, o.Keys...), Error: nonZero(o.Error),
			Warnings: append([]string{}, o.Warnings...)}
		for j, c := range o.Changes {
			po.Changes[j] = ResourceChange{Path: c.Path, Before: c.Before, After: c.After}
		}
		out.Objects[i] = po
	}
	for i, w := range p.Warnings {
		out.Warnings[i] = ResourceWarning{Code: w.Code, Location: w.Location, Message: w.Message}
	}
	return out
}

func refsOf(ids []protocol.KubeObjectID) []ResourceObjectRef {
	out := make([]ResourceObjectRef, len(ids))
	for i, id := range ids {
		out[i] = ResourceObjectRef{Group: id.Group, Kind: id.Kind, Namespace: id.Namespace, Name: id.Name}
	}
	return out
}

// ResourceDeploymentRequest is the body of POST …/resources/{resource_id}/deployments.
type ResourceDeploymentRequest struct {
	ExpectedRevision *int64 `json:"expected_revision,omitempty" required:"false" minimum:"1" doc:"The number of the revision that the caller expects to deploy: when it isn't the resource's latest, which a deployment always applies, the answer is a 409 stale_revision."`
	TimeoutSeconds   int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"How long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger          string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"What starts it: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Adopt            bool   `json:"adopt,omitempty" required:"false" doc:"Take over the file's cluster-scoped objects that the cluster has without mylab's labels, such as the CRDs of a connected cluster (K8S-14): without it, they're a 409 object_not_managed. Another project's objects are never taken over."`
}

// ResourceUndeployRequest is the body of POST …/resources/{resource_id}/undeploy.
type ResourceUndeployRequest struct {
	Confirm        string `json:"confirm" doc:"The resource's name, which confirms its removal from the cluster."`
	Forget         bool   `json:"forget,omitempty" required:"false" doc:"Record a removal without contacting any worker, for a resource whose cluster is gone for good: nothing is removed from the cluster."`
	DeleteVolumes  bool   `json:"delete_volumes,omitempty" required:"false" doc:"Delete the resource's PVCs too, with their data; they stay when it's left out."`
	DeleteCRDs     bool   `json:"delete_crds,omitempty" required:"false" doc:"Delete the resource's CustomResourceDefinitions too, the missing ones included, with every object of their kinds, in every namespace; they stay when it's left out. It takes the admin role, or it's a 403 permission_denied (K8S-14)."`
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"How long the removal may take, from 60 to 3600 seconds; 300 when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"What starts it: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type resourceStartInput struct {
	ProjectID  string                     `path:"project_id" doc:"The project's ID."`
	ResourceID string                     `path:"resource_id" doc:"The resource's ID."`
	Body       *ResourceDeploymentRequest `required:"false"`
}

type resourceListInput struct {
	api.ListParams
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	Status     string `query:"status" enum:"queued,running,succeeded,failed,cancelled" doc:"Only the deployments with the status."`
	Action     string `query:"action" enum:"deploy,remove" doc:"Only the deployments with the action."`
}

type resourcePreviewInput struct {
	ProjectID  string                  `path:"project_id" doc:"The project's ID."`
	ResourceID string                  `path:"resource_id" doc:"The resource's ID."`
	Body       *ResourcePreviewRequest `required:"false"`
}

type resourcePreviewOutput struct {
	Body ResourceDeployPreview
}

type resourceUndeployInput struct {
	ProjectID  string                  `path:"project_id" doc:"The project's ID."`
	ResourceID string                  `path:"resource_id" doc:"The resource's ID."`
	Body       ResourceUndeployRequest `required:"true"`
}

// registerResources registers the operations of a resource's deployments
// (K8S-06), each x-cluster-type: kubernetes.
func registerResources(a *api.API, s *deployments.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-resource-deployments",
			Method:      http.MethodGet,
			Path:        ResourceDeploymentsPath,
			Summary:     "List a resource's deployments",
			Description: "Lists the resource's deployments, newest first.",
			Tags:        []string{"Deployments"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission:  string(rbac.DeploymentsRead),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *resourceListInput) (*listOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListResource(ctx, in.ProjectID, in.ResourceID,
			deployments.Filter{Status: in.Status, Action: in.Action}, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Deployment, len(list))
		for i, d := range list {
			items[i] = DeploymentOf(d)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(d Deployment) string { return d.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "deploy-resource",
			Method:      http.MethodPost,
			Path:        ResourceDeploymentsPath,
			Summary:     "Deploy a resource",
			Description: "Starts a deploy of the resource's latest revision to the project's cluster, which runs in the " +
				"background on a worker with Kubernetes credentials, and answers 202 with the deployment, queued: " +
				"follow it with GET …/deployments/{deployment_id}/output, or the deployment.updated events. A " +
				"deployment always applies the latest revision. " + ResourceStartDoc,
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterKubernetes,
		Idempotent:  true,
	}, func(ctx context.Context, in *resourceStartInput) (*deploymentOutput, error) {
		var nd deployments.NewDeployment
		if in.Body != nil {
			nd.ExpectedRevision = in.Body.ExpectedRevision
			nd.Timeout = time.Duration(in.Body.TimeoutSeconds) * time.Second
			nd.Trigger = in.Body.Trigger
			nd.Adopt = in.Body.Adopt
		}
		d, err := s.DeployResource(ctx, in.ProjectID, in.ResourceID, nd)
		if err != nil {
			return nil, err
		}
		return &deploymentOutput{Body: DeploymentOf(d)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "preview-resource-deploy",
			Method:      http.MethodPost,
			Path:        ResourcePreviewPath,
			Summary:     "Preview a resource's deploy",
			Description: "Says what a deploy of the resource's latest revision, of the revision with the number " +
				"revision, or of content, a file that isn't saved, would do, and changes nothing: a server-side dry " +
				"run of each object, as the deploy would apply it, by a worker with Kubernetes credentials, and the " +
				"lists that its pruning would make, without pruning. Each object is created, changed, with the " +
				"fields that would change, unchanged, or failed, with the API server's message. A Secret's values " +
				"never leave the worker: a changed Secret lists the keys whose values would change, compared by the " +
				"hashes of their sources. The file is planned as a deploy plans it, with its errors (404 " +
				"resource_not_found, revision_not_found; 422 resource_invalid, variables_missing, " +
				"deploy_payload_too_large); no worker is a 503 cluster_unavailable, and one that doesn't answer " +
				"within 60 seconds a 504 worker_timeout. A preview saves nothing.",
			Tags:         []string{"Deployments"},
			Errors:       []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			MaxBodyBytes: resourceBodyBytes,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *resourcePreviewInput) (*resourcePreviewOutput, error) {
		var (
			number  int64
			content *string
		)
		if in.Body != nil {
			if in.Body.Revision != nil && in.Body.Content != nil {
				return nil, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(apperr.Detail{
					Location: "body.revision", Message: "is left out with content, which previews a file that isn't saved",
				})
			}
			if in.Body.Revision != nil {
				number = *in.Body.Revision
			}
			content = in.Body.Content
		}
		p, err := s.PreviewResource(ctx, in.ProjectID, in.ResourceID, number, content)
		if err != nil {
			return nil, err
		}
		return &resourcePreviewOutput{Body: ResourcePreviewOf(in.ResourceID, p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "undeploy-resource",
			Method:      http.MethodPost,
			Path:        ResourceUndeployPath,
			Summary:     "Remove a resource from the cluster",
			Description: "Removes the resource's objects from the project's cluster, and answers 202 with the removal, a " +
				"deployment with the action remove and no revision, queued: follow it as a deploy. confirm must be the " +
				"resource's name (422 confirmation_mismatch: nothing is created). Then, as for a deploy: the timeout, " +
				"300 seconds unless timeout_seconds says otherwise (422 validation_failed); a worker with Kubernetes " +
				"credentials connected (503 cluster_unavailable); and no other deployment of the resource queued or " +
				"running (409 deployment_in_progress). The worker deletes the resource's objects, by their label " +
				"mylab.resource_id, and waits until they're gone; its PVCs stay, with their data, unless " +
				"delete_volumes is true, and its CustomResourceDefinitions, missing ones included, unless delete_crds " +
				"is true, which only an admin may ask for (403 permission_denied) (K8S-14): the resource lists those " +
				"that stay as missing. At its timeout, the removal fails, and its output lists what's left. A " +
				"removal that succeeds records resource.undeployed, after which the resource may be deleted.\n\n" +
				"forget: true records a removal without contacting any worker, for a resource whose cluster is gone " +
				"for good: it's succeeded at once, its output the line " + deployments.ForgottenLine + ", and the " +
				"resource no longer counts as deployed. Deleting a resource never touches the cluster.",
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.ResourcesUndeploy),
		ClusterType: api.ClusterKubernetes,
		Idempotent:  true,
	}, func(ctx context.Context, in *resourceUndeployInput) (*deploymentOutput, error) {
		d, err := s.UndeployResource(ctx, in.ProjectID, in.ResourceID, deployments.ResourceUndeploy{
			Confirm: in.Body.Confirm, Forget: in.Body.Forget, DeleteVolumes: in.Body.DeleteVolumes, DeleteCRDs: in.Body.DeleteCRDs,
			Timeout: time.Duration(in.Body.TimeoutSeconds) * time.Second, Trigger: in.Body.Trigger,
		})
		if err != nil {
			return nil, err
		}
		return &deploymentOutput{Body: DeploymentOf(d)}, nil
	})
}
