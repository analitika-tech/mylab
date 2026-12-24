package integration_test

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/servicelogs/servicelogsapi"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// logFrame is a frame of Docker's multiplexed log stream: a line of the
// recorded service hello_web's task.
func logFrame(stream byte, text string) []byte {
	msg := "2026-12-08T16:45:48.431970795Z com.docker.swarm.node.id=uunprmqb9l06eipl0fwtdbpkh," +
		"com.docker.swarm.service.id=" + recWeb + ",com.docker.swarm.task.id=5gi2diwj95tbncavzamudu4id " + text + "\n"
	b := make([]byte, 8, 8+len(msg))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(msg))) //nolint:gosec // G115: a test's short lines.
	return append(b, msg...)
}

// logsLab is a lab whose master serves the logs, whose project has the
// secret DB_PASSWORD, and whose worker's engine replays the dev lab's
// recorded JSON, with hello_web's logs, which print the secret.
func logsLab(t *testing.T) *lab {
	t.Helper()
	var vars *variables.Service
	l := newLabWith(t, func(l *lab, a *api.API) {
		log := slog.New(slog.DiscardHandler)
		w := l.w
		prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
		vars = variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, l.keys)
		srv := servers.New(w.DB, w.RBAC, l.keys, w.Audit)
		servicelogsapi.RegisterLogs(a, servicelogs.New(servicelogs.Deps{
			RBAC: w.RBAC, Projects: prj, Orchestrators: orchestrator.New(orchestrator.NewSwarm(l.gw, srv, log)),
			MaskSets: vars, Streams: streams.New(l.sessions, w.RBAC, nil, log), DownloadMaxBytes: 1 << 20, Log: log,
		}))
	})
	if _, err := vars.Create(testworld.As(t.Context(), l.owner), l.project, variables.NewVariable{
		Name: "DB_PASSWORD", Secret: true, Value: secret.FromString(dbPassword),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.engine.Replay("../../internal/worker/swarm/swarmtest/testdata/lab"); err != nil {
		t.Fatal(err)
	}
	body := slices.Concat(logFrame(1, "starting"), logFrame(1, "the password is "+dbPassword), logFrame(2, "ready"))
	l.engine.SetLogs(recWeb, body, false)
	l.startWorker()
	l.waitFor(5*time.Second, "connected", connected)
	return l
}

// files lists the files under dir, but the databases' backups.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() != "backup.db" {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A service's logs come from the worker, masked, live and as a download,
// and add no row to any table and no file.
func TestLogsEndToEnd(t *testing.T) {
	l := logsLab(t)
	root := filepath.Dir(t.TempDir())
	beforeFiles, before := files(t, root), rows(t, l)

	resp := l.do(http.MethodGet, "/services/"+recWeb+"/logs?follow=false", nil)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("the stream = %d %s", resp.StatusCode, b)
	}
	var texts []string
	var end map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev struct {
			Lines  []map[string]any `json:"lines"`
			Reason string           `json:"reason"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatal(err)
		}
		for _, line := range ev.Lines {
			texts = append(texts, line["stream"].(string)+" "+line["text"].(string))
		}
		if ev.Reason != "" {
			end = map[string]any{"reason": ev.Reason}
		}
	}
	_ = resp.Body.Close()
	want := []string{"stdout starting", "stdout the password is [masked:DB_PASSWORD]", "stderr ready"}
	if !slices.Equal(texts, want) || end["reason"] != "completed" {
		t.Errorf("the stream's lines are %q, and its end %v", texts, end)
	}

	code, body := l.call(http.MethodGet, "/services/"+recWeb+"/logs/download?since=1h", nil)
	if code != http.StatusOK || !strings.Contains(string(body), " stdout 5gi2diwj95tbncavzamudu4id the password is [masked:DB_PASSWORD]\n") ||
		strings.Contains(string(body), dbPassword) {
		t.Errorf("the download = %d %q", code, body)
	}
	if code, body := l.call(http.MethodGet, "/services/0000000000000000000000000/logs", nil); code != http.StatusNotFound ||
		!strings.Contains(string(body), "service_not_found") {
		t.Errorf("an unknown service's logs = %d %s", code, body)
	}

	if after := rows(t, l); !maps.Equal(before, after) {
		t.Errorf("the logs changed the tables' rows: %v, then %v", before, after)
	}
	if afterFiles := files(t, root); !slices.Equal(beforeFiles, afterFiles) {
		t.Errorf("the logs changed the files: %q, then %q", beforeFiles, afterFiles)
	}

	// With the worker stopped, both are a 503, before any byte of a stream.
	l.stopWorker()
	l.waitFor(5*time.Second, "disconnected", func(w workersapi.Worker) bool { return !w.Connected })
	for _, path := range []string{"/logs", "/logs/download"} {
		if code, body := l.call(http.MethodGet, "/services/"+recWeb+path, nil); code != http.StatusServiceUnavailable ||
			!strings.Contains(string(body), "cluster_unavailable") {
			t.Errorf("%s without a worker = %d %s", path, code, body)
		}
	}
}
