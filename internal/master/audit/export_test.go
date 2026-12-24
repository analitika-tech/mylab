package audit

import (
	"context"
	"log/slog"
	"time"

	"github.com/analitika-tech/myLab/internal/master/store"
)

// NewTestRecorder returns a Recorder that reads the time from now, and
// whose Prune deletes batch events per transaction.
func NewTestRecorder(db *store.DB, now func() time.Time, batch int64) *Recorder {
	r := NewRecorder(db)
	r.now = now
	r.pruneBatch = batch
	return r
}

// PruneJob returns the job that the retention job runs.
func (r *Recorder) PruneJob(log *slog.Logger, retention time.Duration) func(ctx context.Context) error {
	return r.pruneJob(log, retention)
}
