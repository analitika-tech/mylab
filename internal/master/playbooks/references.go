package playbooks

import (
	"strings"

	"github.com/analitika-tech/mylab/internal/master/variables"
)

// Identifier is the variable through which runs give playbooks the
// project's variables (DESIGN §10, P16): mylab_vars.NAME is the variable
// called NAME.
const Identifier = "mylab_vars"

// CodeUnsupportedReference is the code of the error about a use of
// mylab_vars that isn't a reference, as RUN-03 reports one in a run's
// extra vars.
const CodeUnsupportedReference = "unsupported_variable_reference"

// maxNameLength is the length of the longest name of a variable, in bytes,
// as variables.NamePattern allows it.
const maxNameLength = 128

// The problems of the uses of mylab_vars that aren't references.
const (
	problemUnsupported = "uses " + Identifier + " other than to reference a variable: reference one as " +
		Identifier + ".NAME, " + Identifier + "['NAME'] or " + Identifier + `["NAME"]`
	problemAttribute = "uses " + Identifier + " with an attribute that isn't a variable's name: names are 1 to " +
		"128 upper-case letters, digits and underscores, not starting with a digit"
	problemKey = "uses " + Identifier + " with a key that isn't a variable's name in quotes: reference a " +
		"variable as " + Identifier + "['NAME'] or " + Identifier + `["NAME"]`
)

// Use is a use of mylab_vars in a string: a reference to a variable, or
// another use, which the master doesn't support. Only the variables that a
// run references reach it, so mylab_vars holds no others, and a use that
// isn't a reference wouldn't work.
type Use struct {
	// Offset is the offset of mylab_vars in the string, in bytes.
	Offset int
	// Name is the name of the variable that a reference references, and
	// "" for another use.
	Name string
	// Problem says, for people, why a use isn't a reference, and is "" for
	// a reference.
	Problem string
}

// Reference reports whether the use is a reference to a variable.
func (u Use) Reference() bool {
	return u.Problem == ""
}

// ScanReferences returns the uses of mylab_vars in s, in order. It reads s
// as text, whether it's a template, an expression or neither: anything
// that Ansible may evaluate.
//
// A use is mylab_vars without a letter, a digit or an underscore before or
// after it. A reference is a use followed by .NAME, ['NAME'] or ["NAME"],
// with any ASCII white space between the parts, in which NAME is a
// variable's name (variables.NamePattern) that isn't reserved. The quotes
// hold the name and nothing else, not even an escape. What comes after
// the reference doesn't matter, such as a filter on the variable's value.
// Every other use isn't a reference: mylab_vars alone, or with a dynamic
// key, a filter, a call or a test, in a string literal, and any reference
// to a reserved name, which no variable has.
func ScanReferences(s string) []Use {
	var uses []Use
	for i := 0; ; {
		j := strings.Index(s[i:], Identifier)
		if j < 0 {
			return uses
		}
		start := i + j
		end := start + len(Identifier)
		// mylab_vars doesn't overlap itself, so the next use starts after
		// this one.
		i = end
		if start > 0 && identifierByte(s[start-1]) || end < len(s) && identifierByte(s[end]) {
			continue
		}
		uses = append(uses, scanUse(s, start, end))
	}
}

// scanUse returns the use of mylab_vars at the offset start of s, which
// ends at the offset end.
func scanUse(s string, start, end int) Use {
	i := skipSpace(s, end)
	if i == len(s) {
		return Use{Offset: start, Problem: problemUnsupported}
	}
	switch s[i] {
	case '.':
		j := skipSpace(s, i+1)
		k := j
		for k < len(s) && k-j <= maxNameLength && identifierByte(s[k]) {
			k++
		}
		return nameUse(start, s[j:k], problemAttribute)
	case '[':
		j := skipSpace(s, i+1)
		if j == len(s) || s[j] != '\'' && s[j] != '"' {
			return Use{Offset: start, Problem: problemKey}
		}
		quote := s[j]
		k := j + 1
		for k < len(s) && k-j <= maxNameLength+1 && s[k] != quote && s[k] != '\\' {
			k++
		}
		if k == len(s) || s[k] != quote {
			return Use{Offset: start, Problem: problemKey}
		}
		if l := skipSpace(s, k+1); l == len(s) || s[l] != ']' {
			return Use{Offset: start, Problem: problemKey}
		}
		return nameUse(start, s[j+1:k], problemKey)
	}
	return Use{Offset: start, Problem: problemUnsupported}
}

// nameUse returns the use of mylab_vars at the offset start that
// references the variable with the name: a reference when the name is a
// variable's name that isn't reserved, and otherwise a use with the
// problem, or the one of reserved names.
func nameUse(start int, name, problem string) Use {
	switch {
	case !variables.ValidName(name):
		return Use{Offset: start, Problem: problem}
	case variables.Reserved(name):
		return Use{Offset: start, Problem: "references " + Identifier + "." + name + ", whose name is reserved: " +
			"no variable can have it"}
	}
	return Use{Offset: start, Name: name}
}

// identifierByte reports whether b may be part of an identifier: an ASCII
// letter, a digit or an underscore.
func identifierByte(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '_'
}

// skipSpace returns the offset of the first byte of s from the offset i
// that isn't ASCII white space, or len(s).
func skipSpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			i++
		default:
			return i
		}
	}
	return i
}
