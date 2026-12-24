package lifecycle

import (
	"context"
	"log/slog"
	"time"
)

// Periodic is a component that runs a job in the background: as soon as it
// starts, then at every interval and whenever Wake asks, until it stops. It
// logs the job's errors, and the next run tries again. Runs never overlap.
type Periodic struct {
	log   *slog.Logger
	name  string
	every time.Duration
	job   func(ctx context.Context) error
	// wake holds a wake-up that the next run hasn't taken yet.
	wake chan struct{}

	cancel context.CancelFunc
	done   chan struct{}
}

// NewPeriodic returns a Periodic that runs job every interval. name names
// the job in the logs.
func NewPeriodic(log *slog.Logger, name string, every time.Duration, job func(ctx context.Context) error) *Periodic {
	return &Periodic{log: log, name: name, every: every, job: job, wake: make(chan struct{}, 1)}
}

// Start starts running the job in the background, and returns at once.
func (p *Periodic) Start(ctx context.Context) error {
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p.cancel = cancel
	p.done = make(chan struct{})
	go p.run(bg)
	return nil
}

func (p *Periodic) run(ctx context.Context) {
	defer close(p.done)
	ticker := time.NewTicker(p.every)
	defer ticker.Stop()
	for {
		if err := p.job(ctx); err != nil && ctx.Err() == nil {
			p.log.Error("a periodic job failed", "job", p.name, "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-p.wake:
		}
	}
}

// Wake makes the job run again without waiting for the interval: at once,
// or when the run under way returns, so that the next run sees whatever
// prompted the call. Wakes that come before that run starts add up to that
// one run. Wake never blocks, and is safe to call from any goroutine at
// any time; after Stop, it does nothing.
func (p *Periodic) Wake() {
	select {
	case p.wake <- struct{}{}:
	default: // a wake-up is already waiting
	}
}

// Stop cancels the context of the job's run under way, if any, and waits
// until ctx is done for it to return.
func (p *Periodic) Stop(ctx context.Context) error {
	if p.cancel == nil {
		return nil
	}
	p.cancel()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
