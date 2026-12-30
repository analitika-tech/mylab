package labctl

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// column is a column of a table, or a line of a single resource: a title, and
// the path of its field in the API's answer, such as latest_revision.number.
type column struct{ title, path string }

// cols returns the columns of a spec such as "NAME name, REVISION
// latest_revision.number".
func cols(spec string) []column {
	var cs []column
	for part := range strings.SplitSeq(spec, ",") {
		title, path, _ := strings.Cut(strings.TrimSpace(part), " ")
		cs = append(cs, column{strings.ReplaceAll(title, "_", " "), path})
	}
	return cs
}

// printJSON prints the API's answer as --output asks for it: json is the
// answer, byte for byte, with a line break at its end. It reports whether it
// did: a table is the caller's.
func (a *app) printJSON(body []byte) (bool, error) {
	switch a.opts.output {
	case "json":
		return true, writeLine(a.Stdout, body)
	case "yaml":
		n, err := yamlOf(body)
		if err != nil {
			return true, err
		}
		enc := yaml.NewEncoder(a.Stdout)
		enc.SetIndent(2)
		if err := enc.Encode(n); err != nil {
			return true, err
		}
		return true, enc.Close()
	}
	return false, nil
}

func writeLine(w io.Writer, b []byte) error {
	if _, err := w.Write(b); err != nil {
		return err
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		_, err := io.WriteString(w, "\n")
		return err
	}
	return nil
}

// yamlOf returns a JSON value as YAML, with the fields in the same order.
func yamlOf(b []byte) (*yaml.Node, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return yamlNode(dec)
}

func yamlNode(dec *json.Decoder) (*yaml.Node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	scalar := func(tag, v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v} }
	switch v := tok.(type) {
	case json.Delim:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if v == '{' {
			n.Kind, n.Tag = yaml.MappingNode, "!!map"
		}
		for dec.More() {
			// A mapping's keys and values alternate, as its tokens do.
			item, err := yamlNode(dec)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, item)
		}
		if len(n.Content) == 0 {
			n.Style = yaml.FlowStyle
		}
		_, err := dec.Token()
		return n, err
	case string:
		n := scalar("!!str", v)
		if strings.Contains(v, "\n") {
			n.Style = yaml.LiteralStyle
		}
		return n, nil
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return scalar("!!float", v.String()), nil
		}
		return scalar("!!int", v.String()), nil
	case bool:
		return scalar("!!bool", strconv.FormatBool(v)), nil
	case nil:
		return scalar("!!null", "null"), nil
	}
	return nil, errors.New("not JSON")
}

// table prints the items as a table, a line each.
func (a *app) table(cs []column, items []any) error {
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	titles := make([]string, len(cs))
	for i, c := range cs {
		titles[i] = c.title
	}
	_, _ = fmt.Fprintln(tw, strings.Join(titles, "\t"))
	for _, it := range items {
		cells := make([]string, len(cs))
		for i, c := range cs {
			cells[i] = firstLine(cell(lookup(it, c.path)))
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// details prints the resource, a field a line.
func (a *app) details(cs []column, v any) error {
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	for _, c := range cs {
		text := strings.TrimRight(cell(lookup(v, c.path)), "\n")
		_, _ = fmt.Fprintf(tw, "%s:\t%s\n", c.title, strings.ReplaceAll(text, "\n", "\n\t"))
	}
	return tw.Flush()
}

// firstLine returns the first line of s, with an ellipsis for the others.
func firstLine(s string) string {
	line, rest, _ := strings.Cut(s, "\n")
	if strings.TrimSpace(rest) != "" {
		return line + " …"
	}
	return line
}

// lookup returns the value at the path in a decoded JSON value, or nil.
func lookup(v any, path string) any {
	for key := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

// cell returns a JSON value as a table shows it.
func cell(v any) string {
	switch v := v.(type) {
	case nil:
		return "-"
	case string:
		if v == "" {
			return "-"
		}
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.UTC().Format("2006-01-02 15:04:05Z")
		}
		return plainText(v)
	case bool:
		if v {
			return "yes"
		}
		return "no"
	case json.Number:
		return v.String()
	case []any:
		if len(v) == 0 {
			return "-"
		}
		parts := make([]string, len(v))
		notes := true
		for i, it := range v {
			parts[i] = itemName(it)
			notes = notes && isLinkedNote(it)
		}
		if notes {
			// A note a line, as titles may hold commas.
			return strings.Join(parts, "\n")
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return plainText(string(b))
}

// itemName returns how a list in a cell shows an item: by its name. A role in
// a project, as an invite grants it, is project=role, and a project with the
// roles that a user holds in it likewise.
func itemName(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return cell(v)
	}
	text := func(key string) string {
		s, _ := m[key].(string)
		return plain(s)
	}
	if isLinkedNote(m) {
		return noteText(m)
	}
	// A filesystem of a worker's vitals (#204): by its path.
	if _, ok := m["free"]; ok && text("path") != "" {
		return text("path")
	}
	if role := text("role_name"); role != "" {
		if p := text("project_name"); p != "" {
			return p + "=" + role
		}
		return role
	}
	// A cluster-scoped kind of a project's (K8S-14): group/Kind.
	if kind := text("kind"); kind != "" && text("name") == "" && text("id") == "" {
		if _, ok := m["group"]; ok {
			if g := text("group"); g != "" {
				return g + "/" + kind
			}
			return kind
		}
	}
	// A container's port, as docker ps shows it.
	if port, ok := m["container_port"].(json.Number); ok {
		p := port.String() + "/" + text("protocol")
		if host, _ := m["host_port"].(json.Number); host != "" && host != "0" {
			p = host.String() + "->" + p
			if ip := text("host_ip"); ip != "" {
				p = net.JoinHostPort(ip, p)
			}
		}
		return p
	}
	n := cmp.Or(text("name"), text("id"))
	if n == "" {
		b, _ := json.Marshal(v)
		return plain(string(b))
	}
	if roles, ok := m["roles"].([]any); ok && len(roles) > 0 {
		names := make([]string, len(roles))
		for i, r := range roles {
			names[i] = itemName(r)
		}
		return n + "=" + strings.Join(names, "+")
	}
	return n
}

// plainText returns s without the characters that would do something to the
// terminal, or to the text around them. Line breaks stay, and tabs become
// spaces.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return utf8.RuneError
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// plain is plainText, as one line.
func plain(s string) string { return strings.ReplaceAll(plainText(s), "\n", " ") }

// decode decodes a JSON value as the tables read it.
func decode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("the master's answer isn't JSON: %w", err)
	}
	return v, nil
}
