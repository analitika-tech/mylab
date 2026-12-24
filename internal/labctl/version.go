package labctl

import (
	"strconv"
	"strings"
)

// compatibility is how a master's version relates to those that a labctl
// supports.
type compatibility uint8

const (
	supported compatibility = iota
	masterNewer
	masterOlder
)

// compare returns whether the labctl of the version cli supports a master of
// the version master. It supports the masters of its own major and minor
// version: the API only changes compatibly within one. A version that isn't
// known, as of a build without one, counts as supported.
func compare(cli, master string) compatibility {
	c, okC := minorOf(cli)
	m, okM := minorOf(master)
	switch {
	case !okC || !okM || c == m:
		return supported
	case m[0] > c[0] || m[0] == c[0] && m[1] > c[1]:
		return masterNewer
	}
	return masterOlder
}

// minorOf returns the major and the minor version of a SemVer version, and
// false for one that isn't known.
func minorOf(v string) ([2]int, bool) {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) != 3 || strings.HasPrefix(v, "0.0.0") {
		return [2]int{}, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return [2]int{major, minor}, err1 == nil && err2 == nil
}
