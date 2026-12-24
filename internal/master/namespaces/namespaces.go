// Package namespaces is a Kubernetes project's namespaces (K8S-04, DESIGN
// §8.1): the namespaces that myLab creates and deletes in the project's
// cluster, and the only ones that it manages. The worker writes only in
// them: creating one binds the worker's role mylab-worker-manage in it.
//
// The master never reaches the cluster itself: it asks a worker, through
// the Kubernetes orchestrator, to create a namespace, before it saves it,
// and to delete one, before it deletes its row. A cluster that can't answer
// changes nothing.
package namespaces

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/protocol"
)

// TargetType is the target type of the audit events about namespaces.
const TargetType = "namespace"

// DeleteTimeout is how long a deletion waits for the namespace to be gone
// from the cluster.
const DeleteTimeout = 5 * time.Minute

// nameForm is a namespace's name: a DNS label.
var nameForm = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)

// Namespace is a namespace of a Kubernetes project.
type Namespace struct {
	ID        string
	ProjectID string
	// Name is the namespace's name in the cluster, which never changes.
	Name string
	// Description says what the namespace is for, or is "".
	Description string
	CreatedAt   time.Time
	CreatedBy   string
	// UpdatedAt is when its description last changed, and UpdatedBy who
	// changed it.
	UpdatedAt time.Time
	UpdatedBy string
}

// NewNamespace is what Create needs: the namespace's name and description.
type NewNamespace struct {
	Name        string
	Description string
}

// The codes and errors of the namespaces, besides the cluster's, which
// the orchestrator answers, and rbac.ErrProjectNotFound.
const (
	// CodeExists is a namespace that the cluster has, and that myLab
	// doesn't manage as this one: a 409.
	CodeExists = "namespace_exists"
	// CodeInUse is a namespace that a resource's latest revision has
	// objects in (K8S-05): a 409 whose details list the resources.
	CodeInUse = "namespace_in_use"
	// CodeProjectHasNamespaces is a project whose deletion its namespaces
	// refuse: a 409 whose details list them.
	CodeProjectHasNamespaces = "project_has_namespaces"
)

var (
	// ErrNotFound is a namespace that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "namespace_not_found", "the namespace doesn't exist")
	// ErrNameTaken is a name that another namespace of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "namespace_name_taken", "the project has a namespace with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrNameReserved is a name that Kubernetes or myLab keeps for itself.
	ErrNameReserved = apperr.New(apperr.Validation, "namespace_name_reserved",
		"the name is reserved: default, mylab-system and the names that start with kube- are Kubernetes' or myLab's own").
		WithDetails(apperr.Detail{Location: "body.name", Message: "is reserved"})
	// ErrNameInvalid is a name that isn't a DNS label.
	ErrNameInvalid = apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
			WithDetails(apperr.Detail{Location: "body.name",
			Message: "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter and ending with a letter or a digit"})
	// ErrConfirmationMismatch is a deletion whose confirmation isn't the
	// namespace's name.
	ErrConfirmationMismatch = apperr.New(apperr.Validation, "confirmation_mismatch",
		"the confirmation isn't the namespace's name").
		WithDetails(apperr.Detail{Location: "query.confirm", Message: "isn't the namespace's name"})
)

// rowErrors translates the errors of the namespaces queries.
var rowErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique:   map[string]*apperr.Error{"namespaces.project_id, namespaces.name": ErrNameTaken},
}

// Cluster is what the service needs of a project's Kubernetes cluster,
// through a worker.
type Cluster interface {
	// Create creates the namespace in the project's cluster, with its
	// labels and the worker's RoleBinding, and reports whether it was
	// created, rather than there already as this one.
	Create(ctx context.Context, projectID string, ns protocol.KubeNamespaceSpec) (bool, error)
	// Delete deletes the namespace from the project's cluster, and waits
	// until it's gone, until ctx's deadline. It reports whether it was
	// there, as this one.
	Delete(ctx context.Context, projectID string, ns protocol.KubeNamespaceSpec) (bool, error)
	// Namespaces returns the cluster's namespaces, by name, with the
	// label mylab.namespace_id, "" for one that myLab doesn't manage.
	Namespaces(ctx context.Context, projectID string) (map[string]string, error)
}

// Publisher publishes the changes of namespaces.
type Publisher interface {
	// Updated publishes the namespace, or its deletion, once the
	// transaction that ctx is in commits.
	Updated(ctx context.Context, ns Namespace, deleted bool) error
}

// Service stores a project's namespaces. It's safe for concurrent use.
type Service struct {
	db      *store.DB
	rbac    *rbac.Service
	audit   *audit.Recorder
	cluster Cluster
	pub     Publisher
	now     func() time.Time
}

// New returns a Service of the namespaces in db, which reaches the
// projects' clusters through cluster, and publishes its changes with pub.
// It refuses the deletion of a project that has namespaces.
func New(db *store.DB, roles *rbac.Service, prj *projects.Service, recorder *audit.Recorder, cluster Cluster,
	pub Publisher) *Service {
	s := &Service{db: db, rbac: roles, audit: recorder, cluster: cluster, pub: pub, now: time.Now}
	prj.AddDeleteGuard(s.deleteGuard)
	return s
}

// CheckName returns the error of a name that a namespace can't have: one
// that isn't a DNS label, ErrNameInvalid, or a reserved one,
// ErrNameReserved.
func CheckName(name string) error {
	switch {
	case name == "default" || name == "mylab-system" || strings.HasPrefix(name, "kube-"):
		return ErrNameReserved
	case !nameForm.MatchString(name):
		return ErrNameInvalid
	}
	return nil
}

// List returns up to limit of the project's namespaces, in the order of
// their IDs, from the one after the ID after, or from the first when it's
// "". The caller needs namespaces.read in the project.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Namespace, error) {
	if err := s.rbac.CheckProject(ctx, rbac.NamespacesRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListNamespaces(ctx, queries.ListNamespacesParams{
		ProjectID: projectID, AfterID: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("namespaces: list the namespaces of the project %s: %w", projectID, err)
	}
	out := make([]Namespace, len(rows))
	for i, row := range rows {
		out[i] = namespaceOf(row)
	}
	return out, nil
}

// Get returns the project's namespace with the ID. The caller needs
// namespaces.read in the project.
func (s *Service) Get(ctx context.Context, projectID, id string) (Namespace, error) {
	if err := s.rbac.CheckProject(ctx, rbac.NamespacesRead, projectID); err != nil {
		return Namespace{}, err
	}
	row, err := s.db.Read().GetNamespace(ctx, queries.GetNamespaceParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Namespace{}, rowErrors.Translate(err)
	}
	return namespaceOf(row), nil
}

// InCluster reports whether the cluster has the namespace, as this one, by
// its label mylab.namespace_id, or nil when the cluster can't say. The
// caller has read the namespace.
func (s *Service) InCluster(ctx context.Context, ns Namespace) *bool {
	all, err := s.cluster.Namespaces(ctx, ns.ProjectID)
	if err != nil {
		return nil
	}
	id, ok := all[ns.Name]
	return new(ok && id == ns.ID)
}

// ResourceRef is a resource that uses a namespace (K8S-05).
type ResourceRef struct {
	ID, Name string
}

// Resources returns the project's resources whose latest revisions have an
// object in the namespace, by name: they keep it from being deleted. The
// caller has read the namespace.
func (s *Service) Resources(ctx context.Context, ns Namespace) ([]ResourceRef, error) {
	rows, err := s.db.Read().NamespaceResources(ctx, queries.NamespaceResourcesParams{ProjectID: ns.ProjectID, Namespace: ns.Name})
	if err != nil {
		return nil, fmt.Errorf("namespaces: the resources in the namespace %s: %w", ns.Name, err)
	}
	out := make([]ResourceRef, len(rows))
	for i, r := range rows {
		out[i] = ResourceRef{ID: r.ID, Name: r.Name}
	}
	return out, nil
}

// Create creates the namespace in the project's cluster, then saves it,
// and returns it. The caller needs namespaces.manage in the project. A
// name that isn't a DNS label is ErrNameInvalid, a reserved one
// ErrNameReserved, and one that the project has ErrNameTaken. A namespace
// that the cluster has, and that myLab doesn't manage as this one, is a
// CodeExists error; a cluster that can't answer is the orchestrator's
// error, and nothing is saved. In one transaction, it saves the namespace,
// records namespace.created, and publishes namespace.updated.
func (s *Service) Create(ctx context.Context, projectID string, nn NewNamespace) (Namespace, error) {
	if err := s.rbac.CheckProject(ctx, rbac.NamespacesManage, projectID); err != nil {
		return Namespace{}, err
	}
	if err := CheckName(nn.Name); err != nil {
		return Namespace{}, err
	}
	if err := projects.CheckDescription(nn.Description); err != nil {
		return Namespace{}, err
	}
	taken, err := s.db.Read().NamespaceNameTaken(ctx, queries.NamespaceNameTakenParams{ProjectID: projectID, Name: nn.Name})
	if err != nil {
		return Namespace{}, fmt.Errorf("namespaces: look for the name %s: %w", nn.Name, err)
	}
	if taken {
		return Namespace{}, ErrNameTaken
	}
	spec := protocol.KubeNamespaceSpec{Name: nn.Name, ProjectID: projectID, NamespaceID: ids.New()}
	created, err := s.cluster.Create(ctx, projectID, spec)
	if err != nil {
		return Namespace{}, clusterError(err)
	}

	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var ns Namespace
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.CreateNamespace(ctx, queries.CreateNamespaceParams{
			ID: spec.NamespaceID, ProjectID: projectID, Name: nn.Name, Description: nn.Description,
			CreatedAt: now, CreatedBy: creator, UpdatedAt: now, UpdatedBy: creator,
		})
		if err != nil {
			return rowErrors.Translate(err)
		}
		ns = namespaceOf(row)
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NamespaceCreated, ProjectID: projectID, TargetType: TargetType, TargetID: ns.ID,
			Details: audit.Details{"name": ns.Name},
		})
		if err != nil {
			return err
		}
		return s.pub.Updated(ctx, ns, false)
	})
	if err != nil {
		if created {
			// Another request took the name meanwhile: the namespace that
			// this one created has its ID, which nothing names, so it goes.
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeleteTimeout)
			_, _ = s.cluster.Delete(dctx, projectID, spec)
			cancel()
		}
		return Namespace{}, fmt.Errorf("namespaces: create the namespace %s: %w", nn.Name, err)
	}
	return ns, nil
}

// Update changes the description of the project's namespace with the ID,
// and returns it. The caller needs namespaces.manage in the project. An
// update that changes nothing writes nothing; another records
// namespace.updated, with the fields that changed, and publishes
// namespace.updated.
func (s *Service) Update(ctx context.Context, projectID, id string, description *string) (Namespace, error) {
	if err := s.rbac.CheckProject(ctx, rbac.NamespacesManage, projectID); err != nil {
		return Namespace{}, err
	}
	if description != nil {
		if err := projects.CheckDescription(*description); err != nil {
			return Namespace{}, err
		}
	}
	updater := request.FromContext(ctx).Principal.ID
	var ns Namespace
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetNamespace(ctx, queries.GetNamespaceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return rowErrors.Translate(err)
		}
		ns = namespaceOf(row)
		if description == nil || *description == row.Description {
			return nil
		}
		row, err = q.UpdateNamespace(ctx, queries.UpdateNamespaceParams{
			ProjectID: projectID, ID: id, Description: *description, UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: updater,
		})
		if err != nil {
			return rowErrors.Translate(err)
		}
		ns = namespaceOf(row)
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NamespaceUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": ns.Name, "fields": []string{"description"}},
		})
		if err != nil {
			return err
		}
		return s.pub.Updated(ctx, ns, false)
	})
	if err != nil {
		return Namespace{}, fmt.Errorf("namespaces: update the namespace %s: %w", id, err)
	}
	return ns, nil
}

// Delete deletes the project's namespace with the ID from its cluster,
// with everything in it, PVCs and their data included, waits until it's
// gone, at most DeleteTimeout, then deletes its row. The caller needs
// namespaces.manage in the project, and confirm must be the namespace's
// name: else ErrConfirmationMismatch. A namespace that a resource's latest
// revision has objects in is a CodeInUse error, which lists them (K8S-05). A namespace that the cluster doesn't
// have, as this one, is deleted at once. A cluster that can't answer, or
// a namespace that isn't gone in time, is the orchestrator's error, and
// the row stays. In one transaction, it deletes the row, records
// namespace.deleted, and publishes the deletion.
func (s *Service) Delete(ctx context.Context, projectID, id, confirm string) error {
	if err := s.rbac.CheckProject(ctx, rbac.NamespacesManage, projectID); err != nil {
		return err
	}
	row, err := s.db.Read().GetNamespace(ctx, queries.GetNamespaceParams{ProjectID: projectID, ID: id})
	if err != nil {
		return rowErrors.Translate(err)
	}
	if confirm != row.Name {
		return ErrConfirmationMismatch
	}
	users, err := s.db.Read().NamespaceResources(ctx, queries.NamespaceResourcesParams{ProjectID: projectID, Namespace: row.Name})
	if err != nil {
		return fmt.Errorf("namespaces: the resources in the namespace %s: %w", row.Name, err)
	}
	if len(users) > 0 {
		details := make([]apperr.Detail, len(users))
		for i, u := range users {
			details[i] = apperr.Detail{Location: "resource." + u.ID, Message: u.Name}
		}
		return apperr.New(apperr.Conflict, CodeInUse, fmt.Sprintf(
			"the namespace has objects of %d resources, which the details list: delete them, or move their objects, first",
			len(users))).WithDetails(details...)
	}
	existed, err := s.cluster.Delete(ctx, projectID, protocol.KubeNamespaceSpec{Name: row.Name, ProjectID: projectID,
		NamespaceID: row.ID})
	if err != nil {
		return clusterError(err)
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeleteNamespace(ctx, queries.DeleteNamespaceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return rowErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action: audit.NamespaceDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name, "existed": existed},
		})
		if err != nil {
			return err
		}
		return s.pub.Updated(ctx, namespaceOf(row), true)
	})
	if err != nil {
		return fmt.Errorf("namespaces: delete the namespace %s: %w", id, err)
	}
	return nil
}

// deleteGuard refuses the deletion of a project that has namespaces: they
// go first, each with what's in it, which the deletion of a project can't
// wait for.
func (s *Service) deleteGuard(ctx context.Context, q *queries.Queries, projectID string) error {
	rows, err := q.ProjectNamespaces(ctx, projectID)
	if err != nil {
		return fmt.Errorf("namespaces: the namespaces of the project %s: %w", projectID, err)
	}
	if len(rows) == 0 {
		return nil
	}
	details := make([]apperr.Detail, len(rows))
	for i, r := range rows {
		details[i] = apperr.Detail{Location: "namespace." + r.ID, Message: r.Name}
	}
	noun := "namespaces"
	if len(rows) == 1 {
		noun = "namespace"
	}
	return apperr.New(apperr.Conflict, CodeProjectHasNamespaces, fmt.Sprintf(
		"the project has %d %s, which the details list: delete them first, each with what's in it", len(rows), noun)).
		WithDetails(details...)
}

// clusterError returns the error of the cluster's answer: a namespace that
// it has, and that myLab doesn't manage as this one, is a CodeExists
// error; the others are the orchestrator's.
func clusterError(err error) error {
	if e, ok := errors.AsType[*apperr.Error](err); ok && e.Code == "conflict" {
		return apperr.New(apperr.Conflict, CodeExists, e.Message+": choose another name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "exists in the cluster"})
	}
	return err
}

// namespaceOf returns the namespace that a row stores.
func namespaceOf(row queries.Namespace) Namespace {
	return Namespace{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description,
		CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy,
	}
}

// Names returns the IDs of the project's namespaces, by their names, as
// for the views of its cluster (K8S-07). It checks no permission: its
// callers have checked theirs.
func (s *Service) Names(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.db.Read().ProjectNamespaces(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("namespaces: the names of the namespaces of the project %s: %w", projectID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Name] = r.ID
	}
	return out, nil
}
