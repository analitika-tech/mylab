// Package platformvariables is the platform's environment variables (DESIGN
// §10, RES-07): those that the installation's admins define once for every
// project, such as an SMTP host or a provider's API token. A project uses
// one wherever its own variables work, unless it has its own with the same
// name, which wins.
//
// A variable's scope says who uses it (RES-10): every project, the default,
// or the platform playbooks alone that name it, such as a provider's token
// that only the platform playbook that creates VMs may use. A variable of
// the platform playbooks doesn't exist for a project: no project's own
// playbook, stack, Kubernetes resource or server command resolves it, no
// project lists it, and no project's variable of the same name replaces it
// in the runs of the platform playbooks that name it.
//
// They are what a project's variables are (package variables), with the same
// rules, versions and secret flag, but sealed with the platform's DEK. This
// package stores them; package variables looks them up for the runs and the
// deploys of the projects, and masks the secret ones in their output.
//
// Whoever changes one changes what the next run or deploy does in every
// project that uses it, so only admins may, who act as owner in every
// project already. In a project, the holders of variables.read see those of
// every project.
package platformvariables

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TargetType is the target type of the audit events about platform
// variables.
const TargetType = "platform_variable"

// MaxVariables is the number of variables that the platform can have.
const MaxVariables = 1000

// NewVariable is what Create needs to create a platform variable: a
// variable's fields, and its scope, EveryProject when it's "".
type NewVariable struct {
	variables.NewVariable
	Scope variables.PlatformScope
}

// Update is a change to a platform variable: a variable's, and its scope,
// which changes when it's set.
type Update struct {
	variables.Update
	Scope *variables.PlatformScope
}

// InProject is a platform variable as a project sees it.
type InProject struct {
	variables.Variable
	// Overridden is whether the project has its own variable with the same
	// name, which its runs and deploys get instead.
	Overridden bool
}

// The errors about platform variables, besides those of package variables
// about the fields.
var (
	// ErrNotFound is a platform variable that doesn't exist.
	ErrNotFound = apperr.New(apperr.NotFound, "variable_not_found", "the platform variable doesn't exist")
	// ErrNameTaken is a name that another platform variable has.
	ErrNameTaken = apperr.New(apperr.Conflict, "variable_name_taken", "the platform has a variable with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrLimitReached is a variable more than the platform can have.
	ErrLimitReached = apperr.New(apperr.Validation, "variable_limit_reached",
		"the platform has "+strconv.Itoa(MaxVariables)+" variables, the most that it can have")
)

// variableErrors translates the errors of the platform variables queries.
var variableErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"platform_variables.name": ErrNameTaken,
	},
}

// Service stores platform variables. It's safe for concurrent use.
type Service struct {
	db        *store.DB
	rbac      *rbac.Service
	keyring   *encryption.Keyring
	audit     *audit.Recorder
	variables *variables.Service
	now       func() time.Time

	// updates serializes the updates, as variables.Service does: what Update
	// reads of a variable before its transaction is still what the
	// transaction changes.
	updates sync.Mutex
}

// New returns a Service of the platform variables in db, which authorizes
// with roles, seals the values with the platform's DEK in keyring, records
// its events with recorder, and has vars drop the mask sets of the projects
// once a change commits.
func New(db *store.DB, roles *rbac.Service, keyring *encryption.Keyring, recorder *audit.Recorder,
	vars *variables.Service,
) *Service {
	return &Service{db: db, rbac: roles, keyring: keyring, audit: recorder, variables: vars, now: time.Now}
}

// List returns up to limit of the platform variables, in the order of their
// names, from the one after the name after, or from the first when it's "".
// The caller needs platform_variables.manage, which only admins hold, as
// it's restricted. With values, those that aren't secret come with theirs.
func (s *Service) List(ctx context.Context, after string, limit int, values bool) ([]variables.Variable, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformVariablesManage); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListPlatformVariables(ctx, queries.ListPlatformVariablesParams{
		AfterName: after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("platformvariables: list the variables: %w", err)
	}
	list := make([]variables.Variable, len(rows))
	for i, row := range rows {
		if list[i], err = s.variableOf(ctx, row, values); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// ListInProject returns the platform variables that every project may use,
// as List does, as the project with the ID sees them: each with whether the
// project overrides it. Those of the platform playbooks don't exist for a
// project (RES-10). The caller needs variables.read in the project, and
// variables.read_values too with values, as for the project's own variables.
func (s *Service) ListInProject(ctx context.Context, projectID, after string, limit int, values bool) ([]InProject, error) {
	if err := s.rbac.CheckProject(ctx, rbac.VariablesRead, projectID); err != nil {
		return nil, err
	}
	if values {
		if err := s.rbac.CheckProject(ctx, rbac.VariablesReadValues, projectID); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Read().ListProjectPlatformVariables(ctx, queries.ListProjectPlatformVariablesParams{
		ProjectID: projectID,
		AfterName: after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("platformvariables: list the variables for the project %s: %w", projectID, err)
	}
	list := make([]InProject, len(rows))
	for i, row := range rows {
		v, err := s.variableOf(ctx, row.PlatformVariable, values)
		if err != nil {
			return nil, err
		}
		list[i] = InProject{Variable: v, Overridden: row.Overridden}
	}
	return list, nil
}

// Get returns the platform variable with the name. The caller needs
// platform_variables.manage. With values, one that isn't secret comes with
// its value. A name that no platform variable has is ErrNotFound.
func (s *Service) Get(ctx context.Context, name string, values bool) (variables.Variable, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformVariablesManage); err != nil {
		return variables.Variable{}, err
	}
	row, err := s.db.Read().GetPlatformVariable(ctx, name)
	if err != nil {
		return variables.Variable{}, variableErrors.Translate(err)
	}
	return s.variableOf(ctx, row, values)
}

// Create creates a platform variable, at version 1, and returns it, without
// its value, which is sealed for its row. The caller needs
// platform_variables.manage. In one transaction, it checks the number of
// platform variables, stores the variable, and records
// platform_variable.created, with its name, whether it's secret, its scope
// and its version.
//
// The fields are checked as a project's variable's are, all at once, with
// the scope. A name that another platform variable has is ErrNameTaken, and
// a variable more than MaxVariables ErrLimitReached. Projects may have
// variables with the name: theirs win, but in the runs of the platform
// playbooks that name it (RES-10).
func (s *Service) Create(ctx context.Context, nv NewVariable) (variables.Variable, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformVariablesManage); err != nil {
		return variables.Variable{}, err
	}
	if nv.Scope == "" {
		nv.Scope = variables.EveryProject
	}
	if err := apperr.JoinValidation(nv.Check(), variables.CheckPlatformScope(nv.Scope, "body.scope")); err != nil {
		return variables.Variable{}, err
	}

	id := ids.New()
	sealed, err := s.seal(ctx, id, nv.Value)
	if err != nil {
		return variables.Variable{}, err
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.PlatformVariable
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountPlatformVariables(ctx)
		if err != nil {
			return err
		}
		if n >= MaxVariables {
			return ErrLimitReached
		}
		row, err = q.CreatePlatformVariable(ctx, queries.CreatePlatformVariableParams{
			ID:          id,
			Name:        nv.Name,
			Description: nv.Description,
			Secret:      variables.Flag(nv.Secret),
			Scope:       string(nv.Scope),
			Value:       sealed,
			CreatedAt:   now,
			CreatedBy:   creator,
			UpdatedAt:   now,
			UpdatedBy:   creator,
		})
		if err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.PlatformVariableCreated, row, nil)
	})
	if err != nil {
		return variables.Variable{}, fmt.Errorf("platformvariables: create a variable: %w", err)
	}
	return s.variableOf(ctx, row, false)
}

// Update changes the platform variable with the name, and returns it,
// without its value. The caller needs platform_variables.manage. The
// change is what variables.Update's Apply makes of it, and the scope, which
// changes either way: a variable that every project may use from now on may
// be read by every project's runs and deploys, and one that was may have
// been read already, so it wants a new value (RES-10). An update that
// changes nothing writes nothing; another records platform_variable.updated,
// with the variable's name, whether it's secret, its scope, its version, and
// the fields that changed. Running services keep the value that they were
// deployed with.
func (s *Service) Update(ctx context.Context, name string, upd Update) (variables.Variable, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformVariablesManage); err != nil {
		return variables.Variable{}, err
	}
	var scopeErr error
	if upd.Scope != nil {
		scopeErr = variables.CheckPlatformScope(*upd.Scope, "body.scope")
	}
	s.updates.Lock()
	defer s.updates.Unlock()
	row, err := s.db.Read().GetPlatformVariable(ctx, name)
	if err != nil {
		return variables.Variable{}, variableErrors.Translate(err)
	}
	change, err := upd.Apply(variables.Stored{
		Description: row.Description,
		Secret:      row.Secret == 1,
		Version:     row.Version,
		Open:        func() (secret.Value, error) { return s.open(ctx, row) },
	})
	if err := apperr.JoinValidation(err, scopeErr); err != nil {
		return variables.Variable{}, err
	}
	scope := row.Scope
	if upd.Scope != nil && string(*upd.Scope) != row.Scope {
		scope = string(*upd.Scope)
		change.Fields = append(change.Fields, "scope")
	}
	if change.Fields == nil {
		return s.variableOf(ctx, row, false)
	}
	params := queries.UpdatePlatformVariableParams{
		ID:          row.ID,
		Description: change.Description,
		Secret:      variables.Flag(change.Secret),
		Scope:       scope,
		Value:       row.Value,
		Version:     change.Version,
		UpdatedAt:   store.TimeToDB(s.now()),
		UpdatedBy:   request.FromContext(ctx).Principal.ID,
	}
	if change.Value.Reveal() != nil {
		if params.Value, err = s.seal(ctx, row.ID, change.Value); err != nil {
			return variables.Variable{}, err
		}
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.UpdatePlatformVariable(ctx, params); err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.PlatformVariableUpdated, row, change.Fields)
	})
	if err != nil {
		return variables.Variable{}, fmt.Errorf("platformvariables: update the variable %s: %w", name, err)
	}
	return s.variableOf(ctx, row, false)
}

// Delete deletes the platform variable with the name, with its sealed value.
// The caller needs platform_variables.manage. Nothing stops it: the next
// runs and deploys that need it are refused, unless their project has its
// own. In one transaction, it deletes the variable and records
// platform_variable.deleted, with its name, whether it was secret, and its
// version.
func (s *Service) Delete(ctx context.Context, name string) error {
	if err := s.rbac.CheckPlatform(ctx, rbac.PlatformVariablesManage); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeletePlatformVariable(ctx, name)
		if err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.PlatformVariableDeleted, row, nil)
	})
	if err != nil {
		return fmt.Errorf("platformvariables: delete the variable %s: %w", name, err)
	}
	return nil
}

// changed records the event about the variable that row stores, a platform
// event, now that the transaction of q has changed it, with its scope too,
// and has every project's mask set dropped once the transaction commits.
func (s *Service) changed(ctx context.Context, q *queries.Queries, action audit.Action, row queries.PlatformVariable,
	fields []string,
) error {
	details := variables.EventDetails(row.Name, row.Secret == 1, row.Version, fields)
	details["scope"] = row.Scope
	err := s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		TargetType: TargetType,
		TargetID:   row.ID,
		Details:    details,
	})
	if err != nil {
		return err
	}
	return store.AfterCommit(ctx, s.variables.InvalidateAll)
}

// variableOf returns the variable that the row stores, with its value when
// it isn't secret and values is set.
func (s *Service) variableOf(ctx context.Context, row queries.PlatformVariable, values bool) (variables.Variable, error) {
	v := variables.Variable{
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		Secret:      row.Secret == 1,
		Scope:       variables.PlatformScope(row.Scope),
		Version:     row.Version,
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   row.UpdatedBy,
	}
	if values && !v.Secret {
		value, err := s.open(ctx, row)
		if err != nil {
			return variables.Variable{}, err
		}
		// The value isn't secret: the caller may read it.
		plain := string(value.Reveal())
		value.Wipe()
		v.Value = &plain
	}
	return v, nil
}

// seal seals the value for the row with the ID. The keyring reads the
// platform's DEK, so it's called outside a transaction.
func (s *Service) seal(ctx context.Context, id string, value secret.Value) ([]byte, error) {
	sealed, err := s.keyring.Seal(ctx, variables.PlatformField(id), value.Reveal())
	if err != nil {
		return nil, fmt.Errorf("platformvariables: seal the value: %w", err)
	}
	return sealed, nil
}

// open opens the sealed value of the row.
func (s *Service) open(ctx context.Context, row queries.PlatformVariable) (secret.Value, error) {
	value, err := s.keyring.Open(ctx, variables.PlatformField(row.ID), row.Value)
	if err != nil {
		return secret.Value{}, fmt.Errorf("platformvariables: open the value of the variable %s: %w", row.ID, err)
	}
	return value, nil
}
