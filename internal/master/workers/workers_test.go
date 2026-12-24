package workers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/servers/sshtest"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/master/workers"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// clock is the tests' clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// env is two projects, A and B, each with an SSH key, whose owner makes
// the requests, and the workers' service.
type env struct {
	t       *testing.T
	w       *testworld.World
	s       *workers.Service
	servers *servers.Service
	keys    *sshkeys.Service
	clock   *clock
	owner   users.User
	ctx     context.Context
	a, b    string
	// key and pub are each project's SSH key, by project.
	key map[string]sshkeys.Key
	pub map[string]ssh.PublicKey
	// revoked are the revocation hooks' calls, as project/worker.
	mu      sync.Mutex
	revoked []string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	srv := servers.New(w.DB, w.RBAC, keys, w.Audit)
	s := workers.New(w.DB, w.RBAC, srv, w.Audit, slog.New(slog.DiscardHandler))
	c := &clock{now: time.Now().UTC().Truncate(time.Millisecond)}
	workers.SetNow(s, c.Now)
	owner := w.User(t)
	e := &env{
		t: t, w: w, s: s, servers: srv, keys: keys, clock: c, owner: owner,
		ctx: testworld.As(t.Context(), owner), a: w.Project(t, owner), b: w.Project(t, owner),
		key: map[string]sshkeys.Key{}, pub: map[string]ssh.PublicKey{},
	}
	s.AddRevocationHook(func(projectID, workerID string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.revoked = append(e.revoked, projectID+"/"+workerID)
	})
	for _, p := range []string{e.a, e.b} {
		k, err := keys.Create(e.ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true})
		if err != nil {
			t.Fatal(err)
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
		if err != nil {
			t.Fatal(err)
		}
		e.key[p], e.pub[p] = k, pub
	}
	return e
}

// newServer creates a server in the project, on a host of its own.
func (e *env) newServer(projectID, name string) servers.Server {
	e.t.Helper()
	h := sshtest.Start(e.t)
	h.Authorize("root", e.pub[projectID])
	s, err := e.servers.Create(e.ctx, projectID, servers.NewServer{
		Name:       name,
		Connection: servers.Connection{Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: e.key[projectID].ID},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// newToken creates a join token in the project, and returns it, and the
// context of a request made with it, as its authenticator makes it.
func (e *env) newToken(projectID string, nt workers.NewJoinToken) (workers.JoinToken, string, context.Context) {
	e.t.Helper()
	jt, tok, err := e.s.CreateJoinToken(e.ctx, projectID, nt)
	if err != nil {
		e.t.Fatal(err)
	}
	return jt, string(tok.Reveal()), e.withToken(string(tok.Reveal()))
}

// withToken returns the context of a request made with the join token,
// which must authenticate.
func (e *env) withToken(tok string) context.Context {
	e.t.Helper()
	p, err := e.s.AuthenticateJoinToken(e.t.Context(), secret.FromString(tok))
	if err != nil {
		e.t.Fatalf("the join token doesn't authenticate: %v", err)
	}
	return testworld.AsPrincipal(e.t.Context(), p)
}

// registration returns the registration of a worker for the server, with
// its pinned host key among others.
func registration(s servers.Server) workers.Registration {
	return workers.Registration{
		ServerID: s.ID, Hostname: s.Name, OS: "linux", Arch: "amd64", WorkerVersion: "1.0.0",
		HostKeys: []string{
			"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq4fXdbP7GHhfL7Zi4YcBUhxpUc3NVZ/1hVAqk1DAyq root@other",
			s.HostKey.PublicKey + " root@" + s.Name,
		},
	}
}

// checkCode fails the test unless err is an application error of the kind
// with the code.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s = %v, want a %v error %s", what, err, kind, code)
	}
}

// events returns the project's audit events, oldest first, each as a line:
// action, outcome, actor, target and details.
func (e *env) events(projectID, prefix string) []string {
	e.t.Helper()
	entries, err := e.w.Audit.List(e.t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: prefix}, "", 100)
	if err != nil {
		e.t.Fatal(err)
	}
	var lines []string
	for _, en := range slices.Backward(entries) {
		var v any
		_ = json.Unmarshal(en.Details, &v)
		d, _ := json.Marshal(v)
		lines = append(lines, fmt.Sprintf("%s %s by %s:%s on %s:%s %s", en.Action, en.Outcome, en.Actor.Type, en.Actor.ID,
			en.TargetType, en.TargetID, d))
	}
	return lines
}

// A worker registers for a server of its join token's project, with the
// server's pinned host key, gets a credential, which authenticates it as a
// worker, and answers whoami.
func TestRegister(t *testing.T) {
	e := newEnv(t)
	srv := e.newServer(e.a, "web")
	jt, tok, ctx := e.newToken(e.a, workers.NewJoinToken{Description: "web's"})
	reg := registration(srv)
	reg.EngineID = "ENGINE:A"
	w, cred, err := e.s.Register(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	if w.ServerID != srv.ID || w.ServerName != "web" || w.Status != workers.Active || w.JoinTokenID != jt.ID ||
		w.EngineID != "ENGINE:A" || w.ProjectID != e.a {
		t.Errorf("the worker is %+v", w)
	}
	p, err := e.s.AuthenticateWorker(t.Context(), cred)
	if err != nil || p != (request.Principal{Kind: request.Worker, ID: w.ID, ProjectID: e.a, ServerID: srv.ID}) {
		t.Errorf("the credential authenticates %+v, %v", p, err)
	}
	id, err := e.s.Whoami(testworld.AsPrincipal(t.Context(), p))
	if err != nil || id != (workers.Identity{WorkerID: w.ID, ProjectID: e.a, ServerID: srv.ID, ServerName: "web"}) {
		t.Errorf("whoami = %+v, %v", id, err)
	}
	got, err := e.s.Get(e.ctx, e.a, w.ID)
	if err != nil || got != w {
		t.Errorf("Get = %+v, %v; want %+v", got, err, w)
	}
	tokens, err := e.s.ListJoinTokens(e.ctx, e.a, false, "", 10)
	if err != nil || len(tokens) != 1 || tokens[0].Uses != 1 || tokens[0].LastUsedAt.IsZero() || tokens[0].Status != workers.TokenActive {
		t.Errorf("the token is %+v, %v; want one use", tokens, err)
	}

	// The database holds hashes; the audit log, IDs.
	row, err := e.w.DB.Read().GetJoinToken(t.Context(), queries.GetJoinTokenParams{ProjectID: e.a, ID: jt.ID})
	if err != nil || row.TokenHash == tok || strings.Contains(row.TokenHash, "mlj_") {
		t.Errorf("the stored token is %q, %v", row.TokenHash, err)
	}
	wrow, err := e.w.DB.Read().GetWorker(t.Context(), queries.GetWorkerParams{ProjectID: e.a, ID: w.ID})
	if err != nil || wrow.CredentialHash == string(cred.Reveal()) || strings.Contains(wrow.CredentialHash, "mlw_") {
		t.Errorf("the stored credential is %q, %v", wrow.CredentialHash, err)
	}
	lines := e.events(e.a, "")
	for _, l := range lines {
		if strings.Contains(l, "mlj_") || strings.Contains(l, "mlw_") {
			t.Errorf("an audit event holds a token: %s", l)
		}
	}
	want := fmt.Sprintf(`worker.registered success by worker:%s on worker:%s {"join_token_id":%q,"replaced_worker_id":null,"server_id":%q}`,
		w.ID, w.ID, jt.ID, srv.ID)
	if !slices.Contains(lines, want) {
		t.Errorf("the audit log is\n%s\nwant a line\n%s", strings.Join(lines, "\n"), want)
	}
}

// A registration is refused, and audited, for a server of another project,
// with the wrong host keys, and for an engine of another project.
func TestRegisterRefuses(t *testing.T) {
	e := newEnv(t)
	srvA, srvB := e.newServer(e.a, "web"), e.newServer(e.b, "db")
	jtA, _, ctxA := e.newToken(e.a, workers.NewJoinToken{})
	_, _, ctxB := e.newToken(e.b, workers.NewJoinToken{})

	_, _, err := e.s.Register(ctxA, registration(srvB))
	checkCode(t, "a server of B with A's token", err, apperr.Validation, workers.CodeUnknownServer)
	wrong := registration(srvA)
	wrong.HostKeys = wrong.HostKeys[:1]
	_, _, err = e.s.Register(ctxA, wrong)
	checkCode(t, "another host's keys", err, apperr.Validation, workers.CodeHostKeyMismatch)

	regA := registration(srvA)
	regA.EngineID = "SHARED-ENGINE"
	if _, _, err := e.s.Register(ctxA, regA); err != nil {
		t.Fatal(err)
	}
	regB := registration(srvB)
	regB.EngineID = "SHARED-ENGINE"
	_, _, err = e.s.Register(ctxB, regB)
	checkCode(t, "an engine of A, in B", err, apperr.Conflict, workers.CodeHostInOtherProject)

	bad := registration(srvA)
	bad.Hostname, bad.OS, bad.HostKeys = "", "Linux 6", []string{"not a key"}
	_, _, err = e.s.Register(ctxA, bad)
	checkCode(t, "invalid fields", err, apperr.Validation, "validation_failed")

	lines := e.events(e.a, "worker.rejected")
	want := []string{
		fmt.Sprintf(`worker.rejected failed by anonymous: on join_token:%s {"reason":"unknown_server","server_id":%q}`, jtA.ID, srvB.ID),
		fmt.Sprintf(`worker.rejected failed by anonymous: on join_token:%s {"reason":"host_key_mismatch","server_id":%q}`, jtA.ID, srvA.ID),
	}
	if !slices.Equal(lines, want) {
		t.Errorf("A's rejections are\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if lines := e.events(e.b, "worker.rejected"); len(lines) != 1 || !strings.Contains(lines[0], `"reason":"host_in_other_project"`) {
		t.Errorf("B's rejections are %q", lines)
	}
	tokens, _ := e.s.ListJoinTokens(e.ctx, e.a, false, "", 10)
	if tokens[0].Uses != 1 {
		t.Errorf("A's token has %d uses, want 1: refusals don't count", tokens[0].Uses)
	}
}

// A token with max_uses 1 registers one worker, however many try at once,
// and then authenticates no more.
func TestMaxUses(t *testing.T) {
	e := newEnv(t)
	srv1, srv2 := e.newServer(e.a, "one"), e.newServer(e.a, "two")
	_, tok, ctx := e.newToken(e.a, workers.NewJoinToken{MaxUses: 1})
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok, bad int
	)
	for _, s := range []servers.Server{srv1, srv2} {
		wg.Go(func() {
			_, _, err := e.s.Register(ctx, registration(s))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if errors.Is(err, workers.ErrJoinTokenInvalid) {
				bad++
			} else {
				t.Errorf("a registration = %v", err)
			}
		})
	}
	wg.Wait()
	if ok != 1 || bad != 1 {
		t.Errorf("of two registrations, %d succeeded and %d got join_token_invalid; want 1 and 1", ok, bad)
	}
	_, err := e.s.AuthenticateJoinToken(t.Context(), secret.FromString(tok))
	checkCode(t, "the used-up token", err, apperr.Unauthenticated, "join_token_invalid")
	tokens, _ := e.s.ListJoinTokens(e.ctx, e.a, false, "", 10)
	if tokens[0].Status != workers.TokenExhausted {
		t.Errorf("the token is %s, want exhausted", tokens[0].Status)
	}
}

// A join token stops working once expired or revoked: the same 401 as an
// unknown one.
func TestJoinTokenStatus(t *testing.T) {
	e := newEnv(t)
	expiring, tokE, _ := e.newToken(e.a, workers.NewJoinToken{ExpiresIn: time.Hour})
	revoked, tokR, _ := e.newToken(e.a, workers.NewJoinToken{})
	if err := e.s.RevokeJoinToken(e.ctx, e.a, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RevokeJoinToken(e.ctx, e.a, revoked.ID); err != nil {
		t.Errorf("revoking again = %v, want nothing", err)
	}
	e.clock.add(time.Hour)
	for name, tok := range map[string]string{
		"expired": tokE, "revoked": tokR, "unknown": "mlj_" + strings.Repeat("a", 52), "malformed": "mlj_x",
	} {
		_, err := e.s.AuthenticateJoinToken(t.Context(), secret.FromString(tok))
		checkCode(t, name, err, apperr.Unauthenticated, "join_token_invalid")
	}
	list, err := e.s.ListJoinTokens(e.ctx, e.a, false, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != expiring.ID || list[0].Status != workers.TokenExpired {
		t.Errorf("the tokens without the revoked ones are %+v, %v", list, err)
	}
	list, _ = e.s.ListJoinTokens(e.ctx, e.a, true, "", 10)
	if len(list) != 2 || list[1].Status != workers.TokenRevoked || list[1].RevokedAt.IsZero() {
		t.Errorf("every token is %+v", list)
	}
	if lines := e.events(e.a, "join_token."); len(lines) != 3 || !strings.Contains(lines[2], "join_token.revoked") {
		t.Errorf("the join tokens' events are %q, want two creations and one revocation", lines)
	}

	// Creating checks the fields.
	for _, nt := range []workers.NewJoinToken{{ExpiresIn: 59 * time.Second}, {ExpiresIn: 31 * 24 * time.Hour}, {MaxUses: -1}} {
		_, _, err := e.s.CreateJoinToken(e.ctx, e.a, nt)
		checkCode(t, fmt.Sprintf("a token %+v", nt), err, apperr.Validation, "validation_failed")
	}
	// Only join_tokens.manage, which a maintainer holds and an operator
	// doesn't.
	operator := e.w.User(t)
	e.w.Bind(t, e.a, operator, rbac.OperatorRole)
	_, _, err = e.s.CreateJoinToken(testworld.As(t.Context(), operator), e.a, workers.NewJoinToken{})
	checkCode(t, "an operator's token", err, apperr.Forbidden, "permission_denied")
	err = e.s.RevokeJoinToken(e.ctx, e.b, expiring.ID)
	checkCode(t, "revoking A's token through B", err, apperr.NotFound, "join_token_not_found")

	// The cleanup deletes the tokens 30 days after they expired, and
	// keeps the workers that they registered.
	e.clock.add(30*24*time.Hour + time.Minute)
	if n, err := e.s.DeleteExpiredJoinTokens(t.Context(), e.clock.Now().Add(-30*24*time.Hour)); err != nil || n != 1 {
		t.Errorf("the cleanup deleted %d tokens, %v; want the expired one", n, err)
	}
}

// Registering a server again revokes its worker as replaced, whose
// credential then gets worker_revoked.
func TestReplaced(t *testing.T) {
	e := newEnv(t)
	srv := e.newServer(e.a, "web")
	_, _, ctx := e.newToken(e.a, workers.NewJoinToken{})
	old, oldCred, err := e.s.Register(ctx, registration(srv))
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := e.s.Register(ctx, registration(srv))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.s.AuthenticateWorker(t.Context(), oldCred)
	checkCode(t, "the replaced worker's credential", err, apperr.Unauthenticated, "worker_revoked")
	_, err = e.s.AuthenticateWorker(t.Context(), secret.FromString("mlw_"+strings.Repeat("b", 52)))
	checkCode(t, "an unknown credential", err, apperr.Unauthenticated, "unauthorized")
	got, _ := e.s.Get(e.ctx, e.a, old.ID)
	if got.Status != workers.Revoked || got.RevokedReason != workers.ReasonReplaced || got.RevokedAt.IsZero() {
		t.Errorf("the old worker is %+v, want revoked as replaced", got)
	}
	if !slices.Equal(e.revoked, []string{e.a + "/" + old.ID}) {
		t.Errorf("the revocation hooks ran for %v", e.revoked)
	}
	lines := e.events(e.a, "worker.")
	if !strings.Contains(lines[len(lines)-1], `"replaced_worker_id":"`+old.ID+`"`) ||
		!strings.Contains(lines[len(lines)-2], "worker.revoked success by worker:"+w.ID) {
		t.Errorf("the workers' events are\n%s", strings.Join(lines, "\n"))
	}
	active, _ := e.s.List(e.ctx, e.a, workers.Filter{Status: workers.Active}, "", 10)
	all, _ := e.s.List(e.ctx, e.a, workers.Filter{ServerID: srv.ID}, "", 10)
	if len(active) != 1 || active[0].ID != w.ID || len(all) != 2 {
		t.Errorf("the active workers are %+v, of %d", active, len(all))
	}
}

// Deleting a server revokes its worker in the same transaction, and the
// revocation hooks run once it commits; the worker stays listed, without
// its server. Revoking by hand does the same, once.
func TestRevocations(t *testing.T) {
	e := newEnv(t)
	web, db := e.newServer(e.a, "web"), e.newServer(e.a, "db")
	_, _, ctx := e.newToken(e.a, workers.NewJoinToken{})
	ww, _, err := e.s.Register(ctx, registration(web))
	if err != nil {
		t.Fatal(err)
	}
	wd, credD, err := e.s.Register(ctx, registration(db))
	if err != nil {
		t.Fatal(err)
	}

	// A hook that refuses the deletion rolls the revocation back too.
	e.servers.AddDeleteHook(func(_ context.Context, _ *queries.Queries, _, serverID string) error {
		if serverID == db.ID {
			return errors.New("not today")
		}
		return nil
	})
	if err := e.servers.Delete(e.ctx, e.a, db.ID); err == nil {
		t.Fatal("the refused deletion succeeded")
	}
	if got, _ := e.s.Get(e.ctx, e.a, wd.ID); got.Status != workers.Active || len(e.revoked) != 0 {
		t.Errorf("after a deletion that rolled back, the worker is %s, and the hooks ran %v", got.Status, e.revoked)
	}

	if err := e.servers.Delete(e.ctx, e.a, web.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(e.ctx, e.a, ww.ID)
	if err != nil || got.Status != workers.Revoked || got.RevokedReason != workers.ReasonServerDeleted ||
		got.ServerID != "" || got.ServerName != "" || got.RevokedBy != e.owner.ID {
		t.Errorf("the deleted server's worker is %+v, %v", got, err)
	}
	if !slices.Equal(e.revoked, []string{e.a + "/" + ww.ID}) {
		t.Errorf("the revocation hooks ran for %v", e.revoked)
	}

	// By hand, with workers.manage, which a viewer doesn't hold.
	viewer := e.w.User(t)
	e.w.Bind(t, e.a, viewer, rbac.ViewerRole)
	err = e.s.Revoke(testworld.As(t.Context(), viewer), e.a, wd.ID)
	checkCode(t, "a viewer's revocation", err, apperr.Forbidden, "permission_denied")
	if _, err := e.s.List(testworld.As(t.Context(), viewer), e.a, workers.Filter{}, "", 10); err != nil {
		t.Errorf("a viewer's list = %v", err)
	}
	for range 2 {
		if err := e.s.Revoke(e.ctx, e.a, wd.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, err = e.s.AuthenticateWorker(t.Context(), credD)
	checkCode(t, "the revoked worker's credential", err, apperr.Unauthenticated, "worker_revoked")
	if lines := e.events(e.a, "worker.revoked"); len(lines) != 2 ||
		!strings.Contains(lines[0], `{"reason":"server_deleted"}`) || !strings.Contains(lines[1], `{"reason":"manual"}`) {
		t.Errorf("the revocations recorded are %q", lines)
	}
	err = e.s.Revoke(e.ctx, e.b, wd.ID)
	checkCode(t, "revoking A's worker through B", err, apperr.NotFound, "worker_not_found")
	_, err = e.s.Get(e.ctx, e.b, wd.ID)
	checkCode(t, "getting A's worker through B", err, apperr.NotFound, "worker_not_found")
}

// A join token that a personal access token creates goes with it: it never
// expires after the token, and the token's revocation revokes it (the
// user's rule of 2026-12-17, LATER-01).
func TestTokenJoinTokensGoWithIt(t *testing.T) {
	e := newEnv(t)
	tokens := pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, slog.New(slog.DiscardHandler))
	expires := time.Now().Add(26 * time.Hour).Truncate(time.Millisecond)
	pat, pt, err := tokens.Create(e.ctx, pats.NewToken{Name: "ci", Permissions: []string{string(rbac.JoinTokensManage)},
		ProjectIDs: []string{e.a}, ExpiresAt: expires})
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Authenticate(e.t.Context(), pat)
	if err != nil {
		t.Fatal(err)
	}
	jt, tok, err := e.s.CreateJoinToken(testworld.AsPrincipal(e.t.Context(), p), e.a,
		workers.NewJoinToken{ExpiresIn: workers.MaxTokenTTL})
	if err != nil {
		t.Fatal(err)
	}
	if !jt.ExpiresAt.Equal(expires) {
		t.Errorf("the join token expires at %v, want the token's %v", jt.ExpiresAt, expires)
	}
	e.withToken(string(tok.Reveal()))
	if err := tokens.RevokeOwn(e.ctx, pt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.AuthenticateJoinToken(e.t.Context(), tok); err == nil {
		t.Error("the join token still authenticates once its token is revoked")
	}
	if ev := e.events(e.a, "join_token.revoked"); len(ev) != 1 {
		t.Errorf("join_token.revoked events: %v, want one", ev)
	}
}
