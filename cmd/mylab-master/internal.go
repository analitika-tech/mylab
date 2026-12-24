package main

import (
	"context"
	"flag"

	"github.com/analitika-tech/myLab/internal/master/runner"
)

// internalCommand returns the commands that the master runs itself, which
// the usage doesn't list.
func internalCommand() *command {
	return &command{
		name:    "internal",
		args:    "<command>",
		summary: "Run a command that the master runs itself.",
		hidden:  true,
		commands: []*command{
			killUIDCommand(),
		},
	}
}

func killUIDCommand() *command {
	var workspace string
	return &command{
		name:    "kill-uid",
		args:    "--workspace DIR",
		summary: "Kill every process of a run's uid, and delete what it left.",
		doc: `Kill every process of the uid that it runs as, and delete the content of
the workspace DIR and the uid's files in the temporary directories. It's the
kill helper, which the master runs as a playbook run's uid after the run
(DESIGN §6.7). It reads MYLAB_RUNS_DIR and MYLAB_RUNNER_UIDS, drops every
privilege first, and refuses to go on with one left, as root, or as a uid
that MYLAB_RUNNER_UIDS doesn't list.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&workspace, "workspace", "", "the run's workspace `DIR`, in MYLAB_RUNS_DIR")
		},
		run: func(_ context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if workspace == "" {
				return usagef("no --workspace given")
			}
			return runner.KillUID(workspace, env.lookup)
		},
	}
}
