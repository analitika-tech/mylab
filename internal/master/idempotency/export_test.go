package idempotency

import (
	"log/slog"
	"time"
)

// NewTestCleaner returns a Cleaner that deletes the expired keys every
// interval, and calls cleaned after each time.
func NewTestCleaner(s *Store, log *slog.Logger, every time.Duration, cleaned func()) *Cleaner {
	c := NewCleaner(s, log)
	c.every = every
	c.cleaned = cleaned
	return c
}
