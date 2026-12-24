package workersapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
)

// The API's flow: a join token, shown once, registers a worker, whose
// credential answers whoami until a new registration replaces it; a
// used-up token gets the same 401 as any bad one. Neither the token nor a
// credential reaches the logs.
func TestFlow(t *testing.T) {
	w := testworld.New(t)
	var logs syncBuffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	s := workers.New(w.DB, w.RBAC, srv, w.Audit, log)
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{
		string(token.Session): sessions,
		string(token.Join):    api.AuthenticatorFunc(s.AuthenticateJoinToken),
		string(token.Worker):  api.AuthenticatorFunc(s.AuthenticateWorker),
	}}, log)
	workersapi.RegisterWorkers(a, s, nil)

	owner := w.User(t)
	ctx := testworld.As(t.Context(), owner)
	p := w.Project(t, owner)
	var session string
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		session = string(v.Reveal())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	k, err := keys.Create(ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	var hosts []servers.Server
	for _, name := range []string{"one", "two"} {
		h := sshtest.Start(t)
		h.Authorize("root", pub)
		s, err := srv.Create(ctx, p, servers.NewServer{
			Name:       name,
			Connection: servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: k.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, s)
	}

	call := func(method, path, bearer string, body any) (int, []byte) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req := httptest.NewRequestWithContext(t.Context(), method, path, r)
		req.Header.Set("Authorization", "Bearer "+bearer)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}
	tokens := "/api/v1/projects/" + p + "/join-tokens"
	status, b := call(http.MethodPost, tokens, session, map[string]any{"description": "the lab", "max_uses": 2})
	var created workersapi.CreatedJoinToken
	if status != http.StatusCreated || json.Unmarshal(b, &created) != nil || !strings.HasPrefix(created.Token, "mlj_") ||
		*created.MaxUses != 2 || created.Status != "active" {
		t.Fatalf("POST join-tokens = %d %s", status, b)
	}
	if status, b := call(http.MethodGet, tokens, session, nil); status != http.StatusOK || bytes.Contains(b, []byte("mlj_")) {
		t.Errorf("GET join-tokens = %d %s, want no token", status, b)
	}

	register := func(s servers.Server) (int, []byte) {
		return call(http.MethodPost, "/api/v1/worker/register", created.Token, map[string]any{
			"server_id": s.ID, "hostname": s.Name, "os": "linux", "arch": "arm64", "worker_version": "1.0.0",
			"host_keys": []string{s.HostKey.PublicKey + " root@" + s.Name},
		})
	}
	status, b = register(hosts[0])
	var first workersapi.Registered
	if status != http.StatusCreated || json.Unmarshal(b, &first) != nil || !strings.HasPrefix(first.Credential, "mlw_") ||
		first.ServerID == nil || *first.ServerID != hosts[0].ID || first.ProjectID != p {
		t.Fatalf("POST register = %d %s", status, b)
	}
	status, b = call(http.MethodGet, "/api/v1/worker/whoami", first.Credential, nil)
	if status != http.StatusOK || !bytes.Contains(b, []byte(`"server_name":"one"`)) {
		t.Errorf("whoami = %d %s", status, b)
	}
	// The token's last use, twice at once: one gets 201, the other 401.
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		codes = map[int]int{}
	)
	for range 2 {
		wg.Go(func() {
			status, _ := register(hosts[0])
			mu.Lock()
			codes[status]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[http.StatusCreated] != 1 || codes[http.StatusUnauthorized] != 1 {
		t.Errorf("two registrations with the token's last use got %v, want one 201 and one 401", codes)
	}
	status, b = register(hosts[1])
	if status != http.StatusUnauthorized || !bytes.Contains(b, []byte(`"code":"join_token_invalid"`)) {
		t.Errorf("a registration with the used-up token = %d %s", status, b)
	}
	// The first worker was replaced.
	status, b = call(http.MethodGet, "/api/v1/worker/whoami", first.Credential, nil)
	if status != http.StatusUnauthorized || !bytes.Contains(b, []byte(`"code":"worker_revoked"`)) {
		t.Errorf("whoami of the replaced worker = %d %s", status, b)
	}
	status, b = call(http.MethodGet, "/api/v1/projects/"+p+"/workers?status=revoked", session, nil)
	if status != http.StatusOK || !bytes.Contains(b, []byte(`"revoked_reason":"replaced"`)) || bytes.Contains(b, []byte("mlw_")) {
		t.Errorf("GET workers = %d %s", status, b)
	}
	if out := logs.String(); out == "" || strings.Contains(out, "mlj_") || strings.Contains(out, "mlw_") {
		t.Errorf("the logs hold a token, or nothing:\n%s", out)
	}
}

// syncBuffer is a buffer that goroutines write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
