package lifecycle_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/lifecycle"
)

func TestPeriodic(t *testing.T) {
	log := slog.New(slog.DiscardHandler)

	// The job runs at once, and again at every interval, even after it
	// fails.
	runs := make(chan int)
	n := 0
	p := lifecycle.NewPeriodic(log, "test", time.Millisecond, func(ctx context.Context) error {
		n++
		select {
		case runs <- n:
		case <-ctx.Done():
		}
		return errors.New("the job failed")
	})
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		select {
		case got := <-runs:
			if got != want {
				t.Fatalf("run %d, want %d", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d didn't happen", want)
		}
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Stop cancels the run under way, and waits for it to return.
	started, returned := make(chan struct{}), make(chan struct{})
	p = lifecycle.NewPeriodic(log, "test", time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(returned)
		return ctx.Err()
	})
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-returned:
	default:
		t.Error("Stop returned before the run did")
	}

	// A Periodic that never started stops at once.
	if err := lifecycle.NewPeriodic(log, "test", time.Hour, nil).Stop(t.Context()); err != nil {
		t.Error(err)
	}
}

// Wake runs the job again without waiting for the interval, and the wakes
// that come during a run add up to one more run.
func TestPeriodicWake(t *testing.T) {
	runs := make(chan int)
	n := 0
	p := lifecycle.NewPeriodic(slog.New(slog.DiscardHandler), "test", time.Hour, func(ctx context.Context) error {
		n++
		select {
		case runs <- n:
		case <-ctx.Done():
		}
		return nil
	})
	next := func() int {
		select {
		case got := <-runs:
			return got
		case <-time.After(5 * time.Second):
			t.Fatal("the job didn't run")
			return 0
		}
	}
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background()) })

	// The first run waits to send until next takes its number.
	p.Wake()
	p.Wake()
	if got := next(); got != 1 {
		t.Fatalf("run %d, want 1", got)
	}
	if got := next(); got != 2 {
		t.Fatalf("run %d, want 2", got)
	}
	select {
	case got := <-runs:
		t.Fatalf("run %d: two wakes made two more runs", got)
	case <-time.After(50 * time.Millisecond):
	}
	p.Wake()
	if got := next(); got != 3 {
		t.Fatalf("run %d, want 3", got)
	}
}
