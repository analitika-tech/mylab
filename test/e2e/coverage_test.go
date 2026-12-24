//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

// coverageFile is test/e2e/coverage.yaml: every labctl command, by its full
// name, and every operation of the API, by its ID, with the step that covers
// it.
type coverageFile struct {
	Commands   map[string]coverageEntry `yaml:"commands"`
	Operations map[string]coverageEntry `yaml:"operations"`
}

// coverageEntry says how a command or an operation is covered. A command's is
// the scalar todo, or a map with step, excluded or blocked. An operation's is
// a map with its method and path, and todo: true, step, excluded or blocked,
// and with a step, the status that the step expects of it.
type coverageEntry struct {
	Method   string `yaml:"method,omitempty"`
	Path     string `yaml:"path,omitempty"`
	Step     string `yaml:"step,omitempty"`
	Status   int    `yaml:"status,omitempty"`
	Excluded string `yaml:"excluded,omitempty"`
	Blocked  string `yaml:"blocked,omitempty"`
	Todo     bool   `yaml:"todo,omitempty"`
}

func (e *coverageEntry) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != "todo" {
			return fmt.Errorf("line %d: %q: want todo, or a map with step, excluded or blocked", n.Line, n.Value)
		}
		e.Todo = true
		return nil
	}
	type plain coverageEntry
	return n.Decode((*plain)(e))
}

// kind says which of todo, step, excluded and blocked an entry is, or what's
// wrong with it.
func (e coverageEntry) kind(op bool) (string, error) {
	n := 0
	k := ""
	for name, set := range map[string]bool{"todo": e.Todo, "step": e.Step != "", "excluded": e.Excluded != "", "blocked": e.Blocked != ""} {
		if set {
			n++
			k = name
		}
	}
	switch {
	case n != 1:
		return "", errors.New("want exactly one of todo, step, excluded and blocked")
	case k == "step" && !slices.ContainsFunc(areas, func(a area) bool { return a.name == e.Step }):
		return "", fmt.Errorf("step %q isn't an area of the scenario", e.Step)
	case op && k == "step" && e.Status == 0:
		return "", errors.New("a covered operation needs the status that its step expects")
	case !op && (e.Status != 0 || e.Method != "" || e.Path != ""):
		return "", errors.New("a command has no status, method or path")
	}
	return k, nil
}

func loadCoverage(t *testing.T) coverageFile {
	t.Helper()
	b, err := os.ReadFile("coverage.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var f coverageFile
	if err := yaml.Unmarshal(b, &f); err != nil {
		t.Fatalf("coverage.yaml: %v", err)
	}
	return f
}

// ---- what the list must hold

// labctlCommands walks labctl's help: the full name of every command that
// runs, such as "labctl server create". help runs labctl with the
// arguments, and returns its output.
func labctlCommands(help func(args ...string) (string, error)) ([]string, error) {
	var out []string
	var walk func(path []string) error
	walk = func(path []string) error {
		text, err := help(append(slices.Clone(path), "-h")...)
		if err != nil {
			return fmt.Errorf("labctl %s -h: %w", strings.Join(path, " "), err)
		}
		var subs []string
		in := false
		sc := bufio.NewScanner(strings.NewReader(text))
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "Commands:":
				in = true
			case in && strings.HasPrefix(line, "  ") && len(strings.Fields(line)) > 0:
				subs = append(subs, strings.Fields(line)[0])
			case in && strings.TrimSpace(line) == "":
				in = false
			}
		}
		if len(subs) == 0 {
			out = append(out, "labctl "+strings.Join(path, " "))
			return nil
		}
		for _, sub := range subs {
			if err := walk(append(slices.Clone(path), sub)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(nil); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// operation is an operation of the OpenAPI document.
type operation struct {
	ID, Method, Path string
	// Permission is its x-permission.
	Permission string
	// RestOfPath is its x-rest-of-path: the parameter that ends its path
	// and takes the rest of a request's, slashes and all, or "".
	RestOfPath string
}

// operations reads the operations of an OpenAPI document.
func operations(doc []byte) ([]operation, error) {
	var d struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, err
	}
	var ops []operation
	for path, methods := range d.Paths {
		for method, raw := range methods {
			switch method {
			case "get", "put", "post", "delete", "patch", "head", "options":
			default:
				continue
			}
			var o struct {
				ID         string `json:"operationId"`
				Permission string `json:"x-permission"`
				RestOfPath string `json:"x-rest-of-path"`
			}
			if err := json.Unmarshal(raw, &o); err != nil {
				return nil, err
			}
			ops = append(ops, operation{ID: o.ID, Method: strings.ToUpper(method), Path: path, Permission: o.Permission, RestOfPath: o.RestOfPath})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
	return ops, nil
}

// checkList compares the file with the commands and the operations, and
// returns what's wrong, each with the line to add or remove.
func checkList(f coverageFile, commands []string, ops []operation) []string {
	var problems []string
	for _, c := range commands {
		if _, ok := f.Commands[c]; !ok {
			problems = append(problems, fmt.Sprintf("labctl has the command %q, which coverage.yaml doesn't list: add\n  %s: todo", c, c))
		}
	}
	for c := range f.Commands {
		if !slices.Contains(commands, c) {
			problems = append(problems, fmt.Sprintf("coverage.yaml lists the command %q, which labctl doesn't have", c))
		}
	}
	byID := map[string]operation{}
	for _, o := range ops {
		byID[o.ID] = o
		e, ok := f.Operations[o.ID]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("the API has the operation %s (%s %s), which coverage.yaml doesn't list: add\n  %s: {method: %s, path: %q, todo: true}",
				o.ID, o.Method, o.Path, o.ID, o.Method, o.Path))
		case e.Method != o.Method || e.Path != o.Path:
			problems = append(problems, fmt.Sprintf("coverage.yaml has %s as %s %s, which the API has as %s %s", o.ID, e.Method, e.Path, o.Method, o.Path))
		}
	}
	for id := range f.Operations {
		if _, ok := byID[id]; !ok {
			problems = append(problems, fmt.Sprintf("coverage.yaml lists the operation %s, which the API doesn't have", id))
		}
	}
	for name, e := range f.Commands {
		if _, err := e.kind(false); err != nil {
			problems = append(problems, fmt.Sprintf("coverage.yaml: %s: %v", name, err))
		}
	}
	for id, e := range f.Operations {
		if _, err := e.kind(true); err != nil {
			problems = append(problems, fmt.Sprintf("coverage.yaml: %s: %v", id, err))
		}
	}
	sort.Strings(problems)
	return problems
}

// TestCoverageList is the list half of the coverage step, which make
// e2e-coverage, and so make check, runs without the environment:
// coverage.yaml lists exactly the commands of E2E_LABCTL, the labctl that
// make build builds, and the operations of api/openapi.json.
func TestCoverageList(t *testing.T) {
	labctl := os.Getenv("E2E_LABCTL")
	if labctl == "" {
		t.Fatal("E2E_LABCTL isn't set: run make e2e-coverage")
	}
	if !filepath.IsAbs(labctl) {
		labctl = filepath.Join("..", "..", labctl)
	}
	commands, err := labctlCommands(func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, labctl, args...) //nolint:gosec // G204: the labctl that make build built.
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	ops, err := operations(doc)
	if err != nil {
		t.Fatalf("api/openapi.json: %v", err)
	}
	f := loadCoverage(t)
	for _, p := range checkList(f, commands, ops) {
		t.Error(p)
	}
	todo, blocked := 0, 0
	for _, e := range f.Commands {
		todo += btoi(e.Todo)
		blocked += btoi(e.Blocked != "")
	}
	for _, e := range f.Operations {
		todo += btoi(e.Todo)
		blocked += btoi(e.Blocked != "")
	}
	t.Logf("coverage.yaml lists %d commands and %d operations: %d todo, %d blocked", len(commands), len(ops), todo, blocked)
}

// The matcher finds a request's operation: the most specific template, and
// for an operation with x-rest-of-path, a path of any depth below it.
func TestCoverageMatcher(t *testing.T) {
	ops := []operation{
		{ID: "get-project", Method: "GET", Path: "/api/v1/projects/{project_id}"},
		{ID: "list-servers", Method: "GET", Path: "/api/v1/projects/{project_id}/servers"},
		{ID: "list-docs-versions", Method: "GET", Path: "/api/v1/docs/versions"},
		{ID: "get-docs-nav", Method: "GET", Path: "/api/v1/docs/{version}/nav"},
		{ID: "get-docs-file", Method: "GET", Path: "/api/v1/docs/{version}/files/{path}", RestOfPath: "path"},
	}
	m := newMatcher(ops)
	for uri, want := range map[string]string{
		"/api/v1/projects/p1":                              "get-project",
		"/api/v1/projects/p1/servers?limit=2":              "list-servers",
		"/api/v1/projects/p1/servers/x":                    "",
		"/api/v1/docs/versions":                            "list-docs-versions",
		"/api/v1/docs/current/nav":                         "get-docs-nav",
		"/api/v1/docs/current/files/flow.svg":              "get-docs-file",
		"/api/v1/docs/current/files/images/none.png":       "get-docs-file",
		"/api/v1/docs/current/files/images%2Fnone.png?x=1": "get-docs-file",
		"/api/v1/docs/current/files":                       "",
	} {
		o, ok := m.match("GET", uri)
		if o.ID != want || ok != (want != "") {
			t.Errorf("%s: %q, %t, want %q", uri, o.ID, ok, want)
		}
	}
}

// A run's command is the longest command that its words start, at any
// depth: flags and their values aside, and its own arguments ignored.
func TestCoverageCommandOf(t *testing.T) {
	commands := []string{"labctl alert list", "labctl alert rule list", "labctl logs", "labctl project list"}
	for args, want := range map[string]string{
		"alert rule list -o json":                 "labctl alert rule list",
		"alert list --limit 1 --project p1":       "labctl alert list",
		"--project p1 alert rule list":            "labctl alert rule list",
		"logs deployment/ticker --namespace shop": "labctl logs",
		"--context lab -o json project list":      "labctl project list",
		"alert rule":                              "",
		"project delete e2e --confirm e2e":        "",
	} {
		if got := commandOf(commands, strings.Fields(args)); got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- matching Caddy's log to the operations

// template is an operation's path, split into segments, for matching.
type template struct {
	op       operation
	segments []string
}

// matcher finds the operation of a request, by its method and path: the
// most specific template that matches, a literal segment before a
// parameter at the first place where two differ.
type matcher []template

func newMatcher(ops []operation) matcher {
	var m matcher
	for _, o := range ops {
		m = append(m, template{op: o, segments: strings.Split(strings.Trim(o.Path, "/"), "/")})
	}
	isParam := func(s string) bool { return strings.HasPrefix(s, "{") }
	sort.SliceStable(m, func(i, j int) bool {
		a, b := m[i].segments, m[j].segments
		for k := 0; k < len(a) && k < len(b); k++ {
			if pa, pb := isParam(a[k]), isParam(b[k]); pa != pb {
				return !pa
			}
		}
		return len(a) > len(b)
	})
	return m
}

// match returns the operation of a request, or false. The last parameter of
// an operation with x-rest-of-path takes the rest of the path: one segment
// or more.
func (m matcher) match(method, uri string) (operation, bool) {
	path, _, _ := strings.Cut(uri, "?")
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for _, tpl := range m {
		n := len(tpl.segments)
		if tpl.op.Method != method || len(segs) != n && (tpl.op.RestOfPath == "" || len(segs) < n) {
			continue
		}
		ok := true
		for i, s := range tpl.segments {
			if !strings.HasPrefix(s, "{") && s != segs[i] {
				ok = false
				break
			}
		}
		if ok {
			return tpl.op, true
		}
	}
	return operation{}, false
}

// accessLine is a line of Caddy's JSON access log.
type accessLine struct {
	Status  int `json:"status"`
	Request struct {
		Method string `json:"method"`
		URI    string `json:"uri"`
	} `json:"request"`
}

// ---- the coverage step

// areaCoverage is the scenario's last area: coverage.yaml lists exactly the
// commands of the labctl under test and the operations of the master under
// test, has no todo, and every covered command ran in its step, and exited
// as the step expected, and every covered operation was answered with its
// status, as Caddy's access log shows.
func areaCoverage(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	commands, err := labctlCommands(func(args ...string) (string, error) {
		out, _, code := s.shCode(t, "client", append([]string{"labctl"}, args...)...)
		if code != 0 {
			return out, fmt.Errorf("exit %d", code)
		}
		return out, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	doc := s.api(t, apiCall{user: admin, method: "GET", path: "/api/v1/openapi.json", want: 200}).body
	ops, err := operations(doc)
	if err != nil {
		t.Fatal(err)
	}
	f := loadCoverage(t)
	for _, p := range checkList(f, commands, ops) {
		t.Error(p)
	}

	// What labctl did, by command and step.
	ran := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(s.cfg.out, "labctl.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.SplitSeq(bytes.TrimSpace(b), []byte("\n")) {
		var r labctlRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("labctl.jsonl: %v", err)
		}
		if r.OK {
			if c := commandOf(commands, r.Args); c != "" {
				ran[r.Step+" "+c] = true
			}
		}
	}

	// What the API answered, by operation and status.
	log := s.sh(t, "caddy", "cat", "/var/log/caddy/access.log")
	if err := os.WriteFile(filepath.Join(s.cfg.out, "caddy-access.log"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newMatcher(ops)
	answered := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(log), "\n") {
		var l accessLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("Caddy's access log: %v: %s", err, line)
		}
		if o, ok := m.match(l.Request.Method, l.Request.URI); ok {
			answered[fmt.Sprintf("%s %d", o.ID, l.Status)] = true
		}
	}

	var todo, blocked, excluded []string
	for _, c := range commands {
		e := f.Commands[c]
		switch {
		case e.Todo:
			todo = append(todo, c)
		case e.Blocked != "":
			blocked = append(blocked, fmt.Sprintf("%s: %s", c, e.Blocked))
		case e.Excluded != "":
			excluded = append(excluded, c)
		case e.Step != "" && !ran[e.Step+" "+c]:
			t.Errorf("%s: coverage.yaml says that %s covers it, where it never ran and exited as the step expected", c, e.Step)
		}
	}
	for _, o := range ops {
		e := f.Operations[o.ID]
		switch {
		case e.Todo:
			todo = append(todo, o.ID)
		case e.Blocked != "":
			blocked = append(blocked, fmt.Sprintf("%s: %s", o.ID, e.Blocked))
		case e.Excluded != "":
			excluded = append(excluded, o.ID)
		case e.Step != "" && !answered[fmt.Sprintf("%s %d", o.ID, e.Status)]:
			t.Errorf("%s (%s %s): coverage.yaml says that %s covers it, but Caddy's log has no answer %d to it", o.ID, o.Method, o.Path, e.Step, e.Status)
		}
	}
	t.Logf("%d commands and %d operations: %d excluded, %d blocked, %d todo", len(commands), len(ops), len(excluded), len(blocked), len(todo))
	for _, b := range blocked {
		t.Logf("blocked: %s", b)
	}
	if len(todo) > 0 {
		t.Errorf("%d commands and operations have no test yet (todo): %s", len(todo), strings.Join(todo, ", "))
	}
}

// commandOf returns the labctl command that args run: the longest command
// whose words start the arguments that aren't flags. It reads as many
// words as the deepest command has, such as labctl alert rule list's 3.
func commandOf(commands []string, args []string) string {
	depth := 0
	for _, c := range commands {
		depth = max(depth, len(strings.Fields(c))-1)
	}
	var words []string
	for i := 0; i < len(args) && len(words) < depth; i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			switch a {
			case "--context", "--project", "--output", "-o":
				i++
			}
			continue
		}
		words = append(words, a)
	}
	for n := len(words); n > 0; n-- {
		c := "labctl " + strings.Join(words[:n], " ")
		if slices.Contains(commands, c) {
			return c
		}
	}
	return ""
}
