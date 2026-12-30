package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// paramField is a parameter of a built-in playbook, or a field of one, as
// its run's form asks for it (RUN-11): a checkbox for a bool, a text field
// for a string or an int, radio buttons for an enum, a select of the
// project's secret variables for a secret, or a text field without them, a
// fieldset of fields for an object, a fieldset of rows for a list of
// objects, and a text area for a list of strings, a line each, or a map, a
// name = value a line. Its fields are named param-<path>, such as
// param-databases.0.name.
type paramField struct {
	param apiBuiltinParameter
	// path is where it is in the parameters, such as databases.0.name, and
	// label what the form calls it.
	path, label string
	// titled says that label is a sentence, rather than the parameter's
	// name.
	titled bool
	check  *checkField
	text   *formField
	choice *selectField
	radio  *radioField
	// fields are an object's, and rows a list's of objects, each an
	// object.
	fields, rows []paramField
	// err says what's wrong with an object or a list, or is "".
	err string
	// shownWhen are the ids of the radios of which one must be checked for
	// the field to show: its condition's (docs/GUIDE.md).
	shownWhen []string
}

// paramTitles are the labels of the parameters that a form asks for as a
// question, in place of their names.
var paramTitles = map[string]string{"manage_containers": "Let myLab manage this server's containers"}

// paramPrefix starts the names of the fields of a built-in's parameters,
// so that they never clash with the form's own.
const paramPrefix = "param-"

// paramOp is the name of the buttons that add or remove a list's rows,
// whose value is add:<path> or remove:<path>.
const paramOp = "param-op"

// paramName returns the name of a parameter's field at the path.
func paramName(path string) string { return paramPrefix + path }

// radioID returns the id of an enum's radio group at the path, which its
// radios' ids start with: dashes for dots and underscores, so that a CSS
// selector names it as it is.
func radioID(path string) string {
	return paramPrefix + strings.NewReplacer(".", "-", "_", "-").Replace(path)
}

// paramForm is what the fields of a built-in's parameters are made from:
// the posted form, if posted, and the names of the secret variables that
// the viewer may list, or nil when they may not.
type paramForm struct {
	form    url.Values
	posted  bool
	secrets []string
}

// newParamFields returns the fields of params, with their defaults, or,
// if posted, with what form has.
func newParamFields(params []apiBuiltinParameter, form url.Values, posted bool, secrets []string) []paramField {
	pf := paramForm{form: form, posted: posted, secrets: secrets}
	fields := make([]paramField, 0, len(params))
	for _, p := range params {
		fields = append(fields, pf.field(p, p.Name, p.Name, p.Default, true))
	}
	return fields
}

// singular returns what a list's row is called: its name without the s.
func singular(name string) string {
	name = strings.ReplaceAll(name, "_", " ")
	if s, ok := strings.CutSuffix(name, "s"); ok && s != "" {
		return s
	}
	return name
}

// field returns the field of p, at the path, called label, with def as its
// default, at the top of the parameters if top.
func (pf paramForm) field(p apiBuiltinParameter, path, label string, def any, top bool) paramField {
	name := paramName(path)
	f := paramField{param: p, path: path, label: label}
	if title, ok := paramTitles[p.Name]; ok && top && p.Type == "bool" {
		f.label, f.titled = title, true
	}
	hint := p.Description
	if p.Required && top && (p.Type == "string" || p.Type == "int") {
		hint = "Required. " + hint
	}
	text := func() string {
		if pf.posted {
			return pf.form.Get(name)
		}
		switch d := def.(type) {
		case nil:
			return ""
		case []any:
			lines := make([]string, len(d))
			for i, e := range d {
				lines[i] = fmt.Sprint(e)
			}
			return strings.Join(lines, "\n")
		case map[string]any:
			var lines []string
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				for k := range d {
					if !yield(k) {
						return
					}
				}
			}) {
				lines = append(lines, k+" = "+fmt.Sprint(d[k]))
			}
			return strings.Join(lines, "\n")
		}
		return fmt.Sprint(def)
	}
	switch {
	case p.Type == "bool":
		checked, _ := def.(bool)
		if pf.posted {
			checked = pf.form.Get(name) == "true"
		}
		f.check = &checkField{id: name, name: name, value: "true", checked: checked, hint: hint}
	case p.Type == "enum":
		f.radio = &radioField{id: radioID(path), name: name, label: label, value: text(), hint: hint}
		for _, v := range p.Values {
			f.radio.choices = append(f.radio.choices, radioChoice{value: v, label: v})
		}
	case p.Type == "secret" && pf.secrets != nil:
		value := strings.TrimSpace(text())
		f.choice = &selectField{id: name, name: name, label: label, value: value,
			hint:    hint + " The project's secret variables, and the platform's, by name: never a value.",
			options: []selectOption{{value: "", label: "Choose a secret variable"}}}
		names := pf.secrets
		if value != "" && !slices.Contains(names, value) {
			names = append([]string{value}, names...)
		}
		for _, n := range names {
			f.choice.options = append(f.choice.options, selectOption{value: n, label: n})
		}
	case p.Type == "object":
		for _, sub := range p.Fields {
			d := sub.Default
			if m, ok := def.(map[string]any); ok {
				if v, ok := m[sub.Name]; ok {
					d = v
				}
			}
			c := pf.field(sub, path+"."+sub.Name, sub.Name, d, false)
			if w := sub.When; w != nil {
				for _, v := range w.Values {
					c.shownWhen = append(c.shownWhen, radioID(path+"."+w.Field)+"-"+v)
				}
			}
			f.fields = append(f.fields, c)
		}
	case p.Type == "list" && p.Items != nil && p.Items.Type == "object":
		n := 0
		if pf.posted {
			n = rowCount(pf.form, path)
		} else if d, ok := def.([]any); ok {
			n = len(d)
		}
		for i := range n {
			var d any
			if l, ok := def.([]any); ok && !pf.posted && i < len(l) {
				d = l[i]
			}
			// A row that Add made has its fields' defaults.
			row := pf
			row.posted = pf.posted && rowPosted(pf.form, path+"."+strconv.Itoa(i))
			label := singular(label)
			label = strings.ToUpper(label[:1]) + label[1:] + " " + strconv.Itoa(i+1)
			f.rows = append(f.rows, row.field(*p.Items, path+"."+strconv.Itoa(i), label, d, false))
		}
	default:
		f.text = &formField{id: name, name: name, label: label, kind: "text", value: text(), autocomplete: "off",
			verbatim: true, required: p.Required && top && p.Type != "list" && p.Type != "map", hint: hint}
		switch p.Type {
		case "int":
			f.text.inputMode = "numeric"
		case "secret":
			f.text.hint = hint + " A secret variable's name, such as DB_PASSWORD: never a value."
		case "list":
			f.text.kind, f.text.code = "", true
			f.text.hint = hint + " One a line."
		case "map":
			f.text.kind, f.text.code = "", true
			f.text.hint = hint + " One a line, as name = value."
		}
	}
	return f
}

// rowIndex is the part of a field's name, after a list's, that's its row.
var rowIndex = regexp.MustCompile(`^(\d+)\.`)

// rowCount returns how many rows of the list at the path form has: one more
// than the last row that one of its fields names.
func rowCount(form url.Values, path string) int {
	prefix := paramName(path) + "."
	n := 0
	for k := range form {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			if m := rowIndex.FindStringSubmatch(rest); m != nil {
				if i, err := strconv.Atoi(m[1]); err == nil && i < 1000 {
					n = max(n, i+1)
				}
			}
		}
	}
	return n
}

// rowPosted reports whether form has the fields of the list's row at the
// path, rather than the mark that Add left for it alone.
func rowPosted(form url.Values, path string) bool {
	prefix := paramName(path) + "."
	for k := range form {
		if strings.HasPrefix(k, prefix) && k != prefix {
			return true
		}
	}
	return false
}

// applyParamOp returns form with the change of a list's button, op: add:<path>
// adds a row, empty, and remove:<path>.<i> removes row i, which moves the
// rows after it up.
func applyParamOp(form url.Values, op string) url.Values {
	out := url.Values{}
	for k, v := range form {
		if k != paramOp {
			out[k] = v
		}
	}
	switch kind, path, _ := strings.Cut(op, ":"); kind {
	case "add":
		out.Set(paramName(path)+"."+strconv.Itoa(rowCount(form, path))+".", "")
	case "remove":
		i := strings.LastIndex(path, ".")
		if i < 0 {
			return out
		}
		list, row := path[:i], path[i+1:]
		gone, err := strconv.Atoi(row)
		if err != nil {
			return out
		}
		prefix := paramName(list) + "."
		moved := url.Values{}
		for k, v := range out {
			rest, ok := strings.CutPrefix(k, prefix)
			m := rowIndex.FindStringSubmatch(rest)
			if !ok || m == nil {
				moved[k] = v
				continue
			}
			j, _ := strconv.Atoi(m[1])
			switch {
			case j < gone:
				moved[k] = v
			case j > gone:
				moved[prefix+strconv.Itoa(j-1)+rest[len(m[1]):]] = v
			}
		}
		return moved
	}
	return out
}

// value returns what the field posts, as its parameter's type, and whether
// it posts anything: a field left empty is left out, so that the parameter
// has its default. A value that the form can't send sets its error, and
// ok is false.
func (f *paramField) value() (v any, set, ok bool) {
	switch {
	case f.check != nil:
		return f.check.checked, true, true
	case f.radio != nil:
		return f.radio.value, f.radio.value != "", true
	case f.choice != nil:
		return f.choice.value, f.choice.value != "", true
	case f.param.Type == "object":
		m := map[string]any{}
		ok := true
		for i := range f.fields {
			c := &f.fields[i]
			if w := c.param.When; w != nil {
				on := ""
				for _, s := range f.fields {
					if s.param.Name == w.Field && s.radio != nil {
						on = s.radio.value
					}
				}
				if !slices.Contains(w.Values, on) {
					continue
				}
			}
			v, set, good := c.value()
			ok = ok && good
			if set {
				m[c.param.Name] = v
			}
		}
		return m, len(m) > 0 || f.param.Required, ok
	case f.param.Type == "list" && f.text == nil:
		rows := []any{}
		ok := true
		for i := range f.rows {
			v, _, good := f.rows[i].value()
			ok = ok && good
			rows = append(rows, v)
		}
		return rows, len(rows) > 0 || f.param.Required, ok
	}
	text := strings.TrimSpace(f.text.value)
	switch f.param.Type {
	case "int":
		if text == "" {
			return nil, false, true
		}
		n, err := strconv.Atoi(text)
		if err != nil {
			f.text.err = f.label + " must be a whole number."
			return nil, false, false
		}
		return n, true, true
	case "list":
		items := []any{}
		for line := range strings.SplitSeq(text, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				items = append(items, line)
			}
		}
		return items, len(items) > 0 || f.param.Required, true
	case "map":
		m := map[string]any{}
		for i, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			k, v, found := strings.Cut(line, "=")
			if k = strings.TrimSpace(k); !found || k == "" {
				f.text.err = fmt.Sprintf("Line %d of %s isn't name = value.", i+1, f.label)
				return nil, false, false
			}
			m[k] = strings.TrimSpace(v)
		}
		return m, len(m) > 0 || f.param.Required, true
	case "secret":
		return text, text != "", true
	}
	if text == "" {
		return nil, false, true
	}
	return f.text.value, true, true
}

// errorCount counts the fields of f, and below it, that have an error.
func (f paramField) errorCount() int {
	n := 0
	for _, e := range []string{f.err, f.textErr(), f.choiceErr(), f.radioErr()} {
		if e != "" {
			n++
		}
	}
	for _, c := range slices.Concat(f.fields, f.rows) {
		n += c.errorCount()
	}
	return n
}

func (f paramField) textErr() string {
	if f.text == nil {
		return ""
	}
	return f.text.err
}

func (f paramField) choiceErr() string {
	if f.choice == nil {
		return ""
	}
	return f.choice.err
}

func (f paramField) radioErr() string {
	if f.radio == nil {
		return ""
	}
	return f.radio.err
}

// apiLocation matches a location of the API's in a run's extra vars:
// body.extra_vars, then .name, [index] or ["name"] parts.
var apiLocation = regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_]*)|\[(\d+)\]|\[("(?:[^"\\]|\\.)*")\]`)

// paramPath returns the path of the field that an API's location in the
// extra vars names, as parts: body.extra_vars.databases[1].name is
// databases, 1, name.
func paramPath(location string) ([]string, bool) {
	rest, ok := strings.CutPrefix(location, "body.extra_vars")
	if !ok || rest == "" {
		return nil, false
	}
	var parts []string
	for _, m := range apiLocation.FindAllStringSubmatchIndex(rest, -1) {
		switch {
		case m[2] >= 0:
			parts = append(parts, rest[m[2]:m[3]])
		case m[4] >= 0:
			parts = append(parts, rest[m[4]:m[5]])
		default:
			s, err := strconv.Unquote(rest[m[6]:m[7]])
			if err != nil {
				return nil, false
			}
			parts = append(parts, s)
		}
	}
	return parts, len(parts) > 0
}

// find returns the field of fields at the path's longest prefix that has
// one, and the parts of the path below it.
func find(fields []paramField, parts []string) (*paramField, []string) {
	for i := range fields {
		f := &fields[i]
		if f.param.Name != parts[0] && f.path[strings.LastIndex(f.path, ".")+1:] != parts[0] {
			continue
		}
		if len(parts) == 1 {
			return f, nil
		}
		if c, rest := find(slices.Concat(f.fields, f.rows), parts[1:]); c != nil {
			return c, rest
		}
		return f, parts[1:]
	}
	return nil, nil
}

// placeError puts the API's problem at the location under its field, and
// reports whether there's one for it: a checkbox has no place for one.
func placeError(fields []paramField, location, message string) bool {
	parts, ok := paramPath(location)
	if !ok {
		return false
	}
	f, rest := find(fields, parts)
	if f == nil || f.check != nil {
		return false
	}
	what := f.label
	if len(rest) > 0 {
		what = rest[len(rest)-1]
		if n, err := strconv.Atoi(what); err == nil && f.param.Type == "list" {
			what = "Line " + strconv.Itoa(n+1) + " of " + f.label
		}
	}
	text := sentence(what + " " + message)
	add := func(err *string) {
		if *err != "" {
			*err += " "
		}
		*err += text
	}
	switch {
	case f.text != nil:
		add(&f.text.err)
	case f.choice != nil:
		add(&f.choice.err)
	case f.radio != nil:
		add(&f.radio.err)
	default:
		add(&f.err)
	}
	return true
}

// shownClass returns the classes of a field with a condition: hidden,
// unless one of its radios is checked (docs/GUIDE.md), or "".
func (f paramField) shownClass() string {
	if len(f.shownWhen) == 0 {
		return ""
	}
	classes := []string{"hidden"}
	for _, id := range f.shownWhen {
		classes = append(classes, "group-has-[#"+id+":checked]:block")
	}
	return strings.Join(classes, " ")
}

// addLabel is the label of a list's button that adds a row.
func (f paramField) addLabel() string { return "Add " + singular(f.label) }

// hasSecret reports whether a parameter, or one below it, is a secret.
func hasSecret(params []apiBuiltinParameter) bool {
	for _, p := range params {
		var below []apiBuiltinParameter
		below = append(below, p.Fields...)
		if p.Items != nil {
			below = append(below, *p.Items)
		}
		if p.Type == "secret" || hasSecret(below) {
			return true
		}
	}
	return false
}

// argsJSON returns the extra vars of the fields, or false, with their
// errors set, when the form can't send them.
func argsJSON(fields []paramField) (json.RawMessage, bool) {
	args := map[string]any{}
	ok := true
	for i := range fields {
		f := &fields[i]
		v, set, good := f.value()
		if !good {
			ok = false
			continue
		}
		if f.text != nil && f.param.Required && !set && f.param.Type != "list" && f.param.Type != "map" {
			f.text.err = f.label + " is required."
			ok = false
			continue
		}
		if set {
			args[f.param.Name] = v
		}
	}
	b, _ := json.Marshal(args)
	return b, ok
}
