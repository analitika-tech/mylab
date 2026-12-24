// Package ssetest gives the tests of the master's streams of server-sent
// events (api.ServeSSE) a connection to serve them on, for a synctest
// bubble: a ResponseWriter that flushes, takes write deadlines, keeps what
// each flush sends, and stalls, as a client that stops reading does, until
// it reads again.
package ssetest

import (
	"bytes"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Conn is the ResponseWriter of a stream, as the server gives it. It's
// safe for concurrent use.
type Conn struct {
	header http.Header

	mu        sync.Mutex
	status    int
	sent      http.Header     // the header, as it was when the status was written
	pending   bytes.Buffer    // written, and not flushed yet
	frames    []string        // what each flush sent
	deadline  time.Time       // the write deadline, if any
	deadlines []time.Duration // each deadline set, from the time when it was set
	stalled   chan struct{}   // closed by Resume; nil unless the Conn is stalled
}

// NewConn returns a Conn.
func NewConn() *Conn {
	return &Conn{header: http.Header{}}
}

// Header returns the response's header, until the status is written.
func (c *Conn) Header() http.Header {
	return c.header
}

// WriteHeader writes the status, the first time.
func (c *Conn) WriteHeader(status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeHeader(status)
}

// writeHeader writes the status, and the header with it, unless they're
// written already. c.mu is held.
func (c *Conn) writeHeader(status int) {
	if c.status == 0 {
		c.status, c.sent = status, c.header.Clone()
	}
}

// Write writes p, which the next flush sends, before the write deadline.
// Once the deadline has passed, it fails with os.ErrDeadlineExceeded.
// While the Conn is stalled, it waits: until Resume, and then writes p, or
// until the deadline, and then fails. A stalled write without a deadline
// waits for Resume, or forever, as on a real connection, which the synctest
// bubble reports as a deadlock.
func (c *Conn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.writeHeader(http.StatusOK)
	deadline, stalled := c.deadline, c.stalled
	if stalled == nil && (deadline.IsZero() || time.Now().Before(deadline)) {
		defer c.mu.Unlock()
		return c.pending.Write(p)
	}
	c.mu.Unlock()
	var expired <-chan time.Time // nil, which never fires, without a deadline
	if !deadline.IsZero() {
		expired = time.After(time.Until(deadline))
	}
	select {
	case <-stalled: // nil, which never fires, unless the Conn is stalled
		return c.Write(p)
	case <-expired:
		return 0, os.ErrDeadlineExceeded
	}
}

// FlushError sends what was written since the last flush, as a frame.
func (c *Conn) FlushError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeHeader(http.StatusOK)
	if c.pending.Len() > 0 {
		c.frames = append(c.frames, c.pending.String())
		c.pending.Reset()
	}
	return nil
}

// SetWriteDeadline sets the write deadline.
func (c *Conn) SetWriteDeadline(d time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = d
	c.deadlines = append(c.deadlines, time.Until(d))
	return nil
}

// Stall makes the writes wait, as when the client stops reading: until
// Resume, or until their deadline, when they fail.
func (c *Conn) Stall() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stalled == nil {
		c.stalled = make(chan struct{})
	}
}

// Resume makes the writes go on, as when the client reads again: those
// that wait for their deadline succeed.
func (c *Conn) Resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stalled != nil {
		close(c.stalled)
		c.stalled = nil
	}
}

// Status returns the response's status, or 0 before it's written.
func (c *Conn) Status() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// SentHeader returns the header that went with the status, or nil before
// it's written.
func (c *Conn) SentHeader() http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent.Clone()
}

// Body returns everything written, flushed or not, as a client that reads
// the whole response gets it: a problem's body, for a request that failed.
func (c *Conn) Body() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.frames, "") + c.pending.String()
}

// Frames returns what each flush sent, in order.
func (c *Conn) Frames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.frames)
}

// Deadlines returns the write deadlines set, in order, each from the time
// when it was set.
func (c *Conn) Deadlines() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.deadlines)
}

// Event is an event of a stream, as a client reads it.
type Event struct {
	// ID is the event's ID, or "" when it has none.
	ID string
	// Name is the event's name, such as closed.
	Name string
	// Data is the event's data.
	Data string
}

// Events returns the events sent, in order: the frames other than retry
// and the comments.
func (c *Conn) Events() []Event {
	var events []Event
	for _, f := range c.Frames() {
		var e Event
		for line := range strings.Lines(f) {
			field, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
			switch field {
			case "id":
				e.ID = value
			case "event":
				e.Name = value
			case "data":
				e.Data = value
			}
		}
		if e.Name != "" || e.Data != "" {
			events = append(events, e)
		}
	}
	return events
}
