// Package backoff computes the delays between retries: exponential backoff
// with full jitter, between a minimum and a maximum delay.
package backoff

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// Backoff computes the delay before each retry. Each delay is drawn
// uniformly between the minimum and a ceiling. The ceiling starts at the
// minimum and doubles after each delay, up to the maximum, so the delays
// spread out more the longer the failures last. With a minimum of 1s and a
// maximum of 60s, the delays are 1s, then up to 2s, up to 4s, and so on, up
// to 60s.
//
// The first delay after New or Reset is always the minimum, so that the
// first retry is quick; only later delays are jittered.
//
// A Backoff isn't safe for concurrent use. Create one with New.
type Backoff struct {
	minDelay, maxDelay time.Duration
	ceiling            time.Duration

	// int64N returns a uniform random number in [0, n). It's math/rand's:
	// jitter only spreads retries out, so it needs no cryptographic
	// randomness. Tests replace it.
	int64N func(n int64) int64
}

// New returns a Backoff whose delays lie between minDelay and maxDelay. It
// panics unless 0 < minDelay <= maxDelay, which only a programming error
// can break.
func New(minDelay, maxDelay time.Duration) *Backoff {
	if minDelay <= 0 || maxDelay < minDelay {
		panic(fmt.Sprintf("backoff: invalid delays: minimum %v, maximum %v", minDelay, maxDelay))
	}
	return &Backoff{
		minDelay: minDelay,
		maxDelay: maxDelay,
		ceiling:  minDelay,
		int64N:   rand.Int64N,
	}
}

// Next returns the delay to wait before the next retry.
func (b *Backoff) Next() time.Duration {
	// ceiling-minDelay+1 can't overflow: minDelay is at least 1.
	d := b.minDelay + time.Duration(b.int64N(int64(b.ceiling-b.minDelay)+1))
	if b.ceiling > b.maxDelay/2 {
		b.ceiling = b.maxDelay
	} else {
		b.ceiling *= 2
	}
	return d
}

// Reset starts the delays over from the minimum. Call it once an attempt
// succeeds.
func (b *Backoff) Reset() {
	b.ceiling = b.minDelay
}
