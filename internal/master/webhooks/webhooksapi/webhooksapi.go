// Package webhooksapi is the HTTP API of the services' webhooks (DEP-07).
package webhooksapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The paths of the webhooks.
const (
	ServicePath = api.ProjectPath + "/services/{service_name}"
	WebhookPath = ServicePath + "/webhook"
	TokenPath   = WebhookPath + "/token"
	TriggerPath = WebhookPath + "/{token}"
	RefreshPath = ServicePath + "/refresh"
	ListPath    = api.ProjectPath + "/webhooks"
)

// MaxTriggerBytes bounds a trigger's body: a larger one is a 413.
const MaxTriggerBytes = 1 << 20

// TriggerIPLimit is how often each client IP address may call a trigger,
// whatever its token: failed lookups count toward it.
var TriggerIPLimit = ratelimit.Limit{Count: 120, Per: time.Minute}

// LastOutcome is how a webhook's last trigger went.
type LastOutcome struct {
	Outcome string  `json:"outcome" enum:"started,queued,ignored" doc:"started: a refresh was created; queued: it waits for the stack's active deployment; ignored: the trigger refreshed nothing, as reason says."`
	Reason  *string `json:"reason" doc:"Why it was ignored, such as pinned, service_not_found, personal_access_token_revoked or personal_access_token_expired, for a webhook created or last rotated with a token that's ended since, or the image that a registry pushed; null otherwise."`
}

// Webhook is a service's webhook: never its token or its URL, which only
// its creation shows.
type Webhook struct {
	ID          string       `json:"id" doc:"The token's ID: a rotation gives a new one, which the notes that reference the webhook follow."`
	ServiceName *string      `json:"service_name" doc:"A service's webhook's service, by its name, such as hello_web; null for a workload's."`
	Workload    *Workload    `json:"workload" doc:"A Kubernetes workload's webhook's workload (K8S-09); null for a service's."`
	CreatedBy   string       `json:"created_by" doc:"The user who created it, or rotated it last. The webhook belongs to the service, and keeps working when they leave."`
	CreatedAt   time.Time    `json:"created_at" doc:"When it was created, or rotated."`
	LastUsedAt  *time.Time   `json:"last_used_at" doc:"When a trigger last used it; null before."`
	LastOutcome *LastOutcome `json:"last_outcome" doc:"How its last trigger went; null before one."`
}

// WebhookOf returns the API's form of a webhook.
func WebhookOf(t webhooks.Token) Webhook {
	out := Webhook{ID: t.ID, CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt.UTC()}
	if t.Target.Workload() {
		out.Workload = &Workload{Namespace: t.Target.Namespace, Kind: t.Target.Kind, Name: t.Target.Name}
	} else {
		out.ServiceName = new(t.Target.Service)
	}
	if !t.LastUsedAt.IsZero() {
		out.LastUsedAt = new(t.LastUsedAt.UTC())
	}
	if lo := t.LastOutcome; lo != nil {
		out.LastOutcome = &LastOutcome{Outcome: lo.Outcome}
		if lo.Reason != "" {
			out.LastOutcome.Reason = &lo.Reason
		}
	}
	return out
}

// Workload is a Kubernetes workload, which a webhook refreshes (K8S-09).
type Workload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind" enum:"deployment,statefulset,daemonset"`
	Name      string `json:"name"`
}

// ServiceWebhook is a service's webhook, or a workload's, or none, with the
// notes that reference it (NOTE-03).
type ServiceWebhook struct {
	Token *Webhook `json:"token" doc:"The service's webhook, or null without one."`
	api.Notes
}

// webhookOf returns the target's webhook, t, or none for nil, with the
// notes that reference it, as a get shows it.
func webhookOf(ctx context.Context, a *api.API, projectID string, t *webhooks.Token) (*webhookOutput, error) {
	out := &webhookOutput{Body: ServiceWebhook{Notes: api.Notes{Notes: []api.LinkedNote{}}}}
	if t == nil {
		return out, nil
	}
	out.Body.Token = new(WebhookOf(*t))
	linked, err := a.LinkedNotes(ctx, projectID, webhooks.TargetType, t.ID)
	if err != nil {
		return nil, err
	}
	out.Body.Notes = linked
	return out, nil
}

// CreatedWebhook is a new webhook, with its URL, which holds its token.
type CreatedWebhook struct {
	Webhook
	URL     string `json:"url" doc:"The webhook's URL, which holds its mlh_ token: the master keeps only the token's hash, so it's shown this once. Keep it secret: anyone who has it can refresh the service. A POST to it refreshes the service." example:"https://mylab.example.com/api/v1/projects/01a2.../services/hello_web/webhook/mlh_aaaa..."`
	Rotated bool   `json:"rotated" doc:"Whether it replaced the service's previous webhook, whose URL stopped working at once."`
}

// ListedWebhook is a webhook of the project's list.
type ListedWebhook struct {
	Webhook
	ServiceID *string `json:"service_id" doc:"The ID of the service of the name, while the cluster has one; else null."`
	InCluster *bool   `json:"in_cluster" doc:"Whether the cluster has a service of the name now: a webhook whose service has gone stays listed, false, until it's revoked. Null when the cluster couldn't be asked."`
}

// WebhookList is the project's webhooks, in one page.
type WebhookList struct {
	Items      []ListedWebhook `json:"items" nullable:"false"`
	NextCursor *string         `json:"next_cursor" doc:"Always null: the list is one page."`
}

// TriggerResult is how a trigger, or a refresh, went.
type TriggerResult struct {
	Outcome      string  `json:"outcome" enum:"started,queued,ignored" doc:"started: the refresh's deployment was created, queued, and runs; queued: it waits for the stack's active deployment, and runs once it ends, and the triggers that come for the service meanwhile join it; ignored: nothing is refreshed, as reason says."`
	Reason       *string `json:"reason,omitempty" doc:"Why the trigger was ignored: pinned, for a service whose image is pinned by digest; service_not_found, for a service that has gone; personal_access_token_revoked or personal_access_token_expired, for a webhook created or last rotated with a personal access token that's revoked or expired since, which a rotation with a session takes over; or which image a registry's push named, and the service's."`
	DeploymentID *string `json:"deployment_id" doc:"The refresh's deployment, for started; null otherwise."`
}

// RefreshResult is how a refresh went.
type RefreshResult struct {
	Outcome      string  `json:"outcome" enum:"started,queued" doc:"started: the refresh's deployment was created, queued, and runs; queued: it waits for the stack's active deployment, and runs once it ends."`
	DeploymentID *string `json:"deployment_id" doc:"The refresh's deployment, for started; null for queued."`
}

type serviceInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServiceName string `path:"service_name" doc:"The service's name, such as hello_web: never its ID, which Swarm changes when its stack is deployed again."`
}

type listInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
}

type triggerInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServiceName string `path:"service_name" doc:"The service's name, such as hello_web."`
	Token       string `path:"token" doc:"The webhook's mlh_ token: the credential, which no header replaces."`
	GitHubEvent string `header:"X-GitHub-Event" doc:"GitHub's event, which says what its body is."`
	ContentType string `header:"Content-Type" doc:"The body's type: GitHub's form-encoded deliveries hold their JSON in payload."`
	Payload     rawBody
}

// rawBody is a trigger's body, which its resolver reads, up to
// MaxTriggerBytes. huma's RawBody would be required, and a webhook's body
// may be empty, so the operation documents its body itself.
type rawBody struct {
	body []byte
	err  error
}

// Resolve reads the request's body, as huma reads a declared one: a
// larger one than MaxTriggerBytes is a 413.
func (b *rawBody) Resolve(ctx huma.Context) []error {
	r := ctx.BodyReader()
	if r == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r, MaxTriggerBytes+1))
	switch {
	case err != nil:
		b.err = huma.Error400BadRequest("the body can't be read: " + err.Error())
	case len(body) > MaxTriggerBytes:
		b.err = huma.Error413RequestEntityTooLarge(fmt.Sprintf("the body is larger than %d bytes", MaxTriggerBytes))
	default:
		b.body = body
	}
	return nil
}

// read returns the body, or why it couldn't be read.
func (b rawBody) read() ([]byte, error) {
	return b.body, b.err
}

type refreshInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ServiceName string `path:"service_name" doc:"The service's name, such as hello_web."`
	Body        *struct {
		Trigger string `json:"trigger,omitempty" enum:"api,cli" doc:"What started it: api, the default, or cli, from the CLI."`
	} `required:"false"`
}

type (
	webhookOutput struct{ Body ServiceWebhook }
	createdOutput struct{ Body CreatedWebhook }
	listOutput    struct{ Body WebhookList }
	triggerOutput struct {
		Status int
		Body   TriggerResult
	}
	refreshOutput struct {
		Status int
		Body   RefreshResult
	}
)

const tag = "Webhooks"

// RegisterWebhooks registers on a the operations of the webhooks, which s
// serves.
func RegisterWebhooks(a *api.API, s *webhooks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-service-webhook", Method: http.MethodGet, Path: WebhookPath,
			Summary: "Get a service's webhook",
			Description: "Returns the service's webhook: who created it and when, when a trigger last used it, and how " +
				"that went; or null without one, whether or not the cluster has the service; and the notes that " +
				"reference it. Never its token or its URL, which only its creation shows.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *serviceInput) (*webhookOutput, error) {
		t, err := s.Get(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName})
		if err != nil {
			return nil, err
		}
		return webhookOf(ctx, a, in.ProjectID, t)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-service-webhook", Method: http.MethodPost, Path: TokenPath,
			Summary: "Create or rotate a service's webhook",
			Description: "Creates the service's webhook, and answers 201 with its URL, which holds its token, shown " +
				"this once: the master keeps only the token's hash. A service has one webhook at most: when it has " +
				"one, this rotates it, and the previous URL stops working at once. It needs webhooks.manage, and " +
				"deployments.create too, so that no one hands out a trigger they couldn't use themselves. The " +
				"service must be in the cluster now, and of a stack of the project, by its " +
				"com.docker.stack.namespace label: else a 404 service_not_found. The URL starts with " +
				"MYLAB_PUBLIC_URL, and names the service by its name, which outlives a new deploy of its stack. " +
				"Records webhook_token.created or webhook_token.rotated, with the service, never the token.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusCreated,
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *serviceInput) (*createdOutput, error) {
		c, err := s.Create(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName})
		if err != nil {
			return nil, err
		}
		defer c.URL.Wipe()
		return &createdOutput{Body: CreatedWebhook{Webhook: WebhookOf(c.Token), URL: string(c.URL.Reveal()),
			Rotated: c.Rotated}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "revoke-service-webhook", Method: http.MethodDelete, Path: TokenPath,
			Summary: "Revoke a service's webhook",
			Description: "Revokes the service's webhook: its URL stops working at once. A service without one is a " +
				"404 webhook_not_found. Records webhook_token.revoked.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound}, DefaultStatus: http.StatusNoContent,
		},
		Permission:  string(rbac.WebhooksManage),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *serviceInput) (*struct{}, error) {
		return nil, s.Revoke(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName})
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-webhooks", Method: http.MethodGet, Path: ListPath,
			Summary: "List the project's webhooks",
			Description: "Lists the project's webhooks in one page, for review: the services', by name, each with " +
				"its service's ID while the cluster has a service of the name, then a Kubernetes project's " +
				"workloads', by namespace, kind and name (K8S-09); each with in_cluster, false for a service or " +
				"a workload that has gone, whose webhook stays until it's revoked, and null when the cluster " +
				"can't be asked. Never their tokens or URLs.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.WebhooksManage),
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		l, err := s.List(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		out := &listOutput{Body: WebhookList{Items: make([]ListedWebhook, len(l))}}
		for i, w := range l {
			out.Body.Items[i] = ListedWebhook{Webhook: WebhookOf(w.Token), InCluster: w.InCluster}
			if w.ServiceID != "" {
				out.Body.Items[i].ServiceID = new(w.ServiceID)
			}
		}
		return out, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "trigger-service-webhook", Method: http.MethodPost, Path: TriggerPath,
			Summary: "Trigger a service's webhook",
			Description: "Refreshes the service, as a registry's or a CI job's webhook does: the token in the URL is " +
				"the only credential, and no session, PAT or Authorization header is needed; an mlh_ token sent as " +
				"a bearer token is a 401. A token that isn't one of this service's in this project, unknown, " +
				"revoked, rotated away or another service's, is the same 404 webhook_not_found, which doesn't say " +
				"whether the service exists. A token triggers 30 times a minute at most, and each client IP " +
				"address 120 times, failed lookups included: then a 429.\n\n" +
				"The body, of up to 1 MiB (else a 413), only decides whether to refresh: its digest, if it has " +
				"one, is never used, since Docker resolves the tag itself. Harbor's push (PUSH_ARTIFACT, or the " +
				"CloudEvent harbor.artifact.pushed) refreshes when one of event_data.resources[].resource_url names " +
				"the service's image, and its other events are ignored; Docker Hub's push when " +
				"docker.io/<repo_name>:<tag> is the service's image; GitHub's package or registry_package event " +
				"(X-GitHub-Event), published, of a container's version, when ghcr.io/<owner>/<name>:<tag> is, and " +
				"its ping, and a version without a tag, are ignored; a form-encoded GitHub delivery is read as a " +
				"JSON one. A push of another image is ignored, with both images in reason. Any other body, an empty " +
				"one included, refreshes. The service's image is its com.docker.stack.image label, compared with " +
				"Docker Hub's hosts and library/, the host and repository in lower case, and latest for a missing " +
				"tag; a service whose image is pinned by digest is ignored, pinned, and one that has gone, " +
				"service_not_found.\n\n" +
				"A refresh is a deployment of the stack, with the action refresh, the service's name and the " +
				"trigger webhook, by system: the worker updates the service to the label's image, whose tag the registry " +
				"resolves to its digest now, as docker service update --image does, " +
				"which leaves the service unchanged, restarting nothing, when the tag still names its image. While " +
				"another deployment of the stack is active, the answer is queued, and the refresh runs once it " +
				"ends; the triggers of the service that come meanwhile join it. Without a manager's worker that " +
				"serves swarm.refresh_service, it's a 503 cluster_unavailable. The master's logs never show the " +
				"token: its access log names the route, not the path.",
			Tags:          []string{tag},
			Errors:        []int{http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
			MaxBodyBytes:  MaxTriggerBytes,
			RequestBody: &huma.RequestBody{
				Description: "Anything, up to 1 MiB, an empty body too: a registry's push event, such as Harbor's, " +
					"Docker Hub's or GitHub's, or any other.",
				// Without schemas: huma reads and validates a body whose
				// media type has one, and the resolver reads this one.
				Content: map[string]*huma.MediaType{"application/json": {}, "application/x-www-form-urlencoded": {}},
			},
		},
		Permission:  api.Public,
		ClusterType: api.ClusterSwarm,
		RateLimits:  []api.RateLimit{{Limit: TriggerIPLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *triggerInput) (*triggerOutput, error) {
		tok := secret.FromString(in.Token)
		in.Token = ""
		body, err := in.Payload.read()
		if err != nil {
			tok.Wipe()
			return nil, err
		}
		res, err := s.Trigger(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName}, webhooks.Trigger{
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
			OperationID: "refresh-service", Method: http.MethodPost, Path: RefreshPath,
			Summary: "Refresh a service",
			Description: "Updates the service to the image that its tag names now, as its webhook does, with the " +
				"caller's own credential, a session or a PAT, and without a body to filter: a deployment of its " +
				"stack, with the action refresh, the service's name, the trigger api, or cli from the CLI, and the " +
				"caller as its actor. It answers 202 started, with the deployment, queued, or queued, when another " +
				"deployment of the stack is active, which it waits for. The service must be in the cluster now, and " +
				"of a stack of the project: else a 404 service_not_found. Without a manager's worker that serves " +
				"swarm.refresh_service, it's a 503 cluster_unavailable.",
			Tags:          []string{tag},
			Errors:        []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			DefaultStatus: http.StatusAccepted,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterSwarm,
		Idempotent:  true,
	}, func(ctx context.Context, in *refreshInput) (*refreshOutput, error) {
		trigger := deployments.TriggerAPI
		if in.Body != nil && in.Body.Trigger == deployments.TriggerCLI {
			trigger = deployments.TriggerCLI
		}
		r, err := s.Refresh(ctx, in.ProjectID, webhooks.Target{Service: in.ServiceName}, trigger)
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
