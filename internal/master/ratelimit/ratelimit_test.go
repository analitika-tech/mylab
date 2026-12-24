package ratelimit_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/ratelimit"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// allow calls AllowAt and fails the test unless the answer is want, with
// the retry-after wantRetry when it refuses.
func allow(t *testing.T, l *ratelimit.Limiter, key string, at time.Duration, want bool, wantRetry time.Duration) {
	t.Helper()
	ok, retry := l.AllowAt(key, t0.Add(at))
	if ok != want || retry != wantRetry {
		t.Errorf("AllowAt(%q, t0+%v) = %v, %v; want %v, %v", key, at, ok, retry, want, wantRetry)
	}
}

func TestBucket(t *testing.T) {
	// 3 per 3s: a burst of 3, then a token every second.
	l := ratelimit.New(ratelimit.Limit{Count: 3, Per: 3 * time.Second})
	for range 3 {
		allow(t, l, "a", 0, true, 0)
	}
	allow(t, l, "a", 0, false, time.Second)
	allow(t, l, "a", 400*time.Millisecond, false, 600*time.Millisecond)
	// Refused requests take no token, so the one at 1s comes on time.
	allow(t, l, "a", time.Second, true, 0)
	allow(t, l, "a", time.Second, false, time.Second)
	// Other keys have buckets of their own.
	allow(t, l, "b", time.Second, true, 0)
	// After a long pause the bucket is full again, and holds no more.
	for range 3 {
		allow(t, l, "a", time.Hour, true, 0)
	}
	allow(t, l, "a", time.Hour, false, time.Second)
}

func TestSlowRate(t *testing.T) {
	// The per-email limit of AUTH-05: 3 per 15 minutes.
	l := ratelimit.New(ratelimit.Limit{Count: 3, Per: 15 * time.Minute})
	for i := range 3 {
		allow(t, l, "x@example.com", time.Duration(i)*time.Second, true, 0)
	}
	allow(t, l, "x@example.com", 3*time.Second, false, 5*time.Minute-3*time.Second)
	allow(t, l, "x@example.com", 5*time.Minute, true, 0)
}

func TestEviction(t *testing.T) {
	l := ratelimit.NewWithMaxKeys(ratelimit.Limit{Count: 1, Per: time.Minute}, 3)
	for _, key := range []string{"a", "b", "c"} {
		allow(t, l, key, 0, true, 0)
	}
	// Using a makes b the least recently used key, which d evicts.
	allow(t, l, "a", 0, false, time.Minute)
	allow(t, l, "d", 0, true, 0)
	allow(t, l, "b", 0, true, 0) // a fresh bucket; it evicted c
	allow(t, l, "a", 0, false, time.Minute)
	allow(t, l, "d", 0, false, time.Minute)
	allow(t, l, "c", 0, true, 0)
}

func TestManyKeys(t *testing.T) {
	// The real cap: a flood of new keys evicts the oldest.
	l := ratelimit.New(ratelimit.Limit{Count: 1, Per: time.Minute})
	allow(t, l, "first", 0, true, 0)
	for i := range ratelimit.MaxKeys - 1 {
		l.AllowAt(fmt.Sprint(i), t0)
	}
	allow(t, l, "first", 0, false, time.Minute) // still kept
	l.AllowAt("one more", t0)
	allow(t, l, "0", 0, true, 0) // evicted, so it's fresh
}

func TestConcurrent(t *testing.T) {
	l := ratelimit.New(ratelimit.Limit{Count: 100, Per: time.Hour})
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		allowed int
	)
	for range 10 {
		wg.Go(func() {
			for range 50 {
				if ok, _ := l.AllowAt("k", t0); ok {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if allowed != 100 {
		t.Errorf("allowed %d of 500 requests, want 100", allowed)
	}
}

func TestInvalidLimit(t *testing.T) {
	for _, limit := range []ratelimit.Limit{
		{Count: 0, Per: time.Second},
		{Count: 1, Per: 0},
		{Count: 10, Per: 5}, // less than a nanosecond per token
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New(%v) didn't panic", limit)
				}
			}()
			ratelimit.New(limit)
		}()
	}
}
