// Package api is the master's HTTP API under /api/v1 (DESIGN §5): huma v2
// over net/http, which generates the OpenAPI 3.1 document from the
// operations.
//
// Operations are registered with Register, which applies the conventions to
// each one:
//
//   - it declares its permission, the x-permission extension, and the API
//     admits only the principals of the kinds that the permission allows.
//     The services check the permission itself (DESIGN §3). A session-only
//     operation, x-session-only, refuses personal access tokens (LATER-01);
//   - the handler returns domain types and application errors (apperr),
//     and the API maps the errors to problem+json in one place. An unknown
//     error, or a panic, is a 500 whose cause only the log gets;
//   - its request body is limited to 1 MiB, unless it raises the limit;
//   - it can declare rate limits, and accept an Idempotency-Key.
//
// Every request gets an ID, the client's IP address and a principal, which
// the request package carries to the services, and a line in the log. Lists
// are paginated with ListParams and Page.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/analitika-tech/mylab/internal/master/idempotency"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// BasePath is the path that every operation's path starts with.
const BasePath = "/api/v1"

// bearerAuth is the name of the security scheme of the bearer tokens.
const bearerAuth = "bearerAuth"

// Config configures an API.
type Config struct {
	// Version is the build version, which the document gives as
	// info.version.
	Version string
	// TrustedProxies are the networks of the reverse proxies that the API
	// believes about the client: their X-Forwarded-For gives the client's
	// address, and their X-Request-ID the request's ID
	// (MYLAB_TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
	// Development serves the interactive reference page at /api/v1/docs.
	Development bool
	// Authenticators check the bearer tokens: each one those with its
	// prefix, such as "mls_" (DESIGN §6.1). A token with any other prefix
	// is invalid.
	Authenticators map[string]Authenticator
	// Idempotency keeps the idempotency keys. The operations that are
	// Idempotent need it to serve requests with a key.
	Idempotency *idempotency.Store
	// Now is the clock of the rate limits and the idempotency keys. It's
	// time.Now when nil.
	Now func() time.Time
	// ClusterTypes tell the projects' cluster types, which the operations
	// that declare one check (K8S-01). Without them, nothing is checked.
	ClusterTypes ClusterTypes
	// Notes tell the notes that reference a resource, which its get shows
	// (NOTE-03). Without them, a get shows none.
	Notes NoteLinks
	// MFARequired limits a user without MFA to the operations that are
	// BeforeMFAEnrollment, until they enroll (MYLAB_MFA_REQUIRED,
	// LATER-05).
	MFARequired bool
}

// API is the HTTP API. It serves the paths under /api/v1/.
type API struct {
	cfg  Config
	log  *slog.Logger
	now  func() time.Time
	mux  *http.ServeMux
	huma huma.API
	// shared are the limiters of the shared rate limits, by name.
	shared map[string]sharedLimiter
	// restOfPath is the route, "GET /api/v1/…", of the operation with
	// RestOfPath that Register is registering, or "" (routeMux).
	restOfPath string
}

// New returns an API with this package's operations: GET /api/v1/ping, the
// OpenAPI document at GET /api/v1/openapi.json, and in development the
// reference page. Other packages add theirs with Register.
//
// It panics when an authenticator's prefix isn't lowercase letters followed
// by an underscore.
func New(cfg Config, log *slog.Logger) *API {
	for prefix := range cfg.Authenticators {
		if !validPrefix(prefix) {
			panic(fmt.Sprintf("api: invalid token prefix %q", prefix))
		}
	}
	a := &API{cfg: cfg, log: log, now: cfg.Now, mux: http.NewServeMux(), shared: map[string]sharedLimiter{}}
	if a.now == nil {
		a.now = time.Now
	}
	a.huma = huma.NewAPI(huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI: "3.1.0",
			Info: &huma.Info{
				Title:       "myLab API",
				Version:     cfg.Version,
				Description: apiDescription,
			},
			Components: &huma.Components{
				SecuritySchemes: map[string]*huma.SecurityScheme{
					bearerAuth: {
						Type:        "http",
						Scheme:      "bearer",
						Description: "A token in the Authorization header: Authorization: Bearer mls_… for a session, or mlp_… for a personal access token.",
					},
				},
			},
		},
		// JSON only. "json" also marshals the media types that end in
		// +json, such as application/problem+json.
		Formats: map[string]huma.Format{
			"application/json": huma.DefaultJSONFormat,
			"json":             huma.DefaultJSONFormat,
		},
		DefaultFormat: "application/json",
		Transformers:  []huma.Transformer{prepareProblem},
	}, humago.NewAdapter(routeMux{ServeMux: a.mux, api: a}, ""))
	// huma reads the middlewares when an operation is registered, so they
	// come first.
	a.huma.UseMiddleware(a.authenticate, a.rateLimit, a.clusterType, a.idempotent)
	a.registerMeta()
	if cfg.Development {
		a.mux.HandleFunc("GET "+BasePath+"/docs", serveDocs)
	}
	return a
}

const apiDescription = `The HTTP API of the myLab master.

Requests authenticate with a bearer token. Every operation declares, in
x-permission, the permission that it requires: one of the catalog, or
public, authenticated (any signed-in user), worker, join_token or
join_token_or_authenticated. A personal access token (mlp_) may do only
what its user may do now, what its permissions name, and, with a list of
projects, only in those. The operations that manage the caller's account,
such as its sessions, tokens and personal settings, are marked
x-session-only: a token gets 403 session_required from them. A project's
endpoint that belongs to one
cluster type declares it in x-cluster-type, swarm, kubernetes or bare-metal: in a
project of another type, it answers 422 cluster_type_mismatch.

Errors are RFC 9457 problem details (application/problem+json), with a
stable snake_case code, and in errors the fields at fault. Every response
has an X-Request-ID header, which errors give as their instance.`

// Huma returns the huma API, for an operation that Register can't express.
// It must still declare x-permission, and the middleware rejects its
// requests unless Register set it up: it's for documentation, and for
// tests.
func (a *API) Huma() huma.API {
	return a.huma
}

// OpenAPI returns the OpenAPI document.
func (a *API) OpenAPI() *huma.OpenAPI {
	return a.huma.OpenAPI()
}

// Document returns the OpenAPI document as indented JSON. Unlike
// json.Marshal, it leaves <, > and & as they are, for people who read it.
// It fails when the document links to a schema that it doesn't have
// (checkSchemaLinks).
func (a *API) Document() ([]byte, error) {
	raw, err := json.Marshal(a.huma.OpenAPI())
	if err != nil {
		return nil, err
	}
	// huma's marshalers escape HTML characters themselves, so the document
	// has to go through a decoding to lose those escapes.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if err := checkSchemaLinks(doc); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// state is what the API knows about a request while serving it. The context
// carries a pointer to it, so that the access log sees the principal that
// the middleware sets.
type state struct {
	info request.Info
	log  *slog.Logger
	// secrets are the Secret fields that the request's body held, which
	// are wiped when the request ends.
	secrets []secret.Value
}

// wipeSecrets wipes the Secret fields that the request's body held.
func (st *state) wipeSecrets() {
	for _, s := range st.secrets {
		s.Wipe()
	}
	st.secrets = nil
}

type stateKey struct{}

// stateOf returns the state of the request that ctx serves. Without one, as
// for a request that didn't come through ServeHTTP, it's a new state.
func stateOf(ctx context.Context) *state {
	if st, ok := ctx.Value(stateKey{}).(*state); ok {
		return st
	}
	return &state{info: request.FromContext(ctx), log: slog.Default()}
}

// ServeHTTP serves an API request: it gives the request its ID, client IP
// address and principal, sets the headers of every API response, recovers
// from panics, answers the paths of no operation with a problem, and logs
// the request.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	peer := peerAddr(r.RemoteAddr)
	st := &state{
		info: request.Info{
			ID:        requestID(r.Header.Values("X-Request-ID"), trusted(peer, a.cfg.TrustedProxies)),
			ClientIP:  clientIP(peer, r.Header.Values("X-Forwarded-For"), a.cfg.TrustedProxies),
			UserAgent: r.UserAgent(),
		},
		log: a.log,
	}
	// Whether or not a handler used them, as when the request failed
	// validation, and even when it panicked.
	defer st.wipeSecrets()
	// The headers that the server set before the API, to restore after a
	// panic.
	before := w.Header().Clone()
	rw := &responseWriter{ResponseWriter: w}
	setHeaders(rw.Header(), st.info.ID)
	ctx := request.NewContext(context.WithValue(r.Context(), stateKey{}, st), st.info)
	r = r.WithContext(ctx)

	var route string
	defer func() {
		v := recover()
		abort := v != nil
		if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			// The handler aborts the response on purpose.
			v = nil
		}
		if v != nil {
			a.log.Error("panic serving an API request",
				"request_id", st.info.ID,
				"route", route,
				"panic", fmt.Sprint(v),
				"stack", string(debug.Stack()),
			)
			if rw.status == 0 {
				h := rw.Header()
				clear(h)
				maps.Copy(h, before)
				setHeaders(h, st.info.ID)
				writeProblem(rw, internalProblem(st.info.ID))
				abort = false
			}
		}
		a.logRequest(r, rw, route, st, start)
		if abort {
			// The response started, and can't become an error: abort it,
			// so that the client sees it fail rather than end early.
			panic(http.ErrAbortHandler)
		}
	}()

	h, pattern := a.mux.Handler(r)
	if pattern == "" {
		a.serveUnmatched(rw, r, h)
		return
	}
	_, route, _ = strings.Cut(pattern, " ")
	a.mux.ServeHTTP(rw, r)
}

// setHeaders sets the headers of every API response.
func setHeaders(h http.Header, id string) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Request-ID", id)
}

// serveUnmatched answers a request that no operation matches, which h, the
// mux's handler for it, answers with a 404 or a 405, with a problem of the
// same status.
func (a *API) serveUnmatched(w http.ResponseWriter, r *http.Request, h http.Handler) {
	rec := &headerRecorder{header: http.Header{}}
	h.ServeHTTP(rec, r)
	id := request.FromContext(r.Context()).ID
	if rec.status == http.StatusMethodNotAllowed {
		w.Header()["Allow"] = rec.header["Allow"]
		writeProblem(w, newProblem(http.StatusMethodNotAllowed, "", "the endpoint doesn't support the method "+r.Method, id))
		return
	}
	writeProblem(w, newProblem(http.StatusNotFound, "", "no endpoint has this path", id))
}

// headerRecorder is a ResponseWriter that keeps the status and the headers,
// and drops the body.
type headerRecorder struct {
	header http.Header
	status int
}

func (r *headerRecorder) Header() http.Header         { return r.header }
func (r *headerRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *headerRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

// logRequest writes the access log line of a request. It has no headers, no
// query and no body, which may hold credentials.
func (a *API) logRequest(r *http.Request, w *responseWriter, route string, st *state, start time.Time) {
	status := w.status
	if status == 0 {
		status = http.StatusOK // what net/http sends when the handler wrote nothing
	}
	size := w.bytes
	if r.Method == http.MethodHead {
		size = 0 // net/http drops the body of a response to HEAD
	}
	var clientIP, patID string
	if st.info.ClientIP.IsValid() {
		clientIP = st.info.ClientIP.String()
	}
	// A personal access token by its ID, beside its user (LATER-01): the
	// key isn't token_id, which the log's redactor would mask.
	if t := st.info.Principal.Token; t != nil {
		patID = t.ID
	}
	a.log.LogAttrs(r.Context(), slog.LevelInfo, "api request",
		slog.String("method", r.Method),
		slog.String("route", route),
		slog.Int("status", status),
		slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
		slog.Int64("bytes", size),
		slog.String("request_id", st.info.ID),
		slog.String("principal_kind", st.info.Principal.Kind.String()),
		slog.String("principal_id", st.info.Principal.ID),
		slog.String("pat_id", patID),
		slog.String("client_ip", clientIP),
	)
}

// responseWriter records the status and the size of a response.
type responseWriter struct {
	http.ResponseWriter
	// status is the status of the response once its header is written,
	// and 0 before.
	status int
	bytes  int64
}

func (w *responseWriter) WriteHeader(code int) {
	if w.status == 0 && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Flush sends what the response has so far, for streams.
func (w *responseWriter) Flush() {
	_ = w.FlushError()
}

// FlushError sends what the response has so far, for streams, and returns
// the error of the ResponseWriter underneath, which http.ResponseController
// reports.
func (w *responseWriter) FlushError() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap returns the ResponseWriter underneath, for http.ResponseController.
func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
