// Package cijobs is a bare-metal project's CI jobs (P46, DESIGN §6.4): the
// workflow runs of GitHub and Forgejo, with their jobs, as the forges'
// signed webhooks tell of them, live and as a history of 30 days.
//
// A connection is the webhook of one forge in a project: a URL, which holds
// the connection's ID, and a secret, with which the forge signs. The master
// calls no forge, holds no token of one, and reads no log: what a forge
// doesn't send stays unknown. An adapter for each forge (forges.go) turns a
// delivery into an update, and everything after it is the same for all.
//
// Deliveries come twice, late, or in another order. A run is one row, by
// the forge's ID, and a job one row for each attempt. A job only moves
// forward, so that a late delivery never brings a finished one back, and a
// rerun is an attempt of its own, which supersedes the one before. A run's
// state is counted from its current jobs, unless the forge tells of the run
// itself. One that hasn't ended, and of which nothing has come for a day,
// is unknown, until something does.
package cijobs

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// TargetType is the target type of the audit events about connections.
const TargetType = "ci_connection"

const (
	// Retention is how long a run is kept after the last delivery about
	// it.
	Retention = 30 * 24 * time.Hour
	// LostAfter is how long nothing may come about a run that hasn't
	// ended, before it's unknown.
	LostAfter = 24 * time.Hour
	// MaxNameLength bounds a connection's name, in characters, and
	// maxURLLength its forge's address, in bytes.
	MaxNameLength = 100
	maxURLLength  = 2048

	pruneEvery = time.Hour
	sweepEvery = 10 * time.Minute
	// batch is how many runs a sweep changes in one transaction, so that a
	// large one doesn't keep the deliveries waiting.
	batch = 500
)

// DeliveryLimit bounds the signed deliveries of each connection: an
// organization's matrix of 256 jobs sends about 800 in a burst.
var DeliveryLimit = ratelimit.Limit{Count: 3000, Per: time.Minute}

// The statuses of a run, and of a job.
const (
	// Blocked is a job that waits for others, or for an approval.
	Blocked = "blocked"
	// Waiting waits for a runner.
	Waiting = "waiting"
	Running = "running"
	// Completed has ended, with a result.
	Completed = "completed"
	// Unknown hasn't ended as far as the master knows, and won't tell.
	Unknown = "unknown"
)

// The results of a completed run or job.
const (
	Success   = "success"
	Failure   = "failure"
	Cancelled = "cancelled"
	Skipped   = "skipped"
	TimedOut  = "timed_out"
	// Other is a result that's none of these, such as GitHub's neutral.
	Other = "other"
)

// The errors about the CI jobs, besides rbac's and the validation errors.
var (
	ErrConnectionNotFound = apperr.New(apperr.NotFound, "ci_connection_not_found",
		"the project has no CI connection with the ID")
	ErrConnectionNameTaken = apperr.New(apperr.Conflict, "ci_connection_name_taken",
		"the project has a CI connection with this name").
		WithDetails(apperr.Detail{Location: "body.name", Message: "is another connection's"})
	ErrRunNotFound = apperr.New(apperr.NotFound, "ci_run_not_found",
		"the project has no CI run with the ID: it was deleted 30 days after its last change, or with its connection")
)

var (
	connectionErrors = store.ErrorMap{
		NotFound: ErrConnectionNotFound,
		Unique:   map[string]*apperr.Error{"ci_connections.project_id, ci_connections.name": ErrConnectionNameTaken},
	}
	runErrors = store.ErrorMap{NotFound: ErrRunNotFound}
)

// Connection is the webhook of a forge in a project.
type Connection struct {
	ID, ProjectID, Name string
	// Forge is forge.GitHub or forge.Forgejo, and ForgeURL its address.
	Forge, ForgeURL string
	SecretSetAt     time.Time
	// LastDeliveryAt is when the last delivery with a valid signature
	// came, zero before the first, and LastEvent its event. LastJobAt is
	// the last one that told of a job or a run.
	LastDeliveryAt, LastJobAt time.Time
	LastEvent                 string
	// LastProblemAt is when a delivery was last refused, or couldn't be
	// used, zero when none was since the secret was made, and LastProblem
	// why: one of the problems of receive.go.
	LastProblemAt        time.Time
	LastProblem          string
	CreatedAt, UpdatedAt time.Time
}

// NewConnection is a connection to create.
type NewConnection struct {
	// Name is the connection's in the project, or "" for the forge's.
	Name string
	// Forge is forge.GitHub or forge.Forgejo.
	Forge string
	// ForgeURL is the forge's address, which its links must have, or ""
	// for GitHub's own.
	ForgeURL string
}

// Update changes a connection: each field that isn't nil.
type Update struct {
	Name, ForgeURL *string
}

// Run is a workflow run, with what its latest attempt came to.
type Run struct {
	ID, ProjectID                       string
	ConnectionID, ConnectionName, Forge string
	Repository, Workflow, Branch, Event string
	URL                                 string
	Attempt                             int
	Status                              string
	Result                              string
	JobsTotal, JobsDone                 int
	StartedAt, EndedAt                  time.Time
	TimesApproximate                    bool
	CreatedAt, UpdatedAt                time.Time
}

// Job is an attempt of a run's job.
type Job struct {
	ID, Name string
	Attempt  int
	// Superseded is an attempt that a later one of the same job replaced.
	Superseded bool
	Labels     []string
	// Runner is the runner's name, or "" where the forge doesn't say.
	Runner           string
	URL              string
	Status           string
	Result           string
	QueuedAt         time.Time
	StartedAt        time.Time
	EndedAt          time.Time
	TimesApproximate bool
	Steps            []Step
}

// Step is a step of a job.
type Step struct {
	Number    int       `json:"number"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Result    string    `json:"result,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
}

// Filter selects runs: the zero Filter selects every one.
type Filter struct {
	Status, Result, Forge, ConnectionID string
	// Repository is part of the repository's full name, in any case.
	Repository string
	// Since and Until bound when the run was first heard of.
	Since, Until time.Time
}

// Publisher publishes the changes of runs, as cijobsapi.Publisher does.
type Publisher interface {
	Updated(ctx context.Context, r Run) error
}

// Keyring seals and opens the webhooks' secrets with the projects' DEKs, as
// encryption.Keyring does.
type Keyring interface {
	Seal(ctx context.Context, f encryption.Field, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, f encryption.Field, ciphertext []byte) (secret.Value, error)
}

// Deps are what the CI jobs use.
type Deps struct {
	DB        *store.DB
	RBAC      *rbac.Service
	Keyring   Keyring
	Audit     *audit.Recorder
	Publisher Publisher
	// PublicURL is the master's address, of the webhooks' URLs.
	PublicURL *url.URL
	Log       *slog.Logger
}

// Service is the projects' CI jobs. It's safe for concurrent use.
type Service struct {
	Deps
	now        func() time.Time
	deliveries *ratelimit.Limiter
}

// New returns the CI jobs' service.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now, deliveries: ratelimit.New(DeliveryLimit)}
}

func field(projectID, id string) encryption.Field {
	return encryption.Field{Table: "ci_connections", Column: "webhook_secret", RowID: id, ProjectID: projectID}
}

// WebhookURL returns the URL of the connection's webhook.
func (s *Service) WebhookURL(id string) string {
	const path = "/api/v1/ci-jobs/hooks/"
	if s.PublicURL == nil {
		return path + id
	}
	return strings.TrimSuffix(s.PublicURL.String(), "/") + path + id
}

func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

func checkName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > MaxNameLength || strings.TrimSpace(name) != name ||
		strings.ContainsFunc(name, unprintable) {
		return invalid("body.name", fmt.Sprintf("isn't 1 to %d characters, without control characters, or whitespace first or last",
			MaxNameLength))
	}
	return nil
}

// checkForgeURL returns the forge's address as it's stored: a scheme and a
// host, and a path without a slash at its end.
func checkForgeURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	switch {
	case raw == "":
		return "", invalid("body.forge_url", "is missing: the address at which people open the forge")
	case len(raw) > maxURLLength, err != nil, u.Scheme != "http" && u.Scheme != "https", u.Host == "", u.Opaque != "":
		return "", invalid("body.forge_url", "isn't an http:// or https:// address, such as https://forge.example.com")
	case u.User != nil, u.RawQuery != "", u.Fragment != "":
		return "", invalid("body.forge_url", "has a user, a query or a fragment: give the forge's address alone")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// Connect creates a connection in the project, and returns it with its
// webhook's secret, which nothing returns again. The caller needs
// git_bindings.manage in the project. Its name is unique in the project
// (ErrConnectionNameTaken).
func (s *Service) Connect(ctx context.Context, projectID string, nc NewConnection) (Connection, string, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.GitBindingsManage, projectID); err != nil {
		return Connection{}, "", err
	}
	a, ok := adapters[nc.Forge]
	if !ok {
		return Connection{}, "", invalid("body.forge", "isn't github or forgejo")
	}
	if nc.ForgeURL == "" {
		nc.ForgeURL = a.defaultURL()
	}
	if nc.Name == "" {
		nc.Name = a.label()
	}
	forgeURL, urlErr := checkForgeURL(nc.ForgeURL)
	if err := apperr.JoinValidation(checkName(nc.Name), urlErr); err != nil {
		return Connection{}, "", err
	}
	id, webhookSecret := ids.New(), forge.NewSecret()
	sealed, err := s.Keyring.Seal(ctx, field(projectID, id), []byte(webhookSecret))
	if err != nil {
		return Connection{}, "", fmt.Errorf("cijobs: seal a webhook's secret: %w", err)
	}
	var row queries.CIConnection
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := q.CreateCIConnection(ctx, queries.CreateCIConnectionParams{
			ID: id, ProjectID: projectID, Name: nc.Name, Forge: nc.Forge, ForgeUrl: forgeURL, WebhookSecret: sealed,
			Now: store.TimeToDB(s.now()), ByUser: request.FromContext(ctx).Principal.ID,
		}); err != nil {
			return connectionErrors.Translate(err)
		}
		var err error
		if row, err = q.GetCIConnection(ctx, queries.GetCIConnectionParams{ProjectID: projectID, ID: id}); err != nil {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.CIConnectionCreated, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": nc.Name, "forge": nc.Forge, "forge_url": forgeURL},
		})
	})
	if err != nil {
		return Connection{}, "", fmt.Errorf("cijobs: create a connection: %w", err)
	}
	return connectionOf(row), webhookSecret, nil
}

// Connections returns up to limit of the project's connections, in the
// order that they were made, after the one with the ID after. The caller
// needs project.read.
func (s *Service) Connections(ctx context.Context, projectID, after string, limit int) ([]Connection, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListCIConnections(ctx, queries.ListCIConnectionsParams{
		ProjectID: projectID, AfterID: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("cijobs: list the connections of %s: %w", projectID, err)
	}
	out := make([]Connection, len(rows))
	for i, r := range rows {
		out[i] = connectionOf(r)
	}
	return out, nil
}

// Connection returns the project's connection with the ID, for a caller
// with project.read.
func (s *Service) Connection(ctx context.Context, projectID, id string) (Connection, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return Connection{}, err
	}
	row, err := s.DB.Read().GetCIConnection(ctx, queries.GetCIConnectionParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Connection{}, connectionErrors.Translate(err)
	}
	return connectionOf(row), nil
}

// UpdateConnection changes the name, or the forge's address, of the
// project's connection, under git_bindings.manage. A new address counts for
// the links of the deliveries that come from now on.
func (s *Service) UpdateConnection(ctx context.Context, projectID, id string, u Update) (Connection, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.GitBindingsManage, projectID); err != nil {
		return Connection{}, err
	}
	var nameErr, urlErr error
	details := audit.Details{}
	if u.Name != nil {
		nameErr = checkName(*u.Name)
		details["name"] = *u.Name
	}
	if u.ForgeURL != nil {
		var normal string
		normal, urlErr = checkForgeURL(*u.ForgeURL)
		u.ForgeURL = &normal
		details["forge_url"] = normal
	}
	if err := apperr.JoinValidation(nameErr, urlErr); err != nil {
		return Connection{}, err
	}
	var row queries.CIConnection
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.UpdateCIConnection(ctx, queries.UpdateCIConnectionParams{
			ProjectID: projectID, ID: id, Name: u.Name, ForgeUrl: u.ForgeURL,
			Now: store.TimeToDB(s.now()), ByUser: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return connectionErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.CIConnectionUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Connection{}, fmt.Errorf("cijobs: update a connection: %w", err)
	}
	return connectionOf(row), nil
}

// ReplaceSecret gives the project's connection a new secret, which it
// returns once, under git_bindings.manage. What the forge signs with the
// old one is refused from now on.
func (s *Service) ReplaceSecret(ctx context.Context, projectID, id string) (Connection, string, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.GitBindingsManage, projectID); err != nil {
		return Connection{}, "", err
	}
	webhookSecret := forge.NewSecret()
	sealed, err := s.Keyring.Seal(ctx, field(projectID, id), []byte(webhookSecret))
	if err != nil {
		return Connection{}, "", fmt.Errorf("cijobs: seal a webhook's secret: %w", err)
	}
	var row queries.CIConnection
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.SetCIConnectionSecret(ctx, queries.SetCIConnectionSecretParams{
			ProjectID: projectID, ID: id, WebhookSecret: sealed,
			Now: store.TimeToDB(s.now()), ByUser: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return connectionErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.CIConnectionSecretReplaced, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return Connection{}, "", fmt.Errorf("cijobs: replace a connection's secret: %w", err)
	}
	return connectionOf(row), webhookSecret, nil
}

// Disconnect deletes the project's connection, with the runs that came
// through it, under git_bindings.manage. Its URL then refuses what still
// comes.
func (s *Service) Disconnect(ctx context.Context, projectID, id string) error {
	if err := s.RBAC.CheckProject(ctx, rbac.GitBindingsManage, projectID); err != nil {
		return err
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetCIConnection(ctx, queries.GetCIConnectionParams{ProjectID: projectID, ID: id})
		if err != nil {
			return connectionErrors.Translate(err)
		}
		if _, err := q.DeleteCIConnection(ctx, queries.DeleteCIConnectionParams{ProjectID: projectID, ID: id}); err != nil {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.CIConnectionDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name, "forge": row.Forge, "forge_url": row.ForgeUrl},
		})
	})
	if err != nil {
		return fmt.Errorf("cijobs: delete a connection: %w", err)
	}
	return nil
}

// Runs returns up to limit of the project's runs that f selects, newest
// first, before the one with the ID before, or from the newest for "". The
// caller needs project.read.
func (s *Service) Runs(ctx context.Context, projectID string, f Filter, before string, limit int) ([]Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return nil, err
	}
	if before == "" {
		before = "~"
	}
	orNull := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	p := queries.ListCIRunsParams{
		ProjectID: projectID, BeforeID: before, Status: orNull(f.Status), Result: orNull(f.Result), Forge: orNull(f.Forge),
		ConnectionID: orNull(f.ConnectionID), Repository: orNull(f.Repository), RowLimit: int64(limit),
	}
	if !f.Since.IsZero() {
		p.Since = store.TimeToDB(f.Since)
	}
	if !f.Until.IsZero() {
		p.Until = store.TimeToDB(f.Until)
	}
	rows, err := s.DB.Read().ListCIRuns(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("cijobs: list the runs of %s: %w", projectID, err)
	}
	out := make([]Run, len(rows))
	for i, r := range rows {
		out[i] = runOf(r.CIRun, r.ConnectionName, r.Forge)
	}
	return out, nil
}

// Run returns the project's run with the ID, for a caller with
// project.read.
func (s *Service) Run(ctx context.Context, projectID, id string) (Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.ProjectRead, projectID); err != nil {
		return Run{}, err
	}
	r, err := s.DB.Read().GetCIRun(ctx, queries.GetCIRunParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Run{}, runErrors.Translate(err)
	}
	return runOf(r.CIRun, r.ConnectionName, r.Forge), nil
}

// JobKey is where a page of a run's jobs starts: after the job with the ID,
// which is a superseded attempt or not. The zero JobKey is the first page's.
type JobKey struct {
	Superseded bool
	ID         string
}

// Jobs returns up to limit of the jobs of the project's run with the ID, in
// the order that they came, the current ones before the attempts that later
// ones replaced, after the key. The caller needs project.read.
func (s *Service) Jobs(ctx context.Context, projectID, runID string, after JobKey, limit int) ([]Job, error) {
	run, err := s.Run(ctx, projectID, runID)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListCIJobs(ctx, queries.ListCIJobsParams{
		ProjectID: projectID, RunID: runID, AfterSuperseded: toDB(after.Superseded), AfterID: after.ID, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("cijobs: list the jobs of the run %s: %w", runID, err)
	}
	out := make([]Job, len(rows))
	for i, r := range rows {
		if out[i], err = jobOf(r, run.Status); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RetentionJob returns the lifecycle component that deletes the runs that
// are past Retention, at startup and then every hour.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "CI job retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx)
		if n > 0 {
			s.Log.Info("deleted the CI runs past their retention", "count", n, "retention", Retention.String())
		}
		return err
	})
}

// Prune deletes the runs of which nothing came for Retention, with their
// jobs, and returns how many.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	before, total := store.TimeToDB(s.now().Add(-Retention)), int64(0)
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteOldCIRuns(ctx, queries.DeleteOldCIRunsParams{Before: before, RowLimit: batch})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("cijobs: delete the old runs: %w", err)
		}
		if n < batch {
			return total, nil
		}
	}
}

// LostJob returns the lifecycle component that marks the runs that haven't
// ended, and of which nothing came for LostAfter, as unknown, at startup and
// then every 10 minutes.
func (s *Service) LostJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "lost CI jobs", sweepEvery, func(ctx context.Context) error {
		_, err := s.Sweep(ctx)
		return err
	})
}

// Sweep marks the runs that haven't ended, and of which nothing came for
// LostAfter, as unknown, publishes them, and returns how many.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	before, total := store.TimeToDB(s.now().Add(-LostAfter)), 0
	for {
		n := 0
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			lost, err := q.LoseCIRuns(ctx, queries.LoseCIRunsParams{Before: before, RowLimit: batch})
			if err != nil {
				return err
			}
			n = len(lost)
			for _, l := range lost {
				if err := s.publish(ctx, q, l.ProjectID, l.ID); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return total, fmt.Errorf("cijobs: mark the lost runs: %w", err)
		}
		total += n
		if n < batch {
			return total, nil
		}
	}
}

// publish publishes the run as it is in the transaction of q.
func (s *Service) publish(ctx context.Context, q *queries.Queries, projectID, id string) error {
	r, err := q.GetCIRun(ctx, queries.GetCIRunParams{ProjectID: projectID, ID: id})
	if err != nil {
		return err
	}
	return s.Publisher.Updated(ctx, runOf(r.CIRun, r.ConnectionName, r.Forge))
}

// unprintable reports whether text from outside mustn't hold r: a control
// character, or one that changes the direction of the text around it.
func unprintable(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == utf8.RuneError ||
		r == '\u2028' || r == '\u2029'
}
