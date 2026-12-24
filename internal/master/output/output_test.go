package output_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/master/output"
	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// memStore is a Store and a Reader in memory, whose appends fail from the
// chunk numbered failAt on, when it's set.
type memStore struct {
	mu        sync.Mutex
	chunks    []output.Chunk
	truncated []int64
	failAt    int64
	appends   int
}

func (m *memStore) Append(_ context.Context, c output.Chunk, truncated bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appends++
	if m.failAt > 0 && c.Seq >= m.failAt {
		return errors.New("disk full")
	}
	if want := int64(len(m.chunks)) + 1; c.Seq != want {
		return fmt.Errorf("chunk %d appended, want %d", c.Seq, want)
	}
	m.chunks = append(m.chunks, c)
	if truncated {
		m.truncated = append(m.truncated, c.Seq)
	}
	return nil
}

func (m *memStore) Chunks(_ context.Context, after int64, limit int) ([]output.Chunk, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []output.Chunk
	for _, c := range m.chunks {
		if c.Seq > after && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

// stored returns the chunks stored.
func (m *memStore) stored() []output.Chunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.chunks)
}

// text returns the stored output.
func (m *memStore) text() string {
	var b strings.Builder
	for _, c := range m.stored() {
		b.WriteString(c.Text)
	}
	return b.String()
}

// write writes each part to w, and fails the test when a write fails.
func write(t *testing.T, w *output.Writer, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if n, err := w.Write([]byte(p)); err != nil || n != len(p) {
			t.Fatalf("Write(%v) = %d, %v", p, n, err)
		}
	}
}

// cut waits for the chunker to cut what it holds, in a synctest bubble.
func cut() {
	time.Sleep(output.ChunkEvery)
	synctest.Wait()
}

// checkChunks fails the test unless every chunk is valid UTF-8 of at most
// MaxChunkBytes, numbered from 1.
func checkChunks(t *testing.T, chunks []output.Chunk) {
	t.Helper()
	for i, c := range chunks {
		if c.Seq != int64(i)+1 || !utf8.ValidString(c.Text) || len(c.Text) > output.MaxChunkBytes || c.Text == "" {
			t.Errorf("chunk %d is %d, %d bytes, valid UTF-8 %t: want %d, 1 to %d bytes of valid UTF-8", i, c.Seq,
				len(c.Text), utf8.ValidString(c.Text), i+1, output.MaxChunkBytes)
		}
	}
}

// The chunker cuts the output after a second, and at 64 KiB, never inside
// a UTF-8 sequence, and Close stores the rest.
func TestChunks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memStore{}
		w := output.NewWriter(context.Background(), nil, m, nil, nil)
		write(t, w, "PLAY [all] ", "***\n")
		time.Sleep(output.ChunkEvery - time.Millisecond)
		synctest.Wait()
		if got := m.stored(); len(got) != 0 {
			t.Fatalf("before a second, the chunks are %v; want none", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := m.stored(); len(got) != 1 || got[0].Text != "PLAY [all] ***\n" {
			t.Fatalf("after a second, the chunks are %v; want the output so far", got)
		}

		// 64 KiB of three-byte characters, and one more byte: the cut
		// keeps each character whole.
		big := strings.Repeat("€", output.MaxChunkBytes/3+1)
		write(t, w, big[:100], big[100:], "x")
		got := m.stored()
		if len(got) != 2 || len(got[1].Text) != output.MaxChunkBytes-output.MaxChunkBytes%3 {
			t.Fatalf("after 64 KiB, the chunks are %d, the last of %d bytes; want 2, the last of %d", len(got),
				len(got[len(got)-1].Text), output.MaxChunkBytes-output.MaxChunkBytes%3)
		}
		write(t, w, "tail")
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		checkChunks(t, m.stored())
		if want := "PLAY [all] ***\n" + big + "x" + "tail"; m.text() != want {
			t.Errorf("the output is %d bytes; want %d", len(m.text()), len(want))
		}
		// The timer that Close stopped stores nothing.
		n := len(m.stored())
		time.Sleep(time.Minute)
		if len(m.stored()) != n {
			t.Error("a chunk was stored after Close")
		}
		if _, err := w.Write([]byte("late")); err == nil {
			t.Error("a write after Close succeeded")
		}
	})
}

// Bytes that aren't valid UTF-8 become U+FFFD, one each, while a sequence
// split across writes stays whole.
func TestInvalidUTF8(t *testing.T) {
	m := &memStore{}
	w := output.NewWriter(context.Background(), nil, m, nil, nil)
	write(t, w, "a\xe2\x82", "\xacb", "\xffc\xc3(", "\xe2\x82")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := m.text(), "a€b�c�(��"; got != want {
		t.Errorf("the output is %v; want %v", got, want)
	}
	checkChunks(t, m.stored())
}

// The mask set masks a secret however the writes split it, and a token
// whatever the set.
func TestMasked(t *testing.T) {
	set := redact.NewSet(redact.Secret{Label: "DB_PASSWORD", Value: secret.FromString("hunter2-hunter2")})
	m := &memStore{}
	w := output.NewWriter(context.Background(), set, m, nil, nil)
	tok := "mls_" + strings.Repeat("a", 52)
	write(t, w, "ok: [vm-1] => {\"msg\": \"hunter2-", "hunter2\"} ", tok[:10], tok[10:], "\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	want := "ok: [vm-1] => {\"msg\": \"[masked:DB_PASSWORD]\"} [masked:token]\n"
	if got := m.text(); got != want {
		t.Errorf("the output is %v; want %v", got, want)
	}
}

// The stored output stops at MaxBytes, with the line that says so, once,
// and the writes go on.
func TestTruncated(t *testing.T) {
	m := &memStore{}
	w := output.NewWriter(context.Background(), nil, m, nil, nil)
	line := strings.Repeat("y", 1023) + "\n"
	for range output.MaxBytes / len(line) {
		write(t, w, line)
	}
	// Past the cap: a partial line, then more.
	write(t, w, "past the cap", "\nmore\n")
	write(t, w, strings.Repeat("z", 3*output.MaxChunkBytes))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	chunks := m.stored()
	checkChunks(t, chunks)
	text := m.text()
	want := strings.Repeat(line, output.MaxBytes/len(line)) + output.TruncatedLine + "\n"
	if text != want {
		t.Errorf("the output is %d bytes, ending %v; want %d, ending %v", len(text), text[len(text)-60:], len(want),
			want[len(want)-60:])
	}
	if last := chunks[len(chunks)-1]; !slices.Equal(m.truncated, []int64{last.Seq}) {
		t.Errorf("the chunks marked truncated are %v; want the last, %d", m.truncated, last.Seq)
	}

	// A cut inside a line gets the line on a line of its own, and the
	// head that fits.
	m = &memStore{}
	w = output.NewWriter(context.Background(), nil, m, nil, nil)
	write(t, w, strings.Repeat("€", output.MaxBytes/3+1))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	text = m.text()
	head := strings.Repeat("€", output.MaxBytes/3)
	if want := head + "\n" + output.TruncatedLine + "\n"; text != want {
		t.Errorf("the output is %d bytes, ending %v; want %d, ending %v", len(text), text[len(text)-60:], len(want),
			want[len(want)-60:])
	}
}

// When the store fails, the writer stores nothing more, says so once, and
// its writes fail.
func TestStoreFails(t *testing.T) {
	m := &memStore{failAt: 3}
	var failures []error
	w := output.NewWriter(context.Background(), nil, m, nil, func(err error) { failures = append(failures, err) })
	chunk := strings.Repeat("o", output.MaxChunkBytes)
	write(t, w, chunk, chunk)
	_, err := w.Write([]byte(chunk))
	if !errors.Is(err, output.ErrStoreFailed) {
		t.Errorf("the write of the third chunk = %v; want ErrStoreFailed", err)
	}
	if _, err := w.Write([]byte("more")); !errors.Is(err, output.ErrStoreFailed) {
		t.Errorf("a later write = %v; want ErrStoreFailed", err)
	}
	if err := w.Close(); !errors.Is(err, output.ErrStoreFailed) {
		t.Errorf("Close = %v; want ErrStoreFailed", err)
	}
	if len(failures) != 1 || !errors.Is(failures[0], output.ErrStoreFailed) {
		t.Errorf("failed got %v; want ErrStoreFailed, once", failures)
	}
	if got := len(m.stored()); got != 2 || m.appends != 3 {
		t.Errorf("%d chunks were stored, of %d appends; want 2, of 3", got, m.appends)
	}
}

// follow follows the output of the store and the stream from after, in the
// background, and returns what it sends, once it returns.
func follow(ctx context.Context, m *memStore, s *output.Stream, after int64,
	send func(output.Chunk) error,
) func() ([]output.Chunk, int64, error) {
	var (
		got  []output.Chunk
		last int64
		err  error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		last, err = output.Follow(ctx, m, s, after, func(c output.Chunk) error {
			got = append(got, c)
			if send != nil {
				return send(c)
			}
			return nil
		})
	}()
	return func() ([]output.Chunk, int64, error) {
		<-done
		return got, last, err
	}
}

// Following replays the stored chunks after the last one that the
// follower got, then sends the live ones, each once, in order, and returns
// once the stream ends.
func TestFollow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memStore{}
		s := output.NewStream()
		w := output.NewWriter(context.Background(), nil, m, s, nil)
		for i := range 5 {
			write(t, w, fmt.Sprintf("line %d\n", i+1))
			cut()
		}
		synctest.Wait()

		// One from the start, and one that resumes after the third.
		all := follow(t.Context(), m, s, 0, nil)
		resumed := follow(t.Context(), m, s, 3, nil)
		synctest.Wait()
		for i := 5; i < 10; i++ {
			write(t, w, fmt.Sprintf("line %d\n", i+1))
			cut()
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		s.End()

		want := m.stored()
		if len(want) != 10 {
			t.Fatalf("%d chunks were stored, want 10", len(want))
		}
		if got, last, err := all(); err != nil || last != 10 || !slices.Equal(got, want) {
			t.Errorf("following from the start sent %v, up to %d, %v; want %v", got, last, err, want)
		}
		if got, last, err := resumed(); err != nil || last != 10 || !slices.Equal(got, want[3:]) {
			t.Errorf("following after the third sent %v, up to %d, %v; want %v", got, last, err, want[3:])
		}

		// After the end, and without a stream, it replays.
		if got, last, err := follow(t.Context(), m, s, 8, nil)(); err != nil || last != 10 || !slices.Equal(got, want[8:]) {
			t.Errorf("following an ended stream after the eighth sent %v, up to %d, %v; want %v", got, last, err, want[8:])
		}
		if got, last, err := follow(t.Context(), m, nil, 0, nil)(); err != nil || last != 10 || !slices.Equal(got, want) {
			t.Errorf("following a complete output sent %v, up to %d, %v; want %v", got, last, err, want)
		}
		if got, last, err := follow(t.Context(), m, nil, 10, nil)(); err != nil || last != 10 || len(got) != 0 {
			t.Errorf("following a complete output after its last chunk sent %v, up to %d, %v; want none", got, last, err)
		}
	})
}

// A follower that falls behind misses live chunks, and reads them back
// from the store: it never skips one.
func TestFollowLagging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memStore{}
		s := output.NewStream()
		w := output.NewWriter(context.Background(), nil, m, s, nil)
		blocked := make(chan struct{})
		first := true
		slow := follow(t.Context(), m, s, 0, func(output.Chunk) error {
			if first {
				// It stops reading while hundreds of chunks come.
				first = false
				<-blocked
			}
			return nil
		})
		chunk := strings.Repeat("o", output.MaxChunkBytes)
		write(t, w, chunk)
		synctest.Wait()
		for range 300 {
			write(t, w, chunk)
		}
		close(blocked)
		synctest.Wait()
		write(t, w, "the end\n")
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		s.End()
		got, last, err := slow()
		if want := m.stored(); err != nil || last != 302 || !slices.Equal(got, want) {
			t.Errorf("the slow follower got %d chunks, up to %d, %v; want the %d stored", len(got), last, err, len(want))
		}
	})
}

// Following stops when its context is done, and with the error of send.
func TestFollowStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memStore{}
		s := output.NewStream()
		w := output.NewWriter(context.Background(), nil, m, s, nil)
		write(t, w, "one\n")
		cut()

		ctx, cancel := context.WithCancelCause(t.Context())
		gone := errors.New("the client went away")
		f := follow(ctx, m, s, 0, nil)
		synctest.Wait()
		cancel(gone)
		if got, last, err := f(); !errors.Is(err, gone) || last != 1 || len(got) != 1 {
			t.Errorf("following until the context is done sent %v, up to %d, %v; want one chunk, and the cause", got,
				last, err)
		}

		failed := errors.New("write failed")
		f = follow(t.Context(), m, s, 0, func(output.Chunk) error { return failed })
		if _, last, err := f(); !errors.Is(err, failed) || last != 0 {
			t.Errorf("following with a send that fails = %d, %v; want 0, its error", last, err)
		}
		_ = w.Close()
		s.End()
		s.End()
	})
}
