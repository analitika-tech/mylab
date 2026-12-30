// Package projectsapi is the HTTP API of the projects (DESIGN §5): their
// operations, which package projects serves.
package projectsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/protocol"
)

// ProjectsPath is the path of the projects. A project's path is
// api.ProjectPath.
const ProjectsPath = api.BasePath + "/projects"

// Project is a project as the API shows it.
type Project struct {
	ID            string                 `json:"id" doc:"The project's ID."`
	Name          string                 `json:"name" doc:"The project's name, 1 to 100 characters. Two projects may share a name."`
	Description   string                 `json:"description" doc:"What the project is for, in markdown, up to 10,000 characters: empty for none."`
	ClusterType   projects.ClusterType   `json:"cluster_type" enum:"swarm,kubernetes,bare-metal,database" doc:"The project's type, set when the project is created: swarm, with a Docker Swarm, which deploys stacks; kubernetes, with a Kubernetes cluster, which deploys Kubernetes resources; bare-metal, servers that run containers with plain Docker, in no cluster; or database, database servers alone, in no cluster."`
	ClusterSource projects.ClusterSource `json:"cluster_source" enum:"formed,connected" doc:"Where the project's cluster comes from, set when the project is created: formed, by myLab on the project's servers (swarm-cluster or k3s-cluster), or connected, a Kubernetes cluster that exists already. A project of a type without a cluster is formed, and has none."`
	ServerExec    projects.ServerExec    `json:"server_exec" enum:"on,reads,off" doc:"Whether members with servers.exec may run commands on the project's servers (RUN-07): on, as root or as the SSH user; reads, only as the SSH user (--no-root), or as nobody when it's root; off, not at all. Changing it takes members.manage."`
	ClusterKinds  []ClusterKind          `json:"cluster_kinds" doc:"The cluster-scoped kinds that a Kubernetes project's resources may hold, such as CustomResourceDefinitions, as an Argo CD AppProject's clusterResourceWhitelist (K8S-14): empty, the default, allows none, and only an admin changes them."`
	CreatedAt     time.Time              `json:"created_at" doc:"When the project was created."`
	CreatedBy     string                 `json:"created_by" doc:"The ID of the user who created the project."`
	UpdatedAt     time.Time              `json:"updated_at" doc:"When the project last changed."`
	UpdatedBy     string                 `json:"updated_by" doc:"The ID of the user who last changed the project."`
}

// ClusterKind is a cluster-scoped kind that a project's resources may hold
// (K8S-14).
type ClusterKind struct {
	Group string `json:"group" doc:"The kind's API group, such as apiextensions.k8s.io: empty for the core group, and * for any." example:"apiextensions.k8s.io"`
	Kind  string `json:"kind" doc:"The kind, such as CustomResourceDefinition, or * for any." example:"CustomResourceDefinition"`
}

// ProjectOf returns p as the API shows it.
func ProjectOf(p projects.Project) Project {
	kinds := make([]ClusterKind, len(p.ClusterKinds))
	for i, k := range p.ClusterKinds {
		kinds[i] = ClusterKind(k)
	}
	return Project{
		ClusterKinds:  kinds,
		ID:            p.ID,
		Name:          p.Name,
		Description:   p.Description,
		ClusterType:   p.ClusterType,
		ClusterSource: p.ClusterSource,
		ServerExec:    p.ServerExec,
		CreatedAt:     p.CreatedAt.UTC(),
		CreatedBy:     p.CreatedBy,
		UpdatedAt:     p.UpdatedAt.UTC(),
		UpdatedBy:     p.UpdatedBy,
	}
}

// CreateProjectRequest is the body of POST /api/v1/projects.
type CreateProjectRequest struct {
	Name          string                 `json:"name" doc:"The project's name: 1 to 100 characters, trimmed of whitespace. Two projects may share a name." example:"Payments"`
	Description   string                 `json:"description,omitempty" required:"false" doc:"What the project is for, in markdown, up to 10,000 characters."`
	ClusterType   projects.ClusterType   `json:"cluster_type,omitempty" required:"false" doc:"The project's type, which never changes: swarm, the default, which deploys stacks; kubernetes, which deploys Kubernetes resources; bare-metal, servers that run containers with plain Docker, in no cluster; or database, database servers alone, in no cluster. Another is a 422 cluster_type_unsupported." example:"swarm"`
	ClusterSource projects.ClusterSource `json:"cluster_source,omitempty" required:"false" enum:"formed,connected" doc:"Where the project's cluster comes from, which never changes: formed, the default, by myLab on the project's servers; or connected, a Kubernetes cluster that exists already, whose admin connects it with labctl cluster connect, which runs myLab's worker inside it. Only a kubernetes project's is connected: in another, it's a 422 validation_failed."`
}

// UpdateProjectRequest is the body of PATCH /api/v1/projects/{project_id}:
// the fields that it holds change, and the others stay as they are.
type UpdateProjectRequest struct {
	Name        *string `json:"name,omitempty" required:"false" doc:"The new name: 1 to 100 characters, trimmed of whitespace." example:"Payments"`
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	ClusterType *string `json:"cluster_type,omitempty" required:"false" doc:"The project's type never changes: any value is a 422 cluster_type_immutable."`
	ServerExec  *string `json:"server_exec,omitempty" required:"false" enum:"on,reads,off" doc:"Whether members with servers.exec may run commands on the project's servers: on, the default, as root or as the SSH user; reads, only as the SSH user; off, not at all. A change takes members.manage too, or it's a 403 permission_denied." example:"reads"`
	// ClusterKinds is a pointer, so that [] clears the list and its
	// absence leaves it.
	ClusterKinds *[]ClusterKind `json:"cluster_kinds,omitempty" required:"false" doc:"The cluster-scoped kinds that the Kubernetes project's resources may hold, replacing the list: [] for none. A change takes the admin role, or it's a 403 permission_denied (K8S-14)."`
}

type listProjectsInput struct {
	api.ListParams
}

type listProjectsOutput struct {
	Body api.Page[Project]
}

type createProjectInput struct {
	Body CreateProjectRequest
}

type projectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
}

type updateProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      UpdateProjectRequest
}

type deleteProjectInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Confirm   string `query:"confirm" required:"true" doc:"The project's current name, which confirms the deletion."`
}

type projectOutput struct {
	Body Project
}

// ProjectWithNotes is a project as its get shows it: with the platform notes that reference it (NOTE-03).
type ProjectWithNotes struct {
	Project
	api.Notes
}

type projectWithNotesOutput struct {
	Body ProjectWithNotes
}

// RegisterProjects registers on a the operations of the projects, which s
// serves. s is nil when a serves no requests, as for the OpenAPI document.
func RegisterProjects(a *api.API, s *projects.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-projects",
			Method:      http.MethodGet,
			Path:        ProjectsPath,
			Summary:     "List projects",
			Description: "Lists the projects that the signed-in user sees, in the order of their IDs: those in which they " +
				"hold a role, and every project for an admin.",
			Tags: []string{"Projects"},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *listProjectsInput) (*listProjectsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Project, len(list))
		for i, p := range list {
			items[i] = ProjectOf(p)
		}
		return &listProjectsOutput{Body: api.NewPage(items, in.Limit, func(p Project) string { return p.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-project",
			Method:      http.MethodPost,
			Path:        ProjectsPath,
			Summary:     "Create a project",
			Description: "Creates a project, with a data key of its own, in which the signed-in user holds the owner " +
				"role. Its type, cluster_type, which is swarm, kubernetes, bare-metal or database, and its cluster's " +
				"source never change: a project of each type has only the endpoints of its own, and the others answer " +
				"422 cluster_type_mismatch. A bare-metal or a database project has no cluster, and so none of a " +
				"cluster's endpoints. A connected Kubernetes cluster is one that exists already: no built-in forms its " +
				"nodes.",
			Tags:          []string{"Projects"},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.ProjectsCreate),
	}, func(ctx context.Context, in *createProjectInput) (*projectOutput, error) {
		p, err := s.Create(ctx, projects.NewProject{
			Name:          in.Body.Name,
			Description:   in.Body.Description,
			ClusterType:   in.Body.ClusterType,
			ClusterSource: in.Body.ClusterSource,
		})
		if err != nil {
			return nil, err
		}
		return &projectOutput{Body: ProjectOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-project",
			Method:      http.MethodGet,
			Path:        api.ProjectPath,
			Summary:     "Get a project",
			Description: "Returns the project, with the platform notes that reference it, for those who read them. A " +
				"project that the signed-in user doesn't see, one in which they hold no role, is a 404 " +
				"project_not_found, as is one that doesn't exist.",
			Tags:   []string{"Projects"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectRead),
	}, func(ctx context.Context, in *projectInput) (*projectWithNotesOutput, error) {
		p, err := s.Get(ctx, in.ProjectID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, p.ID, projects.TargetType, p.ID)
		if err != nil {
			return nil, err
		}
		return &projectWithNotesOutput{Body: ProjectWithNotes{Project: ProjectOf(p), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-project",
			Method:      http.MethodPatch,
			Path:        api.ProjectPath,
			Summary:     "Update a project",
			Description: "Renames the project, changes its description, or its server_exec setting, which " +
				"allows or refuses the commands on its servers (RUN-07) and takes members.manage besides " +
				"project.update, or a Kubernetes project's cluster_kinds, the cluster-scoped kinds that its " +
				"resources may hold, which takes the admin role (K8S-14). The project's type never changes: a " +
				"cluster_type is a 422 cluster_type_immutable.",
			Tags:   []string{"Projects"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ProjectUpdate),
	}, func(ctx context.Context, in *updateProjectInput) (*projectOutput, error) {
		upd := projects.Update{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			ClusterType: in.Body.ClusterType,
			ServerExec:  in.Body.ServerExec,
		}
		if in.Body.ClusterKinds != nil {
			kinds := make([]protocol.KubeGroupKind, len(*in.Body.ClusterKinds))
			for i, k := range *in.Body.ClusterKinds {
				kinds[i] = protocol.KubeGroupKind(k)
			}
			upd.ClusterKinds = &kinds
		}
		p, err := s.Update(ctx, in.ProjectID, upd)
		if err != nil {
			return nil, err
		}
		return &projectOutput{Body: ProjectOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-project",
			Method:      http.MethodDelete,
			Path:        api.ProjectPath,
			Summary:     "Delete a project",
			Description: "Deletes the project, with everything that it owns, and its data key: what the key " +
				"encrypted can't be read anymore. The project's audit events stay. confirm must be the project's " +
				"current name, or the deletion is a 422 confirmation_mismatch. While the project has work in " +
				"progress, such as an active run, the deletion is a 409 that says why.",
			Tags:   []string{"Projects"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ProjectDelete),
	}, func(ctx context.Context, in *deleteProjectInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.Confirm); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
