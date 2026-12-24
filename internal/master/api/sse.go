package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/analitika-tech/myLab/internal/master/httpserver"
)

// The media type of server-sent events. This file is the only one that
// sets it: every stream goes through the writer below (DESIGN §5). An SSE
// operation may answer plain text instead (ServeText).
const (
	sseMediaType    = "text/event-stream"
	sseContentType  = sseMediaType + "; charset=utf-8"
	textMediaType   = "text/plain"
	textContentType = textMediaType + "; charset=utf-8"
)

// The timing of a stream of server-sent events (DESIGN §5).
const (
	// sseRetry is how long, in milliseconds, a client waits before it
	// reconnects to a stream that ended.
	sseRetry = 3000
	// sseHeartbeat is how often a stream sends a comment, which keeps
	// proxies from closing a quiet stream, and finds clients that left.
	sseHeartbeat = 15 * time.Second
	// sseWriteTimeout is how long a write to a stream may take, so that a
	// client that stops reading is dropped.
	sseWriteTimeout = 30 * time.Second
)

// ShuttingDown is the reason of the closed event that ends a stream when
// the master shuts down.
const ShuttingDown = "shutting_down"

// SSEOutput is the output of the handler of an SSE operation, which
// ServeSSE returns. Register documents an operation with this output as a
// stream of server-sent events: its response is text/event-stream, and its
// description, which it must have, lists the events and their data.
type SSEOutput struct {
	Body func(huma.Context)
}

// ServeSSE returns the output that answers the request with a stream of
// server-sent events (DESIGN §5), which serve sends with the stream that it
// gets. The handler checks what the request needs before it returns the
// output: once the stream starts, it can't fail with a status.
//
// The stream has the headers of DESIGN §5, starts with "retry: 3000", and
// sends a ": ping" comment every 15s. Each write gets a 30s deadline, and
// is flushed at once. When the response can't flush, or take a write
// deadline, the request fails with a 500 before anything is sent.
//
// serve runs under the stream's context, which has the request's values,
// such as its principal, and is canceled when the client goes away, when
// a write fails, when the master shuts down (httpserver.StreamContext) and
// when Close ends the stream, and serve then returns. The stream ends when
// serve returns. It then sends a closed event, {"reason": …}, when Close
// ended it, with Close's reason, or when the master shuts down, with
// ShuttingDown; it sends nothing more when the client went away, when a
// write failed, and when serve returned on its own. An error that serve
// returns while the context isn't done is logged with the request's ID, as
// a handler's error is: the stream then ends without a closed event, so
// that its client reconnects, and resumes.
func ServeSSE(serve func(ctx context.Context, s *SSE) error) *SSEOutput {
	return &SSEOutput{Body: func(hctx huma.Context) {
		runSSE(hctx, serve)
	}}
}

// ServeText returns the output that answers the request of an SSE
// operation with plain text, which write writes, in place of a stream: such
// as the stored output of a run, for ?format=text (DESIGN §5). The
// operation documents it with Operation.Text. As for ServeSSE, the handler
// checks what the request needs before it returns the output.
//
// write runs under the request's context. When it fails before it has
// written anything, the response is a 500 internal_error; once it has, the
// error is logged with the request's ID, and the response ends there.
func ServeText(write func(ctx context.Context, w io.Writer) error) *SSEOutput {
	return &SSEOutput{Body: func(hctx huma.Context) {
		w := &textWriter{hctx: hctx}
		err := write(hctx.Context(), w)
		switch {
		case err != nil && !w.started:
			p := internalProblem("")
			p.cause = err
			writeHumaProblem(hctx, p)
		case err != nil:
			st := stateOf(hctx.Context())
			st.log.LogAttrs(hctx.Context(), slog.LevelError, "plain-text response failed",
				slog.String("request_id", st.info.ID),
				slog.String("error", err.Error()),
			)
		case !w.started:
			w.start()
		}
	}}
}

// textWriter writes a plain-text response, whose status and Content-Type
// it sends with its first write.
type textWriter struct {
	hctx    huma.Context
	started bool
}

func (w *textWriter) start() {
	w.started = true
	w.hctx.SetHeader("Content-Type", textContentType)
	w.hctx.SetStatus(http.StatusOK)
}

func (w *textWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.start()
	}
	return w.hctx.BodyWriter().Write(p)
}

// SSE is a stream of server-sent events: the one implementation of DESIGN
// §5, which every SSE operation uses through ServeSSE. Its methods are safe
// to call from several goroutines.
type SSE struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	w      http.ResponseWriter
	rc     *http.ResponseController

	// lock serializes the writes: a goroutine holds it while its value is
	// in the channel. It's a channel rather than a sync.Mutex so that, in a
	// synctest bubble, a goroutine that waits for a stalled write is
	// durably blocked, and the bubble's clock reaches the write's deadline.
	// err, which it guards, is the error of the first write that failed,
	// after which nothing is written, or errSSEEnded once the stream ended.
	lock chan struct{}
	err  error
}

// errSSEEnded is the error of a write to a stream that ended.
var errSSEEnded = errors.New("api: the SSE stream ended")

// closeCause is the cause of the cancellation of a stream's context when
// Close ends the stream.
type closeCause struct {
	reason string
}

func (c *closeCause) Error() string {
	return "api: the SSE stream was closed: " + c.reason
}

// Send sends an event: its ID, unless id is "", its name, and data as JSON,
// on one line. An event without an ID leaves the client's last event ID as
// it was, so that a reconnection resumes from the event before.
//
// It returns an error, and sends nothing, when the ID or the name holds a
// CR, an LF or a NUL, which would end the field, when the name is "", when
// data doesn't marshal to JSON, and when the stream's context is done. When
// the write fails, it ends the stream and returns the error.
func (s *SSE) Send(id, event string, data any) error {
	frame, err := sseEvent(id, event, data)
	if err != nil {
		return err
	}
	if s.ctx.Err() != nil {
		return fmt.Errorf("api: the SSE stream ended: %w", context.Cause(s.ctx))
	}
	return s.write(frame)
}

// Close ends the stream for the reason, such as session_ended: it cancels
// the stream's context, and once serve returns, the stream sends a closed
// event with {"reason": reason}. When the stream's context is done already,
// it does nothing: the first reason wins.
func (s *SSE) Close(reason string) {
	s.cancel(&closeCause{reason: reason})
}

// sseEvent returns the frame of an event.
func sseEvent(id, event string, data any) ([]byte, error) {
	switch {
	case event == "":
		return nil, errors.New("api: an SSE event has no name")
	case strings.ContainsAny(event, "\r\n\x00"):
		return nil, fmt.Errorf("api: the SSE event name %q holds a CR, an LF or a NUL", event)
	case strings.ContainsAny(id, "\r\n\x00"):
		return nil, fmt.Errorf("api: the ID %q of an SSE event %s holds a CR, an LF or a NUL", id, event)
	}
	// json.Marshal writes no line breaks: it escapes those in strings, and
	// compacts what a Marshaler returns.
	b, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("api: the data of an SSE event %s: %w", event, err)
	}
	var f bytes.Buffer
	if id != "" {
		f.WriteString("id: " + id + "\n")
	}
	f.WriteString("event: " + event + "\ndata: ")
	f.Write(b)
	f.WriteString("\n\n")
	return f.Bytes(), nil
}

// write writes the frame, with a deadline, and flushes it. When that fails,
// it ends the stream, and it and every later write return the error.
func (s *SSE) write(frame []byte) error {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	if s.err != nil {
		return s.err
	}
	err := s.rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	if err == nil {
		_, err = s.w.Write(frame)
	}
	if err == nil {
		err = s.rc.Flush()
	}
	if err != nil {
		s.err = fmt.Errorf("api: write to an SSE stream: %w", err)
		s.cancel(s.err)
	}
	return s.err
}

// end ends the stream: no write follows.
func (s *SSE) end() {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	if s.err == nil {
		s.err = errSSEEnded
	}
}

// runSSE serves the stream that serve sends, as ServeSSE says.
func runSSE(hctx huma.Context, serve func(ctx context.Context, s *SSE) error) {
	r, w := humago.Unwrap(hctx)
	rc := http.NewResponseController(w)
	if err := checkStreaming(w, rc); err != nil {
		p := internalProblem("")
		p.cause = err
		writeHumaProblem(hctx, p)
		return
	}

	// r's context is hctx's, with the principal: huma's adapter puts the
	// context of the API's middleware on the request.
	streamCtx, release := httpserver.StreamContext(r)
	defer release()
	ctx, cancel := context.WithCancelCause(streamCtx)
	defer cancel(errSSEEnded)
	s := &SSE{ctx: ctx, cancel: cancel, w: w, rc: rc, lock: make(chan struct{}, 1)}
	defer s.end()

	hctx.SetHeader("Content-Type", sseContentType)
	hctx.SetHeader("Cache-Control", "no-cache")
	hctx.SetHeader("X-Accel-Buffering", "no")
	hctx.SetStatus(http.StatusOK)
	if s.write([]byte("retry: "+strconv.Itoa(sseRetry)+"\n\n")) != nil {
		return
	}

	var err error
	func() {
		defer s.heartbeat()()
		err = serve(ctx, s)
	}()
	if err != nil && ctx.Err() == nil {
		st := stateOf(hctx.Context())
		st.log.LogAttrs(ctx, slog.LevelError, "SSE stream failed",
			slog.String("request_id", st.info.ID),
			slog.String("error", err.Error()),
		)
		return
	}

	var reason string
	cause := context.Cause(ctx)
	if c, ok := errors.AsType[*closeCause](cause); ok {
		reason = c.reason
	} else if errors.Is(cause, httpserver.ErrShuttingDown) {
		reason = ShuttingDown
	} else {
		// The client went away, a write failed, or serve returned on its
		// own.
		return
	}
	if frame, err := sseEvent("", "closed", map[string]string{"reason": reason}); err == nil {
		_ = s.write(frame)
	}
}

// heartbeat sends a ": ping" comment every 15s until the stream's context
// is done, or the function that it returns is called, which returns once
// the heartbeat stopped.
func (s *SSE) heartbeat() (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(sseHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if s.write([]byte(": ping\n\n")) != nil {
					return
				}
			case <-s.ctx.Done():
				return
			case <-done:
				return
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}

// checkStreaming returns an error, before anything is written, when the
// response can't stream: when it can't flush, or take a write deadline,
// which it then gets.
func checkStreaming(w http.ResponseWriter, rc *http.ResponseController) error {
	// The API's responseWriter flushes whatever it wraps: it's what it
	// wraps that has to.
	inner := w
	if rw, ok := w.(*responseWriter); ok {
		inner = rw.ResponseWriter
	}
	if !canFlush(inner) {
		return errors.New("api: an SSE stream can't flush the response")
	}
	if err := rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil {
		return fmt.Errorf("api: an SSE stream can't set the response's write deadline: %w", err)
	}
	return nil
}

// canFlush reports whether w can flush, itself or through the
// ResponseWriter that it wraps, as http.ResponseController finds out.
func canFlush(w http.ResponseWriter) bool {
	for {
		switch t := w.(type) {
		case interface{ FlushError() error }, http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return false
		}
	}
}

// documentSSE documents an SSE operation's response as a stream of
// server-sent events, or, when text says what it holds, as plain text too,
// which ServeText serves. The stream's schema refers, in x-event-data, to
// the schemas that the description links to, such as a PlaybookRun
// (#/components/schemas/PlaybookRun), the data of its events: a link in a
// text isn't a reference, and the document would leave out a schema that
// only a description names (#190). It panics when the operation has no
// description, which lists its events (DESIGN §5), or when the description
// links to a schema that registry lacks.
func documentSSE(op *huma.Operation, text string, registry huma.Registry) {
	if op.Description == "" {
		panic(fmt.Sprintf("api: %s %s: an SSE operation has no description: it lists the events and their data", op.Method, op.Path))
	}
	stream := &huma.Schema{Type: huma.TypeString}
	var data []*huma.Schema
	for _, name := range schemaLinks(op.Description) {
		if registry.Map()[name] == nil {
			panic(fmt.Sprintf("api: %s %s: the description links to the schema %s, which isn't registered: "+
				"register it with Registry.Schema before the operation", op.Method, op.Path, name))
		}
		data = append(data, &huma.Schema{Ref: schemaRefPrefix + name})
	}
	if len(data) > 0 {
		stream.Extensions = map[string]any{eventDataExtension: data}
	}
	status := strconv.Itoa(cmp.Or(op.DefaultStatus, http.StatusOK))
	op.Responses = maps.Clone(op.Responses)
	if op.Responses == nil {
		op.Responses = map[string]*huma.Response{}
	}
	resp := &huma.Response{
		Description: "A stream of server-sent events, which the operation's description lists. It starts with " +
			"retry: " + strconv.Itoa(sseRetry) + ", and has a : ping comment every " +
			strconv.Itoa(int(sseHeartbeat/time.Second)) + "s.",
		Content: map[string]*huma.MediaType{
			sseMediaType: {Schema: stream},
		},
	}
	if len(data) > 0 {
		resp.Description += " The schemas of its events' data are in the schema's " + eventDataExtension + "."
	}
	if text != "" {
		resp.Description += " Or plain text: " + text
		resp.Content[textMediaType] = &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString}}
	}
	op.Responses[status] = resp
}
