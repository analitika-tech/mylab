// Package output is the output pipeline that playbook runs and deployments
// share (DESIGN §5, §6.6). What a run's processes print goes through the
// output redactor, with the mask set that the run started with; then the
// chunker, which cuts it into chunks of valid UTF-8; then the store, which
// keeps each chunk as one unit; and then to the run's live followers.
// Following an output replays its stored chunks, then sends the live ones,
// so that a follower gets every chunk once, in order, however late it
// comes, and however slowly it reads.
//
// The package knows nothing about runs. A Store keeps the chunks wherever
// its owner keeps them, such as a playbook run's output table, and a
// Reader reads them back. A Stream hands the chunks of one output to its
// live followers as they're stored, until its owner ends it.
package output

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/platform/redact"
)

const (
	// MaxChunkBytes is the size of the largest chunk: the chunker cuts the
	// output when it has this much, or after ChunkEvery.
	MaxChunkBytes = 64 << 10
	// ChunkEvery is how long the chunker holds output before it cuts it,
	// once it has some.
	ChunkEvery = time.Second
	// MaxBytes caps the stored output. The output past it isn't stored:
	// TruncatedLine is, once.
	MaxBytes = 32 << 20
	// TruncatedLine is the line stored in place of the output past
	// MaxBytes.
	TruncatedLine = "[output truncated: 32 MiB limit]"
)

// Chunk is a part of an output: its number, from 1, and its text, which is
// valid UTF-8, of at most MaxChunkBytes. Each chunk is stored as one unit,
// and a follower gets it as one, so that a replay sends the same chunks as
// the live stream did.
type Chunk struct {
	Seq  int64
	Text string
}

// Store keeps the chunks of one output.
type Store interface {
	// Append stores the chunk, the next one: its Seq is 1 more than the
	// last one's, or 1. truncated reports that it's the line that says
	// that the output reached MaxBytes, after which nothing more of the
	// output is stored.
	Append(ctx context.Context, c Chunk, truncated bool) error
}

// Reader reads the stored chunks of one output.
type Reader interface {
	// Chunks returns up to limit of the stored chunks after the one
	// numbered after, in order.
	Chunks(ctx context.Context, after int64, limit int) ([]Chunk, error)
}

// ErrStoreFailed wraps the error of a Store that failed to store a chunk:
// the Writer stores nothing after it, and the output's owner stops whatever
// writes it, since nobody could see what it does.
var ErrStoreFailed = errors.New("output: can't store the output")

// Writer is the pipeline of one output: what's written to it is masked
// with a mask set, cut into chunks, stored, and handed to the followers of
// a stream. Close flushes what it holds. The chunks are numbered from 1.
//
// Writes from several goroutines are safe, but interleave unpredictably.
type Writer struct {
	redact *redact.Writer
	c      *chunker
}

// NewWriter returns the pipeline that masks its output with set, stores it
// in store with ctx, and hands it to the followers of stream, which may be
// nil for none. When store fails, failed, if not nil, is called once with
// the error, which wraps ErrStoreFailed, and every later write returns it.
// failed must be quick.
//
// ctx is for the store, which should go on storing the output while its
// owner cancels whatever writes it: a cancelled process's last words are
// worth keeping.
func NewWriter(ctx context.Context, set *redact.Set, store Store, stream *Stream, failed func(error)) *Writer {
	c := &chunker{ctx: ctx, store: store, stream: stream, failed: failed, every: ChunkEvery}
	return &Writer{redact: redact.NewWriter(c, set), c: c}
}

// Write masks p, and stores it in chunks: what it holds back, the start of
// what could be a secret, or of a UTF-8 sequence, waits for the next write,
// and the rest for at most ChunkEvery. It returns len(p), or the error of
// the store, once it failed.
func (w *Writer) Write(p []byte) (int, error) {
	if err := w.c.failure(); err != nil {
		return 0, err
	}
	return w.redact.Write(p)
}

// Close stores what the Writer holds, and makes it refuse later writes. It
// returns the error of the store, if it failed. Closing it again does
// nothing.
func (w *Writer) Close() error {
	err := w.redact.Close()
	if cerr := w.c.close(); cerr != nil {
		// The store's error, which err may be too.
		return cerr
	}
	return err
}

// chunker cuts the masked output into chunks, and stores them. Its methods
// are safe for concurrent use: the timer that cuts the output after
// ChunkEvery calls cut from its own goroutine.
type chunker struct {
	ctx    context.Context
	store  Store
	stream *Stream
	failed func(error)
	every  time.Duration

	mu sync.Mutex
	// buf holds the valid UTF-8 that isn't stored yet, and partial the
	// start of a UTF-8 sequence that the next write may complete.
	buf, partial []byte
	// timer cuts buf when it's been held for every.
	timer *time.Timer
	// seq is the number of the last chunk stored, and stored the bytes
	// stored. last is the last byte stored.
	seq    int64
	stored int64
	last   byte
	// truncated is set once the output reached MaxBytes: nothing more is
	// stored.
	truncated bool
	// err is the error of the store, once it failed.
	err    error
	closed bool
}

// Write takes the masked output: its valid UTF-8 as it is, and each invalid
// byte as U+FFFD. It returns an error once the store failed.
func (c *chunker) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	c.decode(p, false)
	for len(c.buf) >= MaxChunkBytes && c.err == nil {
		// buf is valid UTF-8: a character starts at its end, or at n,
		// or before it.
		n := MaxChunkBytes
		for n < len(c.buf) && !utf8.RuneStart(c.buf[n]) {
			n--
		}
		c.emit(c.buf[:n])
		c.buf = c.buf[n:]
	}
	if c.err != nil {
		return 0, c.err
	}
	if len(c.buf) > 0 && c.timer == nil {
		c.timer = time.AfterFunc(c.every, c.tick)
	}
	return len(p), nil
}

// decode appends p to buf as valid UTF-8: each byte that doesn't belong to
// a valid sequence becomes U+FFFD. The start of a sequence at the end of p
// waits in partial for the next write, unless final.
func (c *chunker) decode(p []byte, final bool) {
	in := p
	if len(c.partial) > 0 {
		// A new slice: partial is written below.
		in = append(append(make([]byte, 0, len(c.partial)+len(p)), c.partial...), p...)
		c.partial = c.partial[:0]
	}
	if utf8.Valid(in) {
		c.buf = append(c.buf, in...)
		return
	}
	for i := 0; i < len(in); {
		r, size := utf8.DecodeRune(in[i:])
		switch {
		case r != utf8.RuneError || size > 1:
			c.buf = append(c.buf, in[i:i+size]...)
		case !final && !utf8.FullRune(in[i:]):
			// The start of a sequence that the next write may complete.
			c.partial = append(c.partial, in[i:]...)
			return
		default:
			c.buf = utf8.AppendRune(c.buf, utf8.RuneError)
		}
		i += size
	}
}

// tick cuts the output that was held for every.
func (c *chunker) tick() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer = nil
	if c.closed || c.err != nil {
		return
	}
	c.cut()
}

// cut stores everything that buf holds.
func (c *chunker) cut() {
	if len(c.buf) > 0 {
		c.emit(c.buf)
		c.buf = c.buf[:0]
	}
}

// close stores what's held, the start of a sequence that never ended as
// U+FFFD, and stops the timer. It returns the error of the store, if it
// failed.
func (c *chunker) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.err
	}
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if c.err == nil {
		c.decode(nil, true)
		c.cut()
	}
	return c.err
}

// failure returns the error of the store, once it failed.
func (c *chunker) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// emit stores text, valid UTF-8 of at most MaxChunkBytes, as the next
// chunk, unless the output reached MaxBytes: then it stores the head that
// fits, and TruncatedLine, once.
func (c *chunker) emit(text []byte) {
	if c.truncated || c.err != nil {
		return
	}
	if room := MaxBytes - c.stored; int64(len(text)) > room {
		n := int(room)
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		if n > 0 {
			c.append(text[:n], false)
		}
		line := TruncatedLine + "\n"
		if c.stored > 0 && c.last != '\n' {
			line = "\n" + line
		}
		c.append([]byte(line), true)
		c.truncated = true
		return
	}
	c.append(text, false)
}

// append stores text as the next chunk, and hands it to the followers.
func (c *chunker) append(text []byte, truncated bool) {
	if c.err != nil {
		return
	}
	chunk := Chunk{Seq: c.seq + 1, Text: string(text)}
	if err := c.store.Append(c.ctx, chunk, truncated); err != nil {
		c.err = fmt.Errorf("%w: chunk %d: %w", ErrStoreFailed, chunk.Seq, err)
		if c.failed != nil {
			c.failed(c.err)
		}
		return
	}
	c.seq, c.stored, c.last = chunk.Seq, c.stored+int64(len(text)), text[len(text)-1]
	if c.stream != nil {
		c.stream.publish(chunk)
	}
}

// followerBuffer is how many chunks a follower holds that it hasn't read.
// One that holds this many misses the next ones, and reads them back from
// the store.
const followerBuffer = 64

// Stream hands the chunks of one output to its live followers, as a
// Writer stores them, until its owner ends it. Its methods are safe for
// concurrent use.
type Stream struct {
	mu        sync.Mutex
	followers map[*follower]struct{}
	// done is closed by End.
	done  chan struct{}
	ended bool
}

// NewStream returns a stream that hasn't ended.
func NewStream() *Stream {
	return &Stream{followers: map[*follower]struct{}{}, done: make(chan struct{})}
}

// End ends the stream, once the output is complete, and stored: the
// followers read the rest of it from the store, and return. Ending it
// again does nothing.
func (s *Stream) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended = true
		close(s.done)
	}
}

// publish offers the chunk to each follower. One that holds followerBuffer
// chunks misses it, and reads it back from the store.
func (s *Stream) publish(c Chunk) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for f := range s.followers {
		select {
		case f.chunks <- c:
		default:
		}
	}
}

// follow returns a follower of the chunks published from now on.
func (s *Stream) follow() *follower {
	f := &follower{s: s, chunks: make(chan Chunk, followerBuffer)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.followers[f] = struct{}{}
	return f
}

// follower is a follower of a stream.
type follower struct {
	s      *Stream
	chunks chan Chunk
}

// next returns the next chunk that the follower got, and true, or false
// once the stream ended. It waits for one until ctx is done, and then
// returns ctx's cause.
func (f *follower) next(ctx context.Context) (Chunk, bool, error) {
	select {
	case c := <-f.chunks:
		return c, true, nil
	default:
	}
	select {
	case c := <-f.chunks:
		return c, true, nil
	case <-f.s.done:
		return Chunk{}, false, nil
	case <-ctx.Done():
		return Chunk{}, false, context.Cause(ctx)
	}
}

// close stops the follower.
func (f *follower) close() {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	delete(f.s.followers, f)
}

// replayPage is how many chunks Follow reads from the store at once.
const replayPage = 64

// Follow sends the chunks of an output after the one numbered after: those
// that r reads first, then those that s hands out live, until s ends, and
// then the rest that r reads. send gets each chunk once, in order, without
// a gap: a chunk that the follower missed, as it fell behind, is read back
// from r, which has it, since a Writer stores a chunk before it hands it
// out. A nil s is an output that's complete: Follow sends what r reads.
//
// It returns the number of the last chunk sent, or after when it sent
// none, and nil once it sent the whole output. It returns early with the
// error of r or of send, or ctx's cause once ctx is done.
func Follow(ctx context.Context, r Reader, s *Stream, after int64, send func(Chunk) error) (int64, error) {
	var f *follower
	if s != nil {
		// Before the replay, so that no chunk falls between the two.
		f = s.follow()
		defer f.close()
	}
	last := after
	replay := func() error {
		for {
			chunks, err := r.Chunks(ctx, last, replayPage)
			if err != nil {
				return err
			}
			for _, c := range chunks {
				if err := send(c); err != nil {
					return err
				}
				last = c.Seq
			}
			if len(chunks) < replayPage {
				return nil
			}
		}
	}
	if err := replay(); err != nil || f == nil {
		return last, err
	}
	for {
		c, ok, err := f.next(ctx)
		switch {
		case err != nil:
			return last, err
		case !ok:
			// The stream ended: the store has the whole output.
			return last, replay()
		case c.Seq <= last:
			// Replayed already.
		case c.Seq == last+1:
			if err := send(c); err != nil {
				return last, err
			}
			last = c.Seq
		default:
			// The follower missed chunks, which the store has, and this
			// one too.
			if err := replay(); err != nil {
				return last, err
			}
		}
	}
}
