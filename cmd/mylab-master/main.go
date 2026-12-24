// Command mylab-master is the myLab master: the API server. It holds all
// state in SQLite, runs Ansible and talks to the workers. It never talks to
// Docker (DESIGN §1, §3).
//
// Usage:
//
//	mylab-master [command]
//
// The commands are:
//
//	serve                 run the master; the default command
//	migrate status        list the database migrations, and when each was applied
//	migrate up            apply the pending database migrations
//	backup                write a copy of the database to a new file
//	keys rotate           re-wrap every data key under the current KEK
//	admin reset-password  set a new password for a user who has one
//	ansible list          list the collections and Python packages of playbook runs
//	ansible collection    install or remove Ansible collections
//	ansible python        install or remove Python packages
//	ansible sync          install everything that was asked for again
//	openapi               write the OpenAPI document of the API
//	healthcheck           exit 0 when the master's /readyz answers 200
//	version               print the version, commit and build time
//	help                  print the usage of mylab-master or of a command
//
// The usage doesn't list "internal kill-uid", the kill helper, which the
// master runs itself after each playbook run (DESIGN §6.7).
//
// serve, admin and the ansible commands that change something read their
// configuration from the MYLAB_* environment variables (DESIGN §4); migrate and backup read only MYLAB_ENV and
// MYLAB_DATA_DIR, keys rotate reads those and the KEKs, and openapi and
// ansible list read none.
//
// It exits with 0 on success, 2 on a usage or configuration error and 1 on
// any other error.
package main

// The committed OpenAPI document, which make generate-check keeps current.
//go:generate go run . openapi --out ../../api/openapi.json

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/analitika-tech/myLab/internal/master/config"
	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
)

const name = "mylab-master"

// Exit codes.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], environment{
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		lookup: os.LookupEnv,
	}))
}

// environment is what commands run with: the process's standard streams
// and environment variables, or a test's.
type environment struct {
	// stdin may be nil in the tests of commands that don't read it.
	stdin          io.Reader
	stdout, stderr io.Writer
	lookup         config.Lookup
}

// run runs the command in args and returns the exit code.
func run(ctx context.Context, args []string, env environment) int {
	err := rootCommand().execute(ctx, env, name, args)
	if err == nil {
		return exitOK
	}
	if usageErr, ok := errors.AsType[*usageError](err); ok {
		_, _ = fmt.Fprintf(env.stderr, "%v\n\n", usageErr)
		usageErr.cmd.printUsage(env.stderr, usageErr.path)
		return exitUsage
	}
	if configErr, ok := errors.AsType[*config.Error](err); ok {
		_, _ = fmt.Fprintf(env.stderr, "%s: %v\n", name, configErr)
		return exitUsage
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	_, _ = fmt.Fprintf(env.stderr, "%s: %v\n", name, err)
	return exitError
}

// rootCommand returns mylab-master and its commands. A new command goes in
// the list, or under a command that groups it with others, as "keys rotate"
// does.
func rootCommand() *command {
	root := &command{
		name: name,
		args: "[command]",
		doc:  "mylab-master is the myLab master: the API server. Without a command, it runs serve.",
		def:  "serve",
	}
	root.commands = []*command{
		serveCommand(),
		migrateCommand(),
		backupCommand(),
		keysCommand(),
		adminCommand(),
		ansibleCommand(),
		openapiCommand(),
		healthcheckCommand(),
		versionCommand(),
		helpCommand(root),
		internalCommand(),
	}
	return root
}

func versionCommand() *command {
	return &command{
		name:    "version",
		summary: "Print the version, commit and build time.",
		run: func(_ context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			_, err := buildinfo.Get().WriteTo(env.stdout)
			return err
		},
	}
}

func helpCommand(root *command) *command {
	return &command{
		name:    "help",
		args:    "[command ...]",
		summary: "Print the usage of mylab-master or of a command.",
		run: func(_ context.Context, env environment, args []string) error {
			c, path := root, root.name
			for _, arg := range args {
				sub := c.find(arg)
				if sub == nil {
					return &usageError{cmd: c, path: path, msg: fmt.Sprintf("unknown command %q", arg)}
				}
				c, path = sub, path+" "+sub.name
			}
			c.printUsage(env.stdout, path)
			return nil
		},
	}
}

// A command is mylab-master or one of its commands. A command either runs,
// or holds subcommands and runs one of them.
type command struct {
	name string
	// args is the synopsis of the arguments after the flags, such as
	// "[command]".
	args string
	// summary is one line for the parent's list of commands. doc, when
	// set, replaces it in the command's own usage.
	summary, doc string
	// flags, when set, defines the command's flags. Each command has a flag
	// set of its own.
	flags func(fs *flag.FlagSet)
	// run runs the command with the arguments left after the flags.
	run func(ctx context.Context, env environment, args []string) error
	// commands are the subcommands of a command without run, and def names
	// the one that runs when no command is given. With def empty, a command
	// must be given.
	commands []*command
	def      string
	// hidden keeps the command out of its parent's list of commands.
	hidden bool
}

// execute runs c, whose full name is path, with args: it parses c's flags,
// and then runs c or the subcommand that the arguments name.
func (c *command) execute(ctx context.Context, env environment, path string, args []string) error {
	fs := c.flagSet(path)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.printUsage(env.stdout, path)
			return nil
		}
		return &usageError{cmd: c, path: path, msg: err.Error()}
	}
	args = fs.Args()

	if c.run != nil {
		err := c.run(ctx, env, args)
		if usageErr, ok := errors.AsType[*usageError](err); ok && usageErr.cmd == nil {
			usageErr.cmd, usageErr.path = c, path
		}
		return err
	}

	sub := c.def
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if sub == "" {
		return &usageError{cmd: c, path: path, msg: "no command given"}
	}
	next := c.find(sub)
	if next == nil {
		return &usageError{cmd: c, path: path, msg: fmt.Sprintf("unknown command %q", sub)}
	}
	return next.execute(ctx, env, path+" "+next.name, args)
}

// find returns the subcommand called name, or nil.
func (c *command) find(name string) *command {
	for _, sub := range c.commands {
		if sub.name == name {
			return sub
		}
	}
	return nil
}

// flagSet returns a new flag set with c's flags. It reports errors instead
// of printing them, so that execute decides where they go.
func (c *command) flagSet(path string) *flag.FlagSet {
	fs := flag.NewFlagSet(path, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if c.flags != nil {
		c.flags(fs)
	}
	return fs
}

// printUsage writes the usage of c, whose full name is path, to w.
func (c *command) printUsage(w io.Writer, path string) {
	var b strings.Builder
	b.WriteString("Usage: " + path)
	if c.args != "" {
		b.WriteString(" " + c.args)
	}
	b.WriteString("\n")
	if doc := cmp.Or(c.doc, c.summary); doc != "" {
		b.WriteString("\n" + doc + "\n")
	}

	fs := c.flagSet(path)
	hasFlags := false
	fs.VisitAll(func(*flag.Flag) { hasFlags = true })
	if hasFlags {
		b.WriteString("\nFlags:\n")
		fs.SetOutput(&b)
		fs.PrintDefaults()
	}

	if len(c.commands) > 0 {
		b.WriteString("\nCommands:\n")
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, sub := range c.commands {
			if !sub.hidden {
				_, _ = fmt.Fprintf(tw, "  %s\t%s\n", sub.name, sub.summary)
			}
		}
		_ = tw.Flush()
		b.WriteString("\nRun \"" + path + " <command> -h\" for the usage of a command.\n")
	}
	_, _ = io.WriteString(w, b.String())
}

// usageError is a mistake on the command line. run prints it with the usage
// of the command it's about, and exits with 2.
type usageError struct {
	cmd  *command // set by execute when a command's run returns it
	path string
	msg  string
}

func (e *usageError) Error() string {
	return e.path + ": " + e.msg
}

// usagef returns a usage error about the command that's running.
func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// noArgs returns a usage error when a command that takes no arguments gets
// some.
func noArgs(args []string) error {
	if len(args) > 0 {
		return usagef("unexpected argument %q", args[0])
	}
	return nil
}

// exitCode is an error that has already been reported, so run only exits
// with the code.
type exitCode int

func (c exitCode) Error() string {
	return fmt.Sprintf("exit code %d", int(c))
}
