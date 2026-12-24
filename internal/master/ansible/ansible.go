// Package ansible is the Ansible that playbook runs use (DESIGN §6.7): the
// image's, in /opt/ansible, and the collections and Python packages that the
// installation's operator installs beside it (RUN-05), in
// /var/lib/mylab-ansible, a volume of its own, which outlives the container.
//
// The volume holds generations. Each is everything that's installed:
//
//	current -> generations/<id>
//	generations/<id>/installed.json   what was asked for, with the versions
//	generations/<id>/collections/     ansible_collections/<namespace>/<name>
//	generations/<id>/python3.13/      the packages for one Python version
//
// A change builds a new generation beside the others, and then points current
// at it, so it's made whole or not at all. Each run keeps the generation that
// was current when it started, so a change during a run doesn't change the
// run. A generation that was replaced is deleted once no run can be using it.
//
// An installed collection wins over the image's, as its directory comes first
// in ANSIBLE_COLLECTIONS_PATH. The image's Python packages win over installed
// ones: the venv's mylab-ansible.pth (build/ansible) adds the packages of the
// generation that MYLAB_ANSIBLE_DIR names after its own.
//
// Run uids read the volume, and never write to it: a run could otherwise
// plant code in the runs of other projects. The tools that install, pip and
// ansible-galaxy, run as the master's uid, which can read the database and
// the KEK. So they never run or import what's installed: pip takes wheels
// only, and both get an empty MYLAB_ANSIBLE_DIR, and none of the master's
// environment.
package ansible

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/ids"
)

// Where the image has Ansible (build/master.Dockerfile), and the volume.
const (
	// Playbook is ansible-playbook, in the image's venv.
	Playbook = venvDir + "/bin/ansible-playbook"
	// Path is the PATH of Ansible's programs: the venv first, so that they
	// find its Python, and the system's programs, such as ssh.
	Path = venvDir + "/bin:/usr/bin:/bin"
	// ImageCollections holds the image's collections.
	ImageCollections = venvDir + "/collections"
	// Dir holds what the operator installed.
	Dir = "/var/lib/mylab-ansible"

	venvDir = "/opt/ansible"
)

// The variables with which a run, or one of the tools, finds what's
// installed.
const (
	collectionsVariable = "ANSIBLE_COLLECTIONS_PATH"
	// dirVariable names the generation whose Python packages
	// mylab-ansible.pth adds: none when it's empty.
	dirVariable = "MYLAB_ANSIBLE_DIR"
)

// The names in Dir, and in a generation.
const (
	currentLink    = "current"
	generationsDir = "generations"
	stagingDir     = "staging"
	lockFile       = "lock"
	recordFile     = "installed.json"
	collectionsDir = "collections"
)

// Installation is an installation of Ansible: the image's, and what the
// operator installed. It's safe for concurrent use, and so are several, in
// several processes.
type Installation struct {
	// New sets these, and tests change them.
	dir, venv, imageCollections string
	mountinfo                   string
	now                         func() time.Time
}

// New returns the installation of the image that the master runs in.
func New() *Installation {
	return NewAt(Dir, venvDir)
}

// NewAt returns the installation whose venv is at the path, with the
// collections of the image, and what the operator installed in dir.
func NewAt(dir, venv string) *Installation {
	return &Installation{
		dir:              dir,
		venv:             venv,
		imageCollections: ImageCollections,
		mountinfo:        "/proc/self/mountinfo",
		now:              time.Now,
	}
}

// RunEnv returns the variables with which a run that starts now finds the
// collections and the Python packages: the installed ones as they are now,
// whatever changes during the run, and the image's.
func (in *Installation) RunEnv() ([]string, error) {
	gen, err := in.current()
	if err != nil {
		return nil, err
	}
	collections := in.imageCollections
	if gen != "" {
		collections = filepath.Join(gen, collectionsDir) + ":" + collections
	}
	return []string{collectionsVariable + "=" + collections, dirVariable + "=" + gen}, nil
}

// current returns the path of the current generation, or "" when nothing was
// ever installed. A directory that others than its owner may write to is an
// error: a run could have planted what's there.
func (in *Installation) current() (string, error) {
	target, err := os.Readlink(filepath.Join(in.dir, currentLink))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("ansible: the current generation: %w", err)
	}
	dir, id := filepath.Split(target)
	if filepath.Clean(dir) != generationsDir || !ids.Valid(id) {
		return "", fmt.Errorf("ansible: %s points at %q, which isn't a generation",
			filepath.Join(in.dir, currentLink), target)
	}
	if err := in.checkMode(); err != nil {
		return "", err
	}
	return filepath.Join(in.dir, target), nil
}

// checkMode checks that only the owner of the volume's directories may write
// to them.
func (in *Installation) checkMode() error {
	for _, dir := range []string{in.dir, filepath.Join(in.dir, generationsDir)} {
		fi, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("ansible: %w", err)
		}
		if perm := fi.Mode().Perm(); !fi.IsDir() || perm&0o022 != 0 {
			return fmt.Errorf("ansible: %s must be a directory that only the master may write to, such as with mode "+
				"0755, not %#o: a playbook run could otherwise change the runs of other projects", dir, uint32(perm))
		}
	}
	return nil
}

// record is what was asked for, by name, with the versions: what a
// generation's installed.json holds, and what Sync installs again.
type record struct {
	Collections map[string]string `json:"collections"`
	Python      map[string]string `json:"python"`
}

// of returns the part of the record of the kind.
func (r record) of(k Kind) map[string]string {
	if k == Collections {
		return r.Collections
	}
	return r.Python
}

// readRecord returns the record of the generation at the path, or an empty
// one for "".
func readRecord(gen string) (record, error) {
	r := record{Collections: map[string]string{}, Python: map[string]string{}}
	if gen == "" {
		return r, nil
	}
	b, err := os.ReadFile(filepath.Join(gen, recordFile)) //nolint:gosec // G304: the generation's record.
	if err != nil {
		return record{}, fmt.Errorf("ansible: what was asked for: %w", err)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return record{}, fmt.Errorf("ansible: %s: %w", filepath.Join(gen, recordFile), err)
	}
	return r, nil
}

// pythonDir returns the name of the directory of the image's Python version,
// such as python3.13, which the venv has too.
func (in *Installation) pythonDir() (string, error) {
	dirs, err := filepath.Glob(filepath.Join(in.venv, "lib", "python3.*"))
	if err != nil {
		return "", err
	}
	if len(dirs) != 1 {
		return "", fmt.Errorf("ansible: %s has %d versions of Python, not one: Ansible isn't installed as the image "+
			"installs it", in.venv, len(dirs))
	}
	return filepath.Base(dirs[0]), nil
}

// MissingPython returns the Python packages that were asked for and that
// aren't installed for the image's Python, as after an upgrade to an image
// with another one, by name, and that Python's version, such as 3.13.
func (in *Installation) MissingPython() ([]Package, string, error) {
	gen, err := in.current()
	if gen == "" || err != nil {
		return nil, "", err
	}
	rec, err := readRecord(gen)
	if len(rec.Python) == 0 || err != nil {
		return nil, "", err
	}
	dir, err := in.pythonDir()
	if err != nil {
		return nil, "", err
	}
	have, err := readPython(filepath.Join(gen, dir))
	if err != nil {
		return nil, "", err
	}
	missing := packages(rec.Python)
	missing = slices.DeleteFunc(missing, func(p Package) bool { return have[p.Name] == p.Version })
	return missing, strings.TrimPrefix(dir, "python"), nil
}

// Listed is a collection or a Python package of a Listing.
type Listed struct {
	Package
	// Installed is whether the operator installed it, and not the image, and
	// Requested whether they asked for it, and not for something that
	// depends on it.
	Installed, Requested bool
	// Other is the version of the same name that the image has beside an
	// installed one, and the other way round, or "".
	Other string
}

// Listing is what runs can use: the image's and the installed collections and
// Python packages, each kind in the order of the names, an installed one
// after the image's.
type Listing struct {
	Collections, Python []Listed
	// PythonVersion is the version of the image's Python, such as 3.13.
	PythonVersion string
}

// List returns the collections and the Python packages that a run that
// starts now can use.
func (in *Installation) List() (Listing, error) {
	gen, err := in.current()
	if err != nil {
		return Listing{}, err
	}
	rec, err := readRecord(gen)
	if err != nil {
		return Listing{}, err
	}
	python, err := in.pythonDir()
	if err != nil {
		return Listing{}, err
	}
	imageCollections, err := readCollections(in.imageCollections)
	if err != nil {
		return Listing{}, err
	}
	imagePython, err := readPython(filepath.Join(in.venv, "lib", python, "site-packages"))
	if err != nil {
		return Listing{}, err
	}
	l := Listing{PythonVersion: strings.TrimPrefix(python, "python")}
	var collections map[string]collection
	var packages map[string]string
	if gen != "" {
		if collections, err = readCollections(filepath.Join(gen, collectionsDir)); err != nil {
			return Listing{}, err
		}
		if packages, err = readPython(filepath.Join(gen, python)); err != nil {
			return Listing{}, err
		}
	}
	l.Collections = merge(versions(imageCollections), versions(collections), rec.Collections)
	l.Python = merge(imagePython, packages, rec.Python)
	return l, nil
}

// merge returns the image's and the installed packages of a kind, by name,
// of which requested were asked for.
func merge(image, installed, requested map[string]string) []Listed {
	var all []Listed
	for name, version := range image {
		all = append(all, Listed{Package: Package{name, version}, Other: installed[name]})
	}
	for name, version := range installed {
		_, asked := requested[name]
		all = append(all, Listed{
			Package: Package{name, version}, Installed: true, Requested: asked, Other: image[name],
		})
	}
	slices.SortFunc(all, func(a, b Listed) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		if a.Installed {
			return 1
		}
		return -1
	})
	return all
}

// collection is an installed collection, as its MANIFEST.json describes it.
type collection struct {
	Version string `json:"version"`
	// Dependencies are the collections that it needs, with the versions that
	// would do.
	Dependencies map[string]string `json:"dependencies"`
}

// readCollections returns the collections in dir, a collections path, by
// their names.
func readCollections(dir string) (map[string]collection, error) {
	manifests, err := filepath.Glob(filepath.Join(dir, "ansible_collections", "*", "*", "MANIFEST.json"))
	if err != nil {
		return nil, err
	}
	found := make(map[string]collection, len(manifests))
	for _, path := range manifests {
		b, err := os.ReadFile(path) //nolint:gosec // G304: a collection's manifest.
		if err != nil {
			return nil, fmt.Errorf("ansible: %w", err)
		}
		var m struct {
			Info collection `json:"collection_info"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("ansible: %s: %w", path, err)
		}
		// The directory is the name by which Ansible finds it.
		d := filepath.Dir(path)
		found[filepath.Base(filepath.Dir(d))+"."+filepath.Base(d)] = m.Info
	}
	return found, nil
}

// versions returns the versions of the collections, by name.
func versions(cs map[string]collection) map[string]string {
	vs := make(map[string]string, len(cs))
	for name, c := range cs {
		vs[name] = c.Version
	}
	return vs
}

// readPython returns the versions of the Python packages in dir, by their
// normalized names. A directory that doesn't exist has none.
func readPython(dir string) (map[string]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.dist-info", "METADATA"))
	if err != nil {
		return nil, err
	}
	found := make(map[string]string, len(paths))
	for _, path := range paths {
		p, err := readMetadata(path)
		if err != nil {
			return nil, fmt.Errorf("ansible: %s: %w", path, err)
		}
		found[p.Name] = p.Version
	}
	return found, nil
}

// readMetadata returns the package that the METADATA file at the path
// describes, in the headers before its first empty line.
func readMetadata(path string) (Package, error) {
	f, err := os.Open(path) //nolint:gosec // G304: a package's metadata.
	if err != nil {
		return Package{}, err
	}
	defer func() { _ = f.Close() }()
	var p Package
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() && s.Text() != "" && (p.Name == "" || p.Version == "") {
		key, value, _ := strings.Cut(s.Text(), ":")
		switch strings.ToLower(key) {
		case "name":
			p.Name = normalizePython(strings.TrimSpace(value))
		case "version":
			p.Version = strings.TrimSpace(value)
		}
	}
	if err := s.Err(); err != nil {
		return Package{}, err
	}
	if p.Name == "" || p.Version == "" {
		return Package{}, errors.New("it has no name or no version")
	}
	return p, nil
}

// packages returns the packages of versions by name, sorted.
func packages(versions map[string]string) []Package {
	ps := make([]Package, 0, len(versions))
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		ps = append(ps, Package{name, versions[name]})
	}
	return ps
}
