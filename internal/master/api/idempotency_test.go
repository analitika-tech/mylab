package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/idempotency"
	"github.com/analitika-tech/myLab/internal/master/store/storetest"
)

type startRunInput struct {
	ProjectID string `path:"project_id"`
	Body      struct {
		Playbook string `json:"playbook"`
	}
}

type startRunOutput struct {
	Location string   `header:"Location"`
	Link     []string `header:"Link"`
	Body     struct {
		Run int `json:"run"`
	}
}

// runs is an API with an idempotent operation that starts runs:
// POST /api/v1/projects/{project_id}/runs, which answers 202 with the run's
// number. The playbook "conflict" fails with a 409, and "panic" panics.
type runs struct {
	*testAPI
	started atomic.Int32
	// hold, when set, makes the handler wait until it's closed, after
	// closing entered.
	hold, entered chan struct{}
}

func newRuns(t *testing.T, store *idempotency.Store) *runs {
	t.Helper()
	r := &runs{testAPI: newAPI(t, api.Config{Idempotency: store})}
	api.Register(r.API, api.Operation{
		Operation: huma.Operation{
			OperationID:   "start-run",
			Method:        http.MethodPost,
			Path:          "/api/v1/projects/{project_id}/runs",
			DefaultStatus: http.StatusAccepted,
		},
		Permission: "playbook_runs.execute",
		Idempotent: true,
	}, func(_ context.Context, in *startRunInput) (*startRunOutput, error) {
		n := int(r.started.Add(1))
		if r.hold != nil {
			close(r.entered)
			<-r.hold
		}
		switch in.Body.Playbook {
		case "conflict":
			return nil, apperr.New(apperr.Conflict, "run_in_progress", "a run of the playbook is in progress")
		case "panic":
			panic("the handler failed")
		}
		out := &startRunOutput{
			Location: fmt.Sprintf("/api/v1/runs/%d", n),
			Link:     []string{fmt.Sprintf(`</api/v1/runs/%d/logs>; rel="logs"`, n), fmt.Sprintf(`</api/v1/runs/%d/tasks>; rel="tasks"`, n)},
		}
		out.Body.Run = n
		return out, nil
	})
	return r
}

func newStore(t *testing.T) *idempotency.Store {
	t.Helper()
	return idempotency.NewStore(storetest.New(t))
}

// post starts a run of the playbook in the project, as the holder of the
// token, with the key when it's not empty.
func (r *runs) post(t *testing.T, token, key, project, playbook string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequest(t, http.MethodPost, "/api/v1/projects/"+project+"/runs", `{"playbook":"`+playbook+`"}`)
	req.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return r.serve(req)
}

// checkRun fails the test unless the response is the 202 of the run, and
// replayed or not.
func checkRun(t *testing.T, rec *httptest.ResponseRecorder, run int, replayed bool) {
	t.Helper()
	checkStatus(t, rec, http.StatusAccepted)
	if got := decode[struct{ Run int }](t, rec).Run; got != run {
		t.Errorf("run = %d, want %d", got, run)
	}
	if got, want := rec.Header().Get("Location"), fmt.Sprintf("/api/v1/runs/%d", run); got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
	wantLinks := []string{fmt.Sprintf(`</api/v1/runs/%d/logs>; rel="logs"`, run), fmt.Sprintf(`</api/v1/runs/%d/tasks>; rel="tasks"`, run)}
	if got := rec.Header().Values("Link"); !slices.Equal(got, wantLinks) {
		t.Errorf("Link = %q, want %q", got, wantLinks)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	wantReplayed := ""
	if replayed {
		wantReplayed = "true"
	}
	if got := rec.Header().Get("Idempotent-Replayed"); got != wantReplayed {
		t.Errorf("Idempotent-Replayed = %q, want %q", got, wantReplayed)
	}
}

func TestIdempotentReplay(t *testing.T) {
	r := newRuns(t, newStore(t))
	first := r.post(t, userToken, "key-1", "p1", "deploy")
	checkRun(t, first, 1, false)

	again := r.post(t, userToken, "key-1", "p1", "deploy")
	checkRun(t, again, 1, true)
	if r.started.Load() != 1 {
		t.Errorf("the handler ran %d times, want once", r.started.Load())
	}
	if again.Body.String() != first.Body.String() {
		t.Errorf("the replay's body is %s, want %s", again.Body, first.Body)
	}
	// The replay is a request of its own.
	if a, b := first.Header().Get("X-Request-ID"), again.Header().Get("X-Request-ID"); a == b || b == "" {
		t.Errorf("the replay's X-Request-ID is %q, and the first's %q", b, a)
	}
	if got := again.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the replay's Cache-Control = %q, want no-store", got)
	}

	// Keys belong to their principal.
	checkRun(t, r.post(t, userToken2, "key-1", "p1", "deploy"), 2, false)
	// Requests without a key run every time.
	checkRun(t, r.post(t, userToken, "", "p1", "deploy"), 3, false)
	checkRun(t, r.post(t, userToken, "", "p1", "deploy"), 4, false)
	// A new key runs.
	checkRun(t, r.post(t, userToken, "key-2", "p1", "deploy"), 5, false)
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, true)
	// A personal access token of the same user has keys of its own: it
	// never gets the answer stored for its user's session (LATER-01).
	checkRun(t, r.post(t, patToken, "key-1", "p1", "deploy"), 6, false)
	checkRun(t, r.post(t, patToken, "key-1", "p1", "deploy"), 6, true)
}

func TestIdempotencyKeyReused(t *testing.T) {
	r := newRuns(t, newStore(t))
	api.Register(r.API, api.Operation{
		Operation: huma.Operation{
			OperationID: "start-deployment",
			Method:      http.MethodPost,
			Path:        "/api/v1/projects/{project_id}/deployments",
		},
		Permission: "deployments.create",
		Idempotent: true,
	}, func(context.Context, *startRunInput) (*startRunOutput, error) {
		t.Error("the deployment started")
		return &startRunOutput{}, nil
	})
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, false)

	tests := []struct {
		name    string
		path    string
		project string
		body    string
	}{
		{"another body", "runs", "p1", `{"playbook":"rollback"}`},
		{"the same body, written otherwise", "runs", "p1", `{"playbook": "deploy"}`},
		{"another path", "runs", "p2", `{"playbook":"deploy"}`},
		{"another operation", "deployments", "p1", `{"playbook":"deploy"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest(t, http.MethodPost, "/api/v1/projects/"+tt.project+"/"+tt.path, tt.body)
			p := checkProblem(t, r.serve(withToken(req, userToken, "key-1")), http.StatusUnprocessableEntity, "idempotency_key_reused")
			if len(p.Errors) != 1 || p.Errors[0].Location != "header.Idempotency-Key" {
				t.Errorf("errors = %+v, want one about header.Idempotency-Key", p.Errors)
			}
		})
	}
	if r.started.Load() != 1 {
		t.Errorf("the handler ran %d times, want once", r.started.Load())
	}
	// The key still replays its own request.
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, true)
}

// withToken sets the request's bearer token and idempotency key.
func withToken(req *http.Request, token, key string) *http.Request {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	return req
}

func TestIdempotencyKeyInProgress(t *testing.T) {
	r := newRuns(t, newStore(t))
	r.hold, r.entered = make(chan struct{}), make(chan struct{})
	var first *httptest.ResponseRecorder
	var wg sync.WaitGroup
	wg.Go(func() {
		first = r.post(t, userToken, "key-1", "p1", "deploy")
	})
	<-r.entered

	checkProblem(t, r.post(t, userToken, "key-1", "p1", "deploy"), http.StatusConflict, "idempotency_key_in_progress")
	close(r.hold)
	wg.Wait()
	checkRun(t, first, 1, false)
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, true)
}

func TestIdempotencyFailuresAreNotStored(t *testing.T) {
	r := newRuns(t, newStore(t))
	for i := range 2 {
		rec := r.post(t, userToken, "key-1", "p1", "conflict")
		checkProblem(t, rec, http.StatusConflict, "run_in_progress")
		if got := rec.Header().Get("Idempotent-Replayed"); got != "" {
			t.Errorf("try %d: Idempotent-Replayed = %q, want none", i+1, got)
		}
	}
	if r.started.Load() != 2 {
		t.Errorf("the handler ran %d times, want twice: a failure isn't stored", r.started.Load())
	}

	// A panic frees the key too.
	checkProblem(t, r.post(t, userToken, "key-2", "p1", "panic"), http.StatusInternalServerError, "internal_error")
	checkProblem(t, r.post(t, userToken, "key-2", "p1", "panic"), http.StatusInternalServerError, "internal_error")
	if r.started.Load() != 4 {
		t.Errorf("the handler ran %d times, want 4: a panic isn't stored", r.started.Load())
	}

	// A request that fails validation doesn't take the key either.
	req := withToken(newRequest(t, http.MethodPost, "/api/v1/projects/p1/runs", `{"playbook":7}`), userToken, "key-3")
	checkProblem(t, r.serve(req), http.StatusUnprocessableEntity, "validation_failed")
	checkRun(t, r.post(t, userToken, "key-3", "p1", "deploy"), 5, false)
}

func TestIdempotencyKeyExpiry(t *testing.T) {
	r := newRuns(t, newStore(t))
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, false)
	r.clock.Add(idempotency.TTL)
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 1, true)
	r.clock.Add(time.Second)
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 2, false)
	// The key starts again, with its new request.
	checkRun(t, r.post(t, userToken, "key-1", "p1", "deploy"), 2, true)
}

func TestInvalidIdempotencyKey(t *testing.T) {
	r := newRuns(t, newStore(t))
	for name, keys := range map[string][]string{
		"too long":    {strings.Repeat("k", 256)},
		"not ASCII":   {"clé"},
		"control":     {"key\x7f"},
		"two headers": {"key-1", "key-2"},
		"empty":       {""},
	} {
		t.Run(name, func(t *testing.T) {
			req := newRequest(t, http.MethodPost, "/api/v1/projects/p1/runs", `{"playbook":"deploy"}`)
			req.Header.Set("Authorization", "Bearer "+userToken)
			for _, k := range keys {
				req.Header.Add("Idempotency-Key", k)
			}
			p := checkProblem(t, r.serve(req), http.StatusUnprocessableEntity, "validation_failed")
			if len(p.Errors) != 1 || p.Errors[0].Location != "header.Idempotency-Key" {
				t.Errorf("errors = %+v, want one about header.Idempotency-Key", p.Errors)
			}
		})
	}
	if r.started.Load() != 0 {
		t.Errorf("the handler ran %d times, want never", r.started.Load())
	}
	// The longest key, and spaces, are fine.
	checkRun(t, r.post(t, userToken, strings.Repeat("k", 255), "p1", "deploy"), 1, false)
	checkRun(t, r.post(t, userToken, "a key with spaces", "p1", "deploy"), 2, false)
}

func TestIdempotentBodyLimit(t *testing.T) {
	r := newRuns(t, newStore(t))
	body := `{"playbook":"deploy"` + strings.Repeat(" ", api.DefaultMaxBodyBytes) + `}`
	req := withToken(newRequest(t, http.MethodPost, "/api/v1/projects/p1/runs", body), userToken, "key-1")
	checkProblem(t, r.serve(req), http.StatusRequestEntityTooLarge, "body_too_large")
	if r.started.Load() != 0 {
		t.Errorf("the handler ran %d times, want never", r.started.Load())
	}
}

func TestIdempotencyWithoutStore(t *testing.T) {
	r := newRuns(t, nil)
	// Without a key, the operation works.
	checkRun(t, r.post(t, userToken, "", "p1", "deploy"), 1, false)
	checkProblem(t, r.post(t, userToken, "key-1", "p1", "deploy"), http.StatusInternalServerError, "internal_error")
	if !strings.Contains(r.logs.String(), "no idempotency store") {
		t.Errorf("the log doesn't say why:\n%s", r.logs)
	}
}
