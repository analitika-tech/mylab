package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	// idleAfter is how long a stream may be silent. The master sends a ping
	// every 15 seconds, so a longer silence is a connection that's gone.
	idleAfter = 50 * time.Second
	// reconnectFor is how long a stream that drops is opened again, from its
	// last event, before the client gives up.
	reconnectFor = 2 * time.Minute
	// maxEvent bounds an event of a stream, in bytes.
	maxEvent = 16 << 20
)

// Event is a server-sent event.
type Event struct {
	ID, Name string
	Data     []byte
}

// Resumed is the name of the event, without data, that Stream makes itself
// when it opened a stream again: it may repeat what came last.
const Resumed = "labctl.resumed"

// ErrStop ends a stream: the function that gets its events returns it once it
// has what it needs.
var ErrStop = errors.New("stop")

// ClosedError is a stream that the master ended early, for good.
type ClosedError struct {
	// Reason is session_ended, permission_revoked or project_deleted.
	Reason string
}

func (e *ClosedError) Error() string { return "the master closed the stream: " + e.Reason }

// Stream opens the operation's stream of server-sent events, and calls fn
// with each, until fn returns an error: ErrStop ends the stream without one.
//
// A stream that drops, or that the master closes because it shuts down, is
// opened again from its last event, for up to two minutes. One that the
// master closes for good is a *ClosedError.
func (c *Client) Stream(ctx context.Context, r Request, fn func(Event) error) error {
	var (
		lastID  string
		downAt  time.Time
		attempt int
	)
	for {
		got, err := c.stream(ctx, r, lastID, func(e Event) error {
			if e.ID != "" {
				lastID = e.ID
			}
			return fn(e)
		})
		switch {
		case errors.Is(err, ErrStop):
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}
		if fe, ok := errors.AsType[*fnError](err); ok {
			return fe.err
		}
		if _, ok := errors.AsType[*ClosedError](err); ok {
			return err
		}
		if _, ok := errors.AsType[*Problem](err); ok {
			return err
		}
		if got || downAt.IsZero() {
			downAt, attempt = time.Now(), 0
		}
		if time.Since(downAt) > reconnectFor || errors.Is(err, errRedirected) || isTLS(err) {
			return &UnreachableError{Host: c.cfg.URL.Host, Err: err}
		}
		d := min(firstDelay<<min(attempt, 4), 5*time.Second)
		attempt++
		c.cfg.Debug("%s %s: the stream dropped: %s; opening it again in %s", r.Op.Method, r.Op.Path, reason(err), d)
		if err := c.cfg.Sleep(ctx, d); err != nil {
			return err
		}
	}
}

// fnError is an error that a stream's function returned.
type fnError struct{ err error }

func (e *fnError) Error() string { return e.err.Error() }

var errDropped = errors.New("the stream ended without its end")

// stream opens the stream once, after the event with lastID, and returns how
// it ended, and whether it got an event.
func (c *Client) stream(ctx context.Context, r Request, lastID string, fn func(Event) error) (got bool, _ error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := http.Header{"Accept": {"text/event-stream"}}
	if lastID != "" {
		h.Set("Last-Event-ID", lastID)
	}
	res, _, err := c.send(ctx, r, nil, "", h)
	if err != nil {
		return false, err
	}
	defer func() { _ = res.Body.Close() }()
	if lastID != "" {
		if err := fn(Event{Name: Resumed}); err != nil {
			return false, &fnError{err}
		}
	}
	idle := time.AfterFunc(idleAfter, cancel)
	defer idle.Stop()
	rd := bufio.NewReaderSize(res.Body, 64<<10)
	for {
		e, err := readEvent(rd, func() { idle.Reset(idleAfter) })
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errDropped
			}
			return got, err
		}
		got = true
		if e.Name == "closed" {
			if strings.Contains(string(e.Data), `"shutting_down"`) {
				return got, errDropped
			}
			return got, &ClosedError{Reason: closedReason(e.Data)}
		}
		if err := fn(e); err != nil {
			if errors.Is(err, ErrStop) {
				return got, ErrStop
			}
			return got, &fnError{err}
		}
	}
}

// readEvent reads the next event that has data. alive is called for each line
// that comes in, a ping's included.
func readEvent(rd *bufio.Reader, alive func()) (Event, error) {
	var (
		e    Event
		data bool
		size int
	)
	for {
		line, err := readLine(rd, maxEvent)
		if err != nil {
			return Event{}, err
		}
		alive()
		if line == "" {
			if data {
				return e, nil
			}
			e = Event{}
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			e.ID = value
		case "event":
			e.Name = value
		case "data":
			if size += len(value); size > maxEvent {
				return Event{}, errors.New("an event of the stream is too large")
			}
			if data {
				e.Data = append(e.Data, '\n')
			}
			e.Data, data = append(e.Data, value...), true
		}
	}
}

// readLine reads a line of at most limit bytes, without its line break.
func readLine(rd *bufio.Reader, limit int) (string, error) {
	var b []byte
	for {
		part, err := rd.ReadSlice('\n')
		b = append(b, part...)
		if err == nil {
			return strings.TrimSuffix(string(b[:len(b)-1]), "\r"), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
		if len(b) > limit {
			return "", errors.New("a line of the stream is too long")
		}
	}
}

// closedReason returns the reason of a closed event's data.
func closedReason(data []byte) string {
	for _, r := range []string{"session_ended", "permission_revoked", "project_deleted"} {
		if strings.Contains(string(data), `"`+r+`"`) {
			return r
		}
	}
	return "unknown"
}

// ErrStreamDropped is a stream that ended before its end, which a client
// can't resume.
var ErrStreamDropped = errors.New("the stream ended before its end")

// StreamOnce sends the request, with its body, and calls fn with each event
// of the stream that answers it, until the stream ends, or fn returns an
// error: ErrStop ends the stream without one. It never sends the request
// again, nor opens the stream again, as for a POST whose stream is what it
// started, such as a command on servers (RUN-07). A refusal is a *Problem,
// a request that didn't reach the master an *UnreachableError, and one that
// did but got no answer an *UnknownOutcomeError. A stream that drops, or
// that the master closes, is ErrStreamDropped, or a *ClosedError for good.
func (c *Client) StreamOnce(ctx context.Context, r Request, fn func(Event) error) error {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = json.Marshal(r.Body); err != nil {
			return err
		}
		defer clear(body)
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res, sent, err := c.send(ctx, r, body, "", http.Header{"Accept": {"text/event-stream"}})
	if err != nil {
		switch {
		case parent.Err() != nil:
			return parent.Err()
		case sent:
			return &UnknownOutcomeError{Op: r.Op, Check: r.Check, Err: err}
		}
		if _, ok := errors.AsType[*Problem](err); ok {
			return err
		}
		return &UnreachableError{Host: c.cfg.URL.Host, Err: err}
	}
	defer func() { _ = res.Body.Close() }()
	idle := time.AfterFunc(idleAfter, cancel)
	defer idle.Stop()
	rd := bufio.NewReaderSize(res.Body, 64<<10)
	for {
		e, err := readEvent(rd, func() { idle.Reset(idleAfter) })
		switch {
		case err != nil && parent.Err() != nil:
			return parent.Err()
		case err != nil:
			return fmt.Errorf("%w: %s", ErrStreamDropped, reason(err))
		case e.Name == "closed":
			if reason := closedReason(e.Data); reason != "unknown" {
				return &ClosedError{Reason: reason}
			}
			return ErrStreamDropped
		}
		if err := fn(e); err != nil {
			if errors.Is(err, ErrStop) {
				return nil
			}
			return err
		}
	}
}

// Copy copies an operation's answer, such as a text, to w as it comes.
func (c *Client) Copy(ctx context.Context, r Request, w io.Writer) error {
	res, _, err := c.send(ctx, r, nil, "", nil)
	if err != nil {
		if _, ok := errors.AsType[*Problem](err); ok {
			return err
		}
		return &UnreachableError{Host: c.cfg.URL.Host, Err: err}
	}
	defer func() { _ = res.Body.Close() }()
	if _, err := io.Copy(w, res.Body); err != nil {
		return fmt.Errorf("the output stopped before its end: %s", reason(err))
	}
	return nil
}

// Dial opens the operation's WebSocket, of the subprotocol.
func (c *Client) Dial(ctx context.Context, r Request, subprotocol string) (*websocket.Conn, error) {
	req, err := c.newRequest(ctx, r, nil, "", nil)
	if err != nil {
		return nil, err
	}
	u := *req.URL
	u.Scheme = strings.Replace(u.Scheme, "http", "ws", 1)
	conn, res, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{ //nolint:bodyclose // Dial closes it, and replaces it with what it read.
		HTTPClient: c.http, HTTPHeader: req.Header, Subprotocols: []string{subprotocol},
	})
	if err == nil {
		c.cfg.Debug("%s %s: 101", r.Op.Method, r.Op.Path)
		return conn, nil
	}
	if res != nil && res.StatusCode >= 300 {
		p, _ := problemOf(res)
		c.cfg.Debug("%s %s: %d, request ID %s", r.Op.Method, r.Op.Path, p.Status, p.RequestID)
		return nil, p
	}
	return nil, &UnreachableError{Host: c.cfg.URL.Host, Err: err}
}
