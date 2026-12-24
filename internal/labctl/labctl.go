// Package labctl is the command-line client of the master's API (LATER-02):
// its commands, which call the API with the session of a context.
//
// Most commands are declared as tables over the operations of package api
// (resources.go): their flags are the fields of the operation's query and
// body, and their columns fields of its answer. The others, which take more
// than one call, such as login, stack apply, run, deploy, logs and exec, have
// a file of their own.
//
// labctl is a client like any other: it imports no part of the master or the
// worker.
package labctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/analitika-tech/mylab/internal/kubeconnect"
	"github.com/analitika-tech/mylab/internal/labctl/client"
	"github.com/analitika-tech/mylab/internal/labctl/config"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/platform/cliinstall"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

const name = "labctl"

// Exit codes. exec exits with its command's.
const (
	exitOK = 0
	// exitFailed is a run or a deployment that failed, or a file that isn't
	// valid, and exitCancelled one that was cancelled.
	exitFailed    = 1
	exitCancelled = 2
	// exitError is a mistake on the command line, a refusal of the API, or
	// a master that can't be reached.
	exitError = 3
	// exitInterrupted is Ctrl-C, as shells report it.
	exitInterrupted = 130
)

// Env is what labctl runs with: the process's streams and environment, or a
// test's.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	// ConfigPath is the path of the file of contexts.
	ConfigPath string
	// Terminal is the terminal that Stdin is, or nil.
	Terminal Terminal
	// OpenBrowser opens the URL in the user's browser. It returns an error
	// when there's none, such as over SSH.
	OpenBrowser func(url string) error
	Hostname    func() (string, error)
	// Interrupts gets the process's interrupts.
	Interrupts <-chan os.Signal
	// Sleep waits for d, or until ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
	Now   func() time.Time
	// Version is labctl's own.
	Version string
	// Kube returns the clients of the admin's kubeconfig, its file and its
	// context, for cluster connect and disconnect (K8S-11):
	// kubeconnect.Load when nil.
	Kube func(kubeconfig, kubeContext string) (kubeconnect.Clients, error)
}

// Main runs labctl with the process's arguments and environment, and returns
// its exit code.
func Main() int {
	path, err := config.DefaultPath()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return exitError
	}
	interrupts := make(chan os.Signal, 4)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupts)
	return Run(context.Background(), os.Args[1:], Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, ConfigPath: path,
		Terminal: stdinTerminal(), OpenBrowser: openBrowser, Hostname: os.Hostname, Interrupts: interrupts,
		Version: buildinfo.Get().Version,
	})
}

// app is a run of labctl.
type app struct {
	Env
	opts options
	// onInterrupt, when it's set, handles an interrupt, which otherwise
	// ends the command.
	onInterrupt atomic.Pointer[func()]
	// compat is the check of the master's version, which the first client
	// starts.
	compat sync.Once
	master chan masterVersion
	file   *config.File
	client *client.Client
	// contextName is the name of the command's context, once it's known.
	contextName string
}

// options are the flags that every command takes.
type options struct {
	context, project, output string
	debug                    bool
}

var errInterrupted = errors.New("interrupted")

// Run runs the command in args, and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if env.Now == nil {
		env.Now = time.Now
	}
	if env.Sleep == nil {
		env.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-t.C:
				return nil
			}
		}
	}
	a := &app{Env: env, opts: options{output: "table"}, master: make(chan masterVersion, 1)}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-env.Interrupts:
				if !ok {
					return
				}
				if h := a.onInterrupt.Load(); h != nil {
					(*h)()
				} else {
					cancel(errInterrupted)
				}
			}
		}
	}()
	err := rootCommand().execute(ctx, a, name, args)
	a.warnVersion()
	if err != nil && errors.Is(context.Cause(ctx), errInterrupted) {
		if _, unknown := errors.AsType[*client.UnknownOutcomeError](err); !unknown {
			return exitInterrupted
		}
	}
	return a.report(err)
}

// exitCode is an error that has already been reported, so Run only exits with
// the code.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit code %d", int(c)) }

// report prints err, and returns the exit code.
func (a *app) report(err error) int {
	if err == nil {
		return exitOK
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	if ue, ok := errors.AsType[*usageError](err); ok {
		_, _ = fmt.Fprintf(a.Stderr, "%v\n\n", ue)
		ue.cmd.printUsage(a.Stderr, ue.path)
		return exitError
	}
	ce, closed := errors.AsType[*client.ClosedError](err)
	if client.SessionEnded(err) || client.HasCode(err, "token_expired") || closed && ce.Reason == "session_ended" {
		if a.usesToken() {
			a.errorf("%s", a.tokenEnded())
		} else {
			a.errorf("your session has ended, or was revoked: run %s", a.loginCommand())
		}
		return exitError
	}
	p, ok := errors.AsType[*client.Problem](err)
	if !ok {
		a.errorf("%v", err)
		return exitError
	}
	// With what labctl was doing, if err says.
	line := strings.TrimSuffix(err.Error(), p.Error()) + p.Error()
	var items []string
	for _, e := range p.Errors {
		items = append(items, strings.TrimPrefix(strings.TrimPrefix(e.Location, "body.")+": ", ": ")+e.Message)
	}
	if len(items) > 0 {
		line += " (" + strings.Join(items, "; ") + ")"
	}
	if p.RetryAfter > 0 {
		line += fmt.Sprintf(" (try again in %s)", p.RetryAfter)
	}
	if a.opts.debug && p.RequestID != "" {
		line += " (request ID " + p.RequestID + ")"
	}
	a.errorf("%s", line)
	return exitError
}

// errorf prints an error, as one line.
func (a *app) errorf(format string, args ...any) {
	a.notef(name+": "+format, args...)
}

// notef prints a line for the user to stderr, which a script that reads the
// output doesn't get. What isn't text in it doesn't reach the terminal, and
// no token does.
func (a *app) notef(format string, args ...any) {
	_, _ = fmt.Fprintln(a.Stderr, mask(plain(fmt.Sprintf(format, args...))))
}

// mask returns s without the master's tokens, should one be in it.
func mask(s string) string { return noSecrets.MaskString(s) }

var noSecrets = redact.NewSet()

// debugf prints a line of --debug.
func (a *app) debugf(format string, args ...any) {
	if a.opts.debug {
		a.notef("debug: "+format, args...)
	}
}

// load reads the file of contexts, once.
func (a *app) load() (*config.File, error) {
	if a.file == nil {
		f, err := config.Load(a.ConfigPath)
		if err != nil {
			return nil, err
		}
		a.file = f
	}
	return a.file, nil
}

// currentContext returns the context of the command, with its name: the one
// that --context names; or, without it, MYLAB_TOKEN's with MYLAB_URL, which
// no file holds; or the current one.
func (a *app) currentContext() (string, *config.Context, error) {
	tok, err := a.envContext()
	if err != nil {
		return "", nil, err
	}
	if tok != "" {
		a.contextName = envToken
		return envToken, &config.Context{URL: a.Getenv("MYLAB_URL"), Token: config.Token(tok)}, nil
	}
	f, err := a.load()
	if err != nil {
		return "", nil, err
	}
	n := a.opts.context
	if n == "" {
		n = f.Current
	}
	if n == "" {
		return "", nil, errors.New("you aren't logged in: run labctl login <url>")
	}
	c := f.Contexts[n]
	if c == nil {
		return "", nil, fmt.Errorf("there's no context %q: labctl context list shows them, and labctl login <url> adds one", n)
	}
	a.contextName = n
	return n, c, nil
}

// loginCommand is the command that logs in to the command's context again.
func (a *app) loginCommand() string {
	s := "labctl login"
	if f, err := a.load(); err == nil && a.contextName != "" && f.Contexts[a.contextName] != nil {
		c := f.Contexts[a.contextName]
		s += " " + c.URL
		if u, err := config.ParseURL(c.URL, true); err != nil || config.NameOf(u) != a.contextName {
			s += " --context " + a.contextName
		}
		if c.AllowInsecure {
			s += " --allow-insecure"
		}
	}
	return s
}

// api returns the client of the command's context.
func (a *app) api() (*client.Client, error) {
	if a.client != nil {
		return a.client, nil
	}
	_, c, err := a.currentContext()
	if err != nil {
		return nil, err
	}
	if c.Token == "" {
		return nil, fmt.Errorf("you're logged out: run %s", a.loginCommand())
	}
	a.client, err = a.clientOf(c)
	if err == nil {
		a.checkVersion(a.client, c.URL)
	}
	return a.client, err
}

// clientOf returns a client of the context's master, with its token, which
// that master issued.
func (a *app) clientOf(c *config.Context) (*client.Client, error) {
	u, err := config.ParseURL(c.URL, c.AllowInsecure)
	if err != nil {
		return nil, err
	}
	return client.New(client.Config{URL: u, Token: c.Token, Debug: a.debugf, Sleep: a.Sleep}), nil
}

// checkVersion asks the master at the context's URL for its version, in the
// background, for warnVersion.
func (a *app) checkVersion(c *client.Client, masterURL string) {
	a.compat.Do(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// A master that doesn't say counts as supported.
			v, _ := c.Version(ctx)
			a.master <- masterVersion{Version: v, url: masterURL}
		}()
	})
}

// masterVersion is what the master at the URL says of its version.
type masterVersion struct {
	client.Version
	url string
}

// warnVersion warns when the master's version isn't one that this labctl
// supports, with the command that installs the master's own labctl, if it
// serves one. It waits for the answer for a second at most.
func (a *app) warnVersion() {
	started := true
	a.compat.Do(func() { started = false })
	if !started {
		return
	}
	select {
	case v := <-a.master:
		than := ""
		switch compare(a.Version, v.Version.Version) {
		case supported:
			return
		case masterNewer:
			than = "newer"
		case masterOlder:
			than = "older"
		}
		a.notef("%s: warning: the master is %s, %s than this labctl, %s, supports: some commands may fail.", name, v.Version.Version, than, a.Version)
		if v.CLIVersion == "" {
			a.notef("Get the labctl of the master's version.")
			return
		}
		a.notef("Install the master's own labctl, %s, with:", v.CLIVersion)
		a.notef("  %s", cliinstall.Command(v.url, runtime.GOOS, runtime.GOARCH))
	case <-time.After(time.Second):
	}
}
