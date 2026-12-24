// Package stacksapi is the HTTP API of the stacks (DESIGN §5, DEP-01): a
// project's stacks and their revisions, which package stacks serves, and
// the detach and attach of a stack that came from git (GIT-03).
package stacksapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitopsapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/compose"
)

// The paths of the operations.
const (
	StacksPath    = api.ProjectPath + "/stacks"
	StackPath     = StacksPath + "/{stack_id}"
	RevisionsPath = StackPath + "/revisions"
	RevisionPath  = RevisionsPath + "/{number}"
	RestorePath   = RevisionPath + "/restore"
	// DetachPath and AttachPath are the paths of a stack's detach from
	// git, and of its attach again (GIT-03).
	DetachPath = StackPath + "/detach"
	AttachPath = StackPath + "/attach"
)

// MaxBodyBytes bounds the bodies that carry a revision's content, of at
// most stacks.MaxContentBytes, escaped in JSON.
const MaxBodyBytes = 512 << 10

// RevisionRef is what a stack shows of its latest revision.
type RevisionRef struct {
	Number      int64     `json:"number" doc:"The revision's number."`
	ContentHash string    `json:"content_hash" doc:"The SHA-256 of its content, in hex."`
	CreatedAt   time.Time `json:"created_at" doc:"When it was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created it."`
}

// Stack is a stack, as lists show it: without its content.
type Stack struct {
	ID             string      `json:"id" doc:"The stack's ID."`
	Name           string      `json:"name" doc:"Its name, unique in the project, which is its namespace in the cluster, and never changes."`
	Description    string      `json:"description" doc:"What it's for; empty for nothing."`
	LatestRevision RevisionRef `json:"latest_revision" doc:"Its highest revision: its desired state."`
	ManagedByGit   bool        `json:"managed_by_git" doc:"Whether git manages the stack (GIT-03): its compose.yaml is in its binding's folder, and it isn't detached. Each sync of the binding writes the file as a revision when it changes, and a change of its description or its content, or its deletion, through the API is a 409 managed_by_git: change the file in the repository, or detach the stack first. A restore is still allowed, and pauses the binding's auto-deploy for it."`
	MissingFromGit bool        `json:"missing_from_git" doc:"Whether its file is gone from git. Nothing is deleted or undeployed: the stack stays as it was."`
	// Git is where git keeps the stack.
	Git       api.Nullable[gitopsapi.GitSource] `json:"git" doc:"Where git keeps the stack, the commit that its latest revision from git came from, and whether its auto-deploy is paused; null for a stack that didn't come from git, or whose binding was deleted."`
	CreatedAt time.Time                         `json:"created_at" doc:"When it was created."`
	CreatedBy string                            `json:"created_by" doc:"The ID of the user who created it: for one that came from git, its binding's user, on whose behalf the binding acts."`
	UpdatedAt time.Time                         `json:"updated_at" doc:"When it, or its revisions, last changed."`
	UpdatedBy string                            `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// StackDetail is a stack, with its latest revision's content.
type StackDetail struct {
	Stack
	Content string `json:"content" doc:"The latest revision's content, a Compose file."`
}

// RevisionSummary is a revision, as lists show it: without its content.
type RevisionSummary struct {
	ID              string  `json:"id" doc:"The revision's ID."`
	Number          int64   `json:"number" doc:"Its number, from 1, which no other revision of the stack has."`
	Description     string  `json:"description" doc:"What it changes; empty for nothing."`
	ContentType     string  `json:"content_type" enum:"application/compose+yaml" doc:"What its content is: a Compose file."`
	ContentHash     string  `json:"content_hash" doc:"The SHA-256 of its content, in hex."`
	Source          string  `json:"source" enum:"api,restore,cli,git" doc:"Where it came from: api, cli for the CLI's, which its request says, restore for a copy of an older revision, or git, a sync of the project's git binding (GIT-03)."`
	SourceReference *string `json:"source_reference" doc:"Reserved; null."`
	RestoredFrom    *int64  `json:"restored_from" doc:"The number of the revision that a restore copied; null otherwise."`
	// Git is the commit of a revision from git.
	Git       api.Nullable[gitopsapi.GitRevision] `json:"git" doc:"The commit that a sync wrote a revision of the source git from, and its subject; null for the other sources."`
	CreatedAt time.Time                           `json:"created_at" doc:"When it was created."`
	CreatedBy string                              `json:"created_by" doc:"The ID of the user who created it: for one from git, the binding's user."`
}

// Revision is a revision, with its content. Revisions never change.
type Revision struct {
	RevisionSummary
	Content string `json:"content" doc:"The definition, a Compose file of at most 256 KiB. It isn't encrypted, and its ${NAME} references stay unresolved: secrets belong in variables."`
}

// CreatedStack is a create's answer: the stack, with revision 1's content,
// and the deployment of that revision, when the create asked for one (#244).
type CreatedStack struct {
	StackDetail
	Deployment *deploymentsapi.Deployment `json:"deployment" doc:"The deployment of revision 1, queued, when the create asked for one with deploy: true; null otherwise."`
}

// SavedRevision is a new revision's answer: the revision, and the deployment
// of it, when the request asked for one (#244).
type SavedRevision struct {
	Revision
	Deployment *deploymentsapi.Deployment `json:"deployment" doc:"The deployment of the new revision, queued, when the request asked for one with deploy: true; null otherwise."`
}

// Restored is a restore's answer: the new revision, and the deployment of
// it, when the restore asked for one.
type Restored struct {
	Revision   Revision                   `json:"revision" doc:"The new revision, with the content of the one restored."`
	Deployment *deploymentsapi.Deployment `json:"deployment" doc:"The deployment of the new revision, queued, when the restore asked for one with deploy: true; null otherwise."`
}

func refOf(r stacks.RevisionRef) RevisionRef {
	return RevisionRef{Number: r.Number, ContentHash: r.ContentHash, CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy}
}

// StackOf returns s as lists show it.
func StackOf(s stacks.Stack) Stack {
	return Stack{
		ID: s.ID, Name: s.Name, Description: s.Description, LatestRevision: refOf(s.Latest),
		ManagedByGit: s.ManagedByGit(), MissingFromGit: s.Git != nil && s.Git.Missing, Git: gitopsapi.SourceOf(s.Git),
		CreatedAt: s.CreatedAt.UTC(), CreatedBy: s.CreatedBy, UpdatedAt: s.UpdatedAt.UTC(), UpdatedBy: s.UpdatedBy,
	}
}

// SummaryOf returns r as lists show it.
func SummaryOf(r stacks.Revision) RevisionSummary {
	out := RevisionSummary{
		ID: r.ID, Number: r.Number, Description: r.Description, ContentType: r.ContentType, ContentHash: r.ContentHash,
		Source: r.Source, Git: gitopsapi.RevisionOf(r.GitCommit, r.GitSubject), CreatedAt: r.CreatedAt.UTC(),
		CreatedBy: r.CreatedBy,
	}
	if r.SourceReference != "" {
		out.SourceReference = &r.SourceReference
	}
	if r.RestoredFrom > 0 {
		out.RestoredFrom = &r.RestoredFrom
	}
	return out
}

// RevisionOf returns r with its content.
func RevisionOf(r stacks.Revision) Revision {
	return Revision{RevisionSummary: SummaryOf(r), Content: r.Content}
}

type listStacksInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listStacksOutput struct {
	Body api.Page[Stack]
}

// CreateStackRequest is the body of POST P/stacks.
type CreateStackRequest struct {
	Name                string `json:"name" doc:"The stack's name: 1 to 24 lower-case letters, digits and hyphens, starting and ending with a letter or a digit. It's the stack's namespace in the cluster, and never changes." example:"hello"`
	Description         string `json:"description,omitempty" required:"false" doc:"What the stack is for."`
	Content             string `json:"content" doc:"Revision 1's content: a Compose file, a YAML mapping of at most 256 KiB, which isn't encrypted. Secrets belong in variables."`
	RevisionDescription string `json:"revision_description,omitempty" required:"false" doc:"Revision 1's description."`
	Source              string `json:"source,omitempty" required:"false" enum:"api,cli" doc:"Where revision 1 comes from: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Deploy              bool   `json:"deploy,omitempty" required:"false" doc:"Deploy revision 1 too, which needs deployments.create besides stacks.create: the stack, its revision and the deployment are saved together, or none of them is (#244)."`
	TimeoutSeconds      int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger             string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type createStackInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateStackRequest
}

type stackInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
}

type createdStackOutput struct {
	Status int
	Body   CreatedStack
}

// StackWithNotes is a stack as its get shows it: with its latest revision's content, and the notes that reference it (NOTE-03).
type StackWithNotes struct {
	StackDetail
	api.Notes
}

type stackWithNotesOutput struct {
	Body StackWithNotes
}

// UpdateStackRequest is the body of PATCH P/stacks/{stack_id}.
type UpdateStackRequest struct {
	Description *string `json:"description,omitempty" required:"false" doc:"What the stack is for. The name never changes."`
}

type updateStackInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	Body      UpdateStackRequest
}

type updatedStackOutput struct {
	Body Stack
}

type listRevisionsInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	api.ListParams
}

type listRevisionsOutput struct {
	Body api.Page[RevisionSummary]
}

// CreateRevisionRequest is the body of POST P/stacks/{stack_id}/revisions.
type CreateRevisionRequest struct {
	Content      string `json:"content" doc:"The new revision's content: a Compose file, a YAML mapping of at most 256 KiB, which must differ from the latest revision's."`
	Description  string `json:"description,omitempty" required:"false" doc:"What the revision changes."`
	BaseRevision *int64 `json:"base_revision,omitempty" required:"false" minimum:"1" doc:"The number of the revision that this one is based on, which must be the latest: otherwise a 409 revision_conflict, whose details name the latest. Without it, the revision applies to whatever is latest."`
	Source       string `json:"source,omitempty" required:"false" enum:"api,cli" doc:"Where the revision comes from: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
	Deploy       bool   `json:"deploy,omitempty" required:"false" doc:"Deploy the new revision too, which needs deployments.create besides stacks.update: the revision and the deployment are saved together, or neither is (#244)."`
	// TimeoutSeconds and Trigger are the deploy's, as RestoreRequest's.
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type createRevisionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	Body      CreateRevisionRequest
}

type revisionInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	Number    int64  `path:"number" minimum:"1" doc:"The revision's number."`
}

type revisionOutput struct {
	Body Revision
}

type savedRevisionOutput struct {
	Status int
	Body   SavedRevision
}

// RestoreRequest is the body of POST …/revisions/{number}/restore.
type RestoreRequest struct {
	Description    string `json:"description,omitempty" required:"false" doc:"The new revision's description."`
	Deploy         bool   `json:"deploy,omitempty" required:"false" doc:"Deploy the new revision too, which needs deployments.create besides stacks.update: the revision and the deployment are saved together, or neither is."`
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"With deploy: true, how long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"With deploy: true, what starts the deploy: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type restoreInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	Number    int64  `path:"number" minimum:"1" doc:"The revision's number."`
	// Body is optional: a restore without a description.
	Body *RestoreRequest `required:"false"`
}

type restoreOutput struct {
	Status int
	Body   Restored
}

// ValidatePath is the path of the validation of a Compose file.
const ValidatePath = StacksPath + "/validate"

// ValidationProblem is an error or a warning of a validation, at its position.
type ValidationProblem struct {
	Location string `json:"location" doc:"Where in the file, as a path such as services.web.ports.0; empty for the file."`
	Message  string `json:"message" doc:"What's wrong, and what to do."`
	Line     int    `json:"line,omitempty" doc:"The line, from 1, when known."`
	Column   int    `json:"column,omitempty" doc:"The column, from 1, when known."`
}

// VariableReference is a variable that a file references.
type VariableReference struct {
	Name     string `json:"name" doc:"The variable's name."`
	Usage    string `json:"usage" enum:"interpolation,secret,config" doc:"How: ${NAME} in a value, a secret's environment, or ${NAME} in a config's content."`
	Required bool   `json:"required" doc:"Whether deploying needs it: false for a reference with a default, ${NAME:-x} or ${NAME-x}."`
}

// ValidationReport is what the validation of a Compose file found.
type ValidationReport struct {
	Valid               bool                `json:"valid" doc:"Whether the file has no error, so that it saves."`
	Errors              []ValidationProblem `json:"errors" doc:"What refuses the file."`
	Warnings            []ValidationProblem `json:"warnings" doc:"What doesn't, such as a property that docker stack deploy ignores, or a variable that neither the project nor the platform has yet."`
	Services            []string            `json:"services" doc:"The file's services, in its order."`
	Images              []string            `json:"images" doc:"Their images, in its order."`
	VariablesReferenced []VariableReference `json:"variables_referenced" doc:"The variables that the file references."`
	VariablesMissing    []string            `json:"variables_missing" doc:"Those that it requires and neither the project nor the platform has: deploying fails until one does."`
}

// ReportOf returns r as the API shows it.
func ReportOf(r compose.Report) ValidationReport {
	problems := func(ps []compose.Problem) []ValidationProblem {
		out := make([]ValidationProblem, len(ps))
		for i, p := range ps {
			out[i] = ValidationProblem{Location: p.Location, Message: p.Message, Line: p.Line, Column: p.Column}
		}
		return out
	}
	refs := make([]VariableReference, len(r.References))
	for i, ref := range r.References {
		refs[i] = VariableReference{Name: ref.Name, Usage: ref.Usage, Required: ref.Required}
	}
	return ValidationReport{
		Valid: r.Valid, Errors: problems(r.Errors), Warnings: problems(r.Warnings),
		Services: nonNil(r.Services), Images: nonNil(r.Images), VariablesReferenced: refs, VariablesMissing: nonNil(r.Missing),
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ValidateRequest is the body of POST P/stacks/validate.
type ValidateRequest struct {
	Content   string `json:"content" doc:"The Compose file, of at most 256 KiB."`
	StackName string `json:"stack_name,omitempty" required:"false" doc:"The stack's name, which checks the lengths of the names that Swarm derives from it, as saving does."`
}

type validateInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      ValidateRequest
}

type validateOutput struct {
	Body ValidationReport
}

// RegisterStacks registers on a the operations of the stacks, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterStacks(a *api.API, s *stacks.Service, d *deployments.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-stacks",
			Method:      http.MethodGet,
			Path:        StacksPath,
			Summary:     "List a project's stacks",
			Description: "Lists the project's stacks, in the order of their IDs, each with its latest revision, without its content.",
			Tags:        []string{"Stacks"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission:  string(rbac.StacksRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *listStacksInput) (*listStacksOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Stack, len(list))
		for i, st := range list {
			items[i] = StackOf(st)
		}
		return &listStacksOutput{Body: api.NewPage(items, in.Limit, func(st Stack) string { return st.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-stack",
			Method:      http.MethodPost,
			Path:        StacksPath,
			Summary:     "Create a stack",
			Description: "Creates a stack, with revision 1 of its content, and answers 201 with it, and deployment: null. " +
				"A name that another stack of the project has is a 409 stack_name_taken. The content is a Compose " +
				"file of at most 256 KiB, which POST …/stacks/validate's checks must pass (422 stack_invalid). It " +
				"isn't encrypted, and its ${NAME} references stay unresolved: secrets belong in variables.\n\n" +
				"With deploy: true, which needs deployments.create besides stacks.create, it deploys revision 1 " +
				"too, and answers 202 with the stack and the deployment, queued. Every check of a deploy (POST " +
				"…/deployments) runs first, against the content, and the stack, its revision and the deployment " +
				"are saved in one transaction: a deploy that's refused, such as with no manager connected, a 503 " +
				"cluster_unavailable, saves no stack (#244). " + deploymentsapi.StartDoc,
			Tags: []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  MaxBodyBytes,
		},
		Permission:  string(rbac.StacksCreate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *createStackInput) (*createdStackOutput, error) {
		ns := stacks.NewStack{
			Name: in.Body.Name, Description: in.Body.Description, Content: in.Body.Content,
			RevisionDescription: in.Body.RevisionDescription, Source: in.Body.Source,
		}
		if in.Body.Deploy {
			st, rev, dep, err := d.CreateAndDeploy(ctx, in.ProjectID, ns, time.Duration(in.Body.TimeoutSeconds)*time.Second,
				in.Body.Trigger)
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &createdStackOutput{Status: http.StatusAccepted, Body: CreatedStack{
				StackDetail: StackDetail{Stack: StackOf(st), Content: rev.Content}, Deployment: &deployment}}, nil
		}
		st, rev, err := s.Create(ctx, in.ProjectID, ns)
		if err != nil {
			return nil, err
		}
		return &createdStackOutput{Status: http.StatusCreated, Body: CreatedStack{
			StackDetail: StackDetail{Stack: StackOf(st), Content: rev.Content}}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "validate-stack",
			Method:      http.MethodPost,
			Path:        ValidatePath,
			Summary:     "Validate a Compose file",
			Description: "Validates a Compose file as saving a revision does, without saving anything, and answers 200 " +
				"with the report, valid or not. The file goes through docker/cli's Compose loader, schema and " +
				"interpolation, of the CLI that the servers run, and the master's rules: every service has an image; " +
				"build, env_file, a config's or a secret's file, and bind mounts of relative paths are refused, since " +
				"the workers get the file and nothing else; configs take content: or external: true, and secrets " +
				"environment: NAME, a variable of the project or the platform, or external: true. A secret variable referenced as ${NAME} " +
				"in a value or a config's content, and a reserved name, are errors; a required variable that " +
				"neither the project nor the platform has is a warning. Each problem has its line and column. Saving a file with an " +
				"error is a 422 stack_invalid.",
			Tags:         []string{"Stacks"},
			Errors:       []int{http.StatusNotFound},
			MaxBodyBytes: MaxBodyBytes,
		},
		Permission:  string(rbac.StacksRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *validateInput) (*validateOutput, error) {
		r, err := s.Validate(ctx, in.ProjectID, in.Body.Content, in.Body.StackName)
		if err != nil {
			return nil, err
		}
		return &validateOutput{Body: ReportOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-stack",
			Method:      http.MethodGet,
			Path:        StackPath,
			Summary:     "Get a stack",
			Description: "Returns the stack, with its latest revision's content, and the notes that reference it.",
			Tags:        []string{"Stacks"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission:  string(rbac.StacksRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *stackInput) (*stackWithNotesOutput, error) {
		st, rev, err := s.Get(ctx, in.ProjectID, in.StackID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, stacks.TargetType, st.ID)
		if err != nil {
			return nil, err
		}
		return &stackWithNotesOutput{Body: StackWithNotes{StackDetail: StackDetail{Stack: StackOf(st), Content: rev.Content},
			Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-stack",
			Method:      http.MethodPatch,
			Path:        StackPath,
			Summary:     "Update a stack",
			Description: "Changes the stack's description: its name never changes, and its content changes with a new revision. " +
				"A stack that git manages is a 409 managed_by_git: change its file in the repository, or detach it first.",
			Tags:   []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  string(rbac.StacksUpdate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *updateStackInput) (*updatedStackOutput, error) {
		st, err := s.Update(ctx, in.ProjectID, in.StackID, in.Body.Description)
		if err != nil {
			return nil, err
		}
		return &updatedStackOutput{Body: StackOf(st)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-stack",
			Method:      http.MethodDelete,
			Path:        StackPath,
			Summary:     "Delete a stack",
			Description: "Deletes the stack's definition, its revisions and its history, and answers 204: it never touches " +
				"the cluster. A deployment queued or running is a 409 deployment_in_progress, and a stack that may be " +
				"deployed, whose most recent deployment that reached a worker is a deploy, or a remove that didn't " +
				"succeed, a 409 stack_deployed: undeploy it first. A stack that git manages, even one whose file is " +
				"gone from git, is a 409 managed_by_git: detach it first.",
			Tags:   []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  string(rbac.StacksDelete),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *stackInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.StackID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-stack-revisions",
			Method:      http.MethodGet,
			Path:        RevisionsPath,
			Summary:     "List a stack's revisions",
			Description: "Lists the stack's revisions, newest first, without their content.",
			Tags:        []string{"Stacks"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission:  string(rbac.StacksRead),
		ClusterType: api.ClusterSwarm,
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
		list, err := s.Revisions(ctx, in.ProjectID, in.StackID, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]RevisionSummary, len(list))
		for i, r := range list {
			items[i] = SummaryOf(r)
		}
		return &listRevisionsOutput{Body: api.NewPage(items, in.Limit, func(r RevisionSummary) string {
			return strconv.FormatInt(r.Number, 10)
		})}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-stack-revision",
			Method:      http.MethodPost,
			Path:        RevisionsPath,
			Summary:     "Create a stack revision",
			Description: "Saves a new revision of the stack, numbered one more than its highest, and answers 201 with it, " +
				"and deployment: null. Revisions never change. A base_revision that isn't the latest is a 409 " +
				"revision_conflict, and the latest revision's content a 409 revision_unchanged. A stack that git " +
				"manages is a 409 managed_by_git: change its file in the repository, or detach it first. A file that " +
				"POST …/stacks/validate's checks refuse is a 422 stack_invalid.\n\n" +
				"With deploy: true, which needs deployments.create besides stacks.update, it deploys the new " +
				"revision too, and answers 202 with the revision and the deployment, queued, as a restore with " +
				"deploy: true does. Every check of a deploy (POST …/deployments) runs first, against the new " +
				"revision's content, and the revision and the deployment are saved in one transaction: a deploy " +
				"that's refused, such as a 409 deployment_in_progress, or with no manager connected, a 503 " +
				"cluster_unavailable, saves no revision (#244). " + deploymentsapi.StartDoc,
			Tags: []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  MaxBodyBytes,
		},
		Permission:  string(rbac.StacksUpdate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *createRevisionInput) (*savedRevisionOutput, error) {
		nr := stacks.NewRevision{
			Content: in.Body.Content, Description: in.Body.Description, BaseRevision: in.Body.BaseRevision,
			Source: in.Body.Source,
		}
		if in.Body.Deploy {
			rev, dep, err := d.AddRevisionAndDeploy(ctx, in.ProjectID, in.StackID, nr,
				time.Duration(in.Body.TimeoutSeconds)*time.Second, in.Body.Trigger)
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &savedRevisionOutput{Status: http.StatusAccepted, Body: SavedRevision{Revision: RevisionOf(rev),
				Deployment: &deployment}}, nil
		}
		rev, err := s.AddRevision(ctx, in.ProjectID, in.StackID, nr)
		if err != nil {
			return nil, err
		}
		return &savedRevisionOutput{Status: http.StatusCreated, Body: SavedRevision{Revision: RevisionOf(rev)}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-stack-revision",
			Method:      http.MethodGet,
			Path:        RevisionPath,
			Summary:     "Get a stack revision",
			Description: "Returns the stack's revision with the number, with its content: a 404 revision_not_found " +
				"for a number that the stack has none of.",
			Tags:   []string{"Stacks"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.StacksRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *revisionInput) (*revisionOutput, error) {
		rev, err := s.Revision(ctx, in.ProjectID, in.StackID, in.Number)
		if err != nil {
			return nil, err
		}
		return &revisionOutput{Body: RevisionOf(rev)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "restore-stack-revision",
			Method:      http.MethodPost,
			Path:        RestorePath,
			Summary:     "Restore a stack revision",
			Description: "Saves a new revision of the stack with the content of the revision with the number, which " +
				"it names as restored_from, and answers 201 with it: history never changes. Content that the latest " +
				"revision has already is a 409 revision_unchanged. A stack that git manages may be restored, as in an " +
				"emergency: the restore pauses the binding's auto-deploy for it, which the stack's git.auto_deploy_paused " +
				"and the binding's auto_deploy_paused show, until the next push that changes its file, which writes the " +
				"file as a revision, resumes the auto-deploy and deploys it (GIT-03).\n\n" +
				"With deploy: true, which needs deployments.create besides stacks.update, it deploys the new " +
				"revision too, and answers 202 with the revision and the deployment, queued. Every check of a " +
				"deploy (POST …/deployments) runs first, against the content being restored, and the revision and " +
				"the deployment are saved in one transaction: with no manager connected, the answer is a 503 " +
				"cluster_unavailable, and no revision is created. " + deploymentsapi.StartDoc,
			Tags: []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
		},
		Permission:  string(rbac.StacksUpdate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *restoreInput) (*restoreOutput, error) {
		var body RestoreRequest
		if in.Body != nil {
			body = *in.Body
		}
		if body.Deploy {
			rev, dep, err := d.RestoreAndDeploy(ctx, in.ProjectID, in.StackID, in.Number, body.Description,
				time.Duration(body.TimeoutSeconds)*time.Second, body.Trigger)
			if err != nil {
				return nil, err
			}
			deployment := deploymentsapi.DeploymentOf(dep)
			return &restoreOutput{Status: http.StatusAccepted, Body: Restored{Revision: RevisionOf(rev),
				Deployment: &deployment}}, nil
		}
		rev, err := s.Restore(ctx, in.ProjectID, in.StackID, in.Number, body.Description)
		if err != nil {
			return nil, err
		}
		return &restoreOutput{Status: http.StatusCreated, Body: Restored{Revision: RevisionOf(rev)}}, nil
	})
	registerGit(a, s)
}

// registerGit registers on a the detach and the attach of a stack that
// came from git (GIT-03), which s serves.
func registerGit(a *api.API, s *stacks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "detach-stack",
			Method:      http.MethodPost,
			Path:        DetachPath,
			Summary:     "Detach a stack from git",
			Description: "Detaches a stack that came from git (GIT-03) from its binding: it's a normal stack again, " +
				"which the API may change and delete, and the binding's syncs skip its file until it's attached " +
				"again, and never deploy it. One that's detached already stays so. A stack that didn't come from " +
				"git, or whose binding was deleted, is a 409 stack_not_from_git.",
			Tags:   []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  string(rbac.StacksUpdate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *stackInput) (*updatedStackOutput, error) {
		st, err := s.Detach(ctx, in.ProjectID, in.StackID)
		if err != nil {
			return nil, err
		}
		return &updatedStackOutput{Body: StackOf(st)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "attach-stack",
			Method:      http.MethodPost,
			Path:        AttachPath,
			Summary:     "Attach a stack to git again",
			Description: "Attaches a stack that was detached from git to its binding again: git manages it from now " +
				"on, and the binding's next sync, which this asks for, writes its file as a new revision when the " +
				"file differs from the latest one, which the binding's auto-deploy deploys, and marks it missing from " +
				"git when the file is gone. One that git manages already stays so. A stack that didn't come from " +
				"git, or whose binding was deleted, is a 409 stack_not_from_git.",
			Tags:   []string{"Stacks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  string(rbac.StacksUpdate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *stackInput) (*updatedStackOutput, error) {
		st, err := s.Attach(ctx, in.ProjectID, in.StackID)
		if err != nil {
			return nil, err
		}
		return &updatedStackOutput{Body: StackOf(st)}, nil
	})
}
