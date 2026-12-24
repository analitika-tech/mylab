package auth_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// logRecords is a slog.Handler that keeps the records that it handles.
type logRecords struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *logRecords) Enabled(context.Context, slog.Level) bool { return true }

func (h *logRecords) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *logRecords) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *logRecords) WithGroup(string) slog.Handler      { return h }

// tokenLine is the message of the line that Open logs with a new token.
var tokenLine = regexp.MustCompile(`^` + regexp.QuoteMeta(auth.SetupOpenMessage) + `setup token (mlb_[a-z2-7]{51}[aq])$`)

// newSetup returns a test world, and a Setup that uses it.
func newSetup(t *testing.T) (*testworld.World, *auth.Setup) {
	t.Helper()
	w := testworld.New(t)
	return w, auth.NewSetup(w.DB, w.Users, w.RBAC, w.Audit, password.NewHasher())
}

// open opens s without a configured token, and returns the token of the one
// line that it logs: a WARN line with the token in its message, and no
// attributes.
func open(t *testing.T, s *auth.Setup) secret.Value {
	t.Helper()
	logs := &logRecords{}
	if err := s.Open(t.Context(), slog.New(logs), secret.Value{}); err != nil {
		t.Fatal(err)
	}
	if len(logs.records) != 1 {
		t.Fatalf("Open logged %d lines, want 1", len(logs.records))
	}
	r := logs.records[0]
	m := tokenLine.FindStringSubmatch(r.Message)
	if r.Level != slog.LevelWarn || m == nil || r.NumAttrs() != 0 {
		t.Fatalf("Open logged %v %q with %d attributes; want a WARN line with the setup token in its message, and no attributes",
			r.Level, r.Message, r.NumAttrs())
	}
	return secret.FromString(m[1])
}

// checkOpen fails the test unless IsOpen reports want.
func checkOpen(t *testing.T, s *auth.Setup, want bool) {
	t.Helper()
	if got, err := s.IsOpen(t.Context()); err != nil || got != want {
		t.Fatalf("IsOpen = %v, %v; want %v", got, err, want)
	}
}

const (
	adminPassword = "correct horse battery staple"
	adminEmail    = "admin@example.com"
)

// newAdmin returns a valid request to create the admin, with the token.
func newAdmin(tok secret.Value, email string) auth.NewAdmin {
	return auth.NewAdmin{SetupToken: tok, Email: email, DisplayName: "Ada Lovelace", Password: secret.FromString(adminPassword)}
}

// events returns the recorded audit events, oldest first.
func events(t *testing.T, w *testworld.World) []audit.Entry {
	t.Helper()
	es, err := w.Audit.List(t.Context(), audit.Filter{}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(es)-1; i < j; i, j = i+1, j-1 {
		es[i], es[j] = es[j], es[i]
	}
	return es
}

// The whole of setup: Open opens it with a new token, a wrong token is
// recorded, invalid fields are reported at once, the right token creates
// the admin and closes setup, and a restart keeps it closed.
func TestSetup(t *testing.T) {
	w, s := newSetup(t)
	ctx := testworld.Anonymous(t.Context())
	checkOpen(t, s, false)
	tok := open(t, s)
	checkOpen(t, s, true)

	wrong, _ := token.New(token.Setup)
	if _, err := s.CreateAdmin(ctx, newAdmin(wrong, adminEmail)); !errors.Is(err, auth.ErrInvalidSetupToken) {
		t.Fatalf("CreateAdmin with a wrong token: %v, want %v", err, auth.ErrInvalidSetupToken)
	}
	es := events(t, w)
	if len(es) != 1 || es[0].Action != audit.AuthSignInFailed || es[0].Outcome != audit.Failed ||
		es[0].Actor.Type != audit.ActorAnonymous || string(es[0].Details) != `{"method":"setup"}` || es[0].IP == "" {
		t.Fatalf("after a wrong token, the audit log is %+v; want one auth.sign_in_failed, failed, anonymous, with the IP and {\"method\":\"setup\"}", es)
	}

	_, err := s.CreateAdmin(ctx, auth.NewAdmin{SetupToken: tok, Email: "ada", DisplayName: " ", Password: secret.FromString("short")})
	verr, ok := errors.AsType[*apperr.Error](err)
	if !ok || verr.Kind != apperr.Validation || len(verr.Details) != 3 ||
		verr.Details[0].Location != "body.email" || verr.Details[1].Location != "body.display_name" || verr.Details[2].Location != "body.password" {
		t.Fatalf("CreateAdmin with invalid fields: %#v, want a validation error about each", err)
	}
	checkOpen(t, s, true)

	admin, err := s.CreateAdmin(ctx, auth.NewAdmin{
		SetupToken:  tok,
		Email:       " Admin@Example.COM ",
		DisplayName: " Ada Lovelace ",
		Password:    secret.FromString(adminPassword),
	})
	if err != nil {
		t.Fatalf("CreateAdmin with the token: %v", err)
	}
	if admin.Email != adminEmail || admin.DisplayName != "Ada Lovelace" || admin.Status != users.Active || admin.CreatedBy != "" {
		t.Errorf("the admin is %+v", admin)
	}
	if match, _, err := password.NewHasher().Verify(t.Context(), secret.FromString(adminPassword), admin.PasswordHash); err != nil || !match {
		t.Errorf("the admin's password doesn't verify: %v, %v", match, err)
	}
	// The admin holds admin, which grants even the restricted permissions,
	// at once: CreateAdmin invalidated the cache.
	if err := w.RBAC.CheckPlatform(testworld.As(t.Context(), admin), rbac.RolesManage); err != nil {
		t.Errorf("the admin can't %s: %v", rbac.RolesManage, err)
	}
	es = events(t, w)
	if last := es[len(es)-1]; last.Action != audit.SetupAdminCreated || last.Outcome != audit.Success ||
		last.TargetType != "user" || last.TargetID != admin.ID || string(last.Details) != "{}" {
		t.Errorf("the last audit event is %+v, want setup.admin_created about the admin", last)
	}

	// Setup is closed, even for the right token.
	checkOpen(t, s, false)
	if _, err := s.CreateAdmin(ctx, newAdmin(tok, "eve@example.com")); !errors.Is(err, auth.ErrSetupClosed) {
		t.Fatalf("CreateAdmin after setup: %v, want %v", err, auth.ErrSetupClosed)
	}

	// A restart finds the admin: Open logs nothing, and setup stays closed.
	logs := &logRecords{}
	restarted := auth.NewSetup(w.DB, w.Users, w.RBAC, w.Audit, password.NewHasher())
	if err := restarted.Open(t.Context(), slog.New(logs), secret.Value{}); err != nil {
		t.Fatal(err)
	}
	if len(logs.records) != 0 {
		t.Errorf("Open with an admin logged %q", logs.records[0].Message)
	}
	checkOpen(t, restarted, false)
	if _, err := restarted.CreateAdmin(ctx, newAdmin(tok, "eve@example.com")); !errors.Is(err, auth.ErrSetupClosed) {
		t.Fatalf("CreateAdmin after a restart: %v, want %v", err, auth.ErrSetupClosed)
	}

	// Setup opens again when no active admin remains, as after database
	// surgery, with a new token.
	w.SetStatus(t, admin, users.Disabled)
	again := open(t, restarted)
	if token.Equal(again.Reveal(), tok.Reveal()) {
		t.Error("setup opened again with the old token")
	}
}

// A configured token opens setup without being logged, and stays usable
// after the caller wipes its own copy, as serve does.
func TestSetupConfiguredToken(t *testing.T) {
	_, s := newSetup(t)
	configured, _ := token.New(token.Setup)
	presented := secret.FromString(string(configured.Reveal()))
	logs := &logRecords{}
	if err := s.Open(t.Context(), slog.New(logs), configured); err != nil {
		t.Fatal(err)
	}
	configured.Wipe()
	if len(logs.records) != 1 || logs.records[0].Level != slog.LevelWarn ||
		!strings.HasPrefix(logs.records[0].Message, auth.SetupOpenMessage) || strings.Contains(logs.records[0].Message, "mlb_") {
		t.Fatalf("Open with a configured token logged %d lines, want one WARN line without the token", len(logs.records))
	}
	if _, err := s.CreateAdmin(testworld.Anonymous(t.Context()), newAdmin(presented, adminEmail)); err != nil {
		t.Fatalf("CreateAdmin with the configured token: %v", err)
	}
}

// Of concurrent requests with the token, exactly one creates the admin.
func TestCreateAdminConcurrently(t *testing.T) {
	w, s := newSetup(t)
	tok := open(t, s)
	const n = 6
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = s.CreateAdmin(testworld.Anonymous(t.Context()), newAdmin(tok, fmt.Sprintf("admin%d@example.com", i)))
		})
	}
	wg.Wait()
	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, auth.ErrSetupClosed):
			t.Errorf("a concurrent CreateAdmin: %v, want nil or %v", err, auth.ErrSetupClosed)
		}
	}
	if created != 1 {
		t.Errorf("%d of %d concurrent requests created an admin, want 1", created, n)
	}
	if admins, err := w.RBAC.ActiveAdmins(t.Context(), w.DB.Read()); err != nil || admins != 1 {
		t.Errorf("ActiveAdmins = %d, %v; want 1", admins, err)
	}
	recorded := 0
	for _, e := range events(t, w) {
		if e.Action == audit.SetupAdminCreated {
			recorded++
		}
	}
	if recorded != 1 {
		t.Errorf("%d setup.admin_created events, want 1", recorded)
	}
}
