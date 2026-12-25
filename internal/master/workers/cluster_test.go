package workers_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/workers"
)

// pod returns the registration of the worker of a connected cluster's pod,
// whose machine ID is n's.
func pod(n int) workers.Registration {
	return workers.Registration{
		InCluster: true, MachineID: fmt.Sprintf("%064x", n), Hostname: fmt.Sprintf("mylab-worker-%d", n),
		OS: "linux", Arch: "arm64", WorkerVersion: "1.0.0",
	}
}

// A worker inside a connected cluster registers with the join token of
// labctl cluster connect, for no server, and authenticates; the project's
// worker of a pod that registers again is replaced, and disconnecting
// revokes them, but no host's worker (K8S-11).
func TestRegisterInCluster(t *testing.T) {
	e := newEnv(t)
	ext := e.w.ConnectedProject(t, e.owner)
	jt, tok, err := e.s.ConnectCluster(e.ctx, ext, "")
	if err != nil {
		t.Fatal(err)
	}
	if jt.Description != workers.ConnectDescription || jt.MaxUses != 0 {
		t.Errorf("the connect's token is %+v", jt)
	}
	ctx := e.withToken(string(tok.Reveal()))
	w, cred, err := e.s.Register(ctx, pod(0))
	if err != nil {
		t.Fatal(err)
	}
	if !w.InCluster || w.ServerID != "" || w.MachineID != fmt.Sprintf("%064x", 0) || w.ProjectID != ext ||
		w.JoinTokenID != jt.ID || w.Status != workers.Active {
		t.Errorf("the worker is %+v", w)
	}
	p, err := e.s.AuthenticateWorker(t.Context(), cred)
	if err != nil || p != (request.Principal{Kind: request.Worker, ID: w.ID, ProjectID: ext}) {
		t.Errorf("the credential authenticates %+v, %v", p, err)
	}
	id, err := e.s.Whoami(testworld.AsPrincipal(t.Context(), p))
	if err != nil || id != (workers.Identity{WorkerID: w.ID, ProjectID: ext}) {
		t.Errorf("whoami = %+v, %v", id, err)
	}
	if got, err := e.s.Get(e.ctx, ext, w.ID); err != nil || got != w {
		t.Errorf("Get = %+v, %v; want %+v", got, err, w)
	}
	want := fmt.Sprintf(`worker.registered success by worker:%s on worker:%s {"in_cluster":true,"join_token_id":%q,"replaced_worker_id":null,"server_id":null}`,
		w.ID, w.ID, jt.ID)
	if lines := e.events(ext, "worker."); !slices.Contains(lines, want) {
		t.Errorf("the audit log is\n%s\nwant a line\n%s", strings.Join(lines, "\n"), want)
	}

	// The second pod, and the first again, which lost its state: its
	// worker is replaced.
	second, _, err := e.s.Register(ctx, pod(1))
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := e.s.Register(ctx, pod(0))
	if err != nil {
		t.Fatal(err)
	}
	if old, err := e.s.Get(e.ctx, ext, w.ID); err != nil || old.Status != workers.Revoked || old.RevokedReason != workers.ReasonReplaced {
		t.Errorf("the replaced worker is %+v, %v", old, err)
	}
	if _, err := e.s.AuthenticateWorker(t.Context(), cred); err == nil {
		t.Error("the replaced worker's credential still authenticates")
	}

	// A new connect revokes the token that it replaces, and one that's
	// gone is fine.
	jt2, _, err := e.s.ConnectCluster(e.ctx, ext, jt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.s.ListJoinTokens(e.ctx, ext, true, "", 10); err != nil || len(got) != 2 ||
		got[0].Status != workers.TokenRevoked || got[1].ID != jt2.ID || got[1].Status != workers.TokenActive {
		t.Errorf("the tokens are %+v, %v", got, err)
	}
	if _, _, err := e.s.ConnectCluster(e.ctx, ext, "01a00000-0000-7000-8000-000000000000"); err != nil {
		t.Errorf("a connect that replaces an unknown token = %v", err)
	}

	// Disconnecting revokes the cluster's workers, as disconnected.
	ids, err := e.s.DisconnectCluster(e.ctx, ext)
	want2 := []string{second.ID, again.ID}
	slices.Sort(want2)
	if err != nil || !slices.Equal(ids, want2) {
		t.Errorf("DisconnectCluster = %v, %v; want %v", ids, err, want2)
	}
	for _, id := range want2 {
		if got, err := e.s.Get(e.ctx, ext, id); err != nil || got.RevokedReason != workers.ReasonDisconnected {
			t.Errorf("the worker %s is %+v, %v", id, got, err)
		}
	}
	if ids, err := e.s.DisconnectCluster(e.ctx, ext); err != nil || len(ids) != 0 {
		t.Errorf("a second disconnect = %v, %v", ids, err)
	}
}

// An in-cluster registration is refused in a project whose cluster myLab
// forms, for a pod of another project's cluster, and with a host's fields;
// connecting and disconnecting a formed cluster are refused too.
func TestRegisterInClusterRefuses(t *testing.T) {
	e := newEnv(t)
	_, _, ctxA := e.newToken(e.a, workers.NewJoinToken{})
	_, _, err := e.s.Register(ctxA, pod(0))
	checkCode(t, "an in-cluster registration in a formed project", err, apperr.Validation, workers.CodeClusterNotConnected)

	ext, other := e.w.ConnectedProject(t, e.owner), e.w.ConnectedProject(t, e.owner)
	_, tok, err := e.s.ConnectCluster(e.ctx, ext, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := e.withToken(string(tok.Reveal()))
	if _, _, err := e.s.Register(ctx, pod(0)); err != nil {
		t.Fatal(err)
	}
	_, tokOther, err := e.s.ConnectCluster(e.ctx, other, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = e.s.Register(e.withToken(string(tokOther.Reveal())), pod(0))
	checkCode(t, "the pod of another project's cluster", err, apperr.Conflict, workers.CodeHostInOtherProject)

	bad := pod(2)
	bad.ServerID, bad.HostKeys, bad.EngineID, bad.MachineID = "01a00000-0000-7000-8000-000000000000", []string{"ssh-ed25519 AAAA"}, "E", "nope"
	_, _, err = e.s.Register(ctx, bad)
	checkCode(t, "an in-cluster registration with a host's fields", err, apperr.Validation, "validation_failed")
	if e, ok := errors.AsType[*apperr.Error](err); ok && len(e.Details) != 4 {
		t.Errorf("the refusal's details are %+v, want 4", e.Details)
	}

	_, _, err = e.s.ConnectCluster(e.ctx, e.a, "")
	checkCode(t, "connecting a formed cluster", err, apperr.Validation, workers.CodeClusterNotConnected)
	_, err = e.s.DisconnectCluster(e.ctx, e.a)
	checkCode(t, "disconnecting a formed cluster", err, apperr.Validation, workers.CodeClusterNotConnected)
	if lines := e.events(other, "worker.rejected"); len(lines) != 1 || !strings.Contains(lines[0], `"reason":"host_in_other_project"`) {
		t.Errorf("the other project's rejections are %v", lines)
	}
}
