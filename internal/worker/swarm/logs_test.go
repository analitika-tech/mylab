package swarm_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/swarm"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The services whose logs the dev lab recorded (swarmtest/testdata/logs).
const (
	logrecID = "xtjxjn1y8521ox4jp0uo1o2in"
	logttyID = "uptkkp4jkafua2zq588s5d64q"
	// synthID is a service whose logs a test makes up.
	synthID = "synth00000000000000000000"
)

// logsQuerier is a querier whose engine has the recorded services and
// their logs, and the made-up service.
func logsQuerier(t *testing.T) *querier {
	t.Helper()
	return logsQuerierOn(t, swarmtest.Start(t))
}

// logsQuerierOn is logsQuerier on the engine.
func logsQuerierOn(t *testing.T, e *swarmtest.Engine) *querier {
	t.Helper()
	q := newQuerierOn(t, e)
	var services []map[string]any
	for _, f := range []string{"swarmtest/testdata/lab/services.json", "swarmtest/testdata/logs/logrec.json",
		"swarmtest/testdata/logs/logtty.json"} {
		var items []map[string]any
		readJSON(t, f, &items)
		services = append(services, items...)
	}
	services = append(services, map[string]any{"ID": synthID, "Spec": map[string]any{"Name": "synth"}})
	q.engine.SetRecorded("services", services)
	for id, f := range map[string]string{logrecID: "logrec.bin", logttyID: "logtty.bin"} {
		b, err := os.ReadFile("swarmtest/testdata/logs/" + f) //nolint:gosec // G304: a fixture.
		if err != nil {
			t.Fatal(err)
		}
		q.engine.SetLogs(id, b, false)
	}
	return q
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: a fixture.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

// frame is a multiplexed frame of Docker's: the stream, and a message of a
// task.
func frame(stream byte, task, text string) []byte {
	msg := "2026-12-08T16:45:48.431970795Z com.docker.swarm.node.id=n1,com.docker.swarm.service.id=" + synthID +
		",com.docker.swarm.task.id=" + task + " " + text
	b := make([]byte, 8, 8+len(msg))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(msg))) //nolint:gosec // G115: a test's small messages.
	return append(b, msg...)
}

// logsOf opens the service's logs, and reads them to their end.
func logsOf(ctx context.Context, q *querier, req protocol.ServiceLogsRequest) ([]protocol.LogBatch, protocol.LogsEnd, error) {
	q.t.Helper()
	st, err := mux.Open(ctx, q.master, protocol.ServiceLogs, req)
	if err != nil {
		q.t.Fatal(err)
	}
	var batches []protocol.LogBatch
	for {
		b, err := st.Recv()
		if errors.Is(err, io.EOF) {
			end, err := st.End()
			return batches, end, err
		}
		if err != nil {
			return batches, protocol.LogsEnd{}, err
		}
		batches = append(batches, b)
	}
}

func linesOf(batches []protocol.LogBatch) []protocol.LogLine {
	var out []protocol.LogLine
	for _, b := range batches {
		out = append(out, b.Lines...)
	}
	return out
}

var both = []string{protocol.StreamStdout, protocol.StreamStderr}

// A service's logs arrive in order, each line with its time, task, node
// and stream; a line of 100 KiB comes as seven pieces; the engine gets the
// request's options.
func TestLogs(t *testing.T) {
	q := logsQuerier(t)
	since, until := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
	batches, end, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{
		ServiceID: logrecID, Tail: new(50), Since: &since, Until: &until, Streams: both,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) == 0 || len(batches[0].Lines) != 0 {
		t.Fatalf("the first item isn't empty: %+v", batches)
	}
	lines := linesOf(batches)
	var got []string
	var bytes int64
	for _, l := range lines {
		bytes += int64(len(l.Text))
		text := l.Text
		if strings.HasPrefix(text, "xxx") {
			text = fmt.Sprintf("x*%d", len(text))
		}
		got = append(got, fmt.Sprintf("%s %s %t", l.Stream, text, l.Partial))
		if l.TaskID != "5gi2diwj95tbncavzamudu4id" || l.NodeID != "uunprmqb9l06eipl0fwtdbpkh" || l.TS.IsZero() {
			t.Errorf("a line is %s, of the task %s on %s, at %s", text, l.TaskID, l.NodeID, l.TS)
		}
	}
	want := []string{
		"stdout one false", "stderr two false", "stdout € unicode ünïcödé false",
		"stdout x*16384 true", "stdout x*16384 true", "stdout x*16384 true", "stdout x*16384 true",
		"stdout x*16384 true", "stdout x*16384 true", "stderr done false", "stdout x*4096 false",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the lines are\n%s", strings.Join(got, "\n"))
	}
	if end.Lines != int64(len(lines)) || end.Bytes != bytes {
		t.Errorf("the end is %+v, for %d lines of %d bytes", end, len(lines), bytes)
	}
	qs := q.engine.LogQueries()
	if len(qs) != 1 {
		t.Fatalf("the engine got %d log requests", len(qs))
	}
	// Docker takes since in Unix seconds; until, which its service logs
	// don't take, the worker applies, and the tail before it too (#257).
	if v := qs[0]; v.Has("tail") || v.Get("since") != fmt.Sprintf("%d.000000000", since.Unix()) ||
		v.Has("until") || v.Get("follow") != "" || v.Get("details") != "1" ||
		v.Get("timestamps") != "1" || v.Get("stdout") != "1" || v.Get("stderr") != "1" {
		t.Errorf("the engine got %v", v)
	}
	if _, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: logrecID, Follow: true,
		Streams: []string{protocol.StreamStderr}}); err != nil {
		t.Fatal(err)
	}
	if v := q.engine.LogQueries()[1]; v.Get("follow") != "1" || v.Has("tail") || v.Get("stdout") != "" {
		t.Errorf("the second request's options are %v", v)
	}
	// until drops the later lines.
	early := time.Date(2026, 12, 8, 16, 45, 48, 432060000, time.UTC)
	batches, _, err = logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: logrecID, Until: &early, Streams: both})
	if lines := linesOf(batches); err != nil || len(lines) != 2 || lines[1].Text != "two" {
		t.Errorf("the lines until %s are %d, %v", early, len(lines), err)
	}
}

// ownGoroutines counts the goroutines of the log streams' code.
func ownGoroutines() int {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	n := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "logbatch.(*Batcher)") || strings.Contains(g, "swarm.(*Driver).serviceLogs") ||
			strings.Contains(g, "swarm.(*logParser)") {
			n++
		}
	}
	return n
}

// A TTY service's raw stream comes as one stream, tty.
func TestLogsTTY(t *testing.T) {
	q := logsQuerier(t)
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: logttyID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	lines := linesOf(batches)
	if len(lines) != 2 || lines[0].Text != "tty line" || lines[1].Text != "tty err" || lines[0].Stream != protocol.StreamTTY ||
		lines[0].TaskID == "" {
		t.Errorf("the TTY's lines are %+v", lines)
	}
}

// A UTF-8 sequence that Docker's cut splits is whole in its piece; invalid
// bytes become U+FFFD.
func TestLogsUTF8(t *testing.T) {
	q := logsQuerier(t)
	cut := "ab€" // € is three bytes: the first piece ends with its first.
	body := append(frame(1, "t1", cut[:3]), frame(1, "t1", cut[3:]+"cd\n")...)
	body = append(body, frame(2, "t1", "bad \xff byte\n")...)
	q.engine.SetLogs(synthID, body, false)
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	lines := linesOf(batches)
	if len(lines) != 3 || lines[0].Text != "ab" || !lines[0].Partial || lines[1].Text != "€cd" || lines[1].Partial ||
		lines[2].Text != "bad � byte" {
		t.Errorf("the lines are %+v", lines)
	}
}

// A consumer that grants no credits stops the worker, which stops reading
// the engine; resuming loses nothing. The engine is on a Unix socket with a
// small send buffer, so that the kernel can't hold the 7 MB of logs that
// the worker doesn't read: over TCP, it holds most of them.
func TestLogsBackpressure(t *testing.T) {
	q := logsQuerierOn(t, swarmtest.StartUnix(t))
	var body []byte
	const n = 20000
	for i := range n {
		body = append(body, frame(1, "t1", fmt.Sprintf("line %05d %s\n", i, strings.Repeat("y", 200)))...)
	}
	q.engine.SetLogs(synthID, body, false)
	ctx := timeout(t)
	st, err := mux.Open(ctx, q.master, protocol.ServiceLogs, protocol.ServiceLogsRequest{ServiceID: synthID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	// Once the engine has the request, the worker has a second to read
	// what it would: a loaded machine may take a while to send it.
	for len(q.engine.LogQueries()) == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("the engine got no log request")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(time.Second)
	if q.engine.OpenLogs() != 1 {
		t.Fatal("the worker read all the engine's logs, though nobody took them")
	}
	var lines int
	for {
		b, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range b.Lines {
			if want := fmt.Sprintf("line %05d ", lines); !strings.HasPrefix(l.Text, want) {
				t.Fatalf("line %d is %q", lines, l.Text[:20])
			}
			lines++
		}
	}
	if end, err := st.End(); err != nil || lines != n || end.Lines != n {
		t.Errorf("%d lines arrived, and the end is %+v, %v", lines, end, err)
	}
}

// Cancelling a followed stream ends it with cancelled, closes the engine's
// request, and leaves no goroutine; the 9th stream at once is busy.
func TestLogsCancelAndBusy(t *testing.T) {
	q := logsQuerier(t)
	q.engine.SetLogs(synthID, frame(1, "t1", "hello\n"), true)
	ctx, cancel := context.WithCancel(timeout(t))
	var streams []*mux.Stream[protocol.LogBatch, protocol.LogsEnd]
	for range 8 {
		st, err := mux.Open(ctx, q.master, protocol.ServiceLogs, protocol.ServiceLogsRequest{ServiceID: synthID,
			Follow: true, Streams: both})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Recv(); err != nil {
			t.Fatal(err)
		}
		streams = append(streams, st)
	}
	_, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Follow: true, Streams: both})
	checkCode(t, "the 9th stream", err, protocol.CodeBusy)
	cancel()
	for _, st := range streams {
		for {
			if _, err := st.Recv(); err != nil {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("a cancelled stream ended with %v", err)
				}
				break
			}
		}
	}
	if !eventually(func() bool { return q.engine.OpenLogs() == 0 && ownGoroutines() == 0 }) {
		t.Fatalf("after the cancel, %d log requests are open, and %d of the streams' goroutines run",
			q.engine.OpenLogs(), ownGoroutines())
	}
}

// A node that isn't a manager answers not_manager, without asking for the
// logs; a bad ID or stream is bad_request; a service that doesn't exist,
// not_found.
func TestLogsRefusals(t *testing.T) {
	q := logsQuerier(t)
	for name, tt := range map[string]struct {
		req  protocol.ServiceLogsRequest
		code string
	}{
		"a name":     {protocol.ServiceLogsRequest{ServiceID: "logrec", Streams: both}, protocol.CodeBadRequest},
		"no stream":  {protocol.ServiceLogsRequest{ServiceID: logrecID}, protocol.CodeBadRequest},
		"a bad tail": {protocol.ServiceLogsRequest{ServiceID: logrecID, Tail: new(-1), Streams: both}, protocol.CodeBadRequest},
		"no service": {protocol.ServiceLogsRequest{ServiceID: "0000000000000000000000000", Streams: both}, protocol.CodeNotFound},
	} {
		_, _, err := logsOf(timeout(t), q, tt.req)
		checkCode(t, name, err, tt.code)
	}
	q.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: "n2"})
	_, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: logrecID, Streams: both})
	checkCode(t, "a worker node", err, protocol.CodeNotManager)
	for _, path := range q.engine.Calls() {
		if strings.HasSuffix(path, "/logs") {
			t.Errorf("the engine got %s", path)
		}
	}
}

// frameAt is frame at the time, seconds after 16:45:00 on 2026-12-08.
func frameAt(stream byte, task string, sec int, text string) []byte {
	return frameAtTime(stream, task, *at(sec), text)
}

// frameAtTime is frame at the time.
func frameAtTime(stream byte, task string, ts time.Time, text string) []byte {
	msg := ts.UTC().Format(time.RFC3339Nano) + " com.docker.swarm.node.id=n1,com.docker.swarm.service.id=" + synthID +
		",com.docker.swarm.task.id=" + task + " " + text
	b := make([]byte, 8, 8+len(msg))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(msg))) //nolint:gosec // G115: a test's small messages.
	return append(b, msg...)
}

// at is the time of frameAt's second.
func at(sec int) *time.Time {
	t := time.Date(2026, 12, 8, 16, 45, sec, 0, time.UTC)
	return &t
}

// textsOf returns each line as "<task> <text>".
func textsOf(batches []protocol.LogBatch) string {
	var out []string
	for _, l := range linesOf(batches) {
		out = append(out, l.TaskID+" "+l.Text)
	}
	return strings.Join(out, "\n")
}

// tickerLogs are two tasks' lines, a second apart, as Swarm's log broker
// may send them: t1's, from 0 to 9 s, then t2's, each "<task> <second>".
func tickerLogs() []byte {
	var body []byte
	for _, task := range []string{"t1", "t2"} {
		for sec := range 10 {
			body = append(body, frameAt(1, task, sec, fmt.Sprintf("%s %d\n", task, sec))...)
		}
	}
	return body
}

// A tail with until is the latest lines of each task before until, as
// many as the tail, as Docker's tail counts them, in the order that they
// came: the worker asks Docker for every line, and keeps them itself
// (#257). A task's later line ends nothing: t2's lines come after t1's
// last. Following, until has passed: nothing later is before it, so the
// stream doesn't follow.
func TestLogsTailUntil(t *testing.T) {
	q := logsQuerier(t)
	q.engine.SetLogs(synthID, tickerLogs(), false)
	latest := "t1 t1 3\nt1 t1 4\nt1 t1 5\nt2 t2 3\nt2 t2 4\nt2 t2 5"
	for name, tc := range map[string]struct {
		req  protocol.ServiceLogsRequest
		want string
	}{
		"a tail":           {protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(3), Until: at(5), Streams: both}, latest},
		"a tail, followed": {protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(3), Until: at(5), Follow: true, Streams: both}, latest},
		"a tail beyond all": {protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(30), Until: at(1), Streams: both},
			"t1 t1 0\nt1 t1 1\nt2 t2 0\nt2 t2 1"},
	} {
		t.Run(name, func(t *testing.T) {
			n := len(q.engine.LogQueries())
			batches, end, err := logsOf(timeout(t), q, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if got := textsOf(batches); got != tc.want || end.Lines != int64(strings.Count(tc.want, "\n")+1) {
				t.Errorf("the lines are\n%s\nend %+v; want\n%s", got, end, tc.want)
			}
			if w := warningsOf(batches); len(w) != 0 {
				t.Errorf("the warnings are %+v", w)
			}
			if v := q.engine.LogQueries()[n]; v.Has("tail") || v.Has("follow") {
				t.Errorf("the engine got %v", v)
			}
		})
	}
	// Without a tail, until keeps every task's lines before it.
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Until: at(1), Streams: both})
	if got := textsOf(batches); err != nil || got != "t1 t1 0\nt1 t1 1\nt2 t2 0\nt2 t2 1" {
		t.Errorf("the lines until 1 s are\n%s\n%v", got, err)
	}
	// A tail of 0 is no line.
	batches, end, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(0), Until: at(5),
		Streams: both})
	if err != nil || len(linesOf(batches)) != 0 || end.Lines != 0 {
		t.Errorf("a tail of 0 is %+v, %v", batches, err)
	}
}

// Following until a later time, Docker's tail is the request's, since
// every line that it has is earlier, and its stream follows; a line after
// until ends it.
func TestLogsFollowUntil(t *testing.T) {
	q := logsQuerier(t)
	later := time.Now().Add(2 * time.Hour)
	q.engine.SetLogs(synthID, append(tickerLogs(), frameAtTime(1, "t1", later, "later\n")...), true)
	until := time.Now().Add(time.Hour)
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(2), Until: &until,
		Follow: true, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	// The fake engine sends every line, whatever the tail.
	if lines := linesOf(batches); len(lines) != 20 || lines[19].Text != "t2 9" {
		t.Errorf("the lines are %+v", lines)
	}
	if v := q.engine.LogQueries()[0]; v.Get("tail") != "2" || v.Get("follow") != "1" {
		t.Errorf("the engine got %v", v)
	}
}

// The tail holds at most LogTailBytes of lines: beyond, it leaves out the
// oldest of all, and warns how many.
func TestLogsTailBudget(t *testing.T) {
	// Four lines of "t2 9", each 4 bytes and what a held line takes.
	q := newQuerierWith(t, swarmtest.Start(t), swarm.Options{LogTailBytes: 4 * (4 + 256)})
	q.engine.SetRecorded("services", []map[string]any{{"ID": synthID, "Spec": map[string]any{"Name": "synth"}}})
	q.engine.SetLogs(synthID, tickerLogs(), false)
	batches, end, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(10),
		Until: at(9), Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	if got := textsOf(batches); got != "t2 t2 6\nt2 t2 7\nt2 t2 8\nt2 t2 9" || end.Lines != 4 {
		t.Errorf("the lines are\n%s\nend %+v", got, end)
	}
	want := []protocol.LogWarning{{Tasks: []protocol.LogTask{}, Reason: protocol.LogTailTruncated,
		Message: "the worker holds at most 1040 bytes of the latest lines before until, so it left out 16 earlier lines of the tail"}}
	if w := warningsOf(batches); !reflect.DeepEqual(w, want) {
		t.Errorf("the warnings are %+v", w)
	}
}
