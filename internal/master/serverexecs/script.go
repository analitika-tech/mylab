package serverexecs

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/variables"
)

// reference finds the references to variables in a command: ${NAME}, whose
// NAME is a variable's name, upper case, and the shell's other forms of it,
// such as ${NAME:-word} or ${NAME#prefix}, and $${NAME}, an escape, which
// the shell gets as ${NAME}. $NAME, a lower-case ${name}, $$, $1 and the
// like aren't references: they're the shell's own.
var reference = regexp.MustCompile(`\$(\$)?\{([A-Z_][A-Z0-9_]*)([^A-Za-z0-9_}][^}]*)?\}`)

// optionalOps are the shell's forms of a reference that work when the
// variable doesn't exist: a default, an assignment, or an alternative.
var optionalOps = []string{"-", ":-", "=", ":=", "+", ":+"}

// refs are the variables that a command references.
type refs struct {
	// required are the names without a default, and optional those with
	// one, which the shell takes when the variable doesn't exist: each
	// once, sorted. A name in both is required.
	required, optional []string
}

// referencesOf returns the variables that the command references. A
// reserved name, such as ${HOME} or ${MYLAB_X}, which no variable can have,
// is the shell's own.
func referencesOf(command string) refs {
	var r refs
	for _, m := range reference.FindAllStringSubmatch(command, -1) {
		name := m[2]
		if m[1] != "" || len(name) > 128 || variables.Reserved(name) {
			continue
		}
		if op := m[3]; slices.ContainsFunc(optionalOps, func(o string) bool { return strings.HasPrefix(op, o) }) {
			r.optional = append(r.optional, name)
		} else {
			r.required = append(r.required, name)
		}
	}
	r.required = slices.Compact(slices.Sorted(slices.Values(r.required)))
	r.optional = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(r.optional))), func(n string) bool {
		_, found := slices.BinarySearch(r.required, n)
		return found
	})
	return r
}

// unescape returns the command as the shell gets it: each $${NAME…}
// escape loses its first $.
func unescape(command string) string {
	return reference.ReplaceAllStringFunc(command, func(m string) string {
		if strings.HasPrefix(m, "$${") {
			return m[1:]
		}
		return m
	})
}

// checkCommand returns the validation error of a command that can't run:
// empty, over MaxCommandBytes, not UTF-8, or with a NUL byte.
func checkCommand(command string) error {
	switch {
	case strings.TrimSpace(command) == "":
		return invalid("body.command", "the command is empty")
	case len(command) > MaxCommandBytes:
		return invalid("body.command", fmt.Sprintf("the command is over %d bytes", MaxCommandBytes))
	case !utf8.ValidString(command):
		return invalid("body.command", "the command isn't UTF-8")
	case strings.ContainsRune(command, 0):
		return invalid("body.command", "the command holds a NUL byte")
	}
	return nil
}

// invalid returns the validation_failed error about the field at
// location.
func invalid(location, message string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: message})
}

// variable is a variable that a command references, with its value.
type variable struct {
	name  string
	value []byte
}

// script returns what the server's shell reads on stdin: a line that
// exports each variable, its value in single quotes, so that the shell
// takes it as data, whatever it holds, then the command, as the shell gets
// it, in a group whose stdin is /dev/null, so that a program of the
// command that reads its stdin can't read the rest of the script. A
// variable's value with a NUL byte, which a shell can't hold, is a 422
// validation_failed. The caller wipes the script.
func script(command string, vars []variable) ([]byte, error) {
	var b bytes.Buffer
	for _, v := range vars {
		if bytes.IndexByte(v.value, 0) >= 0 {
			clear(b.Bytes())
			return nil, apperr.New(apperr.Validation, "validation_failed",
				"the variable "+v.name+" holds a NUL byte, which a shell can't take").
				WithDetails(apperr.Detail{Location: "variables[0].name", Message: v.name})
		}
		b.WriteString("export " + v.name + "='")
		for _, c := range v.value {
			if c == '\'' {
				b.WriteString(`'\''`)
			} else {
				b.WriteByte(c)
			}
		}
		b.WriteString("'\n")
	}
	b.WriteString("{\n")
	b.WriteString(unescape(command))
	b.WriteString("\n} </dev/null\n")
	return b.Bytes(), nil
}

// remoteCommand returns the command line that the master runs on a server
// whose SSH user is user: a shell that reads the script on stdin, never the
// command as an argument, so that the variables' values don't show in ps.
// As root by default, through sudo -n when the user isn't root, which never
// asks for a password; with noRoot, as the SSH user, or as nobody when it's
// root, through runuser.
func remoteCommand(user string, noRoot bool) string {
	switch {
	case user == "root" && noRoot:
		return "runuser -u nobody -- sh -s"
	case user != "root" && !noRoot:
		return "sudo -n sh -s"
	}
	return "sh -s"
}

// sudoCheck is the command that checks, before the command, that sudo runs
// a command as root without asking for a password.
const sudoCheck = "sudo -n true"
