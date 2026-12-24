package gitopsapi_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitopsapi"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// server is the API with GitOps' operations, and an admin's token.
type server struct {
	t     *testing.T
	a     *api.API
	admin string
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	public, _ := url.Parse("https://mylab.example.com")
	gitopsapi.RegisterGitOps(a, gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit,
		PublicURL: public, Log: log}, gitops.Config{}))
	signIn := func(u users.User) string {
		var tok string
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			v, _, err := sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
			tok = string(v.Reveal())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return &server{t: t, a: a, admin: signIn(w.User(t, rbac.AdminRole))}
}

// call serves a request with the token, unless it's "", the headers and the
// body, fails the test unless the answer has the status, and returns the
// answer's body.
func (s *server) call(tok, method, path string, headers map[string]string, body []byte, status int) []byte {
	s.t.Helper()
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(body))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	if rec.Code != status {
		s.t.Fatalf("%s %s = %d %.500s, want %d", method, path, rec.Code, rec.Body, status)
	}
	return rec.Body.Bytes()
}

func TestRepositoryAndWebhook(t *testing.T) {
	s := newServer(t)
	created := s.call(s.admin, http.MethodPost, gitopsapi.RepositoriesPath, nil,
		[]byte(`{"url":"https://forgejo.example.com/acme/infra.git","auth":"https","https_username":"bot","https_token":"t0k3n-of-the-test"}`),
		http.StatusCreated)
	var repo struct {
		ID            string `json:"id"`
		WebhookURL    string `json:"webhook_url"`
		WebhookSecret string `json:"webhook_secret"`
		HasHTTPSToken bool   `json:"has_https_token"`
	}
	if err := json.Unmarshal(created, &repo); err != nil {
		t.Fatal(err)
	}
	if repo.WebhookURL != "https://mylab.example.com/api/v1/git/hooks/"+repo.ID || len(repo.WebhookSecret) != 64 || !repo.HasHTTPSToken {
		t.Errorf("the created repository: %s", created)
	}
	got := s.call(s.admin, http.MethodGet, strings.Replace(gitopsapi.RepositoryPath, "{repository_id}", repo.ID, 1), nil, nil, http.StatusOK)
	for _, secret := range []string{repo.WebhookSecret, "t0k3n-of-the-test", "webhook_secret", "PRIVATE KEY"} {
		if bytes.Contains(got, []byte(secret)) {
			t.Errorf("the repository's answer holds %q: %s", secret, got)
		}
	}

	hook := strings.Replace(gitopsapi.HookPath, "{repository_id}", repo.ID, 1)
	push := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("c", 40) + `"}`)
	mac := hmac.New(sha256.New, []byte(repo.WebhookSecret))
	mac.Write(push)
	sig := hex.EncodeToString(mac.Sum(nil))
	// No session is needed: the signature is the credential.
	s.call("", http.MethodPost, hook, map[string]string{"X-Gitea-Event": "push"}, push, http.StatusUnauthorized)
	s.call("", http.MethodPost, hook, map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": "00"}, push, http.StatusUnauthorized)
	answer := s.call("", http.MethodPost, hook, map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": sig}, push, http.StatusAccepted)
	if !bytes.Contains(answer, []byte(`"outcome":"accepted"`)) {
		t.Errorf("an accepted push = %s", answer)
	}
	s.call("", http.MethodPost, hook, map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": "sha256=" + sig}, push, http.StatusOK)
	s.call("", http.MethodPost, strings.Replace(gitopsapi.HookPath, "{repository_id}", "nope", 1), nil, push, http.StatusNotFound)

	list := s.call(s.admin, http.MethodGet, strings.Replace(gitopsapi.DeliveriesPath, "{repository_id}", repo.ID, 1), nil, nil, http.StatusOK)
	var page struct {
		Items []struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
			Forge   string `json:"forge"`
		} `json:"items"`
	}
	if err := json.Unmarshal(list, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 4 || page.Items[0].Forge != "github" || page.Items[1].Outcome != "accepted" ||
		page.Items[2].Reason != "bad_signature" || page.Items[3].Reason != "missing_signature" {
		t.Errorf("the deliveries = %s", list)
	}
}
