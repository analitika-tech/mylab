package ansible

import (
	"fmt"
	"regexp"
	"strings"
)

// Kind is a kind of what the operator installs.
type Kind int

// The kinds.
const (
	// Collections are Ansible collections, from Galaxy.
	Collections Kind = iota + 1
	// Python are Python packages, from PyPI.
	Python
)

// Package is a collection or a Python package, at an exact version.
type Package struct {
	// Name is a collection's, namespace.name, or a Python package's,
	// normalized: in lower case, with hyphens.
	Name, Version string
}

// The forms of names and versions. None starts with a hyphen, which pip and
// ansible-galaxy would take for an option.
var (
	collectionName = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)
	// collectionVersion is a version of SemVer, as Galaxy requires.
	collectionVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	pythonName        = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
	// pythonVersion is a version of PEP 440, without a wildcard.
	pythonVersion    = regexp.MustCompile(`^[0-9][0-9A-Za-z.!+_-]*$`)
	pythonSeparators = regexp.MustCompile(`[-_.]+`)
)

// normalizePython returns the name of a Python package in the one form that
// PyPI compares: Foo.bar_baz is foo-bar-baz.
func normalizePython(name string) string {
	return strings.ToLower(pythonSeparators.ReplaceAllString(name, "-"))
}

// separator is what comes between a name and its version.
func (k Kind) separator() string {
	if k == Collections {
		return ":"
	}
	return "=="
}

// Format returns the package as its kind writes it: community.proxmox:2.1.0,
// or proxmoxer==2.3.0.
func (k Kind) Format(p Package) string {
	return p.Name + k.separator() + p.Version
}

// Formats returns the packages as Format does.
func (k Kind) Formats(ps []Package) []string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = k.Format(p)
	}
	return s
}

// Parse returns the package that arg names, as Format writes it. The version
// is an exact one, never a range, so that installing it again later gives the
// same.
func (k Kind) Parse(arg string) (Package, error) {
	name, version, ok := strings.Cut(arg, k.separator())
	name, err := k.ParseName(name)
	if err != nil {
		return Package{}, err
	}
	example, valid := "community.proxmox:2.1.0", collectionVersion
	if k == Python {
		example, valid = "proxmoxer==2.3.0", pythonVersion
	}
	if !ok || !valid.MatchString(version) {
		return Package{}, fmt.Errorf("%q has no exact version: give one, such as %s", arg, example)
	}
	return Package{name, version}, nil
}

// ParseName returns the name of a package that arg is, without a version.
func (k Kind) ParseName(arg string) (string, error) {
	if k == Collections {
		if !collectionName.MatchString(arg) {
			return "", fmt.Errorf("%q isn't a collection's name, such as community.proxmox", arg)
		}
		return arg, nil
	}
	if !pythonName.MatchString(arg) {
		return "", fmt.Errorf("%q isn't a Python package's name, such as proxmoxer", arg)
	}
	return normalizePython(arg), nil
}
