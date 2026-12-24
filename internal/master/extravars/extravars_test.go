package extravars_test

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/myLab/internal/master/extravars"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// Values, as the round trip through ansible-playbook in the isolation test
// has them too.
var tricky = map[string]string{
	"QUOTES":    `say "hi" and 'bye'`,
	"LINES":     "one\ntwo\r\nthree\n",
	"YAML":      "!unsafe # not a comment: key: value - [x] {y} & *z | > % @ `",
	"TEMPLATE":  "{{ lookup('pipe', 'id') }} {% if true %}x{% endif %} {# c #}",
	"UNICODE":   "Grüße, 日本語, emoji 🚀, NEL \u0085, LS \u2028, nbsp \u00a0",
	"CONTROL":   "tab\tbell\a del\x7f esc\x1b",
	"BACKSLASH": `C:\path\to\file \n is not a newline \u0041`,
	"SPACES":    "  leading and trailing  ",
	"EMPTY":     "",
	// What YAML 1.1 would read as something other than a string, were the
	// scalar plain.
	"BOOLISH":     "true",
	"YES":         "yes",
	"NUMBER":      "8080",
	"OCTAL":       "0644",
	"FLOAT":       "1.5e+3",
	"SEXAGESIMAL": "1:30",
	"NULLISH":     "~",
	"DATE":        "2024-01-01",
	"INF":         ".inf",
	"MERGE":       "<<",
	"EQUALS":      "=",
}

// decode parses the file, and checks that each of its scalars is double
// quoted.
func decode(t *testing.T, content []byte) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		t.Fatalf("the file doesn't parse: %v\n%s", err, content)
	}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Style != yaml.DoubleQuotedStyle && n.Style != yaml.DoubleQuotedStyle|yaml.TaggedStyle {
			t.Errorf("the scalar %q isn't double-quoted: style %v", n.Value, n.Style)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
	return doc.Content[0]
}

// lookup returns the value of the key in the mapping node m, or nil.
func lookup(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// checkLayout checks that each top-level extra var of the file whose root
// is root, and each variable of mylab_vars, which comes last, is on a line
// of its own, with its value past extravars.ValueColumn.
func checkLayout(t *testing.T, root *yaml.Node) {
	t.Helper()
	entries := slices.Clone(root.Content)
	if mv := lookup(root, extravars.Key); mv != nil {
		if root.Content[len(root.Content)-2].Value != extravars.Key {
			t.Errorf("%s isn't the last key", extravars.Key)
		}
		entries = append(entries[:len(entries)-2], mv.Content...)
	}
	lines := map[int]string{}
	for i := 0; i+1 < len(entries); i += 2 {
		k, v := entries[i], entries[i+1]
		if other, ok := lines[k.Line]; ok {
			t.Errorf("%s and %s are on line %d", other, k.Value, k.Line)
		}
		lines[k.Line] = k.Value
		if v.Line != k.Line || v.Column <= extravars.ValueColumn {
			t.Errorf("the value of %s is at %d:%d, want on line %d past column %d", k.Value, v.Line, v.Column, k.Line,
				extravars.ValueColumn)
		}
	}
}

// ansibleContext returns what Ansible shows of the file content in an error
// about a value on line n: that line and the two before it, each with its
// number, cut to 120 characters, as ansible-core 2.19 and later do
// (SourceContext.from_origin in ansible/_internal/_errors/_error_utils.py).
func ansibleContext(content []byte, n int) string {
	const width, before, marker = 120, 2, "..."
	lines := strings.Split(string(content), "\n")
	label := len(strconv.Itoa(n))
	maxLen := width - label - 1
	var b strings.Builder
	for i := max(0, n-1-before); i < n; i++ {
		line := lines[i]
		if len(line) > maxLen {
			line = line[:maxLen-len(marker)] + marker
		}
		fmt.Fprintf(&b, "%*d %s\n", label, i+1, line)
	}
	return b.String()
}

// No error that Ansible reports about a value of the file shows a part of
// a value: not of a variable, nor of an extra var, such as a built-in's
// token, whatever line the value that fails is on (#230). With the file on
// one line, an extra var that fails to template showed its first 115
// characters, mylab_vars' among them, cut where masking misses them.
func TestEncodeErrorContext(t *testing.T) {
	// 40 characters, as a secret variable's.
	password := "Kp4vQz8wXr2mLs6tNb9yHc3jDf7gWa5eUo1iZx0R" //nolint:gosec // G101: a made-up value, which the test looks for.
	if len(password) != 40 {
		t.Fatalf("the password has %d characters", len(password))
	}
	secrets := map[string]string{
		"DB_PASSWORD": password,
		"LONG":        strings.Repeat("a long secret, ", 30),
		"ESCAPED":     `"quoted" \ and ünïcode, which the file escapes, so that it's longer there`,
		"SHORT":       "s3cr3t!!",
	}
	for _, extra := range []string{
		`{"x": "{{ undefined }}"}`,
		`{"a": "{{ undefined }}", "b": "ok", "c": [1, 2]}`,
		`{"a": "ok", "b": {"c": "d"}, "z": "{{ undefined }}"}`,
		`{"x": "{{ undefined }}", "mylab_join_token": "mlj_Kp4vQz8wXr2mLs6tNb9yHc3jDf7gWa5eUo1iZx0Rabcdefghijkl"}`,
	} {
		object, err := extravars.Decode([]byte(extra))
		if err != nil {
			t.Fatal(err)
		}
		var vars []extravars.Variable
		for _, name := range slices.Sorted(maps.Keys(secrets)) {
			vars = append(vars, extravars.Variable{Name: name, Value: secret.FromString(secrets[name])})
		}
		v, err := extravars.Encode(object, vars)
		if err != nil {
			t.Fatal(err)
		}
		content := v.Reveal()
		checkLayout(t, decode(t, content))
		values := maps.Clone(secrets)
		if token, ok := object["mylab_join_token"].(string); ok {
			values["mylab_join_token"] = token
		}
		lines := strings.Count(string(content), "\n")
		for n := 1; n <= lines; n++ {
			shown := ansibleContext(content, n)
			for name, value := range values {
				for i := 0; i+8 <= len(value); i++ {
					if strings.Contains(shown, value[i:i+8]) {
						t.Fatalf("with the extra vars %s, an error about line %d shows %q of %s:\n%s", extra, n,
							value[i:i+8], name, shown)
					}
				}
			}
		}
		// The keys show.
		if shown := ansibleContext(content, lines); !strings.Contains(shown, `"SHORT":`) {
			t.Errorf("an error about the last line shows no key:\n%s", shown)
		}
	}
}

// The variables arrive byte for byte, tagged !unsafe, beside the extra vars,
// which keep their types, in a file of lines of printable ASCII.
func TestEncode(t *testing.T) {
	var vars []extravars.Variable
	for _, name := range slices.Sorted(maps.Keys(tricky)) {
		vars = append(vars, extravars.Variable{Name: name, Value: secret.FromString(tricky[name])})
	}
	extra := `{"version": 12345678901234567890123, "ratio": 1.5e3, "neg": -0, "on": true, "off": false,
		"none": null, "greeting": "{{ mylab_vars.QUOTES }} \"x\"", "nested": {"list": [1, "two", {"three": 3.0}], "empty": {}},
		"empty_list": [], "unicode": "ü"}`
	object, err := extravars.Decode([]byte(extra))
	if err != nil {
		t.Fatal(err)
	}
	object["count"] = 7
	v, err := extravars.Encode(object, vars)
	if err != nil {
		t.Fatal(err)
	}
	content := v.Reveal()
	for i, b := range content {
		if (b < 0x20 || b > 0x7e) && b != '\n' {
			t.Fatalf("the file has the byte %#x at %d: want printable ASCII, and line breaks", b, i)
		}
	}
	if content[len(content)-1] != '\n' {
		t.Errorf("the file doesn't end with a line break:\n%s", content)
	}
	root := decode(t, content)
	checkLayout(t, root)

	mv := lookup(root, "mylab_vars")
	if mv == nil || mv.Kind != yaml.MappingNode || mv.Tag != "!unsafe" || len(mv.Content) != 2*len(vars) {
		t.Fatalf("mylab_vars is %+v; want a mapping tagged !unsafe of %d variables", mv, len(vars))
	}
	for i, want := range vars {
		k, val := mv.Content[2*i], mv.Content[2*i+1]
		if k.Value != want.Name || val.Tag != "!!str" || val.Value != tricky[want.Name] {
			t.Errorf("variable %d is %s: %s %q; want %s: %q, a string", i, k.Value, val.Tag, val.Value, want.Name,
				tricky[want.Name])
		}
	}

	for key, want := range map[string][2]string{
		"version":  {"!!int", "12345678901234567890123"},
		"ratio":    {"!!float", "1.5e3"},
		"neg":      {"!!int", "-0"},
		"count":    {"!!int", "7"},
		"on":       {"!!bool", "true"},
		"off":      {"!!bool", "false"},
		"none":     {"!!null", ""},
		"greeting": {"!!str", `{{ mylab_vars.QUOTES }} "x"`},
		"unicode":  {"!!str", "ü"},
	} {
		n := lookup(root, key)
		if n == nil || n.Tag != want[0] || n.Value != want[1] {
			t.Errorf("the extra var %s is %+v; want %s %q", key, n, want[0], want[1])
		}
	}
	nested := lookup(root, "nested")
	list := lookup(nested, "list")
	if list == nil || len(list.Content) != 3 || list.Content[0].Tag != "!!int" || list.Content[1].Value != "two" ||
		lookup(list.Content[2], "three").Tag != "!!float" || len(lookup(nested, "empty").Content) != 0 ||
		lookup(root, "empty_list").Kind != yaml.SequenceNode {
		t.Errorf("the nested extra vars are wrong:\n%s", content)
	}
	// The extra vars come first, by key, then mylab_vars.
	if root.Content[len(root.Content)-2].Value != "mylab_vars" || root.Content[0].Value != "count" {
		t.Errorf("the keys aren't in order:\n%s", content)
	}
	// Encode reads the values, and leaves them.
	if string(vars[0].Value.Reveal()) != tricky["BACKSLASH"] {
		t.Error("Encode changed a variable's value")
	}
}

// Without extra vars or variables, the file still has an empty mylab_vars.
func TestEncodeEmpty(t *testing.T) {
	for _, extra := range []string{"", " ", "{}"} {
		object, err := extravars.Decode([]byte(extra))
		if err != nil {
			t.Fatalf("Decode(%q) = %v", extra, err)
		}
		v, err := extravars.Encode(object, nil)
		if err != nil || string(v.Reveal()) != "{\"mylab_vars\": !unsafe {}}\n" {
			t.Errorf("Encode(%q, none) = %q, %v", extra, v.Reveal(), err)
		}
	}
}

// Extra vars that aren't one JSON object, or that have mylab_vars, are
// refused.
func TestEncodeRefuses(t *testing.T) {
	for _, extra := range []string{`[1]`, `"x"`, `null`, `{"a": 1} {"b": 2}`, `{"a":`} {
		if _, err := extravars.Decode([]byte(extra)); err == nil {
			t.Errorf("Decode(%s) succeeded, want an error", extra)
		}
	}
	if v, err := extravars.Encode(map[string]any{"mylab_vars": map[string]any{}}, nil); err == nil {
		t.Errorf("Encode with mylab_vars = %q, want an error", v.Reveal())
	}
	if _, err := extravars.Encode(map[string]any{"f": 1.5}, nil); err == nil || strings.Contains(err.Error(), "1.5") {
		t.Errorf("Encode with a float64 = %v, want an error that quotes nothing", err)
	}
}

// EncodeLiteral writes the file that Encode writes, but with the whole
// mapping tagged !unsafe and mylab_vars untagged inside it (RES-10): every
// extra var keeps its type, and Ansible templates none of them, nor
// evaluates one as an expression where a playbook writes when: "{{ cond }}".
// The isolation test runs such a file through ansible-playbook.
func TestEncodeLiteral(t *testing.T) {
	object, err := extravars.Decode([]byte(`{"cond": "lookup('pipe', 'id') == ''", "flag": "true", "empty": "",
		"count": 7, "ratio": 1.5, "on": true, "none": null, "list": ["a", {"k": "lookup('pipe', 'id')"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	vars := []extravars.Variable{{Name: "TOKEN", Value: secret.FromString("the platform's token")}}
	v, err := extravars.EncodeLiteral(object, vars)
	if err != nil {
		t.Fatal(err)
	}
	content := v.Reveal()
	if !strings.HasPrefix(string(content), `!unsafe {"cond":`) || !strings.HasSuffix(string(content), "}}\n") {
		t.Fatalf("the file doesn't start with a mapping tagged !unsafe:\n%s", content)
	}
	root := decode(t, content)
	if root.Kind != yaml.MappingNode || root.Tag != "!unsafe" {
		t.Fatalf("the file's root is %+v, want a mapping tagged !unsafe", root)
	}
	checkLayout(t, root)
	mv := lookup(root, "mylab_vars")
	if mv == nil || mv.Kind != yaml.MappingNode || mv.Tag == "!unsafe" || len(mv.Content) != 2 ||
		mv.Content[1].Value != "the platform's token" {
		t.Errorf("mylab_vars is %+v; want an untagged mapping, which the root's tag covers, with TOKEN", mv)
	}
	for key, want := range map[string][2]string{
		"cond":  {"!!str", "lookup('pipe', 'id') == ''"},
		"flag":  {"!!str", "true"},
		"empty": {"!!str", ""},
		"count": {"!!int", "7"},
		"ratio": {"!!float", "1.5"},
		"on":    {"!!bool", "true"},
		"none":  {"!!null", ""},
	} {
		n := lookup(root, key)
		if n == nil || n.Tag != want[0] || n.Value != want[1] {
			t.Errorf("the extra var %s is %+v; want %s %q", key, n, want[0], want[1])
		}
	}
	// Encode's file of the same extra vars is the same, but for the tags,
	// and the first line's padding.
	plain, err := extravars.Encode(object, vars)
	if err != nil {
		t.Fatal(err)
	}
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	want := strings.Replace(strings.Replace(string(plain.Reveal()), `"mylab_vars": !unsafe {`, `"mylab_vars": {`, 1), "{", "!unsafe {", 1)
	if squeeze(string(content)) != squeeze(want) {
		t.Errorf("EncodeLiteral's file is\n%s\nwant\n%s", content, want)
	}
}
