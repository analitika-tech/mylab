package auth_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The session lifetimes of the tests' services.
const (
	idleTimeout = 7 * 24 * time.Hour
	maxAge      = 30 * 24 * time.Hour
)

// clock is a fake clock, which only the test moves. It starts on a whole
// millisecond, as the database stores times.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

// Now returns the clock's time.
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward by d.
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Set sets the clock to t.
func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// countingHasher is a Hasher that counts the verifications that it runs.
type countingHasher struct {
	auth.Hasher
	verify, dummy atomic.Int64
}

func (h *countingHasher) Verify(ctx context.Context, pw, hash secret.Value) (match, rehash bool, err error) {
	h.verify.Add(1)
	return h.Hasher.Verify(ctx, pw, hash)
}

func (h *countingHasher) VerifyDummy(ctx context.Context, pw secret.Value) error {
	h.dummy.Add(1)
	return h.Hasher.VerifyDummy(ctx, pw)
}

// counts returns how many verifications against a user's hash, and how many
// dummy ones, h ran, and starts counting again.
func (h *countingHasher) counts() (verify, dummy int64) {
	return h.verify.Swap(0), h.dummy.Swap(0)
}

// newService returns a test world, a Service that uses it with the hasher,
// and the fake clock of the Service.
func newService(t *testing.T, hasher auth.Hasher) (*testworld.World, *auth.Service, *clock) {
	t.Helper()
	w := testworld.New(t)
	s := auth.New(w.DB, w.Users, w.Audit, hasher, slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: idleTimeout, MaxAge: maxAge})
	c := &clock{now: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)}
	auth.SetClock(s, c.Now)
	return w, s, c
}

// adminHash returns a hash of adminPassword with the current parameters.
// Hashing takes a while, so the tests share one.
var adminHash = sync.OnceValues(func() (secret.Value, error) {
	return password.NewHasher().Hash(context.Background(), secret.FromString(adminPassword))
})

// setPassword sets the user's password hash, and returns the user.
func setPassword(t *testing.T, w *testworld.World, u users.User, hash secret.Value) users.User {
	t.Helper()
	err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return w.Users.SetPassword(ctx, q, u.ID, hash)
	})
	if err != nil {
		t.Fatal(err)
	}
	if u, err = w.Users.Get(t.Context(), w.DB.Read(), u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

// userWithPassword creates an active user whose password is adminPassword.
func userWithPassword(t *testing.T, w *testworld.World) users.User {
	t.Helper()
	hash, err := adminHash()
	if err != nil {
		t.Fatal(err)
	}
	return setPassword(t, w, w.User(t), hash)
}

// lockout returns the state of the user's lockout.
func lockout(t *testing.T, w *testworld.World, u users.User) users.Lockout {
	t.Helper()
	cur, err := w.Users.Get(t.Context(), w.DB.Read(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cur.Lockout()
}

// checkNoSecrets fails the test if an audit event shows a session token, or
// one of the secrets, anywhere.
func checkNoSecrets(t *testing.T, w *testworld.World, secrets ...string) {
	t.Helper()
	for _, e := range events(t, w) {
		shown := fmt.Sprintf("%+v %s", e, e.Details)
		if strings.Contains(shown, string(token.Session)) {
			t.Errorf("the audit event %s shows a session token", shown)
		}
		for _, s := range secrets {
			if strings.Contains(shown, s) {
				t.Errorf("the audit event %s shows the secret %q", shown, s)
			}
		}
	}
}
