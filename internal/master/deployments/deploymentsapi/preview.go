package deploymentsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/protocol"
)

// PreviewPath is the path of a stack's deploy's preview (DEP-09).
const PreviewPath = api.ProjectPath + "/stacks/{stack_id}/preview"

// previewBodyBytes bounds a preview's body, which carries a file of at
// most stacks.MaxContentBytes, escaped in JSON, as stacksapi.MaxBodyBytes
// does.
const previewBodyBytes = 512 << 10

// PreviewRequest is the body of POST …/stacks/{stack_id}/preview.
type PreviewRequest struct {
	Content *string `json:"content,omitempty" required:"false" doc:"A Compose file to preview, which isn't saved; the stack's latest revision when it's left out."`
}

// PreviewChange is a field of a service's spec that a deploy would change.
type PreviewChange struct {
	Field  string   `json:"field" enum:"image,environment,environment_values,mounts,configs,secrets,placement,ports,networks,resources,mode,labels,container_labels,update_config,rollback_config,task_template" doc:"The field: environment lists the variables' names, and environment_values the names whose values change, never a value; task_template is the rest of the task template, by the keys that differ."`
	Before []string `json:"before" doc:"Its items now, each a line of text."`
	After  []string `json:"after" doc:"Its items after the deploy."`
}

// PreviewImage is a service's image now and after a deploy.
type PreviewImage struct {
	Image         string  `json:"image" doc:"The file's image, interpolated, as written."`
	Running       *string `json:"running" doc:"The running spec's image, without its digest; null for a service that would be created."`
	RunningDigest *string `json:"running_digest" doc:"The digest that runs; null when the running image isn't pinned, or the service would be created."`
	Digest        *string `json:"digest" doc:"The digest that the deploy would pin: the file's own, or the one that the registry has for the tag now; null when it couldn't be resolved."`
	TagMoved      bool    `json:"tag_moved" doc:"Whether the tag, the same as the running one, names another digest now than the one that runs."`
	Error         *string `json:"error" doc:"Why the digest is unknown, such as a registry that can't be reached; null when it's known."`
}

// PreviewService is what a deploy would do to a service.
type PreviewService struct {
	Name    string                     `json:"name" doc:"The service's name in the Swarm, <stack>_<service>."`
	Action  string                     `json:"action" enum:"create,update,remove,unchanged" doc:"What the deploy would do to it: remove is --prune's, for a service that the file no longer has."`
	Restart string                     `json:"restart" enum:"yes,no,maybe" doc:"Whether its running tasks would be replaced, as Swarm decides it: when their task template or endpoint changes, unless only the placement changes and the task's node satisfies it. maybe where the worker can't tell, such as a digest that it couldn't resolve, never a guess."`
	Reasons []string                   `json:"reasons" doc:"Why they would, or may, restart."`
	Changes []PreviewChange            `json:"changes" doc:"The fields that change, in a fixed order; for a service that would be created, its fields."`
	Image   api.Nullable[PreviewImage] `json:"image" doc:"Its image; null for a service that would be removed."`
}

// PreviewObject is a network, a config or a secret that a deploy would
// create, remove or keep.
type PreviewObject struct {
	Name   string  `json:"name" doc:"Its name in the Swarm."`
	Action string  `json:"action" enum:"create,remove,keep" doc:"create, or, for a config or a secret of an older revision, remove by the deploy's cleanup, or keep, when a service, or its previous spec, uses it (DEP-08). A deploy never removes a network."`
	Reason *string `json:"reason" doc:"Why, when that isn't plain; null otherwise."`
}

// DeployPreview is what a deploy would do to a stack (DEP-09).
type DeployPreview struct {
	StackID        string           `json:"stack_id" doc:"The stack's ID."`
	RevisionNumber *int64           `json:"revision_number" doc:"The revision that it previews: the latest; null for a file that isn't saved."`
	ObservedAt     time.Time        `json:"observed_at" doc:"When the manager's worker answered."`
	Services       []PreviewService `json:"services" doc:"The file's services, and the stack's that the file no longer has, by name."`
	Networks       []PreviewObject  `json:"networks" doc:"The networks that the deploy would create."`
	Configs        []PreviewObject  `json:"configs" doc:"The configs that the deploy would create, and those of older revisions that it would remove or keep."`
	Secrets        []PreviewObject  `json:"secrets" doc:"The secrets that the deploy would create, and those of older revisions that it would remove or keep."`
	Warnings       []string         `json:"warnings" doc:"What may make the deploy do otherwise, or fail, such as an external network that doesn't exist, or a docker CLI on the manager of another version than the conversion's."`
}

// PreviewOf returns the API's form of a preview.
func PreviewOf(stackID string, p deployments.Preview) DeployPreview {
	out := DeployPreview{StackID: stackID, ObservedAt: p.ObservedAt, Services: make([]PreviewService, len(p.Services)),
		Networks: objectsOf(p.Networks), Configs: objectsOf(p.Configs), Secrets: objectsOf(p.Secrets),
		Warnings: append([]string{}, p.Warnings...)}
	if p.RevisionNumber != 0 {
		out.RevisionNumber = new(p.RevisionNumber)
	}
	for i, s := range p.Services {
		v := PreviewService{Name: s.Name, Action: s.Action, Restart: s.Restart, Reasons: append([]string{}, s.Reasons...),
			Changes: make([]PreviewChange, len(s.Changes))}
		for j, c := range s.Changes {
			v.Changes[j] = PreviewChange{Field: c.Field, Before: append([]string{}, c.Before...), After: append([]string{}, c.After...)}
		}
		if im := s.Image; im != nil {
			pi := PreviewImage{Image: im.Image, Running: im.Running, RunningDigest: im.RunningDigest, Digest: im.Digest,
				TagMoved: im.TagMoved}
			if im.Error != "" {
				pi.Error = new(im.Error)
			}
			v.Image = api.NullableOf(pi)
		}
		out.Services[i] = v
	}
	return out
}

func objectsOf(objs []protocol.ObjectPreview) []PreviewObject {
	out := make([]PreviewObject, len(objs))
	for i, o := range objs {
		out[i] = PreviewObject{Name: o.Name, Action: o.Action}
		if o.Reason != "" {
			out[i].Reason = new(o.Reason)
		}
	}
	return out
}

type previewInput struct {
	ProjectID string          `path:"project_id" doc:"The project's ID."`
	StackID   string          `path:"stack_id" doc:"The stack's ID."`
	Body      *PreviewRequest `required:"false"`
}

type previewOutput struct {
	Body DeployPreview
}

// registerPreview registers POST …/stacks/{stack_id}/preview.
func registerPreview(a *api.API, s *deployments.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "preview-stack",
			Method:      http.MethodPost,
			Path:        PreviewPath,
			Summary:     "Preview a deploy of a stack",
			Description: "Says what a deploy of the stack's latest revision, or of content, a Compose file that isn't " +
				"saved, would do to each service of the stack, and of the cluster's stack of its name, and to its " +
				"networks, configs and secrets, and changes nothing. A manager's worker builds the services' specs " +
				"that docker stack deploy would send, with docker/cli's compose packages, resolves each image's tag to " +
				"the digest that its registry has now, as the deploy would, and compares them with what runs. The " +
				"plan's errors are the deploy's: 422 stack_invalid, variables_missing, deploy_payload_too_large; " +
				"without a manager's worker that serves the preview, 503 cluster_unavailable, and 504 worker_timeout " +
				"when it doesn't answer within 60 s. No value of a variable or a secret is in the answer. It isn't " +
				"audited.",
			Tags:          []string{"Deployments"},
			Errors:        []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			MaxBodyBytes:  previewBodyBytes,
			DefaultStatus: http.StatusOK,
		},
		Permission:  string(rbac.DeploymentsCreate),
		ClusterType: api.ClusterSwarm,
	}, func(ctx context.Context, in *previewInput) (*previewOutput, error) {
		var content *string
		if in.Body != nil {
			content = in.Body.Content
		}
		p, err := s.Preview(ctx, in.ProjectID, in.StackID, content)
		if err != nil {
			return nil, err
		}
		return &previewOutput{Body: PreviewOf(in.StackID, p)}, nil
	})
}
