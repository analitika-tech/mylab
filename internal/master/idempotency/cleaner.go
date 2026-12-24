package idempotency

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// cleanEvery is how often the Cleaner deletes the expired keys.
const cleanEvery = time.Hour

// Cleaner is the lifecycle component that deletes the keys nobody can use
// any more: at startup, those of the requests that a crash left in flight,
// and then, every hour, the expired ones.
type Cleaner struct {
	store *Store
	log   *slog.Logger
	every time.Duration
	// cleaned, when set, is called after each deletion in the background,
	// for tests.
	cleaned func()

	cancel context.CancelFunc
	done   chan struct{}
}

// NewCleaner returns a Cleaner of the keys in s.
func NewCleaner(s *Store, log *slog.Logger) *Cleaner {
	return &Cleaner{store: s, log: log, every: cleanEvery}
}

// Start deletes the keys left in flight and the expired keys, then goes on
// deleting the expired keys in the background. It must start before the API
// serves, which would otherwise find its own keys in flight deleted.
func (c *Cleaner) Start(ctx context.Context) error {
	n, err := c.store.DeleteInFlight(ctx)
	if err != nil {
		return fmt.Errorf("delete the idempotency keys left in flight: %w", err)
	}
	if n > 0 {
		c.log.Info("deleted the idempotency keys of requests that a restart interrupted", "count", n)
	}
	if err := c.clean(ctx); err != nil {
		return err
	}
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c.cancel = cancel
	c.done = make(chan struct{})
	go c.run(bg)
	return nil
}

// run deletes the expired keys every c.every until ctx is done.
func (c *Cleaner) run(ctx context.Context) {
	defer close(c.done)
	ticker := time.NewTicker(c.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.clean(ctx); err != nil && ctx.Err() == nil {
				c.log.Error("can't delete the expired idempotency keys", "error", err.Error())
			}
			if c.cleaned != nil {
				c.cleaned()
			}
		}
	}
}

// clean deletes the expired keys.
func (c *Cleaner) clean(ctx context.Context) error {
	n, err := c.store.DeleteExpired(ctx, time.Now())
	if err != nil {
		return fmt.Errorf("delete the expired idempotency keys: %w", err)
	}
	if n > 0 {
		c.log.Debug("deleted expired idempotency keys", "count", n)
	}
	return nil
}

// Stop stops the background deletion, and waits until ctx is done for a
// deletion under way.
func (c *Cleaner) Stop(ctx context.Context) error {
	if c.cancel == nil {
		return nil
	}
	c.cancel()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
