package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lookup returns the value of the environment variable name and whether
// it's set. [os.LookupEnv] is a Lookup; tests pass their own.
type Lookup func(name string) (string, bool)

// Error is the error that Load returns for an invalid configuration.
type Error struct {
	// Problems has one message per problem. Each starts with the variables
	// it's about.
	Problems []string
}

// Error lists the problems, one per line.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("invalid configuration:")
	for _, p := range e.Problems {
		b.WriteString("\n  - ")
		b.WriteString(p)
	}
	return b.String()
}

// A Reader reads configuration variables through a Lookup, and collects the
// problems it finds so that they're all reported at once.
//
// Each method reads one variable X, either from X itself or from the file
// that X_FILE names. A variable set to the empty string counts as unset, as
// Compose sets one that way when it interpolates an unset host variable. A
// method returns the default it's given when the variable is unset, and also
// when the value is invalid, after recording the problem.
type Reader struct {
	lookup   Lookup
	problems []string
	warnings []string
}

// NewReader returns a Reader that reads variables through lookup.
func NewReader(lookup Lookup) *Reader {
	return &Reader{lookup: lookup}
}

// Problemf records a problem with the variables that name lists.
func (r *Reader) Problemf(name, format string, args ...any) {
	r.problems = append(r.problems, name+": "+fmt.Sprintf(format, args...))
}

// Warnf records a warning about the variables that name lists.
func (r *Reader) Warnf(name, format string, args ...any) {
	r.warnings = append(r.warnings, name+": "+fmt.Sprintf(format, args...))
}

// Err returns an *Error that lists the problems recorded so far, or nil if
// there are none.
func (r *Reader) Err() error {
	if len(r.problems) == 0 {
		return nil
	}
	return &Error{Problems: slices.Clone(r.problems)}
}

// Warnings returns the warnings recorded so far.
func (r *Reader) Warnings() []string {
	return slices.Clone(r.warnings)
}

// IsSet reports whether the variable name or name_FILE is set, even to a
// value that turns out to be invalid.
func (r *Reader) IsSet(name string) bool {
	return r.get(name) != "" || r.get(name+"_FILE") != ""
}

// String returns the variable name, or def when it's unset.
func (r *Reader) String(name, def string) string {
	if v, ok := r.value(name); ok {
		return v
	}
	return def
}

// Bool returns the variable name parsed as true or false, or def when it's
// unset. It also accepts the other spellings that [strconv.ParseBool] does,
// such as 1 and 0.
func (r *Reader) Bool(name string, def bool) bool {
	return Parse(r, name, def, func(s string) (bool, error) {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return false, fmt.Errorf("invalid value %q: want true or false", s)
		}
		return b, nil
	})
}

// Duration returns the variable name parsed in Go syntax, such as 90s, 15m
// or 168h, or def when it's unset. The duration must be more than zero: no
// variable has a use for a zero or negative one.
func (r *Reader) Duration(name string, def time.Duration) time.Duration {
	return Parse(r, name, def, func(s string) (time.Duration, error) {
		d, err := time.ParseDuration(s)
		switch {
		case err != nil:
			return 0, fmt.Errorf("invalid duration %q: want Go syntax, such as 90s, 15m or 168h", s)
		case d <= 0:
			return 0, fmt.Errorf("invalid duration %q: want more than zero", s)
		}
		return d, nil
	})
}

// URL returns the variable name parsed as an absolute http:// or https://
// base URL, or def when it's unset. The URL may have a path, which loses its
// trailing slash, but no user info, query or fragment.
func (r *Reader) URL(name string, def *url.URL) *url.URL {
	return Parse(r, name, def, parseBaseURL)
}

// Prefixes returns the variable name parsed as a comma-separated list of
// CIDR prefixes, such as 10.0.0.0/8,fd00::/8, or nil when it's unset. A bare
// IP address stands for itself alone. Host bits are masked off.
func (r *Reader) Prefixes(name string) []netip.Prefix {
	return Parse(r, name, nil, parsePrefixes)
}

// Parse returns the variable name converted by parse, or def when the
// variable is unset. When parse fails, Parse records its error as a problem
// and returns def. The error is shown as it is, so it must not contain a
// secret value.
func Parse[T any](r *Reader, name string, def T, parse func(string) (T, error)) T {
	v, ok := r.value(name)
	if !ok {
		return def
	}
	t, err := parse(v)
	if err != nil {
		r.Problemf(name, "%v", err)
		return def
	}
	return t
}

// value returns the value of the variable name, read from name itself or
// from the file that name_FILE names. ok is false when neither is set, and
// when reading the value fails, which records a problem.
func (r *Reader) value(name string) (v string, ok bool) {
	v, path := r.get(name), r.get(name+"_FILE")
	switch {
	case v != "" && path != "":
		r.Problemf(name+", "+name+"_FILE", "both are set; set only one of them")
		return "", false
	case path != "":
		b, err := os.ReadFile(path) //nolint:gosec // G304: the operator chooses the file.
		if err != nil {
			r.Problemf(name+"_FILE", "%v", err)
			return "", false
		}
		// Editors and echo end a file with a newline, which is never part
		// of the value.
		v = strings.TrimRight(string(b), "\r\n")
		if v == "" {
			r.Problemf(name+"_FILE", "%s is empty", path)
			return "", false
		}
	}
	return v, v != ""
}

// get returns the variable name, or "" when it's unset.
func (r *Reader) get(name string) string {
	v, _ := r.lookup(name)
	return v
}

// parseBaseURL parses s as an absolute http:// or https:// URL with no user
// info, query or fragment, and drops the path's trailing slash.
func parseBaseURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return nil, fmt.Errorf("invalid URL %q: %w", s, errors.Unwrap(err))
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("invalid URL %q: want http:// or https://", s)
	case u.Hostname() == "":
		return nil, fmt.Errorf("invalid URL %q: no host", s)
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return nil, fmt.Errorf("invalid URL %q: want no user info, query or fragment", s)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = strings.TrimSuffix(u.RawPath, "/")
	return u, nil
}

// parsePrefixes parses a comma-separated list of CIDR prefixes or bare IP
// addresses.
func parsePrefixes(s string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		p, err := netip.ParsePrefix(item)
		if err != nil {
			addr, aerr := netip.ParseAddr(item)
			if aerr != nil || addr.Zone() != "" {
				return nil, fmt.Errorf("invalid CIDR %q: want a comma-separated list, such as 10.0.0.0/8,fd00::/8", item)
			}
			p = netip.PrefixFrom(addr, addr.BitLen())
		}
		prefixes = append(prefixes, p.Masked())
	}
	return prefixes, nil
}
