package audit

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

const (
	// pruneEvery is how often the retention job runs.
	pruneEvery = 24 * time.Hour
	// pruneBatch is how many events a transaction of Prune deletes at most,
	// so that it never holds the write lock for long.
	pruneBatch = 1000
)

// Prune deletes the events that occurred before the time before, in
// batches of a transaction each, and returns how many it deleted.
func (r *Recorder) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := r.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			var err error
			n, err = q.DeleteAuditEventsBefore(ctx, queries.DeleteAuditEventsBeforeParams{
				Before:   store.TimeToDB(before),
				RowLimit: r.pruneBatch,
			})
			return err
		})
		total += n
		if err != nil {
			return total, fmt.Errorf("audit: delete the events before %s: %w", before.UTC().Format(time.RFC3339), err)
		}
		if n < r.pruneBatch {
			return total, nil
		}
	}
}

// RetentionJob returns the lifecycle component that deletes the events
// older than retention (MYLAB_AUDIT_RETENTION): in the background at
// startup, and then every day.
func (r *Recorder) RetentionJob(log *slog.Logger, retention time.Duration) *lifecycle.Periodic {
	return lifecycle.NewPeriodic(log, "audit retention", pruneEvery, r.pruneJob(log, retention))
}

// pruneJob returns the job that RetentionJob runs.
func (r *Recorder) pruneJob(log *slog.Logger, retention time.Duration) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		n, err := r.Prune(ctx, r.now().Add(-retention))
		if n > 0 {
			log.Info("deleted the audit events past their retention", "count", n, "retention", retention.String())
		}
		return err
	}
}
