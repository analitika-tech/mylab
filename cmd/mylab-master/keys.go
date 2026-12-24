package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/analitika-tech/mylab/internal/master/config"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/store"
)

func keysCommand() *command {
	return &command{
		name:    "keys",
		args:    "<command>",
		summary: "Manage the keys that encrypt the secrets in the database.",
		doc: `Manage the keys that encrypt the secrets in the database in MYLAB_DATA_DIR
(DESIGN §6.2). The commands read MYLAB_ENV, MYLAB_DATA_DIR, MYLAB_KEK and
MYLAB_KEK_PREVIOUS_FILES, and can run while the master serves.`,
		commands: []*command{
			{
				name:    "rotate",
				summary: "Re-wrap every data key under the current KEK.",
				doc: `Re-wrap every data-encryption key (DEK) that the current key-encryption key
(KEK), MYLAB_KEK, doesn't wrap: unwrap it with the previous KEK that does,
from MYLAB_KEK_PREVIOUS_FILES, and wrap it under the current one. It changes
nothing unless it can re-wrap every DEK, and running it again re-wraps
nothing. It prints only counts.

To replace the KEK, restart serve with the new KEK in MYLAB_KEK and the old
one in MYLAB_KEK_PREVIOUS_FILES, run keys rotate, and then restart serve
without the old KEK.`,
				run: func(ctx context.Context, env environment, args []string) error {
					if err := noArgs(args); err != nil {
						return err
					}
					return rotateKeys(ctx, env)
				},
			},
		},
	}
}

// rotateKeys runs keys rotate.
func rotateKeys(ctx context.Context, env environment) error {
	keys, warnings, err := config.LoadKeys(env.lookup)
	if err != nil {
		return err
	}
	defer func() {
		keys.KEK.Wipe()
		for _, k := range keys.PreviousKEKs {
			k.Wipe()
		}
	}()
	return useDatabase(ctx, env, keys.DataDir, warnings, store.OpenExisting, func(ctx context.Context, db *store.DB) error {
		// The table of DEKs is current only once the migrations ran.
		if err := db.Ready(ctx); err != nil {
			return fmt.Errorf("%w; run mylab-master migrate up first", err)
		}
		ring, err := encryption.New(db, slog.New(slog.DiscardHandler), keys.KEK, keys.PreviousKEKs)
		if err != nil {
			return err
		}
		r, err := ring.Rotate(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(env.stdout, "DEKs re-wrapped under the current KEK: %d\nDEKs it already wrapped: %d\n",
			r.Rewrapped, r.Unchanged)
		return err
	})
}
