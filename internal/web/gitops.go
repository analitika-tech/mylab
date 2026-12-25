package web

import (
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// GitOps (UI-42, GIT-01): the git repositories that an admin connects
// under Administration → Git, and the bindings that map their folders into
// mylab, the platform's two on a repository's page and a project's in its
// settings.

// The 403 pages' messages of the GitOps pages.
const (
	gitReposNotAllowed     = "Managing git repositories requires the permission git_repositories.manage."
	gitBindingNotAllowed   = "Managing the project's git binding requires the permission git_bindings.manage."
	gitPlaybooksNotAllowed = "Binding the platform's playbooks requires the permission platform_playbooks.manage."
)

// adminGitPath is the list of the git repositories.
const adminGitPath = "/admin/git"

// The kinds of a binding, as the API names them.
const (
	bindingPlatformDocs      = "platform_docs"
	bindingPlatformPlaybooks = "platform_playbooks"
	bindingProject           = "project"
)

// The credentials of a repository.
const (
	gitAuthSSHKey = "ssh_key"
	gitAuthHTTPS  = "https"
	gitAuthNone   = "none"
)

// gitRepoPath returns the path of the page of the repository with id.
func gitRepoPath(id string) string { return adminGitPath + "/" + url.PathEscape(id) }

// apiGitHostKey is an SSH host key, as the API shows it.
type apiGitHostKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
}

// apiGitPendingHostKey is a host key that a sync saw, and refused, which
// waits to be accepted.
type apiGitPendingHostKey struct {
	apiGitHostKey
	SeenAt time.Time `json:"seen_at"`
}

// apiGitRepository is a git repository that mylab follows, as the API
// shows it: never its token, its private key, or its webhook's secret.
type apiGitRepository struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	Branch string `json:"branch"`
	// Auth is its credentials: ssh_key, https or none.
	Auth string `json:"auth"`
	// DeployKey is an ssh_key repository's public key, to add on the forge
	// as a read-only deploy key, or nil.
	DeployKey     *string `json:"deploy_key"`
	HTTPSUsername *string `json:"https_username"`
	HasHTTPSToken bool    `json:"has_https_token"`
	// Insecure is an http:// URL, over which the token goes in the clear.
	Insecure            bool                  `json:"insecure"`
	WebhookURL          string                `json:"webhook_url"`
	PollIntervalSeconds int                   `json:"poll_interval_seconds"`
	HostKey             *apiGitHostKey        `json:"host_key"`
	PendingHostKey      *apiGitPendingHostKey `json:"pending_host_key"`
	NextPollAt          *time.Time            `json:"next_poll_at"`
	SyncRequested       bool                  `json:"sync_requested"`
	LastSyncAt          *time.Time            `json:"last_sync_at"`
	LastCommit          *string               `json:"last_commit"`
	LastErrorCode       *string               `json:"last_error_code"`
	LastError           *string               `json:"last_error"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
}

// apiGitRepositoryWithSecret is a repository with its webhook's secret,
// which only its creation and a rotation show.
type apiGitRepositoryWithSecret struct {
	apiGitRepository
	WebhookSecret string `json:"webhook_secret"`
}

// gitRepositoryRequest is the body of a repository's creation, and of its
// update, whose fields that it holds change. The UI sends every field of
// its form, which changes only those that differ.
type gitRepositoryRequest struct {
	Name                string  `json:"name,omitempty"`
	URL                 string  `json:"url,omitempty"`
	Branch              string  `json:"branch,omitempty"`
	Auth                string  `json:"auth,omitempty"`
	HTTPSUsername       *string `json:"https_username,omitempty"`
	HTTPSToken          string  `json:"https_token,omitempty"`
	PollIntervalSeconds *int    `json:"poll_interval_seconds,omitempty"`
}

// apiGitBindingResult is what a sync did for a binding.
type apiGitBindingResult struct {
	BindingID string  `json:"binding_id"`
	Kind      string  `json:"kind"`
	ProjectID *string `json:"project_id"`
	Status    string  `json:"status"`
	Added     int     `json:"added"`
	Changed   int     `json:"changed"`
	Removed   int     `json:"removed"`
	Error     *string `json:"error"`
}

// apiGitSyncResult is how a sync went: one that failed is a success of the
// API too, whose ErrorCode says why.
type apiGitSyncResult struct {
	RepositoryID string                `json:"repository_id"`
	OK           bool                  `json:"ok"`
	Commit       *string               `json:"commit"`
	Unchanged    bool                  `json:"unchanged"`
	ErrorCode    *string               `json:"error_code"`
	Error        *string               `json:"error"`
	Bindings     []apiGitBindingResult `json:"bindings"`
}

// apiGitProblem is a file that a binding didn't take, with why.
type apiGitProblem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// apiGitBinding is a binding of a repository's folder: the platform's
// docs or playbooks, or a project.
type apiGitBinding struct {
	ID           string  `json:"id"`
	RepositoryID string  `json:"repository_id"`
	Kind         string  `json:"kind"`
	ProjectID    *string `json:"project_id"`
	// Path is the folder that it reads, from the repository's root,
	// ending in /, or "" for the root itself.
	Path string `json:"path"`
	// Status is pending, ok, error or paused.
	Status string `json:"status"`
	// Reason says why it's paused, and Permission names the permission
	// that its user lost, when that's why.
	Reason       *string         `json:"reason"`
	Permission   *string         `json:"permission"`
	LastCommit   *string         `json:"last_commit"`
	LastSyncedAt *time.Time      `json:"last_synced_at"`
	LastError    *string         `json:"last_error"`
	Errors       []apiGitProblem `json:"errors"`
	FileCount    int             `json:"file_count"`
	// AutoDeploy is a project's binding's that deploys each revision of a
	// stack or a resource that its syncs write (GIT-03), and
	// AutoDeployPaused are the objects whose auto-deploy a restore paused.
	AutoDeploy       bool                 `json:"auto_deploy"`
	AutoDeployPaused []apiGitPausedObject `json:"auto_deploy_paused"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}

// apiGitPausedObject is a stack or a resource of a project's binding whose
// auto-deploy a restore paused (GIT-03), with why.
type apiGitPausedObject struct {
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	PausedAt time.Time `json:"paused_at"`
	Reason   string    `json:"reason"`
}

// path returns the path of the paused object's page in the project with
// projectID: a stack's or a resource's.
func (o apiGitPausedObject) path(projectID string) string {
	proj := apiProject{ID: projectID}
	if o.Kind == "resource" {
		return proj.resourcePath(o.ID)
	}
	return proj.stackPath(o.ID)
}

// apiGitDelivery is a delivery to a repository's webhook.
type apiGitDelivery struct {
	ID         string    `json:"id"`
	ReceivedAt time.Time `json:"received_at"`
	Forge      string    `json:"forge"`
	Event      string    `json:"event"`
	Delivery   string    `json:"delivery"`
	Ref        *string   `json:"ref"`
	After      *string   `json:"after"`
	// Outcome is accepted, ignored or rejected, as Reason says.
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	Status  int    `json:"status"`
	IP      string `json:"ip"`
}

// gitRepoAPIPath returns the API's path of the repository with id.
func gitRepoAPIPath(id string) string { return "/git/repositories/" + url.PathEscape(id) }

func (c *apiClient) gitRepositories() ([]apiGitRepository, error) {
	return listAll[apiGitRepository](c, "/git/repositories")
}

func (c *apiClient) gitRepository(id string) (apiGitRepository, error) {
	var r apiGitRepository
	err := c.call(http.MethodGet, gitRepoAPIPath(id), nil, &r)
	return r, err
}

func (c *apiClient) createGitRepository(in gitRepositoryRequest) (apiGitRepositoryWithSecret, error) {
	var r apiGitRepositoryWithSecret
	err := c.call(http.MethodPost, "/git/repositories", in, &r)
	return r, err
}

func (c *apiClient) updateGitRepository(id string, in gitRepositoryRequest) (apiGitRepository, error) {
	var r apiGitRepository
	err := c.call(http.MethodPatch, gitRepoAPIPath(id), in, &r)
	return r, err
}

func (c *apiClient) deleteGitRepository(id string) error {
	return c.call(http.MethodDelete, gitRepoAPIPath(id), nil, nil)
}

func (c *apiClient) syncGitRepository(id string) (apiGitSyncResult, error) {
	var r apiGitSyncResult
	err := c.call(http.MethodPost, gitRepoAPIPath(id)+"/sync", nil, &r)
	return r, err
}

func (c *apiClient) acceptGitHostKey(id, fingerprint string) error {
	return c.call(http.MethodPost, gitRepoAPIPath(id)+"/host-key/accept", map[string]string{"fingerprint": fingerprint}, nil)
}

func (c *apiClient) rotateGitWebhookSecret(id string) (apiGitRepositoryWithSecret, error) {
	var r apiGitRepositoryWithSecret
	err := c.call(http.MethodPost, gitRepoAPIPath(id)+"/webhook-secret", nil, &r)
	return r, err
}

// gitDeliveries returns a page of the repository's deliveries, the most
// recent first, from cursor, or from the first for "".
func (c *apiClient) gitDeliveries(id, cursor string) (apiPage[apiGitDelivery], error) {
	q := url.Values{"limit": {strconv.Itoa(gitDeliveriesPageSize)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page apiPage[apiGitDelivery]
	err := c.call(http.MethodGet, gitRepoAPIPath(id)+"/deliveries?"+q.Encode(), nil, &page)
	return page, err
}

// gitBindings returns the bindings that the viewer sees of the repository
// with repoID.
func (c *apiClient) gitBindings(repoID string) ([]apiGitBinding, error) {
	return listAll[apiGitBinding](c, "/git/bindings?"+url.Values{"repository_id": {repoID}}.Encode())
}

// bindingTarget is what a binding binds: a project, by its ID, or the
// platform's docs or playbooks, by the name of their path, docs or
// playbooks.
type bindingTarget struct {
	projectID, platform string
}

// apiPath returns the API's path of the target's binding.
func (t bindingTarget) apiPath() string {
	if t.projectID != "" {
		return "/projects/" + url.PathEscape(t.projectID) + "/git/binding"
	}
	return "/git/platform-bindings/" + url.PathEscape(t.platform)
}

func (c *apiClient) gitBinding(t bindingTarget) (apiGitBinding, error) {
	var b apiGitBinding
	err := c.call(http.MethodGet, t.apiPath(), nil, &b)
	return b, err
}

func (c *apiClient) createGitBinding(t bindingTarget, repoID, path string, autoDeploy bool) (apiGitBinding, error) {
	in := map[string]any{"repository_id": repoID, "path": path}
	if autoDeploy {
		// A project's binding's (GIT-03).
		in["auto_deploy"] = true
	}
	var b apiGitBinding
	err := c.call(http.MethodPost, t.apiPath(), in, &b)
	return b, err
}

// setAutoDeploy turns a project's binding's auto-deploy on or off (GIT-03).
func (c *apiClient) setAutoDeploy(t bindingTarget, on bool) error {
	return c.call(http.MethodPatch, t.apiPath(), map[string]bool{"auto_deploy": on}, nil)
}

// changeGitBinding pauses or resumes the target's binding: action is pause
// or resume.
func (c *apiClient) changeGitBinding(t bindingTarget, action string) error {
	return c.call(http.MethodPost, t.apiPath()+"/"+action, nil, nil)
}

func (c *apiClient) syncGitBinding(t bindingTarget) (apiGitSyncResult, error) {
	var r apiGitSyncResult
	err := c.call(http.MethodPost, t.apiPath()+"/sync", nil, &r)
	return r, err
}

func (c *apiClient) deleteGitBinding(t bindingTarget) error {
	return c.call(http.MethodDelete, t.apiPath(), nil, nil)
}

// gitDeliveriesPageSize is how many deliveries a repository's page shows at
// a time: the API keeps a repository's 100 most recent.
const gitDeliveriesPageSize = 50

// shortCommit returns a commit as the pages show it: its first 12
// characters, as labctl prints it.
func shortCommit(commit string) string {
	return commit[:min(len(commit), 12)]
}

// authLabel names a repository's credentials.
func authLabel(auth string) string {
	switch auth {
	case gitAuthSSHKey:
		return "SSH key of its own, as a deploy key"
	case gitAuthHTTPS:
		return "HTTPS user and token"
	case gitAuthNone:
		return "None: a public repository"
	}
	return auth
}

// pollLabel says how often a repository's poll asks for its branch's head.
func pollLabel(seconds int) string {
	if seconds == 0 {
		return "Never: only the webhook and Sync now sync it"
	}
	return "Every " + durationText(seconds)
}

// repoSyncStatus is the state of a repository's last sync.
func repoSyncStatus(r apiGitRepository) (status, string) {
	switch {
	case r.LastErrorCode != nil:
		return statusFailed, "Failed"
	case r.LastSyncAt == nil:
		return statusPending, "Not synced yet"
	}
	return statusSuccess, "Synced"
}

// bindingStatus is a binding's state: paused because its user lost a
// permission needs attention, and paused by hand is inactive.
func bindingStatus(b apiGitBinding) (status, string) {
	switch b.Status {
	case "pending":
		return statusPending, "Pending"
	case "ok":
		return statusSuccess, "Synced"
	case "error":
		return statusFailed, "Failed"
	case "paused":
		if b.Permission != nil {
			return statusWarning, "Paused"
		}
		return statusInactive, "Paused"
	}
	return statusInactive, b.Status
}

// bindingFolder shows a binding's folder: "/" for the repository's root.
func bindingFolder(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

// deliveryStatus is a delivery's outcome.
func deliveryStatus(d apiGitDelivery) (status, string) {
	switch d.Outcome {
	case "accepted":
		return statusSuccess, "Accepted"
	case "rejected":
		return statusFailed, "Rejected"
	}
	return statusInactive, "Ignored"
}

// deliveryReasons say why a delivery had its outcome.
var deliveryReasons = map[string]string{
	"sync_requested":    "A push to the branch: a sync was asked for.",
	"ping":              "The forge's ping.",
	"not_a_push":        "Not a push.",
	"other_branch":      "A push to another branch.",
	"missing_signature": "No signature: the webhook has no secret.",
	"bad_signature":     "Signed with another secret.",
	"rate_limited":      "Too many deliveries.",
}

// deliveryReason says why the delivery had its outcome.
func deliveryReason(d apiGitDelivery) string {
	if r, ok := deliveryReasons[d.Reason]; ok {
		return r
	}
	return d.Reason
}

// forgeLabels name the forges that send deliveries.
var forgeLabels = map[string]string{"github": "GitHub", "gitlab": "GitLab", "gitea": "Gitea", "forgejo": "Forgejo"}

// forgeLabel names the forge that sent a delivery.
func forgeLabel(forge string) string {
	if l, ok := forgeLabels[forge]; ok {
		return l
	}
	return "Unknown"
}

// syncFlash is the flash of a sync that the viewer asked for: what it
// read, or why it failed, with its code.
func syncFlash(r apiGitSyncResult) alert {
	if !r.OK {
		return alert{kind: noticeError, title: "Sync failed.", message: sentence(str(r.Error)), code: str(r.ErrorCode)}
	}
	commit := shortCommit(str(r.Commit))
	if r.Unchanged {
		return alert{kind: noticeSuccess, title: "Synced.", message: "Nothing new: the bindings had read " + commit + " already."}
	}
	for _, b := range r.Bindings {
		if b.Error != nil {
			return alert{kind: noticeWarning, title: "Synced, with errors.",
				message: "The repository is at " + commit + ", and a binding failed: " + sentence(*b.Error)}
		}
	}
	return alert{kind: noticeSuccess, title: "Synced.", message: "The bindings read " + commit + "."}
}

// gitFailure is failure, for a post of the GitOps pages: a 409, such as a
// repository that bindings read, or a binding that exists already, says
// why, as the API does, without the request's ID, since nothing went
// wrong.
func (s *server) gitFailure(r *http.Request, err error) (alert, int) {
	if e, ok := asAPIError(err); ok && e.status == http.StatusConflict {
		return alert{kind: noticeError, message: sentence(e.detail)}, e.status
	}
	return s.failure(r, err)
}
