// Package projects is the master's projects (DESIGN §1, §7.3), the unit of
// isolation and of RBAC. Each project has a DEK of its own (DESIGN §6.2),
// and one cluster, whose type is set when the project is created
// (DESIGN §11). A user sees the projects in which they hold a role, and an
// admin every project: any other is a 404 project_not_found.
//
// What a project owns comes from other packages, which take part in its
// deletion: a delete guard can refuse the deletion, from inside its
// transaction, and a deletion hook acts on it once it has committed, as by
// closing the project's event streams.
package projects

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/protocol"
)

// ClusterType is a project's type, which the UI and the docs call the
// project type: which cluster it has, if any, and so what it deploys. The
// API's field and the column keep the name cluster_type.
type ClusterType string

// The project types. Only these constants name the values in the master's
// code; besides them, the column's check (00055_project_types.sql), the
// enum tags of the API's types and the UI's constants do.
const (
	// Swarm is a project with a Docker Swarm cluster, the default.
	Swarm ClusterType = "swarm"
	// Kubernetes is a project with a Kubernetes cluster (K8S-01), which
	// deploys Kubernetes resources, not stacks (P34).
	Kubernetes ClusterType = "kubernetes"
	// BareMetal is a project of servers that run containers with plain
	// Docker, each on its own, in no cluster (P44).
	BareMetal ClusterType = "bare-metal"
	// Database is a project of database servers alone, in no cluster (P44).
	Database ClusterType = "database"
)

// ClusterTypes are the project types, in the order that messages name them.
var ClusterTypes = []ClusterType{Swarm, Kubernetes, BareMetal, Database}

// HasCluster reports whether a project of the type has a cluster, which
// myLab forms or connects: a Swarm or a Kubernetes cluster. A type without
// one has nothing of a cluster's: no health, nodes, stacks, services,
// namespaces or resources. Code that needs a cluster asks this, rather than
// taking a project that isn't Kubernetes for a Swarm.
func (t ClusterType) HasCluster() bool { return t == Swarm || t == Kubernetes }

// typeNames lists the project types for a message: "swarm, kubernetes,
// bare-metal or database".
func typeNames() string {
	names := make([]string, len(ClusterTypes))
	for i, t := range ClusterTypes {
		names[i] = string(t)
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " or " + names[last]
}

// ClusterSource is where a project's cluster comes from (K8S-01).
type ClusterSource string

// The sources of a cluster.
const (
	// Formed is a cluster that myLab forms on the project's servers, with
	// swarm-cluster or k3s-cluster: the default, and every Swarm
	// project's. A project of a type without a cluster has it too, and
	// nothing to form.
	Formed ClusterSource = "formed"
	// Connected is a Kubernetes cluster that exists already, which the
	// customer's admin connects with labctl cluster connect, running the
	// worker inside it (K8S-11, P39): no built-in forms its nodes.
	Connected ClusterSource = "connected"
)

// ServerExec is a project's setting of the commands on its servers
// (RUN-07): whether its members, with servers.exec, may run them, and how.
type ServerExec string

// The values of the setting.
const (
	// ServerExecOn allows the commands, as root or as the SSH user: the
	// default.
	ServerExecOn ServerExec = "on"
	// ServerExecReads allows them only as the SSH user (--no-root), or as
	// nobody when the SSH user is root.
	ServerExecReads ServerExec = "reads"
	// ServerExecOff refuses every command.
	ServerExecOff ServerExec = "off"
)

// Valid reports whether e is one of the values.
func (e ServerExec) Valid() bool {
	return e == ServerExecOn || e == ServerExecReads || e == ServerExecOff
}

// The limits of a project's fields, in Unicode code points.
const (
	// MaxNameLength is the length of the longest name.
	MaxNameLength = 100
	// MaxDescriptionLength is the length of the longest description.
	MaxDescriptionLength = 10000
)

// TargetType is the target type of the audit events about projects.
const TargetType = "project"

// Project is a project.
type Project struct {
	ID string
	// Name is trimmed, and 1 to MaxNameLength characters. Two projects may
	// share a name.
	Name string
	// Description says what the project is for, in markdown, or is "".
	Description string
	ClusterType ClusterType
	// ClusterSource is where its cluster comes from, set at creation.
	ClusterSource ClusterSource
	// ServerExec says whether commands may run on its servers, and how
	// (RUN-07).
	ServerExec ServerExec
	// ClusterKinds are the cluster-scoped kinds that a Kubernetes
	// project's resources may hold (K8S-14), sorted, each once: empty,
	// none.
	ClusterKinds []protocol.KubeGroupKind
	CreatedAt    time.Time
	// CreatedBy is the ID of the user who created the project.
	CreatedBy string
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed the project.
	UpdatedBy string
}

// NewProject is what Create needs to create a project.
type NewProject struct {
	Name        string
	Description string
	// ClusterType is the type of the project's cluster, Swarm when it's "".
	ClusterType ClusterType
	// ClusterSource is where its cluster comes from, Formed when it's "".
	ClusterSource ClusterSource
}

// Update is a change to a project: the fields that are set change, and the
// others stay as they are.
type Update struct {
	Name        *string
	Description *string
	// ClusterType is set when the caller asked to change the cluster
	// type, which never changes: the update fails with
	// ErrClusterTypeImmutable.
	ClusterType *string
	// ServerExec changes the setting of the commands on the project's
	// servers, which takes members.manage besides project.update.
	ServerExec *string
	// ClusterKinds replaces the cluster-scoped kinds that a Kubernetes
	// project's resources may hold (K8S-14), which only an admin changes.
	ClusterKinds *[]protocol.KubeGroupKind
}

// MaxClusterKinds bounds a project's cluster_kinds.
const MaxClusterKinds = 100

var (
	// kindGroup is an API group: a DNS subdomain.
	kindGroup = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// kindName is a kind, CamelCase.
	kindName = regexp.MustCompile(`^[A-Za-z]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?$`)
)

// NormalizeClusterKinds returns a project's cluster_kinds, sorted by group
// and kind, each once, or a validation error: each group is "" for the
// core group, an API group or "*", and each kind a kind or "*". A
// Namespace is never a resource's object: myLab creates the project's
// namespaces (K8S-04).
func NormalizeClusterKinds(kinds []protocol.KubeGroupKind) ([]protocol.KubeGroupKind, error) {
	if len(kinds) > MaxClusterKinds {
		return nil, invalid("cluster_kinds is too long", "body.cluster_kinds",
			fmt.Sprintf("has more than %d kinds", MaxClusterKinds))
	}
	out := make([]protocol.KubeGroupKind, 0, len(kinds))
	for i, k := range kinds {
		loc := fmt.Sprintf("body.cluster_kinds[%d]", i)
		switch {
		case k.Group != "" && k.Group != protocol.AnyKind && (len(k.Group) > 253 || !kindGroup.MatchString(k.Group)):
			return nil, invalid("a kind's group is invalid", loc+".group",
				"must be empty for the core group, an API group such as apiextensions.k8s.io, or *")
		case k.Kind != protocol.AnyKind && !kindName.MatchString(k.Kind):
			return nil, invalid("a kind is invalid", loc+".kind", "must be a kind, such as CustomResourceDefinition, or *")
		case k.Group == "" && k.Kind == "Namespace":
			return nil, invalid("a Namespace is never a resource's object", loc+".kind",
				"myLab creates the project's namespaces, with labctl namespace create: a resource can't hold one")
		}
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b protocol.KubeGroupKind) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Kind, b.Kind))
	})
	return slices.Compact(out), nil
}

// ClusterKindsOf decodes a project's row's cluster_kinds.
func ClusterKindsOf(raw string) ([]protocol.KubeGroupKind, error) {
	out := []protocol.KubeGroupKind{}
	if err := json.Unmarshal([]byte(cmp.Or(raw, "[]")), &out); err != nil {
		return nil, fmt.Errorf("projects: the cluster kinds %q: %w", raw, err)
	}
	return out, nil
}

// errClusterKindsAdmin refuses a change of cluster_kinds by anyone but an
// admin.
var errClusterKindsAdmin = apperr.New(apperr.Forbidden, rbac.CodePermissionDenied,
	"only an admin changes a project's cluster_kinds, the cluster-scoped kinds that its resources may hold").
	WithDetails(apperr.Detail{Location: "body.cluster_kinds", Message: "only an admin changes it"})

// DeleteGuard checks, in the transaction that deletes the project with the
// ID, whose queries are q, whether the project may be deleted. It returns
// nil when it may, and otherwise the error that refuses the deletion: an
// apperr.Conflict error, a 409, whose code says why, such as a run that's
// still active.
type DeleteGuard func(ctx context.Context, q *queries.Queries, projectID string) error

// DeletionHook acts on the deletion of the project with the ID, once it has
// committed, such as by closing the project's event streams. It must be
// quick, and it handles its own errors: the project is gone either way. Its
// context isn't canceled with the request's.
type DeletionHook func(ctx context.Context, projectID string)

// The errors about projects, besides rbac.ErrProjectNotFound.
var (
	// ErrClusterTypeUnsupported is a cluster type that the master doesn't
	// know: the codes stays in the catalog for one (K8S-01).
	ErrClusterTypeUnsupported = apperr.New(apperr.Validation, "cluster_type_unsupported",
		"the project type isn't supported: it's "+typeNames()).
		WithDetails(apperr.Detail{Location: "body.cluster_type", Message: "must be " + typeNames()})
	// ErrClusterTypeImmutable is a change to a project's cluster type,
	// which is set when the project is created.
	ErrClusterTypeImmutable = apperr.New(apperr.Validation, "cluster_type_immutable",
		"a project's cluster type can't change").
		WithDetails(apperr.Detail{Location: "body.cluster_type", Message: "can't change"})
	// ErrConfirmationMismatch is a deletion whose confirmation isn't the
	// project's current name.
	ErrConfirmationMismatch = apperr.New(apperr.Validation, "confirmation_mismatch",
		"the confirmation isn't the project's name").
		WithDetails(apperr.Detail{Location: "query.confirm", Message: "isn't the project's current name"})
)

// projectErrors translates the errors of the projects queries.
var projectErrors = store.ErrorMap{NotFound: rbac.ErrProjectNotFound}

// Service stores projects. It's safe for concurrent use.
type Service struct {
	db      *store.DB
	rbac    *rbac.Service
	keyring *encryption.Keyring
	audit   *audit.Recorder
	now     func() time.Time

	mu     sync.Mutex
	guards []DeleteGuard
	hooks  []DeletionHook

	// afterKey, when it's set, runs in Create's transaction once the
	// project's DEK exists. Tests make the transaction fail there.
	afterKey func(ctx context.Context, q *queries.Queries, projectID string) error
}

// New returns a Service of the projects in db, which authorizes with
// roles, keeps the projects' DEKs in keyring, and records its events with
// recorder.
func New(db *store.DB, roles *rbac.Service, keyring *encryption.Keyring, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, keyring: keyring, audit: recorder, now: time.Now}
}

// AddDeleteGuard adds g to the guards that every deletion of a project must
// pass. The packages of what a project owns add theirs at startup.
func (s *Service) AddDeleteGuard(g DeleteGuard) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.guards = append(s.guards, g)
}

// AddDeletionHook adds h to the hooks that run after every deletion of a
// project, in the order of their addition. The packages of what a project
// owns add theirs at startup.
func (s *Service) AddDeletionHook(h DeletionHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h)
}

// List returns up to limit of the projects that the caller sees, in the
// order of their IDs, from the one after the ID after, or from the first
// when it's "": every project for an admin, and otherwise those in which
// the caller holds a role. Every signed-in user may list them. A caller who
// authenticated with a personal access token sees only those of them that
// the token allows (LATER-01).
func (s *Service) List(ctx context.Context, after string, limit int) ([]Project, error) {
	e, err := s.rbac.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if request.FromContext(ctx).Principal.Token != nil {
		return s.listVisible(ctx, e, after, limit)
	}
	var rows []queries.Project
	if e.Admin {
		rows, err = s.db.Read().ListProjects(ctx, queries.ListProjectsParams{AfterID: after, RowLimit: int64(limit)})
	} else {
		rows, err = s.db.Read().ListUserProjects(ctx, queries.ListUserProjectsParams{
			UserID:   request.FromContext(ctx).Principal.ID,
			AfterID:  after,
			RowLimit: int64(limit),
		})
	}
	if err != nil {
		return nil, fmt.Errorf("projects: list the projects: %w", err)
	}
	projects := make([]Project, len(rows))
	for i, row := range rows {
		projects[i] = projectOf(row)
	}
	return projects, nil
}

// listVisible returns up to limit of the projects that the caller, whose
// effective permissions are e, sees, from the one after the ID after: of
// every project, page by page, those that e sees.
func (s *Service) listVisible(ctx context.Context, e rbac.Effective, after string, limit int) ([]Project, error) {
	var out []Project
	for len(out) < limit {
		rows, err := s.db.Read().ListProjects(ctx, queries.ListProjectsParams{AfterID: after, RowLimit: allPage})
		if err != nil {
			return nil, fmt.Errorf("projects: list the projects: %w", err)
		}
		for _, row := range rows {
			if e.SeesProject(row.ID) && len(out) < limit {
				out = append(out, projectOf(row))
			}
		}
		if len(rows) < allPage {
			break
		}
		after = rows[len(rows)-1].ID
	}
	if out == nil {
		out = []Project{}
	}
	return out, nil
}

// All returns every project, in the order of their IDs. It checks no
// permission: it's the internal access of the alerts' engine, which
// evaluates every project's attention items (ALR-01).
func (s *Service) All(ctx context.Context) ([]Project, error) {
	var out []Project
	after := ""
	for {
		rows, err := s.db.Read().ListProjects(ctx, queries.ListProjectsParams{AfterID: after, RowLimit: allPage})
		if err != nil {
			return nil, fmt.Errorf("projects: list every project: %w", err)
		}
		for _, row := range rows {
			out = append(out, projectOf(row))
		}
		if len(rows) < allPage {
			return out, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// allPage is how many projects All reads at once.
const allPage = 500

// Create creates a project, whose creator, the caller, holds owner in it,
// and returns it. The caller needs projects.create. In one transaction, it
// stores the project, creates its DEK, binds the creator to owner, and
// records project.created.
func (s *Service) Create(ctx context.Context, np NewProject) (Project, error) {
	if err := s.rbac.CheckPlatform(ctx, rbac.ProjectsCreate); err != nil {
		return Project{}, err
	}
	name, err := NormalizeName(np.Name)
	if err != nil {
		return Project{}, err
	}
	if err := CheckDescription(np.Description); err != nil {
		return Project{}, err
	}
	clusterType, clusterSource, err := checkCluster(np.ClusterType, np.ClusterSource)
	if err != nil {
		return Project{}, err
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.Project
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.CreateProject(ctx, queries.CreateProjectParams{
			ID:            ids.New(),
			Name:          name,
			Description:   np.Description,
			ClusterType:   string(clusterType),
			ClusterSource: string(clusterSource),
			CreatedAt:     now,
			CreatedBy:     creator,
			UpdatedAt:     now,
			UpdatedBy:     creator,
		})
		if err != nil {
			return err
		}
		if err := s.keyring.EnsureProjectKey(ctx, q, row.ID); err != nil {
			return err
		}
		if s.afterKey != nil {
			if err := s.afterKey(ctx, q, row.ID); err != nil {
				return err
			}
		}
		owner, err := s.rbac.RoleByName(ctx, q, rbac.OwnerRole)
		if err != nil {
			return err
		}
		if err := s.rbac.GrantProjectRole(ctx, q, row.ID, creator, owner.ID, creator); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ProjectCreated,
			ProjectID:  row.ID,
			TargetType: TargetType,
			TargetID:   row.ID,
			Details:    audit.Details{"name": row.Name, "cluster_type": row.ClusterType, "cluster_source": row.ClusterSource},
		})
	})
	if err != nil {
		return Project{}, fmt.Errorf("projects: create a project: %w", err)
	}
	s.rbac.Invalidate()
	return projectOf(row), nil
}

// Get returns the project with the ID. The caller needs project.read in it.
func (s *Service) Get(ctx context.Context, id string) (Project, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ProjectRead, id); err != nil {
		return Project{}, err
	}
	row, err := s.db.Read().GetProject(ctx, id)
	if err != nil {
		return Project{}, projectErrors.Translate(err)
	}
	return projectOf(row), nil
}

// ClusterType returns the cluster type of the project with the ID, as for a
// run of a built-in playbook of a cluster type (RUN-04). It checks no
// permission: the caller has checked its own.
func (s *Service) ClusterType(ctx context.Context, id string) (ClusterType, error) {
	row, err := s.db.Read().GetProject(ctx, id)
	if err != nil {
		return "", projectErrors.Translate(err)
	}
	return ClusterType(row.ClusterType), nil
}

// Cluster returns the cluster type and source of the project with the ID,
// which never change, for the built-ins and the registrations of a
// connected cluster's workers (K8S-11). It checks no permission.
func (s *Service) Cluster(ctx context.Context, id string) (ClusterType, ClusterSource, error) {
	row, err := s.db.Read().GetProject(ctx, id)
	if err != nil {
		return "", "", projectErrors.Translate(err)
	}
	return ClusterType(row.ClusterType), ClusterSource(row.ClusterSource), nil
}

// ClusterKinds returns the cluster-scoped kinds that the resources of the
// project with the ID may hold (K8S-14), for their validation and their
// deploys. It checks no permission: the caller has checked its own.
func (s *Service) ClusterKinds(ctx context.Context, id string) ([]protocol.KubeGroupKind, error) {
	row, err := s.db.Read().GetProject(ctx, id)
	if err != nil {
		return nil, projectErrors.Translate(err)
	}
	return ClusterKindsOf(row.ClusterKinds)
}

// ServerExecSetting returns the server_exec setting of the project with the
// ID, for the commands on its servers (RUN-07). It checks no permission:
// the caller has checked its own.
func (s *Service) ServerExecSetting(ctx context.Context, id string) (ServerExec, error) {
	row, err := s.db.Read().GetProject(ctx, id)
	if err != nil {
		return "", projectErrors.Translate(err)
	}
	return ServerExec(row.ServerExec), nil
}

// ProjectClusterType returns the cluster type of the project with the ID,
// and whether the request's principal sees it, for the API's check of the
// operations of one cluster type (K8S-01, api.ClusterTypes). A principal
// who isn't a user, a project that the user doesn't see, or one that
// doesn't exist, isn't an error: sees is false, and the operation's own
// check answers. It checks no permission.
func (s *Service) ProjectClusterType(ctx context.Context, id string) (string, bool, error) {
	e, err := s.rbac.Caller(ctx)
	if err != nil || !e.SeesProject(id) {
		return "", false, nil //nolint:nilerr // The operation's own check refuses the caller.
	}
	row, err := s.db.Read().GetProject(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("projects: the cluster type of the project %s: %w", id, err)
	}
	return row.ClusterType, true, nil
}

// Update changes the name, the description, the server_exec setting and
// the cluster_kinds of the project with the ID, and returns it. The caller
// needs project.update in it, and members.manage too to change the setting
// (RUN-07), as only those who decide who's a member decide whether members
// run commands on the servers, and the admin role to change the
// cluster_kinds (K8S-14), as only an admin decides what a project may
// change outside its namespaces: anyone else's change is a 403
// permission_denied, recorded as authz.denied. Only a Kubernetes project has
// cluster_kinds. A change to the cluster type is ErrClusterTypeImmutable.
// An update that changes nothing writes nothing; another records
// project.updated, with the fields that changed, and the setting's or the
// kinds' new value when they changed.
func (s *Service) Update(ctx context.Context, id string, upd Update) (Project, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ProjectUpdate, id); err != nil {
		return Project{}, err
	}
	if upd.ClusterType != nil {
		return Project{}, ErrClusterTypeImmutable
	}
	if upd.ServerExec != nil && !ServerExec(*upd.ServerExec).Valid() {
		return Project{}, invalid("server_exec is on, reads or off", "body.server_exec", "must be on, reads or off")
	}
	var kinds []byte
	if upd.ClusterKinds != nil {
		normal, err := NormalizeClusterKinds(*upd.ClusterKinds)
		if err != nil {
			return Project{}, err
		}
		if kinds, err = json.Marshal(normal); err != nil {
			return Project{}, err
		}
	}
	if upd.Name != nil {
		name, err := NormalizeName(*upd.Name)
		if err != nil {
			return Project{}, err
		}
		upd.Name = &name
	}
	if upd.Description != nil {
		if err := CheckDescription(*upd.Description); err != nil {
			return Project{}, err
		}
	}
	updater := request.FromContext(ctx).Principal.ID
	var row queries.Project
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetProject(ctx, id); err != nil {
			return projectErrors.Translate(err)
		}
		params := queries.UpdateProjectParams{
			ID:          id,
			Name:        row.Name,
			Description: row.Description,
			UpdatedAt:   store.TimeToDB(s.now()),
			UpdatedBy:   updater,
		}
		details := audit.Details{}
		var fields []string
		if upd.Name != nil && *upd.Name != row.Name {
			params.Name = *upd.Name
			fields = append(fields, "name")
		}
		if upd.Description != nil && *upd.Description != row.Description {
			params.Description = *upd.Description
			fields = append(fields, "description")
		}
		if upd.ServerExec != nil && *upd.ServerExec != row.ServerExec {
			// Only a change takes members.manage: the check reads the
			// permissions' cache, or the read pool, and records nothing,
			// as members.manage isn't sensitive.
			if err := s.rbac.CheckProject(ctx, rbac.MembersManage, id); err != nil {
				return err
			}
			params.ServerExec = upd.ServerExec
			fields = append(fields, "server_exec")
			details["server_exec"] = *upd.ServerExec
		}
		if kinds != nil && string(kinds) != row.ClusterKinds {
			if row.ClusterType != string(Kubernetes) && string(kinds) != "[]" {
				return invalid("only a Kubernetes project deploys Kubernetes objects", "body.cluster_kinds",
					"is for a kubernetes project")
			}
			e, err := s.rbac.Caller(ctx)
			if err != nil {
				return err
			}
			if !e.Admin {
				return errClusterKindsAdmin
			}
			params.ClusterKinds = new(string(kinds))
			fields = append(fields, "cluster_kinds")
			details["cluster_kinds"] = json.RawMessage(kinds)
		}
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdateProject(ctx, params); err != nil {
			return err
		}
		details["fields"] = fields
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ProjectUpdated,
			ProjectID:  id,
			TargetType: TargetType,
			TargetID:   id,
			Details:    details,
		})
	})
	if errors.Is(err, errClusterKindsAdmin) {
		// The denial is recorded outside the transaction that refused it,
		// as the permissions' checks record theirs.
		if rerr := s.audit.RecordNow(ctx, audit.Event{
			Action: audit.AuthzDenied, Outcome: audit.Denied, ProjectID: id, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"role": rbac.AdminRole, "field": "cluster_kinds"},
		}); rerr != nil {
			return Project{}, fmt.Errorf("projects: record the denial of cluster_kinds: %w", rerr)
		}
		return Project{}, errClusterKindsAdmin
	}
	if err != nil {
		return Project{}, fmt.Errorf("projects: update the project %s: %w", id, err)
	}
	return projectOf(row), nil
}

// Delete deletes the project with the ID, with everything it owns, once
// confirm is its current name. The caller needs project.delete in it. In
// one transaction, it checks the confirmation, runs every delete guard,
// deletes the project and its DEK, and records project.deleted, whose
// project ID stays in the audit log. Once that commits, it runs the
// deletion hooks. A wrong confirm is ErrConfirmationMismatch, and a guard
// that refuses the deletion gives its error.
func (s *Service) Delete(ctx context.Context, id, confirm string) error {
	if err := s.rbac.CheckProject(ctx, rbac.ProjectDelete, id); err != nil {
		return err
	}
	s.mu.Lock()
	guards, hooks := s.guards, s.hooks
	s.mu.Unlock()
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetProject(ctx, id)
		if err != nil {
			return projectErrors.Translate(err)
		}
		if confirm != row.Name {
			return ErrConfirmationMismatch
		}
		for _, guard := range guards {
			if err := guard(ctx, q, id); err != nil {
				return err
			}
		}
		// The project's bindings, and the rows of the project tables, go
		// with it (ON DELETE CASCADE), its workers first, which its servers'
		// cascade would otherwise leave active without a server. Its DEK
		// doesn't reference it.
		if err := q.DeleteProjectWorkers(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteProject(ctx, id); err != nil {
			return err
		}
		if err := s.keyring.DeleteProjectKey(ctx, q, id); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ProjectDeleted,
			ProjectID:  id,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("projects: delete the project %s: %w", id, err)
	}
	s.rbac.Invalidate()
	ctx = context.WithoutCancel(ctx)
	for _, hook := range hooks {
		hook(ctx, id)
	}
	return nil
}

// NormalizeName returns the name s of a project, or of a resource of one,
// such as an SSH key, as the master stores it: trimmed of whitespace. That
// must be 1 to MaxNameLength Unicode code points, in UTF-8, without control
// characters. Otherwise the error is an apperr.Validation error about
// body.name.
func NormalizeName(s string) (string, error) {
	name := strings.TrimSpace(s)
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case name == "":
		problem = "is empty"
	case utf8.RuneCountInString(name) > MaxNameLength:
		problem = fmt.Sprintf("is longer than %d characters", MaxNameLength)
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "has a control character"
	default:
		return name, nil
	}
	return "", invalid("the name is invalid", "body.name", problem)
}

// CheckDescription returns nil when s is a valid description of a project,
// or of a resource of one, such as an SSH key: up to MaxDescriptionLength
// Unicode code points, in UTF-8, without control characters but tabs and
// line breaks. Otherwise the error is an apperr.Validation error about
// body.description.
func CheckDescription(s string) error {
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case utf8.RuneCountInString(s) > MaxDescriptionLength:
		problem = fmt.Sprintf("is longer than %d characters", MaxDescriptionLength)
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r) }):
		problem = "has a control character other than a tab or a line break"
	default:
		return nil
	}
	return invalid("the description is invalid", "body.description", problem)
}

// checkCluster returns the cluster type and source of a new project whose
// request gave t and src: Swarm and Formed when they're "". A type that
// isn't known is ErrClusterTypeUnsupported, and a connected cluster of any
// type but Kubernetes (K8S-11), which doesn't exist, a validation error.
func checkCluster(t ClusterType, src ClusterSource) (ClusterType, ClusterSource, error) {
	if t == "" {
		t = Swarm
	}
	if !slices.Contains(ClusterTypes, t) {
		return "", "", ErrClusterTypeUnsupported
	}
	switch src {
	case "", Formed:
		return t, Formed, nil
	case Connected:
		switch {
		case t == Kubernetes:
			return t, Connected, nil
		case t.HasCluster():
			return "", "", invalid("a Swarm cluster can't be connected: myLab forms it", "body.cluster_source",
				"must be formed for a "+string(t)+" project")
		}
		return "", "", invalid("a "+string(t)+" project has no cluster to connect", "body.cluster_source",
			"must be formed for a "+string(t)+" project")
	}
	return "", "", invalid("the cluster source is invalid", "body.cluster_source", "must be formed or connected")
}

// invalid returns the validation_failed error with the message, about the
// field at location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// projectOf returns the project that a row of the projects table stores.
func projectOf(row queries.Project) Project {
	kinds, err := ClusterKindsOf(row.ClusterKinds)
	if err != nil {
		// The column's check keeps it a JSON array, of the objects that
		// Update wrote.
		kinds = []protocol.KubeGroupKind{}
	}
	return Project{
		ClusterKinds:  kinds,
		ID:            row.ID,
		Name:          row.Name,
		Description:   row.Description,
		ClusterType:   ClusterType(row.ClusterType),
		ClusterSource: ClusterSource(row.ClusterSource),
		ServerExec:    ServerExec(row.ServerExec),
		CreatedAt:     store.TimeFromDB(row.CreatedAt),
		CreatedBy:     row.CreatedBy,
		UpdatedAt:     store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:     row.UpdatedBy,
	}
}
