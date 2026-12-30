package serversapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/serversapi"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/sshkeys/sshkeysapi"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// clock is the API's clock, which moves only when the test moves it: the
// rate limits count requests against it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// server is the API with the operations of the servers, and those of the SSH
// keys, authenticated with sessions, and the world of its services.
type server struct {
	t        *testing.T
	a        *api.API
	w        *testworld.World
	sessions *auth.Service
	keys     *sshkeys.Service
	clock    *clock
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	c := &clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	a := api.New(api.Config{
		Authenticators: map[string]api.Authenticator{string(token.Session): sessions},
		Now:            c.Now,
	}, log)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	sshkeysapi.RegisterSSHKeys(a, keys)
	serversapi.RegisterServers(a, servers.New(w.DB, w.RBAC, keys, w.Audit))
	return &server{t: t, a: a, w: w, sessions: sessions, keys: keys, clock: c}
}

// signIn returns the token of a new session of the user.
func (s *server) signIn(u users.User) string {
	s.t.Helper()
	var tok string
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return tok
}

// send serves a request with the bearer token, unless it's "", and the body
// as JSON, unless it's nil.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(b))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	return rec
}

// newKey generates an SSH key called name in the project with the ID, as the
// user, and returns its ID and its public key.
func (s *server) newKey(u users.User, projectID, name string) (string, ssh.PublicKey) {
	s.t.Helper()
	k, err := s.keys.Create(testworld.As(s.t.Context(), u), projectID, sshkeys.NewKey{Name: name, Generate: true})
	if err != nil {
		s.t.Fatalf("generating the key %s: %v", name, err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		s.t.Fatal(err)
	}
	return k.ID, pub
}

// create creates the server called name on h, as root with the key with the
// ID, in the project, with the token, and returns it.
func (s *server) create(tok, projectID, name string, h *sshtest.Server, keyID string) serversapi.Server {
	s.t.Helper()
	var srv serversapi.Server
	decode(s.t, "creating "+name, s.send(http.MethodPost, at(serversapi.ServersPath, projectID, ""), tok,
		with(connection(h, keyID), map[string]any{"name": name})), http.StatusCreated, &srv)
	return srv
}

// page is a page of GET /api/v1/projects/{project_id}/servers.
type page struct {
	Items      []serversapi.Server `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

// list returns a page of the servers of the project, with the token and the
// query, such as "?limit=1", or "" for none.
func (s *server) list(tok, projectID, query string) page {
	s.t.Helper()
	var p page
	decode(s.t, "listing the servers"+query, s.send(http.MethodGet, at(serversapi.ServersPath, projectID, "")+query,
		tok, nil), http.StatusOK, &p)
	return p
}

// host starts an SSH server on which the key pub signs in as root.
func host(t *testing.T, pub ssh.PublicKey) *sshtest.Server {
	t.Helper()
	h := sshtest.Start(t)
	h.Authorize("root", pub)
	return h
}

// at returns the path of an operation, with the path template, of the
// project and the server, whose ID is "" for the operations without one.
func at(template, projectID, serverID string) string {
	return strings.NewReplacer("{project_id}", projectID, "{server_id}", serverID).Replace(template)
}

// keyPath returns the path of the SSH key with the ID of the project.
func keyPath(projectID, keyID string) string {
	return strings.NewReplacer("{project_id}", projectID, "{ssh_key_id}", keyID).Replace(sshkeysapi.SSHKeyPath)
}

// connection is the body of a probe of h, as root, with the key with the ID.
func connection(h *sshtest.Server, keyID string) map[string]any {
	return map[string]any{"address": h.Address(), "port": h.Port(), "ssh_user": "root", "ssh_key_id": keyID}
}

// with returns a copy of body with the fields.
func with(body, fields map[string]any) map[string]any {
	out := maps.Clone(body)
	maps.Copy(out, fields)
	return out
}

func ptr[T any](v T) *T { return &v }

// fp returns the fingerprint of key.
func fp(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}

// pinned is key as a server shows its pinned host key.
func pinned(key ssh.PublicKey) serversapi.HostKey {
	return serversapi.HostKey{Type: key.Type(), Fingerprint: fp(key)}
}

// presented is key as a probe shows the host key that the server presented.
func presented(key ssh.PublicKey) api.Nullable[serversapi.ProbeHostKey] {
	return api.NullableOf(serversapi.ProbeHostKey{
		Type:        key.Type(),
		Fingerprint: fp(key),
		PublicKey:   strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n"),
	})
}

// succeeded is the result of a probe that succeeded, of a host that
// presented key, and answered as sshtest does by default.
func succeeded(key ssh.PublicKey) serversapi.ProbeResult {
	return serversapi.ProbeResult{OK: true, Hostname: ptr("sshtest"), Arch: ptr("x86_64"), HostKey: presented(key)}
}

// failed is the result of a probe that failed with the code and the message,
// after the host presented key, unless it's nil.
func failed(code, message string, key ssh.PublicKey) serversapi.ProbeResult {
	r := serversapi.ProbeResult{Error: api.NullableOf(serversapi.ProbeError{Code: code, Message: message})}
	if key != nil {
		r.HostKey = presented(key)
	}
	return r
}

// The fields of the objects of the responses.
var (
	serverFields = []string{
		"address", "cluster_role", "created_at", "created_by", "description", "host_key", "id", "name",
		"pending_host_key", "port", "ssh_key_id", "ssh_user", "updated_at", "updated_by",
	}
	probeFields = []string{"arch", "error", "host_key", "hostname", "latency_ms", "ok"}
)

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
}

// checkFields fails the test unless the JSON object at the path in the body
// of the response, the body itself for no path, has the fields, sorted:
// those that are null too, which a decoded value doesn't tell from missing
// ones.
func checkFields(t *testing.T, what string, rec *httptest.ResponseRecorder, want []string, path ...string) {
	t.Helper()
	data := rec.Body.Bytes()
	for _, name := range append(path, "") {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(data, &obj); err != nil {
			t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
		}
		if name == "" {
			if got := slices.Sorted(maps.Keys(obj)); !slices.Equal(got, want) {
				t.Errorf("%s: %s has the fields %q, want %q", what, strings.Join(append([]string{"the body"}, path...), "."),
					got, want)
			}
			return
		}
		data = obj[name]
	}
}

// checkProbe fails the test unless the response is a 200 with the result of
// a probe, whatever its latency, with all of its fields, null or not.
func checkProbe(t *testing.T, what string, rec *httptest.ResponseRecorder, want serversapi.ProbeResult) {
	t.Helper()
	var got serversapi.ProbeResult
	decode(t, what, rec, http.StatusOK, &got)
	checkFields(t, what, rec, probeFields)
	if got.LatencyMS < 0 {
		t.Errorf("%s took %d ms", what, got.LatencyMS)
	}
	want.LatencyMS = got.LatencyMS
	if !reflect.DeepEqual(got, want) {
		b, _ := json.Marshal(want)
		t.Errorf("%s = %s, want %s", what, rec.Body, b)
	}
}

// checkServer fails the test unless got is want.
func checkServer(t *testing.T, what string, got, want serversapi.Server) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, with the errors, each "location: message", when any
// are given.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	if len(errs) == 0 {
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location+": "+e.Message)
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are %q, want %q", what, got, errs)
	}
}

// The acceptance criteria of RES-02, over HTTP.
func TestServers(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asViewer := s.signIn(owner), s.signIn(viewer)
	keyID, pub := s.newKey(owner, p, "deploy")
	h := host(t, pub)
	probe, list := at(serversapi.ProbePath, p, ""), at(serversapi.ServersPath, p, "")

	// A probe returns the host key that the server presented, with its
	// public key, and saves nothing.
	rec := s.send(http.MethodPost, probe, asOwner, connection(h, keyID))
	checkProbe(t, "a probe", rec, succeeded(h.HostKey()))
	checkFields(t, "a probe", rec, []string{"fingerprint", "public_key", "type"}, "host_key")
	// latency_ms is how long the probe took.
	h.OnConnect(func() { time.Sleep(50 * time.Millisecond) })
	var slow serversapi.ProbeResult
	decode(t, "a probe of a slow server", s.send(http.MethodPost, probe, asOwner, connection(h, keyID)),
		http.StatusOK, &slow)
	if !slow.OK || slow.LatencyMS < 50 {
		t.Errorf("a probe of a server that waits 50 ms to answer = %+v, want one that succeeded in at least 50 ms", slow)
	}
	h.OnConnect(nil)
	// A probe that fails is a 200 too, whose error says why, and whose
	// fields that the probe didn't get to are null.
	rec = s.send(http.MethodPost, probe, asOwner, with(connection(h, keyID), map[string]any{"port": sshtest.ClosedPort(t)}))
	checkProbe(t, "a probe of a closed port", rec, failed(servers.ProbeUnreachable,
		"the server refused the connection: nothing listens on the port", nil))
	checkFields(t, "a probe of a closed port", rec, []string{"code", "message"}, "error")
	checkProbe(t, "a probe as a user that the key can't sign in as", s.send(http.MethodPost, probe, asOwner,
		with(connection(h, keyID), map[string]any{"ssh_user": "nobody"})), failed(servers.ProbeAuthFailed,
		"the server refused the SSH key for the user nobody", h.HostKey()))
	checkProblem(t, "the viewer probing", s.send(http.MethodPost, probe, asViewer, connection(h, keyID)),
		http.StatusForbidden, "permission_denied", "permission: servers.create")
	if got := s.list(asOwner, p, ""); len(got.Items) != 0 {
		t.Errorf("the probes saved the servers %+v", got.Items)
	}

	// A host key without the expected fingerprint is a 422, which names the
	// key that the server presented, and saves nothing.
	other := sshtest.NewHostKey(t, ssh.KeyAlgoED25519).PublicKey()
	checkProblem(t, "creating vm-1 with another key's fingerprint", s.send(http.MethodPost, list, asOwner,
		with(connection(h, keyID), map[string]any{"name": "vm-1", "expected_host_key_fingerprint": fp(other)})),
		http.StatusUnprocessableEntity, "host_key_mismatch",
		"body.expected_host_key_fingerprint: the server presented the ssh-ed25519 key "+fp(h.HostKey()))
	if got := s.list(asOwner, p, ""); len(got.Items) != 0 {
		t.Errorf("the refused create saved the servers %+v", got.Items)
	}

	// With the right one, the server is created, with the key pinned.
	rec = s.send(http.MethodPost, list, asOwner, with(connection(h, keyID), map[string]any{
		"name": "vm-1", "description": "The **first** VM.", "cluster_role": "manager",
		"expected_host_key_fingerprint": fp(h.HostKey()),
	}))
	var vm1 serversapi.Server
	decode(t, "creating vm-1", rec, http.StatusCreated, &vm1)
	checkFields(t, "creating vm-1", rec, serverFields)
	checkFields(t, "creating vm-1", rec, []string{"fingerprint", "type"}, "host_key")
	checkServer(t, "creating vm-1", vm1, serversapi.Server{
		ID: vm1.ID, Name: "vm-1", Description: "The **first** VM.", Address: h.Address(), Port: h.Port(),
		SSHUser: "root", SSHKeyID: keyID, ClusterRole: servers.ClusterRoleManager, HostKey: pinned(h.HostKey()),
		CreatedAt: vm1.CreatedAt, CreatedBy: owner.ID, UpdatedAt: vm1.CreatedAt, UpdatedBy: owner.ID,
	})
	if !ids.Valid(vm1.ID) || vm1.CreatedAt.IsZero() {
		t.Errorf("vm-1 has the ID %q, and was created at %v", vm1.ID, vm1.CreatedAt)
	}
	// Without a cluster role, a server is a worker; without an expected
	// fingerprint, the master trusts the key that it sees.
	h2 := host(t, pub)
	vm2 := s.create(asOwner, p, "vm-2", h2, keyID)
	if vm2.ClusterRole != servers.ClusterRoleWorker || vm2.HostKey != pinned(h2.HostKey()) ||
		vm2.PendingHostKey.Value != nil {
		t.Errorf("vm-2 is %+v, want a worker with the key %s pinned", vm2, fp(h2.HostKey()))
	}

	// A host is one server, in one project, at most.
	checkProblem(t, "creating vm-3 on the host of vm-1", s.send(http.MethodPost, list, asOwner,
		with(connection(h, keyID), map[string]any{"name": "vm-3"})), http.StatusConflict, "host_already_registered")
	elsewhere := s.w.Project(t, owner)
	elsewhereKey, elsewherePub := s.newKey(owner, elsewhere, "deploy")
	h.Authorize("root", elsewherePub)
	checkProblem(t, "creating vm-1 in another project", s.send(http.MethodPost,
		at(serversapi.ServersPath, elsewhere, ""), asOwner, with(connection(h, elsewhereKey),
			map[string]any{"name": "vm-1"})), http.StatusConflict, "host_already_registered")

	// The viewer sees the servers, in the order of their IDs, all of them
	// or those of a cluster role, a page at a time, and each one.
	for query, want := range map[string][]serversapi.Server{
		"":                      {vm1, vm2},
		"?cluster_role=manager": {vm1},
		"?cluster_role=worker":  {vm2},
	} {
		if got := s.list(asViewer, p, query); !reflect.DeepEqual(got.Items, want) || got.NextCursor != nil {
			t.Errorf("the servers%s are %+v, next %v; want %+v", query, got.Items, got.NextCursor, want)
		}
	}
	first := s.list(asViewer, p, "?limit=1")
	if first.NextCursor == nil || !reflect.DeepEqual(first.Items, []serversapi.Server{vm1}) {
		t.Fatalf("the first page is %+v, next %v; want vm-1, and a next cursor", first.Items, first.NextCursor)
	}
	if second := s.list(asViewer, p, "?limit=1&cursor="+*first.NextCursor); !reflect.DeepEqual(second.Items,
		[]serversapi.Server{vm2}) || second.NextCursor != nil {
		t.Errorf("the second page is %+v, next %v; want vm-2 alone", second.Items, second.NextCursor)
	}
	for _, srv := range []serversapi.Server{vm1, vm2} {
		var got serversapi.Server
		decode(t, "the viewer getting "+srv.Name, s.send(http.MethodGet, at(serversapi.ServerPath, p, srv.ID),
			asViewer, nil), http.StatusOK, &got)
		checkServer(t, "the viewer getting "+srv.Name, got, srv)
	}

	// The viewer pings vm-1, which presents its pinned key.
	ping, accept := at(serversapi.PingPath, p, vm1.ID), at(serversapi.AcceptHostKeyPath, p, vm1.ID)
	checkProbe(t, "the viewer pinging vm-1", s.send(http.MethodPost, ping, asViewer, nil), succeeded(h.HostKey()))

	// vm-1's host key changes: a ping refuses the new key, which the
	// server shows as pending, until someone accepts it.
	old := h.HostKey()
	h.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoECDSA256))
	changed := h.HostKey()
	checkProbe(t, "pinging vm-1 once its key changed", s.send(http.MethodPost, ping, asViewer, nil),
		failed(servers.ProbeHostKeyChanged, "the server presented the host key "+fp(changed)+", not the pinned "+
			fp(old)+": accept the new key if the change is expected", changed))
	rec = s.send(http.MethodGet, at(serversapi.ServerPath, p, vm1.ID), asViewer, nil)
	var withPending serversapi.Server
	decode(t, "getting vm-1 with a pending key", rec, http.StatusOK, &withPending)
	checkFields(t, "getting vm-1 with a pending key", rec, []string{"fingerprint", "seen_at", "type"},
		"pending_host_key")
	if withPending.PendingHostKey.Value == nil {
		t.Fatalf("vm-1 is %s, without a pending key", rec.Body)
	}
	seenAt := withPending.PendingHostKey.Value.SeenAt
	want := vm1
	want.PendingHostKey = api.NullableOf(serversapi.PendingHostKey{
		Type: ssh.KeyAlgoECDSA256, Fingerprint: fp(changed), SeenAt: seenAt,
	})
	checkServer(t, "getting vm-1 with a pending key", withPending, want)
	if seenAt.Before(vm1.UpdatedAt) {
		t.Errorf("the pending key was seen at %v, before vm-1 was created at %v", seenAt, vm1.CreatedAt)
	}
	checkProblem(t, "the viewer accepting the key", s.send(http.MethodPost, accept, asViewer,
		map[string]string{"fingerprint": fp(changed)}), http.StatusForbidden, "permission_denied",
		"permission: servers.update")
	checkProblem(t, "accepting the old key", s.send(http.MethodPost, accept, asOwner,
		map[string]string{"fingerprint": fp(old)}), http.StatusUnprocessableEntity, "fingerprint_mismatch",
		"body.fingerprint: isn't the fingerprint of the pending host key")
	var accepted serversapi.Server
	decode(t, "accepting the key", s.send(http.MethodPost, accept, asOwner,
		map[string]string{"fingerprint": fp(changed)}), http.StatusOK, &accepted)
	want = vm1
	want.HostKey, want.UpdatedAt = pinned(changed), accepted.UpdatedAt
	checkServer(t, "accepting the key", accepted, want)
	if accepted.UpdatedAt.Before(seenAt) {
		t.Errorf("the key was accepted at %v, before it was seen at %v", accepted.UpdatedAt, seenAt)
	}
	checkProbe(t, "pinging vm-1 once its key accepted", s.send(http.MethodPost, ping, asViewer, nil),
		succeeded(changed))
	checkProblem(t, "accepting the key again", s.send(http.MethodPost, accept, asOwner,
		map[string]string{"fingerprint": fp(changed)}), http.StatusConflict, "no_pending_host_key")

	// A change of the user probes the server, which must let the user in.
	vm1Path := at(serversapi.ServerPath, p, vm1.ID)
	checkProblem(t, "changing vm-1's user to one that the key can't sign in as", s.send(http.MethodPatch, vm1Path,
		asOwner, map[string]any{"ssh_user": "deploy"}), http.StatusUnprocessableEntity, "server_probe_failed",
		"error.code: auth_failed", "error.message: the server refused the SSH key for the user deploy")
	checkProblem(t, "the viewer renaming vm-1", s.send(http.MethodPatch, vm1Path, asViewer,
		map[string]any{"name": "web"}), http.StatusForbidden, "permission_denied", "permission: servers.update")
	// A move pins the key that the host at the new port presents, which
	// the expected fingerprint names.
	h3 := host(t, pub)
	var moved serversapi.Server
	decode(t, "moving vm-1", s.send(http.MethodPatch, vm1Path, asOwner, map[string]any{
		"name": "web", "description": "", "port": h3.Port(), "cluster_role": servers.ClusterRoleWorker,
		"expected_host_key_fingerprint": fp(h3.HostKey()),
	}), http.StatusOK, &moved)
	want = accepted
	want.Name, want.Description, want.Port, want.ClusterRole = "web", "", h3.Port(), servers.ClusterRoleWorker
	want.HostKey, want.UpdatedAt = pinned(h3.HostKey()), moved.UpdatedAt
	checkServer(t, "moving vm-1", moved, want)

	// A key that servers use can't be deleted: the problem lists them, in
	// the order of their names.
	checkProblem(t, "deleting the key of web and vm-2", s.send(http.MethodDelete, keyPath(p, keyID), asOwner, nil),
		http.StatusConflict, sshkeys.CodeInUse, "servers[0].id: "+vm2.ID, "servers[0].name: vm-2",
		"servers[1].id: "+vm1.ID, "servers[1].name: web")

	// A deleted server is gone, and once none uses the key, the key can go.
	checkProblem(t, "the viewer deleting web", s.send(http.MethodDelete, vm1Path, asViewer, nil),
		http.StatusForbidden, "permission_denied", "permission: servers.delete")
	for _, srv := range []serversapi.Server{moved, vm2} {
		path := at(serversapi.ServerPath, p, srv.ID)
		if rec := s.send(http.MethodDelete, path, asOwner, nil); rec.Code != http.StatusNoContent ||
			rec.Body.Len() != 0 {
			t.Errorf("deleting %s = %d %s, want 204", srv.Name, rec.Code, rec.Body)
		}
		checkProblem(t, "getting "+srv.Name+" once deleted", s.send(http.MethodGet, path, asOwner, nil),
			http.StatusNotFound, "server_not_found")
		checkProblem(t, "deleting "+srv.Name+" again", s.send(http.MethodDelete, path, asOwner, nil),
			http.StatusNotFound, "server_not_found")
	}
	if got := s.list(asOwner, p, ""); len(got.Items) != 0 {
		t.Errorf("the servers once deleted are %+v", got.Items)
	}
	if rec := s.send(http.MethodDelete, keyPath(p, keyID), asOwner, nil); rec.Code != http.StatusNoContent {
		t.Errorf("deleting the key that no server uses = %d %s, want 204", rec.Code, rec.Body)
	}
}

// The server endpoints of a project answer 404 about a server of another
// project, which they leave as it is, and those of a project that the
// caller doesn't see answer 404 about it. An SSH key of another project is
// a 404 too, which no connection tries.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	mine, alsoMine, theirs := s.w.Project(t, owner), s.w.Project(t, owner), s.w.Project(t, other)
	asOwner, asOther := s.signIn(owner), s.signIn(other)
	keyID, pub := s.newKey(owner, alsoMine, "deploy")
	mineKeyID, _ := s.newKey(owner, mine, "deploy")
	h := host(t, pub)
	srv := s.create(asOwner, alsoMine, "vm-1", h, keyID)

	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"getting", http.MethodGet, serversapi.ServerPath, nil},
		{"renaming", http.MethodPatch, serversapi.ServerPath, map[string]any{"name": "renamed"}},
		{"pinging", http.MethodPost, serversapi.PingPath, nil},
		{"accepting the host key of", http.MethodPost, serversapi.AcceptHostKeyPath,
			map[string]any{"fingerprint": srv.HostKey.Fingerprint}},
		{"deleting", http.MethodDelete, serversapi.ServerPath, nil},
	} {
		checkProblem(t, r.what+" the server of another project", s.send(r.method, at(r.path, mine, srv.ID), asOwner,
			r.body), http.StatusNotFound, "server_not_found")
		checkProblem(t, r.what+" a server of a project that the user doesn't see", s.send(r.method,
			at(r.path, alsoMine, srv.ID), asOther, r.body), http.StatusNotFound, "project_not_found")
	}
	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"listing the servers of", http.MethodGet, serversapi.ServersPath, nil},
		{"probing a server for", http.MethodPost, serversapi.ProbePath, connection(h, keyID)},
		{"creating a server in", http.MethodPost, serversapi.ServersPath,
			with(connection(h, keyID), map[string]any{"name": "vm-2"})},
	} {
		checkProblem(t, r.what+" a project that the user doesn't see", s.send(r.method, at(r.path, theirs, ""), asOwner,
			r.body), http.StatusNotFound, "project_not_found")
	}
	for _, r := range []struct {
		what, method, path string
		body               any
	}{
		{"probing", http.MethodPost, at(serversapi.ProbePath, mine, ""), connection(h, keyID)},
		{"creating a server", http.MethodPost, at(serversapi.ServersPath, mine, ""),
			with(connection(h, keyID), map[string]any{"name": "vm-2"})},
		{"changing the key of a server", http.MethodPatch, at(serversapi.ServerPath, alsoMine, srv.ID),
			map[string]any{"ssh_key_id": mineKeyID}},
	} {
		checkProblem(t, r.what+" with a key of another project", s.send(r.method, r.path, asOwner, r.body),
			http.StatusNotFound, "ssh_key_not_found", "body.ssh_key_id: isn't an SSH key of the project")
	}

	var got serversapi.Server
	decode(t, "getting the server", s.send(http.MethodGet, at(serversapi.ServerPath, alsoMine, srv.ID), asOwner, nil),
		http.StatusOK, &got)
	checkServer(t, "getting the server", got, srv)
	if got := h.Commands(); len(got) != 1 {
		t.Errorf("the host ran %q, want the create's command alone", got)
	}
}

// The problems of the operations: their statuses, codes and errors.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asViewer := s.signIn(owner), s.signIn(viewer)
	keyID, pub := s.newKey(owner, p, "deploy")
	h := host(t, pub)
	vm1 := s.create(asOwner, p, "vm-1", h, keyID)
	// free is a host that no server is on.
	free := host(t, pub)
	// create is the body of a create of vm-2 on free, with the fields.
	create := func(fields map[string]any) map[string]any {
		return with(with(connection(free, keyID), map[string]any{"name": "vm-2"}), fields)
	}
	list, probe := at(serversapi.ServersPath, p, ""), at(serversapi.ProbePath, p, "")
	vm1Path, unknown := at(serversapi.ServerPath, p, vm1.ID), ids.New()
	const (
		addressProblem = "body.address: isn't an IP address or a DNS name of up to 253 characters, without a " +
			"scheme or a port"
		fingerprintProblem = "body.expected_host_key_fingerprint: isn't a SHA-256 fingerprint as ssh-keygen -l " +
			"prints it: SHA256: and 43 base64 characters"
	)

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the servers anonymously", http.MethodGet, list, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"probing anonymously", http.MethodPost, probe, "", connection(free, keyID),
			http.StatusUnauthorized, "unauthenticated", nil},
		{"the viewer creating a server", http.MethodPost, list, asViewer, create(nil),
			http.StatusForbidden, "permission_denied", []string{"permission: servers.create"}},
		{"creating a server without a body", http.MethodPost, list, asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"creating a server whose name isn't a DNS label", http.MethodPost, list, asOwner,
			create(map[string]any{"name": "VM-2"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.name: expected string to match pattern ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$"}},
		{"creating a server with an address and a port", http.MethodPost, list, asOwner,
			create(map[string]any{"address": "10.0.0.11:22"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{addressProblem}},
		{"creating a server with a URL", http.MethodPost, list, asOwner,
			create(map[string]any{"address": "ssh://vm-2"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{addressProblem}},
		{"creating a server with an address with a zone", http.MethodPost, list, asOwner,
			create(map[string]any{"address": "fe80::1%eth0"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.address: has an IPv6 zone"}},
		{"creating a server without an address", http.MethodPost, list, asOwner,
			create(map[string]any{"address": ""}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.address: expected length >= 1"}},
		{"creating a server on the port 0", http.MethodPost, list, asOwner,
			create(map[string]any{"port": 0}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.port: expected number >= 1"}},
		{"creating a server on the port 65536", http.MethodPost, list, asOwner,
			create(map[string]any{"port": 65536}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.port: expected number <= 65535"}},
		{"creating a server with a user that isn't a user name", http.MethodPost, list, asOwner,
			create(map[string]any{"ssh_user": "Root"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.ssh_user: expected string to match pattern ^[a-z_][a-z0-9_-]{0,31}$"}},
		{"creating a server with another cluster role", http.MethodPost, list, asOwner,
			create(map[string]any{"cluster_role": "leader"}), http.StatusUnprocessableEntity, "validation_failed",
			[]string{`body.cluster_role: expected value to be one of "manager, worker, database"`}},
		{"creating a server with an MD5 fingerprint", http.MethodPost, list, asOwner,
			create(map[string]any{"expected_host_key_fingerprint": "MD5:" + strings.Repeat("00:", 15) + "00"}),
			http.StatusUnprocessableEntity, "validation_failed", []string{fingerprintProblem}},
		{"creating a server with several invalid fields", http.MethodPost, list, asOwner,
			create(map[string]any{"address": "vm-2:22", "expected_host_key_fingerprint": "SHA256:x"}),
			http.StatusUnprocessableEntity, "validation_failed", []string{addressProblem, fingerprintProblem}},
		{"creating a server with a key that doesn't exist", http.MethodPost, list, asOwner,
			create(map[string]any{"ssh_key_id": ids.New()}), http.StatusNotFound, "ssh_key_not_found",
			[]string{"body.ssh_key_id: isn't an SSH key of the project"}},
		{"creating a server that nothing answers for", http.MethodPost, list, asOwner,
			create(map[string]any{"port": sshtest.ClosedPort(t)}), http.StatusUnprocessableEntity,
			servers.CodeProbeFailed, []string{
				"error.code: unreachable", "error.message: the server refused the connection: nothing listens on the port",
			}},
		{"creating a server whose name is taken", http.MethodPost, list, asOwner,
			create(map[string]any{"name": "vm-1"}), http.StatusConflict, "server_name_taken",
			[]string{"body.name: is taken"}},
		{"probing with a key that doesn't exist", http.MethodPost, probe, asOwner,
			with(connection(free, keyID), map[string]any{"ssh_key_id": ids.New()}), http.StatusNotFound,
			"ssh_key_not_found", []string{"body.ssh_key_id: isn't an SSH key of the project"}},
		{"listing the servers of another cluster role", http.MethodGet, list + "?cluster_role=leader", asOwner, nil,
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{`query.cluster_role: expected value to be one of "manager, worker, database"`}},
		{"getting a server that doesn't exist", http.MethodGet, at(serversapi.ServerPath, p, unknown), asOwner, nil,
			http.StatusNotFound, "server_not_found", nil},
		{"updating a server that doesn't exist", http.MethodPatch, at(serversapi.ServerPath, p, unknown), asOwner,
			map[string]any{"name": "web"}, http.StatusNotFound, "server_not_found", nil},
		{"expecting a fingerprint without a move", http.MethodPatch, vm1Path, asOwner,
			map[string]any{"name": "web", "expected_host_key_fingerprint": fp(h.HostKey())},
			http.StatusUnprocessableEntity, "validation_failed", []string{
				"body.expected_host_key_fingerprint: is given without a change of the address or the port",
			}},
		{"pinging a server that doesn't exist", http.MethodPost, at(serversapi.PingPath, p, unknown), asOwner, nil,
			http.StatusNotFound, "server_not_found", nil},
		{"accepting the host key of a server without a pending one", http.MethodPost,
			at(serversapi.AcceptHostKeyPath, p, vm1.ID), asOwner, map[string]any{"fingerprint": fp(h.HostKey())},
			http.StatusConflict, "no_pending_host_key", nil},
		{"accepting a fingerprint that's too long", http.MethodPost, at(serversapi.AcceptHostKeyPath, p, vm1.ID),
			asOwner, map[string]any{"fingerprint": strings.Repeat("a", 101)},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.fingerprint: expected length <= 100"}},
		{"accepting the host key of a server that doesn't exist", http.MethodPost,
			at(serversapi.AcceptHostKeyPath, p, unknown), asOwner, map[string]any{"fingerprint": fp(h.HostKey())},
			http.StatusNotFound, "server_not_found", nil},
		{"deleting a server that doesn't exist", http.MethodDelete, at(serversapi.ServerPath, p, unknown), asOwner,
			nil, http.StatusNotFound, "server_not_found", nil},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}

	// The refused requests changed nothing, and connected to no host.
	var got serversapi.Server
	decode(t, "getting vm-1", s.send(http.MethodGet, vm1Path, asOwner, nil), http.StatusOK, &got)
	checkServer(t, "getting vm-1", got, vm1)
	if got := s.list(asOwner, p, ""); !reflect.DeepEqual(got.Items, []serversapi.Server{vm1}) {
		t.Errorf("the servers are %+v, want vm-1 alone", got.Items)
	}
	if got := free.Commands(); len(got) != 0 {
		t.Errorf("the free host ran %q", got)
	}
}

// Each user can probe 20 times a minute, and ping 30 times a minute,
// whatever the requests' outcomes. A request over the limit is a 429 that
// says when to try again, which doesn't reach the server. Each user has
// their own count, which refills over time.
func TestRateLimits(t *testing.T) {
	s := newServer(t)
	owner, maintainer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, maintainer, rbac.MaintainerRole)
	asOwner, asMaintainer := s.signIn(owner), s.signIn(maintainer)
	keyID, pub := s.newKey(owner, p, "deploy")
	h := host(t, pub)
	vm1 := s.create(asOwner, p, "vm-1", h, keyID)

	for _, op := range []struct {
		name, path string
		body       any
		limit      ratelimit.Limit
		// retryAfter is the Retry-After of a request over the limit: the
		// seconds until the next request is allowed.
		retryAfter string
	}{
		{"probe", at(serversapi.ProbePath, p, ""), connection(h, keyID), serversapi.ProbeRateLimit, "3"},
		{"ping", at(serversapi.PingPath, p, vm1.ID), nil, serversapi.PingRateLimit, "2"},
	} {
		if op.limit.Per != time.Minute {
			t.Errorf("the %s's limit is %v, want a count per minute", op.name, op.limit)
		}
		commands := len(h.Commands())
		for i := range op.limit.Count {
			checkProbe(t, fmt.Sprintf("the owner's %s %d", op.name, i+1), s.send(http.MethodPost, op.path, asOwner,
				op.body), succeeded(h.HostKey()))
		}
		rec := s.send(http.MethodPost, op.path, asOwner, op.body)
		checkProblem(t, "the owner's "+op.name+" over the limit", rec, http.StatusTooManyRequests, "rate_limited")
		if got := rec.Header().Get("Retry-After"); got != op.retryAfter {
			t.Errorf("the owner's %s over the limit has the Retry-After %q, want %s", op.name, got, op.retryAfter)
		}
		if got := len(h.Commands()) - commands; got != op.limit.Count {
			t.Errorf("the host ran %d commands for %d allowed %ss", got, op.limit.Count, op.name)
		}
		checkProbe(t, "the maintainer's "+op.name, s.send(http.MethodPost, op.path, asMaintainer, op.body),
			succeeded(h.HostKey()))
	}
	if serversapi.ProbeRateLimit.Count != 20 || serversapi.PingRateLimit.Count != 30 {
		t.Errorf("the limits are %v for probes and %v for pings, want 20 and 30 a minute",
			serversapi.ProbeRateLimit, serversapi.PingRateLimit)
	}

	// 3 s later, the owner can probe once more, and ping once more.
	s.clock.now = s.clock.now.Add(3 * time.Second)
	probe := at(serversapi.ProbePath, p, "")
	checkProbe(t, "the owner's probe 3 s later", s.send(http.MethodPost, probe, asOwner, connection(h, keyID)),
		succeeded(h.HostKey()))
	checkProblem(t, "the owner's second probe 3 s later", s.send(http.MethodPost, probe, asOwner,
		connection(h, keyID)), http.StatusTooManyRequests, "rate_limited")
	checkProbe(t, "the owner's ping 3 s later", s.send(http.MethodPost, at(serversapi.PingPath, p, vm1.ID), asOwner,
		nil), succeeded(h.HostKey()))
}

// The OpenAPI document gives the limits of the connections, the defaults of
// the fields, and their values.
func TestOpenAPI(t *testing.T) {
	s := newServer(t)
	oapi := s.a.OpenAPI()
	limits := []string{
		fmt.Sprintf("a %d s connect timeout", servers.ConnectTimeout/time.Second),
		fmt.Sprintf("a %d s handshake deadline", servers.HandshakeTimeout/time.Second),
		fmt.Sprintf("a %d s limit for the command, %s,", servers.CommandTimeout/time.Second, servers.Command),
	}
	for _, op := range []struct {
		name        string
		description string
	}{
		{"probe-server", oapi.Paths[serversapi.ProbePath].Post.Description},
		{"create-server", oapi.Paths[serversapi.ServersPath].Post.Description},
	} {
		for _, want := range limits {
			if !strings.Contains(op.description, want) {
				t.Errorf("the description of %s doesn't say %q", op.name, want)
			}
		}
	}

	schemas := oapi.Components.Schemas.Map()
	code := schemas["ProbeError"].Properties["code"]
	if want := []any{
		servers.ProbeUnreachable, servers.ProbeTimeout, servers.ProbeAuthFailed, servers.ProbeHostKeyChanged,
		servers.ProbeCommandFailed,
	}; !slices.Equal(code.Enum, want) {
		t.Errorf("the codes of the errors of probes are %q, want %q", code.Enum, want)
	}
	for _, want := range []string{
		fmt.Sprintf("the connection (%d s)", servers.ConnectTimeout/time.Second),
		fmt.Sprintf("the SSH handshake (%d s)", servers.HandshakeTimeout/time.Second),
		fmt.Sprintf("the command (%d s)", servers.CommandTimeout/time.Second),
	} {
		if !strings.Contains(code.Description, want) {
			t.Errorf("the description of the codes of the errors of probes doesn't say %q", want)
		}
	}
	keyTypes := []any{
		ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA,
	}
	for _, name := range []string{"HostKey", "PendingHostKey", "ProbeHostKey"} {
		if got := schemas[name].Properties["type"].Enum; !slices.Equal(got, keyTypes) {
			t.Errorf("the types of %s are %q, want %q", name, got, keyTypes)
		}
	}
	for _, name := range []string{"ProbeRequest", "CreateServerRequest"} {
		props := schemas[name].Properties
		if got := props["port"].Default; got != servers.DefaultPort {
			t.Errorf("the default port of %s is %v, want %d", name, got, servers.DefaultPort)
		}
		if got := props["address"].MaxLength; got == nil || *got != servers.MaxAddressLength {
			t.Errorf("the address of %s has the maximum length %v, want %d", name, got, servers.MaxAddressLength)
		}
	}
	// The default role depends on the project's type (P44), which the schema
	// can't say: a default there would send a database project a worker.
	if got := schemas["CreateServerRequest"].Properties["cluster_role"].Default; got != nil {
		t.Errorf("the default cluster role is %v in the schema, want none", got)
	}
}
