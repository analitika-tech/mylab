package webhooksapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/webhooks"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The paths of a Kubernetes workload's refresh and webhook (K8S-09).
const (
	WorkloadPath        = api.ProjectPath + "/cluster/namespaces/{namespace}/workloads/{kind}/{name}"
	WorkloadWebhookPath = WorkloadPath + "/webhook"
	WorkloadTokenPath   = WorkloadWebhookPath + "/token"
	WorkloadTriggerPath = WorkloadWebhookPath + "/{token}"
	WorkloadRefreshPath = WorkloadPath + "/refresh"
)

type workloadInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The workload's namespace."`
	Kind      string `path:"kind" enum:"deployment,statefulset,daemonset" doc:"The workload's kind, in lower case."`
	Name      string `path:"name" doc:"The workload's name."`
}

func (in workloadInput) target() webhooks.Target {
	return webhooks.Target{Namespace: in.Namespace, Kind: in.Kind, Name: in.Name}
}

type workloadTriggerInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	Namespace   string `path:"namespace" doc:"The workload's namespace."`
	Kind        string `path:"kind" enum:"deployment,statefulset,daemonset" doc:"The workload's kind, in lower case."`
	Name        string `path:"name" doc:"The workload's name."`
	Token       string `path:"token" doc:"The webhook's mlh_ token: the credential, which no header replaces."`
	GitHubEvent string `header:"X-GitHub-Event" doc:"GitHub's event, which says what its body is."`
	ContentType string `header:"Content-Type" doc:"The body's type: GitHub's form-encoded deliveries hold their JSON in payload."`
	Payload     rawBody
}

type workloadRefreshInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Namespace string `path:"namespace" doc:"The workload's namespace."`
	Kind      string `path:"kind" enum:"deployment,statefulset,daemonset" doc:"The workload's kind, in lower case."`
	Name      string `path:"name" doc:"The workload's name."`
	Body      *struct {
		Trigger string `json:"trigger,omitempty" enum:"api,cli" doc:"What started it: api, the default, or cli, from the CLI."`
	} `required:"false"`
}

// workloadDoc says what a workload's refresh does, which its webhook and
// its refresh share.
const workloadDoc = "A workload is a Deployment, StatefulSet or DaemonSet of a Kubernetes project that one of its " +
	"resources deployed, by its label mylab.resource_id: another, such as CoreDNS in kube-system, is a 422 " +
	"workload_not_managed, and one that the cluster hasn't a 404 workload_not_found. A refresh is a deployment of " +
	"the resource, with the action refresh and the workload: a worker with Kubernetes credentials resolves each " +
	"container's image that has a tag, init containers' too, to the digest that the tag names now, through the " +
	"image's registry, with the project's credentials for it, pins the changed ones as image:tag@digest by " +
	"server-side apply as the field manager mylab-refresh, and waits for the rollout, as a deploy does, within " +
	"the deployment's timeout. Images that run their tags' digests already leave the workload unchanged, and " +
	"nothing rolls out. The resource's next deploy applies its revision again, with the tags as its file has " +
	"them. While another deployment of the resource is active, the answer is queued, and the refresh runs once it " +
	"ends. Without a worker that serves k8s.refresh_workload, it's a 503 cluster_unavailable."

// RegisterWorkloadWebhooks registers a Kubernetes workload's refresh and
// webhook (K8S-09), each x-cluster-type: kubernetes.
func RegisterWorkloadWebhooks(a *api.API, s *webhooks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-workload-webhook", Method: http.MethodGet, Path: WorkloadWebhookPath,
			Summary: "Get a workload's webhook",
			Description: "Returns the workload's webhook, as a service's: who created it and when, when a trigger " +
				"last used it, and how that went; or null without one, whether or not the cluster has the workload; " +
				"and the notes that reference it. Never its token or its URL.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *workloadInput) (*webhookOutput, error) {
		t, err := s.Get(ctx, in.ProjectID, in.target())
		if err != nil {
			return nil, err
		}
		return webhookOf(ctx, a, in.ProjectID, t)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-workload-webhook", Method: http.MethodPost, Path: WorkloadTokenPath,
			Summary: "Create or rotate a workload's webhook",
			Description: "Creates the workload's webhook, or rotates it, as a service's: 201 with its URL, which holds " +
				"its token, shown this once, and the previous URL stops working at once. It needs webhooks.manage " +
				"and deployments.create. The workload must be in the cluster now, and a resource's: else a 404 " +
				"workload_not_found, or a 422 workload_not_managed. The URL names the workload by its namespace, " +
				"kind and name. Records webhook_token.created or webhook_token.rotated, with the workload, never " +
				"the token.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity,
				http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusCreated,
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *workloadInput) (*createdOutput, error) {
		c, err := s.Create(ctx, in.ProjectID, in.target())
		if err != nil {
			return nil, err
		}
		defer c.URL.Wipe()
		return &createdOutput{Body: CreatedWebhook{Webhook: WebhookOf(c.Token), URL: string(c.URL.Reveal()),
			Rotated: c.Rotated}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-workload-webhook", Method: http.MethodDelete, Path: WorkloadTokenPath,
			Summary: "Revoke a workload's webhook",
			Description: "Revokes the workload's webhook: its URL stops working at once. A workload without one is a " +
				"404 webhook_not_found. Records webhook_token.revoked.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound}, DefaultStatus: http.StatusNoContent,
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *workloadInput) (*struct{}, error) {
		return nil, s.Revoke(ctx, in.ProjectID, in.target())
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "trigger-workload-webhook", Method: http.MethodPost, Path: WorkloadTriggerPath,
			Summary: "Trigger a workload's webhook",
			Description: "Refreshes the workload, as a registry's or a CI job's webhook does, with the token in the URL " +
				"as the only credential, and a service's webhook's limits, body and outcomes: a token that isn't " +
				"one of this workload's in this project is the same 404 webhook_not_found; 30 triggers a minute " +
				"per token, and 120 per client IP address; a registry's push of another image than one of the " +
				"workload's is ignored, with both in reason, and so is a workload whose images are pinned by " +
				"digest alone (pinned), and one that has gone, or that no resource deploys any more " +
				"(workload_not_found). " + workloadDoc,
			Tags:          []string{tag},
			Errors:        []int{http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
			MaxBodyBytes:  MaxTriggerBytes,
			RequestBody: &huma.RequestBody{
				Description: "Anything, up to 1 MiB, an empty body too: a registry's push event, such as Harbor's, " +
					"Docker Hub's or GitHub's, or any other.",
				Content: map[string]*huma.MediaType{"application/json": {}, "application/x-www-form-urlencoded": {}},
			},
		},
		Permission:  api.Public,
		ClusterType: api.ClusterKubernetes,
		RateLimits:  []api.RateLimit{{Limit: TriggerIPLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *workloadTriggerInput) (*triggerOutput, error) {
		tok := secret.FromString(in.Token)
		in.Token = ""
		body, err := in.Payload.read()
		if err != nil {
			tok.Wipe()
			return nil, err
		}
		res, err := s.Trigger(ctx, in.ProjectID, webhooks.Target{Namespace: in.Namespace, Kind: in.Kind, Name: in.Name}, webhooks.Trigger{
			Token: tok, GitHubEvent: in.GitHubEvent, ContentType: in.ContentType, Body: body,
		})
		if err != nil {
			return nil, err
		}
		out := &triggerOutput{Status: http.StatusAccepted, Body: TriggerResult{Outcome: res.Outcome}}
		if res.Reason != "" {
			out.Body.Reason = &res.Reason
		}
		if res.DeploymentID != "" {
			out.Body.DeploymentID = &res.DeploymentID
		}
		return out, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "refresh-workload", Method: http.MethodPost, Path: WorkloadRefreshPath,
			Summary: "Refresh a workload",
			Description: "Pins the workload's images to the digests that their tags name now, as its webhook does, " +
				"with the caller's own credential, a session or a PAT, and without a body to filter: Pull latest " +
				"image. It answers 202 started, with the deployment, queued, or queued, when another deployment of " +
				"the resource is active, which it waits for. " + workloadDoc,
			Tags: []string{tag},
			Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusServiceUnavailable,
				http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterKubernetes,
		Idempotent:  true,
	}, func(ctx context.Context, in *workloadRefreshInput) (*refreshOutput, error) {
		trigger := deployments.TriggerAPI
		if in.Body != nil && in.Body.Trigger == deployments.TriggerCLI {
			trigger = deployments.TriggerCLI
		}
		r, err := s.Refresh(ctx, in.ProjectID, webhooks.Target{Namespace: in.Namespace, Kind: in.Kind, Name: in.Name}, trigger)
		if err != nil {
			return nil, err
		}
		out := &refreshOutput{Status: http.StatusAccepted, Body: RefreshResult{Outcome: r.Outcome}}
		if r.Deployment.ID != "" {
			out.Body.DeploymentID = new(r.Deployment.ID)
		}
		return out, nil
	})
}
