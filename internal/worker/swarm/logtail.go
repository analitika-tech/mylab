package swarm

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/logbatch"
	"github.com/analitika-tech/myLab/protocol"
)

// lineOverhead is what a held line takes besides its text: its struct, its
// task's and node's IDs, and its place in the lists.
const lineOverhead = 256

// logRead is how the worker reads a stream's lines from Docker, for its
// tail, until and follow (#257). Docker applies a tail before anything
// else: its service logs don't take until, which the worker's parser
// applies, and its containers' logs tail first too. So "the latest 5
// lines until then" would be the latest 5 lines, cut by until: none, when
// they're later. When until is set, and the stream doesn't follow or until
// has passed, the worker asks Docker for every line instead, and keeps the
// latest of each task itself, as many as the tail, in bounded memory.
type logRead struct {
	// dockerTail is Docker's tail: the request's, or "all".
	dockerTail string
	// follow is whether Docker's read follows: not once until has passed,
	// since no line that comes later is before it.
	follow bool
	// keep is the tail that the worker keeps of each task, or -1 for every
	// line, as they come.
	keep int
}

// logReadOf returns how to read the lines of a request's tail, until and
// follow, at now.
func logReadOf(tail *int, until *time.Time, follow bool, now time.Time) logRead {
	r := logRead{dockerTail: "all", follow: follow, keep: -1}
	if until != nil && !until.After(now) {
		r.follow = false
	}
	switch {
	case tail == nil:
	case until != nil && !r.follow:
		r.keep = *tail
	default:
		// Without until, or while following until a later time, every line
		// that Docker has is before until: its tail is the request's.
		r.dockerTail = fmt.Sprint(*tail)
	}
	return r
}

// tailBytes is how much of the lines a stream's tail with until holds.
func (d *Driver) tailBytes() int {
	if d.opts.LogTailBytes > 0 {
		return d.opts.LogTailBytes
	}
	return protocol.LogTailBytes
}

// flushTail passes on the lines that the tail holds, and its warning, once
// the read ended with err, and returns the stream's error: err, unless the
// read ended as it should and passing them on failed.
func flushTail(t *lineTail, b *logbatch.Batcher, err error) error {
	ferr := t.flush(b.Add)
	if w := t.warning(); ferr == nil && w != nil {
		ferr = b.Warn(*w)
	}
	if ferr != nil && (err == nil || errors.Is(err, io.EOF) || errors.Is(err, errPastUntil)) {
		return ferr
	}
	return err
}

// heldLine is a line that a lineTail holds, until a later one of its task
// takes its place.
type heldLine struct {
	line protocol.LogLine
	size int
	gone bool
}

// lineTail keeps the latest lines of each task, at most n of each, as
// Docker's tail counts them, a piece of a cut line each, and at most budget
// bytes of them in all, beyond which it leaves out the oldest of all.
type lineTail struct {
	n, budget int
	// order is the lines, held and gone, in the order that they came, from
	// start; tasks each task's held lines, oldest first.
	order []*heldLine
	start int
	tasks map[string][]*heldLine
	// bytes is what the held lines take, gone how many of order are gone,
	// and cut how many the budget left out.
	bytes, gone, cut int
}

func newLineTail(n, budget int) *lineTail {
	return &lineTail{n: n, budget: budget, tasks: map[string][]*heldLine{}}
}

// add holds the line, in place of its task's oldest beyond n, and of the
// oldest lines of all beyond the budget.
func (t *lineTail) add(l protocol.LogLine) error {
	if t.n <= 0 {
		return nil
	}
	h := &heldLine{line: l, size: len(l.Text) + lineOverhead}
	t.order = append(t.order, h)
	t.bytes += h.size
	held := append(t.tasks[l.TaskID], h)
	if len(held) > t.n {
		t.drop(held[0])
		held = held[1:]
	}
	t.tasks[l.TaskID] = held
	for t.bytes > t.budget {
		for t.order[t.start].gone {
			t.start++
		}
		// The oldest line of all is its task's oldest too.
		oldest := t.order[t.start]
		t.drop(oldest)
		t.tasks[oldest.line.TaskID] = t.tasks[oldest.line.TaskID][1:]
		t.cut++
	}
	if t.gone > len(t.order)/2 {
		t.compact()
	}
	return nil
}

// drop lets go of a held line.
func (t *lineTail) drop(h *heldLine) {
	h.gone = true
	t.bytes -= h.size
	t.gone++
}

// compact leaves out of order the lines that are gone.
func (t *lineTail) compact() {
	kept := make([]*heldLine, 0, len(t.order)-t.gone)
	for _, h := range t.order {
		if !h.gone {
			kept = append(kept, h)
		}
	}
	t.order, t.start, t.gone = kept, 0, 0
}

// flush passes the held lines on to emit, in the order that they came, and
// lets go of them.
func (t *lineTail) flush(emit func(protocol.LogLine) error) error {
	order := t.order[t.start:]
	t.order, t.start, t.gone, t.bytes = nil, 0, 0, 0
	clear(t.tasks)
	for _, h := range order {
		if h.gone {
			continue
		}
		if err := emit(h.line); err != nil {
			return err
		}
	}
	return nil
}

// warning returns the warning about the lines that the budget left out, or
// nil when it left out none.
func (t *lineTail) warning() *protocol.LogWarning {
	if t.cut == 0 {
		return nil
	}
	return &protocol.LogWarning{Tasks: []protocol.LogTask{}, Reason: protocol.LogTailTruncated, Message: fmt.Sprintf(
		"the worker holds at most %s of the latest lines before until, so it left out %d earlier lines of the tail",
		sizeText(t.budget), t.cut)}
}

// sizeText writes a size in MiB, or in bytes below one.
func sizeText(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}
