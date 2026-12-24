// Package variables is the environment variables of the projects (DESIGN
// §10): the values that a project's stacks, configs, Swarm secrets and
// playbooks reference by name. Every value is sealed with the project's DEK
// for the variable's own row (DESIGN §6.2), secret or not, so the database
// never holds one in the clear. A secret variable's value is write-only: no
// API operation returns it, and output streams mask it.
//
// The platform has variables too, which package platformvariables stores,
// with the rules of this one. This package looks names up in both: a name is
// the project's own variable when it has one, and otherwise the platform's
// (RES-07). Resolve, ResolveFor, Missing, Kinds, MaskSet and MaskSetFor are
// the only lookups, so what uses variables needn't know where one comes
// from.
//
// A platform variable's scope says who may use it (RES-10): every project,
// or the platform playbooks alone that name it. A Reach says who looks a
// name up, and its declares and platformOnly are the one place that decides
// what a platform playbook's declaration does: Resolve and Kinds look names
// up for a project's own playbooks, stacks, Kubernetes resources, server
// commands and built-ins, for which a variable of the platform playbooks
// doesn't exist; ResolveFor and MaskSetFor take the Reach of a platform
// playbook's run too. In the run of one that declares any, every name
// resolves to the platform's variable alone, never to the project's: one
// that every project may use, or one of the platform playbooks that it
// declares (the user's decision of 2026-12-24).
//
// Runs (RUN-03) and deploys (DEP-04) get the values that they reference
// from Resolve, and the values to mask in their output from MaskSet (DESIGN
// §6.6): the values of the project's secret variables and of every secret
// one of the platform that every project may use, the project's registries'
// passwords and its SSH keys' private keys. A secret of the platform
// playbooks is in no project's set: a set that masks a value tells whoever
// writes to its stream whether they guessed it, or how much of it, by what
// it holds back. MaskSetFor adds it only for the run of a platform playbook
// that declares it (RES-10). Neither checks a permission: their callers hold
// root-equivalent permissions already (DESIGN §6.9).
//
// The projects' mask sets are cached by project. Once a change to what a set holds
// commits, the set is dropped: the changes to variables, and those to
// registries and SSH keys, whose services call Invalidate. A change to a
// platform variable drops every project's, with InvalidateAll. A stream
// keeps the set that it started with, so a secret that's added while it runs
// isn't masked in it.
package variables

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// TargetType is the target type of the audit events about variables.
const TargetType = "variable"

// The tables and the column of the sealed values.
const (
	table         = "variables"
	platformTable = "platform_variables"
	column        = "value"
)

// Scope says whose variable a name resolved to, as the variables_used
// records of runs and deployments keep it (DESIGN §10).
type Scope string

// The scopes.
const (
	// ScopeProject is a variable of the project.
	ScopeProject Scope = "project"
	// ScopePlatform is a variable of the platform, which the project has
	// none of its own in place of.
	ScopePlatform Scope = "platform"
)

// PlatformScope is a platform variable's scope: who may use it (RES-10).
type PlatformScope string

// The scopes of platform variables.
const (
	// EveryProject is a platform variable that every project uses, unless
	// it has its own of the same name, which wins: the default.
	EveryProject PlatformScope = "every_project"
	// PlatformPlaybooks is a platform variable that only the runs of the
	// platform playbooks that name it resolve, always to the platform's
	// value. Everywhere else it doesn't exist.
	PlatformPlaybooks PlatformScope = "platform_playbooks"
)

// PlatformScopes are the scopes, the default first.
var PlatformScopes = []PlatformScope{EveryProject, PlatformPlaybooks}

// CheckPlatformScope checks a platform variable's scope, at the location:
// one of PlatformScopes.
func CheckPlatformScope(scope PlatformScope, location string) error {
	if slices.Contains(PlatformScopes, scope) {
		return nil
	}
	return invalid("the scope is invalid", location, "must be every_project or platform_playbooks")
}

// Reach is who looks variables up: a project's own playbook, stack,
// Kubernetes resource, server command or built-in, its zero value; or a run
// of a platform playbook, with the names that the playbook declares
// (RES-10).
type Reach struct {
	// platform is whether it's a platform playbook's run, and declared the
	// names that the playbook declares, sorted, each once.
	platform bool
	declared []string
}

// ForPlatformPlaybook returns the Reach of a run of a platform playbook
// that declares the names, its platform_only_variables.
func ForPlatformPlaybook(declared []string) Reach {
	return Reach{platform: true, declared: slices.Compact(slices.Sorted(slices.Values(declared)))}
}

// declares reports whether a variable of the platform playbooks with the
// name reaches r: only a platform playbook's run that declares the name; a
// project's own never does, and neither does a platform playbook that
// doesn't name it.
func (r Reach) declares(name string) bool {
	_, found := slices.BinarySearch(r.declared, name)
	return r.platform && found
}

// platformOnly reports whether every name resolves to the platform's
// variable alone for r, never to the project's: in the run of a platform
// playbook that declares any variable, which holds a credential that the
// project mustn't steer, such as by its own variable of the provider's
// host's name (the user's decision of 2026-12-24). Its caller's input comes
// as extra vars.
func (r Reach) platformOnly() bool {
	return r.platform && len(r.declared) > 0
}

// NamePattern is the form of a variable's name: 1 to 128 upper-case
// letters, digits and underscores, not starting with a digit.
const NamePattern = `^[A-Z_][A-Z0-9_]{0,127}$`

var namePattern = regexp.MustCompile(NamePattern)

// The limits of variables.
const (
	// MaxValueBytes is the length of the longest value, in bytes.
	MaxValueBytes = 64 << 10
	// MinSecretLength is the length of the shortest secret value, in
	// characters, without the white space around it, which masking
	// ignores too.
	MinSecretLength = 8
	// MaxPerProject is the number of variables that a project can have.
	MaxPerProject = 1000
)

// The labels of the mask set's values that aren't variables'.
const (
	// RegistryLabel labels the registries' passwords.
	RegistryLabel = "registry"
	// SSHKeyLabel labels the SSH keys' private keys.
	SSHKeyLabel = "ssh_key"
)

// resolveBatch is the number of names that Resolve and Kinds look up in one
// query, which has each name twice, well under SQLite's limit on the
// parameters of a statement.
const resolveBatch = 500

// Variable is a variable, without its value unless it was asked for.
type Variable struct {
	// ID is the variable's ID: deploys name Swarm secrets after it
	// (DEP-04), and notes reference it by it (NOTE-01).
	ID string
	// ProjectID is the variable's project, or "" for the platform's.
	ProjectID string
	// Name matches NamePattern, isn't reserved, and is unique in the
	// project, or among the platform's. It never changes.
	Name string
	// Description says what the variable is for, or is "".
	Description string
	// Secret is whether the value is write-only and masked in output.
	Secret bool
	// Scope is a platform variable's, and "" for a project's.
	Scope PlatformScope
	// Version is 1 at first, and 1 more on each change of the value.
	Version int64
	// Value is the value of a variable that isn't secret, when the caller
	// asked for it, and otherwise nil.
	Value     *string
	CreatedAt time.Time
	// CreatedBy is the ID of the user who created the variable.
	CreatedBy string
	// UpdatedAt is when the variable last changed.
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed it.
	UpdatedBy string
}

// NewVariable is what Create needs to create a variable.
type NewVariable struct {
	Name        string
	Description string
	Secret      bool
	// Value is the value: up to MaxValueBytes bytes of UTF-8 without NUL
	// bytes, and at least MinSecretLength characters, without the white
	// space around it, when the variable is secret. Create reads it and
	// doesn't keep it: the caller wipes it.
	Value secret.Value
}

// Check checks the fields, all at once.
func (nv NewVariable) Check() error {
	value := nv.Value.Reveal()
	valueErr := checkValue(value, nv.Secret)
	if value == nil {
		valueErr = invalid("the value is invalid", "body.value", "is required")
	}
	return apperr.JoinValidation(checkName(nv.Name), projects.CheckDescription(nv.Description), valueErr)
}

// Update is a change to a variable: the fields that are set change, and
// the others stay as they are. A Value whose Reveal is nil keeps the stored
// one.
type Update struct {
	Description *string
	// Secret turns the secret flag on. It's never turned off.
	Secret *bool
	// Value is the new value. Update reads it and doesn't keep it: the
	// caller wipes it.
	Value secret.Value
}

// Stored is what Apply needs of the variable that an update changes.
type Stored struct {
	Description string
	Secret      bool
	Version     int64
	// Open opens the stored value. Apply calls it at most once, when it
	// needs the value, which it wipes.
	Open func() (secret.Value, error)
}

// Change is what an update makes of a stored variable.
type Change struct {
	Description string
	Secret      bool
	Version     int64
	// Value is the update's value when it's another than the stored one,
	// for the caller to seal; otherwise its Reveal is nil, and the stored
	// one stays.
	Value secret.Value
	// Fields are the names of the fields that change; nil for an update that
	// changes nothing.
	Fields []string
}

// Apply returns what the update makes of the variable v. A value other than
// the stored one adds 1 to the version. The secret flag turns on, with the
// stored value's length checked unless a new value comes with it, and never
// off: ErrSecretIrreversible. The fields are checked all at once.
func (upd Update) Apply(v Stored) (Change, error) {
	turnsSecret := !v.Secret && upd.Secret != nil && *upd.Secret
	value := upd.Value.Reveal()
	// The stored value: the one to compare the new one with, or the one
	// that turns secret.
	var stored secret.Value
	if value != nil || turnsSecret {
		var err error
		if stored, err = v.Open(); err != nil {
			return Change{}, err
		}
		defer stored.Wipe()
	}

	var errs []error
	if upd.Description != nil {
		errs = append(errs, projects.CheckDescription(*upd.Description))
	}
	if v.Secret && upd.Secret != nil && !*upd.Secret {
		errs = append(errs, ErrSecretIrreversible)
	}
	switch {
	case value != nil:
		errs = append(errs, checkValue(value, v.Secret || turnsSecret))
	case turnsSecret && tooShort(stored.Reveal()):
		errs = append(errs, secretTooShort("body.secret", "can't be turned on while the value is shorter than "+
			strconv.Itoa(MinSecretLength)+" characters, without the white space around it: give a longer one with it"))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Change{}, err
	}

	c := Change{Description: v.Description, Secret: v.Secret || turnsSecret, Version: v.Version}
	if upd.Description != nil && *upd.Description != v.Description {
		c.Description = *upd.Description
		c.Fields = append(c.Fields, "description")
	}
	if turnsSecret {
		c.Fields = append(c.Fields, "secret")
	}
	if value != nil && !bytes.Equal(value, stored.Reveal()) {
		c.Value = upd.Value
		c.Version++
		c.Fields = append(c.Fields, "value")
	}
	return c, nil
}

// Resolved is a variable that Resolve found: its value, and what the
// variables_used records of runs and deploys keep of it (DESIGN §10).
type Resolved struct {
	// ID is the variable's ID, which deploys name Swarm secrets after.
	ID string
	// Scope is whose variable it is: the project's, or the platform's when
	// the project has none of its own with the name.
	Scope   Scope
	Name    string
	Version int64
	Secret  bool
	// Value is the value. The caller wipes it.
	Value secret.Value
}

// The codes of the errors about variables that aren't the values of
// exported errors.
const (
	// CodeSecretTooShort is a secret value shorter than MinSecretLength
	// characters.
	CodeSecretTooShort = "secret_too_short"
	// CodeMissing is a reference to variables that neither the project nor
	// the platform has: its details name each one.
	CodeMissing = "variables_missing"
)

// The errors about variables, besides rbac.ErrProjectNotFound, the
// validation errors, and those with the codes above.
var (
	// ErrNotFound is a variable that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "variable_not_found", "the variable doesn't exist")
	// ErrNameTaken is a name that another variable of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "variable_name_taken", "the project has a variable with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrNameReserved is a name that the master, Docker or the shell
	// gives its own meaning to.
	ErrNameReserved = apperr.New(apperr.Validation, "variable_name_reserved",
		"the name is reserved: the names that start with MYLAB_ or DOCKER_ are, and PATH, HOME, USER and SHELL").
		WithDetails(apperr.Detail{Location: "body.name", Message: "is reserved"})
	// ErrLimitReached is a variable more than a project can have.
	ErrLimitReached = apperr.New(apperr.Validation, "variable_limit_reached",
		"the project has "+strconv.Itoa(MaxPerProject)+" variables, the most that it can have")
	// ErrSecretIrreversible is the secret flag of a secret variable turned
	// off: its value may already be in the hands of whoever has it, and
	// masked output would show it from then on.
	ErrSecretIrreversible = apperr.New(apperr.Validation, "secret_flag_irreversible",
		"a secret variable stays secret: to have it plain, delete it and create it again").
		WithDetails(apperr.Detail{Location: "body.secret", Message: "can't be turned off"})
)

// variableErrors translates the errors of the variables queries.
var variableErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"variables.project_id, variables.name": ErrNameTaken,
	},
}

// Service stores variables, resolves them, and keeps the projects' mask
// sets. It's safe for concurrent use.
type Service struct {
	db         *store.DB
	rbac       *rbac.Service
	keyring    *encryption.Keyring
	audit      *audit.Recorder
	registries *registries.Service
	sshKeys    *sshkeys.Service
	now        func() time.Time

	// updates serializes the updates of variables, so that what Update
	// reads of a variable before its transaction, to compare the value and
	// to check the secret flag, is still what the transaction changes, if
	// the variable still exists: Create adds a variable, and Delete removes
	// one, without reading it first. The master is the only process that
	// writes its database.
	updates sync.Mutex

	mu sync.Mutex
	// masks holds the projects' mask sets, by project ID.
	masks map[string]*maskEntry
	// invalidated is nil, or runs after each Invalidate, with the project's
	// ID, and after each InvalidateAll, with "": the tests read a project's
	// mask set then.
	invalidated func(projectID string)
}

// maskEntry is a project's mask set, once it's built, and the number of
// times it was invalidated. A set built from what was read before the last
// invalidation is stale: it's cached only when the entry's generation is
// still the one that was current before the reads. A forgotten project's
// entry is out of the map, so a set cached in it then is never read.
type maskEntry struct {
	generation uint64
	set        *redact.Set
}

// New returns a Service of the variables in db, which authorizes with
// roles, seals the values with the projects' DEKs in keyring, and records
// its events with recorder. Its mask sets hold the passwords of the
// registries of regs and the private keys of the SSH keys of keys too: New
// adds Invalidate to their change hooks, and to the deletion hooks of
// projs, which drop what it caches of a project.
func New(db *store.DB, roles *rbac.Service, keyring *encryption.Keyring, recorder *audit.Recorder,
	projs *projects.Service, regs *registries.Service, keys *sshkeys.Service,
) *Service {
	s := &Service{
		db:         db,
		rbac:       roles,
		keyring:    keyring,
		audit:      recorder,
		registries: regs,
		sshKeys:    keys,
		now:        time.Now,
		masks:      map[string]*maskEntry{},
	}
	regs.AddChangeHook(s.Invalidate)
	keys.AddChangeHook(s.Invalidate)
	projs.AddDeletionHook(func(_ context.Context, projectID string) { s.forget(projectID) })
	return s
}

// List returns up to limit of the variables of the project with the ID, in
// the order of their names, from the one after the name after, or from the
// first when it's "". The caller needs variables.read in the project, and
// variables.read_values too with values, which gives the values of the
// variables that aren't secret.
func (s *Service) List(ctx context.Context, projectID, after string, limit int, values bool) ([]Variable, error) {
	if err := s.checkRead(ctx, projectID, values); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListVariables(ctx, queries.ListVariablesParams{
		ProjectID: projectID,
		AfterName: after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("variables: list the variables of the project %s: %w", projectID, err)
	}
	variables := make([]Variable, len(rows))
	for i, row := range rows {
		if variables[i], err = s.variableOf(ctx, row, values); err != nil {
			return nil, err
		}
	}
	return variables, nil
}

// Get returns the variable with the name of the project with the ID. The
// caller needs variables.read in the project, and variables.read_values too
// with values, which gives the value of a variable that isn't secret. A
// name that no variable of the project has is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, name string, values bool) (Variable, error) {
	if err := s.checkRead(ctx, projectID, values); err != nil {
		return Variable{}, err
	}
	row, err := s.db.Read().GetVariable(ctx, queries.GetVariableParams{ProjectID: projectID, Name: name})
	if err != nil {
		return Variable{}, variableErrors.Translate(err)
	}
	return s.variableOf(ctx, row, values)
}

// checkRead checks that the caller holds variables.read in the project
// with the ID, and variables.read_values too with values.
func (s *Service) checkRead(ctx context.Context, projectID string, values bool) error {
	if err := s.rbac.CheckProject(ctx, rbac.VariablesRead, projectID); err != nil {
		return err
	}
	if values {
		return s.rbac.CheckProject(ctx, rbac.VariablesReadValues, projectID)
	}
	return nil
}

// Create creates a variable in the project with the ID, and returns it,
// without its value. The caller needs variables.create in the project. Its
// value is sealed for its row. In one transaction, it checks the project's
// number of variables, stores the variable, and records variable.created,
// with its name, whether it's secret, and its version.
//
// The fields are checked all at once. A name that another variable of the
// project has is ErrNameTaken, and a variable more than MaxPerProject
// ErrLimitReached.
func (s *Service) Create(ctx context.Context, projectID string, nv NewVariable) (Variable, error) {
	if err := s.rbac.CheckProject(ctx, rbac.VariablesCreate, projectID); err != nil {
		return Variable{}, err
	}
	if err := nv.Check(); err != nil {
		return Variable{}, err
	}

	id := ids.New()
	// The keyring reads the project's DEK outside the transaction.
	sealed, err := s.keyring.Seal(ctx, field(projectID, id), nv.Value.Reveal())
	if err != nil {
		return Variable{}, fmt.Errorf("variables: seal the value: %w", err)
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.Variable
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountVariables(ctx, projectID)
		if err != nil {
			return err
		}
		if n >= MaxPerProject {
			return ErrLimitReached
		}
		row, err = q.CreateVariable(ctx, queries.CreateVariableParams{
			ID:          id,
			ProjectID:   projectID,
			Name:        nv.Name,
			Description: nv.Description,
			Secret:      Flag(nv.Secret),
			Value:       sealed,
			CreatedAt:   now,
			CreatedBy:   creator,
			UpdatedAt:   now,
			UpdatedBy:   creator,
		})
		if err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.VariableCreated, row, nil)
	})
	if err != nil {
		return Variable{}, fmt.Errorf("variables: create a variable in the project %s: %w", projectID, err)
	}
	return s.variableOf(ctx, row, false)
}

// Update changes the variable with the name of the project with the ID,
// and returns it, without its value. The caller needs variables.update in
// the project. A new value is sealed for the variable's row, and adds 1 to
// its version unless it's the stored one. The secret flag turns on, with
// the stored value's length checked unless a new value comes with it, and
// never off: ErrSecretIrreversible. An update that changes nothing writes
// nothing; another records variable.updated, with the variable's name,
// whether it's secret, its version, and the fields that changed.
//
// The fields are checked all at once.
func (s *Service) Update(ctx context.Context, projectID, name string, upd Update) (Variable, error) {
	if err := s.rbac.CheckProject(ctx, rbac.VariablesUpdate, projectID); err != nil {
		return Variable{}, err
	}
	s.updates.Lock()
	defer s.updates.Unlock()
	row, err := s.db.Read().GetVariable(ctx, queries.GetVariableParams{ProjectID: projectID, Name: name})
	if err != nil {
		return Variable{}, variableErrors.Translate(err)
	}
	change, err := upd.Apply(Stored{
		Description: row.Description,
		Secret:      row.Secret == 1,
		Version:     row.Version,
		Open:        func() (secret.Value, error) { return s.open(ctx, projectID, row.ID, row.Value) },
	})
	if err != nil {
		return Variable{}, err
	}
	if change.Fields == nil {
		return s.variableOf(ctx, row, false)
	}
	params := queries.UpdateVariableParams{
		ProjectID:   projectID,
		ID:          row.ID,
		Description: change.Description,
		Secret:      Flag(change.Secret),
		Value:       row.Value,
		Version:     change.Version,
		UpdatedAt:   store.TimeToDB(s.now()),
		UpdatedBy:   request.FromContext(ctx).Principal.ID,
	}
	if value := change.Value.Reveal(); value != nil {
		// The keyring reads the project's DEK outside the transaction.
		if params.Value, err = s.keyring.Seal(ctx, field(projectID, row.ID), value); err != nil {
			return Variable{}, fmt.Errorf("variables: seal the value: %w", err)
		}
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.UpdateVariable(ctx, params); err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.VariableUpdated, row, change.Fields)
	})
	if err != nil {
		return Variable{}, fmt.Errorf("variables: update the variable %s: %w", name, err)
	}
	return s.variableOf(ctx, row, false)
}

// Delete deletes the variable with the name of the project with the ID,
// with its sealed value. The caller needs variables.delete in the project.
// Nothing stops it: runs and deploys resolve their variables when they
// start. In one transaction, it deletes the variable and records
// variable.deleted, with its name, whether it was secret, and its version.
func (s *Service) Delete(ctx context.Context, projectID, name string) error {
	if err := s.rbac.CheckProject(ctx, rbac.VariablesDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeleteVariable(ctx, queries.DeleteVariableParams{ProjectID: projectID, Name: name})
		if err != nil {
			return variableErrors.Translate(err)
		}
		return s.changed(ctx, q, audit.VariableDeleted, row, nil)
	})
	if err != nil {
		return fmt.Errorf("variables: delete the variable %s: %w", name, err)
	}
	return nil
}

// changed records the event about the variable that row stores, now that
// the transaction of q has changed it, with its name, whether it's secret,
// its version, and the fields that changed, if any, and has the project's
// mask set dropped once the transaction commits.
func (s *Service) changed(ctx context.Context, q *queries.Queries, action audit.Action, row queries.Variable, fields []string) error {
	err := s.audit.Record(ctx, q, audit.Event{
		Action:     action,
		ProjectID:  row.ProjectID,
		TargetType: TargetType,
		TargetID:   row.ID,
		Details:    EventDetails(row.Name, row.Secret == 1, row.Version, fields),
	})
	if err != nil {
		return err
	}
	return store.AfterCommit(ctx, func() { s.Invalidate(row.ProjectID) })
}

// EventDetails returns the details of the event about a variable: its name,
// whether it's secret, its version, and the fields that changed, if any.
// Never its value.
func EventDetails(name string, isSecret bool, version int64, fields []string) audit.Details {
	details := audit.Details{"name": name, "secret": isSecret, "version": version}
	if fields != nil {
		details["fields"] = fields
	}
	return details
}

// Resolve returns the variables that the names, required or optional,
// resolve to in the project with the ID, with their values, in the order of
// their names, as for a project's own run, deploy or server command that
// references them: the project's own, or the platform's where the project
// has none with the name and every project may use it. A variable of the
// platform playbooks doesn't exist for them (RES-10). A name in both lists
// is required. When required names resolve to nothing, the error lists them
// all, in order: a Validation error with CodeMissing, whose details are
// variables[0].name, variables[1].name and so on, each with its name as its
// message. Optional names that resolve to nothing are skipped. The caller
// wipes the values. It checks no permission: the caller has checked its
// own.
func (s *Service) Resolve(ctx context.Context, projectID string, required, optional []string) ([]Resolved, error) {
	return s.ResolveFor(ctx, projectID, Reach{}, required, optional)
}

// ResolveFor resolves the names as Resolve does, for r: in the run of a
// platform playbook that declares any variable, every name resolves to the
// platform's variable alone, one that every project may use or one of the
// platform playbooks that it declares, or to nothing, never to the
// project's (RES-10).
func (s *Service) ResolveFor(ctx context.Context, projectID string, r Reach, required, optional []string) ([]Resolved, error) {
	// Whether each name is required.
	wanted := make(map[string]bool, len(required)+len(optional))
	for _, name := range optional {
		wanted[name] = false
	}
	for _, name := range required {
		wanted[name] = true
	}
	names := slices.Sorted(maps.Keys(wanted))
	// The rows come in the order of the names, batch after batch.
	var rows []queries.ListVariablesByNameRow
	for batch := range slices.Chunk(names, resolveBatch) {
		found, err := s.db.Read().ListVariablesByName(ctx, queries.ListVariablesByNameParams{
			ProjectID:     projectID,
			Names:         batch,
			PlatformNames: batch,
		})
		if err != nil {
			return nil, fmt.Errorf("variables: look the variables of the project %s up: %w", projectID, err)
		}
		rows = append(rows, found...)
	}
	rows = choose(rows, r, func(row queries.ListVariablesByNameRow) candidate {
		return candidate{name: row.Name, platform: row.ProjectID == "", scope: PlatformScope(row.Scope)}
	})
	found := make(map[string]bool, len(rows))
	for _, row := range rows {
		found[row.Name] = true
	}
	var missing []string
	for _, name := range names {
		if wanted[name] && !found[name] {
			missing = append(missing, name)
		}
	}
	if missing != nil {
		return nil, missingError(missing, r)
	}

	resolved := make([]Resolved, 0, len(rows))
	for _, row := range rows {
		// A platform variable's row has no project, and its value is sealed
		// with the platform's DEK.
		value, err := s.open(ctx, row.ProjectID, row.ID, row.Value)
		if err != nil {
			for _, r := range resolved {
				r.Value.Wipe()
			}
			return nil, err
		}
		scope := ScopeProject
		if row.ProjectID == "" {
			scope = ScopePlatform
		}
		resolved = append(resolved, Resolved{
			ID:      row.ID,
			Scope:   scope,
			Name:    row.Name,
			Version: row.Version,
			Secret:  row.Secret == 1,
			Value:   value,
		})
	}
	return resolved, nil
}

// candidate is what choose needs of a variable that a name may resolve to:
// its name, whether it's the platform's, and the platform's scope.
type candidate struct {
	name     string
	platform bool
	scope    PlatformScope
}

// choose returns, of the rows, in their order, the one that each name
// resolves to for r, if any, as of reads each (RES-10). The platform's
// variable of a name exists for r when every project may use it, or when r
// declares it; then:
//
//   - in the run of a platform playbook that declares any variable, a name
//     resolves to the platform's variable, or to nothing: never to the
//     project's;
//   - otherwise, it resolves to the project's own variable, or else to the
//     platform's.
func choose[R any](rows []R, r Reach, of func(R) candidate) []R {
	// The project's own and the platform's of each name, by name, and the
	// names in the order of their first rows, each once, whichever row
	// comes first.
	own, platform := map[string]R{}, map[string]R{}
	var names []string
	seen := map[string]bool{}
	for _, row := range rows {
		c := of(row)
		if !seen[c.name] {
			seen[c.name] = true
			names = append(names, c.name)
		}
		switch {
		case !c.platform:
			own[c.name] = row
		case c.scope == EveryProject || r.declares(c.name):
			platform[c.name] = row
		}
	}
	chosen := make([]R, 0, len(names))
	for _, name := range names {
		p, hasPlatform := platform[name]
		o, hasOwn := own[name]
		switch {
		case r.platformOnly():
			if hasPlatform {
				chosen = append(chosen, p)
			}
		case hasOwn:
			chosen = append(chosen, o)
		case hasPlatform:
			chosen = append(chosen, p)
		}
	}
	return chosen
}

// Missing returns the names, among the names, that resolve to nothing in the
// project with the ID, as Kinds finds them, sorted, each once, as for the
// warnings of a project's playbook's validation (RES-05). It reads no
// values. It checks no permission: the caller has checked its own.
func (s *Service) Missing(ctx context.Context, projectID string, names []string) ([]string, error) {
	kinds, err := s.Kinds(ctx, projectID, names)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		if _, ok := kinds[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

// missingError returns the CodeMissing error about the names, in order,
// which resolved to nothing for r. Its message says why, in the run of a
// platform playbook that takes its variables from the platform alone
// (RES-10).
func missingError(names []string, r Reach) error {
	noun := "variable"
	if len(names) > 1 {
		noun = "variables"
	}
	message := fmt.Sprintf("neither the project nor the platform has the %s %s", noun, strings.Join(names, ", "))
	if r.platformOnly() {
		message = fmt.Sprintf("the platform has no %s %s for the platform playbook: one that names platform-only "+
			"variables takes all of its variables from the platform alone, the platform's that every project may use "+
			"and those of the platform playbooks that it names, never the project's", noun, strings.Join(names, ", "))
	}
	details := make([]apperr.Detail, len(names))
	for i, name := range names {
		details[i] = apperr.Detail{Location: fmt.Sprintf("variables[%d].name", i), Message: name}
	}
	return apperr.New(apperr.Validation, CodeMissing, message).WithDetails(details...)
}

// Kinds returns, of the variables that the names resolve to in the project
// with the ID, as Resolve resolves them, whether each is secret, by name: a
// name that resolves to nothing isn't in the map. It reads no value, and
// checks no permission: its callers, such as the validation of stacks
// (DEP-02), check theirs.
func (s *Service) Kinds(ctx context.Context, projectID string, names []string) (map[string]bool, error) {
	wanted := slices.Compact(slices.Sorted(slices.Values(names)))
	kinds := make(map[string]bool, len(wanted))
	for batch := range slices.Chunk(wanted, resolveBatch) {
		rows, err := s.db.Read().ListVariableKinds(ctx, queries.ListVariableKindsParams{
			ProjectID:     projectID,
			Names:         batch,
			PlatformNames: batch,
		})
		if err != nil {
			return nil, fmt.Errorf("variables: the kinds of the variables of the project %s: %w", projectID, err)
		}
		rows = choose(rows, Reach{}, func(row queries.ListVariableKindsRow) candidate {
			return candidate{name: row.Name, platform: row.ProjectID == "", scope: PlatformScope(row.Scope)}
		})
		for _, row := range rows {
			kinds[row.Name] = row.Secret != 0
		}
	}
	return kinds, nil
}

// MaskSet returns the mask set of the project with the ID (DESIGN §6.6),
// for the output streams of its runs and deploys: its secret variables'
// values, each under its variable's name, in the order of the names, then
// those of the platform's secret variables, the same way, then its
// registries' passwords, under RegistryLabel, and its SSH keys' private
// keys, under SSHKeyLabel. When values are the same, the first one's label
// masks them. The values of the variables that aren't secret aren't in it.
//
// A platform variable that the project overrides is in it too: the project's
// services may still run with its value, until their stacks are redeployed.
// One of the platform playbooks isn't (RES-10): see MaskSetFor.
//
// The set is cached until a change to what it holds commits, and a stream
// keeps the set that it started with. It checks no permission: the caller
// has checked its own.
func (s *Service) MaskSet(ctx context.Context, projectID string) (*redact.Set, error) {
	return s.maskSet(ctx, projectID, s.buildMaskSet)
}

// MaskSetFor returns the mask set of a stream of r in the project with the
// ID: the project's, MaskSet's, and for the run of a platform playbook, the
// values of the secret platform variables of the platform playbooks that it
// declares too, each under its variable's name (RES-10). No other stream
// has those: theirs is the only one that can print them legitimately, and a
// set that masks a value tells whoever writes to its stream whether, and how
// much of, a guess is right. That part isn't cached: a run starts with it.
// It checks no permission: the caller has checked its own.
func (s *Service) MaskSetFor(ctx context.Context, projectID string, r Reach) (*redact.Set, error) {
	set, err := s.MaskSet(ctx, projectID)
	if err != nil || !r.platform || len(r.declared) == 0 {
		return set, err
	}
	rows, err := s.db.Read().ListSecretPlatformPlaybooksValues(ctx, r.declared)
	if err != nil {
		return nil, fmt.Errorf("variables: list the secret values of the platform playbooks: %w", err)
	}
	if len(rows) == 0 {
		return set, nil
	}
	values := make([]secret.Value, 0, len(rows))
	defer func() {
		for _, v := range values {
			v.Wipe()
		}
	}()
	secrets := make([]redact.Secret, 0, len(rows))
	for _, row := range rows {
		value, err := s.open(ctx, "", row.ID, row.Value)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
		secrets = append(secrets, redact.Secret{Label: row.Name, Value: value})
	}
	// NewSet copies the values. The project's labels come first.
	return redact.Merge(set, redact.NewSet(secrets...)), nil
}

// maskSet returns the cached mask set of the project with the ID, or the
// one that build builds, which it caches unless the set was invalidated
// meanwhile.
func (s *Service) maskSet(ctx context.Context, projectID string,
	build func(ctx context.Context, projectID string) (*redact.Set, error),
) (*redact.Set, error) {
	s.mu.Lock()
	e, ok := s.masks[projectID]
	if !ok {
		e = &maskEntry{}
		s.masks[projectID] = e
	}
	generation, set := e.generation, e.set
	s.mu.Unlock()
	if set != nil {
		return set, nil
	}

	set, err := build(ctx, projectID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if e.generation == generation {
		e.set = set
	}
	s.mu.Unlock()
	return set, nil
}

// buildMaskSet reads and opens the values of the mask set of the project
// with the ID, and returns the set, having wiped them.
func (s *Service) buildMaskSet(ctx context.Context, projectID string) (*redact.Set, error) {
	var values []secret.Value
	defer func() {
		for _, v := range values {
			v.Wipe()
		}
	}()
	var secrets []redact.Secret

	rows, err := s.db.Read().ListSecretVariableValues(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("variables: list the secret values of the project %s: %w", projectID, err)
	}
	for _, row := range rows {
		value, err := s.open(ctx, projectID, row.ID, row.Value)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
		secrets = append(secrets, redact.Secret{Label: row.Name, Value: value})
	}
	platform, err := s.db.Read().ListSecretPlatformVariableValues(ctx)
	if err != nil {
		return nil, fmt.Errorf("variables: list the secret values of the platform: %w", err)
	}
	for _, row := range platform {
		value, err := s.open(ctx, "", row.ID, row.Value)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
		secrets = append(secrets, redact.Secret{Label: row.Name, Value: value})
	}
	passwords, err := s.registries.ProjectPasswords(ctx, projectID)
	if err != nil {
		return nil, err
	}
	values = append(values, passwords...)
	for _, p := range passwords {
		secrets = append(secrets, redact.Secret{Label: RegistryLabel, Value: p})
	}
	keys, err := s.sshKeys.ProjectPrivateKeys(ctx, projectID)
	if err != nil {
		return nil, err
	}
	values = append(values, keys...)
	for _, k := range keys {
		secrets = append(secrets, redact.Secret{Label: SSHKeyLabel, Value: k})
	}
	// NewSet copies the values.
	return redact.NewSet(secrets...), nil
}

// Invalidate drops the cached mask set of the project with the ID, once a
// change to what it holds has committed, such as a registry's new password:
// the next MaskSet builds it again. A set that's being built when it's
// called isn't cached. It's quick, and it doesn't block.
func (s *Service) Invalidate(projectID string) {
	s.mu.Lock()
	// A project without an entry has no set, and none being built.
	if e, ok := s.masks[projectID]; ok {
		e.generation++
		e.set = nil
	}
	s.mu.Unlock()
	if s.invalidated != nil {
		s.invalidated(projectID)
	}
}

// InvalidateAll drops the cached mask set of every project, once a change to
// what all of them hold has committed: a platform variable. Like Invalidate,
// it keeps the sets that are being built when it's called from being cached,
// and it's quick, and doesn't block.
func (s *Service) InvalidateAll() {
	s.mu.Lock()
	// A set that's being built has an entry already.
	for _, e := range s.masks {
		e.generation++
		e.set = nil
	}
	s.mu.Unlock()
	if s.invalidated != nil {
		s.invalidated("")
	}
}

// forget drops what the service caches of the project with the ID, once
// it's deleted.
func (s *Service) forget(projectID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.masks, projectID)
}

// variableOf returns the variable that the row stores, with its value when
// it isn't secret and values is set.
func (s *Service) variableOf(ctx context.Context, row queries.Variable, values bool) (Variable, error) {
	v := Variable{
		ID:          row.ID,
		ProjectID:   row.ProjectID,
		Name:        row.Name,
		Description: row.Description,
		Secret:      row.Secret == 1,
		Version:     row.Version,
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   row.UpdatedBy,
	}
	if values && !v.Secret {
		value, err := s.open(ctx, row.ProjectID, row.ID, row.Value)
		if err != nil {
			return Variable{}, err
		}
		// The value isn't secret: the caller may read it.
		plain := string(value.Reveal())
		value.Wipe()
		v.Value = &plain
	}
	return v, nil
}

// open opens the sealed value of the variable with the ID of the project
// with the ID, or of the platform when that's "".
func (s *Service) open(ctx context.Context, projectID, id string, sealed []byte) (secret.Value, error) {
	value, err := s.keyring.Open(ctx, field(projectID, id), sealed)
	if err != nil {
		return secret.Value{}, fmt.Errorf("variables: open the value of the variable %s: %w", id, err)
	}
	return value, nil
}

// field returns the field of the sealed value of the variable with the ID
// of the project with the ID, or of the platform when that's "".
func field(projectID, id string) encryption.Field {
	if projectID == "" {
		return PlatformField(id)
	}
	return encryption.Field{Table: table, Column: column, RowID: id, ProjectID: projectID}
}

// PlatformField returns the field of the sealed value of the platform
// variable with the ID, which package platformvariables seals with the
// platform's DEK.
func PlatformField(id string) encryption.Field {
	return encryption.Field{Table: platformTable, Column: column, RowID: id}
}

// ValidName reports whether name matches NamePattern, as every variable's
// name does. A reserved name does too.
func ValidName(name string) bool {
	return namePattern.MatchString(name)
}

// Reserved reports whether name is reserved: it starts with MYLAB_ or
// DOCKER_, or it's PATH, HOME, USER or SHELL.
func Reserved(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "SHELL":
		return true
	}
	return strings.HasPrefix(name, "MYLAB_") || strings.HasPrefix(name, "DOCKER_")
}

// checkName checks a new variable's name: it matches NamePattern, and
// isn't reserved, ErrNameReserved.
func checkName(name string) error {
	if !ValidName(name) {
		return invalid("the name is invalid", "body.name",
			"must be 1 to 128 upper-case letters, digits and underscores, not starting with a digit")
	}
	if Reserved(name) {
		return ErrNameReserved
	}
	return nil
}

// checkValue checks a value: up to MaxValueBytes bytes of UTF-8 without NUL
// bytes, and, when it's secret, at least MinSecretLength characters without
// the white space around it.
func checkValue(value []byte, isSecret bool) error {
	var problem string
	switch {
	case len(value) > MaxValueBytes:
		problem = "is longer than " + strconv.Itoa(MaxValueBytes) + " bytes"
	case !utf8.Valid(value):
		problem = "must be valid UTF-8"
	case bytes.IndexByte(value, 0) >= 0:
		problem = "has a NUL byte"
	case isSecret && tooShort(value):
		return secretTooShort("body.value", "is shorter than "+strconv.Itoa(MinSecretLength)+
			" characters, without the white space around it")
	default:
		return nil
	}
	return invalid("the value is invalid", "body.value", problem)
}

// tooShort reports whether value is too short for a secret: shorter than
// MinSecretLength characters without the white space around it, which
// masking ignores.
func tooShort(value []byte) bool {
	return utf8.RuneCount(bytes.TrimSpace(value)) < MinSecretLength
}

// secretTooShort returns the CodeSecretTooShort error about the location.
func secretTooShort(location, problem string) error {
	return apperr.New(apperr.Validation, CodeSecretTooShort,
		"a secret value must be at least "+strconv.Itoa(MinSecretLength)+" characters").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// invalid returns a validation_failed error about the location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// Flag returns the value of the secret column for b.
func Flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
