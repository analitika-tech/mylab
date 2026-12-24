// Package extravars writes the extra-vars file of a playbook run (DESIGN
// §10, P16): the caller's extra vars, and mylab_vars, which holds the
// variables that the run references, the project's and the platform's, by
// name.
//
// Ansible templates the values of variables when it uses them, so a value
// that holds {{ … }} would run code on the master. mylab_vars is tagged
// !unsafe, so that Ansible never templates what it holds, and each value
// arrives as it was stored. The tag is on the mapping, not on each value:
// Ansible reads a scalar tagged !unsafe again as if it were plain, so that
// !unsafe "" would be None, !unsafe "true" a boolean and !unsafe "0644" a
// number; in a mapping tagged !unsafe, every string is unsafe, and a
// double-quoted one stays a string. JSON can't carry the tag, so the file is YAML,
// in the one form that this package writes: flow collections, and only
// double-quoted scalars, with every character outside printable ASCII
// escaped. A number, a boolean or a null of the extra vars is a
// double-quoted scalar too, with its type's tag, !!int, !!float, !!bool or
// !!null, so that no rule of YAML 1.1, which Ansible reads, reinterprets
// it. Encode leaves the caller's own extra vars untagged, so that a
// built-in's secret references to mylab_vars, which the master writes,
// resolve; EncodeLiteral, every other run's (RUN-12), tags the whole mapping
// !unsafe: a run's parameters are data, never code.
//
// Ansible shows, in an error about a value, such as a template of the
// extra vars that fails, the line that the value came from and the two
// before it, each cut to 120 characters with its number (ansible-core 2.19
// and later): a secret cut short there is one that masking, which matches
// whole values, misses. So each top-level extra var, and each variable of
// mylab_vars, which comes last, has a line of its own, on which its value
// starts past column 120 (ValueColumn): a line of the file never shows a
// value in an error, only its key.
//
// The file holds secrets. Encode writes it into a buffer that it wipes as it
// grows, and returns it as a secret value: the values pass through no
// string.
package extravars

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// Key is the top-level key of the variables in the file.
const Key = "mylab_vars"

// ValueColumn is the column, counted from 1, past which each value of the
// file starts. In an error, Ansible shows a line of the file whole when it
// has at most 118 characters, fewer with a longer line number, and
// otherwise its first 115 at most, then "...": a line that has a value is
// longer, and its value never shows.
const ValueColumn = 120

// Variable is a variable of the project that a run references.
type Variable struct {
	Name string
	// Value is the variable's value, which Encode reads, and doesn't wipe.
	Value secret.Value
}

// Decode returns the extra vars of a run, a JSON object, or nothing, as a
// map, whose numbers are json.Numbers, as Encode takes them. It returns an
// error when they aren't one JSON object.
func Decode(extraVars []byte) (map[string]any, error) {
	object := map[string]any{}
	if len(bytes.TrimSpace(extraVars)) == 0 {
		return object, nil
	}
	dec := json.NewDecoder(bytes.NewReader(extraVars))
	dec.UseNumber()
	if err := dec.Decode(&object); err != nil || object == nil {
		return nil, errors.New("extravars: the extra vars aren't a JSON object")
	}
	if dec.More() {
		return nil, errors.New("extravars: the extra vars are more than one JSON value")
	}
	return object, nil
}

// Encode returns the content of the extra-vars file of a run: the extra
// vars, by key, and then Key, a mapping, tagged !unsafe, of the variables,
// by their names, in the order given. Each extra var and each variable has
// a line of its own, its key first, and its value past ValueColumn, which
// spaces reach (fewer here):
//
//	{"count":           !!int "7",
//	 "mylab_vars": !unsafe {
//	  "DB_PASSWORD":     "…",
//	  "TOKEN":           "…"}}
//
// The extra vars must not have Key. Their values are nil, bools,
// json.Numbers, ints, strings, and []any and map[string]any of those, as
// Decode returns them.
func Encode(object map[string]any, vars []Variable) (secret.Value, error) {
	return encode(object, vars, false)
}

// EncodeLiteral returns the content of the extra-vars file of a run as
// Encode does, but with the whole mapping tagged !unsafe, Key's included,
// which is then untagged: Ansible never templates, nor evaluates as an
// expression, any of the extra vars, which arrive as they are, each of its
// type (RES-10). A run whose caller mustn't run code on the master gets it,
// such as a platform playbook's that holds the platform's credentials: a
// value of the caller's, without a delimiter of Jinja's, would otherwise be
// evaluated where the playbook writes when: "{{ cond }}".
//
//	!unsafe {"count":          !!int "7",
//	 "mylab_vars": {
//	  "TOKEN":                 "…"}}
func EncodeLiteral(object map[string]any, vars []Variable) (secret.Value, error) {
	return encode(object, vars, true)
}

// encode writes the file of Encode, or of EncodeLiteral when literal.
func encode(object map[string]any, vars []Variable, literal bool) (secret.Value, error) {
	if _, ok := object[Key]; ok {
		return secret.Value{}, fmt.Errorf("extravars: the extra vars have the key %s", Key)
	}

	var w buffer
	if literal {
		w.writeString("!unsafe ")
	}
	w.writeString("{")
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range object {
			if !yield(k) {
				return
			}
		}
	})
	for _, k := range keys {
		w.writeQuoted(k)
		w.writeString(":")
		w.pad()
		if err := w.writeValue(object[k]); err != nil {
			w.wipe()
			return secret.Value{}, err
		}
		w.writeString(",")
		w.newline(" ")
	}
	w.writeQuoted(Key)
	if literal {
		// The whole mapping is unsafe already.
		w.writeString(": {")
	} else {
		w.writeString(": !unsafe {")
	}
	for i, v := range vars {
		if i > 0 {
			w.writeString(",")
		}
		w.newline("  ")
		w.writeQuoted(v.Name)
		w.writeString(":")
		w.pad()
		w.writeQuotedBytes(v.Value.Reveal())
	}
	w.writeString("}}\n")
	return secret.New(w.b), nil
}

// buffer is the file as it's written. It wipes the memory that it leaves
// as it grows, since the file holds secrets.
type buffer struct {
	b []byte
	// line is where the line that's being written starts in b.
	line int
}

// newline ends the line, and starts the next one with indent.
func (w *buffer) newline(indent string) {
	w.writeString("\n")
	w.line = len(w.b)
	w.writeString(indent)
}

// pad writes spaces after a key, at least one, so that the value that
// follows starts past ValueColumn: the file is ASCII, so a byte is a
// column.
func (w *buffer) pad() {
	n := max(ValueColumn-(len(w.b)-w.line), 1)
	w.grow(n)
	for range n {
		w.b = append(w.b, ' ')
	}
}

// grow makes room for n more bytes.
func (w *buffer) grow(n int) {
	if cap(w.b)-len(w.b) >= n {
		return
	}
	b := make([]byte, len(w.b), 2*cap(w.b)+n+256)
	copy(b, w.b)
	clear(w.b[:cap(w.b)])
	w.b = b
}

func (w *buffer) writeString(s string) {
	w.grow(len(s))
	w.b = append(w.b, s...)
}

// wipe zeroes what the buffer holds.
func (w *buffer) wipe() {
	clear(w.b[:cap(w.b)])
	w.b = nil
}

// writeValue writes v, a value that encoding/json decoded with UseNumber,
// in flow style.
func (w *buffer) writeValue(v any) error {
	switch v := v.(type) {
	case nil:
		w.writeString(`!!null ""`)
	case bool:
		w.writeString(`!!bool "` + strconv.FormatBool(v) + `"`)
	case int:
		w.writeString(`!!int "` + strconv.Itoa(v) + `"`)
	case json.Number:
		if strings.ContainsAny(string(v), ".eE") {
			w.writeString(`!!float "` + string(v) + `"`)
		} else {
			w.writeString(`!!int "` + string(v) + `"`)
		}
	case string:
		w.writeQuoted(v)
	case []any:
		w.writeString("[")
		for i, e := range v {
			if i > 0 {
				w.writeString(", ")
			}
			if err := w.writeValue(e); err != nil {
				return err
			}
		}
		w.writeString("]")
	case map[string]any:
		w.writeString("{")
		for i, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range v {
				if !yield(k) {
					return
				}
			}
		}) {
			if i > 0 {
				w.writeString(", ")
			}
			w.writeQuoted(k)
			w.writeString(": ")
			if err := w.writeValue(v[k]); err != nil {
				return err
			}
		}
		w.writeString("}")
	default:
		return fmt.Errorf("extravars: a value of type %T in the extra vars", v)
	}
	return nil
}

// writeQuoted writes s as a double-quoted scalar.
func (w *buffer) writeQuoted(s string) {
	w.writeQuotedBytes([]byte(s))
}

// writeQuotedBytes writes b, UTF-8, as a double-quoted scalar: printable
// ASCII as it is, but for " and \, which it escapes, and every other
// character as an escape, \xXX, \uXXXX or \UXXXXXXXX. A byte that isn't
// part of valid UTF-8 becomes U+FFFD.
func (w *buffer) writeQuotedBytes(b []byte) {
	w.grow(len(b) + 2)
	w.b = append(w.b, '"')
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		switch {
		case r == '"' || r == '\\':
			w.grow(2)
			w.b = append(w.b, '\\', byte(r))
		case r >= 0x20 && r < 0x7f:
			w.grow(1)
			w.b = append(w.b, byte(r))
		case r < 0x100:
			w.escape('x', r, 2)
		case r < 0x10000:
			w.escape('u', r, 4)
		default:
			w.escape('U', r, 8)
		}
	}
	w.grow(1)
	w.b = append(w.b, '"')
}

// escape writes the escape of r: a backslash, the letter, and r in upper-case
// hex, of the digits. It formats r itself, rather than through fmt, whose
// buffers no one wipes.
func (w *buffer) escape(letter byte, r rune, digits int) {
	const hex = "0123456789ABCDEF"
	w.grow(2 + digits)
	w.b = append(w.b, '\\', letter)
	for i := digits - 1; i >= 0; i-- {
		w.b = append(w.b, hex[(r>>(4*i))&0xf])
	}
}
