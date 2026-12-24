package web

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// The UI's WebSockets (DESIGN §13), which a container session's terminal
// opens (UI-26), are proxied, as its live pages' streams are: the browser
// connects to one of the UI's routes, which checks its Origin, accepts its
// WebSocket, and opens the API's in process, with the session's token, as
// every call does, so the browser never holds a token. The relay passes
// each message on as it is, but those of the API's that the route rewrites,
// such as a session's end, which it renders a notice into. This file is the
// UI's one user of WebSockets.

const (
	// socketReadLimit is the largest message that the browser may send:
	// the API's own limit, which a session's open fits.
	socketReadLimit = 128 << 10
	// apiSocketReadLimit is the largest message that the UI reads from the
	// API's WebSocket, whose output frames are 32 KiB at most.
	apiSocketReadLimit = 1 << 20
	// socketWriteTimeout is the deadline of each write to the browser: one
	// that stops reading is dropped, which ends the API's WebSocket too.
	socketWriteTimeout = 30 * time.Second
	// socketPingEvery and socketPongTimeout keep the browser checked, as
	// the API checks the UI: a browser that doesn't answer a ping in time
	// is gone, and its session ends.
	socketPingEvery   = 15 * time.Second
	socketPongTimeout = 30 * time.Second
	// socketCloseGrace is how long the relay waits for one side to close
	// once the other has, before it drops both.
	socketCloseGrace = 5 * time.Second
	// socketDoneTimeout is how long the relay waits for the API's handler
	// to return, once both sides are closed: the end of a session is
	// stored by then.
	socketDoneTimeout = 10 * time.Second
)

// errOriginRefused refuses a WebSocket that another site's page opened.
var errOriginRefused = errors.New("web: the WebSocket's origin isn't the UI's own")

// checkSocketOrigin returns errOriginRefused unless r, a WebSocket's
// handshake, comes from one of the UI's own pages: its Origin, which
// browsers send with every handshake and pages can't change, must be the
// UI's, with the request's host, over https once cookies are Secure, and
// its Sec-Fetch-Site, when the browser sends one, same-origin.
// http.CrossOriginProtection doesn't check a GET, which a handshake is,
// and the session's cookie, which is SameSite=Lax, goes with a
// cross-site handshake too.
func checkSocketOrigin(r *http.Request, secure bool) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return errOriginRefused
	}
	u, err := url.Parse(origin)
	switch {
	case err != nil || u.Host == "" || u.Path != "" || u.User != nil:
		return errOriginRefused
	case u.Scheme != "https" && (secure || u.Scheme != "http"):
		return errOriginRefused
	case !strings.EqualFold(u.Host, r.Host):
		return errOriginRefused
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return errOriginRefused
	}
	return nil
}

// apiSocket is the API's WebSocket, which the UI opened in process.
type apiSocket struct {
	*websocket.Conn
	// done is closed once the API's handler has returned.
	done <-chan struct{}
}

// socket opens the API's WebSocket at path, below apiPath, of subprotocol,
// under ctx, in process: the API's handler upgrades one end of a pipe, and
// the UI's WebSocket is the other. The handshake carries what every call
// does, and the browser's Origin, so that the API checks it, as it would
// the browser's own handshake. An answer that isn't an upgrade, such as a
// 409, is an *apiError.
func (c *apiClient) socket(ctx context.Context, path, subprotocol string) (*apiSocket, error) {
	if c.h == nil {
		return nil, errors.New("web: the UI has no API handler")
	}
	t := &socketTransport{c: c, path: path, done: make(chan struct{})}
	// Dial's URL only names the API's path: the transport serves it in
	// process.
	conn, resp, err := websocket.Dial(ctx, "ws://master"+apiPath+path, &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: t},
		Subprotocols: []string{subprotocol},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if t.refused != nil {
			return nil, t.refused
		}
		return nil, fmt.Errorf("web: GET %s: %w", path, err)
	}
	if conn.Subprotocol() != subprotocol {
		_ = conn.CloseNow()
		return nil, fmt.Errorf("web: GET %s: the API's WebSocket isn't of %s", path, subprotocol)
	}
	conn.SetReadLimit(apiSocketReadLimit)
	return &apiSocket{Conn: conn, done: t.done}, nil
}

// socketTransport is the http.RoundTripper of a WebSocket's handshake with
// the API, which it serves in process: an upgrade hands the API's handler
// one end of a pipe, and the handshake's answer has the other as its body,
// which websocket.Dial takes as the connection.
type socketTransport struct {
	c    *apiClient
	path string
	// refused is the API's answer that isn't an upgrade, as an error.
	refused *apiError
	// done is closed once the API's handler has returned.
	done chan struct{}
}

// socketHeaders are the headers of a WebSocket's handshake, which the API
// gets as websocket.Dial sets them.
var socketHeaders = []string{"Connection", "Upgrade", "Sec-WebSocket-Version", "Sec-WebSocket-Key", "Sec-WebSocket-Protocol"}

func (t *socketTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	in, err := t.c.request(req.Context(), http.MethodGet, t.path, nil)
	if err != nil {
		close(t.done)
		return nil, err
	}
	for _, name := range socketHeaders {
		for _, v := range req.Header.Values(name) {
			in.Header.Add(name, v)
		}
	}
	if origin := t.c.from.Header.Get("Origin"); origin != "" {
		in.Header.Set("Origin", origin)
	}
	apiEnd, uiEnd := net.Pipe()
	w := &hijackWriter{header: http.Header{}, conn: apiEnd, ready: make(chan struct{})}
	go func() {
		defer close(t.done)
		_ = serveInProcess(t.c.h, w, in)
		w.signal()
		if !w.hijacked {
			_ = apiEnd.Close()
		}
	}()
	select {
	case <-w.ready:
	case <-req.Context().Done():
		_ = uiEnd.Close()
		return nil, req.Context().Err()
	}
	if w.hijacked {
		return &http.Response{Status: "101 Switching Protocols", StatusCode: http.StatusSwitchingProtocols,
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: w.upgraded, Body: uiEnd, Request: req}, nil
	}
	_ = uiEnd.Close()
	rec := &recorder{header: w.header, status: w.status}
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	rec.body.Write(w.body.Bytes())
	t.refused = newAPIError(http.MethodGet, t.path, rec)
	return &http.Response{Status: http.StatusText(rec.status), StatusCode: rec.status, Proto: "HTTP/1.1", ProtoMajor: 1,
		ProtoMinor: 1, Header: w.header, Body: io.NopCloser(bytes.NewReader(w.body.Bytes())), Request: req}, nil
}

// hijackWriter is the http.ResponseWriter of the API's handshake, served
// in process: it keeps an answer that isn't an upgrade, as recorder does,
// and an upgrade hijacks its connection, the API's end of a pipe. ready is
// closed once the handler has hijacked it, or returned.
type hijackWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
	conn   net.Conn
	once   sync.Once
	ready  chan struct{}
	// hijacked is set by the hijack, and upgraded is the header as it was
	// then: the upgrade's answer.
	hijacked bool
	upgraded http.Header
}

func (w *hijackWriter) signal() { w.once.Do(func() { close(w.ready) }) }

func (w *hijackWriter) Header() http.Header { return w.header }

func (w *hijackWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *hijackWriter) Write(b []byte) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(b)
}

func (w *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.hijacked {
		return nil, nil, http.ErrHijacked
	}
	w.hijacked = true
	w.upgraded = w.header.Clone()
	w.signal()
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

// socketRelay relays a browser's WebSocket and the API's, both ways, until
// one of them closes, and closes the other.
type socketRelay struct {
	browser *websocket.Conn
	api     *apiSocket
	// fromAPI returns a text message of the API's as the browser gets it,
	// or, if it's nil, the browser gets each one as it is.
	fromAPI func(msg []byte) []byte
	// cut is the text message that the browser gets last when the API's
	// WebSocket ends without a close, or nil.
	cut []byte
}

// run relays until one side closes, and passes its close on, or until ctx
// is done, then drops both, and waits for the API's handler to return.
func (rl *socketRelay) run(ctx context.Context) {
	// Neither side's reads or writes take ctx: coder/websocket drops the
	// connection when a context is cancelled, while each side's close
	// passes on to the other.
	rctx := context.WithoutCancel(ctx)
	finished := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(finished) }) }
	var wg sync.WaitGroup
	wg.Go(func() {
		defer finish()
		rl.toAPI(rctx)
	})
	wg.Go(func() {
		defer finish()
		rl.toBrowser(rctx)
	})
	wg.Go(func() { rl.ping(rctx, finished) })
	select {
	case <-finished:
	case <-ctx.Done():
	}
	// The side that finished first has closed the other, which gets a
	// moment to pass its close on.
	all := make(chan struct{})
	go func() {
		wg.Wait()
		close(all)
	}()
	grace := time.NewTimer(socketCloseGrace)
	defer grace.Stop()
	select {
	case <-all:
	case <-grace.C:
	}
	_ = rl.browser.CloseNow()
	_ = rl.api.CloseNow()
	<-all
	done := time.NewTimer(socketDoneTimeout)
	defer done.Stop()
	select {
	case <-rl.api.done:
	case <-done.C:
	}
}

// toAPI passes the browser's messages on to the API. Once the browser
// closes, or goes away, it closes the API's WebSocket.
func (rl *socketRelay) toAPI(ctx context.Context) {
	for {
		typ, data, err := rl.browser.Read(ctx)
		if err != nil {
			_ = rl.api.Close(websocket.StatusNormalClosure, "")
			return
		}
		// The API reads only while it can pass input on, as the browser's
		// own WebSocket would be read: no deadline.
		if err := rl.api.Write(ctx, typ, data); err != nil {
			return
		}
	}
}

// toBrowser passes the API's messages on to the browser. Once the API
// closes, it closes the browser's WebSocket with the API's code; a
// WebSocket that ends without a close first sends cut, if there's one.
func (rl *socketRelay) toBrowser(ctx context.Context) {
	for {
		typ, data, err := rl.api.Read(ctx)
		if err != nil {
			code, reason := websocket.CloseStatus(err), ""
			if ce, ok := errors.AsType[websocket.CloseError](err); ok {
				reason = ce.Reason
			}
			if code == -1 || code == websocket.StatusNoStatusRcvd || code == websocket.StatusAbnormalClosure {
				if rl.cut != nil {
					_ = rl.write(ctx, websocket.MessageText, rl.cut)
				}
				code, reason = websocket.StatusInternalError, ""
			}
			_ = rl.browser.Close(code, reason)
			return
		}
		if typ == websocket.MessageText && rl.fromAPI != nil {
			data = rl.fromAPI(data)
		}
		if err := rl.write(ctx, typ, data); err != nil {
			return
		}
	}
}

// write writes a message to the browser, with a deadline.
func (rl *socketRelay) write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	wctx, cancel := context.WithTimeout(ctx, socketWriteTimeout)
	defer cancel()
	return rl.browser.Write(wctx, typ, data)
}

// ping pings the browser every socketPingEvery, until finished is closed:
// one that doesn't answer within socketPongTimeout is dropped, which ends
// the relay.
func (rl *socketRelay) ping(ctx context.Context, finished <-chan struct{}) {
	t := time.NewTicker(socketPingEvery)
	defer t.Stop()
	for {
		select {
		case <-finished:
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, socketPongTimeout)
			err := rl.browser.Ping(pctx)
			cancel()
			if err != nil {
				_ = rl.browser.CloseNow()
				return
			}
		}
	}
}
