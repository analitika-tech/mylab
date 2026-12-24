package backoff

import (
	"math"
	"slices"
	"testing"
	"time"
)

// top and bottom replace the random source to pick the end of the range.
func top(n int64) int64  { return n - 1 }
func bottom(int64) int64 { return 0 }

func delays(b *Backoff, n int) []time.Duration {
	ds := make([]time.Duration, n)
	for i := range ds {
		ds[i] = b.Next()
	}
	return ds
}

func TestCeilingDoubles(t *testing.T) {
	tests := []struct {
		minDelay, maxDelay time.Duration
		want               []time.Duration
	}{
		{
			// WRK-03's reconnection delays.
			time.Second, time.Minute,
			[]time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute},
		},
		// A maximum that isn't the minimum times a power of two.
		{3, 10, []time.Duration{3, 6, 10, 10}},
		{5, 5, []time.Duration{5, 5, 5}},
	}
	for _, tt := range tests {
		b := New(tt.minDelay, tt.maxDelay)
		b.int64N = top
		if got := delays(b, len(tt.want)); !slices.Equal(got, tt.want) {
			t.Errorf("New(%v, %v): delays at the top of the range = %v, want %v", tt.minDelay, tt.maxDelay, got, tt.want)
		}
		b = New(tt.minDelay, tt.maxDelay)
		b.int64N = bottom
		for i, d := range delays(b, len(tt.want)) {
			if d != tt.minDelay {
				t.Errorf("New(%v, %v): delay %d at the bottom of the range = %v, want %v", tt.minDelay, tt.maxDelay, i, d, tt.minDelay)
			}
		}
	}
}

func TestRangeIsInclusive(t *testing.T) {
	b := New(time.Second, time.Minute)
	var got []int64
	b.int64N = func(n int64) int64 {
		got = append(got, n)
		return 0
	}
	delays(b, 3)
	// [1s, 1s], [1s, 2s] and [1s, 4s]: one value, then 1s+1 and 3s+1 values.
	want := []int64{1, int64(time.Second) + 1, int64(3*time.Second) + 1}
	if !slices.Equal(got, want) {
		t.Errorf("random source called with %v, want %v", got, want)
	}
}

func TestJitter(t *testing.T) {
	minDelay, maxDelay := 100*time.Millisecond, 5*time.Second
	b := New(minDelay, maxDelay)
	ceiling := minDelay
	seen := map[time.Duration]bool{}
	for i := range 1000 {
		d := b.Next()
		if d < minDelay || d > ceiling {
			t.Fatalf("delay %d = %v, want it in [%v, %v]", i, d, minDelay, ceiling)
		}
		seen[d] = true
		ceiling = min(2*ceiling, maxDelay)
	}
	// 1000 draws from up to 4.9e9 values: repeats are near impossible.
	if len(seen) < 900 {
		t.Errorf("only %d distinct delays in 1000: the delays aren't random", len(seen))
	}
}

func TestReset(t *testing.T) {
	b := New(time.Second, time.Minute)
	b.int64N = top
	delays(b, 4)
	b.Reset()
	want := []time.Duration{time.Second, 2 * time.Second}
	if got := delays(b, 2); !slices.Equal(got, want) {
		t.Errorf("after Reset, delays = %v, want %v", got, want)
	}
}

func TestNoOverflow(t *testing.T) {
	b := New(1, math.MaxInt64)
	b.int64N = top
	var prev time.Duration
	for i := range 100 {
		d := b.Next()
		if d < prev {
			t.Fatalf("delay %d = %v, smaller than the one before it, %v: the ceiling overflowed", i, d, prev)
		}
		prev = d
	}
	if prev != math.MaxInt64 {
		t.Errorf("after 100 delays, delay = %v, want the maximum", prev)
	}
}

func TestNewPanics(t *testing.T) {
	for _, tt := range []struct{ minDelay, maxDelay time.Duration }{
		{0, time.Second},
		{-time.Second, time.Second},
		{2 * time.Second, time.Second},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New(%v, %v): want a panic", tt.minDelay, tt.maxDelay)
				}
			}()
			New(tt.minDelay, tt.maxDelay)
		}()
	}
}
