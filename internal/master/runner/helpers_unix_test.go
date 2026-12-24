//go:build unix

package runner

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// tempDir returns a new temporary directory, which the test may fill with
// directories that can't be listed or written: its cleanup removes them
// all the same.
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { _ = removeTree(dir) })
	return dir
}

// logs records a log as JSON lines.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// newLogs returns a log that records every level, and a logger for it.
func newLogs() (*logs, *slog.Logger) {
	l := &logs{}
	return l, slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// lines returns the lines of the log, each as its fields.
func (l *logs) lines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(l.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("invalid log line %q: %v", line, err)
		}
		lines = append(lines, fields)
	}
	return lines
}

// find returns the lines at level whose message starts with msg.
func (l *logs) find(t *testing.T, level, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range l.lines(t) {
		if line["level"] == level && strings.HasPrefix(line["msg"].(string), msg) {
			found = append(found, line)
		}
	}
	return found
}

// levels returns the levels and messages of the log's lines, a line each.
func (l *logs) levels(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, line := range l.lines(t) {
		b.WriteString(line["level"].(string) + " " + line["msg"].(string) + "\n")
	}
	return b.String()
}
