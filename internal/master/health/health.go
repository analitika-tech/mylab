// Package health serves the endpoints outside /api/v1 that orchestrators and
// operators poll (DESIGN §4): GET /healthz, /readyz and /version. It also
// holds the readiness checks that the master's components register.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
)

// checkTimeout bounds the readiness checks. The image's healthcheck gives
// /readyz 3s (REL-01), so they must finish well within that.
const checkTimeout = 2 * time.Second

// The statuses that /healthz and /readyz report, overall and per check.
const (
	statusOK     = "ok"
	statusFailed = "failed"
)

// A Check reports whether a component is ready, with an error when it isn't.
// /readyz logs the error but never serves it, since it can carry internal
// details.
type Check func(ctx context.Context) error

// Checks are the readiness checks, each under a name. The zero value has
// none. Checks are safe for concurrent use.
type Checks struct {
	mu     sync.Mutex
	checks map[string]Check
}

// Register adds check under name, which /readyz reports it under. It panics
// when name is empty or already taken, or check is nil, since that's a
// wiring mistake.
func (c *Checks) Register(name string, check Check) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" || check == nil {
		panic("health: readiness check without a name or a function")
	}
	if _, ok := c.checks[name]; ok {
		panic(fmt.Sprintf("health: readiness check %q registered twice", name))
	}
	if c.checks == nil {
		c.checks = make(map[string]Check)
	}
	c.checks[name] = check
}

// run runs every check concurrently within checkTimeout, and returns their
// errors by name: nil for a check that passed.
func (c *Checks) run(ctx context.Context) map[string]error {
	c.mu.Lock()
	checks := maps.Clone(c.checks)
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	type result struct {
		name string
		err  error
	}
	// Buffered, so that a check that outlives the timeout can still finish.
	results := make(chan result, len(checks))
	errs := make(map[string]error, len(checks))
	for name, check := range checks {
		errs[name] = errTimeout // until it reports
		go func() { results <- result{name, runCheck(ctx, check)} }()
	}
	for range len(checks) {
		select {
		case res := <-results:
			errs[res.name] = res.err
		case <-ctx.Done():
			return errs
		}
	}
	return errs
}

var errTimeout = fmt.Errorf("didn't finish within %v", checkTimeout)

// runCheck runs check and turns a panic into an error: the check runs in a
// goroutine of its own, where a panic would crash the master.
func runCheck(ctx context.Context, check Check) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return check(ctx)
}

// Version is what GET /version serves: the build information and the
// versions that workers must match.
type Version struct {
	buildinfo.Info
	// ProtocolVersions are the worker protocol versions that the master
	// speaks (DESIGN §9).
	ProtocolVersions []int `json:"protocol_versions"`
	// WorkerVersion is the version of the worker binaries that the master
	// serves, from their VERSION, and MinWorkerVersion the oldest worker
	// that it accepts (WRK-05).
	WorkerVersion    string `json:"worker_version"`
	MinWorkerVersion string `json:"min_worker_version"`
	// CLIVersion is the version of the labctl binaries that the master
	// serves, from their VERSION, or "" when it can't serve them (REL-03).
	CLIVersion string `json:"cli_version"`
	// Source is the URL of the master's source, which AGPL-3.0 asks it to
	// offer its users (REL-09): MYLAB_SOURCE_URL, or the build's own in
	// mylab's repository.
	Source string `json:"source"`
}

// Register adds the endpoints to mux:
//
//   - GET /healthz answers {"status":"ok"} while the process is alive.
//   - GET /readyz runs the checks and answers {"status", "checks": {name:
//     status}}, where a status is "ok" or "failed". The code is 200 when
//     every check passed, and 503 otherwise. Failures are logged to log.
//   - GET /version answers version.
//
// GET routes also answer HEAD. Responses are never cached.
func Register(mux *http.ServeMux, log *slog.Logger, checks *Checks, version Version) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": statusOK})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		code, body := readiness(r.Context(), log, checks)
		writeJSON(w, code, body)
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, version)
	})
}

// readinessBody is the body of a /readyz response.
type readinessBody struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

// readiness runs the checks and returns the /readyz status code and body.
func readiness(ctx context.Context, log *slog.Logger, checks *Checks) (int, readinessBody) {
	errs := checks.run(ctx)
	code := http.StatusOK
	body := readinessBody{Status: statusOK, Checks: make(map[string]string, len(errs))}
	for name, err := range errs {
		if err == nil {
			body.Checks[name] = statusOK
			continue
		}
		code = http.StatusServiceUnavailable
		body.Status = statusFailed
		body.Checks[name] = statusFailed
		if !errors.Is(ctx.Err(), context.Canceled) { // the client is gone otherwise
			log.WarnContext(ctx, "readiness check failed", "check", name, "error", err.Error())
		}
	}
	return code, body
}

// writeJSON writes v as a JSON response with the status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}
