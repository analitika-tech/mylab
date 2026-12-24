package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/ansible"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/store"
)

// A mistake on the command line is a usage error, before anything else: an
// install needs exact versions.
func TestAnsibleUsage(t *testing.T) {
	for _, tt := range []struct{ args, want string }{
		{"ansible", "mylab-master ansible: no command given"},
		{"ansible list extra", `mylab-master ansible list: unexpected argument "extra"`},
		{"ansible sync extra", `mylab-master ansible sync: unexpected argument "extra"`},
		{"ansible collection install", "mylab-master ansible collection install: name what to change"},
		{"ansible collection install community.proxmox",
			`mylab-master ansible collection install: "community.proxmox" has no exact version: give one, such as community.proxmox:2.1.0`},
		{"ansible collection install community.proxmox:>=2.0.0", "has no exact version"},
		{"ansible collection install a.b:1.0.0 a.b:2.0.0", "a.b is given twice"},
		{"ansible collection remove a.b:1.0.0", `"a.b:1.0.0" isn't a collection's name, such as community.proxmox`},
		{"ansible python install proxmoxer",
			`mylab-master ansible python install: "proxmoxer" has no exact version: give one, such as proxmoxer==2.3.0`},
		{"ansible python install proxmoxer==2.*", "has no exact version"},
		{"ansible python install ./proxmoxer==2.3.0", "isn't a Python package's name"},
		{"ansible python remove Foo_bar foo-bar", "foo-bar is given twice"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), strings.Fields(tt.args), environment{stdout: &stdout, stderr: &stderr, lookup: noEnv})
		if code != exitUsage || stdout.Len() > 0 || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%s = %d, %q; want %d, with %q", tt.args, code, stderr.String(), exitUsage, tt.want)
		}
	}
}

// ansibleEvents returns the ansible.* events of the database in dir, oldest
// first, each as a line.
func ansibleEvents(t *testing.T, dir string) []string {
	t.Helper()
	db, err := store.OpenExisting(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	es, err := audit.NewRecorder(db).List(t.Context(), audit.Filter{ActionPrefix: "ansible."}, "", 100)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range slices.Backward(es) {
		lines = append(lines, fmt.Sprintf("%s by %s: %s", e.Action, e.Actor.Type, e.Details))
	}
	return lines
}

// A change goes live as it's recorded in the audit log, with the names and
// the versions, or neither happens.
func TestAnsibleChange(t *testing.T) {
	vars := devVars(t)
	var stdout, stderr bytes.Buffer
	env := environment{stdout: &stdout, stderr: &stderr, lookup: func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}}
	if code := run(t.Context(), []string{"migrate", "up"}, env); code != exitOK {
		t.Fatalf("migrate up = %d %s", code, stderr.String())
	}
	stdout.Reset()
	changes := []ansible.Change{
		{
			Kind: ansible.Collections, Packages: []ansible.Package{{Name: "community.token", Version: "2.1.0"}},
			Dependencies: []ansible.Package{{Name: "cloud.common", Version: "1.0.0"}},
		},
		{Kind: ansible.Python, Removed: true, Packages: []ansible.Package{{Name: "secrets", Version: "2.3.0"}}},
	}
	live := false
	change := func(swapErr error) error {
		return changeAnsible(t.Context(), env, func(_ context.Context, o ansible.Options) ([]ansible.Change, error) {
			if o.Keep <= 0 {
				t.Errorf("what's replaced is kept for %v, want longer than a run", o.Keep)
			}
			err := o.Commit(changes, func() error {
				live = swapErr == nil
				return swapErr
			})
			if err != nil {
				return nil, err
			}
			return changes, nil
		})
	}
	failed := errors.New("no space left")
	if err := change(failed); !errors.Is(err, failed) || live || stdout.Len() > 0 {
		t.Errorf("a change that can't go live = %v, with the output %q", err, stdout.String())
	}
	if events := ansibleEvents(t, vars["MYLAB_DATA_DIR"]); len(events) > 0 {
		t.Errorf("a change that can't go live recorded %q", events)
	}
	if err := change(nil); err != nil || !live {
		t.Fatalf("a change = %v, live %t", err, live)
	}
	want := "installed community.token:2.1.0\ninstalled cloud.common:1.0.0, a dependency\nremoved secrets==2.3.0\n"
	if stdout.String() != want {
		t.Errorf("the output is %q, want %q", stdout.String(), want)
	}
	wantEvents := []string{
		`ansible.collection_installed by system: {"collections":["community.token:2.1.0"],"dependencies":["cloud.common:1.0.0"]}`,
		`ansible.python_removed by system: {"dependencies":[],"packages":["secrets==2.3.0"]}`,
	}
	if events := ansibleEvents(t, vars["MYLAB_DATA_DIR"]); !slices.Equal(events, wantEvents) {
		t.Errorf("the events are %q, want %q", events, wantEvents)
	}
}

func TestAnsibleList(t *testing.T) {
	var b bytes.Buffer
	listed := func(name, version string, installed, requested bool, other string) ansible.Listed {
		return ansible.Listed{
			Package: ansible.Package{Name: name, Version: version}, Installed: installed, Requested: requested, Other: other,
		}
	}
	err := printListing(&b, ansible.Listing{
		PythonVersion: "3.13",
		Collections: []ansible.Listed{
			listed("ansible.posix", "2.2.2", false, false, ""),
			listed("cloud.common", "1.0.0", true, false, ""),
			listed("community.general", "14.0.1", false, false, "15.0.0"),
			listed("community.general", "15.0.0", true, true, "14.0.1"),
		},
		Python: []ansible.Listed{
			listed("jinja2", "3.1.6", false, false, "3.1.5"),
			listed("jinja2", "3.1.5", true, true, "3.1.6"),
		},
	})
	want := `COLLECTION         VERSION  FROM
ansible.posix      2.2.2    image
cloud.common       1.0.0    installed, a dependency
community.general  14.0.1   image, replaced by 15.0.0
community.general  15.0.0   installed, replaces the image's 14.0.1

PYTHON 3.13 PACKAGE  VERSION  FROM
jinja2               3.1.6    image
jinja2               3.1.5    installed, not used: the image's 3.1.6 wins
`
	if err != nil || b.String() != want {
		t.Errorf("the list is\n%s%v\nwant\n%s", b.String(), err, want)
	}
}
