package gitopsapi

import (
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/gitops"
)

// The views of where git keeps a stack or a resource (GIT-03), which the
// stacks' and the resources' APIs share.

// GitSource is where git keeps a stack or a Kubernetes resource (GIT-03).
type GitSource struct {
	BindingID        string     `json:"binding_id" doc:"The ID of the binding whose folder holds the file: the project's."`
	Path             string     `json:"path" doc:"The file, from the repository's root." example:"projects/web/caddy/compose.yaml"`
	Commit           string     `json:"commit" doc:"The commit of the last sync that wrote a revision of it, or adopted it." example:"9fceb02d0ae598e95dc970b74767f19372d61af8"`
	Subject          string     `json:"subject" doc:"The first line of that commit's message." example:"Caddy 2.10"`
	Detached         bool       `json:"detached" doc:"Whether a user detached it from git: it's a normal one then, whose file the binding skips until it's attached again."`
	AutoDeployPaused bool       `json:"auto_deploy_paused" doc:"Whether a restore of an older revision paused the binding's auto-deploy for it: the next push that changes its file writes the file as a revision, resumes it and deploys it."`
	PausedAt         *time.Time `json:"paused_at" doc:"When the restore paused its auto-deploy; null when it isn't paused."`
	PausedBy         *string    `json:"paused_by" doc:"The ID of the user whose restore paused it; null when it isn't paused."`
	PausedReason     *string    `json:"paused_reason" doc:"Why its auto-deploy is paused, and what resumes it, for people; null when it isn't paused." example:"ops@example.com restored revision 2, as revision 4: auto-deploy resumes with the next push that changes projects/web/caddy/compose.yaml"`
}

// SourceOf returns g as the API shows it: null for nil.
func SourceOf(g *gitops.Source) api.Nullable[GitSource] {
	if g == nil {
		return api.Nullable[GitSource]{}
	}
	out := GitSource{
		BindingID: g.BindingID, Path: g.Path, Commit: g.Commit, Subject: g.Subject, Detached: g.Detached,
		AutoDeployPaused: g.AutoDeployPaused(),
	}
	if out.AutoDeployPaused {
		at := g.PausedAt.UTC()
		out.PausedAt, out.PausedBy, out.PausedReason = &at, nonEmpty(g.PausedBy), nonEmpty(g.PausedReason)
	}
	return api.NullableOf(out)
}

// GitRevision is the commit that a sync of a git binding wrote a revision
// from (GIT-03).
type GitRevision struct {
	Commit  string `json:"commit" doc:"The commit's SHA." example:"9fceb02d0ae598e95dc970b74767f19372d61af8"`
	Subject string `json:"subject" doc:"The first line of its message." example:"Caddy 2.10"`
}

// RevisionOf returns the commit of a revision of the source git as the API
// shows it: null for "", another source's.
func RevisionOf(commit, subject string) api.Nullable[GitRevision] {
	if commit == "" {
		return api.Nullable[GitRevision]{}
	}
	return api.NullableOf(GitRevision{Commit: commit, Subject: subject})
}

// GitPausedObject is a stack or a resource of a project's binding whose
// auto-deploy a restore paused (GIT-03).
type GitPausedObject struct {
	Kind     string    `json:"kind" enum:"stack,resource" doc:"A Swarm project's stack, or a Kubernetes project's resource."`
	ID       string    `json:"id" doc:"Its ID."`
	Name     string    `json:"name" doc:"Its name."`
	Path     string    `json:"path" doc:"Its file, from the repository's root."`
	PausedAt time.Time `json:"paused_at" doc:"When the restore paused its auto-deploy."`
	PausedBy string    `json:"paused_by" doc:"The ID of the user whose restore paused it."`
	Reason   string    `json:"reason" doc:"Why, and what resumes it, for people: the next push that changes its file, which writes the file as a revision, resumes the auto-deploy and deploys it."`
}
