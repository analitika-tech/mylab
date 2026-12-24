// Package variablesapi is the HTTP API of the environment variables of the
// projects (DESIGN §5, §10): their operations, which package variables
// serves. No operation returns a secret variable's value.
package variablesapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/variables"
)

// The paths of the operations.
const (
	// VariablesPath is the path of a project's variables.
	VariablesPath = api.ProjectPath + "/variables"
	// VariablePath is the path of a variable of a project, by its name,
	// which never changes.
	VariablePath = VariablesPath + "/{name}"
)

// OverrideNote says which variable wins when a project and the platform both
// have one with a name (RES-07). It's in the descriptions of the operations
// that make or end such a pair, and of those on platform variables (package
// platformvariablesapi), in these words, which the web UI shows too (UI-32).
const OverrideNote = "If a project has its own variable with the same name, the project's value wins."

// Variable is a variable as the API shows it: never with a secret value.
type Variable struct {
	ID          string    `json:"id" doc:"The variable's ID, which notes reference it by (NOTE-01). The API's paths name a variable by its name."`
	Name        string    `json:"name" doc:"The variable's name, unique in the project: 1 to 128 upper-case letters, digits and underscores, not starting with a digit. It never changes: stacks and playbooks reference it." example:"DB_PASSWORD"`
	Description string    `json:"description" doc:"What the variable is for, in markdown, up to 10,000 characters: empty for none."`
	Secret      bool      `json:"secret" doc:"Whether the value is secret: write-only, and masked in the output of the project's runs and deploys. A secret variable stays secret."`
	Version     int64     `json:"version" doc:"1 at first, and 1 more on each change of the value." example:"1"`
	Value       *string   `json:"value,omitempty" doc:"The value, only with include_values=true, and never for a secret variable." example:"Hello from the lab"`
	CreatedAt   time.Time `json:"created_at" doc:"When the variable was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created the variable."`
	UpdatedAt   time.Time `json:"updated_at" doc:"When the variable last changed, its value included."`
	UpdatedBy   string    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// VariableOf returns v as the API shows it: without its value when it's
// secret, whatever v holds.
func VariableOf(v variables.Variable) Variable {
	value := v.Value
	if v.Secret {
		value = nil
	}
	return Variable{
		ID:          v.ID,
		Name:        v.Name,
		Description: v.Description,
		Secret:      v.Secret,
		Version:     v.Version,
		Value:       value,
		CreatedAt:   v.CreatedAt.UTC(),
		CreatedBy:   v.CreatedBy,
		UpdatedAt:   v.UpdatedAt.UTC(),
		UpdatedBy:   v.UpdatedBy,
	}
}

// CreateVariableRequest is the body of POST
// /api/v1/projects/{project_id}/variables.
type CreateVariableRequest struct {
	Name        string `json:"name" pattern:"^[A-Z_][A-Z0-9_]{0,127}$" doc:"The variable's name, unique in the project: 1 to 128 upper-case letters, digits and underscores, not starting with a digit. It never changes: to rename a variable, create the new one and delete the old one. The names that start with MYLAB_ or DOCKER_ are reserved, and PATH, HOME, USER and SHELL: a 422 variable_name_reserved. A name that another variable of the project has is a 409 variable_name_taken." example:"DB_PASSWORD"`
	Description string `json:"description,omitempty" required:"false" doc:"What the variable is for, in markdown, up to 10,000 characters."`
	Secret      bool   `json:"secret,omitempty" required:"false" doc:"Whether the value is secret: write-only, and masked in the output of the project's runs and deploys. It's false by default. A secret variable stays secret."`
	// Value is decoded into memory that the API wipes when the request
	// ends.
	Value api.Secret `json:"value" doc:"The value: up to 65,536 bytes of UTF-8 text without NUL characters, or empty. A secret value must be at least 8 characters, without the white space around it: a 422 secret_too_short. The master stores every value encrypted, and never returns a secret one."`
}

// UpdateVariableRequest is the body of PATCH
// /api/v1/projects/{project_id}/variables/{name}: the fields that it holds
// change, and the others stay as they are.
type UpdateVariableRequest struct {
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	Secret      *bool   `json:"secret,omitempty" required:"false" doc:"true makes the variable secret, once its value, the new one or the stored one, is at least 8 characters, without the white space around it: otherwise it's a 422 secret_too_short. A secret variable stays secret: false on one is a 422 secret_flag_irreversible."`
	// Value is decoded into memory that the API wipes when the request
	// ends.
	Value api.Secret `json:"value,omitempty" required:"false" doc:"The new value, as on create. Without it, the variable keeps its stored one. A value other than the stored one adds 1 to the version."`
}

type listVariablesInput struct {
	ProjectID     string `path:"project_id" doc:"The project's ID."`
	IncludeValues bool   `query:"include_values" doc:"Whether to return the values of the variables that aren't secret, which needs variables.read_values too: without it, it's a 403 permission_denied. A secret variable's value is never returned."`
	api.ListParams
}

type listVariablesOutput struct {
	Body api.Page[Variable]
}

type createVariableInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateVariableRequest
}

type getVariableInput struct {
	ProjectID     string `path:"project_id" doc:"The project's ID."`
	Name          string `path:"name" doc:"The variable's name."`
	IncludeValues bool   `query:"include_values" doc:"Whether to return the value, when the variable isn't secret, which needs variables.read_values too: without it, it's a 403 permission_denied. A secret variable's value is never returned."`
}

type variableInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Name      string `path:"name" doc:"The variable's name."`
}

type updateVariableInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Name      string `path:"name" doc:"The variable's name."`
	Body      UpdateVariableRequest
}

type variableOutput struct {
	Body Variable
}

// VariableWithNotes is a variable as its get shows it: with the notes that
// reference it (NOTE-03).
type VariableWithNotes struct {
	Variable
	api.Notes
}

type variableWithNotesOutput struct {
	Body VariableWithNotes
}

// streamDoc says which values the output streams mask.
const streamDoc = "The output of the project's runs and deploys masks the values of its secret variables, and of the " +
	"platform's. A run or a deploy masks the values that were secret when it started, and keeps masking them to its end: a value that " +
	"becomes secret while it runs, new or changed, isn't masked in its output."

// RegisterVariables registers on a the operations of the variables of the
// projects, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterVariables(a *api.API, s *variables.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-variables",
			Method:      http.MethodGet,
			Path:        VariablesPath,
			Summary:     "List a project's variables",
			Description: "Lists the project's own variables, in the order of their names, with the values of those " +
				"that aren't secret when include_values is true. The platform's, which the project can use too, are " +
				"at GET /api/v1/projects/{project_id}/platform-variables.",
			Tags:   []string{"Variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.VariablesRead),
	}, func(ctx context.Context, in *listVariablesInput) (*listVariablesOutput, error) {
		after, err := in.AfterKey(variables.ValidName)
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1, in.IncludeValues)
		if err != nil {
			return nil, err
		}
		items := make([]Variable, len(list))
		for i, v := range list {
			items[i] = VariableOf(v)
		}
		return &listVariablesOutput{Body: api.NewPage(items, in.Limit, func(v Variable) string { return v.Name })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-variable",
			Method:      http.MethodPost,
			Path:        VariablesPath,
			Summary:     "Create a variable",
			Description: "Creates a variable, which the project's stacks, configs, Swarm secrets and playbooks can " +
				"reference by its name. The master stores its value encrypted, and never returns a secret one. A " +
				"project has up to 1,000 variables: another is a 422 variable_limit_reached. The name may be a " +
				"platform variable's. " + OverrideNote + " " + streamDoc,
			Tags:          []string{"Variables"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.VariablesCreate),
	}, func(ctx context.Context, in *createVariableInput) (*variableOutput, error) {
		// The service reads the value, which the API wipes when the request
		// ends, and doesn't keep it.
		v, err := s.Create(ctx, in.ProjectID, variables.NewVariable{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Secret:      in.Body.Secret,
			Value:       in.Body.Value.Value,
		})
		if err != nil {
			return nil, err
		}
		return &variableOutput{Body: VariableOf(v)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-variable",
			Method:      http.MethodGet,
			Path:        VariablePath,
			Summary:     "Get a variable",
			Description: "Returns the variable, with its value when it isn't secret and include_values is true, and " +
				"the notes that reference it. A name that no variable of the project has is a 404 variable_not_found.",
			Tags:   []string{"Variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.VariablesRead),
	}, func(ctx context.Context, in *getVariableInput) (*variableWithNotesOutput, error) {
		v, err := s.Get(ctx, in.ProjectID, in.Name, in.IncludeValues)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, variables.TargetType, v.ID)
		if err != nil {
			return nil, err
		}
		return &variableWithNotesOutput{Body: VariableWithNotes{Variable: VariableOf(v), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-variable",
			Method:      http.MethodPatch,
			Path:        VariablePath,
			Summary:     "Update a variable",
			Description: "Changes the fields that the request holds. The name never changes. An update that " +
				"changes nothing writes nothing. " + streamDoc,
			Tags:   []string{"Variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.VariablesUpdate),
	}, func(ctx context.Context, in *updateVariableInput) (*variableOutput, error) {
		// The service reads the value, which the API wipes when the request
		// ends, and doesn't keep it.
		v, err := s.Update(ctx, in.ProjectID, in.Name, variables.Update{
			Description: in.Body.Description,
			Secret:      in.Body.Secret,
			Value:       in.Body.Value.Value,
		})
		if err != nil {
			return nil, err
		}
		return &variableOutput{Body: VariableOf(v)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-variable",
			Method:      http.MethodDelete,
			Path:        VariablePath,
			Summary:     "Delete a variable",
			Description: "Deletes the variable, with its encrypted value. Nothing stops it: runs and deploys look " +
				"their variables up when they start. The platform may have a variable with the same name. " +
				OverrideNote + " Once its own is deleted, the project gets the platform's value, from its next run or " +
				"deploy.",
			Tags:   []string{"Variables"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.VariablesDelete),
	}, func(ctx context.Context, in *variableInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.Name); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
