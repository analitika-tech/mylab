package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/analitika-tech/myLab/internal/master/config"
	"github.com/analitika-tech/myLab/internal/master/store"
)

// The commands that work on the database without serving. Like serve, they
// find it through MYLAB_ENV and MYLAB_DATA_DIR, and they can run while the
// master serves.

func migrateCommand() *command {
	return &command{
		name:    "migrate",
		args:    "<command>",
		summary: "List or apply the database migrations.",
		doc: `List or apply the migrations of the database in MYLAB_DATA_DIR. serve
applies them at startup; up applies them ahead of it.`,
		commands: []*command{
			{
				name:    "status",
				summary: "List the migrations, and when each was applied.",
				run: func(ctx context.Context, env environment, args []string) error {
					if err := noArgs(args); err != nil {
						return err
					}
					return withDatabase(ctx, env, store.OpenExisting, func(ctx context.Context, db *store.DB) error {
						return printMigrations(ctx, env, db)
					})
				},
			},
			{
				name:    "up",
				summary: "Apply the pending migrations, creating the database if needed.",
				run: func(ctx context.Context, env environment, args []string) error {
					if err := noArgs(args); err != nil {
						return err
					}
					return withDatabase(ctx, env, store.Open, func(ctx context.Context, db *store.DB) error {
						applied, err := db.Migrate(ctx)
						if err != nil {
							return err
						}
						if len(applied) == 0 {
							_, err := fmt.Fprintln(env.stdout, "no pending migrations")
							return err
						}
						for _, m := range applied {
							if _, err := fmt.Fprintf(env.stdout, "applied %s\n", m.Name); err != nil {
								return err
							}
						}
						return nil
					})
				},
			},
		},
	}
}

// printMigrations writes the table of migrations that migrate status
// prints.
func printMigrations(ctx context.Context, env environment, db *store.DB) error {
	migrations, err := db.Migrations(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(env.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "VERSION\tNAME\tAPPLIED")
	for _, m := range migrations {
		applied := "pending"
		if !m.AppliedAt.IsZero() {
			applied = m.AppliedAt.Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\n", m.Version, m.Name, applied)
	}
	return tw.Flush()
}

func backupCommand() *command {
	var out string
	return &command{
		name:    "backup",
		args:    "--out FILE",
		summary: "Write a copy of the database to a new file.",
		doc: `Write a consistent copy of the database in MYLAB_DATA_DIR to a new file,
with mode 0600, and check the copy's integrity. It never overwrites a file.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&out, "out", "", "write the copy to `FILE`, which must not exist")
		},
		run: func(ctx context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if out == "" {
				return usagef("--out is required")
			}
			return withDatabase(ctx, env, store.OpenExisting, func(ctx context.Context, db *store.DB) error {
				if err := db.Backup(ctx, out); err != nil {
					return err
				}
				_, err := fmt.Fprintf(env.stdout, "wrote a backup of %s to %s\n", db.Path(), out)
				return err
			})
		},
	}
}

// withDatabase opens the database in MYLAB_DATA_DIR with open, and runs fn
// with it, as useDatabase does.
func withDatabase(ctx context.Context, env environment,
	open func(context.Context, string) (*store.DB, error),
	fn func(context.Context, *store.DB) error,
) error {
	dir, warnings, err := config.LoadDataDir(env.lookup)
	if err != nil {
		return err
	}
	return useDatabase(ctx, env, dir, warnings, open, fn)
}

// useDatabase opens the database in dir with open, and runs fn with it. It
// first prints warnings, the configuration's, and it cancels fn's context
// on SIGINT or SIGTERM.
func useDatabase(ctx context.Context, env environment, dir string, warnings []string,
	open func(context.Context, string) (*store.DB, error),
	fn func(context.Context, *store.DB) error,
) error {
	for _, w := range warnings {
		_, _ = fmt.Fprintf(env.stderr, "%s: warning: %s\n", name, w)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := open(ctx, dir)
	if err != nil {
		return err
	}
	return errors.Join(fn(ctx, db), db.Close())
}
