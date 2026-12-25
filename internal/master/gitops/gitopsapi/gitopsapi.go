// Package gitopsapi is the HTTP API of GitOps (GIT-01, DESIGN §5): the git
// repositories, their webhook, their deliveries and syncs, and the
// bindings, which package gitops serves. No operation returns a token or a
// private key, and the webhook's secret only when it's made.
package gitopsapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
)

// The paths of the operations.
const (
	GitPath              = api.BasePath + "/git"
	RepositoriesPath     = GitPath + "/repositories"
	RepositoryPath       = RepositoriesPath + "/{repository_id}"
	SyncPath             = RepositoryPath + "/sync"
	AcceptHostKeyPath    = RepositoryPath + "/host-key/accept"
	WebhookSecretPath    = RepositoryPath + "/webhook-secret"
	DeliveriesPath       = RepositoryPath + "/deliveries"
	HookPath             = GitPath + "/hooks/{repository_id}"
	BindingsPath         = GitPath + "/bindings"
	PlatformBindingsPath = GitPath + "/platform-bindings"
	ProjectBindingPath   = api.ProjectPath + "/git/binding"
	pausePath, resume    = "/pause", "/resume"
	syncSuffix           = "/sync"
	filesPath            = "/files"
	tag                  = "GitOps"
	syncLimitName        = "git_syncs"
	defaultPollInterval  = int(gitops.DefaultPollInterval / time.Second)
	platformKindDocs     = "docs"
	platformKindPlaybook = "playbooks"
)

// MaxHookBytes bounds a webhook's delivery: a push of many commits is
// larger than the API's 1 MiB.
const MaxHookBytes = 4 << 20

// HookIPLimit is how often each client IP address may deliver to the
// webhooks; each repository takes 60 a minute besides.
var HookIPLimit = ratelimit.Limit{Count: 120, Per: time.Minute}

// SyncLimit is how often each user may ask for syncs.
var SyncLimit = ratelimit.Limit{Count: 10, Per: time.Minute}

// GitHostKey is an SSH host key.
type GitHostKey struct {
	Type        string `json:"type" doc:"The key's type, such as ssh-ed25519." example:"ssh-ed25519"`
	Fingerprint string `json:"fingerprint" doc:"Its SHA-256 fingerprint, as ssh-keygen -l prints it." example:"SHA256:Ux8u4a2eFSa1kQ6m6f0n1mQ8yH0sL6lU8p0sQ3a2b1c"`
	PublicKey   string `json:"public_key" doc:"The key as known_hosts has it, without a comment."`
}

// GitPendingHostKey is a host key that waits to be accepted.
type GitPendingHostKey struct {
	GitHostKey
	SeenAt time.Time `json:"seen_at" doc:"When a sync first saw it."`
}

func hostKeyOf(k *gitops.HostKey) GitHostKey {
	return GitHostKey{Type: k.Type, Fingerprint: k.Fingerprint, PublicKey: k.PublicKey}
}

// GitRepository is a git repository as the API shows it: never its token, its
// private key, or its webhook's secret.
type GitRepository struct {
	ID                  string                          `json:"id" doc:"The repository's ID."`
	Name                string                          `json:"name" doc:"Its name, unique: a DNS label." example:"infra"`
	URL                 string                          `json:"url" doc:"Its URL: ssh://, SCP's user@host:path, https:// or http://." example:"ssh://git@forgejo.example.com:2222/acme/infra.git"`
	Branch              string                          `json:"branch" doc:"The branch that it follows." example:"main"`
	Auth                string                          `json:"auth" enum:"none,ssh_key,https" doc:"Its credentials: none; ssh_key, its own SSH key, whose public key is deploy_key; or https, a user and a token, which the master stores encrypted and never returns."`
	DeployKey           *string                         `json:"deploy_key" doc:"An ssh_key repository's public key, to add on the forge as a read-only deploy key; null otherwise." example:"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIK1rQ5lYgNw0... mylab-git:01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f"`
	HTTPSUsername       *string                         `json:"https_username" doc:"An https repository's user; null otherwise."`
	HasHTTPSToken       bool                            `json:"has_https_token" doc:"Whether it has an HTTPS token, which the master never returns."`
	Insecure            bool                            `json:"insecure" doc:"Whether the URL is http://, over which the token goes in the clear."`
	WebhookURL          string                          `json:"webhook_url" doc:"The URL to give the forge's webhook, with the secret that the repository's creation showed, for push events, as JSON." example:"https://mylab.example.com/api/v1/git/hooks/01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f"`
	PollIntervalSeconds int                             `json:"poll_interval_seconds" doc:"How often a poll asks for the branch's head, in seconds: 0 for never." example:"300"`
	HostKey             api.Nullable[GitHostKey]        `json:"host_key" doc:"The SSH host key that the syncs accept, pinned by the first one; null before, and for HTTP."`
	PendingHostKey      api.Nullable[GitPendingHostKey] `json:"pending_host_key" doc:"Another host key that a sync saw, and refused, which waits to be accepted; null when there's none."`
	NextPollAt          *time.Time                      `json:"next_poll_at" doc:"When the next poll is due; null when polling is off."`
	SyncRequested       bool                            `json:"sync_requested" doc:"Whether a sync waits to run."`
	LastSyncAt          *time.Time                      `json:"last_sync_at" doc:"When the last sync ended; null before one."`
	LastCommit          *string                         `json:"last_commit" doc:"The branch's head that the last good sync saw; null before one."`
	LastErrorCode       *string                         `json:"last_error_code" doc:"Why the last sync failed, as a code, such as host_key_changed or auth_failed; null when it didn't."`
	LastError           *string                         `json:"last_error" doc:"Why, for people, in the master's words: never what the forge sent."`
	CreatedAt           time.Time                       `json:"created_at" doc:"When it was created."`
	CreatedBy           string                          `json:"created_by" doc:"The ID of the user who created it."`
	UpdatedAt           time.Time                       `json:"updated_at" doc:"When it last changed."`
	UpdatedBy           string                          `json:"updated_by" doc:"The ID of the user who last changed it."`
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonZero(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// RepositoryOf returns r as the API shows it, with the webhook URL of s.
func RepositoryOf(s *gitops.Service, r gitops.Repository) GitRepository {
	out := GitRepository{
		ID: r.ID, Name: r.Name, URL: r.URL, Branch: r.Branch, Auth: r.Auth,
		DeployKey: nonEmpty(r.DeployKey), HTTPSUsername: nonEmpty(r.HTTPSUsername), HasHTTPSToken: r.Auth == gitops.AuthHTTPS,
		Insecure: r.Insecure(), WebhookURL: s.WebhookURL(r.ID), PollIntervalSeconds: int(r.PollInterval / time.Second),
		NextPollAt: nonZero(r.NextPollAt), SyncRequested: r.SyncRequested, LastSyncAt: nonZero(r.LastSyncAt),
		LastCommit: nonEmpty(r.LastCommit), LastErrorCode: nonEmpty(r.LastErrorCode), LastError: nonEmpty(r.LastError),
		CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy, UpdatedAt: r.UpdatedAt.UTC(), UpdatedBy: r.UpdatedBy,
	}
	if r.HostKey != nil {
		out.HostKey = api.NullableOf(hostKeyOf(r.HostKey))
	}
	if r.PendingHostKey != nil {
		out.PendingHostKey = api.NullableOf(GitPendingHostKey{GitHostKey: hostKeyOf(r.PendingHostKey), SeenAt: r.PendingHostKeyAt.UTC()})
	}
	return out
}

// GitRepositoryWithSecret is a repository with its webhook's secret, which
// only its creation and a rotation show.
type GitRepositoryWithSecret struct {
	GitRepository
	WebhookSecret string `json:"webhook_secret" doc:"The secret to give the forge's webhook, shown once: the master stores it encrypted, and never returns it again. A rotation makes another."`
}

// GitCreateRepositoryRequest is the body of POST /api/v1/git/repositories.
type GitCreateRepositoryRequest struct {
	Name   string `json:"name,omitempty" required:"false" doc:"Its name: 1 to 63 lower-case letters, digits and hyphens, starting with a letter, unique. By default, the URL's last segment without .git." example:"infra"`
	URL    string `json:"url" doc:"Its URL, of up to 1024 bytes: ssh://[user@]host[:port]/path, SCP's [user@]host:path, https://host[:port]/path or http://host[:port]/path, without a password, a token, a query or a fragment. An SSH user defaults to git." example:"ssh://git@forgejo.example.com:2222/acme/infra.git"`
	Branch string `json:"branch,omitempty" required:"false" doc:"The branch to follow: main by default." example:"main"`
	Auth   string `json:"auth,omitempty" required:"false" enum:"none,ssh_key,https" doc:"Its credentials: ssh_key, the default and the only one for ssh://, a new SSH key of the repository's own, to add on the forge as a read-only deploy key; none, the default for HTTP, for a public repository; or https, a user and a token."`
	// HTTPSToken is decoded into memory that the API wipes when the
	// request ends.
	HTTPSUsername       string     `json:"https_username,omitempty" required:"false" doc:"For auth https: the user to sign in as, 1 to 256 characters, without a colon."`
	HTTPSToken          api.Secret `json:"https_token,omitempty" required:"false" doc:"For auth https: the token, such as a forge's access token that can read the repository, 1 to 4096 bytes. The master stores it encrypted, and never returns it."`
	PollIntervalSeconds *int       `json:"poll_interval_seconds,omitempty" required:"false" minimum:"0" maximum:"86400" doc:"How often a poll asks for the branch's head, in seconds: 300 by default, 0 for never, or 60 to 86400."`
}

// GitUpdateRepositoryRequest is the body of PATCH
// /api/v1/git/repositories/{repository_id}: the fields that it holds change.
type GitUpdateRepositoryRequest struct {
	Name   *string `json:"name,omitempty" required:"false" doc:"The new name, as on create."`
	URL    *string `json:"url,omitempty" required:"false" doc:"The new URL, as on create. Another host or port unpins the host key, which the next sync pins again. Another host, port or scheme of an https repository needs the token again."`
	Branch *string `json:"branch,omitempty" required:"false" doc:"The new branch."`
	Auth   *string `json:"auth,omitempty" required:"false" enum:"none,ssh_key,https" doc:"The new credentials, as on create: a change to ssh_key makes a new SSH key, whose public key must be added on the forge; a change from it drops the key."`
	// HTTPSToken is decoded into memory that the API wipes when the
	// request ends.
	HTTPSUsername       *string    `json:"https_username,omitempty" required:"false" doc:"The new HTTPS user."`
	HTTPSToken          api.Secret `json:"https_token,omitempty" required:"false" doc:"The new HTTPS token. Without it, the repository keeps its stored one."`
	PollIntervalSeconds *int       `json:"poll_interval_seconds,omitempty" required:"false" minimum:"0" maximum:"86400" doc:"The new poll interval, in seconds: 0 for never, or 60 to 86400."`
}

// GitAcceptHostKeyRequest is the body of POST …/host-key/accept.
type GitAcceptHostKeyRequest struct {
	Fingerprint string `json:"fingerprint" doc:"The SHA-256 fingerprint of the pending host key, as the repository shows it: what the caller checked against the forge's." example:"SHA256:Ux8u4a2eFSa1kQ6m6f0n1mQ8yH0sL6lU8p0sQ3a2b1c"`
}

// GitBindingResult is what a sync did for a binding.
type GitBindingResult struct {
	BindingID string  `json:"binding_id" doc:"The binding's ID."`
	Kind      string  `json:"kind" enum:"platform_docs,platform_playbooks,project" doc:"Its kind."`
	ProjectID *string `json:"project_id" doc:"A project binding's project; null for the platform's."`
	Status    string  `json:"status" enum:"ok,error,paused" doc:"Its status after the sync: paused when its user lost a permission that it needs."`
	Added     int     `json:"added" doc:"How many files of its folder the sync found new."`
	Changed   int     `json:"changed" doc:"How many it found changed."`
	Removed   int     `json:"removed" doc:"How many it found removed."`
	Error     *string `json:"error" doc:"Why the sync failed for it; null when it didn't."`
}

// GitSyncResult is how a sync went.
type GitSyncResult struct {
	RepositoryID string             `json:"repository_id" doc:"The repository's ID."`
	Trigger      string             `json:"trigger" enum:"webhook,poll,user,binding" doc:"What asked for the sync: a webhook's delivery, the poll interval, a user, or a binding's creation or resumption."`
	OK           bool               `json:"ok" doc:"Whether it succeeded."`
	Commit       *string            `json:"commit" doc:"The branch's head that it saw; null when it didn't get that far."`
	Unchanged    bool               `json:"unchanged" doc:"Whether every binding had seen the head already, so that nothing was fetched."`
	ErrorCode    *string            `json:"error_code" enum:"unreachable,timeout,address_not_allowed,tls_error,host_key_changed,auth_failed,repository_unavailable,branch_not_found,too_large,too_many_files,protocol_error,unexpected_response,internal_error" doc:"Why it failed, as a code; null when it didn't. host_key_changed: the forge presented another SSH host key, which is now the repository's pending_host_key, to accept once it's checked; auth_failed: the forge refused the deploy key or the token; repository_unavailable: it doesn't serve the repository, or the credentials can't read it; too_large and too_many_files: over 100 MB, or 10,000 files, in the bound folders."`
	Error        *string            `json:"error" doc:"Why, for people, in the master's words: never what the forge sent."`
	Bindings     []GitBindingResult `json:"bindings" nullable:"false" doc:"What it did for each binding of the repository."`
	StartedAt    time.Time          `json:"started_at" doc:"When it started."`
	EndedAt      time.Time          `json:"ended_at" doc:"When it ended."`
}

// SyncResultOf returns r as the API shows it.
func SyncResultOf(r gitops.SyncResult) GitSyncResult {
	out := GitSyncResult{
		RepositoryID: r.RepositoryID, Trigger: r.Trigger, OK: r.OK(), Commit: nonEmpty(r.Commit), Unchanged: r.Unchanged,
		ErrorCode: nonEmpty(r.ErrorCode), Error: nonEmpty(r.Error), Bindings: []GitBindingResult{},
		StartedAt: r.StartedAt.UTC(), EndedAt: r.EndedAt.UTC(),
	}
	for _, b := range r.Bindings {
		out.Bindings = append(out.Bindings, GitBindingResult{
			BindingID: b.BindingID, Kind: b.Kind, ProjectID: nonEmpty(b.ProjectID), Status: b.Status,
			Added: b.Added, Changed: b.Changed, Removed: b.Removed, Error: nonEmpty(b.Error),
		})
	}
	return out
}

// GitProblem is a file that a binding didn't take.
type GitProblem struct {
	Path    string `json:"path" doc:"The file's path, from the repository's root."`
	Message string `json:"message" doc:"Why it wasn't taken, such as a symbolic link, or a file over 1 MB."`
}

// GitBinding is a binding as the API shows it.
type GitBinding struct {
	ID           string       `json:"id" doc:"The binding's ID."`
	RepositoryID string       `json:"repository_id" doc:"Its repository's ID."`
	Kind         string       `json:"kind" enum:"platform_docs,platform_playbooks,project" doc:"What it binds: the company's docs, the platform's playbooks, or a project."`
	ProjectID    *string      `json:"project_id" doc:"A project binding's project; null for the platform's."`
	Path         string       `json:"path" doc:"The folder that it reads, from the repository's root, ending in /, or empty for the root itself." example:"projects/web/"`
	UserID       string       `json:"user_id" doc:"The user on whose behalf it acts: who created it, or resumed it last."`
	Status       string       `json:"status" enum:"pending,ok,error,paused" doc:"pending before its first sync; ok; error when its last sync failed, as last_error says; paused by a user, or because its user lost a permission that it needs, as reason says, and then its syncs skip it until it's resumed."`
	Reason       *string      `json:"reason" doc:"Why it's paused, for people, which names the permission that its user lost when that's why; null unless it's paused."`
	Permission   *string      `json:"permission" doc:"The permission that its user lost, when that's why it's paused; null otherwise." example:"git_bindings.manage"`
	LastCommit   *string      `json:"last_commit" doc:"The commit of its last good sync; null before one."`
	LastSyncedAt *time.Time   `json:"last_synced_at" doc:"When its last good sync was; null before one."`
	LastError    *string      `json:"last_error" doc:"Why its last sync failed; null when it didn't."`
	Errors       []GitProblem `json:"errors" nullable:"false" doc:"The files of its folder that it didn't take at last_commit, with why: one that failed the validation, or that its user may not write, and a revision that wasn't deployed, with why."`
	FileCount    int          `json:"file_count" doc:"How many files its folder held at last_commit."`
	AutoDeploy   bool         `json:"auto_deploy" doc:"Whether a project's binding deploys each revision of a stack or a resource that its syncs write, with the trigger gitops, on behalf of its user, who needs deployments.create (GIT-03). Always false for the platform's."`
	// AutoDeployPaused are the objects whose auto-deploy a restore paused.
	AutoDeployPaused []GitPausedObject `json:"auto_deploy_paused" nullable:"false" doc:"The project's stacks or resources whose auto-deploy a restore of an older revision paused, until the next push that changes each one's file: [] for none, and always for the platform's bindings."`
	CreatedAt        time.Time         `json:"created_at" doc:"When it was created."`
	UpdatedAt        time.Time         `json:"updated_at" doc:"When it last changed."`
}

// BindingOf returns b as the API shows it.
func BindingOf(b gitops.Binding) GitBinding {
	out := GitBinding{
		ID: b.ID, RepositoryID: b.RepositoryID, Kind: b.Kind, ProjectID: nonEmpty(b.ProjectID), Path: b.Path,
		UserID: b.UserID, Status: b.Status, Reason: nonEmpty(b.PausedReason), Permission: nonEmpty(b.PausedPermission),
		LastCommit: nonEmpty(b.LastCommit), LastSyncedAt: nonZero(b.LastSyncedAt), LastError: nonEmpty(b.LastError),
		Errors: []GitProblem{}, FileCount: b.FileCount, AutoDeploy: b.AutoDeploy, AutoDeployPaused: []GitPausedObject{},
		CreatedAt: b.CreatedAt.UTC(), UpdatedAt: b.UpdatedAt.UTC(),
	}
	for _, p := range b.Problems {
		out.Errors = append(out.Errors, GitProblem{Path: p.Path, Message: p.Message})
	}
	for _, o := range b.AutoDeployPaused {
		out.AutoDeployPaused = append(out.AutoDeployPaused, GitPausedObject{Kind: o.Kind, ID: o.ID, Name: o.Name, Path: o.Path,
			PausedAt: o.PausedAt.UTC(), PausedBy: o.PausedBy, Reason: o.Reason})
	}
	return out
}

// GitCreateBindingRequest is the body of a binding's creation.
type GitCreateBindingRequest struct {
	RepositoryID string `json:"repository_id" doc:"The repository's ID."`
	Path         string `json:"path,omitempty" required:"false" doc:"The folder to read, from the repository's root, such as projects/web/; / for the root itself. By default docs/ for the platform's docs, playbooks/ for its playbooks, and projects/<project's name>/ for a project. A project's maintainer may bind only that folder or one below it, else a 422 git_path_outside_project; an admin any. Another project's binding of the repository may not read the same folder, nor one in it, nor one that holds it: a 409 git_path_taken." example:"projects/web/"`
}

// GitCreateProjectBindingRequest is the body of a project's binding's
// creation.
type GitCreateProjectBindingRequest struct {
	GitCreateBindingRequest
	AutoDeploy bool `json:"auto_deploy,omitempty" required:"false" doc:"Deploy each revision of a stack or a resource that the binding's syncs write, with the trigger gitops (GIT-03); false by default. It needs deployments.create in the project too, the caller's now and the binding's user's at each deploy."`
}

// GitUpdateBindingRequest is the body of a project's binding's update: the
// fields that it holds change.
type GitUpdateBindingRequest struct {
	AutoDeploy *bool `json:"auto_deploy,omitempty" required:"false" doc:"Turn the auto-deploy on or off (GIT-03). Turning it on needs deployments.create in the project too, the caller's now and the binding's user's at each deploy."`
}

// GitBindingFile is a file of a binding's folder.
type GitBindingFile struct {
	Path      string    `json:"path" doc:"The file's path, from the repository's root."`
	Hash      string    `json:"hash" doc:"git's ID of its content."`
	Size      int64     `json:"size" doc:"Its size, in bytes."`
	Commit    string    `json:"commit" doc:"The commit in which the binding first saw it as it is."`
	ChangedAt time.Time `json:"changed_at" doc:"When the sync that saw it so ran."`
}

// GitDelivery is a webhook's delivery.
type GitDelivery struct {
	ID          string    `json:"id" doc:"The delivery's ID in the master."`
	ReceivedAt  time.Time `json:"received_at" doc:"When it came."`
	Forge       string    `json:"forge" enum:"github,gitlab,gitea,forgejo,unknown" doc:"The forge that sent it, from its headers."`
	Event       string    `json:"event" doc:"The forge's event, such as push." example:"push"`
	GitDelivery string    `json:"delivery" doc:"The forge's ID of the delivery, if it sent one."`
	Ref         *string   `json:"ref" doc:"The branch that a push moved, as refs/heads/<branch>; null for another event." example:"refs/heads/main"`
	After       *string   `json:"after" doc:"The commit that a push moved it to; null for another event."`
	Outcome     string    `json:"outcome" enum:"accepted,ignored,rejected" doc:"accepted: a sync was asked for; ignored: nothing to sync, as reason says; rejected: refused, as reason says."`
	Reason      string    `json:"reason" enum:"sync_requested,ping,not_a_push,other_branch,missing_signature,bad_signature,rate_limited" doc:"Why."`
	Status      int       `json:"status" doc:"The HTTP status that it got." example:"202"`
	IP          string    `json:"ip" doc:"The address that it came from."`
}

// GitHookResult is the answer to a delivery.
type GitHookResult struct {
	Outcome string `json:"outcome" enum:"accepted,ignored" doc:"accepted: a push to the branch, which asked for a sync; ignored: nothing to sync, as reason says."`
	Reason  string `json:"reason" enum:"sync_requested,ping,not_a_push,other_branch" doc:"Why."`
}

type (
	listInput struct{ api.ListParams }
	repoInput struct {
		RepositoryID string `path:"repository_id" doc:"The repository's ID."`
	}
	createRepoInput struct{ Body GitCreateRepositoryRequest }
	updateRepoInput struct {
		RepositoryID string `path:"repository_id" doc:"The repository's ID."`
		Body         GitUpdateRepositoryRequest
	}
	acceptInput struct {
		RepositoryID string `path:"repository_id" doc:"The repository's ID."`
		Body         GitAcceptHostKeyRequest
	}
	deliveriesInput struct {
		RepositoryID string `path:"repository_id" doc:"The repository's ID."`
		api.ListParams
	}
	bindingsInput struct {
		RepositoryID string `query:"repository_id" doc:"Only the bindings of the repository with this ID."`
		api.ListParams
	}
	projectInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
	}
	projectCreateInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
		Body      GitCreateProjectBindingRequest
	}
	projectUpdateInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
		Body      GitUpdateBindingRequest
	}
	projectFilesInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
		api.ListParams
	}
	listOnlyInput    struct{ api.ListParams }
	projectSyncInput struct {
		ProjectID string `path:"project_id" doc:"The project's ID."`
	}
	platformCreateInput struct{ Body GitCreateBindingRequest }
	hookInput           struct {
		RepositoryID    string `path:"repository_id" doc:"The repository's ID: the URL is public, and the signature is the credential."`
		ContentType     string `header:"Content-Type" doc:"The body's type: a form-encoded delivery holds its JSON in payload."`
		GitHubEvent     string `header:"X-GitHub-Event" doc:"GitHub's event."`
		GitHubDelivery  string `header:"X-GitHub-Delivery" doc:"GitHub's delivery ID."`
		HubSignature    string `header:"X-Hub-Signature-256" doc:"GitHub's signature: sha256=, then the HMAC-SHA256 of the body with the secret, in hexadecimal."`
		GiteaEvent      string `header:"X-Gitea-Event" doc:"Gitea's event."`
		GiteaDelivery   string `header:"X-Gitea-Delivery" doc:"Gitea's delivery ID."`
		GiteaSignature  string `header:"X-Gitea-Signature" doc:"Gitea's signature: the HMAC-SHA256 of the body with the secret, in hexadecimal."`
		ForgejoEvent    string `header:"X-Forgejo-Event" doc:"Forgejo's event."`
		ForgejoDelivery string `header:"X-Forgejo-Delivery" doc:"Forgejo's delivery ID."`
		ForgejoSig      string `header:"X-Forgejo-Signature" doc:"Forgejo's signature, as Gitea's."`
		GitLabEvent     string `header:"X-Gitlab-Event" doc:"GitLab's event, such as Push Hook."`
		GitLabToken     string `header:"X-Gitlab-Token" doc:"GitLab's secret token: the webhook's secret itself."`
		GitLabUUID      string `header:"X-Gitlab-Event-UUID" doc:"GitLab's delivery ID."`
		Payload         rawBody
	}
)

// rawBody is a delivery's body, as it came, which the signature covers,
// up to MaxHookBytes.
type rawBody struct {
	body []byte
	err  error
}

// Resolve reads the request's body: a larger one than MaxHookBytes is a
// 413.
func (b *rawBody) Resolve(ctx huma.Context) []error {
	r := ctx.BodyReader()
	if r == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r, MaxHookBytes+1))
	switch {
	case err != nil:
		b.err = huma.Error400BadRequest("the body can't be read: " + err.Error())
	case len(body) > MaxHookBytes:
		b.err = huma.Error413RequestEntityTooLarge(fmt.Sprintf("the body is larger than %d bytes", MaxHookBytes))
	default:
		b.body = body
	}
	return nil
}

type (
	repoOutput       struct{ Body GitRepository }
	repoSecretOutput struct{ Body GitRepositoryWithSecret }
	repoListOutput   struct{ Body api.Page[GitRepository] }
	syncOutput       struct{ Body GitSyncResult }
	bindingOutput    struct{ Body GitBinding }
	bindingListOut   struct{ Body api.Page[GitBinding] }
	filesOutput      struct{ Body api.Page[GitBindingFile] }
	deliveriesOutput struct{ Body api.Page[GitDelivery] }
	hookOutput       struct {
		Status int
		Body   GitHookResult
	}
)

func pollOf(seconds *int) *time.Duration {
	if seconds == nil {
		return nil
	}
	d := time.Duration(*seconds) * time.Second
	return &d
}

// pageOf pages a list that the service returns whole, by the items' keys.
func pageOf[T any](items []T, p api.ListParams, valid func(string) bool, keyOf func(T) string) (api.Page[T], error) {
	after, err := p.AfterKey(valid)
	if err != nil {
		return api.Page[T]{}, err
	}
	start := 0
	if after != "" {
		start = slices.IndexFunc(items, func(t T) bool { return keyOf(t) > after })
		if start < 0 {
			start = len(items)
		}
	}
	end := min(len(items), start+p.Limit+1)
	return api.NewPage(items[start:end], p.Limit, keyOf), nil
}

const repoDoc = "A repository's secrets, its HTTPS token, its SSH key's private key and its webhook's secret, are " +
	"stored encrypted, and no operation returns them: the webhook's secret is shown once, when the repository is " +
	"created or its secret rotated."

const syncDoc = " A sync connects to the forge through no proxy, to none of the addresses that the master's own " +
	"connections refuse (loopback, link-local, multicast, unspecified, 0.0.0.0/8, and the clouds' metadata " +
	"services), and over SSH accepts only the pinned host key, or pins the first one that it sees."

// RegisterGitOps registers on a the operations of GitOps, which s serves.
// s is nil when a serves no requests, as for the OpenAPI document.
func RegisterGitOps(a *api.API, s *gitops.Service) {
	registerRepositories(a, s)
	registerHook(a, s)
	registerBindings(a, s)
}

func registerRepositories(a *api.API, s *gitops.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-git-repositories", Method: http.MethodGet, Path: RepositoriesPath,
			Summary:     "List the git repositories",
			Description: "Lists the git repositories that mylab follows, in the order of their IDs, for every signed-in user: a project's maintainer picks one to bind. " + repoDoc,
			Tags:        []string{tag},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *listInput) (*repoListOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]GitRepository, len(list))
		for i, r := range list {
			items[i] = RepositoryOf(s, r)
		}
		return &repoListOutput{Body: api.NewPage(items, in.Limit, func(r GitRepository) string { return r.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-git-repository", Method: http.MethodPost, Path: RepositoriesPath,
			Summary: "Connect a git repository",
			Description: "Connects a git repository, which bindings then map into mylab. An ssh:// repository gets an SSH key " +
				"of its own, whose public key, deploy_key, must be added on the forge as a read-only deploy key; its host " +
				"key is pinned by the first sync. Give the forge's webhook the webhook_url and the webhook_secret, which " +
				"is shown only here, for push events: a push then syncs within seconds; the poll interval syncs " +
				"without a webhook too. Nothing connects to the forge yet. A name that another repository has is a 409 " +
				"git_repository_name_taken. " + repoDoc,
			Tags: []string{tag}, Errors: []int{http.StatusConflict}, DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *createRepoInput) (*repoSecretOutput, error) {
		r, err := s.Create(ctx, gitops.NewRepository{
			Name: in.Body.Name, URL: in.Body.URL, Branch: in.Body.Branch, Auth: in.Body.Auth,
			HTTPSUsername: in.Body.HTTPSUsername, HTTPSToken: in.Body.HTTPSToken.Value,
			PollInterval: pollOf(in.Body.PollIntervalSeconds),
		})
		if err != nil {
			return nil, err
		}
		return &repoSecretOutput{Body: GitRepositoryWithSecret{GitRepository: RepositoryOf(s, r.Repository), WebhookSecret: r.WebhookSecret}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-git-repository", Method: http.MethodGet, Path: RepositoryPath,
			Summary:     "Get a git repository",
			Description: "Returns the repository, with its deploy key, its webhook's URL, its host keys and its last sync, for every signed-in user. " + repoDoc,
			Tags:        []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *repoInput) (*repoOutput, error) {
		r, err := s.Get(ctx, in.RepositoryID)
		if err != nil {
			return nil, err
		}
		return &repoOutput{Body: RepositoryOf(s, r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-git-repository", Method: http.MethodPatch, Path: RepositoryPath,
			Summary: "Update a git repository",
			Description: "Changes the fields that the request holds, and asks for a sync when the URL, the branch or the " +
				"credentials change. Another host or port unpins the host key, which the next sync pins again; another " +
				"host, port or scheme of an https repository needs the token again, so that the stored one goes only " +
				"where it was given for. " + repoDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *updateRepoInput) (*repoOutput, error) {
		r, err := s.Update(ctx, in.RepositoryID, gitops.RepositoryUpdate{
			Name: in.Body.Name, URL: in.Body.URL, Branch: in.Body.Branch, Auth: in.Body.Auth,
			HTTPSUsername: in.Body.HTTPSUsername, HTTPSToken: in.Body.HTTPSToken.Value,
			PollInterval: pollOf(in.Body.PollIntervalSeconds),
		})
		if err != nil {
			return nil, err
		}
		return &repoOutput{Body: RepositoryOf(s, r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-git-repository", Method: http.MethodDelete, Path: RepositoryPath,
			Summary: "Delete a git repository",
			Description: "Deletes the repository, with its secrets and its deliveries. A repository that bindings read is a " +
				"409 git_repository_in_use: delete them first.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *repoInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.RepositoryID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "sync-git-repository", Method: http.MethodPost, Path: SyncPath,
			Summary: "Sync a git repository",
			Description: "Syncs the repository now, and answers once the sync ends: within 2 minutes. While another " +
				"sync of it runs, this one follows it. A sync that fails is still a 200, whose error_code says why. A " +
				"binding's manager syncs its repository with POST .../git/binding/sync. Each user may ask 10 times a " +
				"minute." + syncDoc,
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.GitRepositoriesManage),
		RateLimits: []api.RateLimit{{Limit: SyncLimit, By: api.PerPrincipal, Shared: syncLimitName}},
	}, func(ctx context.Context, in *repoInput) (*syncOutput, error) {
		r, err := s.Sync(ctx, in.RepositoryID)
		if err != nil {
			return nil, err
		}
		return &syncOutput{Body: SyncResultOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "accept-git-host-key", Method: http.MethodPost, Path: AcceptHostKeyPath,
			Summary: "Accept a git repository's host key",
			Description: "Pins the repository's pending host key, which a sync saw, and refused, as the one to accept from " +
				"now on, and asks for a sync. The fingerprint must be the pending key's: check it against the forge's " +
				"first. Without a pending key, it's a 409 host_key_not_pending; another fingerprint, a 409 " +
				"host_key_fingerprint_mismatch.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *acceptInput) (*repoOutput, error) {
		r, err := s.AcceptHostKey(ctx, in.RepositoryID, in.Body.Fingerprint)
		if err != nil {
			return nil, err
		}
		return &repoOutput{Body: RepositoryOf(s, r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "rotate-git-webhook-secret", Method: http.MethodPost, Path: WebhookSecretPath,
			Summary: "Rotate a git repository's webhook secret",
			Description: "Makes a new webhook secret, which the answer shows once: deliveries signed with the old one " +
				"are refused from now on, so give the forge's webhook the new one.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *repoInput) (*repoSecretOutput, error) {
		r, secret, err := s.RotateWebhookSecret(ctx, in.RepositoryID)
		if err != nil {
			return nil, err
		}
		return &repoSecretOutput{Body: GitRepositoryWithSecret{GitRepository: RepositoryOf(s, r), WebhookSecret: secret}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-git-deliveries", Method: http.MethodGet, Path: DeliveriesPath,
			Summary: "List a git repository's webhook deliveries",
			Description: "Lists the deliveries to the repository's webhook, the most recent first: each one's forge, event, " +
				"what the master did with it, and why. Each repository keeps its 100 most recent.",
			Tags: []string{tag}, Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.GitRepositoriesManage),
	}, func(ctx context.Context, in *deliveriesInput) (*deliveriesOutput, error) {
		before, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.Deliveries(ctx, in.RepositoryID, before, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]GitDelivery, len(list))
		for i, d := range list {
			items[i] = GitDelivery{
				ID: d.ID, ReceivedAt: d.ReceivedAt.UTC(), Forge: d.Forge, Event: d.Event, GitDelivery: d.Delivery,
				Ref: nonEmpty(d.Ref), After: nonEmpty(d.After), Outcome: d.Outcome, Reason: d.Reason, Status: d.Status, IP: d.IP,
			}
		}
		return &deliveriesOutput{Body: api.NewPage(items, in.Limit, func(d GitDelivery) string { return d.ID })}, nil
	})
}

func registerHook(a *api.API, s *gitops.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "receive-git-webhook", Method: http.MethodPost, Path: HookPath,
			Summary: "Receive a forge's push",
			Description: "The webhook of a git repository, for its forge's push events: GitHub's, GitLab's, Gitea's and " +
				"Forgejo's. The URL is public, and no session or token is needed: the delivery's signature is the " +
				"credential, made with the repository's webhook secret, which a delivery without is a 401 " +
				"missing_signature, and with another a 401 bad_signature. GitHub signs with X-Hub-Signature-256, Gitea " +
				"with X-Gitea-Signature, Forgejo with X-Forgejo-Signature, each the HMAC-SHA256 of the body; GitLab " +
				"sends the secret itself in X-Gitlab-Token. A push to the repository's branch asks for a sync, a 202 " +
				"accepted; another branch, a ping, or another event is a 200 ignored. Each delivery is recorded, with " +
				"what it got. A repository takes 60 a minute, and each client IP address 120, else a 429. The body, of " +
				"up to 4 MiB, is JSON, or a form whose payload holds it.",
			Tags: []string{tag}, Errors: []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusRequestEntityTooLarge},
			DefaultStatus: http.StatusAccepted, MaxBodyBytes: MaxHookBytes,
			RequestBody: &huma.RequestBody{
				Description: "The forge's delivery, as it sent it.",
				// Without schemas: the resolver reads the body as it came,
				// which the signature covers.
				Content: map[string]*huma.MediaType{"application/json": {}, "application/x-www-form-urlencoded": {}},
			},
		},
		Permission: api.Public,
		RateLimits: []api.RateLimit{{Limit: HookIPLimit, By: api.PerClientIP}},
	}, func(ctx context.Context, in *hookInput) (*hookOutput, error) {
		if in.Payload.err != nil {
			return nil, in.Payload.err
		}
		if !ids.Valid(in.RepositoryID) {
			return nil, gitops.ErrRepositoryNotFound
		}
		res, err := s.Receive(ctx, in.RepositoryID, gitops.Delivery{
			ContentType: in.ContentType, Body: in.Payload.body,
			Headers: map[string]string{
				gitops.HeaderGitHubEvent: in.GitHubEvent, gitops.HeaderGitHubDelivery: in.GitHubDelivery,
				gitops.HeaderHubSignature: in.HubSignature, gitops.HeaderGiteaEvent: in.GiteaEvent,
				gitops.HeaderGiteaDelivery: in.GiteaDelivery, gitops.HeaderGiteaSignature: in.GiteaSignature,
				gitops.HeaderForgejoEvent: in.ForgejoEvent, gitops.HeaderForgejoDelivery: in.ForgejoDelivery,
				gitops.HeaderForgejoSig: in.ForgejoSig, gitops.HeaderGitLabEvent: in.GitLabEvent,
				gitops.HeaderGitLabToken: in.GitLabToken, gitops.HeaderGitLabUUID: in.GitLabUUID,
			},
		})
		in.GitLabToken = ""
		if err != nil {
			return nil, err
		}
		return &hookOutput{Status: res.Status, Body: GitHookResult{Outcome: res.Outcome, Reason: res.Reason}}, nil
	})
}

const bindingDoc = "A binding maps one folder of a repository into mylab, on behalf of the user who set it up, and " +
	"pauses, saying why, when they lose the permission that it needs. The mapping lives in mylab, never in the " +
	"repository, so a push can't send files into another project. The platform has one binding of each kind, " +
	"and each project one."

func registerBindings(a *api.API, s *gitops.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-git-bindings", Method: http.MethodGet, Path: BindingsPath,
			Summary: "List the git bindings",
			Description: "Lists the bindings that the caller sees, in the order of their IDs: every one for an admin, the " +
				"platform's playbooks' for platform_playbooks.manage, and those of the projects that they see. " + bindingDoc,
			Tags: []string{tag},
		},
		Permission: api.Authenticated,
	}, func(ctx context.Context, in *bindingsInput) (*bindingListOut, error) {
		list, err := s.ListBindings(ctx, in.RepositoryID)
		if err != nil {
			return nil, err
		}
		items := make([]GitBinding, len(list))
		for i, b := range list {
			items[i] = BindingOf(b)
		}
		page, err := pageOf(items, in.ListParams, ids.Valid, func(b GitBinding) string { return b.ID })
		if err != nil {
			return nil, err
		}
		return &bindingListOut{Body: page}, nil
	})

	// A project's binding.
	project := func(op, method, path, summary, doc string, status int, errs ...int) huma.Operation {
		return huma.Operation{
			OperationID: op, Method: method, Path: ProjectBindingPath + path, Summary: summary,
			Description: doc + " " + bindingDoc, Tags: []string{tag}, Errors: append([]int{http.StatusNotFound}, errs...),
			DefaultStatus: status,
		}
	}
	api.Register(a, api.Operation{
		Operation: project("get-git-binding", http.MethodGet, "", "Get a project's git binding",
			"Returns the project's binding: its folder, status, last commit and errors, for the project's members.",
			0),
		Permission: string(rbac.ProjectRead),
	}, func(ctx context.Context, in *projectInput) (*bindingOutput, error) {
		return bindingResult(s.GetBinding(ctx, gitops.ProjectTarget(in.ProjectID)))
	})
	api.Register(a, api.Operation{
		Operation: project("create-git-binding", http.MethodPost, "", "Bind a git repository's folder to a project",
			"Binds a folder of a repository to the project, projects/<project's name>/ by default, and asks for a sync, "+
				"which reads the folder: its docs/ are the project's docs (DOC-03), its playbooks/ its playbooks "+
				"(GIT-02), and its other folders its stacks or resources (GIT-03). It needs git_bindings.manage, and "+
				"another folder git_repositories.manage too. A project that has a binding already is a 409 "+
				"git_binding_exists.", http.StatusCreated, http.StatusConflict),
		Permission: string(rbac.GitBindingsManage),
	}, func(ctx context.Context, in *projectCreateInput) (*bindingOutput, error) {
		return bindingResult(s.CreateBinding(ctx, gitops.ProjectTarget(in.ProjectID),
			gitops.NewBinding{RepositoryID: in.Body.RepositoryID, Path: in.Body.Path, AutoDeploy: in.Body.AutoDeploy}))
	})
	api.Register(a, api.Operation{
		Operation: project("update-git-binding", http.MethodPatch, "", "Update a project's git binding",
			"Changes what the request holds: the binding's auto-deploy (GIT-03), which deploys each revision of a "+
				"stack or a resource that its syncs write, with the trigger gitops, on behalf of its user, who needs "+
				"deployments.create at each deploy: without it, the revisions are saved, and the binding's errors "+
				"name the permission. Turning it on needs the caller's deployments.create in the project too, else "+
				"a 403. The binding still acts on behalf of its user.", 0),
		Permission: string(rbac.GitBindingsManage),
	}, func(ctx context.Context, in *projectUpdateInput) (*bindingOutput, error) {
		return bindingResult(s.UpdateBinding(ctx, gitops.ProjectTarget(in.ProjectID),
			gitops.BindingUpdate{AutoDeploy: in.Body.AutoDeploy}))
	})
	api.Register(a, api.Operation{
		Operation: project("pause-git-binding", http.MethodPost, pausePath, "Pause a project's git binding",
			"Pauses the project's binding: its syncs skip it until it's resumed.", 0),
		Permission: string(rbac.GitBindingsManage),
	}, func(ctx context.Context, in *projectInput) (*bindingOutput, error) {
		return bindingResult(s.PauseBinding(ctx, gitops.ProjectTarget(in.ProjectID)))
	})
	api.Register(a, api.Operation{
		Operation: project("resume-git-binding", http.MethodPost, resume, "Resume a project's git binding",
			"Resumes the project's paused binding, which acts on behalf of the caller from now on, and asks for a "+
				"sync, which reads its whole folder again. One that isn't paused is a 409 git_binding_not_paused.",
			0, http.StatusConflict),
		Permission: string(rbac.GitBindingsManage),
	}, func(ctx context.Context, in *projectInput) (*bindingOutput, error) {
		return bindingResult(s.ResumeBinding(ctx, gitops.ProjectTarget(in.ProjectID)))
	})
	api.Register(a, api.Operation{
		Operation: project("delete-git-binding", http.MethodDelete, "", "Delete a project's git binding",
			"Deletes the project's binding, with the files that it recorded, and the project's docs (DOC-03). What "+
				"else its syncs brought into the project stays.", 0),
		Permission: string(rbac.GitBindingsManage),
	}, func(ctx context.Context, in *projectInput) (*struct{}, error) {
		if err := s.DeleteBinding(ctx, gitops.ProjectTarget(in.ProjectID)); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
	api.Register(a, api.Operation{
		Operation: project("list-git-binding-files", http.MethodGet, filesPath, "List a project's git binding's files",
			"Lists the files of the binding's folder at its last good sync, in the order of their paths, with git's "+
				"ID of each one's content.", 0),
		Permission: string(rbac.ProjectRead),
	}, func(ctx context.Context, in *projectFilesInput) (*filesOutput, error) {
		return filesResult(ctx, s, gitops.ProjectTarget(in.ProjectID), in.ListParams)
	})

	// The project's binding's sync.
	api.Register(a, api.Operation{
		Operation: project("sync-git-binding", http.MethodPost, syncSuffix, "Sync a project's git binding",
			"Syncs the repository of the project's binding now, as a sync of the repository does, and answers once "+
				"it ends: within 2 minutes. A sync that fails is still a 200, whose error_code says why. Each user "+
				"may ask 10 times a minute."+syncDoc, 0),
		Permission: string(rbac.GitBindingsManage),
		RateLimits: []api.RateLimit{{Limit: SyncLimit, By: api.PerPrincipal, Shared: syncLimitName}},
	}, func(ctx context.Context, in *projectSyncInput) (*syncOutput, error) {
		r, err := s.SyncBinding(ctx, gitops.ProjectTarget(in.ProjectID))
		if err != nil {
			return nil, err
		}
		return &syncOutput{Body: SyncResultOf(r)}, nil
	})

	// The platform's bindings: the company's docs, an admin's, and the
	// platform's playbooks, platform_playbooks.manage's.
	registerPlatformBinding(a, s, platformKindDocs, gitops.KindPlatformDocs, rbac.GitRepositoriesManage,
		"the company's docs", "docs/", "DOC-03")
	registerPlatformBinding(a, s, platformKindPlaybook, gitops.KindPlatformPlaybooks, rbac.PlatformPlaybooksManage,
		"the platform's playbooks", "playbooks/", "GIT-02")
}

// registerPlatformBinding registers the operations of the platform's
// binding of the kind, under PlatformBindingsPath/name, which perm guards.
func registerPlatformBinding(a *api.API, s *gitops.Service, name, kind string, perm rbac.Permission, what, path, ticket string) {
	target := gitops.PlatformTarget(kind)
	op := func(id, method, suffix, summary, doc string, status int, errs ...int) api.Operation {
		return api.Operation{
			Operation: huma.Operation{
				OperationID: id, Method: method, Path: PlatformBindingsPath + "/" + name + suffix, Summary: summary,
				Description: doc + " It needs " + string(perm) + ". " + bindingDoc,
				Tags:        []string{tag}, Errors: append([]int{http.StatusNotFound}, errs...), DefaultStatus: status,
			},
			Permission: string(perm),
		}
	}
	api.Register(a, op("get-git-"+name+"-binding", http.MethodGet, "", "Get the binding of "+what,
		"Returns the platform's binding of "+what+": its folder, status, last commit and errors.", 0),
		func(ctx context.Context, _ *struct{}) (*bindingOutput, error) {
			return bindingResult(s.GetBinding(ctx, target))
		})
	api.Register(a, op("create-git-"+name+"-binding", http.MethodPost, "", "Bind a git repository's folder to "+what,
		"Binds a folder of a repository to "+what+", "+path+" by default ("+ticket+"), and asks for a sync. One "+
			"that exists already is a 409 git_binding_exists.", http.StatusCreated, http.StatusConflict),
		func(ctx context.Context, in *platformCreateInput) (*bindingOutput, error) {
			return bindingResult(s.CreateBinding(ctx, target, gitops.NewBinding{RepositoryID: in.Body.RepositoryID, Path: in.Body.Path}))
		})
	api.Register(a, op("pause-git-"+name+"-binding", http.MethodPost, pausePath, "Pause the binding of "+what,
		"Pauses the binding: its syncs skip it until it's resumed.", 0),
		func(ctx context.Context, _ *struct{}) (*bindingOutput, error) {
			return bindingResult(s.PauseBinding(ctx, target))
		})
	api.Register(a, op("resume-git-"+name+"-binding", http.MethodPost, resume, "Resume the binding of "+what,
		"Resumes the paused binding, which acts on behalf of the caller from now on, and asks for a sync. One "+
			"that isn't paused is a 409 git_binding_not_paused.", 0, http.StatusConflict),
		func(ctx context.Context, _ *struct{}) (*bindingOutput, error) {
			return bindingResult(s.ResumeBinding(ctx, target))
		})
	api.Register(a, op("delete-git-"+name+"-binding", http.MethodDelete, "", "Delete the binding of "+what,
		"Deletes the binding, with the files that it recorded, and the company's docs for the docs' binding "+
			"(DOC-03). What else its syncs brought in stays.", 0),
		func(ctx context.Context, _ *struct{}) (*struct{}, error) {
			if err := s.DeleteBinding(ctx, target); err != nil {
				return nil, err
			}
			return &struct{}{}, nil
		})
	api.Register(a, op("list-git-"+name+"-binding-files", http.MethodGet, filesPath, "List the files of the binding of "+what,
		"Lists the files of the binding's folder at its last good sync, in the order of their paths.", 0),
		func(ctx context.Context, in *listOnlyInput) (*filesOutput, error) {
			return filesResult(ctx, s, target, in.ListParams)
		})
	sync := op("sync-git-"+name+"-binding", http.MethodPost, syncSuffix, "Sync the binding of "+what,
		"Syncs the binding's repository now, and answers once the sync ends: within 2 minutes. A sync that fails "+
			"is still a 200, whose error_code says why."+syncDoc, 0)
	sync.RateLimits = []api.RateLimit{{Limit: SyncLimit, By: api.PerPrincipal, Shared: syncLimitName}}
	api.Register(a, sync, func(ctx context.Context, _ *struct{}) (*syncOutput, error) {
		r, err := s.SyncBinding(ctx, target)
		if err != nil {
			return nil, err
		}
		return &syncOutput{Body: SyncResultOf(r)}, nil
	})
}

func bindingResult(b gitops.Binding, err error) (*bindingOutput, error) {
	if err != nil {
		return nil, err
	}
	return &bindingOutput{Body: BindingOf(b)}, nil
}

func filesResult(ctx context.Context, s *gitops.Service, t gitops.Target, p api.ListParams) (*filesOutput, error) {
	after, err := p.AfterKey(func(k string) bool { return k != "" && !strings.ContainsRune(k, 0) })
	if err != nil {
		return nil, err
	}
	list, err := s.BindingFiles(ctx, t, after, p.Limit+1)
	if err != nil {
		return nil, err
	}
	items := make([]GitBindingFile, len(list))
	for i, f := range list {
		items[i] = GitBindingFile{Path: f.Path, Hash: f.Hash, Size: f.Size, Commit: f.Commit, ChangedAt: f.ChangedAt.UTC()}
	}
	return &filesOutput{Body: api.NewPage(items, p.Limit, func(f GitBindingFile) string { return f.Path })}, nil
}
