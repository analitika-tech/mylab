package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
)

// Backup writes a consistent copy of the database to a new file at out,
// with mode 0600, and checks the copy's integrity. It refuses a file that
// exists, and removes the copy when it fails.
//
// The copy reads one snapshot of the database, on a read connection, so it
// doesn't hold up writes, and it can run while another process, such as
// the master, uses the database.
func (db *DB) Backup(ctx context.Context, out string) error {
	out, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	// Creating the file gives it mode 0600, where SQLite would create it
	// with 0644. SQLite writes the copy into a file that's empty.
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the operator chooses the file.
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s exists, and a backup doesn't overwrite a file", out)
	}
	if err != nil {
		return err
	}
	if err := db.backup(ctx, f); err != nil {
		_ = f.Close()
		_ = os.Remove(out)
		return err
	}
	return nil
}

// backup copies the database into f, an empty file that it closes.
func (db *DB) backup(ctx context.Context, f *os.File) error {
	if _, err := db.read.ExecContext(ctx, "VACUUM INTO ?", f.Name()); err != nil {
		return fmt.Errorf("copying the database: %w", err)
	}
	// SQLite doesn't sync the copy to the disk.
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return checkIntegrity(ctx, f.Name())
}

// checkIntegrity runs SQLite's integrity check on the database at path.
func checkIntegrity(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	// The check returns "ok", or a row per problem.
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("checking the copy: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("the copy failed its integrity check: %s", result)
	}
	return nil
}
