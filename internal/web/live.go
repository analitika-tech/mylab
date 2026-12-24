package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a-h/templ"
)

// Live pages (DESIGN §13, docs/GUIDE.md) update from the API's streams of
// server-sent events, which the UI proxies: its own SSE routes call the
// API's streams in process, with the session's token, as every call does,
// and send the browser HTML fragments that templ renders, which htmx's SSE
// extension swaps into the page. The browser never holds a token, and the
// API needs no cookies. This file is the UI's one writer of SSE, as
// internal/master/api/sse.go is the API's: no other file writes it.

// sseMediaType is the media type of a stream of server-sent events.
const sseMediaType = "text/event-stream"

const (
	// liveRetry is how long the browser waits before it reconnects, in
	// milliseconds, as the API's streams say.
	liveRetry = 3000
	// liveWriteTimeout is the deadline of each write to the browser: one
	// that stops reading is dropped, which ends the API's stream too.
	liveWriteTimeout = 30 * time.Second
)

// The events that a live page's stream sends besides its own, which every
// live region handles (liveRegion).
const (
	// liveReset says that the stream missed events, because the browser
	// read too slowly or it couldn't resume, so the region fetches its
	// state again. Its ID is the one that a later stream resumes from.
	liveReset = "reset"
	// liveEnded says that the stream ended for good: its session ended, or
	// the viewer may no longer see it. The page loads again, which sends
	// the browser to sign in, as a 401 does, or shows why it can't be
	// seen. The region closes its stream when it gets it.
	liveEnded = "ended"
)

// The reasons of the API's closed event, besides ending for good, which a
// live stream passes on as liveEnded.
const (
	// shuttingDown ends a stream that the browser resumes once the
	// master is back.
	shuttingDown = "shutting_down"
	// sessionEnded is the reason of a stream whose session has ended, or
	// that a browser that isn't signed in opened.
	sessionEnded = "session_ended"
	// notAllowed is the reason of a stream that the API refused to open,
	// with a 403 or a 404.
	notAllowed = "not_allowed"
)

// apiEvent is an event of an API's stream.
type apiEvent struct {
	id, name string
	data     []byte
}

// apiStream is a stream of server-sent events that the API serves in
// process: its body, which the UI reads as the API writes it.
type apiStream struct {
	r  *bufio.Reader
	pr *io.PipeReader
}

// errStreamClosed is what the API's writes get once the UI no longer reads
// its stream.
var errStreamClosed = errors.New("web: the live stream is closed")

// Close stops reading the stream. The API's next write fails, which ends
// its stream.
func (s *apiStream) Close() {
	_ = s.pr.CloseWithError(errStreamClosed)
}

// next returns the stream's next event, or, with comment true, a comment,
// such as the API's ": ping", which keeps the connection busy. It returns
// io.EOF once the API's stream ends.
func (s *apiStream) next() (e apiEvent, comment bool, err error) {
	var data [][]byte
	seen := false
	for {
		line, err := s.r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, errStreamClosed) {
				err = io.EOF
			}
			return apiEvent{}, false, err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if !seen {
				continue
			}
			e.data = bytes.Join(data, []byte("\n"))
			return e, false, nil
		}
		if line[0] == ':' {
			if !seen {
				return apiEvent{}, true, nil
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "id":
			e.id, seen = string(value), true
		case "event":
			e.name, seen = string(value), true
		case "data":
			data, seen = append(data, value), true
		case "retry":
			// The UI tells the browser its own.
		}
	}
}

// streamWriter is the http.ResponseWriter of the API's in-process stream:
// it pipes what the API writes to the UI, which reads it as it comes. It
// flushes, since every write goes straight through, and takes write
// deadlines, which it doesn't need: the UI reads as long as the browser
// does, and stops reading, which fails the API's next write, when a write
// to the browser fails.
type streamWriter struct {
	header  http.Header
	pw      *io.PipeWriter
	once    sync.Once
	started chan struct{}
	status  int
}

func (w *streamWriter) start(status int) {
	w.once.Do(func() {
		w.status = status
		close(w.started)
	})
}

func (w *streamWriter) Header() http.Header              { return w.header }
func (w *streamWriter) WriteHeader(status int)           { w.start(status) }
func (w *streamWriter) Flush()                           { w.start(http.StatusOK) }
func (w *streamWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *streamWriter) Write(b []byte) (int, error) {
	w.start(http.StatusOK)
	return w.pw.Write(b)
}

// stream opens the API's stream at path, below apiPath, under ctx, resuming
// after lastEventID unless it's "". The call carries what every call does,
// and the browser's Origin, if it sent one, so that the API's stream guard
// checks it, as it would the browser's own request. An answer that isn't a
// stream, such as a 401, is an *apiError.
func (c *apiClient) stream(ctx context.Context, path, lastEventID string) (*apiStream, error) {
	return c.streamOf(ctx, http.MethodGet, path, nil, lastEventID)
}

// postStream posts in, as JSON, to path, below apiPath, under ctx, and
// returns the API's answer, a stream, as stream does: a command on a
// project's servers, whose POST is its stream (RUN-07). It's never
// resumed.
func (c *apiClient) postStream(ctx context.Context, path string, in any) (*apiStream, error) {
	return c.streamOf(ctx, http.MethodPost, path, in, "")
}

// streamOf opens the API's stream of method at path, with in as its JSON
// body unless it's nil, as stream and postStream do.
func (c *apiClient) streamOf(ctx context.Context, method, path string, in any, lastEventID string) (*apiStream, error) {
	req, err := c.request(ctx, method, path, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", sseMediaType)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	if origin := c.from.Header.Get("Origin"); origin != "" {
		req.Header.Set("Origin", origin)
	}
	pr, pw := io.Pipe()
	w := &streamWriter{header: http.Header{}, pw: pw, started: make(chan struct{})}
	go func() {
		err := serveInProcess(c.h, w, req)
		w.start(http.StatusOK)
		_ = pw.CloseWithError(err)
	}()
	<-w.started
	if w.status == http.StatusOK && strings.HasPrefix(w.header.Get("Content-Type"), sseMediaType) {
		return &apiStream{r: bufio.NewReader(pr), pr: pr}, nil
	}
	rec := &recorder{header: w.header, status: w.status}
	if _, err := rec.body.ReadFrom(pr); err != nil {
		return nil, fmt.Errorf("web: %s %s: %w", method, path, err)
	}
	if w.status == http.StatusOK {
		return nil, fmt.Errorf("web: %s %s: the answer isn't a stream", method, path)
	}
	return nil, newAPIError(method, path, rec)
}

// body gets path, below apiPath, under ctx, accepting accept, and returns
// its answer's headers and its body as the API writes it, such as a
// download that's too large to hold, which the caller closes. An answer
// that isn't a 2xx is an *apiError.
func (c *apiClient) body(ctx context.Context, path, accept string) (http.Header, io.ReadCloser, error) {
	req, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", accept)
	pr, pw := io.Pipe()
	w := &streamWriter{header: http.Header{}, pw: pw, started: make(chan struct{})}
	go func() {
		err := serveInProcess(c.h, w, req)
		w.start(http.StatusOK)
		_ = pw.CloseWithError(err)
	}()
	<-w.started
	if w.status >= 200 && w.status < 300 {
		return w.header, pr, nil
	}
	defer func() { _ = pr.Close() }()
	rec := &recorder{header: w.header, status: w.status}
	if _, err := rec.body.ReadFrom(pr); err != nil {
		return nil, nil, fmt.Errorf("web: GET %s: %w", path, err)
	}
	return nil, nil, newAPIError(http.MethodGet, path, rec)
}

// liveWriter writes a live page's stream to the browser: the one writer of
// the UI's server-sent events.
type liveWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// startLive starts the stream that answers the browser: its headers, as
// the API's are (DESIGN §5), and the time to wait before reconnecting.
func startLive(w http.ResponseWriter) (*liveWriter, error) {
	h := w.Header()
	h.Set("Content-Type", sseMediaType+"; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	l := &liveWriter{w: w, rc: http.NewResponseController(w)}
	return l, l.write([]byte("retry: " + strconv.Itoa(liveRetry) + "\n\n"))
}

// write writes frame, with a deadline, and flushes it.
func (l *liveWriter) write(frame []byte) error {
	// A writer without deadlines, as a test's, still writes.
	if err := l.rc.SetWriteDeadline(time.Now().Add(liveWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := l.w.Write(frame); err != nil {
		return err
	}
	return l.rc.Flush()
}

// ping writes a comment, which keeps the connection busy.
func (l *liveWriter) ping() error {
	return l.write([]byte(": ping\n\n"))
}

// send writes the event name, with id unless it's "", and data, each of
// whose lines is a line of data, which the browser joins with LFs. data
// mustn't be empty: browsers drop an event without data. IDs and names
// that hold a CR, an LF or a NUL are refused, as the API refuses them.
func (l *liveWriter) send(id, name string, data []byte) error {
	if strings.ContainsAny(id, "\r\n\x00") || strings.ContainsAny(name, "\r\n\x00") || name == "" {
		return fmt.Errorf("web: the live event %q, %q, can't be sent", id, name)
	}
	if len(data) == 0 {
		return fmt.Errorf("web: the live event %s has no data", name)
	}
	var b bytes.Buffer
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	b.WriteString("event: " + name + "\n")
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		b.WriteString("data: ")
		b.Write(bytes.ReplaceAll(line, []byte("\r"), nil))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return l.write(b.Bytes())
}

// liveFeed is what a live page's stream proxies: the API's stream at path,
// below apiPath, with its query, and how its events become the page's.
type liveFeed struct {
	path string
	// render returns the page's event for the API's event e: its name and
	// its fragment, or ok false to leave it out.
	render func(e apiEvent) (name string, c templ.Component, ok bool)
	// drop ends the connection after that many of the page's events, so
	// that the browser reconnects and resumes: the styleguide's
	// demonstration does, and 0 never.
	drop int
	// refused, if it's set, answers the API's refusal to open the stream,
	// other than a 401 or a 403, such as a 404 or a 503, with one last
	// event, which the region shows, and closes its stream on: so that the
	// page says why, rather than loading again or retrying.
	refused func(err error) (name string, c templ.Component)
	// fresh sends a reset first, once the API's stream follows, when the
	// browser opens the stream rather than resumes it: the region then
	// fetches its state, so that what changed between the page's render
	// and the stream's start, which the API's stream doesn't replay, isn't
	// missed, as a run's status that went from queued to running.
	fresh bool
}

// serveLive answers r, a live page's stream for v, or for a browser that
// isn't signed in when v is nil, with feed: the API's events, as the
// page's, with the API's IDs, so that the browser's Last-Event-ID resumes
// the API's stream. A reset passes on, and a closed event ends the stream:
// for good, with liveEnded, but for a shutdown, which the browser resumes
// from once the master is back. A stream that the API refuses to open
// because the session ended, or the viewer may not see it, is liveEnded
// at once; any other failure is a plain error, which the browser retries
// later.
func (s *server) serveLive(w http.ResponseWriter, r *http.Request, v *viewer, feed liveFeed) {
	if v == nil {
		s.endLive(w, r, sessionEnded)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stream, err := v.api.stream(ctx, feed.path, r.Header.Get("Last-Event-ID"))
	switch {
	case isUnauthenticated(err):
		s.endLive(w, r, sessionEnded)
		return
	case err != nil && feed.refused != nil && statusOf(err) != http.StatusForbidden && statusOf(err) != 0:
		s.refuseLive(w, r, feed, err)
		return
	case refused(err):
		s.endLive(w, r, notAllowed)
		return
	case err != nil:
		_, status := s.failure(r, err)
		passRetryAfter(w, err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer stream.Close()
	live, err := startLive(w)
	if err != nil {
		return
	}
	// The API subscribes before its stream starts, so a change after this
	// reset comes as an event.
	if feed.fresh && r.Header.Get("Last-Event-ID") == "" {
		if live.send("", liveReset, []byte("fresh")) != nil {
			return
		}
	}
	sent := 0
	for {
		e, comment, err := stream.next()
		switch {
		case err != nil:
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				s.log.Warn("a live stream failed", "path", r.URL.Path, "error", err.Error())
			}
			return
		case comment:
			err = live.ping()
		case e.name == liveReset:
			err = live.send(e.id, liveReset, []byte(reasonOf(e)))
		case e.name == "closed":
			if reason := reasonOf(e); reason != shuttingDown {
				_ = live.send("", liveEnded, []byte(reason))
			}
			return
		default:
			name, c, ok := feed.render(e)
			if !ok {
				continue
			}
			var b bytes.Buffer
			if err := c.Render(ctx, &b); err != nil {
				s.log.Error("can't render a live event", "path", r.URL.Path, "event", e.name, "error", err.Error())
				return
			}
			err = live.send(e.id, name, b.Bytes())
			sent++
		}
		if err != nil || feed.drop > 0 && sent >= feed.drop {
			return
		}
	}
}

// refuseLive answers a live page's stream that the API refused to open
// with err with feed's last event, which says why.
func (s *server) refuseLive(w http.ResponseWriter, r *http.Request, feed liveFeed, err error) {
	name, c := feed.refused(err)
	var b bytes.Buffer
	if rerr := c.Render(r.Context(), &b); rerr != nil {
		s.log.Error("can't render a live stream's refusal", "path", r.URL.Path, "error", rerr.Error())
		return
	}
	live, lerr := startLive(w)
	if lerr == nil {
		lerr = live.send("", name, b.Bytes())
	}
	if lerr != nil && r.Context().Err() == nil {
		s.log.Warn("can't answer a refused live stream", "path", r.URL.Path, "error", lerr.Error())
	}
}

// endLive answers a live page's stream that ends for good at once, for
// reason, with liveEnded.
func (s *server) endLive(w http.ResponseWriter, r *http.Request, reason string) {
	live, err := startLive(w)
	if err == nil {
		err = live.send("", liveEnded, []byte(reason))
	}
	if err != nil && r.Context().Err() == nil {
		s.log.Warn("can't end a live stream", "path", r.URL.Path, "error", err.Error())
	}
}

// reasonOf returns the reason of e, a reset or a closed event, whose data
// is {"reason": …}, or "unknown".
func reasonOf(e apiEvent) string {
	var d struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(e.data, &d) != nil || d.Reason == "" || strings.ContainsAny(d.Reason, "\r\n") {
		return "unknown"
	}
	return d.Reason
}

// liveReload serves GET /live/reload, which a live region gets when its
// stream ends for good (liveEnded): it tells htmx to load the page again
// (HX-Refresh), which then sends the browser to sign in, or shows why the
// page can't be seen. It calls nothing. A request that isn't htmx's goes
// home.
func (s *server) liveReload(w http.ResponseWriter, r *http.Request) {
	if !isHTMX(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("HX-Refresh", "true")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// isHTMX reports whether r is a request that htmx sent, rather than a
// page that the browser loads.
func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

// streamViewer returns the handler of a live page's stream, which calls h
// with the viewer, or with nil for a browser that isn't signed in, or whose
// session has ended: the stream then ends for good, and the page, which
// loads again, sends the browser to sign in. It keeps the session's cookie,
// so that the sign-in page says that the session ended. Any other failure
// to say who the viewer is is a plain error, which the browser retries
// later.
func (s *server) streamViewer(h viewerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.loadViewer(r, "")
		switch {
		case isUnauthenticated(err):
			v = nil
		case err != nil:
			_, status := s.failure(r, err)
			passRetryAfter(w, err)
			http.Error(w, http.StatusText(status), status)
			return
		case v != nil && v.mustEnroll:
			// The page that loads again goes to set up MFA.
			s.endLive(w, r, notAllowed)
			return
		}
		h(w, r, v)
	}
}
