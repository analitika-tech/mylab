package gitops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Repository is a git repository, without its secrets.
type Repository struct {
	ID string
	// Name is unique: a DNS label.
	Name string
	// URL is the repository's URL, as Endpoint.String writes it.
	URL    string
	Branch string
	// Auth is AuthNone, AuthSSHKey or AuthHTTPS.
	Auth string
	// DeployKey is an AuthSSHKey repository's public key, as
	// authorized_keys has it, to add on the forge as a read-only deploy
	// key.
	DeployKey     string
	HTTPSUsername string
	// PollInterval is how often a poll asks for the branch's head: 0 for
	// never.
	PollInterval time.Duration
	// HostKey is the pinned SSH host key, and PendingHostKey another one
	// that a sync saw, which waits to be accepted.
	HostKey          *HostKey
	PendingHostKey   *HostKey
	PendingHostKeyAt time.Time
	// NextPollAt is when the next poll is due; zero when polling is off.
	NextPollAt time.Time
	// SyncRequested reports whether a sync waits to run.
	SyncRequested bool
	// The last sync: when it ended, the head that it saw, and why it
	// failed, if it did.
	LastSyncAt    time.Time
	LastCommit    string
	LastErrorCode string
	LastError     string
	CreatedAt     time.Time
	CreatedBy     string
	UpdatedAt     time.Time
	UpdatedBy     string
}

// Insecure reports whether the URL is http://, over which a token goes in
// the clear.
func (r Repository) Insecure() bool {
	return strings.HasPrefix(r.URL, "http://")
}

func repositoryOf(row queries.GitRepository) Repository {
	return Repository{
		ID:               row.ID,
		Name:             row.Name,
		URL:              row.Url,
		Branch:           row.Branch,
		Auth:             row.Auth,
		DeployKey:        deref(row.SSHPublicKey),
		HTTPSUsername:    deref(row.HttpsUsername),
		PollInterval:     time.Duration(row.PollIntervalSeconds) * time.Second,
		HostKey:          hostKeyFromDB(row.HostKey),
		PendingHostKey:   hostKeyFromDB(row.PendingHostKey),
		PendingHostKeyAt: store.NullTimeFromDB(row.PendingHostKeyAt),
		NextPollAt:       store.NullTimeFromDB(row.NextPollAt),
		SyncRequested:    row.SyncRequestedAt != nil,
		LastSyncAt:       store.NullTimeFromDB(row.LastSyncAt),
		LastCommit:       deref(row.LastCommit),
		LastErrorCode:    deref(row.LastErrorCode),
		LastError:        deref(row.LastError),
		CreatedAt:        store.TimeFromDB(row.CreatedAt),
		CreatedBy:        row.CreatedBy,
		UpdatedAt:        store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:        row.UpdatedBy,
	}
}

// NewRepository is what Create needs.
type NewRepository struct {
	// Name is the repository's name: the URL's last segment, without
	// ".git", when it's "".
	Name string
	URL  string
	// Branch is DefaultBranch when it's "".
	Branch string
	// Auth is AuthSSHKey for an ssh:// URL and AuthNone for HTTP when it's
	// "".
	Auth          string
	HTTPSUsername string
	// HTTPSToken is read and not kept: the caller wipes it.
	HTTPSToken secret.Value
	// PollInterval is DefaultPollInterval when it's nil, and 0 turns
	// polling off.
	PollInterval *time.Duration
}

// RepositoryUpdate is a change to a repository: the fields that are set
// change. An HTTPSToken whose Reveal is nil keeps the stored one.
type RepositoryUpdate struct {
	Name          *string
	URL           *string
	Branch        *string
	Auth          *string
	HTTPSUsername *string
	// HTTPSToken is read and not kept: the caller wipes it.
	HTTPSToken   secret.Value
	PollInterval *time.Duration
}

// CreatedRepository is a new repository, with its webhook's secret, which
// nothing shows again.
type CreatedRepository struct {
	Repository
	WebhookSecret string
}

// nameForm is a repository's name: a DNS label.
var nameForm = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func checkName(name string) error {
	if !nameForm.MatchString(name) {
		return invalid("body.name", "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter "+
			"and ending with a letter or a digit")
	}
	return nil
}

// nameFrom makes a name of a URL's last segment: lower case, its other
// characters as hyphens.
func nameFrom(ep gitfetch.Endpoint) string {
	var b strings.Builder
	for _, r := range strings.ToLower(ep.Name()) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > MaxNameLength {
		name = strings.TrimRight(name[:MaxNameLength], "-")
	}
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "repo-" + name
	}
	return strings.TrimRight(name, "-")
}

// checkBranch checks a branch's name as git does, roughly: no whitespace,
// control characters, "..", "@{", or ~^:?*[\, no part that starts with a
// dot or ends with .lock, and no slash first or last.
func checkBranch(branch string) error {
	bad := branch == "" || len(branch) > MaxBranchLength || !utf8.ValidString(branch) ||
		strings.ContainsAny(branch, "~^:?*[\\") || strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.Contains(branch, "//") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.HasPrefix(branch, "-") || branch == "@" ||
		strings.IndexFunc(branch, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
	for part := range strings.SplitSeq(branch, "/") {
		bad = bad || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") || strings.HasSuffix(part, ".")
	}
	if bad {
		return invalid("body.branch", "isn't a branch's name: 1 to 255 characters, without whitespace, '..', or any of ~^:?*[\\")
	}
	return nil
}

func checkPollInterval(d time.Duration) error {
	if d != 0 && (d < MinPollInterval || d > MaxPollInterval || d%time.Second != 0) {
		return invalid("body.poll_interval_seconds", "isn't 0, for never, or 60 to 86400 seconds")
	}
	return nil
}

func checkUsername(username string) error {
	if username == "" || utf8.RuneCountInString(username) > MaxUsernameLength || strings.ContainsRune(username, ':') ||
		strings.IndexFunc(username, unicode.IsControl) >= 0 || strings.TrimSpace(username) != username {
		return invalid("body.https_username", "isn't 1 to 256 characters, without control characters, a colon, "+
			"or whitespace first or last")
	}
	return nil
}

func checkToken(token []byte) error {
	if len(token) == 0 || len(token) > MaxTokenBytes || !utf8.Valid(token) {
		return invalid("body.https_token", "isn't 1 to 4096 bytes of text")
	}
	return nil
}

// checkAuth checks the credentials against the URL's scheme: an ssh:// URL
// takes the repository's SSH key, and an HTTP one none, or a user and a
// token.
func checkAuth(ep gitfetch.Endpoint, auth string) error {
	switch {
	case auth != AuthNone && auth != AuthSSHKey && auth != AuthHTTPS:
		return invalid("body.auth", "isn't none, ssh_key or https")
	case ep.Scheme == gitfetch.SchemeSSH && auth != AuthSSHKey:
		return invalid("body.auth", "must be ssh_key for an ssh:// URL: the repository's own SSH key, as a deploy key")
	case ep.Scheme != gitfetch.SchemeSSH && auth == AuthSSHKey:
		return invalid("body.auth", "can't be ssh_key for an HTTP URL: none, or https with a user and a token")
	}
	return nil
}

func defaultAuth(ep gitfetch.Endpoint) string {
	if ep.Scheme == gitfetch.SchemeSSH {
		return AuthSSHKey
	}
	return AuthNone
}

// deployKey is a new SSH key of a repository: its private key in OpenSSH's
// format, as PEM, and its public key with the comment.
type deployKey struct {
	private secret.Value
	public  string
}

func newDeployKey(id string) (deployKey, error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return deployKey{}, fmt.Errorf("gitops: generate a key: %w", err)
	}
	defer clear(key)
	comment := "mylab-git:" + id
	block, err := ssh.MarshalPrivateKey(key, comment)
	if err != nil {
		return deployKey{}, fmt.Errorf("gitops: encode the key: %w", err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		return deployKey{}, fmt.Errorf("gitops: encode the public key: %w", err)
	}
	private := pem.EncodeToMemory(block)
	clear(block.Bytes)
	return deployKey{private: secret.New(private), public: publicKeyLine(pk) + " " + comment}, nil
}

// newWebhookSecret returns a random secret of 32 bytes, as hexadecimal.
func newWebhookSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// WebhookURL returns the URL of the repository's webhook.
func (s *Service) WebhookURL(id string) string {
	if s.PublicURL == nil {
		return "/api/v1/git/hooks/" + id
	}
	return strings.TrimSuffix(s.PublicURL.String(), "/") + "/api/v1/git/hooks/" + id
}

// List returns up to limit repositories, in the order of their IDs, from
// the one after the ID after. Every signed-in user reads them: they hold no
// secret, and a project's maintainer picks one to bind.
func (s *Service) List(ctx context.Context, after string, limit int) ([]Repository, error) {
	if _, err := s.RBAC.Caller(ctx); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListGitRepositories(ctx, queries.ListGitRepositoriesParams{AfterID: after, RowLimit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("gitops: list the repositories: %w", err)
	}
	out := make([]Repository, len(rows))
	for i, row := range rows {
		out[i] = repositoryOf(row)
	}
	return out, nil
}

// Get returns the repository, for every signed-in user.
func (s *Service) Get(ctx context.Context, id string) (Repository, error) {
	if _, err := s.RBAC.Caller(ctx); err != nil {
		return Repository{}, err
	}
	row, err := s.DB.Read().GetGitRepository(ctx, id)
	if err != nil {
		return Repository{}, repositoryErrors.Translate(err)
	}
	return repositoryOf(row), nil
}

// Create connects a repository, under git_repositories.manage. An ssh://
// one gets a new SSH key, whose public key the answer shows, to add on the
// forge as a read-only deploy key; its host key is pinned by the first
// sync. Nothing connects to the forge yet: a binding's creation, or a sync,
// does.
func (s *Service) Create(ctx context.Context, nr NewRepository) (CreatedRepository, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return CreatedRepository{}, err
	}
	ep, urlErr := gitfetch.ParseURL(nr.URL)
	if urlErr != nil {
		urlErr = invalid("body.url", urlErr.Error())
	}
	name := nr.Name
	if name == "" && urlErr == nil {
		name = nameFrom(ep)
	}
	branch := nr.Branch
	if branch == "" {
		branch = DefaultBranch
	}
	poll := DefaultPollInterval
	if nr.PollInterval != nil {
		poll = *nr.PollInterval
	}
	auth := nr.Auth
	var authErr, userErr, tokenErr error
	if urlErr == nil {
		if auth == "" {
			auth = defaultAuth(ep)
		}
		authErr = checkAuth(ep, auth)
	}
	token := nr.HTTPSToken.Reveal()
	switch {
	case auth == AuthHTTPS:
		userErr, tokenErr = checkUsername(nr.HTTPSUsername), checkToken(token)
	case nr.HTTPSUsername != "" || token != nil:
		userErr = invalid("body.https_username", "is only for auth https")
	}
	if err := apperr.JoinValidation(checkName(name), urlErr, checkBranch(branch), authErr, userErr, tokenErr,
		checkPollInterval(poll)); err != nil {
		return CreatedRepository{}, err
	}

	id := ids.New()
	params := queries.CreateGitRepositoryParams{
		ID: id, Name: name, Url: ep.String(), Branch: branch, Auth: auth,
		PollIntervalSeconds: int64(poll / time.Second),
	}
	var key deployKey
	if auth == AuthSSHKey {
		var err error
		if key, err = newDeployKey(id); err != nil {
			return CreatedRepository{}, err
		}
		defer key.private.Wipe()
		if params.SSHPrivateKey, err = s.Keyring.Seal(ctx, field(columnSSHKey, id), key.private.Reveal()); err != nil {
			return CreatedRepository{}, fmt.Errorf("gitops: seal the SSH key: %w", err)
		}
		params.SSHPublicKey = &key.public
	}
	if auth == AuthHTTPS {
		var err error
		if params.HttpsToken, err = s.Keyring.Seal(ctx, field(columnHTTPSToken, id), token); err != nil {
			return CreatedRepository{}, fmt.Errorf("gitops: seal the token: %w", err)
		}
		params.HttpsUsername = &nr.HTTPSUsername
	}
	webhookSecret := newWebhookSecret()
	var err error
	if params.WebhookSecret, err = s.Keyring.Seal(ctx, field(columnWebhookToken, id), []byte(webhookSecret)); err != nil {
		return CreatedRepository{}, fmt.Errorf("gitops: seal the webhook's secret: %w", err)
	}
	now := s.now()
	creator := request.FromContext(ctx).Principal.ID
	params.CreatedAt, params.CreatedBy = store.TimeToDB(now), creator
	params.UpdatedAt, params.UpdatedBy = params.CreatedAt, creator
	if poll != 0 {
		params.NextPollAt = ptr(store.TimeToDB(now.Add(poll)))
	}
	var row queries.GitRepository
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.CreateGitRepository(ctx, params); err != nil {
			return repositoryErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitRepositoryCreated, TargetType: RepositoryTarget, TargetID: id,
			Details: audit.Details{"name": name, "url": row.Url, "branch": branch, "auth": auth,
				"poll_interval_seconds": params.PollIntervalSeconds},
		})
	})
	if err != nil {
		return CreatedRepository{}, fmt.Errorf("gitops: create the repository %s: %w", name, err)
	}
	return CreatedRepository{Repository: repositoryOf(row), WebhookSecret: webhookSecret}, nil
}

// Update changes the repository, under git_repositories.manage. A change of
// the URL's host or port unpins the host key, which the next sync pins
// again; a change of an HTTPS URL's host needs the token again, so that the
// stored one goes only where it was given for. A change to ssh_key gives
// the repository a new SSH key, and a change from it drops the key.
func (s *Service) Update(ctx context.Context, id string, u RepositoryUpdate) (Repository, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return Repository{}, err
	}
	old, err := s.DB.Read().GetGitRepository(ctx, id)
	if err != nil {
		return Repository{}, repositoryErrors.Translate(err)
	}
	oldEP, err := gitfetch.ParseURL(old.Url)
	if err != nil {
		return Repository{}, fmt.Errorf("gitops: read the stored URL %q: %w", old.Url, err)
	}
	p := queries.UpdateGitRepositoryParams{
		ID: id, Name: old.Name, Url: old.Url, Branch: old.Branch, Auth: old.Auth,
		SSHPrivateKey: old.SSHPrivateKey, SSHPublicKey: old.SSHPublicKey,
		HttpsUsername: old.HttpsUsername, HttpsToken: old.HttpsToken,
		PollIntervalSeconds: old.PollIntervalSeconds, NextPollAt: old.NextPollAt,
		HostKey: old.HostKey, PendingHostKey: old.PendingHostKey, PendingHostKeyAt: old.PendingHostKeyAt,
	}
	var changed []string
	var errs []error
	ep := oldEP
	if u.Name != nil && *u.Name != old.Name {
		p.Name, changed = *u.Name, append(changed, "name")
		errs = append(errs, checkName(p.Name))
	}
	if u.URL != nil {
		if ep, err = gitfetch.ParseURL(*u.URL); err != nil {
			errs = append(errs, invalid("body.url", err.Error()))
			ep = oldEP
		} else if ep.String() != old.Url {
			p.Url, changed = ep.String(), append(changed, "url")
		}
	}
	if u.Branch != nil && *u.Branch != old.Branch {
		p.Branch, changed = *u.Branch, append(changed, "branch")
		errs = append(errs, checkBranch(p.Branch))
	}
	if u.Auth != nil && *u.Auth != old.Auth {
		p.Auth, changed = *u.Auth, append(changed, "auth")
	} else if u.URL != nil && ep.Scheme != oldEP.Scheme && u.Auth == nil {
		p.Auth = defaultAuth(ep)
		if p.Auth != old.Auth {
			changed = append(changed, "auth")
		}
	}
	errs = append(errs, checkAuth(ep, p.Auth))
	token := u.HTTPSToken.Reveal()
	if p.Auth == AuthHTTPS {
		if u.HTTPSUsername != nil {
			p.HttpsUsername = u.HTTPSUsername
			errs = append(errs, checkUsername(*u.HTTPSUsername))
			if *u.HTTPSUsername != deref(old.HttpsUsername) {
				changed = append(changed, "https_username")
			}
		} else if p.HttpsUsername == nil {
			errs = append(errs, invalid("body.https_username", "is required for auth https"))
		}
		hostChanged := ep.Host != oldEP.Host || ep.Port != oldEP.Port || ep.Scheme != oldEP.Scheme
		switch {
		case token != nil:
			errs = append(errs, checkToken(token))
			changed = append(changed, "https_token")
		case old.HttpsToken == nil:
			errs = append(errs, invalid("body.https_token", "is required for auth https"))
		case hostChanged:
			errs = append(errs, invalid("body.https_token", "is required again when the URL's host, port or "+
				"scheme changes, so that the stored token goes only where it was given for"))
		}
	} else if u.HTTPSUsername != nil || token != nil {
		errs = append(errs, invalid("body.https_username", "is only for auth https"))
	}
	if u.PollInterval != nil && int64(*u.PollInterval/time.Second) != old.PollIntervalSeconds {
		errs = append(errs, checkPollInterval(*u.PollInterval))
		p.PollIntervalSeconds, changed = int64(*u.PollInterval/time.Second), append(changed, "poll_interval_seconds")
		p.NextPollAt = nil
		if *u.PollInterval != 0 {
			p.NextPollAt = ptr(store.TimeToDB(s.now().Add(*u.PollInterval)))
		}
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Repository{}, err
	}

	var key deployKey
	switch {
	case p.Auth == AuthSSHKey && old.Auth != AuthSSHKey:
		if key, err = newDeployKey(id); err != nil {
			return Repository{}, err
		}
		defer key.private.Wipe()
		if p.SSHPrivateKey, err = s.Keyring.Seal(ctx, field(columnSSHKey, id), key.private.Reveal()); err != nil {
			return Repository{}, fmt.Errorf("gitops: seal the SSH key: %w", err)
		}
		p.SSHPublicKey = &key.public
	case p.Auth != AuthSSHKey:
		p.SSHPrivateKey, p.SSHPublicKey = nil, nil
	}
	switch {
	case p.Auth != AuthHTTPS:
		p.HttpsUsername, p.HttpsToken = nil, nil
	case token != nil:
		if p.HttpsToken, err = s.Keyring.Seal(ctx, field(columnHTTPSToken, id), token); err != nil {
			return Repository{}, fmt.Errorf("gitops: seal the token: %w", err)
		}
	}
	// Another host, or no SSH, unpins the host key.
	if ep.Scheme != gitfetch.SchemeSSH || ep.Host != oldEP.Host || ep.Port != oldEP.Port {
		p.HostKey, p.PendingHostKey, p.PendingHostKeyAt = nil, nil, nil
	}
	if len(changed) == 0 {
		return repositoryOf(old), nil
	}
	p.UpdatedAt, p.UpdatedBy = store.TimeToDB(s.now()), request.FromContext(ctx).Principal.ID
	var row queries.GitRepository
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.UpdateGitRepository(ctx, p); err != nil {
			return repositoryErrors.Translate(err)
		}
		details := audit.Details{"name": row.Name, "changed": changed}
		for _, c := range changed {
			switch c {
			case "url":
				details["url"] = row.Url
			case "branch":
				details["branch"] = row.Branch
			case "auth":
				details["auth"] = row.Auth
			case "poll_interval_seconds":
				details["poll_interval_seconds"] = row.PollIntervalSeconds
			}
		}
		if err := s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitRepositoryUpdated, TargetType: RepositoryTarget, TargetID: id, Details: details,
		}); err != nil {
			return err
		}
		// Another URL, branch or credentials: the bindings read again.
		if row.Url != old.Url || row.Branch != old.Branch || row.Auth != old.Auth || token != nil {
			_, err = q.RequestGitSync(ctx, queries.RequestGitSyncParams{
				ID: id, Now: ptr(store.TimeToDB(s.now())), Trigger: ptr(TriggerUser),
			})
		}
		return err
	})
	if err != nil {
		return Repository{}, fmt.Errorf("gitops: update the repository %s: %w", id, err)
	}
	s.syncer.wake()
	return repositoryOf(row), nil
}

// ErrRepositoryInUse is a repository that bindings still read.
func errRepositoryInUse(n int64) error {
	return apperr.New(apperr.Conflict, "git_repository_in_use",
		fmt.Sprintf("the repository has %d binding(s): delete them first", n)).
		WithDetails(apperr.Detail{Location: "bindings", Message: fmt.Sprint(n)})
}

// Delete deletes the repository, with its deliveries, under
// git_repositories.manage, unless bindings read it (409
// git_repository_in_use).
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return err
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountGitBindings(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errRepositoryInUse(n)
		}
		row, err := q.DeleteGitRepository(ctx, id)
		if err != nil {
			return repositoryErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitRepositoryDeleted, TargetType: RepositoryTarget, TargetID: id,
			Details: audit.Details{"name": row.Name, "url": row.Url},
		})
	})
	if err != nil {
		return fmt.Errorf("gitops: delete the repository %s: %w", id, err)
	}
	return nil
}

// RotateWebhookSecret gives the repository a new webhook secret, which it
// returns, and nothing shows again, under git_repositories.manage. The
// forge's deliveries signed with the old one are refused from now on.
func (s *Service) RotateWebhookSecret(ctx context.Context, id string) (Repository, string, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return Repository{}, "", err
	}
	webhookSecret := newWebhookSecret()
	sealed, err := s.Keyring.Seal(ctx, field(columnWebhookToken, id), []byte(webhookSecret))
	if err != nil {
		return Repository{}, "", fmt.Errorf("gitops: seal the webhook's secret: %w", err)
	}
	var row queries.GitRepository
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.SetGitWebhookSecret(ctx, queries.SetGitWebhookSecretParams{
			ID: id, WebhookSecret: sealed, UpdatedAt: store.TimeToDB(s.now()),
			UpdatedBy: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return repositoryErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitWebhookSecretRotated, TargetType: RepositoryTarget, TargetID: id,
			Details: audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return Repository{}, "", fmt.Errorf("gitops: rotate the webhook's secret of %s: %w", id, err)
	}
	return repositoryOf(row), webhookSecret, nil
}

// AcceptHostKey pins the repository's pending host key, which must have
// the fingerprint, under git_repositories.manage, and asks for a sync.
func (s *Service) AcceptHostKey(ctx context.Context, id, fingerprint string) (Repository, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return Repository{}, err
	}
	var row queries.GitRepository
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetGitRepository(ctx, id)
		if err != nil {
			return repositoryErrors.Translate(err)
		}
		pending := hostKeyFromDB(old.PendingHostKey)
		switch {
		case pending == nil:
			return ErrHostKeyNotPending
		case pending.Fingerprint != fingerprint:
			return ErrHostKeyMismatch
		}
		row, err = q.AcceptGitHostKey(ctx, queries.AcceptGitHostKeyParams{
			ID: id, PendingHostKey: old.PendingHostKey, Now: store.TimeToDB(s.now()),
			UpdatedBy: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return repositoryErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitHostKeyAccepted, TargetType: RepositoryTarget, TargetID: id,
			Details: audit.Details{"name": row.Name, "fingerprint": fingerprint},
		})
	})
	if err != nil {
		return Repository{}, fmt.Errorf("gitops: accept the host key of %s: %w", id, err)
	}
	s.syncer.wake()
	return repositoryOf(row), nil
}

// credentials opens the repository's sealed credentials, for a fetch. The
// caller wipes the token.
func (s *Service) credentials(ctx context.Context, row queries.GitRepository) (gitfetch.Credentials, error) {
	var c gitfetch.Credentials
	switch row.Auth {
	case AuthSSHKey:
		key, err := s.Keyring.Open(ctx, field(columnSSHKey, row.ID), row.SSHPrivateKey)
		if err != nil {
			return c, fmt.Errorf("gitops: open the SSH key of %s: %w", row.ID, err)
		}
		defer key.Wipe()
		if c.Signer, err = ssh.ParsePrivateKey(key.Reveal()); err != nil {
			return c, fmt.Errorf("gitops: read the SSH key of %s: %w", row.ID, err)
		}
	case AuthHTTPS:
		token, err := s.Keyring.Open(ctx, field(columnHTTPSToken, row.ID), row.HttpsToken)
		if err != nil {
			return c, fmt.Errorf("gitops: open the token of %s: %w", row.ID, err)
		}
		c.Username, c.Token = deref(row.HttpsUsername), token
	}
	return c, nil
}
