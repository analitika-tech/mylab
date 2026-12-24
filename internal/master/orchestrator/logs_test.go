package orchestrator_test

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

const (
	dbPassword = "correct horse battery staple" //nolint:gosec // G101: a test's value.
	// privateKey is a made-up key, of the shape that masking knows.
	privateKey = "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW\n" +
		"QyNTUxOQAAACBvK4mJ2l3pYxQ0O1fN9Tk6g9Tq3a5n0cX8kL2pZr7bWQAAAJgH8vXbB/L1\n" +
		"-----END OPENSSH PRIVATE KEY-----\n" //nolint:gosec // G101: a made-up key.
)

// logging is a worker whose logs are the lines, after the started item.
func logging(id, serverID string, lines []protocol.LogLine, before error) *fakeWorker {
	w := worker(id, serverID, succeed)
	w.serves = append(w.serves, protocol.CmdSwarmServiceLogs)
	w.logs = func(_ context.Context, _ protocol.ServiceLogsRequest, items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
		if before != nil {
			return protocol.LogsEnd{}, before
		}
		if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
			return protocol.LogsEnd{}, err
		}
		if err := items.Send(protocol.LogBatch{Lines: lines}); err != nil {
			return protocol.LogsEnd{}, err
		}
		return protocol.LogsEnd{Lines: int64(len(lines))}, nil
	}
	return w
}

func maskSet() *redact.Set {
	return redact.NewSet(
		redact.Secret{Label: "DB_PASSWORD", Value: secret.FromString(dbPassword)},
		redact.Secret{Label: "ssh_key", Value: secret.FromString(privateKey)},
	)
}

// The lines that reach the logs' consumer are masked: a whole line, a
// value across the cut of a line's pieces, every line of a printed private
// key, and a value in base64, as a Basic auth header has it, across a cut.
func TestLogsMasked(t *testing.T) {
	line := func(text string, partial bool) protocol.LogLine {
		return protocol.LogLine{Stream: "stdout", TaskID: "t1", Text: text, Partial: partial}
	}
	lines := []protocol.LogLine{
		line("the password is "+dbPassword, false),
		line("cut: correct horse ba", true),
		{Stream: "stderr", TaskID: "t1", Text: "another stream between the pieces"},
		line("ttery staple, and the rest", false),
	}
	for _, l := range strings.Split(strings.TrimSuffix(privateKey, "\n"), "\n") {
		lines = append(lines, line(l, false))
	}
	basic := base64.StdEncoding.EncodeToString([]byte("app:" + dbPassword))
	lines = append(lines, line("Authorization: Basic "+basic[:12], true), line(basic[12:], false))
	s, _ := cluster(t, logging("w1", "s1", lines, nil))
	var got []orchestrator.LogLine
	started := false
	totals, err := s.Logs(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44", orchestrator.LogOptions{Streams: []string{"stdout"}},
		maskSet(), func() { started = true }, func(l []orchestrator.LogLine) error {
			got = append(got, l...)
			return nil
		})
	if err != nil || !started || totals.Lines != int64(len(lines)) {
		t.Fatalf("Logs = %+v, %v, started %t", totals, err, started)
	}
	var all strings.Builder
	for _, l := range got {
		all.WriteString(l.Text + "\n")
	}
	text := all.String()
	if strings.Contains(text, "horse") || strings.Contains(text, "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ") ||
		strings.Contains(text, "QyNTUxOQAAACBvK4mJ2l3pYxQ0O1fN9Tk6g9Tq3a5n0cX8kL2pZr7bWQ") {
		t.Errorf("the lines aren't masked:\n%s", text)
	}
	if got[0].Text != "the password is [masked:DB_PASSWORD]" ||
		got[1].Text+got[3].Text != "cut: [masked:DB_PASSWORD], and the rest" || got[2].Stream != "stderr" ||
		got[5].Text != "[masked:ssh_key]" || got[6].Text != "[masked:ssh_key]" ||
		got[len(got)-2].Text+got[len(got)-1].Text != "Authorization: Basic "+basic[:6]+"[masked:DB_PASSWORD]" {
		t.Errorf("the lines are %q", text)
	}
}

// A stream is retried only before its first item; a bad ID asks no
// worker.
func TestLogsRetry(t *testing.T) {
	ok := []protocol.LogLine{{Stream: "stdout", TaskID: "t1", Text: "hello"}}
	busy := protocol.Errorf(protocol.CodeBusy, "the worker streams 8 logs already")
	s, _ := cluster(t, logging("w1", "s1", nil, busy), logging("w2", "s2", ok, nil))
	var got []orchestrator.LogLine
	if _, err := s.Logs(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44", orchestrator.LogOptions{}, maskSet(), nil,
		func(l []orchestrator.LogLine) error { got = append(got, l...); return nil }); err != nil || len(got) != 1 {
		t.Errorf("after a busy worker, Logs = %v, %+v", err, got)
	}
	if _, err := s.Logs(t.Context(), "p", "rec_web", orchestrator.LogOptions{}, maskSet(), nil,
		func([]orchestrator.LogLine) error { return nil }); apperrCode(err) != "service_not_found" {
		t.Errorf("a service's name = %v", err)
	}
	gone := protocol.Errorf(protocol.CodeNotFound, "no service has the ID")
	s, _ = cluster(t, logging("w1", "s1", nil, gone))
	if _, err := s.Logs(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44", orchestrator.LogOptions{}, maskSet(), nil,
		func([]orchestrator.LogLine) error { return nil }); apperrCode(err) != "service_not_found" {
		t.Errorf("a service that the cluster doesn't have = %v", err)
	}
}

// A worker's warning reaches the consumer as a line without text, its
// message masked; a task's logs come from the worker named, through
// swarm.task_logs, and a worker that doesn't serve it is
// worker_unavailable (LOG-03).
func TestLogsWarningAndTaskLogs(t *testing.T) {
	w := worker("w1", "s1", succeed)
	w.serves = append(w.serves, protocol.CmdSwarmServiceLogs, protocol.CmdSwarmTaskLogs)
	w.logs = func(_ context.Context, _ protocol.ServiceLogsRequest, items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
		if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
			return protocol.LogsEnd{}, err
		}
		err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}, Warnings: []protocol.LogWarning{{
			NodeID: "n2", NodeHostname: "vm-2", Tasks: []protocol.LogTask{{ID: "t2", ContainerID: "c2"}},
			Reason: protocol.LogTimedOut, Message: "about " + dbPassword,
		}}})
		return protocol.LogsEnd{}, err
	}
	var taskReq protocol.TaskLogsRequest
	w.extra = func(m *mux.Mux) {
		mux.HandleStream(m, protocol.TaskLogs, func(_ context.Context, req protocol.TaskLogsRequest,
			items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
			taskReq = req
			if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
				return protocol.LogsEnd{}, err
			}
			err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{{Stream: "stdout", TaskID: "t2", NodeID: "n2",
				Text: "hello " + dbPassword}}})
			return protocol.LogsEnd{Lines: 1}, err
		})
	}
	s, _ := cluster(t, w, worker("w2", "s2", succeed))
	var got []orchestrator.LogLine
	collect := func(l []orchestrator.LogLine) error { got = append(got, l...); return nil }
	if _, err := s.Logs(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44", orchestrator.LogOptions{}, maskSet(), nil,
		collect); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Warning == nil || got[0].Warning.Message != "about [masked:DB_PASSWORD]" ||
		got[0].Warning.Reason != protocol.LogTimedOut || len(got[0].Warning.Tasks) != 1 ||
		got[0].Warning.Tasks[0] != (orchestrator.LogTask{ID: "t2", ContainerID: "c2"}) || got[0].Text != "" {
		t.Errorf("the lines are %+v", got)
	}
	got = nil
	tail := 5
	opts := orchestrator.TaskLogOptions{TaskID: "t2", ContainerID: "c2", LogOptions: orchestrator.LogOptions{Tail: &tail,
		Streams: []string{"stdout"}}}
	if _, err := s.TaskLogs(t.Context(), "w1", opts, maskSet(), collect); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "hello [masked:DB_PASSWORD]" || taskReq.TaskID != "t2" ||
		taskReq.ContainerID != "c2" || taskReq.Tail == nil || *taskReq.Tail != 5 {
		t.Errorf("the task's lines are %+v, of %+v", got, taskReq)
	}
	if _, err := s.TaskLogs(t.Context(), "w2", opts, maskSet(), collect); apperrCode(err) != "worker_unavailable" {
		t.Errorf("a worker without swarm.task_logs = %v", err)
	}
}
