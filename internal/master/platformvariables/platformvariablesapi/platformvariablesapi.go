// Package platformvariablesapi is the HTTP API of the platform's variables
// (DESIGN §5, §10, RES-07): their operations, which package
// platformvariables serves, and the list of them that a project sees. No
// operation returns a secret variable's value.
package platformvariablesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/variables/variablesapi"
)

// The paths of the operations.
const (
	// VariablesPath is the path of the platform variables.
	VariablesPath = api.BasePath + "/platform-variables"
	// VariablePath is the path of a platform variable, by its name, which
	// never changes.
	VariablePath = VariablesPath + "/{name}"
	// ProjectVariablesPath is the path of the platform variables as a
	// project sees them.
	ProjectVariablesPath = api.ProjectPath + "/platform-variables"
)

// ChangeNote says what a change to a platform variable does to the projects.
// It and variablesapi.OverrideNote are in the description of every operation
// on platform variables, in these words, which the web UI shows too (RES-07,
// UI-32).
const ChangeNote = "Changing or deleting a platform variable affects every project that uses it. Running services " +
	"keep the old value until each stack is redeployed, and after a deletion, runs and deploys that need the " +
	"variable are refused."

// ScopeNote says what a platform variable's scope does (RES-10). It's in
// the description of every operation on platform variables, after the two
// notes, in these words, which the web UI shows too.
const ScopeNote = "A variable whose scope is platform_playbooks reaches only the platform playbooks that name it in " +
	"their platform_only_variables, and only in their runs, where no project's variable replaces it: no project's " +
	"own playbook, stack, Kubernetes resource or server command can resolve it, and no project lists it."

// notes are the three notes, as every description here ends.
const notes = ChangeNote + " " + variablesapi.OverrideNote + " " + ScopeNote

// streamDoc says which values the output streams mask.
const streamDoc = "The output of the runs and the deploys of every project, and its services' logs, mask the values of " +
	"the platform's secret variables. A stream masks the values that were secret when it started, and keeps masking " +
	"them to its end: a value that becomes secret while it runs, new or changed, isn't masked in it. "

// PlatformVariable is a platform variable as the API shows it, with the
// fields of a project's variable and its scope: never with a secret value.
type PlatformVariable struct {
	ID          string                  `json:"id" doc:"The variable's ID, which notes reference it by (NOTE-01). The API's paths name a variable by its name."`
	Name        string                  `json:"name" doc:"The variable's name, unique on the platform: 1 to 128 upper-case letters, digits and underscores, not starting with a digit. It never changes: stacks and playbooks reference it." example:"SMTP_HOST"`
	Description string                  `json:"description" doc:"What the variable is for, in markdown, up to 10,000 characters: empty for none."`
	Secret      bool                    `json:"secret" doc:"Whether the value is secret: write-only, and masked in the output of every project's runs and deploys, and in its services' logs. A secret variable stays secret."`
	Scope       variables.PlatformScope `json:"scope" enum:"every_project,platform_playbooks" doc:"Who may use the variable: every_project, or platform_playbooks, only the runs of the platform playbooks that name it." example:"every_project"`
	Version     int64                   `json:"version" doc:"1 at first, and 1 more on each change of the value." example:"1"`
	Value       *string                 `json:"value,omitempty" doc:"The value, only with include_values=true, and never for a secret variable." example:"smtp.example.com"`
	CreatedAt   time.Time               `json:"created_at" doc:"When the variable was created."`
	CreatedBy   string                  `json:"created_by" doc:"The ID of the user who created the variable."`
	UpdatedAt   time.Time               `json:"updated_at" doc:"When the variable last changed, its value included."`
	UpdatedBy   string                  `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// PlatformVariableOf returns v as the API shows it: without its value when
// it's secret, whatever v holds.
func PlatformVariableOf(v variables.Variable) PlatformVariable {
	o := variablesapi.VariableOf(v)
	return PlatformVariable{
		ID: o.ID, Name: o.Name, Description: o.Description, Secret: o.Secret, Scope: v.Scope, Version: o.Version,
		Value: o.Value, CreatedAt: o.CreatedAt, CreatedBy: o.CreatedBy, UpdatedAt: o.UpdatedAt, UpdatedBy: o.UpdatedBy,
	}
}

// ProjectPlatformVariable is a platform variable as a project sees it.
type ProjectPlatformVariable struct {
	PlatformVariable
	Overridden bool `json:"overridden" doc:"Whether the project has its own variable with the same name, whose value its runs and deploys get instead."`
}

// ProjectPlatformVariableOf returns v as the API shows it: without its value
// when it's secret, whatever v holds.
func ProjectPlatformVariableOf(v platformvariables.InProject) ProjectPlatformVariable {
	return ProjectPlatformVariable{PlatformVariable: PlatformVariableOf(v.Variable), Overridden: v.Overridden}
}

// CreatePlatformVariableRequest is the body of POST
// /api/v1/platform-variables.
type CreatePlatformVariableRequest struct {
	Name        string                  `json:"name" pattern:"^[A-Z_][A-Z0-9_]{0,127}$" doc:"The variable's name, unique on the platform: 1 to 128 upper-case letters, digits and underscores, not starting with a digit. It never changes: to rename a variable, create the new one and delete the old one. The names that start with MYLAB_ or DOCKER_ are reserved, and PATH, HOME, USER and SHELL: a 422 variable_name_reserved. A name that another platform variable has is a 409 variable_name_taken; one that a project's variable has isn't." example:"SMTP_HOST"`
	Description string                  `json:"description,omitempty" required:"false" doc:"What the variable is for, in markdown, up to 10,000 characters."`
	Secret      bool                    `json:"secret,omitempty" required:"false" doc:"Whether the value is secret: write-only, and masked in the output of every project's runs and deploys, and in its services' logs. Anyone who can deploy or run playbooks in any project can read the value all the same, unless its scope is platform_playbooks: a secret that not all of them may read belongs in a project, or in the platform playbooks' scope. It's false by default. A secret variable stays secret."`
	Scope       variables.PlatformScope `json:"scope,omitempty" required:"false" enum:"every_project,platform_playbooks" doc:"Who may use the variable: every_project, every project, unless it has its own of the same name, which wins, the default; or platform_playbooks, only the runs of the platform playbooks that name it in their platform_only_variables, which always get the platform's value. A variable of the platform playbooks doesn't exist for a project: its playbooks, stacks, Kubernetes resources and server commands that reference it are refused with a 422 variables_missing, and its lists don't show it."`
	// Value is decoded into memory that the API wipes when the request
	// ends.
	Value api.Secret `json:"value" doc:"The value: up to 65,536 bytes of UTF-8 text without NUL characters, or empty. A secret value must be at least 8 characters, without the white space around it: a 422 secret_too_short. The master stores every value encrypted, and never returns a secret one."`
}

// UpdatePlatformVariableRequest is the body of PATCH
// /api/v1/platform-variables/{name}: the fields that it holds change, and
// the others stay as they are.
type UpdatePlatformVariableRequest struct {
	Description *string                  `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	Secret      *bool                    `json:"secret,omitempty" required:"false" doc:"true makes the variable secret, once its value, the new one or the stored one, is at least 8 characters, without the white space around it: otherwise it's a 422 secret_too_short. Anyone who can deploy or run playbooks in any project can read the value all the same, unless its scope is platform_playbooks: a secret that not all of them may read belongs in a project, or in the platform playbooks' scope. A secret variable stays secret: false on one is a 422 secret_flag_irreversible."`
	Scope       *variables.PlatformScope `json:"scope,omitempty" required:"false" enum:"every_project,platform_playbooks" doc:"The new scope, as on create. every_project lets every project's runs and deploys read the value from then on; platform_playbooks takes it back from the projects, which may have read it already: give it a new value too."`
	// Value is decoded into memory that the API wipes when the request
	// ends.
	Value api.Secret `json:"value,omitempty" required:"false" doc:"The new value, as on create. Without it, the variable keeps its stored one. A value other than the stored one adds 1 to the version."`
}

type listInput struct {
	IncludeValues bool `query:"include_values" doc:"Whether to return the values of the variables that aren't secret. A secret variable's value is never returned."`
	api.ListParams
}

type listOutput struct {
	Body api.Page[PlatformVariable]
}

type listInProjectInput struct {
	ProjectID     string `path:"project_id" doc:"The project's ID."`
	IncludeValues bool   `query:"include_values" doc:"Whether to return the values of the variables that aren't secret, which needs variables.read_values too: without it, it's a 403 permission_denied. A secret variable's value is never returned."`
	api.ListParams
}

type listInProjectOutput struct {
	Body api.Page[ProjectPlatformVariable]
}

type createInput struct {
	Body CreatePlatformVariableRequest
}

type getInput struct {
	Name          string `path:"name" doc:"The platform variable's name."`
	IncludeValues bool   `query:"include_values" doc:"Whether to return the value, when the variable isn't secret. A secret variable's value is never returned."`
}

type variableInput struct {
	Name string `path:"name" doc:"The platform variable's name."`
}

type updateInput struct {
	Name string `path:"name" doc:"The platform variable's name."`
	Body UpdatePlatformVariableRequest
}

type variableOutput struct {
	Body PlatformVariable
}

// PlatformVariableWithNotes is a platform variable as its get shows it:
// with the platform notes that reference it (NOTE-03).
type PlatformVariableWithNotes struct {
	PlatformVariable
	api.Notes
}

type variableWithNotesOutput struct {
	Body PlatformVariableWithNotes
}

// RegisterPlatformVariables registers on a the operations of the platform
// variables, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterPlatformVariables(a *api.API, s *platformvariables.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-platform-variables",
			Method:      http.MethodGet,
			Path:        VariablesPath,
			Summary:     "List the platform variables",
			Description: "Lists the variables that the installation's admins keep for every project, in the order of " +
				"their names, with the values of those that aren't secret when include_values is true. Only admins " +
				"may: platform_variables.manage is restricted to the built-in admin role. A project's members see " +
				"them with GET /api/v1/projects/{project_id}/platform-variables. " + notes,
			Tags: []string{"Platform variables"},
		},
		Permission: string(rbac.PlatformVariablesManage),
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		after, err := in.AfterKey(variables.ValidName)
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, after, in.Limit+1, in.IncludeValues)
		if err != nil {
			return nil, err
		}
		items := make([]PlatformVariable, len(list))
		for i, v := range list {
			items[i] = PlatformVariableOf(v)
		}
		return &listOutput{Body: api.NewPage(items, in.Limit, func(v PlatformVariable) string { return v.Name })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-platform-variable",
			Method:      http.MethodPost,
			Path:        VariablesPath,
			Summary:     "Create a platform variable",
			Description: "Creates a variable that every project can use wherever its own variables work, with the " +
				"same syntax: in stacks, configs, Swarm secrets, playbooks and a run's extra vars; or, with the scope " +
				"platform_playbooks, one that only the runs of the platform playbooks that name it can use. The master stores " +
				"its value encrypted, and never returns a secret one. The platform has up to 1,000 variables: another " +
				"is a 422 variable_limit_reached. Only admins may: platform_variables.manage is restricted to the " +
				"built-in admin role. " + streamDoc + notes,
			Tags:          []string{"Platform variables"},
			Errors:        []int{http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.PlatformVariablesManage),
	}, func(ctx context.Context, in *createInput) (*variableOutput, error) {
		// The service reads the value, which the API wipes when the request
		// ends, and doesn't keep it.
		v, err := s.Create(ctx, platformvariables.NewVariable{
			NewVariable: variables.NewVariable{
				Name:        in.Body.Name,
				Description: in.Body.Description,
				Secret:      in.Body.Secret,
				Value:       in.Body.Value.Value,
			},
			Scope: in.Body.Scope,
		})
		if err != nil {
			return nil, err
		}
		return &variableOutput{Body: PlatformVariableOf(v)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-platform-variable",
			Method:      http.MethodGet,
			Path:        VariablePath,
			Summary:     "Get a platform variable",
			Description: "Returns the platform variable, with its value when it isn't secret and include_values is " +
				"true, and the platform notes that reference it. A name that no platform variable has is a 404 " +
				"variable_not_found. " + notes,
			Tags:   []string{"Platform variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformVariablesManage),
	}, func(ctx context.Context, in *getInput) (*variableWithNotesOutput, error) {
		v, err := s.Get(ctx, in.Name, in.IncludeValues)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, "", platformvariables.TargetType, v.ID)
		if err != nil {
			return nil, err
		}
		return &variableWithNotesOutput{Body: PlatformVariableWithNotes{PlatformVariable: PlatformVariableOf(v), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-platform-variable",
			Method:      http.MethodPatch,
			Path:        VariablePath,
			Summary:     "Update a platform variable",
			Description: "Changes the fields that the request holds. The name never changes. An update that changes " +
				"nothing writes nothing. " + streamDoc + notes,
			Tags:   []string{"Platform variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformVariablesManage),
	}, func(ctx context.Context, in *updateInput) (*variableOutput, error) {
		// The service reads the value, which the API wipes when the request
		// ends, and doesn't keep it.
		v, err := s.Update(ctx, in.Name, platformvariables.Update{
			Update: variables.Update{
				Description: in.Body.Description,
				Secret:      in.Body.Secret,
				Value:       in.Body.Value.Value,
			},
			Scope: in.Body.Scope,
		})
		if err != nil {
			return nil, err
		}
		return &variableOutput{Body: PlatformVariableOf(v)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-platform-variable",
			Method:      http.MethodDelete,
			Path:        VariablePath,
			Summary:     "Delete a platform variable",
			Description: "Deletes the platform variable, with its encrypted value. Nothing stops it: runs and deploys " +
				"look their variables up when they start. " + notes,
			Tags:   []string{"Platform variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlatformVariablesManage),
	}, func(ctx context.Context, in *variableInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.Name); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-project-platform-variables",
			Method:      http.MethodGet,
			Path:        ProjectVariablesPath,
			Summary:     "List the platform variables that a project can use",
			Description: "Lists the platform's variables, in the order of their names, as the project sees them: each " +
				"with whether the project overrides it, and with the values of those that aren't secret when " +
				"include_values is true. The project's own are at GET /api/v1/projects/{project_id}/variables. " + notes,
			Tags:   []string{"Platform variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.VariablesRead),
	}, func(ctx context.Context, in *listInProjectInput) (*listInProjectOutput, error) {
		after, err := in.AfterKey(variables.ValidName)
		if err != nil {
			return nil, err
		}
		list, err := s.ListInProject(ctx, in.ProjectID, after, in.Limit+1, in.IncludeValues)
		if err != nil {
			return nil, err
		}
		items := make([]ProjectPlatformVariable, len(list))
		for i, v := range list {
			items[i] = ProjectPlatformVariableOf(v)
		}
		return &listInProjectOutput{
			Body: api.NewPage(items, in.Limit, func(v ProjectPlatformVariable) string { return v.Name }),
		}, nil
	})
}
