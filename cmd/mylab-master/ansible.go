package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ansible"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/config"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

func ansibleCommand() *command {
	return &command{
		name:    "ansible",
		args:    "<command>",
		summary: "Manage the Ansible collections and Python packages of playbook runs.",
		doc: `Manage the Ansible collections and the Python packages that playbook runs can
use besides the image's (DESIGN §6.7), such as those of a provider on which
playbooks create VMs. They're kept in the volume /var/lib/mylab-ansible, and
outlive the container.

A collection is code that runs in the playbook runs of every project that uses
it: install only what you trust. The commands can run while the master serves:
a run uses what was installed when it started.`,
		commands: []*command{
			{
				name:    "list",
				summary: "List the collections and the Python packages, the image's and the installed ones.",
				run: func(_ context.Context, env environment, args []string) error {
					if err := noArgs(args); err != nil {
						return err
					}
					return listAnsible(env.stdout)
				},
			},
			ansibleKindCommand(ansible.Collections, "collection", "collections", "Galaxy", "<namespace.name:version>...",
				"<namespace.name>...", "An installed collection wins over the image's of the same name."),
			ansibleKindCommand(ansible.Python, "python", "Python packages", "PyPI", "<name==version>...", "<name>...",
				"The image's packages win over installed ones of the same name, so that\nnone can break Ansible. Only wheels are "+
					"installed, never source packages."),
			{
				name:    "sync",
				summary: "Install everything that was asked for again.",
				doc: `Install every collection and Python package that was asked for again, at the
same versions, such as after an upgrade to an image with another version of
Python. When it fails, nothing changes.`,
				run: func(ctx context.Context, env environment, args []string) error {
					if err := noArgs(args); err != nil {
						return err
					}
					return changeAnsible(ctx, env, ansible.New().Sync)
				},
			},
		},
	}
}

// ansibleKindCommand returns the command called name, which installs and
// removes what: the packages of the kind, from source.
func ansibleKindCommand(k ansible.Kind, name, what, source, installArgs, removeArgs, note string) *command {
	return &command{
		name:    name,
		args:    "<command>",
		summary: "Install or remove " + what + ".",
		commands: []*command{
			{
				name:    "install",
				args:    installArgs,
				summary: "Install " + what + " from " + source + ", with their dependencies.",
				doc: "Install " + what + " from " + source + ", with their dependencies. Each needs an exact\n" +
					"version, so that \"ansible sync\" gives the same later. One that's installed\n" +
					"already is replaced. When it fails, nothing changes.\n\n" + note,
				run: func(ctx context.Context, env environment, args []string) error {
					ps, err := parseEach(args, k.Parse, func(p ansible.Package) string { return p.Name })
					if err != nil {
						return err
					}
					return changeAnsible(ctx, env, func(ctx context.Context, o ansible.Options) ([]ansible.Change, error) {
						return ansible.New().Install(ctx, k, ps, o)
					})
				},
			},
			{
				name:    "remove",
				args:    removeArgs,
				summary: "Remove installed " + what + ", and the dependencies that nothing else needs.",
				run: func(ctx context.Context, env environment, args []string) error {
					names, err := parseEach(args, k.ParseName, func(name string) string { return name })
					if err != nil {
						return err
					}
					return changeAnsible(ctx, env, func(ctx context.Context, o ansible.Options) ([]ansible.Change, error) {
						return ansible.New().Remove(ctx, k, names, o)
					})
				},
			},
		},
	}
}

// parseEach parses the arguments, of which there must be one at least, and
// none twice, by what name returns. A mistake is a usage error.
func parseEach[T any](args []string, parse func(string) (T, error), name func(T) string) ([]T, error) {
	if len(args) == 0 {
		return nil, usagef("name what to change")
	}
	parsed := make([]T, len(args))
	var names []string
	for i, arg := range args {
		var err error
		if parsed[i], err = parse(arg); err != nil {
			return nil, usagef("%v", err)
		}
		if n := name(parsed[i]); slices.Contains(names, n) {
			return nil, usagef("%s is given twice", n)
		}
		names = append(names, name(parsed[i]))
	}
	return parsed, nil
}

// replacedMargin is how much longer than the longest run a replaced
// generation is kept: a run's end takes time too.
const replacedMargin = time.Hour

// changeAnsible makes a change of what's installed with change, records it in
// the audit log, as the master's, and prints it.
func changeAnsible(ctx context.Context, env environment,
	change func(context.Context, ansible.Options) ([]ansible.Change, error),
) error {
	cfg, warnings, err := config.Load(env.lookup)
	if err != nil {
		return err
	}
	wipeSecrets(cfg)
	return useDatabase(ctx, env, cfg.DataDir, warnings, store.OpenExisting, func(ctx context.Context, db *store.DB) error {
		if err := db.Ready(ctx); err != nil {
			return fmt.Errorf("%w; run mylab-master migrate up first", err)
		}
		recorder := audit.NewRecorder(db)
		changes, err := change(ctx, ansible.Options{
			Keep: cfg.RunMaxDuration + replacedMargin,
			Commit: func(changes []ansible.Change, swap func() error) error {
				return db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
					for _, c := range changes {
						if err := recorder.Record(ctx, q, ansibleEvent(c)); err != nil {
							return err
						}
					}
					// Last, so that it's undone only when the commit
					// fails. It renames a link, which takes no time.
					return swap()
				})
			},
		})
		for _, c := range changes {
			if err := printChange(env.stdout, c); err != nil {
				return err
			}
		}
		if errors.Is(err, context.Canceled) {
			return errors.New("interrupted: nothing changed")
		}
		return err
	})
}

// ansibleEvent returns the audit event of the change, with the names and the
// versions. They're values, never keys: a package's name may well hold a word
// that no key of an event may, such as token.
func ansibleEvent(c ansible.Change) audit.Event {
	actions := map[bool]audit.Action{false: audit.AnsibleCollectionInstalled, true: audit.AnsibleCollectionRemoved}
	key := "collections"
	if c.Kind == ansible.Python {
		actions = map[bool]audit.Action{false: audit.AnsiblePythonInstalled, true: audit.AnsiblePythonRemoved}
		key = "packages"
	}
	return audit.Event{
		Action: actions[c.Removed],
		Actor:  audit.System,
		Details: audit.Details{
			key: c.Kind.Formats(c.Packages), "dependencies": c.Kind.Formats(c.Dependencies),
		},
	}
}

// printChange writes what the change changed to w, a package a line.
func printChange(w io.Writer, c ansible.Change) error {
	verb := "installed"
	if c.Removed {
		verb = "removed"
	}
	var b strings.Builder
	for _, p := range c.Packages {
		fmt.Fprintf(&b, "%s %s\n", verb, c.Kind.Format(p))
	}
	for _, p := range c.Dependencies {
		fmt.Fprintf(&b, "%s %s, a dependency\n", verb, c.Kind.Format(p))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// listAnsible runs ansible list.
func listAnsible(w io.Writer) error {
	l, err := ansible.New().List()
	if err != nil {
		return err
	}
	return printListing(w, l)
}

// printListing writes the tables of what runs can use to w.
func printListing(w io.Writer, l ansible.Listing) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	table := func(title string, ps []ansible.Listed, installed, image string) {
		_, _ = fmt.Fprintf(tw, "%s\tVERSION\tFROM\n", title)
		for _, p := range ps {
			from, beside := "image", image
			if p.Installed {
				from, beside = "installed", installed
				if !p.Requested {
					from = "installed, a dependency"
				}
			}
			if p.Other != "" && beside != "" {
				from += ", " + fmt.Sprintf(beside, p.Other)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, p.Version, from)
		}
	}
	table("COLLECTION", l.Collections, "replaces the image's %s", "replaced by %s")
	// A line without a tab ends the columns of the first table.
	_, _ = fmt.Fprintln(tw)
	table("PYTHON "+l.PythonVersion+" PACKAGE", l.Python, "not used: the image's %s wins", "")
	return tw.Flush()
}
