package kubernetes

import (
	"bufio"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/analitika-tech/mylab/internal/worker/logbatch"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// logs serves k8s.logs: a pod's container's log lines, with the limits,
// items and end of swarm.service_logs (LOG-01): at most
// logbatch.MaxStreams at once, lines cut into pieces of 16 KiB, batched,
// paced, and as fast as the master takes them: at zero credits, it stops
// reading the API server. It neither stores nor logs a line.
func (d *Driver) logs(ctx context.Context, req protocol.KubeLogsRequest, items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if err := checkNames(req.Namespace, req.Pod, req.Container); err != nil {
		return protocol.LogsEnd{}, err
	}
	if req.Pod == "" {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest, "name the pod")
	}
	if req.Tail != nil && *req.Tail < 0 {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest, "the tail is negative")
	}
	if n := d.logStreams.Add(1); n > logbatch.MaxStreams {
		d.logStreams.Add(-1)
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker streams %d logs already", logbatch.MaxStreams)
	}
	defer d.logStreams.Add(-1)
	start := time.Now()
	defer func() { d.opts.Log.Debug("served a log stream", "duration", time.Since(start).String()) }()

	opts := &corev1.PodLogOptions{Container: req.Container, Follow: req.Follow, Previous: req.Previous,
		Timestamps: req.Timestamps}
	if req.Tail != nil {
		opts.TailLines = new(int64(*req.Tail))
	}
	if req.Since != nil {
		opts.SinceTime = new(metav1.NewTime(*req.Since))
	}
	rc, err := clients.Typed.CoreV1().Pods(req.Namespace).GetLogs(req.Pod, opts).Stream(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return protocol.LogsEnd{}, ctx.Err()
		}
		return protocol.LogsEnd{}, apiError(err, mask, "pod "+req.Namespace+"/"+req.Pod)
	}
	defer func() { _ = rc.Close() }()
	// The checks passed: the master knows that the stream started.
	if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
		return protocol.LogsEnd{}, err
	}
	b := logbatch.New(func(batch protocol.LogBatch) error { return items.Send(batch) })
	defer b.Stop()
	// readLog ends with an error, io.EOF at the log's end.
	err = readLog(rc, req.Timestamps, b.Add)
	if ferr := b.Flush(); errors.Is(err, io.EOF) && ferr != nil {
		err = ferr
	}
	if ctx.Err() != nil {
		return protocol.LogsEnd{}, ctx.Err()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return protocol.LogsEnd{}, pe
		}
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeClusterUnavailable, "the container's log: %s",
			mask.MaskString(err.Error()))
	}
	return b.Totals(), nil
}

// readLog reads a container's log, a line at a time, and emits its lines:
// with timestamps, each line starts with its RFC 3339 time. A line longer
// than a read comes in pieces, all but the last partial, never cut inside
// a UTF-8 sequence.
func readLog(r io.Reader, timestamps bool, emit func(protocol.LogLine) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var line protocol.LogLine
	var carry []byte
	first := true
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 {
			partial := chunk[len(chunk)-1] != '\n'
			b := append(carry, chunk...)
			carry = nil
			if first {
				line = protocol.LogLine{Stream: protocol.StreamCombined}
				if timestamps {
					b = cutTimestamp(b, &line)
				}
			}
			text := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
			if partial {
				if n := logbatch.UTF8Cut([]byte(text), len(text)); n < len(text) {
					carry = []byte(text[n:])
					text = text[:n]
				}
			}
			pieces := logbatch.CutLine(strings.ToValidUTF8(text, "�"))
			for i, piece := range pieces {
				l := line
				l.Text, l.Partial = piece, partial || i < len(pieces)-1
				if eerr := emit(l); eerr != nil {
					return eerr
				}
			}
			first = !partial
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
		case err != nil:
			if len(carry) > 0 {
				l := line
				l.Text = strings.ToValidUTF8(string(carry), "�")
				if eerr := emit(l); eerr != nil {
					return eerr
				}
			}
			return err
		}
	}
}

// cutTimestamp cuts the RFC 3339 time that starts a line with timestamps
// into the line's TS, and returns the rest.
func cutTimestamp(b []byte, line *protocol.LogLine) []byte {
	i := slices.Index(b, ' ')
	if i < 0 {
		return b
	}
	t, err := time.Parse(time.RFC3339Nano, string(b[:i]))
	if err != nil {
		return b
	}
	line.TS = t.UTC()
	return b[i+1:]
}
