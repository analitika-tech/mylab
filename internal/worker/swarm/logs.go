package swarm

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/logbatch"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// MaxLogStreams is how many log streams a worker runs at once (LOG-01).
const MaxLogStreams = logbatch.MaxStreams

// logsCommands are swarm.service_logs and swarm.task_logs (LOG-03).
func (d *Driver) logsCommands() []driver.Command {
	return []driver.Command{
		{Name: protocol.CmdSwarmServiceLogs, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.ServiceLogs, d.serviceLogs)
		}},
		{Name: protocol.CmdSwarmTaskLogs, Register: func(m *mux.Mux) {
			mux.HandleStream(m, protocol.TaskLogs, d.taskLogs)
		}},
	}
}

// serviceLogs serves swarm.service_logs: on a manager, for a service that
// exists, it streams the lines of Docker's service logs, with their
// timestamps, tasks and nodes, batched, paced, and as fast as the master
// takes them: at zero credits, it stops reading Docker. It neither stores
// nor logs a line.
//
// It warns about the parts that it doesn't have (LOG-03): the nodes that
// Docker's own message says it can't reach, and, for a stream that doesn't
// follow, those whose parts don't come. Docker ends such a stream only once
// every node's agent has sent its part, so one that sends nothing for
// LogPartTimeout, while the worker waits for nothing else, ends, after a
// probe of the nodes names those that don't answer. A followed stream
// probes them once, beside the stream.
func (d *Driver) serviceLogs(ctx context.Context, req protocol.ServiceLogsRequest,
	items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	if _, err := d.managerInfo(ctx); err != nil {
		return protocol.LogsEnd{}, err
	}
	stdout, stderr, err := logStreamsOf(req.Streams)
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if req.Tail != nil && *req.Tail < 0 {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest, "the tail is negative")
	}
	s, err := d.inspectService(ctx, req.ServiceID)
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if n := d.logStreams.Add(1); n > MaxLogStreams {
		d.logStreams.Add(-1)
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker streams %d logs already", MaxLogStreams)
	}
	defer d.logStreams.Add(-1)
	start := time.Now()
	defer func() { d.opts.Log.Debug("served a log stream", "duration", time.Since(start).String()) }()

	read := logReadOf(req.Tail, req.Until, req.Follow, time.Now())
	opts := client.ServiceLogsOptions{ShowStdout: stdout, ShowStderr: stderr, Timestamps: true, Details: true,
		Follow: read.follow, Tail: read.dockerTail}
	if req.Since != nil {
		opts.Since = req.Since.UTC().Format(time.RFC3339Nano)
	}

	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	rc, err := d.docker.ServiceLogs(rctx, s.ID, opts)
	if err != nil {
		if ctx.Err() != nil {
			return protocol.LogsEnd{}, ctx.Err()
		}
		return protocol.LogsEnd{}, dockerError(err)
	}
	defer func() { _ = rc.Close() }()
	// The checks passed: the master knows that the stream started.
	if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
		return protocol.LogsEnd{}, err
	}

	b := logbatch.New(func(batch protocol.LogBatch) error { return items.Send(batch) })
	defer b.Stop()
	parts := newLogParts(d, s.ID, read.follow, b.Warn)
	// The lines of several tasks don't come in the order of their times: a
	// task's line after until ends only a followed stream, whose lines
	// come as they're written.
	p := &logParser{carry: map[string][]byte{}, emit: b.Add, until: req.Until, untilEnds: read.follow,
		warn: func(msg string) error { return parts.dockerWarning(ctx, msg) }}
	var tail *lineTail
	if read.keep >= 0 {
		tail = newLineTail(read.keep, d.tailBytes())
		p.emit = tail.add
	}
	var r io.Reader = rc
	var stalled atomic.Bool
	if read.follow {
		probed := make(chan struct{})
		go func() {
			defer close(probed)
			if _, err := parts.probe(rctx); err != nil && rctx.Err() == nil {
				d.opts.Log.Debug("couldn't probe the nodes of a log stream", "error", err.Error())
			}
		}()
		defer func() { rcancel(); <-probed }()
	} else {
		r = &idleReader{r: rc, after: d.partTimeout(), stalled: func() { stalled.Store(true); rcancel() }}
	}
	tty := s.Spec.TaskTemplate.ContainerSpec != nil && s.Spec.TaskTemplate.ContainerSpec.TTY
	if tty {
		err = p.readRaw(r)
	} else {
		err = p.readFrames(r)
	}
	if stalled.Load() && ctx.Err() == nil {
		// Docker stopped sending without ending: the nodes that don't
		// answer are named, and the stream ends with what it has.
		err = parts.stalled(ctx, d.partTimeout())
	}
	if tail != nil && ctx.Err() == nil {
		err = flushTail(tail, b, err)
	}
	if ferr := b.Flush(); err == nil {
		err = ferr
	}
	if ctx.Err() != nil {
		return protocol.LogsEnd{}, ctx.Err()
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, errPastUntil) {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeDockerError, "the service's logs: %v", err)
	}
	return b.Totals(), nil
}

// logStreamsOf returns which streams the request wants: stdout, stderr or
// both, at least one.
func logStreamsOf(streams []string) (bool, bool, error) {
	var stdout, stderr bool
	for _, s := range streams {
		switch s {
		case protocol.StreamStdout:
			stdout = true
		case protocol.StreamStderr:
			stderr = true
		default:
			return false, false, protocol.Errorf(protocol.CodeBadRequest, "the stream %q isn't stdout or stderr", s)
		}
	}
	if !stdout && !stderr {
		return false, false, protocol.Errorf(protocol.CodeBadRequest, "no stream: ask for stdout, stderr or both")
	}
	return stdout, stderr, nil
}

// logParser turns Docker's log messages into lines.
type logParser struct {
	// carry holds a partial message's last bytes that don't end a UTF-8
	// sequence, by task and stream, for its next piece.
	carry map[string][]byte
	emit  func(protocol.LogLine) error
	// warn gets Docker's message about the logs that it couldn't get
	// (LOG-03), which is no line; nil drops it.
	warn func(string) error
	// until, when set, drops the lines after it: Docker's service logs
	// don't take it, as its containers' do. untilEnds ends the stream at
	// the first later line, for lines that come in the order of their
	// times: a container's, or a followed stream's.
	until     *time.Time
	untilEnds bool
	// plain is a container's logs, whose messages have no details: task
	// and node are every line's, empty for a container of no task.
	plain      bool
	task, node string
}

// errPastUntil ends a stream at its first line after until.
var errPastUntil = errors.New("swarm: a line after until")

// systemErr is the stream of a multiplexed frame that holds the engine's
// own message, not the container's output.
const systemErr = 3

// warning passes the engine's message on to warn, once its line ends.
func (p *logParser) warning(msg string) error {
	if p.warn == nil {
		return nil
	}
	return p.warn(strings.TrimRight(msg, "\r\n"))
}

// readFrames reads a multiplexed stream: 8-byte headers, the stream and
// the size, each before a message.
func (p *logParser) readFrames(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var header [8]byte
	for {
		if _, err := io.ReadFull(br, header[:]); err != nil {
			return err
		}
		stream := protocol.StreamStdout
		if header[0] == 2 {
			stream = protocol.StreamStderr
		}
		size := binary.BigEndian.Uint32(header[4:])
		msg := make([]byte, size)
		if _, err := io.ReadFull(br, msg); err != nil {
			return err
		}
		if header[0] == systemErr {
			// The engine's own message, such as "Error grabbing logs: …",
			// is no container's line.
			if err := p.warning(string(msg)); err != nil {
				return err
			}
			continue
		}
		if err := p.message(msg, stream); err != nil {
			return err
		}
	}
}

// readRaw reads a TTY service's raw stream: one message per line.
func (p *logParser) readRaw(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		switch {
		case strings.HasPrefix(string(line), dockerLogError):
			// A container's lines start with their times: this is the
			// engine's own message.
			if perr := p.warning(string(line)); perr != nil {
				return perr
			}
		case len(line) > 0:
			if perr := p.message(line, protocol.StreamTTY); perr != nil {
				return perr
			}
		}
		if err != nil {
			return err
		}
	}
}

// message parses a message, "<timestamp> <details> <text>", and emits its
// lines: a message without a line break is a partial one, of a line that
// Docker cut, whose next piece follows.
func (p *logParser) message(msg []byte, stream string) error {
	ts, rest, _ := strings.Cut(string(msg), " ")
	details, text := "", rest
	if !p.plain {
		details, text, _ = strings.Cut(rest, " ")
	}
	line := protocol.LogLine{Stream: stream, TaskID: p.task, NodeID: p.node}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		line.TS = t.UTC()
	}
	for _, kv := range strings.Split(details, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "com.docker.swarm.task.id":
			line.TaskID = v
		case "com.docker.swarm.node.id":
			line.NodeID = v
		}
	}
	key := line.TaskID + "\x00" + stream
	if p.until != nil && line.TS.After(*p.until) {
		if p.untilEnds {
			return errPastUntil
		}
		// A task's later line: the other tasks' may still come.
		delete(p.carry, key)
		return nil
	}
	partial := !strings.HasSuffix(text, "\n")
	text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
	b := append(p.carry[key], text...)
	delete(p.carry, key)
	if partial {
		// The bytes of an unfinished UTF-8 sequence wait for the next
		// piece.
		if n := logbatch.UTF8Cut(b, len(b)); n < len(b) {
			p.carry[key] = slices.Clone(b[n:])
			b = b[:n]
		}
	}
	pieces := logbatch.CutLine(strings.ToValidUTF8(string(b), "�"))
	for i, piece := range pieces {
		l := line
		l.Text, l.Partial = piece, partial || i < len(pieces)-1
		if err := p.emit(l); err != nil {
			return err
		}
	}
	return nil
}
