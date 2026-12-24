package webhooksapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
)

// The paths of a service's and a workload's restart (DEP-12).
const (
	RestartPath         = ServicePath + "/restart"
	WorkloadRestartPath = WorkloadPath + "/restart"
)

// RestartResult is how a restart went.
type RestartResult struct {
	Outcome      string  `json:"outcome" enum:"started,queued" doc:"started: the restart's deployment was created, queued, and runs; queued: it waits for the active deployment of the stack, or of the resource, and runs once it ends."`
	DeploymentID *string `json:"deployment_id" doc:"The restart's deployment, for started; null for queued."`
}

type restartOutput struct {
	Status int
	Body   RestartResult
}

// restartTrigger is the trigger of a restart's body: api, the default, or
// cli.
func restartTrigger(trigger string) string {
	if trigger == deployments.TriggerCLI {
		return deployments.TriggerCLI
	}
	return deployments.TriggerAPI
}

// restartOf returns the answer of a restart.
func restartOf(r deployments.RefreshResult) *restartOutput {
	out := &restartOutput{Status: http.StatusAccepted, Body: RestartResult{Outcome: r.Outcome}}
	if r.Deployment.ID != "" {
		out.Body.DeploymentID = new(r.Deployment.ID)
	}
	return out
}

// restartDoc says what a restart is, which both kinds share.
const restartDoc = " A restart is a deployment of its own kind, with the action restart, beside deploy, refresh and " +
	"remove: in the deployments' list and the audit log, with the trigger api, or cli from the CLI, and the caller as " +
	"its actor, followed to its end, within the default deployment timeout. It changes nothing else, so the next " +
	"deploy's preview shows no change, and the next deploy doesn't undo it. While another deployment is active, the " +
	"answer is queued, and the restart runs once it ends; another restart of the same target that comes meanwhile " +
	"joins it. Something that runs nothing to restart, scaled to 0 replicas, is a 409 nothing_to_restart, before any " +
	"deployment is created. No webhook restarts."

type restartInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServiceName string `path:"service_name" doc:"The service's name, such as hello_web."`
	Body        *struct {
		Trigger string `json:"trigger,omitempty" enum:"api,cli" doc:"What started it: api, the default, or cli, from the CLI."`
	} `required:"false"`
}

type workloadRestartInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The workload's namespace."`
	Kind      string `path:"kind" enum:"deployment,statefulset,daemonset" doc:"The workload's kind, in lower case."`
	Name      string `path:"name" doc:"The workload's name."`
	Body      *struct {
		Trigger string `json:"trigger,omitempty" enum:"api,cli" doc:"What started it: api, the default, or cli, from the CLI."`
	} `required:"false"`
}

// RegisterRestarts registers the restarts of a Swarm project's services
// and of a Kubernetes project's workloads (DEP-12), which s serves.
func RegisterRestarts(a *api.API, s *webhooks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "restart-service", Method: http.MethodPost, Path: RestartPath,
			Summary: "Restart a service",
			Description: "Starts the service's tasks again, as docker service update --force does: its " +
				"TaskTemplate.ForceUpdate plus one, and nothing else of its spec, so that Swarm replaces its tasks as " +
				"its update_config says, their order, parallelism and delay, a global service's node by node. A slot " +
				"whose new tasks keep failing fails it with rollout_failed, as a deploy (DEP-10). It answers 202 " +
				"started, with the deployment, queued, or queued. The service must be in the cluster now, and of a " +
				"stack of the project: else a 404 service_not_found; a service with 0 replicas, or a job, is a 409 " +
				"nothing_to_restart. Without a manager's worker that serves swarm.restart_service, it's a 503 " +
				"cluster_unavailable." + restartDoc,
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *restartInput) (*restartOutput, error) {
		trigger := ""
		if in.Body != nil {
			trigger = in.Body.Trigger
		}
		r, err := s.Restart(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName}, restartTrigger(trigger))
		if err != nil {
			return nil, err
		}
		return restartOf(r), nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "restart-workload", Method: http.MethodPost, Path: WorkloadRestartPath,
			Summary: "Restart a workload",
			Description: "Starts the workload's pods again, as kubectl rollout restart does: its pod template's " +
				"annotation kubectl.kubernetes.io/restartedAt set to the time, by server-side apply as the field " +
				"manager mylab-restart, which a deploy never sets, and then its rollout, as a deploy's, with its " +
				"rule of failing pods (rollout_failed). It answers 202 started, with the deployment, queued, or " +
				"queued. A workload is a Deployment, StatefulSet or DaemonSet that one of the project's resources " +
				"deployed, by its label mylab.resource_id: another is a 422 workload_not_managed, and one that the " +
				"cluster hasn't a 404 workload_not_found; a Deployment or StatefulSet with 0 replicas is a 409 " +
				"nothing_to_restart. Without a worker that serves k8s.restart_workload, it's a 503 " +
				"cluster_unavailable." + restartDoc,
			Tags: []string{"Deployments"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterKubernetes,
		Idempotent:  true,
	}, func(ctx context.Context, in *workloadRestartInput) (*restartOutput, error) {
		trigger := ""
		if in.Body != nil {
			trigger = in.Body.Trigger
		}
		r, err := s.Restart(ctx, in.ProjectID, webhooks.Target{Namespace: in.Namespace, Kind: in.Kind, Name: in.Name},
			restartTrigger(trigger))
		if err != nil {
			return nil, err
		}
		return restartOf(r), nil
	})
}
