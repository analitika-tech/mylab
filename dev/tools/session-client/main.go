// Command session-client opens a container session (SES-02) in a task's
// container, or a service's, over the master's WebSocket of the
// subprotocol mylab.session.v1: the dev lab's example client, until the CLI
// and the web UI have terminals.
//
//	go run ./dev/tools/session-client --url http://localhost:8080 --token-file token \
//	  --project <id> (--task <id> | --service <id>) [--tty=false] [-- command…]
//
// With a TTY, it puts the terminal in raw mode, and forwards its size
// changes. It reads the token from a file, never from a flag, so that it
// stays out of the shell's history. It exits with the process's exit code,
// or 1 when the session ends otherwise.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

const subprotocol = "mylab.session.v1"

func main() {
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "session-client:", err)
	}
	os.Exit(code)
}

func run() (int, error) {
	base := flag.String("url", "http://localhost:8080", "the master's URL")
	tokenFile := flag.String("token-file", "", "the file that holds the API token")
	project := flag.String("project", "", "the project's ID")
	task := flag.String("task", "", "the task's ID")
	service := flag.String("service", "", "the service's ID: one of its running tasks")
	tty := flag.Bool("tty", true, "run the command with a TTY")
	user := flag.String("user", "", "the user in the container: its own when it's empty")
	workdir := flag.String("workdir", "", "the directory in the container: its own when it's empty")
	flag.Parse()
	if *tokenFile == "" || *project == "" || (*task == "") == (*service == "") {
		flag.Usage()
		return 2, errors.New("--token-file, --project, and one of --task and --service are required")
	}
	tok, err := os.ReadFile(*tokenFile)
	if err != nil {
		return 1, err
	}
	u, err := url.Parse(*base)
	if err != nil {
		return 1, err
	}
	u.Scheme = strings.Replace(u.Scheme, "http", "ws", 1)
	path := "/tasks/" + url.PathEscape(*task)
	if *service != "" {
		path = "/services/" + url.PathEscape(*service)
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/api/v1/projects/" + url.PathEscape(*project) + path + "/session"

	ctx := context.Background()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: h, Subprotocols: []string{subprotocol}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return 1, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		return 1, err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)

	fd := int(os.Stdin.Fd()) //nolint:gosec // G115: a file descriptor.
	raw := *tty && term.IsTerminal(fd)
	cols, rows := 80, 24
	if w, hgt, err := term.GetSize(int(os.Stdout.Fd())); err == nil { //nolint:gosec // G115: a file descriptor.
		cols, rows = w, hgt
	}
	open := map[string]any{"type": "open", "tty": *tty, "cols": cols, "rows": rows, "user": *user, "workdir": *workdir}
	if args := flag.Args(); len(args) > 0 {
		open["command"] = args
	}
	if err := writeJSON(ctx, conn, open); err != nil {
		return 1, err
	}
	if raw {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return 1, err
		}
		defer func() { _ = term.Restore(fd, old) }()
		stop := watchSize(func() {
			if w, hgt, err := term.GetSize(int(os.Stdout.Fd())); err == nil { //nolint:gosec // G115: a file descriptor.
				_ = writeJSON(ctx, conn, map[string]any{"type": "resize", "cols": w, "rows": hgt})
			}
		})
		defer stop()
	}
	go sendStdin(ctx, conn)
	return receive(ctx, conn)
}

// sendStdin sends stdin, then its end.
func sendStdin(ctx context.Context, conn *websocket.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			if conn.Write(ctx, websocket.MessageBinary, append([]byte{0}, buf[:n]...)) != nil {
				return
			}
		}
		if err != nil {
			_ = writeJSON(ctx, conn, map[string]any{"type": "eof"})
			return
		}
	}
}

// receive writes the output, until the end, and returns the exit code.
func receive(ctx context.Context, conn *websocket.Conn) (int, error) {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return 1, fmt.Errorf("the session ended without its end: %w", err)
		}
		if typ == websocket.MessageBinary {
			if len(data) > 0 && data[0] == 2 {
				_, _ = os.Stderr.Write(data[1:])
			} else if len(data) > 0 {
				_, _ = os.Stdout.Write(data[1:])
			}
			continue
		}
		var m struct {
			Type     string `json:"type"`
			Reason   string `json:"reason"`
			ExitCode *int   `json:"exit_code"`
			Error    *struct {
				Code, Message string
			} `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil || m.Type != "end" {
			continue
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
		if m.Reason == "exited" && m.ExitCode != nil {
			return *m.ExitCode, nil
		}
		if m.Error != nil {
			return 1, fmt.Errorf("the session ended: %s: %s: %s", m.Reason, m.Error.Code, m.Error.Message)
		}
		return 1, fmt.Errorf("the session ended: %s", m.Reason)
	}
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, b)
}
