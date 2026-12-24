package buildinfo

import (
	"cmp"
	"fmt"
	"strings"
)

// AtLeast reports whether version v is at least minimum, by SemVer 2.0.0
// precedence: a pre-release sorts before its release (1.0.0-rc.1 < 1.0.0),
// and build metadata is ignored (1.0.0+abc = 1.0.0). Either version may have
// a leading "v", as git tags do.
//
// It returns an error if either version isn't valid SemVer, such as a bare
// commit hash.
func AtLeast(v, minimum string) (bool, error) {
	a, err := parseSemver(v)
	if err != nil {
		return false, err
	}
	b, err := parseSemver(minimum)
	if err != nil {
		return false, err
	}
	return compareSemver(a, b) >= 0, nil
}

// semver is a parsed SemVer version. The numbers are kept as decimal strings
// without leading zeros, so they compare correctly at any size.
type semver struct {
	major, minor, patch string
	pre                 []string // pre-release identifiers; nil for a release
}

func parseSemver(s string) (semver, error) {
	invalid := func() (semver, error) {
		return semver{}, fmt.Errorf("invalid version %q: want SemVer, such as 1.2.3 or v1.2.3-rc.1", s)
	}

	t := strings.TrimPrefix(s, "v")
	if core, build, ok := strings.Cut(t, "+"); ok {
		for _, id := range strings.Split(build, ".") {
			if !isIdent(id) {
				return invalid()
			}
		}
		t = core
	}

	// The first "-" starts the pre-release; later ones belong to it.
	core, pre, hasPre := strings.Cut(t, "-")
	var v semver
	if hasPre {
		v.pre = strings.Split(pre, ".")
		for _, id := range v.pre {
			if !isIdent(id) || (isDigits(id) && !isNumber(id)) {
				return invalid()
			}
		}
	}

	nums := strings.Split(core, ".")
	if len(nums) != 3 {
		return invalid()
	}
	for _, n := range nums {
		if !isNumber(n) {
			return invalid()
		}
	}
	v.major, v.minor, v.patch = nums[0], nums[1], nums[2]
	return v, nil
}

func compareSemver(a, b semver) int {
	if c := compareNumbers(a.major, b.major); c != 0 {
		return c
	}
	if c := compareNumbers(a.minor, b.minor); c != 0 {
		return c
	}
	if c := compareNumbers(a.patch, b.patch); c != 0 {
		return c
	}

	// A release has precedence over any of its pre-releases.
	switch {
	case a.pre == nil && b.pre == nil:
		return 0
	case a.pre == nil:
		return 1
	case b.pre == nil:
		return -1
	}
	for i := range min(len(a.pre), len(b.pre)) {
		if c := compareIdents(a.pre[i], b.pre[i]); c != 0 {
			return c
		}
	}
	// A longer set of identifiers wins when all the preceding ones are equal.
	return cmp.Compare(len(a.pre), len(b.pre))
}

// compareIdents compares two pre-release identifiers. Numeric ones compare
// numerically and sort before alphanumeric ones, which compare in ASCII order.
func compareIdents(a, b string) int {
	an, bn := isDigits(a), isDigits(b)
	switch {
	case an && bn:
		return compareNumbers(a, b)
	case an:
		return -1
	case bn:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

// compareNumbers compares decimal strings without leading zeros.
func compareNumbers(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// isNumber reports whether s is a SemVer numeric identifier: digits, with no
// leading zero unless s is "0".
func isNumber(s string) bool {
	return isDigits(s) && (s == "0" || s[0] != '0')
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isIdent reports whether s is a non-empty run of ASCII letters, digits and
// hyphens.
func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
		default:
			return false
		}
	}
	return true
}
