// Package httpserver runs the master's HTTP server (DESIGN §4) as a
// lifecycle component. It applies the timeouts and limits, terminates TLS
// when the master does that itself, and shuts down gracefully: it stops
// accepting connections, ends the long-lived streams, and waits for the
// requests in flight.
package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// The server's limits. There are no read or write timeouts for whole
// requests, since they would cut off streams. A handler that needs one sets
// it with http.ResponseController.
const (
	// Request headers must arrive within readHeaderTimeout, and are capped
	// at maxHeaderBytes.
	readHeaderTimeout = 10 * time.Second
	maxHeaderBytes    = 64 << 10
	// Idle keep-alive connections close after idleTimeout.
	idleTimeout = 120 * time.Second
)

// ErrShuttingDown is the cause of a stream context's cancellation when the
// server shuts down, as context.Cause reports it. A stream can use it to tell
// its client why it ends, as the gateway does with close code 1001.
var ErrShuttingDown = errors.New("the server is shutting down")

// Config says where and how a Server listens.
type Config struct {
	// Addr is the TCP address to listen on, host:port.
	Addr string
	// CertFile and KeyFile, when set, are the PEM files of the certificate
	// chain and the private key: the server terminates TLS itself, with TLS
	// 1.2 or later. Otherwise it serves plain HTTP.
	CertFile, KeyFile string
}

// Server is the master's HTTP server. It's a lifecycle.Failer: it fails when
// it stops serving on its own.
type Server struct {
	cfg    Config
	log    *slog.Logger
	srv    *http.Server
	failed chan error
	served chan struct{} // closed when Serve returns; nil before Start
}

// New returns a Server that serves h, with the headers of every response. It
// doesn't listen until Start.
func New(cfg Config, h http.Handler, log *slog.Logger) *Server {
	// Every request's context carries streams, and StreamContext ties the
	// streams to it. Shutdown cancels it after closing the listeners.
	streams, endStreams := context.WithCancelCause(context.Background())
	base := context.WithValue(context.Background(), streamsKey{}, streams)
	s := &Server{
		cfg:    cfg,
		log:    log,
		failed: make(chan error, 1),
	}
	s.srv = &http.Server{
		Handler:           securityHeaders(h),
		ReadHeaderTimeout: readHeaderTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return base },
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	s.srv.RegisterOnShutdown(func() { endStreams(ErrShuttingDown) })
	return s
}

// securityHeaders sets the headers of every response (DESIGN §5): browsers
// mustn't guess a response's media type, and mustn't send the master's URLs
// to other sites as the Referer.
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

// Start loads the TLS key pair, if there's one, listens, and serves in the
// background.
func (s *Server) Start(ctx context.Context) error {
	if s.cfg.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(s.cfg.CertFile, s.cfg.KeyFile)
		if err != nil {
			return fmt.Errorf("load the TLS key pair: %w", err)
		}
		s.srv.TLSConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	s.served = make(chan struct{})
	// Before serving, which configures HTTP/2 and so writes to s.srv's
	// fields: TLSConfig among them.
	s.log.Info("HTTP server listening", "addr", ln.Addr().String(), "tls", s.srv.TLSConfig != nil)
	go s.serve(ln)
	return nil
}

// serve serves on ln until the server shuts down, or fails.
func (s *Server) serve(ln net.Listener) {
	defer close(s.served)
	var err error
	if s.srv.TLSConfig != nil {
		err = s.srv.ServeTLS(ln, "", "") // the key pair is in TLSConfig
	} else {
		err = s.srv.Serve(ln)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		s.failed <- err
	}
}

// Failed returns a channel that receives the error that stopped the server
// from serving, other than a shutdown.
func (s *Server) Failed() <-chan error {
	return s.failed
}

// Stop stops accepting connections, cancels every stream context, and waits
// for the requests in flight until ctx is done. Then it closes the
// connections that are left, and reports that it had to.
func (s *Server) Stop(ctx context.Context) error {
	err := s.srv.Shutdown(ctx)
	if err != nil {
		_ = s.srv.Close()
		err = fmt.Errorf("closed the connections still active: %w", err)
	}
	if s.served != nil {
		<-s.served
	}
	return err
}

type streamsKey struct{}

// StreamContext returns the context for a long-lived stream served on r, such
// as SSE or a WebSocket, and the function that releases it when the stream
// ends. The context is canceled when the request's is, and also when the
// server shuts down, with the cause ErrShuttingDown. Without that, shutdown
// would wait the full 30s for the stream (DESIGN §4), so every long-lived
// stream must run under this context.
//
// Outside a Server, as in a handler test, it's a child of the request's
// context only.
func StreamContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(r.Context())
	streams, ok := r.Context().Value(streamsKey{}).(context.Context)
	if !ok {
		return ctx, func() { cancel(context.Canceled) }
	}
	stop := context.AfterFunc(streams, func() { cancel(context.Cause(streams)) })
	return ctx, func() {
		stop()
		cancel(context.Canceled)
	}
}
