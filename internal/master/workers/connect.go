package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// Facts are what a connected worker says of its host, of which the master
// stores these (GW-01): the rest it keeps in memory only.
type Facts struct {
	Hostname      string
	OS            string
	Arch          string
	WorkerVersion string
	// EngineID is the Docker engine's ID, or "" for none.
	EngineID string
	// MachineID is the SHA-256 of the host's machine ID, in lower-case
	// hex, or "" from a worker older than WRK-08.
	MachineID string
}

// The errors of a connection, which the gateway closes it for.
var (
	// ErrEngineInUse is a connection whose host's Docker engine another
	// active worker has, in any project: the gateway closes it with 4403.
	ErrEngineInUse = apperr.New(apperr.Conflict, CodeEngineInUse,
		"another active worker has the host's Docker engine: it belongs to one worker, of one project")
	// ErrMachineInUse is a connection whose host's machine ID another
	// active worker has, in any project (WRK-08): the gateway closes it
	// with 4403 too.
	ErrMachineInUse = apperr.New(apperr.Conflict, CodeMachineInUse,
		"another active worker has the host's machine ID: a host belongs to one worker, of one project")
	// ErrFactsInvalid is a connection whose facts aren't valid.
	ErrFactsInvalid = apperr.New(apperr.Validation, "facts_invalid", "the worker's facts aren't valid")
)

// CodeEngineInUse and CodeMachineInUse are the reasons of the
// worker.rejected events of the connections refused with ErrEngineInUse
// and ErrMachineInUse.
const (
	CodeEngineInUse  = "engine_in_use"
	CodeMachineInUse = "machine_in_use"
)

// machineID is the form of a machine ID's hash: a SHA-256, in lower-case
// hex.
var machineID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkFacts returns ErrFactsInvalid, with what's wrong, unless the facts
// have the forms of a registration's fields.
func checkFacts(f Facts) error {
	var problems []string
	check := func(ok bool, problem string) {
		if !ok {
			problems = append(problems, problem)
		}
	}
	check(hostname.MatchString(f.Hostname), "hostname isn't a host name")
	check(word.MatchString(f.OS), "os isn't an OS's name")
	check(word.MatchString(f.Arch), "arch isn't an architecture's name")
	check(version.MatchString(f.WorkerVersion), "worker_version isn't a version")
	check(f.EngineID == "" || engineID.MatchString(f.EngineID), "engine_id isn't a Docker engine's ID")
	check(f.MachineID == "" || machineID.MatchString(f.MachineID), "machine_id isn't a SHA-256 in lower-case hex")
	if len(problems) > 0 {
		return fmt.Errorf("%w: %v", ErrFactsInvalid, problems)
	}
	return nil
}

// Connected stores the facts of the project's worker with the ID, and,
// when connect is set, that it connected now, as the gateway accepts its
// connection or its facts change. In the same write transaction, it runs
// then, if not nil, with the worker as stored, such as to publish its
// event.
//
// It returns ErrWorkerRevoked when the worker isn't active, which a
// deleted project's isn't either; ErrFactsInvalid for facts that a
// registration would refuse; ErrMachineInUse when another active worker,
// in any project, has the facts' machine ID (WRK-08); and ErrEngineInUse
// when one has the facts' engine. Both refusals record worker.rejected. A
// worker older than WRK-08 sends no machine ID: its engine binds it alone.
func (s *Service) Connected(ctx context.Context, projectID, workerID string, f Facts, connect bool,
	then func(ctx context.Context, w Worker) error) (Worker, error) {
	if err := checkFacts(f); err != nil {
		return Worker{}, err
	}
	var w Worker
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		params := queries.UpdateWorkerFactsParams{
			Hostname: f.Hostname, OS: f.OS, Arch: f.Arch, WorkerVersion: f.WorkerVersion,
			ProjectID: projectID, ID: workerID,
		}
		if f.MachineID != "" {
			inUse, err := q.MachineInUse(ctx, queries.MachineInUseParams{MachineID: &f.MachineID, ID: workerID})
			if err != nil {
				return err
			}
			if inUse {
				return &refusal{ErrMachineInUse}
			}
			params.MachineID = &f.MachineID
		}
		if f.EngineID != "" {
			inUse, err := q.EngineInUse(ctx, queries.EngineInUseParams{EngineID: &f.EngineID, ID: workerID})
			if err != nil {
				return err
			}
			if inUse {
				return &refusal{ErrEngineInUse}
			}
			params.EngineID = &f.EngineID
		}
		if connect {
			params.LastConnectedAt = new(store.TimeToDB(s.now()))
		}
		if _, err := q.UpdateWorkerFacts(ctx, params); errors.Is(err, sql.ErrNoRows) {
			return ErrWorkerRevoked
		} else if err != nil {
			return err
		}
		var err error
		if w, err = s.workerIn(ctx, q, projectID, workerID); err != nil {
			return err
		}
		if then != nil {
			return then(ctx, w)
		}
		return nil
	})
	if r, ok := errors.AsType[*refusal](err); ok {
		recErr := s.audit.RecordNow(ctx, audit.Event{
			Action:     audit.WorkerRejected,
			Outcome:    audit.Failed,
			Actor:      audit.Actor{Type: audit.ActorWorker, ID: workerID},
			ProjectID:  projectID,
			TargetType: WorkerTargetType,
			TargetID:   workerID,
			Details:    audit.Details{"reason": r.err.Code},
		})
		if recErr != nil {
			s.log.Error("can't record a refused connection", "error", recErr.Error())
		}
		return Worker{}, r.err
	}
	if err != nil {
		return Worker{}, fmt.Errorf("workers: the connection of worker %s: %w", workerID, err)
	}
	return w, nil
}

// Notify runs then, in a write transaction, with the project's worker with
// the ID as it's stored, such as to publish an event about its connection.
// It returns ErrNotFound when the worker doesn't exist, as once its project
// is deleted.
func (s *Service) Notify(ctx context.Context, projectID, workerID string, then func(ctx context.Context, w Worker) error) error {
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		w, err := s.workerIn(ctx, q, projectID, workerID)
		if err != nil {
			return err
		}
		return then(ctx, w)
	})
}

// Active reports whether the project's worker with the ID is active: not
// revoked, and not gone with its project.
func (s *Service) Active(ctx context.Context, projectID, workerID string) (bool, error) {
	row, err := s.db.Read().GetWorker(ctx, queries.GetWorkerParams{ProjectID: projectID, ID: workerID})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("workers: read worker %s: %w", workerID, err)
	}
	return Status(row.Status) == Active, nil
}

// workerIn returns the project's worker with the ID, through q, or
// ErrNotFound.
func (s *Service) workerIn(ctx context.Context, q *queries.Queries, projectID, id string) (Worker, error) {
	row, err := q.GetWorker(ctx, queries.GetWorkerParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Worker{}, workerErrors.Translate(err)
	}
	return workerOfRow(row), nil
}

// workerOfRow returns the worker of a GetWorker row.
func workerOfRow(row queries.GetWorkerRow) Worker {
	return workerOf(queries.Worker{
		ID: row.ID, ProjectID: row.ProjectID, CredentialHash: row.CredentialHash, Status: row.Status,
		ServerID: row.ServerID, JoinTokenID: row.JoinTokenID, Hostname: row.Hostname, OS: row.OS,
		Arch: row.Arch, WorkerVersion: row.WorkerVersion, EngineID: row.EngineID, MachineID: row.MachineID, InCluster: row.InCluster,
		RegisteredAt: row.RegisteredAt, LastConnectedAt: row.LastConnectedAt, RevokedAt: row.RevokedAt,
		RevokedBy: row.RevokedBy, RevokedReason: row.RevokedReason,
	}, deref(row.ServerName))
}
