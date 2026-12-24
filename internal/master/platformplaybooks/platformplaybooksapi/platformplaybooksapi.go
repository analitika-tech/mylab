// Package platformplaybooksapi is the HTTP API of the platform's playbooks
// (DESIGN §5, §6.7, RES-06): their operations, which package
// platformplaybooks serves, the validation of one without saving it, and
// the detach and attach of one that came from git (GIT-02).
// Runs of them start through the runs' API, with platform_playbook_id.
package platformplaybooksapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/playbooks/playbooksapi"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// PlaybooksPath is the path of the platform playbooks.
	PlaybooksPath = api.BasePath + "/platform-playbooks"
	// ValidatePath is the path of the validation of a platform playbook that
	// isn't saved.
	ValidatePath = PlaybooksPath + "/validate"
	// PlaybookPath is the path of a platform playbook.
	PlaybookPath = PlaybooksPath + "/{platform_playbook_id}"
	// DetachPath and AttachPath are the paths of a platform playbook's
	// detach from git, and of its attach again.
	DetachPath = PlaybookPath + "/detach"
	AttachPath = PlaybookPath + "/attach"
)

// PlatformPlaybook is a platform playbook as the API shows it.
type PlatformPlaybook struct {
	ID                    string                                 `json:"id" doc:"The playbook's ID."`
	Name                  string                                 `json:"name" doc:"The playbook's name, 1 to 100 characters, unique on the platform."`
	Description           string                                 `json:"description" doc:"What the playbook is for, in markdown, up to 10,000 characters: empty for none."`
	Content               string                                 `json:"content" doc:"The playbook: one YAML document, a list of plays, of up to 1 MiB, which passed the master's validation when it was saved. It isn't encrypted, and every signed-in user can read it: secrets belong in variables, the projects' or the platform's, which the playbook references as mylab_vars.NAME." example:"- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n"`
	ContentHash           string                                 `json:"content_hash" doc:"The SHA-256 of the content, in lower-case hex." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
	Version               int64                                  `json:"version" doc:"1 at first, and 1 more on each change of the content." example:"1"`
	VariablesReferenced   []string                               `json:"variables_referenced" nullable:"false" doc:"The names of the variables that the content references, sorted, each once. The master reads them from the content. A run gets the values of the project that it's in, or the platform's for those that the project has none of its own for, and fails to start while neither has one; but a playbook that names any platform_only_variables takes all of them from the platform alone, never the project's, and its run fails to start while the platform lacks one." example:"[\"PROXMOX_TOKEN\"]"`
	NeedsServers          bool                                   `json:"needs_servers" doc:"Whether a run needs servers of its project: false when every play targets localhost alone, the master itself. The master reads it from the content." example:"false"`
	PlatformOnlyVariables []string                               `json:"platform_only_variables" nullable:"false" doc:"The names of the platform variables for platform playbooks only that the playbook may use, sorted, each once (RES-10): such a variable reaches only the playbooks that name it here. A playbook that names any takes all of its variables from the platform alone, the platform's that every project may use and those that it names, never a project's of the same name: its run is refused with a 422 variables_missing while the platform lacks one. Its runs take their extra vars as data, never as templates: a string or a key that holds {{, {% or {#, or starts with #jinja2:, is a 422 extra_vars_templated, and a top-level key that starts with ansible_ a 422 extra_var_reserved. Admins set them; they aren't in the playbook's file, so they change while git manages it too, and a sync that adopts the playbook empties them." example:"[\"HCLOUD_TOKEN\"]"`
	ManagedByGit          bool                                   `json:"managed_by_git" doc:"Whether git manages the playbook: its file is in the folder of the platform's playbooks' binding, and it isn't detached. Each sync of the binding writes the file to it, and a change or a deletion through the API is a 409 managed_by_git: change the file in the repository, or detach the playbook first."`
	MissingFromGit        bool                                   `json:"missing_from_git" doc:"Whether its file is gone from git. Nothing is deleted: the playbook stays as it was."`
	Git                   api.Nullable[playbooksapi.PlaybookGit] `json:"git" doc:"Where git keeps the playbook, and the commit that its content came from; null for a playbook that didn't come from git, or whose binding was deleted."`
	CreatedAt             time.Time                              `json:"created_at" doc:"When the playbook was created."`
	CreatedBy             string                                 `json:"created_by" doc:"The ID of the user who created the playbook: for one that came from git, its binding's user, on whose behalf the binding acts."`
	UpdatedAt             time.Time                              `json:"updated_at" doc:"When the playbook last changed."`
	UpdatedBy             string                                 `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// PlatformPlaybookOf returns p as the API shows it.
func PlatformPlaybookOf(p platformplaybooks.Playbook) PlatformPlaybook {
	return PlatformPlaybook{
		ID:                    p.ID,
		Name:                  p.Name,
		Description:           p.Description,
		Content:               p.Content,
		ContentHash:           p.ContentHash,
		Version:               p.Version,
		VariablesReferenced:   nonNil(p.VariablesReferenced),
		NeedsServers:          p.NeedsServers,
		PlatformOnlyVariables: nonNil(p.PlatformOnlyVariables),
		ManagedByGit:          p.ManagedByGit(),
		MissingFromGit:        p.Git != nil && p.Git.Missing,
		Git:                   playbooksapi.PlaybookGitOf(p.Git),
		CreatedAt:             p.CreatedAt.UTC(),
		CreatedBy:             p.CreatedBy,
		UpdatedAt:             p.UpdatedAt.UTC(),
		UpdatedBy:             p.UpdatedBy,
	}
}

// PlatformPlaybookSummary is a platform playbook as lists show it: without
// its content, nor what the master reads from it.
type PlatformPlaybookSummary struct {
	ID             string    `json:"id" doc:"The playbook's ID."`
	Name           string    `json:"name" doc:"The playbook's name, 1 to 100 characters, unique on the platform."`
	Description    string    `json:"description" doc:"What the playbook is for, in markdown, up to 10,000 characters: empty for none."`
	ContentHash    string    `json:"content_hash" doc:"The SHA-256 of the content, in lower-case hex." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
	Version        int64     `json:"version" doc:"1 at first, and 1 more on each change of the content." example:"1"`
	ManagedByGit   bool      `json:"managed_by_git" doc:"Whether git manages the playbook, which then changes only with its file."`
	MissingFromGit bool      `json:"missing_from_git" doc:"Whether its file is gone from git."`
	CreatedAt      time.Time `json:"created_at" doc:"When the playbook was created."`
	CreatedBy      string    `json:"created_by" doc:"The ID of the user who created the playbook."`
	UpdatedAt      time.Time `json:"updated_at" doc:"When the playbook last changed."`
	UpdatedBy      string    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// PlatformPlaybookSummaryOf returns s as the API shows it.
func PlatformPlaybookSummaryOf(s platformplaybooks.Summary) PlatformPlaybookSummary {
	return PlatformPlaybookSummary{
		ID:             s.ID,
		Name:           s.Name,
		Description:    s.Description,
		ContentHash:    s.ContentHash,
		Version:        s.Version,
		ManagedByGit:   s.ManagedByGit,
		MissingFromGit: s.MissingFromGit,
		CreatedAt:      s.CreatedAt.UTC(),
		CreatedBy:      s.CreatedBy,
		UpdatedAt:      s.UpdatedAt.UTC(),
		UpdatedBy:      s.UpdatedBy,
	}
}

// PlatformPlaybookValidation is what the validation of a platform playbook
// found. Unlike that of a project's playbook, it has no warnings: no project
// is known whose variables might be missing.
type PlatformPlaybookValidation struct {
	Valid               bool                           `json:"valid" doc:"Whether the playbook has no errors, and so could be saved."`
	Errors              []playbooksapi.PlaybookProblem `json:"errors" nullable:"false" doc:"The errors, sorted by their positions: the first 1000 that the validation found. Saving a playbook with any is a 422 playbook_invalid."`
	VariablesReferenced []string                       `json:"variables_referenced" nullable:"false" doc:"The names of the variables that the playbook references, sorted, each once: to run it, a project needs them all, its own or the platform's." example:"[\"PROXMOX_TOKEN\"]"`
}

// PlatformPlaybookValidationOf returns r as the API shows it.
func PlatformPlaybookValidationOf(r playbooks.Result) PlatformPlaybookValidation {
	return PlatformPlaybookValidation{
		Valid:               r.Valid(),
		Errors:              playbooksapi.ProblemsOf(r.Errors),
		VariablesReferenced: nonNil(r.Variables()),
	}
}

// nonNil returns s, or an empty slice when it's nil, which JSON shows as []
// rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// CreatePlatformPlaybookRequest is the body of POST
// /api/v1/platform-playbooks.
type CreatePlatformPlaybookRequest struct {
	Name                  string   `json:"name" doc:"The playbook's name: 1 to 100 characters, trimmed of whitespace, unique on the platform." example:"Create a VM"`
	Description           string   `json:"description,omitempty" required:"false" doc:"What the playbook is for, in markdown, up to 10,000 characters."`
	Content               string   `json:"content" doc:"The playbook: one YAML document, a list of plays, of up to 1 MiB (1,048,576 bytes), which must pass the master's validation. It isn't encrypted, and every signed-in user can read it: secrets belong in variables, the projects' or the platform's, which the playbook references as mylab_vars.NAME." example:"- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GREETING }}\"\n"`
	PlatformOnlyVariables []string `json:"platform_only_variables,omitempty" required:"false" doc:"The names of the platform variables for platform playbooks only that the playbook may use, up to 100, each a variable's name: such a variable reaches only the playbooks that name it. A playbook that names any takes all of its variables from the platform alone, never a project's, and its runs take their extra vars as data, never as templates, and none of Ansible's own, ansible_*. None by default." example:"[\"HCLOUD_TOKEN\"]"`
}

// UpdatePlatformPlaybookRequest is the body of PATCH
// /api/v1/platform-playbooks/{platform_playbook_id}: the fields that it
// holds change, and the others stay as they are.
type UpdatePlatformPlaybookRequest struct {
	Name                  *string   `json:"name,omitempty" required:"false" doc:"The new name: 1 to 100 characters, trimmed of whitespace, unique on the platform." example:"Create a VM"`
	Description           *string   `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	Content               *string   `json:"content,omitempty" required:"false" doc:"The new playbook, as on create. Content other than the stored one adds 1 to the version." example:"- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n"`
	PlatformOnlyVariables *[]string `json:"platform_only_variables,omitempty" required:"false" doc:"The new names of the platform variables for platform playbooks only that the playbook may use, as on create, in place of the stored ones: [] for none. They aren't in the playbook's file, so a playbook that git manages takes an update of them alone. The next runs resolve their variables with them; runs in flight keep what they got." example:"[\"HCLOUD_TOKEN\"]"`
}

// ValidatePlatformPlaybookRequest is the body of POST
// /api/v1/platform-playbooks/validate.
type ValidatePlatformPlaybookRequest struct {
	Content string `json:"content" doc:"The playbook to validate, of up to 1 MiB (1,048,576 bytes)." example:"- hosts: localhost\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GREETING }}\"\n"`
}

type listInput struct {
	api.ListParams
}

type listOutput struct {
	Body api.Page[PlatformPlaybookSummary]
}

type createInput struct {
	Body CreatePlatformPlaybookRequest
}

type validateInput struct {
	Body ValidatePlatformPlaybookRequest
}

type playbookInput struct {
	PlaybookID string `path:"platform_playbook_id" doc:"The platform playbook's ID."`
}

type updateInput struct {
	PlaybookID string `path:"platform_playbook_id" doc:"The platform playbook's ID."`
	Body       UpdatePlatformPlaybookRequest
}

type playbookOutput struct {
	Body PlatformPlaybook
}

// PlatformPlaybookWithNotes is a platform playbook as its get shows it: with the platform notes that reference it (NOTE-03).
type PlatformPlaybookWithNotes struct {
	PlatformPlaybook
	api.Notes
}

type platformPlaybookWithNotesOutput struct {
	Body PlatformPlaybookWithNotes
}

type validateOutput struct {
	Body PlatformPlaybookValidation
}

// validationDoc describes the validation of platform playbooks.
const validationDoc = "The master validates a platform playbook as it's saved, and again before each run, by the rules " +
	"of a project's playbook (POST /api/v1/projects/{project_id}/playbooks), but for one: its plays and tasks may run " +
	"on the master itself, such as to call a provider's API. So localhost, 127.0.0.1 and ::1 are allowed as hosts and " +
	"in delegate_to, and so are the local connection and local_action. What runs there runs as every run does, as a " +
	"uid of its own, in its own workspace, without the master's environment. vars_prompt, vars_files, " +
	"import_playbook, include_tasks, import_tasks, include_vars and include stay errors, as a run has no terminal, " +
	"and no file but the playbook."

// RegisterPlatformPlaybooks registers on a the operations of the platform
// playbooks, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterPlatformPlaybooks(a *api.API, s *platformplaybooks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-platform-playbooks",
			Method:      http.MethodGet,
			Path:        PlaybooksPath,
			Summary:     "List the platform playbooks",
			Description: "Lists the playbooks that the installation's admins keep for every project, in the order of " +
				"their IDs, without their content. Every signed-in user can read them. A project runs one with POST " +
				"/api/v1/projects/{project_id}/playbook-runs and {\"platform_playbook_id\": \"<id>\"}.",
			Tags: []string{"Platform playbooks"},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]PlatformPlaybookSummary, len(list))
		for i, p := range list {
			items[i] = PlatformPlaybookSummaryOf(p)
		}
		return &listOutput{
			Body: api.NewPage(items, in.Limit, func(p PlatformPlaybookSummary) string { return p.ID }),
		}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-platform-playbook",
			Method:      http.MethodPost,
			Path:        PlaybooksPath,
			Summary:     "Create a platform playbook",
			Description: "Saves an Ansible playbook that every project can run, with its own servers and variables, " +
				"at version 1, once it passes the validation: a playbook with errors is a 422 playbook_invalid, whose " +
				"errors are the validation's, each with its location in the playbook, its line and its column. A name " +
				"that another platform playbook has is a 409 playbook_name_taken. Only admins may: " +
				"platform_playbooks.manage is restricted to the built-in admin role, since a platform playbook runs " +
				"as root on the servers of every project that runs it. The content isn't encrypted, and every " +
				"signed-in user can read it, so secrets, such as a provider's API token, belong in variables, the " +
				"projects' or the platform's: a platform variable whose scope is platform_playbooks, which the playbook " +
				"names in its platform_only_variables, is one that no project can read; a playbook that names one takes all of " +
				"its variables from the platform alone. " + validationDoc,
			Tags:          []string{"Platform playbooks"},
			Errors:        []int{http.StatusConflict},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  playbooksapi.MaxBodyBytes,
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *createInput) (*playbookOutput, error) {
		p, err := s.Create(ctx, platformplaybooks.NewPlaybook{
			Name:                  in.Body.Name,
			Description:           in.Body.Description,
			Content:               in.Body.Content,
			PlatformOnlyVariables: in.Body.PlatformOnlyVariables,
		})
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlatformPlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "validate-platform-playbook",
			Method:      http.MethodPost,
			Path:        ValidatePath,
			Summary:     "Validate a platform playbook",
			Description: "Validates a platform playbook as saving it would, without saving it, and returns what the " +
				"validation found: a playbook with errors is still a 200, whose valid is false. " + validationDoc,
			Tags:         []string{"Platform playbooks"},
			MaxBodyBytes: playbooksapi.MaxBodyBytes,
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *validateInput) (*validateOutput, error) {
		r, err := s.Validate(ctx, in.Body.Content)
		if err != nil {
			return nil, err
		}
		return &validateOutput{Body: PlatformPlaybookValidationOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-platform-playbook",
			Method:      http.MethodGet,
			Path:        PlaybookPath,
			Summary:     "Get a platform playbook",
			Description: "Returns the platform playbook, with its content, which every signed-in user can read, and " +
				"the platform notes that reference it, for those who read them. One that doesn't exist is a 404 " +
				"playbook_not_found.",
			Tags:   []string{"Platform playbooks"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *playbookInput) (*platformPlaybookWithNotesOutput, error) {
		p, err := s.Get(ctx, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, "", platformplaybooks.TargetType, p.ID)
		if err != nil {
			return nil, err
		}
		return &platformPlaybookWithNotesOutput{Body: PlatformPlaybookWithNotes{PlatformPlaybook: PlatformPlaybookOf(p),
			Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-platform-playbook",
			Method:      http.MethodPatch,
			Path:        PlaybookPath,
			Summary:     "Update a platform playbook",
			Description: "Changes the fields that the request holds. New content must pass the validation, as on " +
				"create, and adds 1 to the version; content that's the same as the stored one doesn't. Runs keep " +
				"their own copy of the content, so a change never changes a run in flight, or the history. A name " +
				"that another platform playbook has is a 409 playbook_name_taken. A playbook that git manages is a " +
				"409 managed_by_git: change its file in the repository, or detach it first; but for an update of its " +
				"platform_only_variables alone, which aren't in its file.",
			Tags:         []string{"Platform playbooks"},
			Errors:       []int{http.StatusNotFound, http.StatusConflict},
			MaxBodyBytes: playbooksapi.MaxBodyBytes,
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *updateInput) (*playbookOutput, error) {
		p, err := s.Update(ctx, in.PlaybookID, platformplaybooks.Update{
			Name:                  in.Body.Name,
			Description:           in.Body.Description,
			Content:               in.Body.Content,
			PlatformOnlyVariables: in.Body.PlatformOnlyVariables,
		})
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlatformPlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-platform-playbook",
			Method:      http.MethodDelete,
			Path:        PlaybookPath,
			Summary:     "Delete a platform playbook",
			Description: "Deletes the platform playbook. Its runs, in every project, keep their own copy of the " +
				"content, so their history stays as it was. A playbook that git manages, even one whose file is " +
				"gone from git, is a 409 managed_by_git: detach it first. One that any project's jobs run is a 409 " +
				"playbook_has_jobs, whose errors name each job as job.<id>, with its name and its project's.",
			Tags:   []string{"Platform playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *playbookInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.PlaybookID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "detach-platform-playbook",
			Method:      http.MethodPost,
			Path:        DetachPath,
			Summary:     "Detach a platform playbook from git",
			Description: "Detaches a platform playbook that came from git (GIT-02) from the binding of the platform's " +
				"playbooks: it's a normal playbook again, which the API may change and delete, and the binding's " +
				"syncs skip its file until it's attached again. One that's detached already stays so. A playbook " +
				"that didn't come from git, or whose binding was deleted, is a 409 playbook_not_from_git.",
			Tags:   []string{"Platform playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *playbookInput) (*playbookOutput, error) {
		p, err := s.Detach(ctx, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlatformPlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "attach-platform-playbook",
			Method:      http.MethodPost,
			Path:        AttachPath,
			Summary:     "Attach a platform playbook to git again",
			Description: "Attaches a platform playbook that was detached from git to its binding again: git manages " +
				"it from now on, and the binding's next sync, which this asks for, writes its file to it, as a new " +
				"version when the file differs from its content, and marks it missing from git when the file is " +
				"gone. One that git manages already stays so. A playbook that didn't come from git, or whose " +
				"binding was deleted, is a 409 playbook_not_from_git.",
			Tags:   []string{"Platform playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlatformPlaybooksManage),
	}, func(ctx context.Context, in *playbookInput) (*playbookOutput, error) {
		p, err := s.Attach(ctx, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlatformPlaybookOf(p)}, nil
	})
}
