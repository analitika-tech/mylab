// Package platformplaybooks is the platform's Ansible playbooks (DESIGN
// §6.7, RES-06): those that the installation's admins write for every
// project, such as to create VMs at their provider. A run of one is a
// project's, with its servers, and the variables that it can use (package
// playbookruns).
//
// They are what a project's playbooks are (package playbooks), with the same
// limits, versions and validation, but for one thing: their plays and tasks
// may run on the master itself, as localhost. Whoever changes one controls
// code that runs as root on the servers of every project that runs it, and
// that can read the variables that it references there, so only admins may,
// who act as owner in every project already.
//
// A playbook's content isn't encrypted, and every signed-in user may read
// it: secrets belong in variables, the projects' or the platform's.
//
// A playbook declares the platform variables for platform playbooks only that
// it may use, its platform_only_variables (RES-10): such a variable reaches
// only the playbooks that name it, and a playbook that names any takes all
// of its variables from the platform alone, never the project's (the user's
// decision of 2026-12-24). The declaration isn't in the playbook's file: an admin sets
// it, even while git manages the file. A run of a playbook that declares any
// takes the extra vars of whoever starts it as they are, never as templates,
// and none of Ansible's own (package playbookruns).
//
// They may come from git (GIT-02), as a project's do: each *.yml or *.yaml
// file directly in the folder of the platform's playbooks' binding is the
// platform playbook named after it, which can't be changed otherwise while
// git manages it, until it's detached.
package platformplaybooks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/variables"
)

// TargetType is the target type of the audit events about platform
// playbooks.
const TargetType = "platform_playbook"

// MaxPlatformOnlyVariables is the number of names that a playbook's
// platform_only_variables can have.
const MaxPlatformOnlyVariables = 100

// NewPlaybook is what Create needs to create a platform playbook: a
// playbook's fields, and the platform variables that it takes from the
// platform alone.
type NewPlaybook struct {
	Name        string
	Description string
	// Content is the playbook, of at most playbooks.MaxContentBytes, which
	// must pass playbooks.ValidatePlatform.
	Content string
	// PlatformOnlyVariables are the names of the platform variables for
	// platform playbooks only that the playbook may use, in any order
	// (RES-10).
	PlatformOnlyVariables []string
}

// Update is a change to a platform playbook: the fields that are set change,
// and the others stay as they are.
type Update struct {
	Name        *string
	Description *string
	Content     *string
	// PlatformOnlyVariables replace the playbook's, when it's set: an empty
	// list for none.
	PlatformOnlyVariables *[]string
}

// Playbook is a platform playbook.
type Playbook struct {
	ID string
	// Name is trimmed, 1 to projects.MaxNameLength characters, and unique
	// on the platform.
	Name string
	// Description says what the playbook is for, or is "".
	Description string
	// Content is the playbook, which passed playbooks.ValidatePlatform when
	// it was saved.
	Content string
	// ContentHash is the SHA-256 of Content, in lower-case hex.
	ContentHash string
	// Version is 1 at first, and 1 more on each change of Content.
	Version int64
	// VariablesReferenced are the names of the variables that Content
	// references, sorted, each once, and NeedsServers is false when its
	// plays all target localhost alone, the master itself. They aren't
	// stored: they're read from Content.
	VariablesReferenced []string
	NeedsServers        bool
	// PlatformOnlyVariables are the names of the platform variables for
	// platform playbooks only that the playbook may use, sorted, each once,
	// or empty (RES-10): such a variable reaches only the playbooks that name
	// it, and a playbook that names any takes all of its variables from the
	// platform alone, never the project's.
	PlatformOnlyVariables []string
	// Git is where git keeps the playbook, or nil for one that didn't come
	// from git, or whose binding was deleted (GIT-02).
	Git       *playbooks.GitSource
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

// Summary is a platform playbook without its content, as List returns them.
type Summary struct {
	ID          string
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

// The errors about platform playbooks, besides playbooks.ErrInvalid and the
// validation errors.
var (
	// ErrNotFound is a platform playbook that doesn't exist.
	ErrNotFound = apperr.New(apperr.NotFound, "playbook_not_found", "the platform playbook doesn't exist")
	// ErrNameTaken is a name that another platform playbook has.
	ErrNameTaken = apperr.New(apperr.Conflict, "playbook_name_taken", "the platform has a playbook with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrManagedByGit is a change of a platform playbook that git manages
	// (GIT-02).
	ErrManagedByGit = apperr.New(apperr.Conflict, playbooks.CodeManagedByGit,
		"the platform playbook is managed by git: change its file in the repository, or detach the playbook first")
	// ErrNotFromGit is a detach or an attach of a platform playbook that no
	// binding's folder holds.
	ErrNotFromGit = apperr.New(apperr.Conflict, playbooks.CodeNotFromGit,
		"the platform playbook didn't come from git, or its binding was deleted: there's nothing to detach it from, "+
			"or attach it to")
)

// playbookErrors translates the errors of the platform playbooks queries.
var playbookErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"platform_playbooks.name": ErrNameTaken,
	},
}

// Service stores platform playbooks, and validates them. It's safe for
// concurrent use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	audit *audit.Recorder
	now   func() time.Time
	// git reads a binding's folder again for Attach, once FollowGit set it.
	git *gitops.Service
	// guards check each deletion, in its transaction.
	guards []DeleteGuard
}

// DeleteGuard checks, in the transaction that deletes the platform
// playbook with the ID, that nothing keeps it, such as a project's job that
// runs it (RUN-10): an error refuses the deletion.
type DeleteGuard func(ctx context.Context, q *queries.Queries, id string) error

// AddDeleteGuard adds g to the guards that every deletion of a platform
// playbook must pass. It's set up before the service serves.
func (s *Service) AddDeleteGuard(g DeleteGuard) {
	s.guards = append(s.guards, g)
}

// New returns a Service of the platform playbooks in db, which authorizes
// with roles, and records its events with recorder.
func New(db *store.DB, roles *rbac.Service, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, audit: recorder, now: time.Now}
}

// List returns up to limit of the platform playbooks, without their content,
// in the order of their IDs, from the one after the ID after, or from the
// first when it's "". Every signed-in user may read them.
func (s *Service) List(ctx context.Context, after string, limit int) ([]Summary, error) {
	if _, err := s.rbac.Caller(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListPlatformPlaybooks(ctx, queries.ListPlatformPlaybooksParams{
		AfterID:  after,
		RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("platformplaybooks: list the playbooks: %w", err)
	}
	summaries := make([]Summary, len(rows))
	for i, row := range rows {
		summaries[i] = Summary{
			ID:             row.ID,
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

// Create creates a platform playbook, at version 1, and returns it. The
// caller needs platform_playbooks.manage, which only admins hold, as it's
// restricted. In one transaction, it stores the playbook and records
// platform_playbook.created, with its name, its version and its
// platform_only_variables.
//
// The fields are checked all at once; then, when they pass, the content must
// pass playbooks.ValidatePlatform, or it's playbooks.ErrInvalid, whose
// details are the errors. A name that another platform playbook has is
// ErrNameTaken.
func (s *Service) Create(ctx context.Context, np NewPlaybook) (Playbook, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformPlaybooksManage); err != nil {
		return Playbook{}, err
	}
	name, nameErr := projects.NormalizeName(np.Name)
	declared, declaredErr := checkPlatformOnly(np.PlatformOnlyVariables)
	err := apperr.JoinValidation(nameErr, projects.CheckDescription(np.Description), playbooks.CheckContent(np.Content),
		declaredErr)
	if err != nil {
		return Playbook{}, err
	}
	result := playbooks.ValidatePlatform(np.Content)
	if err := result.Err(); err != nil {
		return Playbook{}, err
	}

	id := ids.New()
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.PlatformPlaybook
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.CreatePlatformPlaybook(ctx, queries.CreatePlatformPlaybookParams{
			ID:                    id,
			Name:                  name,
			Description:           np.Description,
			Content:               np.Content,
			ContentHash:           playbooks.ContentHash(np.Content),
			PlatformOnlyVariables: jsonNames(declared),
			CreatedAt:             now,
			CreatedBy:             creator,
			UpdatedAt:             now,
			UpdatedBy:             creator,
		})
		if err != nil {
			return playbookErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlatformPlaybookCreated,
			TargetType: TargetType,
			TargetID:   id,
			Details:    createdDetails(row, declared),
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("platformplaybooks: create a playbook: %w", err)
	}
	return playbookOf(row, result), nil
}

// Get returns the platform playbook with the ID, with its content. Every
// signed-in user may read it.
func (s *Service) Get(ctx context.Context, id string) (Playbook, error) {
	if _, err := s.rbac.Caller(ctx); err != nil {
		return Playbook{}, err
	}
	return s.ForRun(ctx, id)
}

// ForRun returns the platform playbook with the ID, with its content, for a
// run to copy. It checks no permission: the caller has checked its own.
func (s *Service) ForRun(ctx context.Context, id string) (Playbook, error) {
	row, err := s.db.Read().GetPlatformPlaybook(ctx, id)
	if err != nil {
		return Playbook{}, playbookErrors.Translate(err)
	}
	return playbookOf(row, playbooks.ValidatePlatform(row.Content)), nil
}

// Update changes the platform playbook with the ID, and returns it. The
// caller needs platform_playbooks.manage. A playbook that git manages is
// ErrManagedByGit, unless the update changes its platform_only_variables
// alone, which aren't in its file. A change of the content increments the
// version; content that's the same as the stored one isn't a change. An
// update that changes nothing writes nothing; another records
// platform_playbook.updated, with the playbook's name, its version, the
// fields that changed, and its platform_only_variables when they're among
// them. Runs keep their own copy of the content, and resolve their variables
// when they start.
//
// The fields are checked all at once; then new content must pass
// playbooks.ValidatePlatform, as Create says. A name that another platform
// playbook has is ErrNameTaken.
func (s *Service) Update(ctx context.Context, id string, upd Update) (Playbook, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformPlaybooksManage); err != nil {
		return Playbook{}, err
	}
	var errs []error
	var declared []string
	if upd.PlatformOnlyVariables != nil {
		var err error
		declared, err = checkPlatformOnly(*upd.PlatformOnlyVariables)
		errs = append(errs, err)
	}
	if upd.Name != nil {
		name, err := projects.NormalizeName(*upd.Name)
		errs = append(errs, err)
		upd.Name = &name
	}
	if upd.Description != nil {
		errs = append(errs, projects.CheckDescription(*upd.Description))
	}
	if upd.Content != nil {
		errs = append(errs, playbooks.CheckContent(*upd.Content))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Playbook{}, err
	}
	var result playbooks.Result
	if upd.Content != nil {
		// The content is validated before the transaction, which holds the
		// database's writer.
		if result = playbooks.ValidatePlatform(*upd.Content); !result.Valid() {
			return Playbook{}, result.Err()
		}
	}

	updater := request.FromContext(ctx).Principal.ID
	var row queries.PlatformPlaybook
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetPlatformPlaybook(ctx, id); err != nil {
			return playbookErrors.Translate(err)
		}
		// The declaration isn't in the file, so it changes while git
		// manages the playbook too.
		if managed(row) && (upd.Name != nil || upd.Description != nil || upd.Content != nil) {
			return ErrManagedByGit
		}
		params := queries.UpdatePlatformPlaybookParams{
			ID:                    id,
			Name:                  row.Name,
			Description:           row.Description,
			Content:               row.Content,
			ContentHash:           row.ContentHash,
			Version:               row.Version,
			PlatformOnlyVariables: row.PlatformOnlyVariables,
			UpdatedAt:             store.TimeToDB(s.now()),
			UpdatedBy:             updater,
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
			params.ContentHash = playbooks.ContentHash(*upd.Content)
			params.Version = row.Version + 1
			fields = append(fields, "content")
		}
		details := audit.Details{"name": row.Name}
		if upd.PlatformOnlyVariables != nil && jsonNames(declared) != row.PlatformOnlyVariables {
			params.PlatformOnlyVariables = jsonNames(declared)
			fields = append(fields, "platform_only_variables")
			details["platform_only_variables"] = append([]string{}, declared...)
		}
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdatePlatformPlaybook(ctx, params); err != nil {
			return playbookErrors.Translate(err)
		}
		details["name"], details["version"], details["fields"] = row.Name, row.Version, fields
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlatformPlaybookUpdated,
			TargetType: TargetType,
			TargetID:   id,
			Details:    details,
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("platformplaybooks: update the playbook %s: %w", id, err)
	}
	if upd.Content == nil {
		result = playbooks.ValidatePlatform(row.Content)
	}
	// Otherwise the new content is the stored content, changed or not.
	return playbookOf(row, result), nil
}

// Delete deletes the platform playbook with the ID. The caller needs
// platform_playbooks.manage. A playbook that git manages is
// ErrManagedByGit, even one whose file is gone: detach it first. The guards
// refuse it too, as a platform playbook that a project's jobs run (RUN-10).
// Its runs, in every project, keep their own copy of it, so their history
// stays as it was. In one transaction, it deletes the playbook and records
// platform_playbook.deleted, with the playbook's name and its version.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformPlaybooksManage); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetPlatformPlaybook(ctx, id)
		if err != nil {
			return playbookErrors.Translate(err)
		}
		if managed(old) {
			return ErrManagedByGit
		}
		for _, g := range s.guards {
			if err := g(ctx, q, id); err != nil {
				return err
			}
		}
		row, err := q.DeletePlatformPlaybook(ctx, id)
		if err != nil {
			return playbookErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.PlatformPlaybookDeleted,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "version": row.Version},
		})
	})
	if err != nil {
		return fmt.Errorf("platformplaybooks: delete the playbook %s: %w", id, err)
	}
	return nil
}

// Detach detaches the platform playbook with the ID from git, and returns
// it: a normal playbook again, which the API may change, and whose file its
// binding skips until it's attached again. The caller needs
// platform_playbooks.manage. A playbook that didn't come from git is
// ErrNotFromGit; one that's detached already stays so. In one transaction,
// it detaches the playbook and records platform_playbook.detached.
func (s *Service) Detach(ctx context.Context, id string) (Playbook, error) {
	return s.setDetached(ctx, id, true)
}

// Attach attaches the platform playbook with the ID to git again, and
// returns it: git manages it from then on, and its binding's next sync,
// which it asks for, reads the binding's whole folder, and writes the
// playbook's file to it, as a new version when it differs. The caller needs
// platform_playbooks.manage. A playbook that didn't come from git is
// ErrNotFromGit; one that git manages already stays so. In one
// transaction, it attaches the playbook, asks for the sync, and records
// platform_playbook.attached.
func (s *Service) Attach(ctx context.Context, id string) (Playbook, error) {
	return s.setDetached(ctx, id, false)
}

// setDetached detaches the platform playbook from git, or attaches it
// again.
func (s *Service) setDetached(ctx context.Context, id string, detached bool) (Playbook, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformPlaybooksManage); err != nil {
		return Playbook{}, err
	}
	updater := request.FromContext(ctx).Principal.ID
	var row queries.PlatformPlaybook
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetPlatformPlaybook(ctx, id); err != nil {
			return playbookErrors.Translate(err)
		}
		if row.GitBindingID == nil {
			return ErrNotFromGit
		}
		if (row.GitDetached != 0) == detached {
			return nil
		}
		var flag int64
		if detached {
			flag = 1
		}
		if row, err = q.SetPlatformPlaybookGitDetached(ctx, queries.SetPlatformPlaybookGitDetachedParams{
			ID: id, GitDetached: flag, UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: updater,
		}); err != nil {
			return playbookErrors.Translate(err)
		}
		action := audit.PlatformPlaybookDetached
		if !detached {
			action = audit.PlatformPlaybookAttached
			if s.git != nil {
				if err := s.git.Reread(ctx, q, *row.GitBindingID); err != nil {
					return err
				}
			}
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     action,
			TargetType: TargetType,
			TargetID:   id,
			Details: audit.Details{
				"name": row.Name, "version": row.Version, "binding_id": *row.GitBindingID, "path": deref(row.GitPath),
			},
		})
	})
	if err != nil {
		return Playbook{}, fmt.Errorf("platformplaybooks: detach or attach the playbook %s: %w", id, err)
	}
	return playbookOf(row, playbooks.ValidatePlatform(row.Content)), nil
}

// managed reports whether git manages the platform playbook of the row.
func managed(row queries.PlatformPlaybook) bool {
	return row.GitBindingID != nil && row.GitDetached == 0
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Validate validates the content of a platform playbook as Create would,
// without saving it, and returns what it found. The caller needs
// platform_playbooks.manage. Content longer than playbooks.MaxContentBytes
// is a validation error, as for Create; invalid content isn't an error, but
// a result with errors. No project is known, so whether the variables exist
// isn't either: a run checks them.
func (s *Service) Validate(ctx context.Context, content string) (playbooks.Result, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformPlaybooksManage); err != nil {
		return playbooks.Result{}, err
	}
	if err := playbooks.CheckContent(content); err != nil {
		return playbooks.Result{}, err
	}
	return playbooks.ValidatePlatform(content), nil
}

// createdDetails returns the details of platform_playbook.created about the
// playbook that row stores: its name, its version, and the names that it
// declares, if any.
func createdDetails(row queries.PlatformPlaybook, declared []string) audit.Details {
	details := audit.Details{"name": row.Name, "version": row.Version}
	if len(declared) > 0 {
		details["platform_only_variables"] = declared
	}
	return details
}

// checkPlatformOnly checks a playbook's platform_only_variables, and
// returns them sorted, each once: at most MaxPlatformOnlyVariables names,
// each a variable's, as NamePattern has it, and not reserved, each problem at
// its location.
func checkPlatformOnly(names []string) ([]string, error) {
	var bad []apperr.Detail
	if len(names) > MaxPlatformOnlyVariables {
		bad = append(bad, apperr.Detail{Location: "body.platform_only_variables",
			Message: "has more than " + strconv.Itoa(MaxPlatformOnlyVariables) + " names"})
	}
	for i, name := range names {
		if !variables.ValidName(name) || variables.Reserved(name) {
			bad = append(bad, apperr.Detail{Location: "body.platform_only_variables[" + strconv.Itoa(i) + "]",
				Message: "isn't a variable's name: 1 to 128 upper-case letters, digits and underscores, not starting " +
					"with a digit, and not reserved"})
		}
	}
	if bad != nil {
		return nil, apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(bad...)
	}
	return slices.Compact(slices.Sorted(slices.Values(names))), nil
}

// jsonNames returns the names, which checkPlatformOnly returned, as the
// platform_only_variables column holds them.
func jsonNames(names []string) string {
	b, err := json.Marshal(append([]string{}, names...))
	if err != nil {
		panic(err) // Strings always marshal.
	}
	return string(b)
}

// namesOf returns the names that the platform_only_variables column holds,
// which its check keeps to a JSON array: of strings, as the master writes
// it; nil for none.
func namesOf(column string) []string {
	var names []string
	if err := json.Unmarshal([]byte(column), &names); err != nil || len(names) == 0 {
		// The master writes the column alone, as jsonNames does: a value
		// that isn't one is no declaration.
		return nil
	}
	return names
}

// playbookOf returns the playbook that a row of the platform_playbooks table
// stores, in whose content the validation found r. The content passed when
// it was saved; a later version of the validator may find errors in it,
// which its runs report, but the references are still those.
func playbookOf(row queries.PlatformPlaybook, r playbooks.Result) Playbook {
	return Playbook{
		ID:                    row.ID,
		Name:                  row.Name,
		Description:           row.Description,
		Content:               row.Content,
		ContentHash:           row.ContentHash,
		Version:               row.Version,
		VariablesReferenced:   r.Variables(),
		NeedsServers:          r.NeedsServers,
		PlatformOnlyVariables: namesOf(row.PlatformOnlyVariables),
		Git:                   gitSourceOf(row),
		CreatedAt:             store.TimeFromDB(row.CreatedAt),
		CreatedBy:             row.CreatedBy,
		UpdatedAt:             store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:             row.UpdatedBy,
	}
}

// gitSourceOf returns where git keeps the platform playbook of the row, or
// nil.
func gitSourceOf(row queries.PlatformPlaybook) *playbooks.GitSource {
	return playbooks.GitSourceOf(row.GitBindingID, row.GitPath, row.GitCommit, row.GitSubject, row.GitDetached, row.MissingFromGit)
}
