package playbooks

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// localNames are the names by which Ansible reaches the controller, the
// master, without an inventory: plays that target them, and tasks that
// delegate to them, run there (DESIGN §6.7).
var localNames = []string{"localhost", "127.0.0.1", "::1"}

// localConnections are the names of Ansible's local connection, which runs
// tasks on the controller.
var localConnections = []string{"local", "ansible.builtin.local", "ansible.legacy.local"}

// matchFold returns the name among names that s is, trimmed of white space
// and compared case-insensitively, or "" when it's none of them.
func matchFold(s string, names []string) string {
	s = strings.TrimSpace(s)
	for _, name := range names {
		if strings.EqualFold(s, name) {
			return name
		}
	}
	return ""
}

// templateMark replaces the templates of a host pattern: a character that
// no local name has, so that a part with a template, which only a run
// knows, matches none, and so that the parts around one don't join.
const templateMark = "\x00"

// subscript is a pattern with a subscript, which picks some of the hosts
// that the pattern matches, as Ansible's inventory manager splits it: the
// pattern, then the index or the range.
var subscript = regexp.MustCompile(`^(.+)\[(?:(-?[0-9]+)|([0-9]+)([:-])([0-9]*))\]$`)

// targetsLocal returns the local name that the host pattern of a play
// targets, or "" when it targets none. A pattern is one or more patterns,
// separated by commas or by colons, each of which may be a host or a
// group, a host or a group with a subscript, or either after a & that
// intersects them with the others. One after a ! excludes its hosts, and
// one after a ~ is a regular expression, which matches no local name,
// since Ansible matches those only literally: their ! and ~ stay, so that
// neither matches one.
//
// It splits the pattern in each of the ways in which Ansible may, since
// which one Ansible takes depends on what the pattern is: at its commas,
// which leave the whole pattern when it has none, and at its colons and
// its white space but not inside brackets. The templates in the pattern
// hide what they're part of, which only a run knows: stripTemplates marks
// them, so that the parts with one match none.
func targetsLocal(pattern string) string {
	p := stripTemplates(pattern)
	for _, c := range append(strings.Split(p, ","), patternParts(p)...) {
		c = strings.TrimPrefix(strings.TrimSpace(c), "&")
		if m := subscript.FindStringSubmatch(c); m != nil {
			c = m[1]
		}
		if name := matchFold(c, localNames); name != "" {
			return name
		}
	}
	return ""
}

// onlyLocal reports whether the host pattern of a play targets the master
// alone: each of its patterns, as Ansible splits them, is one of localNames,
// in Ansible's own spelling, and there's at least one. A pattern with
// anything else may target servers: a group, an exclusion, or a template,
// which only a run knows.
func onlyLocal(pattern string) bool {
	parts := []string{pattern}
	switch {
	case strings.Contains(pattern, ","):
		parts = strings.Split(pattern, ",")
	case !slices.Contains(localNames, strings.TrimSpace(pattern)):
		// ::1 is one name, despite its colons.
		parts = patternParts(pattern)
	}
	found := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !slices.Contains(localNames, p) {
			return false
		}
		found = true
	}
	return found
}

// stripTemplates returns s with each of its Jinja blocks, an expression,
// a statement or a comment, as templateMark. A block that isn't closed
// runs to the end of s.
func stripTemplates(s string) string {
	var b strings.Builder
	for {
		i := templateStart(s)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteString(templateMark)
		// The block closes with its second character, then a }.
		closer := string(s[i+1]) + "}"
		if closer == "{}" {
			closer = "}}"
		}
		j := strings.Index(s[i+2:], closer)
		if j < 0 {
			return b.String()
		}
		s = s[i+2+j+len(closer):]
	}
}

// templateStart returns the offset of the first {{, {% or {# in s, or -1.
func templateStart(s string) int {
	for i := 0; ; {
		j := strings.IndexByte(s[i:], '{')
		if j < 0 || i+j+1 == len(s) {
			return -1
		}
		i += j
		switch s[i+1] {
		case '{', '%', '#':
			return i
		}
		i++
	}
}

// patternParts returns the parts of p as Ansible splits a pattern without
// commas that isn't one address: the runs of characters other than white
// space, colons and brackets, or of brackets around anything but a ]
// (`(?:[^\s:\[\]]|\[[^\]]*\])+`). White space is Unicode's, as Python's.
func patternParts(p string) []string {
	var parts []string
	start := -1
	lastClose := strings.LastIndexByte(p, ']')
	for i := 0; i < len(p); {
		r, n := utf8.DecodeRuneInString(p[i:])
		if r == '[' && i < lastClose {
			// The brackets hold anything up to the next ].
			if start < 0 {
				start = i
			}
			i += strings.IndexByte(p[i:], ']') + 1
			continue
		}
		if unicode.IsSpace(r) || r == ':' || r == '[' || r == ']' {
			if start >= 0 {
				parts = append(parts, p[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
		i += n
	}
	if start >= 0 {
		parts = append(parts, p[start:])
	}
	return parts
}
