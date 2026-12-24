package labctl

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
)

// command is labctl, or one of its commands. A command either runs, or holds
// subcommands and runs the one that the arguments name. It's the framework of
// mylab-master's subcommands, with two differences: flags may come after the
// arguments, as in "labctl deploy hello --follow", and every command takes
// the flags of options.
type command struct {
	name string
	// args is the synopsis of the arguments, such as "<stack>", and nargs
	// how many there are, or -1 when the command checks them itself.
	args  string
	nargs int
	// rest lets it take a command after --, which a call's rest holds, as
	// the execs and a command check do.
	rest bool
	// summary is one line for the parent's list of commands, and doc, when
	// it's set, what the command's own usage adds.
	summary, doc string
	flags        func(fs *flag.FlagSet)
	// run runs the command with its arguments, and with those after "--",
	// which are nil without one.
	run      func(ctx context.Context, a *app, c call) error
	commands []*command
	// ops are the IDs of the operations that the command calls for the
	// user, for the test that finds the operations without a command.
	ops []string
	// shows are the fields of its operation's answer that a declared command
	// prints, for the test that checks that the API answers with them.
	shows []column
}

// call is what a command runs with.
type call struct {
	args []string
	// rest are the arguments after "--".
	rest []string
	// set are the names of the flags that were given.
	set map[string]bool
}

// globalFlags defines the flags that every command takes. A flag that came
// before the command's name keeps its value.
func globalFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.context, "context", o.context, "use the `context` with this name, rather than the current one")
	fs.StringVar(&o.project, "project", o.project, "use the `project` with this name or ID, rather than the context's default")
	fs.StringVar(&o.output, "output", o.output, "the `format` of the output: table, json, as the API answered, or yaml")
	fs.StringVar(&o.output, "o", o.output, "the same `format` as --output")
	fs.BoolVar(&o.debug, "debug", o.debug, "print each request to stderr, with its request ID: never a token, a secret or a body")
}

func (c *command) execute(ctx context.Context, a *app, path string, args []string) error {
	fs := c.flagSet(path, &a.opts)
	var in call
	if c.run == nil {
		if err := c.parse(fs, a, path, args); err != nil {
			return err
		}
		args = fs.Args()
		if len(args) == 0 {
			return &usageError{cmd: c, path: path, msg: "no command given"}
		}
		next := c.find(args[0])
		if next == nil {
			return &usageError{cmd: c, path: path, msg: fmt.Sprintf("unknown command %q", args[0])}
		}
		return next.execute(ctx, a, path+" "+next.name, args[1:])
	}
	if i := slices.Index(args, "--"); i >= 0 {
		args, in.rest = args[:i], append([]string{}, args[i+1:]...)
	}
	// flag stops at the first argument that isn't a flag: go on after it.
	for {
		if err := c.parse(fs, a, path, args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		in.args, args = append(in.args, fs.Arg(0)), fs.Args()[1:]
	}
	in.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { in.set[f.Name] = true })
	var err error
	switch {
	case !slices.Contains([]string{"table", "json", "yaml"}, a.opts.output):
		err = usagef("--output must be table, json or yaml")
	case c.nargs >= 0 && len(in.args) < c.nargs:
		err = usagef("missing argument: want %s", c.args)
	case c.nargs >= 0 && len(in.args) > c.nargs:
		err = usagef("unexpected argument %q", in.args[c.nargs])
	case in.rest != nil && !c.rest:
		err = usagef("unexpected --")
	default:
		err = c.run(ctx, a, in)
	}
	if errors.Is(err, errHelp) {
		c.printUsage(a.Stdout, path)
		return nil
	}
	if ue, ok := errors.AsType[*usageError](err); ok && ue.cmd == nil {
		ue.cmd, ue.path = c, path
	}
	return err
}

// errHelp asks for the command's usage.
var errHelp = errors.New("help")

// parse parses the flags at the start of args.
func (c *command) parse(fs *flag.FlagSet, a *app, path string, args []string) error {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		c.printUsage(a.Stdout, path)
		return exitCode(exitOK)
	}
	if err != nil {
		return &usageError{cmd: c, path: path, msg: strings.Replace(err.Error(), "not defined: -", "not defined: --", 1)}
	}
	return nil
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

// flagSet returns a new flag set with the command's flags, and the options'.
func (c *command) flagSet(path string, o *options) *flag.FlagSet {
	fs := flag.NewFlagSet(path, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if c.flags != nil {
		c.flags(fs)
	}
	globalFlags(fs, o)
	return fs
}

// printUsage writes the usage of c, whose full name is path, to w.
func (c *command) printUsage(w io.Writer, path string) {
	var b strings.Builder
	b.WriteString("Usage: " + path)
	if c.run == nil {
		b.WriteString(" <command>")
	}
	if c.args != "" {
		b.WriteString(" " + c.args)
	}
	b.WriteString(" [flags]\n")
	if c.summary != "" {
		b.WriteString("\n" + c.summary + ".\n")
	}
	if c.doc != "" {
		b.WriteString("\n" + c.doc + "\n")
	}
	if len(c.commands) > 0 {
		b.WriteString("\nCommands:\n")
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, sub := range c.commands {
			_, _ = fmt.Fprintf(tw, "  %s\t%s\n", sub.name, sub.summary)
		}
		_ = tw.Flush()
	}
	own := flag.NewFlagSet(path, flag.ContinueOnError)
	if c.flags != nil {
		c.flags(own)
		writeFlags(&b, "Flags", own)
	}
	global := flag.NewFlagSet(path, flag.ContinueOnError)
	globalFlags(global, &options{output: "table"})
	writeFlags(&b, "Flags of every command", global)
	if len(c.commands) > 0 {
		b.WriteString("\nRun \"" + path + " <command> -h\" for the usage of a command.\n")
	}
	_, _ = io.WriteString(w, b.String())
}

// writeFlags lists the flags of fs under the title.
func writeFlags(b *strings.Builder, title string, fs *flag.FlagSet) {
	n := 0
	fs.VisitAll(func(*flag.Flag) { n++ })
	if n == 0 {
		return
	}
	b.WriteString("\n" + title + ":\n")
	fs.VisitAll(func(f *flag.Flag) {
		value, usage := flag.UnquoteUsage(f)
		dashes := "--"
		if len(f.Name) == 1 {
			dashes = "-"
		}
		_, _ = fmt.Fprintf(b, "  %s%s", dashes, f.Name)
		if value != "" {
			b.WriteString(" " + value)
		}
		b.WriteString("\n        " + usage + "\n")
	})
}

// usageError is a mistake on the command line. Run prints it with the usage
// of the command that it's about.
type usageError struct {
	cmd  *command // set by execute when a command's run returns it
	path string
	msg  string
}

func (e *usageError) Error() string { return cmp.Or(e.path, name) + ": " + e.msg }

// usagef returns a usage error about the command that's running.
func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// stringList is a flag that may be given more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(s string) error { *l = append(*l, s); return nil }
