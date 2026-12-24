package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fake tools keep to what the package relies on: ansible-galaxy adds the
// collections that it's given, and those that they depend on, to the directory
// after -p, and pip fills the one after --target. What they install is in the
// index, a directory with a file for each package, named as Format writes it,
// which lists what it needs. They record how they're called, with their
// environment, in the log.
const (
	fakeGalaxy = `#!/bin/sh
{ echo "galaxy $*"; env; } >>"%[1]s/log"
while [ "$1" != -p ]; do shift; done
dir="$2/ansible_collections"; shift 2
while [ $# -gt 0 ]; do
	if [ ! -f "%[1]s/index/$1" ]; then echo "[ERROR]: Failed to resolve $1"; exit 1; fi
	name="${1%%%%:*}" version="${1#*:}"
	ns="${name%%%%.*}" short="${name#*.}"
	rm -rf "$dir/$ns/$short"; mkdir -p "$dir/$ns/$short" "$dir/$name-$version.info"
	deps=""
	for d in $(cat "%[1]s/index/$1"); do
		deps="$deps${deps:+, }\"${d%%%%:*}\": \">=${d#*:}\""
		[ -d "$dir/${d%%%%.*}/$(echo "${d%%%%:*}" | cut -d. -f2)" ] || set -- "$@" "$d"
	done
	echo "{\"collection_info\": {\"version\": \"$version\", \"dependencies\": {$deps}}}" >"$dir/$ns/$short/MANIFEST.json"
	chmod 600 "$dir/$ns/$short/MANIFEST.json"
	shift
done
`
	fakePython = `#!/bin/sh
{ echo "python $*" | head -1; env; } >>"%[1]s/log"
if [ "$1" = -c ]; then # prune.py: keeps what's asked for, and what starts with its name.
	dir="$3"; shift 3
	for d in "$dir"/*.dist-info; do
		keep=""; for n in "$@"; do case "$(basename "$d")" in "$n"-*) keep=1;; esac; done
		[ -n "$keep" ] || rm -rf "$d"
	done
	exit 0
fi
constraints=""
while [ "$1" != --target ]; do shift; done
dir="$2"; shift 2
if [ "$1" = --constraint ]; then constraints="$(cat "$2")"; shift 2; fi
mkdir -p "$dir/bin"; echo program >"$dir/bin/program"
while [ $# -gt 0 ]; do
	if [ ! -f "%[1]s/index/$1" ]; then
		echo "ERROR: No matching distribution found for $1"; exit 1
	fi
	mkdir -p "$dir/${1%%%%==*}-${1#*==}.dist-info"
	printf 'Metadata-Version: 2.4\nName: %%s\nVersion: %%s\n\nName: not this\n' "${1%%%%==*}" "${1#*==}" >"$dir/${1%%%%==*}-${1#*==}.dist-info/METADATA"
	for d in $(cat "%[1]s/index/$1"); do
		for c in $constraints; do [ "${c%%%%==*}" != "${d%%%%==*}" ] || d="$c"; done
		set -- "$@" "$d"
	done
	shift
done
`
)

// env is an installation with the fake tools, of an image with Python 3.13,
// and the collections ansible.posix:2.2.2 and community.general:14.0.1, and
// the Python package jinja2==3.1.6.
type env struct {
	t    *testing.T
	in   *Installation
	root string
	now  time.Time
	// committed are the changes that were committed.
	committed [][]Change
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root, now: time.Unix(1_800_000_000, 0)}
	e.in = &Installation{
		dir: filepath.Join(root, "volume"), venv: filepath.Join(root, "venv"),
		imageCollections: filepath.Join(root, "venv", "collections"), mountinfo: filepath.Join(root, "mountinfo"),
		now: func() time.Time { return e.now },
	}
	for _, dir := range []string{"index", "volume"} {
		e.mkdir(dir)
	}
	e.write("venv/bin/ansible-galaxy", fmt.Sprintf(fakeGalaxy, root), 0o755)
	e.write("venv/bin/python3", fmt.Sprintf(fakePython, root), 0o755)
	e.write("venv/lib/python3.13/site-packages/jinja2-3.1.6.dist-info/METADATA", "Name: Jinja2\nVersion: 3.1.6\n", 0o644)
	for name, version := range map[string]string{"ansible/posix": "2.2.2", "community/general": "14.0.1"} {
		e.write("venv/collections/ansible_collections/"+name+"/MANIFEST.json",
			`{"collection_info": {"version": "`+version+`", "dependencies": {}}}`, 0o644)
	}
	e.write("mountinfo", "22 1 0:21 / / rw - overlay overlay rw\n36 22 254:1 /v "+e.in.dir+" rw,relatime - ext4 /dev/vda1 rw\n", 0o644)
	e.index("community.proxmox:2.1.0")
	e.index("community.proxmox:2.2.0")
	e.index("cloud.one:1.0.0", "cloud.common:1.0.0")
	e.index("cloud.two:1.0.0", "cloud.common:1.0.0")
	e.index("cloud.common:1.0.0")
	e.index("community.general:15.0.0")
	e.index("proxmoxer==2.3.0")
	e.index("requests==2.34.2", "requests-dep==1")
	e.index("requests-dep==1")
	e.index("jinja2==3.1.5")
	return e
}

func (e *env) mkdir(path string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Join(e.root, path), 0o755); err != nil { //nolint:gosec // G301: a test's directory.
		e.t.Fatal(err)
	}
}

func (e *env) write(path, content string, mode fs.FileMode) {
	e.t.Helper()
	e.mkdir(filepath.Dir(path))
	if err := os.WriteFile(filepath.Join(e.root, path), []byte(content), mode); err != nil {
		e.t.Fatal(err)
	}
}

// index puts a package that needs the others into the tools' index.
func (e *env) index(pkg string, needs ...string) {
	e.t.Helper()
	e.write("index/"+pkg, strings.Join(needs, "\n"), 0o644)
}

// options returns the options of a change, which keeps what it replaces for
// an hour, and records what it commits.
func (e *env) options() Options {
	return Options{Keep: time.Hour, Commit: func(changes []Change, swap func() error) error {
		e.committed = append(e.committed, changes)
		return swap()
	}}
}

// parse returns the packages that the arguments name.
func (e *env) parse(k Kind, args []string) []Package {
	e.t.Helper()
	var ps []Package
	for _, arg := range args {
		p, err := k.Parse(arg)
		if err != nil {
			e.t.Fatal(err)
		}
		ps = append(ps, p)
	}
	return ps
}

func (e *env) install(k Kind, args ...string) error {
	e.t.Helper()
	_, err := e.in.Install(e.t.Context(), k, e.parse(k, args), e.options())
	return err
}

// must fails the test on an error.
func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

// installed returns what the operator installed, as list shows it: a
// dependency in parentheses.
func (e *env) installed() []string {
	e.t.Helper()
	l, err := e.in.List()
	e.must(err)
	s := []string{}
	for k, ps := range map[Kind][]Listed{Collections: l.Collections, Python: l.Python} {
		for _, p := range ps {
			switch {
			case p.Installed && p.Requested:
				s = append(s, k.Format(p.Package))
			case p.Installed:
				s = append(s, "("+k.Format(p.Package)+")")
			}
		}
	}
	slices.Sort(s)
	return s
}

func (e *env) checkInstalled(what string, want ...string) {
	e.t.Helper()
	slices.Sort(want)
	if got := e.installed(); !slices.Equal(got, want) {
		e.t.Errorf("%s: %q are installed, want %q", what, got, want)
	}
}

// checkTidy fails the test unless the volume holds what it should, and n
// generations: every file is readable to all, and writable to its owner only.
func (e *env) checkTidy(what string, n int) {
	e.t.Helper()
	entries, err := os.ReadDir(e.in.dir)
	e.must(err)
	var names []string
	for _, d := range entries {
		names = append(names, d.Name())
	}
	if want := []string{"current", "generations", "lock"}; n > 0 && !slices.Equal(names, want) {
		e.t.Errorf("%s: the volume holds %q, want %q", what, names, want)
	}
	gens, _ := filepath.Glob(filepath.Join(e.in.dir, "generations", "*"))
	if len(gens) != n {
		e.t.Errorf("%s: there are %d generations, want %d", what, len(gens), n)
	}
	for _, gen := range gens {
		err := filepath.WalkDir(gen, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := d.Info()
			if perm := fi.Mode().Perm(); err == nil && perm != 0o755 && (d.IsDir() || perm != 0o644) {
				e.t.Errorf("%s: %s has mode %o", what, path, perm)
			}
			return err
		})
		e.must(err)
	}
}

// The operator installs collections and Python packages with their
// dependencies, replaces them, and removes them, with the dependencies that
// nothing else needs.
func TestChanges(t *testing.T) {
	e := newEnv(t)
	e.checkInstalled("at first")
	e.must(e.install(Collections, "community.proxmox:2.1.0"))
	e.checkInstalled("a collection", "community.proxmox:2.1.0")
	e.must(e.install(Python, "Requests==2.34.2"))
	e.checkInstalled("a package", "community.proxmox:2.1.0", "requests==2.34.2", "(requests-dep==1)")
	e.must(e.install(Collections, "cloud.one:1.0.0", "cloud.two:1.0.0"))
	e.must(e.install(Collections, "community.proxmox:2.2.0"))
	e.must(e.install(Python, "proxmoxer==2.3.0"))
	all := []string{"community.proxmox:2.2.0", "cloud.one:1.0.0", "cloud.two:1.0.0", "(cloud.common:1.0.0)",
		"proxmoxer==2.3.0", "requests==2.34.2", "(requests-dep==1)"}
	e.checkInstalled("everything", all...)
	e.checkTidy("everything", 5)

	remove := func(k Kind, names ...string) error {
		_, err := e.in.Remove(t.Context(), k, names, e.options())
		return err
	}
	e.must(remove(Collections, "cloud.one"))
	e.checkInstalled("cloud.one removed, whose dependency cloud.two needs", "community.proxmox:2.2.0", "cloud.two:1.0.0",
		"(cloud.common:1.0.0)", "proxmoxer==2.3.0", "requests==2.34.2", "(requests-dep==1)")
	e.must(remove(Collections, "cloud.two"))
	e.must(remove(Python, "requests"))
	e.checkInstalled("cloud.two and requests removed", "community.proxmox:2.2.0", "proxmoxer==2.3.0")
	for _, dir := range []string{"cloud", "cloud.common-1.0.0.info", "community.proxmox-2.1.0.info"} {
		path := filepath.Join(e.in.dir, "current", "collections", "ansible_collections", dir)
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left: %v", path, err)
		}
	}
	want := [][]Change{
		{{Kind: Collections, Packages: []Package{{"community.proxmox", "2.1.0"}}}},
		{{Kind: Python, Packages: []Package{{"requests", "2.34.2"}}, Dependencies: []Package{{"requests-dep", "1"}}}},
		{{Kind: Collections, Packages: []Package{{"cloud.one", "1.0.0"}, {"cloud.two", "1.0.0"}},
			Dependencies: []Package{{"cloud.common", "1.0.0"}}}},
		{{Kind: Collections, Packages: []Package{{"community.proxmox", "2.2.0"}}}},
		{{Kind: Python, Packages: []Package{{"proxmoxer", "2.3.0"}}}},
		{{Kind: Collections, Removed: true, Packages: []Package{{"cloud.one", "1.0.0"}}}},
		{{Kind: Collections, Removed: true, Packages: []Package{{"cloud.two", "1.0.0"}},
			Dependencies: []Package{{"cloud.common", "1.0.0"}}}},
		{{Kind: Python, Removed: true, Packages: []Package{{"requests", "2.34.2"}}, Dependencies: []Package{{"requests-dep", "1"}}}},
	}
	if !reflect.DeepEqual(e.committed, want) {
		t.Errorf("the changes are\n%+v\nwant\n%+v", e.committed, want)
	}

	// What wasn't asked for can't be removed.
	for _, name := range []string{"ansible.posix", "cloud.common", "no.such"} {
		if err := remove(Collections, name); err == nil || !strings.Contains(err.Error(), name+" isn't among") {
			t.Errorf("removing %s = %v", name, err)
		}
	}
	e.checkInstalled("after the refused removals", "community.proxmox:2.2.0", "proxmoxer==2.3.0")
}

// The tools get none of the master's environment, and don't find the
// installed Python packages, which they'd import as the master's uid.
func TestToolsEnvironment(t *testing.T) {
	t.Setenv("MYLAB_KEK", "the KEK")
	e := newEnv(t)
	e.must(e.install(Collections, "community.proxmox:2.1.0"))
	e.must(e.install(Python, "requests==2.34.2"))
	_, err := e.in.Remove(t.Context(), Python, []string{"requests"}, e.options())
	e.must(err)
	b, err := os.ReadFile(filepath.Join(e.root, "log"))
	e.must(err)
	log := string(b)
	calls := strings.Count(log, "galaxy ") + strings.Count(log, "python ")
	if n := strings.Count("\n"+log, "\nMYLAB_ANSIBLE_DIR=\n"); calls == 0 || n != calls || strings.Contains(log, "MYLAB_KEK") {
		t.Errorf("of %d calls, %d have an empty MYLAB_ANSIBLE_DIR; they're:\n%s", calls, n, log)
	}
	for _, want := range []string{
		"galaxy collection install --force -p " + e.in.dir + "/staging/generation/collections community.proxmox:2.1.0\n",
		"python -m pip --isolated --no-input --disable-pip-version-check install --no-cache-dir --only-binary :all: " +
			"--target " + e.in.dir + "/staging/generation/python3.13 requests==2.34.2\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("no call is %s", want)
		}
	}
}

// A change that fails, wherever it does, changes nothing.
func TestFailuresChangeNothing(t *testing.T) {
	e := newEnv(t)
	e.must(e.install(Collections, "community.proxmox:2.1.0"))
	e.must(e.install(Python, "requests==2.34.2"))
	before, err := e.in.RunEnv()
	e.must(err)
	check := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v, want an error with %q", what, err, want)
		}
		if after, err := e.in.RunEnv(); err != nil || !slices.Equal(after, before) {
			t.Errorf("after %s, runs get %q, %v, want %q", what, after, err, before)
		}
		e.checkInstalled(what, "community.proxmox:2.1.0", "requests==2.34.2", "(requests-dep==1)")
		e.checkTidy(what, 2)
	}
	check("a version that doesn't exist", e.install(Collections, "community.proxmox:99.0.0"), "Failed to resolve community.proxmox:99.0.0")
	check("one of two that doesn't exist", e.install(Collections, "cloud.one:1.0.0", "no.such:1.0.0"), "Failed to resolve no.such:1.0.0")
	check("a package without a wheel", e.install(Python, "pycrypto==2.6.1"),
		"pip found no wheel of pycrypto==2.6.1 for Python 3.13")

	// The record fails, before the swap or after it.
	failed := errors.New("no audit log")
	for _, swapFirst := range []bool{false, true} {
		o := e.options()
		o.Commit = func(_ []Change, swap func() error) error {
			if swapFirst {
				e.must(swap())
			}
			return failed
		}
		_, err := e.in.Install(t.Context(), Collections, []Package{{"cloud.one", "1.0.0"}}, o)
		check(fmt.Sprintf("a failed record, swapped first: %t", swapFirst), err, "no audit log")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = e.in.Install(ctx, Python, []Package{{"proxmoxer", "2.3.0"}}, e.options())
	check("an interrupted command", err, context.Canceled.Error())

	// A collection that another one replaces isn't what was asked for.
	e.index("cloud.needy:1.0.0", "community.proxmox:2.2.0")
	e.write("venv/bin/ansible-galaxy", strings.Replace(fmt.Sprintf(fakeGalaxy, e.root), "] || set --", "] && set --", 1), 0o755)
	check("a conflict of versions", e.install(Collections, "cloud.needy:1.0.0"),
		"community.proxmox:2.1.0 was asked for, but what's installed with it needs another version of it, 2.2.0")

	// On a volume where nothing was installed, a failure leaves nothing.
	e = newEnv(t)
	o := e.options()
	o.Commit = func(_ []Change, swap func() error) error { return errors.Join(swap(), failed) }
	if _, err := e.in.Install(t.Context(), Collections, []Package{{"cloud.one", "1.0.0"}}, o); !errors.Is(err, failed) {
		t.Errorf("a first install whose record fails = %v", err)
	}
	e.checkInstalled("a first install that fails")
	e.checkTidy("a first install that fails", 0)
}

// Installing needs a volume, which only the master may write to, and a second
// command at the same time is refused.
func TestRefused(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	started := make(chan struct{})
	done := make(chan error)
	o := e.options()
	o.Commit = func(_ []Change, swap func() error) error {
		close(started)
		<-release
		return swap()
	}
	go func() {
		_, err := e.in.Install(t.Context(), Collections, []Package{{"cloud.one", "1.0.0"}}, o)
		done <- err
	}()
	<-started
	if err := e.install(Python, "proxmoxer==2.3.0"); !errors.Is(err, ErrBusy) {
		t.Errorf("a second command at once = %v, want ErrBusy", err)
	}
	close(release)
	e.must(<-done)
	e.checkInstalled("the first command", "cloud.one:1.0.0", "(cloud.common:1.0.0)")

	e.must(os.Chmod(e.in.dir, 0o777)) //nolint:gosec // G302: the lax mode is the test's.
	if err := e.install(Python, "proxmoxer==2.3.0"); err == nil || !strings.Contains(err.Error(), "only the master may write to") {
		t.Errorf("an install where anyone may write = %v", err)
	}
	if env, err := e.in.RunEnv(); err == nil {
		t.Errorf("a run gets %q, which anyone may have planted", env)
	}
	e.must(os.Chmod(e.in.dir, 0o755)) //nolint:gosec // G302: run uids read it.

	e.write("mountinfo", "22 1 0:21 / / rw - overlay overlay rw\n36 22 254:1 /v "+e.in.dir+"/generations rw - ext4 /dev/vda1 rw\n", 0o644)
	for what, err := range map[string]error{
		"Install": e.install(Python, "proxmoxer==2.3.0"),
		"Sync":    func() error { _, err := e.in.Sync(t.Context(), e.options()); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "isn't a volume") || !strings.Contains(err.Error(), "- mylab-ansible:"+e.in.dir) {
			t.Errorf("%s without the volume = %v, want an error that names it", what, err)
		}
	}
	e.checkInstalled("the refused commands", "cloud.one:1.0.0", "(cloud.common:1.0.0)")
}

// A run keeps what was installed when it started, while changes replace it,
// until no run can be using it any more.
func TestRunsKeepTheirGeneration(t *testing.T) {
	e := newEnv(t)
	first, err := e.in.RunEnv()
	e.must(err)
	if want := []string{"ANSIBLE_COLLECTIONS_PATH=" + e.in.imageCollections, "MYLAB_ANSIBLE_DIR="}; !slices.Equal(first, want) {
		t.Errorf("with nothing installed, a run gets %q, want %q", first, want)
	}
	e.must(e.install(Collections, "community.proxmox:2.1.0"))
	e.must(e.install(Python, "proxmoxer==2.3.0"))
	env, err := e.in.RunEnv()
	e.must(err)
	gen := strings.TrimPrefix(env[1], "MYLAB_ANSIBLE_DIR=")
	if filepath.Dir(gen) != filepath.Join(e.in.dir, "generations") || env[0] != "ANSIBLE_COLLECTIONS_PATH="+gen+"/collections:"+e.in.imageCollections {
		t.Fatalf("a run gets %q, want a generation's collections before the image's", env)
	}
	manifest := filepath.Join(gen, "collections/ansible_collections/community/proxmox/MANIFEST.json")
	checkRun := func(what string) {
		t.Helper()
		b, err := os.ReadFile(manifest) //nolint:gosec // G304: the test's file.
		if err != nil || !strings.Contains(string(b), `"2.1.0"`) {
			t.Errorf("%s, the run reads %s, %v", what, b, err)
		}
	}
	e.now = e.now.Add(24 * time.Hour)
	e.must(e.install(Collections, "community.proxmox:2.2.0"))
	checkRun("once the collection is replaced")
	e.now = e.now.Add(59 * time.Minute)
	e.must(e.install(Collections, "cloud.one:1.0.0"))
	checkRun("59 minutes later")
	e.now = e.now.Add(2 * time.Minute)
	e.must(e.install(Collections, "cloud.two:1.0.0"))
	if _, err := os.Stat(gen); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an hour after it was replaced, the generation is still there: %v", err)
	}
	e.checkTidy("an hour later", 3)
}

// After an upgrade to an image with another Python, the packages are missing
// until Sync installs them again, with everything else that was asked for, at
// the same versions, the dependencies' too, if they still can.
func TestSync(t *testing.T) {
	e := newEnv(t)
	if _, err := e.in.Sync(t.Context(), e.options()); err == nil || !strings.Contains(err.Error(), "nothing was installed") {
		t.Errorf("Sync of nothing = %v", err)
	}
	e.must(e.install(Collections, "community.proxmox:2.1.0", "cloud.one:1.0.0"))
	e.must(e.install(Python, "requests==2.34.2"))
	missing := func(want ...string) {
		t.Helper()
		ps, version, err := e.in.MissingPython()
		if got := Python.Formats(ps); err != nil || !slices.Equal(got, want) && len(got)+len(want) > 0 {
			t.Errorf("the packages %q are missing for Python %s, %v; want %q", got, version, err, want)
		}
	}
	missing()
	e.must(os.Rename(filepath.Join(e.in.venv, "lib/python3.13"), filepath.Join(e.in.venv, "lib/python3.14")))
	missing("requests==2.34.2")
	// A change of the collections leaves the packages of the old Python, whose
	// dependencies Sync keeps. PyPI has a newer one now.
	e.must(e.install(Collections, "cloud.two:1.0.0"))
	missing("requests==2.34.2")
	e.index("requests==2.34.2", "requests-dep==2")
	e.index("requests-dep==2")
	e.committed = nil
	_, err := e.in.Sync(t.Context(), e.options())
	e.must(err)
	missing()
	all := []string{"community.proxmox:2.1.0", "cloud.one:1.0.0", "cloud.two:1.0.0", "(cloud.common:1.0.0)", "requests==2.34.2"}
	e.checkInstalled("Sync", append(all, "(requests-dep==1)")...)
	if len(e.committed) != 1 || len(e.committed[0]) != 2 {
		t.Errorf("Sync committed %+v, want one change of both kinds", e.committed)
	}
	if dirs, _ := filepath.Glob(filepath.Join(e.in.dir, "current", "python3.*")); len(dirs) != 1 {
		t.Errorf("after Sync, there are packages for %q, want Python 3.14 alone", dirs)
	}

	// A dependency that's gone gives way to the one that's there.
	e.must(os.Remove(filepath.Join(e.root, "index/requests-dep==1")))
	_, err = e.in.Sync(t.Context(), e.options())
	e.must(err)
	e.checkInstalled("Sync without the old dependency", append(all, "(requests-dep==2)")...)
}

// The list has the image's and the installed ones, and says which replaces
// which.
func TestList(t *testing.T) {
	e := newEnv(t)
	e.must(e.install(Collections, "community.general:15.0.0", "cloud.one:1.0.0"))
	e.must(e.install(Python, "jinja2==3.1.5"))
	got, err := e.in.List()
	e.must(err)
	want := Listing{
		Collections: []Listed{
			{Package: Package{"ansible.posix", "2.2.2"}},
			{Package: Package{"cloud.common", "1.0.0"}, Installed: true},
			{Package: Package{"cloud.one", "1.0.0"}, Installed: true, Requested: true},
			{Package: Package{"community.general", "14.0.1"}, Other: "15.0.0"},
			{Package: Package{"community.general", "15.0.0"}, Installed: true, Requested: true, Other: "14.0.1"},
		},
		Python: []Listed{
			{Package: Package{"jinja2", "3.1.6"}, Other: "3.1.5"},
			{Package: Package{"jinja2", "3.1.5"}, Installed: true, Requested: true, Other: "3.1.6"},
		},
		PythonVersion: "3.13",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("List = %+v\nwant %+v", got, want)
	}
	b, err := os.ReadFile(filepath.Join(e.in.dir, "current", "installed.json"))
	e.must(err)
	var rec map[string]map[string]string
	e.must(json.Unmarshal(b, &rec))
	if want := map[string]map[string]string{
		"collections": {"community.general": "15.0.0", "cloud.one": "1.0.0"}, "python": {"jinja2": "3.1.5"},
	}; !reflect.DeepEqual(rec, want) {
		t.Errorf("the record is %v, want %v", rec, want)
	}
}

// current must point at a generation, and nowhere else.
func TestCurrent(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/etc", "../venv", "generations", "generations/../../venv", "generations/x"} {
		link := filepath.Join(e.in.dir, "current")
		_ = os.Remove(link)
		e.must(os.Symlink(target, link))
		if env, err := e.in.RunEnv(); err == nil {
			t.Errorf("with current at %s, a run gets %q", target, env)
		}
	}
}

func TestParse(t *testing.T) {
	for _, tt := range []struct {
		k    Kind
		arg  string
		want Package
	}{
		{Collections, "community.proxmox:2.1.0", Package{"community.proxmox", "2.1.0"}},
		{Collections, "a_b.c1:1.0.0-beta.1+x", Package{"a_b.c1", "1.0.0-beta.1+x"}},
		{Python, "proxmoxer==2.3.0", Package{"proxmoxer", "2.3.0"}},
		{Python, "Foo._Bar-baz==1!2.0rc1", Package{"foo-bar-baz", "1!2.0rc1"}},
	} {
		if p, err := tt.k.Parse(tt.arg); err != nil || p != tt.want {
			t.Errorf("Parse(%q) = %v, %v, want %v", tt.arg, p, err, tt.want)
		}
	}
	for k, args := range map[Kind][]string{
		Collections: {"", "proxmox", "community.proxmox", "community.proxmox:", "community.proxmox:*", "community.proxmox:>=2.0.0",
			"community.proxmox:2.1", "community.proxmox==2.1.0", "-p.x:1.0.0", "a.b.c:1.0.0", "git+https://x.test/a.b:1.0.0",
			"../x.y:1.0.0", "community.proxmox:2.1.0 x.y"},
		Python: {"", "proxmoxer", "proxmoxer==", "proxmoxer==2.*", "proxmoxer>=2", "proxmoxer:2.3.0", "proxmoxer===2.3.0",
			"-rfile==1", "requests[socks]==2.34.2", "x @ https://x.test==1", "./x==1", "proxmoxer==2.3.0 --index-url=x"},
	} {
		for _, arg := range args {
			if p, err := k.Parse(arg); err == nil {
				t.Errorf("Parse(%q) = %v, want an error", arg, p)
			}
		}
	}
}
