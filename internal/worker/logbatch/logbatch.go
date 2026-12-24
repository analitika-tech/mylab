// Package logbatch is how a driver streams log lines (LOG-01): lines cut
// into pieces of at most 16 KiB, batched into items, and paced, the same for
// every driver, so that the Swarm driver's swarm.service_logs and the
// Kubernetes driver's k8s.logs (K8S-03) have the same limits and frames.
package logbatch

import (
	"encoding/json"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/protocol"
)

// The log streams' limits (LOG-01).
const (
	// MaxStreams is how many log streams a driver runs at once.
	MaxStreams = 8
	// PieceBytes is the largest piece of a line: a longer one is cut.
	PieceBytes = 16 << 10
	// pieceJSON bounds a piece once JSON escapes it.
	pieceJSON = 48 << 10
	// BatchBytes is an item's text, once it's sent.
	BatchBytes = 32 << 10
	// batchJSON bounds an item, encoded, under the protocol's 64 KiB.
	batchJSON = 60 << 10
	// BatchEvery is how long an item's first line waits for others.
	BatchEvery = 200 * time.Millisecond
	// Rate is a stream's pace, in bytes of text per second.
	Rate = 2 << 20
)

// UTF8Cut returns the largest n, at most limit, such that b[:n] doesn't
// end inside a UTF-8 sequence: invalid bytes count as whole.
func UTF8Cut(b []byte, limit int) int {
	limit = min(limit, len(b))
	for i := limit - 1; i >= 0 && i > limit-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:limit]) {
				return limit
			}
			return i
		}
	}
	return limit
}

// CutLine cuts a line into pieces of at most PieceBytes, and at most
// pieceJSON once JSON escapes them, never inside a UTF-8 sequence.
func CutLine(s string) []string {
	if len(s) <= PieceBytes && jsonLen(s) <= pieceJSON {
		return []string{s}
	}
	var out []string
	for len(s) > 0 {
		n := UTF8Cut([]byte(s), min(len(s), PieceBytes))
		for n > 1 && jsonLen(s[:n]) > pieceJSON {
			n = UTF8Cut([]byte(s), n/2)
		}
		if n == 0 {
			n = min(len(s), utf8.UTFMax)
		}
		out = append(out, s[:n])
		s = s[n:]
	}
	return out
}

func jsonLen(s string) int {
	b, _ := json.Marshal(s)
	return len(b)
}

// Batcher batches lines into items: of at most BatchBytes of text, or what
// came in BatchEvery since its first line, and within the protocol's
// payload limit. It paces a stream at Rate. Its sends block at zero
// credits, and so do its adds: the reader then stops reading its source.
type Batcher struct {
	send  func(protocol.LogBatch) error
	start time.Time

	mu      sync.Mutex
	batch   []protocol.LogLine
	size    int
	json    int
	first   time.Time
	lines   int64
	bytes   int64
	err     error
	done    chan struct{}
	stopped sync.Once
}

// New returns a Batcher that sends its items with send. Flush or Stop
// stops it.
func New(send func(protocol.LogBatch) error) *Batcher {
	b := &Batcher{send: send, start: time.Now(), done: make(chan struct{})}
	go b.tick()
	return b
}

func (b *Batcher) tick() {
	t := time.NewTicker(BatchEvery / 4)
	defer t.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-t.C:
			b.mu.Lock()
			if len(b.batch) > 0 && time.Since(b.first) >= BatchEvery {
				b.sendLocked()
			}
			b.mu.Unlock()
		}
	}
}

// Stop stops the Batcher's timer, without sending what it holds.
func (b *Batcher) Stop() {
	b.stopped.Do(func() { close(b.done) })
}

// Add adds a line, and sends the batch once it's full.
func (b *Batcher) Add(l protocol.LogLine) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	n, _ := json.Marshal(l)
	if len(b.batch) > 0 && (b.size+len(l.Text) > BatchBytes || b.json+len(n)+1 > batchJSON) {
		b.sendLocked()
	}
	if len(b.batch) == 0 {
		b.first = time.Now()
	}
	b.batch = append(b.batch, l)
	b.size += len(l.Text)
	b.json += len(n) + 1
	if b.size >= BatchBytes {
		b.sendLocked()
	}
	return b.err
}

// Flush stops the Batcher, and sends what it holds.
func (b *Batcher) Flush() error {
	b.Stop()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.batch) > 0 {
		b.sendLocked()
	}
	return b.err
}

// Warn sends the warnings about a part of the logs that the stream
// doesn't have (LOG-03), in a batch of their own, after the lines that it
// holds, as the master shows them in the stream's order.
func (b *Batcher) Warn(w protocol.LogWarning) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.batch) > 0 {
		b.sendLocked()
	}
	if b.err != nil {
		return b.err
	}
	b.err = b.send(protocol.LogBatch{Lines: []protocol.LogLine{}, Warnings: []protocol.LogWarning{w}})
	return b.err
}

// Totals returns the lines and the bytes of text that the Batcher sent.
func (b *Batcher) Totals() protocol.LogsEnd {
	b.mu.Lock()
	defer b.mu.Unlock()
	return protocol.LogsEnd{Lines: b.lines, Bytes: b.bytes}
}

// sendLocked paces the stream, and sends the batch. The caller holds the
// lock.
func (b *Batcher) sendLocked() {
	if b.err != nil {
		return
	}
	// The pace: what was sent may take as long as Rate allows.
	if ahead := time.Duration(float64(b.bytes+int64(b.size))/Rate*float64(time.Second)) - time.Since(b.start); ahead > 0 {
		time.Sleep(ahead)
	}
	b.err = b.send(protocol.LogBatch{Lines: b.batch})
	b.lines += int64(len(b.batch))
	b.bytes += int64(b.size)
	b.batch, b.size, b.json = nil, 0, 0
}
