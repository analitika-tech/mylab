package swarm

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/protocol"
)

// Docker's tail and follow, and the worker's tail, for each request's
// tail, until and follow (#257).
func TestLogReadOf(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	for _, tc := range []struct {
		name   string
		tail   *int
		until  *time.Time
		follow bool
		want   logRead
	}{
		{"all", nil, nil, false, logRead{"all", false, -1}},
		{"a tail", new(5), nil, false, logRead{"5", false, -1}},
		{"a tail, followed", new(5), nil, true, logRead{"5", true, -1}},
		{"until", nil, &past, false, logRead{"all", false, -1}},
		{"until, followed", nil, &past, true, logRead{"all", false, -1}},
		{"a tail until", new(5), &past, false, logRead{"all", false, 5}},
		{"a tail until now", new(5), &now, true, logRead{"all", false, 5}},
		{"a tail until, followed", new(5), &past, true, logRead{"all", false, 5}},
		{"a tail until later", new(5), &future, false, logRead{"all", false, 5}},
		{"a tail until later, followed", new(5), &future, true, logRead{"5", true, -1}},
	} {
		if got := logReadOf(tc.tail, tc.until, tc.follow, now); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// line is a task's line, with its text.
func line(task, text string) protocol.LogLine {
	return protocol.LogLine{TaskID: task, Text: text}
}

// held returns what the tail passes on, "<task>:<text>" each.
func held(t *testing.T, lt *lineTail) string {
	t.Helper()
	var out []string
	if err := lt.flush(func(l protocol.LogLine) error {
		out = append(out, l.TaskID+":"+l.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " ")
}

// The tail keeps each task's latest lines, and leaves out the oldest of
// all beyond its budget, in the order that they came; its lists stay
// within twice what it holds.
func TestLineTail(t *testing.T) {
	lt := newLineTail(2, 1<<20)
	for _, l := range []protocol.LogLine{line("a", "1"), line("b", "1"), line("a", "2"), line("c", "1"),
		line("a", "3"), line("b", "2"), line("b", "3"), line("c", "2")} {
		_ = lt.add(l)
	}
	if got := held(t, lt); got != "a:2 c:1 a:3 b:2 b:3 c:2" || lt.warning() != nil {
		t.Errorf("the tail holds %s, and warns %v", got, lt.warning())
	}
	// Room for three lines of a byte each.
	lt = newLineTail(2, 3*(1+lineOverhead))
	for _, l := range []protocol.LogLine{line("a", "1"), line("b", "1"), line("a", "2"), line("a", "3"),
		line("b", "2"), line("c", "1")} {
		_ = lt.add(l)
	}
	if got := held(t, lt); got != "a:3 b:2 c:1" || lt.warning() == nil || lt.cut != 2 {
		t.Errorf("the budget's tail holds %s, cut %d", got, lt.cut)
	}
	lt = newLineTail(3, 100*(10+lineOverhead))
	for i := range 100000 {
		_ = lt.add(line(fmt.Sprint("t", i%7), fmt.Sprintf("%010d", i)))
		if len(lt.order) > 2*21+1 || lt.bytes > lt.budget {
			t.Fatalf("after %d lines, the tail lists %d lines, and holds %d bytes", i+1, len(lt.order), lt.bytes)
		}
	}
	var want []string
	for i := 100000 - 21; i < 100000; i++ {
		want = append(want, fmt.Sprintf("t%d:%010d", i%7, i))
	}
	if got := held(t, lt); got != strings.Join(want, " ") {
		t.Errorf("the tail holds %s", got)
	}
}
