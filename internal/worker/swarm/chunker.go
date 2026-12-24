package swarm

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/logbatch"
)

// The defaults of a deploy's output items.
const (
	// DefaultChunkBytes is the largest piece of output that an item
	// carries.
	DefaultChunkBytes = 16 << 10
	// DefaultChunkEvery is how long output waits for more before it's
	// sent.
	DefaultChunkEvery = 250 * time.Millisecond
	// maxItemJSON bounds an item's text once it's encoded in JSON, which
	// escapes control characters into six bytes each: under the
	// protocol's 64 KiB, with room for the item's field.
	maxItemJSON = 60 << 10
)

// chunker cuts output into items: of at most size bytes, sent once they're
// full, or every period, and never cut inside a UTF-8 sequence. send blocks
// while the stream has no credits, and so do the writes, which is how a
// slow master slows the command down.
type chunker struct {
	send   func(string) error
	size   int
	mu     sync.Mutex
	buf    []byte
	err    error
	stop   chan struct{}
	done   chan struct{}
	closed bool
	// open is whether the text sent so far ends inside a line.
	open bool
}

// newChunker returns a chunker that sends with send, and flushes what it
// holds every period.
func newChunker(send func(string) error, size int, period time.Duration) *chunker {
	c := &chunker{send: send, size: size, stop: make(chan struct{}), done: make(chan struct{})}
	go c.tick(period)
	return c
}

func (c *chunker) tick(period time.Duration) {
	defer close(c.done)
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
			c.mu.Lock()
			c.flush(false)
			c.mu.Unlock()
		}
	}
}

// Write takes output, and sends the full items that it makes.
func (c *chunker) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	c.buf = append(c.buf, p...)
	for len(c.buf) >= c.size && c.err == nil {
		n := utf8Cut(c.buf, c.size)
		if n == 0 {
			n = c.size
		}
		c.emit(c.buf[:n])
		c.buf = c.buf[n:]
	}
	return len(p), c.err
}

// flush sends what the chunker holds: all of it when final, and otherwise
// up to the last whole UTF-8 sequence. The caller holds the lock.
func (c *chunker) flush(final bool) {
	if c.err != nil || len(c.buf) == 0 {
		return
	}
	n := len(c.buf)
	if !final {
		n = utf8Cut(c.buf, len(c.buf))
	}
	if n == 0 {
		return
	}
	c.emit(c.buf[:n])
	c.buf = c.buf[n:]
}

// emit sends the text, in halves when its JSON would be too large.
func (c *chunker) emit(b []byte) {
	if c.err != nil {
		return
	}
	if enc, _ := json.Marshal(string(b)); len(enc) > maxItemJSON && len(b) > 1 {
		half := utf8Cut(b, len(b)/2)
		if half == 0 {
			half = len(b) / 2
		}
		c.emit(b[:half])
		c.emit(b[half:])
		return
	}
	c.err = c.send(string(b))
	if len(b) > 0 {
		c.open = b[len(b)-1] != '\n'
	}
}

// line sends a line of the worker's own between the command's output
// (DEP-10): first what the chunker holds, then the line, on a line of its
// own.
func (c *chunker) line(text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush(true)
	if c.open {
		text = "\n" + text
	}
	c.emit([]byte(text + "\n"))
	return c.err
}

// close stops the ticker and sends the rest.
func (c *chunker) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.stop)
	c.mu.Unlock()
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush(true)
}

// utf8Cut returns the largest n, at most limit, such that b[:n] doesn't
// end inside a UTF-8 sequence.
func utf8Cut(b []byte, limit int) int {
	return logbatch.UTF8Cut(b, limit)
}
