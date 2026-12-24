package deployments_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/protocol"
)

// auditEvents counts the audit log's events.
func (e *env) auditEvents() int {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRowContext(e.t.Context(), "SELECT count(*) FROM audit_events").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// unchanged is a worker's preview of one unchanged service.
func unchanged(context.Context, json.RawMessage) (protocol.StackPreview, error) {
	return protocol.StackPreview{Services: []protocol.ServicePreview{{Name: "hello_web", Action: protocol.PreviewUnchanged,
		Restart: protocol.RestartNo}}}, nil
}

// A preview plans the stack's latest revision as a deploy does, and sends
// the worker the plan without the configs' and secrets' data: the file, the
// variables that it interpolates, the objects' names, and the registry's
// credentials. It returns the worker's answer, saves and audits nothing,
// and needs deployments.create.
func TestPreview(t *testing.T) {
	e := newEnv(t)
	e.orc.preview = unchanged
	events := e.auditEvents()
	p, err := e.s.Preview(e.ctx, e.project, e.stack.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.RevisionNumber != 1 || len(p.Services) != 1 || p.Services[0].Action != protocol.PreviewUnchanged || p.ObservedAt.IsZero() {
		t.Errorf("the preview is %+v", p)
	}
	if n := e.auditEvents(); n != events {
		t.Errorf("a preview recorded %d audit events", n-events)
	}
	var req protocol.PreviewStackRequest
	if len(e.orc.payloads) != 1 || json.Unmarshal(e.orc.payloads[0], &req) != nil {
		t.Fatalf("the worker got %q", e.orc.payloads)
	}
	// GREETING is the config's, which the master interpolates.
	if req.Stack != "hello" || req.Env["TAG"] != "1.10" || len(req.Env) != 1 ||
		!strings.Contains(req.Compose, "external: true") || len(req.Objects) != 2 || len(req.RegistryAuth) != 1 ||
		req.RegistryAuth[0].Password != registryPassword {
		t.Errorf("the worker got %+v", req)
	}
	for _, o := range req.Objects {
		if o.Name == "" || o.Key == "" {
			t.Errorf("an object is %+v", o)
		}
	}
	if raw := string(e.orc.payloads[0]); strings.Contains(raw, dbPassword) || strings.Contains(raw, "greeting: hello") {
		t.Errorf("the worker got the objects' data: %s", raw)
	}

	viewer := e.w.User(t)
	e.w.Bind(t, e.project, viewer, rbac.ViewerRole)
	_, err = e.s.Preview(testworld.As(t.Context(), viewer), e.project, e.stack.ID, nil)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != rbac.CodePermissionDenied {
		t.Errorf("a viewer's preview = %v", err)
	}
}

// A file that isn't saved is previewed as the stack's would be, and isn't
// saved; its plan's errors are a deploy's, and so is a cluster that no
// manager's worker reaches.
func TestPreviewContent(t *testing.T) {
	e := newEnv(t)
	e.orc.preview = unchanged
	content := "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n"
	p, err := e.s.Preview(e.ctx, e.project, e.stack.ID, &content)
	if err != nil || p.RevisionNumber != 0 {
		t.Fatalf("the preview is %+v, %v", p, err)
	}
	var req protocol.PreviewStackRequest
	_ = json.Unmarshal(e.orc.payloads[0], &req)
	if req.Compose != content || len(req.Objects) != 0 {
		t.Errorf("the worker got %+v", req)
	}
	if st, _, err := e.stacks.Get(e.ctx, e.project, e.stack.ID); err != nil || st.Latest.Number != 1 {
		t.Errorf("the stack is %+v, %v", st, err)
	}

	for name, c := range map[string]struct {
		content string
		code    string
	}{
		"a missing variable": {"services:\n  web:\n    image: whoami:${NOPE}\n", "variables_missing"},
		"an invalid file":    {"services:\n  web:\n    build: .\n", "stack_invalid"},
		"too long":           {"#" + strings.Repeat("x", 256<<10) + "\n", "validation_failed"},
	} {
		_, err := e.s.Preview(e.ctx, e.project, e.stack.ID, &c.content)
		if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != c.code {
			t.Errorf("%s: the preview = %v, want %s", name, err, c.code)
		}
	}

	// The worker loads the file as docker stack deploy would, which may
	// refuse what the master's validation passed.
	e.orc.preview = func(context.Context, json.RawMessage) (protocol.StackPreview, error) {
		return protocol.StackPreview{}, protocol.Errorf(protocol.CodeBadRequest, "the file doesn't load: no")
	}
	_, err = e.s.Preview(e.ctx, e.project, e.stack.ID, nil)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "stack_invalid" || len(ae.Details) != 1 ||
		!strings.Contains(ae.Details[0].Message, "doesn't load") {
		t.Errorf("a worker's bad_request = %v", err)
	}
	e.orc.preview = func(context.Context, json.RawMessage) (protocol.StackPreview, error) {
		return protocol.StackPreview{}, orchestrator.ErrClusterUnavailable
	}
	if _, err = e.s.Preview(e.ctx, e.project, e.stack.ID, nil); !errors.Is(err, orchestrator.ErrClusterUnavailable) {
		t.Errorf("without a worker, the preview = %v", err)
	}
}

// The answer goes through the project's mask set, should a worker put a
// variable's value into it.
func TestPreviewMasked(t *testing.T) {
	e := newEnv(t)
	e.orc.preview = func(context.Context, json.RawMessage) (protocol.StackPreview, error) {
		return protocol.StackPreview{Warnings: []string{"leaked " + dbPassword}}, nil
	}
	p, err := e.s.Preview(e.ctx, e.project, e.stack.ID, nil)
	if err != nil || len(p.Warnings) != 1 || strings.Contains(p.Warnings[0], dbPassword) ||
		!strings.Contains(p.Warnings[0], "[masked:DB_PASSWORD]") {
		t.Errorf("the preview is %+v, %v", p, err)
	}
}
