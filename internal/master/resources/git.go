package resources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/resources/manifest"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// Resources from git (GIT-03, decided with the user on 2026-12-15): package
// gitdeploy reads a Kubernetes project's binding's folder, and writes its
// resources through what follows, in its transactions, on behalf of the
// binding's user, by system. This package keeps what git manages from
// changing otherwise, and lets a user detach a resource, or attach it
// again.

// FollowGit has Attach ask g for a sync that reads a binding's folder
// again. The master calls it once, at startup.
func (s *Service) FollowGit(g *gitops.Service) { s.git = g }

// Detach detaches the project's resource with the ID from git, and returns
// it: a normal resource again, which the API may change, and whose file its
// binding skips until it's attached again. The caller needs
// resources.update. A resource that didn't come from git is ErrNotFromGit;
// one that's detached already stays so. In one transaction, it detaches the
// resource, which ends a pause of its auto-deploy, records
// resource.detached, and publishes resource.updated.
func (s *Service) Detach(ctx context.Context, projectID, id string) (Resource, error) {
	return s.setDetached(ctx, projectID, id, true)
}

// Attach attaches the project's resource with the ID to git again, and
// returns it: git manages it from then on, and its binding's next sync,
// which it asks for, reads the binding's whole folder, and writes the
// resource's file to it, as a new revision when it differs from the latest,
// which the binding's auto-deploy deploys. The caller needs
// resources.update. A resource that didn't come from git is ErrNotFromGit;
// one that git manages already stays so. In one transaction, it attaches
// the resource, asks for the sync, records resource.attached, and publishes
// resource.updated.
func (s *Service) Attach(ctx context.Context, projectID, id string) (Resource, error) {
	return s.setDetached(ctx, projectID, id, false)
}

// setDetached detaches the resource from git, or attaches it again.
func (s *Service) setDetached(ctx context.Context, projectID, id string, detached bool) (Resource, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ResourcesUpdate, projectID); err != nil {
		return Resource{}, err
	}
	var r Resource
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: projectID, ID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		latest, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: id})
		if err != nil {
			return resourceErrors.Translate(err)
		}
		if row.GitBindingID == nil {
			return ErrNotFromGit
		}
		if (row.GitDetached != 0) == detached {
			r = resourceOf(row, refOf(latest))
			return nil
		}
		if row, err = q.SetResourceGitDetached(ctx, queries.SetResourceGitDetachedParams{
			ProjectID: projectID, ID: id, GitDetached: boolInt(detached), UpdatedAt: store.TimeToDB(s.now()),
			UpdatedBy: request.FromContext(ctx).Principal.ID,
		}); err != nil {
			return resourceErrors.Translate(err)
		}
		r = resourceOf(row, refOf(latest))
		action := audit.ResourceDetached
		if !detached {
			action = audit.ResourceAttached
			if s.git != nil {
				if err := s.git.Reread(ctx, q, *row.GitBindingID); err != nil {
					return err
				}
			}
		}
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: action, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name, "binding_id": *row.GitBindingID, "path": deref(row.GitPath)},
		}); err != nil {
			return err
		}
		return s.pub.Updated(ctx, r, false)
	})
	if err != nil {
		return Resource{}, fmt.Errorf("resources: detach or attach the resource %s: %w", id, err)
	}
	return r, nil
}

// boolInt is b as a column stores it.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// GitResource is a resource, as a sync of a binding sees it.
type GitResource struct {
	Resource
	// Hash is the SHA-256 of its file as the binding's last sync read it,
	// or "" for none: one that didn't come from git, or that was attached
	// since, which the next sync compares with its latest revision.
	Hash string
}

// GitResourceByName returns the project's resource with the name, as q
// reads it, and whether it exists, for a sync of a binding (GIT-03). It
// checks no permission: the binding's handler checks its user's.
func (s *Service) GitResourceByName(ctx context.Context, q *queries.Queries, projectID, name string) (GitResource, bool, error) {
	row, err := q.GetResourceByName(ctx, queries.GetResourceByNameParams{ProjectID: projectID, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return GitResource{}, false, nil
	}
	if err != nil {
		return GitResource{}, false, err
	}
	latest, err := q.LatestResourceRevision(ctx, queries.LatestResourceRevisionParams{ProjectID: projectID, ResourceID: row.ID})
	if err != nil {
		return GitResource{}, false, fmt.Errorf("resources: the latest revision of %s: %w", row.ID, err)
	}
	return GitResource{Resource: resourceOf(row, refOf(latest)), Hash: deref(row.GitHash)}, true, nil
}

// CheckFile validates a file of a binding's folder as the revision of the
// project's resource with the ID, "" for a new one, whose default namespace
// is namespace, as saving it through the API does (K8S-05), checking no
// permission: its size, then the validation of its objects.
func (s *Service) CheckFile(ctx context.Context, projectID, resourceID, namespace, content string) (manifest.Report, error) {
	if err := checkContent(content); err != nil {
		return manifest.Report{}, err
	}
	return s.validate(ctx, projectID, resourceID, namespace, content)
}

// SameObjects reports whether the objects of the project's resource's latest
// revision, as q reads them, are objs: then a new default namespace changes
// none of them.
func (s *Service) SameObjects(ctx context.Context, q *queries.Queries, projectID, resourceID string, objs []manifest.Object) (bool, error) {
	rows, err := q.ListResourceObjects(ctx, queries.ListResourceObjectsParams{ProjectID: projectID, ResourceID: resourceID})
	if err != nil {
		return false, err
	}
	have := make([]Object, len(rows))
	for i, o := range rows {
		have[i] = Object{Group: o.ApiGroup, Version: o.Version, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}
	}
	return slices.Equal(objectsOf(objs), have), nil
}

// gitDescription returns a commit's subject as a revision's description,
// or "" when it can't be one.
func gitDescription(subject string) string {
	if projects.CheckDescription(subject) != nil {
		return ""
	}
	return subject
}

// CreateFromGit stores, through q, the resource named after w's file,
// managed by git, whose default namespace is namespace, its folder, with
// its revision 1, of the source git, and its objects, objs, on behalf of
// the binding's user, records resource.created and
// resource.revision_created, by system, and publishes resource.updated. It
// checks no permission, and doesn't validate the file: the caller does.
func (s *Service) CreateFromGit(ctx context.Context, q *queries.Queries, projectID, namespace string, w gitops.Write,
	objs []manifest.Object) (Resource, Revision, error) {
	id, by, now := ids.New(), w.Binding.UserID, store.TimeToDB(w.Now)
	row, err := q.CreateGitResource(ctx, queries.CreateGitResourceParams{
		ID: id, ProjectID: projectID, Name: w.File.Name, Namespace: namespace, CreatedAt: now, CreatedBy: by,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
		GitHash: &w.Hash,
	})
	if err != nil {
		return Resource{}, Revision{}, resourceErrors.Translate(err)
	}
	details := w.Details()
	details["name"] = w.File.Name
	if err := s.audit.Record(ctx, q, audit.Event{
		Action: audit.ResourceCreated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: id,
		Details: details,
	}); err != nil {
		return Resource{}, Revision{}, err
	}
	rev, err := s.addRevision(ctx, q, projectID, id, newRevision{content: w.File.Content,
		description: gitDescription(w.Commit.Subject), source: SourceGit, git: &w}, objs, now, by)
	if err != nil {
		return Resource{}, Revision{}, err
	}
	r := resourceOf(row, refOf(rev))
	return r, revisionOf(rev), s.pub.Updated(ctx, r, false)
}

// GitApply is what a sync of a binding writes to a resource that exists.
type GitApply struct {
	Write gitops.Write
	// Namespace is its default namespace: its file's folder.
	Namespace string
	// Revision says to write the file as a new revision, of the source
	// git, whose objects are Objects.
	Revision bool
	Objects  []manifest.Object
	// Paused says that the resource's auto-deploy stays paused: its file
	// didn't change since a restore paused it.
	Paused bool
	// Fields are what changes besides a revision, for the audit log: git,
	// when the resource comes under the binding, its file moves or comes
	// back, namespace, and auto_deploy_paused, when its auto-deploy
	// resumes.
	Fields []string
	// Adopted says that the resource comes under the binding.
	Adopted bool
}

// ApplyFromGit writes, through q, a's file of the binding's folder to the
// project's resource r, which git manages from then on: a new revision,
// with its objects, when a says so, its default namespace, and where git
// keeps it. It returns the new revision, or nil. It records
// resource.revision_created and, for the other fields that it changes,
// resource.updated, by system, on behalf of the binding's user, and
// publishes resource.updated. It checks no permission, and doesn't validate
// the file: the caller does.
func (s *Service) ApplyFromGit(ctx context.Context, q *queries.Queries, projectID string, r GitResource, a GitApply) (*Revision, error) {
	w, now := a.Write, store.TimeToDB(a.Write.Now)
	params := queries.ApplyGitResourceParams{
		ProjectID: projectID, ID: r.ID, Namespace: a.Namespace, GitBindingID: &w.Binding.ID, GitPath: &w.File.Path,
		GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject, GitHash: &w.Hash, UpdatedAt: now,
		UpdatedBy: w.Binding.UserID,
	}
	if a.Paused && r.Git != nil {
		params.GitPausedAt = new(store.TimeToDB(r.Git.PausedAt))
		params.GitPausedBy, params.GitPausedReason = &r.Git.PausedBy, &r.Git.PausedReason
	}
	row, err := q.ApplyGitResource(ctx, params)
	if err != nil {
		return nil, resourceErrors.Translate(err)
	}
	if len(a.Fields) > 0 {
		details := w.Details()
		details["name"], details["fields"] = r.Name, a.Fields
		if a.Adopted {
			details["adopted"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: audit.ResourceUpdated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: r.ID,
			Details: details,
		}); err != nil {
			return nil, err
		}
	}
	latest := r.Latest
	var out *Revision
	if a.Revision {
		rev, err := s.addRevision(ctx, q, projectID, r.ID, newRevision{content: w.File.Content,
			description: gitDescription(w.Commit.Subject), source: SourceGit, git: &w}, a.Objects, now, w.Binding.UserID)
		if err != nil {
			return nil, err
		}
		latest = refOf(rev)
		rv := revisionOf(rev)
		out = &rv
	}
	return out, s.pub.Updated(ctx, resourceOf(row, latest), false)
}

// GitOf returns the names and IDs of the project's resources that the
// binding's folder holds, with where git keeps each, as q reads them.
func (s *Service) GitOf(ctx context.Context, q *queries.Queries, projectID, bindingID string) ([]GitResource, error) {
	rows, err := q.ListGitResources(ctx, queries.ListGitResourcesParams{ProjectID: projectID, GitBindingID: &bindingID})
	if err != nil {
		return nil, err
	}
	out := make([]GitResource, len(rows))
	for i, r := range rows {
		out[i] = GitResource{Resource: Resource{ID: r.ID, ProjectID: projectID, Name: r.Name, Git: &gitops.Source{
			BindingID: bindingID, Path: deref(r.GitPath), Detached: r.GitDetached != 0, Missing: r.MissingFromGit != 0,
		}}}
	}
	return out, nil
}

// MarkMissingFromGit marks, through q, the project's resource r, whose file
// is gone from the binding's folder, as missing from git, and records
// resource.updated, by system: nothing is deleted, and nothing is
// undeployed.
func (s *Service) MarkMissingFromGit(ctx context.Context, q *queries.Queries, projectID string, r GitResource) error {
	if err := q.SetResourceMissingFromGit(ctx, queries.SetResourceMissingFromGitParams{ProjectID: projectID, ID: r.ID}); err != nil {
		return err
	}
	return s.audit.Record(ctx, q, audit.Event{
		Action: audit.ResourceUpdated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: r.ID,
		Details: audit.Details{"name": r.Name, "binding_id": r.Git.BindingID, "path": r.Git.Path,
			"fields": []string{"missing_from_git"}},
	})
}

// PausedFromGit returns the project's resources of the binding's folder
// whose auto-deploy a restore paused, by name, for the binding's view. It
// checks no permission: the binding's reader has checked theirs.
func (s *Service) PausedFromGit(ctx context.Context, projectID, bindingID string) ([]gitops.PausedObject, error) {
	rows, err := s.db.Read().ListAutoDeployPausedResources(ctx, queries.ListAutoDeployPausedResourcesParams{
		ProjectID: projectID, GitBindingID: &bindingID,
	})
	if err != nil {
		return nil, fmt.Errorf("resources: the paused resources of the binding %s: %w", bindingID, err)
	}
	out := make([]gitops.PausedObject, len(rows))
	for i, r := range rows {
		out[i] = gitops.PausedObject{Kind: TargetType, ID: r.ID, Name: r.Name, Path: deref(r.GitPath),
			PausedBy: deref(r.GitPausedBy), Reason: deref(r.GitPausedReason)}
		if r.GitPausedAt != nil {
			out[i].PausedAt = store.TimeFromDB(*r.GitPausedAt)
		}
	}
	return out, nil
}
