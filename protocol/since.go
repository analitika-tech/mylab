package protocol

import (
	"reflect"
	"strings"
)

// Added is a field of a payload that workers send only from a version on.
type Added struct {
	// Field is the field's JSON name, and Since the version of the first
	// worker that sends it.
	Field, Since string
}

// AddedFields returns the fields of the struct that v is, or points to,
// that a worker older than the version of their since tag leaves out of
// its answers, in the struct's order (INV-03): their tags keep that
// version next to them, so that whoever adds such a field says from when
// it's there. An older worker's answer then says nothing of them, which
// isn't the same as their zero value.
func AddedFields(v any) []Added {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	var out []Added
	for i := range t.NumField() {
		f := t.Field(i)
		since := f.Tag.Get("since")
		if since == "" {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, Added{Field: name, Since: since})
	}
	return out
}
