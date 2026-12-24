// Package playbooks is the Ansible playbooks of the projects (DESIGN §6.7,
// §10), which their runs execute (RUN-02), and the static validation that
// they pass before they're saved, and again before each run.
//
// A playbook is one file: a run's workspace holds nothing else. Running one
// is root-equivalent and executes code on the master, so Validate refuses
// the plays and the tasks that target the master, and the keywords and the
// modules that read files the workspace doesn't have. That's defense in
// depth: the uid of each run is the boundary (RUN-01). Validate reports
// every error with its line and its column, and the references to the
// variables of the project and the platform, mylab_vars.NAME, which runs
// resolve (RUN-03).
//
// A playbook's content isn't encrypted: secrets belong in variables.
//
// A project's playbooks may come from git (GIT-02): each *.yml or *.yaml
// file directly in its binding's playbooks/ folder is the playbook named
// after it, which each sync writes, and which can't be changed otherwise
// while git manages it (ErrManagedByGit). Detach makes it a normal playbook
// again, and Attach hands it back to git.
package playbooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/variables"
)

// TargetType is the target type of the audit events about playbooks.
const TargetType = "playbook"

// Playbook is a playbook.
type Playbook struct {
	ID        string
	ProjectID string
	// Name is trimmed, 1 to projects.MaxNameLength characters, and unique
	// in the project.
	Name string
	// Description says what the playbook is for, or is "".
	Description string
	// Content is the playbook, which passed Validate when it was saved.
	Content string
	// ContentHash is the SHA-256 of Content, in lower-case hex.
	ContentHash string
	// Version is 1 at first, and 1 more on each change of Content.
	Version int64
	// VariablesReferenced are the names of the variables that Content
	// references, sorted, each once. They aren't stored: they're read
	// from Content.
	VariablesReferenced []string
	// Git is where git keeps the playbook, or nil for one that didn't come
	// from git, or whose binding was deleted (GIT-02).
	Git       *GitSource
	CreatedAt time.Time
	// CreatedBy is the ID of the user who created the playbook: for one
	// that came from git, its binding's user.
	CreatedBy string
	// UpdatedAt is when the playbook last changed.
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed it.
	UpdatedBy string
}

// ManagedByGit reports whether git manages the playbook: then it changes
// only with its file.
func (p Playbook) ManagedByGit() bool { return p.Git.Managed() }

// GitSource is where git keeps a playbook (GIT-02): a binding's folder
// holds its file. Its pause of auto-deploy is a stack's or a resource's
// (GIT-03), which a playbook never has.
type GitSource = gitops.Source

// GitSourceOf returns where git keeps a playbook whose row has these
// columns, or nil.
func GitSourceOf(bindingID, path, commit, subject *string, detached, missing int64) *GitSource {
	if bindingID == nil {
		return nil
	}
	return &GitSource{
		BindingID: *bindingID, Path: deref(path), Commit: deref(commit), Subject: deref(subject),
		Detached: detached != 0, Missing: missing != 0,
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Summary is a playbook without its content, as List returns them.
type Summary struct {
	ID          string
	ProjectID   string
	Name        string
	Description string
	ContentHash string
	Version     int64
	// ManagedByGit and MissingFromGit are Playbook.Git's.
	ManagedByGit   bool
	MissingFromGit bool
	CreatedAt      time.Time
	CreatedBy      string
	UpdatedAt      time.Time
	UpdatedBy      string
}

// NewPlaybook is what Create needs to create a playbook.
type NewPlaybook struct {
	Name        string
	Description string
	// Content is the playbook, of at most MaxContentBytes, which must pass
	// Validate.
	Content string
}

// Update is a change to a playbook: the fields that are set change, and
// the others stay as they are.
type Update struct {
	Name        *string
	Description *string
	Content     *string
}

// Report is what the validation of a playbook found, for its author: the
// errors and the references that Validate found, and the variables among
// those that neither the project nor the platform has, which are warnings,
// since they may
// be created before the playbook runs.
type Report struct {
	Result
	// Missing are the names of the variables that the playbook references
	// and neither the project nor the platform has, sorted, each once.
	Missing []string
	// Warnings are about the references to the variables of Missing, one
	// for each reference, sorted by their positions: the first
	// MaxProblems.
	Warnings []Problem
}

// The errors about playbooks, besides rbac.ErrProjectNotFound, ErrInvalid
// and the validation errors.
var (
	// ErrNotFound is a playbook that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "playbook_not_found", "the playbook doesn't exist")
	// ErrNameTaken is a name that another playbook of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "playbook_name_taken", "the project has a playbook with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrManagedByGit is a change of a playbook that git manages (GIT-02).
	ErrManagedByGit = apperr.New(apperr.Conflict, CodeManagedByGit,
		"the playbook is managed by git: change its file in the repository, or detach the playbook first")
	// ErrNotFromGit is a detach or an attach of a playbook that no
	// binding's folder holds.
	ErrNotFromGit = apperr.New(apperr.Conflict, CodeNotFromGit,
		"the playbook didn't come from git, or its binding was deleted: there's nothing to detach it from, or attach it to")
)

// The codes of the errors about playbooks and git, which the platform's
// playbooks share.
const (
	CodeManagedByGit = gitops.CodeManagedByGit
	CodeNotFromGit   = "playbook_not_from_git"
)

// playbookErrors translates the errors of the playbooks queries.
var playbookErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"playbooks.project_id, playbooks.name": ErrNameTaken,
	},
}

// Service stores playbooks, and validates them. It's safe for concurrent
// use.
type Service struct {
	db        *store.DB
	rbac      *rbac.Service
	variables *variables.Service
	audit     *audit.Recorder
	now       func() time.Time
	// git reads a binding's folder again for Attach, once FollowGit set it.
	git *gitops.Service
	// guards check each deletion, in its transaction.
	guards []DeleteGuard
}

// DeleteGuard checks, in the transaction that deletes the project's
// playbook with the ID, that nothing keeps it, such as a job that runs it
// (RUN-10): an error refuses the deletion.
type DeleteGuard func(ctx context.Context, q *queries.Queries, projectID, id string) error

// AddDeleteGuard adds g to the guards that every deletion of a playbook
// must pass. It's set up before the service serves.
func (s *Service) AddDeleteGuard(g DeleteGuard) {
	s.guards = append(s.guards, g)
}

// New returns a Service of the playbooks in db, which authorizes with
// roles, looks the variables that playbooks reference up in vars, and
// records its events with recorder.
func New(db *store.DB, roles *rbac.Service, vars *variables.Service, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, variables: vars, audit: recorder, now: time.Now}
}

// List returns up to limit of the playbooks of the project with the ID,
// without their content, in the order of their IDs, from the one after the
// ID after, or from the first when it's "". The caller needs
// playbooks.read in the project.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Summary, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListPlaybooks(ctx, queries.ListPlaybooksParams{
		ProjectID: projectID,
		AfterID:   after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("playbooks: list the playbooks of the project %s: %w", projectID, err)
	}
	summaries := make([]Summary, len(rows))
	for i, row := range rows {
		summaries[i] = Summary{
			ID:             row.ID,
			ProjectID:      row.ProjectID,
			Name:           row.Name,
			Description:    row.Description,
			ContentHash:    row.ContentHash,
			Version:        row.Version,
			ManagedByGit:   row.GitBindingID != nil && row.GitDetached == 0,
			MissingFromGit: row.GitBindingID != nil && row.MissingFromGit != 0,
			CreatedAt:      store.TimeFromDB(row.CreatedAt),
			CreatedBy:      row.CreatedBy,
			UpdatedAt:      store.TimeFromDB(row.UpdatedAt),
			UpdatedBy:      row.UpdatedBy,
		}
	}
	return summaries, nil
}

// Create creates a playbook in the project with the ID, at version 1, and
// returns it. The caller needs playbooks.create in the project. In one
// transaction, it stores the playbook and records playbook.created, with
// its name and its version.
//
// The fields are checked all at once; then, when they pass, the content
// must pass Validate, or it's ErrInvalid, whose details are the errors. A
// reference to a variable that neither the project nor the platform has
// isn't an error:
// the variable may be created before the playbook runs. A name that
// another playbook of the project has is ErrNameTaken.
func (s *Service) Create(ctx context.Context, projectID string, np NewPlaybook) (Playbook, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksCreate, projectID); err != nil {
		return Playbook{}, err
	}
	name, nameErr := projects.NormalizeName(np.Name)
	err := apperr.JoinValidation(nameErr, projects.CheckDescription(np.Description), CheckContent(np.Content))
	if err != nil {
		return Playbook{}, err
	}
	result := Validate(np.Content)
	if err := result.Err(); err != nil {
		return Playbook{}, err
	}

	id := ids.New()
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.Playbook
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.CreatePlaybook(ctx, queries.CreatePlaybookParams{
			ID:          id,
			ProjectID:   projectID,
			Name:        name,
			Description: np.Description,
			Content:     np.Content,
			ContentHash: ContentHash(np.Content),
			CreatedAt:   now,
			CreatedBy:   creator,
			UpdatedAt:   now,
			UpdatedBy:   creator,
		})
		if err != nil {
			return playbookErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlaybookCreated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "version": row.Version},
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("playbooks: create a playbook in the project %s: %w", projectID, err)
	}
	return playbookOf(row, result.Variables()), nil
}

// Get returns the playbook with the ID of the project with the ID, with
// its content. The caller needs playbooks.read in the project. A playbook
// of another project is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Playbook, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksRead, projectID); err != nil {
		return Playbook{}, err
	}
	row, err := s.db.Read().GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Playbook{}, playbookErrors.Translate(err)
	}
	return playbookOf(row, referenced(row.Content)), nil
}

// ForRun returns the playbook with the ID of the project with the ID, with
// its content, for a run to copy (RUN-02). A playbook of another project is
// ErrNotFound. It checks no permission: the caller has checked its own.
func (s *Service) ForRun(ctx context.Context, projectID, id string) (Playbook, error) {
	row, err := s.db.Read().GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Playbook{}, playbookErrors.Translate(err)
	}
	return playbookOf(row, referenced(row.Content)), nil
}

// Update changes the playbook with the ID of the project with the ID, and
// returns it. The caller needs playbooks.update in the project. A playbook
// that git manages is ErrManagedByGit, whatever the update. A change of
// the content increments the version; content that's the same as the
// stored one isn't a change. An update that changes nothing writes
// nothing; another records playbook.updated, with the playbook's name, its
// version and the fields that changed.
//
// The fields are checked all at once; then new content must pass Validate,
// or it's ErrInvalid, as Create says. A name that another playbook of the
// project has is ErrNameTaken.
func (s *Service) Update(ctx context.Context, projectID, id string, upd Update) (Playbook, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksUpdate, projectID); err != nil {
		return Playbook{}, err
	}
	var errs []error
	if upd.Name != nil {
		name, err := projects.NormalizeName(*upd.Name)
		errs = append(errs, err)
		upd.Name = &name
	}
	if upd.Description != nil {
		errs = append(errs, projects.CheckDescription(*upd.Description))
	}
	if upd.Content != nil {
		errs = append(errs, CheckContent(*upd.Content))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Playbook{}, err
	}
	var result Result
	if upd.Content != nil {
		// The content is validated before the transaction, which holds
		// the database's writer.
		if result = Validate(*upd.Content); !result.Valid() {
			return Playbook{}, result.Err()
		}
	}

	updater := request.FromContext(ctx).Principal.ID
	var row queries.Playbook
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: projectID, ID: id}); err != nil {
			return playbookErrors.Translate(err)
		}
		if managed(row) {
			return ErrManagedByGit
		}
		params := queries.UpdatePlaybookParams{
			ProjectID:   projectID,
			ID:          id,
			Name:        row.Name,
			Description: row.Description,
			Content:     row.Content,
			ContentHash: row.ContentHash,
			Version:     row.Version,
			UpdatedAt:   store.TimeToDB(s.now()),
			UpdatedBy:   updater,
		}
		var fields []string
		if upd.Name != nil && *upd.Name != row.Name {
			params.Name = *upd.Name
			fields = append(fields, "name")
		}
		if upd.Description != nil && *upd.Description != row.Description {
			params.Description = *upd.Description
			fields = append(fields, "description")
		}
		if upd.Content != nil && *upd.Content != row.Content {
			params.Content = *upd.Content
			params.ContentHash = ContentHash(*upd.Content)
			params.Version = row.Version + 1
			fields = append(fields, "content")
		}
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdatePlaybook(ctx, params); err != nil {
			return playbookErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlaybookUpdated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "version": row.Version, "fields": fields},
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("playbooks: update the playbook %s: %w", id, err)
	}
	if upd.Content != nil {
		// The new content is the stored content, changed or not.
		return playbookOf(row, result.Variables()), nil
	}
	return playbookOf(row, referenced(row.Content)), nil
}

// Delete deletes the playbook with the ID of the project with the ID. The
// caller needs playbooks.delete in the project. A playbook that git manages
// is ErrManagedByGit, even one whose file is gone: detach it first. The
// guards refuse it too, as a playbook that jobs run (RUN-10). Runs keep
// their own copy of the content (RUN-02), so their history stays as it
// was. In one transaction, it deletes the playbook and records
// playbook.deleted, with the playbook's name and its version.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: projectID, ID: id})
		if err != nil {
			return playbookErrors.Translate(err)
		}
		if managed(old) {
			return ErrManagedByGit
		}
		for _, g := range s.guards {
			if err := g(ctx, q, projectID, id); err != nil {
				return err
			}
		}
		row, err := q.DeletePlaybook(ctx, queries.DeletePlaybookParams{ProjectID: projectID, ID: id})
		if err != nil {
			return playbookErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlaybookDeleted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "version": row.Version},
		})
	})
	if err != nil {
		return fmt.Errorf("playbooks: delete the playbook %s: %w", id, err)
	}
	return nil
}

// Detach detaches the playbook with the ID of the project with the ID from
// git, and returns it: a normal playbook again, which the API may change,
// and whose file its binding skips until it's attached again. The caller
// needs playbooks.update in the project. A playbook that didn't come from
// git is ErrNotFromGit; one that's detached already stays so. In one
// transaction, it detaches the playbook and records playbook.detached.
func (s *Service) Detach(ctx context.Context, projectID, id string) (Playbook, error) {
	return s.setDetached(ctx, projectID, id, true)
}

// Attach attaches the playbook with the ID of the project with the ID to
// git again, and returns it: git manages it from then on, and its binding's
// next sync, which it asks for, reads the binding's whole folder, and writes
// the playbook's file to it, as a new version when it differs. The caller
// needs playbooks.update in the project. A playbook that didn't come from
// git is ErrNotFromGit; one that git manages already stays so. In one
// transaction, it attaches the playbook, asks for the sync, and records
// playbook.attached.
func (s *Service) Attach(ctx context.Context, projectID, id string) (Playbook, error) {
	return s.setDetached(ctx, projectID, id, false)
}

// setDetached detaches the playbook from git, or attaches it again.
func (s *Service) setDetached(ctx context.Context, projectID, id string, detached bool) (Playbook, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksUpdate, projectID); err != nil {
		return Playbook{}, err
	}
	updater := request.FromContext(ctx).Principal.ID
	var row queries.Playbook
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: projectID, ID: id}); err != nil {
			return playbookErrors.Translate(err)
		}
		if row.GitBindingID == nil {
			return ErrNotFromGit
		}
		if (row.GitDetached != 0) == detached {
			return nil
		}
		if row, err = q.SetPlaybookGitDetached(ctx, queries.SetPlaybookGitDetachedParams{
			ProjectID: projectID, ID: id, GitDetached: boolInt(detached), UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: updater,
		}); err != nil {
			return playbookErrors.Translate(err)
		}
		action := audit.PlaybookDetached
		if !detached {
			action = audit.PlaybookAttached
			if s.git != nil {
				if err := s.git.Reread(ctx, q, *row.GitBindingID); err != nil {
					return err
				}
			}
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     action,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details: audit.Details{
				"name": row.Name, "version": row.Version, "binding_id": *row.GitBindingID, "path": deref(row.GitPath),
			},
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("playbooks: detach or attach the playbook %s: %w", id, err)
	}
	return playbookOf(row, referenced(row.Content)), nil
}

// managed reports whether git manages the playbook of the row.
func managed(row queries.Playbook) bool {
	return row.GitBindingID != nil && row.GitDetached == 0
}

// boolInt is b as a column stores it.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Validate validates the content of a playbook for the project with the ID
// as Create would, without saving it, and returns the report: what
// Validate found, and a warning at each reference to a variable that neither
// the project nor the platform has. The caller needs playbooks.read in the project.
// Content longer than MaxContentBytes is a validation error, as for
// Create; invalid content isn't an error, but a report with errors.
func (s *Service) Validate(ctx context.Context, projectID, content string) (Report, error) {
	if err := s.rbac.CheckProject(ctx, rbac.PlaybooksRead, projectID); err != nil {
		return Report{}, err
	}
	if err := CheckContent(content); err != nil {
		return Report{}, err
	}
	result := Validate(content)
	missing, err := s.variables.Missing(ctx, projectID, result.Variables())
	if err != nil {
		return Report{}, fmt.Errorf("playbooks: validate a playbook: %w", err)
	}
	return Report{Result: result, Missing: missing, Warnings: missingWarnings(result.References, missing)}, nil
}

// missingWarnings returns a warning at each of the references to a
// variable of missing, in order: the first MaxProblems.
func missingWarnings(refs []Reference, missing []string) []Problem {
	isMissing := make(map[string]bool, len(missing))
	for _, name := range missing {
		isMissing[name] = true
	}
	var warnings []Problem
	for _, ref := range refs {
		if len(warnings) == MaxProblems {
			break
		}
		if isMissing[ref.Name] {
			warnings = append(warnings, Problem{
				Location: ref.Location(),
				Message: "references the variable " + ref.Name + ", which neither the project nor the platform has: create it " +
					"before running the playbook",
				Line:   ref.Line,
				Column: ref.Column,
			})
		}
	}
	return warnings
}

// CheckContent checks the size of a playbook's content: at most
// MaxContentBytes.
func CheckContent(content string) error {
	if len(content) > MaxContentBytes {
		return apperr.New(apperr.Validation, "validation_failed", "the content is invalid").
			WithDetails(apperr.Detail{
				Location: "body.content",
				Message:  "is longer than " + strconv.Itoa(MaxContentBytes) + " bytes",
			})
	}
	return nil
}

// ContentHash returns the SHA-256 of a playbook's content, in lower-case
// hex.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// referenced returns the names of the variables that the stored content of
// a playbook references, as Result.Variables does. The content passed
// Validate when it was saved; a later version of the validator may find
// errors in it, which RUN-02 reports, but the references are still those.
func referenced(content string) []string {
	return Validate(content).Variables()
}

// playbookOf returns the playbook that a row of the playbooks table
// stores, which references the variables.
func playbookOf(row queries.Playbook, vars []string) Playbook {
	return Playbook{
		ID:                  row.ID,
		ProjectID:           row.ProjectID,
		Name:                row.Name,
		Description:         row.Description,
		Content:             row.Content,
		ContentHash:         row.ContentHash,
		Version:             row.Version,
		VariablesReferenced: vars,
		Git:                 GitSourceOf(row.GitBindingID, row.GitPath, row.GitCommit, row.GitSubject, row.GitDetached, row.MissingFromGit),
		CreatedAt:           store.TimeFromDB(row.CreatedAt),
		CreatedBy:           row.CreatedBy,
		UpdatedAt:           store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:           row.UpdatedBy,
	}
}
