package users_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// hash stands for a hash from password.Hasher: the users service stores it
// as it is.
const hash = "$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"

// clock is a fake clock that a test moves.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newService(t *testing.T) (*users.Service, *store.DB, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	s := users.NewService()
	users.SetClock(s, c.now)
	return s, storetest.New(t), c
}

// write runs fn in a write transaction, and fails the test when the
// transaction fails for another reason than fn's error.
func write[T any](t *testing.T, db *store.DB, fn func(ctx context.Context, q *queries.Queries) (T, error)) (T, error) {
	t.Helper()
	var v T
	var fnErr error
	err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, fnErr = fn(ctx, q)
		return fnErr
	})
	if err != nil && !errors.Is(err, fnErr) {
		t.Fatal(err)
	}
	return v, fnErr
}

func create(t *testing.T, s *users.Service, db *store.DB, nu users.NewUser) (users.User, error) {
	t.Helper()
	return write(t, db, func(ctx context.Context, q *queries.Queries) (users.User, error) {
		return s.Create(ctx, q, nu)
	})
}

func mustCreate(t *testing.T, s *users.Service, db *store.DB, nu users.NewUser) users.User {
	t.Helper()
	u, err := create(t, s, db, nu)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func setStatus(t *testing.T, s *users.Service, db *store.DB, id string, status users.Status) (users.User, error) {
	t.Helper()
	return write(t, db, func(ctx context.Context, q *queries.Queries) (users.User, error) {
		return s.SetStatus(ctx, q, id, status)
	})
}

func wantCode(t *testing.T, err error, kind apperr.Kind, code string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("error %v, want %v %s", err, kind, code)
	}
}

func TestCreate(t *testing.T) {
	s, db, c := newService(t)
	admin := mustCreate(t, s, db, users.NewUser{
		Email:        "  Admin@Example.TEST\t",
		DisplayName:  " The Admin ",
		PasswordHash: secret.FromString(hash),
	})
	if !ids.Valid(admin.ID) || admin.Email != "admin@example.test" || admin.DisplayName != "The Admin" ||
		admin.Status != users.Active || admin.CreatedBy != "" || !admin.CreatedAt.Equal(c.t) {
		t.Errorf("Create = %+v", admin)
	}
	if !admin.HasPassword() || string(admin.PasswordHash.Reveal()) != hash || !admin.PasswordChangedAt.Equal(c.t) {
		t.Errorf("the admin's password: %t, %q, %v", admin.HasPassword(), admin.PasswordHash.Reveal(), admin.PasswordChangedAt)
	}
	if s := fmt.Sprintf("%v %+v %#v", admin, admin, admin); strings.Contains(s, "argon2") {
		t.Errorf("the user prints the hash: %s", s)
	}

	c.t = c.t.Add(time.Hour)
	invited := mustCreate(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Ann", CreatedBy: admin.ID})
	if invited.HasPassword() || invited.PasswordHash.Reveal() != nil || !invited.PasswordChangedAt.IsZero() ||
		invited.CreatedBy != admin.ID || !invited.CreatedAt.Equal(c.t) {
		t.Errorf("Create(invited) = %+v", invited)
	}
	got, err := s.Get(t.Context(), db.Read(), invited.ID)
	if err != nil || got.ID != invited.ID || got.Email != invited.Email || got.CreatedBy != admin.ID {
		t.Errorf("Get = %+v, %v, want %+v", got, err, invited)
	}

	if _, err := create(t, s, db, users.NewUser{Email: "bob@example.test", DisplayName: "Bob", CreatedBy: ids.New()}); err == nil {
		t.Error("Create with a creator who doesn't exist succeeded")
	}
	_, err = create(t, s, db, users.NewUser{Email: "Bob <bob@example.test>", DisplayName: "Bob"})
	wantCode(t, err, apperr.Validation, "validation_failed")
	_, err = create(t, s, db, users.NewUser{Email: "bob@example.test", DisplayName: " "})
	wantCode(t, err, apperr.Validation, "validation_failed")
	if _, err := s.Get(t.Context(), db.Read(), ids.New()); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("Get(unknown) = %v, want ErrNotFound", err)
	}
}

// The service runs in the caller's transaction, and rolls back with it.
func TestCreateInCallersTransaction(t *testing.T) {
	s, db, _ := newService(t)
	var id string
	failed := errors.New("a later step failed")
	err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		u, err := s.Create(ctx, q, users.NewUser{Email: "ann@example.test", DisplayName: "Ann"})
		if err != nil {
			return err
		}
		id = u.ID
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), db.Read(), id); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("Get after the rollback = %v, want ErrNotFound", err)
	}
}

func TestEmailTaken(t *testing.T) {
	s, db, c := newService(t)
	ctx := t.Context()
	first := mustCreate(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Ann"})

	_, err := create(t, s, db, users.NewUser{Email: " ANN@example.test", DisplayName: "Another Ann"})
	wantCode(t, err, apperr.Conflict, "email_taken")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || len(e.Details) != 1 || e.Details[0].Location != "body.email" {
		t.Errorf("email_taken %+v, want a detail about body.email", err)
	}
	// A disabled user keeps their address.
	if _, err := setStatus(t, s, db, first.ID, users.Disabled); err != nil {
		t.Fatal(err)
	}
	_, err = create(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Another Ann"})
	wantCode(t, err, apperr.Conflict, "email_taken")

	// A removed user's address is free.
	c.t = c.t.Add(time.Hour)
	removed, err := setStatus(t, s, db, first.ID, users.Removed)
	if err != nil {
		t.Fatal(err)
	}
	if removed.Status != users.Removed || !removed.RemovedAt.Equal(c.t) {
		t.Errorf("SetStatus(removed) = %+v", removed)
	}
	second := mustCreate(t, s, db, users.NewUser{Email: "Ann@Example.test", DisplayName: "Ann again"})
	if second.ID == first.ID {
		t.Fatal("the new user has the removed user's ID")
	}
	got, err := s.GetByEmail(ctx, db.Read(), "ann@example.test")
	if err != nil || got.ID != second.ID {
		t.Errorf("GetByEmail = %+v, %v, want the new user", got, err)
	}
	// The removed user stays, for the history that names them.
	if got, err := s.Get(ctx, db.Read(), first.ID); err != nil || got.Status != users.Removed {
		t.Errorf("Get(removed) = %+v, %v", got, err)
	}

	// Any number of removed users can have had the address.
	if _, err := setStatus(t, s, db, second.ID, users.Removed); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Ann, third"})
}

func TestGetByEmail(t *testing.T) {
	s, db, _ := newService(t)
	ctx := t.Context()
	ann := mustCreate(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Ann"})
	for _, email := range []string{"ann@example.test", " ANN@EXAMPLE.TEST\n"} {
		if got, err := s.GetByEmail(ctx, db.Read(), email); err != nil || got.ID != ann.ID {
			t.Errorf("GetByEmail(%q) = %+v, %v, want Ann", email, got, err)
		}
	}
	for _, email := range []string{"bob@example.test", "Ann <ann@example.test>", ""} {
		if _, err := s.GetByEmail(ctx, db.Read(), email); !errors.Is(err, users.ErrNotFound) {
			t.Errorf("GetByEmail(%q) = %v, want ErrNotFound", email, err)
		}
	}
	// Inside a transaction too, where it sees the transaction's changes.
	_, err := write(t, db, func(ctx context.Context, q *queries.Queries) (users.User, error) {
		bob, err := s.Create(ctx, q, users.NewUser{Email: "bob@example.test", DisplayName: "Bob"})
		if err != nil {
			return bob, err
		}
		if got, err := s.GetByEmail(ctx, q, "BOB@example.test"); err != nil || got.ID != bob.ID {
			t.Errorf("GetByEmail in the transaction = %+v, %v, want Bob", got, err)
		}
		return bob, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setStatus(t, s, db, ann.ID, users.Removed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetByEmail(ctx, db.Read(), "ann@example.test"); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("GetByEmail(removed) = %v, want ErrNotFound", err)
	}
}

func TestSetStatus(t *testing.T) {
	s, db, _ := newService(t)
	ann := mustCreate(t, s, db, users.NewUser{Email: "ann@example.test", DisplayName: "Ann"})
	for _, status := range []users.Status{users.Disabled, users.Active} {
		u, err := setStatus(t, s, db, ann.ID, status)
		if err != nil || u.Status != status || !u.RemovedAt.IsZero() {
			t.Errorf("SetStatus(%s) = %+v, %v", status, u, err)
		}
	}
	if _, err := setStatus(t, s, db, ann.ID, "deleted"); err == nil || apperr.Is(err, apperr.Validation) {
		t.Errorf("SetStatus(deleted) = %v, want an internal error", err)
	}
	if _, err := setStatus(t, s, db, ids.New(), users.Disabled); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("SetStatus(unknown) = %v, want ErrNotFound", err)
	}

	removed, err := setStatus(t, s, db, ann.ID, users.Removed)
	if err != nil {
		t.Fatal(err)
	}
	// Removal is for good.
	for _, status := range []users.Status{users.Active, users.Disabled, users.Removed} {
		if _, err := setStatus(t, s, db, ann.ID, status); !errors.Is(err, users.ErrRemoved) {
			t.Errorf("SetStatus(%s) of a removed user = %v, want ErrRemoved", status, err)
		}
	}
	if got, err := s.Get(t.Context(), db.Read(), ann.ID); err != nil || !got.RemovedAt.Equal(removed.RemovedAt) {
		t.Errorf("Get = %+v, %v, want it removed at %v", got, err, removed.RemovedAt)
	}
}

func TestSetPassword(t *testing.T) {
	s, db, c := newService(t)
	ctx := t.Context()
	admin := mustCreate(t, s, db, users.NewUser{Email: "admin@example.test", DisplayName: "Admin", PasswordHash: secret.FromString(hash)})
	setPassword := func(id string, h secret.Value) error {
		_, err := write(t, db, func(ctx context.Context, q *queries.Queries) (struct{}, error) {
			return struct{}{}, s.SetPassword(ctx, q, id, h)
		})
		return err
	}

	c.t = c.t.Add(time.Hour)
	newHash := strings.Replace(hash, "t=3", "t=4", 1)
	if err := setPassword(admin.ID, secret.FromString(newHash)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, db.Read(), admin.ID)
	if err != nil || string(got.PasswordHash.Reveal()) != newHash || !got.PasswordChangedAt.Equal(c.t) {
		t.Errorf("after SetPassword: %q, %v, %v", got.PasswordHash.Reveal(), got.PasswordChangedAt, err)
	}

	if err := setPassword(admin.ID, secret.Value{}); err == nil {
		t.Error("SetPassword without a hash succeeded")
	}
	if err := setPassword(ids.New(), secret.FromString(hash)); !errors.Is(err, users.ErrNotFound) {
		t.Errorf("SetPassword(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := setStatus(t, s, db, admin.ID, users.Removed); err != nil {
		t.Fatal(err)
	}
	if err := setPassword(admin.ID, secret.FromString(hash)); !errors.Is(err, users.ErrRemoved) {
		t.Errorf("SetPassword(removed) = %v, want ErrRemoved", err)
	}
}

func TestNormalizeEmail(t *testing.T) {
	// long returns an address of n bytes.
	long := func(n int) string {
		local := strings.Repeat("a", 64)
		return local + "@" + strings.Repeat("d", n-len(local)-len("@.test")) + ".test"
	}
	tests := []struct {
		in, want string // want is "" when in isn't valid
	}{
		{"ann@example.test", "ann@example.test"},
		{"Ann@Example.TEST", "ann@example.test"},
		{"  ann@example.test\t\n", "ann@example.test"},
		{" ANN@EXAMPLE.TEST　", "ann@example.test"},
		{"ann.lee+lab@mail.example.test", "ann.lee+lab@mail.example.test"},
		{"ÄNN@BÜCHER.TEST", "änn@bücher.test"},
		{"admin@localhost", "admin@localhost"},
		{long(254), long(254)},
		{strings.ToUpper(long(254)), long(254)},
		{long(255), ""},
		{"", ""},
		{"   ", ""},
		{"ann", ""},
		{"ann@", ""},
		{"@example.test", ""},
		{"ann@@example.test", ""},
		{"ann@example.test.", ""},
		{"ann..lee@example.test", ""},
		{"ann lee@example.test", ""},
		{"Ann <ann@example.test>", ""},
		{"<ann@example.test>", ""},
		{`"Ann" <ann@example.test>`, ""},
		{"ann@example.test (Ann)", ""},
		{`"ann lee"@example.test`, ""},
		{`"ann"@example.test`, ""},
		{"ann@example.test, bob@example.test", ""},
		{"ann@exam\nple.test", ""},
		{"ann\x00@example.test", ""},
		{"\xffann@example.test", ""},
	}
	for _, tt := range tests {
		got, err := users.NormalizeEmail(tt.in)
		if tt.want != "" {
			if err != nil || got != tt.want {
				t.Errorf("NormalizeEmail(%q) = %q, %v, want %q", tt.in, got, err, tt.want)
			}
			continue
		}
		e, ok := errors.AsType[*apperr.Error](err)
		if got != "" || !ok || e.Kind != apperr.Validation || len(e.Details) != 1 || e.Details[0].Location != "body.email" {
			t.Errorf("NormalizeEmail(%q) = %q, %v, want a validation error about body.email", tt.in, got, err)
		}
	}
}

func TestNormalizeDisplayName(t *testing.T) {
	tests := []struct {
		in, want string // want is "" when in isn't valid
	}{
		{"Ann", "Ann"},
		{"  Ann Lee \t", "Ann Lee"},
		{"Ðorđe Šarić", "Ðorđe Šarić"},
		{"👩‍💻 Ann", "👩‍💻 Ann"},
		{strings.Repeat("é", 100), strings.Repeat("é", 100)},
		{strings.Repeat("é", 101), ""},
		{"", ""},
		{" \t\n", ""},
		{"Ann\nLee", ""},
		{"Ann\x00", ""},
		{"Ann\u0085Lee", ""},
		{"Ann\xff", ""},
	}
	for _, tt := range tests {
		got, err := users.NormalizeDisplayName(tt.in)
		if tt.want != "" {
			if err != nil || got != tt.want {
				t.Errorf("NormalizeDisplayName(%q) = %q, %v, want %q", tt.in, got, err, tt.want)
			}
			continue
		}
		e, ok := errors.AsType[*apperr.Error](err)
		if got != "" || !ok || e.Kind != apperr.Validation || len(e.Details) != 1 || e.Details[0].Location != "body.display_name" {
			t.Errorf("NormalizeDisplayName(%q) = %q, %v, want a validation error about body.display_name", tt.in, got, err)
		}
	}
}
