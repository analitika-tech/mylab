package idempotency_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/idempotency"
	"github.com/analitika-tech/myLab/internal/master/store/storetest"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newStore(t *testing.T) *idempotency.Store {
	t.Helper()
	return idempotency.NewStore(storetest.New(t))
}

// begin calls Begin and fails the test unless it returns wantErr, or no
// error and the response when wantErr is nil.
func begin(t *testing.T, s *idempotency.Store, scope, key, hash string, now time.Time, wantErr error) *idempotency.Response {
	t.Helper()
	resp, err := s.Begin(t.Context(), scope, key, hash, now)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Begin(%q, %q, %q) error = %v, want %v", scope, key, hash, err, wantErr)
	}
	return resp
}

func TestReplay(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	if resp := begin(t, s, "user:a", "k", "h1", t0, nil); resp != nil {
		t.Fatalf("Begin of a new key returned the response %+v", resp)
	}
	// In flight: the same request conflicts, and a different one reuses the
	// key.
	begin(t, s, "user:a", "k", "h1", t0, idempotency.ErrKeyInProgress)
	begin(t, s, "user:a", "k", "h2", t0, idempotency.ErrKeyReused)

	want := idempotency.Response{
		Status: http.StatusAccepted,
		Header: http.Header{"Content-Type": {"application/json"}, "Link": {"<a>", "<b>"}},
		Body:   []byte(`{"id":"1"}`),
	}
	if err := s.Complete(ctx, "user:a", "k", want); err != nil {
		t.Fatal(err)
	}
	resp := begin(t, s, "user:a", "k", "h1", t0.Add(time.Hour), nil)
	if resp == nil || !reflect.DeepEqual(*resp, want) {
		t.Errorf("replay = %+v, want %+v", resp, want)
	}
	begin(t, s, "user:a", "k", "h2", t0.Add(time.Hour), idempotency.ErrKeyReused)
	// A completed key can't complete again.
	if err := s.Complete(ctx, "user:a", "k", want); err == nil {
		t.Error("Complete of a completed key succeeded")
	}

	// Keys are the principal's own.
	if resp := begin(t, s, "user:b", "k", "h2", t0, nil); resp != nil {
		t.Errorf("another principal's key replayed %+v", resp)
	}
}

func TestAbandon(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	begin(t, s, "worker:w", "k", "h1", t0, nil)
	if err := s.Abandon(ctx, "worker:w", "k"); err != nil {
		t.Fatal(err)
	}
	// The key is free again, for any request.
	begin(t, s, "worker:w", "k", "h2", t0, nil)
	if err := s.Complete(ctx, "worker:w", "k", idempotency.Response{Status: http.StatusNoContent}); err != nil {
		t.Fatal(err)
	}
	// Abandon leaves a completed key alone.
	if err := s.Abandon(ctx, "worker:w", "k"); err != nil {
		t.Fatal(err)
	}
	resp := begin(t, s, "worker:w", "k", "h2", t0, nil)
	if resp == nil || resp.Status != http.StatusNoContent || len(resp.Header) != 0 || len(resp.Body) != 0 {
		t.Errorf("replay = %+v, want a bare 204", resp)
	}
}

func TestExpiry(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	begin(t, s, "user:a", "done", "h1", t0, nil)
	if err := s.Complete(ctx, "user:a", "done", idempotency.Response{Status: http.StatusOK}); err != nil {
		t.Fatal(err)
	}
	begin(t, s, "user:a", "stuck", "h1", t0, nil)

	// Up to the TTL, the keys hold.
	end := t0.Add(idempotency.TTL)
	if resp := begin(t, s, "user:a", "done", "h1", end, nil); resp == nil {
		t.Error("no replay at the end of the TTL")
	}
	begin(t, s, "user:a", "stuck", "h1", end, idempotency.ErrKeyInProgress)

	// After it, they're new again, for any request.
	after := end.Add(time.Millisecond)
	if resp := begin(t, s, "user:a", "done", "h2", after, nil); resp != nil {
		t.Errorf("an expired key replayed %+v", resp)
	}
	begin(t, s, "user:a", "stuck", "h2", after, nil)
	begin(t, s, "user:a", "stuck", "h2", after, idempotency.ErrKeyInProgress)
}

func TestDelete(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	// Two old keys, one in flight, and two recent ones, one in flight.
	for _, k := range []struct {
		key      string
		at       time.Time
		complete bool
	}{
		{"old done", t0, true},
		{"old stuck", t0, false},
		{"new done", t0.Add(time.Hour), true},
		{"new stuck", t0.Add(time.Hour), false},
	} {
		begin(t, s, "user:a", k.key, "h", k.at, nil)
		if k.complete {
			if err := s.Complete(ctx, "user:a", k.key, idempotency.Response{Status: http.StatusOK}); err != nil {
				t.Fatal(err)
			}
		}
	}

	at := t0.Add(idempotency.TTL + 30*time.Minute)
	if n, err := s.DeleteExpired(ctx, at); err != nil || n != 2 {
		t.Errorf("DeleteExpired = %d, %v; want the 2 old keys", n, err)
	}
	if n, err := s.DeleteInFlight(ctx); err != nil || n != 1 {
		t.Errorf("DeleteInFlight = %d, %v; want the new key in flight", n, err)
	}
	if resp := begin(t, s, "user:a", "new done", "h", at, nil); resp == nil {
		t.Error("DeleteInFlight deleted a completed key")
	}
	begin(t, s, "user:a", "new stuck", "h", at, nil)
}

func TestCleaner(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	now := time.Now()
	old := now.Add(-idempotency.TTL - time.Hour)
	beginDone := func(key string) {
		t.Helper()
		begin(t, s, "user:a", key, "h", old, nil)
		if err := s.Complete(ctx, "user:a", key, idempotency.Response{Status: http.StatusOK}); err != nil {
			t.Fatal(err)
		}
	}
	beginDone("expired")
	begin(t, s, "user:a", "stuck", "h", now, nil)

	// After each deletion in the background, the hook tells the test, then
	// waits until the test resumes it. While it waits, no deletion is under
	// way, and the test can add keys.
	cleaned := make(chan struct{})
	resume := make(chan struct{})
	stopping := make(chan struct{})
	c := idempotency.NewTestCleaner(s, slog.New(slog.DiscardHandler), time.Millisecond, func() {
		select {
		case cleaned <- struct{}{}:
		case <-stopping:
			return
		}
		select {
		case <-resume:
		case <-stopping:
		}
	})
	waitCleaned := func() {
		t.Helper()
		select {
		case <-cleaned:
		case <-time.After(5 * time.Second):
			t.Fatal("the Cleaner didn't delete in the background")
		}
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(stopping)
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Stop(stopCtx); err != nil {
			t.Error(err)
		}
	})

	// Start deleted both keys, before it returned.
	if n, err := s.DeleteInFlight(ctx); err != nil || n != 0 {
		t.Errorf("after Start, DeleteInFlight = %d, %v; want 0", n, err)
	}
	if n, err := s.DeleteExpired(ctx, now); err != nil || n != 0 {
		t.Errorf("after Start, DeleteExpired = %d, %v; want 0", n, err)
	}

	// Then it deletes the keys as they expire. The key is added while the
	// Cleaner waits after a deletion, so that no deletion runs between its
	// Begin and its Complete; the next deletion deletes it.
	waitCleaned()
	beginDone("expired later")
	resume <- struct{}{}
	waitCleaned()
	if n, err := s.DeleteExpired(ctx, now); err != nil || n != 0 {
		t.Errorf("after a background deletion, DeleteExpired = %d, %v; want 0", n, err)
	}
}

func TestCleanerStopWithoutStart(t *testing.T) {
	c := idempotency.NewCleaner(newStore(t), slog.New(slog.DiscardHandler))
	if err := c.Stop(t.Context()); err != nil {
		t.Error(err)
	}
}
