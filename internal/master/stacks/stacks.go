// Package stacks is the projects' stacks (DESIGN §8, §11, DEP-01): each a
// name, which is its namespace in the cluster, and immutable revisions of
// its definition, numbered from 1, the highest of which is its desired
// state; and the records of its deployments, one per attempt, with their
// output, which DEP-05 makes. Nothing it stores is observed cluster state.
//
// A stack that may still be in the cluster can't be deleted, nor its
// project: MayBeDeployed says, from the stored history alone.
//
// A Swarm project's stacks may come from git (GIT-03): each
// <stack>/compose.yaml in its binding's folder is the stack named after the
// folder, which each sync writes as revisions, with the source git, and
// which can't be changed otherwise while git manages it (ErrManagedByGit).
// Detach makes it a normal stack again, and Attach hands it back to git. A
// restore of an older revision is still allowed, as in an emergency: it
// pauses the binding's auto-deploy for the stack, until its file changes.
package stacks

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/stacks/compose"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// TargetType is the target type of the audit events about stacks.
const TargetType = "stack"

// ContentType is the content type of the revisions: Compose files (DESIGN
// §11), the only one for now.
const ContentType = "application/compose+yaml"

// MaxContentBytes bounds a revision's content, so that a deploy command
// fits in one protocol message (DEP-04).
const MaxContentBytes = 256 << 10

// The sources of revisions.
const (
	SourceAPI     = "api"
	SourceRestore = "restore"
	// SourceCLI is the CLI's, which the request names (LATER-02). Anyone
	// may name it: it informs, and isn't a security boundary.
	SourceCLI = "cli"
	// SourceGit is a sync's of the stack's git binding (GIT-03).
	SourceGit = "git"
)

// The actions and statuses of deployments.
const (
	ActionDeploy = "deploy"
	ActionRemove = "remove"
	// ActionRefresh updates one service to the image that its tag names
	// now (DEP-07).
	ActionRefresh = "refresh"
	// ActionRestart starts one service's tasks again, or one workload's
	// pods, and changes nothing else (DEP-12).
	ActionRestart = "restart"

	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// nameForm is a stack's name: its namespace in the cluster, short enough
// for Docker's limits on the names of its services, secrets and configs.
var nameForm = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,22}[a-z0-9])?$`)

// Stack is a stack, with its latest revision.
type Stack struct {
	ID          string
	ProjectID   string
	Name        string
	Description string
	Latest      RevisionRef
	// Git is where git keeps the stack, or nil for one that didn't come
	// from git, or whose binding was deleted (GIT-03).
	Git       *gitops.Source
	CreatedAt time.Time
	// CreatedBy is the ID of the user who created the stack: for one that
	// came from git, its binding's user.
	CreatedBy string
	UpdatedAt time.Time
	UpdatedBy string
}

// ManagedByGit reports whether git manages the stack: then it changes only
// with its file.
func (s Stack) ManagedByGit() bool { return s.Git.Managed() }

// RevisionRef is what a stack shows of its latest revision.
type RevisionRef struct {
	Number      int64
	ContentHash string
	CreatedAt   time.Time
	CreatedBy   string
}

// Revision is a revision of a stack. Lists leave Content empty.
type Revision struct {
	ID              string
	StackID         string
	Number          int64
	Description     string
	ContentType     string
	Content         string
	ContentHash     string
	Source          string
	SourceReference string
	// RestoredFrom is the number of the revision that a restore copied,
	// or 0.
	RestoredFrom int64
	// GitCommit and GitSubject are the commit that a sync wrote the
	// revision from, SourceGit's, and the first line of its message; ""
	// for the others.
	GitCommit  string
	GitSubject string
	CreatedAt  time.Time
	CreatedBy  string
}

// NewStack is what Create needs.
type NewStack struct {
	Name, Description, Content, RevisionDescription string
	// Source is revision 1's: SourceCLI, or SourceAPI, which "" is too.
	Source string
}

// NewRevision is what AddRevision needs.
type NewRevision struct {
	Content, Description string
	// BaseRevision, when set, must be the latest revision's number: the
	// revision is based on it (optimistic concurrency).
	BaseRevision *int64
	// Source is SourceCLI, or SourceAPI, which "" is too.
	Source string
}

// The errors about stacks.
var (
	ErrNotFound         = apperr.New(apperr.NotFound, "stack_not_found", "the stack doesn't exist")
	ErrRevisionNotFound = apperr.New(apperr.NotFound, "revision_not_found", "the stack has no revision with this number")
	ErrNameTaken        = apperr.New(apperr.Conflict, "stack_name_taken", "the project has a stack with this name").
				WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrRevisionUnchanged is a revision whose content is the latest's.
	ErrRevisionUnchanged = apperr.New(apperr.Conflict, "revision_unchanged",
		"the content is the latest revision's: a revision must change it")
	// ErrDeploymentInProgress refuses to delete a stack with a deployment
	// queued or running.
	ErrDeploymentInProgress = apperr.New(apperr.Conflict, "deployment_in_progress",
		"a deployment of the stack is queued or running: wait for it, or cancel it")
	// ErrDeployed refuses to delete a stack that may be in the cluster.
	ErrDeployed = apperr.New(apperr.Conflict, "stack_deployed",
		"the stack may be deployed: undeploy it first (POST …/undeploy), which removes it from the cluster; "+
			"deleting a stack never touches the cluster")
	errRevisionConflict = apperr.New(apperr.Conflict, "revision_conflict",
		"base_revision isn't the latest revision: another revision was saved since; start from the latest")
	errStacksDeployed = apperr.New(apperr.Conflict, "stacks_deployed",
		"stacks of the project may be deployed, which the errors name: undeploy them first")
	// ErrManagedByGit is a change of a stack that git manages (GIT-03).
	ErrManagedByGit = apperr.New(apperr.Conflict, gitops.CodeManagedByGit,
		"the stack is managed by git: change its file in the repository, or detach the stack first")
	// ErrNotFromGit is a detach or an attach of a stack that no binding's
	// folder holds.
	ErrNotFromGit = apperr.New(apperr.Conflict, "stack_not_from_git",
		"the stack didn't come from git, or its binding was deleted: there's nothing to detach it from, or attach it to")
)

// stackErrors translates the errors of the stacks queries.
var stackErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique:   map[string]*apperr.Error{"stacks.project_id, stacks.name": ErrNameTaken},
}

// Config configures the Service.
type Config struct {
	// Retention is how long the finished deployments are kept
	// (MYLAB_RUN_RETENTION), but each stack's most recent started one.
	Retention time.Duration
}

// Service stores the stacks, their revisions and their deployments. It's
// safe for concurrent use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	vars  Variables
	audit *audit.Recorder
	log   *slog.Logger
	cfg   Config
	now   func() time.Time
	// git reads a binding's folder again for Attach, once FollowGit set it
	// (GIT-03).
	git *gitops.Service
}

// Variables tell, of the named variables that a project or the platform has,
// whether each is secret: the variables service's (DEP-02).
type Variables interface {
	Kinds(ctx context.Context, projectID string, names []string) (map[string]bool, error)
}

// New returns a Service of the stacks in db, which validates their files
// against the variables that the project can use. It refuses the deletion of a project
// while any of its stacks may be deployed.
func New(db *store.DB, roles *rbac.Service, prj *projects.Service, vars Variables, recorder *audit.Recorder,
	log *slog.Logger, cfg Config) *Service {
	s := &Service{db: db, rbac: roles, vars: vars, audit: recorder, log: log, cfg: cfg, now: time.Now}
	prj.AddDeleteGuard(s.deleteGuard)
	return s
}

// invalid returns the validation error of the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// ValidName reports whether name is a stack's name: 1 to 24 lower-case
// letters, digits and hyphens, starting and ending with a letter or a
// digit.
func ValidName(name string) bool { return nameForm.MatchString(name) }

// checkName returns a validation error unless name is a stack's name.
func checkName(name string) error {
	if !nameForm.MatchString(name) {
		return invalid("body.name", "isn't 1 to 24 lower-case letters, digits and hyphens, starting and ending with a letter or a digit")
	}
	return nil
}

// checkContent returns a validation error unless content is at most
// MaxContentBytes; the validation of Compose comes after.
func checkContent(content string) error {
	if len(content) > MaxContentBytes {
		return invalid("body.content", "is longer than "+strconv.Itoa(MaxContentBytes)+" bytes")
	}
	return nil
}

// ErrInvalid is a file that the validation of Compose refuses: its details
// are the report's errors, with their lines and columns.
var ErrInvalid = apperr.New(apperr.Validation, "stack_invalid",
	"the Compose file is invalid: the errors say where and why; POST …/stacks/validate reports the same")

// Validate validates a Compose file for the project with the ID, as saving
// it as a revision of the stack with the name would, without saving it,
// and returns the report. The caller needs stacks.read. A name, when set,
// checks the lengths of the names that Swarm derives from it.
func (s *Service) Validate(ctx context.Context, projectID, content, stackName string) (compose.Report, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return compose.Report{}, err
	}
	var nameErr error
	if stackName != "" {
		if nameErr = checkName(stackName); nameErr != nil {
			nameErr = invalid("body.stack_name", "isn't a stack's name: 1 to 24 lower-case letters, digits and hyphens")
		}
	}
	if err := apperr.JoinValidation(checkContent(content), nameErr); err != nil {
		return compose.Report{}, err
	}
	return s.validate(ctx, projectID, content, stackName)
}

// validate runs the validation of Compose.
func (s *Service) validate(ctx context.Context, projectID, content, stackName string) (compose.Report, error) {
	r, err := compose.Validate(content, compose.Options{
		StackName: stackName,
		Kinds: func(names []string) (map[string]bool, error) {
			if s.vars == nil {
				return map[string]bool{}, nil
			}
			return s.vars.Kinds(ctx, projectID, names)
		},
	})
	if err != nil {
		return compose.Report{}, fmt.Errorf("stacks: validate a Compose file: %w", err)
	}
	return r, nil
}

// checkCompose returns ErrInvalid, with the report's errors, unless the
// file passes the validation of Compose for the stack.
func (s *Service) checkCompose(ctx context.Context, projectID, content, stackName string) error {
	r, err := s.validate(ctx, projectID, content, stackName)
	if err != nil {
		return err
	}
	if r.Valid {
		return nil
	}
	return InvalidError(r)
}

// MissingVariable is a variable that a stack needs, and that neither its
// project nor the platform has.
type MissingVariable struct {
	Name string
	// Secret is whether the stack passes it as a Swarm secret, and never
	// interpolates it, so that it may be a secret variable.
	Secret bool
}

// Missing returns the variables that the latest revisions of the project's
// stacks need, and neither the project nor the platform has, by the stacks'
// IDs, each stack's by name: with them missing, a deploy is refused. The
// stacks that miss none aren't among them. The caller needs stacks.read, as
// for Validate, which says the same of one file.
func (s *Service) Missing(ctx context.Context, projectID string) (map[string][]MissingVariable, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return nil, err
	}
	names, err := s.Names(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string][]MissingVariable{}
	for name, id := range names {
		rev, err := s.db.Read().LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: id})
		if errors.Is(err, sql.ErrNoRows) {
			continue // deleted since
		}
		if err != nil {
			return nil, fmt.Errorf("stacks: the latest revision of the stack %s: %w", id, err)
		}
		r, err := s.validate(ctx, projectID, rev.Content, name)
		if err != nil {
			return nil, err
		}
		for _, v := range r.Missing {
			out[id] = append(out[id], MissingVariable{Name: v, Secret: !slices.ContainsFunc(r.References, func(ref compose.Reference) bool {
				return ref.Name == v && ref.Usage != compose.UsageSecret
			})})
		}
	}
	return out, nil
}

// Jobs returns the job services of the latest revisions of the project's
// stacks, replicated-job or global-job, by the stacks' IDs, each stack's by
// name (INV-02): a deploy of the stack runs them again. The stacks without
// one aren't among them. The caller needs stacks.read.
func (s *Service) Jobs(ctx context.Context, projectID string) (map[string][]string, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return nil, err
	}
	names, err := s.Names(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, id := range names {
		rev, err := s.db.Read().LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: id})
		if errors.Is(err, sql.ErrNoRows) {
			continue // deleted since
		}
		if err != nil {
			return nil, fmt.Errorf("stacks: the latest revision of the stack %s: %w", id, err)
		}
		jobs, err := compose.Jobs(rev.Content)
		if err != nil {
			return nil, fmt.Errorf("stacks: the services of the latest revision of the stack %s: %w", id, err)
		}
		if len(jobs) > 0 {
			out[id] = jobs
		}
	}
	return out, nil
}

// RevisionJobs returns the job services, by name, of the project's stack's
// revision with the number, which a deploy of it runs again (INV-02), as
// Jobs does a latest revision's: the inventory's restore of the last
// revision that deployed, after a failed deploy, is such a deploy (#243).
// The caller needs
// stacks.read.
func (s *Service) RevisionJobs(ctx context.Context, projectID, stackID string, number int64) ([]string, error) {
	rev, err := s.Revision(ctx, projectID, stackID, number)
	if err != nil {
		return nil, err
	}
	jobs, err := compose.Jobs(rev.Content)
	if err != nil {
		return nil, fmt.Errorf("stacks: the services of revision %d of the stack %s: %w", number, stackID, err)
	}
	return jobs, nil
}

// InvalidError returns ErrInvalid, whose details are the report's errors.
func InvalidError(r compose.Report) error {
	details := make([]apperr.Detail, len(r.Errors))
	for i, p := range r.Errors {
		details[i] = apperr.Detail{Location: p.Location, Message: p.Message, Line: p.Line, Column: p.Column}
	}
	return ErrInvalid.WithDetails(details...)
}

func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func stackOf(row queries.Stack, latest RevisionRef) Stack {
	return Stack{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description, Latest: latest,
		Git:       sourceOf(row),
		CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy,
	}
}

// sourceOf returns where git keeps the stack of the row, or nil.
func sourceOf(row queries.Stack) *gitops.Source {
	if row.GitBindingID == nil {
		return nil
	}
	g := &gitops.Source{
		BindingID: *row.GitBindingID, Path: deref(row.GitPath), Commit: deref(row.GitCommit), Subject: deref(row.GitSubject),
		Detached: row.GitDetached != 0, Missing: row.MissingFromGit != 0, PausedBy: deref(row.GitPausedBy),
		PausedReason: deref(row.GitPausedReason),
	}
	if row.GitPausedAt != nil {
		g.PausedAt = store.TimeFromDB(*row.GitPausedAt)
	}
	return g
}

// managed reports whether git manages the stack of the row.
func managed(row queries.Stack) bool {
	return row.GitBindingID != nil && row.GitDetached == 0
}

func refOf(r queries.StackRevision) RevisionRef {
	return RevisionRef{Number: r.Number, ContentHash: r.ContentHash, CreatedAt: store.TimeFromDB(r.CreatedAt), CreatedBy: r.CreatedBy}
}

func revisionOf(r queries.StackRevision) Revision {
	return Revision{
		ID: r.ID, StackID: r.StackID, Number: r.Number, Description: r.Description, ContentType: r.ContentType,
		Content: r.Content, ContentHash: r.ContentHash, Source: r.Source, SourceReference: deref(r.SourceReference),
		RestoredFrom: deref(r.RestoredFrom), GitCommit: deref(r.GitCommit), GitSubject: deref(r.GitSubject),
		CreatedAt: store.TimeFromDB(r.CreatedAt), CreatedBy: r.CreatedBy,
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// List returns the project's stacks, in the order of their IDs, after the
// one with the ID after, at most limit. The caller needs stacks.read.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Stack, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListStacks(ctx, queries.ListStacksParams{ProjectID: projectID, After: after, RowLimit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("stacks: list the stacks of the project %s: %w", projectID, err)
	}
	out := make([]Stack, len(rows))
	for i, r := range rows {
		out[i] = stackOf(queries.Stack{
			ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Description: r.Description, CreatedAt: r.CreatedAt,
			CreatedBy: r.CreatedBy, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy, GitBindingID: r.GitBindingID,
			GitPath: r.GitPath, GitCommit: r.GitCommit, GitSubject: r.GitSubject, GitHash: r.GitHash,
			GitDetached: r.GitDetached, MissingFromGit: r.MissingFromGit, GitPausedAt: r.GitPausedAt,
			GitPausedBy: r.GitPausedBy, GitPausedReason: r.GitPausedReason,
		}, RevisionRef{
			Number: r.LatestNumber, ContentHash: r.LatestContentHash,
			CreatedAt: store.TimeFromDB(r.LatestCreatedAt), CreatedBy: r.LatestCreatedBy,
		})
	}
	return out, nil
}

// Get returns the project's stack with the ID, and its latest revision,
// with its content. The caller needs stacks.read.
func (s *Service) Get(ctx context.Context, projectID, id string) (Stack, Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return Stack{}, Revision{}, err
	}
	return s.get(ctx, s.db.Read(), projectID, id)
}

// get reads the stack and its latest revision through q.
func (s *Service) get(ctx context.Context, q *queries.Queries, projectID, id string) (Stack, Revision, error) {
	row, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Stack{}, Revision{}, stackErrors.Translate(err)
	}
	latest, err := q.LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: id})
	if err != nil {
		return Stack{}, Revision{}, fmt.Errorf("stacks: the latest revision of %s: %w", id, err)
	}
	return stackOf(row, refOf(latest)), revisionOf(latest), nil
}

// Create creates a stack in the project, with revision 1 of the content,
// and returns it with that revision. The caller needs stacks.create. A
// name that another stack of the project has is ErrNameTaken.
func (s *Service) Create(ctx context.Context, projectID string, ns NewStack) (Stack, Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksCreate, projectID); err != nil {
		return Stack{}, Revision{}, err
	}
	if err := CheckNewStack(ns); err != nil {
		return Stack{}, Revision{}, err
	}
	if err := s.checkCompose(ctx, projectID, ns.Content, ns.Name); err != nil {
		return Stack{}, Revision{}, err
	}
	var (
		st  Stack
		rev Revision
	)
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		st, rev, err = s.CreateTx(ctx, q, projectID, ids.New(), ns)
		return err
	})
	if err != nil {
		return Stack{}, Revision{}, fmt.Errorf("stacks: create a stack in the project %s: %w", projectID, err)
	}
	return st, rev, nil
}

// CheckNewStack returns a validation error unless ns's name, description,
// content and revision 1's description are a new stack's, as Create checks
// them before the validation of Compose. It checks no permission.
func CheckNewStack(ns NewStack) error {
	return apperr.JoinValidation(checkName(ns.Name), projects.CheckDescription(ns.Description),
		checkContent(ns.Content), revisionDescription(ns.RevisionDescription, "body.revision_description"))
}

// CheckNameFree returns ErrNameTaken when the project has a stack with the
// name, as q reads it, so that a create that deploys too is refused before
// its deploy's checks (#244); the transaction's unique index refuses a racing
// one. It checks no permission.
func (s *Service) CheckNameFree(ctx context.Context, q *queries.Queries, projectID, name string) error {
	_, err := q.GetStackByName(ctx, queries.GetStackByNameParams{ProjectID: projectID, Name: name})
	switch {
	case err == nil:
		return ErrNameTaken
	case errors.Is(err, sql.ErrNoRows):
		return nil
	}
	return fmt.Errorf("stacks: the stack %s of the project %s: %w", name, projectID, err)
}

// CreateTx creates, through q, the stack with the ID in the project, with
// revision 1 of ns's content, by the caller, as Create does, and as a create
// that deploys too (#244), and returns it with that revision. A name that
// another stack of the project has is ErrNameTaken. It checks no permission,
// and validates nothing: the caller has, as CheckNewStack and the validation
// of Compose do.
func (s *Service) CreateTx(ctx context.Context, q *queries.Queries, projectID, id string, ns NewStack) (Stack, Revision, error) {
	by, now := request.FromContext(ctx).Principal.ID, store.TimeToDB(s.now())
	row, err := q.CreateStack(ctx, queries.CreateStackParams{
		ID: id, ProjectID: projectID, Name: ns.Name, Description: ns.Description, CreatedAt: now, CreatedBy: by,
	})
	if err != nil {
		return Stack{}, Revision{}, stackErrors.Translate(err)
	}
	if err := s.audit.Record(ctx, q, audit.Event{
		Action: audit.StackCreated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
		Details: audit.Details{"name": ns.Name},
	}); err != nil {
		return Stack{}, Revision{}, err
	}
	rev, err := s.addRevision(ctx, q, projectID, id, newRevision{content: ns.Content, description: ns.RevisionDescription,
		source: cmp.Or(ns.Source, SourceAPI)}, now, by)
	if err != nil {
		return Stack{}, Revision{}, err
	}
	return stackOf(row, refOf(rev)), revisionOf(rev), nil
}

// revisionDescription checks a revision's description, at the location.
func revisionDescription(d, location string) error {
	if err := projects.CheckDescription(d); err != nil {
		var e *apperr.Error
		if errors.As(err, &e) && len(e.Details) > 0 {
			return invalid(location, e.Details[0].Message)
		}
		return err
	}
	return nil
}

// newRevision is a revision that addRevision stores.
type newRevision struct {
	content, description, source string
	// restoredFrom is the number of the revision that a restore copies.
	restoredFrom int64
	// git is the sync that writes a revision of the source git (GIT-03),
	// which the master records, by system.
	git *gitops.Write
	// details are more of the audit event's details.
	details audit.Details
}

// addRevision stores a revision of the stack through q, numbered one more
// than its highest, records stack.revision_created, and touches the stack.
func (s *Service) addRevision(ctx context.Context, q *queries.Queries, projectID, stackID string, r newRevision,
	now int64, by string) (queries.StackRevision, error) {
	params := queries.CreateStackRevisionParams{
		ID: ids.New(), ProjectID: projectID, StackID: stackID, Description: r.description, ContentType: ContentType,
		Content: r.content, ContentHash: contentHash(r.content), Source: r.source, CreatedAt: now, CreatedBy: by,
	}
	if r.restoredFrom > 0 {
		params.RestoredFrom = &r.restoredFrom
	}
	if r.git != nil {
		params.GitCommit, params.GitSubject = &r.git.Commit.Commit, &r.git.Commit.Subject
	}
	rev, err := q.CreateStackRevision(ctx, params)
	if err != nil {
		return queries.StackRevision{}, err
	}
	if err := q.TouchStack(ctx, queries.TouchStackParams{ProjectID: projectID, ID: stackID, UpdatedAt: now, UpdatedBy: by}); err != nil {
		return queries.StackRevision{}, err
	}
	var from any
	if r.restoredFrom > 0 {
		from = r.restoredFrom
	}
	ev := audit.Event{
		Action: audit.StackRevisionCreated, ProjectID: projectID, TargetType: TargetType, TargetID: stackID,
		Details: audit.Details{"number": rev.Number, "source": r.source, "restored_from": from, "content_hash": rev.ContentHash},
	}
	if r.git != nil {
		ev.Actor = audit.System
		maps.Copy(ev.Details, r.git.Details())
	}
	maps.Copy(ev.Details, r.details)
	return rev, s.audit.Record(ctx, q, ev)
}

// Update changes the project's stack's description, and returns the stack.
// The caller needs stacks.update. A stack's name never changes.
func (s *Service) Update(ctx context.Context, projectID, id string, description *string) (Stack, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksUpdate, projectID); err != nil {
		return Stack{}, err
	}
	if description != nil {
		if err := projects.CheckDescription(*description); err != nil {
			return Stack{}, err
		}
	}
	var st Stack
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, _, err := s.get(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		if cur.ManagedByGit() {
			return ErrManagedByGit
		}
		if description == nil || *description == cur.Description {
			st = cur
			return nil
		}
		row, err := q.UpdateStackDescription(ctx, queries.UpdateStackDescriptionParams{
			ProjectID: projectID, ID: id, Description: *description,
			UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return stackErrors.Translate(err)
		}
		st = stackOf(row, cur.Latest)
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.StackUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"fields": []string{"description"}},
		})
	})
	if err != nil {
		return Stack{}, fmt.Errorf("stacks: update the stack %s: %w", id, err)
	}
	return st, nil
}

// Delete deletes the project's stack, with its revisions, deployments and
// their output. It never touches the cluster. The caller needs
// stacks.delete. A deployment queued or running is ErrDeploymentInProgress,
// and a stack that may be deployed ErrDeployed.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.StacksDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: id})
		if err != nil {
			return stackErrors.Translate(err)
		}
		if managed(cur) {
			return ErrManagedByGit
		}
		active, err := q.ActiveStackDeployments(ctx, queries.ActiveStackDeploymentsParams{ProjectID: projectID, StackID: &id})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			return ErrDeploymentInProgress.WithDetails(apperr.Detail{Location: "deployment_id", Message: active[0]})
		}
		deployed, err := MayBeDeployed(ctx, q, projectID, id)
		if err != nil {
			return err
		}
		if deployed {
			return ErrDeployed
		}
		row, err := q.DeleteStack(ctx, queries.DeleteStackParams{ProjectID: projectID, ID: id})
		if err != nil {
			return stackErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.StackDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("stacks: delete the stack %s: %w", id, err)
	}
	return nil
}

// Revisions returns the project's stack's revisions, newest first, those
// numbered below before (0 for the newest), at most limit, without their
// content. The caller needs stacks.read.
func (s *Service) Revisions(ctx context.Context, projectID, stackID string, before int64, limit int) ([]Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return nil, err
	}
	if _, err := s.db.Read().GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: stackID}); err != nil {
		return nil, stackErrors.Translate(err)
	}
	if before <= 0 {
		before = 1<<62 - 1
	}
	rows, err := s.db.Read().ListStackRevisions(ctx, queries.ListStackRevisionsParams{
		ProjectID: projectID, StackID: stackID, Before: before, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("stacks: list the revisions of %s: %w", stackID, err)
	}
	out := make([]Revision, len(rows))
	for i, r := range rows {
		out[i] = revisionOf(queries.StackRevision{
			ID: r.ID, ProjectID: r.ProjectID, StackID: r.StackID, Number: r.Number, Description: r.Description,
			ContentType: r.ContentType, ContentHash: r.ContentHash, Source: r.Source, SourceReference: r.SourceReference,
			RestoredFrom: r.RestoredFrom, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, GitCommit: r.GitCommit,
			GitSubject: r.GitSubject,
		})
	}
	return out, nil
}

// Revision returns the project's stack's revision with the number, with
// its content. The caller needs stacks.read.
func (s *Service) Revision(ctx context.Context, projectID, stackID string, number int64) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksRead, projectID); err != nil {
		return Revision{}, err
	}
	if _, err := s.db.Read().GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: stackID}); err != nil {
		return Revision{}, stackErrors.Translate(err)
	}
	r, err := s.db.Read().GetStackRevision(ctx, queries.GetStackRevisionParams{ProjectID: projectID, StackID: stackID, Number: number})
	if errors.Is(err, sql.ErrNoRows) {
		return Revision{}, ErrRevisionNotFound
	}
	if err != nil {
		return Revision{}, fmt.Errorf("stacks: revision %d of %s: %w", number, stackID, err)
	}
	return revisionOf(r), nil
}

// AddRevision saves a new revision of the project's stack, numbered one more
// than its highest, in one transaction, and returns it. The caller needs
// stacks.update. A BaseRevision that isn't the latest is revision_conflict,
// with the latest number, and the latest revision's content
// ErrRevisionUnchanged.
func (s *Service) AddRevision(ctx context.Context, projectID, stackID string, nr NewRevision) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksUpdate, projectID); err != nil {
		return Revision{}, err
	}
	if err := CheckNewRevision(nr); err != nil {
		return Revision{}, err
	}
	var rev Revision
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		st, err := s.RevisionBase(ctx, q, projectID, stackID, nr)
		if err != nil {
			return err
		}
		if err := s.checkCompose(ctx, projectID, nr.Content, st.Name); err != nil {
			return err
		}
		rev, err = s.addNewRevision(ctx, q, projectID, stackID, nr)
		return err
	})
	if err != nil {
		return Revision{}, fmt.Errorf("stacks: add a revision to %s: %w", stackID, err)
	}
	return rev, nil
}

// CheckNewRevision returns a validation error unless nr's content and
// description are a revision's, as AddRevision checks them before the
// validation of Compose. It checks no permission.
func CheckNewRevision(nr NewRevision) error {
	return apperr.JoinValidation(checkContent(nr.Content), revisionDescription(nr.Description, "body.description"))
}

// RevisionBase returns the project's stack, as q reads it, once it has checked
// that nr may be its new revision, as AddRevision does: the stack must exist
// (ErrNotFound), git mustn't manage it (ErrManagedByGit), nr's BaseRevision,
// when it's set, must be the latest (revision_conflict, naming the latest),
// and its content mustn't be the latest's (ErrRevisionUnchanged). It checks
// no permission, and doesn't validate the content.
func (s *Service) RevisionBase(ctx context.Context, q *queries.Queries, projectID, stackID string, nr NewRevision) (Stack, error) {
	st, latest, err := s.get(ctx, q, projectID, stackID)
	if err != nil {
		return Stack{}, err
	}
	if st.ManagedByGit() {
		return Stack{}, ErrManagedByGit
	}
	if nr.BaseRevision != nil && *nr.BaseRevision != latest.Number {
		return Stack{}, errRevisionConflict.WithDetails(apperr.Detail{
			Location: "body.base_revision", Message: "isn't the latest revision, " + strconv.FormatInt(latest.Number, 10),
		})
	}
	if latest.ContentHash == contentHash(nr.Content) {
		return Stack{}, ErrRevisionUnchanged
	}
	return st, nil
}

// AddRevisionTx saves nr, through q, as the project's stack's new revision,
// by the caller, once RevisionBase allows it in the same transaction, as a
// revision that's deployed too is saved (#244), and returns it. It checks no
// permission, and doesn't validate the content: the caller has, as
// CheckNewRevision and the deploy's plan do.
func (s *Service) AddRevisionTx(ctx context.Context, q *queries.Queries, projectID, stackID string, nr NewRevision) (Revision, error) {
	if _, err := s.RevisionBase(ctx, q, projectID, stackID, nr); err != nil {
		return Revision{}, err
	}
	return s.addNewRevision(ctx, q, projectID, stackID, nr)
}

// addNewRevision stores nr through q, by the caller, with its source.
func (s *Service) addNewRevision(ctx context.Context, q *queries.Queries, projectID, stackID string, nr NewRevision) (Revision, error) {
	rev, err := s.addRevision(ctx, q, projectID, stackID, newRevision{content: nr.Content, description: nr.Description,
		source: cmp.Or(nr.Source, SourceAPI)}, store.TimeToDB(s.now()), request.FromContext(ctx).Principal.ID)
	if err != nil {
		return Revision{}, err
	}
	return revisionOf(rev), nil
}

// Restore saves a new revision of the project's stack with the content of
// its revision with the number, which it names as restored_from, and
// returns it. History never changes. The caller needs stacks.update. Content
// that the latest revision has already is ErrRevisionUnchanged.
func (s *Service) Restore(ctx context.Context, projectID, stackID string, number int64, description string) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksUpdate, projectID); err != nil {
		return Revision{}, err
	}
	if err := revisionDescription(description, "body.description"); err != nil {
		return Revision{}, err
	}
	var rev Revision
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		st, src, err := s.RestoreSource(ctx, q, projectID, stackID, number)
		if err != nil {
			return err
		}
		// An older revision passes the validation of now, as for the
		// project's variables, which may have changed.
		if err := s.checkCompose(ctx, projectID, src.Content, st.Name); err != nil {
			return err
		}
		rev, err = s.RestoreTx(ctx, q, projectID, stackID, src, description)
		return err
	})
	if err != nil {
		return Revision{}, fmt.Errorf("stacks: restore revision %d of %s: %w", number, stackID, err)
	}
	return rev, nil
}

// Names returns the IDs of the project's stacks, by their names, as for
// the views of the cluster (MON-02). It checks no permission: its callers
// have checked theirs.
func (s *Service) Names(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.db.Read().ListStackNames(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("stacks: the names of the stacks of the project %s: %w", projectID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Name] = r.ID
	}
	return out, nil
}

// Current returns the project's stack with the ID, and its latest revision,
// with its content, as q reads them, as for a deployment (DEP-05). It
// checks no permission: the caller has checked its own.
func (s *Service) Current(ctx context.Context, q *queries.Queries, projectID, id string) (Stack, Revision, error) {
	return s.get(ctx, q, projectID, id)
}

// RestoreSource returns the project's stack, and its revision with the
// number, with its content, as q reads them, for a restore: a revision
// that doesn't exist is ErrRevisionNotFound, and one whose content is the
// latest's ErrRevisionUnchanged. It checks no permission, and doesn't
// validate the content: the caller does.
func (s *Service) RestoreSource(ctx context.Context, q *queries.Queries, projectID, stackID string, number int64) (Stack, Revision, error) {
	st, latest, err := s.get(ctx, q, projectID, stackID)
	if err != nil {
		return Stack{}, Revision{}, err
	}
	src, err := q.GetStackRevision(ctx, queries.GetStackRevisionParams{ProjectID: projectID, StackID: stackID, Number: number})
	if errors.Is(err, sql.ErrNoRows) {
		return Stack{}, Revision{}, ErrRevisionNotFound
	}
	if err != nil {
		return Stack{}, Revision{}, err
	}
	if src.ContentHash == latest.ContentHash {
		return Stack{}, Revision{}, ErrRevisionUnchanged
	}
	return st, revisionOf(src), nil
}

// RestoreTx saves, through q, a new revision of the project's stack with
// the content of src, which RestoreSource returned in the same transaction,
// naming it as restored_from, by the caller, and returns it, as Restore
// does, and a restore that deploys too (DEP-05). A stack that git manages may
// be restored, as in an emergency: the restore pauses the binding's
// auto-deploy for it, which the next sync that finds its file changed
// resumes (GIT-03), and its event says so. It checks no permission, and
// doesn't validate the content: the caller does.
func (s *Service) RestoreTx(ctx context.Context, q *queries.Queries, projectID, stackID string, src Revision,
	description string) (Revision, error) {
	row, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: stackID})
	if err != nil {
		return Revision{}, stackErrors.Translate(err)
	}
	r := newRevision{content: src.Content, description: description, source: SourceRestore, restoredFrom: src.Number}
	if managed(row) {
		r.details = audit.Details{"git_auto_deploy_paused": true}
	}
	now, p := store.TimeToDB(s.now()), request.FromContext(ctx).Principal
	rev, err := s.addRevision(ctx, q, projectID, stackID, r, now, p.ID)
	if err != nil {
		return Revision{}, err
	}
	if managed(row) {
		if _, err := q.PauseStackAutoDeploy(ctx, queries.PauseStackAutoDeployParams{
			ProjectID: projectID, ID: stackID, GitPausedAt: &now, GitPausedBy: &p.ID,
			GitPausedReason: new(gitops.PauseReason(src.Number, rev.Number, p.Email, deref(row.GitPath))),
		}); err != nil {
			return Revision{}, err
		}
	}
	return revisionOf(rev), nil
}

// CheckRevisionDescription returns a validation error, at body.description,
// unless the description is one that a revision may have.
func CheckRevisionDescription(d string) error {
	return revisionDescription(d, "body.description")
}

// MayBeDeployed reports whether the project's stack may be in the cluster,
// as q reads its history: when its most recent started deployment, which
// reached a worker, is a deploy, whatever its outcome, or a remove that
// didn't succeed. It never says what's running, only whether the stack may
// have been left in the cluster. Callers run it in their own transactions.
func MayBeDeployed(ctx context.Context, q *queries.Queries, projectID, stackID string) (bool, error) {
	d, err := q.LatestStartedStackDeployment(ctx, queries.LatestStartedStackDeploymentParams{ProjectID: projectID, StackID: &stackID})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stacks: the deployments of %s: %w", stackID, err)
	}
	return d.Action != ActionRemove || d.Status != StatusSucceeded, nil
}

// deleteGuard refuses to delete a project with a deployment queued or
// running, with ErrDeploymentInProgress, naming each: a detail
// deployment.<id>, whose message is its stack's name (DEP-05). Otherwise it
// refuses while any of its stacks may be deployed, naming each: a detail
// stack.<id>, whose message is the name.
func (s *Service) deleteGuard(ctx context.Context, q *queries.Queries, projectID string) error {
	active, err := q.ActiveProjectDeployments(ctx, projectID)
	if err != nil {
		return fmt.Errorf("stacks: the active deployments of the project %s: %w", projectID, err)
	}
	if len(active) > 0 {
		details := make([]apperr.Detail, len(active))
		for i, r := range active {
			details[i] = apperr.Detail{Location: "deployment." + r.ID, Message: r.Name}
		}
		return ErrDeploymentInProgress.WithDetails(details...)
	}
	rows, err := q.DeployedStacks(ctx, projectID)
	if err != nil {
		return fmt.Errorf("stacks: the deployed stacks of the project %s: %w", projectID, err)
	}
	if len(rows) == 0 {
		return nil
	}
	details := make([]apperr.Detail, len(rows))
	for i, r := range rows {
		details[i] = apperr.Detail{Location: "stack." + r.ID, Message: r.Name}
	}
	return errStacksDeployed.WithDetails(details...)
}

const (
	// pruneEvery is how often the retention job runs.
	pruneEvery = 24 * time.Hour
	// pruneBatch is how many deployments a transaction deletes at most.
	pruneBatch = 100
)

// Prune deletes the deployments that finished before the time, with their
// output, in batches, but never a stack's most recent started deployment,
// which MayBeDeployed needs, and returns how many it deleted.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteFinishedStackDeploymentsBefore(ctx, queries.DeleteFinishedStackDeploymentsBeforeParams{
				Before: new(store.TimeToDB(before)), RowLimit: pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("stacks: delete the deployments that finished before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < pruneBatch {
			return total, nil
		}
	}
}

// RetentionJob returns the lifecycle component that deletes the finished
// deployments older than the retention, at startup and then every day.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.log, "deployment retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx, s.now().Add(-s.cfg.Retention))
		if n > 0 {
			s.log.Info("deleted the deployments past their retention", "count", n, "retention", s.cfg.Retention.String())
		}
		return err
	})
}
