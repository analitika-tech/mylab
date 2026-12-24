package builtins_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// tokens is a fake of the workers service's run tokens.
type tokens struct {
	mu               sync.Mutex
	uses             int64
	ttl              time.Duration
	description      string
	created, revoked int
	createErr        error
}

func (f *tokens) NewRunToken(_ context.Context, projectID, runID, description string, uses int64, ttl time.Duration) (workers.RunToken, secret.Value, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uses, f.ttl, f.description = uses, ttl, description
	return workers.RunToken{ID: "token-1", ProjectID: projectID, RunID: runID}, secret.FromString("mlj_secret"), nil
}

func (f *tokens) CreateRunToken(context.Context, *queries.Queries, workers.RunToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created++
	return f.createErr
}

func (f *tokens) RevokeRunToken(context.Context, workers.RunToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked++
	return nil
}

// connections is a fake of the gateway: the versions of the servers'
// connected workers, which a test changes.
type connections struct {
	mu       sync.Mutex
	versions map[string]string
}

func (c *connections) ConnectedVersion(_ context.Context, _, serverID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.versions[serverID], nil
}

func (c *connections) set(serverID, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.versions[serverID] = version
}

func workerInstall(tok *tokens, conns *connections) builtins.Builtin {
	return builtins.WorkerInstall(builtins.WorkerInstallConfig{
		Tokens: tok, Connections: conns, WorkerURL: "http://master:8080/", WorkerVersion: "1.4.0", AllowInsecure: true,
		VerifyTimeout: 300 * time.Millisecond, VerifyEvery: 20 * time.Millisecond,
	})
}

var input = builtins.Input{
	RunID: "run-1", ProjectID: "p", ServerIDs: []string{"s1", "s2"}, Timeout: 2 * time.Hour,
	Targets: []servers.Target{{ID: "s1", Name: "vm-1"}, {ID: "s2", Name: "vm-2"}, {ID: "s3", Name: "vm-3"}},
}

// Preparing a run mints its token, for each targeted server, expiring with
// the run, masks it, stores it with the run, and revokes it at the end.
func TestWorkerInstallPrepare(t *testing.T) {
	tok := &tokens{}
	wi := workerInstall(tok, &connections{versions: map[string]string{}})
	prep, err := wi.Prepare(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"mylab_join_token": "mlj_secret", "mylab_worker_url": "http://master:8080", "mylab_worker_version": "1.4.0",
		"mylab_allow_insecure": true,
	}
	for k, v := range want {
		if prep.ExtraVars[k] != v {
			t.Errorf("the extra var %s is %v, want %v", k, prep.ExtraVars[k], v)
		}
	}
	if tok.uses != 2 || tok.ttl != 2*time.Hour || tok.description != "worker-install run run-1" {
		t.Errorf("the token is for %d uses, %v, %q", tok.uses, tok.ttl, tok.description)
	}
	if len(prep.Mask) != 1 || string(prep.Mask[0].Value.Reveal()) != "mlj_secret" {
		t.Errorf("the mask is %+v", prep.Mask)
	}
	if err := prep.Created(t.Context(), nil); err != nil || tok.created != 1 {
		t.Errorf("Created = %v, the token stored %d times", err, tok.created)
	}
	prep.Cleanup()
	if tok.revoked != 1 {
		t.Errorf("the cleanup revoked the token %d times, want once", tok.revoked)
	}

	// Check mode mints nothing, and passes a placeholder.
	tok = &tokens{}
	in := input
	in.Check = true
	prep, err = workerInstall(tok, nil).Prepare(t.Context(), in)
	if err != nil || prep.ExtraVars["mylab_join_token"] != builtins.CheckModeToken || prep.Created != nil ||
		prep.Cleanup != nil || len(prep.Mask) != 0 || tok.uses != 0 {
		t.Errorf("check mode's preparation = %+v, %v", prep, err)
	}

	// Without the master's services, or worker binaries, runs are refused.
	for _, wi := range []builtins.Builtin{
		builtins.WorkerInstall(builtins.WorkerInstallConfig{}),
		builtins.WorkerInstall(builtins.WorkerInstallConfig{Tokens: tok}),
	} {
		_, err := wi.Prepare(t.Context(), input)
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != "worker_binaries_unavailable" {
			t.Errorf("Prepare without the services = %v", err)
		}
	}
}

// Verifying waits for every targeted server's worker of the version, and
// names the servers that have none.
func TestWorkerInstallVerify(t *testing.T) {
	conns := &connections{versions: map[string]string{"s1": "1.4.0"}}
	wi := workerInstall(&tokens{}, conns)
	go func() {
		time.Sleep(50 * time.Millisecond)
		conns.set("s2", "1.4.0")
	}()
	var out bytes.Buffer
	if err := wi.Verify(t.Context(), input, &out); err != nil {
		t.Fatalf("Verify = %v; output:\n%s", err, out.String())
	}
	if out.String() != "vm-1: connected, worker 1.4.0\nvm-2: connected, worker 1.4.0\n" {
		t.Errorf("the output is %q", out.String())
	}

	conns = &connections{versions: map[string]string{"s1": "1.3.0"}}
	out.Reset()
	err := workerInstall(&tokens{}, conns).Verify(t.Context(), input, &out)
	if err == nil || !strings.Contains(err.Error(), "vm-1, vm-2") {
		t.Errorf("Verify without the workers = %v", err)
	}
	if out.String() != "vm-1: connected, worker 1.3.0, not 1.4.0\nvm-2: no worker connected\n" {
		t.Errorf("the output is %q", out.String())
	}

	in := input
	in.Check = true
	out.Reset()
	if err := workerInstall(&tokens{}, conns).Verify(t.Context(), in, &out); err != nil || !strings.Contains(out.String(), "check mode") {
		t.Errorf("check mode's Verify = %v, %q", err, out.String())
	}
}
