// Package playbooksapi is the HTTP API of the playbooks of the projects
// (DESIGN §5, §6.7, §10): their operations, which package playbooks serves,
// the validation of a playbook without saving it, and the detach and attach
// of a playbook that came from git (GIT-02).
package playbooksapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	// PlaybooksPath is the path of a project's playbooks.
	PlaybooksPath = api.ProjectPath + "/playbooks"
	// ValidatePath is the path of the validation of a playbook that isn't
	// saved.
	ValidatePath = PlaybooksPath + "/validate"
	// PlaybookPath is the path of a playbook of a project.
	PlaybookPath = PlaybooksPath + "/{playbook_id}"
	// DetachPath and AttachPath are the paths of a playbook's detach from
	// git, and of its attach again.
	DetachPath = PlaybookPath + "/detach"
	AttachPath = PlaybookPath + "/attach"
)

// MaxBodyBytes is the size limit of the bodies of the operations that take
// a playbook (DESIGN §5): twice the size of the largest content, which
// JSON's escapes make longer.
const MaxBodyBytes = 2 << 20

// Playbook is a playbook as the API shows it.
type Playbook struct {
	ID                  string                    `json:"id" doc:"The playbook's ID."`
	Name                string                    `json:"name" doc:"The playbook's name, 1 to 100 characters, unique in the project."`
	Description         string                    `json:"description" doc:"What the playbook is for, in markdown, up to 10,000 characters: empty for none."`
	Content             string                    `json:"content" doc:"The playbook: one YAML document, a list of plays, of up to 1 MiB, which passed the master's validation when it was saved. It isn't encrypted: secrets belong in variables, the project's or the platform's, which the playbook references as mylab_vars.NAME." example:"- hosts: managers\n  tasks:\n    - ansible.builtin.ping:\n"`
	ContentHash         string                    `json:"content_hash" doc:"The SHA-256 of the content, in lower-case hex." example:"0d9e9e4b4f1d9ebf3a8e0c5b2f1a4c7d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b"`
	Version             int64                     `json:"version" doc:"1 at first, and 1 more on each change of the content." example:"1"`
	VariablesReferenced []string                  `json:"variables_referenced" nullable:"false" doc:"The names of the variables that the content references, sorted, each once. The master reads them from the content, and doesn't check that the project or the platform has them: a run of the playbook fails while neither does." example:"[\"DB_PASSWORD\"]"`
	ManagedByGit        bool                      `json:"managed_by_git" doc:"Whether git manages the playbook: its file is in its binding's folder, and it isn't detached. Each sync of the binding writes the file to it, and a change or a deletion through the API is a 409 managed_by_git: change the file in the repository, or detach the playbook first."`
	MissingFromGit      bool                      `json:"missing_from_git" doc:"Whether its file is gone from git. Nothing is deleted: the playbook stays as it was."`
	Git                 api.Nullable[PlaybookGit] `json:"git" doc:"Where git keeps the playbook, and the commit that its content came from; null for a playbook that didn't come from git, or whose binding was deleted."`
	CreatedAt           time.Time                 `json:"created_at" doc:"When the playbook was created."`
	CreatedBy           string                    `json:"created_by" doc:"The ID of the user who created the playbook: for one that came from git, its binding's user, on whose behalf the binding acts."`
	UpdatedAt           time.Time                 `json:"updated_at" doc:"When the playbook last changed."`
	UpdatedBy           string                    `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// PlaybookGit is where git keeps a playbook (GIT-02).
type PlaybookGit struct {
	BindingID string `json:"binding_id" doc:"The ID of the binding whose folder holds the playbook's file."`
	Path      string `json:"path" doc:"The file, from the repository's root." example:"projects/web/playbooks/node-setup.yml"`
	Commit    string `json:"commit" doc:"The commit of the last sync that wrote the playbook's content, or adopted it." example:"9fceb02d0ae598e95dc970b74767f19372d61af8"`
	Subject   string `json:"subject" doc:"The first line of that commit's message." example:"Install the monitoring agent"`
	Detached  bool   `json:"detached" doc:"Whether a user detached the playbook from git: it's a normal playbook then, whose file the binding skips until it's attached again."`
}

// PlaybookGitOf returns g as the API shows it: null for nil.
func PlaybookGitOf(g *playbooks.GitSource) api.Nullable[PlaybookGit] {
	if g == nil {
		return api.Nullable[PlaybookGit]{}
	}
	return api.NullableOf(PlaybookGit{BindingID: g.BindingID, Path: g.Path, Commit: g.Commit, Subject: g.Subject, Detached: g.Detached})
}

// PlaybookOf returns p as the API shows it.
func PlaybookOf(p playbooks.Playbook) Playbook {
	return Playbook{
		ID:                  p.ID,
		Name:                p.Name,
		Description:         p.Description,
		Content:             p.Content,
		ContentHash:         p.ContentHash,
		Version:             p.Version,
		VariablesReferenced: nonNil(p.VariablesReferenced),
		ManagedByGit:        p.ManagedByGit(),
		MissingFromGit:      p.Git != nil && p.Git.Missing,
		Git:                 PlaybookGitOf(p.Git),
		CreatedAt:           p.CreatedAt.UTC(),
		CreatedBy:           p.CreatedBy,
		UpdatedAt:           p.UpdatedAt.UTC(),
		UpdatedBy:           p.UpdatedBy,
	}
}

// PlaybookSummary is a playbook as lists show it: without its content.
type PlaybookSummary struct {
	ID             string    `json:"id" doc:"The playbook's ID."`
	Name           string    `json:"name" doc:"The playbook's name, 1 to 100 characters, unique in the project."`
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

// PlaybookSummaryOf returns s as the API shows it.
func PlaybookSummaryOf(s playbooks.Summary) PlaybookSummary {
	return PlaybookSummary{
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

// PlaybookProblem is an error or a warning about a playbook, at its
// position.
type PlaybookProblem struct {
	Location string `json:"location" doc:"Where the problem is: content, the playbook, then the indices of the lists and the keys of the mappings down to it. A key that isn't an identifier is quoted in brackets, such as content[0].tasks[1][\"ansible.builtin.include_tasks\"]." example:"content[0].tasks[2].delegate_to"`
	Message  string `json:"message" doc:"What the problem is, for people." example:"delegates to localhost, which is the master itself: tasks run only on the project's servers"`
	Line     int    `json:"line" minimum:"1" doc:"The line of the problem, counting from 1." example:"12"`
	Column   int    `json:"column" minimum:"1" doc:"The column of the problem in its line, counting characters from 1: a tab is one." example:"20"`
}

// PlaybookValidation is what the validation of a playbook found.
type PlaybookValidation struct {
	Valid               bool              `json:"valid" doc:"Whether the playbook has no errors, and so could be saved."`
	Errors              []PlaybookProblem `json:"errors" nullable:"false" doc:"The errors, sorted by their positions: the first 1000 that the validation found. Saving a playbook with any is a 422 playbook_invalid."`
	Warnings            []PlaybookProblem `json:"warnings" nullable:"false" doc:"The warnings, sorted by their positions: one at each reference to a variable that neither the project nor the platform has, the first 1000. They don't keep the playbook from being saved, since the variables may be created later, but its runs fail until one of the two has them."`
	VariablesReferenced []string          `json:"variables_referenced" nullable:"false" doc:"The names of the variables that the playbook references, sorted, each once." example:"[\"DB_PASSWORD\",\"DB_USER\"]"`
	VariablesMissing    []string          `json:"variables_missing" nullable:"false" doc:"The names, among variables_referenced, that no variable of the project or the platform has, sorted." example:"[\"DB_USER\"]"`
}

// PlaybookValidationOf returns r as the API shows it.
func PlaybookValidationOf(r playbooks.Report) PlaybookValidation {
	return PlaybookValidation{
		Valid:               r.Valid(),
		Errors:              ProblemsOf(r.Errors),
		Warnings:            ProblemsOf(r.Warnings),
		VariablesReferenced: nonNil(r.Variables()),
		VariablesMissing:    nonNil(r.Missing),
	}
}

// ProblemsOf returns problems as the API shows them.
func ProblemsOf(problems []playbooks.Problem) []PlaybookProblem {
	shown := make([]PlaybookProblem, len(problems))
	for i, p := range problems {
		shown[i] = PlaybookProblem{Location: p.Location, Message: p.Message, Line: p.Line, Column: p.Column}
	}
	return shown
}

// nonNil returns s, or an empty slice when it's nil, which JSON shows as
// [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// CreatePlaybookRequest is the body of POST
// /api/v1/projects/{project_id}/playbooks.
type CreatePlaybookRequest struct {
	Name        string `json:"name" doc:"The playbook's name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"Init swarm managers"`
	Description string `json:"description,omitempty" required:"false" doc:"What the playbook is for, in markdown, up to 10,000 characters."`
	Content     string `json:"content" doc:"The playbook: one YAML document, a list of plays, of up to 1 MiB (1,048,576 bytes), which must pass the master's validation. It isn't encrypted: secrets belong in variables, the project's or the platform's, which the playbook references as mylab_vars.NAME." example:"- hosts: managers\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GREETING }}\"\n"`
}

// UpdatePlaybookRequest is the body of PATCH
// /api/v1/projects/{project_id}/playbooks/{playbook_id}: the fields that it
// holds change, and the others stay as they are.
type UpdatePlaybookRequest struct {
	Name        *string `json:"name,omitempty" required:"false" doc:"The new name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"Init swarm managers"`
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	Content     *string `json:"content,omitempty" required:"false" doc:"The new playbook, as on create. Content other than the stored one adds 1 to the version." example:"- hosts: managers\n  tasks:\n    - ansible.builtin.ping:\n"`
}

// ValidatePlaybookRequest is the body of POST
// /api/v1/projects/{project_id}/playbooks/validate.
type ValidatePlaybookRequest struct {
	Content string `json:"content" doc:"The playbook to validate, of up to 1 MiB (1,048,576 bytes)." example:"- hosts: managers\n  tasks:\n    - ansible.builtin.debug:\n        msg: \"{{ mylab_vars.GREETING }}\"\n"`
}

type listPlaybooksInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listPlaybooksOutput struct {
	Body api.Page[PlaybookSummary]
}

type createPlaybookInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreatePlaybookRequest
}

type validateInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      ValidatePlaybookRequest
}

type playbookInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	PlaybookID string `path:"playbook_id" doc:"The playbook's ID."`
}

type updatePlaybookInput struct {
	ProjectID  string `path:"project_id" doc:"The project's ID."`
	PlaybookID string `path:"playbook_id" doc:"The playbook's ID."`
	Body       UpdatePlaybookRequest
}

type playbookOutput struct {
	Body Playbook
}

// PlaybookWithNotes is a playbook as its get shows it: with the notes that reference it (NOTE-03).
type PlaybookWithNotes struct {
	Playbook
	api.Notes
}

type playbookWithNotesOutput struct {
	Body PlaybookWithNotes
}

type validateOutput struct {
	Body PlaybookValidation
}

// validationDoc describes the validation of playbooks.
const validationDoc = "The master validates a playbook as it's saved, and again before each run. A playbook is one " +
	"YAML document: a list of plays, each with hosts. Running one executes code on the master's host, so no play " +
	"may target the master itself, as localhost, 127.0.0.1 or ::1, alone, in a list or in a pattern, and nothing " +
	"may run there: no local connection, as the connection keyword or as the variable ansible_connection, no " +
	"delegate_to one of those names, and no local_action. A run has no terminal, and no file but the playbook, so " +
	"vars_prompt, vars_files, import_playbook, include_tasks, import_tasks, include_vars and include are errors " +
	"too: inline what they'd read. Anchors, aliases and merge keys count, and tags don't hide a value; templates, " +
	"whose values only a run knows, aren't checked, nor is the part of a host pattern that has one. A playbook " +
	"references the variables of the project and the platform as " +
	"mylab_vars.NAME, mylab_vars['NAME'] or mylab_vars[\"NAME\"]: any other use of mylab_vars, such as a dynamic " +
	"key, a filter on the whole map or a loop over it, is an error, in any string, keys included, but those tagged " +
	"!unsafe, which Ansible doesn't template. Each error has its line and its column, which count characters from " +
	"1, a tab as one: the first 1000 are reported."

// RegisterPlaybooks registers on a the operations of the playbooks of the
// projects, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterPlaybooks(a *api.API, s *playbooks.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-playbooks",
			Method:      http.MethodGet,
			Path:        PlaybooksPath,
			Summary:     "List a project's playbooks",
			Description: "Lists the project's playbooks, in the order of their IDs, without their content.",
			Tags:        []string{"Playbooks"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlaybooksRead),
	}, func(ctx context.Context, in *listPlaybooksInput) (*listPlaybooksOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]PlaybookSummary, len(list))
		for i, p := range list {
			items[i] = PlaybookSummaryOf(p)
		}
		return &listPlaybooksOutput{
			Body: api.NewPage(items, in.Limit, func(p PlaybookSummary) string { return p.ID }),
		}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-playbook",
			Method:      http.MethodPost,
			Path:        PlaybooksPath,
			Summary:     "Create a playbook",
			Description: "Saves an Ansible playbook, at version 1, once it passes the validation: a playbook " +
				"with errors is a 422 playbook_invalid, whose errors are the validation's, each with its location " +
				"in the playbook, its line and its column. A reference to a variable that neither the " +
				"project nor the platform has isn't an error: POST .../playbooks/validate warns about it. A name that " +
				"another playbook of the project has is a 409 playbook_name_taken. " + validationDoc,
			Tags:          []string{"Playbooks"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusCreated,
			MaxBodyBytes:  MaxBodyBytes,
		},
		Permission: string(rbac.PlaybooksCreate),
	}, func(ctx context.Context, in *createPlaybookInput) (*playbookOutput, error) {
		p, err := s.Create(ctx, in.ProjectID, playbooks.NewPlaybook{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Content:     in.Body.Content,
		})
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "validate-playbook",
			Method:      http.MethodPost,
			Path:        ValidatePath,
			Summary:     "Validate a playbook",
			Description: "Validates a playbook as saving it would, without saving it, and returns what the " +
				"validation found: a playbook with errors is still a 200, whose valid is false. It warns at each " +
				"reference to a variable that neither the project nor the platform has. " + validationDoc,
			Tags:         []string{"Playbooks"},
			Errors:       []int{http.StatusNotFound},
			MaxBodyBytes: MaxBodyBytes,
		},
		Permission: string(rbac.PlaybooksRead),
	}, func(ctx context.Context, in *validateInput) (*validateOutput, error) {
		r, err := s.Validate(ctx, in.ProjectID, in.Body.Content)
		if err != nil {
			return nil, err
		}
		return &validateOutput{Body: PlaybookValidationOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-playbook",
			Method:      http.MethodGet,
			Path:        PlaybookPath,
			Summary:     "Get a playbook",
			Description: "Returns the playbook, with its content, and the notes that reference it. A playbook of " +
				"another project is a 404 playbook_not_found, as is one that doesn't exist.",
			Tags:   []string{"Playbooks"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.PlaybooksRead),
	}, func(ctx context.Context, in *playbookInput) (*playbookWithNotesOutput, error) {
		p, err := s.Get(ctx, in.ProjectID, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, playbooks.TargetType, p.ID)
		if err != nil {
			return nil, err
		}
		return &playbookWithNotesOutput{Body: PlaybookWithNotes{Playbook: PlaybookOf(p), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-playbook",
			Method:      http.MethodPatch,
			Path:        PlaybookPath,
			Summary:     "Update a playbook",
			Description: "Changes the fields that the request holds. New content must pass the validation, as on " +
				"create, and adds 1 to the version; content that's the same as the stored one doesn't. Runs keep " +
				"their own copy of the content, so a change never changes their history. A name that another " +
				"playbook of the project has is a 409 playbook_name_taken. A playbook that git manages is a 409 " +
				"managed_by_git: change its file in the repository, or detach it first.",
			Tags:         []string{"Playbooks"},
			Errors:       []int{http.StatusNotFound, http.StatusConflict},
			MaxBodyBytes: MaxBodyBytes,
		},
		Permission: string(rbac.PlaybooksUpdate),
	}, func(ctx context.Context, in *updatePlaybookInput) (*playbookOutput, error) {
		p, err := s.Update(ctx, in.ProjectID, in.PlaybookID, playbooks.Update{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Content:     in.Body.Content,
		})
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-playbook",
			Method:      http.MethodDelete,
			Path:        PlaybookPath,
			Summary:     "Delete a playbook",
			Description: "Deletes the playbook. Runs keep their own copy of the content, so their history stays " +
				"as it was. A playbook that git manages, even one whose file is gone from git, is a 409 " +
				"managed_by_git: detach it first. One that the project's jobs run is a 409 playbook_has_jobs, whose " +
				"errors name each job as job.<id>, with its name: delete them, or change their playbook, first.",
			Tags:   []string{"Playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlaybooksDelete),
	}, func(ctx context.Context, in *playbookInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.PlaybookID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "detach-playbook",
			Method:      http.MethodPost,
			Path:        DetachPath,
			Summary:     "Detach a playbook from git",
			Description: "Detaches a playbook that came from git (GIT-02) from its binding: it's a normal playbook " +
				"again, which the API may change and delete, and the binding's syncs skip its file until it's " +
				"attached again. One that's detached already stays so. A playbook that didn't come from git, or " +
				"whose binding was deleted, is a 409 playbook_not_from_git.",
			Tags:   []string{"Playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlaybooksUpdate),
	}, func(ctx context.Context, in *playbookInput) (*playbookOutput, error) {
		p, err := s.Detach(ctx, in.ProjectID, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlaybookOf(p)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "attach-playbook",
			Method:      http.MethodPost,
			Path:        AttachPath,
			Summary:     "Attach a playbook to git again",
			Description: "Attaches a playbook that was detached from git to its binding again: git manages it from " +
				"now on, and the binding's next sync, which this asks for, writes its file to it, as a new version " +
				"when the file differs from its content, and marks it missing from git when the file is gone. One " +
				"that git manages already stays so. A playbook that didn't come from git, or whose binding was " +
				"deleted, is a 409 playbook_not_from_git.",
			Tags:   []string{"Playbooks"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.PlaybooksUpdate),
	}, func(ctx context.Context, in *playbookInput) (*playbookOutput, error) {
		p, err := s.Attach(ctx, in.ProjectID, in.PlaybookID)
		if err != nil {
			return nil, err
		}
		return &playbookOutput{Body: PlaybookOf(p)}, nil
	})
}
