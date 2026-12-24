package ansible

import (
	"bytes"
	"context"
	_ "embed" // prune.py
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ids"
)

// prune deletes the Python packages that nothing needs any more.
//
//go:embed prune.py
var prune string

// ErrBusy is a change while another one is in progress.
var ErrBusy = errors.New("another mylab-master ansible command is changing what's installed: try again once it's done")

// Change is what a command changes, of one kind.
type Change struct {
	Kind Kind
	// Removed is whether the packages are removed, and not installed.
	Removed bool
	// Packages are those that the command names, or all that were asked for
	// when it installs everything again.
	Packages []Package
	// Dependencies are the others that it installs or removes, since what
	// was asked for needs them, or no longer does.
	Dependencies []Package
}

// Options are how a change is made.
type Options struct {
	// Keep is how long the generation that the change replaces is kept, for
	// the runs that started with it: longer than any run takes.
	Keep time.Duration
	// Commit makes the changes live with swap, which takes an instant, and
	// records them: both, or neither. When it fails, nothing has changed.
	Commit func(changes []Change, swap func() error) error
}

// Install installs the packages, with their dependencies, and returns what
// changed. One that's installed already is replaced by the version given.
func (in *Installation) Install(ctx context.Context, k Kind, ps []Package, o Options) ([]Change, error) {
	return in.change(ctx, o, func(b *build) ([]Change, error) {
		for _, p := range ps {
			b.record.of(k)[p.Name] = p.Version
		}
		var err error
		if k == Collections {
			err = b.addCollections(ctx, ps)
		} else {
			err = b.installPython(ctx)
		}
		if err != nil {
			return nil, err
		}
		c, err := b.changed(k, false, ps)
		return []Change{c}, err
	})
}

// Remove removes the packages with the names, which were asked for, and the
// dependencies that nothing else needs, and returns what changed. One that
// another package needs stays, as a dependency.
func (in *Installation) Remove(ctx context.Context, k Kind, names []string, o Options) ([]Change, error) {
	return in.change(ctx, o, func(b *build) ([]Change, error) {
		asked := b.record.of(k)
		var ps []Package
		for _, name := range names {
			version, ok := asked[name]
			if !ok {
				return nil, fmt.Errorf("%s isn't among what was installed by name: \"mylab-master ansible list\" shows "+
					"what is. The image's own can't be removed, and a dependency goes with the last package that needs it",
					name)
			}
			ps = append(ps, Package{name, version})
			delete(asked, name)
		}
		var err error
		if k == Collections {
			err = b.keepCollections()
		} else {
			err = b.keepPython(ctx)
		}
		if err != nil {
			return nil, err
		}
		c, err := b.changed(k, true, ps)
		return []Change{c}, err
	})
}

// Sync installs everything that was asked for again, at the same versions,
// for the image's Python, and returns what it installed. The dependencies
// keep their versions too, if they still can.
func (in *Installation) Sync(ctx context.Context, o Options) ([]Change, error) {
	return in.change(ctx, o, func(b *build) ([]Change, error) {
		var changes []Change
		for _, k := range []Kind{Collections, Python} {
			asked := packages(b.record.of(k))
			if len(asked) == 0 {
				continue
			}
			var err error
			if k == Collections {
				err = b.reinstallCollections(ctx, asked)
			} else {
				err = b.installPython(ctx)
			}
			if err != nil {
				return nil, err
			}
			c, err := b.changed(k, false, asked)
			if err != nil {
				return nil, err
			}
			changes = append(changes, c)
		}
		if len(changes) == 0 {
			return nil, errors.New("nothing was installed, so there's nothing to install again")
		}
		return changes, nil
	})
}

// change makes a change: it builds a new generation with fn, beside the
// current one, and makes it current with o.Commit. When anything fails, the
// current one stays as it is. An error with changes is about what the change
// replaced, once it's made.
func (in *Installation) change(ctx context.Context, o Options, fn func(b *build) ([]Change, error)) (_ []Change, err error) {
	if err := in.checkVolume(); err != nil {
		return nil, err
	}
	unlock, err := lock(filepath.Join(in.dir, lockFile))
	if err != nil {
		return nil, err
	}
	defer unlock()

	old, err := in.current()
	if err != nil {
		return nil, err
	}
	b := &build{in: in, old: old}
	if b.record, err = readRecord(old); err != nil {
		return nil, err
	}
	if b.python, err = in.pythonDir(); err != nil {
		return nil, err
	}
	// The staging directory is the lock holder's: what's there is left by a
	// command that was killed. Only the master may search it.
	staging := filepath.Join(in.dir, stagingDir)
	if err := os.RemoveAll(staging); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	b.gen, b.tmp = filepath.Join(staging, "generation"), filepath.Join(staging, "tmp")
	for _, dir := range []string{staging, b.gen, b.tmp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if err := b.copyOld(); err != nil {
		return nil, err
	}
	changes, err := fn(b)
	if err != nil {
		return nil, err
	}
	if err := b.finish(); err != nil {
		return nil, err
	}
	if err := in.publish(b.gen, old, changes, o.Commit); err != nil {
		return nil, err
	}
	if err := in.deleteReplaced(old, o.Keep); err != nil {
		return changes, fmt.Errorf("the change is made, but what it replaced can't be deleted: %w", err)
	}
	return changes, nil
}

// publish moves the generation at gen, which is complete, among the others,
// and makes it current with commit, in place of old. When commit fails, old
// is current, as before.
func (in *Installation) publish(gen, old string, changes []Change, commit func([]Change, func() error) error) error {
	generations := filepath.Join(in.dir, generationsDir)
	if err := mkdirShared(generations); err != nil {
		return err
	}
	id := ids.New()
	path := filepath.Join(generations, id)
	if err := os.Rename(gen, path); err != nil {
		return err
	}
	// Everything is on the disk before anything points at it.
	syncDisk()
	swapped := false
	err := commit(changes, func() error {
		if err := in.point(id); err != nil {
			return err
		}
		swapped = true
		return nil
	})
	if err == nil {
		return nil
	}
	if swapped {
		var undo error
		if old == "" {
			undo = os.Remove(filepath.Join(in.dir, currentLink))
		} else {
			undo = in.point(filepath.Base(old))
		}
		if undo != nil {
			return errors.Join(err, fmt.Errorf("and the change can't be undone: %w", undo))
		}
	}
	return errors.Join(err, os.RemoveAll(path))
}

// point makes the generation with the ID current, in one step.
func (in *Installation) point(id string) error {
	next := filepath.Join(in.dir, stagingDir, currentLink)
	if err := os.Remove(next); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(filepath.Join(generationsDir, id), next); err != nil {
		return err
	}
	return os.Rename(next, filepath.Join(in.dir, currentLink))
}

// deleteReplaced deletes the generations that were replaced more than keep
// ago, so that no run uses them, and marks old, if any, as replaced now: the
// time of its directory says when.
func (in *Installation) deleteReplaced(old string, keep time.Duration) error {
	now := in.now()
	if old != "" {
		if err := os.Chtimes(old, now, now); err != nil {
			return err
		}
	}
	current, err := in.current()
	if err != nil {
		return err
	}
	generations := filepath.Join(in.dir, generationsDir)
	entries, err := os.ReadDir(generations)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(generations, e.Name())
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if path != current && now.Sub(fi.ModTime()) > keep {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkVolume checks that what's installed would outlive the container: the
// directory is a mount, which only the master may write to.
func (in *Installation) checkVolume() error {
	b, err := os.ReadFile(in.mountinfo)
	if err != nil {
		return fmt.Errorf("ansible: whether %s is a volume: %w", in.dir, err)
	}
	// The fifth field is where the mount is.
	mounted := slices.ContainsFunc(strings.Split(string(b), "\n"), func(line string) bool {
		f := strings.Fields(line)
		return len(f) > 4 && f[4] == in.dir
	})
	if !mounted {
		return fmt.Errorf(`%s isn't a volume, so what's installed there would be lost when the container is recreated. `+
			`Add the volume mylab-ansible to compose.yaml, as the release's deploy/compose.yaml has it, and run `+
			`"docker compose up -d":

services:
  master:
    volumes:
      - mylab-ansible:%s
volumes:
  mylab-ansible: {}`, in.dir, in.dir)
	}
	return in.checkMode()
}

// build is a generation that a change builds.
type build struct {
	in *Installation
	// old is the current generation, or "", gen the new one, and tmp a
	// directory for the tools, all of them paths.
	old, gen, tmp string
	// python is the name of the directory of the image's Python version.
	python string
	// record is what's asked for, with the change.
	record record
}

// collectionsPath returns the path of the collections of the generation.
func (b *build) collectionsPath() string {
	return filepath.Join(b.gen, collectionsDir)
}

// copyOld puts what the current generation has into the new one: its
// collections, and its Python packages, for whichever Python they are.
func (b *build) copyOld() error {
	if b.old == "" {
		return os.Mkdir(b.collectionsPath(), 0o700)
	}
	dirs, err := pythonDirs(b.old)
	if err != nil {
		return err
	}
	for _, dir := range append(dirs, filepath.Join(b.old, collectionsDir)) {
		if err := linkTree(dir, filepath.Join(b.gen, filepath.Base(dir))); err != nil {
			return err
		}
	}
	return nil
}

// pythonDirs returns the paths of the directories of Python packages in the
// generation at the path, one for each version of Python: the image's, or
// after an upgrade, until Sync, the one before it.
func pythonDirs(gen string) ([]string, error) {
	return filepath.Glob(filepath.Join(gen, "python3.*"))
}

// addCollections installs the collections beside the others, with the
// dependencies that neither they nor the image satisfy.
func (b *build) addCollections(ctx context.Context, ps []Package) error {
	if err := b.galaxy(ctx, ps); err != nil {
		return err
	}
	return b.keepCollections()
}

// reinstallCollections installs the collections that were asked for anew,
// with their dependencies as they are, or if that fails, as Galaxy has them
// now.
func (b *build) reinstallCollections(ctx context.Context, asked []Package) error {
	have, err := readCollections(b.collectionsPath())
	if err != nil {
		return err
	}
	var locked []Package
	for _, p := range packages(versions(have)) {
		if _, ok := b.record.Collections[p.Name]; !ok {
			locked = append(locked, p)
		}
	}
	install := func(ps []Package) error {
		if err := emptyDir(b.collectionsPath()); err != nil {
			return err
		}
		return b.galaxy(ctx, ps)
	}
	if err = install(slices.Concat(asked, locked)); err != nil && len(locked) > 0 && ctx.Err() == nil {
		err = install(asked)
	}
	if err != nil {
		return err
	}
	return b.keepCollections()
}

// galaxy installs the collections with ansible-galaxy, which checks each
// download against the hash that Galaxy lists. With --force, it installs
// those that are there already, or that the image has.
func (b *build) galaxy(ctx context.Context, ps []Package) error {
	args := append([]string{"collection", "install", "--force", "-p", b.collectionsPath()}, Collections.Formats(ps)...)
	out, err := b.tool(ctx, "ansible-galaxy", args...)
	if err != nil {
		return fmt.Errorf("ansible-galaxy couldn't install %s: %w\n%s", strings.Join(Collections.Formats(ps), " "), err, out)
	}
	return nil
}

// keepCollections deletes the collections that weren't asked for, and that
// none that's kept depends on, and checks that those that were asked for are
// there at their versions: ansible-galaxy replaces one when another needs a
// newer version of it.
func (b *build) keepCollections() error {
	root := filepath.Join(b.collectionsPath(), "ansible_collections")
	have, err := readCollections(b.collectionsPath())
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	queue := slices.Collect(maps.Keys(b.record.Collections))
	for len(queue) > 0 {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if c, ok := have[name]; ok && !keep[name] {
			keep[name] = true
			queue = slices.AppendSeq(queue, maps.Keys(c.Dependencies))
		}
	}
	for _, p := range packages(b.record.Collections) {
		if v := have[p.Name].Version; v != p.Version {
			return fmt.Errorf("%s was asked for, but what's installed with it needs another version of it, %s: change "+
				"the version of one of them", Collections.Format(p), v)
		}
	}
	for name, c := range have {
		namespace, short, _ := strings.Cut(name, ".")
		// What ansible-galaxy knows of each version that it installed.
		infos, err := filepath.Glob(filepath.Join(root, name+"-*.info"))
		if err != nil {
			return err
		}
		if !keep[name] {
			infos = append(infos, filepath.Join(root, namespace, short))
		}
		for _, path := range infos {
			if keep[name] && filepath.Base(path) == name+"-"+c.Version+".info" {
				continue
			}
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
		// The namespace goes with its last collection.
		if !keep[name] {
			if entries, err := os.ReadDir(filepath.Join(root, namespace)); err == nil && len(entries) == 0 {
				if err := os.Remove(filepath.Join(root, namespace)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// installPython installs the Python packages that are asked for, all of them,
// since pip can't add to a directory, for the image's Python alone, with their
// dependencies as they are, or if that fails, as PyPI has them now.
func (b *build) installPython(ctx context.Context) error {
	locked, err := b.lockedPython()
	if err != nil {
		return err
	}
	dirs, err := pythonDirs(b.gen)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	if len(locked) > 0 {
		constraints := filepath.Join(b.tmp, "constraints.txt")
		if err := os.WriteFile(constraints, []byte(strings.Join(Python.Formats(locked), "\n")+"\n"), 0o600); err != nil {
			return err
		}
		if err := b.pip(ctx, "--constraint", constraints); err == nil || ctx.Err() != nil {
			return err
		}
	}
	return b.pip(ctx)
}

// lockedPython returns the dependencies that are installed: those of the
// packages for the Python that they were last installed for.
func (b *build) lockedPython() ([]Package, error) {
	dirs, err := pythonDirs(b.gen)
	if err != nil || len(dirs) == 0 {
		return nil, err
	}
	have, err := readPython(dirs[0])
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(packages(have), func(p Package) bool {
		_, asked := b.record.Python[p.Name]
		return asked
	}), nil
}

// noMatch is how pip says that it found no file to install.
var noMatch = regexp.MustCompile(`No matching distribution found for (\S+)`)

// pip installs the packages that are asked for into an empty directory, from
// wheels only: building a package from its source would run its code.
func (b *build) pip(ctx context.Context, options ...string) error {
	target := filepath.Join(b.gen, b.python)
	if err := emptyDir(target); err != nil {
		return err
	}
	asked := Python.Formats(packages(b.record.Python))
	args := slices.Concat([]string{
		"-m", "pip", "--isolated", "--no-input", "--disable-pip-version-check", "install", "--no-cache-dir",
		"--only-binary", ":all:", "--target", target,
	}, options, asked)
	out, err := b.tool(ctx, "python3", args...)
	if m := noMatch.FindStringSubmatch(out); err != nil && m != nil {
		return fmt.Errorf("pip found no wheel of %s for Python %s on %s/%s: the version doesn't exist, or it has no wheel "+
			"for this platform. Only wheels are installed, since building a package runs its code\n%s", m[1],
			strings.TrimPrefix(b.python, "python"), runtime.GOOS, runtime.GOARCH, out)
	}
	if err != nil {
		return fmt.Errorf("pip couldn't install %s: %w\n%s", strings.Join(asked, " "), err, out)
	}
	// The packages' programs, which aren't on a run's PATH.
	return os.RemoveAll(filepath.Join(target, "bin"))
}

// keepPython deletes the Python packages that nothing that's asked for needs.
func (b *build) keepPython(ctx context.Context) error {
	dirs, err := pythonDirs(b.gen)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if len(b.record.Python) == 0 {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			continue
		}
		args := append([]string{"-c", prune, dir}, slices.Sorted(maps.Keys(b.record.Python))...)
		if out, err := b.tool(ctx, "python3", args...); err != nil {
			return fmt.Errorf("deleting the packages that nothing needs any more failed: %w\n%s", err, out)
		}
	}
	return nil
}

// tool runs a program of the venv, and returns what it prints. It runs in the
// temporary directory, with none of the master's environment, so that it sees
// no MYLAB_KEK, and without the installed Python packages, which it would
// otherwise import as the master's uid.
func (b *build) tool(ctx context.Context, program string, args ...string) (string, error) {
	bin := filepath.Join(b.in.venv, "bin")
	cmd := exec.CommandContext(ctx, filepath.Join(bin, program), args...) //nolint:gosec // G204: the program is the venv's, and package.go checks the names and versions.
	cmd.Dir = b.tmp
	cmd.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + b.tmp,
		"TMPDIR=" + b.tmp,
		"LANG=C.UTF-8",
		"ANSIBLE_NOCOLOR=1",
		"PYTHONDONTWRITEBYTECODE=1",
		collectionsVariable + "=" + b.collectionsPath() + ":" + b.in.imageCollections,
		dirVariable + "=",
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return strings.TrimSpace(out.String()), err
}

// changed returns the change of the packages of the kind, with the
// dependencies that the new generation has and the current one doesn't, or
// for a removal, the other way round.
func (b *build) changed(k Kind, removed bool, ps []Package) (Change, error) {
	before, err := b.read(k, b.old)
	if err != nil {
		return Change{}, err
	}
	after, err := b.read(k, b.gen)
	if err != nil {
		return Change{}, err
	}
	if removed {
		before, after = after, before
	}
	c := Change{Kind: k, Removed: removed, Packages: ps}
	for _, p := range packages(after) {
		named := slices.ContainsFunc(ps, func(q Package) bool { return q.Name == p.Name })
		if !named && before[p.Name] != p.Version {
			c.Dependencies = append(c.Dependencies, p)
		}
	}
	return c, nil
}

// read returns the versions of the packages of the kind in the generation at
// the path, by name: none for "".
func (b *build) read(k Kind, gen string) (map[string]string, error) {
	if gen == "" {
		return nil, nil
	}
	if k == Python {
		return readPython(filepath.Join(gen, b.python))
	}
	cs, err := readCollections(filepath.Join(gen, collectionsDir))
	return versions(cs), err
}

// finish writes the generation's record, and lets every uid read it, and only
// the master's write to it, whatever modes the tools left.
func (b *build) finish() error {
	j, err := json.MarshalIndent(b.record, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(b.gen, recordFile), append(j, '\n'), 0o600); err != nil {
		return err
	}
	return filepath.WalkDir(b.gen, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if d.IsDir() || fi.Mode().Perm()&0o100 != 0 {
			mode = 0o755
		}
		if fi.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) == mode {
			return nil
		}
		return os.Chmod(path, mode) //nolint:gosec // G122: only the master's uid reaches the staging directory.
	})
}

// mkdirShared creates dir, unless it exists, with mode 0755, whatever the
// umask.
func mkdirShared(dir string) error {
	err := os.Mkdir(dir, 0o755) //nolint:gosec // G301: run uids read what's installed.
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Chmod(dir, 0o755) //nolint:gosec // G302: see above.
}

// emptyDir makes dir an empty directory.
func emptyDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Mkdir(dir, 0o700)
}

// linkTree makes dst a copy of the directory src, whose files are links to
// src's, so that it takes neither time nor space. No file of a generation is
// ever written to again: the tools replace files. Where the file system has
// no links, it copies them. Only the master's uid writes to src, and reaches
// dst, so that nothing changes as the walk goes (G122).
func linkTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.Mkdir(to, 0o700)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, to) //nolint:gosec // G122: see above.
		case os.Link(path, to) == nil: //nolint:gosec // G122: see above.
			return nil
		}
		return copyFile(path, to, d)
	})
}

// copyFile copies the file src, which d is, to dst, with its mode and its
// time, which Python compares with its compiled file's.
func copyFile(src, dst string, d fs.DirEntry) (err error) {
	fi, err := d.Info()
	if err != nil {
		return err
	}
	r, err := os.Open(src) //nolint:gosec // G304: a file of a generation.
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	w, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm()) //nolint:gosec // G304: a file of the new generation.
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if err := errors.Join(err, w.Close()); err != nil {
		return err
	}
	return os.Chtimes(dst, fi.ModTime(), fi.ModTime())
}
