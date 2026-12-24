// Command mylab-worker is the myLab worker: the agent on every managed
// server. It connects out to the master, reports host telemetry and runs
// commands against its local Docker Engine (DESIGN §1, §6.8).
//
// Usage:
//
//	mylab-worker <command> [flags]
//
// The commands are:
//
//	register  register the worker with the master, with a join token on stdin
//	whoami    print who the master says the worker is
//	run       run the worker until it's stopped
//	version   print the version, commit, build time and protocol versions
//	help      print the usage
//
// register, whoami and run take --state-dir, the directory of the worker's
// state.json ($STATE_DIRECTORY, which systemd sets, else
// /var/lib/mylab-worker), and --log-level. Logs are JSON lines on stderr.
//
// The exit codes:
//
//	0  success; for run, a stop by SIGTERM or SIGINT
//	1  a transient failure, such as a network error or a 5xx
//	2  a usage or configuration error, or no state
//	3  whoami: the master doesn't accept the credential, which was revoked
//	   or is unknown; run: the worker was revoked
//	4  register: the master refused: an invalid join token, a server of
//	   another project, a host key mismatch, or a host in another project
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/logging"
	"github.com/analitika-tech/myLab/internal/worker/agent"
	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/internal/worker/hostinfo"
)

const name = "mylab-worker"

const usage = `Usage: mylab-worker <command> [flags]

Commands:
  register  Register the worker with the master. The join token is read from
            stdin, never from a flag or the environment.
  whoami    Print who the master says the worker is, as JSON.
  run       Run the worker until SIGTERM or SIGINT stops it.
  version   Print the version, commit, build time and protocol versions.
  help      Print this usage.

Run "mylab-worker <command> -h" for a command's flags.

Exit codes: 0 success, 1 transient failure, 2 usage or configuration error,
3 credential revoked or unknown (whoami, run), 4 refused by the master
(register).
`

// Exit codes.
const (
	exitOK        = 0
	exitTransient = 1
	exitUsage     = 2
	exitRevoked   = 3
	exitRefused   = 4
)

// DefaultStateDir is the state directory when neither --state-dir nor
// $STATE_DIRECTORY says another.
const DefaultStateDir = "/var/lib/mylab-worker"

// env is what the commands run with: the process's, or a test's.
type env struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	host           hostinfo.Options
	now            func() time.Time
	// driver is run's only driver, instead of the host's, the Swarm
	// driver of its engine, when it isn't nil; tune changes run's
	// connection manager's configuration: tests shorten its timings.
	driver driver.Driver
	tune   func(*agent.Config)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], env{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv, now: time.Now,
	}))
}

// run runs the command in args and returns the exit code.
func run(ctx context.Context, args []string, e env) int {
	if len(args) == 0 {
		return usageError(e.stderr, "no command given")
	}
	switch cmd, rest := args[0], args[1:]; cmd {
	case "register":
		return register(ctx, rest, e)
	case "whoami":
		return whoami(ctx, rest, e)
	case "run":
		return runWorker(ctx, rest, e)
	case "version":
		return version(rest, e)
	case "help", "-h", "-help", "--help":
		_, _ = io.WriteString(e.stdout, usage)
		return exitOK
	default:
		return usageError(e.stderr, fmt.Sprintf("unknown command %q", cmd))
	}
}

// usageError prints msg and the usage to stderr, and returns exitUsage.
func usageError(stderr io.Writer, msg string) int {
	_, _ = fmt.Fprintf(stderr, "%s: %s\n\n%s", name, msg, usage)
	return exitUsage
}

// common are the flags of the commands that use the state.
type common struct {
	stateDir string
	logLevel string
}

// newFlags returns the flag set of the command, with the common flags when
// withCommon is set.
func newFlags(cmd, synopsis string, e env, withCommon bool) (*flag.FlagSet, *common) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(e.stderr, "Usage: %s %s\n\nFlags:\n", name, synopsis)
		fs.PrintDefaults()
	}
	if !withCommon {
		return fs, nil
	}
	c := &common{}
	dir := DefaultStateDir
	// systemd's StateDirectory= sets it, a colon-separated list for
	// several directories, of which the worker has one.
	if sd, _, _ := strings.Cut(e.getenv("STATE_DIRECTORY"), ":"); sd != "" {
		dir = sd
	}
	fs.StringVar(&c.stateDir, "state-dir", dir, "the `directory` of state.json: $STATE_DIRECTORY, else "+DefaultStateDir)
	fs.StringVar(&c.logLevel, "log-level", "info", "the `level` of the logs: debug, info, warn or error")
	return fs, c
}

// parse parses args into fs. It returns the exit code and false when the
// command must stop: after -h, with exitOK, or a usage error.
func parse(fs *flag.FlagSet, args []string) (int, bool) {
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK, false
	case err != nil:
		// The flag package printed the error and the usage.
		return exitUsage, false
	case fs.NArg() > 0:
		_, _ = fmt.Fprintf(fs.Output(), "%s %s: unexpected arguments: %q\n", name, fs.Name(), fs.Args())
		fs.Usage()
		return exitUsage, false
	}
	return exitOK, true
}

// logger returns the logger of the common flags' level, which writes JSON
// lines to stderr.
func (c *common) logger(stderr io.Writer) (*slog.Logger, error) {
	level, err := logging.ParseLevel(c.logLevel)
	if err != nil {
		return nil, err
	}
	return logging.New(stderr, level, logging.FormatJSON)
}

// printJSON writes v to w as one line of JSON.
func printJSON(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}
