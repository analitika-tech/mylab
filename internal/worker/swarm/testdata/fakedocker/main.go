// Command fakedocker is a fake docker CLI for the deploy tests. It reads
// its script, fake.json, next to itself: docker version prints the
// script's version; anything else records its arguments, environment, stdin,
// PID and $DOCKER_CONFIG/config.json in the script's directory, updates
// the script's services through the engine of $DOCKER_HOST, as docker stack
// deploy does (DEP-08), prints the script's output, alternating stdout and
// stderr, writes a done marker, and exits with the script's code, or hangs,
// ignoring SIGTERM when told to.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type script struct {
	Version    string    `json:"version"`
	Record     string    `json:"record"`
	Lines      []string  `json:"lines"`
	Bulk       int       `json:"bulk"`
	Exit       int       `json:"exit"`
	Hang       bool      `json:"hang"`
	IgnoreTerm bool      `json:"ignore_term"`
	Updates    []updates `json:"updates"`
}

// updates is a service's update: its spec's task template changed, unless
// same, and with the configs and secrets, by name, when they're given.
type updates struct {
	ID      string   `json:"id"`
	Same    bool     `json:"same"`
	Configs []string `json:"configs"`
	Secrets []string `json:"secrets"`
}

// update updates the service through the engine's API: it inspects it, and
// sends its spec back, changed as u says.
func update(u updates) error {
	base := "http://" + strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "tcp://")
	call := func(method, path string, body []byte, v any) error {
		req, err := http.NewRequestWithContext(context.Background(), method, base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s %s: %s", method, path, res.Status)
		}
		return json.NewDecoder(res.Body).Decode(v)
	}
	var svc struct {
		Version struct{ Index int }
		Spec    map[string]any
	}
	if err := call(http.MethodGet, "/services/"+u.ID, nil, &svc); err != nil {
		return err
	}
	tt, _ := svc.Spec["TaskTemplate"].(map[string]any)
	cs, _ := tt["ContainerSpec"].(map[string]any)
	if !u.Same {
		n, _ := tt["ForceUpdate"].(float64)
		tt["ForceUpdate"] = n + 1
	}
	refs := func(kind string, names []string) []any {
		out := []any{}
		for _, n := range names {
			out = append(out, map[string]any{kind + "Name": n, kind + "ID": n,
				"File": map[string]any{"Name": "/" + n, "UID": "0", "GID": "0", "Mode": 292}})
		}
		return out
	}
	if u.Configs != nil {
		cs["Configs"] = refs("Config", u.Configs)
	}
	if u.Secrets != nil {
		cs["Secrets"] = refs("Secret", u.Secrets)
	}
	body, err := json.Marshal(svc.Spec)
	if err != nil {
		return err
	}
	var res map[string]any
	return call(http.MethodPost, fmt.Sprintf("/services/%s/update?version=%d", u.ID, svc.Version.Index), body, &res)
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(90)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "fake.json"))
	if err != nil {
		os.Exit(91)
	}
	var s script
	if err := json.Unmarshal(b, &s); err != nil {
		os.Exit(92)
	}
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(s.Version)
		return
	}
	if s.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	stdin, _ := io.ReadAll(os.Stdin)
	record := func(name string, v any) {
		data, _ := json.Marshal(v)
		_ = os.WriteFile(filepath.Join(s.Record, name), data, 0o600)
	}
	record("args.json", os.Args[1:])
	record("env.json", os.Environ())
	record("stdin.json", string(stdin))
	record("pid.json", os.Getpid())
	type registryConfig struct {
		Mode    string `json:"mode"`
		Content string `json:"content"`
	}
	if fi, err := os.Stat(filepath.Join(os.Getenv("DOCKER_CONFIG"), "config.json")); err == nil {
		content, _ := os.ReadFile(filepath.Join(os.Getenv("DOCKER_CONFIG"), "config.json"))
		record("config.json", registryConfig{Mode: fi.Mode().Perm().String(), Content: string(content)})
	}
	for _, u := range s.Updates {
		if err := update(u); err != nil {
			fmt.Fprintln(os.Stderr, "the fake's update:", err)
			os.Exit(93)
		}
	}
	for i, l := range s.Lines {
		if i%2 == 0 {
			fmt.Fprintln(os.Stdout, l)
		} else {
			fmt.Fprintln(os.Stderr, l)
		}
	}
	if s.Bulk > 0 {
		line := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n")
		for i := 0; i < s.Bulk; i += len(line) {
			_, _ = os.Stdout.Write(line)
		}
	}
	record("done.json", true)
	for s.Hang {
		time.Sleep(time.Second)
	}
	os.Exit(s.Exit)
}
