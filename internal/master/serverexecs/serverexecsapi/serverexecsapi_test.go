package serverexecsapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/projects/projectsapi"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/serverexecs"
	"github.com/analitika-tech/myLab/internal/master/serverexecs/serverexecsapi"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/servers/sshtest"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/variables"
)

const testOrigin = "https://lab.example.com"

type server struct {
	*httptest.Server
	t      *testing.T
	tok, p string
	srv    string
	// running gets a value as each command starts on the host.
	running chan struct{}
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, registries.New(w.DB, w.RBAC, w.Keyring, w.Audit), keys)
	execs := serverexecs.New(serverexecs.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: prj, Servers: srv, Variables: vars,
		Streams: streams.New(sessions, w.RBAC, []string{testOrigin}, log), Audit: w.Audit, Log: log,
	}, serverexecs.Config{Timeout: time.Minute, Retention: time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	serverexecsapi.RegisterServerExecs(a, execs)
	projectsapi.RegisterProjects(a, prj)
	s := &server{Server: httptest.NewServer(a), t: t, running: make(chan struct{}, 4)}
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})

	owner := w.User(t)
	ctx := testworld.As(t.Context(), owner)
	s.p = w.Project(t, owner)
	if err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := sessions.CreateSession(ctx, q, owner.ID, auth.MethodPassword)
		s.tok = string(v.Reveal())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	k, err := keys.Create(ctx, s.p, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	h := sshtest.Start(t)
	h.Authorize("root", pub)
	sv, err := srv.Create(ctx, s.p, servers.NewServer{Name: "vm-1",
		Connection: servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: k.ID}})
	if err != nil {
		t.Fatal(err)
	}
	s.srv = sv.ID
	h.HandleStream(func(x sshtest.Exec) (uint32, bool) {
		b, _ := io.ReadAll(x.Stdin)
		s.running <- struct{}{}
		if bytes.Contains(b, []byte("sleep")) {
			<-x.Closed
			return 0, false
		}
		_, _ = io.WriteString(x.Stdout, "hello\n")
		return 2, true
	})
	return s
}

func (s *server) request(ctx context.Context, method, path, origin string, body any) *http.Response {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.URL+strings.ReplaceAll(path, "{project_id}", s.p), rd)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.tok)
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	return res
}

type event struct {
	id, name string
	data     json.RawMessage
}

// readEvents reads a stream's events until it ends.
func readEvents(t *testing.T, r io.Reader) []event {
	t.Helper()
	var out []event
	var e event
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if e.name != "" {
				out = append(out, e)
			}
			e = event{}
		case strings.HasPrefix(line, "id: "):
			e.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			e.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			e.data = json.RawMessage(strings.TrimPrefix(line, "data: "))
		}
	}
	return out
}

func problemOf(t *testing.T, res *http.Response) api.Problem {
	t.Helper()
	defer func() { _ = res.Body.Close() }()
	var p api.Problem
	if err := json.NewDecoder(res.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// The POST is the stream: started, each line, each server's result, and
// ended, numbered from 1. The record reads back.
func TestStream(t *testing.T) {
	s := newServer(t)
	res := s.request(t.Context(), http.MethodPost, serverexecsapi.ExecsPath, testOrigin, map[string]any{"command": "echo hello", "all": true})
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("POST = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	events := readEvents(t, res.Body)
	_ = res.Body.Close()
	var names []string
	for i, e := range events {
		names = append(names, e.name)
		if want := string(rune('1' + i)); e.id != want {
			t.Errorf("event %d's ID = %q, want %s", i, e.id, want)
		}
	}
	if strings.Join(names, " ") != "started output result ended" {
		t.Fatalf("the events = %v", names)
	}
	var out serverexecsapi.OutputLine
	if err := json.Unmarshal(events[1].data, &out); err != nil || out.Line != "hello" || out.Name != "vm-1" ||
		out.Stream != "stdout" || out.ServerID != s.srv {
		t.Errorf("output = %s", events[1].data)
	}
	var result serverexecsapi.ServerResult
	if err := json.Unmarshal(events[2].data, &result); err != nil || result.ExitCode == nil || *result.ExitCode != 2 {
		t.Errorf("result = %s", events[2].data)
	}
	var ended serverexecsapi.ServerExec
	if err := json.Unmarshal(events[3].data, &ended); err != nil || ended.Status != "ended" || *ended.EndReason != "finished" {
		t.Fatalf("ended = %s", events[3].data)
	}

	res = s.request(t.Context(), http.MethodGet, serverexecsapi.ExecsPath+"/"+ended.ID, "", nil)
	var got serverexecsapi.ServerExec
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != http.StatusOK || got.Command != "echo hello" ||
		*got.Servers[0].ExitCode != 2 {
		t.Errorf("GET = %d %+v, %v", res.StatusCode, got, err)
	}
	_ = res.Body.Close()
	res = s.request(t.Context(), http.MethodGet, serverexecsapi.ExecsPath+"?server_id="+s.srv, "", nil)
	var page struct {
		Items []serverexecsapi.ServerExec `json:"items"`
	}
	if err := json.NewDecoder(res.Body).Decode(&page); err != nil || len(page.Items) != 1 || page.Items[0].ID != ended.ID {
		t.Errorf("the list = %+v, %v", page, err)
	}
	_ = res.Body.Close()
}

// Before the stream: another Origin is a 403, and the project's setting a
// 409 that names it.
func TestRefusals(t *testing.T) {
	s := newServer(t)
	res := s.request(t.Context(), http.MethodPost, serverexecsapi.ExecsPath, "https://evil.example.com", map[string]any{"command": "true", "all": true})
	defer func() { _ = res.Body.Close() }()
	if p := problemOf(t, res); res.StatusCode != http.StatusForbidden || p.Code != "origin_not_allowed" {
		t.Errorf("another Origin = %d %s", res.StatusCode, p.Code)
	}
	res = s.request(t.Context(), http.MethodPatch, api.ProjectPath, "", map[string]any{"server_exec": "off"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH = %d", res.StatusCode)
	}
	_ = res.Body.Close()
	off := s.request(t.Context(), http.MethodPost, serverexecsapi.ExecsPath, "", map[string]any{"command": "true", "all": true})
	defer func() { _ = off.Body.Close() }()
	p := problemOf(t, off)
	res = off
	if res.StatusCode != http.StatusConflict || p.Code != serverexecs.CodeDisabled || len(p.Errors) != 1 ||
		p.Errors[0].Location != "server_exec" || p.Errors[0].Message != "off" {
		t.Errorf("off = %d %+v", res.StatusCode, p)
	}
}

// A client that goes away ends the command: the master closes the
// session, and the server is cancelled.
func TestClientGone(t *testing.T) {
	s := newServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	res := s.request(ctx, http.MethodPost, serverexecsapi.ExecsPath, "", map[string]any{"command": "sleep 60", "all": true})
	rd := bufio.NewReader(res.Body)
	var id string
	for id == "" {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "data: ") {
			var e serverexecsapi.ServerExec
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e)
			id = e.ID
		}
	}
	<-s.running
	cancel()
	_ = res.Body.Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		res := s.request(t.Context(), http.MethodGet, serverexecsapi.ExecsPath+"/"+id, "", nil)
		var got serverexecsapi.ServerExec
		_ = json.NewDecoder(res.Body).Decode(&got)
		_ = res.Body.Close()
		if got.Status == "ended" {
			if *got.EndReason != "client_closed" || got.Servers[0].Error == nil || *got.Servers[0].Error != "cancelled" {
				t.Errorf("the command = %+v", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the command is still %s", got.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
