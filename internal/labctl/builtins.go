package labctl

import (
	"encoding/json"
	"fmt"
	"strings"
)

// printBuiltin prints a built-in playbook: its fields, then its parameters,
// each with its type, whether it's required or its default, and what it
// does, an object's fields and a list's items indented below it (RUN-11),
// then its content.
func printBuiltin(a *app, v any) error {
	if err := a.details(cols("Key key, Name name, Project_type cluster_type, Description description, "+
		"Extra_permissions extra_permissions"), v); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("Parameters:")
	params, _ := lookup(v, "parameters").([]any)
	if len(params) == 0 {
		b.WriteString(" -")
	}
	b.WriteString("\n")
	for _, p := range params {
		writeParameter(&b, p, 1)
	}
	if _, err := fmt.Fprint(a.Stdout, plainText(b.String())); err != nil {
		return err
	}
	return a.details(cols("Content content"), v)
}

// writeParameter writes a parameter's line, at the depth, then its
// fields', or its items' fields'.
func writeParameter(b *strings.Builder, v any, depth int) {
	p, _ := v.(map[string]any)
	name, _ := p["name"].(string)
	desc, _ := p["description"].(string)
	line := strings.Repeat("  ", depth) + name + ": " + parameterType(p)
	if desc != "" {
		line += ". " + desc
	}
	b.WriteString(line + "\n")
	fields, _ := p["fields"].([]any)
	if items, ok := p["items"].(map[string]any); ok {
		fields, _ = items["fields"].([]any)
	}
	for _, f := range fields {
		writeParameter(b, f, depth+1)
	}
}

// parameterType says a parameter's type, and what bounds it: such as
// "list of objects, required, at most 50", or "string, /var/lib/pgbackrest
// by default, when repo is posix".
func parameterType(p map[string]any) string {
	typ, _ := p["type"].(string)
	parts := []string{typeWords(p)}
	if typ == "list" || typ == "map" {
		if items, ok := p["items"].(map[string]any); ok {
			parts[0] += " of " + plural(typeWords(items))
			if f := constraintWords(items); f != "" {
				parts[0] += " (" + f + ")"
			}
		}
	}
	switch {
	case p["required"] == true:
		parts = append(parts, "required")
	case p["default"] != nil:
		parts = append(parts, jsonWords(p["default"])+" by default")
	default:
		parts = append(parts, "optional")
	}
	if c := constraintWords(p); c != "" {
		parts = append(parts, c)
	}
	if w, ok := p["when"].(map[string]any); ok {
		field, _ := w["field"].(string)
		values, _ := w["values"].([]any)
		var words []string
		for _, v := range values {
			words = append(words, fmt.Sprint(v))
		}
		parts = append(parts, "when "+field+" is "+strings.Join(words, " or "))
	}
	return strings.Join(parts, ", ")
}

// typeWords names a parameter's type: an enum by its values, and a secret
// as what it names.
func typeWords(p map[string]any) string {
	switch typ, _ := p["type"].(string); typ {
	case "enum":
		values, _ := p["values"].([]any)
		var words []string
		for _, v := range values {
			words = append(words, fmt.Sprint(v))
		}
		return "one of " + strings.Join(words, ", ")
	case "secret":
		return "a secret variable's name"
	default:
		return typ
	}
}

// plural returns the type's words for a list's items.
func plural(words string) string {
	switch {
	case words == "a secret variable's name":
		return "secret variables' names"
	case strings.HasPrefix(words, "one of "):
		return words
	}
	return words + "s"
}

// constraintWords says what bounds a value: its pattern or format, its
// range, its length, its number of items.
func constraintWords(p map[string]any) string {
	var out []string
	if s, _ := p["format"].(string); s != "" {
		out = append(out, s)
	}
	if s, _ := p["pattern"].(string); s != "" {
		out = append(out, "matching "+s)
	}
	if s, _ := p["key_pattern"].(string); s != "" {
		out = append(out, "names matching "+s)
	}
	minimum, hasMin := p["minimum"].(json.Number)
	maximum, hasMax := p["maximum"].(json.Number)
	switch {
	case hasMin && hasMax:
		out = append(out, "from "+minimum.String()+" to "+maximum.String())
	case hasMin:
		out = append(out, "at least "+minimum.String())
	case hasMax:
		out = append(out, "at most "+maximum.String())
	}
	if n, ok := p["min_length"].(json.Number); ok {
		out = append(out, "a value of "+n.String()+" characters at least")
	}
	switch p["charset"] {
	case "line":
		out = append(out, "a value of one line")
	case "printable":
		out = append(out, "a value of printable ASCII without spaces")
	}
	if n, ok := p["max_items"].(json.Number); ok {
		out = append(out, "at most "+n.String())
	}
	return strings.Join(out, ", ")
}

// jsonWords returns a default as JSON, with a string without its quotes.
func jsonWords(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}
