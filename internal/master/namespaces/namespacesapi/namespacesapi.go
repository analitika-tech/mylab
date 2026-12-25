// Package namespacesapi is the HTTP API of a Kubernetes project's
// namespaces (K8S-04, DESIGN §5): their operations, which package
// namespaces serves, and their event, namespace.updated. Every operation
// is a Kubernetes project's: a Swarm project's is a 422
// cluster_type_mismatch.
package namespacesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// NamespacesPath is the path of a project's namespaces.
	NamespacesPath = api.ProjectPath + "/namespaces"
	// NamespacePath is the path of a namespace of a project.
	NamespacePath = NamespacesPath + "/{namespace_id}"
)

// Namespace is a namespace as the API shows it.
type Namespace struct {
	ID          string    `json:"id" doc:"The namespace's ID, which its label mylab.namespace_id carries in the cluster."`
	Name        string    `json:"name" doc:"The namespace's name in the cluster, unique in the project, which never changes." example:"shop"`
	Description string    `json:"description" doc:"What the namespace is for, in markdown, up to 10,000 characters: empty for none."`
	CreatedAt   time.Time `json:"created_at" doc:"When the namespace was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created it."`
	UpdatedAt   time.Time `json:"updated_at" doc:"When its description last changed."`
	UpdatedBy   string    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// NamespaceOf returns ns as the API shows it.
func NamespaceOf(ns namespaces.Namespace) Namespace {
	return Namespace{
		ID: ns.ID, Name: ns.Name, Description: ns.Description, CreatedAt: ns.CreatedAt.UTC(), CreatedBy: ns.CreatedBy,
		UpdatedAt: ns.UpdatedAt.UTC(), UpdatedBy: ns.UpdatedBy,
	}
}

// NamespaceDetail is a namespace with what the cluster says of it, the
// resources that use it, and the notes that reference it (NOTE-03).
type NamespaceDetail struct {
	Namespace
	InCluster *bool               `json:"in_cluster" doc:"Whether the cluster has the namespace, as this one, by its label mylab.namespace_id, as a worker last saw it: false once it's gone from the cluster; null when no worker could say."`
	Resources []NamespaceResource `json:"resources" doc:"The project's resources whose latest revisions have objects in the namespace, by name, which keep it from being deleted."`
	api.Notes
}

// NamespaceResource is a resource that uses a namespace.
type NamespaceResource struct {
	ID   string `json:"id" doc:"The resource's ID."`
	Name string `json:"name" doc:"The resource's name."`
}

// NamespaceEvent is the data of namespace.updated: the namespace, and
// whether it was deleted.
type NamespaceEvent struct {
	Namespace
	Deleted bool `json:"deleted" doc:"Whether the namespace was deleted."`
}

// NamespaceUpdated is the event of a namespace that was created, changed
// or deleted.
var NamespaceUpdated = events.NewType[NamespaceEvent]("namespace.updated", rbac.NamespacesRead)

// Publisher publishes the namespaces' namespace.updated events through a
// broker. It's the namespaces service's Publisher.
type Publisher struct {
	broker *events.Broker
}

// NewPublisher returns a Publisher that publishes through b.
func NewPublisher(b *events.Broker) *Publisher {
	return &Publisher{broker: b}
}

// Updated publishes the namespace, or its deletion, once the transaction
// that ctx is in commits.
func (p *Publisher) Updated(ctx context.Context, ns namespaces.Namespace, deleted bool) error {
	return NamespaceUpdated.Publish(ctx, p.broker, ns.ProjectID, NamespaceEvent{Namespace: NamespaceOf(ns), Deleted: deleted})
}

// CreateNamespaceRequest is the body of POST P/namespaces.
type CreateNamespaceRequest struct {
	Name        string `json:"name" doc:"The namespace's name in the cluster: a DNS label, 1 to 63 lower-case letters, digits and hyphens, starting with a letter and ending with a letter or a digit; never default, mylab-system, or one that starts with kube-." example:"shop"`
	Description string `json:"description,omitempty" required:"false" doc:"What the namespace is for, in markdown, up to 10,000 characters."`
}

// UpdateNamespaceRequest is the body of PATCH P/namespaces/{namespace_id}:
// a namespace's name never changes.
type UpdateNamespaceRequest struct {
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
}

type listNamespacesInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listNamespacesOutput struct {
	Body api.Page[Namespace]
}

type createNamespaceInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateNamespaceRequest
}

type namespaceInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	NamespaceID string `path:"namespace_id" doc:"The namespace's ID."`
}

type updateNamespaceInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	NamespaceID string `path:"namespace_id" doc:"The namespace's ID."`
	Body        UpdateNamespaceRequest
}

type deleteNamespaceInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	NamespaceID string `path:"namespace_id" doc:"The namespace's ID."`
	Confirm     string `query:"confirm" required:"true" doc:"The namespace's name, which confirms the deletion of everything in it."`
}

type namespaceOutput struct {
	Body Namespace
}

type namespaceDetailOutput struct {
	Body NamespaceDetail
}

// RegisterNamespaces registers on a the operations of the projects'
// namespaces, which s serves. s is nil when a serves no requests, as for
// the OpenAPI document.
func RegisterNamespaces(a *api.API, s *namespaces.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-namespaces",
			Method:      http.MethodGet,
			Path:        NamespacesPath,
			Summary:     "List a project's namespaces",
			Description: "Lists the Kubernetes project's namespaces, the ones that myLab manages in its cluster, in the " +
				"order of their IDs.",
			Tags:   []string{"Namespaces"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.NamespacesRead),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *listNamespacesInput) (*listNamespacesOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Namespace, len(list))
		for i, ns := range list {
			items[i] = NamespaceOf(ns)
		}
		return &listNamespacesOutput{Body: api.NewPage(items, in.Limit, func(ns Namespace) string { return ns.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-namespace",
			Method:      http.MethodPost,
			Path:        NamespacesPath,
			Summary:     "Create a namespace",
			Description: "Creates the namespace in the project's cluster, through a worker, with the labels " +
				"app.kubernetes.io/managed-by: mylab, mylab.project_id and mylab.namespace_id, and the RoleBinding " +
				"mylab-worker, which lets the worker manage what's in it; then saves it. A name that isn't a DNS label " +
				"is a 422 validation_failed, default, mylab-system and those that start with kube- a 422 " +
				"namespace_name_reserved, and one that the project has a 409 namespace_name_taken. A namespace that the " +
				"cluster has without myLab's labels, or as another of myLab's, is a 409 namespace_exists: myLab " +
				"doesn't take one over. A cluster that no worker can reach is a 503 cluster_unavailable, and one whose " +
				"workers may not create it a 503 cluster_forbidden; nothing is saved then.",
			Tags:          []string{"Namespaces"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
			DefaultStatus: http.StatusCreated,
		},
		Permission:  string(rbac.NamespacesManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *createNamespaceInput) (*namespaceOutput, error) {
		ns, err := s.Create(ctx, in.ProjectID, namespaces.NewNamespace{Name: in.Body.Name, Description: in.Body.Description})
		if err != nil {
			return nil, err
		}
		return &namespaceOutput{Body: NamespaceOf(ns)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-namespace",
			Method:      http.MethodGet,
			Path:        NamespacePath,
			Summary:     "Get a namespace",
			Description: "Returns the namespace, with in_cluster, whether the cluster has it, as a worker last saw it, " +
				"null when no worker could say, the resources that use it, and the notes that reference it. A namespace " +
				"of another project is a 404 namespace_not_found, as is one that doesn't exist.",
			Tags:   []string{"Namespaces"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.NamespacesRead),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *namespaceInput) (*namespaceDetailOutput, error) {
		ns, err := s.Get(ctx, in.ProjectID, in.NamespaceID)
		if err != nil {
			return nil, err
		}
		refs, err := s.Resources(ctx, ns)
		if err != nil {
			return nil, err
		}
		users := make([]NamespaceResource, len(refs))
		for i, r := range refs {
			users[i] = NamespaceResource{ID: r.ID, Name: r.Name}
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, namespaces.TargetType, ns.ID)
		if err != nil {
			return nil, err
		}
		return &namespaceDetailOutput{Body: NamespaceDetail{Namespace: NamespaceOf(ns), InCluster: s.InCluster(ctx, ns),
			Resources: users, Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-namespace",
			Method:      http.MethodPatch,
			Path:        NamespacePath,
			Summary:     "Update a namespace",
			Description: "Changes the namespace's description. Its name never changes: it's the namespace's in the " +
				"cluster.",
			Tags:   []string{"Namespaces"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  string(rbac.NamespacesManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *updateNamespaceInput) (*namespaceOutput, error) {
		ns, err := s.Update(ctx, in.ProjectID, in.NamespaceID, in.Body.Description)
		if err != nil {
			return nil, err
		}
		return &namespaceOutput{Body: NamespaceOf(ns)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-namespace",
			Method:      http.MethodDelete,
			Path:        NamespacePath,
			Summary:     "Delete a namespace",
			Description: "Deletes the namespace from the project's cluster, through a worker, with everything in it, " +
				"persistent volume claims and their data included, waits until it's gone, at most 5 minutes, then " +
				"deletes it from myLab. confirm must be the namespace's name, or the deletion is a 422 " +
				"confirmation_mismatch. A namespace that the cluster doesn't have, as this one, is deleted at once, and " +
				"one of the name without myLab's labels stays in the cluster. A cluster that no worker can reach is a " +
				"503 cluster_unavailable, and a namespace that isn't gone in 5 minutes a 504 worker_timeout, which says " +
				"what it waits for: it stays in myLab then, and deleting it again waits for it again. A namespace that a " +
				"resource's latest revision has objects in is a 409 namespace_in_use, whose errors list the resources.",
			Tags:   []string{"Namespaces"},
			Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		},
		Permission:  string(rbac.NamespacesManage),
		ClusterType: api.ClusterKubernetes,
	}, func(ctx context.Context, in *deleteNamespaceInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.NamespaceID, in.Confirm); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
