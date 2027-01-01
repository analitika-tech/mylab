// Package deploymentsapi is the HTTP API of the deployments of stacks
// (DEP-05): starting one, listing a stack's, reading one, streaming its
// output, and cancelling it.
package deploymentsapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/streams"
)

// The paths of the deployments.
const (
	StackDeploymentsPath = api.ProjectPath + "/stacks/{stack_id}/deployments"
	UndeployPath         = api.ProjectPath + "/stacks/{stack_id}/undeploy"
	DeploymentPath       = api.ProjectPath + "/deployments/{deployment_id}"
	OutputPath           = DeploymentPath + "/output"
	CancelPath           = DeploymentPath + "/cancel"
)

// DeploymentVariable is a variable that a deployment used: never its value.
type DeploymentVariable struct {
	Name    string `json:"name" doc:"The variable's name."`
	Version int64  `json:"version" doc:"The version of its value that the deployment used."`
	Secret  bool   `json:"secret" doc:"Whether it's secret."`
	Scope   string `json:"scope" enum:"project,platform" doc:"Whose variable it was: the project's own, or the platform's, which the project had none of its own in place of."`
}

// Deployment is a deployment of a stack, or of a resource (K8S-06).
type Deployment struct {
	ID              string               `json:"id" doc:"The deployment's ID."`
	StackID         *string              `json:"stack_id" doc:"The stack's ID, for a Swarm project's deployment; null for a resource's."`
	ResourceID      *string              `json:"resource_id" doc:"The resource's ID, for a Kubernetes project's deployment; null for a stack's."`
	Action          string               `json:"action" enum:"deploy,remove,refresh,restart" doc:"deploy applies a revision; remove takes the stack, or the resource's objects, out of the cluster (DEP-06, K8S-06); refresh updates one of a stack's services, service_name, to the image that its tag names now (DEP-07), or pins one of a resource's workloads, workload, to the digests that its images' tags name now (K8S-09); restart starts one of a stack's services' tasks again, or one of a resource's workloads' pods, and changes nothing else (DEP-12)."`
	ServiceName     *string              `json:"service_name" doc:"The service that a stack's refresh updates, or its restart restarts, such as hello_web; null otherwise."`
	Workload        *DeploymentWorkload  `json:"workload" doc:"The workload that a resource's refresh pins (K8S-09), or its restart restarts (DEP-12); null otherwise."`
	RevisionNumber  *int64               `json:"revision_number" doc:"The revision that a deploy applies; null for a remove."`
	Status          string               `json:"status" enum:"queued,running,succeeded,failed,cancelled" doc:"queued until a worker has it, a manager's for a stack, then running, then succeeded, failed or cancelled. A failed deployment says why in its output's last line."`
	Trigger         string               `json:"trigger" enum:"api,cli,gitops,webhook" doc:"What started it: api, cli for the CLI, which its request says, or, for a refresh, webhook, a service's or a workload's webhook URL (DEP-07, K8S-09), or gitops, the auto-deploy of the project's git binding, of a revision that its sync wrote (GIT-03)."`
	WorkerID        *string              `json:"worker_id" doc:"The worker that ran it, once it's running; null before, and once the worker is deleted."`
	VariablesUsed   []DeploymentVariable `json:"variables_used" doc:"The variables that it used, the project's and the platform's, with their versions: never their values."`
	TimeoutSeconds  int64                `json:"timeout_seconds" doc:"How long it may run."`
	OutputBytes     int64                `json:"output_bytes" doc:"The size of its stored output."`
	OutputTruncated bool                 `json:"output_truncated" doc:"Whether its output reached the 32 MiB that the master stores."`
	CreatedAt       time.Time            `json:"created_at" doc:"When it was created."`
	CreatedBy       *string              `json:"created_by" doc:"The user who started it: for a gitops deploy, the git binding's user, on whose behalf the master started it; null for a webhook's refresh, which the master started."`
	StartedAt       *time.Time           `json:"started_at" doc:"When it reached a worker; null before."`
	FinishedAt      *time.Time           `json:"finished_at" doc:"When it finished; null while it's queued or running."`
	CancelledBy     *string              `json:"cancelled_by" doc:"The user who cancelled it, if anyone did."`
}

// DeploymentWorkload is the workload of a resource's refresh (K8S-09), or
// of its restart (DEP-12).
type DeploymentWorkload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind" enum:"deployment,statefulset,daemonset"`
	Name      string `json:"name"`
}

// DeploymentOf returns the API's form of a deployment.
func DeploymentOf(d deployments.Deployment) Deployment {
	used := make([]DeploymentVariable, len(d.VariablesUsed))
	for i, u := range d.VariablesUsed {
		used[i] = DeploymentVariable{Name: u.Name, Version: u.Version, Secret: u.Secret, Scope: string(u.Scope)}
	}
	out := Deployment{
		ID: d.ID, StackID: nonZero(d.StackID), ResourceID: nonZero(d.ResourceID), Action: d.Action, Status: d.Status, Trigger: d.Trigger, VariablesUsed: used,
		TimeoutSeconds: int64(d.Timeout / time.Second), OutputBytes: d.OutputBytes, OutputTruncated: d.OutputTruncated,
		CreatedAt: d.CreatedAt.UTC(), CreatedBy: nonZero(d.CreatedBy), StartedAt: timeOrNil(d.StartedAt),
		ServiceName: nonZero(d.ServiceName),
		FinishedAt:  timeOrNil(d.FinishedAt), WorkerID: nonZero(d.WorkerID), CancelledBy: nonZero(d.CancelledBy),
	}
	if d.RevisionNumber > 0 {
		out.RevisionNumber = new(d.RevisionNumber)
	}
	if d.WorkloadName != "" {
		out.Workload = &DeploymentWorkload{Namespace: d.WorkloadNamespace, Kind: d.WorkloadKind, Name: d.WorkloadName}
	}
	return out
}

func nonZero[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC())
}

// DeploymentUpdated is the event of a deployment that changed: it was
// created, it started, someone cancelled it, or it finished. Its data is
// the deployment.
var DeploymentUpdated = events.NewType[Deployment]("deployment.updated", rbac.DeploymentsRead)

// Publisher publishes the changes of deployments as DeploymentUpdated
// events, for the service (deployments.Publisher).
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the deployment, once the transaction that ctx is in
// commits.
func (p *Publisher) Updated(ctx context.Context, d deployments.Deployment) error {
	return DeploymentUpdated.Publish(ctx, p.broker, d.ProjectID, DeploymentOf(d))
}

// FailuresDoc lists the codes of a failed deployment's last line.
var FailuresDoc = "A failed deployment's output ends with the line " + deployments.FailedPrefix +
	"<code>: <message>, whose code is one of: " + strings.Join(deployments.FailureCodes, ", ") + ". deploy_failed is " +
	"docker stack deploy's exit with another status than 0, which the message gives; worker_disconnected leaves " +
	"the outcome unknown: check the stack's services before deploying again; rollout_failed is a service whose " +
	"tasks keep failing: 3 of one replica, or of a global service's node, failed in a row since the deploy began, " +
	"and the message names the service and the last task's error (DEP-10), a rejected task counting only once the " +
	"rejections have lasted 30 s (#188); timeout, rollout_failed, a cancel and " +
	"master_restarted stop docker stack deploy, which may leave the stack partly updated."

// NewDeploymentRequest is the body of POST …/stacks/{stack_id}/deployments.
type NewDeploymentRequest struct {
	ExpectedRevision *int64 `json:"expected_revision,omitempty" required:"false" minimum:"1" doc:"The number of the revision that the caller expects to deploy: when it isn't the stack's latest, which a deployment always applies, the answer is a 409 stale_revision."`
	TimeoutSeconds   int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"How long the deploy may run, from 60 to 3600 seconds; MYLAB_DEPLOY_DEFAULT_TIMEOUT, 300 unless it says otherwise, when it's left out."`
	Trigger          string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"What starts it: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type startInput struct {
	ProjectID string                `path:"project_id" doc:"The project's ID."`
	StackID   string                `path:"stack_id" doc:"The stack's ID."`
	Body      *NewDeploymentRequest `required:"false"`
}

type deploymentOutput struct {
	Body Deployment
}

// DeploymentWithNotes is a deployment as its get shows it: with the notes that reference it (NOTE-03).
type DeploymentWithNotes struct {
	Deployment
	api.Notes
}

type deploymentWithNotesOutput struct {
	Body DeploymentWithNotes
}

// UndeployRequest is the body of POST …/stacks/{stack_id}/undeploy.
type UndeployRequest struct {
	Confirm        string `json:"confirm" doc:"The stack's name, which confirms its removal from the cluster."`
	Forget         bool   `json:"forget,omitempty" required:"false" doc:"Record a removal without contacting any worker, for a stack whose cluster is gone for good: nothing is removed from the cluster."`
	TimeoutSeconds int64  `json:"timeout_seconds,omitempty" required:"false" minimum:"60" maximum:"3600" doc:"How long the removal may take, from 60 to 3600 seconds; 300 when it's left out."`
	Trigger        string `json:"trigger,omitempty" required:"false" enum:"api,cli" doc:"What starts it: api, the default, or cli, from the CLI. It only informs: nothing checks it."`
}

type undeployInput struct {
	ProjectID string          `path:"project_id" doc:"The project's ID."`
	StackID   string          `path:"stack_id" doc:"The stack's ID."`
	Body      UndeployRequest `required:"true"`
}

type listInput struct {
	api.ListParams
	ProjectID string `path:"project_id" doc:"The project's ID."`
	StackID   string `path:"stack_id" doc:"The stack's ID."`
	Status    string `query:"status" enum:"queued,running,succeeded,failed,cancelled" doc:"Only the deployments with the status."`
	Action    string `query:"action" enum:"deploy,remove,refresh,restart" doc:"Only the deployments with the action."`
}

type listOutput struct {
	Body api.Page[Deployment]
}

type deploymentInput struct {
	ProjectID    string `path:"project_id" doc:"The project's ID."`
	DeploymentID string `path:"deployment_id" doc:"The deployment's ID."`
}

type outputInput struct {
	ProjectID    string `path:"project_id" doc:"The project's ID."`
	DeploymentID string `path:"deployment_id" doc:"The deployment's ID."`
	Format       string `query:"format" enum:"text" doc:"text returns the output stored so far as plain text, in place of the stream."`
	Origin       string `header:"Origin" doc:"The origin of the page that opens the stream, which browsers send. A stream opened from a page of another origin than the master's own, or one of MYLAB_ALLOWED_ORIGINS, is a 403 origin_not_allowed. Clients other than browsers leave it out."`
	LastEventID  int64  `header:"Last-Event-ID" minimum:"0" doc:"The ID of the last event that the client got, the number of a chunk, from which the stream resumes, as browsers send it when they reconnect."`
}

// outputData is the data of an output event.
type outputData struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

// endData is the data of the end event.
type endData struct {
	Status string `json:"status"`
}

// outputDoc describes the stream of a deployment's output.
var outputDoc = fmt.Sprintf("Streams the deployment's output as server-sent events: the output stored so far first, "+
	"then the rest as the deploy makes it, until the deployment finishes. It starts with [mylab] lines that name the "+
	"revision, the variables that the deployment uses (their names only), and the server whose worker runs it; "+
	"then comes docker stack deploy's output, stdout and stderr merged, or, for a resource, the worker's lines: each "+
	"object as it's applied, pruned or kept, and each workload's rollout as it goes. The worker masks it with the values that it "+
	"received, and the master again, before it stores it, with the secret variables of the project and the platform, "+
	"and the project's registry passwords and SSH keys, as they were when the deployment started, and the master's tokens. It's cut into chunks of valid "+
	"UTF-8, of up to %d KiB, every second or when a chunk is full, and up to %d MiB of it is stored. Each chunk is one "+
	"event, the same live and when it's replayed.\n\n"+
	"output, whose ID is the chunk's number, from 1, with the data {\"seq\": …, \"text\": …}: a chunk of the "+
	"output. To resume, send the ID of the last one that you got as Last-Event-ID, as browsers do when they "+
	"reconnect: the stream sends the chunks after it, without a gap or a repeat.\n\n"+
	"end, with the data {\"status\": …}: the deployment finished, and its output is complete. The stream ends after "+
	"it. Its ID is the last chunk's.\n\n"+
	"closed, with the data {\"reason\": %q | %q | %q | %q}, and no ID: the stream ends early, because your "+
	"session ended, or you're no longer active (%s), you no longer hold deployments.read in the project (%s), "+
	"the project was deleted (%s), or the master shuts down (%s).\n\n"+
	"%s\n\n"+
	"A stream from a page whose Origin is neither the master's own nor one of MYLAB_ALLOWED_ORIGINS is a 403 "+
	"origin_not_allowed, and one beyond the %d that you may have open at once a 429 stream_limit_reached. With "+
	"?format=text, the answer is the output stored so far, as plain text, in place of the stream: the same text as "+
	"the stream's output events.",
	output.MaxChunkBytes>>10, output.MaxBytes>>20,
	streams.SessionEnded, streams.PermissionRevoked, streams.ProjectDeleted, api.ShuttingDown,
	streams.SessionEnded, streams.PermissionRevoked, streams.ProjectDeleted, api.ShuttingDown,
	FailuresDoc+" "+ResourceFailuresDoc, streams.MaxPerUser)

// StartDoc describes starting a deployment, and its checks.
const StartDoc = "Before the deployment is created, the master checks, in this order: the stack, which must be the " +
	"project's (404 stack_not_found), and whose latest revision must be expected_revision, when it's given (409 " +
	"stale_revision); the plan: the file must pass the validation again, since variables may have become secret " +
	"(422 stack_invalid), the project or the platform must have every variable that it requires (422 " +
	"variables_missing, whose errors list them all), and the request must fit the protocol's largest message (422 deploy_payload_too_large, whose " +
	"errors name the largest configs and secrets); the timeout (422 validation_failed); and a worker of a server " +
	"whose cluster role is manager must be connected, with control available (503 cluster_unavailable: nothing is " +
	"created). Another deployment of the stack, queued or running, is replaced (DEP-10): the master cancels it, as " +
	"deployments.cancel does, waits up to a minute until it has ended, and the new deployment's output " +
	"says which it replaced; the worker starts the new one once it has stopped the old one. A caller without " +
	"deployments.cancel, one that doesn't end in time, or one that a " +
	"racing request created meanwhile is a 409 deployment_in_progress, which names it. The deployment is created " +
	"queued; it's running once a manager's worker has it, which it records. docker stack deploy runs with --prune, " +
	"which removes the services that the file no longer has, and --detach=false: it succeeds once the services have " +
	"converged. Meanwhile, the output says each new task's state as it changes, starting, running, complete, " +
	"failed or rejected with Docker's error, or waiting with one, such as no suitable node, as <service>.<slot>, or " +
	"<service>@<node> for a global service's. Deploying the same revision again " +
	"restarts no task. The registries' credentials of the images go to the Swarm with --with-registry-auth, which " +
	"keeps them with each service, where anyone who can read a service's spec on a manager can read them."

// RegisterDeployments registers on a the operations of the deployments,
// which s serves, and whose output streams guards guard. They're nil when
// a serves no requests, as for the OpenAPI document.
func RegisterDeployments(a *api.API, s *deployments.Service, guards *streams.Service) {
	registerPreview(a, s)
	registerResources(a, s)
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-stack-deployments",
			Method:      http.MethodGet,
			Path:        StackDeploymentsPath,
			Summary:     "List a stack's deployments",
			Description: "Lists the stack's deployments, newest first.",
			Tags:        []string{"Deployments"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission:  string(rbac.DeploymentsRead),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, in.StackID, deployments.Filter{Status: in.Status, Action: in.Action},
			before, in.Limit+1)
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
			OperationID: "deploy-stack",
			Method:      http.MethodPost,
			Path:        StackDeploymentsPath,
			Summary:     "Deploy a stack",
			Description: "Starts a deploy of the stack's latest revision, which runs in the background on a manager of " +
				"the project's cluster, and answers 202 with the deployment, queued: follow it with GET …/output, or " +
				"the deployment.updated events. A deployment always applies the latest revision: to deploy an older " +
				"one, restore it with deploy: true. " + StartDoc,
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *startInput) (*deploymentOutput, error) {
		var nd deployments.NewDeployment
		if in.Body != nil {
			nd.ExpectedRevision = in.Body.ExpectedRevision
			nd.Timeout = time.Duration(in.Body.TimeoutSeconds) * time.Second
			nd.Trigger = in.Body.Trigger
		}
		d, err := s.Create(ctx, in.ProjectID, in.StackID, nd)
		if err != nil {
			return nil, err
		}
		return &deploymentOutput{Body: DeploymentOf(d)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "undeploy-stack",
			Method:      http.MethodPost,
			Path:        UndeployPath,
			Summary:     "Remove a stack from the cluster",
			Description: "Removes the stack from the project's cluster, and answers 202 with the removal, a deployment " +
				"with the action remove and no revision, queued: follow it as a deploy. confirm must be the stack's " +
				"name (422 confirmation_mismatch: nothing is created). Then, as for a deploy: the timeout, 300 " +
				"seconds unless timeout_seconds says otherwise (422 validation_failed); a manager's worker connected " +
				"(503 cluster_unavailable); and no other deployment of the stack queued or running (409 " +
				"deployment_in_progress). The worker removes what has the stack's namespace's label, waiting until " +
				"each is gone: the services, then the networks, retrying every second while they still have " +
				"endpoints, then the configs and secrets, while they're in use; external networks, configs and " +
				"secrets, which have no such label, and volumes, stay. A stack with nothing in the cluster is " +
				"removed at once. At its timeout, the removal fails, and its output lists what's left. A removal " +
				"that succeeds records stack.undeployed, after which the stack may be deleted.\n\n" +
				"forget: true records a removal without contacting any worker, for a stack whose cluster is gone for " +
				"good: it's succeeded at once, its output the line " + deployments.ForgottenLine + ", and the stack " +
				"no longer counts as deployed. Deleting a stack never touches the cluster.",
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.StacksUndeploy),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *undeployInput) (*deploymentOutput, error) {
		d, err := s.Undeploy(ctx, in.ProjectID, in.StackID, deployments.Undeploy{
			Confirm: in.Body.Confirm, Forget: in.Body.Forget, Timeout: time.Duration(in.Body.TimeoutSeconds) * time.Second,
			Trigger: in.Body.Trigger,
		})
		if err != nil {
			return nil, err
		}
		return &deploymentOutput{Body: DeploymentOf(d)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-deployment",
			Method:      http.MethodGet,
			Path:        DeploymentPath,
			Summary:     "Get a deployment",
			Description: "Returns the deployment, with the notes that reference it. Another project's is a 404 " +
				"deployment_not_found, as is one that doesn't exist.",
			Tags:   []string{"Deployments"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.DeploymentsRead),
	}, func(ctx context.Context, in *deploymentInput) (*deploymentWithNotesOutput, error) {
		d, err := s.Get(ctx, in.ProjectID, in.DeploymentID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, deployments.TargetType, d.ID)
		if err != nil {
			return nil, err
		}
		return &deploymentWithNotesOutput{Body: DeploymentWithNotes{Deployment: DeploymentOf(d), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "stream-deployment-output",
			Method:      http.MethodGet,
			Path:        OutputPath,
			Summary:     "Stream a deployment's output",
			Description: outputDoc,
			Tags:        []string{"Deployments"},
			Errors:      []int{http.StatusNotFound, http.StatusTooManyRequests},
		},
		Permission: string(rbac.DeploymentsRead),
		Text:       "the output stored so far, for ?format=text.",
	}, func(ctx context.Context, in *outputInput) (*api.SSEOutput, error) {
		out, err := s.Output(ctx, in.ProjectID, in.DeploymentID)
		if err != nil {
			return nil, err
		}
		if in.Format == "text" {
			return api.ServeText(out.WriteText), nil
		}
		if err := guards.CheckOrigin(in.Origin); err != nil {
			return nil, err
		}
		g, err := guards.Open(ctx, in.ProjectID, rbac.DeploymentsRead)
		if err != nil {
			return nil, err
		}
		return api.ServeSSE(func(ctx context.Context, sse *api.SSE) error {
			defer g.Close()
			g.Watch(ctx, sse.Close)
			last := in.LastEventID
			d, err := out.Follow(ctx, in.LastEventID, func(c output.Chunk) error {
				last = c.Seq
				return sse.Send(strconv.FormatInt(c.Seq, 10), "output", outputData{Seq: c.Seq, Text: c.Text})
			})
			if err != nil {
				return err
			}
			return sse.Send(strconv.FormatInt(last, 10), "end", endData{Status: d.Status})
		}), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "cancel-deployment",
			Method:      http.MethodPost,
			Path:        CancelPath,
			Summary:     "Cancel a deployment",
			Description: "Cancels the deployment, and answers 202 with it, with cancelled_by. A queued deployment is " +
				"cancelled at once. A running one gets cancel: the worker sends docker stack deploy SIGTERM, and " +
				"SIGKILL 10 seconds later, and the deployment is cancelled meanwhile, unless it finished first. An " +
				"interrupted deploy may leave the stack partly updated. A resource's deploy stops applying, or " +
				"waiting for its rollouts, and rolls nothing back. A deployment that finished is a 409 " +
				"deployment_finished.",
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusAccepted,
		},
		Permission: string(rbac.DeploymentsCancel),
	}, func(ctx context.Context, in *deploymentInput) (*deploymentOutput, error) {
		d, err := s.Cancel(ctx, in.ProjectID, in.DeploymentID)
		if err != nil {
			return nil, err
		}
		return &deploymentOutput{Body: DeploymentOf(d)}, nil
	})
}
