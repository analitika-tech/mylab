package labctl

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// Terminal is the user's terminal.
type Terminal interface {
	// ReadPassword reads a line without echo.
	ReadPassword() ([]byte, error)
	// Size returns its columns and rows.
	Size() (cols, rows int, err error)
	// Raw puts it in raw mode, and returns what restores it.
	Raw() (restore func(), err error)
}

type fileTerminal struct{ in, out int }

// stdinTerminal returns the terminal that stdin is, or nil.
func stdinTerminal() Terminal {
	in := int(os.Stdin.Fd()) //nolint:gosec // G115: a file descriptor.
	if !term.IsTerminal(in) {
		return nil
	}
	return fileTerminal{in: in, out: int(os.Stdout.Fd())} //nolint:gosec // G115: a file descriptor.
}

func (t fileTerminal) ReadPassword() ([]byte, error) { return term.ReadPassword(t.in) }

func (t fileTerminal) Size() (int, int, error) {
	if cols, rows, err := term.GetSize(t.out); err == nil {
		return cols, rows, nil
	}
	return term.GetSize(t.in)
}

func (t fileTerminal) Raw() (func(), error) {
	old, err := term.MakeRaw(t.in)
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(t.in, old) }, nil
}

// openBrowser opens the URL in the user's browser.
func openBrowser(url string) error {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return errors.New("this is an SSH session")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", url) //nolint:gosec,noctx // G204: an http(s) URL, as one argument. The browser outlives the command.
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url) //nolint:gosec,noctx // G204: as above.
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("there's no display")
		}
		cmd = exec.Command("xdg-open", url) //nolint:gosec,noctx // G204: as above.
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// maxInput bounds what labctl reads from a file or from stdin, in bytes. The
// API takes less of everything.
const maxInput = 4 << 20

// readFile reads the file at path, or stdin for "-".
func (a *app) readFile(path string) ([]byte, error) {
	r := a.Stdin
	if path != "-" {
		f, err := os.Open(path) //nolint:gosec // G304: the user's own file.
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxInput {
		return nil, fmt.Errorf("%s is larger than %d MiB", sourceName(path), maxInput>>20)
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s isn't UTF-8 text", sourceName(path))
	}
	return b, nil
}

func sourceName(path string) string {
	if path == "-" {
		return "stdin"
	}
	return path
}

// readSecret reads a secret value, called what: from the file at path, or,
// for "-", from stdin, with a prompt without echo when that's a terminal. A
// secret never comes from a flag's value, which the shell's history and the
// list of processes show. Unless the text has several lines, as a key has, a
// line break at its end isn't part of it: echo adds one, and so do editors.
func (a *app) readSecret(path, what string, lines bool) (string, error) {
	if path == "-" && a.Terminal != nil {
		if lines {
			return "", usagef("pipe the %s into labctl, or name its file", what)
		}
		_, _ = fmt.Fprintf(a.Stderr, "%s%s: ", strings.ToUpper(what[:1]), what[1:])
		b, err := a.Terminal.ReadPassword()
		_, _ = fmt.Fprintln(a.Stderr)
		if err != nil {
			return "", fmt.Errorf("read the %s: %w", what, err)
		}
		return string(b), nil
	}
	b, err := a.readFile(path)
	if err != nil {
		return "", err
	}
	if !lines {
		b = bytes.TrimSuffix(b, []byte("\n"))
		b = bytes.TrimSuffix(b, []byte("\r"))
	}
	return string(b), nil
}
