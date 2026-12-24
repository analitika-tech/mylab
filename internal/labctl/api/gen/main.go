// Command gen writes operations_gen.go of package api from the API's OpenAPI
// document. go generate runs it.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/analitika-tech/myLab/internal/labctl/api"
)

func main() {
	in := flag.String("in", "", "the OpenAPI document")
	out := flag.String("out", "", "the Go file to write")
	flag.Parse()
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// document is what gen reads of an OpenAPI document.
type document struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

type operation struct {
	ID          string      `json:"operationId"`
	Summary     string      `json:"summary"`
	Parameters  []parameter `json:"parameters"`
	RequestBody struct {
		Content map[string]media `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]media `json:"content"`
	} `json:"responses"`
}

type parameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	Schema      schema `json:"schema"`
}

type media struct {
	Schema schema `json:"schema"`
}

type schema struct {
	Ref         string            `json:"$ref"`
	Type        types             `json:"type"`
	Description string            `json:"description"`
	Enum        []any             `json:"enum"`
	Items       *schema           `json:"items"`
	AnyOf       []schema          `json:"anyOf"`
	OneOf       []schema          `json:"oneOf"`
	Properties  map[string]schema `json:"properties"`
	Required    []string          `json:"required"`
}

// types is a schema's type: one, or a list, such as string and null.
type types []string

func (t *types) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		return json.Unmarshal(b, (*[]string)(t))
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*t = types{s}
	return nil
}

// name is the type that isn't null.
func (t types) name() string {
	for _, s := range t {
		if s != "null" {
			return s
		}
	}
	return ""
}

func run(in, out string) error {
	b, err := os.ReadFile(in) //nolint:gosec // G304: the flag of a build tool.
	if err != nil {
		return err
	}
	var doc document
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("%s: %w", in, err)
	}
	var ops []api.Operation
	for _, path := range slices.Sorted(maps.Keys(doc.Paths)) {
		for method, raw := range doc.Paths[path] {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, method) {
				continue
			}
			var o operation
			if err := json.Unmarshal(raw, &o); err != nil {
				return fmt.Errorf("%s %s: %w", method, path, err)
			}
			ops = append(ops, doc.operation(strings.ToUpper(method), path, o))
		}
	}
	slices.SortFunc(ops, func(a, b api.Operation) int { return strings.Compare(a.ID, b.ID) })
	src, err := format.Source(write(ops))
	if err != nil {
		return err
	}
	return os.WriteFile(out, src, 0o644) //nolint:gosec // G306: a source file.
}

func (d document) resolve(s schema) schema {
	for {
		if len(s.AnyOf) > 0 {
			// An object or null (api.Nullable).
			desc := s.Description
			s = s.AnyOf[0]
			s.Description = desc
		}
		if s.Ref == "" {
			return s
		}
		desc := s.Description
		s = d.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
		if desc != "" {
			s.Description = desc
		}
	}
}

func (d document) operation(method, path string, o operation) api.Operation {
	op := api.Operation{ID: o.ID, Method: method, Path: path, Summary: o.Summary, Answer: api.AnswerNone}
	for _, p := range o.Parameters {
		switch {
		case p.In == "query":
			op.Query = append(op.Query, d.field(p.Name, p.Schema, p.Required, p.Description))
		case p.In == "header" && p.Name == "Idempotency-Key":
			op.Idempotent = true
		}
	}
	if m, ok := o.RequestBody.Content["application/json"]; ok {
		s := d.resolve(m.Schema)
		for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
			if name != "$schema" {
				p := d.resolve(s.Properties[name])
				op.Body = append(op.Body, d.field(name, p, slices.Contains(s.Required, name), p.Description))
			}
		}
	}
	for status, r := range o.Responses {
		switch {
		case status == "101":
			op.Answer = api.AnswerWebSocket
		case status[0] == '2':
			d.answer(&op, r.Content)
		}
	}
	return op
}

func (d document) answer(op *api.Operation, content map[string]media) {
	if _, ok := content["text/event-stream"]; ok {
		op.Answer = api.AnswerStream
		return
	}
	if _, ok := content["text/plain"]; ok {
		op.Answer = api.AnswerText
		return
	}
	if _, ok := content["application/octet-stream"]; ok {
		op.Answer = api.AnswerBinary
		return
	}
	m, ok := content["application/json"]
	if !ok {
		return
	}
	op.Answer = api.AnswerJSON
	// An answer of either cluster type is oneOf their schemas (K8S-07): its
	// fields are any of theirs.
	alts := []schema{m.Schema}
	if r := d.resolve(m.Schema); len(r.OneOf) > 0 {
		alts = r.OneOf
	}
	var paths []string
	for _, alt := range alts {
		s := d.resolve(alt)
		if items, ok := s.Properties["items"]; ok && items.Items != nil {
			op.List = true
			if _, paged := s.Properties["next_cursor"]; paged {
				op.Paged = true
			}
			s = d.resolve(*items.Items)
		}
		d.paths(s, "", 0, &paths)
	}
	slices.Sort(paths)
	op.Response = slices.Compact(paths)
}

// maxDepth is how deep the paths of an answer's fields go.
const maxDepth = 3

func (d document) paths(s schema, prefix string, depth int, out *[]string) {
	for name, p := range s.Properties {
		if name == "$schema" {
			continue
		}
		*out = append(*out, prefix+name)
		if p = d.resolve(p); p.Type.name() == "object" && depth < maxDepth {
			d.paths(p, prefix+name+".", depth+1, out)
		}
	}
}

func (d document) field(name string, s schema, required bool, doc string) api.Field {
	s = d.resolve(s)
	f := api.Field{Name: name, Required: required, Doc: firstSentence(doc), Type: api.JSON}
	enum := s.Enum
	switch t := s.Type.name(); t {
	case "string", "integer", "boolean":
		f.Type = api.Type(t)
	case "array":
		if s.Items != nil && d.resolve(*s.Items).Type.name() == "string" {
			f.Type = api.Strings
			enum = d.resolve(*s.Items).Enum
		}
	}
	for _, e := range enum {
		if v, ok := e.(string); ok {
			f.Enum = append(f.Enum, v)
		}
	}
	return f
}

// firstSentence returns the first sentence of a description, without its
// full stop.
func firstSentence(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	s, _, _ = strings.Cut(s, ". ")
	return strings.TrimSuffix(strings.TrimSpace(s), ".")
}

func write(ops []api.Operation) []byte {
	var b bytes.Buffer
	b.WriteString("// Code generated by internal/labctl/api/gen from api/openapi.json. DO NOT EDIT.\n\npackage api\n\n" +
		"// Operations are the API's operations, sorted by their IDs.\nvar Operations = []Operation{\n")
	fields := func(name string, fs []api.Field) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s: []Field{\n", name)
		for _, f := range fs {
			fmt.Fprintf(&b, "{Name: %q, Type: %q", f.Name, f.Type)
			if f.Required {
				b.WriteString(", Required: true")
			}
			if len(f.Enum) > 0 {
				fmt.Fprintf(&b, ", Enum: %#v", f.Enum)
			}
			fmt.Fprintf(&b, ", Doc: %q},\n", f.Doc)
		}
		b.WriteString("},\n")
	}
	for _, o := range ops {
		fmt.Fprintf(&b, "{\nID: %q, Method: %q, Path: %q,\nSummary: %q,\n", o.ID, o.Method, o.Path, o.Summary)
		fields("Query", o.Query)
		fields("Body", o.Body)
		fmt.Fprintf(&b, "Answer: %q,", o.Answer)
		if o.Idempotent {
			b.WriteString(" Idempotent: true,")
		}
		if o.List {
			fmt.Fprintf(&b, " List: true, Paged: %t,", o.Paged)
		}
		b.WriteString("\n")
		if len(o.Response) > 0 {
			b.WriteString("Response: []string{\n")
			for line := range slices.Chunk(o.Response, 4) {
				for _, p := range line {
					fmt.Fprintf(&b, "%q, ", p)
				}
				b.WriteString("\n")
			}
			b.WriteString("},\n")
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	return b.Bytes()
}
