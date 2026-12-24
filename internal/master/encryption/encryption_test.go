package encryption_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// newKEK returns a random KEK.
func newKEK() secret.Value {
	b := make([]byte, encryption.KeyLen)
	_, _ = rand.Read(b)
	return secret.New(b)
}

// newKeyring returns a keyring of db with the KEKs, after Init. It logs to
// log, or nowhere when log is nil.
func newKeyring(t *testing.T, db *store.DB, log *slog.Logger, current secret.Value, previous ...secret.Value) *encryption.Keyring {
	t.Helper()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	k, err := encryption.New(db, log, current, previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return k
}

// ensureProjectKey gives the project a DEK.
func ensureProjectKey(t *testing.T, db *store.DB, k *encryption.Keyring, projectID string) {
	t.Helper()
	err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return k.EnsureProjectKey(ctx, q, projectID)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seal(t *testing.T, k *encryption.Keyring, f encryption.Field, plaintext string) []byte {
	t.Helper()
	ct, err := k.Seal(t.Context(), f, []byte(plaintext))
	if err != nil {
		t.Fatalf("Seal(%+v): %v", f, err)
	}
	return ct
}

// wantOpen checks that ciphertext opens for f to plaintext.
func wantOpen(t *testing.T, k *encryption.Keyring, f encryption.Field, ciphertext []byte, plaintext string) {
	t.Helper()
	got, err := k.Open(t.Context(), f, ciphertext)
	if err != nil {
		t.Fatalf("Open(%+v): %v", f, err)
	}
	if string(got.Reveal()) != plaintext {
		t.Fatalf("Open(%+v) = %q, want %q", f, got.Reveal(), plaintext)
	}
}

// wantCannotOpen checks that ciphertext doesn't open for f, with the
// opaque error.
func wantCannotOpen(t *testing.T, k *encryption.Keyring, f encryption.Field, ciphertext []byte, what string) {
	t.Helper()
	got, err := k.Open(t.Context(), f, ciphertext)
	if !errors.Is(err, encryption.ErrCannotOpen) || err.Error() != "cannot open field" {
		t.Fatalf("%s: Open = %q, %v; want the error cannot open field", what, got.Reveal(), err)
	}
	if got.Reveal() != nil {
		t.Fatalf("%s: Open returned %q with its error", what, got.Reveal())
	}
}

func TestSealOpen(t *testing.T) {
	db := storetest.New(t)
	kek := newKEK()
	k := newKeyring(t, db, nil, kek)
	project, other := ids.New(), ids.New()
	ensureProjectKey(t, db, k, project)
	ensureProjectKey(t, db, k, other)

	const plaintext = "-----BEGIN OPENSSH PRIVATE KEY-----"
	for _, f := range []encryption.Field{
		{Table: "ssh_keys", Column: "private_key", RowID: ids.New(), ProjectID: project},
		// A field of the platform, which the platform DEK seals.
		{Table: "settings", Column: "smtp_password", RowID: ids.New()},
	} {
		ct := seal(t, k, f, plaintext)
		if len(ct) != len(plaintext)+encryption.Overhead {
			t.Errorf("the ciphertext is %d bytes, want %d", len(ct), len(plaintext)+encryption.Overhead)
		}
		if bytes.Contains(ct, []byte(plaintext)) {
			t.Error("the ciphertext contains the plaintext")
		}
		wantOpen(t, k, f, ct, plaintext)
		// A keyring with an empty cache opens it too.
		wantOpen(t, newKeyring(t, db, nil, kek), f, ct, plaintext)

		if again := seal(t, k, f, plaintext); bytes.Equal(again, ct) {
			t.Error("two seals of the same plaintext are equal")
		}

		// The ciphertext is bound to its field.
		g := f
		g.Table = "ssh_keys2"
		wantCannotOpen(t, k, g, ct, "another table")
		g = f
		g.Column = "public_key"
		wantCannotOpen(t, k, g, ct, "another column")
		g = f
		g.RowID = ids.New()
		wantCannotOpen(t, k, g, ct, "another row")
		g = f
		g.ProjectID = other
		wantCannotOpen(t, k, g, ct, "another project")
		g = f
		g.ProjectID = map[string]string{"": project, project: ""}[f.ProjectID]
		wantCannotOpen(t, k, g, ct, "the platform for a project, or a project for the platform")

		// Every byte is checked.
		for i := range ct {
			for _, bit := range []byte{0x01, 0x80} {
				bad := bytes.Clone(ct)
				bad[i] ^= bit
				wantCannotOpen(t, k, f, bad, "a flipped byte")
			}
		}
		for _, n := range []int{0, 1, encryption.Overhead - 1, len(ct) - 1} {
			wantCannotOpen(t, k, f, ct[:n], "a truncated ciphertext")
		}
		wantCannotOpen(t, k, f, append(bytes.Clone(ct), 0), "a ciphertext with an extra byte")
	}

	// A field must name its table, column and row.
	if _, err := k.Seal(t.Context(), encryption.Field{Table: "ssh_keys", Column: "private_key"}, []byte("x")); err == nil {
		t.Error("Seal of a field without a row succeeded")
	}
}

func TestProjectKeys(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	k := newKeyring(t, db, nil, newKEK())
	project := ids.New()
	f := encryption.Field{Table: "registries", Column: "password", RowID: ids.New(), ProjectID: project}

	if _, err := k.Seal(ctx, f, []byte("x")); err == nil {
		t.Fatal("Seal for a project without a DEK succeeded")
	}
	// Making sure twice keeps the first DEK.
	ensureProjectKey(t, db, k, project)
	first, err := db.Read().GetProjectEncryptionKey(ctx, &project)
	if err != nil {
		t.Fatal(err)
	}
	ensureProjectKey(t, db, k, project)
	if again, err := db.Read().GetProjectEncryptionKey(ctx, &project); err != nil || again.ID != first.ID {
		t.Fatalf("EnsureProjectKey replaced the DEK %s by %s, %v", first.ID, again.ID, err)
	}

	// A DEK created in a transaction that rolls back is gone.
	rolledBack := ids.New()
	errRollback := errors.New("roll back")
	err = db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := k.EnsureProjectKey(ctx, q, rolledBack); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if _, err := k.Seal(ctx, encryption.Field{Table: "t", Column: "c", RowID: ids.New(), ProjectID: rolledBack}, []byte("x")); err == nil {
		t.Error("Seal with the DEK of a rolled back transaction succeeded")
	}

	ct := seal(t, k, f, "registry password")
	wantOpen(t, k, f, ct, "registry password")
	err = db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return k.DeleteProjectKey(ctx, q, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCannotOpen(t, k, f, ct, "a field of a deleted DEK")
}

// A wrapped DEK is bound to its project: moved to another project, it
// doesn't unwrap.
func TestMovedKey(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	kek := newKEK()
	k := newKeyring(t, db, nil, kek)
	from, to := ids.New(), ids.New()
	ensureProjectKey(t, db, k, from)
	row, err := db.Read().GetProjectEncryptionKey(ctx, &from)
	if err != nil {
		t.Fatal(err)
	}
	err = db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.DeleteProjectEncryptionKey(ctx, &from); err != nil {
			return err
		}
		row.ProjectID = &to
		return q.CreateEncryptionKey(ctx, queries.CreateEncryptionKeyParams{
			ID: row.ID, Scope: row.Scope, ProjectID: row.ProjectID, KekID: row.KekID,
			WrappedKey: row.WrappedKey, CreatedAt: row.CreatedAt,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	fresh := newKeyring(t, db, nil, kek)
	if _, err := fresh.Seal(ctx, encryption.Field{Table: "t", Column: "c", RowID: ids.New(), ProjectID: to}, []byte("x")); err == nil {
		t.Error("Seal with a DEK moved to another project succeeded")
	}
}

// The rotation of the acceptance criteria of FND-06.
func TestRotation(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	kek1, kek2, kek3 := newKEK(), newKEK(), newKEK()
	project := ids.New()
	f := encryption.Field{Table: "registries", Column: "password", RowID: ids.New(), ProjectID: project}
	pf := encryption.Field{Table: "settings", Column: "smtp_password", RowID: ids.New()}

	// 1. Seal under KEK1.
	k1 := newKeyring(t, db, nil, kek1)
	ensureProjectKey(t, db, k1, project)
	ct := seal(t, k1, f, "registry password")
	pct := seal(t, k1, pf, "smtp password")

	// 2. Start with KEK2 as current and KEK1 as previous, then rotate.
	var logs bytes.Buffer
	k2 := newKeyring(t, db, slog.New(slog.NewTextHandler(&logs, nil)), kek2, kek1)
	if err := k2.Ready(ctx); err != nil {
		t.Fatalf("Ready with KEK1 as previous: %v", err)
	}
	if !strings.Contains(logs.String(), "keys rotate") || !strings.Contains(logs.String(), encryption.KEKID(kek1.Reveal())) {
		t.Errorf("the log doesn't ask to rotate the DEKs that KEK1 wraps:\n%s", logs.String())
	}
	wantOpen(t, k2, f, ct, "registry password")
	r, err := k2.Rotate(ctx)
	if err != nil || r != (encryption.Rotation{Rewrapped: 2}) {
		t.Fatalf("Rotate = %+v, %v; want 2 re-wrapped", r, err)
	}
	// Running it twice is a no-op.
	r, err = k2.Rotate(ctx)
	if err != nil || r != (encryption.Rotation{Unchanged: 2}) {
		t.Fatalf("Rotate again = %+v, %v; want 2 unchanged", r, err)
	}
	keys, err := db.Read().ListEncryptionKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if key.KekID != encryption.KEKID(kek2.Reveal()) || key.RotatedAt == nil {
			t.Errorf("after Rotate, the DEK %s is wrapped by %s, rotated at %v", key.ID, key.KekID, key.RotatedAt)
		}
	}

	// 3. Start with KEK2 alone: the values still open.
	k2alone := newKeyring(t, db, nil, kek2)
	if err := k2alone.Ready(ctx); err != nil {
		t.Fatalf("Ready with KEK2 alone: %v", err)
	}
	wantOpen(t, k2alone, f, ct, "registry password")
	wantOpen(t, k2alone, pf, pct, "smtp password")

	// 4. Start with KEK3 alone: readiness fails, and the log names KEK2's
	// ID.
	logs.Reset()
	k3 := newKeyring(t, db, slog.New(slog.NewTextHandler(&logs, nil)), kek3)
	kek2ID := encryption.KEKID(kek2.Reveal())
	err = k3.Ready(ctx)
	if missing, ok := errors.AsType[*encryption.MissingKEKsError](err); !ok || !slices.Equal(missing.IDs, []string{kek2ID}) {
		t.Fatalf("Ready with KEK3 alone = %v, want the missing KEK %s", err, kek2ID)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), kek2ID) {
		t.Errorf("the log doesn't name the missing KEK %s:\n%s", kek2ID, logs.String())
	}
	wantCannotOpen(t, k3, f, ct, "a field whose DEK's KEK is missing")
	// Rotating fails, and changes nothing.
	if _, err := k3.Rotate(ctx); err == nil {
		t.Fatal("Rotate with KEK3 alone succeeded")
	}
	wantOpen(t, newKeyring(t, db, nil, kek2), f, ct, "registry password")
}

func TestKEKID(t *testing.T) {
	a, b := newKEK(), newKEK()
	id := encryption.KEKID(a.Reveal())
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
		t.Errorf("KEKID = %q, want 16 hex digits", id)
	}
	if encryption.KEKID(a.Reveal()) != id || encryption.KEKID(b.Reveal()) == id {
		t.Error("KEKID isn't a function of the key")
	}
	if _, err := encryption.New(storetest.New(t), slog.New(slog.DiscardHandler), secret.New(make([]byte, 16)), nil); err == nil {
		t.Error("New with a 16-byte KEK succeeded")
	}
}
