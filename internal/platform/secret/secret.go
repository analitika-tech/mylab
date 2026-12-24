// Package secret holds decrypted secrets in memory so that they can't leak by
// accident.
//
// A [Value] shows [Redacted] in every form: printed with any fmt verb,
// marshaled to JSON or text, and logged through log/slog. The only way to
// read its bytes is an explicit call to [Value.Reveal], which makes every use
// easy to find in review. [Value.Wipe] zeroes the bytes once they're no
// longer needed.
package secret

import (
	"fmt"
	"io"
	"log/slog"
)

// Redacted is what a Value shows instead of its content.
const Redacted = "[redacted]"

// Value holds secret bytes. The zero Value holds none.
//
// Copies of a Value share its bytes, so wiping one wipes them all.
type Value struct {
	// The bytes are two pointers away, for the case where fmt can't call
	// the methods below: a Value in an unexported struct field, which fmt
	// prints by reflection. fmt shows a nested pointer as an address. With
	// a verb that doesn't suit pointers, such as %s, it dereferences the
	// pointer once to describe it, and the second pointer stops it there.
	// TestInStructs covers both.
	p **[]byte
}

// New returns a Value that holds b. The Value takes ownership of b: the
// caller must not use or change b afterwards, and wiping the Value zeroes it.
func New(b []byte) Value {
	inner := &b
	return Value{p: &inner}
}

// FromString returns a Value that holds a copy of s. The string itself can't
// be wiped, so prefer New when the secret starts out as bytes.
func FromString(s string) Value {
	return New([]byte(s))
}

// Reveal returns the secret bytes, or nil for the zero Value. It's the only
// way to read them.
//
// The slice is the Value's own memory, not a copy, so that no unwiped copy
// is left behind. Don't change it, and don't keep it after the Value is
// wiped.
func (v Value) Reveal() []byte {
	if v.p == nil {
		return nil
	}
	return **v.p
}

// Wipe zeroes the secret bytes and empties the Value and all its copies.
func (v Value) Wipe() {
	if v.p == nil {
		return
	}
	b := *v.p
	clear(*b)
	*b = nil
}

// Format implements [fmt.Formatter]: every verb, with any flags, prints
// [Redacted].
func (Value) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, Redacted)
}

// String returns [Redacted].
func (Value) String() string { return Redacted }

// GoString returns [Redacted].
func (Value) GoString() string { return Redacted }

// MarshalJSON encodes the Value as the JSON string "[redacted]".
func (Value) MarshalJSON() ([]byte, error) {
	return []byte(`"` + Redacted + `"`), nil
}

// MarshalText encodes the Value as [Redacted].
func (Value) MarshalText() ([]byte, error) {
	return []byte(Redacted), nil
}

// LogValue implements [slog.LogValuer]: a Value logs as [Redacted].
func (Value) LogValue() slog.Value {
	return slog.StringValue(Redacted)
}
