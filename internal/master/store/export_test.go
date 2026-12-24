package store

import (
	"context"
	"database/sql"
)

// The store's tests need SQL that no generated query has, such as
// pragmas and tables of their own.

// Conns returns the write connection and the read pool.
func (db *DB) Conns() (write, read *sql.DB) {
	return db.write, db.read
}

// WriteSQLTx is WriteTx with the transaction itself.
func (db *DB) WriteSQLTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return db.writeTx(ctx, fn)
}

// MigrateTo applies the pending migrations up to the version, as Migrate
// does, so that a test can store rows that a later migration converts.
func (db *DB) MigrateTo(ctx context.Context, version int64) error {
	_, err := db.migrator.UpTo(ctx, version)
	return err
}
