package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// RunToken is the join token of a playbook run, such as worker-install's
// (WRK-06), which NewRunToken makes as the run is prepared, before the run
// exists, and CreateRunToken stores in the transaction that creates the
// run, which its playbook_run_id references.
type RunToken struct {
	ID        string
	ProjectID string
	RunID     string
	params    queries.CreateJoinTokenParams
}

// NewRunToken makes the join token of the run with the ID, of the project
// with the ID: with the description, for uses registrations, and expiring
// after ttl, which is from MinTokenTTL to MaxTokenTTL. Its creator is the
// request's principal, who started the run; the caller has checked
// join_tokens.manage. It stores nothing: CreateRunToken does.
func (s *Service) NewRunToken(ctx context.Context, projectID, runID, description string, uses int64,
	ttl time.Duration) (RunToken, secret.Value, error) {
	if ttl < MinTokenTTL || ttl > MaxTokenTTL || uses < 1 {
		return RunToken{}, secret.Value{}, fmt.Errorf("workers: a run's join token for %d uses, expiring after %v", uses, ttl)
	}
	now := s.now()
	tok, hash := token.New(token.Join)
	rt := RunToken{ID: ids.New(), ProjectID: projectID, RunID: runID}
	rt.params = queries.CreateJoinTokenParams{
		ID:            rt.ID,
		ProjectID:     projectID,
		TokenHash:     hash,
		Description:   description,
		ExpiresAt:     store.TimeToDB(now.Add(ttl)),
		MaxUses:       &uses,
		PlaybookRunID: &rt.RunID,
		CreatedAt:     store.TimeToDB(now),
		CreatedBy:     request.FromContext(ctx).Principal.ID,
	}
	return rt, tok, nil
}

// CreateRunToken stores the run's join token through q, in the transaction
// that creates its run, and records join_token.created.
func (s *Service) CreateRunToken(ctx context.Context, q *queries.Queries, rt RunToken) error {
	row, err := q.CreateJoinToken(ctx, rt.params)
	if err != nil {
		return fmt.Errorf("workers: store the join token of run %s: %w", rt.RunID, err)
	}
	return s.audit.Record(ctx, q, audit.Event{
		Action:     audit.JoinTokenCreated,
		ProjectID:  rt.ProjectID,
		TargetType: JoinTokenTargetType,
		TargetID:   row.ID,
		Details: audit.Details{
			"expires_at":      store.TimeFromDB(row.ExpiresAt).UTC().Format(time.RFC3339),
			"max_uses":        *rt.params.MaxUses,
			"playbook_run_id": rt.RunID,
		},
	})
}

// RevokeRunToken revokes the run's join token, as its run ends, and
// records join_token.revoked, by the system. Revoking a revoked token, or
// one that the run's creation never stored, does nothing.
func (s *Service) RevokeRunToken(ctx context.Context, rt RunToken) error {
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.RevokeJoinToken(ctx, queries.RevokeJoinTokenParams{
			ProjectID: rt.ProjectID, ID: rt.ID, RevokedAt: new(store.TimeToDB(s.now())),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.JoinTokenRevoked,
			Actor:      audit.System,
			ProjectID:  rt.ProjectID,
			TargetType: JoinTokenTargetType,
			TargetID:   rt.ID,
			Details:    audit.Details{"playbook_run_id": rt.RunID},
		})
	})
}

// ActiveWorkers returns the IDs of the project's active workers, by
// their servers' IDs, as for the views of the cluster (MON-02). It checks
// no permission: its callers have checked theirs.
func (s *Service) ActiveWorkers(ctx context.Context, projectID string) (map[string]string, error) {
	rows, err := s.db.Read().ActiveWorkersOfProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("workers: the active workers of the project %s: %w", projectID, err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.ServerID != nil {
			out[*r.ServerID] = r.ID
		}
	}
	return out, nil
}

// ActiveIn returns the project's active workers, those of its servers and
// those inside a connected cluster (K8S-11), in the order of their IDs. It
// checks no permission: it's the internal access of the alerts' engine
// (ALR-01), which reads every project's.
func (s *Service) ActiveIn(ctx context.Context, projectID string) ([]Worker, error) {
	var out []Worker
	after := ""
	for {
		rows, err := s.db.Read().ListWorkers(ctx, queries.ListWorkersParams{
			ProjectID: projectID, Status: string(Active), AfterID: after, RowLimit: activePage,
		})
		if err != nil {
			return nil, fmt.Errorf("workers: the active workers of the project %s: %w", projectID, err)
		}
		for _, row := range rows {
			out = append(out, workerOf(queries.Worker{
				ID: row.ID, ProjectID: row.ProjectID, CredentialHash: row.CredentialHash, Status: row.Status,
				ServerID: row.ServerID, JoinTokenID: row.JoinTokenID, Hostname: row.Hostname, OS: row.OS,
				Arch: row.Arch, WorkerVersion: row.WorkerVersion, EngineID: row.EngineID, MachineID: row.MachineID,
				InCluster: row.InCluster, RegisteredAt: row.RegisteredAt, LastConnectedAt: row.LastConnectedAt,
				RevokedAt: row.RevokedAt, RevokedBy: row.RevokedBy, RevokedReason: row.RevokedReason,
			}, deref(row.ServerName)))
		}
		if len(rows) < activePage {
			return out, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// activePage is how many workers ActiveIn reads at once.
const activePage = 500

// ActiveWorker returns the ID of the active worker of the project's server
// with the ID, if it has one. It checks no permission: its callers, such
// as worker-install's verification, have checked theirs.
func (s *Service) ActiveWorker(ctx context.Context, projectID, serverID string) (string, bool, error) {
	ids, err := s.db.Read().ActiveWorkersOfServer(ctx, queries.ActiveWorkersOfServerParams{
		ProjectID: projectID, ServerID: &serverID,
	})
	if err != nil {
		return "", false, fmt.Errorf("workers: the worker of server %s: %w", serverID, err)
	}
	if len(ids) == 0 {
		return "", false, nil
	}
	return ids[0], true, nil
}
