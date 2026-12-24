package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/config"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

func adminCommand() *command {
	return &command{
		name:    "admin",
		args:    "<command>",
		summary: "Manage the users from the master's host.",
		doc: `Manage the users from the master's host, without the API. The commands
load the same configuration as serve, and can run while the master serves.`,
		commands: []*command{resetPasswordCommand()},
	}
}

func resetPasswordCommand() *command {
	var email string
	var generate, resetMFA bool
	return &command{
		name:    "reset-password",
		args:    "--email ADDRESS [--generate] [--reset-mfa]",
		summary: "Set a new password for a user who has one.",
		doc: `Set a new password for the user with the email address, clear the
account's lockout, and revoke all of the user's sessions (DESIGN §6.3). It's
the way back in for the admin that setup created, the one user with a
password: users who were invited have none, and sign in with links, so for
them it fails and changes nothing.

It reads the new password from the first line of stdin, or on a terminal
asks for it twice, without echo. With --generate, it generates a random
password of 24 letters and digits instead, and prints it once: alone on
stdout, which nothing else goes to. It never shows a password that it read.

With --reset-mfa, it also turns off the user's MFA (LATER-05): for an admin
who lost both their authenticator app and their recovery codes. They sign
in without a code, and add their app again on their account page.

It loads the same configuration as serve, and can run while serve does: the
revoked sessions fail from their next request on.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&email, "email", "", "reset the password of the user with the email `ADDRESS`")
			fs.BoolVar(&generate, "generate", false, "generate a random password and print it, rather than read one")
			fs.BoolVar(&resetMFA, "reset-mfa", false, "also turn off the user's MFA, for a lost authenticator app")
		},
		run: func(ctx context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if email == "" {
				return usagef("--email is required")
			}
			return resetPassword(ctx, env, email, generate, resetMFA)
		},
	}
}

// resetPassword runs admin reset-password.
func resetPassword(ctx context.Context, env environment, email string, generate, resetMFA bool) error {
	normalized, err := users.NormalizeEmail(email)
	if err != nil {
		return usagef("--email: %q isn't a valid email address", email)
	}
	cfg, warnings, err := config.Load(env.lookup)
	if err != nil {
		return err
	}
	wipeSecrets(cfg)

	return useDatabase(ctx, env, cfg.DataDir, warnings, store.OpenExisting, func(ctx context.Context, db *store.DB) error {
		if err := db.Ready(ctx); err != nil {
			return fmt.Errorf("%w; run mylab-master migrate up first", err)
		}
		// The user is looked up before the password is read, so that a
		// mistyped address fails before the password is typed. The reset
		// checks again.
		userStore := users.NewService()
		u, err := userStore.GetByEmail(ctx, db.Read(), normalized)
		switch {
		case errors.Is(err, users.ErrNotFound):
			return fmt.Errorf("no user has the email address %s", normalized)
		case err != nil:
			return err
		case !u.HasPassword():
			return fmt.Errorf("%s has no password to reset: users who were invited sign in with links", normalized)
		}

		var pw secret.Value
		if generate {
			pw = password.Generate()
		} else if pw, err = readPassword(ctx, env); err != nil {
			return err
		}
		defer pw.Wipe()

		sessions := auth.New(db, userStore, audit.NewRecorder(db), password.NewHasher(), slog.New(slog.DiscardHandler),
			auth.Config{IdleTimeout: cfg.SessionIdleTimeout, MaxAge: cfg.SessionMaxAge})
		revoked, err := sessions.ResetPassword(ctx, u.ID, pw)
		if err != nil {
			return describe(err)
		}

		_, _ = fmt.Fprintf(env.stderr, "reset the password of %s\nsessions revoked: %d\n", normalized, len(revoked))
		if resetMFA {
			on, err := sessions.ResetMFA(ctx, u.ID)
			if err != nil {
				return describe(err)
			}
			if on {
				_, _ = fmt.Fprintf(env.stderr, "turned off the MFA of %s\n", normalized)
			} else {
				_, _ = fmt.Fprintf(env.stderr, "%s had no MFA to turn off\n", normalized)
			}
		}
		if !generate {
			return nil
		}
		_, _ = fmt.Fprintln(env.stderr, "the new password, which won't be shown again:")
		// Written as it is, so that no formatting buffer keeps a copy.
		if _, err := env.stdout.Write(pw.Reveal()); err != nil {
			return err
		}
		_, err = io.WriteString(env.stdout, "\n")
		return err
	})
}

// wipeSecrets wipes the configuration's secrets, for a command that needs
// none of them.
func wipeSecrets(cfg *config.Config) {
	cfg.KEK.Wipe()
	for _, k := range cfg.PreviousKEKs {
		k.Wipe()
	}
	cfg.SetupToken.Wipe()
	cfg.SMTP.Password.Wipe()
}

// describe returns err with what its details say, when it's an
// apperr.Error that has some, such as a password that doesn't meet the
// policy: its message alone doesn't say what's wrong.
func describe(err error) error {
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || len(e.Details) == 0 {
		return err
	}
	var b strings.Builder
	b.WriteString(e.Message)
	for _, d := range e.Details {
		b.WriteString(": " + d.Location + " " + d.Message)
	}
	return errors.New(b.String())
}

// readPassword reads the new password: when stdin is a terminal, twice and
// without echo, and otherwise from its first line.
func readPassword(ctx context.Context, env environment) (secret.Value, error) {
	if f, ok := env.stdin.(*os.File); ok {
		fd := int(f.Fd())
		if term.IsTerminal(fd) {
			return readTerminalPassword(ctx, env.stderr, fd)
		}
	}
	return readPasswordLine(env.stdin)
}

// readTerminalPassword asks for the new password twice on the terminal fd,
// without echo, and writes the prompts to w.
func readTerminalPassword(ctx context.Context, w io.Writer, fd int) (secret.Value, error) {
	pw, err := promptPassword(ctx, w, fd, "New password: ")
	if err != nil {
		return secret.Value{}, err
	}
	again, err := promptPassword(ctx, w, fd, "The new password again: ")
	if err != nil {
		pw.Wipe()
		return secret.Value{}, err
	}
	defer again.Wipe()
	if !bytes.Equal(pw.Reveal(), again.Reveal()) {
		pw.Wipe()
		return secret.Value{}, errors.New("the passwords don't match")
	}
	return pw, nil
}

// promptPassword writes the prompt to w, and reads a line from the terminal
// fd without echo. When ctx ends first, as SIGINT ends it, it restores the
// terminal and returns ctx's error: the read that it leaves behind ends
// with the process.
func promptPassword(ctx context.Context, w io.Writer, fd int, prompt string) (secret.Value, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return secret.Value{}, err
	}
	_, _ = io.WriteString(w, prompt)
	type line struct {
		b   []byte
		err error
	}
	read := make(chan line, 1)
	go func() {
		b, err := term.ReadPassword(fd)
		read <- line{b, err}
	}()
	select {
	case l := <-read:
		// The terminal didn't echo the end of the line either.
		_, _ = io.WriteString(w, "\n")
		if l.err != nil {
			clear(l.b)
			return secret.Value{}, fmt.Errorf("read the password: %w", l.err)
		}
		return secret.New(l.b), nil
	case <-ctx.Done():
		_ = term.Restore(fd, state)
		_, _ = io.WriteString(w, "\n")
		return secret.Value{}, ctx.Err()
	}
}

// maxPasswordLine is the length limit, in bytes, of the line of stdin that
// holds the new password: the longest password that the policy allows, and
// a carriage return.
const maxPasswordLine = 4*password.MaxLength + 1

// readPasswordLine reads the new password from the first line of r, without
// its line ending, \n or \r\n.
func readPasswordLine(r io.Reader) (secret.Value, error) {
	// A byte at a time, into a buffer that never grows, so that no copy of
	// the password is left behind: neither in a bufio.Reader, nor in an
	// array that append outgrew.
	line := make([]byte, 0, maxPasswordLine)
	var c [1]byte
	for {
		n, err := r.Read(c[:])
		if n == 1 {
			if c[0] == '\n' {
				break
			}
			if len(line) == maxPasswordLine {
				clear(line)
				return secret.Value{}, fmt.Errorf("the new password must be at most %d characters long", password.MaxLength)
			}
			line = append(line, c[0])
			continue
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			clear(line)
			return secret.Value{}, fmt.Errorf("read the password from stdin: %w", err)
		}
	}
	clear(c[:])
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) == 0 {
		return secret.Value{}, errors.New("stdin holds no password: write the new password there, or use --generate")
	}
	return secret.New(line), nil
}
