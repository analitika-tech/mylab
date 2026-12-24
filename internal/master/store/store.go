// Package store is the master's SQLite database (DESIGN §8). It opens the
// database, applies the embedded migrations, runs write transactions, and
// translates database errors into application errors. The queries are in
// the queries package, which sqlc generates.
//
// All writes go through one connection, and a write transaction takes the
// write lock as soon as it begins (BEGIN IMMEDIATE), so concurrent writers
// wait their turn instead of failing with SQLITE_BUSY. Reads outside a
// transaction use a pool of read-only connections, which in WAL mode don't
// wait for the writer.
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

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // the "sqlite" database/sql driver

	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// FileName is the name of the database file in the data directory.
const FileName = "mylab.db"

// readConns is the size of the read pool.
const readConns = 4

// DB is the master's database. It's safe for concurrent use.
type DB struct {
	path  string
	write *sql.DB // the one connection that writes
	read  *sql.DB // the read pool: readConns read-only connections
	reads *queries.Queries

	// migrator applies the migrations on the write connection, and
	// versions reads the applied version on the read pool, so that the
	// readiness check never waits for a write.
	migrator, versions *goose.Provider
	// latest is the version of the latest embedded migration.
	latest int64
}

// Open opens the database in dir, creating the directory with mode 0700 and
// the database with mode 0600 when they don't exist. It doesn't apply the
// migrations; Migrate does.
func Open(ctx context.Context, dir string) (*DB, error) {
	return open(ctx, dir, true)
}

// OpenExisting opens the database in dir like Open, but fails when there's
// none.
func OpenExisting(ctx context.Context, dir string) (*DB, error) {
	return open(ctx, dir, false)
}

func open(ctx context.Context, dir string, create bool) (_ *DB, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, FileName)
	if create {
		if err := createFile(dir, path); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no database at %s", path)
	} else if err != nil {
		return nil, err
	}

	db := &DB{path: path}
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	// The drivers connect lazily, so these don't fail on a bad database.
	db.write, err = sql.Open("sqlite", dsn(path, "_txlock", "immediate"))
	if err != nil {
		return nil, err
	}
	db.write.SetMaxOpenConns(1)
	// The read connections open the file read-only, rather than setting
	// query_only, which would also refuse the VACUUM INTO of Backup.
	db.read, err = sql.Open("sqlite", dsn(path, "mode", "ro"))
	if err != nil {
		return nil, err
	}
	db.read.SetMaxOpenConns(readConns)
	db.read.SetMaxIdleConns(readConns)
	db.reads = queries.New(db.read)

	// Connect now, so that a problem shows here rather than in the first
	// query. SQLite keeps its old journal mode when it can't use WAL, as on
	// some network file systems, and the store relies on WAL.
	var mode string
	if err := db.write.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	if mode != "wal" {
		return nil, fmt.Errorf("opening %s: the journal mode is %s, not wal; is the data directory on a network file system?", path, mode)
	}
	if err := db.read.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}

	if db.migrator, err = newProvider(db.write); err != nil {
		return nil, err
	}
	if db.versions, err = newProvider(db.read); err != nil {
		return nil, err
	}
	sources := db.migrator.ListSources()
	db.latest = sources[len(sources)-1].Version
	return db, nil
}

// createFile creates dir with mode 0700 and an empty database file in it
// with mode 0600, unless they exist. SQLite would create the file with mode
// 0644, less the umask. The WAL files that it creates next to the file get
// the file's mode.
func createFile(dir, path string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // G304: the operator chooses the data directory.
	if err != nil {
		return err
	}
	return f.Close()
}

// dsn returns the data source name of the database at path, with the
// pragmas of DESIGN §8 and the extra parameters given as key-value pairs.
// modernc.org/sqlite applies the pragmas to every connection it opens.
func dsn(path string, extra ...string) string {
	q := url.Values{}
	q.Set("mode", "rw") // don't create the file: open does, with mode 0600
	q.Set("_journal_mode", "WAL")
	q.Set("_foreign_keys", "1")
	q.Set("_busy_timeout", "5000")
	q.Set("_synchronous", "NORMAL")
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()
}

// Path returns the path of the database file.
func (db *DB) Path() string {
	return db.path
}

// SchemaVersion returns the version of the latest migration that the
// master embeds, which Migrate brings the database to.
func (db *DB) SchemaVersion() int64 {
	return db.latest
}

// Close closes the database. The write connection closes last, so that
// when no other process has the database open, its close checkpoints the
// WAL into the database file.
func (db *DB) Close() error {
	var errs []error
	for _, d := range []*sql.DB{db.read, db.write} {
		if d != nil {
			errs = append(errs, d.Close())
		}
	}
	return errors.Join(errs...)
}

// Read returns the queries for reads outside a transaction. They run on
// the read pool, and fail if they try to write.
func (db *DB) Read() *queries.Queries {
	return db.reads
}

// WriteTx runs fn in a write transaction on the write connection, with the
// queries bound to the transaction. It commits when fn returns nil, and
// rolls back when fn returns an error, which WriteTx returns as it is, or
// panics.
//
// The transaction holds the write lock from its start, so every other
// writer waits until it ends: keep fn short, and don't wait for anything
// else inside it. fn must read and write through q, with the context it's
// given. Reads through Read don't see the transaction's changes, and a
// WriteTx inside fn fails rather than waiting forever for the connection
// that fn holds.
func (db *DB) WriteTx(ctx context.Context, fn func(ctx context.Context, q *queries.Queries) error) error {
	return db.writeTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return fn(ctx, queries.New(tx))
	})
}

// inWriteTx is the context key that marks a context inside WriteTx. Its
// value is the transaction's *txState.
type inWriteTx struct{}

// txState is what a write transaction keeps besides the transaction.
type txState struct {
	// afterCommit holds the functions that AfterCommit registered.
	afterCommit []func()
}

func (db *DB) writeTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if ctx.Value(inWriteTx{}) != nil {
		return errors.New("store: WriteTx inside a write transaction")
	}
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: beginning a write transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // does nothing after a commit
	state := &txState{}
	if err := fn(context.WithValue(ctx, inWriteTx{}, state), tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: committing a write transaction: %w", err)
	}
	for _, f := range state.afterCommit {
		f()
	}
	return nil
}

// AfterCommit registers f to run once the write transaction that ctx is in
// commits, after the commit, in the order of registration. f doesn't run if
// the transaction rolls back. It runs on the goroutine that called WriteTx,
// before WriteTx returns, so it must be quick and must not block: it's for
// waking a component that acts on what the transaction wrote, not for the
// action itself. AfterCommit fails when ctx isn't inside a write
// transaction.
func AfterCommit(ctx context.Context, f func()) error {
	state, ok := ctx.Value(inWriteTx{}).(*txState)
	if !ok {
		return errors.New("store: AfterCommit outside a write transaction")
	}
	state.afterCommit = append(state.afterCommit, f)
	return nil
}

// InstanceID returns the instance's ID, which the first migration records.
func (db *DB) InstanceID(ctx context.Context) (string, error) {
	return db.reads.GetInstanceMetadata(ctx, "instance_id")
}

// Ready is the database readiness check (DESIGN §4): the database answers,
// and its migration version is the latest embedded one.
func (db *DB) Ready(ctx context.Context) error {
	if err := db.read.PingContext(ctx); err != nil {
		return err
	}
	version, err := db.versions.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	if version != db.latest {
		return fmt.Errorf("the database is at migration version %d, not %d", version, db.latest)
	}
	return nil
}
