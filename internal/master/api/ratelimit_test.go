package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
)

// registerLimited registers GET /api/v1/limited, public, with the limits.
func registerLimited(ta *testAPI, limits ...api.RateLimit) {
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "limited", Method: http.MethodGet, Path: "/api/v1/limited"},
		Permission: api.Public,
		RateLimits: limits,
	}, whoamiHandler)
}

// getFrom serves a GET of target from the client IP, with the token when
// it's not empty.
func (ta *testAPI) getFrom(t *testing.T, target, ip, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequest(t, http.MethodGet, target, "")
	req.RemoteAddr = ip + ":1234"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return ta.serve(req)
}

// checkRateLimited fails the test unless the response is a 429 that says to
// retry after the seconds.
func checkRateLimited(t *testing.T, rec *httptest.ResponseRecorder, retryAfter string) {
	t.Helper()
	checkProblem(t, rec, http.StatusTooManyRequests, "rate_limited")
	if got := rec.Header().Get("Retry-After"); got != retryAfter {
		t.Errorf("Retry-After = %q, want %q", got, retryAfter)
	}
}

func TestRateLimitPerClientIP(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerLimited(ta, api.RateLimit{Limit: ratelimit.Limit{Count: 2, Per: time.Minute}})
	const client, other = "198.51.100.1", "198.51.100.2"

	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, ""), http.StatusOK)
	// Per client IP, whoever the principal is.
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, ""), "30")
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", other, ""), http.StatusOK)

	// A token comes back every 30 seconds.
	ta.clock.Add(29 * time.Second)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, ""), "1")
	ta.clock.Add(time.Second)
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, ""), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, ""), "30")

	// Other operations have no limit.
	for range 5 {
		checkStatus(t, ta.getFrom(t, "/api/v1/ping", client, ""), http.StatusOK)
	}
}

func TestRateLimitPerPrincipal(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerLimited(ta, api.RateLimit{Limit: ratelimit.Limit{Count: 1, Per: time.Minute}, By: api.PerPrincipal})
	const client, other = "198.51.100.1", "198.51.100.2"

	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken), http.StatusOK)
	// The same user from elsewhere.
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", other, userToken), "60")
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken2), http.StatusOK)
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, workerToken), http.StatusOK)
	// Anonymous requests count per client IP.
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, ""), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, ""), "60")
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", other, ""), http.StatusOK)
}

func TestRateLimitKeyString(t *testing.T) {
	for k, want := range map[api.RateLimitKey]string{
		api.PerClientIP:  "client IP address",
		api.PerPrincipal: "principal",
		7:                "RateLimitKey(7)",
	} {
		if got := k.String(); got != want {
			t.Errorf("RateLimitKey(%d).String() = %q, want %q", uint8(k), got, want)
		}
	}
}

func TestRateLimitShared(t *testing.T) {
	ta := newAPI(t, api.Config{})
	shared := api.RateLimit{Limit: ratelimit.Limit{Count: 2, Per: time.Minute}, By: api.PerPrincipal, Shared: "tests"}
	for _, path := range []string{"/api/v1/one", "/api/v1/two"} {
		api.Register(ta.API, api.Operation{
			Operation:  huma.Operation{OperationID: path[len("/api/v1/"):], Method: http.MethodGet, Path: path},
			Permission: api.Public,
			RateLimits: []api.RateLimit{shared},
		}, whoamiHandler)
	}
	// Another limit of its own, as large.
	registerLimited(ta, api.RateLimit{Limit: shared.Limit, By: api.PerPrincipal})
	const client = "198.51.100.1"

	// The requests of both operations count together, per principal.
	checkStatus(t, ta.getFrom(t, "/api/v1/one", client, userToken), http.StatusOK)
	checkStatus(t, ta.getFrom(t, "/api/v1/two", client, userToken), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/one", client, userToken), "30")
	checkRateLimited(t, ta.getFrom(t, "/api/v1/two", client, userToken), "30")
	checkStatus(t, ta.getFrom(t, "/api/v1/two", client, userToken2), http.StatusOK)
	// The operation with a limit of its own counts apart.
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken), http.StatusOK)
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, userToken), "30")
}

func TestRateLimits(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerLimited(ta,
		api.RateLimit{Limit: ratelimit.Limit{Count: 3, Per: time.Minute}},
		api.RateLimit{Limit: ratelimit.Limit{Count: 1, Per: time.Hour}, By: api.PerPrincipal},
	)
	const client = "198.51.100.1"
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken), http.StatusOK)
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, userToken), "3600")
	checkStatus(t, ta.getFrom(t, "/api/v1/limited", client, userToken2), http.StatusOK)
	// The refused request counted against the client IP's limit too.
	checkRateLimited(t, ta.getFrom(t, "/api/v1/limited", client, workerToken), "20")
}
