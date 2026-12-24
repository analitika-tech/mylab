// Package gitops is GitOps (GIT-01, DESIGN §6.4): the git repositories that
// myLab follows, the bindings that map one folder of a repository to the
// platform or to a project, and the syncs that read what changed.
//
// A repository is a platform resource of the admins (git_repositories.manage):
// its URL, its branch, its credentials, which are none, an SSH key of its own
// that myLab generates, to add on the forge as a read-only deploy key, or an
// HTTPS user and token, sealed with the platform DEK, and the secret that
// its forge's webhook signs deliveries with. An SSH host key is pinned on
// first use, and another one stops the syncs until someone accepts it, as a
// server's does (RES-02).
//
// A binding maps one folder to something in myLab: the company's docs
// (platform_docs, docs/ by default, set up by an admin), the platform's
// playbooks (platform_playbooks, playbooks/, by platform_playbooks.manage),
// or a project (project, projects/<project's name>/, by the project's
// git_bindings.manage, where a maintainer may bind only that folder or one
// below it, and an admin any). There's one binding of each kind for the
// platform, and one for each project. The mapping lives in myLab, never in
// the repository, so that a push can't send files into another project. A
// binding acts on behalf of the user who set it up, and pauses, saying why,
// when they lose a permission that it needs.
//
// A sync asks for the branch's head; when it moved, or a binding hasn't
// seen it, it fetches the bindings' folders (package gitfetch), compares
// each file's hash with the last sync's, and hands what changed to the
// handlers of the bindings' kinds: DOC-03's docs, GIT-02's playbooks and
// GIT-03's stacks and resources.
// A webhook's delivery, a user, a new binding, or the poll interval asks for
// one; one repository's syncs never overlap.
package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// The target types of the audit events.
const (
	RepositoryTarget = "git_repository"
	BindingTarget    = "git_binding"
)

// The kinds of bindings.
const (
	KindPlatformDocs      = "platform_docs"
	KindPlatformPlaybooks = "platform_playbooks"
	KindProject           = "project"
)

// The credentials of a repository.
const (
	AuthNone   = "none"
	AuthSSHKey = "ssh_key"
	AuthHTTPS  = "https"
)

// The statuses of a binding.
const (
	StatusPending = "pending"
	StatusOK      = "ok"
	StatusError   = "error"
	StatusPaused  = "paused"
)

// What asks for a sync.
const (
	TriggerWebhook = "webhook"
	TriggerPoll    = "poll"
	TriggerUser    = "user"
	TriggerBinding = "binding"
)

// The defaults and limits of a repository.
const (
	DefaultBranch       = "main"
	DefaultPollInterval = 5 * time.Minute
	MinPollInterval     = time.Minute
	MaxPollInterval     = 24 * time.Hour
	MaxNameLength       = 63
	MaxBranchLength     = 255
	MaxUsernameLength   = 256
	MaxTokenBytes       = 4096
	MaxPathLength       = 1024
	// deliveriesKept is how many deliveries each repository keeps.
	deliveriesKept = 100
)

// The table and columns of the sealed fields: each sealed with the platform
// DEK for its row.
const (
	table              = "git_repositories"
	columnSSHKey       = "ssh_private_key"
	columnHTTPSToken   = "https_token"
	columnWebhookToken = "webhook_secret"
)

func field(column, id string) encryption.Field {
	return encryption.Field{Table: table, Column: column, RowID: id}
}

// The errors of GitOps, besides rbac's and the validation errors.
var (
	ErrRepositoryNotFound  = apperr.New(apperr.NotFound, "git_repository_not_found", "the git repository doesn't exist")
	ErrRepositoryNameTaken = apperr.New(apperr.Conflict, "git_repository_name_taken",
		"another git repository has this name").
		WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	ErrBindingNotFound = apperr.New(apperr.NotFound, "git_binding_not_found", "the binding doesn't exist")
	ErrBindingExists   = apperr.New(apperr.Conflict, "git_binding_exists",
		"a binding of this kind exists already: the platform has one of each kind, and each project one")
	ErrPathOutsideProject = apperr.New(apperr.Validation, "git_path_outside_project",
		"a maintainer binds only the project's own folder, projects/<project's name>/, or one below it: "+
			"an admin binds any folder")
	ErrPathTaken = apperr.New(apperr.Conflict, "git_path_taken",
		"another project's binding of the repository reads this folder, or one in it, or one that holds it")
	ErrHostKeyNotPending = apperr.New(apperr.Conflict, "host_key_not_pending",
		"the repository has no host key that waits to be accepted")
	ErrHostKeyMismatch = apperr.New(apperr.Conflict, "host_key_fingerprint_mismatch",
		"the pending host key doesn't have this fingerprint: it may have changed again").
		WithDetails(apperr.Detail{Location: "body.fingerprint", Message: "isn't the pending host key's"})
	ErrBindingNotPaused   = apperr.New(apperr.Conflict, "git_binding_not_paused", "the binding isn't paused")
	ErrWebhookRateLimited = apperr.New(apperr.RateLimited, "rate_limited",
		"the repository's webhook got too many deliveries")
)

var repositoryErrors = store.ErrorMap{
	NotFound: ErrRepositoryNotFound,
	Unique:   map[string]*apperr.Error{"git_repositories.name": ErrRepositoryNameTaken},
}

var bindingErrors = store.ErrorMap{
	NotFound: ErrBindingNotFound,
	// The index on (kind, ifnull(project_id, '')) has no columns to name.
	Unique: map[string]*apperr.Error{"index 'git_bindings_target'": ErrBindingExists},
}

// invalid is a validation error about one field.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// WebhookLimit bounds each repository's webhook deliveries, past the API's
// limit per client: a forge sends one per push.
var WebhookLimit = ratelimit.Limit{Count: 60, Per: time.Minute}

// Handler acts on a binding's files that a sync found changed: DOC-03's
// docs, GIT-02's playbooks and GIT-03's stacks and resources. It returns
// the files that it refused, with why, which the binding shows; an error
// fails the binding's sync.
type Handler interface {
	Apply(ctx context.Context, b Binding, s SyncedCommit, c Changes) ([]Problem, error)
}

// SyncedCommit is the commit that a sync read.
type SyncedCommit struct {
	Commit      string
	Subject     string
	CommittedAt time.Time
}

// Changes are a binding's files that changed since its last sync: added and
// changed ones with their content, and the paths of the removed ones.
type Changes struct {
	Added, Changed []gitfetch.File
	Removed        []string
	// Files are every file of the binding's folder at the commit, changed
	// or not, with its content, and Skipped the paths of the entries that
	// the sync didn't read, which the binding lists among its problems: for
	// a handler that reads the whole folder each time, as GIT-02's does,
	// since its problems replace the last sync's.
	Files   []gitfetch.File
	Skipped []string
}

// Problem is a file that a binding didn't take, and why.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Deps are what the service uses.
type Deps struct {
	DB      *store.DB
	RBAC    *rbac.Service
	Keyring *encryption.Keyring
	Audit   *audit.Recorder
	// PublicURL is the master's external URL, which the webhooks' URLs
	// start with.
	PublicURL *url.URL
	Log       *slog.Logger
}

// Config is how the syncs run.
type Config struct {
	// Fetcher fetches: gitfetch's defaults, through the address guard,
	// when it's nil.
	Fetcher *gitfetch.Client
	// Concurrency is how many repositories sync at once: 4 when it's 0.
	Concurrency int
	// Tick is how often the syncer looks for due polls: 5 s when it's 0.
	Tick time.Duration
}

// Service is GitOps. It's safe for concurrent use.
type Service struct {
	Deps
	cfg      Config
	fetcher  *gitfetch.Client
	now      func() time.Time
	webhooks *ratelimit.Limiter

	mu       sync.Mutex
	handlers map[string][]Handler
	deleted  []func(ctx context.Context, b Binding)
	paused   []PausedLister
	syncer   *syncer
}

// New returns the service.
func New(d Deps, cfg Config) *Service {
	s := &Service{
		Deps:     d,
		cfg:      cfg,
		fetcher:  cfg.Fetcher,
		now:      time.Now,
		webhooks: ratelimit.New(WebhookLimit),
		handlers: map[string][]Handler{},
	}
	if s.fetcher == nil {
		s.fetcher = &gitfetch.Client{}
	}
	s.syncer = newSyncer(s)
	// A role or a grant that changed may have taken a permission from a
	// binding's user: the syncer checks the bindings.
	d.RBAC.AddInvalidationHook(s.syncer.checkPermissionsSoon)
	return s
}

// AddHandler adds h to the handlers of the bindings of the kind, which run
// in the order of their addition. The packages that read the bindings'
// files add theirs at startup.
func (s *Service) AddHandler(kind string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[kind] = append(s.handlers[kind], h)
}

// AddDeletionHook adds h to what runs once a binding's deletion has
// committed, such as DOC-03's, which drops the binding's docs from memory:
// the database has deleted what references the binding. It must be quick,
// and it handles its own errors. A project's deletion, which deletes its
// binding, runs the projects' deletion hooks instead.
func (s *Service) AddDeletionHook(h func(ctx context.Context, b Binding)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, h)
}

// PausedLister lists the objects of a project's binding whose auto-deploy a
// restore paused (GIT-03), which the binding's view shows.
type PausedLister func(ctx context.Context, b Binding) ([]PausedObject, error)

// AddPausedLister adds l to what lists a project binding's objects whose
// auto-deploy is paused: GIT-03's stacks and resources add theirs at
// startup.
func (s *Service) AddPausedLister(l PausedLister) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = append(s.paused, l)
}

// complete adds to b what the binding's row doesn't hold: its objects whose
// auto-deploy is paused, for a project's binding.
func (s *Service) complete(ctx context.Context, b Binding) (Binding, error) {
	if b.Kind != KindProject {
		return b, nil
	}
	s.mu.Lock()
	listers := slices.Clone(s.paused)
	s.mu.Unlock()
	for _, l := range listers {
		objs, err := l(ctx, b)
		if err != nil {
			return Binding{}, fmt.Errorf("gitops: the paused objects of the binding %s: %w", b.ID, err)
		}
		b.AutoDeployPaused = append(b.AutoDeployPaused, objs...)
	}
	return b, nil
}

func (s *Service) handlersOf(kind string) []Handler {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handlers[kind]
}

// HostKey is an SSH host key.
type HostKey struct {
	// Type is the key's SSH type, such as ssh-ed25519.
	Type string
	// Fingerprint is its SHA-256 fingerprint, as ssh-keygen -l prints it.
	Fingerprint string
	// PublicKey is the key as authorized_keys has it, without a comment.
	PublicKey string
}

func hostKeyOf(key ssh.PublicKey) HostKey {
	return HostKey{Type: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), PublicKey: publicKeyLine(key)}
}

func publicKeyLine(key ssh.PublicKey) string {
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n")
}

// parseHostKey reads a stored host key, or returns nil for none.
func parseHostKey(line *string) (ssh.PublicKey, error) {
	if line == nil {
		return nil, nil
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(*line))
	if err != nil {
		return nil, fmt.Errorf("gitops: read the host key %q: %w", *line, err)
	}
	return key, nil
}

func hostKeyFromDB(line *string) *HostKey {
	key, err := parseHostKey(line)
	if err != nil || key == nil {
		return nil
	}
	hk := hostKeyOf(key)
	return &hk
}

func problemsFromDB(raw string) []Problem {
	var ps []Problem
	if err := json.Unmarshal([]byte(raw), &ps); err != nil {
		return nil
	}
	return ps
}

func ptr[T any](v T) *T { return &v }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// bindingOf returns the row as a Binding.
func bindingOf(row queries.GitBinding) Binding {
	return Binding{
		ID:               row.ID,
		RepositoryID:     row.RepositoryID,
		Kind:             row.Kind,
		ProjectID:        deref(row.ProjectID),
		Path:             row.Path,
		UserID:           row.UserID,
		Status:           row.Status,
		PausedReason:     deref(row.PausedReason),
		PausedPermission: deref(row.PausedPermission),
		LastCommit:       deref(row.LastCommit),
		LastSyncedAt:     store.NullTimeFromDB(row.LastSyncedAt),
		LastError:        deref(row.LastError),
		Problems:         problemsFromDB(row.Problems),
		FileCount:        int(row.FileCount),
		AutoDeploy:       row.AutoDeploy != 0,
		CreatedAt:        store.TimeFromDB(row.CreatedAt),
		UpdatedAt:        store.TimeFromDB(row.UpdatedAt),
	}
}
