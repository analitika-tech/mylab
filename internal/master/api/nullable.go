package api

import (
	"encoding/json"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Nullable is a field of a response that holds an object of type T, or
// null when Value is nil, such as a server's pending host key. huma can
// make a scalar field nullable, but not an object's, which the OpenAPI
// document refers to by $ref; Nullable's schema is anyOf the object's
// schema and null, to which its field's tags apply, such as doc.
type Nullable[T any] struct {
	Value *T
}

// NullableOf returns a Nullable that holds v.
func NullableOf[T any](v T) Nullable[T] {
	return Nullable[T]{Value: &v}
}

// NullableFrom returns a Nullable that holds what p points to, or null when
// p is nil.
func NullableFrom[T any](p *T) Nullable[T] {
	return Nullable[T]{Value: p}
}

// MarshalJSON encodes the value, or null.
func (n Nullable[T]) MarshalJSON() ([]byte, error) {
	if n.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(n.Value)
}

// UnmarshalJSON decodes data, an object of type T or null, as for the tests
// that read responses.
func (n *Nullable[T]) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		n.Value = nil
		return nil
	}
	v := new(T)
	if err := json.Unmarshal(data, v); err != nil {
		return err
	}
	n.Value = v
	return nil
}

// Schema returns the schema of a Nullable, for huma: anyOf the schema of
// T, by $ref when T is a struct, and null.
func (Nullable[T]) Schema(r huma.Registry) *huma.Schema {
	return &huma.Schema{
		AnyOf: []*huma.Schema{
			r.Schema(reflect.TypeFor[T](), true, ""),
			{Type: huma.TypeNull},
		},
	}
}
