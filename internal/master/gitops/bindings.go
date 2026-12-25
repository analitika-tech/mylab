package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// Binding maps a folder of a repository into myLab.
type Binding struct {
	ID           string
	RepositoryID string
	// Kind is KindPlatformDocs, KindPlatformPlaybooks or KindProject.
	Kind string
	// ProjectID is a project binding's project, or "".
	ProjectID string
	// Path is the folder, from the repository's root, ending in "/", or ""
	// for the root itself.
	Path string
	// UserID is the user on whose behalf it acts.
	UserID string
	// Status is StatusPending, StatusOK, StatusError or StatusPaused.
	Status string
	// PausedReason says why it's paused, and PausedPermission names the
	// permission that its user lost, when that's why.
	PausedReason     string
	PausedPermission string
	// LastCommit is the commit of its last good sync, at LastSyncedAt.
	LastCommit   string
	LastSyncedAt time.Time
	// LastError says why its last sync failed, or is "".
	LastError string
	// Problems are the files that it skipped or refused at LastCommit.
	Problems []Problem
	// FileCount is how many files its folder held at LastCommit.
	FileCount int
	// AutoDeploy reports whether a project's binding deploys each revision
	// of a stack or a resource that its syncs write (GIT-03), and
	// AutoDeployPaused are its objects whose auto-deploy a restore of an
	// older revision paused, until their files change.
	AutoDeploy       bool
	AutoDeployPaused []PausedObject
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// PausedObject is a stack or a resource of a project's binding whose
// auto-deploy a restore of an older revision paused (GIT-03): the next sync
// that finds its file changed writes it, resumes it and deploys it.
type PausedObject struct {
	// Kind is "stack" or "resource".
	Kind string
	ID   string
	Name string
	// Path is its file, from the repository's root.
	Path string
	// PausedAt is when the restore paused it, PausedBy who restored, and
	// Reason why, for people.
	PausedAt time.Time
	PausedBy string
	Reason   string
}

// Target names a binding by what it binds: a platform kind, or a project.
type Target struct {
	Kind      string
	ProjectID string
}

// ProjectTarget is a project's binding.
func ProjectTarget(projectID string) Target { return Target{Kind: KindProject, ProjectID: projectID} }

// PlatformTarget is the platform's binding of the kind.
func PlatformTarget(kind string) Target { return Target{Kind: kind} }

func (t Target) nullProject() any {
	if t.ProjectID == "" {
		return nil
	}
	return t.ProjectID
}

// required is the permission that a binding's user needs: whoever creates
// it, and whom it acts on behalf of, while it runs.
func required(kind string) rbac.Permission {
	switch kind {
	case KindPlatformDocs:
		return rbac.GitRepositoriesManage
	case KindPlatformPlaybooks:
		return rbac.PlatformPlaybooksManage
	}
	return rbac.GitBindingsManage
}

// defaultPath is the folder that a binding of the kind reads by default.
func defaultPath(kind, projectName string) string {
	switch kind {
	case KindPlatformDocs:
		return "docs/"
	case KindPlatformPlaybooks:
		return "playbooks/"
	}
	return "projects/" + projectName + "/"
}

// normalizePath returns a folder as a binding stores it: from the root,
// without a leading "/", ending in "/", or "" for the root itself.
func normalizePath(p string) (string, error) {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "", nil
	}
	if !utf8.ValidString(p) || len(p) > MaxPathLength ||
		strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == '\\' }) >= 0 {
		return "", invalid("body.path", "isn't a folder of up to 1024 bytes, without control characters or backslashes")
	}
	p = strings.TrimSuffix(p, "/")
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return "", invalid("body.path", "has an empty part, '.' or '..': a folder from the repository's root, "+
				"such as projects/web/")
		}
	}
	return p + "/", nil
}

// overlaps reports whether two folders are one, or one holds the other.
func overlaps(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// checkManage checks that the caller may set up the target's binding.
func (s *Service) checkManage(ctx context.Context, t Target) error {
	if t.Kind == KindProject {
		return s.RBAC.CheckProject(ctx, rbac.GitBindingsManage, t.ProjectID)
	}
	return s.RBAC.CheckPlatform(ctx, required(t.Kind))
}

// checkRead checks that the caller may see the target's binding: its
// project's members, or whoever may set up a platform one.
func (s *Service) checkRead(ctx context.Context, t Target) error {
	if t.Kind == KindProject {
		return s.RBAC.CheckProject(ctx, rbac.ProjectRead, t.ProjectID)
	}
	return s.RBAC.CheckPlatform(ctx, required(t.Kind))
}

// visible reports whether the caller with the permissions e sees the
// binding.
func visible(e rbac.Effective, b queries.GitBinding) bool {
	switch {
	case e.HasPlatform(rbac.GitRepositoriesManage):
		return true
	case b.Kind == KindProject:
		return e.HasProject(deref(b.ProjectID), rbac.ProjectRead)
	}
	return e.HasPlatform(required(b.Kind))
}

// ListBindings returns the bindings that the caller sees, of the
// repository unless repositoryID is "", in the order of their IDs: every
// one for an admin, the platform's playbooks' for platform_playbooks.manage,
// and those of the projects that they see.
func (s *Service) ListBindings(ctx context.Context, repositoryID string) ([]Binding, error) {
	e, err := s.RBAC.Caller(ctx)
	if err != nil {
		return nil, err
	}
	var repo *string
	if repositoryID != "" {
		repo = &repositoryID
	}
	rows, err := s.DB.Read().ListGitBindings(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("gitops: list the bindings: %w", err)
	}
	var out []Binding
	for _, row := range rows {
		if visible(e, row) {
			b, err := s.complete(ctx, bindingOf(row))
			if err != nil {
				return nil, err
			}
			out = append(out, b)
		}
	}
	return out, nil
}

// GetBinding returns the target's binding, for whoever sees it.
func (s *Service) GetBinding(ctx context.Context, t Target) (Binding, error) {
	if err := s.checkRead(ctx, t); err != nil {
		return Binding{}, err
	}
	row, err := s.DB.Read().GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()})
	if err != nil {
		return Binding{}, bindingErrors.Translate(err)
	}
	return s.complete(ctx, bindingOf(row))
}

// NewBinding is what CreateBinding needs.
type NewBinding struct {
	RepositoryID string
	// Path is the folder: the kind's default when it's "", and "/" for the
	// repository's root.
	Path string
	// AutoDeploy turns a project's binding's auto-deploy on (GIT-03), which
	// needs the caller's deployments.create in the project.
	AutoDeploy bool
}

// ErrAutoDeployNotProject is an auto-deploy of a platform's binding, which
// deploys nothing.
var ErrAutoDeployNotProject = invalid("body.auto_deploy", "is a project's binding's: the platform's bindings deploy nothing")

// checkAutoDeploy checks that the caller may turn the target's binding's
// auto-deploy on: it deploys, on behalf of the binding's user, each
// revision that a sync writes, so whoever turns it on needs
// deployments.create in the project too, as the binding's user does at each
// deploy.
func (s *Service) checkAutoDeploy(ctx context.Context, t Target) error {
	if t.Kind != KindProject {
		return ErrAutoDeployNotProject
	}
	return s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, t.ProjectID)
}

// CreateBinding binds a folder of a repository to the target, on behalf of
// the caller, and asks for a sync. The platform's docs need
// git_repositories.manage; its playbooks, platform_playbooks.manage; a
// project, its git_bindings.manage, and a folder outside
// projects/<project's name>/ git_repositories.manage too. Another project's
// binding of the repository may not read the same folder, nor one in it,
// nor one that holds it (409 git_path_taken). AutoDeploy, a project's
// alone, needs the caller's deployments.create in the project too.
func (s *Service) CreateBinding(ctx context.Context, t Target, nb NewBinding) (Binding, error) {
	if err := s.checkManage(ctx, t); err != nil {
		return Binding{}, err
	}
	if nb.AutoDeploy {
		if err := s.checkAutoDeploy(ctx, t); err != nil {
			return Binding{}, err
		}
	}
	var projectName string
	if t.Kind == KindProject {
		p, err := s.DB.Read().GetProject(ctx, t.ProjectID)
		if err != nil {
			return Binding{}, rbac.ErrProjectNotFound
		}
		projectName = p.Name
	}
	path := defaultPath(t.Kind, projectName)
	var pathErr error
	if nb.Path != "" {
		path, pathErr = normalizePath(nb.Path)
	}
	var repoErr error
	if nb.RepositoryID == "" {
		repoErr = invalid("body.repository_id", "is required")
	}
	if err := apperr.JoinValidation(repoErr, pathErr); err != nil {
		return Binding{}, err
	}
	if t.Kind == KindProject {
		own := defaultPath(KindProject, projectName)
		if !strings.HasPrefix(path, own) {
			e, err := s.RBAC.Caller(ctx)
			if err != nil {
				return Binding{}, err
			}
			if !e.HasPlatform(rbac.GitRepositoriesManage) {
				return Binding{}, ErrPathOutsideProject.WithDetails(
					apperr.Detail{Location: "body.path", Message: "isn't in " + own})
			}
		}
	}

	userID := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	id := ids.New()
	var row queries.GitBinding
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		repo, err := q.GetGitRepository(ctx, nb.RepositoryID)
		if err != nil {
			if apperr.Is(repositoryErrors.Translate(err), apperr.NotFound) {
				return invalid("body.repository_id", "isn't a git repository")
			}
			return err
		}
		if _, err := q.GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()}); err == nil {
			return ErrBindingExists
		} else if !apperr.Is(bindingErrors.Translate(err), apperr.NotFound) {
			return err
		}
		if t.Kind == KindProject {
			others, err := q.ListGitBindings(ctx, &repo.ID)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(others, func(o queries.GitBinding) bool {
				return o.Kind == KindProject && deref(o.ProjectID) != t.ProjectID && overlaps(o.Path, path)
			}) {
				return ErrPathTaken
			}
		}
		row, err = q.CreateGitBinding(ctx, queries.CreateGitBindingParams{
			ID: id, RepositoryID: repo.ID, Kind: t.Kind, ProjectID: ptrOrNil(t.ProjectID), Path: path,
			UserID: userID, PatID: pats.IDOf(ctx), AutoDeploy: boolInt(nb.AutoDeploy), CreatedAt: now,
		})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		details := audit.Details{"kind": t.Kind, "repository_id": repo.ID, "path": path}
		if t.Kind == KindProject {
			details["auto_deploy"] = nb.AutoDeploy
		}
		if err := s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingCreated, ProjectID: t.ProjectID, TargetType: BindingTarget, TargetID: id,
			Details: details,
		}); err != nil {
			return err
		}
		_, err = q.RequestGitSync(ctx, queries.RequestGitSyncParams{ID: repo.ID, Now: &now, Trigger: ptr(TriggerBinding)})
		return err
	})
	if err != nil {
		return Binding{}, fmt.Errorf("gitops: create the binding: %w", err)
	}
	s.syncer.wake()
	return s.complete(ctx, bindingOf(row))
}

// BindingUpdate is a change of a project's binding: the fields that are set
// change.
type BindingUpdate struct {
	// AutoDeploy turns its auto-deploy on or off (GIT-03).
	AutoDeploy *bool
}

// UpdateBinding changes the target's binding, a project's, for whoever may
// set it up, and returns it: turning its auto-deploy on needs the caller's
// deployments.create in the project too. It still acts on behalf of its
// user, who needs deployments.create at each deploy. An update that changes
// nothing writes nothing; another records git_binding.updated, with the
// fields that it changed.
func (s *Service) UpdateBinding(ctx context.Context, t Target, u BindingUpdate) (Binding, error) {
	if err := s.checkManage(ctx, t); err != nil {
		return Binding{}, err
	}
	if u.AutoDeploy != nil && *u.AutoDeploy {
		if err := s.checkAutoDeploy(ctx, t); err != nil {
			return Binding{}, err
		}
	}
	var row queries.GitBinding
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()}); err != nil {
			return bindingErrors.Translate(err)
		}
		if u.AutoDeploy == nil || (row.AutoDeploy != 0) == *u.AutoDeploy {
			return nil
		}
		if row.Kind != KindProject {
			return ErrAutoDeployNotProject
		}
		// The change's credential takes the binding over (LATER-01).
		if row, err = q.SetGitBindingAutoDeploy(ctx, queries.SetGitBindingAutoDeployParams{
			ID: row.ID, AutoDeploy: boolInt(*u.AutoDeploy), PatID: pats.IDOf(ctx), UpdatedAt: store.TimeToDB(s.now()),
		}); err != nil {
			return bindingErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingUpdated, ProjectID: t.ProjectID, TargetType: BindingTarget, TargetID: row.ID,
			Details: audit.Details{"kind": row.Kind, "repository_id": row.RepositoryID, "path": row.Path,
				"fields": []string{"auto_deploy"}, "auto_deploy": *u.AutoDeploy},
		})
	})
	if err != nil {
		return Binding{}, fmt.Errorf("gitops: update the binding: %w", err)
	}
	return s.complete(ctx, bindingOf(row))
}

// boolInt is b as a column stores it.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// PauseBinding pauses the target's binding, for whoever may set it up: its
// syncs skip it until it's resumed. A paused binding stays paused, with the
// caller's reason.
func (s *Service) PauseBinding(ctx context.Context, t Target) (Binding, error) {
	if err := s.checkManage(ctx, t); err != nil {
		return Binding{}, err
	}
	who := request.FromContext(ctx).Principal.Email
	reason := "paused by " + who
	var row queries.GitBinding
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		row, err = q.PauseGitBinding(ctx, queries.PauseGitBindingParams{
			ID: old.ID, PausedReason: &reason, UpdatedAt: store.TimeToDB(s.now()),
		})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingPaused, ProjectID: t.ProjectID, TargetType: BindingTarget, TargetID: old.ID,
			Details: audit.Details{"kind": old.Kind, "repository_id": old.RepositoryID, "path": old.Path, "reason": reason},
		})
	})
	if err != nil {
		return Binding{}, fmt.Errorf("gitops: pause the binding: %w", err)
	}
	return s.complete(ctx, bindingOf(row))
}

// ResumeBinding resumes the target's paused binding, which acts on behalf
// of the caller from then on, who may set it up, and asks for a sync, which
// reads its whole folder again.
func (s *Service) ResumeBinding(ctx context.Context, t Target) (Binding, error) {
	if err := s.checkManage(ctx, t); err != nil {
		return Binding{}, err
	}
	var row queries.GitBinding
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		if old.Status != StatusPaused {
			return ErrBindingNotPaused
		}
		now := store.TimeToDB(s.now())
		row, err = q.ResumeGitBinding(ctx, queries.ResumeGitBindingParams{
			ID: old.ID, UserID: request.FromContext(ctx).Principal.ID, PatID: pats.IDOf(ctx), UpdatedAt: now,
		})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		if err := s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingResumed, ProjectID: t.ProjectID, TargetType: BindingTarget, TargetID: old.ID,
			Details: audit.Details{"kind": old.Kind, "repository_id": old.RepositoryID, "path": old.Path},
		}); err != nil {
			return err
		}
		_, err = q.RequestGitSync(ctx, queries.RequestGitSyncParams{ID: old.RepositoryID, Now: &now, Trigger: ptr(TriggerBinding)})
		return err
	})
	if err != nil {
		return Binding{}, fmt.Errorf("gitops: resume the binding: %w", err)
	}
	s.syncer.wake()
	return s.complete(ctx, bindingOf(row))
}

// Reread asks, in the caller's transaction, for a sync that reads the whole
// folder of the binding with the ID again, as a resume's does, and hands it
// to the handlers, which get Changes.Files even when the branch's head
// hasn't moved: a playbook attached to git again takes its file's content
// (GIT-02). The binding's last commit is empty until then. The syncer
// starts the sync once the transaction commits. It checks no permission:
// the caller has checked its own.
func (s *Service) Reread(ctx context.Context, q *queries.Queries, bindingID string) error {
	now := store.TimeToDB(s.now())
	b, err := q.RereadGitBinding(ctx, queries.RereadGitBindingParams{ID: bindingID, UpdatedAt: now})
	if err != nil {
		return bindingErrors.Translate(err)
	}
	if _, err := q.RequestGitSync(ctx, queries.RequestGitSyncParams{
		ID: b.RepositoryID, Now: &now, Trigger: ptr(TriggerUser),
	}); err != nil {
		return err
	}
	return store.AfterCommit(ctx, s.syncer.wake)
}

// DeleteBinding deletes the target's binding, with the files that it
// recorded, for whoever may set it up, and runs the deletion hooks. What its
// syncs brought into myLab stays, but its docs (DOC-03), which go with it.
func (s *Service) DeleteBinding(ctx context.Context, t Target) error {
	if err := s.checkManage(ctx, t); err != nil {
		return err
	}
	var deleted queries.GitBinding
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()})
		if err != nil {
			return bindingErrors.Translate(err)
		}
		if deleted, err = q.DeleteGitBinding(ctx, old.ID); err != nil {
			return bindingErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingDeleted, ProjectID: t.ProjectID, TargetType: BindingTarget, TargetID: old.ID,
			Details: audit.Details{"kind": old.Kind, "repository_id": old.RepositoryID, "path": old.Path},
		})
	})
	if err != nil {
		return fmt.Errorf("gitops: delete the binding: %w", err)
	}
	s.mu.Lock()
	hooks := slices.Clone(s.deleted)
	s.mu.Unlock()
	for _, h := range hooks {
		h(context.WithoutCancel(ctx), bindingOf(deleted))
	}
	return nil
}

// BindingFile is a file of a binding's folder at its last good sync.
type BindingFile struct {
	// Path is from the repository's root.
	Path string
	// Hash is git's ID of its content.
	Hash string
	Size int64
	// Commit is the commit in which the binding first saw it as it is.
	Commit    string
	ChangedAt time.Time
}

// BindingFiles returns up to limit of the files of the target's binding, in
// the order of their paths, from the one after the path after, for whoever
// sees the binding.
func (s *Service) BindingFiles(ctx context.Context, t Target, after string, limit int) ([]BindingFile, error) {
	b, err := s.GetBinding(ctx, t)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListGitBindingFiles(ctx, queries.ListGitBindingFilesParams{
		BindingID: b.ID, AfterPath: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("gitops: list the files of the binding %s: %w", b.ID, err)
	}
	out := make([]BindingFile, len(rows))
	for i, r := range rows {
		out[i] = BindingFile{Path: r.Path, Hash: r.Hash, Size: r.Size, Commit: r.CommitID, ChangedAt: store.TimeFromDB(r.ChangedAt)}
	}
	return out, nil
}

// userHolds reports whether the user still holds the permission that a
// binding of the kind needs, in its project for a project's, and, when they
// don't, why, for people.
func (s *Service) userHolds(ctx context.Context, b queries.GitBinding) (bool, string, error) {
	perm := required(b.Kind)
	if b.Kind == KindProject {
		ok, err := s.RBAC.Holds(ctx, b.UserID, perm, deref(b.ProjectID))
		if err != nil || ok {
			return ok, "", err
		}
		return false, "its user no longer holds " + string(perm) + " in the project", nil
	}
	e, err := s.RBAC.Resolve(ctx, b.UserID)
	if apperr.Is(err, apperr.NotFound) {
		return false, "its user no longer exists", nil
	}
	if err != nil {
		return false, "", err
	}
	if e.Status != users.Active {
		return false, "its user isn't active", nil
	}
	if !e.HasPlatform(perm) {
		return false, "its user no longer holds " + string(perm), nil
	}
	return true, "", nil
}

// problemsJSON encodes a binding's problems for its row.
func problemsJSON(ps []Problem) string {
	if len(ps) == 0 {
		return "[]"
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func ptrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
