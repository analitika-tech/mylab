package swarm

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
)

func conflict(err error) bool {
	return errors.Is(err, &protocol.Error{Code: protocol.CodeConflict})
}

// newDriver returns a driver of the engine at host, which needn't be there.
func newDriver(t *testing.T, host string) *Driver {
	t.Helper()
	d, err := New(Options{Host: host})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// An operation waits for one that's stopping, and then holds the stack:
// of two that wait, one gets it, and the other finds it running.
func TestLockStackWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDriver(t, "tcp://127.0.0.1:1")
		ctx, cancel := context.WithCancel(t.Context())
		unlock, err := d.lockStack(ctx, "hello")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.lockStack(t.Context(), "hello"); !conflict(err) {
			t.Fatalf("while one runs: %v, want conflict", err)
		}
		cancel()
		results := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := d.lockStack(t.Context(), "hello")
				results <- err
			}()
		}
		time.Sleep(DefaultKillAfter)
		synctest.Wait()
		if len(results) != 0 {
			t.Fatalf("one didn't wait: %v", <-results)
		}
		if other, err := d.lockStack(t.Context(), "other"); err != nil {
			t.Errorf("another stack: %v", err)
		} else {
			other()
		}
		unlock()
		a, b := <-results, <-results
		if a != nil {
			a, b = b, a
		}
		if a != nil || !conflict(b) {
			t.Errorf("the two that waited got %v and %v, want the stack and conflict", a, b)
		}
	})
}

// A wait ends when its caller is cancelled, at its deadline, and at the
// limit, and leaves the stack to the operation that holds it.
func TestLockStackGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDriver(t, "tcp://127.0.0.1:1")
		stopped, cancel := context.WithCancel(t.Context())
		unlock, err := d.lockStack(stopped, "hello")
		if err != nil {
			t.Fatal(err)
		}
		cancel()

		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start := time.Now()
		if _, err := d.lockStack(ctx, "hello"); !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Errorf("a cancelled wait ended with %v after %s", err, time.Since(start))
		}

		ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start = time.Now()
		if _, err := d.lockStack(ctx, "hello"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
			t.Errorf("a wait with a deadline ended with %v after %s", err, time.Since(start))
		}

		start = time.Now()
		if _, err := d.lockStack(t.Context(), "hello"); !conflict(err) || time.Since(start) != DefaultKillAfter+stopMargin {
			t.Errorf("a wait without an end ended with %v after %s", err, time.Since(start))
		}

		unlock()
		if _, err := d.lockStack(t.Context(), "hello"); err != nil {
			t.Errorf("once it's released: %v", err)
		}
	})
}

// A refresh or a restart that waited has the service as the operation
// before it left it: Swarm refuses an update of an older version.
func TestLockServiceReadsAgain(t *testing.T) {
	const webID = "9uw3nzucftmtiknwwdcfa4f44"
	e := swarmtest.Start(t)
	if err := e.Replay("swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	d := newDriver(t, e.Host())
	before, err := d.inspectService(t.Context(), webID)
	if err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(t.Context())
	unlock, err := d.lockStack(stopped, "rec")
	if err != nil {
		t.Fatal(err)
	}
	cancel()

	var got swarm.Service
	checked := make(chan struct{}, 2)
	result := make(chan error, 1)
	go func() {
		var err error
		got, _, err = d.lockService(t.Context(), webID, func(swarm.Service) error {
			checked <- struct{}{}
			return nil
		})
		result <- err
	}()
	<-checked
	spec := before.Spec
	spec.TaskTemplate.ForceUpdate = 7
	if _, err := d.docker.ServiceUpdate(t.Context(), webID, client.ServiceUpdateOptions{Version: before.Version, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-result; err != nil || got.Spec.TaskTemplate.ForceUpdate != 7 {
		t.Errorf("the service has ForceUpdate %d, %v; want the 7 of the update before it", got.Spec.TaskTemplate.ForceUpdate, err)
	}
}
