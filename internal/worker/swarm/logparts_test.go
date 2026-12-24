package swarm_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/swarm"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The nodes and the tasks of LOG-03's tests: the made-up service runs a
// task on each of two nodes; node2 also has a task that's still pending,
// and one that never got a node.
const (
	node1 = "n1aaaaaaaaaaaaaaaaaaaaaaa"
	node2 = "n2aaaaaaaaaaaaaaaaaaaaaaa"
	task1 = "t1aaaaaaaaaaaaaaaaaaaaaaa"
	task2 = "t2aaaaaaaaaaaaaaaaaaaaaaa"
	task3 = "t3aaaaaaaaaaaaaaaaaaaaaaa"
	task4 = "t4aaaaaaaaaaaaaaaaaaaaaaa"
	cont2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
)

// partsQuerier is logsQuerier with short limits, and the made-up
// service's tasks and nodes.
func partsQuerier(t *testing.T) *querier {
	t.Helper()
	q := newQuerierWith(t, swarmtest.Start(t), swarm.Options{LogPartTimeout: 300 * time.Millisecond,
		LogProbeTimeout: 300 * time.Millisecond})
	q.engine.SetRecorded("services", []map[string]any{{"ID": synthID, "Spec": map[string]any{"Name": "synth"}}})
	task := func(id, node, state, container string) map[string]any {
		status := map[string]any{"State": state}
		if container != "" {
			status["ContainerStatus"] = map[string]any{"ContainerID": container}
		}
		return map[string]any{"ID": id, "ServiceID": synthID, "NodeID": node, "DesiredState": "running",
			"Status": status}
	}
	q.engine.SetRecorded("tasks", []map[string]any{
		task(task1, node1, "running", ""), task(task2, node2, "running", cont2), task(task3, node2, "pending", ""),
		task(task4, "", "pending", ""),
	})
	q.engine.SetRecorded("nodes", []map[string]any{
		{"ID": node1, "Description": map[string]any{"Hostname": "vm-1"}},
		{"ID": node2, "Description": map[string]any{"Hostname": "vm-2"}},
	})
	return q
}

// systemFrame is the engine's own message in a multiplexed stream.
func systemFrame(text string) []byte {
	b := make([]byte, 8, 8+len(text))
	b[0] = 3
	binary.BigEndian.PutUint32(b[4:], uint32(len(text))) //nolint:gosec // G115: a test's small messages.
	return append(b, text...)
}

// incomplete is Docker's message for a node whose agent has no
// subscription to Swarm's log broker.
const incomplete = "Error grabbing logs: warning: incomplete log stream. some logs could not be retrieved for the " +
	"following reasons: node " + node2 + " is not available\n"

func warningsOf(batches []protocol.LogBatch) []protocol.LogWarning {
	var out []protocol.LogWarning
	for _, b := range batches {
		out = append(out, b.Warnings...)
	}
	return out
}

// Docker's message that a node isn't available is a warning about the
// node, with its hostname and the tasks of it that the stream covers, not
// a line.
func TestLogsUnavailableNode(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetLogs(synthID, append(frame(1, task1, "one\n"), systemFrame(incomplete)...), false)
	batches, end, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	lines := linesOf(batches)
	if len(lines) != 1 || lines[0].Text != "one" || end.Lines != 1 {
		t.Errorf("the lines are %+v, end %+v; want one line, one", lines, end)
	}
	w := warningsOf(batches)
	want := protocol.LogWarning{NodeID: node2, NodeHostname: "vm-2",
		Tasks:   []protocol.LogTask{{ID: task2, ContainerID: cont2}},
		Reason:  protocol.LogNodeUnavailable,
		Message: "Docker can't get the logs of node vm-2 (" + node2 + "): node " + node2 + " is not available"}
	if len(w) != 1 || !equalWarning(w[0], want) {
		t.Errorf("the warnings are %+v, want %+v", w, want)
	}
}

func equalWarning(a, b protocol.LogWarning) bool {
	return a.NodeID == b.NodeID && a.NodeHostname == b.NodeHostname && slices.Equal(a.Tasks, b.Tasks) &&
		a.Reason == b.Reason && a.Message == b.Message
}

// Another message of Docker's is a warning that names no node.
func TestLogsDockerWarning(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetLogs(synthID, systemFrame("Error grabbing logs: something else\n"), false)
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	w := warningsOf(batches)
	if len(w) != 1 || w[0].Reason != protocol.LogDockerWarning || w[0].NodeID != "" ||
		w[0].Message != "Docker: something else" || len(linesOf(batches)) != 0 {
		t.Errorf("the batches are %+v", batches)
	}
}

// A stream that doesn't follow, whose engine stops sending without ending
// it, ends after the part's timeout with what it has, and a warning about
// the node whose probe doesn't answer: node1's ends at once.
func TestLogsStalled(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetLogs(synthID, frame(1, task1, "one\n"), true)
	q.engine.SetTaskLogs(task2, nil, true)
	start := time.Now()
	batches, end, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Tail: new(10),
		Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	// It waited for the part's 300 ms, not protocol.LogPartTimeout's 20 s,
	// with room for a loaded machine (#202).
	if took := time.Since(start); took >= protocol.LogPartTimeout/2 {
		t.Errorf("the stream took %s", took)
	}
	if lines := linesOf(batches); len(lines) != 1 || end.Lines != 1 {
		t.Errorf("the lines are %+v", lines)
	}
	w := warningsOf(batches)
	if len(w) != 1 || w[0].NodeID != node2 || w[0].Reason != protocol.LogTimedOut ||
		!slices.Equal(w[0].Tasks, []protocol.LogTask{{ID: task2, ContainerID: cont2}}) ||
		!strings.Contains(w[0].Message, "vm-2") {
		t.Errorf("the warnings are %+v", w)
	}
	probes := q.engine.TaskLogQueries()
	slices.Sort(probes)
	if !slices.Equal(probes, []string{task1, task2}) {
		t.Errorf("the probes read %v, want one task of each node", probes)
	}
	if q.engine.OpenLogs() != 0 {
		t.Error("the service's logs are still open")
	}
}

// A stalled stream whose nodes all answer their probes warns that the logs
// may be incomplete, without a node.
func TestLogsStalledEveryNodeAnswers(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetLogs(synthID, frame(1, task1, "one\n"), true)
	batches, _, err := logsOf(timeout(t), q, protocol.ServiceLogsRequest{ServiceID: synthID, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	w := warningsOf(batches)
	if len(w) != 1 || w[0].NodeID != "" || w[0].Reason != protocol.LogTimedOut || len(w[0].Tasks) != 0 ||
		!strings.Contains(w[0].Message, "may be incomplete") {
		t.Errorf("the warnings are %+v", w)
	}
}

// A followed stream probes its nodes beside the stream: a node that Docker
// can't reach is a warning, while the lines go on.
func TestLogsFollowProbe(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetLogs(synthID, frame(1, task1, "one\n"), true)
	q.engine.SetTaskLogs(task2, systemFrame(incomplete), false)
	ctx, cancel := context.WithCancel(timeout(t))
	defer cancel()
	st, err := mux.Open(ctx, q.master, protocol.ServiceLogs, protocol.ServiceLogsRequest{ServiceID: synthID,
		Follow: true, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	var lines []protocol.LogLine
	var warnings []protocol.LogWarning
	for len(lines) == 0 || len(warnings) == 0 {
		b, err := st.Recv()
		if err != nil {
			t.Fatalf("the stream ended with %v, after %+v and %+v", err, lines, warnings)
		}
		lines, warnings = append(lines, b.Lines...), append(warnings, b.Warnings...)
	}
	if warnings[0].NodeID != node2 || warnings[0].Reason != protocol.LogNodeUnavailable ||
		len(warnings[0].Tasks) != 2 {
		// A followed stream covers node2's pending task too.
		t.Errorf("the warnings are %+v", warnings)
	}
	cancel()
	for {
		if _, err := st.Recv(); err != nil {
			break
		}
	}
}

// taskLogsOf reads a task's logs to their end.
func taskLogsOf(ctx context.Context, q *querier, req protocol.TaskLogsRequest) ([]protocol.LogBatch, protocol.LogsEnd,
	error) {
	q.t.Helper()
	st, err := mux.Open(ctx, q.master, protocol.TaskLogs, req)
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

// containerFrame is a frame of a container's own logs: its time and its
// text, without Swarm's details.
func containerFrame(stream byte, text string) []byte {
	msg := "2026-12-08T16:45:48.431970795Z " + text
	b := make([]byte, 8, 8+len(msg))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(msg))) //nolint:gosec // G115: a test's small messages.
	return append(b, msg...)
}

// A task's logs come from its container on this engine, each line with the
// task's and this node's IDs; the engine gets the request's options.
func TestTaskLogs(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: node2})
	q.engine.AddContainer(swarmtest.Container{ID: cont2, TaskID: task2,
		Logs: append(containerFrame(1, "out\n"), containerFrame(2, "err\n")...)})
	since := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	batches, end, err := taskLogsOf(timeout(t), q, protocol.TaskLogsRequest{TaskID: task2, ContainerID: cont2,
		Tail: new(5), Since: &since, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	lines := linesOf(batches)
	want := []protocol.LogLine{
		{TS: time.Date(2026, 12, 8, 16, 45, 48, 431970795, time.UTC), Stream: protocol.StreamStdout, TaskID: task2,
			NodeID: node2, Text: "out"},
		{TS: time.Date(2026, 12, 8, 16, 45, 48, 431970795, time.UTC), Stream: protocol.StreamStderr, TaskID: task2,
			NodeID: node2, Text: "err"},
	}
	if !slices.Equal(lines, want) || end.Lines != 2 {
		t.Errorf("the lines are %+v, end %+v; want %+v", lines, end, want)
	}
	queries := q.engine.LogQueries()
	if len(queries) != 1 || queries[0].Get("tail") != "5" || queries[0].Get("since") == "" ||
		queries[0].Get("timestamps") != "1" {
		t.Errorf("the engine got %v", queries)
	}
}

// A task's tail with until is its latest lines before until, which the
// worker keeps, having asked the engine for every line (#257).
func TestTaskLogsTailUntil(t *testing.T) {
	q := partsQuerier(t)
	q.engine.SetSwarm(swarmtest.Swarm{State: "active", NodeID: node2})
	var logs []byte
	for sec := range 10 {
		msg := at(sec).Format(time.RFC3339Nano) + fmt.Sprintf(" line %d\n", sec)
		b := make([]byte, 8, 8+len(msg))
		b[0] = 1
		binary.BigEndian.PutUint32(b[4:], uint32(len(msg))) //nolint:gosec // G115: a test's small messages.
		logs = append(logs, append(b, msg...)...)
	}
	q.engine.AddContainer(swarmtest.Container{ID: cont2, TaskID: task2, Logs: logs})
	batches, end, err := taskLogsOf(timeout(t), q, protocol.TaskLogsRequest{TaskID: task2, ContainerID: cont2,
		Tail: new(3), Until: at(5), Follow: true, Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	if got := textsOf(batches); got != task2+" line 3\n"+task2+" line 4\n"+task2+" line 5" || end.Lines != 3 {
		t.Errorf("the lines are\n%s\nend %+v", got, end)
	}
	if v := q.engine.LogQueries(); len(v) != 1 || v[0].Has("tail") || v[0].Has("follow") {
		t.Errorf("the engine got %v", v)
	}
}

// A TTY container's raw logs are the tty stream.
func TestTaskLogsTTY(t *testing.T) {
	q := partsQuerier(t)
	q.engine.AddContainer(swarmtest.Container{ID: cont2, TaskID: task2, TTY: true,
		Logs: []byte("2026-12-08T16:45:48.431970795Z raw\n")})
	batches, _, err := taskLogsOf(timeout(t), q, protocol.TaskLogsRequest{TaskID: task2, ContainerID: cont2,
		Streams: both})
	if err != nil {
		t.Fatal(err)
	}
	if lines := linesOf(batches); len(lines) != 1 || lines[0].Stream != protocol.StreamTTY || lines[0].Text != "raw" {
		t.Errorf("the lines are %+v", lines)
	}
}

// A container that isn't the task's is not_found; bad IDs are bad_request;
// a container whose logs the engine doesn't end, for a read that doesn't
// follow, is deadline_exceeded after the part's timeout.
func TestTaskLogsRefused(t *testing.T) {
	q := partsQuerier(t)
	q.engine.AddContainer(swarmtest.Container{ID: cont2, TaskID: task1})
	other := strings.Repeat("d", 64)
	q.engine.AddContainer(swarmtest.Container{ID: other, TaskID: task2, HoldLogs: true})
	for name, tc := range map[string]struct {
		req  protocol.TaskLogsRequest
		code string
	}{
		"another task's": {protocol.TaskLogsRequest{TaskID: task2, ContainerID: cont2, Streams: both}, protocol.CodeNotFound},
		"no container": {protocol.TaskLogsRequest{TaskID: task2, ContainerID: strings.Repeat("e", 64), Streams: both},
			protocol.CodeNotFound},
		"a prefix":   {protocol.TaskLogsRequest{TaskID: task2, ContainerID: "c2c2", Streams: both}, protocol.CodeBadRequest},
		"a bad task": {protocol.TaskLogsRequest{TaskID: "t2", ContainerID: cont2, Streams: both}, protocol.CodeBadRequest},
		"no stream":  {protocol.TaskLogsRequest{TaskID: task2, ContainerID: cont2}, protocol.CodeBadRequest},
		"held":       {protocol.TaskLogsRequest{TaskID: task2, ContainerID: other, Streams: both}, protocol.CodeDeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := taskLogsOf(timeout(t), q, tc.req)
			if !errors.Is(err, &protocol.Error{Code: tc.code}) {
				t.Errorf("the error is %v, want %s", err, tc.code)
			}
		})
	}
}
