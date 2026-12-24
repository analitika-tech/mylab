package builtins

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// The formats of strings that a pattern can't say well, which Parameter's
// Format names.
const (
	// FormatIPv4CIDR is an IPv4 address, or an IPv4 network with its
	// prefix, such as 10.0.0.0/24.
	FormatIPv4CIDR = "ipv4_cidr"
	// FormatIPv4CIDROrAny is FormatIPv4CIDR, or any.
	FormatIPv4CIDROrAny = "ipv4_cidr_or_any"
	// FormatDNSName is a DNS name: labels of letters, digits and hyphens,
	// with dots between them.
	FormatDNSName = "dns_name"
	// FormatHTTPSURL is an https:// URL, without credentials.
	FormatHTTPSURL = "https_url"
)

// formats are what each format means, for people, as the errors say it.
var formats = map[string]string{
	FormatIPv4CIDR:      "an IPv4 address, or an IPv4 network with its prefix, such as 10.0.0.0/24",
	FormatIPv4CIDROrAny: "an IPv4 address, an IPv4 network with its prefix, such as 10.0.0.0/24, or any",
	FormatDNSName:       "a DNS name",
	FormatHTTPSURL:      "an https:// URL",
}

// dnsName is a DNS name, of labels of letters, digits and hyphens.
var dnsName = regexp.MustCompile(`^(?i:[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)(\.(?i:[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?))*$`)

// checkFormat returns what's wrong with s, of the format, or "".
func checkFormat(format, s string) string {
	ok := false
	switch format {
	case FormatIPv4CIDR, FormatIPv4CIDROrAny:
		if format == FormatIPv4CIDROrAny && s == "any" {
			return ""
		}
		if a, err := netip.ParseAddr(s); err == nil {
			ok = a.Is4() && a.String() == s
		} else if p, err := netip.ParsePrefix(s); err == nil {
			ok = p.Addr().Is4() && p.String() == s
		}
	case FormatDNSName:
		ok = len(s) <= 253 && dnsName.MatchString(s)
	case FormatHTTPSURL:
		u, err := url.Parse(s)
		ok = err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
	}
	if ok {
		return ""
	}
	return "isn't " + formats[format]
}

// secretName is a variable's name, as a secret reference gives it.
var secretName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// secretTemplate is a secret reference as a playbook's extra vars give it:
// {{ mylab_vars.NAME }}, or with ['NAME'] or ["NAME"].
var secretTemplate = regexp.MustCompile(`^\{\{\s*mylab_vars(?:\.([A-Z_][A-Z0-9_]{0,127})|\['([A-Z_][A-Z0-9_]{0,127})'\]|\["([A-Z_][A-Z0-9_]{0,127})"\])\s*\}\}$`)

// SecretRef is a parameter's reference to a secret variable, the project's
// or the platform's, by its name.
type SecretRef struct {
	// Location is the parameter's, such as
	// body.extra_vars.databases[0].password.
	Location string
	// Name is the variable's name.
	Name string
	// MinLength is the fewest characters of its value, without the white
	// space around it, or 0.
	MinLength int
	// Charset is what its value, without the white space around it, must
	// be of, or "" for anything (InCharset).
	Charset string
}

// Args are the arguments of a run of a built-in: the values of its
// parameters, which are the run's extra vars, and the secret references
// among them, which the run resolves as the variables that they name.
type Args struct {
	Values  map[string]any
	Secrets []SecretRef
}

// typing collects the problems of a run's extra vars, and their secret
// references.
type typing struct {
	// builtin is the built-in's key.
	builtin          string
	unknown, invalid []apperr.Detail
	secrets          []SecretRef
}

func (st *typing) bad(loc, problem string) {
	st.invalid = append(st.invalid, apperr.Detail{Location: loc, Message: problem})
}

// literal reports whether s holds none of Jinja's delimiters: a parameter's
// text is used as it is, never templated on the master.
func literal(s string) bool {
	return !strings.Contains(s, "{{") && !strings.Contains(s, "{%") && !strings.Contains(s, "{#") &&
		!strings.HasPrefix(s, "#jinja2:")
}

// notLiteral says what a string that isn't literal holds.
const notLiteral = "holds {{, {% or {#, or starts with #jinja2:: a parameter is taken as it is, and a secret goes in " +
	"a variable, which a secret reference names"

// control reports whether s holds a control character: one below a space,
// such as a line break, a tab or a NUL, or DEL.
func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// The character sets of a secret reference's value, which Parameter's
// Charset names, without the white space around it, as the playbook trims
// it.
const (
	// CharsetLine is one line: no control character, such as a line
	// break, which would add a line to a file that it's written into.
	CharsetLine = "line"
	// CharsetPrintable is printable ASCII without spaces, as a password
	// that a SCRAM verifier is made of without SASLprep's changes.
	CharsetPrintable = "printable"
)

// charsets are what each character set means, for people.
var charsets = map[string]string{
	CharsetLine:      "one line, without a control character",
	CharsetPrintable: "printable ASCII without spaces",
}

// InCharset reports whether value is of the character set, which "" lets
// be anything.
func InCharset(charset string, value []byte) bool {
	for _, c := range value {
		switch charset {
		case CharsetLine:
			if c < 0x20 || c == 0x7f {
				return false
			}
		case CharsetPrintable:
			if c < 0x21 || c > 0x7e {
				return false
			}
		}
	}
	return true
}

// CharsetWords says what the character set means, for people.
func CharsetWords(charset string) string { return charsets[charset] }

// typeLabel is how the errors name the type of a parameter.
func typeLabel(p Parameter) string {
	switch p.Type {
	case TypeBool:
		return "a boolean"
	case TypeInt:
		return "an integer"
	case TypeString, TypeEnum, TypeSecret:
		return "a string"
	case TypeObject:
		return "an object"
	case TypeList:
		return "a list"
	case TypeMap:
		return "an object of names"
	}
	return p.Type
}

// key returns the location of a mapping's key below loc.
func key(loc, k string) string {
	if parameterName.MatchString(k) {
		return loc + "." + k
	}
	return loc + "[" + strconv.Quote(k) + "]"
}

// value converts v, which encoding/json decoded with UseNumber, at loc, to
// the parameter's type, and returns it, or nil, with its problems in st.
func (st *typing) value(p Parameter, v any, loc string) any {
	switch p.Type {
	case TypeBool:
		if b, ok := v.(bool); ok {
			return b
		}
	case TypeInt:
		var n int
		switch x := v.(type) {
		case int:
			n = x
		case json.Number:
			i, err := strconv.Atoi(string(x))
			if err != nil {
				st.bad(loc, "isn't an integer")
				return nil
			}
			n = i
		default:
			st.bad(loc, "isn't an integer")
			return nil
		}
		switch {
		case p.Min != nil && n < *p.Min:
			st.bad(loc, fmt.Sprintf("is less than %d", *p.Min))
		case p.Max != nil && n > *p.Max:
			st.bad(loc, fmt.Sprintf("is more than %d", *p.Max))
		default:
			return n
		}
		return nil
	case TypeString:
		s, ok := v.(string)
		if !ok && p.Text {
			switch x := v.(type) {
			case json.Number:
				s, ok = string(x), true
			case bool:
				s, ok = strconv.FormatBool(x), true
			}
		}
		if !ok {
			break
		}
		longest := p.MaxLength
		if longest == 0 {
			longest = 1024
		}
		switch {
		case !literal(s):
			st.bad(loc, notLiteral)
		case len(s) > longest:
			st.bad(loc, fmt.Sprintf("is longer than %d bytes", longest))
		case control(s):
			st.bad(loc, "holds a control character, such as a line break or a tab")
		case p.Pattern != "" && !regexp.MustCompile(p.Pattern).MatchString(s):
			st.bad(loc, "doesn't match "+p.Pattern)
		case p.Format != "" && checkFormat(p.Format, s) != "":
			st.bad(loc, checkFormat(p.Format, s))
		default:
			return s
		}
		return nil
	case TypeEnum:
		if s, ok := v.(string); ok {
			if slices.Contains(p.Values, s) {
				return s
			}
			st.bad(loc, "isn't one of "+strings.Join(p.Values, ", "))
			return nil
		}
	case TypeSecret:
		s, ok := v.(string)
		if !ok {
			break
		}
		name := ""
		if secretName.MatchString(s) {
			name = s
		} else if m := secretTemplate.FindStringSubmatch(s); m != nil {
			name = m[1] + m[2] + m[3]
		}
		if name == "" {
			st.bad(loc, "isn't a variable's name, such as DB_PASSWORD, nor {{ mylab_vars.DB_PASSWORD }}")
			return nil
		}
		st.secrets = append(st.secrets, SecretRef{Location: loc, Name: name, MinLength: p.MinLength, Charset: p.Charset})
		return "{{ mylab_vars." + name + " }}"
	case TypeObject:
		m, ok := v.(map[string]any)
		if !ok {
			break
		}
		return st.object(p.Fields, m, loc)
	case TypeList:
		l, ok := v.([]any)
		if !ok {
			break
		}
		if p.MaxItems > 0 && len(l) > p.MaxItems {
			st.bad(loc, fmt.Sprintf("has more than %d items", p.MaxItems))
			return nil
		}
		out := make([]any, len(l))
		for i, e := range l {
			out[i] = st.value(*p.Items, e, loc+"["+strconv.Itoa(i)+"]")
		}
		return out
	case TypeMap:
		m, ok := v.(map[string]any)
		if !ok {
			break
		}
		if p.MaxItems > 0 && len(m) > p.MaxItems {
			st.bad(loc, fmt.Sprintf("has more than %d names", p.MaxItems))
			return nil
		}
		out := make(map[string]any, len(m))
		for _, k := range slices.Sorted(maps.Keys(m)) {
			switch {
			case !literal(k) || control(k):
				st.bad(key(loc, k), "holds {{, {% or {#, a control character, or starts with #jinja2:: a name is taken as it is")
				continue
			case p.KeyPattern != "" && !regexp.MustCompile(p.KeyPattern).MatchString(k):
				st.bad(key(loc, k), "isn't a name that matches "+p.KeyPattern)
				continue
			}
			out[k] = st.value(*p.Items, m[k], key(loc, k))
		}
		return out
	}
	st.bad(loc, "isn't "+typeLabel(p))
	return nil
}

// object converts the fields of an object, at loc: each field's value, or
// its default; a field that isn't one is unknown, a required one that's
// missing invalid, and one whose When doesn't hold must be missing.
func (st *typing) object(fields []Parameter, given map[string]any, loc string) map[string]any {
	out := map[string]any{}
	for _, k := range slices.Sorted(maps.Keys(given)) {
		if !slices.ContainsFunc(fields, func(f Parameter) bool { return f.Name == k }) {
			problem := "isn't a field of " + strings.TrimPrefix(loc, "body.extra_vars.")
			if loc == "body.extra_vars" {
				problem = "isn't a parameter of " + st.builtin
			}
			st.unknown = append(st.unknown, apperr.Detail{Location: key(loc, k), Message: problem})
		}
	}
	for _, f := range fields {
		v, ok := given[f.Name]
		if f.When != nil {
			on, _ := out[f.When.Field].(string)
			if !slices.Contains(f.When.Values, on) {
				// A condition on a value that's wrong itself says nothing
				// more.
				_, given := given[f.When.Field]
				if ok && (on != "" || !given) {
					st.bad(key(loc, f.Name), "applies only when "+f.When.Field+" is "+orList(f.When.Values))
				}
				continue
			}
		}
		switch {
		case ok:
			out[f.Name] = st.value(f, v, key(loc, f.Name))
		case f.Default != nil:
			out[f.Name] = clone(f.Default)
		case !f.Optional:
			st.bad(key(loc, f.Name), "is required")
		}
	}
	return out
}

// andList joins the words with commas, and "and" before the last.
func andList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// orList joins the words with commas, and "or" before the last.
func orList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// clone returns a copy of a default, which the run's extra vars may hold
// without sharing it.
func clone(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = clone(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = clone(e)
		}
		return out
	}
	return v
}
