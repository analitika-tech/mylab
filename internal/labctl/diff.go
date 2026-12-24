package labctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

// exitChanges is stack diff's exit when a deploy would change something
// (DEP-09), so that CI can tell: 0 is nothing.
const exitChanges = 2

// preview is what labctl reads of a deploy's preview.
type preview struct {
	Services []struct {
		Name    string   `json:"name"`
		Action  string   `json:"action"`
		Restart string   `json:"restart"`
		Reasons []string `json:"reasons"`
		Changes []struct {
			Field  string   `json:"field"`
			Before []string `json:"before"`
			After  []string `json:"after"`
		} `json:"changes"`
		Image *struct {
			TagMoved bool    `json:"tag_moved"`
			Error    *string `json:"error"`
		} `json:"image"`
	} `json:"services"`
	Networks []previewObject `json:"networks"`
	Configs  []previewObject `json:"configs"`
	Secrets  []previewObject `json:"secrets"`
	Warnings []string        `json:"warnings"`
}

type previewObject struct {
	Name   string  `json:"name"`
	Action string  `json:"action"`
	Reason *string `json:"reason"`
}

// changes reports whether the deploy would change something: a service
// that isn't unchanged, or whose tasks would or may restart, or a network,
// a config or a secret that it would create or remove.
func (p preview) changes() bool {
	for _, s := range p.Services {
		if s.Action != "unchanged" || s.Restart != "no" {
			return true
		}
	}
	for _, objs := range [][]previewObject{p.Networks, p.Configs, p.Secrets} {
		for _, o := range objs {
			if o.Action != "keep" {
				return true
			}
		}
	}
	return false
}

// print prints the preview: a line per service, with its action and
// whether its tasks restart, then each change, and the objects and the
// warnings.
func (p preview) print(w io.Writer) error {
	var b strings.Builder
	for _, s := range p.Services {
		fmt.Fprintf(&b, "%s: %s, restart %s", plain(s.Name), s.Action, s.Restart)
		if len(s.Reasons) > 0 {
			fmt.Fprintf(&b, " (%s)", plain(strings.Join(s.Reasons, "; ")))
		}
		b.WriteString("\n")
		if s.Image != nil && s.Image.TagMoved {
			b.WriteString("  its image's tag names another digest now\n")
		}
		if s.Image != nil && s.Image.Error != nil {
			fmt.Fprintf(&b, "  its image's digest is unknown: %s\n", plain(*s.Image.Error))
		}
		for _, c := range s.Changes {
			fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(c.Field, "_", " "))
			gone, added := difference(c.Before, c.After), difference(c.After, c.Before)
			if len(gone) == 0 && len(added) == 0 {
				// The same items, in another order.
				b.WriteString("    (the order changes)\n")
				gone, added = c.Before, c.After
			}
			for _, item := range gone {
				fmt.Fprintf(&b, "    - %s\n", plain(item))
			}
			for _, item := range added {
				fmt.Fprintf(&b, "    + %s\n", plain(item))
			}
		}
	}
	for _, kind := range []struct {
		what string
		objs []previewObject
	}{{"network", p.Networks}, {"config", p.Configs}, {"secret", p.Secrets}} {
		for _, o := range kind.objs {
			fmt.Fprintf(&b, "%s %s: %s", kind.what, plain(o.Name), o.Action)
			if o.Reason != nil {
				fmt.Fprintf(&b, " (%s)", plain(*o.Reason))
			}
			b.WriteString("\n")
		}
	}
	for _, warning := range p.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", plain(warning))
	}
	if !p.changes() {
		b.WriteString("A deploy would change nothing.\n")
	}
	_, err := io.WriteString(w, mask(b.String()))
	return err
}

// difference returns the items of a that b lacks, as many times as a has
// them more often.
func difference(a, b []string) []string {
	rest := slices.Clone(b)
	var out []string
	for _, item := range a {
		if i := slices.Index(rest, item); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		out = append(out, item)
	}
	return out
}

// previewStack asks the master what a deploy of the stack with the ID
// would do, of its latest revision, or of content when it's set, prints
// it, and returns exitChanges when something would change.
func (a *app) previewStack(ctx context.Context, id string, content *string, file string) error {
	body := map[string]any{}
	if content != nil {
		body["content"] = *content
	}
	res, err := a.do(ctx, "preview-stack", map[string]string{"stack_id": id}, nil, body, "")
	if err != nil {
		if file != "" && a.fileProblem(sourceName(file), err) {
			return exitCode(exitFailed)
		}
		return err
	}
	var p preview
	if err := res.Decode(&p); err != nil {
		return err
	}
	done, err := a.printJSON(res.Body)
	if err != nil {
		return err
	}
	if !done {
		if err := p.print(a.Stdout); err != nil {
			return err
		}
	}
	if p.changes() {
		return exitCode(exitChanges)
	}
	return nil
}

func stackDiffCommand() *command {
	var file string
	return &command{
		name: "diff", args: "<stack>", nargs: 1, summary: "Preview what a deploy of a stack would do, and change nothing",
		ops: []string{"preview-stack"},
		doc: `It previews a deploy of the stack's latest revision, or of --file, which it
doesn't save: one line per service of the stack, and of the cluster's stack
of its name, with what the deploy would do to it, create, update, remove or
unchanged, and whether its tasks would restart, yes, no, or maybe where the
worker can't tell; then each change, before (-) and after (+), and the
networks, configs and secrets that it would create or remove. No value of a
variable or a secret is in it. It exits with 0 when a deploy would change
nothing, and 2 when it would change something.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "a Compose `file` to preview instead of the latest revision, or - for stdin")
			fs.StringVar(&file, "f", "", "the same as --file")
		},
		run: func(ctx context.Context, a *app, in call) error {
			id, err := a.resolve(ctx, "stack", in.args[0])
			if err != nil {
				return err
			}
			var content *string
			if file != "" {
				b, err := a.readFile(file)
				if err != nil {
					return err
				}
				content = new(string(b))
			}
			return a.previewStack(ctx, id, content, file)
		},
	}
}

// dryRun validates and previews the file as the stack's next revision, and
// saves nothing (DEP-09). A stack that the project doesn't have yet can't be
// previewed: the file is validated, and the note says how to preview it.
func (a *app) dryRun(ctx context.Context, stack, file string, content string) error {
	id, err := a.resolve(ctx, "stack", stack)
	if _, missing := errors.AsType[*notFoundError](err); missing {
		res, err := a.do(ctx, "validate-stack", nil, nil, map[string]any{"content": content, "stack_name": stack}, "")
		if err != nil {
			return err
		}
		var r report
		if err := res.Decode(&r); err != nil {
			return err
		}
		a.problems(sourceName(file), "warning: ", r.Warnings)
		a.problems(sourceName(file), "", r.Errors)
		if !r.Valid {
			return exitCode(exitFailed)
		}
		a.notef("The project has no stack %s, so the master can't preview a deploy of it: labctl stack apply saves it "+
			"without deploying it, and labctl stack diff %s then previews the deploy, of the services that the "+
			"cluster may already run under its name. Nothing was saved.", stack, stack)
		return exitCode(exitChanges)
	}
	if err != nil {
		return err
	}
	if err := a.previewStack(ctx, id, &content, file); err != nil {
		var ec exitCode
		if errors.As(err, &ec) && ec == exitCode(exitChanges) {
			a.notef("Nothing was saved.")
		}
		return err
	}
	a.notef("Nothing was saved.")
	return nil
}
