package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
)

func TestOpen(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "data")
	db, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	for path, want := range map[string]fs.FileMode{dir: fs.ModeDir | 0o700, db.Path(): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s has mode %v, want %v", path, fi.Mode(), want)
		}
	}

	write, read := db.Conns()
	for name, conn := range map[string]*sql.DB{"write": write, "read": read} {
		var foreignKeys int
		var journalMode string
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatal(err)
		}
		if foreignKeys != 1 || journalMode != "wal" {
			t.Errorf("%s connection: foreign_keys=%d journal_mode=%s, want 1 and wal", name, foreignKeys, journalMode)
		}
	}
	if _, err := read.ExecContext(ctx, "CREATE TABLE t (a INTEGER)"); err == nil {
		t.Error("a read connection wrote")
	}
}

func TestMigrate(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)

	applied, err := db.Migrate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 {
		t.Errorf("the second Migrate applied %v", applied)
	}
	migrations, err := db.Migrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) == 0 {
		t.Error("no migrations")
	}
	for _, m := range migrations {
		if m.AppliedAt.IsZero() {
			t.Errorf("%s isn't applied", m.Name)
		}
	}
	if err := db.Ready(ctx); err != nil {
		t.Errorf("Ready: %v", err)
	}
	id, err := db.InstanceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !ids.Valid(id) {
		t.Errorf("the instance ID %q isn't an ID", id)
	}
}

// The functions that AfterCommit registers run after the commit, in order,
// and see what the transaction wrote. They never run after a rollback, and
// AfterCommit fails outside a write transaction.
func TestAfterCommit(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	write, read := db.Conns()
	if _, err := write.ExecContext(ctx, "CREATE TABLE t (n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	rows := func() int {
		var n int
		if err := read.QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var ran []string
	err := db.WriteSQLTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err != nil {
			return err
		}
		for _, name := range []string{"first", "second"} {
			if err := store.AfterCommit(ctx, func() { ran = append(ran, fmt.Sprintf("%s saw %d rows", name, rows())) }); err != nil {
				return err
			}
		}
		if len(ran) != 0 {
			t.Error("a function ran before the commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"first saw 1 rows", "second saw 1 rows"}; !slices.Equal(ran, want) {
		t.Errorf("after the commit: %q, want %q", ran, want)
	}

	ran = nil
	errRollBack := errors.New("roll back")
	err = db.WriteSQLTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := store.AfterCommit(ctx, func() { ran = append(ran, "rolled back") }); err != nil {
			return err
		}
		return errRollBack
	})
	if !errors.Is(err, errRollBack) {
		t.Fatalf("the transaction returned %v, want %v", err, errRollBack)
	}
	if len(ran) != 0 {
		t.Errorf("after a rollback: %q", ran)
	}

	if err := store.AfterCommit(ctx, func() { t.Error("ran outside a transaction") }); err == nil {
		t.Error("AfterCommit outside a write transaction succeeded")
	}
}

// Writers that read and then write, through two handles as if from two
// processes, never fail with SQLITE_BUSY, and never lose an update.
func TestConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	other, err := store.Open(ctx, filepath.Dir(db.Path()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	write, _ := db.Conns()
	if _, err := write.ExecContext(ctx, "CREATE TABLE counter (n INTEGER NOT NULL); INSERT INTO counter VALUES (0)"); err != nil {
		t.Fatal(err)
	}

	const writers = 50
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			err := []*store.DB{db, other}[i%2].WriteSQLTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
				var n int
				if err := tx.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&n); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, "UPDATE counter SET n = ?", n+1)
				return err
			})
			if err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	var n int
	if err := write.QueryRowContext(ctx, "SELECT n FROM counter").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != writers {
		t.Errorf("the counter is %d, want %d", n, writers)
	}
}

func TestBackup(t *testing.T) {
	ctx := t.Context()
	db := storetest.New(t)
	out := filepath.Join(t.TempDir(), "backup.db")
	if err := db.Backup(ctx, out); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("the backup has mode %v, want 0600", fi.Mode())
	}
	backup, err := sql.Open("sqlite", out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backup.Close() })
	var result, id string
	if err := backup.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		t.Fatal(err)
	}
	if result != "ok" {
		t.Errorf("integrity_check: %s", result)
	}
	if err := backup.QueryRowContext(ctx, "SELECT value FROM instance_metadata WHERE name = 'instance_id'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if want, _ := db.InstanceID(ctx); id != want {
		t.Errorf("the backup's instance ID is %q, want %q", id, want)
	}

	if err := db.Backup(ctx, out); err == nil {
		t.Error("a second backup to the same file succeeded")
	}
	if _, err := os.Stat(out); err != nil {
		t.Errorf("the refused backup removed the file: %v", err)
	}
}
