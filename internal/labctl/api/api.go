// Package api describes the operations of the master's API that labctl calls:
// their methods, paths, parameters, bodies and answers.
//
// operations_gen.go is generated from api/openapi.json, the API's committed
// OpenAPI document, and committed too. make generate writes it, and CI fails
// when it's stale, so the CLI can't drift from the API: its commands take
// their flags from these operations, and its tests check that each operation
// has a command, or a reason for having none, and that each field that a
// command shows is one that the API answers with.
package api

//go:generate go run ./gen -in ../../../api/openapi.json -out operations_gen.go

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Operation is an operation of the API.
type Operation struct {
	// ID is its operationId, such as deploy-stack.
	ID           string
	Method, Path string
	Summary      string
	// Query are its query parameters, and Body the fields of its JSON body.
	Query, Body []Field
	// Idempotent is whether it takes an Idempotency-Key, with which a
	// request that's sent again isn't applied again.
	Idempotent bool
	Answer     Answer
	// List is whether the answer is a list: an object with items, which
	// Response describes. Paged is whether it comes in pages.
	List, Paged bool
	// Response are the paths of the fields of the JSON answer, such as
	// latest_revision.number, sorted: an item's for a list.
	Response []string
}

// Answer is the kind of an operation's answer.
type Answer string

// The kinds of answers.
const (
	AnswerNone      Answer = "none"
	AnswerJSON      Answer = "json"
	AnswerStream    Answer = "stream"
	AnswerText      Answer = "text"
	AnswerBinary    Answer = "binary"
	AnswerWebSocket Answer = "websocket"
)

// Type is the type of a field.
type Type string

// The types of fields.
const (
	String  Type = "string"
	Integer Type = "integer"
	Boolean Type = "boolean"
	// Strings is a list of strings.
	Strings Type = "strings"
	// JSON is any other value: an object, or a list of objects.
	JSON Type = "json"
)

// Field is a query parameter, or a field of a body.
type Field struct {
	Name     string
	Type     Type
	Required bool
	Enum     []string
	// Doc is the first sentence of its description.
	Doc string
}

// ByID returns the operation with the ID. It panics when there's none, which
// a test of the commands finds.
func ByID(id string) Operation {
	i, ok := slices.BinarySearchFunc(Operations, id, func(o Operation, id string) int { return strings.Compare(o.ID, id) })
	if !ok {
		panic(fmt.Sprintf("api: there's no operation %q", id))
	}
	return Operations[i]
}

// Params returns the names of the path's parameters, in order, such as
// project_id.
func (o Operation) Params() []string {
	var names []string
	for part := range strings.SplitSeq(o.Path, "/") {
		if name, ok := strings.CutPrefix(part, "{"); ok {
			names = append(names, strings.TrimSuffix(name, "}"))
		}
	}
	return names
}

// URLPath returns the operation's path with the values of its parameters,
// escaped. It panics when a parameter has none.
func (o Operation) URLPath(params map[string]string) string {
	parts := strings.Split(o.Path, "/")
	for i, part := range parts {
		if name, ok := strings.CutPrefix(part, "{"); ok {
			name = strings.TrimSuffix(name, "}")
			v := params[name]
			if v == "" {
				panic(fmt.Sprintf("api: %s has no %s", o.ID, name))
			}
			parts[i] = url.PathEscape(v)
		}
	}
	return strings.Join(parts, "/")
}

// BodyField returns the body's field with the name.
func (o Operation) BodyField(name string) (Field, bool) { return find(o.Body, name) }

// QueryField returns the query parameter with the name.
func (o Operation) QueryField(name string) (Field, bool) { return find(o.Query, name) }

func find(fields []Field, name string) (Field, bool) {
	i := slices.IndexFunc(fields, func(f Field) bool { return f.Name == name })
	if i < 0 {
		return Field{}, false
	}
	return fields[i], true
}
