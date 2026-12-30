package cijobsapi_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/cijobs/cijobsapi"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/forge/forgeapi"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

// hooks is the API with a connection of GitHub's, and its secret.
type hooks struct {
	http.Handler
	t            *testing.T
	log          *strings.Builder
	path, secret string
}

func newHooks(t *testing.T) *hooks {
	t.Helper()
	w := testworld.New(t)
	owner := w.User(t)
	project := w.ProjectOf(t, owner, "bare-metal")
	h := &hooks{t: t, log: &strings.Builder{}}
	log := slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := cijobs.New(cijobs.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: log,
		Publisher: cijobsapi.NewPublisher(events.New()), PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}})
	c, secret, err := s.Connect(testworld.As(t.Context(), owner), project, cijobs.NewConnection{Forge: "github"})
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{}, log)
	cijobsapi.RegisterCIJobs(a, s)
	h.Handler, h.path, h.secret = a, "/api/v1/ci-jobs/hooks/"+c.ID, secret
	return h
}

// deliver posts the body to the path, signed with the secret unless it's "",
// and returns the answer without the ID of its request.
func (h *hooks) deliver(path, secret, contentType, event string, body []byte) (int, string) {
	h.t.Helper()
	r := httptest.NewRequestWithContext(h.t.Context(), http.MethodPost, path, strings.NewReader(string(body)))
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("X-GitHub-Event", event)
	if secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		h.t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	delete(answer, "instance")
	return w.Code, fmt.Sprint(answer)
}

const job = `{"workflow_job": {"id": 1, "run_id": 1, "run_attempt": 1, "name": "PAYLOAD-NAME", "status": "queued"},
	"repository": {"full_name": "acme/PAYLOAD-REPOSITORY"}}`

// An unknown connection, an ID that's none, and a bad or missing signature
// get the same answer; a body over the limit a 413; and nothing of a payload
// gets in the log.
func TestHook(t *testing.T) {
	h := newHooks(t)
	const asJSON, asForm = "application/json", "application/x-www-form-urlencoded"
	status, refused := h.deliver(h.path, "", asJSON, "workflow_job", []byte(job))
	if status != http.StatusUnauthorized || !strings.Contains(refused, "bad_signature") {
		t.Errorf("without a signature: %d %s", status, refused)
	}
	for name, d := range map[string]struct{ path, secret string }{
		"a bad signature":       {h.path, "another"},
		"an unknown connection": {"/api/v1/ci-jobs/hooks/01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f", h.secret},
		"no ID":                 {"/api/v1/ci-jobs/hooks/x", h.secret},
	} {
		if s, got := h.deliver(d.path, d.secret, asJSON, "workflow_job", []byte(job)); s != status || got != refused {
			t.Errorf("%s: %d %s, want the same as without a signature: %s", name, s, got, refused)
		}
	}
	form := "payload=" + url.QueryEscape(job)
	for _, d := range []struct {
		contentType, event, body, want string
		status                         int
	}{
		{asJSON, "workflow_job", job, "accepted", http.StatusOK},
		{asJSON, "workflow_job", job, "accepted", http.StatusOK},
		{asForm, "workflow_job", form, "accepted", http.StatusOK},
		{asJSON, "ping", `{"zen": "PAYLOAD-ZEN"}`, "ignored", http.StatusOK},
		{asJSON, "push", `{"ref": "PAYLOAD-REF"}`, "ignored", http.StatusOK},
		{asJSON, "workflow_job", `{"PAYLOAD-BROKEN`, "invalid_payload", http.StatusUnprocessableEntity},
		{asJSON, "workflow_job", strings.Repeat(" ", forgeapi.MaxBytes+1), "", http.StatusRequestEntityTooLarge},
	} {
		if s, got := h.deliver(h.path, h.secret, d.contentType, d.event, []byte(d.body)); s != d.status || !strings.Contains(got, d.want) {
			t.Errorf("%s %.40s: %d %s, want %d %s", d.event, d.body, s, got, d.status, d.want)
		}
	}
	if log := h.log.String(); strings.Contains(log, "PAYLOAD") || strings.Contains(log, h.secret) {
		t.Errorf("the log holds a payload or the secret:\n%s", log)
	}
}
