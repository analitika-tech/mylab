package stacks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/stacks/compose"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// Stacks from git (GIT-03, decided with the user on 2026-12-15): package
// gitdeploy reads a Swarm project's binding's folder, and writes its
// stacks through what follows, in its transactions, on behalf of the
// binding's user, by system. This package keeps what git manages from
// changing otherwise, and lets a user detach a stack, or attach it again.

// FollowGit has Attach ask g for a sync that reads a binding's folder
// again. The master calls it once, at startup.
func (s *Service) FollowGit(g *gitops.Service) { s.git = g }

// Detach detaches the project's stack with the ID from git, and returns
// it: a normal stack again, which the API may change, and whose file its
// binding skips until it's attached again. The caller needs stacks.update.
// A stack that didn't come from git is ErrNotFromGit; one that's detached
// already stays so. In one transaction, it detaches the stack, which ends a
// pause of its auto-deploy, and records stack.detached.
func (s *Service) Detach(ctx context.Context, projectID, id string) (Stack, error) {
	return s.setDetached(ctx, projectID, id, true)
}

// Attach attaches the project's stack with the ID to git again, and
// returns it: git manages it from then on, and its binding's next sync,
// which it asks for, reads the binding's whole folder, and writes the
// stack's file to it, as a new revision when it differs from the latest,
// which the binding's auto-deploy deploys. The caller needs stacks.update.
// A stack that didn't come from git is ErrNotFromGit; one that git manages
// already stays so. In one transaction, it attaches the stack, asks for the
// sync, and records stack.attached.
func (s *Service) Attach(ctx context.Context, projectID, id string) (Stack, error) {
	return s.setDetached(ctx, projectID, id, false)
}

// setDetached detaches the stack from git, or attaches it again.
func (s *Service) setDetached(ctx context.Context, projectID, id string, detached bool) (Stack, error) {
	if err := s.rbac.CheckProject(ctx, rbac.StacksUpdate, projectID); err != nil {
		return Stack{}, err
	}
	var st Stack
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: projectID, ID: id})
		if err != nil {
			return stackErrors.Translate(err)
		}
		latest, err := q.LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: id})
		if err != nil {
			return fmt.Errorf("stacks: the latest revision of %s: %w", id, err)
		}
		if row.GitBindingID == nil {
			return ErrNotFromGit
		}
		if (row.GitDetached != 0) == detached {
			st = stackOf(row, refOf(latest))
			return nil
		}
		if row, err = q.SetStackGitDetached(ctx, queries.SetStackGitDetachedParams{
			ProjectID: projectID, ID: id, GitDetached: boolInt(detached), UpdatedAt: store.TimeToDB(s.now()),
			UpdatedBy: request.FromContext(ctx).Principal.ID,
		}); err != nil {
			return stackErrors.Translate(err)
		}
		st = stackOf(row, refOf(latest))
		action := audit.StackDetached
		if !detached {
			action = audit.StackAttached
			if s.git != nil {
				if err := s.git.Reread(ctx, q, *row.GitBindingID); err != nil {
					return err
				}
			}
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action: action, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name, "binding_id": *row.GitBindingID, "path": deref(row.GitPath)},
		})
	})
	if err != nil {
		return Stack{}, fmt.Errorf("stacks: detach or attach the stack %s: %w", id, err)
	}
	return st, nil
}

// boolInt is b as a column stores it.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// GitStack is a stack, as a sync of a binding sees it.
type GitStack struct {
	Stack
	// Hash is the SHA-256 of its file as the binding's last sync read it,
	// or "" for none: one that didn't come from git, or that was attached
	// since, which the next sync compares with its latest revision.
	Hash string
}

// GitStackByName returns the project's stack with the name, as q reads
// it, and whether it exists, for a sync of a binding (GIT-03). It checks no
// permission: the binding's handler checks its user's.
func (s *Service) GitStackByName(ctx context.Context, q *queries.Queries, projectID, name string) (GitStack, bool, error) {
	row, err := q.GetStackByName(ctx, queries.GetStackByNameParams{ProjectID: projectID, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return GitStack{}, false, nil
	}
	if err != nil {
		return GitStack{}, false, err
	}
	latest, err := q.LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: projectID, StackID: row.ID})
	if err != nil {
		return GitStack{}, false, fmt.Errorf("stacks: the latest revision of %s: %w", row.ID, err)
	}
	return GitStack{Stack: stackOf(row, refOf(latest)), Hash: deref(row.GitHash)}, true, nil
}

// CheckFile validates a file of a binding's folder as the revision of the
// project's stack with the name, as saving it through the API does (DEP-02),
// checking no permission: its size, and the validation of Compose.
func (s *Service) CheckFile(ctx context.Context, projectID, name, content string) (compose.Report, error) {
	if err := checkContent(content); err != nil {
		return compose.Report{}, err
	}
	return s.validate(ctx, projectID, content, name)
}

// gitDescription returns a commit's subject as a revision's description,
// or "" when it can't be one.
func gitDescription(subject string) string {
	if projects.CheckDescription(subject) != nil {
		return ""
	}
	return subject
}

// CreateFromGit stores, through q, the stack named after w's file, managed
// by git, with its revision 1, of the source git, on behalf of the
// binding's user, and records stack.created and stack.revision_created, by
// system. It checks no permission, and doesn't validate the file: the
// caller does.
func (s *Service) CreateFromGit(ctx context.Context, q *queries.Queries, projectID string, w gitops.Write) (Stack, Revision, error) {
	id, by, now := ids.New(), w.Binding.UserID, store.TimeToDB(w.Now)
	row, err := q.CreateGitStack(ctx, queries.CreateGitStackParams{
		ID: id, ProjectID: projectID, Name: w.File.Name, CreatedAt: now, CreatedBy: by,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
		GitHash: &w.Hash,
	})
	if err != nil {
		return Stack{}, Revision{}, stackErrors.Translate(err)
	}
	details := w.Details()
	details["name"] = w.File.Name
	if err := s.audit.Record(ctx, q, audit.Event{
		Action: audit.StackCreated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: id,
		Details: details,
	}); err != nil {
		return Stack{}, Revision{}, err
	}
	rev, err := s.addRevision(ctx, q, projectID, id, newRevision{content: w.File.Content,
		description: gitDescription(w.Commit.Subject), source: SourceGit, git: &w}, now, by)
	if err != nil {
		return Stack{}, Revision{}, err
	}
	return stackOf(row, refOf(rev)), revisionOf(rev), nil
}

// GitApply is what a sync of a binding writes to a stack that exists.
type GitApply struct {
	Write gitops.Write
	// Revision says to write the file as a new revision, of the source
	// git.
	Revision bool
	// Paused says that the stack's auto-deploy stays paused: its file
	// didn't change since a restore paused it.
	Paused bool
	// Fields are what changes besides a revision, for the audit log: git,
	// when the stack comes under the binding, its file moves or comes
	// back, and auto_deploy_paused, when its auto-deploy resumes.
	Fields []string
	// Adopted says that the stack comes under the binding.
	Adopted bool
}

// ApplyFromGit writes, through q, a's file of the binding's folder to the
// project's stack st, which git manages from then on: a new revision, when
// a says so, and where git keeps it. It returns the new revision, or nil.
// It records stack.revision_created and, for the other fields that it
// changes, stack.updated, by system, on behalf of the binding's user. It
// checks no permission, and doesn't validate the file: the caller does.
func (s *Service) ApplyFromGit(ctx context.Context, q *queries.Queries, projectID string, st GitStack, a GitApply) (*Revision, error) {
	w, now := a.Write, store.TimeToDB(a.Write.Now)
	params := queries.ApplyGitStackParams{
		ProjectID: projectID, ID: st.ID, GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit,
		GitSubject: &w.Commit.Subject, GitHash: &w.Hash, UpdatedAt: now, UpdatedBy: w.Binding.UserID,
	}
	if a.Paused && st.Git != nil {
		params.GitPausedAt = new(store.TimeToDB(st.Git.PausedAt))
		params.GitPausedBy, params.GitPausedReason = &st.Git.PausedBy, &st.Git.PausedReason
	}
	if _, err := q.ApplyGitStack(ctx, params); err != nil {
		return nil, stackErrors.Translate(err)
	}
	if len(a.Fields) > 0 {
		details := w.Details()
		details["name"], details["fields"] = st.Name, a.Fields
		if a.Adopted {
			details["adopted"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Event{
			Action: audit.StackUpdated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: st.ID,
			Details: details,
		}); err != nil {
			return nil, err
		}
	}
	if !a.Revision {
		return nil, nil
	}
	rev, err := s.addRevision(ctx, q, projectID, st.ID, newRevision{content: w.File.Content,
		description: gitDescription(w.Commit.Subject), source: SourceGit, git: &w}, now, w.Binding.UserID)
	if err != nil {
		return nil, err
	}
	out := revisionOf(rev)
	return &out, nil
}

// GitOf returns the names and IDs of the project's stacks that the
// binding's folder holds, with where git keeps each, as q reads them.
func (s *Service) GitOf(ctx context.Context, q *queries.Queries, projectID, bindingID string) ([]GitStack, error) {
	rows, err := q.ListGitStacks(ctx, queries.ListGitStacksParams{ProjectID: projectID, GitBindingID: &bindingID})
	if err != nil {
		return nil, err
	}
	out := make([]GitStack, len(rows))
	for i, r := range rows {
		out[i] = GitStack{Stack: Stack{ID: r.ID, ProjectID: projectID, Name: r.Name, Git: &gitops.Source{
			BindingID: bindingID, Path: deref(r.GitPath), Detached: r.GitDetached != 0, Missing: r.MissingFromGit != 0,
		}}}
	}
	return out, nil
}

// MarkMissingFromGit marks, through q, the project's stack st, whose file
// is gone from the binding's folder, as missing from git, and records
// stack.updated, by system: nothing is deleted, and nothing is undeployed.
func (s *Service) MarkMissingFromGit(ctx context.Context, q *queries.Queries, projectID string, st GitStack) error {
	if err := q.SetStackMissingFromGit(ctx, queries.SetStackMissingFromGitParams{ProjectID: projectID, ID: st.ID}); err != nil {
		return err
	}
	return s.audit.Record(ctx, q, audit.Event{
		Action: audit.StackUpdated, Actor: audit.System, ProjectID: projectID, TargetType: TargetType, TargetID: st.ID,
		Details: audit.Details{"name": st.Name, "binding_id": st.Git.BindingID, "path": st.Git.Path,
			"fields": []string{"missing_from_git"}},
	})
}

// PausedFromGit returns the project's stacks of the binding's folder whose
// auto-deploy a restore paused, by name, for the binding's view. It checks
// no permission: the binding's reader has checked theirs.
func (s *Service) PausedFromGit(ctx context.Context, projectID, bindingID string) ([]gitops.PausedObject, error) {
	rows, err := s.db.Read().ListAutoDeployPausedStacks(ctx, queries.ListAutoDeployPausedStacksParams{
		ProjectID: projectID, GitBindingID: &bindingID,
	})
	if err != nil {
		return nil, fmt.Errorf("stacks: the paused stacks of the binding %s: %w", bindingID, err)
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
