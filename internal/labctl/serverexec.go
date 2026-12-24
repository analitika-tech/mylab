package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// The columns of the commands on servers, and of their servers' results.
var (
	serverExecCols   = cols("ID id, COMMAND command, SERVERS servers, NO_ROOT no_root, STATUS status, WHY end_reason, STARTED started_at, USER user_id")
	serverExecInfo   = cols("ID id, Command command, No_root no_root, Timeout_(s) timeout_seconds, Status status, Why end_reason, User user_id, Started started_at, Ended ended_at")
	serverResultCols = cols("SERVER name, EXIT exit_code, ERROR error, MESSAGE message")
)

func serverExecCommand() *command {
	var (
		all, noRoot bool
		timeout     time.Duration
	)
	return &command{
		name: "exec", args: "<server>... -- <command>", nargs: -1, rest: true,
		summary: "Run a command on the project's servers, as root unless --no-root",
		ops:     []string{"run-server-exec"},
		doc: `The command runs in each server's sh, as root: through sudo -n when the
server's SSH user isn't root. --no-root runs it as the SSH user, or as nobody
when that's root. It runs on the servers named, by their names or IDs, or on
every server of the project with --all, 10 at a time.

One argument after -- is a shell line, as it is, such as 'df -h / && free -m';
several are quoted and joined, such as sh -c 'exit 3'. ${NAME} references a
variable of the project or the platform: the server's shell gets it exported,
and its value, when it's secret, shows as [masked:NAME]. Quote it, so that
your own shell leaves it alone. $NAME is the server shell's own.

Each line of output comes as it's printed, after its server's name, and then
each server's result: its exit code, or timeout, unreachable, sudo_failed,
failed. labctl exits with 0 when every server's command exited with 0, and 1
otherwise. Ctrl-C ends the command on every server. -o json prints the record
at the end, with each server's result, and the output on stderr.

The output isn't kept anywhere. labctl server-exec list shows what ran.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&all, "all", false, "run it on every server of the project")
			fs.BoolVar(&noRoot, "no-root", false, "run it as the server's SSH user, or as nobody when that's root")
			fs.DurationVar(&timeout, "timeout", 0, "how long it may run on each server, such as 30s, from 1s to 1h; the master's default, 5m, without it")
		},
		run: func(ctx context.Context, a *app, in call) error {
			switch {
			case len(in.rest) == 0:
				return usagef("give the command after --, such as: labctl server exec vm-1 -- df -h /")
			case all && len(in.args) > 0:
				return usagef("give the servers, or --all, not both")
			case !all && len(in.args) == 0:
				return usagef("give the servers to run the command on, or --all")
			}
			body := map[string]any{"command": shellLine(in.rest)}
			if err := setTimeout(body, timeout); err != nil {
				return err
			}
			if noRoot {
				body["no_root"] = true
			}
			if all {
				body["all"] = true
			} else {
				ids := make([]string, len(in.args))
				for i, s := range in.args {
					var err error
					if ids[i], err = a.resolve(ctx, "server", s); err != nil {
						return err
					}
				}
				body["server_ids"] = ids
			}
			return a.serverExec(ctx, body)
		},
	}
}

// shellWord is an argument that the shell takes as it is.
var shellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellLine returns the shell line of a command's arguments: one is a line
// as it is, and several are quoted, each that needs it, and joined.
func shellLine(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	quoted := make([]string, len(args))
	for i, s := range args {
		if shellWord.MatchString(s) {
			quoted[i] = s
		} else {
			quoted[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return strings.Join(quoted, " ")
}

// serverExec runs the command of the body, and prints its stream.
func (a *app) serverExec(ctx context.Context, body map[string]any) error {
	project, err := a.projectID(ctx)
	if err != nil {
		return err
	}
	c, err := a.api()
	if err != nil {
		return err
	}
	// With --output json or yaml, stdout is the record's alone.
	out := a.Stdout
	if a.opts.output != "table" {
		out = a.Stderr
	}
	var (
		width int
		id    string
		ended []byte
	)
	err = c.StreamOnce(ctx, client.Request{Op: api.ByID("run-server-exec"), Params: map[string]string{"project_id": project},
		Body: body, Check: "labctl server-exec list"}, func(e client.Event) error {
		switch e.Name {
		case "started":
			var d struct {
				ID      string `json:"id"`
				Servers []struct {
					Name string `json:"name"`
				} `json:"servers"`
			}
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return err
			}
			id = d.ID
			for _, s := range d.Servers {
				width = max(width, len(plain(s.Name)))
			}
		case "output":
			var d struct {
				Name   string `json:"name"`
				Stream string `json:"stream"`
				Line   string `json:"line"`
			}
			if err := json.Unmarshal(e.Data, &d); err != nil {
				return err
			}
			w := out
			if d.Stream == "stderr" {
				w = a.Stderr
			}
			_, err := fmt.Fprintf(w, "%-*s | %s\n", width, plain(d.Name), d.Line)
			return err
		case "ended":
			ended = e.Data
			return client.ErrStop
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, client.ErrStreamDropped) && id != "" {
			return fmt.Errorf("the stream ended before the command did: labctl server-exec get %s shows how it ended", id)
		}
		return err
	}
	if ended == nil {
		return errors.New("the master ended the stream before the command")
	}
	return a.serverExecEnded(ended)
}

// serverExecEnded prints the record that the stream ended with, and returns
// the exit code: 0 when every server's command exited with 0.
func (a *app) serverExecEnded(ended []byte) error {
	var rec struct {
		Servers []struct {
			ExitCode *int `json:"exit_code"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(ended, &rec); err != nil {
		return err
	}
	if printed, err := a.printJSON(ended); err != nil {
		return err
	} else if !printed {
		v, err := decode(ended)
		if err != nil {
			return err
		}
		var items []any
		if m, ok := v.(map[string]any); ok {
			items, _ = m["servers"].([]any)
		}
		if err := a.table(serverResultCols, items); err != nil {
			return err
		}
	}
	for _, s := range rec.Servers {
		if s.ExitCode == nil || *s.ExitCode != 0 {
			return exitCode(exitFailed)
		}
	}
	return nil
}

func serverExecCommands() *command {
	return group("server-exec", "The commands on the project's servers: labctl server exec runs one",
		spec{name: "list", op: "list-server-execs", cols: serverExecCols,
			doc: "Your own, or everyone's with members.manage."}.command(),
		spec{name: "get", op: "get-server-exec", args: []arg{{"exec", "exec_id", ""}}, cols: serverExecInfo,
			print: func(a *app, v any) error {
				if err := a.details(serverExecInfo, v); err != nil {
					return err
				}
				_, _ = io.WriteString(a.Stdout, "\n")
				items, _ := lookup(v, "servers").([]any)
				return a.table(serverResultCols, items)
			}}.command(),
	)
}
