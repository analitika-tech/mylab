// Package ratelimit is the master's in-memory rate limiter (DESIGN §5): a
// token bucket for each key, such as a client IP address or an email
// address.
//
// A Limiter keeps the buckets of at most MaxKeys keys. To make room for a new
// key, it forgets the one used least recently, which starts again with a full
// bucket when it comes back. A flood of distinct keys costs bounded memory,
// and can only make the limiter more lenient.
//
// The API attaches limits to operations declaratively. A service keeps a
// Limiter of its own for a limit that only it can apply, such as one per
// email address.
package ratelimit

import (
	"container/list"
	"fmt"
	"sync"
	"time"
)

// MaxKeys is the number of keys that a Limiter keeps.
const MaxKeys = 100_000

// Limit is a rate: Count requests per Per for each key. The bucket holds
// Count tokens, so that many requests can also come at once, and it gains one
// every Per/Count.
type Limit struct {
	Count int
	Per   time.Duration
}

// String describes the limit, such as "20 per 1m0s".
func (l Limit) String() string {
	return fmt.Sprintf("%d per %v", l.Count, l.Per)
}

// Valid reports whether the limit allows at least one request in a positive
// time, as New requires.
func (l Limit) Valid() bool {
	return l.Count > 0 && l.Per > 0 && l.Per/time.Duration(l.Count) > 0
}

// Limiter applies a Limit to each key. It's safe for concurrent use.
type Limiter struct {
	// A token comes every interval, and a full bucket holds window's worth.
	interval, window time.Duration
	maxKeys          int

	mu      sync.Mutex
	buckets map[string]*list.Element // of *bucket
	lru     *list.List               // the most recently used first
}

// bucket is a key's bucket. Rather than a count of tokens, it keeps the time
// when it's full again: each token taken pushes that time one interval
// later. That gives the tokens at any time without counting them up.
type bucket struct {
	key  string
	full time.Time
}

// New returns a Limiter that applies limit. It panics when the limit
// doesn't allow at least one request in a positive time.
func New(limit Limit) *Limiter {
	return newLimiter(limit, MaxKeys)
}

func newLimiter(limit Limit, maxKeys int) *Limiter {
	if !limit.Valid() {
		panic(fmt.Sprintf("ratelimit: invalid limit %v", limit))
	}
	interval := limit.Per / time.Duration(limit.Count)
	return &Limiter{
		interval: interval,
		window:   interval * time.Duration(limit.Count),
		maxKeys:  maxKeys,
		buckets:  make(map[string]*list.Element),
		lru:      list.New(),
	}
}

// Allow takes a token from key's bucket. It reports whether there was one,
// and when there wasn't, how long until there is. A refused request takes
// no token.
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	return l.AllowAt(key, time.Now())
}

// AllowAt is Allow at the time now, for a caller that keeps its own clock.
func (l *Limiter) AllowAt(key string, now time.Time) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(key)
	full := b.full
	if full.Before(now) {
		full = now
	}
	full = full.Add(l.interval)
	if over := full.Sub(now) - l.window; over > 0 {
		return false, over
	}
	b.full = full
	return true, 0
}

// bucket returns key's bucket, as the most recently used one. A new bucket
// is full, and may take the place of the least recently used one.
func (l *Limiter) bucket(key string) *bucket {
	if e, ok := l.buckets[key]; ok {
		l.lru.MoveToFront(e)
		return e.Value.(*bucket)
	}
	if l.lru.Len() >= l.maxKeys {
		oldest := l.lru.Back()
		l.lru.Remove(oldest)
		delete(l.buckets, oldest.Value.(*bucket).key)
	}
	b := &bucket{key: key}
	l.buckets[key] = l.lru.PushFront(b)
	return b
}
