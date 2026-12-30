package servers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// tick moves the clock an hour on, and returns the new time.
func (c *clock) tick() time.Time {
	c.now = c.now.Add(time.Hour)
	return c.now
}

// env is a test's world: a project, its owner, the project's SSH key
// deploy, and the Service of the servers.
type env struct {
	t     *testing.T
	w     *testworld.World
	s     *servers.Service
	keys  *sshkeys.Service
	clock *clock
	owner users.User
	// p is the ID of the project.
	p string
	// key is the SSH key deploy, and pub its public key.
	key sshkeys.Key
	pub ssh.PublicKey
	// ctx is the owner's.
	ctx context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	s := servers.New(w.DB, w.RBAC, keys, w.Audit)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	servers.SetNow(s, c.Now)
	owner := w.User(t)
	e := &env{
		t: t, w: w, s: s, keys: keys, clock: c, owner: owner, p: w.Project(t, owner),
		ctx: testworld.As(t.Context(), owner),
	}
	e.key, e.pub = e.newKey(e.p, "deploy")
	return e
}

// newKey generates an SSH key called name in the project with the ID, as
// the owner, and returns it with its public key.
func (e *env) newKey(projectID, name string) (sshkeys.Key, ssh.PublicKey) {
	e.t.Helper()
	k, err := e.keys.Create(e.ctx, projectID, sshkeys.NewKey{Name: name, Generate: true})
	if err != nil {
		e.t.Fatalf("generating the key %s: %v", name, err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		e.t.Fatal(err)
	}
	return k, pub
}

// host starts an SSH server on which the key deploy signs in as root.
func (e *env) host() *sshtest.Server {
	h := sshtest.Start(e.t)
	h.Authorize("root", e.pub)
	return h
}

// conn returns the connection to h as root, with the key deploy.
func (e *env) conn(h *sshtest.Server) servers.Connection {
	return servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: e.key.ID}
}

// create creates the worker called name on h, in the project, as the
// owner, trusting its host key on first use.
func (e *env) create(name string, h *sshtest.Server) servers.Server {
	e.t.Helper()
	srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: name, Connection: e.conn(h)})
	if err != nil {
		e.t.Fatalf("creating the server %s: %v", name, err)
	}
	return srv
}

// get returns the server with the ID of the project, as the owner sees it.
func (e *env) get(id string) servers.Server {
	e.t.Helper()
	srv, err := e.s.Get(e.ctx, e.p, id)
	if err != nil {
		e.t.Fatalf("getting the server %s: %v", id, err)
	}
	return srv
}

// once returns a function for sshtest.Server.OnConnect that runs f for the
// first connection alone. Later connections, such as those that f makes,
// run nothing.
func once(f func()) func() {
	var done atomic.Bool
	return func() {
		if done.CompareAndSwap(false, true) {
			f()
		}
	}
}

func ptr[T any](v T) *T { return &v }

// fp returns the fingerprint of key.
func fp(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}

// hostKey returns the HostKey of key.
func hostKey(key ssh.PublicKey) servers.HostKey {
	return servers.HostKey{
		Type:        key.Type(),
		Fingerprint: fp(key),
		PublicKey:   strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n"),
	}
}

// succeeded returns the result of a probe of the host with the name and the
// architecture, which presented key.
func succeeded(hostname, arch string, key ssh.PublicKey) servers.Result {
	hk := hostKey(key)
	return servers.Result{OK: true, Hostname: hostname, Arch: arch, HostKey: &hk}
}

// failed returns the result of a probe that failed with the code and the
// message, after the server presented key, or before it did when key is
// nil.
func failed(code, message string, key ssh.PublicKey) servers.Result {
	res := servers.Result{Error: &servers.ProbeError{Code: code, Message: message}}
	if key != nil {
		hk := hostKey(key)
		res.HostKey = &hk
	}
	return res
}

// show returns v as JSON, for messages.
func show(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return string(b)
}

// checkServer fails the test unless got is want, without an error.
func checkServer(t *testing.T, what string, got servers.Server, err error, want servers.Server) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %s, %v\nwant %s", what, show(got), err, show(want))
	}
}

// checkResult fails the test unless res is want, with a latency, without
// an error.
func checkResult(t *testing.T, what string, res servers.Result, err error, want servers.Result) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if res.Latency <= 0 {
		t.Errorf("%s: the latency is %v", what, res.Latency)
	}
	res.Latency = 0
	if !reflect.DeepEqual(res, want) {
		t.Errorf("%s = %s\nwant %s", what, show(res), show(want))
	}
}

// checkCode fails the test unless err is the application error of the kind
// with the code.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
	}
}

// checkError fails the test unless err is the application error of the
// kind with the code and the details, each "location: message", or the
// location alone when the message doesn't matter.
func checkError(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	got := []string{}
	for i, d := range e.Details {
		if i < len(details) && details[i] == d.Location {
			got = append(got, d.Location)
		} else {
			got = append(got, d.Location+": "+d.Message)
		}
	}
	if details == nil {
		details = []string{}
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s: the details of %s are %q, want %q", what, code, got, details)
	}
}

// checkMessage fails the test unless err is an application error with the
// message.
func checkMessage(t *testing.T, what string, err error, message string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Message != message {
		t.Errorf("%s: %v, want the message %q", what, err, message)
	}
}

// event is an audit event about a server, as checkEvents wants it.
type event struct {
	action audit.Action
	// actorID is the ID of the user who acted.
	actorID string
	// serverID is the ID of the server.
	serverID string
	// details is the JSON of the event's details.
	details string
}

// created returns the server.created event of srv, by its creator.
func created(srv servers.Server) event {
	return event{audit.ServerCreated, srv.CreatedBy, srv.ID, fmt.Sprintf(
		`{"name": %q, "address": %q, "port": %d, "ssh_user": %q, "ssh_key_id": %q, "cluster_role": %q}`,
		srv.Name, srv.Address, srv.Port, srv.SSHUser, srv.SSHKeyID, srv.ClusterRole)}
}

// pinned returns the server.host_key_recorded event of key, pinned for the
// server with the ID by the user, with the trust, in place of the key with
// the fingerprint old, or of none when it's "".
func pinned(serverID, by string, key servers.HostKey, trust, old string) event {
	details := fmt.Sprintf(`{"state": "pinned", "key_type": %q, "fingerprint": %q, "trust": %q`,
		key.Type, key.Fingerprint, trust)
	if old != "" {
		details += fmt.Sprintf(`, "old_fingerprint": %q`, old)
	}
	return event{audit.ServerHostKeyRecorded, by, serverID, details + "}"}
}

// pending returns the server.host_key_recorded event of the key with the
// fingerprint next, recorded by the user as the pending key of the server
// with the ID, which pins the key with the fingerprint old.
func pending(serverID, by, old, next string) event {
	return event{audit.ServerHostKeyRecorded, by, serverID,
		fmt.Sprintf(`{"state": "pending", "old_fingerprint": %q, "new_fingerprint": %q}`, old, next)}
}

// accepted returns the server.host_key_accepted event of key, accepted by
// the user for the server with the ID, which pinned the key with the
// fingerprint old.
func accepted(serverID, by string, key servers.HostKey, old string) event {
	return event{audit.ServerHostKeyAccepted, by, serverID, fmt.Sprintf(
		`{"key_type": %q, "old_fingerprint": %q, "new_fingerprint": %q}`, key.Type, old, key.Fingerprint)}
}

// updated returns the server.updated event of the fields of the server with
// the ID, changed by the user.
func updated(serverID, by string, fields ...string) event {
	return event{audit.ServerUpdated, by, serverID, `{"fields": ` + show(fields) + `}`}
}

// deleted returns the server.deleted event of srv, deleted by the user.
func deleted(srv servers.Server, by string) event {
	return event{audit.ServerDeleted, by, srv.ID, fmt.Sprintf(`{"name": %q, "address": %q}`, srv.Name, srv.Address)}
}

// checkEvents fails the test unless the server.* events of the project are
// the wanted ones, newest first, each a success.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "server."}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Each event as a line: what, how it ended, by whom, in which project,
	// to what, and the details as canonical JSON.
	line := func(action audit.Action, outcome audit.Outcome, actor audit.Actor, projectID, targetType, targetID string,
		details []byte,
	) string {
		var v any
		if err := json.Unmarshal(details, &v); err != nil {
			t.Fatalf("the details %s: %v", details, err)
		}
		canonical, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %s by %s:%s in %s on %s:%s %s",
			action, outcome, actor.Type, actor.ID, projectID, targetType, targetID, canonical)
	}
	got, wanted := []string{}, []string{}
	for _, e := range entries {
		got = append(got, line(e.Action, e.Outcome, audit.Actor{Type: e.Actor.Type, ID: e.Actor.ID},
			e.ProjectID, e.TargetType, e.TargetID, e.Details))
	}
	for _, e := range want {
		wanted = append(wanted, line(e.action, audit.Success, audit.Actor{Type: audit.ActorUser, ID: e.actorID},
			projectID, servers.TargetType, e.serverID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's server.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// checkNoServers fails the test unless the project has no servers.
func checkNoServers(t *testing.T, e *env, projectID string) {
	t.Helper()
	rows, err := e.w.DB.Read().ListServers(t.Context(), queries.ListServersParams{ProjectID: projectID, RowLimit: 10})
	if err != nil || len(rows) != 0 {
		t.Errorf("the project has %d servers, %v; want none", len(rows), err)
	}
}

// Create probes the server, and pins the host key that the probe saw:
// trusted on first use, or with the expected fingerprint.
func TestCreate(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	h.Handle(sshtest.Answer("web-1", "aarch64"))

	const description = "Serves the **web** site."
	srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "web-1", Description: description, Connection: e.conn(h)})
	web := servers.Server{
		ID: srv.ID, ProjectID: e.p, Name: "web-1", Description: description, Connection: e.conn(h),
		ClusterRole: servers.ClusterRoleWorker, HostKey: hostKey(h.HostKey()),
		CreatedAt: e.clock.now, CreatedBy: e.owner.ID, UpdatedAt: e.clock.now, UpdatedBy: e.owner.ID,
	}
	checkServer(t, "Create", srv, err, web)
	if !ids.Valid(srv.ID) {
		t.Errorf("the server's ID %q isn't an ID", srv.ID)
	}
	got, err := e.s.Get(e.ctx, e.p, srv.ID)
	checkServer(t, "Get", got, err, web)
	// The probe signed in as root, and ran the command, alone.
	if u, c := h.Users(), h.Commands(); !slices.Equal(u, []string{"root"}) || !slices.Equal(c, []string{servers.Command}) {
		t.Errorf("the host saw the users %q and the commands %q, want root and %q", u, c, servers.Command)
	}

	// A manager, with the fingerprint of its host key, by a DNS name in
	// capitals.
	hm := e.host()
	c := e.conn(hm)
	c.Address = "LocalHost"
	srv, err = e.s.Create(e.ctx, e.p, servers.NewServer{
		Name: "manager", Connection: c, ClusterRole: servers.ClusterRoleManager,
		ExpectedHostKeyFingerprint: fp(hm.HostKey()),
	})
	manager := servers.Server{
		ID: srv.ID, ProjectID: e.p, Name: "manager", Connection: c, ClusterRole: servers.ClusterRoleManager,
		HostKey:   hostKey(hm.HostKey()),
		CreatedAt: e.clock.now, CreatedBy: e.owner.ID, UpdatedAt: e.clock.now, UpdatedBy: e.owner.ID,
	}
	manager.Address = "localhost"
	checkServer(t, "Create the manager", srv, err, manager)

	checkEvents(t, e.w, e.p,
		pinned(manager.ID, e.owner.ID, manager.HostKey, "expected_fingerprint", ""),
		created(manager),
		pinned(web.ID, e.owner.ID, web.HostKey, "first_use", ""),
		created(web),
	)
}

// A host key without the expected fingerprint is refused before the probe
// signs in, and saves nothing.
func TestCreateHostKeyMismatch(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	other := sshtest.NewHostKey(t, ssh.KeyAlgoED25519).PublicKey()
	_, err := e.s.Create(e.ctx, e.p, servers.NewServer{
		Name: "web", Connection: e.conn(h), ExpectedHostKeyFingerprint: fp(other),
	})
	checkError(t, "Create with the fingerprint of another key", err, apperr.Validation, servers.CodeHostKeyMismatch,
		"body.expected_host_key_fingerprint: the server presented the ssh-ed25519 key "+fp(h.HostKey()))
	checkMessage(t, "Create with the fingerprint of another key", err,
		"the server presented another host key than the expected one")
	if u := h.Users(); len(u) != 0 {
		t.Errorf("the probe signed in as %q", u)
	}

	// The fingerprint of another of the host's keys, of a weaker type, is
	// refused too: the probe asks for the strongest type first, and doesn't
	// collect the others.
	ed, ec := sshtest.NewHostKey(t, ssh.KeyAlgoED25519), sshtest.NewHostKey(t, ssh.KeyAlgoECDSA256)
	h.SetHostKeys(ec, ed)
	_, err = e.s.Create(e.ctx, e.p, servers.NewServer{
		Name: "web", Connection: e.conn(h), ExpectedHostKeyFingerprint: fp(ec.PublicKey()),
	})
	checkError(t, "Create with the fingerprint of the host's ECDSA key", err, apperr.Validation,
		servers.CodeHostKeyMismatch,
		"body.expected_host_key_fingerprint: the server presented the ssh-ed25519 key "+fp(ed.PublicKey()))
	if u := h.Users(); len(u) != 0 {
		t.Errorf("the probe signed in as %q", u)
	}
	checkNoServers(t, e, e.p)
	checkEvents(t, e.w, e.p)
}

func TestCreateRefuses(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	var connections atomic.Int32
	h.OnConnect(func() { connections.Add(1) })
	operator, viewer, outsider := e.w.User(t), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	elsewhere, _ := e.newKey(e.w.Project(t, e.owner), "deploy")
	valid := servers.NewServer{Name: "web", Connection: e.conn(h)}
	sha256 := "SHA256:" + strings.Repeat("A", 43)

	invalid := []struct {
		name   string
		change func(*servers.NewServer)
		// details are the error's details, as checkError wants them.
		details []string
	}{
		{"no name", func(ns *servers.NewServer) { ns.Name = "" }, []string{"body.name"}},
		{"a name in capitals", func(ns *servers.NewServer) { ns.Name = "Web" }, []string{"body.name"}},
		{"a name with a dot", func(ns *servers.NewServer) { ns.Name = "web.1" }, []string{"body.name"}},
		{"a name with an underscore", func(ns *servers.NewServer) { ns.Name = "web_1" }, []string{"body.name"}},
		{"a name with a hyphen first", func(ns *servers.NewServer) { ns.Name = "-web" }, []string{"body.name"}},
		{"a name with a hyphen last", func(ns *servers.NewServer) { ns.Name = "web-" }, []string{"body.name"}},
		{"a name with a space", func(ns *servers.NewServer) { ns.Name = " web" }, []string{
			"body.name: isn't a DNS label: 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last",
		}},
		{"a long name", func(ns *servers.NewServer) { ns.Name = strings.Repeat("a", 64) }, []string{"body.name"}},
		{"a long description", func(ns *servers.NewServer) {
			ns.Description = strings.Repeat("é", projects.MaxDescriptionLength+1)
		}, []string{"body.description"}},
		{"a description with a bell", func(ns *servers.NewServer) { ns.Description = "ding\a" }, []string{"body.description"}},
		{"no address", func(ns *servers.NewServer) { ns.Address = "" }, []string{"body.address"}},
		{"an address with a scheme", func(ns *servers.NewServer) { ns.Address = "ssh://web" }, []string{"body.address"}},
		{"an address with a port", func(ns *servers.NewServer) { ns.Address = "web:22" }, []string{"body.address"}},
		{"an IPv6 address with a zone", func(ns *servers.NewServer) { ns.Address = "fe80::1%en0" },
			[]string{"body.address: has an IPv6 zone"}},
		{"an IPv4 address with three fields", func(ns *servers.NewServer) { ns.Address = "10.0.1" }, []string{
			"body.address: isn't an IP address or a DNS name of up to 253 characters, without a scheme or a port",
		}},
		{"a negative port", func(ns *servers.NewServer) { ns.Port = -1 }, []string{"body.port: isn't between 1 and 65535"}},
		{"a port above 65535", func(ns *servers.NewServer) { ns.Port = 65536 }, []string{"body.port"}},
		{"no user", func(ns *servers.NewServer) { ns.SSHUser = "" }, []string{"body.ssh_user"}},
		{"a user in capitals", func(ns *servers.NewServer) { ns.SSHUser = "Root" }, []string{"body.ssh_user"}},
		{"a user with a digit first", func(ns *servers.NewServer) { ns.SSHUser = "1root" }, []string{"body.ssh_user"}},
		{"a user with a space", func(ns *servers.NewServer) { ns.SSHUser = "ro ot" }, []string{"body.ssh_user"}},
		{"a long user", func(ns *servers.NewServer) { ns.SSHUser = "r" + strings.Repeat("o", 32) }, []string{
			"body.ssh_user: isn't a user name: a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -",
		}},
		{"another cluster role", func(ns *servers.NewServer) { ns.ClusterRole = "Manager" },
			[]string{"body.cluster_role: isn't manager, worker or database"}},
		{"an MD5 fingerprint", func(ns *servers.NewServer) {
			ns.ExpectedHostKeyFingerprint = "MD5:16:27:ac:a5:76:28:2d:36:63:1b:56:4d:eb:df:a6:48"
		}, []string{"body.expected_host_key_fingerprint"}},
		{"a short fingerprint", func(ns *servers.NewServer) { ns.ExpectedHostKeyFingerprint = sha256[:len(sha256)-1] },
			[]string{"body.expected_host_key_fingerprint"}},
		{"a padded fingerprint", func(ns *servers.NewServer) { ns.ExpectedHostKeyFingerprint = sha256 + "=" }, []string{
			"body.expected_host_key_fingerprint: isn't a SHA-256 fingerprint as ssh-keygen -l prints it: " +
				"SHA256: and 43 base64 characters",
		}},
		{"everything", func(ns *servers.NewServer) {
			*ns = servers.NewServer{
				Name: "Web", Description: "\a", Connection: servers.Connection{Address: "web:22", Port: -1, SSHUser: "Root"},
				ClusterRole: "boss", ExpectedHostKeyFingerprint: "SHA256:",
			}
		}, []string{
			"body.name", "body.description", "body.address", "body.port", "body.ssh_user", "body.cluster_role",
			"body.expected_host_key_fingerprint",
		}},
	}
	for _, tt := range invalid {
		ns := valid
		tt.change(&ns)
		_, err := e.s.Create(e.ctx, e.p, ns)
		checkError(t, tt.name, err, apperr.Validation, "validation_failed", tt.details...)
	}

	missingKey := []string{"body.ssh_key_id: isn't an SSH key of the project"}
	for _, tt := range []struct {
		name, keyID string
	}{
		{"a key of another project", elsewhere.ID},
		{"a key that doesn't exist", ids.New()},
		{"no key", ""},
	} {
		ns := valid
		ns.SSHKeyID = tt.keyID
		_, err := e.s.Create(e.ctx, e.p, ns)
		checkError(t, tt.name, err, apperr.NotFound, "ssh_key_not_found", missingKey...)
	}

	for _, tt := range []struct {
		name      string
		ctx       context.Context
		projectID string
		kind      apperr.Kind
		code      string
	}{
		{"an operator", testworld.As(t.Context(), operator), e.p, apperr.Forbidden, rbac.CodePermissionDenied},
		{"a viewer", testworld.As(t.Context(), viewer), e.p, apperr.Forbidden, rbac.CodePermissionDenied},
		{"an outsider", testworld.As(t.Context(), outsider), e.p, apperr.NotFound, "project_not_found"},
		{"a project that doesn't exist", e.ctx, ids.New(), apperr.NotFound, "project_not_found"},
		{"anonymous", testworld.Anonymous(t.Context()), e.p, apperr.Unauthenticated, "unauthenticated"},
	} {
		_, err := e.s.Create(tt.ctx, tt.projectID, valid)
		checkCode(t, tt.name, err, tt.kind, tt.code)
	}

	if n := connections.Load(); n != 0 {
		t.Errorf("the refused creations connected to the host %d times", n)
	}
	checkNoServers(t, e, e.p)
	checkEvents(t, e.w, e.p)

	// A probe that fails is a 422 that carries its error.
	h.SetMode(sshtest.DropOnSignIn)
	_, err := e.s.Create(e.ctx, e.p, valid)
	const dropped = "the server closed the connection during the SSH handshake"
	checkError(t, "a probe that fails", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: unreachable", "error.message: "+dropped)
	checkMessage(t, "a probe that fails", err, "the probe of the server failed: "+dropped)
	h.SetMode(sshtest.SSH)
	ns := valid
	ns.SSHUser = "nobody"
	_, err = e.s.Create(e.ctx, e.p, ns)
	checkError(t, "a user that the key can't sign in as", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: auth_failed", "error.message: the server refused the SSH key for the user nobody")
	checkNoServers(t, e, e.p)
	checkEvents(t, e.w, e.p)
}

// A port of 0 is DefaultPort, and a cluster role of "" is a worker's.
func TestDefaults(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	// The connections go to h, whatever their port.
	var dialed []string
	servers.SetDialContext(e.s, func(ctx context.Context, network, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort(h.Address(), strconv.Itoa(h.Port())))
	})
	c := e.conn(h)
	c.Port = 0
	res, err := e.s.Probe(e.ctx, e.p, c)
	checkResult(t, "Probe on port 0", res, err, succeeded("sshtest", "x86_64", h.HostKey()))
	srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "web", Connection: c, ClusterRole: ""})
	if err != nil || srv.Port != 22 || srv.ClusterRole != servers.ClusterRoleWorker {
		t.Errorf("Create on port 0, without a cluster role = %s, %v; want a worker on port 22", show(srv), err)
	}
	if want := net.JoinHostPort(h.Address(), "22"); !slices.Equal(dialed, []string{want, want}) {
		t.Errorf("Probe and Create dialed %q, want %s twice", dialed, want)
	}
	if servers.DefaultPort != 22 {
		t.Errorf("DefaultPort = %d, want 22", servers.DefaultPort)
	}
}

func TestNames(t *testing.T) {
	e := newEnv(t)
	h1, h2, h3 := e.host(), e.host(), e.host()
	var connections atomic.Int32
	h2.OnConnect(func() { connections.Add(1) })
	web := e.create("web", h1)

	// The name is checked before the probe.
	_, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "web", Connection: e.conn(h2)})
	checkError(t, "creating a second server called web", err, apperr.Conflict, "server_name_taken", "body.name: is taken")
	if n := connections.Load(); n != 0 {
		t.Errorf("creating a second server called web connected to its host %d times", n)
	}
	// Each project has names of its own.
	other := e.w.Project(t, e.owner)
	key, pub := e.newKey(other, "deploy")
	h2.Authorize("root", pub)
	_, err = e.s.Create(e.ctx, other, servers.NewServer{Name: "web", Connection: servers.Connection{
		Address: h2.Address(), Port: h2.Port(), SSHUser: "root", SSHKeyID: key.ID,
	}})
	if err != nil {
		t.Errorf("creating web in another project: %v", err)
	}

	db := e.create("db", h3)
	_, err = e.s.Update(e.ctx, e.p, db.ID, servers.Update{Name: ptr("web")})
	checkError(t, "renaming db to web", err, apperr.Conflict, "server_name_taken", "body.name: is taken")
	// So is an update's, before its probe.
	before := connections.Load()
	_, err = e.s.Update(e.ctx, e.p, db.ID, servers.Update{Name: ptr("web"), Port: ptr(h2.Port())})
	checkError(t, "moving db to h2 as web", err, apperr.Conflict, "server_name_taken", "body.name: is taken")
	if n := connections.Load() - before; n != 0 {
		t.Errorf("moving db to h2 as web connected to h2 %d times", n)
	}
	// A server keeps its own name.
	got, err := e.s.Update(e.ctx, e.p, web.ID, servers.Update{Name: ptr("web")})
	checkServer(t, "Update with the server's own name", got, err, web)
	// Once its server is deleted, a name is free.
	if err := e.s.Delete(e.ctx, e.p, web.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := e.s.Update(e.ctx, e.p, db.ID, servers.Update{Name: ptr("web")}); err != nil || got.Name != "web" {
		t.Errorf("renaming db to the name of a deleted server = %s, %v", show(got), err)
	}

	// A name that another server takes during the probe is refused when
	// the server is saved.
	h4, h5 := e.host(), e.host()
	h4.OnConnect(once(func() {
		if _, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "api", Connection: e.conn(h5)}); err != nil {
			t.Errorf("creating api during the probe: %v", err)
		}
	}))
	_, err = e.s.Create(e.ctx, e.p, servers.NewServer{Name: "api", Connection: e.conn(h4)})
	checkError(t, "creating api while another request does", err, apperr.Conflict, "server_name_taken",
		"body.name: is taken")
}

// A host is one server, in one project, at most: its host key is pinned
// once.
func TestHostAlreadyRegistered(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	web := e.create("web", h)

	// In the project, even by another address.
	c := e.conn(h)
	c.Address = "localhost"
	_, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "web-2", Connection: c})
	checkError(t, "creating web-2 on the host of web", err, apperr.Conflict, "host_already_registered")
	// In another project, which the error doesn't name.
	other := e.w.Project(t, e.owner)
	key, pub := e.newKey(other, "deploy")
	h.Authorize("root", pub)
	oc := servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: key.ID}
	_, err = e.s.Create(e.ctx, other, servers.NewServer{Name: "web", Connection: oc})
	checkError(t, "creating web on the same host in another project", err, apperr.Conflict, "host_already_registered")
	checkMessage(t, "creating web on the same host in another project", err,
		"the host is already registered: another server has its host key pinned, and a host can be one server, "+
			"in one project, at most")
	checkNoServers(t, e, other)
	checkEvents(t, e.w, other)

	// Once its server is deleted, the host is free.
	if err := e.s.Delete(e.ctx, e.p, web.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Create(e.ctx, other, servers.NewServer{Name: "web", Connection: oc}); err != nil {
		t.Errorf("creating web in another project after the first was deleted: %v", err)
	}
}

// Probe connects as Create does, and saves nothing.
func TestProbe(t *testing.T) {
	e := newEnv(t)
	maintainer, viewer, outsider := e.w.User(t), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	h := e.host()
	h.Handle(sshtest.Answer("web-1", "aarch64"))

	res, err := e.s.Probe(testworld.As(t.Context(), maintainer), e.p, e.conn(h))
	checkResult(t, "Probe", res, err, succeeded("web-1", "aarch64", h.HostKey()))
	if u, c := h.Users(), h.Commands(); !slices.Equal(u, []string{"root"}) || !slices.Equal(c, []string{servers.Command}) {
		t.Errorf("the host saw the users %q and the commands %q, want root and %q", u, c, servers.Command)
	}
	// A DNS name, in capitals.
	c := e.conn(h)
	c.Address = "LOCALHOST"
	res, err = e.s.Probe(e.ctx, e.p, c)
	checkResult(t, "Probe of localhost", res, err, succeeded("web-1", "aarch64", h.HostKey()))
	// A probe that fails is a result.
	h.SetMode(sshtest.NotSSH)
	res, err = e.s.Probe(e.ctx, e.p, e.conn(h))
	checkResult(t, "Probe of an HTTP server", res, err, failed(servers.ProbeUnreachable,
		"the server didn't complete an SSH handshake: it may not be an SSH server", nil))
	h.SetMode(sshtest.SSH)

	_, err = e.s.Probe(e.ctx, e.p, servers.Connection{Address: "web:22", Port: 65536, SSHUser: "Root", SSHKeyID: e.key.ID})
	checkError(t, "Probe with invalid fields", err, apperr.Validation, "validation_failed",
		"body.address", "body.port", "body.ssh_user")
	c = e.conn(h)
	c.SSHKeyID = ids.New()
	_, err = e.s.Probe(e.ctx, e.p, c)
	checkError(t, "Probe with a key that doesn't exist", err, apperr.NotFound, "ssh_key_not_found",
		"body.ssh_key_id: isn't an SSH key of the project")
	// Probing is part of creating.
	_, err = e.s.Probe(testworld.As(t.Context(), viewer), e.p, e.conn(h))
	checkCode(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied)
	_, err = e.s.Probe(testworld.As(t.Context(), outsider), e.p, e.conn(h))
	checkCode(t, "an outsider", err, apperr.NotFound, "project_not_found")

	checkNoServers(t, e, e.p)
	checkEvents(t, e.w, e.p)
}

// A server that presents another host key is refused, and the key waits to
// be accepted.
func TestHostKeyChange(t *testing.T) {
	e := newEnv(t)
	maintainer, viewer := e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	asMaintainer, asViewer := testworld.As(t.Context(), maintainer), testworld.As(t.Context(), viewer)
	h := e.host()
	srv := e.create("web", h)
	first := h.HostKey()

	res, err := e.s.Ping(asViewer, e.p, srv.ID)
	checkResult(t, "Ping", res, err, succeeded("sshtest", "x86_64", first))

	// The host is reinstalled, with a new key, of another type.
	reinstalled := sshtest.NewHostKey(t, ssh.KeyAlgoECDSA256)
	second := reinstalled.PublicKey()
	h.SetHostKeys(reinstalled)
	signIns := len(h.Users())
	refused := func(key ssh.PublicKey) servers.Result {
		return failed(servers.ProbeHostKeyChanged, "the server presented the host key "+fp(key)+", not the pinned "+
			fp(first)+": accept the new key if the change is expected", key)
	}
	seen := e.clock.tick()
	res, err = e.s.Ping(asViewer, e.p, srv.ID)
	checkResult(t, "Ping after the new key", res, err, refused(second))
	want := srv
	want.PendingHostKey = &servers.PendingHostKey{HostKey: hostKey(second), SeenAt: seen}
	checkServer(t, "Get after the new key", e.get(srv.ID), nil, want)
	// The key stays pending, from when it was first seen.
	e.clock.tick()
	res, err = e.s.Ping(asViewer, e.p, srv.ID)
	checkResult(t, "a second Ping after the new key", res, err, refused(second))
	checkServer(t, "Get after a second Ping", e.get(srv.ID), nil, want)

	// Another key replaces it.
	third := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h.SetHostKeys(third)
	seen = e.clock.tick()
	res, err = e.s.Ping(asViewer, e.p, srv.ID)
	checkResult(t, "Ping after a third key", res, err, refused(third.PublicKey()))
	want.PendingHostKey = &servers.PendingHostKey{HostKey: hostKey(third.PublicKey()), SeenAt: seen}
	checkServer(t, "Get after a third key", e.get(srv.ID), nil, want)
	if n := len(h.Users()); n != signIns {
		t.Errorf("the pings signed in to the host that presented other keys %d times", n-signIns)
	}

	// An acceptance needs the fingerprint of the pending key, and
	// servers.update.
	for _, fingerprint := range []string{fp(first), fp(second), "SHA256:nope"} {
		_, err := e.s.AcceptHostKey(asMaintainer, e.p, srv.ID, fingerprint)
		checkError(t, "AcceptHostKey("+fingerprint+")", err, apperr.Validation, "fingerprint_mismatch",
			"body.fingerprint: isn't the fingerprint of the pending host key")
	}
	_, err = e.s.AcceptHostKey(asViewer, e.p, srv.ID, fp(third.PublicKey()))
	checkCode(t, "a viewer accepting", err, apperr.Forbidden, rbac.CodePermissionDenied)
	checkServer(t, "Get after the refused acceptances", e.get(srv.ID), nil, want)

	at := e.clock.tick()
	got, err := e.s.AcceptHostKey(asMaintainer, e.p, srv.ID, fp(third.PublicKey()))
	want.HostKey, want.PendingHostKey = hostKey(third.PublicKey()), nil
	want.UpdatedAt, want.UpdatedBy = at, maintainer.ID
	checkServer(t, "AcceptHostKey", got, err, want)
	checkServer(t, "Get after the acceptance", e.get(srv.ID), nil, want)
	res, err = e.s.Ping(asViewer, e.p, srv.ID)
	checkResult(t, "Ping after the acceptance", res, err, succeeded("sshtest", "x86_64", third.PublicKey()))
	_, err = e.s.AcceptHostKey(asMaintainer, e.p, srv.ID, fp(third.PublicKey()))
	checkError(t, "accepting again", err, apperr.Conflict, "no_pending_host_key")

	checkEvents(t, e.w, e.p,
		accepted(srv.ID, maintainer.ID, hostKey(third.PublicKey()), fp(first)),
		pending(srv.ID, viewer.ID, fp(first), fp(third.PublicKey())),
		pending(srv.ID, viewer.ID, fp(first), fp(second)),
		pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""),
		created(srv),
	)
}

// A ping records no pending key for a server whose pinned key changed while
// it connected: the ping refused the key for not being the old pinned key,
// which says nothing about the new one.
func TestPendingAfterAcceptance(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	srv := e.create("web", h)
	first := h.HostKey()
	second, third := sshtest.NewHostKey(t, ssh.KeyAlgoED25519), sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h.SetHostKeys(second)
	if _, err := e.s.Ping(e.ctx, e.p, srv.ID); err != nil {
		t.Fatal(err)
	}
	refused := func(key, pinned ssh.PublicKey) servers.Result {
		return failed(servers.ProbeHostKeyChanged, "the server presented the host key "+fp(key)+", not the pinned "+
			fp(pinned)+": accept the new key if the change is expected", key)
	}

	// The ping starts while the first key is pinned, and the second is
	// accepted before the server presents the third.
	h.SetHostKeys(third)
	h.OnConnect(once(func() {
		if _, err := e.s.AcceptHostKey(e.ctx, e.p, srv.ID, fp(second.PublicKey())); err != nil {
			t.Errorf("accepting the second key during the ping: %v", err)
		}
	}))
	res, err := e.s.Ping(e.ctx, e.p, srv.ID)
	checkResult(t, "Ping", res, err, refused(third.PublicKey(), first))
	if got := e.get(srv.ID); got.HostKey != hostKey(second.PublicKey()) || got.PendingHostKey != nil {
		t.Errorf("after the ping, the server is %s; want the second key pinned, and none pending", show(got))
	}
	// The next ping records the third key, against the second.
	res, err = e.s.Ping(e.ctx, e.p, srv.ID)
	checkResult(t, "the next Ping", res, err, refused(third.PublicKey(), second.PublicKey()))
	checkEvents(t, e.w, e.p,
		pending(srv.ID, e.owner.ID, fp(second.PublicKey()), fp(third.PublicKey())),
		accepted(srv.ID, e.owner.ID, hostKey(second.PublicKey()), fp(first)),
		pending(srv.ID, e.owner.ID, fp(first), fp(second.PublicKey())),
		pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""),
		created(srv),
	)
}

// A pending key that another server pins by now can't be accepted.
func TestAcceptHostKeyTaken(t *testing.T) {
	e := newEnv(t)
	h1, h2 := e.host(), e.host()
	web := e.create("web", h1)
	next := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h1.SetHostKeys(next)
	if _, err := e.s.Ping(e.ctx, e.p, web.ID); err != nil {
		t.Fatal(err)
	}
	want := e.get(web.ID)
	// The key moves to another host, which becomes db.
	h2.SetHostKeys(next)
	e.create("db", h2)
	_, err := e.s.AcceptHostKey(e.ctx, e.p, web.ID, fp(next.PublicKey()))
	checkError(t, "accepting the key of db", err, apperr.Conflict, "host_already_registered")
	checkServer(t, "Get after the refused acceptance", e.get(web.ID), nil, want)
}

// Update changes the fields that are set. A change of the user or the SSH
// key signs in to the server, with the pinned key, and the others don't.
func TestUpdate(t *testing.T) {
	e := newEnv(t)
	maintainer := e.w.User(t)
	e.w.Bind(t, e.p, maintainer, rbac.MaintainerRole)
	asMaintainer := testworld.As(t.Context(), maintainer)
	h := e.host()
	srv := e.create("web", h)
	backup, backupPub := e.newKey(e.p, "backup")
	h.Authorize("deploy", e.pub)
	h.Authorize("deploy", backupPub)

	want := srv
	events := []event{pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""), created(srv)}
	for _, step := range []struct {
		name   string
		upd    servers.Update
		change func(*servers.Server)
		// fields are the fields that change, as the event lists them, or
		// nil when none do.
		fields []string
		// signsIn reports whether the update signs in to the server.
		signsIn bool
	}{
		{"the name", servers.Update{Name: ptr("web-1")}, func(s *servers.Server) { s.Name = "web-1" },
			[]string{"name"}, false},
		{"the description and the cluster role", servers.Update{Description: ptr("Serves."), ClusterRole: ptr("manager")},
			func(s *servers.Server) { s.Description, s.ClusterRole = "Serves.", servers.ClusterRoleManager },
			[]string{"description", "cluster_role"}, false},
		{"nothing", servers.Update{}, nil, nil, false},
		{"every field, as it is", servers.Update{
			Name: ptr("web-1"), Description: ptr("Serves."), Address: ptr(h.Address()), Port: ptr(h.Port()),
			SSHUser: ptr("root"), SSHKeyID: ptr(e.key.ID), ClusterRole: ptr("manager"),
		}, nil, nil, false},
		{"the user", servers.Update{SSHUser: ptr("deploy")}, func(s *servers.Server) { s.SSHUser = "deploy" },
			[]string{"ssh_user"}, true},
		{"the SSH key", servers.Update{SSHKeyID: ptr(backup.ID)}, func(s *servers.Server) { s.SSHKeyID = backup.ID },
			[]string{"ssh_key_id"}, true},
		{"the user and the SSH key", servers.Update{SSHUser: ptr("root"), SSHKeyID: ptr(e.key.ID)},
			func(s *servers.Server) { s.SSHUser, s.SSHKeyID = "root", e.key.ID }, []string{"ssh_user", "ssh_key_id"}, true},
		{"the description, to none", servers.Update{Description: ptr("")}, func(s *servers.Server) { s.Description = "" },
			[]string{"description"}, false},
		{"to a database server", servers.Update{ClusterRole: ptr("database")},
			func(s *servers.Server) { s.ClusterRole = servers.ClusterRoleDatabase }, []string{"cluster_role"}, false},
	} {
		at := e.clock.tick()
		signIns := len(h.Users())
		got, err := e.s.Update(asMaintainer, e.p, srv.ID, step.upd)
		if step.change != nil {
			step.change(&want)
		}
		if step.fields != nil {
			want.UpdatedAt, want.UpdatedBy = at, maintainer.ID
			events = append([]event{updated(srv.ID, maintainer.ID, step.fields...)}, events...)
		}
		checkServer(t, "Update of "+step.name, got, err, want)
		checkServer(t, "Get after the update of "+step.name, e.get(srv.ID), nil, want)
		if signedIn := len(h.Users()) > signIns; signedIn != step.signsIn {
			t.Errorf("the update of %s signed in: %t, want %t", step.name, signedIn, step.signsIn)
		}
	}
	checkEvents(t, e.w, e.p, events...)
}

// A change of the address or the port probes the server again, and pins
// the key that the probe saw, in place of the pinned and the pending keys.
func TestUpdateMove(t *testing.T) {
	e := newEnv(t)
	h1, h2, h3 := e.host(), e.host(), e.host()
	srv := e.create("web", h1)
	// A pending key, which a move drops.
	p384 := sshtest.NewHostKey(t, ssh.KeyAlgoECDSA384)
	h1.SetHostKeys(p384)
	if _, err := e.s.Ping(e.ctx, e.p, srv.ID); err != nil {
		t.Fatal(err)
	}
	events := []event{
		pending(srv.ID, e.owner.ID, srv.HostKey.Fingerprint, fp(p384.PublicKey())),
		pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""),
		created(srv),
	}

	want := srv
	for _, step := range []struct {
		name string
		upd  servers.Update
		// address and port are where the server is then, and key the key
		// that it pins.
		address string
		port    int
		key     ssh.PublicKey
		fields  []string
		trust   string
	}{
		{"to another port", servers.Update{Port: ptr(h2.Port())}, h2.Address(), h2.Port(), h2.HostKey(),
			[]string{"port"}, "first_use"},
		{"to another port, with the fingerprint of its key",
			servers.Update{Port: ptr(h3.Port()), ExpectedHostKeyFingerprint: fp(h3.HostKey())},
			h3.Address(), h3.Port(), h3.HostKey(), []string{"port"}, "expected_fingerprint"},
		{"to another address of the host", servers.Update{Address: ptr("LocalHost")}, "localhost", h3.Port(),
			h3.HostKey(), []string{"address"}, "first_use"},
		{"back to the first host", servers.Update{Address: ptr(h1.Address()), Port: ptr(h1.Port())},
			h1.Address(), h1.Port(), p384.PublicKey(), []string{"address", "port"}, "first_use"},
	} {
		at := e.clock.tick()
		old := want.HostKey.Fingerprint
		got, err := e.s.Update(e.ctx, e.p, srv.ID, step.upd)
		want.Address, want.Port = step.address, step.port
		want.HostKey, want.PendingHostKey = hostKey(step.key), nil
		want.UpdatedAt, want.UpdatedBy = at, e.owner.ID
		checkServer(t, "a move "+step.name, got, err, want)
		checkServer(t, "Get after a move "+step.name, e.get(srv.ID), nil, want)
		events = append([]event{
			pinned(srv.ID, e.owner.ID, want.HostKey, step.trust, old),
			updated(srv.ID, e.owner.ID, step.fields...),
		}, events...)
	}

	// A server whose key hasn't the expected fingerprint is refused, and
	// its key isn't pending: it's not the server that the master knows.
	_, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{
		Port: ptr(h2.Port()), ExpectedHostKeyFingerprint: fp(h3.HostKey()),
	})
	checkError(t, "a move to a host without the expected fingerprint", err, apperr.Validation,
		servers.CodeHostKeyMismatch, "body.expected_host_key_fingerprint: the server presented the ssh-ed25519 key "+
			fp(h2.HostKey()))
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Port: ptr(sshtest.ClosedPort(t))})
	checkError(t, "a move to where nothing listens", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: unreachable", "error.message: the server refused the connection: nothing listens on the port")
	db := e.create("db", h2)
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Port: ptr(h2.Port())})
	checkError(t, "a move to the host of db", err, apperr.Conflict, "host_already_registered")
	// A fingerprint goes with a move alone.
	for _, upd := range []servers.Update{
		{Name: ptr("web-2"), ExpectedHostKeyFingerprint: fp(p384.PublicKey())},
		{Address: ptr(h1.Address()), Port: ptr(h1.Port()), ExpectedHostKeyFingerprint: fp(p384.PublicKey())},
	} {
		_, err := e.s.Update(e.ctx, e.p, srv.ID, upd)
		checkError(t, "Update("+show(upd)+")", err, apperr.Validation, "validation_failed",
			"body.expected_host_key_fingerprint: is given without a change of the address or the port")
	}
	checkServer(t, "Get after the refused moves", e.get(srv.ID), nil, want)
	checkEvents(t, e.w, e.p, append([]event{pinned(db.ID, e.owner.ID, db.HostKey, "first_use", ""), created(db)},
		events...)...)
}

func TestUpdateRefuses(t *testing.T) {
	e := newEnv(t)
	operator, viewer, outsider := e.w.User(t), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	h := e.host()
	srv := e.create("web", h)
	elsewhere, _ := e.newKey(e.w.Project(t, e.owner), "deploy")
	unauthorized, _ := e.newKey(e.p, "unauthorized")

	_, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{
		Name: ptr("Web"), Description: ptr("\a"), Address: ptr("web:22"), Port: ptr(0), SSHUser: ptr("Root"),
		ClusterRole: ptr("boss"), ExpectedHostKeyFingerprint: "SHA256:",
	})
	checkError(t, "invalid fields", err, apperr.Validation, "validation_failed", "body.name", "body.description",
		"body.address", "body.port: isn't between 1 and 65535", "body.ssh_user", "body.cluster_role",
		"body.expected_host_key_fingerprint")
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{ClusterRole: ptr("")})
	checkError(t, "an empty cluster role", err, apperr.Validation, "validation_failed",
		"body.cluster_role: isn't manager, worker or database")
	for _, keyID := range []string{elsewhere.ID, ids.New(), ""} {
		_, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHKeyID: ptr(keyID)})
		checkError(t, "the SSH key "+keyID, err, apperr.NotFound, "ssh_key_not_found",
			"body.ssh_key_id: isn't an SSH key of the project")
	}
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHKeyID: ptr(unauthorized.ID)})
	checkError(t, "a key that can't sign in", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: auth_failed", "error.message: the server refused the SSH key for the user root")
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHUser: ptr("nobody")})
	checkError(t, "a user that the key can't sign in as", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: auth_failed", "error.message: the server refused the SSH key for the user nobody")

	// A change of the user, while the server presents another key, is
	// refused, and the key waits to be accepted.
	reinstalled := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h.SetHostKeys(reinstalled)
	h.Authorize("deploy", e.pub)
	seen := e.clock.tick()
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Name: ptr("web-1"), SSHUser: ptr("deploy")})
	checkError(t, "a change of the user while the host key changed", err, apperr.Validation, servers.CodeProbeFailed,
		"error.code: host_key_changed", "error.message: the server presented the host key "+fp(reinstalled.PublicKey())+
			", not the pinned "+srv.HostKey.Fingerprint+": accept the new key if the change is expected")
	want := srv
	want.PendingHostKey = &servers.PendingHostKey{HostKey: hostKey(reinstalled.PublicKey()), SeenAt: seen}

	for _, tt := range []struct {
		name          string
		ctx           context.Context
		projectID, id string
		kind          apperr.Kind
		code          string
	}{
		{"an operator", testworld.As(t.Context(), operator), e.p, srv.ID, apperr.Forbidden, rbac.CodePermissionDenied},
		{"a viewer", testworld.As(t.Context(), viewer), e.p, srv.ID, apperr.Forbidden, rbac.CodePermissionDenied},
		{"an outsider", testworld.As(t.Context(), outsider), e.p, srv.ID, apperr.NotFound, "project_not_found"},
		{"anonymous", testworld.Anonymous(t.Context()), e.p, srv.ID, apperr.Unauthenticated, "unauthenticated"},
		{"a server that doesn't exist", e.ctx, e.p, ids.New(), apperr.NotFound, "server_not_found"},
	} {
		_, err := e.s.Update(tt.ctx, tt.projectID, tt.id, servers.Update{Name: ptr("web-2")})
		checkCode(t, tt.name, err, tt.kind, tt.code)
	}
	checkServer(t, "Get after the refused updates", e.get(srv.ID), nil, want)
	checkEvents(t, e.w, e.p,
		pending(srv.ID, e.owner.ID, srv.HostKey.Fingerprint, fp(reinstalled.PublicKey())),
		pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""),
		created(srv),
	)
}

// An update saves nothing when the server's connection or its pinned key
// changes while it probes the server, even to what the update sets, and a
// server isn't saved with an SSH key that's deleted meanwhile.
func TestUpdateRaces(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	original := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h.SetHostKeys(original)
	h.Authorize("deploy", e.pub)
	srv := e.create("web", h)
	backup, backupPub := e.newKey(e.p, "backup")
	h.Authorize("root", backupPub)

	// Another update changes the user.
	h.OnConnect(once(func() {
		if _, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHUser: ptr("deploy")}); err != nil {
			t.Errorf("changing the user during the probe: %v", err)
		}
	}))
	_, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Name: ptr("web-1"), SSHKeyID: ptr(backup.ID)})
	checkError(t, "a change of the key while the user changes", err, apperr.Conflict, "server_changed")
	if got := e.get(srv.ID); got.Name != "web" || got.SSHUser != "deploy" || got.SSHKeyID != e.key.ID {
		t.Errorf("after the race, the server is %s; want web, as deploy, with the key deploy", show(got))
	}

	// Another request accepts a pending key.
	next := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	h.SetHostKeys(next)
	if _, err := e.s.Ping(e.ctx, e.p, srv.ID); err != nil {
		t.Fatal(err)
	}
	h.SetHostKeys(original)
	h.OnConnect(once(func() {
		if _, err := e.s.AcceptHostKey(e.ctx, e.p, srv.ID, fp(next.PublicKey())); err != nil {
			t.Errorf("accepting the pending key during the probe: %v", err)
		}
	}))
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHUser: ptr("root")})
	checkError(t, "a change of the user while the pinned key changes", err, apperr.Conflict, "server_changed")
	if got := e.get(srv.ID); got.SSHUser != "deploy" || got.HostKey != hostKey(next.PublicKey()) {
		t.Errorf("after the race, the server is %s; want it as deploy, with the new key pinned", show(got))
	}

	// The new key is deleted.
	h.SetHostKeys(next)
	spare, sparePub := e.newKey(e.p, "spare")
	h.Authorize("deploy", sparePub)
	h.OnConnect(once(func() {
		if err := e.keys.Delete(e.ctx, e.p, spare.ID); err != nil {
			t.Errorf("deleting the key during the probe: %v", err)
		}
	}))
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHKeyID: ptr(spare.ID)})
	checkError(t, "a change to a key deleted during the probe", err, apperr.NotFound, "ssh_key_not_found",
		"body.ssh_key_id: isn't an SSH key of the project")
	if got := e.get(srv.ID); got.SSHKeyID != e.key.ID {
		t.Errorf("after the race, the server's key is %s, want deploy's", got.SSHKeyID)
	}

	// Another update makes the same change: the probe was about the server
	// as it was before.
	h.OnConnect(once(func() {
		if _, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{SSHUser: ptr("root")}); err != nil {
			t.Errorf("changing the user during the probe: %v", err)
		}
	}))
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Name: ptr("web-1"), SSHUser: ptr("root")})
	checkError(t, "a change of the user while another request makes it", err, apperr.Conflict, "server_changed")
	if got := e.get(srv.ID); got.Name != "web" || got.SSHUser != "root" {
		t.Errorf("after the race, the server is %s; want web, as root", show(got))
	}

	// The same goes for a new server.
	other, otherPub := e.newKey(e.p, "other")
	h2 := sshtest.Start(t)
	h2.Authorize("root", otherPub)
	h2.OnConnect(once(func() {
		if err := e.keys.Delete(e.ctx, e.p, other.ID); err != nil {
			t.Errorf("deleting the key during the probe: %v", err)
		}
	}))
	_, err = e.s.Create(e.ctx, e.p, servers.NewServer{Name: "db", Connection: servers.Connection{
		Address: h2.Address(), Port: h2.Port(), SSHUser: "root", SSHKeyID: other.ID,
	}})
	checkError(t, "creating a server with a key deleted during the probe", err, apperr.NotFound, "ssh_key_not_found",
		"body.ssh_key_id: isn't an SSH key of the project")
	if list, err := e.s.List(e.ctx, e.p, "", "", 10); err != nil || len(list) != 1 {
		t.Errorf("List = %s, %v; want web alone", show(list), err)
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	viewer := e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	h1, h2 := e.host(), e.host()
	web, db := e.create("web", h1), e.create("db", h2)

	err := e.s.Delete(testworld.As(t.Context(), viewer), e.p, web.ID)
	checkCode(t, "a viewer deleting a server", err, apperr.Forbidden, rbac.CodePermissionDenied)
	if err := e.s.Delete(e.ctx, e.p, web.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Get(e.ctx, e.p, web.ID)
	checkError(t, "getting the deleted server", err, apperr.NotFound, "server_not_found")
	err = e.s.Delete(e.ctx, e.p, web.ID)
	checkError(t, "deleting the deleted server", err, apperr.NotFound, "server_not_found")
	if list, err := e.s.List(e.ctx, e.p, "", "", 10); err != nil || !reflect.DeepEqual(list, []servers.Server{db}) {
		t.Errorf("List = %s, %v; want db alone", show(list), err)
	}
	checkEvents(t, e.w, e.p,
		deleted(web, e.owner.ID),
		pinned(db.ID, e.owner.ID, db.HostKey, "first_use", ""), created(db),
		pinned(web.ID, e.owner.ID, web.HostKey, "first_use", ""), created(web),
	)

	// Deleting the project deletes its servers, with the SSH keys that they
	// use, and frees their hosts.
	ps := projects.New(e.w.DB, e.w.RBAC, e.w.Keyring, e.w.Audit)
	project, err := ps.Get(e.ctx, e.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Delete(e.ctx, e.p, project.Name); err != nil {
		t.Fatal(err)
	}
	checkNoServers(t, e, e.p)
	if rows, err := e.w.DB.Read().ListSSHKeyPrivateKeys(t.Context(), e.p); err != nil || len(rows) != 0 {
		t.Errorf("the deleted project has %d SSH keys, %v", len(rows), err)
	}
	other := e.w.Project(t, e.owner)
	key, pub := e.newKey(other, "deploy")
	h2.Authorize("root", pub)
	if _, err := e.s.Create(e.ctx, other, servers.NewServer{Name: "db", Connection: servers.Connection{
		Address: h2.Address(), Port: h2.Port(), SSHUser: "root", SSHKeyID: key.ID,
	}}); err != nil {
		t.Errorf("creating db in another project after its project was deleted: %v", err)
	}
}

// The database itself keeps a server's SSH key in the server's project,
// and keeps a key that a server uses, whatever the services check first.
func TestSSHKeyReference(t *testing.T) {
	e := newEnv(t)
	srv := e.create("web", e.host())
	elsewhere, _ := e.newKey(e.w.Project(t, e.owner), "deploy")
	refused := func(what string, write func(ctx context.Context, q *queries.Queries) error) {
		t.Helper()
		err := e.w.DB.WriteTx(e.ctx, write)
		if serr, ok := errors.AsType[*sqlite.Error](err); !ok || serr.Code() != sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
			t.Errorf("%s: %v, want the violation of a foreign key", what, err)
		}
	}
	refused("deleting the key of web", func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteSSHKey(ctx, queries.DeleteSSHKeyParams{ProjectID: e.p, ID: e.key.ID})
		return err
	})
	refused("giving web the key of another project", func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetServer(ctx, queries.GetServerParams{ProjectID: e.p, ID: srv.ID})
		if err != nil {
			return err
		}
		_, err = q.UpdateServer(ctx, queries.UpdateServerParams{
			Name: row.Name, Description: row.Description, Address: row.Address, Port: row.Port,
			SSHUser: row.SSHUser, SSHKeyID: elsewhere.ID, ClusterRole: row.ClusterRole,
			HostKeyType: row.HostKeyType, HostKey: row.HostKey, HostKeyFingerprint: row.HostKeyFingerprint,
			UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy, ProjectID: row.ProjectID, ID: row.ID,
		})
		return err
	})
	if got := e.get(srv.ID); got.SSHKeyID != e.key.ID {
		t.Errorf("web's key is %s, want deploy's", got.SSHKeyID)
	}
	if _, err := e.keys.Get(e.ctx, e.p, e.key.ID); err != nil {
		t.Errorf("getting deploy: %v", err)
	}
}

func TestList(t *testing.T) {
	e := newEnv(t)
	viewer, outsider := e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	var all, managers, workers, databases []servers.Server
	for i := range 6 {
		role := servers.ClusterRoleWorker
		switch {
		case i == 5:
			role = servers.ClusterRoleDatabase
		case i%2 == 0:
			role = servers.ClusterRoleManager
		}
		srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{
			Name: fmt.Sprintf("node-%d", i), Connection: e.conn(e.host()), ClusterRole: role,
		})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, srv)
	}
	slices.SortFunc(all, func(x, y servers.Server) int { return strings.Compare(x.ID, y.ID) })
	for _, srv := range all {
		switch srv.ClusterRole {
		case servers.ClusterRoleManager:
			managers = append(managers, srv)
		case servers.ClusterRoleWorker:
			workers = append(workers, srv)
		default:
			databases = append(databases, srv)
		}
	}
	other := e.w.Project(t, e.owner)
	key, pub := e.newKey(other, "deploy")
	h := sshtest.Start(t)
	h.Authorize("root", pub)
	if _, err := e.s.Create(e.ctx, other, servers.NewServer{Name: "node-0", Connection: servers.Connection{
		Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: key.ID,
	}}); err != nil {
		t.Fatal(err)
	}

	// A viewer reads the servers, a page at a time.
	asViewer := testworld.As(t.Context(), viewer)
	pages := func(role string) []servers.Server {
		var got []servers.Server
		for after := ""; ; {
			page, err := e.s.List(asViewer, e.p, role, after, 2)
			if err != nil {
				t.Fatalf("List(%q, %q): %v", role, after, err)
			}
			got = append(got, page...)
			if len(page) < 2 {
				return got
			}
			after = page[len(page)-1].ID
		}
	}
	for _, tt := range []struct {
		role string
		want []servers.Server
	}{
		{"", all},
		{servers.ClusterRoleManager, managers},
		{servers.ClusterRoleWorker, workers},
		{servers.ClusterRoleDatabase, databases},
	} {
		if got := pages(tt.role); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("the pages of the servers of the role %q hold %s, want %s", tt.role, show(got), show(tt.want))
		}
	}
	_, err := e.s.List(asViewer, e.p, "Manager", "", 10)
	checkError(t, "listing the servers of another role", err, apperr.Validation, "validation_failed",
		"query.cluster_role: isn't manager, worker or database")
	_, err = e.s.List(testworld.As(t.Context(), outsider), e.p, "", "", 10)
	checkCode(t, "an outsider", err, apperr.NotFound, "project_not_found")
	_, err = e.s.List(asViewer, other, "", "", 10)
	checkCode(t, "the viewer listing another project's servers", err, apperr.NotFound, "project_not_found")
}

// A project's servers are its own: under another project, they don't
// exist.
func TestVisibility(t *testing.T) {
	e := newEnv(t)
	bob := e.w.User(t)
	b := e.w.Project(t, bob)
	asBob := testworld.As(t.Context(), bob)
	k, err := e.keys.Create(asBob, b, sshkeys.NewKey{Name: "deploy", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	hb := sshtest.Start(t)
	hb.Authorize("root", pub)
	theirs, err := e.s.Create(asBob, b, servers.NewServer{Name: "web", Connection: servers.Connection{
		Address: hb.Address(), Port: hb.Port(), SSHUser: "root", SSHKeyID: k.ID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	ours := e.create("web", e.host())

	for _, id := range []string{theirs.ID, ids.New(), "not-an-id"} {
		_, err := e.s.Get(e.ctx, e.p, id)
		checkError(t, "Get("+id+")", err, apperr.NotFound, "server_not_found")
		_, err = e.s.Update(e.ctx, e.p, id, servers.Update{Name: ptr("stolen")})
		checkError(t, "Update("+id+")", err, apperr.NotFound, "server_not_found")
		err = e.s.Delete(e.ctx, e.p, id)
		checkError(t, "Delete("+id+")", err, apperr.NotFound, "server_not_found")
		_, err = e.s.Ping(e.ctx, e.p, id)
		checkError(t, "Ping("+id+")", err, apperr.NotFound, "server_not_found")
		_, err = e.s.AcceptHostKey(e.ctx, e.p, id, fp(pub))
		checkError(t, "AcceptHostKey("+id+")", err, apperr.NotFound, "server_not_found")
		_, err = e.s.Targets(t.Context(), e.p, []string{ours.ID, id})
		checkError(t, "Targets("+id+")", err, apperr.NotFound, "server_not_found")
	}
	_, err = e.s.Get(e.ctx, b, theirs.ID)
	checkCode(t, "getting a server of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = e.s.Ping(e.ctx, b, theirs.ID)
	checkCode(t, "pinging a server of Bob's project", err, apperr.NotFound, "project_not_found")
	if got, err := e.s.Get(asBob, b, theirs.ID); err != nil || !reflect.DeepEqual(got, theirs) {
		t.Errorf("Bob's server is %s, %v; want %s", show(got), err, show(theirs))
	}
	// Only Bob's creation connected to Bob's host.
	if u := hb.Users(); len(u) != 1 {
		t.Errorf("Bob's host saw %d sign-ins, want 1", len(u))
	}
}

// Targets gives a run what its connections need. It checks no permission.
func TestTargets(t *testing.T) {
	e := newEnv(t)
	web := e.create("web", e.host())
	manager, err := e.s.Create(e.ctx, e.p, servers.NewServer{
		Name: "manager", Connection: e.conn(e.host()), ClusterRole: servers.ClusterRoleManager,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.create("db", e.host())
	target := func(s servers.Server) servers.Target {
		return servers.Target{ID: s.ID, Name: s.Name, ClusterRole: s.ClusterRole, Connection: s.Connection, HostKey: s.HostKey}
	}

	// In the order of their names, each once; the context has no principal.
	got, err := e.s.Targets(t.Context(), e.p, []string{web.ID, manager.ID, web.ID})
	if want := []servers.Target{target(manager), target(web)}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Targets = %s, %v; want %s", show(got), err, show(want))
	}
	if got, err := e.s.Targets(t.Context(), e.p, nil); err != nil || len(got) != 0 {
		t.Errorf("Targets(nil) = %s, %v; want none", show(got), err)
	}
}

// ProjectTargets gives a run every server of its project, with the pending
// host keys. It checks no permission.
func TestProjectTargets(t *testing.T) {
	e := newEnv(t)
	if got, err := e.s.ProjectTargets(t.Context(), e.p); err != nil || len(got) != 0 {
		t.Errorf("ProjectTargets of a project without servers = %s, %v; want none", show(got), err)
	}
	h := e.host()
	web, db := e.create("web", h), e.create("db", e.host())
	// Another project's server isn't one of them.
	other := e.w.Project(t, e.owner)
	k, pub := e.newKey(other, "theirs")
	ho := sshtest.Start(t)
	ho.Authorize("root", pub)
	if _, err := e.s.Create(e.ctx, other, servers.NewServer{Name: "web", Connection: servers.Connection{
		Address: ho.Address(), Port: ho.Port(), SSHUser: "root", SSHKeyID: k.ID,
	}}); err != nil {
		t.Fatal(err)
	}
	// web's host presents another key, which waits to be accepted.
	h.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	if _, err := e.s.Ping(e.ctx, e.p, web.ID); err != nil {
		t.Fatal(err)
	}
	web = e.get(web.ID)
	if web.PendingHostKey == nil {
		t.Fatal("the ping recorded no pending host key")
	}

	target := func(s servers.Server) servers.Target {
		return servers.Target{
			ID: s.ID, Name: s.Name, ClusterRole: s.ClusterRole, Connection: s.Connection, HostKey: s.HostKey,
			PendingHostKey: s.PendingHostKey,
		}
	}
	got, err := e.s.ProjectTargets(t.Context(), e.p)
	if want := []servers.Target{target(db), target(web)}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ProjectTargets = %s, %v; want %s", show(got), err, show(want))
	}
}

// A database project's servers are database servers alone (P44): that's the
// role of one that's given none, and any other is refused, on create, before
// the probe, and on update. A bare-metal project takes every role, as a
// Swarm's does.
func TestRolesByProjectType(t *testing.T) {
	e := newEnv(t)
	refused := func(what string, err error) {
		t.Helper()
		ae, ok := errors.AsType[*apperr.Error](err)
		if !ok || ae.Code != "validation_failed" || len(ae.Details) != 1 || ae.Details[0].Location != "body.cluster_role" {
			t.Errorf("%s = %v, want validation_failed about body.cluster_role", what, err)
		}
	}
	e.p = e.w.ProjectOf(t, e.owner, "database")
	e.key, e.pub = e.newKey(e.p, "deploy")
	c := e.conn(e.host())
	for _, role := range []string{servers.ClusterRoleWorker, servers.ClusterRoleManager} {
		_, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "pg", Connection: c, ClusterRole: role})
		refused("Create of a "+role, err)
	}
	srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "pg", Connection: c})
	if err != nil || srv.ClusterRole != servers.ClusterRoleDatabase {
		t.Fatalf("Create without a role = %s, %v, want database", srv.ClusterRole, err)
	}
	_, err = e.s.Update(e.ctx, e.p, srv.ID, servers.Update{ClusterRole: ptr("worker")})
	refused("Update to a worker", err)
	if _, err := e.s.Update(e.ctx, e.p, srv.ID, servers.Update{Description: ptr("Main."), ClusterRole: ptr("database")}); err != nil {
		t.Errorf("Update to database = %v", err)
	}

	e.p = e.w.ProjectOf(t, e.owner, "bare-metal")
	e.key, e.pub = e.newKey(e.p, "deploy")
	if srv, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "big", Connection: e.conn(e.host())}); err != nil ||
		srv.ClusterRole != servers.ClusterRoleWorker {
		t.Errorf("Create in a bare-metal project = %s, %v, want worker", srv.ClusterRole, err)
	}
	if _, err := e.s.Create(e.ctx, e.p, servers.NewServer{Name: "pg-2", Connection: e.conn(e.host()), ClusterRole: "database"}); err != nil {
		t.Errorf("Create of a database server in a bare-metal project = %v", err)
	}
}
