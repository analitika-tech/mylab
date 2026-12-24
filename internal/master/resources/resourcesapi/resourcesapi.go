// Package resourcesapi is the HTTP API of a Kubernetes project's resources
// (K8S-05, DESIGN §5): their operations, which package resources serves,
// and their event, resource.updated, and the detach and attach of a
// resource that came from git (GIT-03). Every operation is a Kubernetes
// project's: a Swarm project's is a 422 cluster_type_mismatch.
package resourcesapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitopsapi"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/resources"
	"github.com/analitika-tech/myLab/internal/master/resources/manifest"
)

// The paths of the operations.
const (
	ResourcesPath = api.ProjectPath + "/resources"
	ValidatePath  = ResourcesPath + "/validate"
	ResourcePath  = ResourcesPath + "/{resource_id}"
	RevisionsPath = ResourcePath + "/revisions"
	RevisionPath  = RevisionsPath + "/{number}"
	RestorePath   = RevisionPath + "/restore"
	// DetachPath and AttachPath are the paths of a resource's detach from
	// git, and of its attach again (GIT-03).
	DetachPath = ResourcePath + "/detach"
	AttachPath = ResourcePath + "/attach"
)

// MaxBodyBytes bounds the bodies that carry a file: its 1 MiB, once JSON
// has escaped it.
const MaxBodyBytes = 3 << 20

// ResourceRevisionRef is what a resource shows of its latest revision.
type ResourceRevisionRef struct {
	Number      int64     `json:"number" doc:"The revision's number."`
	ContentHash string    `json:"content_hash" doc:"The SHA-256 of its content, in hex."`
	CreatedAt   time.Time `json:"created_at" doc:"When it was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created it."`
}

// Resource is a resource as the API shows it.
type Resource struct {
	ID             string              `json:"id" doc:"The resource's ID."`
	Name           string              `json:"name" doc:"Its name, unique in the project, which never changes."`
	Description    string              `json:"description" doc:"What it's for; empty for nothing."`
	Namespace      string              `json:"namespace" doc:"The default namespace of its objects that name none, a namespace of the project's; empty for none."`
	LatestRevision ResourceRevisionRef `json:"latest_revision" doc:"Its highest revision: its desired state."`
	ManagedByGit   bool                `json:"managed_by_git" doc:"Whether git manages the resource (GIT-03): its file is in its binding's folder, and it isn't detached. Each sync of the binding writes the file as a revision when it changes, with the file's folder as the default namespace, and a change of the resource, or its deletion, through the API is a 409 managed_by_git: change the file in the repository, or detach the resource first. A restore is still allowed, and pauses the binding's auto-deploy for it."`
	MissingFromGit bool                `json:"missing_from_git" doc:"Whether its file is gone from git. Nothing is deleted or undeployed: the resource stays as it was."`
	// Git is where git keeps the resource.
	Git       api.Nullable[gitopsapi.GitSource] `json:"git" doc:"Where git keeps the resource, the commit that its latest revision from git came from, and whether its auto-deploy is paused; null for a resource that didn't come from git, or whose binding was deleted."`
	CreatedAt time.Time                         `json:"created_at" doc:"When it was created."`
	CreatedBy string                            `json:"created_by" doc:"The ID of the user who created it: for one that came from git, its binding's user, on whose behalf the binding acts."`
	UpdatedAt time.Time                         `json:"updated_at" doc:"When it, or its revisions, last changed."`
	UpdatedBy string                            `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// ResourceObject is an object of a resource's latest revision, or one
// that the cluster keeps though it no longer has it (K8S-14).
type ResourceObject struct {
	Group     string `json:"group" doc:"Its API group; empty for the core group."`
	Version   string `json:"version" doc:"Its API version, such as v1; empty for a missing object."`
	Kind      string `json:"kind" doc:"Its kind, such as Deployment."`
	Namespace string `json:"namespace" doc:"Its namespace; empty for a cluster-scoped object, of a kind that the project allows (K8S-14)."`
	Name      string `json:"name" doc:"Its name."`
	Missing   bool   `json:"missing" doc:"Whether the latest revision no longer has it, while the cluster keeps it: a CustomResourceDefinition, which a deploy never deletes, as deleting it deletes every object of its kind (K8S-14). Always false in a validation's report."`
}

// ResourceDetail is a resource with its latest revision's content and
// objects.
type ResourceDetail struct {
	Resource
	Content string           `json:"content" doc:"The latest revision's content, a YAML file of Kubernetes objects."`
	Objects []ResourceObject `json:"objects" doc:"The latest revision's objects, each the resource's alone in the project, and the missing ones that the cluster keeps (K8S-14), by namespace, kind and name."`
}

// CreatedResource is a create's answer: the resource, with revision 1's
// content and objects, and the deployment of that revision, when the create
// asked for one (#244).
type CreatedResource struct {
	ResourceDetail
	Deployment *deploymentsapi.Deployment `json:"deployment" doc:"The deployment of revision 1, queued, when the create asked for one with deploy: true; null otherwise."`
}

// ResourceRevisionSummary is a revision, without its content.
type ResourceRevisionSummary struct {
	ID           string `json:"id" doc:"The revision's ID."`
	Number       int64  `json:"number" doc:"Its number, from 1, which no other revision of the resource has."`
	Description  string `json:"description" doc:"What it changes; empty for nothing."`
	ContentType  string `json:"content_type" enum:"application/vnd.mylab.kubernetes+yaml" doc:"What its content is: a YAML file of Kubernetes objects."`
	ContentHash  string `json:"content_hash" doc:"The SHA-256 of its content, in hex."`
	Source       string `json:"source" enum:"save,restore,git" doc:"Where it came from: save, restore for a copy of an older revision, or git, a sync of the project's git binding (GIT-03)."`
	RestoredFrom *int64 `json:"restored_from" doc:"The number of the revision that a restore copied; null otherwise."`
	// Git is the commit of a revision from git.
	Git       api.Nullable[gitopsapi.GitRevision] `json:"git" doc:"The commit that a sync wrote a revision of the source git from, and its subject; null for the other sources."`
	CreatedAt time.Time                           `json:"created_at" doc:"When it was created."`
	CreatedBy string                              `json:"created_by" doc:"The ID of the user who created it: for one from git, the binding's user."`
}

// ResourceRevision is a revision, with its content.
type ResourceRevision struct {
	ResourceRevisionSummary
	Content string `json:"content" doc:"The file, of at most 1 MiB. It isn't encrypted, and its ${NAME} references stay unresolved: secrets belong in variables, and a secret variable only in a Secret's stringData."`
}

// SavedResourceRevision is a new revision's answer, or a restore's: the
// revision, and its deployment, when the request asked for one (#244, #253).
type SavedResourceRevision struct {
	ResourceRevision
	Deployment *deploymentsapi.Deployment `json:"deployment" doc:"The deployment of the new revision, queued, when the request asked for one with deploy: true; null otherwise."`
}

func refOf(r resources.RevisionRef) ResourceRevisionRef {
	return ResourceRevisionRef{Number: r.Number, ContentHash: r.ContentHash, CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy}
}

// ResourceOf returns r as the API shows it.
func ResourceOf(r resources.Resource) Resource {
	return Resource{
		ID: r.ID, Name: r.Name, Description: r.Description, Namespace: r.Namespace, LatestRevision: refOf(r.Latest),
		ManagedByGit: r.ManagedByGit(), MissingFromGit: r.Git != nil && r.Git.Missing, Git: gitopsapi.SourceOf(r.Git),
		CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy, UpdatedAt: r.UpdatedAt.UTC(), UpdatedBy: r.UpdatedBy,
	}
}

// SummaryOf returns r without its content, as the API shows it.
func SummaryOf(r resources.Revision) ResourceRevisionSummary {
	out := ResourceRevisionSummary{
		ID: r.ID, Number: r.Number, Description: r.Description, ContentType: r.ContentType, ContentHash: r.ContentHash,
		Source: r.Source, Git: gitopsapi.RevisionOf(r.GitCommit, r.GitSubject), CreatedAt: r.CreatedAt.UTC(),
		CreatedBy: r.CreatedBy,
	}
	if r.RestoredFrom > 0 {
		out.RestoredFrom = &r.RestoredFrom
	}
	return out
}

// RevisionOf returns r as the API shows it.
func RevisionOf(r resources.Revision) ResourceRevision {
	return ResourceRevision{ResourceRevisionSummary: SummaryOf(r), Content: r.Content}
}

// ResourceEvent is the data of resource.updated: the resource, and whether
// it was deleted.
type ResourceEvent struct {
	Resource
	Deleted bool `json:"deleted" doc:"Whether the resource was deleted."`
}

// ResourceUpdated is the event of a resource that was created, changed,
// got a revision, or was deleted.
var ResourceUpdated = events.NewType[ResourceEvent]("resource.updated", rbac.ResourcesRead)

// Publisher publishes the resources' resource.updated events through a
// broker. It's the resources service's Publisher.
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher that publishes through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the resource, or its deletion, once the transaction
// that ctx is in commits.
func (p *Publisher) Updated(ctx context.Context, r resources.Resource, deleted bool) error {
	return ResourceUpdated.Publish(ctx, p.broker, r.ProjectID, ResourceEvent{Resource: ResourceOf(r), Deleted: deleted})
}

// ResourceValidationProblem is an error or a warning of a validation, at its
// position.
type ResourceValidationProblem struct {
	Code     string `json:"code" doc:"What kind of problem, such as cluster_scoped_kind or namespace_unknown, which the message starts with."`
	Location string `json:"location" doc:"Where in the file, as a path such as documents[1].spec.template.spec.containers[0].image; empty for the file."`
	Message  string `json:"message" doc:"What's wrong, and what to do."`
	Line     int    `json:"line,omitempty" doc:"The line, from 1, when known."`
	Column   int    `json:"column,omitempty" doc:"The column, from 1, when known."`
}

// ResourceVariableReference is a variable that a file references.
type ResourceVariableReference struct {
	Name     string `json:"name" doc:"The variable's name."`
	InSecret bool   `json:"in_secret" doc:"Whether every reference is in a Secret's stringData, the only place where a secret variable may be."`
	Required bool   `json:"required" doc:"Whether deploying needs it: false for a reference with a default, ${NAME:-x} or ${NAME-x}."`
}

// ResourceValidationReport is what the validation of a file found.
type ResourceValidationReport struct {
	Valid               bool                        `json:"valid" doc:"Whether the file has no error, so that it saves."`
	Errors              []ResourceValidationProblem `json:"errors" doc:"What refuses the file."`
	Warnings            []ResourceValidationProblem `json:"warnings" doc:"What doesn't, such as an image without a tag, a container without resource requests, or a variable that neither the project nor the platform has yet."`
	Objects             []ResourceObject            `json:"objects" doc:"The file's objects, in its order."`
	VariablesReferenced []ResourceVariableReference `json:"variables_referenced" doc:"The variables that the file references."`
	VariablesMissing    []string                    `json:"variables_missing" doc:"Those that it requires and neither the project nor the platform has: deploying fails until one does."`
}

// ReportOf returns r as the API shows it.
func ReportOf(r manifest.Report) ResourceValidationReport {
	problems := func(ps []manifest.Problem) []ResourceValidationProblem {
		out := make([]ResourceValidationProblem, len(ps))
		for i, p := range ps {
			out[i] = ResourceValidationProblem{Code: p.Code, Location: p.Location, Message: p.Message, Line: p.Line, Column: p.Column}
		}
		return out
	}
	objs := make([]ResourceObject, len(r.Objects))
	for i, o := range r.Objects {
		objs[i] = ResourceObject{Group: o.Group, Version: o.Version, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}
	}
	refs := make([]ResourceVariableReference, len(r.References))
	for i, ref := range r.References {
		refs[i] = ResourceVariableReference{Name: ref.Name, InSecret: ref.InSecret, Required: ref.Required}
	}
	return ResourceValidationReport{Valid: r.Valid, Errors: problems(r.Errors), Warnings: problems(r.Warnings), Objects: objs,
		VariablesReferenced: refs, VariablesMissing: r.Missing}
}

// CreateResourceRequest is the body of POST P/resources.
type CreateResourceRequest struct {
	Name                string `json:"name" doc:"The resource's name: 1 to 63 lower-case letters, digits and hyphens, starting with a letter. It never changes." example:"whoami"`
	Description         string `json:"description,omitempty" required:"false" doc:"What the resource is for."`
	Namespace           string `json:"namespace,omitempty" required:"false" doc:"The default namespace of the objects that name none: a namespace of the project's." example:"shop"`
	Content             string `json:"content" doc:"ResourceRevision 1's content: a YAML file of one or more Kubernetes objects, of at most 1 MiB, which isn't encrypted. Secrets belong in variables."`
	RevisionDescription string `json:"revision_description,omitempty" required:"false" doc:"ResourceRevision 1's description."`
	Deploy              bool   `json:"deploy,omitempty" required:"false" doc:"Deploy revision 1 too, which needs deployments.create besides resources.create: the resource, its revision and the deployment are saved together, or none of them is (#244)."`
	TimeoutSeconds      int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger             string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Adopt               bool   `json:"adopt,omitempty" required:"false" doc:"With deploy: true, take over the file's cluster-scoped objects that the cluster has without myLab's labels (K8S-14), as a deploy's adopt does."`
}

// ValidateResourceRequest is the body of POST P/resources/validate.
type ValidateResourceRequest struct {
	Name      string `json:"name,omitempty" required:"false" doc:"The resource's name, whose own objects aren't another resource's, as saving a revision of it does."`
	Namespace string `json:"namespace,omitempty" required:"false" doc:"The default namespace of the objects that name none."`
	Content   string `json:"content" doc:"The file, of at most 1 MiB."`
}

// UpdateResourceRequest is the body of PATCH P/resources/{resource_id}.
type UpdateResourceRequest struct {
	Description *string `json:"description,omitempty" required:"false" doc:"What the resource is for. The name never changes."`
	Namespace   *string `json:"namespace,omitempty" required:"false" doc:"The default namespace of the objects that name none, a namespace of the project's; empty for none. It applies from the next revision."`
}

// CreateResourceRevisionRequest is the body of POST P/resources/{resource_id}/revisions.
type CreateResourceRevisionRequest struct {
	Content      string `json:"content" doc:"The new revision's content: a YAML file of at most 1 MiB, which must differ from the latest revision's."`
	BaseRevision int64  `json:"base_revision" minimum:"1" doc:"The number of the revision that this one is based on, which must be the latest: otherwise a 409 revision_conflict."`
	Description  string `json:"description,omitempty" required:"false" doc:"What the revision changes."`
	Deploy       bool   `json:"deploy,omitempty" required:"false" doc:"Deploy the new revision too, which needs deployments.create besides resources.update: the revision and the deployment are saved together, or neither is (#244)."`
	// TimeoutSeconds, Trigger and Adopt are the deploy's, as a resource's
	// deploy's.
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Adopt          bool   `json:"adopt,omitempty" required:"false" doc:"With deploy: true, take over the file's cluster-scoped objects that the cluster has without myLab's labels (K8S-14), as a deploy's adopt does."`
}

// RestoreResourceRequest is the body of a restore.
type RestoreResourceRequest struct {
	Description string `json:"description,omitempty" required:"false" doc:"The new revision's description."`
	Deploy      bool   `json:"deploy,omitempty" required:"false" doc:"Deploy the new revision too, which needs deployments.create besides resources.update: the revision and the deployment are saved together, or neither is (#253)."`
	// TimeoutSeconds, Trigger and Adopt are the deploy's, as
	// CreateResourceRevisionRequest's.
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Adopt          bool   `json:"adopt,omitempty" required:"false" doc:"With deploy: true, take over the file's cluster-scoped objects that the cluster has without myLab's labels (K8S-14), as a deploy's adopt does."`
}

type listResourcesInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `query:"namespace" required:"false" doc:"Only the resources with an object in this namespace."`
	api.ListParams
}

type listResourcesOutput struct {
	Body api.Page[Resource]
}

type createResourceInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateResourceRequest
}

type validateInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      ValidateResourceRequest
}

type validateOutput struct {
	Body ResourceValidationReport
}

type resourceInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
}

type createdResourceOutput struct {
	Status int
	Body   CreatedResource
}

// ResourceWithNotes is a resource as its get shows it: with its latest revision's content and objects, and the notes that reference it (NOTE-03).
type ResourceWithNotes struct {
	ResourceDetail
	api.Notes
}

type resourceWithNotesOutput struct {
	Body ResourceWithNotes
}

type updateResourceInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	Body       UpdateResourceRequest
}

type updatedResourceOutput struct {
	Body Resource
}

type listRevisionsInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	api.ListParams
}

type listRevisionsOutput struct {
	Body api.Page[ResourceRevisionSummary]
}

type createRevisionInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	Body       CreateResourceRevisionRequest
}

type revisionInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	Number     int64  `path:"number" minimum:"1" doc:"The revision's number."`
}

type restoreInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	ResourceID string `path:"resource_id" doc:"The resource's ID."`
	Number     int64  `path:"number" minimum:"1" doc:"The revision's number."`
	// Body is optional: a restore without a description.
	Body *RestoreResourceRequest `required:"false"`
}

type revisionOutput struct {
	Body ResourceRevision
}

type savedRevisionOutput struct {
	Status int
	Body   SavedResourceRevision
}

// detail returns the resource, its latest revision and its objects as the
// API shows them.
func detail(r resources.Resource, rev resources.Revision, objs []resources.Object) ResourceDetail {
	out := ResourceDetail{Resource: ResourceOf(r), Content: rev.Content, Objects: make([]ResourceObject, len(objs))}
	for i, o := range objs {
		out.Objects[i] = ResourceObject{Group: o.Group, Version: o.Version, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name,
			Missing: o.Missing}
	}
	return out
}

const invalidDoc = "A file that the validation refuses is a 422 resource_invalid, whose errors are at their lines and " +
	"columns, each message starting with its code: cluster_scoped_kind, namespace_unknown, object_duplicate, " +
	"object_owned, label_reserved, secret_variable_not_allowed, variable_reserved, object_invalid, no_objects or " +
	"yaml_invalid. POST …/resources/validate reports the same."

// deployDoc describes a save, or a restore, that deploys too (#244, #253).
const deployDoc = "Every check of a resource's deploy (POST …/resources/{resource_id}/deployments) runs first, against " +
	"the file, but expected_revision's, and the deploy's own refusals save nothing: a deployment of the resource " +
	"queued or running is a 409 deployment_in_progress, and no worker with Kubernetes credentials a 503 " +
	"cluster_unavailable. " + deploymentsapi.ResourceStartDoc

// RegisterResources registers on a the operations of the resources, which s
// serves, and d deploys, for a save, or a restore, that deploys too (#244,
// #253). s and d are nil when a serves no requests, as for the OpenAPI
// document.
func RegisterResources(a *api.API, s *resources.Service, d *deployments.Service) {
	k8s := api.ClusterKubernetes
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-resources", Method: http.MethodGet, Path: ResourcesPath,
			Summary:     "List a project's resources",
			Description: "Lists the Kubernetes project's resources, in the order of their IDs, with their latest revisions: with namespace, those that have an object in it.",
			Tags:        []string{"Resources"}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ResourcesRead), ClusterType: k8s,
	}, func(ctx context.Context, in *listResourcesInput) (*listResourcesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, in.Namespace, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Resource, len(list))
		for i, r := range list {
			items[i] = ResourceOf(r)
		}
		return &listResourcesOutput{Body: api.NewPage(items, in.Limit, func(r Resource) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-resource", Method: http.MethodPost, Path: ResourcesPath,
			Summary: "Create a resource",
			Description: "Creates a resource, a YAML file of one or more Kubernetes objects, with its revision 1, and answers " +
				"201 with it, and deployment: null. A name that the project has is a 409 resource_name_taken, and a " +
				"default namespace that isn't the project's a 422 namespace_unknown. " + invalidDoc + "\n\n" +
				"With deploy: true, which needs deployments.create besides resources.create, it deploys revision 1 " +
				"too, and answers 202 with the resource and the deployment, queued: the resource, its revision and " +
				"the deployment are saved in one transaction, or none of them is. " + deployDoc,
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  MaxBodyBytes,
		},
		Permission: string(rbac.ResourcesCreate), ClusterType: k8s, Idempotent: true,
	}, func(ctx context.Context, in *createResourceInput) (*createdResourceOutput, error) {
		nr := resources.NewResource{Name: in.Body.Name, Description: in.Body.Description,
			Namespace: in.Body.Namespace, Content: in.Body.Content, RevisionDescription: in.Body.RevisionDescription}
		if in.Body.Deploy {
			r, rev, objs, dep, err := d.CreateResourceAndDeploy(ctx, in.ProjectID, nr, deployments.NewDeployment{
				Timeout: time.Duration(in.Body.TimeoutSeconds) * time.Second, Trigger: in.Body.Trigger, Adopt: in.Body.Adopt,
			})
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &createdResourceOutput{Status: http.StatusAccepted, Body: CreatedResource{ResourceDetail: detail(r, rev, objs),
				Deployment: &deployment}}, nil
		}
		r, rev, objs, err := s.Create(ctx, in.ProjectID, nr)
		if err != nil {
			return nil, err
		}
		return &createdResourceOutput{Status: http.StatusCreated, Body: CreatedResource{ResourceDetail: detail(r, rev, objs)}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "validate-resource", Method: http.MethodPost, Path: ValidatePath,
			Summary: "Validate a resource's file",
			Description: "Validates a file as saving it as a revision would, and answers 200 with the report, valid or not: " +
				"its errors and warnings, each with its code, at its line and column, its objects, and the variables " +
				"that it references. It saves nothing.",
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound},
			MaxBodyBytes: MaxBodyBytes,
		},
		Permission: string(rbac.ResourcesRead), ClusterType: k8s,
	}, func(ctx context.Context, in *validateInput) (*validateOutput, error) {
		r, err := s.Validate(ctx, in.ProjectID, in.Body.Name, in.Body.Namespace, in.Body.Content)
		if err != nil {
			return nil, err
		}
		return &validateOutput{Body: ReportOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-resource", Method: http.MethodGet, Path: ResourcePath,
			Summary:     "Get a resource",
			Description: "Returns the resource, with its latest revision's content and objects, and the notes that reference it.",
			Tags:        []string{"Resources"}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ResourcesRead), ClusterType: k8s,
	}, func(ctx context.Context, in *resourceInput) (*resourceWithNotesOutput, error) {
		r, rev, objs, err := s.Get(ctx, in.ProjectID, in.ResourceID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, resources.TargetType, r.ID)
		if err != nil {
			return nil, err
		}
		return &resourceWithNotesOutput{Body: ResourceWithNotes{ResourceDetail: detail(r, rev, objs), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-resource", Method: http.MethodPatch, Path: ResourcePath,
			Summary: "Update a resource",
			Description: "Changes the resource's description, or its default namespace, which applies from the next " +
				"revision. Its name never changes. A resource that git manages is a 409 managed_by_git: change its " +
				"file in the repository, or detach it first.",
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
		},
		Permission: string(rbac.ResourcesUpdate), ClusterType: k8s,
	}, func(ctx context.Context, in *updateResourceInput) (*updatedResourceOutput, error) {
		r, err := s.Update(ctx, in.ProjectID, in.ResourceID, resources.Update{Description: in.Body.Description,
			Namespace: in.Body.Namespace})
		if err != nil {
			return nil, err
		}
		return &updatedResourceOutput{Body: ResourceOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-resource", Method: http.MethodDelete, Path: ResourcePath,
			Summary: "Delete a resource",
			Description: "Deletes the resource, with its revisions and objects, from myLab: never anything in the " +
				"cluster. A resource that git manages, even one whose file is gone from git, is a 409 managed_by_git: " +
				"detach it first.",
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ResourcesDelete), ClusterType: k8s,
	}, func(ctx context.Context, in *resourceInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.ResourceID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-resource-revisions", Method: http.MethodGet, Path: RevisionsPath,
			Summary:     "List a resource's revisions",
			Description: "Lists the resource's revisions, newest first, without their content.",
			Tags:        []string{"Resources"}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ResourcesRead), ClusterType: k8s,
	}, func(ctx context.Context, in *listRevisionsInput) (*listRevisionsOutput, error) {
		// The cursor's key is a revision's number.
		after, err := in.AfterKey(func(k string) bool {
			n, err := strconv.ParseInt(k, 10, 64)
			return err == nil && n >= 1
		})
		if err != nil {
			return nil, err
		}
		var before int64
		if after != "" {
			before, _ = strconv.ParseInt(after, 10, 64)
		}
		list, err := s.Revisions(ctx, in.ProjectID, in.ResourceID, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]ResourceRevisionSummary, len(list))
		for i, r := range list {
			items[i] = SummaryOf(r)
		}
		return &listRevisionsOutput{Body: api.NewPage(items, in.Limit, func(r ResourceRevisionSummary) string {
			return strconv.FormatInt(r.Number, 10)
		})}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-resource-revision", Method: http.MethodPost, Path: RevisionsPath,
			Summary: "Save a resource's revision",
			Description: "Saves a new revision of the resource, based on base_revision, which must be the latest: " +
				"otherwise a 409 revision_conflict, and answers 201 with it, and deployment: null. Content that the " +
				"latest revision has already is a 409 revision_unchanged. An object that another resource has is " +
				"object_owned. A resource that git manages is a 409 managed_by_git: change its file in the " +
				"repository, or detach it first. " + invalidDoc + "\n\n" +
				"With deploy: true, which needs deployments.create besides resources.update, it deploys the new " +
				"revision too, and answers 202 with the revision and the deployment, queued: the revision and the " +
				"deployment are saved in one transaction, or neither is. " + deployDoc,
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  MaxBodyBytes,
		},
		Permission: string(rbac.ResourcesUpdate), ClusterType: k8s, Idempotent: true,
	}, func(ctx context.Context, in *createRevisionInput) (*savedRevisionOutput, error) {
		nr := resources.NewRevision{Content: in.Body.Content, Description: in.Body.Description, BaseRevision: in.Body.BaseRevision}
		if in.Body.Deploy {
			rev, dep, err := d.AddResourceRevisionAndDeploy(ctx, in.ProjectID, in.ResourceID, nr, deployments.NewDeployment{
				Timeout: time.Duration(in.Body.TimeoutSeconds) * time.Second, Trigger: in.Body.Trigger, Adopt: in.Body.Adopt,
			})
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &savedRevisionOutput{Status: http.StatusAccepted, Body: SavedResourceRevision{ResourceRevision: RevisionOf(rev),
				Deployment: &deployment}}, nil
		}
		rev, err := s.AddRevision(ctx, in.ProjectID, in.ResourceID, nr)
		if err != nil {
			return nil, err
		}
		return &savedRevisionOutput{Status: http.StatusCreated, Body: SavedResourceRevision{ResourceRevision: RevisionOf(rev)}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-resource-revision", Method: http.MethodGet, Path: RevisionPath,
			Summary:     "Get a resource's revision",
			Description: "Returns the resource's revision with the number, with its content.",
			Tags:        []string{"Resources"}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ResourcesRead), ClusterType: k8s,
	}, func(ctx context.Context, in *revisionInput) (*revisionOutput, error) {
		rev, err := s.Revision(ctx, in.ProjectID, in.ResourceID, in.Number)
		if err != nil {
			return nil, err
		}
		return &revisionOutput{Body: RevisionOf(rev)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "restore-resource-revision", Method: http.MethodPost, Path: RestorePath,
			Summary: "Restore a resource's revision",
			Description: "Saves a new revision of the resource with the content of the revision with the number, which " +
				"it names as restored_from, and answers 201 with it, and deployment: null: history never changes. The " +
				"content is validated again, as the project's namespaces and other resources may have changed. " +
				"Content that the latest revision has already is a 409 revision_unchanged. A resource that git " +
				"manages may be restored, as in an emergency: the restore pauses the binding's auto-deploy for it, " +
				"which the resource's git.auto_deploy_paused and the binding's auto_deploy_paused show, until the next " +
				"push that changes its file, which writes the file as a revision, resumes the auto-deploy and deploys " +
				"it (GIT-03). " + invalidDoc + "\n\n" +
				"With deploy: true, which needs deployments.create besides resources.update, it deploys the new " +
				"revision too, and answers 202 with the revision and the deployment, queued: the revision and the " +
				"deployment are saved in one transaction, or neither is (#253). " + deployDoc,
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.ResourcesUpdate), ClusterType: k8s, Idempotent: true,
	}, func(ctx context.Context, in *restoreInput) (*savedRevisionOutput, error) {
		var body RestoreResourceRequest
		if in.Body != nil {
			body = *in.Body
		}
		if body.Deploy {
			rev, dep, err := d.RestoreResourceAndDeploy(ctx, in.ProjectID, in.ResourceID, in.Number, body.Description,
				deployments.NewDeployment{
					Timeout: time.Duration(body.TimeoutSeconds) * time.Second, Trigger: body.Trigger, Adopt: body.Adopt,
				})
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &savedRevisionOutput{Status: http.StatusAccepted, Body: SavedResourceRevision{ResourceRevision: RevisionOf(rev),
				Deployment: &deployment}}, nil
		}
		rev, err := s.Restore(ctx, in.ProjectID, in.ResourceID, in.Number, body.Description)
		if err != nil {
			return nil, err
		}
		return &savedRevisionOutput{Status: http.StatusCreated, Body: SavedResourceRevision{ResourceRevision: RevisionOf(rev)}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "detach-resource", Method: http.MethodPost, Path: DetachPath,
			Summary: "Detach a resource from git",
			Description: "Detaches a resource that came from git (GIT-03) from its binding: it's a normal resource " +
				"again, which the API may change and delete, and the binding's syncs skip its file until it's " +
				"attached again, and never deploy it. One that's detached already stays so. A resource that didn't " +
				"come from git, or whose binding was deleted, is a 409 resource_not_from_git.",
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ResourcesUpdate), ClusterType: k8s,
	}, func(ctx context.Context, in *resourceInput) (*updatedResourceOutput, error) {
		r, err := s.Detach(ctx, in.ProjectID, in.ResourceID)
		if err != nil {
			return nil, err
		}
		return &updatedResourceOutput{Body: ResourceOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "attach-resource", Method: http.MethodPost, Path: AttachPath,
			Summary: "Attach a resource to git again",
			Description: "Attaches a resource that was detached from git to its binding again: git manages it from " +
				"now on, and the binding's next sync, which this asks for, writes its file as a new revision when the " +
				"file differs from the latest one, which the binding's auto-deploy deploys, and marks it missing from " +
				"git when the file is gone. One that git manages already stays so. A resource that didn't come from " +
				"git, or whose binding was deleted, is a 409 resource_not_from_git.",
			Tags: []string{"Resources"}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ResourcesUpdate), ClusterType: k8s,
	}, func(ctx context.Context, in *resourceInput) (*updatedResourceOutput, error) {
		r, err := s.Attach(ctx, in.ProjectID, in.ResourceID)
		if err != nil {
			return nil, err
		}
		return &updatedResourceOutput{Body: ResourceOf(r)}, nil
	})
}
