package platformplaybooks

import (
	"context"
	"slices"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/gitops"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// FollowGit has the platform playbooks follow g's binding of the platform's
// playbooks (GIT-02): each sync of it writes the *.yml and *.yaml files
// directly in its folder to the platform playbooks, as a project binding's
// do to the project's (package playbooks), and Attach asks g to read the
// binding's folder again. The master calls it once, at startup.
func (s *Service) FollowGit(g *gitops.Service) {
	s.git = g
	g.AddHandler(gitops.KindPlatformPlaybooks, gitHandler{s: s})
}

// gitHandler writes the folder of the platform's playbooks' binding to the
// platform playbooks.
type gitHandler struct{ s *Service }

// Apply writes the playbooks of b's folder, while its user holds
// platform_playbooks.manage, which the binding pauses without.
func (h gitHandler) Apply(ctx context.Context, b gitops.Binding, c gitops.SyncedCommit, ch gitops.Changes) ([]gitops.Problem, error) {
	var may playbooks.GitMay
	e, err := h.s.rbac.Resolve(ctx, b.UserID)
	switch {
	case apperr.Is(err, apperr.NotFound):
		e = rbac.Effective{}
	case err != nil:
		return nil, err
	}
	if e.Status != users.Active || !e.HasPlatform(rbac.PlatformPlaybooksManage) {
		why := "the binding acts on behalf of its user, who doesn't hold " + string(rbac.PlatformPlaybooksManage)
		may = playbooks.GitMay{Create: why, Update: why}
	}
	return playbooks.GitApplier{DB: h.s.db, Scope: platformScope(h), Validate: playbooks.ValidatePlatform, Now: h.s.now}.
		Apply(ctx, b.Path, may, b, c, ch)
}

// platformScope is the platform playbooks, as a binding's sync writes them.
type platformScope struct{ s *Service }

func (p platformScope) List(ctx context.Context, q *queries.Queries) ([]playbooks.GitPlaybook, error) {
	rows, err := q.ListGitPlatformPlaybooks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]playbooks.GitPlaybook, len(rows))
	for i, r := range rows {
		out[i] = playbooks.GitPlaybook{
			ID: r.ID, Name: r.Name, ContentHash: r.ContentHash, Version: r.Version, BindingID: deref(r.GitBindingID),
			Path: deref(r.GitPath), Detached: r.GitDetached != 0, Missing: r.MissingFromGit != 0,
		}
	}
	return out, nil
}

func (p platformScope) Create(ctx context.Context, q *queries.Queries, w playbooks.GitWrite) error {
	id := ids.New()
	if _, err := q.CreateGitPlatformPlaybook(ctx, queries.CreateGitPlatformPlaybookParams{
		ID: id, Name: w.File.Name, Content: w.File.Content, ContentHash: w.Hash,
		CreatedAt: store.TimeToDB(w.Now), CreatedBy: w.Binding.UserID,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
	}); err != nil {
		return playbookErrors.Translate(err)
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlatformPlaybookCreated, Actor: audit.System, TargetType: TargetType, TargetID: id, Details: w.Details(),
	})
}

// Apply writes the file to the platform playbook with the ID. One that the
// binding adopts, such as one that an admin made by hand, loses its
// platform_only_variables (RES-10): from then on, whoever pushes to the
// binding writes what it does, and an admin declares again what it may use,
// which the audit event says.
func (p platformScope) Apply(ctx context.Context, q *queries.Queries, id string, w playbooks.GitWrite) error {
	details := w.Details()
	if w.Adopted {
		row, err := q.GetPlatformPlaybook(ctx, id)
		if err != nil {
			return playbookErrors.Translate(err)
		}
		if len(namesOf(row.PlatformOnlyVariables)) > 0 {
			if err := q.ClearPlatformOnlyVariables(ctx, id); err != nil {
				return err
			}
			details["fields"] = append(slices.Clone(w.Fields), "platform_only_variables")
			details["platform_only_variables"] = []string{}
		}
	}
	if _, err := q.ApplyGitPlatformPlaybook(ctx, queries.ApplyGitPlatformPlaybookParams{
		ID: id, Content: w.File.Content, ContentHash: w.Hash, Version: w.Version,
		GitBindingID: &w.Binding.ID, GitPath: &w.File.Path, GitCommit: &w.Commit.Commit, GitSubject: &w.Commit.Subject,
		UpdatedAt: store.TimeToDB(w.Now), UpdatedBy: w.Binding.UserID,
	}); err != nil {
		return playbookErrors.Translate(err)
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlatformPlaybookUpdated, Actor: audit.System, TargetType: TargetType, TargetID: id, Details: details,
	})
}

func (p platformScope) MarkMissing(ctx context.Context, q *queries.Queries, pb playbooks.GitPlaybook) error {
	if err := q.SetPlatformPlaybookMissingFromGit(ctx, pb.ID); err != nil {
		return err
	}
	return p.s.audit.Record(ctx, q, audit.Event{
		Action: audit.PlatformPlaybookUpdated, Actor: audit.System, TargetType: TargetType, TargetID: pb.ID,
		Details: playbooks.MissingDetails(pb),
	})
}
