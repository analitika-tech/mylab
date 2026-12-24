// Package workers is the workers of the projects' servers, and the join
// tokens with which they register (DESIGN §6.1, §7.3, P12).
//
// A project's join token, an mlj_ token, registers a worker for one of the
// project's servers: the request names the server, and gives the host's
// SSH host keys, one of which must be the server's pinned key, which
// catches a wrong server. The worker then gets a credential of its own, an
// mlw_ token, which authenticates it as a worker principal, bound to its
// server and its project, until it's revoked: by hand, by a new
// registration of its server, or by the server's deletion. Workers aren't
// users, and no permission of the catalog admits them.
//
// The tokens and the credentials are stored as hashes only, and shown once.
package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/lifecycle"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The target types of the audit events.
const (
	JoinTokenTargetType = "join_token"
	WorkerTargetType    = "worker"
)

// The limits of join tokens and registrations.
const (
	// DefaultTokenTTL is how long a join token works, unless its creator
	// says otherwise, and MaxTokenTTL the longest.
	DefaultTokenTTL = 24 * time.Hour
	MaxTokenTTL     = 30 * 24 * time.Hour
	// MinTokenTTL is the shortest.
	MinTokenTTL = time.Minute
	// tokenKeep is how long a join token is kept once it expired, before
	// the cleanup deletes it.
	tokenKeep = 30 * 24 * time.Hour
	// MaxHostKeys is the most host keys that a registration gives.
	MaxHostKeys = 16
	// maxHostKeyLen is the length of the longest host key line.
	maxHostKeyLen = 16 << 10
)

// TokenStatus is a join token's status, which follows from its fields and
// the time.
type TokenStatus string

// The statuses of a join token.
const (
	TokenActive    TokenStatus = "active"
	TokenExpired   TokenStatus = "expired"
	TokenExhausted TokenStatus = "exhausted"
	TokenRevoked   TokenStatus = "revoked"
)

// JoinToken is a join token, without its token.
type JoinToken struct {
	ID          string
	ProjectID   string
	Description string
	Status      TokenStatus
	ExpiresAt   time.Time
	// MaxUses is how many workers the token may register, or 0 for as many
	// as it's used for until it expires.
	MaxUses    int64
	Uses       int64
	LastUsedAt time.Time
	// PlaybookRunID is the run that minted the token, or "".
	PlaybookRunID string
	CreatedAt     time.Time
	CreatedBy     string
	RevokedAt     time.Time
}

// NewJoinToken is what CreateJoinToken needs.
type NewJoinToken struct {
	Description string
	// ExpiresIn is how long the token works: DefaultTokenTTL when it's
	// zero, and from MinTokenTTL to MaxTokenTTL otherwise.
	ExpiresIn time.Duration
	// MaxUses, when it's more than 0, is how many workers the token may
	// register.
	MaxUses int64
	// PlaybookRunID names the playbook run of the project that mints the
	// token, as worker-install does (WRK-06), or is "".
	PlaybookRunID string
}

// Status is a worker's status.
type Status string

// The statuses of a worker.
const (
	Active  Status = "active"
	Revoked Status = "revoked"
)

// Reason is why a worker was revoked.
type Reason string

// The reasons of a revocation.
const (
	// ReasonManual: someone revoked it.
	ReasonManual Reason = "manual"
	// ReasonReplaced: its server registered a new worker.
	ReasonReplaced Reason = "replaced"
	// ReasonServerDeleted: its server was deleted.
	ReasonServerDeleted Reason = "server_deleted"
	// ReasonDisconnected: labctl cluster disconnect removed it from its
	// connected cluster (K8S-11).
	ReasonDisconnected Reason = "disconnected"
)

// Worker is a worker, without its credential.
type Worker struct {
	ID        string
	ProjectID string
	// ServerID is its server's ID, and ServerName the server's current
	// name: both "" once the server is deleted.
	ServerID      string
	ServerName    string
	JoinTokenID   string
	Status        Status
	Hostname      string
	OS            string
	Arch          string
	WorkerVersion string
	// EngineID is the host's Docker engine ID, or "".
	EngineID string
	// MachineID is the SHA-256 of the host's machine ID, as the worker's
	// latest connection said, or "" (WRK-08); a worker inside a cluster's,
	// of the cluster and its pod's ordinal.
	MachineID string
	// InCluster is set for a worker that runs inside the project's
	// connected Kubernetes cluster, which has no server (K8S-11).
	InCluster       bool
	RegisteredAt    time.Time
	LastConnectedAt time.Time
	RevokedAt       time.Time
	RevokedBy       string
	RevokedReason   Reason
}

// Registration is what a server says of its worker as it registers it.
type Registration struct {
	// ServerID is the server's ID, of the join token's project.
	ServerID      string
	Hostname      string
	OS            string
	Arch          string
	WorkerVersion string
	// EngineID is the host's Docker engine ID, or "".
	EngineID string
	// HostKeys are the host's public SSH host keys, the lines of its
	// /etc/ssh/ssh_host_*_key.pub files: one must be the server's pinned
	// key.
	HostKeys []string
	// InCluster is set for a worker that runs inside the join token's
	// project's connected Kubernetes cluster (K8S-11), which has neither a
	// server, nor host keys, nor an engine, but MachineID: the SHA-256 of
	// the cluster's kube-system namespace's UID and its pod's ordinal.
	InCluster bool
	MachineID string
}

// Identity is who a worker is, as whoami answers.
type Identity struct {
	WorkerID   string
	ProjectID  string
	ServerID   string
	ServerName string
}

// Filter selects workers: those with the status, and of the server, when
// they're set.
type Filter struct {
	Status   Status
	ServerID string
}

// The codes of the errors about registrations, which the audit log records
// too.
const (
	CodeUnknownServer      = "unknown_server"
	CodeHostKeyMismatch    = "host_key_mismatch"
	CodeHostInOtherProject = "host_in_other_project"
	// CodeClusterNotConnected is an in-cluster registration in a project
	// whose cluster isn't a connected Kubernetes cluster (K8S-11).
	CodeClusterNotConnected = "cluster_not_connected"
)

// The errors about join tokens and workers.
var (
	// ErrJoinTokenInvalid is a join token that's unknown, revoked,
	// expired or used up: the same answer for all four.
	ErrJoinTokenInvalid = apperr.New(apperr.Unauthenticated, "join_token_invalid",
		"the join token is unknown, revoked, expired or used up")
	// ErrWorkerRevoked is the credential of a worker that was revoked: it
	// stops, rather than retries.
	ErrWorkerRevoked = apperr.New(apperr.Unauthenticated, "worker_revoked",
		"the worker was revoked: register it again")
	// ErrCredentialInvalid is a worker credential that the master doesn't
	// know.
	ErrCredentialInvalid = apperr.New(apperr.Unauthenticated, "unauthorized", "the worker credential is invalid")
	// ErrJoinTokenNotFound is a join token that doesn't exist in the
	// project, and ErrNotFound a worker.
	ErrJoinTokenNotFound = apperr.New(apperr.NotFound, "join_token_not_found", "the join token doesn't exist")
	ErrNotFound          = apperr.New(apperr.NotFound, "worker_not_found", "the worker doesn't exist")
	// The refusals of a registration.
	errUnknownServer = apperr.New(apperr.Validation, CodeUnknownServer,
		"the server isn't one of the join token's project").
		WithDetails(apperr.Detail{Location: "body.server_id", Message: "isn't a server of the join token's project"})
	errHostKeyMismatch = apperr.New(apperr.Validation, CodeHostKeyMismatch,
		"none of the host keys is the server's pinned host key: the server ID names another host").
		WithDetails(apperr.Detail{Location: "body.host_keys", Message: "doesn't hold the server's pinned host key"})
	errHostInOtherProject = apperr.New(apperr.Conflict, CodeHostInOtherProject,
		"the host's Docker engine has an active worker in another project").
		WithDetails(apperr.Detail{Location: "body.engine_id", Message: "is an engine of another project"})
	errClusterInOtherProject = apperr.New(apperr.Conflict, CodeHostInOtherProject,
		"the cluster's pod has an active worker in another project: a cluster is connected to one project").
		WithDetails(apperr.Detail{Location: "body.machine_id", Message: "is a pod of another project's cluster"})
	errClusterNotConnected = apperr.New(apperr.Validation, CodeClusterNotConnected,
		"the join token's project hasn't a connected Kubernetes cluster: a worker inside a cluster registers only "+
			"in such a project").
		WithDetails(apperr.Detail{Location: "body.in_cluster", Message: "is set for a project whose cluster isn't connected"})
)

// tokenErrors and workerErrors translate the errors of the queries.
var (
	tokenErrors  = store.ErrorMap{NotFound: ErrJoinTokenNotFound}
	workerErrors = store.ErrorMap{NotFound: ErrNotFound}
)

// Service keeps the join tokens and the workers. It's safe for concurrent
// use.
type Service struct {
	db    *store.DB
	rbac  *rbac.Service
	audit *audit.Recorder
	log   *slog.Logger
	now   func() time.Time

	mu sync.Mutex
	// hooks run once a revocation commits.
	hooks []func(projectID, workerID string)
}

// New returns the Service of the workers in db, which authorizes with
// roles, and records its events with recorder. It adds the hook that
// revokes a server's worker as the server is deleted to srv.
func New(db *store.DB, roles *rbac.Service, srv *servers.Service, recorder *audit.Recorder, log *slog.Logger) *Service {
	s := &Service{db: db, rbac: roles, audit: recorder, log: log, now: time.Now}
	if srv != nil {
		srv.AddDeleteHook(s.serverDeleted)
	}
	return s
}

// AddRevocationHook adds h to the hooks that run once a revocation of a
// worker commits, with the worker's project and ID, such as the one that
// closes its connection (GW-01). It must be quick.
func (s *Service) AddRevocationHook(h func(projectID, workerID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h)
}

// tokenStatus returns the status of the join token that the row stores, at
// now.
func tokenStatus(row queries.JoinToken, now time.Time) TokenStatus {
	switch {
	case row.RevokedAt != nil:
		return TokenRevoked
	case !now.Before(store.TimeFromDB(row.ExpiresAt)):
		return TokenExpired
	case row.MaxUses != nil && row.Uses >= *row.MaxUses:
		return TokenExhausted
	}
	return TokenActive
}

// joinTokenOf returns the join token that the row stores, at now.
func joinTokenOf(row queries.JoinToken, now time.Time) JoinToken {
	t := JoinToken{
		ID:            row.ID,
		ProjectID:     row.ProjectID,
		Description:   row.Description,
		Status:        tokenStatus(row, now),
		ExpiresAt:     store.TimeFromDB(row.ExpiresAt),
		MaxUses:       deref(row.MaxUses),
		Uses:          row.Uses,
		PlaybookRunID: deref(row.PlaybookRunID),
		CreatedAt:     store.TimeFromDB(row.CreatedAt),
		CreatedBy:     row.CreatedBy,
	}
	if row.LastUsedAt != nil {
		t.LastUsedAt = store.TimeFromDB(*row.LastUsedAt)
	}
	if row.RevokedAt != nil {
		t.RevokedAt = store.TimeFromDB(*row.RevokedAt)
	}
	return t
}

// deref returns what p points to, or the zero value when it's nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// AuthenticateJoinToken authenticates an mlj_ token, as the API's
// authenticator of its prefix: a token that works makes the request's
// principal a join token of its project. One that's unknown, revoked,
// expired or used up is ErrJoinTokenInvalid.
func (s *Service) AuthenticateJoinToken(ctx context.Context, tok secret.Value) (request.Principal, error) {
	t := tok.Reveal()
	if !token.Join.Valid(t) {
		return request.Principal{}, ErrJoinTokenInvalid
	}
	row, err := s.db.Read().GetJoinTokenByHash(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return request.Principal{}, ErrJoinTokenInvalid
	}
	if err != nil {
		return request.Principal{}, fmt.Errorf("workers: look up a join token: %w", err)
	}
	if tokenStatus(row, s.now()) != TokenActive {
		return request.Principal{}, ErrJoinTokenInvalid
	}
	return request.Principal{Kind: request.JoinToken, ID: row.ID, ProjectID: row.ProjectID}, nil
}

// AuthenticateWorker authenticates an mlw_ credential, as the API's
// authenticator of its prefix: an active worker's makes the request's
// principal the worker, of its project and its server. A revoked worker's
// is ErrWorkerRevoked, and any other ErrCredentialInvalid.
func (s *Service) AuthenticateWorker(ctx context.Context, tok secret.Value) (request.Principal, error) {
	t := tok.Reveal()
	if !token.Worker.Valid(t) {
		return request.Principal{}, ErrCredentialInvalid
	}
	row, err := s.db.Read().GetWorkerByCredential(ctx, token.Hash(t))
	if errors.Is(err, sql.ErrNoRows) {
		return request.Principal{}, ErrCredentialInvalid
	}
	if err != nil {
		return request.Principal{}, fmt.Errorf("workers: look up a worker: %w", err)
	}
	if Status(row.Status) != Active {
		return request.Principal{}, ErrWorkerRevoked
	}
	return request.Principal{Kind: request.Worker, ID: row.ID, ProjectID: row.ProjectID, ServerID: deref(row.ServerID)}, nil
}

// ListJoinTokens returns up to limit of the join tokens of the project with
// the ID, in the order of their IDs, from the one after the ID after, or
// from the first when it's "": the revoked ones too with includeRevoked.
// The caller needs join_tokens.manage in the project.
func (s *Service) ListJoinTokens(ctx context.Context, projectID string, includeRevoked bool, after string, limit int) ([]JoinToken, error) {
	if err := s.rbac.CheckProject(ctx, rbac.JoinTokensManage, projectID); err != nil {
		return nil, err
	}
	var include int64
	if includeRevoked {
		include = 1
	}
	rows, err := s.db.Read().ListJoinTokens(ctx, queries.ListJoinTokensParams{
		ProjectID: projectID, AfterID: after, IncludeRevoked: include, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("workers: list the join tokens of the project %s: %w", projectID, err)
	}
	now := s.now()
	tokens := make([]JoinToken, len(rows))
	for i, row := range rows {
		tokens[i] = joinTokenOf(row, now)
	}
	return tokens, nil
}

// CreateJoinToken creates a join token in the project with the ID, and
// returns it with its token, an mlj_ token, which is stored only as its
// hash, and which the caller shows once and wipes. The caller needs
// join_tokens.manage in the project. In one transaction, it stores the
// token and records join_token.created, with when it expires, its
// max_uses and its playbook run. One that a personal access token creates
// never expires after the token, and goes with it when it's revoked.
func (s *Service) CreateJoinToken(ctx context.Context, projectID string, nt NewJoinToken) (JoinToken, secret.Value, error) {
	if err := s.rbac.CheckProject(ctx, rbac.JoinTokensManage, projectID); err != nil {
		return JoinToken{}, secret.Value{}, err
	}
	ttl := nt.ExpiresIn
	var ttlErr, usesErr error
	switch {
	case ttl == 0:
		ttl = DefaultTokenTTL
	case ttl < MinTokenTTL || ttl > MaxTokenTTL:
		ttlErr = invalid("body.expires_in_seconds", fmt.Sprintf("isn't from %d to %d seconds",
			int(MinTokenTTL/time.Second), int(MaxTokenTTL/time.Second)))
	}
	if nt.MaxUses < 0 {
		usesErr = invalid("body.max_uses", "is less than 1")
	}
	if err := apperr.JoinValidation(projects.CheckDescription(nt.Description), ttlErr, usesErr); err != nil {
		return JoinToken{}, secret.Value{}, err
	}

	now := s.now()
	expires := now.Add(ttl)
	tok, hash := token.New(token.Join)
	params := queries.CreateJoinTokenParams{
		ID:          ids.New(),
		ProjectID:   projectID,
		TokenHash:   hash,
		Description: nt.Description,
		CreatedAt:   store.TimeToDB(now),
		CreatedBy:   request.FromContext(ctx).Principal.ID,
	}
	// A join token that a personal access token creates goes with it: it
	// never expires after it, and its revocation revokes it (LATER-01).
	if pat := request.FromContext(ctx).Principal.Token; pat != nil {
		params.PatID = &pat.ID
		if expires.After(pat.ExpiresAt) {
			expires = pat.ExpiresAt
		}
	}
	params.ExpiresAt = store.TimeToDB(expires)
	if nt.MaxUses > 0 {
		params.MaxUses = &nt.MaxUses
	}
	if nt.PlaybookRunID != "" {
		params.PlaybookRunID = &nt.PlaybookRunID
	}
	var row queries.JoinToken
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if nt.PlaybookRunID != "" {
			// A history link, of the same project.
			_, err := q.GetPlaybookRunState(ctx, queries.GetPlaybookRunStateParams{ProjectID: projectID, ID: nt.PlaybookRunID})
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("workers: the playbook run %s isn't the project's", nt.PlaybookRunID)
			}
			if err != nil {
				return err
			}
		}
		var err error
		if row, err = q.CreateJoinToken(ctx, params); err != nil {
			return err
		}
		var maxUses any
		if params.MaxUses != nil {
			maxUses = *params.MaxUses
		}
		var runID any
		if params.PlaybookRunID != nil {
			runID = *params.PlaybookRunID
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.JoinTokenCreated,
			ProjectID:  projectID,
			TargetType: JoinTokenTargetType,
			TargetID:   row.ID,
			Details: audit.Details{
				"expires_at":      store.TimeFromDB(row.ExpiresAt).UTC().Format(time.RFC3339),
				"max_uses":        maxUses,
				"playbook_run_id": runID,
			},
		})
	})
	if err != nil {
		tok.Wipe()
		return JoinToken{}, secret.Value{}, fmt.Errorf("workers: create a join token in the project %s: %w", projectID, err)
	}
	return joinTokenOf(row, now), tok, nil
}

// RevokeJoinToken revokes the join token with the ID of the project with
// the ID, and records join_token.revoked. The caller needs
// join_tokens.manage in the project. Revoking a revoked token does
// nothing.
func (s *Service) RevokeJoinToken(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.JoinTokensManage, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetJoinToken(ctx, queries.GetJoinTokenParams{ProjectID: projectID, ID: id})
		if err != nil {
			return tokenErrors.Translate(err)
		}
		if row.RevokedAt != nil {
			return nil
		}
		_, err = q.RevokeJoinToken(ctx, queries.RevokeJoinTokenParams{
			ProjectID: projectID, ID: id,
			RevokedAt: new(store.TimeToDB(s.now())),
			RevokedBy: new(request.FromContext(ctx).Principal.ID),
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action: audit.JoinTokenRevoked, ProjectID: projectID, TargetType: JoinTokenTargetType, TargetID: id,
		})
	})
	if err != nil {
		return fmt.Errorf("workers: revoke the join token %s: %w", id, err)
	}
	return nil
}

// refusal is a registration that's refused, which the audit log records,
// with its code.
type refusal struct {
	err *apperr.Error
}

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }

// Register registers a worker for a server of the project of the
// request's join token, and returns it with its credential, an mlw_
// token, which is stored only as its hash, and which the caller shows once
// and wipes. In one transaction:
//
//  1. The server must be the token's project's (CodeUnknownServer).
//  2. One of the host keys must be the server's pinned key
//     (CodeHostKeyMismatch): that catches a wrong server ID, and proves
//     nothing, since public keys are public; the join token is the proof.
//  3. The engine ID, if any, must have no active worker in another project
//     (CodeHostInOtherProject).
//  4. The token's use is counted, unless it no longer works
//     (ErrJoinTokenInvalid), so that concurrent registrations never
//     exceed its max_uses.
//  5. The server's active worker, if any, is revoked as replaced.
//  6. The worker is stored, and worker.registered recorded, by the new
//     worker, with the token, the server and the worker it replaced.
//
// A refusal in steps 1 to 3 records worker.rejected, with its code.
func (s *Service) Register(ctx context.Context, reg Registration) (Worker, secret.Value, error) {
	pr := request.FromContext(ctx).Principal
	if pr.Kind != request.JoinToken {
		return Worker{}, secret.Value{}, fmt.Errorf("workers: a registration by a %s, not a join token", pr.Kind)
	}
	if reg.InCluster {
		return s.registerInCluster(ctx, pr, reg)
	}
	keys, err := checkRegistration(reg)
	if err != nil {
		return Worker{}, secret.Value{}, err
	}

	projectID, now := pr.ProjectID, s.now()
	id := ids.New()
	cred, hash := token.New(token.Worker)
	var w Worker
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		server, err := q.GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: reg.ServerID})
		if errors.Is(err, sql.ErrNoRows) {
			return &refusal{errUnknownServer}
		}
		if err != nil {
			return err
		}
		if !hasHostKey(keys, server.HostKeyFingerprint) {
			return &refusal{errHostKeyMismatch}
		}
		if reg.EngineID != "" {
			others, err := q.EngineProjects(ctx, queries.EngineProjectsParams{EngineID: &reg.EngineID, ProjectID: projectID})
			if err != nil {
				return err
			}
			if len(others) > 0 {
				return &refusal{errHostInOtherProject}
			}
		}
		used, err := q.UseJoinToken(ctx, queries.UseJoinTokenParams{
			ProjectID: projectID, ID: pr.ID, Now: new(store.TimeToDB(now)),
		})
		if err != nil {
			return err
		}
		if len(used) == 0 {
			return ErrJoinTokenInvalid
		}
		actor := audit.Actor{Type: audit.ActorWorker, ID: id}
		replaced, err := q.ActiveWorkersOfServer(ctx, queries.ActiveWorkersOfServerParams{
			ProjectID: projectID, ServerID: &reg.ServerID,
		})
		if err != nil {
			return err
		}
		var replacedID any
		for _, old := range replaced {
			if err := s.revoke(ctx, q, projectID, old, ReasonReplaced, "", actor); err != nil {
				return err
			}
			replacedID = old
		}
		params := queries.CreateWorkerParams{
			ID:             id,
			ProjectID:      projectID,
			CredentialHash: hash,
			ServerID:       &reg.ServerID,
			JoinTokenID:    &pr.ID,
			Hostname:       reg.Hostname,
			OS:             reg.OS,
			Arch:           reg.Arch,
			WorkerVersion:  reg.WorkerVersion,
			RegisteredAt:   store.TimeToDB(now),
		}
		if reg.EngineID != "" {
			params.EngineID = &reg.EngineID
		}
		row, err := q.CreateWorker(ctx, params)
		if err != nil {
			return err
		}
		w = workerOf(row, server.Name)
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.WorkerRegistered,
			Actor:      actor,
			ProjectID:  projectID,
			TargetType: WorkerTargetType,
			TargetID:   id,
			Details: audit.Details{
				"join_token_id":      pr.ID,
				"server_id":          reg.ServerID,
				"replaced_worker_id": replacedID,
			},
		})
	})
	if r, ok := errors.AsType[*refusal](err); ok {
		cred.Wipe()
		recErr := s.audit.RecordNow(ctx, audit.Event{
			Action:     audit.WorkerRejected,
			Outcome:    audit.Failed,
			ProjectID:  projectID,
			TargetType: JoinTokenTargetType,
			TargetID:   pr.ID,
			Details:    audit.Details{"reason": r.err.Code, "server_id": reg.ServerID},
		})
		if recErr != nil {
			s.log.Error("can't record a refused registration", "error", recErr.Error())
		}
		return Worker{}, secret.Value{}, r.err
	}
	if err != nil {
		cred.Wipe()
		return Worker{}, secret.Value{}, fmt.Errorf("workers: register a worker: %w", err)
	}
	return w, cred, nil
}

// registerInCluster registers a worker inside the join token's project's
// connected Kubernetes cluster (K8S-11), as Register does a host's, for no
// server: the project's cluster must be connected (CodeClusterNotConnected);
// a pod of another project's cluster, by its machine ID, is refused
// (CodeHostInOtherProject), and the project's own active worker of that
// pod, which lost its state, is revoked as replaced.
func (s *Service) registerInCluster(ctx context.Context, pr request.Principal, reg Registration) (Worker, secret.Value, error) {
	if err := checkInClusterRegistration(reg); err != nil {
		return Worker{}, secret.Value{}, err
	}
	projectID, now := pr.ProjectID, s.now()
	id := ids.New()
	cred, hash := token.New(token.Worker)
	var w Worker
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		p, err := q.GetProject(ctx, projectID)
		if err != nil {
			return err
		}
		if p.ClusterType != "kubernetes" || p.ClusterSource != "connected" {
			return &refusal{errClusterNotConnected}
		}
		active, err := q.ActiveWorkersOfMachine(ctx, &reg.MachineID)
		if err != nil {
			return err
		}
		for _, a := range active {
			if a.ProjectID != projectID {
				return &refusal{errClusterInOtherProject}
			}
		}
		used, err := q.UseJoinToken(ctx, queries.UseJoinTokenParams{
			ProjectID: projectID, ID: pr.ID, Now: new(store.TimeToDB(now)),
		})
		if err != nil {
			return err
		}
		if len(used) == 0 {
			return ErrJoinTokenInvalid
		}
		actor := audit.Actor{Type: audit.ActorWorker, ID: id}
		var replacedID any
		for _, old := range active {
			if err := s.revoke(ctx, q, projectID, old.ID, ReasonReplaced, "", actor); err != nil {
				return err
			}
			replacedID = old.ID
		}
		row, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID:             id,
			ProjectID:      projectID,
			CredentialHash: hash,
			JoinTokenID:    &pr.ID,
			Hostname:       reg.Hostname,
			OS:             reg.OS,
			Arch:           reg.Arch,
			WorkerVersion:  reg.WorkerVersion,
			RegisteredAt:   store.TimeToDB(now),
			MachineID:      &reg.MachineID,
			InCluster:      1,
		})
		if err != nil {
			return err
		}
		w = workerOf(row, "")
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.WorkerRegistered,
			Actor:      actor,
			ProjectID:  projectID,
			TargetType: WorkerTargetType,
			TargetID:   id,
			Details: audit.Details{
				"join_token_id":      pr.ID,
				"server_id":          nil,
				"in_cluster":         true,
				"replaced_worker_id": replacedID,
			},
		})
	})
	if r, ok := errors.AsType[*refusal](err); ok {
		cred.Wipe()
		recErr := s.audit.RecordNow(ctx, audit.Event{
			Action:     audit.WorkerRejected,
			Outcome:    audit.Failed,
			ProjectID:  projectID,
			TargetType: JoinTokenTargetType,
			TargetID:   pr.ID,
			Details:    audit.Details{"reason": r.err.Code, "in_cluster": true},
		})
		if recErr != nil {
			s.log.Error("can't record a refused registration", "error", recErr.Error())
		}
		return Worker{}, secret.Value{}, r.err
	}
	if err != nil {
		cred.Wipe()
		return Worker{}, secret.Value{}, fmt.Errorf("workers: register a worker in a cluster: %w", err)
	}
	return w, cred, nil
}

// checkInClusterRegistration checks the fields of an in-cluster
// registration, all at once: no server, host keys or engine, and a
// machine ID.
func checkInClusterRegistration(reg Registration) error {
	var errs []error
	check := func(ok bool, location, problem string) {
		if !ok {
			errs = append(errs, invalid(location, problem))
		}
	}
	check(reg.ServerID == "", "body.server_id", "is given with in_cluster: a worker inside a cluster has no server")
	check(len(reg.HostKeys) == 0, "body.host_keys", "are given with in_cluster: a worker inside a cluster has no host")
	check(reg.EngineID == "", "body.engine_id", "is given with in_cluster: a worker inside a cluster has no Docker engine")
	check(machineID.MatchString(reg.MachineID), "body.machine_id", "isn't a SHA-256 in lower-case hex")
	check(hostname.MatchString(reg.Hostname), "body.hostname", "isn't a host name")
	check(word.MatchString(reg.OS), "body.os", "isn't an OS's name, such as linux")
	check(word.MatchString(reg.Arch), "body.arch", "isn't an architecture's name, such as amd64")
	check(version.MatchString(reg.WorkerVersion), "body.worker_version", "isn't a version")
	return apperr.JoinValidation(errs...)
}

// Field forms of a registration.
var (
	// hostname is a host name, as a host may have it: letters, digits,
	// dots, hyphens and underscores.
	hostname = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)
	// word is an OS's or an architecture's name, as Go has it.
	word = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	// version is a worker's version.
	version = regexp.MustCompile(`^[A-Za-z0-9.+_-]{1,64}$`)
	// engineID is a Docker engine's ID.
	engineID = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,128}$`)
)

// checkRegistration checks the fields of a registration, all at once, and
// returns its host keys, parsed.
func checkRegistration(reg Registration) ([]ssh.PublicKey, error) {
	var errs []error
	check := func(ok bool, location, problem string) {
		if !ok {
			errs = append(errs, invalid(location, problem))
		}
	}
	check(ids.Valid(reg.ServerID), "body.server_id", "isn't an ID")
	check(hostname.MatchString(reg.Hostname), "body.hostname", "isn't a host name")
	check(word.MatchString(reg.OS), "body.os", "isn't an OS's name, such as linux")
	check(word.MatchString(reg.Arch), "body.arch", "isn't an architecture's name, such as amd64")
	check(version.MatchString(reg.WorkerVersion), "body.worker_version", "isn't a version")
	check(reg.EngineID == "" || engineID.MatchString(reg.EngineID), "body.engine_id", "isn't a Docker engine's ID")
	check(len(reg.HostKeys) >= 1 && len(reg.HostKeys) <= MaxHostKeys, "body.host_keys",
		"must hold 1 to "+strconv.Itoa(MaxHostKeys)+" keys")
	var keys []ssh.PublicKey
	for i, line := range reg.HostKeys {
		if len(line) > maxHostKeyLen || !utf8.ValidString(line) {
			check(false, fmt.Sprintf("body.host_keys[%d]", i), "isn't a public key line")
			continue
		}
		k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		check(err == nil, fmt.Sprintf("body.host_keys[%d]", i), "isn't a public key line, such as an ssh_host_*_key.pub holds")
		if err == nil {
			keys = append(keys, k)
		}
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return nil, err
	}
	return keys, nil
}

// hasHostKey reports whether one of the keys has the fingerprint.
func hasHostKey(keys []ssh.PublicKey, fingerprint string) bool {
	for _, k := range keys {
		if ssh.FingerprintSHA256(k) == fingerprint {
			return true
		}
	}
	return false
}

// invalid returns the validation error about the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// Whoami returns who the request's worker is.
func (s *Service) Whoami(ctx context.Context) (Identity, error) {
	pr := request.FromContext(ctx).Principal
	if pr.Kind != request.Worker {
		return Identity{}, fmt.Errorf("workers: whoami of a %s, not a worker", pr.Kind)
	}
	row, err := s.db.Read().GetWorker(ctx, queries.GetWorkerParams{ProjectID: pr.ProjectID, ID: pr.ID})
	if err != nil {
		return Identity{}, workerErrors.Translate(err)
	}
	return Identity{WorkerID: row.ID, ProjectID: row.ProjectID, ServerID: deref(row.ServerID), ServerName: deref(row.ServerName)}, nil
}

// List returns up to limit of the workers of the project with the ID that
// f selects, revoked ones included, in the order of their IDs, from the one
// after the ID after, or from the first when it's "". The caller needs
// workers.read in the project.
func (s *Service) List(ctx context.Context, projectID string, f Filter, after string, limit int) ([]Worker, error) {
	if err := s.rbac.CheckProject(ctx, rbac.WorkersRead, projectID); err != nil {
		return nil, err
	}
	params := queries.ListWorkersParams{ProjectID: projectID, AfterID: after, RowLimit: int64(limit)}
	if f.Status != "" {
		params.Status = string(f.Status)
	}
	if f.ServerID != "" {
		params.ServerID = f.ServerID
	}
	rows, err := s.db.Read().ListWorkers(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("workers: list the workers of the project %s: %w", projectID, err)
	}
	list := make([]Worker, len(rows))
	for i, row := range rows {
		list[i] = workerOf(queries.Worker{
			ID: row.ID, ProjectID: row.ProjectID, CredentialHash: row.CredentialHash, Status: row.Status,
			ServerID: row.ServerID, JoinTokenID: row.JoinTokenID, Hostname: row.Hostname, OS: row.OS,
			Arch: row.Arch, WorkerVersion: row.WorkerVersion, EngineID: row.EngineID, MachineID: row.MachineID, InCluster: row.InCluster,
			RegisteredAt: row.RegisteredAt, LastConnectedAt: row.LastConnectedAt, RevokedAt: row.RevokedAt,
			RevokedBy: row.RevokedBy, RevokedReason: row.RevokedReason,
		}, deref(row.ServerName))
	}
	return list, nil
}

// Get returns the worker with the ID of the project with the ID. The caller
// needs workers.read in the project.
func (s *Service) Get(ctx context.Context, projectID, id string) (Worker, error) {
	if err := s.rbac.CheckProject(ctx, rbac.WorkersRead, projectID); err != nil {
		return Worker{}, err
	}
	row, err := s.db.Read().GetWorker(ctx, queries.GetWorkerParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Worker{}, workerErrors.Translate(err)
	}
	return workerOfRow(row), nil
}

// Revoke revokes the worker with the ID of the project with the ID, as
// manual. The caller needs workers.manage in the project. Revoking a
// revoked worker does nothing.
func (s *Service) Revoke(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.WorkersManage, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.GetWorker(ctx, queries.GetWorkerParams{ProjectID: projectID, ID: id}); err != nil {
			return workerErrors.Translate(err)
		}
		return s.revoke(ctx, q, projectID, id, ReasonManual, request.FromContext(ctx).Principal.ID, audit.Actor{})
	})
	if err != nil {
		return fmt.Errorf("workers: revoke the worker %s: %w", id, err)
	}
	return nil
}

// revoke revokes the project's worker with the ID, through q, unless it's
// revoked already: it stores when, by whom, the user with the ID by, or ""
// for none, and why, records worker.revoked, by actor, the request's for
// the zero Actor, and runs the revocation hooks once the transaction
// commits.
func (s *Service) revoke(ctx context.Context, q *queries.Queries, projectID, id string, reason Reason, by string, actor audit.Actor) error {
	params := queries.RevokeWorkerParams{
		ProjectID: projectID, ID: id,
		RevokedAt:     new(store.TimeToDB(s.now())),
		RevokedReason: new(string(reason)),
	}
	if by != "" {
		params.RevokedBy = &by
	}
	_, err := q.RevokeWorker(ctx, params)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.audit.Record(ctx, q, audit.Event{
		Action:     audit.WorkerRevoked,
		Actor:      actor,
		ProjectID:  projectID,
		TargetType: WorkerTargetType,
		TargetID:   id,
		Details:    audit.Details{"reason": reason},
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	hooks := append([]func(string, string){}, s.hooks...)
	s.mu.Unlock()
	return store.AfterCommit(ctx, func() {
		for _, h := range hooks {
			h(projectID, id)
		}
	})
}

// serverDeleted revokes the active worker of the server with the ID, as
// server_deleted, in the server's deletion's transaction: the hook that
// New adds to the servers.
func (s *Service) serverDeleted(ctx context.Context, q *queries.Queries, projectID, serverID string) error {
	active, err := q.ActiveWorkersOfServer(ctx, queries.ActiveWorkersOfServerParams{ProjectID: projectID, ServerID: &serverID})
	if err != nil {
		return err
	}
	for _, id := range active {
		if err := s.revoke(ctx, q, projectID, id, ReasonServerDeleted, request.FromContext(ctx).Principal.ID, audit.Actor{}); err != nil {
			return err
		}
	}
	return nil
}

// workerOf returns the worker that the row stores, whose server is called
// serverName.
func workerOf(row queries.Worker, serverName string) Worker {
	w := Worker{
		ID:            row.ID,
		ProjectID:     row.ProjectID,
		ServerID:      deref(row.ServerID),
		ServerName:    serverName,
		JoinTokenID:   deref(row.JoinTokenID),
		Status:        Status(row.Status),
		Hostname:      row.Hostname,
		OS:            row.OS,
		Arch:          row.Arch,
		WorkerVersion: row.WorkerVersion,
		EngineID:      deref(row.EngineID),
		MachineID:     deref(row.MachineID),
		InCluster:     row.InCluster == 1,
		RegisteredAt:  store.TimeFromDB(row.RegisteredAt),
		RevokedBy:     deref(row.RevokedBy),
		RevokedReason: Reason(deref(row.RevokedReason)),
	}
	if row.LastConnectedAt != nil {
		w.LastConnectedAt = store.TimeFromDB(*row.LastConnectedAt)
	}
	if row.RevokedAt != nil {
		w.RevokedAt = store.TimeFromDB(*row.RevokedAt)
	}
	return w
}

const (
	// cleanEvery is how often the cleanup job runs.
	cleanEvery = 24 * time.Hour
	// cleanBatch is how many tokens a transaction of the cleanup deletes.
	cleanBatch = 1000
)

// DeleteExpiredJoinTokens deletes the join tokens that expired before the
// time before, in batches, and returns how many it deleted. The workers
// that they registered keep them as history: the link is cleared.
func (s *Service) DeleteExpiredJoinTokens(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteJoinTokensExpiredBefore(ctx, queries.DeleteJoinTokensExpiredBeforeParams{
				Before: store.TimeToDB(before), RowLimit: cleanBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("workers: delete the join tokens that expired before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < cleanBatch {
			return total, nil
		}
	}
}

// CleanupJob returns the lifecycle component that deletes the join tokens
// that expired more than 30 days ago: in the background at startup, and
// then every day.
func (s *Service) CleanupJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.log, "join token cleanup", cleanEvery, func(ctx context.Context) error {
		n, err := s.DeleteExpiredJoinTokens(ctx, s.now().Add(-tokenKeep))
		if n > 0 {
			s.log.Info("deleted the join tokens that expired 30 days ago", "count", n)
		}
		return err
	})
}
