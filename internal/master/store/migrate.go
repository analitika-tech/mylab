package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"time"

	"github.com/pressly/goose/v3"
)

// The migrations are goose SQL files with sequential versions
// (00001_instance_metadata.sql), and only go up: a change is undone by a
// new migration (DESIGN §8).
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// newProvider returns a goose provider of the embedded migrations on db.
func newProvider(db *sql.DB) (*goose.Provider, error) {
	fsys, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectSQLite3, db, fsys, goose.WithDisableGlobalRegistry(true))
}

// Migration is one of the embedded migrations.
type Migration struct {
	Version int64
	// Name is the migration's file name, such as
	// 00001_instance_metadata.sql.
	Name string
	// AppliedAt is when Migrations found the migration applied. It's zero
	// when the migration is pending, and in Migrate's results.
	AppliedAt time.Time
}

// Migrate applies the pending migrations, in order, each in a transaction,
// and returns the ones it applied. It refuses a database that a newer
// master has migrated past the latest migration this one embeds.
func (db *DB) Migrate(ctx context.Context) ([]Migration, error) {
	version, err := db.migrator.GetDBVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the migration version: %w", err)
	}
	if version > db.latest {
		return nil, fmt.Errorf("the database is at migration version %d, past this master's latest, %d: run a newer master", version, db.latest)
	}
	results, err := db.migrator.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("applying the migrations: %w", err)
	}
	applied := make([]Migration, 0, len(results))
	for _, r := range results {
		applied = append(applied, Migration{Version: r.Source.Version, Name: path.Base(r.Source.Path)})
	}
	return applied, nil
}

// Migrations returns the embedded migrations, in order, with when each was
// applied.
func (db *DB) Migrations(ctx context.Context) ([]Migration, error) {
	statuses, err := db.migrator.Status(ctx)
	if err != nil {
		return nil, err
	}
	migrations := make([]Migration, 0, len(statuses))
	for _, s := range statuses {
		m := Migration{Version: s.Source.Version, Name: path.Base(s.Source.Path)}
		if s.State == goose.StateApplied {
			m.AppliedAt = s.AppliedAt.UTC()
		}
		migrations = append(migrations, m)
	}
	return migrations, nil
}
