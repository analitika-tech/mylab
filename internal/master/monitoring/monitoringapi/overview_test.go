package monitoringapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/monitoring/monitoringapi"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/workers"
)

// cluster answers the overview's queries.
type cluster struct {
	orchestrator.Orchestrator
}

func (cluster) ClusterHealth(context.Context, string) (orchestrator.ClusterHealth, error) {
	return orchestrator.ClusterHealth{Quorum: true}, nil
}

func (cluster) Services(context.Context, string, string) (orchestrator.ServiceList, error) {
	return orchestrator.ServiceList{Items: []orchestrator.Service{{ID: "s", Name: "web", Mode: "replicated", Running: 0, Desired: 1}}}, nil
}

func (cluster) Stacks(context.Context, string) (orchestrator.StackList, error) {
	return orchestrator.StackList{}, nil
}

// noVitals is a gateway without reports.
type noVitals struct{}

func (noVitals) Vitals(string) (gateway.Vitals, bool) { return gateway.Vitals{}, false }

func (noVitals) Lookup(string) (gateway.Info, bool) { return gateway.Info{}, false }

func (noVitals) ProjectWhere(string, func(gateway.Info) bool) []gateway.Info { return nil }

// firstSnapshot opens the overview stream as the token, and returns its
// first snapshot.
func firstSnapshot(t *testing.T, url, tok string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", url, resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == "snapshot":
			var snap map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snap); err != nil {
				t.Fatal(err)
			}
			return snap
		}
	}
	t.Fatalf("the stream ended without a snapshot: %v", sc.Err())
	return nil
}

// A subscriber without workers.read gets workers and capacity null, while
// one with it gets both, from the same poller.
func TestOverviewWorkersRead(t *testing.T) {
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
	mon := monitoring.New(monitoring.Deps{
		RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(cluster{}), Servers: srv,
		Workers: workers.New(w.DB, w.RBAC, srv, w.Audit, log), Connections: noVitals{}, StackNames: st, MaskSets: vars, Log: log,
	})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	monitoringapi.RegisterOverview(a, mon.NewOverviews(noVitals{}), streams.New(sessions, w.RBAC, nil, log), w.RBAC)
	server := httptest.NewServer(a)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	owner := w.User(t)
	p := w.Project(t, owner)
	admin := w.User(t, rbac.AdminRole)
	role, err := w.RBAC.CreateRole(testworld.As(t.Context(), admin), rbac.RoleSpec{
		Name: "watcher", Scope: rbac.ScopeProject, Permissions: []rbac.Permission{rbac.ProjectRead, rbac.MonitoringRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	watcher := w.User(t)
	tokens := map[string]string{}
	err = w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if err := w.RBAC.GrantProjectRole(ctx, q, p, watcher.ID, role.ID, admin.ID); err != nil {
			return err
		}
		for _, u := range []users.User{owner, watcher} {
			v, _, err := sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
			if err != nil {
				return err
			}
			tokens[u.ID] = string(v.Reveal())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	url := server.URL + "/api/v1/projects/" + p + "/monitoring"
	own, watch := firstSnapshot(t, url, tokens[owner.ID]), firstSnapshot(t, url, tokens[watcher.ID])
	if own["workers"] == nil || own["capacity"] == nil || own["database_workers"] == nil {
		t.Errorf("the owner's snapshot is %v", own)
	}
	if watch["workers"] != nil || watch["capacity"] != nil || watch["database_workers"] != nil {
		t.Errorf("the watcher's snapshot is %v", watch)
	}
	// A project without a cluster (P44) streams its workers and their
	// capacity alone.
	bare := firstSnapshot(t, server.URL+"/api/v1/projects/"+w.ProjectOf(t, owner, "bare-metal")+"/monitoring", tokens[owner.ID])
	if bare["cluster_type"] != "bare-metal" || bare["workers"] == nil || bare["capacity"] == nil {
		t.Errorf("a bare-metal project's snapshot is %v", bare)
	}
	if _, ok := bare["cluster"]; ok {
		t.Errorf("a bare-metal project's snapshot has a cluster: %v", bare)
	}
	for _, snap := range []map[string]any{own, watch} {
		c, _ := snap["cluster"].(map[string]any)
		if c["status"] != "available" || snap["attention_total"] != float64(1) || snap["interval_ms"] != float64(5000) {
			t.Errorf("a snapshot is %v", snap)
		}
	}
}
