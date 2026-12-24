// Package resources is a Kubernetes project's resources (K8S-05, DESIGN §8.1):
// each a named YAML file of one or more Kubernetes objects, such as a
// Deployment and its Service, with immutable revisions, numbered from 1,
// the highest of which is its desired state, as a Swarm project's stacks
// (DEP-01). A revision is validated when it's saved (package manifest), and
// the objects of each resource's latest revision are stored with it, so
// that an object belongs to one resource of the project, however many
// requests race. K8S-06 deploys them.
//
// A Kubernetes project's resources may come from git (GIT-03): each
// <namespace>/<name>.yaml or .yml in its binding's folder is the resource
// named after the file, whose default namespace is the folder, which each
// sync writes as revisions, with the source git, and which can't be
// changed otherwise while git manages it (ErrManagedByGit). Detach makes it
// a normal resource again, and Attach hands it back to git. A restore of an
// older revision is still allowed, as in an emergency: it pauses the
// binding's auto-deploy for the resource, until its file changes.
package resources

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/resources/manifest"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// TargetType is the target type of the audit events about resources.
const TargetType = "resource"

// MaxContentBytes bounds a revision's content.
const MaxContentBytes = 1 << 20

// The sources of revisions.
const (
	SourceSave    = "save"
	SourceRestore = "restore"
	// SourceGit is a sync's of the resource's git binding (GIT-03).
	SourceGit = "git"
)

// nameForm is a resource's name.
var nameForm = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Resource is a resource, with its latest revision.
type Resource struct {
	ID          string
	ProjectID   string
	Name        string
	Description string
	// Namespace is the default namespace of its objects that name none, or
	// "".
	Namespace string
	Latest    RevisionRef
	// Git is where git keeps the resource, or nil for one that didn't come
	// from git, or whose binding was deleted (GIT-03).
	Git       *gitops.Source
	CreatedAt time.Time
	// CreatedBy is the ID of the user who created the resource: for one
	// that came from git, its binding's user.
	CreatedBy string
	UpdatedAt time.Time
	UpdatedBy string
}

// ManagedByGit reports whether git manages the resource: then it changes
// only with its file.
func (r Resource) ManagedByGit() bool { return r.Git.Managed() }

// RevisionRef is what a resource shows of its latest revision.
type RevisionRef struct {
	Number      int64
	ContentHash string
	CreatedAt   time.Time
	CreatedBy   string
}

// Revision is a revision of a resource. Lists leave Content empty.
type Revision struct {
	ID          string
	ResourceID  string
	Number      int64
	Description string
	ContentType string
	Content     string
	ContentHash string
	Source      string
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

// Object is an object of a resource's latest revision, or a missing one:
// a cluster-scoped object that its deploys left in the cluster, which the
// latest revision no longer has, and no deploy deletes (K8S-14). Namespace
// is "" for a cluster-scoped object.
type Object struct {
	Group, Version, Kind, Namespace, Name string
	Missing                               bool
}

// NewResource is what Create needs.
type NewResource struct {
	Name, Description, Namespace, Content, RevisionDescription string
}

// NewRevision is what AddRevision needs.
type NewRevision struct {
	Content, Description string
	// BaseRevision must be the latest revision's number: the revision is
	// based on it (optimistic concurrency).
	BaseRevision int64
}

// Update is a change to a resource: the fields that are set change.
type Update struct {
	Description *string
	// Namespace is the new default namespace, "" for none.
	Namespace *string
}

// The errors about resources.
var (
	ErrNotFound         = apperr.New(apperr.NotFound, "resource_not_found", "the resource doesn't exist")
	ErrRevisionNotFound = apperr.New(apperr.NotFound, "revision_not_found", "the resource has no revision with this number")
	ErrNameTaken        = apperr.New(apperr.Conflict, "resource_name_taken", "the project has a resource with this name").
				WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrRevisionUnchanged is a revision whose content is the latest's.
	ErrRevisionUnchanged = apperr.New(apperr.Conflict, "revision_unchanged",
		"the content is the latest revision's: a revision must change it")
	errRevisionConflict = apperr.New(apperr.Conflict, "revision_conflict",
		"base_revision isn't the latest revision: another revision was saved since; start from the latest")
	// ErrInvalid is a file that the validation refuses: its details are
	// the report's errors, each at its line and column, its message
	// starting with its code, such as cluster_scoped_kind.
	ErrInvalid = apperr.New(apperr.Validation, "resource_invalid",
		"the resource's file is invalid: the errors say where and why; POST …/resources/validate reports the same")
	// ErrDeploymentInProgress is a deployment of the resource that's queued
	// or running, which a deploy, an undeploy or a deletion waits for: its
	// detail names it.
	ErrDeploymentInProgress = apperr.New(apperr.Conflict, "deployment_in_progress",
		"a deployment of the resource is queued or running: wait for it, or cancel it")
	// ErrDeployed refuses to delete a resource that may be in the cluster.
	ErrDeployed = apperr.New(apperr.Conflict, "resource_deployed",
		"the resource may be deployed: undeploy it first (POST …/undeploy), which removes its objects from the "+
			"cluster; deleting a resource never touches the cluster")
	// errObjectOwned is an object that another resource took meanwhile.
	errObjectOwned = apperr.New(apperr.Conflict, manifest.CodeObjectOwned,
		"an object of the file is another resource's, which saved it meanwhile: an object belongs to one resource")
	// ErrManagedByGit is a change of a resource that git manages (GIT-03).
	ErrManagedByGit = apperr.New(apperr.Conflict, gitops.CodeManagedByGit,
		"the resource is managed by git: change its file in the repository, or detach the resource first")
	// ErrNotFromGit is a detach or an attach of a resource that no
	// binding's folder holds.
	ErrNotFromGit = apperr.New(apperr.Conflict, "resource_not_from_git",
		"the resource didn't come from git, or its binding was deleted: there's nothing to detach it from, or attach it to")
)

// resourceErrors translates the errors of the resources queries.
var resourceErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"resources.project_id, resources.name": ErrNameTaken,
		"resource_objects.project_id, resource_objects.api_group, resource_objects.kind, resource_objects.namespace, " +
			"resource_objects.name": errObjectOwned,
	},
}

// Variables tell, of the named variables that a project or the platform has,
// whether each is secret: the variables service's (DEP-02).
type Variables interface {
	Kinds(ctx context.Context, projectID string, names []string) (map[string]bool, error)
}

// Publisher publishes the changes of resources.
type Publisher interface {
	// Updated publishes the resource, or its deletion, once the
	// transaction that ctx is in commits.
	Updated(ctx context.Context, r Resource, deleted bool) error
}

// Service stores the resources and their revisions. It's safe for
// concurrent use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	vars  Variables
	audit *audit.Recorder
	pub   Publisher
	now   func() time.Time
	// git reads a binding's folder again for Attach, once FollowGit set it
	// (GIT-03).
	git *gitops.Service
}

// New returns a Service of the resources in db, which validates their files
// against the project's namespaces and the variables that it can use, and
// publishes its changes with pub.
func New(db *store.DB, roles *rbac.Service, vars Variables, recorder *audit.Recorder, pub Publisher) *Service {
	return &Service{db: db, rbac: roles, vars: vars, audit: recorder, pub: pub, now: time.Now}
}

// invalid returns the validation error of the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// ValidName reports whether name is a resource's name: 1 to 63 lower-case
// letters, digits and hyphens, starting with a letter.
func ValidName(name string) bool { return nameForm.MatchString(name) }

// checkName returns a validation error unless name is a resource's name.
func checkName(location, name string) error {
	if !nameForm.MatchString(name) {
		return invalid(location, "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter")
	}
	return nil
}

// checkContent returns a validation error unless content is at most
// MaxContentBytes; the validation of the file comes after.
func checkContent(content string) error {
	if len(content) > MaxContentBytes {
		return invalid("body.content", "is longer than "+strconv.Itoa(MaxContentBytes)+" bytes")
	}
	return nil
}

// checkNamespace returns a validation error unless namespace, a default
// namespace, is "" or one of the project's.
func (s *Service) checkNamespace(ctx context.Context, projectID, location, namespace string) error {
	if namespace == "" {
		return nil
	}
	names, err := s.namespaces(ctx, projectID)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == namespace {
			return nil
		}
	}
	return apperr.New(apperr.Validation, manifest.CodeNamespaceUnknown, "the project has no namespace "+namespace).
		WithDetails(apperr.Detail{Location: location, Message: "isn't a namespace of the project's: create it first"})
}

// namespaces returns the names of the project's namespaces.
func (s *Service) namespaces(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.db.Read().ProjectNamespaces(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("resources: the namespaces of the project %s: %w", projectID, err)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Name
	}
	return out, nil
}

// Namespaces returns the names of the project's namespaces, checking no
// permission: the deploy planner's (K8S-06).
func (s *Service) Namespaces(ctx context.Context, projectID string) ([]string, error) {
	return s.namespaces(ctx, projectID)
}

// Check validates a file for the project's resource with the ID, "" for a
// new one, with the default namespace, as a save does, checking no
// permission: the deploy planner's, which validates a revision again
// (K8S-06).
func (s *Service) Check(ctx context.Context, projectID, resourceID, namespace, content string) (manifest.Report, error) {
	return s.validate(ctx, projectID, resourceID, namespace, content)
}

// Find returns the project's resource and its revision with the number,
// its latest when it's 0, with its content, checking no permission, as q
// reads them: the deployments' (K8S-06).
func (s *Service) Find(ctx context.Context, q *queries.Queries, projectID, id string, number int64) (Resource, Revision, error) {
	row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Resource{}, Revision{}, resourceErrors.Translate(err)
	}
	latest, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: id})
	if err != nil {
		return Resource{}, Revision{}, resourceErrors.Translate(err)
	}
	rev := latest
	if number != 0 && number != latest.Number {
		rev, err = q.GetResourceRevision(ctx, queries.GetResourceRevisionParams{ProjectID: projectID, ResourceID: id, Number: number})
		if errors.Is(err, sql.ErrNoRows) {
			return Resource{}, Revision{}, ErrRevisionNotFound
		}
		if err != nil {
			return Resource{}, Revision{}, fmt.Errorf("resources: the revision %d of the resource %s: %w", number, id, err)
		}
	}
	return resourceOf(row, refOf(latest)), revisionOf(rev), nil
}

// MayBeDeployed reports whether the project's resource may be in the
// cluster, as q reads its history, by stacks.MayBeDeployed's rule: when
// its most recent started deployment, which reached a worker, is a deploy,
// whatever its outcome, or a remove that didn't succeed (K8S-06). A
// removal that kept PVCs succeeded: the PVCs stay as a stack's volumes do.
func MayBeDeployed(ctx context.Context, q *queries.Queries, projectID, resourceID string) (bool, error) {
	d, err := q.LatestStartedResourceDeployment(ctx, queries.LatestStartedResourceDeploymentParams{
		ProjectID: projectID, ResourceID: &resourceID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("resources: the deployments of %s: %w", resourceID, err)
	}
	return d.Action != "remove" || d.Status != "succeeded", nil
}

// Validate validates a file for the project with the ID, as saving it as a
// revision of the resource with the name, with the default namespace, would,
// without saving it, and returns the report. The caller needs
// resources.read. Without a name, every resource's objects are another's.
func (s *Service) Validate(ctx context.Context, projectID, name, namespace, content string) (manifest.Report, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesRead, projectID); err != nil {
		return manifest.Report{}, err
	}
	var nameErr error
	if name != "" {
		nameErr = checkName("body.name", name)
	}
	if err := apperr.JoinValidation(checkContent(content), nameErr); err != nil {
		return manifest.Report{}, err
	}
	self := ""
	if name != "" {
		if id, err := s.idOf(ctx, projectID, name); err == nil {
			self = id
		}
	}
	return s.validate(ctx, projectID, self, namespace, content)
}

// idOf returns the ID of the project's resource with the name.
func (s *Service) idOf(ctx context.Context, projectID, name string) (string, error) {
	id, err := s.db.Read().ResourceIDByName(ctx, queries.ResourceIDByNameParams{ProjectID: projectID, Name: name})
	if err != nil {
		return "", resourceErrors.Translate(err)
	}
	return id, nil
}

// ClusterKinds returns the cluster-scoped kinds that the project's
// resources may hold (K8S-14), checking no permission: the deploy
// planner's.
func (s *Service) ClusterKinds(ctx context.Context, projectID string) ([]protocol.KubeGroupKind, error) {
	row, err := s.db.Read().GetProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("resources: the project %s: %w", projectID, err)
	}
	return projects.ClusterKindsOf(row.ClusterKinds)
}

// validate validates a file for the resource with the ID self, "" for a new
// one, whose own objects aren't another's, against the project's allowed
// cluster-scoped kinds.
func (s *Service) validate(ctx context.Context, projectID, self, namespace, content string) (manifest.Report, error) {
	kinds, err := s.ClusterKinds(ctx, projectID)
	if err != nil {
		return manifest.Report{}, err
	}
	r, err := manifest.Validate(content, manifest.Options{
		DefaultNamespace: namespace,
		ClusterKinds:     kinds,
		Namespaces:       func() ([]string, error) { return s.namespaces(ctx, projectID) },
		Owners: func(keys []manifest.Key) (map[manifest.Key]string, error) {
			rows, err := s.db.Read().ProjectResourceObjects(ctx, queries.ProjectResourceObjectsParams{
				ProjectID: projectID, ResourceID: self,
			})
			if err != nil {
				return nil, err
			}
			want := map[manifest.Key]bool{}
			for _, k := range keys {
				want[k] = true
			}
			out := map[manifest.Key]string{}
			for _, row := range rows {
				k := manifest.Key{Group: row.ApiGroup, Kind: row.Kind, Namespace: row.Namespace, Name: row.Name}
				if want[k] {
					out[k] = row.ResourceName
				}
			}
			return out, nil
		},
		Kinds: func(names []string) (map[string]bool, error) {
			if s.vars == nil {
				return map[string]bool{}, nil
			}
			return s.vars.Kinds(ctx, projectID, names)
		},
	})
	if err != nil {
		return manifest.Report{}, fmt.Errorf("resources: validate a file: %w", err)
	}
	return r, nil
}

// InvalidError returns ErrInvalid with the report's errors.
func InvalidError(r manifest.Report) error {
	details := make([]apperr.Detail, len(r.Errors))
	for i, p := range r.Errors {
		details[i] = apperr.Detail{Location: p.Location, Message: p.Message, Line: p.Line, Column: p.Column}
	}
	return ErrInvalid.WithDetails(details...)
}

// check validates the file, and returns its objects, or ErrInvalid.
func (s *Service) check(ctx context.Context, projectID, self, namespace, content string) ([]manifest.Object, error) {
	r, err := s.validate(ctx, projectID, self, namespace, content)
	if err != nil {
		return nil, err
	}
	if !r.Valid {
		return nil, InvalidError(r)
	}
	return r.Objects, nil
}

// List returns up to limit of the project's resources, in the order of
// their IDs, from the one after the ID after: those with an object in the
// namespace, when it isn't "". The caller needs resources.read.
func (s *Service) List(ctx context.Context, projectID, namespace, after string, limit int) ([]Resource, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListResources(ctx, queries.ListResourcesParams{
		ProjectID: projectID, After: after, Namespace: namespace, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("resources: list the resources of the project %s: %w", projectID, err)
	}
	out := make([]Resource, len(rows))
	for i, row := range rows {
		out[i] = resourceOf(queries.Resource{
			ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description, Namespace: row.Namespace,
			CreatedAt: row.CreatedAt, CreatedBy: row.CreatedBy, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
			GitBindingID: row.GitBindingID, GitPath: row.GitPath, GitCommit: row.GitCommit, GitSubject: row.GitSubject,
			GitHash: row.GitHash, GitDetached: row.GitDetached, MissingFromGit: row.MissingFromGit,
			GitPausedAt: row.GitPausedAt, GitPausedBy: row.GitPausedBy, GitPausedReason: row.GitPausedReason,
		}, RevisionRef{Number: row.LatestNumber, ContentHash: row.LatestContentHash,
			CreatedAt: store.TimeFromDB(row.LatestCreatedAt), CreatedBy: row.LatestCreatedBy})
	}
	return out, nil
}

// Get returns the project's resource, its latest revision, with its
// content, and its objects. The caller needs resources.read.
func (s *Service) Get(ctx context.Context, projectID, id string) (Resource, Revision, []Object, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesRead, projectID); err != nil {
		return Resource{}, Revision{}, nil, err
	}
	q := s.db.Read()
	row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Resource{}, Revision{}, nil, resourceErrors.Translate(err)
	}
	rev, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: id})
	if err != nil {
		return Resource{}, Revision{}, nil, resourceErrors.Translate(err)
	}
	objs, err := q.ListResourceObjects(ctx, queries.ListResourceObjectsParams{ProjectID: projectID, ResourceID: id})
	if err != nil {
		return Resource{}, Revision{}, nil, fmt.Errorf("resources: the objects of the resource %s: %w", id, err)
	}
	out := make([]Object, len(objs))
	for i, o := range objs {
		out[i] = Object{Group: o.ApiGroup, Version: o.Version, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name,
			Missing: o.Missing == 1}
	}
	return resourceOf(row, refOf(rev)), revisionOf(rev), out, nil
}

// Create creates a resource with its revision 1, and returns them, with its
// objects. The
// caller needs resources.create. A file that the validation refuses is
// ErrInvalid. In one transaction, it stores the resource, its revision and
// its objects, records resource.created and resource.revision_created, and
// publishes resource.updated.
func (s *Service) Create(ctx context.Context, projectID string, nr NewResource) (Resource, Revision, []Object, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesCreate, projectID); err != nil {
		return Resource{}, Revision{}, nil, err
	}
	p, err := s.PrepareResource(ctx, projectID, nr)
	if err != nil {
		return Resource{}, Revision{}, nil, err
	}
	var (
		res  Resource
		rev  Revision
		objs []Object
	)
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		res, rev, objs, err = s.CreateTx(ctx, q, projectID, ids.New(), p)
		return err
	})
	if err != nil {
		return Resource{}, Revision{}, nil, fmt.Errorf("resources: create a resource in the project %s: %w", projectID, err)
	}
	return res, rev, objs, nil
}

// PendingResource is a new resource that PrepareResource validated, which
// CreateTx saves.
type PendingResource struct {
	nr   NewResource
	objs []manifest.Object
}

// PrepareResource validates nr as Create does before it saves anything, and
// returns it for CreateTx, as for a create that deploys too (#244): its
// fields, its default namespace (422 namespace_unknown), its file (422
// ErrInvalid), and its name, which no resource of the project may have
// (ErrNameTaken), whose transaction's unique index refuses a racing one. It
// checks no permission.
func (s *Service) PrepareResource(ctx context.Context, projectID string, nr NewResource) (PendingResource, error) {
	if err := apperr.JoinValidation(checkName("body.name", nr.Name), projects.CheckDescription(nr.Description),
		checkContent(nr.Content), revisionDescription(nr.RevisionDescription, "body.revision_description")); err != nil {
		return PendingResource{}, err
	}
	if err := s.checkNamespace(ctx, projectID, "body.namespace", nr.Namespace); err != nil {
		return PendingResource{}, err
	}
	objs, err := s.check(ctx, projectID, "", nr.Namespace, nr.Content)
	if err != nil {
		return PendingResource{}, err
	}
	switch _, err := s.idOf(ctx, projectID, nr.Name); {
	case err == nil:
		return PendingResource{}, ErrNameTaken
	case !errors.Is(err, ErrNotFound):
		return PendingResource{}, err
	}
	return PendingResource{nr: nr, objs: objs}, nil
}

// CreateTx creates p's resource, with the ID, through q, by the caller, as
// Create does, and as a create that deploys too (#244): it stores the
// resource, its revision 1 and its objects, records resource.created and
// resource.revision_created, and publishes resource.updated, once q's
// transaction commits; and returns them. It checks no permission:
// PrepareResource has validated p.
func (s *Service) CreateTx(ctx context.Context, q *queries.Queries, projectID, id string, p PendingResource) (Resource, Revision,
	[]Object, error) {
	nr, by, now := p.nr, request.FromContext(ctx).Principal.ID, store.TimeToDB(s.now())
	row, err := q.CreateResource(ctx, queries.CreateResourceParams{
		ID: id, ProjectID: projectID, Name: nr.Name, Description: nr.Description, Namespace: nr.Namespace,
		CreatedAt: now, CreatedBy: by,
	})
	if err != nil {
		return Resource{}, Revision{}, nil, resourceErrors.Translate(err)
	}
	if err := s.audit.Record(ctx, q, audit.Event{
		Action: audit.ResourceCreated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
		Details: audit.Details{"name": nr.Name},
	}); err != nil {
		return Resource{}, Revision{}, nil, err
	}
	rev, err := s.addRevision(ctx, q, projectID, id, newRevision{content: nr.Content, description: nr.RevisionDescription,
		source: SourceSave}, p.objs, now, by)
	if err != nil {
		return Resource{}, Revision{}, nil, err
	}
	row.UpdatedAt, row.UpdatedBy = now, by
	if err := s.pub.Updated(ctx, resourceOf(row, refOf(rev)), false); err != nil {
		return Resource{}, Revision{}, nil, err
	}
	return resourceOf(row, refOf(rev)), revisionOf(rev), objectsOf(p.objs), nil
}

// objectsOf returns the file's objects as a resource's, by namespace, kind
// and name, as Get answers them.
func objectsOf(objs []manifest.Object) []Object {
	out := make([]Object, len(objs))
	for i, o := range objs {
		out[i] = Object{Group: o.Group, Version: o.Version, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}
	}
	slices.SortFunc(out, func(a, b Object) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return out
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

// addRevision stores a revision of the resource through q, numbered one
// more than its highest, replaces its objects with the revision's, records
// resource.revision_created, or resource.revision_restored for a restore,
// and touches the resource.
func (s *Service) addRevision(ctx context.Context, q *queries.Queries, projectID, resourceID string, r newRevision,
	objs []manifest.Object, now int64, by string) (queries.ResourceRevision, error) {
	content, source, restoredFrom := r.content, r.source, r.restoredFrom
	params := queries.CreateResourceRevisionParams{
		ID: ids.New(), ProjectID: projectID, ResourceID: resourceID, Description: r.description,
		ContentType: manifest.ContentType, Content: content, ContentHash: contentHash(content), Source: source,
		CreatedAt: now, CreatedBy: by,
	}
	if restoredFrom > 0 {
		params.RestoredFrom = &restoredFrom
	}
	if r.git != nil {
		params.GitCommit, params.GitSubject = &r.git.Commit.Commit, &r.git.Commit.Subject
	}
	rev, err := q.CreateResourceRevision(ctx, params)
	if err != nil {
		return queries.ResourceRevision{}, err
	}
	if err := q.DeleteResourceObjects(ctx, queries.DeleteResourceObjectsParams{ProjectID: projectID, ResourceID: resourceID}); err != nil {
		return queries.ResourceRevision{}, err
	}
	for _, o := range objs {
		// A missing object that the revision has is its again, or this
		// resource's from another's (K8S-14).
		if o.Namespace == "" {
			if err := q.DeleteMissingResourceObject(ctx, queries.DeleteMissingResourceObjectParams{
				ProjectID: projectID, ApiGroup: o.Group, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name,
			}); err != nil {
				return queries.ResourceRevision{}, err
			}
		}
		if err := q.CreateResourceObject(ctx, queries.CreateResourceObjectParams{
			ProjectID: projectID, ResourceID: resourceID, ApiGroup: o.Group, Version: o.Version, Kind: o.Kind,
			Namespace: o.Namespace, Name: o.Name,
		}); err != nil {
			return queries.ResourceRevision{}, resourceErrors.Translate(err)
		}
	}
	if err := q.TouchResource(ctx, queries.TouchResourceParams{ProjectID: projectID, ID: resourceID, UpdatedAt: now, UpdatedBy: by}); err != nil {
		return queries.ResourceRevision{}, err
	}
	ev := audit.Event{
		Action: audit.ResourceRevisionCreated, ProjectID: projectID, TargetType: TargetType, TargetID: resourceID,
		Details: audit.Details{"number": rev.Number, "source": source, "content_hash": rev.ContentHash, "objects": len(objs)},
	}
	if restoredFrom > 0 {
		ev.Action = audit.ResourceRevisionRestored
		ev.Details["restored_from"] = restoredFrom
	}
	if r.git != nil {
		ev.Actor = audit.System
		maps.Copy(ev.Details, r.git.Details())
	}
	maps.Copy(ev.Details, r.details)
	return rev, s.audit.Record(ctx, q, ev)
}

// Update changes the project's resource's description and default
// namespace, and returns it. The caller needs resources.update. A
// resource's name never changes. An update that changes nothing writes
// nothing; another records resource.updated, with the fields that changed,
// and publishes resource.updated.
func (s *Service) Update(ctx context.Context, projectID, id string, upd Update) (Resource, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesUpdate, projectID); err != nil {
		return Resource{}, err
	}
	if upd.Description != nil {
		if err := projects.CheckDescription(*upd.Description); err != nil {
			return Resource{}, err
		}
	}
	if upd.Namespace != nil {
		if err := s.checkNamespace(ctx, projectID, "body.namespace", *upd.Namespace); err != nil {
			return Resource{}, err
		}
	}
	by := request.FromContext(ctx).Principal.ID
	var r Resource
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		if managed(row) {
			return ErrManagedByGit
		}
		rev, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		params := queries.UpdateResourceParams{ProjectID: projectID, ID: id, Description: row.Description,
			Namespace: row.Namespace, UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: by}
		var fields []string
		if upd.Description != nil && *upd.Description != row.Description {
			params.Description = *upd.Description
			fields = append(fields, "description")
		}
		if upd.Namespace != nil && *upd.Namespace != row.Namespace {
			params.Namespace = *upd.Namespace
			fields = append(fields, "namespace")
		}
		r = resourceOf(row, refOf(rev))
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdateResource(ctx, params); err != nil {
			return resourceErrors.Translate(err)
		}
		r = resourceOf(row, refOf(rev))
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: audit.ResourceUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name, "fields": fields},
		}); err != nil {
			return err
		}
		return s.pub.Updated(ctx, r, false)
	})
	if err != nil {
		return Resource{}, fmt.Errorf("resources: update the resource %s: %w", id, err)
	}
	return r, nil
}

// Delete deletes the project's resource, with its revisions and objects:
// never anything in the cluster. The caller needs resources.delete. In one
// transaction, it deletes the resource, records resource.deleted, and
// publishes the deletion. A deployment of it queued or running is
// ErrDeploymentInProgress, and a resource that may be deployed, by
// MayBeDeployed, ErrDeployed (K8S-06).
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		cur, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		if managed(cur) {
			return ErrManagedByGit
		}
		active, err := q.ActiveResourceDeployments(ctx, queries.ActiveResourceDeploymentsParams{ProjectID: projectID, ResourceID: &id})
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
		row, err := q.DeleteResource(ctx, queries.DeleteResourceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: audit.ResourceDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name},
		}); err != nil {
			return err
		}
		return s.pub.Updated(ctx, resourceOf(row, RevisionRef{}), true)
	})
	if err != nil {
		return fmt.Errorf("resources: delete the resource %s: %w", id, err)
	}
	return nil
}

// Revisions returns up to limit of the project's resource's revisions,
// newest first, numbered below before, or from the latest when before is 0,
// without their content. The caller needs resources.read.
func (s *Service) Revisions(ctx context.Context, projectID, resourceID string, before int64, limit int) ([]Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesRead, projectID); err != nil {
		return nil, err
	}
	q := s.db.Read()
	if _, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID}); err != nil {
		return nil, resourceErrors.Translate(err)
	}
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := q.ListResourceRevisions(ctx, queries.ListResourceRevisionsParams{
		ProjectID: projectID, ResourceID: resourceID, Before: before, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("resources: list the revisions of the resource %s: %w", resourceID, err)
	}
	out := make([]Revision, len(rows))
	for i, r := range rows {
		out[i] = revisionOf(queries.ResourceRevision{
			ID: r.ID, ProjectID: r.ProjectID, ResourceID: r.ResourceID, Number: r.Number, Description: r.Description,
			ContentType: r.ContentType, ContentHash: r.ContentHash, Source: r.Source, RestoredFrom: r.RestoredFrom,
			CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, GitCommit: r.GitCommit, GitSubject: r.GitSubject,
		})
	}
	return out, nil
}

// Revision returns the project's resource's revision with the number, with
// its content. The caller needs resources.read.
func (s *Service) Revision(ctx context.Context, projectID, resourceID string, number int64) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesRead, projectID); err != nil {
		return Revision{}, err
	}
	return s.revision(ctx, projectID, resourceID, number)
}

// revision returns the project's resource's revision with the number,
// checking no permission.
func (s *Service) revision(ctx context.Context, projectID, resourceID string, number int64) (Revision, error) {
	q := s.db.Read()
	if _, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID}); err != nil {
		return Revision{}, resourceErrors.Translate(err)
	}
	rev, err := q.GetResourceRevision(ctx, queries.GetResourceRevisionParams{ProjectID: projectID, ResourceID: resourceID, Number: number})
	if errors.Is(err, sql.ErrNoRows) {
		return Revision{}, ErrRevisionNotFound
	}
	if err != nil {
		return Revision{}, fmt.Errorf("resources: the revision %d of the resource %s: %w", number, resourceID, err)
	}
	return revisionOf(rev), nil
}

// AddRevision saves a new revision of the project's resource, based on its
// latest, and returns it. The caller needs resources.update. A base that
// isn't the latest is revision_conflict, content that's the latest's
// ErrRevisionUnchanged, and a file that the validation refuses ErrInvalid.
func (s *Service) AddRevision(ctx context.Context, projectID, resourceID string, nr NewRevision) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesUpdate, projectID); err != nil {
		return Revision{}, err
	}
	p, err := s.PrepareRevision(ctx, projectID, resourceID, nr)
	if err != nil {
		return Revision{}, err
	}
	return s.saveRevision(ctx, p)
}

// PendingRevision is a revision of a resource that PrepareRevision, or
// PrepareRestore, validated, which SaveTx saves.
type PendingRevision struct {
	// Resource is the resource, as it was when the revision was validated.
	Resource Resource
	// Content is the revision's file.
	Content             string
	description, source string
	restoredFrom        int64
	base                *int64
	objs                []manifest.Object
}

// PrepareRevision validates nr as AddRevision does before it saves anything,
// and returns it for SaveTx, as for a revision that's deployed too (#244):
// its content and description, the resource (404 ErrNotFound), git, which
// mustn't manage it (ErrManagedByGit), its file against the resource's
// default namespace (422 ErrInvalid), and its base, which must be the latest
// revision (revision_conflict), whose content it mustn't have
// (ErrRevisionUnchanged), as they are now: SaveTx checks those again. It
// checks no permission.
func (s *Service) PrepareRevision(ctx context.Context, projectID, resourceID string, nr NewRevision) (PendingRevision, error) {
	if err := apperr.JoinValidation(checkContent(nr.Content), revisionDescription(nr.Description, "body.description")); err != nil {
		return PendingRevision{}, err
	}
	return s.prepare(ctx, projectID, resourceID, nr.Content, nr.Description, SourceSave, 0, &nr.BaseRevision)
}

// Restore saves a new revision of the project's resource with the content
// of its revision with the number, and returns it. The caller needs
// resources.update. The content is validated again, as the project's
// namespaces and its other resources may have changed since. A resource
// that git manages may be restored, as in an emergency: the restore pauses
// the binding's auto-deploy for it, which the next sync that finds its file
// changed resumes (GIT-03), and its event says so.
func (s *Service) Restore(ctx context.Context, projectID, resourceID string, number int64, description string) (Revision, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesUpdate, projectID); err != nil {
		return Revision{}, err
	}
	p, err := s.PrepareRestore(ctx, projectID, resourceID, number, description)
	if err != nil {
		return Revision{}, err
	}
	return s.saveRevision(ctx, p)
}

// PrepareRestore validates the restore of the project's resource's revision
// with the number as Restore does before it saves anything, and returns it
// for SaveTx, as for a restore that's deployed too (#253): its description,
// the revision (404), and its content, validated again against the
// resource's default namespace (422 ErrInvalid), which mustn't be the latest
// revision's (ErrRevisionUnchanged), as they are now: SaveTx checks the
// latest again. It checks no permission.
func (s *Service) PrepareRestore(ctx context.Context, projectID, resourceID string, number int64, description string) (PendingRevision, error) {
	if err := revisionDescription(description, "body.description"); err != nil {
		return PendingRevision{}, err
	}
	src, err := s.revision(ctx, projectID, resourceID, number)
	if err != nil {
		return PendingRevision{}, err
	}
	return s.prepare(ctx, projectID, resourceID, src.Content,
		cmp.Or(description, fmt.Sprintf("Restores revision %d.", number)), SourceRestore, number, nil)
}

// prepare validates the content against the resource's default namespace,
// and checks it against the latest revision as it is now, for SaveTx, which
// saves it as the resource's new revision, unless it's the latest's, or base,
// when it's set, isn't the latest's number. A save of a resource that git
// manages is ErrManagedByGit, and a restore of one pauses its auto-deploy.
func (s *Service) prepare(ctx context.Context, projectID, resourceID, content, description, source string, restoredFrom int64,
	base *int64) (PendingRevision, error) {
	row, err := s.db.Read().GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID})
	if err != nil {
		return PendingRevision{}, resourceErrors.Translate(err)
	}
	if source != SourceRestore && managed(row) {
		return PendingRevision{}, ErrManagedByGit
	}
	objs, err := s.check(ctx, projectID, resourceID, row.Namespace, content)
	if err != nil {
		return PendingRevision{}, err
	}
	latest, err := s.db.Read().LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: resourceID})
	if err != nil {
		return PendingRevision{}, resourceErrors.Translate(err)
	}
	if err := checkBase(latest, content, base); err != nil {
		return PendingRevision{}, err
	}
	return PendingRevision{Resource: resourceOf(row, refOf(latest)), Content: content, description: description, source: source,
		restoredFrom: restoredFrom, base: base, objs: objs}, nil
}

// checkBase returns errRevisionConflict when base is set, and isn't the
// latest revision's number, and ErrRevisionUnchanged when the content is the
// latest's.
func checkBase(latest queries.ResourceRevision, content string, base *int64) error {
	switch {
	case base != nil && *base != latest.Number:
		return errRevisionConflict
	case latest.ContentHash == contentHash(content):
		return ErrRevisionUnchanged
	}
	return nil
}

// saveRevision saves p in a transaction of its own.
func (s *Service) saveRevision(ctx context.Context, p PendingRevision) (Revision, error) {
	var rev Revision
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		rev, err = s.SaveTx(ctx, q, p)
		return err
	})
	if err != nil {
		return Revision{}, fmt.Errorf("resources: save a revision of the resource %s: %w", p.Resource.ID, err)
	}
	return rev, nil
}

// SaveTx saves p, through q, as its resource's new revision, by the caller,
// as AddRevision and Restore do, and as a revision, or a restore, that's
// deployed too (#244, #253), and returns it. In q's transaction, it checks
// again that git doesn't manage the resource, but for a restore, which
// pauses its auto-deploy, and p's base and content against the latest
// revision; it replaces the resource's objects with the revision's, and
// publishes resource.updated, once the transaction commits. It checks no
// permission: PrepareRevision, or PrepareRestore, has validated p.
func (s *Service) SaveTx(ctx context.Context, q *queries.Queries, p PendingRevision) (Revision, error) {
	projectID, resourceID := p.Resource.ProjectID, p.Resource.ID
	principal, now := request.FromContext(ctx).Principal, store.TimeToDB(s.now())
	by := principal.ID
	row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID})
	if err != nil {
		return Revision{}, resourceErrors.Translate(err)
	}
	paused := p.source == SourceRestore && managed(row)
	if p.source != SourceRestore && managed(row) {
		return Revision{}, ErrManagedByGit
	}
	latest, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: resourceID})
	if err != nil {
		return Revision{}, resourceErrors.Translate(err)
	}
	if err := checkBase(latest, p.Content, p.base); err != nil {
		return Revision{}, err
	}
	r := newRevision{content: p.Content, description: p.description, source: p.source, restoredFrom: p.restoredFrom}
	if paused {
		r.details = audit.Details{"git_auto_deploy_paused": true}
	}
	rev, err := s.addRevision(ctx, q, projectID, resourceID, r, p.objs, now, by)
	if err != nil {
		return Revision{}, err
	}
	if paused {
		if _, err := q.PauseResourceAutoDeploy(ctx, queries.PauseResourceAutoDeployParams{
			ProjectID: projectID, ID: resourceID, GitPausedAt: &now, GitPausedBy: &by,
			GitPausedReason: new(gitops.PauseReason(p.restoredFrom, rev.Number, principal.Email, deref(row.GitPath))),
		}); err != nil {
			return Revision{}, err
		}
		if row, err = q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: resourceID}); err != nil {
			return Revision{}, err
		}
	}
	row.UpdatedAt, row.UpdatedBy = now, by
	if err := s.pub.Updated(ctx, resourceOf(row, refOf(rev)), false); err != nil {
		return Revision{}, err
	}
	return revisionOf(rev), nil
}

func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func resourceOf(row queries.Resource, latest RevisionRef) Resource {
	return Resource{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description, Namespace: row.Namespace,
		Latest: latest, Git: sourceOf(row), CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy,
	}
}

// sourceOf returns where git keeps the resource of the row, or nil.
func sourceOf(row queries.Resource) *gitops.Source {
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

// managed reports whether git manages the resource of the row.
func managed(row queries.Resource) bool {
	return row.GitBindingID != nil && row.GitDetached == 0
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func refOf(rev queries.ResourceRevision) RevisionRef {
	return RevisionRef{Number: rev.Number, ContentHash: rev.ContentHash, CreatedAt: store.TimeFromDB(rev.CreatedAt),
		CreatedBy: rev.CreatedBy}
}

func revisionOf(rev queries.ResourceRevision) Revision {
	r := Revision{
		ID: rev.ID, ResourceID: rev.ResourceID, Number: rev.Number, Description: rev.Description,
		ContentType: rev.ContentType, Content: rev.Content, ContentHash: rev.ContentHash, Source: rev.Source,
		GitCommit: deref(rev.GitCommit), GitSubject: deref(rev.GitSubject),
		CreatedAt: store.TimeFromDB(rev.CreatedAt), CreatedBy: rev.CreatedBy,
	}
	if rev.RestoredFrom != nil {
		r.RestoredFrom = *rev.RestoredFrom
	}
	return r
}

// SetMissing records, through q, the cluster-scoped objects of the
// project's resource that the cluster keeps, though its latest revision
// hasn't them, as a deploy's or an undeploy's end says (K8S-14): they
// replace its missing objects. An object that the project's resources have
// otherwise, the resource's latest revision again, or another's, stays
// theirs. It checks no permission: the deployments'.
func SetMissing(ctx context.Context, q *queries.Queries, projectID, resourceID string, kept []protocol.KubeObjectID) error {
	if err := q.DeleteMissingResourceObjects(ctx, queries.DeleteMissingResourceObjectsParams{
		ProjectID: projectID, ResourceID: resourceID,
	}); err != nil {
		return fmt.Errorf("resources: the missing objects of %s: %w", resourceID, err)
	}
	for _, o := range kept {
		if o.Namespace != "" {
			continue
		}
		if err := q.CreateMissingResourceObject(ctx, queries.CreateMissingResourceObjectParams{
			ProjectID: projectID, ResourceID: resourceID, ApiGroup: o.Group, Kind: o.Kind, Namespace: "", Name: o.Name,
		}); err != nil {
			return fmt.Errorf("resources: the missing object %s of %s: %w", o, resourceID, err)
		}
	}
	return nil
}

// ObjectOwners returns the names of the project's resources whose latest
// revisions declare each object, by its kind, namespace and name,
// "Deployment shop/web", as for the inventory's objects that no resource
// deployed (K8S-10). It checks no permission: its callers have checked
// theirs.
func (s *Service) ObjectOwners(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.db.Read().ProjectResourceObjects(ctx, queries.ProjectResourceObjectsParams{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("resources: the objects of the resources of the project %s: %w", projectID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Kind+" "+r.Namespace+"/"+r.Name] = r.ResourceName
	}
	return out, nil
}

// Names returns the names of the project's resources, by their IDs, as for
// the views of its cluster, which name each object's resource (K8S-07). It
// checks no permission: its callers have checked theirs.
func (s *Service) Names(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.db.Read().ProjectResourceNames(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("resources: the names of the resources of the project %s: %w", projectID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}
