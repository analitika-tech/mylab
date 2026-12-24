// Package serverexecs is the commands on a project's servers (RUN-07,
// DESIGN §6.10): a member with servers.exec runs a shell command on one,
// several or all of the project's servers, over SSH, as the master reaches
// them for playbook runs, with each server's SSH user, key and pinned host
// key, but with no playbook, no runner and no run slot, so that a run that
// hangs doesn't hold a command up.
//
// The command goes to the server's shell on stdin, never as an argument,
// and runs as root by default: through sudo -n when the SSH user isn't
// root. The variables that it references as ${NAME} are exported, in
// single quotes, at the top of the script, so that a value is always data.
// Each server's output is streamed back, line by line, masked with the
// project's mask set (DESIGN §6.6), and kept nowhere. The command is
// recorded, as written, with each server's result, and audited when it
// starts and when it ends.
//
// A command lasts as long as its stream: when the client goes away, the
// master closes the sessions, and each server that still ran is cancelled.
// The project's server_exec setting refuses commands, or those as root,
// for everyone.
package serverexecs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/variables"
)

// The limits of the commands.
const (
	// TargetType is the audit events' target type.
	TargetType = "server_exec"
	// MaxCommandBytes is the length of the longest command.
	MaxCommandBytes = 16 << 10
	// MaxServers is the most servers that a command names.
	MaxServers = 1000
	// Parallel is how many servers a command runs on at once: the others
	// wait for one of them to end.
	Parallel = 10
	// ConnectLimit bounds the connection to a server and the sign-in: a
	// server that doesn't answer within it is unreachable. It bounds the
	// check of sudo too.
	ConnectLimit = 15 * time.Second
	// MaxLineBytes is the longest line of output that an event holds: a
	// longer one is split.
	MaxLineBytes = 16 << 10
	// stopGrace is how long a command that ends early has, from the SIGTERM
	// that it gets, before its session closes.
	stopGrace  = 2 * time.Second
	pruneEvery = 24 * time.Hour
	pruneBatch = 500
)

// The statuses of a command.
const (
	StatusRunning = "running"
	StatusEnded   = "ended"
)

// The reasons that end a command: every server's command ended, or the
// stream did.
const (
	ReasonFinished          = "finished"
	ReasonClientClosed      = "client_closed"
	ReasonPermissionRevoked = streams.PermissionRevoked
	ReasonSessionEnded      = streams.SessionEnded
	ReasonProjectDeleted    = streams.ProjectDeleted
	ReasonMasterRestarted   = "master_restarted"
)

// Reasons are the reasons that end a command, for the API's docs.
var Reasons = []string{ReasonFinished, ReasonClientClosed, ReasonPermissionRevoked, ReasonSessionEnded,
	ReasonProjectDeleted, ReasonMasterRestarted}

// The errors of a server, in place of an exit code.
const (
	// ErrorUnreachable is a server that the master couldn't connect to, or
	// sign in to, within ConnectLimit.
	ErrorUnreachable = "unreachable"
	// ErrorTimeout is a command that didn't end within its timeout.
	ErrorTimeout = "timeout"
	// ErrorCancelled is a command that the stream's end ended.
	ErrorCancelled = "cancelled"
	// ErrorSudoFailed is a server whose sudo didn't run the command as
	// root without a password.
	ErrorSudoFailed = "sudo_failed"
	// ErrorFailed is a session that couldn't open, or a command that ended
	// without an exit status.
	ErrorFailed = "failed"
)

// Errors are the errors of a server, for the API's docs.
var Errors = []string{ErrorUnreachable, ErrorTimeout, ErrorCancelled, ErrorSudoFailed, ErrorFailed}

// CodeDisabled is the code of the 409 of a command that the project's
// server_exec setting refuses.
const CodeDisabled = "server_exec_disabled"

var (
	// ErrDisabled is a command in a project whose server_exec is off.
	ErrDisabled = apperr.New(apperr.Conflict, CodeDisabled,
		"the project's server_exec setting is off: no command runs on its servers, until an owner changes it").
		WithDetails(apperr.Detail{Location: "server_exec", Message: string(projects.ServerExecOff)})
	// ErrReadsOnly is a command as root in a project whose server_exec is
	// reads.
	ErrReadsOnly = apperr.New(apperr.Conflict, CodeDisabled,
		"the project's server_exec setting is reads: a command runs only as the SSH user, with --no-root").
		WithDetails(apperr.Detail{Location: "server_exec", Message: string(projects.ServerExecReads)})
	// ErrNotFound is a command that the project doesn't have, or that the
	// caller can't see.
	ErrNotFound = apperr.New(apperr.NotFound, "server_exec_not_found",
		"the project has no command on its servers with the ID")
)

// execErrors maps the store's errors of a command.
var execErrors = store.ErrorMap{NotFound: ErrNotFound}

// Server is a server of a command, and its result, once it has one: an
// exit code, or an error, with a message.
type Server struct {
	// ServerID is nil once the server is deleted.
	ServerID *string
	Name     string
	ExitCode *int
	Error    *string
	Message  *string
}

// Exec is a command's record.
type Exec struct {
	ID, ProjectID, UserID string
	// Command is the command as written, with its ${NAME} references.
	Command        string
	NoRoot         bool
	TimeoutSeconds int
	Status         string
	EndReason      *string
	StartedAt      time.Time
	EndedAt        *time.Time
	// Servers are the command's servers, by name.
	Servers []Server
}

// Deps are what the commands use.
type Deps struct {
	DB        *store.DB
	RBAC      *rbac.Service
	Projects  *projects.Service
	Servers   *servers.Service
	Variables *variables.Service
	Streams   *streams.Service
	Audit     *audit.Recorder
	Log       *slog.Logger
}

// Config is the commands' timing.
type Config struct {
	// Timeout is how long a command may run on each server, unless it
	// sets its own (MYLAB_SERVER_EXEC_TIMEOUT).
	Timeout time.Duration
	// Retention is how long an ended command's record is kept.
	Retention time.Duration
}

// Service is the commands' service.
type Service struct {
	Deps
	cfg Config
	now func() time.Time
	// connectLimit is ConnectLimit, which tests shorten.
	connectLimit time.Duration

	mu sync.Mutex
	// live are the running commands' ends, by ID, which Stop waits for.
	live map[string]chan struct{}
}

// New returns the commands' service.
func New(d Deps, cfg Config) *Service {
	return &Service{Deps: d, cfg: cfg, now: time.Now, connectLimit: ConnectLimit, live: map[string]chan struct{}{}}
}

// Authorize checks servers.exec in the project, as a command's first check:
// a denial is audited.
func (s *Service) Authorize(ctx context.Context, projectID string) error {
	return s.RBAC.CheckProject(ctx, rbac.ServersExec, projectID)
}

// Filter narrows a list of commands.
type Filter struct {
	Status, UserID, ServerID string
}

// List returns up to limit of the project's commands, newest first, before
// the one with the ID before when it's set: everyone's for a holder of
// members.manage besides servers.exec, and otherwise the caller's own, for
// whom a filter by another user is a 403.
func (s *Service) List(ctx context.Context, projectID string, f Filter, before string, limit int) ([]Exec, error) {
	own, err := s.ownOnly(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if own != "" {
		if f.UserID != "" && f.UserID != own {
			return nil, s.RBAC.CheckProject(ctx, rbac.MembersManage, projectID)
		}
		f.UserID = own
	}
	params := queries.ListServerExecsParams{ProjectID: projectID, RowLimit: int64(limit)}
	if before != "" {
		params.BeforeID = before
	}
	if f.Status != "" {
		params.Status = f.Status
	}
	if f.UserID != "" {
		params.UserID = f.UserID
	}
	if f.ServerID != "" {
		params.ServerID = f.ServerID
	}
	rows, err := s.DB.Read().ListServerExecs(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("serverexecs: list the commands of the project %s: %w", projectID, err)
	}
	return s.withServers(ctx, projectID, rows)
}

// Get returns the project's command with the ID: the caller's own, or
// anyone's for a holder of members.manage; another's is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Exec, error) {
	own, err := s.ownOnly(ctx, projectID)
	if err != nil {
		return Exec{}, err
	}
	row, err := s.DB.Read().GetServerExec(ctx, queries.GetServerExecParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Exec{}, execErrors.Translate(err)
	}
	if own != "" && row.UserID != own {
		return Exec{}, ErrNotFound
	}
	out, err := s.withServers(ctx, projectID, []queries.ServerExec{row})
	if err != nil {
		return Exec{}, err
	}
	return out[0], nil
}

// ownOnly checks servers.exec, and returns the caller's ID when they may
// see only their own commands, and "" when they may see everyone's, with
// members.manage too.
func (s *Service) ownOnly(ctx context.Context, projectID string) (string, error) {
	if err := s.Authorize(ctx, projectID); err != nil {
		return "", err
	}
	p := request.FromContext(ctx).Principal
	userID := p.ID
	manage, err := s.RBAC.HoldsAs(ctx, p, rbac.MembersManage, projectID)
	if err != nil {
		return "", err
	}
	if manage {
		return "", nil
	}
	return userID, nil
}

// withServers returns the commands of the rows, with their servers.
func (s *Service) withServers(ctx context.Context, projectID string, rows []queries.ServerExec) ([]Exec, error) {
	out := make([]Exec, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]string, len(rows))
	byID := make(map[string]int, len(rows))
	for i, r := range rows {
		out[i], ids[i], byID[r.ID] = execOf(r), r.ID, i
	}
	srv, err := s.DB.Read().ListServerExecServers(ctx, queries.ListServerExecServersParams{ProjectID: projectID, ExecIDs: ids})
	if err != nil {
		return nil, fmt.Errorf("serverexecs: list the servers of the commands of the project %s: %w", projectID, err)
	}
	for _, r := range srv {
		i := byID[r.ExecID]
		out[i].Servers = append(out[i].Servers, serverOf(r))
	}
	return out, nil
}

// execOf returns the command that the row stores, without its servers.
func execOf(r queries.ServerExec) Exec {
	e := Exec{ID: r.ID, ProjectID: r.ProjectID, UserID: r.UserID, Command: r.Command, NoRoot: r.NoRoot == 1,
		TimeoutSeconds: int(r.TimeoutSeconds), Status: r.Status, EndReason: r.EndReason,
		StartedAt: store.TimeFromDB(r.StartedAt), Servers: []Server{}}
	if r.EndedAt != nil {
		e.EndedAt = new(store.TimeFromDB(*r.EndedAt))
	}
	return e
}

// serverOf returns the server that the row stores.
func serverOf(r queries.ServerExecServer) Server {
	out := Server{ServerID: r.ServerID, Name: r.ServerName, Error: r.Error, Message: r.Message}
	if r.ExitCode != nil {
		out.ExitCode = new(int(*r.ExitCode))
	}
	return out
}

// Start ends the commands that a restart left running, with
// master_restarted, each server without a result cancelled (DESIGN §4 step
// 4).
func (s *Service) Start(ctx context.Context) error {
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := q.CancelRestartedServerExecServers(ctx, new("the master restarted while the command ran")); err != nil {
			return fmt.Errorf("serverexecs: cancel the servers of the commands that a restart left: %w", err)
		}
		rows, err := q.EndRestartedServerExecs(ctx, new(store.TimeToDB(s.now())))
		if err != nil {
			return fmt.Errorf("serverexecs: end the commands that a restart left: %w", err)
		}
		for _, r := range rows {
			e := execOf(r)
			srv, err := q.ListServerExecServers(ctx, queries.ListServerExecServersParams{ProjectID: r.ProjectID, ExecIDs: []string{r.ID}})
			if err != nil {
				return err
			}
			for _, sr := range srv {
				e.Servers = append(e.Servers, serverOf(sr))
			}
			if err := s.Audit.Record(ctx, q, endedEvent(e, audit.System)); err != nil {
				return err
			}
		}
		if len(rows) > 0 {
			s.Log.Info("ended the commands on servers that a restart left running", "count", len(rows))
		}
		return nil
	})
}

// Stop waits until the running commands have recorded their ends, which
// the streams' end, as the master shuts down, brings, or until ctx is done.
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	live := make([]chan struct{}, 0, len(s.live))
	for _, done := range s.live {
		live = append(live, done)
	}
	s.mu.Unlock()
	for _, done := range live {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Prune deletes the commands that ended before the time, in batches, and
// returns how many it deleted.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteEndedServerExecs(ctx, queries.DeleteEndedServerExecsParams{
				Before: new(store.TimeToDB(before)), RowLimit: pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("serverexecs: delete the commands that ended before %s: %w",
				before.UTC().Format(time.RFC3339), err)
		}
		if n < pruneBatch {
			return total, nil
		}
	}
}

// RetentionJob returns the lifecycle component that deletes the ended
// commands older than the retention, at startup and then every day.
func (s *Service) RetentionJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "server command retention", pruneEvery, func(ctx context.Context) error {
		n, err := s.Prune(ctx, s.now().Add(-s.cfg.Retention))
		if n > 0 {
			s.Log.Info("deleted the commands on servers past their retention", "count", n,
				"retention", s.cfg.Retention.String())
		}
		return err
	})
}

// endedEvent is the audit event of a command's end.
func endedEvent(e Exec, actor audit.Actor) audit.Event {
	srv := make([]map[string]any, len(e.Servers))
	for i, r := range e.Servers {
		srv[i] = map[string]any{"id": r.ServerID, "name": r.Name, "exit_code": r.ExitCode, "error": r.Error}
	}
	d := audit.Details{"servers": srv, "end_reason": e.EndReason}
	if e.EndedAt != nil {
		d["duration_ms"] = e.EndedAt.Sub(e.StartedAt).Milliseconds()
	}
	return audit.Event{Action: audit.ServerExecEnded, Actor: actor, ProjectID: e.ProjectID, TargetType: TargetType,
		TargetID: e.ID, Details: d}
}
