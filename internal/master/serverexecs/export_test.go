package serverexecs

import (
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/platform/redact"
)

// SetConnectLimit shortens how long s waits for a server to connect.
func SetConnectLimit(s *Service, d time.Duration) {
	s.connectLimit = d
}

// Probe writes a line of MaxLineBytes-1 bytes, then guess, to a server's
// stdout as a command's output reaches it, through set's streaming redactor
// and the 16 KiB lines, and returns how many lines the sink got before the
// line ended: 0 when the redactor held guess back, as a prefix of a value
// that set masks (#247's review).
func Probe(set *redact.Set, guess string) int {
	sink := &probeSink{}
	l := newLines(sink, servers.Target{ID: "s", Name: "s"}, "stdout")
	w := redact.NewWriter(l, set)
	_, _ = w.Write([]byte(strings.Repeat(".", MaxLineBytes-1) + guess))
	early := sink.lines
	_, _ = w.Write([]byte("\n"))
	_ = w.Close()
	l.flush()
	return early
}

// probeSink counts the lines of output that it gets.
type probeSink struct{ lines int }

func (s *probeSink) Started(Exec) error  { return nil }
func (s *probeSink) Result(Server) error { return nil }
func (s *probeSink) Ended(Exec) error    { return nil }
func (s *probeSink) Output(Output) error { s.lines++; return nil }
